package mtp

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// GetObjectPropList filter values.
const (
	AllObjects    uint32 = 0xFFFFFFFF // AllObjects selects every object; handle 0 selects the root.
	AllFormats    uint32 = 0          // AllFormats selects every object format.
	AllProperties uint32 = 0xFFFFFFFF // AllProperties selects every property; property 0 is not a wildcard.
	DepthThis     uint32 = 0          // DepthThis selects only the specified object.
	DepthChildren uint32 = 1          // DepthChildren selects immediate children.
)

// PropListFilter supplies the five GetObjectPropList parameters without rewriting them.
type PropListFilter struct {
	Handle    uint32 // Handle selects an object, the root, or AllObjects.
	Format    uint32 // Format selects an object format or AllFormats.
	Property  uint32 // Property selects a property code or AllProperties.
	GroupCode uint32 // GroupCode selects a group; zero disables group filtering.
	Depth     uint32 // Depth selects the traversal level; support beyond 0 and 1 varies by responder.
}

// NewPropListFilter selects all properties of one handle at DepthThis.
func NewPropListFilter(handle uint32) PropListFilter {
	return PropListFilter{Handle: handle, Format: AllFormats, Property: AllProperties, GroupCode: 0, Depth: DepthThis}
}

// ObjectProp is a typed value for one object property.
type ObjectProp struct {
	Handle   uint32       // Handle identifies the object.
	PropCode uint16       // PropCode identifies the property.
	DataType ptp.DataType // DataType identifies the wire value type.
	Value    ptp.Value    // Value holds the decoded property value.
}

// ParseObjectPropList decodes a counted list of packed object properties.
// A zero count returns a non-nil empty slice; extra bytes are rejected.
func ParseObjectPropList(data []byte) ([]ObjectProp, error) {
	if len(data) < 4 {
		return nil, fmt.Errorf("%w: short object property list count", ptp.ErrMalformedDataset)
	}
	count := binary.LittleEndian.Uint32(data)
	if uint64(count) > uint64((len(data)-4)/9) {
		return nil, fmt.Errorf("%w: short object property list", ptp.ErrMalformedDataset)
	}
	out := make([]ObjectProp, 0, int(count))
	off := 4
	for i := uint32(0); i < count; i++ {
		if len(data)-off < 8 {
			return nil, fmt.Errorf("%w: short object property list entry %d", ptp.ErrMalformedDataset, i)
		}
		prop := ObjectProp{
			Handle:   binary.LittleEndian.Uint32(data[off:]),
			PropCode: binary.LittleEndian.Uint16(data[off+4:]),
			DataType: ptp.DataType(binary.LittleEndian.Uint16(data[off+6:])),
		}
		off += 8
		var err error
		prop.Value, err = readValue(prop.DataType, data, &off)
		if err != nil {
			return nil, fmt.Errorf("mtp: object property list entry %d: %w", i, err)
		}
		out = append(out, prop)
	}
	if off != len(data) {
		return nil, fmt.Errorf("%w: trailing object property list bytes", ptp.ErrMalformedDataset)
	}
	return out, nil
}

// MarshalObjectPropList encodes a counted list of packed object properties.
func MarshalObjectPropList(props []ObjectProp) ([]byte, error) {
	if uint64(len(props)) > math.MaxUint32 {
		return nil, fmt.Errorf("%w: too many object properties", ptp.ErrMalformedDataset)
	}
	out := binary.LittleEndian.AppendUint32(nil, uint32(len(props)))
	for i, prop := range props {
		if prop.Value.Type != prop.DataType {
			return nil, fmt.Errorf("%w: object property list entry %d type mismatch", ptp.ErrMalformedDataset, i)
		}
		value, err := ptp.MarshalPropValue(prop.Value)
		if err != nil {
			return nil, fmt.Errorf("mtp: object property list entry %d: %w", i, err)
		}
		out = binary.LittleEndian.AppendUint32(out, prop.Handle)
		out = binary.LittleEndian.AppendUint16(out, prop.PropCode)
		out = binary.LittleEndian.AppendUint16(out, uint16(prop.DataType))
		out = append(out, value...)
	}
	return out, nil
}

// GetObjectPropList reads matching object properties using the filter verbatim.
func (c *Client) GetObjectPropList(ctx context.Context, filter PropListFilter) ([]ObjectProp, error) {
	data, err := c.get(ctx, OpGetObjPropList, filter.Handle, filter.Format, filter.Property, filter.GroupCode, filter.Depth)
	if err != nil {
		return nil, err
	}
	props, err := ParseObjectPropList(data)
	if err != nil {
		return nil, fmt.Errorf("mtp: GetObjectPropList: %w", err)
	}
	return props, nil
}
