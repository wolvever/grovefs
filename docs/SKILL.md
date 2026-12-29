---
name: packfs-cli
description: Use the PackFS CLI to inspect remote files, sync source trees, fetch a specific revision, export a build ZIP, or recover earlier contents.
---

# PackFS CLI

Check `packfs --help` and the relevant subcommand. Use the configured
`PACKFS_URL` and `PACKFS_TOKEN`. Do not print credentials or signed URLs.
Keep the same logical `--root` on every call. The default is `/`.
A remote path is absolute within that root. Use forward slashes.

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
- Keep a revision in this root with `packfs snapshot create tested "$REV"`.
  Use `packfs snapshot list` to get IDs. Only remove a requested snapshot
  with `packfs snapshot delete tested "$REV"`.
- Pause writers and stage the workspace with `packfs capture ./workspace / --base "$REV"`.
  Add `--change src/main.go` for one edited file. Use `--sealed` only when
  the caller provides an immutable directory. Add `--reuse-files` for duplicates.
- Use `packfs apply edits.json` for atomic text writes, directory creation and
  single-file removal at a fixed base. Each request needs its own token for retries.
- For v2 atomic file and ZIP edits, use `packfs revision stage LOCAL REMOTE`
  with `--zip` for an import. Put each returned operation in an
  `operations` array. Run `packfs --api-version v2 apply edits.json --base "$REV"`
  with a stable `--client-token`. Keep the operations and token for a retry.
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
