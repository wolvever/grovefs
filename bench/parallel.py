"""Compare independent packfsd processes on shared disk, or summarize a JSONL run."""
import argparse
from contextlib import ExitStack
import csv
import json
from pathlib import Path
import re
import shutil
from statistics import median
import subprocess
import sys
from tempfile import TemporaryDirectory

import psutil

from compare_projects import check, digest, files, fingerprint
from journey_sources import SOURCES
from journeys import Run, SUFFIX
from pair_stats import stats

MODES = ("baseline", "candidate")
NODES = (1, 2, 4, 8)
REVISIONS = {1: 10, 8: 24}
PHASES = ("seed", "readCold", "readWarm", "write", "mixed", "retry", "stale")
COUNTS = ("conflicts", "packs", "views", "bytes")
STAGES = ("acquire", "toByte", "afterConn", "total")
RANKS = ("P50", "P95", "Max")
CALL_RANKS = ("P99", "Max")
CALL_STAGES = ("acquire", "toByte", "response")


def trace_keys(version):
    if version >= 4:
        return (*STAGES, "response"), ("P50", "P95", "P99", "Max")
    return STAGES, RANKS


def tails(version):
    stages, ranks = trace_keys(version)
    keys = [stage + rank for stage in stages for rank in ranks]
    if version >= 5:
        keys.extend(stage + "AtTotal" + rank for stage in CALL_STAGES for rank in CALL_RANKS)
    return keys


def phases(roots):
    return [name for name in PHASES if roots == 1 or name != "retry"]


def valid_revision(revision):
    return isinstance(revision, str) and re.fullmatch("[0-9a-f]{40}", revision)


def server_revision(binary):
    info = json.loads(subprocess.check_output(["go", "version", "-m", "-json", binary]))
    settings = {s["Key"]: s.get("Value") for s in info.get("Settings", [])}
    revision = settings.get("vcs.revision")
    check(info.get("Path") == "github.com/wolvever/packfs/cmd/packfsd" and settings.get("vcs") == "git"
          and settings.get("vcs.modified") == "false" and valid_revision(revision),
          "build packfsd in a clean Git checkout with VCS information")
    return revision


def trial(scratch, driver, binaries, nodes, roots, overlap=False):
    with TemporaryDirectory(dir=scratch) as tmp, ExitStack() as servers:
        folder = Path(tmp)
        db = folder / "db"
        db.mkdir()
        run = Run(binaries, folder)
        urls = [servers.enter_context(run.node(f"node{i}", db))["PACKFS_URL"] for i in range(nodes)]
        check(len(set(urls)) == nodes, "duplicate server address")
        env = dict(run.env, PACKFS_NODES=" ".join(urls), PACKFS_FIXTURE=str(scratch / "sources/is"),
                   PACKFS_PARALLEL_STORE=str(db), PACKFS_PARALLEL_ROOTS=str(roots))
        case = "Overlap" if overlap else "Load"
        p = subprocess.run([driver, "-test.v", f"-test.run=^TestProcess{case}$", "-test.count=1",
                            *(["-test.parallel=8"] if overlap else []), "-test.timeout=3m"],
                           cwd=tmp, env=env, text=True, capture_output=True, timeout=200)
        # Never echo arbitrary server or test diagnostics into the report.
        if p.returncode:
            locations = re.findall(r"\b\w+_test\.go:\d+", p.stdout)
            raise ValueError(f"driver exit {p.returncode} at {locations[-3:]}")
        procs = psutil.Process().children()
        check(len(procs) == nodes and all(p.name() == "packfsd" + SUFFIX for p in procs), "missing server")
        times = [p.cpu_times() for p in procs]
        resources = dict(user=sum(t.user for t in times), system=sum(t.system for t in times),
                         rssBytes=sum(p.memory_info().rss for p in procs))
        rows = [json.loads(line) for line in p.stdout.splitlines() if line.startswith("{")]
        check(len(rows) == 1 and rows[0]["roots"] == roots, "wrong root scenario")
        check(rows[0]["nodes"] == nodes, "wrong process count")
        return rows[0], resources


def validate(row):
    roots, mode = row["roots"], row["variant"]
    check(row["verified"] is True and row["tree"] == SOURCES["is"][3], "unverified run or source mismatch")
    check(type(row["nodes"]) is int and row["nodes"] in NODES
          and type(roots) is int and roots in REVISIONS, "invalid workload")
    check(row["conflicts"] == (35 if roots == 1 else 0), "unexpected conflicts")
    check(all(type(row[k]) is int and row[k] >= 0 for k in COUNTS) and row["bytes"], "invalid counts")
    check(all(type(row["phases"][k]) is int and row["phases"][k] > 0 for k in phases(roots)), "invalid timing")
    if "staleThrottled" in row:
        periods = row["staleThrottled"]
        check(type(periods) is int and periods >= -1, "invalid throttle count")
    legacy = "checkedHeads" not in row
    if any(k in row for k in ("formatVersion", "serverRevision", "staleTail", "checkedSnapshots")):
        version = row.get("formatVersion")
        check(type(version) is int and 2 <= version <= 6 and valid_revision(row.get("serverRevision")),
              "invalid process record version or server revision")
        check(("checkedSnapshots" in row) == (version >= 6), "wrong snapshot format")
        if version >= 6:
            check(type(row["checkedSnapshots"]) is int and row["checkedSnapshots"] == REVISIONS[roots],
                  "wrong checked snapshot count")
        check(("staleTail" in row) == (version >= 3), "wrong trace format")
        if version >= 3:
            stages, ranks = trace_keys(version)
            trace = row["staleTail"]
            check(isinstance(trace, dict) and all(type(trace.get(k)) is int for k in ("requests", "reused", *tails(version)))
                  and trace["requests"] == 128 and 0 <= trace["reused"] <= trace["requests"], "invalid stale trace")
            for stage in stages:
                times = [trace[stage + rank] for rank in ranks]
                check(times[0] >= (0 if stage == "response" else 1) and sorted(times) == times, "unordered stale ranks")
            for rank in ranks:
                if version >= 4:
                    check(trace["response" + rank] < trace["afterConn" + rank], "invalid response duration")
                check(trace["acquire" + rank] < trace["total" + rank]
                      and trace["toByte" + rank] <= trace["afterConn" + rank] < trace["total" + rank],
                      "inconsistent stale durations")
            if version >= 5:
                reused = 0
                for rank in CALL_RANKS:
                    times = [trace[stage + "AtTotal" + rank] for stage in CALL_STAGES]
                    check(sum(times) == trace["total" + rank] and times[0] > 0 and times[1] > 0 and times[2] >= 0
                          and all(t <= trace[k + "Max"] for t, k in zip(times, CALL_STAGES))
                          and times[1] + times[2] <= trace["afterConnMax"], "inconsistent stale call")
                    flag = trace.get("reusedAtTotal" + rank)
                    check(type(flag) is int and flag in (0, 1), "invalid connection reuse flag")
                    reused += flag
                check(0 <= trace["reused"] - reused <= trace["requests"] - len(CALL_RANKS),
                      "inconsistent stale reuse count")
        for key in ("checkedHeads", "checkedRoots"):
            check(type(row.get(key)) is int and row[key] == roots, f"wrong {key} count")
    elif "checkedRoots" in row:
        # Earlier trials compared a page-checking writer with one that only checked heads.
        checked = row["checkedRoots"]
        check(not legacy and type(checked) is int and checked == (roots if mode == "candidate" else 0),
              "wrong page checksum count")
        check(type(row["checkedHeads"]) is int and row["checkedHeads"] == roots, "missing head checksum")
    elif not legacy:
        expected = roots if mode == "candidate" else 0
        check(type(row["checkedHeads"]) is int and row["checkedHeads"] == expected, "wrong head checksum count")
    # This fixture retains every ZIP edit. Compaction folds donors into the
    # new pack. A losing writer must leave no extra pack or view on disk.
    for key in ("packs", "views"):
        count = row[key]
        check(count == REVISIONS[roots] or (legacy and mode == "baseline" and roots == 1 and count > REVISIONS[roots]),
              f"unexpected {mode} {key} for {roots} roots")


def prepare(paths, *, overlap=False):
    scratch, driver, before, after = (p.resolve() for p in paths)
    check(not scratch.is_relative_to(Path(__file__).resolve().parents[1]), "use private external scratch")
    bins = dict(zip(MODES, (before, after)))
    servers = {k: p / ("packfsd" + SUFFIX) for k, p in bins.items()}
    hashes = {k: digest(p.read_bytes()) for k, p in servers.items()}
    check(len(set(hashes.values())) == 2, "identical server binaries")
    revisions = {k: server_revision(p) for k, p in servers.items()}
    check(len(set(revisions.values())) == 2, "identical server revisions")
    driver_hash = digest(driver.read_bytes())
    builds = {k: dict(sha256=hashes[k], serverRevision=revisions[k], driverSHA256=driver_hash)
              for k in MODES}
    if not overlap:
        tree = fingerprint(files(scratch / "sources/is"))
        check(tree == SOURCES["is"][3], "wrong is source tree")
        for build in builds.values():
            build["tree"] = tree
    return scratch, driver, bins, builds


def run(paths, pairs, nodes):
    scratch, driver, bins, builds = prepare(paths)
    for n in nodes:
        check(shutil.disk_usage(scratch).free >= 1 << 30, "need 1 GiB free")
        # Split roots must not inherit the GC, caches or connection pools
        # of a shared-root run with a different number of abandoned writes.
        for roots in REVISIONS:
            for pair in range(1, pairs + 1):
                for pos, mode in enumerate(MODES if pair % 2 else MODES[::-1]):
                    result, resources = trial(scratch, driver, bins[mode], n, roots)
                    fields = ("nodes", "roots", "checkedHeads", "checkedRoots", "checkedSnapshots", "staleTail", *COUNTS)
                    check(all(k in result for k in fields), "rebuild the process test driver")
                    row = {k: result[k] for k in fields}
                    row.update(formatVersion=6, staleThrottled=result.get("staleThrottled", -1), **builds[mode],
                               phases={k: result["phases"][k] for k in phases(result["roots"])},
                               verified=result["verified"], variant=mode, pair=pair, position=pos,
                               servers=resources)
                    validate(row)
                    print(json.dumps(row, separators=(",", ":")), flush=True)


def check_overlap(row):
    check(type(row["roots"]) is int and row["roots"] in REVISIONS, "invalid root count")
    writes = row["roots"] * 8
    check(row["verified"] is True and all(type(row[k]) is int and row[k] == writes
          for k in ("writes", "overlaps", "retries")), "missing overlap or receipt")
    check(row["snapshots"] == writes + row["roots"], "missing pinned snapshot")
    check(all(type(row[k]) is int and row[k] >= 0 for k in ("oldReads", "newReads"))
          and row["oldReads"] + row["newReads"] == writes, "missing current read")


def overlap_trials(paths, repeats, nodes):
    # Use independent storage and calls outside the throughput comparison.
    scratch, driver, bins, builds = prepare(paths, overlap=True)
    for n in nodes:
        for roots in REVISIONS:
            for repeat in range(repeats):
                for mode in (MODES if repeat % 2 == 0 else MODES[::-1]):
                    row, _ = trial(scratch, driver, bins[mode], n, roots, overlap=True)
                    check_overlap(row)
                    print(json.dumps(dict(row, repeat=repeat + 1, variant=mode,
                                          **builds[mode]), separators=(",", ":")), flush=True)


def metric(row, key):
    if key.startswith("stale/"):
        name = key.split("/")[1]
        value = row["staleTail"][name]
        return value / 1e6 if name in tails(row.get("formatVersion")) else value
    return row[key] if key in COUNTS else row["phases"][key] / 1e6


def report(path, expected_pairs=None, expected_nodes=None):
    trials, hashes, revisions = {}, {}, {}
    with path.open(encoding="utf8") as src:
        for row in map(json.loads, src):
            validate(row)
            n, roots, pair, mode = (row[k] for k in ("nodes", "roots", "pair", "variant"))
            pos = row["position"]
            check(type(pair) is int and pair > 0 and type(pos) is int and pos in (0, 1)
                  and mode == MODES[(pair - 1 + pos) % 2],
                  "invalid variant order")
            if "serverRevision" in row:
                revision = row["serverRevision"]
                check(revisions.setdefault(mode, revision) == revision, "changed server revision")
            for key, value in ((mode, row["sha256"]), ("driver", row["driverSHA256"])):
                check(value and hashes.setdefault(key, value) == value, "changed executable")
            key = n, roots, pair, mode
            check(key not in trials, "duplicate trial")
            trials[key] = row
    check(trials and hashes.get("baseline") != hashes.get("candidate"), "need distinct builds")
    nodes = dict.fromkeys(key[0] for key in trials)
    pairs = max(key[2] for key in trials)
    check(expected_pairs is None or pairs == expected_pairs, "unexpected pair count")
    check(expected_nodes is None or nodes.keys() == set(expected_nodes), "unexpected node set")
    check(len(trials) == len(nodes) * len(REVISIONS) * pairs * 2, "incomplete pairs")
    formats = {("checkedHeads" in row, "checkedRoots" in row, row.get("formatVersion")) for row in trials.values()}
    check(len(formats) == 1, "mixed process driver formats")
    if revisions:
        check(len(set(revisions.values())) == 2, "identical server revisions")
        expected = [(n, roots, pair, mode) for n in nodes for roots in REVISIONS
                    for pair in range(1, pairs + 1) for mode in (MODES if pair % 2 else MODES[::-1])]
        check(list(trials) == expected, "wrong trial sequence")
    if (False, False, None) in formats:
        # The previous comparison measured lock contention against the pre-lock server.
        check(any(row["packs"] > REVISIONS[1] and row["views"] > REVISIONS[1]
                  for row in trials.values() if row["roots"] == 1 and row["variant"] == "baseline"),
              "baseline did not reproduce extra packs and views on a shared root")
    writer = csv.writer(sys.stdout, lineterminator="\n")
    writer.writerow(["nodes", "roots", "operation", "unit", "pairs", "min", "median", "p95", "max",
                     "new_min", "new_median", "new_p95", "new_max", "paired_pct", "wins"])
    # Each row summarizes ranks computed separately in each trial.
    version = next(iter(formats))[2]
    tail_keys = ["stale/" + k for k in ("requests", "reused", *tails(version))] if version and version >= 3 else []
    for n in sorted(nodes):
        for roots in REVISIONS:
            for op in (*phases(roots), *COUNTS, *tail_keys):
                old, new = ([metric(trials[n, roots, i, mode], op) for i in range(1, pairs + 1)] for mode in MODES)
                count = op in COUNTS or op in ("stale/reused", "stale/requests")
                unit = "bytes" if op == "bytes" else "count" if count else "ms"
                delta = round(100 * median(b / a - 1 for a, b in zip(old, new)), 2) if all(old) else "N/A"
                writer.writerow([n, roots, op, unit, pairs, *stats(old), *stats(new), delta,
                                 sum(b < a for a, b in zip(old, new))])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("paths", nargs="*", type=Path, help="scratch, driver.test, baseline/bin, candidate/bin")
    parser.add_argument("--pairs", type=int, help="pairs to run (default 12) or require in the report")
    parser.add_argument("--nodes", nargs="+", type=int, choices=NODES,
                        help="node counts to run (default all) or require in the report")
    parser.add_argument("--report", type=Path)
    parser.add_argument("--overlap", action="store_true", help="check changing files without timing")
    args = parser.parse_args()
    if (args.pairs is not None and args.pairs <= 0) or (args.nodes and len(set(args.nodes)) != len(args.nodes)):
        parser.error("use positive pairs and distinct node counts")
    if args.report and not args.paths and not args.overlap:
        report(args.report, args.pairs, args.nodes)
    elif not args.report and len(args.paths) == 4:
        if args.overlap:
            overlap_trials(args.paths, args.pairs or 1, args.nodes or NODES)
        else:
            run(args.paths, args.pairs or 12, args.nodes or NODES)
    else:
        parser.error("use SCRATCH DRIVER BASE_BIN CANDIDATE_BIN [--pairs N] [--nodes N ...] or --report RAW.jsonl")
