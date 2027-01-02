# PackFS design

## Ownership

```text
End user -> application (checks permissions) -> PackFS API
Trusted CLI or worker -----------------------> PackFS API
        |
        +--- signed PUT ---> object storage (packs and blobs)

PackFS API reads the published tree in object storage

  head -> revision view -> ordered pages -> ranges in packs and blobs
              |
              +-- stream ZIP to the caller for long-term storage
```

One deployment uses one backend and one trust domain. Each owner and resource has a
separate root. Derive it with `OwnedRoot`. Never expose the backend token to a tenant.
On S3 and BOS the bucket holds the authoritative metadata and file bytes.
A replacement server needs the same backend, prefix and access settings.
Memory caches, the SDK index and temporary staging files are disposable.
No server database, local journal or background index is required to recover a root. SDK users do not supply Git data or maintain a manifest.
The application owns version numbers and tags. A revision identifies one working tree state.
Builds can read the same retained revision without another upload.

The [HTTP API](#http-v2) uses `/api/v2`. Storage namespaces, metadata
versions and streaming encodings evolve independently.

## Revisions and file reuse

A revision describes one complete, immutable file tree. Its view maps
path ranges to immutable metadata pages. An edit writes the affected
pages and keeps references to unchanged pages. Even inside a rewritten
page, an unchanged file still references its existing byte ranges.

```text
HEAD ─► R2 ─► view B ─┬─► unchanged page ───► original ZIP pack
                      └─► edited page ──────► new data + reused ranges
        R1 ─► view A ─┬─► same unchanged page
                      └─► original page ────► original data
```

The parent records ancestry. Reading R2 needs no replay of R1.
Only a successful conditional head write publishes a revision. The
application assigns version numbers and tags. Retention limits the working
history. Consumers that need a durable build input must export, verify and
store their own ZIP before expiry. Exporting does not change the revision
or extend retention. A restore publishes new metadata under the current head.

The shared [API contract](../api/types.go) contains file and transfer
records. The tree and HTTP server can use these without importing the
client, checkout code or local caches. The client keeps the public type
names. The storage codec validates its own record versions before use.

## Storage layout

The server hashes `X-PackFS-Root` to choose the object prefix. An authenticated
caller can select any root. The upstream service must check ownership and access
before it forwards a request. No stored object key contains a user file name.

```text
packfs/v1/<root-hash>/
├── head                         recent receipts, history blocks and GC state
├── history/<id>                 immutable blocks of older receipts
├── gc/<id>                      first observed times for unreachable keys
├── views/<revision>             ordered page map and entry counts
├── pages/<page-id>              file and directory entries
└── uploads/<upload-id>/
    ├── plan                     plan, expiry and provider upload IDs
    ├── <index>                  ZIP pack, single PUT or disk staging part
    ├── <first-index>.blob       complete multipart file
    ├── <id>.blocks              chunk recipe
    └── <id>                     immutable chunk pack
```

Only the server and maintenance tools read these keys. A caller addresses
a path and an optional revision. No user directories appear under `views/`
or `pages/`.

- `views/<revision>` describes one complete tree. Its sorted map gives the
  first and last path in each page, the object key and optional byte range.
  A lookup searches this map without replaying earlier revisions.
- `pages/<id>` stores one or more metadata pages. Entries describe the path,
  file type, length, digest and references to stored bytes. Multiple views
  can point to the same page. Pages contain no source payload.
- `uploads/<id>/…` holds transfer state and data. A committed entry can
  refer directly to the bytes placed there. Expiring its upload plan
  does not delete bytes still in use.

For example, a change to `/src/main.go` writes the new content, replaces
the affected page and writes a new view. Unchanged files on that page
still point to the old bytes. Other pages can be reused as a unit.
Compaction, page splits and merges can also change the page map.

The default server budgets 64 MiB for immutable data. It charges decoded
pages by estimated memory use. It reuses a decoded head only after
matching its full content hash. Immutable revision views share decoded
metadata. Each transaction copies the counters and page descriptors.
The disk store hashes the head once and reuses that hash for conditional
writes and cache lookup. S3 and BOS keep the provider ETag separate.
On the first conditional write, the server uses the returned ETag. If
it is absent, the server reads the head and checks the bytes first.
After a successful write, the server can reuse the published view or
upload plan from memory. Each use of a plan decodes a private copy
and checks the original expiry. Other nodes read the same data from storage.
An out-of-band deletion can go unnoticed while an immutable view is
cached. Maintenance checks bypass the cache to detect storage loss.
Readers share immutable history entries. Each commit builds its own history.
Each cached page has a lookup map and a sorted slice. A list request
searches for the first row after its cursor and copies only matching rows.
A writer clones the map and drops its sorted slice before the first edit.
Pending edits use a sorted scan until the next revision is published.
A file read up to 1 MiB can reuse verified bytes by immutable storage range
and digest. The decoded size and compression method must match too.
With or without a cache, a file read up to 1 MiB with data segments
checks size and SHA-256 before it returns any bytes. This includes
legacy multi-segment files.
A live range must reach a clean end and close successfully. A decoder
can finish before the last storage error arrives. Concurrent requests
for the same object range share a read. A scan can fetch six pages in parallel.
On pages with a digest the files endpoint decodes just the public
File fields. It searches the
page boundaries for the directory prefix and cursor, then reads up to six
pages at a time. The cache retains sorted File slices without segment lists
or per-entry lookup maps for those pages. A legacy page without a digest
uses the full lookup decoder to check segments and source bindings.
A grouped listing shares one bounded object read
across page ranges. Point reads still fetch the specific range. Every API
page checks the head so a cached result cannot extend revision retention.
The server always reads the current head from storage. A local cache miss does
not require coordination between nodes.

Both cloud adapters require HTTP 200 for a whole object and 206 for a
requested range. They check the returned offset, length and end against
the reported total. An open-ended range must reach that end. A range
without Content-Length must return the exact number of bytes and a
clean end. A flat walk rejects foreign keys, unexpected directory
groups, inconsistent prefix echoes and cycles in the continuation.
The S3 adapter also checks the truncation flag and any reported key count.
A complete walk can span writes. Use a pinned revision for a stable
file list. Never infer a transaction across objects from LIST alone.

### Metadata contract

Disk, S3 and BOS use the same UTF-8 JSON records. No database or per-file
transaction log is required. The prefix version and the record format are independent.
The [codec](../internal/tree/metadata.go) and [fixtures](../internal/tree/metadata_test.go)
define the record format. Here is a head with one revision.

```json
{
  "formatVersion": 1,
  "history": {
    "recent": [
      {"revision":"4da11b5c66e54b57ba684617a6c4d009","parent":"0","createdAt":"2026-12-01T10:00:00Z"}
    ]
  }
}
```

| Record | How to read it |
|---|---|
| `head` | Read the first recent receipt for the current revision. Older `history.blocks` hold key, count and lookup prefixes. Check the full ID or token after a prefix match. `epoch` and `candidates` coordinate collection. |
| `views/<revision>` | Validate the revision ID. Read `counts` when present and the ordered `pages` array. Each page has an inclusive maximum path and can include a minimum, start offset and byte length. |
| `pages/<id>` | Read a JSON array or a bounded `PFZ1` frame containing that array. A file lists immutable byte ranges. A directory holds no file bytes. |
| `uploads/…/*.blocks` | Read the ordered block recipe, byte ranges, SHA-256 and optional reversible TAR header data. Disk and optional cloud chunking can write them. |
| `history/<id>` | Read the immutable JSON receipt array. Retention can shorten the visible count in the head. |

Ordinary heads use `formatVersion: 1`. A [linked source ZIP](user-manual.md#use-existing-source-zips)
uses version 2 by default at the first successful publication. The
version stays in the head across edits, collection and restore. A version 2
head requires published history and a configured root. Older binaries
refuse this version before a list or a replacement can bypass a page read.
A linked ZIP segment uses `sources/<sha256>` as a virtual key. Only the
trusted binding for this root resolves it to an object. Missing grants fail
closed. No external key enters the GC delete set. Presence checks issue
a small probe per distinct source. Content reads verify the entire ZIP
before returning a range. A separate lazy cache holds up to 64 MiB of
verified archives plus key overhead. The default link writes only metadata.
[Replay](#replayable-linked-roots) uses version 3 and
[automatic exports](#source-directory-mappings) use version 4.

Views use version 2 and can use the PFZ1
frame. The reader also accepts plain version 1 views. Unversioned heads,
unversioned views and heads with old retention names fail closed. Export
data and release old names with the previous server before upgrading.
Never discard references to bypass a failed check. New chunk recipes use
version 2. The storage reader accepts existing versioned recipes.
Existing pages and old views can stay in place. A missing lower page bound
makes a prefix scan read conservatively. Diff checks the exact path and the
descendant prefix on both views. It skips identical ranges with the
same path bounds, even in grouped objects. Without a minimum path, the
previous maximum is the exclusive lower bound. Check this bound when
reading a leaf, including a cache hit.

The optional `lastEdit` field in a view is the one-based index of the
leaf changed by a single replacement. Zero or absence means no hint.
A writer compares it only to the leaf it just changed. It never uses the
hint to find data. Another writer can continue on a different node with
an empty cache. Dropping the hint only delays the small split.

### Record integrity and retention

New heads, views and upload plans end with two optional JSON fields.
`checkVersion` is 1. `recordSHA256` is 64 lowercase hexadecimal digits.
The hash input is the scope, one zero byte and the original JSON bytes up
to but excluding the last closing brace. Append the two fields in that
order and close the object. This adds 99 bytes before compression. A view
uses the uncompressed bytes. The scope is `head`, `view` or the full
storage key of the plan. A plan cannot move to another ticket or root.
The head and view scopes allow the existing backup relocation procedure.
No side object or extra storage read is needed.

Verify the checksum when decoding stored bytes, before caching a view or
plan. Preserve the exact bytes in backups. Changing whitespace also breaks
the checksum. Reject partial fields, an unknown check version or a mismatch.
A record without either field uses legacy validation. Older writers can
still produce these records. The checksum detects accidental changes. It
cannot authenticate a writer, detect removal of both fields or distinguish
a valid older head.

New page references in a view include `sha256`, the lowercase hexadecimal
SHA-256 of the decoded page JSON. An immutable group may contain many
ranges. Verify only the selected range after decompression. The decoded
row and listing caches, the diff and the collector include the digest in
the page identity. A new view may refer to legacy pages without digests.
Rewriting a page adds its digest. Unchanged pages require no extra GET.

New history block descriptors carry `checkVersion` 1. Each receipt in
the array uses the JSON checksum above, scoped to the relative history
key. Verify the retained prefix even on a cache hit. An expired receipt
whose hash changed cannot invalidate a shorter retained prefix if the
array still parses. A required row with a missing or incorrect check
fails the read. New chunk recipes use their relative recipe key as the
scope. This preserves backup relocation. Recovery packs still carry
canonical recipe JSON. Rebuild adds the checks when saving recipes.

These are additive fields. An old writer can omit optional checks when
it carries references forward. Upgrade readers and maintenance jobs,
then all writers. A mixed deployment cannot enforce the new checks on
every record. Automatic backup reads the saved history, views, pages
and recipes from the full and differential ZIPs. It uses no live cache
or payload fallback. When the head advances, it compares every
overlapping receipt, including records in older history blocks.
Retention can shorten this part of the history. Increasing the limit cannot bring back expired receipts.
A discrepancy stops rotation and preserves the previous checkpoint.

Check parent IDs within recent receipts and the prefix of the next parent
against the first history block index. Full history traversal verifies
the retained links within and between blocks. The last block can end at
the retention boundary. During a scan each retained ID must be unique.
The last parent may have expired. It cannot point back into this chain.
Check and backup compare both the storage condition and the SHA-256 of
the head bytes at the start and end of the scan. An unchanged pair
cannot prove that the head never moved between reads. Keep a trusted
checkpoint outside the live prefix to detect an older head at startup.

A view must match its receipt's ID, parent and
creation time, even on a cache hit. Only a transaction on the current
revision can commit. Collection checks retained history before deleting
anything. It considers only recognized object names, including old upload
tickets. Keep other data out of the reserved namespace. An unrelated file
with an exact PackFS object name can look like an orphan.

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
checking, recovery and collection. It bypasses the server cache and follows retained
receipts, page ranges and chunk recipes.
It validates page order, sizes, bounds and available counts. It compares the sum
of recipe block sizes with every referring segment. One paginated prefix listing
checks for referenced objects and inconsistent payload sizes. It avoids a separate
request for each file. Use `-verify-content` to verify file bytes.

- `-check` reads metadata without a startup write probe. A changed head during
  the check returns a conflict. Retry on a stable root.
  With a backup directory, verify the stored SHA-256 of each shared
  immutable metadata object. Hash original bytes during the traversal.
  Count a full GET only after EOF and a successful close. Keep a private
  copy of the outstanding digest map. Read a shared group up to 1 MiB
  once for its digest and frames, including bytes between frames.
  A private 8 MiB cache per scan lets up to six workers reuse these
  bytes. Eviction can require another read. Check any remaining
  digests with full reads, including oversized groups. During a remote checkpoint check, overlap one upcoming
  view with the current view's checks when it has one to three pages.
  Wait for canceled workers before returning. The original
  store still supplies the sized listing and both head reads. The scan
  cannot exclude an external change to an object after its check.
- Add `-verify-content` to check the length, SHA-256 and CRC32 of each
  retained regular file. The [reader](../internal/tree/content_check.go)
  starts with a private 16 MiB cache. It skips previously checked pages,
  groups nearby ZIP ranges within a page into windows of up to 8 MiB
  and streams large files. Its index of checked single segments resets
  at 65,536 entries. It skips a segment only when its physical location,
  encoding, sizes and expected checksums match. Reading a physical chunk
  pack stops after 8 MiB plus one byte to detect oversize replacements.
- `-gc` requires published history and a complete traversal. It checks the
  previous candidate file before replacing the head. A validation or publication error stops deletion.
- `-restore-head` accepts a trusted saved head for a missing root. It verifies
  all reachable references, discards the old deletion schedule and publishes
  a fresh generation with a create-only write. It cannot replace an existing head.
- If the head is missing, check the root prefix. Stop on the first
  object, including an upload plan, and check for a concurrent head
  creation. Without a head, any surviving object blocks initialization.
  An interrupted listing fails closed. Only a completely empty prefix
  can be treated as new.
- Create an empty head with a unique epoch before the first upload plan,
  payload or page. This moves the existing reservation earlier. It adds
  no permanent object. For a sync with base 0, Begin takes over the
  prefix listing from Finish. A cached base view can avoid a preflight
  read for an edit. On a cold node or with an unspecified base, Begin
  reads the head first. A cached plan or an issued transfer URL can
  still stage data. A ticket cannot recreate the head. Publication
  always uses the authoritative head and its storage precondition.
  The first revision still requires a conditional head replacement. A
  retry can safely use an empty head if publication stopped after staging
  the view. Check and collection require a published revision.
  Only an empty head with a revision-shaped epoch and no pending collection
  can represent a reservation. A successful publication clears the epoch.
  Collection and repair use fresh opaque epochs with `gc-` and `restore-`
  prefixes. Older readers accept those strings. Older writers can leave a
  reservation-shaped epoch on a published root. A valid rollback of the
  whole head still requires an independent backup to detect.

See [recovery steps](user-manual.md#recover-a-root) for the operator procedure.

### Metadata backup format

The [maintenance commands](../cmd/packfsd/maintenance.go) own local files
and flag validation. The [tree backup code](../internal/tree/backup.go)
selects reachable objects with the same traversal as collection. The
storage adapter owns create-only writes and the backend's head condition.
No HTTP endpoint can restore a root.

The ZIP contains the original head, retained views, complete page objects,
history blocks and referenced chunk recipes. Its `packfs.json` manifest records envelope version 2, the logical root hash, the physical prefix and each member's SHA-256. Metadata members use ZIP Store so the
validator can read ranges without extraction. The envelope has its own
version. The stored head, view, page and recipe formats are unchanged.
The manifest limit is 64 MiB. Payload objects,
uncommitted uploads and the GC schedule are outside this backup.

One backup can reuse small complete metadata objects from its own
validation pass. The cache budget is 4 MiB. Only whole reads of at most
64 KiB that reach EOF and close successfully qualify. A range of a page
group cannot take the place of the original object. The writer fetches
larger records and misses again when it creates the ZIP. It still checks
the live inventory and compares the head again before it closes the ZIP.
Discard an incomplete archive on any failure.

A differential ZIP uses envelope version 3. It contains the current head
and the reachable immutable metadata absent from a single full ZIP.
`baseManifestSHA256` identifies the exact bytes of the full manifest,
which in turn binds the full members by digest. A full backup in version
1 or 2 can serve as the base. A differential cannot. Older readers reject
version 3. The backup process verifies the local full ZIP and uses it to
read unchanged metadata. It still lists the live root for presence.
To check the actual stored bytes, run a separate content check.

Restore uses the combined archives without fetching missing members from
the target. It validates both before writing, walks the newer head and
ignores expired base records. It never publishes the base as an
intermediate revision. The first write to the destination can occur only
after all matching objects and payload references have been checked.

Backup reads the head again before closing the ZIP. A different storage
condition invalidates the result. Restore validates the manifest and
members, reads all retained metadata from the ZIP with caches disabled,
and checks the destination for matching objects and payload presence.
Before each create-only write, restore verifies a private copy of the
missing record against its manifest digest. It uses a 64 KiB buffer or
a temporary file for one larger record. This prevents a change to the
archive after preflight from blocking a later retry. With a missing head
it publishes a new generation last and drops the old collection schedule.
An existing head must name the same history. It stays unchanged.
Restore and automatic rotation verify the exact archived head bytes
again when decoding them. A repair checks up to six existing remote
objects at a time. It waits for all checks and stream closes before the
first create. The final scan compares retained metadata with the ZIP
digests, including bytes outside referenced page ranges. With an existing
head, the last read must match its digest at the start of the repair.
With a missing head, this scan precedes the create-only head PUT.
This check cannot exclude external edits after an object was read.
An interrupted repair can leave immutable objects. Retry with the same
backup while writers and collection remain stopped.

## Publication

1. The SDK lists a fixed revision, inventories local names, then hashes regular files
   with eight workers by default. Windows can use up to 16 workers on initial
   scans of 1,024 or more entries. Each directory worker reads up to 256
   entries at a time and merges local batches. The parallel scan fills space
   reserved from the last scan and holds overflow batches separately.
   For an indexed upload, the previous listing gives a size estimate.
   The estimate is capped at twice the local file count plus the root.
   The SDK grows the final slice once after all workers finish. It includes
   pending batches when checking both limits. The SDK sorts changes before
   publication. A user filter or a single scan worker keeps lexical walk order.
   The SDK compares paths, digests and modes.
   On an empty root with automatic scan settings, the SDK counts regular
   files first. For up to 512 files the inspection pool computes the hashes.
   Above 512 files it can hash the next batch of small files while it
   encodes the current batch. When it defers a hash, it checks the open
   file against the scan before and after reading. It checks file type,
   length, modification time, available identity and executable mode.
   A mismatch stops publication. This cannot freeze a live source tree.
   A caller-specified scan limit,
   a prepared inventory and a dry run keep the separate scan.
   A no-change sync returns that revision. A normal sync enumerates local names.
   With `Options.CacheDir` it reuses hashes for stable file metadata and applies
   `/revisions/changes` to a cached remote listing. A missing revision or invalid index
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
   for the file and its transfer parts in the same pass. A scan worker reuses
   one 32 KiB buffer and resets the part hash at each boundary. A short
   part or extra byte still fails the scan. It retains up to 32 MiB of
   ZIP buffers across the plan, including unused space in the last chunk of
   each pack. Packs with up to 512 entries use fast Deflate by default.
   For a member of at least 64 KiB with valid UTF-8 and no NUL byte,
   the encoder uses level 6. Larger packs use level 6 throughout.
   Separate pools keep that choice stable across retries. Files under 256 bytes stay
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
3. A [small ZIP merge](#zip-export-and-checkout) can bypass the ticket.
   The SDK opens an independent reader over the encoded chunks for each
   attempt. It reuses the exact length, SHA-256 and idempotency key.
   Otherwise a ticket specifies the base, scope, path changes and expected object hashes.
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
   and CRC, and compute SHA-256. The transaction inserts entries in ZIP order after all workers
   succeed. Native and independent clients use the same checks.
   Single signed PUTs require a full read. For a first sync with a single
   ZIP up to 1 MiB on direct storage, start that read with the head check.
   A stale first-write retry may start one extra GET. Cancel and drain it
   if the head already supplies a receipt or indicates a conflict.
   For multipart files, see
   [multipart verification](#multipart-verification).
   A page contains up to 512 ordered entries. Each entry points at a slice of a pack
   or a whole file object. Readers also accept older lists of segments.
   A bulk import can encode four new full pages in parallel. One writer assigns
   offsets in path order. A v2 content PUT keeps up to 64 KiB in memory.
   Larger inputs spill to a temporary file. A regular file that matches
   the verified stored entry can reuse its data and still publish a new
   revision. On an existing S3 or BOS root, up to four writes can run
   together for content, pages, the view and any history block. All
   must succeed before the conditional head write. A failed write can
   leave an unreachable view for collection. A direct first write reserves
   the root before it writes the payload and pages.

   On disk, the writer can sync a private head and the first view
   alongside the other files. It keeps the four-write limit. For edits,
   the writer queues the payload with the encoded pages. On a new root,
   payload transfer starts before page encoding. Readers and collection
   skip private files. Only after a direct first write succeeds can the writer
   link its private view. It reads the current head under
   the root lock, checks the precondition and renames the new head last.
   A failed batch discards its private files. A process crash can leave
   hidden files. See [local disk publication](#local-disk-publication)
   for file and directory sync behavior.

   The writer groups up to
   eight pages per immutable object within a 1 MiB limit. It can append
   pages 9 through 16 if the result stays within 512 KiB. This saves a
   read for small tails and limits how much data a sparse edit can keep
   live. A single page larger than 1 MiB stays separate.
   Grouped writers try zlib on JSON pages and v2 views from 1 KiB to 8 MiB.
   A smaller frame starts with `PFZ1`. Readers accept plain JSON and
   check the frame checksum, decoded length bound and end of input.
   Old servers cannot read compressed pages. A flag change affects new
   writes only. Roll out the reader before enabling the writer.
   The key, byte offset and length identify each page for reads, diffs
   and garbage collection. A zero length denotes a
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
   When an edit saves a standalone page of at most 64 rows, the writer
   can cache its original JSON in place of the compressed bytes. The JSON
   must fit in 64 KiB and one sixty-fourth of the configured cache. The
   cache charges the full JSON length. A point read or listing still
   validates the page. Byte ranges use a separate cache key because their
   offsets refer to the stored object. Eviction needs no write.
   Once the root is reserved, later writes can save the immutable view and
   history block in parallel with the last pages. All writes must succeed
   before the head changes. Garbage collection can reclaim abandoned objects.
   A revision contains a full page map. Reading a revision requires no journal, SQL database or parent traversal.
5. Publish with an ETag conditional write to the root's `head`. On conflict,
   look for a retained receipt with the same token and request hash. Return
   that revision only after checking both the current view and the
   retained view against their receipts. This also applies to a direct
   retry. Read the matching history block and views from storage, even
   on a warm server. Reuse a decoded result only after reading the live
   bytes through EOF, checking close and matching the object key and
   SHA-256. Check the visible block prefix and revision against the
   current receipts on each use. Direct stores can read two distinct views in
   parallel. A retry does not verify all pages and payloads.
   Other stale writes return HTTP 409.
   For a batch or direct content write with a stale base and a nonempty token,
   the checked head can rule out a retry. If the token is absent from
   recent receipts and all block hints, reject the request before loading
   the current view. A matching hint still requires the normal lookup.
   A 409 does not certify that the current view is intact.
   Each disk root has its own interprocess lock. For an existing revision,
   the writer takes it before the commit writes its pages, view and any
   deferred payload. On contention, waiters can compare the digest under
   shared locks after the writer releases its lock. A waiter with a
   matching digest releases its shared lock and takes an exclusive lock.
   No read lock permits a write. The exclusive owner checks the head digest
   on entry and again before
   atomic replacement. A stale writer can skip those writes. An upload
   that staged data earlier can still leave objects for collection.
   Writers in one process can wait for the first writer on the same
   root and head condition. They must use the same disk store or
   the same S3 or BOS client instance. A successful edit changes the
   head. When the winning token differs and the previous
   head rules out a retry, a waiter can return a conflict without
   another head read. A possible retry still requires the live receipt
   and checked views. If the first writer fails, another writer must
   repeat the checks and use the disk lock or conditional PUT.
   No state survives the last waiter.
   Initial publication still uses the empty root reservation.
   A ticketed edit checks the earliest expiry at commit entry, while
   queued in the process, after it gets the disk lock or local write
   slot and before it starts the conditional head write. The disk lock
   itself can outlast the ticket. A write that started before expiry
   can finish after the deadline.
   Unix readers can open the previous head during the write. Windows
   readers take the same lock to avoid blocking a rename with an open file.
   They can wait for the writer to sync its dependencies. S3 and BOS use
   conditional PUT and need no shared process lock.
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

Each node can reuse a resident private ZIP pack or verified small edit for
a member read. The reader checks the range bounds and the file digest.
A cache miss still reads the member from storage. Linked ZIP reads retain
the source binding and archive checks. Integrity scans bypass these caches.

The SDK can build a temporary SHA-256 index for up to 1,024 distinct candidate
digests in a push. It uses files already listed in the selected scope and files
sent in that upload. The server resolves a copy source from the fixed base before
deletions, or from a verified new upload. It checks the digest and preserves the
destination executable bit. Copies cannot refer to other new copies. The server
rejects writer-supplied, unverified SHA-256 sources. No storage key is accepted
from the client. Excess candidates use ordinary uploads. This option and cross-file
chunk reuse are independent. Both default to off.

The CLI uses `sync --base` to check the remote revision. A consistent local
input requires a stable directory for the duration of that sync. A runtime
can instead call [SDK Capture](../sdk/workspace.go) to pin the base and
stage a private copy. The caller pauses local writers until `Capture` returns.
For an existing immutable mount, `Sealed: true` skips the copy and requires
the caller to keep the mount unchanged until `Close`. `Commit` uses the
same sync protocol in both cases. The capture holds the ticket and completion
in memory to retry a lost commit reply.

`ApplyBatch` encodes text changes as a single conditional upload through
native sync. For v2 batch removals, the SDK sends `removeFilesOnly` with a
fixed base. The server checks the receipt first, then rejects missing paths
and directories on a new commit. A retry can recover the receipt after the
base falls outside retention. Upgrade the server before using this option.
The default CLI `apply` command uses `Client.Publish` for
an ordered array of revision operations.

### History and maintenance

After a successful conditional write, the writer can cache the validated
receipts under the SHA-256 of the exact head bytes. It skips this step for
invalid UTF-8 inputs that JSON would change. Each reader fetches the current
head and matches its digest before reusing decoded receipts. The storage
condition always comes from that read.

The v2 history list reads the head and up to four retained blocks at a
time. It checks each block's visible count and lookup prefixes against
the current head, even on a decoded cache hit. It skips the file view.
An invalid revision ID in an expired suffix cannot invalidate the
visible prefix. A head that includes the damaged ID fails validation.
For two pinned revisions, a server with a cache can read both immutable
views with the head. It checks retention before using either view.
To compare two revisions, skip
shared pages and merge the two sorted sequences by path. A change cursor
resumes after the last returned path. The server checks for one more
change before it issues a cursor. Both sides share four concurrent page
reads. A read error cancels the other reads in that group.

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
For retention above 40, the writer moves 32 receipts to a block when
the recent list grows to 35. That leaves three recent receipts on the
head. Older heads with up to 40 recent receipts remain readable. Roots
configured to keep at most 40 can hold the whole history on the head.
Upgrade all nodes before accepting writes. An old writer could discard those references.

### Source directory mappings

The daemon expands a trusted directory map into exact grants. Each
request reads one immutable configuration. A reload replaces the cache
for mapped roots. Ordinary roots keep their own cache. No client chooses
a bucket or key. No listing of the source bucket is needed.

[Export rules](user-manual.md#write-release-zips-by-root) are per root.
`linked` and `hybrid` keep the normal head format and add no export
request to a commit. Only `snapshot` uses head version 4. Its required
`snapshotPolicy` is the lowercase SHA-256 of `snapshot`, the source
bucket name (empty on disk) and the expanded key pattern, joined with
zero bytes. The pattern still contains `{version_id}`. The CDN origin
does not select storage. Version 4 requires a record checksum and
records `linked` and `replay` separately.
Older readers and nodes with a missing or different policy refuse the
head. Check the policy even on cache hits.

Automatic export verifies the staged view after private writes complete.
It creates the full ZIP before the conditional head write. Only the head
publishes a revision. A failed head write can leave an external ZIP.
Collection never removes it. A trusted service can also export a retained
view without changing history. Both paths verify file data in a separate
cache, reuse verified compressed members and stream other files into a
bounded ZIP buffer. A retry at an existing key must match every byte.
Up to four adjacent or overlapping windows in one pack share a range
read of at most 8 MiB. For fragmented private packs, fetch up to six
independent ranges of up to 256 KiB each in parallel. Keep the last
window for possible overlap with the next page. Preserve member order
and verify each file. Whole objects still require EOF. An encoded ZIP over 8 MiB spills to a private file. Verify each block
against its in-memory SHA-256 before serving it to a storage client,
including on retries. The maximum output is 1 GiB.

A hybrid release reserves one private object under
`<prefix>/releases/<hash>`. Hash the bucket name, one zero byte and
the complete output key with SHA-256. For local disk, use an empty bucket
name and lowercase the key. Use distinct names even after filesystem
case and Unicode normalization. The checksummed JSON record binds the
root, revision and ZIP digest. Compare its complete bytes on retry.
On the first export, check for an existing legacy ZIP before the
conditional reservation. Use a second conditional create for the ZIP.
An interrupted job can leave a reservation alone. Only the same release
can finish it. On a matching reservation, compare the complete external
object to the rebuilt ZIP before sending any data. Only absence at open
allows another conditional create. A late read or close error stops the job. An existing object with different bytes is a conflict.
An existing unclaimed ZIP with identical bytes carries no ownership
information. The trusted release service must confirm its owner.

Release records have their own lifetime. Root metadata backups and
collection do not traverse this shared key space. The optional
[release backup](user-manual.md#back-up-hybrid-release-records) contains
one checksummed `releases.json` member. Its version 1 manifest binds
the private prefix, root hash and claims by key hash. A differential
also pins the SHA-256 of the full manifest. Backup scans the shared
prefix once. On remote stores, it reads at most six claims at once in
batches of 24. It checks all claims in listing order before writing the
archive. Pause release writers for a complete inventory. Restore checks both
manifests, then all occupied keys, before filling any gaps. A crash
can leave a subset. Restart with the same archives before enabling
exports. The format preserves the original claim bytes. It cannot
derive object names from hashes or establish that a ZIP was published.

The read-only release check opens a retained revision without a shared
cache. It computes the expected ZIP digest, checks any required
reservation, hashes the external ZIP and checks the head again. A
concurrent head change requires a retry. The check cannot determine
whether an unretained revision was ever published or whether the CDN
has the same data. It never lists or deletes release keys.
On replayable roots, new recovery records also carry the automatic
policy digest. A rebuild requires the matching policy even if the head
is lost. It does not repeat external writes.

### Replayable linked roots

[Opt-in recovery](user-manual.md#rebuild-from-a-source-zip-and-incremental-packs)
uses head version 3 by default with a required `replay` marker. Version 1 and 2
readers reject it. A version mismatch, missing marker or a gap between
retained receipts stops collection. A new writer keeps the mode from
the head. No extra object lookup occurs on the normal read path.

Each revision names one private `uploads/<revision>/0` object. The
revision ID is the first 128 bits of SHA-256 over that object's bytes.
Its `PFR1` record binds the logical root, parent, UTC time, retry token
and request hash. For source links, the reader derives the token and
request hash from the parent and ZIP digest. The ID field stays empty
in the record. A trusted acknowledgement pins the tip. A failed
conditional publish can leave
objects outside this chain. Listing them cannot establish a tip.

* A full link records the digest of the external ZIP. The ZIP stays in
  place. Small ZIP merges up to 64 KiB with a standard, empty end
  comment carry the record in the comment. This uses the same PUT.
  A [combined merge](#automatic-compaction) uses root-relative names
  and includes unchanged members from the two earlier edits. The request
  hash still identifies the original PATCH. The revision ID covers the
  final ZIP. Replay verifies all members and uses their new ranges even
  if an earlier file has the same contents and mode.
* Other revisions write a separate record with ordered changes and
  references to immutable data. A copy or move within the current tree
  records its paths once. Whole-root restores refer to an earlier
  revision. Physical repacking can use an empty change list. New chunk
  recipes travel with the record. Copying an existing chunked file can
  require reading its recipe. Records use JSON with optional PFZ1
  compression. A record over 64 MiB fails before publication.
* The writer stores the record before the conditional head update. GC
  marks one recovery object per retained revision. A deep check compares
  these objects with receipts and verifies even an empty source ZIP.
  Backup ZIPs cover metadata. Preserve recovery objects with payloads.

Replay walks the parent chain backwards and stages the verified objects
on disk. By default it requires the initial link. With `-base latest`
it tracks the earlier revisions needed by whole-root restores. It
stops at the first full link that covers those dependencies. A missing
or invalid pack in the interval stops recovery. A historical file
copy can still depend on an older source ZIP or private data object.
The operator must supply the confirmed tip in every mode.
Replay applies records oldest first using ordinary tree operations.
It preserves revision IDs, times, parents and retry receipts. Page and
pack layout can change. The destination must contain only payloads.
A fresh scan checks the retained files, then create-only writes install
metadata and publish the head last. An operator must stop writers and
collection throughout the operation.

### Automatic compaction

On a ZIP PATCH up to 8 KiB, the [writer](../internal/tree/autocompact.go)
can combine this edit with two earlier packs. All three must have live
members on the one leaf that the edit already changes. The writer only
uses verified inputs in its own bounded cache. It skips duplicate ranges
on that leaf, copies compressed members without inflating them and limits
the new ZIP before its recovery comment to four times the input size.
The complete object cannot exceed 32 KiB. For replay, the extra bytes
cannot exceed three times the incoming ZIP size over the standalone
recorded edit. Combined packs cannot donate to another automatic merge.

An inline replay edit must account for every input member as a changed
regular file with data. An empty file, explicit directory, symbolic
link or unchanged member keeps the original edit intact. A ZIP with a
separate recovery record keeps its original offsets. These cases
do not donate to a later merge.

For an eligible inline edit, the writer tries stateless DEFLATE on
stored members of at least 256 bytes. It keeps the shorter representation
and copies existing DEFLATE streams as they are. With fewer than two
cached donor packs, it can still shrink a single-file edit. It keeps
this rewrite only if the complete ZIP with its recovery comment shrinks.
The new offsets, lengths and methods go into the same leaf. The original
request digest stays in the receipt. The revision ID binds the final ZIP.

This uses the current pack PUT and the normal conditional head update.
It adds no object reads, writes, receipts or revisions. The receipt still
identifies the original request. Only the new leaf gets new physical
offsets. Historical views keep the old packs, so retained storage can
increase. A cache miss, restart or change of writer can reduce the benefit.
A ZIP export or native stream on the same server can read a range from
the verified bytes of a cached edit. A combined pack uses the ordinary
full-object cache so it cannot become another donor. A cold reader gets
the same object from storage. Run manual compaction for older fragments.

`packfsd -compact /project` merges sparse pages and rewrites packs with less than
50% estimated live data. It can also group four or more packs smaller
than 64 KiB. On replay roots, a receipt can make a small pack look sparse.
Group those packs too if all eligible ZIPs fit the read budget. With a
smaller budget, process the largest estimated savings first. Skip a pack
for grouping if its estimated member and header bytes exceed its size.
This limits growth when several paths share one range.
The default budget is 256 MiB of source packs per run.
It verifies file hashes and publishes one maintenance revision if data moved.
It can lose a race with a writer. Retry after a conflict. Retained revisions
keep their old packs until they expire and collection runs.

## Multipart upload

The example shows a native sync upload. Native paths in the following
sections are relative to `/api/v2`. The [file API](#http-v2) stages one file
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

The SDK allows up to 30 minutes for a commit. Shorter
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
chunk and restore the original byte stream for downloads and ZIP exports. A recipe can reuse bytes from the original head or from verified,
persisted packs within this upload. Collection follows every retained recipe. The head compare-and-swap
prevents a writer that raced with collection from publishing stale references.
Staging parts stay until publication. Reserve room for both staging and
new encoded data. Nodes can choose different storage forms during an
upgrade. Only the writer that publishes a chunk recipe can remove the
original parts, and only with a real revision as its base or a strict
empty base. Keeping a real base also keeps any later receipt. With no
base, or with disjoint writes on base `0`, a later retry can reuse a
part after the receipt expires. Leave those parts for collection.
If a duplicate finish finds a missing part, it checks the head again.
Only a matching retained receipt can turn this error into success.

With `--chunk-files`, the SDK computes content-defined
chunks for regular files over 1 MiB and up to 8 GiB. It asks `POST /uploads/chunks`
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
Older segments with no recorded stride use 64 MiB.

### Multipart verification

The default policy verifies each part and the SHA-256 of the complete file.
The server also computes IEEE CRC32 for future ZIP exports. Provider ETags
identify uploaded parts. They do not establish the whole-file SHA-256.
[S3 multipart SHA-256](https://docs.aws.amazon.com/AmazonS3/latest/userguide/checking-object-integrity-upload.html)
is a composite checksum. ZIP needs CRC32, which differs from CRC32C.

For a first upload the server reads the object once. It saves one private
SHA-256 and CRC32 checkpoint before the last part. All preceding parts must
have the same size, from 5 to 64 MiB, aligned to a 64-byte SHA-256 block.
The last part can be shorter. A later commit can resume there only if the
server copied every preceding part from the same immutable source at its
original offset. An 8 MiB file with 5 MiB parts needs a 3 MiB read after
a tail edit. The server reads through EOF and checks the remaining part
hashes, length and full digest. A changed prefix, missing checkpoint or
incompatible hash encoding causes a full read. When the client omits a part
receipt, the provider's part list must match every known ETag.

**Trusted writers only.** Set `-trust-client-sha256` on every node to opt into
the provider path. This policy accepts the writer's SHA-256 values for files
and parts. CRC32 detects transfer errors. It cannot authenticate a writer.
Do not enable it for untrusted uploads, including requests forwarded from users.
Files verified this way carry `"verification":"crc32"` in listings and stat.
Streamed responses include `X-PackFS-Verification: crc32`. The SDK still checks
SHA-256 during sync to a local directory. Switching the flag off does not
revalidate earlier revisions.

When a ticket advertises `providerCRC32: true`, the SDK sends an unsigned
32-bit IEEE CRC per file. Native sync sends `crc32` in `POST /revisions?uploadId={id}`.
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

AWS S3 checks the expected size during completion. A successful response
with the matching full-object CRC32 finishes verification. BOS and custom
S3 endpoints require HEAD to confirm the stored length and checksum.
PackFS also sends HEAD after a lost completion response on retry or when
S3 omits the full checksum. For encrypted S3 objects, check the
[HeadObject permissions](https://docs.aws.amazon.com/AmazonS3/latest/API/API_HeadObject.html)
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
| A ZIP export stops early | The revision stays unchanged. | Discard the partial file and retry the same retained revision. |
| A checkout stops midway | Some local paths can already have new content. | Retry the pinned revision or switch to a fresh directory. |

Use the [migration procedure](user-manual.md#storage-and-migration) to move files
between FileStore and PackFS. Each system keeps its own IDs and revision history.

### Local disk publication

Provision the data directory on one durable local volume. The disk store
syncs file contents before it links an immutable object or renames a head.
After publication it also syncs the containing directory and the ancestors
through the configured data directory. A file sync alone can leave its
directory entry uncommitted on [Linux](https://man7.org/linux/man-pages/man2/fsync.2.html).
On macOS, use fsync for staged immutable files and intermediate directories.
Finish with Go File.Sync on the containing directory. Head files also use
File.Sync before rename. A [full flush request](https://developer.apple.com/library/archive/documentation/System/Conceptual/ManPages_iPhoneOS/man2/fcntl.2.html)
depends on filesystem and device support. Windows skips directory sync.

A failed final sync can leave a visible name. Local retries sync the head
directory again before returning a retained receipt. They also sync the
upload directory before publishing references to completed parts.
Metadata repair repeats sync for directories with existing verified
records. Automatic backup syncs the full archive link before replacing
the latest archive. These operations add local work. They do not alter
the cloud conditional write protocol.

### Restore a retained filesystem tree

An explicit overwrite of `/` from a retained revision uses a fresh
bounded cache for the selected snapshot. Traverse its pages and chunk
recipes, validate counts and list the root prefix to check object
presence. This traversal checks only one view. The listing can still
span unrelated revisions in that root. The transaction reuses the page
references and publishes against its original head condition. If a
concurrent write wins, the restore must reconcile with the new base.
A retry of a committed request can still use the retained receipt.
During replay the staged metadata and target payloads live in separate
stores. Rebuild checks the target inventory before final publication.

A scan reads adjacent frames of the same object together, up to 1 MiB.
It skips gaps and ranges that it has already checked. It decodes and
checks each frame separately. The scan never caches a partial group
as a complete object. With at least four remaining pages the scan can
read up to six independent spans concurrently. Each batch holds at most
12 frames. It never splits a larger span to fit a batch. Workers decode
their own pages. Only the caller checks cross-page order and updates the
mark table. A failed worker cancels its peers. Publication waits for
all required checks.

A standalone page has no recorded length. A parallel reader stops after
1 MiB plus one byte. If the page exceeds that limit the caller reads it
again in full, serially. This costs an extra GET for an oversized legacy
page. A known oversized frame goes straight to the serial reader. Plain
JSON buffers above 256 KiB do not return to the scanner pool.

Restore, backup, check, rebuild and collection share a mark table.
Each entry records the largest required end offset, including the full
Pack length when known. For a chunk recipe, use the stored ranges of
its blocks. The logical file length can exceed the recipe size.
Disk, S3 and BOS report sizes in the same listing. A whole direct
download and a ZIP with a recorded length require an exact size.
A partial reference alone establishes only a lower bound. A conflicting
size in another revision or a repeated retained key stops the scan.
Legacy adapters with only `Walk` check names. When a sized listing
omits a length, probe the last required byte of a partial reference.
For an exact length or a linked ZIP, start at the expected last byte
and read up to two bytes. Require one byte followed by EOF, or just EOF
for an empty object. This detects both truncation and extension in one
request. A failed read or close stops the scan.

An equal-length substitution can pass inventory. Use `-verify-content`
to verify retained file contents. Normal incremental edits do not run
this inventory.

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

## ZIP export and checkout

The CLI has three transfer commands. [Upload and download](user-manual.md#transfer-a-zip)
keep a file intact regardless of its extension. `upload --extract` merges
ZIP entries into a directory. With `--overwrite`, it replaces the whole
directory. `download --zip` saves a directory as one local ZIP.
The third command, `sync`, reconciles files in the selected direction.

The SDK can publish one buffered ZIP by PATCH. This saves a plan PUT
and a pack GET. On cloud storage the server receives the ZIP in place
of a signed client PUT. The server uses a temporary file above 64 KiB.
Allow the PATCH body through the proxy and keep the temporary directory
writable. Both cases limit the source content to 1 MiB.

- On an empty root, the ZIP can be up to 1 MiB. The server must advertise
  [archive verification](#http-v2). The SDK can infer parent directories
  from file paths. An explicit empty directory needs a ticket.
- On an existing root, only regular file edits at a fixed base qualify.
  The encoded limit is 256 KiB. Above 64 KiB, the client needs an
  explicit server offer for archive verification. A client with no
  previous listing checks one entry and remembers the result in memory.
  Without the offer, the upload keeps its ticket.
  When the local index matches an explicit
  base, the SDK can let the conditional PATCH check that base. A stale
  writer may send the ZIP before receiving a conflict. No-change results
  and staged transfers still require a current head check. If the changes
  route returns 404, the SDK checks the revision on a one-entry listing.

Links, deletions, copies, overwrites, path rebases, pending captures
and explicit retry keys keep the upload plan. A 405 or 501 permits
fallback to the plan. A conflict or failed digest check stops the write.

For a ZIP up to 64 MiB without filters or other native transfer options,
the CLI uses `PATCH /files/content` to merge up to 1 MiB. For a larger
merge, it stages the ZIP and publishes a revision with an `import`
operation. Only explicit replacement uses `PUT /files/content`.
The CLI options change how it handles bytes. The [HTTP contract](#http-v2)
uses the path type for reads and `Content-Type` for direct writes.

`download --zip` uses [CheckoutZIP](../sdk/checkout_zip.go). A single
GET identifies the revision and returns the bytes. The SDK rejects file
responses and signed redirects before writing. It streams the directory
to a temporary file beside the destination and checks the ZIP end record.
PackFS emits no ZIP comment, so this check needs only the final 22 bytes.
An interrupted transfer leaves the previous destination in place.

Native ZIP import validates the selected paths, follows no links and counts implicit
parent directories. The SDK uses the ZIP as its source for files up to
1 MiB. It stages larger files under private temporary names for random access
and multipart retries. It deletes the temporary directory on return. Both
sources use the same comparison, packing and commit code as directory sync.

`GET /files/content?path=/&revision={id}` streams the root directory as a ZIP.
The server resolves the revision once, validates symlinks and writes the
selected entries. It reuses compressed ZIP ranges where possible. The
response creates no storage objects and has no separate ID. Clients
must close and validate the ZIP before publishing it elsewhere.

Use the same GET for every regular file. A 200 response streams its bytes.
For a file larger than 1 MiB that occupies one complete cloud object, the
server can return 307 with a signed HTTPS URL in `Location`. The URL is
valid for ten minutes and permits byte ranges across upload boundaries.
The SDK follows it with a fresh request without PackFS credentials. If the
provider requires extra headers, PackFS streams the content instead.
After an unexpected EOF with a known length and a strong ETag, the SDK can retry
twice from the next byte. It accepts only a 206 response with the same ETag,
matching length and exact remaining byte range. On failure discard partial output.
Disk files, ZIP entries and older multi-object files use the PackFS stream.
A client never gets a URL for a pack that contains other files.
For a pinned cloud read, a node with a cache can fetch the head and the
requested immutable view in parallel. It checks retention against the
authoritative head before using that view or following any page reference.

For a new directory with 256 to 10,000 regular files up to 32 KiB each,
the SDK can request `application/vnd.packfs.selection-v1` on the pinned
content GET. The request needs the full inventory and at least two workers.
The server indexes frames by ascending UTF-8 file path, excluding directories.
The SDK uses the pinned listing to create directories and verify each file.
It can write the first complete batch while later frames arrive. A ZIP in
the same response works with earlier servers. No retry follows a broken
stream. A plain directory GET still returns ZIP.

A sparse pull requests individual files or batches of up to 10,000 selected names
and at most 1 MiB of path bytes per SDK batch.
PackFS combines nearby byte ranges within an 8 MiB window. It never signs the
underlying pack. Exclusions disable the full ZIP shortcut. A dense pull can
use a complete ZIP. The SDK fetches large files separately when a full ZIP is inefficient. The SDK verifies each selected file digest.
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

For ZIP and selected-file downloads, read up to six independent ranges
of at most 32 KiB each in parallel. Emit results in pack order and check
each range length, including cache hits. Larger windows use the existing
streaming path. This changes latency without merging unrelated objects.

For an existing directory, the SDK can apply verified files during the
storage read. It requests this mode on `POST /files/content` for selections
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
encoded by the server. A direct object has no recipe. The SDK avoids a full directory ZIP
when a large file can use a delta, or when selecting at most 10,000
changed names can skip more than 64 KiB.

For a pinned update of a single indexed file, the default SDK can request the
listing and the delta in one `GET /revisions/changes`. It sets `Accept` to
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

`POST /files/content` takes `path` and `revision`. Send one of these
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
| GET, HEAD | `/files/content` | Read `path` at an optional `revision`. A file returns bytes or a [307 redirect](#zip-export-and-checkout). A directory returns ZIP bytes. HEAD returns only the headers. |
| PUT | `/files/content` | Write to `path`. `Content-Type: application/zip` replaces the entire directory. Send `application/octet-stream` to store the request body as one file. Returns the published revision. |
| PATCH | `/files/content` | Merge an `application/zip` body up to 1 MiB into the directory at `path`. Keep unrelated entries. Return the published revision. |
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
Export needed inputs while the revision is retained. A ZIP export
never extends retention. Saving a revision ID alone cannot keep data live.

### Reading and writing content

The same `/files/content?path=…` URI serves a file or a directory. Use
`path=/` for the root. GET and HEAD resolve the path at the requested
revision. A regular file has type `application/octet-stream` even if it
contains a ZIP. A directory has type `application/zip`. A directory GET
streams entries relative to that directory without a separate stat request.

A PUT accepts up to 64 MiB. The client declares its intent using
`Content-Type`. Only `application/zip` requests unpacking. It replaces the
whole target directory in one revision. A missing content type stores
raw bytes. Filenames and file signatures never trigger unpacking. A broken
ZIP leaves the tree unchanged. Use `baseRevision` to protect against
concurrent writes, or sync to merge selected changes. The old `format`
query parameter is rejected for all methods on `/files/content`.

PATCH applies a ZIP in one revision. Standard clients use `application/zip`.
The optional `X-PackFS-Content-SHA256` header carries the lower-case hex
digest of the entire ZIP. The server rejects a mismatch before publication.
The native small-edit path sends this digest because member CRCs exclude
names and file modes. Upgrade servers first if this check is required.
Older servers with PATCH support can ignore the header.

A native directory listing can return `X-PackFS-Verified-ZIP: 1`.
The SDK checks for this offer on first uploads and on edits with an
encoded size above 64 KiB. Without the offer, those writes use tickets.
With it, the client sends `application/vnd.packfs.verified-zip.v1` by
PATCH with one archive digest and an explicit base. Use `0` for a new
root and a revision ID for edits. A node without this media type rejects
the PATCH. Edits up to 64 KiB on an existing root keep the standard
ZIP media type and send the digest header.
Use the same `baseRevision`, `Idempotency-Key` and bytes for a retry.
Never retry a failed PATCH as PUT. PUT removes entries absent from the ZIP.

An upload ID tracks **unfinished writes**. It ties signed parts, expected
hashes, multipart receipts and retries to one plan. Exposed bytes change
only after publication. Reads already have an immutable source, so the
client can retry with its revision ID. A signed download URL has its own
short lifetime. No server-side download record is needed.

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
| `copy`, `move` | `from.path`. Copy can use a retained revision ID in `from.revision`. Set `overwrite` to replace the destination. Copy from an older revision back to its path to restore it. |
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
the selected directory. Each upload uses one immutable
`uploads/{id}/plan` with a kind, an expiry and optional multipart IDs.
Part PUTs use the same validation for both kinds. Publication checks the
kind before changing the tree. A sync plan carries a complete edit and
its precondition. A staged file needs a separate operation with its path.

### Optimized transfers

The SDK implements sync as a workflow over the same three resources.
All paths below are relative to `/api/v2`.

| Method | Path or representation | Purpose |
|---|---|---|
| GET | `/files?recursive=true&descendantsOnly=true` | Scan descendants. For an empty first page at a non-root path in an existing revision, `entry` identifies a file or empty directory. A missing path returns `missing: true`. If neither field is present, the SDK checks the same revision with stat. |
| GET | `/revisions/changes?since={id}` | Resolve the current head and compare in one request. Optionally set `revision` to select a specific target and negotiate a file delta. |
| POST | `/files/content` | Send a selection for a ZIP or a packed stream. To request a file delta send a delta request and `Accept: application/vnd.packfs.delta.v1`. |
| POST | `/uploads/chunks` | Ask which verified chunks the base can reuse. |
| POST | `/uploads?mode=sync` | Stage a complete plan. Supply the same mode and body to `/uploads/{id}/resume`. |
| POST | `/revisions?uploadId={id}` | Publish one sync plan with optional multipart receipts. The plan already contains the base and retry token. |

The server checks retention before sending a representation or returning
304. Keep separate validators for file bytes and metadata. Use a separate
HTTP client for provider URLs. Never forward the service bearer token.
