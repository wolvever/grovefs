# PackFS performance

## First uploads, release backup and six local tools

**2027-01-03.** Compare the merged [PR 48 baseline](https://github.com/wolvever/packfs/commit/6df97d466a0b273014849a26ad41013854132de4)
and [615093f](https://github.com/wolvever/packfs/commit/615093f6010b7ef1e08635f47cf501f37d75684a).
[Raw trials](../bench/results/peers49/) include executable hashes and
[the exact peer commits](../bench/results/peers49/versions.json).
The Mac has an Apple M1, 8 cores, 16 GiB, macOS 26.5.1, external USB
SSD with APFS, Go 1.27.0 arm64 and GOMAXPROCS 8. Run one workload at
a time. Keep each store, client cache and checkout private. The host
page cache stays warm. There is no OS cache flush.

The main measured gain is in the optional backup of hybrid release
names. Six parallel GETs cut the paired time by 45.64% on BOS and
52.83% on loopback MinIO. A separate first-upload fix prevents mixing
different source files during a deferred read. It adds two local file
status checks, with no extra upload or server traffic.

### Comparison method

Use the latest stable GitHub releases at collection time. Verify the
archive digests against the release assets, then verify each program's
version. Compare LayerFS 2.0.2, JuiceFS 1.4.2, Rclone 1.76.1, restic
0.20.0 and Kopia 0.23.1. The manifest records default-branch tips
separately. Example differences since the tags include changes to
LayerFS SQLite cleanup and Rclone backend caching.

Use the [pinned Git trees](../bench/compare_projects.py) as data.
Only regular files enter the comparison. Never execute a project.
Run the original [operations](../bench/results/peers49/operations.jsonl)
first with the baseline and all five peers. This includes one synthetic
Markdown edit per tree, a fresh checkout, and history where available.
For example, Kopia took 201.66 s and 4.05 s to restore the initial and
edited Codex snapshots. Keep both observations. The trees and cache
state differ. Do not assign that gap to a specific cause.

Then run the [Git replay](../bench/results/peers49/replay.jsonl)
with both PackFS builds and the five peers. Use 8 Rclone transfers, 8
JuiceFS threads, 8 restic readers and 8 Kopia upload workers. Keep the
LayerFS local store and PackFS defaults. The first pass used 4 transfers
or threads and default backup workers. These passes also differ in
order and workload. They cannot isolate a worker-count effect.

One timed CLI call per first-parent change, including removals.
Check each source tree and the initial and final checkouts by path and
SHA-256 outside the timers. PackFS also checks the incremental pull.
Do not infer that every intermediate checkout was tested. Record the
initial storage after three unchanged calls where supported. PackFS
uses its ordinary cache for these and `sync --verify --delete --base`
for Git changes. LayerFS takes a prepared list of UTF-8 writes and
removals in one `file apply` after a separate fork. Its timing excludes
change discovery and JSON preparation. Rclone uses `--checksum`.
JuiceFS uses `--check-all --delete-dst --dirs`. The backup tools use
their own snapshot rules. LayerFS has no equivalent unchanged scan in
this workflow. An unchanged backup can still add snapshot records.

Each row uses one fresh store per tool. Unchanged is the median of
three calls. Git change is the median of 2, 0, 3, 3 and 3 actual
changes respectively. The input sizes are 100, 421, 452, 1,061 and
10,693 files. Each record includes file-size distribution, bytes,
directory counts, commit and tree digest. Treat these observations as
a baseline for future comparisons. Use the paired trials below to
estimate the effect of the code changes.

### A. CLI operations in milliseconds

| Tree and operation | PackFS | LayerFS | Kopia | restic | Rclone | JuiceFS |
| --- | --- | --- | --- | --- | --- | --- |
| base-go first upload | 230.59 | 145.48 | 666.91 | 985.19 | 78.46 | 301.98 |
| base-go unchanged | 8.21 | N/A | 363.99 | 963.35 | 41.70 | 57.91 |
| base-go first checkout | 16.69 | 32.79 | 2,045.68 | 856.52 | 48.65 | 78.20 |
| base-go Git change | 198.96 | 215.13 | 393.67 | 1,056.95 | 47.10 | 162.85 |
| base-go tip checkout | 16.09 | 36.02 | 831.36 | 828.21 | 45.82 | 49.23 |
| durabletask-python first upload | 180.00 | 177.58 | 1,410.90 | 981.58 | 132.74 | 856.33 |
| durabletask-python unchanged | 9.88 | N/A | 398.11 | 854.20 | 59.53 | 75.85 |
| durabletask-python first checkout | 88.54 | 128.29 | 5,164.38 | 831.45 | 136.48 | 139.47 |
| skill-cli first upload | 398.40 | 335.30 | 651.59 | 993.05 | 163.15 | 1,166.32 |
| skill-cli unchanged | 15.26 | N/A | 308.17 | 867.32 | 63.44 | 77.86 |
| skill-cli first checkout | 56.01 | 173.43 | 5,409.93 | 880.23 | 110.31 | 124.86 |
| skill-cli Git change | 114.70 | 183.54 | 371.62 | 927.82 | 61.96 | 111.58 |
| skill-cli tip checkout | 44.33 | 186.24 | 1,137.38 | 903.97 | 169.63 | 179.46 |
| toolworker first upload | 520.88 | 659.56 | 1,320.23 | 1,411.71 | 276.74 | 2,930.53 |
| toolworker unchanged | 12.16 | N/A | 364.96 | 967.89 | 103.13 | 129.31 |
| toolworker first checkout | 407.40 | 725.87 | 21,275.51 | 1,402.35 | 444.39 | 512.87 |
| toolworker Git change | 135.23 | 161.90 | 464.76 | 976.53 | 116.89 | 112.07 |
| toolworker tip checkout | 264.91 | 693.71 | 1,958.35 | 1,421.62 | 258.60 | 560.98 |
| codex first upload | 1,755.45 | 4,700.48 | 5,077.69 | 13,115.60 | 2,797.45 | 30,255.17 |
| codex unchanged | 41.80 | N/A | 456.84 | 2,249.52 | 1,710.35 | 1,952.20 |
| codex first checkout | 4,212.15 | 5,217.43 | 229,905.46 | 5,594.71 | 3,074.70 | 4,281.81 |
| codex Git change | 396.90 | 374.51 | 1,092.62 | 1,799.75 | 1,295.32 | 2,579.74 |
| codex tip checkout | 4,525.51 | 3,916.73 | 6,696.25 | 5,742.63 | 2,957.97 | 3,419.34 |

### B. Store bytes before and after Git changes

| Tree | Logical bytes | PackFS | LayerFS | Kopia | restic | Rclone | JuiceFS |
| --- | --- | --- | --- | --- | --- | --- | --- |
| base-go initial | 280,353 | 135,505 | 485,896 | 340,045 | 156,996 | 280,353 | 4,584,765 |
| base-go tip | 144,240 | 221,029 | 486,861 | 470,725 | 220,775 | 144,240 | 4,473,300 |
| durabletask-python initial | 4,729,032 | 1,839,033 | 2,124,648 | 4,849,107 | 1,765,302 | 4,729,032 | 9,156,420 |
| skill-cli initial | 4,778,939 | 1,468,344 | 1,698,315 | 4,868,383 | 1,421,953 | 4,778,939 | 9,206,327 |
| skill-cli tip | 4,875,730 | 1,719,810 | 1,715,927 | 5,292,340 | 1,624,759 | 4,875,730 | 9,336,030 |
| toolworker initial | 21,385,712 | 5,992,207 | 6,356,171 | 21,638,898 | 6,000,469 | 21,385,712 | 25,968,796 |
| toolworker tip | 21,479,499 | 6,377,202 | 6,361,495 | 22,508,035 | 6,288,019 | 21,479,499 | 26,070,775 |
| codex initial | 110,627,645 | 28,279,377 | 29,446,290 | 112,716,327 | 29,217,448 | 110,627,645 | 117,750,297 |
| codex tip | 110,654,456 | 29,036,498 | 29,447,525 | 114,496,492 | 29,760,869 | 110,654,456 | 117,781,204 |

Byte counts sum store files including JuiceFS SQLite metadata. They
exclude client caches, directory blocks and the source. The initial
tree and tip differ. Rclone and JuiceFS with trash disabled retain no
equivalent snapshot history here. Retained history can increase storage
even as the current tree shrinks.

### Repeated uploads and Git changes

Use 12 fresh stores per tool and tree. Reverse the order on alternate
rounds. Each cell is minimum / median / P95 / maximum in milliseconds.
For Git edits first take the median across the changes within each
round. The `known` run supplies the same changed paths to both tools.
Use `sync --change` on PackFS. Measure only additions and edits in
this mode. Keep the delete-heavy base-go history on full sync.

| Input, 12 rounds | Tool | First upload, ms | Median edit per round, ms | First checkout, ms |
| --- | --- | --- | --- | --- |
| base-go | Baseline | 100.97 / 131.91 / 252.74 / 252.74 | 112.27 / 134.18 / 184.10 / 184.10 | 16.72 / 18.88 / 25.29 / 25.29 |
| base-go | Candidate | 109.30 / 127.37 / 225.79 / 225.79 | 112.21 / 132.17 / 172.74 / 172.74 | 16.14 / 17.92 / 35.48 / 35.48 |
| base-go | LayerFS | 88.93 / 100.18 / 166.60 / 166.60 | 134.27 / 148.69 / 191.98 / 191.98 | 27.22 / 29.64 / 55.01 / 55.01 |
| base-go | Rclone | 52.91 / 58.31 / 80.62 / 80.62 | 46.74 / 51.99 / 90.09 / 90.09 | 48.94 / 56.89 / 95.26 / 95.26 |
| toolworker | Baseline | 373.63 / 540.73 / 789.63 / 789.63 | 109.18 / 142.32 / 211.76 / 211.76 | 89.32 / 145.04 / 595.93 / 595.93 |
| toolworker | Candidate | 405.60 / 549.20 / 687.55 / 687.55 | 100.77 / 145.76 / 182.88 / 182.88 | 92.63 / 134.25 / 602.92 / 602.92 |
| toolworker | LayerFS | 535.88 / 653.83 / 1,205.97 / 1,205.97 | 169.39 / 209.71 / 249.49 / 249.49 | 608.20 / 751.08 / 826.99 / 826.99 |
| toolworker | Rclone | 239.18 / 277.64 / 364.19 / 364.19 | 97.11 / 132.34 / 166.02 / 166.02 | 218.75 / 247.65 / 298.20 / 298.20 |
| toolworker known | Candidate | 360.97 / 497.24 / 646.56 / 646.56 | 78.08 / 118.33 / 166.25 / 166.25 | 94.95 / 103.63 / 244.81 / 244.81 |
| toolworker known | LayerFS | 382.34 / 531.58 / 611.96 / 611.96 | 143.33 / 187.31 / 221.85 / 221.85 | 478.08 / 694.12 / 774.76 / 774.76 |

On toolworker, the known-path edit was 40.03% faster than LayerFS
in paired time (11/12 wins). With full verification it was 33.54%
faster in the first run. Rclone won all 12 first uploads on each of
these two inputs. Candidate first uploads cost 124.32% more time on
base-go and 94.15% more on toolworker. Rclone does not publish a
history entry. Small first uploads remain a priority.

### Investigating regressions

The first toolworker comparisons showed +6.00% unchanged, +6.91%
per Git change, +10.11% first checkout and +14.28% incremental pull.
Repeat with only the two PackFS builds, starting in reverse order.
These are the combined 24 pairs. `updated` is a fresh checkout at
the tip. `incremental` updates the original checkout.

| toolworker, ms | Baseline | Candidate | Paired change | Wins |
| --- | --- | --- | --- | --- |
| first | 373.63 / 528.85 / 697.82 / 789.63 | 382.88 / 537.63 / 687.55 / 774.04 | +3.01% | 9/24 |
| unchanged | 11.57 / 13.58 / 20.52 / 20.83 | 12.47 / 14.46 / 23.34 / 33.94 | +10.47% | 7/24 |
| batch | 108.76 / 145.86 / 171.54 / 211.76 | 100.77 / 141.86 / 182.88 / 199.31 | +6.91% | 11/24 |
| checkout | 89.32 / 438.00 / 544.84 / 595.93 | 92.63 / 149.38 / 602.92 / 644.66 | +3.67% | 11/24 |
| updated | 95.32 / 107.63 / 545.50 / 577.19 | 91.00 / 120.79 / 582.97 / 614.42 | +0.64% | 10/24 |
| incremental | 20.80 / 22.63 / 569.23 / 578.84 | 21.11 / 26.85 / 570.34 / 584.32 | +8.61% | 10/24 |

The matched CPU changes for unchanged, Git change and pull were
+0.59%, +2.71% and +1.06% respectively. Both builds sent 215,781,
22,148 and 15,499 bytes for the three edits. The new deferred check
runs on initial uploads and the existing named path. The full verified
edits start with a populated Root. They do not take that path.
Keep the higher wall times visible. The comparison did not isolate a
cause. Paired percentages can differ in sign from ratios of medians.

A [separate warm trial](../bench/results/peers49/warm.jsonl) used
12 pairs and six calls per operation. The median cached sync took
12.39 / 13.19 ms (+5.22% paired). Verified sync took 28.34 / 27.87 ms
(−5.40%). The warm HTTP list changed by +1.39%. This does not explain
the CLI variation. Profile the client index and scan separately before
changing the cache rules.

The first Codex comparison showed +7.12% for the median of three
different Git edits. Run [verified_replay.py](../bench/verified_replay.py)
twice in 12 alternating pairs. Prepare a separate fixed directory per
commit and reuse those inputs. Start another server after all uploads.
Export **every** revision in ZIP format and check its regular files by
name and SHA-256. This measures a different cache state from the first
comparison. The first set included a 10.7 s candidate upload. Keep
it and the later slow edits in the sample. The table combines both
sets. Total covers the three verified edits only.

| Codex, ms | Baseline | Candidate | Paired change | Wins |
| --- | --- | --- | --- | --- |
| first | 1,674.45 / 2,099.39 / 3,291.06 / 3,572.56 | 1,754.24 / 2,162.70 / 4,485.66 / 10,697.32 | +1.91% | 8/24 |
| edit1 | 827.00 / 1,186.20 / 4,191.07 / 6,996.16 | 995.31 / 1,227.20 / 1,691.76 / 2,070.52 | +4.73% | 9/24 |
| edit2 | 400.74 / 1,198.35 / 1,843.69 / 4,388.34 | 397.21 / 1,212.59 / 1,517.10 / 1,624.63 | -2.05% | 13/24 |
| edit3 | 328.91 / 1,204.11 / 1,453.12 / 1,474.15 | 335.40 / 1,105.87 / 1,516.10 / 1,517.09 | -4.89% | 15/24 |
| total | 1,777.37 / 3,580.40 / 6,904.21 / 10,196.05 | 1,886.93 / 3,626.23 / 4,722.60 / 5,028.23 | -1.74% | 13/24 |

The first set gave +5.07% for total edits. The repeat gave −8.20%.
In the combined result the candidate won 13/24 pairs, with a −1.74%
paired change. There is no clear direction. All 192 historical ZIP
checks succeeded. Both builds sent 38,500, 215,174 and 116,771 bytes
in the respective edits. When given the exact paths, PackFS took 145 ms
for the median Codex edit in one separate pass. It sent the same bytes.

### C. Paired changes

Times are minimum / median / nearest-rank P95 / maximum in milliseconds.
Each row uses 12 pairs in alternating order. For P95 at this sample size
use the maximum. Change is the median of individual percentage changes.
Count a win only when the candidate is faster.

| Operation, ms | Baseline | Candidate | Paired change | Wins |
| --- | --- | --- | --- | --- |
| MinIO, 120 claims | 48.60 / 56.74 / 94.55 / 94.55 | 23.66 / 27.44 / 31.45 / 31.45 | -52.83% | 12/12 |
| BOS, 6 claims | 380.00 / 398.50 / 764.00 / 764.00 | 209.00 / 216.50 / 227.00 / 227.00 | -45.64% | 12/12 |
| Local full, 1,000 claims | 7.09 / 7.59 / 10.51 / 10.51 | 7.14 / 7.40 / 9.73 / 9.73 | +1.16% | 5/12 |
| Local delta, 1,000 claims | 6.97 / 7.20 / 9.26 / 9.26 | 7.25 / 7.46 / 9.28 / 9.28 | +4.75% | 3/12 |
| First scan and pack, 513 files | 5.55 / 5.97 / 6.72 / 6.72 | 6.00 / 6.20 / 7.22 / 7.22 | +3.59% | 3/12 |

* Remote reservations used to wait for each GET before starting the
  next one. Batch at most 24 keys, read at most six in parallel, stop
  on any read or close error and apply verified records in order.
  The [MinIO measurements](../bench/results/peers49/backups.jsonl)
  assert serial and concurrent peak reads. The observed peaks were 1
  and 6. Each backup used one Walk, 120 GETs, 37,680 bytes and no PUT.
  This costs more simultaneous connections. A full backup still needs
  a stable inventory and reads claims of other Roots in the namespace.
* The [serial store control](../bench/results/peers49/baklocal.jsonl)
  uses SimStore. Both paths read all 1,000 claims. Both builds wrote
  the same 94,539-byte full and 475-byte one-change archive. The delta
  saves output bytes, not inventory work.
* [Deferred hashing](../sdk/scan.go) now checks the open file before
  and after the read. The first version used two File.Stat calls.
  In 12 pairs it added 1,026 allocations per 513 files and cost 6.24%
  paired. On Linux and Darwin use a stack stat buffer. Compared with
  File.Stat, the first 12 pairs showed +11.41% time. In 24 longer
  repeats this fell to +1.25%, with 15.98% fewer allocated bytes and
  10.95% fewer allocations. Compared with the original code, the
  [24-pair trial](../bench/results/peers49/sdktimes2.jsonl) was
  −0.20% and the [final run](../bench/results/peers49/first-pack.jsonl)
  was +3.59%. Keep the identity checks for correctness. Other platforms
  retain File.Stat.

### D. Real cloud checks

Use the Beijing BOS test bucket with versioning confirmed disabled.
Run TestCloud against a new empty prefix for each side of each pair.
Link the same 16,430-byte public `is` ZIP, add 211 bytes, export one
hybrid ZIP and publish five more names for that same revision. Time
backup separately. Validate by restoring against all six existing
claims. Include production checks. Exclude setup and cleanup from
phase timers. The measurements are Go storage operations. They exclude
a public CDN and the PackFS HTTP frontend.

| Operation, ms | S3 before | S3 after | BOS before | BOS after | BOS paired | BOS wins |
| --- | --- | --- | --- | --- | --- | --- |
| Read-only fresh prefix LIST | — | 654.00 / 672.50 / 873.00 / 873.00 | — | 166 (1 probe) | — | — |
| link | Read only | Read only | 397.00 / 478.00 / 556.00 / 556.00 | 432.00 / 503.50 / 543.00 / 543.00 | +2.45% | 4/12 |
| edit | Read only | Read only | 289.00 / 327.50 / 613.00 / 613.00 | 302.00 / 327.00 / 357.00 / 357.00 | +1.06% | 5/12 |
| release | Read only | Read only | 457.00 / 489.50 / 584.00 / 584.00 | 455.00 / 503.00 / 604.00 / 604.00 | -0.33% | 6/12 |
| backup | Read only | Read only | 380.00 / 398.50 / 764.00 / 764.00 | 209.00 / 216.50 / 227.00 / 227.00 | -45.64% | 12/12 |
| validate | Read only | Read only | 143.00 / 156.50 / 290.00 / 290.00 | 51.00 / 55.50 / 66.00 / 66.00 | -64.59% | 12/12 |

Each BOS archive read six records in one Walk and consumed 1,884 bytes.
The validate phase performed six GETs and no PUT. It ran immediately
after backup on the same client. Connection reuse may explain its time
change. Restore code did not change. The edit used three GETs and four
PUTs in both builds. Counts refer to calls at the store boundary.
Body bytes exclude headers and LIST responses. Wire bytes and retries
were not measured.

The [BOS sample](../bench/results/peers49/bos.jsonl) has 24 separate
prefixes, 456 objects removed and 24 successful empty-prefix checks.
No multipart uploads. [S3 us-west-2](../bench/results/peers49/ro.jsonl)
was read-only. The test could list an unused prefix but could not
confirm disabled versioning. The LIST measurement includes connection
setup. No access to production source buckets or private applications.

### E. Revision depth and idle Roots

The Git inputs cover 16 trees, including 11 first-parent edits.
There was no long-history timing on this Mac in this pass. Existing
Linux drills exercise 1,000 and 10,000 revisions. See earlier scaling
tables for metadata growth. Do not use these short comparisons to
predict long-history recovery cost.

Use [mapped_idle.py](../bench/mapped_idle.py) with three public files
from `sindresorhus/is`. Compare a new app in an empty store and in
one with 100 other apps. Combine 12 initial and 24 repeat pairs with the candidate.
A second node checks the old revision and pulls an edit that preserves
size and mtime. Recheck all unrelated roots, claims and ZIPs.

| Operation, ms | 0 other apps | 100 other apps | Paired change | 100 faster |
| --- | --- | --- | --- | --- |
| upload | 89.04 / 141.86 / 202.99 / 212.24 | 77.41 / 142.41 / 217.50 / 239.13 | +2.62% | 13/36 |
| idle | 8.17 / 9.39 / 15.63 / 17.86 | 8.11 / 9.13 / 15.37 / 19.52 | -2.49% | 19/36 |
| edit | 40.28 / 82.95 / 118.00 / 125.39 | 39.07 / 76.55 / 122.76 / 123.12 | +2.04% | 16/36 |
| checkout | 9.59 / 11.36 / 22.25 / 24.32 | 9.67 / 12.65 / 18.43 / 20.57 | +2.17% | 18/36 |
| pull | 8.93 / 10.00 / 17.79 / 22.64 | 8.99 / 9.97 / 17.10 / 21.46 | +0.55% | 18/36 |
| export | 36.09 / 56.71 / 85.77 / 122.69 | 36.46 / 52.72 / 78.21 / 81.42 | +0.67% | 17/36 |
| check | 8.61 / 9.46 / 15.92 / 17.95 | 8.74 / 9.73 / 14.58 / 16.13 | -0.86% | 22/36 |

The first 12 pairs gave +6.19% for upload and +15.08% for verified
idle. The repeat with 24 new pairs gave +1.24% and −5.50%. On the
baseline the corresponding 24-pair changes were +4.89% and −0.06%.
All three sets preserved 500 pre-existing objects and all earlier
releases. The server selects the Root by map lookup. Setup reads the
mapping before the timed request. The results do not prove equal
latency or cover more than 100 idle apps.

### F. Resource use

The CLI CPU columns use completed child CPU times. Measure the PackFS
server separately. The other tools run in-process in this comparison.
The peer script records the cumulative child high-water mark. Do not
rank individual clients by that number.

| Codex upload | Client user / sys ms | Server user / sys ms | Stored bytes | Checkout ms |
| --- | --- | --- | --- | --- |
| PackFS | 1,173.52 / 940.13 | 559.96 / 79.49 | 28,279,377 | 4,212.15 |
| LayerFS | 1,641.60 / 1,130.99 | N/A | 29,446,290 | 5,217.43 |
| Kopia | 947.83 / 1,356.05 | N/A | 112,716,327 | 229,905.46 |
| restic | 3,128.23 / 2,549.13 | N/A | 29,217,448 | 5,594.71 |
| Rclone | 1,430.96 / 4,976.84 | N/A | 110,627,645 | 3,074.70 |
| JuiceFS | 10,158.79 / 8,531.34 | N/A | 117,750,297 | 4,281.81 |

For 513 files of 1 KiB, the final scan and pack used 8,345 allocations
per operation on both builds. The median allocated bytes were
1,319,847 and 1,326,734. Median process user / system seconds over
40 iterations were 0.172 / 0.845 and 0.187 / 0.903. Median peak RSS
was 34.8 / 34.7 MiB. CPU and peak RSS cover the test process including
setup and cleanup. Retain the two status reads per deferred file even
where the CPU cost is visible.

### G. Correctness and recovery

| Scenario | Expected behavior | Observed behavior | Result |
| --- | --- | --- | --- |
| Replace a file after a deferred scan, preserve size, mode and mtime | Refuse mismatched identity | Old encoder accepted the replacement. New encoder stopped on macOS. | Pass |
| Stale executable flag | Reject the mixed entry | Old encoder accepted it. New encoder stopped. | Pass |
| Repeat a retained LIST key with a conflicting size | Stop before backup, collection or restore | The old scan changed Head during GC. The new pass rejected the listing on disk and MinIO. | Pass |
| Sized listing omits a length | Check a bounded tail and propagate errors | Rejected truncation, append and failed close. Retry succeeded. Known size needed zero payload GETs. | Pass |
| One backup GET stalls, another fails, a third completes | End all reads, emit nothing | Injected failure survived cancellation. Retry recovered 37 claims. | Pass |
| Lose a compact Head reply, publish a child on another node and collect twice | Preserve reachable bytes and avoid a second rewrite | Expired the oldest view, read three retained states and verified all contents. | Pass |

The listing tests inject faults above disk and a private loopback MinIO
store. They do not simulate physical power loss. A listing cannot catch
a same-size substitution. Run content verification for that case.
File identity depends on OS support and timestamp precision. A scan
does not provide a point-in-time snapshot across multiple source files.
There is no statistical estimate of long-term durability from these tests.

### H. What each tool guarantees

| Feature | PackFS | LayerFS | Kopia | restic | Rclone | JuiceFS |
| --- | --- | --- | --- | --- | --- | --- |
| Unit of change | Conditional Root head | Branch commit | Snapshot | Snapshot | Individual paths | Individual paths in a volume |
| Local test backend | Disk store and HTTP daemon | SQLite | Local encrypted repository | Local encrypted repository | Local filesystem | SQLite and file objects |
| Delta input | Scan and verify, delete missing | Caller supplies a text patch list | Scan with cache | Scan with parent | Checksum sync | Check-all sync |
| Storage | ZIP Packs, optional reuse | Immutable packs and content chunks | Content chunks and manifests | Trees, blobs, packs | Ordinary files | Chunks and slices |
| Past versions in this run | Yes | Yes | Yes | Yes | N/A | N/A |

The selected backends have different durability and concurrency costs.
Do not treat a mutable mirror as an atomic snapshot. Do not extrapolate
SQLite performance to distributed JuiceFS metadata.

* [LayerFS SQLite publication](https://github.com/Ephemeral-AI-Lab/layerfs/blob/3f50342c29c428ca0654ddac3f4b21ffc61239a8/engine/crates/layerfs-persistence/src/backend/sqlite/objects/publish.rs#L16-L98)
  batches locator writes and validates delta bases in a transaction.
  The [normal profile](https://github.com/Ephemeral-AI-Lab/layerfs/blob/3f50342c29c428ca0654ddac3f4b21ffc61239a8/engine/crates/layerfs-persistence/src/backend/sqlite/session/profile.rs#L8-L37)
  uses WAL and NORMAL synchronization. Its [commit guard](https://github.com/Ephemeral-AI-Lab/layerfs/blob/3f50342c29c428ca0654ddac3f4b21ffc61239a8/engine/crates/layerfs-store-service/src/filesystem/change/guard.rs#L1-L14)
  permits some concurrent merges. [Issue 1956](https://github.com/Ephemeral-AI-Lab/layerfs/issues/1956)
  describes repeated scans for missing piece sizes. [Issue 1957](https://github.com/Ephemeral-AI-Lab/layerfs/issues/1957)
  covers serial dependency reads. Use one inventory pass and bound
  outstanding requests. Keep immutable per-key reservations so two
  Roots cannot claim the same release name.
* [JuiceFS doCompactChunk](https://github.com/juicedata/juicefs/blob/46af7afa9f819b8c9ddafd475fb828d22fe9dd17/pkg/meta/sql.go#L3946-L4006)
  checks the original slice prefix and resolves uncertain success with
  a reference check. Test lost replies with a second writer before GC.
  [PR 7500](https://github.com/juicedata/juicefs/pull/7500) and
  [PR 7509](https://github.com/juicedata/juicefs/pull/7509) describe
  failures hidden by a late read and reused buffers. Wait for workers
  before reusing backup slots. Keep authoritative state in object storage.
* [Rclone equal](https://github.com/rclone/rclone/blob/90b51bb9bccc1df9ab0edb9524b30345315ab00b/fs/operations/operations.go#L248-L286)
  allows a size fallback when there is no common hash.
  [Issue 5821](https://github.com/rclone/rclone/issues/5821)
  reports missing hashes. Keep SHA-256 and test same-length replacements.
  [JuiceFS sync](https://github.com/juicedata/juicefs/blob/46af7afa9f819b8c9ddafd475fb828d22fe9dd17/pkg/sync/sync.go#L1133-L1191)
  separates checking copied bytes from checking a changing source.
* [Kopia findCachedEntry](https://github.com/kopia/kopia/blob/72ec08fd8edb86c67ed27099bf1b955e1f308ffa/snapshot/upload/upload.go#L710-L746)
  compares metadata with earlier trees. [restic allBlobsPresent](https://github.com/restic/restic/blob/9c88ff768f10c192dc6a87619a65a16374080e33/internal/archiver/archiver.go#L441-L451)
  checks references in the repository index. Missing objects appear
  in [Kopia 4769](https://github.com/kopia/kopia/issues/4769) and
  [restic 3213](https://github.com/restic/restic/issues/3213).
  Keep reachability and length checks separate from byte verification.
  Avoid a per-file object probe on ordinary sync.
* [Borg stat_update_check](https://github.com/borgbackup/borg/blob/0db298e910adef5c01cacdaf29338eb289d961dc/src/borg/archive.py#L321-L350)
  compares the initial path stat with the open file. [Issue 7558](https://github.com/borgbackup/borg/issues/7558)
  illustrates changing inputs. [Git read-cache.c](https://github.com/git/git/blob/b8df996a24bc06948c56486b388fbc1434fcb18b/read-cache.c#L552-L576)
  rechecks content or marks a change on ambiguous timestamps.
  Retain the SDK stamp guard and use the open descriptor for deferred
  reads. Borg and Git are source references only.

These reports motivated test cases. They do not establish defects in
the selected releases.

### Reproduce this pass

Use Python 3.11 with requests and psutil. Use private scratch space
outside any repository. Place the five fixture clones under `$REPOS`
by project name. Fetch each pinned tip and its first parents.
Install the verified peer binaries as `$DATA/{layerfs,juicefs,rclone,restic,kopia}`.
Build the two clean revisions with `make build` and put each pair of
binaries under `$DATA/oldlinux` and `$DATA/newlinux`. The directory
names are historical. Use native binaries. Set `$W` to this report’s
checkout for the final scripts. Use the two named commits for the Go
binaries. Run these commands from scratch. Set GOMAXPROCS to 8.

```sh
python3 "$W/bench/compare_projects.py" --repos "$REPOS" --scratch "$DATA" --prepare
compare="$W/bench/compare_layerfs.py"
python3 "$compare" "$DATA" --runs 1 --operations --tools old layerfs juicefs restic kopia rclone --projects base-go
python3 "$compare" "$DATA" --runs 1 --operations --tools old layerfs juicefs restic kopia rclone --projects skill-cli toolworker durabletask-python codex
python3 "$compare" "$DATA" --runs 1 --replay --tools old new layerfs rclone juicefs restic kopia --workers 8 --projects base-go toolworker codex
python3 "$compare" "$DATA" --runs 1 --replay --tools kopia restic juicefs rclone layerfs new old --workers 8 --projects durabletask-python skill-cli
python3 "$compare" "$DATA" --runs 12 --replay --tools old new layerfs rclone --workers 8 --projects base-go toolworker
python3 "$compare" "$DATA" --runs 12 --replay --named --tools new layerfs --projects toolworker
python3 "$compare" "$DATA" --runs 1 --replay --named --tools new --projects skill-cli codex
python3 "$compare" "$DATA" --runs 12 --replay --tools new old --projects toolworker
python3 "$compare" "$DATA" --runs 12 --edits 1 --tools old new --projects toolworker
# Run this command twice.
python3 "$W/bench/verified_replay.py" "$DATA" --project codex --pairs 12
python3 "$W/bench/journey_sources.py" "$SCRATCH/sources" is
python3 "$W/bench/mapped_idle.py" "$SCRATCH" "$DATA/newlinux" --pairs 12
```

Repeat the last command with 24 pairs on each build. Compile the same
Go test files in both trees as in [the Linux workflow](../.github/workflows/recovery.yml).
Run `bench/release_pairs.py` with the two tree binaries, `--backup`
and `--minio` pointing to MinIO RELEASE.2025-10-15T17-29-55Z.
Run `bench/pairs.py` on both `BenchmarkReleaseBackup` subtests with
`--time 10x` and on `BenchmarkFirstScanPack` with `--time 40x`.
The first SDK pilot used 10 iterations, the 24-pair baseline check used 30,
and the allocation comparisons used 25 and 50. The early cloud and
MinIO checks marked `-ec` predate an iOS device number correction.
The first two history files are setup trials. Keep those observations
separate from the final measurements.

For an authorized disposable bucket use the current
[TestCloud harness](../server/cloud_test.go) in both trees. Use the
standard test variables, `PACKFS_TEST_SNAPSHOT=backup` and
`PACKFS_TEST_SOURCE_ZIP` pointing at the sorted `is` source files in a
ZIP written with Python ZipInfo defaults and DEFLATE level 6. On a
read-only identity set `PACKFS_TEST_READ_ONLY=1` and omit the ZIP.
Never use a production prefix.

## Release recovery, write contention and fragmented exports

**2027-01-02.** Compare [b88f5a6](https://github.com/wolvever/packfs/commit/b88f5a6d90a693c3f141f487fb8114292ec71854)
with the changes in [46ff490](https://github.com/wolvever/packfs/commit/46ff490695795b6da6f5b31f5c09003af13e1397).
The [local samples](../bench/results/releases48/) are from macOS 26.5.1,
M1, 8 cores, 16 GiB, external APFS, Go 1.27.0, GOMAXPROCS 8. Use
loopback MinIO RELEASE.2025-10-15T17-29-55Z. Each pair alternates
the order of two separately built test binaries. Keep all observations.
The first export, backup and stale-head measurements used the working
build `1bc31530` before the final cancellation checks and test changes.
The stalled-writer rerun used `ee60491b` with those changes.
The [Linux workflow](../.github/workflows/recovery.yml) repeats the
comparisons from clean source. Do not pool the two machines.

### Final builds and regression checks

The [Linux run](https://github.com/wolvever/packfs/actions/runs/53312272818/job/165101905131)
built test merge `a05db2b`. Its Git tree `b4a157e` matches
[candidate a0e25bb](https://github.com/wolvever/packfs/commit/a0e25bb34092646254fc15b22510fb99096bfe99).
Only the workflow, results and report changed after `46ff490`. Use the
same [baseline](https://github.com/wolvever/packfs/commit/b88f5a6d90a693c3f141f487fb8114292ec71854).
Linux used GOMAXPROCS 4. The clean macOS build matched the final local
test binary `ee60491b`. For macOS, keep both
[12 pairs](../bench/results/releases48/mac-public-1.jsonl) and
[24 additional pairs](../bench/results/releases48/mac-public-2.jsonl).
Each file starts the pair numbers at one. Use the first 12 pairs to
compare runs and all 36 for the macOS estimates. Never pool platforms.

| Host and phase | Before ms | After ms | P95 before / after | Paired change | Wins |
| --- | ---: | ---: | ---: | ---: | ---: |
| [Linux, public edits](../bench/results/releases48/linux-public.jsonl) | 307.99 | 301.53 | 316.86 / 313.82 | -1.12% | 8/12 |
| Linux, public export | 45.79 | 37.30 | 47.34 / 38.73 | -18.25% | 12/12 |
| Linux, public retry | 43.14 | 33.57 | 45.77 / 40.82 | -22.63% | 12/12 |
| [Linux, synthetic export](../bench/results/releases48/linux-synthetic.jsonl) | 22.13 | 22.82 | 24.67 / 41.54 | +1.47% | 6/12 |
| Linux, synthetic retry | 20.36 | 18.64 | 21.71 / 20.15 | -8.20% | 12/12 |
| macOS, public edits | 235.16 | 235.69 | 668.90 / 721.78 | +1.40% | 17/36 |
| macOS, public export | 31.10 | 25.60 | 64.43 / 57.66 | -16.73% | 31/36 |
| macOS, public retry | 27.33 | 20.96 | 44.86 / 29.55 | -22.04% | 33/36 |
| [macOS, synthetic export](../bench/results/releases48/mac-synthetic-1.jsonl) | 17.45 | 16.47 | 33.09 / 30.72 | -1.89% | 20/36 |
| [macOS, synthetic retry](../bench/results/releases48/mac-synthetic-2.jsonl) | 13.30 | 12.53 | 21.83 / 19.76 | -6.45% | 23/36 |

The first 12 macOS pairs showed +18.61% for the initial public link.
With 36 pairs this fell to +0.61%. The synthetic link changed by
-0.31% on macOS and +7.45% on Linux. Both builds used two GETs,
four PUTs and one LIST. The synthetic history query rose from 0.892
to 0.976 ms on macOS (+6.94% paired) and used one GET in both builds.
The corresponding Linux change was +1.20%.

The [Linux process trials](../bench/results/releases48/linux-nodes4.jsonl)
ran 48 pairs per configuration with eight clients. Verify all retained
snapshots. Use the same process driver for both builds. The first
stale batch times eight simultaneous conflicts. The P95 column is
the paired change in per-request P95 from 128 later requests per trial.

| Processes / roots | Cold read | Write | Mixed | First stale batch | Stale P95 |
| --- | ---: | ---: | ---: | ---: | ---: |
| [1 / 1](../bench/results/releases48/linux-nodes1.jsonl) | +12.36% | -0.23% | -0.99% | -1.23% | -1.62% |
| [2 / 1](../bench/results/releases48/linux-nodes2.jsonl) | +3.85% | -1.82% | -1.27% | -5.33% | +1.58% |
| 4 / 1 | -0.43% | -0.62% | +0.16% | +15.38% | -1.50% |
| 4 / 8 | -1.80% | +0.41% | +1.10% | +8.62% | +5.03% |
| [8 / 1](../bench/results/releases48/linux-nodes8.jsonl) | -0.57% | +0.08% | +0.66% | -3.01% | -1.45% |
| 8 / 8 | +5.23% | +0.64% | -0.11% | +2.30% | -1.19% |

Keep two repeatable risks on this runner. Single-process cold reads
rose from 1.400 to 1.515 ms (+11.21% and +13.89% by execution order).
With four processes on one root the first stale batch rose from 0.725
to 0.824 ms (+20.09% and +8.28% by order). Both halves showed increases.
The corresponding server RSS sum rose from 72.48 to 72.92 MB.
Median user and system CPU stayed at 0.05 and 0.04 s. The
[stale head microbenchmark](../bench/results/releases48/linux-conflict.jsonl)
used 464 versus 880 bytes per disk operation. The
[blocked-cache case](../bench/results/releases48/linux-wait.jsonl)
fell from 10.258 to 0.010 ms. Neither establishes higher write throughput.
Only one of 576 [overlapping reads](../bench/results/releases48/linux-overlap.jsonl)
on the candidate returned the new version. All others saw the old version.

With 100 other mapped apps versus none, upload changed by
[-0.40% on Linux](../bench/results/releases48/linux-mapped.jsonl) and
[+2.75% on macOS](../bench/results/releases48/mapped.jsonl), 12 pairs each.
Linux pull and export rose by 11.45% and 8.02%. The macOS changes were
-1.70% and -5.75%. Preserve these differences. The namespace trials
check isolation but cannot establish equal latency.

[Linux verification](../bench/results/releases48/linux-suite.jsonl)
covered 775 candidate executions including 140 MinIO executions.
Five separate negative controls used older code. All passed their expected
outcomes. [Six fixtures](../bench/results/releases48/linux-damage.jsonl)
produced 36 verified exports. [Mixed releases](../bench/results/releases48/linux-compat.jsonl)
covered 82 revisions, 164 exports and two reconstructed reservations.
[macOS](../bench/results/releases48/mixed.jsonl) also passed mixed
recovery and [five MinIO repeats](../bench/results/releases48/mac-minio.jsonl).
After increasing only the test timeout, both platforms verified 1,023
members and 1,072,785,158 ZIP bytes, including a second client retry.
Run `TestMinIOSnapshotLarge` with `PACKFS_TEST_MINIO`, `PACKFS_BENCH=1`
and `PACKFS_TEST_LARGE_ZIP=1` to repeat. Allow at least 5 GiB free.

A [second Linux run](https://github.com/wolvever/packfs/actions/runs/53314849738/job/165109982105)
stopped on one failed `TestMinIOConditionalAbsence` out of five.
The [original counters](../bench/results/releases48/minio-interrupted.jsonl)
do not identify which operation failed. Do not classify that result
as a confirmed stale write or a transport failure. The workflow now
repeats this case on 32 fresh servers. The failure summary can record
the failed call sequence using method and status only.

[The instrumented run](https://github.com/wolvever/packfs/actions/runs/53315370049/job/165111619886)
passed 32 isolated starts. One of the next five cases
[failed before deletion](../bench/results/releases48/probe-transport.jsonl).
After a rejected create (412), the valid replacement received no HTTP
response (000 in the trace). The probe now checks the original bytes
and tag after the 412. If a transport failure interrupts the valid
replacement, read the object. Accept only the exact new value with a
changed tag or retry once against the unchanged original value and
tag. Keep the stale and missing-target checks mandatory. This adds
one startup GET after the rejected create. Normal file operations do
not run the probe. The trace does not reveal the transport cause.

### Initial verified ZIP export trials

Use the same [21 first-parent snapshots](../bench/results/exports47/historyinput.jsonl)
of PackFS and the same 2,080-file synthetic fixture as the previous
round. Verify the input SHA-256, immutable source, release receipt,
contents, executable bits and history. Use separate MinIO processes
and a second cold client for the retry. Time the whole edit series per
pair. Times are medians in ms. Change is the median of the 12 paired
percentages. Nearest-rank P95 equals the maximum at this sample size.

| Operation | Before | After | P95 before / after | Change | Wins | GET | PUT before / after |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| [20 public edits](../bench/results/releases48/public.jsonl) | 244.51 | 241.12 | 283.73 / 266.41 | +1.35% | 5 | 41 | 100 / 100 |
| First export | 30.01 | 25.42 | 51.88 / 36.73 | -16.11% | 12 | 25 | 2 / 2 |
| Retry | 26.85 | 21.01 | 39.73 / 32.59 | -20.67% | 10 | 25 | 1 / 0 |
| [Two synthetic edits](../bench/results/releases48/synthetic.jsonl) | 36.17 | 32.66 | 52.23 / 55.65 | -2.20% | 7 | 8 | 10 / 10 |
| First export | 19.47 | 16.26 | 27.61 / 27.05 | +1.54% | 5 | 12 | 2 / 2 |
| Retry | 14.68 | 12.08 | 28.34 / 23.82 | -12.86% | 9 | 12 | 1 / 0 |

Fetch at most six independent private ranges together, up to 1.5 MiB
of payload. Keep the last window available for adjacent pages. Preserve
ZIP order and per-file verification. The public export still used 19
range reads. The synthetic export used seven and showed no consistent
speedup. Edits did no external I/O. A matching private reservation now
triggers a full byte comparison before a possible create. Neither build
stored new bytes on retry. The new code avoids the rejected PUT. The
meter counts store calls and successful payload bytes, not wire traffic.
A missing ZIP still requires a conditional PUT.

### Conflicting requests and independent recovery

* Reject an unknown token on a stale base only after checking the head
  and its history hints. A possible retry still checks the receipt.
  In [12 pairs of 2,000 operations](../bench/results/releases48/conflict.jsonl),
  the disk case fell from 944 to 528 allocated bytes and 11 to 10
  allocations. The paired time change was -1.23% with six wins. Keep
  the outlier of 769 microseconds per operation. Do not infer a general
  disk latency gain. The memory case took one GET and zero PUTs.
* Release the disk lock and notify same-base waiters once publication
  succeeds. Retain the shared result until the cache fill ends. In
  [12 pairs of eight requests](../bench/results/releases48/wait2.jsonl)
  with a 10 ms injected cache delay, the stale request took 11.802
  versus 0.043 ms. The timer fired on all 96 baseline requests and
  none of the 96 candidate requests. This measures a blocked cache only.
  Exclude the [first trial](../bench/results/releases48/cachewait.jsonl)
  from this comparison. It armed the delay before starting the timer
  and did not check whether the delay overlapped the measured interval.
* [Five runs of three backups](../bench/results/releases48/backup.txt)
  used 1,000 deterministic records in the in-memory test store. A full
  backup took 8.59 ms and 94,539 bytes. A differential against 999
  records took 6.69 ms and 475 bytes. Allocated bytes rose from 5.48
  to 6.27 MB per operation. Both needed 1,000 GETs plus the listing.
  The shared inventory includes foreign roots. Only the selected root
  goes into the archive. [Keep an independent release log](user-manual.md#back-up-hybrid-release-records)
  to detect losses outside the full baseline.

### New failure cases

These upstream reports informed the tests. They do not establish the
behavior of current cloud deployments.

| Scenario | PackFS check and observed outcome |
| --- | --- |
| [MinIO missing target](https://github.com/minio/minio/issues/21526) and [read quorum](https://github.com/minio/minio/issues/21603) | Check the bytes after a rejected CAS. Delete the private probe object, retry with its old ETag and check absence. The old probe missed four injected failures. The new one rejected all four. Two loopback clients could not revive the deleted head. A healthy probe cannot rule out a later quorum failure. |
| [restic partial inventory](https://github.com/restic/restic/issues/22361) | Interrupt page two of a real MinIO listing. Check, backup, collection and restore stopped. No candidate was deleted and no head was reconstructed. |
| [Kopia missing source](https://github.com/kopia/kopia/issues/3492) and [MinIO delete markers](https://github.com/minio/minio/issues/11527) | Hide the linked source with a delete marker and replace it with an equal-size ZIP. Warm and cold snapshot writers failed. A separately seeded replica allowed recovery and one retry. |
| [restic lock errors](https://github.com/restic/restic/issues/2715) and [bbolt reader waits](https://github.com/etcd-io/bbolt/issues/782) | While a successful writer's private cache stayed blocked, the next generation committed. Late contenders reused the earlier result. Pre-canceled writes left the request body unread. |
| Missing reservations and damaged archives | Restore full and differential archives without a head. Reject a foreign root, changed base, duplicate claim, truncated archive, oversized occupied key or late read failure. An interrupted create can leave a subset. Retry with both original files. |

See the upstream [conditional write](https://github.com/minio/minio/blob/9e49d5e7a648f00e26f2246f4dc28e6b07f8c84a/cmd/erasure-object.go#L1273-L1286),
[pack inventory](https://github.com/restic/restic/blob/ac306952caa9ec3fa6a8df6624ea69149b77c712/internal/repository/checker.go#L207-L228)
and [metadata reuse](https://github.com/kopia/kopia/blob/v0.15.0/snapshot/snapshotfs/upload.go#L697-L715)
paths. The stronger probe adds startup work only. A provider that
cannot distinguish access denial from absence can fail startup.

Use `bench/release_history.py`, then `bench/release_pairs.py` with and
without `--history`. Copy only `commit_wait_test.go` into the baseline
for the stalled-writer comparison. Run `bench/backup_compat.py` with
`--releases` and the original binaries. Keep the 0/100-root and
1/2/4/8-process comparisons separate. The first local near-1-GiB test
hit the fixture's 30 s HTTP timeout. The large test now allows five
minutes per request. Production settings are unchanged. No physical
power loss, distributed quorum outage or live bucket was used here.
These checks do not measure annual durability.

## Release ownership, read amplification and expiry

**2027-01-02.** Compare [main at 66ec886](https://github.com/wolvever/packfs/commit/66ec88611616dee68d9b126e283ee7884167d086)
with [b547c0d](https://github.com/wolvever/packfs/commit/b547c0d3ded967b9bf83415ce5e0c2ee1fa44e1f).
The [Linux job](https://github.com/wolvever/packfs/actions/runs/53297776734/job/165056481290)
built the test merge `0242d64` with the same tree `bade319` as the candidate.
Linux 7.0.0-1024-azure, AMD EPYC 7763, 15 GiB, Go 1.27.0,
GOMAXPROCS 4. Use [raw samples](../bench/results/exports47/) from one
runner. Report medians in ms, nearest-rank P95, median within-pair
percentage and wins. P95 equals the maximum for 12 pairs. Keep both
execution orders and all outliers. MinIO used only loopback. No live
bucket, CDN, database or customer source was used.

### Hybrid releases on MinIO

Use [21 public first-parent trees](../bench/results/exports47/historyinput.jsonl)
from `edca02a` through `66ec886`. Include the PackFS Go packages and
module files. Start with 166 files. Link one ZIP and apply 20 transactions
with 345 added or changed files, ending at 282 files. No file was removed
in this history. A separate synthetic run interleaves 2,080 files across
eight directories and includes removals in each of two transactions.
Do not run the fixtures. Each pair uses separate MinIO processes,
SHA-256 checks of the binaries and inputs and a second client with a
fresh cache for the retry. Verify every exported file and executable bit,
history and the original ZIP outside the timed phases.

| Phase | Before | After | P95 before / after | Change | Wins / 12 | GET before / after | PUT before / after |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Public link | 21.425 | 21.369 | 39.885 / 27.209 | -2.85% | 9 | 2 / 2 | 4 / 4 |
| All 20 edits | 289.909 | 289.300 | 311.764 / 304.151 | +1.27% | 5 | 41 / 41 | 100 / 100 |
| First explicit export | 42.343 | 45.042 | 44.714 / 50.133 | +6.44% | 0 | 23 / 25 | 1 / 2 |
| Retry | 41.876 | 42.516 | 44.967 / 50.004 | +1.44% | 5 | 24 / 25 | 1 / 1 |
| History | 1.188 | 1.220 | 1.553 / 1.451 | -0.49% | 7 | 1 / 1 | 0 / 0 |
| Historical ZIP | 6.426 | 6.320 | 7.182 / 7.473 | -0.12% | 6 | 4 / 4 | 0 / 0 |
| Two synthetic edits | 52.918 | 46.023 | 63.905 / 60.829 | -11.19% | 9 | 8 / 8 | 10 / 10 |
| Synthetic export | 19.487 | 22.608 | 36.410 / 38.855 | +18.42% | 2 | 10 / 12 | 1 / 2 |
| Synthetic retry | 19.308 | 19.952 | 20.651 / 22.485 | +5.58% | 3 | 11 / 12 | 1 / 1 |

[Public](../bench/results/exports47/public.jsonl) and
[synthetic](../bench/results/exports47/synthetic.jsonl) counts include
store calls that missed or conflicted. Byte counters cover consumed GET
bodies and successful PUTs. They exclude HTTP headers and SDK retries.
Neither edit sequence accessed external objects. Public edit bytes
written were 1,536,871 and 1,537,087, including variable metadata.
No release record is written by an edit.

A first explicit release reads the private reservation and checks for
an older ZIP before reserving the URL. It adds one 314-byte conditional
write to the 609,311-byte public ZIP in this fixture. This protects
ownership after object loss. Both execution orders showed higher cost
(+5.30% and +8.33% for public exports, +15.44% and +22.53% for synthetic
exports). A retry reads the reservation and checks existing bytes.
Both builds stored zero bytes on retry. Keep this work on the trusted
release path. A first read of a linked archive still fetches the full
ZIP and verifies its digest.

### Pack reads and blocked writers

Use identical Go test sources in the two builds. For private packs,
measure [snapshot generation](../bench/results/exports47/windows.jsonl)
into a discard writer, including member checks. Use 16 iterations per
sample. Preserve the prior member order. Share one read across at most
four nearby windows. The ordered case fetches 156 extra header bytes.
The interleaved case avoids reading overlapping regions four times.
The ZIP digests matched the old binary in all three cases.

| Layout | Before | After | Change | Wins / 12 | GET | Body bytes | Allocated bytes per operation |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 512 files | 1.931 | 1.927 | -0.48% | 7 | 1 / 1 | 33,228 / 33,228 | 867,603 / 866,975 |
| 2,048 ordered | 7.614 | 7.602 | -0.30% | 8 | 4 / 1 | 132,912 / 133,068 | 2,798,809 / 2,739,249 |
| 2,048 interleaved | 7.984 | 7.591 | -5.10% | 12 | 4 / 1 | 531,492 / 133,068 | 3,646,474 / 2,725,050 |

Median process user/system CPU for the three cases together went from
383/61 to 365/58 ms. Peak RSS was 41,108 KiB for both. A separate
[held disk lock](../bench/results/exports47/ticket.jsonl) used a
3 ms ticket and a 25 ms request deadline, eight attempts per sample.
Stopping at ticket expiry took 3.315 ms instead of 25.204 ms
(-86.83%, 12/12). The old binary hit the caller deadline every time.
The new binary reported expiry every time. Allocations fell from 162
to 50 per attempt. This measures a blocked ticket, separate from
successful writes and stale base conflicts.

### Concurrent processes and existing apps

Run [one](../bench/results/exports47/nodes1.jsonl),
[two](../bench/results/exports47/nodes2.jsonl),
[four](../bench/results/exports47/nodes4.jsonl) and
[eight](../bench/results/exports47/nodes8.jsonl) disk servers on the
same host. Use 48 pairs per combination and verify retained snapshots.
All [overlap trials](../bench/results/exports47/overlap.jsonl) passed.
For each build, 575 of 576 overlapping reads saw the prior version
and one saw the new version. This schedule exercises few reads of
the new version during a write.

| Processes / roots | Phase | Before | After | Change | Wins / 48 |
| --- | --- | ---: | ---: | ---: | ---: |
| 2 / 1 | Cold read | 2.224 | 2.303 | +5.22% | 18 |
| 4 / 1 | Write | 3.559 | 3.986 | +8.06% | 17 |
| 8 / 1 | Write | 3.998 | 3.967 | -2.48% | 25 |
| 8 / 1 | Mixed | 10.228 | 10.068 | -2.27% | 28 |
| 8 / 1 | Stale request P95 | 0.868 | 0.832 | -3.25% | 27 |
| 8 / 8 | Write | 8.100 | 8.180 | +0.72% | 24 |
| 8 / 8 | Mixed | 24.071 | 23.303 | -0.69% | 27 |
| 8 / 8 | Stale batch | 1.069 | 1.110 | +5.53% | 19 |
| 8 / 8 | Stale request P95 | 0.754 | 0.752 | -3.04% | 28 |

The four-process write regression appears in both execution orders
(+7.20% and +8.97%). The two-process cold read changed by -0.16%
and +7.05% across halves. Keep both as risks. No general improvement
in concurrent write throughput follows from the ticket result.

For the [hybrid CLI comparison](../bench/results/exports47/mapped.jsonl),
use the same three-file TypeScript source and candidate with either
zero or 100 other roots and enabled app mappings. Alternate 12 pairs.
Start with a new target each time and keep every released ZIP and
private record. All 500 pre-existing files remained unchanged.
An equal-size edit with unchanged mtime was detected on every run.

| Operation | Empty | 100 apps | Change | Wins / 12 |
| --- | ---: | ---: | ---: | ---: |
| First upload | 12.057 | 12.431 | +3.52% | 2 |
| Idle verified sync | 5.352 | 5.413 | -2.12% | 7 |
| Verified edit | 7.718 | 7.465 | -1.55% | 7 |
| Pinned checkout | 7.468 | 7.604 | +2.65% | 3 |
| Pull | 5.986 | 6.255 | +3.00% | 4 |
| Explicit release | 6.962 | 7.063 | +1.89% | 6 |
| Read-only release check | 5.889 | 5.821 | +2.14% | 5 |

Do not assume identical latency. Across [six ordinary projects](../bench/results/exports47/idle.jsonl),
the paired upload changes ranged from -2.79% to +3.27%. In a separate
[two-process comparison](../bench/results/exports47/mappings.jsonl),
a hybrid edit added 1,657 bytes and three objects. Automatic export
added 17,948 bytes and four objects including a full ZIP. Its median
time was 4.944 ms versus 3.038 ms for hybrid.

### Recovery and compatibility checks

* [Five repeats](../bench/results/exports47/suite.jsonl) covered 705
  candidate test executions including 120 MinIO executions. Five
  older negative controls reproduced the expected faults. The
  [six source fixtures](../bench/results/exports47/damage.jsonl)
  passed backup damage and replay tests with 36 verified exports.
* [Mixed-version recovery](../bench/results/exports47/compat.jsonl)
  restored 82 revisions and verified 164 exports. In a separate
  [macOS check](../bench/results/exports47/local.json) on M1, T7 APFS,
  Go 1.27.0, an older 17,083-byte release gained only a 314-byte
  reservation. Recovery after deletion reproduced its receipt. Other
  owners, changed bytes, links, failed close and changed head failed
  verification. A losing writer's ZIP could not prove publication.
* Disk and MinIO exports of 65 stored members exceeded 64 MiB.
  Independent reads verified the members and ZIP digest. The new
  1 GiB output ceiling was checked at the size boundary in code.
  No 1 GiB end-to-end transfer or physical power loss was tested.
  The 64 MiB input limit remains. Back up private reservations
  [separately](user-manual.md#verify-a-release-zip). These tests
  cannot establish seven nines of annual durability.

To repeat, use the [recovery workflow](../.github/workflows/recovery.yml)
with a full Git checkout and a private scratch directory. Use
`bench/release_history.py` then `bench/release_pairs.py` with and without
`--history`. The latter runs a fresh loopback MinIO for each binary.
Use `bench/mapped_idle.py` and `bench/pair_stats.py` for the population
test. Concatenate the four nodes files and run `bench/parallel.py --report`
with `--pairs 48 --nodes 1 2 4 8`. Use `bench/backup_compat.py --releases`
to include the migration check. The workflow also tests the mapping
loader at 1, 100, 1,000 and 10,000 apps.

## Per-root source ZIP publication

**2027-01-02.** Compare [main before this change](https://github.com/wolvever/packfs/commit/4ab8123e0a5bec88da334a4832ec019214b7b18f)
with the [measured implementation](https://github.com/wolvever/packfs/commit/a60e2e336145b8459d40378ebe35f35bcc3fd749).
Use [hybrid](user-manual.md#write-release-zips-by-root) for agent edits
when a consumer needs the original URL convention only at release time.
A snapshot on every commit pays to verify and write the complete archive
each time, even for a one-file edit. No extra PackFS revision is created.

### Two processes and a cold restart

Apple M1, 8 cores, 16 GiB, macOS 26.5.1, T7 APFS, Go 1.27.0,
GOMAXPROCS 8. Use the [pinned TypeScript source](https://github.com/sindresorhus/is/tree/ebf76d950e570188d1edb44dffdcb659de12e5ae/source)
(3 files, 85,800 bytes). Import a deflated ZIP or link it in place.
Warm both revision lists, then time an HTTP overwrite of the 211-byte
file. Run 36 balanced blocks of six fresh stores. Each binary must be
clean and have a distinct revision and SHA-256. Compare ordinary edits
to the prior ordinary server and all mapped edits to the prior linked
server. Report [raw times](../bench/results/mapping46-local.jsonl)
in ms, nearest-rank P95, median within-pair percentage and faster pairs.
Bytes measure median net growth in logical file lengths. Include the
external ZIP. Exclude lock files and filesystem allocation overhead.

| Server and mode | Min | Median | P95 | Max | Change | Wins | Bytes | New objects |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Prior ordinary | 60.01 | 117.85 | 644.48 | 898.02 | — | — | 1,591 | 3 |
| Prior linked | 51.92 | 98.98 | 361.63 | 502.99 | — | — | 1,651 | 3 |
| Ordinary | 48.87 | 98.59 | 188.11 | 211.20 | -19.10% | 25/36 | 1,591 | 3 |
| Linked | 55.74 | 102.56 | 480.37 | 1,497.82 | +0.68% | 18/36 | 1,651 | 3 |
| Hybrid | 62.92 | 110.27 | 340.88 | 453.28 | -7.47% | 20/36 | 1,651 | 3 |
| Snapshot | 70.07 | 137.21 | 532.11 | 607.32 | +28.32% | 12/36 | 17,942 | 4 |

Compare modes within the same build. Hybrid took
4.15% longer than linked (16/36 faster). The first and last halves
changed by −6.35% and +7.45%. Both added three objects with
the same median net growth and no external write. Linked P95 rose from
361.63 to 480.37 ms across builds. All outliers are included. With such wide
tails, these results cannot establish a repeatable speedup or parity.
Snapshot took 27.51% longer than linked (9/36 faster). Each half
exceeded 27%. Each edit added a 16,291-byte external ZIP.
An earlier [24-block pilot](../bench/results/mapping46-pilot.jsonl)
used one build before the stricter v4 reader. Relative to ordinary
edits, snapshot cost 33.49% more. Keep the pilot separate.

Outside the timer, race two different writes at the same base. Require
one winner and a conflict. Retry the winner on the peer. Check all three
revisions and their file digests after restart. Use an older process
with its original grants to list hybrid history and reject v4 history
listing and writes. Use Python to check automatic ZIPs at each revision
and a hybrid export of a past revision. Check the input ZIP stays unchanged.

### Real object stores

Use the same ZIP in fresh, isolated test prefixes on BOS. Link the
archive, then add a 211-byte file with a cold tree cache. Time hybrid
release separately. This is the Go storage path with no HTTP client
or CDN. Rotate mode order over 12 blocks and reverse direction on
alternate blocks. Compare cold edits to linked in each block. GET and
PUT are median logical operations seen by the store wrapper. Range
reads count as GET. Bytes cover object bodies. Exclude setup, the
initial link, verification and cleanup. [Raw measurements](../bench/results/mapping46-cloud.jsonl).

| BOS operation | Min ms | Median | P95 | Max | Change | Wins | GET | PUT | Bytes read | Bytes sent |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Linked edit | 295.00 | 320.50 | 919.00 | 919.00 | — | — | 3 | 4 | 1,660 | 1,781 |
| Hybrid edit | 276.00 | 321.00 | 609.00 | 609.00 | -3.16% | 8/12 | 3 | 4 | 1,660 | 1,782 |
| Snapshot edit | 570.00 | 625.50 | 1,393.00 | 1,393.00 | +89.33% | 0/12 | 6 | 5 | 18,880 | 18,434 |
| Hybrid release | 306.00 | 367.00 | 2,011.00 | 2,011.00 | — | — | 5 | 1 | 18,212 | 16,554 |

Linked and hybrid made the same number of calls. Compare the small
time difference with the tails. At 12 observations P95 is the maximum.
Automatic export added three reads and one write. It was slower in all
12 pairs. Release the ZIP only for selected revisions to avoid that
cost during edits. The cloud check reads back the ZIP, compares it to
a fresh export from the same encoder, checks retained contents and
verifies the original digest. The local test uses a separate ZIP reader.

The test confirmed that BOS versioning was disabled. Cleanup removed
288 objects, then checked all 36 prefixes were empty. S3 stayed read-only.
After one check, 12 empty-prefix LIST calls took a median of
677 ms (P95 713 ms, including connection setup). No S3 uploads
or production source bucket access. A loopback test checked the
conditional ZIP PUT headers for both providers.

### Failure boundaries and reproduction

Two independent MinIO clients can both finish a full ZIP before the
conditional head write. Hold both replies and verify that readers still
see the prior revision. Only the winner enters history. A complete
unpublished ZIP may remain. Never use bucket listing as a release log.
A second test races different roots for the same business key. It
checks that only the winning bytes persist. Use distinct output keys.
Check lost PUT replies, missing and corrupt data, missing policy,
a stripped head checksum, backup restore and rebuild from recovery
packs. A rebuild must preserve the policy and leave the source bucket
untouched. These cases cannot establish an annual durability rate.

Use two clean builds, with the baseline binary directory in `$OLD_BIN`.
Keep scratch outside the checkouts. The recovery workflow also measures
0 and 100 idle roots separately.

```sh
python3 bench/journey_sources.py "$D/sources" is
make build OUT="$D"
python3 bench/snapshot.py "$D" "$D/bin" --baseline "$OLD_BIN" --pairs 36
python3 bench/reliability.py --suite snapshots
PACKFS_TEST_MINIO="$MINIO" python3 bench/reliability.py --suite minio
```

For each authorized test run, set `PACKFS_TEST_SOURCE_ZIP` to the same
input ZIP and `PACKFS_TEST_SNAPSHOT` to `linked`, `hybrid` or `snapshot`.
Set `PACKFS_TEST_STORE` for a dedicated unversioned test bucket.
Use the [TestCloud settings](../server/cloud_test.go) and run
`go test -mod=readonly -count=1 -run '^TestCloud$' -v ./server`.
To limit a run to a list and versioning check, set
`PACKFS_TEST_READ_ONLY=1`.

## Read consistency under change and cache pressure

**2027-01-02.** Compare [aca5252](https://github.com/wolvever/packfs/commit/aca525204548447a0784dedf710e1a76847688c8)
with this change. Same public API, object keys, formats, retention and write conditions.

| Earlier test or assumption | Missing case or excessive constraint | New check |
| --- | --- | --- |
| Retry an interrupted direct download | A failed destination can report the same error as the source. A second GET could also hide a failed Close. A valid [206 response](https://www.rfc-editor.org/rfc/rfc9110.html#section-15.3.7.1) may omit Content-Length. | Retry only source truncation with an unambiguous validator. Require the exact range and byte count, even with chunked framing. Reject extra bytes and conflicting headers. Check close before ZIP publication. |
| A correct file hash proves the requested revision | The SDK accepted an explicit different revision, including before following a redirect. | Check the supplied revision first. Keep compatibility when an older server omits the header on a streamed download. An absent header gives no independent revision proof. |
| An unchanged ETag proves a stable scan | A fault can return a valid older head on the final GET with the same opaque tag. | Check and backup require both the same tag and the same byte digest on the two existing reads. A rollback before the scan or an identical return to the start state still needs independent evidence. |
| Checking adjacent parents proves the chain is valid | The oldest retained receipt and matching view can point back to the tip. | Check for repeats in the existing set of live views. Reject cycles before backup or collection. Allow an expired parent outside retention. |
| Reads of an unchanged path and a final history check exercise current reads during overwrite | They miss a response that mixes a revision with another version's bytes. Requiring the new version during overlap would also reject a legal order. | Hold the final PUT byte until GET obtains a connection. Compare revision, digest and bytes to either complete version. Require the new version on a fresh GET after acknowledgment. Recheck every receipt, pinned snapshot and history. |

A combined failure exposed a second retry bug in the first candidate.
A wrapped source truncation alone permits a retry. A joined source and
sink error, or truncation joined with an integrity failure, must reach
the caller. Both cases had returned success after a second request.
The regression tests require the original failure after one request.

The overlap test uses generated 8 KiB values on the same path. It reuses
keys across roots and alternates writer and reader processes. It proves
overlap of client calls. It cannot force internal service order or establish
general linearizability. Negative controls reject mixed values and stale
post-ack reads. A run with all old or all new concurrent reads is valid.
Run these checks outside the throughput measurement.

### Matched local measurements

Apple M1, 8 cores, 16 GiB, macOS 26.5.1, T7 APFS, Go 1.27.0,
GOMAXPROCS 8. Alternate fresh Go processes. Times are medians in µs.
Change is the median within-pair percentage. P95 here ranks process
averages. It cannot measure the tail of individual requests. The miss
benchmarks force eviction with a one-byte cache. GET counts below use a
memory store that copies the requested range. They are not cloud latency.

| Operation | Before | After | Change | Wins | Bytes allocated per call, before → after |
| --- | ---: | ---: | ---: | ---: | ---: |
| [Stale write after 24 edits](../bench/results/recheck45-head.jsonl) | 16.343 | 9.075 | −45.12% | 15/16 | 19,315 → 6,862 |
| [Warm stale write after 8 edits](../bench/results/recheck45-stale.jsonl) | 3.074 | 2.116 | −32.68% | 16/16 | 7,452 → 2,748 |
| Tiny stale ZIP | 0.999 | 0.902 | −10.91% | 14/16 | 1,608 → 1,064 |
| [128 B miss](../bench/results/recheck45-cached.jsonl) | 0.868 | 0.785 | −8.80% | 14/16 | 769 → 769 |
| 4 KiB fill | 3.795 | 3.617 | −3.71% | 13/16 | 8,713 → 8,705 |
| Warm member hit | 0.158 | 0.158 | −1.36% | 9/16 | 256 → 256 |
| [32 KiB minus one byte](../bench/results/recheck45-members.jsonl) | 25.130 | 30.002 | +4.48% | 6/16 | 66,154 → 66,059 |
| 32 KiB plus one byte | 26.840 | 27.499 | −0.84% | 9/16 | 82,482 → 82,434 |
| 40 KiB Store | 30.807 | 30.882 | +0.21% | 7/16 | 90,674 → 82,433 |
| 40 KiB Deflate | 36.778 | 32.658 | −6.27% | 11/16 | 99,890 → 91,658 |
| [1 MiB miss](../bench/results/recheck45-limit.jsonl) | 695.30 | 660.17 | −2.76% | 15/24 | Streaming path retained |

A profile pointed to allocations to read the current head. Each call
still fetches it. Decode from a temporary buffer and return the buffer
to the pool only after decoding. Keep the opaque condition separate
from the digest. The 24-edit test checks one GET and zero PUTs per
conflict. Allocations fell from 20 to 10. Median process user/system CPU
fell from 135/29 ms to 77/17 ms and peak RSS from 24.0 to 22.0 MiB.
These totals include setup. A [disk pilot](../bench/results/recheck45-disk.jsonl)
on the same head path rose 7.24% in 12 pairs. A [longer repeat](../bench/results/recheck45-disk-repeat.jsonl)
fell 8.34% in 24 pairs but P95 rose from 37.6 to 60.6 µs. The sign
changed and tails remain uncertain. Both pilots preceded the final
member cutoff. Neither measures acknowledged write throughput.

The previous cache test stopped below the old 32 KiB cutoff. Read 24
distinct 40 KiB members twice in different orders in a 1 MiB cache.
Both Store and Deflate required [29 GETs](../bench/results/recheck45-boundary.txt)
before and 24 after. Fill the final slice directly and check both encoded
and decoded boundaries, SHA-256 and close errors. Cap accounts for the
retained slice, not allocator rounding or RSS. No persisted bytes change.
Direct fill at 1 MiB regressed [3.86%](../bench/results/recheck45-limit-first.jsonl)
and then [10.16%](../bench/results/recheck45-limit-repeat.jsonl).
Keep the prior streaming reader above 256 KiB and for block recipes.
The final 1 MiB P95 still rose from 1.12 to 1.50 ms. A single fill
is not uniformly faster. The repeatable benefit is fewer evictions.

### Reproduction

Use two source trees on the same machine. Copy only
`internal/tree/{member_boundary,head_read_bench}_test.go` to an archive
of the baseline. Compile both with `go test -c -mod=readonly -o "$OUT" ./internal/tree`.
Use clean separate Git builds for the process servers. The recovery
workflow also exercises the 0/100 idle-root pair, MinIO and mixed-version
backups. Do not interpret finite tests as a durability percentage.

```sh
export GOMAXPROCS=8
python3 bench/reliability.py
PACKFS_TEST_MINIO="$MINIO" python3 bench/reliability.py --suite minio
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkHeadConflict/Memory --time 8000x --pairs 16
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkStaleZIP/Tiny BenchmarkStaleContent/Warm --time 12000x --pairs 16
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkMemberMiss/{Below,Above,Store,Deflate} --time 1200x --pairs 16
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkMemberMiss/Tiny BenchmarkVerifiedRead/Fill4K BenchmarkCachedMember --time 20000x --pairs 16
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkMemberMiss/Limit BenchmarkVerifiedRead/{Store,Deflate} --time 180x --pairs 24
python3 bench/parallel.py "$SCRATCH" "$DRIVER" "$OLD_BIN" "$NEW_BIN" --overlap --pairs 2
```

## Rechecking read and consistency tests

**2027-01-02.** Compare [7416720](https://github.com/wolvever/packfs/commit/74167208973d0d7112d3a18c4e0344bba701ef7b)
with this change. The public API, object layout, head conditions and
retention policy stay the same. The changes add no backend calls for
normal reads of current pages or for publication.

### Where earlier evidence stopped

| Earlier assumption | Counterexample or limit | Check now |
| --- | --- | --- |
| A valid range must have a Content-Length | HTTP/1.1 can frame a [single 206 range](https://www.rfc-editor.org/rfc/rfc9110.html#section-15.3.7.1) with [chunked transfer coding](https://www.rfc-editor.org/rfc/rfc9112.html#section-6.2). A whole GET could also accept an unexpected 206 without a range header. | Use both SDKs against a loopback server. Check the status, interval and total. For an implicit length require the exact body and clean end. Reject short, extra and shifted bytes. A whole GET still needs 200. |
| A public file listing proves the stored entry makes sense | A legacy page without a digest listed missing or short segments, bytes on an empty file, a null size or an unbound source ZIP. Lookup refused them. | Share the lookup decoder and source checks on these pages. Compare lists, both diff directions and lookups. Valid old grouped pages still share one GET. Current checksummed pages keep the lighter listing decoder. |
| Two views that reference identical bytes can always skip that leaf | Without a minimum path, a leaf can overlap a changed predecessor in just one view. The previous diff skipped it even after the list fix. | Recheck the inherited lower bound on warm hits. Compare page bounds before skipping. The [intermediate run](../bench/results/audit44-before-shared-fix.jsonl) failed all five overlap trials. Untouched leaves still require an integrity scan. |
| A missing head means the object is gone | A delete marker can hide a head from GET and LIST while retained versions survive. An ETag can recur on a rewrite of identical bytes. | On isolated versioned MinIO, block both warm and fresh writers. With writers stopped, use an independently recorded version ID, compare exact bytes, conditionally restore, read both revisions and retry the receipt. The operator controls repair. The test uses local storage only. |
| A valid final tree, history IDs and content checks prove the right edits landed | A wrong middle value followed by an overwrite passes internal digest checks. The mixed wave reads an unchanged path alongside edits. | A negative control supplies a self-consistent but wrong middle version. Rebuild each expected snapshot from acknowledged edits. Compare SHA-256, file fields, parent and receipt against a peer and an uncached disk reader. Retry every winning note. No claim of linearizability for arbitrary schedules. |
| Two different binary hashes per pair prove build identity | Labels could switch between pairs. A complete last pair or node block could disappear. | Pin each Go metric to its builds, input and GOMAXPROCS. Process format 6 records 10 or 24 checked snapshots per run. CI requires all 48 pairs at 1, 2, 4 and 8 processes for both root layouts. Explicit counts of physical packs apply only to this retained ZIP fixture without collection. |

The new process checks run after the timed waves. Whole-process resource
totals include those checks. Compare builds with the same driver. Never add
independent phase medians to estimate transaction latency. Repeated tests
share code and failure modes. They cannot establish seven nines of durability.
An idle-root comparison holds the build fixed. It measures the selected
public source tree with 0 or 100 other roots. These are controlled inputs.

### Verified reads on the M1

A 960-byte read did not expose the allocation at the 1 MiB limit. The
old reader grew to 2,097,152 bytes to check for EOF and charged about
1,048,880 bytes. Reserve space for the final read and charge the backing
capacity of each cached verified member. A ready cache hit avoids a
two-channel wait and checks cancellation explicitly. Previously either result could win for an already
canceled caller. Keep size, digest, final read and close checks.

Charging the full buffer fixed the accounting but exposed a second
failure. Fill a 1 MiB cache from a cold pack, then read the same files in
the same order. The first fix kept 512 bytes of spare read space per
member before allocator rounding. The first eviction caused the next
pass to miss on every file. For members up to 32 KiB the final code
uses a pooled verification buffer and keeps an owned copy of the file.
The copy adds work on a miss. Larger members reuse the verified buffer directly.

| Working set | Baseline retained estimate | Baseline second GETs | First fix second GETs | Final second GETs |
| --- | --- | --- | --- | --- |
| 2,048 × 128 B | 2,714,777 B | 0 | 2,048 | 0 |
| 768 × 960 B | 1,804,680 B | 0 | 768 | 0 |
| 224 × 4 KiB | 1,903,073 B | 0 | 224 | 0 |

The [request counts](../bench/results/audit44-cache.csv) use unique
offsets in a single stored pack. Retained estimates sum slice capacities,
key lengths and the existing per-entry allowance. They exclude the
allocator and other process memory. The regression test also varies
the first byte to check ownership. These sets fit without a resident
pack. A different size distribution can still change eviction.

Mac M1, eight cores, 16 GiB, macOS 26.5.1, APFS on external SSD, Go
1.27.0, GOMAXPROCS 8. Use 24 alternating pairs and distinct test binaries. The
small-file repeat uses 48 pairs and 20,000 iterations. The two 1 MiB runs use 60 and 120 iterations per process.
Use the median within each build and the median of paired percentage
changes. P95 is the nearest rank across process means. Retain all trials.
Each uncached fixture reads a range from the in-memory store, including
its copy cost. Each warm hit reuses a verified file. No network timing.

| Operation | Median µs before → after | P95 µs before → after | Paired change | Wins | Median B/op before → after |
| --- | --- | --- | --- | --- | --- |
| [1 MiB stored](../bench/results/audit44-verified.jsonl) | 708.6 → 589.6 | 903.8 → 770.8 | -15.88% | 22/24 | 4,195,706 → 2,106,220 |
| 1 MiB deflated | 751.6 → 633.9 | 1047.9 → 761.3 | -16.35% | 22/24 | 3,153,379 → 1,060,854 |
| [Stored repeat](../bench/results/audit44-repeat.jsonl) | 804.7 → 644.6 | 1088.3 → 1447.4 | -16.60% | 20/24 | 4,195,621 → 2,106,220 |
| Deflated repeat | 819.2 → 671.4 | 1201.6 → 917.8 | -17.09% | 22/24 | 3,153,030 → 1,061,134 |
| [4 KiB stored](../bench/results/audit44-small.jsonl) | 2.530 → 2.518 | 3.176 → 2.898 | +0.31% | 10/24 | 4,234 → 4,234 |
| 4 KiB cache miss | 4.462 → 3.454 | 6.301 → 4.011 | -22.44% | 24/24 | 16,947 → 8,713 |
| 960-byte pack member | 1.097 → 1.102 | 1.205 → 1.216 | +0.88% | 6/24 | 217 → 217 |
| [4 KiB repeat](../bench/results/audit44-small-repeat.jsonl) | 2.785 → 2.881 | 3.413 → 4.160 | +2.90% | 18/48 | 4,234 → 4,234 |
| 4 KiB miss repeat | 4.726 → 3.847 | 7.363 → 5.407 | -18.99% | 45/48 | 16,945 → 8,713 |
| 960-byte repeat | 1.209 → 1.207 | 1.844 → 1.463 | -0.80% | 25/48 | 221 → 221 |
| [4 KiB warm reader](../bench/results/audit44-warm.jsonl) | 0.187 → 0.153 | 0.240 → 0.196 | -18.75% | 23/24 | 256 → 256 |

In the first combined 1 MiB run the median user and system CPU times
per process changed from 114.3 and 20.0 ms to 91.4 and 14.4 ms. Median
peak RSS changed from 28.4 to 26.7 MiB. Stored and deflated reads used
9 and 10 allocations per operation, versus 11 and 14. Both still
used exactly one GET. Warm reads used zero. The fill test sets a one-byte
budget to force a load on every call. Do not project these results onto
a full checkout, cloud sync or multiple writers. The uncached 4 KiB
path showed no gain. P95 rose on the repeat for that path and for
stored 1 MiB reads. Both fell on the first run. Neither tail changed
consistently across the two runs.

### Reproduce the checks

Use the [recovery workflow](../.github/workflows/recovery.yml) to build
separate test binaries. For this local run, copy only
`internal/tree/verified_read_test.go` to the baseline archive before
building the tree test. Use Python 3.11 for the paired runs. Use a
trusted local MinIO executable for `PACKFS_TEST_MINIO`.

```sh
python3 bench/reliability.py
python3 bench/reliability.py --suite minio
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkVerifiedRead/{Store,Deflate} --time 60x --pairs 24
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkVerifiedRead/{Store,Deflate} --time 120x --pairs 24
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkVerifiedRead/{Store4K,Fill4K} BenchmarkPackedRead --time 5000x --pairs 24
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkVerifiedRead/{Store4K,Fill4K} BenchmarkPackedRead --time 20000x --pairs 48
python3 bench/pairs.py "$OLD" "$NEW" BenchmarkCachedMember --time 150000x --pairs 24
python3 bench/pair_stats.py bench/results/audit44-{verified,repeat,small,small-repeat,warm}.jsonl
python3 bench/parallel.py --report "$RAW" --pairs 48 --nodes 1 2 4 8
```

## Object consistency, verified reads and retries

**2027-01-02.** [PR 43](https://github.com/wolvever/packfs/pull/43)
compares [85d61a5](https://github.com/wolvever/packfs/commit/85d61a54b472fbdefbb50379c2c482c8dbbace1e)
with the changes below. No new backend requests on a normal read or
publication. No API, object format or persistent index change.

### What a successful request proves

[Amazon S3](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html#ConsistencyModel)
provides strong read-after-write and LIST consistency for object updates.
The atomic unit is one key. PackFS publishes related files together by
changing one head under a [write condition](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html).
Test each layer separately. An S3-compatible interface alone cannot
establish the behavior of a specific deployment.

| Scope | Exercise | Required result and boundary |
| --- | --- | --- |
| Single key, read after write, overwrite, delete and recreation | Two MinIO clients with separate transports. Compare immediate HEAD, GET, ranges, listing and bytes. Change the content before reusing an old condition. | No torn or stale data in these sequences. A stale tag must fail. ETags do not identify all generations of identical content. |
| Namespace and [pagination](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListObjectsV2.html) | Special characters, adjacent prefixes, one-key pages. Inject incomplete or cyclic responses through the real SDKs on loopback. | Reject visible contradictions. Flat LIST must not hide a group. A series of LIST calls is not a snapshot under concurrent writes. A plausible but incomplete response can still escape detection. |
| [Multipart visibility](https://docs.aws.amazon.com/AmazonS3/latest/userguide/mpuoverview.html) | Signed part upload, abort, missing and replaced parts, range copy, two upload IDs with late or concurrent completion. | Unfinished data stays hidden. One immutable result, full SHA-256 and matching cross-part bytes. In a separate race the loser aborts and both nodes must read the winning bytes. |
| Session, causal order and monotonic reads | Alternate writers using the previous response as the next base. Read an old page, insert a path, replace a file, then resume. | Readers see acknowledged parents and children in order. The pinned cursor still sees the old list and bytes. An unpinned request may see a later revision. |
| Atomic publication, conflict and retry | Pause four prepared views across two roots. Check a separate file model on warm and empty caches. Repeat tokens, same-size changes, a directory replaced by a file, batch restore and edits. | Compare paths, stat, diffs, bytes and history. No partial revision or cross-root leak. A retry must return its original revision or fail. No transaction across roots. |
| Cache and data integrity | Change a view or history block after warming the receipt. End a payload read with an error. Substitute equal-length data. Test stored and compressed ZIP members. | Re-read the required live records. A failed file read must not populate the cache. A valid retry alone does not certify pages or payloads. |
| Replica order, rollback and GC | Delay a retained payload, change a base ZIP after inventory, try collection and retry with trusted bytes. Replace a valid head with an earlier one on isolated MinIO. | Never publish incomplete history. Compare both restored revisions and run the content check. An independent checkpoint detects rollback. A valid old head in isolation can look current. |

All injected object damage used disposable local fixtures. The replica
drill controls the order of delivery. It does not exercise the provider's
[asynchronous replication](https://docs.aws.amazon.com/AmazonS3/latest/userguide/replication.html).
Bucket configuration propagation, versioned delete markers, event
delivery, regional failover and actual loss of power were not measured.
These histories can expose violations. They cannot establish a durability
percentage or prove correctness for every interleaving.

### Five rounds

1. A provider could return the right number of bytes at the wrong
   offset. Check Content-Range and length in both adapters. Check S3
   truncation and any key count, prefix echoes and foreign keys. Detect
   continuation cycles with a previous token and one periodically
   replaced token. The BOS SDK represents a missing truncation flag as
   false, so the same omission cannot always be detected there.
2. An archive could change between inspection and a create-only PUT.
   Verify each missing metadata record in private storage before PUT.
   Use a reusable buffer through 64 KiB and a temporary file above it.
   One record at a time. No extra object read. A later failed repair
   can leave valid immutable records for the next attempt.
3. A final read error could disappear after the declared last byte.
   Check the end and close even when a decoder finishes first. Reject
   a nonempty stored range for an empty file. Preserve a compressed
   representation of empty content. Correct the old listing fixture
   that declared an empty file over five stored bytes.
4. Restore the size and SHA-256 checks on payload reads up to 1 MiB with
   no cache or multiple segments. Reuse a bounded buffer and compare
   the digest without allocating a string. Include the decoded length
   and compression method in the warm key. Direct downloads and large
   streams still require client verification or a separate content check.
5. Repeated receipt validation spent CPU decoding identical bytes.
   Always read through close. Cache the decode under the exact object
   key and SHA-256 in the existing bounded cache. Recheck the visible
   block prefix and the revision against the current head. A cache
   alone cannot confirm a write after a lost reply.

### Local component cost

Alternate distinct binaries. Report medians, the median of matched
time ratios minus one and strict wins. Keep all trials including
outliers. For 12 trials the nearest-rank P95 equals the maximum.
Mac M1, 8 cores, 16 GiB, macOS 26.5.1, APFS on USB SSD, Go 1.27.0,
GOMAXPROCS 8. In-memory storage isolates CPU from network latency.

| Operation, 12 pairs | Before → after µs | Paired time | Wins | Allocated bytes | GET per call |
| --- | --- | --- | --- | --- | --- |
| [Current receipt](../bench/results/consistency43-mac-receipt.jsonl) | 4.244 → 2.214 | −47.35% | 12 | 3,088 → 2,920 | 2 → 2 |
| Previous receipt | 7.226 → 3.392 | −54.08% | 12 | 5,120 → 4,873 | 3 → 3 |
| Archived receipt | 84.170 → 13.437 | −84.29% | 12 | 64,331 → 22,632 | 4 → 4 |
| [Uncached compressed member](../bench/results/consistency43-mac-packed.jsonl), 960 B | 0.519 → 1.125 | +116.28% | 0 | 168 → 217 | One payload range |

The three receipt runs used 1,000 iterations each, with zero PUTs.
Process medians for all three together, including setup, were 118.65 →
31.89 ms user, 13.74 → 9.70 ms system and 23.87 → 23.19 MB peak RSS.
Archive allocations fell from 221.5 to 50 per operation. The uncached
read used 5,000 iterations. Its baseline served equal-length corruption.
The first verified version cost 1.743 µs and 1,653 B. Buffer reuse
reduced this to 1.181 µs and 345 B before the final digest change.
Keep the remaining 0.606 µs cost. These are component experiments
before the final cache key change. The calibration series overlapped a
test and is excluded from timing conclusions.

The [final warm read](../bench/results/consistency43-mac-warm.jsonl)
compares the new key with the original key for a 4 KiB file. Format
the numeric fields in one local buffer and avoid per-field formatting
allocations. At 100,000 calls per trial, time fell from 298.1 to
208.85 ns (−30.88%, 12 wins), P95 from 468.7 to 254.7 ns, allocated
bytes from 280 to 256 and allocations from six to three. Neither
version did a GET on a hit. Only the new key rejected both incorrect
descriptions of a cached member.

The [Mac workload](../bench/results/consistency43-mac-bench.txt)
also exercised 100,000 files, 500 single-file changes, restoration,
collection marking, 64 MiB plus 17 bytes and 100 concurrent roots.
This is a standalone run without a paired baseline.

### Real storage and the limits of the comparison

[First run](../bench/results/consistency43-first-cloud.jsonl) at
[2b0738d](https://github.com/wolvever/packfs/commit/2b0738d18c58223c22dbd30f7c9f6842a92816e3)
and [repeat](../bench/results/consistency43-cloud.jsonl) at
[8f555aa](https://github.com/wolvever/packfs/commit/8f555aa5ede78719b54df046730edb962f3f1015)
after checking flat listing counts and prefixes. Both precede the
file cache key change. Each series has a permission probe and 12
alternating pairs per provider. S3 us-west-2 allowed a read-only LIST
on a new prefix. The check could not confirm bucket version status.
No write test ran there. BOS bj confirmed versioning was off. Create
2,048 directories and then one small edit on a fresh prefix. All 48 BOS
prefixes were checked empty after cleanup, with 288 objects removed.
No provider fault injection or multipart transfer ran on either cloud.

| Repeat, ms | S3 before | S3 after | BOS before | BOS after | Paired time | Wins |
| --- | --- | --- | --- | --- | --- | --- |
| Empty prefix LIST | 680 | 679 | Probe only | Probe only | 0.00% | 5 |
| Setup | — | — | 835.5 | 832 | −2.38% | 7 |
| Stale batch | — | — | 58 | 56 | +0.91% | 5 |
| Current retry | — | — | 120 | 121 | −0.49% | 6 |
| Previous retry | — | — | 201.5 | 151.5 | −5.21% | 9 |
| Backup and checkpoint | — | — | 613.5 | 600.5 | −3.80% | 6 |
| Check with content | — | — | 385.5 | 385.5 | +1.42% | 6 |
| Verify complete replica | — | — | 594.5 | 566 | −0.86% | 7 |

Each BOS workload recorded 43 GETs including five ranges, six walks
and eight PUTs. Both retries used three GETs each and no PUT.
Median read bytes were 56,687 → 56,510 and sent bytes were 9,872.5 →
9,873. These are store counters excluding setup probes, SDK retries,
headers and cleanup. No evidence of a storage saving. Keep the
3,047 ms backup outlier in the repeat (baseline maximum 669 ms).
The first series changed previous retry time by only −0.34%. Do not
apply the CPU savings to network latency.

### Two processes on EKS

Amazon Linux 2023, kernel 6.12.58, Xeon 8488C, XFS, GOMAXPROCS 2.
There was capacity for one worker with a 2 CPU limit and 1 GiB of
memory. Two independent processes and a TLS MinIO server ran on that
worker. This does not test loss of a node. The [first run](../bench/results/consistency43-peer-first.jsonl)
used a development build. The [second run](../bench/results/consistency43-peer-second.jsonl)
used 2b0738d. Both had 24 pairs with separate caches, a pinned read,
eight forced conflicts and 32 revisions checked per trial by each peer.

| Second run | Calls before / after | Trial median ms before → after | Paired time | Wins / pairs | Per-call P95 ms before → after |
| --- | --- | --- | --- | --- | --- |
| Shared root | 384 / 384 | 12.537 → 12.159 | −1.72% | 15 / 24 | 17.236 → 16.994 |
| Separate roots | 384 / 384 | 12.307 → 12.135 | −1.64% | 14 / 24 | 20.331 → 19.612 |
| Successful retry | 384 / 384 | 1.983 → 1.937 | −0.95% | 14 / 24 | 2.794 → 2.747 |
| Known stale | 384 / 384 | 0.877 → 0.846 | −2.00% | 16 / 24 | 1.491 → 1.288 |
| All conflicts | 192 / 192 | 1.286 → 8.457 | +22.72% | 12 / 24 | 54.060 → 56.789 |
| Lost before the head PUT | 116 / 118 | 1.043 → 1.067 | +0.28% | 12 / 24 | 38.468 → 26.800 |
| Lost at the head PUT | 76 / 74 | 33.580 → 42.004 | +8.82% | 10 / 22 | 56.312 → 58.574 |

Use the median of both peers' calls within each trial. The two failure
paths have very different latency. With eight conflicts the trial
median can fall between them. Across all individual conflicts the
median moved from 1.421 to 1.301 ms. Each late loser made one head
attempt. Its PUT through response headers changed by +6.51%, while
resolution changed by +0.17%. Pairs 3 and 10 had no late candidate
losses. Keep them for overall results. The first series showed −5.93%
overall and +2.43% for late losses (23 matched pairs). The late tail
remains open. Recheck with independent workers before changing retry
policy. Both jobs and all pending worker requests were removed.

### Linux cross-checks

The [first recovery job](https://github.com/wolvever/packfs/actions/runs/53274964878)
tested the tree of 2b0738d. Its separate Go job failed on the invalid
listing fixture. The [repeat](https://github.com/wolvever/packfs/actions/runs/53275554105)
used the corrected fixture and stricter LIST checks at 8f555aa. Both
runs used Linux 7.0.0-1021-aws, Xeon 6975P-C, 15 GiB, Go 1.27.0 and
GOMAXPROCS 4. Each compared its own test merge with 85d61a5. Keep the
runners separate. Neither included the last warm cache key change.

The [first set](../bench/results/consistency43-linux-suite.jsonl)
verified 90 cases five times. The [repeat](../bench/results/consistency43-repeat-suite.jsonl)
verified 91 cases five times. Both reproduced five older known failures
on their control source. The final suite adds a bad warm key and
simultaneous multipart completion, for 93 cases including 20 on MinIO.
[Mixed-version backup and restore](../bench/results/consistency43-repeat-compat.jsonl)
checked 82 revisions and 164 exports in each run. The
[damage tests](../bench/results/consistency43-repeat-damage.jsonl)
checked 36 exports and 24 interval exports per run.

Across 12 pairs per component, [current, older and archived retries](../bench/results/consistency43-repeat-receipt.jsonl)
changed −42.10%, −58.89%, −82.68% in the first run and −42.73%,
−58.12%, −82.56% in the repeat. All 12 pairs improved in each case.
[Uncached compressed reads](../bench/results/consistency43-repeat-packed.jsonl)
increased 147.49% and 151.24%. In the repeat this was 473 → 1,200 ns.
[Archive verification at 10,000 revisions](../bench/results/consistency43-repeat-hist.jsonl)
took 278.26 → 280.15 ms (+0.11% paired). The stale HTTP handler changed
−0.26%, grouped repair −0.37% and checkpoint ranges −0.39%.
[Eight contenders](../bench/results/consistency43-repeat-contest.jsonl)
used 48 head attempts per build in 48 waves. Time changed +1.29%.
Both builds already coordinated writers in one process.

[First process run](../bench/results/consistency43-linux-nodes.jsonl)
and [repeat](../bench/results/consistency43-repeat-nodes.jsonl) used
24 pairs per cell. The retry phase in the process table resubmits losing,
disjoint edits with a new parent. It does not replay an acknowledged
request. On one root this means seven more waves after the mixed
wave. Each trial checks 35 conflicts on one root or zero on eight.

| Processes / roots | Metric | First paired | Repeat ms | Repeat paired | Repeat wins / 24 |
| --- | --- | --- | --- | --- | --- |
| 2 / 1 | Write | −8.96% | 1.866 → 2.03 | +5.64% | 9 |
| 2 / 8 | Stale | −9.80% | 0.582 → 0.604 | +5.20% | 8 |
| 4 / 1 | Mixed | +6.33% | 5.305 → 5.411 | −1.65% | 13 |
| 4 / 1 | Retry | +5.64% | 14.808 → 16.237 | +10.68% | 8 |
| 4 / 1 | Stale | +6.38% | 0.498 → 0.491 | −0.79% | 12 |
| 4 / 1 | Stale P99 | +7.52% | 0.581 → 0.528 | −0.43% | 12 |
| 4 / 8 | Stale | +2.03% | 0.538 → 0.61 | +8.03% | 8 |
| 4 / 8 | Stale P99 | +0.77% | 0.447 → 0.536 | +15.70% | 10 |
| 8 / 1 | Write | 0.00% | 1.886 → 1.956 | +2.77% | 10 |
| 8 / 1 | Mixed | +0.20% | 5.39 → 5.454 | +4.26% | 10 |
| 8 / 1 | Retry | +1.74% | 17.285 → 17.322 | +0.10% | 12 |
| 8 / 1 | Stale | −9.10% | 0.704 → 0.699 | −4.82% | 14 |
| 8 / 1 | Stale P99 | −2.55% | 0.677 → 0.661 | −5.03% | 13 |
| 8 / 8 | Write | −0.50% | 3.89 → 3.86 | +1.43% | 10 |
| 8 / 8 | Mixed | +1.51% | 12.857 → 12.789 | −3.87% | 15 |
| 8 / 8 | Stale | −7.41% | 0.573 → 0.595 | +1.02% | 12 |
| 8 / 8 | Stale P99 | −7.16% | 0.489 → 0.479 | +0.58% | 12 |

Stale P99 is the per-trial percentile of 128 traced calls. The stale
wave has no trace. Do not read a comparison of different root counts
as the cost of adding server processes.

### Cost of 100 idle roots

Each comparison holds the candidate fixed and alternates 0 and 100
other roots, 12 pairs per fixture. The 649 existing objects remained
isolated. The inputs are the [pinned public subsets](../bench/journey_sources.py)
of is, nlohmann/json, Click, Simple Icons, client-go and golang/image.
These are source trees with controlled edits. No private app code
or actual user conversations were used. The [first run](../bench/results/consistency43-linux-idle.jsonl)
and [repeat](../bench/results/consistency43-repeat-idle.jsonl) use
separate stores and new processes. Times below use the repeat.

| Tree | Upload 0 → 100 ms | First paired | Repeat paired | Verified idle | Verified edit | Warm range |
| --- | --- | --- | --- | --- | --- | --- |
| is | 8.231 → 8.329 | −1.03% | −0.88% | −0.42% | −7.32% | −6.47% |
| json | 34.265 → 34.253 | +2.20% | +0.60% | −1.15% | +1.63% | −3.52% |
| click | 26.902 → 27.128 | −2.22% | +1.77% | +9.81% | +0.58% | +2.14% |
| icons | 87.278 → 86.856 | −0.10% | −0.55% | +2.50% | +0.50% | −0.42% |
| client-go | 131.731 → 132.177 | +0.10% | +0.13% | +0.04% | −0.99% | −1.44% |
| image | 24.166 → 24.128 | −0.89% | −0.01% | −2.37% | +2.46% | −4.05% |

The first run showed a 5.47% increase for the Click verified edit
and 6.00–6.95% for three warm range cases. These did not recur.
The Click idle increase in the repeat followed −3.20% on the first
runner. No first upload moved by more than 2.22% in either direction.

### Reproduce and investigate

Use [the workflow](../.github/workflows/recovery.yml) for pinned inputs,
the exact builds, checks and matched trials. Use Python 3.11 or later.
Set PACKFS_TEST_MINIO to the absolute path of a trusted local MinIO
executable for the MinIO [suite](../bench/reliability.py). Never aim a damage test at a
cloud bucket. Use the peer and cloud procedure in PR 42 below. In this
run both peers shared one worker. Compare individual operation arrays
by trial before comparing paired medians. Use distinct binary hashes.

```sh
python3 bench/reliability.py
python3 bench/reliability.py --suite minio
python3 bench/pair_stats.py bench/results/consistency43-repeat-{receipt,idle}.jsonl
python3 bench/parallel.py --report bench/results/consistency43-repeat-nodes.jsonl
```

The four-process, single-root rebase slowdown repeated. The two-process
cold read on eight roots also rose 8.31% on the second runner (+4.79%
initially). Repeat the process matrix with 48 pairs. Separate queueing,
the conditional write and a new-base submission before changing the
publication protocol. Preserve the digest checks on cold reads and
measure opportunities to share verified data across adjacent reads.

## Retried writes, contention and long checkpoints

**2027-01-02.** [PR 42](https://github.com/wolvever/packfs/pull/42)
compares [ae1ab2c](https://github.com/wolvever/packfs/commit/ae1ab2c7d304a65be815dcd26705891389626b82)
with [792acbe](https://github.com/wolvever/packfs/commit/792acbed6ea543a96e650c0334143512c660cc82).
The public API, CLI, object formats and retention rules did not change.
A successful retry now costs more than a cache hit. It verifies the
metadata needed to confirm the original revision. A conflict does not
certify that the root is healthy.

### Five changes and their checks

| Failure or cost | Reproduction and fix | Limit |
| --- | --- | --- |
| A lost reply hides missing metadata | Warm the cache, advance the head and remove the current view, retained view or rotated block. The old code could report success. Direct retries, ticket retries and publication losers now check storage before confirming the receipt. | This checks receipts and views. Use a content check for pages and file bytes. |
| Serial verification of an old receipt | An empty cache fetched the tip twice. For a stale conditional edit, check the receipt without making an editable transaction. Fetch two distinct views together on a direct store. | Never skip the request hash or trust the cache for a positive match. |
| A ticket expires behind a writer | After a failed writer the waiting edit could still write a view. Stop the in-process wait at expiry. Recheck after ownership or a disk lock. | A cross-process file lock can still delay the reply. A head write started in time may finish later. |
| Eight clients prepare the same publication | Coordinate contenders on one disk store or cloud client, root and old head. Force a lost successful PUT reply, cancel a waiter, then retry concurrently. Check one new revision through a separate uncached tree. | Other processes still compete at the provider. Objects staged earlier can remain until GC. A failed leader cannot decide another request. |
| Repeated CPU work | Pool the bounded request prefix. Delay hashing until a possible retry or edit, except for a supplied digest. Encode ordinary errors with a typed response. Check archived views with four workers, up to 16 views and 32 KiB of stored members per batch. | Read the body and enforce limits even on a conflict. Keep the second archive digest pass, page order and serial fallback. The limit applies to stored members. Decoded memory can be larger. |

### Lessons from related systems

| System | Observed behavior at the linked commit | PackFS implication |
| --- | --- | --- |
| LayerFS | [`publish`](https://github.com/Ephemeral-AI-Lab/layerfs/blob/9e2930ed9290abff1c572aaa1acd3ce161ac0107/engine/crates/layerfs-store-service/src/history/branch.rs#L590-L643) passes the observed stack head and branch base to publication, even for a forced update. | Preserve the caller’s base. Test concurrent moves and reject a silent rebase. |
| rclone | [`verify` and `copy`](https://github.com/rclone/rclone/blob/babfeb4683551bd1ff7bad22fa74ca8895a422bb/fs/operations/copy.go#L296-L385) check size and available hashes before moving a partial file into place. | Test same-size damage and failed renames. A single file move cannot publish a root. |
| restic | [`monitorLockRefresh` and `tryRefreshStaleLock`](https://github.com/restic/restic/blob/3f9c89ee7edefe8b3aae9811cf2deeae3478323f/internal/repository/lock.go#L188-L276) use wall time to detect long pauses and cancel work if forced refresh fails. | Pause a writer past ticket expiry. Recheck expiry and the head before publication. |
| Kopia | With two GC cycles required, [`findSafeDropTime`](https://github.com/kopia/kopia/blob/3d1d8ae53ab25c1983153a58048f4b6d6b1be736/repo/maintenance/maintenance_run.go#L651-L678) needs two successful runs separated by a safety margin. [`checkClockSkewBounds`](https://github.com/kopia/kopia/blob/3d1d8ae53ab25c1983153a58048f4b6d6b1be736/repo/maintenance/maintenance_run.go#L229-L243) rejects excessive skew. | Race cleanup with a delayed writer. Object age alone cannot prove that a pack is unreachable. |
| JuiceFS | The Redis backend’s [`txn` and `shouldRetry`](https://github.com/juicedata/juicefs/blob/8118e01a701842707ecd4b8830aa620ea1c763ba/pkg/meta/redis.go#L1119-L1237) retry WATCH conflicts with jitter, but avoid automatic retry on EOF or timeout. | Distinguish contention from an uncertain outcome. Check the receipt before retrying. Keep metadata in object storage. |
| MinIO | [`putObject`](https://github.com/minio/minio/blob/9e49d5e7a648f00e26f2246f4dc28e6b07f8c84a/cmd/erasure-object.go#L1261-L1286) can lock before checking preconditions. The local [`lockLoop`](https://github.com/minio/minio/blob/9e49d5e7a648f00e26f2246f4dc28e6b07f8c84a/internal/lsync/lrwmutex.go#L95-L121) sleeps up to 50 ms after a failed attempt. | Time the conditional PUT separately. Lock delay is a hypothesis for MinIO tails. Measure S3 and BOS separately. |

The [S3 conditional write rules](https://docs.aws.amazon.com/AmazonS3/latest/userguide/conditional-writes.html)
distinguish failed preconditions from races with deletion. Do not
interpret every transport or storage failure as a safe retry. The
[restic stale lock discussion](https://github.com/restic/restic/issues/3732)
also motivates tests with paused clients. These are source comparisons.
We did not time other tools in this conflict experiment.

### Matched component measurements

Time change is the median of the paired ratios minus one. Negative
means faster. A win requires strictly less time. Code comparisons alternate
distinct builds. Controls and tuning runs are labeled separately. The two medians can move differently
from the paired statistic. Use the raw rows for individual samples,
CPU, memory and outliers. With 12 samples the nearest-rank P95 is the
maximum. Each host and test stage has a separate series.

Mac M1, 8 cores, 16 GiB, macOS 26.5.1, Go 1.27.0, GOMAXPROCS 8,
APFS on a USB SSD. These 12-pair runs isolate the changes during development. The
Linux workflow repeats the component tests on the combined candidate.
No cloud request time is included in the in-memory component tests.

| Operation | Before → after | Paired time | Wins | Cost or check |
| --- | --- | --- | --- | --- |
| [Eight writers](../bench/results/conflicts42-mac-contest.jsonl) | 66.79 → 3.13 ms | −95.13% | 12 | 16 → 2 PUT, including 8 → 1 head attempts. 7 → 0 GET. |
| [Stale ZIP](../bench/results/conflicts42-mac-zip.jsonl), 16 B member | 1.10 → 0.76 µs | −26.15% | 12 | One head GET, zero PUT |
| Same, 60 KiB | 52.94 → 1.47 µs | −97.19% | 12 | 139,902 → 1,608 B allocated. No supplied digest. |
| Same, with digest | 53.38 → 29.23 µs | −42.77% | 12 | SHA-256 checked in both |
| [HTTP conflict handler](../bench/results/conflicts42-mac-http.jsonl) | 3.68 → 3.05 µs | −16.60% | 12 | 46 → 37 allocations. No socket. |
| [100 revisions](../bench/results/conflicts42-mac-archive.jsonl), full / differential | 4.15 → 3.50 / 4.45 → 3.62 ms | −14.88% / −20.24% | 9 / 10 | No-change checkpoint including both ZIP passes |
| [1,000 revisions](../bench/results/conflicts42-mac-hist.jsonl) | 57.92 → 31.22 ms | −46.21% | 12 | One head GET. Process peak RSS +7.30% |
| [10,000 revisions](../bench/results/conflicts42-mac-10k.jsonl) | 565.13 → 296.96 ms | −48.71% | 12 | One head GET. 82.94 → 87.52 MB allocated per operation |

The MinIO series takes the median of four waves per trial. Each
starts after the eight transactions open the same parent. It includes
metadata publication and resolving all losers, without a new file
payload. Verify the winner and history outside each timed wave. The
48 waves per build used 768 → 96 PUTs in total. This is a single
process with a shared S3 client against loopback MinIO.

Long chains use synthetic receipts and unchanged fragmented content.
They measure checkpoint verification, not time to restore file data.
At 10,000 revisions process CPU including setup rose from 1.63 to
1.71 s user and 55 to 78 ms system. Median peak RSS was 206.57 →
208.06 MB. The speedup uses more CPU. ZIP runs used 1,000 iterations
per sample and HTTP used 3,000. The 100 and 1,000 revision tests used
15 and 3 iterations per sample respectively. The longest used one.

### Two EKS workers, one private MinIO store

Amazon Linux 2023, Linux 6.12.58 on Xeon 8488C, 2 CPU and 1 GiB per
worker. The store ran with TLS on the first worker. Each trial used
a fresh prefix, two HTTP servers and separate SDK clients and caches.
Each worker checked 32 new revisions across the shared and separate
roots. Every trial forced eight conflicts, retried 16 edits and
rejected 16 known stale requests without a new PUT. The pinned read
checked old bytes, which might already have been buffered.

The [first candidate](../bench/results/conflicts42-peer-ab.jsonl)
verified views serially and could read the tip twice. Over 24 pairs
it raised the median of per-trial retry HTTP GET counts (including LIST) from 2 to 4 and
time by 112.88% (1.44 → 3.03 ms). The [final 24 pairs](../bench/results/conflicts42-peer-final.jsonl)
reduced this cost. For each trial take the median of calls from both
workers. The time for a lost conditional write includes prior staging,
the conditional PUT through response headers, and final resolution.

| Operation | Calls before / after | Median ms before → after | Paired time | Wins |
| --- | --- | --- | --- | --- |
| Shared success | 384 / 384 | 12.42 → 12.79 | +3.12% | 9 |
| Separate success | 384 / 384 | 11.61 → 12.00 | +0.75% | 9 |
| Successful retry, 2 → 3 GET | 384 / 384 | 1.47 → 2.17 | +44.52% | 0 |
| Known stale, one median GET | 384 / 384 | 0.95 → 0.91 | −1.33% | 15 |
| Lost before final PUT | 99 / 100 | 1.24 → 1.17 | −4.81% | 14 |
| Lost at final PUT | 93 / 92 | 33.41 → 35.31 | −17.13% | 14 |
| Of which, final PUT to headers | 93 / 92 | 23.79 → 25.48 | −20.92% | 14 |

The [12 control pairs](../bench/results/conflicts42-peer-aa.jsonl)
used the same baseline binary twice on purpose. Even then, conditional
losses changed by +24.78% and the PUT part by +47.22%. Each measured
loss had one head attempt. Membership of this group depends on timing.
The data locate most of the delay in the PUT but do not demonstrate a
change in provider latency. Do not extrapolate MinIO to S3 or BOS.

### Eight processes sharing one XFS disk

A separate EKS run used the second worker, two CPUs and the verified
three TypeScript files in the pinned is fixture. Each row per run
includes all 8 clients. Stale P99 covers 128 requests after an untraced
wave. Both builds used the same test driver. The Go build records identify
clean server commits. The [first 24 pairs](../bench/results/conflicts42-eks-nodes.jsonl)
showed +8.49% for separate writes and +18.96% for their stale P99.
The [next 48 pairs](../bench/results/conflicts42-eks-repeat.jsonl)
did not reproduce the write slowdown. They still showed a tail risk.

| Operation | Shared root before → after, ms | Paired time | Eight roots before → after, ms | Paired time |
| --- | --- | --- | --- | --- |
| Write | 7.04 → 7.11 | +0.71% | 12.18 → 11.66 | −5.26% |
| Mixed | 7.81 → 7.78 | +0.28% | 12.80 → 12.66 | −2.85% |
| Rebase losers | 50.43 → 50.78 | +0.91% | N/A | N/A |
| Stale wave | 0.477 → 0.471 | −0.18% | 0.418 → 0.410 | −0.72% |
| Stale P99 | 0.425 → 0.367 | −1.52% | 0.332 → 0.349 | +9.30% |

A [third 48 pairs](../bench/results/conflicts42-eks-cpu.jsonl) counted
cgroup v2 throttling periods around the traced calls. Separate-root
P99 increased 19.01%. Five of six candidate trials above 2 ms saw
throttling. The 39 pairs without a throttled period still showed
+15.80%. The counter includes other processes in the group. It cannot
assign a specific delay to a request. The slowest candidate P99 was
23.25 ms. Eight independent Go servers and the driver shared a
two-CPU quota. In [48 pairs at one thread of Go execution per server](../bench/results/conflicts42-eks-serial.jsonl),
the separate-root P99 changed by −5.26% between builds.

We then [held the candidate binary fixed](../bench/results/conflicts42-eks-tuning.jsonl)
and alternated GOMAXPROCS 2 and 1 per server. The driver kept 2. We
checked each server's process environment. These 48 pairs measure
scheduling only. The identical hash here and in the baseline control
is intentional.

| Candidate only, 2 → 1 per server | Median ms | Paired time | Wins |
| --- | --- | --- | --- |
| Eight roots, write | 11.70 → 8.72 | −27.56% | 45 |
| Eight roots, mixed | 13.08 → 10.04 | −21.80% | 43 |
| Eight roots, stale P99 | 0.336 → 0.285 | −17.90% | 33 |
| Shared root, stale P99 | 0.386 → 0.403 | −4.85% | 25 |
| Shared root, rebase losers | 50.99 → 53.77 | +4.72% | 9 |

Try this setting for many small processes sharing a CPU quota. Do
not change the default for a single busy server. The worst eight-root
mixed trial increased from 15.89 to 26.39 ms. The multiple-process
tail issue remains open.

### Real object storage

[Cloud rows](../bench/results/conflicts42-cloud.jsonl) record 12 pairs
after one permission check per provider. S3 allowed LIST but could
not confirm that versioning was off. No S3 writes ran. The S3 LIST
median was 670 → 676 ms (+0.82%). Part of the S3 test overlapped a remote
driver upload on the Mac link. Treat LIST as a connectivity check.
BOS confirmed an unversioned test bucket. Use one random prefix per
trial and publish 2,048 directories followed by one small file edit.
No fault injection or multipart upload ran on either provider.

| BOS operation | Before → after ms | Paired time | Wins | GET before → after |
| --- | --- | --- | --- | --- |
| Setup, 8 PUT | 880 → 841 | −1.35% | 8 | 6 → 6 |
| Stale batch | 59.5 → 56 | −7.39% | 9 | 2 → 2 |
| Current receipt | 115 → 117 | +0.93% | 5 | 3 → 3 |
| Older receipt | 186.5 → 190.5 | −0.18% | 6 | 2 → 3 |
| Capture and checkpoint | 626.5 → 641.5 | +2.18% | 4 | 11 → 11 |
| Verify | 389.5 → 388 | +0.01% | 6 | 7 → 7 |
| Restore intact metadata | 589 → 582 | −1.30% | 7 | 11 → 11 |

The meter counts logical store calls, not transport retries. Across
12 trials per build the seven phases used 504 → 516 GET including
60 ranges each, 96 PUT and 72 walks each. Bytes sent were 118,471 →
118,462 and bytes read 665,522 → 675,303. No retry wrote an object.
Totals exclude probes and cleanup. The metered wrapper cannot exercise
same-client BOS coordination. All 24 prefixes were empty after removing
144 objects. No versions or multipart uploads needed removal.

### Linux verification and the 0 versus 100 control

[The workflow](https://github.com/wolvever/packfs/actions/runs/53267387531)
checked merge tree `e16d76a6`, identical to the production candidate.
The runner used Linux 7.0.0-1024-azure, Xeon 6973P-C, 15 GiB,
Go 1.27.0 and GOMAXPROCS 4. All [390 cases](../bench/results/conflicts42-linux-suite.jsonl)
passed in five repetitions of 78 tests, including 15 MinIO tests.
Five old failure controls reproduced the expected faults. MinIO race
tests and the distributed root run passed. The regular Go workflow
also passed. The [two builds](../bench/results/conflicts42-linux-compat.jsonl)
checked 82 revisions and 164 exports. The
[damage runs](../bench/results/conflicts42-linux-damage.jsonl) on six
public fixtures checked 36 exports and 24 interval exports. Damage was
confined to disposable test storage. The [Mac make bench run](../bench/results/conflicts42-mac-bench.txt)
included 100,000 files, a 64 MiB plus 17 byte transfer and 100 concurrent
roots. It was a functional workload run, without a paired baseline.

With 12 pairs per component on this runner, the [MinIO contest](../bench/results/conflicts42-linux-contest.jsonl)
fell from 55.85 to 4.31 ms (−92.15%). Head attempts fell from 384 to
48 across 48 waves per build. The [HTTP handler](../bench/results/conflicts42-linux-http.jsonl)
fell 17.11%. [Stale ZIP](../bench/results/conflicts42-linux-zip.jsonl)
time fell 25.50%, 96.20% and 42.17% for tiny, large and supplied digest.
[Checkpoint verification](../bench/results/conflicts42-linux-hist.jsonl)
fell 46.70% at 1,000 and 48.03% at 10,000 receipts (608.61 → 319.59 ms).
The [shorter full and differential cases](../bench/results/conflicts42-linux-refs.jsonl)
fell 23.27% and 24.30%. [Disk waiters](../bench/results/conflicts42-linux-disk.jsonl),
[stale batches](../bench/results/conflicts42-linux-stale.jsonl) and
[group repair](../bench/results/conflicts42-linux-repair.jsonl)
changed −0.32%, −2.25% and +0.12% respectively.

[Independent processes](../bench/results/conflicts42-linux-nodes.jsonl)
used 24 pairs per cell. Write and mixed times stayed within 5% except
for one server and eight roots (write −5.17%). For 1, 2, 4 and 8
servers the shared-root stale P99 changed −5.77%, +9.48%, +13.22%
and −4.32%. For eight roots the changes were −9.00%, +4.28%, −13.28%
and +12.45%. The untraced stale wave rose 5.48% for one server and
one root and 6.82% for two servers and eight roots. Neither the faster
handler nor the single-process contest predicts all deployment tails.

[The namespace control](../bench/results/conflicts42-linux-idle.jsonl)
uses one candidate, 12 alternating pairs per pinned public tree and
fresh target roots. Compare zero with 100 existing application roots
(649 seed objects). The driver checked isolation. These public repositories have different directory layouts.

| Project | Upload ms, 0 → 100 | Paired time | Verified no change | Verified edit |
| --- | --- | --- | --- | --- |
| is | 12.59 → 12.36 | −0.93% | −1.36% | −7.13% |
| json | 52.27 → 52.40 | +0.59% | −4.26% | −1.66% |
| click | 35.27 → 35.09 | −3.30% | +0.75% | +3.67% |
| icons | 107.55 → 110.61 | +1.62% | −2.69% | +1.04% |
| client-go | 166.52 → 165.81 | +0.11% | +1.42% | −0.04% |
| image | 37.83 → 37.05 | −1.83% | −5.02% | −4.11% |

There was no consistent first-upload penalty in this sample. Other sizes, providers and loads need separate tests.

### Reproduction and further work

Use the [recovery workflow](../.github/workflows/recovery.yml) and
[reliability suite](../bench/reliability.py). The workflow overlays
the same tests on the archived baseline for the component comparison.
Run the MinIO cases only with the pinned local binary in disposable
storage. For two workers follow the private TLS setup in PR 41 below.
Use the same peer test in both builds. Compare per-trial medians of
the nanosecond arrays by pair. Check that stage, put and resolve sum
to each conditional loss. For the disk run, use
[the pod driver](../bench/pod.sh) with 8 processes, 1 then 8 roots
and 24 or 48 pairs. Run all servers and the driver with GOMAXPROCS 2.
On Amazon Linux use Bash TCP readiness checks and SHA-256 comparison
if nc and cmp are absent. For tuning only, start the same candidate
server with alternating GOMAXPROCS 2 and 1. Read the change in
nr_throttled from cpu.stat around the 16 traced waves. The driver
reports −1 if the counter is unavailable.

For the cloud comparison, overlay the current server/cloud_test.go
on both sources. Run TestCloud with PACKFS_TEST_READ_ONLY=1 first.
Use PACKFS_TEST_CHECKPOINT=groups only in a dedicated unversioned
test bucket. The meter excludes cleanup. No customer source,
production bucket, physical power loss or real provider damage was
part of this experiment. The tests do not establish annual durability
of seven nines. Next, separate server scheduling from filesystem time
on dedicated CPUs and repeat the shared-client contest on a native
provider without changing its concrete store type.

## Archive integrity and concurrent publication

**2027-01-02.** [PR 41](https://github.com/wolvever/packfs/pull/41) uses
[1018448](https://github.com/wolvever/packfs/commit/101844854b7253ea841ab37d373b5d2219902fda)
as the baseline. The CLI, wire and disk formats, retention policy and
normal publication steps are unchanged. The main gain is fewer reads
when disk writers lose a race in one process. Automatic backup now
spends more CPU on the independent archive. There is no measurement
of annual durability or evidence of a general 50% speedup.

### Five rounds

| Problem | Change and control | Measured result |
| --- | --- | --- |
| A valid manifest can omit a required dependency | Walk retained receipts, views, pages and recipes in the full and differential ZIPs without a live cache. Omit each type behind a rotated receipt. | All six omissions failed closed. An expired view left only in the base was allowed. |
| A replacement block can preserve IDs, parents and row checks | Compare the entire overlap on head advance. Reject an extension of the old suffix even after an increase in retention. Check the digest of the bytes read again for comparison. | Caught a changed request hash, a revived expired receipt and an archive that changed on its second read. Ordinary retention advances passed. |
| Reading every saved view allocates buffers and copies page descriptors | Reuse buffers up to 256 KiB and share checked descriptors on read-only scans. Keep copies for edits. | Against the first strict implementation, allocated bytes fell 59.8% for both archive types. See the full cost below. |
| Multiple disk writers start from the same head | After a successful publication, skip a head reread only if the winner and the prior receipts rule out the waiting token. A possible retry still checks the live head and view. | Seven forced losers took 0 extra head reads instead of 7. Matching, changed and older requests still took 1 each. |
| A recovery client fails after a partial copy or loses a reply | Restart with a fresh client and transport. Verify all 35 receipts, old bytes, retry identity and a later winning edit on a separate MinIO instance. | [12 runs](../bench/results/reliable41-restart.jsonl) passed. Median cold retry 56.88 ms, including verification 101.72 ms. Both MinIO processes stayed up. |

The [Linux run](https://github.com/wolvever/packfs/actions/runs/53256149060/job/164924384795)
used the tree of [8590c06](https://github.com/wolvever/packfs/commit/8590c066397656e612bc0199650cbbea78278000)
in test merge 364f41f. This was before the final second-read check.
The later change affects automatic backup. The process tests use the
same publication path. [68 named tests](../bench/results/reliable41-linux-suite.jsonl)
ran five times each, including ten isolated MinIO tests. All passed,
as did the MinIO race run. Five negative controls reproduced their
expected symptoms on the older tree. [Compatibility](../bench/results/reliable41-linux-compat.jsonl)
covered 82 revisions and 164 exports in both version directions.
[Damage drills](../bench/results/reliable41-linux-damage.jsonl)
covered six pinned trees, 12 recovered exports and 24 replay exports.
This is fault coverage under controlled conditions. Neither physical
power loss nor a provider outage was tested.

### Cost of validation

Numbers are separate medians and median paired changes. Each component
has 12 alternating pairs of separate processes. Rows include binary
hashes, Go allocation counts, process CPU and peak RSS. The Mac used
macOS 26.5.1 on an M1, 16 GiB, external T7, Go 1.27.0, GOMAXPROCS 8.
CI used Linux 7.0.0-1021-aws, Xeon 6975P-C, 15 GiB, Go 1.27.0 and
GOMAXPROCS 4. Compare each machine only with itself.

| Host and operation | Before → after | Paired time | Allocated bytes | Wins |
| --- | --- | --- | --- | --- |
| Mac, 100 revisions, full ZIP | 0.433 → 3.573 ms | +720.63% | +468.88% | 0/12 |
| Mac, 100 revisions, full + differential | 0.445 → 3.590 ms | +706.47% | +429.23% | 0/12 |
| Mac, seven disk waiters | 80.76 → 76.80 ms | −0.96% | −59.62% | 7/12 |
| Mac, disk contest | 79.10 → 77.73 ms | +0.75% | −32.22% | 6/12 |
| CI, seven disk waiters | 0.602 → 0.513 ms | −13.60% | −65.37% | 12/12 |
| CI, disk contest | 0.611 → 0.581 ms | −3.04% | −31.46% | 11/12 |

The archive test includes opening the ZIPs and the no-change decision.
The earlier shortcut checked only direct references. The full walk is
necessary to detect missing dependencies. It still makes one live head
GET and zero PUTs. It cannot detect a live object overwritten under
the same key when the head stays unchanged. Use a deep check and
restore drill with an independent payload copy. Do not use an
untrusted archive as proof of the latest acknowledged revision.

See [final archive checks](../bench/results/reliable41-mac-final.jsonl),
[disk](../bench/results/reliable41-mac-disk.jsonl), [first walk](../bench/results/reliable41-local-refs.jsonl),
[early disk trials](../bench/results/reliable41-local-disk.jsonl) and
[buffer experiment](../bench/results/reliable41-strict.jsonl). The
last compares two strict variants before the final second-read check.
CI [disk](../bench/results/reliable41-linux-disk.jsonl),
[ZIP](../bench/results/reliable41-linux-refs.jsonl),
[stale](../bench/results/reliable41-linux-stale.jsonl) and
[grouped repair](../bench/results/reliable41-linux-repair.jsonl)
results include 32 reads for checkpoint ranges and 64 for repair in both builds.

### App count and process contention

With [0 versus 100 existing roots](../bench/results/reliable41-linux-idle.csv),
uploading one more project changed by −1.86% for is, +0.34% for json,
−2.13% for click, +0.25% for icons, −0.89% for client-go and +1.29%
for image. These are 12 pairs per project on the same candidate. All
649 objects from the other roots were unchanged. See the [raw trials](../bench/results/reliable41-linux-idle.jsonl)
and [pinned public sources](../bench/journey_sources.py). The input
contains no private apps or user conversations.

Eight clients used one or eight roots and 1, 2, 4 or 8 independent
servers on a shared disk. Each cell below uses 24 pairs per run. EKS
used a separate worker with Linux 6.12, Xeon 8488C, 2 CPUs, 1 GiB, XFS
scratch and GOMAXPROCS 2 in us-west-2. One root produced 35 conflicts
and 10 versions per trial. Eight roots produced zero conflicts and
24 versions. Each trial checked root counts, contents, history and
storage. See [CI](../bench/results/reliable41-linux-nodes.csv),
[EKS](../bench/results/reliable41-eks-nodes.csv) and
[EKS repeat](../bench/results/reliable41-eks-repeat.csv). Raw JSONL
uses the same names as each CSV.

| Processes and roots | Metric | CI | EKS | EKS repeat |
| --- | --- | --- | --- | --- |
| 1 and 1 | Write | −6.52% | +5.33% | −1.53% |
| 4 and 1 | Stale P99 | +20.67% | +5.14% | −0.59% |
| 8 and 1 | Write | +1.72% | 0.00% | +0.54% |
| 8 and 8 | Write | −2.53% | +15.06% | −3.51% |
| 8 and 8 | Stale P99 | +2.08% | +11.75% | +12.77% |

The last regression repeated on EKS. Trial medians rose from 429 to
523 µs and 381 to 568 µs. The median call at P99 spent most of its
time from connection acquisition to first byte. Median reuse was
128/128. This includes scheduling, transport and server time. The
trace cannot assign the difference to one of them. Disk requests
with an absent token and stale parent exit before the new waiter
logic. Keep this case open.

### Caller connection reuse

The [HTTP/1.1 experiment](../server/stale_pool_test.go) used a private
transport and eight clients against one loopback server. It changed
only the per-host idle limit from 2 to 8. It did not alter SDK defaults.
The benchmark checks every 409 and the original two revisions. Version
5 of the process report records the actual stages and connection flag
of the calls at total P99 and maximum. Independent stage percentiles
cannot be added.

[12 Mac pairs](../bench/results/reliable41-pool.jsonl) of 64 waves
gave 818 → 433 µs per eight requests (−45.71%, 12 wins) and median
per-run P99 of 1.43 → 0.86 ms (−27.43%, 8 wins). Median reuse rose
from 265 to 512 of 512. Allocated bytes fell 50.31%, allocations
22.98%, user CPU 47.47%, system CPU 35.02% and peak RSS 1.43%.
There is a cost of up to six more idle sockets per host. The slowest
tuned P99 reached 6.56 ms. An earlier 128-wave series exhausted local
TCP ports after [20 pairs](../bench/results/reliable41-pool-first.jsonl).
One retry failed at connect too. Both failed trials had no complete
timing. Let sockets expire before the shorter run. No OS limits changed.

### Cross-host conflict cost

Two EKS workers used separate HTTP servers, caches and SDK clients.
Both accessed one disposable TLS MinIO instance on the first worker.
Each trial used a new prefix. In eight rounds, both workers changed
the same path on separate roots, then proposed different edits on a
shared parent. The losing worker rebased once. Both retried the winning
request. Fresh servers verified all 32 revisions and rejected lookups
from another root. Each client finished a pinned download after later
writes. The small file may already have been buffered.

The [first 24 pairs](../bench/results/reliable41-eks-peer.jsonl)
showed +5.06% for shared successes and +19.24% for conflicts.
The [instrumented run](../bench/results/reliable41-eks-cas.jsonl)
counted attempts to write the final head. It added an explicit stale
request after each rebase. Shared successes changed by +0.25%, but
conflicts that reached the conditional write took 28.71% longer.
The table shows an independent [final 24 pairs](../bench/results/reliable41-eks-final.jsonl)
with the same counters. Each pair compares the medians of calls in
each trial across both workers, with no pooling across trials.

| Operation | Calls before / after | Median ms before → after | Paired time | Wins |
| --- | --- | --- | --- | --- |
| Shared root, successful edit | 384 / 384 | 12.46 → 12.48 | +0.43% | 10 |
| Separate roots | 384 / 384 | 12.20 → 11.80 | −1.15% | 14 |
| Retry of the winning edit | 384 / 384 | 1.48 → 1.43 | +0.21% | 12 |
| Known stale request | 384 / 384 | 0.92 → 0.94 | +2.32% | 8 |
| Lost before the final head PUT | 97 / 99 | 1.15 → 1.22 | +7.72% | 9 |
| Lost at the conditional head PUT | 95 / 93 | 31.76 → 37.65 | +12.87% | 10 |

The classifications apply to the final head write. Earlier staging or
reservation is possible. The conditional loss includes object writes,
the failed publication and retry resolution. The new disk-only waiter
path cannot bypass a remote receipt check. The extra time remains
unexplained. The group sizes depend on who won the race. Follow up
with per-object spans and record which worker reached the store first.
Across the three series, both builds together confirmed 4,608 revisions
and checked 2,304 retries. No retry produced a duplicate revision.

### Cloud checks without fault injection

Use [TestCloud](../server/cloud_test.go) with
`PACKFS_TEST_CHECKPOINT=groups` only in an approved, unversioned
BOS test bucket. The input contains 2,048 directories and one edit.
The last two phases inspected intact data and issued no PUTs. Measured
calls and median bytes exclude transport overhead and provider retries.

| BOS, final 12 pairs | GETs in each build | Median read bytes in each | Before → after | Paired time | Wins |
| --- | --- | --- | --- | --- | --- |
| Setup | 6 | 4,038 | 842 → 850 ms | +0.07% | 6 |
| Stale batch | 2 | 1,540 | 56 → 56.5 ms | −3.43% | 7 |
| Backup and checkpoint | 11 | 17,675.5 | 551 → 561 ms | +2.20% | 5 |
| Deep check | 7 | 9,911 | 388 → 382 ms | −1.91% | 7 |
| Intact restore | 11 | 19,256 | 580 → 567 ms | −3.18% | 8 |

The [first run](../bench/results/reliable41-cloud.jsonl) showed a
+5.26% stale batch difference. It was +2.88% on
[repeat](../bench/results/reliable41-cloud-repeat.jsonl) and changed
sign in the [final run](../bench/results/reliable41-cloud-final.jsonl).
All 72 BOS prefixes were empty after removing 432 objects. No multipart
uploads were necessary. S3 could not confirm disabled versioning.
Only LIST and version status ran with `PACKFS_TEST_READ_ONLY=1`.
Final LIST medians were 668 → 677 ms (+0.90%, 3/12 wins).
S3 upload, publication and recovery times are unavailable.

### Reproduce and follow up

Use the [workflow](../.github/workflows/recovery.yml) to pin the
baseline, overlay the same component benchmarks and alternate builds.
The Mac used ten iterations per archive sample and twelve per disk
sample. For the socket test, run one subbenchmark per process with
`PACKFS_BENCH_POOL=1`, `-benchtime=64x` and alternate the order.
Run the [process driver](../bench/pod.sh) with the pinned is fixture
on an empty disk. On Amazon Linux, use Bash TCP readiness checks and
compare SHA-256 hashes if nc and cmp are absent.

For the two-worker test, use separate hosts, an empty dedicated MinIO
bucket, TLS on a private IP at port 9443 and a trusted local CA. Pass
the same fresh 32-character lowercase hex `PACKFS_PEER_RUN` to both
workers. Set `PACKFS_PEER` to 0 or 1. Use a disposable bucket named
`packfs-` followed by 32 random hex characters and ephemeral test
keys of 20 and 40 random hex characters. Set the usual PackFS endpoint,
bucket and credential variables privately. Overlay the same
[peer test](../server/peer_test.go) on both builds. Run
`go test -count=1 -v -run '^TestMinIOPeer$' ./server` simultaneously
on both workers for each build. Delete the isolated stores after
verification. Never use a production bucket for this test.

Next, isolate the time before the first response byte on eight busy
servers and the conditional PUT tail across hosts. Profile archive
decoding at longer retention periods. Keep the ability to reject
incomplete archives, including after client restart.

## Grouped recovery and independent replicas on EKS

**2027-01-02.** [PR 40](https://github.com/wolvever/packfs/pull/40) compares
[545efd3](https://github.com/wolvever/packfs/commit/545efd3e37107beadb09368f92ed6a8c6e9fb934)
with [ca23f7d](https://github.com/wolvever/packfs/commit/ca23f7d4bfbbd0a57ff7b5f1dca670d5f10eb77f).
There is no change to the CLI, API, storage format or retention rules.
The checkpoint change saved the most page reads. Successful concurrent writes did not improve consistently.
The results below keep each host separate. Changes are medians of
paired time ratios minus one. Negative values mean less time.
Use the linked CSV files for separate medians, ranges, P95 and wins.

### Five changes and their checks

| Case | Failure or cost on the previous build | Result |
| --- | --- | --- |
| Two writers retry the same request | A lost conditional write could return success after the winning view disappeared, even with a warm cache | Check the current view cold on a matching receipt after the conflict. This path can add one GET. |
| A staged stream ends in error | An explicit unexpected EOF at the expected size or a failed close could pass verification | Reject the final read error and close errors for joined blobs and chunk packs before publication. |
| Independent backups | Rotation could accept a missing recent view or an immutable member repeated across the full and differential ZIPs | Check direct references and duplicates in memory. Follow indirect references in a separate restore drill. |
| Stale batches | Loading a view and hashing a batch did work for a base that could never commit | Reject only if the checked head rules out retry. Keep request matching and content digest checks. |
| Cold checkpoint verification | Range reads and full digest reads fetched some bytes twice | Read and hash the group once, then decode the frames. Test gaps, eviction, cancellation, worker bounds and close failures. |

The last change uses a private 8 MiB cache for groups up to 1 MiB per
cold scan, plus active buffers. Oversized groups use range reads and a
streaming digest check. Repair retains the separate final scan. There
are no new stored objects or checks on unrelated roots.

[Linux CI](https://github.com/wolvever/packfs/actions/runs/53241390968/job/164877260603)
used the same tree as ca23f7d in test merge 578fe3f. Go 1.27.0,
GOMAXPROCS 4, AMD EPYC 9V45, 15 GiB and Linux 7.0.0-1024-azure.
[The suite](../bench/reliability.py) ran 63 top-level tests five times
each, including nine loopback MinIO cases. All 315 passed. Missing
names, skips and unexpected failures fail the run. Five older negative
controls on PR 34 reproduced their specific symptoms. See the
[run record](../bench/results/drills40-linux-suite.jsonl).
The MinIO race run passed. The new retention test advances the primary
past a lagging replica, injects a lost reply during restore, removes a
second payload and checks that retry restores B and C without reviving A.
These tests cannot establish 99.99999% durability.

### Component benchmarks

Twelve alternating pairs per host. Simulated storage adds 2 ms per
page read across 32 groups. The repair input is intact. Both checks
read the stored bytes and verify digests. These times exclude cloud
transport. All six rows improved in 12 of 12 pairs.

| Host | Operation | Before | After | Paired time | Reads | Allocated bytes |
| --- | --- | --- | --- | --- | --- | --- |
| CI | Stale batch | 6.16 µs | 2.77 µs | −54.98% | See BOS | −58.09% |
| CI | Checkpoint | 27.96 ms | 15.18 ms | −45.69% | 72 → 32 | −24.57% |
| CI | Repair | 41.25 ms | 28.47 ms | −30.97% | 104 → 64 | −1.87% |
| EKS A | Stale batch | 9.22 µs | 3.91 µs | −57.13% | See BOS | −58.06% |
| EKS A | Checkpoint | 29.10 ms | 16.03 ms | −44.94% | 72 → 32 | −5.98% |
| EKS A | Repair | 42.64 ms | 29.61 ms | −30.27% | 104 → 64 | −1.80% |

Stale batches fell from 34 to 12 allocations. Stale single-file writes
changed less. Cold and warm times changed by −2.27% and −7.72% on CI,
and −2.81% and −6.25% on EKS A. See the
[CI conflicts](../bench/results/drills40-linux-stale.jsonl),
[CI checks](../bench/results/drills40-linux-repair.jsonl),
[EKS conflicts](../bench/results/drills40-eks-stale.jsonl) and
[EKS checks](../bench/results/drills40-eks-repair.jsonl).

### Eight clients on one or eight roots

Each trial starts independent server processes with one shared local
directory, fresh state and eight clients. Each worker has its own disk.
No live multi-node filesystem was shared across pods. Each case uses
24 alternating pairs. Each trial records 128 traced HTTP 409 responses.
P95 and P99 are ranks 122 and 127 within a trial. Pair those ranks
before taking the median. Ratios of separate medians can differ in sign.
The 768 trials include 98,304 traced responses.

| Host | Processes | Roots | Write | Mixed | Stale P95 | Stale P99 |
| --- | --- | --- | --- | --- | --- | --- |
| CI | 4 | 1 | −6.11% | −6.62% | −9.77% | −9.03% |
| CI | 4 | 8 | −5.16% | +5.64% | +6.08% | −4.17% |
| CI | 8 | 1 | −2.75% | +0.80% | −4.88% | −8.23% |
| CI | 8 | 8 | +2.35% | +3.15% | −3.73% | −18.55% |
| EKS A | 4 | 1 | +1.62% | +1.62% | −9.89% | −8.56% |
| EKS A | 8 | 1 | −2.43% | +1.56% | −9.70% | −12.23% |
| EKS A | 4 | 8 | +3.32% | +1.30% | −1.02% | +8.76% |
| EKS A | 8 | 8 | +0.87% | −6.61% | −12.72% | −23.50% |
| EKS B | 4 | 1 | +0.06% | −2.20% | −13.04% | −16.77% |
| EKS B | 8 | 1 | −1.37% | −1.00% | −0.68% | −8.29% |
| EKS B | 4 | 8 | −1.46% | −1.40% | −4.62% | −3.73% |
| EKS B | 8 | 8 | +4.03% | −2.57% | −0.24% | +3.76% |

Eight processes writing eight roots were slightly slower on all three
hosts. The four-process P99 increase on EKS A did not repeat on B.
CI also showed +13.04% for mixed work and +5.49% for retries with
two processes on one root, and +5.39% for eight-process cold reads.
The next section covers two repeats. For eight processes on one root,
CI median summed final RSS was 127.5 → 127.1 MiB. Median summed CPU
time was unchanged at the sample resolution (0.00 s user, 0.02 s
system). This is an end sample. See [CI](../bench/results/drills40-linux-nodes.csv),
[worker A](../bench/results/drills40-eks-nodes.csv) and
[worker B](../bench/results/drills40-eks2-nodes.csv).
The adjacent JSONL files hold the raw records.

### Two independent Linux repeats

[CI B](https://github.com/wolvever/packfs/actions/runs/53243430640/job/164883780765)
used an AMD EPYC 9V74 on Linux 7.0.0-1024-azure, test merge 381776d.
[CI C](https://github.com/wolvever/packfs/actions/runs/53243940018/job/164885403075)
used an Intel Xeon 6975P-C on Linux 7.0.0-1021-aws, test merge 2d40bbd.
Both used 15 GiB RAM, Go 1.27.0, GOMAXPROCS 4, the same production
code and 24 pairs per process case. See [B](../bench/results/drills40-again-nodes.csv)
and [C](../bench/results/drills40-repeat-nodes.csv). Each repeat
includes the same component tests, 315 suite passes, 82 mixed-version
revisions, 60 damage drill exports and the six 0/100 comparisons.

| Operation | First CI | CI B | CI C |
| --- | --- | --- | --- |
| Stale batch | −54.98% | −55.63% | −57.82% |
| Checkpoint | −45.69% | −45.38% | −45.45% |
| Intact repair | −30.97% | −30.74% | −30.96% |
| One process, one root, write | −4.17% | +8.41% | +5.73% |
| Two processes, one root, mixed | +13.04% | +2.95% | +3.41% |
| Four processes, eight roots, stale P95 | +6.08% | +6.14% | −0.99% |
| Eight processes, one root, write | −2.75% | +1.05% | −0.42% |
| Eight processes, one root, stale P99 | −8.23% | +5.25% | +11.72% |
| Eight processes, eight roots, write | +2.35% | −0.89% | −0.21% |

Page reads repeated exactly. No initial upload median in the 0/100
comparison changed by more than 4%. The two-process slowdown was
smaller on both repeats. The single-process write slowdown on B
appeared in both orders. C recorded +10.99% with the baseline first
and −3.08% with it second. C also recorded +12.95% on single-process
cold reads and +8.85% for eight processes mixing work on eight roots.
Treat these as unresolved performance risks.

The eight-process, one-root stale P99 improved in only 7/24 and 11/24
pairs on B and C. On C the change was +18.30% with the baseline first
and −16.04% with it second. On B both orders were slower. The P99
from first response byte to completion rose 7.19% and 8.60% on B and
C. The P99 for acquiring a connection moved in opposite directions.
These ranks can refer to different calls. Adding the ranks cannot
explain total time. Trace the slowest individual calls before changing
the lock or retry protocol.

### Cross-worker restore and root isolation

Two temporary non-root Jobs ran on separate us-west-2 workers. Each
used Alpine 3.22.8, XFS emptyDir, a two CPU limit, GOMAXPROCS 2 and
1 GiB memory. Both recorded CPU throttling and zero OOM kills. The
pods had no service account token, cloud keys or external service.
See [host, fixture, binary and recovery records](../bench/results/drills40-eks-run.json)
and [focused checks](../bench/results/drills40-eks-verified.json).

Worker A took a full backup at revision 20 and a differential at 40.
The input was three TypeScript files from the pinned is fixture and
one generated edit per revision. An offline transfer to worker B
included only payloads, both archives, IDs and a checksum list.
B verified the bundle before and after metadata recovery, ran a deep
check, compared ordered history and downloaded all 40 revisions.
All expected files matched in four runs, old to new, new to old and
twice new to new. The client stayed at the old version. These 160
checks exercise manual recovery. They do not measure replication lag.
An initial harness parsed one ID from a single-line list. All four
runs used the corrected parser.

[CI compatibility](../bench/results/drills40-linux-compat.jsonl)
covered 82 revisions and 164 exports. [Damage drills](../bench/results/drills40-linux-damage.jsonl)
covered six pinned source trees with 36 initial exports and 24
additional exports from recovered intervals. [Upload comparisons](../bench/results/drills40-linux-idle.csv)
use only the candidate and 12 pairs per fixture. The cost of adding
one app to 100 existing apps versus none changed by −0.31% for is,
+0.41% for json, −0.09% for click, +0.33% for icons, +1.24% for
client-go and −3.14% for image. All 649 seed objects were unchanged.
The request-count test passed 12 times on CI and EKS A. The fixtures
and synthetic edits contain no private application data.

### Non-destructive cloud work

A Mac (M1, eight cores, 16 GiB, macOS 26.5.1, GOMAXPROCS 8) ran
12 alternating pairs per provider. The host also reported compiler
activity in all 213 load samples. Treat the times as observations on
a busy host. Use the request and byte counts for the comparison.
The [BOS trial](../server/cloud_test.go) creates 2,048 directories,
confirms shared frames and commits one file. It then rejects a stale
batch, saves metadata, checks content against the checkpoint and runs
restore on intact data. Neither verification stage writes. GET includes
range requests. Counters measure store calls and bytes read by PackFS.
They exclude the provider's internal retries and transport overhead.

| BOS phase | GET before → after | Median read bytes | Median ms | Paired time | Wins |
| --- | --- | --- | --- | --- | --- |
| Setup | 6 → 6 | 4,038 → 4,038 | 945.5 → 855.5 | −1.19% | 6/12 |
| Stale batch | 3 → 2 | 2,135.5 → 1,540 | 112.5 → 60.5 | −49.61% | 12/12 |
| Snapshot | 11 → 11 | 17,677 → 17,675 | 602.5 → 576 | −5.55% | 8/12 |
| Deep check | 11 → 7 | 17,126 → 9,910 | 514 → 393.5 | −23.15% | 12/12 |
| Intact restore | 15 → 11 | 26,471 → 19,254 | 711 → 591.5 | −16.30% | 12/12 |

Setup used eight PUT calls in both builds. Each check and intact restore
removed four range GETs. The prefix listing counts stayed at one and
two respectively. All 24 [BOS prefixes](../bench/results/drills40-cloud-bos.jsonl)
were empty after cleanup of 144 objects. No multipart uploads were
needed. [S3](../bench/results/drills40-cloud-s3.jsonl) could list an
unused prefix but could not confirm disabled versioning. Only LIST
and version status checks ran. LIST medians were 697.5 and 684.5 ms,
paired +0.82%, 5/12 wins. No S3 write or restore result is available.

### Reproduce

Use [the workflow](../.github/workflows/recovery.yml) for build commands,
the pinned MinIO binary, fixtures, paired runs and raw output.
Run `python3 bench/reliability.py` and then set `PACKFS_TEST_MINIO` to a
trusted absolute path for `python3 bench/reliability.py --suite minio`.
The second command starts isolated loopback stores. On the busy Mac,
early attempts hit startup and bucket creation timeouts. One 45-test
run passed 42. A second suite attempt failed without per-test counts.
Another run passed 41 of 45. All four failures occurred in CreateBucket.
The runner now reports per-test counts without provider messages.
With longer request timeouts, 40 of 45 passed. All five remaining
failures were CreateBucket calls returning XMinioServerNotInitialized
after the HTTP health probe succeeded. The loopback test now requires
a successful read-only ListBuckets before the first write. It allows
two minutes for startup and 30 seconds per request. Production timeouts
and failure handling are unchanged.
A further subtest removes only a history block after 35 publications
and checks both restore and rotation against the incomplete ZIP.

For EKS use two private scratch directories on separate workers. Cross-build
static linux/amd64 binaries with `CGO_ENABLED=0`, `-trimpath` and
`-ldflags="-w -s"`. Check their SHA-256 hashes on both workers. Put
the baseline CLI, both servers, the candidate server test binary and
the verified is source under `/work` as `packfs0`, `packfsd0`,
`packfsd1`, `server1` and `fixture/`. Run
[`sh pod.sh 8 1 24`](../bench/pod.sh) there, changing the first two
arguments for each process and root count. Within each pair, alternate
the first server from 0 to 1. For [restore](../bench/pod_recovery.sh)
set `server` and `client` to absolute binary paths. Run the script with
`primary` in an empty directory, transfer only the contents of
`bundle/` to another empty directory, then run it there with `target`.
Both Jobs and their pods were removed.

Use `PACKFS_TEST_CHECKPOINT=groups` with TestCloud only on an approved
unversioned test bucket. Use `PACKFS_TEST_READ_ONLY=1` for LIST only.
For comparison, overlay just the new cloud test file on 545efd3. Retain
only phase counters and hashes. All raw trials include the slow runs.

## Shared disk writers, stale requests and replica repair

**2027-01-02.** [PR 39](https://github.com/wolvever/packfs/pull/39) compares
[main after PR 38](https://github.com/wolvever/packfs/commit/fdae2dc2d89863a6d90e4d3d2b2faa95eb5569cd)
with [1dd21f1](https://github.com/wolvever/packfs/commit/1dd21f1f309c7b09ebafbf9f31f528596744b718).
The HTTP API, CLI, storage format, syncs and retention policy stay the same.
The changes require no new objects or background service. They do not
enable automatic replication. Negative time changes mean lower latency.
Each comparison uses 12 alternating pairs unless stated. The tables
give the median in each build and the median of the paired changes.
Nearest-rank P95 equals the maximum with 12 observations.

### Longer run on a fourth Linux host

[Run D](https://github.com/wolvever/packfs/actions/runs/53234741287/job/164855917259)
used a Xeon 6975P-C, 15 GiB RAM, Go 1.27.0, GOMAXPROCS 4 and
Linux 7.0.0-1021-aws. The test merge 9384ca5 had the same tree
as 6d017ce. It used the same production code as 1dd21f1.
The [process driver](../bench/parallel.py) ran 24 alternating pairs
per case. P95 is the second largest of 24 times. For stale edits,
compute P95 within each trial first (rank 122 of 128 HTTP 409 calls).
The [384 trials](../bench/results/replica39-linux4-nodes.jsonl)
include 49,152 traced conflicts. See the [full table](../bench/results/replica39-linux4-nodes.csv).

| Processes | Roots | Operation | Baseline ms | Candidate ms | Paired time | Wins |
| --- | --- | --- | --- | --- | --- | --- |
| 4 | 1 | Write | 2.291 | 1.786 | −12.25% | 14/24 |
| 4 | 1 | Stale P95 | 0.356 | 0.402 | +14.16% | 9/24 |
| 8 | 1 | Write | 2.574 | 1.920 | −28.09% | 21/24 |
| 8 | 1 | Retry | 19.915 | 17.461 | −11.59% | 22/24 |
| 8 | 1 | Stale P95 | 0.479 | 0.468 | +1.74% | 11/24 |
| 8 | 8 | Write | 3.768 | 3.897 | +2.97% | 9/24 |
| 8 | 8 | Stale P95 | 0.414 | 0.400 | −1.38% | 13/24 |

Eight processes on one root reduced write P95 from 3.631 to 2.600 ms
and retry P95 from 24.273 to 18.359 ms. Median summed RSS at the
end of each trial was 128.1 → 127.7 MiB. Median user time stayed at
0.02 s. With eight roots, the write slowdown persisted in both orders.
Four processes on one root increased stale P95 in both orders.
Connection acquisition P95 fell 2.51%. After acquisition, P95 to
first byte rose 7.24% and P95 through error decoding rose 16.41%.
These intervals include client work. The same four-process stale P95
fell on A, B and C. The cause remains open.

With [100 idle neighbors](../bench/results/replica39-linux4-idle.jsonl)
versus zero, first upload took between 1.31% less and 0.62% more
across six public fixtures (12 pairs each). All 649 existing objects
remained intact. [Cross-version restore](../bench/results/replica39-linux4-compat.jsonl)
and [fault drills](../bench/results/replica39-linux4-damage.jsonl) passed.

In separate 12-pair component runs on D, [lock contention](../bench/results/replica39-linux4-lock.jsonl)
took 51.67% less time. [Stale edits](../bench/results/replica39-linux4-stale.jsonl)
took 22.14% less time cold and 14.62% less warm. [Repair](../bench/results/replica39-linux4-repair.jsonl)
took 50.21% less time with 32 groups. Page reads increased from 72
to 104 and allocated bytes rose 2.47%. The same tests on the Mac
with the final code reduced [lock time](../bench/results/replica39-mac-lock.jsonl)
by 71.14%, [cold and warm stale times](../bench/results/replica39-mac-stale.jsonl)
by 23.26% and 15.46%, and [repair time](../bench/results/replica39-mac-repair.jsonl)
by 52.22%. Allocated bytes per repair on the Mac rose 18.50%.
Keep these hosts separate. Raw peak RSS for the component runs
uses KiB on Linux and bytes on macOS.

A [four-process repeat on the Mac](../bench/results/replica39-mac-interrupted.jsonl)
stopped after nine pairs when another build overlapped. Exclude it
from the comparisons. For the 24-pair Linux run use the reproduction
steps below with `--pairs 24` on the process driver.

### Five rounds

1. **Contention across processes.** A losing writer had to wait for
   an exclusive lock to report a stale head. A held shared lock made it
   time out. [Compare the digest under a shared lock](../internal/store/store.go)
   after losing the first exclusive attempt. If the condition still
   holds, release the shared lock and recheck under an exclusive lock.
   Keep the last check before rename. This does not guarantee fairness
   under sustained load.
2. **Stale edits.** A fresh token and stale base used to require a
   [current view](../internal/tree/tree.go) before reporting a conflict.
   Rule out retries using recent receipts and the token prefixes of all
   retained blocks. A prefix hit still checks the full receipt, hash and
   current view. A 409 can now precede diagnosis of a damaged current
   view. The server still reads the authoritative head and checks the
   request body. A remote speculative GET of the old base can still run.
3. **Repair under faults.** The old repair accepted both a rewritten
   view and a different valid head. Use the [cold checkpoint scan](../internal/tree/maintenance.go)
   to compare the restored records with the manifest before creating a
   missing head. Bind an existing head to its initial digest through the
   last read. Writers and collection must still stop during repair.
4. **Repair cost.** Full group hashes cover gaps between frames but cost
   extra reads. The old serial preflight timed out when one request
   stalled and a sibling could report an error. [Overlap up to six remote
   probes](../internal/tree/backup.go), cancel on error, then join all
   workers before any create. Keep disk directory syncs serial.
5. **Backup changes during a read.** The old checkpoint path accepted
   a different valid head supplied by the second read of a ZIP member.
   [Verify the exact bytes being decoded](../internal/tree/automatic.go)
   in both restore and rotation. This adds one local SHA-256 of the
   archived head. Keep the previous command diagnostic for an existing
   object that differs from the backup.

### Independent replica and failure drills

The [replica drill](../internal/tree/minio_replica_test.go) starts two
loopback MinIO processes with separate identities, directories and buckets.
They share one machine and SSD. The fixture explicitly copies the payloads
and stores a full ZIP and a differential in the second bucket. It retains
trusted archive digests separately. It deletes every object in the primary
root and verifies the empty listing. It reads the two archives back from
the replica, restores both payloads and checks both receipts.

| Fault | Required outcome | Result |
| --- | --- | --- |
| The primary acknowledged a change but replication lagged | Refuse to publish while a payload is missing | No head on the incomplete replica |
| Lost reply after the replacement view reached MinIO | Keep the partial root unpublished | Retry recovered both revisions and tokens |
| Equal-length, valid ZIP substituted for an older file | Full content verification must fail | Metadata alone passed. Full verification failed until repair from the replica |
| A valid older head replaced the recovered one | Detect rollback with independent evidence | Both the pinned checkpoint and reopening the archives rejected it |
| [Changed view or rollback during repair](../internal/tree/minio_publish_test.go) | No successful repair | Changed view blocked head creation. Rollback caused a conflict without overwriting the other head |
| Archive bytes changed after member verification | Reject the second head | Checkpoint failed before accepting a changed receipt |
| One remote check stalls and another fails | Wait for cancellation before creating anything | No writes and no active reader on return |

Keep the target offline through a successful full content check. The
window between primary acknowledgment and verified replication remains
at risk. No scan excludes replacement after the last read. No real power
cuts or destructive cloud tests. These trials cannot establish 99.99999%
annual durability or availability.

### Live cloud tests

Each BOS trial used a new prefix in Beijing. The [checkpoint driver](../server/cloud_test.go)
makes eight 4 KiB replacements on one root. It opens a full snapshot,
checks metadata, verifies each payload, rejects a stale base and runs
repair against the complete store. This tests verification without any
missing objects. Neither stale rejection nor repair wrote an object.
The [parallel workload](../server/distributed_test.go) uses two server
instances in one process and two roots. It includes history, retries
and checking content. S3 in us-west-2 allowed read-only LIST probes.
Version status was unconfirmed. No writes were attempted there.

| Operation | Baseline ms | Candidate ms | Paired time | Wins | GET before → after | PUT before → after |
| --- | --- | --- | --- | --- | --- | --- |
| BOS writes | 2217.0 | 2295.0 | +3.41% | 4/12 | 22 → 22 | 33 → 33 |
| BOS backup and open | 1103.5 | 1172.5 | +6.21% | 4/12 | 19 → 19 | 0 → 0 |
| BOS metadata check | 649.5 | 682.0 | +3.19% | 3/12 | 18 → 18 | 0 → 0 |
| BOS check with content | 1127.0 | 1086.5 | −2.88% | 8/12 | 26 → 26 | 0 → 0 |
| BOS stale edit | 100.5 | 48.5 | −51.53% | 12/12 | 3 → 2 | 0 → 0 |
| BOS repair on intact data | 1946.0 | 1007.5 | −47.37% | 12/12 | 35 → 35 | 0 → 0 |
| BOS parallel clients | 1830.0 | 1842.5 | +0.87% | 6/12 | 40 → 40 | 26 → 26 |
| S3 empty LIST | 678.0 | 678.5 | +0.07% | 5/12 | 0 → 0 | 0 → 0 |

In this first series BOS cleanup removed 1,080 objects across 48 prefixes and verified each
prefix empty. The timed phases counted 5,508 store calls and
3,774,909 body bytes. Counts exclude probes, protocol overhead, cleanup
and provider retries. Each walk can contain multiple requests. No
multipart uploads. Pair zero is a read-only probe. See the raw
[BOS](../bench/results/replica39-bos.jsonl), [parallel](../bench/results/replica39-parallel.jsonl)
and [S3](../bench/results/replica39-s3.jsonl) results.

The first backup time increased by more than 5%. A [second 12-pair
run](../bench/results/replica39-repeat.jsonl) used the same binaries
and new prefixes. Keep the trials separate.

| BOS repeat | Baseline ms | Candidate ms | Paired time | Wins |
| --- | --- | --- | --- | --- |
| Eight writes | 2222.0 | 2244.5 | +2.28% | 4/12 |
| Backup and open | 1128.5 | 1150.5 | +1.63% | 4/12 |
| Metadata check | 652.5 | 678.5 | +4.78% | 2/12 |
| Check with contents | 1111.5 | 1128.5 | −0.27% | 7/12 |
| Stale edit | 104.0 | 49.0 | −52.71% | 12/12 |
| Repair on intact data | 1866.5 | 1027.0 | −46.71% | 12/12 |

Across both runs and the parallel test, cleanup removed 1,680 objects
from 72 distinct prefixes. Every final listing was empty. No request
count changed on the repeated workload relative to the first run.

Runners A, B and C used Go 1.27.0, Linux 7.0.0-1024-azure,
GOMAXPROCS 4 and 15 GiB RAM. The server revision is the GitHub test
merge. Each raw row also records executable and input hashes. Compare
only within a runner.

| Run | CPU | Tested tree | Raw data |
| --- | --- | --- | --- |
| [A](https://github.com/wolvever/packfs/actions/runs/53231710247/job/164846094887) | AMD EPYC 9V74 | 704b6e9 | [Processes](../bench/results/replica39-linux1-nodes.jsonl), [failed drill](../bench/results/replica39-linux1-failed.jsonl) |
| [B](https://github.com/wolvever/packfs/actions/runs/53231812986/job/164846419370) | AMD EPYC 9V74 | 1dd21f1 | [Processes](../bench/results/replica39-linux2-nodes.jsonl), [population](../bench/results/replica39-linux2-idle.jsonl) |
| [C](https://github.com/wolvever/packfs/actions/runs/53232569337/job/164848836627) | Intel Xeon Platinum 8573C | fe94d5a | [Processes](../bench/results/replica39-linux3-nodes.jsonl), [population](../bench/results/replica39-linux3-idle.jsonl) |

A completed the process and compatibility tests but failed a subsequent
repair drill. Its new error message broke the CLI check for a conflicting
view. B restored the original diagnostic and kept stream close errors
separate. C added documentation only. B and C each passed the 24
combinations of 1, 2, 4 and 8 servers with 1, 5, 10, 25, 50 and
100 projects. Each restored 82 revisions with both builds and verified
164 ZIP exports. The separate fault and replay drivers checked 60 more
exports per runner. See [compatibility](../bench/results/replica39-linux3-compat.jsonl)
and [faults](../bench/results/replica39-linux3-damage.jsonl).

### Independent services on shared Linux disk

Eight clients use one shared root or eight different roots. The
[driver](../server/process_test.go) checks 35 conflicts on the shared
root and zero across distinct roots. Only disjoint edits retry on a new
base. These are independent processes on one host.

| Runner | Workload | Baseline ms | Candidate ms | Paired time | Wins |
| --- | --- | --- | --- | --- | --- |
| A | 2 processes, 8 roots, stale wave | 0.974 | 0.83 | −7.88% | 7/12 |
| A | 2 processes, 8 roots, stale P95 | 0.719 | 0.713 | −5.62% | 7/12 |
| A | 8 processes, 1 root, write | 13.704 | 7.19 | −30.37% | 8/12 |
| A | 8 processes, 1 root, retry | 33.083 | 30.966 | −14.67% | 7/12 |
| B | 2 processes, 8 roots, stale wave | 0.991 | 0.789 | −15.91% | 8/12 |
| B | 2 processes, 8 roots, stale P95 | 0.721 | 0.735 | −0.07% | 6/12 |
| B | 8 processes, 1 root, write | 4.907 | 3.456 | −17.08% | 9/12 |
| B | 8 processes, 1 root, retry | 30.003 | 27.413 | −6.32% | 7/12 |
| C | 2 processes, 8 roots, stale wave | 0.858 | 0.796 | +3.58% | 5/12 |
| C | 2 processes, 8 roots, stale P95 | 0.679 | 0.681 | +0.80% | 6/12 |
| C | 8 processes, 1 root, write | 3.985 | 3.359 | −14.10% | 9/12 |
| C | 8 processes, 1 root, retry | 28.541 | 26.076 | −6.09% | 9/12 |

The original stale wave sends eight requests without tracing. Each
trial then traces 16 more waves, requiring 128 HTTP 409 responses.
Compute percentiles within each trial before pairing. Acquisition
includes client preparation and waiting for a connection. First byte
after acquisition includes the request and server work. Stale P95
covers the whole SDK call through decoding the error. Percentiles
from different phases cannot be added.

| Runner | Processes | Roots | Write | Mixed | Retry | First stale wave | Acquire P95 | First byte after acquire P95 | Stale P95 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| A | 1 | 1 | +18.04% | −6.77% | −10.89% | −3.78% | +1.78% | −2.62% | +3.30% |
| A | 1 | 8 | +3.99% | −1.36% | N/A | +0.56% | +0.41% | +5.11% | +2.96% |
| A | 2 | 1 | +31.59% | +10.37% | +4.12% | −3.87% | +2.86% | −2.43% | +0.55% |
| A | 2 | 8 | +0.52% | +0.09% | N/A | −7.88% | +1.77% | +4.27% | −5.62% |
| A | 4 | 1 | −0.81% | +4.17% | +0.27% | +13.00% | −21.27% | −4.20% | −3.09% |
| A | 4 | 8 | +54.97% | +0.68% | N/A | +7.89% | −28.60% | +14.61% | +11.65% |
| A | 8 | 1 | −30.37% | −3.13% | −14.67% | −19.32% | −29.13% | −14.25% | −4.86% |
| A | 8 | 8 | +8.91% | +0.98% | N/A | +6.55% | +7.08% | +1.94% | +1.81% |
| B | 1 | 1 | −14.77% | +1.70% | +4.49% | +9.21% | −4.03% | −1.79% | +0.13% |
| B | 1 | 8 | −19.26% | +7.17% | N/A | +5.58% | −0.11% | −4.26% | −0.43% |
| B | 2 | 1 | −5.43% | −0.88% | −12.94% | +6.54% | −7.04% | −3.44% | +1.26% |
| B | 2 | 8 | +10.98% | −5.69% | N/A | −15.91% | −5.31% | −2.05% | −0.07% |
| B | 4 | 1 | −0.39% | +4.32% | +51.96% | −4.06% | −13.53% | −6.20% | −6.51% |
| B | 4 | 8 | −3.38% | +3.79% | N/A | +43.51% | −44.22% | −2.53% | −10.46% |
| B | 8 | 1 | −17.08% | −1.64% | −6.32% | −2.96% | −22.15% | −7.65% | −3.76% |
| B | 8 | 8 | +3.93% | +11.60% | N/A | −11.95% | +98.98% | −0.71% | +4.18% |
| C | 1 | 1 | −1.53% | +0.62% | +2.71% | −15.90% | −10.73% | +3.80% | +3.58% |
| C | 1 | 8 | +1.39% | −2.03% | N/A | −5.79% | −3.26% | +3.03% | −8.16% |
| C | 2 | 1 | +3.29% | −2.01% | +3.36% | −6.76% | +6.15% | +2.66% | +4.20% |
| C | 2 | 8 | +5.20% | +1.73% | N/A | +3.58% | −3.25% | −6.73% | +0.80% |
| C | 4 | 1 | −10.00% | −8.50% | −5.04% | −0.46% | −35.06% | −5.41% | −10.25% |
| C | 4 | 8 | +0.88% | +3.54% | N/A | −14.05% | −11.17% | −19.36% | −16.55% |
| C | 8 | 1 | −14.10% | +2.27% | −6.09% | −11.44% | −16.37% | −10.48% | −5.81% |
| C | 8 | 8 | +8.80% | +1.61% | N/A | −17.44% | +45.54% | +15.41% | +16.14% |

### Adding an application next to 100 idle roots

Compare the same candidate with 100 neighbors against zero neighbors.
Each input uses 12 alternating pairs. The six [pinned public trees](../bench/results/replica39-sources.jsonl)
have 3 to 3,480 files. Edits are generated. No fixture code ran.

| Runner | Input | Upload | Verified idle | Verified edit | Warm range |
| --- | --- | --- | --- | --- | --- |
| B | is | −17.02% | −3.43% | +0.49% | −2.82% |
| B | json | +5.37% | −1.32% | −1.35% | −0.85% |
| B | click | −0.12% | −0.51% | −1.66% | +0.94% |
| B | icons | −3.76% | −1.42% | +230.22% | −2.78% |
| B | client-go | +1.52% | −0.31% | +5.45% | +0.47% |
| B | image | −0.85% | +2.50% | −9.27% | −3.63% |
| C | is | +2.47% | −1.15% | +5.90% | −4.98% |
| C | json | +1.48% | +2.29% | −2.35% | −9.71% |
| C | click | −0.42% | −6.00% | −0.41% | +21.65% |
| C | icons | +1.45% | +3.26% | −0.10% | +1.48% |
| C | client-go | +0.32% | +0.82% | −0.02% | −0.21% |
| C | image | +1.86% | +1.54% | +0.49% | −3.73% |

The eight-process shared-root write and retry medians improved on
all three runners. The tail still matters. On B the worst write took
334 → 467 ms and the worst retry took 57 → 665 ms. B also had five
candidate retry trials above 100 ms with four processes. Its +51.96%
paired delay did not recur on C (−5.04%). The two-process, eight-root
stale P95 stayed within 1% on B and C. Across 128 requests, a median
of 93.5 reused a connection in each candidate. Eight processes reused
all 128 on the shared root.

The disjoint eight-process write increased on all three runs, including
both order halves. This path never takes the new shared lock. For eight
processes on C, total server CPU across the whole trial was 0.065 → 0.060 s
user and 0.060 → 0.050 s system. Summed end-of-trial RSS was
129.8 → 129.3 MiB. These process totals cannot identify the cause of
a slower individual write. Split-root stale P95 also rose on C. Record
lock waits, file sync, parent sync and scheduling separately before
attributing the delay. The [workflow](../.github/workflows/recovery.yml)
now runs 24 pairs so the P95 rank excludes one maximum.

The population comparisons left the same 649 pre-existing objects intact.
A separate request check repeated 12 times found the same counts at zero
and 100 neighbors. Initial sync took 3 GETs, 5 PUTs and 2 walks.
Verified idle took 2 GETs. An equal-size edit took 2 GETs and 4 PUTs.
Equal request counts do not imply equal latency. On B, verified edits of
the icons fixture took 230.22% longer in the populated case. On C the
change was −0.10%. Click warm range reads increased 21.65% on C and
0.94% on B. Neither comparison exercised 100 active neighbors.

### Local component experiments

These are intermediate measurements as the changes landed, before
the final error message fix. They compare the baseline with each
isolated change up to that round. The lock binary matches the final
store test binary. The stale and repair trials predate the last
archive head recheck. The final Linux workflow repeats these benchmarks.

| Operation | Baseline ms | Candidate ms | Paired time | Wins | Bytes allocated/op | Allocations/op |
| --- | --- | --- | --- | --- | --- | --- |
| [Eight stale lock contenders](../bench/results/replica39-lock.jsonl) | 5.08538 | 1.5261 | −70.29% | 12/12 | 18,264 → 16,196 | 180 → 152 |
| [Stale content, cold](../bench/results/replica39-stale.jsonl) | 0.04339 | 0.03129 | −29.01% | 11/12 | 12,138 → 9,917 | 47 → 29 |
| [Stale content, warm](../bench/results/replica39-stale.jsonl) | 0.01908 | 0.01049 | −9.76% | 8/12 | 9,184 → 8,392 | 31 → 23 |
| [32 groups, repair check](../bench/results/replica39-repair0.jsonl) | 103.25665 | 51.74224 | −50.02% | 12/12 | 516,892 → 643,533 | 2,424 → 2,880 |

macOS 26.5.1 on Apple M1, eight cores, 16 GiB RAM, APFS on USB T7.
Go 1.27.0 with GOMAXPROCS 8. The lock test starts eight independent
file handles on an already changed head. The stale test uses an
in-memory store and eight revisions. The repair fixture introduces 2 ms
per page read. Its 32 preflight checks and 40 range reads remain.
The final scan adds 32 whole-group reads to check bytes between frames.
This raises page GETs from 72 to 104 per repair. This cost applies to
offline verification of range groups. Ordinary edits need no new PUT,
GET or persistent record.

In the lock test, process user time fell from 28.6 to 18.5 ms
and system time from 94.8 to 60.8 ms. The repair process used
20.3 → 21.0 MiB peak RSS. The extra verification and concurrent
streams increased allocated bytes per repair by 22.34% paired.
The [parallel versus serial preflight](../bench/results/replica39-repair3.jsonl)
measurements remain separate. The latter compares two intermediate
builds with the stronger final check. Parallel preflight took 57.32%
less time in that fixture. The [Mac process trial](../bench/results/replica39-mac-nodes.jsonl)
stopped after its first 12 pairs when unrelated builds were observed.
It is excluded from the Linux comparisons. The Mac is a shared
workstation. Background load can affect local and cloud timings.
The three Linux runs used separate virtual machines.

The [test record](../bench/results/replica39-faults.txt) includes 100
repetitions each of 11 tree tests and two lock tests, five runs each
of seven loopback MinIO drills, and 12 request checks. The MinIO
drills also ran twice under the race detector. The binary came from
the same verified Homebrew bottle as PR 36. Windows storage, tree
and server tests cross-compiled only. No native Windows performance data.

### Next measurements

Isolate the tail of durable writes on separate roots. Track lock
acquisition, directory flush and response delivery separately. Keep
the existing sync points. Repeat recovery with a replica on an
independent host and measure the interval between acknowledgment and
a verified secondary copy. Include retention during a prolonged
replication delay. No latency test measures the probability of data loss.

### Reproduce PR 39

Use clean worktrees at fdae2dc (`OLD`) and 1dd21f1 (current directory).
Reserve an empty private directory outside the checkout as `D`. Use
Bash, Go 1.27, Python 3.10 or later, requests and psutil. Build both
servers before adding test drivers. The Go overlays add only the
corresponding test code to the baseline.

```bash
export TMPDIR="$D" GOMAXPROCS=8 PYTHONDONTWRITEBYTECODE=1
make -C "$OLD" build OUT="$D/old"
make build OUT="$D/candidate"
before() {
  python3 - "$OLD" "$1" > "$D/overlay" <<'PY'
from pathlib import Path
import json, sys
old, test = sys.argv[1:]
print(json.dumps({"Replace": {str(Path(old, test).resolve()): str(Path(test).resolve())}}))
PY
  (cd "$OLD" && go test -mod=readonly -overlay="$D/overlay" -c -o "$D/$2" "./${1%/*}")
}
before internal/store/wait_test.go store0
before internal/tree/stale_test.go stale0
before internal/tree/backup_parallel_test.go group0
before server/cloud_test.go cloudBefore
go test -mod=readonly -c -o "$D/store.test" ./internal/store
go test -mod=readonly -c -o "$D/test39" ./internal/tree
go test -mod=readonly -c -o "$D/driver39" ./server
python3 bench/pairs.py "$D/store0" "$D/store.test" BenchmarkHeadConflict --time 40x
python3 bench/pairs.py "$D/stale0" "$D/test39" BenchmarkStaleContent/{Cold,Warm} --time 3000x
python3 bench/pairs.py "$D/group0" "$D/test39" BenchmarkRepairGroups --time 3x
python3 bench/journey_sources.py "$D/sources"
python3 bench/parallel.py "$D" "$D/driver39" "$D/old/bin" "$D/candidate/bin" > "$D/nodes.jsonl"
python3 bench/parallel.py --report "$D/nodes.jsonl"
python3 bench/root_drill.py measure "$D" "$D/candidate/bin" > "$D/idle.jsonl"
python3 bench/pair_stats.py "$D/idle.jsonl"
python3 bench/backup_compat.py "$D" "$D/old/bin" "$D/candidate/bin"
go test -mod=readonly -count=5 -run '^TestMinIO' ./internal/tree
```

Set `PACKFS_TEST_MINIO` to the absolute path of a verified local MinIO
binary before the last command. See [the previous test setup](#reproduce-pr-38)
for real storage. Run the same `TestCloud` in `cloudBefore` and `driver39`.
For S3 use only `PACKFS_TEST_READ_ONLY=1`. For an authorized unversioned
BOS test prefix, run `PACKFS_TEST_CHECKPOINT=1` and
`PACKFS_TEST_PARALLEL=1` separately. Use 12 pairs per workload. Start
with the baseline in odd pairs and reverse even pairs. Stop if the
provider cannot confirm cleanup. Retain counts and hashes only.

## Concurrent edits and checkpoint verification

**2027-01-02.** [PR 38](https://github.com/wolvever/packfs/pull/38).
Compare [main at PR 37](https://github.com/wolvever/packfs/commit/9257b5c0f12f16286c6c1b82b1fd577512c8239b)
with [a4f5352](https://github.com/wolvever/packfs/commit/a4f5352a663c56671f48bac79c501e636255b15d).
The API, CLI, storage format, retention rules and required syncs are unchanged.
Report independent medians and the median of the paired percentage changes.
A negative time change means less time. Each comparison uses 12 pairs in
alternating order. The nearest rank P95 is also the maximum for 12 samples.

### Five rounds

1. **Failure after publication.** Reproduce a failed delete of the old GC
   schedule. The collector returned success. [Return the storage error](../internal/tree/tree.go)
   and stop deleting. A retry uses the published schedule. Some garbage
   may need a new grace period. No extra object or normal request.
2. **Same-base writes.** A process-wide queue in front of every OS head
   lock [increased mean wait per acquisition](../bench/results/pressure38-lock1.jsonl)
   by 129.53% under contention. Discard that experiment. Instead let
   existing disk writers with the same directory, root and head digest
   wait for the in-flight edit. Only success can shortcut a waiter to
   conflict handling. Resolve tokens from the live head. On failure
   compete again under the file lock. The map retains only active edits.
3. **Ticket expiry.** A slow view write could outlast a ticket after
   validation. [Carry the earliest deadline](../internal/tree/publication.go)
   into commit. Check it on entry and before the head write, including
   after waiting for a local writer. A storage request already in flight
   can finish later. Never turn a successful CAS into an expiry error.
4. **Checkpoint reads.** [Caching complete objects](../bench/results/pressure38-capture.jsonl)
   reduced GETs but increased local content check time by 10.88% and
   allocated bytes by 43.04%. Discard it. [Hash the original stream](../internal/tree/automatic.go)
   while checking the structure. Only EOF, successful close and a matching
   digest remove a key from a private copy of the checkpoint digest map.
   Its size scales with the checked manifest. No body cache persists.
5. **Remote latency.** [Check range-only groups](../internal/tree/maintenance.go)
   with up to six independent full reads. Gaps still matter. Keep the
   sized listing and both head reads. When a remote checkpoint scan has
   one to three pages in the current view, overlap a single next view.
   This adds one potential speculative GET on failure. Cancel and join
   it even on early return. A stalled provider must honor cancellation.

### Faults and recovery

| Scenario | Expected | Observed |
| --- | --- | --- |
| Old GC schedule delete fails | Surface the failure without deleting live data | Baseline returned success. Retry after repair collected the orphan. |
| First of two tickets expires during staging, or sync reaches expiry | Reject before the head PUT | Baseline published. Both candidate paths left the prior bytes and revision intact. |
| Leader fails, one waiter times out, eight retries share a token | Publish once | All eight received the same ID. No abandoned in-process entry. |
| Restore wins but loses the reply while a collector and writer race | Neither stale operation wins | Both conflicted. After expiry and collection of the source view, retry returned the restore receipt without a PUT. |
| Replace a valid view with a different valid encoding | Checkpoint rejects it | Structure passed. The independent digest failed. |
| Change only unused bytes between two page frames | Full group check fails | Ordinary check passed. Checkpoint rejected the gap change. |
| Read fails while a sibling GET or next view stalls | Stop all workers | Canceled and joined. A fresh check with the same checkpoint passed. |
| Local MinIO loses successful view and head replies during differential repair | Reject partial recovery and preserve history | A warm node refused the partial root. Equal-length damage blocked repair. After removing the damaged test copy, retries preserved the head and both revisions. |

[Local counts](../bench/results/pressure38-faults.txt) include 100 runs
of each of nine top-level checks and five runs of each of four loopback
MinIO tests. The two ticket paths use Go virtual time. The interleaving
test forces a precise order of conditional writes on the simulated store.
The [MinIO test](../internal/tree/minio_sequence_test.go) returns an
error after the real local PUT succeeds. It does not drop network packets.
MinIO used the verified PR 36 bottle (RELEASE.2025-10-15T17-29-55Z).
Damage stayed on disposable storage. No power cuts. No customer data.
These results cannot establish 99.99999% annual data durability.
An out-of-band replacement after an object was checked can still escape
a scan. A rollback needs a trusted independent checkpoint. Keep
independent copies of the payloads and the archives.

### Live object stores

[BOS and S3 samples](../bench/results/pressure38-cloud-final.jsonl)
use separate server test binaries with identical instrumentation.
The BOS (bj) driver made eight revisions, each replacing a 4 KiB file.
The snapshot timer covers a full metadata backup and opening the
checkpoint. Each subsequent timer covers a fresh CheckAgainst call.
These calls validate the live store against that checkpoint. They
exclude CLI startup, ZIP creation and loading the checkpoint. No
production verification was disabled. Each trial used a fresh prefix.

| Operation | Baseline → candidate median ms | Paired time | Wins | GET | PUT | Walk |
| --- | --- | --- | --- | --- | --- | --- |
| BOS eight writes | 2,220 → 2,254 | +1.38% | 4/12 | 22 | 33 | 1 |
| BOS backup and checkpoint | 1,160.5 → 1,141.5 | −1.01% | 8/12 | 19 | 0 | 1 |
| BOS checkpoint check | 1,884.5 → 669.5 | **−63.93%** | 12/12 | 34 → 18 | 0 | 1 |
| BOS check with file contents | 2,273.5 → 1,108 | **−51.92%** | 12/12 | 42 → 26 | 0 | 1 |
| S3 empty LIST | 678.5 → 675 | −0.45% | 8/12 | 0 | 0 | 1 |

BOS check bytes fell from 14,054 to 8,896 and from 46,822 to 41,664
with content. All eight payload GETs remain. In a [separate first
run](../bench/results/pressure38-cloud.jsonl) before view prefetch,
the same two checks improved by 43.07% and 36.06% against main.
Pair zero denotes a read-only probe. Both runs used the same Mac,
with independent prefixes. No run shares samples with another.

BOS confirmed no versioning. Cleanup removed 1,200 objects across
48 distinct prefixes and verified them empty. No multipart uploads.
The four timed phases across these trials counted 6,624 store calls
and 5,991,415 body bytes. A walk may span multiple requests. Counts
exclude setup probes, cleanup, protocol headers and provider retries.
There is no billing measurement. S3 (us-west-2) did not confirm
version status. Only LIST and version probes ran, with no writes.
LIST timings exclude the version probes. No cloud fault injection.

### Local paired runs

macOS 26.5.1, Apple M1 (8 cores, 16 GiB), external T7 USB SSD with
APFS. Go 1.27.0, GOMAXPROCS 8. [Full distribution](../bench/results/pressure38-matched.csv)
includes min, median, P95, max and process costs. The disk run uses
eight writers opening the same revision and joining a barrier before
they commit metadata. It requires exactly one winner and seven conflicts.
The other rows use the in-memory store. Each 500-revision case replaces
one 4 KiB file per revision. The grouped case adds 2 ms per page GET.

| Operation | Median ms before → after | Paired time | Wins | Allocated bytes/op before → after | GETs before → after |
| --- | --- | --- | --- | --- | --- |
| [Eight disk writers](../bench/results/pressure38-contest.jsonl) | 63.130 → 61.903 | −3.94% | 10/12 | 233,381 → 74,041 | Local disk |
| [32 page groups](../bench/results/pressure38-groups.jsonl) | 99.473 → 33.548 | −65.93% | 12/12 | 226,972 → 245,980 | 72 → 72 page GETs |
| [500 revisions with checkpoint](../bench/results/pressure38-check.jsonl) | 4.498 → 4.095 | −9.24% | 12/12 | 4,127,405 → 3,624,694 | 2,032 → 1,017 |
| Add file content verification | 6.525 → 6.289 | −2.40% | 8/12 | 6,908,513 → 6,395,076 | 2,532 → 1,517 |
| Ordinary metadata check | 3.772 → 3.732 | −0.79% | 6/12 | 3,299,833 → 3,315,543 | 1,017 → 1,017 |
| Ordinary content check | 5.855 → 5.810 | +1.04% | 5/12 | 6,070,084 → 6,087,053 | 1,517 → 1,517 |

With the checkpoint, bytes read fell from 966,274 to 494,710 at 500
revisions. Content verification still reads all 500 payloads. The
checkpoint only applies to requested checks. Normal file operations
do not retain new metadata. The grouped workload checks 40 ranges and
32 complete groups. It spent 9.19% more allocated bytes per operation
to overlap remote reads. No network throughput is inferred from it.
The separate [server suite](../bench/results/pressure38-bench.txt)
on the candidate included 500 single-file pushes on a 100,000-file
tree. Its median was 164.535 ms and P95 was 302.682 ms. This run
had no matched baseline.

The disk contest reduced allocations from 2,385 to 421 per operation.
Process user CPU went from 0.058 to 0.017 s, system CPU from 0.273 to
0.066 s and peak RSS from 20.0 to 18.6 MiB per 12-iteration process.
File and directory syncs remain on the critical path. The grouped
process used 19.9 → 20.2 MiB peak RSS. These process numbers include
setup. Keep them separate from bytes allocated per operation.

### Shared disk and neighboring applications

Eight clients connect to 1, 2, 4 or 8 separate server processes on
the same Linux runner. The one-root trial requires 35 conflicts, ten
views and ten packs. The eight-root trial requires zero conflicts and
24 views and packs. The [driver](../bench/parallel.py) checks history,
pinned reads, acknowledgments, retries and stale writes. It verifies
the executable hashes and clean revisions before timing. This measures
process contention on one disk, not a multi-host network partition.

| Runner | Processes | One root write | Mixed | Disjoint retries | Eight roots write | Mixed |
| --- | --- | --- | --- | --- | --- | --- |
| A | 1 | −45.32% | −19.50% | −25.76% | −3.58% | +3.10% |
| A | 2 | −24.91% | −16.87% | −15.87% | −2.57% | +7.16% |
| A | 4 | +4.97% | +2.64% | +4.95% | −1.66% | −5.14% |
| A | 8 | −24.63% | +4.79% | −5.39% | −5.17% | −0.13% |
| B | 1 | −56.82% | +5.21% | −45.47% | +3.79% | +1.53% |
| B | 2 | −36.65% | +5.26% | −23.97% | −0.84% | +2.47% |
| B | 4 | −16.63% | +4.79% | −9.20% | −4.30% | +7.03% |
| B | 8 | +0.42% | +2.16% | +6.18% | +0.29% | −2.33% |

Runner A had a single-process write median of 5.340 → 2.721 ms
(11/12 wins). P95 changed from 7.718 to 15.407 ms.

Runner B had a single-process write median of 5.328 → 2.433 ms
(12/12 wins). P95 changed from 6.890 to 2.608 ms.

### Cost of adding one project

Seed zero or 100 idle projects in the same build. Compare the next
project with identical inputs. Positive values mean the populated
store took longer. This is a population comparison within the candidate.
Each sample used fresh clients and 12 pairs. The six [pinned public
inputs](../bench/results/pressure38-sources.jsonl) contain 3 to 3,480
regular files. Edits are generated, with no fixture code execution.

| Input | A upload | A verified idle | A edit | B upload | B verified idle | B edit |
| --- | --- | --- | --- | --- | --- | --- |
| is | +0.95% | −0.30% | +1.56% | −1.47% | −5.27% | +1.32% |
| json | −0.76% | −0.90% | +1.86% | −4.36% | −0.72% | +0.82% |
| click | +0.27% | +7.62% | −3.33% | −1.76% | +4.14% | −2.78% |
| icons | +4.12% | +1.95% | +2.36% | −0.19% | +0.62% | +1.72% |
| client-go | +0.12% | +0.69% | +2.97% | +0.19% | −0.72% | +0.34% |
| image | −0.68% | −8.11% | −1.37% | −0.14% | +1.38% | −1.47% |

Both runs left the other projects unchanged. The independent request
test required the same counts for 0 and 100 neighbors. The first write
used 3 GETs, 5 PUTs and 2 walks. A verified idle sync used two GETs.
An edit used 2 GETs and 4 PUTs. Equal request counts do not promise
equal latency. This test does not model 100 active neighbors.

Runner A used an Intel Xeon 6973P-C on Linux 7.0.0-1024-azure.
Its [job](https://github.com/wolvever/packfs/actions/runs/53226391351/job/164828941959)
checked the GitHub test merge of f6da770 before the single-view
prefetch change. [Process samples](../bench/results/pressure38-linux1-nodes.jsonl)
and [population samples](../bench/results/pressure38-linux1-idle.jsonl)
include the build hashes.

Runner B used an Intel Xeon Platinum 8370C on Linux 7.0.0-1024-azure.
Its [job](https://github.com/wolvever/packfs/actions/runs/53227075227/job/164831110681)
ran the test merge of a4f5352, with the same tree as that commit.
See [process samples](../bench/results/pressure38-linux2-nodes.jsonl)
and [population samples](../bench/results/pressure38-linux2-idle.jsonl).
Both used Go 1.27.0 and GOMAXPROCS 4. Only the remote checkpoint
path changed between A and B. Keep results on each host separate.

The single-process write improved in both order halves on both hosts.
A had a slower maximum. B did not repeat that tail. At eight processes
there is one writer per process. Local wait sharing cannot remove
interprocess contention. B spent 6.18% longer on eight-process retries
on one root. A was 5.39% faster. B also saw 5.21% and 5.26% longer
mixed phases on one and two processes, and 7.03% longer on four
processes with eight roots. Those increases did not repeat on A.

Two-process stale writes across eight roots were slower on both
hosts. A took 0.755 → 0.814 ms (+14.85% paired), B 0.935 → 0.985 ms
(+12.23%). Both order halves were slower. These requests have a
stale base and fresh token. They return from the receipt and base
check before taking the new edit lock. The cause remains open.
For 100 neighbors, Click verified idle took 7.62% longer on A and
4.14% longer on B. Its warm range increased 27.13% on A but fell
8.14% on B. See the complete distributions for [A](../bench/results/pressure38-linux1-idle.csv)
and [B](../bench/results/pressure38-linux2-idle.csv).

Both Linux runners passed 24 combinations of 1, 2, 4 and 8 nodes and 1, 5, 10,
25, 50 and 100 projects. The Mac and each Linux runner also checked
60 exports after [local faults and replay](../bench/results/pressure38-damage.jsonl).
The [cross-version drill](../bench/results/pressure38-compat.jsonl) used
both client and server versions to produce 82 revisions. Both versions
restored the full and differential pair and verified the history and
164 ZIP exports per host. No native Windows timing. The Mac also
cross-compiled the Windows storage, tree and server tests.

Keep the [early disk trial](../bench/results/pressure38-contest1.jsonl),
[stream trial](../bench/results/pressure38-stream.jsonl) and
[first range run](../bench/results/pressure38-range.jsonl) separate
from the final comparisons. The process driver uses Go build revisions
and the pinned source fingerprint. The Go microbenchmarks use separate
binaries and store both hashes. The final Mac cloud binary matched
a clean rebuild byte for byte.

### Next measurements

Time stale requests from HTTP entry through receipt lookup. Separate
lock wait from disk flush and connection wait. Repeat on fixed hosts
with higher sample counts to assess tail latency. Track recovery of
independent replicas over time, including missing payloads and the
interval between acknowledgment and a verified backup.

### Reproduce PR 38

Use an empty scratch directory outside Git for `D`. Build both CLIs
and servers in clean worktrees before copying only the benchmark
drivers into the disposable baseline checkout. From a4f5352, with
`OLD` set to a clean checkout of 9257b5c and Bash on macOS:

```bash
export GOMAXPROCS=8 TMPDIR="$D" PYTHONDONTWRITEBYTECODE=1
make -C "$OLD" build OUT="$D/old"
make build OUT="$D/final"
cp internal/tree/{contest,checkpoint_ranges,recovery_bench}_test.go "$OLD/internal/tree/"
cp server/cloud_test.go "$OLD/server/"
(cd "$OLD" && go test -c -o "$D/tree0" ./internal/tree && go test -c -o "$D/cloud0" ./server)
go test -c -o "$D/tree1" ./internal/tree
go test -c -o "$D/cloud1" ./server
python3 bench/pairs.py "$D/tree0" "$D/tree1" BenchmarkCheckpointRanges --time 4x
python3 bench/pairs.py "$D/tree0" "$D/tree1" BenchmarkRecovery/{Checkpoint,CheckpointContent,Verify,Check}/500 --time 10x
python3 bench/pairs.py "$D/tree0" "$D/tree1" BenchmarkDiskContest --time 12x
python3 bench/journey_sources.py "$D/sources"
python3 bench/backup_compat.py "$D" "$D/old/bin" "$D/final/bin"
python3 bench/root_drill.py damage "$D" "$D/final/bin"
python3 bench/replay.py damage "$D" "$D/final/bin"
python3 bench/root_drill.py measure "$D" "$D/final/bin" > "$D/idle.jsonl"
python3 bench/pair_stats.py "$D/idle.jsonl"
python3 bench/parallel.py "$D" "$D/cloud1" "$D/old/bin" "$D/final/bin" > "$D/nodes.jsonl"
python3 bench/parallel.py --report "$D/nodes.jsonl"
```

Use Python 3.10 or later with requests and psutil. For the [failure
drills](../.github/workflows/recovery.yml), use the named tests in
the fault results with `-count=100 -shuffle=3803`. Run
`go test -count=5 -shuffle=3802 -run '^TestMinIO' ./internal/tree`
with `PACKFS_TEST_MINIO` pointing to a trusted local executable.
Use only disposable test buckets and designated prefixes for
[TestCloud](../server/cloud_test.go). Set the provider variables for one
identity at a time. Run each test binary with
`-test.run='^TestCloud$' -test.count=1 -test.v`. For read-only probes
set `PACKFS_TEST_READ_ONLY=1`. Only after verifying write scope and no
versioning, unset read-only mode and set `PACKFS_TEST_CHECKPOINT=1`
for the eight-revision check. Alternate the two binaries. Keep only
numeric metrics, hashes and cleanup counts. No credentials belong in
test output.

## Recovery, backup reads and late storage errors

**2027-01-02.** [PR 37](https://github.com/wolvever/packfs/pull/37).
The baseline is [8d8d5f0](https://github.com/wolvever/packfs/commit/8d8d5f055a9a8598e253466602a9a8c0f99e29ca).
The tested production code is [47ca8b4](https://github.com/wolvever/packfs/commit/47ca8b4fb8f96b96c04c7523017ab407c9db27cc).
[929be6c](https://github.com/wolvever/packfs/commit/929be6cde920fe49ec072196185ad12e5daf0f3f)
adds diagnostic drivers. The API, CLI, storage format and retention
rules are unchanged.
A cold second node restored a fragmented 10,240-file tree on
BOS in **764 ms** at the median, down from **1,639 ms**. All 12 pairs
improved. This result applies to that restore workload. The experiments
cannot establish 99.99999% annual data durability or availability.

### What changed in five rounds

1. **Disk staging.** The [old writer](../bench/results/recovery37-stage.jsonl)
   allocated a temporary copy buffer even when it already had all the
   bytes. Check the exact length of an in-memory reader and write it
   directly. Check cancellation between reads of a streamed request and
   before sync. Keep file and directory syncs and the local file copy
   path. An in-flight blocking read still has to return first.
2. **Backup verification.** In the [baseline profile](../bench/results/recovery37-profiles.txt),
   copy buffers accounted for 85% of sampled allocation bytes in the differential
   backup run. Reuse bounded scratch space for hashing and ZIP writes.
   Verify every base member, including the final byte. Reject duplicate
   manifests. The [first trial](../bench/results/recovery37-backup.jsonl)
   cut differential time by 27.44% without changing GETs.
3. **Backup reads.** Retain only complete small reads from the current
   traversal after a successful close. Budget 4 MiB per backup and 64 KiB
   per item. A range cannot populate this cache. Keep the authoritative
   listing and both head reads. In the [next trial](../bench/results/recovery37-capture.jsonl)
   full backup GETs fell from 2,032 to 1,017. Cache bookkeeping cost
   5.08% locally against the preceding buffer-only build. Filter keys
   before sorting so a differential sorts only the new records.
4. **Storage failures.** A valid prefix can hide an accidental append.
   Use the existing inventory for exact lengths of whole objects and
   known ZIPs. Keep a lower bound for partial references. Probe a linked
   ZIP at its expected last byte and require EOF after it. Preserve
   read and close failures before publication or reuse. The mark table
   adds a length flag per object. No new persistent metadata, per-file
   HEAD or extra linked-source request.
5. **Restore and validation.** [Run independent spans together](../bench/results/recovery37-batch.jsonl)
   with up to six workers, 12 frames per batch and a single owner of
   ordering, counts and reachability. Keep adjacent ranges together.
   The caller waits for canceled reads. Buffer growth took 47% of sampled
   allocation space in the original 102,400-file profile. [Reusing plain
   JSON buffers](../bench/results/recovery37-reuse.jsonl) cut this trial's
   allocated bytes from 114.9 to 42.4 MB per restore. A worker reads at
   most 1 MiB plus one byte of a standalone page. Oversized legacy pages
   can cost one more GET to read serially. Parallel requests can raise peak
   memory and backend concurrency.

### Failures and limits

[Fault results](../bench/results/recovery37-faults.txt) use isolated disk,
a deterministic test store and local loopback MinIO. MinIO used the
same release and verified bottle as PR 36 below. No power cuts, changes
to security settings or damage to cloud data. Keep independent copies
of unique payloads and a trusted checkpoint for head rollback detection.

| Scenario | Expected | Observed on main | Candidate |
| --- | --- | --- | --- |
| Late error on head, view or page | Stop restore before writes | Two writes | Original error, no writes |
| Late error on a chunk recipe | Stop restore and GC | Restore published, GC returned success | No PUT or deletion. Repair and retry passed |
| Late error on blob or ZIP | Reject publication and content check | Both succeeded | Both rejected. The original plan still works after repair |
| Failed source ZIP close or replay read | Reject link or verification | Both succeeded | Both rejected |
| Extended whole object on disk and MinIO | Stop restore, backup and GC | All could proceed | All rejected |
| Extended private ZIP | Reject incorrect size | Accepted | Rejected |
| Truncated linked ZIP on MinIO | Classify as damaged metadata | Generic provider error | Short read, unchanged head |
| Extended or replaced linked ZIP | Detect append in inventory and equal-size change by content | Last-byte probe alone cannot detect append | Tail check rejects append. Full check rejects replacement |
| Invalid Pack size or range | Reject invalid reference | Negative size accepted | Rejected during page decoding |
| Canceled streamed PUT | No second read | Read again | Stopped before publication |
| One page fails while another waits | No publication or residual worker | Serial control timed out waiting for the second read | Peer canceled and joined |
| Large valid standalone page | Preserve old data | Serial read | Serial retry. Incorrect digest still failed |

Two old fixtures needed correction. The shared-page test named a
four-byte object as an empty file. It now declares its actual size,
SHA-256 and CRC32 and checks content after collection. The linked ZIP
counter previously classified every open-ended range as a full read.
It now checks the actual start offset. A backend without sized listings
still proves presence only. Equal-length changes require content checks.
No scan protects against an out-of-band replacement after validation.

### Real object stores

[Final trials](../bench/results/recovery37-cloud.jsonl) use the same
[server test](../server/cloud_test.go) on both builds. Start with
10,240 files, edit nine separated leaves, then overwrite the first edit.
Restore the previous snapshot on a second node. Check the restored parent,
history, listings, old bytes and latest values outside the timing.
The driver requires at least eight range GETs during restore. Timings
are milliseconds. The change is the median of paired percentages.
GET includes ranges. A walk can require several requests. The two HTTP
servers run in one process, share a storage client and use no persistent
tree cache. Initial upload includes building the ZIPs in memory.
Validation covers the directory metadata and one path across revisions.

| Operation | Median before → after | Change | Wins / 12 | GET (range), PUT, walks on each | Read bytes | Sent bytes |
| --- | --- | --- | --- | --- | --- | --- |
| BOS initial upload | 2,033.5 → 1,962.5 | −4.14% | 9 | 5 (0), 6, 1 | 1,505,946 → 1,505,946 | 524,874.5 → 524,911 |
| BOS ten edits | 3,314.5 → 3,215 | −1.80% | 7 | 38 (17), 40, 0 | 499,832.5 → 499,797.5 | 295,753 → 295,739 |
| BOS restore | 1,639 → 764 | −53.71% | 12 | 21 (9), 2, 1 | 529,185 → 529,258.5 | 4,634.5 → 4,634.5 |
| S3 empty LIST | 672 → 673 | +0.37% | 4 | 0 (0), 0, 1 | N/A | N/A |

BOS restore ranged from 1,382–1,867 ms before and 711–824 ms after.
The [first build](https://github.com/wolvever/packfs/commit/5404e6acf4d5648f62cdca8b705068d6961755f4)
also [won 12/12](../bench/results/recovery37-cloud1.jsonl), before
the extra limit for standalone pages. One extra two-node, two-project
BOS trial took 1,816 → 1,862 ms. It cannot establish a trend. The
meter counts calls and bytes through PackFS. It excludes HTTP headers,
direct client transfers, provider retries, setup and cleanup. It does
not measure the provider bill.

Both runs used authorized test prefixes. BOS (bj) confirmed that versioning
was never enabled. Final sweeps removed 912 and 952 objects and verified
all 50 distinct prefixes empty. No multipart uploads were required.
S3 (us-west-2) could list but could not confirm version status. It ran
only read-only probes. LIST timings exclude the version check. No S3
write, backup or restore timings are available.

### Local restore, publication and backup

macOS 26.5.1 on Apple M1, 8 cores, 16 GiB, external USB SSD with
APFS, Go 1.27.0, GOMAXPROCS 8. These are isolated paired runs, with
a different executable hash for each build. Each row uses 12 pairs
with alternating order. Changes and wins compare paired times. The
times before and after the arrow are independent medians. With 12 trials the nearest
rank P95 is the maximum. See the raw data for each sample and the
[summary](../bench/results/recovery37-times.csv) for min, median, P95
and maximum. Keep the machines separate.

[Scale](../bench/results/recovery37-scale.jsonl) and
[history](../bench/results/recovery37-check.jsonl) use the in-memory
store. They measure logical operations, CPU and allocations without
a real network. The fragmented case adds 2 ms per page read. ColdHistory5ms adds 5 ms per metadata GET.
The scaled test includes publication, two PUTs and one walk. The
fragmented case times source validation alone. Its 48 frames include
adjacent spans and holes. Its 40 range GETs did not change. Peak
concurrent reads rose from one to six. The simulator has no sized
listing. Disk, MinIO and BOS exercise the length-aware path.

| Operation | Median ms | Paired | Wins | B/op | Allocations/op | GET | Bytes read |
| --- | --- | --- | --- | --- | --- | --- | --- |
| RootRestoreScale/10240 | 16.036 → 6.025 | -63.10% | 12 | 12,253,914 → 5,616,402 | 21,755.5 → 21,740 | 12 | 80,799 → 80,793 |
| RootRestoreScale/102400 | 156.655 → 50.513 | -67.71% | 12 | 114,435,606 → 42,033,402 | 216,958 → 214,629.5 | 102 | 798,616.5 → 798,628 |
| RestoreFragmented | 101.442 → 17.89 | -82.39% | 12 | 137,438 → 151,282 | 826.5 → 974.5 | — | — |
| RevisionIO/ColdHistory5ms | 32.199 → 32.194 | +0.54% | 5 | 1,055,192 → 1,055,750 | 3,973 → 3,970.5 | 16 | — |
| Recovery/Full/500 | 9.494 → 7.634 | -19.62% | 12 | 40,091,586 → 7,359,271.5 | 46,643 → 46,241 | 2,032 → 1,017 | 966,302 → 494,711 |
| Recovery/Differential/500 | 8.325 → 5.819 | -30.73% | 12 | 38,867,821.5 → 5,130,361.5 | 33,568 → 28,930.5 | 6 → 4 | 24,440 → 23,789 |
| Recovery/Check/500 | 3.711 → 3.743 | +1.21% | 5 | 3,272,789.5 → 3,300,453.5 | 20,079 → 19,577.5 | 1,017 | 494,722 → 494,711 |
| Recovery/Verify/500 | 5.933 → 5.791 | -2.65% | 9 | 6,045,705.5 → 6,070,266 | 28,220 → 27,718 | 1,517 | 2,542,722 → 2,542,711 |

The 500-version test overwrites a 4 KiB file once per revision.
A differential checks a local base with 499 revisions. Its GET count
excludes local ZIP reads. Each backup and check still walks the root
once. Full content verification still reads 500 payloads. No extra
replica is stored. On the fixed four-iteration scale run median
process user CPU rose from 2.11 to 2.32 s. System CPU rose from 0.308
to 0.311 s and peak RSS from 92.0 to 95.7 MiB. This includes fixture
setup and verification. Lower cumulative allocations do not guarantee
lower peak RSS. On the eight-iteration history and check run user CPU
fell from 0.55 to 0.47 s, system CPU from 0.078 to 0.056 s and peak
RSS from 38.2 to 33.7 MiB.

[Other operations](../bench/results/recovery37-final.jsonl) use a
200 ms budget. The [disk staging](../bench/results/recovery37-disk.jsonl)
cases write 8 KiB or 256 KiB to a fresh temporary file and sync it.
They do not publish a head. Byte savings did not translate into a
consistent wall-time gain on this device.

| Operation | Median µs | Paired | Wins | B/op | Allocations/op |
| --- | --- | --- | --- | --- | --- |
| RevisionIO/WarmHistory | 26.209 → 23.922 | -8.96% | 9 | 106,448.0 | 62.0 |
| RevisionIO/Edit | 81.452 → 86.186 | +5.79% | 2 | 112,580.0 → 112,608.0 | 183.0 → 184.0 |
| Changes/Single | 334.202 → 340.065 | +1.67% | 2 | 237,885.5 → 239,572.5 | 447.0 → 448.0 |
| Changes/Cold20 | 14,001.234 → 13,795.118 | -1.39% | 9 | 9,923,351.5 → 9,771,013.0 | 14,335.5 → 14,308.0 |
| PinnedReaders/Roots1 | 1.162 → 1.115 | -4.17% | 8 | 2,386.0 | 21.0 |
| PinnedReaders/Roots8 | 1.122 → 1.242 | +9.65% | 3 | 2,386.0 | 21.0 |
| RootRestore | 1,672.955 → 1,686.255 | +0.97% | 5 | 1,176,753.5 → 702,832.5 | 2,298.0 → 2,288.5 |
| DiskStage/Metadata | 239.163 → 245.030 | +0.47% | 5 | 10,576.0 → 1,080.0 | 14.0 → 12.0 |
| DiskStage/Pack | 6,533.332 → 6,537.601 | +0.60% | 5 | 33,872.0 → 1,080.0 | 14.0 → 12.0 |

A [500 ms repeat](../bench/results/recovery37-longer.jsonl) gave
−0.09% for RevisionIO/Edit and −0.87% for eight-root pinned readers,
compared with +5.79% and +9.65% at 200 ms. Single-file metadata edits
were +1.86% in the repeat. The short-run regressions did not persist.
[The server workloads](../bench/results/recovery37-bench.txt) include
500 single-file pushes on 100,000 files. They ran on the candidate only.

### Independent processes and the cost of the first read

Each [process trial](../bench/parallel.py) starts separate servers on one
host with one shared disk directory. Eight clients contend on one root
or use eight different roots. Read `/value` by revision once and then
32 times per client. Three TypeScript files from `is` provide the initial
source. The test verifies acknowledged revisions, historical data,
conflicts, retries and stale writes. It does not emulate a partition
between hosts. Medians are in ms. Parentheses give paired change and
wins. See the raw files for seed, retry, stale and individual samples.

* [Linux A](../bench/results/recovery37-linuxprod.jsonl) ran
  [job 164807315656](https://github.com/wolvever/packfs/actions/runs/53219748844/job/164807315656)
  on Xeon 6975P-C, kernel 7.0.0-1021-aws, GitHub test merge
  `5d26591`, tree `d0153b5` matching 47ca8b4.
* [Linux B](../bench/results/recovery37-linux.jsonl) ran
  [job 164808956971](https://github.com/wolvever/packfs/actions/runs/53220268230/job/164808956971)
  on Xeon Platinum 8573C, kernel 7.0.0-1024-azure, GitHub test merge
  `3332619`, tree `9e5f350` matching 929be6c. Both Linux machines used
  ext4, 15 GiB RAM, Go 1.27.0, GOMAXPROCS 4 and 12 pairs per case.
* The [Mac run](../bench/results/recovery37-mac.jsonl) used 24 pairs at
  eight nodes. The [one-node repeat](../bench/results/recovery37-mac1.jsonl)
  used 12 pairs. All process runs compare distinct clean server builds.

| Host | Nodes | Roots | First read | Warm reads | Write | Mixed |
| --- | --- | --- | --- | --- | --- | --- |
| Linux A | 1 | 1 | 1.14 → 1.02 (-10.48%, 8) | 13.11 → 13.24 (+6.06%, 4) | 3.75 → 4.22 (+12.12%, 5) | 5.81 → 5.44 (-7.26%, 8) |
| Linux A | 1 | 8 | 0.85 → 0.84 (-1.48%, 6) | 11.35 → 10.07 (-15.54%, 8) | 5.21 → 5.68 (+7.29%, 2) | 10.09 → 9.95 (+0.42%, 6) |
| Linux A | 2 | 1 | 1.49 → 1.41 (-10.23%, 8) | 11.74 → 11.92 (+2.42%, 4) | 4.15 → 3.20 (-23.07%, 10) | 6.28 → 5.88 (-0.41%, 6) |
| Linux A | 2 | 8 | 0.90 → 0.93 (+3.76%, 6) | 10.89 → 11.53 (+3.41%, 3) | 4.20 → 3.88 (-9.22%, 10) | 10.01 → 9.69 (-6.70%, 8) |
| Linux A | 4 | 1 | 1.75 → 1.81 (-3.40%, 7) | 11.68 → 11.73 (+0.00%, 6) | 2.50 → 2.57 (+1.82%, 4) | 6.04 → 5.83 (-1.66%, 6) |
| Linux A | 4 | 8 | 0.76 → 0.74 (-1.87%, 6) | 9.61 → 9.87 (-0.56%, 6) | 3.79 → 3.75 (+0.38%, 6) | 11.38 → 11.51 (+3.53%, 5) |
| Linux A | 8 | 1 | 2.19 → 2.22 (+0.76%, 6) | 12.50 → 12.39 (-1.76%, 8) | 2.52 → 2.65 (+6.62%, 5) | 5.46 → 5.58 (+4.18%, 5) |
| Linux A | 8 | 8 | 0.96 → 0.90 (-6.29%, 9) | 10.51 → 10.37 (-0.34%, 6) | 3.98 → 4.14 (+2.04%, 5) | 13.31 → 13.57 (-0.74%, 7) |
| Linux B | 1 | 1 | 1.54 → 1.56 (+1.47%, 5) | 18.56 → 18.33 (-1.75%, 7) | 5.61 → 6.02 (+10.36%, 6) | 8.58 → 8.16 (-5.29%, 7) |
| Linux B | 1 | 8 | 1.25 → 1.15 (-7.31%, 9) | 15.12 → 15.51 (+6.87%, 4) | 9.63 → 9.43 (-1.55%, 7) | 16.47 → 16.39 (+2.28%, 6) |
| Linux B | 2 | 1 | 2.08 → 2.13 (+2.76%, 4) | 16.98 → 16.93 (-0.26%, 6) | 6.04 → 4.93 (-22.02%, 9) | 9.42 → 11.02 (+20.70%, 4) |
| Linux B | 2 | 8 | 1.16 → 1.21 (+6.39%, 4) | 15.81 → 16.18 (+4.15%, 4) | 8.08 → 8.23 (+1.79%, 6) | 16.65 → 16.57 (+3.74%, 6) |
| Linux B | 4 | 1 | 2.45 → 2.28 (-5.24%, 8) | 17.12 → 17.32 (-0.16%, 6) | 4.88 → 4.50 (-14.50%, 9) | 9.29 → 9.27 (-1.49%, 7) |
| Linux B | 4 | 8 | 1.05 → 1.01 (-2.77%, 7) | 13.00 → 13.31 (+0.29%, 6) | 8.30 → 8.49 (+0.06%, 6) | 18.32 → 19.10 (+1.90%, 5) |
| Linux B | 8 | 1 | 3.27 → 3.25 (-1.23%, 7) | 18.59 → 17.86 (-3.33%, 8) | 4.79 → 4.89 (+1.68%, 5) | 8.70 → 8.04 (-8.30%, 10) |
| Linux B | 8 | 8 | 1.31 → 1.48 (+10.10%, 4) | 15.48 → 14.46 (-5.29%, 10) | 8.42 → 7.97 (-5.58%, 8) | 20.79 → 21.42 (+3.15%, 4) |
| Mac | 8 | 1 | 4.44 → 3.38 (-20.69%, 15) | 11.17 → 11.62 (+2.62%, 11) | 84.39 → 86.79 (-2.67%, 13) | 92.58 → 90.92 (-4.59%, 13) |
| Mac | 8 | 8 | 3.09 → 2.18 (-12.61%, 14) | 11.05 → 10.81 (-3.37%, 14) | 399.16 → 424.38 (+0.75%, 12) | 412.60 → 424.19 (-2.04%, 13) |
| Mac | 1 | 1 | 2.29 → 2.26 (+6.83%, 5) | 13.96 → 13.85 (+5.32%, 5) | 110.48 → 91.12 (-11.67%, 10) | 99.55 → 109.13 (+11.10%, 4) |
| Mac | 1 | 8 | 1.44 → 1.46 (+5.92%, 5) | 10.78 → 9.84 (-10.04%, 10) | 409.79 → 392.47 (-5.49%, 9) | 458.58 → 457.11 (+1.09%, 5) |

In the shared-root write, eight clients submit the same base. One
succeeds and seven must conflict. In the next phase, different paths
are retried against fresh bases while readers verify both old and
current bytes. The driver requires 35 total conflicts on the shared
root and none with separate roots. No unexpected failure was excluded.

Single-node shared writes regressed on both Linux hosts. Median paired
deltas were +0.42 ms on A and +0.48 ms on B. With the candidate first
or second these were +8.18% or +16.61% on A and −5.38% or +36.45% on B.
Mac showed the opposite sign for writes, but its one-node mixed run was
11.10% slower. Two-node shared mixed work on Linux B rose 20.70%
(+1.88 ms) versus −0.41% on A. At eight nodes, the 6.62% shared write
regression on A shrank to 1.68% on B. The split first read rose 10.10%
on B (+0.13 ms), versus −6.29% on A. Keep these as open performance
risks. The process timings include scheduling, socket and filesystem
work. They do not identify a single cause.

The table sums server CPU in ms and samples resident memory in MiB at
the end of a trial. It excludes the client. Small Linux CPU values are
sensitive to sampling resolution. The footprint includes metadata for
the generated IDs. Shared trials kept 10 Packs and 10 views. Split
trials kept 24 of each. No additional persistent index or replica.

| Host, eight nodes | Roots | User ms | System ms | RSS MiB | Stored bytes |
| --- | --- | --- | --- | --- | --- |
| Linux A | 1 | 10 → 0 | 0 → 0 | 126.86 → 127.04 | 33,988 → 33,918.5 |
| Linux A | 8 | 20 → 30 | 10 → 10 | 129.36 → 129.03 | 180,901 → 180,901 |
| Linux B | 1 | 30 → 40 | 40 → 40 | 127.3 → 127.09 | 33,965 → 33,962 |
| Linux B | 8 | 60 → 65 | 75 → 65 | 129.39 → 129.11 | 180,899 → 180,902.5 |
| Mac | 1 | 131.22 → 128.78 | 325.37 → 305.22 | 149.63 → 149.15 | 33,773.5 → 33,820 |
| Mac | 8 | 110.1 → 114.76 | 322.89 → 323.15 | 150.55 → 143.97 | 180,733 → 180,732 |

### Connection and disk diagnostics

The [first-read driver](../bench/first_read.py) restarts eight processes
for each sample and closes idle seed connections. In reused mode each
node first rejects an unauthenticated HEAD before selecting a root.
The driver verifies one SDK GET per client, actual connection reuse,
timing order and correct content. Priming and process creation are
outside the timed interval. One shared node has already served the seed.
With eight roots every read goes to a different node from its writer.

[Linux B](../bench/results/recovery37-linuxfirst.jsonl) used 12 pairs
per case and [Mac](../bench/results/recovery37-first.jsonl) used 24.
The first two time columns show min/median/P95/max for the entire
eight-reader phase. Next are median times for the slowest GET
per trial. TCP is inside connection acquisition.
The first byte interval starts at acquisition and includes request
transmission and server work. Tail covers the rest of the SDK download.
All values are in ms.

| Host | Roots | TCP state | Baseline | Candidate | Paired (wins) | TCP | Acquire | First byte | Tail |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Linux B | 1 | fresh | 2.85/3.385/3.674/3.674 | 2.815/3.461/3.906/3.906 | +1.18% (6) | 0.178 → 0.284 | 0.367 → 0.434 | 2.546 → 2.374 | 0.283 → 0.309 |
| Linux B | 1 | reused | 2.478/2.745/3.839/3.839 | 2.241/2.714/3.497/3.497 | -7.18% (8) | 0 → 0 | 0.037 → 0.041 | 2.405 → 2.153 | 0.1 → 0.408 |
| Linux B | 8 | fresh | 1.565/1.963/2.245/2.245 | 1.723/1.873/2.386/2.386 | +2.95% (6) | 0.39 → 0.293 | 0.455 → 0.427 | 1.342 → 1.231 | 0.047 → 0.038 |
| Linux B | 8 | reused | 1.107/1.423/1.631/1.631 | 1.044/1.315/1.662/1.662 | -8.61% (8) | 0 → 0 | 0.037 → 0.043 | 1.227 → 1.056 | 0.045 → 0.04 |
| Mac | 1 | fresh | 2.31/4.772/7.822/9.314 | 2.117/5.678/9.87/11.295 | +16.67% (11) | 0.513 → 0.851 | 0.907 → 1.892 | 2.312 → 2.612 | 0.038 → 0.05 |
| Mac | 1 | reused | 1.364/2.454/5.555/5.792 | 1.238/2.555/4.856/5.418 | -11.45% (15) | 0 → 0 | 0.057 → 0.076 | 2 → 1.863 | 0.026 → 0.026 |
| Mac | 8 | fresh | 1.377/2.421/4.085/7.278 | 1.481/3.163/5.394/42.959 | +33.87% (9) | 0.38 → 0.411 | 0.617 → 0.786 | 1.343 → 2.035 | 0.02 → 0.035 |
| Mac | 8 | reused | 0.933/1.796/3.745/4.581 | 0.966/1.811/4.064/5.032 | +35.86% (10) | 0 → 0 | 0.039 → 0.042 | 1.615 → 1.527 | 0.024 → 0.018 |

A separate [12-pair Mac repeat](../bench/results/recovery37-first-repeat.jsonl)
gave +19.60% with new connections and +42.42% with reused connections
on one root. On eight roots it gave −33.57% and −6.36%. The 42.959 ms
outlier in the first run is retained. New connections on one root
were slower in both Mac trace runs. In the first run the median
connection acquisition for the slowest GET rose by 0.985 ms. In the
repeat it fell by 0.282 ms, while time to first byte after acquisition
rose by 0.711 ms. The slow phase did not stay the same. Treat this as
unresolved variance. Neither trace is interchangeable with the default
process trial, which leaves seed connections open. The trace measures
the first GET on a new process group after seeding, with process startup
itself outside the timer.

The [disk-only read](../bench/results/recovery37-cold.jsonl) separates
a new PackFS cache per iteration from a primed cache. It does not flush
the OS cache. Times in µs include page and file verification. The warm
file step reuses verified content. This test omits HTTP and contention.

| Cache | Head | View | Page lookup | Verified small reader | Paired total | Allocations/op |
| --- | --- | --- | --- | --- | --- | --- |
| Cold | 19.58 → 19.26 | 23.53 → 23.15 | 23.03 → 23.02 | 19.87 → 19.54 | −0.51% | 91 → 90 |
| Warm | 16.09 → 16.52 | 0.43 → 0.46 | 0.52 → 0.54 | 0.35 → 0.36 | +2.72% | 28 → 28 |

In the [disk sync test](../bench/results/recovery37-fs.jsonl) the 8 KiB
head file sync took 20.63 → 19.08 ms and its directory sync took
19.89 → 19.51 ms. The page file sync took 0.162 → 0.166 ms and its
directory sync took 19.82 → 19.78 ms. With [16 contenders](../bench/results/recovery37-locks.jsonl),
the median of the mean acquire times rose from 173.17 to 176.56 µs.
Serial acquisition took 13.52 → 13.38 µs. The lock test releases the
lock immediately. It cannot measure the wait behind a real commit.
The underlying sync and lock calls did not change. Do not attribute
the observed timing differences to a change in durability policy.

### Zero and 100 existing applications

The [Linux A](../bench/results/recovery37-prod-idle.jsonl) and
[Linux B](../bench/results/recovery37-idle.jsonl) namespace tests
compare each candidate with itself. Start with zero or 100 idle
applications. Add one project, verify unchanged files and upload one
verified edit with unchanged length and mtime. Each input has 12 pairs.
Use the [pinned source trees](../bench/journey_sources.py) from
sindresorhus/is, nlohmann/json, pallets/click, simple-icons/simple-icons,
kubernetes/client-go and golang/image. No private app data or execution
of sample projects. These are generated edits on real trees.

| Host | Tree | First upload ms | Verified idle ms | Verified edit ms |
| --- | --- | --- | --- | --- |
| Linux A | is | 7.37 → 6.89 (-0.44%, 7) | 3.15 → 4.13 (+1.37%, 5) | 6.33 → 5.65 (-4.08%, 9) |
| Linux A | json | 32.98 → 32.70 (-0.69%, 7) | 4.72 → 4.72 (-2.20%, 7) | 14.67 → 14.32 (-0.71%, 7) |
| Linux A | click | 25.33 → 24.44 (-5.46%, 9) | 6.85 → 6.89 (+0.56%, 5) | 12.10 → 12.42 (+1.69%, 4) |
| Linux A | icons | 83.09 → 82.82 (-0.54%, 6) | 26.18 → 26.62 (+0.58%, 6) | 28.18 → 28.19 (+0.72%, 5) |
| Linux A | client-go | 127.83 → 126.73 (-1.03%, 7) | 29.59 → 29.80 (+0.70%, 4) | 39.53 → 38.88 (-1.55%, 9) |
| Linux A | image | 21.46 → 21.43 (+0.17%, 6) | 4.92 → 5.35 (+0.13%, 6) | 8.19 → 8.50 (+3.17%, 4) |
| Linux B | is | 12.03 → 11.59 (+0.24%, 6) | 4.92 → 4.66 (-3.13%, 7) | 9.90 → 10.19 (+2.33%, 4) |
| Linux B | json | 50.49 → 49.84 (-1.13%, 7) | 6.94 → 7.04 (-1.16%, 7) | 22.80 → 22.98 (+1.27%, 4) |
| Linux B | click | 35.97 → 37.17 (+1.95%, 2) | 8.58 → 8.81 (-0.32%, 6) | 18.50 → 18.32 (-0.04%, 6) |
| Linux B | icons | 115.07 → 115.88 (-0.09%, 6) | 34.40 → 34.81 (+0.70%, 5) | 38.33 → 38.40 (+0.21%, 6) |
| Linux B | client-go | 177.76 → 178.48 (+0.14%, 5) | 38.05 → 38.51 (+1.02%, 3) | 54.73 → 52.22 (-4.68%, 9) |
| Linux B | image | 31.98 → 32.63 (+2.34%, 5) | 7.47 → 7.48 (+0.40%, 6) | 12.59 → 13.22 (+2.52%, 5) |

The previous click idle regression did not recur consistently. The
paired shifts were +0.56% and −0.32%. The separate request-count test
retained 3 GETs, 5 PUTs and 2 lists for the initial write, 2 GETs for
idle and 2 GETs plus 4 PUTs for an edit, at both root counts. No scan
of the other projects is needed. These results cover idle neighbors
only. They do not establish equal latency under simultaneous writes.

Each host passed the separate 24-case matrix of 1, 2, 4 and 8 nodes
with 1, 5, 10, 25, 50 and 100 projects. The [first](../bench/results/recovery37-prod-damage.jsonl)
and [second](../bench/results/recovery37-damage.jsonl) damage and
replay runs each verified 60 exports with no pre-existing applications.
The [five local fault rounds](../bench/results/recovery37-loop.jsonl)
ran 100 candidate checks. The old negative controls for this script
alone use PR 34. The performance baseline remains PR 36.

The [mixed-version drill](../bench/backup_compat.py) created 40 revisions
with the previous build and took a full backup. The old client wrote 40
more with the new server. The new client wrote one with the old server.
The new pair restored the initial version and wrote a differential.
Starting from payloads and the two archives, each server restored the
same 82 revisions, checked contents and exported every revision. All
[164 Linux exports](../bench/results/recovery37-linuxmix.jsonl) matched
the original per-file hashes, including the same-length changes.
The [Mac repeat](../bench/results/recovery37-mix.jsonl) also passed all
164 exports. The full and differential archives were 88,340 and 94,004
bytes. The separate old/new desktop CLI and server check also passed
all four combinations.

### Remaining work

* On the same Linux filesystem, trace successful and losing writes
  separately. Measure time holding the lock, abandoned writes and syncs
  under contention. Preserve head conditions and durability.
* Measure resident memory with concurrent restores and a slow object
  store. Test long histories with caches much smaller than the live
  metadata and measure page retries and listing pagination.
* Validate independent replicas against a trusted checkpoint on a
  schedule. Record exposure time and recovery outcomes for a defined
  reliability target. Fault coverage alone cannot supply that estimate.

### Reproduce PR 37

Use an empty external scratch directory in `D`. Check out 47ca8b4 to
build the candidate CLI and server. Use Bash, Go 1.27, Python 3.10 or
later and the [workflow dependencies](../.github/workflows/recovery.yml).
Keep builds separate from timing. Apply only the test drivers to the
archive of main. The late diagnostic drivers use 929be6c. The commands
below run from that checkout after the two clean builds.

```sh
export GOMAXPROCS=8 TMPDIR="$D" PYTHONDONTWRITEBYTECODE=1
base=8d8d5f055a9a8598e253466602a9a8c0f99e29ca
git worktree add --detach "$D/main" "$base"
git worktree add --detach "$D/candidate" 47ca8b4fb8f96b96c04c7523017ab407c9db27cc
make -C "$D/main" build OUT="$D/old"
make -C "$D/candidate" build OUT="$D/new"
mkdir "$D/archive"
git archive "$base" | tar -x -C "$D/archive"
sed '/^func TestLargeStandaloneScan/,$d' internal/tree/restore_parallel_test.go > "$D/archive/internal/tree/restore_parallel_test.go"
cp internal/tree/cold_read_bench_test.go "$D/archive/internal/tree/"
cp internal/store/{disk_phases,disk_stream}_test.go "$D/archive/internal/store/"
cp server/{cloud,fragmented_restore}_test.go "$D/archive/server/"
for p in internal/tree internal/store server; do
  go -C "$D/archive" test -mod=readonly -c -o "$D/before-${p##*/}.test" "./$p"
  go -C "$D/candidate" test -mod=readonly -c -o "$D/after-${p##*/}.test" "./$p"
  go test -mod=readonly -c -o "$D/driver-${p##*/}.test" "./$p"
done
pair=(python3 bench/pairs.py "$D/before-tree.test" "$D/after-tree.test" --pairs 12)
"${pair[@]}" --time 4x BenchmarkRestoreFragmented BenchmarkRootRestoreScale/{10240,102400} >"$D/scale.jsonl"
"${pair[@]}" --time 8x BenchmarkRecovery/{Full,Differential,Check,Verify}/500 BenchmarkRevisionIO/ColdHistory5ms >"$D/check.jsonl"
"${pair[@]}" --time 200ms BenchmarkChanges/{Single,Cold20} BenchmarkRevisionIO/{WarmHistory,Edit} BenchmarkRootRestore BenchmarkPinnedReaders/{Roots1,Roots8} >"$D/final.jsonl"
"${pair[@]}" --time 500ms BenchmarkRevisionIO/Edit BenchmarkPinnedReaders/Roots8 BenchmarkChanges/Single >"$D/longer.jsonl"
python3 bench/pairs.py "$D/before-store.test" "$D/after-store.test" --pairs 12 --time 20x BenchmarkDiskStage/{Metadata,Pack} >"$D/disk.jsonl"
python3 bench/pairs.py "$D/before-tree.test" "$D/driver-tree.test" --pairs 12 --time 150ms BenchmarkPinnedDisk/{Cold,Warm} >"$D/cold.jsonl"
disk=(python3 bench/pairs.py "$D/before-store.test" "$D/driver-store.test" --pairs 12)
"${disk[@]}" --time 12x BenchmarkDiskPhases/{FileSync,ParentSync}/{Head,Page} >"$D/fs.jsonl"
"${disk[@]}" --time 1000x BenchmarkDiskPhases/LockHead/{Serial,Contended} BenchmarkDiskPhases/ReadHeadWarm >"$D/locks.jsonl"
python3 bench/pair_stats.py "$D"/{scale,check,final,longer,disk,cold,fs,locks}.jsonl
python3 bench/journey_sources.py "$D/sources" is
bins=("$D/old/bin" "$D/new/bin")
python3 bench/parallel.py "$D" "$D/after-server.test" "${bins[@]}" --nodes 8 --pairs 24 >"$D/mac.jsonl"
python3 bench/parallel.py --report "$D/mac.jsonl"
python3 bench/parallel.py "$D" "$D/driver-server.test" "${bins[@]}" --nodes 1 --pairs 12 >"$D/mac1.jsonl"
python3 bench/first_read.py "$D" "$D/driver-server.test" "${bins[@]}" --pairs 24 >"$D/first.jsonl"
python3 bench/backup_compat.py "$D" "${bins[@]}"
python3 bench/compat.py "${bins[@]}" "$D"
git worktree remove "$D/main"
git worktree remove "$D/candidate"
```

See [Recovery drills](../.github/workflows/recovery.yml) for the six
pinned source trees and Linux runs. The local MinIO tests take the
absolute path to a trusted MinIO executable in `PACKFS_TEST_MINIO`.
Run `go test -count=5 -shuffle=3701 -run '^TestMinIO' ./internal/tree`.
They start their own loopback server and disposable storage.

For the [cloud test](../server/cloud_test.go), use separate authorized
test environments with a unique group and prefix. Alternate the
before-server and after-server test drivers with `-test.run '^TestCloud$'`.
Use `PACKFS_TEST_READ_ONLY=1` for LIST only. For approved BOS runs with
versioning confirmed off, set only `PACKFS_TEST_RESTORE=fragmented` or
`PACKFS_TEST_PARALLEL=1` as the scenario. Check cleanup after each run.
Keep logs private. The published data contains only numeric measurements,
variant labels, executable hashes and hashes of disposable prefixes.

## Whole-root restore and concurrent access

**2027-01-02.** [PR 36](https://github.com/wolvever/packfs/pull/36)
compares [4052b34](https://github.com/wolvever/packfs/commit/4052b34a4a3e84201bc8ae409aee66dfb67163e0)
with [4dbd936](https://github.com/wolvever/packfs/commit/4dbd9360ff8f336f1f467a6bfd96955ce3d73d8e).
The [first build](https://github.com/wolvever/packfs/commit/9128263c833a39a380337d963569a4bc570b9a9f)
and [server test correction](https://github.com/wolvever/packfs/commit/0c68b20f571f9a55560b95926b59677e1c07f825)
precede the final fix for shared inline ZIPs. The CLI, wire format and
stored records stay the same. These fault tests cannot establish
99.99999% durability. There were no physical power cuts. Object-store
faults used a fresh loopback MinIO instance. BOS and S3 ran only normal
performance trials.

### Five rounds

The links in this section point to development runs. Each comparison
within a round used two distinct test binaries. The tables below use
the original main branch as the common baseline.

1. **Reject incomplete recovery inputs.** Opening a linked object could
   succeed without returning a byte. Empty bodies and injected body errors
   each allowed two writes. The validator now reads one byte at the last
   required offset. A local MinIO test exposed a second failure. A ZIP
   with intact members can lose its trailer and still pass file checks.
   Use sizes from the existing paginated inventory. Record the largest
   required end for each object, including compressed block ranges.
   Apply this before backup, recovery and collection. This takes one
   integer per live key in place of a flag. No per-file HEAD or new index.
2. **Read adjacent live pages together.** The [first range trial](../bench/results/restore36-range.jsonl)
   cut 10,240-file restore GETs from 22 to 12. A scan joins at most
   1 MiB of adjacent frames of the same object. Each frame keeps its
   digest and decoding checks. The scan skips holes and previously
   checked frames. The benefit depends on the layout of the old pages.
3. **Reduce verification allocations.** Compute fixed-size checksum
   buffers on the stack and reuse the size field when decoding entries.
   Tests distinguish null, missing and negative sizes. A profile of a
   [single edit](../bench/results/restore36-sumalloc.txt) attributed 27.46%
   of sampled allocations to JSON string creation. The [short trial](../bench/results/restore36-sums.jsonl)
   showed 8.02% and 5.90% slower single and cold 20-file edits. A
   [200 ms repeat](../bench/results/restore36-sumlong.jsonl) gave −1.33%
   and −1.71%. Allocation counts fell in both. Timing gains were small.
4. **Use completed immutable history blocks.** Copy a warm block into
   the result after checking its visible prefix. Misses keep four-way
   reads. The [first version](../bench/results/restore36-history.jsonl)
   cut warm history time by 55.94% but could leave a blocked GET running
   after a cached validation error. The regression test forced this
   overlap. Cancel and join workers before returning the error. The
   final implementation pays for the extra cancellation context.
5. **Reuse completed views on direct stores.** The [isolated trial](../bench/results/restore36-pin.jsonl)
   avoided a goroutine for a resident view on pinned reads and writes
   with a base hint. A fresh head still decides retention and retries.
   Fix the process driver to accept two builds with checked pages, require
   distinct clean Git revisions and hashes, and count checked roots for
   both. Disk trials exercise the full server and do not use the direct
   store fast path. Final review found that a replay receipt could reset
   a larger length from a newer revision sharing the same page. Retain
   the maximum and assert real page reuse in the regression test.

### Faults, recovery and compatibility

MinIO RELEASE.2025-10-15T17-29-55Z (9e49d5e7a648f00e26f2246f4dc28e6b07f8c84a)
ran on macOS using a fresh directory, bucket and identity. The Homebrew
bottle SHA-256 was `f399aa93691336acf3ef6f79c08f97f2d43784ecf14d1f535c77bd3813082ee1`.
The test fixes the TCP destination to its own loopback listener. Disk faults
also used isolated temporary trees. All damage stayed off real cloud storage.

| Fault | Required behavior | Observed on the candidate |
| --- | --- | --- |
| Linked ZIP empty, missing last byte or failed body after headers | Stop before publication | No PUT or DELETE. One revision after repair and retry |
| Failed page read, list error, cancellation | Leave the current tree intact | Rejected, prior and new files verified on retry |
| Missing head, view or Pack on MinIO | Do not publish from a stale cache | Both warm and cold restore failed. A missing head blocked a new initial write |
| Valid page substituted under an old name | Check the expected frame | Failed on the replacement. Joined reads still validated the second frame |
| Short Pack with readable members | Reject before recovery writes | Backup, GC, head and metadata recovery refused it. Restoring the exact Pack allowed recovery |
| Shared inline ZIP truncated by one byte | Preserve its required length across receipts | The first candidate missed it. The final check and backup rejected it |
| Same-size change, or truncation after repair | Do not serve bad bytes | Deep check and range preview failed. The client left no checkout |
| Concurrent GC before restore CAS | Keep the previous tree visible | The stale restore returned 409. Another root could use the same path and token |
| Successful CAS with a lost reply, then another edit and collection | Replay the original receipt | A cold retry recovered the same ID after both input views expired |
| Bad cached history prefix during another GET | Cancel work before returning | The blocked GET stopped and the caller received the metadata error |

The old server test expected a successful restore over a short file. It
failed on the first build. It now checks both pre-publication rejection
and truncation after a valid restore. Same-size substitutions still need
content verification. A legacy object without a recorded total can only
be checked through its largest referenced end. A valid older head needs
an independent checkpoint for rollback detection. Keep a separate copy
of payloads. No amount of metadata validation can reconstruct missing
unique bytes. Inventory cannot prevent a race
with a change made outside PackFS.


The [existing five fault rounds](../bench/results/restore36-loop.jsonl)
use PR 34 solely as a negative control. On the candidate each group ran
five times. The [final Linux damage drill](../bench/results/restore36-damage.jsonl)
checked 60 exports across six source trees in recovery and replay, as did
the [first run](../bench/results/restore36-first-damage.jsonl).
The separate concurrency matrix passed all 24 combinations of 1, 2, 4
and 8 nodes with 1, 5, 10, 25, 50 and 100 projects. It checks conflicting
writers, retries through another node, prior bytes and root isolation.
These nodes share one backend on one host. The test does not measure
a network partition between hosts.

[Local fault and compatibility results](../bench/results/restore36-faults.txt)
include the same tests on main and five shuffled passes on the candidate.
The disk compatibility test verified all four old/new client and server
combinations, including unusual paths. A separate `is` drill used generated
edits. Publish 40 revisions with both old binaries, take a full backup,
then publish 40 with the old client and new server. Publish once with
the new client and old server. Restore the first tree with the new pair
and take a differential backup. From payloads alone plus the old full
and new delta, each version of the server restored and verified all 82
historical ZIP exports. The two backups occupied 89,529 and 95,240 bytes.

### Matched Go trials on Mac

Apple M1, 16 GiB, macOS 26.5.1, external APFS SSD over USB, Go 1.27.0,
GOMAXPROCS 8. The simulated stores track required sizes but their
listing checks presence only. Disk, MinIO and BOS exercised the size
comparison. The cold history test alone
adds a 5 ms delay per request. The process and cloud tests below use
different backends. Each row gives the before and after medians. Paired
change is the median of individual after/before ratios minus one.
With 12 pairs the nearest-rank P95 is the maximum. Run
`bench/pair_stats.py` on the JSONL files for min, median, P95 and max.
Raw records include order, binary hashes, process usage and status.

[Scale](../bench/results/restore36-scale.jsonl) alternates two snapshots
with one changed file. The input has one stored ZIP per 1,024 files.
Each run times four restores, each with a new receipt. It verifies all
content before and after the loop. [Check](../bench/results/restore36-check.jsonl)
uses six iterations at 500 retained versions or 512 for cold history.
[Final](../bench/results/restore36-final.jsonl) uses 200 ms per benchmark.
Eight simulated direct-store nodes have private caches in the pinned
tests. A successful warm read still costs a head GET.

| Operation | Median ms | Paired | Wins / 12 | GET | KiB allocated | Allocations |
| --- | --- | --- | --- | --- | --- | --- |
| Restore 10,240 | 16.3072 → 16.1008 | -1.15% | 11 | 22 → 12 | 14,774.2 → 11,966.1 | 32,448 → 21,745 |
| Restore 102,400 | 160.1552 → 155.7776 | -2.39% | 10 | 202 → 102 | 139,816.4 → 111,681.1 | 321,972.5 → 215,013 |
| Cold history, 5 ms | 31.5985 → 31.8426 | +0.70% | 4 | 16 → 16 | 1,087.3 → 1,031.3 | 4,882.5 → 3,979.5 |
| Delta backup 500 | 9.1951 → 8.7877 | -4.28% | 8 | 6 → 6 | 38,767 → 37,957.5 | 39,487.5 → 33,570.5 |
| Check 500 | 4.1741 → 4.1179 | -2.29% | 7 | 1,017 → 1,017 | 4,006.2 → 3,198 | 26,003.5 → 20,091 |
| Verify 500 | 6.8482 → 6.3215 | -5.70% | 9 | 1,517 → 1,517 | 6,906.3 → 5,902.2 | 36,653.5 → 28,217.5 |
| Warm history | 0.0473 → 0.0262 | -47.67% | 12 | 1 → 1 | 105.8 → 104 | 88 → 62 |
| Edit at 512 | 0.0818 → 0.0861 | +0.92% | 4 | 1 → 1 | 110.5 → 110.1 | 199 → 183 |
| One edit | 0.3321 → 0.3468 | +2.80% | 3 | 1 → 1 | 232.8 → 236.2 | 518.5 → 446.5 |
| 20 edits, cold | 14.18 → 13.8862 | -1.01% | 10 | 17.6 → 17.6 | 9,811.2 → 9,655.1 | 18,307.5 → 14,331.5 |
| Pinned, one root | 0.001903 → 0.001178 | -38.58% | 12 | 1 → 1 | 2.8 → 2.3 | 30 → 21 |
| Pinned, eight roots | 0.001744 → 0.0012 | -31.17% | 11 | 1 → 1 | 2.8 → 2.3 | 30 → 21 |
| Restore 1,024 | 1.786 → 1.7284 | -3.93% | 11 | 4 → 3.5 | 1,440.1 → 1,151.6 | 3,373.5 → 2,301 |

| Mac process group | User s | System s | Peak RSS MiB |
| --- | --- | --- | --- |
| scale | 2.209 → 2.071 | 0.307 → 0.284 | 163.82 → 91.953 |
| check | 0.36 → 0.346 | 0.063 → 0.057 | 37.625 → 37.508 |
| final | 3.572 → 3.063 | 0.785 → 0.639 | 89.086 → 87.82 |

The scale pair at 102,400 files read 798,617 and 798,668.5 bytes.
Both versions used one listing and two PUTs per restore. The lower
request count matters more with network latency. The 500-version
verification still read every required file. Differential backup used
a full backup of the preceding revision. It still pays for validation
of that archive. A single edit in 10,240 entries was 2.80% slower
despite fewer allocations. The 20-edit case resets the cache on every
iteration. The time-based groups run variable iteration counts. Their
process totals include setup and verification and are not CPU per edit.

Earlier matched Mac trials of the [restore](../bench/results/restore36-first-scale.jsonl),
[checks](../bench/results/restore36-first-check.jsonl) and
[other operations](../bench/results/restore36-first-final.jsonl)
used 9128263. Verification improved 6.74% in that run. The one-edit
timing changed by −0.52%. Do not infer a general edit speedup.

### Shared and separate roots

The [Linux process trial](../bench/results/restore36-linux.jsonl) ran on
GitHub Actions with Linux 7.0.0-1024-azure, ext4, EPYC 7763, 15 GiB,
Go 1.27.0 and GOMAXPROCS 4. The [job](https://github.com/wolvever/packfs/actions/runs/53174274147)
tested merge tree `6c9ba0f`, identical to 4dbd936. Other runners are
separate samples. [Mac](../bench/results/restore36-mac.jsonl) and the
[Mac repeat](../bench/results/restore36-mac24.jsonl) used eight processes
on the external disk. Each population starts new servers on fresh storage.
Each seed contains three TypeScript files and a short `/value` marker.
The cold phase waits for eight initial pinned reads of that marker. Warm reads repeat 32 times per client.
Mixed access adds readers during distinct writes. Only the single-root
case retries competing writes against newer heads. Values are milliseconds
with paired change and wins in parentheses. Each row has 12 pairs except
mac24, which has 24.

| Run | Nodes | Roots | Cold read | Warm reads | Write | Mixed | Retry |
| --- | --- | --- | --- | --- | --- | --- | --- |
| linux | 1 | 1 | 1.77 → 1.86 (+1.14%, 5) | 24.79 → 23.83 (-3.08%, 7) | 6.24 → 6.15 (-8.50%, 7) | 10.38 → 9.35 (-13.54%, 10) | 32.07 → 32.35 (+2.39%, 5) |
| linux | 1 | 8 | 1.62 → 1.53 (-2.61%, 6) | 22.89 → 22.37 (-2.02%, 6) | 9.83 → 9.68 (-1.20%, 7) | 18.03 → 18.35 (-1.24%, 7) | N/A |
| linux | 2 | 1 | 2.24 → 2.40 (+4.95%, 4) | 22.86 → 22.89 (+0.28%, 5) | 5.52 → 6.07 (+3.83%, 5) | 11.34 → 10.79 (-3.92%, 7) | 31.38 → 30.25 (+0.28%, 6) |
| linux | 2 | 8 | 1.62 → 1.50 (-5.57%, 8) | 22.40 → 22.27 (+0.20%, 5) | 8.22 → 7.79 (-2.56%, 9) | 18.36 → 18.06 (-1.90%, 7) | N/A |
| linux | 4 | 1 | 2.62 → 2.59 (+0.98%, 6) | 23.20 → 23.33 (+0.83%, 4) | 4.92 → 4.82 (-1.30%, 7) | 10.53 → 10.58 (+4.02%, 5) | 30.52 → 31.28 (+6.24%, 5) |
| linux | 4 | 8 | 1.25 → 1.34 (+6.00%, 4) | 20.21 → 20.25 (+1.71%, 5) | 8.22 → 8.08 (-1.71%, 6) | 20.26 → 20.73 (+2.49%, 4) | N/A |
| linux | 8 | 1 | 3.48 → 3.74 (+5.17%, 4) | 25.66 → 25.16 (-1.35%, 8) | 4.45 → 4.68 (+2.72%, 4) | 10.90 → 10.76 (-2.73%, 8) | 31.77 → 32.00 (+0.21%, 6) |
| linux | 8 | 8 | 1.65 → 1.66 (-0.40%, 6) | 23.75 → 22.61 (-0.21%, 7) | 8.91 → 8.52 (-0.51%, 7) | 24.76 → 24.23 (-2.20%, 7) | N/A |
| mac | 8 | 1 | 4.43 → 4.81 (+14.34%, 4) | 13.62 → 11.74 (-17.90%, 7) | 93.71 → 90.34 (+1.88%, 6) | 98.23 → 97.99 (+1.51%, 6) | 632.63 → 611.14 (+2.68%, 4) |
| mac | 8 | 8 | 3.36 → 2.71 (-14.01%, 7) | 9.33 → 10.25 (+3.89%, 5) | 362.33 → 369.16 (+9.00%, 3) | 410.80 → 386.24 (+1.99%, 6) | N/A |
| mac24 | 8 | 1 | 4.14 → 4.29 (+11.04%, 11) | 14.66 → 13.33 (-4.91%, 14) | 73.91 → 76.21 (+1.44%, 12) | 79.46 → 74.75 (-4.69%, 14) | 464.91 → 461.68 (-0.80%, 13) |
| mac24 | 8 | 8 | 2.56 → 2.99 (+27.19%, 10) | 10.35 → 10.89 (+0.38%, 12) | 373.81 → 396.64 (-4.33%, 13) | 411.37 → 381.89 (-2.53%, 13) | N/A |

At eight nodes, shared and separate mixed access improved slightly on
Linux. Cold reads on a shared root took 5.17% longer. Four-node retries
on one root and cold reads on eight roots took 6.24% and 6.00% longer.
[First Linux](../bench/results/restore36-first-linux.jsonl) used a separate
EPYC 7763 runner and the [repeat](../bench/results/restore36-repeat-linux.jsonl)
used an EPYC 9V45. The shared eight-node cold phase changed by +6.72%
and −3.85% in those runs. Do not pool these hosts.

In the [first Mac run](../bench/results/restore36-first-mac.jsonl) the
shared write phase regressed by 16.55%. It changed by +1.88% and +1.44%
on the final build. Split writes were 7.72% and 9.00% slower in the first
two runs. The extra 24 pairs gave −4.33%. Server CPU did not consistently
fall. Shared cold reads were 13.83%, 14.34% and 11.04% slower. In mac24
the median paired difference was +0.525 ms. Running the candidate first
gave −3.1% and running it second gave +27.2%. Split cold reads switched
from −14.01% to +27.19%. Shared seeding was also slower (+5.58% and
+8.12% on the final build). The disk path keeps the same locks, storage
writes and sync operations. These measurements cannot isolate connection
startup, page decoding or disk sync time. Cold reads remain a risk.
Measure these phases separately before changing durability behavior.

The following medians sum server usage across eight processes. RSS is a
sample at the end of the trial. It is not peak memory. The driver excludes
client resource usage from these totals. Each shared trial retained 10
packs and 10 views. Storage differences below include variable metadata
encoding. There is no new persisted side index or replica.

| Run, eight nodes | Roots | Server user ms | Server system ms | Server RSS MiB | Stored bytes | Conflicts |
| --- | --- | --- | --- | --- | --- | --- |
| linux | 1 | 40 → 40 | 80 → 80 | 127.6 → 127.4 | 33,890 → 33,885 | 35 → 35 |
| linux | 8 | 70 → 70 | 120 → 110 | 130.1 → 129.8 | 180,901.5 → 180,897.5 | 0 → 0 |
| mac | 1 | 144.4 → 134.5 | 322.5 → 337.5 | 149.6 → 150.4 | 33,834.5 → 33,803.5 | 35 → 35 |
| mac | 8 | 109.3 → 110.2 | 317.5 → 332.4 | 152.1 → 151.4 | 180,733 → 180,730 | 0 → 0 |
| mac24 | 1 | 134.1 → 157 | 328.3 → 377.6 | 149.3 → 150 | 33,800.5 → 33,805 | 35 → 35 |
| mac24 | 8 | 107 → 111.9 | 311.8 → 322.4 | 151.7 → 151.2 | 180,734 → 180,732 | 0 → 0 |

### Zero or 100 other applications

Use the same final binary on both sides. Each [Linux pair](../bench/results/restore36-idle.jsonl)
adds one application to an empty store or beside 100 idle roots. Each input
has 12 pairs. The [pinned trees](../bench/journey_sources.py) are selections
from sindresorhus/is, nlohmann/json, pallets/click, simple-icons/simple-icons,
kubernetes/client-go and golang/image. No private sources or fixture
programs ran. The verified edit kept file size and mtime.

| Source | Upload ms | Idle sync ms | One edit ms |
| --- | --- | --- | --- |
| is | 13.12 → 12.97 (-1.70%, 7) | 5.34 → 5.25 (-1.31%, 8) | 9.77 → 9.78 (+0.44%, 5) |
| json | 49.09 → 49.25 (+3.01%, 5) | 7.15 → 7.11 (+0.16%, 5) | 23.95 → 22.91 (-7.06%, 8) |
| click | 39.56 → 39.46 (+2.23%, 5) | 9.83 → 10.45 (+7.88%, 3) | 19.71 → 18.86 (-4.44%, 9) |
| icons | 124.85 → 124.25 (-1.12%, 9) | 43.34 → 43.21 (-1.40%, 8) | 48.11 → 46.99 (-2.50%, 10) |
| client-go | 182.20 → 182.69 (+0.35%, 4) | 46.66 → 45.41 (-3.36%, 9) | 63.31 → 62.39 (-1.56%, 6) |
| image | 34.53 → 34.09 (-2.80%, 8) | 8.11 → 8.17 (+3.44%, 5) | 13.72 → 13.40 (+1.91%, 6) |

Upload deltas ranged from −2.80% to +3.01%. The separate request test
matched at both populations in all 12 repeats. GET/PUT/LIST counts were
3/5/2 on first sync, 2/0/0 on idle and 2/4/0 on edit. Other roots kept
their fingerprints. Idle sync for click regressed 7.88% (9.83 to 10.45 ms).
The [first](../bench/results/restore36-first-idle.jsonl) and
[repeat](../bench/results/restore36-repeat-idle.jsonl) runs showed −2.10%
and −5.73% on different runners. This comparison does not establish
equivalence under active load.

### Real object stores

[Sanitized trials](../bench/results/restore36-cloud.jsonl) use separate
server test binaries. Each binary includes the same restore workload.
The meter counts calls at the PackFS store boundary. A walk can page.
GET includes ranges. The byte counters exclude headers, native client
traffic, provider retries, setup, validation after restore and cleanup.
The S3 LIST time excludes the version-status request.

| Operation | Median ms | Paired | Wins / 12 | GET (range) | PUT | Walk | Bytes read | Bytes sent |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| BOS seed | 1,578.5 → 1,582.5 | -4.11% | 7 | 4 → 4 (0 → 0) | 5 → 5 | 1 → 1 | 602,651 → 602,651 | 210,701 → 210,701 |
| BOS edit | 391 → 398.5 | +0.94% | 6 | 3 → 3 (1 → 1) | 4 → 4 | 0 → 0 | 27,057 → 27,056 | 27,401.5 → 27,406 |
| BOS restore | 984.5 → 549 | -44.17% | 12 | 12 → 4 (9 → 1) | 2 → 2 | 1 → 1 | 211,295 → 211,305 | 1,667 → 1,667.5 |
| S3 empty LIST | 678.5 → 670.5 | -1.62% | 9 | 0 | 0 | 1 | N/A | N/A |

The BOS (bj) test publishes 4,096 small files, changes one and restores the
first tree from another server instance. It checks the parent, entry
counts and the changed path in all three versions. Joining nine ranges
reduced round trips while reading almost the same bytes. Restore times
spanned 785–1,076 ms before and 420–603 ms after. Other operations
showed no consistent speedup. A single additional pair with two nodes
and two projects took 1,941 and 1,823 ms. Both used 40 GETs including
six ranges, 26 PUTs, two walks, 12,228 bytes read and 7,066 submitted.
One pair cannot establish a performance change.

BOS confirmed versioning was never enabled. Cleanup verified 26 unique
empty prefixes after removing 256 objects in the final sweeps. No
multipart upload was needed. S3 (us-west-2) could list an unused prefix but could
not confirm version status. S3 writes and restore remain unmeasured.
There was no damage injection, retention change or production prefix
access on either service.

### Reproduce

Use an external scratch directory in `D`. Check out 4dbd936 in a
clean tree. These commands use Bash, Go 1.27 and Python 3.10 or later
with the [workflow dependencies](../.github/workflows/recovery.yml).
The archive supplies the main implementation plus the two test fixtures.
Build both process servers in clean Git trees. The process driver checks
the two VCS revisions, both executable hashes and the input fingerprint.

```sh
export GOMAXPROCS=8 TMPDIR="$D"
base=4052b34a4a3e84201bc8ae409aee66dfb67163e0
git worktree add --detach "$D/main" "$base"
make -C "$D/main" build OUT="$D/old"
make build OUT="$D/new"
go test -mod=readonly -c -o "$D/driver.test" ./server
go test -mod=readonly -c -o "$D/after.test" ./internal/tree
mkdir "$D/archive"
git archive "$base" | tar -x -C "$D/archive"
cp internal/tree/{restore_bench,pinned_bench}_test.go "$D/archive/internal/tree/"
go -C "$D/archive" test -mod=readonly -c -o "$D/before.test" ./internal/tree
pair=(python3 bench/pairs.py "$D/before.test" "$D/after.test" --pairs 12)
"${pair[@]}" --time 4x BenchmarkRootRestoreScale/{10240,102400} >"$D/scale.jsonl"
"${pair[@]}" --time 200ms BenchmarkChanges/{Single,Cold20} \
  BenchmarkRevisionIO/{WarmHistory,Edit} BenchmarkRootRestore \
  BenchmarkPinnedReaders/{Roots1,Roots8} >"$D/final.jsonl"
"${pair[@]}" --time 6x BenchmarkRecovery/{Differential,Check,Verify}/500 \
  BenchmarkRevisionIO/ColdHistory5ms >"$D/check.jsonl"
python3 bench/pair_stats.py "$D"/{scale,check,final}.jsonl
python3 bench/journey_sources.py "$D/sources" is
python3 bench/parallel.py "$D" "$D/driver.test" "$D/old/bin" "$D/new/bin" \
  --nodes 8 --pairs 12 >"$D/mac.jsonl"
python3 bench/parallel.py --report "$D/mac.jsonl"
python3 bench/compat.py "$D/old/bin" "$D/new/bin" "$D"
git worktree remove "$D/main"
```

Use `PACKFS_TEST_MINIO` only for the absolute path of a trusted
local MinIO binary. The test starts a loopback service with disposable
data and credentials. It accepts no existing bucket or server address.

```sh
PACKFS_TEST_MINIO="$MINIO_BINARY" go test -count=5 -shuffle=3601 \
  -run '^Test(MinIORestoreFaults|RestoreShortPack|RestoreShortInlinePack|RestoreReadFailures|RestorePageRanges|RestoreAcrossNodes|RecoveredRootRequiresPayloadVerification)$' \
  ./internal/tree ./server
```

For an authorized disposable cloud prefix, use the [cloud harness](../server/cloud_test.go).
Build the old driver with the same test case, excluding the new optional
listing interface from the old meter.

```sh
sed '/^func (c \*cloudStore) WalkSizes(/,/^}/d' server/cloud_test.go >"$D/archive/server/cloud_test.go"
go -C "$D/archive" test -mod=readonly -c -o "$D/old-driver.test" ./server
PACKFS_TEST_READ_ONLY=1 "$D/driver.test" -test.run '^TestCloud$' -test.v
```

Keep logs private. Use only the numeric counters and elapsed times.
For the BOS trial, alternate the old and new drivers. Set only
`PACKFS_TEST_RESTORE=1` or `PACKFS_TEST_PARALLEL=1` for the selected
case in the isolated test environment. Every run requires its own
prefix and verified cleanup. Do not use those flags for read-only access.

## Five fault drills and filesystem restore

**2027-01-02.** [PR 35](https://github.com/wolvever/packfs/pull/35)
starts from [c561b92](https://github.com/wolvever/packfs/commit/c561b92f786bda185be88ff0b8053c1723158b1d)
and tests [453fe47](https://github.com/wolvever/packfs/commit/453fe47305a82e83dd5ac781a9160b400b0bef50)
after a first build at [7612d99](https://github.com/wolvever/packfs/commit/7612d99c3eb18abddcb94ddad7a520c3d1916351).
The scope is durability of acknowledged files and revisions during
retention. These checks cannot establish 99.99999% annual durability.
They exercise specific failure paths on working filesystems. Physical
power loss, independent replica loss and multi-host network partitions
remain untested.

### Faults and controls

[The loop](../bench/reliability.py) overlays one regression test at a
time on an archive of PR 34. Each baseline must fail that test with the
expected symptom. Each candidate round runs four named tests five times.
An absent test, skip, wrong failure or build error fails the run. The
[local records](../bench/results/five-faults.jsonl) show all five
reproductions and 100 passing top-level test executions. Subtests and
repeat executions do not count as independent durability samples.

| Round | Fault seen on the baseline | Corrective action | Effect on normal operations |
|---|---|---|---|
| 1 | A valid old page with matching names replaced a newer page. Reads and GC accepted it. | Bind each new decoded range to the view. Check row and listing cache identity. | 76 bytes per new page reference before view compression, including references carried to later views. |
| 2 | A changed request hash in a rotated receipt made a different request look successful. | Verify each required row. Keep valid prefixes readable after a damaged row expires. | 99 bytes per rotated row and 17 bytes per block descriptor. Cold reads check each receipt. |
| 3 | A prior non-tip token changed without changing the checkpoint tip, even across rotation. | Compare all overlapping recent receipts before advancing the backup. | Reuse records already read by the checkpoint check. |
| 4 | Changing a chunk recipe to point at an existing pack allowed GC to remove the original pack. | Bind stored recipes to their relative keys. Keep replay inputs compatible. | 99 bytes per newly stored recipe. |
| 5 | Malformed or repeated idempotency headers reached publication. Three requests made nine writes. | Reject invalid UTF-8 and duplicate headers with HTTP 400 before a write. Preserve valid UTF-8 retries. | No extra storage calls. |

The first four checks use metadata that PackFS already reads. They add
no side objects. Upgrade all writers and maintenance tools. A legacy
writer can omit a check on a carried reference. Keep a separate trusted
checkpoint and a payload copy. A valid earlier root can still replace
the current root without breaking its checksums.

### Filesystem operations

After warming the server cache, remove the old view, a page or a file
pack separately. Each whole-root restore previously made two writes
and published a broken revision. Each now stops before any write. The
current revision stays readable. Once the object is repaired, a
retry returns the same restored ID. The restore checks one snapshot's
metadata and walks the root prefix, including names from other revisions.
It checks presence. Use `-verify-content` to check the bytes.

A separate [two-node test](../server/filesystem_race_test.go) races a
directory move with a nested write or recursive delete. A current walk
matches one complete revision. A retained cursor survives the winning
commit and server restart. The losing request returns 409. Retry on a
fresh server preserves the winner's ID. Both snapshots and an unrelated
sibling are checked byte for byte. Both tests ran five times each on Mac
and Linux on the first build. The final build repeated both on Linux.
An additional [Mac race run](../bench/results/five-final-race.txt) ran
18 tests 12 times each with seed 3506. All 216 top-level tests passed
without a skip. They include restore, competing directory mutations,
GC, rotation, checkpoint checks and retry after a lost reply.

### Cost of integrity checks

Final build on Mac, simulated storage, no network. The [Go comparison](../bench/results/five-finalmeta.jsonl)
uses 12 alternating pairs with 20 iterations per operation. The [backup
comparison](../bench/results/five-finalbackup.jsonl) uses three iterations
per operation and 12 pairs. The server workloads and the real BOS run
are separate. Each cell shows baseline → candidate medians. The change
column uses the median of within-pair ratios. Wins count faster candidate
runs. A dash means the benchmark does not record the metric.

* RevisionIO keeps 512 revisions. Changes starts with 10,240 files.
  Stored bytes count newly written views and leaves only. The cold edit
  changes 20 files with a fresh cache.
* RootRestore alternates two retained 1,024-file snapshots with a
  one-file difference, publishes each restore and verifies contents
  before and after timing. Its extra reads and the prefix walk are
  intentional. Missing references must stop the restore before the
  current head can change. Read bytes exclude listing bodies.
* Recovery measures a differential backup and a metadata check after
  500 revisions. An integrity check reads all retained metadata.
  Uncompressed receipts and page checks add storage and cold-read work.

| Operation | ms | Paired change | Wins | KiB allocated | Allocations | GET | PUT | LIST | Stored B | Read B |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| RevisionIO/WarmHistory | 0.04 → 0.05 | 45.9% | 1 | 105.60 → 105.86 | 88.00 → 88.00 | 1.00 → 1.00 | 0.00 → 0.00 | — | — | — |
| RevisionIO/Edit | 0.07 → 0.08 | 18.81% | 1 | 100.63 → 108.18 | 189.50 → 207.00 | 1.00 → 1.00 | 4.05 → 4.05 | — | — | — |
| Changes/Single | 0.42 → 0.47 | 13.02% | 1 | 289.97 → 308.95 | 660.00 → 690.00 | 1.05 → 1.05 | — | — | 5678.00 → 6675.00 | — |
| Changes/Cold20 | 11.43 → 12.28 | 7.51% | 0 | 8363.62 → 8592.35 | 16048.50 → 16389.50 | 17.90 → 17.90 | — | — | 153964.50 → 158321.00 | — |
| RootRestore | 0.02 → 1.78 | 8624.6% | 0 | 14.67 → 1431.11 | 113.00 → 3386.00 | 1.00 → 4.00 | 2.00 → 2.00 | 0.00 → 1.00 | — | 637.00 → 9133.50 |
| Recovery/Differential/500 | 8.03 → 8.60 | 7.47% | 1 | 38250.71 → 38768.73 | 35537.00 → 39493.50 | 6.00 → 6.00 | — | 1.00 → 1.00 | — | 23776.00 → 24438.00 |
| Recovery/Check/500 | 3.38 → 3.87 | 15.69% | 1 | 3395.15 → 4009.58 | 22060.00 → 26015.00 | 1017.00 → 1017.00 | — | 1.00 → 1.00 | — | 408692.50 → 494719.50 |

**What changed after profiling.** On the first build, [allocation
samples](../bench/results/five-profiles.txt) attributed 5.41% of objects
in Changes/Single to hex decoding. Checking the 64 lowercase hex
characters directly removed one allocation per validation. The
[isolated test](../bench/results/five-trim.jsonl) compares 7612d99 with
that change alone. Median allocations per edit fell from 723 to 697.
For 20 cold edits they fell from 16,613.5 to 16,385.5. The paired time
changes were −0.89% and −0.25%. The restore used 3,380 allocations
instead of 3,389 and took 3.77% less time. These 12 pairs at 20
iterations give little evidence for a wall time improvement.

**Remaining costs.** The first [metadata](../bench/results/five-metadata.jsonl)
and [backup](../bench/results/five-backup.jsonl) comparisons used the
same setup against 7612d99. Repeat tests with [200 ms
samples](../bench/results/five-longer.jsonl) changed the warm history
estimate from +75.34% to +13.12%, single edit from +13.68% to +17.28%,
cold edits from +8.74% to +2.68% and history edit from +3.37% to +13.77%.
The short history tests are sensitive to run length. The [25-iteration
retest](../bench/results/five-longcheck.jsonl) still showed slower
metadata checks (+20.55% after +14.94%) and restores (0.022 → 1.79 ms).
Differential backup changed direction between builds (−1.39% then
+7.47%). The extra bytes and allocations remain. Treat gains or losses
on the simulated store separately from end-to-end times. In particular,
one prefix walk can require many paginated requests on object storage.
The restore cost buys a check before a destructive overwrite. The next
target is to bound that walk while preserving evidence of object presence.

### Shared and independent roots

The [first Linux runner](https://github.com/wolvever/packfs/actions/runs/53164905852)
used Linux 7.0.0-1021-aws, Intel Xeon 6975P-C, 15 GiB, ext4 and
GOMAXPROCS 4. Its merge tree matched the tested commit. Mac used
macOS 26.5.1, Apple M1, 16 GiB, USB APFS SSD and GOMAXPROCS 8. Both
used Go 1.27.0. Process tests run on loopback with private server
caches and one shared disk store per trial.
The [final Linux runner](https://github.com/wolvever/packfs/actions/runs/53166680761)
used Linux 7.0.0-1024-azure, AMD EPYC 7763, 15 GiB, ext4 and
GOMAXPROCS 4. Its merge tree also matched the tested commit.

Use the [same eight-reader and eight-writer waves](#concurrent-client-workload)
with fresh servers and independent caches. Both versions must produce
checked heads. Only the candidate must have the expected new page checks
on all current roots. A separate reader checks each store after timing.
Times are ms, baseline → candidate median, median paired change and wins
out of 12 alternating pairs. Negative values mean less time. Keep
each host and run separate. Rows marked “final” use 453fe47. Mac A,
Mac B and Linux use 7612d99. All runs compare against c561b92.

| Host | Processes | Roots | Seed | 256 pinned reads | 8 writes | Mixed | Retry |
|---|---:|---:|---:|---:|---:|---:|---:|
| Mac final A | 8 | 1 | 194.32 → 185.00 (-2.00%, 6) | 11.26 → 11.27 (-0.69%, 7) | 80.63 → 76.78 (+3.54%, 5) | 84.35 → 95.67 (+15.42%, 4) | 547.50 → 581.33 (-3.80%, 8) |
| Mac final A | 8 | 8 | 994.30 → 971.17 (-4.89%, 9) | 10.21 → 10.25 (+1.77%, 6) | 408.04 → 384.56 (-2.36%, 7) | 408.62 → 372.71 (-3.29%, 6) | N/A |
| Mac final B | 8 | 1 | 226.93 → 209.67 (-9.09%, 9) | 13.37 → 16.94 (+11.55%, 2) | 95.40 → 100.43 (-3.02%, 7) | 105.66 → 108.51 (-3.87%, 7) | 667.56 → 664.16 (-2.13%, 7) |
| Mac final B | 8 | 8 | 907.26 → 839.07 (-4.38%, 8) | 10.08 → 9.86 (-9.01%, 9) | 363.45 → 346.34 (-4.13%, 6) | 420.43 → 354.40 (+0.78%, 6) | N/A |
| Linux final | 1 | 1 | 8.43 → 8.17 (-3.46%, 8) | 23.36 → 23.55 (+0.32%, 6) | 6.15 → 6.11 (+4.65%, 5) | 9.60 → 9.47 (+2.07%, 6) | 29.59 → 30.59 (+0.46%, 6) |
| Linux final | 1 | 8 | 29.16 → 29.40 (+1.85%, 4) | 21.49 → 21.00 (-0.52%, 7) | 9.66 → 9.29 (+0.31%, 6) | 17.55 → 18.01 (+1.10%, 5) | N/A |
| Linux final | 2 | 1 | 8.41 → 8.55 (+1.91%, 4) | 22.58 → 23.07 (-2.37%, 7) | 5.14 → 5.33 (+5.12%, 3) | 10.30 → 11.31 (+5.62%, 4) | 28.21 → 28.44 (+2.19%, 3) |
| Linux final | 2 | 8 | 27.86 → 27.40 (-1.78%, 9) | 23.56 → 21.66 (-7.98%, 11) | 8.07 → 8.00 (+4.20%, 4) | 17.15 → 16.90 (-1.02%, 6) | N/A |
| Linux final | 4 | 1 | 8.47 → 8.60 (+1.16%, 6) | 22.80 → 23.23 (+2.23%, 4) | 4.30 → 4.61 (+11.96%, 3) | 11.00 → 10.04 (-3.22%, 7) | 29.72 → 29.52 (-0.41%, 6) |
| Linux final | 4 | 8 | 28.20 → 28.57 (+2.63%, 5) | 20.13 → 20.39 (+0.14%, 6) | 7.81 → 7.68 (+2.66%, 5) | 19.88 → 20.14 (+1.58%, 3) | N/A |
| Linux final | 8 | 1 | 8.61 → 8.53 (-1.14%, 8) | 24.22 → 24.00 (-1.39%, 7) | 4.39 → 4.34 (-1.08%, 6) | 10.27 → 10.18 (+0.74%, 6) | 30.75 → 31.93 (+4.60%, 4) |
| Linux final | 8 | 8 | 30.49 → 30.28 (-0.03%, 6) | 22.97 → 22.58 (+1.59%, 5) | 8.15 → 8.50 (+3.51%, 5) | 23.94 → 24.09 (+1.59%, 5) | N/A |
| Mac A | 8 | 1 | 195.84 → 166.66 (-9.35%, 7) | 12.53 → 13.50 (+4.71%, 4) | 86.58 → 72.65 (+2.41%, 5) | 91.62 → 94.64 (+0.48%, 6) | 626.55 → 610.72 (+0.38%, 6) |
| Mac A | 8 | 8 | 813.05 → 858.62 (+2.21%, 5) | 11.18 → 12.29 (+10.55%, 4) | 360.23 → 344.43 (-8.83%, 9) | 345.81 → 349.76 (-1.68%, 6) | N/A |
| Mac B | 8 | 1 | 196.37 → 186.93 (-6.83%, 7) | 12.41 → 11.86 (-2.85%, 6) | 81.14 → 86.34 (+6.84%, 3) | 91.20 → 100.01 (-3.38%, 7) | 612.13 → 609.11 (-10.77%, 7) |
| Mac B | 8 | 8 | 949.38 → 1032.24 (+11.38%, 3) | 10.76 → 11.23 (-5.37%, 6) | 401.97 → 424.41 (+8.35%, 5) | 435.03 → 449.72 (+6.36%, 3) | N/A |
| Linux | 1 | 1 | 5.35 → 5.17 (-3.16%, 7) | 13.38 → 13.13 (-1.67%, 8) | 3.63 → 4.30 (+11.60%, 3) | 5.40 → 5.68 (+4.57%, 5) | 18.56 → 18.66 (+5.35%, 5) |
| Linux | 1 | 8 | 17.16 → 17.34 (-0.03%, 6) | 10.18 → 10.17 (+0.10%, 6) | 5.55 → 5.29 (-7.26%, 10) | 9.79 → 10.38 (+3.38%, 6) | N/A |
| Linux | 2 | 1 | 5.68 → 5.67 (+2.13%, 5) | 11.71 → 11.78 (+0.52%, 6) | 3.82 → 3.14 (-13.95%, 8) | 6.24 → 5.90 (-5.22%, 6) | 18.11 → 19.14 (+1.88%, 5) |
| Linux | 2 | 8 | 15.97 → 16.08 (+2.00%, 5) | 11.14 → 11.26 (+1.80%, 4) | 3.98 → 4.24 (+6.06%, 4) | 10.29 → 10.38 (-0.46%, 7) | N/A |
| Linux | 4 | 1 | 5.77 → 5.74 (-0.42%, 6) | 11.70 → 11.86 (+1.32%, 4) | 2.65 → 2.71 (+11.81%, 5) | 6.19 → 6.00 (-3.87%, 7) | 18.79 → 19.34 (-2.94%, 7) |
| Linux | 4 | 8 | 16.85 → 17.27 (+2.42%, 4) | 9.61 → 9.89 (+1.06%, 6) | 3.90 → 4.07 (+9.54%, 4) | 11.98 → 12.14 (+1.13%, 4) | N/A |
| Linux | 8 | 1 | 5.89 → 5.85 (-0.85%, 9) | 12.78 → 12.53 (-0.77%, 8) | 2.63 → 2.92 (+35.27%, 3) | 5.61 → 5.85 (+1.41%, 5) | 20.73 → 20.65 (-6.56%, 7) |
| Linux | 8 | 8 | 18.14 → 18.33 (+1.38%, 3) | 10.85 → 10.49 (-3.17%, 8) | 4.12 → 4.24 (-0.05%, 6) | 13.45 → 14.22 (+8.34%, 4) | N/A |

With eight processes on one root, the final build's mixed operations
took 15.42% longer on the [first Mac run](../bench/results/five-finalmac.jsonl),
3.87% less on the [repeat](../bench/results/five-finalmac2.jsonl)
and 0.74% longer on Linux. On the repeat, the shared-root warm reads
regressed by 11.55% and server CPU time rose. The first Mac run and
Linux did not show this read regression. Shared writes
on Linux were slower at two and four processes (+5.1%, +12.0%) but
changed by −1.1% at eight. See the
[final Linux timings](../bench/results/five-finallinux.jsonl). The second
Linux host has a different CPU. No single throughput claim follows
from these results.

On the first build, Mac split-root warm reads moved from +10.6% to
−5.4% in the second run. Split writes also changed direction. Neither
supports a consistent speed change. The first eight-process Linux shared write result
shows a +35.3% median paired change. The two medians differ by 0.29 ms.
Those are different statistics. New checks add work even when no new
store request is needed. Every shared trial still saw 35 expected
conflicts and ten retained views. Split trials kept 24 views with zero
conflicts. Stored bytes grew roughly 1% for eight roots and 2% for one
in this small fixture. Larger views can cost considerably more.

The [first-build Mac workload run](../bench/results/five-bench.txt) recorded a
179.24 ms median and 473.54 ms P95 for 500 single-file pushes to a
100,000-file tree. This unpaired series gives no before/after estimate.

The [final Mac series](../bench/results/five-final-bench.txt) for the
same 500 pushes measured 164.37 ms median and 203.61 ms P95. It verified
501 revisions, one changed file and the number of entries in the walk.
Its restore targets the subdirectory `/src`. Only the RootRestore
benchmark above measures the new whole-root check.

CPU times sum server processes through verification. RSS sums final
samples and can include shared pages more than once. It is not peak
memory. The process driver does not measure client CPU or wire bytes.

| Host, 8 processes | Roots | User ms | System ms | RSS MiB | Stored bytes |
|---|---:|---:|---:|---:|---:|
| Mac final A | 1 | 119.20 → 121.82 | 271.15 → 277.64 | 148.96 → 149.49 | 33248.00 → 33929.50 |
| Mac final A | 8 | 112.68 → 105.36 | 318.49 → 317.61 | 151.12 → 147.12 | 178909.50 → 180732.50 |
| Mac final B | 1 | 137.33 → 176.93 | 353.12 → 411.27 | 148.09 → 149.46 | 33072.50 → 33825.00 |
| Mac final B | 8 | 115.61 → 109.10 | 322.53 → 319.66 | 151.09 → 151.97 | 178907.50 → 180733.00 |
| Linux final | 1 | 45.00 → 40.00 | 80.00 → 75.00 | 125.49 → 128.34 | 33119.50 → 33946.50 |
| Linux final | 8 | 65.00 → 60.00 | 100.00 → 110.00 | 128.03 → 130.74 | 179077.50 → 180901.50 |
| Mac A | 1 | 127.85 → 130.81 | 315.76 → 314.45 | 142.56 → 148.70 | 33163.00 → 33891.50 |
| Mac A | 8 | 112.43 → 107.63 | 311.31 → 315.29 | 142.09 → 142.31 | 178908.00 → 180732.50 |
| Mac B | 1 | 131.71 → 126.69 | 305.47 → 300.04 | 148.93 → 148.94 | 33015.00 → 33799.00 |
| Mac B | 8 | 112.07 → 114.47 | 332.85 → 341.56 | 150.89 → 150.30 | 178908.50 → 180735.00 |
| Linux | 1 | 10.00 → 10.00 | 0.00 → 0.00 | 125.64 → 125.00 | 33182.00 → 33920.50 |
| Linux | 8 | 20.00 → 30.00 | 30.00 → 15.00 | 128.78 → 128.46 | 179078.00 → 180898.50 |

### Other roots, recovery and cloud

On the first build, all 24 combinations of 1/2/4/8 servers and 1/5/10/25/50/100 projects
passed. The [damage and replay drills](../bench/results/five-damage.jsonl)
verified 60 exports across the six [pinned GitHub inputs](../bench/journey_sources.py).
No private application sources were used. In the [0 vs 100 root
control](../bench/results/five-idle.jsonl), 12 pairs per input gave
paired changes of −4.1% to +3.8% for initial upload, −1.7% to +2.8%
for verified idle sync and −2.1% to +3.8% for verified edits. The
edits kept file size and mtime. The other roots stayed intact.
A separate simulated store counted identical GET/PUT/LIST totals at
both populations in 12 repeats. First sync used 3/5/2, verified idle
2/0/0 and verified edit 2/4/0.

The final build passed the same 24 combinations, all five rounds and
[60 verified exports](../bench/results/five-finaldamage.jsonl). Its
[12 alternating pairs per input](../bench/results/five-finalidle.jsonl)
compared adding one project to an empty store with adding it beside
100 idle roots. Across the six inputs, paired changes were −2.18% to
−0.11% for upload, −1.70% to +1.35% for verified idle sync and −0.91%
to +4.52% for verified edits. Request counts stayed the same in the
separate store test. There was no measured upload cost increase with
100 idle roots in these trials. They do not measure 100 active writers.

The [first-build BOS trial](../bench/results/five-cloud.json) used two
server instances with two projects. Each base produced one winner and
one 409. The other server returned the same ID on retry and retained
the old content. The trial took 1,911 ms. The application meter saw
40 GETs including six ranges, 26 PUTs, two walks, 12,228 bytes read
and 7,066 bytes submitted. It excludes setup, cleanup, provider retries
and headers. The unversioned test prefix was empty after deleting all
20 objects. The run needed no multipart upload. Read-only empty-prefix
LIST took 290 ms on BOS and 1,885 ms on S3. S3 version status was
unconfirmed, so no S3 writes were attempted. These are individual
samples.

The [final build](../bench/results/five-final-cloud.json) repeated
the two-node BOS trial in 2,047 ms with the same request and byte counts.
All 20 new objects were removed and the empty prefix was checked.
The second read-only LIST took 281 ms on BOS and 1,132 ms on S3.
Neither test involved a production data prefix. S3 writes, multipart
transfers and cross-region recovery were outside these checks.

### Reproduce

Use an isolated external directory in `D`. Follow the [workflow](../.github/workflows/recovery.yml)
for the two builds, public fixture fingerprints and driver commands.
Mac uses `--nodes 8 --pairs 12` twice per candidate. Run the loop without
`--before` to test only the current checkout. The Go pair driver needs Python 3.10
or later on Unix. The reports include min, median, P95, max, paired changes and wins. The process records
contain server and driver hashes.

```sh
mkdir "$D/pr34"
git archive c561b92f786bda185be88ff0b8053c1723158b1d | tar -x -C "$D/pr34"
python3 bench/reliability.py --before "$D/pr34"
go test -mod=readonly -count=5 -run '^Test(RestoreDamagedRoot|DirectoryMoveConflict)$' ./internal/tree ./server
cp internal/tree/restore_bench_test.go "$D/pr34/internal/tree/"
(cd "$D/pr34" && go test -mod=readonly -c -o "$D/pre.test" ./internal/tree)
go test -mod=readonly -c -o "$D/post.test" ./internal/tree
python3 bench/pairs.py "$D/pre.test" "$D/post.test" BenchmarkRootRestore BenchmarkChanges/Single BenchmarkChanges/Cold20 BenchmarkRevisionIO/WarmHistory BenchmarkRevisionIO/Edit --pairs 12 --time 20x
python3 bench/pairs.py "$D/pre.test" "$D/post.test" BenchmarkRecovery/Differential/500 BenchmarkRecovery/Check/500 --pairs 12 --time 3x
# To repeat the comparison of the two candidates, build the first one.
mkdir "$D/first"
git archive 7612d99c3eb18abddcb94ddad7a520c3d1916351 | tar -x -C "$D/first"
cp internal/tree/restore_bench_test.go "$D/first/internal/tree/"
(cd "$D/first" && go test -mod=readonly -c -o "$D/first.test" ./internal/tree)
python3 bench/pairs.py "$D/pre.test" "$D/first.test" BenchmarkChanges/Single BenchmarkChanges/Cold20 BenchmarkRevisionIO/WarmHistory BenchmarkRevisionIO/Edit --pairs 12 --time 200ms
python3 bench/pairs.py "$D/pre.test" "$D/first.test" BenchmarkRecovery/Check/500 BenchmarkRootRestore --pairs 12 --time 25x
python3 bench/pairs.py "$D/first.test" "$D/post.test" BenchmarkChanges/Single BenchmarkChanges/Cold20 BenchmarkRootRestore --pairs 12 --time 20x
for host in mac mac2 linux finalmac finalmac2 finallinux; do
  python3 bench/parallel.py --report "bench/results/five-$host.jsonl"
done
python3 bench/pair_stats.py bench/results/five-{metadata,backup,trim,longer,longcheck,idle,finalmeta,finalbackup,finalidle}.jsonl
```

## Publication under contention and damaged storage

**2027-01-01.** [PR 34](https://github.com/wolvever/packfs/pull/34)
compares [873f202](https://github.com/wolvever/packfs/commit/873f2029e01f1e3ac86f5afe50d1d6dde10d3d3d)
and [86114d8](https://github.com/wolvever/packfs/commit/86114d8d8c71830967a74263d869aab15e647cf9).
The goal is less risk of losing acknowledged revisions within retention.
For a target of 99.99999% annual durability, aim for at most one irreversible loss
per 10 million retained revision-years. Also count unreadable revisions and
revisions with unknown outcomes. These trials cannot establish that rate.
They share hosts, code and failure modes. They do not exercise a device
power cut, a lost region or simultaneous loss of all independent copies.

### Reproduced faults and fixes

| Fault | Before or risk | Candidate result |
|---|---|---|
| Alter one byte of a token or deletion path, or move a plan to another ticket | All three cases published with two writes each | All three fail before writing. The plan digest includes the storage key. |
| Flip each bit separately or cut at each byte of a checked test plan | A syntactically valid change could be accepted | Every mutation and truncation in the fixture failed validation. Legacy input still decodes. |
| Disagreeing parent, time or block link, including a hot cache | A view could disagree with its receipt | Reject inconsistent metadata. A pinned old transaction cannot commit. |
| Shorten an interior history block, then run two collections | The old collector removed 12 objects including a retained view | Check, backup, collection and head repair reject the gap. Neither collection writes or deletes. |
| Mix private files and a bound source ZIP with orphans | A prefix match exposed other files to collection | Nine unrelated names survive. All 11 old recognized orphans are removed. |
| Another server finishes joining the same blob and deletes the parts or leaves them behind | A retry could see a missing part or a conflict | Resolve the retained receipt. Reject different input and report a damaged head on retry. |
| Exit a child after saving payload or after committing before replying | An unpublished payload or a lost reply | A cold reader sees the old or new revision respectively. Retry leaves exactly two revisions including the seed. Both contents match. |
| Refuse directory sync after link or rename | A visible name could be acknowledged despite the failure | Publication, receipt retry and metadata repair report errors until sync works. Retry keeps the same revision. |

[Record and retention checks](design.md#record-integrity-and-retention)
add 99 uncompressed bytes per new head, view and upload plan. They
require no separate store request. Directory sync costs local I/O.
An ambiguous multipart failure can need one extra head read and receipt
lookup. Keep the last confirmed ID, metadata and payloads independently.
The new checks do not cover every valid-looking change to an old record,
page or history block. Replacing an entire root with a valid earlier copy
still needs an external checkpoint to detect.

### Process comparison

Use the [concurrent client workload](#concurrent-client-workload) below
with independent caches, fresh stores, 12 alternating pairs per layout and
the same three TypeScript files. The driver also checks the stored head
checksums after the timed waves. Every baseline has zero checked heads.
Every candidate has one per root. Each process group uses a single host.
Times are ms, baseline → candidate median, median paired change and
candidate wins out of 12. Negative values mean less time. Eight clients
share one base per root, so the layouts perform different useful work.

Mac used macOS 26.5.1 on Apple M1, eight cores, 16 GiB, USB SSD with
APFS, Go 1.27.0, Apple clang 21 and GOMAXPROCS 8. The [Linux
run](https://github.com/wolvever/packfs/actions/runs/53160246379)
used Linux 7.0.0-1024-azure, AMD EPYC 7763, 15 GiB, ext4, Go 1.27.0 and
GOMAXPROCS 4. Its PR merge tree matched the tested commit. No cross-host
pooling. The local servers reported clean Git builds at the two commits.

| Host | Processes | Roots | Seed | 256 pinned reads | 8 writes | Mixed | Retry |
|---|---:|---:|---:|---:|---:|---:|---:|
| Mac | 2 | 1 | 121.04 → 178.94 (+39.4%, 0) | 16.33 → 19.18 (+19.1%, 3) | 83.21 → 89.09 (+5.6%, 5) | 81.10 → 85.31 (+5.2%, 2) | 510.00 → 607.86 (+36.0%, 0) |
| Mac | 2 | 8 | 759.51 → 843.20 (+19.0%, 3) | 14.80 → 13.42 (+3.4%, 6) | 494.86 → 416.86 (-1.1%, 6) | 543.48 → 457.94 (-13.0%, 9) | N/A |
| Mac | 8 | 1 | 104.56 → 150.48 (+44.4%, 0) | 14.22 → 13.50 (-9.9%, 10) | 57.07 → 75.42 (+31.3%, 2) | 66.36 → 77.26 (+19.7%, 5) | 363.26 → 471.75 (+29.7%, 0) |
| Mac | 8 | 8 | 707.29 → 906.61 (+18.7%, 1) | 9.41 → 11.07 (+22.6%, 1) | 424.19 → 343.41 (-19.0%, 9) | 402.25 → 351.90 (-7.6%, 8) | N/A |
| Linux | 1 | 1 | 7.11 → 8.66 (+22.2%, 1) | 24.40 → 24.02 (-1.8%, 9) | 4.90 → 6.08 (+18.9%, 1) | 9.41 → 9.68 (+3.0%, 3) | 25.16 → 30.88 (+23.1%, 0) |
| Linux | 1 | 8 | 20.93 → 29.35 (+46.6%, 0) | 20.54 → 21.76 (+5.1%, 4) | 6.47 → 9.64 (+55.4%, 0) | 14.18 → 17.45 (+24.7%, 0) | N/A |
| Linux | 2 | 1 | 7.51 → 8.66 (+17.2%, 1) | 22.51 → 22.02 (-1.3%, 7) | 4.65 → 5.66 (+24.4%, 2) | 9.84 → 10.60 (+7.9%, 4) | 22.34 → 28.86 (+26.7%, 1) |
| Linux | 2 | 8 | 20.47 → 27.92 (+37.3%, 0) | 22.69 → 22.19 (-1.2%, 7) | 5.27 → 7.86 (+45.6%, 0) | 15.16 → 17.64 (+16.9%, 1) | N/A |
| Linux | 4 | 1 | 7.45 → 8.81 (+18.4%, 0) | 23.35 → 22.98 (-3.8%, 9) | 3.97 → 4.84 (+22.4%, 2) | 9.58 → 10.43 (+6.6%, 2) | 25.04 → 28.84 (+18.0%, 0) |
| Linux | 4 | 8 | 21.68 → 28.30 (+29.8%, 0) | 20.69 → 20.36 (-2.5%, 8) | 5.42 → 8.08 (+54.0%, 1) | 18.69 → 21.30 (+14.5%, 0) | N/A |
| Linux | 8 | 1 | 7.33 → 8.82 (+19.1%, 0) | 24.76 → 24.02 (-1.9%, 7) | 3.49 → 4.81 (+40.4%, 2) | 9.71 → 10.06 (+3.1%, 5) | 25.65 → 31.43 (+22.8%, 0) |
| Linux | 8 | 8 | 23.77 → 30.07 (+24.0%, 0) | 23.11 → 22.82 (+2.4%, 5) | 5.46 → 8.42 (+53.4%, 0) | 21.71 → 24.18 (+11.9%, 2) | N/A |

The [second Mac run](../bench/results/durable-retest.jsonl) repeated
12 eight-process pairs per layout. Shared writes rose 42.4% and retries
rose 47.4%. The split write change moved from −19.0% to +1.9%. Its warm
read change moved from +22.6% to −13.1%. The apparent split speedup and
read penalty did not repeat. Baseline latency also varied between runs.

The shared write and retry penalties did repeat. Eight Linux processes
added 1.32 ms between shared write medians and 2.96 ms between split
write medians. Disk publication now includes directory sync after link
and rename. The shared lock covers that wait. The same 10 or 24 views
and packs survived with both builds. No extra winning publication
explains the difference. The two builds also differ in checksum work,
so this comparison cannot assign the full cost to sync. Keep the new
failure behavior. A follow-up can test combining directory syncs within
a transaction, with all dependencies durable before the head changes.

Server CPU is summed over all processes through final verification.
RSS is a final sample summed across servers and can count shared pages
more than once. Stored bytes include all retained revisions for the trial.
Client CPU, peak RSS and network traffic were not sampled by this driver.

| Host, 8 processes | Roots | User ms | System ms | RSS MiB | Stored bytes |
|---|---:|---:|---:|---:|---:|
| Mac | 1 | 129.6 → 138.3 | 284.2 → 323.8 | 147.7 → 148.3 | 31879.0 → 33037.0 |
| Mac | 8 | 106.4 → 117.3 | 299.0 → 326.0 | 150.4 → 151.2 | 174950.0 → 178910.5 |
| Linux | 1 | 40.0 → 40.0 | 70.0 → 80.0 | 125.5 → 125.4 | 31930.5 → 33132.5 |
| Linux | 8 | 70.0 → 60.0 | 85.0 → 100.0 | 127.7 → 128.3 | 175115.5 → 179075.5 |

Two preliminary Mac screens used two pairs each with two processes.
[Full sync at each level](../bench/results/durable-screen-a.jsonl) raised
eight-root write time by 148.3% and shared retry time by 144.9%. Discard
that ordering. [The second screen](../bench/results/durable-screen-b.jsonl)
used fsync for intermediate directories and staged immutable files with
a final parent flush. The corresponding changes were −1.3% and +27.8%.
Keep the screens separate from the final builds. Both precede the final
restore checks. See [local publication](design.md#local-disk-publication).

[Rolling compatibility](../bench/results/durable-rolling.jsonl) used
four processes, alternating the two real server builds in both orders.
Both root layouts passed in both orders. The split runs ended with
checksums on four of eight heads. Old writers can still emit legacy
records. Upgrade all servers before relying on the new checks.

The [Mac server suite](../bench/results/durable-bench.txt) includes 500
consecutive single-file pushes against a 100,000-file tree. Median was
182.5 ms, P95 was 307.6 ms and maximum was 1,522.9 ms. This is a
candidate-only series. The revision benchmark used 629,040 B and
2,351 allocations per operation.

### Other roots, recovery and cloud

On Linux, all 24 combinations of 1/2/4/8 HTTP servers and
1/5/10/25/50/100 concurrent projects passed. Each project kept one
winner, the seed and the winning retry ID. The [damage and replay
drills](../bench/results/durable-damage.jsonl) checked 60 exports across
six [pinned public inputs](../bench/journey_sources.py). The [0 vs 100
control](../bench/results/durable-idle.jsonl) used 12 pairs per input.
For one new project the paired upload change ranged from −1.9% to +2.7%.
Verified idle sync ranged from −9.0% to +0.7%. Verified edits ranged
from −3.4% to +1.3%. Each edit preserved file size and mtime. No
unrelated root changed. The separate simulated request counter saw the
same GET/PUT/LIST counts for both populations in 12 repeats. First sync
used 3/5/2, verified idle 2/0/0 and verified edit 2/4/0.

[One real BOS run](../bench/results/durable-cloud.json) used two HTTP
servers and two roots. Each root had one successful conditional update,
one 409, a cross-node retry returning the winner and intact original
content. Another root's revision returned 404. The run took 1,832 ms.
The store wrapper saw 40 GETs including six ranges, 26 PUTs, two walks,
11,906 bytes read and 6,604 bytes submitted. These are application
counters. They exclude probes, cleanup, headers and provider retries.
The version check reported an unversioned bucket. Cleanup removed all
20 objects and verified an empty prefix. No multipart upload was needed.
Read-only empty-prefix LIST took 413 ms on BOS and 1,408 ms on S3.
S3 version status remained unconfirmed. No S3 write was attempted.
Single cloud samples cannot establish a speed change.

### Reproduce

Follow the [Linux workflow](../.github/workflows/recovery.yml) for the
pinned inputs and commands. Build separate servers from the commits above.
Keep the candidate test driver for both builds. On Mac use
`--nodes 8 2 --pairs 12` with [parallel.py](../bench/parallel.py).
The report includes minimum, median, P95, maximum, paired change and wins
for all timed phases and counts. Raw process records include executable
hashes, request conflicts, server CPU, RSS and fixture fingerprint.

```sh
python3 bench/parallel.py --report bench/results/durable-mac.jsonl
python3 bench/parallel.py --report bench/results/durable-retest.jsonl
python3 bench/parallel.py --report bench/results/durable-linux.jsonl
python3 bench/pair_stats.py bench/results/durable-idle.jsonl
```

## Parallel reads and writes

**2027-01-01.** [PR 33](https://github.com/wolvever/packfs/pull/33)
compares [main at efcec84](https://github.com/wolvever/packfs/commit/efcec84388f4661fa44d21b52cc14a3e20ac39ed)
with [730bdbd](https://github.com/wolvever/packfs/commit/730bdbd969a61598534958de5c55f48a4bb66b67).
The disk change moves the existing per-root lock ahead of the commit's
dependency writes. A stale writer can now return 409 before it syncs
a pack, view and pages. A successful update reads one extra local head
to detect damage or removal before rename. It holds the lock longer.
Windows readers share that lock. Windows timings remain open.
Cloud writes still use conditional PUT. The disk savings do not apply
to cloud storage or to bytes already uploaded before commit.

### Concurrent client workload

[The driver](../server/process_test.go) uses eight Go SDK clients for
writes and eight for reads. Each trial starts 1, 2, 4 or 8 independent
packfsd processes with private caches and a new shared local store.
Clients rotate across loopback endpoints. Each layout gets new clients and
processes. Test one shared root and eight independent roots on the same
host in separate runs.
These tests exclude process startup, WAN latency and multi-host disk
semantics. The [fixture](https://github.com/sindresorhus/is/tree/ebf76d950e570188d1edb44dffdcb659de12e5ae/source)
contains three TypeScript files, 85,800 bytes. Each root adds a distinct
marker. The edits are synthetic.

* Seed one revision per root. Read the pinned marker eight times in
  parallel, then 32 times per reader. The first wave can already benefit
  from the writer cache. It is called `readCold` in the raw data.
* Start eight stored ZIP patches to the same relative path at one base.
  Expect one winner per root. In a separate mixed wave, eight patches
  target distinct paths while eight readers make 64 reads of the original
  and current marker. File contents are checked during reads.
* On one root only, retry the disjoint edits explicitly against each new
  base in seven more waves. These 28 requests include 21 more conflicts.
  The 35 conflicts in the shared trial include seven in each initial wave.
  Eight separate stale requests must return 409 in both layouts.
* Check revision order, the pinned files, all final source bytes and
  cross-node retries outside the timed waves. One root retains ten
  revisions. Eight roots retain 24 in total. These are different amounts
  of useful work. Compare builds within a row.

Each cell shows baseline → candidate wall time in ms, the median paired
change and candidate wins out of 12 alternating pairs. A negative change
means less time. The [report command](../bench/parallel.py) also gives
min, P95, max, seed, first reads, stale writes and physical object counts.

| Host | Processes | Roots | 256 pinned reads | 8 writes | Mixed | Retry |
|---|---:|---:|---:|---:|---:|---:|
| Mac | 1 | 1 | 12.26 → 12.23 (-0.9%, 6) | 334.67 → 42.92 (-85.4%, 12) | 333.28 → 42.02 (-85.0%, 12) | 1048.29 → 260.42 (-73.7%, 12) |
| Mac | 1 | 8 | 9.38 → 10.44 (+7.1%, 4) | 222.56 → 218.24 (+0.1%, 6) | 225.74 → 221.22 (-0.5%, 7) | N/A |
| Mac | 2 | 1 | 9.95 → 10.73 (+8.7%, 0) | 210.78 → 29.80 (-84.4%, 12) | 238.08 → 37.32 (-82.5%, 12) | 885.16 → 202.10 (-75.3%, 12) |
| Mac | 2 | 8 | 8.47 → 8.68 (-0.9%, 6) | 313.71 → 388.00 (+17.0%, 4) | 360.41 → 377.03 (-8.7%, 7) | N/A |
| Mac | 4 | 1 | 10.04 → 10.24 (+2.8%, 5) | 334.86 → 51.17 (-83.7%, 11) | 381.88 → 55.51 (-85.8%, 12) | 1269.23 → 373.17 (-72.7%, 12) |
| Mac | 4 | 8 | 8.30 → 7.99 (+3.0%, 5) | 158.88 → 180.27 (+4.9%, 5) | 174.90 → 197.69 (+4.8%, 3) | N/A |
| Mac | 8 | 1 | 10.87 → 10.60 (-5.4%, 8) | 186.61 → 25.14 (-85.6%, 12) | 197.38 → 35.49 (-81.9%, 12) | 657.15 → 191.22 (-70.2%, 12) |
| Mac | 8 | 8 | 8.99 → 9.31 (+5.5%, 5) | 184.24 → 205.84 (+6.1%, 4) | 196.79 → 192.11 (+12.2%, 4) | N/A |
| Linux | 1 | 1 | 24.02 → 25.33 (+4.8%, 3) | 5.99 → 4.97 (-21.1%, 10) | 13.04 → 9.43 (-29.1%, 12) | 26.83 → 25.36 (-4.7%, 7) |
| Linux | 1 | 8 | 22.39 → 22.13 (-0.1%, 6) | 6.88 → 7.15 (+2.0%, 6) | 14.42 → 15.38 (+7.3%, 5) | N/A |
| Linux | 2 | 1 | 23.33 → 22.94 (-1.3%, 9) | 7.74 → 4.72 (-37.3%, 12) | 14.34 → 10.73 (-24.9%, 12) | 29.60 → 24.05 (-20.1%, 11) |
| Linux | 2 | 8 | 23.12 → 22.93 (+1.1%, 5) | 5.49 → 5.47 (+3.2%, 5) | 14.90 → 15.56 (+2.9%, 5) | N/A |
| Linux | 4 | 1 | 23.84 → 23.84 (-0.4%, 6) | 7.11 → 4.03 (-44.4%, 12) | 16.01 → 10.38 (-35.2%, 12) | 30.26 → 26.50 (-14.7%, 10) |
| Linux | 4 | 8 | 21.57 → 21.83 (+0.9%, 5) | 5.13 → 5.31 (+2.8%, 5) | 18.88 → 19.44 (+6.1%, 3) | N/A |
| Linux | 8 | 1 | 25.27 → 25.71 (-0.6%, 6) | 7.13 → 3.89 (-46.5%, 12) | 15.95 → 9.89 (-40.4%, 12) | 35.82 → 26.94 (-25.8%, 12) |
| Linux | 8 | 8 | 23.50 → 23.07 (-2.0%, 10) | 5.78 → 5.74 (-1.4%, 6) | 22.18 → 22.94 (+3.1%, 2) | N/A |

All measured layouts kept the same publication rules. Shared-root mixed
waves won 48 of 48 pairs on each host. Under contention,
eight processes cut mixed wall time by 81.9% on the Mac and 40.4% on
Linux. Both won 12 of 12 pairs. At eight processes, paired server CPU time
(user plus system) fell by 46.2% on the Mac and 36.1% on Linux for one
root. It changed by +0.8% and 0.0% for eight roots.

**Separate roots show a cost.** Two earlier Linux runs used the same
process group for the shared trial and then the split trial. Split mixed
time rose by 12.6% and 15.8% at eight processes. The two builds had
different numbers of abandoned writes before that trial. We changed the
driver to restart every process between layouts. The isolated Linux
trial still measured +2.9% to +7.3% across the four process counts.
It used a different runner. The results cannot isolate a cause. Unix
readers take no head lock. The additional digest check on every successful
update is one possible cost. For eight roots it saved no writes.
Use the change for its contention and integrity benefits. Plan for some
extra latency on split workloads. A separate read and write completion
time within the mixed wave would help locate the remaining cost.
For context, the median paired change in the sum of all six timed phases
per split trial ranged from -1.4% to +1.4% on Linux and 0.0% to +2.5%
on the Mac. The mixed wave is only part of this workload.

The [additional Mac run](../bench/results/parallel-mac-repeat.jsonl)
used `--nodes 2 8 --pairs 24` and the same binaries. The two-process
shared warm read changed from +8.7% to +3.2% (11 wins). Split writes
changed from +17.0% to -10.1% (14 wins). At eight processes the shared
mixed wave still won all 24 pairs (-81.5%). Split writes changed from
+6.1% to -2.9% (12 wins). Split warm reads (+6.7%) and mixed work
(+5.1%) still cost time, with ten wins each. The warm wave reads one
already cached marker. It does not exercise the new resident pack
lookup on every request. There is no general read speedup.

### Storage and resource use

| Host, 8 processes | Roots | User ms | System ms | RSS MiB | Packs | Bytes |
|---|---:|---:|---:|---:|---:|---:|
| Mac | 1 | 107.8 → 86.0 | 340.8 → 161.1 | 160.3 → 147.6 | 45 → 10 | 71613.5 → 31924.5 |
| Mac | 8 | 91.3 → 90.6 | 273.0 → 273.9 | 150.8 → 150.7 | 24 → 24 | 174948 → 174948.5 |
| Linux | 1 | 70.0 → 50.0 | 125.0 → 75.0 | 133.7 → 126.1 | 44.5 → 10 | 71272 → 32039 |
| Linux | 8 | 70.0 → 65.0 | 95.0 → 100.0 | 126.9 → 128.2 | 24 → 24 | 175119 → 175116.5 |

Server CPU and final RSS sum all server processes per layout, including
startup and verification. RSS includes shared pages and is a point sample.
The driver is excluded. Storage sums file lengths before collection,
including orphan writes. Views matched pack counts. Every candidate trial
had one pack and view per published revision in this workload. Both builds
stored 24 of each across eight roots. Each root uses a different lock.

### Correctness and real storage

| Check | Outcome |
|---|---|
| Same and separate roots | Linux exercised 1, 2, 4 and 8 HTTP servers with 1, 5, 10, 25, 50 and 100 projects. The same names and tokens stayed isolated. |
| Read during publication | Four reads paused after revision lookup. Two writers raced on each of two roots. Both pinned and latest reads returned their original bytes. Each root got one winner, and the disjoint retry preserved both changes. |
| Cancel or damage during commit | A blocked writer could cancel. An unrelated root could publish. Removal or corruption of the head stopped replacement. |
| Concurrent ZIP member reads | With 16 readers of two tiny stored and deflated members, a writer or node with a resident pack went from two payload GETs to zero. A fresh node still needed two. A wrong digest failed. These counts come from a test store. |
| Different chunk settings during a rollout | A losing retry could delete the winner's raw part. Only the publisher can clean up. Unbased tickets and disjoint writes from base 0 keep original parts until GC. Two collection passes removed an obsolete part and retained all referenced content. |
| Duplicate finish after cleanup | Recheck a retained receipt only on the missing-part error. The duplicate returned the original revision. A missing part without a receipt still failed. |

A [rolling upgrade check](../bench/results/parallel-mixed.jsonl) ran the
same driver against four Mac processes. Alternate old and new binaries by
node index, then invert the order. Each order passed both layouts. Shared
roots left 36 packs and views for 10 accepted revisions. An old process
can still do the work before it loses. All four servers need the change
for the full storage benefit. Split roots left 24 of each in both orders.

### Independent roots and recovery

The [EPYC 9V74](../bench/results/parallel-idle-c.jsonl) and
[EPYC 7763](../bench/results/parallel-idle-d.jsonl) jobs also ran
12 pairs per [public fixture](../bench/journey_sources.py) with zero
or 100 existing idle roots. All 649 pre-existing files stayed unchanged.
The table compares uploading one new root within each job.
With 100 idle roots, no paired median increased by more than 5%.
These runs do not establish equal costs under concurrent traffic.

| Project | First job, paired change | Second job, 0 → 100, ms | Second job, paired change |
|---|---:|---:|---:|
| is | 0.3% | 12.12 → 12.45 | 4.9% |
| json | -2.0% | 49.28 → 47.51 | -3.3% |
| click | 2.0% | 38.29 → 38.26 | 0.2% |
| icons | 1.8% | 123.20 → 122.86 | -0.1% |
| client-go | -2.0% | 181.77 → 179.64 | -0.5% |
| image | -2.7% | 32.71 → 32.47 | -0.2% |

Each job also verified 60 exports during the fault and recovery drills.
See [first job](../bench/results/parallel-damage-c.jsonl) and
[second job](../bench/results/parallel-damage-d.jsonl).

### Cloud checks

The [cloud runs](../bench/results/parallel-cloud.json) used real provider
requests. S3 only listed a fresh prefix. Versioning could not be confirmed.
BOS confirmed an unversioned test bucket. Each run used two in-process HTTP
servers with independent caches, two roots, racing writes, reads, retries
and a cross-root lookup. Both runs verified cleanup of 20 objects each.
The meter counts store calls and body bytes. It excludes the initial probe,
provider retries, headers and cleanup. No multipart upload ran.

| Build | S3 LIST ms | BOS LIST ms | BOS scenario ms | GET incl. ranges | PUT | Walk | Read / submitted bytes |
|---|---:|---:|---:|---:|---:|---:|---:|
| 3426cf4 | 1086 | 287 | 1925 | 40 incl. 6 | 26 | 2 | 9537 / 5220 |
| 730bdbd | 878 | 161 | 1989 | 40 incl. 6 | 26 | 2 | 9534 / 5220 |

Single runs check correctness and cost. They cannot establish a speedup.

### Reproduce the process comparison

Use Go 1.27.0, Python with requests and psutil, and an empty private
directory `$D` outside the checkout. Use the same disk for both builds.
The [workflow](../.github/workflows/recovery.yml) runs the process test
and recovery drills on Linux. The Mac used macOS 26.5.1, Apple M1, 8 cores,
16 GiB, a USB SSD on APFS and GOMAXPROCS=8. The clean Mac server
binary comes from 730bdbd. [4ca5672](https://github.com/wolvever/packfs/commit/4ca56721762dd548e0238466df476f1c7a5010b2)
only changes the benchmark driver and process runner. The [isolated Linux job](https://github.com/wolvever/packfs/actions/runs/53143229263)
used an AMD EPYC 7763. The earlier shared-process runs used a
[Xeon 8573C](https://github.com/wolvever/packfs/actions/runs/53142070252)
and an [EPYC 9V74](https://github.com/wolvever/packfs/actions/runs/53142470418).
Each Linux runner exposed four CPUs, 15 GiB of RAM and ext4 with
GOMAXPROCS=4. The jobs use separate comparisons.

```sh
mkdir "$D/pr32"
git archive efcec84388f4661fa44d21b52cc14a3e20ac39ed | tar -x -C "$D/pr32"
(cd "$D/pr32" && go build -mod=readonly -trimpath -o "$D/old/bin/packfsd" ./cmd/packfsd)
make build OUT="$D"
go test -mod=readonly -c -o "$D/driver.test" ./server
python3 bench/journey_sources.py "$D/sources" is
python3 bench/parallel.py "$D" "$D/driver.test" "$D/old/bin" "$D/bin" > "$D/parallel.jsonl"
python3 bench/parallel.py --report "$D/parallel.jsonl"
PACKFS_BENCH=1 go test -mod=readonly -count=1 -timeout 12m -run '^TestDistributedRoots$' ./server
```

[Mac](../bench/results/parallel-mac.jsonl) and
[Linux](../bench/results/parallel-linux.jsonl) record separate binary hashes,
the driver hash and source fingerprint. The [standard Mac suite](../bench/results/parallel-mac-workloads.txt)
includes 500 single-file updates on a 100,000-file root. The median was
119.42 ms and P95 was 158.16 ms. Earlier runs are separate.
The [screen](../bench/results/parallel-screen.jsonl) and
[first Mac matrix](../bench/results/parallel-mac-a.jsonl) preceded the
final ticket cleanup fix. The [second Mac](../bench/results/parallel-mac-c.jsonl) and
[second Linux](../bench/results/parallel-linux-c.jsonl) matrices used
730bdbd and shared processes across layouts. The [first Linux matrix](../bench/results/parallel-linux-b.jsonl)
used [3426cf4](https://github.com/wolvever/packfs/commit/3426cf445b441e16fed49b1c80616319a1d38413).
That build failed a payload recovery test because the unbased staging
part still existed. The final test checks its presence before GC and
then recovers from the surviving objects. The first CI attempt also
caught a missing timestamp argument in the cloud test before measurement.

## Replay storage across writers

**2027-01-01.** [PR 32](https://github.com/wolvever/packfs/pull/32)
compares [main at b8b371b](https://github.com/wolvever/packfs/commit/b8b371be4750f67eb48a52d8fbdaf381aa9af3ed)
with [A, 51bb9ac](https://github.com/wolvever/packfs/commit/51bb9ac670464e5bda352df64d857eff6d7c5400)
and [B, 6343d5e](https://github.com/wolvever/packfs/commit/6343d5e6aaf67ade71ce8aa0677d8c6fb97f672e).
B includes A. Later changes cover a small-cache test, data and documentation.

On the Mac, B reduced retained private bytes by **23.5%** for 1,000
small Go source file replacements. Publication took **7.6% less time**
and the final cold ZIP export took **24.5% less time**. The source ZIP
stayed in its original location. Compression alone slowed publication.
Keeping the plain metadata page available for the next edit recovered
that cost on one writer. Switching writers still increased
elapsed publication time.

### Workloads and limits

The [chain test](../internal/tree/chain_bench_test.go) uses the Go tree
API, one linked recoverable root, a counting memory store and a fresh
64 MiB cache per writer. Calls are serial. Rotation changes the cache on
each commit. It measures what a new writer can reuse. It does not model
network delay, concurrent writers, process startup or server scheduling.

The initial ZIP has 1,001 stored 1 KiB members. One remains unchanged.
The numbered rows rotate through 1, 2, 4 or 8 caches. Each of 1,000
ZIP patches replaces a different member with a repeated eight-byte
pattern. The controls use one writer. `restart` discards its cache on
every edit. `hot` replaces the same file each time. `random` supplies
fixed pseudorandom bytes. `deflate` precompresses each replacement.

`client-go` uses whole Go files from the [pinned Kubernetes tree](../bench/journey_sources.py).
Take the first 1,000 files of 1–4 KiB in size then path order, so the
same groups fit both builds' rewrite limits. The files total 2,193,477
bytes, with minimum, median and maximum of 1,027, 2,120 and 3,256 bytes.
Only the bytes come from the repository. The paths and transaction order
are synthetic. This test uses uncompressed ZIP input. The SDK can already
compress small files. See the `deflate` control for that case.

The tables show main → B medians over 12 alternating pairs. Parentheses
give the median paired percent change and wins out of 12. Edit time
sums all 1,000 publications. Cold time includes opening the pinned
revision and exporting the full ZIP with an empty reader cache.
Each trial checks paths, content hashes, inputs, compression methods,
binary identity and request counts. Independent checks run outside
timing. The same checks run at 100 and 500 edits. Private MB includes
all retained metadata and uploads before manual maintenance, in decimal
units. Pack GETs exclude the original ZIP and metadata. Counts match in
both builds. Object IDs and compressed metadata sizes vary across runs.

**macOS 26.5.1**, Apple M1, 8 cores, 16 GiB, APFS, Go 1.27.0,
GOMAXPROCS=8. [Raw Go case](../bench/results/donor-mac-b-client-go.jsonl).

| Case | Edit ms | Cold ms | Private MB | Pack GETs |
|---|---|---|---|---:|
| 1 | 397.0 → 345.8 (-12.7%, 12) | 5.45 → 3.66 (-26.7%, 12) | 6.750 → 5.095 (-24.6%, 12) | 344 |
| 2 | 445.4 → 452.1 (+1.2%, 1) | 4.38 → 3.61 (-15.9%, 11) | 6.754 → 5.115 (-24.3%, 12) | 360 |
| 4 | 446.3 → 453.8 (+2.0%, 3) | 4.36 → 3.59 (-18.9%, 9) | 6.779 → 5.142 (-24.2%, 12) | 360 |
| 8 | 445.0 → 455.2 (+2.1%, 2) | 4.95 → 3.89 (-21.8%, 12) | 6.677 → 5.167 (-22.6%, 12) | 488 |
| restart | 445.4 → 455.9 (+3.0%, 0) | 6.04 → 5.21 (-12.2%, 11) | 6.315 → 5.318 (-15.8%, 12) | 1000 |
| hot | 368.8 → 320.8 (-13.1%, 12) | 3.14 → 3.16 (+0.3%, 5) | 5.675 → 4.663 (-17.8%, 12) | 1 |
| random | 379.0 → 326.6 (-14.3%, 12) | 5.06 → 4.59 (-0.5%, 6) | 6.750 → 6.751 (+0.0%, 5) | 344 |
| deflate | 382.1 → 325.6 (-14.5%, 12) | 4.04 → 3.50 (-6.8%, 8) | 5.108 → 5.108 (+0.0%, 6) | 344 |
| client-go | 410.9 → 374.9 (-7.6%, 12) | 5.52 → 4.30 (-24.5%, 11) | 9.004 → 6.889 (-23.5%, 12) | 344 |

**Linux** [runner](https://github.com/wolvever/packfs/actions/runs/53128662349),
AMD EPYC 9V74, kernel 7.0.0-1024-azure, ext4, 15 GiB, Go 1.27.0,
GOMAXPROCS=4. [Raw Go case](../bench/results/donor-linux-b-client-go.jsonl).

| Case | Edit ms | Cold ms | Private MB | Pack GETs |
|---|---|---|---|---:|
| 1 | 509.2 → 465.6 (-8.6%, 12) | 8.42 → 6.17 (-27.8%, 11) | 6.764 → 5.106 (-24.5%, 12) | 344 |
| 2 | 591.9 → 605.9 (+2.8%, 2) | 8.68 → 6.79 (-22.6%, 10) | 6.768 → 5.128 (-24.2%, 12) | 360 |
| 4 | 592.6 → 604.7 (+1.6%, 1) | 8.71 → 6.44 (-26.4%, 12) | 6.791 → 5.152 (-24.1%, 12) | 360 |
| 8 | 590.7 → 605.1 (+2.5%, 0) | 9.46 → 7.34 (-19.7%, 9) | 6.689 → 5.180 (-22.6%, 12) | 488 |
| restart | 561.3 → 579.1 (+3.1%, 3) | 11.69 → 8.73 (-25.7%, 12) | 6.326 → 5.330 (-15.7%, 12) | 1000 |
| hot | 493.3 → 450.0 (-8.2%, 12) | 6.24 → 6.10 (-3.5%, 7) | 5.689 → 4.677 (-17.8%, 12) | 1 |
| random | 511.0 → 461.1 (-9.5%, 12) | 8.64 → 10.50 (-3.2%, 7) | 6.764 → 6.760 (-0.1%, 7) | 344 |
| deflate | 507.3 → 448.4 (-11.3%, 12) | 6.19 → 6.20 (-0.8%, 7) | 5.121 → 5.121 (-0.0%, 6) | 344 |
| client-go | 527.9 → 507.7 (-3.7%, 12) | 11.01 → 7.53 (-29.6%, 11) | 9.015 → 6.899 (-23.5%, 12) | 344 |

### Request and storage costs

* In both builds the edit intervals total 4,031 PUTs, zero LISTs
  and zero payload GETs. Metadata GETs total 1,002 for one writer,
  2,989 for two, 2,998 for four, 2,999 for eight, 3,000 after cache
  loss and 1,001 on one hot path. Changing nodes has a cost even
  when the number of revisions and files stays fixed.
* On the Mac the Go replacements cut the size of retained uploads
  from 4.099 to 1.967 MB. Object count stayed fixed at 3,035
  across all private data and metadata. Metadata grew from 4.906 to
  4.922 MB (+0.32%). The compressed method and lengths now appear in
  the leaf. The original source ZIP and the client request stay the
  same. Random and already compressed controls saved almost no space.
* [Automatic compaction](design.md#automatic-compaction) still needs two
  earlier verified packs in the writer's cache to combine three edits.
  With a new cache each time, all 1,000 live fragments remain. Keeping
  a writer on the same root can help. Correctness requires no affinity.
* [Manual compaction](../internal/tree/compact.go) used to rewrite some
  tiny replay packs one by one because receipt bytes made the packs look
  sparse. With enough read budget it groups them. For `deflate` at 1,000
  edits, manual PUTs fell from 21 to 5. The next cold export needed
  1 private pack GET instead of 17. A 12-pack regression test changed from
  16 to 5 PUTs and from 12 to 1 subsequent reads. A tight budget still
  gives priority to sparse packs. The header estimate skips obvious
  expansion from shared ranges. Old revisions keep their original packs.

### How the changes were selected

1. In the [screening runs](../bench/results/donor-screen.jsonl), compressing
   only combined packs helped warm writers but missed restarts and hot
   paths. A also tries a standalone rewrite when eligible, keeping it only
   if the entire recorded ZIP shrinks. The request digest and final pack
   ID keep their original roles. A different page encoder showed no clear
   size benefit. These exploratory runs used one or three pairs.
2. A reduced cold times for the repeated text. On the first
   [Linux runner](https://github.com/wolvever/packfs/actions/runs/53127432802)
   (Xeon Platinum 8573C), the one-writer result was +4.3% on edits and
   −20.6% on cold export. On the Mac, A slowed the Go replacements by
   8.53%. A [24-pair repeat](../bench/results/donor-mac-client-go-repeat.jsonl)
   measured +8.46%, zero wins. A separate 36-pair repeat of the initial
   +10.03% cold result on `deflate` measured +0.82%, 18 wins.
3. In a [four-pair CPU screen](../bench/results/donor-cpu.jsonl) a pooled
   fast encoder still cost 7.4% on Go edits. Huffman-only cut the cost
   to 4.6% but reduced savings to 14.3%. Collecting only paths when
   searching for donors did not help. The standard ZIP writer has no
   reset method. No additional writer pool shipped.
4. Allocation profiles showed repeated metadata loads on the edited
   leaf. B [keeps its JSON](../internal/tree/pages.go) for small standalone
   edits. Only the cache representation changes. The saved bytes,
   descriptor checks, source permissions and content checks stay the
   same. The plain page can evict other items sooner. Its limit is
   64 rows, 64 KiB and 1/64 of cache capacity. Grouped ranges always
   read the encoded representation. The cache remains disposable.

For the [process measurements](../bench/results/donor-mac-b-process.jsonl)
the one-writer Mac test ran in 12 more alternating pairs under
`/usr/bin/time -l`. Median user time fell from 0.61 to 0.53 s and system
time stayed at 0.04 s. Median total CPU fell from 0.65 to 0.57 s.
Peak RSS fell from 139.9 to 134.3 MiB (−4.5% paired). Both CPU and RSS
improved in all 12 pairs. These include setup, verification, manual
compaction and exports in the test process. They do not isolate a server.

In B's Mac trials, cold export of precompressed input at 500 edits
first measured +8.8%. A [36-pair repeat](../bench/results/donor-mac-b-deflate-repeat.jsonl)
measured +2.3% with 16 wins. Random input at 100 edits went from
+5.5% to +2.6% with 15 wins. In that [random repeat](../bench/results/donor-mac-b-random-repeat.jsonl)
the 500-edit cold checkpoint measured +5.3% with 17 wins. These
short exports fluctuate. The controls show no consistent cold read
improvement from changing the writer cache.
On the B Linux runner the 500-edit `deflate` export after manual
maintenance was 11.1% slower with five wins. On the Mac that change
was −2.6% initially and +6.7% on repeat. At 1,000 edits Linux measured
−3.4%. The 500-edit result remains a follow-up for longer trials.
A paired percentage is the median of the individual ratios. It can
have a different sign from the change between column medians.

### Six public trees and 0 versus 100 idle roots

[Source pins and file distributions](../bench/results/journey-sources.jsonl)
cover 6,404 files and 30,010,296 logical bytes. B ran the same CLI and
local HTTP server with 0 → 100 unrelated roots on disk. Each project
used 12 alternating pairs, new target roots and separate server caches.
Numbers include process startup. An edit preserves the old length and
mtime. `sync --verify` must still transfer the changed content.

| Tree | First upload ms | Verified idle ms | Verified edit ms |
|---|---|---|---|
| is | 29.41 → 20.64 (+11.4%, 6) | 4.76 → 4.73 (-1.6%, 7) | 8.35 → 17.55 (+90.4%, 5) |
| json | 83.80 → 103.16 (+4.2%, 6) | 6.01 → 6.21 (+1.3%, 5) | 56.14 → 42.67 (-10.1%, 7) |
| click | 53.40 → 51.29 (-8.9%, 6) | 8.28 → 8.37 (+1.4%, 5) | 16.17 → 17.41 (-10.1%, 7) |
| icons | 118.44 → 134.49 (+11.4%, 3) | 35.32 → 35.32 (-0.7%, 6) | 38.88 → 39.07 (-2.6%, 8) |
| client-go | 256.75 → 199.62 (-35.4%, 9) | 37.83 → 37.15 (-1.9%, 9) | 55.76 → 64.44 (-0.5%, 6) |
| image | 70.09 → 75.92 (-13.3%, 6) | 6.73 → 6.99 (+5.5%, 5) | 15.33 → 12.34 (-1.4%, 6) |

Keep this [Linux run](../bench/results/donor-linux-b-idle.jsonl)
separate from the [earlier run on A](../bench/results/donor-linux-idle.jsonl).
The direction changed across projects. On B, `is` verified edits with
100 existing roots ranged from 6.86 to 152.42 ms. Five pairs favored
the populated store. Upload P95 for `client-go` reached 595 ms empty
and 655 ms populated. These samples do not establish a fixed latency
cost or prove equal timing. A's first upload changes ranged from
−4.4% to +0.5%. The figures include every completed pair.

A separate [Mac repeat](../bench/results/donor-mac-b-idle.jsonl) used
24 pairs of `is` with 100 copies of the same tree as the idle roots.
Upload took 115.34 → 113.49 ms (−5.7%, 14 wins). A verified no-op took
9.76 → 10.62 ms (+3.5%, 11 wins). The equal-size verified edit took
70.22 → 58.41 ms (−10.7%, 18 wins). All 500 unrelated objects were
unchanged. This does not reproduce the large slowdown on Linux. The
host, filesystem and mix of idle projects differ.

The counting store recorded identical GET / PUT / LIST counts with
0 and 100 idle roots in all 12 passes. A first upload used 3 / 5 / 2,
an idle check 2 / 0 / 0 and an edit 2 / 4 / 0. The CLI test verified
the 100 unrelated roots after the paired runs. These checks rule out
extra requests in this workload. Wall time still varies.

### Recovery and compatibility checks

* [Linux drills](../bench/results/donor-linux-b-damage.jsonl) checked
  60 historical exports across six public trees. Each tree contributed
  two exports after metadata repair, four full-chain exports and four
  exports from a later complete interval. Lost metadata, broken or missing dependencies,
  a revoked mapping, an incomplete chain and an occupied destination
  exercised the rejection paths. Flipping one bit in a compressed member
  while leaving its recovery comment intact caused replay to fail before
  publication. Restoring the original bytes let replay finish.
* [Cross-version check](../bench/results/donor-compat.json) on macOS used
  the same public `is` ZIP. Main linked it and wrote one stored ZIP.
  B uploaded three more stored patches with `upload --extract`. The
  resulting combined ZIP held three DEFLATE streams. Main read the live
  tree, then main and B independently replayed the source and upload
  objects into empty stores. The three history checks and 15 pinned
  exports matched. Both readers rejected a flipped payload bit without
  changing the destination.
* [Two writers](../internal/tree/donor_test.go) alternated executable
  files, compressed text and stored random data. A stale conditional
  update failed after the pack PUT. Retry, two garbage collection passes
  and recovery from uploads preserved all six acknowledged edits and
  their old ranges. Both cold readers needed two private GETs.

### Live bucket checks

[Sanitized measurements](../bench/results/donor-cloud.json) use the
16,430-byte public `is` ZIP and three stored patches of 768, 768 and
1,280 logical bytes. The [cloud test](../server/cloud_test.go) ran
once per build in a new designated BOS prefix. These are storage calls
and application bytes at the store interface. A range GET is included
in the GET count. Request setup, retries inside the provider and cleanup
are outside these phase counters.

| Operation | S3 main | S3 B | BOS main | BOS B |
|---|---|---|---|---|
| Read-only LIST | N/A | 1,092 ms | N/A | 298 ms |
| Three edits, sent | blocked | blocked | 10,550 B | 6,237 B |
| Edit calls and wall time | blocked | blocked | 4 GET, 12 PUT, 655 ms | 4 GET, 12 PUT, 714 ms |
| Original edit directory export | blocked | blocked | 1 range GET, 2,896 B | 1 range GET, 116 B |
| Stage four private objects | blocked | blocked | 5,977 B | 1,663 B |
| Rebuild history | blocked | blocked | 18 GET, 9 PUT, 2,022 ms | 18 GET, 9 PUT, 2,116 ms |
| Deep check, read | blocked | blocked | 33,545 B | 24,936 B |
| Rebuilt edit directory export | blocked | blocked | 1 range GET, 2,896 B | 1 range GET, 116 B |

S3 allowed the read-only checks. Bucket version state remained unknown,
so no S3 objects were written. BOS confirmed versioning was off. All
three BOS runs verified cleanup of 27 objects each. No multipart session
was opened. The BOS sample shows byte savings and a slower observed
write. One pass per build cannot establish a latency trend.

### Reproduce

Use the [workflow at B](https://github.com/wolvever/packfs/blob/6343d5e6aaf67ade71ce8aa0677d8c6fb97f672e/.github/workflows/recovery.yml).
It builds distinct test binaries from main at b8b371b and the candidate,
with the same harness in both. The raw files under `bench/results` use
`donor-{mac,linux}-` for A and `donor-{mac,linux}-b-` for B. Keep the
hosts and extra runs separate. A's Mac Go source case used the newer
test harness with A production code. The reports include minimum,
median, nearest-rank P95, maximum, paired change and wins. At 12 pairs
P95 equals the maximum.

```sh
export PACKFS_CLIENT_GO="$D/sources/client-go"
python3 bench/chain.py "$D/base.test" "$D/tree.test" --writers client-go > "$D/go.jsonl"
python3 bench/chain.py --report "$D/go.jsonl"
python3 bench/chain.py --report bench/results/donor-mac-b-8.jsonl
python3 bench/pair_stats.py bench/results/donor-linux-b-idle.jsonl
python3 bench/pair_stats.py bench/results/donor-linux-b-replay.jsonl
```

## Cold exports and recovery after ZIP edits

**2027-01-01.** [PR 31](https://github.com/wolvever/packfs/pull/31)
compares [main at 493c1d7](https://github.com/wolvever/packfs/commit/493c1d726ffab554018ecfd63ba4bdb3cae88627)
with [A, 3433069](https://github.com/wolvever/packfs/commit/3433069a60bea7cf201369e7337020edc726119d)
and [B, c0e5576](https://github.com/wolvever/packfs/commit/c0e5576623b021caea28ab59ea274db95539f25c).
A combines small edits and selects a complete recovery interval.
B also reuses a 64 KiB verification buffer per active archive in
the server ZIP verifier. This includes ordinary imports and links.
Automatic compaction now covers small ZIP merges on
[recoverable roots](user-manual.md#rebuild-from-a-source-zip-and-incremental-packs).
It needs no additional store requests or new public API. Other roots
already used automatic compaction.

### Sequential replacements of distinct files

The [test](../internal/tree/chain_bench_test.go) links a ZIP of
1,001 stored 1 KiB files. It replaces 1,000 distinct files in name
order. These edits are synthetic. The writer has a 64 MiB cache.
At each checkpoint a new cache opens the pinned revision and exports
the entire tree. Each exported path and SHA-256 is checked outside
timing. A separate clone runs manual compaction and a second cold
export. This clone never supplies the next edit.

Each Linux runner tested both production trees with the same Go test
in 12 alternating pairs. The [A run](https://github.com/wolvever/packfs/actions/runs/53120955700)
used an AMD EPYC 9V74 and tree `13755eb`. The
[B run](https://github.com/wolvever/packfs/actions/runs/53121586070)
used an Intel Xeon Platinum 8573C and tree `9f1b5f3`. Both used
Linux 7.0.0-1024-azure, ext4, 15 GiB, four logical CPUs, Go 1.27.0 and
GOMAXPROCS=4. Keep these runs separate. The chain uses the Go tree API
and an in-memory counting store with no simulated network latency.

The first table shows baseline → B. Private GETs count incremental
packs only. Bytes cover retained private metadata and data before manual
compaction. Time cells show medians, the median paired change and
candidate wins. [A trials](../bench/results/chain-a.jsonl) and
[B trials](../bench/results/chain-b.jsonl) include binary and source
hashes, calls and body bytes.

| Replacements | Private GETs | Cold export ms | Manual compaction ms | Export after manual ms | Private bytes |
|---|---|---|---|---|---|
| 100 | 100 → 34 | 9.21 → 8.81 (-4.4%, 8/12) | 7.41 → 6.83 (-9.4%, 12/12) | 7.08 → 6.45 (-5.9%, 7/12) | 704,036 → 752,898 (+7.0%) |
| 500 | 500 → 172 | 11.79 → 9.61 (-20.8%, 12/12) | 15.96 → 13.62 (-15.8%, 10/12) | 6.87 → 6.49 (-4.0%, 6/12) | 3,195,262 → 3,412,579 (+6.8%) |
| 1,000 | 1,000 → 344 | 15.04 → 10.44 (-30.7%, 12/12) | 26.28 → 20.42 (-21.2%, 12/12) | 9.42 → 7.95 (-10.1%, 8/12) | 6,326,782 → 6,764,176 (+6.9%) |

| Edit interval | 1–100 | 101–500 | 501–1,000 | All edits |
|---|---|---|---|---|
| Main → A ms | 54.96 → 55.87 (+1.5%, 4/12) | 199.59 → 200.87 (+1.0%, 2/12) | 271.38 → 273.56 (+0.1%, 6/12) | 526.64 → 529.53 (+0.5%, 5/12) |
| Main → B ms | 70.31 → 69.83 (-1.5%, 8/12) | 250.92 → 245.83 (-1.9%, 11/12) | 342.03 → 335.30 (-1.7%, 9/12) | 664.36 → 648.70 (-2.2%, 11/12) |

At 1,000 edits the cold export used 1,019 → 363 total GETs, including
one full linked ZIP and 18 metadata reads. Bytes read rose from
2,244,589 to 2,260,621. P95 fell from 19.22 to 11.25 ms. Editing used
1,002 GETs and 4,031 PUTs in each build. No edit read a source or
private payload or listed a prefix. Written bytes grew from 17.51 to
17.95 MB. Manual compaction added a visible revision and left one
private pack GET at all checkpoints. Automatic compaction added no
revisions. A also reduced private pack GETs to 34, 172 and 344.
After manual compaction at 500 edits, A showed a 12.1% slowdown.
B did not repeat it. Both read the same number of objects.

### Independent Mac check

A separate Mac ran [A](../bench/results/chain-mac-a.jsonl) and
[B](../bench/results/chain-mac-b.jsonl) against the same baseline in
12 alternating pairs each. The Mac used macOS 26.5.1, Apple M1, eight
cores, 16 GiB, Go 1.27.0 and GOMAXPROCS=8. The 1,000-edit cold export
improved by 25.1% in A and 20.3% in B. The total edit time changed by
+0.9% and +0.3%. After manual compaction, export time rose 6.1% and
13.4%. Both variants then needed exactly one private pack GET.

[Another 36 pairs for B](../bench/results/chain-repeat.jsonl) tested
that last result. Times below are medians and nearest-rank P95 in ms.
The change column uses the median of paired percentages. A win means
less elapsed time.

| Operation | Median before → B | P95 before → B | Change | B wins |
|---|---|---|---|---|
| 1,000 ZIP edits | 382.21 → 379.87 | 389.78 → 388.68 | -0.6% | 22/36 |
| Cold export after 100 | 3.68 → 3.56 | 4.52 → 4.29 | -2.8% | 21/36 |
| Cold export after 500 | 5.25 → 4.48 | 6.76 → 6.52 | -14.9% | 30/36 |
| Cold export after 1,000 | 5.88 → 4.52 | 8.07 → 7.00 | -22.7% | 31/36 |
| Manual compaction after 1,000 | 12.86 → 11.66 | 18.04 → 14.13 | -9.2% | 31/36 |
| Cold export after manual compaction | 3.28 → 3.42 | 5.60 → 6.53 | +2.8% | 14/36 |

The initial double-digit penalty after manual compaction did not
repeat at the median. The higher P95 remains a concern. Retained
private bytes rose from 6,314,104 to 6,751,128 (+6.9%). Across all
1,000 edits, written bytes rose from 17,442,603 to 17,879,719 (+2.5%).
There were 3,035 private objects on both sides. The trade-off favors
frequent cold reads from object storage. A cold writer with no verified
donors does no extra payload reads and gets no such reduction.

[Profiles](../bench/results/chain-profile.txt) include fixture setup,
clones, verification and five complete runs per process. Each baseline
was profiled separately. The first candidate allocated more memory.
The ZIP verifier allocated a fresh 64 KiB buffer for every archive.
Reusing that buffer reduced sampled allocations in the second pair.
The hash and CRC checks still run for every input file. Peak RSS varied.
These are single process observations.

| Profile | Sampled allocation MiB | User CPU s | System CPU s | Peak RSS MiB |
|---|---|---|---|---|
| Baseline → A | 3,038 → 3,150 | 3.38 → 3.36 | 0.31 → 0.30 | 179.6 → 172.6 |
| Baseline → B | 3,057 → 2,822 | 3.38 → 3.24 | 0.30 → 0.28 | 165.0 → 175.1 |

A separate [12-pair process check](../bench/results/chain-resources.jsonl)
used `/usr/bin/time -l` without profiling. Each process ran one complete
chain, including its independent checks. Median user CPU was 0.645 →
0.610 s, system CPU was 0.05 → 0.05 s and peak RSS was 135.9 → 140.1 MiB
(paired +3.2%). Lower cumulative allocations did not reduce peak memory.

### Real object storage and recovery

[Sanitized measurements](../bench/results/chain-cloud.json) use the
same public 16,430-byte `is` ZIP. The baseline uses the new cloud test
on the old production code. Both candidates use the same test.
Each run used its own prefix in the assigned unversioned BOS bucket.
The writer adds three files under `/edits`. A fresh reader opens the tip
and exports just that directory. A separate replica receives only the
four recovery objects and access to the original ZIP. The test checks
all receipts and content, then reads the replica with another fresh
cache. Counts cover calls at the store boundary and body bytes.
Probe traffic, headers, listing bodies and cleanup are excluded.

| BOS operation | GET before → after | PUT before → after | Read B | Sent B | Wall ms |
|---|---|---|---|---|---|
| Link | 2 → 2 | 5 → 5 | 16,430 → 16,430 | 1,711 → 1,711 | 527 → 480 |
| First two edits together | 3 → 3 | 8 → 8 | 1,681 → 1,681 | 3,772 → 3,771 | 531 → 531 |
| Third edit | 1 → 1 | 4 → 4 | 759 → 759 | 2,344 → 2,512 | 193 → 190 |
| Open tip and scan | 3 → 3 | 0 → 0 | 1,921 → 1,890 | 0 → 0 | 114 → 115 |
| Export edits | 3 → 1 | 0 → 0 | 32 → 112 | 0 → 0 | 59 → 58 |
| Rebuild | 18 → 18 | 9 → 9 | 38,007 → 38,174 | 4,703 → 4,671 | 2,291 → 2,351 |
| Export edits after rebuild | 3 → 1 | 0 → 0 | 32 → 112 | 0 → 0 | 143 → 50 |

The one range GET spans the gaps between members. It reads 80 extra
bytes. The four recovery objects grew from 1,478 to 1,677 bytes. The table
shows baseline → B. A also reduced both exports to one GET.
One sample per build establishes the request pattern only. Each run
removed 27 objects and verified an empty prefix. No multipart upload
ran. Read-only LISTs on S3 took 1,098 and 1,083 ms. Version status
was unavailable, so no S3 writes or replay timings are included.
No production bucket was used.

### Publication and recovery checks

* A normal small merge with a complete inline record can carry two
  earlier ZIPs from the writer cache. The four PUTs on a single leaf
  cover the pack, page, view and head. The revision binds the final
  ZIP. A retry still matches the original request. Replaying the ZIP
  now preserves the grouped ranges even for unchanged donor files.
* Independent move and delete publications still require separate
  recovery records. A single [revision request](../internal/tree/replay_test.go)
  with both operations took four PUTs instead of eight on one leaf.
  Use it only if a single receipt and no intermediate visible state
  are appropriate. A failed second operation wrote nothing. All
  original retry tokens worked after replay with zero new PUTs.
* The release job supplies each full ZIP. The new opt-in
  `-base latest` selects an interval only during isolated recovery.
  It uses the independently acknowledged tip. In tests it followed
  an older whole-root restore across a newer link, required an old
  source grant for a file copy and recovered a retained interval
  after two GC passes. A missing grant, lost dependency, bad pack
  or insufficient retention stopped recovery before publication.
  The default still requires every parent back to the initial link.

* In a [cross-version check](../bench/results/chain-compat.json),
  493c1d7 linked the public `is` ZIP and added one note. B added three
  more notes in separate revisions and combined their ZIPs. The older
  binary read the live history and rebuilt it from surviving packs.
  B also rebuilt it in a fresh replica with `-base latest`. The three
  history checks and all 15 historical exports matched.

### Six public source trees

The [pinned inputs](../bench/results/journey-sources.jsonl) contain
6,404 files and 30,010,296 bytes. Edits are scripted. No fixture code
ran. Each Linux job compared 0 → 100 existing idle roots on disk in
12 pairs per project, with a fresh target, alternating order and
separate server caches. These are CLI wall times in ms including local
HTTP and verification. The verified edit keeps size and mtime fixed.
The harness verifies the pinned exports and all 100 unrelated roots.

| Tree | First upload, A | First upload, B | Verified idle, B | Verified edit, B |
|---|---|---|---|---|
| is | 11.03 → 10.86 (-9.3%, 9/12) | 11.88 → 11.50 (-1.5%, 7/12) | 4.99 → 4.84 (-2.6%, 9/12) | 9.55 → 9.34 (-1.5%, 7/12) |
| json | 48.58 → 69.32 (+22.1%, 5/12) | 49.72 → 48.78 (-1.0%, 9/12) | 7.71 → 7.76 (+0.8%, 5/12) | 22.61 → 22.28 (0.0%, 6/12) |
| click | 33.72 → 34.06 (+1.4%, 4/12) | 36.14 → 36.47 (+0.7%, 4/12) | 9.30 → 9.31 (+0.1%, 6/12) | 18.67 → 17.57 (-4.5%, 9/12) |
| icons | 109.65 → 109.33 (-0.3%, 6/12) | 121.38 → 122.67 (+0.9%, 5/12) | 36.09 → 35.78 (+0.5%, 5/12) | 39.61 → 39.48 (-0.1%, 6/12) |
| client-go | 164.43 → 162.42 (+0.4%, 6/12) | 184.83 → 186.08 (-0.6%, 7/12) | 40.02 → 39.48 (-0.7%, 8/12) | 54.89 → 54.53 (-1.4%, 8/12) |
| image | 33.72 → 33.23 (-2.8%, 8/12) | 31.21 → 31.87 (+2.4%, 3/12) | 7.16 → 7.76 (+6.5%, 4/12) | 13.37 → 12.82 (-5.2%, 8/12) |

The second control uses B on both sides. Cells compare ordinary →
recoverable on a linked root with one edit, a move and a deletion.
These single-edit times measure the cost of recording recovery data.
The third-edit compaction cannot run here.

| Tree | ZIP edit | Move | Delete | Cold export |
|---|---|---|---|---|
| is | 6.73 → 7.00 (+3.8%, 5/12) | 7.20 → 7.51 (-0.2%, 6/12) | 5.67 → 6.51 (+9.7%, 2/12) | 5.27 → 5.34 (+1.5%, 4/12) |
| json | 7.47 → 6.98 (-5.0%, 7/12) | 7.45 → 7.54 (+3.3%, 4/12) | 6.59 → 6.30 (-5.8%, 8/12) | 6.41 → 6.31 (-0.7%, 7/12) |
| click | 10.13 → 9.93 (-0.1%, 6/12) | 9.41 → 9.03 (-3.0%, 8/12) | 8.89 → 8.66 (-2.0%, 6/12) | 8.52 → 8.44 (-2.7%, 7/12) |
| icons | 11.43 → 11.41 (-0.7%, 7/12) | 13.97 → 14.34 (+0.4%, 6/12) | 10.84 → 11.39 (+2.9%, 5/12) | 28.50 → 28.04 (+0.7%, 6/12) |
| client-go | 7.55 → 7.71 (-1.6%, 6/12) | 11.40 → 11.56 (+1.4%, 4/12) | 11.40 → 11.26 (+2.0%, 5/12) | 34.15 → 34.17 (-0.8%, 7/12) |
| image | 8.19 → 7.78 (-7.8%, 7/12) | 7.76 → 7.87 (+5.2%, 5/12) | 7.83 → 7.75 (-0.8%, 6/12) | 12.66 → 12.38 (-2.7%, 7/12) |

[Request checks](../bench/results/chain-requests.txt) used an independent
one-file counting store. Both populations took 3 GET, 5 PUT and 2 LIST
for the first upload, 2 GET for verified idle and 2 GET plus 4 PUT for
a verified edit. The 22.1% first-upload increase for `json` in A did
not repeat in B. Across all six B inputs the first-upload changes
ranged from -1.5% to +2.4%. These measurements do not prove equal
latency. Verified idle on `image` rose 6.5% in B. The second preview
on `is`, `json` and `click` rose 12–14% with median times around
1 ms. A did not repeat those increases. An `is` link and delete with
recovery enabled cost over 5% more in both runs. Each needs an extra
durable PUT. The B `image` move rose 5.2%. Its A result went in the
other direction. All timings remain in the raw trials.

Each damage run restored two revisions with linked and private data per tree from
metadata backups, four from surviving replay packs and four from a
later full link and three edits. That gives 60 verified revision
exports per run. With the first interval missing, strict replay
failed as expected. Truncating each of the last three ZIPs in turn
also stopped `-base latest`. The final ZIP contained all three files.
It could not replace the two earlier records required for history.

| Run | Idle root trials | Replay trials | Fault drills |
|---|---|---|---|
| A | [0 / 100](../bench/results/chain-idle-a.jsonl) | [off / on](../bench/results/chain-replay-a.jsonl) | [damage](../bench/results/chain-damage-a.jsonl) |
| B | [0 / 100](../bench/results/chain-idle-b.jsonl) | [off / on](../bench/results/chain-replay-b.jsonl) | [damage](../bench/results/chain-damage-b.jsonl) |

### Reproduce the comparison

Use the [recovery workflow](https://github.com/wolvever/packfs/blob/b8b371be4750f67eb48a52d8fbdaf381aa9af3ed/.github/workflows/recovery.yml) with a
private temporary directory outside the checkout. It builds both
test executables with the same chain harness, runs them serially,
checks that the binary hashes differ and verifies actual pack counts.
The reports include minima, medians, P95, maxima and paired wins.
For 12 samples the nearest-rank P95 equals the maximum.

```sh
python3 bench/chain.py "$D/base.test" "$D/tree.test" --pairs 12 > "$D/chain.jsonl"
python3 bench/chain.py --report "$D/chain.jsonl"
python3 bench/pair_stats.py bench/results/chain-idle-b.jsonl
python3 bench/pair_stats.py bench/results/chain-replay-b.jsonl
```

For the optional cloud check use `TestCloud` with an authorized
unversioned test bucket, `PACKFS_TEST_SOURCE_ZIP` pointing at a public
fixture and `PACKFS_TEST_REPLAY=chain`. Use the same
[cloud test](../server/cloud_test.go) in the baseline build.

## Root directory maps and history recovery from surviving packs

**2027-01-01.** [PR 30](https://github.com/wolvever/packfs/pull/30)
starts from `54a90ba`. A trusted release service can
[map existing ZIP locations](user-manual.md#map-source-directories-by-root)
without moving an archive. A new root can opt into replay. Normal
linked roots still use version 2. In the BOS trial, replay kept the
GET and PUT counts for a ZIP edit and the subsequent file read.
Initial publication and deletion each cost one additional PUT.

The comparisons below isolate the cost of enabling replay **within**
each build. No time here measures a speedup against main. A stored every
changed entry in a copy. B records current-tree moves and copies by path
and derives the link receipt from the source digest and parent. The
128-file [copy test](../internal/tree/replay_test.go) originally needed
393 operations and 1,639 bytes. B needs three operations and at most
600 bytes. Historical copies can still require explicit entries.

| Run | Revision | Runner | 72 replay pairs | Recovery | Binding benchmarks and requests | 72 idle-root pairs |
|---|---|---|---|---|---|---|
| [A](https://github.com/wolvever/packfs/actions/runs/53112303279) | `d72be23` | Intel Xeon 6975P-C | [trials](../bench/results/replay-a.jsonl) | [faults](../bench/results/replay-damage-a.jsonl) | [Go](../bench/results/replay-bindings-a.txt) | [trials](../bench/results/replay-idle-a.jsonl) |
| [B](https://github.com/wolvever/packfs/actions/runs/53112981272) | `3c5077a` | Intel Xeon 6975P-C | [trials](../bench/results/replay-b.jsonl) | [faults](../bench/results/replay-damage-b.jsonl) | [Go](../bench/results/replay-bindings-b.txt) | [trials](../bench/results/replay-idle-b.jsonl) |
| [C](https://github.com/wolvever/packfs/actions/runs/53113569676) | `c226bc3` | AMD EPYC 9V74 | [trials](../bench/results/replay-c.jsonl) | [faults](../bench/results/replay-damage-c.jsonl) | [Go](../bench/results/replay-bindings-c.txt) | [trials](../bench/results/replay-idle-c.jsonl) |

C retains the verified ZIP in the writer cache even when it cannot
donate bytes to compaction. The warm checkout regression test measured
one redundant pack GET before the fix and zero afterwards.

All runs used Go 1.27.0, GOMAXPROCS=4, four logical CPUs,
15 GiB RAM and ext4. A and B used Linux 7.0.0-1021-aws.
C used Linux 7.0.0-1024-azure. CI tested Git trees `759b02c`, `5d98009`
and `9ea2083`.
Use each runner separately. SHA-256 values for both binaries, ZIP and
source tree appear in the raw trials. The [six public inputs](../bench/results/journey-sources.jsonl)
contain 6,404 files and 30,010,296 logical bytes. The edits are scripted.

The order alternates across pairs. Both modes start from fresh stores
and use the same verified DEFLATE archive. The trusted job links the ZIP.
A client adds a note with `sync --change`, renames it and removes the
largest source file. Each mode has a separate server and destination.
The harness checks the actual object keys and reads the incremental ZIP
to distinguish modes. The times include process startup, local HTTP for
client calls and production verification. Export checks run outside
the timer. No fixture code ran.

### Paired Linux wall times

Each C cell gives ordinary → replay median ms, median of the 12 paired
percentage changes, then replay wins. Cold means a new server cache.
The OS page cache can remain warm. Exports are pinned to the final revision.

| Tree | Link | ZIP edit | Move | Delete |
|---|---|---|---|---|
| is | 10.53 → 11.52 (+7.9%, 6/12) | 18.84 → 21.01 (-2.6%, 6/12) | 7.17 → 17.72 (+4.6%, 5/12) | 6.36 → 7.50 (+2.9%, 6/12) |
| json | 17.11 → 17.55 (+4.0%, 5/12) | 6.75 → 6.86 (+0.1%, 6/12) | 7.01 → 6.92 (+3.3%, 5/12) | 6.27 → 6.36 (+5.2%, 5/12) |
| click | 21.96 → 18.83 (-3.5%, 8/12) | 8.61 → 11.13 (+16.1%, 3/12) | 8.05 → 8.52 (+5.0%, 5/12) | 7.59 → 7.96 (+9.4%, 5/12) |
| icons | 71.02 → 73.24 (+2.1%, 5/12) | 9.80 → 10.18 (+3.4%, 5/12) | 11.10 → 12.24 (+0.7%, 5/12) | 9.39 → 10.05 (+5.4%, 5/12) |
| client-go | 97.45 → 96.84 (+0.2%, 6/12) | 5.92 → 5.97 (-0.3%, 6/12) | 9.66 → 10.69 (+11.1%, 3/12) | 9.48 → 9.17 (+2.0%, 4/12) |
| image | 18.38 → 18.80 (+1.8%, 3/12) | 7.34 → 7.07 (-8.0%, 9/12) | 7.07 → 6.63 (-5.5%, 8/12) | 6.80 → 6.56 (-2.4%, 6/12) |

| Tree | Cold export | Warm export | History | Rebuild once (ms) |
|---|---|---|---|---|
| is | 5.09 → 5.10 (-0.9%, 8/12) | 3.92 → 3.77 (-3.4%, 7/12) | 4.17 → 4.81 (+1.4%, 6/12) | 18.773 |
| json | 6.13 → 6.10 (-0.9%, 8/12) | 4.15 → 4.20 (-0.8%, 7/12) | 4.45 → 4.40 (+4.6%, 5/12) | 50.602 |
| click | 8.05 → 8.12 (+0.5%, 5/12) | 5.31 → 5.58 (+8.5%, 4/12) | 4.73 → 4.15 (-0.2%, 7/12) | 67.953 |
| icons | 26.02 → 26.34 (-0.3%, 6/12) | 11.87 → 11.86 (+0.5%, 6/12) | 4.40 → 3.97 (-6.0%, 8/12) | 174.973 |
| client-go | 32.15 → 32.25 (+3.3%, 5/12) | 16.70 → 16.76 (-1.8%, 7/12) | 4.28 → 3.91 (-0.5%, 6/12) | 229.369 |
| image | 11.99 → 11.88 (-0.5%, 7/12) | 5.90 → 5.99 (+1.4%, 4/12) | 4.68 → 4.31 (-3.6%, 7/12) | 49.605 |

### Physical storage

Private bytes exclude the external ZIP. Extra bytes are differences
between the two median sizes. Each run keeps
four revisions. The extra objects are the link, move and delete records.
The ZIP edit carries its own record. A, B and C report storage for their
respective inputs and modes.

| Tree | Files | ZIP B | Extra bytes (A) | Extra bytes (B) | Ordinary (C) | Replay (C) | Extra bytes (C) | C paired |
|---|---|---|---|---|---|---|---|---|
| is | 3 | 16430 | 1622 | 1267 | 4968.5 | 6236 | 1267.5 | +25.5% |
| json | 4 | 518891 | 1620 | 1268 | 4425 | 5691 | 1266 | +28.6% |
| click | 234 | 582712 | 1617 | 1268 | 64223.5 | 65492.5 | 1269 | +2.0% |
| icons | 3480 | 2778059 | 1625 | 1269.5 | 349122.5 | 350395.5 | 1273 | +0.4% |
| client-go | 2593 | 4621184 | 1660.5 | 1299 | 231563 | 232867.5 | 1304.5 | +0.6% |
| image | 90 | 2093982 | 1636 | 1284 | 27314 | 28598 | 1284 | +4.7% |

### Mapping and idle roots

Five Go measurements per size on runner C. Load expands the complete
JSON. Lookup checks the local file and resolves one map entry. Each lookup
asserts that the parsed snapshot is reused.

| Grants | Load ms | Load B/op | Lookup ns | Lookup B/op | Lookup allocs/op |
|---|---|---|---|---|---|
| 1 | 0.0033 | 1842 | 1706.0 | 272 | 2 |
| 100 | 0.1594 | 109811 | 1718.0 | 272 | 2 |
| 1000 | 1.6156 | 1129375 | 1734.0 | 272 | 2 |
| 10000 | 18.0452 | 13913977 | 1740.0 | 272 | 2 |

The separate first-upload control uses ordinary roots. Each pair starts
with zero or 100 unrelated roots. All runs checked the original objects
after the trials. A win means the 100-root case was faster.

| Tree | A, 0 → 100 ms | B, 0 → 100 ms | C, 0 → 100 ms |
|---|---|---|---|
| is | 7.73 → 7.19 (-3.3%, 9/12) | 7.62 → 8.00 (+4.6%, 4/12) | 10.62 → 10.62 (-0.1%, 6/12) |
| json | 34.16 → 32.93 (-4.4%, 7/12) | 34.75 → 33.40 (-2.2%, 7/12) | 44.76 → 51.74 (+15.0%, 4/12) |
| click | 24.82 → 24.95 (+0.9%, 5/12) | 26.14 → 26.39 (+0.6%, 5/12) | 33.61 → 32.87 (+2.9%, 5/12) |
| icons | 84.17 → 84.18 (-0.2%, 7/12) | 85.58 → 85.72 (+0.1%, 5/12) | 105.83 → 106.74 (+1.7%, 4/12) |
| client-go | 127.16 → 126.71 (-0.4%, 9/12) | 128.72 → 128.62 (-0.2%, 7/12) | 159.99 → 160.79 (-0.1%, 6/12) |
| image | 21.67 → 21.87 (+0.9%, 5/12) | 22.79 → 23.37 (+2.4%, 4/12) | 32.07 → 32.34 (+0.7%, 5/12) |

### Variance and trade-offs

Each first upload used three GETs, five PUTs and two walks in the
simulated store at both populations. In C, `json` upload was 15.0%
slower with 100 idle roots. Its P95 rose from 98.8 to 208.0 ms. In A
and B the same paired changes were −4.4% and −2.2%. The counters show
no extra storage calls. These trials cannot prove equal wall times.

C recorded a 16.1% paired cost for `click` edits. The corresponding
changes in A and B were +0.6% and +0.4%. P95 in C was 110.4 ms for the
ordinary edit and 87.0 ms with replay. The `client-go` move cost 11.1%
in C. Moves and deletes write an extra durable object. The `json`
delete exceeded 5% in A and C. An initial history read on `client-go`
was 23.8% slower in B and 4.5% slower in C. Keep those observations
separate. We retained every timing, including the 125.4 ms `is` move.
The paired median can differ from the ratio of the two medians.

The four revisions add about 1.3 kB of private data in B and C.
The penalty is proportionally largest for small roots. The source ZIP
size stays fixed. Normal reads require no recovery lookup. Keeping each
small merge self-contained disables automatic donor packing on these
roots. Measure cold checkout after many edits before enabling replay
on long-lived roots. Manual compaction can still publish a revision.

### Real object storage

[Three BOS drills and read-only checks](../bench/results/replay-cloud.json)
used assigned test prefixes. Each stored a 16,430-byte public `is` ZIP
under a disposable `source_code/projects/app/` directory. Each checked
that versioning was disabled before writing. The ordinary link ran
first, then the replay link. A and B had no tree cache. C enabled the
cache after linking and added an export on the writer. A single sample
per mode cannot establish a latency improvement. These are store calls
and body bytes. Counts exclude probe traffic, listing bodies, protocol
overhead and cleanup.

| C operation | Ordinary → replay GET | PUT | Read B | Sent B | Wall ms |
|---|---|---|---|---|---|
| Link | 2 → 2 | 4 → 5 | 16,430 → 16,430 | 1,472 → 1,708 | 512 → 380 |
| Edit | 3 → 3 | 4 → 4 | 1,386 → 1,398 | 1,444 → 1,738 | 332 → 249 |
| Read edit | 2 → 2 | 0 → 0 | 536 → 549 | 0 → 0 | 114 → 119 |
| Export on writer | 1 → 1 | 0 → 0 | 16,430 → 16,430 | 0 → 0 | 59 → 65 |
| Delete on open transaction | 0 → 0 | 3 → 4 | 0 → 0 | 1,865 → 2,181 | 129 → 130 |

Each link also used one private prefix walk. All runs preserved the source.
In C the replica received only three recovery objects, 954 bytes in total.
The first trial used 1,111 bytes. Rebuilding took 1,682 ms, 15 GETs
including two ranges, seven PUTs and two walks. An independent deep
check and historical reads took 1,408 ms. Each run removed 29 objects
and checked the empty prefix. There were no multipart uploads. S3
listed an empty disposable prefix in 1,108 ms. Versioning status remained
unconfirmed. S3 stayed read-only. No production bucket or private
application data was used.

### Damage and correctness

[The initial Linux run](../bench/results/replay-initial-fault.jsonl)
and [local run](../bench/results/replay-mac.jsonl) stopped on a preview
of `json.hpp`. The harness expected 206 for a file larger than 1 MiB.
It now verifies the complete 200 response for that stream and still
requires 206 and an exact Content-Range for eligible small files.
The local results come from a shared Mac and are for correctness only.

| Scenario | Required outcome | Observed |
|---|---|---|
| Revoke and replace a grant with readers active | No stale access on the next request | Denied after revocation. All six exports matched after reload. |
| Remove or corrupt the full ZIP or any of four packs, or flip only the edit payload | Reject before writing to the replica | 11 rejected cases per tree. Surviving files unchanged. |
| Remove all metadata, recipes and backups. Add an unrelated upload. | Follow the confirmed tip and ignore the orphan | 24 historical exports and six complete histories matched per run. |
| Rebuild over a live head or interrupt metadata copy | Preserve the old head or leave it absent | Occupied replicas rejected. Interrupted copy exposed no head. |
| Mix first-link modes, damage the version marker, omit a receipt or fail a pack PUT | Reject ambiguous success or unsafe GC | Regression tests passed. |
| Rotate history, retry writes, share chunks and compact | Preserve receipts and contents | Restored a 35-revision chain and a shared recipe. Both differential restore and replay passed after compaction. |

Recovery needs a separately confirmed revision ID, the mapped source
ZIPs and a complete retained chain. Never infer committed history from
timestamps. A pre-existing root without replay packs still needs a
backup for exact history. See [limits and recovery steps](user-manual.md#rebuild-from-a-source-zip-and-incremental-packs).

### Reproduce

Use the [Linux workflow](../.github/workflows/recovery.yml) for builds,
input verification, measurement order and Go benchmarks. Run
`python3 bench/pair_stats.py bench/results/replay-c.jsonl` for per-operation
minimum, median, nearest-rank P95, maximum, paired change and wins.
The same script accepts `replay-idle-c.jsonl`. Keep separate runner files.

For a designated cloud test identity, use the existing TestCloud settings
for one provider and a unique test group. Set `PACKFS_TEST_READ_ONLY=1`
for a list and versioning check only. For an authorized disposable,
unversioned test bucket, use a fresh process with `PACKFS_TEST_REPLAY=1`
and `PACKFS_TEST_SOURCE_ZIP` pointing to a public ZIP with no root
`review.txt`. Run `go test -mod=readonly -count=1 -v -run '^TestCloud$' ./server`.
Check the cleanup result. The [cloud test](../server/cloud_test.go)
uses the tree API directly. It does not exercise cross-bucket permissions.

## Idle roots and recovery after combined failures

**2026-12-31.** [PR 29](https://github.com/wolvever/packfs/pull/29) adds
tests against main `4cee661`. The production code, CLI and data format
stay the same. With 100 idle roots, first uploads for two of six inputs
slowed by more than 5% on one of three runners. Neither slowdown
repeated on the other two. This does not establish equal
latency under concurrent traffic or over an object storage network.

| Run | GitHub PR tip | Linux runner | Raw trials | Mixed recovery | Go benchmarks |
|---|---|---|---|---|---|
| [A](https://github.com/wolvever/packfs/actions/runs/52946999047) | `0df0172` | AMD EPYC 7763 | [72 pairs](../bench/results/root-drill-a.jsonl) | [6 trees](../bench/results/mixed-loss-a.jsonl) | [144 rows](../bench/results/recovery-a.txt) |
| [B](https://github.com/wolvever/packfs/actions/runs/52947413697) | `06ec421` | AMD EPYC 9V45 | [72 pairs](../bench/results/root-drill-b.jsonl) | [6 trees](../bench/results/mixed-loss-b.jsonl) | [144 rows](../bench/results/recovery-b.txt) |

Both runners had four logical CPUs, 15 GiB RAM, ext4, Linux
7.0.0-1024-azure x86-64, Go 1.27.0 and GOMAXPROCS=4. B added the
request count test and rejected incomplete reports. Its CI checkout
had tree `33b696b4e3d4eb6ee73f70a166f285990b2f698c`. Keep A and B
separate. The [local Mac drills](../bench/results/mixed-loss-mac.jsonl) ran on
an Apple M1 with macOS 26.5.1, Go 1.27.0, GOMAXPROCS=8 and a shared
APFS USB SSD. Compiler jobs delayed process startup. Exclude Mac timings. No application code from the fixtures ran.

### First upload with 0 or 100 existing roots

The [runner](../bench/root_drill.py) cycles through the [six pinned trees](../bench/results/journey-sources.jsonl)
to upload 100 independent roots. This repeats public contents across
different roots. All 649 seed files, including lock files, retained
their paths and SHA-256 digests at the end of each run. The control
store remained empty after cleanup. Each trial counts the existing
heads, uses a fresh target, starts a new server and client cache, then
removes the target. The two populations alternate order. OS caches
remain enabled. All measurements include command startup or HTTP
request time. Server startup and independent export checks are outside
the timers.

Each cell with two values gives median milliseconds for 0 / 100.
Change is the median of the 12 within-pair relative changes. Wins
count pairs where 100 was faster. Each comparison requires identical
input and executable hashes. No trials were dropped. For example, B's
json uploads ranged from 30.91 to 313.73 ms at zero and 31.06 to
236.01 ms at 100. Ratios of group medians can be misleading.

| Input | A upload | A change | A wins | B upload | B change | B wins |
|---|---:|---:|---:|---:|---:|---:|
| is | 13.00 / 12.31 | -6.80% | 8 | 7.96 / 7.36 | -6.57% | 10 |
| json | 49.04 / 47.82 | -1.53% | 9 | 55.08 / 35.67 | -3.52% | 8 |
| click | 38.65 / 38.39 | -1.94% | 9 | 24.66 / 24.63 | -1.19% | 9 |
| icons | 122.13 / 121.69 | -0.65% | 8 | 80.03 / 81.54 | -0.34% | 7 |
| client-go | 180.38 / 180.36 | -0.54% | 7 | 129.08 / 129.20 | -3.39% | 9 |
| image | 32.57 / 32.37 | -1.54% | 8 | 21.60 / 21.99 | +1.82% | 4 |

The same writer then runs `sync --verify` twice. The first call must
send nothing. The second must publish a first-byte edit to the largest
file with its size and mtime preserved. We check both revisions by
export. We then remove this root, link an existing DEFLATE ZIP and
read bytes 1 through 7 of its largest member up to 1 MiB. Each request
must return 206, the correct range and the correct bytes. The first
request starts with an empty PackFS cache. The second uses the same
server. We verify the entire linked export as well. The table shows B.

| Input | Idle verify | Change | Edited verify | Change | Range cold / warm at 100 | Link change |
|---|---:|---:|---:|---:|---:|---:|
| is | 3.45 / 3.51 | -0.44% | 6.05 / 6.16 | +2.61% | 1.39 / 0.56 | -2.88% |
| json | 6.44 / 5.16 | -5.12% | 26.52 / 15.85 | -2.05% | 3.57 / 0.64 | +0.36% |
| click | 6.61 / 6.45 | +1.67% | 11.85 / 11.93 | +0.55% | 3.96 / 0.73 | +3.91% |
| icons | 28.01 / 28.16 | +0.96% | 29.11 / 30.18 | +4.10% | 7.64 / 0.69 | -0.78% |
| client-go | 29.59 / 29.39 | -2.17% | 40.26 / 39.74 | -1.54% | 11.14 / 0.72 | +0.09% |
| image | 5.41 / 5.46 | +1.23% | 9.58 / 9.12 | -3.47% | 5.62 / 0.69 | -3.78% |

These are the paired slowdowns above 5% in either run. None exceeded
5% in both. `edited` is the ZIP export after editing. The Range
requests include a new loopback HTTP session. A cold reader checks
the entire source ZIP even for a seven-byte response. These trials
compare root counts and cannot attribute the earlier verified-sync
variance to a code change.

| Input | Operation | A change | B change |
|---|---|---:|---:|
| click | verifiedIdle | +9.49% | +1.67% |
| icons | edited | +8.69% | -1.26% |
| client-go | edited | +8.42% | +0.66% |
| image | verifiedEdit | +5.40% | -3.47% |
| click | rangeCold | -1.90% | +9.61% |
| click | rangeWarm | +0.98% | +7.18% |
| client-go | rangeWarm | -2.19% | +9.21% |

[SDK request counts](../bench/results/idle-requests.csv) matched in
12 repetitions of the [one-file test](../server/cloud_test.go) in B.
GET / PUT / Walk counts were 3 / 5 / 2 on first sync, 2 / 0 / 0
on idle verify and 2 / 4 / 0 after the edit in both populations.
The SDK uses loopback HTTP and the untagged simulator path. Counts
include misses. The [server benchmark](../bench/results/recovery-workloads.csv)
also ran 500 single pushes on 100,000 files. Median / p95 times were
6.13 / 7.66 ms in A and 4.24 / 6.29 ms in B.

### Follow-up on a third runner

[Run C](https://github.com/wolvever/packfs/actions/runs/52948168962)
tested tip `1099139` on an AMD EPYC 9V74. The system and process
settings matched A and B. Keep this run separate. All
[72 pairs](../bench/results/root-drill-c.jsonl) passed with the same
649 seed files intact. The [six fault drills](../bench/results/mixed-loss-c.jsonl)
passed again. [Recovery costs](../bench/results/recovery-c.txt) at 500
revisions still show 2,032 GETs for full and six for differential.
All 12 repetitions of the SDK request test in C matched B.

First-upload timings varied much more in C. The spread below uses
the third and tenth sorted relative changes among the 12 matched
pairs. It includes zero for each input. We kept all outliers.

| Input | C upload ms, 0 / 100 | Paired change | Third to tenth | Wins at 100 |
|---|---:|---:|---:|---:|
| is | 11.33 / 11.54 | 15.58% | -14.69% to 346.27% | 4 |
| json | 61.57 / 80.64 | 8.23% | -39.50% to 64.20% | 4 |
| click | 48.70 / 59.98 | 0.99% | -59.20% to 131.13% | 6 |
| icons | 121.76 / 107.69 | -12.46% | -39.21% to 1.65% | 9 |
| client-go | 177.03 / 161.39 | -0.87% | -26.34% to 14.17% | 7 |
| image | 32.37 / 32.52 | 2.44% | -6.64% to 48.77% | 6 |

The largest uploads by elapsed time for is were 95 and 232 ms.
For json the maxima were 437 and 541 ms. Other slowdowns above 5%
in C were is idle verify (+10.59%), json and client-go edited verify
(+12.42% and +6.77%), and ZIP linking on is, json, click and image
(+17.62%, +43.71%, +30.07% and +5.92%). These effects did not repeat
above 5% in A or B. The cause remains open. Repeat on a dedicated
disk and separate process startup from sync and write latency before
changing the storage path.

### Retained history and backup cost

[BenchmarkRecovery](../internal/tree/recovery_bench_test.go) overwrites
one 4 KiB file per revision. The differential uses a full ZIP from
exactly one revision earlier. It measures `BackupMetadataSince` with
output discarded. Scheduled checkpoint comparison, filesystem sync
and rotation are excluded. Each median uses 12 samples of three
operations each. Counts, body bytes and allocations are from B, rounded
to whole units. One simulator Walk per operation excludes provider
pagination. Bytes read omit local backup reads and listing results.
Allocated bytes measure total Go allocations per operation, not peak RSS.

| Retained | Operation | A ms | B ms | GET | Read B | Allocated B | Allocations |
|---:|---|---:|---:|---:|---:|---:|---:|
| 2 | Full | 0.124 | 0.113 | 10 | 2,710 | 518,650 | 280 |
| 2 | Differential | 0.130 | 0.089 | 6 | 1,820 | 573,141 | 299 |
| 2 | Check | 0.042 | 0.020 | 6 | 1,788 | 15,493 | 113 |
| 2 | Verify | 0.055 | 0.028 | 8 | 9,980 | 68,533 | 168 |
| 100 | Full | 5.508 | 2.901 | 408 | 140,284 | 8,866,053 | 9,775 |
| 100 | Differential | 4.901 | 2.813 | 6 | 5,546 | 8,736,077 | 7,223 |
| 100 | Check | 1.307 | 0.656 | 205 | 72,439 | 652,960 | 4,270 |
| 100 | Verify | 2.160 | 1.098 | 305 | 482,039 | 1,260,621 | 6,455 |
| 500 | Full | 17.280 | 11.414 | 2032 | 701,586 | 40,030,285 | 48,077 |
| 500 | Differential | 15.887 | 9.696 | 6 | 23,508 | 39,104,876 | 35,008 |
| 500 | Check | 5.841 | 3.187 | 1017 | 362,070 | 3,363,720 | 21,506 |
| 500 | Verify | 10.129 | 5.352 | 1517 | 2,410,070 | 6,332,668 | 32,155 |

At 500 revisions the differential cut store reads from 2,032 to 6 GETs
and body bytes by 96.6%. It still allocated 39.1 MB versus 40.0 MB.
The reader checks the full base and traverses retained metadata.
Profile that work before changing backup validation. The six GETs
do not predict the cost of a long-lived base or a history block split.

### Mixed-source recovery

Each drill links a ZIP, saves a full backup, adds a managed Unicode file
and rotates the backup. The trials inject faults only in disposable disk
stores. All six inputs passed every row in A and B.

| Fault | Required and observed result |
|---|---|
| Roll back to the first valid head | Checkpoint check and rotation reject it. Backup bytes stay intact. |
| Truncate the first retained view | Repair refuses to overwrite it. GC stops. The store stays unchanged. |
| Remove the view and head, then flip a bit in the full ZIP's head or truncate the differential | Both restores fail before writing. No fallback to the old head. |
| Remove the external ZIP or managed payload during the same repair | Both restores fail without creating metadata. |
| Supply intact inputs and retry repair | Both historical exports match their independent path and SHA-256 maps. A repeated repair leaves identical bytes. |
| Replace either payload with zeros of equal length | Presence checks pass. Content verification fails. Repairing the bytes restores a clean check. |

These are individual B observations, including process startup. The
full ZIP describes the first revision. The differential describes what
the second needs in addition to that ZIP. Small changes can cost
more than the initial archive on small trees.

| Input | Full B | Differential B | Repair ms | Checkpoint and content check ms |
|---|---:|---:|---:|---:|
| is | 2,386 | 2,452 | 4.47 | 3.87 |
| json | 1,996 | 2,336 | 4.51 | 10.70 |
| click | 16,923 | 17,498 | 6.83 | 12.64 |
| icons | 227,847 | 29,144 | 23.17 | 57.75 |
| client-go | 172,359 | 2,993 | 19.64 | 72.09 |
| image | 7,730 | 8,248 | 5.65 | 13.19 |

Additional tests inject [rollback during rotation and lost acknowledgements](../cmd/packfsd/automatic_test.go),
[interrupted salvage and corrupt ZIP or Zstandard data](../internal/tree/salvage_test.go),
and [shared cache reads and missing historical ZIPs during GC](../internal/tree/source_zip_test.go).
A warm reader can serve previously verified bytes after the source
disappears. Run an independent `-check -backup-dir ... -verify-content`
before resuming writes. No cloud or production data was used.

Run the [workflow](../.github/workflows/recovery.yml) or use a new
private directory outside the checkout. Install requests and psutil
from the ranges in the workflow. The summary includes min, median,
p95, max, paired change and wins. It rejects incomplete runs.

```sh
export GOMAXPROCS=4
make build OUT="$D"
python3 bench/journey_sources.py "$D/sources"
python3 bench/root_drill.py damage "$D" "$D/bin"
go test -mod=readonly -count=12 -run '^TestIdleRootRequests$' -v ./server
go test -mod=readonly -run '^$' -bench '^BenchmarkRecovery$' -benchmem -count=12 -benchtime=3x ./internal/tree
python3 bench/root_drill.py measure "$D" "$D/bin" > "$D/roots.jsonl"
python3 bench/pair_stats.py "$D/roots.jsonl"
```

## Payload salvage, rollback checks and existing source ZIPs

**2026-12-31.** [PR 28](https://github.com/wolvever/packfs/pull/28)
starts at `2ef1266`. Local build `2b804aa` and GitHub commit `308b8b6`
have the same tree `f2193f00c8e60968a06926f7f357c4c092fe2fd7`. The
two ordinary builds embed clean source revisions. See the binary
hashes in the [paired runs](../bench/results/continuity.jsonl).

### Changes and costs

| Operation | Previous behavior | New behavior | Cost |
|---|---|---|---|
| No metadata or backup survives | Operator could inspect an offline disk copy with Python | Read-only salvage on a root, including cloud copies. Deduplicate candidates by SHA-256. | One uploads traversal and one full GET per payload. Private output space required. |
| Older valid head | Ordinary checks could pass | Compare an independent checkpoint and the retained chain when checking or rotating | No background read on normal requests. An unchanged backup checks one head. |
| Repeated backups | Select the base and output for each run | Save one full ZIP and replace one differential on each change | One checkpoint read plus history blocks if needed. Reuse unchanged records from the full ZIP. |
| Explicit checkpoint check | No comparison with an independent record | Reject a conflicting head or modified retained records | One extra metadata GET per shared immutable record for the digest comparison. |
| Existing release ZIP | Copy payload into a new PackFS pack | Authorize one root and publish metadata that references the ZIP by digest | No payload PUT. Read and verify the ZIP on link and on a cold content read. |

All 24 [matched storage steps](../bench/results/continuity-cost.csv)
kept the same GET, PUT, LIST and net object counts. This uses the same
local simulator and test as PR 27. The control rows come from that PR's
final build, which has the same implementation as `2ef1266`. The ordinary
root format and the number of persisted objects stay the same.

The [backup tests](../cmd/packfsd/automatic_test.go) cover a crash during
rotation, a legal-looking empty view substituted for a historical one,
a discontinuous history behind the checkpoint, rollback, a fork, missing
archives and history expiry. Only an explicit check or the scheduled
job compares with the independent checkpoint. A rollback between two
unrecorded publications can escape detection. Stop writers and GC for
a consistent backup and restore in isolation. See the [runbook](user-manual.md#schedule-backups-and-detect-rollback).

For a 17 MiB stored ZIP, the [source test](../internal/tree/source_zip_test.go)
recorded one full source GET to link, one full GET and a one-byte presence
probe for a content check, then one full GET to export all 17 members
on a cold reader. Sharing the verified ZIP across windows avoids reading
the entire object for each range. Native packs still use range reads.
Linking requires a trusted binding on each node and long-lived immutable
source objects. Old nodes reject the upgraded head.

### Six source trees under failure

The [same six inputs](../bench/results/journey-sources.jsonl) contain
6,404 files and 30,010,296 bytes. The [runner](../bench/continuity.py)
uses regular files from fixed commits and scripted transactions. A is
the initial publication. B replaces the first byte of the largest file
without changing its length or mtime. C adds a disjoint Unicode file.
D restores A. The prior full backup and latest differential must match
a newly generated full backup at D. Each checkout and export has an
independent path and SHA-256 oracle.

| Test on a disposable copy | Required result | Observed |
|---|---|---|
| Replace D's head with the valid A head | Detect rollback and preserve backup bytes | Ordinary check accepted A. Checkpoint check and rotation rejected it on all six trees. |
| Remove all metadata, plans and recipes | Preserve payloads and recover byte candidates without using backups | Raw object hashes survived. No new head. Two logical digests were absent. |
| Supply the independent backup pair | Recreate the right history in isolation | All 24 retained exports from the six accepted runs matched. |
| Link a ZIP twice at the same base | No duplicate revision or payload copy | All six stores were unchanged on retry. |
| Remove the root binding or run the previous binary | Reject an unsupported root | Both checks failed on all six roots. |
| Remove linked metadata, restore, then change source bytes at the same key | Export identical files. Detect replacement. Verify after repair. | Passed on all six inputs. |

The runner copied only payloads into an otherwise empty store for
salvage. Its offline reference set contains every distinct file digest
in A through D, deduplicated within each project. A hash match says
nothing about the latest path, publication status or deletion order.
Times are individual observations in ms, including process startup.

| Source | Matched digests | Raw objects | Salvage | Full ZIP B | Latest differential B | Rotate | No change | Restore pair | Check restored contents and checkpoint |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| is | 5/5 | 4 | 26.4 | 6,936 | 5,171 | 74.1 | 25.9 | 244.0 | 22.8 |
| json | 5/6 | 5 | 329.1 | 8,769 | 6,090 | 570.9 | 8.0 | 2,134.3 | 17.3 |
| click | 216/216 | 4 | 85.8 | 50,698 | 34,607 | 47.0 | 7.8 | 235.5 | 20.1 |
| icons | 3,482/3,482 | 4 | 5,285.2 | 290,698 | 64,068 | 68.3 | 12.7 | 357.4 | 70.2 |
| client-go | 2,476/2,477 | 5 | 8,647.3 | 206,961 | 34,533 | 67.4 | 9.3 | 324.1 | 83.9 |
| image | 91/91 | 4 | 147.5 | 23,059 | 15,924 | 72.1 | 7.6 | 285.4 | 14.4 |

Salvage matched 6,275 of 6,277 digests. The two incomplete trees
reproduced the earlier offline Zstandard exercise. A changed file can
refer to chunks in another object. Physical order cannot reconstruct
the recipe. Restore the trusted metadata to recover these files exactly.
Keep a separate copy of the metadata even if every payload has its own replica.

### Storage when the source already exists

Both variants started with the same deterministic DEFLATE ZIP. The
control sent that ZIP through the usual client import. The candidate
linked it without writing an upload object. Additional storage is the
sum of managed object sizes just after publication, excluding the
existing source, lock files and external operator configuration.
The ordinary import includes the client and loopback HTTP. The link is
a local administrative process. These have different cost boundaries.

| Source | Original B | Import adds B | Link adds B | Added bytes saved | Import ms | Link ms | Cold export ms, import / link |
|---|---:|---:|---:|---:|---:|---:|---:|
| is | 16,430 | 17,687 | 1,386 | 92.2% | 97.7 | 128.6 | 9.1 / 14.7 |
| json | 518,891 | 520,425 | 996 | 99.8% | 161.7 | 950.9 | 8.7 / 119.9 |
| click | 582,712 | 598,620 | 15,925 | 97.3% | 150.0 | 113.9 | 11.3 / 13.6 |
| icons | 2,778,059 | 3,003,732 | 226,847 | 92.4% | 417.5 | 296.1 | 28.3 / 25.8 |
| client-go | 4,621,184 | 4,792,197 | 171,503 | 96.4% | 505.0 | 198.7 | 58.6 / 71.6 |
| image | 2,093,982 | 2,100,844 | 6,730 | 99.7% | 280.9 | 114.0 | 12.4 / 14.0 |

### Normal transfer observations

Each pair used a fresh destination, fresh servers, separate indexes
and a new store. The leading build alternated by tree. All nine pairs
passed. Three json pairs overlapped compilation. The table includes only
the six pairs with no detected compiler. These individual times in ms
are insufficient to rank builds. The host had substantial stalls even
without a detected compiler. All measured outliers remain in the data.

| Source | Upload, base / new | Download | Unchanged | Verified edit | Disjoint edit | Rollback | Live objects after D |
|---|---:|---:|---:|---:|---:|---:|---:|
| is | 163.5 / 10,172.1 | 19.1 / 49.1 | 8.4 / 15.0 | 106.0 / 115.5 | 143.0 / 154.4 | 63.5 / 63.4 | 14 |
| json | 436.3 / 4,972.8 | 18.7 / 52.0 | 8.4 / 7.5 | 261.9 / 1,746.3 | 141.6 / 826.0 | 49.9 / 287.3 | 19 |
| click | 173.6 / 210.2 | 40.8 / 27.0 | 9.2 / 9.9 | 114.9 / 97.0 | 136.5 / 119.1 | 57.9 / 49.7 | 15 |
| icons | 467.9 / 310.8 | 233.6 / 415.6 | 16.8 / 17.4 | 149.3 / 90.1 | 477.8 / 120.1 | 1,000.3 / 52.5 | 15 |
| client-go | 572.6 / 576.9 | 679.8 / 456.0 | 25.1 / 23.3 | 318.2 / 289.1 | 134.5 / 131.4 | 57.1 / 63.0 | 19 |
| image | 290.7 / 1,341.3 | 23.0 / 1,119.4 | 9.9 / 8.1 | 91.4 / 1,347.2 | 131.2 / 123.8 | 66.2 / 61.3 | 15 |

### Where the verified edit spent time

We repeated the same-length edit with the original mtime on the
3,480-file Simple Icons tree. Each trial started two new servers and
a new store. A separate download verified the published bytes. We
compared three [instrumented builds](../bench/results/verify-profile.jsonl)
in rotating order. Each occupied each position four times in the
12 accepted triples. The samples use Go overlays. These are diagnostic
timings, separate from ordinary CLI trials.

- `old` is `edca02a`, the reference before PR 27.
- `main` is `2ef1266`, the actual baseline for PR 28. Its CLI and SDK
  sources match the old build. The earlier +8.1% observation did not
  repeat. The median paired wall time fell 7.7% in this sample. The
  standalone medians were nearly equal.
- The raw label `candidate` is a **discarded experiment** on that
  baseline. It overlapped the full remote walk with local hashing for
  verified pushes with an explicit base. It still checked the base,
  read every local file and rejected conflicts. No SDK change shipped.

Each cell gives minimum / median / maximum in ms. With 12 observations
the nearest-rank p95 equals the maximum. Changes use the median of
within-triple ratios. Parentheses show wins out of 12.

| Phase | Old | Main | Parallel experiment | Main vs old | Parallel vs main |
|---|---:|---:|---:|---:|---:|
| CLI wall | 129.91 / 168.00 / 1,157.25 | 127.16 / 168.39 / 649.95 | 118.00 / 198.28 / 311.28 | -7.7% (8) | +19.5% (4) |
| Remote and local inventories | 43.65 / 56.45 / 68.11 | 50.05 / 57.58 / 91.01 | 48.12 / 53.57 / 78.71 | +7.4% (4) | -9.3% (9) |
| Remote listing | 3.85 / 4.27 / 5.22 | 3.70 / 4.61 / 7.86 | 4.71 / 6.59 / 27.54 | +1.2% (6) | +49.9% (2) |
| Local walk | 3.14 / 3.47 / 4.67 | 3.19 / 3.77 / 6.72 | 3.51 / 4.84 / 23.05 | +5.4% (3) | +16.4% (3) |
| File inspection and hashing | 35.98 / 47.97 / 59.74 | 38.40 / 49.23 / 78.02 | 43.55 / 48.21 / 64.41 | +7.8% (4) | -3.1% (7) |
| ZIP build | 0.43 / 0.48 / 0.87 | 0.46 / 0.53 / 8.29 | 0.48 / 0.83 / 1.92 | +6.2% (2) | +50.8% (3) |
| PATCH | 68.45 / 101.71 / 1,080.60 | 50.44 / 94.53 / 581.95 | 55.67 / 117.92 / 249.36 | -22.4% (10) | +36.2% (3) |
| Longest file sync | 55.42 / 79.96 / 1,030.71 | 46.63 / 61.06 / 576.03 | 52.27 / 88.47 / 176.77 | -16.1% (8) | +44.2% (3) |
| Local index | 1.51 / 2.05 / 10.53 | 1.38 / 2.05 / 2.83 | 1.32 / 1.71 / 2.50 | +1.3% (6) | -23.1% (9) |
| Wall less PATCH | 55.23 / 73.62 / 81.05 | 63.75 / 70.73 / 119.88 | 60.08 / 67.36 / 111.87 | +6.2% (4) | -10.4% (9) |

The largest timing variation in the older comparison was in PATCH. In the 12
old/main pairs, the Spearman correlation of the change in wall time
with the change in PATCH time was 0.90. For the longest file sync it
was 0.67, compared with 0.25 for file inspection and hashing. Each
accepted run had four file syncs. They overlap. Do not sum their times
or add nested phases to the wall time. Large disk stalls affect the
tails. These observations locate the variability in this replay. They
cannot establish the cause of an earlier uninstrumented run.

The parallel experiment reduced the combined inventory phase by 9.3%
and wall time outside PATCH by 10.4%. Total time rose 19.5%, with four
wins. The longest sync also rose 44.2%. We removed the experiment.
There is no evidence here for weakening durability, trusting timestamps
in verified mode or changing the HTTP protocol.

The raw data retains seven triples with observed compilation and one
row from an interrupted initial run. These do not enter the timings.
The operator stopped the first run when a build started. Later the
runner sampled compiler processes about every 0.8 s, excluded affected
groups and repeated them. This does not rule out other disk activity.

### Verified sync with ordinary binaries

The uninstrumented reruns alternate `2ef1266` (base) and the final
implementation (hard). They cover the original Simple Icons concern
and the three trees that saw multi-second stalls during the full
journeys. Each pair starts from the same source and fresh state.
The [raw CLI runs](../bench/results/verify-plain.jsonl) record elapsed time.
The runner downloads the new version and verifies every digest outside
the timed edit. Each timing cell shows minimum / median /
maximum in ms. Nearest-rank p95 equals the maximum for 12 pairs.

| Source | Operation | Baseline | Candidate | Paired change | Wins |
|---|---|---:|---:|---:|---:|
| icons | Verified edit | 112.0 / 172.0 / 1,428.9 | 138.9 / 178.9 / 258.9 | +14.7% | 5 |
| icons | First upload | 330.5 / 438.5 / 2,061.2 | 345.7 / 463.5 / 1,483.8 | +4.6% | 5 |
| icons | Checkout | 200.2 / 420.4 / 3,089.1 | 230.5 / 251.0 / 553.1 | -11.4% | 10 |
| icons | Unchanged | 17.2 / 19.3 / 25.6 | 16.2 / 18.5 / 21.0 | -4.6% | 8 |
| json | Verified edit | 295.1 / 391.0 / 468.5 | 295.9 / 413.4 / 531.1 | +1.9% | 6 |
| json | First upload | 362.1 / 478.1 / 3,888.6 | 353.7 / 471.0 / 562.1 | -0.8% | 7 |
| json | Checkout | 13.7 / 16.7 / 25.0 | 14.0 / 17.3 / 24.9 | +5.5% | 4 |
| json | Unchanged | 8.0 / 9.6 / 13.4 | 7.8 / 9.4 / 43.4 | +1.6% | 6 |
| image | Verified edit | 84.8 / 114.4 / 866.3 | 100.0 / 117.0 / 1,910.4 | +3.2% | 5 |
| image | First upload | 194.1 / 234.1 / 3,268.4 | 227.1 / 252.6 / 1,301.1 | +4.8% | 3 |
| image | Checkout | 16.3 / 23.6 / 60.6 | 17.3 / 23.1 / 224.5 | +3.9% | 6 |
| image | Unchanged | 8.2 / 10.7 / 598.3 | 8.1 / 10.8 / 35.0 | +8.1% | 6 |
| is | Verified edit | 57.1 / 106.3 / 119.8 | 60.6 / 86.0 / 138.9 | -7.9% | 9 |
| is | First upload | 105.6 / 121.9 / 155.5 | 90.4 / 136.0 / 161.7 | +5.0% | 4 |
| is | Checkout | 9.3 / 11.0 / 12.6 | 9.4 / 11.7 / 30.7 | +6.2% | 4 |
| is | Unchanged | 7.4 / 8.1 / 11.8 | 7.5 / 9.3 / 13.5 | +6.4% | 3 |

The table uses 48 pairs. We kept 13 additional pairs in the raw file and excluded them from timing because a compiler was active.

In ordinary builds, verified edits moved by +14.7% for icons, +1.9% for
json, +3.2% for image and −7.9% for is. These are paired changes. For
icons the two sample medians were 172.0 and 178.9 ms. The median of
ratios can differ from the ratio of medians. First uploads ranged
from −0.8% to +5.0%. The multi-second first uploads in the single
journeys did not recur at the median.

Other increases above 5% were json checkout (+5.5%), is checkout (+6.2%),
image unchanged (+8.1%) and is unchanged (+6.4%). The corresponding
differences of standalone medians were 0.6, 0.7, 0.1 and 1.2 ms.
Some runs stalled for much longer. The counters show no extra normal
store requests and the SDK and CLI transfer code are unchanged. This
does not rule out a timing regression. Keep these measurements separate
from the phase-timed runs and repeat on a dedicated disk.

### Final implementation with phase timers

The [follow-up](../bench/results/verify-followup.jsonl) reran the
Simple Icons case with the same probes applied to the actual baseline
and the final implementation. These 12 pairs are separate from the
unmodified binaries above. Every accepted edit issued four file syncs.
Times below are medians in ms. The ratio column uses within-pair ratios.

| Phase | Baseline | Candidate | Paired change | Wins |
|---|---:|---:|---:|---:|
| Wall time | 153.79 | 145.12 | +2.8% | 5 |
| Directory walk | 3.46 | 3.45 | -0.4% | 6 |
| File inspection and hashing | 49.86 | 45.78 | -6.6% | 7 |
| Remote list | 4.09 | 3.96 | -4.5% | 9 |
| ZIP build | 0.55 | 0.50 | -6.3% | 7 |
| PATCH | 77.40 | 77.40 | +7.2% | 3 |
| Server write | 76.95 | 76.51 | +8.0% | 3 |
| Commit | 76.26 | 75.36 | +7.9% | 3 |
| Longest file sync | 63.33 | 62.75 | +3.3% | 5 |
| Local index | 1.81 | 1.84 | +3.7% | 5 |
| Wall less PATCH | 71.33 | 66.07 | -4.9% | 7 |
| Wall less longest sync | 75.76 | 83.84 | +2.0% | 5 |

Excluded 11 pairs with a detected compiler. Spearman correlations of the change in wall time with changes in PATCH, the longest file sync and file inspection were 0.59, 0.50 and 0.81.

For these instrumented pairs the median difference was +3.65 ms
end to end, +6.00 ms in PATCH and −3.15 ms in file inspection and
hashing. The server write timer covers almost the entire PATCH. Changes
in the longest file sync and PATCH had a rank correlation of 0.66.
The timer outside PATCH improved by 4.9%. The ordinary disk write path
still performs the same required syncs.

This second series places the repeated increase inside publication.
It also shows variation in local file reads. It does not reproduce the
magnitude of the +14.7% result with plain binaries. The groups ran at
different times on a shared USB disk. Neither the earlier +8.1% nor the
new +14.7% is a stable estimate of a code penalty. The exact cause of
the plain-binary difference is unresolved. Next, trace the four individual
syncs and scheduling delays on a dedicated device. Do not remove a sync
to improve this number.

The code checks passed on GitHub, including the Linux race check. Local
`make bench` passed the 100,000-file baseline and 500 edits, the mixed
workload and server benchmarks. Unrelated compilers ran during part of
the server benchmarks. Use them as a completion check only.

### Real BOS source import

One [TestCloud run](../bench/results/continuity-bos.json) used a public
`is` ZIP in the designated unversioned test bucket. The source was
already present in the same bucket, outside both managed roots. The copy
route received its bytes from the test process. The link route fetched
them from BOS. Both exported identical archives and passed deep checks.
The original was unchanged. The harness removed eight objects and
confirmed the run prefix was empty. No multipart uploads were involved.
The test used the first implementation at `e239e5b` with the experimental
SDK present in the local build. It exercised the server's tree API
directly. The later checkpoint changes did not change the link path.

| Operation | GET | PUT | LIST walks | Body read B | Body written B | Wall ms |
|---|---:|---:|---:|---:|---:|---:|
| Stage original once | 0 | 1 | 0 | 0 | 16,430 | 190 |
| Publish copy | 1 | 5 | 1 | 0 | 17,748 | 628 |
| Link existing ZIP | 2 | 4 | 1 | 16,430 | 1,472 | 612 |
| Export copy | 4 | 0 | 0 | 17,436 | 0 | 931 |
| Export link | 4 | 0 | 0 | 17,816 | 0 | 423 |
| Check copy | 5 | 0 | 1 | 17,674 | 0 | 531 |
| Check link | 6 | 0 | 1 | 18,117 | 0 | 544 |

These are store calls, including GET misses. Body counts exclude list
responses, transport overhead, the initial provider probe and cleanup.
Linking reduced bytes written at publication by 91.7%. It shifted the
archive transfer to a GET. Use these single, fixed-order observations
for functional and request accounting only. Other local builds were
active. S3 writes were outside the authorized scope. No production
bucket, application data or active deployment was used.

### Reproduction

The local disk tests used macOS 26.5.1, Apple M1 (8 cores), 16 GiB
memory, APFS on a USB SSD, Go 1.27.0, GOMAXPROCS=8 and HTTP on loopback.
The OS file cache could be warm. This shared machine also ran unrelated
tasks. Do not infer production latencies from these observations.

Use an external private scratch directory `D` and clean checkouts.
Set `BASE` to `2ef1266` and `OLD` to `edca02a`. Use the merged
checkout for the candidate and the dependencies in `bench/requirements.txt`.
Keep benchmark runs separate from builds. Remove a case's temporary
files after collecting each result.

```sh
umask 077
export GOMAXPROCS=8 TMPDIR="$D"
make -C "$BASE" build OUT="$D/base"
make build OUT="$D/hard"
python3 bench/journey_sources.py "$D/sources" > "$D/sources.jsonl"
python3 bench/profile_verify.py build "$OLD" "$D/profiles/old/bin"
python3 bench/profile_verify.py build "$BASE" "$D/profiles/main/bin"
python3 bench/profile_verify.py build "$PWD" "$D/profiles/hard/bin"
python3 bench/profile_verify.py run "$D/sources/icons" "$D/profiles" --tools old main --runs 12
python3 bench/profile_verify.py run "$D/sources/icons" "$D/profiles" --tools main hard --runs 12
python3 bench/continuity.py "$D" "$D/base/bin" "$D/hard/bin"
for src in icons json image is; do
  python3 bench/profile_verify.py run "$D/sources/$src" "$D" --plain --tools base hard --runs 12
done
go test -count=1 -v -run 'Test(AutomaticBackup|Source|Salvage|RecoveryCost)' ./cmd/packfsd ./internal/tree
```

The archive generator in the local comparison fixes the ZIP timestamp.
The one BOS check used an earlier ZIP with the same files and a different
timestamp. To repeat only on a designated unversioned bucket, use
the existing TestCloud environment for one provider. Set
`PACKFS_TEST_SOURCE_ZIP` to the absolute path of the public test ZIP.
Run `go test -count=1 -v -run '^TestCloud$' ./server`. Check its cleanup
result. The test creates the external source under the same random run
prefix. It never needs a production key.

The raw files include hashes and run labels. External orchestration added
the compiler flags, attempt and group numbers. The discarded overlap
experiment used an isolated copy of the baseline SDK. Its timings are
retained for review. The commands above reproduce the comparisons of
the shipped versions. The initial harness smoke test used an intermediate
build and did not enter any comparison.

## Metadata loss, content checks and differential recovery

**2026-12-31.** [PR 27](https://github.com/wolvever/packfs/pull/27) compares
`edca02a` with `1de3d92` in the two timed series. The local candidate
build `3057e4e` has the same Git tree `c25abf775a1cd5e836fc8afb4b680cf6daabae29`. Both clean builds
embed their own commit. The [raw runs](../bench/results/recovery-journeys.jsonl)
include the SHA-256 of each CLI and server. The six [source trees](../bench/results/journey-sources.jsonl) match the previous run
byte for byte. Only public regular files were used. No fixture code ran.

The final change `a993b3a` distinguishes an absent disk prefix from
a child that disappears during a scan. It fails closed on an incomplete
listing. We rebuilt from the identical local tree at `74f0983`, repeated
the request counters and ran a separate confirmation pair on each tree.
Only the final build supplies the candidate request counters below. Its timings
are separate from the two earlier series.

All 38 pairs passed the functional checks. The `six` series has 18 pairs,
`repeat` has 13 and `final` has 7. One repeat pair and one final pair
overlapped with compilation. They count only toward correctness.

### What changed in a failure

Each [journey](../bench/journeys.py) takes a full metadata backup at A,
publishes a same-size edit at B and a disjoint edit at C, then restores A
as D. These are scripted transactions. A second full backup at D provides
the reference set of metadata. The differential at D must omit all of A's
immutable records and reconstruct every member of the reference exactly
when combined with A and the new head.

| Isolated incident | Baseline | Candidate |
|---|---|---|
| Only data objects remain. PUT a file with base 0. | HTTP 200, new head created | HTTP 500 with `MetadataUnavailable`, surviving objects unchanged |
| Pull with deletion against the same damage | Local-only file preserved | Local-only file preserved |
| Restore metadata from a full ZIP | Passed | Passed |
| Restore from a full ZIP plus one differential | Unsupported | All four revision IDs, paths and content hashes match |
| Replace the object unique to C with zeros of the same length | Presence check cannot establish integrity | Default check passes. Explicit content check identifies C. Returning the original bytes makes it pass. |

[Additional tests](../internal/tree/lost_root_test.go) cover a surviving
plan, page, history block, GC record, unknown object and retry from a
cached plan. The server reserves the empty head before staging. An older
writer can leave a plan with no head. Preserve such a root for inspection.
No algorithm here can distinguish a completely deleted prefix from an
unused one. A rollback to a valid older head also needs independent
evidence. See [recovery steps](user-manual.md#recover-a-root).

### Request and storage costs

[Request counters](../bench/results/recovery-cost.csv) measure one
4,096-byte file and one edit on the same deterministic in-memory store.
The tuples give GET / PUT / LIST calls, including misses. Body sizes
exclude protocol and list overhead. Cache means a 1 MiB server cache.
The initial file was read before the edit. These are store calls.
This test sent no requests to S3 or BOS.

| Operation | Cache | Baseline | Candidate |
|---|---|---|---|
| First direct write | On | 2 / 5 / 1 | 2 / 5 / 1 |
| Direct edit | On | 1 / 4 / 0 | 1 / 4 / 0 |
| Read after edit | On | 2 / 0 / 0 | 2 / 0 / 0 |
| First ticket upload | On | 3 / 6 / 1 | 2 / 6 / 1 |
| Ticket edit | On | 2 / 5 / 0 | 2 / 5 / 0 |
| Ticket edit | Off | 6 / 5 / 0 | 7 / 5 / 0 |
| Metadata check after edit | On | 6 / 0 / 1 | 6 / 0 / 1 |

Across the 24 matched steps, PUT, LIST and net object counts were
unchanged. No per-revision marker or shadow copy is stored. Serialized
sizes can vary slightly with timestamps and compression. The simulator
previously read back the first reservation for its storage condition.
Moving it to Begin saves that read here. A backend that returns the
condition on PUT need not show this saving. Without a cached base view,
an edit with a ticket can require one extra head GET before staging.
This also applies to uploads with no explicit base. Final publication
still checks the current head. The direct write path needs no such read.

In a [retention test](../internal/tree/backup_delta_test.go), the full
base covered 37 publications. Six further writes left 38 retained.
At the same head, a new full ZIP took 154 GETs and 43,074 bytes. The
differential took 26 GETs and 14,267 bytes. Both list the root. Reading
unchanged metadata from the verified local base saved 83% of GETs and
67% of the additional backup bytes. Expired base views stayed absent
after recovery. Missing, damaged or mismatched archives failed before
writes. A newer head prevented replay of an older backup.

### Time and bytes by repository

Use a full backup and the selected differential together. Preserve the
corresponding payloads separately. The saved fraction compares only the
new backup at D with a new full ZIP at D. It excludes the base already
held at A and does not reduce live storage. Each timing below is in ms.
The candidate makes a full backup before the differential and restores
each to a separate copy. The content check runs after the historical
payload has been repaired. The filesystem cache can be warm. Treat these
fixed-order maintenance costs as observations.

| Source | Full ZIP B | Differential B | Saved | Full ms | Differential ms | Full restore ms | Pair restore ms | Check ms | Content check ms |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| is | 6,934 | 5,167 | 25.5% | 41.6 | 35.9 | 285.8 | 283.0 | 9.5 | 9.4 |
| json | 9,280 | 6,090 | 34.4% | 39.8 | 33.4 | 314.4 | 333.6 | 9.0 | 18.9 |
| Click | 50,698 | 34,607 | 31.7% | 47.0 | 36.2 | 255.1 | 228.7 | 11.2 | 18.4 |
| Simple Icons | 290,630 | 64,071 | 78.0% | 65.3 | 43.2 | 425.5 | 304.2 | 22.7 | 55.1 |
| client-go | 207,004 | 34,577 | 83.3% | 61.0 | 47.1 | 461.4 | 400.0 | 18.6 | 82.3 |
| image | 23,061 | 15,925 | 30.9% | 34.8 | 32.3 | 256.1 | 229.9 | 10.7 | 13.3 |

### Matched application operations

Baseline / candidate medians use three pairs per repository. Times include
CLI startup. Stored bytes count object bodies after D in the live store,
excluding the disk lock and external backups. Object counts match in every
pair. Each build uses new stores, two new servers, new client indexes and
new destinations. A separate verifier compares all four historical
exports to the expected paths and SHA-256 digests outside the timers.

| Source | First upload | Checkout | No change | Verified edit | Disjoint edit | Pull | Stored bytes | Objects |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| is | 110.9 / 159.4 | 9.7 / 10.1 | 7.8 / 8.8 | 107.5 / 90.2 | 175.5 / 143.9 | 9.1 / 8.6 | 37,239 / 37,237 | 14 |
| json | 504.1 / 369.4 | 22.8 / 17.1 | 7.7 / 9.5 | 423.4 / 305.4 | 215.0 / 149.6 | 10.9 / 11.5 | 627,804 / 627,806 | 19 |
| Click | 223.6 / 238.3 | 25.5 / 27.8 | 9.3 / 9.3 | 100.5 / 114.5 | 143.4 / 140.4 | 11.0 / 11.5 | 737,850 / 737,847 | 15 |
| Simple Icons | 384.3 / 471.8 | 204.0 / 344.6 | 17.3 / 16.4 | 137.2 / 158.2 | 153.7 / 203.4 | 21.8 / 21.9 | 3,093,483 / 3,093,477 | 15 |
| client-go | 611.2 / 589.3 | 640.3 / 525.4 | 20.9 / 20.9 | 277.3 / 303.8 | 134.8 / 157.1 | 24.2 / 26.5 | 4,962,719 / 4,962,717 | 19 |
| image | 262.6 / 224.2 | 15.9 / 16.9 | 8.7 / 8.7 | 132.7 / 137.9 | 146.2 / 129.8 | 9.6 / 10.2 | 2,402,718 / 2,402,722 | 15 |

The next table gives the median of candidate / baseline minus one within
each pair. It weights each tree equally. It does not pool raw latencies
across different operations. A win means the candidate took less time.

| Operation | Pairs | Median paired change | Candidate wins |
|---|---:|---:|---:|
| upload | 18 | +1.9% | 9 |
| checkout | 18 | +8.6% | 4 |
| unchanged | 18 | +1.6% | 7 |
| verified | 18 | -3.7% | 11 |
| disjoint | 18 | +0.2% | 9 |
| pull | 18 | +0.8% | 9 |
| rollback | 18 | -0.6% | 10 |
| export | 18 | +3.4% | 6 |
| backup | 18 | +9.8% | 8 |
| repair | 18 | -6.8% | 11 |
| check | 18 | -2.8% | 10 |

### Investigation of timing changes

The six-tree series included long stalls. For instance, three baseline
uploads of the same C++ subtree took 347, 504 and 4,989 ms. All remain in
the data. The 18 pairs showed +8.6% for checkout and +9.8% for a full
backup. Simple Icons had three slower first uploads. We repeated its
entire journey in a separate series of 12 more pairs with alternating
order. The four numbers in each timing cell are minimum / median /
nearest-rank p95 / maximum, in ms. With 12 samples the p95 equals the
maximum. This series cannot establish tail latency for production.

| Operation | Baseline | Candidate | Paired change | Wins |
|---|---:|---:|---:|---:|
| upload | 344.0 / 384.4 / 410.1 / 410.1 | 308.7 / 372.6 / 1,911.9 / 1,911.9 | -3.8% | 8 |
| checkout | 197.2 / 212.2 / 478.9 / 478.9 | 152.3 / 203.7 / 389.4 / 389.4 | -9.3% | 8 |
| unchanged | 15.8 / 16.8 / 18.6 / 18.6 | 16.1 / 16.9 / 19.8 / 19.8 | +2.3% | 4 |
| verified | 98.5 / 141.6 / 1,768.8 / 1,768.8 | 119.5 / 155.0 / 186.8 / 186.8 | +8.1% | 3 |
| disjoint | 121.8 / 144.7 / 1,406.5 / 1,406.5 | 109.3 / 152.2 / 1,833.8 / 1,833.8 | -3.2% | 6 |
| pull | 19.9 / 21.3 / 23.9 / 23.9 | 20.5 / 20.9 / 22.4 / 22.4 | -2.9% | 8 |
| rollback | 57.5 / 66.7 / 105.2 / 105.2 | 47.2 / 64.2 / 136.2 / 136.2 | -7.3% | 7 |
| export | 15.7 / 19.0 / 32.5 / 32.5 | 15.2 / 15.8 / 20.2 / 20.2 | -9.8% | 9 |
| backup | 48.1 / 60.1 / 157.1 / 157.1 | 44.6 / 53.4 / 64.4 / 64.4 | -3.3% | 7 |
| repair | 288.4 / 364.6 / 565.9 / 565.9 | 278.8 / 376.4 / 942.3 / 942.3 | +0.9% | 6 |
| check | 19.4 / 23.1 / 39.0 / 39.0 | 19.8 / 21.0 / 37.7 / 37.7 | -1.6% | 8 |

The repeat did not reproduce the initial slowdowns for upload, checkout
or a full backup. It did show **+8.1% for a verified edit** with only
three candidate wins. The six-tree result for this operation was −3.7%.
In a separate untimed replay of the Simple Icons edit, a loopback HTTP
observer saw the same GET of `/api/v2/files` and one 23,412-byte PATCH
to `/api/v2/files/content` on all three builds. Both responses were 200.
This [small ZIP edit](../sdk/sync.go) bypasses the ticket preflight and
uses an existing head. No additional HTTP round trip explains the
difference. The cause remains open. Recheck client file hashing and
disk sync time separately on a dedicated machine before attributing
this to a code change.

### Final build confirmation

The final build restored the complete history, detected corruption at C
and preserved the same object count as the baseline for every input.
These are individual observations from the final pairs without a detected
build. Use them to confirm the code path. A single run per repository
cannot establish a performance change.

| Source | Stored objects | Full ZIP B | Differential B | Verify contents ms |
|---|---:|---:|---:|---:|
| is | 14 | 6,936 | 5,170 | 11.6 |
| json | 19 | 8,734 | 6,090 | 23.3 |
| Click | 15 | 50,699 | 34,607 | 22.3 |
| Simple Icons | 15 | 290,712 | 64,079 | 54.5 |
| client-go | 19 | 206,479 | 34,567 | 78.2 |
| image | 15 | 23,058 | 15,921 | 12.4 |

### Compatibility and reproduction

The old server wrote a full ZIP on the is tree. The candidate published
a second revision and used that ZIP as its base. The old binary restored
a new full ZIP. It rejected a differential alone without creating a
head. The candidate restored the pair into a different store. Both
copies passed the new content check. The old reader verified both
revision IDs and file hashes in both stores. A preliminary server
startup timed out before any operation during an unrelated build. The
retry passed. Neither compatibility run contributed timings.

The host used macOS 26.5.1, Apple M1, 16 GiB, APFS on a USB SSD, Go
1.27.0, GOMAXPROCS=8 and loopback HTTP. Use the dependencies in
`bench/requirements.txt`. The machine was shared. The runner waited for
active compilers to finish and sampled processes once a second. It
marked both rows of any overlapping pair with `concurrentBuild` and
repeated it. Process sampling cannot rule out other disk activity. The
raw `series` and `concurrentBuild` labels were added by the external
runner. A first pass on the smallest tree tested the setup only.

From the candidate checkout, set `BASE` to a clean checkout of
`edca02a`. Use an external scratch directory on the test device.

```sh
umask 077
export GOMAXPROCS=8
D=$(mktemp -d)
make -C "$BASE" build OUT="$D/base"
make build OUT="$D/candidate"
python3 bench/journey_sources.py "$D/sources" > "$D/sources.jsonl"
python3 bench/journeys.py "$D" "$D/candidate/bin" --against "$D/base/bin" --repeat 3
I=$(mktemp -d)
python3 bench/journey_sources.py "$I/sources" icons > "$I/sources.jsonl"
python3 bench/journeys.py "$I" "$D/candidate/bin" --against "$D/base/bin" --repeat 12
go test -count=1 -v ./internal/tree -run 'Test(RecoveryCost|DifferentialBackup|CheckContent|RootEvidence|LostHead|BlockPackReadLimit)'
```

For baseline store counters, run only `TestRecoveryCost` at the old
commit with the same [test file](../internal/tree/recovery_cost_test.go)
added via a Go test overlay. No changes to the baseline implementation
are necessary.

## Handing off and recovering a workspace

**2026-12-31.** A developer uploads a project at A. A second server
checks out A and verifies a same-size edit with its original mtime to
publish B. A worker still at A must resolve an overlapping edit. It can
add a disjoint file to make C. The name contains Chinese text, a space,
a plus sign, a percent sign, a hash and an emoji. A standard HTTP client
requests bytes 1–7 of that file at C. A dry run must preserve a local-only
file. A real pull removes it. The team restores A as D and exports C
after the rollback. An independent import of the export must reproduce C
under a new revision ID.

The [source inventory](../bench/results/journey-sources.jsonl) pins
regular files by Git commit, subtree and tree SHA-256. The edits are
scripted. They do not represent upstream commits. The final column is
the sum of per-file zlib level 1 sizes divided by the source size. It
describes the input. It does not measure PackFS storage.

| Source and selected directory | Files | Dirs | Bytes | Median / p95 file bytes | zlib |
|---|---:|---:|---:|---:|---:|
| [sindresorhus/is](https://github.com/sindresorhus/is/tree/ebf76d950e570188d1edb44dffdcb659de12e5ae/source) source/ | 3 | 0 | 85,800 | 6,278 / 79,311 | 22.5% |
| [nlohmann/json](https://github.com/nlohmann/json/tree/e6074a6306c77dae93d00bd6c4ec07d6aae54309/single_include/nlohmann) single_include/nlohmann/ | 4 | 0 | 2,538,211 | 9,311 / 2,046,539 | 25.8% |
| [pallets/click](https://github.com/pallets/click/tree/fb0a8e1a6283e5267478120a6cc0a01909fff3b0/) . | 234 | 41 | 1,675,919 | 1,453 / 27,828 | 36.9% |
| [simple-icons/simple-icons](https://github.com/simple-icons/simple-icons/tree/bdb4f106a53f2468024038146b41b590200caa87/icons) icons/ | 3,480 | 0 | 5,004,497 | 887 / 4,274 | 51.3% |
| [kubernetes/client-go](https://github.com/kubernetes/client-go/tree/1bb406b789ffb5f131e72ac1f1678f03f1031f1f/) . | 2,593 | 485 | 18,551,301 | 3,254 / 16,357 | 25.5% |
| [golang/image](https://github.com/golang/image/tree/eae7e8f60254a10df19f06d97f8ea61e95408f32/testdata) testdata/ | 90 | 0 | 2,154,568 | 9,427 / 125,392 | 96.8% |

### Time to complete each task

Times are medians of three observations in milliseconds. The machine ran
macOS 26.5.1 on an Apple M1 with 16 GiB and APFS on a USB SSD. We used
Go 1.27.0, eight logical CPUs, local disk and loopback HTTP. Each run uses
fresh stores, destinations and client indexes. The filesystem cache can
be warm. CLI times include startup. Server startup, independent hash
checks and staging the incident copy are outside the timers.
[Raw records](../bench/results/journeys.jsonl) include all timed steps,
binary hashes and verification status. A compiler started during the
first series. Runs marked `concurrentBuild` count for correctness only.
All 35 runs passed. We used 18 runs without a detected compiler,
three per tree. The flag comes from an external process monitor. We sampled running processes every two seconds in the first
series and every second in follow-ups. The machine was shared. These
samples describe user operations. They cannot establish a speedup or
tail latency.

The original server at `d803356` returned all 17 bytes on a request for
bytes 1–7. The candidate at `43daa7b` (same tree as local build `ca8ca5d`)
returned 206 and the requested seven bytes. A cache miss still requires
reading and verifying that small file. These are client response bytes.
One setup attempt timed out before its first operation. We increased
the server readiness deadline from 15 to 120 seconds and excluded the
startup probe. No operation timed out in the verified runs.

| Source | First upload | Checkout A | No change | Verified edit | Disjoint edit | Pull C | Restore A | ZIP of C |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| is | 303.7 | 11.4 | 7.8 | 146.3 | 254.8 | 9.1 | 156.6 | 12.0 |
| json | 366.8 | 17.9 | 8.3 | 324.4 | 140.7 | 9.0 | 59.3 | 12.2 |
| Click | 239.2 | 29.0 | 10.9 | 100.0 | 165.1 | 11.6 | 76.5 | 9.6 |
| Simple Icons | 418.5 | 431.3 | 17.3 | 219.6 | 145.6 | 21.0 | 68.4 | 15.8 |
| client-go | 625.8 | 522.7 | 21.9 | 366.4 | 150.7 | 22.4 | 69.4 | 116.8 |
| image | 297.6 | 28.1 | 9.1 | 155.6 | 153.1 | 10.6 | 65.4 | 11.2 |

The two trees with thousands of files took 431–523 ms to check out.
Pulling one new file into the same trees took 21–22 ms. The large C++
header set took only 18 ms to check out but 324 ms to verify and publish
a one-byte edit. Profile file creation and the cost of rewriting large
files separately. The inputs differ in both size and layout.

### What survives metadata loss

The [test](../bench/journeys.py) keeps a replica of only the payloads
under one root. No head, views, pages, history, plans or chunk recipes
are in the replica. A check must fail. A pull with deletion must leave
a local file untouched. An offline pass saves raw objects and accessible
ZIP members by digest. Only after that pass does the test compare them
with the set of unique file digests across A through D. The numerator
counts digest matches. It does not count recovered filenames,
determine which files were deleted or prove which version was published.

| Source | Metadata ZIP bytes | Backup ms | Candidate scan ms | Digest matches | Restore metadata ms | Check ms |
|---|---:|---:|---:|---:|---:|---:|
| is | 6,936 | 133.2 | 5.1 | 5/5 | 1,238.1 | 11.2 |
| json | 9,280 | 43.2 | 18.2 | 4/6 | 350.4 | 11.6 |
| Click | 51,082 | 47.0 | 81.6 | 216/216 | 267.5 | 13.6 |
| Simple Icons | 290,698 | 57.0 | 932.2 | 3,482/3,482 | 385.5 | 24.1 |
| client-go | 207,004 | 56.7 | 863.5 | 2,475/2,477 | 398.1 | 19.6 |
| image | 23,059 | 54.5 | 136.8 | 91/91 | 685.5 | 12.5 |

Count each distinct file once by SHA-256 across all four versions. The
extra coverage runs read sizes from the verified exports. Only these
runs log byte totals and the number of restored block recipes.

| Source | Matched bytes | Distinct bytes | Matched fraction | Recipes restored |
|---|---:|---:|---:|---:|
| is | 165,128 | 165,128 | 100.00% | 0 |
| json | 491,689 | 4,584,767 | 10.72% | 2 |
| Click | 1,880,720 | 1,880,720 | 100.00% | 0 |
| Simple Icons | 5,058,680 | 5,058,680 | 100.00% | 0 |
| client-go | 16,814,816 | 20,111,860 | 83.61% | 2 |
| image | 2,408,622 | 2,408,622 | 100.00% | 0 |

A [second scan](../bench/results/journey-frames.jsonl) used Python
`zstandard` 0.25.0 to decode complete checksummed frames in physical
order. This added one matching file per tree. For json, coverage rose
to 5/6 digests and 2,538,228 bytes (55.36%). For client-go, it rose to
2,476/2,477 digests and 18,463,338 bytes (91.80%). Each still lacked
one version of its largest file. A changed object can omit reused chunks.
These two additional runs measure coverage only.

With a trusted metadata ZIP and matching objects, the test restores
all four revision IDs in order and checks all four exports against
independent path and content hashes. Restoring metadata does not read
all payload bytes. A check can pass for a truncated or replaced payload.
Verify an actual checkout before opening the recovered root to users.

| Incident | Observed behavior |
|---|---|
| Missing head, view, page or history block | Affected reads and writes fail. Collection deletes nothing. Restore fills the missing record and verifies 35 retained file versions. |
| Same-length damage to any of those records | In-place repair refuses to overwrite a conflict. A separate replica with matching payloads and the metadata backup recovers the history. |
| Missing required payload | Restore refuses to write metadata. Returning the object first allows recovery. |
| Same-length substitution or truncation | Reference check passes. The client refuses a partial destination. A verified preview must also fail. |
| All metadata gone | A root can look new. An independent export can recreate one snapshot under a new identity. The old publication order is unknown. |

[Two different histories](../internal/tree/payload_recovery_test.go)
leave the same four payload digests. A ZIP can be imported at a prefix or
kept as a file. One compressed chunk can be repeated twice or three times.
Neither the object timestamps nor successful decoding can establish
the latest published tree. See the
[recovery procedure](user-manual.md#recover-candidate-bytes-without-metadata).

### Reproduce

Use a private scratch directory outside the checkout and the Python
dependencies in `bench/requirements.txt`. No fixture code runs.

```sh
umask 077
D=$(mktemp -d)
make build OUT="$D/build"
python3 bench/journey_sources.py "$D/sources" > "$D/sources.jsonl"
python3 bench/journeys.py "$D" "$D/build/bin" --repeat 3
python3 bench/test_salvage.py
# Optional second scan with the Python zstandard module installed.
F=$(mktemp -d)
python3 bench/journey_sources.py "$F/sources" json client-go > "$F/sources.jsonl"
python3 bench/journeys.py "$F" "$D/build/bin" --zstd
go test -count=1 ./internal/tree ./server -run 'Test(RecoverPublishedProject|PayloadOnlyRecovery|RecoveredRootRequiresPayloadVerification|SmallFileRanges)$'
```

## Cloud writes and recovery

**2026-12-31.** These runs use synthetic inputs on the same Mac as the
disk tests below. The client and server communicate over loopback. The
server uses real object storage. The S3 region was us-west-2. The BOS
region was Beijing. No application source was sent to either provider.

### Conditional writes without a server cache

A conditional write names its expected base. The server can start the
immutable view GET while it reads the current head. Only the head can
confirm that the view is current. On a mismatch, the server cancels the
speculative read and checks the current revision and retry receipts.
A stale base can cost one extra view GET. The successful path still
uses three GETs and four PUTs for a one-file edit. The head update
remains conditional. The disk layout, API and verification rules stay
the same.

Each [pair](../bench/results/bos-cold-edits.jsonl) used two fresh BOS
prefixes and alternated build order. The same test code ran before and
after adding the parallel reads. Each run created a one-byte file and
replaced it four times with explicit bases. A second server checked
the initial and final bytes outside the timers. Each edit sample below
is the median of one run's four writes. The change is the median of
the 12 paired changes. With 12 samples the nearest-rank p95 is the
maximum.

| BOS operation | Before min / median / p95 (ms) | After min / median / p95 (ms) | Paired change | Wins |
| --- | ---: | ---: | ---: | ---: |
| First single file | 371 / 403.5 / 443 | 375 / 411.5 / 492 | +0.37% | 5/12 |
| Conditional overwrite | 289 / 310 / 336 | 242.5 / 263.5 / 288 | −16.02% | 12/12 |

The pilot binaries used the same workload as
`PACKFS_TEST_COLD_EDITS=1`. The short IDs in the local disk and pilot
reports identify development snapshots. The public code commit
`a8cd272` has the same Git tree as local build `8450b77`. To repeat the cold edit
comparison from public commit `a8cd272`, keep the test code on both
sides. For the serial control disable only the speculative
view read in `Tree.open` when `base` is a revision ID. Build each with
`go test -mod=readonly -trimpath -c -o "$binary" ./server` and run
`-test.count=1 -test.v -test.run='^TestCloud$'` with the test bucket
settings below. The later change to cancel a mismatched view earlier
does not affect these matched bases.

### Does the number of other roots affect a first upload?

We used two BOS namespaces under one disposable test prefix. One had
100 existing roots with distinct READMEs. The other was empty. The
[12 pairs](../bench/results/bos-app-count.jsonl) alternated which
namespace went first. Each run used a new logical root, client index
and uncached server. We restored and hashed all 98 files outside the
timer, removed just that new root, and verified that the original
100 heads still matched after all 24 trials.

| Existing roots | First upload min / median / p95 (ms) | GET / PUT / Walk | Client bytes | Median bytes written |
| ---: | ---: | ---: | ---: | ---: |
| 0 | 467 / 733.5 / 1,504 | 2 / 5 / 2 | 810,403 | 816,464 |
| 100 | 464 / 667 / 4,538 | 2 / 5 / 2 | 810,403 | 816,464 |

Store calls and payload stayed constant. The paired median time
change was +1.22%, with five wins for the preloaded namespace. The
two separate medians have a different order. A background build began
during the run. We kept the high samples. The times do not establish
equivalence. These are store interface calls. A Walk can use multiple
LIST requests. Use `PACKFS_TEST_APP_ROOTS=0` and `100` in separate
runs for the same single-target check with a fresh preload each time.

### BOS history and maintenance

[Raw trials](../bench/results/bos-revisions.jsonl) use one synthetic
tree with 1,024 files. The 76-revision run used `a8cd272`. The
500-revision trial used the same tree write path before the final
SDK negotiation change. Each edit was below 64 KiB. The test alternates
paths in steps of 17. It verifies every checkpoint outside the timer.
Run `TestCloud` with `PACKFS_TEST_REVISIONS=75` or `499` and
`PACKFS_TEST_RETRY_EDIT=1`. The first upload counts as one revision.
There were no application-level edit retries.

| Revisions | Edit median / p95 | Cold checkout | Pack GETs | Restore first | List history |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 76 | 182 / 230 ms | 1,037 ms | 36 | 702 ms | 106 ms |
| 500 | 193 / 264 ms | 3,777 ms | 170 | 687 ms | 379 ms |

Each checkout and restore is a single observation. A separate run kept
one extra history slot and called `Tree.Compact` with a 64 MiB budget
after the 75 edits. It spent 1,628 ms repacking 35 small packs and
merging 14 pages. It read 11,702 pack bytes and wrote 10,954. The new
maintenance revision needed two pack GETs and 422 ms for a cold checkout.
The same tree took 36 pack GETs and 1,088 ms before compaction. Fresh
readers verified the compacted, preceding and first revisions. Retained
history still needs the original data. Automatic merging during edits
does not create this extra revision.

### Multipart checks

On BOS, the 8 MiB strict sample with local build `80d4c05` spent 68 ms in
provider completion and 4.32 s in commit. Commit included a full
8 MiB verification read that took 3.66 s. In the earlier sample,
completion took 67 ms and commit took 2.52 s. These are single runs.
Network time varied too much to compare builds.

The separate 64 MiB + 17 byte test checked incomplete completion,
retry, cross-part byte ranges, direct download and the historical ZIP.
The direct download took 9.36 s. Changing the last part copied 64 MiB
inside BOS. Strict verification sent and read back only 17 bytes.
The optional trusted-client CRC32 path sent 17 bytes and read back no
payload. The wrong checksum test failed as expected. The default still
verifies SHA-256.

The S3 test identity could list the assigned prefix. It could not read
bucket versioning or list versions or open uploads. We sent two 5 MiB
parts by signed PUT and aborted the upload without completing an object.
The two PUTs took 5.13 s and 42.21 s. ListParts verified both sizes
and returned NoSuchUpload after the abort. The prefix was empty.
There is no S3 publication or checkout time in this run. On 12 warm
requests per operation, median HEAD and GET for missing keys took
222 and 220 ms. An empty LIST took 223 ms. These measurements include
the network path to us-west-2.

### Experiments we dropped

- Sharing equal digests in a 10,000-entry SDK index cut allocated bytes
  by 6.24%. Across 24 pairs of 15 round trips, time increased by 3.67%
  and the change won seven pairs. Grouping strings in bounded buffers
  cut allocation count by 99.33% but saved only 0.31% of allocated
  bytes and took 3.20% longer across 12 pairs. The cache did not change.
- A local SimStore experiment compared pack GET counts after 499 edits.
  With automatic merges off, a new reader fetched 500 packs. The current
  policy fetched 170. Waiting for a third donor on fragmented pages
  reduced that to 159 and raised pack writes from 132,573 to 134,186
  bytes. On one leaf after six edits the same change left four live
  packs in place of two. We kept the current policy. These are request
  counts from the local model.

## Disk publication and retry buffers

**2026-12-31.** The local baseline is `bf6b64c`. The disk change is
`5e04091`. The SDK change is `3057b8d`. Build `453ccfd` also skips
canceled disk writes before reading the body. The tests use one Apple
M1, 8 cores, 16 GiB RAM, macOS 26.5.1, APFS on a USB SSD, Go 1.27.0
and `GOMAXPROCS=8`. All samples use synthetic data and loopback HTTP.
No S3 or BOS timing is available for this pass.

### Matched SDK operations

Each process ran three iterations. The table compares the baseline
with `3057b8d`. Change is the median of the changes within pairs.
The two time columns are separate medians. A lower time wins.

| Operation | Before | After | Change | Wins | p95 before / after |
| --- | ---: | ---: | ---: | ---: | ---: |
| [First directory](../bench/results/disk-first.jsonl) | 156.33 ms | 135.75 ms | −3.78% | 15/24 | 206.42 / 190.08 ms |
| [One 160 KiB edit](../bench/results/disk-edit.jsonl) | 105.98 ms | 91.90 ms | −13.96% | 10/12 | 118.09 / 109.16 ms |
| [Replace an 8 MiB tree](../bench/results/disk-replace.jsonl) | 450.13 ms | 470.87 ms | +0.26% | 6/12 | 642.52 / 559.66 ms |

The first upload used two HTTP requests and 810,303 payload bytes on
both sides. The edit sent 163,976 bytes. The replacement alternates
two uncompressed ZIPs with 2,048 files each. A second server checks a
file from the last page outside the timer. There is no clear time gain
for this bulk replacement.

Disk writers now sync private metadata files while other writes are in
progress. They still sync each file, expose the first view only after
reservation and compare the head under the lock. Independent writers
share no new state. This leaves the number of writes and the format
unchanged. Overlap depends on the device and concurrent I/O.

A [separate 12-pair comparison](../bench/results/disk-reader.jsonl)
between `5e04091` and `3057b8d` isolates the SDK change. Each PATCH
attempt opens a new reader over the ZIP chunks. This avoids a second
contiguous copy. For the first upload, allocated bytes per operation
fell from 7,043,132 to 6,277,972 (−9.56% paired). Small reader objects
increased the allocation count by 0.25%. Peak RSS fell 1.97% and time
fell 1.64% with seven wins. The main benefit is fewer allocated bytes.

### Final build check

The final build ran in a separate session on the same machine. Both
[the first directory](../bench/results/disk-first-final.jsonl) and
[the longer edit test](../bench/results/disk-edit-long.jsonl) used
12 alternating pairs. The first test ran three iterations per process.
The edit test ran ten because the first three-iteration comparison
showed a 6.63% paired increase in allocated bytes. The longer run did
not reproduce that increase. Both edit runs kept the same transfer size.

| Metric | First upload before / after | Paired change | Edit before / after | Paired change |
| --- | ---: | ---: | ---: | ---: |
| Time | 136.59 / 120.54 ms | −8.60% | 75.47 / 66.46 ms | −11.91% |
| p95 | 161.32 / 142.19 ms | | 84.96 / 75.60 ms | |
| Wins | 11/12 | | 10/12 | |
| Allocated bytes/op | 7,178,528 / 6,477,084 | −12.26% | 3,776,470 / 3,686,674 | −8.32% |
| Allocations/op | 5,363 / 5,374 | +0.44% | 5,292 / 5,306 | +0.13% |
| Process peak RSS | 35.44 / 33.87 MiB | −4.95% | 42.90 / 42.23 MiB | −3.34% |
| Process user CPU | 50.76 / 46.97 ms | −8.55% | 93.77 / 87.33 ms | −1.36% |
| Process system CPU | 189.17 / 168.34 ms | −12.49% | 346.87 / 336.59 ms | −2.26% |

CPU and RSS cover the whole process, including setup and verification.
The client and server run together in these tests. The CPU samples from
a separate 20-edit profile include setup. System calls dominated that
profile. Index encoding and decoding and compression buffers appear
among the main allocation sites. Test those costs independently before
changing the local cache format.

Build each revision with `go test -mod=readonly -trimpath -c -o "$binary" ./server`.
The replacement test was added in `453ccfd`. Use the same
[test source](../server/replace_test.go) in both trees for that comparison.
Run one benchmark per command and keep the raw files separate.

```sh
export GOMAXPROCS=8
python3.11 bench/pairs.py "$before" "$after" BenchmarkFirstDirectory --time 3x --pairs 12 > first.jsonl
python3.11 bench/pairs.py "$before" "$after" BenchmarkNamedUploads/edit160KiB --time 10x --pairs 12 > edit.jsonl
python3.11 bench/pairs.py "$before" "$after" BenchmarkReplaceZIP --time 3x --pairs 12 > replace.jsonl
python3.11 bench/pair_stats.py first.jsonl edit.jsonl replace.jsonl
```

## First directory uploads and strict edits

**2026-12-31.** This pass compares the previous local build `ca1cdde`
with `0ce70a7`. The server benchmark at `d81f07f` uses the same production
code. Both builds ran on one Apple M1 with eight cores and 16 GiB RAM,
macOS 26.5.1, Go 1.27.0, APFS on a USB SSD. These are synthetic disk
measurements. There are no new S3 or BOS timings.

### One mixed ZIP

[BenchmarkFirstDirectory](../server/optimizations_test.go) creates 96
binary files of 8 KiB in 12 directories and one HTML file. Each timed
SDK sync publishes to a new root through a loopback server. A pinned
checkout verifies paths, types, executable bits and SHA-256 outside the timer.
The binaries ran in alternating order for 24 pairs of three uploads
with `GOMAXPROCS=8`. Change is the median of within-pair changes.
[Raw measurements](../bench/results/first-directory.jsonl) include
executable hashes, CPU time, peak RSS and per-operation metrics.

| Metric | Before | After | Paired change | Lower in |
| --- | ---: | ---: | ---: | ---: |
| Median time | 148.14 ms | 140.69 ms | −9.49% | 19/24 |
| HTTP requests per upload | 4 | 2 | −50% | 24/24 |
| Payload bytes | 811,178 | 810,303 | −0.11% | 24/24 |
| Allocations | 5,829 | 5,359 | −8.18% | 24/24 |
| Allocated bytes | 7,423,339 | 7,167,389 | −7.64% | 19/24 |
| Process user CPU | 69 ms | 52 ms | −20.00% | 24/24 |
| Process system CPU | 236 ms | 183 ms | −15.21% | 22/24 |
| Peak RSS | 32.53 MiB | 35.02 MiB | +8.11% | 0/24 |

The p95 fell from 173.06 to 159.77 ms. CPU and RSS cover the entire
test process, including setup and verification. Every baseline sample
used four HTTP requests. Every candidate sample used two. The first
listing advertises archive verification. The SDK can then send the
buffered ZIP in a conditional PATCH. This avoids the ticket, a separate
transfer and a pack readback. The server still checks the archive hash
and each file before publication. A retry can require a contiguous
buffer of up to 1 MiB. See the [transfer rules](design.md#zip-export-and-checkout).

A separate [12-pair control](../bench/results/first-directory-encoder.jsonl)
kept PATCH active on both sides. Only the large-text encoder differed.
It uses Deflate level 6 for UTF-8 members of at least 64 KiB without
a NUL byte. The payload shrank by 875 bytes on this input. Time changed
by −0.02% with six wins. User CPU rose 6.14% and peak RSS rose 1.47%.
The encoder alone does not explain the full peak memory change. Test
a replayable reader over the original buffers before increasing the
PATCH limit.

### CLI and cloud checks

[The CLI run](../bench/results/first-directory-transfers.jsonl) used
`bench/compare_transfers.py` with 12 alternating pairs, one warm-up
pair and a single candidate disk server. Each trial uses a new root,
client cache and destination. The CLI runs with four Go processors.
The 256 files of 4 KiB total exactly 1 MiB. The upload median fell
from 208.49 to 155.51 ms (−21.00% paired, 11 wins). One cached edit
fell from 105.74 to 105.72 ms (−2.17% paired, 8 wins). A cached,
explicit base lets PATCH combine the revision check and the write.
A no-op still checks the live revision. The two-part 8 MiB transfer
changed by −0.83%. This run cannot predict remote transfer latency.

For the Go comparison, build the two server test binaries with
`go test -mod=readonly -trimpath -c -o "$binary" ./server`. In the
baseline checkout use `-overlay "$overlay"` to replace only
`server/optimizations_test.go` and `server/compat_test.go` with their
candidate versions. Use absolute filenames in the overlay. For the
encoder control, replace only `sdk/pack.go` in the candidate with the
baseline file. Use 12 pairs for that control.

```sh
GOMAXPROCS=8 python3 bench/pairs.py "$old" "$new" BenchmarkFirstDirectory \
  --time 3x --pairs 24 > "$scratch/first-directory.jsonl"
python3 bench/pair_stats.py "$scratch/first-directory.jsonl"
python3 bench/compare_transfers.py --before "$old_cli" --after "$new_cli" \
  --server "$new_server" --scratch "$scratch" --pairs 12
```

For a live run, configure [TestCloud](../server/cloud_test.go) with a
designated unversioned test bucket and a new test group per run.
Use one mode at a time. `PACKFS_TEST_APP_ROOTS=0` and
`PACKFS_TEST_APP_ROOTS=100` use the same mixed fixture plus a README.
Before writing, every cloud test mode checks bucket versioning on
[S3](https://docs.aws.amazon.com/AmazonS3/latest/API/API_GetBucketVersioning.html)
or [BOS](https://intl.cloud.baidu.com/zh/doc/BOS/s/flxucacoe-intl).
It stops on a failed check, active versioning or suspended versioning.
Each seed gets a distinct README and root. The test measures the next
upload separately. It checks cold and warm sync, lists files, checks
out the tree, edits the README and exports the initial revision. It then checks every seed revision.
The 100-root case alone sends about 78 MiB for seeding
and makes about 500 object writes before the measured upload. Include reads,
prefix listings, retries, cleanup and transfer charges in the budget.
The meter counts calls to the store interface. Range reads are a subset
of GETs. One walk can issue several LIST requests. The wrapper preserves
the first conditional PUT receipt. Direct transfers bypass the meter.

For separate initial and incremental transfer tests, create two synthetic
trees with `python3 bench/prepare.py app "$scratch/app"`. Set
`PACKFS_TEST_DELTA_DIR` to that directory. This fixture uses 96 generated
JSON files and an HTML page with random-looking identifiers. In a
[disk check](../bench/results/first-directory-delta.jsonl), the edited
ZIP grew from 65,580 to 68,596 bytes (+4.6%). A higher
Deflate level can increase the output size on some text. Both versions
restored the original and edited content correctly.

## ZIP portability and incremental writes

**2026-12-31.** The baseline was [9ac04fd](https://github.com/wolvever/packfs/commit/9ac04fd031b863db0378fc084e5a9c6c10517ab1).
This run used an Apple M1 with 8 cores, 16 GiB of RAM, macOS 26.5.1,
Go 1.27.0 and an APFS volume on a USB SSD. It measures the SDK and a
local HTTP server together. There are no new cloud results.

- ZIP readers that default to a legacy encoding could misread non-ASCII
  names. Raw entries now set the UTF-8 flag. The change applies to SDK
  packs, automatic compaction and exports of existing revisions.
  Encoded names and sizes stay the same. Header bytes and archive hashes
  can change.
- Existing disk roots now write a view and any new history block while
  the last pages are in flight. The write limit stays at four. The first
  publication still reserves the root after saving its pages. A failed
  batch can leave an extra unreferenced view for collection. A regression
  test finishes the view before failing a page, checks both readers,
  retries the write and verifies collection.
- A strict, cached ZIP merge can now use one PATCH for up to 256 KiB
  encoded and 1 MiB decoded. This saves the upload plan, pack readback
  and two HTTP requests for eligible edits above 64 KiB. The server
  uses a temporary file for those edits. The SDK can join up to 256 KiB
  of buffers for retry. Explicit keys and pending captures keep their
  original receipt format. See [transfer rules](design.md).

### One named edit on disk

`BenchmarkNamedUploads/edit160KiB` starts with 1,024 files. It writes
160 KiB of deterministic, poorly compressible data to one path, then
alternates the first byte. The timer covers `SyncChanges` with a pinned
base. It excludes initial publication and local edits. Each process
performs five updates. The [raw pairs](../bench/results/named-edit.jsonl)
alternate the two binaries. Change is the median of within-pair ratios.

| Metric | Baseline median | Candidate median | Paired change | Lower in |
| --- | ---: | ---: | ---: | ---: |
| Wall time | 106.75 ms | 81.74 ms | −24.31% | 23/24 |
| Allocations | 5,870 | 5,560.5 | −5.17% | 24/24 |
| Allocated bytes | 4,085,769 | 4,047,387 | +2.08% | 12/24 |
| Payload bytes | 163,976 | 163,976 | 0% | 0/24 |

The 95th percentile fell from 160.84 to 110.31 ms. Both passes used
the same binaries. The first 12 pairs used a local runner. The second
12 used `bench/pairs.py` and also recorded whole-process CPU and peak RSS.
Median peak RSS for those processes was 41.14 and 41.40 MiB respectively.
There is no consistent reduction in allocated bytes or peak memory.

The benchmark measures both changes together. It does not isolate the
contribution of write scheduling. The server still verifies the ZIP
digest and members before publication. Neither the HTTP limit nor the
on-disk format changed.

To reproduce, build a server test binary in each checkout with
`go test -mod=readonly -trimpath -c -o "$binary" ./server`. In the baseline
checkout, also pass `-overlay "$overlay"` with a JSON `Replace` map from
the absolute baseline path of `server/optimizations_test.go` to the same
file in the candidate checkout. Only the test file needs this overlay.

```sh
python3 bench/pairs.py "$old" "$new" BenchmarkNamedUploads/edit160KiB \
  --time 5x --pairs 24 > "$scratch/named-edit.jsonl"
python3 bench/pair_stats.py "$scratch/named-edit.jsonl"
```

The first full benchmark run stopped after more than ten minutes in
`BenchmarkDirectoryRemove/ClearRoot`. Reopening the same view before
each timed call dominated the run. This case now resets the transaction
from a single open view and checks that clearing it reads no pages.
The timing includes the shallow copy. Do not compare earlier clear times
with this version.

## Transfer and recovery review

**2026-12-30.** The starting point was GitHub main
[6d75a72](https://github.com/wolvever/packfs/pull/23). The release binaries
came from [88b5560](https://github.com/wolvever/packfs/commit/88b556027f156129bda35358326fd568ce4b41bc).
The later changes cover tests, measurements and documentation. The largest
repeatable savings were in single packed reads, receipt decoding on the
writer and memory for directory scans. End-to-end transfers were much
closer. Keep the current Windows defaults and the current compaction policy.
No CLI, API, dependency or metadata version changed.

This section covers local stores and hosted test machines. The **live cloud
runs were blocked**. Results farther down this page describe older builds.
[Raw measurements](../bench/results/) for this review start with `audit-`.
Times are wall times unless marked CPU. A lower value is better.

### Table A — Operation comparison

Each cell is the median in milliseconds across the five directory inputs
on the Mac. For each input we first take the median of repeated calls.
The [release run](../bench/results/audit-six-final.jsonl) and the
[baseline run](../bench/results/audit-six-base.jsonl) each used a new
store and checkout per tool and input. Order rotated by project and
reversed on the second pass. Each cell for one tool on one project has
only one full workflow. The Mac also ran a separate intermediate pass
on `87218dc` during background indexing. Load varied between passes. Use these numbers to size a workflow. Use the matched
tests in Table C to assess the patch.

| Operation | PackFS | LayerFS | Kopia | restic | Rclone | JuiceFS |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| First CLI help | 324.60 | 507.11 | 687.05 | 572.13 | 1,003.09 | 1,225.21 |
| First upload | 262.06 | 164.28 | 709.12 | 1,043.01 | 117.95 | 896.29 |
| No change | 12.68 | NM | 325.89 | 944.01 | 51.20 | 62.18 |
| List | 11.32 | 21.82 | 177.39 | 810.01 | 36.12 | NM |
| List again | 8.71 | 21.02 | 151.67 | 806.89 | 34.88 | NM |
| Full checkout | 94.02 | 124.86 | 5,347.10 | 901.54 | 122.97 | 125.52 |
| Stat | 7.17 | 10.50 | NM | NM | 32.51 | NM |
| Read one file | 7.17 | 10.22 | 157.51 | 789.40 | 32.45 | NM |
| Fork branch | N/A | 86.61 | N/A | N/A | N/A | N/A |
| Edit one file | 121.22 | 141.90 | 337.17 | 942.76 | 50.45 | 61.93 |
| Checkout after edit | 97.92 | 132.41 | 296.03 | 925.32 | 112.94 | 119.99 |
| Diff | 13.38 | 15.79 | 181.67 | 810.16 | N/A | N/A |
| History | 9.93 | 12.39 | 156.78 | 782.62 | N/A | N/A |
| Read old file | 9.11 | 11.54 | 154.82 | 799.88 | N/A | N/A |
| Create directory | 69.66 | 150.38 | N/A | N/A | 32.82 | NM |
| Copy file | 71.93 | 146.03 | N/A | N/A | 33.83 | NM |
| Move file | 72.47 | 143.70 | N/A | N/A | 32.90 | NM |
| Delete file | 61.84 | 154.31 | N/A | N/A | 32.23 | NM |
| Remove directory | 69.80 | 150.75 | N/A | N/A | 32.14 | NM |
| Restore file in place | 62.71 | 137.99 | N/A | N/A | N/A | N/A |

N/A means no equivalent operation in the tested interface. NM
means no measurement. Times include a new CLI process. `--help` measures
first launch of a copied executable, which includes OS checks on macOS.
Store initialization is separate. Each read checks the original bytes.
An edited checkout uses an empty destination. Restoring a file changes the
current revision. The snapshot tools restore into a separate directory.

- PackFS used a local HTTP server, disk objects, default compression and
  verification. LayerFS imported a project and edited a branch. Its fork
  cost is separate. Both can read an earlier version.
- Kopia and restic created encrypted local repositories with their default
  codecs. A small edit triggers a snapshot traversal. An unchanged upload
  can still add snapshot metadata. A snapshot does not implement a
  compare-and-swap on the latest workspace revision.
- Rclone used a local mirror with checksums and four transfers. JuiceFS
  used four threads, `--check-all`, SQLite and a local object directory.
  These mirrors can expose intermediate changes. They have no retained
  revision in this test. Download checks compare path sets and SHA-256
  outside the timer. The CLI's own verification remains in the timer.

On a separate Linux worker we edited a ranked sample of 4,096 Codex
text files. LayerFS received the changed paths and contents. The other
tools scanned the directory. Times are ms for one publication at each
width. The last row is the median of 20 consecutive transactions.
These edits are synthetic. Each restore matched its expected files.

| Changed files | PackFS | LayerFS | Kopia | restic | Rclone | JuiceFS |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 10 | 51.8 | 18.2 | 242.0 | 787.1 | 170.7 | 409.0 |
| 41 (1%) | 47.5 | 35.5 | 250.6 | 887.1 | 177.1 | 463.4 |
| 410 (10%) | 73.9 | 84.2 | 287.7 | 781.3 | 265.4 | 973.2 |
| 2,048 (50%) | 130.0 | 245.8 | 370.5 | 875.1 | 367.0 | 3,447.9 |
| 20 × 128 | 60.8 | 39.5 | 262.8 | 847.1 | 190.5 | 547.4 |

The separate [extended Linux workflow](../bench/results/audit-ops6.jsonl)
used the full Codex directory. History writes replay the three first-parent
changes. Timings below are ms. A one-byte edit follows the Git sequence.
Pull updates an existing checkout. Repository checks, filesystem checks,
prune planning and collection cover different work. On LayerFS this
harness has no adapter. See the first table for its branch operations.

| Codex operation | PackFS | LayerFS | Kopia | restic | Rclone | JuiceFS |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Git change | 98.42 | NM | 339.15 | 1,138.88 | 436.08 | 1,049.85 |
| One-byte edit | 95.23 | NM | 393.60 | 1,096.79 | 438.04 | 1,071.72 |
| Update checkout | 232.72 | NM | NM | NM | 447.57 | 1,068.51 |
| Historical checkout | 711.56 | NM | 981.30 | 1,583.91 | N/A | N/A |
| Write a file | 10.02 | NM | NM | NM | 37.11 | 1.79 |
| Download a file | 5.20 | NM | NM | NM | 36.86 | NM |
| Clear directory | 8.63 | NM | NM | NM | 35.62 | 1.48 |
| Revision lookup | 3.30 | NM | N/A | N/A | N/A | N/A |
| ZIP export | 61.04 | NM | NM | NM | NM | NM |
| Historical ZIP | 60.98 | NM | N/A | N/A | N/A | N/A |
| ZIP import | 706.51 | NM | NM | NM | NM | NM |
| Verify | 240.78 | NM | 473.90 | 879.08 | 455.41 | 135.05 |
| Compact | 47.39 | NM | NM | NM | NM | NM |
| Collect | 103.49 | NM | NM | NM | NM | 129.25 |

### Table B — Storage efficiency

Bytes in regular files after the first write and unchanged calls. This
includes repository metadata and excludes client caches. These figures
measure apparent length, without APFS allocation, replication or provider
billing. The TAR is the same tree in one file.

| Dataset | Logical size | PackFS | LayerFS | Kopia | restic | Rclone | JuiceFS |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| base-go | 280,353 | 135,887 | 485,891 | 339,995 | 156,973 | 280,353 | 4,597,125 |
| durabletask-python | 4,729,032 | 1,871,088 | 2,124,645 | 4,849,118 | 1,765,133 | 4,729,032 | 9,168,756 |
| skill-cli | 4,778,939 | 1,481,473 | 1,698,309 | 4,868,368 | 1,421,684 | 4,778,939 | 9,198,087 |
| toolworker | 21,385,712 | 5,992,162 | 6,356,166 | 21,638,854 | 6,000,088 | 21,385,712 | 25,952,364 |
| codex | 110,627,645 | 28,277,967 | 29,442,184 | 112,709,551 | 29,215,455 | 110,627,645 | 117,742,201 |
| codex-tar | 119,664,640 | 22,613,708 | 29,673,981 | 119,724,666 | 22,350,526 | 119,664,640 | 120,130,052 |
| Codex after one edit | 110,627,664 | 28,312,373 | 29,444,239 | 112,719,626 | 29,224,628 | 110,627,664 | 117,742,220 |
| 4,096 texts after 20 × 128 (Linux) | 9,591,737 | 13,698,207 | 5,234,716 | 20,928,326 | 12,497,278 | 9,591,737 | 15,859,813 |
| TAR after five 64 KiB replacements (Linux) | 119,664,640 | 26,237,453 | NM | 135,647,378 | 25,187,255 | 119,664,640 | 120,925,212 |

[Input records](../bench/results/audit-fixtures.jsonl) include the exact
commits, tree fingerprints, skipped nonfiles and all first-parent steps.
Directories exclude the root. Compressed size sums independent level 1
zlib streams and excludes archive headers. Size percentiles use nearest
rank. These statistics describe the input before each tool packs it.

| Directory | Commit | Files | Dirs | Compressed bytes | Min / median / P95 / max bytes |
| --- | --- | ---: | ---: | ---: | ---: |
| base-go | 4ac1d1d3 | 100 | 27 | 111,767 | 58 / 1,894 / 6,686 / 31,658 |
| durabletask-python | cdd67979 | 421 | 69 | 1,719,457 | 0 / 3,952 / 36,744 / 320,161 |
| skill-cli | 7785141b | 452 | 45 | 1,353,882 | 22 / 4,313 / 19,802 / 1,412,675 |
| toolworker | 2d0c906b | 1,061 | 147 | 6,258,373 | 0 / 5,986 / 77,005 / 501,988 |
| codex | 8b95df2a | 10,693 | 1,112 | 29,435,710 | 0 / 2,991 / 39,369 / 1,774,869 |

[Optional reuse](../bench/results/audit-final-additional.txt) ran four
rotations of three 8 MiB files. Two were equal. The third differed in
its last byte. With default settings the client sent 24 MiB and the
store held 25,180,254 bytes. File reuse sent 16 MiB. Enabling both
forms of reuse sent 16 MiB and stored about 8,870,246 bytes. For
[five synthetic edits](../bench/results/audit-batches.jsonl) to the TAR,
chunk transfer cut uploaded bytes from 598,323,200 to 1,475,191 but
increased retained bytes from 26,237,458 to 28,639,705. Both pulled
1,905,493 bytes. This round-five control explains why reuse stays
optional. The bulk comparison used defaults.

[Additional fixture statistics](../bench/results/audit-other-fixtures.jsonl)
give the same file-size distribution and compression measure for React,
Go and the two ends of the long trace. The final Arch snapshot had
40,969 directories inferred from file paths. The replay retained
52,255 directory rows because removing the last file can leave an empty
directory. The tip check covers the complete regular file set, bytes,
executable flags and stored row counts. It does not require the namespace
to contain only directories inferred by Git.

**Fragmentation and retention.** The following [controlled run](../bench/results/audit-final-layout.jsonl)
switched the existing automatic policy off and on in the same source.
It used a memory store, 500 ZIP patches, eight retained revisions and
two collection passes. Each row shows off → on. GET counts cover payload
reads for a cold checkout. Stored bytes include whole immutable packs.

| Writer and edits | Cold GETs | Payload before collection | Retained payload | Retained metadata |
|---|---:|---:|---:|---:|
| One writer | 500 → 168 | 128,000 → 197,720 | 128,000 → 113,752 | 262,438 → 224,353 |
| Four rotating caches | 500 → 172 | 128,000 → 196,880 | 128,000 → 112,912 | 262,769 → 225,913 |
| Restart each edit | 500 → 500 | 128,000 → 128,000 | 128,000 → 128,000 | 261,716 → 261,756 |
| One path | 1 → 1 | 128,000 → 128,000 | 2,048 → 2,048 | 5,868 → 5,866 |
| Three files per edit | 500 → 168 | 362,000 → 571,160 | 362,000 → 333,688 | 166,538 → 150,583 |
| 128 directories | 500 → 168 | 133,000 → 206,040 | 133,000 → 118,792 | 157,508 → 138,419 |

For a warm writer adding distinct files, both settings used 502 reads and
2,001 writes during publication. The client sent 128,000 bytes in either
case. The existing policy spent 54.5% more payload space before collection,
then used 11.1% less after collection. It removed 83,968 payload bytes
from the on case. Retained bytes include data for old views and slack in
partly used packs. Manual compaction wrote another 109,022 bytes and brought
the current checkout to one payload read. It did not release the retained
history. The two settings measure **policy cost**, not savings from the new
binary. A fresh cache per edit lost the benefit. No new cross-page search,
background rewrite or extra publication was justified.

### Table C — PackFS optimization history

These are [12 or 24 alternating pairs](../bench/results/audit-paired.jsonl)
per benchmark on one Linux worker. Times are medians. Change is the median
of the within-pair ratios minus one. Wins count pairs with a smaller
candidate value. At 12 samples the nearest-rank P95 equals the maximum.
All runs used four Go processors.

| Operation | Baseline | Candidate | Change | Optimization | Trade-off |
|---|---:|---:|---:|---|---|
| Edit with 512 receipts | 116.68 µs | 92.18 µs | −21.08%, 12/12 | Cache validated published head | One digest on writer |
| Read one cached Deflate member | 8.86 µs | 0.53 µs | −94.02%, 12/12 | Reuse decoder | Idle decoder can stay pooled |
| Inventory 4,096 files | 4.142 ms | 3.277 ms | −20.13%, 11/12 | Size final slice once | Hold overflow batches until merge |
| Inventory with previous index | 3.855 ms | 3.608 ms | −5.47%, 11/12 | Fill reserved space first | Directory layout affects sizing |
| Hash 8 MiB in two parts | 9.622 ms | 9.588 ms | −0.35%, 12/12 | Reuse buffer and part hash | Still reads every byte |
| First sync, 512 files | 7.494 ms | 7.543 ms | +0.68%, 9/24 | Full SDK and HTTP path | Disk latency dominates some trials |
| Unchanged sync, 512 files | 0.985 ms | 0.943 ms | −2.86%, 22/24 | Same scan change | No clear wall time win |
| Just-published ZIP member, writer | 1 payload GET | 0 | −1 GET | Use verified resident bytes | Cold reader still needs storage |

The [paired statistics](../bench/results/audit-times.csv) give minimum,
median, P95, maximum, wins and sample counts. [pair_stats.py](../bench/pair_stats.py)
recomputes them from each named JSONL file. It rejects missing or
duplicate members. `audit-cli` and `audit-repeat` are earlier builds on
separate workers. They showed a real no-change regression on Codex,
+5.66% in 12 pairs, then +9.46% in 24 pairs with only one win. The
sixth round addressed it. [A first retest](../bench/results/audit-cached.jsonl)
gave −2.22% in 12 pairs. The [release CLI](../bench/results/audit-cli6.jsonl)
had the following results on another Linux machine. We did not pool times.

| Codex command | Pairs | Baseline median / P95 ms | Release median / P95 ms | Paired change | Wins |
|---|---:|---:|---:|---:|---:|
| First upload | 24 | 629.42 / 642.36 | 622.15 / 636.07 | −0.58% | 20 |
| Unchanged | 24 | 34.37 / 35.18 | 33.25 / 35.57 | −2.39% | 15 |
| Full checkout | 24 | 323.08 / 360.87 | 321.87 / 331.09 | −0.05% | 13 |
| One edit | 24 | 11.66 / 12.57 | 11.83 / 12.66 | +1.45% | 10 |

[Repeat sync after download](../bench/results/audit-warm6.jsonl) took
35.78 → 34.66 ms, then 34.62 → 32.86 ms. Indexed sync took 33.84 →
32.61 ms and forced verification 102.00 → 99.33 ms. The base-go read
and checkout increases of 11.15% and 6.55% became +1.32% and −1.41%.
The earlier TAR no-change increase of 5.36% became −2.94%. TAR checkout
still took 1.51% longer. A warm 512-revision history list showed +5.45%
with eight iterations. The [longer repeat](../bench/results/audit-metadata.jsonl)
with 2,048 iterations per process gave +3.17% and only 3/24 wins.
This remains a small risk. Median differences and paired ratios can
diverge for short operations. No run was removed for slowness.

[Upload instrumentation](../bench/results/audit-upload.jsonl) put
Codex pack construction at 468 ms and commit at 279 ms out of 873 ms
on the release worker. On the TAR, block processing took 461 ms out of
814 ms. Both first uploads changed by about +0.4% across 12 pairs.
Timers overlap. The separate [24-pair client check](../bench/results/audit-additional.jsonl)
against a common release server measured ZIP export −2.08%, ZIP merge
+1.26%, replace +0.74%, multipart upload −2.07% and blob read −1.21%.
The [SDK pull](../bench/results/audit-paired.jsonl) after 20 edits of
128 files each changed by +0.52% with 2,211,300 bytes in both builds.
A single batch with simulated delay took 669 ms in both builds.

#### Six rounds and decisions

1. **Separate checkout stages.** File creation could explain slow Windows
   pulls. Added counters and assertions in [profile_checkout.py](../bench/profile_checkout.py).
   The 1,024-file trials below found large variance even with the same
   transport. Kept the scheduler and checked CPU and heap profiles next.
2. **Reuse receipts.** The next writer used to decode the head it just
   wrote. `Tree.commit` now caches a validated copy after a successful
   conditional write. `loadHead` always fetches the authoritative object
   and matches all bytes by digest. Invalid UTF-8 still takes the JSON path.
   `TestPublishedHeadCache` checks cold and competing writers. On the M1,
   [2,048 edits per sample](../bench/results/audit-head-repeat.jsonl) took
   93.18 → 66.62 µs per edit, 12/12 wins. Allocations fell from 220 to 169.
   With [5 ms synthetic latency](../bench/results/audit-head.jsonl) the
   paired change was only −0.38%. Requests stayed at 1 GET and 4.031 PUTs
   per edit. The next target was local allocation.
3. **Cut small-file allocation.** A heap profile attributed 96.2% of
   sampled allocated bytes in the packed read probe to `flate.NewReader`.
   `Tx.inflate` now uses the existing `codec.OpenFlate` pool. Size and
   digest checks still apply. The [M1 repeat](../bench/results/audit-packed.jsonl)
   measured 4.70 → 0.52 µs and 44,841 → 168 B/op. In `sdk/scan.go`
   parallel workers retain overflow batches until the count is known.
   [Isolated scan tests](../bench/results/audit-scan.jsonl) and the final
   inventory test check both cold hashing and reuse with a distinct test
   digest. The file and directory limits include pending batches. Next
   checked the cost of retrieving verified bytes again.
4. **Avoid repeated pack reads and part buffers.** `TestPublishedPackRead`
   first observed an extra GET. `cachedRange` now serves the writer's
   verified ZIP bytes. A combined pack uses the normal whole-object cache.
   It cannot become a donor for another edit. Both ZIP and framed exports
   check against a cold read. Separately, `inspectRegular` reuses a 32 KiB
   buffer and resets the part hash. `TestMultipartScanLength` covers short
   and long files. The saving is memory. The default transfer policy is
   unchanged. The next risk was partial metadata loss.
5. **Reject impossible empty roots.** A damaged receipt list could look
   like an interrupted first publication. `TestEmptyReservation` reproduced
   this on the previous code. Ordinary publication now clears the reservation
   marker. Collection and repair use distinct opaque epochs. The reader
   rejects invalid empty heads before uploading data. Repeated the release
   tests, cache-loss checks, shared-store tests and tool comparisons.
   `BenchmarkNamedDeletes` also failed on main after its source fell out of
   the 512-revision window. Both builds now copy the last complete revision
   in setup. The timer covers the same 250 deletions.
6. **Fix the repeat-scan regression.** A 4,096-file inventory benchmark
   had only eight directories. Codex had 1,112. The cached file count
   excluded them. Merging overflow into a full slice forced another
   allocation. `inspectSized` now uses the previous listing as a capacity
   hint, capped at twice the local stamp count plus the root. It cannot
   skip a file. `TestMixedCheckout` verifies a same-size edit with zero,
   exact and oversized hints. Repeated the CLI, SDK, HTTP and peer runs.

#### Windows cold checkout

Fresh destination and independent server cache per trial. Three runs
used separate Windows Server 2025 workers. Each measured 12 trials for
each combination of 2, 4 and 8 workers, two directory layouts and three
modes. The order of modes and workers changed between trials. Checks
reject a mislabeled path. The four-worker examples below show wall
medians in ms. Each run has its own columns.

| Layout | First ZIP | First stream | First grouped | Repeat ZIP | Repeat stream | Repeat grouped |
|---|---:|---:|---:|---:|---:|---:|
| One directory | 668.3 | 379.7 | 620.9 | 878.1 | 882.9 | 412.3 |
| 64 directories | 829.9 | 494.1 | 294.8 | 296.7 | 336.7 | 215.1 |

The [release run](../bench/results/audit-windows-release.jsonl) also
measured 216 pulls. Four-worker ZIP, independent and grouped medians
were 666, 940 and 440 ms in one directory and 565, 450 and 235 ms
across 64 directories. The spread group had nine paired wins, but its
slowest pull took 4.12 s. The first two runs above show why choosing
the fastest median on a single worker is unreliable.

On the second run, grouping beat ZIP in 9/12 spread trials and 8/12 wide
trials. With eight workers on one directory it won only 5/12. On the
spread layout, four independent workers spent a summed 769 ms creating
files, 210 ms writing, 12 ms in stat and 150 ms closing. Inventory took
4.5 ms, frame decode 4.6 ms, rename 0.8 ms and index persistence 2.7 ms.
Worker counters overlap. The stream includes network and local work.
Small head, view and resolution times can round to zero. The
[first](../bench/results/audit-windows.jsonl) and
[repeat](../bench/results/audit-windows-final.jsonl) records include the
other counts, metadata pages, ZIP fetch and apply times. OS security,
per-file verification and atomic rename of a new destination stayed on.

### Table D — Real cloud comparison

| Operation | S3 before | S3 after | BOS before | BOS after |
|---|---|---|---|---|
| First upload and empty checkout | Blocked | Blocked | Blocked | Blocked |
| Repeat, unchanged, edit and pull | Blocked | Blocked | Blocked | Blocked |
| 76, 500 and longer histories | Blocked | Blocked | Blocked | Blocked |
| Single PUT, multipart, part copy and completion | Blocked | Blocked | Blocked | Blocked |
| Signed GET, range and ZIP | Blocked | Blocked | Blocked | Blocked |
| Automatic and manual compaction, restore | Blocked | Blocked | Blocked | Blocked |

No designated buckets, authorized keys or spend limit were available.
No provider requests, uploads, prefixes or charges arose from this review.
Regions, WAN latency, checksum time, retries and billed bandwidth are
unknown. [TestCloud](../server/cloud_test.go) reads `PACKFS_TEST_STORE`,
`PACKFS_BUCKET`, `PACKFS_ACCESS_KEY`, `PACKFS_SECRET_KEY`, and
`PACKFS_REGION` for S3 or `PACKFS_ENDPOINT` for BOS. The optional
`PACKFS_TEST_GROUP` is 32 hex digits. Each test adds a unique suffix.
Before a live run, price the actual region, storage class, version retention
and transfer route. One 10 GiB file at 64 MiB per part already needs
160 part transfers plus creation and completion. Budget for verification,
client downloads, cleanup and retries too.

Source and local contract tests for [blob.go](../internal/tree/blob.go)
show that strict verification reads the full new object. A validated
prefix can reduce that read to the suffix. The existing opt-in provider
checksum path can skip the read after confirming size and CRC32. The
strict path still checks digests. No live provider behavior was inferred
from a local store.

### Table E — Revision scaling

[Arch Linux community](https://github.com/archlinux/svntogit-community/commit/a86f4546a2ce4548d90490614f5dbdc50f7339fb)
supplied 200,000 distinct first-parent changes after the seed. The trace
starts at `71e5b15` with 25,344 files. The harness compares a merge
with its first parent. This trace contains no merges. Synthetic edits
elsewhere in this report are separate.

| Revisions | Head bytes | View bytes | Metadata bytes | Pack count | Pages | Publish ms | Restore ms |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 20 | 2,134 | 4,258 | 1,561,202 | 25 | 123 | 1.185 / 1.421 | 113.60 |
| 100 | 2,135 | 4,942 | 2,516,503 | 105 | 136 | 0.869 / 1.363 | 116.14 |
| 500 | 2,137 | 10,542 | 8,001,712 | 335 | 289 | 1.140 / 1.676 | 125.81 |
| 1,000 | 2,189 | 11,207 | 16,273,594 | 816 | 303 | 1.236 / 1.401 | 126.62 |
| 10,000 | 2,189 | 36,378 | 33,115,825 | 3,225 | 941 | 2.173 / 2.537 | 156.39 |
| 20,000 | 2,189 | 40,252 | 26,312,680 | 4,060 | 1,046 | 2.371 / 2.677 | 162.20 |
| 100,000 | 2,189 | 65,617 | 48,596,165 | 10,915 | 1,603 | 3.432 / 3.647 | 254.01 |
| 200,000 | 2,189 | 76,662 | 68,794,681 | 14,976 | 1,857 | 4.029 / 4.189 | 247.98 |

[Raw times and commit IDs](../bench/results/audit-history/metrics.csv.gz)
cover three complete passes. All 200,001 transactions in each pass
matched on commit, file counts, parts and input bytes. The baseline
median / P95 was 4.573 / 5.261 ms. The receipt-cache stage gave
4.454 / 5.082 ms. The release tree code gave 3.467 / 4.085 ms. Each
ran on a separate worker, so these times cannot isolate a code effect.
The release tree used `95165a4`. Subsequent production work was in the
SDK scan only. Its replay took 12 min 21 s. Restart from checkpoint
200,001 independently verified all 28,624 final files. The raw columns
without a prefix are for this run. `baseline_` and `round2_` identify
the other passes. Run `python bench/report.py bench/results/audit-history/metrics.csv.gz`
to check the sequence and summarize each pass.

The memory engine retains eight revisions. It exercises real tree
publication and advances the collection clock after every 512
transactions. This bounds the working set. It does not measure a bucket
with 200,000 live revisions. Head and view are serialized lengths.
Metadata counts all objects outside the upload prefix, including pending
garbage. Pack count means distinct current segment keys. Publish gives
median and P95 in ms for up to 100 changes ending at that row, excluding
the seed. Restore times a cold open of the oldest retained version and a
full directory export to a discard writer after history lookup. There is
no filesystem extraction in that number.

The [merge trace](../bench/results/audit-merges.csv) on skill-cli
replayed 20 real changes with 17 merges. Each published exactly one
revision relative to its first parent. The final 465 files matched Git.
On a [200,000-file metadata fixture](../bench/results/audit-final-additional.txt)
a cold stat used three reads and a diff used four. In a separate scoped
diff with 65,536 unrelated files, limiting the diff to the changed
directory used three reads and 24,728 bytes. The full root used 131
reads and 7,233,684 bytes. These were counted memory-store calls.

The [1,000-change check](../bench/results/audit-final-history.txt) also
ran with 512 retained revisions through two local HTTP clients on disk
in 5.71 s. The memory run verified its last checkpoint in a new process.
A [500-edit disk run](../bench/results/audit-series6.jsonl) retained
all 501 revisions. Listing history used one head GET and 15 block GETs.
An unchanged sync used one head GET. Editing stayed on the modified
paths. Page counts describe the current view, without multiplying
unchanged pages by the number of revisions.

### Table F — Resource consumption

The first four rows give Linux test process user/system CPU seconds and
peak RSS in KiB. Each value is a median of process samples. Process CPU
includes test setup and all benchmarks in the invocation. Bytes and
allocation counts below are **per timed operation**. Memory for the Mac
server is the final RSS. Its child high-water mark spans all earlier
calls in that harness process. NM means the harness did not collect it.

| Operation | CPU | Memory | Allocations | Requests | Network bytes |
|---|---|---|---|---|---|
| Cold and indexed inventory, 32 each | 0.470/0.394 → 0.395/0.385 | 36,888 → 36,888 | Cold 6,356,955 → 4,028,093 B, 24,958 → 24,904 calls | Local | 0 |
| Hash scan, 16 files | 0.153/0.018 → 0.154/0.017 | 41,524 → 41,524 | 70,123 → 6,449 B, 60 → 55 calls | Local | 0 |
| Edit and packed read, 1,024 each | 0.289/0.023 → 0.231/0.023 | 38,264 → 38,264 | Edit 112,475 → 102,930 B, 222 → 170 calls. Read 44,847 → 169 B, 11 → 5 calls | Edit 1 GET, 4.031 PUTs | Memory store |
| First and unchanged sync, 32 each | 0.425/0.205 → 0.425/0.207 | 41,520 → 41,520 | Unchanged 927,210 → 871,134 B | NM | NM |
| Mac Codex first upload | Client 1,096/707 ms, server 570/52 ms | Child high 92,274,688 B, server 92,504,064 B | NM | NM | NM |
| Disk SDK edit, median of 500 | NM | NM | NM | 1 HTTP | 169 payload, 137 response |
| Cold checkout at edit 500 | NM | NM | NM | 2 HTTP, 171 pack GETs | 171,912 response |
| Switch to initial revision | NM | NM | NM | 2 HTTP, 1 pack GET | 83,511 response |

The 76-edit regression run used 37 pack GETs for a cold checkout,
with a median of 2.912 ms per edit. It had no retries.
In the 500-edit disk series, median SDK edit time was 2.901 ms with 1.820 ms in
the HTTP handler. No edit retried. `wire` counts response bodies and
`payload` reports the SDK's transfer counter. The two overlap on reads.
Neither includes TLS, TCP or HTTP headers. The cold checkout took 34.55 ms
and the switch to the original took 39.90 ms. The [HTTP probe](../bench/results/audit-http.jsonl)
made 101 calls per operation and build on the Mac. A warm stat took
0.356 → 0.351 ms with P95 0.415 → 0.393. A warm read took 0.343 → 0.346
ms with P95 0.377 → 0.381. Paired changes were −1.81% and −0.06%
with 61 and 51 wins. Rclone WebDAV took 0.709 and 0.837 ms respectively.

#### Scale and data movement

- [Directory stress](../bench/results/audit-final-series6.txt) used 20,
  100, 1,000, 10,000, 50,000, 100,000 and 200,000 files. For 100,000
  equal files of 0, 128, 1,024 and 4,096 bytes the release built ten
  packs each. Upload took 1.04, 1.13, 1.20 and 1.47 s. Checkout took
  3.41, 2.45, 1.82 and 1.77 s. The empty case included 1,000 empty
  directories. At 200,000 × 128 bytes, 20 packs took 2.21 s to publish
  and 6.18 s to restore. A separate 200,000-file tree sent zero bytes
  on repeat and 133 bytes after one edit.
- [Real tree samples](../bench/results/audit-linux-git.txt) used LLVM
  at `3bc078c` with the pinned supplement specified in the
  [manifest](../bench/results/history/manifest.json). The 50k, 100k
  and 200k trees had 6,287, 12,175 and 18,770 directories. Publication
  took 4.44, 11.04 and 27.37 s on the intermediate build. The release
  also published React `599f5cd` (7,353 files) in 321 ms and Go `7e6bb52`
  (16,828 files) in 1.53 s. The checks compare the final bytes with Git
  blob IDs. These are single observations on separate runners.
- [Blob stress](../bench/results/audit-final-blob6.txt) used zeroes and
  seeded pseudorandom bytes at 10 and 100 MiB, then 1, 5 and 10 GiB.
  The 10 GiB random object took 118.48 s up and 29.55 s down. SHA-256
  checks covered the source, stored digest and restored file. The two
  smaller sizes also exercised append, truncation, prefix insertion,
  edits to first, middle and last blocks, 1%, 10%, 50% and rename.
  On a 100 MiB random file a middle 4 KiB edit sent the full file up
  and 377,446 bytes back. A rename after prefix insertion sent
  104,857,606 bytes each way. Optional reuse warrants separate testing
  when upload bandwidth is scarce. These disk tests cannot measure S3
  part copy.

- [ZIP64](../bench/results/audit-final-zip64.txt) exported and verified
  4,294,967,313 bytes. The 65 staged parts became one logical data
  segment. On this disk run, the ZIP download took 5.33 s.

### Table G — Correctness and recovery

| Scenario | Expected behavior | Actual behavior | Result |
|---|---|---|---|
| 1, 2, 4, 8 servers × 1, 5, 10, 25, 50, 100 roots | One same-base winner per root | All 24 combinations returned one winner and one 409. Retry returned the winner's ID. Neighbor root lookup returned 404 | Pass |
| Compaction races a writer | Retain both the winning edit and prior bytes | Retried from the new head. Truncated donor stopped compaction | Pass |
| Collection races a writer | Preserve reachable objects | Conditional replacement failed safely. Retained reads succeeded | Pass |
| Missing head with views, missing view or page | Fail reads and avoid destructive sync | HTTP 500 MetadataUnavailable. Recovery requires trusted metadata | Pass |
| Empty head after lost receipts | Reject writes | Old code accepted an invalid reservation. New code returned a metadata error before any PUT | Fixed |
| Missing pack, corrupt page or history block | Prevent unsafe recovery | Integrity, collection or lookup failed. Metadata backup alone cannot restore payloads | Pass |
| Lost reply, interrupted transfer or cancellation | Idempotent retry or stop | Tests verified one publication, resumed reads and canceled streams | Pass |
| Cache loss and client compatibility | Read old and new revisions | Four server/client combinations read all preceding versions and verified 69 paths | Pass |
| 400,000 dependency files | Reject without a partial revision | SDK refused the tree. A separate 40-ZIP request returned 413 and preserved history | Pass |
| Unsafe path, ZIP, link or case collision | Keep extraction inside the destination | Path, archive, symlink and case tests passed. Host-specific names tested on macOS | Pass within tested scope |
| Whole head replaced by a valid old copy | Detect rollback | Requires external evidence of the last acknowledged revision | Limitation |

[Distributed tests](../server/distributed_test.go) use independent HTTP
servers and caches in one process with a shared disk store. The deterministic
[maintenance tests](../internal/tree/maintenance_race_test.go) inject a
writer at the conditional write. These checks do not model a whole machine
crash. [Cross-version results](../bench/results/audit-compat.jsonl) cover
cold process restarts, Chinese and emoji names, URL punctuation, trailing
spaces and dots, a reserved Windows name on APFS and 60 nested directories.
The 400,000-file input uses hard links under `node_modules/.pnpm` and
a directory symlink. The independent ZIP request bypasses client counts.
See `TestMissingRetainedMetadata`, `TestRecoveryRejectsPartialBackup`,
`TestCachedBlockChecksVisiblePrefix`, `TestCaseInsensitivePullCollision`,
`TestLostFirstCommitReply` and `TestResumeAfterInterruptedTransfer`.

A local index can be rebuilt. A missing authoritative view, block or page
needs a verified backup. A missing pack needs a payload copy too.
Old servers can have a valid reservation-shaped epoch even after
publication. An apparently valid old head cannot prove recency. Stop
writes and collection before [recovery](user-manual.md#recover-a-root).
The normal reader still accepts prior supported versions and rejects
unknown format versions. This patch adds no new record type.

### Table H — Architecture comparison

These are source observations. The table describes the paths under comparison.
A mirror can expose a mix of files during a transfer. A backup can preserve
several snapshots without deciding which concurrent edit wins at one root.

| Feature | PackFS | LayerFS | Kopia | restic | Rclone | JuiceFS |
|---|---|---|---|---|---|---|
| Publication | Conditional head update per root | Branch commit in a transactional store | Snapshot manifest by source | Snapshot referencing a root tree | File by file | File operations in a shared namespace |
| Directory index | Ordered path pages per view | Directory and inode pages | JSON directory manifests | Tree blobs | Paired directory listings | Parent and name to inode in SQLite here |
| Payload layout | ZIP packs and direct blobs | Groups of records in packs | Encrypted content packs with local indexes | Separate tree and data packs | One destination file per path | Slices backed by blocks |
| Reuse | Optional content and chunk reuse | BLAKE3 object IDs and rolling Gear chunks | Content IDs and selectable splitters | SHA-256 IDs and polynomial chunking | Skip equal files or use backend copy | Skip matches and update slice mappings |
| Compression | ZIP and optional Zstandard blocks | Group codecs including Zstandard | Skip compression when output grows | Zstandard in repository v2 | None for the local mirror | Configurable block codec |
| Local state | Disposable SDK index and server cache | Decoded pages plus durable store | Cached index files | Local cache and loaded pack index | Fresh listing for sync | Block cache plus durable metadata database |
| Maintenance | Check retained references and delay deletion | Mark retained objects and rebuild | Rewrite short packs and collect old packs | Prune and repack under lock | Mirror deletes and multipart cleanup | Compact slices and reclaim old references |

**Source notes and design decisions.** Links pin the reviewed checkouts.
No upstream implementation code was copied.

- [PackFS 7d98a75](https://github.com/wolvever/packfs/tree/7d98a759ee87d00e62a4d69299afe7490e47c7b8/internal/tree)
  (`internal/tree/tree.go`, `loadHead`, `cachedHead`, `commit`). Reuse the
  validated receipt list only after matching the hash of a fresh head read.
  This saves decoding on the writer. A cold node still reads durable state.
  Keep the extra hash cost visible in multi-node tests.
- [LayerFS 0655e20](https://github.com/Ephemeral-AI-Lab/layerfs/tree/0655e20cfcfdcda2622d683b1adc1fee062c1b0c)
  (MIT). Under `core/crates`, `layerfs-content/src/file/cdc.rs` bounds
  `scan` at 32 KiB per chunk. `layerfs-storage/src/encoding/regions.rs`
  limits idle codec memory in `give_back`. Under
  `engine/crates/layerfs-persistence/src`, `backend/sqlite/objects/publish.rs`
  writes packs and object locations in `run`. `gc/mark/objects.rs`
  follows retained roots and delta bases in `mark_for_compaction`.
  Test a cap on idle buffers after bursts. A required locator database
  would prevent recovery from the bucket alone.
- [Kopia 3d1d8ae](https://github.com/kopia/kopia/tree/3d1d8ae53ab25c1983153a58048f4b6d6b1be736)
  (Apache-2.0). `snapshot/upload/upload.go` uses `findCachedEntry` to
  reuse prior file metadata. `repo/content/content_manager.go` checks
  content IDs in `WriteContent` and retries failed packs in `Flush`.
  `repo/content/content_index_recovery.go` can rebuild index entries
  with `RecoverIndexFromPackBlob`. A pack directory can locate bytes
  but cannot prove which PackFS head won. Keep verified metadata backups.
  Follow `repo/maintenance/content_rewrite.go` (`findContentInShortPacks`)
  and skip a rewrite that would leave a lone small pack.
- [restic 26403f5](https://github.com/restic/restic/tree/26403f52f9e88088ccf75194715e5a43f1a59dc5/internal)
  (BSD-2-Clause). Under `internal`, `archiver/archiver.go` checks size,
  mtime and, by default, ctime and inode in `fileChanged`.
  `restorer/filerestorer.go` groups missing blobs by pack in
  `restoreFiles`. Keep PackFS range reads grouped and bound the number
  of in-flight buffers. `repository/prune.go` (`decidePackAction`) weighs
  unused space. Measure reclaimable bytes after retention before adding
  any background rewrite. A repository-wide writer lock would limit
  independent projects.
- [Rclone b4c8d8d](https://github.com/rclone/rclone/tree/b4c8d8d09880f772cb719d3685d5f2bb628cdd2e)
  (MIT). `fs/march/march.go` merges listings in `matchListings`.
  `fs/sync/sync.go` separates `pairChecker` from transfers.
  `backend/s3/s3.go` uses `copyMultipart` for provider-side copies.
  Keep parallel checks bounded separately from transfers. Use verified
  copy ranges only on providers that support them. Size and mtime alone
  can miss an edit.
- [JuiceFS 8118e01](https://github.com/juicedata/juicefs/tree/8118e01a701842707ecd4b8830aa620ea1c763ba/pkg)
  (Apache-2.0). Under `pkg`, `chunk/cached_store.go` uses `ReadAt` to
  discard partial cache entries and share full block reads on a miss.
  `meta/sql.go` checks the old slice prefix inside `doCompactChunk`
  before replacing it. `sync/checkpoint.go` matches upload state by
  size and mtime in `isMatched`. Keep PackFS checks on the current
  head and part digests when resuming. A block cache cannot replace
  the metadata saved by `DumpMeta`.

Other inspected implementations informed these decisions.

| Source at reviewed commit | Code and decision |
|---|---|
| [desync](https://github.com/folbricht/desync/blob/972baeb3464b42d49d8e3ccb2418da63d2e440e1/index.go) | `ChunkStream` preserves order across parallel work. Keep the bounded encoding pipeline. Mandatory chunk lookup would add work to ordinary files. |
| [bup](https://github.com/bup/bup/blob/7a44aa80f8a6069565de5ac8fd241dc1af44c1d4/lib/bup/hashsplit.py) | `split_to_shalist` builds offset trees. Consider that layout only if large recipes dominate memory. Keep ordinary blobs directly addressable. |
| [Borg](https://github.com/borgbackup/borg/blob/dd965836888aca7c1241b0b55f686517714770a6/src/borg/archiver/compact_cmd.py) | `compact_packs` weighs unused contents. Measure live bytes after retention before selecting packs to rewrite. |
| [rustic](https://github.com/rustic-rs/rustic/blob/893dec92cb8f2e0eceee75f91dd2819de762c25a/src/commands/restore.rs) | Restore uses `drop_data_from_index`. Avoid retaining payload indexes during metadata-only queries. |
| [Git](https://github.com/git/git/blob/b8df996a24bc06948c56486b388fbc1434fcb18b/read-cache.c) | `ce_match_stat_basic` and `is_racy_timestamp` demonstrate why a same-size change needs more than coarse mtime. Keep identity checks and verify suspicious timestamps. |
| [zipindex](https://github.com/minio/zipindex/blob/45e60bf9c654055baf072ee32676406df36587b5/reader.go) | `ReaderAt` starts with a bounded tail. Useful for inspecting an unfamiliar ZIP. Published PackFS entries already have offsets, so a tail fetch would add a request. |
| [compress](https://github.com/klauspost/compress/blob/ba49eb8291791805be9fc1f0a63f3fc9322e74f1/flate/inflate.go) | `Reset` reuses decoder state. Reuse the existing PackFS codec pool and keep its limits and checks. |
| [SeaweedFS](https://github.com/seaweedfs/seaweedfs/blob/916c272d766a804ea831d3725a51d6c12b0bf277/weed/storage/volume_vacuum.go) | `checkCompactedAgainstSnapshot` checks changes during compaction. Use the current head condition and retry to protect concurrent commits. Avoid a required volume index. |

### Reproduction and limits

- MacBookPro17,1, Apple M1, eight logical CPUs, 16 GiB RAM, macOS
  26.5.1, APFS on a USB T7 SSD. Apple clang 21.0.0, Go 1.27.0 arm64,
  eight Go processors for peer workflows and four for Go microbenchmarks.
  Loopback and disk only. Independent network RTT was not recorded.
  The [binary manifest](../bench/results/audit-peers.json) distinguishes
  release tags and hashes from reviewed source heads. LayerFS v2.0.1,
  Kopia v0.23.1, restic v0.20.0, Rclone v1.76.1 and JuiceFS v1.4.2 used
  upstream releases. No fixture code ran.
- Linux jobs used Go 1.27.0 amd64 and four processors with independent
  runner disks. Each job records CPU, memory and kernel separately. Disk
  models and some filesystem types were unavailable. Windows used NTFS.
  Checks for equal binary digests, worker counters, distinct cache results,
  GETs and mode-specific transfer counts prevent relabeling the same path.
  The compared CLI builds are separate from instrumented Go tests.
- Build with `make build OUT="$output"` in each clean checkout. Check
  `go version -m` and SHA-256 on both executables. For the six-tool
  comparison, put the two bin directories under private scratch as
  `oldlinux` and `newlinux` on either supported host. Put the peer
  executables alongside them. Use a fresh work directory for the harness.
  Install [requirements](../bench/requirements.txt) in a scratch environment.
  Set `repo` to this checkout, `sources` to the fixture repositories, and
  `scratch` to an empty directory outside all repositories.

```sh
cd "$scratch"
python "$repo/bench/compare_projects.py" --repos "$sources" --scratch "$scratch" --prepare
python "$repo/bench/compare_layerfs.py" "$scratch" --operations --runs 1 \
  --projects base-go durabletask-python skill-cli toolworker codex \
  --tools new layerfs kopia restic rclone juicefs
python "$repo/bench/compare_layerfs.py" "$scratch" --compare --runs 1 \
  --projects codex-tar --tools new layerfs kopia restic rclone juicefs
python "$repo/bench/compare_layerfs.py" "$scratch" --operations --runs 24 \
  --projects base-go codex --tools old new
python "$repo/bench/compare_layerfs.py" "$scratch" --batches 20 --batch-size 128 \
  --projects codex-small --runs 1 --tools new kopia restic layerfs rclone juicefs
python "$repo/bench/compat.py" "$scratch/oldlinux" "$scratch/newlinux" "$scratch"
```

Run `compat.py` on macOS. For exact peer process isolation invoke each
project and tool separately in the order of the raw files. Use fresh
storage, a new client cache and a new server each time. The CLI pairs
reverse order on alternate iterations. The first and repeat comparisons
include cold and warm application caches. No run flushed the OS page cache.

For Go measurements start in the release checkout. Build both test
executables with `go test -c` after copying the benchmark-only files
`sdk/checkout_test.go` from `87218dc` (before the hint test), `internal/tree/changes_bench_test.go`,
`internal/tree/autocompact_test.go` and `server/metadata_bench_test.go`
to disposable baseline sources. Use the same harness for both binaries.
[The paired runner](../bench/pairs.py) rejects identical SHA-256 and
checks the set of benchmark names. Examples below assume the two SDK
binaries are in scratch. Run each large workload separately with at least
45 GiB free. Checkpoints contain private data. Resume only your own trace.

```sh
export GOMAXPROCS=4 TMPDIR="$scratch"
python bench/pairs.py "$scratch/sdk-old" "$scratch/sdk-new" \
  BenchmarkInventory/Cached=false BenchmarkInventory/Cached=true --time 32x
PACKFS_SCALE=1 go test -count=1 -timeout=45m -v ./server -run '^Test(Small|Blob)Scale$'
PACKFS_BENCH=1 go test -count=1 -timeout=15m -v ./server -run '^TestDistributedRoots$'
PACKFS_TEST_REVISIONS=500 go test -count=1 -v ./server -run '^TestRevisionSeries$'
export PACKFS_TRACE="$scratch/trace" PACKFS_ENGINE=memory PACKFS_CHECKPOINT=1
python bench/prepare.py arch-200000 "$PACKFS_TRACE" --repos "$sources"
go test -count=1 -timeout=90m -v ./server -run '^TestGitTrace$'
python bench/report.py "$PACKFS_TRACE/metrics.csv"
```

Use the release `server/history_test.go` on both builds. Run the last Go
command again to check resume. Use `PACKFS_LAYOUT=on` with `TestEditLayout`.
For the off control use a Go test overlay that changes only the first
`if smallEdit {` in `internal/tree/publication.go` to
`if false && smallEdit {`. The test checks the resulting cold pack count.
[Checkout probes](../bench/profile_checkout.py) use `PACKFS_TEST_REVISIONS=0`
and `PACKFS_PROFILE_LAYOUT=wide` or `spread` on the generated overlay.
[Upload probes](../bench/profile_upload.py) use the `overlay` and `run`
subcommands. Build with `go build -overlay=...`. Paths and tools for each
test are in the linked runs below.

**Run map.** `audit-head*`, `audit-packed` and `audit-series76` cover
M1 checks. `audit-windows` and `audit-final-long` cover the first
[Windows and history jobs](https://github.com/wolvever/packfs/actions/runs/52773144579).
The first Windows invocation stopped at argument parsing before it ran
any trials. The M1 [CPU profile](../bench/results/audit-head.txt)
retains an unmatched result after a parser failure. Five Mac pilot
records are separate from the full runs. The same-binary negative
controls failed as intended.

- [Scale and distributed tests](https://github.com/wolvever/packfs/actions/runs/52774324135)
  produced `audit-linux-*`. [Isolated controls](https://github.com/wolvever/packfs/actions/runs/52774797812)
  produced `audit-scan` and `audit-layout`.
- [Round five](https://github.com/wolvever/packfs/actions/runs/52775421592)
  produced `audit-cli`, `audit-final-pairs`, `audit-final-layout` and
  `audit-final-series`. The [Windows repeat and large files](https://github.com/wolvever/packfs/actions/runs/52775612355)
  include the original named-deletion benchmark failure.
  [More pairs](https://github.com/wolvever/packfs/actions/runs/52776772918)
  produced `audit-repeat`, `audit-warm` and `audit-batches`.
- [Replay and operation jobs](https://github.com/wolvever/packfs/actions/runs/52777322270)
  ran the repaired deletion benchmark for 300 iterations and ran
  `make bench` on each version. The initial Kopia setup used a Windows
  flag on Linux. A separate stat benchmark wrote unversioned records.
  [Both reruns](https://github.com/wolvever/packfs/actions/runs/52778437378)
  passed after selecting platform flags and the normal record encoders.
  The upload probe also needed its page, pack and block hooks updated.
  Its first 24 directory samples are in `audit-profile`. The incomplete
  TAR probe did not contribute to the release data.
- [Release tests](https://github.com/wolvever/packfs/actions/runs/52779141850)
  produced `audit-paired`, `audit-cached`, `audit-cli6`, `audit-warm6`,
  `audit-series6`, `audit-upload` and the final Windows and blob runs.
  [Additional workflows](https://github.com/wolvever/packfs/actions/runs/52779638296)
  recorded `audit-ops6`, `audit-edits6`, `audit-additional`, ZIP64,
  reuse and merges. The exact commands are in each run's workflow.
  The temporary runner configuration is absent from the release tree.

No claim covers the entire cross product. Live providers, multi-host
network partitions, abrupt machine loss, actual signed URL expiration,
full Windows filename behavior, every peer's maintenance modes and a
200,000-live-version store remain open. The 5 and 10 GiB cases cover
initial transfer, without the full edit matrix. Future work should
prioritize live verification costs, Windows file creation variance,
fragmentation after server restarts and opt-in large-file reuse.

---


[Windows checkout and compaction](#windows-checkout-and-automatic-compaction) · [Small revisions](#small-revisions-and-directory-transfers) · [First-upload stages](#first-upload-stage-profile) · [Multipart verification](#multipart-completion-and-verification) · [Live CLI transfers](#live-cli-transfers-on-s3-and-bos) · [Three transfer commands](#three-transfer-commands) · [SDK workspace capture](#sdk-workspace-capture)

[Local v2 checks](#revision-and-transfer-checks) · [Metadata review](#metadata-and-checkout-review) · [BOS pull](#bos-small-file-pull-follow-up) · [v2 comparison](#file-api-v2-and-native-transfer-compatibility) · [Previous native comparison](#pinned-pulls-across-revisions) · [Streaming pulls](#streaming-pulls-on-existing-packs) · [Previous pull profiles](#pull-latency-profiles) · [Incremental downloads](#incremental-downloads-and-upload-cpu) · [Earlier transfers](#repeated-edits-and-transfers) · [Previous run](#github-main-comparison) · [Six tools](#directory-operations-and-storage) · [CPU and TAR](#cpu-cost-and-tar-checkout) · [S3 and BOS](#live-cloud-checks) · [Earlier comparison](#six-tools-and-code-review) · [Code review](#what-to-try-next) ·
[Upload profile](#first-upload-profile-and-fixes) · [Stages](#upload-stage-times) · [Checks](#storage-checkout-and-sync) · [Earlier operations](#six-tools-on-the-final-build) · [Earlier storage](#final-storage-sizes) · [Edits](#codex-updates-and-metadata) · [Probes](#transfer-costs-on-windows) · [Previous pairs](#paired-comparisons-with-the-previous-default) · [Method](#repeat-the-upload-profile) · [Reuse](#optional-file-and-chunk-reuse) · [Cloud](#s3-and-bos-on-the-final-build) · [Sync and allocations](#sync-and-allocations) · [Earlier uploads](#first-uploads-and-zip-import) · [Five rounds](#five-optimization-rounds) · [HTTP](#warm-http-requests) ·
[All operations](#all-operations-on-base-go) · [Codex](#codex-directory-and-archive) ·
[Original first-upload check](#codex-first-upload-check) ·
[More projects](#other-source-trees) · [Reproduce](#reproduce-the-five-rounds) ·
[Earlier results](#previous-transfer-and-storage-tests)

## Windows checkout and automatic compaction

[Raw trials](../bench/results/compact-checkouts.jsonl) · [Compaction policy](design.md#automatic-compaction) · [Workload](../server/revision_series_test.go) · [Earlier measurements](#small-revisions-and-directory-transfers)

These tests use the Go SDK, a loopback PackFS server and real S3 in
us-west-2 and BOS in Beijing. The client and server ran on the same
Windows amd64 host with Go 1.27 and four workers. All times are ms.
A new server cache and an empty target simulate a first checkout.
The test checks the exact paths and SHA-256 of every file after timing.

### First checkout

The first checkout has two distinct sources of long delays. In the
BOS diagnostic series (`paired`), a 21,148 ms ZIP checkout spent
19,525 ms in inventory. Another took 22,689 ms with 6,975 ms in
inventory and 15,475 ms applying the ZIP to disk. In the second case
the four workers spent 57,239 ms in file creation in total. File
creation dominated the local work. Neither the final rename nor
writing the sync index explained these seconds of delay. The trace
does not identify a specific Windows driver or explain a slow network
request.

We rejected two changes. Eight workers won only four of eight local
pairs. Opening 256 files ahead of the content response raised the BOS
median from 1,190.0 to 1,577.5 in separate processes (12 per build,
`baseprof` and `newprof` trials p0 through p7). Alternating on one
uploaded root gave 1,453.4 for ZIP, 1,427.2 for frames and 1,667.7
with early opens (12, 8 and 12 samples). The final SDK opens a file
only after checking the small member and its digest.

The changes overlap the pinned view read with the head check.
A retained revision is still mandatory. The SDK asks for indexed
records on the existing GET and writes verified batches to a private
directory as they arrive. It publishes the directory once. An older
server can return ZIP in the same response. For 1,024 files, the
content body fell from 148,498 to 56,232 bytes (62.1% less). The
two responses together fell from 263,286 to 171,020 bytes.
Both paths still made two HTTP calls and five storage GETs.

For `finalpair` a test-only Go overlay alternated the prior ZIP and
serial view read with grouped frame delivery and parallel view reads.
Each run used the same uploaded revision throughout. Adjacent pairs ran in both orders. The table shows medians. Handler time
sums server request durations and overlaps client work. It cannot
be added to wall time.

| Pass | Pairs | ZIP → frames, wall | ZIP → frames, handler | Faster pairs |
|---|---:|---:|---:|---:|
| BOS initial | 12 | 1,960.4 → 1,749.0 (−10.8%) | 318.1 → 270.0 | 7 |
| BOS isolated | 12 | 914.5 → 781.8 (−14.5%) | 277.8 → 226.1 | 8 |
| S3 initial | 6 | 3,678.1 → 4,928.1 (+34.0%) | 1,912.9 → 1,523.0 | 3 |
| S3 isolated | 12 | 2,749.6 → 2,947.2 (+7.2%) | 1,495.3 → 1,398.4 | 4 |

The isolated BOS inventory median fell from 164.1 to 109.4. The prior
SDK spent 120.8 receiving the ZIP and 556.4 applying it. The framed
path took 632.0 for receipt and apply together. Final rename and index
persistence took 3.1 and 3.5. File creation accounted for 80.8% and
81.0% of timed worker operations. The median of the 12 paired wall
time changes was −13.2%. Combining hosts or passes obscures the
difference in load. Across both BOS passes the stream won 15 of 24
pairs, yet pooling the individual samples gave 1,304.7 → 1,366.2
(+4.7%). BOS p95 fell from 4,966 to 2,981 across these passes.
The isolated S3 result shows that faster storage reads alone do not
guarantee a faster Windows checkout.

### Scheduling the Windows writes

In the `schedule` trial, workers took individual files from the same
stream. This affected private staging only. Existing checkouts still
share a parent handle for a group of siblings. S3 wall time improved
from 1,978.2 to 1,772.3 (9 wins in 12 pairs). BOS wall time increased
from 750.1 to 792.5 (6 wins in 12 pairs). Median handler times fell
from 1,359.3 to 1,137.2 on S3 and 302.9 to 251.9 on BOS.

Separate runs gave conflicting results for grouped and individual
writes. The first three-way probe (`balanced`) selected the independent
code for both the `group` and `stream` labels. We kept those rows as
duplicate measurements and excluded that run from the scheduling decision.
The corrected `trio` control used all six orders of ZIP, grouped
frames and independent frames twice. It ran on one pinned revision
per provider. Each row contains the medians of 12 fresh destinations.
The last column is the median change against ZIP within each group of
three. This compares downloads close in time despite changing host load.

| Provider | Checkout | Wall ms | p95 ms | Handler ms | Inventory ms | Median paired change |
|---|---|---:|---:|---:|---:|---:|
| BOS | ZIP | 650.8 | 1,117.3 | 265.9 | 158.0 | — |
| BOS | Grouped | 596.9 | 1,218.8 | 222.9 | 113.1 | −5.3% |
| BOS | Independent | 599.0 | 885.5 | 218.3 | 108.5 | −9.1% |
| S3 | ZIP | 1,715.9 | 2,154.6 | 1,368.0 | 800.3 | — |
| S3 | Grouped | 1,452.7 | 2,341.2 | 1,124.2 | 556.9 | −15.2% |
| S3 | Independent | 1,473.1 | 1,789.3 | 1,128.9 | 560.3 | −12.8% |

We chose independent scheduling for fresh directories. It won 9 of
12 trials against ZIP on BOS and 11 of 12 on S3. Compared with ZIP,
its median fell by 8.0% on BOS and 14.2% on S3. The grouped median
was slightly better on each provider. Independent scheduling had the
lowest tail time on both. With 12 observations, nearest-rank p95 is
the slowest observation. These runs do not establish a sustained p95.
Indexed file data, SHA-256 checks and a single directory rename were
identical for the two stream variants.

The initial pass overlapped other local work. Each isolated pass ran one
provider at a time without other test or build jobs from this task. Each sample kept a new directory, local index
and server cache. We retained slow samples. Use the values to compare
the paths on this host. They do not establish a provider latency target.

For the profiles only, a temporary Go build overlay added timers around
SDK inventory, ZIP receipt and extraction, framed receipt and apply,
directory rename and index persistence. Per-worker counters cover open,
decode, write, stat and close. Worker sums overlap. To reproduce the
control, disable `stageStream` and the speculative read in `Tree.open`
together and alternate the two paths under `TestCloud` on the same
pinned revision. No production setting selects these test variants.
The raw rows use µs. The `op` column distinguishes ZIP, stream and the
discarded `overlap` experiment. `wire` counts both HTTP response bodies.

[Generate the reduced checkout overlay](../bench/profile_checkout.py)
in a new temporary directory. The probe times list, ZIP receipt, apply,
frame processing and file creation. It pairs ZIP with the current SDK
in 24 fresh directories. Run one test at a time because the counters
cover a process. For local disk, select `TestRevisionSeries` instead.

```sh
python bench/profile_checkout.py "$TMPDIR/packfs-profile"
PACKFS_TEST_REVISIONS=0 go test -overlay="$TMPDIR/packfs-profile/overlay.json" -count=1 -v -timeout 30m -run '^TestCloud$' ./server
```

### Automatic compaction in isolation

The `edits` control used the final binary with a test overlay that
skipped `compactEdit` for one root. Two roots on each store started
with 512 files. The test changed files 1 to 32 in order, one per
revision. It switched write order on each edit. A separate reader
per root pulled after edits 1–4 and every fourth edit after that.
Four new readers per side checked out the final revision in alternating
order. Each cell gives the median with compaction off → on.

| Operation | Samples per side | S3 ms | BOS ms |
|---|---:|---:|---:|
| Upload one change | 32 | 853.3 → 861.8 (+1.0%) | 276.0 → 276.3 (+0.1%) |
| Upload p95 | 32 | 1,749.4 → 1,174.5 | 1,018.5 → 471.5 |
| Pull changes | 11 | 1,334.1 → 1,100.3 (−17.5%) | 865.0 → 408.0 (−52.8%) |
| Pull p95 | 11 | 1,479.8 → 4,192.5 | 5,635.1 → 1,061.2 |
| Fresh checkout after 32 edits | 4 | 3,524.1 → 2,551.7 (−27.6%) | 2,397.7 → 2,350.8 (−2.0%) |

Uploads took 33 GETs and 128 PUTs per side. Each client sent 5,326
bytes. Keeping the old revisions raised total pack writes from 5,326
to 8,214 bytes per provider. Incremental pulls used 21 pack GETs
instead of 32. The SDK received 8,116 bytes either way. Each cold
checkout read 13 packs instead of 33. Upload medians moved slightly
higher. The small sample does not prove equal latency. With 11 pulls,
nearest-rank p95 is the maximum. S3 had a slower outlier. BOS had a
17,529 ms cold checkout with compaction on. In the slow S3 pull,
the handler took 4,068 ms and read three packs. The next control write
spent 6,924 ms in its handler, with no pack read. Timing alone cannot
attribute the delay to compaction. The consistent improvement
was fewer storage requests.

### End-to-end series

The `before` and `compact` executables use the [76-edit workload](#small-revisions-and-directory-transfers).
`compact` includes the follow-up through grouped frame delivery. The
later change to independent scheduling affects only fresh directories.
The `schedule` rows measure that change on both providers. The control already had the
small PATCH, history and range optimizations below. Each build ran
once per store. The two providers ran together on different roots.
The control ran first. The final S3 series overlapped local validation.
Numbers include all samples, with no retries. The separate process
runs show why the same-process controls above matter.

| Operation | S3 before → compact | BOS before → compact |
|---|---:|---:|
| First upload | 4,902 → 6,735 | 5,252 → 2,998 |
| First checkout | 3,970 → 12,097 | 3,808 → 5,493 |
| Edit median, 76 | 874 → 939 | 226 → 257 |
| Incremental checkout median, 8 | 2,331 → 2,242 | 579 → 646 |
| Fresh checkout of revision 77 | 7,774 → 6,700 | 3,252 → 8,737 |
| No change | 293 → 307 | 88 → 229 |
| Restore revision 1 | 3,026 → 3,588 | 1,138 → 995 |
| Return to revision 77 | 1,567 → 5,666 | 756 → 922 |
| Verify history | 522 → 3,583 | 113 → 115 |

Both stores had the same call and payload changes. A cold checkout
of revision 77 needed 37 pack GETs instead of 77 (52% fewer). Total
storage GETs fell from 97 to 57. Pack GETs for the eight incremental
pulls fell from 76 to 45. Their SDK payload stayed at 13,693 bytes.
Small gaps between live members increased storage range bytes for
these pulls from 3,478 to 4,780. Returning to 77 took five pack GETs
instead of three with the reader cache warm. The check for no change
read just the head. The test verified all 77 IDs in order.

Each side sent 12,750 edit bytes to the server. The 76 edits required
78 storage GETs and 306 PUTs on both paths. Pack bytes written to
storage rose from 12,750 to 18,576 (+5,826) while all history remained
retained. Combined packs cannot feed another automatic merge.
This policy reduces read round trips at some cost in retained space.
Cold writers, cache eviction and edits spread across leaves reduce
the number of merges. Existing history needs no conversion.

Use the [revision test commands](#reproduction-and-limits) below for
the regular series. All cloud runs used disposable prefixes. Each
test deleted its own objects and listed the prefix again. These
checks cover visible keys. The fixture used no multipart transfers.

## Small revisions and directory transfers

[Raw rows](../bench/results/revision-series.jsonl) · [Workload](../server/revision_series_test.go) · [Publication](design.md#publication)

Compare [1df9be2](https://github.com/wolvever/packfs/commit/1df9be27d248b316fb7b2d7a9f89a8198a4c8b80)
with the build before automatic compaction. Each series starts with 1,024 generated text files.
A single upload creates revision 1. The numbers in this section refer
to publication order. The API uses opaque revision IDs. Then
`SyncChanges` replaces a different file in each of 76 revisions. Each edit names its exact base.
A second server instance serves checkouts after edits 1, 2, 3, 16, 32, 48, 64 and 76.
A third starts with empty caches and checks out all of revision 77.
The client checks for no changes, restores revision 1 from a fresh server
and returns to 77. Each checkout verifies paths and SHA-256 for all files
outside the timer. The history check verifies all 77 IDs in order.

### Cloud results

Times are SDK wall-clock medians in ms on Windows amd64, Go 1.27,
with a loopback PackFS server and real object stores. Each cell shows
baseline → new. Percentages compare the medians. Each build completed
one S3 series and two BOS series. The BOS order reversed for the second
pair. The S3 pair ran concurrently on separate roots. The second BOS pair and
the S3 pair include the independent cancellation fix. Network, CPU and
disk load varied. One or two samples per build cannot establish typical
latency for the single operations.

| Operation | Trials per build S3 / BOS | S3 ms | Change | BOS ms | Change |
|---|---:|---:|---:|---:|---:|
| First upload | 1 / 2 | 7,306.3 → 5,434.2 | -25.6% | 4,538.0 → 4,134.8 | -8.9% |
| First checkout | 1 / 2 | 8,102.7 → 4,819.7 | -40.5% | 1,771.3 → 14,743.3 | +732.4% |
| One-file upload | 76 / 152 | 2,283.6 → 1,059.6 | -53.6% | 497.9 → 279.1 | -44.0% |
| One-file upload p95 | 76 / 152 | 7,343.4 → 2,989.7 | -59.3% | 878.3 → 730.2 | -16.9% |
| Incremental pull | 8 / 16 | 5,611.8 → 2,899.7 | -48.3% | 1,240.7 → 742.7 | -40.1% |
| Fresh checkout at revision 77 | 1 / 2 | 35,614.8 → 9,325.9 | -73.8% | 14,976.2 → 4,319.3 | -71.2% |
| No-change pull | 1 / 2 | 1,056.9 → 321.0 | -69.6% | 123.3 → 622.2 | +404.7% |
| Back to revision 1 | 1 / 2 | 6,086.6 → 3,762.0 | -38.2% | 3,865.8 → 6,028.2 | +55.9% |
| Forward to revision 77 | 1 / 2 | 15,240.0 → 2,491.7 | -83.7% | 5,130.2 → 976.4 | -81.0% |
| List 77 revisions | 1 / 2 | 1,742.9 → 564.4 | -67.6% | 1,765.0 → 150.6 | -91.5% |

### Metadata per series

| Store | All metadata bytes | Head | Views | Pages | Upload plans |
|---|---:|---:|---:|---:|---:|
| S3 | 1,456,956 → 1,177,576 (-19.2%) | 881,946 → 700,043 (-20.6%) | 122,275 → 47,415 (-61.2%) | 414,075 → 414,028 (-0.0%) | 22,566 → 0 (-100.0%) |
| BOS | 1,456,846 → 1,177,620 (-19.2%) | 881,870 → 699,850 (-20.6%) | 122,270 → 47,522 (-61.1%) | 414,048 → 414,162 (+0.0%) | 22,564 → 0 (-100.0%) |

BOS values are means of the two series per build. Totals include
history blocks. They cover server GET and PUT bodies for head, view,
history, page and plan objects over the 76 edits. They exclude headers,
payloads and provider retries. The meter counts logical calls. It does
not see signed transfers, the initial create-only head receipt or LIST.
For the edit path, count one extra direct PUT per baseline edit.
The optimized client sent the same 12,750 ZIP bytes per series through
PackFS. That moves payload traffic to the server. Large files and
initial uploads still use signed transfers.

### What changed

- A small regular-file edit at a strict existing base uses one PATCH
  instead of a plan, signed PUT and commit. It eliminates one plan PUT
  and one verification GET. The server checks the entire ZIP digest
  before publication. Explicit keys and captures keep the ticket path.
- Existing cloud roots can write content, page, view and history block
  together. The head still publishes last. On first writes the server
  overlaps verification of one ZIP up to 1 MiB with the head check.
- Moving 32 receipts out of a long head at 35 instead of 41 reduces
  repeated head bytes. A reader may need a history block sooner.
  Trying the existing PFZ1 codec from 1 KiB reduces view bytes after
  page splits. History reads share decoded blocks and fetch up to four
  blocks at once. The maintenance scan uses each verified receipt directly.
- Pinned diffs read both views with the head and share four page reads.
  Small ranges from independent packs run in batches of up to six.
  This hides latency. A fresh checkout after 76 edits still needed 77
  pack GETs. An unchanged pull used one head GET and zero payload bytes.

### BOS first-checkout follow-up

The two series showed slower initial checkouts, no-change pulls and
restores on BOS. The optimized restores took 11.09 s and 0.96 s. The
no-change pull still issued just one GET. We ran two separate controls
for the initial checkout. These used fresh server caches and the same
1,024-file input.

| BOS check | Runs per build | Baseline median | New median |
|---|---:|---:|---:|
| Sync to an empty destination | 6 | 3,682.3 ms | 7,625.8 ms |
| Download the root ZIP into memory | 8 | 1,713.3 ms | 357.5 ms |

The checkout runs used baseline, new, new, baseline order, with three
destinations for each uploaded revision. One new revision took 1.98,
0.95 and 17.35 s to check out. In the separate ZIP test the new build
ran first. Each build read six objects per download and returned 148,498
ZIP bytes. The test verified all member hashes after stopping the clock.
A directory sync also lists files, creates local files and updates the
index. These tests ran at different times under variable host and network
load. They do not isolate any one cause. See the [Windows checkout profile](#windows-checkout-and-automatic-compaction)
for the stage timings and subsequent changes.

### Local controls

[BenchmarkRevisionIO](../internal/tree/changes_bench_test.go) retains
512 revisions. Each value is the median of three 32-iteration runs.
Cold reads and edits add 5 ms per simulated storage request. The warm
case uses a populated block cache and no artificial delay.

| Operation | Baseline ms | New ms | Store calls per operation |
|---|---:|---:|---|
| Warm history | 4.871 | 0.139 | 1 GET |
| Cold history | 96.299 | 32.662 | 16 GET |
| Single content edit | 25.922 | 19.779 | 1 GET and 4.031 PUT on average |

Warm history allocations went from 2,594 to 88 per call. Mean head
write size fell from 13,609 to 12,185 bytes in the edit test.
[BenchmarkSmallPackReads](../internal/tree/pack_reads_test.go) exported
24 packs with 48 entries at 10 ms per GET in 283.2 → 42.6 ms per ZIP
(five iterations, 24 GETs on each build).

Local disk runs used 160 edits per build. The optimized run overlapped
the full test suite. Its edit median fell from 136.6 to 109.5 ms, but
incremental pulls rose from 217.2 to 302.2 ms and the fresh checkout
rose from 1.69 to 3.42 s. These are observations under different load.
They cannot identify a Windows CPU or file I/O regression.

After the builds and cloud runs finished, we repeated the initial
checkout on local disk in new, baseline, baseline, new order. Six new
destinations per build gave medians of 1,347 ms on the baseline and
506 ms on the new build. The local check did not reproduce the BOS
slowdown. The small sample and changing host load limit the comparison.

The full Go suite and vet passed on Windows. Focused Linux race tests
covered concurrent publication, cancellation, retention and SDK replay.
The failed-rotation and damaged-suffix tests also passed three times
on Windows.

### Reproduction and limits

Copy the same revision series test and the opt-in dispatch in
`server/cloud_test.go` into the baseline build. Use separate disposable
prefixes. See the [provider setup](#repeat-the-profile). Use a fresh
32-digit hex group and run one store at a time for isolated numbers.

```sh
PACKFS_TEST_REVISIONS=76 PACKFS_TEST_RETRY_EDIT=1 go test -count=1 -v -timeout 45m -run '^TestCloud$' ./server
PACKFS_TEST_REVISIONS=0 go test -count=1 -v -timeout 15m -run '^TestCloud$' ./server
PACKFS_TEST_REVISIONS=0 PACKFS_TEST_ZIP_READS=1 go test -count=1 -v -timeout 15m -run '^TestCloud$' ./server
PACKFS_TEST_REVISIONS=160 go test -count=1 -v -run '^TestRevisionSeries$' ./server
go test -run '^$' -bench '^BenchmarkRevisionIO$' -benchmem -benchtime=32x -count=3 ./internal/tree
go test -run '^$' -bench '^BenchmarkSmallPackReads$' -benchtime=5x ./internal/tree
```

Two earlier S3 baseline attempts stopped at edit 63 and edit 17 with
`packfs.transient` during a direct PUT. They are in the raw file with
`complete=false` and excluded from the timing comparisons. The SDK
does not blindly retry a create-only URL. For the final S3 pair and
the reverse BOS pair the harness allowed one fresh edit attempt after
checking that the exact base was still current. No complete series
needed that retry. The first BOS pair used the original no-retry
harness. The last code correction only concerns a malformed receipt
outside the visible prefix. The cloud series used valid metadata.

Each cloud run removed its own objects and verified an empty prefix,
including the two interrupted runs. The fixture used no multipart
uploads. Cleanup verification covers visible objects.

## First-upload stage profile

**The first commit now overlaps two metadata requests.** On the same
warm connection pool the check took 501.3 → 263.4 ms on S3 and
140.1 → 62.5 ms on BOS. It was faster in all 12 pairs per store.
This saving covers one step. It does not predict the time to upload
and verify a new file. The previous 28.8% and 7.1% slowdowns did not
reproduce under fixed 25 and 100 ms storage delays.

### Recheck of the previous result

The [previous four pairs](#multipart-completion-and-verification) compared
`66e5f7b` with `29bb99c`. S3 first sync took 28.8% longer and BOS took 7.1%
longer by paired median. Those are valid observations for that run. The
[raw records](../bench/results/multipart-profile.jsonl) show where the
differences occurred. Each cell below is new minus old in milliseconds.

| Store | Pair | Before commit | Complete | Read + hash | Other commit work | Total |
|---|---:|---:|---:|---:|---:|---:|
| S3 | 1 | +3,488 | +187 | +13,482 | +2,444 | +19,601 |
| S3 | 2 | +3,094 | +65 | +421 | +1,727 | +5,307 |
| S3 | 3 | −983 | +43 | −2,385 | −18 | −3,343 |
| S3 | 4 | +485 | +7 | −221 | +98 | +369 |
| BOS | 1 | +2,681 | +9 | −841 | +51 | +1,899 |
| BOS | 2 | −45,712 | −80 | +11,371 | −240 | −34,660 |
| BOS | 3 | +2,699 | +69 | +4,634 | +719 | +8,122 |
| BOS | 4 | −4 | −5 | −325 | −4 | −339 |

The old trace combined scanning, planning and the two direct PUTs in
“Before commit”. It cannot identify which of those caused a specific
delay. The [code change](https://github.com/wolvever/packfs/compare/66e5f7b...29bb99c)
kept the strict first-write payload path. Both builds sent 8 MiB and
read 8 MiB. The earlier test wrapper also hid the ETag on the create-only
head PUT, adding a GET on both builds. Both live builds below expose the
native receipt. Compare builds within each experiment.

### Final change

At commit, a sync based on revision `0` on direct storage can check the
head and look for retained views concurrently. Existing heads still decide
the result of a replay. If the head is missing, a retained view still
blocks initialization. A concurrent first writer must still reserve the
root after its pages are durable and pass the final conditional write.
A stale zero-base retry can start one extra LIST. An ordinary edit skips
the speculative LIST. [Tests](../internal/tree/first_sync_test.go) check
overlap, cancellation, a competing creator and a lost head.

The SDK, direct transfer, verification and publication order are unchanged.
Both final builds used an 8 MiB multipart file (5 + 3 MiB) and
strict verification. A tail trial changed only the last byte. The client
sent 8 MiB, then 3 MiB. PackFS read the same amounts and used a 5 MiB
server-side copy on the edit. Every timed sync had a separate download
and byte comparison. Cloud trials also checked the pinned revision digest.

### Final builds with fixed storage delays

The [loopback test](../server/first_upload_control_test.go) runs the SDK
and server with an in-memory store, direct HTTP part PUTs and a fixed delay
per storage request. It eliminates WAN traffic. The simulated store uses
one fallback GET for the initial reservation in both builds. The test
alternates build order between pairs. Values are medians in ms, baseline `29bb99c` → final.
Each percentage is the median of the changes computed within individual
pairs. It can differ from the ratio of the column medians.

| Delay ms | Pairs | First sync | Paired | Tail sync | Paired |
|---:|---:|---:|---:|---:|---:|
| 0 | 6 | 407.7 → 410.6 | +2.1% | 261.3 → 293.2 | +1.5% |
| 25 | 6 | 611.2 → 586.8 | -2.1% | 482.1 → 499.1 | +2.7% |
| 100 | 6 | 1,665.0 → 1,533.1 | -5.6% | 1,383.2 → 1,362.9 | -2.2% |

### Final builds on S3 and BOS

Times are in ms. Each build used its own server, the same SDK and equivalent instrumentation.
Both stores used four fresh-root pairs in alternating order. The [profile](../server/multipart_profile_test.go)
measures from server entry on commit to the start of multipart completion.
This interval includes the head read, view check when needed, and local
plan and conflict checks. The overlap column is a conservative estimate.
Subtract the full check interval from GET plus LIST and clamp at zero.

| Store | Write | Head GET | Views LIST | Checks | Overlap |
|---|---|---:|---:|---:|---:|
| S3 | First | 967.9 → 257.2 | 420.5 → 512.5 | 1,475.8 → 513.7 | 0.0 → 256.3 |
| S3 | Tail | 299.4 → 266.3 | 0.0 → 0.0 | 301.8 → 266.8 | 0.0 → 0.0 |
| BOS | First | 53.4 → 78.6 | 53.2 → 183.9 | 108.4 → 189.6 | 0.0 → 67.1 |
| BOS | Tail | 59.1 → 61.8 | 0.0 → 0.0 | 59.4 → 62.3 | 0.0 → 0.0 |

The [read-only check](../internal/tree/first_sync_test.go) uses the same
client, connection pool and empty prefix for both policies. It runs one
warm-up pair followed by 12 alternating pairs. It excludes part transfers,
file verification and publication. Requests still travel over the network.

| Store | Pairs | Serial ms | Parallel ms | Paired | Parallel faster |
|---|---:|---:|---:|---:|---:|
| S3 | 12 | 501.3 | 263.4 | -48.8% | 12 |
| BOS | 12 | 140.1 | 62.5 | -52.5% | 12 |

| Store | Write | Pairs | Sync | Paired | Outside PUT and read | Paired outside |
|---|---|---:|---:|---:|---:|---:|
| S3 | First | 4 | 14,912.3 → 10,489.4 | -22.5% | 5,251.1 → 3,635.5 | -24.5% |
| S3 | Tail | 4 | 8,391.7 → 5,603.4 | -33.1% | 4,254.2 → 3,467.9 | -23.2% |
| BOS | First | 4 | 18,902.2 → 18,161.6 | +9.0% | 1,291.6 → 1,566.9 | +25.6% |
| BOS | Tail | 4 | 3,651.7 → 4,645.2 | +23.4% | 901.6 → 829.0 | -16.3% |

| Store | Write | Inventory | Plan | PUT | Checks | Complete | Read + hash | Publish |
|---|---|---:|---:|---:|---:|---:|---:|---:|
| S3 | First | 505.5 → 776.7 | 611.3 → 793.1 | 4,935.5 → 4,912.8 | 1,475.8 → 513.7 | 484.6 → 346.3 | 4,725.7 → 2,573.2 | 1,718.0 → 1,163.2 |
| S3 | Tail | 268.1 → 260.9 | 1,783.0 → 1,262.5 | 2,715.9 → 1,560.7 | 301.8 → 266.8 | 353.3 → 380.6 | 1,421.6 → 798.6 | 879.7 → 919.7 |
| BOS | First | 164.9 → 151.2 | 166.6 → 190.7 | 15,738.0 → 13,996.4 | 108.4 → 189.6 | 81.7 → 71.8 | 1,594.2 → 2,456.7 | 310.2 → 261.7 |
| BOS | Tail | 57.7 → 48.0 | 401.9 → 347.2 | 1,801.0 → 3,301.9 | 59.4 → 62.3 | 72.2 → 68.5 | 667.3 → 850.3 | 263.6 → 233.6 |

PUT covers both concurrent parts, any retries and the two local HTTP
transitions around them. Read includes the GET, hashing and close.
Publish is the remaining commit time. Sync also includes the client
scan and local processing. The columns have separate medians. Outside
time subtracts PUT and verification from each sync. It still includes
remote metadata calls. Use the fixed-delay tests to separate scheduling
from WAN variability.

**Interpretation.** On S3, three of four first writes and three of
four edits were faster. The head check improved in all four fresh-root
pairs. A slow baseline head GET accounts for part of this difference.
The warm-pool comparison above measures the change more directly.

On BOS, two of four first writes and two of four edits were slower.
The first-write paired change was +9.0% even though the separate
medians decreased. In pair 2 the PUT interval rose from 9.87 to
60.17 s before the new code ran. In pair 4 the final views LIST took
1.48 s. The complete first-write check rose from 98.5 to 1,501.6 ms.
A cold second connection is a possible cost. The trace does not isolate
connection setup from provider latency. The warm result does not
guarantee a faster first request on a new connection pool.

BOS edits took 23.4% longer by paired median. Pair 4 rose from 2.71 to
15.82 s, including a PUT increase from 1.30 to 12.29 s. Outside PUT
and verification the paired change was −16.3%. Every final edit used
one part upload, one server copy, one 3 MiB verification read and no
views LIST. The fixed-delay controls ranged from −2.2% to +2.7% for edits.
These results verify the transfer budget. Four pairs cannot establish
a latency guarantee, especially on BOS.

### Discarded SDK experiment

A candidate also hashed a single file during the inventory request.
We removed the SDK change. Its isolated 8 MiB scan median rose from
75.7 to 87.9 ms in six pairs. A separate eight-pair test without concurrent
builds or transfers measured 49.8 → 63.7 ms. The scan used `Prepare`.
This experiment changed the local scan and added a cancellation check
to the read loop. The results do not isolate the cost of either change.

The three-build comparison rotates execution order. The two percentage
columns show the previous release change and the experimental change.
The fixed 25 and 100 ms tests did not reproduce the previous cloud slowdowns.

| Delay ms | Write | Sets | 66e5f7b | 29bb99c | Candidate | 66e5f7b → 29bb99c | 29bb99c → candidate |
|---:|---|---:|---:|---:|---:|---:|---:|
| 0 | First | 12 | 162.6 | 179.0 | 167.6 | +7.0% | -8.3% |
| 0 | Tail | 12 | 136.5 | 125.4 | 118.6 | -10.3% | -4.9% |
| 25 | First | 8 | 481.6 | 461.7 | 426.3 | -1.1% | -11.5% |
| 25 | Tail | 8 | 424.6 | 398.9 | 395.3 | -4.0% | +0.3% |
| 100 | First | 6 | 1,646.5 | 1,697.5 | 1,525.3 | +1.3% | -10.0% |
| 100 | Tail | 6 | 1,409.2 | 1,436.1 | 1,338.2 | -1.8% | -3.0% |

On a second run without other task work, the candidate did not give
a consistent tail improvement. Compare the six alternating pairs below
with the final server-only test above.

| Delay ms | First | Paired | Tail | Paired |
|---:|---:|---:|---:|---:|
| 0 | 359.3 → 497.5 | -2.9% | 241.4 → 316.6 | +19.7% |
| 25 | 624.4 → 591.0 | +0.4% | 466.0 → 467.3 | -7.9% |
| 100 | 1,782.3 → 1,593.7 | -10.6% | 1,405.2 → 1,416.8 | +4.5% |

The candidate also ran in six serial pairs per provider. The first four
pairs overlapped some local tests. The last two ran after those tests.
The first attempt of BOS baseline pair 4 failed during tail sync. Cleanup
succeeded. The harness retained the failure stage without its detailed
cause. The table uses the successful repeat on a fresh root.

| Store | Write | Pairs | Sync | Paired | Outside PUT and read | Paired outside |
|---|---|---:|---:|---:|---:|---:|
| S3 | First | 6 | 19,315.7 → 10,496.1 | -34.2% | 6,502.5 → 3,385.9 | -41.4% |
| S3 | Tail | 6 | 8,805.8 → 7,637.3 | -26.5% | 4,544.8 → 3,222.4 | -16.0% |
| BOS | First | 6 | 6,682.6 → 13,295.5 | +28.0% | 782.0 → 931.5 | +0.4% |
| BOS | Tail | 6 | 2,915.8 → 6,577.4 | +53.2% | 773.2 → 822.7 | +5.0% |

The S3 baseline in pair 2 spent 62.3 s on its first PUT interval. Two
parts acquired three connections. The BOS candidate in pair 3 acquired
two connections for one tail part. These counts do not identify a cause.
The serial BOS tail PUT median moved from 1,711 to 4,620 ms.
The median server completion time moved from 68.9 to 67.3 ms.

As a separate check, both builds started together on BOS with different
roots. Four pairs shared the link and competed for bandwidth. One
completion took 20.3 s. The table keeps that sample.

| Store | Write | Pairs | Sync | Paired | PUT | Read + hash | Paired outside |
|---|---|---:|---:|---:|---:|---:|---:|
| BOS | First | 4 | 24,737.2 → 25,410.3 | +0.0% | 17,051.6 → 15,370.2 | 3,578.5 → 3,939.1 | -17.0% |
| BOS | Tail | 4 | 4,943.4 → 6,658.7 | +5.4% | 2,773.6 → 1,885.9 | 1,082.8 → 1,737.7 | +29.5% |

### Repeat the stage comparison

[Raw observations](../bench/results/first-upload-stages.jsonl) label the
discarded candidate as `new` and its baseline as `base`. Final tests use
`finallive` and `referencelive`. Use the same test files and the shared
`TaggedWriter` interface on both builds. The oldest control needs only
the loopback test. All comparisons use Go 1.27 on Windows amd64.

```sh
PACKFS_TEST_RTT_MS=25 go test -count=1 -run '^TestFirstUploadControl$' -v ./server
go test -run '^$' -bench '^BenchmarkFirstUploadScan$' -benchtime=500ms -count=6 ./server
```

For the cloud tests use the [provider settings](#repeat-the-profile)
with strict verification. To repeat the read-only check, also set
`PACKFS_TEST_GROUP` to a fresh 32-digit lower-case hex value. Run
`PACKFS_TEST_FIRST_HEAD=1 go test -count=1 -v -run '^TestCloudFirstHead$' ./internal/tree`.
The check only issues GET and LIST on a random child of that group.

All 48 complete two-write cloud trials removed their own objects.
The failed baseline attempt also reported successful cleanup.
Both test prefixes listed zero objects. BOS reported zero incomplete
multipart uploads. S3 denied listing pending uploads and object versions.
We cannot independently exclude a noncurrent version or an unknown upload ID.

## Multipart completion and verification

**A tail edit now reads 3 MiB instead of 8 MiB.** Both providers copied
5 MiB on the server and received 3 MiB from the client, before and after.
The previous verifier reused a checkpoint only for 64 MiB parts. The new
one resumes at the actual byte offset for regular 5–64 MiB parts aligned
to a SHA-256 block. Strict verification checked the remaining part hashes,
total length and full-file SHA-256. No existing file has to be rewritten.
A file without a usable checkpoint gets a full check on the next upload.

**A new file still requires one full read by default.** The server cannot
verify the writer's full SHA-256 from part ETags or CRC32. For explicitly
[trusted writers](design.md#multipart-verification), the provider checked
CRC32 and PackFS read zero payload bytes in both versions. BOS still used
HEAD to confirm the length. Native S3 confirmed the requested size and
returned the matching full checksum. This saved one HEAD per commit.
Custom endpoints and incomplete or lost replies still require HEAD.

### Live measurements

[Raw trials](../bench/results/multipart-profile.jsonl) compare
[66e5f7b](https://github.com/wolvever/packfs/commit/66e5f7b30064ecf6d4c85e4d765c960256bb3f24)
with this change on Windows amd64. The SDK called a local server and sent
signed parts directly to real storage. Each fresh root received 8 MiB
in two parts (5 + 3 MiB), then a one-byte edit in the last part.
After each timed sync the test downloaded the pinned revision and
checked the bytes and the digest. Four pilot trials are excluded.
Each provider and policy used alternating build order. The strict rows
include a fourth pair in reverse order because initial times varied.

Values are separate medians in milliseconds, before → after. Sync includes
the client scan, planning, transfer and commit. Commit includes provider
completion, verification and revision publication. Complete includes any
provider retries. Read includes the GET, hashing and close. HEAD measures
the checksum metadata request. The last column is the median of the paired
sync changes. The ratios can differ from ratios of column medians.

| Store | Policy | Write | Pairs | Complete | Read + hash | HEAD | Commit | Sync | Paired sync |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|
| BOS | Strict | first | 4 | 65.1 → 69.7 | 1,745.1 → 3,608.1 | — | 2,215.5 → 4,495.5 | 6,345.5 → 11,288.4 | +7.1% |
| BOS | Strict | tail | 4 | 65.6 → 72.0 | 1,336.3 → 748.2 | — | 1,669.8 → 1,227.9 | 4,408.9 → 4,371.1 | -17.0% |
| BOS | CRC32 | first | 3 | 58.6 → 64.9 | — | 44.4 → 52.3 | 500.0 → 639.4 | 8,003.2 → 9,215.4 | +15.1% |
| BOS | CRC32 | tail | 3 | 69.6 → 63.3 | — | 53.9 → 50.4 | 390.0 → 355.4 | 2,590.6 → 2,627.8 | +1.8% |
| S3 | Strict | first | 4 | 341.3 → 382.1 | 3,380.2 → 2,398.2 | — | 5,523.1 → 5,449.9 | 11,009.5 → 12,052.8 | +28.8% |
| S3 | Strict | tail | 4 | 329.7 → 334.7 | 1,840.2 → 604.0 | — | 3,311.2 → 2,110.6 | 6,861.3 → 5,290.2 | -17.4% |
| S3 | CRC32 | first | 3 | 380.5 → 341.8 | — | 279.9 → 0.0 | 2,668.7 → 2,222.0 | 7,276.8 → 6,704.8 | -5.6% |
| S3 | CRC32 | tail | 3 | 329.8 → 331.5 | — | 246.2 → 0.0 | 1,618.5 → 1,406.0 | 4,090.4 → 4,173.0 | +2.0% |

Strict tail verification improved in all eight pairs. Paired read time fell
48.0% on BOS and 58.9% on S3. Commit time fell 37.4% and 32.7%.
Client bytes did not change. The server saved 5 MiB per edit (62.5%).

First uploads still regressed by paired median. BOS completion changed by
only 4.6 ms between medians. The same full read ranged from 1.10 to 15.02 s
in the new build. Two BOS first writes were faster and two slower. The
time outside commit ranged from 2.26 to 49.41 s across both builds. On S3,
three first writes were slower. Those three also took longer outside commit.
The first write still sends two parts and reads one full object. These
samples show substantial transfer variance. They do not isolate a code
cause for the first-write regression or establish a first-write speedup.
The trusted BOS path used the same requests in both builds.

### Isolating verification

- In six alternating local pairs, the same 8 MiB memory-backed verifier
  took 20.33 → 18.09 ms at the median. The old build used the original
  verifier with the same benchmark loop. Five separate runs of the new
  code took 19.26 ms for the full file and 7.07 ms for the tail.
  The CPU was an i5-1335U with four Go workers. The local cost does
  not explain multi-second changes in network reads.
- A separate 8 MiB GET probe compared a single read to two concurrent
  4 MiB ranges. BOS took 1,772/3,013/1,115/1,125 ms with one read and
  5,180/4,641/1,431/1,079 ms with two. S3 took 2,370/1,772/1,393/1,942 ms
  and 1,862/1,851/1,134/1,713 ms respectively. The server keeps a single
  ordered stream. Splitting a read adds a request and slowed three BOS pairs.
- The byte counts cover planned successful transfers and bytes read by the
  verifier. They exclude transport retries and the separate download checks.
  The tests use independent random prefixes under one test group. The
  trials removed 288 objects. Both listings were empty after cleanup.
  BOS reported zero pending uploads. Every known upload completed, but S3
  denied listing pending uploads and object versions. The checks cannot
  exclude a noncurrent version or an unknown upload ID.

### Repeat the profile

Run the [cloud test](../server/multipart_profile_test.go) with the usual
test bucket, region or endpoint and credentials in the environment. Use
a dedicated prefix. Set `PACKFS_TEST_STORE` to `bos` or `s3` and
`PACKFS_TEST_MULTIPART=profile`. Run once with `PACKFS_PROFILE_TRUSTED=0`
and once with `1`. Each run emits two `MP_RESULT` records in microseconds.
The optional `PACKFS_TEST_GROUP` accepts 32 hex digits. Each trial adds its
own random subdirectory and removes only that subdirectory.

```sh
go test -count=1 -run '^TestCloud$' -v ./server
go test -run '^$' -bench '^BenchmarkMultipartVerify$' -count=5 ./internal/tree
```

## Live CLI transfers on S3 and BOS

The comparison uses [main at 3da921a](https://github.com/wolvever/packfs/commit/3da921ab71f6cda69f8b7312125c9312b039d647)
and the binaries in this change. Each CLI used its matching server.
The old CLI requires the former sync routes and the ZIP format query.
The results include client and server changes. The [earlier local
comparison](#three-transfer-commands) isolates the CLI command changes.

### Release measurements

The table shows four complete S3 pairs and eight BOS pairs. The
first two BOS pairs varied widely, so the test kept those measurements
and added a second four-pair block. Local verification ran during the
first block. Times are medians in
milliseconds. For each pair, divide the new time by the old time, then
subtract one. The percentage is the median of those changes. It can
differ from the change between the two time columns. Negative means
faster. Sum the ten timed commands in each trial before taking the median.

| Operation | S3 main | S3 new | Paired | BOS main | BOS new | Paired |
|---|---:|---:|---:|---:|---:|---:|
| Upload directory | 5,218.0 | 4,536.8 | -11.4% | 1,229.7 | 1,135.5 | -11.6% |
| Sync unchanged | 330.0 | 330.5 | +0.7% | 116.6 | 119.3 | +2.3% |
| Download directory | 2,042.3 | 1,227.7 | -38.1% | 504.3 | 350.7 | -29.6% |
| Push one edit | 3,218.7 | 2,932.7 | -8.4% | 740.0 | 694.1 | -11.1% |
| Pull one edit | 1,102.1 | 854.8 | -22.6% | 290.4 | 255.7 | -14.2% |
| Save historical ZIP | 326.6 | 330.9 | +2.8% | 123.1 | 121.6 | +0.5% |
| Merge ZIP | 3,803.3 | 1,787.9 | -52.7% | 808.4 | 395.6 | -46.3% |
| Replace directory | 1,848.0 | 1,455.7 | -21.0% | 453.9 | 385.9 | -17.7% |
| Upload 8 MiB in two parts | 7,703.8 | 7,262.1 | -4.0% | 4,054.7 | 3,858.9 | +5.8% |
| Read 8 MiB | 3,539.7 | 3,203.6 | -9.7% | 1,554.1 | 1,308.7 | -7.1% |
| Sum per trial | 28,872.2 | 24,316.6 | -15.8% | 10,240.7 | 9,055.5 | -7.3% |

The ten commands took 15.8% less time on S3 and 7.3% less on BOS
by paired median. The largest improvements came from ZIP merge and
directory checkout. ZIP merge improved in all 12 pairs. Directory
checkout improved in 11. The small increases on unchanged sync and
historical ZIP reads did not require extra requests.

BOS multipart upload was 5.8% slower by paired median even though
its separate medians fell. The first four pairs ranged from +1% to
+126%, the next four from −33% to +34%. The faster code path for
missing destinations removed a request. The separate measurements
below still show a small paired slowdown. Do not assume a speedup
for every operation or network.

### What changed

- A first write used to read the new head back to get a precondition.
  S3 and BOS can return the ETag on the conditional PUT. The server
  uses that value when present. If absent, it still checks the stored
  bytes. A concurrent writer must still pass the conditional write.
- A server can reuse an immutable upload plan and the revision view
  that it just published. The [request count tests](../internal/tree/view_cache_test.go)
  measure zero storage GETs for the local plan and one on a cold node.
  Opening the revision takes one GET on a warm node and two on a cold
  node. Both check the current head for retention.
- A small ZIP merge used a staged upload followed by publication.
  [PATCH](design.md#http-v2) applies a ZIP of up to 1 MiB in one request
  when the base revision is supplied. Without a base, the CLI reads
  it first. A failed merge never becomes a directory replacement.
  The CLI buffers small ZIPs to replay the same bytes and write key.
  [Tests](../cmd/packfs/zip_merge_test.go) simulate an HTTP 500 after
  publication and verify that a retry creates no second revision.
- After these changes, a four-pair check still showed a **16.2%**
  slowdown on BOS directory downloads. Both clients requested metadata,
  a list and content in sequence. The SDK now uses the first list
  response to identify a directory, regular file or empty directory.
  Content stays pinned to the listed revision. This removes one round
  trip for the test directory. For the next four pairs, the paired
  change was **−33.0% on BOS** and **−36.5% on S3**. The release build
  also rejects incomplete listings before deletion and protects files
  created after the initial scan.

### Separate read measurements

A loopback relay timed each upstream GET with the listing build. Each
side uploaded the same fixture once. After one warm-up pair, the test
alternated the first client for 12 pairs. Each command started a new
process. Unchanged sync reused the index. Each directory download wrote
a new destination. The ZIP used the original revision. The relay buffered
each response, so compare the two sides within this table only.

Arrows show main to new. HTTP time covers the relay request through the
last response byte, including server and storage work. Other time is the
per-command remainder, including process startup, loopback and disk work.
Each column has its own median. GET counts are client requests to PackFS.

| Store | Read | Pairs | GETs | CLI ms | HTTP ms | Other ms | Paired CLI |
|---|---|---:|---:|---:|---:|---:|---:|
| S3 | Sync unchanged | 12 | 1 → 1 | 334.6 → 335.5 | 260.8 → 257.2 | 74.8 → 71.0 | +0.7% |
| S3 | Download directory | 12 | 3 → 2 | 950.2 → 695.9 | 800.6 → 541.4 | 146.0 → 139.9 | -27.7% |
| S3 | Save historical ZIP | 12 | 1 → 1 | 344.2 → 349.0 | 274.2 → 263.1 | 73.7 → 82.7 | +1.0% |
| BOS | Sync unchanged | 12 | 1 → 1 | 144.2 → 134.8 | 53.0 → 48.4 | 91.8 → 80.8 | -7.1% |
| BOS | Download directory | 12 | 3 → 2 | 432.1 → 290.3 | 180.7 → 109.1 | 236.6 → 183.6 | -30.7% |
| BOS | Save historical ZIP | 12 | 1 → 1 | 160.6 → 151.2 | 62.6 → 57.4 | 95.8 → 88.6 | -1.3% |

For directory downloads, the response body total fell only from 71,353
to 71,311 bytes. The time saved comes mainly from removing a round
trip. Unchanged sync returned 61 bytes and used one request on both
builds. The earlier S3 cache run showed +8.3% for that operation.
The repeated check showed +0.7%. A pinned ZIP returned 39,533 bytes
on both builds. These short reads still include process and network
variance. The test does not establish that every small timing change
comes from the code.

### Unchanged sync and multipart controls

After adding the local file protections, four pairs showed +2.7% on
S3 and +3.3% on BOS for unchanged sync. We repeated the command
directly, without the relay, on an existing upload. Each side kept
the same source, cache and revision. After one warm-up pair we measured
24 alternating pairs per store. No command sent file data or changed
the revision.

| Store | Main ms | New ms | Paired | Faster pairs |
|---|---:|---:|---:|---:|
| S3 | 322.7 | 318.9 | −0.8% | 16/24 |
| BOS | 117.9 | 111.5 | −5.6% | 16/24 |

The BOS multipart check found a duplicate path check. A new destination
returned no children, so the SDK sent a stat and got HTTP 404. The server
now reports `missing: true` when its lookup confirms absence. The SDK
still checks the pinned revision on older or cached lists without that
field. The direct provider upload, two part sizes and verification policy
did not change.

| BOS 8 MiB upload | Requests to PackFS | Main ms | New ms | Paired |
|---|---|---:|---:|---:|
| Before the missing-path change | 4 → 4 | 3,532.8 | 3,622.0 | +7.6% |
| Release, total | 4 → 3 | 3,801.3 | 3,700.5 | +1.9% |
| Release, PackFS HTTP | 4 → 3 | 1,554.7 | 1,530.9 | +3.7% |
| Release, remainder | — | 2,124.3 | 2,168.4 | +0.1% |

The removed stat cost 65.9 ms at the median. Publication, including
multipart completion and verification, still dominated PackFS HTTP time
(1,209.0 → 1,311.9 ms). The release paired changes ranged from −17%
to +9%. Removing the extra GET is reproducible. A wall-time improvement
for this operation is not established.

The relay recorded the PackFS requests for six alternating pairs after
one warm-up pair per build. Each side uploaded to a fresh path in an
existing root. The first and last round trips also verified the bytes.
The remainder includes direct provider PUTs, hashing, process startup
and local work. It cannot isolate provider time. In the raw records each
multipart sample contains wall ms, a list of upstream times in ms and
the corresponding HTTP methods.

### Method and raw data

Windows amd64, Go 1.27.0, four Go processors, S3 in `us-west-2` and BOS
in Beijing. The CLI connected to a local server. Both servers used real
object storage with separate disposable prefixes. For the old server,
only the hard-coded namespace and startup probe prefix changed.
The full trials alternated the first client and used new roots, source
directories, destinations and local caches. No warm-up pair was dropped.
The ten commands include process startup. Setup, extra content checks
and fixture generation were outside the timers.

The [runner](../bench/compare_transfers.py) creates 256 files of 4 KiB
in 16 directories. It verifies the downloaded bytes, one edit in each
direction, zero bytes sent on unchanged sync, a pinned ZIP, preservation
of an extra file on merge and its removal on replacement. It also checks
a two-part upload of 8 MiB (5 + 3 MiB) and the SHA-256 of the download.

The [raw records](../bench/results/cloud-cli-transfers.jsonl) contain
complete pairs. Each phase has its own pair numbers. The binary IDs
are the first 16 hexadecimal digits of SHA-256.

| Phase | CLI | Server | Scope |
|---|---|---|---|
| Main | `488a5196257cc4ff` | `9784356fef3e51ff` | Baseline for all phases |
| `pilot` | `255b4abb5dfec253` | `f5dfe7c09c0279ba` | One pair per store, with overlapping runs |
| `cache` | `35f472ec3f2a02b6` | `ee95a3f71a8781a4` | Four S3 pairs after the cache, ETag and PATCH changes |
| `replay` | `22877fbd643a5a11` | `ee95a3f71a8781a4` | Four pairs per store with replayable ZIP bodies |
| `listing`, `profile` | `bacdbdf7c5c56e81` | `c1577d5e916dae2b` | Four full pairs and 12 read pairs per store |
| `safety`, `unchanged`, `multipart_before` | `cc0fa46d14469cc4` | `d877e9e73dde2a4a` | Response validation and local write protection |
| `release`, `multipart` | `d24101638366771c` | `cc00960534b616b9` | Skip the second check on a missing path |

Each read profile sample lists wall ms, HTTP ms, GET count and response body
bytes, in that order. The full rows contain wall times in ms. No
completed pair was removed. One S3 startup probe failed before timing.
One S3 cache trial returned HTTP 500 on ZIP replacement before the
replay fix. The cause of the 500 was not established. The runner stopped
that trial and used a fresh prefix for the next pair. The first BOS
multipart probe stopped during warm-up. Its assertion rejected the
expected 404 from a stat on a new path. The next run accepted 404 only
for that check.

Cleanup matched 42 S3 and 71 BOS multipart plans to completed objects.
The cleanup tool removed 941 S3 objects and 1,070 BOS objects. Both
prefixes listed zero visible objects after deletion. BOS reported no
pending multipart uploads. S3 denied multipart and version listing.
The checks cannot rule out an unrecorded upload or a noncurrent
object version on S3.

To repeat the full comparison, start two local daemons with the same
temporary service token. Set `PACKFS_TOKEN` in the runner environment.
Keep cloud credentials in the server processes. Use eight pairs for BOS. Use isolated test buckets
or prefixes. On the base server, change both occurrences of the fixed
namespace in `cmd/packfsd/main.go` before starting it on a shared bucket.
Set the new server's `-prefix` separately. The script removes local
trial files. Stop the servers and remove the test objects and any
incomplete multipart uploads from both prefixes after the run.

```sh
python bench/compare_transfers.py --before "$OLD_CLI" --after "$NEW_CLI" \
  --before-url http://127.0.0.1:7881 --after-url http://127.0.0.1:7882 \
  --legacy-before --no-warmup --pairs 4 --scratch "$SCRATCH"
```

## Three transfer commands

The [local CLI comparison](../bench/compare_transfers.py) ran the old and
new clients against the same disk server on Windows amd64. The baseline
was the local v2 working tree just before the command changes. The first
16 SHA-256 digits are `1415a5a637e7a221` for the baseline CLI,
`255b4abb5dfec253` for the final CLI and `f5dfe7c09c0279ba` for the
final server. Both clients used Go 1.27.0 and four Go processors.
This run did not measure S3 or BOS.

Each build got a fresh root, checkout and index. The test alternated
which build ran first and discarded a warm-up pair. The final 24 pairs
used 256 files of 4 KiB each in 16 directories and an 8 MiB binary.
Elapsed time includes CLI startup. Verification and setup ran outside
the timers. The test checked file bytes, ZIP members, the exact merge
and replacement trees, zero writes on unchanged sync and two upload
parts of 5 MiB and 3 MiB.

Times are medians in milliseconds. The paired change is the median of
the 24 individual ratios minus one. Negative means faster. The range
uses the seventh and eighteenth sorted changes. These order statistics
give a 97.7% interval for the median if pairs are independent.

| Operation | Before (ms) | Final (ms) | Paired change | Interval |
|---|---:|---:|---:|---:|
| Upload directory | 436.61 | 433.68 | 0.0% | −5.0% to +5.8% |
| Sync unchanged | 74.81 | 72.85 | +1.1% | −5.7% to +11.4% |
| Download directory | 147.09 | 151.86 | +2.4% | −8.4% to +9.6% |
| Push one edit | 137.14 | 135.72 | −3.0% | −9.7% to +8.8% |
| Pull one edit | 88.33 | 93.70 | +2.5% | −2.9% to +10.8% |
| Save historical directory ZIP | 80.90 | 76.89 | −5.5% | −10.3% to +0.2% |
| Merge ZIP | 153.14 | 155.79 | −1.7% | −6.4% to +11.6% |
| Replace with ZIP | 87.04 | 86.87 | +0.4% | −5.2% to +10.0% |
| Upload 8 MiB in two parts | 259.17 | 258.98 | +1.5% | −4.8% to +6.3% |
| Read 8 MiB | 155.32 | 146.66 | +0.5% | −11.6% to +13.3% |
| Sum of timed operations per trial | 1,644.40 | 1,638.44 | −1.3% | −4.7% to +5.6% |

All intervals include zero, so small regressions remain possible.
The [raw pairs](../bench/results/cli-transfers.jsonl) include the initial
12 pairs, 20 pairs after removing the directory stat and 24 final pairs.
The first run measured +6.9% on ZIP download. Checking the content type
and revision on the GET response removed one request for a non-root
directory. The next run measured −4.4%. The final path also checks the
ZIP end record before replacing a local file. The large-file read varied
from +6.7% to −11.3% to +0.5% across the three runs. The signed object
transfer and retry code did not change.

A separate local test used two server processes sharing a disk store.
It verified a 65 MiB stored ZIP member across two parts, merge and
replacement, empty directories, historical reads, expiry and restore.
ZIP member CRCs and the downloaded binary's SHA-256 matched.

To repeat, build both clients and one server. Use an existing private
scratch directory with space for the disposable stores. Omit
`--legacy-before` when both clients have the three transfer commands.

```sh
python bench/compare_transfers.py --before "$OLD_CLI" --after "$NEW_CLI" \
  --server "$PACKFSD" --scratch "$SCRATCH" --legacy-before --pairs 24
```

## SDK workspace capture

[BenchmarkWorkspaceCapture](../sdk/workspace_test.go) measures local
staging and release of 100 files of 4 KiB each. It excludes network
transfer and commit. These are current Windows measurements with no
paired baseline. Each value is the median of three runs of five iterations.

| Input | ms/op | Allocated B/op | Allocations/op |
|---|---:|---:|---:|
| Copy the workspace | 95.729 | 740,814 | 6,039 |
| Copy one named change | 5.905 | 32,105 | 233 |
| Borrow a sealed directory | 0.100 | 1,072 | 7 |

The last case requires a caller-owned immutable directory. It excludes
the cost of creating that directory. See [workspace consistency](user-manual.md#capture-a-workspace).

## Revision and transfer checks

Windows amd64, Intel Core i5-1335U, Go 1.27.0, four Go processors.
The table shows the median of three runs with five iterations per run.
These short local checks cover [record decoding](../internal/tree/metadata_test.go),
[store operations and selection](../server/metadata_bench_test.go) and
[unchanged sync](../server/optimized_test.go). They have no paired baseline.
The earlier S3, BOS and cross-tool results below describe their original builds.
Historical measurements of persistent ZIPs and named snapshots apply only
to those builds. The current export benchmark streams a retained revision to
the caller. It creates no additional storage objects.

| Operation | ms/op | Allocated B/op | Other measurement |
|---|---:|---:|---|
| Decode head with 32 receipts | 0.148 | 8,209 | 6,442 record bytes |
| Decode page map for 200,000 files | 1.097 | 84,921 | 34,951 record bytes |
| Decode compressed page map | 1.557 | 159,275 | 10,596 record bytes |
| First 4 KiB write | 87.933 | 46,108 | 4,096 payload bytes stored |
| Change one byte in a 4 KiB file | 44.873 | 59,747 | 4,096 payload bytes stored |
| Repeat identical 4 KiB write | 41.110 | 36,625 | 0 payload bytes stored |
| Read history | 5.474 | 21,374 | 1 store read |
| Mixed file selection | 20.107 | 1,970,793 | 82,778 wire bytes |
| Unchanged root, prepared inventory | 3.452 | 65,673 | 1 HTTP request |

The compressed map used 70% fewer bytes and took 42% longer to decode.
The map lists page ranges. Decoding it does not load 200,000 entries.
Payload counts exclude metadata and the client request body. The unchanged
sync excludes the local scan. The [reuse test](../server/revision_reuse_test.go)
checks that an edit shares unchanged data and creates no full ZIP.

```sh
GOMAXPROCS=4 go test -p=1 ./internal/tree ./server -run '^$' \
  -bench '^Benchmark(Metadata|SmallContent|MixedSelection|RootSync)$' \
  -benchtime=5x -count=3 -benchmem
```

## Metadata and checkout review

[Measured trials](../bench/results/metadata-review-windows.jsonl) · [Benchmarks](../server/metadata_bench_test.go) · [Publication and recovery](design.md#publication)

Windows amd64, Intel Core i5-1335U, Go 1.27.0, six Go processors. Compare
`4d08864` with the reviewed code using the same benchmark source. The
original binary used a Go overlay for the production files from that commit.
These runs used local disk, loopback HTTP and an in-process HTTP recorder.
They do not measure S3 or BOS latency.

### Median time and allocation

Each value is the median of per-trial means. Allocated bytes include temporary
objects and differ from peak memory. Directory operations start after the
head and view load. They end before publication, with a fresh page cache.
The subtree case places all 100,000 files under one directory. A partial
subtree can require more page reads. Root clearing changes the transaction
in memory. Saving the revision and collecting unreachable objects take
additional time.

| Operation | Original ms | Updated ms | Original B/op | Updated B/op | Work per operation |
|---|---:|---:|---:|---:|---|
| Reject nonempty directory | 1044.871 | 1.555 | 164,404,229 | 514,602 | 196 → 1 read |
| Clear root in memory | 1885.567 | 0.004 | 179,318,197 | 16 | 196 → 0 reads |
| Remove subtree | 1044.798 | 1.760 | 191,412,210 | 653,973 | 196 → 1 read |
| 10,000 changes, one page | 111.267 | 46.565 | 20,280,880 | 14,031,970 | 1 HTTP request |
| 10,000 changes, ten pages | 901.684 | 39.453 | 79,292,637 | 7,945,037 | 10 HTTP requests |
| 250 named deletions | 1111.682 | 45.757 | 5,200,200 | 846,512 | 252 → 3 HTTP requests |
| First write, measured store | 15.940 | 37.154 | 58,096 | 44,008 | 1 → 2 reads |
| First write, native disk | 30.097 | 43.322 | 62,941 | 43,660 | Extra empty head write |
| Edit, measured store | 39.627 | 31.023 | 83,306 | 58,759 | 4,096 payload bytes |
| Identical write, measured store | 34.723 | 26.591 | 72,352 | 39,152 | 4,096 → 0 payload bytes |
| History list | 2.632 | 2.463 | 21,494 | 20,720 | 2 → 1 cold reads |
| Mixed selection, 2,560 files | 10.678 | 5.861 | 3,269,312 | 1,568,927 | 318,320 → 82,778 body bytes |

- Change pages include HTTP and SDK decoding of all 10,000 additions. Both
  limits return the same paths. The cache warms across the timed iterations.
  Do not use the difference between the two updated page sizes to choose
  a default. The measured ranges overlap.
- Named deletion includes checking 250 missing local leaves and committing
  one revision. One list page covers this fixture. Scattered names outside
  that page still need individual checks.
- The mixed response contains 2,559 packed files and one standalone file.
  The benchmark records server response generation and body length. It
  excludes network transfer and writes to the destination.
- The small write cases use a 4 KiB file. An identical write still reads
  and verifies the input and publishes a revision. The upload byte counter
  measures writes to payload objects only.
- History lists one retained revision through HTTP. A cold read now uses
  the head alone. With a warm view cache both builds usually need one read.
  The difference in elapsed time is small relative to the observed spread.

### First publication cost

A first write now reserves a recoverable empty head after the data and pages
are durable. Without it, a failure after writing the first view left a root
that rejected all further writes. A missing head with existing views still
requires operator recovery. Keep this distinction even when optimizing the
first write.

The measured store wraps disk and must read the opaque storage tag after
reserving the head. Native disk derives the tag from the bytes it just wrote.
The extra conditional write still increased the native first-write median
from 30.10 to 43.32 ms. The original trials ranged from 20.76 to 47.97 ms,
and the updated trials from 34.45 to 67.81 ms. Recheck the cost on each
production backend. The new direct write path overlaps payload and page
storage. It waits for both before reserving or publishing a head.

The complete Go suite and `go vet ./...` passed. All 15 new regression
tests passed in each of 20 repetitions on Windows. The simulated object
store campaign passed with 200 deterministic seeds. The runs used no live S3 or BOS bucket.
CGO was disabled on Windows. The race detector was not run.

### Profiles and repeatability

CPU and allocation profiles include setup, while the benchmark timer
excludes it. The original metadata suite spent 48.9% of sampled CPU time
in page loading and 34.8% in page byte reads, which overlap. The largest
flat allocation was `Tx.Scan` at 1,526 MiB across the profiled run. The
updated run moved most of the remaining cost to Windows calls and JSON
processing. System calls accounted for 44.2% of CPU samples. JSON decoder
buffer growth and reflection slice growth accounted for 53.2 and 47.8 MiB
of sampled allocations. These are targets for a later SDK decoder study.

For the metadata suite use three trials of three operations with both
profiles enabled. For small writes, history and mixed selections use five
pairs of ten operations, alternating which build goes first. Run the native
disk check in five pairs of 15 operations. Use the same scratch volume for
both builds and separate output names for each profile.

```sh
go test -c -o server.test ./server
./server.test -test.run '^$' -test.cpu 6 -test.benchmem -test.benchtime 3x -test.count 3 \
  -test.bench '^Benchmark(DirectoryRemove|ChangePages|NamedDeletes)$' \
  -test.cpuprofile meta.cpu -test.memprofile meta.mem
./server.test -test.run '^$' -test.cpu 6 -test.benchmem -test.benchtime 10x \
  -test.bench '^Benchmark(SmallContent|MixedSelection)$'
./server.test -test.run '^$' -test.cpu 6 -test.benchmem -test.benchtime 15x -test.bench '^BenchmarkFirstDisk$'
go tool pprof -top -cum server.test meta.cpu
go tool pprof -top -alloc_space server.test meta.mem
```

### Review log

| Round | Decision and check |
|---:|---|
| 1 | Capture the baseline on `4d08864`. Count reads, HTTP requests, object bytes and response bytes separately. |
| 2 | Preserve files across a case-only rename on a case-insensitive volume. Check the saved bytes after pull with deletion. |
| 3 | Rename parent folders first. Check a child removal and a second pull with zero changes. Respect `NoClobber` for case aliases. |
| 4 | Let verified single-file checkout read an archive after its source revision expires. Keep length and digest checks. |
| 5 | Reserve an empty head only after page writes succeed. Test failed page writes and a retry after an orphan view. |
| 6 | Resolve concurrent completion against the retained receipt. Test two callers, a lost success reply and a changed request with the same token. |
| 7 | Check native v2 batch removals after receipt lookup. Test an expired base, a missing name and a directory. |
| 8 | For 16 or more missing leaves, read one bounded recursive page. Check names beyond it individually. Test sparse and mixed events. |
| 9 | Stop after one child when rejecting a nonrecursive remove. Count reads on a cold tree. |
| 10 | Clear the root by detaching the page map. Check counts after a new insertion. |
| 11 | Detach covered immutable pages. Test mixed boundary edits, both count strategies and reads from the old revision. Skip descendant scans for file copies. |
| 12 | Merge sorted changes by path. Check a scope such as `/a` next to `/a.txt` and interleaved removals and additions. |
| 13 | Resume after the last emitted path. Test four page sizes and a one-row read limit. |
| 14 | Cancel sibling reads on error. The first concurrent implementation waited for a timeout. Keep the existing failure and overlap tests. |
| 15 | Size change results from the net change in root counts. Compare allocation profiles on 10,000 additions. |
| 16 | Stream mixed stored, compressed, raw and empty files. Check file contents after checkout and measure response bytes. |
| 17 | Keep direct writes up to 64 KiB in memory. Test the exact threshold, one byte above it and a larger body. |
| 18 | Reuse identical verified content. Check revision parents and count bytes written to upload objects. |
| 19 | List history from retained receipts and avoid cloning recent receipts for a lookup miss. Check the number of object reads. |
| 20 | Overlap content and metadata writes within the four-write budget. Check failure before publication, run the suite and compare both binaries again. |

## BOS small-file pull follow-up

[Raw measurements](../bench/results/bos-small-pull-review.jsonl) · [Earlier v2 comparison](#file-api-v2-and-native-transfer-compatibility)

The earlier BOS median rose from 22.27 to 30.56 s across two pairs.
In the slower pair, the change listing handler alone rose from
0.71 to 17.44 s. One metadata page read rose from 0.46 to 14.28 s,
and the pack read rose from 4.19 to 10.60 s. Those are wall times
inside read stages. They include provider, network and host
scheduling time. The time after the last HTTP handler finished fell
from 7.63 to 4.77 s. The initial checkout also slowed in the same
trial, before any application of the edited files.

Both builds used the v1 change listing and selection stream.
The v2 routes did not run. The SDK selection reader and the tree's
v1 page and pack readers were identical. The profile build adds
the same counters to both code copies.

### Matched rerun on S3 and BOS

The [older writer](https://github.com/wolvever/packfs/commit/67602288423c5b9ff5481a7290d31ae765ebd69d)
created both revisions once per provider and workload. The readers
used those same revisions, a fresh 64 MiB server cache and a checked
base checkout. We alternated the Windows process order. Every
included run verified the final tree and a repeat with zero
file payload. Smaller values in the paired column mean a shorter
pull on the updated build.

| Provider and update | Pairs | Median before → after | Median paired change | Updated faster |
|---|---:|---:|---:|---:|
| BOS · 2,560 files | 4 | 26.71 → 24.19 s | −17.3% | 3/4 |
| S3 · 2,560 files | 4 | 24.55 → 29.05 s | +12.4% | 0/4 |
| BOS · 12 MiB TAR | 2 | 433.5 → 411.8 ms | −2.3% | 1/2 |
| S3 · 12 MiB TAR | 2 | 2,204.8 → 1,450.5 ms | −25.1% | 1/2 |

The ordinary small pull used six object GETs, two HTTP requests,
2,448,984 HTTP body bytes and 2,018,728 file payload bytes. The TAR
control used five object GETs, one HTTP request and 363,461 HTTP
body bytes, including 363,285 bytes of delta payload. In S3 small
pair 3, two metadata GETs returned zero bytes before a retry.
That run took 39.80 s and added two GET attempts, one HTTP request
and 61 HTTP body bytes. The file payload stayed the same. The table
includes its elapsed time. Two other S3 attempts failed during a
repeat after the pull. We recorded those attempts separately.
A bounded retry completed verification for each affected pair.

The BOS result did not reproduce the earlier slowdown. S3 took
longer in each small-file pair, but the slower stage changed.
One pair spent longer on listing and selection setup. The third
lost 23.07 s to the failed listing attempt. The fourth spent
5.73 s more applying the files. No single stage slowed in all
four pairs.

| Instrumented stage | BOS baseline → v2 | S3 baseline → v2 |
|---|---:|---:|
| Longest page body read, ms | 437.1 → 248.9 | 552.0 → 551.0 |
| Pack body read, ms | 1,250.6 → 2,004.1 | 927.8 → 782.4 |
| Active loopback body reads, ms | 61.0 → 144.2 | 181.4 → 133.4 |
| File worker queue wait, s | 24.24 → 17.60 | 16.93 → 16.06 |
| Rename time summed across workers, s | 65.02 → 44.24 | 36.40 → 37.34 |

Stage values are independent medians for the 2,560-file pulls.
Workers and storage reads overlap. A long HTTP streaming span can
include time spent waiting for the local file workers. In one BOS
smoke, the pack drained in 0.30 s and the client spent just 19 ms
inside response reads. It spent 16.02 s waiting to enqueue file
work. Rename and close accounted for 56.61 of 64.35 cumulative
worker seconds. This explains why a fast pack read can still
end in a slow Windows checkout.

In separate controls, the same v2 binary ran twice on each
provider. BOS moved from 20.59 to 18.00 s (−12.6%), even though
its pack read grew from 0.60 to 3.93 s. S3 went from 21.67 to
19.09 s (−11.9%). Requests and bytes stayed the same in both
controls. The controls are separate from the paired comparison.

The combined evidence did not isolate a production v1 regression
from the v2 changes. The native reader and its bandwidth savings
remain in place. The S3 elapsed-time increase remains an observation
from this run.

### Fixed-rate control

[`BenchmarkPullSingleUpdate`](../server/pull_bench_test.go) applies
the same 2,560 edits in one revision. It runs with a fresh server cache
and a verified base checkout before each timed pull. The Linux tmpfs
store adds 25 ms per GET and delivers pack bytes at 4 MiB/s. This
removes provider latency and Windows file operations from the comparison.

Both builds used the same benchmark source, Codex TAR and four Go
workers. We ran 12 alternating pairs with three iterations each.
The second round reversed the starting order. Every run verified
all 4,096 output files.

| Metric per pull | Baseline | Updated |
|---|---:|---:|
| Median elapsed ms | 755.77 | 767.89 |
| Median allocated bytes | 48,447,091 | 48,242,751 |
| Median allocations | 151,412 | 151,427 |
| File payload bytes | 2,018,728 | 2,018,728 |

The updated elapsed median was 1.6% higher. The median paired
change was +5.1%, with four faster pairs out of 12. The first
round's elapsed medians favored the update. The second round
favored the baseline.

Set `PACKFS_BENCH_FILE` to the pinned Codex TAR from the
[native comparison](#repeat-the-checks) to repeat the control.

```sh
GOMAXPROCS=4 go test ./server -run '^$' -bench '^BenchmarkPullSingleUpdate$' -benchmem -benchtime=3x
```

All 24 timed reads in the matched comparison, four same-build
controls and one smoke read passed. Cleanup removed 44 objects
and verified four empty test prefixes. BOS reported an empty
multipart inventory. S3 denied that inventory request. This
follow-up used single PUTs.

## File API v2 and native transfer compatibility

[Measurements](../bench/results/api-v2.jsonl) · [HTTP v2](design.md#http-v2) · [Previous pull comparison](#pinned-pulls-across-revisions)

We compared the v2 implementation with [main at f3f00e8](https://github.com/wolvever/packfs/commit/f3f00e8c4598b81d429496a1d11a0c773a990eae)
on 2026-12-29. The tests measured two paths. The first repeated the
native v1 workload on both builds. The second compared the public
HTTP v1 and v2 operations on the same provider and input.

### Warm HTTP reads

The [warm HTTP script](../bench/compare_http.py) used the pinned
`skill-cli` tree at `20afa65f` and read its `README.md`. Each
PackFS server received the same v1 seed upload. The test rotated
server order and took 101 samples per operation after five warmups.
It verified file bytes and the returned stat metadata. Times are
Windows loopback milliseconds.

| Client and server | Stat median | Stat p95 | Read median | Read p95 |
|---|---:|---:|---:|---:|
| Baseline v1 | 5.407 | 16.551 | 4.976 | 11.801 |
| Updated v1 | 4.869 | 14.932 | 4.921 | 14.147 |
| Updated v2 | 5.200 | 11.893 | 4.996 | 8.994 |
| rclone WebDAV | 5.776 | 20.233 | 5.686 | 14.774 |

The updated v2 median read was 0.075 ms above updated v1. The v2
stat median was 0.331 ms above updated v1. Tail times varied by route.

### Native pulls across 20 revisions on Linux

The unchanged [Linux benchmark](../server/pull_bench_test.go) used WSL2,
tmpfs, four Go workers, and the pinned Codex tree. Six matched pairs
each timed three pulls with 2,560 updates across 20 revisions. Reader
order alternated. The test restored the base before each timed pull
and checked all 4,096 files at the end of each process.

| Native v1 metric per pull | Baseline | Updated |
|---|---:|---:|
| Median elapsed ms | 307.95 | 315.34 |
| Median allocated bytes | 39,425,420 | 39,962,860 |
| Median allocations | 140,045 | 139,661 |
| File payload bytes | 2,211,300 | 2,211,300 |

The updated reader finished first in three of six pairs. The median
elapsed time was 2.4% higher. The median paired change was −1.4%.

### Native pulls on S3 and BOS

The historical writer at [6760228](https://github.com/wolvever/packfs/commit/67602288423c5b9ff5481a7290d31ae765ebd69d)
created the same two retained revisions for both builds. The options,
revision IDs, expected file digests and checkout indexes were matched.
One process ran at a time. The readers alternated which went first.
The timed operation pulled the pinned update. Each read also verified
a checkout and a repeat with no file payload.

| Provider and update | Matched pairs | Median pull before → after | Faster pairs | Storage GETs | HTTP requests | HTTP body bytes |
|---|---:|---:|---:|---:|---:|---:|
| BOS · 12 MiB TAR | 6 | 507.9 → 407.6 ms | 3/6 | 5 | 1 | 363,461 |
| S3 · 12 MiB TAR | 6 | 1,447.0 → 1,521.2 ms | 1/6 | 5 | 1 | 363,461 |
| BOS · 2,560 edits | 2 | 22.27 → 30.56 s | 0/2 | 6 | 2 | 2,448,984 |
| S3 · 2,560 edits | 2 | 23.72 → 17.21 s | 2/2 | 6 | 2 | 2,448,984 |

Application payload remained 363,285 bytes for the TAR delta and
2,018,728 bytes for the small-file stream. Storage bytes also matched
within each provider. Elapsed times varied. In the second BOS small
pair, an updated page read took 14.28 s, compared with 0.47 s on
the baseline, and the updated pack read took 10.60 s, compared with
4.19 s. The S3 TAR candidate had one 1.59 s recipe read. The results
preserve the transfer profile. The elapsed samples do not establish
timing parity on BOS.

One BOS checkout handler finished logging after the pull timer reset.
The data assigns that handler's request and bytes to checkout and
retains the original row as `native-collector-raw`. This changes
neither measured elapsed time nor file verification.

### Matched public HTTP workflows on S3 and BOS

The same updated server ran both HTTP versions. It loaded 4,096
Codex files from the same ZIP and applied one ZIP with 2,560 edits.
It then wrote three single-file edits, restored the initial directory,
and verified both the restored tree and the retained updated tree.
The signed transfer used a 5 MiB file plus 17 bytes in two multipart
parts. V2 returned HTTP 307 for direct download on both providers.
The test checked hashes for ZIP members and file data. One workflow
ran per version per provider, with three stat and file-write samples
and six file-read samples within each workflow.

| Operation | HTTP requests v1 → v2 | BOS ms v1 → v2 | S3 ms v1 → v2 |
|---|---:|---:|---:|
| First directory ZIP | 3 → 1 | 13,286.4 → 3,197.4 | 6,864.6 → 5,314.5 |
| Stat | 1 → 1 | 83.7 → 55.8 | 275.8 → 343.2 |
| Read one file | 1 → 1 | 163.3 → 149.1 | 660.7 → 791.3 |
| Recursive list | 1 → 1 | 268.9 → 340.6 | 600.9 → 1,719.0 |
| Download initial ZIP | 1 → 1 | 3,214.3 → 1,026.3 | 1,080.5 → 2,976.6 |
| Publish ZIP of edits | 3 → 3 | 8,637.2 → 3,943.9 | 3,854.7 → 11,503.5 |
| Write one file | 3 → 1 | 742.5 → 386.7 | 2,926.8 → 1,816.8 |
| Restore older directory | 1 → 1 | 1,577.4 → 929.3 | 2,297.9 → 1,451.3 |
| Presigned multipart write | 4 → 4 | 24,985.2 → 14,699.8 | 9,072.3 → 6,672.7 |
| Presigned read | 2 → 2 | 1,374.4 → 6,392.0 | 2,055.4 → 2,811.2 |

Times are medians where the workflow repeats the operation. HTTP counts
include requests made directly to storage. A v2 raw file or directory
PUT removes two client requests. Staged ZIP updates and multipart writes
keep their transfer and verification steps. Some v2 reads and the S3
batch were slower in this run. One workflow per version gives a contract
and traffic check. Use more pairs to attribute elapsed differences.

All 88 public HTTP operations, 32 timed native cloud reads, and four
native smoke reads passed. Cleanup removed 148 objects and verified all
test prefixes empty. BOS also verified an empty multipart inventory.
S3 denied the inventory permission. The four multipart writes returned
success and each file passed a direct read with digest verification.

### Repeat the checks

Use Go 1.27.0 and [Codex at `8b95df2a`](https://github.com/openai/codex/tree/8b95df2a1ec2f92e463d9030e131e6b5ca04f8a2)
for both cloud fixtures. The [previous native method](#reproduce-the-pull-comparison)
describes the older writer and the separate TAR and directory roots.
To repeat the historical native v1 runs with a current client, set
`PACKFS_API_VERSION=v1`. This also enables the legacy pin measurements in
`compare_layerfs.py`. The default now uses `/api/v2/sync/`.
The warm HTTP script accepts `--v2` alongside its original `--old`
and `--new` binary directories. This round reran the native pull and
rclone warm HTTP checks. The older six-tool results retain their
original builds and timings.

Prepare the raw HTTP ZIPs with [prepare_v2.py](../bench/prepare_v2.py).
Run the cloud test once per provider with `PACKFS_TEST_API=v1` and once
with `PACKFS_TEST_API=v2`. Set `PACKFS_TEST_API_DIR` to the prepared
fixture directory and `PACKFS_TEST_MULTIPART=1` to include signed
multipart. Use a disposable bucket configuration with `PACKFS_TEST_STORE`, `PACKFS_BUCKET`,
`PACKFS_ACCESS_KEY`, `PACKFS_SECRET_KEY`, and either `PACKFS_REGION`
for S3 or `PACKFS_ENDPOINT` for BOS. The cloud test creates and verifies
cleanup of its own prefix.

```sh
git -C /path/to/codex archive --format=tar -o /path/to/scratch/codex.tar 8b95df2a1ec2f92e463d9030e131e6b5ca04f8a2
python3 bench/prepare_v2.py /path/to/scratch/codex.tar /path/to/scratch/api-fixture
go test ./server -run '^TestCloud$' -v -count=1
```

## Pinned pulls across revisions

[Measurements](../bench/results/pull-recheck.jsonl) · [Small file stream](design.md#streaming-selected-files) · [Large file delta](design.md#incremental-file-checkout) · [Benchmark](../server/pull_bench_test.go)

On 2026-12-29 we compared [main at 449ec3d](https://github.com/wolvever/packfs/commit/449ec3d752b20d7ec13c5f74fc52347512b280e9)
with [2e6182f](https://github.com/wolvever/packfs/commit/2e6182f1d76498ab89e7327dd7a345231c297164).
The [previous test](#streaming-pulls-on-existing-packs) had two
regressions against [the ZIP reader](https://github.com/wolvever/packfs/commit/c95a74b173cdea542c4f364eeaa415203edab7c1).
The median rose 7.0% on Linux across 20 revisions and 16.9% on BOS for
one 12 MiB TAR. The two tests exercised different code.

The tables compare medians. Paired change is the median of each
candidate time divided by its matched control time, minus one.
Negative values mean less time. No slow samples were discarded.

### Final cloud pulls

One Windows process ran at a time. Each pair used the same two
retained revisions. The previous reader went first in odd pairs.
Each fresh server used a 64 MiB cache. The SDK checked out the base,
pulled the pinned update, verified the tree and repeated the pull.
Every repeat fetched zero file payload.

| Provider and input | Median pull ms before → after | Change | Faster pairs | Paired change |
|---|---:|---:|---:|---:|
| BOS · 12 MiB | 400.9 → 370.5 | −7.6% | 3/3 | −7.6% |
| S3 · 12 MiB | 1,621.1 → 1,387.4 | −14.4% | 3/3 | −15.3% |
| BOS · 2,560 edits | 12,430.0 → 12,195.1 | −1.9% | 2/4 | −1.8% |
| S3 · 2,560 edits | 12,599.9 → 12,130.5 | −3.7% | 4/4 | −3.7% |

The BOS small-file result is mixed. In two pairs the previous reader
finished first. The largest delay on the final build was 103 ms
relative to its control. Initial checkout times also varied. On BOS
the initial TAR checkout median rose 5.1% despite winning two of three
pairs. The change applies only to updates.

| Provider and input | Store GETs | Store bytes read | HTTP requests | HTTP body bytes | SDK payload bytes |
|---|---:|---:|---:|---:|---:|
| BOS · 12 MiB | 6 → 5 | 271,233 → 270,719 | 2 → 1 | 363,458 → 363,461 | 363,285 |
| S3 · 12 MiB | 6 → 5 | 271,236 → 270,721 | 2 → 1 | 363,458 → 363,461 | 363,285 |
| BOS · 2,560 edits | 6 | 2,591,457 | 2 | 2,448,984 | 2,018,728 |
| S3 · 2,560 edits | 6 | 2,591,549 | 2 | 2,448,984 | 2,018,728 |

Single values stayed the same. The combined listing adds a four-byte
length and drops one newline. The file delta stayed at 2.89% of the
12 MiB file. The small-file stream still saves 514,408 payload bytes
over the [earlier ZIP result](#traffic).

### Large file on S3 and BOS

The earlier three BOS pairs used the same delta path in both builds.
One waited 944 ms for a recipe and another waited 433 ms for the
updated pack. The traces include host scheduling and network time.
They do not establish a 16.9% code cost.

One wait was avoidable in every pair. The SDK asked for changes, then
requested a delta. Both handlers fetched the mutable head. For an
indexed single-file pull to a pinned revision, the SDK now requests the
listing and delta in one response. The server checks both revisions
against one fresh head. It still reads the recipe and retrieves only
the changed data. The SDK verifies the complete file before replacement.
A server that sends a JSON listing still works.

| Store stage, ms | BOS before → after | S3 before → after |
|---|---:|---:|
| Sum of head reads | 109.2 → 53.1 | 531.7 → 517.8 |
| Recipe | 58.5 → 68.8 | 266.1 → 283.3 |
| Updated pack | 83.9 → 70.5 | 281.0 → 277.2 |
| Pull start to first write of the response carrying the delta | 299.4 → 252.1 | 1,304.5 → 1,080.2 |

These independent medians overlap. The first head read runs alongside
the target view read. Removing the second head read shortens the
serial part of the pull. The first write of the combined response
contains listing metadata.

### Why Windows kept its original scheduling

The [first candidate](https://github.com/wolvever/packfs/commit/ed7c6531170a9dcb9b012579d279ada1767d9796)
also enabled the Linux scan and batch changes on Windows. We extended
the small-file check from three to six pairs per provider after slow
BOS results. Both providers favored the previous reader in five pairs.
On S3 the median time waiting for the head and view rose from 1.06
to 4.65 s. On BOS the interval from pack close to the end of the HTTP
handler rose from 3.33 to 6.78 s. That interval includes waits for
the client to accept data. These traces do not isolate the cause.

| First candidate | Median pull ms before → after | Change | Faster pairs |
|---|---:|---:|---:|
| BOS · 2,560 edits | 13,701.6 → 15,638.3 | +14.1% | 1/6 |
| S3 · 2,560 edits | 13,632.6 → 15,816.2 | +16.0% | 1/6 |
| BOS · 12 MiB | 454.5 → 372.7 | −18.0% | 9/10 |
| S3 · 12 MiB | 1,642.0 → 1,377.6 | −16.1% | 10/10 |

We kept the combined read for the default client. Clients that supply
a custom transport keep their JSON limits and separate requests. We
restricted the new local scan and grouping to Linux and ran fresh
pairs against main. The two rounds used the same objects. Host load
differed between rounds. Compare readers within a round.

### Linux pull after 20 revisions

The ZIP reader could group the whole selection by directory. The
streaming reader sorted 128 records at a time. Each pack in this test
contains every 32nd path. A directory can occur in many windows.
On Linux, rename can also change ctime and invalidate the local stamp.
A fresh scan then opens and hashes the old file even when its size
already proves that it must be replaced.

The first window still holds up to 128 records or 256 KiB. Linux now
widens later windows to at most 1,024 records or 1 MiB when most
indices in the first 128 records are out of sequence. This reuses
more checked parent handles. The scan reserves space for directories
and skips old content reads when both files are small, regular and
different in size. Verification mode still reads the file. The
checkout checks the new bytes, closes the temporary file and performs
one rooted rename. There is no delete before replacement.

| Per pull, median | ZIP c95a74b | Main 449ec3d | Final 2e6182f | Change vs main |
|---|---:|---:|---:|---:|
| Elapsed ms | 92.79 | 95.75 | 83.97 | −12.3% |
| Process CPU ms | 224.34 | 237.22 | 199.26 | −16.0% |
| Allocated bytes | 44,784,092 | 43,033,945 | 40,015,812 | −7.0% |
| Allocations | 193,866 | 150,950 | 139,861 | −7.3% |
| SDK payload bytes | 2,725,708 | 2,211,300 | 2,211,300 | 0.0% |

The final pull won 10 of 12 matches against main and all 12 against
ZIP. Median paired elapsed changes were −9.2% and −10.5%, respectively.
Against ZIP, the final median fell 9.5% and payload stayed 18.9% smaller.
Main took 3.2% longer than ZIP in this run. Use the controls from the
same run because host load changed since the earlier 7.0% result.

A separate six-iteration profile timed the workers and labeled the
edited pull for CPU sampling. Calls into the kernel and DEFLATE
decoding were the main CPU costs. The median number of non-root
parent opens fell from 1,847 to 1,009 (−45.4%). Summed worker time
opening those parents fell from 27.6 to 14.2 ms. Decode time rose
from 57.7 to 67.7 ms and rename time rose from 21.8 to 26.0 ms.
Workers overlap, so these times cannot be added to get elapsed time.
The instrumented build ran main first and the update second. It was
slower overall (98.2 → 106.4 ms). Use the balanced runs above for the
end-to-end comparison.

### Reproduce the pull comparison

Use the [Codex fixture and cloud setup](#inputs-and-repeat-instructions)
at `8b95df2a1ec2f92e463d9030e131e6b5ca04f8a2`.
For Linux run `BenchmarkPullEdits` with the Codex TAR as
`PACKFS_BENCH_FILE`, Go 1.27, `GOMAXPROCS=4`, WSL2 and tmpfs.
Each fresh process applies 20 batches of 128 edits to 4,096 files.
Restore the base outside the timer. Measure only the pinned pull,
and check all 4,096 final files. We ran each of the six possible
reader orders twice with three iterations per process. Elapsed time
uses a monotonic clock. CPU is the change in user plus system time
from Linux `getrusage(RUSAGE_SELF)`. The stages use a separate build.

For Windows use the [older writer](https://github.com/wolvever/packfs/commit/67602288423c5b9ff5481a7290d31ae765ebd69d).
Submit all 2,560 edits together so the update retains the earlier
two-object metadata layout. In a separate root replace the first
64 KiB of the 12 MiB TAR. Use four workers for both cases.

The JSON Lines file contains both cloud rounds, setup, cleanup,
balanced Linux runs, worker profiles and diagnostic runs. The
cloud build labels are `main`, `candidate` (first round) and
`stable` (final). All 92 timed cloud reads and four smoke reads
passed. Cleanup removed 44 objects and verified four empty prefixes.
BOS listed no unfinished multipart uploads. S3 denied that listing.
The test used single PUTs.

## Streaming pulls on existing packs

[Measurements](../bench/results/selection-stream.jsonl) · [Protocol](design.md#streaming-selected-files) · [Previous results](#pull-latency-profiles) · [Local benchmark](../server/pull_bench_test.go)

On 2026-12-29 we compared [main at c95a74b](https://github.com/wolvever/packfs/commit/c95a74b173cdea542c4f364eeaa415203edab7c1)
with the [streaming reader](https://github.com/wolvever/packfs/commit/3afa306f56e8e686cb17fb9a194997324413de19).
The [older writer](https://github.com/wolvever/packfs/commit/67602288423c5b9ff5481a7290d31ae765ebd69d)
created both revisions once per provider and input. The small-file pull
still needed two metadata objects. Neither side rewrote or compacted
them. This repeats the workload that previously took 6.8% longer on BOS.

### Matched cloud pulls

Time is elapsed ms on Windows. Both readers checked out the same initial
revision, pulled the same pinned update, verified the resulting tree and
repeated the pull with zero file payload. Each used a fresh server with
a 64 MiB cache. One reader ran at a time. The previous reader ran first
in odd pairs and second in even pairs. The change column compares
medians. The last column takes the median of individual pair changes.
A negative number means a shorter wait.

| Provider and input | Median ms before → after | Change | Faster pairs | Median pair change |
|---|---:|---:|---:|---:|
| BOS · 2,560 edits | 19,192.7 → 16,713.5 | −12.9% | 2/5 | +3.2% |
| S3 · 2,560 edits | 19,436.1 → 13,167.2 | −32.3% | 5/5 | −29.7% |
| BOS · 12 MiB | 737.0 → 861.3 | +16.9% | 1/3 | +45.2% |
| S3 · 12 MiB | 1,955.4 → 1,921.9 | −1.7% | 2/3 | −0.5% |

**BOS is still variable.** The median elapsed time fell by 12.9%.
The stream won two pairs by large margins and lost three by smaller
margins. The median of the individual changes was +3.2%. The two
statistics answer different questions. There is no consistent BOS
wall-time win in these five pairs. In pairs 3–5, PackFS spent 15.41,
10.94 and 8.02 s reading the updated range, compared with 4.55, 1.00
and 0.70 s for the original reader. A storage call includes local
scheduling. The trace cannot separate that cost from provider or
network delay.

The slowest previous BOS run spent 25.84 s on that range. The slowest
previous S3 run spent 40.99 s after the response. The table includes
both. Dropping the pair with the slowest previous run on each provider
would reduce the median saving to 9.3% on BOS and 27.7% on S3.

The 12 MiB control took the existing single-file delta path. The BOS
recipe read took 106 → 944 ms in pair 2. The payload read took
173 → 433 ms in pair 3. The request sequence and byte counts stayed
the same. These three pairs do not isolate a code effect.

### Traffic

The client still made one change request and one download request. The
server read the same storage ranges. In the small-file test each
pull returned 430,256 bytes of change metadata in addition to the
file payload. Sending a path index in place of repeated ZIP names and
headers saved 514,408 bytes per pull, 17.4% of the former HTTP total.
That is 47.2% below the earlier full ZIP response of 4,635,849 bytes.
The large-file control still saved 97.1% against a full transfer.

| Input | Store GETs | Store bytes | HTTP response bytes | SDK payload bytes |
|---|---:|---:|---:|---:|
| BOS · 2,560 edits | 6 → 6 | 2,591,500 → 2,591,500 | 2,963,392 → 2,448,984 | 2,533,136 → 2,018,728 |
| S3 · 2,560 edits | 6 → 6 | 2,591,470 → 2,591,470 | 2,963,392 → 2,448,984 | 2,533,136 → 2,018,728 |
| BOS · 12 MiB | 6 → 6 | 271,236 → 271,236 | 363,458 → 363,458 | 363,285 → 363,285 |
| S3 · 12 MiB | 6 → 6 | 271,236 → 271,236 | 363,458 → 363,458 | 363,285 → 363,285 |

### Where the time went

In the earlier BOS comparison, the server waited for the entire pack
range before the first ZIP response write. The client then waited for
the ZIP directory before it started replacing files. The new server
can send complete entries as the range fills. The SDK checks each
record against the pinned path, size and SHA-256. Up to four workers
in this test replaced files during the download. The server still
shares only a complete range with other cache readers.

All times are independent medians in ms. `Changes` covers the first
HTTP handler. `Range` runs from the start of the pack GET to the close
of its body. `First write` starts at entry to the download handler.
`Lead` measures how early the first response write occurred before the
range closed. `Remaining` is the time from that close until pull
completion. It includes any remaining response transfer, file writes
and index updates. The intervals overlap. They do not add up to elapsed
time. Lead shows when overlap was possible. A negative value means that
the server wrote after the storage body closed.

| Provider | Changes | Range | First write | Lead | Remaining |
|---|---:|---:|---:|---:|---:|
| BOS | 3,718.5 → 1,063.8 | 4,553.1 → 8,020.0 | 4,725.7 → 799.6 | 0.0 → 7,461.5 | 12,060.8 → 3,270.6 |
| S3 | 5,148.5 → 3,820.9 | 1,213.5 → 2,607.3 | 1,561.6 → 662.2 | 0.0 → 2,250.7 | 11,551.1 → 5,755.4 |

### Windows file replacement

Workers sort by parent directory, reuse each parent handle for up to 32
siblings and interleave groups from different parts of the batch. This
reduces the chance of concurrent renames into one directory. For each
file PackFS still verifies the bytes, closes the temporary file and
renames it over the destination relative to the open parent. It never
deletes the old destination first. If a later record fails, an earlier
file can already contain the verified new version.

A separate Windows probe used the same 2,560 changed paths and four
workers. It timed local replacements without HTTP or decompression.
Each pair used matching data on separate trees and changed the order
between rounds. Every output file passed a byte check. `Rename sum`
adds individual rename durations across workers. It can exceed elapsed
time because calls run in parallel.

| Local test | Previous ms | Updated ms | Change | Faster pairs |
|---|---:|---:|---:|---:|
| Elapsed | 7,198.4 | 5,564.6 | −22.7% | 2/3 |
| Rename sum | 13,033.3 | 12,548.8 | −3.7% | 2/3 |

The table uses the median of three runs. The new schedule used 706
parent batches per run, down from 819. Across all 7,680 replacements
per build, the time inside rename calls fell from 40.32 to 35.43 s
(−12.1%). The p95 fell from 17.58 to 12.60 ms and the p99 from 80.15
to 59.83 ms. Median time for one rename rose from 1.49 to 1.59 ms.
The saving came from shorter stalls. Each output passed SHA-256 checks
before and after each run.

The probe used the original and edited Codex bytes in alternate
directions. The previous scheduler sorted all paths, then assigned up
to 32 adjacent siblings per batch. The updated scheduler used batches
of 128 records from one sorted pack. Both used the same temporary
file, checksum, stat, close and rooted rename operations. Earlier
probes did not show a repeatable benefit from changing the native
rename operation or shortening temporary names. PackFS keeps the
standard Go rename operation.

### Fixed-rate storage control

To isolate scheduling, we repeated the same single-revision edit on
Linux under WSL2. We used a tmpfs store, four Go workers and the same
older writer. The timed 2,242,599-byte storage GET returned at most
32 KiB per read. A monotonic clock limited cumulative delivery to
4 MiB/s. This models a fixed transfer rate and excludes Windows and
provider variability. All four pairs checked the final tree and a
zero-payload repeat.

| Reader | Median pull ms | Range ms | First write lead ms | Storage GETs |
|---|---:|---:|---:|---:|
| Previous | 798.6 | 537.4 | -0.1 | 6 |
| Updated | 726.1 | 535.2 | 519.1 | 6 |

The median elapsed change was −9.1%. The updated reader finished first in 2 of 4 pairs. These are the `paced` records.

### Twenty revisions on Linux

We also ran [BenchmarkPullEdits](../server/pull_bench_test.go) on
WSL2 with tmpfs and `GOMAXPROCS=4`. This test applies the edits as
20 separate revisions, then pulls the final revision in one operation.
Each pair used three timed iterations per build. In the first four
pairs, the new reader won three times but its median rose 8.4%.
We added six alternating pairs and retained all ten below.
The test checked the final bytes of all 4,096 files.

| Metric per pull | Previous | Updated | Change |
|---|---:|---:|---:|
| Elapsed ms | 285.2 | 305.1 | +7.0% |
| SDK payload bytes | 2,725,708.0 | 2,211,300.0 | −18.9% |
| Allocated bytes | 44,832,438.5 | 42,816,138.5 | −4.5% |
| Allocations | 190,046.0 | 148,191.5 | −22.0% |

The updated reader finished first in 6 of ten pairs. The median
individual change was −13.1%. All ten used fewer HTTP payload bytes.

### Reproduce and check the samples

Use the [Codex inputs and cloud test command](#inputs-and-repeat-instructions).
Keep the 4,096-file tree and the 12 MiB TAR in different test roots.
For the cloud test, upload the 20 batches of edits together as one
revision after the initial upload. Use the older writer linked above.
Keep both revision IDs until both readers finish. Start a new Windows
process and a local HTTP server for each sample. Use four workers, a
fresh SDK index and 64 MiB of server cache. Use the initial checkout
to populate both caches. Time the next pinned pull, check the digest
of all paths and bytes, and confirm a repeat sends no file data.

In the raw data, filter `suite=cloud` on `schedule=serial`. Pair each
`main` sample with `candidate` by provider, case and trial. Use
`operation=pull`. The `calls` and `objects` clocks start at the
beginning of that operation and use ms. `First` on a response records
the first HTTP body write. `First` on a GET records receipt of the
body reader. `End` on a GET includes closing the body. A result with
`build=final` is an early smoke check before the empty-file correction.
The timing table excludes setup and smoke checks.

For the Linux test, use the same Codex TAR as `PACKFS_BENCH_FILE`
and run `go test -run '^$' -bench '^BenchmarkPullEdits$' -benchmem -benchtime=3x ./server`.
The `linux` rows use ns per operation. The `replace` rows contain
individual rename times in ns. The `windows` rows contain separate
probes for file naming, open handles, directory contention and worker
counts. Test roots contained disposable data only.

All 32 timed cloud reads matched the fixture hashes. We deleted 44
objects, 22 from each provider, and verified that all four prefixes
were empty. BOS reported no pending multipart uploads. S3 denied the
multipart inventory check. The test exposed only the basic store API
and made single PUT requests.

## Pull latency profiles

[Raw timings](../bench/results/pull-latency.jsonl) · [Previous comparison](#incremental-downloads-and-upload-cpu) · [Cloud test](../server/cloud_delta_test.go) · [Incremental checkout](design.md#incremental-file-checkout)

On 2026-12-29 we retested [the previous build](https://github.com/wolvever/packfs/commit/67602288423c5b9ff5481a7290d31ae765ebd69d)
against the [updated reader](https://github.com/wolvever/packfs/commit/217afa4330d2f921b0b10aa09905c34a76392ef3)
and [writer](https://github.com/wolvever/packfs/commit/0073b1a32476737f79a2e8e29a673ec851bb34bd). The previous BOS result of +32.8% was
one 9.30 → 12.35 s observation. It had no stage trace. We cannot
attribute those 3.05 seconds to a specific cause. New traces show two
independent sources of variation, Windows file replacement and storage
waits. They also show avoidable work in both transfer sizes.

### Paired cloud results

Each pair used the same before and after file trees on one real backend.
The writer uploaded through the server. Each reader used a PackFS server with
a fresh 64 MiB cache on Windows amd64. It checked out the first revision
before timing the second. Readers ran one at a time and exchanged order
between pairs. Each reader matched the final tree digest and the next
pull transferred zero file bytes. Timings include HTTP over loopback,
local disk operations and network calls to S3 or BOS.

The first two rows compare both the writer and reader. The new writer
stored separate revisions with the same content hashes. The next four
rows isolate reader changes on the **same stored revisions**. All six
use the previous incremental build as the control. The last row repeats
the original BOS comparison against the full ZIP reader in separate pairs.

Times are medians in ms. The change column compares the two elapsed
medians. A negative value is faster. The last three columns show time
in the change handler, in the download handler, and after the last
handler finished. The last interval includes remaining client I/O, hash
checks, replacements and index updates. Stages do not sum to the total.
Each has its own median and the table omits client preparation and gaps.

| Provider and input | Pull before → after | Change | Faster pairs | Changes | Download | After download |
|---|---:|---:|---:|---:|---:|---:|
| BOS 2,560 new layout | 10,807.3 → 10,079.7 | −6.7% | 2/3 | 1,394.2 → 460.0 | 1,473.2 → 2,622.7 | 7,719.1 → 7,289.4 |
| S3 2,560 new layout | 13,223.6 → 12,803.0 | −3.2% | 1/3 | 4,877.0 → 2,935.9 | 1,139.6 → 1,279.3 | 6,833.7 → 7,041.2 |
| BOS 2,560 existing | 11,469.4 → 12,246.7 | +6.8% | 2/5 | 2,400.5 → 1,987.9 | 1,835.4 → 2,403.6 | 7,444.8 → 7,373.4 |
| S3 2,560 existing | 14,165.1 → 13,125.5 | −7.3% | 4/5 | 3,927.7 → 3,438.9 | 1,182.9 → 1,133.9 | 7,700.4 → 8,010.0 |
| BOS 12 MiB | 503.5 → 414.4 | −17.7% | 8/10 | 169.5 → 168.4 | 267.9 → 201.2 | 31.4 → 25.2 |
| S3 12 MiB | 1,963.7 → 1,663.9 | −15.3% | 10/10 | 806.3 → 786.6 | 1,094.9 → 836.6 | 39.0 → 24.8 |
| BOS 2,560 edits vs full ZIP | 11,837.3 → 13,979.4 | +18.1% | 1/3 | 469.5 → 1,672.6 | 2,714.7 → 2,501.6 | 7,194.9 → 7,154.4 |

**New objects.** Grouping the metadata removed one GET from each pull.
Both the first upload and the edit used five PUTs instead of six. The
edit also dropped from eight to seven GETs. These counts refer to the
4,096-file input. The same 2,242,599 pack bytes crossed the storage
connection. Encoded metadata varied slightly between writes. S3 read
102 more bytes overall and BOS read 55 fewer. PackFS response bodies
were identical in size. Every pair saved one read. Only two of three
BOS pairs and one of three S3 pairs finished faster. The median of
individual time changes was −2.2% on BOS and +0.8% on S3. These
small samples do not establish a consistent time saving.

**Why the original BOS comparison varied.** In the three repeats against
the full ZIP, the median span from the first request to the last response
rose from 4.28 to 6.28 s. The time after the response was nearly flat
(7.19 → 7.15 s). The update used one fewer GET and read 58.1% fewer
storage bytes. In trial 26, reading the 2.24 MB pack range took 5.56 s,
including 5.41 s after response headers. In trial 27, the overlapping
head and view reads each waited more than 3.3 s. In trial 28, the
selected ZIP finished faster. The traces locate the waits. They cannot
separate network conditions from provider load.

On existing data, the updated reader reduced the median change check
on both providers. The BOS download increase outweighed that saving.
Compared with the previous reader, the first two BOS pairs were 27.9%
slower by median. The next three were 5.0% faster. We report all five
together. The three pairs for the new writer do not change these
existing-data results.

**Incremental downloads.** The server saved one metadata GET.
Median download time fell by 258 ms on S3 and 67 ms on BOS.
The client still received 97.1% fewer HTTP bytes than a full file.
For small files the saving was 36.1%. Both checks count metadata
and file data. The server read the same literal data in all ten pairs
per provider.

**Discarded option.** Splitting the selection into two ZIP requests
let Windows start replacing files before both responses finished. Two
pairs were 6.8% faster on S3 and 35.3% slower on BOS by median. The
split raised the number of storage GETs from six to eight and added
22 ZIP bytes. Selecting paths from interleaved packs can also duplicate
range reads. We kept one request for the selected files.

### Bandwidth and requests

These columns show ranges across the same matched pairs. HTTP counts
include all PackFS response bodies during pull. Compare with the
earlier full ZIP (4,635,849 bytes) and full 12 MiB file (12,583,085
bytes). The earlier incremental responses used 2,963,392 and 363,458
bytes respectively.

| Provider and input | Store GETs before → after | Store bytes before → after | HTTP bytes before → after |
|---|---:|---:|---:|
| BOS 2,560 new layout | 6 → 5 | 2,591,451 → 2,591,396 | 2,963,392 → 2,963,392 |
| S3 2,560 new layout | 6 → 5 | 2,591,324 → 2,591,426 | 2,963,392 → 2,963,392 |
| BOS 2,560 existing | 6 → 6 | 2,591,451 → 2,591,451 | 2,963,392 → 2,963,392 |
| S3 2,560 existing | 6 → 6 | 2,591,324 → 2,591,324 | 2,963,392 → 2,963,392 |
| BOS 12 MiB | 7 → 6 | 271,487 → 271,236 | 363,458 → 363,458 |
| S3 12 MiB | 7 → 6 | 271,487 → 271,236 | 363,458 → 363,458 |
| BOS 2,560 edits vs full ZIP | 7 → 6 | 6,184,082 → 2,591,451 | 4,635,849 → 2,963,392 |

### What the profiles showed

**2,560 files.** A separate Windows trace found 4,096 stamp hits and no
source rehashes. Atomic rename accounted for 63–71% of summed worker time.
Creating and closing temporary files accounted for another 25–31%. A
four-worker sum can exceed elapsed time. Raising the worker count did
not show a repeatable benefit. We kept the worker limit and the atomic
replacement contract. The client now validates a small ZIP entry in a
pooled buffer before opening its destination. Windows also skips a
permission change that left the file writable in both cases.

The [local pull benchmark](../server/pull_bench_test.go) isolated the
ZIP changes on the previous build. With four Go workers on WSL2 tmpfs,
three rounds of five pulls gave 419.42 → 319.33 ms and
195,695 → 185,316 allocations (−5.3%). Time ranges overlapped. The
instrumented Windows trials were essentially tied at 11.09 and 11.11 s.
The client still received 2,725,708 ZIP bytes in the 20-revision test.
The cloud test used one bulk revision, so it produced a different ZIP.

**Metadata layout.** The original writer split a 337 KiB compressed
index into two objects because it crossed the eight-page limit. The new
writer can keep up to 16 pages together within 512 KiB. The existing
1 MiB limit for the first eight pages still applies. A cold point lookup
can still read one range. A small directory listing can read more bytes,
and a single live page can keep the larger group from collection. Existing
objects stay as written. Two older readers used the new layout without
conversion in the local test.

**Metadata reads.** A single-page listing previously discarded the encoded
page. The download read it again to resolve the file. The server now
reuses the immutable page in its existing bounded cache. Independent
changed page groups load in parallel, up to four at a time. The server
also fetches a known revision view while it reads the current head.
That overlap applies to an explicit revision with a cache. A request
for a missing or expired ID can issue a speculative view read. The
server checks the fresh head before using the view or following any
page or file reference. It still checks retention on the download.
The SDK scans the destination after the change check. Starting the
scan sooner could miss a checkout moved during a slow request.

**Incremental files.** The server overlaps the source and target recipe
reads on a cold node. It reuses ranges in a resident full pack. The
client reconstructs files with one pooled 1 MiB buffer per active worker.
A separate Windows test used a 12 MiB local TAR and 363,285 bytes of
literal input. Across ten trials, changing 32 KiB to 1 MiB reduced local
reads from 373 to 12, writes from 385 to 13 and median reconstruction
time from 57.92 to 40.26 ms. This test includes SHA-256 and a temporary
file. It excludes HTTP and opening and closing the files. A 17.66 ms
local saving cannot explain multi-second network outliers.

**Outliers.** In the earlier S3 runs a single payload GET took 69.8 s
within a 96.5 s pull. An intermediate build spent 37.0 s on a partial
metadata response, retried the change request and verified the result.
The trace did not capture the underlying provider error. We retained
these reads in the raw data. They predate the paired comparison above.

### Fixed-delay local control

We ran a separate Linux test to measure the cost of serial reads with
less network variation. We used the exact two fixture digests on WSL2,
four Go workers, a tmpfs disk store and 50 ms of extra delay at the
start of each PackFS store GET. The test ran the full download control
(`old`), the previous build (`prior`) and the final code (`final`) three
times each in rotating order. Original and new refer to the writer
that stored the same file trees, before and after the grouping change.
These are local medians in ms. The artificial delay does not predict
either provider's latency.

| Input | Reader | Pull | Changes | Download | Store GETs | HTTP bytes |
|---|---|---:|---:|---:|---:|---:|
| 2,560 original | old | 462.2 | 220.9 | 176.1 | 7 | 4,635,849 |
| 2,560 original | prior | 391.8 | 218.4 | 123.9 | 6 | 2,963,392 |
| 2,560 original | final | 289.3 | 116.0 | 124.3 | 6 | 2,963,392 |
| 2,560 new | old | 401.2 | 169.8 | 174.1 | 6 | 4,635,849 |
| 2,560 new | prior | 351.3 | 177.2 | 125.3 | 5 | 2,963,392 |
| 2,560 new | final | 292.4 | 118.5 | 126.1 | 5 | 2,963,392 |
| 12 MiB | old | 481.3 | 151.7 | 242.0 | 7 | 12,583,085 |
| 12 MiB | prior | 370.2 | 152.0 | 203.9 | 7 | 363,458 |
| 12 MiB | final | 268.5 | 101.7 | 153.9 | 6 | 363,458 |

On the original layout the updated reader removed about 100 ms from
both inputs. For small files it overlapped the head and view reads,
then the two page reads. The new layout saves one GET but takes
about the same time here because both original reads ran in parallel.
For the TAR it overlapped the head and view reads and avoided one
page read.

### Inputs and repeat instructions

Use [Codex 8b95df2](https://github.com/openai/codex/tree/8b95df2a1ec2f92e463d9030e131e6b5ca04f8a2)
and the [fixture preparation steps](#repeat-the-edit-tests). For the
small tree, take 4,096 evenly spaced paths from the sorted regular UTF-8
files of 80 to 8,192 bytes without NULs. Append the same 20 batches of
128 edits as `BenchmarkPullEdits` and upload the result as one revision.
For the TAR sample, keep the first 12 MiB and overwrite the first
65,536 bytes with `hashlib.shake_256(b"0").digest(65536)`. The edited
file is opaque data.

Use the [cloud test setup](#cloud-checks-and-reports) with a disposable
bucket. The input directory must contain `before` and `after`. The
following command runs one write and read cycle and cleans its prefix.
It logs offsets in microseconds from a shared clock. Overlapping GETs
count separately but their times must not be added to estimate elapsed
time.

```sh
PACKFS_TEST_STORE="$provider" PACKFS_TEST_DELTA_DIR="$input" \
PACKFS_TEST_DELTA_SERVER=1 PACKFS_TEST_DELTA_PROFILE=1 \
go test -count=1 -v -timeout 25m ./server -run '^TestCloud$'
```

For the paired study a separate runner held each test prefix until all
readers finished. Raw `objects` and `calls` use offsets in milliseconds
relative to each operation. `First` for a store read means that the GET
returned its reader. `End` includes consuming and closing the body.
The `read` field counts consumed bytes. GET counts refer to PackFS
store calls and can exclude retries inside a provider SDK.

The raw file contains 240 records. The `live` records include the
original full-transfer control ([`old`](https://github.com/wolvever/packfs/commit/08842e8ad8cb1e040bf70a93db5e1c7812920e8d)), the previous reader (`prior`),
early experiments (`fixed`), optimized reads (`candidate`), a discarded
split ZIP test (`apply`), the final reader (`smoke`) and the new layout
(`compact`). The final reader lets an active waiter retry a canceled
cache fill. The writer change did not alter the reader or single-page
TAR metadata.

| Trials | What to compare |
|---|---|
| 1–6 | Exploratory tests. Some ran on both providers at once. |
| 7–16 | Ten serial incremental pairs per provider, `prior` vs `candidate`. |
| 17 | Final reader check on each TAR input. |
| 7–8 and 23–25 | Five small-file pairs per provider on existing data, `prior` vs `candidate` then `smoke`. |
| 20–21 | Two split ZIP pairs per provider, `prior` vs `apply`. |
| 26–28 | Three BOS pairs on existing data, `old` vs `smoke`. |
| 30–32 | Three pairs per provider, `prior` on original data vs `compact` on rewritten data. |
| 33 | The older full ZIP reader checked the rewritten trees on both providers. |

The first S3 setup failed during edit before it published a usable
pair. The client surfaced an API error without the provider status.
We removed the prefix, repeated setup and kept the failed sample.
We deleted 68 objects and verified all 7 test prefixes
were empty. The test used single PUTs. BOS reported no pending
multipart uploads. S3 denied permission to list multipart uploads,
so we could not verify that inventory.

## Incremental downloads and upload CPU

[Raw measurements](../bench/results/delta-transfers.jsonl) · [Pull benchmark](../server/pull_bench_test.go) · [CPU benchmark](../server/chunk_bench_linux_test.go) · [Cloud checks](../server/cloud_delta_test.go) · [Protocol](design.md#incremental-file-checkout)

On 2026-12-29 we repeated the [Codex](https://github.com/openai/codex/tree/8b95df2a1ec2f92e463d9030e131e6b5ca04f8a2)
tests. We compared the [pull fix](https://github.com/wolvever/packfs/commit/86ba0a98cff9b8c656a10b5c5df63dae32fc9113)
separately with [main](https://github.com/wolvever/packfs/commit/de50c730d046d3e28089bfc8af430736f7cce4ea)
and the [intermediate build](https://github.com/wolvever/packfs/commit/08842e8ad8cb1e040bf70a93db5e1c7812920e8d)
that showed the regression. CPU and cloud comparisons use the intermediate
build as their control. Each row compares the same workload and host setup.
Do not compare absolute times across runs.

### Pull 2,560 modified files

We started with a checkout of 4,096 files (9,563,577 bytes), applied 20
batches of 128 edits, then timed one pull of the final revision. We checked
every output against the expected bytes. The medians below use four pairs
per comparison, three iterations per run. Each build ran first twice.
These are SDK calls over local HTTP on Linux under WSL2, with ext4 in RAM
and four Go workers. They exclude CLI startup. The earlier CLI measurements
remain [below](#paired-packfs-cli-measurements).

| Control | Pull ms before → after | Time change | Faster pairs | MB allocated before → after | Allocations before → after |
|---|---:|---:|---:|---:|---:|
| Main | 947.55 → 586.05 | −38.2% | 4/4 | 66.34 → 45.36 | 271,572 → 200,315 |
| Intermediate | 1,592.51 → 1,257.96 | −21.0% | 4/4 | 52.31 → 45.38 | 271,561 → 200,505 |

Both controls downloaded a ZIP containing 1,536 unchanged files.
Selecting changed paths cut the ZIP from 4,398,165 to 2,725,708 bytes
(−38.0%). The client prefers one selection when it fits the path limit
and skips over 64 KiB. A stored archive can still stream as a whole.
The CPU profile also showed time in file opens and renames. The client
now opens a parent once for up to 32 sibling writes. Each replacement
still uses its own temporary file, checksum and rename.

### Chunked upload CPU

The input was the 119,664,640-byte Codex TAR. The upload benchmark times
`Sync` with `ChunkFiles` enabled. CPU is process user plus system time
for client and server together, measured with `getrusage`. Each of eight
alternating pairs ran on the same two logical CPUs with `GOMAXPROCS=2`
and a disk store on tmpfs. The edit overwrote 64 KiB at offset 104,729.
The separate scan test used one worker and six pairs. It checked equal
digests, 201 chunks and 288,816 bytes of TAR header records.

| Work | Median CPU ms before → after | CPU change | Faster CPU pairs | Median elapsed ms before → after | Payload bytes before and after |
|---|---:|---:|---:|---:|---:|
| Inspect and plan | 1,502.8 → 1,233.2 | −17.9% | 6/6 | 1,471.1 → 1,205.8 | — |
| First upload | 9,096.0 → 8,707.5 | −4.3% | 6/8 | 6,195.9 → 5,883.9 | 22,182,957 |
| Edit upload | 3,223.5 → 2,537.0 | −21.3% | 8/8 | 3,173.0 → 2,491.5 | 208,479 |

The median of the eight individual edit CPU changes was −12.7%.
The first four pairs used 7.1% more CPU for initial uploads. The second
four used 15.0% less. This spread does not establish a steady gain for
initial uploads. An earlier unpinned two-iteration pilot (`cpu-transfer`)
also had mixed results. Its edit CPU rose from 3,144 to 3,305 ms.
We kept those records separate from `cpu-pinned` and `cpu-scan`.

Hashing the whole source twice cost CPU. For eligible changes the SDK
computes the file digest and chunk plan together. It retains plans for
up to 256 MiB of input per scan and checks the source identity again.
This path requires Linux or macOS with a subsecond change timestamp.
Windows, explicit verification and weak timestamps keep the second pass.
The scanner also processes runs of complete sectors together. It still
records normalized TAR fields for exact reconstruction.

### Live S3 and BOS pulls

We ran the SDK and two PackFS servers on Windows over loopback HTTP.
The servers used separate caches and real object stores. The reader
fetched the initial checkout, pulled a pinned update, checked each
SHA-256 and path, repeated the pull with zero file payload, and read
an original file at the earlier revision. Each row is one pair. Machine
load and provider latency varied. These times include local filesystem
work. The response column counts PackFS HTTP bodies including metadata.
The last column counts bytes the server read from object storage.

| Provider and input | Pull ms before → after | HTTP bytes before → after | Store GETs before → after | Store bytes before → after |
|---|---:|---:|---:|---:|
| S3 12 MiB | 3,194 → 4,041 | 12,583,085 → 363,458 | 7 → 7 | 271,487 → 271,487 |
| BOS 12 MiB | 667 → 1,089 | 12,583,085 → 363,458 | 7 → 7 | 271,487 → 271,487 |
| S3 2,560 Codex edits | 80,422 → 55,444 | 4,635,849 → 2,963,392 | 7 → 6 | 6,184,038 → 2,591,407 |
| BOS 2,560 Codex edits | 9,300 → 12,353 | 4,635,849 → 2,963,392 | 7 → 6 | 6,184,028 → 2,591,397 |
| BOS synthetic tiny files | 7,749 → 10,243 | 720,464 → 720,464 | 6 → 6 | 587,803 → 587,803 |

**12 MiB input.** We overwrote 64 KiB in the first 12 MiB of the Codex
TAR. After the edit the input is opaque data. The initial upload payload
was 2,319,511 bytes and the edit sent 214,743. For the updated checkout
the new client reused local spans and received 363,285 bytes of plan and
literals. HTTP response bytes fell 97.1%. Both pulls took longer.
The old reader already had most of the stored chunks in its server cache.
Storage traffic did not change. Do not infer a lower storage bill or a
latency improvement from the client byte count.

S3 used direct writes to independent prefixes. Its first upload took
14,069 → 9,684 ms and its edit took 12,085 → 32,004 ms. BOS direct
writes failed during the trials below. For the BOS pair one writer used
the regular server `Store.Put` path. First upload took 8,200 ms and the
edit took 3,514 ms. Both readers fetched the same two revisions. The
readers had separate server caches and kept their own initial checkout.

**Small files.** For the paired cloud runs one writer used server writes
and published all 2,560 edits in one revision. It appended 11 bytes to
each selected file, growing the same 4,096-file tree from 9,563,577 to
9,591,737 bytes. The client received a smaller ZIP, 4,205,593 → 2,533,136
bytes. HTTP bodies fell 36.1% and storage reads fell 58.1% on both
providers. Elapsed time fell 31.1% on S3 and rose 32.8% on BOS. The
measurements include Windows file operations on a busy host. These
samples do not establish a consistent latency change. The separate synthetic BOS input contained 4,096 files of ten
bytes each. Skipping unchanged files saved less than the 64 KiB threshold.
Both readers requested the whole ZIP for that input.

### Cold and warm reads of the full TAR

The full 119,664,640-byte transfer did not complete as a live pair.
We also measured a local disk store on Linux with two pairs in opposite
order. One writer supplied the same two revisions to both readers. We
compared SHA-256 for both checkouts. A cold read starts a fresh server
after the initial checkout. Both modes retain the old local file. Cold
refers only to the server cache. These are local storage reads.

| Server cache | Median pull ms before → after | Client payload before → after | Store GETs before → after | Store bytes before → after |
|---|---:|---:|---:|---:|
| Cold | 875.4 → 647.9 | 119,664,640 → 363,286 | 12 → 11 | 22,822,273 → 1,062,691 |
| Warm | 733.6 → 571.1 | 119,664,640 → 363,286 | 7 → 7 | 638,787 → 638,787 |

The cold reader fetched 95.3% fewer bytes from the store. The SDK
still writes and hashes a complete temporary file. A truncated response
or a digest mismatch leaves the previous file in place. See the
[checkout instructions](user-manual.md) for the full-download fallback.

### Failed attempts and cleanup

The full TAR upload failed after 307 s on the S3 control and 306 s on
the BOS candidate. The successful BOS control is in the raw file. We
reduced the live pair to 12 MiB on both providers. BOS also had transient
errors on two 12 MiB uploads, one Codex upload and one 3 MiB edit.
The S3 direct Codex control completed, but the candidate failed during
the edit. We exclude unmatched attempts from paired timings.

All 15 test prefixes were empty after cleanup, including failed runs.
The cleanup removed 116 objects. BOS reported no outstanding multipart
uploads. S3 denied permission to list multipart uploads. No tracked abort failed.
The S3 object checks succeeded, but we could
not independently verify its multipart inventory.

### Repeat these checks

Use the [Codex fixture](#repeat-the-edit-tests) and the same benchmark
files on both builds. Run the CPU test on Linux with an available CPU
pair and set the temporary directory to a RAM disk for the pinned runs.

```sh
export PACKFS_BENCH_FILE="$DATA/fixtures/codex/0.tar"
GOMAXPROCS=4 go test ./server -run '^$' -bench '^BenchmarkPullEdits$' -benchtime=3x -benchmem
GOMAXPROCS=2 taskset -c 2,3 go test ./server -run '^$' -bench '^BenchmarkChunkClient$' -benchtime=1x -benchmem
```

For live reads use a disposable unversioned test bucket and the
[cloud settings](#cloud-checks-and-reports). Set `PACKFS_TEST_DELTA_DIR`
to a directory with two regular-file trees named `before` and `after`.
Change at least one shared path. Set `PACKFS_TEST_DELTA_SERVER=1` for
server writes or `PACKFS_TEST_DELTA_COLD=1` for a new reader after the
first checkout. The test creates its own revisions and removes its
prefix. To compare the same published revisions across binaries, the
paired cloud harness held one prefix open until both readers finished.

```sh
PACKFS_TEST_STORE="$provider" PACKFS_TEST_DELTA_DIR="$input" go test -count=1 -timeout 25m -v -run '^TestCloud$' ./server
```

## Repeated edits and transfers

[Raw measurements](../bench/results/scale-refresh.jsonl) · [CLI comparison](#small-file-transfers) · [Large files](#large-file-transfers) · [Profiles](#where-time-and-memory-went) · [Repeat the tests](#repeat-the-edit-tests)

On 2026-12-29 we compared [main at de50c73](https://github.com/wolvever/packfs/commit/de50c730d046d3e28089bfc8af430736f7cce4ea)
with the local changes. The workload uses [OpenAI Codex at 8b95df2](https://github.com/openai/codex/tree/8b95df2a1ec2f92e463d9030e131e6b5ca04f8a2).
The raw data includes 159 verified CLI trials, including the exploratory
runs and reruns. Each checkout and pull had to match all regular file
paths and SHA-256 digests.
These tests measure local storage. They do not measure S3 or BOS.

- Supply `--change` for each known edit at a fixed `--base`. If the list can
  omit changes, run a normal `sync`. A repeated named save now reads the
  named bytes and checks the current base. Each verified replay in these
  tests sent zero file bytes and kept its revision.
- For repeated changes to a large file, use `--chunk-files` from the first
  upload. In this run it reduced the median edit payload from 119,664,640
  to 214,743 bytes. It still read the local file and verified its digest.
  This run predates [incremental downloads](#incremental-downloads-and-upload-cpu).
- The clearest gains were in repeated saves, metadata work and buffer
  allocation. The full-tree tests gave mixed results. Keep the default
  transfer mode for a one-time large upload unless network cost matters
  more than CPU time.

### Small file transfers

The sample contains 4,096 UTF-8 files from 80 to 8,192 bytes, 9,563,577
bytes total. Each batch appended 11 bytes to each of 128 scattered files.
Ten batches touched 1,280 paths. Each tool started with an empty store.
Time is in ms. Initial size and growth use decimal MB. The first table is
one end-to-end comparison per tool. Use the paired results below to judge
the changes to PackFS.

| Tool | First | Unchanged | Checkout | Edit batch | Updated checkout | Initial MB | Growth MB |
|---|---:|---:|---:|---:|---:|---:|---:|
| PackFS local | 307 | 37 | 277 | 205 | 556 | 4.430 | 4.846 |
| LayerFS | 964 | — | 550 | 305 | 672 | 4.455 | 0.388 |
| rclone | 627 | 731 | 845 | 878 | 688 | 9.564 | 0.014 |
| JuiceFS | 16,806 | 1,424 | 1,535 | 1,226 | 1,539 | 15.097 | 0.330 |
| restic | 861 | 821 | 892 | 758 | 887 | 4.476 | 3.846 |
| Kopia | 731 | 304 | 1,766 | 368 | 991 | 10.572 | 5.114 |

LayerFS used a writable fork and a prepared list of text writes.
The runner excluded preparation and the fork from the edit time.
PackFS, rclone, JuiceFS, restic and Kopia inspected the source directory.
rclone used checksums. JuiceFS used local SQLite with `--check-all`.
Both kept a current copy. The other four tools kept revisions or backups.
Growth uses logical store bytes and includes the JuiceFS metadata files.
It excludes client caches, the checkout and allocated filesystem blocks.
The initial size includes unchanged checks where supported.

PackFS used the least time for the first upload and checkout in this
comparison. Its store grew by 4.85 MB. LayerFS added 0.39 MB and restic
added 3.85 MB. Before introducing a new storage format, measure how
often a batch rewrites most of a metadata page and how many old packs
remain reachable from retained revisions.

### Paired PackFS CLI measurements

Values are medians of per-run medians in ms. A negative change is a
shorter time. Time change compares the two column medians. Faster pairs
counts trials where local took less time. Paired change is the median
of the change within each pair. The two estimates can disagree on a busy
host. Pairs use the same input, operation and Go CPU setting.
They include process startup. The server stays up during a trial.
CLI time includes the local index, the service and I/O.

| Operation | Main ms | Local ms | Time change | Faster pairs | Paired change |
|---|---:|---:|---:|---:|---:|
| First upload, 4,096 files | 290.7 | 361.5 | +24.4% | 11/19 | -8.1% |
| Unchanged, 4,096 files | 41.4 | 41.5 | +0.2% | 8/19 | +7.2% |
| Fresh checkout, 4,096 files | 357.1 | 287.5 | -19.5% | 11/19 | -7.1% |
| Discover and upload 128 edits | 158.0 | 130.3 | -17.5% | 5/8 | -19.9% |
| Pull 1,280 edits | 224.6 | 178.9 | -20.3% | 4/8 | -3.8% |
| 128 named edits | 132.0 | 127.2 | -3.6% | 5/6 | -14.6% |
| Replay the last 128 edits | 60.9 | 22.9 | -62.4% | 5/6 | -63.9% |
| Pull 2,560 edits | 462.1 | 557.0 | +20.5% | 3/6 | +4.5% |
| 1 named edit, 100 revisions | 54.8 | 40.6 | -26.0% | 4/5 | -26.8% |
| Repeat the last edit | 76.4 | 27.7 | -63.8% | 5/5 | -76.4% |
| Pull 100 edits | 106.8 | 85.3 | -20.1% | 3/5 | -7.5% |
| First upload, full Codex | 1,531.5 | 1,873.8 | +22.4% | 4/7 | -0.4% |
| Fresh checkout, full Codex | 985.5 | 1,261.1 | +28.0% | 3/7 | +2.5% |

The full tree includes 10,693 files and 110,627,645 bytes. For the 4,096-file
sample we pooled the identical initial operations across the three edit
tests. A named run used 20 batches of 128 edits or 100 successive single
edits. A pull reused the original checkout after all edits. The initial
checkout wrote an empty destination. A single edit and a repeated save
are separate operations.

The isolated SDK test did not show a reliable time gain for one real
edit or for 1,024 indexed edits. The same operations allocated fewer
bytes. The no-index results apply only when the client has no index.

### Large file transfers

The source was a 119,664,640-byte TAR of the same commit. Three successive
revisions each overwrote a different 64 KiB region. After the first edit
the file is an opaque blob. The runner did not unpack it.

| Tool | First | Unchanged | Checkout | Edit batch | Updated checkout | Initial MB | Growth MB |
|---|---:|---:|---:|---:|---:|---:|---:|
| PackFS local | 1,102 | 7 | 528 | 980 | 283 | 22.614 | 1.959 |
| LayerFS | 1,864 | — | 671 | — | — | 29.674 | — |
| rclone | 466 | 526 | 685 | 871 | 413 | 119.665 | 0.000 |
| JuiceFS | 312 | 184 | 208 | 355 | 309 | 120.122 | 0.482 |
| restic | 2,192 | 919 | 746 | 726 | 998 | 22.337 | 1.631 |
| Kopia | 1,012 | 391 | 1,307 | 725 | 703 | 119.725 | 9.554 |

JuiceFS wrote and read the initial file fastest. It stored 120.12 MB.
PackFS used 22.61 MB and restic used 22.34 MB.
The LayerFS row uses the separate initial TAR trial. The text-write adapter
could not express a binary patch. A dash indicates no measurement.

| Operation | Main ms | Local ms | Time change | Faster pairs | Paired change |
|---|---:|---:|---:|---:|---:|
| Default, first upload | 2,474.1 | 1,860.6 | -24.8% | 3/4 | -21.3% |
| Default, one 64 KiB edit | 1,826.7 | 1,178.6 | -35.5% | 3/4 | -33.2% |
| Default, first download | 845.6 | 538.2 | -36.4% | 3/4 | -34.5% |
| Default, updated download | 556.2 | 476.3 | -14.4% | 2/4 | -1.0% |
| Default, pull over earlier file | 743.6 | 733.6 | -1.3% | 1/4 | +3.7% |
| Chunked, first upload | 2,693.3 | 2,580.4 | -4.2% | 4/8 | -4.7% |
| Chunked, one 64 KiB edit | 1,512.1 | 1,237.6 | -18.2% | 4/8 | -0.5% |
| Chunked, first download | 613.4 | 551.0 | -10.2% | 4/8 | +11.7% |
| Chunked, updated download | 718.5 | 554.7 | -22.8% | 5/8 | -14.5% |
| Chunked, pull over earlier file | 642.3 | 688.8 | +7.2% | 5/8 | -7.2% |

The default client sent the whole file each time. The chunked client
sent 22,182,957 bytes initially and 214,743, 270,633 and 184,554 bytes
for the edits. These are payload lengths reported by the client.
They exclude HTTP headers, chunk queries and receipts. The default
disk store grew by about 1.96 MB over the three edits. The chunked
store grew by about 3.16 MB. Transfer savings and retained storage
have different costs.

### Where time and memory went

| Stage | Main ms | Local ms | Main MB allocated | Local MB allocated | Faster pairs |
|---|---:|---:|---:|---:|---:|
| 20 edits, warm cache | 119.67 | 43.16 | 20.00 | 5.61 | 4/4 |
| 20 edits, cold cache | 127.27 | 43.19 | 20.82 | 6.42 | 4/4 |
| 1 edit, 40 revisions | 8.26 | 9.25 | 1.51 | 1.27 | 2/4 |
| 1 edit, 200 revisions | 13.18 | 9.17 | 1.44 | 1.08 | 5/6 |
| 1 named edit | 12.21 | 13.81 | 3.78 | 2.74 | 3/6 |
| 1 repeated save | 12.18 | 5.49 | 3.40 | 1.56 | 6/6 |
| 1,024 named edits | 50.28 | 50.81 | 14.97 | 12.71 | 4/6 |
| 1,024 repeated saves | 32.83 | 25.93 | 11.97 | 3.99 | 6/6 |
| 1,024 edits without a local index | 65.95 | 43.27 | 14.37 | 11.64 | 6/6 |
| 4,096 files, new directory | 92.13 | 51.68 | 13.30 | 9.70 | 4/4 |
| 4,096 files, replace existing | 412.98 | 194.57 | 14.03 | 12.37 | 4/4 |
| 119.7 MB, encode missing chunks | 984.14 | 814.48 | 327.46 | 58.40 | 4/4 |
| 119.7 MB, decode and hash | 467.12 | 378.75 | 13.46 | 9.03 | 4/4 |

Allocated MB is the total allocation per operation in decimal MB.
This figure does not measure peak memory. The profiles identify costs
within each process. CPU percentages include time in child functions.

- **Revision metadata.** In the baseline CPU profile, loading pages
  took 46.8% of sampled CPU. The service now remembers recent leaf
  replacements, splits repeatedly edited leaves into groups of 64 rows
  and reuses immutable page bytes in the bounded cache. It still commits
  through the object store. For 20 edits across 10,240 files, average
  page and view writes fell from 371,535 to 119,065 bytes per revision.
  Store reads fell from 17 to 2.5 with a warm cache. A cold cache needed
  18.82 reads, up from 17. A service with high request latency may pay
  more for those extra reads. The 40-revision single-edit run also
  showed a slowdown. The 200-revision run used fewer reads and bytes.
- **Small edits.** File system calls accounted for 38.6% of sampled
  CPU in the named upload test. The SDK avoids a second path lookup,
  defers eligible small file reads to the ZIP workers and keeps the
  committed listing after a merge. It preserves remote-only files and
  implicit parent directories. An explicit edit overrides a cached
  timestamp. Verified mode checks the selected data before upload.
  A stale base still follows the conflict or retry path.
- **Checkout.** System calls took 86.5% of sampled CPU. Rename took
  28.4% and open took 26.2%. Workers now start in separate ranges
  of the ZIP. The SDK skips redundant parent checks and reads the ZIP
  index from fixed-size buffers. It still checks each digest and
  replaces existing files atomically. A failed cache copy falls back
  to a download.
- **Large transfers.** The encoder removes duplicate chunks before
  scheduling work. Four reusable slots encode missing chunks in parallel
  and publish them in order. Retained payloads share one 32 MiB budget
  per upload. Excess chunk packs spill to temporary files. This budget
  excludes encoder buffers and metadata. The read path reuses bounded
  decoder buffers. The isolated encode test starts with a chunk plan.
  The isolated read test includes decompression and SHA-256.

### CPU checks

| Operation | Main CPU ms | Local CPU ms | Main elapsed ms | Local elapsed ms |
|---|---:|---:|---:|---:|
| Full tree upload | 7,208.1 | 5,803.2 | 2,301.5 | 1,773.2 |
| Full tree checkout | 5,896.8 | 6,487.4 | 1,773.6 | 1,902.7 |
| 128 edits with scan | 247.9 | 251.3 | 167.4 | 156.9 |
| 128 named edits | 102.8 | 80.1 | 81.6 | 63.5 |
| 1 named edit | 62.4 | 39.9 | 55.1 | 35.0 |
| Chunked upload | 4,464.4 | 7,434.6 | 2,715.4 | 4,355.4 |
| Chunked update | 1,784.1 | 1,495.4 | 1,742.8 | 1,459.8 |
| Chunked download | 1,378.9 | 2,162.5 | 640.9 | 1,164.2 |

The Linux runner added user and system CPU time for each CLI to the
change in the server process CPU counters. The latter have clock-tick
precision. Short calls have more rounding error. A parallel operation
can use more CPU time than its elapsed time. These rows use only the
last build. They are a subset of the paired tests above. The CPU check for the full
tree has four pairs. Chunk mode has five pairs, the directory scan has four and each named edit has two.

In the four final full-tree pairs, upload time and CPU both fell. In
the earlier three pairs, upload took longer each time. Across all seven
pairs the median within-pair change was under 1%. Full-tree checkout
and pulling 2,560 edited files still need work. Neither had a consistent
time gain. The smaller checkout probe isolates ZIP extraction and file
writes. It excludes the cost of serving a large mixed directory.

On the last five pairs, initial chunked uploads took more CPU and
elapsed time at the median. The same runs also had higher download
costs. For example, local first upload ranged from 1.34 to 6.44 seconds.
The local code was faster on four of eight initial uploads. Treat chunk mode
as a bandwidth option. The encoding probe alone cannot predict the
time for a full transfer. Test with a fixed CPU allocation and a remote
store before changing the default.

### Repeat the edit tests

Use the [same fixtures and tool binaries](#repeat-this-comparison).
Put the baseline under `$DATA/prelinux` and this build under
`$DATA/newlinux`. Both need `packfs` and `packfsd`. The CLI tests
use Go 1.27.0, Linux amd64, WSL2 and RAM-backed ext4 on an i5-1335U.
The Windows metadata tests use a simulated object store. The large
encode and read probes use a Windows disk and the same TAR. We used
LayerFS 2.0.1, rclone 1.68.2, JuiceFS 1.4.2, restic 0.20.0 and Kopia
0.23.1. The raw inputs record peer binary checksums.

```sh
export GOMAXPROCS=4
runner=bench/compare_layerfs.py
python3 "$runner" "$DATA" --batches 10 --batch-size 128 --runs 1 --projects codex-small \
  --tools pre new layerfs rclone juicefs restic kopia
python3 "$runner" "$DATA" --batches 10 --batch-size 128 --runs 3 --projects codex-small --tools new pre
python3 "$runner" "$DATA" --batches 20 --batch-size 128 --named --runs 2 --projects codex-small --tools new pre
python3 "$runner" "$DATA" --batches 100 --batch-size 1 --named --runs 2 --projects codex-small --tools new pre
python3 "$runner" "$DATA" --batches 3 --runs 1 --projects codex-tar --tools new pre rclone juicefs restic kopia
python3 "$runner" "$DATA" --batches 3 --chunk-files --runs 2 --projects codex-tar --tools pre new
python3 "$runner" "$DATA" --batches 3 --chunk-files --runs 3 --projects codex-tar --tools new pre
python3 "$runner" "$DATA" --compare --runs 4 --projects codex --tools pre new
python3 "$runner" "$DATA" --compare --runs 1 --projects codex-tar --tools new pre layerfs rclone juicefs restic kopia
go test ./server -run '^$' -bench BenchmarkNamedUploads -benchmem -benchtime=6x
go test ./sdk -run '^$' -bench BenchmarkCheckoutFiles -benchmem -benchtime=3x
unset GOMAXPROCS
go test ./internal/tree -run '^$' -bench BenchmarkChanges -benchmem -benchtime=40x
go test ./internal/tree -run '^$' -bench BenchmarkChanges/Spread -benchmem -benchtime=200x
export PACKFS_BENCH_FILE="$DATA/fixtures/codex/0.tar"
go test ./sdk -run '^$' -bench BenchmarkChunkPack -benchmem -benchtime=3x
go test ./internal/tree -run '^$' -bench BenchmarkBlockRead -benchmem -benchtime=6x
```

In the raw data, `pre` is main and `new` is the local build. The paired CLI
tables combine `paired` and `final` trials at `GOMAXPROCS=4`. The latter
include the final checks for implicit directories and copy sources.
The runner rotates tool order across repeated trials. `explore` identifies
the earlier runs at the default CPU setting, including intermediate code.
The paired results exclude these earlier runs. The stage probes isolate
specific changes. They ran separately from the CLI trials.
Host load varied, and some earlier pairs overlapped other local tests.
Use the profiles, transfer counts and repeated results together.

## GitHub main comparison

[Raw trials](../bench/results/peer-refresh.jsonl) · [Method](#what-the-six-tools-did) · [Reproduce](#repeat-this-comparison) · [Performance ideas](#ideas-to-test-in-packfs)

PackFS main was [ceef057](https://github.com/wolvever/packfs/commit/ceef057452a3e8335fe3acd94aa1f1ae9c067aad)
on 2026-12-29. This rerun compares local tool behavior on identical
input trees. The [previous cloud checks](#live-cloud-checks) remain
separate. The [earlier six-tool run](#six-tool-rerun) used the same
PackFS code. Differences between runs include host load.

On Codex, PackFS had the shortest median directory write (917 ms)
and checkout (709 ms) in the main comparison. The TAR changed the
ranking. JuiceFS and rclone wrote it in 361 and 373 ms. PackFS took
1,216 ms. PackFS stored 22.61 MB and restic stored 22.34 MB. The two
mirror configurations used about 120 MB each.

For a coding agent, upload a directory when you need individual files,
small updates or revision history. If a job only moves one archive,
compare a direct transfer before paying for local chunking.

### Directory operations and storage

| Five trees, ms | PackFS | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|
| First write | 75.2 | 178.7 | 326.1 | 2,294.3 | 770.1 | 383.3 |
| Unchanged | 8.3 | — | 166.2 | 371.1 | 721.1 | 333.0 |
| List | 10.0 | 19.1 | 147.2 | — | 643.4 | 292.8 |
| List again | 7.4 | 18.4 | 175.8 | — | 552.3 | 258.0 |
| Stat | 6.1 | 7.4 | 99.4 | — | — | — |
| Read file | 6.0 | 7.9 | 102.7 | — | 560.9 | 204.1 |
| Checkout | 49.0 | 63.9 | 497.3 | 477.6 | 654.6 | 761.9 |
| Publish edit | 19.0 | 30.7 | 226.7 | 303.4 | 656.7 | 255.9 |
| Checkout after edit | 50.5 | 54.4 | 236.6 | 322.1 | 677.1 | 260.2 |
| Read old file | 4.3 | 8.0 | — | — | 598.6 | 195.7 |
| History | 5.5 | 6.9 | — | — | 592.9 | 197.4 |
| Diff | 9.2 | 10.9 | — | — | 610.3 | 202.4 |
| Fork | — | 17.5 | — | — | — | — |
| Create directory | 12.9 | 38.0 | 125.7 | — | — | — |
| Copy file | 11.8 | 27.5 | 116.4 | — | — | — |
| Move file | 11.6 | 23.5 | 107.6 | — | — | — |
| Remove file | 10.9 | 31.1 | 130.5 | — | — | — |
| Remove directory | 12.8 | 27.2 | 105.9 | — | — | — |
| Restore file | 11.7 | 31.7 | — | — | — | — |
| Pin | 5.8 | — | — | — | — | — |
| List pins | 4.5 | — | — | — | — | — |
| Unpin | 6.6 | — | — | — | — | — |

| Store, decimal MB | PackFS | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|
| base-go | 0.1364 | 0.4859 | 0.2804 | 4.6012 | 0.1548 | 0.3401 |
| durabletask-python | 1.8738 | 2.1247 | 4.7290 | 9.1770 | 1.7572 | 4.8490 |
| skill-cli | 1.4840 | 1.6983 | 4.7789 | 9.2022 | 1.4163 | 4.8686 |
| toolworker | 5.9984 | 6.3562 | 21.3857 | 25.9606 | 5.9824 | 21.6347 |
| codex | 28.3455 | 29.4545 | 110.6276 | 117.7913 | 29.0570 | 112.6960 |
| Codex TAR | 22.6137 | 29.6781 | 119.6646 | 120.1218 | 22.3412 | 119.7247 |

### Codex as a directory and as a TAR

| Codex, ms | First write | Unchanged | List | Checkout | Publish edit | Checkout after edit |
|---|---:|---:|---:|---:|---:|---:|
| PackFS | 916.8 | 52.2 | 65.4 | 708.8 | 26.1 | 621.7 |
| LayerFS | 2,363.0 | — | 426.5 | 1,177.2 | 30.7 | 1,318.7 |
| rclone | 3,335.9 | 1,889.7 | 235.0 | 2,948.5 | 2,490.8 | 6,053.4 |
| JuiceFS | 23,180.5 | 3,913.5 | — | 3,373.6 | 2,814.3 | 5,726.7 |
| restic | 3,545.0 | 1,567.4 | 1,619.1 | 4,544.0 | 2,531.6 | 4,217.0 |
| Kopia | 1,972.8 | 838.7 | 419.0 | 5,452.6 | 331.4 | 1,657.8 |

| Codex TAR, ms | First write | Unchanged | List | Checkout |
|---|---:|---:|---:|---:|
| PackFS | 1,216.3 | 8.3 | 6.9 | 347.6 |
| LayerFS | 954.6 | — | 13.7 | 478.4 |
| rclone | 373.1 | 405.7 | 116.0 | 544.8 |
| JuiceFS | 360.7 | 240.2 | — | 316.1 |
| restic | 1,451.1 | 647.4 | 568.7 | 822.9 |
| Kopia | 548.0 | 231.4 | 280.5 | 1,813.8 |

The ranges below show minimum to maximum for three fresh stores per
input. The host load varied. Small gaps in overlapping ranges do not
establish a reliable speed ranking.

| Tool | Tree write, ms | Tree checkout, ms | TAR write, ms | TAR checkout, ms |
|---|---:|---:|---:|---:|
| PackFS | 846–1,547 | 617–1,292 | 952–2,631 | 342–357 |
| LayerFS | 2,098–2,457 | 888–1,298 | 697–1,066 | 477–1,404 |
| rclone | 1,717–5,176 | 2,485–5,495 | 355–1,259 | 333–1,008 |
| JuiceFS | 21,760–33,181 | 2,560–11,570 | 205–487 | 250–466 |
| restic | 2,348–3,923 | 3,007–6,971 | 1,277–1,473 | 630–1,716 |
| Kopia | 1,326–3,717 | 4,467–20,009 | 543–3,088 | 758–3,397 |

The directory has 10,693 regular files and 110.63 MB of data. The TAR
holds the same source as a single 119.66 MB file. The disk backend
[verifies and chunks large files](../internal/tree/blocks.go#L346-L405).
Direct S3 and BOS uploads skip this encoder. The TAR fixture gets a
fresh mtime. A repeat inside [two seconds](../sdk/index.go#L253-L260)
can require another hash pass.

### Twenty Codex edits

| Edits | Tool | Edit, ms | 20 writes, ms | Old read, ms | Checkout, ms | Growth, bytes |
|---|---|---:|---:|---:|---:|---:|
| One path | PackFS | 26.5 | 567.3 | 8.0 | 1,751.0 | 330,525 |
| One path | LayerFS | 39.6 | 985.8 | 16.0 | 1,599.4 | 5,440 |
| 20 paths | PackFS | 38.7 | 830.6 | 17.5 | 2,694.3 | 891,159 |
| 20 paths | LayerFS | 104.8 | 2,486.4 | 24.9 | 3,937.1 | 5,479 |

Each row summarizes three stores. The edit and old-read columns use
medians within a store. The total adds the 20 writes before taking the
median across stores. Each trial checked 21 revision reads and the full
final tree. Growth is the difference in logical file lengths. LayerFS
can reuse existing space. The table cannot tell how many bytes reached
the device.

| PackFS growth, bytes | Metadata pages | Revision views | Upload objects | Other |
|---|---:|---:|---:|---:|
| One path | 151,475 | 133,173 | 40,802 | 5,077 |
| 20 paths | 706,475 | 119,875 | 59,728 | 5,079 |

The medians in each column are independent. Pages and views account
for 86% and 93% of the two growth figures. [PackFS splits a leaf](../internal/tree/tree.go#L532-L546)
after two consecutive replacements in the same eligible page. That
helps a hot file. Spread edits can rewrite a [512-entry page](../internal/tree/pages.go#L98-L106)
for each small change.

Test a byte limit on compressed leaves before changing the storage
model. [LayerFS budgets 8 KiB per leaf for read-ahead](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/core/crates/layerfs-content/src/filesystem/tree/pages/read_ahead.rs#L11-L17).
Try 8, 16 and 32 KiB with PackFS range grouping. Compare the extra
page references per view, full-list reads, object requests and memory.
Keep independent, readable revisions and avoid a chain of deltas.

Before the edits, six PackFS stores also ran six warm calls of each
kind. Median listing time was 20.9 ms for HTTP through receipt of the
body and 137.5 ms for the CLI. The HTTP clock excludes JSON decoding.
Cached sync took 166.0 ms and forced verification took 401.5 ms.
Long-lived workers can reuse the SDK and cache. Use `--verify` when
local timestamps or file identities might be unreliable.

### Agent workflow controls

| Operation | Time, ms |
|---|---:|
| Capture one change | 33.3 |
| Sync after reversing that change | 581.6 |
| Sync with no changes | 280.5 |
| Pull unchanged revision | 211.7 |
| Pull one change | 279.8 |
| Check out edited tree into new directory | 3,696.6 |
| Export edited tree as ZIP | 594.9 |

These are separate Codex controls. Compare operations within the same
run. All three edited checkouts, incremental pulls and ZIP exports
passed the file checks. A pull over a clean checkout used a median
3,353 payload bytes and finished 13.2 times as fast as a fresh checkout.
The three ratios ranged from 11.0 to 20.6. For a builder that accepts
ZIP, export the revision. That step wrote a 29.13 MB archive and skipped
local extraction. It does not include any unpacking time at the builder.

- For an agent with a reliable list of edits, use [SDK Capture or sync --change](user-manual.md#capture-a-workspace)
  with the checkout base. Use a full sync when the change list may be
  incomplete. Ignore repeated notifications only after checking content and mode.
- For a worker switching revisions in a disposable checkout, use
  `packfs sync ./work / --pull --revision "$REV"`. Include `--delete`
  only to remove obsolete paths. Check `--dry-run` before replacing
  local work.
- [rclone copyto](https://rclone.org/commands/rclone_copyto/) took
  153.9 ms for the known file. The full checksum sync in the main
  comparison took 2,490.8 ms. These operations give different guarantees.

**Duplicate saves.** In each store, 20 identical named captures created
20 revisions, sent 34,320 bytes and grew storage by a median 154,534
bytes. A normal unchanged sync sent zero bytes and kept the revision.
LayerFS reported `unchanged` and the new branch had no commits. The
PackFS commands used fresh client tokens. This tests repeated edits with
equal contents, independent of retry handling.

**Revision size.** After those saves, the 21 [JSON views](../internal/tree/metadata.go#L101-L107)
used 114,858 bytes at the median. A size probe compressed each view
independently with zlib level 1 and counted four extra bytes per frame.
The result was 33,842 bytes, down 70.5%. Every view decoded to its
original bytes. This estimate covers views alone. It excludes metadata
pages and object request costs. First skip unnecessary revisions. Then
test framed views for real changes, including read latency, recovery
and compatibility with existing JSON.

### Compression controls on main

| Input | Policy | Write, ms | Checkout, ms | Store, MB |
|---|---|---:|---:|---:|
| codex | PackFS | 2,327.1 | 3,212.7 | 28.3455 |
| codex | Kopia | 3,645.1 | 15,845.4 | 112.7026 |
| codex | Kopia zstd-fastest | 2,474.4 | 9,952.7 | 30.6071 |
| codex-tar | PackFS | 2,562.3 | 687.8 | 22.6137 |
| codex-tar | Kopia | 3,418.5 | 4,201.5 | 119.7248 |
| codex-tar | Kopia zstd-fastest | 4,503.2 | 1,813.1 | 23.9030 |

[Kopia's default](https://github.com/kopia/kopia/blob/v0.23.1/snapshot/policy/policy_tree.go#L12-L17)
leaves file data uncompressed. These separate runs change that policy
and keep the inputs, checkout checks and command order rotation.

For the directory, enabling Kopia file compression reduced its store
from 112.70 to 30.61 MB. That cut the PackFS space advantage from 74.8%
to 7.4%. The compressed TAR gap was 5.4%. Compare policies before
attributing a space difference to deduplication. The time ranking for
the TAR changed between suites. Even the unchanged PackFS build took
1,216 ms in the main comparison and 2,562 ms here. Use the alternating
pairs below to evaluate the encoder change.

| Disk encoder | Write, ms | Write range, ms | Checkout, ms | Store, MB |
|---|---:|---:|---:|---:|
| Main | 1,169.9 | 961–1,325 | 349.1 | 22.6137 |
| SpeedFastest | 1,153.7 | 949–1,505 | 357.5 | 24.6994 |

Keep the current disk encoder. In six alternating TAR pairs the
temporary setting won four writes. Its median write time fell by 1.4%.
The median of the six paired reductions was 5.4%.
The write ranges overlap. The store grew by 9.2% in every pair and
the median checkout took 8.4 ms longer. No product code changed.

### What the six tools did

| Tool and version | Main feature | How to interpret this run |
|---|---|---|
| [PackFS ceef057](https://github.com/wolvever/packfs/tree/ceef057) | One writable head per root, immutable revisions, named pins and ZIP export. S3 or BOS can hold all durable state. | The CLI uses an already running local disk server. The client caches the sync index. |
| [LayerFS 2.0.1](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/README.md#L45-L64) | Agents can fork writable branches and mount workspaces. | Import, glob in pages of 1,000 entries and export. A fork has its own timing. A PackFS pin only retains a revision. |
| [rclone 1.68.2](https://rclone.org/docs/) | Copy and sync across storage providers. | Local mirror with checksums and four transfers. The destination holds the current files. |
| [JuiceFS 1.4.2](https://juicefs.com/docs/community/architecture/) | Shared POSIX filesystem with a separate metadata engine. | Four sync threads with full checks, SQLite metadata and local file storage. This measures CLI sync. It says little about mounted I/O. |
| [restic 0.20.0](https://restic.readthedocs.io/en/stable/050_restore.html) | Encrypted, deduplicated snapshots with selective restore. | Back up the directory again and restore to an empty target. |
| [Kopia 0.23.1](https://kopia.io/docs/features/) | Encrypted snapshots, retention policies and repository-wide deduplication. | Default policy. A separate control enables file compression. |

The [runner](../bench/compare_layerfs.py) used Linux amd64 on RAM-backed
ext4 in WSL2 (Linux 5.15.167.4, 12 logical CPUs, 7.6 GiB RAM).
The runner serialized the trials. Other test processes were active on
the same host for part of the run. Timings include CLI startup. They
exclude fixture preparation, empty store setup, server startup and the
independent verification pass. Each store starts empty. The runner
checked every regular file path and SHA-256 digest. The tests omit
symlinks, device files and permission checks. No fixture code ran.
These local measurements do not predict S3 or BOS latency.

The 111 verified trials cover 60 main comparisons, 12 edit histories,
9 workflow controls, 18 compression controls and 12 disk encoder runs.
All 252 historical file checks in the edit trials passed.

The four smaller trees ran once per tool. The Codex tree and its single
119.66 MB TAR each ran three times per tool. For repeated calls, take
the median within a trial, then across trials for that input. The
five-tree table gives each project one vote and reports the median.
A dash means the runner did not measure that operation. A tool can
still support it.

In the main comparison, the edit adds 19 bytes to one Markdown file.
PackFS and LayerFS receive the exact path. The other tools repeat a
full tree sync or backup. The post-edit checkout uses an empty directory.
The storage table sums file
lengths after the initial checkout and any unchanged runs. It includes
JuiceFS metadata and excludes client caches. It does not measure block
allocation, network traffic or a storage bill.

### Ideas to test in PackFS

| Peer implementation | PackFS experiment | What to measure |
|---|---|---|
| [LayerFS compares replacements](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/core/crates/layerfs-content/src/file/edit/noop.rs#L35-L57) | [Named capture](../sdk/changes.go#L95-L114) queues every named file. Compare digest, size and executable bit against a verified base in one batch. Keep the server's conflict and retry checks. | Repeated unchanged saves should send no bytes and create no revisions. A mode-only edit must still persist. |
| [Kopia assigns work to idle workers](https://github.com/kopia/kopia/blob/v0.23.1/snapshot/upload/upload.go#L166-L209) | Share a bounded CPU budget across [pack encoders](../sdk/pack.go) and simultaneous uploads. Fall back to inline work when saturated. | Measure CPU seconds, p95 write time and memory with 1, 4 and 16 concurrent clients. |
| [rclone checks both ends before splitting a transfer](https://github.com/rclone/rclone/blob/v1.68.2/fs/operations/multithread.go#L24-L51) | [Checkout](../sdk/pull.go) schedules direct transfers by file. For a single large remote object, test parallel ranges only with a stable object version and a seekable output. | Compare one and four streams on S3 and BOS. Include request count, retries and final digest verification. |
| [JuiceFS adapts read-ahead to sequential access](https://github.com/juicedata/juicefs/blob/v1.4.2/pkg/vfs/reader.go#L419-L448) | Let point lookups reuse a [cached metadata group](../internal/tree/pages.go#L212-L245) after a list. Keep cold random reads small. | Count extra object reads and bytes for list followed by stat, then for random lookups. Test eviction and cancellation. |
| [restic checks local blobs during restore](https://github.com/restic/restic/blob/v0.20.0/internal/restorer/restorer.go#L739-L811) | [Pull](../sdk/pull.go) already skips unchanged files. For large changed files, try reusing verified local parts when the server supplies trustworthy part hashes. | Change one part, check bytes fetched and time spent hashing. Keep atomic file replacement and whole-file validation. |

Keep the single writable head for shared projects. Give independent
readers a revision or named snapshot. If parallel agents must publish
divergent histories, a writable fork needs its own head and conflict
rules. A second snapshot name cannot provide that isolation.

### Repeat this comparison

Build PackFS at `ceef057` with Go 1.27.0, `CGO_ENABLED=0`, Linux amd64
and `-buildvcs=false`. Put `packfs` and `packfsd` under `$DATA/newlinux`.
Use the peer versions above and the [pinned trees](../bench/results/peer-refresh.jsonl).
Check each fixture hash before timing. See [fixture preparation](#reproduce-the-six-tool-comparison).

```sh
runner=bench/compare_layerfs.py
python3 "$runner" "$DATA" --operations --runs 1 \
  --projects base-go durabletask-python skill-cli toolworker codex \
  --tools new layerfs rclone juicefs restic kopia
python3 "$runner" "$DATA" --compare --runs 3 --projects codex-tar \
  --tools new layerfs rclone juicefs restic kopia
python3 "$runner" "$DATA" --operations --runs 2 --projects codex \
  --tools rclone juicefs restic kopia new layerfs
python3 "$runner" "$DATA" --edits 20 --runs 3 --projects codex --tools new layerfs
python3 "$runner" "$DATA" --edits 20 --spread --runs 3 --projects codex --tools layerfs new
```

The result file labels these suites `ops`, `tar6`, `codex2`, `edits` and
`spread`. The label `packfs` means the runner's `new`. The three extra
controls used temporary copies of the runner.

- `workflows` used three new Codex stores per tool. After checkout,
  wait 2.1 s before the first pull. Capture the unmodified README 20
  times with `--change README.md`. Set `--base` to the checkout revision,
  then use the revision from the previous response for each call.
  Measure each view with Python zlib level 1. Add four bytes per view
  and verify the decoded bytes.
  Append the runner's line. Capture once, pull the revision over the old
  checkout, download to an empty directory and export a ZIP. Check all
  three against the expected tree. Undo the edit locally, sync and sync
  three more times. For LayerFS, fork once and repeat `file write` on
  the original file 20 times. For rclone, use `copyto --checksum` for
  one changed file and verify its bytes. The first LayerFS control
  stopped when a temporary reporting helper lacked a Python import.
  The runner repeated that trial after the fix. The results
  contain only complete records.
- `compression` used [the Kopia control](#compression-and-checkout-controls)
  with three rotating trials per input. Read back the compression policy
  before each snapshot sequence.
- `speed` changed only `zstd.SpeedDefault` to `zstd.SpeedFastest` in
  [the disk writer](../internal/tree/blocks.go#L146-L157) with a Go
  build overlay. Put this build under `prelinux`. Set the TAR mtime to
  Unix time 1600000000 after copying it. Alternate `--compare --runs 6
  --projects codex-tar --tools pre new`. The raw label `fastest`
  identifies the temporary build.

## CPU cost and TAR checkout

[All trials](../bench/results/cpu-checkout.jsonl) ·
[Six tools](#six-tool-rerun) · [Cloud](#live-cloud-checks) ·
[Method](#repeat-the-cpu-and-checkout-tests)

### Paired upload and checkout

The candidate code is `805df85`. The control is `17c8ec0`, the upload change from PR 9. The candidate
uses ten ZIP encoders, three hash readers and version 2 disk recipes.
Each input ran on six fresh stores per build. All 24 listings and
checkouts matched the expected paths and SHA-256 hashes.

Times are milliseconds. CPU sums work on all threads. For total CPU,
sum client and server time in each run before taking the median.
The change column compares medians. The last two columns count faster
pairs and give the median of the six within-pair changes. Negative
values mean less time.

| Input | Metric | PR 9 | Candidate | Change | Lower | Paired change |
|---|---|---:|---:|---:|---:|---:|
| Tree | Upload | 2,517.8 | 1,797.1 | -28.6% | 6/6 | -25.0% |
| Tree | Upload client CPU | 9,944.0 | 7,518.0 | -24.4% | 6/6 | -26.1% |
| Tree | Upload server CPU | 3,815.0 | 3,245.0 | -14.9% | 4/6 | -8.7% |
| Tree | Upload total CPU | 13,719.0 | 10,790.7 | -21.3% | 6/6 | -20.3% |
| Tree | Checkout | 2,424.4 | 1,942.7 | -19.9% | 5/6 | -13.6% |
| Tree | Checkout client CPU | 6,997.7 | 5,453.6 | -22.1% | 5/6 | -15.5% |
| Tree | Checkout server CPU | 545.0 | 580.0 | +6.4% | 2/6 | +1.7% |
| Tree | Checkout total CPU | 7,682.7 | 5,969.0 | -22.3% | 5/6 | -14.5% |
| TAR | Upload | 3,934.2 | 3,735.0 | -5.1% | 4/6 | -6.7% |
| TAR | Upload client CPU | 824.6 | 605.0 | -26.6% | 4/6 | -33.1% |
| TAR | Upload server CPU | 8,255.0 | 5,080.0 | -38.5% | 6/6 | -29.2% |
| TAR | Upload total CPU | 9,031.2 | 5,617.8 | -37.8% | 6/6 | -29.2% |
| TAR | Checkout | 1,272.9 | 854.5 | -32.9% | 6/6 | -28.1% |
| TAR | Checkout client CPU | 1,261.6 | 841.7 | -33.3% | 5/6 | -20.7% |
| TAR | Checkout server CPU | 2,310.0 | 870.0 | -62.3% | 6/6 | -62.0% |
| TAR | Checkout total CPU | 3,656.6 | 1,821.7 | -50.2% | 6/6 | -49.0% |

The Codex tree upload used **21.3% less total CPU** and took **28.6%
less time**. SDK CPU fell 24.4%. The TAR upload used **37.8% less
total CPU** and took **5.1% less time**. Its checkout took **32.9% less
time** and used **50.2% less CPU**. Both inputs used less upload CPU
in every pair. The TAR upload was faster in four pairs. The disk store
changed from 28.341 to 28.345 MB for the tree and from 22.880 to
22.614 MB for the TAR.

The shared host was busy. One control TAR upload took 14.49 seconds.
PackFS TAR uploads in the separate six-tool test ranged from 2.19 to
11.13 seconds. All samples are included. Treat the changes as estimates
for this host. The CPU direction was more consistent. After 20 complete
trials, one server missed the three-second readiness check. The runner
resumed the four remaining trials with a 30-second readiness timeout.
Startup is outside the clocks. No timed result was discarded.

### Profile and decisions

The [earlier comparison](#storage-checkout-and-sync) showed higher CPU
and a TAR checkout increase from 538 to 656 ms. PR 9 changed upload
scheduling and left the TAR reader intact. Three new pairs comparing
`0a74356` with PR 9 measured 877 and 421 ms for TAR checkout. These
runs did not reproduce the original slowdown. Host load varied. The
profiles identify where the reader spends time but cannot establish
why the earlier sample slowed down.

- **ZIP creation.** The level 6 match finder accounted for 56.5% of sampled
  client CPU, including callees. PR 9 could run eight readers beside
  twelve encoders. Reducing only the reader count to two gave mixed
  results and slowed the first four complete tree trials. The final
  [SDK](../sdk/pack.go) uses three readers and up to ten encoders for
  large batches. It sets level 6 explicitly on the klauspost encoder.
  Level 5 stored 28.69 MB versus 28.34 MB at level 6. Both file reads,
  path order, digest checks and the buffer limit remain in place.
- **Disk upload.** DEFLATE match search accounted for 62.7% of sampled
  server CPU. New compressed blocks use one bounded Zstandard frame.
  The writer reuses a pending match before it starts a second encode.
  All 201 Codex TAR chunks were distinct. Pending reuse only helps
  repetitive inputs.
- **TAR checkout.** DEFLATE Huffman decoding accounted for 71.1% of
  sampled server CPU. Four decoding slots now read mixed legacy and new
  blocks. Each slot reuses decoder state. A separate Windows test on
  warm packs timed decoding into a SHA-256 writer. Six alternating pairs
  cut median CPU from 1,140 to 602 ms, elapsed time from 530 to 263 ms
  and allocated bytes from 6.92 to 5.74 MB. All digests matched.
  [Upgrade disk readers and collectors](design.md#disk-storage-and-repeated-blobs)
  before resuming writes. Direct cloud uploads keep their original format.

The stage timers ran in separate binaries. Times can overlap. `unzip`
measures the server's ZIP content checks. `stall` measures the writer's
wait for queued jobs and is part of `blocks`.

| Input | Stage, ms | PR 9 | Candidate | Change | Lower | Paired change |
|---|---|---:|---:|---:|---:|---:|
| Tree | scan | 132.2 | 158.9 | +20.3% | 3/6 | +2.7% |
| Tree | pack | 1,399.8 | 1,299.2 | -7.2% | 4/6 | -5.8% |
| Tree | send | 182.1 | 168.7 | -7.3% | 2/6 | +6.6% |
| Tree | unzip | 363.0 | 355.7 | -2.0% | 3/6 | +2.2% |
| Tree | pages | 117.9 | 109.7 | -7.0% | 5/6 | -12.2% |
| TAR | scan | 545.7 | 465.6 | -14.7% | 4/6 | -9.4% |
| TAR | send | 610.6 | 508.0 | -16.8% | 3/6 | +0.4% |
| TAR | blocks | 2,326.7 | 2,346.8 | +0.9% | 4/6 | -9.4% |
| TAR | stall | 238.4 | 82.6 | -65.4% | 6/6 | -57.9% |

The wait for disk encoders dropped in every pair, yet the complete
block stage took about the same median time. The tree scan took longer
in three pairs. Server CPU during tree checkout also rose by 35 ms.
The total CPU figures include these costs.

### Six-tool rerun

The [same operation definitions](#five-directory-inputs) apply. Take
the median per project first, then the median across five projects.
A dash marks an unmeasured operation. All 60 directory checkouts and
18 single-file TAR checkouts matched. Each tree ran once per tool.
The single TAR ran three times per tool.

| Operation, ms | PackFS | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|
| First write | 321.0 | 337.3 | 690.0 | 5,179.4 | 1,624.0 | 1,149.7 |
| Unchanged sync | 15.3 | — | 497.6 | 1,104.9 | 924.8 | 759.3 |
| List | 21.1 | 54.5 | 377.4 | — | 896.2 | 785.8 |
| List again | 28.1 | 49.1 | 394.0 | — | 790.3 | 1,077.7 |
| Stat | 13.2 | 24.5 | 308.0 | — | — | — |
| Read file | 11.2 | 19.2 | 274.9 | — | 654.4 | 775.4 |
| Checkout | 155.8 | 334.2 | 708.5 | 1,347.2 | 1,307.3 | 2,229.8 |
| Publish edit | 31.7 | 96.7 | 636.3 | 1,545.1 | 801.7 | 862.0 |
| Checkout after edit | 202.9 | 160.3 | 574.8 | 1,145.7 | 1,089.6 | 1,202.8 |
| Read old file | 8.1 | 12.5 | — | — | 727.5 | 752.5 |
| History | 10.5 | 24.7 | — | — | 633.5 | 736.9 |
| Diff | 11.6 | 20.2 | — | — | 774.2 | 671.7 |
| Fork | — | 48.8 | — | — | — | — |
| Create directory | 28.6 | 81.4 | 395.3 | — | — | — |
| Copy | 23.2 | 111.2 | 270.7 | — | — | — |
| Move | 22.8 | 65.2 | 336.9 | — | — | — |
| Remove file | 19.4 | 65.1 | 367.9 | — | — | — |
| Remove directory | 22.9 | 69.0 | 379.5 | — | — | — |
| Restore file | 23.1 | 49.6 | — | — | — | — |
| Pin | 13.0 | — | — | — | — | — |
| List pins | 10.1 | — | — | — | — | — |
| Unpin | 16.2 | — | — | — | — | — |

| Stored, decimal MB | PackFS | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|
| base-go | 0.1364 | 0.4859 | 0.2804 | 4.5848 | 0.1548 | 0.3401 |
| durabletask-python | 1.8738 | 2.1246 | 4.7290 | 9.1605 | 1.7575 | 4.8493 |
| skill-cli | 1.4840 | 1.6983 | 4.7789 | 9.2022 | 1.4175 | 4.8687 |
| toolworker | 5.9984 | 6.3562 | 21.3857 | 25.9729 | 5.9840 | 21.6349 |
| codex | 28.3454 | 29.4545 | 110.6276 | 117.7995 | 29.0613 | 112.7007 |
| Codex TAR | 22.6137 | 29.6740 | 119.6646 | 120.1218 | 22.3368 | 119.7248 |

| Codex tree, ms | Upload | Unchanged | List | Checkout | Edit | Checkout after edit |
|---|---:|---:|---:|---:|---:|---:|
| PackFS | 2,451.0 | 91.1 | 135.1 | 1,911.8 | 26.8 | 2,506.4 |
| LayerFS | 7,476.4 | — | 1,396.7 | 2,336.9 | 96.0 | 2,879.2 |
| rclone | 5,929.4 | 4,156.2 | 575.4 | 7,660.3 | 6,573.1 | 9,520.4 |
| JuiceFS | 84,507.3 | 5,602.8 | — | 9,401.8 | 7,497.0 | 10,473.6 |
| restic | 4,978.6 | 3,139.4 | 2,654.3 | 5,592.9 | 1,456.7 | 4,712.2 |
| Kopia | 3,375.9 | 1,349.0 | 1,043.5 | 13,423.1 | 814.7 | 2,364.6 |

| Codex TAR, ms | Upload | Unchanged | List | Checkout |
|---|---:|---:|---:|---:|
| PackFS | 4,051.2 | 11.4 | 10.0 | 812.5 |
| LayerFS | 1,366.9 | — | 28.6 | 1,126.1 |
| rclone | 754.3 | 685.2 | 134.8 | 711.3 |
| JuiceFS | 556.8 | 458.9 | — | 867.8 |
| restic | 1,545.1 | 530.0 | 483.9 | 1,212.2 |
| Kopia | 2,303.4 | 498.3 | 537.4 | 2,289.8 |

In this run, PackFS completed the Codex tree upload and checkout first.
It had the slowest TAR upload of the six tools. The disk backend stages,
checks, chunks and compresses the TAR on the server. It used 22.61 MB
on disk for the 119.66 MB input. Direct S3 and BOS transfers skip disk
compression.

These are local CLI tests. PackFS keeps a server running. The tools
differ in compression, version history, checksum policies and startup
cost. The unchanged TAR can fall inside the two-second stamp check.
Some live tests ran at the same time as the six-tool trials. Use the
paired results for changes in PackFS, not comparisons across sessions.

### Live cloud checks

On Windows, the [cloud tests](../server/cloud_test.go) exercised
the 452-file skill-cli tree, the Codex TAR, snapshots, unusual names
and multipart uploads. The multipart checks cover strict validation,
provider CRC32, direct downloads and reuse. The harness used a unique
prefix per run and raised the fixture ceiling for the 119.66 MB TAR.
The two providers shared a busy host and network. Each time below is
one observation. Use these results to check behavior only.

| Store | Input | Upload, ms | Cold list | Checkout | Unchanged sync | Export |
|---|---|---:|---:|---:|---:|---:|
| BOS | mixed | 14,274 | 465 | 12,935 | 494 | 6,074 |
| BOS | codex-tar | 38,245 | 157 | 13,159 | 633 | 24,969 |
| S3 | mixed | 20,332 | 864 | 6,347 | 266 | 2,338 |
| S3 | codex-tar | 444,156 | 27,658 | 31,974 | 1,376 | 52,247 |

Both providers passed all five workloads. The mixed tree ran again with
the final SDK on both stores. The table uses those later observations.
The other cases used the same server. Only `sdk/pack.go` changed
between the two client builds. The TAR uses direct multipart transfers
and bypasses the ZIP encoder. All four displayed checkouts sent no source
bytes and made no PUTs on the following sync.

The raw records include 12 successful and four unsuccessful attempts.
The first BOS TAR run hit the fixture size limit before upload. S3 had
one failed batch edit, one storage HTTP 500 during sync and one failed
presigned part PUT. No detailed provider error was captured for the edit
or PUT. Both workloads passed serial retries in new prefixes. No root
cause was established for those failures.

Cleanup removed 158 objects across 16 test prefixes and verified all
prefixes empty. BOS also reported no incomplete multipart uploads.
S3 denied multipart inventory. No tracked abort reported an error.
The test cannot confirm an empty S3 multipart inventory.

### Repeat the CPU and checkout tests

Use the [runner](../bench/profile_upload.py), the [pinned inputs](../bench/results/cpu-checkout.jsonl)
and the [six tools](#repeat-the-peer-tests). The Linux amd64 tests ran on
RAM-backed ext4 in WSL2, with 12 logical CPUs and Go 1.27. Build the
CLI and server from `17c8ec0` in `prelinux` and this revision in `newlinux`.
Use the current runner for both. Run the following from a clean scratch
directory with `DATA` set to the directory that contains the fixtures
and binaries. For the second command, build `prevplinux` and `finalplinux`
with the [timer overlays](#repeat-the-upload-profile).

```sh
python3 profile_upload.py run "$DATA" --wall-only --checkout --runs 6 --tools pre new
python3 profile_upload.py run "$DATA" --runs 6 --tools prevp finalp
```

Use `finalpair` for CLI times, `finalstage` for timers and `ops` and `tar6`
for the six tools. `baseline`, `initial` and `stages` are the initial
reproduction and the two-reader experiment. The three `ziptrial` sets
vary ZIP encoder, worker count and reader count using the PR 9 server.
`balanced` uses the final ZIP settings and `five` uses level 5. The Windows
`tar/probe` used a temporary version of the [transfer probe](../internal/tree/transfer_probe_test.go).
It alternated the two recipe writers with a warmup and six measured reads
per codec. It timed decoding with four slots into a SHA-256 writer with
128 MiB of cache. The table excludes warmups. `pprof` holds sampled CPU summaries for PR 9.

## Six tools and code review

This earlier run used `17c8ec0`. See the [newer results](#six-tool-rerun)
for the updated SDK and disk writer.

PackFS had the shortest first write on four trees with 100 to 1,061 files.
On Codex, Kopia and restic finished the first write sooner. PackFS stored
the fewest bytes on that tree. A separate test below changes Kopia's
compression policy. It also shows how much first-write time varied.

[Raw results](../bench/results/peer-review.jsonl) ·
[Runner](../bench/compare_layerfs.py) ·
[How to repeat](#repeat-the-peer-tests) ·
[Code changes to test](#what-to-try-next)

### Five directory inputs

Each cell is a median across five GitHub trees. Each tool ran once on
each tree. For unchanged sync, stat and read, take the median of three
calls per tree first. A dash means this test did not measure the operation.
All 60 directory checkouts matched the expected regular file paths and
SHA-256 hashes.

| Operation, ms | PackFS | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|
| First write | 60.7 | 97.0 | 138.5 | 1,045.6 | 804.5 | 258.4 |
| Unchanged sync | 7.4 | — | 110.3 | 179.9 | 701.2 | 206.2 |
| List | 6.8 | 19.1 | 84.0 | — | 714.1 | 224.8 |
| List again | 7.5 | 17.9 | 87.9 | — | 719.6 | 235.0 |
| Stat | 5.5 | 6.4 | 74.1 | — | — | — |
| Read file | 4.5 | 6.6 | 71.1 | — | 684.0 | 181.8 |
| Checkout | 41.8 | 55.8 | 165.2 | 187.3 | 820.1 | 402.3 |
| Publish edit | 19.7 | 27.9 | 123.7 | 179.9 | 686.2 | 246.6 |
| Checkout after edit | 49.3 | 62.6 | 152.5 | 186.3 | 693.2 | 265.5 |
| Read old file | 4.7 | 7.3 | — | — | 651.9 | 210.4 |
| History | 4.7 | 5.6 | — | — | 664.1 | 209.7 |
| Diff | 6.1 | 7.9 | — | — | 672.2 | 200.4 |
| Fork | — | 12.7 | — | — | — | — |
| Create directory | 10.0 | 30.7 | 70.8 | — | — | — |
| Copy | 11.6 | 29.9 | 74.6 | — | — | — |
| Move | 12.2 | 25.1 | 71.6 | — | — | — |
| Remove file | 12.9 | 26.4 | 80.2 | — | — | — |
| Remove directory | 12.4 | 23.9 | 71.9 | — | — | — |
| Restore file | 12.4 | 23.3 | — | — | — | — |
| Pin | 6.0 | — | — | — | — | — |
| List pins | 4.9 | — | — | — | — | — |
| Unpin | 7.3 | — | — | — | — | — |

The clocks include CLI startup. PackFS keeps a local HTTP server running.
LayerFS starts one process per 1,000 listing entries. Its edit time excludes
the fork. PackFS and LayerFS receive a changed path. The other tools
revisit the tree. rclone and JuiceFS mirror it. restic and Kopia record
backups. These commands provide different history and verification guarantees.

| Logical store, MB | PackFS | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|
| base-go | 0.1364 | 0.4859 | 0.2804 | 4.5971 | 0.1548 | 0.3401 |
| durabletask-python | 1.8738 | 2.1247 | 4.7290 | 9.1523 | 1.7574 | 4.8489 |
| skill-cli | 1.4776 | 1.6983 | 4.7789 | 9.2022 | 1.4163 | 4.8686 |
| toolworker | 5.9984 | 6.3562 | 21.3857 | 25.9688 | 5.9821 | 21.6350 |
| codex | 28.3413 | 29.4504 | 110.6276 | 117.7913 | 29.0515 | 112.7063 |

Sizes sum file lengths after the first checkout, including JuiceFS metadata
and excluding separate client caches. MB means 1,000,000 bytes. Length
growth can hide writes to space a store already owns. See the
[LayerFS check](../bench/results/layerfs-extent-check.jsonl).

### Codex directory and single TAR

The directory contains 10,693 regular files and 110.63 MB. The TAR is
one 119.66 MB file. The runner skips one non-regular tree entry.
The directory rows show a single trial. The TAR rows show medians of
three trials with rotating tool order. All 18 TAR checkouts matched.

| Tree, ms | First write | Unchanged | List | Checkout | Edit | Checkout after edit | Growth, bytes |
|---|---:|---:|---:|---:|---:|---:|---:|
| PackFS | 2,175.4 | 159.4 | 137.7 | 2,570.9 | 72.4 | 2,954.9 | 40,680 |
| LayerFS | 4,022.2 | — | 700.6 | 3,255.4 | 79.4 | 3,330.7 | 2,069 |
| rclone | 3,077.5 | 1,991.8 | 201.9 | 2,482.6 | 2,111.1 | 3,177.8 | 19 |
| JuiceFS | 25,335.6 | 1,843.8 | — | 2,654.5 | 1,718.4 | 2,344.8 | 19 |
| restic | 1,741.6 | 1,008.7 | 978.5 | 1,320.7 | 865.2 | 1,287.3 | 9,052 |
| Kopia | 1,080.6 | 304.0 | 246.5 | 4,125.1 | 326.0 | 1,372.4 | 10,058 |

Growth includes the 19-byte edit and, for LayerFS, the branch fork.
Use the [repeated edit test](#codex-updates-and-metadata) for a longer
series that excludes the fork.

| TAR, ms | First write | Unchanged | List | Checkout | Stored, MB |
|---|---:|---:|---:|---:|---:|
| PackFS | 1,146.1 | 7.3 | 5.4 | 363.1 | 22.8804 |
| LayerFS | 519.1 | — | 8.1 | 462.9 | 29.6740 |
| rclone | 422.2 | 395.7 | 76.3 | 367.5 | 119.6646 |
| JuiceFS | 281.8 | 205.5 | — | 327.5 | 120.1218 |
| restic | 1,165.8 | 677.4 | 626.2 | 725.5 | 22.3365 |
| Kopia | 629.5 | 185.1 | 160.1 | 795.9 | 119.7247 |

The runner gives the TAR a fresh timestamp. PackFS rechecks files
[less than two seconds old](../sdk/index.go#L253-L262). The first
TAR trial took 204.6 ms for an unchanged sync. The later trials took
7.3 and 4.8 ms. Report file age when comparing sync times.

### Compression and checkout controls

[Kopia's default policy](https://github.com/kopia/kopia/blob/v0.23.1/snapshot/policy/policy_tree.go#L10-L17)
compresses metadata and leaves file data uncompressed. This control used
the same input digests and three fresh stores per tool and input. All
18 checkouts matched. The range covers the fastest and slowest first write.

| Input | Tool | First write, ms | Range, ms | Stored, MB | Checkout, ms | Unchanged, ms |
|---|---|---:|---:|---:|---:|---:|
| Tree | PackFS | 1,333.5 | 1,049–1,583 | 28.3413 | 1,755.5 | 71.5 |
| Tree | Kopia | 1,041.9 | 935–1,114 | 112.6939 | 4,596.8 | 402.0 |
| Tree | Kopia, zstd-fastest | 1,704.8 | 1,090–2,102 | 30.5970 | 4,274.7 | 522.5 |
| TAR | PackFS | 961.1 | 918–1,033 | 22.8804 | 420.4 | 7.3 |
| TAR | Kopia | 665.9 | 556–712 | 119.7246 | 981.7 | 176.0 |
| TAR | Kopia, zstd-fastest | 871.3 | 862–963 | 23.9029 | 695.7 | 197.7 |

In the control, PackFS took 28% longer than default Kopia on the tree
and used 75% less space. With file compression on, Kopia used 30.60 MB. PackFS took
22% less time on the tree and 10% more on the TAR than that configuration.
The tree timing ranges overlap. Three runs give no stable speed ranking.

On a separate Codex store, the first checkout took 811.5 ms.
Four warm checkouts per setting took a median of 675.0 ms with
four workers and 713.8 ms with eight. Four ZIP exports took
42.2 ms. All nine checkouts and four ZIPs matched the tree.
Eight workers won two of four pairs. Keep the default of four for now.
Export skips local extraction. Use it when a builder accepts a ZIP.
Keep [raw ZIP entry reuse](../internal/tree/transfer.go#L533-L592)
and the [verified checkout](../sdk/pull.go#L202-L218) for editable trees.

### What to try next

The following tests count work. They do not predict network latency.
A temporary build tested these changes against `17c8ec0`. The newer
[disk writer](#profile-and-decisions) now reuses pending chunks.

| Probe | Main | Temporary build |
|---|---:|---:|
| Publish 20 unchanged full captures | 0 revisions | 0 revisions |
| Publish 20 unchanged named captures | 20 revisions, 3,520 bytes sent | 0 revisions, 0 bytes sent |
| Same named captures with file reuse | 20 revisions, 3,520 bytes sent | 0 revisions, 0 bytes sent |
| Eight lookups after a list, extra page reads | 8 | 0 |
| Encode eight identical 1 MiB chunks, four / eight slots | 5 / 8 | 1 / 1 |
| Encode Codex TAR chunks, four / eight slots | 201 / 201 | 201 / 201 |

1. **Skip unchanged named files.** [LayerFS checks for identical edits](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/core/crates/layerfs-content/src/file/edit/noop.rs#L35-L57).
   [SyncChanges](../sdk/changes.go#L95-L114) queues each named file.
   The probe compared one 12,288-byte file against its base with one
   extra stat per save. For production, batch checks against the pinned
   base or use verified local state. Keep mode changes, missing-base
   errors, conflict checks and retry receipts. Do not trust a claimed digest alone.
2. **Share page reads.** [JuiceFS shares pending data reads](https://github.com/juicedata/juicefs/blob/v1.4.2/pkg/chunk/cached_store.go#L676-L702).
   [PackFS](../internal/tree/pages.go#L212-L245) caches groups for listings
   and individual pages for lookups. The probe let a lookup use a cached
   or pending group, checked the range and decoded that page. A cold
   lookup still requests a range. Test eviction, cancellation and short reads.
3. **Bound maintenance work.** [restic weighs unused bytes and rewrite cost](https://github.com/restic/restic/blob/v0.20.0/internal/repository/prune.go#L503-L545).
   [Compact](../internal/tree/compact.go#L27-L76) reads every current
   page before it checks the pack budget. Count metadata reads separately.
   A zero pack budget still allows adjacent pages to merge. Test optional per-page
   counts to skip pairs that cannot fit. For larger jobs, bound each batch and
   recheck the current revision and retained references.
4. **Test a shared CPU and memory limit.** [Kopia uses idle workers or works inline](https://github.com/kopia/kopia/blob/v0.23.1/snapshot/upload/upload.go#L166-L192).
   Use that pattern across concurrent [ZIP checks](../internal/tree/transfer.go#L230-L259)
   and [page encoders](../internal/tree/pages.go#L104-L126). Test one, four
   and sixteen concurrent clients. Measure throughput, p95 and peak memory.
5. **Stream the cold comparison.** [rclone walks two sorted lists](https://github.com/rclone/rclone/blob/v1.68.2/fs/march/march.go#L310-L378).
   [Sync](../sdk/sync.go#L365-L405) builds a second remote map after
   listing. Test ordered pages at a fixed revision against sorted local
   paths. Measure peak memory at 200,000 files. Keep the warm index.
   A failed listing must never cause a delete.
6. **Skip duplicate encodes only on the disk path.** [restic reserves work before encoding](https://github.com/restic/restic/blob/v0.20.0/internal/repository/repository.go#L965-L978).
   [PackFS](../internal/tree/blocks.go#L176-L233) can detect duplicates
   after encoding. The probe waited for a pending match in the same
   writer. Give this lower priority. Every Codex TAR chunk was distinct.
   Direct object uploads bypass this disk path.

### Metadata at larger sizes

The probe used zero-byte files in one directory. It listed 4,096 entries
with a 64 MiB cache and read eight paths 512 names apart. The listing
used two page-object reads at each size. A second pass over adjacent
names used zero. A separate cold `Compact(ctx, 0)` reported zero pack
bytes in every case. The last column counts its page reads only.

| Files | Pages | Initial view, bytes | New view bytes for 20 mode changes | Cold compaction reads |
|---|---:|---:|---:|---:|
| 4,096 | 9 | 1,220 | 40,799 | 9 |
| 10,693 | 21 | 2,686 | 70,137 | 21 |
| 100,000 | 196 | 23,773 | 491,858 | 196 |
| 200,000 | 391 | 47,275 | 961,921 | 391 |

[Commit](../internal/tree/tree.go#L526-L551) reuses unchanged pages but
writes all their references into each view. [LayerFS reuses unchanged subtrees](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/core/crates/layerfs-content/src/filesystem/tree/pages/merge.rs#L1-L11).
Test a second immutable index level only if view size limits real workloads.
It adds a cold read. All durable state can stay in the object store.

### Repeat the peer tests

Use the [fixture commits](../bench/results/peer-review.jsonl) and
[runner](../bench/compare_layerfs.py). The host ran Linux amd64 under
WSL2 on RAM-backed ext4 with 12 logical CPUs. The tools ran one at a time
with fresh local stores. This test includes no live S3 or BOS requests.
The earlier [cloud results](#s3-and-bos-on-the-final-build) use another build.

- Use PackFS `17c8ec0` (Go 1.27, `new`), LayerFS 2.0.1, rclone 1.68.2,
  JuiceFS 1.4.2, restic 0.20.0 and Kopia 0.23.1. Verify the release
  binaries before running them. The runner uses four mirror workers,
  rclone `--checksum` and JuiceFS `--check-all` with SQLite and a file store.
- Select `--tools new layerfs rclone juicefs restic kopia`. Run
  `--operations --runs 1 --projects base-go durabletask-python skill-cli toolworker codex`
  and `--compare --runs 3 --projects codex-tar`.
- For the compression control, run `--compare --runs 3 --projects codex codex-tar`
  with PackFS, Kopia and a second Kopia store. On the second store run
  `kopia policy set --global --compression=zstd-fastest` before the first
  snapshot. Rotate tool order. For the checkout control, use a fresh
  PackFS store. After one checkout, alternate `--workers 4` and `--workers 8`
  in four pairs. Export once after each pair. Verify each output outside the timer.
- The raw rows marked `probe` and `scratch` record separate Windows Go
  tests on the disk backend. They use the inputs above. The temporary
  variants demonstrate work counts only. They have no production validation.

## First upload profile and fixes

The ordinary CLI took **8.2% less time** to upload the 10,693-file Codex
tree and **21.3% less time** to upload the same project as a single
119,664,640-byte TAR. Each input improved in four of six pairs in the
full checkout test. Small inputs had mixed results. The CPU and elapsed
time results below show why one run cannot predict performance on
another host.

### What caused the reported slowdown

The [previous three pairs](#paired-comparisons-with-the-previous-default)
showed a 43.6% increase on the tree and a 20.4% increase on the TAR.
Those percentages compare two sample medians. The original tree ratios
ranged from 0.66 to 2.01. No stage trace exists for those exact runs.
The following comparison used the same source digest and three builds.

- **A** is `f8cc17f` with plain pages.
- **B**, or Before, is `0a74356` with grouped pages, adaptive splits
  and streaming disk staging.
- **C**, or Now, is the upload optimization in this change.

In the [stage runs](#upload-stage-times), B took 7.2% longer than A
on the tree and 10.5% less time on the TAR. These runs did not reproduce
the size or even both signs of the earlier differences.

**Tree.** B compressed metadata in series. Saving pages rose from 60 to
106 ms. A new upload cannot trigger the repeated-edit split. Most time
went to ZIP creation and verification. Both already existed in A.
The SDK waited for the slowest file in every batch before it could
emit the next one. The server gave each worker a fixed stride through
the archive, even when entries differed greatly in size.

**TAR.** The upload has one entry, below the page compression threshold.
Disk commit checks the staged bytes, creates content-defined chunks and
compresses them. A four-slot queue sometimes had to wait for the oldest
chunk before accepting more input. In B this wait took 482 ms at the
median. The transfer itself took 505 ms, compared with 503 ms in A.
There is no evidence here that staging the whole file in memory again
would help.

### Full checkout comparison

The [72 trials](../bench/results/first-roundtrip.jsonl) used six fresh
stores per build and input. Each trial included an upload, three
unchanged syncs, two listings and a full checkout. All 72 restored
trees matched every regular path and SHA-256. Each sync sent zero file
bytes. The table measures the first upload in milliseconds. Median
change compares the two column medians. Paired change takes the median
of the six per-pair percentage changes. Negative means faster.

| Input | Before, ms | Now, ms | Median change | Paired change | Faster pairs |
|---|---:|---:|---:|---:|---:|
| base-go | 45.2 | 43.4 | -4.1% | -2.0% | 3/6 |
| durabletask-python | 85.1 | 78.5 | -7.8% | -4.6% | 3/6 |
| skill-cli | 106.3 | 113.0 | +6.3% | -6.0% | 4/6 |
| toolworker | 259.9 | 262.6 | +1.0% | +5.9% | 2/6 |
| Codex tree | 1,746.6 | 1,603.4 | -8.2% | -6.9% | 4/6 |
| Codex TAR | 2,015.6 | 1,587.0 | -21.3% | -17.0% | 4/6 |

### Upload without a checkout

An additional [48 ordinary uploads](../bench/results/first-wall.jsonl)
alternated builds for 12 pairs per input. Each trial used an empty store
and cache, then verified the revision and listed hashes outside the
timer. Skipping the checkout between trials shortened the time between
paired uploads. CPU time is the sum of CLI and server CPU per trial.
The size of the speedup varied with host load.

| Input | Before, ms | Now, ms | Median change | Paired change | Faster pairs | CPU ms, before / now |
|---|---:|---:|---:|---:|---:|---:|
| Codex tree | 1,775.0 | 1,418.3 | -20.1% | -27.3% | 11/12 | 9,685.2 / 11,015.8 |
| Codex TAR | 2,347.6 | 2,128.4 | -9.3% | -12.3% | 8/12 | 5,733.5 / 6,629.4 |

### Upload stage times

The [36 profiled trials](../bench/results/first-stages.jsonl) used six
fresh stores per build and input. The order rotated so each build ran
twice in each position. A separate [timer overlay](../bench/profile_upload.py)
measured the actual upload commands. Each trial checked the resulting
revision and every listed file digest. The ordinary commands above ran
without timers.

| Median ms | Tree A | Tree B | Tree C | TAR A | TAR B | TAR C |
|---|---:|---:|---:|---:|---:|---:|
| Upload wall time | 1,967.7 | 2,110.0 | 1,643.1 | 2,783.7 | 2,491.0 | 2,511.9 |
| Remote inventory | 2.4 | 2.3 | 2.0 | 2.7 | 2.6 | 2.6 |
| Local scan and initial hashes | 84.0 | 69.6 | 70.6 | 469.7 | 474.9 | 398.3 |
| ZIP preparation | 1,040.5 | 1,092.9 | 845.9 | — | — | — |
| Start upload | 9.0 | 7.8 | 7.3 | 5.7 | 4.7 | 5.2 |
| Transfer all parts | 131.0 | 96.3 | 87.6 | 503.1 | 505.2 | 459.1 |
| Commit request | 522.5 | 757.8 | 483.5 | 1,737.5 | 1,576.5 | 1,669.0 |
| Local index after push | 71.4 | 67.5 | 52.1 | 0.4 | 0.4 | 0.4 |
| Server PUTs, summed | 250.7 | 192.3 | 171.1 | 868.0 | 958.5 | 865.7 |
| Read and hash staged ZIPs | 57.7 | 89.2 | 65.6 | — | — | — |
| Validate ZIPs and insert entries | 376.0 | 465.4 | 304.7 | — | — | — |
| Of which inflate and verify | 307.6 | 374.3 | 231.1 | — | — | — |
| Disk block processing | 35.6 | 43.7 | 33.7 | 1,704.2 | 1,529.3 | 1,634.9 |
| Of which wait for encoders | 16.3 | 20.2 | 13.1 | 598.0 | 481.5 | 142.6 |
| Publish revision | 63.6 | 111.9 | 64.7 | 5.8 | 6.7 | 6.1 |
| Of which write pages | 59.9 | 105.9 | 60.7 | 2.0 | 2.2 | 1.9 |
| CLI CPU time | 7,315.6 | 7,414.1 | 8,766.8 | 618.9 | 673.3 | 636.3 |
| Server CPU time | 2,675.0 | 3,190.0 | 3,185.0 | 5,855.0 | 5,070.0 | 6,910.0 |

The stages overlap. Transfer includes parallel PUTs. Commit includes
staged reads, ZIP validation, disk block processing and publication.
Inflate and verify is inside ZIP validation. Encoder waits are inside
block processing. Page writes are inside publication. ZIP preparation
includes reading, hashing ahead, checking each digest again and
compression. The scan includes multipart hashes on the TAR. Each
column reports separate medians. Do not add these values. CPU time
sums work across threads and can exceed elapsed time.

### Which changes helped

- [ZIP creation](../sdk/pack.go) fell from 1,093 to 846 ms. Packs over
  512 files now have up to 1,024 entries and 12 MiB per batch. Larger
  files start first. Up to 12 workers can process one batch. Entry order,
  compression level, the second read and the 32 MiB encoded buffer
  budget stay the same. Small packs keep the 256-entry, 4 MiB limits.
- [ZIP verification](../internal/tree/transfer.go) fell from 374 to
  231 ms. Workers take the next available row. They check inflated size,
  CRC and SHA-256 before the server edits the tree.
- [Page writes](../internal/tree/pages.go) fell from 106 to 61 ms.
  Up to four fresh full pages encode in parallel. One writer assigns
  their offsets in path order. Existing pages keep the adaptive split.
- [Disk compression](../internal/tree/blocks.go) waited 143 ms for
  encoders, down from 482 ms. Wait time fell in all six pairs.
  Writers of files of at least 8 MiB can borrow four extra slots on
  machines with at least eight Go processors. Three writers can borrow
  at once. Others keep four slots. This changes neither the chunk
  boundaries nor the compression format. It does not apply to direct
  S3 or BOS uploads.

Faster stages cost memory and CPU. In the profiled trials, median CLI
CPU on Codex rose from 7.41 to 8.77 CPU seconds. Median server CPU on
the TAR rose from 5.07 to 6.91 CPU seconds. The TAR wall median with
timers was 0.8% higher on C despite the shorter waits. Each comparison
uses a separate set of trials. Concurrent tenants and CPU quotas need
their own capacity test.

### Storage, checkout and sync

The same 72 trials measured logical store size in decimal MB and CLI
times in milliseconds. Each cell shows Before / Now. The unchanged
column takes the median of three syncs per trial first. The TAR checkout
rose from 538 to 656 ms. This change leaves the read path intact.

| Input, before / now | Stored MB | Unchanged ms | First list ms | Repeat list ms | Checkout ms |
|---|---:|---:|---:|---:|---:|
| base-go | 0.1364 / 0.1364 | 9.4 / 10.1 | 9.5 / 8.6 | 9.0 / 8.3 | 20.7 / 19.5 |
| durabletask-python | 1.8738 / 1.8738 | 10.0 / 8.1 | 12.5 / 11.3 | 8.6 / 8.9 | 53.9 / 53.0 |
| skill-cli | 1.4776 / 1.4776 | 11.3 / 9.8 | 12.5 / 11.9 | 8.3 / 9.1 | 63.4 / 58.7 |
| toolworker | 5.9984 / 5.9984 | 17.4 / 20.5 | 17.1 / 17.5 | 12.9 / 16.2 | 149.9 / 171.2 |
| Codex tree | 28.3413 / 28.3413 | 126.1 / 95.5 | 133.8 / 110.5 | 95.9 / 80.2 | 1,541.7 / 1,096.5 |
| Codex TAR | 22.8804 / 22.8804 | 8.2 / 8.4 | 7.5 / 7.6 | 7.0 / 7.9 | 537.8 / 655.5 |

The [edit trials](../bench/results/first-repeat-edits.jsonl) used three
fresh Codex stores per build. Each trial checked two full restores and
read the original and all 20 edited versions of `README.md`. All 12
restores and 126 file reads matched. The first sync after checkout ran
after the two-second stamp guard. Cached and forced syncs returned the
same revision and sent zero bytes. The earlier plain-page result was
3.22 MB of growth. Both grouped writers kept growth near 0.33 MB.

| Metric, ms unless noted | Before | Now |
|---|---:|---:|
| Initial bytes | 28,341,270 | 28,341,272 |
| Growth after 20 edits, bytes | 330,527 | 330,524 |
| First upload | 1,580.6 | 1,049.8 |
| First checkout | 1,143.2 | 748.3 |
| First sync after checkout | 71.1 | 62.4 |
| Second sync after checkout | 60.8 | 49.4 |
| Cached sync | 86.9 | 84.6 |
| Full verification sync | 230.7 | 238.4 |
| Publish edit | 22.4 | 21.1 |
| Read a past file | 6.9 | 6.7 |
| Final checkout | 1,107.1 | 1,040.8 |

### Repeat the upload profile

Use the [pinned fixture setup](#reproduce-the-six-tool-comparison).
These runs used Go 1.27.0, Linux amd64, CGO disabled, 12 logical CPUs
and RAM-backed ext4 under WSL2. Use a private native Linux working
directory. Each first write starts a new CLI with an empty cache against
a fresh local server. CLI startup counts. Server startup does not.
No GitHub project code runs. These are disk results. The previous
[six-tool](#six-tools-on-the-final-build) and [cloud](#s3-and-bos-on-the-final-build)
tests below remain separate.

Build ordinary `packfs` and `packfsd` in `prelinux` for B and `newlinux`
for C. For profiles, run the following in Bash from the current checkout.
Set `A`, `B` and `C` to the three source directories. Use absolute paths
and unused output directories. `DATA` must contain the fixtures.

```bash
profile_build() {
  local src=$1 name=$2
  local timers="$DATA/$name-timers"
  python3 bench/profile_upload.py overlay "$src" "$timers"
  mkdir -p "$DATA/${name}linux"
  (cd "$src" && CGO_ENABLED=0 go build -mod=readonly -buildvcs=false \
    -overlay "$timers/overlay.json" -o "$DATA/${name}linux/" ./cmd/...)
}
profile_build "$A" oldp
profile_build "$B" prep
profile_build "$C" newp
python3 bench/profile_upload.py run "$DATA" --runs 6
python3 bench/profile_upload.py run "$DATA" --wall-only --runs 12 --tools pre new
python3 bench/compare_layerfs.py "$DATA" --compare --runs 6 --tools pre new \
  --projects base-go skill-cli toolworker durabletask-python codex codex-tar
python3 bench/compare_layerfs.py "$DATA" --edits 20 --projects codex --runs 3 --tools pre new
```

## Previous six-tool comparison

All 65 comparison trials and 18 paired trials passed. They verified
136 full checkouts. All eight live S3 and BOS workloads passed. PackFS
kept all durable metadata and file data in the configured store. It used
no database.

- In [paired runs](#paired-comparisons-with-the-previous-default) on
  Codex, 20 small edits added 0.33 MB, down from 3.22 MB. Publishing
  one edit took 21 ms, down from 34 ms. The first sync after checkout
  took 84 ms, down from 308 ms.
- The first Codex write took 44% longer. The TAR checkout took 39% less
  time. Host load varied across runs. Use the paired table to compare
  builds and the six-tool table to compare tasks.
- The [metadata format](design.md#upgrade-rules) supports mixed page
  sizes. Compression and adaptive splits are on by default. A second
  single-file replacement in the same large leaf splits it into pages
  of up to 64 rows. Bulk writes still use up to 512 rows. Only a
  layout hint crosses requests. Readers can discard it.

### Six tools on the final build

The [operation records](../bench/results/adaptive-ops.jsonl) cover five
pinned GitHub trees. Each input ran once per configuration. The first
table gives the median of five values per column. For unchanged sync,
stat and read, the runner took the median of three calls on each tree first.
Every trial restored the initial and edited tree. All 70 checkouts matched
the expected regular file paths and SHA-256 digests. Codex had one
non-regular entry, which the directory tests excluded.

PackFS uses the new adaptive default. Plain runs the same build with
`-group-pages=false`. It also has the new scanner, checkout and transfer
code. Each command includes CLI startup. The PackFS server stays up.
A dash marks an operation without an equivalent test.

| Operation, ms | PackFS | Plain | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| First write | 145.08 | 102.62 | 269.58 | 226.32 | 2,174.47 | 1,141.66 | 426.15 |
| Unchanged sync | 14.74 | 10.34 | — | 183.07 | 416.07 | 657.32 | 305.85 |
| Recursive list | 19.94 | 13.92 | 39.47 | 106.31 | — | 786.90 | 284.96 |
| Repeat list | 11.85 | 8.42 | 40.55 | 101.18 | — | 707.33 | 340.36 |
| Checkout | 117.79 | 73.69 | 134.11 | 360.45 | 336.14 | 1,185.52 | 682.84 |
| Branch fork | — | — | 24.65 | — | — | — | — |
| Stat | 8.09 | 7.17 | 12.85 | 79.95 | — | — | — |
| Read | 9.59 | 7.08 | 11.56 | 89.04 | — | 609.65 | 291.07 |
| Publish edit | 29.55 | 23.64 | 46.26 | 252.97 | 1,142.55 | 710.24 | 414.96 |
| Diff | 9.78 | 8.82 | 11.33 | — | — | 662.44 | 264.31 |
| History | 8.44 | 8.40 | 7.94 | — | — | 683.69 | 390.54 |
| Read original file | 6.93 | 7.45 | 9.94 | — | — | 804.53 | 329.26 |
| Checkout after edit | 134.29 | 80.84 | 155.96 | 349.92 | 437.70 | 1,010.80 | 573.67 |
| Make directory | 24.30 | 15.56 | 58.34 | 93.16 | — | — | — |
| Copy | 16.98 | 16.99 | 51.20 | 100.50 | — | — | — |
| Move | 16.48 | 20.46 | 53.52 | 83.41 | — | — | — |
| Delete file | 15.82 | 16.96 | 50.13 | 83.34 | — | — | — |
| Remove directory | 17.92 | 19.78 | 50.34 | 83.86 | — | — | — |
| Restore file | 18.87 | 16.83 | 39.84 | — | — | — | — |
| Name snapshot | 8.43 | 8.96 | — | — | — | — | — |
| List snapshots | 6.85 | 7.11 | — | — | — | — | — |
| Remove name | 8.17 | 9.10 | — | — | — | — | — |

The [command definitions](../bench/compare_layerfs.py) differ by tool.
PackFS checks cached stamps and the remote revision. rclone uses
`--checksum`. JuiceFS uses `--check-all` with a local file backend and
SQLite. restic and Kopia can reuse previous file metadata. PackFS and
LayerFS write one file. The other four tools revisit the directory.
The LayerFS branch fork has its own timer. Each LayerFS listing starts
one process per 1,000 entries. These are wall times for user tasks.

### Final storage sizes

Values are logical MB after the first checkout. These counts include
retained data and metadata. They exclude client caches, filesystem
allocation overhead and the destination. Storage models differ. Mirrors
can replace content, while backup tools and PackFS keep history.

| Source tree | Files | PackFS | Plain | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| base-go | 100 | 0.136 | 0.159 | 0.486 | 0.280 | 4.597 | 0.156 | 0.340 |
| durabletask-python | 421 | 1.874 | 1.996 | 2.125 | 4.729 | 9.156 | 1.759 | 4.849 |
| skill-cli | 452 | 1.478 | 1.591 | 1.698 | 4.779 | 9.227 | 1.417 | 4.869 |
| toolworker | 1,061 | 5.998 | 6.313 | 6.356 | 21.386 | 25.956 | 5.984 | 21.635 |
| codex | 10,693 | 28.341 | 31.639 | 29.455 | 110.628 | 117.791 | 29.058 | 112.696 |

### Final single-file transfers

The [Codex TAR trials](../bench/results/adaptive-tar.jsonl) used one
119,664,640-byte file and three fresh stores per tool. Times are median
milliseconds. The runner checked all 18 restored digests.

| Tool | First write | Unchanged | List | Checkout | Stored MB |
|---|---:|---:|---:|---:|---:|
| PackFS | 1,846.37 | 9.79 | 8.83 | 608.92 | 22.880 |
| LayerFS | 862.69 | — | 11.49 | 1,109.54 | 29.674 |
| rclone | 361.85 | 673.87 | 115.75 | 665.48 | 119.665 |
| JuiceFS | 362.96 | 256.95 | — | 328.70 | 120.122 |
| restic | 1,209.95 | 708.46 | 651.77 | 807.29 | 22.343 |
| Kopia | 788.39 | 230.34 | 215.30 | 1,105.47 | 119.725 |

PackFS and restic stored the smallest archives. Initial ingest remains
slower than LayerFS. A disk upload still has to verify, chunk and compress
the archive after staging. Cloud PUTs go to the object store directly.

### Transfer costs on Windows

The [production probe](../internal/tree/transfer_probe_test.go) used the
same archive, split at 64 MiB. The [24 samples](../bench/results/adaptive-probes.jsonl)
include six disk uploads and six decodes per worker count. Each decode
checks the reconstructed SHA-256. Each upload checks the stored bytes
outside the timer. Go allocation totals exclude the loaded input. They
do not measure peak memory.

| Operation | Median ms | Allocated bytes |
|---|---:|---:|
| Stream to disk | 341.23 | 92,096 |
| Decode, one worker | 1,327.60 | 3,621,232 |
| Decode, two workers | 813.03 | 4,734,864 |
| Decode, four workers | 468.02 | 6,916,008 |

Streaming cut disk staging allocations from the [previous 119.77 MB](#disk-transfer-experiments)
to 92 KB. Four workers reduced median decode time by 64.7% compared with
one in this run. That cost another 3.29 MB in total allocations. The
decoder shares one packed input across its workers. These timers exclude
HTTP and destination writes. The upload timer excludes commit.

### Codex updates and metadata

[Repeated edits](../bench/results/adaptive-edits.jsonl) used three stores
per configuration. Each write appended 19 bytes to `README.md`. A separate
run made one such edit in each of 20 different files. The runner read the
original and all 20 changed versions per store and checked the whole tree
before and after each series. Each timing uses the median per store and
then the median across stores. The growth columns count bytes added
from before the first edit through the last, excluding the LayerFS fork.

| Mode | First write, ms | Unchanged, ms | Checkout, ms | Edit, ms | Final checkout, ms | Same file, B | Spread, B |
|---|---:|---:|---:|---:|---:|---:|---:|
| PackFS | 2,572.31 | 87.79 | 1,555.09 | 22.14 | 1,169.56 | 330,521 | 891,026 |
| Plain | 1,814.12 | 96.31 | 1,350.10 | 34.40 | 2,085.02 | 3,222,676 | 3,646,166 |
| LayerFS | 3,220.18 | — | 2,236.98 | 31.86 | 2,210.24 | 5,440 | 5,463 |

Against plain pages on this build, the default reduced total growth by
89.7% for the same file and 75.6% for scattered edits. Rewritten page
bytes fell from 3,080,735 to 151,462 for the same file. View references
grew from 96,060 to 133,175 bytes. The earlier [storage check](#metadata-cost-per-edit)
explains why a small LayerFS length change can include more changed data.

The same-file checkout varied from 888 to 6,906 ms on PackFS. The
single-run directory comparison and these repeated timings are sensitive
to load. The plain configuration won several latency comparisons even
though it used more space. Keep timing and storage conclusions separate.

| Mode | HTTP list, ms | CLI list, ms | Cached sync, ms | Verify sync, ms | First sync after checkout, ms | Next sync, ms |
|---|---:|---:|---:|---:|---:|---:|
| PackFS | 16.23 | 72.54 | 83.21 | 253.58 | 130.08 | 90.61 |
| Plain | 21.71 | 84.84 | 107.78 | 332.78 | 71.30 | 59.30 |

Each listing used the same revision across pages. The HTTP timer covers
response bytes and excludes client parsing. The CLI checks path order
and writes JSON to stdout. Sync timings use the [same method](#warm-listing-and-sync)
as the earlier trials. All unchanged syncs sent zero file bytes.

### Paired comparisons with the previous default

The [18 trials](../bench/results/adaptive-paired.jsonl) alternated two builds.
Each used its default settings on the same host. The runner checked 24
full checkouts. Each value is the median of three fresh stores. For
repeated operations it took the median per store first. A negative
change means less time or space. The comparison includes all changes
together.

| Operation, ms unless stated | f8cc17f | Current | Change |
|---|---:|---:|---:|
| codex First write | 1,432.71 | 2,057.58 | +43.6% |
| codex Unchanged sync | 112.56 | 88.03 | -21.8% |
| codex CLI list | 69.17 | 62.08 | -10.2% |
| codex HTTP list | 17.34 | 12.31 | -29.0% |
| codex Checkout | 1,390.04 | 1,484.73 | +6.8% |
| codex First sync after checkout | 308.28 | 83.70 | -72.8% |
| codex Second sync after checkout | 78.58 | 74.77 | -4.8% |
| codex Cached sync | 100.14 | 70.28 | -29.8% |
| codex Verify sync | 307.82 | 212.43 | -31.0% |
| codex Publish edit | 33.84 | 21.06 | -37.8% |
| codex Checkout after edit | 1,858.60 | 1,020.59 | -45.1% |
| codex 20 edits, bytes | 3,222,678 | 330,534 | -89.7% |
| base-go First write | 39.89 | 47.57 | +19.3% |
| base-go Unchanged sync | 7.92 | 9.79 | +23.6% |
| base-go Recursive list | 10.69 | 11.87 | +11.1% |
| base-go Checkout | 22.60 | 22.09 | -2.3% |
| codex-tar First write | 2,451.10 | 2,950.35 | +20.4% |
| codex-tar Unchanged sync | 9.31 | 11.21 | +20.4% |
| codex-tar Recursive list | 9.82 | 10.17 | +3.6% |
| codex-tar Checkout | 1,399.62 | 855.65 | -38.9% |

The original Codex upload ranged from 1.26 to 3.11 seconds. The new one
ranged from 1.83 to 2.54 seconds. The new build took longer in two of the
three pairs. It took longer on all three TAR uploads. A single archive
does not trigger a page split. Do not attribute these differences to
adaptive splitting alone. The plain-mode results above isolate the cost
of enabling the grouped writer on the same code, subject to run variance.

The checkout now saves verified file stamps. This adds work to the
download but lets the next sync skip hashing eligible files. The SDK
still hashes recent files and files with uncertain identity. The list
command streams one page at a time. The mixed checkout checks on cloud
covered overlapping ZIP and direct transfers. They had no serial control
and do not establish a speedup.

### S3 and BOS on the final build

Eight [cloud trials](../bench/results/adaptive-cloud.jsonl) passed with
private prefixes in the configured test buckets. PackFS used the object
store for every authoritative record. Each server had its own process-local
state. The [test](../server/cloud_test.go) used separate HTTP instances in
one Windows test process. No metadata database was present.

Times are milliseconds. Each provider ran one trial per workload. Cold and
warm unchanged sync values are medians of five calls. Edit and streamed
listing values are medians of three calls. Network latency and provider
location affect the results. Use these results to check behavior. They cannot rank the providers.

| Operation | S3 | BOS |
|---|---:|---:|
| Upload 452 files | 5,720 | 2,170 |
| Unchanged, cold server | 257 | 51 |
| Unchanged, warm server | 261 | 51 |
| First list | 781 | 170 |
| Repeat list | 248 | 48 |
| Mixed checkout | 3,848 | 2,711 |
| Sync after checkout | 252 | 61 |
| Replace README across servers | 2,666 | 596 |
| Stream listing after edit | 774 | 178 |
| Export original revision | 1,543 | 829 |
| Name snapshot | 791 | 177 |
| Restore snapshot | 1,326 | 279 |
| Recovery check | 6,828 | 1,253 |
| Upload 64 MiB part | 32,598 | 14,512 |
| Strict completion and validation | 20,218 | 10,300 |
| Freeze archive | 7,806 | 3,735 |
| Reuse 64 MiB and send 17 bytes, strict | 10,016 | 3,463 |
| Reuse 64 MiB and send 17 bytes, CRC32 | 8,144 | 3,498 |
| Direct GET, 64 MiB + 17 bytes | 17,551 | 19,079 |

The mixed checkout used skill-cli, one ZIP pack and one large file.
Independent hashes matched. The next sync wrote nothing. After three
edits on alternating nodes, the original ZIP still matched every digest.
Both providers passed five filename cases, snapshot retention and recovery,
wrong-checksum rejection, out-of-order multipart upload, replay and range
reads across a part boundary. Each direct file GET read 1,066 metadata
bytes through PackFS. The raw request counts cover instrumented server
calls and exclude presigned client traffic.

The tests removed 52 objects per provider and verified all eight prefixes
were empty. BOS also reported zero pending multipart uploads. S3 denied the
separate multipart inventory request. All tracked uploads completed or
were aborted without a reported error. No test bucket was created.

### Reproduce the final measurements

Use the [fixture preparation and pinned versions](#reproduce-the-six-tool-comparison).
Build `f8cc17f` as `oldlinux` and the PR as `newlinux` with Go 1.27.0
for Linux amd64, CGO disabled. Use Linux line endings. The SHA-256 of the
sorted production source checksums, computed with the command below the
earlier setup, is `4ae67ae3d9f6f3219385c4f21d8925f523c2f48318af7c44d04125906f12bdad`.
The comparisons ran on RAM-backed ext4 under WSL2, with fresh local stores.
Source projects were data only. The six-tool archive and edit runs overlapped
some cloud checks on the host. The paired builds ran separately.
The local comparison records include the input commits, tree digests,
run order, per-call times and verification flags.

```sh
python3 bench/compare_layerfs.py ../bench-data --operations --runs 1 \
  --projects base-go durabletask-python skill-cli toolworker codex \
  --tools new plain layerfs rclone juicefs restic kopia
python3 bench/compare_layerfs.py ../bench-data --compare --runs 3 \
  --projects codex-tar --tools new layerfs rclone juicefs restic kopia
python3 bench/compare_layerfs.py ../bench-data --edits 20 --runs 3 --projects codex
python3 bench/compare_layerfs.py ../bench-data --edits 20 --spread --runs 1 --projects codex
python3 bench/compare_layerfs.py ../bench-data --edits 20 --runs 3 --projects codex --tools old new
python3 bench/compare_layerfs.py ../bench-data --compare --runs 3 --projects base-go codex-tar --tools old new
```

For the [Windows probe](#research-workload-commands), set `PACKFS_PROBE_TAR`
to the pinned `fixtures/codex/0.tar`. For the [cloud commands](#cloud-checks-and-reports)
use `PACKFS_TEST_STORE=s3` or `bos` and a dedicated, unversioned test bucket.
Run `TestCloud` four times per provider. Set only one workload variable
at a time. Use `PACKFS_TEST_SYNC_DIR` for the extracted skill-cli step 0
tree, then `PACKFS_TEST_SNAPSHOTS=1`, `PACKFS_TEST_MULTIPART=1` and
`PACKFS_TEST_NAMES=1`. Leave `PACKFS_TEST_GROUP_PAGES` unset.
Check the cleanup message after every run.

## Study before implementation

The largest measured storage cost in these trials was metadata rewritten for a small
edit. [Grouped pages](#metadata-cost-per-edit) cut Codex growth from
3.22 MB to 0.81 MB over 20 edits to one file. An experimental split rule
reduced it to 0.33 MB. The largest transfer improvement in a
[controlled test](#disk-transfer-experiments) came from decoding four
chunks concurrently. The tests in this section compare the earlier main branch with
experimental builds.

All 122 full checkouts passed across 70 trials, including the temporary
writers. These [experiments](#priorities-before-implementation) informed the changes in the latest build.

### Five GitHub projects on six tools

All 35 [directory trials](../bench/results/all-projects-ops.jsonl) passed.
All 70 checkouts matched every regular file path and SHA-256 before and
after the edit. The runner skipped one non-regular entry in Codex.
It used PackFS `f8cc17f`, with default settings or `-group-pages`.
The [setup](#reproduce-the-six-tool-comparison) lists the five peer versions.
These tests used RAM-backed ext4 on Linux under WSL2. They exclude cloud
latency, durable device flush time and object request charges.

Each project has one trial per configuration in table order. Values are
milliseconds. Each project contributes one value to the median. For stat,
read and unchanged writes, that value is the median of three calls.
A dash marks an operation without a comparable test. All timings include
CLI startup. The PackFS server remains up. Tool setup, source preparation,
external result parsing and independent checks are outside the timer.

| Operation, median of five projects | PackFS | Grouped | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| First write | 119.13 | 97.09 | 243.60 | 314.74 | 2,419.64 | 691.48 | 284.99 |
| Unchanged write | 17.89 | 12.25 | — | 303.37 | 399.23 | 649.39 | 305.25 |
| Recursive list | 13.29 | 12.36 | 31.47 | 158.94 | — | 688.51 | 267.68 |
| Repeat list | 10.19 | 9.02 | 28.62 | 123.15 | — | 664.25 | 245.29 |
| Checkout | 83.16 | 76.46 | 147.67 | 286.15 | 360.56 | 715.90 | 392.81 |
| Fork branch | — | — | 23.33 | — | — | — | — |
| File stat | 6.87 | 6.81 | 11.10 | 115.61 | — | — | — |
| Read file | 6.55 | 6.13 | 9.52 | 120.56 | — | 675.34 | 267.41 |
| Publish edit | 20.79 | 33.35 | 46.23 | 186.68 | 360.47 | 731.71 | 489.76 |
| Diff | 9.22 | 10.81 | 16.11 | — | — | 730.59 | 278.31 |
| History | 6.11 | 6.76 | 7.74 | — | — | 719.24 | 298.18 |
| Read original file | 6.54 | 6.82 | 8.96 | — | — | 805.09 | 266.78 |
| Checkout after edit | 61.28 | 59.88 | 148.90 | 245.43 | 337.59 | 663.13 | 535.10 |
| Make directory | 14.31 | 15.80 | 41.43 | 87.32 | — | — | — |
| Copy | 14.50 | 20.67 | 32.36 | 92.80 | — | — | — |
| Move | 13.37 | 18.54 | 30.34 | 87.88 | — | — | — |
| Remove file | 11.35 | 20.20 | 30.50 | 86.94 | — | — | — |
| Remove directory | 13.69 | 24.14 | 29.85 | 87.43 | — | — | — |
| Restore one file | 11.86 | 16.49 | 30.32 | — | — | — | — |
| Create snapshot name | 6.84 | 9.51 | — | — | — | — | — |
| List snapshot names | 6.28 | 8.97 | — | — | — | — | — |
| Delete snapshot name | 6.29 | 9.54 | — | — | — | — | — |

The operations do different work. PackFS sends a single edited file.
LayerFS first forks a branch, timed separately. Both mirrors and both backup
tools scan the source again. [rclone](https://rclone.org/docs/#checksum)
uses `--checksum` and [JuiceFS](https://github.com/juicedata/juicefs/blob/v1.4.2/pkg/sync/sync.go#L1478-L1490)
uses `--check-all`. [restic](https://restic.readthedocs.io/en/stable/040_backup.html)
and [Kopia](https://github.com/kopia/kopia/blob/v0.23.1/snapshot/upload/upload.go#L694-L754)
can reuse file metadata. PackFS uses cached file stamps and the remote revision.
The directory fixture uses stable, older modification times. The results
do not compare equal amounts of hashing. The LayerFS recursive list starts
one process per 1,000 entries. JuiceFS uses a file backend and SQLite.

The largest input contains 10,693 regular files. The [three-run follow-up](#twenty-edits-to-codex) checks the checkout ranking.

| Codex directory, one trial | PackFS | Grouped | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| First write | 1,491.63 | 2,402.84 | 1,930.99 | 2,240.67 | 22,002.88 | 1,672.64 | 1,638.89 |
| Unchanged write | 73.02 | 127.24 | — | 1,891.72 | 2,061.46 | 1,089.44 | 489.02 |
| Recursive list | 78.74 | 124.65 | 271.06 | 282.31 | — | 989.79 | 599.23 |
| Repeat list | 61.03 | 84.88 | 267.61 | 299.62 | — | 985.75 | 550.05 |
| Checkout | 1,673.34 | 1,733.91 | 880.82 | 3,254.05 | 3,280.22 | 1,560.19 | 9,948.24 |
| Fork branch | — | — | 23.33 | — | — | — | — |
| File stat | 10.83 | 6.81 | 6.82 | 115.61 | — | — | — |
| Read file | 9.79 | 5.53 | 6.81 | 120.56 | — | 715.25 | 285.24 |
| Publish edit | 45.86 | 35.89 | 22.76 | 4,953.49 | 2,562.92 | 866.57 | 489.76 |
| Diff | 12.80 | 10.81 | 7.24 | — | — | 753.65 | 278.31 |
| History | 8.38 | 8.42 | 5.34 | — | — | 719.24 | 245.59 |
| Read original file | 7.90 | 6.00 | 6.12 | — | — | 805.09 | 244.50 |
| Checkout after edit | 1,309.46 | 1,232.48 | 1,213.16 | 3,907.70 | 3,375.08 | 2,104.67 | 2,325.90 |
| Make directory | 20.76 | 21.37 | 40.91 | 57.98 | — | — | — |
| Copy | 9.37 | 10.27 | 23.12 | 60.86 | — | — | — |
| Move | 12.16 | 9.97 | 20.18 | 56.29 | — | — | — |
| Remove file | 9.66 | 9.28 | 22.41 | 54.45 | — | — | — |
| Remove directory | 10.30 | 10.96 | 24.75 | 56.44 | — | — | — |
| Restore one file | 8.71 | 7.85 | 24.18 | — | — | — | — |
| Create snapshot name | 5.71 | 5.04 | — | — | — | — | — |
| List snapshot names | 7.13 | 4.33 | — | — | — | — | — |
| Delete snapshot name | 5.09 | 5.18 | — | — | — | — | — |

### Storage before and after one edit

The table shows decimal MB before and after appending 19 bytes to `README.md`.
Both samples follow a full checkout. The second includes the LayerFS fork.
PackFS and the backup tools retain history. The mirrors can replace old data.
Totals count store file lengths and JuiceFS metadata. They exclude client
caches, the checkout and filesystem allocation overhead.

| Input and regular file count | PackFS | Grouped | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| base-go (100) | 0.159 / 0.193 | 0.136 / 0.147 | 0.486 / 0.488 | 0.280 / 0.280 | 4.601 / 4.618 | 0.156 / 0.164 | 0.340 / 0.350 |
| durabletask-python (421) | 1.996 / 2.154 | 1.874 / 1.909 | 2.125 / 2.127 | 4.729 / 4.729 | 9.161 / 9.161 | 1.759 / 1.769 | 4.849 / 4.863 |
| skill-cli (452) | 1.591 / 1.742 | 1.478 / 1.516 | 1.698 / 1.700 | 4.779 / 4.779 | 9.198 / 9.198 | 1.418 / 1.428 | 4.869 / 4.883 |
| toolworker (1,061) | 6.313 / 6.496 | 5.998 / 6.029 | 6.356 / 6.358 | 21.386 / 21.386 | 25.961 / 25.961 | 5.984 / 5.994 | 21.631 / 21.641 |
| codex (10,693) | 31.639 / 31.800 | 28.341 / 28.382 | 29.454 / 29.457 | 110.628 / 110.628 | 117.812 / 117.812 | 29.052 / 29.061 | 112.702 / 112.712 |

Net growth includes retained data and metadata. It cannot measure write
traffic or space reused inside an existing file. The runner samples
growth before the move, delete and restore tests.

| Added bytes after one edit | PackFS | Grouped | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| base-go | 33,227 | 10,223 | 2,065 | 19 | 16,451 | 8,027 | 10,073 |
| durabletask-python | 157,960 | 35,717 | 2,066 | 19 | 19 | 9,934 | 14,167 |
| skill-cli | 151,524 | 38,396 | 2,063 | 19 | 19 | 9,415 | 14,179 |
| toolworker | 182,736 | 30,500 | 2,063 | 19 | 19 | 10,636 | 10,087 |
| codex | 161,132 | 40,666 | 2,065 | 19 | 19 | 9,320 | 10,086 |

### Codex as one TAR file

All [18 checkouts](../bench/results/tar-peers.jsonl) matched the original
119,664,640 bytes. The table gives medians from three fresh stores per
tool. Each trial contributes its median of three unchanged calls.
Tool order rotates. The archive gets a fresh timestamp. In each PackFS
trial, more than two seconds elapsed between copying it and the first
repeat. A faster run could instead trigger the recent-file recheck.

| Tool | First write, ms | Unchanged, ms | List, ms | Checkout, ms | Stored MB |
|---|---:|---:|---:|---:|---:|
| PackFS | 1,451.22 | 6.26 | 5.97 | 880.42 | 22.880 |
| LayerFS | 592.26 | — | 8.25 | 678.65 | 29.674 |
| rclone | 655.21 | 453.13 | 124.51 | 535.44 | 119.665 |
| JuiceFS | 613.47 | 348.10 | — | 277.86 | 120.122 |
| restic | 1,733.51 | 730.56 | 640.95 | 1,145.72 | 22.331 |
| Kopia | 1,104.44 | 240.88 | 212.80 | 893.71 | 119.725 |

PackFS took 2.45 times as long as LayerFS to store the TAR, but used
22.9% less space. It used 2.5% more space than restic. rclone, JuiceFS
and Kopia stored roughly the input size in these configurations.
The single-file test exercises PackFS disk chunking and compression.
It does not exercise the directory ZIP checkout path.

### Twenty edits to Codex

The [repeat test](../bench/results/codex-edits.jsonl) used three new stores
per configuration in rotating order. Each edit appended another 19 bytes
to `README.md`. All 189 historical reads and all 18 directory checkouts
matched. Time values are medians in ms. Edit time uses each store's
median of 20 calls. Growth measures the net change in file lengths
from just before the first edit to just after the last. It excludes the
LayerFS fork and the last checkout.

| Tool | First write | Checkout | Edit | Final checkout | Growth, bytes |
|---|---:|---:|---:|---:|---:|
| PackFS | 1,306.56 | 923.67 | 20.80 | 809.77 | 3,222,675 |
| Grouped | 1,270.13 | 995.68 | 21.97 | 706.60 | 813,489 |
| LayerFS | 2,818.24 | 1,223.92 | 24.95 | 960.74 | 5,440 |

The single Codex trial above favored LayerFS for checkout. The three
repeats reversed that order. Initial checkout ranged from 857 to 1,450 ms
for PackFS and 929 to 1,388 ms for LayerFS. These ranges overlap.
The size measurements were much more stable.

### Warm listing and sync

The same trials measured six calls per mode in rotating order. The first
two syncs after download each ran once per store, after a 2.1 s wait to
pass the recent-file check. All syncs kept the revision and sent zero bytes.

| Mode | List HTTP, ms | List CLI, ms | Cached sync, ms | Verify sync, ms | First sync after download, ms | Second sync, ms |
|---|---:|---:|---:|---:|---:|---:|
| PackFS | 10.81 | 54.46 | 69.93 | 173.28 | 189.76 | 58.46 |
| Grouped | 9.76 | 43.91 | 60.34 | 147.31 | 121.98 | 51.88 |

HTTP measures the requests through the last response byte on a new
loopback connection per traversal. It excludes Python JSON parsing.
Both paths check every path and digest across 10,000-entry pages at
one revision. CLI time also includes process startup, Go decoding,
joining pages, JSON output and stdout capture. The difference does
not isolate a single cost. `--verify` rehashes local files and fetches
the remote listing. It does not reread every remote object.

### Metadata cost per edit

On Codex, [savePages](../internal/tree/pages.go) rewrites each changed
leaf with up to 512 complete rows. [Commit](../internal/tree/tree.go)
writes a new list of page references for every revision. Twenty edits to
the same path added 3,080,735 bytes in pages alone, 95.6% of total growth.
The grouped writer uses compressed frames and coalesces adjacent new
pages. It cut total growth by 74.8% without changing the source bytes.

The [layout trials](../bench/results/edit-layout.jsonl) compare the same
20 appends with 20 edits to distinct files selected at equal intervals
from the sorted list of eligible paths. Each run verified all revisions
and both checkouts. The first three rows use the preceding three-run
medians for the same file. All other cells use one trial. Units are bytes.

| Writer | Growth, same file | Growth, spread | New page bytes, spread | New view bytes, spread |
|---|---:|---:|---:|---:|
| PackFS | 3,222,675 | 3,646,167 | 3,485,301 | 96,059 |
| Grouped | 813,489 | 873,719 | 705,021 | 103,895 |
| LayerFS | 5,440 | 5,463 | — | — |
| Grouped, split on first change | 303,540 | 1,160,616 | 703,781 | 392,027 |
| Grouped, split on second consecutive change | 330,526 | 890,931 | 706,511 | 119,616 |

Splitting each changed leaf saved 62.7% on the same file but cost 32.8%
more across the tree. The extra page references nearly quadrupled view
growth. Waiting for two consecutive edits in the same range saved 59.4%
on the same file with a 2.0% penalty across the tree. Test this rule first.
The sample does not establish the best size for other projects.

LayerFS reused capacity. A [separate check](../bench/results/layerfs-extent-check.jsonl)
saved store contents in memory before and after the 20 writes. It compared
each file in aligned 4 KiB blocks. A 29,401,088-byte file had 117 changed
blocks at the same length. A second file grew by 5,440 bytes. The growth
figure alone understates changed data. This check cannot count physical
writes or predict a long-run ratio.

The two experimental writers used temporary Go build overlays. The default
server and metadata format did not change. To repeat, use `-group-pages`
and change only the limit in [savePages](../internal/tree/pages.go).
Keep the initial load at 512. For the first experiment use 64 for an
existing dirty leaf. For the second, keep a single last-range value in
the server cache under its mutex. Use the following logic once per dirty
leaf before splitting the sorted names.

```text
limit = 512
if grouped and leaf has a previous key and cache exists
    current = (root, previous minimum path, previous maximum path)
    if current equals last range
        limit = 64
    last range = current
take at most limit rows
if the existing leaf must split
    parts = ceil(remaining rows / limit)
    take ceil(remaining rows / parts) rows
```

Run both edit commands below with `--tools grouped --runs 1` for each
overlay. Each test starts with an empty cache. The hint affects row count
only. Losing the hint requires no metadata recovery. The four experimental
records have `experimental_dirty_rows` set to 64. Only the last two have
`same_range_twice` set to true.

### Disk transfer experiments

The original test-only implementations used the same Codex TAR on Windows amd64 with Go 1.27.0. Each row gives
the median of [six rounds](../bench/results/transfer-probes.jsonl).
Variants rotated within each round. The test forced Go collection before
each sample. Allocations are total Go bytes allocated during that sample.
They do not measure peak memory. The harness loaded the TAR once.

| Phase | Variant | Time, ms | Allocated bytes |
|---|---|---:|---:|
| Stage two parts | Current | 720.94 | 119,767,952 |
| Stage two parts | Stream to a temporary file | 653.84 | 92,200 |
| Decode and hash | Current, serial | 914.52 | 3,629,344 |
| Decode and hash | Two workers | 621.87 | 4,742,808 |
| Decode and hash | Four workers | 371.00 | 6,923,360 |

- [Disk staging](../internal/tree/transfer.go) buffers each part.
  The prototype hashes while [Disk.Put](../internal/store/store.go) writes
  an unpublished file. It checks length and digest before publication.
  The two parts were 64 MiB and the remainder. The test rejected short,
  long and corrupt parts, then reread all successful writes outside the
  timer. Streaming used 99.92% fewer allocated bytes. It was faster in
  four of six pairs. Keep the allocation finding separate from elapsed
  time. These measurements exclude HTTP and commit.
- [Disk reads](../internal/tree/blocks.go) decode one chunk at a time.
  After one warm read, the prototype decoded up to four chunks concurrently.
  It verified each normalized hash, restored TAR headers in order and checked
  the whole-file SHA-256. Four workers took 59.4% less time at the median
  and won all six pairs. They allocated 3.29 MB more per read. The sink
  was a hash, with no HTTP or destination file. The result applies to
  local chunk recipes. It does not predict a presigned S3 or BOS transfer.

### Priorities before implementation

1. **Reduce metadata rewrites.** Keep existing page readers and the object
   store as the authority. Test the page split rule above on long histories,
   concurrent writers, cache eviction, point reads, listing and collection.
   [LayerFS directory pages](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/core/crates/layerfs-content/src/filesystem/tree/directory/codec.rs)
   separate names and inode references. PackFS stores paths, digests and
   segment references together. A second index would add read and recovery
   work. Test smaller dirty pages first.
2. **Bound parallel decode across requests.** [restic](https://github.com/restic/restic/blob/v0.20.0/internal/restorer/filerestorer.go#L218-L247)
   schedules restores by pack. [Kopia](https://github.com/kopia/kopia/blob/v0.23.1/repo/object/object_writer.go#L142-L180)
   bounds asynchronous work. Use a shared byte budget and serial fallback.
   Test cancellation, short writes, corrupt data, many readers and CPU limits.
   Keep the direct cloud paths intact. Test streaming for disk PUT separately.
3. **Cache successful checkouts.** The [SDK](../sdk/sync.go) records the local
   state before pull. A new destination has no file stamps at that point.
   Capture verified stamps after successful writes and retain the
   [two-second guard](../sdk/index.go). Test a concurrent local edit, a failed
   download and a restart. Count the extra work during checkout.
4. **Reduce list and scan overhead.** [Walk](../sdk/client.go) assembles
   all pages and the [CLI](../cmd/packfs/main.go) encodes the tree again.
   Compare a paged output option with the existing JSON response.
   Pin the revision, validate cursor progress and report partial failures.
   For sync, test batched directory reads and worker-local buffers as in
   [rclone](https://github.com/rclone/rclone/blob/v1.68.2/backend/local/local.go#L588-L702).
   Preserve lexical order for user filters.
5. **Overlap mixed checkouts.** [PackFS](../sdk/pull.go) completes direct
   files before ZIP selections. Compare bounded overlap with the current
   path on a large mixed tree. [LayerFS](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/control/crates/layerfs-store/src/data/project/export/walk.rs#L340)
   streams export records. [Kopia](https://github.com/kopia/kopia/blob/v0.23.1/snapshot/restore/restore.go#L380-L408)
   queues restore jobs. Keep one revision and verify each output. Repeat
   under network latency before changing the cloud defaults.

### Research workload commands

Use the [pinned source inputs and tool versions](#reproduce-the-six-tool-comparison).
For the original results build the server and CLI from `f8cc17f`. Use `--tools new grouped layerfs rclone juicefs restic kopia` for the directory comparison, and `--tools new grouped layerfs` for edit tests. Use the
[updated runner](../bench/compare_layerfs.py). Run the Linux commands on
a native filesystem. Do not put the executables or working directory
on a host file share. The test code does not run the source projects.

```sh
python3 bench/compare_layerfs.py ../bench-data --operations --runs 1 \
  --projects base-go durabletask-python skill-cli toolworker codex
python3 bench/compare_layerfs.py ../bench-data --compare --runs 3 \
  --projects codex-tar --tools new layerfs rclone juicefs restic kopia
python3 bench/compare_layerfs.py ../bench-data --edits 20 --runs 3 --projects codex
python3 bench/compare_layerfs.py ../bench-data --edits 20 --spread --runs 1 --projects codex
```

The current probe measures production staging and three decode widths.
It no longer includes the buffered prototype. Use the pinned Codex archive
and run from the repository root. The test skips without the variable.

```powershell
$env:PACKFS_PROBE_TAR = (Resolve-Path ../bench-data/fixtures/codex/0.tar).Path
go test -mod=readonly -count=1 -run TestTransferProbes -v ./internal/tree
```

## Earlier merge benchmark

The final build passed 24 operation trials and 48 storage trials across six tools.
All 96 checkouts matched the expected paths and file hashes. The tables compare
the same inputs on Linux. The [operation table](#six-tool-operation-comparison)
uses three runs per configuration. The [storage table](#storage-size-by-source-tree)
uses one run per input, except for the edited base-go row.
The [S3 and BOS recovery tests](#recovery-on-the-final-build) cover PackFS alone.
The two optional reuse indexes were off throughout the six-tool comparison.

| Workload | Result against `cfe1800` | Tradeoff |
|---|---|---|
| base-go, median of three | List fell from 13.08 to 9.25 ms. Checkout fell from 35.63 to 21.04 ms. | Unchanged sync rose from 9.57 to 11.17 ms. Publishing one edit rose from 22.12 to 25.50 ms. |
| Disk storage | skill-cli used 46.1% less space. Codex used 4.5% less. | The separate Windows trials below show the allocation cost of compression. |
| Codex, one run | First write fell from 1,652 to 1,304 ms. Checkout fell from 1,031 to 805 ms. | Recursive listing rose from 61.54 to 94.91 ms. Grouped metadata took 65.38 ms. |
| Codex TAR, one run | First write fell from 2,641 to 1,308 ms. | Checkout rose from 757 to 850 ms. LayerFS wrote the TAR in 512 ms. |

The [reuse](#optional-file-and-chunk-reuse), [disk](#single-file-disk-trials),
[capture and diff](#workspace-capture-and-path-diff) and [decoder](#metadata-decoding)
experiments below isolate individual changes during development. Their inputs and
timing boundaries differ from the final six-tool run.

### Six-tool operation comparison

The base-go input contains 100 files and 280,353 bytes. Times are milliseconds. Each cell takes the median of 3 fresh stores. For repeated calls, each store contributes its own median. A dash marks a call without a matching test. [Raw operation results](../bench/results/operations-six.jsonl).

| Operation | Before | PackFS | Grouped | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| First write | 45.55 | 44.04 | 61.93 | 86.98 | 136.16 | 458.50 | 787.24 | 867.13 |
| Unchanged write | 9.57 | 11.17 | 12.52 | — | 158.36 | 198.34 | 754.53 | 410.24 |
| Recursive list | 13.08 | 9.25 | 14.91 | 21.73 | 125.36 | — | 786.00 | 351.91 |
| Repeat list | 7.79 | 8.12 | 8.26 | 21.47 | 106.14 | — | 695.24 | 412.07 |
| Checkout | 35.63 | 21.04 | 28.73 | 37.62 | 268.83 | 303.05 | 735.56 | 572.71 |
| Fork branch | — | — | — | 32.79 | — | — | — | — |
| File stat | 8.01 | 8.37 | 9.37 | 14.24 | 118.45 | — | — | — |
| Read file | 8.90 | 7.70 | 8.64 | 15.48 | 117.91 | — | 643.19 | 323.26 |
| Publish edit | 22.12 | 25.50 | 27.44 | 59.37 | 167.39 | 585.78 | 796.64 | 367.13 |
| Diff | 11.93 | 8.39 | 11.22 | 19.89 | — | — | 722.76 | 656.29 |
| History | 6.58 | 9.64 | 8.80 | 13.37 | — | — | 1,052.62 | 607.60 |
| Read original file | 8.57 | 8.18 | 10.44 | 14.76 | — | — | 693.36 | 579.04 |
| Checkout after edit | 21.11 | 23.94 | 40.47 | 32.25 | 156.91 | 337.12 | 710.21 | 448.52 |
| Make directory | 19.22 | 15.10 | 19.19 | 77.90 | 106.14 | — | — | — |
| Copy | 14.13 | 15.87 | 17.86 | 73.72 | 101.56 | — | — | — |
| Move | 13.43 | 16.97 | 16.24 | 77.19 | 97.46 | — | — | — |
| Remove file | 14.77 | 17.77 | 15.37 | 148.46 | 87.40 | — | — | — |
| Remove directory | 18.13 | 14.58 | 19.24 | 66.68 | 86.06 | — | — | — |
| Restore one file | 17.93 | 14.68 | 14.17 | 61.69 | — | — | — | — |
| Create snapshot name | — | 9.01 | 10.16 | — | — | — | — | — |
| List snapshot names | — | 8.69 | 9.28 | — | — | — | — | — |
| Delete snapshot name | — | 11.29 | 10.60 | — | — | — | — | — |

The [runner](../bench/compare_layerfs.py) appends 19 bytes to `README.md`. PackFS sends one file. LayerFS forks first and writes that file on the branch. rclone and JuiceFS sync a directory. The backup tools snapshot the directory again. Each tool restores the whole directory before and after the edit. Both restores must match every regular path and SHA-256. Tools that support historical reads must return the original file. The move check reads the destination. The restore check compares the restored file to the original. A PackFS snapshot names an immutable revision. LayerFS fork creates a writable branch. Each operation run rotates the tool order by one position.

Each time includes a fresh CLI process. The PackFS daemon stays running. Recursive listings check the complete set of file paths. Paths in the two mirrors and entries in a backup have different metadata. LayerFS starts one process per page of 1,000 entries. The JuiceFS sync CLI has no comparable recursive listing in this test. It uses a local file backend with SQLite. The tests exclude service setup, source preparation, result parsing and separate checks.

### Storage size by source tree

Values are decimal MB. Count each store after the initial import, three unchanged calls and two listings where available, then a verified checkout. The totals include retained revisions and any tool-specific metadata, including SQLite for JuiceFS. PackFS uses files only. Exclude client caches and the checkout. The last row measures the base-go stores after the README edit, before the file move tests. That row uses the three operation runs. All other rows use one run per input and tool. [Raw storage results](../bench/results/storage-six.jsonl).

| Input | Before | PackFS | Grouped | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| base-go | 0.159 | 0.159 | 0.136 | 0.486 | 0.280 | 4.601 | 0.146 | 0.340 |
| durabletask-python | 1.996 | 1.996 | 1.874 | 2.125 | 4.729 | 9.173 | 1.749 | 4.849 |
| skill-cli | 2.951 | 1.591 | 1.478 | 1.698 | 4.779 | 9.215 | 1.408 | 4.869 |
| toolworker | 6.313 | 6.313 | 5.998 | 6.356 | 21.386 | 25.965 | 5.976 | 21.631 |
| codex | 33.138 | 31.639 | 28.341 | 29.459 | 110.628 | 117.845 | 29.062 | 112.710 |
| codex-tar | 22.880 | 22.880 | 22.880 | 29.674 | 119.665 | 120.122 | 22.329 | 119.725 |
| base-go after edit | 0.193 | 0.193 | 0.147 | 0.488 | 0.280 | 4.609 | 0.168 | 0.350 |

The default store shrank 46.1% on skill-cli and 4.5% on Codex. The JSON test artifact and Codex lockfile now enter the adaptive disk compression path. Grouped storage was 13.0% smaller than LayerFS on skill-cli and 3.8% smaller on Codex. This measures logical bytes after publication. The client still sends the original files. These tests do not cover S3 or BOS.

### Six-tool timings for larger inputs

Milliseconds from the same single-run storage comparison. Treat the timings as observations. Contention on the host changes CLI startup and compression times. The TAR contains the same tree as one file.

| Input and operation | Before | PackFS | Grouped | LayerFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| skill-cli write | 111.16 | 94.22 | 78.24 | 113.06 | 130.58 | 1,234.75 | 789.25 | 349.98 |
| skill-cli list | 9.10 | 7.64 | 8.84 | 15.11 | 81.85 | — | 494.17 | 190.64 |
| skill-cli checkout | 57.59 | 56.97 | 47.33 | 54.15 | 187.14 | 383.66 | 441.35 | 325.60 |
| codex write | 1,652.14 | 1,303.73 | 1,151.20 | 2,416.41 | 1,882.36 | 31,098.40 | 2,636.31 | 1,239.37 |
| codex list | 61.54 | 94.91 | 65.38 | 472.31 | 231.66 | — | 878.25 | 974.06 |
| codex checkout | 1,030.93 | 804.76 | 894.17 | 1,383.90 | 3,034.21 | 5,187.07 | 2,245.71 | 6,533.43 |
| codex-tar write | 2,640.59 | 1,307.64 | 1,290.31 | 511.69 | 389.01 | 234.13 | 1,356.17 | 987.65 |
| codex-tar list | 6.18 | 6.63 | 4.83 | 9.06 | 73.36 | — | 766.58 | 184.67 |
| codex-tar checkout | 756.88 | 850.39 | 629.03 | 451.89 | 405.90 | 270.92 | 1,170.62 | 821.92 |

In this sample the TAR first write took 50.5% less time with the new defaults. The TAR checkout took 12.4% more time. These single samples do not establish a stable ranking or isolate the effects of host load.

### Reproduce the six-tool comparison

The tests used Linux amd64 under WSL2 with RAM-backed ext4. Before uses the previous main branch at `cfe1800`. PackFS uses the updated defaults. The updated server wrote metadata version 1 to the head and disk recipes. Build `cfe1800` as `oldlinux` and the updated code as `newlinux` with Go 1.27.0. Each directory contains `packfs` and `packfsd`. Grouped enables `-group-pages`. Use LayerFS 2.0.1, rclone 1.68.2, JuiceFS 1.4.2, restic 0.20.0 and Kopia 0.23.1 under `../bench-data`. The [preparation script](../bench/compare_projects.py) needs an empty data directory and local Git clones. Prepare the fixtures before placing binaries.

```sh
python3 bench/compare_projects.py --scratch ../bench-data --repos ../repos --prepare
python3 bench/compare_layerfs.py ../bench-data --operations --runs 3 --tools old new grouped layerfs rclone juicefs restic kopia
python3 bench/compare_layerfs.py ../bench-data --compare --runs 1 --tools old new grouped layerfs rclone juicefs restic kopia
```

The digest of the 45 production Go files for this test is `d86c189b2866d3b0bdfad211ff1102b2e0f17e4a6cd3ae580506d72f485c4396`. Verify it from a Linux checkout with LF line endings.

```sh
find cmd internal sdk server -type f -name '*.go' ! -name '*_test.go' | LC_ALL=C sort | xargs sha256sum | sha256sum
```

### Optional file and chunk reuse

The [test](../server/reuse_bench_test.go) sent three 8 MiB files to a fresh
Windows disk store over loopback. Two files matched. The third differed by
one bit in the last byte. Each case ran four times in rotating order. Medians
exclude the verified checkout. Bytes stored include metadata. [Raw results](../bench/results/reuse.jsonl).

| Options | Sent bytes | Stored bytes | Sync ms |
|---|---:|---:|---:|
| Defaults | 25,165,824 | 25,180,234 | 420.01 |
| `--reuse-files` | 16,777,216 | 16,787,415 | 282.25 |
| `-reuse-chunks` | 25,165,824 | 8,874,437 | 332.31 |
| Both | 16,777,216 | 8,870,225 | 242.00 |

File reuse skipped one exact copy. Chunk reuse kept the shared prefix of the
edited file on disk once. Each setting defaults to off. The test intentionally
contains duplicates. It cannot predict savings for unrelated source files.

### Single-file disk trials

These Windows runs isolate the disk compressor. They alternate the previous and
updated implementations over four fresh processes per build. Each test ran
garbage collection before the upload and compared the downloaded bytes afterward.
The store sizes include metadata at the time of this experiment. Allocation is
the change in process-wide total allocated bytes. It includes client and server.
It does not measure peak memory. [Raw measurements](../bench/results/disk-chunks.jsonl).

| Input | Old ms | New ms | Old bytes | New bytes | Old allocated MB | New allocated MB |
|---|---:|---:|---:|---:|---:|---:|
| skill-cli JSON | 96.56 | 119.40 | 1,413,732 | 53,559 | 2.08 | 7.74 |
| Codex lockfile | 125.59 | 158.12 | 1,775,924 | 274,714 | 2.31 | 13.30 |
| Pseudorandom | 82.94 | 90.16 | 1,413,736 | 1,413,736 | 1.92 | 1.94 |
| Codex TAR | 2,834.49 | 1,766.58 | 22,880,284 | 22,880,301 | 145.20 | 154.23 |

For [TestChunkTrial](../server/chunks_bench_test.go), copy the 1,412,675-byte JSON
from the pinned skill-cli fixture to `skill` and the 1,774,869-byte Codex lockfile
to `lock`. Copy the Codex `0.tar` to `codex.tar`. Set `PACKFS_DISK_BENCH_DIR` to
their directory. The test generates its own random file.

### Workspace capture and path diff

The [capture benchmark](../sdk/workspace_test.go) used 100 files of 4 KiB on
Windows. Each value is the median of three runs with five captures per run.
It includes release of the staging copy. It excludes creation of a volume
snapshot, network transfer and publication.

| Capture | Time ms | Allocated bytes |
|---|---:|---:|
| Full copy | 158.22 | 745,939 |
| One known file | 7.09 | 31,745 |
| Borrow a sealed tree | 0.127 | 1,008 |

[TestPathDiffReads](../server/path_diff_test.go) put 65,536 files under `/other`
and one under `/wanted`. It edited 64 files under `/other`. The in-memory
object counter recorded 3 GETs and 24,720 bytes to check `/wanted`. The full
diff returned 64 edits using 131 GETs and 7,233,676 bytes. The two queries
answer different questions. This measures the work avoided on an unrelated path.

```sh
PACKFS_REUSE_BENCH=1 go test -mod=readonly -count=1 -v -run TestReuseCost ./server
PACKFS_DISK_BENCH_DIR=../inputs go test -mod=readonly -count=1 -v -run TestChunkTrial ./server
PACKFS_INDEX_BENCH=1 go test -mod=readonly -count=1 -v -run TestPathDiffReads ./server
go test -run NoTests -bench BenchmarkWorkspaceCapture -benchmem -benchtime=5x -count=3 ./sdk
```

### Metadata decoding

The [decoder benchmark](../internal/tree/metadata_test.go) reads a synthetic head with
32 receipts and a map of 391 pages covering 200,000 files. These are the costs of
the current reader on two compatible encodings. The older layout requires extra
validation passes. The view records contain page bounds and keys, with no file
payloads or file lists. Medians come from five Windows runs of 200 decodes each.
The timer excludes I/O, cache hits and record generation. [Raw results](../bench/results/metadata.jsonl).

| Record | Stored bytes | Decode µs | Allocated bytes | Allocations |
|---|---:|---:|---:|---:|
| Unversioned head | 6,424 | 120.59 | 13,563 | 31 |
| Version 1 head | 6,442 | 52.50 | 6,763 | 25 |
| Unversioned page map | 27,113 | 670.32 | 104,671 | 1,157 |
| Version 1 page map | 34,951 | 610.14 | 84,070 | 1,562 |

The lower path boundary takes space and allocates one string per page. It lets
the server rule out pages without fetching their rows. Longer paths can increase
the size of the map. For this input the cost was 7,838 extra bytes per revision.
A full map still fits in one GET. No database needs to be restored to read it.

```sh
go test -mod=readonly -run NoTests -bench BenchmarkMetadata -benchtime=200x -count=5 -benchmem ./internal/tree
```

### Recovery on the final build

The final [cloud test](../server/path_diff_test.go) used a fresh prefix on each
provider. After snapshot and root restore, it removed only the test head. It
verified that collection stopped, restored the saved head, rejected a second
restore over the live root, ran the metadata check again and read the file
through the other server. Both providers passed. Each cleanup removed six
remaining objects and confirmed the prefix was empty.

| Provider | Create snapshot ms | Root restore ms | Recovery exercise ms | Recovery GET | Recovery PUT |
|---|---:|---:|---:|---:|---:|
| BOS | 187 | 295 | 1,503 | 18 | 1 |
| S3 | 5,367 | 4,238 | 6,974 | 18 | 1 |

The recovery timer includes the initial check, the simulated loss, validation,
the conditional write and the final read. The counters exclude LIST and DELETE.
First publication also checks the `views/` prefix when no head exists. S3
snapshot and root restore still needed 2 GETs and 1 PUT, then 3 GETs and 2 PUTs.
Their wall times were much higher than in the earlier trials. The test did not
isolate a cause. [Final cloud results](../bench/results/recovery-cloud.jsonl).

### Snapshot and restore on S3 and BOS

Two PackFS servers shared one private prefix on each provider. Each check used
two identical eight-byte files, a history limit of one revision, a rename
with zero payload upload, a deletion and two collection passes. The old
snapshot remained readable. The test restored the root from the named revision,
removed its name and verified the restored file again. Neither operation issued
a provider COPY. Each run removed six remaining objects and verified an empty prefix.
Both providers passed twice before the recovery changes. [Raw provider counters](../bench/results/snapshot-cloud.jsonl).

| Store | Operation | GET | PUT | Read bytes | Written bytes | Run 1 ms | Run 2 ms |
|---|---|---:|---:|---:|---:|---:|---:|
| BOS | Create snapshot | 2 | 1 | 510 | 364 | 176 | 166 |
| BOS | Restore root | 3 | 2 | 842 | 673 | 272 | 253 |
| S3 | Create snapshot | 2 | 1 | 508–510 | 363–364 | 917 | 792 |
| S3 | Restore root | 3 | 2 | 841–842 | 673 | 1,321 | 1,437 |

The two runs per provider used different prefixes. Network distances differ.
The operation counts apply to this small retained history. Older receipts can
require another read. Larger views need more bytes. To repeat the check, use the
[cloud test setup](#cloud-checks-and-reports) with `PACKFS_TEST_SNAPSHOTS=1`,
a new disposable prefix and an unversioned test bucket.

## Previous storage and listing comparison

On 2026-12-28 we tested PackFS, LayerFS, rclone, JuiceFS, restic and Kopia on the same six inputs. All [54 checkouts](#all-storage-tools) matched the originals. The [20 S3 and BOS trials](#s3-and-bos-checks) cover PackFS only. The [earlier operation tests](#operations-on-base-go) also cover edit, stat, read, move, delete and history where available.

| Question | Result |
|---|---|
| How much space does Codex use? | PackFS fell from 37.39 MB to 33.14 MB by default. Grouped metadata reduced it to 29.84 MB. LayerFS used 29.46 MB and restic used 29.06 MB. |
| What made listing cheaper? | A cold Codex listing with grouped pages used 6 GETs instead of 27. Metadata reads fell from 4.16 MB to 0.83 MB on both providers. A warm walk still checks the head on each request. |
| Did the short upload recover? | In the [15-rotation test](#short-uploads), base-go took 16.19 ms at the median. Main took 17.15 ms and the pre-fix build took 17.72 ms. The paired cloud samples showed no consistent gain. |

### What changed

The LayerFS review covered its [directory records](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/core/crates/layerfs-content/src/filesystem/tree/directory/codec.rs), [read-ahead](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/core/crates/layerfs-content/src/filesystem/tree/directory/read_ahead.rs) and [storage codec](https://github.com/Ephemeral-AI-Lab/layerfs/blob/v2.0.1/core/crates/layerfs-storage/src/encoding/codec.rs). PackFS keeps ZIP file data and changes three paths.

- The [ZIP encoder](../sdk/pack.go) uses standard Deflate above 512 files per pack. Smaller packs keep fast Deflate. The encoder reuses separate pools so a retry uses the same compression level. Codex client upload bytes fell 12.7%.
- The [listing path](../internal/tree/listing.go) seeks to the page and cursor. It reads up to six pages at a time and caches the public file fields. It skips segment decoding and avoids a path map for each page.
- [Grouped pages](../internal/tree/pages.go) can share an object read. The writer compresses a page only when this reduces size. The reader still accepts plain pages. Upgrade all readers and maintenance jobs before enabling `-group-pages`. An old reader cannot decode the new frames. Old cleanup code can discard shared data.

Use these build keys to read the result files.

| Key | Table name | Version |
|---|---|---|
| `old`, `main` | main | `3468b62` |
| `pre` | Pre-fix | `d6e98df` |
| `new` | PackFS | `60acb95` for the scale, allocation and initial provider tests. `1364c37` for the final CLI tests. |
| `grouped` | Grouped | Corresponding PackFS build with `-group-pages` |
| `control`, `latest` | Control, Final | `3468b62` and `1364c37` in the paired provider check |

PackFS used Go 1.27.0. The other CLIs were LayerFS 2.0.1, rclone 1.68.2, JuiceFS 1.4.2, restic 0.20.0 and Kopia 0.23.1.

### Short uploads

[First test](../bench/results/small-cli.jsonl) and [final test](../bench/results/small-cli-tuned.jsonl) on base-go, 100 files and 280,353 bytes. Each rotation used a fresh store for each build. All 72 checkouts matched. Compare builds within one test. Host load changed between tests.

| Test | Build | Runs | First median ms | Min ms | Max ms | Repeat median ms |
|---|---|---:|---:|---:|---:|---:|
| First | main | 9 | 23.52 | 20.45 | 25.99 | 5.21 |
| First | Pre-fix | 9 | 23.81 | 21.34 | 27.54 | 5.12 |
| First | 60acb95 | 9 | 24.06 | 20.34 | 30.94 | 5.26 |
| Final | main | 15 | 17.15 | 15.11 | 19.24 | 3.83 |
| Final | Pre-fix | 15 | 17.72 | 14.42 | 28.18 | 3.97 |
| Final | 1364c37 | 15 | 16.19 | 12.84 | 18.60 | 4.00 |

The first test still showed a small regression. The SDK skips read-ahead for short initial scans. The final SDK starts fewer encoders for batches up to 1 MiB. When a single ZIP is in memory, the caller sends the create-only PUT directly. A failed PUT leaves the part incomplete. The final median fell 8.6% from the pre-fix build and 5.6% from main.

The [Linux Go benchmarks](../bench/results/small-alloc.jsonl) used four samples per case and build, 25 iterations per sample. Each row shows medians. The sync test uses 512 files and a local HTTP server. It measures a process that can reuse buffers. These measurements precede the last worker adjustment.

| Case | Build | ms/op | MB/op | Allocations/op |
|---|---|---:|---:|---:|
| First | main | 16.24 | 6.01 | 23,899.00 |
| First | Pre-fix | 16.54 | 6.22 | 24,350.50 |
| First | PackFS | 16.28 | 5.67 | 23,794.00 |
| Unchanged | main | 2.73 | 1.07 | 7,220.50 |
| Unchanged | Pre-fix | 2.96 | 0.98 | 7,218.00 |
| Unchanged | PackFS | 3.02 | 0.98 | 7,217.50 |
| Pack | main | 1.14 | 0.25 | 1,221.00 |
| Pack | Pre-fix | 1.06 | 0.25 | 1,202.50 |
| Pack | PackFS | 0.87 | 0.25 | 1,203.00 |

The first 512-file sync allocated 8.9% fewer bytes than the pre-fix build. First sync time was close to main. Unchanged sync ran slower than main, even with fewer allocated bytes.

### Listing at 200,000 files

The [Windows index test](../bench/results/listing-scale.jsonl) retained 512 revisions in an in-memory object store. A full walk needs 20 HTTP requests. The cache budget was 64 MiB. No provider latency is included.

| Build | Operation | ms | GETs | Bytes read |
|---|---|---:|---:|---:|
| main | walk | 924 | 411 | 25,061,449 |
| main | walk-warm | 792 | 411 | 25,061,449 |
| Pre-fix | walk | 899 | 411 | 25,061,489 |
| Pre-fix | walk-warm | 723 | 411 | 25,061,489 |
| PackFS | walk | 823 | 411 | 21,061,449 |
| PackFS | walk-warm | 725 | 20 | 261,040 |

The compact listing fits the cache. A warm walk reads 20 heads and no data pages. Serializing and receiving 200,000 entries still takes 725 ms.

### S3 and BOS checks

The [provider trials](../bench/results/storage-cloud.jsonl) used real S3 in us-west-2 and BOS in Beijing. Each trial uses a new random prefix with three local HTTP servers on Windows for upload, cached reads and export. The timed upload includes reading the source and publishing a revision. The client sends ZIPs and standalone objects directly. The client payload and server metadata bytes are separate. First PUTs count server PUT requests only. They exclude signed client PUTs, provider retries, probes and cleanup.

Each cold listing starts with a cached head and no cached listing pages. Each warm listing immediately repeats it. Counters include the head read for each HTTP page. SDK unchanged times use five calls with a warm client index and warm server. The cold and warm series each made no writes. Another node exported the first revision and the test checked all file contents.

| Store | Input | Build | First ms | Client bytes | First PUTs | List ms | GETs | Bytes read | Warm ms | GETs | Unchanged ms | Export ms |
|---|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| BOS | base-go | main | 946 | 127,719 | 4 | 166 | 3 | 31,667 | 50 | 1 | 47.00 | 293 |
| BOS | base-go | PackFS | 977 | 127,719 | 4 | 155 | 3 | 31,026 | 48 | 1 | 48.00 | 292 |
| BOS | base-go | Control | 870 | 127,719 | 4 | 150 | 3 | 31,667 | 44 | 1 | 43.00 | 247 |
| BOS | base-go | Final | 916 | 127,719 | 4 | 153 | 3 | 31,028 | 43 | 1 | 46.00 | 248 |
| BOS | toolworker | main | 3268 | 6,556,383 | 6 | 380 | 5 | 396,232 | 51 | 1 | 55.00 | 1308 |
| BOS | toolworker | PackFS | 3268 | 5,913,186 | 6 | 341 | 5 | 391,401 | 55 | 1 | 52.00 | 1239 |
| BOS | toolworker | Grouped | 2979 | 5,913,186 | 4 | 181 | 3 | 76,492 | 50 | 1 | 50.00 | 1213 |
| BOS | codex | main | 44377 | 33,180,793 | 27 | 1781 | 27 | 4,163,835 | 211 | 2 | 927.00 | 12614 |
| BOS | codex | PackFS | 11697 | 28,967,412 | 27 | 1269 | 27 | 4,126,971 | 182 | 2 | 350.00 | 4857 |
| BOS | codex | Grouped | 10717 | 28,967,412 | 6 | 717 | 6 | 829,295 | 174 | 2 | 311.00 | 4329 |
| S3 | base-go | main | 3984 | 127,719 | 4 | 805 | 3 | 31,667 | 246 | 1 | 255.00 | 1130 |
| S3 | base-go | PackFS | 4016 | 127,719 | 4 | 778 | 3 | 31,028 | 260 | 1 | 252.00 | 1198 |
| S3 | base-go | Control | 4031 | 127,719 | 4 | 782 | 3 | 31,667 | 256 | 1 | 262.00 | 1132 |
| S3 | base-go | Final | 4014 | 127,719 | 4 | 792 | 3 | 31,028 | 269 | 1 | 259.00 | 1140 |
| S3 | toolworker | main | 6997 | 6,556,383 | 6 | 1336 | 5 | 396,230 | 318 | 1 | 260.00 | 2631 |
| S3 | toolworker | PackFS | 7029 | 5,913,186 | 6 | 1275 | 5 | 391,401 | 268 | 1 | 260.00 | 2746 |
| S3 | toolworker | Grouped | 6394 | 5,913,186 | 4 | 783 | 3 | 76,499 | 258 | 1 | 256.00 | 2484 |
| S3 | codex | main | 26630 | 33,180,793 | 27 | 4166 | 27 | 4,163,835 | 592 | 2 | 326.00 | 14061 |
| S3 | codex | PackFS | 20403 | 28,967,412 | 27 | 4160 | 27 | 4,126,971 | 618 | 2 | 493.00 | 12876 |
| S3 | codex | Grouped | 17137 | 28,967,412 | 6 | 2453 | 6 | 829,297 | 662 | 2 | 478.00 | 11726 |

The test verified an empty prefix after deleting 216 objects across 20 trials. The inputs used single PUTs. Bucket settings were unchanged. Cleanup checked current objects under each prefix. The account could not list S3 object versions. The S3 head check returned no version ID.

Use the request and byte counts to compare likely storage and request costs. Actual charges depend on provider, region, storage class and data route. Grouping can keep stale ranges in a live object until its last reference expires. One sample per build on each provider cannot establish a latency distribution. Host load and the time to open local files varied, especially on the first Codex run.

On Codex, grouping reduced cold listing time by 41% on S3 and 60% on BOS relative to main. Warm S3 listing took 662 ms instead of 592 ms. The final short upload and its main control used the same 127,719 payload bytes. S3 took 4,014 vs 4,031 ms. BOS took 916 vs 870 ms. These pairs do not show a consistent cloud speedup.

### All storage tools

The [54 fresh-store trials](../bench/results/storage-peers.jsonl) used Linux amd64 on WSL2 with a RAM-backed ext4 volume. Each input used the same regular files in every tool. All restores matched every path and SHA-256. Input projects were never executed. Times include CLI startup and exclude fixture preparation, service startup, creating empty stores and verification. Each first write and checkout has one sample. Repeat is the median of three unchanged requests. Tool order was fixed. Timing can vary with competing host work.

The source trees contain 100 base-go files, 421 durabletask-python files, 452 skill-cli files, 1,061 toolworker files and 10,693 Codex files. Codex TAR holds the same Git archive as one file. The JSONL rows identify the commit, tree hash and file count.

All times are milliseconds. Store size uses logical bytes divided by 1,000,000 after the repeats and checkout. It includes store metadata and any retained history. Separate client caches and the checkout are excluded. A dash marks an operation without a corresponding measurement.

| Input | Build | First | Repeat | List | List again | Checkout | Store MB |
|---|---|---:|---:|---:|---:|---:|---:|
| base-go | main | 37.45 | 7.93 | 9.37 | 6.73 | 13.20 | 0.160 |
| base-go | Pre-fix | 33.10 | 7.65 | 7.17 | 5.98 | 11.31 | 0.160 |
| base-go | PackFS | 27.82 | 6.32 | 7.83 | 6.56 | 15.31 | 0.159 |
| base-go | Grouped | 36.64 | 6.28 | 6.91 | 6.64 | 14.43 | 0.136 |
| base-go | LayerFS | 57.51 | — | 12.11 | 10.92 | 20.71 | 0.486 |
| base-go | rclone | 98.14 | 90.83 | 71.71 | 69.44 | 78.36 | 0.280 |
| base-go | JuiceFS | 289.33 | 137.43 | — | — | 131.57 | 4.593 |
| base-go | restic | 803.03 | 715.00 | 871.18 | 706.50 | 673.36 | 0.146 |
| base-go | Kopia | 172.38 | 172.20 | 160.78 | 172.18 | 187.55 | 0.340 |
| durabletask-python | main | 52.14 | 5.64 | 6.19 | 6.27 | 52.90 | 1.998 |
| durabletask-python | Pre-fix | 56.26 | 5.30 | 6.85 | 5.43 | 28.44 | 1.998 |
| durabletask-python | PackFS | 50.12 | 5.28 | 6.10 | 4.93 | 32.65 | 1.996 |
| durabletask-python | Grouped | 51.50 | 5.50 | 6.81 | 4.96 | 29.96 | 1.874 |
| durabletask-python | LayerFS | 74.19 | — | 17.81 | 16.99 | 39.12 | 2.125 |
| durabletask-python | rclone | 104.24 | 92.07 | 70.35 | 68.61 | 124.86 | 4.729 |
| durabletask-python | JuiceFS | 746.93 | 169.25 | — | — | 179.32 | 9.181 |
| durabletask-python | restic | 707.85 | 717.01 | 659.92 | 666.90 | 771.39 | 1.751 |
| durabletask-python | Kopia | 274.43 | 225.65 | 244.75 | 216.67 | 445.53 | 4.849 |
| skill-cli | main | 56.75 | 5.71 | 6.95 | 4.21 | 31.62 | 2.952 |
| skill-cli | Pre-fix | 57.87 | 4.95 | 6.64 | 6.19 | 30.71 | 2.952 |
| skill-cli | PackFS | 57.03 | 5.93 | 6.36 | 5.51 | 34.87 | 2.951 |
| skill-cli | Grouped | 56.14 | 6.01 | 7.77 | 5.30 | 33.76 | 2.838 |
| skill-cli | LayerFS | 90.13 | — | 10.46 | 9.23 | 44.63 | 1.698 |
| skill-cli | rclone | 104.27 | 89.13 | 63.89 | 56.53 | 117.15 | 4.779 |
| skill-cli | JuiceFS | 736.78 | 177.11 | — | — | 227.65 | 9.206 |
| skill-cli | restic | 812.04 | 762.31 | 850.60 | 696.73 | 687.23 | 1.408 |
| skill-cli | Kopia | 209.43 | 167.96 | 156.25 | 160.71 | 299.19 | 4.868 |
| toolworker | main | 190.94 | 12.80 | 10.03 | 7.76 | 109.77 | 6.961 |
| toolworker | Pre-fix | 161.19 | 12.74 | 12.65 | 9.36 | 114.18 | 6.961 |
| toolworker | PackFS | 165.88 | 10.51 | 9.77 | 9.29 | 87.15 | 6.313 |
| toolworker | Grouped | 157.46 | 11.29 | 11.30 | 7.97 | 90.32 | 5.998 |
| toolworker | LayerFS | 289.38 | — | 37.29 | 37.43 | 142.20 | 6.356 |
| toolworker | rclone | 274.04 | 216.62 | 84.31 | 78.25 | 247.86 | 21.386 |
| toolworker | JuiceFS | 1,608.46 | 334.44 | — | — | 374.99 | 25.981 |
| toolworker | restic | 812.67 | 746.20 | 635.43 | 629.03 | 717.16 | 5.978 |
| toolworker | Kopia | 301.45 | 191.47 | 163.01 | 159.56 | 445.46 | 21.631 |
| codex | main | 1,239.71 | 77.49 | 66.97 | 46.58 | 699.96 | 37.389 |
| codex | Pre-fix | 846.65 | 78.95 | 91.09 | 65.07 | 725.33 | 37.389 |
| codex | PackFS | 1,098.69 | 56.17 | 57.71 | 45.20 | 620.30 | 33.138 |
| codex | Grouped | 901.83 | 47.81 | 56.44 | 69.16 | 589.49 | 29.841 |
| codex | LayerFS | 2,078.89 | — | 388.47 | 378.36 | 880.33 | 29.459 |
| codex | rclone | 1,643.25 | 1,103.72 | 154.19 | 145.03 | 1,961.30 | 110.628 |
| codex | JuiceFS | 25,457.17 | 2,467.72 | — | — | 4,176.83 | 117.849 |
| codex | restic | 1,973.23 | 927.07 | 974.35 | 830.23 | 1,762.45 | 29.057 |
| codex | Kopia | 1,034.14 | 381.23 | 321.53 | 333.72 | 5,035.41 | 112.712 |
| codex-tar | main | 2,797.08 | 4.62 | 4.15 | 4.49 | 593.04 | 22.880 |
| codex-tar | Pre-fix | 1,841.82 | 4.39 | 8.28 | 4.49 | 611.38 | 22.880 |
| codex-tar | PackFS | 1,557.88 | 4.00 | 4.31 | 4.01 | 566.15 | 22.880 |
| codex-tar | Grouped | 1,683.95 | 3.48 | 4.32 | 3.60 | 527.42 | 22.880 |
| codex-tar | LayerFS | 650.60 | — | 11.65 | 10.90 | 528.00 | 29.678 |
| codex-tar | rclone | 345.52 | 330.54 | 65.58 | 62.61 | 333.07 | 119.665 |
| codex-tar | JuiceFS | 328.88 | 224.29 | — | — | 315.90 | 120.122 |
| codex-tar | restic | 1,136.48 | 690.12 | 678.87 | 613.70 | 1,157.05 | 22.331 |
| codex-tar | Kopia | 1,182.47 | 371.95 | 330.26 | 340.20 | 1,437.95 | 119.725 |

#### How the operations differ

- PackFS uses a local HTTP daemon. Listing returns recursive paths and file metadata. The first listing follows the three unchanged syncs. It can already have a warm head. The runner checks the complete path and digest map.
- LayerFS uses local project import, recursive glob with 1,000 entries per page and project export. The glob timings include all cursor requests. It has no directly comparable unchanged directory push in this test.
- rclone uses filesystem sync with checksums and recursive file names. JuiceFS uses local files and SQLite, with a checked sync. Its sync CLI did not provide an equivalent standalone recursive listing. The table includes its SQLite files.
- restic and Kopia use filesystem repositories. Repeating a snapshot can write metadata. Their recursive snapshot listings return different fields. The runner verifies the full checkout separately. The single-file TAR case measures the different treatment of one large input.
- Grouped PackFS used 1.3% more space than LayerFS on Codex. Default PackFS used 12.5% more. In this trial Kopia wrote Codex in 1,034 ms and default PackFS took 1,099 ms. The pre-fix build wrote it in 847 ms. Standard Deflate trades CPU time for space. On skill-cli, restic and LayerFS still used much less space. The ZIP writer compresses each entry independently. It cannot share repeated ranges between small files. PackFS kept the TAR smaller than LayerFS. Its first write took longer.


### Historical project coverage

The cross-tool suite includes every input from the [previous five-tool comparison](#earlier-comparison-on-five-local-backends). PackFS also has separate Git history and capacity tests. The following rows show the earlier results. They use different commits and test methods. We did not rerun these workloads across the storage tools.

| Previous workload | Changes | First publish or sync, ms | Change median, ms | Source |
|---|---:|---:|---:|---|
| OpenCode | 2,000 | 2,622.97 | 110.07 | [HTTP and disk](#http-and-disk) |
| Arch Linux | 1,000 | 2,533.31 | 71.14 | [HTTP and disk](#http-and-disk) |
| LLVM | 20 | 66,806.60 | 132.75 | [HTTP and disk](#http-and-disk) |
| LLVM plus T3 Code | 0 | 59,057.93 | — | [200,000-file boundary](#http-and-disk) |
| Flask | 20 | 363.55 | 163.06 | [Disk, BOS and S3](#directory-sync-and-real-object-stores) |

### Repeat the latest tests

Use a clean input directory `../bench-data` and local Git clones under `../repos`. See the [fixture map](../bench/compare_projects.py). Place each Linux CLI in `../bench-data`. For PackFS, build both `packfs` and `packfsd` in `oldlinux`, `prelinux` and `newlinux` under `../bench-data`. Use the build keys above. By default, `--compare` selects all six inputs, the new PackFS build, grouped pages and all five peer tools. The first comparison below adds both earlier builds. The [runner](../bench/compare_layerfs.py) uses a temporary directory under its current working directory. Select that filesystem before the run.

```sh
python3 bench/compare_projects.py --scratch ../bench-data --repos ../repos --prepare
python3 bench/compare_layerfs.py ../bench-data --compare --runs 1 --projects base-go durabletask-python skill-cli toolworker codex codex-tar --tools old pre new grouped layerfs rclone juicefs restic kopia
python3 bench/compare_layerfs.py ../bench-data --compare --runs 15 --projects base-go --tools old pre new
PACKFS_INDEX_BENCH=1 go test -count=1 -run '^TestIndexScale$' -v ./server
go test -run '^$' -bench '^(BenchmarkDirectorySync|BenchmarkPack)$' -benchmem -benchtime=25x -count=2 ./sdk ./server
```

For the initial short test, use `60acb95` in `newlinux` with `--runs 9 --tools pre new old`. Run the Go benchmarks in main, pre, new, new, pre, main order. For each cloud build use the same [cloud measurements](../server/cloud_test.go). The main control used the updated measurement code without grouping. Supply provider settings and credentials through the environment. Select `PACKFS_TEST_STORE=s3` or `bos` and point `PACKFS_TEST_SYNC_DIR` to the extracted tree. Use a disposable unversioned test bucket. Set `PACKFS_TEST_GROUP_PAGES=1` only for grouped tests. Run `go test -count=1 -timeout 18m -v -run '^TestCloud$' ./server`. Verify the cleanup message before reusing the bucket.

## Earlier LayerFS comparison

### PackFS, LayerFS and Kopia on Linux

These earlier runs call `d6e98df` PackFS. See the [latest comparison](#first-upload-profile-and-fixes) for the follow-up fixes.

On 2026-12-28 all 123 CLI trials restored the expected file names and
contents. The largest input was Codex with 10,693 files and 110,627,645 bytes.
On memory-backed ext4 the median first upload fell **33.0%** from 2.02 s
to 1.36 s. The updated build was faster in four of five rotations. Median
unchanged sync fell **18.5%** from 128.63 to 104.86 ms.

On that input and filesystem, LayerFS imported in 3.34 s and used
**21.6% less storage** than PackFS after an edit. Kopia took 1.78 s for
its first snapshot. PackFS kept its HTTP service running. Each Kopia
command opened the repository. The earlier Windows comparison gave Kopia
the lead. These Linux results do not establish the same ranking on Windows
or on object storage.

Keep page grouping optional. It cut the Codex page count from 25 to 6
and had little effect on the memory-backed first upload. On the disk
image the grouped median was worse. The 100-file first upload also
regressed with the updated defaults on both filesystems.

[PackFS base](https://github.com/wolvever/packfs/commit/3468b62d29da08a10a565349c2e5ff9564450036)
is the previous main build. PackFS uses the updated defaults. Grouped uses
the same binary with `-group-pages`. Both builds used Go 1.27.0 and the disk
backend over loopback. The other tools were the Linux x86-64 releases of
[LayerFS 2.0.1](https://github.com/Ephemeral-AI-Lab/layerfs/releases/tag/v2.0.1)
and [Kopia 0.23.1](https://github.com/kopia/kopia/releases/tag/v0.23.1).

**Read the tables in milliseconds.** Each cell is the median across fresh
stores. For stat, read and unchanged operations, each store contributes
the median of three calls. Past reads the original README after the edit.
A dash means the test has no corresponding measurement. Each rotation
shifts the run order by one position.

#### Memory-backed ext4 control

The [75 trials](../bench/results/layerfs-memory.jsonl) used five rotations on
an ext4 loop device backed by RAM. This keeps the filesystem type fixed
and removes physical disk flush latency. The numbers apply to a warm local
source. They do not estimate durable cloud write latency.

| Input | Build | First | Unchanged | Edit | Stat | Read | Past | Diff | History | Checkout |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| base-go | PackFS base | 52.48 | 11.62 | 23.61 | 9.64 | 8.64 | 8.02 | 8.43 | 9.21 | 18.58 |
| base-go | PackFS | 57.56 | 11.63 | 20.44 | 8.73 | 7.67 | 7.87 | 8.99 | 6.86 | 19.70 |
| base-go | PackFS grouped | 39.20 | 8.48 | 23.01 | 7.18 | 7.30 | 6.79 | 8.01 | 8.11 | 15.39 |
| base-go | LayerFS | 71.75 | — | 66.75 | 15.37 | 14.25 | 15.57 | 14.22 | 10.64 | 24.76 |
| base-go | Kopia | 386.16 | 389.56 | — | — | — | — | — | — | 461.63 |
| toolworker | PackFS base | 530.79 | 61.90 | 30.41 | 14.10 | 9.80 | 9.92 | 21.52 | 10.40 | 423.87 |
| toolworker | PackFS | 526.50 | 35.41 | 29.07 | 9.47 | 10.35 | 8.04 | 15.25 | 11.08 | 349.08 |
| toolworker | PackFS grouped | 435.36 | 54.36 | 28.82 | 12.37 | 9.55 | 10.44 | 13.79 | 11.29 | 422.67 |
| toolworker | LayerFS | 874.92 | — | 113.95 | 35.75 | 38.62 | 44.09 | 25.12 | 18.85 | 750.51 |
| toolworker | Kopia | 1,291.79 | 735.03 | — | — | — | — | — | — | 2,017.97 |
| codex | PackFS base | 2,022.52 | 128.63 | 26.50 | 9.01 | 8.59 | 8.34 | 10.47 | 9.51 | 1,774.86 |
| codex | PackFS | 1,355.52 | 104.86 | 23.37 | 7.63 | 7.36 | 7.24 | 9.55 | 8.49 | 1,470.32 |
| codex | PackFS grouped | 1,347.73 | 107.36 | 25.85 | 7.63 | 7.90 | 9.01 | 13.16 | 10.89 | 1,252.30 |
| codex | LayerFS | 3,341.23 | — | 50.66 | 12.90 | 12.89 | 12.88 | 15.99 | 10.84 | 2,107.45 |
| codex | Kopia | 1,779.52 | 715.95 | — | — | — | — | — | — | 8,158.95 |

#### Disk-backed ext4

The [48 trials](../bench/results/layerfs.jsonl) used four rotations on WSL2.
The ext4 loop image sat on the Windows drive. The host also ran build and
test work during part of this series. Flush latency and scheduling varied.
On Codex, default PackFS first writes ranged from 5.54 to 42.04 s. Use
the medians as observations on this setup. A small difference here does
not establish a performance improvement.

| Input | Build | First | Unchanged | Edit | Stat | Read | Past | Diff | History | Checkout |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| base-go | PackFS base | 94.00 | 5.41 | 54.26 | 4.73 | 4.63 | 4.69 | 5.58 | 4.86 | 9.97 |
| base-go | PackFS | 101.02 | 7.77 | 60.07 | 7.43 | 6.93 | 5.94 | 6.21 | 6.32 | 12.73 |
| base-go | PackFS grouped | 122.61 | 8.44 | 61.11 | 6.79 | 7.27 | 5.39 | 7.95 | 5.63 | 14.71 |
| base-go | LayerFS | 224.58 | — | 107.87 | 10.50 | 11.22 | 10.82 | 10.29 | 8.20 | 20.32 |
| toolworker | PackFS base | 4,420.91 | 68.69 | 1,099.17 | 11.03 | 10.10 | 10.41 | 11.88 | 17.07 | 427.57 |
| toolworker | PackFS | 3,433.96 | 96.72 | 102.58 | 9.41 | 8.51 | 9.24 | 18.02 | 8.62 | 267.94 |
| toolworker | PackFS grouped | 1,027.68 | 17.52 | 72.60 | 5.71 | 4.95 | 5.87 | 7.10 | 5.51 | 114.05 |
| toolworker | LayerFS | 3,415.44 | — | 851.24 | 24.87 | 26.05 | 23.05 | 29.21 | 25.33 | 1,222.27 |
| codex | PackFS base | 6,998.23 | 170.73 | 107.53 | 10.00 | 10.10 | 11.71 | 12.63 | 9.04 | 1,726.74 |
| codex | PackFS | 6,712.66 | 132.13 | 88.61 | 10.50 | 7.45 | 6.97 | 10.41 | 7.47 | 1,618.25 |
| codex | PackFS grouped | 15,523.96 | 183.87 | 148.41 | 11.27 | 8.37 | 9.06 | 12.94 | 8.87 | 1,784.79 |
| codex | LayerFS | 14,146.69 | — | 113.29 | 10.49 | 10.90 | 11.43 | 11.84 | 9.21 | 1,552.52 |

#### Stored data and page count

| Tree | Files | PackFS MB | Grouped MB | LayerFS MB | PackFS page objects | Grouped page objects |
|---|---:|---:|---:|---:|---:|---:|
| base-go | 100 | 0.194 | 0.194 | 0.487 | 2 | 2 |
| toolworker | 1,061 | 7.147 | 7.147 | 6.357 | 4 | 2 |
| codex | 10,693 | 37.550 | 37.552 | 29.446 | 25 | 6 |

The table uses the memory-backed run after import and one edit. It counts
logical bytes in the PackFS store or the LayerFS home and store directory.
It excludes separate client caches, the input and the checkout. It includes
store metadata and any retained SQLite side files. MB uses 1,000,000 bytes.
Kopia restored the original snapshot and did not run the edit. The table
omits it. The page count covers both revisions. Fewer keys reduce page PUTs.
A range read can still request one page at a time. A later edit can keep a
whole object live through a single remaining range.

#### What changed

- [ZIP planning](../sdk/pack.go) handles up to 256 entries per batch,
  previously 64. The 4 MiB input limit and eight encoders still apply.
  On an initial upload the next batch can hash files while the current
  batch compresses them. The second read still checks the planned digest.
  Segments avoid copying a growing archive to a larger buffer. The
  32 MiB budget includes unused chunk capacity.
- [Transfers](../sdk/transfer.go) use a shared pool for ZIPs, files and
  multipart sections. Completed requests can record progress after a peer
  fails. The client rebuilds one uncached ZIP at a time.
- [Metadata](../internal/tree/pages.go) allows four concurrent writes before
  the view and conditional head update. Page grouping is optional. Upgrade
  [all readers and maintenance jobs](user-manual.md#grouped-metadata) first.
- [Cached sync](../sdk/index.go) reuses the OS stat layout. An exact match
  avoids rebuilding the remote map. A one-shot sync still walks the tree.
  Watch mode verifies the tree at startup and after event loss.

#### Go allocations

| Benchmark | Base ms | Updated ms | Base B/op | Updated B/op | Base allocs/op | Updated allocs/op |
|---|---:|---:|---:|---:|---:|---:|
| Encode 128 files | 2.15 | 1.95 | 458,166 | 499,570 | 1,229 | 1,210 |
| Upload 512 files | 20.74 | 27.29 | 6,201,968 | 6,567,652 | 23,950 | 24,412 |
| Sync 512 unchanged files | 4.71 | 5.36 | 1,050,534 | 955,860 | 7,225 | 7,214 |

[Raw Go samples](../bench/results/layerfs-alloc.jsonl) cover four samples
per build, ten iterations per sample. The run order was base, updated,
updated, base with two samples per invocation. These are Linux tmpfs
measurements with 12 logical CPUs. Allocated bytes count all allocations
during one operation. They do not measure peak memory. Some runs overlapped
other host work. Unchanged sync allocated 9.0% fewer bytes. The new first
upload allocated 5.9% more and took longer on 512 files. The larger ZIP
window needs more scratch memory. These comparisons include all changes
together and cannot assign timing differences to one change.

The separate [index scale test](../server/priority_test.go) also passed
on Windows with 200,000 files, 512 revisions and the in-memory test store.
Stat and a one-file diff each read three objects. A full listing still
read 411 objects and took 1.05 s. With a 64 MiB cache the next listing
read 411 objects again and took 1.04 s. This test used the default page
layout. It measures object requests without cloud latency.

#### Reproduce the comparison

1. Prepare the Git checkouts named `base-go`, `toolworker` and `codex`.
   Use [compare_projects.py](../bench/compare_projects.py) from the
   repository root with an empty scratch directory. The runner uses step
   zero. The JSONL files include commit and content hashes. It reads regular
   files only and skips one Codex symlink. It does not run project code.
2. Place the old and new Linux `packfs` and `packfsd` binaries in
   `$DATA/oldlinux` and `$DATA/newlinux`. Put the two other CLIs in
   `$DATA/layerfs` and `$DATA/kopia`. Use a private Linux directory on ext4
   for the working directory. LayerFS rejected the direct Windows mount
   and plain tmpfs for its local SQLite store.
3. Run the [comparison](../bench/compare_layerfs.py) on disk-backed ext4
   for the first series and on memory-backed ext4 for the second. Each CLI invocation
   includes startup. The timers exclude store setup, daemon startup,
   source verification and final content checks.

```sh
python3 bench/compare_projects.py --scratch "$DATA" --repos "$REPOS" --prepare \
  --projects base-go toolworker codex
python3 bench/compare_layerfs.py "$DATA" --runs 4
python3 bench/compare_layerfs.py "$DATA" --runs 5 --tools old new grouped layerfs kopia
PACKFS_INDEX_BENCH=1 go test -count=1 -v -run TestIndexScale ./server
go test -run '^$' -bench '^(BenchmarkDirectorySync|BenchmarkPack)$' \
  -benchmem -benchtime=10x -count=2 ./sdk ./server
```

PackFS uploads the source, checks for changes, replaces one README, then
downloads the current tree. LayerFS imports the project, forks a branch,
writes the same edit and exports that branch. The JSONL records the fork
separately. Both tools must read the original README from history, return
the edit in the diff and list both versions. Every checkout must match
the SHA-256 of each expected file. Kopia creates four snapshots on an
unchanged source and restores the same root. A repeated snapshot still
writes metadata. PackFS must reuse the revision and send zero payload bytes.

The [LayerFS workspace workflow](https://github.com/Ephemeral-AI-Lab/layerfs/tree/v2.0.1)
mounts a writable workspace. This test used its direct file and project
commands. It did not time mounts, branch publication, merges, or concurrent
agents. This series did not use S3 or BOS.

## Previous comparison

### Sync and allocations

On 2026-12-28, a cached sync of the unchanged Codex tree took **474 ms**
on the updated build, down from **728 ms**. A server without a cached view
now reads one object per unchanged sync. The SDK still checks the local
files. Kopia kept the lead on the first local upload.

Compare [3178873](https://github.com/wolvever/packfs/commit/3178873d066d5bfc9e3e0e662b9a2bfe3fd75ae1)
with [7941424](https://github.com/wolvever/packfs/commit/794142472e700da72d501fe64d0d271f44282eeb).
The [raw data](../bench/results/cloud-sync.jsonl) labels these builds
`ref` and `v5`. It includes the Git commits, SHA-256 tree IDs, run order,
individual times, Go allocation counts and cloud read counts.
The host ran Go 1.27.0 on Windows amd64 with 12 logical CPUs.

#### Local CLI comparison

| Codex, 10,693 files | Previous | Updated | Kopia 0.23.1 |
|---|---:|---:|---:|
| First write, median (s) | 3.421 | 3.508 | 2.501 |
| First write, range (s) | 3.208–4.198 | 2.526–5.871 | 2.232–2.875 |
| Unchanged, median (ms) | 728 | 474 | 1,219 |
| Store after the first write (decimal MB) | 37.39 | 37.39 | 112.69 |
| First writes / repeat runs | 7 / 21 | 7 / 21 | 3 / 9 |

The updated first write took 40.3% longer than Kopia and 2.5% longer
than the previous build. The ranges overlap. **No consistent first-write
speedup** appeared. Both PackFS builds sent the same 33,180,793 bytes.
The two ZIPs and one standalone file had identical SHA-256 values across
all 14 PackFS runs. Reusing the scan buffers reduced allocation pressure.
It did not remove the second file read for ZIP creation. A prototype
that deferred hashing until packing did not show a repeatable gain.
The shipped code still checks the planned digest when it packs each file.

Each tool started with an empty local store and cache. PackFS used a
loopback server. Kopia used a filesystem repository with default settings.
Before each first write, the runner read and checked all 110,627,645
source bytes. Source reads ranged from 2.5 to 42.7 s. No test reset the
OS cache. The timers include CLI startup and exclude setup and restore.
Trials 4–6 rotated all three entries. Trials 7–10 alternated the two
PackFS builds to check variance. Some later local runs overlapped a
small cloud comparison. Each first write had three immediate repeats
on the same tree. Each PackFS repeat kept the revision and sent zero
bytes. Each Kopia repeat created a snapshot with the same root object.
Every restore matched the expected paths and SHA-256 values.

#### Go allocation measurements

| Operation | Previous → updated ms | Previous → updated B/op | Previous → updated allocations/op |
|---|---:|---:|---:|
| Encode 128 ZIP entries | 10.84 → 10.46 | 1,382,396 → 107,502 | 1,485 → 1,214 |
| Upload 512 files to an empty root | 128.88 → 131.74 | 30,697,734 → 6,549,720 | 27,300 → 24,986 |
| Sync 512 unchanged files | 12.64 → 12.04 | 1,424,501 → 1,212,721 | 9,315 → 8,279 |

Each cell is the median of three samples per build. B/op measures total
allocated bytes. Peak process memory was not measured. The directory
tests include SDK, HTTP and server work in one process. They use
512 files of 2,304 bytes with stable timestamps. Each first write uses
a new remote root. The unchanged case reads the saved index and
checks the local tree each time.

- [ZIP encoding](../sdk/pack.go) reuses up to eight encoders across
  batches. It keeps scratch buffers up to 1 MiB and distributes work
  as readers finish. This cut allocated bytes by 92.2% in the ZIP test.
- [File hashing and planning](../sdk/sync.go) reuse a 32 KiB copy buffer
  and index the existing file records. The client bounds the encoded
  cache at 32 MiB. [Commit verification](../internal/tree/transfer.go)
  reads the ticket size plus one byte and checks the digest. The first
  upload allocated 78.7% fewer bytes across client and server.
- Directory reads can run in parallel. Each file still gets a direct
  metadata check. On this Windows host a directory entry kept the old
  size after a write through a hard link. Filter callbacks run in order.
  A cached push without filters, a prepared inventory or a base condition
  can run the scan during the server check. Unchanged sync allocated
  14.9% fewer bytes.

#### Real S3 and BOS

The first table measures the PackFS SDK. Each cell shows previous →
updated milliseconds. Each row used one fresh upload per build, then
five unchanged syncs with server caching off and five with a warm
32 MiB server cache. The client index was warm in both cases. The
repeat cells show medians. The two modes alternated after a warm-up.
The two servers used the same provider and root.

| Provider and input | First write | Unchanged, server cache off | Unchanged, warm server |
|---|---:|---:|---:|
| S3 us-west-2, base-go, 100 files | 4,143 → 4,160 | 523 → 260 | 267 → 253 |
| S3 us-west-2, toolworker, 1,061 files | 7,839 → 8,220 | 547 → 266 | 301 → 264 |
| BOS Beijing, base-go, 100 files | 1,070 → 1,551 | 113 → 57 | 58 → 50 |
| BOS Beijing, toolworker, 1,061 files | 3,575 → 3,236 | 162 → 50 | 117 → 54 |

[Changes](../internal/tree/diff.go) checks the current head receipt
before loading a view. With caching off, this reduced two reads to one
on every unchanged sync. With a warm cache both builds made one read.
All 80 measured repeats made zero writes. A new revision or an explicit
historical request still goes through the normal revision lookup.
Each first write sent one ZIP directly to storage, 127,719 bytes for
base-go and 6,556,383 for toolworker. The counters cover server storage
calls. They exclude direct client transfers, provider retries and cleanup.
A second server exported each revision for a full content check.

A separate **CLI** comparison used the same 100 base-go files on both
providers. Each row has one first write and three repeats per tool.

| Provider | PackFS first ms | Kopia first ms | PackFS unchanged median ms | Kopia repeat median ms |
|---|---:|---:|---:|---:|
| S3 us-west-2 | 4,238 | 11,070 | 384 | 5,423 |
| BOS Beijing | 1,135 | 3,709 | 198 | 1,825 |

PackFS used a local daemon with its normal 64 MiB cache and an isolated
test prefix. Kopia used its S3 backend, including the
[BOS S3 endpoint](https://intl.cloud.baidu.com/en/doc/BOS/s/xjwvyq9l4-intl-en).
The tests excluded repository creation, connection checks and full
restore verification. Kopia writes snapshot metadata and protects
backup contents. PackFS reconciles a live directory. The small cloud
sample measures those workflows and includes network latency. It cannot
predict large cloud uploads. Some tests ran during other host activity.

The runner removed all visible objects and checked all 12 prefixes
again, six per provider. BOS reported no pending multipart uploads and
had versioning off. The S3 identity could list current objects but
could not list multipart uploads or historical versions. The two
sampled S3 objects had no version ID. PackFS used single-part uploads
throughout these tests.

#### Repeat the checks

Use the [comparison runner](../bench/compare_projects.py) with the
[fixture setup](#reproduce-the-five-rounds). Supply the path to each
build and Kopia on PATH. The first command repeats unchanged operations
and verifies restored content. Run the same benchmark functions on
both builds, including the new directory benchmark on the reference.

```sh
python bench/compare_projects.py --scratch "$scratch" --repos "$repos" --projects codex --first-pairs 3 --repeat 3 --label sync-check
go test -p 1 -run '^$' -bench 'Benchmark(Pack|DirectorySync)$' -benchmem -benchtime 1200ms -count 3 ./sdk ./server
```

For the [cloud test](../server/cloud_test.go), set the
[provider variables](#bos-and-s3) and use an isolated test bucket.
Set `PACKFS_TEST_SYNC_DIR` to the extracted public source tree.
The fixture must contain only regular files up to 1 MiB and directories.
The test uploads the entire tree. Exclude credentials and private files.

```sh
PACKFS_TEST_STORE="$provider" PACKFS_TEST_SYNC_DIR="$source" go test -count=1 -v -timeout 15m -run '^TestCloud$' ./server
```

### First uploads and ZIP import

Compare [the previous implementation](https://github.com/wolvever/packfs/commit/0e65428758bf9093027f32fbb06417f3e7214db9) with
[the new implementation](https://github.com/wolvever/packfs/commit/984523baaf7a635f0c3f90f4b4fc7bc695a9b599).
The [measurements](../bench/results/upload-pipeline.jsonl) use Go 1.27.0
on Windows amd64 with 12 logical CPUs, disk storage and a loopback PackFS
server. The CLI tables include process startup. Repository creation, source preparation
and checking the restored files are outside the timer. No cloud service
was timed.

| Codex operation | Previous (s) | Updated (s) | Change in time | Kopia 0.23.1 (s) |
|---|---:|---:|---:|---:|
| First upload, new extraction per tool | 59.93 | 46.52 | −22.4% | 58.77 |
| First upload, read immediately before each trial | 5.071 | 2.760 | −45.6% | 2.019 |
| Import the same exported ZIP | 76.52 | 3.66 | −95.2% | — |
| No-change sync after upload | 0.488 | 0.537 | +10.1% | — |
| Three Git updates, median | 0.708 | 0.617 | −12.8% | — |

The first Codex revision contains 10,693 regular files (110,627,645 bytes).
Each run checked the restored paths and SHA-256 against the pinned tree.
Both versions sent **33,180,793 bytes** with identical SHA-256 for the two
ZIPs and the standalone file. The first PackFS store used 37.39 MB, versus
112.71 MB for Kopia with default file compression disabled. These tools
serve different purposes. See the [earlier investigation](#codex-first-upload-check)
for a Kopia compression control and the source preparation error in the
original 25× comparison.

The immediate-read row shows medians from three trials per PackFS build
(`repeat0`–`repeat5`). The previous build ran first in pairs one and three.
Times ranged from 4.91 to 5.33 s before and 2.53 to 3.07 s after.
Each upload was followed by three no-change syncs. New extraction,
ZIP import and both Kopia cells have one sample per build. The Git updates
used the three next first-parent changes and verified the final tree.
These small samples show the observed cost on this host. They cannot
establish a general speed ratio. The no-change command skips encoding
and ZIP verification. It did not benefit from the changes.

Source read times varied during the first series.
With a read before each trial, the earlier candidate took 2.66 s and the
reference 6.63 s (three trials each). Local Go checks overlapped part of
that series. Without a new read, a previously used tree took 83.28 s
with Kopia and 30.27 s with PackFS in separate trials. The runner now
records `sourceReadMs` and repeats the input read before every shared-tree
measurement. New extractions skip that read. No test resets the OS cache.

| Other first uploads after reading the source | Previous (ms) | Updated (ms) |
|---|---:|---:|
| base-go, 100 files | 231.21 | 212.28 |
| toolworker, 1,061 files | 827.43 | 566.72 |

Each smaller project ran twice per build, with the order reversed.
The no-change median fell from 141 to 122 ms for base-go and rose from
170 to 189 ms for toolworker.
The raw data uses `before` for the reference, `next` for the working
build, and `final` for the implementation linked above. Mixed runs used
both client/server combinations. Check `build` for the client and
`server` for the service. The mixed runs used the same tree without
a new read. Use them for interoperability checks.

| Focused Go benchmark | Previous (ms) | Updated (ms) | Previous B/op | Updated B/op |
|---|---:|---:|---:|---:|
| Encode 128 ZIP entries | 13.91 | 9.57 | 936,571 | 1,146,914 |
| Verify and index 2,048 entries | 25.40 | 10.59 | 3,439,967 | 3,814,565 |

The medians cover four samples per build. Run
`go test -p 1 -run NoSuchTest -bench Pack -benchtime 750ms -count 2 -benchmem ./sdk ./internal/tree`
twice per build in reverse order. The reference used a Go overlay for the
old implementation and its original pack benchmark, with the same new
verification benchmark on both builds. B/op counts allocated bytes per
operation. We did not measure peak resident memory.

- Ordered compression uses at most eight workers per batch. The batch
  holds up to 64 entries and 4 MiB of input. Parallel verification uses
  independent hashes and buffers. Both steps allocated more bytes but
  made fewer allocations per operation.
- ZIP import skips per-file extraction for entries up to 1 MiB. It staged
  one larger file on Codex. Both builds read the same 33,346,053-byte ZIP.
- An initial Windows scan can now use 16 readers. In the working build
  the fresh-tree runs took 48.19 s with automatic selection and 74.14 s
  with eight readers. These were single trials. Use `--scan-workers` to
  check other machines.
- The directory uploader still rechecks the planned digest. The
  [one-read experiment](#what-packfs-spent-time-on) used memory that grew
  with the input and lost that check.

### Earlier five-round comparison

The reference build comes from [the first performance merge](https://github.com/wolvever/packfs/commit/c08b04cc7e9c8ac749dd658ba1435d45a7e657b5).
The [candidate source](https://github.com/wolvever/packfs/commit/12a0a2a3599663d38f076c61161cb71db8e73b03) contains all five changes.
These tests ran on Windows amd64 with Go 1.27.0, 12 logical CPUs, 16 GB RAM,
a local disk and loopback HTTP. They measure local behavior. This round
does not measure S3, BOS, multi-host load or cloud billing.

[Raw results](../bench/results/five-rounds.jsonl) ·
[Pinned project trees](../bench/results/compare-fixtures.jsonl) ·
[Transfer runner](../bench/compare_projects.py) ·
[HTTP runner](../bench/compare_http.py)

| What changed | Measured result | Remaining cost |
|---|---|---|
| 10,000-row scan | 6.61 ms to 0.53 ms in the server | Encoding, transport and starting a CLI process are separate costs. |
| Repeated root sync | Two requests to one | CLI no-change time rose 22.8% on base-go. |
| Codex checkout | 48.68 s, close to JuiceFS at 48.34 s and rclone at 49.50 s | Creating 10,693 local files is still expensive. |
| File read over HTTP | 2.283 ms, compared with 2.785 ms for rclone WebDAV | Stat remained 0.044 ms slower. |
| Codex TAR history | 29.31 MB for five states, compared with 88.83 MB for restic | The full TAR still crosses the network on a one-byte edit. |

## Five optimization rounds

These are isolated Go benchmarks. Each cell uses the median of three runs
per build, with the execution order reversed on the second run. The baseline
uses the same benchmark functions with the production sources from the
reference commit. Both builds use the same Go toolchain. An allocation
metric counts bytes allocated during an operation, including memory the
runtime can reclaim. It does not measure peak memory.

| Round and operation | Before µs | After µs | Change | Bytes allocated per op | Allocations per op |
|---|---:|---:|---:|---:|---:|
| 1. Stat | 306.86 | 251.95 | -17.9% | 29,346 → 10,564 | 43 → 28 |
| 2. List 100 | 200.67 | 4.671 | -97.7% | 130,336 → 9,728 | 10 → 1 |
| 2. List 10,000 | 6,610.69 | 529.25 | -92.0% | 4,267,303 → 966,656 | 19 → 1 |
| 3. Unchanged sync | 1,783.61 | 840.39 | -52.9% | 33,715 → 16,473 | 372 → 185 |
| 4. Encode 128 files | 23,710.44 | 16,217.11 | -31.6% | 3,012,113 → 935,106 | 3,236 → 1,572 |
| 5. Reuse 12 MiB | 45,070.22 | 24,127.07 | -46.5% | 1,536 → 1,536 | 24 → 24 |

1. **Stat.** [Disk head reads](../internal/store/store.go) now use the
   original buffer and a single digest. The server shares decoded receipts
   and history blocks. It still reads the current head for each request.
   The test covers a warm view of 10,240 files and 32 head receipts.
2. **List.** [Page scans](../internal/tree/tree.go) search a cached ordered
   slice for the cursor, then copy only the requested rows. Edited pages
   drop the slice and use their private map. The first prototype allocated
   4.59 MB for 10,000 results. Sizing the result from the page count and
   requested limit reduced that to 0.97 MB. The cache charges for both
   indexes. The benchmark excludes JSON encoding and network transfer.
3. **Sync.** [The SDK](../sdk/sync.go) infers directory type from descendants
   and the root contract. An unchanged root now takes one request, down
   from two. An empty non-root listing still requires a stat. The benchmark
   uses one prepared local file to isolate HTTP reconciliation.
4. **Upload and download.** [The ZIP encoder](../sdk/sync.go) reuses input
   and compression buffers. Its 32 MiB payload budget counts encoded bytes.
   The test encodes 128 files of 6,656 bytes each, with identical content
   and distinct names. [Checkout](../sdk/pull.go) also reuses 32 KiB copy
   buffers. The encoder measurement covers only the write path.
5. **Repeated blobs.** [The chunker](../internal/tree/blocks.go) appends
   spans and skips work that cannot affect the first eligible boundary.
   A test checks the previous algorithm with six input sizes, including
   one-byte writes. The benchmark hashes 12 MiB of repeating data with
   existing chunks. It excludes compression, disk writes and network time.

The gains have different scopes. Rounds 1, 2 and 5 help handwritten clients
automatically. The SDK and CLI provide the request reduction, local packing
and checkout improvements. No wire or storage format changed in these rounds.

### What the other implementations do

| Source reviewed | Implication for PackFS |
|---|---|
| [rclone local backend](https://github.com/rclone/rclone/blob/v1.68.2/backend/local/local.go) and [copy path](https://github.com/rclone/rclone/blob/v1.68.2/fs/operations/copy.go) | A local mirror can open the selected file directly. PackFS checks revision retention and retrieves a range. Keep the head check and reduce duplicate work around it. |
| [JuiceFS sync](https://github.com/juicedata/juicefs/blob/v1.4.2/pkg/sync/sync.go#L437) | Reuse scratch buffers on repeated copies. A pool saves allocations but does not set a process memory limit. |
| [restic file saver](https://github.com/restic/restic/blob/v0.20.0/internal/archiver/file_saver.go#L221) and [restore planner](https://github.com/restic/restic/blob/v0.20.0/internal/restorer/filerestorer.go#L146) | Keep chunk state per worker and group reads by pack. PackFS currently reuses chunks from one path's preceding revision. Cross-path reuse remains a gap. |
| [Kopia content manager](https://github.com/kopia/kopia/blob/v0.23.1/repo/content/content_manager.go#L257) | Compress before publishing shared pack state. PackFS can keep the encoded bytes from its planning pass even when the input exceeds the cache budget. |

## Warm HTTP requests

| Warm HTTP | Before p50 | p95 | PackFS p50 | p95 | rclone WebDAV p50 | p95 | PackFS p50 change |
|---|---:|---:|---:|---:|---:|---:|---:|
| stat | 2.357 | 3.129 | 2.295 | 2.992 | 2.251 | 2.843 | -2.6% |
| read | 2.298 | 3.071 | 2.283 | 2.966 | 2.785 | 3.617 | -0.7% |

All values are milliseconds. The [Python client](../bench/compare_http.py)
uploads a real skill-cli tree over HTTP. It submits an ordinary upload plan
and PUTs, then commits. It requests the same README over persistent
connections, rotates endpoint order, warms each path five times and records
101 responses per operation per server. It verifies each read and checks
stat size or digest. No client-side response cache or conditional GET is
involved. p95 is sample 96 in sorted order.

PackFS stat was 0.044 ms slower than WebDAV at the median. Read was
0.502 ms faster. The small before/after HTTP differences are too small to
predict a general speedup. The Go stat benchmark excludes HTTP overhead.
PackFS returns a digest and a revision. WebDAV uses a depth-zero PROPFIND.

## All operations on base-go

The tip has 50 regular files. Timings are milliseconds. A minus sign means
lower cost. A dash means there is no successful equivalent measurement.
The PackFS columns use the median of three independent runs per build,
including the final four runs in baseline, candidate, candidate, baseline
order. For each run, unchanged sync uses three samples, history uses two
Git changes and HTTP uses 15 samples. Most other operations have one
sample per run. Each peer used one full run. The HTTP results above give
a closer comparison than separate CLI invocations.

| Operation | Before | PackFS | Change | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| init | 280.34 | 286.83 | +2.3% | 737.98 | 255.66 | 6,424.23 | 3,439.58 |
| first | 875.74 | 642.77 | -26.6% | 1,371.90 | 1,211.14 | 4,611.77 | 3,383.49 |
| noop | 181.47 | 222.92 | +22.8% | 601.06 | 872.80 | 1,968.13 | 1,608.24 |
| history | 418.94 | 391.25 | -6.6% | 624.52 | 1,705.67 | 3,699.89 | 3,034.58 |
| download | 241.00 | 237.68 | -1.4% | 522.05 | 1,015.20 | 8,804.21 | 3,009.28 |
| one-byte | 297.35 | 262.83 | -11.6% | 394.36 | 536.13 | 1,922.41 | 1,307.39 |
| edited | 259.03 | 302.01 | +16.6% | 419.15 | 464.90 | 6,071.28 | 1,910.42 |
| historical | 304.54 | 499.92 | +64.2% | — | — | 4,479.88 | 1,946.03 |
| store bytes | 300,421 | 300,421 | +0.0% | 144,240 | 4,469,180 | 218,247 | 485,956 |
| http-stat | 3.645 | 3.232 | -11.3% | 1.934 | 4.954 | — | — |
| http-read | 3.615 | 3.255 | -10.0% | 2.371 | 7.598 | — | — |
| list | 221.62 | 200.87 | -9.4% | 463.39 | 643.74 | 1,696.70 | 814.93 |
| stat | 212.85 | 176.12 | -17.3% | 437.80 | 5.874 | — | — |
| single-read | 203.99 | 198.90 | -2.5% | 399.68 | 6.019 | 1,276.26 | 778.36 |
| single-write | 256.41 | 225.94 | -11.9% | 508.18 | 47.48 | — | — |
| single-download | 172.48 | 182.83 | +6.0% | 457.88 | — | — | — |
| mkdir | 241.38 | 217.32 | -10.0% | 448.14 | 6.669 | — | — |
| touch | 194.63 | 206.21 | +5.9% | 510.62 | 8.363 | — | — |
| copy | 190.78 | 196.54 | +3.0% | 457.96 | 38.14 | — | — |
| move | 187.04 | 190.15 | +1.7% | 468.29 | 8.477 | — | — |
| remove | 170.75 | 193.56 | +13.4% | 425.39 | 12.82 | — | — |
| clear | 178.23 | 203.56 | +14.2% | 444.26 | 4.521 | — | — |
| rmdir | 183.54 | 229.18 | +24.9% | 367.80 | 28.52 | — | — |
| dry-run | 184.59 | 186.83 | +1.2% | 610.85 | 366.65 | 1,018.30 | — |
| pull | 195.09 | 222.81 | +14.2% | 491.63 | 549.42 | — | — |
| history-list | 194.53 | 181.34 | -6.8% | — | — | 1,123.73 | 612.82 |
| diff | 181.86 | 172.75 | -5.0% | — | — | 1,174.36 | 650.45 |
| verify | 196.21 | 233.04 | +18.8% | 581.62 | 862.57 | 4,896.67 | 2,247.52 |
| revision-get | 196.73 | 198.09 | +0.7% | — | — | — | — |
| archive | 194.85 | 217.78 | +11.8% | — | — | — | — |
| export | 173.22 | 195.97 | +13.1% | — | — | — | — |
| archive-fetch | 182.83 | 195.16 | +6.7% | — | — | — | — |
| import | 342.53 | 496.69 | +45.0% | — | — | — | — |
| import-check | 146.53 | 186.62 | +27.4% | — | — | — | — |
| remove-tree | 167.44 | 183.50 | +9.6% | — | — | — | — |
| restore | 175.23 | 196.92 | +12.4% | — | — | — | — |
| archive-refs | 122.95 | 176.54 | +43.6% | — | — | — | — |
| compact | 138.71 | 171.90 | +23.9% | — | — | — | — |
| gc | 155.33 | 193.46 | +24.6% | — | 849.53 | — | — |
| restore-check | 154.55 | 186.67 | +20.8% | — | — | — | — |
| metadata-dump | — | — | — | — | 1,045.53 | — | — |
| prune-plan | — | — | — | — | — | 2,817.75 | — |

CLI timers include the Windows command wrapper and process startup.
The separate help command took 131.15 ms before and 164.61 ms after across 14
observations per build. We do not subtract it from any timer. The final
median changes for list, stat and single-read were -9.4%,
-17.3% and -2.5%. One command can open a
process and connections just to read a few bytes. Prefer the persistent
SDK or HTTP client for repeated reads.

The larger CLI regressions include a historical restore at +64.2% and
import at +45.0%. The three historical restores ranged from 249 to 514 ms
before and 222 to 521 ms after. The observed ranges overlap. The startup
control also rose by 33.46 ms. These results do not establish a single
cause. The improvement in the prepared sync benchmark did not translate
to a faster no-change CLI command on this small tree.

JuiceFS uses WebDAV for the individual metadata and file operations.
PackFS and rclone use their CLIs for those rows. The verify and GC actions
cover different checks. See [operation definitions](#metadata-file-operations-and-history).
A mirror stores the current state. PackFS stores revisions. restic and
Kopia store encrypted backups. Store bytes count logical files, including
backend metadata and excluding client caches, allocated blocks and
temporary staging.

## Codex directory and archive

The directory has 10,693 regular files. The runner applied three Git
changes, then restored the tip into a fresh directory. It compared paths
and SHA-256 with the input outside the timer. The directory test ends
at the tip and retains four states for tools that keep history. The five
products ran in sequence. Other local work, including Go tests during the
restic trial, can affect the timings.

| Operation | PackFS | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|
| first | 55,683.88 | 51,765.56 | 96,250.17 | 11,080.02 | 2,207.95 |
| noop | 498.63 | 2,361.88 | 3,601.85 | 5,999.72 | 1,054.28 |
| history | 689.99 | 2,142.05 | 4,749.21 | 5,911.97 | 1,208.49 |
| download | 48,680.75 | 49,504.10 | 48,343.65 | 77,758.67 | 67,200.94 |
| store bytes | 39,933,336 | 110,654,456 | 117,883,676 | 29,954,136 | 114,487,735 |

The directory history stored 39.93 MB with PackFS and 29.95 MB with
restic. PackFS took 55.68 s on the initial upload. Kopia took 2.21 s.
The tools read the source under different conditions. See the
[controlled first uploads](#codex-first-upload-check) before using this ratio.
For Git changes the median was 0.69 s for PackFS and 1.21 s for
Kopia. The difference is specific to these three updates.

PackFS restored Codex in 48.68 s. rclone took 49.50 s. This single run cannot
establish a consistent lead. The previous PackFS timings ranged from
56.97 s to 159.62 s across three trials. No claim about cross-machine
performance follows from these results.

The TAR case uses one real Git archive per state, followed by a controlled
one-byte edit. It covers five states. The user supplies a new full TAR
on each change. The runner also restores the edited state and the first
state where the product stores history.

| Operation | Before | PackFS | Change | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| first | 4,054.24 | 3,154.71 | -22.2% | 877.11 | 1,761.44 | 3,737.74 | 3,959.27 |
| noop | 127.92 | 116.20 | -9.2% | 773.38 | 1,544.00 | 1,946.33 | 1,372.86 |
| history | 1,997.29 | 1,797.92 | -10.0% | 1,175.40 | 2,509.90 | 2,398.74 | 3,954.32 |
| download | 1,353.94 | 1,519.40 | +12.2% | 830.59 | 1,475.87 | 1,938.83 | 4,622.81 |
| one-byte | 1,924.69 | 1,669.90 | -13.2% | 1,060.16 | 2,829.18 | 1,959.27 | 2,048.00 |
| edited | 1,435.47 | 1,572.46 | +9.5% | 744.64 | 1,293.02 | 1,885.36 | 2,583.73 |
| historical | 1,616.82 | 1,580.89 | -2.2% | — | — | 1,993.26 | 6,680.97 |
| store bytes | 29,313,641 | 29,313,638 | -0.0% | 119,695,360 | 120,852,932 | 88,826,723 | 480,970,171 |

First TAR write time fell 22.2%, Git updates fell 10.0% and a one-byte
edit fell 13.2% in the serial comparison. Tip download rose 12.2%.
The disk store stayed near 29.31 MB. restic used 88.83 MB. The new chunk
loop preserves the existing split points and compressed representation.
The three-byte footprint difference is immaterial. PackFS sent 359,055,360
bytes for the three TAR changes and 424,781 for the corresponding source
edits. Upload the directory when edits are frequent. The one-byte TAR
change still sends 119,695,360 bytes. A future client-side chunk protocol
would need separate authorization, retention and direct-download tests.

### Codex first-upload check

This investigation used the original implementation. See the
[updated comparison](#first-uploads-and-zip-import) for the changes that followed.

The original **25.22×** ratio compares different source conditions. In
`codex5`, PackFS read a newly extracted tree first. In `--scale` mode the
runner moved the previous tool's last tree and read every file to hash it
before the next tool started. It rewrote only the paths needed for step
zero. Kopia ran last. Each tool had a new destination. The source read
history differed. There was one first write per tool and only the final
restore was checked. The `tree` field came from the input. Kopia 0.23.1
reported `rootEntry.summ.files`, which the old parser missed.

[First-upload samples](../bench/results/first-upload.jsonl) use
[PackFS 0e65428](https://github.com/wolvever/packfs/tree/0e65428758bf9093027f32fbb06417f3e7214db9)
and Kopia 0.23.1 on the same Windows host. Each sample starts with empty
history and a new client cache. The timer includes CLI startup through
command exit. It excludes source preparation, repository setup, server
startup and verification. PackFS uses the loopback server and a disk
store. Kopia writes an encrypted local repository. Neither run uses
cloud storage.

Each full-tree first revision restored all 10,693 regular files and 110,627,645
bytes from [Codex 8b95df2](https://github.com/openai/codex/tree/8b95df2a1ec2f92e463d9030e131e6b5ca04f8a2).
The checks compared file paths and SHA-256 after ZIP export or restore.
They excluded one non-regular entry, empty directories, permissions and
timestamps. Kopia reads files in a trusted local client. PackFS also
checks input from untrusted HTTP clients.

| Source condition | PackFS (s) | Kopia (s) | PackFS time / Kopia time |
|---|---:|---:|---:|
| New extraction per tool, PackFS first | 60.14 | 50.18 | 1.20× |
| New extraction per tool, Kopia first | 56.60 | 48.98 | 1.16× |
| Shared tree read once before all trials, median | 5.52 | 2.31 | 2.39× |
| Same shared tree, Kopia with eight readers and fast Deflate | 5.52 | 2.65 | 2.08× |

Across the two fresh pairs the average was 58.37 s for PackFS and 49.58 s
for Kopia (1.18×). These are two observations per product.
The shared-tree defaults ranged from 5.41 to 10.72 s for PackFS (four
runs) and 2.13 to 3.68 s for Kopia (three runs). The last row reuses
the PackFS default. Mixing the first fresh PackFS result with the
shared-tree Kopia median gives **26.07×**. That reproduces the scale of the
old gap. The original run had no stage timings. Background load varied.
No test flushed the OS cache or isolated individual Windows services.

For a separate PackFS trace I extracted the tree once and uploaded it
twice to different empty stores. Time fell from 54.07 to 4.79 s.
The inspection workers went from 49.705 to 0.473 s. Walking the paths
took 0.223 and 0.201 s, and ZIP assembly took 2.553 and 2.610 s. The
`hash` timer includes stat, open, read, SHA-256 and close. Treating
the entire 49.705 s as hash computation would misidentify the problem.

To separate those costs, I selected every fifth sorted path (2,139
files) and measured each worker. On four new extractions, `os.Open`
accounted for 98.7–99.3% of the total time in measured worker calls.
Calls to SHA-256's `Write` took at most 0.05%. Worker times overlap and
cannot be added to wall time. The first eight-reader scan took 9.00 s.
Scanning those paths again for a new destination took 0.115 s.

The test used 8, 16, 16 and 8 workers on separate extractions. The
median scan times were 7.88 s at eight and 6.30 s at sixteen. The
reference SDK capped readers at eight and extracted ZIPs to a temporary
directory. These results led to the full-tree reader and import tests above.

[Kopia's uploader](https://github.com/kopia/kopia/blob/v0.23.1/snapshot/upload/upload.go#L237-L279)
streams a small file into its object writer. The
[reader limit](https://github.com/kopia/kopia/blob/v0.23.1/snapshot/upload/upload.go#L769-L782)
defaults to the CPU count here (12). One run with `--parallel=1` took
5.55 s. Its default policy disabled file compression and compressed
metadata. Median first-store size was 112.69 MB for Kopia and 37.39 MB
for PackFS. Kopia with `deflate-best-speed` from 256 bytes and eight
readers used 31.71 MB in three runs. This changes two settings. The
formats and Deflate implementations still differ. Exact whole-file
duplicates account for only 71,545 input bytes.

#### What PackFS spent time on

Three shared-tree runs used temporary timers in the SDK and server.
Medians in the table come from the `breakdown` samples. Substeps overlap
their parent rows. Each median is independent.

| Step | Seconds | Work |
|---|---:|---|
| [Inspect](../sdk/sync.go) | 0.865 | Walk, stat and hash with eight file readers. |
| [Build two ZIPs](../sdk/sync.go) | 2.947 | One worker reads files again in order. File access took 1.661 s, digest and CRC checks 0.121 s, and Deflate 1.048 s. |
| Begin and transfer | 0.369 | One standalone blob and two ZIPs, 33,180,793 payload bytes. |
| [Commit](../internal/tree/transfer.go) | 1.081 | Entry verification and insertion 0.834 s, [24 pages, view and head](../internal/tree/tree.go) 0.173 s. |
| CLI wall time | 5.462 | Includes startup, request overhead and writing the client index. |

The ZIPs contain 5,353 and 5,339 entries. They total 31,405,924 bytes
and fit the 32 MiB buffer. No sample rebuilt an evicted ZIP. The client
opens small files twice to detect changed input. The server checks
untrusted archives, inflates entries and builds the file index.

**Early prototype.** A temporary Go build used eight workers on
batches of up to 64 files. Each worker reopened, checked and compressed
its entries. A single ZIP writer consumed results in path order. All
three payload hashes matched the serial build. Across three runs the
median ZIP time fell from 2.947 to 0.944 s (68%) and wall time fell
from 5.462 to 3.655 s (33%). A second probe kept the
small files from inspection in RAM. Its two runs took 3.40 and 3.62 s.
It used memory proportional to input size and omitted the second check
for changed source files. The updated SDK bounds queued bytes and
retains the second check. The prototype speedups apply to a previously
read tree.

Use a prepared Codex fixture and a new label for each run. The paired
mode alternates tool order, checks empty history, verifies the first
restore and records logical store bytes. The updated shared-tree mode
reads every input immediately before each timer starts. These commands test stock
binaries. Add `--kopia-deflate` for the compression comparison.

```sh
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --projects codex --first-pairs 2 --fresh-source --label first-fresh
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --projects codex --first-pairs 3 --label first-shared
```

## Other source trees

| Tree | Tool | First | No change | Git change | Download | 1-byte edit | Edited tree | First tree | Store bytes |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| durabletask-python | PackFS | 3,364.43 | 308.48 | — | 2,914.73 | 461.31 | 1,432.86 | 1,057.96 | 2,158,088 |
| durabletask-python | rclone | 2,941.23 | 547.26 | — | 1,707.02 | 514.37 | 1,712.69 | — | 4,729,032 |
| durabletask-python | JuiceFS | 4,693.75 | 408.36 | — | 1,304.28 | 402.97 | 1,317.14 | — | 9,181,092 |
| durabletask-python | restic | 5,352.59 | 1,157.04 | — | 5,037.20 | 2,206.76 | 5,043.78 | 2,837.20 | 1,772,338 |
| durabletask-python | Kopia | 2,026.40 | 782.98 | — | 3,066.38 | 835.65 | 1,816.42 | 2,007.37 | 4,865,905 |
| skill-cli | PackFS | 3,825.06 | 381.00 | 515.10 | 5,056.66 | 826.38 | 7,405.60 | 2,140.77 | 3,719,693 |
| skill-cli | rclone | 21,091.58 | 1,648.64 | 1,074.95 | 5,166.14 | 839.47 | 5,927.43 | — | 4,875,730 |
| skill-cli | JuiceFS | 31,156.48 | 1,717.94 | 1,678.76 | 5,577.02 | 1,208.57 | 32,131.63 | — | 9,315,406 |
| skill-cli | restic | 15,196.08 | 1,488.44 | 2,019.13 | 18,655.12 | 1,664.30 | 7,519.80 | 3,997.11 | 1,626,552 |
| skill-cli | Kopia | 2,988.74 | 652.14 | 939.02 | 2,631.93 | 779.13 | 1,452.17 | 1,215.60 | 5,308,974 |
| toolworker | PackFS | 6,319.23 | 257.78 | 384.39 | 3,202.54 | 312.06 | 1,829.15 | 1,794.45 | 8,082,142 |
| toolworker | rclone | 7,671.34 | 673.90 | 755.70 | 3,142.08 | 555.20 | 5,071.59 | — | 21,479,499 |
| toolworker | JuiceFS | 62,232.94 | 1,875.64 | 1,671.49 | 16,529.57 | 1,938.75 | 7,430.80 | — | 26,099,639 |
| toolworker | restic | 24,575.45 | 937.10 | 1,125.44 | 4,693.91 | 1,475.00 | 6,072.10 | 4,867.59 | 6,306,969 |
| toolworker | Kopia | 4,771.81 | 750.28 | 794.77 | 5,827.97 | 606.02 | 1,909.96 | 1,963.07 | 22,511,237 |

These trials used the pinned inputs with the same transfer semantics.
They overlapped other local work. Treat them as functional and capacity
checks. The timings are sensitive to host load. The Python checkout
had one available revision. The first-tree column restores the original
state where available. restic used less space on each of these directories.
The TAR storage result does not generalize to all file sets.

### Watch on skill-cli

| Operation | Time in ms |
|---|---:|
| watch-init | 289.87 |
| watch-edit | 471.31 |
| watch-delete | 373.94 |
| cli-edit | 387.40 |
| live-export | 258.81 |

Five edits per path include polling for the new content. Watch used a
100 ms batch interval. A fresh CLI sync was faster in this sample.
Use watch for continuous changes. It does not guarantee lower single-edit
latency. The final ZIP matched the edited input.

## Reproduce the five rounds

The [JSON Lines file](../bench/results/five-rounds.jsonl) has 1,804
observations. It includes 109 verified checkouts and
86,835 regular-file checks across repeats.
The runner reads Git archives as data. It does not execute the projects.
It skips non-regular entries, including one entry in the Codex directory.
The timer excludes independent checksum validation. The five tools passed
tip verification on all five trees and the TAR case. The tests do not
compare permissions, ownership, empty directories or link identity.

Use the [fixture instructions](#repeat-the-project-comparison). Keep
the same pinned commits and build both executable pairs. `OLD` is the
directory with both PackFS executables from the reference commit. `NEW`
contains the candidate pair. Use fresh store directories on one disk.
All service listeners in this comparison used loopback. The peers were
rclone 1.68.2, JuiceFS 1.4.2, restic 0.20.0 and Kopia 0.23.1.

```sh
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --prepare
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --label base --extra --projects base-go
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --label trees --projects skill-cli durabletask-python toolworker codex-tar
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --label scale --scale --projects codex
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --label watch --live --projects skill-cli
python bench/compare_http.py --scratch "$SCRATCH" --old "$OLD" --new "$NEW"
go test ./internal/tree ./sdk -run '^$' -bench 'Benchmark' -benchtime 450ms -count 3 -benchmem
go test ./server -run '^$' -bench BenchmarkRootSync -benchtime 450ms -count 3 -benchmem
```

The HTTP runner writes `http.jsonl`. For another run, move this file first.
To repeat just PackFS, use `--tools packfs` and a new label. On Windows
the test host passed `--fastsh` and the wrapper executable to both scripts.
For an isolated comparison, use the same benchmark functions in both
builds. The test used a Go build overlay to substitute the seven production
files from the reference build and kept identical benchmark inputs. The
baseline omitted the new cache-specific unit test. A later arithmetic
rewrite of the slice bound avoids integer overflow without changing
any tested limit.

| Raw run | Meaning |
|---|---|
| `prototype` | Early development timings. The first scan cache trial is r2. Its adjusted allocation is r2cap. These trials overlapped other work. |
| `isolated` | Three runs of each focused test per build, with per-operation time, bytes and allocation counts. |
| `http` | Separate, paired raw HTTP runs. Includes a plain HTTP upload with no PackFS SDK. |
| `allbase`, `alltar`, `alltrees` | Initial matrix with the reference build and all four peers. |
| `finalbase`, `finaltar`, `finaltrees` | Candidate repeats during other disk activity. Only `finaltrees` supplies table values. |
| `oldserial`, `newserial`, `old1`, `new1`, `new2`, `old2` | Serial base-go samples. The first pair also had separate TAR trials between runs. |
| `startup` | Seven CLI help launches before each of the four alternating trials. |
| `oldarchive`, `newarchive` | Serial PackFS TAR trials. The other columns use `alltar`. |
| `codex5` | New large-tree comparison across all tools. |
| `finalwatch` | Watch behavior, explicit sync control and ZIP check. |

## Previous transfer and storage tests

Local Windows runs on 2026-12-27. Smaller values are better.
The [original observations](../bench/results/optimization.jsonl) and [earlier peer runs](../bench/results/compare-operations.jsonl)
use the same [pinned Git trees](../bench/results/compare-fixtures.jsonl).
These earlier runs used loopback HTTP and a disk backend. Earlier BOS and S3
results below refer to older builds.

| Operation | Before | Latest | Comparison | Work reduced |
|---|---:|---:|---|---|
| HTTP stat, skill-cli | 7.049 ms | 4.929 ms | WebDAV 4.051 ms | Reuse decoded pages and view metadata. Encode stat once. |
| HTTP read, skill-cli | 7.860 ms | 4.514 ms | WebDAV 4.778 ms | Reuse verified small files. |
| Native read of a packed file | 2 HTTP requests | 1 HTTP request | Plain GET also uses one | Negotiate a direct transfer and fall back to bytes in the same response. |
| Checkout, 1,065 files | 36.96 s | 2.34 s | rclone 15.34 s | Write verified files in parallel and publish a new directory once. |
| Checkout, 10,693 files | timeout at 900 s | 56.97 s | rclone 47.54 s | Publish a verified checkout in one rename. |
| Five Codex TAR states | 598.42 MB | 29.31 MB | restic 89.03 MB | Compress new chunks and reuse old chunks on disk. |
| Changed Git TARs sent to PackFS | 359.06 MB | 359.06 MB | Directory inputs sent 0.42 MB | No reduction in client bytes for these TARs. |

Each row compares a complete path. Several changes shipped together in the
test build. A lower time in a single run cannot establish the contribution
of one change. Host load varied. The paired HTTP trial rotates server order.
The CLI trials ran separately and include process startup. A timeout has no
success time. MB means 1,000,000 bytes. MiB means 1,048,576 bytes.

## HTTP stat and read

[The HTTP client](../bench/compare_http.py) uses Python requests. It uploads
the skill-cli tree with a normal ticket, PUTs and commit. It then requests
`README.md` over persistent connections. No PackFS SDK, response cache,
conditional request or signed URL is involved. Each run has five warmups
and 101 observations per operation per server. The clock includes the body.
Validation compares file hashes, PackFS stat digests and WebDAV sizes.
The table gives milliseconds. p95 is observation 96 after sorting.

| Operation / run | Before p50 | p95 | Latest p50 | p95 | WebDAV p50 | p95 | p50 change |
|---|---:|---:|---:|---:|---:|---:|---:|
| stat A | 4.794 | 14.761 | 2.671 | 10.397 | 2.536 | 12.119 | -44.3% |
| stat B | 6.302 | 19.832 | 3.913 | 10.421 | 3.721 | 12.292 | -37.9% |
| **stat C** | 7.049 | 13.764 | 4.929 | 8.932 | 4.051 | 9.449 | -30.1% |
| read A | 5.356 | 29.180 | 2.740 | 8.609 | 3.484 | 13.278 | -48.8% |
| read B | 7.346 | 18.687 | 3.683 | 9.164 | 4.423 | 12.040 | -49.9% |
| **read C** | 7.860 | 15.915 | 4.514 | 7.798 | 4.778 | 9.302 | -42.6% |

A uses decoded page and verified byte caches. B adds decoded head and view
reuse. C also reuses the serialized stat response bytes to compute the ETag.
Each run includes the original binary and rclone 1.68.2. Relative to WebDAV,
the final median for stat was +21.7% and for read it was
-5.5%. A WebDAV depth-zero PROPFIND returns different metadata.
All three trials showed a slower median stat and a faster median read.
In C the PackFS p95 was lower for both operations. PackFS reads the current
head on every request. On Windows a short file lock protects replacement.
Removing it caused a concurrent write failure. These measurements do not
support caching a mutable head across requests without validation.

[Server behavior](design.md#http-contract) applies to any authorized client.
A matching `If-None-Match` can skip the body after the server checks
retention and path existence. [The native test](../server/optimized_test.go)
checks one request for a packed file and verifies a second node's change.
A signed cloud download still uses a separate request to the provider.

## Directory checkout

All operation tables use milliseconds except the byte counts. Change is
`(latest / before − 1) × 100%`. A dash means there is no matching successful
measurement. `history` is the median of the Git changes. `noop` is the median
of three unchanged runs. `download` restores the tip to a fresh path.
`edited` restores the one-byte edit and `historical` restores the initial tree.

### Toolworker, 1,065 files

| Operation | PackFS before | PackFS latest | Change | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| first | 9,082.6 | 10,235.7 | +12.7% | 9,644.5 | 18,439.8 | 26,023.9 | 11,409.9 |
| noop | 289.1 | 383.3 | +32.6% | 796.3 | 1,094.4 | 1,802.9 | 1,373.3 |
| history | 545.1 | 588.9 | +8.0% | 1,223.9 | 1,180.9 | 1,841.0 | 1,361.6 |
| download | 36,955.4 | 2,343.3 | -93.7% | 15,337.3 | 4,025.2 | 6,642.4 | 9,865.8 |
| one-byte | 450.3 | 291.7 | -35.2% | 1,069.2 | 1,582.6 | 1,849.7 | 990.2 |
| edited | 30,266.5 | 1,215.0 | -96.0% | 14,261.3 | 2,576.1 | 7,688.2 | 5,418.6 |
| historical | 28,376.0 | 1,797.9 | -93.7% | — | — | 8,239.0 | 6,283.3 |
| store bytes | 8,082,141 | 8,082,143 | +0.0% | 21,479,499 | 26,083,159 | 6,306,508 | 22,511,071 |

The [SDK](../sdk/pull.go) creates directories first. Four workers by default
write independent ZIP entries. A new destination needs one publication rename.
An existing destination still uses a verified temporary file per replacement.
Selection ZIPs up to 8 MiB stay in memory. Larger responses spill to disk.
The first optimized tip checkout took 14.96 s.
The repeat took 2.34 s. Both verified all files.
The difference shows why a single CLI time is a poor throughput estimate.

### Codex, 10,693 files

| Operation | PackFS before | PackFS latest | Change | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| first | 99,829.6 | 96,903.5 | -2.9% | 53,124.8 | 158,428 | 253,328 | 2,456.8 |
| noop | 1,985.6 | 1,612.4 | -18.8% | 2,405.3 | 3,494.0 | 3,794.2 | 924.9 |
| history | 3,539.2 | 1,584.9 | -55.2% | 2,221.4 | 3,516.4 | 4,479.7 | 930.3 |
| download | timeout | **56,970.0** | — | 47,543.6 | 50,933.9 | 76,590.6 | 65,909.5 |
| store bytes | — | 39,933,336 | — | 110,654,456 | 117,867,268 | 29,951,311 | 114,480,828 |

The old binary exceeded the 900 s deadline. An earlier successful run took
284.08 s. The first two optimized runs took 82.47 s and 159.62 s. A third
trial tested the effect of reusing a parent directory handle for up to
16 consecutive files. This saves path traversal on Windows.

| Third trial | Time | Files verified |
|---|---:|---:|
| Experiment, shared directory handles | 59.51 s | 10,693 |
| Retained SDK, open each nested path | 56.97 s | 10,693 |
| rclone copy, local mirror | 47.54 s | 10,693 |

The experiment ran first. The retained SDK read the same revision from
the same server into another empty directory. The experiment took
4.5% longer. The second client had a warm server. A single pair
cannot separate that effect from host load. The experiment showed no gain,
so the SDK keeps the simpler implementation. rclone ran afterward on its
own mirror. Every checkout matched the same path and SHA-256 map.
The scale case ends after restoring the tip, so the byte count covers
four revisions. The earlier successful PackFS store used 39,933,338 bytes.
The retained SDK took 19.8% longer than rclone in this run. The earlier
rclone checkout took 47.37 s. PackFS also decodes an archive, computes a
digest for each file and publishes a verified checkout. This test does
not isolate the cost of each step. Use export when the next consumer
accepts a ZIP.

## TAR history

| Operation | PackFS before | PackFS latest | Change | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| first | 7,630.3 | 13,954.9 | +82.9% | 1,409.1 | 1,986.2 | 1,266.5 | 1,304.5 |
| noop | 351.5 | 209.5 | -40.4% | 3,424.6 | 839.9 | 652.6 | 512.3 |
| history | 8,569.8 | 7,433.6 | -13.3% | 1,865.8 | 2,828.2 | 1,120.1 | 1,581.0 |
| download | 2,103.7 | 2,321.7 | +10.4% | 2,842.7 | 650.0 | 1,002.2 | 2,069.1 |
| one-byte | 3,760.8 | 6,881.0 | +83.0% | 1,585.3 | 849.7 | 958.3 | 1,085.8 |
| edited | 840.9 | 3,884.5 | +361.9% | 2,388.6 | 490.5 | 992.8 | 1,430.7 |
| historical | 3,658.5 | 3,394.2 | -7.2% | — | — | 982.7 | 2,311.5 |
| store bytes | 598,422,964 | 29,313,638 | -95.1% | 119,695,360 | 120,828,212 | 89,030,419 | 480,970,095 |

The input is one Git TAR per revision, followed by a one-byte overwrite.
The five-state store shrank by 95.1%.
It used 67.1% less space than restic on this input. The comparison
counts logical bytes after publication. It excludes client caches, free
space, transient staging and filesystem allocation overhead. rclone and
JuiceFS held only the current state. restic and Kopia kept encrypted backups.
PackFS kept five revisions in the server namespace. The result does not
extend to every tree. For example, restic used less space on toolworker.

[The disk writer](../internal/tree/blocks.go) uses rolling boundaries so
an insertion need not move later chunks. It saves the original timestamp
and checksum fields of aligned ustar headers separately. This allows Git
archives with new timestamps to share compressed ranges. Each recipe points
directly to the ranges. It needs no chain of earlier recipes to serve a read.
The independent restores checked the exact bytes of current, edited and
historical TARs. See [format limits and upgrade order](design.md#disk-storage-and-repeated-blobs).
The design uses ideas from [restic chunking](https://github.com/restic/chunker)
and [Kopia compression](https://kopia.io/docs/advanced/compression/).

The first TAR write rose from 7.63 to 13.95 s. The one-byte
edit rose from 3.76 to 6.88 s. The server still
verifies the complete input and now finds chunk boundaries and compresses
new content. Reads inflate and check chunks. This trades CPU and, on some
reads, latency for a smaller disk history. For frequent edits, send a directory.
The three updates sent 424,781 bytes as files and 359,055,360 as TARs.
The one-byte TAR edit still sent 119,695,360 bytes. S3 and BOS retain one
object for direct downloads. No cloud chunk savings were measured.

## Operations on base-go

| Operation | PackFS before | PackFS latest | Change | rclone | JuiceFS | restic | Kopia |
|---|---:|---:|---:|---:|---:|---:|---:|
| init | 802.6 | 449.9 | -43.9% | 848.2 | 241.6 | 2,816.4 | 835.7 |
| first | 2,283.0 | 1,285.5 | -43.7% | 5,185.4 | 709.5 | 1,201.8 | 1,390.7 |
| noop | 378.3 | 148.7 | -60.7% | 865.8 | 289.7 | 845.8 | 527.7 |
| history | 639.7 | 670.4 | +4.8% | 1,512.4 | 520.1 | 1,080.4 | 632.2 |
| download | 1,975.9 | 170.3 | -91.4% | 2,849.8 | 315.5 | 1,035.1 | 500.3 |
| one-byte | 430.9 | 414.3 | -3.9% | 1,655.3 | 277.4 | 943.1 | 528.6 |
| edited | 994.5 | 239.0 | -76.0% | 2,038.5 | 290.0 | 1,017.6 | 417.8 |
| historical | 2,954.1 | 319.1 | -89.2% | — | — | 1,206.0 | 541.3 |
| store bytes | 300,419 | 300,421 | +0.0% | 144,240 | 4,477,420 | 217,985 | 481,325 |
| http-stat | 3.74 | 2.22 | -40.7% | 3.40 | 2.88 | — | — |
| http-read | 4.22 | 2.25 | -46.5% | 5.63 | 2.42 | — | — |
| list | 201.2 | 165.1 | -18.0% | 1,196.0 | 65.8 | 929.8 | 438.3 |
| stat | 211.3 | 171.4 | -18.9% | 841.8 | 3.30 | — | — |
| single-read | 230.2 | 145.8 | -36.6% | 845.1 | 29.3 | 816.5 | 423.4 |
| single-write | 432.5 | 378.8 | -12.4% | 1,173.0 | 7.52 | — | — |
| single-download | 304.5 | 910.0 | +198.9% | 2,155.6 | — | — | — |
| mkdir | 289.7 | 207.1 | -28.5% | 903.3 | 1.94 | — | — |
| touch | 229.8 | 230.2 | +0.2% | 1,076.7 | 2.07 | — | — |
| copy | 283.6 | 272.6 | -3.9% | 2,836.8 | 96.3 | — | — |
| move | 317.2 | 346.4 | +9.2% | 1,423.6 | 3.96 | — | — |
| remove | 339.2 | 230.4 | -32.1% | 1,092.4 | 3.74 | — | — |
| clear | 456.7 | 162.6 | -64.4% | 1,045.3 | 1.87 | — | — |
| rmdir | 310.3 | 175.6 | -43.4% | 970.9 | 2.03 | — | — |
| dry-run | 246.5 | 241.3 | -2.1% | 770.2 | 244.3 | 690.6 | — |
| pull | 320.8 | 250.3 | -22.0% | 1,226.8 | 229.9 | — | — |
| history-list | 208.0 | 188.3 | -9.5% | — | — | 809.9 | 396.8 |
| diff | 218.5 | 206.8 | -5.4% | — | — | 849.6 | 400.1 |
| verify | 270.0 | 281.9 | +4.4% | 2,476.4 | 225.6 | 1,100.7 | 418.5 |
| revision-get | 214.1 | 217.0 | +1.3% | — | — | — | — |
| archive | 264.8 | 324.6 | +22.6% | — | — | — | — |
| export | 258.2 | 248.8 | -3.6% | — | — | — | — |
| archive-fetch | 258.3 | 228.8 | -11.4% | — | — | — | — |
| import | 773.4 | 1,181.5 | +52.8% | — | — | — | — |
| import-check | 231.7 | 290.3 | +25.3% | — | — | — | — |
| remove-tree | 283.1 | 290.4 | +2.6% | — | — | — | — |
| restore | 271.4 | 233.5 | -14.0% | — | — | — | — |
| archive-refs | 227.6 | 222.5 | -2.2% | — | — | — | — |
| compact | 245.7 | 269.8 | +9.8% | — | — | — | — |
| gc | 314.2 | 307.8 | -2.0% | — | 221.7 | — | — |
| restore-check | 276.4 | 309.4 | +11.9% | — | — | — | — |
| metadata-dump | — | — | — | — | 318.4 | — | — |
| prune-plan | — | — | — | — | — | 952.2 | — |

The final base-go tree has 50 regular files. HTTP rows use a persistent
connection and 15 warm samples per operation. File and directory actions
from JuiceFS use WebDAV. Most other cells include CLI startup. In particular,
`single-read` runs a separate process for PackFS and rclone. See the paired
HTTP table above for a direct service comparison. The higher single-download,
import and archive times need repeat runs. They cannot be explained by the
HTTP read times alone. Verification, collection and retention differ
between products. [The original protocol](#metadata-file-operations-and-history)
lists those differences.

## Earlier watch and sync

| Operation | Before | Latest | Change |
|---|---:|---:|---:|
| watch-init | 1,474.4 | 867.9 | -41.1% |
| watch-edit | 1,373.6 | 999.2 | -27.3% |
| watch-delete | 1,607.1 | 292.3 | -81.8% |
| cli-edit | 428.1 | 2,288.9 | +434.7% |
| live-export | 272.3 | 459.0 | +68.6% |

The [watcher](../cmd/packfs/watch.go) batches events for 100 ms.
[SyncChanges](../sdk/changes.go) checks a missing leaf against a fixed
base before deletion. Ambiguous directory changes cause a full scan.
The watcher still verifies the tree periodically. Five edit samples include
waiting for the bytes to become visible. The client polls every 50 ms.
The delete row is a single observation. The CLI control changed substantially
between runs. Treat this table as a diagnostic.

A clean sync skips index replacement if the remote revision and local
stamps match. Eight scan workers and four transfer workers are the defaults.
The new path avoids writing a clean index. No-op timing still includes a
local walk. A no-op scan can still take longer on a busy drive. Use `--verify` if edits can preserve timestamps.

## Repeat the comparison

Use the [project setup](#repeat-the-project-comparison). Put the two
PackFS executable pairs in separate directories. Use the pre-optimization
working tree based on `629f41b` with the pending checksum changes for
`OLD`. That binary was built before this task. The commit alone does not
identify all local changes. Build `NEW` from the current sources. Keep
the same scratch directory after preparing the pinned fixtures.

```sh
python bench/compare_http.py --scratch "$SCRATCH" --old "$OLD" --new "$NEW"
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --label latest --tools packfs --projects codex-tar toolworker
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --label latesteps --extra --tools packfs --projects base-go
python bench/compare_projects.py --scratch "$SCRATCH" --repos "$REPOS" --bin "$NEW" --label nested --scale --tools packfs rclone --projects codex --previous-client "$PREVIOUS"
```

For a paired run, use an alternate client in `NEW` and point `PREVIOUS` to the reference CLI executable.
The experimental source was discarded. To time only the current build,
omit the last option. Use new labels for each project run. Move `http.jsonl` before another
paired trial. On Windows pass `--fastsh` with the wrapper path if required.
The [raw data](../bench/results/optimization.jsonl) records each run separately.

| Run names | Contents |
|---|---|
| `http1`, `http2`, `http` | A, B and C. `busyhttp` records the earlier trial during other disk activity. |
| `beforeops`, `latesteps` | PackFS before and after on base-go. `afterops` includes the rclone rerun and an intermediate PackFS build. |
| `before`, `after`, `latest` | Toolworker and TAR runs. `repeatold` supplies the repeat TAR baseline. `dedup` is an earlier storage trial. |
| `beforescale`, `afterscale`, `finalscale` | Codex baseline timeout, optimized checkout and repeat. |
| `afterlive` | Watch rerun against the earlier `live` rows. |
| `nested` | Codex, two clients on one server and a separate rclone run. |

The latest CLI tables use the last completed run of each workload.
Toolworker, TAR and base-go used build B. The last paired HTTP run used
C. For Codex, use the `previous-client` row in `nested` for the retained
checkout implementation (build C). The `download` row for PackFS records
the discarded experiment. Both CLIs used the same server code. The comparison reran rclone on base-go and Codex.
Other peer results come from [the earlier file](../bench/results/compare-operations.jsonl).
Use `solo` for base-go, `bulk` for toolworker and TAR, `scale` for Codex
and `repeat` for the successful Codex JuiceFS result. The earlier tables
retain the full cloud, capacity and incremental-transfer tests.

## Earlier measurements

- [Incremental transfers](#incremental-transfer-checks) and [multipart verification](#multipart-verification-after-the-change)
- [Disk operations](#disk-backend-milliseconds) and [concurrency](#directory-and-concurrency-checks)
- [BOS and S3](#bos-and-s3) and [large files](#one-object-per-large-file)
- [GitHub histories](#github-histories), [SDK and CLI](#sdk-and-cli) and [capacity](#limits-and-recovery)
- [All five tools](#earlier-comparison-on-five-local-backends) and [reproduction steps](#repeat-the-measurements)

The remaining sections report the original builds. For the latest results see the [five optimization rounds](#five-optimization-rounds).

Measured on 2026-12-27. Windows amd64, Intel Core i5-1335U, Go 1.27.0,
12 logical processors. Tests use two HTTP listeners in one process and one storage
prefix. There was no disk cache flush. The cloud tests use real buckets.
These values include the client path and local network stack. They do not predict
cluster throughput or billing.

Run `make bench` for the disk cases. See the [fixture](../server/benchmark_test.go),
[all three rounds](../bench/results/baseline.csv), [directory workloads](../bench/results/workloads.csv)
and [cloud results](../bench/results/cloud-results.txt). Each round is a separate run.
The last round is the baseline. Memory is process-wide cumulative allocation per
operation, including both sides of HTTP. It does not measure peak RSS.

## Incremental transfer checks

Run `PACKFS_INDEX_BENCH=1 go test -run TestIndexScale -count=1 -v ./server`.
The [test](../server/priority_test.go) uses an in-memory object store behind HTTP.
It writes 200,000 empty files and toggles one executable bit 511 times.
The server starts with an empty 64 MiB cache. The operations below share it in order.
Each row is one observation. Reads include the current head.

| Operation | ms | Backend GETs | Bytes read |
|---|---:|---:|---:|
| Stat last file | 2 | 3 | 78,355 |
| Diff last two revisions | 2 | 3 | 78,337 |
| First complete listing | 1,125 | 410 | 25,021,810 |
| Repeat complete listing | 1,111 | 20 | 261,100 |
| List 512 receipts | 4 | 16 | 103,218 |

The repeat listing reduced backend reads by 95% but elapsed time by only 1.2%.
It still encodes, transfers and decodes all 200,000 records. Prefer `Changes`
or `SyncChanges` when a caller already has a base revision.

The [cloud test](../server/cloud_test.go) wrote 64 MiB plus 17 bytes, checked
a signed range across the boundary, downloaded and hashed the file, then froze it.
Changing the last byte reused the first 64 MiB and sent only the 17-byte tail
from the SDK. The original implementation read the completed object for verification.

| Provider | Initial 64 MiB PUT | Complete and verify | Signed download | Freeze | Tail sync and stat | PackFS bytes read for update |
|---|---:|---:|---:|---:|---:|---:|
| S3 | 63.725 s | 9.414 s | 7.616 s | 7.205 s | 20.351 s | 67,114,693 |
| BOS | 35.831 s | 6.728 s | 16.998 s | 2.168 s | 9.066 s | 67,114,594 |

One successful run per provider. The first BOS PUT attempt failed at transport
level. A separate run passed. Each test checked that its object prefix was empty
after cleanup. The transfer savings apply to client bytes, not verification traffic.

### Multipart verification after the change

[Verification policy](design.md#multipart-verification) and [test code](../server/cloud_test.go).
The table counts only file payload read by PackFS during verification. It excludes
control traffic, provider-side copies and later downloads to check file contents.

| Test | Initial strict | Strict tail edit | Trusted tail edit | Trusted initial upload |
|---|---:|---:|---:|---:|
| File bytes | 67,108,881 | 67,108,881 | 67,108,881 | 5,242,889 |
| Client PUT bytes | 67,108,881 | 17 | 17 | 5,242,889 |
| PackFS payload read | 67,108,881 | 17 | 0 | 0 |

A first strict upload saved a verification checkpoint. Each update changed
the last byte and copied the first 64 MiB in storage. The CRC32 test ran
after the strict update. A negative test submitted an incorrect CRC32 to
each provider. Neither commit published a revision.

| Provider | Initial CRC32 commit | Strict tail sync and stat | Trusted tail sync and stat |
|---|---:|---:|---:|
| BOS | 0.454 s | 4.892 s | 4.047 s |
| S3 | 3.021 s | 9.716 s | 16.104 s |

The times are single observations. The initial CRC32 time excludes PUTs.
An S3 signed GET ended early after both tail updates completed. The first
cleanup pass left one visible object. A separate cleanup removed it and
confirmed an empty prefix. S3 denied permission to list incomplete uploads.
Two further S3 runs stopped at the initial PUT and at the initial strict
commit (HTTP 500, storage failure). Cleanup passed on both. The provider
error behind the 500 is unknown. The full S3 scenario has no end-to-end
pass in this series. The complete BOS test passed.

The isolated 5 MiB + 9 byte tests passed again on both providers after
the SDK retry changes. S3 committed in 5.753 s and BOS in 0.439 s. Both
read zero payload bytes at commit, rejected an incorrect CRC, returned
the original bytes via signed download and left an empty test prefix.
A reduction in payload bytes does not guarantee a lower elapsed time.
Use `PACKFS_TEST_MULTIPART=crc` to run the small checksum tests alone.

## Disk backend, milliseconds

| Operation | 100 files p50 | 10k p50 | 100k p50 | 100k p95 | 100k samples |
|---|---:|---:|---:|---:|---:|
| seed | 64.850 | 321.752 | 2942.018 | 2942.018 | 1 |
| stat | 1.259 | 4.374 | 3.983 | 5.959 | 20 |
| cold-read | 1.110 | 4.135 | 4.194 | 7.234 | 20 |
| list-100 | 1.652 | 5.251 | 5.274 | 7.987 | 10 |
| archive-base | 1.602 | 88.811 | 665.231 | 665.231 | 1 |
| single-push | 82.810 | 77.334 | 85.649 | 108.711 | 500 |
| history | 1.619 | 0.584 | 7.030 | 18.978 | 5 |
| diff | 2.305 | 6.120 | 11.821 | 13.479 | 5 |
| warm-read | 2.285 | 3.996 | 6.588 | 8.948 | 20 |
| list-all | 2.230 | 86.184 | 1248.813 | 1248.813 | 1 |
| archive-head | 2.870 | 75.075 | 762.682 | 762.682 | 1 |
| freeze | 18.125 | 162.790 | 1673.666 | 1673.666 | 1 |
| archive-reuse | 1.728 | 10.136 | 81.001 | 89.297 | 3 |
| copy | 11.384 | 147.071 | 1884.476 | 1884.476 | 1 |
| move | 45.803 | 203.265 | 2073.267 | 2073.267 | 1 |
| delete | 41.166 | 88.347 | 467.399 | 467.399 | 1 |
| restore | 37.047 | 211.507 | 1904.977 | 1904.977 | 1 |
| mark | 56.001 | 224.998 | 2919.649 | 2919.649 | 1 |

The fixture constructs ZIP entries in memory. Each file contains a short Go line.
Each directory holds up to 500 files. Seed includes ZIP creation and commit validation.
It excludes directory enumeration on a developer machine. The 100 and 10k cases use 20
successive writes to one path. The 100k case uses 500 writes to one path.
The history check verifies 501 revisions. Diff must return exactly one changed file.
Cold-read means the first revision before updates. Warm-read means the head after updates.
Both include repeated requests. Mark walks reachable objects while the grace period
protects fresh data. A row with one sample gives one observation only.

On the 100k tree, reuse of validation buffers reduced seed allocations from 3,606,757,408
to 330,897,616 bytes in round 2. Seed time fell from 5,567 to 2,933 ms.
The paged archive index and small metadata record reduced repeated archive delivery
from 263 to 81 ms median between rounds 2 and 3. Allocations fell from 125,592,149
to 1,799,984 bytes per delivery. Large subtree copy, move, restore and collection
still process many entries. The complete page map and retained request history
also contribute to the cost of each edit.

A separate 10k-file HTTP stat microbenchmark used 20 iterations.

```text
BenchmarkRevision-12    	      20	   4516905 ns/op	  610580 B/op	    1828 allocs/op
```

## Directory and concurrency checks

The [workload](../server/workload_test.go) uses 1,000 physical files of 4 KiB each.
They contain repeated bytes. Changes replace 10 or 500 files. Switch restores the
first revision after the 1% pull. A 64 MiB plus 17 byte zero-filled file replaces the
directory and must produce two independent objects. Transfer bytes come from the SDK
plan. They exclude metadata and the validation read. The added count can include
the directory itself.

| Operation | Wall ms | Transfer bytes | Packs | Blobs |
|---|---:|---:|---:|---:|
| push-1000 | 371.779 | 109022 | 1 | 0 |
| push-noop | 114.396 | 0 | 0 | 0 |
| pull-1000 | 3919.925 | 109022 | 0 | 0 |
| push-1pct | 220.424 | 1112 | 1 | 0 |
| pull-1pct | 1356.172 | 40960 | 0 | 0 |
| switch-previous | 203.384 | 40960 | 0 | 0 |
| push-50pct | 314.003 | 54522 | 1 | 0 |
| overwrite | 536.817 | 109022 | 1 | 0 |
| upload-64MiB-plus-17 | 902.224 | 67108881 | 0 | 2 |
| download-64MiB-plus-17 | 325.821 | 67108881 | 0 | 0 |

Each concurrent client seeds one file into a separate root and reads it back.
The 1, 10 and 100 client batches took 74.186, 144.691, 1141.097 ms respectively.
All requests completed. These are batch wall times from one server. Transfer bytes
for these rows were not collected. The separate write race test targets one shared
root. The large file and concurrency samples each ran once.

## BOS and S3

[Cloud test](../server/cloud_test.go) uses `PACKFS_TEST_STORE=bos` or `s3` and the
bucket configuration from the [guide](user-manual.md). Run `go test -v -count=1 -run
'^TestCloud$' ./server` only with a disposable test prefix. The test checks conditional
writes, writes through one node and reads through a second node. Each run uses
100 compressible files, eight random 768 KiB files, a 1 MiB plus one byte blob,
and a one-byte file. The second commit changes only that byte.

| Operation | BOS Beijing ms | S3 us-west-2 ms |
|---|---:|---:|
| Initial push | 3820 | 8106 |
| Initial file read | 226 | 1030 |
| Initial full pull | 2357 | 3951 |
| One-byte update | 772 | 4693 |
| Updated file read | 219 | 1044 |
| Updated full pull | 2633 | 4059 |
| Hybrid ZIP creation | 1025 | 4057 |
| Pull from signed archive | 2060 | 5486 |

| Archive work | BOS | S3 |
|---|---:|---:|
| GET attempts | 6 | 6 |
| Writes including multipart control | 6 | 5 |
| UploadPartCopy calls | 2 | 1 |
| Bytes read by server | 158515 | 1076058 |
| Bytes sent by server | 163241 | 1080784 |
| Bytes copied in bucket | 7214497 | 6296958 |

Both clients sent 7,351,272 bytes in two signed PUTs on initial upload and
107 bytes in one PUT on update. The service reads uploaded objects for validation.
The copy threshold is 128 KiB on BOS and 5 MiB on S3. Small fragments pass through
the writer. A signed archive GET carries the full ZIP directly to the client.
The backend counters exclude direct client traffic, probe and cleanup requests,
and SDK retries. The final listing confirmed an empty test prefix after deletion
of 13 objects per provider. Object versions in a versioned bucket require separate
lifecycle rules.

Each cloud row has one observation. Network distance, region, content and cache
differ. Do not infer a provider ranking. There is no invoice or load test against
production. These initial cloud tests exclude Builder, VM boot and Git history. The later Flask run includes Git history.

## One object per large file

On 2026-12-27 the [multipart test](../server/cloud_test.go) used two HTTP
listeners with one private prefix per provider. The file contained 67,108,881
bytes. The SDK uploaded the final 17 bytes first. Commit returned HTTP 400
with part 1 missing. After the client sent part 1, the other listener completed
the upload. Replaying the commit returned the same revision. Both providers
served a signed range spanning the 64 MiB boundary with HTTP 206. Full file and
extracted ZIP digests matched. Each test removed eight objects and verified
an empty prefix.

| Operation or measurement | BOS | S3 |
|---|---:|---:|
| Ticket and 17-byte final PUT (s) | 0.340 | 2.287 |
| Signed 64 MiB first PUT (s) | 11.090 | 20.956 |
| Complete, verify and publish (s) | 10.046 | 13.191 |
| Cloud objects for the file payload | 1 | 1 |
| Bytes PackFS read at commit, including metadata | 67,109,505 | 67,109,600 |
| Signed download with SHA-256 check (s) | 18.004 | 11.068 |
| Bytes PackFS read during that download | 694 | 694 |
| Create archive (s) | 2.188 | 7.397 |
| Bytes copied into the ZIP inside the bucket | 66,977,844 | 61,866,036 |

These are single runs. They overlapped with other tests. The timings exclude
the deliberate incomplete commit. A separate first pass with two PUTs and no
interrupted commit also passed. The download reads only metadata through
PackFS. Commit still reads all file bytes once. Archive creation uses one
provider copy plus a short read for the first ZIP part. The [range test](../internal/tree/blob_test.go)
also checks how a 6 GiB plus 17 byte range splits into legal requests without
moving that much data. The live provider tests used only the 64 MiB plus 17 byte file.

### Large files on disk

The [disk test](../server/limits_test.go) placed markers across transfer and
ZIP64 boundaries. Both runs used two HTTP listeners and verified the SHA-256
after download. They overlapped on the same Windows disk.

| File size | PUTs | Stored payloads | Push and commit (s) | Download and verify (s) | Freeze (s) | ZIP download (s) |
|---|---:|---:|---:|---:|---:|---:|
| 10 GiB + 17 bytes | 161 | 1 | 274.54 | 94.26 | — | — |
| 4 GiB + 17 bytes | 65 | 1 | 176.97 | 29.33 | 52.23 | 55.23 |

ZIP64 extraction also matched the source digest. Changing one byte in the
10 GiB file took 59.37 s to preview. It scheduled all 161 PUTs and sent zero
bytes in preview mode. An earlier run hit the SDK's one-minute limit at
commit. The successful runs used a 30-minute maximum for commit and freeze.

The earlier 10 GiB segmented run took 182.92 s to push and 66.39 s to read.
The disk backend now makes an extra local write to join staged parts.
Host load differed across runs. These times measure correctness under load
and do not establish a speedup. The cloud path uses provider completion and
does not stage part files on PackFS nodes.

## History and capacity tests

The runs below shared the host described above. Some overlapped.

[Commit ranges](../bench/results/history/manifest.json) · [Publication](../bench/results/history/summary.csv) ·
[20,000-change windows](../bench/results/history/windows.csv) · [Page counts](../bench/results/history/pages.csv) ·
[Directory sync](../bench/results/history/sync.csv) · [CLI trials](../bench/results/history/cli.csv) ·
[Capacity checks](../bench/results/history/checks.csv)

## What each clock measures

1. **HTTP and disk**. Two HTTP listeners in one process share a disk store.
   One client starts and uploads a change. The other commits it. They switch roles
   for the next change. The service retains up to 512 working revisions.
   Publication includes the ticket, all PUTs, validation and the new head.
   The separate preparation timer includes reading Git payloads and building uncompressed ZIPs.
   It excludes clone and trace creation. The replay already knows the changed paths.
2. **Directory sync**. The SDK scans the working directory, reads remote metadata,
   hashes files, plans ZIPs and blobs, uploads changes, and commits them. The clock
   excludes writing Git files to the input directory. CLI trials also include process startup.
3. **Tree engine**. The long replay calls the production Begin, Put and Finish
   methods with a single-writer, in-memory object store. It keeps eight revisions.
   Every 512 transactions it runs collection with old test timestamps. Publication
   excludes cleanup and input preparation. Wall time includes both. There are no
   disk flushes or HTTP requests in this measurement.

## GitHub histories

The [trace generator](../bench/history.py) reads Git objects without executing
project code. One first-parent commit gives one transaction. A merge is compared
with its first parent. A rename becomes a deletion and an addition. The first
import is separate. The inputs include regular files and executable files.
They omit symbolic links and submodules. A Git LFS pointer stays a pointer.

The [replay](../server/history_test.go) checks each blob ID on input, each
published parent ID, and the final **complete** file set, content and executable
bits against Git. It verifies entry counts at the tip. An entry for an empty
directory can remain after a file deletion. Git does not track those directories.
Use `--prune` for explicit directory deletes. The directory sync tests use that
option and check the final listing, downloaded content and unchanged re-sync.

### HTTP and disk

Times in milliseconds. Median and p95 use changes only. The p95 uses nearest rank.
Each test used the original page split unless marked balanced.

| GitHub source | Files, start → end | Changes | Initial publication | Median | p95 |
|---|---:|---:|---:|---:|---:|
| [skill-cli](https://github.com/wolvever/skill-cli), subset | 20 | 0 | 83.22 | — | — |
| skill-cli | 357 → 465 | 20, including 17 merges | 163.02 | 89.05 | 146.20 |
| [Codex](https://github.com/openai/codex) | 10,616 → 10,693 | 200 | 2,170.24 | 99.22 | 189.62 |
| [OpenCode](https://github.com/anomalyco/opencode) | 9,222 → 15,774 | 2,000 | 2,622.97 | 110.07 | 245.51 |
| [Arch Linux](https://github.com/archlinux/svntogit-community) | 25,344 → 25,595 | 1,000 | 2,533.31 | 71.14 | 95.78 |
| Arch Linux, balanced | 25,344 → 25,595 | 1,000 | 1,807.44 | 67.12 | 182.67 |
| [LLVM](https://github.com/llvm/llvm-project) | 196,184 → 196,190 | 20 | 66,806.60 | 132.75 | 222.71 |
| LLVM plus [T3 Code](https://github.com/pingdotgg/t3code) | 200,000 | 0 | 59,057.93 | — | — |

The exact upper boundary combines 196,190 LLVM files with 3,810 T3 Code files
under `supplement/`. This initial upload used 229 parts and 2,585,980,055 bytes.
Preparation took 21.19 s, publication took 59.06 s, and a separate full tip check
took 57.89 s. The server rejected file 200,001 with HTTP 413. This test checks
the size limit. The single-project LLVM history provides the large-tree change test.

The two Arch HTTP runs use the same first 1,000 changes. The median fell, but p95
rose. The runs overlapped other work. Repeat on an idle server before drawing a
conclusion about tail latency.

### 200,000 successive Arch Linux changes

The [paired trace](../bench/results/history/arch-200000.csv.gz) records each commit once with
the two sets of timings in microseconds. Both runs use identical file payloads.
The file count went from 25,344 to 28,624. The final view also had 52,255
directory entries, including empty directories. Each publication checks the
parent. Only the last eight working revisions remain readable at the end.

| Page split | Median ms | p95 ms | p99 ms | Sum of change publication times | Replay wall time |
|---|---:|---:|---:|---:|---:|
| Original | 7.126 | 13.746 | 19.048 | 1,501.32 s | 1,617.72 s |
| Balanced | 1.740 | 2.992 | 4.223 | 369.88 s | 467.28 s |

Each run transferred 549,396,618 change bytes to the test object store.
The two traces match on index, commit ID, merge flag, file counts, part count
and bytes for every transaction. Windows reported a zero elapsed interval for
some short operations. Use the percentiles to compare these runs. The sum
of publication times excludes the initial import. The replay wall time includes
the initial import and stops before the final verification.

| Change range | Original median ms | Balanced median ms | Original p95 ms | Balanced p95 ms |
|---|---:|---:|---:|---:|
| 1–20,000 | 3.536 | 2.211 | 5.552 | 3.825 |
| 80,001–100,000 | 8.174 | 1.678 | 13.344 | 2.436 |
| 180,001–200,000 | 11.367 | 2.204 | 19.775 | 3.329 |

A full leaf used to split into 512 rows and one row after a single insertion.
That left thousands of sparse pages in the complete page map. Each new view must
read and write that map. The updated code splits this case into 257 and 256 rows.
A bulk load into an empty tree still fills the pages. At the end of the trace
the previous split rule predicts 8,666 pages. This **estimate** comes from a
path-only simulation of the original boundary rule. The balanced run measured
243 pages directly, with 65.0% of slots occupied. It does not merge old sparse pages.

## Directory sync and real object stores

| Source and backend | Changes | Initial ms | Median ms | p95 ms | Total uploaded for changes |
|---|---:|---:|---:|---:|---:|
| skill-cli, disk | 20 | 582.88 | 240.79 | 310.41 | 1,981,299 B |
| [Flask](https://github.com/pallets/flask), disk | 20 | 363.55 | 163.06 | 241.98 | 776,788 B |
| Flask, BOS Beijing | 20 | 1,930.59 | 916.06 | 1,233.87 | 776,788 B |
| Flask, S3 us-west-2 | 20 | 5,188.65 | 4,130.30 | 5,390.88 | 776,788 B |

All Flask runs started with 236 files and 869,975 upload bytes. All ended with
236 files and matched after download. Each cloud run issued 236 backend Get
calls and 84 Put calls across sync, pull and verification. The counters exclude
direct client transfers, retries inside the provider SDK, probes and cleanup.
Different regions have different network paths. These results do not rank providers.
The [cloud test](../server/cloud_test.go) removed 85 current objects for each
history test and six for each name test. Each test prefix listed empty afterward.
The check does not cover previous versions in buckets with versioning.

## SDK and CLI

The CLI sample contains 10,500 tiny files and 64 directories. Each entry below
is the median of three runs. The new scan uses up to eight workers. The SDK
retains small encoded packs within an estimated 8 MiB budget. A preview counts
planned objects without encoding or sending their data.

| Phase | Earlier ms | Updated ms | ZIP packs | Bytes sent |
|---|---:|---:|---:|---:|
| Preview | 5,875 | 3,281 | 2 | 0 |
| First sync | 11,297 | 6,078 | 2 | 1,597,924 |
| Unchanged | 4,875 | 3,110 | 0 | 0 |
| One file changed | 4,719 | 3,406 | 1 | 159 |

Many tiny files use more ZIP header bytes than source bytes. Packing reduces the
number of uploads. Directory sync still hashes all ordinary files on every run.

### 200,000 local files with the production SDK

A separate fixture used 400 directories with 500 hard-linked names each.
It has 3,545,000 logical source bytes. The SDK used the standard ZIP encoder.
Each number is a single observation, including the scan and HTTP transfer.

| Operation | Time | ZIP packs | Bytes sent |
|---|---:|---:|---:|
| Initial upload | 110.124 s | 20 | 24,257,440 |
| Unchanged | 24.306 s | 0 | 0 |
| Replace one file | 32.618 s | 1 | 133 |

The unchanged sync kept the revision. The one-file change succeeded at the
limit. A second client then attempted to create one more file. The server
returned HTTP 413. Both the old and the current bytes remained readable.

For a known edit, use a single-file sync such as
`packfs sync ./src/app.js /src/app.js`. It avoids a full directory inventory.
For a watch service, batch known changes into a single upload, then rescan if
the change feed loses events. The current SDK directory command always scans.

## Limits and recovery

- **Dependency tree**. A synthetic pnpm layout had 800 dependency directories,
  each with 500 regular file names sharing an inode per package. The project
  also contained `index.js`. There was no `.gitignore`. No package installer or
  third-party project code ran. This fixture tests file count and hard links.
  It does not cover every symlink in a real pnpm installation. The CLI rejected
  it in 6.02 s and a direct SDK call took 2.86 s. With `--exclude node_modules`
  the CLI sent one 123-byte ZIP in 313 ms. The user must choose exclusions.
- **Server**. Declaring 400,000 files gives HTTP 413 before the server issues
  upload targets. A client that omitted the count sent 40 ZIPs with 400,000
  empty entries, 57,600,880 bytes. Commit returned HTTP 413 after 1.06 s.
  The head stayed unchanged. A declared count of one for two entries returned
  HTTP 400. Both per-upload and per-root limits apply across packs and blobs.
- **Large files, earlier segmented format**. The disk test wrote 10 GiB plus 17 bytes in 161 parts in
  182.92 s. Download and SHA-256 verification took 66.39 s. The data was mostly
  zeros with markers at part and ZIP64 boundaries. A one-byte edit took 20.62 s
  to preview and planned all 161 parts again. Only the preview ran for this edit.
  PackFS currently detects changes at file level. A separate 4 GiB plus 17 byte
  case used 65 parts and passed both direct download and full ZIP64 extraction
  checks. Archive creation took 41.74 s and archive download took 35.78 s.
  A declared size above the theoretical 625 GiB ceiling returned HTTP 413.
  No 625 GiB upload ran.
- **Names**. Both real providers returned the original bytes for five paths,
  including Unicode, spaces, punctuation, a literal `%2F`, a trailing dot,
  and paths longer than either provider's key limit. The longest logical path
  was 2,048 bytes. The longest storage key was 165 bytes. See the
  [BOS key rules](https://cloud.baidu.com/doc/BOS/s/Ylch3vco8) and the
  [S3 key rules](https://docs.aws.amazon.com/AmazonS3/latest/userguide/object-keys.html).
  PackFS rejects parent traversal, empty path segments, ASCII controls, colon,
  backslash and paths over 2,048 bytes. A valid remote name can still fail
  checkout on a local filesystem with stricter rules.

The file-count and revision-count tests vary those dimensions separately.
The 200,000-change run does not test 200,000 files at every step. Of the Git histories, only Flask ran against real cloud stores. The two HTTP listeners
share one machine. No distributed load or failover test ran.

## Earlier comparison on five local backends

The clean Codex checkout was the slowest PackFS operation. A small edit
also had a large effect when the caller supplied a new archive. Prefer a
directory for an editable workspace. Pass a revision ZIP to a build that
accepts ZIP input.

[Runner](../bench/compare_projects.py) · [Pinned trees](../bench/results/compare-fixtures.jsonl) ·
[All observations](../bench/results/compare-operations.jsonl) ·
[Counts and times](../bench/results/compare-summary.csv) ·
[Part reuse model](../bench/results/compare-parts.jsonl)

### What the test covers

Windows amd64, 12 logical CPUs, 16 GB RAM, Git 2.47.1 and Python 3.11.9.
PackFS used the local working tree based on `629f41b`, including the
pending multipart and checksum changes. The server used the disk backend and
loopback HTTP. All five tools used the same physical drive. The runner started
a fresh store and client cache for each pair of project and tool.

| Tool | Write operation | State after a write |
|---|---|---|
| PackFS | `upload`, then `sync --delete` | A revision for each change. The client can reuse file stamps. |
| rclone 1.68.2 | [Local sync](https://rclone.org/commands/rclone_sync/) with `--checksum --transfers 4` | A mirror of the latest files. |
| JuiceFS 1.4.2 | [Native sync](https://juicefs.com/docs/community/guide/sync/) with `--threads 4 --dirs --check-all --delete-dst` | A filesystem with SQLite metadata and local object files. Trash was off. |
| restic 0.20.0 | [Backup](https://restic.readthedocs.io/en/stable/040_backup.html) to a local repository | Encrypted snapshots. The client can use a previous snapshot. |
| Kopia 0.23.1 | [Snapshot](https://kopia.io/docs/advanced/architecture/) to a local repository | Encrypted snapshots with shared content. |

These are end-to-end workflows. The mirror commands check file contents,
while the other tools can reuse metadata. Compare the time to complete the
task with those settings. The tests do not isolate the speed of each hash or
storage engine. Base reads use a retained snapshot. Replaying an old Git
tree into a mirror would have different semantics.

The runner used first-parent histories from [base-go](https://github.com/wolvever/base-go),
[durabletask-python](https://github.com/microsoft/durabletask-python),
[skill-cli](https://github.com/wolvever/skill-cli), [toolworker](https://github.com/wolvever/toolworker)
and [Codex](https://github.com/openai/codex). It read regular files from
Git archives without executing the projects. The final trees contained 50,
421, 465, 1,065 and 10,693 files, respectively. The Codex directory excludes
one non-regular entry. The TAR case uses the complete Git archive. The last base-go change removed 63 paths and added 13. The Python
checkout had only one commit available.

The runner checked the relative paths and SHA-256 of every regular file in
84 complete restores (91,083 file comparisons). This includes
restores after same-size edits. The tip check covers the result of the Git
sequence. Intermediate commits were timed without a separate checkout.
The test does not check owner, permissions, empty directories or link identity.

### End-to-end times in milliseconds

The raw file has 715 timings across 46 actions, 36 storage counts and one
failed attempt. It includes the repeat runs. Each CLI measurement includes the Windows
command wrapper, process startup and command output. The timer excludes
fixture preparation and the independent hash check. The table gives the
median of three unchanged runs and two or three distinct Git updates.
First write, a one-byte edit at the midpoint of one file, clean tip restore
and clean first-revision restore each ran once per applicable pass. The
Codex directory case used only the tip restore. A dash means the test did not run.

| Fixture | Tool | First | No change | Git update | One byte | Tip read | Base read |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| base-go | packfs | 291 | 151 | 287 | 194 | 482 | 804 |
| base-go | rclone | 640 | 416 | 469 | 377 | 432 | — |
| base-go | juicefs | 710 | 290 | 520 | 277 | 315 | — |
| base-go | restic | 1,202 | 846 | 1,080 | 943 | 1,035 | 1,206 |
| base-go | kopia | 1,391 | 528 | 632 | 529 | 500 | 541 |
| durabletask-python | packfs | 3,141 | 643 | — | 623 | 15,560 | 15,523 |
| durabletask-python | rclone | 7,311 | 728 | — | 958 | 5,265 | — |
| durabletask-python | juicefs | 6,036 | 527 | — | 585 | 3,763 | — |
| durabletask-python | restic | 6,826 | 1,600 | — | 4,247 | 6,470 | 16,527 |
| durabletask-python | kopia | 3,517 | 3,572 | — | 3,315 | 10,851 | 1,801 |
| skill-cli | packfs | 6,526 | 415 | 711 | 782 | 25,072 | 17,240 |
| skill-cli | rclone | 32,123 | 4,144 | 1,263 | 961 | 23,360 | — |
| skill-cli | juicefs | 8,365 | 748 | 727 | 751 | 4,302 | — |
| skill-cli | restic | 9,650 | 1,017 | 1,636 | 1,331 | 4,580 | 16,387 |
| skill-cli | kopia | 4,097 | 831 | 2,503 | 798 | 13,202 | 11,603 |
| toolworker | packfs | 15,507 | 1,887 | 624 | 713 | 34,599 | 31,433 |
| toolworker | rclone | 9,644 | 796 | 1,224 | 1,069 | 15,337 | — |
| toolworker | juicefs | 18,440 | 1,094 | 1,181 | 1,583 | 4,025 | — |
| toolworker | restic | 26,024 | 1,803 | 1,841 | 1,850 | 6,642 | 8,239 |
| toolworker | kopia | 11,410 | 1,373 | 1,362 | 990 | 9,866 | 6,283 |
| codex | packfs | 101,823 | 3,382 | 3,958 | — | 497,899 | — |
| codex | rclone | 71,307 | 2,220 | 2,436 | — | 47,372 | — |
| codex | juicefs | 158,428 | 3,494 | 3,516 | — | 50,934 | — |
| codex | restic | 253,328 | 3,794 | 4,480 | — | 76,591 | — |
| codex | kopia | 2,457 | 925 | 930 | — | 65,910 | — |
| codex-tar | packfs | 3,090 | 212 | 3,687 | 4,348 | 1,669 | 4,645 |
| codex-tar | rclone | 1,409 | 3,425 | 1,866 | 1,585 | 2,843 | — |
| codex-tar | juicefs | 1,986 | 840 | 2,828 | 850 | 650 | — |
| codex-tar | restic | 1,266 | 653 | 1,120 | 958 | 1,002 | 983 |
| codex-tar | kopia | 1,304 | 512 | 1,581 | 1,086 | 2,069 | 2,312 |

The first JuiceFS write on Codex failed after 140,425 ms. JuiceFS reported
one failed object and returned exit code 1. Its SQLite directory index had
10,692 regular files. `bazel/build-info/BUILD.bazel` was missing. The first
run retained only the last part of the error log. It does not identify a
cause. The table uses a fresh-store rerun with the same flags. Both attempts
are in the raw file.

The table uses the first PackFS Codex pass. A separate fresh-store repeat
took 7,842 ms for the first write, 567 ms for no change,
593 ms for the median Git change and 284,080 ms for the tip read.
The first pass shared the disk with other benchmarks. Even the repeat
checkout took 5.6 times the JuiceFS time and 6.0 times the rclone time.
A warm PackFS read on the small tree took 2.35 ms. The checkout deserves
a separate profile of local file creation and data transfer.
Do not use a single pass to rank the tools.

The machine also ran other workloads. Tools ran in sequence within each
batch. Some early operation, project, large-tree and watch runs overlapped.
The base-go rows, metadata table and HTTP table use a later run in reverse
tool order with no other benchmark running.
The runner did not flush the OS file cache. Some file operations took several times
longer than a repeat. Treat the times as observations from a busy Windows
host. Use separate, repeated runs on an idle host for a release threshold.
There are no measurements here for cloud latency, billing, a mounted
JuiceFS client, cross-node operation or sustained concurrent throughput.

### Metadata, file operations and history

The following table uses the 50-file base-go tip after the edit. Each entry
is one time in ms. The JuiceFS file and directory rows through `rmdir` use
an existing WebDAV connection. The other columns start a CLI process.
For `clear`, the directory had one file. WebDAV deleted that file.
An early WebDAV MOVE sent an invalid Depth header. The runner now sends Depth only on PROPFIND.

| Action | PackFS | rclone | JuiceFS | restic | Kopia |
| --- | ---: | ---: | ---: | ---: | ---: |
| list | 132 | 441 | 66 | 930 | 438 |
| stat | 116 | 353 | 3.30 | — | — |
| single-read | 133 | 343 | 29 | 817 | 423 |
| single-write | 196 | 364 | 7.52 | — | — |
| single-download | 152 | 357 | — | — | — |
| mkdir | 171 | 348 | 1.94 | — | — |
| touch | 166 | 327 | 2.07 | — | — |
| copy | 154 | 331 | 96 | — | — |
| move | 179 | 374 | 3.96 | — | — |
| remove | 149 | 363 | 3.74 | — | — |
| clear | 147 | 329 | 1.87 | — | — |
| rmdir | 153 | 323 | 2.03 | — | — |
| dry-run | 121 | 375 | 244 | 691 | — |
| pull | 158 | 397 | 230 | — | — |
| history-list | 148 | — | — | 810 | 397 |
| diff | 131 | — | — | 850 | 400 |
| verify | 149 | 353 | 226 | 1,101 | 418 |
| gc | 154 | — | 222 | — | — |

The `verify` row exercises different checks. PackFS rehashes the source and
compares the remote inventory. rclone checks both trees. JuiceFS runs
`fsck`. restic and Kopia verify repository data. Garbage collection uses
the PackFS collector or the JuiceFS scan. These commands have different
coverage. The raw results also include metadata dump and prune planning.

PackFS-only times in ms were revision-get 116, archive 170, export 146, archive-fetch 160, import 294, remove-tree 147, restore 159, archive-refs 113, compact 136. The runner opened the exported
ZIPs and checked file hashes. It checked the imported tree and the restored
base after compaction and garbage collection.

For the closest read comparison, the runner reused a loopback HTTP
connection, warmed each request and took 15 samples per operation. Each
read fetched the same file and checked its contents. The table gives
medians in ms. PackFS served its API. The other two served WebDAV.
Their metadata methods return different fields.

| Operation | PackFS | rclone | JuiceFS |
| --- | ---: | ---: | ---: |
| http-stat | 2.12 | 1.58 | 2.88 |
| http-read | 2.35 | 2.11 | 2.42 |

### JuiceFS first-write check

A later smoke test on base-go reported a missing file during the first
JuiceFS sync. A separate [20-run check](../bench/results/compare-juicefs.jsonl)
used ten pairs of fresh stores and alternated worker order. Each run checked
the same 100 source files before and after the write. It then copied the
destination back with one thread, even when the write returned an error.
These trials are separate from the main table and its restore count.

| Write threads | Exact restores | Failed writes | Median successful write |
|---:|---:|---:|---:|
| 1 | 10/10 | 0 | 1,105 ms |
| 4 | 5/10 | 5 | 707 ms |

All five failures returned exit code 1. Each destination lacked
`.github/workflows/go.yml`. The file was present in the source. JuiceFS
reported that Windows could not find a file during copy. The evidence
does not identify which file operation failed. This result applies to
this Windows sync path with SQLite and local storage. Use one thread
for a repeat on this setup and check the exit code and destination.
For PackFS checkout tests, create parent directories before starting
parallel file writes and include this nested path in the test.

### One large file versus a source tree

The three Codex updates touched 5, 15 and 9 paths. PackFS reported
38,500, 249,085 and 137,196 payload bytes. Total payload was 424,781 bytes
for the directory and 359,055,360 bytes for the three new TARs. PackFS
`sent` counts the data uploaded by the client. It excludes control messages
and backend reads.

For a separate one-byte edit of the last TAR, PackFS sent 119,695,360 bytes
on disk. restic reported 100,194 new packed bytes. These counters measure
different things. For a common storage measure, the logical sizes of the
store files after the full TAR sequence were 598,422,964 bytes for PackFS,
89,030,419 for restic and 480,970,095 for Kopia. The two mirrors held only
the current state. The size count includes local metadata under the store
and JuiceFS database files. It excludes client caches and filesystem
allocation overhead. Compression, retention, encryption and metadata differ.

**Estimated client payload with range copies.** [PackFS](../internal/tree/blob.go)
already matches equal-length parts at the same offset for direct multipart
uploads. [S3](https://docs.aws.amazon.com/AmazonS3/latest/API/API_UploadPartCopy.html)
and [the BOS adapter](../internal/store/multipart.go) can copy a range.
The model hashes the actual parts. It assumes every eligible copy succeeds.
It does not issue a cloud request. For the fixed-time variant, the runner
archived each tree ID with one timestamp. It checked regular file contents
against the matching commit. This also drops the commit identifier in the
global TAR header.

| Part size | Three Git TARs, client bytes | Three fixed-time TARs, client bytes | One-byte edit, client bytes | Copy calls for the edit |
|---|---:|---:|---:|---:|
| 64 MiB default | 359,055,360 | 291,946,496 | 67,108,864 | 1 |
| 32 MiB | 359,055,360 | 258,392,064 | 33,554,432 | 3 |
| 16 MiB | 359,055,360 | 224,837,632 | 16,777,216 | 7 |
| 8 MiB | 359,055,360 | 224,837,632 | 8,388,608 | 14 |

Every one-byte case also needs one client part upload. The table excludes
initiation, completion, checks and storage costs. Smaller parts help a
localized overwrite. Every tested part changed when Git regenerated the
ordinary TAR. Changing the default size alone would have saved zero bytes
on those three updates.

On skill-cli the file watcher took a median of 1,374 ms for five edits
versus 428 ms for five fresh syncs. Both timers include a read of the
new content. The test client polled every 50 ms for watch results and ran that case first. A delete took
1,607 ms. The final ZIP matched the edited tree. Repeat in alternating
order under controlled load before choosing a default.

### Read the result files

The fixture file gives the Git URL and commit for each step. The tree ID
is a SHA-256 of the sorted JSON map of relative paths to content hashes.
The TAR case hashes one file named `source.tar`. In the part model, steps
1 to 3 are Git updates. Step 4 is the controlled edit. A footprint row
uses logical bytes. A transfer row uses the counts reported by that tool.
The CSV groups successful timings by run, fixture, tool and operation.

| Run | Rows to use |
|---|---|
| `solo` | Main base-go comparison and extended operations. |
| `ops`, `redo` | Earlier base-go measurements. The corrected JuiceFS rerun replaces the invalid WebDAV request sequence. |
| `bulk` | Python SDK, skill-cli, toolworker and Codex TAR. |
| `scale` | First Codex directory batch, including the JuiceFS error. |
| `repeat` | Fresh JuiceFS and PackFS stores for Codex. |
| `live` | Watch compared with an explicit sync on skill-cli. |

### Repeat the project comparison

Use Python 3.11 or later with [the benchmark dependencies](../bench/requirements.txt). Put the five tools
and `packfsd` on PATH. Build both PackFS commands from the same checkout.
Place the five repositories under their short names in a common directory.
Fetch the pinned commits and their first parents. Use a fresh private scratch
directory outside the repositories. The runner requires 6 GiB free. Set
`$common` to the arguments `--scratch <scratch> --repos <repo-parent>`
and add `--fastsh <executable>` to reproduce the wrapper. Each `--bin`
adds a directory to the tool search path. Use a new label for a repeat.

```sh
python bench/compare_projects.py $common --prepare
python bench/compare_projects.py $common --label ops --projects base-go --extra
python bench/compare_projects.py $common --label bulk --projects codex-tar durabletask-python skill-cli toolworker
python bench/compare_projects.py $common --label scale --scale --projects codex
python bench/compare_projects.py $common --label live --projects skill-cli --live
python bench/compare_projects.py $common --label repeat --scale --projects codex --tools juicefs packfs
python bench/compare_projects.py $common --label solo --projects base-go --extra --tools kopia restic juicefs rclone packfs
python bench/compare_projects.py $common --label workers --juicefs-check 10
python bench/compare_projects.py $common --model
```

Run each command to completion before starting the next one to reduce
contention. The runner saves JSONL in scratch. The paired check records
individual write failures and continues. Read `exitCode` and `matches` in
`workers.jsonl` to judge the results. On a JuiceFS sync failure,
check `sync-error.log` in the failed case directory. This diagnostic was
added after the first Codex run. The runner removes successful test
stores unless you specify `--keep`. Remove the scratch directory after
saving the results. The backup passwords exist only in the runner's
environment. The retained benchmark data contains no source files.

## Repeat the measurements

### Prepare a pinned input

Use Python 3.11 or later, Git, and the Go toolchain from the [guide](user-manual.md).
Install the [Python dependencies](../bench/requirements.txt) in a virtual environment.
Set `repos` to the parent of your local repositories. Set `scratch` to an existing
directory with at least 8 GiB free. The large file tests need at least 32 GiB.
Use a fresh output name per preparation. The examples use a POSIX shell.
On PowerShell, set each environment variable with `$env:NAME = "value"` before
running the command, then remove it after the test.

```sh
python -m pip install -r bench/requirements.txt
python bench/prepare.py --help
python bench/prepare.py skill-dir "$scratch/skill" --repos "$repos"
PACKFS_TRACE="$scratch/skill" go test -count=1 -v -timeout 3h -run '^TestGitTrace$' ./server
PACKFS_SYNC_TRACE="$scratch/skill" go test -count=1 -v -run '^TestGitDirectorySync$' ./server
python bench/report.py "$scratch/skill/metrics.csv" "$scratch/skill/sync.csv"
```

The [preparation script](../bench/prepare.py) reads the [recorded commit ranges](../bench/results/history/manifest.json).
It accepts a checkout or bare repository under the exact directory name below.
Fetch the indicated commit and enough first-parent history for the base.
The script reads Git objects without switching branches, running project code or
installing project packages. It checks both commit IDs and file counts. A failure
discards the unfinished input. The main trace files are `trace.jsonl`, `blobs`,
`tip.json` and `info.json`. Do not commit these large inputs.

| Case | Directory under `repos` | Test |
|---|---|---|
| `skill-20`, `skill-cli` | `skill-cli` | Initial subset, or 20 changes over HTTP |
| `skill-dir` | `skill-cli` | Same history with empty-directory removal for SDK sync |
| `codex`, `opencode` | `codex`, `opencode` respectively | 200 or 2,000 HTTP changes |
| `arch-1000`, `arch-200000` | `svntogit-community` | Short HTTP or long engine replay |
| `llvm` | `llvm-project` | 20 changes in a large tree |
| `llvm-plus-t3code` | `llvm-project` and `t3code` | Exactly 200,000 files at the two recorded commits |
| `flask-disk`, `flask-bos`, `flask-s3` | `flask` | Same directory input for each backend |
| `cli`, `pnpm` | None | Local synthetic directories |

The `-balanced` case names select the same Git history as the original Arch runs.
The source being tested determines the split rule. A case name does not switch
the algorithm. The test uses the disk backend unless you set `PACKFS_ENGINE=memory`.

```sh
python bench/prepare.py arch-200000 "$scratch/arch" --repos "$repos"
PACKFS_ENGINE=memory PACKFS_TRACE="$scratch/arch" go test -count=1 -v -timeout 3h -run '^TestGitTrace$' ./server
python bench/report.py "$scratch/arch/metrics.csv" --window 20000
```

For other commits use the [trace generator](../bench/history.py) directly.
Pass `--prune` for directory sync. Omit it to reproduce a file-only trace.
Use count zero and `--files` for a fixed-size initial import. Supply `--fill`
and `--fill-tip` when a second project must supply the remaining files.

```sh
python bench/history.py "$repo" "$scratch/trace" 20 --tip "$tip" --prune
```

### Capacity and CLI checks

The [capacity tests](../server/limits_test.go) need a local filesystem with hard
links. The `pnpm` fixture uses 400,000 dependency names and one source file.
The separate `cli` fixture creates 10,500 independent files. Run the CLI against
a disposable local server with an empty root. See the [setup](user-manual.md#run).

```sh
python bench/prepare.py pnpm "$scratch/deps"
PACKFS_STRESS="$scratch/deps" go test -count=1 -v -timeout 40m -run '^TestStress$' ./server
PACKFS_FULL_DIR=1 go test -count=1 -v -timeout 40m -run '^TestFullDirectory$' ./server
PACKFS_BLOB=1 go test -count=1 -v -timeout 40m -run '^TestHugeBlob$' ./server
PACKFS_BLOB=zip64 go test -count=1 -v -timeout 40m -run '^TestHugeBlob$' ./server

python bench/prepare.py cli "$scratch/sample"
packfs sync "$scratch/sample" /sample --dry-run
packfs sync "$scratch/sample" /sample
packfs sync "$scratch/sample" /sample
printf changed > "$scratch/sample/dep0/node_modules/dep0/0.js"
packfs sync "$scratch/sample" /sample
```

### Cloud checks and reports

The default test suite skips expensive workloads and provider calls.
For cloud tests use a private test bucket with the [bucket settings](user-manual.md#storage-and-migration).
Each run writes under a unique prefix and checks cleanup. Set `provider` to
`bos` or `s3`. Use a separate command for the special name checks.

```sh
python bench/prepare.py flask-disk "$scratch/flask" --repos "$repos"
PACKFS_TEST_STORE="$provider" PACKFS_CLOUD_TRACE="$scratch/flask" go test -count=1 -v -timeout 15m -run '^TestCloud$' ./server
PACKFS_TEST_STORE="$provider" PACKFS_TEST_MULTIPART=1 go test -count=1 -v -timeout 25m -run '^TestCloud$' ./server
PACKFS_TEST_STORE="$provider" PACKFS_TEST_NAMES=1 go test -count=1 -v -run '^TestCloud$' ./server
PACKFS_TEST_STORE="$provider" PACKFS_TEST_SNAPSHOTS=1 PACKFS_TEST_GROUP_PAGES=1 go test -count=1 -v -run '^TestCloud$' ./server
python bench/report.py "$scratch/flask/$provider-sync.csv"
```

The engine writes `metrics.csv` and, in memory mode, `pages.csv`. Directory
sync writes `sync.csv` or a provider-specific CSV. Reusing a trace overwrites
that test's previous CSV. Check the Go test result before using any timings.
The [report script](../bench/report.py) checks indices, unique commits, base,
tip and change count. It prints the initial time separately. To inspect the
stored measurements without downloading projects or contacting cloud services, run

```sh
python bench/report.py bench/results/history/arch-200000.csv.gz
```
