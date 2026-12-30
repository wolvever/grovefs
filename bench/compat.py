"""Check old and new macOS clients and servers against the same disk store."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time


def fingerprint(root):
    return {str(p.relative_to(root)): hashlib.sha256(p.read_bytes()).hexdigest() if p.is_file() else "-"
            for p in root.rglob("*")}


def measure(root, binaries):
    src = root / "in"
    src.mkdir()
    for name in ("hello #?%.txt", "中文 文件🙂", "empty", "CON", "dot.", "space ", "A.txt", "nested/" * 60 + "end"):
        path = src / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(name.encode() if name != "empty" else b"")
    (src / "empty-dir").mkdir()
    versions = []
    for node, client in (("base", "base"), ("final", "base"), ("base", "final"), ("final", "final")):
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            host = "127.0.0.1:" + str(sock.getsockname()[1])
        env = dict(os.environ, PACKFS_TOKEN=secrets.token_hex(32), PACKFS_URL="http://" + host,
                   PACKFS_CACHE_DIR=str(root / f"cache{len(versions)}"))

        def call(*args):
            return subprocess.run([binaries[client] / "packfs", *args], cwd=root, env=env,
                                  capture_output=True, timeout=60, check=True).stdout

        server = subprocess.Popen([binaries[node] / "packfsd", "-listen", host, "-store", "disk",
                                   "-data", root / "db"], cwd=root, env=env,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            for _ in range(100):
                try:
                    call("revision", "list")
                    break
                except subprocess.CalledProcessError:
                    time.sleep(.05)
            else:
                raise RuntimeError("server did not start")
            for rev, want in versions:
                if call("cat", "/A.txt", "--revision", rev) != want:
                    raise ValueError("historical content mismatch")
            data = f"{node}-{client}".encode()
            (src / "A.txt").write_bytes(data)
            base = versions[-1][0] if versions else "0"
            rev = json.loads(call("sync", "in", "/", "--base", base))["revision"]
            dest = root / f"out{len(versions)}"
            call("download", "/", dest, "--revision", rev)
            files = fingerprint(src)
            if rev == base or files != fingerprint(dest):
                raise ValueError("checkout mismatch")
            print(json.dumps(dict(server=node, client=client, prior_read=len(versions),
                                  entries=len(files), verified=True)))
            versions.append((rev, data))
        finally:
            server.terminate()
            server.wait(timeout=20)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("base", "final", "scratch"):
        parser.add_argument(arg, type=Path)
    args = parser.parse_args()
    builds = {key: getattr(args, key).resolve() for key in ("base", "final")}
    for name in ("packfs", "packfsd"):
        if len({hashlib.sha256((d / name).read_bytes()).digest() for d in builds.values()}) != 2:
            parser.error("duplicate binary " + name)
    with tempfile.TemporaryDirectory(dir=args.scratch.resolve()) as tmp:
        measure(Path(tmp), builds)
