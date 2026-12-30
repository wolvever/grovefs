package codec

import (
	"archive/zip"
	"hash/crc32"
	"io"
)

// ZIPLink applies the same length and integrity checks on both sides of
// a transfer. The caller checks the target against its own directory.
func ZIPLink(f *zip.File) (string, error) {
	if f.UncompressedSize64 > 2048 || f.Method != zip.Deflate && f.Method != zip.Store {
		return "", zip.ErrFormat
	}
	r, err := f.Open()
	if err != nil {
		return "", zip.ErrFormat
	}
	defer r.Close()
	buf, err := io.ReadAll(io.LimitReader(r, 2049))
	if err != nil || uint64(len(buf)) != f.UncompressedSize64 || crc32.ChecksumIEEE(buf) != f.CRC32 {
		return "", zip.ErrFormat
	}
	return string(buf), nil
}
