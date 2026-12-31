// tests that reading a snapshot never allocates past its limit, whatever the frame header, the Content-Length or the stream says

package contract

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"runtime"
	"strings"
	"testing"

	"setdrift.io/setdrift-engine/pkg/snapshot"
)

// allocated gives the bytes f allocated, counted for the whole process, so another goroutine allocating at the same time adds to it
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// fewestAllocated runs f n times and gives the fewest bytes one run allocated, invoking allocated
// a goroutine left by an earlier test, like a decoder's worker, only adds bytes to a run, so the fewest is f's own, for a bound of a few KiB where one stray buffer fails it
// f gets the run's number, so it can make fresh input each time
func fewestAllocated(n int, f func(run int)) uint64 {
	fewest := ^uint64(0)
	for run := range max(n, 1) {
		fewest = min(fewest, allocated(func() { f(run) }))
	}
	return fewest
}

// frames gives one zstd frame for each size, of zeros, back to back, the way a hostile collector could post them
func frames(t *testing.T, sizes ...int) []byte {
	t.Helper()
	var body []byte
	for _, n := range sizes {
		z, err := snapshot.Compress(make([]byte, n))
		if err != nil {
			t.Fatal(err)
		}
		body = append(body, z...)
	}
	return body
}

// check that a stream that outgrows its first frame's size is read into a buffer that never passes the limit, at the limit and one past it
func TestDecompressFramesHeldToLimit(t *testing.T) {
	ceiling := MaxDecompressed + 1 + bytes.MinRead
	for _, c := range []struct {
		name  string
		sizes []int
		rule  string
	}{
		{"the limit less a byte, then a byte", []int{MaxDecompressed - 1, 1}, ""},
		{"a little, then the rest of the limit", []int{10, MaxDecompressed - 10}, ""},
		{"the limit, then a byte", []int{MaxDecompressed, 1}, "body-too-large"},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := frames(t, c.sizes...)
			var raw []byte
			var v *Violation
			got := allocated(func() { raw, v = decompress(body) })
			switch {
			case c.rule == "" && (v != nil || len(raw) != MaxDecompressed):
				t.Fatalf("got %d bytes, %v", len(raw), v)
			case c.rule != "" && (v == nil || v.Rule != c.rule):
				t.Fatalf("got %v, want %s", v, c.rule)
			}
			if c.rule == "" && cap(raw) > ceiling {
				t.Fatalf("buffer of %d MiB for a %d MiB snapshot", cap(raw)>>20, len(raw)>>20)
			}
			// the buffers it grew through, about twice the snapshot, and the decoder's window, never a doubled buffer of 128 MiB on top
			if got > 7*uint64(ceiling)/2 {
				t.Fatalf("decompressing allocated %d MiB", got>>20)
			}
		})
	}
}

// check that a frame header claiming a size past the limit, like 2^62, sizes nothing from it and is refused
func TestHugeFrameContentSize(t *testing.T) {
	for _, fcs := range []uint64{1 << 62, MaxDecompressed + 1} {
		// the zstd magic, a descriptor for one segment with an 8-byte content size, the size, and no blocks: 13 bytes
		body := append([]byte{0x28, 0xb5, 0x2f, 0xfd, 0xe0}, binary.LittleEndian.AppendUint64(nil, fcs)...)
		if n := contentSize(body); n != 0 {
			t.Fatalf("%d: hint %d", fcs, n)
		}
		var v *Violation
		if got := allocated(func() { _, v = Check(context.Background(), body, now) }); got > 16<<20 {
			t.Fatalf("%d: a 13-byte body allocated %d MiB", fcs, got>>20)
		}
		if v == nil || v.Rule != "not-a-snapshot" {
			t.Fatalf("%d: got %v", fcs, v)
		}
	}
}

// check that ReadLimited holds a buffer to the limit whatever the hint says, and reads one byte past the limit and no more
func TestReadLimited(t *testing.T) {
	const limit = 1000
	for _, c := range []struct {
		name       string
		hint, have int
	}{
		{"a hint of a terabyte, a short stream", 1 << 40, 10},
		{"no hint, a long stream", 0, 5000},
		{"a hint at the limit, a stream at it", limit, limit},
		{"a negative hint", -5, 10},
	} {
		t.Run(c.name, func(t *testing.T) {
			var b []byte
			var err error
			ins := make([]*strings.Reader, 3)
			for i := range ins {
				ins[i] = strings.NewReader(strings.Repeat("a", c.have))
			}
			got := fewestAllocated(len(ins), func(run int) { b, err = ReadLimited(ins[run], c.hint, limit) })
			if err != nil || len(b) != min(c.have, limit+1) {
				t.Fatalf("read %d bytes, %v", len(b), err)
			}
			if cap(b) > limit+1+bytes.MinRead || got > 4*(limit+1+bytes.MinRead) {
				t.Fatalf("cap %d, allocated %d", cap(b), got)
			}
		})
	}
	// an error from the stream comes back with what was read
	if b, err := ReadLimited(io.MultiReader(strings.NewReader("acme"), iotest{}), 0, limit); err == nil || string(b) != "acme" {
		t.Fatalf("got %q, %v", b, err)
	}
}

// check that fewestAllocated gives f's own bytes when another allocation lands in one of its runs, the way a goroutine left by an earlier test does
func TestFewestAllocatedIgnoresStray(t *testing.T) {
	var keep [][]byte
	got := fewestAllocated(3, func(run int) {
		if run == 0 {
			keep = append(keep, make([]byte, 64<<10))
		}
	})
	if got >= 64<<10 {
		t.Errorf("a stray 64 KiB in one of 3 runs counted, %d bytes", got)
	}
	_ = keep
}

// iotest is a reader that fails
type iotest struct{}

func (iotest) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// Copyright The SetDrift Authors
// SPDX-License-Identifier: Apache-2.0
