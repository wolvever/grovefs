"""Compare hybrid releases on local disk with 0 or 100 other roots and mappings."""
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
import time

from compare_projects import check, digest, files, fingerprint, verify, verify_archive
from journey_sources import SOURCES
from journeys import PREFIX, ROOT, Run, SUFFIX
from parallel import server_revision
from root_drill import compilers, seed

DIRECTORY = "source_code/projects/app"
ORIGIN = "https://example.invalid"


def measure(run, store, n, src, index, version):
    root = store / PREFIX
    check(not root.exists() and len(list(root.parent.glob("*/head"))) == n, "wrong initial roots")
    rules = [dict(root=ROOT, mode="hybrid", snapshotKey=DIRECTORY + "/{version_id}.zip", sourceURLPrefix=ORIGIN)]
    if n:
        rules.append(dict(root="/existing/{app_id}", mode="hybrid", apps=[str(i) for i in range(n)],
                          snapshotKey="source_code/projects/{app_id}/{version_id}.zip"))
    (run.folder / "map.json").write_text(json.dumps(rules))
    opts = ["-source-zips", "map.json"]
    work, checkout = run.folder / "work", run.folder / "checkout"
    shutil.copytree(src, work)
    with run.node("writer", store, options=opts) as writer:
        first = run.call("upload", writer, "upload", work, "/", "--base", "0")["revision"]
        sync = ["sync", work, "/", "--base", first, "--verify"]
        idle = run.call("idle", writer, *sync)
        check(idle["revision"] == first and not idle.get("sent"), "unexpected idle publication")
        path = work / "utilities.ts"
        data, st = path.read_bytes(), path.stat()
        edited = bytes([data[0] ^ 1]) + data[1:]
        path.write_bytes(edited)
        os.utime(path, ns=(st.st_atime_ns, st.st_mtime_ns))
        check(path.stat().st_mtime_ns == st.st_mtime_ns, "mtime changed")
        rev = run.call("edit", writer, *sync)["revision"]
        check(rev != first, "missed same-size edit")
    expected = {**index, path.name: digest(edited)}
    with run.node("reader", store, options=opts) as reader:
        run.call("checkout", reader, "download", "/", checkout, "--revision", first)
        verify(checkout, index)
        run.call("pull", reader, "sync", checkout, "/", "--pull", "--revision", rev)
        verify(checkout, expected)

    def receipt(label, action):
        cmd = [run.server, "-store", "disk", "-data", store, *opts, action, ROOT,
               "-revision", rev, "-version-id", version]
        start = time.perf_counter()
        p = subprocess.run(cmd, cwd=run.folder, env=run.env, capture_output=True, timeout=60)
        run.ms[label] = round(1000 * (time.perf_counter() - start), 3)
        check(p.returncode == 0, f"{label}: exit {p.returncode}")
        return json.loads(p.stdout)

    key = f"{DIRECTORY}/{version}.zip"
    # The disk namespace is empty. This fixture uses only lowercase ASCII keys.
    marker = PREFIX.parent / "releases" / digest(b"\0" + key.encode())
    archive, claim = store / key, store / marker
    check(not archive.exists() and not claim.exists(), "unexpected automatic publication")
    result = receipt("export", "-snapshot")
    verify_archive(archive, expected)
    sha = digest(archive.read_bytes())
    check(result == dict(revision=rev, key=key, sha256=sha, source_url=ORIGIN + "/" + key), "wrong release")
    raw = claim.read_bytes()
    record = json.loads(raw)
    check(record["root"] == PREFIX.name and record["revision"] == rev and record["sha256"] == sha,
          "wrong private release claim")
    before = files(root)
    stamps = [f.stat().st_mtime_ns for f in (archive, claim)]
    check(receipt("check", "-check") == result, "release check returned a different receipt")
    check(files(root) == before and [f.stat().st_mtime_ns for f in (archive, claim)] == stamps,
          "release check changed stored data")
    shutil.rmtree(root)
    return {key: sha, marker.as_posix(): digest(raw)}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scratch", type=Path)
    parser.add_argument("bin", type=Path)
    parser.add_argument("--pairs", type=int, default=12)
    args = parser.parse_args()
    scratch, tools = args.scratch.resolve(), args.bin.resolve()
    check(not scratch.is_relative_to(Path(__file__).resolve().parents[1]), "use private external scratch")
    check(shutil.disk_usage(scratch).free >= 2 << 30 and args.pairs > 0, "need 2 GiB and positive pairs")
    src = scratch / "sources/is"
    index = files(src)
    tree = fingerprint(index)
    check(tree == SOURCES["is"][3], "wrong input")
    binaries = [tools / (name + SUFFIX) for name in ("packfs", "packfsd")]
    revision = server_revision(binaries[1])
    hashes = [digest(f.read_bytes()) for f in binaries]
    with TemporaryDirectory(dir=scratch) as tmp:
        folder = Path(tmp)
        stores = {0: folder / "empty", 100: folder / "populated"}
        for store in stores.values():
            store.mkdir()
        other = seed(Run(tools, folder), [src], stores[100])
        expected = {0: {}, 100: other.copy()}
        pair, attempt = 1, 0
        while pair <= args.pairs:
            while compilers():
                time.sleep(3)
            attempt += 1
            block = []
            for pos, n in enumerate((0, 100) if pair % 2 else (100, 0)):
                # Never reuse a key, including when repeating a busy pair.
                version = f"v{attempt:08d}-{n:03d}"
                with TemporaryDirectory(dir=folder) as case:
                    run = Run(tools, Path(case))
                    row = dict(project="is-hybrid", tree=tree, serverRevision=revision, sha256=hashes,
                               pair=pair, existing=n, position=pos, version=version, compilers=compilers(), ms=run.ms)
                    try:
                        expected[n].update(measure(run, stores[n], n, src, index, version))
                    except Exception as e:
                        print(json.dumps(dict(row, verified=False, error=type(e).__name__)), flush=True)
                        raise
                    row["compilers"] = max(row["compilers"], compilers())
                    block.append(row)
            busy = any(row["compilers"] for row in block)
            for row in block:
                print(json.dumps(dict(row, verified=not busy), separators=(",", ":")),
                      file=sys.stderr if busy else sys.stdout, flush=True)
            if not busy:
                pair += 1
        # Keep every claim and ZIP until the final check. Each trial adds
        # only those two objects. No file of any unrelated root may change.
        isolated = all(files(store) == expected[n] for n, store in stores.items())
        check([digest(f.read_bytes()) for f in binaries] == hashes, "build changed")
        print(json.dumps(dict(seedObjects=len(other), isolated=isolated)), flush=True)
        check(isolated, "unexpected change to another root, claim or ZIP")


if __name__ == "__main__":
    main()
