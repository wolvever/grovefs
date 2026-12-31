"""Replay a handoff, conflicting edits, rollback and recovery on local disk."""
import argparse
from contextlib import contextmanager
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import tempfile
import time
import zipfile

import requests

from compare_projects import address, check, digest, emit, files, fingerprint, verify, verify_archive
from salvage import catalog

ROOT = "/team/app"
SUFFIX = ".exe" if os.name == "nt" else ""
NOTE = "交接 #1+% 🚀.txt"


class Run:
    def __init__(self, binaries, folder):
        self.folder = folder
        self.cli = binaries / ("packfs" + SUFFIX)
        self.server = binaries / ("packfsd" + SUFFIX)
        self.env = dict(os.environ, PACKFS_TOKEN=secrets.token_hex(24))
        self.ms = {}

    @contextmanager
    def node(self, name, store):
        addr = address()
        env = dict(self.env, PACKFS_URL="http://" + addr, PACKFS_CACHE_DIR=str(self.folder / name))
        args = [self.server, "-listen", addr, "-store", "disk", "-data", store]
        with subprocess.Popen(args, cwd=self.folder, env=env, stdout=subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL) as process:
            try:
                deadline = time.monotonic() + 120
                while time.monotonic() < deadline:
                    check(process.poll() is None, "server exited")
                    try:
                        with socket.create_connection(("127.0.0.1", int(addr.split(":")[1])), timeout=.2):
                            break
                    except OSError:
                        time.sleep(.05)
                else:
                    raise TimeoutError("server startup")
                yield env
            finally:
                process.terminate()

    def call(self, key, env, *args, reject=False):
        cmd = [self.cli, "--root", ROOT] if env else [self.server, "-store", "disk"]
        start = time.perf_counter()
        p = subprocess.run([*cmd, *args], cwd=self.folder, env=env or self.env,
                           capture_output=True, timeout=600)
        self.ms[key] = round((time.perf_counter() - start) * 1000, 3)
        check(p.returncode > 0 if reject else p.returncode == 0, f"{key}: exit {p.returncode}")
        if reject:
            return p.stderr
        if env and p.stdout:
            return json.loads(p.stdout)

    def preview(self, env, rev, path, data):
        with requests.Session() as http:
            http.trust_env = False
            start = time.perf_counter()
            r = http.get(env["PACKFS_URL"] + "/api/v2/files/content",
                         params=dict(path="/" + path, revision=rev), timeout=30, allow_redirects=False,
                         headers={"X-PackFS-Root": ROOT, "Authorization": "Bearer " + env["PACKFS_TOKEN"],
                                  "Range": "bytes=1-7"})
            self.ms["preview"] = round((time.perf_counter() - start) * 1000, 3)
            check(r.status_code == 206 and r.content == data[1:8]
                  and r.headers.get("Content-Range") == f"bytes 1-7/{len(data)}", "HTTP range mismatch")

    def handoff(self, src, index):
        f = self.folder
        work = f / "work"
        path = max(sorted(index), key=lambda k: (src / k).stat().st_size)
        raw = (src / path).read_bytes()
        check(len(raw) >= 8 and NOTE not in index, "unexpected input")
        with self.node("publisher", "store") as alice, self.node("agent", "store") as bob:
            a = self.call("upload", alice, "upload", src, "/", "--base", "0")["revision"]
            self.call("checkout", bob, "download", "/", work, "--revision", a)
            verify(work, index)
            self.call("unchanged", bob, "sync", work, "/", "--base", a)

            # An editor rewrites a file without changing its length or mtime.
            edited = bytes([raw[0] ^ 1]) + raw[1:]
            target = work / path
            st = target.stat()
            target.write_bytes(edited)
            os.utime(target, ns=(st.st_atime_ns, st.st_mtime_ns))
            b = self.call("verified", bob, "sync", work, "/", "--base", a, "--verify")["revision"]
            check(b != a, "verified edit not published")
            second = {**index, path: digest(edited)}

            # Another agent is still at A. Reject an overlapping edit, then
            # publish just a new file without reverting the first agent.
            stale = f / "stale"
            (stale / path).parent.mkdir(parents=True)
            (stale / path).write_bytes(b"other edit")
            opts = ["sync", stale, "/", "--base", a, "--allow-disjoint", "--change"]
            error = self.call("conflict", alice, *opts, path, reject=True)
            check(b"conflict" in error.lower() and path.encode() in error, "wrong rejection")
            note = b"Ready for review\n"
            (stale / NOTE).write_bytes(note)
            c = self.call("disjoint", alice, *opts, NOTE)["revision"]
            third = {**second, NOTE: digest(note)}
            self.preview(alice, c, NOTE, note)

            # A local scratch file must survive a dry run. Delete it on pull.
            stray = work / "discard.local"
            check(not stray.exists(), "fixture path collision")
            stray.write_bytes(b"temporary")
            pull = ["sync", work, "/", "--revision", c, "--pull", "--delete"]
            self.call("dry", bob, *pull, "--dry-run")
            verify(work, {**second, stray.name: digest(b"temporary")})
            self.call("pull", bob, *pull)
            verify(work, third)

            d = self.call("rollback", bob, "restore", "/", "--revision", a, "--base", c)["revision"]
            self.call("export", alice, "download", "/", "release.zip", "--revision", c, "--zip")
            verify_archive(f / "release.zip", third)
            check(len({a, b, c, d}) == 4, "missing publication")
            return {a: index, b: second, c: third, d: index}

    def recover(self, versions, *, zstd=False):
        f = self.folder
        self.call("backup", None, "-data", "store", "-backup-metadata", ROOT, "-file", "meta.zip")
        prefix = Path("packfs/v1") / digest(ROOT.encode()) / "uploads"
        objects = f / "lost" / prefix
        # Construct the damaged replica from payloads only. The original
        # store remains intact. No view, head, recipe or upload plan is copied.
        shutil.copytree(f / "store" / prefix, objects, ignore=shutil.ignore_patterns("plan", "*.blocks"))
        before = files(objects)
        error = self.call("missing", None, "-data", "lost", "-check", ROOT, reject=True)
        check(b"no published PackFS revision" in error, "unexpected check failure")
        with self.node("quarantine", "lost") as node:
            rescue = f / "rescue"
            rescue.mkdir()
            (rescue / "unique").write_bytes(b"only local copy")
            error = self.call("guard", node, "sync", rescue, "/", "--pull", "--delete", reject=True)
            check(b"file does not exist" in error, "unexpected pull failure")
            verify(rescue, {"unique": digest(b"only local copy")})
        start = time.perf_counter()
        catalog(objects, f / "candidates", zstd=zstd)
        self.ms["salvage"] = round((time.perf_counter() - start) * 1000, 3)
        check(files(objects) == before, "catalog changed the source")
        found = files(f / "candidates/by-sha256")
        check(found and all(k == v for k, v in found.items()), "candidate digest mismatch")
        check(set(before.values()) <= found.keys(), "lost raw object")

        self.call("repair", None, "-data", "lost", "-restore-metadata", ROOT, "-file", "meta.zip")
        self.call("check", None, "-data", "lost", "-check", ROOT)
        restored = files(objects)
        after = {k: v for k, v in restored.items() if not k.endswith(".blocks")}
        check(after == before, "repair changed payloads")
        # Use the verified exports as an independent oracle. Each distinct
        # byte sequence counts once, including the two same-size edits.
        sizes = {}
        with self.node("reader", "lost") as reader:
            history = self.call("history", reader, "revision", "list")
            check([r["revision"] for r in history] == list(reversed(versions)), "history mismatch")
            for n, (rev, tree) in enumerate(versions.items()):
                archive = f / "verify.zip"
                self.call(f"read{n}", reader, "download", "/", archive, "--zip", "--revision", rev)
                verify_archive(archive, tree)
                with zipfile.ZipFile(archive) as z:
                    for item in z.infolist():
                        if not item.is_dir():
                            sizes[tree[item.filename]] = item.file_size
                archive.unlink()

        # A surviving export is independently usable, but starts new history.
        with self.node("reimport", "fresh") as fresh:
            new = self.call("import", fresh, "upload", "release.zip", "/", "--extract", "--base", "0")
            check(new["revision"] not in versions, "import retained old identity")
            self.call("rebuild", fresh, "download", "/", "rebuilt")
            verify(f / "rebuilt", list(versions.values())[2])
        return dict(payloads=len(before), backupBytes=(f / "meta.zip").stat().st_size,
                    candidateDigests=len(found), recipes=len(restored) - len(after),
                    matched=len(sizes.keys() & found.keys()), distinct=len(sizes),
                    matchedBytes=sum(sizes[k] for k in sizes.keys() & found.keys()),
                    distinctBytes=sum(sizes.values()))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("scratch", type=Path)
    p.add_argument("bin", type=Path)
    p.add_argument("--repeat", type=int, default=1)
    p.add_argument("--zstd", action="store_true", help="inspect complete physical frame sequences too")
    args = p.parse_args()
    root = args.scratch.resolve(strict=True)
    binaries = args.bin.resolve(strict=True)
    log = root / "journeys.jsonl"
    check(not log.exists() and args.repeat >= 1, "use fresh scratch and a positive repeat count")
    hashes = {k: digest((binaries / (k + SUFFIX)).read_bytes()) for k in ("packfs", "packfsd")}
    sources = [json.loads(line) for line in (root / "sources.jsonl").read_text().splitlines()]
    check(sources, "no inputs")
    for i in range(args.repeat):
        for meta in sources[::1 if i % 2 == 0 else -1]:
            name = meta["project"]
            source = (root / "sources" / name).resolve(strict=True)
            check(source.parent == root / "sources", "bad source directory")
            index = files(source)
            check(index and fingerprint(index) == meta["tree"], "fixture mismatch")
            with tempfile.TemporaryDirectory(dir=root) as folder:
                run = Run(binaries, Path(folder))
                row = dict(project=name, trial=i + 1, tree=meta["tree"], binaries=hashes, ms=run.ms)
                try:
                    versions = run.handoff(source, index)
                    row.update(run.recover(versions, zstd=args.zstd))
                    row["zstd"] = args.zstd
                except Exception as e:
                    emit(log, dict(row, verified=False, error=type(e).__name__))
                    raise
                emit(log, dict(row, verified=True))
                print(name, i + 1, "verified", flush=True)


if __name__ == "__main__":
    main()
