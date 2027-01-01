"""Run five fault drills. Optionally prove each failure against an archive of PR 34."""
import argparse
from collections import Counter
import json
from pathlib import Path
import subprocess
from tempfile import TemporaryDirectory

ROOT = Path(__file__).resolve().parents[1]
# A compile error or a missing test must never pass as a reproduced fault.
ROUNDS = (
    ("internal/tree", "page_integrity", "PageIntegrity", "lookup trusted a substituted page",
     ["PageDigestCache", "FailedPageWriteDoesNotPublish", "CollectDuringPublication"]),
    ("internal/tree", "history_integrity", "HistoryReceiptIntegrity", "retry trusted a changed request",
     ["HistoryCheckVersion", "FailedHistoryRotation", "CachedBlockChecksVisiblePrefix"]),
    ("internal/tree", "backup_fault", "CheckpointOlderReceipt", "accepted a changed receipt behind the checkpoint",
     ["MetadataBackupConcurrentWrite", "DifferentialBackup", "DiskCommitCrash"]),
    ("internal/tree", "recipe_integrity", "RecipeIntegrity", "lost original pack",
     ["RebuildSharedRecipe", "BlockPackCompactionAndConcurrentRetry", "CompactDuringPublication"]),
    ("server", "idempotency", "IdempotencyHeader", "invalid keys made",
     ["ConcurrentFinishSameTicket", "LostFirstCommitReply", "DistributedRoots"]),
)


def run(index, case, before):
    package, file, fault, symptom, controls = case
    folder = before or ROOT
    repeats = 1 if before else 5
    names = ["Test" + name for name in ([fault] if before else [fault, *controls])]
    seed = 3400 + index
    cmd = ["go", "test", "-mod=readonly", "-json", f"-count={repeats}", f"-shuffle={seed}",
           "-run", "^(" + "|".join(names) + ")$"]
    with TemporaryDirectory() as tmp:
        if before:
            # Overlay only the regression test. Leave both source trees intact.
            path = Path(package) / (file + "_test.go")
            overlay = Path(tmp) / "overlay.json"
            overlay.write_text(json.dumps({"Replace": {str(before / path): str(ROOT / path)}}))
            cmd.append("-overlay=" + str(overlay))
        result = subprocess.run([*cmd, "./" + package], cwd=folder, capture_output=True, text=True, timeout=360)
    events = [json.loads(line) for line in result.stdout.splitlines() if line.startswith("{")]
    outcomes = Counter((e["Test"], e["Action"]) for e in events
                       if e.get("Test") and "/" not in e["Test"] and e["Action"] in ("pass", "skip", "fail"))
    expected = Counter({(name, "fail" if before else "pass"): repeats for name in names})
    ok = outcomes == expected and result.returncode == (1 if before else 0)
    if before:
        ok = ok and any(symptom in e.get("Output", "") for e in events)
    elif any(e["Action"] in ("skip", "fail") for e in events):
        ok = False
    row = dict(round=index, variant="baseline" if before else "candidate", tests=names, seed=seed,
               repeats=repeats, expected="reproduced" if before else "passed", verified=ok)
    print(json.dumps(row, separators=(",", ":")), flush=True)
    if not ok:
        raise SystemExit(f"Unexpected result in round {index}. Inspect {package} with -run {names[0]}.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", type=Path, help="extracted PR 34 source for negative controls")
    args = parser.parse_args()
    for i, case in enumerate(ROUNDS, start=1):
        if args.before:
            run(i, case, args.before.resolve())
        run(i, case, None)
