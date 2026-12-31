package ptpusb

// USBDeviceInfo identifies a USB device exposing a PTP-compatible interface.
type USBDeviceInfo struct {
	Bus             uint16
	Address         uint16
	DevNode         string
	SysfsPath       string
	VID             uint16
	PID             uint16
	Serial          string
	Manufacturer    string
	Product         string
	InterfaceNumber uint8
}

// USBDiscoveryOptions controls Linux sysfs discovery.
type USBDiscoveryOptions struct {
	VID              uint16
	PID              uint16
	IncludeMTP       bool
	IncludeVendorMTP bool
	DevRoot          string
	Filter           func(USBDeviceInfo) bool
}

// USBDiscoveryOption configures ListUSBDevices.
type USBDiscoveryOption func(*USBDiscoveryOptions)

// WithUSBVID filters devices by vendor ID.
func WithUSBVID(vid uint16) USBDiscoveryOption {
	return func(o *USBDiscoveryOptions) { o.VID = vid }
}

// WithUSBVIDPID filters devices by vendor and product ID.
func WithUSBVIDPID(vid, pid uint16) USBDiscoveryOption {
	return func(o *USBDiscoveryOptions) { o.VID, o.PID = vid, pid }
}

// WithUSBFilter applies an additional device filter.
func WithUSBFilter(fn func(USBDeviceInfo) bool) USBDiscoveryOption {
	return func(o *USBDiscoveryOptions) { o.Filter = fn }
}

// WithIncludeMTP includes interfaces using the MTP subclass as well as PTP.
func WithIncludeMTP(include bool) USBDiscoveryOption {
	return func(o *USBDiscoveryOptions) { o.IncludeMTP = include }
}

// WithIncludeVendorMTP includes vendor-specific MTP interface descriptors.
func WithIncludeVendorMTP(include bool) USBDiscoveryOption {
	return func(o *USBDiscoveryOptions) { o.IncludeVendorMTP = include }
}
