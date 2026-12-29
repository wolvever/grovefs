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

```sh
packfs upload ./src /src
packfs sync ./src /src --dry-run --exclude node_modules
packfs sync ./src /src --delete
packfs download /src ./copy
packfs revision list
packfs revision get "$REV"
packfs changes /src "$REV"
packfs revision archive "$REV"
packfs sync ./sandbox /src --pull --delete --revision "$ARCHIVE"
packfs export /src source.zip --revision "$REV"
packfs import source.zip /import
packfs restore /src --revision "$REV"
```

Choose the same `--root` on all commands for one project. The default is `/`.
A directory upload merges changed paths. `--overwrite` replaces a directory.
A single file needs a full remote filename. Downloads refuse to overwrite a file unless requested.
Sync sends local changes by default. `--pull` reverses the direction. `--delete` removes
destination paths missing from the source. Check `--dry-run` before a destructive sync.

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

`rm`, `rmdir` and `clear` check the target type and delete at the inspected
revision. If another write wins, they return a conflict. Check the new contents
before repeating the command. Use `--base` to require a specific revision.

### Save a point in time

Use a revision ID for an immediate checkout. Create a snapshot when you need
the same revision after normal history expires. Take `REV` from the upload result.
Snapshot names use 1–64 ASCII letters, digits, dots, underscores or hyphens.
`.` and `..` are reserved. A root holds up to 128 names.

```sh
packfs snapshot create tested "$REV"
packfs snapshot list
packfs download / ./evaluation --revision "$REV"
```

Use the revision ID from the listing to read or restore the snapshot. The name
stays fixed. Repeating the same create is safe. To replace the working tree,
check the current revision and specify it as `HEAD_REV`. A restore writes a new
revision. It does not move the snapshot.

```sh
packfs restore / --revision "$REV" --base "$HEAD_REV"
packfs snapshot delete tested "$REV"
```

Delete a name only when no consumer needs it. Removing the last name can make
the old ID unavailable immediately if it has left normal history. A mismatched
ID returns 409. Use `revision archive` for an independent ZIP.

### Capture a workspace

Pause writers first. Set `--base` to the checkout revision, or `0` for a new root.
If you omit it, the CLI reads the current head before staging. A full capture
merges the directory. Add `--delete` only to remove missing destinations.
Keep the system temporary directory outside the workspace.

```sh
packfs capture ./workspace / --base "$REV"
packfs capture ./workspace / --change src/main.go --base "$REV" --allow-disjoint
packfs capture ./frozen-mount / --sealed --base "$REV"
```

Each example is an alternative. Repeat `--change` for known regular files.
`--allow-disjoint` permits unrelated changes since the base. A conflict reports
the first overlapping path. Reload the latest revision and reconcile that file.
A final concurrent commit can still return 409. If the base expired, start from
a fresh checkout. `--sealed` reads an immutable directory supplied by the caller.
Keep it mounted and unchanged. PackFS does not freeze a live volume.

In Go, resume normal writers after `Capture` returns when using a private copy.
For a borrowed mount, keep it immutable until `Close`. Always close the capture.
On a lost reply, retry `Commit` on the same open capture before the ticket expires.
The CLI exits after one command, so inspect history before retrying a failed CLI call.

```go
capture, err := client.Capture(ctx, "./workspace", "/", packfs.CaptureOptions{Base: rev})
if err != nil { return err }
defer capture.Close()
plan, err := capture.Commit(ctx)
```

### Publish several edits together

Use `packfs apply edits.json` or `packfs apply -`. The following input creates a
directory and writes a file on an empty root. For later edits use the actual base
revision and a new token. The server publishes all changes in one revision.

```json
{
  "base": "0",
  "clientToken": "first-edit",
  "changes": [
    {"op":"mkdir","path":"/src"},
    {"op":"write","path":"/src/main.go","content":"package main\n"}
  ]
}
```

`write` replaces the contents with UTF-8 text and clears the executable bit.
`remove` deletes one existing regular file. Do not supply `content` to `mkdir`
or `remove`. Use unique paths and 1–1,000 edits. The CLI accepts up to 8 MiB of JSON.
Write up to 1 MiB per file and 4 MiB in total. For a retry use the same input
and token while the base and token receipt remain available.

### Use HTTP v2 from the CLI

Use `--api-version v2` with file reads, revision reads and writes.
Directory sync continues to use the native transfer protocol. Both
versions see the same paths and revisions.

```sh
packfs --api-version v2 import ./store.zip /store --overwrite
packfs --api-version v2 ls /store
packfs --api-version v2 export /store build.zip --revision "$REV"
packfs --api-version v2 upload ./video.bin /store/video.bin --part-mib 32
packfs --api-version v2 download /store/video.bin ./video-copy.bin
packfs --api-version v2 restore /store --revision "$REV" --base "$HEAD_REV"
packfs sync ./checkout /store --pull --delete --revision "$HEAD_REV"
```

Use staging and apply when multiple changes must publish together or
when you need to retry the same publication in a separate CLI process.
Staging returns an operation with its upload ID and any completion
receipts. It leaves the current revision unchanged.

```sh
packfs revision stage changes.zip /store --zip > operation.json
python3 -c 'import json; print(json.dumps({"operations": [json.load(open("operation.json")), {"op": "delete", "path": "/store/old.css"}]}))' > edits.json
packfs --api-version v2 apply edits.json --base "$HEAD_REV" --client-token "$WRITE_KEY"
```

Save the complete `edits.json`, base revision and token for a retry.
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
count as a directory. The CLI automatically groups small files into ZIP packs.
On S3 and BOS each file larger than 1 MiB gets one object. Up to 64 MiB, it
uses one PUT. Above 64 MiB, it sends parts directly to S3 or BOS. The provider
joins them on commit. The CLI uses the same commands for all file sizes.

For an existing ZIP, use `packfs import source.zip /src`. The SDK reads
small files directly from the ZIP. Allow temporary space for the uncompressed
files larger than 1 MiB. The SDK removes those temporary files on return.
It rejects conflicting paths and entries that are neither regular files
nor directories. Import keeps executable bits and empty directories.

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

The CLI saves an index and upload progress in the user cache. Set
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
support direct signed reads. Files stored as chunks use the PackFS service. For builds that accept ZIP, use `export` to skip a checkout.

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
  This can save transfer bytes for renames and copies. Known-path capture only
  checks files in the batch. No permanent content index is created.
- `packfsd -store disk -reuse-chunks` shares up to 4,096 verified chunks between
  files during one upload. The client still sends the bytes. Equal chunks within
  one file and at the same path in its previous version already share storage.
  The setting has no effect on S3 or BOS.

## HTTP clients

For v2, the content URL handles binary files and directory ZIPs.
Omit `format` to write ordinary file bytes, including a ZIP file
you want to store as a file.

```sh
curl --fail-with-body -X PUT \
  -H "Authorization: Bearer $PACKFS_TOKEN" \
  -H "X-Grove-Root: /shop" \
  -H "Idempotency-Key: $WRITE_KEY" \
  -H 'Content-Type: application/zip' \
  --data-binary @store.zip \
  "$PACKFS_URL/api/v2/files/content?path=/store&format=zip&baseRevision=$HEAD_REV"
```

Read the result's `revision` and use it on later list and content requests.
Use `GET /api/v2/revisions/{revision}/changes?from={base}&path=/store`
to discover changed or removed paths. A direct download can return a
temporary redirect. Send the service credential only to PackFS. The
SDK handles the redirect separately. See the [v2 contract](design.md#http-v2).

### HTTP v1

Use a trusted client with the same token and logical root for each call.
Read the [HTTP contract](design.md#http-contract) for the complete route list.
This Python example works without the Go SDK. It pins a read to the revision
returned by the metadata call. A normal file GET returns the file bytes.

```python
import hashlib
import os
import requests

url = os.environ["PACKFS_URL"].rstrip("/") + "/api/v1"
s = requests.Session()
s.headers.update({"Authorization": "Bearer " + os.environ["PACKFS_TOKEN"],
                  "X-Grove-Root": "/project"})
q = {"path": "/src/main.go"}
meta = s.get(url + "/files/stat", params=q, timeout=30)
meta.raise_for_status()
q["revision"] = meta.headers["X-Grove-Revision"]
res = s.get(url + "/downloads", params=q, timeout=30)
res.raise_for_status()
if hashlib.sha256(res.content).hexdigest() != meta.json()["sha256"]:
    raise ValueError("wrong file content")
```

For a later request to the same URL, send its ETag in `If-None-Match`.
A 304 response means you can reuse the saved body. Omit `revision` to check
the latest state. Keep metadata and file validators separate. For upload,
create a ticket, upload its parts, then commit. [The raw HTTP benchmark](../bench/compare_http.py)
shows a complete disk upload with ZIP and standalone file parts.
Always use a separate HTTP client without the service token for provider URLs.

## Go

Run `go get github.com/wolvever/packfs/sdk@latest`. Import `github.com/wolvever/packfs/sdk` as `packfs`. The SDK does not import the server or cloud storage drivers.

```go
client, err := packfs.New(endpoint, token, "/project")
if err != nil { return err }
plan, err := client.Sync(ctx, "./src", "/", packfs.Options{Delete: true})
if err != nil { return err }
archive, err := client.Freeze(ctx, plan.Revision)
if err != nil { return err }
_, err = client.Sync(ctx, "./eval", "/", packfs.Options{
    Pull: true, Revision: archive.ID,
})
return err
```

`client.Download` uses a signed GET for a whole cloud object. To pass a
download URL to another client, use `client.Direct(ctx, path, revision)`.
Treat the result as a secret. An empty URL means the client must use
`Download`. See [direct reads](design.md#archive-and-checkout).

### Go v2

Use `client.V2()` for v2 file methods and publication. Continue to use
`client.Sync` and `client.SyncChanges` for indexed directory transfers.

```go
api := client.V2()
upload, err := api.StageZIP(ctx, "./changes.zip", "/store", "merge")
if err != nil { return err }
edits := packfs.RevisionRequest{Operations: []packfs.RevisionOperation{
    upload,
    {Op: "delete", Path: "/store/old.css"},
}}
revision, err := api.Publish(ctx, baseRevision, writeKey, edits)
if err != nil { return err }
return api.Download(ctx, "/store", revision.ID, true, zipWriter)
```

Use `StageFile` for a standalone presigned upload. Send its returned operation
with `Publish`. Pass an explicit stable token and reuse the same operations
to retry publication across process restarts. Use `CheckoutFile` when writing
a downloaded regular file to disk with size and digest verification.

## Storage and migration

PackFS keeps the original `grovefs/v1/` storage prefix and `X-Grove-*` HTTP headers.
Before an SDK upgrade, finish or retry pending uploads with the original
binary. If the commit response was lost, check revision history before
starting another upload. A new encoder can change ZIP digests and require
a new ticket. A token already committed for a different plan can return HTTP 409.

For a server upgrade, pause writes, drain uploads and stop collectors.
Back up the root.
Upgrade all readers, writers and maintenance jobs, then check a read before
resuming writes. Readers accept unversioned metadata and version 1.
New heads and views use version 1. New disk chunk recipes use version 2
and can mix Zstandard, legacy DEFLATE and raw chunks. Older servers
cannot read or collect a disk root once it contains version 2 recipes.
This change leaves the S3 and BOS storage format unchanged.
To downgrade, restore the backup to a separate root. A downgrade loses any
changes made after that backup unless you export them first. Existing clients
can use the same endpoints. For new binaries,
change the environment variable prefix from `GROVEFS_` to `PACKFS_`.


Set `PACKFS_BUCKET`, `PACKFS_ACCESS_KEY` and `PACKFS_SECRET_KEY`.
For `-store s3` set `PACKFS_REGION`. Set `PACKFS_ENDPOINT` only for a custom endpoint.
For `-store bos` use an HTTPS regional endpoint such as `https://bj.bcebos.com`.
Use a private bucket. Give the service permission to read, create, conditionally
replace, list and delete objects under `grovefs/v1/` and to manage multipart uploads.
Normal startup checks create-only writes and stale ETag rejection. The read-only check skips this probe. Configure a bucket lifecycle
rule to abort incomplete multipart uploads. Never expire objects in the live prefix by age.

By default, the server verifies multipart SHA-256 and reuses a verified prefix
when an update changes only the tail. Keep this default for user uploads.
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
packfsd -archive-refs /project
packfsd -compact /project
packfsd -gc /project
```

Compaction can publish a new working revision. Collection requires two
observations of an unreachable object at least 24 hours apart. Frozen
archives have their own lifetime. Check references before removing them.

### Recover a root

For S3 or BOS, preserve the whole `grovefs/v1/<root-hash>/` prefix in a private
backup. The root hash is the lowercase SHA-256 of the exact UTF-8 root path,
including its leading slash. Keep the `head` record with its matching objects.
A named snapshot in the same bucket cannot protect against bucket loss.
For a consistent copy, pause writes and maintenance while taking the backup.
Keep a separate copy of any archives owned by other services. Test restores
in an isolated bucket. Back up the disk backend too. Its power-loss durability
has not been tested.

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
   packfsd -store s3 -check /project
   ```

5. Start a reader on the recovered store. Compare `packfs --root /project snapshot list`
   and `packfs --root /project revision list` with the backup. Download and verify
   the required revisions against trusted digests before resuming writes. The
   metadata check confirms object presence. It does not verify all file contents.
   Changes made after the saved head need a newer complete backup or a separate import.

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
