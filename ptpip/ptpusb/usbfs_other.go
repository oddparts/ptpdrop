//go:build !linux

package ptpusb

import "errors"

// OpenUSB is only supported on Linux via usbfs. Use Open with a custom Device elsewhere.
func OpenUSB(_ string, _ ...Option) (*Conn, error) {
	return nil, errors.New("ptpusb: native USB transport is supported on Linux (usbfs); pass a custom Device on this platform")
}
