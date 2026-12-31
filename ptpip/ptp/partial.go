package ptp

import (
	"bytes"
	"context"
	"fmt"
	"io"
)

// GetPartialObjectInfo returns both the bytes written and the responder's first
// response parameter (the number of bytes transferred). A short final read is valid.
// Missing response parameters yield zero without discarding successfully read data.
func (c *Client) GetPartialObjectInfo(ctx context.Context, handle uint32, offset, size uint32, dst io.Writer) (n int64, rparam uint32, err error) {
	cw := &countWriter{w: dst}
	rparams, err := c.t.Exec(ctx, OpGetPartialObject, []uint32{handle, offset, size}, nil, cw)
	if len(rparams) > 0 {
		rparam = rparams[0]
	}
	if err != nil {
		return cw.n, rparam, fmt.Errorf("GetPartialObject: %w", err)
	}
	return cw.n, rparam, nil
}

// GetNumObjectsFiltered counts objects on storageID matching format and parent.
// Format 0 and parent 0 disable their filters. PIMA returns the count in response
// parameter one, not in a data phase; all three positional request parameters are sent.
func (c *Client) GetNumObjectsFiltered(ctx context.Context, storageID, format, parent uint32) (uint32, error) {
	_, rparams, err := c.Execute(ctx, OpGetNumObjects, []uint32{storageID, format, parent}, nil)
	if err != nil {
		return 0, err
	}
	if len(rparams) == 0 {
		return 0, fmt.Errorf("%w: GetNumObjects response missing parameter", ErrMalformedDataset)
	}
	return rparams[0], nil
}

// RootObjectHandles returns direct root-of-store children (parent 0xFFFFFFFF).
func (c *Client) RootObjectHandles(ctx context.Context, storageID uint32) ([]uint32, error) {
	return c.GetObjectHandles(ctx, storageID, 0, 0xFFFFFFFF)
}

// ChildObjectHandles returns direct children of parentHandle, an association handle.
func (c *Client) ChildObjectHandles(ctx context.Context, storageID, parentHandle uint32) ([]uint32, error) {
	return c.GetObjectHandles(ctx, storageID, 0, parentHandle)
}

// ThumbBytes returns a thumbnail; RespNoThumbnailPresent is passed through as a
// ResponseError so callers can distinguish missing thumbnails from other failures.
func (c *Client) ThumbBytes(ctx context.Context, handle uint32) ([]byte, error) {
	var buf bytes.Buffer
	if _, err := c.GetThumb(ctx, handle, &buf); err != nil {
		return nil, fmt.Errorf("GetThumb: %w", err)
	}
	return buf.Bytes(), nil
}
