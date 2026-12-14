package engine

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"sync"
	"time"
)

// idClock holds the state of the monotonic UUIDv7 generator (RFC 9562 section 6.2, method 1).
type idClock struct {
	mu      sync.Mutex
	ms      uint64
	counter uint16
}

var ids idClock

// newID returns a UUIDv7: 48 bits of Unix milliseconds, version 7, a 12-bit counter in rand_a and
// 62 random bits. The counter is reseeded in each new millisecond and incremented within it, so ids
// generated in the same millisecond sort in generation order, which keeps the feed's (at, event_id)
// order causal.
func newID(at time.Time) string {
	ms, counter := ids.next(uint64(at.UnixMilli()))
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], ms<<16|0x7000|uint64(counter))
	_, _ = rand.Read(b[8:]) // never fails since Go 1.24: an unreadable source crashes the process
	b[8] = 0x80 | b[8]&0x3f
	h := hex.EncodeToString(b[:])
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// next returns the timestamp and counter for an id generated at ms. A clock that stands still or
// steps back keeps the last timestamp; counter overflow advances it by one millisecond.
func (c *idClock) next(ms uint64) (uint64, uint16) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case ms > c.ms:
		c.ms, c.counter = ms, seedCounter()
	case c.counter == 0x0fff:
		c.ms++
		c.counter = seedCounter()
	default:
		c.counter++
	}
	return c.ms, c.counter
}

// seedCounter returns a random start below 0x0800, leaving half the counter range as headroom.
func seedCounter() uint16 {
	var r [2]byte
	_, _ = rand.Read(r[:])
	return binary.BigEndian.Uint16(r[:]) & 0x07ff
}
