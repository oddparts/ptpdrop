package ptp

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// DataType is a PIMA Table 23 data-type code.
type DataType uint16

const (
	DataTypeINT8     DataType = 0x0001
	DataTypeUINT8    DataType = 0x0002
	DataTypeINT16    DataType = 0x0003
	DataTypeUINT16   DataType = 0x0004
	DataTypeINT32    DataType = 0x0005
	DataTypeUINT32   DataType = 0x0006
	DataTypeINT64    DataType = 0x0007
	DataTypeUINT64   DataType = 0x0008
	DataTypeINT128   DataType = 0x0009
	DataTypeUINT128  DataType = 0x000A
	DataTypeAINT8    DataType = 0x4001
	DataTypeAUINT8   DataType = 0x4002
	DataTypeAINT16   DataType = 0x4003
	DataTypeAUINT16  DataType = 0x4004
	DataTypeAINT32   DataType = 0x4005
	DataTypeAUINT32  DataType = 0x4006
	DataTypeAINT64   DataType = 0x4007
	DataTypeAUINT64  DataType = 0x4008
	DataTypeAINT128  DataType = 0x4009
	DataTypeAUINT128 DataType = 0x400A
	DataTypeSTR      DataType = 0xFFFF
)

// String returns the PIMA type name, or its hex code if unknown.
func (dt DataType) String() string {
	if dt == DataTypeSTR {
		return "STR"
	}
	name := []string{"", "INT8", "UINT8", "INT16", "UINT16", "INT32", "UINT32", "INT64", "UINT64", "INT128", "UINT128"}
	if dt >= DataTypeINT8 && dt <= DataTypeUINT128 {
		return name[dt]
	}
	if dt >= DataTypeAINT8 && dt <= DataTypeAUINT128 {
		return "A" + name[dt-0x4000]
	}
	return fmt.Sprintf("0x%04X", uint16(dt))
}

// Value stores signed scalars in Int, unsigned scalars in Uint, STR in Str, arrays in Ints/Uints, and 128-bit values in Raw (16 little-endian bytes).
type Value struct {
	Type  DataType
	Int   int64
	Uint  uint64
	Str   string
	Ints  []int64
	Uints []uint64
	Raw   []byte
}

// IntValue constructs a signed scalar value.
func IntValue(dt DataType, v int64) Value { return Value{Type: dt, Int: v} }

// UintValue constructs an unsigned scalar value.
func UintValue(dt DataType, v uint64) Value { return Value{Type: dt, Uint: v} }

// StrValue constructs a PIMA string value.
func StrValue(s string) Value { return Value{Type: DataTypeSTR, Str: s} }

// BytesValue constructs a 128-bit scalar or array from wire bytes; input is copied.
func BytesValue(dt DataType, b []byte) Value { return Value{Type: dt, Raw: bytes.Clone(b)} }

// Int64 returns a signed scalar, rejecting all other types.
func (v Value) Int64() (int64, error) {
	if !isSigned(v.Type) || v.Type > DataTypeINT64 {
		return 0, fmt.Errorf("property type %s is not a signed 64-bit scalar", v.Type)
	}
	return v.Int, nil
}

// Uint64 returns an unsigned scalar, rejecting all other types.
func (v Value) Uint64() (uint64, error) {
	if !isUnsigned(v.Type) || v.Type > DataTypeUINT64 {
		return 0, fmt.Errorf("property type %s is not an unsigned 64-bit scalar", v.Type)
	}
	return v.Uint, nil
}

// AsString returns a STR value, rejecting other data types.
func (v Value) AsString() (string, error) {
	if v.Type != DataTypeSTR {
		return "", fmt.Errorf("property type %s is not STR", v.Type)
	}
	return v.Str, nil
}

func isSigned(dt DataType) bool   { return dt >= 1 && dt <= 9 && dt%2 == 1 }
func isUnsigned(dt DataType) bool { return dt >= 2 && dt <= 10 && dt%2 == 0 }

func scalarWidth(dt DataType) int {
	switch dt {
	case DataTypeINT8, DataTypeUINT8:
		return 1
	case DataTypeINT16, DataTypeUINT16:
		return 2
	case DataTypeINT32, DataTypeUINT32:
		return 4
	case DataTypeINT64, DataTypeUINT64:
		return 8
	case DataTypeINT128, DataTypeUINT128:
		return 16
	}
	return 0
}

func readScalar(dt DataType, b []byte) Value {
	v := Value{Type: dt}
	if len(b) == 16 {
		v.Raw = bytes.Clone(b)
		return v
	}
	var n uint64
	for i, x := range b {
		n |= uint64(x) << (8 * i)
	}
	if isSigned(dt) {
		shift := 64 - len(b)*8
		v.Int = int64(n<<shift) >> shift
	} else {
		v.Uint = n
	}
	return v
}

func parseValue(dt DataType, data []byte) (Value, int, error) {
	if dt == DataTypeSTR {
		if len(data) < 1 {
			return Value{}, 0, fmt.Errorf("%w: missing STR count", ErrMalformedDataset)
		}
		n := int(data[0])
		if n == 0 {
			return StrValue(""), 1, nil
		}
		if len(data) < 1+2*n {
			return Value{}, 0, fmt.Errorf("%w: truncated STR", ErrMalformedDataset)
		}
		units := make([]uint16, n)
		for i := range units {
			units[i] = binary.LittleEndian.Uint16(data[1+2*i:])
		}
		if units[n-1] != 0 || slicesContainNUL(units[:n-1]) {
			return Value{}, 0, fmt.Errorf("%w: invalid STR terminator", ErrMalformedDataset)
		}
		s := string(utf16.Decode(units[:n-1]))
		if !reflect.DeepEqual(utf16.Encode([]rune(s)), units[:n-1]) {
			return Value{}, 0, fmt.Errorf("%w: invalid UTF-16 surrogate", ErrMalformedDataset)
		}
		return StrValue(s), 1 + 2*n, nil
	}
	if dt >= DataTypeAINT8 && dt <= DataTypeAUINT128 {
		base := dt - 0x4000
		width := scalarWidth(base)
		if len(data) < 4 {
			return Value{}, 0, fmt.Errorf("%w: truncated array header", ErrMalformedDataset)
		}
		count := uint64(binary.LittleEndian.Uint32(data))
		if count > uint64((len(data)-4)/width) {
			return Value{}, 0, fmt.Errorf("%w: truncated %s array", ErrMalformedDataset, dt)
		}
		v := Value{Type: dt}
		if width == 16 {
			v.Raw = bytes.Clone(data[4 : 4+int(count)*width])
		} else {
			for i := 0; i < int(count); i++ {
				e := readScalar(base, data[4+i*width:4+(i+1)*width])
				if isSigned(base) {
					v.Ints = append(v.Ints, e.Int)
				} else {
					v.Uints = append(v.Uints, e.Uint)
				}
			}
		}
		return v, 4 + int(count)*width, nil
	}
	width := scalarWidth(dt)
	if width == 0 {
		return Value{}, 0, fmt.Errorf("%w: unsupported data type %s", ErrMalformedDataset, dt)
	}
	if len(data) < width {
		return Value{}, 0, fmt.Errorf("%w: truncated %s scalar", ErrMalformedDataset, dt)
	}
	return readScalar(dt, data[:width]), width, nil
}

func slicesContainNUL(units []uint16) bool {
	for _, u := range units {
		if u == 0 {
			return true
		}
	}
	return false
}

// UnmarshalPropValue decodes exactly one little-endian PIMA value, rejecting trailing data.
func UnmarshalPropValue(dt DataType, data []byte) (Value, error) {
	v, used, err := parseValue(dt, data)
	if err != nil {
		return Value{}, err
	}
	if used != len(data) {
		return Value{}, fmt.Errorf("%w: %d trailing bytes after %s", ErrMalformedDataset, len(data)-used, dt)
	}
	return v, nil
}

// MarshalPropValue encodes a PIMA value.
func MarshalPropValue(v Value) ([]byte, error) { return v.MarshalBinary() }

// MarshalBinary encodes a value as little-endian PIMA DevicePropValue bytes.
func (v Value) MarshalBinary() ([]byte, error) {
	if v.Type == DataTypeSTR {
		if !utf8.ValidString(v.Str) || strings.ContainsRune(v.Str, 0) {
			return nil, fmt.Errorf("%w: invalid STR text", ErrMalformedDataset)
		}
		units := utf16.Encode([]rune(v.Str))
		if len(units) == 0 {
			return []byte{0}, nil
		}
		if len(units) > 254 {
			return nil, fmt.Errorf("%w: STR exceeds 254 UTF-16 code units", ErrMalformedDataset)
		}
		out := make([]byte, 1+2*(len(units)+1))
		out[0] = byte(len(units) + 1)
		for i, u := range units {
			binary.LittleEndian.PutUint16(out[1+2*i:], u)
		}
		return out, nil
	}
	if v.Type >= DataTypeAINT8 && v.Type <= DataTypeAUINT128 {
		base := v.Type - 0x4000
		width := scalarWidth(base)
		if width == 16 {
			if len(v.Raw)%16 != 0 || uint64(len(v.Raw)/16) > math.MaxUint32 {
				return nil, fmt.Errorf("%w: invalid 128-bit array length", ErrMalformedDataset)
			}
			out := make([]byte, 4, 4+len(v.Raw))
			binary.LittleEndian.PutUint32(out, uint32(len(v.Raw)/16))
			return append(out, v.Raw...), nil
		}
		count := len(v.Uints)
		if isSigned(base) {
			count = len(v.Ints)
		}
		if uint64(count) > math.MaxUint32 || count > (math.MaxInt-4)/width {
			return nil, fmt.Errorf("%w: array too large", ErrMalformedDataset)
		}
		out := make([]byte, 4, 4+count*width)
		binary.LittleEndian.PutUint32(out, uint32(count))
		for i := 0; i < count; i++ {
			e := Value{Type: base}
			if isSigned(base) {
				e.Int = v.Ints[i]
			} else {
				e.Uint = v.Uints[i]
			}
			encoded, err := e.MarshalBinary()
			if err != nil {
				return nil, fmt.Errorf("array element %d: %w", i, err)
			}
			out = append(out, encoded...)
		}
		return out, nil
	}
	width := scalarWidth(v.Type)
	if width == 0 {
		return nil, fmt.Errorf("%w: unsupported data type %s", ErrMalformedDataset, v.Type)
	}
	if width == 16 {
		if len(v.Raw) != 16 {
			return nil, fmt.Errorf("%w: %s requires 16 raw bytes", ErrMalformedDataset, v.Type)
		}
		return bytes.Clone(v.Raw), nil
	}
	bits := width * 8
	var n uint64
	if isSigned(v.Type) {
		if bits < 64 && (v.Int < -(int64(1)<<(bits-1)) || v.Int > (int64(1)<<(bits-1))-1) {
			return nil, fmt.Errorf("%w: %d overflows %s", ErrMalformedDataset, v.Int, v.Type)
		}
		n = uint64(v.Int)
	} else {
		if bits < 64 && v.Uint >= uint64(1)<<bits {
			return nil, fmt.Errorf("%w: %d overflows %s", ErrMalformedDataset, v.Uint, v.Type)
		}
		n = v.Uint
	}
	out := make([]byte, width)
	for i := range out {
		out[i] = byte(n >> (8 * i))
	}
	return out, nil
}

// PropRange describes the inclusive bounds and advisory step of a range form.
type PropRange struct{ Min, Max, Step Value }

// DevicePropDesc is the PIMA DevicePropDesc dataset; RawForm preserves unknown forms.
type DevicePropDesc struct {
	PropertyCode uint16
	DataType     DataType
	GetSet       uint8
	DefaultValue Value
	CurrentValue Value
	FormFlag     uint8
	Range        *PropRange
	Enum         []Value
	RawForm      []byte
}

// Settable reports whether the responder marks the property writable.
func (d *DevicePropDesc) Settable() bool { return d != nil && d.GetSet == 1 }

// ParseDevicePropDesc parses the fixed prefix, two values, and form in that order.
func ParseDevicePropDesc(data []byte) (*DevicePropDesc, error) {
	if len(data) < 5 {
		return nil, fmt.Errorf("%w: truncated property descriptor prefix", ErrMalformedDataset)
	}
	d := &DevicePropDesc{PropertyCode: binary.LittleEndian.Uint16(data), DataType: DataType(binary.LittleEndian.Uint16(data[2:])), GetSet: data[4]}
	if d.GetSet > 1 {
		return nil, fmt.Errorf("%w: invalid GetSet %d", ErrMalformedDataset, d.GetSet)
	}
	off := 5
	for _, target := range []*Value{&d.DefaultValue, &d.CurrentValue} {
		v, used, err := parseValue(d.DataType, data[off:])
		if err != nil {
			return nil, fmt.Errorf("property %s value: %w", PropCodeName(d.PropertyCode), err)
		}
		*target = v
		off += used
	}
	if off >= len(data) {
		return nil, fmt.Errorf("%w: missing form flag", ErrMalformedDataset)
	}
	d.FormFlag = data[off]
	off++
	switch d.FormFlag {
	case 0:
	case 1:
		d.Range = &PropRange{}
		for _, target := range []*Value{&d.Range.Min, &d.Range.Max, &d.Range.Step} {
			v, used, err := parseValue(d.DataType, data[off:])
			if err != nil {
				return nil, fmt.Errorf("property range: %w", err)
			}
			*target = v
			off += used
		}
	case 2:
		if len(data)-off < 2 {
			return nil, fmt.Errorf("%w: truncated enum count", ErrMalformedDataset)
		}
		count := int(binary.LittleEndian.Uint16(data[off:]))
		off += 2
		for i := 0; i < count; i++ {
			v, used, err := parseValue(d.DataType, data[off:])
			if err != nil {
				return nil, fmt.Errorf("property enum element %d: %w", i, err)
			}
			d.Enum = append(d.Enum, v)
			off += used
		}
	default:
		d.RawForm = bytes.Clone(data[off:])
		return d, nil
	}
	if off != len(data) {
		return nil, fmt.Errorf("%w: %d trailing property descriptor bytes", ErrMalformedDataset, len(data)-off)
	}
	return d, nil
}

// MarshalDevicePropDesc encodes a descriptor, preserving unknown form payloads.
func MarshalDevicePropDesc(d *DevicePropDesc) ([]byte, error) { return d.MarshalBinary() }

// MarshalBinary encodes the fixed fields, values, and form in PIMA order.
func (d *DevicePropDesc) MarshalBinary() ([]byte, error) {
	if d == nil || d.GetSet > 1 {
		return nil, fmt.Errorf("%w: nil descriptor or invalid GetSet", ErrMalformedDataset)
	}
	out := make([]byte, 0, 5)
	out = append(out, 0, 0, 0, 0, 0)
	binary.LittleEndian.PutUint16(out, d.PropertyCode)
	binary.LittleEndian.PutUint16(out[2:], uint16(d.DataType))
	out[4] = d.GetSet
	appendValue := func(v Value) error {
		if v.Type != d.DataType {
			return fmt.Errorf("%w: descriptor type %s differs from value type %s", ErrMalformedDataset, d.DataType, v.Type)
		}
		b, err := v.MarshalBinary()
		if err != nil {
			return err
		}
		out = append(out, b...)
		return nil
	}
	if err := appendValue(d.DefaultValue); err != nil {
		return nil, fmt.Errorf("default value: %w", err)
	}
	if err := appendValue(d.CurrentValue); err != nil {
		return nil, fmt.Errorf("current value: %w", err)
	}
	out = append(out, d.FormFlag)
	switch d.FormFlag {
	case 0:
		if d.Range != nil || len(d.Enum) != 0 || len(d.RawForm) != 0 {
			return nil, fmt.Errorf("%w: unexpected no-form payload", ErrMalformedDataset)
		}
	case 1:
		if d.Range == nil || len(d.Enum) != 0 || len(d.RawForm) != 0 {
			return nil, fmt.Errorf("%w: missing or conflicting range", ErrMalformedDataset)
		}
		for _, v := range []Value{d.Range.Min, d.Range.Max, d.Range.Step} {
			if err := appendValue(v); err != nil {
				return nil, fmt.Errorf("range value: %w", err)
			}
		}
	case 2:
		if d.Range != nil || len(d.RawForm) != 0 || len(d.Enum) > math.MaxUint16 {
			return nil, fmt.Errorf("%w: invalid enum form", ErrMalformedDataset)
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(len(d.Enum)))
		for _, v := range d.Enum {
			if err := appendValue(v); err != nil {
				return nil, fmt.Errorf("enum value: %w", err)
			}
		}
	default:
		if d.Range != nil || len(d.Enum) != 0 {
			return nil, fmt.Errorf("%w: conflicting unknown form", ErrMalformedDataset)
		}
		out = append(out, d.RawForm...)
	}
	return out, nil
}

func valueNumber(v Value) (*big.Int, bool) {
	if isSigned(v.Type) && v.Type != DataTypeINT128 {
		return big.NewInt(v.Int), true
	}
	if isUnsigned(v.Type) && v.Type != DataTypeUINT128 {
		return new(big.Int).SetUint64(v.Uint), true
	}
	if v.Type != DataTypeINT128 && v.Type != DataTypeUINT128 || len(v.Raw) != 16 {
		return nil, false
	}
	b := bytes.Clone(v.Raw)
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
	n := new(big.Int).SetBytes(b)
	if v.Type == DataTypeINT128 && v.Raw[15]&0x80 != 0 {
		n.Sub(n, new(big.Int).Lsh(big.NewInt(1), 128))
	}
	return n, true
}

// Allows checks exact type, enum membership, and inclusive range bounds; range steps are advisory because cameras can expose non-linear steps.
func (d *DevicePropDesc) Allows(v Value) bool {
	if d == nil || v.Type != d.DataType {
		return false
	}
	encoded, err := v.MarshalBinary()
	if err != nil {
		return false
	}
	if d.FormFlag == 2 {
		for _, candidate := range d.Enum {
			if candidate.Type != d.DataType {
				continue
			}
			b, err := candidate.MarshalBinary()
			if err == nil && bytes.Equal(encoded, b) {
				return true
			}
		}
		return false
	}
	if d.FormFlag == 1 {
		if d.Range == nil || d.Range.Min.Type != d.DataType || d.Range.Max.Type != d.DataType {
			return false
		}
		n, ok := valueNumber(v)
		low, lowOK := valueNumber(d.Range.Min)
		high, highOK := valueNumber(d.Range.Max)
		return ok && lowOK && highOK && low.Cmp(n) <= 0 && n.Cmp(high) <= 0
	}
	return true
}

// ParseDateTime parses PIMA YYYYMMDDThhmmss with optional tenths and Z or ±hhmm; suffix zones override loc, and nil loc means UTC.
func ParseDateTime(s string, loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.UTC
	}
	base := s
	zone := loc
	if strings.HasSuffix(base, "Z") {
		base = strings.TrimSuffix(base, "Z")
		zone = time.UTC
	} else if len(base) >= 5 && (base[len(base)-5] == '+' || base[len(base)-5] == '-') {
		suffix := base[len(base)-5:]
		for _, c := range suffix[1:] {
			if c < '0' || c > '9' {
				return time.Time{}, fmt.Errorf("invalid PIMA date-time timezone %q", s)
			}
		}
		hours, _ := strconv.Atoi(suffix[1:3])
		minutes, _ := strconv.Atoi(suffix[3:5])
		if hours > 23 || minutes > 59 {
			return time.Time{}, fmt.Errorf("invalid PIMA date-time timezone %q", s)
		}
		offset := (hours*60 + minutes) * 60
		if suffix[0] == '-' {
			offset = -offset
		}
		zone = time.FixedZone(suffix, offset)
		base = base[:len(base)-5]
	}
	layout := "20060102T150405"
	if len(base) == 17 && base[15] == '.' && base[16] >= '0' && base[16] <= '9' {
		layout += ".0"
	} else if len(base) != 15 {
		return time.Time{}, fmt.Errorf("invalid PIMA date-time %q", s)
	}
	t, err := time.ParseInLocation(layout, base, zone)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid PIMA date-time %q: %w", s, err)
	}
	return t, nil
}

// ModificationTime parses ModificationDateRaw, falling back to CaptureDateRaw when absent.
func (o ObjectInfo) ModificationTime(loc *time.Location) (time.Time, error) {
	s := o.ModificationDateRaw
	if s == "" {
		s = o.CaptureDateRaw
	}
	return ParseDateTime(s, loc)
}
