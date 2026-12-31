package ptp

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log/slog"
	"time"
	"unicode/utf16"

	"oddparts.dev/ptpdrop/ptpip"
)

// Transporter executes one PTP operation and streams inbound data to dst.
type Transporter interface {
	Exec(ctx context.Context, op uint16, params []uint32, dataOut []byte, dst io.Writer) ([]uint32, error)
}

// TransactionTracker is optionally implemented by Transporter implementations that
// expose the transaction ID used for the most recent Exec call.
type TransactionTracker interface {
	LastTransactionID() uint32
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

// OpenSession opens a PTP session with the caller's session ID (including zero).
// Only InvalidParameter for an ID other than 1 triggers a single legacy retry with ID 1.
// SessionAlreadyOpen is returned to the caller; closing another client's session is not automatic.
func (c *Client) OpenSession(ctx context.Context, sessionID uint32) error {
	_, err := c.t.Exec(ctx, OpOpenSession, []uint32{sessionID}, nil, io.Discard)
	if sessionID != 1 && ptpip.IsResponseCode(err, RespInvalidParameter) {
		c.cfg.logger.Debug("OpenSession rejected session ID; retrying with 1", "session_id", sessionID)
		_, err = c.t.Exec(ctx, OpOpenSession, []uint32{1}, nil, io.Discard)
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

// GetNumObjects returns the number of objects on storageID without format or parent filtering.
func (c *Client) GetNumObjects(ctx context.Context, storageID uint32) (uint32, error) {
	var buf bytes.Buffer
	rparams, err := c.t.Exec(ctx, OpGetNumObjects, []uint32{storageID, 0, 0}, nil, &buf)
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

// GetObjectHandles fetches handles for storage, format and parent. Format 0 selects
// all formats; parent 0 selects all handles, 0xFFFFFFFF selects root-of-store
// children only, and an association handle selects that association's direct children.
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

// AllObjectHandles returns all handles on storageID, including descendants (parent 0).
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
// A short data phase at the end of an object is normal; the response parameter reporting
// bytes transferred is available via GetPartialObjectInfo. Offset and size are uint32
// wire fields, so offsets of 2^32 or greater cannot be requested by this operation.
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

// DeleteObject deletes handle from the responder (PIMA 15740:2000 Clause 10.4.11).
// Pass handle 0xFFFFFFFF to delete all objects; format is an optional ObjectFormatCode
// filter used only with handle 0xFFFFFFFF (0 means unused, 0xFFFFFFFF means images only).
func (c *Client) DeleteObject(ctx context.Context, handle uint32, format uint32) error {
	_, err := c.t.Exec(ctx, OpDeleteObject, []uint32{handle, format}, nil, io.Discard)
	return err
}

// SendObjectInfo transmits an ObjectInfo dataset to the responder before SendObject
// (PIMA 15740:2000 Clause 10.4.12). Pass storageID 0 and parent 0 to let the responder
// choose the destination. Returns the responder's (StorageID, ParentObject, ObjectHandle).
func (c *Client) SendObjectInfo(ctx context.Context, info *ObjectInfo, storageID, parent uint32) (uint32, uint32, uint32, error) {
	if info == nil {
		return 0, 0, 0, fmt.Errorf("%w: nil ObjectInfo in SendObjectInfo", ErrMalformedDataset)
	}
	rparams, err := c.t.Exec(ctx, OpSendObjectInfo, []uint32{storageID, parent}, MarshalObjectInfo(info), io.Discard)
	if err != nil {
		return 0, 0, 0, err
	}
	if len(rparams) < 3 {
		return 0, 0, 0, fmt.Errorf("%w: SendObjectInfo response has %d params, want 3", ErrMalformedDataset, len(rparams))
	}
	return rparams[0], rparams[1], rparams[2], nil
}

// SendObject uploads data following a successful SendObjectInfo (PIMA 15740:2000 Clause 10.4.13).
func (c *Client) SendObject(ctx context.Context, data []byte) error {
	if data == nil {
		data = []byte{}
	}
	_, err := c.t.Exec(ctx, OpSendObject, nil, data, io.Discard)
	return err
}

// GetThumb streams the thumbnail of handle to dst, returning bytes written (PIMA 15740:2000 Clause 10.4.10).
func (c *Client) GetThumb(ctx context.Context, handle uint32, dst io.Writer) (int64, error) {
	cw := &countWriter{w: dst}
	_, err := c.t.Exec(ctx, OpGetThumb, []uint32{handle}, nil, cw)
	return cw.n, err
}

// InitiateCapture triggers capture of one or more objects (PIMA 15740:2000 Clause 10.4.14).
// storageID 0 lets the responder choose the store; format 0 selects the default capture format.
func (c *Client) InitiateCapture(ctx context.Context, storageID, format uint32) error {
	_, err := c.t.Exec(ctx, OpInitiateCapture, []uint32{storageID, format}, nil, io.Discard)
	return err
}

// ResetDevice resets device state to defaults and closes all open sessions on the device (PIMA 15740:2000 Clause 10.4.16).
func (c *Client) ResetDevice(ctx context.Context) error {
	_, err := c.t.Exec(ctx, OpResetDevice, nil, nil, io.Discard)
	return err
}

// SelfTest runs a device-dependent self-test of type selfTestType (PIMA 15740:2000 Clause 10.4.17, Table 19).
// Use SelfTestDefault (0x0000) for the default device-specific self-test.
func (c *Client) SelfTest(ctx context.Context, selfTestType uint32) error {
	_, err := c.t.Exec(ctx, OpSelfTest, []uint32{selfTestType}, nil, io.Discard)
	return err
}

// PowerDown powers off the camera and closes all open sessions (PIMA 15740:2000 Clause 10.4.19).
// Warning: calling this on a live camera switches the device off.
func (c *Client) PowerDown(ctx context.Context) error {
	_, err := c.t.Exec(ctx, OpPowerDown, nil, nil, io.Discard)
	return err
}

// SetObjectProtection sets the write-protection status of handle (PIMA 15740:2000 Clause 10.4.18,
// ProtectionStatus values in Table 9: ProtectionNone or ProtectionReadOnly).
func (c *Client) SetObjectProtection(ctx context.Context, handle uint32, protection uint16) error {
	_, err := c.t.Exec(ctx, OpSetObjectProtection, []uint32{handle, uint32(protection)}, nil, io.Discard)
	return err
}

// FormatStore formats the store identified by storageID (PIMA 15740:2000 Clause 10.4.15).
// filesystemFormat is a FilesystemType value from Table 12 (0 selects the default format).
func (c *Client) FormatStore(ctx context.Context, storageID uint32, filesystemFormat uint16) error {
	_, err := c.t.Exec(ctx, OpFormatStore, []uint32{storageID, uint32(filesystemFormat)}, nil, io.Discard)
	return err
}

// ResetDevicePropValue resets propCode to its factory default value (PIMA 15740:2000 Clause 10.4.23).
// Pass ResetAllDeviceProps (0xFFFFFFFF) to reset all device properties.
func (c *Client) ResetDevicePropValue(ctx context.Context, propCode uint32) error {
	_, err := c.t.Exec(ctx, OpResetDevicePropValue, []uint32{propCode}, nil, io.Discard)
	return err
}

// TerminateOpenCapture stops an open-ended capture started by InitiateOpenCapture (PIMA 15740:2000
// Clause 10.4.24); transactionID is the TransactionID of that InitiateOpenCapture operation.
// RespCaptureAlreadyTerminated is returned unchanged so callers can handle it explicitly.
func (c *Client) TerminateOpenCapture(ctx context.Context, transactionID uint32) error {
	_, err := c.t.Exec(ctx, OpTerminateOpenCapture, []uint32{transactionID}, nil, io.Discard)
	return err
}

// MoveObject moves handle to storageID under parentHandle without changing its ObjectHandle
// (PIMA 15740:2000 Clause 10.4.25). Pass parentHandle 0 for the root of the store.
func (c *Client) MoveObject(ctx context.Context, handle, storageID, parentHandle uint32) error {
	_, err := c.t.Exec(ctx, OpMoveObject, []uint32{handle, storageID, parentHandle}, nil, io.Discard)
	return err
}

// CopyObject copies handle into storageID under parentHandle and returns the new ObjectHandle
// (PIMA 15740:2000 Clause 10.4.26). Pass parentHandle 0 for the root of the store.
func (c *Client) CopyObject(ctx context.Context, handle, storageID, parentHandle uint32) (uint32, error) {
	rparams, err := c.t.Exec(ctx, OpCopyObject, []uint32{handle, storageID, parentHandle}, nil, io.Discard)
	if err != nil {
		return 0, err
	}
	if len(rparams) < 1 {
		return 0, fmt.Errorf("%w: CopyObject response missing parameter", ErrMalformedDataset)
	}
	return rparams[0], nil
}

// InitiateOpenCapture starts an open-ended capture (PIMA 15740:2000 Clause 10.4.28).
// storageID 0 lets the responder choose the store; format 0 selects the default capture format.
// It returns the wire transaction ID of the InitiateOpenCapture transaction for TerminateOpenCapture,
// and requires c's Transporter to implement TransactionTracker.
func (c *Client) InitiateOpenCapture(ctx context.Context, storageID, format uint32) (uint32, error) {
	tr, ok := c.t.(TransactionTracker)
	if !ok {
		return 0, fmt.Errorf("ptp: InitiateOpenCapture requires transport implementing TransactionTracker to know transaction ID")
	}
	_, err := c.t.Exec(ctx, OpInitiateOpenCapture, []uint32{storageID, format}, nil, io.Discard)
	if err != nil {
		return 0, err
	}
	return tr.LastTransactionID(), nil
}

// GetDevicePropDesc returns the raw DevicePropDesc dataset bytes for propCode
// (PIMA 15740:2000 Clause 10.4.20 and Table 23). Callers decoding non-scalar or range/
// enumeration forms can decode the fields according to the dataset's DataType.
func (c *Client) GetDevicePropDesc(ctx context.Context, propCode uint16) ([]byte, error) {
	return c.getData(ctx, OpGetDevicePropDesc, []uint32{uint32(propCode)})
}

// GetDevicePropValue returns the raw Device Property Value bytes for propCode (PIMA 15740:2000
// Clause 10.4.21). Use GetDevicePropUint32 or GetDevicePropString for typed decoding.
func (c *Client) GetDevicePropValue(ctx context.Context, propCode uint16) ([]byte, error) {
	return c.getData(ctx, OpGetDevicePropValue, []uint32{uint32(propCode)})
}

// SetDevicePropValue sends raw Device Property Value bytes for propCode (PIMA 15740:2000
// Clause 10.4.22). Use SetDevicePropUint32 or SetDevicePropString for typed encoding.
func (c *Client) SetDevicePropValue(ctx context.Context, propCode uint16, value []byte) error {
	if value == nil {
		value = []byte{}
	}
	_, err := c.t.Exec(ctx, OpSetDevicePropValue, []uint32{uint32(propCode)}, value, io.Discard)
	return err
}

// GetDevicePropUint32 reads a UINT32 (Datatype 0x0006, PIMA 15740:2000 Table 3) device property.
func (c *Client) GetDevicePropUint32(ctx context.Context, propCode uint16) (uint32, error) {
	data, err := c.GetDevicePropValue(ctx, propCode)
	if err != nil {
		return 0, err
	}
	if len(data) != 4 {
		return 0, fmt.Errorf("%w: UINT32 property 0x%04x returned %d bytes", ErrMalformedDataset, propCode, len(data))
	}
	return binary.LittleEndian.Uint32(data), nil
}

// SetDevicePropUint32 writes a UINT32 (Datatype 0x0006, PIMA 15740:2000 Table 3) device property.
func (c *Client) SetDevicePropUint32(ctx context.Context, propCode uint16, value uint32) error {
	return c.SetDevicePropValue(ctx, propCode, binary.LittleEndian.AppendUint32(nil, value))
}

// GetDevicePropString reads a STR (Datatype 0xFFFF, PIMA 15740:2000 Table 4) device property.
func (c *Client) GetDevicePropString(ctx context.Context, propCode uint16) (string, error) {
	data, err := c.GetDevicePropValue(ctx, propCode)
	if err != nil {
		return "", err
	}
	s, used, err := decodeCountedUTF16(data)
	if err != nil {
		return "", err
	}
	if used != len(data) {
		return "", fmt.Errorf("%w: %d trailing bytes in string property 0x%04x", ErrMalformedDataset, len(data)-used, propCode)
	}
	return s, nil
}

// SetDevicePropString writes a STR (Datatype 0xFFFF, PIMA 15740:2000 Table 4) device property.
func (c *Client) SetDevicePropString(ctx context.Context, propCode uint16, value string) error {
	if n := len(utf16.Encode([]rune(value))); n > 253 {
		return fmt.Errorf("ptp: device property string too long (%d UTF-16 code units, max 253)", n)
	}
	return c.SetDevicePropValue(ctx, propCode, encodeCountedUTF16(value))
}
