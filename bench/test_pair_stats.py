"""Check the identity and isolation requirements for paired comparisons."""
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from pair_stats import summarize


class RootPairs(unittest.TestCase):
    def test_same_binary_different_populations(self):
        with TemporaryDirectory() as d:
            path = Path(d) / "roots.jsonl"
            base = dict(project="is", tree="pinned", pair=1, ms={"upload": 20},
                        existing=0, sha256=["cli", "server"], verified=True)
            other = dict(base, existing=100, ms={"upload": 18})
            done = dict(isolated=True)

            def results(*rows):
                path.write_text("".join(json.dumps(row) + "\n" for row in rows))
                return list(summarize(path))

            self.assertEqual(results(other, base, done)[0][-2:], (-10, 1))
            changed = [dict(row, pair=2, tree="different") for row in (base, other)]
            for rows in [(), (base, other, *changed, done), (base, other), (base, other, dict(isolated=False)), (base, done),
                         (base, base, done), (base, dict(other, sha256=["cli", "different"]), done),
                         (base, dict(other, tree="different"), done), (base, dict(other, verified=False), done)]:
                with self.assertRaises(ValueError):
                    results(*rows)

    def test_build_comparison_still_needs_different_binaries(self):
        with TemporaryDirectory() as d:
            path = Path(d) / "ordinary.jsonl"
            row = dict(project="is", tree="pinned", iteration=1, tool="old", ms={"upload": [20]},
                       sha256=["cli", "server"], verified=True)
            path.write_text(json.dumps(row) + "\n" + json.dumps(dict(row, tool="new")))
            with self.assertRaises(ValueError):
                list(summarize(path))
