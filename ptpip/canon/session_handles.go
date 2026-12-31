package canon

import (
	"context"
	"fmt"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Profile selects the connection prelude used after opening a Canon session.
type Profile string

const (
	ProfileAirnefTransfer Profile = "airnef-transfer"
	ProfileUSB            Profile = "usb"
	ProfileEOSUtility     Profile = "eos-utility"
	ProfileSmartphone     Profile = "smartphone"
)

// OpenParam returns the recommended PTP session identifier for the profile.
func (p Profile) OpenParam() uint32 {
	if p == ProfileSmartphone {
		return 0x41
	}
	return 1
}

// String returns the stable profile name; an empty profile is the safe transfer profile.
func (p Profile) String() string {
	if p == "" {
		return string(ProfileAirnefTransfer)
	}
	return string(p)
}

// Validate rejects unknown profiles before any camera I/O.
func (p Profile) Validate() error {
	switch p {
	case "", ProfileAirnefTransfer, ProfileUSB, ProfileEOSUtility, ProfileSmartphone:
		return nil
	default:
		return fmt.Errorf("unknown Canon profile %q", p)
	}
}

// Init applies the explicitly documented Canon mode prelude.
func (p Profile) Init(ctx context.Context, cli *ptp.Client) error {
	if err := p.Validate(); err != nil {
		return err
	}
	switch p {
	case ProfileEOSUtility:
		if _, _, err := cli.Execute(ctx, OpSetRemoteMode, []uint32{1}, nil); err != nil {
			return fmt.Errorf("SetRemoteMode: %w", err)
		}
		if _, _, err := cli.Execute(ctx, OpSetEventMode, []uint32{1}, nil); err != nil {
			return fmt.Errorf("SetEventMode: %w", err)
		}
	case ProfileSmartphone:
		if _, _, err := cli.Execute(ctx, OpSetRemoteMode, []uint32{0x15}, nil); err != nil {
			return fmt.Errorf("SetRemoteMode: %w", err)
		}
		if _, _, err := cli.Execute(ctx, OpSetEventMode, []uint32{2}, nil); err != nil {
			return fmt.Errorf("SetEventMode: %w", err)
		}
	}
	return nil
}

// CloseTeardown performs no unverified vendor teardown operations.
func (p Profile) CloseTeardown(context.Context, *ptp.Client) error { return nil }

// SessionContext owns one client and presents typed Canon dialect handles.
type SessionContext struct {
	cli     *ptp.Client
	profile Profile
}

// Session is the shared Canon session wrapper.
type Session = SessionContext

// NewSession creates a wrapper without performing I/O.
func NewSession(cli *ptp.Client, profile Profile) *Session {
	return &SessionContext{cli: cli, profile: profile}
}

// OpenProfileSession opens a PTP session and applies profile initialization.
func OpenProfileSession(ctx context.Context, cli *ptp.Client, profile Profile) (*Session, error) {
	if err := profile.Validate(); err != nil {
		return nil, err
	}
	if err := cli.OpenSession(ctx, profile.OpenParam()); err != nil {
		return nil, fmt.Errorf("OpenSession: %w", err)
	}
	if err := profile.Init(ctx, cli); err != nil {
		_ = cli.CloseSession(ctx)
		return nil, err
	}
	return NewSession(cli, profile), nil
}

// Client returns the shared underlying PTP client.
func (s *SessionContext) Client() *ptp.Client { return s.cli }

// Profile returns the profile used to initialize the session.
func (s *SessionContext) Profile() Profile { return s.profile }

// EOS returns an EOS dialect handle over the same client.
func (s *SessionContext) EOS() *EOS { return &EOS{cli: s.cli} }

// PowerShot returns a PowerShot dialect handle over the same client.
func (s *SessionContext) PowerShot() *PowerShot { return &PowerShot{cli: s.cli} }

// Close applies teardown and closes the underlying PTP session.
func (s *SessionContext) Close(ctx context.Context) error {
	if err := s.profile.CloseTeardown(ctx, s.cli); err != nil {
		return err
	}
	return s.cli.CloseSession(ctx)
}

// EOS is a Canon EOS operation handle.
type EOS struct{ cli *ptp.Client }

// Client returns the shared client.
func (e *EOS) Client() *ptp.Client { return e.cli }

// GetObjectInfoEx delegates the verified EOS batch decoder.
func (e *EOS) GetObjectInfoEx(ctx context.Context, storageID, folderHandle, maxBytes uint32) ([]EOSDirEntry, error) {
	return GetEOSObjectInfoEx(ctx, e.cli, storageID, folderHandle, maxBytes)
}

// GetObjectInfo returns standard object metadata.
func (e *EOS) GetObjectInfo(ctx context.Context, handle uint32) (*ptp.ObjectInfo, error) {
	return e.cli.GetObjectInfo(ctx, handle)
}

// PowerShot is a Canon PowerShot operation handle.
type PowerShot struct{ cli *ptp.Client }

// Client returns the shared client.
func (p *PowerShot) Client() *ptp.Client { return p.cli }

// GetObjectInfoExRaw sends PowerShot 0x9021 and returns its unparsed payload.
// PowerShot record layouts vary between bodies, so this method deliberately does not parse them.
func (p *PowerShot) GetObjectInfoExRaw(ctx context.Context, folderHandle uint32) ([]byte, error) {
	data, _, err := p.cli.Execute(ctx, 0x9021, []uint32{folderHandle}, nil)
	return data, err
}

// GetObjectInfo returns standard object metadata.
func (p *PowerShot) GetObjectInfo(ctx context.Context, handle uint32) (*ptp.ObjectInfo, error) {
	return p.cli.GetObjectInfo(ctx, handle)
}
