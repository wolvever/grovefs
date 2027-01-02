"""Compare local CLIs on trees and first-parent changes from compare_projects.py."""

import argparse
import hashlib
import http.client
import json
import os
from pathlib import Path
import secrets
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import time
from urllib.parse import urlencode


def check(ok, message):
    if not ok:
        raise RuntimeError(message)


def verify(root, expected):
    files = {p.relative_to(root).as_posix(): hashlib.sha256(p.read_bytes()).hexdigest()
             for p in root.rglob("*") if p.is_file()}
    check(files == expected, f"file mismatch: {len(files)}/{len(expected)}")


def fixture(data, project, src):
    if project == "codex-tar":
        src.mkdir()
        shutil.copyfile(data / "fixtures/codex/0.tar", src / "source.tar")
        return {"source.tar": hashlib.sha256((src / "source.tar").read_bytes()).hexdigest()}
    if project == "codex-small":
        # Select text files by rank so the batch spans the whole path range.
        expected = {}
        with tarfile.open(data / "fixtures/codex/0.tar") as archive:
            candidates = []
            for entry in archive:
                if not entry.isfile() or not 80 <= entry.size <= 8192:
                    continue
                data_bytes = archive.extractfile(entry).read()
                if b"\0" in data_bytes:
                    continue
                try:
                    data_bytes.decode("utf8")
                except UnicodeError:
                    continue
                candidates.append(entry.name)
            candidates.sort()
            check(len(candidates) >= 4096, "too few small text files")
            for i in range(4096):
                key = candidates[i * len(candidates) // 4096]
                dst = (src / key).resolve()
                check(dst.is_relative_to(src) and key not in expected, "invalid sample path")
                data_bytes = archive.extractfile(key).read()
                expected[key] = hashlib.sha256(data_bytes).hexdigest()
                dst.parent.mkdir(parents=True, exist_ok=True)
                dst.write_bytes(data_bytes)
                os.utime(dst, (1600000000, 1600000000))
        return expected
    prefix = data / "fixtures" / project
    expected = json.loads((prefix / "0.json").read_text())
    with tarfile.open(prefix / "0.tar") as archive:
        for member in archive:
            if not member.isfile():
                continue
            path = (src / member.name).resolve()
            check(path.is_relative_to(src) and member.name in expected, "unsafe input")
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(archive.extractfile(member).read())
            os.utime(path, (1600000000, 1600000000))
    verify(src, expected)
    return expected


def trial(work, binary, label, src, index, info, iteration, position, compare=False,
          operations=False, edits=0, spread=False, batches=0, batch_size=128, named=False, chunks=False,
          replay=None, workers=None):
    threads = str(workers or 4)
    chunk_flags = ["--chunk-files"] if chunks else []
    layer = label == "layerfs"
    env = dict(os.environ, HOME=str(work), TMPDIR=str(work),
               XDG_CACHE_HOME=str(work / "cache"), XDG_CONFIG_HOME=str(work / "conf"),
               XDG_RUNTIME_DIR=str(work))
    store = work / "store"
    dest = work / "checkout"
    metrics = {}
    cpu_ms = {}
    resources = {}

    def cpu_seconds():
        # RUSAGE_CHILDREN covers completed CLI calls. The PackFS server
        # stays alive, so include its user and kernel ticks separately.
        import resource
        usage = resource.getrusage(resource.RUSAGE_CHILDREN)
        if sys.platform == "darwin":
            import psutil
            cpu = psutil.Process(daemon.pid).cpu_times() if daemon else None
            return usage.ru_utime, usage.ru_stime, cpu.user if cpu else 0, cpu.system if cpu else 0
        total = usage.ru_utime + usage.ru_stime
        if daemon is not None:
            fields = Path(f"/proc/{daemon.pid}/stat").read_text().rsplit(")", 1)[1].split()
            total += (int(fields[11]) + int(fields[12])) / os.sysconf("SC_CLK_TCK")
        return (total,)
    project, branch = "demo/web", "work"
    name = ""
    if operations or edits or not compare:
        name = next(k for k in sorted(index, key=lambda k: (k != "README.md", k))
                    if k.endswith(".md") and 100 < (src / k).stat().st_size < 24000)
    if operations or batches or replay:
        src = shutil.copytree(src, work / "source")
    path = "/" + name
    original = (src / name).read_bytes() if name else b""
    change = work / "edit"
    change.write_bytes(original + b"\nLayer comparison.\n")
    expected = dict(index)
    expected[name] = hashlib.sha256(change.read_bytes()).hexdigest()

    def call(op, *args):
        before = cpu_seconds() if compare and op and sys.platform in ("linux", "darwin") else None
        start = time.perf_counter_ns()
        result = subprocess.run([binary, *args, *(["--json"] if layer else [])],
                                cwd=work, env=env, capture_output=True, timeout=900)
        ms = (time.perf_counter_ns() - start) / 1e6
        check(result.returncode == 0, (label, op, result.returncode))
        if op:
            metrics.setdefault(op, []).append(round(ms, 3))
            if before is not None:
                times = [round(1000 * (b - a), 3) for a, b in zip(before, cpu_seconds())]
                cpu_ms.setdefault(op, []).append(round(sum(times), 3))
                if sys.platform == "darwin":
                    resources.setdefault(op, []).append(times)
        if (args[0] == "cat" or label in ("rclone", "restic", "juicefs")
                or label == "kopia" and "--json" not in args):
            return result.stdout
        if args[:2] == ("snapshot", "delete") and not result.stdout:
            return None
        return json.loads(result.stdout)

    def stored():
        objects = [p for p in store.rglob("*") if p.is_file()]
        if label == "juicefs":
            objects += list(work.glob("meta.db*"))
        check(objects, "empty store")
        return objects

    def edit_project(target):
        if layer:
            call("fork", "branch", "fork", project, branch, "main")

        def read(at):
            if layer:
                return call("past" if at else "read", "file", "read", project, branch, path,
                            *(["--at", first] if at else []))["text"].encode()
            return call("past" if at else "read", "cat", path,
                        *(["--revision", first] if at else []))

        for _ in range(3):
            stat = (call("stat", "file", "stat", project, branch, path) if layer
                    else call("stat", "stat", path))
            check(stat["size"] == len(original), "stat mismatch")
            check(read(False) == original, "read mismatch")
        if layer:
            last = call("edit", "file", "write", project, branch, path,
                        "--from", change, "-m", "edit")["commit"]
            diff = call("diff", "commit", "diff", project, branch, "--from", first)
            history = call("history", "commit", "list", project, branch)
        else:
            last = call("edit", "upload", change, path)["revision"]
            diff = call("diff", "changes", "/", first)
            history = call("history", "revision", "list")
        check(first != last and name in str(diff) and first in str(history)
              and last in str(history), ("history mismatch", str(history)[:210], str(diff)[:250]))
        check(read(True) == original, "history read mismatch")
        phase = "edited_checkout" if operations else "checkout"
        if layer:
            call(phase, "project", "export", project, target, "--branch", branch)
        else:
            call(phase, "download", "/", target)

    def edit_peer():
        target = work / "after"
        for _ in range(3):
            if label == "rclone":
                stat = json.loads(call("stat", "lsjson", store / name, "--stat"))
                check(stat["Size"] == len(original), "stat mismatch")
                check(call("read", "cat", store / name) == original, "read mismatch")
            elif label == "kopia":
                check(call("read", "show", first + path) == original, "read mismatch")
            elif label == "restic":
                check(call("read", "-r", store, "dump", rev, src / name) == original, "read mismatch")

        (src / name).write_bytes(change.read_bytes())
        result = call("edit", *sync)
        if label == "restic":
            last = json.loads(result.splitlines()[-1])["snapshot_id"]
            check(rev != last, "unchanged backup")
            diff = call("diff", "-r", store, "diff", rev, last)
            history = call("history", "-r", store, "snapshots", "--json")
            check(rev in history.decode() and last in history.decode() and name in diff.decode(), "backup history")
            check(call("past", "-r", store, "dump", rev, src / name) == original, "history read mismatch")
            call("edited_checkout", "-r", store, "restore", last + ":" + str(src), "--target", target)
        elif label == "kopia":
            last = result["rootEntry"]["obj"]
            check(last != first, "unchanged backup")
            diff = call("diff", "diff", first, last)
            history = call("history", "snapshot", "list", "--json")
            check(first in str(history) and last in str(history) and name in diff.decode(), "backup history")
            check(call("past", "show", first + path) == original, "history read mismatch")
            call("edited_checkout", "snapshot", "restore", last, target)
        elif label == "juicefs":
            call("edited_checkout", *restore[:-1], str(target) + "/")
        else:
            call("edited_checkout", "copy", str(store) + "/", target, "--transfers", threads)

    def check_moves():
        directory = "/_bench"
        copy = directory + "/copy"
        moved = directory + "/moved"
        check(not any(k.startswith(directory[1:] + "/") for k in index), "test path exists")
        if layer:
            call("mkdir", "file", "mkdir", project, branch, directory)
            call("copy", "file", "cp", project, branch, path, copy)
            call("move", "file", "mv", project, branch, copy, moved)
            data = call(None, "file", "read", project, branch, moved)["text"].encode()
            call("remove", "file", "rm", project, branch, moved)
            call("rmdir", "file", "rm", project, branch, directory)
        elif label == "rclone":
            call("mkdir", "mkdir", store / directory[1:])
            call("copy", "copyto", store / name, store / copy[1:])
            call("move", "moveto", store / copy[1:], store / moved[1:])
            data = call(None, "cat", store / moved[1:])
            call("remove", "deletefile", store / moved[1:])
            call("rmdir", "rmdir", store / directory[1:])
        else:
            call("mkdir", "mkdir", directory)
            call("copy", "cp", path, copy)
            call("move", "mv", copy, moved)
            data = call(None, "cat", moved)
            call("remove", "rm", moved)
            call("rmdir", "rmdir", directory)
        check(data == change.read_bytes(), "moved file mismatch")
        if layer:
            call("restore_file", "file", "cp", project, branch, path, path, "--from", first, "--overwrite")
            restored = call(None, "file", "read", project, branch, path)["text"].encode()
        elif label == "rclone":
            return
        else:
            call("restore_file", "restore", path, "--revision", first)
            restored = call(None, "cat", path)
        check(restored == original, "restored file mismatch")

    def check_warm_calls():
        # Let the downloaded files age past the SDK's two-second stamp guard.
        time.sleep(2.1)
        for op in ("first_sync_after_download", "second_sync_after_download"):
            plan = call(op, "sync", dest, "/", "--delete")
            check(plan["revision"] == first and not any(plan[k] for k in ("changed", "removed", "sent")),
                  "download did not round-trip")

        def list_http():
            # A new connection for each traversal, as in one CLI invocation.
            conn = http.client.HTTPConnection(host, timeout=30)
            headers = {"X-PackFS-Root": "/",
                       "Authorization": "Bearer " + env["PACKFS_TOKEN"]}
            files = []
            cursor = ""
            seen = set()
            duration = 0
            try:
                while True:
                    params = dict(path="/", revision=first if cursor else "", cursor=cursor, limit=10000)
                    params["recursive"] = "true"
                    query = urlencode(params)
                    start = time.perf_counter_ns()
                    conn.request("GET", "/api/v2/files?" + query, headers=headers)
                    resp = conn.getresponse()
                    body = resp.read()
                    duration += time.perf_counter_ns() - start
                    check(resp.status == 200, "listing request failed")
                    page = json.loads(body)
                    check(page["revision"] == first, "wrong page revision")
                    files.extend(page["files"])
                    nxt = page.get("cursor")
                    if not nxt:
                        break
                    check(nxt not in seen, "cursor did not advance")
                    seen.add(nxt)
                    cursor = nxt
            finally:
                conn.close()
            metrics.setdefault("list_http", []).append(round(duration / 1e6, 3))
            return files

        for i in range(6):
            order = ("list_http", "list_cli", "cached_sync", "verify_sync")
            for op in order[i % 4:] + order[:i % 4]:
                if op.startswith("list"):
                    files = list_http() if op == "list_http" else call(op, "ls", "/")["files"]
                    check({f["path"][1:]: f["sha256"] for f in files if not f.get("directory")} == index,
                          "warm listing mismatch")
                else:
                    flags = ["--verify"] if op == "verify_sync" else []
                    plan = call(op, "sync", src, "/", "--delete", *flags)
                    check(plan["revision"] == first and not any(plan[k] for k in ("changed", "removed", "sent")),
                          "warm sync changed source")

    def repeat_edits(row):
        if layer:
            call("fork", "branch", "fork", project, branch, "main")
        else:
            check_warm_calls()

        def usage():
            sizes = {}
            for obj in stored():
                group = "total" if layer else next((k for k in ("pages", "uploads", "history", "views")
                                                   if k in obj.relative_to(store).parts), "other")
                sizes[group] = sizes.get(group, 0) + obj.stat().st_size
            return sizes

        names = [name] * edits
        if spread:
            choices = [k for k in sorted(index) if k.endswith((".md", ".rs", ".py", ".go", ".ts"))
                       and 100 < (src / k).stat().st_size < 24000]
            check(len(choices) >= edits, "too few distinct sources for --spread")
            names = [choices[i * len(choices) // edits] for i in range(edits)]

        row.update(before=usage(), edits=edits)
        if spread:
            row["paths"] = names
        else:
            row["file"] = name
        versions = {first: (name, original)}
        final = dict(index)
        previous = {}
        for key in names:
            data = previous[key] if key in previous else (src / key).read_bytes()
            data += b"\nLayer comparison.\n"
            change.write_bytes(data)
            if layer:
                rev = call("edit", "file", "write", project, branch, "/" + key,
                           "--from", change, "-m", "edit")["commit"]
            else:
                rev = call("edit", "upload", change, "/" + key)["revision"]
            check(rev not in versions, "repeated revision")
            previous[key] = data
            final[key] = hashlib.sha256(data).hexdigest()
            versions[rev] = (key, data)
        row["after"] = usage()
        for rev, (key, data) in versions.items():
            if layer:
                out = call("past", "file", "read", project, branch, "/" + key, "--at", rev)["text"].encode()
            else:
                out = call("past", "cat", "/" + key, "--revision", rev)
            check(out == data, "edit history mismatch")
        target = work / "after"
        if layer:
            call("edited_checkout", "project", "export", project, target, "--branch", branch)
        else:
            call("edited_checkout", "download", "/", target)
        verify(target, final)

    def snapshot_id(snapshot, expected_files):
        if label == "restic":
            summary = json.loads(snapshot.splitlines()[-1])
            check(summary["total_files_processed"] == expected_files, "backup file count")
            return summary["snapshot_id"]
        stats = snapshot.get("stats", {})
        summary = snapshot["rootEntry"].get("summ", {})
        check(not (snapshot.get("incomplete") or stats.get("errorCount")
                   or stats.get("ignoredErrorCount") or summary.get("numFailed"))
              and summary.get("files", stats.get("fileCount")) == expected_files,
              "incomplete snapshot")
        return snapshot["rootEntry"]["obj"]

    def history(row):
        from compare_projects import checkout, fingerprint
        data, steps = replay
        previous = index

        def directories(files):
            return {p.as_posix() for k in files for p in Path(k).parents[:-1]}

        old_dirs = directories(index)
        for n, step in enumerate(steps, 1):
            current = checkout(info["project"], n, src, previous, data)
            keys = sorted(k for k in current if previous.get(k) != current[k])
            removed = sorted(previous.keys() - current.keys())
            check(step["step"] == n and step["changed"] == len(keys) and step["removed"] == len(removed)
                  and fingerprint(current) == step["tree"], "wrong Git change")
            dirs = directories(current)
            # Git has no empty directories. Drop obsolete parents after their files.
            for name in sorted(old_dirs - dirs, reverse=True):
                (src / name).rmdir()
                removed.append(name)
            verify(src, current)
            row.setdefault("history", []).append(step)
            yield keys, removed, current, len(dirs - old_dirs)
            previous, old_dirs = current, dirs

    def batch_edits(row):
        # Use deterministic, scattered text replacements. One call publishes a batch.
        paths = sorted(index)
        width = 1 if info["project"] == "codex-tar" else batch_size
        check(replay or width <= len(paths), "batch exceeds available paths")
        archive = info["project"] == "codex-tar"
        head = first if label not in ("rclone", "restic", "juicefs") else None
        expect = dict(index)
        if layer:
            call("fork", "branch", "fork", project, branch, "main")
        sent = []
        output = work / "after"
        if replay:
            changes = history(row)
        else:
            changes = (([paths[(j * len(paths) // width + i * 17) % len(paths)] for j in range(width)],
                        [], expect, 0) for i in range(batches))
        for i, (keys, removed, expect, added_dirs) in enumerate(changes):
            if not replay:
                for key in keys:
                    f = src / key
                    if archive:
                        # This is a blob after the first overwrite. No TAR parser reads it.
                        with f.open("r+b") as handle:
                            handle.seek((i * 104729) % (f.stat().st_size - 65536))
                            handle.write(hashlib.shake_256(str(i).encode()).digest(65536))
                    else:
                        with f.open("ab") as handle:
                            handle.write(f"\nedit {i:04}\n".encode())
                    expect[key] = hashlib.sha256(f.read_bytes()).hexdigest()
            if layer:
                updates = [dict(op="rm", path="/" + k) for k in removed]
                updates.extend(dict(op="write", path="/" + k, content=(src / k).read_bytes().decode())
                               for k in keys)
                change.write_text(json.dumps(updates, ensure_ascii=False), encoding="utf8")
                last = call("batch", "file", "apply", project, branch, "--from", change, "-m", "batch")["commit"]
                check(head != last, "no new commit")
                head = last
            elif label in ("kopia", "restic", "juicefs", "rclone"):
                result = call("batch", *sync)
                if label in ("restic", "kopia"):
                    head = snapshot_id(result, len(expect))
            else:
                flags = [a for k in keys for a in ("--change", k)] if named else []
                if replay and named:
                    check(not removed, "named replay requires file additions and updates only")
                    added_dirs = 0  # SyncChanges counts leaves and creates parents implicitly.
                    row["named"] = True
                elif replay:
                    flags = ["--delete", "--verify"]
                result = call("batch", "sync", src, "/", "--base", head, *flags, *chunk_flags)
                check(result["changed"] == len(keys) + added_dirs and result["removed"] == len(removed)
                      and head != result["revision"], "incomplete batch")
                head = result["revision"]
                sent.append(result["sent"])
        if layer:
            call("updated", "project", "export", project, output, "--branch", branch)
        elif label == "restic":
            call("updated", "-r", store, "restore", head + ":" + str(src), "--target", output)
        elif label == "kopia":
            call("updated", "snapshot", "restore", head, output)
        elif label == "juicefs":
            call("updated", *restore[:-1], str(output) + "/")
        elif label == "rclone":
            call("updated", "copy", str(store) + "/", output, "--transfers", threads)
        else:
            call("updated", "download", "/", output, "--revision", head)
            pull = call("incremental", "sync", dest, "/", "--pull", "--revision", head,
                        *(["--delete"] if replay else []))
            row.update(chunks=chunks, initial_sent=initial_sent, upload_bytes=sent, pull_bytes=pull["sent"], pulled=pull["changed"])
            verify(dest, expect)
            if named and not replay:
                repeat = call("duplicate", "sync", src, "/", "--base", head, *flags, *chunk_flags)
                row.update(repeat_bytes=repeat["sent"], repeat_changed=repeat["changed"],
                           repeat_revision=repeat["revision"] != head)
        verify(output, expect)
        row["edited_bytes"] = sum(p.stat().st_size for p in stored())
        if not replay:
            row.update(batch_size=width, batches=batches, named=named)

    def complete():
        verify(dest, index)
        objects = stored()
        row = dict(info, tool=label, iteration=iteration, position=position,
                   ms=metrics, store_bytes=sum(p.stat().st_size for p in objects),
                   store_files=len(objects), pages=sum("pages" in p.parts for p in objects),
                   verified=True)
        if cpu_ms:
            row["cpu_ms"] = cpu_ms
        if resources:
            row["client_server_user_sys_ms"] = resources
        if workers and label in ("kopia", "juicefs", "restic", "rclone"):
            row["workers"] = workers
        if batches or replay and replay[1]:
            batch_edits(row)
        if edits:
            repeat_edits(row)
        if operations:
            if label in ("kopia", "restic", "rclone", "juicefs"):
                edit_peer()
            else:
                edit_project(work / "after")
            verify(work / "after", expected)
            row.update(file=name, edited_bytes=sum(p.stat().st_size for p in stored()))
            if label not in ("juicefs", "restic", "kopia"):
                check_moves()
        if sys.platform == "darwin":
            import resource
            import psutil
            # For one trial per process, this is the largest completed CLI's peak.
            # The still-running server is excluded. Its RSS is a point sample.
            row["children_peak_bytes_so_far"] = resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss
            if daemon:
                row["server_end_rss_bytes"] = psutil.Process(daemon.pid).memory_info().rss
        return row

    daemon = None
    try:
        verify(src, index)
        if sys.platform == "darwin" and compare:
            # macOS can charge first-launch checks to a freshly copied CLI.
            # Other clients already execute an untimed store initialization.
            start = time.perf_counter_ns()
            subprocess.run([binary, "--help"], cwd=work, env=env, capture_output=True, timeout=60, check=True)
            metrics["launch_help"] = [round((time.perf_counter_ns() - start) / 1e6, 3)]
        if label in ("rclone", "restic", "juicefs"):
            check(compare, "use --compare for other storage tools")
            if label == "rclone":
                config = work / "empty.conf"
                config.touch()
                env.update(RCLONE_CONFIG=str(config), RCLONE_CACHE_DIR=str(work / "cache"))
                store.mkdir()
                sync = ["sync", "--checksum", "--create-empty-src-dirs", "--transfers", threads,
                        str(src) + "/", str(store) + "/"]
                restore = ["copy", str(store) + "/", dest, "--transfers", threads]
            elif label == "juicefs":
                env["jtest"] = "sqlite3://" + str(work / "meta.db")
                call(None, "--no-agent", "format", "--storage", "file", "--trash-days", "0",
                     "--bucket", str(store) + "/", env["jtest"], "bench-vol")
                sync = ["--no-agent", "sync", "--threads", threads, "--dirs", "--check-all",
                        "--delete-dst", str(src) + "/", "jfs://jtest/"]
                restore = ["--no-agent", "sync", "--threads", threads, "--dirs", "jfs://jtest/",
                           str(dest) + "/"]
            else:
                env.update(RESTIC_PASSWORD=secrets.token_hex(24), RESTIC_CACHE_DIR=str(work / "cache"))
                call(None, "-r", store, "init")
                sync = ["-r", store, "backup", src, "--json"]
                if workers:
                    sync.extend(["--read-concurrency", threads])
            for i in range(4):
                result = call("unchanged" if i else "first", *sync)
                if label == "restic":
                    rev = snapshot_id(result, len(index))
            for phase in ("list", "repeat_list"):
                if label == "rclone":
                    paths = call(phase, "lsf", "-R", "--files-only", store).decode().splitlines()
                    check(set(paths) == set(index), "list mismatch")
                if label == "restic":
                    result = call(phase, "-r", store, "ls", "--json", rev)
                    paths = [json.loads(line) for line in result.splitlines()]
                    check({str(Path(v["path"]).relative_to(src)) for v in paths if v.get("type") == "file"}
                          == set(index), "restic file list mismatch")
            if label == "restic":
                restore = ["-r", store, "restore", rev + ":" + str(src), "--target", dest]
            call("checkout", *restore)
            return complete()
        if label == "kopia":
            env.update(KOPIA_CONFIG_PATH=str(work / "repo.conf"),
                       KOPIA_PASSWORD=secrets.token_hex(24), KOPIA_LOG_DIR=str(work / "log"),
                       KOPIA_CACHE_DIRECTORY=str(work / "cache"))
            call(None, "repository", "create", "filesystem", "--path=" + str(store),
                 "--no-persist-credentials", *(["--no-use-keychain"] if sys.platform == "darwin" else []))
            sync = ["snapshot", "create", src, "--json", "--no-progress"]
            if workers:
                sync.extend(["--parallel", threads])
            for i in range(4):
                snapshot = call("unchanged" if i else "first", *sync)
                obj = snapshot_id(snapshot, len(index))
                if i == 0:
                    first = obj
                check(obj == first, "changed snapshot contents")
            if compare:
                for phase in ("list", "repeat_list"):
                    result = call(phase, "list", "-r", first)
                    paths = [v.split("/", 1)[1] for v in result.decode().splitlines() if not v.endswith("/")]
                    check(sorted(paths) == sorted(index), "Kopia listing mismatch")
            call("checkout", "snapshot", "restore", first, dest)
            if compare:
                return complete()
            verify(dest, index)
            return dict(info, tool=label, iteration=iteration, position=position,
                        ms=metrics, verified=True)
        if layer:
            env["LAYERFS_ROOT"] = str(store)
            env["LAYERFS_CALLER"] = "bench"
            call(None, "home", "init")
            call(None, "store", "create", "demo")
            first = call("first", "project", "init", project, src)["commit"]
            if compare:
                for phase in ("list", "repeat_list"):
                    cursor = None
                    total = 0
                    seen = set()
                    paths = []
                    while True:
                        results = call(phase, "file", "glob", project, "main", "*", "--limit", "1000",
                                       *(["--cursor", cursor] if cursor else []))
                        total += len(results["items"])
                        paths.extend(v["path"].removeprefix("/") for v in results["items"]
                                     if v["type"] != "dir")
                        cursor = results.get("next_cursor")
                        if not cursor:
                            break
                        check(cursor not in seen, "cursor loop")
                        seen.add(cursor)
                    check(sorted(paths) == sorted(index), "LayerFS listing mismatch")
                    metrics[phase] = [round(sum(metrics[phase]), 3)]
                    if phase in cpu_ms:
                        cpu_ms[phase] = [round(sum(cpu_ms[phase]), 3)]
                call("checkout", "project", "export", project, dest, "--branch", "main")
                return dict(complete(), glob_entries=total)
        else:
            with socket.socket() as port:
                port.bind(("127.0.0.1", 0))
                address = port.getsockname()
            host = "%s:%d" % address
            env.update(PACKFS_URL="http://" + host, PACKFS_TOKEN=secrets.token_hex(24),
                       PACKFS_CACHE_DIR=str(work / "cache"))
            extra = {"grouped": ["-group-pages"], "plain": ["-group-pages=false"]}.get(label, [])
            daemon = subprocess.Popen([binary.with_name("packfsd"), "-listen", host,
                                       "-data", store, *extra], cwd=work, env=env)
            for _ in range(300):
                check(daemon.poll() is None, "packfsd failed to start")
                try:
                    with socket.create_connection(address, 0.1):
                        break
                except OSError:
                    time.sleep(0.02)
            result = call("first", "upload", src, "/", *chunk_flags)
            first = result["revision"]
            initial_sent = result["sent"]
            for _ in range(3):
                plan = call("unchanged", "sync", src, "/", "--delete", *chunk_flags)
                check(plan["revision"] == first and plan["changed"] == plan["removed"]
                      == plan["sent"] == 0, "unexpected upload")

        if compare:
            for phase in ("list", "repeat_list"):
                files = call(phase, "ls", "/")["files"]
                check({v["path"][1:]: v["sha256"] for v in files if not v.get("directory")}
                      == index, "PackFS listing mismatch")
            call("checkout", "download", "/", dest)
            return complete()

        edit_project(dest)
        verify(dest, expected)
        files = [p for p in store.rglob("*") if p.is_file()]
        check(len(files) > 0, "missing store")
        return dict(info, tool=label, iteration=iteration, position=position, file=name,
                    ms=metrics, store_bytes=sum(p.stat().st_size for p in files),
                    store_files=len(files), pages=sum("pages" in p.parts for p in files),
                    verified=True)
    finally:
        if daemon is not None:
            daemon.terminate()
            daemon.wait(timeout=15)


def arguments(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("data", type=Path, help="inputs with fixtures, fixtures.jsonl and binaries")
    parser.add_argument("--projects", nargs="+", help="Use all six inputs in --compare by default")
    parser.add_argument("--runs", type=int, default=3)
    parser.add_argument("--compare", action="store_true", help="Compare first write, repeat, listing and checkout")
    parser.add_argument("--tools", nargs="+", choices=["old", "pre", "new", "grouped", "plain", "layerfs", "kopia",
                                                       "juicefs", "restic", "rclone"],
                        help="Use all storage tools in --compare by default")
    parser.add_argument("--operations", action="store_true",
                        help="Compare a directory, then edit a file and verify a second checkout")
    parser.add_argument("--spread", action="store_true", help="Edit distinct files in path order with --edits")
    parser.add_argument("--edits", type=int,
                        help="Measure repeated file edits, storage growth and PackFS warm reads")
    parser.add_argument("--batches", type=int, help="Change text files in a fresh source copy, or patch codex-tar")
    parser.add_argument("--batch-size", type=int, default=128, help="Number of files modified per batch")
    parser.add_argument("--named", action="store_true", help="Use PackFS sync --change for batches or Git histories without removals")
    parser.add_argument("--chunk-files", action="store_true", help="Use PackFS chunk negotiation for large blobs")
    parser.add_argument("--replay", action="store_true", help="Apply pinned Git changes, verify initial and final trees")
    parser.add_argument("--workers", type=int, help="Set Rclone, JuiceFS, restic and Kopia transfer workers")
    args = parser.parse_args(argv)
    if args.workers is not None and args.workers < 1:
        parser.error("use a positive number of workers")
    if args.replay:
        from compare_projects import PROJECTS
        if args.named:
            args.projects = args.projects or ["skill-cli", "toolworker", "codex"]
            args.tools = args.tools or ["new", "layerfs"]
            if set(args.tools) - {"old", "new", "layerfs"} or not set(args.tools) & {"old", "new"}:
                parser.error("use named Git replay with PackFS and optionally LayerFS")
        args.projects = args.projects or list(PROJECTS)
        if args.operations or args.edits is not None or args.batches is not None or set(args.projects) - PROJECTS.keys():
            parser.error("--replay requires unmodified Git trees and no synthetic changes")
        args.compare = True
    if args.batches is not None:
        if (not 1 <= args.batches <= 500 or args.batch_size < 1 or args.operations or args.edits is not None
                or not args.projects or set(args.projects) - {"codex-small", "codex-tar"}):
            parser.error("use --batches 1..500 with --projects codex-small or codex-tar")
        args.tools = args.tools or ["new"]
        if args.chunk_files and set(args.projects) != {"codex-tar"}:
            parser.error("--chunk-files requires codex-tar")
        if "codex-tar" in args.projects and "layerfs" in args.tools:
            parser.error("the LayerFS text edit test needs codex-small")
        if (args.named or args.chunk_files) and set(args.tools) - {"old", "new", "pre", "plain", "grouped"}:
            parser.error("--named and --chunk-files require PackFS")
        args.compare = True
    elif args.chunk_files or args.named and not args.replay:
        parser.error("use --batches, or --replay with --named")
    if args.spread and args.edits is None:
        parser.error("--spread requires --edits")
    if args.edits is not None:
        args.compare = True
        args.tools = args.tools or ["new", "plain", "layerfs"]
        args.projects = args.projects or ["codex"]
        if (not 1 <= args.edits < 512 or args.operations or "codex-tar" in args.projects or
                set(args.tools) - {"old", "pre", "new", "grouped", "plain", "layerfs"}):
            parser.error("use --edits 1..511 on directory inputs with old, pre, new, plain, grouped or layerfs only")
    if args.operations:
        args.compare = True
        args.projects = args.projects or ["base-go"]
        if "codex-tar" in args.projects:
            parser.error("--operations requires a directory")
    if args.runs < 1:
        parser.error("--runs must be positive")
    if args.compare:
        args.projects = args.projects or ["base-go", "durabletask-python", "skill-cli", "toolworker",
                                          "codex", "codex-tar"]
        args.tools = args.tools or ["new", "plain", "layerfs", "rclone", "juicefs", "restic", "kopia"]
    else:
        args.projects = args.projects or ["base-go", "toolworker", "codex"]
        args.tools = args.tools or ["old", "new", "layerfs"]
    return args


def main():
    args = arguments()
    data = args.data.resolve()
    rows = [json.loads(line) for line in (data / "fixtures.jsonl").read_text().splitlines()]
    with tempfile.TemporaryDirectory(dir=Path.cwd()) as tmp:
        root = Path(tmp)
        binaries = {}
        hashes = {}
        for label in args.tools:
            home = root / label
            home.mkdir()
            packfs = label in ("old", "pre", "new", "grouped", "plain")
            files = ["packfs", "packfsd"] if packfs else [label]
            hashes[label] = {}
            for name in files:
                version = "new" if label in ("grouped", "plain") else label
                src = data / (version + "linux") if packfs else data
                shutil.copyfile(src / name, home / name)
                (home / name).chmod(0o700)
                hashes[label][name] = hashlib.sha256((home / name).read_bytes()).hexdigest()
            # Page grouping is already on by default. Only plain disables it.
            if packfs and label != "plain":
                check(all(hashes[label] != hashes[other] for other in binaries if other != "plain"),
                      "duplicate PackFS variant: " + label)
            binaries[label] = home / files[0]
        if args.replay and "old" in hashes and "new" in hashes:
            check(all(hashes["old"][k] != hashes["new"][k] for k in hashes["old"]), "duplicate replay binary")
        for project in args.projects:
            base = "codex" if project == "codex-small" else project
            info = next(r for r in rows if r["project"] == base and r["step"] == 0)
            src = root / ("src-" + project)
            check(src.resolve().parent == root, "invalid fixture name")
            index = fixture(data, project, src)
            if project == "codex-small":
                original = json.loads((data / "fixtures/codex/0.json").read_text())
                check(hashlib.sha256(json.dumps(original, sort_keys=True).encode()).hexdigest() == info["tree"]
                      and all(original.get(k) == v for k, v in index.items()), "invalid sample source")
                info = dict(info, project=project, files=len(index), changed=len(index),
                            bytes=sum((src / name).stat().st_size for name in index),
                            tree=hashlib.sha256(json.dumps(index, sort_keys=True).encode()).hexdigest(),
                            skipped=info["files"] - len(index))
                for key in ("fileBytes", "directories", "zlib1Bytes"):
                    info.pop(key, None)  # Full-tree statistics do not describe this sample.
            check(hashlib.sha256(json.dumps(index, sort_keys=True).encode()).hexdigest() == info["tree"],
                  "fixture hash mismatch")
            replay = None
            if args.replay:
                from compare_projects import PROJECTS
                steps = [r for r in rows if r["project"] == project]
                _, tip, count = PROJECTS[project]
                check(len(steps) == count + 1 and steps[0] == info and steps[-1]["commit"] == tip,
                      "missing Git history")
                if args.named:
                    check(count and not any(r["removed"] for r in steps), "expected Git edits without deletions")
                replay = (data, steps[1:])
            for i in range(args.runs):
                shift = i % len(args.tools)
                order = args.tools[shift:] + args.tools[:shift]
                if args.replay:
                    order = args.tools[::-1] if i % 2 else args.tools
                for j, label in enumerate(order):
                    with tempfile.TemporaryDirectory(dir=root) as case:
                        row = trial(Path(case), binaries[label], label, src, index, info, i, j, args.compare,
                                    args.operations, args.edits, args.spread, args.batches,
                                    args.batch_size, args.named, args.chunk_files, replay, args.workers)
                        row["sha256"] = hashes[label]
                        print(json.dumps(row, separators=(",", ":")), flush=True)
            verify(src, index)


if __name__ == "__main__":
    main()
