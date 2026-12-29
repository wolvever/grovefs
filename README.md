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
  a ZIP. Archive a revision to keep a complete copy after it leaves history.
- **Replaceable servers.** S3 or BOS stores the file bytes and all durable
  metadata. Multiple servers can share one bucket. No database is required.

## Get started

The CLI and Go SDK use HTTP v2 by default. This includes incremental sync.
For an older test server, see [API selection](docs/user-manual.md#choose-the-api-version).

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
  packfs export / build.zip --revision "$result"

  packfs cat /main.py --revision "$base"
  packfs cat /main.py --revision "$result"
)
```

The last two commands print `print("original")` and `print("edited")`.
The builder can use `build.zip`. Save the ZIP with the job if the build
must be reproducible after the revision leaves history.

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
4. Pass the new ID to the next job. PackFS keeps 512 recent revisions by
   default. To keep an input longer, run `packfs revision archive "$REV"`
   before it expires. Save the returned archive ID.

PackFS does not read `.gitignore`. Keep dependencies and secrets outside
the captured tree. For directory uploads and sync, use explicit exclusions
such as `--exclude node_modules --exclude .git`.

## Performance

A cloud worker can check out an exact revision. On the Codex example, the
following medians include CLI startup and a local server. Each checkout
was verified against the expected file paths and SHA-256 hashes.

| Input | First upload | Checkout | Stored |
|---|---:|---:|---:|
| Codex, 10,693 files | 1.80 s | 1.94 s | 28.35 MB |
| Codex TAR, 119.66 MB | 3.73 s | 0.85 s | 22.61 MB |

Each input used six fresh local stores on RAM-backed ext4 under WSL2.
Network and object store latency will change the results.
See the [CPU and checkout tests](docs/perf.md#cpu-cost-and-tar-checkout),
[six-tool comparison](docs/perf.md#six-tool-rerun) and
[live S3 and BOS checks](docs/perf.md#live-cloud-checks).

## Resources

[User manual](docs/user-manual.md) · [Go SDK](docs/user-manual.md#go) ·
[HTTP v2](docs/design.md#http-v2) · [HTTP v1](docs/design.md#http-contract) · [Architecture](docs/design.md) ·
[CLI skill](docs/SKILL.md) · [Apache 2.0 license](LICENSE)
