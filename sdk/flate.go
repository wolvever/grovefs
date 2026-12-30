package packfs

import (
	"archive/zip"

	"github.com/wolvever/packfs/internal/codec"
)

func RegisterFastFlate(z *zip.Reader) { codec.RegisterFastFlate(z) }
