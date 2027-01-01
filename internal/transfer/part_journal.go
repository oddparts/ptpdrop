package transfer

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"os"
)

const checkpointEvery = 2 << 20

// PartJournal binds a durable partial prefix to one camera object.
type PartJournal struct {
	Handle              uint32 `json:"handle"`
	Size                uint64 `json:"size"`
	CaptureDateRaw      string `json:"capture_date_raw"`
	ModificationDateRaw string `json:"modification_date_raw"`
	Written             int64  `json:"written"`
	PrefixSHA256        string `json:"prefix_sha256"`
}

func journalPath(partialPath string) string { return partialPath + ".journal.json" }

func loadVerifiedPart(partialPath string, t Task) (int64, bool) {
	jf, err := os.Open(journalPath(partialPath))
	if err != nil {
		return 0, false
	}
	defer func() { _ = jf.Close() }()
	dec := json.NewDecoder(jf)
	dec.DisallowUnknownFields()
	var j PartJournal
	if dec.Decode(&j) != nil || dec.Decode(new(any)) != io.EOF ||
		j.Written <= 0 || uint64(j.Written) > t.Info.Size ||
		j.Handle != t.Handle || j.Size != t.Info.Size ||
		j.CaptureDateRaw != t.Info.CaptureDateRaw || j.ModificationDateRaw != t.Info.ModificationDateRaw {
		return 0, false
	}
	f, err := os.Open(partialPath)
	if err != nil {
		return 0, false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || fi.Size() < j.Written {
		return 0, false
	}
	h := sha256.New()
	if _, err := io.CopyBuffer(h, io.NewSectionReader(f, 0, j.Written), make([]byte, 128<<10)); err != nil {
		return 0, false
	}
	digest, err := hex.DecodeString(j.PrefixSHA256)
	if err != nil || len(digest) != sha256.Size || subtle.ConstantTimeCompare(h.Sum(nil), digest) != 1 {
		return 0, false
	}
	return j.Written, true
}

func checkpointPart(f *os.File, partialPath string, t Task, written int64, h hash.Hash) error {
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sync partial file: %w", err)
	}
	j := PartJournal{
		Handle: t.Handle, Size: t.Info.Size,
		CaptureDateRaw: t.Info.CaptureDateRaw, ModificationDateRaw: t.Info.ModificationDateRaw,
		Written: written, PrefixSHA256: hex.EncodeToString(h.Sum(nil)),
	}
	path := journalPath(partialPath)
	tmp := path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("opening journal temp file: %w", err)
	}
	if err := json.NewEncoder(out).Encode(j); err != nil {
		_ = out.Close()
		return fmt.Errorf("writing journal: %w", err)
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return fmt.Errorf("sync journal: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("close journal: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("commit journal: %w", err)
	}
	return nil
}

func removePartJournal(partialPath string) {
	_ = os.Remove(journalPath(partialPath))
	_ = os.Remove(journalPath(partialPath) + ".tmp")
}

// checkpointWriter records only bytes accepted by the partial file and hashes them in order.
type checkpointWriter struct {
	f       *os.File
	h       hash.Hash
	written int64
	last    int64
	check   func(int64) error
}

func (w *checkpointWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		room := checkpointEvery - (w.written - w.last)
		if room <= 0 {
			if err := w.check(w.written); err != nil {
				return total, err
			}
			w.last = w.written
			room = checkpointEvery
		}
		part := p[:min(len(p), int(room))]
		n, err := w.f.Write(part)
		if n > 0 {
			_, _ = w.h.Write(part[:n])
			w.written += int64(n)
			total += n
			p = p[n:]
		}
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		if w.written-w.last >= checkpointEvery {
			if err := w.check(w.written); err != nil {
				return total, err
			}
			w.last = w.written
		}
	}
	return total, nil
}
