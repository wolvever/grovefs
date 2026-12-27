# GroveFS

GroveFS stores a source tree and its revision history in a private object prefix.
Two or more service instances can share a bucket. Local tests can share one data directory.
The Go SDK uses [base-go](https://github.com/wolvever/base-go). The standalone server uses net/http.

- [Design and HTTP contract](docs/design.md)
- [Go SDK](sdk/client.go) and [directory transfers](sdk/sync.go)

## Run

Use a Go 1.27 toolchain or later.
Run `make ci` to build both executables. Add `output/bin` to your PATH.
Set `GROVEFS_TOKEN` to the same random service secret on the server and in the trusted client.
Use at least 16 bytes. Keep the secret out of shell history.
Run the server on loopback or behind a TLS reverse proxy.

```sh
grovefsd -listen 127.0.0.1:7881 -store disk -data ./data
```

In a second terminal set `GROVEFS_URL=http://127.0.0.1:7881`.
The service credential has access to all roots. Use a separate API to authorize end users.

```sh
grovefs upload ./src /src
grovefs sync ./src /src --dry-run --exclude node_modules
grovefs sync ./src /src --delete
grovefs download /src ./copy
grovefs revision list
grovefs revision get "$REV"
grovefs changes /src "$REV"
grovefs revision archive "$REV"
grovefs sync ./sandbox /src --pull --delete --revision "$ARCHIVE"
grovefs export /src source.zip --revision "$REV"
grovefs import source.zip /import
grovefs restore /src --revision "$REV"
```

Choose the same `--root` on all commands for one project. The default is `/`.
A directory upload merges changed paths. `--overwrite` replaces a directory.
A single file needs a full remote filename. Downloads refuse to overwrite a file unless requested.
Sync sends local changes by default. `--pull` reverses the direction. `--delete` removes
destination paths missing from the source. Check `--dry-run` before a destructive sync.

```sh
grovefs mkdir /demo
grovefs touch /demo/new
grovefs upload ./main.go /demo/main.go
grovefs ls /demo
grovefs stat /demo/main.go
grovefs cat /demo/main.go
grovefs cp /demo/main.go /demo/backup
grovefs mv /demo/backup /demo/old
grovefs rm /demo/old
grovefs clear /demo
grovefs rmdir /demo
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
grovefs upload ./src /src --dry-run --exclude node_modules --exclude .git
grovefs upload ./src /src --exclude node_modules --exclude .git
```

Each `--exclude` matches a complete name at any depth. The CLI does not read
`.gitignore` or silently discard dependencies. Repeat the option on every sync.
A sync with `--delete` protects excluded paths. An upload with `--overwrite`
replaces the entire destination, including previously uploaded excluded files.

## Go

Run `go get github.com/wolvever/grovefs/sdk@latest`. Import `github.com/wolvever/grovefs/sdk` as `grovefs`. The SDK does not import the server or cloud storage drivers.

```go
client, err := grovefs.New(endpoint, token, "/project")
if err != nil { return err }
plan, err := client.Sync(ctx, "./src", "/", grovefs.Options{Delete: true})
if err != nil { return err }
archive, err := client.Freeze(ctx, plan.Revision)
if err != nil { return err }
_, err = client.Sync(ctx, "./eval", "/", grovefs.Options{
    Pull: true, Revision: archive.ID,
})
return err
```

`client.Download` uses a signed GET for a whole cloud object. To pass a
download URL to another client, use `client.Direct(ctx, path, revision)`.
Treat the result as a secret. An empty URL means the client must use
`Download`. See [direct reads](docs/design.md#archive-and-checkout).

## Storage and migration

Set `GROVEFS_BUCKET`, `GROVEFS_ACCESS_KEY` and `GROVEFS_SECRET_KEY`.
For `-store s3` set `GROVEFS_REGION`. Set `GROVEFS_ENDPOINT` only for a custom endpoint.
For `-store bos` use an HTTPS regional endpoint such as `https://bj.bcebos.com`.
Use a private bucket. Give the service permission to read, create, conditionally
replace, list and delete objects under `grovefs/v1/` and to manage multipart uploads.
Startup checks create-only writes and stale ETag rejection. Configure a bucket lifecycle
rule to abort incomplete multipart uploads. Never expire objects in the live prefix by age.

To migrate, pause writes for the chosen directory. Export it with the old system as
regular files or a ZIP. Import into a new GroveFS root. Compare relative names, sizes
and SHA-256 digests. Keep the old export until consumers can read the new revision.
For the reverse direction, export a revision as a ZIP or download it to a clean directory.
IDs, old revisions, permissions outside the executable bit, database rows and journal
records do not cross this boundary. The two stores have independent data formats.

## License

[Apache License 2.0](LICENSE)
