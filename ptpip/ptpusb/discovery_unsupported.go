//go:build !linux

package ptpusb

import (
	"errors"
	"fmt"
)

// ListUSBDevices reports that sysfs discovery is unavailable off Linux.
func ListUSBDevices(_ ...USBDiscoveryOption) ([]USBDeviceInfo, error) {
	return nil, fmt.Errorf("ptpusb: USB discovery: %w", errors.ErrUnsupported)
}
