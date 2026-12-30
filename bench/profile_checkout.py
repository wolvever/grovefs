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
    edit(tree, 'import (', 'import (\n "os"\n "sync/atomic"')
    edit(tree, "func (t *Tree) open(", """
        var headNS, viewNS, pagesNS, resolveNS atomic.Int64
        func ReportReads() {
            fmt.Printf("reads_us resolve=%d head=%d view=%d pages=%d\\n",
                resolveNS.Swap(0)/1000, headNS.Swap(0)/1000, viewNS.Swap(0)/1000, pagesNS.Swap(0)/1000)
        }
        func (t *Tree) open( """)
    for start, counter in [
        ("var pending func() (View, error)", "resolveNS"),
        ("x := &Tx{Tree: t, ctx: ctx}", "headNS"),
        ("return t.cachedView(ctx, id, nil)", "viewNS"),
        ("b, err := x.pageBytes(p, false)", "pagesNS"),
    ]:
        edit(tree, start, "begin := time.Now(); defer func(){ " + counter +
             ".Add(time.Since(begin).Nanoseconds()) }()\n" + start)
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
    for file, line, counter in [
        (pull, "err = os.MkdirAll(filepath.Join(dir, rel), 0755)", "mkdirNS"),
        (pull, "data, err := j.decode(buf[:item.Size])", "decodeNS"),
        (pull, "_, e = f.Write(checked)", "writeNS"),
        (sync, "\t\t\tc.remember(local, remote, o, localFiles, listed)", "indexNS"),
    ]:
        time_line(file, line, counter)
    for line, call, counter in [
        ("if info, err := f.Stat();", "info, err := f.Stat()", "statNS"),
        ("if closeErr := f.Close();", "closeErr := f.Close()", "closeNS"),
        ("if err = os.Rename(stage, local);", "err = os.Rename(stage, local)", "renameNS"),
    ]:
        edit(pull, line, call + "\nif")
        time_line(pull, call, counter)
    stream = "sdk/selection_stream.go"
    edit(stream, "import (", 'import (\n "os"')
    edit(stream, "if full {", 'if full && os.Getenv("PACKFS_PROFILE_MODE") != "group" {')
    edit(stream, "j := spread(i, len(batch), workers)", "individual.Add(1); j := spread(i, len(batch), workers)")
    edit(stream, "case batches <- siblings:", "case batches <- siblings: grouped.Add(1)")
    edit(pull, "return apply(ctx, jobs)", """beginApply := time.Now()
        err := apply(ctx, jobs)
        applyNS.Add(time.Since(beginApply).Nanoseconds())
        return err""")
    edit(pull, "func runWorkers(", r'''
        var listNS, zipNS, applyNS, streamNS, createNS atomic.Int64

        var mkdirNS, decodeNS, writeNS, statNS, closeNS, renameNS, indexNS atomic.Int64
        var individual, grouped atomic.Int64
        func reportCheckout() {
            i, g := individual.Swap(0), grouped.Swap(0)
            switch os.Getenv("PACKFS_PROFILE_MODE") {
            case "zip":
                if i+g != 0 || zipNS.Load() == 0 || applyNS.Load() == 0 { panic("expected ZIP") }
            case "group":
                if g == 0 || i != 0 || zipNS.Load() != 0 { panic("expected grouped stream") }
            case "stream":
                if i == 0 || g != 0 || zipNS.Load() != 0 { panic("expected independent stream") }
            }
            fmt.Printf("local_us mkdir=%d decode=%d write=%d stat=%d close=%d rename=%d index=%d individual=%d grouped=%d\n",
                mkdirNS.Swap(0)/1000, decodeNS.Swap(0)/1000, writeNS.Swap(0)/1000,
                statNS.Swap(0)/1000, closeNS.Swap(0)/1000, renameNS.Swap(0)/1000, indexNS.Swap(0)/1000, i, g)
            fmt.Printf("checkout_us inventory=%d zip=%d apply=%d stream=%d create_workers=%d\n",
                listNS.Swap(0)/1000, zipNS.Swap(0)/1000, applyNS.Swap(0)/1000,
                streamNS.Swap(0)/1000, createNS.Swap(0)/1000)
        }

        func runWorkers(''')
    edit(sync, "var plan Plan\n\tif o.Paths", """var plan Plan
        if o.Pull { listNS.Store(0); defer reportCheckout() }
        if o.Paths""")
    series = "server/revision_series_test.go"
    edit(series, 'name := fmt.Sprintf("src/%04d.txt", i)', """
        name := fmt.Sprintf("src/%04d.txt", i)
        if os.Getenv("PACKFS_PROFILE_LAYOUT") == "spread" {
            name = fmt.Sprintf("src/%02d/%04d.txt", i%64, i)
            must(t, os.MkdirAll(filepath.Dir(filepath.Join(src, name)), 0700))
        }""")
    anchor = 'checkout(reader, "download", 0, first.Revision, dst, expected)'
    edit("server/revision_series_test.go", anchor, '''
        if count == 0 {
            tree.ReportReads()
            orders := [][3]string{
                {"zip","group","stream"}, {"stream","group","zip"},
                {"group","zip","stream"}, {"stream","zip","group"},
                {"zip","stream","group"}, {"group","stream","zip"},
            }
            for i := range 12 {
                for _, workers := range [][]int{{2,4,8},{8,4,2}}[i%2] {
                    pull.Workers = workers
                    for _, mode := range orders[(i+workers)%len(orders)] {
                        t.Setenv("PACKFS_PROFILE_MODE", mode)
                        checkout(node(), fmt.Sprintf("%s-%d", mode, workers), i,
                            first.Revision, filepath.Join(t.TempDir(), "fresh"), expected)
                        tree.ReportReads()
                    }
                }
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
