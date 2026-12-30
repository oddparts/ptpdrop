// Package canon provides Canon-specific PTP/IP constants and session helpers.
package canon

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

const (
	// OpSetRemoteMode enables Canon remote control mode after OpenSession.
	OpSetRemoteMode uint16 = 0x9114
	// OpSetEventMode enables Canon proprietary event reporting after OpenSession.
	OpSetEventMode uint16 = 0x9115
	// OpGetEvent polls Canon EOS events over the command channel.
	OpGetEvent uint16 = 0x9116
	// OpCanonSetDevicePropValue is Canon's vendor property-set opcode.
	OpCanonSetDevicePropValue uint16 = 0x9110
	// PropDateTimeUTC is Canon's UTC clock device property.
	PropDateTimeUTC uint32 = 0xD17C
)

// DefaultFriendlyName matches airnef's handshake friendly name.
const DefaultFriendlyName = "airnef"

// DefaultGUID matches airnef's fixed wire GUID so profiles paired to airnef keep working.
var DefaultGUID = ptpip.GUIDFromPairs(0x7766554433221100, 0x0000000000009988)

// SessionOpts configures OpenSession on a Canon camera.
type SessionOpts struct {
	// SessionID is the PTP session ID passed to OpenSession (default 1).
	SessionID uint32
	// RemoteMode sends SetRemoteMode(1) after OpenSession.
	RemoteMode bool
	// EventMode sends SetEventMode(1) after OpenSession.
	EventMode bool
}

// OpenSession opens a Canon PTP session and applies optional vendor mode settings.
func OpenSession(ctx context.Context, c *ptp.Client, opts SessionOpts) error {
	sid := opts.SessionID
	if sid == 0 {
		sid = 1
	}
	if err := c.OpenSession(ctx, sid); err != nil {
		return fmt.Errorf("OpenSession: %w", err)
	}
	if opts.RemoteMode {
		if _, _, err := c.Execute(ctx, OpSetRemoteMode, []uint32{1}, nil); err != nil {
			return fmt.Errorf("SetRemoteMode: %w", err)
		}
	}
	if opts.EventMode {
		if _, _, err := c.Execute(ctx, OpSetEventMode, []uint32{1}, nil); err != nil {
			return fmt.Errorf("SetEventMode: %w", err)
		}
	}
	return nil
}

// SetClock sets Canon's UTC device clock property (airnef's 12-byte vendor payload).
func SetClock(ctx context.Context, c *ptp.Client, t time.Time) error {
	data := make([]byte, 12)
	binary.LittleEndian.PutUint32(data[0:4], 12)
	binary.LittleEndian.PutUint32(data[4:8], PropDateTimeUTC)
	binary.LittleEndian.PutUint32(data[8:12], uint32(t.Unix()))
	if _, _, err := c.Execute(ctx, OpCanonSetDevicePropValue, nil, data); err != nil {
		return fmt.Errorf("SetClock: %w", err)
	}
	return nil
}

// CanonSSDPTarget is the UPnP service type airnef searches for Canon Wi-Fi cameras.
const CanonSSDPTarget = "urn:schemas-canon-com:service:ICPO-SmartPhoneEOSSystemService:1"

// DiscoverConfig configures SSDP discovery.
type DiscoverConfig struct {
	// Targets are ST values to search for (default: CanonSSDPTarget).
	Targets []string
	// Timeout is how long to listen for M-SEARCH replies (default 2s).
	Timeout time.Duration
}

// FoundCamera is one camera discovered over SSDP.
type FoundCamera struct {
	IP       string
	Location string
	USN      string
}

// Discover sends SSDP M-SEARCH multicasts and collects camera IPs from unicast replies.
func Discover(ctx context.Context, cfg DiscoverConfig) ([]FoundCamera, error) {
	targets := cfg.Targets
	if len(targets) == 0 {
		targets = []string{CanonSSDPTarget}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil, fmt.Errorf("opening SSDP socket: %w", err)
	}
	defer func() { _ = conn.Close() }()

	dst := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	for _, st := range targets {
		msg := "M-SEARCH * HTTP/1.1\r\n" +
			"HOST: 239.255.255.250:1900\r\n" +
			"MAN: \"ssdp:discover\"\r\n" +
			"MX: 1\r\n" +
			"ST: " + st + "\r\n\r\n"
		if _, err := conn.WriteTo([]byte(msg), dst); err != nil {
			return nil, fmt.Errorf("sending M-SEARCH: %w", err)
		}
	}

	deadline := time.Now().Add(timeout)
	seen := map[string]bool{}
	var out []FoundCamera
	buf := make([]byte, 64*1024)
	for {
		if err := ctx.Err(); err != nil {
			return out, nil
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			break
		}
		_ = conn.SetReadDeadline(time.Now().Add(rem))
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				break
			}
			return nil, fmt.Errorf("reading SSDP reply: %w", err)
		}
		fc, ok := parseSSDPReply(buf[:n])
		if ok && !seen[fc.IP] {
			seen[fc.IP] = true
			out = append(out, fc)
		}
	}
	return out, nil
}

func parseSSDPReply(b []byte) (FoundCamera, bool) {
	br := bufio.NewReader(strings.NewReader(string(b)))
	var loc, usn string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "location":
			loc = strings.TrimSpace(v)
		case "usn":
			usn = strings.TrimSpace(v)
		}
	}
	if loc == "" {
		return FoundCamera{}, false
	}
	u, err := url.Parse(loc)
	if err != nil || u.Hostname() == "" {
		return FoundCamera{}, false
	}
	return FoundCamera{IP: u.Hostname(), Location: loc, USN: usn}, true
}
