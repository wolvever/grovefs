# PackFS user manual

PackFS stores a source tree and its revision history in a private object prefix.
Two or more service instances can share a bucket. Local tests can share one data directory.
The Go SDK uses [base-go](https://github.com/wolvever/base-go). The standalone server uses net/http.

- [Design and HTTP contracts](design.md)
- [Go SDK](../sdk/client.go) and [directory transfers](../sdk/sync.go)
- [Benchmarks, results and reproduction steps](perf.md)
- [Benchmark preparation](../bench/prepare.py) and [recorded data](../bench/results/)
- [CLI skill](SKILL.md)

## Run

Use a Go 1.27 toolchain or later.
Run `make ci` to build both executables. Add `output/bin` to your PATH.
Set `PACKFS_TOKEN` to the same random service secret on the server and in the trusted client.
Use at least 16 bytes. Keep the secret out of shell history.
Run the server on loopback or behind a TLS reverse proxy.

```sh
packfsd -listen 127.0.0.1:7881 -store disk -data ./data
```

In a second terminal set `PACKFS_URL=http://127.0.0.1:7881`.
The service credential has access to all roots. Use a separate API to authorize end users.

The CLI and SDK use `/api/v2`. Keep the service and clients on a matching release.

### Work with files

Choose the same `--root` on all commands for one project. The default is `/`.
Remote paths start with `/` inside that root. Set `REV` to the `revision` field
of a successful write.

| Command | Default | Options |
|---|---|---|
| `packfs upload LOCAL REMOTE` | Send a file or merge a directory. | `--extract` unpacks a ZIP. `--overwrite` replaces the target directory. |
| `packfs download REMOTE LOCAL` | Save a file or restore a directory tree. | `--zip` saves a directory as one ZIP. `--revision` selects a retained version. |
| `packfs sync LOCAL REMOTE` | Send local edits to the server. | `--pull` reverses the direction. `--watch` tracks local changes. The local path always comes first. |

```sh
packfs upload ./src /src
packfs sync ./src /src --delete --dry-run --exclude node_modules
packfs sync ./src /src --delete --exclude node_modules
packfs download /src ./copy
packfs revision list
packfs revision get "$REV"
packfs changes /src "$REV"
packfs sync ./sandbox /src --pull --delete --revision "$REV"
packfs restore /src --revision "$REV"
```

A single file needs a full remote filename. Downloads refuse to replace
an existing file unless you add `--overwrite`. Ordinary uploads and file
checkouts can skip unchanged bytes through the local sync index.
Use `revision stage` to upload a file without publishing it.
On sync, `--delete` removes destination paths missing from the source.
Check the same command with `--dry-run` before a destructive sync.
You can download a new empty root. PackFS rejects `sync --pull --delete`
against a root with no revision. A missing file list or incomplete change
response also stops the pull before it can delete local files.

```sh
packfs mkdir /demo
packfs touch /demo/new
packfs upload ./main.go /demo/main.go
packfs ls /demo
packfs stat /demo/main.go
packfs cat /demo/main.go
packfs cp /demo/main.go /demo/backup
packfs mv /demo/backup /demo/old
packfs rm /demo/old
packfs clear /demo
packfs rmdir /demo
```

Set `REV` to a revision ID. `packfs ls /demo --revision "$REV"` streams one JSON document. Without
`--revision` the first page selects the revision. Check the exit status
before using the output. Discard partial JSON if a later request fails.
In Go, use `client.WriteListing(ctx, "/demo", rev, writer)` for the same
behavior or `client.Walk(ctx, "/demo", rev)` for a typed listing.

`touch` creates an empty regular file and returns HTTP 409 if the path exists.
`rm`, `rmdir` and `clear` check the target type and delete at the inspected
revision. If another write wins, they return a conflict. Check the new contents
before repeating the command. Use `--base` to require a specific revision.

### Transfer a ZIP

The filename never selects the transfer mode. To store and fetch the ZIP
as a file, use ordinary transfers.

```sh
packfs upload ./source.zip /source.zip
packfs download /source.zip ./copy.zip
```

To convert between a local ZIP and a remote directory, use these options.

```sh
packfs upload ./source.zip /src --extract
packfs download /src ./build.zip --zip --revision "$REV"
```

`--extract` requires a regular ZIP file. By default, it merges the entries
and keeps unrelated remote files. Add `--overwrite` to replace the entire
remote directory. See [upload limits and temporary space](#plan-an-upload).

`--zip` requires a remote directory. It saves the selected directory as a
single ZIP with relative paths. Use `--revision` to read history or
`--base` to require a specific current revision. Do not combine these
flags on a download. Allow space for a temporary ZIP beside the
destination. Use `--overwrite` to replace a local ZIP after the download
succeeds. For filters, a dry run, verification, cache reuse or worker
settings, use a regular checkout without `--zip`. Outside Windows, the
default no-overwrite operation requires local hard link support.

### Save a point in time

Use the revision ID for an immediate checkout. Saving an ID does not
extend retention. PackFS keeps the latest 512 revisions by default.
Before the revision leaves history, save a ZIP to storage that you control.
Verify it before recording a durable build input. PackFS streams the ZIP and
keeps no copy. After expiry, use that ZIP to import the files again.

```sh
packfs download / ./evaluation --revision "$REV"
packfs download / source.zip --zip --revision "$REV"
```

To restore retained content, set `HEAD_REV` to the current head. The restore
publishes a new revision. A concurrent write returns 409.

```sh
packfs restore / --revision "$REV" --base "$HEAD_REV"
```

### Publish workspace edits

Set `--base` to the checkout revision, or `0` for an empty root. This checks
the remote revision. It does not freeze local files. For a consistent
workspace, keep writers paused until sync finishes. Choose one of these
commands.

```sh
packfs sync ./workspace / --base "$REV"
packfs sync ./workspace / --base "$REV" --change src/main.go --allow-disjoint
```

The first command scans the directory. The second checks only named
changes. Repeat `--change` for each known file relative to the workspace.
Add `--delete` to remove missing files within the selected scope.
`--allow-disjoint` permits unrelated changes since the base. A conflict reports
the first overlapping path. Reload the latest revision and reconcile that file.
A final concurrent commit can still return 409. If the base expired, start from
a fresh checkout. After a lost CLI reply, inspect history before retrying.

### Use several servers

Use a separate root for each independent workspace. Writes to different
roots can proceed in parallel. For several workers on one workspace,
pin all build inputs to the same revision. A series of reads of the
latest revision can span a commit. Servers can share a bucket and prefix,
or processes can share one local disk with file locks and atomic rename.
Use the same retention policy on every server.

Each root publishes one revision at a time. When writers share a base,
one strict write can win even if the files differ. After HTTP 409,
check the changes before retrying. Retry a lost SDK response using the
same request and token while its receipt is retained. Use an explicit base
for large uploads. A chunked upload without a base can keep the original
parts until garbage collection. See the [parallel trials](perf.md#parallel-reads-and-writes).

### Capture a workspace

Use [Go SDK capture](../sdk/workspace.go) when the agent must resume
editing during the upload. Pause writers before calling `Capture`.
It copies the workspace into a private temporary directory. Keep the
temporary directory outside the workspace. If you omit `Base`, the SDK
uses the current remote revision at the start of capture.

```go
capture, err := client.Capture(ctx, "./workspace", "/", packfs.CaptureOptions{Base: rev})
// Resume local writers here, even if staging failed.
if err != nil { return err }
defer capture.Close()
plan, err := capture.Commit(ctx)
```

Set `Changes` to a list of relative filenames to copy only known edits.
If you already have an immutable mount, pass its path with `Sealed: true`
to skip the copy. Keep that mount unchanged until `Close`. Always close
the capture. If a commit reply is lost, retry `Commit` on the same open
capture before the ticket expires.

### Publish several edits together

Use `packfs apply edits.json` or `packfs apply -` for up to 8 MiB of
UTF-8 JSON. Supply 1–10,000 [operations](design.md#http-v2). PackFS
applies them in order and publishes one revision if all succeed.
Pass the base and token as flags. The following example requires
an empty root.

```sh
packfs apply - --base 0 --client-token first-edit <<'JSON'
{"operations":[{"op":"mkdir","path":"/src"},{"op":"create","path":"/src/empty.txt"}]}
JSON
```

Stage each nonempty file or ZIP to get an operation with its upload ID
and completion receipts. Staging leaves the current revision unchanged.
Use `--zip` to merge a ZIP or `--zip --replace` to replace a directory.
This example needs a local `main.go`, the previous result as `HEAD_REV`,
and a new token in `WRITE_KEY`.

```sh
packfs revision stage main.go /src/main.go > operation.json
python3 -c 'import json; print(json.dumps({"operations": [json.load(open("operation.json")), {"op": "mkdir", "path": "/docs"}]}))' > edits.json
packfs apply edits.json --base "$HEAD_REV" --client-token "$WRITE_KEY"
```

Save the complete `edits.json`, base revision and token for a retry.
Use each upload ID once per batch. Leave time for the server to stage
metadata before the earliest ticket expires. If a ticket expires before
the server starts the head write, the batch cannot publish.
Set a different token for a different logical write. Re-running a
convenience upload can start a fresh staging session. If its publication
reply was lost, check revision history before starting another upload.

### Inspect a revision

```sh
packfs glob '/src/**/*.go' --revision "$REV"
packfs grep 'func main' /src --limit 10 --revision "$REV"
packfs cat /src/main.go --lines 2:10 --revision "$REV"
packfs history /src/main.go --limit 20 --revision "$REV"
```

`glob` and `grep` return up to 100 hits by default, with a maximum of 1,000.
Each checks up to 16 listing pages or 16,384 entries. `grep` searches for
literal text. It skips binary files and files above 1 MiB. It reads up to
64 files or 8 MiB. Check `truncated` before treating a search as complete.
`cat --lines` selects up to 1,000 inclusive, one-based lines of a UTF-8 file up to
1 MiB. `history` compares up to 20 revisions by default and 100 at most.
It stops at an expired parent and marks the result as truncated.

### Plan an upload

A root can hold 200,000 files and 200,000 directories. The virtual root does not
count as a directory. Directory sync groups small files into ZIP packs.
With default settings on S3 or BOS, sync stores each file larger than 1 MiB
in a separate object. Up to 64 MiB, it uses one PUT. Above 64 MiB, it
sends parts directly to the provider. The provider joins them on commit.
The CLI uses the same commands for all file sizes.

On an empty root, a directory of regular files can use one verified ZIP
after the first listing. Both the data and the ZIP must fit in 1 MiB.
An empty subdirectory still uses the upload plan. Allow PATCH through
the proxy. Upgrade all servers before upgrading the CLI. If different
nodes handle the listing and the write, an old node can reject the new
ZIP type. Finish pending uploads with the same CLI build. Changes to
compression can change ZIP digests and require a new upload plan.

For an existing ZIP, use `packfs upload source.zip /src --extract`. The CLI
can send a ZIP up to 64 MiB as one object. For a merge up to 1 MiB, it
uses PATCH. Larger merges up to 64 MiB use a staged ZIP. Use `--overwrite`
only to replace the directory. For a direct ZIP write up to 1 MiB, the CLI
can retry a transient failure with the same bytes and write key. For a
manual retry, supply the same explicit `--base` and `--client-token` from
the first attempt. A fresh base can cause a conflict after a lost reply.
The CLI preserves executable bits,
empty directories and safe relative links. For larger ZIPs, filters or
native sync options, the CLI uses `client.Import`. This path reads small
files from the ZIP and stages larger members in a temporary directory.
Allow space for all uncompressed members larger than 1 MiB. The SDK removes
the temporary files on return. Both ZIP paths reject duplicate entries,
unsafe links and unsupported file types before publishing a revision.
Ordinary directory uploads can skip external links. Check the skipped count.

Preview a tree before uploading. A push preview reports `packs` and `blobs`
without sending data. `blobs` counts transfer parts. A 130 MiB file uses three
parts and one cloud object. The `changed` count includes directories.

```sh
packfs upload ./src /src --dry-run --exclude node_modules --exclude .git
packfs upload ./src /src --exclude node_modules --exclude .git
```

Each `--exclude` matches a complete name at any depth. The CLI does not read
`.gitignore` or silently discard dependencies. Repeat the option on every sync.
A sync with `--delete` protects excluded paths. An upload with `--overwrite`
replaces the entire destination, including previously uploaded excluded files.

## Repeated transfers

```sh
packfs sync ./src /src --watch --exclude node_modules
packfs sync ./src /src --verify
```

Native sync saves an index and upload progress in the user cache. Set
`PACKFS_CACHE_DIR` to a private directory outside the source. Repeat a failed
command before the ticket expires to reuse completed parts. Use `--verify`
after tools restore timestamps or when you suspect stale local data.
Watch mode verifies the directory at startup and every 15 minutes. It
checks pending edits every 100 ms. A lost event or an uncertain directory
change triggers a full check. Use `--delete` only if
remote deletions should follow local deletions. A concurrent change to the
remote base stops the watch. Reconcile both copies before restarting it.

### Transfer settings

Set `--scan-workers` to 1–16 for local inspection. The default (`0`)
selects eight readers. On Windows, an initial scan with at least 1,024
entries can use up to 16. With automatic settings, a first upload can
hash small files while it compresses the previous batch. Set `--workers`
to 1–8 for checkout and the shared pool of ZIP, file and multipart uploads.
The default is four. These settings do not change ZIP entry order.

To compare performance on your disk, check out a
fixed revision into a new directory. Existing directories update one file
at a time and can contain a partial update after a failure.

```sh
packfs download /src ./checkout --revision "$REV" --workers 4
packfs sync ./src /src --scan-workers 4 --workers 2 --delete --dry-run
packfs upload ./data.bin /data.bin --part-mib 16
```

The default part size is 64 MiB. Use 5–64 MiB for standalone files.
A large file can require a larger part size to stay within 10,000 parts.
Keep the size stable across updates to permit server-side part reuse.
For disk files over 1 MiB and below 8 MiB the server tests whether compression
saves space. Disk blobs from 8 MiB to 8 GiB use chunk recipes. Ordinary cloud files
support direct signed reads. Files stored as chunks use the PackFS service.
For builds that accept ZIP, use `download --zip` to skip a checkout.

### Refresh many small files

Use `packfs sync ./checkout /src --pull` to update an existing checkout.
The SDK can start applying small files while it receives the rest of
the selection. This works with existing packs and needs no extra flag.
Older servers can return a ZIP. Each replacement is atomic. If the
transfer stops, completed files can already contain the new data.
Repeat the pull at the same revision to finish. A pull can overwrite
local edits. Use `--dry-run` to check the paths first.

### Transfer large files after an edit

For repeated edits to a large file, use `--chunk-files` on the first
upload and subsequent updates. The SDK negotiates missing chunks for
files over 1 MiB and up to 8 GiB. The option costs CPU and can save
network traffic. Use ordinary uploads when a direct object URL is required.

```sh
# Publish the first version and create a separate checkout.
packfs sync ./src /src --chunk-files
packfs download /src ./checkout

# After editing ./src, refresh the existing checkout.
packfs sync ./src /src --chunk-files
packfs sync ./checkout /src --pull
```

A pull automatically reuses matching bytes from an existing file.
Keep the same local directory and client cache to avoid rebuilding
the local chunk list. A missing recipe or unavailable base can require
a complete download. PackFS checks the target SHA-256 before replacing
the file. A failed update leaves that file intact. Check `sent` for the
response payload and `bytes` for the logical size of changed files.
A pull overwrites local edits at changed paths. Use `--dry-run` first
when the destination contains work to keep.

Two more settings reduce duplicate data.

- `packfs sync ./src /src --reuse-files` checks up to 1,024 candidate digests.
  It can reuse verified content from this directory or the same upload.
  This can save transfer bytes for renames and copies. A sync with `--change` only
  checks files in the batch. No permanent content index is created.
- `packfsd -store disk -reuse-chunks` shares up to 4,096 verified chunks between
  files during one upload. The client still sends the bytes. Equal chunks within
  one file and at the same path in its previous version already share storage.
  The setting has no effect on S3 or BOS.

## HTTP clients

Read a file or directory with the same URL. A directory GET streams a ZIP.
A normal file GET returns its bytes or redirects to the storage provider.
Set `revision` to read a retained version. Omit it for the current tree.

```sh
curl --fail-with-body \
  -H "Authorization: Bearer $PACKFS_TOKEN" \
  -H "X-PackFS-Root: /shop" \
  "$PACKFS_URL/api/v2/files/content?path=/store&revision=$REV" -o store.zip
```

To replace the entire `/store` directory, send the ZIP with
`Content-Type: application/zip`. To keep the ZIP as a single file instead,
use `Content-Type: application/octet-stream` with a file path such as
`/store.zip`. Remove the old `format` parameter from content URLs.

```sh
curl --fail-with-body -X PUT \
  -H "Authorization: Bearer $PACKFS_TOKEN" \
  -H "X-PackFS-Root: /shop" \
  -H "Idempotency-Key: $WRITE_KEY" \
  -H 'Content-Type: application/zip' \
  --data-binary @store.zip \
  "$PACKFS_URL/api/v2/files/content?path=/store&baseRevision=$HEAD_REV"
```

Send at most one `Idempotency-Key` header. Use valid UTF-8, up to
128 bytes. Repeated headers or invalid UTF-8 return HTTP 400. For a
retry after a lost response, keep the original key, base and request.
Use a new key for a changed request. If PackFS cannot verify the
retained revision or the current view, it can return a metadata error
even if the first write succeeded. Stop writes and check the root before
you retry. A successful retry confirms the receipt and views. Run a
full content check to verify file data.

Read the result's `revision` and use it on later list and content requests.
To merge a ZIP up to 1 MiB, change `-X PUT` to `-X PATCH` in the example
and use a new write key. PATCH keeps unrelated files. If the server rejects
PATCH, do not retry with PUT. Use the staged upload API for larger merges.

To verify the ZIP including its names and file modes, send one
`X-PackFS-Content-SHA256` header with the 64 lower-case hex digits of
the ZIP digest. Upgrade the server first. Older versions can ignore
the header. The SDK sends it automatically for eligible small edits
in `Sync` and `SyncChanges`.
Use `GET /api/v2/revisions/{revision}/changes?from={base}&path=/store`
to discover changed or removed paths. A direct download can return a
temporary redirect. Send the service credential only to PackFS. The
SDK handles the redirect separately. See the [v2 contract](design.md#http-v2).

## Go

Run `go get github.com/wolvever/packfs/sdk@latest`. Import `github.com/wolvever/packfs/sdk` as `packfs`. The SDK does not import the server or cloud storage drivers.

```go
client, err := packfs.New(endpoint, token, "/project")
if err != nil { return err }
plan, err := client.Sync(ctx, "./src", "/", packfs.Options{Delete: true})
if err != nil { return err }
_, err = client.Sync(ctx, "./eval", "/", packfs.Options{
    Pull: true, Revision: plan.Revision,
})
return err
```

For a service that sends concurrent requests to one HTTP/1.1 endpoint,
share a transport across clients. With eight concurrent requests,
try eight idle connections per host. This can reduce repeated connects
and local port use. It keeps more sockets open. Measure with your
workload before changing the limit. The [pool benchmark](../server/stale_pool_test.go)
uses `base "github.com/wolvever/base-go/sdk"` and the following setup.

```go
tr := http.DefaultTransport.(*http.Transport).Clone()
tr.MaxIdleConnsPerHost = 8
defer tr.CloseIdleConnections() // at service shutdown
hc := &http.Client{Transport: tr, Timeout: time.Minute}
signer, err := base.NewBearerSigner(token)
if err != nil { return err }
api, err := base.NewClient(base.Config{Endpoint: endpoint, Signer: signer, HTTPClient: hc})
if err != nil { return err }
client, err := packfs.From(api, "", "/project")
if err != nil { return err }
```

Use your own transport if you replaced Go's default transport.
Use separate signers for different credentials.

`client.Download(ctx, path, revision, writer)` writes the file bytes or a
directory ZIP to the writer. The path type determines the output.
To extract files directly into a local directory, use `Sync` with `Pull: true`.
The SDK handles both streaming and redirects. With a custom
HTTP client, read the body on 200. On 307, send a separate GET to
`Location` without PackFS credentials. Treat the signed URL as a secret.
See [direct reads](design.md#zip-export-and-checkout).

Use `client.MergeZIP(ctx, path, base, token, reader, size)` to merge up
to 1 MiB in one request. For a larger ZIP, use `StageZIP` and `Publish`.

### File and directory reads

For a preview, send one HTTP byte range to `GET /api/v2/files/content`.
For a verified, nonempty file of at most 1 MiB in one segment, the server
sends `Accept-Ranges: bytes`. It checks the entire file before returning a slice. A
cached copy can supply the verified bytes. Use `If-Range` with its strong
ETag to resume. Validate status 206 and `Content-Range` before appending.
A stale validator or an unsupported range can return 200. In that case
start over with the full body. An unsatisfiable range returns 416 for
a nonempty range-capable file. Directory exports and larger streams keep
their normal behavior. Signed redirects follow the provider's range rules.

Use `client.List(ctx, path, rev, cursor, limit)` for a recursive page or
`client.ListPage(ctx, path, rev, cursor, false, limit)` for direct children.
Pass the returned revision and cursor to read the next page.
`client.Changes(ctx, path, from, "")` compares with the current head in
one native request. Supply a target ID to compare two retained revisions.

`packfs.From` accepts a configured transport. Leave its prefix empty to use `/api/v2` or pass the exact proxy path.

### Stage and publish

Use the default client from the first Go example. This example merges
a ZIP and deletes one file in the same revision, then exports that revision.

```go
upload, err := client.StageZIP(ctx, "./changes.zip", "/store", "merge")
if err != nil { return err }
edits := packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
    upload,
    {Op: "delete", Path: "/store/old.css"},
}}
revision, err := client.Publish(ctx, baseRevision, writeKey, edits)
if err != nil { return err }
return client.Download(ctx, "/store", revision.ID, zipWriter)
```

Use `client.StageFile` for a standalone presigned upload. For manual part
transfers, call `BeginUpload`, send each part with `PutPart` and keep the
returned ETags. Use `ResumeUpload` with the same plan before the ticket
expires. Include the [required receipts](design.md#http-v2) in the
operation and send it with `Publish`.
Pass an explicit stable token and reuse the same operations
to retry publication across process restarts. Use `CheckoutFile` when writing
a downloaded regular file to disk with size and digest verification.

For a directory, `CheckoutZIP` saves a local ZIP with one content request.
New exports mark non-ASCII paths as UTF-8, including exports of old revisions.
This can change the archive digest without changing any file content.
It checks the response type, revision and ZIP end record. It does not
read each member to verify its checksum. The destination must be new
unless you specify `Overwrite: true`.

```go
err := client.CheckoutZIP(ctx, "/store", "./build.zip", packfs.Options{Revision: rev})
```

For directory transfers use `Sync` or `SyncChanges`. The lower-level
`Begin`, `Put` and `Commit` methods accept native sync plans.
Keep these tickets separate from staged uploads for `Publish`.

## Storage and migration

PackFS uses the `packfs/v1/` storage prefix and `X-PackFS-*` HTTP headers.
Before an SDK upgrade, finish or retry pending uploads with the original
binary. If the commit response was lost, check revision history before
starting another upload. A new encoder can change ZIP digests and require
a new ticket. A token already committed for a different plan can return HTTP 409.

For a server upgrade, pause writes, drain uploads and stop collectors.
Back up the root.
Upgrade all readers, writers and maintenance jobs, then check a read before
resuming writes. Ordinary heads use version 1. New views and chunk recipes
use version 2. Linked, replayable and automatic snapshot roots can use
[other head versions](design.md#metadata-contract).
Unversioned heads and views require the old reader. Export named revisions
before retiring the old service. Resolve all old retention names with that
service before opening the root for new writes.

Old builds could store separate ZIPs under `archives/`. Export any required
content with the old server first. If a retained tree uses old ZIP index or
payload keys, export its files and import them under a new root. File import
assigns new revision IDs. Keep the original root until you verify the new
content and update all consumers. The new server rejects these old references.
It does not migrate or remove the old objects.

### Move a root to a different storage prefix

Keep the same logical root. Stop writes and collection. Use the same
provider settings for all commands. The default prefix is `packfs/v1`.
To keep using the original storage location, pass its relative prefix to
`-prefix` on every server and maintenance command.

```sh
packfsd -store s3 -prefix old/v1 -backup-metadata /project -file metadata.zip
```

Copy the immutable objects, including data packs and large files, to the same relative keys in the new prefix. Use the
provider transfer tool and verify lengths and checksums. Leave the target
head absent. The metadata ZIP alone contains no source bytes.

```sh
packfsd -store s3 -prefix packfs/v1 -restore-metadata /project -from-prefix old/v1 -file metadata.zip
packfsd -store s3 -prefix packfs/v1 -check /project
```

The source prefix must match the backup. Another logical root is always
rejected. A damaged backup, missing data or a different live history stops
the restore. Verify the retained revision IDs and file digests, then change
the service prefix on every node. Keep the old prefix until verification
finishes. To roll back before writes resume, switch back to the old prefix.

Set `PACKFS_BUCKET`, `PACKFS_ACCESS_KEY` and `PACKFS_SECRET_KEY`.
For `-store s3` set `PACKFS_REGION`. Set `PACKFS_ENDPOINT` only for a custom endpoint.
For `-store bos` use an HTTPS regional endpoint such as `https://bj.bcebos.com`.
Use a private bucket. Give the service permission to read, create, conditionally
replace, list and delete objects under `packfs/v1/` and to manage multipart uploads.
Normal startup writes a random private probe key. It checks create-only
writes, stale ETag rejection and the bytes left after a rejected write.
If a connection fails during a valid conditional update, the probe
reads back the value and ETag before deciding whether to retry once.
After deletion, it checks that a delayed conditional update cannot
recreate that key. A failed check stops startup. Read-only maintenance
skips the probe. Configure a bucket lifecycle rule to abort incomplete multipart uploads. Never expire objects in the live prefix by age.

By default, the server reads a new multipart file once to verify SHA-256.
Use the same part size for later uploads. When only the last part changes
and the server can copy the verified prefix, it reads only the last part.
Keep this default for user uploads.
For a private service where every writer is trusted, add `-trust-client-sha256` to the S3 or BOS server command to enable
[provider CRC32 verification](design.md#multipart-verification). The provider
checks the complete file. PackFS checks size and CRC32 without downloading
the object. The writer supplies SHA-256 in this mode.

To migrate, pause writes for the chosen directory. Export it with the old system as
regular files or a ZIP. Import into a new PackFS root. Compare relative names, sizes
and SHA-256 digests. Keep the old export until consumers can read the new revision.
For the reverse direction, export a revision as a ZIP or download it to a clean directory.
IDs, old revisions, permissions outside the executable bit, database rows and journal
records do not cross this boundary. The two stores have independent data formats.

## Maintenance

Run one maintenance operation at a time for the selected root. Supply the
same backend, storage path, retention and token as the service. The example
uses the default disk path.

```sh
packfsd -check /project
packfsd -compact /project
packfsd -gc /project
```

Small edits can [combine cached packs](design.md#automatic-compaction)
as part of the same revision, including on recoverable roots. This can
reduce cold reads at the cost of some repeated bytes in retained history.
On recoverable roots the server can compress a small stored ZIP member
even after a restart. Existing compressed members keep their bytes.
This needs no flag. Use `-compact` for older fragments or after writes
from many nodes. Manual compaction can
publish a new working revision. Collection requires two
observations of an unreachable object at least 24 hours apart.
If removing a previous collection schedule fails, the new schedule can
already be visible. Correct the storage error and run collection again.
Some objects can need another grace period. Never remove them by hand.

### Use existing source ZIPs

A trusted release service can publish an existing ZIP as a PackFS
revision. Keep the upload location, object name and consumer URL.
This is an explicit import for one root. PackFS does not watch a bucket,
list a shared prefix, accept source URLs from HTTP clients or write back to
the original ZIP. By default (`linked`), new PackFS edits stay in the
private namespace. To also create new ZIPs, configure
[release exports](#write-release-zips-by-root).

Use a unique immutable key for each release. Keep all referenced ZIPs
available for the life of the retained revisions and their backups.
If a service overwrites the same key or deletes old objects, use an
ordinary ZIP upload instead. It makes an independent copy.

1. Upgrade all readers, writers and maintenance tools. Use a new root for
   a pilot. Keep the PackFS namespace private, even if a CDN serves the
   original releases. Grant read access only on the source objects.
2. Use the trusted release record to confirm the root, successful version
   and exact ZIP key. Compute SHA-256 over the original ZIP during upload
   or a one-time read. Do not substitute an ETag or a build artifact.
3. Prepare a private JSON file. Each row grants one exact root access to
   one digest at one object key. Use the complete lowercase digest in
   place of the example text.

```json
[
  {"root":"/team/app","key":"existing/versions/v1.zip","sha256":"<64 lowercase hex digits>"}
]
```

4. Pass `-source-zips /private/releases.json` to every server and
   maintenance command for these roots. For a separate bucket on the
   same provider, add `-source-bucket "$SOURCE_BUCKET"`. Both buckets
   use the configured region, endpoint and credentials. Use the usual
   private bucket for PackFS. Without this flag the key belongs to the
   same bucket or disk directory, outside the PackFS prefix.
5. Deploy the grants before publication. The daemon reloads atomic
   replacements. Each maintenance command reads the file once. Keep
   previous grants when adding releases. Invoke the
   following operation from a trusted release job. Pass the current
   revision as `-base` for subsequent releases. Each ZIP replaces the
   entire tree. An edit since that base causes a conflict.

```sh
packfsd -store bos -source-bucket "$SOURCE_BUCKET" \
  -source-zips /private/releases.json -link-zip /team/app \
  -base 0 -sha256 "$ZIP_SHA256"
```

Save the printed revision ID with the release. A retry with the same
base and digest returns its existing ID while the receipt is retained.
Use the usual PackFS clients for reads and incremental edits. For large
collections, enable only selected roots and import older releases in
order as needed. No other roots need bindings.

The compressed ZIP limit is 64 MiB. Normal ZIP validation applies.
Linking reads the ZIP once. A cold content read can also read the
entire ZIP to check its digest, even for a small file. A warm reader
can still serve previously verified bytes if the original changes.
Run `-check` with `-verify-content` for an independent read. Restore the
exact original bytes if the object is missing or changed.

By default, the first link upgrades this root's head to version 2.
An old server or a new server without bindings for this root refuses
to open it. Keep the grants and ZIPs in a separate backup. To stop using
external sources, export and verify a revision, upload it to a fresh
unlinked root and switch consumers. This starts new history. Do not
remove bindings from a root that still serves its original history.

### Map source directories by root

The release service can keep its current bucket, path and CDN URL. Give
PackFS the separate source bucket name with `-source-bucket`. In the
private JSON file, use the *object key* relative to the directory.
Keep keys in their original form. Omit the bucket, URL and query string.

For a flat layout such as `source_code/projects/abc-v7.zip`, use a fixed
root and directory. For a layout such as
`source_code/projects/xyz/releases/001.zip`, use the same `{app}` segment
in both patterns. Replace each digest with 64 lowercase hex digits.

```json
[
  {
    "root": "/apps/abc",
    "directory": "source_code/projects",
    "releases": [{"key": "abc-v7.zip", "sha256": "<digest of v7>"}]
  },
  {
    "root": "/apps/{app}",
    "directory": "source_code/projects/{app}",
    "releases": [{"app": "xyz", "key": "releases/001.zip", "sha256": "<digest of 001>"}]
  }
]
```

Only listed releases get access. Each application ID occupies one path
segment. Each directory rule must own unique object keys. List each
digest once per root. Keep the JSON outside the data directory. Update
it by writing a complete file and renaming it over the previous file
on each node. Avoid in-place edits. An authenticated request checks
the local file identity. In-flight readers finish with their previous
bindings. New requests use a new cache after a change. A missing or
invalid file returns HTTP 503. An empty array withdraws all grants.

Publish each confirmed release separately with `-link-zip` after all
nodes have the new file. Adding a grant alone never publishes a revision.
For example, run the following command **only for a new root** to enable
[replay recovery](#rebuild-from-a-source-zip-and-incremental-packs).

```sh
packfsd -store bos -source-bucket "$SOURCE_BUCKET" \
  -source-zips /private/releases.json -link-zip /apps/abc \
  -base 0 -sha256 "$ZIP_SHA256" -recoverable
```

Repeat the same flags for an identical retry. Omit `-recoverable` on
later releases and supply the current revision as `-base`. Store every
successful revision ID, including edits and maintenance publications,
in an independent release log. Protect that log and the bindings.

### Write release ZIPs by root

Keep the existing uploader and `source_url` for past releases. Use the
same `packfs upload`, `download` and `sync` commands for every mode.

| `mode` in `-source-zips` | When PackFS writes a full ZIP |
|---|---|
| `linked` or omitted | Never. The release service still uploads every original ZIP. |
| `hybrid` | Only when a trusted job exports a retained revision with `-snapshot`. Use this for frequent edits and business version IDs. |
| `snapshot` | Before each new revision, including a link. The revision ID fills `{version_id}`. |

For example, keep the flat layout for `abc` and use a nested layout for
`xyz`. Replace the example digest and match the actual key convention.
Keep all earlier read grants. New roots can omit `releases`.

```json
[
  {
    "root": "/apps/{app_id}",
    "mode": "hybrid",
    "bucket": "op-sourcecode",
    "apps": ["abc"],
    "directory": "source_code/projects",
    "releases": [{"app": "abc", "key": "abc-v7.zip", "sha256": "<digest of v7>"}],
    "snapshotKey": "source_code/projects/{app_id}-{version_id}.zip",
    "sourceURLPrefix": "https://op-sourcecode.cdn.bcebos.com"
  },
  {
    "root": "/apps/{app}",
    "mode": "snapshot",
    "apps": ["xyz"],
    "snapshotKey": "source_code/projects/{app}/releases/{version_id}.zip"
  }
]
```

* `bucket` optionally checks the configured source bucket. All rules use
  the same source store. Grant read and conditional create access to
  export keys only where needed. For `hybrid`, only the export job needs
  that write access. Keep original uploads immutable.
* `apps` limits writes to the listed IDs. Without it, a template enables
  writes for the IDs in its own releases. A fixed root needs no app ID.
  Use one output rule per root. `{app}` and `{app_id}` are equivalent.
* `snapshotKey` is the complete bucket-relative key. Include `directory`
  at the start if set. Use one `{version_id}` and a final `.zip`. The
  version occupies one path segment or part of one. The expanded key
  must fit in 1,024 bytes and stay outside the private prefix. Keep
  app keys disjoint or assign globally unique version IDs. PackFS
  reserves every input key, even when the original ZIP is missing.
* `sourceURLPrefix` is an optional HTTPS origin without a path or query.
  The release job receives the escaped URL. PackFS does not update a
  release database, upload through the CDN or sign this URL.

After checking the returned revision ID, a trusted job can run the
following command for `abc`. Use the same storage settings as the daemon.

```sh
packfsd -store bos -source-bucket op-sourcecode \
  -source-zips /private/releases.json -snapshot /apps/abc \
  -revision "$REV" -version-id v8
```

Save the JSON fields `revision`, `key`, `sha256` and optional `source_url`
with the release. Here the key is `source_code/projects/abc-v8.zip`.
Omit `-version-id` to use the revision ID, including to recreate a missing
automatic ZIP. Only `hybrid` accepts a different business version ID.
This operation leaves history unchanged. Retry with the
same revision and version. An existing ZIP must match byte for byte.
A different encoder or rebuilt pack layout can change ZIP bytes.
Check the result against any recorded digest before reusing a URL.
Resolve conflicts without overwriting the old object.

Each export verifies the full tree. The output limit is 1 GiB
(64 GiB decoded). Input packs and `-link-zip` still have a 64 MiB
limit. Above 8 MiB of output, allow space for one complete ZIP per
concurrent job in a private temporary directory (`PACKFS_TMPDIR` or
the system default). Allow space for the staged destination on disk
as well. A failed automatic export blocks publication.
A ZIP can become visible before the head changes. A losing writer can
leave an unconfirmed ZIP outside PackFS collection. Keep access private
until publication or use `hybrid` on public paths. Release a URL only
after a confirmed commit and successful export. Never infer success
from a bucket listing.

Pause writers and drain pending uploads before enabling `snapshot`.
Upgrade every node and maintenance tool with matching rules. A new root
reservation or the next publication pins the bucket and key pattern in
[head version 4](design.md#source-directory-mappings). Back up the rules.
Old binaries and nodes without the matching policy refuse the root.
To change that policy, transfer a verified revision to a new root.
Replay restores history without republishing external ZIPs.
Wait for the first automatic publication to pin the policy before
exporting a historical revision explicitly.

### Verify a release ZIP

Save the acknowledged revision, key, version ID and digest outside
PackFS. With the same store and rules, run the following read-only
check. This example uses a local test store.

```sh
packfsd -store disk -data "$STORE" -source-zips "$RULES" \
  -check /apps/abc -revision "$REV" -version-id v8
```

For automatic snapshots omit `-version-id`. Compare the JSON output
with the saved release. This reads the full retained tree and the ZIP.
It does not check CDN caches, list objects, delete files or repair
damage. Retry if the head changes. Check all retained data separately
with `-check /apps/abc -verify-content`. A missing revision can mean
expired history or a failed writer. Never delete an object on that
evidence alone.

For hybrid releases, upgrade all export jobs together. Share one
private prefix and source store across jobs. Keep automatic keys,
unmanaged uploads and other installations in separate name ranges.
Give the release job read and conditional create access to the private
`<prefix>/releases/` records as well as the output ZIPs. A first export
must distinguish missing objects from access errors. A denied read
stops the job. Ordinary edits do not access these records.

Before migrating older releases, match each key to its confirmed owner
and SHA-256 in the release database. Re-run `-snapshot` for that exact
version and retained revision to reserve the existing bytes. Stop on
any mismatch. Equal bytes cannot identify a prior owner. Keep keys
reserved outside PackFS if the owner or history is missing. A failed
export can leave a reservation. Retry only that same release.

### Back up hybrid release records

Root metadata backups, replay and garbage collection exclude the shared
private `releases/` prefix. Keep an independent inventory of confirmed
releases, their mappings and the external ZIPs. A reservation alone
does not prove that the external write succeeded. If both the ZIP and
its record disappear, the independent inventory protects the URL from
reuse.

Pause release jobs while taking a backup. Ordinary edits can continue.
Use a trusted directory on separate storage. Create new files each time.
The following commands use local disk. For a cloud store, use the same
private storage settings as the service.

```sh
packfsd -data "$STORE" -backup-metadata /apps/abc -releases-only \
  -file "$SAFE/full.zip"
# After more releases, pause release jobs again.
packfsd -data "$STORE" -backup-metadata /apps/abc -releases-only \
  -base-file "$SAFE/full.zip" -file "$SAFE/delta.zip"
```

Each backup lists and reads **all** records under the private prefix's
`releases/` directory. A damaged record in any root stops the backup.
Only records for the requested root enter the archive. A full backup
requires at least one record. A differential checks every record in
the full backup and stores all additions since that full backup.
Keep each manifest within 64 MiB. Keep previous backups until the
independent inventory confirms coverage. A new full backup cannot
detect earlier loss. A differential cannot detect a lost addition
that was absent from its full backup.

To restore, stop all release jobs. Use trusted archives with the original
private prefix, root and source mapping. For a full backup alone, omit
`-base-file` and pass the full ZIP to `-file`.

```sh
packfsd -data "$STORE" -restore-metadata /apps/abc -releases-only \
  -base-file "$SAFE/full.zip" -file "$SAFE/delta.zip"
```

The command checks the full and differential archives and existing
records, then creates only missing records. Retry the same command
after interruption. An occupied key with different bytes stops recovery.
These commands do not need a live head or access to the source bucket.
They do not restore root history, mappings or ZIPs. Restore those
separately. Check the private inventory against the independent log
and [verify retained releases](#verify-a-release-zip) before resuming
exports. Keep independent copies of records for expired revisions too.

### Rebuild from a source ZIP and incremental packs

Enable replay at the first link. All nodes and maintenance tools must
support head version 3, or version 4 for automatic snapshots. Ordinary
linked roots stay on version 2.
Existing archives can start a new root. An old set of unrelated packs
cannot establish the original order, deletions or successful writes.

1. Stop writers and collection. Preserve the damaged store. Get the
   last confirmed revision ID from the independent release log. A time
   stamp or the latest uploaded object cannot prove publication.
2. Prepare **a separate, empty destination** with the same logical root.
   Copy the surviving data from `<prefix>/<root hash>/uploads/`, including
   recovery packs. Exclude all `plan` and `*.blocks` files. Leave out
   every head, view, page, history block and collection record. Preserve
   relative keys. Supply the original source ZIPs and trusted bindings.
   On disk, place the source objects at their mapped keys under the data
   directory. For cloud storage, use an isolated private destination
   and the separate source bucket. Allow local scratch space for the
   recovery packs and the rebuilt metadata.
3. Run the following commands. Set `-keep` high enough for the entire
   recovery interval, up to 4096 revisions. Use the same setting when
   you resume writes.

```sh
packfsd -store disk -data /recovery/replica -source-zips /private/releases.json \
  -replay /apps/abc -revision "$CONFIRMED_TIP" -keep 4096
packfsd -store disk -data /recovery/replica -source-zips /private/releases.json \
  -check /apps/abc -verify-content
```

4. Compare the history and exports with the release log before switching
   clients. Recovery checks the chain and all file contents on scratch
   disk before it copies metadata. It creates the head last. If a copy
   fails, start again from a fresh uploads-only replica.

By default replay follows every parent to the initial link. To recover
a shorter interval, keep `-revision "$CONFIRMED_TIP"` and choose one of
these options.

* Use `-base "$FULL_LINK_REVISION"` for a specific complete linked ZIP
  in the confirmed chain. Every whole-root restore in the interval
  must refer to a revision in that interval.
* Use `-base latest` to walk backwards to the nearest complete link
  that includes all whole-root restore dependencies. The command prints
  the first revision, confirmed tip and count. Only that interval will
  appear in history. A tip that links a full ZIP can produce a history
  of one revision.

Neither option can skip a missing or damaged pack inside the chosen
interval. Keep the original bindings, source ZIPs and private payloads
used by historical file copies, even when they predate the starting
link. A timestamp or a storage listing cannot select the tip.

Retention still applies. Publish another full link before the old one
expires and archive complete intervals outside the live prefix if you
need longer history. Keep metadata backups for faster restores.
Use [candidate recovery](#recover-candidate-bytes-without-metadata) if
you lack a confirmed tip or a required pack.

### Verify retained file contents

`packfsd -check /project` validates metadata and checks object presence.
To detect a truncated or replaced payload, use the same storage settings
as the server and run the complete check on a stable root.

```sh
packfsd -check /project -verify-content
```

This read-only command reads the contents of retained regular files,
including historical versions. It checks length, SHA-256 and CRC32 after
decoding. An error identifies the revision and path, or the first path of
a failed group read. A concurrent publication can cause a conflict.
On object storage, plan for read requests and data transfer across all
retained versions. Unreferenced bytes, ZIP directories and abandoned
objects are outside this check. Compare the latest revision ID with an
independent record to detect rollback.

### Back up retained metadata

Stop writers, compaction and collection. Use the same storage settings
as the server. Save to a new private file outside the storage directory.

```sh
packfsd -store s3 -backup-metadata /project -file project-meta.zip
```

Keep the ZIP together with an independent backup of the referenced file
objects. Protect the ZIP like the store. It contains paths, retry records
and internal references. Its checksums detect damage. Only restore files
from a trusted backup. A metadata backup cannot keep old payloads alive
after retention expires.

For later backups, use the same full ZIP as the base. Save each
differential to a new file. The command validates the full ZIP, reads
new metadata and checks object presence. It can reuse unchanged metadata
from the ZIP even if the live copy has been damaged.

```sh
packfsd -store s3 -backup-metadata /project -base-file project-meta.zip -file changes.zip
```

Keep the full ZIP, the selected differential and the corresponding
payloads. Earlier differentials are unnecessary. Never use a differential
as a base. Rotate to a new full backup when the base shares few records
with the current history. Use a server that supports version 3 of the
backup format to restore a differential. Full backups retain version 2.

### Schedule backups and detect rollback

Use a separate private directory for each root on a filesystem that
supports hard links and atomic replacement. Keep it independent of
the storage prefix. Start with an empty directory. Run the same
command at each interval, for example from a scheduled job.

```sh
umask 077
mkdir /backup/project
packfsd -backup-metadata /project -backup-dir /backup/project
```

Use the server's storage settings. The first run creates a full
`latest.zip`. The first change preserves it as `full.zip` and replaces
`latest.zip` with a differential. Each later change replaces only that
differential. The job uses `backup.lock` to serialize access. Keep
these files together. Preserve independent generations and back up file
objects separately. Use a fresh directory to rotate to a new full base
after verifying the checkpoint. Do not delete the old directory until
you test recovery.

A run without a revision change reads one head and validates the
archives locally. All retained history blocks, views, pages and chunk
recipes must be present in the full or differential ZIP. Only the head
can occur in both. Local CPU use grows with history. When the head
advances, rotation stops if an overlapping receipt changes or an
expired receipt reappears. An unchanged head cannot reveal damage to
live objects under the same keys. The job does not read file contents.
Run a full check and test recovery in an independent store.

```sh
packfsd -check /project -backup-dir /backup/project -verify-content
```

The check compares the live history with the latest independent
checkpoint. It verifies the saved SHA-256 of shared metadata during
complete reads. Each read must reach EOF and close successfully.
The check can use one full read for a group of pages and its digest.
It uses up to six concurrent reads and keeps up to 8 MiB of group
data per scan in addition to active buffers. A rollback before
that checkpoint, a divergent history, a damaged archive or an
expired checkpoint stops rotation. Investigate
before resuming writes. Schedule the job more often than the retention
window in publications. If the head changes during a backup, retry on a
stable root. If the first attempt left only a lock or temporary files,
inspect the directory and use a new empty one after verifying the head.

This check runs only when requested. A rollback that still contains
the last checkpoint can go undetected. Keep the latest acknowledged
revision separately when that distinction matters. Never trust a
backup directory that may have rolled back with the primary store.

To recover, stop writes and maintenance. Copy the matching payloads
into an isolated store. Supply the same root and the complete backup
directory, including any full base. The restore selects the pair
automatically and refuses to replace a different head.

```sh
packfsd -restore-metadata /project -backup-dir /backup/project
packfsd -check /project -backup-dir /backup/project -verify-content
```

### Recover a root

To roll back a healthy workspace, copy `/` from a retained revision to
`/` with overwrite enabled and specify the current base. This creates
a new revision. The server reads that snapshot's metadata again and
lists the root's objects before publication. Missing objects stop
the restore. Disk, S3 and BOS also reject objects shorter than the
required ranges. A direct file object or a ZIP with a recorded length
must match that length exactly. For a linked ZIP the server checks
that the expected last byte exists and the next byte does not. A
read or close error stops recovery. The same checks apply
to metadata backups, recovery and garbage collection. If a check fails,
recover the original immutable object from a trusted copy before you
retry. A file can still have the correct size and damaged bytes. Run
`packfsd -check /project -verify-content` if you suspect damage.
Keep your independent backup until you have verified the result.

For disk storage, provision and persist the data and backup directories
before use. Give the server read, write and search access to the directories.
Use one local volume for the data directory and its contents. A failed
directory sync can leave a visible revision or backup. Check the disk and
permissions first. Retry the same request with the original base,
token and input while the receipt is retained. If any of these is missing
or the outcome is uncertain, inspect history and compare the files before
sending a new change.

Upgrade all servers and maintenance tools to enforce the
[record checks](design.md#record-integrity-and-retention). Do not edit
or reformat stored JSON. A checksum failure is a reason to stop writers
and collection, preserve the prefix and check an independent copy.
Run `packfsd -check /project -backup-dir /backup/project -verify-content`
against the recovered copy. After this check passes, start a reader on
the isolated store. Compare the newest ID from
`packfs --root /project revision list` with the latest revision ID recorded
outside the store. Monitor backup age, failed checks, lost
acknowledgements and the time to restore a complete root.

If the first write to a new root stops before publication, retry the same
operation with the same token and input. A valid empty head allows this
retry. An empty head with a missing or invalid creation marker or with
pending collection is damaged. Stop all writes and collection. Preserve
the root and recover from a trusted backup in isolation. A readable older
head can still represent a rollback. Compare it with the last acknowledged
revision before you resume service. If any object survives under a root
with no head, PackFS refuses
to initialize it. An old interrupted upload may also trigger this error.
Preserve the original prefix. Recover in isolation or start in a new
root after confirming that there was no prior publication. Upgrade all
writers before relying on this protection. A completely empty prefix
cannot reveal that objects were removed.

For S3 or BOS, preserve the whole `packfs/v1/<root-hash>/` prefix in a private
backup. The root hash is the lowercase SHA-256 of the exact UTF-8 root path,
including its leading slash. Keep the `head` record with its matching objects.
Keep a backup outside the primary bucket.
For a consistent copy, pause writes and maintenance while taking the backup.
Keep a separate copy of exports owned by other services. Test restores
in an isolated bucket. Back up the disk backend too. Its power-loss durability
has not been tested.

| Available data | Recovery action |
|---|---|
| Full ZIP, matching differential and file objects | Restore the differential with its full base in one operation. |
| Metadata ZIP and matching file objects | Restore missing metadata with the command below. |
| Only the head is missing and a trusted copy exists | Use the head-only procedure below. |
| A different or damaged head, conflicting objects, or lost payloads | Restore a complete backup in an isolated store with the same root path. |
| Only a verified source ZIP survives | Use `packfs --root /recovered upload source.zip / --extract --base 0` in a new root. This creates new history. |
| Only unindexed packs or orphan views survive | Preserve all remaining objects. The last published revision and its deletions cannot be determined reliably. |

For a metadata ZIP, stop writers and maintenance, restore payloads first
and run the following commands. Use `-store bos` or `-store disk -data ./data`
as appropriate. The target root must match the backup.

```sh
packfsd -store s3 -restore-metadata /project -file project-meta.zip
packfsd -store s3 -check /project -verify-content
packfs --root /project revision list
```

For a differential, start with the matching payloads in an isolated store.
Pass both files together. Do not restore the older full ZIP first.
That would publish an older head and block the second restore.

```sh
packfsd -store s3 -restore-metadata /project -base-file project-meta.zip -file changes.zip
packfsd -store s3 -check /project -verify-content
```

Keep the target offline until `-verify-content` passes. Restore checks
the archived metadata digests and payload references. An equal-size
replacement of a payload can pass a size check. Keep independent copies
of the payloads, any linked source ZIPs and the backup archives. Store
their trusted digests separately. A primary write is at risk until its
data and the matching metadata reach the replica. PackFS does not copy
objects to a second store during publication.

The command refuses to replace existing objects or roll back a newer head.
Restore reads each missing metadata record into a private buffer or
temporary file. Allow free space for the largest missing record over
64 KiB. If the archive changes and verification fails, supply an intact
copy of the same backup. Previously verified objects can remain in place.
If interrupted, retry the same ZIP with writers still stopped. Check
restored file contents against trusted digests before resuming writes.
A missing object or a digest conflict requires a trusted copy.
Keep the original store intact until the recovered tree passes verification.

For a head-only recovery, follow these steps.

1. Stop writers, collection and compaction for this root. Check the bucket,
   endpoint and exact root name. Keep the original prefix intact.
2. Run `packfsd -store s3 -check /project`. Use `-store bos` for BOS or
   `-store disk -data ./data` for disk. Supply the same configuration as the
   server. A check reads metadata and lists object keys without changing them.
   It can take time on large histories. Retry a conflict after writes stop.
3. If the head is missing, restore all referenced objects first. Take the
   original `head` JSON from a trusted backup or a known good object version.
   Do not infer it from view names or modification times. If the current
   head is damaged, work in a separate empty recovery prefix with the same
   root path. The command refuses to overwrite an existing head.
4. Run the following on the recovery store. Use the saved head as standard
   input. The operation accepts up to 16 MiB of JSON. It refuses a missing
   reference and resets pending deletions. An incomplete first upload with
   no published backup must start in a fresh root.

   ```sh
   packfsd -store s3 -restore-head /project < saved-head.json
   packfsd -store s3 -check /project -verify-content
   ```

5. Start a reader on the recovered store. Compare `packfs --root /project revision list`
   with the backup.
   Download and compare the required revisions with trusted digests
   before resuming writes.
   Changes made after the saved head need a newer complete backup or a separate import.

### Recover candidate bytes without metadata

Stop all writers and maintenance. Preserve the original prefix, including
old object versions. Check for a trusted metadata backup or a verified
export first. PackFS blocks normal access when only payloads remain.
Do not initialize the root, sync into it or run collection.

Use the server binary on the preserved copy. Use a new private output
directory outside the store. For a cloud copy, use read-only credentials
and allow for a listing and one GET per payload. The command does not
use the head, a backup or any local cache.

```sh
umask 077
packfsd -store disk -data /recovery/store -salvage /project -file /recovery/output
```

Inspect `inventory.jsonl` and all `skipped` records. An interrupted scan
can leave an incomplete inventory in `inventory.partial`. Files in
`by-sha256/` contain distinct candidate bytes. Compare the digests with
independent records. Never treat member names as trusted paths or the
physical frame order as a confirmed file recipe. Plans and recipes are
skipped. This procedure scans only PackFS uploads. Recover external ZIPs
from the release service and keep their original digests.

Allow space for the raw payloads plus up to 1 GiB of extracted data.
The reader inspects a single layer of ZIP members and checksummed Zstandard
frames. It limits extraction to 200,000 entries across the run and 64 MiB
of decoded frames per object. Objects over 64 MiB are saved as raw bytes.

For the standalone Python exercise, copy one root's `uploads/` directory to a
private, offline volume. Preserve the upload subdirectories. Keep the
copy read-only. From the repository, run this exercise with Python 3.11+
and a new output directory outside the copy.

```sh
umask 077
python3 bench/salvage.py /recovery/copy/uploads /recovery/candidates
```

The [offline script](../bench/salvage.py) saves raw payloads by SHA-256.
It skips plans and chunk recipes. It also reads one layer of stored or
deflated regular ZIP members, checks their CRCs and saves the bytes under
`by-sha256/`. The private `inventory.jsonl` records the object, digest
and any member name as a hint. No archive name becomes a local path.
Allow space for another copy of the payloads and up to 1 GiB of members.
It reads the directory of each ZIP up to 64 MiB into memory. It processes
up to 200,000 member entries across the run.
Check skipped entries. A damaged directory can leave only the raw ZIP.

If a disk object contains only consecutive Zstandard frames, the optional
`--zstd` pass can save their decoded bytes in physical order. It needs
the Python `zstandard` module. Use a fresh output directory.

```sh
python3 bench/salvage.py /recovery/copy/uploads /recovery/frames --zstd
```

Each frame must have a checksum, a declared size of 1 byte to 1 MiB and
a window of at most 1 MiB.
The pass rejects mixed or incomplete sequences, limits decoded output
to 64 MiB per object and shares the total expansion budget with ZIPs.
The `physicalFrames` field marks this interpretation. A sequence can
be just the new chunks from an edit. It cannot establish logical order,
reuse or file boundaries.

Compare candidate digests with a separate trusted build manifest. A
matching file may exist at several paths. An uploaded ZIP might itself
be a file. A chunk can occur many times or belong to an incomplete file.
Without the recipe, order and repetition can be lost. Even correct bytes
can be from a deleted file or a failed publication. Never select the
latest object by age or execute recovered files. Verify a reconstructed
tree independently and import it into a fresh root with new history.

### Grouped metadata

New servers group and compress metadata by default. Two consecutive
single-file replacements in the same large page cause the writer to split
it into smaller pages. Servers share this hint through the revision view.
No local database or shared cache is required.

Use `packfsd -group-pages=false` to write plain pages for comparison.
In a Go service, remove `Server.GroupPages` from the initializer. The
zero value enables grouping. Set `Server.PlainPages` to `true` to opt out.
These settings apply to new writes. Existing revisions can contain both
forms. All readers, writers and cleanup jobs must understand grouped ranges
before the first grouped write. Disabling the flag cannot convert old pages.

## License

[Apache License 2.0](../LICENSE)
