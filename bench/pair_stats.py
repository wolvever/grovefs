"""Summarize paired Go and CLI trials as CSV, one machine and input at a time."""
import csv
import json
from math import ceil
from pathlib import Path
from statistics import median
import sys


def metrics(row):
    if "result" in row:
        if row["status"] or row["variant"] not in ("baseline", "candidate"):
            raise ValueError("failed or unknown Go trial")
        for op, values in row["result"].items():
            yield (op, "ns"), row["pair"], row["variant"] == "candidate", values["ns/op"]
    elif "recoverable" in row:
        enabled = row["recoverable"]
        if type(enabled) is not bool or not row["verified"] or row["uploadObjects"] != (4 if enabled else 1):
            raise ValueError("unverified replay mode or unexpected upload count")
        if row["compilers"] or "cold" not in row["ms"] or "warm" not in row["ms"]:
            raise ValueError("busy machine or incomplete replay timings")
        for op, value in row["ms"].items():
            yield (row["project"] + "/" + op, "ms"), row["pair"], enabled, value
        for op in ("bytes", "uploadBytes"):
            yield (row["project"] + "/" + op, "bytes"), row["pair"], enabled, row[op]
    elif "existing" in row:
        if not row["verified"] or row["existing"] not in (0, 100):
            raise ValueError("unverified or unknown root count")
        for op, value in row["ms"].items():
            yield (row["project"] + "/" + op, "ms"), row["pair"], row["existing"] == 100, value
    else:
        if not row["verified"] or row["tool"] not in ("old", "new"):
            raise ValueError("unverified or unknown CLI trial")
        for op, values in row["ms"].items():
            yield (row["project"] + "/" + op, "ms"), row["iteration"], row["tool"] == "new", median(values)


def stats(values):
    v = sorted(values)
    return v[0], round(median(v), 6), v[ceil(.95 * len(v)) - 1], v[-1]


def summarize(path):
    groups = {}
    inputs = {}
    builds = {}
    roots = replay = isolated = False
    with path.open(encoding="utf8") as src:
        for row in map(json.loads, src):
            if isolated:
                raise ValueError("rows after isolation check")
            if "isolated" in row:
                if not roots or not row["isolated"]:
                    raise ValueError("failed root isolation")
                isolated = True
                continue
            mode = "existing" in row, "recoverable" in row
            if all(mode) or groups and (roots, replay) != mode:
                raise ValueError("mixed trial types")
            roots, replay = mode
            if roots or replay:
                identity = row["tree"], row["sha256"]
                if replay:
                    identity += (row["sourceDigest"],)
                if not all(identity) or inputs.setdefault(row["project"], identity) != identity:
                    raise ValueError("missing or inconsistent tree or binaries")
            for key, index, candidate, value in metrics(row):
                if "result" in row:
                    # Pairwise inequality alone lets the two binaries swap
                    # labels between pairs. Pin each Go metric independently.
                    digest = row.get("sha256")
                    if not digest or builds.setdefault((key, candidate), digest) != digest:
                        raise ValueError(f"missing or changed Go binary for {key[0]}")
                    environment = row.get("gomaxprocs"), row.get("tree")
                    if inputs.setdefault(key, environment) != environment:
                        raise ValueError(f"changed GOMAXPROCS or input for {key[0]}")
                pair = groups.setdefault(key, {}).setdefault(index, {})
                if candidate in pair:
                    raise ValueError(f"duplicate trial {key} {index}")
                pair[candidate] = value, row["sha256"], row.get("tree"), row.get("position")
    if not groups:
        raise ValueError("no paired measurements")
    if roots and not isolated:
        raise ValueError("missing final root isolation check")
    for (op, unit), pairs in groups.items():
        if any(len(pair) != 2 for pair in pairs.values()):
            raise ValueError(f"unmatched trials for {op}")
        for pair in pairs.values():
            before, after = pair[False], pair[True]
            # Population and replay compare options in one build.
            if replay and {before[3], after[3]} != {0, 1}:
                raise ValueError("invalid replay order")
            if (before[1] == after[1]) != (roots or replay) or before[2] != after[2]:
                raise ValueError(f"wrong builds or different inputs for {op}")
        old, new = ([p[k][0] for p in pairs.values()] for k in (False, True))
        delta = median(b / a - 1 for a, b in zip(old, new))
        yield (path.stem, op, unit, len(old), *stats(old), *stats(new),
               round(100 * delta, 2), sum(b < a for a, b in zip(old, new)))


if __name__ == "__main__":
    out = csv.writer(sys.stdout, lineterminator="\n")
    out.writerow(["run", "operation", "unit", "pairs", "min", "median", "p95", "max",
                  "new_min", "new_median", "new_p95", "new_max", "paired_pct", "wins"])
    for file in sys.argv[1:]:
        out.writerows(summarize(Path(file)))
