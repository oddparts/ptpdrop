package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"oddparts.dev/ptpdrop/internal/config"
	"oddparts.dev/ptpdrop/internal/manager"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// ProbeOptions configures a read-only capability report.
type ProbeOptions struct {
	ConfigPath   string
	Camera       string
	Capabilities bool
	SampleHandle uint32
	Timeout      time.Duration
}

// ProbeCapabilities reads camera capabilities without creating destination files or ledger rows.
func ProbeCapabilities(ctx context.Context, opts ProbeOptions, out, _ io.Writer) error {
	if !opts.Capabilities {
		return errors.New("only --capabilities probe is supported")
	}
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(opts.Camera) == "" {
		return errors.New("--camera NAME is required")
	}
	cam := cfg.CameraByName(opts.Camera)
	if cam == nil {
		return fmt.Errorf("unknown camera %q in config", opts.Camera)
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	lock, err := manager.AcquireCameraLock(cfg.StateDir, cam.Name, false)
	if err != nil {
		if errors.Is(err, manager.ErrLockHeld) {
			return fmt.Errorf("camera %s is managed by running ptpdrop run — stop the daemon before probing", cam.Name)
		}
		return fmt.Errorf("acquire camera lock: %w", err)
	}
	defer func() { _ = lock.Close() }()

	conn, err := ptpip.Dial(ctx, cam.Addr(),
		ptpip.WithGUID(cam.GUID),
		ptpip.WithFriendlyName(canon.DefaultFriendlyName),
		ptpip.WithIOTimeout(15*time.Second),
	)
	if err != nil {
		return fmt.Errorf("connect camera: %w", err)
	}
	defer func() { _ = conn.Close() }()
	cli := ptp.NewClient(conn)
	if _, err := cli.GetDeviceInfo(ctx); err != nil {
		return fmt.Errorf("GetDeviceInfo before session: %w", err)
	}
	// Unlike live listing, probing never applies configured remote/event mode settings.
	if err := canon.OpenSession(ctx, cli, canon.SessionOpts{SessionID: conn.SessionID()}); err != nil {
		return err
	}
	defer func() {
		closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer closeCancel()
		_ = cli.CloseSession(closeCtx)
	}()
	report, err := canon.ProbeCapabilities(ctx, cli, canon.CapabilitiesOptions{
		SampleHandle: opts.SampleHandle, AutoPickHandle: opts.SampleHandle == 0,
	})
	if err != nil {
		return fmt.Errorf("probe camera: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("probe camera: %w", err)
	}
	return json.NewEncoder(out).Encode(report)
}
