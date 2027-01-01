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
PREFIX = Path("packfs/v1") / digest(ROOT.encode())


def metadata_members(path):
    with zipfile.ZipFile(path) as z:
        names = z.namelist()
        check(len(set(names)) == len(names) and "packfs.json" in names, "invalid metadata ZIP")
        return {k: z.read(k) for k in names if k != "packfs.json"}


class Run:
    def __init__(self, binaries, folder, *, baseline=False):
        self.folder = folder
        self.baseline = baseline
        self.cli = binaries / ("packfs" + SUFFIX)
        self.server = binaries / ("packfsd" + SUFFIX)
        self.env = dict(os.environ, PACKFS_TOKEN=secrets.token_hex(24))
        self.ms = {}

    @contextmanager
    def node(self, name, store, log=subprocess.DEVNULL, *, options=()):
        addr = address()
        env = dict(self.env, PACKFS_URL="http://" + addr, PACKFS_CACHE_DIR=str(self.folder / name))
        args = [self.server, "-listen", addr, "-store", "disk", "-data", store, *options]
        with subprocess.Popen(args, cwd=self.folder, env=env, stdout=subprocess.DEVNULL,
                              stderr=log) as process:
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

    def call(self, key, env, *args, reject=False, root=ROOT):
        cmd = [self.cli, "--root", root] if env else [self.server, "-store", "disk"]
        start = time.perf_counter()
        p = subprocess.run([*cmd, *args], cwd=self.folder, env=env or self.env,
                           capture_output=True, timeout=600)
        self.ms[key] = round((time.perf_counter() - start) * 1000, 3)
        check(p.returncode == (1 if reject else 0), f"{key}: exit {p.returncode}")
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
            # Disk streams above the verified small-file limit ignore Range.
            if len(data) > 1 << 20:
                check(r.status_code == 200 and r.content == data and "Content-Range" not in r.headers,
                      "HTTP full stream mismatch")
                return
            check(r.status_code == 206 and r.content == data[1:8]
                  and r.headers.get("Content-Range") == f"bytes 1-7/{len(data)}", "HTTP range mismatch")

    def lost_put(self, env):
        # Only use this request on a disposable replica. The old server
        # accepts base 0 after all metadata disappears.
        with requests.Session() as http:
            http.trust_env = False
            start = time.perf_counter()
            r = http.put(env["PACKFS_URL"] + "/api/v2/files/content",
                         params=dict(path="/accident", baseRevision="0"), data=b"unexpected",
                         timeout=30, allow_redirects=False,
                         headers={"X-PackFS-Root": ROOT, "Authorization": "Bearer " + env["PACKFS_TOKEN"],
                                  "Content-Type": "application/octet-stream", "Idempotency-Key": "incident"})
            self.ms["lostPut"] = round((time.perf_counter() - start) * 1000, 3)
            if self.baseline:
                check(r.status_code == 200 and (self.folder / "lost" / PREFIX / "head").is_file(),
                      "baseline did not reproduce the lost-head write")
            else:
                check(r.status_code == 500 and r.json()["code"] == "MetadataUnavailable",
                      "lost-head write was not refused for metadata loss")
            return r.status_code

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
            self.call("baseBackup", None, "-data", "store", "-backup-metadata", ROOT, "-file", "base.zip")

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
            uploads = f / "store" / PREFIX / "uploads"
            prior = set(uploads.glob("*/*"))
            c = self.call("disjoint", alice, *opts, NOTE)["revision"]
            added = [p for p in uploads.glob("*/*") if p not in prior and p.name != "plan"
                     and p.suffix != ".blocks"]
            check(len(added) == 1, "expected one new object for C")
            self.historical = added[0].relative_to(uploads)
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

    def damage(self, objects, revision):
        # C adds a file that the rollback at D removes. A scan of D alone
        # cannot detect damage to this payload.
        target = objects / self.historical
        original = target.read_bytes()
        target.write_bytes(bytes(len(original)))
        args = ["-data", "lost", "-check", ROOT]
        self.call("checkDamaged", None, *args)
        error = self.call("rejectDamaged", None, *args, "-verify-content", reject=True)
        check(b"verify content at revision " + revision.encode() in error, "wrong damaged revision")
        target.write_bytes(original)
        self.call("verifyContent", None, *args, "-verify-content")

    def recover(self, versions, *, zstd=False):
        f = self.folder
        sizes_on_disk = [p.stat().st_size for p in (f / "store" / PREFIX).rglob("*")
                         if p.is_file() and p.suffix != ".lock"]
        metrics = dict(storedBytes=sum(sizes_on_disk), storedObjects=len(sizes_on_disk),
                       baseBytes=(f / "base.zip").stat().st_size)
        self.call("backup", None, "-data", "store", "-backup-metadata", ROOT, "-file", "meta.zip")
        delta = ["-file", "delta.zip", "-base-file", "base.zip"]
        if not self.baseline:
            self.call("deltaBackup", None, "-data", "store", "-backup-metadata", ROOT, *delta)
            metrics["deltaBytes"] = (f / "delta.zip").stat().st_size
            # A is still retained at D. Its immutable members should appear
            # only in the base. The two archives must reconstruct D exactly.
            base = metadata_members(f / "base.zip")
            del base["head"]
            added = metadata_members(f / "delta.zip")
            check(base and base.keys().isdisjoint(added), "delta repeated immutable metadata")
            check(base | added == metadata_members(f / "meta.zip"), "delta differs from full backup")
        prefix = PREFIX / "uploads"
        objects = f / "lost" / prefix
        # Construct the damaged replica from payloads only. The original
        # store remains intact. No view, head, recipe or upload plan is copied.
        shutil.copytree(f / "store" / prefix, objects, ignore=shutil.ignore_patterns("plan", "*.blocks"))
        before = files(objects)
        shutil.copytree(objects, f / "full" / prefix)
        error = self.call("missing", None, "-data", "lost", "-check", ROOT, reject=True)
        expected = b"no published PackFS revision" if self.baseline else b"missing PackFS head"
        check(expected in error, "unexpected check failure")
        with self.node("quarantine", "lost") as node:
            rescue = f / "rescue"
            rescue.mkdir()
            (rescue / "unique").write_bytes(b"only local copy")
            error = self.call("guard", node, "sync", rescue, "/", "--pull", "--delete", reject=True)
            expected = b"file does not exist" if self.baseline else b"packfsd -check"
            check(expected in error, "unexpected pull failure")
            verify(rescue, {"unique": digest(b"only local copy")})
            metrics["lostPutStatus"] = self.lost_put(node)
        if self.baseline:
            # Keep the accidental publication out of the recovery exercise.
            objects = f / "full" / prefix
        else:
            remaining = {k: v for k, v in files(objects.parent).items() if k != "head.lock"}
            check(remaining == {"uploads/" + k: v for k, v in before.items()}, "incident store changed")
        start = time.perf_counter()
        catalog(objects, f / "candidates", zstd=zstd)
        self.ms["salvage"] = round((time.perf_counter() - start) * 1000, 3)
        check(files(objects) == before, "catalog changed the source")
        found = files(f / "candidates/by-sha256")
        check(found and all(k == v for k, v in found.items()), "candidate digest mismatch")
        check(set(before.values()) <= found.keys(), "lost raw object")

        self.call("repair", None, "-data", "full", "-restore-metadata", ROOT, "-file", "meta.zip")
        self.call("check", None, "-data", "full", "-check", ROOT)
        recovered = "full" if self.baseline else "lost"
        if not self.baseline:
            self.call("repairDelta", None, "-data", "lost", "-restore-metadata", ROOT, *delta)
            self.damage(objects, list(versions)[2])
        restored = files(objects)
        after = {k: v for k, v in restored.items() if not k.endswith(".blocks")}
        check(after == before, "repair changed payloads")
        # Use the verified exports as an independent oracle. Each distinct
        # byte sequence counts once, including the two same-size edits.
        sizes = {}
        with self.node("reader", recovered) as reader:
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
        return dict(**metrics, payloads=len(before), backupBytes=(f / "meta.zip").stat().st_size,
                    candidateDigests=len(found), recipes=len(restored) - len(after),
                    matched=len(sizes.keys() & found.keys()), distinct=len(sizes),
                    matchedBytes=sum(sizes[k] for k in sizes.keys() & found.keys()),
                    distinctBytes=sum(sizes.values()))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("scratch", type=Path)
    p.add_argument("bin", type=Path)
    p.add_argument("--against", type=Path, help="compare with an edca02a baseline bin directory")
    p.add_argument("--output", default="journeys.jsonl", help="new file name under scratch")
    p.add_argument("--repeat", type=int, default=1)
    p.add_argument("--zstd", action="store_true", help="inspect complete physical frame sequences too")
    args = p.parse_args()
    root = args.scratch.resolve(strict=True)
    log = root / args.output
    check(Path(args.output).name == args.output and not log.exists() and not log.is_symlink()
          and args.repeat >= 1, "use a new output file and a positive repeat count")
    builds = []
    for variant, folder in [("candidate", args.bin), ("baseline", args.against)]:
        if folder:
            binaries = folder.resolve(strict=True)
            hashes = {k: digest((binaries / (k + SUFFIX)).read_bytes()) for k in ("packfs", "packfsd")}
            if builds:
                _, _, other = builds[0]
                check(all(hashes[k] != other[k] for k in hashes), "expected distinct baseline and candidate binaries")
            builds.append((variant, binaries, hashes))
    sources = [json.loads(line) for line in (root / "sources.jsonl").read_text().splitlines()]
    check(sources, "no inputs")
    # Alternate which build runs first for each tree, even on reverse passes.
    projects = list(enumerate(sources))
    for i in range(args.repeat):
        for j, meta in projects[::1 if i % 2 == 0 else -1]:
            name = meta["project"]
            source = (root / "sources" / name).resolve(strict=True)
            check(source.parent == root / "sources", "bad source directory")
            index = files(source)
            check(index and fingerprint(index) == meta["tree"], "fixture mismatch")
            for variant, binaries, hashes in builds[::1 if (i + j) % 2 == 0 else -1]:
                with tempfile.TemporaryDirectory(dir=root) as folder:
                    run = Run(binaries, Path(folder), baseline=variant == "baseline")
                    row = dict(project=name, trial=i + 1, variant=variant, tree=meta["tree"],
                               binaries=hashes, ms=run.ms, zstd=args.zstd)
                    try:
                        versions = run.handoff(source, index)
                        row.update(run.recover(versions, zstd=args.zstd))
                    except Exception as e:
                        emit(log, dict(row, verified=False, error=type(e).__name__))
                        raise
                    emit(log, dict(row, verified=True))
                    print(name, i + 1, variant, "verified", flush=True)


if __name__ == "__main__":
    main()
