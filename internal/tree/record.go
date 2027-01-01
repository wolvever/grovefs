package tree

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// The last two fields form an additive v1 checksum. Cover the original
// JSON bytes up to (but excluding) the closing brace. Old readers ignore
// the fields. Plans also bind the storage key, including root and ticket.
const recordFooter = `,"checkVersion":1,"recordSHA256":"`

func recordSum(scope string, raw []byte) [sha256.Size]byte {
	h := sha256.New()
	h.Write([]byte(scope))
	h.Write([]byte{0})
	h.Write(raw)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

func checkedRecord(scope string, raw []byte) []byte {
	raw = raw[:len(raw)-1]
	sum := recordSum(scope, raw)
	raw = append(raw, recordFooter...)
	return append(hex.AppendEncode(raw, sum[:]), '"', '}')
}

func validRecord(scope string, raw []byte) bool {
	const digits = sha256.Size * 2
	n := len(raw) - len(recordFooter) - digits - 2
	if n < 1 || !bytes.HasPrefix(raw[n:], []byte(recordFooter)) {
		// Both fields must be absent in a legacy record. One damaged
		// field, a truncated digest or an unknown version is an error.
		var fields struct {
			Version json.RawMessage `json:"checkVersion"`
			Digest  json.RawMessage `json:"recordSHA256"`
		}
		return json.Unmarshal(raw, &fields) == nil && fields.Version == nil && fields.Digest == nil
	}
	var digest [digits]byte
	sum := recordSum(scope, raw[:n])
	hex.Encode(digest[:], sum[:])
	return bytes.HasSuffix(raw, []byte(`"}`)) && bytes.Equal(digest[:], raw[n+len(recordFooter):len(raw)-2])
}

func storedHead(h Head) []byte {
	return checkedRecord("head", encodeHead(h))
}
