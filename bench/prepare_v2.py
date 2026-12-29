"""Build matching ZIPs for TestCloud from a pinned OpenAI Codex git archive."""
import argparse
from hashlib import sha256
import json
from pathlib import Path
import tarfile
import tempfile
import zipfile

COMMIT = "8b95df2a1ec2f92e463d9030e131e6b5ca04f8a2"
BEFORE = "1ced954aca80e27d1c40e49a1add7d3c6d2bbbc43b72c9bf4d22f078c19b6f5b"
AFTER = "009f0d150cfbbc21797808f1a55aa012e3b85244fa7999b31584253097078958"


def sample(source):
    # Use the same ranks and edit sequence as compare_layerfs.py codex-small.
    with tarfile.open(source, "r:") as archive:
        names = []
        for item in archive:
            if not item.isfile() or not 80 <= item.size <= 8192:
                continue
            body = archive.extractfile(item).read()
            if b"\0" in body:
                continue
            try:
                body.decode("utf8")
            except UnicodeDecodeError:
                continue
            names.append(item.name)
        names.sort()
        if len(names) < 4096:
            raise ValueError("too few Codex text files")
        paths = [names[i * len(names) // 4096] for i in range(4096)]
        before = {path: archive.extractfile(path).read() for path in paths}
    changes = {}
    for i in range(20):
        for j in range(128):
            path = paths[(j * 32 + i * 17) % len(paths)]
            changes[path] = before[path] + f"\nedit {i:04}\n".encode()
    return before, changes


def describe(files):
    digest = sha256()
    for name, body in sorted(files.items()):
        digest.update(f"{name}\0{sha256(body).hexdigest()}\n".encode())
    return dict(files=len(files), bytes=sum(map(len, files.values())), sha256=digest.hexdigest())


def bundle(path, files):
    with zipfile.ZipFile(path, "x") as out:
        for name, body in sorted(files.items()):
            entry = zipfile.ZipInfo(name)
            entry.create_system = 0
            entry.external_attr = 0o100644 << 16
            out.writestr(entry, body, compress_type=zipfile.ZIP_DEFLATED, compresslevel=6)
    return dict(bytes=path.stat().st_size, sha256=sha256(path.read_bytes()).hexdigest())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("tar", type=Path, help=f"git archive --format=tar {COMMIT}")
    parser.add_argument("dest", type=Path, help="new directory under an existing scratch directory")
    args = parser.parse_args()
    dest = args.dest.absolute()
    if dest.exists() or dest.is_symlink() or not dest.parent.is_dir():
        parser.error("specify a new directory under an existing parent")
    before, changes = sample(args.tar)
    info = dict(commit=COMMIT, before=describe(before), after=describe(before | changes),
                changes=len(changes))
    if info["before"]["sha256"] != BEFORE or info["after"]["sha256"] != AFTER:
        parser.error(f"unexpected tree. Use git archive --format=tar {COMMIT}")
    with tempfile.TemporaryDirectory(dir=dest.parent) as temp:
        stage = Path(temp) / "input"
        stage.mkdir()
        info["archives"] = {name: bundle(stage / name, files) for name, files in
                            [("before.zip", before), ("changes.zip", changes)]}
        (stage / "manifest.json").write_text(json.dumps(info, indent=2) + "\n", encoding="utf8")
        stage.rename(dest)
    print(f"Prepared {len(before)} files and {len(changes)} edits in {dest}")


if __name__ == "__main__":
    main()
