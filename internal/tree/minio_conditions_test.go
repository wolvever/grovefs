package tree

import (
	"errors"
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/wolvever/packfs/internal/store"
)

// Trace only verbs and status codes. Neither URLs nor provider error
// text belongs in the failure summary for a conditional write.
type probeClient struct {
	*http.Client
	t *testing.T
}

func (c probeClient) Do(r *http.Request) (*http.Response, error) {
	res, err := c.Client.Do(r)
	code := 0
	if res != nil {
		code = res.StatusCode
	}
	c.t.Logf("probe %s %03d", r.Method, code)
	return res, err
}

func TestMinIOConditionalAbsence(t *testing.T) {
	ctx := t.Context()
	db := localMinIO(t)
	peer := otherMinIOClient(t, db)
	for _, node := range []*store.S3{db, peer} {
		opts := node.Client.Options()
		opts.HTTPClient = probeClient{opts.HTTPClient.(*http.Client), t}
		node.Client = s3.New(opts)
	}
	if err := store.Probe(ctx, db, "private/probe"); err != nil {
		t.Fatalf("conditional storage probe failed (%T)", err)
	}
	const key = "private/app/head"
	ok(t, store.Save(ctx, db, key, []byte("first"), ""))
	_, tag, err := store.Read(ctx, peer, key)
	ok(t, err)
	ok(t, db.Delete(ctx, key))
	if err = store.Save(ctx, peer, key, []byte("stale"), tag); !errors.Is(err, store.Missing) && !errors.Is(err, store.Conflict) {
		t.Fatalf("stale If-Match on missing object: %T", err)
	}
	if _, _, err = store.Read(ctx, db, key); !errors.Is(err, store.Missing) {
		t.Fatal("stale writer revived head")
	}
}
