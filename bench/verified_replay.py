"""Repeat verified Git uploads on fixed source trees. Check every revision after publication."""
import argparse
import json
from pathlib import Path
import shutil
from tempfile import TemporaryDirectory

from compare_projects import PROJECTS, check, checkout, digest, fingerprint, verify
from journeys import Run, SUFFIX
from parallel import server_revision
from replay import export


def measure(tools, folder, sources):
    run = Run(tools, folder)
    versions = []
    sent = []
    store = folder / "store"
    store.mkdir()
    with run.node("writer", store) as env:
        for i, (src, _) in enumerate(sources):
            if i == 0:
                result = run.call("first", env, "upload", src, "/")
            else:
                result = run.call(f"edit{i}", env, "sync", src, "/", "--base", versions[-1], "--delete", "--verify")
            check(result["revision"] not in versions, "missing Git change")
            versions.append(result["revision"])
            sent.append(result["sent"])
    with run.node("reader", store) as env:
        for i, (_, index) in enumerate(sources):
            export(run, env, f"restore{i}", versions[i], index)
    return dict(ms=run.ms, sent=sent, verified=len(versions))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("data", type=Path, help="prepared compare_projects directory with oldlinux and newlinux")
    parser.add_argument("--project", default="codex", choices=[k for k, v in PROJECTS.items() if v[2]])
    parser.add_argument("--pairs", type=int, default=12)
    args = parser.parse_args()
    data = args.data.resolve()
    check(args.pairs > 0 and shutil.disk_usage(data).free >= 6 << 30, "need positive pairs and 6 GiB free")
    rows = [json.loads(s) for s in (data / "fixtures.jsonl").read_text().splitlines()]
    steps = [r for r in rows if r["project"] == args.project]
    _, tip, count = PROJECTS[args.project]
    check(len(steps) == count + 1 and steps[-1]["commit"] == tip, "wrong Git history")
    builds = {k: data / (k + "linux") for k in ("old", "new")}
    revisions = {k: server_revision(v / ("packfsd" + SUFFIX)) for k, v in builds.items()}
    hashes = {k: [digest((v / (n + SUFFIX)).read_bytes()) for n in ("packfs", "packfsd")] for k, v in builds.items()}
    check(revisions["old"] != revisions["new"] and all(a != b for a, b in zip(hashes["old"], hashes["new"])),
          "duplicate build")
    with TemporaryDirectory(dir=data) as tmp:
        sources = []
        for i, row in enumerate(steps):
            src = Path(tmp) / str(i)
            index = checkout(args.project, i, src, {}, data)
            check(row["step"] == i and fingerprint(index) == row["tree"], "wrong Git tree")
            verify(src, index)
            sources.append((src, index))
        for pair in range(1, args.pairs + 1):
            for order, k in enumerate(builds if pair % 2 else reversed(builds)):
                with TemporaryDirectory(dir=tmp) as case:
                    result = measure(builds[k], Path(case), sources)
                    print(json.dumps(dict(result, project=args.project, pair=pair, order=order, variant=k,
                                          serverRevision=revisions[k], sha256=hashes[k], commits=[r["commit"] for r in steps]),
                                     separators=(",", ":")), flush=True)
        for src, index in sources:
            verify(src, index)


if __name__ == "__main__":
    main()
