// Package transfer implements resumable chunked PTP downloads with atomic file placement.
package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// DefaultChunkSize is the GetPartialObject piece size (1 MiB).
const DefaultChunkSize = uint32(1 << 20)

// PTP GetPartialObject carries a uint32 offset on the wire; larger objects must stream from 0 via GetObject.
var wholeObjectThreshold = uint64(math.MaxUint32)

const partialDirName = ".ptpdrop-partial"

// Task describes one planned file download.
type Task struct {
	Handle     uint32
	Info       ptp.ObjectInfo
	Dir        string // base destination directory (must already exist on a mounted filesystem).
	TargetRel  string // relative slash-separated target path below Dir.
	CameraName string
	Serial     string
	// PreferWhole streams from offset 0 with GetObject instead of resuming chunks via GetPartialObject.
	PreferWhole bool
}

// Result summarizes a completed or skipped-existing download.
type Result struct {
	FinalPath      string
	RelPath        string
	Size           uint64
	SHA256         string
	CaptureTime    time.Time
	AlreadyExisted bool // true when matching-size file already existed at final path.
}

// CheckMount verifies dir exists and does not share referenceRoot's filesystem device.
func CheckMount(dir string, referenceRoot string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("destination dir %s is not available: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("destination path %s is not a directory", dir)
	}
	if referenceRoot != "" {
		rfi, err := os.Stat(referenceRoot)
		if err != nil {
			return fmt.Errorf("stat reference root %s: %w", referenceRoot, err)
		}
		ds, ok1 := fi.Sys().(*syscall.Stat_t)
		rs, ok2 := rfi.Sys().(*syscall.Stat_t)
		if ok1 && ok2 && ds.Dev == rs.Dev {
			return fmt.Errorf("destination dir %s is on the same filesystem device as %s (unmounted storage?)", dir, referenceRoot)
		}
	}
	return nil
}

// DownloadFile downloads task to its target path, resuming any existing verified .part data.
// Base Dir is never MkdirAll'd (mount guard responsibility); subdirectories and partial dir are created.
func DownloadFile(
	ctx context.Context,
	cam *ptp.Client,
	t Task,
	chunkSize uint32,
	onProgress func(done, total uint64),
) (*Result, error) {
	if chunkSize == 0 {
		chunkSize = DefaultChunkSize
	}
	baseDir := filepath.Clean(t.Dir)
	if err := CheckMount(baseDir, ""); err != nil {
		return nil, err
	}
	if !filepath.IsLocal(filepath.FromSlash(t.TargetRel)) {
		return nil, fmt.Errorf("target relative path %q is not local", t.TargetRel)
	}
	finalPath := filepath.Join(baseDir, filepath.FromSlash(t.TargetRel))
	cleanBase := baseDir + string(filepath.Separator)
	if !strings.HasPrefix(finalPath, cleanBase) {
		return nil, fmt.Errorf("target path %s escapes base dir %s", finalPath, baseDir)
	}
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o775); err != nil {
		return nil, fmt.Errorf("creating target subdirectories: %w", err)
	}

	capTime, err := t.Info.CaptureTime(time.Local)
	if err != nil {
		capTime = time.Now()
	}

	// Check existing final target for collision safety.
	finalPath, already := resolveExistingFinal(finalPath, t.Info.Size, capTime)
	if already {
		sum, herr := hashFileSHA256(finalPath)
		if herr != nil {
			return nil, herr
		}
		rel, _ := filepath.Rel(baseDir, finalPath)
		return &Result{
			FinalPath:      finalPath,
			RelPath:        filepath.ToSlash(rel),
			Size:           t.Info.Size,
			SHA256:         sum,
			CaptureTime:    capTime,
			AlreadyExisted: true,
		}, nil
	}

	partialDir := filepath.Join(baseDir, partialDirName)
	if err := os.MkdirAll(partialDir, 0o775); err != nil {
		return nil, fmt.Errorf("creating partial directory: %w", err)
	}
	relHash := sha256.Sum256([]byte(t.TargetRel))
	partialName := fmt.Sprintf("%s-%s.part", hex.EncodeToString(relHash[:])[:12], filepath.Base(finalPath))
	partialPath := filepath.Join(partialDir, partialName)

	f, err := os.OpenFile(partialPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening partial file: %w", err)
	}
	closed := false
	closeF := func() error {
		if closed {
			return nil
		}
		closed = true
		return f.Close()
	}
	defer func() { _ = closeF() }()

	written, err := verifiedPartialSize(f, t.Info.Size)
	if err != nil {
		return nil, err
	}

	hasher := sha256.New()
	if written > 0 {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		if _, err := io.CopyN(hasher, f, written); err != nil {
			return nil, fmt.Errorf("hashing partial prefix: %w", err)
		}
	}
	if _, err := f.Seek(written, io.SeekStart); err != nil {
		return nil, err
	}

	if t.PreferWhole || t.Info.Size >= wholeObjectThreshold {
		if err := f.Truncate(0); err != nil {
			return nil, fmt.Errorf("resetting partial before whole-object stream: %w", err)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
		hasher.Reset()
		cw := &wholeStreamWriter{w: io.MultiWriter(f, hasher), limit: t.Info.Size}
		n, err := cam.GetObject(ctx, t.Handle, cw)
		if err != nil {
			_ = f.Truncate(0)
			return nil, fmt.Errorf("GetObject stream failed: %w", err)
		}
		if uint64(n) != t.Info.Size || cw.n != t.Info.Size {
			_ = f.Truncate(0)
			return nil, fmt.Errorf("GetObject stream size %d != expected %d", cw.n, t.Info.Size)
		}
	} else {
		var piece bytes.Buffer
		for uint64(written) < t.Info.Size {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			rem := t.Info.Size - uint64(written)
			want := chunkSize
			if uint64(want) > rem {
				want = uint32(rem)
			}
			piece.Reset()
			n, err := cam.GetPartialObject(ctx, t.Handle, uint32(written), want, &piece)
			if err != nil {
				return nil, fmt.Errorf("GetPartialObject at offset %d: %w", written, err)
			}
			if uint32(piece.Len()) != want || uint32(n) != want {
				// Do not write short piece: .part stays on the last complete chunk boundary.
				return nil, fmt.Errorf("short chunk from camera at offset %d: got %d bytes, want %d", written, piece.Len(), want)
			}
			wb, werr := f.Write(piece.Bytes())
			if werr != nil {
				return nil, fmt.Errorf("writing chunk to partial file: %w", werr)
			}
			if wb != int(want) {
				return nil, io.ErrShortWrite
			}
			_, _ = hasher.Write(piece.Bytes())
			written += int64(want)
			if onProgress != nil {
				onProgress(uint64(written), t.Info.Size)
			}
		}

	}
	if err := f.Sync(); err != nil {
		return nil, fmt.Errorf("fsync partial file: %w", err)
	}
	if err := closeF(); err != nil {
		return nil, err
	}
	if err := os.Chtimes(partialPath, capTime, capTime); err != nil {
		return nil, fmt.Errorf("setting partial file mtime: %w", err)
	}
	// Re-check destination after download so we never clobber a file that appeared meanwhile.
	if _, statErr := os.Stat(finalPath); statErr == nil {
		finalPath, _ = resolveExistingFinal(finalPath, 0, capTime)
	}
	if err := os.Rename(partialPath, finalPath); err != nil {
		return nil, fmt.Errorf("renaming partial to final path: %w", err)
	}
	rel, _ := filepath.Rel(baseDir, finalPath)
	return &Result{
		FinalPath:   finalPath,
		RelPath:     filepath.ToSlash(rel),
		Size:        t.Info.Size,
		SHA256:      hex.EncodeToString(hasher.Sum(nil)),
		CaptureTime: capTime,
	}, nil
}

func verifiedPartialSize(f *os.File, expected uint64) (int64, error) {
	fi, err := f.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat partial file: %w", err)
	}
	sz := fi.Size()
	if sz < 0 || uint64(sz) > expected {
		if err := f.Truncate(0); err != nil {
			return 0, fmt.Errorf("truncating oversized partial file: %w", err)
		}
		return 0, nil
	}
	return sz, nil
}

func resolveExistingFinal(finalPath string, expectedSize uint64, capTime time.Time) (string, bool) {
	fi, err := os.Stat(finalPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return finalPath, false
		}
		return finalPath, false
	}
	if expectedSize > 0 && uint64(fi.Size()) == expectedSize {
		return finalPath, true
	}
	ext := filepath.Ext(finalPath)
	base := strings.TrimSuffix(finalPath, ext)
	stamp := capTime.Format("20060102T150405")
	cand := fmt.Sprintf("%s-%s%s", base, stamp, ext)
	for n := 2; ; n++ {
		cfi, serr := os.Stat(cand)
		if serr != nil {
			if errors.Is(serr, os.ErrNotExist) {
				return cand, false
			}
			return cand, false
		}
		if expectedSize > 0 && uint64(cfi.Size()) == expectedSize {
			return cand, true
		}
		cand = fmt.Sprintf("%s-%s-%d%s", base, stamp, n, ext)
	}
}

func hashFileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", fmt.Errorf("opening existing file for hash: %w", err)
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type wholeStreamWriter struct {
	w     io.Writer
	limit uint64
	n     uint64
}

func (w *wholeStreamWriter) Write(p []byte) (int, error) {
	if w.n+uint64(len(p)) > w.limit {
		return 0, fmt.Errorf("object stream exceeded expected size %d", w.limit)
	}
	n, err := w.w.Write(p)
	w.n += uint64(n)
	return n, err
}
