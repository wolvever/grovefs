package packfs

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const defaultCASMaxBytes int64 = 512 << 20

var casPruneMu sync.Mutex

func casPath(cacheDir, digest string) string {
	if cacheDir == "" || len(digest) != 64 {
		return ""
	}
	return filepath.Join(cacheDir, "cas", digest[:2], digest)
}

func casLimit(maxBytes int64) int64 {
	if maxBytes <= 0 {
		return defaultCASMaxBytes
	}
	return maxBytes
}

func casLookup(cacheDir string, f File) string {
	p := casPath(cacheDir, f.Digest)
	if p == "" {
		return ""
	}
	info, err := os.Lstat(p)
	if err != nil || !info.Mode().IsRegular() || info.Size() != f.Size {
		return ""
	}
	return p
}

// casMaterialize creates dst from a verified CAS object using a copy-on-write
// reflink when supported, otherwise copying and checking the SHA-256 digest.
func casMaterialize(src, dst string, mode fs.FileMode, wantDigest string, size int64, verify bool) (info os.FileInfo, ok bool) {
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return nil, false
	}
	if !verify {
		if reflinkFile(src, dst) {
			if err := os.Chmod(dst, mode); err == nil {
				if st, err := os.Stat(dst); err == nil && st.Size() == size {
					now := time.Now()
					_ = os.Chtimes(dst, now, now)
					if st2, err := os.Stat(dst); err == nil {
						return st2, true
					}
					return st, true
				}
			}
			_ = os.Remove(dst)
		}
	}
	in, err := os.Open(src)
	if err != nil {
		return nil, false
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return nil, false
	}
	h := sha256.New()
	buf := copyBuffers.Get().(*[32 << 10]byte)
	n, err := io.CopyBuffer(io.MultiWriter(out, h), io.LimitReader(in, size+1), buf[:])
	copyBuffers.Put(buf)
	if err == nil && (n != size || hex.EncodeToString(h.Sum(nil)) != wantDigest) {
		err = Invalid
	}
	var st os.FileInfo
	if err == nil {
		st, err = out.Stat()
	}
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(dst)
		return nil, false
	}
	return st, true
}

func casStore(cacheDir, digest, srcPath string, size int64, maxBytes int64) {
	dst := casPath(cacheDir, digest)
	if dst == "" || size < 0 || size > casLimit(maxBytes) {
		return
	}
	if st, err := os.Lstat(dst); err == nil && st.Mode().IsRegular() && st.Size() == size {
		now := time.Now()
		_ = os.Chtimes(dst, now, now)
		return
	}
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".cas-*")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	in, err := os.Open(srcPath)
	if err != nil {
		tmp.Close()
		return
	}
	buf := copyBuffers.Get().(*[32 << 10]byte)
	n, err := io.CopyBuffer(tmp, io.LimitReader(in, size+1), buf[:])
	copyBuffers.Put(buf)
	in.Close()
	if err == nil && n != size {
		err = io.ErrUnexpectedEOF
	}
	if err == nil {
		err = tmp.Chmod(0444)
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return
	}
}

func casPrune(cacheDir string, maxBytes int64) {
	casPruneMu.Lock()
	defer casPruneMu.Unlock()
	root := filepath.Join(cacheDir, "cas")
	type entry struct {
		path string
		size int64
		mod  time.Time
	}
	var entries []entry
	var total int64
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || len(d.Name()) != 64 {
			return nil
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		total += info.Size()
		entries = append(entries, entry{path: p, size: info.Size(), mod: info.ModTime()})
		return nil
	})
	if total <= maxBytes {
		return
	}
	slices.SortFunc(entries, func(a, b entry) int {
		return a.mod.Compare(b.mod)
	})
	for _, e := range entries {
		if total <= maxBytes {
			break
		}
		if err := os.Remove(e.path); err == nil {
			total -= e.size
		}
	}
}
