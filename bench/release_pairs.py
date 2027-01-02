"""Compare two tree test binaries on isolated MinIO releases. Omit --history for synthetic ZIPs."""
import argparse
import hashlib
import json
import math
import os
from pathlib import Path
import re
import subprocess


COUNTS = {"index", "files", "get", "sourceGet", "ranges", "readBytes", "put", "sourcePut", "storedBytes", "list"}


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def check(valid, message):
    if not valid:
        raise SystemExit(message)


def measure(binary, env, inputs, retry_put, backup):
    test = "TestMinIOReleaseBackupCost" if backup else "TestMinIOReleaseCost"
    result = subprocess.run(
        [binary, f"-test.run=^{test}$", "-test.v", "-test.count=1", "-test.timeout=5m"],
        env=env, capture_output=True, text=True, errors="replace",
    )
    check(result.returncode == 0 and f"--- PASS: {test} " in result.stdout,
          f"{test} failed or skipped")
    # Never copy provider diagnostics, arbitrary fields or paths to the log.
    try:
        rows = [json.loads(line.split("RELEASE ", 1)[1]) for line in result.stdout.splitlines() if "RELEASE " in line]
    except ValueError:
        raise SystemExit("invalid release JSON") from None
    tip = len(inputs) - 1
    phases = [("link", 0)] + [("edit", i) for i in range(1, tip + 1)]
    phases += [("export", tip), ("retry", tip), ("history", tip), ("historical", 0)]
    if backup:
        phases = [("release-backup", 0)]
    check(len(rows) == len(phases), "incomplete release measurements")
    for row, (phase, index) in zip(rows, phases):
        check(isinstance(row, dict) and row.keys() == COUNTS | {"phase", "inputSHA256", "ms"} and
              all(type(row[k]) is int and row[k] >= 0 for k in COUNTS) and
              type(row["ms"]) in (int, float) and math.isfinite(row["ms"]) and row["ms"] > 0 and
              row["phase"] == phase and row["index"] == index and
              isinstance(row["inputSHA256"], str) and re.fullmatch("[0-9a-f]{64}", row["inputSHA256"]),
              "invalid release row")
        if inputs[index] is None:  # Pin synthetic hashes from the first run.
            inputs[index] = row["inputSHA256"]
        check(row["inputSHA256"] == inputs[index], "different input ZIP")
        expected = retry_put if phase == "retry" else int(phase == "export")
        check(row["sourcePut"] == expected, "unexpected public PUT count")
    if backup:
        peaks = re.findall(r" PEAK ([0-9]+)$", result.stdout, re.M)
        check(len(peaks) == 1 and row["files"] == row["get"] == 120 and row["list"] == 1 and row["put"] == 0,
              "unexpected claim inventory")
        row["peak"] = int(peaks[0])
    return rows


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    parser.add_argument("--minio", type=Path, required=True)
    source = parser.add_mutually_exclusive_group()
    source.add_argument("--history", type=Path)
    source.add_argument("--backup", action="store_true", help="Compare serial and parallel claim backups")
    parser.add_argument("--baseline-retry-put", type=int, choices=[0, 1], default=1)
    parser.add_argument("--pairs", type=int, default=12)
    args = parser.parse_args()
    check(args.pairs > 0, "need positive pairs")
    env = dict(os.environ, PACKFS_TEST_MINIO=str(args.minio.resolve()))
    env.pop("PACKFS_TEST_PUBLIC_SOURCE", None)
    inputs = [None] * (1 if args.backup else 3)
    if args.history:
        paths = sorted(args.history.glob("*.zip"))
        check(2 <= len(paths) <= 201 and all(p.name == f"{i:03d}.zip" for i, p in enumerate(paths)),
              "expected numbered public ZIPs starting at 000.zip")
        env["PACKFS_TEST_PUBLIC_SOURCE"] = str(args.history.resolve())
        inputs = [digest(p) for p in paths]
    binaries = dict(baseline=args.baseline.resolve(), candidate=args.candidate.resolve())
    hashes = {name: digest(path) for name, path in binaries.items()}
    check(hashes["baseline"] != hashes["candidate"], "identical test binaries")
    for pair in range(1, args.pairs + 1):
        runs = {}
        for name in (binaries if pair % 2 else reversed(binaries)):
            check(digest(binaries[name]) == hashes[name], "test binary changed")
            runs[name] = measure(binaries[name], env, inputs, args.baseline_retry_put if name == "baseline" else 0,
                                 args.backup)
        for old, new in zip(runs["baseline"], runs["candidate"]):
            check(old["files"] == new["files"], "different file counts")
            if args.backup:
                check(old["peak"] == 1 and 2 <= new["peak"] <= 6, "wrong backup variant")
                check(old["readBytes"] == new["readBytes"] > 0, "claim read bytes changed")
            elif old["phase"] in ("export", "retry"):
                puts = (2, 2) if old["phase"] == "export" else (args.baseline_retry_put, 0)
                check((old["put"], new["put"]) == puts, "wrong reservation or retry variant")
                check(old["sourceGet"] == new["sourceGet"], "extra source GET")
            else:
                check(old["put"] == new["put"], "unexpected extra PUT outside export")
        for order, (name, rows) in enumerate(runs.items()):
            for row in rows:
                print(json.dumps(dict(row, pair=pair, order=order, variant=name, sha256=hashes[name],
                                      fixture="public" if args.history else "synthetic"), separators=(",", ":")),
                      flush=True)


if __name__ == "__main__":
    main()
