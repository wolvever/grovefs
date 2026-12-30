"""Paired warm reads. Prepare skill-cli with compare_projects.py first."""
import argparse
import io
import os
import secrets
import shutil
import statistics
import time
import zipfile
from contextlib import ExitStack
from pathlib import Path
from xml.etree import ElementTree as ET

import requests

import compare_projects as bench


def seed(client, base, src, files):
    """Send an ordinary HTTP upload plan without using any PackFS client code."""
    small = io.BytesIO()
    parts = []
    bodies = []
    with zipfile.ZipFile(small, "w", zipfile.ZIP_DEFLATED) as z:
        for path in sorted(files):
            raw = (src / path).read_bytes()
            if len(raw) <= 1 << 20:
                z.writestr(path, raw)
                continue
            meta = dict(path="/" + path, size=len(raw), sha256=files[path])
            parts.append(dict(kind="blob", file=meta, size=len(raw), sha256=files[path]))
            bodies.append(raw)
        has_small_files = bool(z.filelist)
    if has_small_files:
        raw = small.getvalue()
        bodies.append(raw)
        parts.append(dict(kind="zip", size=len(raw), sha256=bench.digest(raw)))
    # Use the common v2 staging contract so both servers receive identical data.
    operations = []
    for part, raw in zip(parts, bodies):
        path = part.get("file", {}).get("path", "/")
        response = client.post(base + "uploads", json=dict(path=path, parts=[part]), timeout=30)
        response.raise_for_status()
        ticket = response.json()["uploadId"]
        client.put(base + "uploads/" + ticket + "/0", data=raw, timeout=60).raise_for_status()
        if part["kind"] == "zip":
            operations.append(dict(op="import", path=path, mode="merge", uploadId=ticket))
        else:
            operations.append(dict(op="write", path=path, uploadId=ticket))
    client.post(base + "revisions", params={"baseRevision": "0"}, json=dict(operations=operations),
                headers={"Idempotency-Key": secrets.token_hex(16)}, timeout=60).raise_for_status()


def run(opts):
    root = opts.scratch.resolve(strict=True)
    binary = "packfsd.exe" if os.name == "nt" else "packfsd"
    digests = [bench.digest((folder / binary).read_bytes()) for folder in (opts.old, opts.new)]
    bench.check(digests[0] != digests[1], "duplicate PackFS server binaries")
    case = (root / "http").resolve()
    bench.check(case.parent == root and not (root / "http.jsonl").exists(), "new output required")
    case.mkdir()
    bench.scratch, bench.case, bench.options = root, case, opts
    for k in ("TMP", "TEMP", "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA"):
        os.environ[k] = str(root)
    src = case / "src"
    files = bench.checkout("skill-cli", 3, src, {})
    sample = "README.md"
    bench.check(sample in files, "missing sample")
    with ExitStack() as pool:
        endpoints = {}
        versions = [("old", opts.old, "v2"), ("new", opts.new, "v2")]
        versions.append(("rclone", None, None))
        for label, path, version in versions:
            bench.case = case / label
            bench.case.mkdir()
            http = pool.enter_context(requests.Session())
            http.trust_env = False
            if path:
                os.environ["PATH"] = str(path.resolve(strict=True)) + os.pathsep + os.environ["PATH"]
                pool.enter_context(bench.backend("packfs"))
                api = os.environ["PACKFS_URL"] + "/api/"
                base = api + version + "/"
                http.headers.update({"X-PackFS-Root": "/", "Authorization": "Bearer " + os.environ["PACKFS_TOKEN"]})
                seed(http, base, src, files)
                content = "files/content"
                endpoints[label] = (http, ("GET", base + "files/stat?path=/" + sample),
                                    ("GET", base + content + "?path=/" + sample))
            else:
                addr = bench.address()
                http.auth = ("bench", secrets.token_hex(24))
                cfg = case / "rclone.conf"
                cfg.write_text("")
                os.environ.update(RCLONE_CONFIG=str(cfg), RCLONE_CACHE_DIR=str(case / "cache"),
                                  RCLONE_USER=http.auth[0], RCLONE_PASS=http.auth[1])
                pool.enter_context(bench.daemon(addr, "rclone", "serve", "webdav", src, "--addr", addr, "--read-only"))
                url = "http://" + addr + "/" + sample
                endpoints[label] = (http, ("PROPFIND", url), ("GET", url))
        times = {}
        for n in range(-5, 101):
            order = list(endpoints)
            offset = n % len(order)
            for label in order[offset:] + order[:offset]:
                http, stat, read = endpoints[label]
                for op, args in (("stat", stat), ("read", read)):
                    kwargs = {"Depth": "0"} if args[0] == "PROPFIND" else {}
                    start = time.perf_counter_ns()
                    res = http.request(*args, headers=kwargs, timeout=30)
                    ms = (time.perf_counter_ns() - start) / 1e6
                    res.raise_for_status()
                    if op == "read":
                        bench.check(bench.digest(res.content) == files[sample], "content")
                    elif label == "rclone":
                        length = ET.fromstring(res.content).findtext(".//{DAV:}getcontentlength")
                        bench.check(int(length) == (src / sample).stat().st_size, "stat size")
                    else:
                        bench.check(res.json()["sha256"] == files[sample], "stat SHA-256")
                    if n >= 0:
                        times.setdefault((label, op), []).append(ms)
                        bench.emit(root / "http.jsonl", dict(tool=label, operation=op, sample=n, ms=ms))
        for key, values in times.items():
            print(*key, round(statistics.median(values), 3), round(sorted(values)[95], 3))
    shutil.rmtree(case)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for flag in ("scratch", "old", "new"):
        parser.add_argument("--" + flag, type=Path, required=True)
    parser.add_argument("--fastsh")
    run(parser.parse_args())
