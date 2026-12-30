// Package ptpusb implements PIMA 15740 (ISO 15740) PTP over USB bulk/interrupt/control pipes.
package ptpusb

import (
	"encoding/binary"
	"errors"
	"fmt"
)

const (
	// HeaderLen is the byte length of a PTP/USB container header.
	HeaderLen = 12
	// MaxParams is the maximum number of uint32 parameters in a PTP container.
	MaxParams = 5

	// Container types (PIMA 15740 Table D.20).
	TypeCommand  uint16 = 1
	TypeData     uint16 = 2
	TypeResponse uint16 = 3
	TypeEvent    uint16 = 4

	// PIMA 15740 class-specific USB control requests (Section D.5).
	ReqCancel               uint8 = 0x64
	ReqGetExtendedEventData uint8 = 0x65
	ReqDeviceReset          uint8 = 0x66
	ReqGetDeviceStatus      uint8 = 0x67

	// CancelCode identifies a PIMA cancellation data block (0x4001).
	CancelCode uint16 = 0x4001

	// DefaultPacketSize is used when the caller does not specify wMaxPacketSize.
	DefaultPacketSize = 512

	defaultMaxContainer uint32 = 64 << 20
)

// ControlRequest describes one USB control transfer setup stage.
type ControlRequest struct {
	RequestType uint8
	Request     uint8
	Value       uint16
	Index       uint16
	Length      uint16
}

// Container is a decoded PTP/USB container without payload copying semantics.
type Container struct {
	Type          uint16
	Code          uint16
	TransactionID uint32
	Payload       []byte
}

// Params decodes container payload as uint32 parameters (command, response or event).
func (c *Container) Params() ([]uint32, error) {
	if len(c.Payload)%4 != 0 {
		return nil, fmt.Errorf("ptpusb: parameter payload length %d is not a multiple of 4", len(c.Payload))
	}
	n := len(c.Payload) / 4
	if n > MaxParams {
		return nil, fmt.Errorf("ptpusb: %d parameters exceeds maximum %d", n, MaxParams)
	}
	out := make([]uint32, n)
	for i := range out {
		out[i] = binary.LittleEndian.Uint32(c.Payload[i*4:])
	}
	return out, nil
}

func encodeContainer(typ, code uint16, txID uint32, body []byte) ([]byte, error) {
	if uint64(HeaderLen)+uint64(len(body)) > uint64(^uint32(0)) {
		return nil, errors.New("ptpusb: container exceeds uint32 length")
	}
	b := make([]byte, HeaderLen+len(body))
	binary.LittleEndian.PutUint32(b[0:4], uint32(len(b)))
	binary.LittleEndian.PutUint16(b[4:6], typ)
	binary.LittleEndian.PutUint16(b[6:8], code)
	binary.LittleEndian.PutUint32(b[8:12], txID)
	copy(b[HeaderLen:], body)
	return b, nil
}

func encodeCommand(op uint16, txID uint32, params []uint32) ([]byte, error) {
	if len(params) > MaxParams {
		return nil, fmt.Errorf("ptpusb: %d parameters exceeds maximum %d", len(params), MaxParams)
	}
	body := make([]byte, 4*len(params))
	for i, p := range params {
		binary.LittleEndian.PutUint32(body[i*4:], p)
	}
	return encodeContainer(TypeCommand, op, txID, body)
}

func encodeData(op uint16, txID uint32, payload []byte) ([]byte, error) {
	return encodeContainer(TypeData, op, txID, payload)
}

func decodeHeader(h []byte) (length uint32, typ, code uint16, txID uint32, err error) {
	if len(h) < HeaderLen {
		return 0, 0, 0, 0, errors.New("ptpusb: container header shorter than 12 bytes")
	}
	length = binary.LittleEndian.Uint32(h[0:4])
	typ = binary.LittleEndian.Uint16(h[4:6])
	code = binary.LittleEndian.Uint16(h[6:8])
	txID = binary.LittleEndian.Uint32(h[8:12])
	if length < HeaderLen {
		return 0, 0, 0, 0, fmt.Errorf("ptpusb: invalid container length %d (< 12)", length)
	}
	return length, typ, code, txID, nil
}

func encodeCancelData(txID uint32) []byte {
	b := make([]byte, 6)
	binary.LittleEndian.PutUint16(b[0:2], CancelCode)
	binary.LittleEndian.PutUint32(b[2:6], txID)
	return b
}

// parseDeviceStatus decodes PIMA Table D.8 Get Device Status data.
func parseDeviceStatus(b []byte) (code uint16, params []uint32, err error) {
	if len(b) < 4 {
		return 0, nil, errors.New("ptpusb: device status response shorter than 4 bytes")
	}
	wlen := int(binary.LittleEndian.Uint16(b[0:2]))
	if wlen < 4 || wlen > len(b) {
		return 0, nil, fmt.Errorf("ptpusb: invalid device status wLength %d (buffer %d)", wlen, len(b))
	}
	code = binary.LittleEndian.Uint16(b[2:4])
	rest := b[4:wlen]
	if len(rest)%4 != 0 {
		return 0, nil, fmt.Errorf("ptpusb: device status parameters not 4-byte aligned (%d bytes)", len(rest))
	}
	params = make([]uint32, len(rest)/4)
	for i := range params {
		params[i] = binary.LittleEndian.Uint32(rest[i*4:])
	}
	return code, params, nil
}

// parseExtendedEventData decodes PIMA Table D.5 Get Extended Event Data.
func parseExtendedEventData(b []byte) (code uint16, txID uint32, params []uint32, err error) {
	if len(b) < 8 {
		return 0, 0, nil, errors.New("ptpusb: extended event data shorter than 8 bytes")
	}
	code = binary.LittleEndian.Uint16(b[0:2])
	txID = binary.LittleEndian.Uint32(b[2:6])
	count := int(binary.LittleEndian.Uint16(b[6:8]))
	off := 8
	params = make([]uint32, 0, count)
	for i := 0; i < count; i++ {
		if off+2 > len(b) {
			return 0, 0, nil, errors.New("ptpusb: truncated extended event parameter size")
		}
		sz := int(binary.LittleEndian.Uint16(b[off : off+2]))
		off += 2
		if sz > len(b)-off {
			return 0, 0, nil, errors.New("ptpusb: truncated extended event parameter value")
		}
		if sz != 4 {
			return 0, 0, nil, fmt.Errorf("ptpusb: unsupported extended event parameter size %d", sz)
		}
		params = append(params, binary.LittleEndian.Uint32(b[off:off+4]))
		off += sz
	}
	return code, txID, params, nil
}
