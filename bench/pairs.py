"""Alternate two separately built Go test binaries. Store one JSON object per process."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import subprocess
import time


def run(a):
    builds = [a.baseline.resolve(), a.candidate.resolve()]
    hashes = [hashlib.sha256(p.read_bytes()).hexdigest() for p in builds]
    if hashes[0] == hashes[1]:
        raise ValueError("baseline and candidate are identical")
    expected = set(a.bench)
    pattern = "|".join("/".join("^" + part + "$" for part in name.split("/")) for name in a.bench)
    for pair in range(a.pairs):
        for order, variant in enumerate((pair % 2, 1 - pair % 2)):
            start = time.perf_counter()
            with subprocess.Popen([builds[variant], "-test.run=^$", "-test.bench=" + pattern,
                                   "-test.benchtime=" + a.time, "-test.benchmem"],
                                  stdout=subprocess.PIPE, text=True) as p:
                output = p.stdout.read()
                _, status, usage = os.wait4(p.pid, 0)
                p.returncode = os.waitstatus_to_exitcode(status)
            result = {}
            for line in output.splitlines():
                if line.startswith("Benchmark") and "ns/op" in line:
                    name, count, *fields = line.split()
                    result[name.rsplit("-", 1)[0]] = {"iterations": int(count), **{
                        unit: float(value) for value, unit in zip(fields[::2], fields[1::2], strict=True)}}
            row = dict(pair=pair + 1, order=order + 1, variant=["baseline", "candidate"][variant],
                       sha256=hashes[variant], gomaxprocs=os.getenv("GOMAXPROCS"),
                       user_s=usage.ru_utime, sys_s=usage.ru_stime, peak_rss=usage.ru_maxrss,
                       wall_s=time.perf_counter() - start, result=result, status=p.returncode)
            print(json.dumps(row, separators=(",", ":")), flush=True)
            if p.returncode or set(result) != expected:
                raise RuntimeError(output)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("baseline", type=Path)
    parser.add_argument("candidate", type=Path)
    parser.add_argument("bench", nargs="+", help="exact Go benchmark names")
    parser.add_argument("--pairs", type=int, default=12)
    parser.add_argument("--time", default="200ms")
    run(parser.parse_args())
