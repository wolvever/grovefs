package packfs

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"testing"
)

func TestDeltaSpans(t *testing.T) {
	source := bytes.Repeat([]byte("abc"), 512)
	old := bytes.Clone(source)
	// A copy boundary can split a 20-byte TAR field. Clear the old
	// metadata on both sides before restoring the new field.
	p := DeltaPlan{Spans: []DeltaSpan{{From: 0, Size: 145}, {From: 145, Size: 367}, {From: -1, Size: 512}}, Clear: []uint32{0}, Headers: make([]byte, 24)}
	copy(p.Headers[4:], bytes.Repeat([]byte("x"), 20))
	encode := func(p DeltaPlan) []byte {
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return append(append(binary.LittleEndian.AppendUint32(nil, uint32(len(b))), b...), source[:512]...)
	}
	apply := func(body []byte) ([]byte, error) {
		var out bytes.Buffer
		n, err := applyDelta(t.Context(), bytes.NewReader(body), bytes.NewReader(source), int64(len(source)), 1024, nil, &out)
		if err == nil && n != int64(len(body)) {
			t.Fatal("incorrect wire count", n)
		}
		return out.Bytes(), err
	}
	expected := append(bytes.Clone(source[:512]), source[:512]...)
	copy(expected[136:], p.Headers[4:])
	got, err := apply(encode(p))
	if err != nil || !bytes.Equal(got, expected) || !bytes.Equal(source, old) {
		t.Fatal("failed to restore split field", err)
	}
	body := encode(p)
	for _, bad := range [][]byte{body[:len(body)-1], append(body, 1), {0xff, 0xff, 0xff, 0xff}} {
		if _, err := apply(bad); err == nil {
			t.Fatal("accepted malformed stream")
		}
	}
	for _, bad := range []DeltaPlan{
		{Spans: []DeltaSpan{{From: -2, Size: 1024}}},
		{Spans: []DeltaSpan{{From: 513, Size: 1024}}},
		{Spans: []DeltaSpan{{From: 0, Size: 1025}}},
		{Spans: p.Spans, Clear: []uint32{3}},
		{Spans: p.Spans, Headers: make([]byte, 48)},
		{Spans: p.Spans, Headers: append([]byte{2}, make([]byte, 23)...)},
	} {
		if _, err := apply(encode(bad)); err == nil {
			t.Fatal("accepted invalid plan", bad)
		}
	}
}
