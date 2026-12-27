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
│   └── <first-index>.blob       complete multipart file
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

Each server caches up to 64 MiB of immutable encoded data. Concurrent requests
for the same object range share a read. A scan can fetch six pages in parallel.
The server always reads the current head from storage. A local cache miss does
not require coordination between nodes.

## Publication

1. The SDK lists a fixed revision, inventories local names, then hashes regular files
   with up to eight workers. It compares paths, digests and modes.
   A no-change sync returns that revision. A normal sync enumerates local names.
   With `Options.CacheDir` it reuses hashes for stable file metadata and applies
   `/changes` to a cached remote listing. A missing revision or invalid index
   causes a fresh listing. Use `Verify` to bypass both caches. The index is
   disposable. It cannot detect edits that preserve all recorded metadata.
   A targeted single-file sync reads the applicable index pages.
2. The SDK groups files up to 1 MiB into ordinary ZIP packs with at most 10,000 entries
   and a 64 MiB limit. Each larger file gets one object. The SDK computes SHA-256
   for the file and its transfer parts in the same pass. It retains small encoded
   packs within an 8 MiB estimate.
   It regenerates larger packs for transfer and checks their digests. One ticket allows up to 10,000 parts.
3. A ticket specifies the base, scope, path changes and expected object hashes.
   It expires in one hour. The server chooses unique immutable keys under `uploads/`.
   The client sends a ZIP pack or a file up to 64 MiB with a signed create-only PUT.
   Larger files use [multipart upload](#multipart-upload). Disk clients use service PUTs.
   Never attach the service credential to a signed URL.
4. Commit reads and validates each new object, including ZIP names, types, offsets, CRC,
   inflated size and SHA-256. This costs one full validation read of each uploaded object.
   A page contains up to 512 ordered entries. Each entry points at a slice of a pack
   or a whole file object. Readers also accept older lists of segments.
   Changed pages get new keys.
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
                                  list parts <---------- check order and sizes
                                  complete   <---------- use provider ETags
                                  one object ----------> verify hashes and CRC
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
copies matching 64 MiB parts from the base object at the same offsets. It
returns `copied` instead of a PUT URL for each copied part.

The committing node combines client ETags with receipts for copied parts.
If receipts are incomplete, it lists provider parts and checks their sizes
and numbers. It completes the upload with a
create-only condition. A retry can find an existing object after a lost
completion response. The node streams that object once to check part digests,
file length and file digest. It computes the ZIP CRC during this read. A
checksum error leaves the head unchanged. Use a new ticket for a bad sealed object.
A successful retry with a retained receipt skips completion and verification.

The SDK allows up to 30 minutes for commit and archive creation. Shorter
caller deadlines and HTTP timeouts still apply. The upload must finish
validation before its one-hour ticket expires.

If ticket creation fails or the base is stale at commit, the server tries to
abort outstanding parts. Configure the bucket to
abort abandoned multipart uploads after the one-hour ticket lifetime. Allow
the service to start uploads, upload and list parts, complete and abort.
Root GC removes unreferenced completed objects after its grace period.

Disk mode streams staged parts into one temporary file during verification.
It publishes the file atomically and removes the parts. Reserve up to twice
the file size on the server for this step. When upgrading, drain outstanding
cloud tickets before switching the writers. Older committed revisions remain
readable without a migration.

## Failure handling

| Condition | Observable state | Caller action |
|---|---|---|
| A PUT fails or the ticket expires | Uploaded parts alone never change the head. | Check the current revision. Request another ticket for expired uploads. |
| Two nodes publish from the same base | The conditional write selects one head. The other writer gets HTTP 409. | Read the winner, reconcile the changes and use a new base and token. |
| A commit response is lost | The retained receipt identifies the operation. | Retry the same unexpired ticket. Check the head if the receipt has expired. |
| Archive creation stops before the metadata write | There is no readable archive yet. | Retry with the same retained working revision. |
| A checkout stops midway | Some local paths can already have new content. | Retry the pinned revision or switch to a fresh directory. |

Use the [migration procedure](../README.md#storage-and-migration) to move files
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
Disk files, ZIP entries and older multi-object files use the PackFS stream.
A client never gets a URL for a pack that contains other files.
A sparse pull requests individual files or ZIPs with up to 1,024 selected names.
PackFS combines nearby byte ranges within an 8 MiB window. It never signs the
underlying pack. Exclusions disable the full ZIP shortcut. A dense pull can use a complete ZIP. Large files use individual downloads unless the full frozen archive is selected. The SDK verifies each selected file digest. Pull writes temporary files and renames each one separately.
A local checkout can be partially updated after a failure. Retry against the same
revision, or use a new directory for an atomic workspace switch.

## HTTP contract

All routes are relative to `/api/v1`. Supply `Authorization: Bearer …` and
`X-Grove-Root`. Use normalized absolute paths without a trailing slash except `/`.
JSON write requests accept `base` and `clientToken`. Pass a different token per
logical operation. A revision ID is local to a root. `0` is the initial empty tree.

| Method | Path | Input and result |
|---|---|---|
| POST | `/uploads` | Path, parts, optional fileCount, directories, remove and overwrite. Returns uploadId, expiry and ordered targets. |
| PUT | `/uploads/{id}/{part}` | Zero-based part number. Use this route only when the target URL is empty. |
| POST | `/uploads/{id}/resume` | Repeat the upload plan to renew targets before the original expiry. |
| POST | `/uploads/{id}/commit` | Optional `etags` map keyed by zero-based part index. Atomically publishes a revision after validation. |
| POST | `/downloads` | Supply path, revision and paths. Returns a ZIP relative to path. |
| GET | `/files` | Recursive path listing. Supply limit 1–10000, cursor and the first page's revision for the next page. |
| GET | `/files/stat` | Path and optional revision. Returns type, size, mode and digest. |
| GET | `/downloads` | Path and optional revision. File bytes, directory ZIP, or `format=direct` for an optional signed URL. |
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
