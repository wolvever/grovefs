"""Exercise checkpoints, offline salvage and a pre-existing immutable source ZIP."""
import argparse
import json
from pathlib import Path
import shutil
import tempfile
import zipfile

from compare_projects import check, digest, files, fingerprint, verify_archive
from journeys import PREFIX, ROOT, Run, SUFFIX, metadata_members


class Continuity(Run):
    def call(self, key, env, *args, reject=False):
        if key == "baseBackup" and not self.baseline:
            self.old_head = (self.folder / "store" / PREFIX / "head").read_bytes()
            (self.folder / "safe").mkdir(mode=0o700)
            return super().call(key, None, "-data", "store", "-backup-metadata", ROOT, "-backup-dir", "safe")
        return super().call(key, env, *args, reject=reject)

    def recover_latest(self, versions):
        f = self.folder
        backup = ["-data", "store", "-backup-metadata", ROOT]
        self.call("full", None, *backup, "-file", "reference.zip")
        self.call("rotate", None, *backup, "-backup-dir", "safe")
        pair = files(f / "safe")
        self.call("noChange", None, *backup, "-backup-dir", "safe")
        check(files(f / "safe") == pair, "changed an idle backup")
        full, latest = (f / "safe" / k for k in ("full.zip", "latest.zip"))
        first = metadata_members(full)
        del first["head"]
        diff = metadata_members(latest)
        check(first.keys().isdisjoint(diff) and first | diff == metadata_members(f / "reference.zip"),
              "differential changed or repeated immutable records")
        # Replace the head with a structurally valid older head. The trusted
        # checkpoint must reject it even though an ordinary check succeeds.
        head = f / "store" / PREFIX / "head"
        head.write_bytes(self.old_head)
        self.call("shallowRollback", None, "-data", "store", "-check", ROOT)
        problem = self.call("detectRollback", None, "-data", "store", "-check", ROOT,
                            "-backup-dir", "safe", reject=True)
        check(b"rollback" in problem, "wrong rollback error")
        self.call("blockRotate", None, *backup, "-backup-dir", "safe", reject=True)
        check(files(f / "safe") == pair and head.read_bytes() == self.old_head, "rollback overwrote a copy")

        src = f / "store" / PREFIX / "uploads"
        dest = f / "lost" / PREFIX / "uploads"
        shutil.copytree(src, dest, ignore=shutil.ignore_patterns("plan", "*.blocks"))
        before = files(dest)
        self.call("salvage", None, "-data", "lost", "-salvage", ROOT, "-file", "candidates")
        found = files(f / "candidates/by-sha256")
        check(found and all(k == v for k, v in found.items()), "bad candidate")
        check(set(before.values()) <= found.keys() and files(dest) == before, "missing or modified original")
        check(list(dest.parent.iterdir()) == [dest], "salvage wrote to the source")
        rows = [json.loads(r) for r in (f / "candidates/inventory.jsonl").read_text().splitlines()]
        check(set(found) == {r["sha256"] for r in rows if "sha256" in r}, "bad inventory")
        expected = {h for tree in versions.values() for h in tree.values()}
        args = ["-data", "lost", "-restore-metadata", ROOT, "-backup-dir", "safe"]
        self.call("restorePair", None, *args)
        self.call("restoredCheck", None, "-data", "lost", "-check", ROOT, "-verify-content", "-backup-dir", "safe")
        after = files(dest)
        check(all(after.get(k) == v for k, v in before.items()), "payload changed during restore")
        with self.node("recovered", "lost") as reader:
            history = self.call("history", reader, "revision", "list")
            check([r["revision"] for r in history] == list(reversed(versions)), "history mismatch")
            for i, (rev, wanted) in enumerate(versions.items()):
                self.call(f"read{i}", reader, "download", "/", "check.zip", "--zip", "--revision", rev)
                verify_archive(f / "check.zip", wanted)
                (f / "check.zip").unlink()
        return dict(distinct=len(expected), matched=len(expected & found.keys()), raw=len(before),
                    skipped=sum("skipped" in r for r in rows), deltaBytes=latest.stat().st_size,
                    fullBytes=(f / "reference.zip").stat().st_size)

    def legacy(self, src, index, previous):
        f = self.folder
        key = "existing/versions/v1.zip"
        archive = f / "linked" / key
        archive.parent.mkdir(parents=True)
        with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as z:
            for name in sorted(index):
                z.writestr(zipfile.ZipInfo(name), (src / name).read_bytes(), compress_type=zipfile.ZIP_DEFLATED)
        sha = digest(archive.read_bytes())
        args = ["-data", "linked"]
        options = []
        if self.baseline:
            with self.node("ingest", "linked") as user:
                self.call("ingest", user, "upload", archive, "/", "--extract", "--base", "0")
            stored = footprint(f / "linked" / PREFIX)[0]
        else:
            (f / "map.json").write_text(json.dumps([dict(root=ROOT, key=key, sha256=sha)]))
            options = ["-source-zips", "map.json"]
            link = [*args, *options, "-link-zip", ROOT, "-base", "0", "-sha256", sha]
            self.call("link", None, *link)
            stored = footprint(f / "linked" / PREFIX)[0]
            prior = files(f / "linked")
            self.call("replayLink", None, *link)
            check(prior == files(f / "linked"), "retry published twice")
            check(not (f / "linked" / PREFIX / "uploads").exists(), "unexpected payload copy")
            self.call("disabled", None, *args, "-check", ROOT, reject=True)
            old = Run(previous, f)
            old.call("unsupported", None, *args, "-check", ROOT, reject=True)
            self.call("linkedBackup", None, *args, *options, "-backup-metadata", ROOT, "-file", "linked.zip")
            shutil.rmtree(f / "linked" / PREFIX)
            self.call("linkedRestore", None, *args, *options, "-restore-metadata", ROOT, "-file", "linked.zip")
        with self.node("linkedReader", "linked", options=options) as reader:
            self.call("exportSource", reader, "download", "/", "source.zip", "--zip")
            verify_archive(f / "source.zip", index)
        check(digest(archive.read_bytes()) == sha, "source modified")
        if not self.baseline:
            raw = archive.read_bytes()
            archive.write_bytes(bytes(len(raw)))
            self.call("replaced", None, *args, *options, "-check", ROOT, "-verify-content", reject=True)
            archive.write_bytes(raw)
            self.call("repaired", None, *args, *options, "-check", ROOT, "-verify-content")
        return dict(sourceBytes=archive.stat().st_size, sourceDigest=sha,
                    additionalBytes=stored)


def footprint(root):
    sizes = [p.stat().st_size for p in root.rglob("*") if p.is_file() and p.suffix != ".lock"]
    return sum(sizes), len(sizes)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scratch", type=Path)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    parser.add_argument("projects", nargs="*")
    parser.add_argument("--repeat", type=int, default=1)
    args = parser.parse_args()
    root = args.scratch.resolve()
    check(not root.is_relative_to(Path(__file__).resolve().parents[1]), "use external scratch")
    builds = []
    for k in ("baseline", "candidate"):
        folder = getattr(args, k).resolve()
        hashes = [digest((folder / (cmd + SUFFIX)).read_bytes()) for cmd in ("packfs", "packfsd")]
        builds.append((k, folder, hashes))
    check(builds[0][2] != builds[1][2], "identical builds")
    data = [json.loads(r) for r in (root / "sources.jsonl").read_text().splitlines()]
    for i in range(args.repeat):
        for j, meta in enumerate(data):
            name = meta["project"]
            if args.projects and name not in args.projects:
                continue
            src = (root / "sources" / name).resolve(strict=True)
            check(src.parent == root / "sources", "bad source path")
            index = files(src)
            check(index and fingerprint(index) == meta["tree"], "source mismatch")
            for label, folder, hashes in builds[::1 if (i+j)%2 == 0 else -1]:
                with tempfile.TemporaryDirectory(dir=root) as tmp:
                    run = Continuity(folder, Path(tmp), baseline=label == "baseline")
                    row = dict(project=name, trial=i+1, tree=meta["tree"], variant=label, binaries=hashes, ms=run.ms)
                    try:
                        versions = run.handoff(src, index)
                        size, count = footprint(run.folder / "store" / PREFIX)
                        row.update(storedBytes=size, objects=count)
                        if not run.baseline:
                            row.update(run.recover_latest(versions))
                        row.update(run.legacy(src, index, builds[0][1]))
                    except Exception as e:
                        print(json.dumps(dict(row, verified=False, error=type(e).__name__)), flush=True)
                        raise
                    print(json.dumps(dict(row, verified=True)), flush=True)


if __name__ == "__main__":
    main()
