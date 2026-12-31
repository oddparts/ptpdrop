// Package ptpfs exposes a read-only PTP storage as an io/fs filesystem.
package ptpfs

import (
	"bytes"
	"context"
	"fmt"
	"io"
	stdfs "io/fs"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
	"oddparts.dev/ptpdrop/ptpip/ptpcat"
)

// Options configures a filesystem snapshot and its object read windows.
type Options struct {
	StorageID             uint32
	RootHandle            uint32
	EnumerateOpts         ptpcat.Options
	SmallFileBufThreshold int64
	ReadChunkSize         uint32
}

type node struct {
	name, path string
	info       ptp.ObjectInfo
	handle     uint32
	dir        bool
	children   []string
}

// FS is a read-only, snapshot-indexed camera filesystem.
type FS struct {
	cli   *ptp.Client
	opts  Options
	ctx   context.Context
	mu    sync.RWMutex
	nodes map[string]node
}

// New builds an initial metadata snapshot.
func New(ctx context.Context, cli *ptp.Client, opts *Options) (*FS, error) {
	var cfg Options
	if opts != nil {
		cfg = *opts
		cfg.EnumerateOpts = opts.EnumerateOpts
	}
	if cfg.SmallFileBufThreshold <= 0 {
		cfg.SmallFileBufThreshold = 1 << 20
	}
	if cfg.ReadChunkSize == 0 {
		cfg.ReadChunkSize = 256 << 10
	}
	if cfg.StorageID != 0 {
		cfg.EnumerateOpts.StorageID = cfg.StorageID
	}
	f := &FS{cli: cli, opts: cfg, ctx: context.Background()}
	if err := f.Invalidate(ctx); err != nil {
		return nil, err
	}
	return f, nil
}

// Invalidate atomically replaces the metadata snapshot. Existing open files retain
// their resolved handle and size, while later opens observe the new generation.
func (f *FS) Invalidate(ctx context.Context) error {
	result, err := ptpcat.Enumerate(ctx, f.cli, f.opts.EnumerateOpts)
	if err != nil {
		return err
	}
	nodes := buildNodes(result.Entries)
	if f.opts.RootHandle != 0 {
		nodes = restrictToRoot(nodes, f.opts.RootHandle)
	}
	f.mu.Lock()
	f.nodes = nodes
	f.mu.Unlock()
	return nil
}

// Open opens a regular object or directory using io/fs path rules.
func (f *FS) Open(name string) (stdfs.File, error) {
	if !stdfs.ValidPath(name) {
		return nil, pathErr("open", name, stdfs.ErrInvalid)
	}
	f.mu.RLock()
	n, ok := f.nodes[name]
	if name == "." {
		n, ok = f.nodes["."]
	}
	f.mu.RUnlock()
	if !ok {
		return nil, pathErr("open", name, stdfs.ErrNotExist)
	}
	if n.dir {
		return &dirFile{fs: f, node: n}, nil
	}
	return &file{fs: f, node: n, ctx: f.ctx}, nil
}

// ReadDir returns directory entries sorted by filename.
func (f *FS) ReadDir(name string) ([]stdfs.DirEntry, error) {
	if !stdfs.ValidPath(name) {
		return nil, pathErr("readdir", name, stdfs.ErrInvalid)
	}
	f.mu.RLock()
	n, ok := f.nodes[name]
	f.mu.RUnlock()
	if !ok {
		return nil, pathErr("readdir", name, stdfs.ErrNotExist)
	}
	if !n.dir {
		return nil, pathErr("readdir", name, stdfs.ErrInvalid)
	}
	return f.dirEntries(n), nil
}

// Stat returns snapshot metadata for a path.
func (f *FS) Stat(name string) (stdfs.FileInfo, error) {
	if !stdfs.ValidPath(name) {
		return nil, pathErr("stat", name, stdfs.ErrInvalid)
	}
	f.mu.RLock()
	n, ok := f.nodes[name]
	f.mu.RUnlock()
	if !ok {
		return nil, pathErr("stat", name, stdfs.ErrNotExist)
	}
	return info{node: n}, nil
}

// ReadFile reads one regular object, bounded by the small-file threshold.
func (f *FS) ReadFile(name string) ([]byte, error) {
	opened, err := f.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = opened.Close() }()
	st, err := opened.Stat()
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return nil, pathErr("readfile", name, stdfs.ErrInvalid)
	}
	return io.ReadAll(opened)
}

func (f *FS) dirEntries(n node) []stdfs.DirEntry {
	out := make([]stdfs.DirEntry, 0, len(n.children))
	for _, name := range n.children {
		f.mu.RLock()
		child, ok := f.nodes[join(n.path, name)]
		f.mu.RUnlock()
		if ok {
			out = append(out, dirEntry{info: info{node: child}})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

type dirEntry struct{ info info }

func (d dirEntry) Name() string                  { return d.info.Name() }
func (d dirEntry) IsDir() bool                   { return d.info.IsDir() }
func (d dirEntry) Type() stdfs.FileMode          { return d.info.Mode().Type() }
func (d dirEntry) Info() (stdfs.FileInfo, error) { return d.info, nil }

type info struct{ node node }

func (i info) Name() string {
	if i.node.path == "." {
		return "."
	}
	return i.node.name
}

func (i info) Size() int64 {
	if i.node.dir {
		return 0
	}
	return int64(i.node.info.Size)
}

func (i info) Mode() stdfs.FileMode {
	if i.node.dir {
		return stdfs.ModeDir | 0o555
	}
	return 0o444
}

func (i info) ModTime() time.Time {
	t, err := i.node.info.CaptureTime(time.Local)
	if err != nil {
		return time.Time{}
	}
	return t
}
func (i info) IsDir() bool { return i.node.dir }
func (i info) Sys() any    { return nil }

type dirFile struct {
	fs     *FS
	node   node
	mu     sync.Mutex
	pos    int
	closed bool
}

func (d *dirFile) Close() error { d.mu.Lock(); defer d.mu.Unlock(); d.closed = true; return nil }
func (d *dirFile) Stat() (stdfs.FileInfo, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, stdfs.ErrClosed
	}
	return info{node: d.node}, nil
}

func (d *dirFile) Read([]byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return 0, stdfs.ErrClosed
	}
	return 0, pathErr("read", d.node.path, stdfs.ErrInvalid)
}

func (d *dirFile) ReadDir(n int) ([]stdfs.DirEntry, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, stdfs.ErrClosed
	}
	all := d.fs.dirEntries(d.node)
	if n <= 0 {
		if d.pos >= len(all) {
			return []stdfs.DirEntry{}, nil
		}
		out := all[d.pos:]
		d.pos = len(all)
		return out, nil
	}
	if d.pos >= len(all) {
		return nil, io.EOF
	}
	end := d.pos + n
	if end > len(all) {
		end = len(all)
	}
	out := all[d.pos:end]
	d.pos = end
	if len(out) < n {
		return out, io.EOF
	}
	return out, nil
}

type file struct {
	fs       *FS
	node     node
	ctx      context.Context
	mu       sync.Mutex
	pos      int64
	closed   bool
	buf      []byte
	loaded   bool
	winStart uint64
	winData  []byte
}

func (f *file) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	f.buf = nil
	f.winData = nil
	return nil
}

func (f *file) Stat() (stdfs.FileInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil, stdfs.ErrClosed
	}
	return info{node: f.node}, nil
}

func (f *file) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, stdfs.ErrClosed
	}
	n, err := f.readAtLocked(p, f.pos)
	f.pos += int64(n)
	return n, err
}

func (f *file) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, stdfs.ErrClosed
	}
	if off < 0 {
		return 0, pathErr("readat", f.node.path, stdfs.ErrInvalid)
	}
	return f.readAtLocked(p, off)
}

func (f *file) Seek(offset int64, whence int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, stdfs.ErrClosed
	}
	var base int64
	switch whence {
	case io.SeekStart:
	case io.SeekCurrent:
		base = f.pos
	case io.SeekEnd:
		base = int64(f.node.info.Size)
	default:
		return 0, pathErr("seek", f.node.path, stdfs.ErrInvalid)
	}
	next := base + offset
	if next < 0 {
		return 0, pathErr("seek", f.node.path, stdfs.ErrInvalid)
	}
	f.pos = next
	return next, nil
}

func (f *file) readAtLocked(p []byte, off int64) (int, error) {
	if off >= int64(f.node.info.Size) {
		return 0, io.EOF
	}
	want := len(p)
	if want == 0 {
		return 0, nil
	}
	remain := int64(f.node.info.Size) - off
	if int64(want) > remain {
		want = int(remain)
	}
	var n int
	var err error
	if int64(f.node.info.Size) <= f.fs.opts.SmallFileBufThreshold {
		n, err = f.readSmall(p[:want], uint64(off))
	} else {
		n, err = f.readLarge(p[:want], uint64(off))
	}
	if err != nil {
		return n, err
	}
	if int64(n)+off >= int64(f.node.info.Size) && n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (f *file) readSmall(p []byte, off uint64) (int, error) {
	if !f.loaded {
		var b bytes.Buffer
		n, err := f.fs.cli.GetObject(f.ctx, f.node.handle, &b)
		if err != nil {
			if ptpip.IsResponseCode(err, ptp.RespInvalidObjectHandle) {
				return 0, pathErr("read", f.node.path, stdfs.ErrNotExist)
			}
			return 0, err
		}
		if n != int64(b.Len()) || n != int64(f.node.info.Size) {
			return 0, io.ErrUnexpectedEOF
		}
		f.buf = b.Bytes()
		f.loaded = true
	}
	start := int(off)
	end := start + len(p)
	if end > len(f.buf) {
		end = len(f.buf)
	}
	n := copy(p, f.buf[start:end])
	return n, nil
}

func (f *file) readLarge(p []byte, off uint64) (int, error) {
	chunk := uint64(f.fs.opts.ReadChunkSize)
	if chunk == 0 {
		chunk = 256 << 10
	}
	req := uint64(len(p))
	if req > chunk {
		req = chunk
	}
	if off < f.winStart || off >= f.winStart+uint64(len(f.winData)) {
		data, _, err := f.fs.cli.Execute(f.ctx, ptp.OpGetPartialObject, []uint32{f.node.handle, uint32(off), uint32(req)}, nil)
		if err != nil {
			if ptpip.IsResponseCode(err, ptp.RespInvalidObjectHandle) {
				return 0, pathErr("read", f.node.path, stdfs.ErrNotExist)
			}
			return 0, err
		}
		f.winStart = off
		f.winData = data
	}
	start := off - f.winStart
	n := copy(p, f.winData[start:])
	if n == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	return n, nil
}

func restrictToRoot(nodes map[string]node, handle uint32) map[string]node {
	rootPath := ""
	for p, n := range nodes {
		if n.handle == handle {
			rootPath = p
			break
		}
	}
	if rootPath == "" {
		return map[string]node{".": {path: ".", dir: true, name: "."}}
	}
	out := map[string]node{".": {path: ".", dir: true, name: "."}}
	prefix := rootPath + "/"
	for p, n := range nodes {
		if p == rootPath || !strings.HasPrefix(p, prefix) {
			continue
		}
		rel := strings.TrimPrefix(p, prefix)
		n.path, n.name = rel, path.Base(rel)
		out[rel] = n
	}
	for p, n := range out {
		if !n.dir {
			continue
		}
		for child := range out {
			if child == p {
				continue
			}
			rest := child
			if p != "." {
				if !strings.HasPrefix(child, p+"/") {
					continue
				}
				rest = strings.TrimPrefix(child, p+"/")
			}
			if !strings.Contains(rest, "/") {
				n.children = append(n.children, rest)
			}
		}
		sort.Strings(n.children)
		out[p] = n
	}
	return out
}

func buildNodes(entries []ptpcat.Entry) map[string]node {
	byHandle := make(map[uint32]ptpcat.Entry, len(entries))
	children := make(map[uint32][]uint32)
	for _, e := range entries {
		byHandle[e.Handle] = e
		children[e.Info.Parent] = append(children[e.Info.Parent], e.Handle)
	}
	for parent := range children {
		sort.Slice(children[parent], func(i, j int) bool { return children[parent][i] < children[parent][j] })
	}
	names := make(map[uint32]string)
	for parent, hs := range children {
		used := map[string]int{}
		for _, h := range hs {
			base := safeName(byHandle[h].Info.Filename, h)
			used[base]++
			if used[base] > 1 {
				base = withSuffix(base, used[base])
			}
			names[h] = base
		}
		_ = parent
	}
	paths := map[uint32]string{}
	var makePath func(uint32, map[uint32]bool) string
	makePath = func(h uint32, seen map[uint32]bool) string {
		if p, ok := paths[h]; ok {
			return p
		}
		if seen[h] {
			return ""
		}
		seen[h] = true
		e := byHandle[h]
		if e.Info.Parent == 0 || byHandle[e.Info.Parent].Handle == 0 {
			paths[h] = names[h]
			return paths[h]
		}
		parent := makePath(e.Info.Parent, seen)
		if parent == "" {
			paths[h] = names[h]
		} else {
			paths[h] = parent + "/" + names[h]
		}
		return paths[h]
	}
	nodes := map[string]node{".": {path: ".", dir: true, name: "."}}
	for h, e := range byHandle {
		p := makePath(h, map[uint32]bool{})
		if p == "" || !stdfs.ValidPath(p) {
			continue
		}
		n := node{name: names[h], path: p, info: e.Info, handle: h, dir: e.Info.IsFolder()}
		nodes[p] = n
	}
	for p, n := range nodes {
		if !n.dir {
			continue
		}
		for child := range nodes {
			if child == p {
				continue
			}
			if p == "." {
				if strings.Contains(child, "/") {
					continue
				}
				n.children = append(n.children, child)
				continue
			}
			if !strings.HasPrefix(child, p+"/") {
				continue
			}
			rest := strings.TrimPrefix(child, p+"/")
			if !strings.Contains(rest, "/") {
				n.children = append(n.children, rest)
			}
		}
		sort.Strings(n.children)
		nodes[p] = n
	}
	return nodes
}

func safeName(name string, h uint32) string {
	name = strings.ToValidUTF8(name, "")
	name = strings.ReplaceAll(name, "/", "_")
	if name == "" {
		name = fmt.Sprintf("obj_%d", h)
	}
	if name == "." || name == ".." {
		name = "_" + name
	}
	if !utf8.ValidString(name) {
		name = fmt.Sprintf("obj_%d", h)
	}
	return name
}

func withSuffix(name string, n int) string {
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	return fmt.Sprintf("%s~%d%s", stem, n, ext)
}

func join(dir, name string) string {
	if dir == "." {
		return name
	}
	return dir + "/" + name
}

func pathErr(op, name string, err error) error { return &stdfs.PathError{Op: op, Path: name, Err: err} }

var (
	_ stdfs.FS         = (*FS)(nil)
	_ stdfs.ReadDirFS  = (*FS)(nil)
	_ stdfs.StatFS     = (*FS)(nil)
	_ stdfs.ReadFileFS = (*FS)(nil)
	_ io.ReaderAt      = (*file)(nil)
	_ io.Seeker        = (*file)(nil)
)
