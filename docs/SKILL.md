---
name: packfs-cli
description: Use the PackFS CLI to inspect remote files, sync source trees, fetch a specific revision, download a build ZIP, or recover earlier contents.
---

# PackFS CLI

Check `packfs --help` and the relevant subcommand. Use the configured
`PACKFS_URL` and `PACKFS_TOKEN`. Do not print credentials or signed URLs.
Keep the same logical `--root` on every call. The default is `/`.
A remote path is absolute within that root. Use forward slashes.
The CLI uses HTTP v2. A working revision reuses existing file data.
Download a ZIP only if a consumer needs one. On a
[mapped root](user-manual.md#write-release-zips-by-root), keep the same
transfer commands. An automatic snapshot can expose the entire root in
a release ZIP. Keep secrets outside the tree. Confirm publication from
the returned revision, never from the presence of a ZIP. Keep the
version ID and ZIP digest from the release service. If the ZIP is
missing or differs, ask the operator to [check that release](user-manual.md#verify-a-release-zip)
before distributing its URL. A missing hybrid ZIP can still have a
[reserved key](user-manual.md#back-up-hybrid-release-records). Never
assign that key to another revision.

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
  `packfs revision list`. Use `packfs download /src build.zip --zip --revision "$REV"`
  to save a directory as one ZIP. Choose a new output path unless the
  user requested replacement with `--overwrite`.
- To merge ZIP entries into a remote directory, use
  `packfs upload build.zip /src --extract`. A small merge uses PATCH.
  Never add `--overwrite` to retry a failed merge. To keep the ZIP intact use
  `packfs upload build.zip /build.zip` and `packfs download /build.zip build.zip`.
- To publish a workspace, run `packfs sync ./workspace / --base "$REV"`
  with the checkout revision. Repeat `--change src/main.go` for each known edit.
  Keep local writers paused during sync for a consistent source tree.
  `--base` checks only the remote revision. If writers must resume during
  transfer, use [Go SDK capture](user-manual.md#capture-a-workspace).
- To publish several changes together, stage each nonempty file with
  `packfs revision stage LOCAL REMOTE`. Add `--zip` for a ZIP import.
  Use the `create` operation for a new empty file.
  Put the returned operations and other edits in one JSON `operations` array.
  Run `packfs apply edits.json --base "$REV" --client-token "$WRITE_KEY"`.
  Keep the input, base and token for a retry.
- Inspect with `packfs glob '/src/**/*.go'`, `packfs grep 'text' /src`,
  `packfs cat /src/main.go --lines 1:20` or `packfs history /src/main.go`.
  Supply `--revision "$REV"` for a consistent read. Check `truncated`.
- Use `packfs download / source.zip --zip --revision "$REV"` for long-term storage.
  Verify and save the result before the revision expires. Use `restore`
  only to publish old contents as a new revision.

## Verify the result

For a storage check, use `packfsd -check /project` with the configured store.
If the head is missing or damaged, stop writes and cleanup. Use the
[recovery procedure](user-manual.md#recover-a-root) with a trusted backup.
For a root created with `-recoverable`, an operator can instead
[rebuild an isolated replica](user-manual.md#rebuild-from-a-source-zip-and-incremental-packs)
from a confirmed revision ID and surviving packs. Default recovery
requires the entire chain. Use `-base latest` only if the shortest
complete interval is enough. Verify the reported range. Never select
the newest view by timestamp.

Check the command exit code and returned revision. A clean sync may reuse
the current revision. Compare with `packfs changes /src "$BASE"`. Use
`--verify` if a local tool preserved file timestamps. On a conflict, inspect
the new head and reconcile edits before retrying. Keep the same
`--client-token` only for an identical retried operation.

See the [user manual](user-manual.md) for setup, SDK and HTTP examples.
