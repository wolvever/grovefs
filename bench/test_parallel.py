"""Check the process benchmark's paired trials and storage controls."""
from contextlib import redirect_stdout
from io import StringIO
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import patch

from parallel import MODES, REVISIONS, SOURCES, check_overlap, phases, report, server_revision


class ProcessPairs(unittest.TestCase):
    def test_overlap(self):
        for roots in (1, 8):
            n = roots * 8
            row = dict(roots=roots, writes=n, overlaps=n, oldReads=0, newReads=n,
                       snapshots=n + roots, retries=n, verified=True)
            for old in (0, 1, n):
                check_overlap(dict(row, oldReads=old, newReads=n - old))
            for key in ("writes", "snapshots", "overlaps", "retries", "newReads"):
                with self.assertRaises(ValueError):
                    check_overlap({**row, key: row[key] - 1})
            with self.assertRaises(ValueError):
                check_overlap(dict(row, oldReads=-1, newReads=n + 1))
            with self.assertRaises(ValueError):
                check_overlap(dict(row, verified=False))

    @patch("parallel.subprocess.check_output")
    def test_server_revision(self, version):
        package = "github.com/wolvever/packfs/cmd/packfsd"
        settings = {"vcs": "git", "vcs.revision": "a" * 40, "vcs.modified": "false"}

        def read(path, values):
            fields = [dict(Key=k, Value=v) for k, v in values.items()]
            version.return_value = json.dumps(dict(Path=path, Settings=fields))
            return server_revision("server")

        self.assertEqual(read(package, settings), "a" * 40)
        version.assert_called_once_with(["go", "version", "-m", "-json", "server"])
        for path, fields in ((package[:-1], settings), (package, {}), (package, {**settings, "vcs.modified": "true"}),
                             (package, {**settings, "vcs.revision": "short"})):
            with self.assertRaises(ValueError):
                read(path, fields)

    def test_controls(self):
        with TemporaryDirectory() as d:
            path = Path(d) / "parallel.jsonl"

            def results(*rows, **expected):
                path.write_text("".join(json.dumps(row) + "\n" for row in rows))
                with redirect_stdout(StringIO()) as output:
                    report(path, **expected)
                return output.getvalue()

            rows = [dict(nodes=2, roots=roots, pair=1, variant=mode, position=i,
                         sha256=mode, driverSHA256="driver", tree=SOURCES["is"][3],
                         conflicts=35 if roots == 1 else 0, verified=True,
                         phases=dict.fromkeys(phases(roots), 100), bytes=100,
                         packs=count, views=count)
                    for roots, count in REVISIONS.items() for i, mode in enumerate(MODES)]
            old, new, split_old, split_new = rows
            extra = dict(old, packs=45, views=45)
            self.assertIn("2,1,packs,count,1,45,", results(extra, new, split_old, split_new))
            for invalid in (rows, (extra, new, split_old), (extra, new, split_old, split_new, new),
                            (extra, dict(new, position=0), split_old, split_new),
                            (extra, dict(new, packs=11), split_old, split_new),
                            (extra, new, dict(split_old, views=25), split_new),
                            [dict(row, sha256="same") for row in (extra, new, split_old, split_new)]):
                with self.assertRaises(ValueError):
                    results(*invalid)

            checked = [dict(r, checkedHeads=r["roots"] if r["variant"] == "candidate" else 0) for r in rows]
            self.assertIn("2,1,packs,count,1,10,", results(*checked))
            for i, change in ((0, {"packs": 11}), (0, {"views": 11}), (0, {"checkedHeads": 1}),
                              (1, {"checkedHeads": 0}), (1, {"checkedHeads": True}),
                              (2, {"checkedHeads": 8}), (3, {"checkedHeads": 7}),
                              (3, {"sha256": "baseline"})):
                invalid = checked.copy()
                invalid[i] = dict(invalid[i], **change)
                with self.assertRaises(ValueError):
                    results(*invalid)
            with self.assertRaises(ValueError):
                results(extra, *checked[1:])

            pages = [dict(r, checkedHeads=r["roots"], checkedRoots=r["checkedHeads"]) for r in checked]
            self.assertIn("2,1,packs,count,1,10,", results(*pages))
            for bad in (dict(pages[0], checkedRoots=1), dict(pages[0], checkedHeads=0), checked[0]):
                with self.assertRaises(ValueError):
                    results(bad, *pages[1:])

            revisions = {"baseline": "a" * 40, "candidate": "b" * 40}
            current = [dict(r, formatVersion=2, checkedRoots=r["roots"], serverRevision=revisions[r["variant"]])
                       for r in pages]
            both = []
            for start in (0, 2):
                a, b = current[start:start + 2]
                both.extend([a, b, dict(b, pair=2, position=0), dict(a, pair=2, position=1)])
            self.assertIn("2,1,packs,count,2,10,", results(*both))
            # A missing last pair or node group still gives a balanced file.
            full = both + [dict(r, nodes=8) for r in both]
            expected = dict(expected_pairs=2, expected_nodes=[8, 2])
            self.assertEqual(results(*full), results(*full, **expected))
            with self.assertRaisesRegex(ValueError, "pair count"):
                results(*(r for r in full if r["pair"] == 1), expected_pairs=2)
            with self.assertRaisesRegex(ValueError, "node set"):
                results(*both, expected_nodes=[2, 8])
            with self.assertRaisesRegex(ValueError, "node set"):
                results(*full, expected_nodes=[1, 2])
            for i, change in ((0, {"checkedRoots": 0}), (1, {"checkedHeads": 0}), (2, {"serverRevision": "c" * 40}),
                              (3, {"serverRevision": ""}), (3, {"formatVersion": 3}), (4, {"checkedHeads": 1})):
                invalid = both.copy()
                invalid[i] = dict(invalid[i], **change)
                with self.assertRaises(ValueError):
                    results(*invalid)
            for invalid in ([dict(r, serverRevision="a" * 40) for r in current], [pages[0], *current[1:]],
                            [current[1], current[0], *current[2:]], [*both[2:4], *both[:2], *both[4:]]):
                with self.assertRaises(ValueError):
                    results(*invalid)

            trace = {stage + rank: ms * 1_000_000 for rank in ("P50", "P95", "Max")
                     for stage, ms in (("acquire", 1), ("toByte", 2), ("afterConn", 3), ("total", 4))}
            trace.update(requests=128, reused=84)
            traced = [dict(r, formatVersion=3, staleTail=trace) for r in current]
            report_text = results(*traced)
            self.assertIn("2,8,stale/totalP95,ms,1,4.0,", report_text)
            self.assertIn("2,1,stale/reused,count,1,84,", report_text)
            for change in ({"requests": 127}, {"reused": 129}, {"reused": False}, {"acquireP95": 0},
                           {"totalP95": 5_000_000}, dict.fromkeys(("toByteP50", "toByteP95", "toByteMax"), 4_000_000)):
                with self.assertRaises(ValueError):
                    results(dict(traced[0], staleTail=dict(trace, **change)), *traced[1:])
            with self.assertRaises(ValueError):
                results(current[0], *traced[1:])

            ranks = dict(trace, acquireP99=1_000_000, toByteP99=2_000_000,
                         afterConnP99=3_000_000, totalP99=4_000_000,
                         responseP50=0, responseP95=500, responseP99=1000, responseMax=4000)
            latest = [dict(r, formatVersion=4, staleTail=ranks) for r in current]
            self.assertIn("2,1,stale/responseP99,ms,1,0.001,", results(*latest))
            for invalid in (trace, dict(ranks, totalP99=1), dict(ranks, responseMax=3_000_000)):
                with self.assertRaises(ValueError):
                    results(dict(latest[0], staleTail=invalid), *latest[1:])

            calls = {stage + rank: value * 1_000_000
                     for rank, values in (("P50", (1, 2, 0, 2, 3)), ("P95", (1, 2, 0, 2, 3)),
                                          ("P99", (1, 2, 1, 3, 5)), ("Max", (2, 5, 1, 6, 7)))
                     for stage, value in zip(("acquire", "toByte", "response", "afterConn", "total"), values)}
            calls.update(requests=128, reused=84, acquireAtTotalP99=2_000_000, toByteAtTotalP99=2_000_000,
                         responseAtTotalP99=1_000_000, reusedAtTotalP99=1, acquireAtTotalMax=1_000_000,
                         toByteAtTotalMax=5_000_000, responseAtTotalMax=1_000_000, reusedAtTotalMax=0)
            correlated = [dict(r, formatVersion=5, staleTail=calls) for r in current]
            table = results(*correlated)
            self.assertIn("2,1,stale/acquireAtTotalP99,ms,1,2.0,", table)
            self.assertIn("2,8,stale/toByteAtTotalMax,ms,1,5.0,", table)
            for count in (-1, 0, 1):
                results(dict(correlated[0], staleThrottled=count), *correlated[1:])
            for count in (True, -2, "0"):
                with self.assertRaises(ValueError):
                    results(dict(correlated[0], staleThrottled=count), *correlated[1:])
            for invalid in (ranks, dict(calls, responseAtTotalMax=999_999), dict(calls, acquireAtTotalP99=1_999_999),
                            dict(calls, reusedAtTotalP99=True), dict(calls, reusedAtTotalMax=2), dict(calls, reused=0)):
                with self.assertRaises(ValueError):
                    results(dict(correlated[0], staleTail=invalid), *correlated[1:])

            snapshots = [dict(r, formatVersion=6, checkedSnapshots=REVISIONS[r["roots"]]) for r in correlated]
            self.assertEqual(results(*snapshots), table)
            for invalid in (dict(correlated[0], formatVersion=6), dict(snapshots[0], formatVersion=5),
                            dict(snapshots[0], checkedSnapshots=9), dict(snapshots[0], checkedSnapshots=10.0),
                            dict(snapshots[0], staleTail=dict(calls, responseAtTotalMax=999_999))):
                with self.assertRaises(ValueError):
                    results(invalid, *snapshots[1:])
            with self.assertRaises(ValueError):
                results(*snapshots[:-1], dict(snapshots[-1], checkedSnapshots=23))
