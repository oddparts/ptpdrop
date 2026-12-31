// Package ptp implements ISO 15740 Picture Transfer Protocol datasets and operations.
package ptp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	OpGetDeviceInfo    uint16 = 0x1001
	OpOpenSession      uint16 = 0x1002
	OpCloseSession     uint16 = 0x1003
	OpGetStorageIDs    uint16 = 0x1004
	OpGetStorageInfo   uint16 = 0x1005
	OpGetNumObjects    uint16 = 0x1006
	OpGetObjectHandles uint16 = 0x1007
	OpGetObjectInfo    uint16 = 0x1008
	OpGetObject        uint16 = 0x1009
	OpGetPartialObject uint16 = 0x101B
	OpGetTransferList  uint16 = 0x9408
)

// Standard ObjectInfo ProtectionStatus values (PIMA 15740:2000 Table 9, Clause 5.5.2).
const (
	ProtectionNone     uint16 = 0x0000
	ProtectionReadOnly uint16 = 0x0001
)

const (
	RespOK                    uint16 = 0x2001
	RespGeneralError          uint16 = 0x2002
	RespSessionNotOpen        uint16 = 0x2003
	RespInvalidTransactionID  uint16 = 0x2004
	RespOperationNotSupported uint16 = 0x2005
	RespIncompleteTransfer    uint16 = 0x2007
	RespTransactionCancelled  uint16 = 0x201F
	RespInvalidObjectHandle   uint16 = 0x2009
	RespStoreNotAvailable     uint16 = 0x2013
	RespDeviceBusy            uint16 = 0x2019
	RespSessionAlreadyOpen    uint16 = 0x201E
)

// Remaining standard ResponseCode values from PIMA 15740:2000 Table 20 (Clause 11.2).
const (
	RespUndefined                             uint16 = 0x2000
	RespParameterNotSupported                 uint16 = 0x2006
	RespInvalidStorageID                      uint16 = 0x2008
	RespDevicePropNotSupported                uint16 = 0x200A
	RespInvalidObjectFormatCode               uint16 = 0x200B
	RespStoreFull                             uint16 = 0x200C
	RespObjectWriteProtected                  uint16 = 0x200D
	RespStoreReadOnly                         uint16 = 0x200E
	RespAccessDenied                          uint16 = 0x200F
	RespNoThumbnailPresent                    uint16 = 0x2010
	RespSelfTestFailed                        uint16 = 0x2011
	RespPartialDeletion                       uint16 = 0x2012
	RespSpecificationByFormatUnsupported      uint16 = 0x2014
	RespNoValidObjectInfo                     uint16 = 0x2015
	RespInvalidCodeFormat                     uint16 = 0x2016
	RespUnknownVendorCode                     uint16 = 0x2017
	RespCaptureAlreadyTerminated              uint16 = 0x2018
	RespInvalidParentObject                   uint16 = 0x201A
	RespInvalidDevicePropFormat               uint16 = 0x201B
	RespInvalidDevicePropValue                uint16 = 0x201C
	RespInvalidParameter                      uint16 = 0x201D
	RespSpecificationOfDestinationUnsupported uint16 = 0x2020
)

const (
	FormatAssociation  uint16 = 0x3001
	AssocGenericFolder uint16 = 1
)

// Additional standard operation codes from PIMA 15740:2000 Table 18 and Clauses 10.4.11-10.4.24.
const (
	OpDeleteObject         uint16 = 0x100B
	OpSendObjectInfo       uint16 = 0x100C
	OpSendObject           uint16 = 0x100D
	OpFormatStore          uint16 = 0x100F
	OpSetObjectProtection  uint16 = 0x1012
	OpGetDevicePropDesc    uint16 = 0x1014
	OpGetDevicePropValue   uint16 = 0x1015
	OpSetDevicePropValue   uint16 = 0x1016
	OpTerminateOpenCapture uint16 = 0x1018
)

// Remaining standard operation codes from PIMA 15740:2000 Table 18.
const (
	OpGetThumb             uint16 = 0x100A
	OpInitiateCapture      uint16 = 0x100E
	OpResetDevice          uint16 = 0x1010
	OpSelfTest             uint16 = 0x1011
	OpPowerDown            uint16 = 0x1013
	OpResetDevicePropValue uint16 = 0x1017
	OpMoveObject           uint16 = 0x1019
	OpCopyObject           uint16 = 0x101A
	OpInitiateOpenCapture  uint16 = 0x101C
)

// Standard parameter values for PIMA 15740:2000 Table 18 operations (Tables 19, Clauses 10.4.17 and 10.4.23).
const (
	SelfTestDefault     uint32 = 0x0000
	ResetAllDeviceProps uint32 = 0xFFFFFFFF
)

// ErrMalformedDataset reports a truncated or structurally invalid PTP dataset.
var ErrMalformedDataset = errors.New("malformed PTP dataset")

// ErrInvalidCaptureDate reports an ObjectInfo capture timestamp that cannot be parsed.
var ErrInvalidCaptureDate = errors.New("invalid capture date")

// DeviceInfo describes the responder returned by GetDeviceInfo.
type DeviceInfo struct {
	StandardVersion           uint16
	VendorExtensionID         uint32
	VendorExtensionVersion    uint16
	VendorExtensionDesc       string
	OperationsSupported       []uint16
	EventsSupported           []uint16
	DevicePropertiesSupported []uint16
	CaptureFormatsSupported   []uint16
	ImageFormatsSupported     []uint16
	Manufacturer              string
	Model                     string
	DeviceVersion             string
	SerialNumber              string
}

// ObjectInfo describes one handle on the camera returned by GetObjectInfo.
type ObjectInfo struct {
	StorageID           uint32
	Format              uint16
	ProtectionStatus    uint16
	Size                uint64
	ThumbFormat         uint16
	ThumbCompressedSize uint32
	ThumbWidth          uint32
	ThumbHeight         uint32
	ImageWidth          uint32
	ImageHeight         uint32
	ImageBitDepth       uint32
	Parent              uint32
	AssociationType     uint16
	AssociationDesc     uint32
	SequenceNumber      uint32
	Filename            string
	CaptureDateRaw      string
	ModificationDateRaw string
	Keywords            string
}

// IsFolder reports whether the object is a directory association.
func (o *ObjectInfo) IsFolder() bool {
	return o.Format == FormatAssociation || o.AssociationType == AssocGenericFolder
}

// IsProtected reports whether the object has protection set on the camera.
func (o *ObjectInfo) IsProtected() bool {
	return o.ProtectionStatus != 0
}

// CaptureTime parses ObjectInfo's capture date string in loc (time.Local if nil).
func (o *ObjectInfo) CaptureTime(loc *time.Location) (time.Time, error) {
	if loc == nil {
		loc = time.Local
	}
	s := o.CaptureDateRaw
	if len(s) >= 15 {
		s = s[:15]
	}
	if s == "" || strings.HasPrefix(s, "19800000") {
		return time.Time{}, fmt.Errorf("%w: %q", ErrInvalidCaptureDate, o.CaptureDateRaw)
	}
	t, err := time.ParseInLocation("20060102T150405", s, loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %q: %w", ErrInvalidCaptureDate, s, err)
	}
	return t, nil
}

func encodeCountedUTF16(s string) []byte {
	u := utf16.Encode([]rune(s))
	if len(u) > 253 {
		u = u[:253]
	}
	return encodeUTF16Units(u)
}

func encodeUTF16Units(u []uint16) []byte {
	out := make([]byte, 1+(len(u)+1)*2)
	out[0] = byte(len(u) + 1)
	for i, v := range u {
		binary.LittleEndian.PutUint16(out[1+i*2:3+i*2], v)
	}
	return out
}

// EncodeCountedUTF16 encodes a PIMA STR without truncating UTF-16 code units.
// NumChars includes the terminator, allowing up to 254 code units of content.
func EncodeCountedUTF16(s string) ([]byte, error) {
	u := utf16.Encode([]rune(s))
	if len(u) > 254 {
		return nil, fmt.Errorf("ptp: string has %d UTF-16 code units (max 254)", len(u))
	}
	return encodeUTF16Units(u), nil
}

func decodeCountedUTF16(b []byte) (string, int, error) {
	if len(b) < 1 {
		return "", 0, fmt.Errorf("%w: missing string count byte", ErrMalformedDataset)
	}
	n := int(b[0])
	if n == 0 {
		return "", 1, nil
	}
	need := 1 + 2*n
	if len(b) < need {
		return "", 0, fmt.Errorf("%w: string count %d needs %d bytes, have %d", ErrMalformedDataset, n, need, len(b))
	}
	u := make([]uint16, n)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[1+i*2 : 3+i*2])
	}
	return strings.TrimRight(string(utf16.Decode(u)), "\x00"), need, nil
}

func encodeU16List(list []uint16) []byte {
	out := make([]byte, 4+2*len(list))
	binary.LittleEndian.PutUint32(out[0:4], uint32(len(list)))
	for i, v := range list {
		binary.LittleEndian.PutUint16(out[4+i*2:6+i*2], v)
	}
	return out
}

func decodeU16List(b []byte) ([]uint16, int, error) {
	if len(b) < 4 {
		return nil, 0, fmt.Errorf("%w: truncated uint16 list header", ErrMalformedDataset)
	}
	n := uint64(binary.LittleEndian.Uint32(b[0:4]))
	if 4+2*n > uint64(len(b)) {
		return nil, 0, fmt.Errorf("%w: uint16 list count %d exceeds buffer", ErrMalformedDataset, n)
	}
	out := make([]uint16, int(n))
	for i := range out {
		out[i] = binary.LittleEndian.Uint16(b[4+i*2 : 6+i*2])
	}
	return out, int(4 + 2*n), nil
}

func encodeU32List(list []uint32) []byte {
	out := make([]byte, 4+4*len(list))
	binary.LittleEndian.PutUint32(out[0:4], uint32(len(list)))
	for i, v := range list {
		binary.LittleEndian.PutUint32(out[4+i*4:8+i*4], v)
	}
	return out
}

func decodeU32List(b []byte) ([]uint32, int, error) {
	if len(b) < 4 {
		return nil, 0, fmt.Errorf("%w: truncated uint32 list header", ErrMalformedDataset)
	}
	n := uint64(binary.LittleEndian.Uint32(b[0:4]))
	if 4+4*n > uint64(len(b)) {
		return nil, 0, fmt.Errorf("%w: uint32 list count %d exceeds buffer", ErrMalformedDataset, n)
	}
	out := make([]uint32, int(n))
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(b[4+i*4 : 8+i*4])
	}
	return out, int(4 + 4*n), nil
}

// ParseStorageIDs decodes GetStorageIDs response data.
func ParseStorageIDs(b []byte) ([]uint32, error) {
	ids, used, err := decodeU32List(b)
	if err != nil {
		return nil, err
	}
	if used != len(b) {
		return nil, fmt.Errorf("%w: trailing bytes after storage IDs", ErrMalformedDataset)
	}
	return ids, nil
}

// MarshalStorageIDs encodes a GetStorageIDs response payload.
func MarshalStorageIDs(ids []uint32) []byte {
	return encodeU32List(ids)
}

// ParseDeviceInfo decodes a GetDeviceInfo dataset.
func ParseDeviceInfo(b []byte) (*DeviceInfo, error) {
	if len(b) < 10 {
		return nil, fmt.Errorf("%w: DeviceInfo shorter than 10 bytes", ErrMalformedDataset)
	}
	d := &DeviceInfo{
		StandardVersion:        binary.LittleEndian.Uint16(b[0:2]),
		VendorExtensionID:      binary.LittleEndian.Uint32(b[2:6]),
		VendorExtensionVersion: binary.LittleEndian.Uint16(b[6:8]),
	}
	off := 8
	readStr := func(dst *string) error {
		s, used, err := decodeCountedUTF16(b[off:])
		if err != nil {
			return err
		}
		*dst = s
		off += used
		return nil
	}
	readList := func(dst *[]uint16) error {
		l, used, err := decodeU16List(b[off:])
		if err != nil {
			return err
		}
		*dst = l
		off += used
		return nil
	}
	if err := readStr(&d.VendorExtensionDesc); err != nil {
		return nil, err
	}
	if off+2 > len(b) {
		return nil, fmt.Errorf("%w: missing FunctionalMode", ErrMalformedDataset)
	}
	off += 2 // FunctionalMode.
	lists := []*[]uint16{&d.OperationsSupported, &d.EventsSupported, &d.DevicePropertiesSupported, &d.CaptureFormatsSupported, &d.ImageFormatsSupported}
	for _, lp := range lists {
		if err := readList(lp); err != nil {
			return nil, err
		}
	}
	if err := readStr(&d.Manufacturer); err != nil {
		return nil, err
	}
	if err := readStr(&d.Model); err != nil {
		return nil, err
	}
	if err := readStr(&d.DeviceVersion); err != nil {
		return nil, err
	}
	if err := readStr(&d.SerialNumber); err != nil {
		return nil, err
	}
	if off != len(b) {
		return nil, fmt.Errorf("%w: %d trailing bytes after DeviceInfo strings", ErrMalformedDataset, len(b)-off)
	}
	serial := strings.TrimLeft(d.SerialNumber, " 0")
	if serial == "" && d.SerialNumber != "" {
		serial = "0"
	}
	d.SerialNumber = serial
	return d, nil
}

// MarshalDeviceInfo encodes a DeviceInfo dataset (FunctionalMode set to 0).
// Unlike MarshalDeviceInfoChecked, it truncates overlong strings for compatibility.
func MarshalDeviceInfo(d *DeviceInfo) []byte {
	return marshalDeviceInfo(d, encodeCountedUTF16)
}

func marshalDeviceInfo(d *DeviceInfo, encode func(string) []byte) []byte {
	out := make([]byte, 0, 128)
	out = binary.LittleEndian.AppendUint16(out, d.StandardVersion)
	out = binary.LittleEndian.AppendUint32(out, d.VendorExtensionID)
	out = binary.LittleEndian.AppendUint16(out, d.VendorExtensionVersion)
	out = append(out, encode(d.VendorExtensionDesc)...)
	out = append(out, 0, 0) // FunctionalMode.
	out = append(out, encodeU16List(d.OperationsSupported)...)
	out = append(out, encodeU16List(d.EventsSupported)...)
	out = append(out, encodeU16List(d.DevicePropertiesSupported)...)
	out = append(out, encodeU16List(d.CaptureFormatsSupported)...)
	out = append(out, encodeU16List(d.ImageFormatsSupported)...)
	out = append(out, encode(d.Manufacturer)...)
	out = append(out, encode(d.Model)...)
	out = append(out, encode(d.DeviceVersion)...)
	out = append(out, encode(d.SerialNumber)...)
	return out
}

// MarshalDeviceInfoChecked encodes a DeviceInfo without silent string truncation.
func MarshalDeviceInfoChecked(d *DeviceInfo) ([]byte, error) {
	if d == nil {
		return nil, fmt.Errorf("ptp: nil DeviceInfo")
	}
	for _, field := range []struct{ name, value string }{
		{"VendorExtensionDesc", d.VendorExtensionDesc},
		{"Manufacturer", d.Manufacturer},
		{"Model", d.Model},
		{"DeviceVersion", d.DeviceVersion},
		{"SerialNumber", d.SerialNumber},
	} {
		if _, err := EncodeCountedUTF16(field.value); err != nil {
			return nil, fmt.Errorf("DeviceInfo.%s: %w", field.name, err)
		}
	}
	for _, field := range []struct {
		name string
		list []uint16
	}{
		{"OperationsSupported", d.OperationsSupported},
		{"EventsSupported", d.EventsSupported},
		{"DevicePropertiesSupported", d.DevicePropertiesSupported},
		{"CaptureFormatsSupported", d.CaptureFormatsSupported},
		{"ImageFormatsSupported", d.ImageFormatsSupported},
	} {
		if uint64(len(field.list)) > math.MaxUint32 {
			return nil, fmt.Errorf("ptp: DeviceInfo.%s count exceeds uint32", field.name)
		}
	}
	return marshalDeviceInfo(d, checkedStringBytes), nil
}

func checkedStringBytes(s string) []byte {
	b, _ := EncodeCountedUTF16(s) // Callers validate all fields first.
	return b
}

// ParseObjectInfo decodes an ObjectInfo dataset.
func ParseObjectInfo(b []byte) (*ObjectInfo, error) {
	if len(b) < 53 {
		return nil, fmt.Errorf("%w: ObjectInfo shorter than minimum (%d bytes)", ErrMalformedDataset, len(b))
	}
	o := &ObjectInfo{
		StorageID:           binary.LittleEndian.Uint32(b[0:4]),
		Format:              binary.LittleEndian.Uint16(b[4:6]),
		ProtectionStatus:    binary.LittleEndian.Uint16(b[6:8]),
		Size:                uint64(binary.LittleEndian.Uint32(b[8:12])),
		ThumbFormat:         binary.LittleEndian.Uint16(b[12:14]),
		ThumbCompressedSize: binary.LittleEndian.Uint32(b[14:18]),
		ThumbWidth:          binary.LittleEndian.Uint32(b[18:22]),
		ThumbHeight:         binary.LittleEndian.Uint32(b[22:26]),
		ImageWidth:          binary.LittleEndian.Uint32(b[26:30]),
		ImageHeight:         binary.LittleEndian.Uint32(b[30:34]),
		ImageBitDepth:       binary.LittleEndian.Uint32(b[34:38]),
		Parent:              binary.LittleEndian.Uint32(b[38:42]),
		AssociationType:     binary.LittleEndian.Uint16(b[42:44]),
		AssociationDesc:     binary.LittleEndian.Uint32(b[44:48]),
		SequenceNumber:      binary.LittleEndian.Uint32(b[48:52]),
	}
	off := 52
	for _, dst := range []*string{&o.Filename, &o.CaptureDateRaw, &o.ModificationDateRaw} {
		s, used, err := decodeCountedUTF16(b[off:])
		if err != nil {
			return nil, err
		}
		*dst = s
		off += used
	}
	if off < len(b) {
		kw, used, err := decodeCountedUTF16(b[off:])
		if err != nil {
			return nil, err
		}
		o.Keywords = kw
		off += used
	}
	if off != len(b) {
		return nil, fmt.Errorf("%w: %d trailing bytes after ObjectInfo strings", ErrMalformedDataset, len(b)-off)
	}
	return o, nil
}

// MarshalObjectInfo encodes an ObjectInfo dataset, truncating overlong strings
// and uint64 sizes for compatibility. Use MarshalObjectInfoChecked to reject loss.
func MarshalObjectInfo(o *ObjectInfo) []byte {
	return marshalObjectInfo(o, encodeCountedUTF16)
}

func marshalObjectInfo(o *ObjectInfo, encode func(string) []byte) []byte {
	out := make([]byte, 0, 128)
	out = binary.LittleEndian.AppendUint32(out, o.StorageID)
	out = binary.LittleEndian.AppendUint16(out, o.Format)
	out = binary.LittleEndian.AppendUint16(out, o.ProtectionStatus)
	out = binary.LittleEndian.AppendUint32(out, uint32(o.Size))
	out = binary.LittleEndian.AppendUint16(out, o.ThumbFormat)
	out = binary.LittleEndian.AppendUint32(out, o.ThumbCompressedSize)
	out = binary.LittleEndian.AppendUint32(out, o.ThumbWidth)
	out = binary.LittleEndian.AppendUint32(out, o.ThumbHeight)
	out = binary.LittleEndian.AppendUint32(out, o.ImageWidth)
	out = binary.LittleEndian.AppendUint32(out, o.ImageHeight)
	out = binary.LittleEndian.AppendUint32(out, o.ImageBitDepth)
	out = binary.LittleEndian.AppendUint32(out, o.Parent)
	out = binary.LittleEndian.AppendUint16(out, o.AssociationType)
	out = binary.LittleEndian.AppendUint32(out, o.AssociationDesc)
	out = binary.LittleEndian.AppendUint32(out, o.SequenceNumber)
	out = append(out, encode(o.Filename)...)
	out = append(out, encode(o.CaptureDateRaw)...)
	out = append(out, encode(o.ModificationDateRaw)...)
	out = append(out, encode(o.Keywords)...)
	return out
}

// MarshalObjectInfoChecked encodes an ObjectInfo, rejecting loss of size or strings.
func MarshalObjectInfoChecked(o *ObjectInfo) ([]byte, error) {
	if o == nil {
		return nil, fmt.Errorf("ptp: nil ObjectInfo")
	}
	if o.Size > math.MaxUint32 {
		return nil, fmt.Errorf("ptp: ObjectInfo.Size %d exceeds uint32 wire field", o.Size)
	}
	for _, field := range []struct{ name, value string }{
		{"Filename", o.Filename},
		{"CaptureDateRaw", o.CaptureDateRaw},
		{"ModificationDateRaw", o.ModificationDateRaw},
		{"Keywords", o.Keywords},
	} {
		if _, err := EncodeCountedUTF16(field.value); err != nil {
			return nil, fmt.Errorf("ObjectInfo.%s: %w", field.name, err)
		}
	}
	return marshalObjectInfo(o, checkedStringBytes), nil
}

// StorageInfo describes a storage card's capacities (ISO 15740 StorageInfo dataset).
type StorageInfo struct {
	StorageType        uint16
	FileSystemType     uint16
	AccessCapability   uint16
	MaxCapacityBytes   uint64
	FreeSpaceBytes     uint64
	FreeSpaceInImages  uint32
	StorageDescription string
	VolumeLabel        string
}

// MarshalStorageInfo encodes a StorageInfo dataset.
func MarshalStorageInfo(si *StorageInfo) []byte {
	out := make([]byte, 0, 64)
	out = binary.LittleEndian.AppendUint16(out, si.StorageType)
	out = binary.LittleEndian.AppendUint16(out, si.FileSystemType)
	out = binary.LittleEndian.AppendUint16(out, si.AccessCapability)
	out = binary.LittleEndian.AppendUint64(out, si.MaxCapacityBytes)
	out = binary.LittleEndian.AppendUint64(out, si.FreeSpaceBytes)
	out = binary.LittleEndian.AppendUint32(out, si.FreeSpaceInImages)
	out = append(out, encodeCountedUTF16(si.StorageDescription)...)
	out = append(out, encodeCountedUTF16(si.VolumeLabel)...)
	return out
}

// ParseStorageInfo decodes a StorageInfo dataset.
func ParseStorageInfo(b []byte) (*StorageInfo, error) {
	if len(b) < 26 {
		return nil, fmt.Errorf("%w: StorageInfo shorter than 26 bytes", ErrMalformedDataset)
	}
	si := &StorageInfo{
		StorageType:       binary.LittleEndian.Uint16(b[0:2]),
		FileSystemType:    binary.LittleEndian.Uint16(b[2:4]),
		AccessCapability:  binary.LittleEndian.Uint16(b[4:6]),
		MaxCapacityBytes:  binary.LittleEndian.Uint64(b[6:14]),
		FreeSpaceBytes:    binary.LittleEndian.Uint64(b[14:22]),
		FreeSpaceInImages: binary.LittleEndian.Uint32(b[22:26]),
	}
	off := 26
	s1, u1, err := decodeCountedUTF16(b[off:])
	if err != nil {
		return nil, err
	}
	si.StorageDescription = s1
	off += u1
	s2, u2, err := decodeCountedUTF16(b[off:])
	if err != nil {
		return nil, err
	}
	si.VolumeLabel = s2
	off += u2
	if off != len(b) {
		return nil, fmt.Errorf("%w: trailing bytes in StorageInfo", ErrMalformedDataset)
	}
	return si, nil
}
