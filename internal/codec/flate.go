package codec

import (
	"archive/zip"
	"bufio"
	"io"
	"sync"

	kpflate "github.com/klauspost/compress/flate"
)

var flateReaders sync.Pool

type pooledFlate struct {
	io.ReadCloser
	br       *bufio.Reader
	resetter kpflate.Resetter
	active   bool
}

func (p *pooledFlate) Close() error {
	if !p.active {
		return nil
	}
	p.active = false
	err := p.ReadCloser.Close()
	p.br.Reset(nil)
	flateReaders.Put(p)
	return err
}

// RegisterFastFlate configures z to use pooled klauspost DEFLATE readers
// backed by a pooled bufio.Reader (implementing io.ByteReader) so Reset
// avoids allocating a 4 KiB buffer per archive entry.
func RegisterFastFlate(z *zip.Reader) {
	z.RegisterDecompressor(zip.Deflate, func(r io.Reader) io.ReadCloser { return OpenFlate(r) })
}

func OpenFlate(r io.Reader) *pooledFlate {
	if p, ok := flateReaders.Get().(*pooledFlate); ok {
		p.br.Reset(r)
		if p.resetter != nil && p.resetter.Reset(p.br, nil) == nil {
			p.active = true
			return p
		}
		p.br.Reset(nil)
	}
	br := bufio.NewReader(r)
	rc := kpflate.NewReader(br)
	res, _ := rc.(kpflate.Resetter)
	return &pooledFlate{ReadCloser: rc, br: br, resetter: res, active: true}
}

func (p *pooledFlate) Buffered() int { return p.br.Buffered() }
