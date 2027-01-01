// Package config loads and validates TOML configuration for ptpdrop.
package config

import (
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	"oddparts.dev/ptpdrop/internal/layout"
	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/canon"
)

const (
	ModeAll        = "all"
	ModeProtected  = "protected"
	ModeCameraList = "camera_list"
	ModeManual     = "manual"
)

var (
	nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	extRe  = regexp.MustCompile(`^[A-Z0-9]+$`)
)

// Config is the root TOML configuration.
type Config struct {
	StateDir string       `toml:"state_dir"`
	Web      WebConfig    `toml:"web"`
	Notify   NotifyConfig `toml:"notify"`
	Cameras  []Camera     `toml:"cameras"`
}

// WebConfig configures the HTTP dashboard and API listener.
type WebConfig struct {
	Listen   string `toml:"listen"`
	BasePath string `toml:"base_path"`
}

// NotifyConfig configures batch notifications.
type NotifyConfig struct {
	NtfyURL     string        `toml:"ntfy_url"`
	QuietPeriod time.Duration `toml:"quiet_period"`
}

// Camera configures one camera's download behavior.
type Camera struct {
	Name             string     `toml:"name"`
	IP               string     `toml:"ip"`
	Dir              string     `toml:"dir"`
	Extensions       []string   `toml:"extensions"`
	Mode             string     `toml:"mode"`
	Layout           string     `toml:"layout"`
	DirTemplate      string     `toml:"dir_template"`
	FilenameTemplate string     `toml:"filename_template"`
	Folders          []string   `toml:"folders"`
	GUID             ptpip.GUID `toml:"guid"`
	RemoteMode       bool       `toml:"remote_mode"`
	EventMode        bool       `toml:"event_mode"`
	Advertise        bool       `toml:"advertise"`
	// ChunkedDownload opts into resumable GetPartialObject chunks instead of whole GetObject streams.
	ChunkedDownload bool          `toml:"chunked_download"`
	PollInterval    time.Duration `toml:"poll_interval"`
	ChunkSize       uint32        `toml:"chunk_size"`

	// Templates is the precompiled layout template set, populated by Validate.
	Templates *layout.Templates `toml:"-"`
}

// EffectivePollInterval returns the camera's poll interval, defaulting to 15 seconds.
func (c *Camera) EffectivePollInterval() time.Duration {
	if c.PollInterval == 0 {
		return 15 * time.Second
	}
	return c.PollInterval
}

// EffectiveChunkSize returns the partial-download chunk size, defaulting to 128 KiB.
func (c *Camera) EffectiveChunkSize() uint32 {
	if c.ChunkSize == 0 {
		return 128 << 10
	}
	return c.ChunkSize
}

// Addr returns the PTP/IP dial address ip:15740 for the camera.
func (c *Camera) Addr() string {
	return net.JoinHostPort(c.IP, strconv.Itoa(ptpip.DefaultPort))
}

// Load reads and validates a TOML config file from disk.
func Load(filePath string) (*Config, error) {
	b, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("reading config file: %w", err)
	}
	return Parse(b)
}

// Parse decodes and validates TOML bytes.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return nil, fmt.Errorf("decoding TOML: %w", err)
	}
	if undec := md.Undecoded(); len(undec) > 0 {
		names := make([]string, len(undec))
		for i, k := range undec {
			names[i] = k.String()
		}
		return nil, fmt.Errorf("unknown config keys: %s", strings.Join(names, ", "))
	}
	if err := cfg.applyDefaultsAndValidate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyDefaultsAndValidate() error {
	c.StateDir = strings.TrimSpace(c.StateDir)
	if c.StateDir == "" || filepath.Clean(c.StateDir) == string(filepath.Separator) {
		return fmt.Errorf("state_dir must be a non-root directory path")
	}
	if c.Web.Listen == "" {
		c.Web.Listen = "127.0.0.1:8787"
	}
	_, portStr, err := net.SplitHostPort(c.Web.Listen)
	if err != nil {
		return fmt.Errorf("web.listen %q is not valid host:port: %w", c.Web.Listen, err)
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("web.listen port %q out of range", portStr)
	}
	bp := strings.TrimSpace(c.Web.BasePath)
	if bp != "" {
		if !strings.HasPrefix(bp, "/") {
			return fmt.Errorf("web.base_path %q must start with '/'", bp)
		}
		bp = path.Clean(bp)
		if bp == "/" {
			bp = ""
		} else if strings.Contains(bp, "..") {
			return fmt.Errorf("web.base_path %q must not contain '..'", bp)
		}
	}
	c.Web.BasePath = bp

	if c.Notify.QuietPeriod == 0 {
		c.Notify.QuietPeriod = 15 * time.Second
	}
	if c.Notify.QuietPeriod < 0 || c.Notify.QuietPeriod > time.Hour {
		return fmt.Errorf("notify.quiet_period must be between 0 and 1h")
	}
	if c.Notify.NtfyURL != "" {
		u, err := url.Parse(c.Notify.NtfyURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("notify.ntfy_url %q must be an http or https URL", c.Notify.NtfyURL)
		}
	}

	if len(c.Cameras) == 0 {
		return fmt.Errorf("at least one [[cameras]] entry is required")
	}
	names := map[string]bool{}
	ips := map[string]bool{}
	for i := range c.Cameras {
		cam := &c.Cameras[i]
		if !nameRe.MatchString(cam.Name) {
			return fmt.Errorf("cameras[%d] invalid name %q (letters, digits, '-', '_' starting with alphanumeric)", i, cam.Name)
		}
		if names[cam.Name] {
			return fmt.Errorf("duplicate camera name %q", cam.Name)
		}
		names[cam.Name] = true

		cam.IP = strings.TrimSpace(cam.IP)
		if strings.EqualFold(cam.IP, "auto") {
			if len(c.Cameras) > 1 {
				return fmt.Errorf("camera %q uses ip = \"auto\" (SSDP); allowed only when exactly one camera is configured", cam.Name)
			}
			cam.IP = "auto"
		} else if _, err := netip.ParseAddr(cam.IP); err != nil {
			return fmt.Errorf("camera %q has invalid ip %q (expected IPv4/IPv6 literal or 'auto'): %w", cam.Name, cam.IP, err)
		}
		if ips[cam.IP] {
			return fmt.Errorf("duplicate camera ip %q", cam.IP)
		}
		ips[cam.IP] = true

		cam.Dir = strings.TrimSpace(cam.Dir)
		if cam.Dir == "" {
			return fmt.Errorf("camera %q requires non-empty dir", cam.Name)
		}
		cam.Dir = filepath.Clean(cam.Dir)

		if cam.PollInterval < 0 || (cam.PollInterval > 0 && cam.PollInterval < 2*time.Second) || cam.PollInterval > 30*time.Minute {
			return fmt.Errorf("camera %q poll_interval must be 0 or between 2s and 30m", cam.Name)
		}
		if cam.ChunkSize != 0 && (cam.ChunkSize < 16384 || cam.ChunkSize > 4194304 || cam.ChunkSize%1024 != 0) {
			return fmt.Errorf("camera %q chunk_size must be 0 or 16384..4194304 in multiples of 1024", cam.Name)
		}

		if cam.Mode == "" {
			cam.Mode = ModeAll
		}
		switch cam.Mode {
		case ModeAll, ModeProtected, ModeCameraList, ModeManual:
		default:
			return fmt.Errorf("camera %q invalid mode %q (use all, protected, camera_list, manual)", cam.Name, cam.Mode)
		}
		if cam.Layout == "" {
			cam.Layout = "flat"
		}
		if cam.Layout != "custom" && !layout.IsPreset(cam.Layout) {
			return fmt.Errorf("camera %q invalid layout %q", cam.Name, cam.Layout)
		}
		tmpls, err := layout.Compile(cam.Layout, cam.DirTemplate, cam.FilenameTemplate)
		if err != nil {
			return fmt.Errorf("camera %q layout templates: %w", cam.Name, err)
		}
		cam.Templates = tmpls

		if len(cam.Extensions) == 0 {
			cam.Extensions = []string{".CR2", ".JPG", ".MP4"}
		}
		normExt := make([]string, 0, len(cam.Extensions))
		seenExt := map[string]bool{}
		for _, e := range cam.Extensions {
			u := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(e), "."))
			if !extRe.MatchString(u) {
				return fmt.Errorf("camera %q invalid extension %q (expected e.g. '.CR2' or '.JPG')", cam.Name, e)
			}
			d := "." + u
			if !seenExt[d] {
				seenExt[d] = true
				normExt = append(normExt, d)
			}
		}
		cam.Extensions = normExt
		if cam.GUID.IsZero() {
			cam.GUID = canon.DefaultGUID
		}
	}
	return nil
}

// CameraByName returns a pointer to the named camera config, or nil if not found.
func (c *Config) CameraByName(name string) *Camera {
	for i := range c.Cameras {
		if c.Cameras[i].Name == name {
			return &c.Cameras[i]
		}
	}
	return nil
}

// DefaultFriendlyName returns airnef's default friendly name for session handshakes.
func DefaultFriendlyName() string {
	return canon.DefaultFriendlyName
}
