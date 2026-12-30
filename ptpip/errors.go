package ptpip

import (
	"errors"
	"fmt"
)

// InitFailError is returned when the responder rejects transport initialization.
type InitFailError struct {
	Reason uint32
}

func (e *InitFailError) Error() string {
	switch e.Reason {
	case 1:
		return "PTP/IP init failed: initiator rejected / not paired (reason 1)"
	case 2:
		return "PTP/IP init failed: responder busy (reason 2)"
	default:
		return fmt.Sprintf("PTP/IP init failed (reason %d)", e.Reason)
	}
}

// IsRejected reports a pairing/bonding rejection that needs user pairing on the camera.
func (e *InitFailError) IsRejected() bool {
	return e.Reason == 1
}

// IsBusy reports a temporary capacity rejection that can be retried later.
func (e *InitFailError) IsBusy() bool {
	return e.Reason == 2
}

// ResponseError is a non-success PTP OperationResponse returned by the camera.
type ResponseError struct {
	Op     uint16
	Code   uint16
	Params []uint32
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("PTP operation 0x%04x failed: response 0x%04x (%s) params=%v", e.Op, e.Code, ResponseCodeName(e.Code), e.Params)
}

// ResponseCodeName returns a human-readable name for common PTP response codes.
func ResponseCodeName(code uint16) string {
	switch code {
	case 0x2001:
		return "OK"
	case 0x2002:
		return "GeneralError"
	case 0x2003:
		return "SessionNotOpen"
	case 0x2004:
		return "InvalidTransactionID"
	case 0x2005:
		return "OperationNotSupported"
	case 0x2009:
		return "InvalidObjectHandle"
	case 0x2013:
		return "StoreNotAvailable"
	case 0x2019:
		return "DeviceBusy"
	case 0x201E:
		return "SessionAlreadyOpen"
	default:
		return "vendor/unknown"
	}
}

// IsResponseCode reports whether err wraps a ResponseError with the given code.
func IsResponseCode(err error, code uint16) bool {
	var re *ResponseError
	if errors.As(err, &re) {
		return re.Code == code
	}
	return false
}

// ProtocolError reports a framing or sequence violation by the peer.
type ProtocolError struct {
	Msg string
}

func (e *ProtocolError) Error() string {
	return "PTP/IP protocol error: " + e.Msg
}
