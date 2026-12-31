package ptp

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// StreamTransporter transmits a sized data phase without buffering the object.
type StreamTransporter interface {
	Transporter
	ExecReader(context.Context, uint16, []uint32, io.Reader, uint64) ([]uint32, error)
}

// ErrStreamingUnsupported means the transport cannot stream an upload above the safe buffer limit.
var ErrStreamingUnsupported = errors.New("ptp: large upload requires StreamTransporter")

// MaxBufferedUploadBytes bounds the fallback for transports without ExecReader.
const MaxBufferedUploadBytes uint64 = 64 << 20

// SendObjectFromReader sends exactly size bytes, streaming if supported by the transport.
func (c *Client) SendObjectFromReader(ctx context.Context, r io.Reader, size uint64) error {
	if stream, ok := c.t.(StreamTransporter); ok {
		_, err := stream.ExecReader(ctx, OpSendObject, nil, r, size)
		return err
	}
	if size > MaxBufferedUploadBytes {
		return ErrStreamingUnsupported
	}
	buf := make([]byte, int(size))
	if _, err := io.ReadFull(r, buf); err != nil {
		return fmt.Errorf("read upload data: %w", err)
	}
	return c.SendObject(ctx, buf)
}

// UploadResult identifies the responder-assigned object destination.
type UploadResult struct {
	StorageID uint32
	Parent    uint32
	Handle    uint32
	BytesSent uint64
}

// UploadObject sends metadata then its sized payload; the metadata input is not mutated.
func UploadObject(ctx context.Context, c *Client, info *ObjectInfo, data io.Reader, size uint64, storageID, parent uint32) (*UploadResult, error) {
	if info == nil {
		return nil, fmt.Errorf("upload: %w", ErrMalformedDataset)
	}
	if _, ok := c.t.(StreamTransporter); !ok && size > MaxBufferedUploadBytes {
		return nil, ErrStreamingUnsupported
	}
	copyInfo := *info
	copyInfo.Size = size
	copyInfo.StorageID = storageID
	copyInfo.Parent = parent
	id, p, h, err := c.SendObjectInfo(ctx, &copyInfo, storageID, parent)
	if err != nil {
		return nil, fmt.Errorf("send object info: %w", err)
	}
	if err := c.SendObjectFromReader(ctx, data, size); err != nil {
		return nil, fmt.Errorf("send object handle %d: %w", h, err)
	}
	return &UploadResult{StorageID: id, Parent: p, Handle: h, BytesSent: size}, nil
}
