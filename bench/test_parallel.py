"""Check the process benchmark's paired trials and storage controls."""
from contextlib import redirect_stdout
from io import StringIO
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from parallel import MODES, REVISIONS, SOURCES, phases, report


class ProcessPairs(unittest.TestCase):
    def test_controls(self):
        with TemporaryDirectory() as d:
            path = Path(d) / "parallel.jsonl"

            def results(*rows):
                path.write_text("".join(json.dumps(row) + "\n" for row in rows))
                with redirect_stdout(StringIO()) as output:
                    report(path)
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
