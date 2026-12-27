# PackFS

PackFS stores a source tree and its revision history in a private object prefix.
Two or more service instances can share a bucket. Local tests can share one data directory.
The Go SDK uses [base-go](https://github.com/wolvever/base-go). The standalone server uses net/http.

- [Design and HTTP contract](docs/design.md)
- [Go SDK](sdk/client.go) and [directory transfers](sdk/sync.go)
- [Benchmarks, results and reproduction steps](docs/perf.md)
- [Benchmark preparation](bench/prepare.py) and [recorded data](bench/results/)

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
The SDK stores each file larger than 1 MiB as one object. Up to 64 MiB, it
uses one PUT. Above 64 MiB, it sends parts directly to S3 or BOS. The provider
joins them on commit. The CLI uses the same commands for all file sizes.

Preview a tree before uploading. A push preview reports `packs` and `blobs`
without sending data. `blobs` counts transfer parts. A 130 MiB file uses three
parts and one stored object. The `changed` count includes directories.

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
Watch mode pushes regular file edits every 250 ms. Use `--delete` only if
remote deletions should follow local deletions. A concurrent change to the
remote base stops the watch. Reconcile both copies before restarting it.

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
`Download`. See [direct reads](docs/design.md#archive-and-checkout).

## Storage and migration

PackFS keeps the original `grovefs/v1/` storage prefix and `X-Grove-*` HTTP headers.
Upgrade all servers together before resuming writes. Older servers cannot read
segmented history. Existing clients and stored revisions can use the same endpoints. For new binaries,
change the environment variable prefix from `GROVEFS_` to `PACKFS_`.


Set `PACKFS_BUCKET`, `PACKFS_ACCESS_KEY` and `PACKFS_SECRET_KEY`.
For `-store s3` set `PACKFS_REGION`. Set `PACKFS_ENDPOINT` only for a custom endpoint.
For `-store bos` use an HTTPS regional endpoint such as `https://bj.bcebos.com`.
Use a private bucket. Give the service permission to read, create, conditionally
replace, list and delete objects under `grovefs/v1/` and to manage multipart uploads.
Startup checks create-only writes and stale ETag rejection. Configure a bucket lifecycle
rule to abort incomplete multipart uploads. Never expire objects in the live prefix by age.

To migrate, pause writes for the chosen directory. Export it with the old system as
regular files or a ZIP. Import into a new PackFS root. Compare relative names, sizes
and SHA-256 digests. Keep the old export until consumers can read the new revision.
For the reverse direction, export a revision as a ZIP or download it to a clean directory.
IDs, old revisions, permissions outside the executable bit, database rows and journal
records do not cross this boundary. The two stores have independent data formats.

## License

[Apache License 2.0](LICENSE)
