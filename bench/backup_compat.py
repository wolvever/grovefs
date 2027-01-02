"""Restore mixed-version disk history with both versions of packfsd."""
import argparse
import json
from pathlib import Path
import shutil
import subprocess
from tempfile import TemporaryDirectory

from compare_projects import check, digest, files, fingerprint, verify_archive
from journey_sources import SOURCES
from journeys import PREFIX, ROOT, Run
from parallel import server_revision


def exercise(folder, source, old, new):
    versions = {}
    work = folder / "work"
    shutil.copytree(source, work)
    check(fingerprint(files(work)) == SOURCES["is"][3], "wrong pinned source")
    base = "0"
    for i, (server, client, count) in enumerate(((old, old, 40), (new, old, 40), (old, new, 1))):
        with server.node(f"writer{i}", "store") as env:
            for _ in range(count):
                (work / "value").write_text(f"{len(versions):04}", encoding="ascii")
                op = ["upload", work, "/"] if not versions else ["sync", work, "/", "--verify"]
                rev = client.call("write", env, *op, "--base", base)["revision"]
                check(rev and rev not in versions, "missing revision")
                versions[rev] = files(work)
                base = rev
        if i == 0:
            old.call("full", None, "-data", "store", "-backup-metadata", ROOT, "-file", "base.zip")
    with new.node("rollback", "store") as env:
        first = next(iter(versions))
        rev = new.call("restore", env, "restore", "/", "--revision", first, "--base", base)["revision"]
        check(rev and rev not in versions, "missing rollback")
        versions[rev] = versions[first]
    pair = ["-file", "delta.zip", "-base-file", "base.zip"]
    new.call("delta", None, "-data", "store", "-backup-metadata", ROOT, *pair)
    for name, run in (("previous", old), ("current", new)):
        path = PREFIX / "uploads"
        dst = folder / name / path
        shutil.copytree(folder / "store" / path, dst, ignore=shutil.ignore_patterns("plan", "*.blocks"))
        before = files(dst)
        run.call("restore", None, "-data", name, "-restore-metadata", ROOT, *pair)
        run.call("check", None, "-data", name, "-check", ROOT, "-verify-content")
        check(files(dst) == before, "changed uploaded objects")
        with run.node("verify-" + name, name) as env:
            history = run.call("history", env, "revision", "list")
            check([r["revision"] for r in history] == list(reversed(versions)), "history mismatch")
            for revision, expected in versions.items():
                z = folder / "out.zip"
                run.call("download", env, "download", "/", z, "--revision", revision, "--zip")
                verify_archive(z, expected)
                z.unlink()
    return dict(revisions=len(versions), exports=2 * len(versions), tree=SOURCES["is"][3],
                full=(folder / "base.zip").stat().st_size, delta=(folder / "delta.zip").stat().st_size)


def release_upgrade(folder, source, old, new):
    """Exercise the final pre-reservation writer and the new reader on the same store."""
    store = folder / "upgrade"
    output = "source_code/projects/v8.zip"
    rule = dict(root=ROOT, mode="hybrid", snapshotKey="source_code/projects/{version_id}.zip",
                sourceURLPrefix="https://example.invalid")
    config = folder / "releases.json"
    config.write_text(json.dumps([rule]))
    opts = ["-source-zips", config]
    with old.node("legacy", store, options=opts) as writer:
        rev = old.call("upload", writer, "upload", source, "/", "--base", "0")["revision"]
    with new.node("reader", store, options=opts) as reader:
        work = folder / "changed"
        shutil.copytree(source, work)
        (work / "added").write_bytes(b"next")
        other = new.call("sync", reader, "sync", work, "/", "--verify", "--base", rev)["revision"]
        check(other != rev, "missing new revision")

    def run(build, action, revision, reject=False):
        args = [build.server, "-store", "disk", "-data", store, *opts, action, ROOT,
                "-revision", revision, "-version-id", "v8"]
        result = subprocess.run(args, cwd=folder, env=build.env, capture_output=True, timeout=90)
        check(result.returncode == int(reject), "unexpected mixed release result")
        if not reject:
            return json.loads(result.stdout)
        check(not result.stdout, "unexpected receipt")

    original = run(old, "-snapshot", rev)
    archive = store / output
    verify_archive(archive, files(source))
    check(original == dict(key=output, source_url="https://example.invalid/" + output,
                           revision=rev, sha256=digest(archive.read_bytes())), "invalid prior release")
    before = files(store)
    run(new, "-check", rev, True)
    run(new, "-snapshot", other, True)
    check(files(store) == before, "incorrect migration changed the store")
    check(run(new, "-snapshot", rev) == original, "changed existing receipt")
    after = files(store)
    added = set(after) - set(before)
    check(len(added) == 1 and Path(next(iter(added))).parent == PREFIX.parent / "releases"
          and before.items() <= after.items(), "migration must add only one record")
    archive.unlink()
    run(new, "-snapshot", other, True)
    check(not archive.exists(), "another revision acquired this URL")
    check(run(new, "-snapshot", rev) == run(new, "-check", rev) == original, "recovery changed receipt")
    check(files(store) == after, "recovery changed the store")
    return dict(legacyZipBytes=archive.stat().st_size, recordBytes=(store / next(iter(added))).stat().st_size,
                migrated=True, recovered=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scratch", type=Path)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    parser.add_argument("--releases", action="store_true", help="also migrate a hybrid release from PR 46")
    args = parser.parse_args()
    scratch = args.scratch.resolve()
    with TemporaryDirectory(dir=scratch) as tmp:
        root = Path(tmp)
        builds = [Run(path.resolve(), root) for path in (args.baseline, args.candidate)]
        ids = [dict(revision=server_revision(b.server), server=digest(b.server.read_bytes()),
                    client=digest(b.cli.read_bytes())) for b in builds]
        check(all(ids[0][key] != ids[1][key] for key in ids[0]), "duplicate builds")
        result = dict(builds=ids, **exercise(root, scratch / "sources/is", *builds))
        if args.releases:
            result.update(release_upgrade(root, scratch / "sources/is", *builds))
        print(json.dumps(result))
