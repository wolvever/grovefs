# PackFS user manual

PackFS stores a source tree and its revision history in a private object prefix.
Two or more service instances can share a bucket. Local tests can share one data directory.
The Go SDK uses [base-go](https://github.com/wolvever/base-go). The standalone server uses net/http.

- [Design and HTTP contract](design.md)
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
The server automatically compresses and reuses chunks for 8 MiB–8 GiB
disk blobs. The uploader still sends changed files. For editable source
use a directory. For a build that accepts ZIP, use `export` to skip local
checkout. Keep a frozen archive ID if the revision must outlive retention.

## HTTP clients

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

## Storage and migration

PackFS keeps the original `grovefs/v1/` storage prefix and `X-Grove-*` HTTP headers.
Upgrade all servers together before resuming writes. Older servers cannot read
segmented history or the new disk block format. Existing clients and stored revisions can use the same endpoints. For new binaries,
change the environment variable prefix from `GROVEFS_` to `PACKFS_`.


Set `PACKFS_BUCKET`, `PACKFS_ACCESS_KEY` and `PACKFS_SECRET_KEY`.
For `-store s3` set `PACKFS_REGION`. Set `PACKFS_ENDPOINT` only for a custom endpoint.
For `-store bos` use an HTTPS regional endpoint such as `https://bj.bcebos.com`.
Use a private bucket. Give the service permission to read, create, conditionally
replace, list and delete objects under `grovefs/v1/` and to manage multipart uploads.
Startup checks create-only writes and stale ETag rejection. Configure a bucket lifecycle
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
packfsd -archive-refs /project
packfsd -compact /project
packfsd -gc /project
```

Compaction can publish a new working revision. Collection requires two
observations of an unreachable object at least 24 hours apart. Frozen
archives have their own lifetime. Check references before removing them.

### Grouped metadata

The default stores one JSON page per object. Grouped mode also compresses
each page when this saves space. To reduce object writes on a bulk
upload, upgrade every server and all maintenance jobs that share the store.
Then enable `packfsd -group-pages` on the writers. In an embedded server
set `Server.GroupPages` to `true`.

Old readers cannot decode compressed pages. Old cleanup jobs can miss live
files in a shared object and delete them.
Old diff and archive-reference checks can also omit changes. To stop writing
new groups, disable the flag. Keep the upgraded software for all readers,
writers and maintenance jobs while any retained revision uses shared pages.

## License

[Apache License 2.0](../LICENSE)
