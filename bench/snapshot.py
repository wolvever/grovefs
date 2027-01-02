"""Measure one edit per fresh store. Check competing writers and ZIPs outside the timer."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
from io import BytesIO
import json
from pathlib import Path
import shutil
from statistics import median
import subprocess
import sys
from tempfile import TemporaryDirectory
from threading import Barrier
from time import perf_counter_ns
import zipfile

import requests

from compare_projects import check, digest, files, fingerprint, verify_archive
from continuity import footprint
from journey_sources import SOURCES
from journeys import PREFIX, ROOT, Run, SUFFIX
from pair_stats import stats
from parallel import server_revision

MODES = ("default", "linked", "hybrid", "snapshot")
DIR = "source_code/projects"
URL = "https://example.invalid"


@contextmanager
def node(run, store, name, options):
    with run.node(name, store, options=options) as env, requests.Session() as client:
        client.trust_env = False
        client.headers.update({"X-PackFS-Root": ROOT, "Authorization": "Bearer " + env["PACKFS_TOKEN"]})

        def request(method="GET", route="files/content", **args):
            return client.request(method, env["PACKFS_URL"] + "/api/v2/" + route,
                                  allow_redirects=False, timeout=30, **args)
        yield request


def put(request, base, token, data, name=""):
    seed = not name
    media = "application/zip" if seed else "application/octet-stream"
    return request("PUT", params=dict(path="/" + name, baseRevision=base), data=data,
                   headers={"Content-Type": media, "Idempotency-Key": token})


def history(request):
    r = request(route="revisions")
    check(r.status_code == 200, "history unavailable")
    return [v["revision"] for v in r.json()]


def compete(nodes, base, name):
    start = Barrier(2)

    def write(i):
        start.wait(timeout=10)
        return put(nodes[i], base, str(i), bytes([i]) * 211, name)

    with ThreadPoolExecutor(max_workers=2) as pool:
        replies = list(pool.map(write, (0, 1)))
    status = [r.status_code for r in replies]
    check(sorted(status) == [200, 409], "expected exactly one winner")
    i = status.index(200)
    data = bytes([i]) * 211
    retry = put(nodes[1 - i], base, str(i), data, name)
    winner = replies[i].json()
    check(winner["parent"] == base and retry.status_code == 200 and retry.json() == winner, "invalid retry")
    return winner["revision"], digest(data)


def trial(run, mode, raw, index, name, old=None):
    legacy = mode.startswith("base-")
    mode = mode.removeprefix("base-")
    store = run.folder / "store"
    public = store / DIR
    public.mkdir(parents=True)
    original = public / "original.zip"
    original.write_bytes(raw)
    sha = digest(raw)
    options = []
    if mode == "default":
        with node(run, store, "seed", options) as seed:
            check(put(seed, "0", "seed", raw).status_code == 200, "seed failed")
    else:
        rule = dict(root=ROOT, directory=DIR, releases=[dict(key=original.name, sha256=sha)])
        if not legacy:
            rule["mode"] = mode
        if mode != "linked":
            rule.update(snapshotKey=DIR + "/{version_id}.zip", sourceURLPrefix=URL)
        (run.folder / "map.json").write_text(json.dumps([rule]))
        options = ["-source-zips", "map.json"]
        run.call("link", None, "-data", store, *options, "-link-zip", ROOT, "-base", "0", "-sha256", sha)
    check((store / PREFIX / "uploads").exists() == (mode == "default"), "wrong seed path")

    with node(run, store, "first", options) as a, node(run, store, "second", options) as b:
        first, = history(a)
        check(history(b) == [first], "inconsistent seed")
        before, objects = footprint(store)
        public_before, count = footprint(public)
        data = b"a" * 211
        start = perf_counter_ns()
        result = put(a, first, "edit", data, name)
        elapsed = perf_counter_ns() - start
        check(result.status_code == 200 and result.json()["parent"] == first, "edit failed")
        edited = result.json()["revision"]
        after, total = footprint(store)
        public_after, new_count = footprint(public)
        check(new_count - count == int(mode == "snapshot"), "wrong snapshot count")
        check(history(b) == [edited, first], "peer missed edit")
        last, changed = compete((a, b), edited, name)

    expected = {first: index, edited: {**index, name: digest(data)}, last: {**index, name: changed}}
    check(len(expected) == 3, "duplicate revision")
    unpublished = 0
    if mode == "hybrid":
        check(files(public) == {original.name: sha}, "implicit hybrid release")
        # Publish a retained revision after another writer advances the head.
        p = subprocess.run([run.server, "-store", "disk", "-data", store, *options, "-snapshot", ROOT,
                            "-revision", edited, "-version-id", "v7"], cwd=run.folder, env=run.env,
                           capture_output=True, timeout=60)
        check(p.returncode == 0, "explicit release failed")
        receipt = json.loads(p.stdout)
        key = DIR + "/v7.zip"
        check(receipt["key"] == key and receipt["source_url"] == URL + "/" + key
              and receipt["revision"] == edited and receipt["sha256"] == digest((store / key).read_bytes()),
              "wrong release receipt")
        verify_archive(store / key, expected[edited])
    elif mode == "snapshot":
        for rev in expected:
            verify_archive(public / (rev + ".zip"), expected[rev])
        # A contender can stage a complete ZIP before losing the head CAS.
        unpublished = footprint(public)[1] - 1 - len(expected)
        check(0 <= unpublished <= 1, "unexpected number of staged ZIPs")
    else:
        check(files(public) == {original.name: sha}, "unexpected external object")
    check(original.read_bytes() == raw, "changed original")
    with node(run, store, "cold", options) as cold:
        check(history(cold) == [last, edited, first], "wrong history after restart")
        for rev, contents in expected.items():
            r = cold(params=dict(path="/", revision=rev))
            check(r.status_code == 200 and r.headers.get("X-PackFS-Revision") == rev, "wrong pinned revision")
            verify_archive(BytesIO(r.content), contents)
    if old and mode in ("snapshot", "hybrid"):
        # Supply the same read grants to an old node, omitting the new fields.
        legacy_rule = {k: rule[k] for k in ("root", "directory", "releases")}
        (run.folder / "old.json").write_text(json.dumps([legacy_rule]))
        with node(Run(old, run.folder), store, "previous", ["-source-zips", "old.json"]) as peer:
            if mode == "snapshot":
                check(peer(route="revisions").status_code == 500, "old server read a v4 head")
                check(put(peer, last, "old", b"x", name).status_code == 500, "old server modified a v4 head")
            else:
                check(history(peer) == [last, edited, first], "old server lost hybrid edits")
    return dict(editMS=elapsed / 1e6, addedBytes=after - before, addedObjects=total - objects,
                publicBytes=public_after - public_before, publicObjects=new_count - count, unpublished=unpublished)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("scratch", type=Path)
    parser.add_argument("bin", type=Path)
    parser.add_argument("--baseline", type=Path, help="previous clean build directory with packfsd")
    parser.add_argument("--pairs", type=int, default=12)
    args = parser.parse_args()
    root, binaries = args.scratch.resolve(), args.bin.resolve()
    check(not root.is_relative_to(Path(__file__).resolve().parents[1]), "use private external scratch")
    check(args.pairs > 0 and shutil.disk_usage(root).free >= 1 << 30, "need pairs and 1 GiB free")
    old = args.baseline.resolve() if args.baseline else None
    modes = ("base-default", "base-linked", *MODES) if old else MODES
    builds = {}
    for folder in [binaries, old] if old else [binaries]:
        server = folder / ("packfsd" + SUFFIX)
        builds[folder] = dict(serverRevision=server_revision(server), sha256=digest(server.read_bytes()))
    for field in ("serverRevision", "sha256"):
        check(len({b[field] for b in builds.values()}) == (2 if old else 1), "same server build")
    src = root / "sources/is"
    index = files(src)
    tree = fingerprint(index)
    check(tree == SOURCES["is"][3], "unexpected source tree")
    edited, = [n for n in index if (src / n).stat().st_size == 211]
    buf = BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        for name in sorted(index):
            z.writestr(zipfile.ZipInfo(name), (src / name).read_bytes(), compress_type=zipfile.ZIP_DEFLATED)
    raw = buf.getvalue()
    verify_archive(BytesIO(raw), index)
    trials = {mode: [] for mode in modes}
    for i in range(args.pairs):
        # Each mode follows each other mode once per complete cycle.
        for pos, step in enumerate((0, 1, 5, 2, 4, 3) if old else (0, 1, 3, 2)):
            mode = modes[(i + step) % len(modes)]
            folder_bin = old if mode.startswith("base-") else binaries
            row = dict(**builds[folder_bin], tree=tree, seedSHA256=digest(raw), edit=edited, pair=i + 1, position=pos, mode=mode)
            with TemporaryDirectory(dir=root) as folder:
                try:
                    values = trial(Run(folder_bin, Path(folder)), mode, raw, index, edited, old)
                except Exception as e:
                    print(json.dumps(dict(row, verified=False, error=type(e).__name__)), flush=True)
                    raise
            trials[mode].append(values)
            print(json.dumps(dict(row, **values, verified=True), separators=(",", ":")), flush=True)
    for folder, build in builds.items():
        check(digest((folder / ("packfsd" + SUFFIX)).read_bytes()) == build["sha256"], "binary changed")
    print("mode,pairs,minMS,medianMS,p95MS,maxMS,reference,pairedPct,wins,addedBytes,addedObjects,publicBytes,publicObjects,unpublishedTotal",
          file=sys.stderr)
    for mode, rows in trials.items():
        ref = ("base-default" if mode.endswith("default") else "base-linked") if old else "default"
        delta = [b["editMS"] / a["editMS"] - 1 for a, b in zip(trials[ref], rows)]
        print(mode, len(rows), *stats([r["editMS"] for r in rows]), ref, round(100 * median(delta), 2),
              sum(x < 0 for x in delta),
              *(median(r[k] for r in rows) for k in ("addedBytes", "addedObjects", "publicBytes", "publicObjects")),
              sum(r["unpublished"] for r in rows), sep=",", file=sys.stderr)


if __name__ == "__main__":
    main()
