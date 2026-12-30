//go:build linux

package ptpusb

import (
	"testing"
	"unsafe"
)

func TestUSBFSIoctlConstantsAndStructLayoutMatchLinuxHeader(t *testing.T) {
	var c usbdevfsCtrlTransfer
	var u usbdevfsURB
	if unsafe.Sizeof(c) == 24 {
		if uint64(ioctlUSBCtrl) != 0xc0185500 {
			t.Fatalf("USBDEVFS_CONTROL = %#x", ioctlUSBCtrl)
		}
		if unsafe.Offsetof(c.Data) != 16 {
			t.Fatalf("ctrl data offset = %d", unsafe.Offsetof(c.Data))
		}
	}
	if unsafe.Sizeof(u) == 56 {
		if uint64(ioctlUSBSubmitURB) != 0x8038550a || uint64(ioctlUSBReapND) != 0x4008550d || uint64(ioctlUSBClaim) != 0x8004550f {
			t.Fatalf("urb ioctl mismatch: submit=%#x reapnd=%#x claim=%#x", ioctlUSBSubmitURB, ioctlUSBReapND, ioctlUSBClaim)
		}
		if unsafe.Offsetof(u.Buffer) != 16 || unsafe.Offsetof(u.ActualLength) != 28 || unsafe.Offsetof(u.Usercontext) != 48 {
			t.Fatalf("urb offsets mismatch: buf=%d actual=%d ctx=%d",
				unsafe.Offsetof(u.Buffer), unsafe.Offsetof(u.ActualLength), unsafe.Offsetof(u.Usercontext))
		}
	}
}
