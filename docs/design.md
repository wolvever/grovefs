# PackFS design

## Ownership

```text
End user -> application (checks permissions) -> PackFS API
PackFS CLI / trusted worker ---------------> PackFS API
        |                                       |
        +--- signed PUT ---------------------> Pack / Blob
                                                |
                    HEAD -> Revision -> ordered pages
                                                |
Release      -> immutable source.zip + page index
                  |           |             |
               Builder      Sandbox      Evaluation
```

One deployment uses one backend and one trust domain. Each owner and resource has a
separate root. Derive it with `OwnedRoot`. Never expose the backend token to a tenant.
The API server stores no source state. SDK users do not supply Git data or maintain a manifest.
The application owns version numbers and tags. A revision identifies one working tree state.
An archive identifies a portable copy of the complete root. Reusing a revision across builds
does not require a new upload. No caller maintains reference counts.

## Storage layout

The server hashes `X-Grove-Root` to choose the object prefix. An authenticated
caller can select any root. The upstream service must check ownership and access
before it forwards a request. No stored object key contains a user file name.

```text
grovefs/v1/<root-hash>/
├── head                         retained revision IDs and request receipts
├── history/<id>                 immutable blocks of older receipts
├── gc/<id>                      first observed times for unreachable keys
├── views/<revision>             ordered page map and entry counts
├── pages/<page-id>              file and directory entries
├── uploads/<upload-id>/
│   ├── ticket                   plan, expiry and provider upload IDs
│   ├── <index>                  ZIP pack, single PUT or disk staging part
│   ├── <first-index>.blob       complete multipart file
│   ├── <id>.blocks              disk chunk recipe
│   └── <id>                     immutable disk pack
└── archives/arc-<revision>/
    ├── source.zip               complete source tree
    ├── source.zip.idx           sorted entries with ZIP offsets
    └── source.zip.meta          page map and archive publication record
```

A reader resolves a working revision through `head`, finds the first page
whose maximum path covers the requested name, and reads the listed byte ranges.
An archive reader starts at `source.zip.meta`. A path such as `/src/main.go`
can refer to different bytes in different revisions. Multiple revisions may
share the same page or payload. A pack alone does not specify a complete tree.

The default server budgets 64 MiB for immutable data. It charges decoded
pages by estimated memory use. It reuses a decoded head only after
matching its full content hash. Immutable revision views share decoded
metadata. Each transaction copies the counters and page descriptors.
The disk store hashes the head once and reuses that hash for conditional
writes and cache lookup. S3 and BOS keep the provider ETag separate.
Readers share immutable history entries. Each commit builds its own history.
Each cached page has a lookup map and a sorted slice. A list request
searches for the first row after its cursor and copies only matching rows.
A writer clones the map and drops its sorted slice before the first edit.
Pending edits use a sorted scan until the next revision is published.
A file read up to 1 MiB can reuse verified bytes by immutable storage range
and digest. Clients need no special headers for this. Concurrent requests
for the same object range share a read. A scan can fetch six pages in parallel.
The files endpoint decodes just the public File fields. It searches the
page boundaries for the directory prefix and cursor, then reads up to six
pages at a time. The cache retains sorted File slices without segment lists
or per-entry lookup maps. A grouped listing shares one bounded object read
across page ranges. Point reads still fetch the specific range. Every API
page checks the head so a cached result cannot extend revision retention.
The server always reads the current head from storage. A local cache miss does
not require coordination between nodes.

## Publication

1. The SDK lists a fixed revision, inventories local names, then hashes regular files
   with eight workers by default. Windows can use up to 16 workers on initial
   scans of 1,024 or more entries. It compares paths, digests and modes.
   On an empty root with automatic scan settings, the SDK counts regular
   files first. For up to 512 files the inspection pool computes the hashes.
   Above 512 files it can hash the next batch of small files while it
   encodes the current batch. A caller-specified scan limit,
   a prepared inventory and a dry run keep the separate scan.
   A no-change sync returns that revision. A normal sync enumerates local names.
   With `Options.CacheDir` it reuses hashes for stable file metadata and applies
   `/changes` to a cached remote listing. A missing revision or invalid index
   causes a fresh listing. Use `Verify` to bypass both caches. The index is
   disposable. A cached push checks the remote revision, unique paths, modes,
   digests and local stamps. An exact match skips the second path map and
   the index rewrite. It cannot detect edits that preserve all recorded metadata.
   A targeted single-file sync reads the applicable index pages.
   The SDK can infer a directory for the root and for a listing with descendants.
   An empty listing below the root still needs a stat call to distinguish
   a file, an empty directory and a missing path.
2. The SDK groups files up to 1 MiB into ordinary ZIP packs with at most 10,000 entries
   and a 64 MiB limit. Each larger cloud file gets one object. The SDK computes SHA-256
   for the file and its transfer parts in the same pass. It retains up to 32 MiB of
   ZIP buffers across the plan, including unused space in the last chunk of
   each pack. Packs with up to 512 entries use fast Deflate. Larger packs
   use the standard Deflate level for better compression. Separate encoder
   pools keep that choice stable across retries. Files under 256 bytes stay
   uncompressed. Up to eight workers read files again, check the planned hashes
   and compress them. A batch holds up to 256 entries and 4 MiB of input,
   including one extra byte per file to detect growth. One writer emits
   entries in path order so retries keep the same digest. Compression state
   and input scratch space use additional memory. If a pack exceeds the
   remaining budget, the SDK discards its buffered bytes. It rebuilds and
   checks one such pack at a time for transfer. A ticket allows 10,000 parts.
3. A ticket specifies the base, scope, path changes and expected object hashes.
   It expires in one hour. The server chooses unique immutable keys under `uploads/`.
   By default, the cloud client sends a ZIP pack or a file up to 64 MiB with a signed create-only PUT.
   Larger files use [multipart upload](#multipart-upload). Disk clients use service PUTs.
   ZIP packs, standalone files and multipart sections share a transfer limit
   of four by default, with a maximum of eight. On a failed transfer, stop
   scheduling new work. Let other active PUTs finish and record their results
   in the local progress file. Only replayable parts get automatic retries.
   Never attach the service credential to a signed URL.
4. Commit checks ZIP names, types, offsets and size limits before opening
   entries. Up to eight workers check the inflated sizes and CRCs and compute
   SHA-256. The transaction inserts entries in archive order after all workers
   succeed. Native and independent clients use the same checks.
   Single PUTs require a full read. For multipart files, see
   [multipart verification](#multipart-verification).
   A page contains up to 512 ordered entries. Each entry points at a slice of a pack
   or a whole file object. Readers also accept older lists of segments.
   Up to four independent writes store the changed pages. All must succeed
   before the server writes the revision view. With `-group-pages`, up to
   eight pages share one immutable object. The writer starts another object
   before a group exceeds 1 MiB. A single larger page stays separate.
   Grouped writers also try zlib on each JSON page from 4 KiB to 8 MiB.
   A smaller frame starts with `PFZ1`. Readers accept plain JSON and
   check the frame checksum, decoded length bound and end of input.
   Old servers cannot read compressed pages. A flag change affects new
   writes only. Roll out the reader before enabling the writer.
   The key, byte offset and length identify each page for reads, diffs,
   archive references and garbage collection. A zero length denotes a
   complete object. Collection keeps the object while any range is live.
   See the [upgrade procedure](user-manual.md#grouped-metadata).
   The initial load fills pages. When an existing leaf overflows, split it into
   evenly sized pages. A 513-entry leaf yields 257 and 256 entries. A revision contains a full
   page map. Reading a revision requires no journal, SQL database or parent traversal.
5. Publish with an ETag conditional write to the root's `head`. A stale base or racing
   writer gets HTTP 409. Disk mode uses an interprocess lock around the head check and
   replacement. Windows also holds this per-root lock while reading the head
   because open readers can block the rename. S3 and BOS use conditional PUT.
   All nodes must share credentials, prefix,
   retention and trusted time. The head records request fingerprints with retained revisions.
   Retry the same ticket or operation and token to recover a lost response. A different
   input with the same token conflicts. After expiry check the current revision before retrying.

The head retains the latest 512 revisions by default. `-keep` accepts 1 through 4096.
`packfsd -gc /project` uses the same storage settings. It walks retained views, marks
shared pages once and changes the head generation conditionally before it deletes anything.
It ignores objects younger than two hours. A first pass records unreachable keys.
A later pass must find them unreachable again after at least 24 hours.
The head stores recent receipts and references immutable blocks of 32 older receipts.
Upgrade all nodes before accepting writes. An old writer could discard those references.

`packfsd -compact /project` merges sparse pages and rewrites packs with less than
50% estimated live data. It considers up to 256 MiB of source packs per run.
It verifies file hashes and publishes one maintenance revision if data moved.
It can lose a race with a writer. Retry after a conflict. Retained revisions
keep their old packs until they expire and collection runs.
`packfsd -archive-refs /project` lists archives used by retained working trees.
Check these and all external owners before deleting an archive.
Version archives have separate lifetimes.
Working-tree GC never deletes archives. Clean up unused exports with a controlled bucket
maintenance process after checking business references. Do not assume a bucket DELETE
purges previous object versions.

## Multipart upload

```text
SDK          PackFS node A       S3 or BOS             PackFS node B
Begin   ---> create upload -----> upload ID
        <--- ticket + signed PUTs
PUT 2   ------------------------> part 2
PUT 1   ------------------------> part 1
Commit  -----------------------------------------------> read ticket
                                  list parts <---------- if receipts are incomplete
                                  complete   <---------- use provider ETags
                                  GET or HEAD ---------> verify before publication
        <----------------------------------------------- publish revision
```

Group one file's parts together in the request. Each part repeats the same
`file` metadata and includes its own size and SHA-256. The last part can be
shorter than 5 MiB. All others must be 5–64 MiB. A ticket uses zero-based
indexes. Each provider upload starts at part 1. PUTs can arrive in any order.
Retry a part with the same target before completion. Only the server completes
an upload. The SDK uses four parallel part transfers by default, up to eight.
It retries transient multipart failures up to three times. It saves completed
part numbers and ETags in a local progress file without signed URLs. Resume
requires an unexpired ticket and the same upload plan. With `reuse`, the server
copies matching parts with the same stride from the base object at the same offsets. It
returns `copied` instead of a PUT URL for each copied part.

The committing node combines client ETags with receipts for copied parts.
If receipts are incomplete, it lists provider parts and checks their sizes
and numbers. It completes the upload with a
create-only condition. A retry can find an existing object after a lost
completion response. A checksum error leaves the head unchanged. Use a new
ticket for a bad sealed object.
A successful retry with a retained receipt skips completion and verification.

The SDK allows up to 30 minutes for commit and archive creation. Shorter
caller deadlines and HTTP timeouts still apply. The upload must finish
validation before its one-hour ticket expires.

If ticket creation fails or the base is stale at commit, the server tries to
abort outstanding parts. Configure the bucket to
abort abandoned multipart uploads after the one-hour ticket lifetime. Allow
the service to start uploads, upload and list parts, complete and abort.
Root GC removes unreferenced completed objects after its grace period.

### Disk storage and repeated blobs

With the disk backend, the server selects the storage format. Writers can
use the CLI, the SDK or plain HTTP. Blobs from 8 MiB to 8 GiB use the
following layout inside an upload. Smaller files and larger streams keep
the whole-file path. This bounds the maximum recipe size. ZIP packs keep
their existing format. S3 and BOS keep a single directly readable object.

```text
Entry → <id>.blocks → range in compressed pack A
                    → range in compressed pack B
                    → reused range in pack A
```

The verifier checks the original parts and full SHA-256 while it feeds
a rolling chunker. Boundaries range from 64 KiB to 1 MiB. Each chunk has a
SHA-256. The boundary hash shifts left by one bit per byte. Only the last
64 bytes affect its value. The writer starts computing that hash 64 bytes
before the minimum chunk size. It still hashes every chunk with SHA-256.
The server reuses equal chunks in this file and its previous
version at the same path. New chunks use DEFLATE when smaller and share
packs up to 8 MiB. For aligned ustar headers, the recipe saves the original
20 bytes of timestamp and checksum and their positions. It clears those
bytes only in the chunking buffer. The reader restores them exactly.
A false header match is reversible. The header list is bounded.

Every recipe references immutable pack ranges directly. Reads check each
chunk and restore the original byte stream for downloads, ZIP exports and
frozen archives. Recipes can reuse only data reachable from the original
head. Collection follows every retained recipe. The head compare-and-swap
prevents a writer that raced with collection from publishing stale references.
Staging parts stay until publication. Reserve room for both staging and
new encoded data. A rewrite still transfers the changed file to the server.
The disk format does not implement client-side chunk negotiation.

Drain outstanding uploads and upgrade all nodes before enabling writes.
Older servers cannot read the block recipes or trace the packs during
collection. New servers continue to read plain objects and old ZIP packs.

The default SDK part size is 64 MiB. `Options.PartMiB` accepts 5–64 and
increases for files that need more than 10,000 parts. Each ticket still has
a total limit of 10,000 parts. The server derives the stride from the plan.
Older segments with no recorded stride use 64 MiB. The prefix checkpoint
optimization below applies only to that default stride.

### Multipart verification

The default policy verifies each part and the SHA-256 of the complete file.
The server also computes IEEE CRC32 for future ZIP exports. Provider ETags
identify uploaded parts. They do not establish the whole-file SHA-256.
[S3 multipart SHA-256](https://docs.aws.amazon.com/AmazonS3/latest/userguide/checking-object-integrity-upload.html)
is a composite checksum. ZIP needs CRC32, which differs from CRC32C.

For a first upload the server streams the object once. For aligned files it saves
one private SHA-256 and CRC32 checkpoint before the last part. A later commit can
resume at that offset only if the server copied every preceding 64 MiB part from
the same immutable source at the original offset. It reads through EOF and
checks the remaining part hashes, length and full digest. A changed prefix,
missing checkpoint or incompatible hash encoding causes a full read.

**Trusted writers only.** Set `-trust-client-sha256` on every node to opt into
the provider path. This policy accepts the writer's SHA-256 values for files
and parts. CRC32 detects transfer errors. It cannot authenticate a writer.
Do not enable it for untrusted uploads, including requests forwarded from users.
Files verified this way carry `"verification":"crc32"` in listings and stat.
Streamed responses include `X-PackFS-Verification: crc32`. The SDK still checks
SHA-256 during sync to a local directory. Switching the flag off does not
revalidate earlier revisions.

When a ticket advertises `providerCRC32: true`, the SDK sends an unsigned
32-bit IEEE CRC per file in `POST /uploads/{id}/commit`. The keys are zero-based
indices of the first part of each file in the ticket, including copied parts.
For a file starting at index 0, a commit can use `{"crc32":{"0":2643262407}}`.
The SDK calculates CRC32 in the same pass as the SHA-256 values.

- [S3](https://docs.aws.amazon.com/AmazonS3/latest/API/API_CompleteMultipartUpload.html)
  uses `CRC32` and `FULL_OBJECT` at initiation, then the Base64 big-endian
  checksum and expected object size at completion.
- [BOS](https://cloud.baidu.com/doc/BOS/s/Nkc5vzayc) uses the decimal
  `x-bce-content-crc32` value at completion. See the
  [BOS SDK](https://github.com/baidubce/bce-sdk-go/blob/v0.9.280/services/bos/api/multipart.go).

After completion PackFS reads provider metadata with HEAD. For encrypted S3
objects, check the [HeadObject permissions](https://docs.aws.amazon.com/AmazonS3/latest/API/API_HeadObject.html)
for checksum mode. Only a matching
length and full CRC32 allow publication without a payload GET. A mismatch
rejects the commit. Missing checksum metadata or an older client without a CRC
uses strict verification. A failed HEAD prevents publication. Retry the same
ticket after a transient failure. Disk storage, single PUTs and ZIP packs keep
their original verification rules.

## Failure handling

| Condition | Observable state | Caller action |
|---|---|---|
| A PUT fails or the ticket expires | Uploaded parts alone never change the head. | Check the current revision. Request another ticket for expired uploads. |
| Two nodes publish from the same base | The conditional write selects one head. The other writer gets HTTP 409. | Read the winner, reconcile the changes and use a new base and token. |
| A commit response is lost | The retained receipt identifies the operation. | Retry the same unexpired ticket. Check the head if the receipt has expired. |
| Archive creation stops before the metadata write | There is no readable archive yet. | Retry with the same retained working revision. |
| A checkout stops midway | Some local paths can already have new content. | Retry the pinned revision or switch to a fresh directory. |

Use the [migration procedure](user-manual.md#storage-and-migration) to move files
between FileStore and PackFS. Each system keeps its own IDs and revision history.

## Capacity checks

- A root holds at most 200,000 regular files and 200,000 directories. The view
  stores both counts. New names increment them. Replacements keep them unchanged.
  Moves remove the old name first. An older view with no counters needs a single
  inventory on its first change to the number of entries.
- `POST /uploads` accepts an optional positive `fileCount` for the uploaded files.
  It excludes directories, removals and additional parts of the same file.
  The server rejects an excessive count before issuing upload targets.
  Omitted or zero counts still require a full check at commit.
  The server checks all ZIP entries and distinct blob paths, then the resulting root.
  HTTP 413 indicates an exceeded resource limit. A mismatched declared count gives
  HTTP 400. Neither case publishes a revision. Unpublished objects follow normal GC.
- A request has at most 10,000 parts. The theoretical single-file limit from that
  budget is 625 GiB. Upload expiry, available space, and request size can impose
  lower limits. A changed large file requires all its parts. ZIP import limits
  total expanded size to 64 GiB. The in-memory Seed helper accepts 64 MiB of input.
- Logical paths are absolute UTF-8 strings up to 2,048 bytes including the initial
  slash. ASCII controls, backslash, colon, empty segments, dot and parent segments
  are invalid. Cloud keys contain a root hash and generated IDs. Client paths are
  metadata. Local filesystem rules still apply during checkout.

## Archive and checkout

ZIP import validates the selected paths, follows no links and counts implicit
parent directories. The SDK uses the archive as its source for files up to
1 MiB. It stages larger files under private temporary names for random access
and multipart retries. It deletes the temporary directory on return. Both
sources use the same comparison, packing and commit code as directory sync.

`POST /archives` fixes a retained revision. It writes `source.zip`, a range-readable
`source.zip.idx` and a small `source.zip.meta` page map, in that order. The last write
publishes the archive. Retry the same revision after an interruption. Read and compare
the archive with the same SDK paths as a revision. The root archive is independent of
the live packs. Deleted paths and overwritten bytes are excluded.

The cloud writer checks each reusable local header against the normalized filename,
method, CRC and sizes. Only adjacent valid records may share a copy range. A rename,
gap or changed entry breaks the range. BOS uses a conservative 128 KiB threshold,
S3 uses 5 MiB. The writer copies large file ranges in chunks of up to 1 GiB.
Short runs and headers go into
a local temporary stream. Go's ZIP writer counts the copied spans and emits the central
directory. The service uploads the remaining bytes and completes the multipart object
with a create-only condition. Small archives use one PUT. A failed multipart request
attempts to abort. Disk mode and ad hoc exports use raw compressed entries directly.

`Client.Direct` returns a signed GET valid for ten minutes for a whole cloud
file object or a complete frozen archive. The URL permits a full download and
byte ranges across upload boundaries. `Client.Download` uses the URL automatically.
After an unexpected EOF with a known length and a strong ETag, the SDK can retry
twice from the next byte. It accepts only a 206 response with the same ETag,
matching length and exact remaining byte range. On failure discard partial output.
Disk files, ZIP entries and older multi-object files use the PackFS stream.
A client never gets a URL for a pack that contains other files.
A sparse pull requests individual files or ZIPs with up to 10,000 selected names
and at most 1 MiB of path bytes per SDK batch.
PackFS combines nearby byte ranges within an 8 MiB window. It never signs the
underlying pack. Exclusions disable the full ZIP shortcut. A dense pull can
use a complete ZIP. Large files use individual downloads unless the full
frozen archive is selected. The SDK verifies each selected file digest.
The client creates parent directories first. A bounded pool hashes and
writes different files in parallel. Workers reuse fixed-size copy buffers
when extracting ZIP entries. A new checkout uses a private sibling
directory and publishes it by rename after every digest passes. For an
existing destination each file uses an atomic replacement. A failed pull
can leave the existing tree partially updated. A ZIP response up to 8 MiB
stays in memory. Larger responses spill to a temporary file.

Watch batches file events every 100 ms. With delete enabled, a missing
leaf must be a regular file at the pinned base before the SDK removes it.
Directory changes, uncertain events and overflow require reconciliation.
The watcher verifies all files at startup, on reconciliation and every 15 minutes.
An idle 100 ms tick makes no request.

## HTTP contract

`HEAD` is available for file stat and download. Normal GET and HEAD requests
for metadata and verified files return a private ETag. A matching
`If-None-Match` returns 304 only after checking access, revision retention
and path existence. Writer-supplied digests do not serve as file validators.
The SDK uses `format=auto` to request a single GET. If a signed URL exists,
the server sets `X-PackFS-Transfer: direct` and returns a JSON target with
`Cache-Control: private, no-store`. Otherwise it returns the bytes. A
plain GET never requires signed-URL handling.

All routes are relative to `/api/v1`. Supply `Authorization: Bearer …` and
`X-Grove-Root`. Use normalized absolute paths without a trailing slash except `/`.
JSON write requests accept `base` and `clientToken`. Pass a different token per
logical operation. A revision ID is local to a root. `0` is the initial empty tree.

| Method | Path | Input and result |
|---|---|---|
| POST | `/uploads` | Path, parts, optional fileCount, directories, remove and overwrite. Returns uploadId, expiry, ordered targets and optional providerCRC32. |
| PUT | `/uploads/{id}/{part}` | Zero-based part number. Use this route only when the target URL is empty. |
| POST | `/uploads/{id}/resume` | Repeat the upload plan to renew targets before the original expiry. |
| POST | `/uploads/{id}/commit` | Optional `etags` by part and `crc32` by first part of each multipart file. Atomically publishes a revision after validation. |
| POST | `/downloads` | Supply path, revision and paths. Returns a ZIP relative to path. |
| GET | `/files` | Recursive path listing. Supply limit 1–10000, cursor and the first page's revision for the next page. |
| GET | `/files/stat` | Path and optional revision. Returns type, size, mode and digest. |
| GET | `/downloads` | Path and optional revision. File bytes, directory ZIP, or signed URL negotiation with `format=direct` or `format=auto`. |
| POST | `/files` | Path and directory flag. Create an empty file or directory. |
| DELETE | `/files` | Path, base, clientToken, recursive and contentsOnly query fields. |
| POST | `/files/move` | Move path to a new destination in the same root. |
| POST | `/files/copy` | Copy from path to `to`. Set revision and overwrite for restore. |
| GET | `/revisions` | Retained revisions, newest first. |
| GET | `/revisions/{id}` | Revision metadata or archive metadata. |
| GET | `/changes` | Compare since with revision, optionally under path. |
| POST | `/archives?revision={id}` | Create or reuse a portable ZIP. Use its `arc-` ID for checkout. |

HTTP 400 indicates invalid input, 401 invalid credentials, 404 an unavailable path or
revision, 409 a conflict and 413 a capacity limit. An interrupted stream must be discarded.
See [wire types](../sdk/types.go), [HTTP implementation](../server/server.go)
and [measurements](perf.md).
