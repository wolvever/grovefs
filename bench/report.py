"""Check a replay CSV against its trace and print publication or sync times."""
import argparse
import csv
import gzip
import json
import math
from pathlib import Path
import statistics
import sys


def summarize(source, window=20000):
    with_info = source.parent / "info.json"
    if with_info.exists():
        info = json.loads(with_info.read_text(encoding="utf8"))
    else:
        manifest = source.parent / "manifest.json"
        name = source.name.removesuffix(".gz").removesuffix(".csv")
        info = json.loads(manifest.read_text(encoding="utf8"))[name]
    opener = gzip.open if source.suffix == ".gz" else open
    with opener(source, "rt", encoding="utf8", newline="") as f:
        reader = csv.DictReader(f)
        columns = [k for k in reader.fieldnames or [] if k in ("sync_us", "publish_us") or k.endswith("_publish_us")]
        if not columns:
            raise ValueError("expected a replay or sync CSV")
        values = {k: [] for k in columns}
        seen = set()
        for i, row in enumerate(reader):
            sha = row["commit"]
            if int(row["index"]) != i or sha in seen or i == 0 and sha != info["base"]:
                raise ValueError(f"invalid sequence at row {i}")
            seen.add(sha)
            for key in columns:
                value = int(row[key])
                if value < 0:
                    raise ValueError(f"negative duration at row {i}")
                values[key].append(value)
    if len(seen) != info["count"] + 1 or sha != info["tip"]:
        raise ValueError("incomplete replay or incorrect tip")
    for key, times in values.items():
        yield stats(source, key, "initial", 0, times[:1])
        times = times[1:]
        if times:
            yield stats(source, key, "all", 1, times)
        if len(times) > window:
            for start in range(0, len(times), window):
                yield stats(source, key, "window", start + 1, times[start:start + window])


def stats(source, key, group, first, times):
    data = sorted(times)
    n = len(data)
    rank = lambda p: data[math.ceil(n * p / 100) - 1]
    timings = [data[0], statistics.median(data), rank(95), rank(99), data[-1], statistics.mean(data)]
    return [source.name, key, group, first, first + n - 1, n,
            *(round(x / 1000, 3) for x in timings), round(sum(data) / 1e6, 3)]


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("csv", type=Path, nargs="+", help="metrics.csv, sync.csv or saved .csv.gz")
    p.add_argument("--window", type=int, default=20000, help="changes per time window")
    args = p.parse_args()
    if args.window < 1:
        p.error("--window must be positive")
    writer = csv.writer(sys.stdout, lineterminator="\n")
    writer.writerow("source,metric,group,first,last,samples,min_ms,median_ms,p95_ms,p99_ms,max_ms,mean_ms,total_s".split(","))
    for path in args.csv:
        writer.writerows(summarize(path, args.window))


if __name__ == "__main__":
    main()
