package ptp

import (
	"bytes"
	"context"
	"fmt"
	"io"
)

// GetPartialObjectInfo returns bytes written to dst and the response's first parameter
// (transferred byte count, zero if absent). Short final data phases are valid.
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

// GetNumObjectsFiltered counts objects matching format and parent (0 disables each filter).
// The count is returned in response parameter one with all three request params sent.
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

// ThumbBytes returns the thumbnail bytes. RespNoThumbnailPresent is returned as a
// ResponseError via wrapping so errors.Is / IsResponseCode still match.
func (c *Client) ThumbBytes(ctx context.Context, handle uint32) ([]byte, error) {
	var buf bytes.Buffer
	if _, err := c.GetThumb(ctx, handle, &buf); err != nil {
		return nil, fmt.Errorf("GetThumb: %w", err)
	}
	return buf.Bytes(), nil
}
