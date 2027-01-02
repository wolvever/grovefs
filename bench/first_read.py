"""Trace eight simultaneous pinned SDK GETs with new and reused loopback TCP connections."""
import argparse
import json
import os
from pathlib import Path
import shutil

from parallel import MODES, REVISIONS, check, prepare, trial


def run(paths, pairs, roots):
    scratch, driver, bins, builds = prepare(paths)
    check(shutil.disk_usage(scratch).free >= 1 << 30, "need 1 GiB free")
    for count in roots:
        for pair in range(1, pairs + 1):
            # Balance which connection mode and which build runs first independently.
            modes = ("fresh", "reused") if (pair - 1) % 4 < 2 else ("reused", "fresh")
            for connection in modes:
                os.environ["PACKFS_FIRST_READ"] = connection
                for pos, variant in enumerate(MODES if pair % 2 else MODES[::-1]):
                    row, resources = trial(scratch, driver, bins[variant], 8, count)
                    check(row.get("connection") == connection and row["verified"] is True
                          and len(row["reads"]) == 8, "rebuild the first-read driver")
                    warm = connection == "reused"
                    check(("prime" in row["phases"]) == warm, "wrong connection setup")
                    for r in row["reads"]:
                        check(r["reused"] is warm and (r["tcpNS"] == 0 if warm else r["tcpNS"] > 0)
                              and 0 < r["gotConnNS"] <= r["firstByteNS"] <= r["doneNS"], "wrong GET trace")
                    row.update(**builds[variant], variant=variant, pair=pair, position=pos, servers=resources)
                    print(json.dumps(row, separators=(",", ":")), flush=True)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("paths", nargs=4, type=Path, help="scratch, driver.test, baseline/bin, candidate/bin")
    parser.add_argument("--pairs", type=int, default=24)
    parser.add_argument("--roots", nargs="+", type=int, choices=list(REVISIONS), default=list(REVISIONS))
    args = parser.parse_args()
    if args.pairs <= 0 or len(set(args.roots)) != len(args.roots):
        parser.error("use positive pairs and distinct root counts")
    run(args.paths, args.pairs, args.roots)
