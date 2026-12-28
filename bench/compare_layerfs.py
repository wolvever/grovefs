"""Compare Linux CLIs on the step-0 trees from compare_projects.py."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import tarfile
import tempfile
import time


def check(ok, message):
    if not ok:
        raise RuntimeError(message)


def verify(root, expected):
    files = {p.relative_to(root).as_posix(): hashlib.sha256(p.read_bytes()).hexdigest()
             for p in root.rglob("*") if p.is_file()}
    check(files == expected, f"file mismatch: {len(files)}/{len(expected)}")


def fixture(data, project, src):
    prefix = data / "fixtures" / project
    expected = json.loads((prefix / "0.json").read_text())
    with tarfile.open(prefix / "0.tar") as archive:
        for member in archive:
            if not member.isfile():
                continue
            path = (src / member.name).resolve()
            check(path.is_relative_to(src) and member.name in expected, "unsafe input")
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(archive.extractfile(member).read())
            os.utime(path, (1600000000, 1600000000))
    verify(src, expected)
    return expected


def trial(work, binary, label, src, index, info, iteration, position):
    layer = label == "layerfs"
    env = dict(os.environ, HOME=str(work), TMPDIR=str(work),
               XDG_CACHE_HOME=str(work / "cache"), XDG_CONFIG_HOME=str(work / "conf"),
               XDG_RUNTIME_DIR=str(work))
    store = work / "store"
    dest = work / "checkout"
    metrics = {}
    project, branch = "demo/web", "work"
    name = next(k for k in sorted(index, key=lambda k: (k != "README.md", k))
                if k.endswith(".md") and 100 < (src / k).stat().st_size < 24000)
    path = "/" + name
    original = (src / name).read_bytes()
    change = work / "edit"
    change.write_bytes(original + b"\nLayer comparison.\n")
    expected = dict(index)
    expected[name] = hashlib.sha256(change.read_bytes()).hexdigest()

    def call(op, *args):
        start = time.perf_counter_ns()
        result = subprocess.run([binary, *args, *(["--json"] if layer else [])],
                                cwd=work, env=env, capture_output=True, timeout=240)
        ms = (time.perf_counter_ns() - start) / 1e6
        check(result.returncode == 0, (op, result.stderr[:400], result.stdout[:300]))
        if op:
            metrics.setdefault(op, []).append(round(ms, 3))
        if args[0] == "cat" or label == "kopia" and "--json" not in args:
            return result.stdout
        return json.loads(result.stdout)

    daemon = None
    try:
        verify(src, index)
        if label == "kopia":
            env.update(KOPIA_CONFIG_PATH=str(work / "repo.conf"),
                       KOPIA_PASSWORD=secrets.token_hex(24), KOPIA_LOG_DIR=str(work / "log"),
                       KOPIA_CACHE_DIRECTORY=str(work / "cache"))
            call(None, "repository", "create", "filesystem", "--path=" + str(store),
                 "--no-persist-credentials")
            for i in range(4):
                snapshot = call("unchanged" if i else "first", "snapshot", "create", src,
                                "--json", "--no-progress")
                obj = snapshot["rootEntry"]["obj"]
                stats = snapshot.get("stats", {})
                summary = snapshot["rootEntry"].get("summ", {})
                check(not (snapshot.get("incomplete") or stats.get("errorCount")
                           or stats.get("ignoredErrorCount") or summary.get("numFailed"))
                      and summary.get("files", stats.get("fileCount")) == len(index),
                      "incomplete snapshot")
                if i == 0:
                    first = obj
                check(obj == first, "changed snapshot contents")
            call("checkout", "snapshot", "restore", first, dest)
            verify(dest, index)
            return dict(info, tool=label, iteration=iteration, position=position,
                        ms=metrics, verified=True)
        if layer:
            env["LAYERFS_ROOT"] = str(store)
            env["LAYERFS_CALLER"] = "bench"
            call(None, "home", "init")
            call(None, "store", "create", "demo")
            first = call("first", "project", "init", project, src)["commit"]
            call("fork", "branch", "fork", project, branch, "main")
        else:
            with socket.socket() as port:
                port.bind(("127.0.0.1", 0))
                address = port.getsockname()
            host = "%s:%d" % address
            env.update(PACKFS_URL="http://" + host, PACKFS_TOKEN=secrets.token_hex(24),
                       PACKFS_CACHE_DIR=str(work / "cache"))
            extra = ["-group-pages"] if label == "grouped" else []
            daemon = subprocess.Popen([binary.with_name("packfsd"), "-listen", host,
                                       "-data", store, *extra], cwd=work, env=env)
            for _ in range(300):
                check(daemon.poll() is None, "packfsd failed to start")
                try:
                    with socket.create_connection(address, 0.1):
                        break
                except OSError:
                    time.sleep(0.02)
            result = call("first", "upload", src, "/")
            first = result["revision"]
            for _ in range(3):
                plan = call("unchanged", "sync", src, "/", "--delete")
                check(plan["revision"] == first and plan["changed"] == plan["removed"]
                      == plan["sent"] == 0, "unexpected upload")

        def read(at):
            if layer:
                return call("past" if at else "read", "file", "read", project, branch, path,
                            *(["--at", first] if at else []))["text"].encode()
            return call("past" if at else "read", "cat", path,
                        *(["--revision", first] if at else []))

        for _ in range(3):
            stat = (call("stat", "file", "stat", project, branch, path) if layer
                    else call("stat", "stat", path))
            check(stat["size"] == len(original), "stat mismatch")
            check(read(False) == original, "read mismatch")
        if layer:
            last = call("edit", "file", "write", project, branch, path,
                        "--from", change, "-m", "edit")["commit"]
            diff = call("diff", "commit", "diff", project, branch, "--from", first)
            history = call("history", "commit", "list", project, branch)
        else:
            last = call("edit", "upload", change, path)["revision"]
            diff = call("diff", "changes", "/", first)
            history = call("history", "revision", "list")
        check(first != last and name in str(diff) and first in str(history)
              and last in str(history), ("history mismatch", str(history)[:210], str(diff)[:250]))
        check(read(True) == original, "history read mismatch")
        if layer:
            call("checkout", "project", "export", project, dest, "--branch", branch)
        else:
            call("checkout", "download", "/", dest)
        verify(dest, expected)
        files = [p for p in store.rglob("*") if p.is_file()]
        check(len(files) > 0, "missing store")
        return dict(info, tool=label, iteration=iteration, position=position, file=name,
                    ms=metrics, store_bytes=sum(p.stat().st_size for p in files),
                    store_files=len(files), pages=sum("pages" in p.parts for p in files),
                    verified=True)
    finally:
        if daemon is not None:
            daemon.terminate()
            daemon.wait(timeout=15)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("data", type=Path, help="inputs with fixtures, fixtures.jsonl and binaries")
    parser.add_argument("--projects", nargs="+", default=["base-go", "toolworker", "codex"])
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--tools", nargs="+", choices=["old", "new", "grouped", "layerfs", "kopia"],
                        default=["old", "new", "grouped", "layerfs"])
    args = parser.parse_args()
    data = args.data.resolve()
    rows = [json.loads(line) for line in (data / "fixtures.jsonl").read_text().splitlines()]
    with tempfile.TemporaryDirectory(dir=Path.cwd()) as tmp:
        root = Path(tmp)
        binaries = {}
        for label in args.tools:
            home = root / label
            home.mkdir()
            files = [label] if label in ("layerfs", "kopia") else ["packfs", "packfsd"]
            for name in files:
                src = data if label in ("layerfs", "kopia") else data / ("oldlinux" if label == "old" else "newlinux")
                shutil.copyfile(src / name, home / name)
                (home / name).chmod(0o700)
            binaries[label] = home / files[0]
        for project in args.projects:
            info = next(r for r in rows if r["project"] == project and r["step"] == 0)
            src = root / ("src-" + project)
            check(src.resolve().parent == root, "invalid fixture name")
            index = fixture(data, project, src)
            for i in range(args.runs):
                shift = i % len(args.tools)
                for j, label in enumerate(args.tools[shift:] + args.tools[:shift]):
                    with tempfile.TemporaryDirectory(dir=root) as case:
                        row = trial(Path(case), binaries[label], label, src, index, info, i, j)
                        print(json.dumps(row, separators=(",", ":")), flush=True)
            verify(src, index)


if __name__ == "__main__":
    main()
