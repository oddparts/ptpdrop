package canon

import (
	"context"
	"fmt"
)

const (
	OpKeepDeviceOn     uint16 = 0x911D
	OpBulbStart        uint16 = 0x9125
	OpBulbEnd          uint16 = 0x9126
	OpRemoteReleaseOn  uint16 = 0x9128
	OpRemoteReleaseOff uint16 = 0x9129
	OpDriveLens        uint16 = 0x9155

	RemoteReleaseHalfPress uint32 = 1
	RemoteReleaseFullPress uint32 = 2
	DriveLensReverse       uint32 = 0x8000
)

// RemoteReleaseOn is state-changing; mode 1 half-presses and mode 2 fully presses the shutter.
func (e *EOS) RemoteReleaseOn(ctx context.Context, mode uint32) error {
	_, _, err := e.cli.Execute(ctx, OpRemoteReleaseOn, []uint32{mode, 0}, nil)
	if err != nil {
		return fmt.Errorf("RemoteReleaseOn: %w", err)
	}
	return nil
}

// RemoteReleaseOff is state-changing; mode matches the corresponding press (1 or 2).
func (e *EOS) RemoteReleaseOff(ctx context.Context, mode uint32) error {
	_, _, err := e.cli.Execute(ctx, OpRemoteReleaseOff, []uint32{mode}, nil)
	if err != nil {
		return fmt.Errorf("RemoteReleaseOff: %w", err)
	}
	return nil
}

// BulbStart is state-changing and begins a bulb exposure without parameters.
func (e *EOS) BulbStart(ctx context.Context) error {
	_, _, err := e.cli.Execute(ctx, OpBulbStart, nil, nil)
	if err != nil {
		return fmt.Errorf("BulbStart: %w", err)
	}
	return nil
}

// BulbEnd is state-changing and ends a bulb exposure without parameters.
func (e *EOS) BulbEnd(ctx context.Context) error {
	_, _, err := e.cli.Execute(ctx, OpBulbEnd, nil, nil)
	if err != nil {
		return fmt.Errorf("BulbEnd: %w", err)
	}
	return nil
}

// DriveLens is state-changing; step is the raw lens word (0x8000 selects reverse direction).
func (e *EOS) DriveLens(ctx context.Context, step uint32) error {
	_, _, err := e.cli.Execute(ctx, OpDriveLens, []uint32{step}, nil)
	if err != nil {
		return fmt.Errorf("DriveLens: %w", err)
	}
	return nil
}

// KeepDeviceOn is state-changing and refreshes the camera's inactivity timer.
func (e *EOS) KeepDeviceOn(ctx context.Context) error {
	_, _, err := e.cli.Execute(ctx, OpKeepDeviceOn, nil, nil)
	if err != nil {
		return fmt.Errorf("KeepDeviceOn: %w", err)
	}
	return nil
}
