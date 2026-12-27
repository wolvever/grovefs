# PackFS performance

[Latest comparison](#latest-comparison) · [HTTP](#http-stat-and-read) ·
[Checkouts](#directory-checkout) · [TAR history](#tar-history) ·
[All operations](#operations-on-base-go) · [Watch](#watch-and-sync) ·
[Method](#repeat-the-comparison) · [Earlier tests](#earlier-measurements)

## Latest comparison

Local Windows runs on 2026-12-27. Smaller values are better.
The [new observations](../bench/results/optimization.jsonl) and [earlier peer runs](../bench/results/compare-operations.jsonl)
use the same [pinned Git trees](../bench/results/compare-fixtures.jsonl).
All new runs used loopback HTTP and a disk backend. Earlier BOS and S3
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

## Watch and sync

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

The remaining sections report the original builds. Use the latest tables
above for the current read, checkout, sync and disk storage paths.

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
