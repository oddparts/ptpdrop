package ptp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"time"

	"oddparts.dev/ptpdrop/ptpip"
)

// ObjectTransferError retains the last completed object offset for resumption.
type ObjectTransferError struct {
	Handle uint32
	Offset uint64
	Err    error
}

// Error describes the failed transfer position.
func (e *ObjectTransferError) Error() string {
	return fmt.Sprintf("ptp: object %d at offset %d: %v", e.Handle, e.Offset, e.Err)
}

// Unwrap preserves typed PTP responses and context errors.
func (e *ObjectTransferError) Unwrap() error { return e.Err }

// DownloadResult reports completed bytes and the final (possibly refreshed) handle.
type DownloadResult struct {
	BytesWritten    int64
	Handle          uint32
	UsedWholeObject bool
	HandleRefreshes int
	Elapsed         time.Duration
}

type downloadOptions struct {
	chunk    uint32
	offset   uint64
	size     uint64
	sizeSet  bool
	progress func(uint64, uint64)
	refresh  func(context.Context) (uint32, error)
	retries  int
	delay    time.Duration
}

// DownloadOption configures a streaming object download.
type DownloadOption func(*downloadOptions)

// WithDownloadChunkSize bounds partial-object requests to 4 KiB–16 MiB.
func WithDownloadChunkSize(n uint32) DownloadOption { return func(o *downloadOptions) { o.chunk = n } }

// WithDownloadOffset resumes at this object offset, seeking io.Seeker destinations first.
func WithDownloadOffset(n uint64) DownloadOption { return func(o *downloadOptions) { o.offset = n } }

// WithDownloadSizeHint avoids a GetObjectInfo query when the object size is already known.
func WithDownloadSizeHint(n uint64) DownloadOption {
	return func(o *downloadOptions) { o.size = n; o.sizeSet = true }
}

// WithDownloadProgress receives bytes written in this call and expected bytes from offset to end.
func WithDownloadProgress(f func(uint64, uint64)) DownloadOption {
	return func(o *downloadOptions) { o.progress = f }
}

// WithDownloadHandleRefresh supplies a replacement handle after InvalidObjectHandle (at most once).
func WithDownloadHandleRefresh(f func(context.Context) (uint32, error)) DownloadOption {
	return func(o *downloadOptions) { o.refresh = f }
}

// WithDownloadDeviceBusyRetries sets bounded, context-aware busy/stall retries.
func WithDownloadDeviceBusyRetries(n int, d time.Duration) DownloadOption {
	return func(o *downloadOptions) {
		if n >= 0 {
			o.retries = n
		}
		if d > 0 {
			o.delay = d
		}
	}
}

func downloadRetry(ctx context.Context, delay time.Duration, attempt int) error {
	for i := 0; i < attempt && delay < 2*time.Second; i++ {
		delay *= 2
	}
	if delay > 2*time.Second {
		delay = 2 * time.Second
	}
	t := time.NewTimer(delay)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

type downloadAtWriter struct {
	dst    io.WriterAt
	offset int64
}

func (w *downloadAtWriter) Write(p []byte) (int, error) {
	n, err := w.dst.WriteAt(p, w.offset)
	w.offset += int64(n)
	return n, err
}

type skipThenWrite struct {
	skip uint64
	dst  io.Writer
}

func (w *skipThenWrite) Write(p []byte) (int, error) {
	original := len(p)
	if w.skip > 0 {
		n := min(w.skip, uint64(len(p)))
		w.skip -= n
		p = p[n:]
	}
	if len(p) == 0 {
		return original, nil
	}
	n, err := w.dst.Write(p)
	return original - len(p) + n, err
}

// DownloadObject streams an object into dst; progress counts bytes after the requested offset.
func (c *Client) DownloadObject(ctx context.Context, dst io.Writer, handle uint32, opts ...DownloadOption) (*DownloadResult, error) {
	o := downloadOptions{chunk: 1 << 20, retries: 8, delay: 50 * time.Millisecond}
	for _, opt := range opts {
		opt(&o)
	}
	if o.chunk < 4096 {
		o.chunk = 4096
	}
	if o.chunk > 16<<20 {
		o.chunk = 16 << 20
	}
	start := time.Now()
	res := &DownloadResult{Handle: handle}
	pos := o.offset
	failure := func(err error) (*DownloadResult, error) {
		res.Elapsed = time.Since(start)
		return res, &ObjectTransferError{Handle: res.Handle, Offset: pos, Err: err}
	}
	refresh := func(err error) bool {
		if !ptpip.IsResponseCode(err, RespInvalidObjectHandle) || o.refresh == nil || res.HandleRefreshes > 0 {
			return false
		}
		newHandle, e := o.refresh(ctx)
		if e != nil || newHandle == 0 {
			return false
		}
		res.Handle = newHandle
		res.HandleRefreshes++
		return true
	}
	if o.offset > 0 {
		if o.offset > math.MaxInt64 {
			return failure(fmt.Errorf("download offset exceeds int64"))
		}
		if seeker, ok := dst.(io.Seeker); ok {
			if _, err := seeker.Seek(int64(o.offset), io.SeekStart); err != nil {
				return failure(err)
			}
		} else if writerAt, ok := dst.(io.WriterAt); ok {
			dst = &downloadAtWriter{dst: writerAt, offset: int64(o.offset)}
		}
	}
	if !o.sizeSet {
		for {
			info, err := c.GetObjectInfo(ctx, res.Handle)
			if err == nil {
				o.size = info.Size
				break
			}
			if !refresh(err) {
				return failure(err)
			}
		}
	}
	if pos > o.size {
		return failure(fmt.Errorf("download offset %d exceeds size %d", pos, o.size))
	}
	total := o.size - pos
	if total == 0 {
		if o.progress != nil {
			o.progress(0, total)
		}
		res.Elapsed = time.Since(start)
		return res, nil
	}
	whole := func() (bool, error) {
		res.UsedWholeObject = true
		skip := pos
		w := &skipThenWrite{skip: skip, dst: dst}
		cw := &countWriter{w: w}
		_, err := c.t.Exec(ctx, OpGetObject, []uint32{res.Handle}, nil, cw)
		written := uint64(cw.n)
		if written > skip {
			res.BytesWritten += int64(written - skip)
			pos = o.offset + uint64(res.BytesWritten)
			if o.progress != nil {
				o.progress(uint64(res.BytesWritten), total)
			}
		}
		if err == nil && uint64(res.BytesWritten) != total {
			err = io.ErrUnexpectedEOF
		}
		return err == nil, err
	}
	runWhole := func() error {
		for attempt := 0; ; attempt++ {
			ok, err := whole()
			if ok {
				return nil
			}
			if refresh(err) {
				continue
			}
			if ptpip.IsResponseCode(err, RespDeviceBusy) && attempt < o.retries {
				if waitErr := downloadRetry(ctx, o.delay, attempt); waitErr != nil {
					return waitErr
				}
				continue
			}
			return err
		}
	}
	for pos < o.size {
		if pos > math.MaxUint32 || pos+uint64(o.chunk) > uint64(math.MaxUint32)+1 {
			if err := runWhole(); err != nil {
				return failure(err)
			}
			break
		}
		nreq := uint32(min(uint64(o.chunk), o.size-pos))
		var attempt int
		for {
			cw := &countWriter{w: dst}
			_, err := c.t.Exec(ctx, OpGetPartialObject, []uint32{res.Handle, uint32(pos), nreq}, nil, cw)
			if cw.n > 0 {
				pos += uint64(cw.n)
				res.BytesWritten += cw.n
				if o.progress != nil {
					o.progress(uint64(res.BytesWritten), total)
				}
			}
			if err == nil && cw.n > 0 {
				break
			}
			if err == nil {
				err = io.ErrNoProgress
			}
			if refresh(err) {
				attempt = 0
				continue
			}
			if ptpip.IsResponseCode(err, RespOperationNotSupported) || (errors.Is(err, io.ErrNoProgress) && attempt >= o.retries) {
				if wholeErr := runWhole(); wholeErr != nil {
					return failure(wholeErr)
				}
				pos = o.size
				break
			}
			if (ptpip.IsResponseCode(err, RespDeviceBusy) || errors.Is(err, io.ErrNoProgress)) && attempt < o.retries {
				if waitErr := downloadRetry(ctx, o.delay, attempt); waitErr != nil {
					return failure(waitErr)
				}
				attempt++
				continue
			}
			return failure(err)
		}
	}
	res.Elapsed = time.Since(start)
	if o.progress != nil {
		o.progress(uint64(res.BytesWritten), total)
	}
	return res, nil
}
