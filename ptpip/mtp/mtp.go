package mtp

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Client wraps a PTP client for MTP object-property operations.
type Client struct{ cli *ptp.Client }

// New constructs an MTP wrapper; methods return an error for a nil PTP client.
func New(cli *ptp.Client) *Client { return &Client{cli: cli} }

// PTP returns the underlying PTP client, or nil for a nil wrapper.
func (c *Client) PTP() *ptp.Client {
	if c == nil {
		return nil
	}
	return c.cli
}

// Execute passes an operation through to PTP, including response parameters.
func (c *Client) Execute(ctx context.Context, op uint16, params []uint32, data []byte) ([]byte, []uint32, error) {
	if c.PTP() == nil {
		return nil, nil, errors.New("mtp: nil ptp client")
	}
	in, responseParams, err := c.cli.Execute(ctx, op, params, data)
	return bytes.Clone(in), append([]uint32(nil), responseParams...), err
}

func (c *Client) get(ctx context.Context, op uint16, params ...uint32) ([]byte, error) {
	data, _, err := c.Execute(ctx, op, params, nil)
	if err != nil {
		return nil, fmt.Errorf("mtp: operation 0x%04x: %w", op, err)
	}
	return data, nil
}

func decodeList(data []byte, width int) ([]uint32, error) {
	if len(data) < 4 {
		return nil, fmt.Errorf("%w: short list count", ptp.ErrMalformedDataset)
	}
	count := binary.LittleEndian.Uint32(data)
	if uint64(count) > uint64((len(data)-4)/width) || uint64(count)*uint64(width) != uint64(len(data)-4) {
		return nil, fmt.Errorf("%w: invalid list length", ptp.ErrMalformedDataset)
	}
	out := make([]uint32, int(count))
	for i := range out {
		if width == 2 {
			out[i] = uint32(binary.LittleEndian.Uint16(data[4+i*width:]))
		} else {
			out[i] = binary.LittleEndian.Uint32(data[4+i*width:])
		}
	}
	return out, nil
}

// GetObjectPropsSupported reads the u32-counted u16 property codes for a format.
func (c *Client) GetObjectPropsSupported(ctx context.Context, format uint16) ([]uint16, error) {
	data, err := c.get(ctx, OpGetObjectPropsSupported, uint32(format))
	if err != nil {
		return nil, err
	}
	list, err := decodeList(data, 2)
	if err != nil {
		return nil, err
	}
	out := make([]uint16, len(list))
	for i, code := range list {
		out[i] = uint16(code)
	}
	return out, nil
}

// GetObjectPropDesc reads one description; request parameters are (prop, format).
func (c *Client) GetObjectPropDesc(ctx context.Context, prop, format uint16) (*ObjPropDesc, error) {
	data, err := c.get(ctx, OpGetObjectPropDesc, uint32(prop), uint32(format))
	if err != nil {
		return nil, err
	}
	return ParseObjPropDesc(data)
}

// GetObjectPropValueRaw reads the unparsed value for an object property.
func (c *Client) GetObjectPropValueRaw(ctx context.Context, handle uint32, prop uint16) ([]byte, error) {
	data, err := c.get(ctx, OpGetObjectPropValue, handle, uint32(prop))
	return bytes.Clone(data), err
}

// GetObjectPropValue reads a value with the supplied PTP datatype.
func (c *Client) GetObjectPropValue(ctx context.Context, handle uint32, prop uint16, dt ptp.DataType) (ptp.Value, error) {
	data, err := c.GetObjectPropValueRaw(ctx, handle, prop)
	if err != nil {
		return ptp.Value{}, err
	}
	return ptp.UnmarshalPropValue(dt, data)
}

// GetObjectReferences reads the u32-counted references of one object.
func (c *Client) GetObjectReferences(ctx context.Context, handle uint32) ([]uint32, error) {
	data, err := c.get(ctx, OpGetObjectReferences, handle)
	if err != nil {
		return nil, err
	}
	return decodeList(data, 4)
}

// SetObjectPropValue is state-changing; it writes one typed object property.
func (c *Client) SetObjectPropValue(ctx context.Context, handle uint32, prop uint16, value ptp.Value) error {
	data, err := ptp.MarshalPropValue(value)
	if err != nil {
		return fmt.Errorf("mtp: SetObjectPropValue: %w", err)
	}
	_, _, err = c.Execute(ctx, OpSetObjectPropValue, []uint32{handle, uint32(prop)}, data)
	if err != nil {
		return fmt.Errorf("mtp: SetObjectPropValue: %w", err)
	}
	return nil
}

// SetObjectReferences is state-changing; it replaces an object's references.
func (c *Client) SetObjectReferences(ctx context.Context, handle uint32, refs []uint32) error {
	if uint64(len(refs)) > math.MaxUint32 || uint64(len(refs)) > uint64((math.MaxInt-4)/4) {
		return fmt.Errorf("%w: too many references", ptp.ErrMalformedDataset)
	}
	data := make([]byte, 4, 4+4*len(refs))
	binary.LittleEndian.PutUint32(data, uint32(len(refs)))
	for _, ref := range refs {
		data = binary.LittleEndian.AppendUint32(data, ref)
	}
	_, _, err := c.Execute(ctx, OpSetObjectReferences, []uint32{handle}, data)
	if err != nil {
		return fmt.Errorf("mtp: SetObjectReferences: %w", err)
	}
	return nil
}
