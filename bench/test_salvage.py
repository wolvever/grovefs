"""Exercise offline recovery without pointing a server at damaged data."""
import hashlib
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch
import zipfile

import salvage


class Candidates(unittest.TestCase):
    def setUp(self):
        tmp = TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.folder = Path(tmp.name)
        self.uploads = self.folder / "uploads"
        self.batch = self.uploads / ("a" * 32)
        self.batch.mkdir(parents=True)
        self.out = self.folder / "saved"

    def read(self):
        salvage.catalog(self.uploads, self.out)
        candidates = {}
        for path in (self.out / "by-sha256").iterdir():
            data = path.read_bytes()
            self.assertEqual(path.name, hashlib.sha256(data).hexdigest())
            candidates[path.name] = data
        return [json.loads(line) for line in (self.out / "inventory.jsonl").read_text().splitlines()], candidates

    def test_conflicting_hints_and_missing_recipes(self):
        (self.batch / "plan").write_bytes(b"plan")
        (self.batch / "1.blocks").write_bytes(b"recipe")
        for i, version in enumerate((b"old", b"new")):
            with zipfile.ZipFile(self.batch / str(i), "w") as z:
                z.writestr("index", version)
                z.writestr("../../outside", b"duplicate")
        rows, found = self.read()
        matches = [found[row["sha256"]] for row in rows if row.get("hint") == "index"]
        self.assertEqual(matches, [b"old", b"new"])
        self.assertEqual(len(found), 5)  # Two raw packs and three distinct members.
        self.assertFalse((self.folder / "outside").exists())
        with self.assertRaises(FileExistsError):
            salvage.catalog(self.uploads, self.out)

    def test_physical_frames_are_candidates_only(self):
        try:
            import zstandard
        except ImportError:
            self.skipTest("optional zstandard module unavailable")
        enc = zstandard.ZstdCompressor(write_checksum=True)
        a, b = b"first" * 500, b"second" * 400
        frames = enc.compress(a) + enc.compress(b)
        (self.batch / "0").write_bytes(frames)
        (self.batch / "1").write_bytes(frames[:-2])
        (self.batch / "2").write_bytes(frames[:-1] + bytes([frames[-1] ^ 1]))
        salvage.catalog(self.uploads, self.out, zstd=True)
        rows = [json.loads(line) for line in (self.out / "inventory.jsonl").read_text().splitlines()]
        candidates = [r for r in rows if "physicalFrames" in r]
        self.assertEqual([r["physicalFrames"] for r in candidates], [2])
        self.assertEqual((self.out / "by-sha256" / candidates[0]["sha256"]).read_bytes(), a + b)
        self.assertEqual(len([r for r in rows if "skipped" in r]), 2)

    def test_broken_directory_keeps_next_object(self):
        damaged = b"PK\x03\x04truncated"
        (self.batch / "0").write_bytes(damaged)
        (self.batch / "1").write_bytes(b"intact")
        rows, found = self.read()
        self.assertEqual(set(found.values()), {damaged, b"intact"})
        self.assertEqual(rows[1]["skipped"], "unreadable ZIP")

    def test_bad_crc_and_budget_keep_raw_bytes(self):
        archive = self.batch / "0"
        with zipfile.ZipFile(archive, "w") as z:
            z.writestr("bad", b"original")
            z.writestr("good", b"ok")
            z.writestr("large", b"x" * 20)
        archive.write_bytes(archive.read_bytes().replace(b"original", b"modified"))
        (self.batch / "1.blob").write_bytes(b"direct")
        with patch.object(salvage, "EXPANSION", 12):
            rows, found = self.read()
        self.assertEqual(set(found.values()), {archive.read_bytes(), b"ok", b"direct"})
        self.assertEqual([r["skipped"] for r in rows if "skipped" in r], ["damaged member", "ZIP budget"])


if __name__ == "__main__":
    unittest.main()
