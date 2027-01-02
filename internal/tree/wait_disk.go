package tree

import (
	"context"

	"github.com/wolvever/packfs/internal/store"
)

// Only the file lock wait uses the ticket deadline. A head write started
// before expiry must retain the caller's context through publication.
func (x *Tx) beginHeadUpdate(disk store.Disk) (*store.HeadUpdate, error) {
	ctx := x.ctx
	if !x.expires.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadlineCause(ctx, x.expires, Bad)
		defer cancel()
	}
	update, err := disk.BeginHeadUpdate(ctx, x.Key("head"), x.tag)
	if err == context.DeadlineExceeded && context.Cause(ctx) == Bad {
		return nil, Bad
	}
	return update, err
}
