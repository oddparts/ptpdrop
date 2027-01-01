package mtp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Object-property form codes.
const (
	FormNone              uint8 = 0x00
	FormRange             uint8 = 0x01
	FormEnumeration       uint8 = 0x02
	FormDateTime          uint8 = 0x03
	FormFixedLengthArray  uint8 = 0x04
	FormRegularExpression uint8 = 0x05
	FormByteArray         uint8 = 0x06
	FormLongString        uint8 = 0xFF
)

// NumberRange holds the three typed values of a range form.
type NumberRange struct {
	MinValue ptp.Value
	MaxValue ptp.Value
	StepSize ptp.Value
}

// ObjPropDesc is one MTP object-property description, without a current value.
type ObjPropDesc struct {
	PropertyCode uint16
	DataType     ptp.DataType
	GetSet       uint8
	DefaultValue ptp.Value
	GroupCode    uint32
	FormFlag     uint8
	Range        *NumberRange
	Enum         []ptp.Value
	FormString   string
	ArrayLength  uint16
	RawForm      []byte
}

// Settable reports whether this description permits setting the property.
func (d *ObjPropDesc) Settable() bool { return d != nil && d.GetSet == 1 }

// Allows checks the datatype and any decoded enumeration or range limits.
func (d *ObjPropDesc) Allows(v ptp.Value) bool {
	if d == nil || v.Type != d.DataType {
		return false
	}
	if d.FormFlag == FormEnumeration {
		encoded, err := ptp.MarshalPropValue(v)
		if err != nil {
			return false
		}
		for _, candidate := range d.Enum {
			b, err := ptp.MarshalPropValue(candidate)
			if err == nil && bytes.Equal(encoded, b) {
				return true
			}
		}
		return false
	}
	if d.FormFlag == FormRange && d.Range != nil {
		r := d.Range
		if v.Type >= ptp.DataTypeINT8 && v.Type <= ptp.DataTypeINT64 && v.Type%2 == 1 {
			return v.Int >= r.MinValue.Int && v.Int <= r.MaxValue.Int
		}
		if v.Type >= ptp.DataTypeUINT8 && v.Type <= ptp.DataTypeUINT64 && v.Type%2 == 0 {
			return v.Uint >= r.MinValue.Uint && v.Uint <= r.MaxValue.Uint
		}
	}
	return true
}

func valueSize(dt ptp.DataType, data []byte) (int, error) {
	if dt == ptp.DataTypeSTR {
		if len(data) < 1 || len(data)-1 < int(data[0])*2 {
			return 0, fmt.Errorf("%w: truncated string", ptp.ErrMalformedDataset)
		}
		return 1 + int(data[0])*2, nil
	}
	base := dt
	array := dt >= ptp.DataTypeAINT8 && dt <= ptp.DataTypeAUINT128
	if array {
		base -= 0x4000
	}
	width := 0
	switch base {
	case ptp.DataTypeINT8, ptp.DataTypeUINT8:
		width = 1
	case ptp.DataTypeINT16, ptp.DataTypeUINT16:
		width = 2
	case ptp.DataTypeINT32, ptp.DataTypeUINT32:
		width = 4
	case ptp.DataTypeINT64, ptp.DataTypeUINT64:
		width = 8
	case ptp.DataTypeINT128, ptp.DataTypeUINT128:
		width = 16
	default:
		return 0, fmt.Errorf("%w: unsupported datatype %s", ptp.ErrMalformedDataset, dt)
	}
	if array {
		if len(data) < 4 {
			return 0, fmt.Errorf("%w: truncated array count", ptp.ErrMalformedDataset)
		}
		count := binary.LittleEndian.Uint32(data)
		if uint64(count) > uint64((len(data)-4)/width) {
			return 0, fmt.Errorf("%w: truncated array", ptp.ErrMalformedDataset)
		}
		return 4 + int(count)*width, nil
	}
	if len(data) < width {
		return 0, fmt.Errorf("%w: truncated scalar", ptp.ErrMalformedDataset)
	}
	return width, nil
}

func readValue(dt ptp.DataType, data []byte, off *int) (ptp.Value, error) {
	n, err := valueSize(dt, data[*off:])
	if err != nil {
		return ptp.Value{}, err
	}
	v, err := ptp.UnmarshalPropValue(dt, data[*off:*off+n])
	if err != nil {
		return ptp.Value{}, fmt.Errorf("mtp: object property value: %w", err)
	}
	*off += n
	return v, nil
}

// ParseObjPropDesc parses one complete description; known forms reject trailing bytes.
// Unknown forms preserve their entire remaining payload in RawForm.
func ParseObjPropDesc(data []byte) (*ObjPropDesc, error) {
	if len(data) < 5 {
		return nil, fmt.Errorf("%w: short object property header", ptp.ErrMalformedDataset)
	}
	d := &ObjPropDesc{PropertyCode: binary.LittleEndian.Uint16(data), DataType: ptp.DataType(binary.LittleEndian.Uint16(data[2:])), GetSet: data[4]}
	off := 5
	var err error
	d.DefaultValue, err = readValue(d.DataType, data, &off)
	if err != nil {
		return nil, err
	}
	if len(data)-off < 5 {
		return nil, fmt.Errorf("%w: short object property group or form", ptp.ErrMalformedDataset)
	}
	d.GroupCode = binary.LittleEndian.Uint32(data[off:])
	off += 4
	d.FormFlag = data[off]
	off++
	switch d.FormFlag {
	case FormNone, FormLongString:
	case FormRange:
		d.Range = &NumberRange{}
		for _, dst := range []*ptp.Value{&d.Range.MinValue, &d.Range.MaxValue, &d.Range.StepSize} {
			*dst, err = readValue(d.DataType, data, &off)
			if err != nil {
				return nil, err
			}
		}
	case FormEnumeration:
		if len(data)-off < 2 {
			return nil, fmt.Errorf("%w: short enumeration count", ptp.ErrMalformedDataset)
		}
		count := int(binary.LittleEndian.Uint16(data[off:]))
		off += 2
		minWidth := 1
		if d.DataType >= ptp.DataTypeAINT8 && d.DataType <= ptp.DataTypeAUINT128 {
			minWidth = 4
		}
		if count > (len(data)-off)/minWidth {
			return nil, fmt.Errorf("%w: short enumeration", ptp.ErrMalformedDataset)
		}
		d.Enum = make([]ptp.Value, 0, count)
		for range count {
			v, err := readValue(d.DataType, data, &off)
			if err != nil {
				return nil, err
			}
			d.Enum = append(d.Enum, v)
		}
	case FormDateTime, FormRegularExpression:
		v, err := readValue(ptp.DataTypeSTR, data, &off)
		if err != nil {
			return nil, err
		}
		d.FormString = v.Str
	case FormFixedLengthArray, FormByteArray:
		if len(data)-off < 2 {
			return nil, fmt.Errorf("%w: short array length", ptp.ErrMalformedDataset)
		}
		d.ArrayLength = binary.LittleEndian.Uint16(data[off:])
		off += 2
	default:
		d.RawForm = bytes.Clone(data[off:])
		off = len(data)
	}
	if off != len(data) {
		return nil, fmt.Errorf("%w: trailing object property bytes", ptp.ErrMalformedDataset)
	}
	return d, nil
}

// MarshalObjPropDesc encodes one complete description, preserving unknown forms.
func MarshalObjPropDesc(d *ObjPropDesc) ([]byte, error) {
	if d == nil || d.DefaultValue.Type != d.DataType {
		return nil, fmt.Errorf("%w: missing description or default datatype mismatch", ptp.ErrMalformedDataset)
	}
	def, err := ptp.MarshalPropValue(d.DefaultValue)
	if err != nil {
		return nil, fmt.Errorf("mtp: default: %w", err)
	}
	out := make([]byte, 5, 10+len(def))
	binary.LittleEndian.PutUint16(out, d.PropertyCode)
	binary.LittleEndian.PutUint16(out[2:], uint16(d.DataType))
	out[4] = d.GetSet
	out = append(out, def...)
	out = binary.LittleEndian.AppendUint32(out, d.GroupCode)
	out = append(out, d.FormFlag)
	appendValue := func(v ptp.Value) error {
		if v.Type != d.DataType {
			return fmt.Errorf("%w: form datatype mismatch", ptp.ErrMalformedDataset)
		}
		b, err := ptp.MarshalPropValue(v)
		if err != nil {
			return fmt.Errorf("mtp: form value: %w", err)
		}
		out = append(out, b...)
		return nil
	}
	switch d.FormFlag {
	case FormNone, FormLongString:
	case FormRange:
		if d.Range == nil {
			return nil, fmt.Errorf("%w: missing range", ptp.ErrMalformedDataset)
		}
		for _, v := range []ptp.Value{d.Range.MinValue, d.Range.MaxValue, d.Range.StepSize} {
			if err := appendValue(v); err != nil {
				return nil, err
			}
		}
	case FormEnumeration:
		if len(d.Enum) > math.MaxUint16 {
			return nil, fmt.Errorf("%w: enumeration too large", ptp.ErrMalformedDataset)
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(len(d.Enum)))
		for _, v := range d.Enum {
			if err := appendValue(v); err != nil {
				return nil, err
			}
		}
	case FormDateTime, FormRegularExpression:
		b, err := ptp.MarshalPropValue(ptp.StrValue(d.FormString))
		if err != nil {
			return nil, fmt.Errorf("mtp: form string: %w", err)
		}
		out = append(out, b...)
	case FormFixedLengthArray, FormByteArray:
		out = binary.LittleEndian.AppendUint16(out, d.ArrayLength)
	default:
		out = append(out, d.RawForm...)
	}
	return out, nil
}
