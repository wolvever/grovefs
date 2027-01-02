"""Compare local CLI workflows on regular files from pinned GitHub trees.

Requires Python 3.11+, requests and psutil. Keep scratch outside all source repositories.
Runs no project code. Scratch must be private because it contains disposable stores.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path as P, PurePosixPath
import secrets
import shutil
import socket
import sys
import subprocess as sp
import tarfile
import time
import zipfile
import zlib
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from urllib.parse import quote

import psutil
import requests

# name -> GitHub repository, tip, number of first-parent changes
PROJECTS = {
    "base-go": ("wolvever/base-go", "2254239ba1e40f66dc10634d863022133e669930", 2),
    "durabletask-python": ("microsoft/durabletask-python", "cdd6797932ca5bf202c178f7e057b44fd5ee54f0", 0),
    "skill-cli": ("wolvever/skill-cli", "20afa65f131da1271fa97190afd687f92ca819e3", 3),
    "toolworker": ("wolvever/toolworker", "17526236a0c936b92aeea3ff931d4f79d7509d8c", 3),
    "codex": ("openai/codex", "c4c02a3b7aadb7e6ad5b2ad1f27c0851dc80943b", 3),
}
TOOLS = ["packfs", "rclone", "juicefs", "restic", "kopia"]


def check(ok, message):
    if not ok:
        raise ValueError(message)


def command(args):
    tokens = [v.as_posix() if isinstance(v, P) else str(v) for v in args]
    if options.fastsh:
        return [options.fastsh, "run", sp.list2cmdline(tokens)]
    return tokens


def cli(*args, cwd=None):
    p = sp.run(command(args), cwd=cwd or case, capture_output=True, timeout=900)
    if p.returncode:
        if args[0] == "juicefs" and "sync" in args:
            # The final summary can hide the path and error from a failed object.
            (case / "sync-error.log").write_bytes(p.stderr)
        raise sp.CalledProcessError(p.returncode, P(args[0]).name)
    return p.stdout


def digest(data):
    return hashlib.sha256(data).hexdigest()


def fingerprint(tree):
    return digest(json.dumps(tree, sort_keys=True).encode())


def files(root):
    return {f.relative_to(root).as_posix(): digest(f.read_bytes())
            for f in root.rglob("*") if f.is_file()}


def free():
    check(shutil.disk_usage(scratch).free >= 6 << 30, "need 6 GiB free")


def emit(path, row):
    with path.open("a", encoding="utf8") as f:
        print(json.dumps(row, ensure_ascii=True), file=f, flush=True)


def prepare(name):
    repo, tip, count = PROJECTS[name]
    path = (options.repos / name).resolve()
    check(path.parent == options.repos and (path / ".git").exists(), "missing " + name)
    folder = scratch / "fixtures" / name
    folder.mkdir(parents=True, exist_ok=True)
    ids = cli("git", "rev-list", "--first-parent", "-" + str(count + 1), tip, cwd=path).decode().splitlines()[::-1]
    check(len(ids) == count + 1 and ids[-1] == tip, "incomplete history")
    previous = {}
    for n, rev in enumerate(ids):
        free()
        tar = folder / f"{n}.tar"
        cli("git", "archive", "--format=tar", "--output=" + tar.as_posix(), rev, cwd=path)
        index = {}
        size = compressed = 0
        sizes = []
        directories = set()
        skip = 0
        names = set()
        with tarfile.open(tar) as ar:
            for m in ar:
                if not m.isfile():
                    skip += int(not m.isdir())
                    continue
                p = PurePosixPath(m.name)
                check(not p.is_absolute() and ".." not in p.parts and "\\" not in m.name and ":" not in m.name and ".git" not in p.parts, "unsafe archive path")
                check(m.name.casefold() not in names, "case alias " + m.name)
                names.add(m.name.casefold())
                data = ar.extractfile(m).read()
                index[m.name] = digest(data)
                sizes.append(m.size)
                compressed += len(zlib.compress(data, 1))
                directories.update(p.parents[:-1])
                size += m.size
        (folder / f"{n}.json").write_text(json.dumps(index), encoding="utf8")
        changed = [k for k in index if previous.get(k) != index[k]]
        sizes.sort()
        row = dict(project=name, repo="https://github.com/" + repo, commit=rev,
                   step=n, files=len(index), bytes=size, tree=fingerprint(index),
                   changed=len(changed), removed=len(previous.keys() - index.keys()), skipped=skip)
        emit(scratch / "fixtures.jsonl", dict(row, directories=len(directories), zlib1Bytes=compressed,
             fileBytes=dict(min=sizes[0], median=sizes[(len(sizes)-1)//2],
                            p95=sizes[(len(sizes)*95-1)//100], max=sizes[-1])))
        if name == "codex":
            emit(scratch / "fixtures.jsonl", dict(row, project="codex-tar", files=1,
                 bytes=tar.stat().st_size, changed=1, removed=0, skipped=0,
                 tree=fingerprint({"source.tar": digest(tar.read_bytes())})))
        previous = index
        print(name, n, len(index), size, len(changed), flush=True)


def checkout(name, n, src, prev, data=None):
    if data is None:
        free()
        data = scratch
    folder = data / "fixtures" / name.removesuffix("-tar")
    tar = folder / f"{n}.tar"
    src.mkdir(exist_ok=True)
    if name.endswith("-tar"):
        shutil.copyfile(tar, src / "source.tar")
        return files(src)
    index = json.loads((folder / f"{n}.json").read_text())
    for k in prev.keys() - index.keys():
        (src / k).unlink()
    with tarfile.open(tar) as ar:
        for m in ar:
            if not m.isfile() or prev.get(m.name) == index[m.name]:
                continue
            dest = (src / m.name).resolve()
            check(dest.is_relative_to(src), "bad destination")
            dest.parent.mkdir(exist_ok=True, parents=True)
            dest.write_bytes(ar.extractfile(m).read())
    return index


def execute():
    if options.model:
        check(not (scratch / "model.jsonl").exists(), "model output exists")
        model()
        return
    if options.prepare:
        check(not (scratch / "fixtures").exists() and not (scratch / "fixtures.jsonl").exists(),
              "use new scratch for fixture preparation")
        for name in options.projects:
            prepare(name)
        return
    records = scratch / (options.label + ".jsonl")
    shared = scratch / (options.label + "-shared")
    check(options.label not in ("fixtures", "model") and not records.exists()
          and not shared.exists() and not shared.is_symlink(), "choose a new run label")
    if options.first_pairs:
        first_uploads(records, shared)
        return
    if options.juicefs_check:
        check(1 <= options.juicefs_check <= 100, "use 1 to 100 pairs")
        check_juicefs(records)
        return
    if options.live:
        check(len(options.projects) == 1 and options.projects[0] in PROJECTS, "choose one source fixture")
        live()
        return
    for name in options.projects:
        for tool in options.tools:
            compare(name, tool)
    if shared.exists() and not options.keep:
        check(shared.resolve().parent == scratch, "source path")
        shutil.rmtree(shared)
    if any(not json.loads(line)["ok"] for line in records.read_text().splitlines()):
        raise SystemExit(1)


def main():
    global options, scratch, case
    parser = argparse.ArgumentParser()
    parser.add_argument("--scratch", type=P, required=True)
    parser.add_argument("--repos", type=P, required=True)
    parser.add_argument("--fastsh")
    parser.add_argument("--live", action="store_true")
    parser.add_argument("--first-pairs", type=int,
                        help="alternate first writes and --repeat unchanged runs in new stores")
    parser.add_argument("--fresh-source", action="store_true",
                        help="extract the tree before each first write, without reading it back first")
    parser.add_argument("--kopia-deflate", action="store_true",
                        help="use Kopia deflate-best-speed from 256 bytes and eight parallel readers")
    parser.add_argument("--juicefs-check", type=int, default=0, help="compare fresh base-go writes with one and four threads")
    parser.add_argument("--model", action="store_true")
    parser.add_argument("--prepare", action="store_true")
    parser.add_argument("--projects", nargs="+", default=list(PROJECTS))
    parser.add_argument("--tools", nargs="+", choices=TOOLS)
    parser.add_argument("--label", default="run")
    parser.add_argument("--repeat", type=int, default=3)
    parser.add_argument("--bin", action="append", default=[])
    parser.add_argument("--previous-client", type=P,
                        help="also restore the same tip with a previous packfs executable")
    parser.add_argument("--scale", action="store_true",
                        help="reuse the source tree, restore only the tip. Use --first-pairs for first-write comparisons")
    parser.add_argument("--extra", action="store_true")
    parser.add_argument("--keep", action="store_true")
    options = parser.parse_args()
    if options.first_pairs is not None:
        check(1 <= options.first_pairs <= 100, "use 1 to 100 pairs")
        options.tools = options.tools or ["packfs", "kopia"]
        check(sorted(options.tools) == ["kopia", "packfs"], "--first-pairs requires PackFS and Kopia")
    else:
        options.tools = options.tools or TOOLS
    if options.previous_client:
        options.previous_client = options.previous_client.resolve(strict=True)
        check(options.scale and "packfs" in options.tools, "--previous-client requires a PackFS scale run")
    os.environ["PATH"] = os.pathsep.join([*options.bin, os.environ["PATH"]])
    options.repos = options.repos.resolve()
    case = scratch = options.scratch.resolve(strict=True)
    check(all(n in PROJECTS or n == "codex-tar" for n in options.projects), "unknown fixture")
    check(not options.prepare or "codex-tar" not in options.projects, "prepare codex for codex-tar")
    check(options.repeat >= 1, "need at least one unchanged run")
    check(options.label.replace("-", "").isalnum(), "invalid label")
    for key in ["TMP", "TEMP", "HOME", "USERPROFILE", "LOCALAPPDATA", "APPDATA", "XDG_CACHE_HOME", "XDG_CONFIG_HOME"]:
        os.environ[key] = str(scratch)
    check(sum([options.scale, options.prepare, options.live, options.model, options.extra,
               bool(options.juicefs_check), bool(options.first_pairs)]) <= 1,
          "choose one test mode")
    check(options.first_pairs or not (options.fresh_source or options.kopia_deflate),
          "--fresh-source and --kopia-deflate require --first-pairs")
    check(not options.scale or (len(options.projects) == 1 and not options.extra), "scale requires one fixture and no extras")
    execute()


def address():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return "127.0.0.1:" + str(s.getsockname()[1])


@contextmanager
def daemon(addr, *args):
    with (case / "daemon.log").open("ab") as log:
        p = sp.Popen(command(args), cwd=case, stdout=log, stderr=log)
        try:
            for _ in range(200):
                check(p.poll() is None, "service exited")
                try:
                    with socket.create_connection(("127.0.0.1", int(addr.split(":")[1])), timeout=.2):
                        break
                except OSError:
                    time.sleep(.05)
            else:
                raise TimeoutError("startup")
            yield
        finally:
            stop(p, args[0])


def stop(p, name):
    if p.poll() is not None:
        return
    for child in psutil.Process(p.pid).children(recursive=True):
        if child.name().lower().removesuffix(".exe") == name:
            child.terminate()
    try:
        p.wait(timeout=1)
    except sp.TimeoutExpired:
        p.terminate()
        p.wait(timeout=5)


@contextmanager
def backend(tool):
    if tool == "packfs":
        addr = address()
        os.environ.update(PACKFS_URL="http://" + addr, PACKFS_TOKEN=secrets.token_hex(24),
                          PACKFS_CACHE_DIR=str(case / "cache"))
        with daemon(addr, "packfsd", "-listen", addr, "-data", "store"):
            yield
        return
    if tool == "rclone":
        (case / "empty.conf").write_text("")
        os.environ.update(RCLONE_CONFIG=str(case / "empty.conf"), RCLONE_CACHE_DIR=str(case / "cache"))
        cli("rclone", "mkdir", "store")
    elif tool == "juicefs":
        os.environ["jtest"] = "sqlite3:///" + (case / "meta.db").as_posix()
        cli("juicefs", "--no-agent", "format", "--storage", "file", "--trash-days", "0",
            "--bucket", (case / "store").as_posix() + "/", os.environ["jtest"], "bench-vol")
    elif tool == "kopia":
        os.environ.update(KOPIA_CONFIG_PATH=str(case / "repo.conf"),
                          KOPIA_PASSWORD=secrets.token_hex(24), KOPIA_LOG_DIR=str(case / "log"),
                          KOPIA_CACHE_DIRECTORY=str(case / "cache"))
        flags = {"win32": ["--no-use-credential-manager"], "darwin": ["--no-use-keychain"]}
        cli("kopia", "repository", "create", "filesystem", "--path=" + (case / "store").as_posix(),
            "--no-persist-credentials", *flags.get(sys.platform, []))
    elif tool == "restic":
        os.environ.update(RESTIC_PASSWORD=secrets.token_hex(24), RESTIC_CACHE_DIR=str(case / "cache"))
        cli("restic", "-r", "store", "init")
    yield


def verify(root, expected):
    got = files(root)
    if got != expected:
        raise ValueError("tree mismatch, missing %d extra %d different %d" % (
            len(expected.keys() - got.keys()), len(got.keys() - expected.keys()),
            sum(got[k] != expected[k] for k in got.keys() & expected.keys())))


def kopia_result(data, count):
    result = json.loads(data)
    stats = result.get("stats", {})
    root = result["rootEntry"]
    summary = root.get("summ", {})
    check(not (result.get("incomplete") or stats.get("errorCount") or
               stats.get("ignoredErrorCount") or summary.get("numFailed")), "incomplete Kopia snapshot")
    # The create command can omit stats even when the root has a complete summary.
    files_saved = summary.get("files", stats.get("fileCount"))
    check(files_saved == count, f"Kopia saved {files_saved} files, expected {count}")
    return root["obj"], files_saved


def verify_archive(f, expected):
    with zipfile.ZipFile(f) as z:
        items = [m for m in z.infolist() if not m.is_dir()]
        check(len(items) == len(expected) and
              {m.filename: digest(z.read(m)) for m in items} == expected, "bad archive")


def read_source(root, expected):
    # A full restore of the previous trial can evict the input from the OS cache.
    # Give each CLI the same read immediately before starting its clock.
    def check_file(name):
        check(digest((root / name).read_bytes()) == expected[name], f"source changed: {name}")

    start = time.perf_counter()
    with ThreadPoolExecutor(max_workers=8) as pool:
        for _ in pool.map(check_file, sorted(expected)):
            pass
    return round(1000 * (time.perf_counter() - start), 3)


def first_uploads(records, shared):
    global case
    check(len(options.projects) == 1, "select one project")
    name = options.projects[0]
    check(name in PROJECTS, "choose a directory fixture")
    if not options.fresh_source:
        expected = checkout(name, 0, shared, {})
    for pair in range(options.first_pairs):
        order = options.tools if pair % 2 == 0 else reversed(options.tools)
        for pos, tool in enumerate(order):
            free()
            case = (scratch / f"{options.label}-{pair}-{tool}").resolve()
            check(case.parent == scratch, "case path")
            case.mkdir()
            src = case / "src" if options.fresh_source else shared
            with backend(tool):
                if tool == "kopia":
                    check(not json.loads(cli("kopia", "snapshot", "list", "--json")), "existing snapshot")
                    args = ["kopia", "snapshot", "create", src, "--json", "--no-progress"]
                    if options.kopia_deflate:
                        cli("kopia", "policy", "set", "--global", "--compression=deflate-best-speed",
                            "--compression-min-size=256")
                        args.append("--parallel=8")
                else:
                    check(not json.loads(cli("packfs", "revision", "list")), "existing revision")
                    args = ["packfs", "upload", src, "/"]
                read_ms = None
                if options.fresh_source:
                    expected = checkout(name, 0, src, {})
                else:
                    read_ms = read_source(src, expected)
                start = time.perf_counter()
                data = cli(*args)
                ms = 1000 * (time.perf_counter() - start)
                size = sum(p.stat().st_size for p in (case / "store").rglob("*") if p.is_file())
                if tool == "kopia":
                    revision, _ = kopia_result(data, len(expected))
                    repeat = args
                else:
                    revision = json.loads(data)["revision"]
                    repeat = ["packfs", "sync", src, "/", "--delete"]
                unchanged = []
                for _ in range(options.repeat):
                    start = time.perf_counter()
                    out = cli(*repeat)
                    unchanged.append(round(1000 * (time.perf_counter() - start), 3))
                    if tool == "kopia":
                        check(kopia_result(out, len(expected))[0] == revision, "snapshot root changed")
                    else:
                        result = json.loads(out)
                        check(result["revision"] == revision and
                              all(result[k] == 0 for k in ("sent", "changed", "removed", "bytes")),
                              "unchanged sync wrote data")
                archive = case / "first.zip"
                if tool == "kopia":
                    cli("kopia", "snapshot", "restore", revision, archive, "--mode=zip-nocompress")
                else:
                    cli("packfs", "download", "/", archive, "--zip", "--revision", revision)
                verify_archive(archive, expected)
                emit(records, dict(project=name, tool=tool, operation="first", step=0, pair=pair,
                                   position=pos, freshSource=options.fresh_source, kopiaDeflate=options.kopia_deflate,
                                   ms=round(ms, 3), repeatMs=unchanged, sourceReadMs=read_ms,
                                   storeBytes=size, verified=len(expected),
                                   tree=fingerprint(expected), ok=True))
            if not options.keep:
                shutil.rmtree(case)
    if not options.keep and not options.fresh_source:
        shutil.rmtree(shared)


def compare(name, tool):
    global case
    case = (scratch / (options.label + "-" + name + "-" + tool)).resolve()
    check(case.parent == scratch, "case path")
    case.mkdir()
    src = case / "src"
    records = scratch / (options.label + ".jsonl")
    print(name, tool, flush=True)
    step = 0
    index = {}
    phase = "init"
    start = time.perf_counter()
    base = latest = None
    shared = scratch / (options.label + "-shared")

    def timed(op, call, *args, validate=None, batch=None):
        nonlocal phase, start
        phase = op
        start = time.perf_counter()
        data = call(*args)
        ms = (time.perf_counter() - start) * 1000
        stats = validate(data) if validate else {}
        emit(records, dict(project=name, tool=tool, operation=op, step=step,
                           ms=round(ms, 3), ok=True, **(stats or {}), **(batch or {})))
        return data

    def write(op):
        def parse(data):
            nonlocal latest
            if tool == "packfs":
                result = json.loads(data)
                latest = result["revision"]
                return {k: v for k, v in result.items() if isinstance(v, (int, float))}
            if tool == "restic":
                result = json.loads(data.splitlines()[-1])
                latest = result["snapshot_id"]
                return {"addedPacked": result.get("data_added_packed"), "files": result["total_files_processed"]}
            if tool == "kopia":
                latest, saved = kopia_result(data, len(index))
                return {"files": saved}
        commands = {
            "packfs": ["packfs", "upload", "src", "/"] if op == "first" else ["packfs", "sync", "src", "/", "--delete"],
            "rclone": ["rclone", "sync", "--checksum", "--create-empty-src-dirs", "--transfers", "4", "src/", "store/"],
            "juicefs": ["juicefs", "--no-agent", "sync", "--threads", "4", "--dirs", "--check-all", "--delete-dst", "src/", "jfs://jtest/"],
            "restic": ["restic", "-r", "store", "backup", "src", "--json"],
            "kopia": ["kopia", "snapshot", "create", "src", "--json", "--no-progress"],
        }
        timed(op, cli, *commands[tool], validate=parse, batch={"tree": fingerprint(index)})

    def restore(op, rev, expected):
        dest = case / op
        commands = {
            "packfs": ["packfs", "download", "/", dest, "--revision", rev],
            "rclone": ["rclone", "copy", "store/", dest, "--transfers", "4"],
            "juicefs": ["juicefs", "--no-agent", "sync", "--threads", "4", "--dirs", "jfs://jtest/", dest.as_posix() + "/"],
            "restic": ["restic", "-r", "store", "restore", rev, "--target", dest],
            "kopia": ["kopia", "snapshot", "restore", rev, dest],
        }
        timed(op, cli, *commands[tool], validate=lambda _: verify(dest / "src" if tool == "restic" else dest, expected),
              batch={"verified": len(expected), "tree": fingerprint(expected)})

    try:
        free()
        if options.scale and shared.is_dir():
            shared.rename(src)
            index = files(src)
            start = time.perf_counter()
        with backend(tool):
            emit(records, dict(project=name, tool=tool, operation="init", step=0, ok=True,
                               ms=round(1000 * (time.perf_counter() - start), 3)))
            for step in range(PROJECTS[name.removesuffix("-tar")][2] + 1):
                phase = "checkout"
                index = checkout(name, step, src, index)
                if step == 0:
                    first = index.copy()
                    write("first")
                    base = latest
                    for _ in range(options.repeat):
                        write("noop")
                else:
                    write("history")
            restore("download", latest, index)
            if tool == "packfs" and options.previous_client:
                other = case / "previous"
                timed("previous-client", cli, options.previous_client, "download", "/", other, "--revision", latest,
                      validate=lambda _: verify(other, index),
                      batch={"verified": len(index), "tree": fingerprint(index)})
            if options.scale:
                src.rename(shared)
            else:
                path = min((k for k in index if (src / k).stat().st_size > 0),
                           key=lambda k: (k.lower() != "readme.md", len(k), k))
                data = (src / path).read_bytes()
                data = data[:len(data)//2] + bytes([data[len(data)//2] ^ 1]) + data[len(data)//2+1:]
                (src / path).write_bytes(data)
                index[path] = digest(data)
                write("one-byte")
                restore("edited", latest, index)
                if base:
                    restore("historical", base, first)
            store_files = [p for p in (case / "store").rglob("*") if p.is_file()]
            store_files += list(case.glob("meta.db*"))
            emit(records, dict(project=name, tool=tool, step=step, operation="footprint", ok=True,
                               objects=len(store_files), bytes=sum(p.stat().st_size for p in store_files)))
            if options.extra:
                extras(tool, timed, path, data, base, latest, first, index)
    except Exception as e:
        details = {"toolExit": e.returncode} if isinstance(e, sp.CalledProcessError) else {}
        emit(records, dict(project=name, tool=tool, operation=phase, step=step, ok=False,
                           elapsedMs=round(1000 * (time.perf_counter() - start), 3),
                           error=type(e).__name__, **details))
        print("FAILED", name, tool, phase, type(e).__name__, flush=True)
        return
    if not options.keep:
        shutil.rmtree(case)



def packfs_http(http):
    http.headers.update({"Authorization": "Bearer " + os.environ["PACKFS_TOKEN"],
                         "X-PackFS-Root": "/"})
    return os.environ["PACKFS_URL"] + "/api/v2/", "files/content"


def extras(tool, timed, path, data, base, latest, first, index):
    def t(op, *args, validate=None):
        return timed(op, cli, *args, validate=validate)

    def same(b):
        check(digest(b) == index[path], "wrong file content")

    def warm(addr=None, auth=None):
        with requests.Session() as http:
            http.trust_env = False
            http.auth = auth
            if tool == "packfs":
                root, content = packfs_http(http)
            else:
                root = "http://" + addr + "/"

            def request(method, name, body=None, dest=None, depth="0"):
                headers = {"Depth": depth} if method == "PROPFIND" else {}
                if dest:
                    headers["Destination"] = root + dest
                res = http.request(method, root + name, headers=headers, data=body,
                                   allow_redirects=False, timeout=45)
                check(200 <= res.status_code < 300, f"{method} {res.status_code}")
                return res.content

            if tool == "packfs":
                get = ("GET", content + "?path=" + quote("/" + path))
                stat = ("GET", "files/stat?path=" + quote("/" + path))
            else:
                get = ("GET", quote(path))
                stat = ("PROPFIND", quote(path))
            same(request(*get))
            request(*stat)
            for _ in range(15):
                timed("http-stat", request, *stat)
                timed("http-read", request, *get, validate=same)
            if tool == "juicefs":
                timed("list", request, "PROPFIND", "", None, None, "infinity")
                timed("mkdir", request, "MKCOL", "ops/")
                timed("touch", request, "PUT", "ops/new", b"")
                timed("single-write", request, "PUT", "ops/new", data)
                timed("copy", request, "COPY", "ops/new", None, "ops/copy")
                timed("move", request, "MOVE", "ops/copy", None, "ops/moved")
                timed("single-read", request, "GET", "ops/moved", validate=same)
                timed("stat", request, "PROPFIND", "ops/moved")
                timed("remove", request, "DELETE", "ops/moved")
                timed("clear", request, "DELETE", "ops/new")
                timed("rmdir", request, "DELETE", "ops/")
    if tool == "packfs":
        warm()
        t("list", "packfs", "ls", "/")
        t("stat", "packfs", "stat", "/" + path)
        t("single-read", "packfs", "cat", "/" + path, validate=same)
        t("history-list", "packfs", "revision", "list")
        t("revision-get", "packfs", "revision", "get", latest)
        t("diff", "packfs", "changes", "/", base)
        t("dry-run", "packfs", "sync", "src", "/", "--delete", "--dry-run")
        t("verify", "packfs", "sync", "src", "/", "--delete", "--verify")
        t("pull", "packfs", "sync", "download", "/", "--pull", "--delete",
          validate=lambda _: verify(case / "download", index))
        # Keep operation labels stable for comparisons with earlier runs.
        t("export", "packfs", "download", "/", "export.zip", "--zip",
          validate=lambda _: verify_archive(case / "export.zip", index))
        t("export-revision", "packfs", "download", "/", "revision.zip", "--zip", "--revision", latest,
          validate=lambda _: verify_archive(case / "revision.zip", index))
        t("mkdir", "packfs", "mkdir", "/ops")
        t("touch", "packfs", "touch", "/ops/new")
        t("single-write", "packfs", "upload", "src/" + path, "/ops/new", "--overwrite")
        t("copy", "packfs", "cp", "/ops/new", "/ops/copy")
        t("move", "packfs", "mv", "/ops/copy", "/ops/moved")
        t("single-download", "packfs", "download", "/ops/moved", "saved",
          validate=lambda _: same((case / "saved").read_bytes()))
        t("remove", "packfs", "rm", "/ops/moved")
        t("clear", "packfs", "clear", "/ops")
        t("rmdir", "packfs", "rmdir", "/ops")
        t("import", "packfs", "upload", "export.zip", "/imported", "--extract")
        t("import-check", "packfs", "download", "/imported", "check.zip", "--zip",
          validate=lambda _: verify_archive(case / "check.zip", index))
        t("remove-tree", "packfs", "rmdir", "/imported", "--recursive")
        t("restore", "packfs", "restore", "/", "--revision", base)
        for action in ("check", "compact", "gc"):
            t(action, "packfsd", "-data", "store", "-" + action, "/")
        t("restore-check", "packfs", "download", "/", "restored.zip", "--zip",
          validate=lambda _: verify_archive(case / "restored.zip", first))
    elif tool in ("rclone", "juicefs"):
        addr = address()
        auth = ("bench", secrets.token_hex(24))
        if tool == "rclone":
            os.environ.update(RCLONE_USER=auth[0], RCLONE_PASS=auth[1])
            t("list", "rclone", "lsjson", "store", "--recursive")
            t("stat", "rclone", "lsjson", "store/" + path, "--stat")
            t("single-read", "rclone", "cat", "store/" + path, validate=same)
            t("dry-run", "rclone", "sync", "--checksum", "--dry-run", "src", "store")
            t("verify", "rclone", "check", "src", "store")
            t("pull", "rclone", "sync", "--checksum", "store", "download",
              validate=lambda _: verify(case / "download", index))
            t("mkdir", "rclone", "mkdir", "store/ops")
            t("touch", "rclone", "touch", "store/ops/new")
            t("single-write", "rclone", "copyto", "src/" + path, "store/ops/new")
            t("copy", "rclone", "copyto", "store/ops/new", "store/ops/copy")
            t("move", "rclone", "moveto", "store/ops/copy", "store/ops/moved")
            t("single-download", "rclone", "copyto", "store/ops/moved", "saved",
              validate=lambda _: same((case / "saved").read_bytes()))
            t("remove", "rclone", "deletefile", "store/ops/moved")
            t("clear", "rclone", "delete", "store/ops")
            t("rmdir", "rclone", "rmdir", "store/ops")
            with daemon(addr, "rclone", "serve", "webdav", "store", "--addr", addr):
                warm(addr, auth)
        else:
            os.environ.update(WEBDAV_USER=auth[0], WEBDAV_PASSWORD=auth[1])
            meta = os.environ["jtest"]
            j = ["juicefs", "--no-agent"]
            t("dry-run", *j, "sync", "--dirs", "--dry", "src/", "jfs://jtest/")
            t("pull", *j, "sync", "--threads", "4", "--dirs", "--check-all", "--delete-dst",
              "jfs://jtest/", "download/", validate=lambda _: verify(case / "download", index))
            t("metadata-dump", *j, "dump", meta, "dump.json")
            t("verify", *j, "fsck", meta)
            t("gc", *j, "gc", meta)
            with daemon(addr, *j, "webdav", "--cache-dir", (case / "cache").as_posix(),
                        "--log", (case / "webdav.log").as_posix(), "--metrics", address(),
                        "--no-usage-report", meta, addr):
                warm(addr, auth)
    elif tool == "restic":
        r = ["restic", "-r", "store"]
        t("list", *r, "ls", latest, "--json")
        t("single-read", *r, "dump", latest, "/src/" + path, validate=same)
        t("history-list", *r, "snapshots", "--json")
        t("diff", *r, "diff", base, latest)
        t("dry-run", *r, "backup", "src", "--dry-run")
        t("verify", *r, "check", "--read-data")
        t("prune-plan", *r, "prune", "--dry-run")
    else:
        t("list", "kopia", "ls", "-r", latest)
        t("single-read", "kopia", "show", latest + "/" + path, validate=same)
        t("history-list", "kopia", "snapshot", "list", "--json")
        t("diff", "kopia", "diff", base, latest)
        t("verify", "kopia", "snapshot", "verify", "--verify-files-percent=100")


def model():
    """Replay PackFS's same-offset, same-length hash rule with several candidate part sizes."""
    folder = scratch / "fixtures" / "codex"
    replay(folder, "commit")
    normalized = scratch / "fixed"
    normalized.mkdir()
    try:
        repo = options.repos / "codex"
        items = (scratch / "fixtures.jsonl").read_text().splitlines()
        for row in (json.loads(line) for line in items):
            if row["project"] != "codex":
                continue
            free()
            tree = cli("git", "rev-parse", row["commit"] + ":", cwd=repo).decode().strip()
            out = normalized / (str(row["step"]) + ".tar")
            cli("git", "archive", "--mtime=2020-01-01T00:00:00Z", "--format=tar",
                "--output=" + out.as_posix(), tree, cwd=repo)
            with tarfile.open(out) as ar:
                index = {m.name: digest(ar.extractfile(m).read()) for m in ar if m.isfile()}
                check(fingerprint(index) == row["tree"], "normalization changed source")
        replay(normalized, "fixed")
    finally:
        shutil.rmtree(normalized)


def replay(folder, variant):
    for size in (8, 16, 32, 64):
        previous = []
        for n in range(5):
            here = []
            with (folder / f"{min(n, 3)}.tar").open("rb") as f:
                length = os.fstat(f.fileno()).st_size
                while buf := f.read(size << 20):
                    if n == 4 and f.tell() - len(buf) <= length // 2 < f.tell():
                        i = length // 2 - f.tell() + len(buf)
                        buf = buf[:i] + bytes([buf[i] ^ 1]) + buf[i+1:]
                    here.append((len(buf), digest(buf)))
            if previous:
                copied = [v[0] for i, v in enumerate(here) if i < len(previous) and v == previous[i]]
                emit(scratch / "model.jsonl", dict(archive=variant, partMiB=size, step=n, totalBytes=length,
                     parts=len(here), clientBytes=length-sum(copied), copiedBytes=sum(copied),
                     copyRequests=len(copied), uploadRequests=len(here)-len(copied)))
            previous = here


def check_juicefs(records):
    """Measure failed writes as outcomes. Always check source and destination."""
    global case
    j = ["juicefs", "--no-agent", "sync"]
    for pair in range(options.juicefs_check):
        for workers in ((1, 4) if pair % 2 == 0 else (4, 1)):
            case = (scratch / f"{options.label}-{pair}-{workers}").resolve()
            check(case.parent == scratch, "invalid case")
            case.mkdir()
            src = case / "src"
            expected = checkout("base-go", 0, src, {})
            with backend("juicefs"):
                verify(src, expected)
                start = time.perf_counter()
                status = 0
                try:
                    cli(*j, "--threads", str(workers), "--dirs", "--check-all",
                        "--delete-dst", "src/", "jfs://jtest/")
                except sp.CalledProcessError as exc:
                    status = exc.returncode
                elapsed = 1000 * (time.perf_counter() - start)
                verify(src, expected)
                cli(*j, "--threads", "1", "--dirs", "jfs://jtest/", "dst/")
                dst = files(case / "dst")
                emit(records, dict(pair=pair, threads=workers, exitCode=status,
                                  ms=round(elapsed, 3), matches=dst == expected,
                                  missing=sorted(expected.keys() - dst.keys())))
            if not options.keep and status == 0 and dst == expected:
                shutil.rmtree(case)


def live():
    global case
    name = options.projects[0]
    case = (scratch / (options.label + "-watch")).resolve()
    check(case.parent == scratch, "watch path")
    case.mkdir()
    src = case / "src"
    index = checkout(name, PROJECTS[name][2], src, {})
    path = "README.md"
    original = (src / path).read_bytes()
    records = scratch / (options.label + ".jsonl")

    def record(op, elapsed, n):
        emit(records, dict(project=name, tool="packfs", operation=op, ok=True,
                           step=n, ms=round(elapsed * 1000, 3)))

    with backend("packfs"), requests.Session() as http:
        http.trust_env = False
        root, content = packfs_http(http)
        url = root + content
        cli("packfs", "upload", "src", "/")
        # A marker proves that the initial watch reconciliation has finished.
        marker = src / "watch-check.txt"
        marker.write_bytes(original)
        with (case / "watch.log").open("wb") as log:
            start = time.perf_counter()
            p = sp.Popen(command(["packfs", "sync", "src", "/", "--delete", "--watch"]),
                         cwd=case, stdout=log, stderr=log)

            def wait_for(file, expected):
                for _ in range(600):
                    check(p.poll() is None, "watch stopped")
                    resp = http.get(url, params={"path": "/" + file}, timeout=5)
                    if (expected is None and resp.status_code == 404) or (
                            resp.status_code == 200 and resp.content == expected):
                        return
                    time.sleep(.05)
                raise TimeoutError("watch did not converge")

            try:
                wait_for(marker.name, original)
                record("watch-init", time.perf_counter() - start, 0)
                for i in range(1, 6):
                    new = original + str(i).encode()
                    start = time.perf_counter()
                    (src / path).write_bytes(new)
                    wait_for(path, new)
                    record("watch-edit", time.perf_counter() - start, i)
                index[path] = digest(new)
                start = time.perf_counter()
                marker.unlink()
                wait_for(marker.name, None)
                record("watch-delete", time.perf_counter() - start, 6)
            finally:
                stop(p, "packfs")
        for i in range(1, 6):
            new = original + str(i + 5).encode()
            start = time.perf_counter()
            (src / path).write_bytes(new)
            cli("packfs", "sync", "src", "/", "--delete")
            resp = http.get(url, params={"path": "/" + path}, timeout=5)
            check(resp.status_code == 200 and resp.content == new, "CLI update")
            record("cli-edit", time.perf_counter() - start, i)
        index[path] = digest(new)
        start = time.perf_counter()
        cli("packfs", "download", "/", "check.zip", "--zip")
        ms = time.perf_counter() - start
        with zipfile.ZipFile(case / "check.zip") as z:
            check({m.filename: digest(z.read(m)) for m in z.infolist() if not m.is_dir()} == index,
                  "watch final tree")
        record("live-export", ms, 7)
    if not options.keep:
        shutil.rmtree(case)


if __name__ == "__main__":
    main()
