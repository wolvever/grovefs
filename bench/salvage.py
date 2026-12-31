"""Catalog candidate bytes from a quiescent, local copy of one root's uploads/.

No cloud access, metadata reads, path reconstruction or publication. Treat the
output as sensitive. Deleted, staged and superseded data can all survive.
"""
import argparse
import errno
import hashlib
import io
import json
import os
from pathlib import Path
import re
import stat
import tempfile
import zipfile
import zlib

# Inspect one layer only. Large opaque objects are still saved verbatim.
PACK = 64 << 20
EXPANSION = 1 << 30
MAX_MEMBERS = 200_000


def save(reader, folder, size):
    digest = hashlib.sha256()
    tmp = tempfile.NamedTemporaryFile(dir=folder, delete=False)
    path = Path(tmp.name)
    try:
        with tmp:
            while size:
                data = reader.read(min(size, 1 << 20))
                if not data:
                    raise zipfile.BadZipFile("short read")
                digest.update(data)
                tmp.write(data)
                size -= len(data)
            if reader.read(1):
                raise zipfile.BadZipFile("size mismatch")
        key = digest.hexdigest()
        if not (folder / key).exists():
            path.rename(folder / key)
        return key
    finally:
        path.unlink(missing_ok=True)


def members(path, budget):
    # A user ZIP can look like a pack. Treat names as hints only.
    with path.open("rb") as f:
        if f.read(4) != b"PK\x03\x04":
            return
    try:
        z = zipfile.ZipFile(path)
    except OSError as e:
        if e.errno != errno.EINVAL:  # Invalid central directory offset.
            raise
        yield dict(skipped="unreadable ZIP")
        return
    except (zipfile.BadZipFile, UnicodeError, NotImplementedError):
        yield dict(skipped="unreadable ZIP")
        return
    with z:
        for i, info in enumerate(z.infolist()):
            if budget["entries"] == 0:
                yield dict(index=i, skipped="ZIP budget")
                break
            budget["entries"] -= 1
            if not info.filename or info.filename != info.orig_filename:
                yield dict(index=i, skipped="invalid name")
                continue
            if info.is_dir():
                continue
            if (stat.S_IFMT(info.external_attr >> 16) not in (0, stat.S_IFREG)
                    or info.flag_bits & 1 or info.compress_type not in (0, 8)):
                yield dict(index=i, skipped="unsupported")
                continue
            if info.file_size > budget["bytes"]:
                yield dict(index=i, skipped="ZIP budget")
                continue
            budget["bytes"] -= info.file_size
            try:
                with z.open(info) as f:
                    sha = save(f, path.parent, info.file_size)
                yield dict(index=i, hint=info.filename, sha256=sha, bytes=info.file_size)
            except (zipfile.BadZipFile, zlib.error, EOFError, UnicodeError, NotImplementedError):
                yield dict(index=i, skipped="damaged member")


def frames(path, budget):
    """Try one physical sequence of complete PackFS-style Zstandard frames."""
    import zstandard as zstd

    count = 0
    result = io.BytesIO()
    try:
        with path.open("rb") as f:
            while header := f.read(18):
                params = zstd.get_frame_parameters(header)
                size = params.content_size
                if not params.has_checksum or params.window_size > 1 << 20 or not 0 < size <= 1 << 20:
                    return dict(skipped="unsupported frame")
                if not budget["entries"] or size > budget["bytes"] or result.tell() + size > PACK:
                    return dict(skipped="frame budget")
                budget["entries"] -= 1
                budget["bytes"] -= size
                frame = zstd.ZstdDecompressor().decompressobj()
                start = result.tell()
                result.write(frame.decompress(header))
                while not frame.eof:
                    block = f.read(16384)
                    if not block:
                        return dict(skipped="incomplete frame")
                    result.write(frame.decompress(block))
                if result.tell() - start != size:
                    return dict(skipped="frame length")
                f.seek(-len(frame.unused_data), 1)
                count += 1
    except zstd.ZstdError:
        return dict(skipped="invalid frame sequence")
    size = result.tell()
    result.seek(0)
    return dict(physicalFrames=count, bytes=size, sha256=save(result, path.parent, size))


def catalog(uploads, output, *, zstd=False):
    if uploads.is_symlink() or not uploads.is_dir() or output.resolve().is_relative_to(uploads.resolve()):
        raise ValueError("use a local uploads directory and a separate new output directory")
    output.mkdir(mode=0o700)
    folder = output / "by-sha256"
    folder.mkdir()
    budget = dict(bytes=EXPANSION, entries=MAX_MEMBERS)
    with (output / "inventory.jsonl").open("x") as log:
        for batch in sorted(uploads.iterdir()):
            if batch.is_symlink() or not batch.is_dir() or not re.fullmatch("[a-f0-9]{32}", batch.name):
                raise ValueError("unexpected upload directory")
            for obj in sorted(batch.iterdir()):
                if obj.is_symlink() or not obj.is_file():
                    raise ValueError("unexpected upload object")
                if obj.name == "plan" or obj.suffix == ".blocks":
                    continue
                key = obj.relative_to(uploads).as_posix()
                size = obj.stat().st_size
                with obj.open("rb") as f:
                    sha = save(f, folder, size)
                print(json.dumps(dict(object=key, sha256=sha, bytes=size)), file=log)
                if size > PACK:
                    print(json.dumps(dict(object=key, skipped="large object")), file=log)
                    continue
                if zstd:
                    with (folder / sha).open("rb") as raw:
                        if raw.read(4) == b"\x28\xb5\x2f\xfd":
                            row = frames(folder / sha, budget)
                            print(json.dumps(dict(object=key, **row)), file=log)
                            continue
                for row in members(folder / sha, budget):
                    print(json.dumps(dict(object=key, **row)), file=log)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("uploads", type=Path)
    parser.add_argument("output", type=Path)
    parser.add_argument("--zstd", action="store_true",
                        help="try physical frame sequences (requires Python zstandard)")
    args = parser.parse_args()
    os.umask(0o077)
    catalog(args.uploads, args.output, zstd=args.zstd)
