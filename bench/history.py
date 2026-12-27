"""Prepare one first-parent trace from local Git objects. Never check out or execute a project."""
import argparse
from collections import Counter
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import pygit2


def git(repo, *args, **io):
    cmd = ["git", "--no-pager", *args]
    return subprocess.run(cmd, cwd=repo, check=True, **io)


def read(repo, *args):
    return git(repo, *args, stdout=subprocess.PIPE).stdout


def snapshot(repo, ref, prefix=""):
    files = {}
    db = pygit2.Repository(str(repo))

    def walk(tree, directory):
        for item in tree:
            if item.filemode == 0o040000:
                walk(item, directory + item.name + "/")
            elif item.filemode in (0o100644, 0o100755):
                files[directory + item.name] = [str(item.id), item.filemode == 0o100755]

    walk(db.revparse_single(ref).tree, prefix)
    return files


def parents(path):
    while "/" in path:
        path = path.rsplit("/", 1)[0]
        yield path


def changes(repo, count, tip):
    if count == 0:
        return
    with tempfile.TemporaryDirectory() as d:
        log = Path(d) / "git.raw"
        git(
            repo, "log", "--output=" + str(log), "--first-parent", "--reverse",
            "--no-renames", "--diff-merges=first-parent", "--no-ext-diff",
            "--no-textconv", "--raw", "-z", "--no-abbrev",
            "--pretty=format:commit%H %P%x00", "-" + str(count), tip,
        )
        raw = log.read_bytes()
    it = iter(raw.split(b"\0"))
    batch = None
    for row in it:
        row = row.lstrip(b"\n")
        if not row:
            continue
        if row.startswith(b"commit"):
            if batch is not None:
                yield batch
            sha, *parents = row[6:].decode().split()
            batch = dict(sha=sha, merge=len(parents) > 1, add={}, remove=[])
        else:
            before, after, _, sha, _ = row[1:].split()
            path = next(it).decode()
            if after.startswith(b"100"):
                batch["add"][path] = [sha.decode(), after == b"100755"]
            elif before.startswith(b"100"):
                batch["remove"].append(path)
    if batch is not None:
        yield batch


def main():
    p = argparse.ArgumentParser()
    p.add_argument("repo", type=Path)
    p.add_argument("dest", type=Path)
    p.add_argument("count", type=int)
    p.add_argument("--tip", default="HEAD")
    p.add_argument("--files", type=int, dest="files_limit")
    p.add_argument("--fill", type=Path)
    p.add_argument("--fill-tip", default="HEAD")
    p.add_argument("--prune", action="store_true", help="emit deletes for directories that become empty")
    a = p.parse_args()
    print(generate(**vars(a)))


def generate(repo, dest, count, tip, files_limit=None, fill=None, fill_tip="HEAD", prune=False):
    if count < 0 or (files_limit is not None and (count or files_limit < 1)):
        raise ValueError("use a nonnegative count and a positive file limit only for initial imports")
    dest = dest.resolve()
    if shutil.disk_usage(dest.parent).free < (8 << 30):
        raise RuntimeError("need at least 8 GiB of free disk")
    tip = read(repo, "rev-parse", "--verify", "--end-of-options", tip + "^{commit}").strip().decode()
    base = read(repo, "rev-parse", tip + "~" + str(count)).strip().decode()
    files = snapshot(repo, base)
    original = len(files)
    extra = {}
    if files_limit:
        if len(files) < files_limit:
            if not fill:
                raise ValueError("--fill is required if the project has too few files")
            fill_tip = read(fill, "rev-parse", "--verify", "--end-of-options", fill_tip + "^{commit}").strip().decode()
            extra = dict(list(snapshot(fill, fill_tip, "supplement/").items())[: files_limit - len(files)])
            files.update(extra)
        files = dict(list(files.items())[: files_limit])
        if len(files) != files_limit:
            raise ValueError("the repositories do not contain enough regular files")
    info = dict(source=repo.name, base=base, tip=tip, count=count, initial=len(files),
                original=original, supplement=len(extra), prune=prune)
    if extra:
        info["supplementTip"] = fill_tip
    print(info, flush=True)
    dest.mkdir()
    db = pygit2.Repository(str(repo))
    more = pygit2.Repository(str(fill)) if extra else None
    with (
        (dest / "trace.jsonl").open("w", encoding="utf8", newline="\n") as trace,
        (dest / "blobs").open("wb") as target,
    ):
        def emit(batch):
            entries = []
            for path, (sha, exe) in batch["add"].items():
                obj = (more if path in extra else db)[sha]
                data = obj.data
                entries.append([path, sha, "x" if exe else ""])
                target.write(f"{sha} blob {len(data)}\n".encode())
                target.write(data)
                target.write(b"\n")
            record = dict(batch, add=entries)
            print(json.dumps(record, ensure_ascii=False, separators=(",", ":")), file=trace)

        emit(dict(sha=base, merge=False, add=files, remove=[]))
        n = 0
        counts = Counter(d for name in files for d in parents(name)) if prune else None
        for batch in changes(repo, count, tip):
            empty = set()
            for path in batch["remove"]:
                del files[path]
                if counts is not None:
                    for d in parents(path):
                        counts[d] -= 1
                        if not counts[d]:
                            empty.add(d)
            if counts is not None:
                for name in batch["add"]:
                    if name not in files:
                        counts.update(parents(name))
                batch["remove"].extend(sorted((d for d in empty if not counts[d]),
                                              key=lambda p: (-p.count("/"), p)))
            emit(batch)
            files.update(batch["add"])
            n += 1
        if n != count or (n and files != snapshot(repo, tip)):
            raise ValueError("history does not reconstruct tip")
    info["final"] = len(files)
    (dest / "tip.json").write_text(json.dumps(files), encoding="utf8")
    (dest / "info.json").write_text(json.dumps(info), encoding="utf8")
    return info


if __name__ == "__main__":
    main()
