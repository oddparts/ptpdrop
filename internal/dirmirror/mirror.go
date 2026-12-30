// Package dirmirror maintains the live dir_files mirror of files present in a camera's destination dir.
package dirmirror

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/fsnotify/fsnotify"
	"oddparts.dev/ptpdrop/internal/store"
)

const (
	debounceWindow  = 750 * time.Millisecond
	safetyRescanInt = 5 * time.Minute
)

// Mirror keeps dir_files synchronized with what exists in dir.
type Mirror struct {
	dir        string
	cameraName string
	st         *store.Store
	logger     *slog.Logger

	watcher     *fsnotify.Watcher
	kick        chan struct{}
	initialDone chan struct{}
	initialOnce sync.Once
}

// New creates a directory mirror (call Start to run background scanning).
func New(dir, cameraName string, st *store.Store, logger *slog.Logger) (*Mirror, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, fmt.Errorf("creating fsnotify watcher: %w", err)
	}
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Mirror{
		dir:         filepath.Clean(dir),
		cameraName:  cameraName,
		st:          st,
		logger:      logger,
		watcher:     w,
		kick:        make(chan struct{}, 1),
		initialDone: make(chan struct{}),
	}, nil
}

// Start launches initial scan and background fsnotify watching until ctx is done.
func (m *Mirror) Start(ctx context.Context) {
	go m.loop(ctx)
}

// DoneInitial returns a channel closed once the first directory scan has completed.
func (m *Mirror) DoneInitial() <-chan struct{} {
	return m.initialDone
}

// RequestRescan schedules a prompt background rescan without blocking caller.
func (m *Mirror) RequestRescan() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// Close stops the watcher; context cancellation in loop also shuts down.
func (m *Mirror) Close() error {
	return m.watcher.Close()
}

func (m *Mirror) loop(ctx context.Context) {
	defer m.initialOnce.Do(func() { close(m.initialDone) })

	if err := m.addWatchesRecursive(m.dir); err != nil {
		m.logger.Warn("adding initial directory watches failed", "dir", m.dir, "error", err)
	}
	m.rescanAndLog(ctx)

	t := time.NewTimer(safetyRescanInt)
	defer t.Stop()
	debounce := time.NewTimer(time.Hour)
	if !debounce.Stop() {
		<-debounce.C
	}
	var debounceC <-chan time.Time

	safetyC := t.C
	events := m.watcher.Events
	errs := m.watcher.Errors

	for {
		select {
		case <-ctx.Done():
			_ = m.watcher.Close()
			return
		case _, ok := <-events:
			if !ok {
				events = nil
				continue
			}
			// Refresh recursive watches so newly created subdirectories are watched too.
			_ = m.addWatchesRecursive(m.dir)
			if debounceC == nil {
				debounce.Reset(debounceWindow)
				debounceC = debounce.C
			}
		case err, ok := <-errs:
			if !ok {
				errs = nil
				continue
			}
			m.logger.Debug("fsnotify error event", "dir", m.dir, "error", err)
			if debounceC == nil {
				debounce.Reset(debounceWindow)
				debounceC = debounce.C
			}
		case <-m.kick:
			m.rescanAndLog(ctx)
			if debounceC != nil {
				if !debounce.Stop() {
					select {
					case <-debounce.C:
					default:
					}
				}
				debounceC = nil
			}
		case <-debounceC:
			debounceC = nil
			m.rescanAndLog(ctx)
		case <-safetyC:
			t.Reset(safetyRescanInt)
			m.rescanAndLog(ctx)
		}
	}
}

func (m *Mirror) addWatchesRecursive(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !d.IsDir() {
			return nil
		}
		if p != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if err := m.watcher.Add(p); err != nil {
			return err
		}
		return nil
	})
}

func (m *Mirror) rescanAndLog(ctx context.Context) {
	entries, err := ScanDir(m.dir)
	if err != nil {
		m.logger.Warn("scanning destination dir failed", "dir", m.dir, "error", err)
		m.initialOnce.Do(func() { close(m.initialDone) })
		return
	}
	if err := m.st.ReplaceDirFiles(ctx, m.cameraName, entries); err != nil {
		m.logger.Warn("updating dir_files mirror in SQLite failed", "dir", m.dir, "error", err)
	}
	m.initialOnce.Do(func() { close(m.initialDone) })
}

// ScanDir lists regular files directly or recursively under dir, excluding .part files and dot-directories.
func ScanDir(dir string) ([]store.DirEntry, error) {
	root := filepath.Clean(dir)
	if _, err := osStat(root); err != nil {
		return nil, err
	}
	out := []store.DirEntry{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			if p != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || strings.HasSuffix(strings.ToLower(d.Name()), ".part") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out = append(out, store.DirEntry{
			RelPath:  filepath.ToSlash(rel),
			Filename: filepath.Base(p),
			ByteSize: uint64(info.Size()),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

var osStat = func(path string) (os.FileInfo, error) {
	return os.Stat(path)
}
