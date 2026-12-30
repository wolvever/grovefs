"""Compare two PackFS CLIs on a local server or two running v2 servers. Use Python 3.11+."""

import argparse
from contextlib import contextmanager
import hashlib
import json
import os
from pathlib import Path
import random
import re
import secrets
import socket
import statistics
import subprocess
import tempfile
import time
import zipfile


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def fixture(folder):
    folder.mkdir()
    # Fixed paths and bytes keep ZIP size and compression work comparable.
    expected = {}
    for i in range(256):
        name = f"dir{i // 16}/file{i}.txt"
        f = folder / name
        f.parent.mkdir(exist_ok=True)
        expected[name] = (f"record-{i:04d}\n".encode() * 350)[:4096]
        f.write_bytes(expected[name])
    return expected


def verify_tree(folder, expected):
    actual = {p.relative_to(folder).as_posix(): p.read_bytes()
              for p in folder.rglob("*") if p.is_file()}
    require(actual == expected, "checkout mismatch")


def verify_zip(archive, expected):
    with zipfile.ZipFile(archive) as z:
        entries = [p for p in z.infolist() if not p.is_dir()]
        require(len(entries) == len(expected) and
                {p.filename: z.read(p) for p in entries} == expected, "ZIP mismatch")


def trial(cli, work, env, legacy):
    data = fixture(work / "source")
    blob = random.Random(123).randbytes(8 << 20)
    (work / "blob").write_bytes(blob)
    timings = {}

    def run(key, *args):
        start = time.perf_counter_ns()
        label = key or args[0]
        try:
            p = subprocess.run([cli, "--root", "/" + work.name, *args], cwd=work, env=env,
                               timeout=120, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        except subprocess.TimeoutExpired:
            raise RuntimeError(f"{label} timed out") from None
        elapsed = (time.perf_counter_ns() - start) / 1e6
        require(p.returncode == 0, f"{label} failed with exit code {p.returncode}")
        if key:
            timings[key] = round(elapsed, 3)
        return json.loads(p.stdout) if p.stdout else None

    def save(key, remote, dst, *flags, expected=data):
        args = ["export", remote, dst] if legacy else ["download", remote, dst, "--zip"]
        run(key, *args, *flags)
        verify_zip(work / dst, expected)

    rev = run("upload", "upload", "source", "/src")["revision"]
    unchanged = run("no_change", "sync", "source", "/src")
    require(unchanged["sent"] == 0 and unchanged["revision"] == rev, "unchanged sync wrote data")
    run("download", "download", "/src", "checkout")
    verify_tree(work / "checkout", data)
    name = "dir0/file0.txt"
    (work / "source" / name).write_bytes(b"edited\n")
    edit = run("push_edit", "sync", "source", "/src", "--base", rev)
    require(edit["changed"] == 1 and edit["revision"] != rev, "unexpected edit plan")
    pull = run("pull_edit", "sync", "checkout", "/src", "--pull")
    require(pull["changed"] == 1, "unexpected pull plan")
    verify_tree(work / "checkout", {**data, name: b"edited\n"})
    save("zip", "/src", "original.zip", "--revision", rev)
    args = ["import", "original.zip", "/src"] if legacy else ["upload", "original.zip", "/src", "--extract"]
    run(None, "touch", "/src/extra")
    run("merge", *args)
    save(None, "/src", "merged.zip", expected={**data, "extra": b""})
    run("replace", *args, "--overwrite")
    save(None, "/src", "restored.zip")
    sent = run("multipart", "upload", "blob", "/blob", "--part-mib", "5")
    require(sent["blobs"] == 2 and sent["sent"] == len(blob), "expected a two-part upload")
    run("blob_read", "download", "/blob", "received")
    require(hashlib.sha256((work / "received").read_bytes()).digest() ==
            hashlib.sha256(blob).digest(), "blob mismatch")
    return timings


def loopback_url(value):
    match = re.fullmatch(r"http://127\.0\.0\.1:([1-9][0-9]{0,4})", value)
    if not match or int(match[1]) > 65535:
        raise argparse.ArgumentTypeError("expected http://127.0.0.1:<port>")
    return value


@contextmanager
def endpoints(args, tmp):
    env = dict(os.environ, PACKFS_API_VERSION="v2", GOMAXPROCS="4",
               TMP=str(tmp), TEMP=str(tmp), TMPDIR=str(tmp))
    if args.server is None:
        yield {side: dict(env, PACKFS_URL=url)
               for side, url in (("before", args.before_url), ("after", args.after_url))}
        return
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        addr = sock.getsockname()
    host = f"127.0.0.1:{addr[1]}"
    env.update(PACKFS_URL="http://" + host, PACKFS_TOKEN=secrets.token_hex(24))
    server = subprocess.Popen([args.server, "-listen", host, "-data", str(tmp / "store")],
                              cwd=tmp, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(200):
            require(server.poll() is None, "server exited")
            try:
                with socket.create_connection(addr, timeout=1):
                    break
            except OSError:
                time.sleep(0.05)
        else:
            raise RuntimeError("local server did not start")
        yield {"before": env, "after": env}
    finally:
        server.terminate()
        server.wait(timeout=10)


def compare(args, tmp):
    pairs = []
    with endpoints(args, tmp) as envs:
        for i in range(1 if args.no_warmup else 0, args.pairs + 1):
            row = {}
            for build in (("before", "after") if i % 2 else ("after", "before")):
                with tempfile.TemporaryDirectory(dir=tmp) as case:
                    work = Path(case)
                    client = dict(envs[build], PACKFS_CACHE_DIR=str(work / "cache"))
                    row[build] = trial(getattr(args, build), work, client,
                                       build == "before" and args.legacy_before)
            if i:
                pairs.append(row)
                print(json.dumps({"pair": i, "ms": row}), flush=True)
    for name in pairs[0]["before"]:
        old, new = ([r[k][name] for r in pairs] for k in ("before", "after"))
        ratio = statistics.median(y / x for x, y in zip(old, new))
        print(json.dumps({"op": name, "before_ms": statistics.median(old),
                          "after_ms": statistics.median(new), "paired_pct": round(100 * (ratio - 1), 2)}))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for option in ("before", "after", "scratch", "server"):
        parser.add_argument("--" + option, required=option != "server",
                            type=lambda x: Path(x).resolve(strict=True))
    for side in ("before", "after"):
        parser.add_argument(f"--{side}-url", type=loopback_url,
                            help="Running v2 server. Supply both URLs and set PACKFS_TOKEN. "
                                 "Use disposable storage and clean it up after the run.")
    parser.add_argument("--no-warmup", action="store_true",
                        help="Skip the unmeasured pair and run the baseline first")
    parser.add_argument("--pairs", type=int, default=10)
    parser.add_argument("--legacy-before", action="store_true",
                        help="The baseline CLI uses separate ZIP commands")
    options = parser.parse_args()
    if options.server is None:
        if not options.before_url or not options.after_url:
            parser.error("supply --server or both --before-url and --after-url")
        if not os.getenv("PACKFS_TOKEN", "").strip():
            parser.error("set PACKFS_TOKEN for running servers")
    elif options.before_url or options.after_url:
        parser.error("--server cannot be combined with --before-url or --after-url")
    elif not options.legacy_before:
        require(hashlib.sha256(options.before.read_bytes()).digest() !=
                hashlib.sha256(options.after.read_bytes()).digest(), "duplicate client binaries")
    require(options.pairs > 0, "--pairs must be positive")
    with tempfile.TemporaryDirectory(dir=options.scratch) as tmpdir:
        compare(options, Path(tmpdir))
