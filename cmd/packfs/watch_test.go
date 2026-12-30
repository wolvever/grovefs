package main

import (
	"context"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
	"github.com/wolvever/packfs/server"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatchSync(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	token := packfs.Token()
	h := httptest.NewServer(server.Server{DB: store.Disk(t.TempDir()), Token: token, Prefix: "watch", Keep: 5})
	defer h.Close()
	c, e := packfs.New(h.URL, token, "/watch")
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "source")
	write := func(v string) {
		if e := os.WriteFile(path, []byte(v), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write("before")
	done := make(chan error, 1)
	go func() { done <- watchSync(ctx, c, dir, "/", packfs.Options{Delete: true}) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("watch did not stop")
		}
	}()
	wait := func(v string) {
		for {
			select {
			case <-ctx.Done():
				t.Fatal("watch timeout", v)
			case e := <-done:
				done <- e
				t.Fatal("watch stopped", e)
			case <-time.After(50 * time.Millisecond):
				l, e := c.Walk(ctx, "/", "")
				if e == nil && ((v == "" && len(l.Files) == 0) || (len(l.Files) == 1 && l.Files[0].Digest == packfs.Hash([]byte(v)))) {
					return
				}
			}
		}
	}
	wait("before")
	write("after")
	wait("after")
	if e = os.Remove(path); e != nil {
		t.Fatal(e)
	}
	wait("")
}
