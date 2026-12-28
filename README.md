# PackFS

PackFS stores versioned workspaces for cloud coding agents. Give a worker a
revision ID, let an agent edit a local checkout, then publish the changes as
one new revision. A builder or evaluator can fetch that exact tree even if
another worker has already changed the project.

```text
Developer uploads source  ──► revision A ──► worker checks out A
                                                  │
                                             agent edits files
                                                  │
Build or evaluation       ◄── revision B ◄── worker captures against A
```

## Features

- **Incremental sync.** Send changed files, group small files into ZIP packs,
  and transfer large files directly to S3 or BOS with signed URLs.
- **Concurrent workers.** Each project root has one writable head.
  Use `--base` to detect conflicting writes. On HTTP 409, inspect the newer
  revision and reconcile the changes before retrying.
- **Reproducible inputs.** Read individual files, compare revisions, or export
  a ZIP. A named snapshot keeps a revision beyond the normal history window
  without copying its files.
- **Replaceable servers.** S3 or BOS stores the file bytes and all durable
  metadata. Multiple servers can share one bucket. No database is required.

## Get started

Run this example from the repository root with Bash, Go 1.27 or later,
Make and Python 3. It starts a local disk server, simulates one agent edit
and checks that both revisions remain readable. The server stops when the
example finishes. Make sure port 7881 is free. The printed directory
contains the demo files.

```bash
(
  set -euo pipefail
  make build
  export PATH="$PWD/output/bin:$PATH"
  demo=$(mktemp -d)
  cd "$demo"
  echo "Demo files are in $demo"
  export PACKFS_URL=http://127.0.0.1:7881
  export PACKFS_CACHE_DIR="$demo/cache"
  PACKFS_TOKEN=$(python3 -c 'import secrets; print(secrets.token_hex(32))')
  export PACKFS_TOKEN

  packfsd -store disk -data "$demo/store" &
  server_pid=$!
  trap 'kill "$server_pid" 2>/dev/null || true; wait "$server_pid" 2>/dev/null || true' EXIT
  for attempt in {1..50}; do
    packfs revision list >/dev/null 2>&1 && break
    sleep 0.1
  done

  packfs revision list >/dev/null

  revision() {
    python3 -c 'import json, sys; print(json.load(sys.stdin)["revision"])'
  }

  mkdir src
  echo 'print("original")' > src/main.py
  base=$(packfs upload ./src / --base 0 | revision)
  packfs download / ./workspace --revision "$base"

  echo 'print("edited")' > workspace/main.py
  result=$(packfs capture ./workspace / --base "$base" --change main.py | revision)
  packfs snapshot create candidate "$result"
  packfs export / build.zip --revision "$result"

  packfs cat /main.py --revision "$base"
  packfs cat /main.py --revision "$result"
)
```

The last two commands print `print("original")` and `print("edited")`.
The builder can use `build.zip`. To retain the same input for a later run,
save `result` with the job.

## Connect a cloud agent

1. Run `packfsd -store s3` or `packfsd -store bos` behind TLS. Configure
   a private bucket and [provider credentials](docs/user-manual.md#storage-and-migration)
   on the server. Use the same random `PACKFS_TOKEN` of at least 16 bytes on the server
   and trusted worker.
2. Authorize the user in your application and select a project root such as
   `--root /projects/demo` for every command. The service token can access
   **all roots**. Keep it outside the agent process and any code it runs.
3. Check out the requested revision into a clean workspace. Pause writers
   before capture. Supply the checked-out revision ID as `--base` and repeat `--change`
   for each known edit. Omit `--change` to capture the whole directory.
   Capture merges by default. Use `--delete` only to remove missing paths.
4. Pass the new ID to the next job. For long-lived inputs, create a snapshot
   before the revision leaves history. The default is 512 recent revisions.

PackFS does not read `.gitignore`. Keep dependencies and secrets outside
the captured tree. For directory uploads and sync, use explicit exclusions
such as `--exclude node_modules --exclude .git`.

## Performance

A cloud agent often starts from an existing revision. On the Codex tree,
a fresh checkout took 1.10 s. An unchanged sync took 95 ms and sent no
file bytes. Twenty edits to one file added 0.33 MB of retained data.

| Input | First upload | Checkout | Stored |
|---|---:|---:|---:|
| Codex, 10,693 files | 1.60 s | 1.10 s | 28.34 MB |
| Codex TAR, 119.66 MB | 1.59 s | 0.66 s | 22.88 MB |

These are medians from six fresh local stores on RAM-backed ext4 under
WSL2. The edit test used three stores. Network and object store latency
will change the results. See the [upload profile](docs/perf.md#first-upload-profile-and-fixes),
[six-tool comparison](docs/perf.md#six-tools-on-the-final-build) and
[earlier S3 and BOS tests](docs/perf.md#s3-and-bos-on-the-final-build).

## Resources

[User manual](docs/user-manual.md) · [Go SDK](docs/user-manual.md#go) ·
[HTTP API](docs/design.md#http-contract) · [Architecture](docs/design.md) ·
[CLI skill](docs/SKILL.md) · [Apache 2.0 license](LICENSE)
