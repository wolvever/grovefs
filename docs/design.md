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
On S3 and BOS the bucket holds the authoritative metadata and file bytes.
A replacement server needs the same backend, prefix and access settings.
Memory caches, the SDK index and temporary staging files are disposable.
No server database, local journal or background index is required to recover a root. SDK users do not supply Git data or maintain a manifest.
The application owns version numbers and tags. A revision identifies one working tree state.
An archive identifies a portable copy of the complete root. Reusing a revision across builds
does not require a new upload. No caller maintains reference counts.

The [HTTP v2 API](#http-v2) is the default for the CLI and Go SDK.
The caller selects the API once, when creating the client. The CLI flag
or SDK option overrides `PACKFS_API_VERSION`. See [API selection](user-manual.md#choose-the-api-version).
The API version does not select the storage prefix, metadata format or stream format.

## Revisions, snapshots and branches

```text
working head  ──► r3 ──parent──► r2 ──parent──► r1
                                 ▲
snapshot "tested" ───────────────┘
restore r2   ──► r4   (parent r3, same immutable page map as r2)
```

- A revision records the files at one point. A checkout or evaluation reads that ID directly.
- Only the v1 test API exposes named snapshots. A snapshot keeps a name and
  one immutable revision ID in the root head. It protects
  that view, its pages and their payloads from collection. It adds no payload copy.
  A name can only be removed with its expected revision. A deleted name can be used again.
  A root can hold up to 128 names. Normal history and the token retry window stay bounded.
- A root restore publishes a new revision with the chosen page descriptors and counts.
  Work scales with the page map. The parent stays the previous working head. A subtree
  restore edits the affected paths. An archive remains the portable ZIP for external readers.

[Apache Iceberg](https://iceberg.apache.org/spec/#snapshot-references) distinguishes
fixed tags from branches that advance. [OpenZFS](https://openzfs.github.io/openzfs-docs/Basic%20Concepts/Datasets/Snapshots%20and%20Clones.html)
creates writable clones from read-only snapshots. [LayerFS](https://github.com/Ephemeral-AI-Lab/layerfs/blob/3d23832/engine/crates/layerfs-persistence/src/history/graph/branch.rs#L564-L622)
has a separate branch operation. PackFS keeps one writable head. An isolated
sandbox can check out a snapshot locally and submit its edits against that revision.

If independent writers later need server-side branches, store a base and a tip per
name. Retain both, condition each update on the old tip and publish to the working
head only when it still matches the base. If it advanced, return a conflict.
That extension needs its own retention and retry rules. No branch API exists today.

## Storage layout

The server hashes `X-PackFS-Root` to choose the object prefix. An authenticated
caller can select any root. The upstream service must check ownership and access
before it forwards a request. No stored object key contains a user file name.

```text
packfs/v1/<root-hash>/
├── head                         recent receipts, history blocks, named snapshots and GC state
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

### Metadata contract

Disk, S3 and BOS use the same UTF-8 JSON records. No database or per-file
transaction log is required. The prefix version and the record format are independent.
The [codec](../internal/tree/metadata.go) and [fixtures](../internal/tree/metadata_test.go)
define the field names and the legacy read path. Here is one head with a snapshot.

```json
{
  "formatVersion": 1,
  "history": {
    "recent": [
      {"revision":"4da11b5c66e54b57ba684617a6c4d009","parent":"0","createdAt":"2026-12-01T10:00:00Z"}
    ]
  },
  "snapshots": {"tested":"4da11b5c66e54b57ba684617a6c4d009"}
}
```

| Record | How to read it |
|---|---|
| `head` | Read the first recent receipt for the current revision. Older `history.blocks` hold key, count and lookup prefixes. Check the full ID or token after a prefix match. `epoch` and `candidates` coordinate collection. |
| `views/<revision>` | Validate the revision ID. Read `counts` when present and the ordered `pages` array. Each page has an inclusive maximum path and can include a minimum, start offset and byte length. |
| `pages/<id>` | Read a JSON array or a bounded `PFZ1` frame containing that array. A file lists immutable byte ranges. A directory holds no file bytes. |
| `uploads/…/*.blocks` | Read the ordered block recipe, byte ranges, SHA-256 and optional reversible TAR header data. Only the disk backend writes these. |
| `history/<id>` | Read the immutable JSON receipt array. Retention can shorten the visible count in the head. |

New heads and views use `formatVersion: 1`. New disk recipes use
`formatVersion: 2`. Readers accept unversioned records and version 1
recipes. A write upgrades the head and writes new records as needed.
Existing pages and old views can stay in place. A missing lower page bound
makes a prefix scan read conservatively. Diff checks the exact path and the
descendant prefix on both views. It skips identical ranges, even in grouped objects.

The optional `lastEdit` field in a view is the one-based index of the
leaf changed by a single replacement. Zero or absence means no hint.
A writer compares it only to the leaf it just changed. It never uses the
hint to find data. Another writer can continue on a different node with
an empty cache. Dropping the hint only delays the small split.

### Upgrade rules

- A reader must accept mixed page sizes within the 512-row limit. It
  identifies JSON or a compressed frame from the bytes. Reject unknown
  frame identifiers. Never infer a codec from the configured writer.
- Keep optional fields safe to ignore or discard. Change `formatVersion`
  before introducing a required field, different reference interpretation
  or publication rule. Readers and collectors reject unsupported versions
  before using a record. Keep a fixture for each supported version and a
  test that rejects an unknown version.
- For an incompatible change, deploy readers, recovery and collection
  tools first. Stop older writers before enabling the new writer.
  Write new immutable records and publish their view with the usual
  conditional head update. Leave retained revisions intact. Roll back
  to a binary that understands all retained formats, or restore a complete
  backup to another root. See [operator steps](user-manual.md#storage-and-migration).

### Recovery and integrity

The only mutable publication record for a root is `head`. Preserve its exact bytes
together with the immutable objects reachable from the same point in time.
A failed conditional write can leave an unpublished view. Picking the newest
object would make an uncommitted change visible.

The [maintenance code](../internal/tree/maintenance.go) uses one traversal for
checking, recovery and collection. It bypasses memory caches and follows retained
receipts, snapshots, page ranges, archive references and disk chunk recipes.
It validates page order, sizes, bounds and available counts. It compares the sum
of recipe block sizes with every referring segment. One paginated prefix listing
checks the presence of referenced objects. It avoids a separate request for each
file. This check does not read all payloads or prove that their bytes are correct.

- `-check` reads metadata without a startup write probe. A changed head during
  the check returns a conflict. Retry on a stable root.
- `-gc` requires published history and a complete traversal. It checks the
  previous candidate file before replacing the head. A validation or publication error stops deletion.
- `-restore-head` accepts a trusted saved head for a missing root. It verifies
  all reachable references, discards the old deletion schedule and publishes
  a fresh generation with a create-only write. It cannot replace an existing head.
- When a head read returns missing, check the `views/` prefix before
  returning an empty tree. Existing views indicate a lost head. Stop and
  inspect the root. Never promote an orphan view. A frozen archive can
  still be read by its archive ID through its independent index.
- For a new root, store the pages first. Then create an empty head with a
  unique epoch before writing the first view. This head has no revision.
  The first revision still requires a conditional head replacement. A
  retry can safely use an empty head if publication stopped after staging
  the view. Check and collection require a published revision.

See [recovery steps](user-manual.md#recover-a-root) for the operator procedure.

### Metadata backup format

The [maintenance commands](../cmd/packfsd/maintenance.go) own local files
and flag validation. The [tree backup code](../internal/tree/backup.go)
selects reachable objects with the same traversal as collection. The
storage adapter owns create-only writes and the backend's head condition.
No HTTP endpoint can restore a root.

The ZIP contains the original head, retained views, complete page objects,
history blocks, referenced chunk recipes and any archive index referenced
as a page. Its `packfs.json` manifest records format version 1, the storage
root and each member's SHA-256. Metadata members use ZIP Store so the
validator can read ranges without extraction. The envelope has its own
version. The stored head, view, page and recipe formats are unchanged.
The manifest limit is 64 MiB. Payload objects, independent frozen archives,
uncommitted uploads and the GC schedule are outside this backup.

Backup reads the head again before closing the ZIP. A different storage
condition invalidates the result. Restore validates the manifest and
members, reads all retained metadata from the ZIP with caches disabled,
and checks the destination for matching objects and payload presence.
It fills missing metadata using create-only writes. With a missing head
it publishes a new generation last and drops the old collection schedule.
An existing head must name the same history and pins. It stays unchanged.
An interrupted repair can leave immutable objects. Retry with the same
backup while writers and collection remain stopped.

## Publication

1. The SDK lists a fixed revision, inventories local names, then hashes regular files
   with eight workers by default. Windows can use up to 16 workers on initial
   scans of 1,024 or more entries. Each directory worker reads up to 256
   entries at a time and merges local batches. The SDK sorts changes before
   publication. A user filter or a single scan worker keeps lexical walk order.
   The SDK compares paths, digests and modes.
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
   use DEFLATE level 6 for better compression. Separate encoder
   pools keep that choice stable across retries. Files under 256 bytes stay
   uncompressed. The SDK reads files again, checks the planned hashes and
   compresses them. Packs of up to 512 entries use at most eight workers and
   batches of up to 256 entries or 4 MiB. Larger packs use batches of up to
   1,024 entries or 12 MiB and up to 10 workers. Large batches with at
   least 32 files also respect the Go process CPU limit. Three readers can
   hash the next batch while these workers compress the current batch.
   Each limit includes one extra byte per file to detect growth. In large
   packs the workers take the largest files in a batch first. One writer
   emits entries in path order. Retries with the same SDK build, plan
   and inputs keep the same digest. A change of encoder or Go version can
   change the ZIP bytes. The SDK keys the local upload journal by the plan,
   including part digests. A different plan needs a new ticket. Reusing a
   committed token with a different plan returns HTTP 409 while the server
   retains that receipt. Compression state and input buffers use extra memory. If a pack exceeds the
   remaining budget, the SDK discards its buffered bytes. It rebuilds and
   checks one such pack at a time for transfer. A ticket allows 10,000 parts.
3. A ticket specifies the base, scope, path changes and expected object hashes.
   It expires in one hour. The server chooses unique immutable keys under `uploads/`.
   By default, the cloud client sends a ZIP pack or a file up to 64 MiB with a signed create-only PUT.
   Larger files use [multipart upload](#multipart-upload). Disk clients use service PUTs.
   A disk PUT hashes each part while writing a private temporary file.
   It publishes the part only after EOF, length and SHA-256 verification,
   sync and close. A rejected upload cannot replace a previously stored part.
   ZIP packs, standalone files and multipart sections share a transfer limit
   of four by default, with a maximum of eight. On a failed transfer, stop
   scheduling new work. Let other active PUTs finish and record their results
   in the local progress file. Only replayable parts get automatic retries.
   Never attach the service credential to a signed URL.
4. Commit checks ZIP names, types, offsets and size limits before opening
   entries. Up to 12 workers take the next available entry, check its size
   and CRC, and compute SHA-256. The transaction inserts entries in archive order after all workers
   succeed. Native and independent clients use the same checks.
   Single PUTs require a full read. For multipart files, see
   [multipart verification](#multipart-verification).
   A page contains up to 512 ordered entries. Each entry points at a slice of a pack
   or a whole file object. Readers also accept older lists of segments.
   A bulk import can encode four new full pages in parallel. One writer assigns
   offsets in path order. A v2 content PUT keeps up to 64 KiB in memory.
   Larger inputs spill to a temporary file. A regular file that matches
   the verified stored entry can reuse its data and still publish a new
   revision. For changed content, the payload and page writes share a
   limit of four concurrent writes. All must succeed
   before the server writes the revision view. The writer groups up to
   eight pages per immutable object within a 1 MiB limit. It can append
   pages 9 through 16 if the result stays within 512 KiB. This saves a
   read for small tails and limits how much data a sparse edit can keep
   live. A single page larger than 1 MiB stays separate.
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
   evenly sized pages. A 513-entry leaf yields 257 and 256 entries.
   Two consecutive updates to one leaf trigger a smaller split when each
   update replaces a single entry. The second update divides the leaf into
   balanced pages of at most 64 rows. The writer only applies this rule
   to grouped pages with more than 64 rows. Inserts, deletes, compaction and
   bulk edits clear the hint. This keeps scattered writes from inflating the
   page map. See the [experiment](perf.md#metadata-cost-per-edit).
   A revision contains a full page map. Reading a revision requires no journal, SQL database or parent traversal.
5. Publish with an ETag conditional write to the root's `head`. On conflict,
   look for a retained receipt with the same token and request hash. Return
   that revision on a match. Other stale writes return HTTP 409.
   Disk mode uses an interprocess lock around the head check and
   replacement. Windows also holds this per-root lock while reading the head
   because open readers can block the rename. S3 and BOS use conditional PUT.
   All nodes must share credentials, prefix,
   retention and trusted time. The head records request fingerprints with retained revisions.
   Retry the same ticket or operation and token to recover a lost response. A different
   input with the same token conflicts. After expiry check the current revision before retrying.

### Concurrent edits and content reuse

The default write requires the expected head when the caller gives a base.
`allowDisjoint` accepts only a known set of file writes or removals at an explicit
base. It excludes directory creation requests and whole-directory replacement.
At commit, compare each target and its ancestors against the current view.
Check actual ZIP names too. Independent siblings can proceed. Overlapping changes
return 409 with `base`, `head` and `conflicts`. A missing retained base returns 404.
The final conditional write still applies. It can fail if another writer wins the race.

The SDK can build a temporary SHA-256 index for up to 1,024 distinct candidate
digests in a push. It uses files already listed in the selected scope and files
sent in that upload. The server resolves a copy source from the fixed base before
deletions, or from a verified new upload. It checks the digest and preserves the
destination executable bit. Copies cannot refer to other new copies. The server
rejects writer-supplied, unverified SHA-256 sources. No storage key is accepted
from the client. Excess candidates use ordinary uploads. This option and cross-file
chunk reuse are independent. Both default to off.

`Capture` pins the upload base locally. It copies files into a private directory
or borrows an immutable mount. The caller pauses writers during staging. The
capture holds the ticket and completion in memory to retry a lost commit reply.
`ApplyBatch` encodes text changes as a single conditional upload. Both use
native sync. For v2 batch removals, the SDK sends `removeFilesOnly` with a
fixed base. The server checks the receipt first, then rejects missing paths
and directories on a new commit. A retry can recover the receipt after the
base falls outside retention. Upgrade the server before using this option.
The v1 SDK path still checks each target before it starts the upload.
The default CLI `apply` command uses `Client.Publish` for
an ordered array of revision operations. None creates a named snapshot.

### History and maintenance

The v2 history list reads the head and any retained history blocks.
It does not open the current file view. To compare two revisions, skip
shared pages and merge the two sorted sequences by path. A change cursor
resumes after the last returned path. The server checks for one more
change before it issues a cursor. Each side reads up to four pages at
once. A read error cancels the other reads in that group.

To reject deletion of a nonempty directory, find one child. Clearing
the root detaches the page map. For a subtree, drop fully covered
immutable pages and edit boundary pages. Maintain counts by counting
removed rows or recounting the retained pages, whichever has fewer
pages. A view without counts needs a recount. Older revisions keep
their page references until they expire.

The head retains the latest 512 revisions by default. `-keep` accepts 1 through 4096.
`packfsd -gc /project` uses the same storage settings. It walks recent and named views, marks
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

The example shows a native sync upload. Native paths in the following
sections are relative to `/api/v2/sync`. The [file API](#http-v2) stages one file
or ZIP and uses `POST /api/v2/revisions` to publish it.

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
use the CLI, the SDK or plain HTTP. Files over 1 MiB through 8 GiB are eligible
for disk recipes. For a single part below 8 MiB the server samples the first
8 KiB for repeated strings. It keeps the staged raw file if compression looks
unprofitable or if the new packed bytes and recipe save at most 1/32 of the
file. Multipart input always uses the recipe within this size range.
Larger streams use the whole-file path. Small ZIP packs keep their format. S3 and BOS keep a single directly readable object.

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
version at the same path. The default queue holds four compression jobs per file.
If the file is at least 8 MiB and Go has at least eight processors,
the writer can reserve four more slots. At most three writers can hold
such a reservation per process. Other writers use four slots without
waiting. A slot holds up to 1 MiB of input, encoder state and the
compressed output. The writer consumes the jobs in order. A pending
match waits for its original job and reuses that range. With `-reuse-chunks`, a temporary map also
shares up to 4,096 verified chunks across disk files in the same upload.
The map expires after commit or failure. No global index needs recovery.
New chunks use a single Zstandard frame when smaller and share packs up
to 8 MiB. A version 2 block with `codec: "zstd"` must contain exactly one
single-segment frame with no dictionary. The frame size must match the
declared uncompressed size, at most 1 MiB. Reject other codec names.
When the codec is absent, equal lengths mean raw bytes and a shorter
stored length means DEFLATE. This rule lets a revision reuse older blocks
without rewriting them. Versions 0 (unversioned) and 1 cannot specify a codec.
The client ZIP format and large cloud objects stay unchanged.

For aligned ustar headers, the recipe saves the original
20 bytes of timestamp and checksum and their positions. It clears those
bytes only in the chunking buffer. The reader restores them exactly.
A false header match is reversible. The header list is bounded.
New recipes with headers store `headerSHA256` over the ordered offset and
header bytes. Version 2 requires this digest when headers are present.
Readers check it on earlier versions when present. They reject
nonincreasing sector numbers and positions outside the reconstructed file.

A disk read decodes up to four chunks in parallel within one pack. It verifies
each chunk, restores TAR bytes and writes in order. A process-wide semaphore
limits the extra 1 MiB decode buffers to 24. A reader falls back to serial
decoding if it cannot reserve the buffers immediately. Each reader still
needs its first buffer, the pack, decoder state and recipe. The limit does
not cap total process memory.

Every recipe references immutable pack ranges directly. Reads check each
chunk and restore the original byte stream for downloads, ZIP exports and
frozen archives. A recipe can reuse bytes from the original head or from verified,
persisted packs within this upload. Collection follows every retained recipe. The head compare-and-swap
prevents a writer that raced with collection from publishing stale references.
Staging parts stay until publication. Reserve room for both staging and
new encoded data. With `--chunk-files`, the SDK computes content-defined
chunks for regular files over 1 MiB and up to 8 GiB. It asks `POST /chunks/known`
which digests the server can reuse. It uploads only missing blocks. A single
pass can compute the file SHA-256, CRC and chunk positions. The SDK limits
the saved plans to 256 MiB of source per scan. It checks source identity
before packing and verifies reread chunks. Verified scans and platforms
without reliable change times use the separate planning pass. The limit
does not change which bytes the server verifies or stores.

Drain uploads and stop collection before a disk upgrade. Upgrade all
readers, writers and collectors before resuming writes. Older servers
reject version 2 recipes and cannot trace their packs. New servers also
read older recipes, plain objects and old ZIP packs.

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
32-bit IEEE CRC per file. Native sync sends `crc32` in `POST /uploads/{id}/commit`.
Staged file writes send `completion.crc32` in the revision operation.
The keys are zero-based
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
- Native `POST /uploads` accepts an optional positive `fileCount` for the uploaded files.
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

Native ZIP import validates the selected paths, follows no links and counts implicit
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
A sparse pull requests individual files or batches of up to 10,000 selected names
and at most 1 MiB of path bytes per SDK batch.
PackFS combines nearby byte ranges within an 8 MiB window. It never signs the
underlying pack. Exclusions disable the full ZIP shortcut. A dense pull can
use a complete ZIP. Large files use individual downloads unless the full
frozen archive is selected. The SDK verifies each selected file digest.
With at least two workers it can download a ZIP selection while transferring
large files at the same revision. The ZIP request reserves one worker.
Extraction and direct writes share the configured limit. At one worker the
operations run in sequence. The SDK rejects duplicate and unexpected regular
files in a full ZIP. It records stamps from verified open file handles and
saves the disposable index only after the pull succeeds. A changed identity,
a recent modification or missing multipart checksums can require a new hash.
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

The CLI uses `Client.WriteListing` to write one JSON document in pages.
It pins the first revision and checks path order and cursor progress.
It writes the closing delimiter only on the final page.
Use `Client.Walk` to collect a typed result instead.

### Streaming selected files

For an existing directory, the SDK can apply verified files during the
storage read. It requests this mode on `POST /downloads` for selections
of at least 128 paths with two or more workers and no direct downloads.
The JSON request and revision checks stay the same. The SDK sends
`Accept: application/vnd.packfs.selection-v1`. The server returns this
media type only if all paths are regular files. It accepts a single
stored or DEFLATE pack member, a standalone raw object, or an empty
file with no object. Both the encoded and
decoded lengths must fit in 32 KiB. Otherwise it returns the usual ZIP in
the same response. `Client.DownloadSelection` continues to request ZIP.

The server emits one record per requested path in physical pack order.
All integers are unsigned and little-endian.

| Bytes | Meaning |
|---|---|
| 0–3 | Index into the request's `paths` array, starting at zero. |
| 4–7 | Length of the encoded data in bytes. |
| 8–9 | ZIP method, 0 for stored or 8 for raw DEFLATE. |
| 10 onward | Exactly the declared number of bytes. The next record starts immediately. |

The server reads the same ranges as the ZIP writer. A cache miss can
send complete records from a growing buffer. The cache shares only a
complete range. A blocked response does not delay the cache fill for
another reader. The SDK checks indices, lengths, encoding, SHA-256
and the end of the response. It takes the destination name from the
request. Missing, repeated or extra records fail the pull. The SDK
does not retry a damaged stream as ZIP.

The first group holds up to 128 records or 256 KiB of encoded data.
Ordered streams keep these limits. On Linux, if at least 96 indices in the first
128 records skip the next path, the client can group up to 1,024 records
or 1 MiB per window. It switches only with at least 512 records left.
This brings siblings from different packs together. The client
distributes siblings across up to eight workers and reuses a
parent handle for at most 32 files at a time. Each worker writes a
verified temporary file and closes it before a rooted rename. There
is no remove-then-rename step. On failure, earlier files can already
contain verified updates. The SDK saves no new checkout index.

### Incremental file checkout

A pull with an existing regular file can request a delta when both files
are over 1 MiB and at most 8 GiB. The target must have a chunk recipe.
This includes files written with `--chunk-files` and eligible files
encoded by the server. A direct object has no recipe. A frozen root
can still use its existing ZIP. The SDK avoids a full directory ZIP
when a large file can use a delta, or when selecting at most 10,000
changed names can skip more than 64 KiB.

For a pinned update of a single indexed file, the default SDK can request the
listing and the delta in one `GET /changes`. It sets `Accept` to
`application/vnd.packfs.change-delta.v1` and sends the prior file digest
in `X-PackFS-Base-SHA256`. Both revisions must be retained in the same
head. The server needs one changed file under the requested directory,
no removals, a matching base digest and a useful delta. Otherwise it
returns the normal JSON listing. Plain JSON also works with older servers.
Dry runs, verification, filters, explicit base checks, CAS checkouts and
overwrite policies use the ordinary listing request. Clients created
with `From` also use separate requests to honor custom transport limits.

The combined response is private and cannot be cached. A four-byte
unsigned little-endian length precedes the JSON listing (at most 64 KiB).
The delta below follows immediately. The SDK checks the target path and
revision, then inspects the local file. If the base changed or disappeared,
it closes the stream before requesting a replacement. A damaged stream
fails the pull. As with other streaming reads, set a context deadline
for the entire transfer. The transport's JSON call limits apply only
to non-streaming requests.

`POST /downloads/delta` takes `path` and `revision`. Send one of these
two descriptions of the local file.

- With an index, send `base` and `sha256`. The server resolves both
  revisions against one retained history. It checks the source digest
  against that path at the base revision.
- Without an index, send `chunks`. Each entry has a normalized `hash`
  and a byte `offset` in the local file. The client keeps its own
  TAR header positions. The server never uses a client offset to read
  storage.

The server sends HTTP 204 if no useful delta is available. This includes
a missing base, an incompatible file, or a patch at least as large as
the target. The client then requests the full file at the same revision.
Legacy endpoints can reject the request with 400, 404 or 405. The SDK
also permits the full read on those responses when `X-PackFS-Delta` is
absent. Authentication, storage and stream failures stop the operation.

HTTP 200 uses `application/vnd.packfs.delta.v1`. A four-byte unsigned
little-endian length precedes a JSON plan of at most 12 MiB. The plan
contains ordered `spans`. Each has a positive `size` and a local byte
offset `from`. A `from` of -1 consumes the next literal bytes after the
plan. The server reads adjacent missing ranges together and verifies the
decoded chunks. It sends no object keys. For normalized TAR data, `clear`
lists source sector numbers to clear at bytes 136 through 155. `headers`
holds the target recipe's base64 header records. The server can omit
matching fields in unchanged, aligned copy spans.

The SDK writes to a temporary file and checks the complete length and
SHA-256 against the pinned listing before atomic replacement. A failed
delta leaves the old file in place. Other files in the batch can already
have changed. `Plan.Sent` includes the plan, its length and literals.
It excludes request bodies and listing metadata, even when the listing
and delta share one response. `Client.Download`
still streams a complete file.

## HTTP v2

V2 exposes files, revisions, and temporary uploads. A directory uses the
same path model as a file. ZIP is a representation of a directory.
The root selects one tree and its revision history. Paths are absolute
within that root. Requests use `Authorization: Bearer …` and
`X-PackFS-Root`. The calling application authorizes the root.

| Method | Path relative to `/api/v2` | Request and result |
|---|---|---|
| GET | `/files` | List children under `path`. Set `recursive=true` for descendants. Accepts `revision`, `limit` (1–10,000) and `cursor`. |
| GET, HEAD | `/files/stat` | Read metadata at `path` and optional `revision`. |
| GET, HEAD | `/files/content` | Read bytes at `path` and optional `revision`. Set `format=zip` for a directory. |
| PUT | `/files/content` | Write raw bytes at `path`. Set `format=zip` to replace the entire directory with ZIP contents. Returns the published revision. |
| POST | `/files` | Send `{"path":"/src","type":"directory"}` to create a directory. |
| DELETE | `/files` | Remove `path`. Set `recursive=true` for a nonempty directory. Use `recursive=true&contentsOnly=true` to clear it. |
| GET | `/revisions` | List the recent history, newest first. |
| GET | `/revisions/{revision}` | Read metadata for a retained revision. |
| GET | `/revisions/{revision}/changes` | Compare with `from`, optionally under `path`. Returns `files` and `removed`, with a cursor for additional changes. |
| POST | `/revisions` | Apply `operations` in order and publish them as one revision. |
| POST | `/uploads` | Stage one file or one directory ZIP. Returns an upload ID, expiry and ordered transfer targets. |
| PUT | `/uploads/{id}/{part}` | Send a zero-based part to PackFS when its target has an empty URL. |
| POST | `/uploads/{id}/resume` | Resend the upload plan to renew targets within the ticket lifetime. |

Reads without `revision` select the current tree. File responses include
`X-PackFS-Revision`. A list cursor binds to the root, path, revision and
query options. Resend the same options with its `cursor`. A change page's
limit counts both files and removals. A missing or expired revision returns
404. The server retains the current and recent revisions according to
`-keep` (512 by default). This gives a count, with no time guarantee.
Existing pins still protect their revisions. V2 has no snapshot routes.
Jobs that require durable source can use `revision archive` or keep a verified ZIP.

Publication accepts an optional `baseRevision` query parameter. Use
`baseRevision=0` to require an empty root. A stale base returns 409.
`Idempotency-Key` identifies a publication within the root's retry window.
A successful retry of identical input returns the original revision.
A key reused for different input returns 409. HTTP ETags validate the
selected file representation. They are independent of the tree precondition.

The v2 revision body contains 1–10,000 entries in `operations`. Each
operation requires `op` and `path`. A successful batch returns 201 and
the revision URL in `Location`.

| Operation | Additional input |
|---|---|
| `create` | Create an empty regular file. Return 409 if the path exists. |
| `mkdir` | Create an empty directory. |
| `delete` | Optional `recursive` and `contentsOnly`. |
| `copy`, `move` | `from.path`. Copy can use a retained revision ID or an `arc-` archive ID in `from.revision`. Set `overwrite` to replace the destination. Copy from an older revision back to its path to restore it. |
| `write` | `uploadId` for one file. Include `completion.etags` for multipart receipts and `completion.crc32` when the ticket requires a provider checksum. |
| `import` | `uploadId` for a ZIP and `mode` set to `merge` or `replace`. ZIP member paths are relative to the target directory. |

An upload plan sends `path` and `parts`. A ZIP uses one part with
`kind: "zip"`, `size` and `sha256`. A regular file uses `kind: "blob"`
with the size and digest of each part and the same whole-file `file`
metadata on each part. Send bytes to each signed storage target with its
returned headers. Pass the provider ETags at publication. The tree changes
only after PackFS validates every operation and commits the new head.
Direct PUTs and individual parts accept at most 64 MiB. Larger files use
multipart. PackFS can redirect an eligible file GET to a short-lived HTTPS
storage URL. It streams files that occupy only part of a shared object.
ZIP import and export reject relative symbolic links that resolve outside
the selected directory. Transfer tickets use version-specific metadata
keys. An older v1 node cannot publish a v2 ticket.

### Native sync

The SDK and CLI use `/api/v2/sync/` for indexed transfers, selection
streams, chunk reuse and file deltas. This path shares roots and revisions
with the [file API](#http-v2). A v2 client can run with `/api/v1` disabled.
The version suffixes on media types identify binary formats.
They stay the same when the API version changes.

`Client.Changes` with no target revision uses `GET /api/v2/sync/changes`
to resolve the head and read its changes in one request. With a fixed
target, the SDK can page through `/api/v2/revisions/{revision}/changes`.

The SDK chooses the transfer protocol. Keep a native ticket within
native sync until commit. A staged file or ZIP from `/api/v2/uploads`
can only be published in `/api/v2/revisions`. The two kinds of ticket
cannot be exchanged.

| Method | Paths relative to `/api/v2/sync` | Purpose |
|---|---|---|
| POST | `/uploads`, `/uploads/{id}/resume`, `/uploads/{id}/commit` | Start, resume and publish a directory transfer. |
| PUT | `/uploads/{id}/{part}` | Send a part with an empty target URL. |
| GET | `/files`, `/files/stat`, `/changes`, `/revisions/{id}` | Read recursive pages, file metadata, changes and revision or archive metadata. |
| GET | `/downloads` | Read a file or ZIP. Use `format=auto` to accept a signed target. |
| POST | `/downloads`, `/downloads/delta`, `/chunks/known` | Select paths, request a file delta or check reusable chunks. |
| POST | `/archives?revision={id}` | Freeze a retained revision as a complete root ZIP. |

Native file stat and download also accept HEAD. Native requests retain
the same payloads and response headers on both API versions. See the
[native handler](../server/server.go), [file handler](../server/v2.go)
and [SDK client](../sdk/client.go).

## HTTP contract

The following routes describe the optional v1 test API. It combines
native sync and legacy operations under `/api/v1`. The [v1 handler](../server/v1.go)
selects the shared native handler for transfers. The v2 routes do not
depend on the v1 handler.

To retire v1, remove the v1 dispatch in `server/server.go` and
`server/v1.go`. Remove the v1 option, [SDK compatibility code](../sdk/legacy.go),
snapshot commands and legacy batch decoder together. Keep the shared sync
handler, storage prefix and binary media types. They have independent lifetimes.

`HEAD` is available for file stat and download. Normal GET and HEAD requests
for metadata and verified files return a private ETag. A matching
`If-None-Match` returns 304 only after checking access, revision retention
and path existence. Writer-supplied digests do not serve as file validators.
The SDK uses `format=auto` to request a single GET. If a signed URL exists,
the server sets `X-PackFS-Transfer: direct` and returns a JSON target with
`Cache-Control: private, no-store`. Otherwise it returns the bytes. A
plain GET never requires signed-URL handling.

All routes are relative to `/api/v1`. Supply `Authorization: Bearer …` and
`X-PackFS-Root`. Use normalized absolute paths without a trailing slash except `/`.
JSON write requests accept `base` and `clientToken`. Pass a different token per
logical operation. A revision ID is local to a root. `0` is the initial empty tree.

| Method | Path | Input and result |
|---|---|---|
| POST | `/uploads` | Path, parts, optional fileCount, directories, remove, overwrite, copies and allowDisjoint. Returns uploadId, expiry, ordered targets and optional providerCRC32. |
| PUT | `/uploads/{id}/{part}` | Zero-based part number. Use this route only when the target URL is empty. |
| POST | `/uploads/{id}/resume` | Repeat the upload plan to renew targets before the original expiry. |
| POST | `/uploads/{id}/commit` | Optional `etags` by part and `crc32` by first part of each multipart file. Atomically publishes a revision after validation. |
| POST | `/downloads` | Supply path, revision and paths. Returns a ZIP relative to path. |
| POST | `/downloads/delta` | Read missing bytes for one pinned file. See [incremental file checkout](#incremental-file-checkout). |
| POST | `/chunks/known` | Find reusable chunk hashes for an upload at a fixed base. |
| GET | `/files` | Recursive path listing. Supply limit 1–10000, cursor and the first page's revision for the next page. |
| GET | `/files/stat` | Path and optional revision. Returns type, size, mode and digest. |
| GET | `/downloads` | Path and optional revision. File bytes, directory ZIP, or signed URL negotiation with `format=direct` or `format=auto`. |
| POST | `/files` | Path and directory flag. Create an empty file or directory. |
| DELETE | `/files` | Path, base, clientToken, recursive and contentsOnly query fields. |
| POST | `/files/move` | Move path to a new destination in the same root. |
| POST | `/files/copy` | Copy from path to `to`. Set revision and overwrite for restore. |
| GET | `/revisions` | Recent history, newest first. |
| GET | `/snapshots` | Return all snapshot names and their revision IDs in name order. |
| PUT | `/snapshots/{name}` | JSON `{"revision":"..."}`. Create a fixed name for a retained revision. Repeating the pair succeeds. A different revision returns 409. |
| DELETE | `/snapshots/{name}?revision={id}` | Remove the matching name. A missing name succeeds. A different revision returns 409. |
| GET | `/revisions/{id}` | Revision metadata or archive metadata. |
| GET | `/changes` | Compare since with revision, optionally under path. |
| POST | `/archives?revision={id}` | Create or reuse a portable ZIP. Use its `arc-` ID for checkout. |

HTTP 400 indicates invalid input, 401 invalid credentials, 404 an unavailable path or
revision, 409 a conflict and 413 a capacity limit. Both API versions return
HTTP 500 with code `MetadataUnavailable` for detected missing or invalid
retained metadata before a response starts. Stop writes and run `-check`.
Discard an interrupted stream.
See [wire types](../sdk/types.go), [HTTP implementation](../server/server.go)
and [measurements](perf.md).
