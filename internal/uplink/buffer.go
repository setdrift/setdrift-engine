// keeps signed snapshots on a volume until a destination takes them, bounded by size and age, oldest dropped first

package uplink

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"setdrift.io/setdrift-engine/internal/errclass"
	"setdrift.io/setdrift-engine/pkg/snapshot/seal"
)

// Entry is one signed snapshot waiting to be sent, the same bytes go to every destination
type Entry struct {
	// the snapshot's UUIDv7, also its id inside the snapshot
	ID string `json:"id"`
	// the snapshot's sequence number
	Sequence uint64 `json:"sequence"`
	// when it was captured
	CapturedAt time.Time `json:"captured_at"`
	// the signature over the uncompressed protobuf, which also holds its SHA-256
	Signature seal.Signature `json:"signature"`
	// the zstd-compressed protobuf, kept in its own file and not in the metadata
	Body []byte `json:"-"`
}

// Buffer is a directory of entries, each a .pb.zst and a .json beside it, read back after a restart when the volume survives
type Buffer struct {
	// the directory, on the emptyDir or PVC
	Dir string
	// the most bytes kept, oldest dropped first past it
	MaxBytes int64
	// the oldest an entry may get before its dropped
	MaxAge time.Duration
	// says why each entry was dropped or set aside, nil says nothing
	Log *slog.Logger

	mu sync.Mutex
	// the entries oldest first, with their body sizes, the bodies stay on disk
	entries []bufEntry
	// how many entries were dropped since the agent started
	dropped int
}

// bufEntry is an entry without its body, and the body's size
type bufEntry struct {
	Entry
	size int64
}

// Open takes the buffer's settings, reads the entries a previous run left and gives back the buffer
// an entry missing its metadata or body is a write cut short and is deleted
func (b *Buffer) Open() error {
	if err := os.MkdirAll(b.Dir, 0o700); err != nil {
		return err
	}
	des, err := os.ReadDir(b.Dir)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// going over the metadata files, each names an entry
	for _, de := range des {
		name := de.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		base := strings.TrimSuffix(name, ".json")
		var e Entry
		raw, err := os.ReadFile(filepath.Join(b.Dir, name)) //#nosec G304 -- a file in the agent's own buffer directory
		fi, statErr := os.Stat(filepath.Join(b.Dir, base+".pb.zst"))
		// checking if the metadata or the body is unreadable, if so the entry is incomplete and goes
		if err != nil || statErr != nil || json.Unmarshal(raw, &e) != nil {
			b.remove(base)
			continue
		}
		b.entries = append(b.entries, bufEntry{Entry: e, size: fi.Size()})
	}
	// deleting bodies with no metadata and temporary files, writes cut short
	for _, de := range des {
		if strings.HasSuffix(de.Name(), ".tmp") {
			_ = os.Remove(filepath.Join(b.Dir, de.Name()))
		}
		if base, ok := strings.CutSuffix(de.Name(), ".pb.zst"); ok && !slices.ContainsFunc(b.entries, func(e bufEntry) bool { return fileBase(e.Entry) == base }) {
			b.remove(base)
		}
	}
	slices.SortFunc(b.entries, func(x, y bufEntry) int { return compareEntries(x.Entry, y.Entry) })
	return nil
}

// compareEntries orders entries by capture time, and by sequence for equal times
func compareEntries(x, y Entry) int {
	if c := x.CapturedAt.Compare(y.CapturedAt); c != 0 {
		return c
	}
	switch {
	case x.Sequence < y.Sequence:
		return -1
	case x.Sequence > y.Sequence:
		return 1
	}
	return 0
}

// fileBase gives the file name an entry is kept under, without extension, sorting by capture time
func fileBase(e Entry) string {
	return fmt.Sprintf("%020d-%s", e.CapturedAt.UnixNano(), e.ID)
}

// Add takes an entry and keeps it, then drops the oldest entries past the bounds
// the body is written before the metadata, so a crash leaves a body Open deletes, never metadata without a body
func (b *Buffer) Add(e Entry, now time.Time) error {
	base := fileBase(e)
	if err := WriteFile(filepath.Join(b.Dir, base+".pb.zst"), e.Body); err != nil {
		return err
	}
	meta, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if err := WriteFile(filepath.Join(b.Dir, base+".json"), meta); err != nil {
		b.remove(base)
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.entries = append(b.entries, bufEntry{Entry: Entry{ID: e.ID, Sequence: e.Sequence, CapturedAt: e.CapturedAt, Signature: e.Signature}, size: int64(len(e.Body))})
	b.trimLocked(now)
	return nil
}

// Trim drops the entries past the bounds, for the agent to call before it sends, since entries age while a destination is down
func (b *Buffer) Trim(now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.trimLocked(now)
}

// trimLocked drops the oldest entries while theres more than MaxBytes or the oldest is older than MaxAge, the caller holds the lock
func (b *Buffer) trimLocked(now time.Time) {
	var total int64
	for _, e := range b.entries {
		total += e.size
	}
	for len(b.entries) > 0 {
		oldest := b.entries[0]
		over := b.MaxBytes > 0 && total > b.MaxBytes
		stale := b.MaxAge > 0 && now.Sub(oldest.CapturedAt) > b.MaxAge
		if !over && !stale {
			return
		}
		b.remove(fileBase(oldest.Entry))
		b.entries = b.entries[1:]
		total -= oldest.size
		b.dropped++
		// saying why, so a snapshot that never arrives can be traced, one bigger than the whole buffer is named as such
		reason := "the buffer was over --buffer-max-size"
		switch {
		case stale:
			reason = "it was older than --buffer-max-age"
		case b.MaxBytes > 0 && oldest.size > b.MaxBytes:
			reason = "it alone is bigger than --buffer-max-size, so it can never be kept"
		}
		b.logDrop("dropped a snapshot", oldest.Entry, reason)
	}
	b.pruneAside(now)
}

// logDrop logs one entry that left the buffer without being sent
func (b *Buffer) logDrop(msg string, e Entry, reason string) {
	if b.Log != nil {
		b.Log.Error(msg, "id", e.ID, "sequence", e.Sequence, "reason", reason)
	}
}

// asideDir holds entries that couldnt be read, kept for a look until MaxAge and never sent
const asideDir = "aside"

// SetAside takes an entry that cant be read and moves what files it has into the aside directory, so the entries behind it can be sent
// its counted as dropped and logged
func (b *Buffer) SetAside(id string, cause error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, e := range b.entries {
		if e.ID != id {
			continue
		}
		base := fileBase(e.Entry)
		aside := filepath.Join(b.Dir, asideDir)
		_ = os.MkdirAll(aside, 0o700)
		for _, ext := range []string{".json", ".pb.zst"} {
			// a file that wont move is deleted, so it can never block the buffer again
			if err := os.Rename(filepath.Join(b.Dir, base+ext), filepath.Join(aside, base+ext)); err != nil {
				_ = os.Remove(filepath.Join(b.Dir, base+ext))
			}
		}
		b.entries = slices.Delete(b.entries, i, i+1)
		b.dropped++
		b.logDrop("set aside a snapshot that cant be read", e.Entry, CutQuoted(errclass.Replace(cause, errclass.Network)))
		return
	}
}

// pruneAside deletes set-aside files older than MaxAge, so the aside directory stays bounded, the caller holds the lock
func (b *Buffer) pruneAside(now time.Time) {
	if b.MaxAge <= 0 {
		return
	}
	aside := filepath.Join(b.Dir, asideDir)
	des, err := os.ReadDir(aside)
	if err != nil {
		return
	}
	for _, de := range des {
		if fi, err := de.Info(); err == nil && now.Sub(fi.ModTime()) > b.MaxAge {
			_ = os.Remove(filepath.Join(aside, de.Name()))
		}
	}
}

// Oldest gives back the oldest entry with its body, and false when the buffer is empty
// when the body cant be read it gives back the entry without it, true and the error, so the caller can set it aside by its ID
func (b *Buffer) Oldest() (Entry, bool, error) {
	b.mu.Lock()
	if len(b.entries) == 0 {
		b.mu.Unlock()
		return Entry{}, false, nil
	}
	e := b.entries[0].Entry
	b.mu.Unlock()
	body, err := os.ReadFile(filepath.Join(b.Dir, fileBase(e)+".pb.zst")) //#nosec G304 -- a file in the agent's own buffer directory
	if err != nil {
		return e, true, err
	}
	e.Body = body
	return e, true, nil
}

// Done takes an entry the destination took, or refused for good, and deletes it
func (b *Buffer) Done(id string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, e := range b.entries {
		if e.ID == id {
			b.remove(fileBase(e.Entry))
			b.entries = slices.Delete(b.entries, i, i+1)
			return
		}
	}
}

// Has tells if the buffer holds an entry with this ID, so a snapshot offered twice is kept once
func (b *Buffer) Has(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.ContainsFunc(b.entries, func(e bufEntry) bool { return e.ID == id })
}

// Stats gives back how many entries and bytes the buffer holds and how many it dropped
func (b *Buffer) Stats() (count int, bytes int64, dropped int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, e := range b.entries {
		bytes += e.size
	}
	return len(b.entries), bytes, b.dropped
}

// remove deletes an entry's files, a file already gone is fine
func (b *Buffer) remove(base string) {
	for _, ext := range []string{".json", ".pb.zst"} {
		_ = os.Remove(filepath.Join(b.Dir, base+ext))
	}
}

// WriteFile writes data to a temporary file and renames it into place, so a reader never sees half a file
func WriteFile(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
