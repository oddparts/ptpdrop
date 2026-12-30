package ptpip

// CIPA DC-X005 PTP/IP packet type codes (Length uint32 + PacketType uint32 header).
type PacketType = uint32

const (
	PacketInitCommandRequest PacketType = 1
	PacketInitCommandAck     PacketType = 2
	PacketInitEventRequest   PacketType = 3
	PacketInitEventAck       PacketType = 4
	PacketInitFail           PacketType = 5
	PacketOperationRequest   PacketType = 6
	PacketOperationResponse  PacketType = 7
	PacketEvent              PacketType = 8
	PacketStartData          PacketType = 9
	PacketData               PacketType = 10
	PacketCancel             PacketType = 11
	PacketEndData            PacketType = 12
	PacketProbeRequest       PacketType = 13
	PacketProbeResponse      PacketType = 14
)

// ProtocolVersion1_0 is CIPA DC-X005 version 1.0 (0x00010000).
const ProtocolVersion1_0 uint32 = 0x00010000

// DataPhase values for OperationRequest DataPhaseInfo.
type DataPhase = uint32

const (
	DataPhaseNoDataOrIn DataPhase = 1
	DataPhaseDataOut    DataPhase = 2
	DataPhaseUnknown    DataPhase = 3
)

// FailReason values carried in an InitFail packet body.
type FailReason = uint32

const (
	FailRejectedInitiator FailReason = 1
	FailBusy              FailReason = 2
	FailUnspecified       FailReason = 3
)
