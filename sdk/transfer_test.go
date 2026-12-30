package packfs

import (
	"maps"
	"testing"
)

func TestMultipartCompletion(t *testing.T) {
	var zero uint32
	sum := uint32(42)
	src := map[string]*item{"/a": {checksum: &zero}, "/b": {checksum: &sum}}
	ticket := Ticket{ProviderCRC32: true, Targets: []Target{{Multipart: true, Copied: true}, {Multipart: true}, {Multipart: true}, {Multipart: true}}}
	parts := []Part{{File: &File{Path: "/a"}}, {File: &File{Path: "/a"}}, {File: &File{Path: "/b"}}, {File: &File{Path: "/b"}}}
	j := progress{Tags: map[int]string{1: "a", 2: "b", 3: "c"}}
	r := j.completion(ticket, parts, src)
	if !maps.Equal(r.ETags, j.Tags) || !maps.Equal(r.CRC32, map[int]uint32{0: 0, 2: 42}) {
		t.Fatalf("wrong completion %+v", r)
	}
	ticket.ProviderCRC32 = false
	if r := j.completion(ticket, parts, src); r.CRC32 != nil || !maps.Equal(r.ETags, j.Tags) {
		t.Fatalf("wrong strict completion %+v", r)
	}
}
