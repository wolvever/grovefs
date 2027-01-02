"""Build public PackFS first-parent ZIPs for TestMinIOReleaseCost."""
import argparse
import hashlib
import io
import json
from pathlib import Path
import subprocess
import tarfile
import zipfile


TIP = "66ec88611616dee68d9b126e283ee7884167d086"
PATHS = ("api", "cmd", "internal", "server", "sdk", "go.mod", "go.sum")


def source(commit):
    data = subprocess.check_output(["git", "archive", "--format=tar", commit, "--", *PATHS])
    with tarfile.open(fileobj=io.BytesIO(data), mode="r:") as archive:
        return {
            f.name: (0o100755 if f.mode & 0o111 else 0o100644, archive.extractfile(f).read())
            for f in archive if f.isfile()
        }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path, help="new directory for PACKFS_TEST_PUBLIC_SOURCE")
    out = parser.parse_args().directory
    # Include the seed's parent to check the first transaction, too.
    commits = subprocess.check_output(
        ["git", "rev-list", "--first-parent", "--reverse", "-22", TIP], text=True
    ).splitlines()
    if len(commits) != 22 or commits[-1] != TIP:
        raise SystemExit("need 22 first-parent commits through " + TIP)
    out.mkdir()
    previous = source(commits[0])
    for index, commit in enumerate(commits[1:]):
        files = source(commit)
        changed = [name for name in files if files[name] != previous.get(name)]
        removed = previous.keys() - files.keys()
        if not changed and not removed:
            raise SystemExit("unchanged source tree at " + commit)
        if any(len(files[name][1]) > 1 << 20 for name in changed):
            raise SystemExit("changed member exceeds incremental ZIP limit at " + commit)
        path = out / f"{index:03d}.zip"
        with zipfile.ZipFile(path, "x") as archive:
            for name, (mode, body) in sorted(files.items()):
                entry = zipfile.ZipInfo(name)
                entry.create_system = 3
                entry.external_attr = mode << 16
                archive.writestr(entry, body, zipfile.ZIP_DEFLATED, compresslevel=6)
        data = path.read_bytes()
        print(json.dumps(dict(
            index=index, commit=commit, parent=commits[index], files=len(files),
            changed=len(changed), removed=len(removed), bytes=sum(len(b) for _, b in files.values()),
            zipBytes=len(data), sha256=hashlib.sha256(data).hexdigest(),
        )))
        previous = files


if __name__ == "__main__":
    main()
