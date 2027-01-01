"""Run matching TestReplayChainCost binaries or summarize one JSONL run."""
import argparse
import csv
from hashlib import sha256
import json
import os
from pathlib import Path
from statistics import median
import subprocess
import sys

from pair_stats import stats

MODES = ("baseline", "candidate")
INTERVALS = ((0, 100), (100, 500), (500, 1000))


def validate(rows, hashes):
    pairs, extra = divmod(len(rows), 2 * len(INTERVALS))
    if not pairs or extra or len(set(hashes.values())) != 2:
        raise ValueError("need complete pairs of distinct binaries")
    source = rows[0]["sourceSHA256"]
    first = rows[0]["variant"]
    order = MODES if first == "baseline" else MODES[::-1]
    trials = {}
    for pair in range(1, pairs + 1):
        for position, mode in enumerate(order):
            for start, end in INTERVALS:
                row = rows[len(trials)]
                if (row["pair"], row["position"], row["variant"], row["from"], row["edits"]) != (
                        pair, position, mode, start, end):
                    raise ValueError("wrong variant, order or checkpoint")
                if (not row["verified"] or row["sha256"] != hashes[mode]
                        or not source or row["sourceSHA256"] != source):
                    raise ValueError("unverified run, changed binary or different ZIP")
                packs = row["cold"]["packGets"]
                if not (0 < row["after"]["packGets"] < packs <= end) or (packs == end) != (mode == "baseline"):
                    raise ValueError("wrong packing mode or ineffective manual compaction")
                trials[pair, mode, end] = row
        order = order[::-1]
    return pairs, trials


def run(paths, pairs):
    binaries = dict(zip(MODES, paths))
    hashes = {k: sha256(path.read_bytes()).hexdigest() for k, path in binaries.items()}
    if len(set(hashes.values())) != 2:
        raise ValueError("identical binaries")
    rows = []
    for pair in range(1, pairs + 1):
        for position, mode in enumerate(MODES if pair % 2 else MODES[::-1]):
            env = dict(os.environ, PACKFS_CHAIN=mode, PACKFS_PAIR=str(pair), PACKFS_POSITION=str(position))
            result = subprocess.run([binaries[mode].resolve(), "-test.run=^TestReplayChainCost$", "-test.v"],
                                    env=env, text=True, stdout=subprocess.PIPE, timeout=600)
            trial = [json.loads(line) for line in result.stdout.splitlines() if line.startswith("{")]
            if result.returncode or len(trial) != len(INTERVALS):
                print(result.stdout, file=sys.stderr)
                raise ValueError(f"failed {mode} trial {pair}")
            for row in trial:
                print(json.dumps(row, separators=(",", ":")), flush=True)
            rows.extend(trial)
        validate(rows, hashes)


def report(path):
    with path.open(encoding="utf8") as src:
        rows = list(map(json.loads, src))
    pairs, trials = validate(rows, {r["variant"]: r["sha256"] for r in rows})
    writer = csv.writer(sys.stdout, lineterminator="\n")
    writer.writerow(["operation", "unit", "pairs", "min", "median", "p95", "max",
                     "new_min", "new_median", "new_p95", "new_max", "paired_pct", "wins"])

    def emit(name, unit, value):
        old, new = ([value(i, mode) for i in range(1, pairs + 1)] for mode in MODES)
        delta = median(b / a - 1 for a, b in zip(old, new))
        writer.writerow([name, unit, pairs, *stats(old), *stats(new),
                         round(delta * 100, 2), sum(b < a for a, b in zip(old, new))])

    for start, end in INTERVALS:
        for op in ("edit", "cold", "compact", "after"):
            span = f"{start + 1}-{end}" if op == "edit" else str(end)
            emit(f"{op}/{span}", "ms", lambda i, mode: trials[i, mode, end][op]["ns"] / 1e6)
        emit(f"storedBytes/{end}", "bytes", lambda i, mode: trials[i, mode, end]["storedBytes"])
        emit(f"coldPacks/{end}", "GET", lambda i, mode: trials[i, mode, end]["cold"]["packGets"])
    emit("edit/total", "ms", lambda i, mode: sum(trials[i, mode, k]["edit"]["ns"] for _, k in INTERVALS) / 1e6)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("binaries", metavar="BINARY", type=Path, nargs="*", help="baseline then candidate")
    parser.add_argument("--pairs", type=int, default=12)
    parser.add_argument("--report", type=Path)
    args = parser.parse_args()
    if args.report and not args.binaries:
        report(args.report)
    elif not args.report and len(args.binaries) == 2 and args.pairs > 0:
        run(args.binaries, args.pairs)
    else:
        parser.error("use BASELINE CANDIDATE [--pairs N] or --report RAW.jsonl")
