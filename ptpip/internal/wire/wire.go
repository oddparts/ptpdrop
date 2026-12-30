// Package wire implements the PTP/IP packet framing from CIPA DC-X005.
package wire

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"unicode/utf16"
)

const (
	// HeaderSize is the byte length of the Length and PacketType header fields.
	HeaderSize = 8
	// MaxPacketSize bounds accepted frame sizes so a corrupt length cannot exhaust memory.
	MaxPacketSize uint32 = 64 << 20

	PktInitCommandRequest uint32 = 1
	PktInitCommandAck     uint32 = 2
	PktInitEventRequest   uint32 = 3
	PktInitEventAck       uint32 = 4
	PktInitFail           uint32 = 5
	PktOperationRequest   uint32 = 6
	PktOperationResponse  uint32 = 7
	PktEvent              uint32 = 8
	PktStartData          uint32 = 9
	PktData               uint32 = 10
	PktCancel             uint32 = 11
	PktEndData            uint32 = 12
	PktProbeRequest       uint32 = 13
	PktProbeResponse      uint32 = 14
)

const (
	PhaseNoDataOrIn uint32 = 1
	PhaseDataOut    uint32 = 2
	PhaseUnknown    uint32 = 3
)

const (
	FailRejectedInitiator uint32 = 1
	FailBusy              uint32 = 2
	FailUnspecified       uint32 = 3
)

const ProtocolVersion1_0 uint32 = 0x00010000

// ErrInvalidPacket reports malformed packet lengths, fields or encodings.
var ErrInvalidPacket = errors.New("invalid PTP/IP packet")

// WriteAll writes the full buffer, treating short writes without error as failures.
func WriteAll(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if n > 0 {
			b = b[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
	}
	return nil
}

// WritePacket frames and writes one packet whose body starts after the 8-byte header.
func WritePacket(w io.Writer, pktType uint32, body []byte) error {
	if uint64(len(body))+HeaderSize > uint64(MaxPacketSize) {
		return fmt.Errorf("%w: packet body too large (%d bytes)", ErrInvalidPacket, len(body))
	}
	frame := make([]byte, HeaderSize+len(body))
	binary.LittleEndian.PutUint32(frame[0:4], uint32(len(frame)))
	binary.LittleEndian.PutUint32(frame[4:8], pktType)
	copy(frame[8:], body)
	return WriteAll(w, frame)
}

// ReadPacket reads one complete framed packet and returns its type and body after the header.
func ReadPacket(r io.Reader, maxSize uint32) (uint32, []byte, error) {
	if maxSize == 0 || maxSize > MaxPacketSize {
		maxSize = MaxPacketSize
	}
	var hdr [HeaderSize]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	total := binary.LittleEndian.Uint32(hdr[0:4])
	if total < HeaderSize {
		return 0, nil, fmt.Errorf("%w: length %d smaller than header", ErrInvalidPacket, total)
	}
	if total > maxSize {
		return 0, nil, fmt.Errorf("%w: length %d exceeds max %d", ErrInvalidPacket, total, maxSize)
	}
	body := make([]byte, int(total-HeaderSize))
	if _, err := io.ReadFull(r, body); err != nil {
		return 0, nil, fmt.Errorf("%w: reading body: %w", ErrInvalidPacket, err)
	}
	return binary.LittleEndian.Uint32(hdr[4:8]), body, nil
}

func encodeUTF16Z(s string) []byte {
	u := utf16.Encode([]rune(s))
	buf := make([]byte, (len(u)+1)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(buf[i*2:i*2+2], v)
	}
	return buf
}

func decodeUTF16Z(b []byte) (string, int, error) {
	for off := 0; off+2 <= len(b); off += 2 {
		if binary.LittleEndian.Uint16(b[off:off+2]) == 0 {
			u := make([]uint16, off/2)
			for i := range u {
				u[i] = binary.LittleEndian.Uint16(b[i*2 : i*2+2])
			}
			return string(utf16.Decode(u)), off + 2, nil
		}
	}
	return "", 0, fmt.Errorf("%w: unterminated UTF-16 string", ErrInvalidPacket)
}

// EncodeInitCommandRequest encodes the Initiator GUID, friendly name and version body.
func EncodeInitCommandRequest(guid [16]byte, name string, version uint32) ([]byte, error) {
	if err := checkFriendlyName(name); err != nil {
		return nil, err
	}
	nameB := encodeUTF16Z(name)
	out := make([]byte, 16+len(nameB)+4)
	copy(out[0:16], guid[:])
	copy(out[16:16+len(nameB)], nameB)
	binary.LittleEndian.PutUint32(out[16+len(nameB):], version)
	return out, nil
}

func checkFriendlyName(name string) error {
	for _, r := range name {
		if r == 0 {
			return fmt.Errorf("%w: friendly name contains NUL", ErrInvalidPacket)
		}
	}
	if len(utf16.Encode([]rune(name))) > 39 {
		return fmt.Errorf("%w: friendly name exceeds 39 UTF-16 code units", ErrInvalidPacket)
	}
	return nil
}

// DecodeInitCommandRequest parses an InitCommandRequest packet body.
func DecodeInitCommandRequest(body []byte) ([16]byte, string, uint32, error) {
	var guid [16]byte
	if len(body) < 22 {
		return guid, "", 0, fmt.Errorf("%w: InitCommandRequest too short (%d)", ErrInvalidPacket, len(body))
	}
	copy(guid[:], body[0:16])
	name, used, err := decodeUTF16Z(body[16:])
	if err != nil {
		return guid, "", 0, err
	}
	verOff := 16 + used
	if verOff+4 != len(body) {
		return guid, "", 0, fmt.Errorf("%w: InitCommandRequest version offset mismatch", ErrInvalidPacket)
	}
	return guid, name, binary.LittleEndian.Uint32(body[verOff:]), nil
}

// EncodeInitCommandAck encodes session ID, responder GUID, name and version body.
func EncodeInitCommandAck(sessionID uint32, guid [16]byte, name string, version uint32) ([]byte, error) {
	if err := checkFriendlyName(name); err != nil {
		return nil, err
	}
	nameB := encodeUTF16Z(name)
	out := make([]byte, 20+len(nameB)+4)
	binary.LittleEndian.PutUint32(out[0:4], sessionID)
	copy(out[4:20], guid[:])
	copy(out[20:20+len(nameB)], nameB)
	binary.LittleEndian.PutUint32(out[20+len(nameB):], version)
	return out, nil
}

// DecodeInitCommandAck parses an InitCommandAck packet body.
func DecodeInitCommandAck(body []byte) (uint32, [16]byte, string, uint32, error) {
	var guid [16]byte
	if len(body) < 26 {
		return 0, guid, "", 0, fmt.Errorf("%w: InitCommandAck too short (%d)", ErrInvalidPacket, len(body))
	}
	sessionID := binary.LittleEndian.Uint32(body[0:4])
	copy(guid[:], body[4:20])
	name, used, err := decodeUTF16Z(body[20:])
	if err != nil {
		return 0, guid, "", 0, err
	}
	verOff := 20 + used
	if verOff+4 != len(body) {
		return 0, guid, "", 0, fmt.Errorf("%w: InitCommandAck version offset mismatch", ErrInvalidPacket)
	}
	return sessionID, guid, name, binary.LittleEndian.Uint32(body[verOff:]), nil
}

// EncodeUint32Body encodes a single uint32 packet field body (e.g. InitEventRequest, InitFail).
func EncodeUint32Body(v uint32) []byte {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, v)
	return b
}

// DecodeUint32Body decodes a packet body consisting of one uint32 field.
func DecodeUint32Body(b []byte) (uint32, error) {
	if len(b) != 4 {
		return 0, fmt.Errorf("%w: expected 4-byte body, got %d", ErrInvalidPacket, len(b))
	}
	return binary.LittleEndian.Uint32(b), nil
}

// EncodeOpRequest encodes DataPhaseInfo, opcode, transaction ID and u32 parameters.
func EncodeOpRequest(phase uint32, op uint16, txID uint32, params []uint32) []byte {
	out := make([]byte, 10+4*len(params))
	binary.LittleEndian.PutUint32(out[0:4], phase)
	binary.LittleEndian.PutUint16(out[4:6], op)
	binary.LittleEndian.PutUint32(out[6:10], txID)
	for i, p := range params {
		binary.LittleEndian.PutUint32(out[10+i*4:14+i*4], p)
	}
	return out
}

// DecodeOpRequest decodes an OperationRequest body.
func DecodeOpRequest(b []byte) (phase uint32, op uint16, txID uint32, params []uint32, err error) {
	if len(b) < 10 || (len(b)-10)%4 != 0 {
		return 0, 0, 0, nil, fmt.Errorf("%w: OperationRequest length %d", ErrInvalidPacket, len(b))
	}
	phase = binary.LittleEndian.Uint32(b[0:4])
	op = binary.LittleEndian.Uint16(b[4:6])
	txID = binary.LittleEndian.Uint32(b[6:10])
	n := (len(b) - 10) / 4
	params = make([]uint32, n)
	for i := 0; i < n; i++ {
		params[i] = binary.LittleEndian.Uint32(b[10+i*4 : 14+i*4])
	}
	return phase, op, txID, params, nil
}

// EncodeOpResponse encodes response code, transaction ID and u32 response parameters.
func EncodeOpResponse(code uint16, txID uint32, params []uint32) []byte {
	out := make([]byte, 6+4*len(params))
	binary.LittleEndian.PutUint16(out[0:2], code)
	binary.LittleEndian.PutUint32(out[2:6], txID)
	for i, p := range params {
		binary.LittleEndian.PutUint32(out[6+i*4:10+i*4], p)
	}
	return out
}

// DecodeOpResponse decodes an OperationResponse body.
func DecodeOpResponse(b []byte) (code uint16, txID uint32, params []uint32, err error) {
	if len(b) < 6 || (len(b)-6)%4 != 0 {
		return 0, 0, nil, fmt.Errorf("%w: OperationResponse length %d", ErrInvalidPacket, len(b))
	}
	code = binary.LittleEndian.Uint16(b[0:2])
	txID = binary.LittleEndian.Uint32(b[2:6])
	n := (len(b) - 6) / 4
	params = make([]uint32, n)
	for i := 0; i < n; i++ {
		params[i] = binary.LittleEndian.Uint32(b[6+i*4 : 10+i*4])
	}
	return code, txID, params, nil
}

// EncodeStartData encodes transaction ID and 64-bit TotalDataLength.
func EncodeStartData(txID uint32, total uint64) []byte {
	out := make([]byte, 12)
	binary.LittleEndian.PutUint32(out[0:4], txID)
	binary.LittleEndian.PutUint64(out[4:12], total)
	return out
}

// DecodeStartData decodes transaction ID and 64-bit TotalDataLength.
func DecodeStartData(b []byte) (uint32, uint64, error) {
	if len(b) != 12 {
		return 0, 0, fmt.Errorf("%w: StartData length %d", ErrInvalidPacket, len(b))
	}
	return binary.LittleEndian.Uint32(b[0:4]), binary.LittleEndian.Uint64(b[4:12]), nil
}

// EncodeDataPacket encodes transaction ID followed by optional data payload.
func EncodeDataPacket(txID uint32, payload []byte) []byte {
	out := make([]byte, 4+len(payload))
	binary.LittleEndian.PutUint32(out[0:4], txID)
	copy(out[4:], payload)
	return out
}

// DecodeDataPacket decodes transaction ID and remaining payload bytes.
func DecodeDataPacket(b []byte) (uint32, []byte, error) {
	if len(b) < 4 {
		return 0, nil, fmt.Errorf("%w: data packet shorter than txID", ErrInvalidPacket)
	}
	return binary.LittleEndian.Uint32(b[0:4]), b[4:], nil
}

// EncodeEvent encodes EventCode, TransactionID and up to 3 event parameters.
func EncodeEvent(code uint16, txID uint32, params []uint32) []byte {
	out := make([]byte, 6+4*len(params))
	binary.LittleEndian.PutUint16(out[0:2], code)
	binary.LittleEndian.PutUint32(out[2:6], txID)
	for i, p := range params {
		binary.LittleEndian.PutUint32(out[6+i*4:10+i*4], p)
	}
	return out
}

// DecodeEvent decodes an Event packet body.
func DecodeEvent(b []byte) (code uint16, txID uint32, params []uint32, err error) {
	if len(b) < 6 || (len(b)-6)%4 != 0 {
		return 0, 0, nil, fmt.Errorf("%w: Event length %d", ErrInvalidPacket, len(b))
	}
	code = binary.LittleEndian.Uint16(b[0:2])
	txID = binary.LittleEndian.Uint32(b[2:6])
	n := (len(b) - 6) / 4
	params = make([]uint32, n)
	for i := 0; i < n; i++ {
		params[i] = binary.LittleEndian.Uint32(b[6+i*4 : 10+i*4])
	}
	return code, txID, params, nil
}
