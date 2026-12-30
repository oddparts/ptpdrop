// Package ptpsim provides a PTP/IP camera simulator backed by an io/fs.FS filesystem.
package ptpsim

import (
	"hash/fnv"
	"io/fs"
	"net"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing/fstest"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Config configures a simulated Canon camera.
type Config struct {
	Manufacturer string
	Model        string
	DeviceVer    string
	Serial       string
	// FS is the initial card filesystem tree; nil creates an empty in-memory card.
	FS fs.FS
	// AllowedGUIDs restricts which client GUIDs pass bonding; empty accepts all.
	AllowedGUIDs []ptpip.GUID
	// DotZeroDates appends Canon's ".0" suffix to ObjectInfo date strings.
	DotZeroDates bool
	// TransferListSupport enables opcode 0x9408; otherwise it replies OperationNotSupported.
	TransferListSupport bool
	// RootOnlyTopLevel makes parent=0 handle queries return only top-level folders/files.
	RootOnlyTopLevel bool
}

type node struct {
	handle  uint32
	path    string
	name    string
	parentH uint32
	folder  bool
	size    uint64
	mtime   time.Time
	prot    uint16
	data    []byte
	fromFS  fs.FS
	hasData bool
}

// Simulator is a stateful simulated camera serving PTP/IP.
type Simulator struct {
	cfg Config

	mu          sync.RWMutex
	nodes       map[string]*node // keyed by normalized slash path, folders and files.
	byHandle    map[uint32]*node
	transferSet map[uint32]bool

	online      atomic.Bool
	cardPresent atomic.Bool
	busy        atomic.Bool

	connsMu sync.Mutex
	conns   map[netConn]bool
	lnsMu   sync.Mutex
	curLn   net.Listener

	closed    chan struct{}
	closeOnce sync.Once

	startAddr atomic.Value // string.

	sessionsMu sync.Mutex
	sessions   map[uint32]*evSession
	sessionSeq atomic.Uint32

	dropNextBytes  atomic.Int64 // -1 disabled; >=0 drops after N payload bytes on next data response.
	dropBeforeResp atomic.Bool
	dropOffset     atomic.Uint32 // 0xFFFFFFFF means any offset; else only drop on this exact offset  // drop next transfer after EndData before OperationResponse.
	wg             sync.WaitGroup

	// OnOp, when set, runs before handling an operation and may return a PTP response code
	// or dropConn=true to abort the TCP connection without replying.
	OnOp func(op uint16, params []uint32) (respCode uint16, dropConn bool)
	// DripBytes, when >0, caps each TCP write to this many bytes to stress partial reads.
	DripBytes atomic.Int32
}

type evSession struct {
	id uint32
	ev netConn
	mu sync.Mutex
}

// New creates a simulator from cfg.
func New(cfg Config) *Simulator {
	if cfg.Manufacturer == "" {
		cfg.Manufacturer = "Canon Inc."
	}
	if cfg.Model == "" {
		cfg.Model = "Canon EOS 6D Mark II"
	}
	if cfg.DeviceVer == "" {
		cfg.DeviceVer = "1.0.0"
	}
	if cfg.Serial == "" {
		cfg.Serial = "12345678"
	}
	s := &Simulator{
		cfg:         cfg,
		nodes:       map[string]*node{},
		byHandle:    map[uint32]*node{},
		transferSet: map[uint32]bool{},
		conns:       map[netConn]bool{},
		sessions:    map[uint32]*evSession{},
		closed:      make(chan struct{}),
	}
	s.online.Store(true)
	s.cardPresent.Store(true)
	s.dropNextBytes.Store(-1)
	s.dropOffset.Store(0xFFFFFFFF)

	if cfg.FS != nil {
		_ = fs.WalkDir(cfg.FS, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if p == "." || strings.HasPrefix(path.Base(p), ".") {
				return nil
			}
			info, ierr := d.Info()
			if ierr != nil {
				return ierr
			}
			if d.IsDir() {
				s.addFolderLocked(p, info.ModTime())
			} else {
				s.addFileLocked(p, nil, cfg.FS, info.ModTime(), info.Size())
			}
			return nil
		})
	}
	return s
}

// NewMapFS returns a new empty fstest.MapFS for building synthetic cards.
func NewMapFS() fstest.MapFS {
	return fstest.MapFS{}
}

func normPath(p string) string {
	return strings.Trim(path.Clean("/"+p), "/")
}

func handleForPath(p string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(p))
	v := h.Sum32()
	if v == 0 || v >= 0x80000000 {
		v = (v % 0x7FFFFFFE) + 1
	}
	return v
}

func (s *Simulator) uniqueHandleLocked(base uint32, self string) uint32 {
	h := base
	for {
		ex, ok := s.byHandle[h]
		if !ok || ex.path == self {
			return h
		}
		h++
		if h == 0 || h >= 0x80000000 {
			h = 1
		}
	}
}

func (s *Simulator) addFolderLocked(p string, mt time.Time) uint32 {
	p = normPath(p)
	if p == "" {
		return 0
	}
	if ex, ok := s.nodes[p]; ok {
		return ex.handle
	}
	parentP := path.Dir(p)
	if parentP == "." || parentP == "/" {
		parentP = ""
	}
	parentH := uint32(0)
	if parentP != "" {
		parentH = s.addFolderLocked(parentP, mt)
	}
	h := s.uniqueHandleLocked(handleForPath("d:"+p), p)
	n := &node{handle: h, path: p, name: path.Base(p), parentH: parentH, folder: true, mtime: mt}
	s.nodes[p] = n
	s.byHandle[h] = n
	return h
}

func (s *Simulator) addFileLocked(p string, data []byte, fsys fs.FS, mt time.Time, size int64) uint32 {
	p = normPath(p)
	dirP := path.Dir(p)
	parentH := uint32(0)
	if dirP != "." && dirP != "/" {
		parentH = s.addFolderLocked(dirP, mt)
	}
	if ex, ok := s.nodes[p]; ok {
		ex.data = data
		ex.fromFS = fsys
		ex.hasData = data != nil
		ex.size = uint64(len(data))
		if data == nil {
			ex.size = uint64(size)
		}
		ex.mtime = mt
		return ex.handle
	}
	h := s.uniqueHandleLocked(handleForPath("f:"+p), p)
	n := &node{
		handle:  h,
		path:    p,
		name:    path.Base(p),
		parentH: parentH,
		size:    uint64(len(data)),
		mtime:   mt,
		data:    data,
		fromFS:  fsys,
		hasData: data != nil,
	}
	if data == nil {
		n.size = uint64(size)
	}
	s.nodes[p] = n
	s.byHandle[h] = n
	return h
}

// AddFile adds or replaces a file on the simulated card and emits ObjectAdded if connected.
func (s *Simulator) AddFile(p string, data []byte, capture time.Time) uint32 {
	s.mu.Lock()
	h := s.addFileLocked(p, data, nil, capture, int64(len(data)))
	s.mu.Unlock()
	s.broadcastEvent(0x4002, h)
	return h
}

// SetProtection marks an object handle's protection status on the simulated camera.
func (s *Simulator) SetProtection(handle uint32, protected bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n, ok := s.byHandle[handle]; ok {
		if protected {
			n.prot = 1
		} else {
			n.prot = 0
		}
	}
}

// SetTransferList sets the handles returned by GetTransferList.
func (s *Simulator) SetTransferList(handles []uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transferSet = map[uint32]bool{}
	for _, h := range handles {
		s.transferSet[h] = true
	}
}

// SetCardPresent controls whether a storage card is available.
func (s *Simulator) SetCardPresent(present bool) {
	s.cardPresent.Store(present)
}

// DropBeforeResponseOnce drops the next transfer after data completes but before OperationResponse.
func (s *Simulator) DropBeforeResponseOnce() {
	s.dropBeforeResp.Store(true)
}

// SetBusy forces InitFail Busy responses on new connections.
func (s *Simulator) SetBusy(b bool) {
	s.busy.Store(b)
}

// DropPartialAtOffset drops the next GetPartialObject at a specific byte offset after N payload bytes.
func (s *Simulator) DropPartialAtOffset(targetOffset uint32, afterBytes int64) {
	s.dropOffset.Store(targetOffset)
	s.dropNextBytes.Store(afterBytes)
}

// DropNextTransferAfter arranges for the next data transfer to close the socket after N payload bytes.
func (s *Simulator) DropNextTransferAfter(n int64) {
	s.dropOffset.Store(0xFFFFFFFF)
	s.dropNextBytes.Store(n)
}

func (s *Simulator) fileBytes(n *node) ([]byte, error) {
	if n.hasData {
		return n.data, nil
	}
	if n.fromFS != nil {
		return fs.ReadFile(n.fromFS, n.path)
	}
	return nil, nil
}

func dateRaw(t time.Time, dotZero bool) string {
	s := t.Format("20060102T150405")
	if dotZero {
		s += ".0"
	}
	return s
}

func (s *Simulator) objectInfoLocked(n *node) *ptp.ObjectInfo {
	format := uint16(0x3801)
	assocType := uint16(0)
	name := n.name
	if n.folder {
		format = ptp.FormatAssociation
		assocType = ptp.AssocGenericFolder
	}
	return &ptp.ObjectInfo{
		StorageID:           0x00010001,
		Format:              format,
		ProtectionStatus:    n.prot,
		Size:                n.size,
		Parent:              n.parentH,
		AssociationType:     assocType,
		Filename:            name,
		CaptureDateRaw:      dateRaw(n.mtime, s.cfg.DotZeroDates),
		ModificationDateRaw: dateRaw(n.mtime, s.cfg.DotZeroDates),
	}
}

func (s *Simulator) handlesLocked(storageID, format, parent uint32) []uint32 {
	out := []uint32{}
	for _, n := range s.nodes {
		if storageID != 0xFFFFFFFF && storageID != 0x00010001 {
			continue
		}
		// PIMA 15740: parent 0 (root query) and 0xFFFFFFFF (all objects) are unfiltered.
		if parent != 0 && parent != 0xFFFFFFFF {
			if n.parentH != parent {
				continue
			}
		} else if s.cfg.RootOnlyTopLevel && parent != 0xFFFFFFFF {
			if n.parentH != 0 {
				continue
			}
		}
		if format != 0 && format != 0xFFFFFFFF && n.folder != (format == uint32(ptp.FormatAssociation)) {
			continue
		}
		out = append(out, n.handle)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (s *Simulator) deviceInfo() *ptp.DeviceInfo {
	return &ptp.DeviceInfo{
		StandardVersion:        100,
		VendorExtensionID:      6,
		VendorExtensionVersion: 100,
		VendorExtensionDesc:    "canon",
		OperationsSupported: []uint16{
			ptp.OpGetDeviceInfo, ptp.OpOpenSession, ptp.OpCloseSession, ptp.OpGetStorageIDs,
			ptp.OpGetObjectHandles, ptp.OpGetObjectInfo, ptp.OpGetObject, ptp.OpGetPartialObject,
			0x9114, 0x9115,
		},
		ImageFormatsSupported: []uint16{0x3801},
		Manufacturer:          s.cfg.Manufacturer,
		Model:                 s.cfg.Model,
		DeviceVersion:         s.cfg.DeviceVer,
		SerialNumber:          s.cfg.Serial,
	}
}
