package server

import (
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

// One operation is a wave of eight stale ZIP writes. Only the private
// transport's idle connection limit changes between runs.
func BenchmarkStalePool(b *testing.B) {
	// Limit the number of fresh connections on hosts with a small port range.
	if os.Getenv("PACKFS_BENCH_POOL") != "1" {
		b.Skip("set PACKFS_BENCH_POOL=1 and use -benchtime=64x")
	}
	const width = 8
	ctx := b.Context()
	s := Server{DB: store.Disk(b.TempDir()), Token: packfs.Token(), Prefix: "test"}
	h := httptest.NewServer(s)
	b.Cleanup(h.Close)
	signer, err := base.NewBearerSigner(s.Token)
	must(b, err)
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, err := z.Create("value")
	must(b, err)
	_, err = w.Write([]byte("edit"))
	must(b, err)
	must(b, z.Close())
	body := buf.Bytes()
	c, err := packfs.New(h.URL, s.Token, "/pool")
	must(b, err)
	seed, err := c.Seed(ctx, map[string][]byte{"value": []byte("seed")})
	must(b, err)
	tip, err := c.MergeZIP(ctx, "/", seed.ID, "winner", bytes.NewReader(body), int64(len(body)))
	must(b, err)

	run := func(name string, idle int) {
		b.Run(name, func(b *testing.B) {
			tr := http.DefaultTransport.(*http.Transport).Clone()
			tr.MaxIdleConnsPerHost = idle
			b.Cleanup(tr.CloseIdleConnections)
			hc := &http.Client{Transport: tr, Timeout: time.Minute}
			var clients [width]*packfs.Client
			for i := range clients {
				api, err := base.NewClient(base.Config{Endpoint: h.URL, Signer: signer, HTTPClient: hc})
				must(b, err)
				clients[i], err = packfs.From(api, "", "/pool")
				must(b, err)
			}
			wave := func(out []firstRead) {
				var ready, done sync.WaitGroup
				var errs [width]error
				start := make(chan struct{})
				ready.Add(width)
				for i, client := range clients {
					done.Go(func() {
						ready.Done()
						<-start
						out[i], errs[i] = traceExchange(b, ctx, nil, func(ctx context.Context) error {
							_, err := client.MergeZIP(ctx, "/", seed.ID, "stale-"+strconv.Itoa(i), bytes.NewReader(body), int64(len(body)))
							return err
						})
					})
				}
				ready.Wait()
				close(start)
				done.Wait()
				for _, err := range errs {
					status(b, err, http.StatusConflict)
				}
			}
			// Bound trace storage even for long runs. Ignore the warmup.
			var scratch [width]firstRead
			wave(scratch[:])
			samples := make([]firstRead, 0, width*1024)
			for b.Loop() {
				wave(scratch[:])
				if len(samples) < cap(samples) {
					samples = append(samples, scratch[:]...)
				}
			}
			history, err := c.History(ctx)
			must(b, err)
			if len(history) != 2 || history[0].ID != tip.ID || history[1].ID != seed.ID {
				b.Fatal("stale request changed history")
			}
			tail := staleTail(samples)
			b.ReportMetric(float64(tr.MaxIdleConnsPerHost), "idle-limit")
			for _, key := range []string{"requests", "reused", "totalP99", "acquireAtTotalP99", "toByteAtTotalP99", "responseAtTotalP99", "reusedAtTotalP99"} {
				b.ReportMetric(float64(tail[key]), key)
			}
		})
	}
	run("Two", 2)
	run("Eight", width)
}
