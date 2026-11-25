// Package stream implements byte streams shared by many readers: a ring
// buffer addressed by absolute offsets, plus helpers that wait for patterns
// in the stream (expect, expect-send, exec).
package stream

import (
	"context"
	"sync"
)

// Ring is a fixed-size byte ring addressed by absolute stream offsets.
//
// Every byte ever written has a unique offset, starting at 0. Readers keep
// their own cursor and ask for data "since offset N", so any number of readers
// can consume the same stream without stealing bytes from each other. When a
// reader falls behind by more than the ring size, the oldest bytes are gone and
// the read reports how many were lost.
type Ring struct {
	mu     sync.Mutex
	buf    []byte
	end    int64 // offset of the next byte to be written
	notify chan struct{}
}

// NewRing returns a ring that keeps the most recent size bytes.
func NewRing(size int) *Ring {
	if size <= 0 {
		size = 4 << 20
	}
	return &Ring{buf: make([]byte, size), notify: make(chan struct{})}
}

// Size returns the ring capacity in bytes.
func (r *Ring) Size() int { return len(r.buf) }

// Write appends p to the stream and wakes up every waiter.
func (r *Ring) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	r.mu.Lock()
	size := int64(len(r.buf))
	if int64(len(p)) > size {
		// Only the tail fits; the head is lost immediately.
		r.end += int64(len(p)) - size
		p = p[int64(len(p))-size:]
	}
	for len(p) > 0 {
		pos := r.end % size
		n := copy(r.buf[pos:], p)
		p = p[n:]
		r.end += int64(n)
	}
	ch := r.notify
	r.notify = make(chan struct{})
	r.mu.Unlock()
	close(ch)
}

// Bounds returns the oldest offset still held and the next offset to be
// written.
func (r *Ring) Bounds() (start, end int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.startLocked(), r.end
}

func (r *Ring) startLocked() int64 {
	if s := r.end - int64(len(r.buf)); s > 0 {
		return s
	}
	return 0
}

// ReadFrom copies up to max bytes starting at offset off.
//
// It returns the data, the offset just after the data, and the number of
// bytes skipped because they were already overwritten. An offset beyond the
// end of the stream is clamped to the end. A max of zero or less means
// "everything available".
func (r *Ring) ReadFrom(off int64, max int) (data []byte, next int64, lost int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	start := r.startLocked()
	if off < start {
		lost = start - off
		off = start
	}
	if off > r.end {
		off = r.end
	}
	n := r.end - off
	if max > 0 && n > int64(max) {
		n = int64(max)
	}
	data = make([]byte, n)
	size := int64(len(r.buf))
	copied := int64(0)
	for copied < n {
		pos := (off + copied) % size
		c := copy(data[copied:], r.buf[pos:min(size, pos+n-copied)])
		copied += int64(c)
	}
	return data, off + n, lost
}

// Changed returns a channel that is closed on the next write.
func (r *Ring) Changed() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.notify
}

// WaitBeyond blocks until the stream end is past off or ctx is done.
func (r *Ring) WaitBeyond(ctx context.Context, off int64) error {
	for {
		r.mu.Lock()
		end, ch := r.end, r.notify
		r.mu.Unlock()
		if end > off {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
