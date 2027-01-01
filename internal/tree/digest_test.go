package tree

import (
	"strings"
	"testing"
)

func TestDigestValidation(t *testing.T) {
	d := strings.Repeat("0123456789abcdef", 4)
	for i := range len(d) {
		for _, c := range []string{"g", "F", " ", ":", "/", "\x00"} {
			if validDigest(d[:i] + c + d[i+1:]) {
				t.Fatal("invalid digest", i, c)
			}
		}
	}
	if validDigest("") || validDigest(d[1:]) || validDigest(d+"0") || !validDigest(d) {
		t.Fatal("unexpected digest length or alphabet")
	}
	// A cold view can hold hundreds of these references.
	if n := testing.AllocsPerRun(100, func() { validDigest(d) }); n != 0 {
		t.Fatal("allocated to validate a digest", n)
	}
}
