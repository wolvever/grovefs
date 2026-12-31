"""Fetch pinned regular-file trees for user journeys. Run no fixture code."""
import argparse
import json
from pathlib import Path
import shutil
import stat
from tempfile import TemporaryDirectory
import unicodedata
import zipfile
import zlib

import requests

from compare_projects import check, digest, fingerprint

# Repository, commit, selected directory, SHA-256 of the relative path / digest map.
# Pin the file contents because GitHub may recompress a source archive.
SOURCES = {
    "is": ("sindresorhus/is", "ebf76d950e570188d1edb44dffdcb659de12e5ae", "source/",
           "73fa0f5dc84cbc8cbc4d3ab4a68b1cb98d2e0f2760cd54a839d2c2231e71b5aa"),
    "json": ("nlohmann/json", "e6074a6306c77dae93d00bd6c4ec07d6aae54309", "single_include/nlohmann/",
             "87618cd531730b7f98543c22e91b4b3113b931127ac76cb263234dd624a32ec6"),
    "click": ("pallets/click", "fb0a8e1a6283e5267478120a6cc0a01909fff3b0", "",
              "a1724feef0d0af4c496d5a8955f2958bd3d7808d41d195f2f47f7e94baa21c99"),
    "icons": ("simple-icons/simple-icons", "bdb4f106a53f2468024038146b41b590200caa87", "icons/",
              "0e86b622371e913ad07ef6e2c2a80d7ac7b6f062af52b666cbba92a529a80c46"),
    "client-go": ("kubernetes/client-go", "1bb406b789ffb5f131e72ac1f1678f03f1031f1f", "",
                  "68a99d60dde9d39c9de657500f5bdd9b642363368b607e6d374677644f1a9592"),
    "image": ("golang/image", "eae7e8f60254a10df19f06d97f8ea61e95408f32", "testdata/",
              "5916978eff76e7c59c4ca6e2e8631a310faa597499b3a792046170f407351d48"),
}


def download(repo, commit, archive):
    url = f"https://codeload.github.com/{repo}/zip/{commit}"
    with requests.get(url, stream=True, timeout=60, allow_redirects=False) as r:
        check(r.status_code == 200, f"{repo}: HTTP {r.status_code}")
        with archive.open("xb") as f:
            for block in r.iter_content(128 << 10):
                check(f.tell() + len(block) <= 32 << 20, "archive too large")
                f.write(block)


def prepare(name, archive, dest):
    repo, commit, prefix, expected = SOURCES[name]
    root = repo.split("/")[1] + "-" + commit + "/" + prefix
    dest.mkdir()
    seen, dirs, sizes, index = set(), set(), [], {}
    total = compressed = 0
    with zipfile.ZipFile(archive) as z:
        check(z.comment == commit.encode(), "unexpected archive commit")
        for m in z.infolist():
            if m.is_dir() or not m.filename.startswith(root):
                continue
            rel = m.filename[len(root):]
            folded = unicodedata.normalize("NFC", rel).casefold()
            check(not {"", ".", "..", ".git"}.intersection(folded.split("/"))
                  and "\\" not in rel and ":" not in rel and m.filename == m.orig_filename,
                  "unsafe archive path")
            check(folded not in seen, "duplicate archive path")
            seen.add(folded)
            check(stat.S_IFMT(m.external_attr >> 16) in (0, stat.S_IFREG), "non-regular entry")
            total += m.file_size
            check(total <= 128 << 20 and len(seen) <= 20000, "tree too large")
            data = z.read(m)
            path = dest / rel
            path.parent.mkdir(parents=True, exist_ok=True)
            with path.open("xb") as f:
                f.write(data)
            dirs.update(tuple(Path(rel).parents)[:-1])
            index[rel] = digest(data)
            compressed += len(zlib.compress(data, 1))
            sizes.append(len(data))
    check(index and fingerprint(index) == expected, f"{name}: tree digest mismatch")
    sizes.sort()
    n = len(sizes)
    return dict(project=name, repo="https://github.com/" + repo, commit=commit, path=prefix or ".",
                archiveSha256=digest(archive.read_bytes()), tree=expected, files=n,
                directories=len(dirs), bytes=total, zlib1Bytes=compressed,
                fileBytes=dict(min=sizes[0], median=sizes[(n-1)//2],
                               p95=sizes[(n*95-1)//100], max=sizes[-1]))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="private directory outside the checkout")
    parser.add_argument("projects", nargs="*", help=", ".join(SOURCES))
    args = parser.parse_args()
    out = args.output.resolve()
    check(not out.is_relative_to(Path(__file__).resolve().parents[1]), "use external scratch")
    out.mkdir(mode=0o700, parents=True, exist_ok=True)
    for name in args.projects or SOURCES:
        check(name in SOURCES and not (out / name).exists(), "unknown or existing project")
        check(shutil.disk_usage(out).free >= 1 << 30, "need 1 GiB free")
        with TemporaryDirectory(dir=out) as temp:
            archive = Path(temp) / "source.zip"
            repo, commit, _, _ = SOURCES[name]
            download(repo, commit, archive)
            row = prepare(name, archive, Path(temp) / name)
            (Path(temp) / name).rename(out / name)
            print(json.dumps(row), flush=True)


if __name__ == "__main__":
    main()
