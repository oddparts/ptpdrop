//go:build linux

package ptpusb

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFixture(t *testing.T, path, value string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanUSBDevicesFixture(t *testing.T) {
	root := t.TempDir()
	dev := filepath.Join(root, "1-1")
	writeFixture(t, filepath.Join(dev, "idVendor"), "04a9\n")
	writeFixture(t, filepath.Join(dev, "idProduct"), "32b4\n")
	writeFixture(t, filepath.Join(dev, "busnum"), "1\n")
	writeFixture(t, filepath.Join(dev, "devnum"), "7\n")
	writeFixture(t, filepath.Join(dev, "manufacturer"), "Canon\n")
	iface := filepath.Join(dev, "1-1:1.0")
	writeFixture(t, filepath.Join(iface, "bInterfaceClass"), "06\n")
	writeFixture(t, filepath.Join(iface, "bInterfaceSubClass"), "01\n")
	writeFixture(t, filepath.Join(iface, "bInterfaceProtocol"), "00\n")
	writeFixture(t, filepath.Join(iface, "bInterfaceNumber"), "00\n")
	writeFixture(t, filepath.Join(root, "1-1:1.0", "idVendor"), "04a9\n")
	writeFixture(t, filepath.Join(root, "1-2", "idVendor"), "1d6b\n")
	writeFixture(t, filepath.Join(root, "1-2", "idProduct"), "0002\n")
	writeFixture(t, filepath.Join(root, "1-2", "busnum"), "1\n")
	writeFixture(t, filepath.Join(root, "1-2", "devnum"), "1\n")
	writeFixture(t, filepath.Join(root, "1-2", "1-2:1.0", "bInterfaceClass"), "09\n")
	writeFixture(t, filepath.Join(root, "1-2", "1-2:1.0", "bInterfaceSubClass"), "00\n")
	writeFixture(t, filepath.Join(root, "1-2", "1-2:1.0", "bInterfaceProtocol"), "00\n")
	writeFixture(t, filepath.Join(root, "1-2", "1-2:1.0", "bInterfaceNumber"), "00\n")

	got, err := scanUSBDevices(root, USBDiscoveryOptions{DevRoot: "/dev/test"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].VID != 0x04a9 || got[0].InterfaceNumber != 0 || got[0].DevNode != "/dev/test/001/007" {
		t.Fatalf("unexpected discovery result: %+v", got)
	}
}
