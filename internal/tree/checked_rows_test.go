package tree

import (
	"strings"
	"testing"

	"github.com/wolvever/packfs/api"
)

func TestCheckedRowDecoding(t *testing.T) {
	for _, row := range []string{
		`[{"path":"/f"}]`,
		`[{"path":"/f","size":null}]`,
		`[{"path":"/f","size":0,"size":null}]`,
		`[{"path":"/f","size":-1}]`,
		`[{"path":"/f","size":1,"Data":[{"Key":"uploads/f","Length":1,"packBytes":-1}]}]`,
		`[{"path":"/f","size":1,"Data":[{"Key":"uploads/f","Offset":1,"Length":1,"packBytes":1}]}]`,
		`[{"path":"/a","size":0},{"path":"/a","size":0}]`,
		`[{"path":"/a","size":0},null]`,
	} {
		for _, n := range []int{0, 96, 256} {
			if _, err := decodeEntries([]byte(row + strings.Repeat(" ", n))); !IsMetadataError(err) {
				t.Fatalf("accepted %s with padding %d", row, n)
			}
		}
	}
	page := []byte(`[{"path":"/b","size":0},{"path":"/a","size":0}]`)
	rows, err := decodeEntries(page)
	ok(t, err)
	if len(rows) != 2 || rows[0].Path != "/a" || rows[1].Path != "/b" {
		t.Fatal("lost legacy entries")
	}
}

func TestChecksumAllocations(t *testing.T) {
	data := checkedRecord("head", []byte(`{"x":1}`))
	page := Page{SHA256: api.Hash(data)}
	if n := testing.AllocsPerRun(100, func() {
		if !validRecord("head", data) {
			t.Fatal("invalid record")
		}
		if _, err := page.checked(data, nil); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Fatalf("checksum validation allocated %v times", n)
	}
}
