package canon

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

const (
	OpGetViewFinderData    uint16 = 0x9153
	PropVFOutput           uint32 = 0xD1B0
	PropCaptureDestination uint32 = 0xD11C
	VFOutputLiveView       uint32 = 3
	CaptureDestinationPC   uint32 = 4
	RespCanonNotReady      uint16 = 0xA102
)

// ViewFinderConfig controls property access and whether Start may skip restoration.
// By default Start reads both originals and writes the verified Canon live-view values.
type ViewFinderConfig struct {
	ReadProp    func(context.Context, uint32) (uint32, error)
	WriteProp   func(context.Context, uint32, uint32) error
	SkipRestore bool
}

// ViewFinderFrame holds independently owned raw and JPEG bytes from one response.
type ViewFinderFrame struct {
	Raw  []byte
	JPEG []byte
}

// ViewFinder manages a live-view property session and fetches EOS JPEG frames.
type ViewFinder struct {
	cli      *ptp.Client
	mu       sync.Mutex
	started  bool
	original [2]uint32
	changed  [2]bool
	write    func(context.Context, uint32, uint32) error
}

// NewViewFinder wraps a PTP client without changing camera state.
func NewViewFinder(cli *ptp.Client) *ViewFinder { return &ViewFinder{cli: cli} }

// ViewFinder returns a new live-view controller over the EOS client.
func (e *EOS) ViewFinder() *ViewFinder { return NewViewFinder(e.cli) }

// IsViewFinderNotReady identifies the Canon warmup response, including wrapped errors.
func IsViewFinderNotReady(err error) bool { return ptpip.IsResponseCode(err, RespCanonNotReady) }

// Start is state-changing; it reads both original properties before writing changed live-view values.
// SkipRestore permits writes without a readable original; Stop then cannot restore those writes.
func (v *ViewFinder) Start(ctx context.Context, cfg ViewFinderConfig) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.started {
		return errors.New("viewfinder already started")
	}
	read := cfg.ReadProp
	if read == nil {
		read = func(ctx context.Context, code uint32) (uint32, error) {
			return v.cli.GetDevicePropUint32(ctx, code)
		}
	}
	write := cfg.WriteProp
	if write == nil {
		write = v.writeProperty
	}
	codes := [2]uint32{PropVFOutput, PropCaptureDestination}
	targets := [2]uint32{VFOutputLiveView, CaptureDestinationPC}
	var original [2]uint32
	var known [2]bool
	for i, code := range codes {
		value, err := read(ctx, code)
		if err != nil {
			if !cfg.SkipRestore {
				return fmt.Errorf("read viewfinder property 0x%04x: %w", code, err)
			}
			continue
		}
		original[i], known[i] = value, true
	}
	var changed [2]bool
	for i, code := range codes {
		if known[i] && original[i] == targets[i] {
			continue
		}
		if err := write(ctx, code, targets[i]); err != nil {
			var rollback []error
			for j := i - 1; j >= 0; j-- {
				if changed[j] {
					if restoreErr := write(ctx, codes[j], original[j]); restoreErr != nil {
						rollback = append(rollback, fmt.Errorf("restore property 0x%04x: %w", codes[j], restoreErr))
					}
				}
			}
			return errors.Join(append([]error{fmt.Errorf("set viewfinder property 0x%04x: %w", code, err)}, rollback...)...)
		}
		changed[i] = known[i]
	}
	v.original, v.changed, v.write, v.started = original, changed, write, true
	return nil
}

// Stop is state-changing; it restores every property changed by Start, attempting all restores.
func (v *ViewFinder) Stop(ctx context.Context) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.started {
		return nil
	}
	codes := [2]uint32{PropVFOutput, PropCaptureDestination}
	var errs []error
	for i := len(codes) - 1; i >= 0; i-- {
		if v.changed[i] {
			if err := v.write(ctx, codes[i], v.original[i]); err != nil {
				errs = append(errs, fmt.Errorf("restore viewfinder property 0x%04x: %w", codes[i], err))
			}
		}
	}
	v.changed, v.write, v.started = [2]bool{}, nil, false
	return errors.Join(errs...)
}

// writeProperty is state-changing and sends Canon's length, code, value payload.
func (v *ViewFinder) writeProperty(ctx context.Context, code, value uint32) error {
	data := make([]byte, 12)
	binary.LittleEndian.PutUint32(data, uint32(len(data)))
	binary.LittleEndian.PutUint32(data[4:], code)
	binary.LittleEndian.PutUint32(data[8:], value)
	_, _, err := v.cli.Execute(ctx, OpCanonSetDevicePropValue, nil, data)
	return err
}

// GetFrame fetches a frame from an already active viewfinder; Raw and JPEG are fresh slices.
func (v *ViewFinder) GetFrame(ctx context.Context) (*ViewFinderFrame, error) {
	data, _, err := v.cli.Execute(ctx, OpGetViewFinderData, []uint32{0x200000}, nil)
	if err != nil {
		return nil, fmt.Errorf("GetViewFinderData: %w", err)
	}
	var payload []byte
	if len(data) >= 2 && bytes.Equal(data[:2], []byte{0xff, 0xd8}) {
		payload = data
	} else {
		if len(data) < 8 {
			return nil, fmt.Errorf("viewfinder frame: %w: short header", ptp.ErrMalformedDataset)
		}
		size := binary.LittleEndian.Uint32(data)
		kind := binary.LittleEndian.Uint32(data[4:])
		if kind != 1 || size < 8 || uint64(size) > uint64(len(data)) {
			return nil, fmt.Errorf("viewfinder frame: %w: invalid header", ptp.ErrMalformedDataset)
		}
		payload = data[8:size]
	}
	if len(payload) < 4 || !bytes.Equal(payload[:2], []byte{0xff, 0xd8}) {
		return nil, fmt.Errorf("viewfinder frame: %w: JPEG start missing", ptp.ErrMalformedDataset)
	}
	end := bytes.LastIndex(payload, []byte{0xff, 0xd9})
	if end < 2 {
		return nil, fmt.Errorf("viewfinder frame: %w: JPEG end missing", ptp.ErrMalformedDataset)
	}
	return &ViewFinderFrame{Raw: data, JPEG: append([]byte(nil), payload[:end+2]...)}, nil
}

// WaitForFrame polls the read-only GetFrame operation through Canon warmup and standard busy responses.
// A nonpositive timeout relies on the context deadline; other errors return immediately.
func (v *ViewFinder) WaitForFrame(ctx context.Context, timeout time.Duration) (*ViewFinderFrame, error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("waiting for viewfinder: %w", err)
		}
		frame, err := v.GetFrame(ctx)
		if err == nil {
			return frame, nil
		}
		if !IsViewFinderNotReady(err) && !ptpip.IsResponseCode(err, ptp.RespDeviceBusy) {
			return nil, err
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("waiting for viewfinder: %w", ctx.Err())
		case <-timer.C:
		}
	}
}
