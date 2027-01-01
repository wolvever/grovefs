"""Measure optional replay packs or recover a mapped ZIP root from payloads alone."""
import argparse
import json
from pathlib import Path
import shutil
import struct
from tempfile import TemporaryDirectory
import zipfile

from compare_projects import check, digest, files, fingerprint, verify_archive
from continuity import footprint
from journey_sources import SOURCES
from journeys import NOTE, PREFIX, ROOT, Run, SUFFIX
from root_drill import compilers

KEY = Path("source_code/projects/app/v1.zip")
OPTIONS = ["-source-zips", "bindings.json"]
TEXT = b"Ready for review\n"


def bind(folder, app, sha):
    release = dict(app=app, key=KEY.name, sha256=sha)
    row = dict(root="/team/{app}", directory="source_code/projects/{app}", releases=[release])
    tmp = folder / "new.json"
    tmp.write_text(json.dumps([row]))
    tmp.replace(folder / "bindings.json")


def export(run, reader, label, revision, index):
    archive = run.folder / "check.zip"
    run.call(label, reader, "download", "/", archive, "--zip", "--revision", revision)
    verify_archive(archive, index)
    archive.unlink()


def recover(run, history, versions):
    store, lost = run.folder / "store", run.folder / "lost"
    uploads = lost / PREFIX / "uploads"
    source = lost / KEY
    source.parent.mkdir(parents=True)
    shutil.copyfile(store / KEY, source)
    shutil.copytree(store / PREFIX / "uploads", uploads, ignore=shutil.ignore_patterns("plan", "*.blocks"))
    # An unrelated incomplete publication must never enter the acknowledged chain.
    orphan = uploads / ("f" * 32) / "0"
    orphan.parent.mkdir()
    orphan.write_bytes(b"partial upload")
    surviving = files(lost)
    admin = ["-data", lost, *OPTIONS]
    replay = [*admin, "-replay", ROOT, "-revision", history[0]["revision"]]
    packs = [uploads / rev / "0" for rev in versions]
    for label, path in zip(("source", "base", "edit", "move", "delete"), [source, *packs]):
        raw = path.read_bytes()
        faults = ["missing", "corrupt"]
        if label == "edit":
            check(raw.count(TEXT) == 1, "expected one uncompressed note")
            faults.append("payload")
        for fault in faults:
            if fault == "missing":
                path.unlink()
            elif fault == "payload":
                path.write_bytes(raw.replace(TEXT, b"!" + TEXT[1:]))
            else:
                path.write_bytes(bytes(len(raw)))
            before = files(lost)
            run.call(fault + "-" + label, None, *replay, reject=True)
            check(files(lost) == before, "failed replay changed the replica")
            path.write_bytes(raw)
    run.call("replay", None, *replay)
    run.call("deep", None, *admin, "-check", ROOT, "-verify-content")
    restored = files(lost)
    check(all(restored[k] == v for k, v in surviving.items()), "replay changed a surviving object")
    run.call("occupied", None, *replay, reject=True)
    check(files(lost) == restored, "replay changed a published root")
    with run.node("recovered", lost, options=OPTIONS) as reader:
        check(run.call("restoredHistory", reader, "revision", "list") == history, "history changed")
        for i, (rev, index) in enumerate(versions.items()):
            export(run, reader, f"read{i}", rev, index)
    return dict(exports=len(versions), restoredBytes=footprint(lost / PREFIX)[0])


def rotate(run, store, sha, index, parent):
    # Reuse the same release after a deletion. Only the new interval survives.
    run.call("relink", None, "-data", store, *OPTIONS, "-link-zip", ROOT, "-base", parent, "-sha256", sha)
    with run.node("next", store, options=OPTIONS) as env:
        base = run.call("nextBase", env, "revision", "list")[0]["revision"]
        versions = {base: index}
        tip = base
        patch = run.folder / "patch.zip"
        for i in range(3):
            name = NOTE + str(i)
            text = (TEXT + bytes([65 + i])) * 48
            check(name not in index, "path collision")
            with zipfile.ZipFile(patch, "w") as z:
                z.writestr(zipfile.ZipInfo(name), text, compress_type=zipfile.ZIP_STORED)
            rev = run.call(f"patch{i}", env, "upload", patch, "/", "--base", tip, "--extract")["revision"]
            versions[rev] = {**versions[tip], name: digest(text)}
            tip = rev
        want = run.call("nextHistory", env, "revision", "list")[:4]
    check([r["revision"] for r in want] == list(reversed(versions)), "wrong interval")
    replica = run.folder / "interval"
    (replica / KEY).parent.mkdir(parents=True)
    shutil.copyfile(store / KEY, replica / KEY)
    for rev in versions:
        key = PREFIX / "uploads" / rev / "0"
        (replica / key).parent.mkdir(parents=True)
        shutil.copyfile(store / key, replica / key)
    packed = replica / PREFIX / "uploads" / tip / "0"
    with zipfile.ZipFile(packed) as z:
        check(sorted(z.namelist()) == [NOTE + str(i) for i in range(3)], "expected a combined ZIP")
        check(all(f.compress_type == zipfile.ZIP_DEFLATED for f in z.infolist()), "expected compressed members")
        header = z.infolist()[0].header_offset
    replay = ["-data", replica, *OPTIONS, "-replay", ROOT, "-revision", tip]
    before = files(replica)
    run.call("strictGap", None, *replay, reject=True)
    check(files(replica) == before, "strict replay accepted an incomplete chain")
    for i, rev in enumerate(list(versions)[1:]):
        path = replica / PREFIX / "uploads" / rev / "0"
        raw = path.read_bytes()
        path.write_bytes(raw[:-1])
        run.call(f"truncated{i}", None, *replay, "-base", "latest", reject=True)
        path.write_bytes(raw)
        check(files(replica) == before, "damaged interval changed the replica")
    raw = packed.read_bytes()
    # Change a payload byte after the local ZIP header. Keep the receipt intact.
    name_len, extra_len = struct.unpack_from("<HH", raw, header + 26)
    offset = header + 30 + name_len + extra_len
    damaged = bytearray(raw)
    damaged[offset] ^= 128
    packed.write_bytes(damaged)
    run.call("compressedDamage", None, *replay, "-base", "latest", reject=True)
    packed.write_bytes(raw)
    check(files(replica) == before, "corrupt compressed member changed the replica")
    run.call("latest", None, *replay, "-base", "latest")
    with run.node("intervalReader", replica, options=OPTIONS) as reader:
        check(run.call("intervalHistory", reader, "revision", "list") == want, "interval changed")
        for i, (rev, expected) in enumerate(versions.items()):
            export(run, reader, f"interval{i}", rev, expected)
    return len(versions)


def trial(run, archive, sha, index, member, data, enabled, damage):
    store = run.folder / "store"
    source = store / KEY
    source.parent.mkdir(parents=True)
    shutil.copyfile(archive, source)
    bind(run.folder, "app", sha)
    flags = ["-recoverable"] if enabled else []
    run.call("link", None, "-data", store, *OPTIONS, "-link-zip", ROOT, "-base", "0", "-sha256", sha, *flags)
    root = store / PREFIX
    linked, count = footprint(root)
    edits = run.folder / "edits"
    edits.mkdir()
    renamed = "handoff.txt"
    check(NOTE not in index and renamed not in index, "path collision")
    (edits / NOTE).write_bytes(TEXT)
    with run.node("writer", store, options=OPTIONS) as env:
        first, = run.call("initial", env, "revision", "list")
        a = first["revision"]
        check((root / "uploads" / a / "0").is_file() == enabled, "wrong link mode")
        if damage:
            run.preview(env, a, member, data)
            bind(run.folder, "alt", sha)
            run.call("revoked", env, "download", "/" + member, "denied", "--revision", a, reject=True)
            check(not (run.folder / "denied").exists(), "revoked read wrote data")
            bind(run.folder, "app", sha)
            export(run, env, "reloaded", a, index)
        b = run.call("edit", env, "sync", edits, "/", "--base", a, "--change", NOTE)["revision"]
        c = run.call("move", env, "mv", "/" + NOTE, "/" + renamed, "--base", b)["revision"]
        d = run.call("delete", env, "rm", "/" + member, "--base", c)["revision"]
        history = run.call("history", env, "revision", "list")
    moved = {**index, renamed: digest(TEXT)}
    final = moved.copy()
    del final[member]
    versions = {a: index, b: {**index, NOTE: digest(TEXT)}, c: moved, d: final}
    check(len(versions) == 4 and [r["revision"] for r in history] == list(reversed(versions)), "wrong history")
    packs = [root / "uploads" / rev / "0" for rev in versions]
    check(all(p.is_file() == enabled for p in packs), "wrong replay mode")
    delta, = [p for p in (root / "uploads").glob("*/0") if zipfile.is_zipfile(p)]
    check((delta == packs[1]) == enabled, "wrong incremental ZIP mode")
    with zipfile.ZipFile(delta) as z:
        check(z.read(NOTE) == TEXT, "wrong incremental contents")
    size, n = footprint(root)
    upload_size, upload_count = footprint(root / "uploads")
    metrics = dict(linkedBytes=linked, linkedObjects=count, bytes=size, objects=n,
                   uploadBytes=upload_size, uploadObjects=upload_count)
    if damage:
        metrics.update(recover(run, history, versions))
        metrics["intervalExports"] = rotate(run, store, sha, index, d)
    else:
        with run.node("reader", store, options=OPTIONS) as reader:
            export(run, reader, "cold", d, final)
            export(run, reader, "warm", d, final)
    check(digest(source.read_bytes()) == sha, "changed external ZIP")
    return metrics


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
    hashes = [digest((tools / (c + SUFFIX)).read_bytes()) for c in ("packfs", "packfsd")]
    damage = args.action == "damage"
    for j, name in enumerate(projects):
        src = scratch / "sources" / name
        index = files(src)
        tree = fingerprint(index)
        check(tree == SOURCES[name][3], "source mismatch")
        member = max(sorted(index), key=lambda k: (src / k).stat().st_size)
        data = (src / member).read_bytes()
        with TemporaryDirectory(dir=scratch) as tmp:
            archive = Path(tmp) / "source.zip"
            with zipfile.ZipFile(archive, "x") as z:
                for path in sorted(index):
                    z.writestr(zipfile.ZipInfo(path), (src / path).read_bytes(), compress_type=zipfile.ZIP_DEFLATED)
            sha = digest(archive.read_bytes())
            for i in range(1 if damage else args.pairs):
                order = [True] if damage else [False, True][::1 if (i+j)%2 == 0 else -1]
                for pos, enabled in enumerate(order):
                    with TemporaryDirectory(dir=tmp) as case:
                        run = Run(tools, Path(case))
                        row = dict(project=name, tree=tree, sha256=hashes, sourceDigest=sha,
                                   sourceBytes=archive.stat().st_size, pair=i+1, position=pos,
                                   recoverable=enabled, ms=run.ms, compilers=compilers())
                        try:
                            row.update(trial(run, archive, sha, index, member, data, enabled, damage))
                        except Exception as e:
                            print(json.dumps(dict(row, verified=False, error=type(e).__name__)), flush=True)
                            raise
                        row["compilers"] = max(row["compilers"], compilers())
                        print(json.dumps(dict(row, verified=True), separators=(",", ":")), flush=True)


if __name__ == "__main__":
    main()
