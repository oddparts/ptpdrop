package canon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// AdvertiseConfig configures UPnP/SSDP host presence for camera target lists.
type AdvertiseConfig struct {
	// FriendlyName is shown in the UPnP device description (default "ptpdrop").
	FriendlyName string
	// ModelName is shown in the UPnP model field (default "ptpdrop").
	ModelName string
	// ListenAddr is the HTTP bind address for DeviceDescription.xml (default ":0").
	ListenAddr string
	// SearchTargets are ST values to advertise (default upnp:rootdevice and root-friendly targets).
	SearchTargets []string
}

type advertiser struct {
	cfg     AdvertiseConfig
	cancel  context.CancelFunc
	httpSrv *http.Server
	ln      net.Listener
	send    net.PacketConn
	mcast   *net.UDPConn
	hostIP  string
	uuid    string
	wg      sync.WaitGroup
}

// Advertise starts an SSDP/UPnP host advertisement server until ctx is canceled or Close is called.
func Advertise(ctx context.Context, cfg AdvertiseConfig) (io.Closer, error) {
	if cfg.FriendlyName == "" {
		cfg.FriendlyName = "ptpdrop"
	}
	if cfg.ModelName == "" {
		cfg.ModelName = "ptpdrop"
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = ":0"
	}
	if len(cfg.SearchTargets) == 0 {
		cfg.SearchTargets = []string{"upnp:rootdevice"}
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return nil, fmt.Errorf("advertise HTTP listen: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	a := &advertiser{cfg: cfg, cancel: cancel, ln: ln}
	mux := http.NewServeMux()
	mux.HandleFunc("/DeviceDescription.xml", a.serveDescription)
	a.httpSrv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}

	hostIP, err := outboundIPv4()
	if err != nil {
		_ = ln.Close()
		cancel()
		return nil, err
	}
	a.hostIP = hostIP
	a.uuid = newUUIDString()

	send, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		_ = ln.Close()
		cancel()
		return nil, fmt.Errorf("advertise UDP socket: %w", err)
	}
	a.send = send
	mcast, err := net.ListenMulticastUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900})
	if err != nil {
		_ = send.Close()
		_ = ln.Close()
		cancel()
		return nil, fmt.Errorf("advertise multicast socket: %w", err)
	}
	_ = mcast.SetReadBuffer(256 * 1024)
	a.mcast = mcast

	a.wg.Add(3)
	go func() { defer a.wg.Done(); _ = a.httpSrv.Serve(ln) }()
	go func() { defer a.wg.Done(); a.listenMSearch() }()
	go func() { defer a.wg.Done(); a.notifyLoop(ctx) }()
	return a, nil
}

func (a *advertiser) Close() error {
	a.cancel()
	_ = a.httpSrv.Close()
	_ = a.mcast.Close()
	_ = a.send.Close()
	done := make(chan struct{})
	go func() { a.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
	}
	return nil
}

func (a *advertiser) locationURL() string {
	port := a.ln.Addr().(*net.TCPAddr).Port
	return "http://" + net.JoinHostPort(a.hostIP, fmt.Sprint(port)) + "/DeviceDescription.xml"
}

func (a *advertiser) serveDescription(w http.ResponseWriter, _ *http.Request) {
	port := a.ln.Addr().(*net.TCPAddr).Port
	base := fmt.Sprintf("http://%s", net.JoinHostPort(a.hostIP, fmt.Sprint(port)))
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	_, _ = fmt.Fprintf(w, `<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
<specVersion><major>1</major><minor>0</minor></specVersion>
<URLBase>%s</URLBase>
<device>
<deviceType>urn:schemas-upnp-org:device:Basic:1</deviceType>
<friendlyName>%s</friendlyName>
<manufacturer>ptpdrop</manufacturer>
<modelName>%s</modelName>
<UDN>uuid:%s</UDN>
</device>
</root>
`, base, cfgEscape(a.cfg.FriendlyName), cfgEscape(a.cfg.ModelName), a.uuid)
}

func cfgEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	return r.Replace(s)
}

func (a *advertiser) matchesTarget(st string) bool {
	for _, t := range a.cfg.SearchTargets {
		if strings.EqualFold(t, st) || strings.EqualFold(t, "ssdp:all") {
			return true
		}
	}
	return false
}

func (a *advertiser) listenMSearch() {
	buf := make([]byte, 8192)
	for {
		n, addr, err := a.mcast.ReadFromUDP(buf)
		if err != nil {
			return
		}
		msg := string(buf[:n])
		if !strings.HasPrefix(msg, "M-SEARCH") {
			continue
		}
		var st string
		for _, line := range strings.Split(msg, "\r\n") {
			k, v, ok := strings.Cut(line, ":")
			if ok && strings.EqualFold(strings.TrimSpace(k), "ST") {
				st = strings.TrimSpace(v)
			}
		}
		if st == "" {
			st = "upnp:rootdevice"
		}
		if !a.matchesTarget(st) {
			continue
		}
		usn := "uuid:" + a.uuid
		if st != "upnp:rootdevice" && st != "ssdp:all" {
			usn += "::" + st
		}
		resp := "HTTP/1.1 200 OK\r\n" +
			"CACHE-CONTROL: max-age=1800\r\n" +
			"EXT:\r\n" +
			"LOCATION: " + a.locationURL() + "\r\n" +
			"SERVER: ptpdrop UPnP/1.0\r\n" +
			"ST: " + st + "\r\n" +
			"USN: " + usn + "\r\n\r\n"
		_, _ = a.send.WriteTo([]byte(resp), addr)
	}
}

func (a *advertiser) notifyLoop(ctx context.Context) {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	dst := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	sendNotify := func() {
		for _, st := range a.cfg.SearchTargets {
			if st == "ssdp:all" {
				continue
			}
			usn := "uuid:" + a.uuid
			if st != "upnp:rootdevice" {
				usn += "::" + st
			}
			msg := "NOTIFY * HTTP/1.1\r\n" +
				"HOST: 239.255.255.250:1900\r\n" +
				"CACHE-CONTROL: max-age=1800\r\n" +
				"LOCATION: " + a.locationURL() + "\r\n" +
				"NT: " + st + "\r\n" +
				"NTS: ssdp:alive\r\n" +
				"SERVER: ptpdrop UPnP/1.0\r\n" +
				"USN: " + usn + "\r\n\r\n"
			_, _ = a.send.WriteTo([]byte(msg), dst)
		}
	}
	sendNotify()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sendNotify()
		}
	}
}

func outboundIPv4() (string, error) {
	conn, err := net.Dial("udp4", "239.255.255.250:1900")
	if err == nil {
		defer func() { _ = conn.Close() }()
		if ua, ok := conn.LocalAddr().(*net.UDPAddr); ok && !ua.IP.IsUnspecified() {
			return ua.IP.String(), nil
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return "", fmt.Errorf("no outbound IPv4 for UPnP advertisement: %w", err)
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagLoopback != 0 || iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ipStr := strings.Split(addr.String(), "/")[0]
			ip := net.ParseIP(ipStr)
			if ip != nil && ip.To4() != nil {
				return ip.To4().String(), nil
			}
		}
	}
	return "", fmt.Errorf("no usable IPv4 address for UPnP advertisement")
}

func newUUIDString() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
