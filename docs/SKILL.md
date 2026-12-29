---
name: packfs-cli
description: Use the PackFS CLI to inspect remote files, sync source trees, fetch a specific revision, export a build ZIP, or recover earlier contents.
---

# PackFS CLI

Check `packfs --help` and the relevant subcommand. Use the configured
`PACKFS_URL` and `PACKFS_TOKEN`. Do not print credentials or signed URLs.
Keep the same logical `--root` on every call. The default is `/`.
A remote path is absolute within that root. Use forward slashes.
Use the default API, v2. For an older test server, set `PACKFS_API_VERSION=v1`
or use `--api-version v1` for one command. The flag overrides the environment.
Do not retry a failed write with a different API version.

## Choose the operation

- Inspect first with `packfs ls /src` or `packfs stat /src/main.go`.
  Discard partial listing output if the command fails.
  `cat` writes raw file contents to stdout.
- Use `packfs upload ./src /src` to merge files. For a single file supply
  its full remote filename. For repeated edits use `packfs sync ./src /src`.
- Exclude dependencies explicitly with `--exclude node_modules --exclude .git`.
  Repeat the flags on every sync. PackFS does not read Git ignore rules.
- Use `packfs download /src ./checkout --revision "$REV"` for a new checkout.
  To refresh an existing local tree use `packfs sync ./checkout /src --pull`.
  Sync always takes the local argument first, including on pull.
  For repeated large edits, use `--chunk-files` on each upload.
  A pull can reuse local bytes when the target has a chunk recipe.
  Use a plain cloud object if the caller needs a direct signed file URL.
- Before a mirror operation, inspect the same command with `--dry-run`.
  `--delete` removes unmatched **destination** paths. Directory upload with
  `--overwrite` replaces its contents, including excluded remote files.
  Apply these only when the requested change includes those removals.
- For a build, get the revision ID from a successful write or
  `packfs revision list`. Use `packfs export /src build.zip --revision "$REV"`
  to avoid a local checkout. A new output filename is required.
- Pause writers and stage the workspace with `packfs capture ./workspace / --base "$REV"`.
  Add `--change src/main.go` for one edited file. Use `--sealed` only when
  the caller provides an immutable directory. Add `--reuse-files` for duplicates.
- To publish several changes together, stage each nonempty file with
  `packfs revision stage LOCAL REMOTE`. Add `--zip` for a ZIP import.
  Use the `create` operation for a new empty file.
  Put the returned operations and other edits in one JSON `operations` array.
  Run `packfs apply edits.json --base "$REV" --client-token "$WRITE_KEY"`.
  Keep the input, base and token for a retry. The older `changes` input
  and named snapshots require [v1 test commands](user-manual.md#v1-test-commands).
- Inspect with `packfs glob '/src/**/*.go'`, `packfs grep 'text' /src`,
  `packfs cat /src/main.go --lines 1:20` or `packfs history /src/main.go`.
  Supply `--revision "$REV"` for a consistent read. Check `truncated`.
- Use `packfs revision archive "$REV"` to keep the whole root beyond the
  working history. Save the returned archive ID. Use `restore` only to
  publish the old contents as a new working revision.

## Verify the result

For a storage check, use `packfsd -check /project` with the configured store.
If the head is missing, stop writes and cleanup. Use the
[recovery procedure](user-manual.md#recover-a-root) with a trusted backup.
Never select the newest view by timestamp.

Check the command exit code and returned revision. A clean sync may reuse
the current revision. Compare with `packfs changes /src "$BASE"`. Use
`--verify` if a local tool preserved file timestamps. On a conflict, inspect
the new head and reconcile edits before retrying. Keep the same
`--client-token` only for an identical retried operation.

See the [user manual](user-manual.md) for setup, SDK and HTTP examples.
