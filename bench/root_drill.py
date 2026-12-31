"""Compare 0 and 100 idle roots, or break and repair a mixed source ZIP root."""
import argparse
import json
import os
from pathlib import Path
import shutil
import struct
from tempfile import TemporaryDirectory
import zipfile

import psutil

from compare_projects import check, digest, files, fingerprint, verify_archive
from continuity import footprint
from journey_sources import SOURCES
from journeys import NOTE, PREFIX, ROOT, Run, SUFFIX


def compilers():
    return sum(p.info["name"] in {"rustc", "clang", "compile", "link"}
               for p in psutil.process_iter(["name"]))


def seed(run, sources, store):
    with run.node("seed", store) as env:
        for i in range(100):
            scope = f"/existing/{i}"
            plan = run.call("seed", env, "upload", sources[i % len(sources)], "/", "--base", "0", root=scope)
            check(plan["revision"] and (store / PREFIX.parent / digest(scope.encode()) / "head").is_file(),
                  "missing seed publication")
    return files(store)


def link(run, store, src, index):
    key = "existing/source.zip"
    source = store / key
    source.parent.mkdir(exist_ok=True)
    with zipfile.ZipFile(source, "x") as z:
        for name in sorted(index):
            z.writestr(zipfile.ZipInfo(name), (src / name).read_bytes(), compress_type=zipfile.ZIP_DEFLATED)
    sha = digest(source.read_bytes())
    (run.folder / "bindings.json").write_text(json.dumps([dict(root=ROOT, key=key, sha256=sha)]))
    options = ["-source-zips", "bindings.json"]
    run.call("link", None, "-data", store, *options, "-link-zip", ROOT, "-base", "0", "-sha256", sha)
    check(not (store / PREFIX / "uploads").exists(), "link copied a payload")
    return source, sha, options


def measure(run, store, n, work, index, path, member):
    root = store / PREFIX
    check(not root.exists() and len(list(root.parent.glob("*/head"))) == n, "wrong root count")
    target = work / path
    raw, st = target.read_bytes(), target.stat()
    edited = bytes([raw[0] ^ 1]) + raw[1:]

    def write(data):
        target.write_bytes(data)
        os.utime(target, ns=(st.st_atime_ns, st.st_mtime_ns))
        check(target.stat().st_mtime_ns == st.st_mtime_ns, "mtime changed")

    with run.node("writer", store) as env:
        base = run.call("upload", env, "upload", work, "/", "--base", "0")["revision"]
        stored, objects = footprint(root)
        sync = ["sync", work, "/", "--base", base, "--verify"]
        same = run.call("verifiedIdle", env, *sync)
        check(same["revision"] == base and not same.get("sent"), "unexpected idle publication")
        write(edited)
        rev = run.call("verifiedEdit", env, *sync)["revision"]
        check(rev != base, "missed equal-size edit")
        write(raw)
        for label, revision, expected in (("initial", base, index), ("edited", rev, {**index, path: digest(edited)})):
            run.call(label, env, "download", "/", label + ".zip", "--zip", "--revision", revision)
            verify_archive(run.folder / (label + ".zip"), expected)
    shutil.rmtree(root)
    source, sha, opts = link(run, store, work, index)
    linked, linked_objects = footprint(root)
    data = (work / member).read_bytes()
    with run.node("reader", store, options=opts) as reader:
        for key in ("rangeCold", "rangeWarm"):
            run.preview(reader, "", member, data)
            run.ms[key] = run.ms.pop("preview")
        run.call("linkedExport", reader, "download", "/", "linked.zip", "--zip")
        verify_archive(run.folder / "linked.zip", index)
    check(digest(source.read_bytes()) == sha, "changed external ZIP")
    source.unlink()
    shutil.rmtree(root)
    return dict(bytes=stored, objects=objects, linkedBytes=linked, linkedObjects=linked_objects)


def damage(run, src, index):
    f = run.folder
    store = f / "store"
    store.mkdir()
    source, sha, opts = link(run, store, src, index)
    safe = f / "safe"
    safe.mkdir(mode=0o700)
    args = ["-data", store, *opts]
    backup = [*args, "-backup-metadata", ROOT, "-backup-dir", safe]
    restore = [*args, "-restore-metadata", ROOT, "-backup-dir", safe]
    audit = [*args, "-check", ROOT, "-backup-dir", safe]
    run.call("full", None, *backup)
    root = store / PREFIX
    head = root / "head"
    first_head = head.read_bytes()
    note = b"Managed after import\n"
    edits = f / "edits"
    edits.mkdir()
    (edits / NOTE).write_bytes(note)
    with run.node("editor", store, options=opts) as env:
        first = run.call("history", env, "revision", "list")[0]["revision"]
        second = run.call("edit", env, "sync", edits, "/", "--base", first, "--change", NOTE)["revision"]
        check(first != second and NOTE not in index, "unexpected edit")
    run.call("rotate", None, *backup)
    pair = files(safe)
    latest = head.read_bytes()
    head.write_bytes(first_head)
    check(b"rollback" in run.call("rollback", None, *audit, reject=True), "checkpoint accepted rollback")
    check(b"rollback" in run.call("rotateBlocked", None, *backup, reject=True), "rotation missed rollback")
    check(head.read_bytes() == first_head and files(safe) == pair, "rollback changed state")
    head.write_bytes(latest)

    # A valid head and backup cannot justify overwriting a different retained view.
    view = root / "views" / first
    saved = view.read_bytes()
    view.write_bytes(saved[:len(saved)//2])
    before = files(store)
    check(b"differs from backup" in run.call("damagedView", None, *restore, reject=True), "missed view conflict")
    check(b"metadata" in run.call("gcBlocked", None, *args, "-gc", ROOT, reject=True), "GC missed damaged view")
    check(files(store) == before, "changed damaged store")
    view.unlink()
    head.unlink()
    payload, = [p for p in (root / "uploads").glob("*/*") if p.name != "plan" and p.suffix != ".blocks"]
    for key, path in (("full", safe / "full.zip"), ("delta", safe / "latest.zip"),
                      ("source", source), ("managed", payload)):
        raw = path.read_bytes()
        if key == "full":
            # Change the stored member itself, never an optional ZIP field.
            with zipfile.ZipFile(path) as z:
                info = z.getinfo("head")
                check(info.compress_type == zipfile.ZIP_STORED and info.file_size, "expected a stored head")
                offset = info.header_offset
            mid = offset + 30 + sum(struct.unpack_from("<HH", raw, offset + 26))
            path.write_bytes(raw[:mid] + bytes([raw[mid] ^ 1]) + raw[mid+1:])
        elif key == "delta":
            path.write_bytes(raw[:-22])
        else:
            path.unlink()
        damaged, archives = files(store), files(safe)
        error = run.call("reject-" + key, None, *restore, reject=True)
        if key == "full":
            check(b'invalid backup member "head"' in error, "missed head digest mismatch")
        elif key == "delta":
            check(b"not a valid zip" in error, "missed truncated ZIP")
        elif key == "source":
            check(b"source.zip" in error, "missed absent source")
        elif key == "managed":
            check(b"missing retained object" in error, "missed absent payload")
        check(files(store) == damaged and files(safe) == archives, "wrote before complete preflight")
        path.write_bytes(raw)
    run.call("repair", None, *restore)
    restored = files(store)
    run.call("retry", None, *restore)
    check(view.read_bytes() == saved and files(store) == restored, "non-idempotent repair")
    for key, path in (("source", source), ("managed", payload)):
        raw = path.read_bytes()
        path.write_bytes(bytes(len(raw)))
        run.call("presence-" + key, None, *audit)
        error = run.call("corrupt-" + key, None, *audit, "-verify-content", reject=True)
        check(b"verify content at revision" in error, "missed payload corruption")
        path.write_bytes(raw)
    run.call("deep", None, *audit, "-verify-content")
    with run.node("clean", store, options=opts) as reader:
        for label, rev, expected in (("base", first, index), ("new", second, {**index, NOTE: digest(note)})):
            run.call("export-" + label, reader, "download", "/", rev + ".zip", "--revision", rev, "--zip")
            verify_archive(f / (rev + ".zip"), expected)
    check(files(safe) == pair and files(store) == restored and digest(source.read_bytes()) == sha,
          "unexpected repair side effect")
    return dict(exports=2, fullBytes=(safe / "full.zip").stat().st_size,
                deltaBytes=(safe / "latest.zip").stat().st_size)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=["damage", "measure"])
    parser.add_argument("scratch", type=Path)
    parser.add_argument("bin", type=Path)
    parser.add_argument("projects", nargs="*")
    parser.add_argument("--pairs", type=int, default=12)
    args = parser.parse_args()
    scratch, tools = args.scratch.resolve(), args.bin.resolve()
    check(not scratch.is_relative_to(Path(__file__).resolve().parents[1]), "use private external scratch")
    check(shutil.disk_usage(scratch).free >= 2 << 30 and args.pairs > 0, "need 2 GiB and positive pairs")
    projects = args.projects or list(SOURCES)
    check(len(set(projects)) == len(projects) and set(projects) <= SOURCES.keys(), "invalid projects")
    sources = [scratch / "sources" / p for p in projects]
    hashes = [digest((tools / (c + SUFFIX)).read_bytes()) for c in ("packfs", "packfsd")]
    for src in sources:
        check(fingerprint(files(src)) == SOURCES[src.name][3], "source mismatch")
    timed = args.action == "measure"
    with TemporaryDirectory(dir=scratch) as tmp:
        folder = Path(tmp)
        stores = [folder / "empty", folder / "populated"]
        if timed:
            for store in stores:
                store.mkdir()
            before = seed(Run(tools, folder), sources, stores[1])
        for j, src in enumerate(sources):
            index = files(src)
            work = folder / "work"
            if timed:
                shutil.copytree(src, work)
                sizes = {k: (work / k).stat().st_size for k in sorted(index)}
                path = max(sizes, key=sizes.get)
                member = max((k for k, size in sizes.items() if 8 <= size <= 1 << 20), key=sizes.get)
            for i in range(args.pairs if timed else 1):
                order = [0, 100][::1 if (i+j)%2 == 0 else -1] if timed else [0]
                for pos, n in enumerate(order):
                    with TemporaryDirectory(dir=folder) as case:
                        run = Run(tools, Path(case))
                        row = dict(project=src.name, tree=fingerprint(index), sha256=hashes,
                                   pair=i+1, position=pos, existing=n, ms=run.ms, compilers=compilers())
                        try:
                            if timed:
                                row.update(measure(run, stores[n//100], n, work, index, path, member))
                            else:
                                row.update(damage(run, src, index))
                        except Exception as e:
                            print(json.dumps(dict(row, verified=False, error=type(e).__name__)), flush=True)
                            raise
                        row["compilers"] = max(row["compilers"], compilers())
                        print(json.dumps(dict(row, verified=True), separators=(",", ":")), flush=True)
            if timed:
                check(files(work) == index, "fixture copy changed")
                shutil.rmtree(work)
        if timed:
            isolated = not files(stores[0]) and files(stores[1]) == before
            print(json.dumps(dict(seedObjects=len(before), isolated=isolated)), flush=True)
            check(isolated, "unrelated root changed")


if __name__ == "__main__":
    main()
