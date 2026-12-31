"""Measure a first upload with temporary Go build overlays.

Use the overlay on the source revision under test. It adds timers to
the SDK and server only in the profiling binaries. Keep the ordinary
CLI tests separate. See docs/perf.md for the workloads and controls.
"""

import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import socket
import subprocess
import tempfile
import time

from compare_layerfs import check, fixture, verify


def overlay(repo, output, *, verify=False):
    changed = {}

    def insert(file, pattern, text, after=False):
        source = changed.get(file) or (repo / file).read_text(encoding="utf8")
        if '"time"' not in source:
            source = source.replace("import (", 'import (\n "time"', 1)
        matches = list(re.finditer(r"^.*" + pattern + r".*$", source, re.MULTILINE))
        check(len(matches) == 1, f"Update the probe for {file} at {pattern}")
        line = matches[0]
        at = line.end() if after else line.start()
        changed[file] = source[:at] + "\n" + text + "\n" + source[at:]

    def report(name):
        return f'println("cost.{name}",time.Since(t_{name}).Microseconds())'

    def scope(file, pattern, name):
        timer = f"t_{name}:=time.Now()"
        insert(file, pattern, timer + "; defer func(){" + report(name) + "}()", True)

    def statement(file, pattern, name):
        insert(file, pattern, f"t_{name}:=time.Now()")
        insert(file, pattern, report(name), True)

    sync = "sdk/sync.go"
    scope(sync, r"func \(c \*Client\) Sync\(", "client")
    for name, line in (
        ("inventory", r"listed, localFiles(?:, skipped)?, e := c\.inventory"),
        ("scan", r"localFiles(?:, skipped)?, e = inspect"),
        ("pack", r"p, e := encodePack"),
        ("begin", r"ticket, journal, e := c\.start"),
        ("send", r"plan\.Sent, e = c\.sendFiles(?:WithChunks)?"),
        ("commit", r"rev, e := c\.CommitWith"),
    ):
        statement(sync, line, name)
    scope(sync, r"result, err := c.push\(", "post")

    transfer = "internal/tree/transfer.go"
    scope(transfer, r"func \(t \*Tree\) Put\(", "put")
    scope(transfer, r"func \(x \*Tx\) unpackChecked\(", "unpack")
    scope(transfer, r"func \(t \*Tree\) readPack\(", "zipRead")
    statement(transfer, r"rev, err := x.Commit\(s.Token", "publish")
    insert(transfer, r"workers := min\(.*len\(rows\)", "t_unzip:=time.Now()")
    insert(transfer, r"for _, row := range rows", report("unzip"))
    scope("internal/tree/pages.go", r"func \(x \*Tx\) queuePages\(", "pages")
    blocks = "internal/tree/blocks.go"
    scope(blocks, r"func \(x \*Tx\) chunkBlob\(", "blocks")
    insert(blocks, "type blockWriter struct", "stall time.Duration", True)
    insert(blocks, r"job := w.jobs\[w.done", "ts:=time.Now()", True)
    insert(blocks, r"w.done\+\+", "w.stall+=time.Since(ts)", True)
    insert(blocks, r"w\.FormatVersion = (?:metadataVersion|recipeVersion)", 'println("cost.stall",w.stall.Microseconds())')

    if verify:
        statement(sync, r"rev, err := c\.mergePack", "patch")
        scope("sdk/index.go", r"func \(c \*Client\) remember\(", "index")
        scope("sdk/scan.go", r"func \(b \*scanBatch\) walkDirs\(", "walk")
        scope("sdk/scan.go", r"func inspectEntries\(", "hash")
        scope("sdk/listing.go", r"func walk\(", "list")
        scope("internal/tree/publication.go", r"func \(t \*Tree\) writeContent\(", "write")
        scope("internal/tree/tree.go", r"func \(x \*Tx\) commitWith\(", "commitWith")
        statement("internal/store/store.go", r"err = f\.Sync\(", "fsync")

    output.mkdir(parents=True, exist_ok=False)
    files = {}
    for name, body in changed.items():
        target = output / Path(name).name
        with target.open("w", encoding="utf8", newline="\n") as f:
            f.write(body)
        files[str(repo / name)] = str(target)
    (output / "overlay.json").write_text(json.dumps({"Replace": files}), encoding="utf8")


def cpu_ms(pid):
    # packfsd has no spaces in its process name. Fields 14 and 15 are
    # process user and system CPU ticks on Linux.
    fields = Path(f"/proc/{pid}/stat").read_text().split()
    return sum(map(int, fields[13:15])) * 1000 / os.sysconf("SC_CLK_TCK")


def client_ms():
    import resource

    usage = resource.getrusage(resource.RUSAGE_CHILDREN)
    return (usage.ru_utime + usage.ru_stime) * 1000


def measure(d, binaries, src, index, wall_only, checkout):
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        addr = sock.getsockname()
    host = "%s:%d" % addr
    env = dict(
        os.environ,
        PACKFS_URL="http://" + host,
        PACKFS_TOKEN=secrets.token_hex(24),
        PACKFS_CACHE_DIR=str(d / "cache"),
        HOME=str(d),
        TMPDIR=str(d),
    )

    def cli(*args):
        return subprocess.run(
            [binaries / "packfs", *args], cwd=d, env=env, timeout=180, check=True, capture_output=True
        )

    with (d / "logs").open("wb") as log:
        proc = subprocess.Popen(
            [binaries / "packfsd", "-listen", host, "-data", d / "store"], cwd=d, env=env, stderr=log
        )
        try:
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline:
                check(proc.poll() is None, "server failed to start")
                try:
                    with socket.create_connection(addr, 0.1):
                        break
                except OSError:
                    time.sleep(0.01)
            else:
                raise RuntimeError("server startup timeout")
            server = cpu_ms(proc.pid)
            client = client_ms()
            start = time.perf_counter_ns()
            upload = cli("upload", src, "/")
            wall = (time.perf_counter_ns() - start) / 1e6
            ms = dict(
                wall=round(wall, 3),
                sdkCpu=round(client_ms() - client, 3),
                serverCpu=round(cpu_ms(proc.pid) - server, 3),
            )
            logs = (d / "logs").read_bytes() + upload.stderr
            has_timers = False
            for line in logs.splitlines():
                if line.startswith(b"cost."):
                    has_timers = True
                    key, us = line[5:].decode().split()
                    ms[key] = round(ms.get(key, 0) + int(us) / 1000, 3)
            if wall_only:
                check(not has_timers, "use ordinary binaries for --wall-only")
            else:
                required = {
                    "client",
                    "inventory",
                    "scan",
                    "begin",
                    "send",
                    "commit",
                    "post",
                    "put",
                    "publish",
                    "pages",
                }
                if len(index) == 1:
                    required.update(("blocks", "stall"))
                else:
                    required.update(("pack", "zipRead", "unpack", "unzip"))
                check(required <= ms.keys(), f"missing timers {sorted(required - ms.keys())}")
            listing = json.loads(cli("ls", "/").stdout)
            actual = {x["path"][1:]: x["sha256"] for x in listing["files"] if not x.get("directory")}
            check(
                actual == index and listing["revision"] == json.loads(upload.stdout)["revision"],
                "wrong revision or contents",
            )
            if checkout:
                dest = d / "checkout"
                server = cpu_ms(proc.pid)
                client = client_ms()
                start = time.perf_counter_ns()
                cli("download", "/", dest)
                ms.update(
                    checkout=round((time.perf_counter_ns() - start) / 1e6, 3),
                    checkoutSdkCpu=round(client_ms() - client, 3),
                    checkoutServerCpu=round(cpu_ms(proc.pid) - server, 3),
                )
                verify(dest, index)
            return ms, sum(p.stat().st_size for p in (d / "store").rglob("*") if p.is_file())
        finally:
            proc.terminate()
            proc.wait(10)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    build = commands.add_parser("overlay")
    build.add_argument("repo", type=Path)
    build.add_argument("output", type=Path)
    run = commands.add_parser("run", help="Linux only")
    run.add_argument("data", type=Path)
    run.add_argument("--runs", type=int, default=6)
    run.add_argument("--checkout", action="store_true", help="Time one fresh checkout after listing and verify all files")
    run.add_argument("--wall-only", action="store_true", help="Run ordinary binaries without the overlay")
    run.add_argument("--tools", nargs="+", default=["oldp", "prep", "newp"])
    args = parser.parse_args()
    if args.action == "overlay":
        overlay(args.repo.resolve(), args.output.resolve())
        return
    check(args.runs > 0 and all(t.isalnum() for t in args.tools), "invalid trial parameters")
    data = args.data.resolve()
    hashes = {}
    for label in args.tools:
        binaries = data / (label + "linux")
        digests = {name: hashlib.sha256((binaries / name).read_bytes()).hexdigest()
                   for name in ("packfs", "packfsd")}
        check(digests not in hashes.values(), "duplicate build " + label)
        hashes[label] = digests
    inputs = [json.loads(row) for row in (data / "fixtures.jsonl").read_text().splitlines()]
    with tempfile.TemporaryDirectory(dir=Path.cwd()) as tmp:
        for project in ("codex", "codex-tar"):
            src = Path(tmp) / project
            index = fixture(data, project, src)
            info = next(x for x in inputs if x["project"] == project and x["step"] == 0)
            check(
                hashlib.sha256(json.dumps(index, sort_keys=True).encode()).hexdigest() == info["tree"],
                "fixture hash mismatch",
            )
            for iteration in range(args.runs):
                shift = iteration % len(args.tools)
                for position, label in enumerate(args.tools[shift:] + args.tools[:shift]):
                    with tempfile.TemporaryDirectory(dir=tmp) as case:
                        ms, size = measure(Path(case), data / (label + "linux"), src, index, args.wall_only, args.checkout)
                    row = dict(
                        info,
                        tool=label,
                        sha256=hashes[label],
                        iteration=iteration,
                        position=position,
                        store_bytes=size,
                        ms=ms,
                        listing_verified=True,
                    )
                    if args.checkout:
                        row["checkout_verified"] = True
                    print(json.dumps(row, separators=(",", ":")), flush=True)


if __name__ == "__main__":
    main()
