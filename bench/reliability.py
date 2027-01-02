"""Run the integrity suite and optional isolated MinIO drills. Reject missing and skipped tests."""
import argparse
from collections import Counter
import json
import os
from pathlib import Path
import re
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
     ["ConcurrentFinishSameTicket", "LostFirstCommitReply", "DistributedRoots", "StaleHTTP", "ConcurrentSnapshotConsistency", "ProcessHistory", "OverlapOrder"]),
)


# These suites use the current store contracts. The five negative controls
# above target an older source tree that predates these interfaces.
SUITES = {
    "mappings": ("cmd/packfsd", [
        "SnapshotBindingReject", "SnapshotBindingScope", "SnapshotRelease", "SnapshotRules", "SnapshotReload", "ReleaseBackupCommand",
    ]),
    "snapshots": ("internal/tree", [
        "WriteSnapshot", "WriteSnapshotFailures", "SnapshotPublication", "SnapshotReplay", "SnapshotPolicy", "SnapshotEditCost",
        "ReleaseWindows", "ReleaseReadBounds", "ReleaseConcurrentCheck", "ReleaseLegacy", "ReleaseFaults", "ReleaseSymlink",
        "ReleaseBackup", "ReleaseBackupFaults", "ReleaseBackupBoundedReads", "ReleaseRetry", "ReleaseParallel",
        "ParallelReleaseBackupFailure",
        "SnapshotSpill", "SnapshotSpillFailure", "DiskTicketLockExpiry",
    ]),
    "outputs": ("internal/store", [
        "SnapshotCreate", "SnapshotConcurrent", "SnapshotReadFailure", "SnapshotCloudCreate", "SnapshotSpillCloud", "DiskHeadCondition",
        "ProbeConditions", "ProbeInterruptedUpdate",
    ]),
    "publication": ("internal/tree", [
        "CanceledDiskHead", "DiskCommitCacheWait", "ConcurrentRetryView", "StaleBatchReceipt", "StaleContentReceipt", "ReceiptAgreement",
        "ReceiptAfterUncertainSync", "LostHeadWithLiveTicket", "DiskEditIsolation", "DiskEditHandoff",
        "TicketExpiresWhileSavingView", "DiskWaiterReceipts", "RetriedRevisionViews", "ParallelReceiptViews",
        "StaleZIPBody", "RetryStoredBytes",
    ]),
    "transfer": ("internal/tree", [
        "PartTerminalError", "StagedPartCloseFailure", "JoinedBlobRetry", "ChunkCleanupAfterRetry",
        "RecipeCloseFailure", "PayloadCloseFailure", "LinkedCloseFailure", "RestoreReadClose",
        "PayloadTerminalError", "FileDigestWithoutCache", "EmptyStoredRange", "CachedMemberContract",
        "MemberCacheBoundary", "MemberSizeMismatch", "VerifiedReadBudget", "VerifiedReadWorkingSet", "CanceledCacheHit", "LegacyListingIntegrity", "LegacyListingGroupedPages", "LegacyPageOverlap",
    ]),
    "checkpoint": ("internal/tree", [
        "RepairReadFailure", "RepairGroupReads", "CheckpointGroupReads", "CheckpointGroupReadFaults",
        "CheckpointGroupEviction", "CheckpointRangeGap", "CheckpointGroupFailure", "CheckpointPrefetchFailure",
        "CheckCheckpointReads", "BackupRestoreCloseError", "BackupMemberDigests", "RestoreLostReplyDuringCollection",
        "CheckpointReferences", "CheckpointRotatedReceipt", "CheckpointExpiredReceipt", "CheckpointViewBatch",
        "RestoreMemberDigest", "MaintenanceHeadRollback", "RetainedParentCycle",
        "InventoryConsistency", "CompactLostReplyDuringCollection",
    ]),
    "objects": ("internal/store", ["ObjectRangeConsistency", "ObjectResponseFraming", "S3ListingConsistency", "BOSListingConsistency"]),
    "disk": ("internal/store", [
        "DiskDirectoryFailure", "DiskCancelDuringCopy", "DiskReaderLength", "SharedHeadConflict", "HeadUpdateIsolation", "HeadReadBuffer",
    ]),
    "minio": ("internal/tree", [
        "MinIORestoreFaults", "MinIORepairPublication", "MinIOIndependentReplica", "MinIOReplicaRetention",
        "MinIOCheckpointMembers", "MinIOCheckpointChangedArchive", "MinIODifferentialRetry",
        "MinIORestoreExtendedObject", "MinIOShortLinkedZIP", "MinIOReplicaRestart",
        "MinIORetriedTicket", "MinIOContest", "MinIOSinglePublisher", "MinIOWaiterExpiry", "MinIOUncertainWriter",
        "MinIOObjectConsistency", "MinIOMultipartConsistency", "MinIORevisionOrder", "MinIOReplicaConsistency",
        "MinIOConditionalAbsence", "MinIOReleaseBackup", "MinIOPartialInventory", "MinIODeletedSource",
        "MinIOInventoryConsistency", "MinIOReleaseBackupCost",
        "MinIOReleaseCost", "MinIOSnapshot", "MinIOSharedReleaseKey", "MinIOConcurrentCompletion", "MinIOVersionedHead",
    ]),
    "uploads": ("sdk", ["FirstScanPackReplacement", "FirstScanThresholdCountsOnlyRegularFiles"]),
    "downloads": ("sdk", ["DownloadRevision", "SignedDownloadFraming", "CheckoutZIPClose", "SignedDownloadResume", "DownloadUsesSeparateObjectRequest"]),
}


def run(index, package, tests, seed, before=None, file=None, symptom=None):
    folder = before or ROOT
    repeats = 1 if before else 5
    names = ["Test" + name for name in tests]
    cmd = ["go", "test", "-mod=readonly", "-json", f"-count={repeats}", f"-shuffle={seed}",
           "-run", "^(" + "|".join(names) + ")$"]
    with TemporaryDirectory() as tmp:
        if before:
            # Overlay only the regression test. Leave both source trees intact.
            path = Path(package) / (file + "_test.go")
            overlay = Path(tmp) / "overlay.json"
            overlay.write_text(json.dumps({"Replace": {str(before / path): str(ROOT / path)}}))
            cmd.append("-overlay=" + str(overlay))
        result = subprocess.run([*cmd, "./" + package], cwd=folder, capture_output=True, text=True, timeout=900)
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
    if not ok:
        # Keep diagnostics useful without logging arbitrary provider output.
        # Record the failed iteration only. Discard arbitrary provider
        # diagnostics, including paths, headers and response bodies.
        trace = []
        for event in events:
            if event.get("Test") != "TestMinIOConditionalAbsence":
                continue
            if event["Action"] == "run":
                trace = []
            line = event.get("Output", "").strip()
            step = re.fullmatch(r"minio_conditions_test\.go:(\d+): probe (PUT|GET|DELETE) (\d{3})", line)
            if step:
                trace.append([step[2], int(step[3])])
            elif at := re.match(r"(minio(?:_conditions)?_test\.go:\d+):", line):
                trace.append(at[1])
            if event["Action"] == "fail":
                row.setdefault("probeFailures", []).append(trace)
        row["counts"] = {name: {action: outcomes[name, action] for action in ("pass", "skip", "fail")}
                         for name in names}
    print(json.dumps(row, separators=(",", ":")), flush=True)
    if not ok:
        raise SystemExit(f"Unexpected result in round {index}. Inspect {package} with -run {cmd[-1]}.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--before", type=Path, help="extracted PR 34 source for negative controls")
    parser.add_argument("--suite", choices=SUITES, help="run one suite, including opt-in loopback MinIO")
    args = parser.parse_args()
    if args.suite and args.before:
        parser.error("--before is only for the five original controls")
    if args.suite == "minio":
        binary = Path(os.environ.get("PACKFS_TEST_MINIO", ""))
        if not binary.is_absolute() or not binary.is_file() or not os.access(binary, os.X_OK):
            parser.error("set PACKFS_TEST_MINIO to a trusted absolute executable path")
    if not args.suite:
        for i, (package, file, fault, symptom, controls) in enumerate(ROUNDS, start=1):
            if args.before:
                run(i, package, [fault], 3400 + i, args.before.resolve(), file, symptom)
            run(i, package, [fault, *controls], 3400 + i)
    for i, (name, (package, tests)) in enumerate(SUITES.items(), start=1):
        if args.suite == name or (not args.suite and name != "minio"):
            run(name, package, tests, 4000 + i)
