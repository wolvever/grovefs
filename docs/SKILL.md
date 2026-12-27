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
  `cat` writes raw file contents to stdout.
- Use `packfs upload ./src /src` to merge files. For a single file supply
  its full remote filename. For repeated edits use `packfs sync ./src /src`.
- Exclude dependencies explicitly with `--exclude node_modules --exclude .git`.
  Repeat the flags on every sync. PackFS does not read Git ignore rules.
- Use `packfs download /src ./checkout --revision "$REV"` for a new checkout.
  To refresh an existing local tree use `packfs sync ./checkout /src --pull`.
  Sync always takes the local argument first, including on pull.
- Before a mirror operation, inspect the same command with `--dry-run`.
  `--delete` removes unmatched **destination** paths. Directory upload with
  `--overwrite` replaces its contents, including excluded remote files.
  Apply these only when the requested change includes those removals.
- For a build, get the revision ID from a successful write or
  `packfs revision list`. Use `packfs export /src build.zip --revision "$REV"`
  to avoid a local checkout. A new output filename is required.
- Use `packfs revision archive "$REV"` to keep the whole root beyond the
  working history. Save the returned archive ID. Use `restore` only to
  publish the old contents as a new working revision.

## Verify the result

Check the command exit code and returned revision. A clean sync may reuse
the current revision. Compare with `packfs changes /src "$BASE"`. Use
`--verify` if a local tool preserved file timestamps. On a conflict, inspect
the new head and reconcile edits before retrying. Keep the same
`--client-token` only for an identical retried operation.

See the [user manual](user-manual.md) for setup, SDK and HTTP examples.
