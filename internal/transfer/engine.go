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

	"oddparts.dev/ptpdrop/ptpip"
	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// DefaultChunkSize is the 128 KiB partial chunk size: on Canon Wi-Fi 1 MiB took ~4.4s/call, while 64–128 KiB took ~0.12–0.36s/call.
const DefaultChunkSize = uint32(128 << 10)

// ResumeChunkSize bounds verified-prefix resume requests, including PreferWhole tasks, to 128 KiB.
const ResumeChunkSize = uint32(128 << 10)

// PTP GetPartialObject carries a uint32 offset on the wire; larger objects must stream from 0 via GetObject.
var wholeObjectThreshold = uint64(math.MaxUint32)

const partialDirName = ".ptpdrop-partial"

// maxChunkAttempts includes the initial request and two retries per chunk.
const maxChunkAttempts = 3

var defaultRetryBackoffs = []time.Duration{200 * time.Millisecond, time.Second}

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
	AlreadyExisted bool // true when matching-size and capture-time file already existed.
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
	return downloadFile(ctx, cam, t, chunkSize, onProgress, defaultRetryBackoffs)
}

func downloadFile(
	ctx context.Context,
	cam *ptp.Client,
	t Task,
	chunkSize uint32,
	onProgress func(done, total uint64),
	backoffs []time.Duration,
) (*Result, error) {
	// Explicit partial chunk sizes are bounded to 16 KiB–4 MiB; zero uses the measured default.
	if chunkSize == 0 {
		chunkSize = DefaultChunkSize
	} else {
		chunkSize = min(max(chunkSize, 16<<10), 4<<20)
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
	if err := os.MkdirAll(partialDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating partial directory: %w", err)
	}
	relHash := sha256.Sum256([]byte(t.TargetRel))
	partialName := fmt.Sprintf("%s-%s.part", hex.EncodeToString(relHash[:])[:12], filepath.Base(finalPath))
	partialPath := filepath.Join(partialDir, partialName)

	f, err := os.OpenFile(partialPath, os.O_CREATE|os.O_RDWR, 0o600)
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

	written, valid := loadVerifiedPart(partialPath, t)
	if !valid {
		removePartJournal(partialPath)
	}
	if err := f.Truncate(written); err != nil {
		return nil, fmt.Errorf("truncating unverified partial tail: %w", err)
	}
	hasher := sha256.New()
	if written > 0 {
		if _, err := io.CopyBuffer(hasher, io.NewSectionReader(f, 0, written), make([]byte, 128<<10)); err != nil {
			return nil, fmt.Errorf("hashing verified partial prefix: %w", err)
		}
	}
	if _, err := f.Seek(written, io.SeekStart); err != nil {
		return nil, err
	}
	checkpoint := func(n int64) error { return checkpointPart(f, partialPath, t, n, hasher) }
	freshWhole := func() error {
		if err := f.Truncate(0); err != nil {
			return fmt.Errorf("resetting partial before whole-object stream: %w", err)
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("seeking reset partial: %w", err)
		}
		removePartJournal(partialPath)
		hasher.Reset()
		cw := &checkpointWriter{f: f, h: hasher, check: checkpoint}
		stream := &wholeStreamWriter{w: cw, limit: t.Info.Size}
		n, err := cam.GetObject(ctx, t.Handle, stream)
		if err == nil && (uint64(n) != t.Info.Size || stream.n != t.Info.Size) {
			err = fmt.Errorf("GetObject stream size %d != expected %d", stream.n, t.Info.Size)
		}
		if err != nil {
			if cw.written > cw.last {
				_ = checkpoint(cw.written) // Preserve the last durable prefix on a graceful error.
			}
			return fmt.Errorf("GetObject stream failed: %w", err)
		}
		return nil
	}
	partial := func(size uint32) error {
		for uint64(written) < t.Info.Size {
			if err := ctx.Err(); err != nil {
				return err
			}
			if uint64(written) > math.MaxUint32 {
				return fmt.Errorf("partial offset %d exceeds PTP uint32 limit", written)
			}
			want := uint32(min(uint64(size), t.Info.Size-uint64(written), uint64(math.MaxUint32)-uint64(written)+1))
			piece, err := readChunk(ctx, cam, t.Handle, uint32(written), want, backoffs)
			if err != nil {
				return err
			}
			wb, werr := f.Write(piece)
			if werr != nil {
				return fmt.Errorf("writing chunk to partial file: %w", werr)
			}
			if wb != int(want) {
				return io.ErrShortWrite
			}
			_, _ = hasher.Write(piece)
			written += int64(want)
			if err := checkpoint(written); err != nil {
				return err
			}
			if onProgress != nil {
				onProgress(uint64(written), t.Info.Size)
			}
		}
		return nil
	}
	if written > 0 && uint64(written) < t.Info.Size {
		err = partial(ResumeChunkSize)
		if err != nil && (t.PreferWhole || t.Info.Size >= wholeObjectThreshold) &&
			(ptpip.IsResponseCode(err, ptp.RespOperationNotSupported) || uint64(written) > math.MaxUint32) {
			err = freshWhole()
		}
	} else if written == 0 {
		if t.PreferWhole || t.Info.Size >= wholeObjectThreshold {
			err = freshWhole()
		} else {
			err = partial(chunkSize)
		}
	}
	if err != nil {
		return nil, err
	}
	if t.Info.Size == 0 {
		if err := f.Sync(); err != nil {
			return nil, fmt.Errorf("fsync empty partial file: %w", err)
		}
	} else if err := checkpointPart(f, partialPath, t, int64(t.Info.Size), hasher); err != nil {
		return nil, err
	}
	if err := os.Chtimes(partialPath, capTime, capTime); err != nil {
		return nil, fmt.Errorf("setting partial file mtime: %w", err)
	}
	if err := closeF(); err != nil {
		return nil, err
	}
	// A hard link publishes the completed file atomically without ever replacing a concurrent writer's file.
	originalPath := filepath.Join(baseDir, filepath.FromSlash(t.TargetRel))
	for {
		finalPath, _ = resolveExistingFinal(originalPath, 0, capTime)
		err := os.Link(partialPath, finalPath)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("publishing partial to final path: %w", err)
		}
	}
	_ = os.Remove(partialPath) // The final file is already committed; cleanup cannot undo it.
	removePartJournal(partialPath)
	rel, _ := filepath.Rel(baseDir, finalPath)
	return &Result{
		FinalPath:   finalPath,
		RelPath:     filepath.ToSlash(rel),
		Size:        t.Info.Size,
		SHA256:      hex.EncodeToString(hasher.Sum(nil)),
		CaptureTime: capTime,
	}, nil
}

func readChunk(ctx context.Context, cam *ptp.Client, handle, offset, want uint32, backoffs []time.Duration) ([]byte, error) {
	var piece bytes.Buffer
	for attempt := 1; attempt <= maxChunkAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("GetPartialObject at offset %d: %w", offset, err)
		}
		piece.Reset()
		n, err := cam.GetPartialObject(ctx, handle, offset, want, &piece)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("GetPartialObject at offset %d: %w", offset, ctxErr)
		}
		if err == nil && uint32(piece.Len()) == want && uint32(n) == want {
			return piece.Bytes(), nil
		}
		if err != nil && (ptpip.IsResponseCode(err, ptp.RespOperationNotSupported) ||
			ptpip.IsResponseCode(err, ptp.RespInvalidObjectHandle) ||
			ptpip.IsResponseCode(err, ptp.RespAccessDenied) ||
			ptpip.IsResponseCode(err, ptp.RespInvalidParameter)) {
			return nil, fmt.Errorf("GetPartialObject at offset %d: %w", offset, err)
		}
		if err == nil {
			err = fmt.Errorf("short chunk: received %d bytes (reported %d), want %d: %w", piece.Len(), n, want, io.ErrUnexpectedEOF)
		}
		if attempt == maxChunkAttempts {
			return nil, fmt.Errorf("GetPartialObject at offset %d failed after %d attempts: %w", offset, attempt, err)
		}
		if sleepErr := waitChunkRetry(ctx, backoffs[attempt-1]); sleepErr != nil {
			return nil, fmt.Errorf("GetPartialObject at offset %d: %w", offset, sleepErr)
		}
	}
	return nil, io.ErrNoProgress
}

func waitChunkRetry(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	select {
	case <-ctx.Done():
		timer.Stop()
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func resolveExistingFinal(finalPath string, expectedSize uint64, capTime time.Time) (string, bool) {
	fi, err := os.Lstat(finalPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return finalPath, false
		}
		return finalPath, false
	}
	if matchingFinal(fi, expectedSize, capTime) {
		return finalPath, true
	}
	ext := filepath.Ext(finalPath)
	base := strings.TrimSuffix(finalPath, ext)
	stamp := capTime.Format("20060102T150405")
	cand := fmt.Sprintf("%s-%s%s", base, stamp, ext)
	for n := 2; ; n++ {
		cfi, serr := os.Lstat(cand)
		if serr != nil {
			if errors.Is(serr, os.ErrNotExist) {
				return cand, false
			}
			return cand, false
		}
		if matchingFinal(cfi, expectedSize, capTime) {
			return cand, true
		}
		cand = fmt.Sprintf("%s-%s-%d%s", base, stamp, n, ext)
	}
}

func matchingFinal(fi os.FileInfo, expectedSize uint64, capTime time.Time) bool {
	difference := fi.ModTime().Sub(capTime)
	return fi.Mode().IsRegular() && expectedSize > 0 && fi.Size() >= 0 && uint64(fi.Size()) == expectedSize &&
		difference >= -2*time.Second && difference <= 2*time.Second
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
