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
	// BatchInfoSupport enables Canon GetObjectInfoEx (0x9109) directory listings.
	BatchInfoSupport bool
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

// OpResult is the response produced by an OpHook.
type OpResult struct {
	Data    []byte
	RParams []uint32
	Code    uint16
	Handled bool
}

// OpHook observes a complete operation, including its data-out payload.
type OpHook func(op uint16, params []uint32, dataIn []byte) OpResult

// Simulator is a stateful simulated camera serving PTP/IP.
type Simulator struct {
	cfg Config

	mu                sync.RWMutex
	nodes             map[string]*node // keyed by normalized slash path, folders and files.
	byHandle          map[uint32]*node
	transferSet       map[uint32]bool
	thumbs            map[uint32][]byte
	props             map[uint16][]byte
	propDescs         map[uint16][]byte
	canonEvents       bool
	canonEventOptions CanonEventOptions
	canonQueue        [][]byte
	viewFinderJPEG    []byte
	viewFinderWarmup  int
	canonRemote       bool
	canonRemoteState  CanonRemoteState
	onOpData          OpHook
	pendingInfo       *ptp.ObjectInfo
	pendingH          uint32

	online      atomic.Bool
	cardPresent atomic.Bool
	busy        atomic.Bool
	batchFail   atomic.Uint32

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
		thumbs:      map[uint32][]byte{},
		props:       map[uint16][]byte{},
		propDescs:   map[uint16][]byte{},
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
		s.queueObjectAddedLocked(ex.handle)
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
	s.queueObjectAddedLocked(h)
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

// SetOnOpData installs a hook that can handle operations after data-out is read.
func (s *Simulator) SetOnOpData(h OpHook) {
	s.mu.Lock()
	s.onOpData = h
	s.mu.Unlock()
}

// SetThumb configures the thumbnail returned for an object handle.
func (s *Simulator) SetThumb(handle uint32, data []byte) {
	s.mu.Lock()
	s.thumbs[handle] = append([]byte(nil), data...)
	s.mu.Unlock()
}

// SetRawProp configures raw bytes returned for a device property value.
func (s *Simulator) SetRawProp(code uint16, value []byte) {
	s.mu.Lock()
	s.props[code] = append([]byte(nil), value...)
	s.mu.Unlock()
}

// SetRawPropDesc configures raw bytes returned for a device property descriptor.
func (s *Simulator) SetRawPropDesc(code uint16, desc []byte) {
	s.mu.Lock()
	s.propDescs[code] = append([]byte(nil), desc...)
	s.mu.Unlock()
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

// SetBatchInfoFailure forces GetObjectInfoEx to reply with code (0 restores normal replies).
func (s *Simulator) SetBatchInfoFailure(code uint16) {
	s.batchFail.Store(uint32(code))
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

const opEOSGetObjectInfoEx uint16 = 0x9109

// formatExifJPEG and formatCanonCR2 are PIMA 15740 Table 14 EXIF/JPEG and Canon's
// vendor-defined RAW CR2 ObjectFormatCode (PIMA 15740 clause 6.2 vendor range 0xB000-0xBFFF).
const (
	formatExifJPEG  uint16 = 0x3801
	formatCanonCR2  uint16 = 0xB103
	formatMPEGMovie uint16 = 0x300B // PIMA 15740 Table 14 MPEG video clip.
)

func fileFormatCode(name string) uint16 {
	switch strings.ToUpper(path.Ext(name)) {
	case ".JPG", ".JPEG":
		return formatExifJPEG
	case ".CR2":
		return formatCanonCR2
	case ".MP4":
		return formatMPEGMovie
	default:
		return formatExifJPEG
	}
}

func isImageFormatCode(format uint16) bool {
	return format == formatExifJPEG || format == formatCanonCR2
}

func (s *Simulator) objectFormatLocked(n *node) uint16 {
	if n.folder {
		return ptp.FormatAssociation
	}
	return fileFormatCode(n.name)
}

func (s *Simulator) objectInfoLocked(n *node) *ptp.ObjectInfo {
	format := s.objectFormatLocked(n)
	assocType := uint16(0)
	name := n.name
	if n.folder {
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
		// PIMA 15740 clause 10.4.7: parent 0 (unused) aggregates all handles, parent
		// 0xFFFFFFFF selects root-of-store children, and an association handle selects
		// direct children of that association only.
		if parent == 0xFFFFFFFF {
			if n.parentH != 0 {
				continue
			}
		} else if parent != 0 {
			if n.parentH != parent {
				continue
			}
		} else if s.cfg.RootOnlyTopLevel && n.parentH != 0 {
			continue
		}
		if format == 0xFFFFFFFF {
			// PIMA 15740 clause 10.4.7: format 0xFFFFFFFF selects image objects only.
			if !isImageFormatCode(s.objectFormatLocked(n)) {
				continue
			}
		} else if format != 0 && uint32(s.objectFormatLocked(n)) != format {
			continue
		}
		out = append(out, n.handle)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func (s *Simulator) deviceInfo() *ptp.DeviceInfo {
	s.mu.RLock()
	fmtSet := map[uint16]bool{formatExifJPEG: true, formatCanonCR2: true}
	for _, n := range s.nodes {
		if !n.folder {
			fmtSet[s.objectFormatLocked(n)] = true
		}
	}
	canonEvents := s.canonEvents
	viewFinder := len(s.viewFinderJPEG) != 0
	canonRemote := s.canonRemote
	s.mu.RUnlock()
	imageFormats := make([]uint16, 0, len(fmtSet))
	for f := range fmtSet {
		imageFormats = append(imageFormats, f)
	}
	sort.Slice(imageFormats, func(i, j int) bool { return imageFormats[i] < imageFormats[j] })
	ops := []uint16{
		ptp.OpGetDeviceInfo, ptp.OpOpenSession, ptp.OpCloseSession, ptp.OpGetStorageIDs,
		ptp.OpGetStorageInfo, ptp.OpGetNumObjects, ptp.OpGetObjectHandles, ptp.OpGetObjectInfo,
		ptp.OpGetObject, ptp.OpGetPartialObject, ptp.OpGetThumb, ptp.OpDeleteObject,
		ptp.OpSendObjectInfo, ptp.OpSendObject, ptp.OpInitiateCapture, ptp.OpSetObjectProtection,
		ptp.OpGetDevicePropDesc, ptp.OpGetDevicePropValue, ptp.OpSetDevicePropValue,
		ptp.OpResetDevicePropValue, 0x9114, 0x9115,
	}
	if s.cfg.BatchInfoSupport {
		ops = append(ops, opEOSGetObjectInfoEx)
	}
	if canonEvents {
		ops = append(ops, opEOSGetEvent)
	}
	if viewFinder {
		ops = append(ops, opEOSGetViewFinderData, opEOSSetDevicePropValue)
	}
	if canonRemote {
		ops = append(ops, opEOSRemoteReleaseOn, opEOSRemoteReleaseOff, opEOSBulbStart, opEOSBulbEnd, opEOSDriveLens, opEOSKeepDeviceOn)
	}
	return &ptp.DeviceInfo{
		StandardVersion:        100,
		VendorExtensionID:      6,
		VendorExtensionVersion: 100,
		VendorExtensionDesc:    "canon",
		OperationsSupported:    ops,
		ImageFormatsSupported:  imageFormats,
		Manufacturer:           s.cfg.Manufacturer,
		Model:                  s.cfg.Model,
		DeviceVersion:          s.cfg.DeviceVer,
		SerialNumber:           s.cfg.Serial,
	}
}
