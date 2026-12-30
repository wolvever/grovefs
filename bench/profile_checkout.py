"""Generate a temporary Go overlay to profile cold checkouts. See docs/perf.md."""

import argparse
import json
from pathlib import Path


def make_overlay(repo, output):
    output = output.resolve()
    output.mkdir(parents=True, exist_ok=False)
    files = {}

    def edit(name, match, replacement):
        src = repo / name
        dst = output / src.name
        text = (dst if str(src) in files else src).read_text(encoding="utf8")
        if text.count(match) != 1:
            raise ValueError(f"Update the checkout probe for {name} at {match}")
        dst.write_text(text.replace(match, replacement), encoding="utf8")
        files[str(src)] = str(dst)

    # The control must still use the real ZIP writer, list, HTTP handlers
    # and cache. Toggle only the two optimizations under test.
    tree = "internal/tree/tree.go"
    pull = "sdk/pull.go"
    sync = "sdk/sync.go"
    edit(tree, 'import (', 'import (\n "os"')
    edit(tree, "cloud && t.Cache != nil && revisionID(revision)",
         'cloud && os.Getenv("PACKFS_PROFILE_MODE") != "zip" && t.Cache != nil && revisionID(revision)')
    edit(pull, "stageStream := full &&",
         'stageStream := os.Getenv("PACKFS_PROFILE_MODE") != "zip" && full &&')
    for file in (pull, sync):
        edit(file, 'import (', 'import (\n "time"')

    # Timings use wall time except for the sum over file creation workers.
    def time_line(file, line, counter):
        start = counter + "Start"
        edit(file, line, f"{start} := time.Now()\n{line}\n"
             f"{counter}.Add(time.Since({start}).Nanoseconds())")

    time_line(pull, "f, e = os.OpenFile(filepath.Join(dir, temp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, createMode)",
              "createNS")
    time_line(pull, "e = c.Download(ctx, remote, rev, &buf)", "zipNS")
    time_line(pull, "n, used, err := c.streamSelection(ctx, s, stageStream, src, &buf, workers, siblings)",
              "streamNS")
    time_line(sync, "listed, localFiles, skipped, e := c.inventory(ctx, local, remote, &o)", "listNS")
    edit(pull, "return apply(ctx, jobs)", """beginApply := time.Now()
        err := apply(ctx, jobs)
        applyNS.Add(time.Since(beginApply).Nanoseconds())
        return err""")
    edit(pull, "func runWorkers(", r'''
        var listNS, zipNS, applyNS, streamNS, createNS atomic.Int64

        func reportCheckout() {
            fmt.Printf("checkout_us inventory=%d zip=%d apply=%d stream=%d create_workers=%d\n",
                listNS.Swap(0)/1000, zipNS.Swap(0)/1000, applyNS.Swap(0)/1000,
                streamNS.Swap(0)/1000, createNS.Swap(0)/1000)
        }

        func runWorkers(''')
    edit(sync, "var plan Plan\n\tif o.Paths", """var plan Plan
        if o.Pull { listNS.Store(0); defer reportCheckout() }
        if o.Paths""")
    anchor = 'checkout(reader, "download", 0, first.Revision, dst, expected)'
    edit("server/revision_series_test.go", anchor, '''
        if count == 0 {
            modes := []string{"zip", "stream", "stream", "zip", "stream", "zip", "zip", "stream"}
            for i := range 24 {
                mode := modes[i % len(modes)]
                t.Setenv("PACKFS_PROFILE_MODE", mode)
                checkout(node(), mode, i, first.Revision, filepath.Join(t.TempDir(), "fresh"), expected)
            }
            return
        }
        ''' + anchor)
    overlay = output / "overlay.json"
    overlay.write_text(json.dumps({"Replace": files}, indent=2), encoding="utf8")
    return overlay


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("output", type=Path, help="new directory for the temporary Go files")
    args = parser.parse_args()
    print(make_overlay(Path(__file__).resolve().parents[1], args.output))
