"""Compare eight writers on one checked parent. Set PACKFS_TEST_MINIO to a local executable."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess


def run(builds):
    hashes = [hashlib.sha256(p.read_bytes()).hexdigest() for p in builds]
    if hashes[0] == hashes[1]:
        raise ValueError("baseline and candidate are identical")
    joined = False
    for pair in range(12):
        for position in range(2):
            v = (pair + position) % 2
            with subprocess.Popen([builds[v], "-test.run=^TestMinIOContest$", "-test.v", "-test.timeout=3m"],
                                  stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True) as p:
                output = p.stdout.read()
                _, status, usage = os.wait4(p.pid, 0)
                p.returncode = os.waitstatus_to_exitcode(status)
            waves = [list(map(int, row)) for row in re.findall(
                r"wave=(\d+) ns=(\d+) get=(\d+) put=(\d+) head=(\d+)", output)]
            row = dict(variant=["baseline", "candidate"][v], pair=pair + 1, position=position, sha256=hashes[v],
                       user=usage.ru_utime, sys=usage.ru_stime, peak_rss=usage.ru_maxrss, waves=waves, status=p.returncode)
            print(json.dumps(row, separators=(",", ":")), flush=True)
            if p.returncode or [w[0] for w in waves] != list(range(4)):
                raise RuntimeError("TestMinIOContest failed or skipped")
            if any(heads < 8 for *_, heads in waves):
                if not v:
                    raise RuntimeError("expected eight baseline head attempts per wave")
                joined = True
    # A late contender can miss the winner. Require observed overlap across all pairs.
    if not joined:
        raise RuntimeError("no candidate wave reduced the number of head attempts")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    args = parser.parse_args()
    run([args.baseline.resolve(), args.candidate.resolve()])
