# PackFS performance baseline

- [Run the benchmarks](#repeat-the-measurements)
- [Disk operations](#disk-backend-milliseconds) and [concurrency](#directory-and-concurrency-checks)
- [BOS and S3](#bos-and-s3)
- [GitHub histories](#github-histories) and [directory sync](#directory-sync-and-real-object-stores)
- [SDK and CLI](#sdk-and-cli) and [capacity checks](#limits-and-recovery)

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
from the SDK. PackFS still read the completed object for verification.

| Provider | Initial 64 MiB PUT | Complete and verify | Signed download | Freeze | Tail sync and stat | PackFS bytes read for update |
|---|---:|---:|---:|---:|---:|---:|
| S3 | 63.725 s | 9.414 s | 7.616 s | 7.205 s | 20.351 s | 67,114,693 |
| BOS | 35.831 s | 6.728 s | 16.998 s | 2.168 s | 9.066 s | 67,114,594 |

One successful run per provider. The first BOS PUT attempt failed at transport
level. A separate run passed. Each test checked that its object prefix was empty
after cleanup. The transfer savings apply to client bytes, not verification traffic.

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
bucket configuration from the [guide](../README.md). Run `go test -v -count=1 -run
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

## Repeat the measurements

### Prepare a pinned input

Use Python 3.11 or later, Git, and the Go toolchain from the [guide](../README.md).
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
a disposable local server with an empty root. See the [setup](../README.md#run).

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
For cloud tests use a private test bucket with the [bucket settings](../README.md#storage-and-migration).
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
