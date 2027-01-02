"""Check the identity and isolation requirements for paired comparisons."""
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from pair_stats import summarize


class GoPairs(unittest.TestCase):
    def test_builds_and_environment_across_pairs(self):
        with TemporaryDirectory() as d:
            path = Path(d) / "go.jsonl"

            def results(*rows):
                path.write_text("".join(json.dumps(r) + "\n" for r in rows))
                return list(summarize(path))

            old = dict(pair=1, order=1, variant="baseline", sha256="old", status=0, gomaxprocs="4",
                       result={"BenchmarkRead": {"ns/op": 20, "iterations": 10}})
            new = dict(old, order=2, variant="candidate", sha256="new",
                       result={"BenchmarkRead": {"ns/op": 18, "iterations": 11}})
            second = [dict(new, pair=2, order=1), dict(old, pair=2, order=2)]
            self.assertEqual(results(old, new, *second)[0][-2:], (-10, 2))
            for changed in ([dict(second[0], sha256="old"), dict(second[1], sha256="new")],
                            [dict(second[0], sha256="other"), second[1]],
                            [dict(r, gomaxprocs="8") for r in second],
                            [dict(second[0], gomaxprocs="8"), second[1]],
                            [dict(r, tree="other") for r in second]):
                with self.subTest(changed=changed), self.assertRaises(ValueError):
                    results(old, new, *changed)

            # Independent benchmarks may use other builds. Older records
            # omit GOMAXPROCS. They remain comparable with each other.
            legacy = [dict(r, sha256="legacy-" + r["sha256"], result={"BenchmarkWrite": {"ns/op": 5}})
                      for r in (old, new)]
            for r in legacy:
                del r["gomaxprocs"]
            self.assertEqual(len(results(old, new, *legacy)), 2)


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

    def test_replay_mode_and_archive(self):
        with TemporaryDirectory() as d:
            path = Path(d) / "replay.jsonl"
            row = dict(project="is", tree="pinned", pair=1, ms={"cold": 10, "warm": 5},
                       recoverable=False, sha256=["cli", "server"], verified=True, position=0,
                       sourceDigest="zip", uploadBytes=12, uploadObjects=1, bytes=20, compilers=0)
            other = dict(row, recoverable=True, position=1, uploadObjects=4, bytes=25)

            def results(candidate):
                path.write_text(json.dumps(row) + "\n" + json.dumps(candidate))
                return list(summarize(path))

            self.assertEqual(results(other)[2][-2:], (25, 0))
            for change in [dict(position=0), dict(sha256=["cli", "other"]), dict(compilers=1),
                           dict(uploadObjects=1), dict(sourceDigest="changed"), dict(verified=False)]:
                with self.assertRaises(ValueError):
                    results(dict(other, **change))

    def test_build_comparison_still_needs_different_binaries(self):
        with TemporaryDirectory() as d:
            path = Path(d) / "ordinary.jsonl"
            row = dict(project="is", tree="pinned", iteration=1, tool="old", ms={"upload": [20]},
                       sha256=["cli", "server"], verified=True)
            path.write_text(json.dumps(row) + "\n" + json.dumps(dict(row, tool="new")))
            with self.assertRaises(ValueError):
                list(summarize(path))


class RotationPairs(unittest.TestCase):
    def test_mismatched_runs(self):
        from chain import INTERVALS, MODES, validate

        hashes = dict(baseline="old", candidate="new")
        rows = [dict(pair=1, position=i, variant=mode, edits=end, verified=True,
                     sha256=hashes[mode], sourceSHA256="source", patchesSHA256="patches",
                     workload="1", inputBytes=10, objects=end, cold=dict(packGets=end // 2),
                     edit=dict(gets=1, puts=4, lists=0), storedBytes=20, metadataBytes=10,
                     uploadBytes=10, deflated=end if i else 0, after=dict(packGets=1),
                     **{"from": start})
                for i, mode in enumerate(MODES) for start, end in INTERVALS]
        self.assertEqual(validate(rows, hashes)[0], 1)
        for change in (dict(sha256="old"), dict(patchesSHA256="other"), dict(deflated=0),
                       dict(cold=dict(packGets=9)), dict(edit=dict(gets=2, puts=4, lists=0)),
                       dict(after=dict(packGets=2))):
            with self.subTest(change=change), self.assertRaises(ValueError):
                validate(rows[:-1] + [dict(rows[-1], **change)], hashes)
