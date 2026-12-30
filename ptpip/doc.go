// Package ptpip implements the initiator side of PTP/IP (CIPA DC-X005) over TCP.
//
// Dial performs the two-socket CIPA initialization handshake (command and event
// channels plus the initial Probe round-trip required by Canon bodies), and returns
// a Conn whose Exec method streams PTP operations to an io.Writer. The event
// channel answers peer ProbeRequests automatically and exposes PTP events through
// Events.
package ptpip
