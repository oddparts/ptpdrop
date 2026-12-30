//go:build linux

package ptpusb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// Linux usbfs ioctl definitions (include/uapi/linux/usbdevice_fs.h, asm-generic ioctl encoding).
const (
	iocDirWrite = 1
	iocDirRead  = 2

	urbTypeInterrupt uint8 = 1
	urbTypeBulk      uint8 = 3
)

type usbdevfsCtrlTransfer struct {
	RequestType uint8
	Request     uint8
	Value       uint16
	Index       uint16
	Length      uint16
	Timeout     uint32
	Data        uintptr
}

type usbdevfsURB struct {
	Type            uint8
	Endpoint        uint8
	Status          int32
	Flags           uint32
	Buffer          uintptr
	BufferLength    int32
	ActualLength    int32
	StartFrame      int32
	NumberOfPackets uint32
	ErrorCount      int32
	Signr           uint32
	Usercontext     uintptr
}

func iocNum(dir uintptr, nr, size uintptr) uintptr {
	return (dir << 30) | (size << 16) | (uintptr('U') << 8) | nr
}

var (
	ioctlUSBCtrl      = iocNum(3, 0, unsafe.Sizeof(usbdevfsCtrlTransfer{}))
	ioctlUSBSubmitURB = iocNum(iocDirRead, 10, unsafe.Sizeof(usbdevfsURB{}))
	ioctlUSBReapND    = iocNum(iocDirWrite, 13, unsafe.Sizeof(uintptr(0)))
	ioctlUSBDiscard   = iocNum(0, 11, 0)
	ioctlUSBClaim     = iocNum(iocDirRead, 15, 4)
	ioctlUSBRelease   = iocNum(iocDirRead, 16, 4)
	ioctlUSBClearHalt = iocNum(iocDirRead, 21, 4)
)

func doIoctl(fd uintptr, req uintptr, arg unsafe.Pointer) (uintptr, error) {
	r1, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	if errno != 0 {
		return r1, errno
	}
	return r1, nil
}

type urbResult struct {
	actual int32
	status int32
}

type urbSlot struct {
	urb usbdevfsURB
	buf []byte
	pin runtime.Pinner
	ch  chan urbResult
}

type usbfsPipe struct {
	f          *os.File
	fd         uintptr
	ifaceNum   uint32
	bulkInEP   uint8
	bulkOutEP  uint8
	intEP      uint8
	closed     atomic.Bool
	closeCh    chan struct{}
	subMu      sync.Mutex
	ctrlMu     sync.Mutex
	pendingMu  sync.Mutex
	pending    map[uintptr]*urbSlot
	reaperDone chan struct{}
}

func (p *usbfsPipe) BulkOut(ctx context.Context, b []byte) (int, error) {
	return p.submit(ctx, p.bulkOutEP, urbTypeBulk, b, 0)
}

func (p *usbfsPipe) BulkIn(ctx context.Context, b []byte) (int, error) {
	return p.submit(ctx, p.bulkInEP, urbTypeBulk, b, 0)
}

func (p *usbfsPipe) InterruptIn(ctx context.Context, b []byte) (int, error) {
	return p.submit(ctx, p.intEP, urbTypeInterrupt, b, 0)
}

func (p *usbfsPipe) submit(ctx context.Context, ep uint8, typ uint8, b []byte, flags uint32) (int, error) {
	if p.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s := &urbSlot{buf: b, ch: make(chan urbResult, 1)}
	s.urb.Type = typ
	s.urb.Endpoint = ep
	s.urb.Flags = flags
	s.urb.BufferLength = int32(len(b))
	s.pin.Pin(&s.urb)
	if len(b) > 0 {
		s.urb.Buffer = uintptr(unsafe.Pointer(unsafe.SliceData(b)))
		s.pin.Pin(unsafe.SliceData(b))
	}
	key := uintptr(unsafe.Pointer(&s.urb))

	p.subMu.Lock()
	if p.closed.Load() {
		p.subMu.Unlock()
		s.pin.Unpin()
		return 0, io.ErrClosedPipe
	}
	p.pendingMu.Lock()
	p.pending[key] = s
	p.pendingMu.Unlock()
	if _, err := doIoctl(p.fd, ioctlUSBSubmitURB, unsafe.Pointer(&s.urb)); err != nil {
		p.pendingMu.Lock()
		delete(p.pending, key)
		p.pendingMu.Unlock()
		p.subMu.Unlock()
		s.pin.Unpin()
		return 0, err
	}
	p.subMu.Unlock()

	select {
	case r := <-s.ch:
		if r.status < 0 {
			return int(r.actual), syscall.Errno(-r.status)
		}
		return int(r.actual), nil
	case <-ctx.Done():
		// Cancel URB in kernel and wait for reaper so kernel never writes into freed buffer.
		_, _ = doIoctl(p.fd, ioctlUSBDiscard, unsafe.Pointer(&s.urb))
		select {
		case <-s.ch:
		case <-time.After(2 * time.Second):
		}
		return 0, ctx.Err()
	case <-p.closeCh:
		select {
		case <-s.ch:
		case <-time.After(2 * time.Second):
		}
		return 0, io.ErrClosedPipe
	}
}

func (p *usbfsPipe) Control(ctx context.Context, req ControlRequest, data []byte) (int, error) {
	p.ctrlMu.Lock()
	defer p.ctrlMu.Unlock()
	if p.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	timeout := uint32(2000)
	if dl, ok := ctx.Deadline(); ok {
		ms := time.Until(dl).Milliseconds()
		if ms <= 0 {
			return 0, ctx.Err()
		}
		if ms < int64(timeout) {
			timeout = uint32(ms)
		}
	}
	t := usbdevfsCtrlTransfer{
		RequestType: req.RequestType,
		Request:     req.Request,
		Value:       req.Value,
		Index:       req.Index,
		Length:      req.Length,
		Timeout:     timeout,
	}
	if len(data) > 0 {
		t.Data = uintptr(unsafe.Pointer(unsafe.SliceData(data)))
	}
	r1, err := doIoctl(p.fd, ioctlUSBCtrl, unsafe.Pointer(&t))
	if err != nil {
		return 0, err
	}
	return int(r1), nil
}

func (p *usbfsPipe) ClearHalt(ep uint8) error {
	v := uint32(ep)
	_, err := doIoctl(p.fd, ioctlUSBClearHalt, unsafe.Pointer(&v))
	return err
}

func (p *usbfsPipe) Close() error {
	if p.closed.CompareAndSwap(false, true) {
		close(p.closeCh)
		v := p.ifaceNum
		_, _ = doIoctl(p.fd, ioctlUSBRelease, unsafe.Pointer(&v))
		_ = p.f.Close()
		select {
		case <-p.reaperDone:
		case <-time.After(2 * time.Second):
		}
	}
	return nil
}

func (p *usbfsPipe) reaperLoop() {
	defer close(p.reaperDone)
	for !p.closed.Load() {
		var uptr uintptr
		_, err := doIoctl(p.fd, ioctlUSBReapND, unsafe.Pointer(&uptr))
		if err != nil {
			if p.closed.Load() {
				return
			}
			if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EINTR) {
				time.Sleep(2 * time.Millisecond)
				continue
			}
			// EIO on disconnected device: wait briefly and continue until Close.
			time.Sleep(10 * time.Millisecond)
			continue
		}
		if uptr == 0 {
			continue
		}
		p.pendingMu.Lock()
		s, ok := p.pending[uptr]
		if ok {
			delete(p.pending, uptr)
		}
		p.pendingMu.Unlock()
		if !ok {
			continue
		}
		res := urbResult{actual: s.urb.ActualLength, status: s.urb.Status}
		s.pin.Unpin()
		s.ch <- res
	}
}

// OpenUSB discovers the Still Image interface in a sysfs USB device directory
// (e.g. /sys/bus/usb/devices/1-4), claims it via Linux usbfs, and opens a PTP transport.
func OpenUSB(sysfsDir string, opts ...Option) (*Conn, error) {
	raw, err := os.ReadFile(sysfsDir + "/descriptors")
	if err != nil {
		return nil, fmt.Errorf("ptpusb: read sysfs descriptors: %w", err)
	}
	iface, err := ParseStillImageInterface(raw)
	if err != nil {
		return nil, err
	}
	bus, err := readSmallInt(sysfsDir + "/busnum")
	if err != nil {
		return nil, err
	}
	dev, err := readSmallInt(sysfsDir + "/devnum")
	if err != nil {
		return nil, err
	}
	devPath := fmt.Sprintf("/dev/bus/usb/%03d/%03d", bus, dev)
	f, err := os.OpenFile(devPath, os.O_RDWR, 0)
	if err != nil {
		return nil, fmt.Errorf("ptpusb: open %s: %w", devPath, err)
	}
	ifaceNum := uint32(iface.InterfaceNumber)
	if _, err := doIoctl(f.Fd(), ioctlUSBClaim, unsafe.Pointer(&ifaceNum)); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("ptpusb: claim interface %d: %w", iface.InterfaceNumber, err)
	}

	p := &usbfsPipe{
		f:          f,
		fd:         f.Fd(),
		ifaceNum:   uint32(iface.InterfaceNumber),
		bulkInEP:   iface.BulkIn,
		bulkOutEP:  iface.BulkOut,
		intEP:      iface.InterruptIn,
		closeCh:    make(chan struct{}),
		pending:    make(map[uintptr]*urbSlot),
		reaperDone: make(chan struct{}),
	}
	go p.reaperLoop()

	baseOpts := []Option{
		WithInterfaceNumber(uint16(iface.InterfaceNumber)),
		WithEndpoints(iface.BulkIn, iface.BulkOut),
	}
	if iface.BulkInMaxPacket > 0 {
		baseOpts = append(baseOpts, WithMaxPacketSize(int(iface.BulkInMaxPacket)))
	}
	allOpts := append(baseOpts, opts...)
	conn, err := Open(p, allOpts...)
	if err != nil {
		_ = p.Close()
		return nil, err
	}
	return conn, nil
}

func readSmallInt(path string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("ptpusb: read %s: %w", path, err)
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, fmt.Errorf("ptpusb: parse %s: %w", path, err)
	}
	return v, nil
}
