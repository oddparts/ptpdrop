// Package ptpdl provides atomic filesystem downloads for PTP objects.
package ptpdl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"oddparts.dev/ptpdrop/ptpip/ptp"
)

// Options controls transfer chunking and failure cleanup; zero values sync and remove partials.
type Options struct {
	ChunkSize          uint32
	KeepPartialOnError bool
	SkipSync           bool
}

// DownloadToFile writes a fresh same-directory temporary file and atomically renames it.
func DownloadToFile(ctx context.Context, c *ptp.Client, handle uint32, dstPath string, opts *Options) (*ptp.DownloadResult, error) {
	info, err := c.GetObjectInfo(ctx, handle)
	if err != nil {
		return nil, fmt.Errorf("get object info: %w", err)
	}
	dir := filepath.Dir(dstPath)
	f, err := os.CreateTemp(dir, ".ptpdl-*.part")
	if err != nil {
		return nil, err
	}
	tmp := f.Name()
	keep := opts != nil && opts.KeepPartialOnError
	promoted := false
	defer func() {
		_ = f.Close()
		if !promoted && !keep {
			_ = os.Remove(tmp)
		}
	}()
	var dlOpts []ptp.DownloadOption
	dlOpts = append(dlOpts, ptp.WithDownloadSizeHint(info.Size))
	if opts != nil && opts.ChunkSize > 0 {
		dlOpts = append(dlOpts, ptp.WithDownloadChunkSize(opts.ChunkSize))
	}
	res, err := c.DownloadObject(ctx, f, handle, dlOpts...)
	if err != nil {
		return res, err
	}
	if uint64(res.BytesWritten) != info.Size {
		return res, fmt.Errorf("ptpdl: incomplete download: wrote %d of %d bytes", res.BytesWritten, info.Size)
	}
	if opts == nil || !opts.SkipSync {
		if err := f.Sync(); err != nil {
			return res, err
		}
	}
	if err := f.Close(); err != nil {
		return res, err
	}
	mtime, dateErr := info.CaptureTime(time.Local)
	if len(info.ModificationDateRaw) >= 15 {
		if modified, err := time.ParseInLocation("20060102T150405", info.ModificationDateRaw[:15], time.Local); err == nil {
			mtime, dateErr = modified, nil
		}
	}
	if dateErr == nil {
		if err := os.Chtimes(tmp, mtime, mtime); err != nil {
			return res, err
		}
	}
	if err := os.Rename(tmp, dstPath); err != nil {
		return res, err
	}
	promoted = true
	if directory, err := os.Open(dir); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return res, nil
}
