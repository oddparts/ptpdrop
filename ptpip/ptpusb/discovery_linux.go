//go:build linux

package ptpusb

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const defaultSysfsUSBRoot = "/sys/bus/usb/devices"

// ListUSBDevices discovers PTP-compatible devices from Linux USB sysfs.
func ListUSBDevices(opts ...USBDiscoveryOption) ([]USBDeviceInfo, error) {
	cfg := USBDiscoveryOptions{DevRoot: "/dev/bus/usb"}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return scanUSBDevices(defaultSysfsUSBRoot, cfg)
}

// OpenUSBDevice opens the sysfs device selected by discovery.
func OpenUSBDevice(info USBDeviceInfo, opts ...Option) (*Conn, error) {
	if info.SysfsPath == "" {
		return nil, errors.New("ptpusb: USB device has no sysfs path")
	}
	return OpenUSB(info.SysfsPath, opts...)
}

func readSysfs(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func readHex(path string) (uint16, error) {
	s, err := readSysfs(path)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseUint(s, 16, 16)
	if err != nil {
		return 0, fmt.Errorf("parse %s: %w", path, err)
	}
	return uint16(v), nil
}

func readDecimal(path string) (uint16, error) {
	s, err := readSysfs(path)
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseUint(s, 10, 16)
	if err != nil {
		return 0, fmt.Errorf("parse %s: %w", path, err)
	}
	return uint16(v), nil
}

func optionalSysfs(dir, name string) (string, error) {
	value, err := readSysfs(filepath.Join(dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return value, nil
}

func interfaceMatches(dir string, cfg USBDiscoveryOptions) (uint8, bool, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		ifaceDir := filepath.Join(dir, entry.Name())
		class, err := readHex(filepath.Join(ifaceDir, "bInterfaceClass"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, false, err
		}
		subclass, err := readHex(filepath.Join(ifaceDir, "bInterfaceSubClass"))
		if err != nil {
			return 0, false, err
		}
		protocol, err := readHex(filepath.Join(ifaceDir, "bInterfaceProtocol"))
		if err != nil {
			return 0, false, err
		}
		match := class == 0x06 && (subclass == 0x01 || cfg.IncludeMTP && subclass == 0x00)
		if cfg.IncludeVendorMTP && class == 0xff && subclass == 0xff && protocol == 0xff {
			match = true
		}
		if !match {
			continue
		}
		n, err := readHex(filepath.Join(ifaceDir, "bInterfaceNumber"))
		if err != nil {
			return 0, false, err
		}
		return uint8(n), true, nil
	}
	return 0, false, nil
}

func scanUSBDevices(root string, cfg USBDiscoveryOptions) ([]USBDeviceInfo, error) {
	if cfg.DevRoot == "" {
		cfg.DevRoot = "/dev/bus/usb"
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("ptpusb: read sysfs root %s: %w", root, err)
	}
	out := make([]USBDeviceInfo, 0)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		vid, err := readHex(filepath.Join(dir, "idVendor"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			// Interface directories and malformed non-device entries are ignored.
			continue
		}
		pid, err := readHex(filepath.Join(dir, "idProduct"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			continue
		}
		if cfg.VID != 0 && cfg.VID != vid || cfg.PID != 0 && cfg.PID != pid {
			continue
		}
		iface, ok, err := interfaceMatches(dir, cfg)
		if err != nil {
			return nil, fmt.Errorf("ptpusb: inspect %s: %w", dir, err)
		}
		if !ok {
			continue
		}
		bus, err := readDecimal(filepath.Join(dir, "busnum"))
		if err != nil {
			return nil, fmt.Errorf("ptpusb: read bus number for %s: %w", dir, err)
		}
		address, err := readDecimal(filepath.Join(dir, "devnum"))
		if err != nil {
			return nil, fmt.Errorf("ptpusb: read device number for %s: %w", dir, err)
		}
		serial, err := optionalSysfs(dir, "serial")
		if err != nil {
			return nil, err
		}
		manufacturer, err := optionalSysfs(dir, "manufacturer")
		if err != nil {
			return nil, err
		}
		product, err := optionalSysfs(dir, "product")
		if err != nil {
			return nil, err
		}
		info := USBDeviceInfo{
			Bus: bus, Address: address,
			DevNode:   filepath.Join(cfg.DevRoot, fmt.Sprintf("%03d", bus), fmt.Sprintf("%03d", address)),
			SysfsPath: dir, VID: vid, PID: pid, Serial: serial,
			Manufacturer: manufacturer, Product: product, InterfaceNumber: iface,
		}
		if cfg.Filter == nil || cfg.Filter(info) {
			out = append(out, info)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Bus != out[j].Bus {
			return out[i].Bus < out[j].Bus
		}
		if out[i].Address != out[j].Address {
			return out[i].Address < out[j].Address
		}
		if out[i].VID != out[j].VID {
			return out[i].VID < out[j].VID
		}
		return out[i].PID < out[j].PID
	})
	return out, nil
}
