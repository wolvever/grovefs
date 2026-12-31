"""Trace the verified edit from the handoff benchmark using temporary Go overlays."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile
import time

from compare_projects import check, digest, files, fingerprint, verify
from journey_sources import SOURCES
from journeys import ROOT, Run, SUFFIX
from profile_upload import overlay


def build(repo, out):
    out.mkdir(mode=0o700, parents=True, exist_ok=False)
    with tempfile.TemporaryDirectory(dir=out) as temp:
        probes = Path(temp) / "probes"
        overlay(repo, probes, verify=True)
        for cmd in ("packfs", "packfsd"):
            subprocess.run(["go", "build", "-mod=readonly", "-trimpath", "-overlay", probes / "overlay.json",
                            "-o", out / (cmd + SUFFIX), "./cmd/" + cmd], cwd=repo, check=True)


def trace(source, index, binaries, case, plain):
    run = Run(binaries, case)
    work = case / "work"
    path = max(sorted(index), key=lambda k: (source / k).stat().st_size)
    with (case / "log").open("w+b") as log, run.node("publisher", "store") as alice, \
            run.node("agent", "store", log=log) as bob:
        base = run.call("upload", alice, "upload", source, "/", "--base", "0")["revision"]
        run.call("checkout", bob, "download", "/", work, "--revision", base)
        verify(work, index)
        run.call("unchanged", bob, "sync", work, "/", "--base", base)
        run.call("backup", None, "-data", "store", "-backup-metadata", ROOT, "-file", "base.zip")
        target = work / path
        st = target.stat()
        raw = target.read_bytes()
        edited = bytes([raw[0] ^ 1]) + raw[1:]
        target.write_bytes(edited)
        os.utime(target, ns=(st.st_atime_ns, st.st_mtime_ns))
        offset = log.tell()
        start = time.perf_counter_ns()
        p = subprocess.run([run.cli, "--root", ROOT, "sync", work, "/", "--base", base, "--verify"],
                           env=bob, cwd=case, capture_output=True, timeout=600, check=True)
        times = {"wall": round((time.perf_counter_ns() - start) / 1e6, 3)}
        log.seek(offset)
        syncs = []
        for line in (p.stderr + log.read()).splitlines():
            if line.startswith(b"cost."):
                key, us = line[5:].decode().split()
                times[key] = round(times.get(key, 0) + int(us) / 1000, 3)
                if key == "fsync":
                    syncs.append(int(us) / 1000)
        required = {"list", "walk", "hash", "pack", "patch", "index", "write", "commitWith", "fsync"}
        if plain:
            check(set(times) == {"wall"}, "expected ordinary binaries without probes")
        else:
            check(required <= times.keys(), f"missing probes {sorted(required - times.keys())}")
            times["maxFsync"] = max(syncs)
        rev = json.loads(p.stdout)["revision"]
        check(rev != base, "verified edit did not publish")
        run.call("check", alice, "download", "/", case / "check", "--revision", rev)
        verify(case / "check", {**index, path: digest(edited)})
        if plain:
            times.update({k: run.ms[k] for k in ("upload", "checkout", "unchanged")})
            return dict(ms=times, plain=True)
        return dict(ms=times, fsyncCount=len(syncs))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="action", required=True)
    prepare = commands.add_parser("build")
    prepare.add_argument("repo", type=Path)
    prepare.add_argument("bin", type=Path)
    run = commands.add_parser("run")
    run.add_argument("source", type=Path)
    run.add_argument("data", type=Path)
    run.add_argument("--tools", nargs="+", required=True, help="use DATA/TOOL/bin")
    run.add_argument("--plain", action="store_true", help="use ordinary builds and time only the verified edit")
    run.add_argument("--runs", type=int, default=12)
    args = parser.parse_args()
    if args.action == "build":
        build(args.repo.resolve(), args.bin.resolve())
        return
    src, data = args.source.resolve(), args.data.resolve()
    index = files(src)
    tree = fingerprint(index)
    check(tree == SOURCES[src.name][3], "unexpected source tree")
    hashes = {}
    for tool in args.tools:
        check(tool.isalnum(), "invalid label")
        pair = [digest((data / tool / "bin" / (cmd + SUFFIX)).read_bytes()) for cmd in ("packfs", "packfsd")]
        check(pair not in hashes.values(), "duplicate build")
        hashes[tool] = pair
    for i in range(args.runs):
        shift = i % len(args.tools)
        for pos, tool in enumerate(args.tools[shift:] + args.tools[:shift]):
            row = dict(tree=tree, tool=tool, sha256=hashes[tool], iteration=i, position=pos)
            with tempfile.TemporaryDirectory(dir=data) as temp:
                try:
                    row.update(trace(src, index, data / tool / "bin", Path(temp), args.plain))
                except Exception as err:
                    print(json.dumps(dict(row, error=type(err).__name__)), flush=True)
                    raise
            print(json.dumps(row), flush=True)


if __name__ == "__main__":
    main()
