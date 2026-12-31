"""Create one benchmark input from pinned Git objects or local hard links."""
import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import shutil
import tempfile

MANIFEST = Path(__file__).resolve().parent / "results/history/manifest.json"


def dependencies(dest, packages, nested):
    """Create 500 names per package. The CLI sample needs independent copies."""
    dest.mkdir()
    top = dest
    if nested:
        (dest / "index.js").write_bytes(b"export {}")
        top = dest / "node_modules/.pnpm"
    for i in range(packages):
        folder = top / f"dep{i}/node_modules/dep{i}"
        folder.mkdir(parents=True)
        seed = folder / "0.js"
        data = f"export default {i}".encode()
        seed.write_bytes(data)
        for j in range(1, 500):
            target = folder / f"{j}.js"
            if nested:
                os.link(seed, target)
            else:
                target.write_bytes(data)


def app(dest):
    """Create synthetic before/after directories for TestCloud and CLI replays."""
    before, after = dest / "before", dest / "after"
    before.mkdir(parents=True)
    for i in range(96):
        path = before / f"src/d{i // 8}/data{i}.json"
        path.parent.mkdir(parents=True, exist_ok=True)
        rows = [sha256(f"{i}/{j}".encode()).hexdigest() for j in range(104)]
        path.write_text(json.dumps(rows), encoding="utf8")
    shutil.copytree(before, after)
    for phase, root in enumerate((before, after)):
        rows = [f'<li id="{sha256(f"{phase}/{i}".encode()).hexdigest()[:32]}">Item {i}</li>'
                for i in range(3072)]
        (root / "index.html").write_bytes("\n".join(rows).encode())


def git_case(dest, repos, case):
    from history import generate

    limit = case["initial"] if case["initial"] != case["original"] else None
    info = generate(
        repos / case["source"], dest, case["count"], case["tip"],
        files_limit=limit, fill=repos / "t3code" if case["supplement"] else None,
        fill_tip=case.get("supplementTip", "HEAD"), prune=case.get("prune", False),
    )
    for key in ("base", "tip", "count", "initial", "final", "original", "supplement", "supplementTip"):
        if info.get(key) != case.get(key):
            raise ValueError(f"manifest mismatch for {key}: {info.get(key)} != {case.get(key)}")


def main():
    cases = json.loads(MANIFEST.read_text(encoding="utf8"))
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("case", choices=[*cases, "pnpm", "cli", "app"])
    parser.add_argument("dest", type=Path, help="new directory under an existing scratch directory")
    parser.add_argument("--repos", type=Path, help="parent of local Git repositories")
    args = parser.parse_args()
    if args.case in cases and not args.repos:
        parser.error("supply --repos for a Git case")
    dest = args.dest.absolute()
    if dest.exists() or dest.is_symlink():
        parser.error(f"choose a new directory, {dest} already exists")
    if not dest.parent.is_dir() or shutil.disk_usage(dest.parent).free < (8 << 30):
        parser.error("use an existing parent directory with at least 8 GiB free")
    with tempfile.TemporaryDirectory(dir=dest.parent) as temp:
        stage = Path(temp) / "input"
        if args.case == "app":
            app(stage)
        elif args.case == "pnpm":
            dependencies(stage, 800, True)
        elif args.case == "cli":
            dependencies(stage, 21, False)
        else:
            git_case(stage, args.repos.resolve(), cases[args.case])
        stage.rename(dest)
    print(f"Prepared {args.case} in {dest}")


if __name__ == "__main__":
    main()
