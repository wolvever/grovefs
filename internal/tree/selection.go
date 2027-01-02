package tree

import (
	"archive/zip"
	"bufio"
	"context"
	"encoding/binary"
	"io"
)

// PrepareSelection maps each small file to its position in the request.
// A nil writer asks the caller to return an ordinary ZIP. Check every row
// before sorting or sending anything so that fallback is safe.
func (x *Tx) PrepareSelection(rows []Entry) func(io.Writer) error {
	for _, row := range rows {
		if row.Directory || row.Symlink != "" || row.Size < 0 || row.Size > 32<<10 {
			return nil
		}
		if row.Size == 0 && len(row.Data) == 0 {
			continue
		}
		if len(row.Data) != 1 {
			return nil
		}
		s := row.Data[0]
		if s.Offset < 0 || (s.Offset == 0 && s.Method != zip.Store) || blocked(s.Key) || s.Length < 0 || s.Length > 32<<10 ||
			(s.Method != zip.Store && s.Method != zip.Deflate) || s.Method == zip.Store && row.Size != s.Length {
			return nil
		}
	}
	index := make(map[string]uint32, len(rows))
	for i := range rows {
		index[rows[i].Path] = uint32(i)
	}
	sortForZIP(rows)
	return func(w io.Writer) error {
		dst := bufio.NewWriterSize(w, 32<<10)
		var batch packBatch
		var h [10]byte
		for pending := rows; len(pending) > 0; {
			first := selectionSegment(pending[0])
			count, end := 1, first.Offset
			if first.Length > 0 {
				count, end = packWindow(first, pending[1:])
			}
			group := pending[:count]
			emit := func(data []byte) error {
				for len(group) > 0 {
					if err := x.ctx.Err(); err != nil {
						return err
					}
					row := group[0]
					s := selectionSegment(row)
					start := s.Offset - first.Offset
					if start+s.Length > int64(len(data)) {
						break
					}
					binary.LittleEndian.PutUint32(h[:], index[row.Path])
					binary.LittleEndian.PutUint32(h[4:], uint32(s.Length))
					binary.LittleEndian.PutUint16(h[8:], s.Method)
					if _, err := dst.Write(h[:]); err != nil {
						return err
					}
					if _, err := dst.Write(data[start : start+s.Length]); err != nil {
						return err
					}
					group = group[1:]
				}
				return nil
			}
			data, err := batch.take(x, pending, count, end, false)
			if err != nil {
				return err
			}
			if data != nil {
				err = emit(data)
			} else {
				err = x.streamSelection(first.Key, first.Offset, end-first.Offset, emit)
			}
			if err != nil {
				return err
			}
			pending = pending[count:]
		}
		return dst.Flush()
	}
}

// A newly created empty file has no object. Its frame has the same
// representation as a zero-byte stored ZIP member.
func selectionSegment(row Entry) Segment {
	if len(row.Data) == 0 {
		return Segment{}
	}
	return row.Data[0]
}

// Read directly into the final cache allocation. Never keep a short
// range, and include the provider's final read error in the result.
func (x *Tx) readSelection(key string, start, size int64, progress chan<- []byte) ([]byte, error) {
	if size < 0 || size > 8<<20 {
		return nil, Bad
	}
	data, err := x.cachedRange(key, start, size, func() (data []byte, err error) {
		r, _, err := x.DB.Get(x.ctx, x.Key(key), start, size)
		if err != nil {
			return nil, err
		}
		defer func() { err = finishRead(r, err) }()
		buf := make([]byte, size+1)
		n := 0
		for {
			got, err := r.Read(buf[n:])
			if x.ctx.Err() != nil {
				return nil, x.ctx.Err()
			}
			n += got
			if int64(n) > size {
				return nil, Bad
			}
			if err != nil {
				if err != io.EOF {
					return nil, err
				}
				if int64(n) != size {
					return nil, io.ErrUnexpectedEOF
				}
				return buf[:n], nil
			}
			if int64(n) < size {
				select {
				case progress <- buf[:n:n]:
				default:
				}
			}
		}
	})
	// Other readers can populate the shared cache. Check hits too.
	if err == nil && int64(len(data)) != size {
		return nil, io.ErrUnexpectedEOF
	}
	return data, err
}

// A slow client must not block other users of the same range. Let the
// cache owner finish the read independently. Each progress report exposes
// only an immutable prefix. Skipped reports cost no extra reads.
func (x *Tx) streamSelection(key string, start, size int64, emit func([]byte) error) error {
	if size == 0 {
		return emit(nil)
	}
	var data []byte
	var err error
	if size <= 32<<10 {
		data, err = x.readSelection(key, start, size, nil)
	} else {
		reader := *x
		ctx, cancel := context.WithCancel(x.ctx)
		defer cancel()
		reader.ctx = ctx
		progress := make(chan []byte, 1)
		go func() {
			defer close(progress)
			data, err = reader.readSelection(key, start, size, progress)
		}()
		var sendErr error
		for prefix := range progress {
			if sendErr == nil {
				if sendErr = emit(prefix); sendErr != nil {
					cancel()
				}
			}
		}
		if sendErr != nil {
			return sendErr
		}
	}
	if err != nil {
		return err
	}
	return emit(data)
}
