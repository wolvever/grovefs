package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceBindings(t *testing.T) {
	digest := strings.Repeat("a", 64)
	p := filepath.Join(t.TempDir(), "sources.json")
	row := fmt.Sprintf(`{"root":"/a","key":"existing/v1.zip","sha256":%q}`, digest)
	for _, bad := range []string{row + "," + row, strings.Replace(row, "existing", "..", 1), strings.Replace(row, "existing", "packfs/v1", 1), strings.Replace(row, "existing", "https://other", 1), strings.Replace(row, "/a", "a", 1), strings.Replace(row, digest, "0", 1)} {
		if err := os.WriteFile(p, []byte("["+bad+"]"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := sourceBindings(p, "packfs/v1"); err == nil {
			t.Fatal("accepted invalid binding")
		}
	}
	if err := os.WriteFile(p, []byte("["+row+"]"), 0600); err != nil {
		t.Fatal(err)
	}
	grants, err := sourceBindings(p, "packfs/v1")
	if err != nil || grants["/a"][digest] != "existing/v1.zip" || grants["/a/b"][digest] != "" {
		t.Fatal("wrong grants", err)
	}
	for _, m := range []maintenance{{link: "/a", base: "0"}, {link: "/a", sha256: digest}, {base: "0"}, {salvage: "/a"}, {salvage: "/a", file: p, check: "/a"}, {backupDir: "dir", backup: "/a", file: p}, {backupDir: "dir", salvage: "/a"}} {
		if m.validate(0) == nil {
			t.Fatal("invalid flags", m)
		}
	}
}
