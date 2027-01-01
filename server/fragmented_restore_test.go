package server

import (
	"net/http/httptest"
	"testing"

	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/sdk"
)

func TestFragmentedRestoreOnDisk(t *testing.T) {
	meter := &cloudStore{Store: store.Disk(t.TempDir())}
	// Expose disk reads and sized walks without the cloud signing methods.
	db := struct {
		store.Store
		store.SizedWalker
	}{meter, meter}
	s := Server{DB: db, Token: packfs.Token(), Prefix: "test"}
	node := func() *packfs.Client {
		h := httptest.NewServer(s)
		t.Cleanup(h.Close)
		c, err := packfs.New(h.URL, s.Token, "/project")
		must(t, err)
		return c
	}
	cloudRootRestore(t, meter, node(), node(), true)
}
