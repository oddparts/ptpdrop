package ptp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
)

// Transporter executes one PTP operation and streams inbound data to dst.
type Transporter interface {
	Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error)
}

type clientConfig struct {
	infoRetries int
	infoDelay   time.Duration
	logger      *slog.Logger
}

// ClientOption configures a Client.
type ClientOption func(*clientConfig)

// WithObjectInfoRetries sets how many times GeneralError is retried on fresh ObjectInfo reads.
func WithObjectInfoRetries(n int, delay time.Duration) ClientOption {
	return func(c *clientConfig) {
		if n >= 0 {
			c.infoRetries = n
		}
		if delay >= 0 {
			c.infoDelay = delay
		}
	}
}

// WithLogger sets the structured logger for PTP operations.
func WithLogger(l *slog.Logger) ClientOption {
	return func(c *clientConfig) {
		if l != nil {
			c.logger = l
		}
	}
}

// Client performs PTP operations over a Transporter.
type Client struct {
	t   Transporter
	cfg clientConfig
}

// NewClient wraps a transport with standard PTP dataset operations.
func NewClient(t Transporter, opts ...ClientOption) *Client {
	cfg := clientConfig{
		infoRetries: 3,
		infoDelay:   250 * time.Millisecond,
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	for _, o := range opts {
		o(&cfg)
	}
	return &Client{t: t, cfg: cfg}
}

func (c *Client) getData(ctx context.Context, op uint16, params []uint32) ([]byte, error) {
	var buf bytes.Buffer
	if _, err := c.t.Exec(ctx, op, params, nil, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Execute invokes an arbitrary vendor or standard opcode and returns data and response params.
func (c *Client) Execute(ctx context.Context, op uint16, params []uint32, dataOut []byte) ([]byte, []uint32, error) {
	var buf bytes.Buffer
	rparams, err := c.t.Exec(ctx, op, params, dataOut, &buf)
	return buf.Bytes(), rparams, err
}

// GetDeviceInfo fetches the responder DeviceInfo dataset.
func (c *Client) GetDeviceInfo(ctx context.Context) (*DeviceInfo, error) {
	data, err := c.getData(ctx, OpGetDeviceInfo, nil)
	if err != nil {
		return nil, err
	}
	return ParseDeviceInfo(data)
}

// OpenSession opens a PTP session, retrying once with session ID 1 if rejected.
func (c *Client) OpenSession(ctx context.Context, sessionID uint32) error {
	if sessionID == 0 {
		sessionID = 1
	}
	_, err := c.t.Exec(ctx, OpOpenSession, []uint32{sessionID}, nil, io.Discard)
	if err == nil {
		return nil
	}
	var re *ptpip.ResponseError
	if sessionID != 1 && errors.As(err, &re) {
		c.cfg.logger.Debug("OpenSession rejected session ID; retrying with 1", "session_id", sessionID, "code", re.Code)
		_, err2 := c.t.Exec(ctx, OpOpenSession, []uint32{1}, nil, io.Discard)
		return err2
	}
	return err
}

// CloseSession closes the current PTP session on the transport.
func (c *Client) CloseSession(ctx context.Context) error {
	_, err := c.t.Exec(ctx, OpCloseSession, nil, nil, io.Discard)
	return err
}

// GetStorageIDs lists storage IDs reported by the camera.
// GetStorageInfo reads and parses StorageInfo for one storage ID.
func (c *Client) GetStorageInfo(ctx context.Context, storageID uint32) (*StorageInfo, error) {
	data, err := c.getData(ctx, OpGetStorageInfo, []uint32{storageID})
	if err != nil {
		return nil, err
	}
	return ParseStorageInfo(data)
}

// GetNumObjects returns the number of objects on storageID reported by the camera.
func (c *Client) GetNumObjects(ctx context.Context, storageID uint32) (uint32, error) {
	var buf bytes.Buffer
	rparams, err := c.t.Exec(ctx, OpGetNumObjects, []uint32{storageID}, nil, &buf)
	if err != nil {
		return 0, err
	}
	if len(rparams) < 1 {
		return 0, fmt.Errorf("%w: GetNumObjects response missing parameter", ErrMalformedDataset)
	}
	return rparams[0], nil
}

func (c *Client) GetStorageIDs(ctx context.Context) ([]uint32, error) {
	data, err := c.getData(ctx, OpGetStorageIDs, nil)
	if err != nil {
		return nil, err
	}
	return ParseStorageIDs(data)
}

// GetObjectHandles fetches handles for storage, format and parent handle (0 = all/root).
func (c *Client) GetObjectHandles(ctx context.Context, storageID, format, parent uint32) ([]uint32, error) {
	data, err := c.getData(ctx, OpGetObjectHandles, []uint32{storageID, format, parent})
	if err != nil {
		return nil, err
	}
	ids, used, err := decodeU32List(data)
	if err != nil {
		return nil, err
	}
	if used != len(data) {
		return nil, fmt.Errorf("%w: trailing bytes in object handle list", ErrMalformedDataset)
	}
	return ids, nil
}

// AllObjectHandles returns all handles for the first standard root query of storageID.
func (c *Client) AllObjectHandles(ctx context.Context, storageID uint32) ([]uint32, error) {
	return c.GetObjectHandles(ctx, storageID, 0, 0)
}

// GetTransferList fetches the camera-side MTP transfer list (opcode 0x9408).
func (c *Client) GetTransferList(ctx context.Context) ([]uint32, error) {
	data, err := c.getData(ctx, OpGetTransferList, nil)
	if err != nil {
		return nil, err
	}
	ids, used, err := decodeU32List(data)
	if err != nil {
		return nil, err
	}
	if used != len(data) {
		return nil, fmt.Errorf("%w: trailing bytes in transfer list", ErrMalformedDataset)
	}
	return ids, nil
}

// GetObjectInfo fetches ObjectInfo, retrying transient GeneralError responses for new files.
func (c *Client) GetObjectInfo(ctx context.Context, handle uint32) (*ObjectInfo, error) {
	var lastErr error
	for attempt := 0; attempt <= c.cfg.infoRetries; attempt++ {
		data, err := c.getData(ctx, OpGetObjectInfo, []uint32{handle})
		if err == nil {
			return ParseObjectInfo(data)
		}
		lastErr = err
		if !ptpip.IsResponseCode(err, RespGeneralError) || attempt == c.cfg.infoRetries {
			break
		}
		timer := time.NewTimer(c.cfg.infoDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("GetObjectInfo canceled: %w", ctx.Err())
		case <-timer.C:
		}
	}
	return nil, lastErr
}

type countWriter struct {
	w io.Writer
	n int64
}

func (w *countWriter) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	w.n += int64(n)
	return n, err
}

// GetPartialObject reads up to size bytes starting at offset, returning bytes written to dst.
func (c *Client) GetPartialObject(ctx context.Context, handle uint32, offset, size uint32, dst io.Writer) (int64, error) {
	cw := &countWriter{w: dst}
	_, err := c.t.Exec(ctx, OpGetPartialObject, []uint32{handle, offset, size}, nil, cw)
	return cw.n, err
}

// GetObject streams the complete object to dst, returning total bytes written.
func (c *Client) GetObject(ctx context.Context, handle uint32, dst io.Writer) (int64, error) {
	cw := &countWriter{w: dst}
	_, err := c.t.Exec(ctx, OpGetObject, []uint32{handle}, nil, cw)
	return cw.n, err
}
