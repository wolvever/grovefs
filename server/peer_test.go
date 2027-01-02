package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	base "github.com/wolvever/base-go/sdk"
	"github.com/wolvever/packfs/internal/store"
	"github.com/wolvever/packfs/internal/tree"
	"github.com/wolvever/packfs/sdk"
)

// Observe the real S3 client without changing its store type. Only one
// mutation runs at a time on a worker. Keep no paths, headers or bodies.
type peerClient struct {
	s3.HTTPClient
	active atomic.Pointer[peerWrite]
}

type peerWrite struct {
	start             time.Time
	gets, puts, heads atomic.Int64
	before, after     atomic.Int64
}

func (c *peerClient) Do(r *http.Request) (*http.Response, error) {
	w := c.active.Load()
	if w != nil {
		switch r.Method {
		case http.MethodGet:
			w.gets.Add(1)
		case http.MethodPut:
			w.puts.Add(1)
			// Exclude the initial empty-root reservation.
			if strings.HasSuffix(r.URL.Path, "/head") && r.Header.Get("If-Match") != "" {
				w.heads.Add(1)
				w.before.Store(time.Since(w.start).Nanoseconds())
				defer func() { w.after.Store(time.Since(w.start).Nanoseconds()) }()
			}
		}
	}
	return c.HTTPClient.Do(r)
}

// Run once per worker against a private, disposable TLS MinIO bucket.
// The caller provisions and removes the bucket. Never log provider errors.
func TestMinIOPeer(t *testing.T) {
	role, enabled := os.LookupEnv("PACKFS_PEER")
	if !enabled {
		t.Skip("requires two isolated MinIO test workers")
	}
	run, bucket := os.Getenv("PACKFS_PEER_RUN"), os.Getenv("PACKFS_BUCKET")
	endpoint := os.Getenv("PACKFS_ENDPOINT")
	key, secret := os.Getenv("PACKFS_ACCESS_KEY"), os.Getenv("PACKFS_SECRET_KEY")
	addr, err := netip.ParseAddrPort(strings.TrimPrefix(endpoint, "https://"))
	hex := func(s string, n int) bool { return len(s) == n && strings.Trim(s, "0123456789abcdef") == "" }
	if role != "0" && role != "1" || !hex(run, 32) || !strings.HasPrefix(bucket, "packfs-") ||
		!hex(strings.TrimPrefix(bucket, "packfs-"), 32) || !hex(key, 20) || !hex(secret, 40) ||
		err != nil || !addr.Addr().IsPrivate() || addr.Addr().Zone() != "" || addr.Port() != 9443 ||
		endpoint != "https://"+addr.String() {
		t.Fatal("invalid private MinIO worker settings")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	me, _ := strconv.Atoi(role)
	other := 1 - me
	prefix := "peers/" + run + "/"
	db := store.NewS3(bucket, "us-east-1", endpoint, key, secret)
	opts := db.Client.Options()
	meter := &peerClient{HTTPClient: opts.HTTPClient}
	opts.HTTPClient = meter
	db.Client = s3.New(opts)
	// Only the other worker's initial claim may already be present.
	if db.Walk(ctx, prefix, func(k string, _ time.Time) error {
		if k != prefix+"0/"+strconv.Itoa(other) {
			return store.Conflict
		}
		return nil
	}) != nil {
		t.Fatal("cannot confirm unused run prefix")
	}
	step := 0
	exchange := func(value string) string {
		t.Helper()
		path := prefix + strconv.Itoa(step) + "/"
		step++
		if store.Save(ctx, db, path+role, []byte(value), "") != nil {
			t.Fatal("cannot create peer marker")
		}
		for {
			data, _, err := store.Read(ctx, db, path+strconv.Itoa(other))
			if err == nil {
				return string(data)
			}
			if !errors.Is(err, store.Missing) {
				t.Fatal("cannot read peer marker")
			}
			select {
			case <-ctx.Done():
				t.Fatal("peer timeout")
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	nonce := packfs.Token()
	if exchange(exchange(nonce)) != nonce {
		t.Fatal("stale peer")
	}

	// Each process owns its server, cache and SDK clients.
	server := func() func(string) *packfs.Client {
		s := Server{DB: db, Token: packfs.Token(), Prefix: prefix + "roots", Cache: tree.NewCache(1 << 20)}
		h := httptest.NewServer(s)
		t.Cleanup(h.Close)
		return func(root string) *packfs.Client {
			c, err := packfs.New(h.URL, s.Token, root)
			if err != nil {
				t.Fatal("cannot start client")
			}
			return c
		}
	}
	client := server()
	shared := client("/shared")
	split := [2]*packfs.Client{client("/split/0"), client("/split/1")}
	type edit struct{ id, path, data string }
	ns := map[string][]int64{"beforeCAS": {}, "atCAS": {}}
	counts := map[string][]int64{}
	statusIs := func(err error, code int) bool {
		var e *base.APIError
		return errors.As(err, &e) && e.StatusCode == code
	}
	write := func(c *packfs.Client, phase, parent string, op edit) string {
		t.Helper()
		w := &peerWrite{start: time.Now()}
		meter.active.Store(w)
		rev, err := c.WriteContent(ctx, op.path, parent, op.path+parent, false, strings.NewReader(op.data), int64(len(op.data)))
		elapsed := time.Since(w.start).Nanoseconds()
		meter.active.Store(nil)
		attemptedHead := w.heads.Load() != 0
		if phase == "shared" && statusIs(err, 409) {
			key := "beforeCAS"
			if attemptedHead {
				key = "atCAS"
				// Split at the final conditional PUT. Prior stages include any
				// earlier attempts. The last interval includes receipt resolution.
				b, a := w.before.Load(), w.after.Load()
				if b <= 0 || b > a || a > elapsed {
					t.Fatal("invalid write trace")
				}
				ns["stage"] = append(ns["stage"], b)
				ns["put"] = append(ns["put"], a-b)
				ns["resolve"] = append(ns["resolve"], elapsed-a)
				counts["attempts"] = append(counts["attempts"], w.heads.Load())
			}
			ns[key] = append(ns[key], elapsed)
			return ""
		}
		if phase == "stale" || phase == "retry" {
			if w.puts.Load() != 0 {
				t.Fatal("stale request or retry staged new data")
			}
			counts[phase] = append(counts[phase], w.gets.Load())
		}
		if phase == "stale" {
			if !statusIs(err, 409) || attemptedHead {
				t.Fatal("expected stale rejection before publication")
			}
			ns[phase] = append(ns[phase], elapsed)
			return ""
		}
		if (phase == "retry") == attemptedHead {
			t.Fatal("unexpected head write count")
		}
		if err != nil || rev.Parent != parent || !hex(rev.ID, 32) {
			t.Fatal("write failed or returned invalid parent")
		}
		ns[phase] = append(ns[phase], elapsed)
		return rev.ID
	}
	const rounds = 8
	var history []edit
	var separate [2][]edit
	var pinned *io.PipeReader
	var first [1]byte
	parent, own := "0", "0"
	for i := range rounds {
		// Write different bytes at identical paths in separate roots.
		var parts, edits [2]edit
		for j := range 2 {
			parts[j] = edit{path: "/value", data: fmt.Sprintf("split-%d-%d", j, i)}
			edits[j] = edit{path: fmt.Sprintf("/note-%d", j), data: fmt.Sprintf("shared-%d-%d", j, i)}
		}
		own = write(split[me], "split", own, parts[me])
		parts[me].id, parts[other].id = own, exchange(own)
		for j := range 2 {
			separate[j] = append(separate[j], parts[j])
		}
		if i == 0 {
			// Hold a pinned SDK read open while the peer advances its root.
			r, w := io.Pipe()
			pinned = r
			defer r.Close()
			old := parts[other]
			go func() { _ = w.CloseWithError(split[other].Download(ctx, old.path, old.id, w)) }()
			if _, err := io.ReadFull(r, first[:]); err != nil {
				t.Fatal("pinned read failed")
			}
		}
		// Both proposals use exactly the same parent. Only the loser rebases.
		edits[me].id = write(shared, "shared", parent, edits[me])
		edits[other].id = exchange(edits[me].id)
		if (edits[0].id == "") == (edits[1].id == "") {
			t.Fatal("expected exactly one winning proposal")
		}
		winner := me
		if edits[me].id == "" {
			winner = other
			edits[me].id = write(shared, "shared", edits[winner].id, edits[me])
		}
		edits[other].id = exchange(edits[me].id)
		win, next := edits[winner], edits[1-winner]
		if next.id == "" || write(shared, "retry", parent, win) != win.id {
			t.Fatal("lost a disjoint edit or duplicate retry")
		}
		write(shared, "stale", parent, edit{path: "/stale", data: "never visible"})
		history = append(history, win, next)
		parent = next.id
	}
	tail, err := io.ReadAll(pinned)
	if err != nil || string(first[:])+string(tail) != separate[other][0].data {
		t.Fatal("pinned read changed")
	}

	cold := server()
	check := func(c *packfs.Client, expected []edit, foreign string) {
		t.Helper()
		got, err := c.History(ctx)
		if err != nil || len(got) != len(expected) {
			t.Fatal("wrong history size")
		}
		read := func(op edit, id string) {
			var b strings.Builder
			if c.Download(ctx, op.path, id, &b) != nil || b.String() != op.data {
				t.Fatal("wrong content")
			}
		}
		last := map[string]edit{}
		prev := "0"
		for i, op := range expected {
			rev := got[len(got)-1-i]
			if rev.ID != op.id || rev.Parent != prev {
				t.Fatal("changed history")
			}
			read(op, op.id)
			prev, last[op.path] = op.id, op
		}
		list, err := c.List(ctx, "/", "", "", 8)
		if err != nil || list.Revision != prev || list.Next != "" || len(list.Files) != len(last) {
			t.Fatal("wrong current root")
		}
		for _, op := range last {
			read(op, "")
		}
		if _, err := c.Revision(ctx, foreign); !statusIs(err, 404) {
			t.Fatal("cross-root lookup did not fail closed")
		}
	}
	check(cold("/shared"), history, own)
	for i := range 2 {
		check(cold("/split/"+strconv.Itoa(i)), separate[i], separate[1-i][0].id)
	}
	fmt.Println(string(tree.JSON(map[string]any{
		"peer": me, "rounds": rounds, "conflicts": len(ns["beforeCAS"]) + len(ns["atCAS"]), "confirmed": len(ns["shared"]) + len(ns["split"]),
		"retries": len(ns["retry"]), "pinned": 1, "revisions": len(history) + len(separate[0]) + len(separate[1]),
		"ns": ns, "counts": counts, "verified": true,
	})))
}
