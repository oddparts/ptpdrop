// Package ptpip implements the initiator side of PTP/IP (CIPA DC-X005) over TCP
// using only the Go standard library.
//
// Dial opens the Data/Command and Event TCP channels, exchanges
// InitCommandRequest/InitCommandAck and InitEventRequest/InitEventAck, and by
// default performs the initial ProbeRequest/ProbeResponse round-trip on the event
// socket expected by Canon bodies. Pass WithInitialProbe(false) for PTP/IP
// responders that do not implement probe.
//
// Common options:
//   - WithGUID and WithFriendlyName: initiator identity in InitCommandRequest
//     (canon.DefaultGUID and canon.DefaultFriendlyName match airnef pairing).
//   - WithInitialProbe: disable the initial event-socket probe on non-Canon devices.
//   - WithDialTimeout and WithIOTimeout: TCP connect and per-operation idle limits.
//   - WithDialer: custom net.Conn dialing (for example through a tunnel or proxy).
//   - WithLogger: structured logging via log/slog (discarded by default).
//
// Once connected, Exec runs a PTP transaction and streams any Data-In payload to an
// io.Writer, ExecStream sends a large Data-Out payload from an io.Reader without
// buffering the whole object in memory, and ExecBytes collects Data-In into a slice.
// The event channel answers peer ProbeRequests automatically and delivers PTP
// events (Code, TransactionID, Params) on Events(); events that arrive while the
// 64-slot buffer is full are dropped and counted by DroppedEvents(). LastTransactionID
// reports the most recently allocated transaction ID, and CancelTransaction sends a
// CIPA Cancel packet on both TCP connections per DC-X005 §2.7.1.
//
// Related packages in module oddparts.dev/ptpdrop/ptpip:
//   - ptp: ISO 15740 datasets, standard operations and Client over ptp.Transporter.
//   - canon: Canon EOS vendor operations, airnef identity defaults, session helpers
//     and SSDP/UPnP discovery and advertisement.
//   - ptpusb: PIMA 15740 USB transport with a Linux usbfs backend (OpenUSB) and a
//     pluggable Device interface for custom or non-Linux USB stacks.
//   - ptpsim: in-process PTP/IP camera simulator for downstream integration tests.
package ptpip
