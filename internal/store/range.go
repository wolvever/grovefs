package store

import (
	"io"
	"net/http"
	"strconv"
	"strings"
)

func objectBody(body io.ReadCloser, tag string, status int, span string, length, off, n int64) (io.ReadCloser, string, error) {
	if off == 0 && n < 0 {
		if status == http.StatusOK && span == "" {
			return body, tag, nil
		}
	} else if status == http.StatusPartialContent {
		want := rangeLength(span, off, n)
		if want > 0 {
			switch length {
			case want:
				return body, tag, nil
			case 0:
				// The SDKs report zero for a missing Content-Length.
				return ExactRange(body, want), tag, nil
			}
		}
	}
	body.Close()
	return nil, "", io.ErrUnexpectedEOF
}

// A matching length alone cannot identify a member inside a pack.
// A request to EOF must reach the reported end of the object.
func rangeLength(span string, off, n int64) int64 {
	unit, value, ok := strings.Cut(span, " ")
	if !ok || !strings.EqualFold(unit, "bytes") {
		return 0
	}
	interval, size, ok := strings.Cut(value, "/")
	if !ok {
		return 0
	}
	first, last, ok := strings.Cut(interval, "-")
	start, e1 := strconv.ParseUint(first, 10, 63)
	end, e2 := strconv.ParseUint(last, 10, 63)
	total, e3 := strconv.ParseUint(size, 10, 63)
	if !ok || e1 != nil || e2 != nil || e3 != nil || start != uint64(off) || end < start || end >= total {
		return 0
	}
	length := int64(end - start + 1)
	if n > 0 && length != n || n < 0 && end != total-1 {
		return 0
	}
	return length
}

// ExactRange requires a known size n >= 0 and a clean EOF after n bytes.
// A decoder can stop at the final compressed block, so Close must also
// report errors on the last read.
func ExactRange(r io.ReadCloser, n int64) io.ReadCloser {
	if checked, ok := r.(*exactRange); ok && checked.left == n {
		return r
	}
	return &exactRange{ReadCloser: r, left: n}
}

type exactRange struct {
	io.ReadCloser
	left int64
	err  error
}

func (r *exactRange) Read(p []byte) (int, error) {
	if r.err != nil {
		return 0, r.err
	}
	if r.left == 0 {
		return 0, r.checkEnd()
	}
	n, err := r.ReadCloser.Read(p[:min(int64(len(p)), r.left)])
	r.left -= int64(n)
	if err == io.EOF && r.left != 0 {
		err = io.ErrUnexpectedEOF
	}
	r.err = err
	return n, err
}

func (r *exactRange) checkEnd() error {
	if r.err == nil {
		var extra [1]byte
		if _, r.err = io.ReadFull(r.ReadCloser, extra[:]); r.err == nil {
			r.err = io.ErrUnexpectedEOF
		}
	}
	return r.err
}

func (r *exactRange) Close() error {
	if r.left == 0 {
		r.checkEnd()
	}
	err := r.ReadCloser.Close()
	if r.err == io.EOF {
		return err
	}
	if r.err != nil {
		return r.err
	}
	return io.ErrUnexpectedEOF
}
