package session

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"time"
)

// NewUUID mints a session token: a random UUIDv7 per RFC 9562 — 48 bits of
// unix-millisecond timestamp, version 7, RFC variant, the rest crypto/rand —
// so store listings sort chronologically for free (§2.2). Hand-rolled to
// keep the deliberate dependency pin at sqlite/x-net/websocket only.
func NewUUID() string {
	var b [16]byte
	rand.Read(b[:]) // never fails (Go ≥ 1.24): it fills b or dies
	ms := uint64(time.Now().UnixMilli())
	binary.BigEndian.PutUint16(b[0:2], uint16(ms>>32))
	binary.BigEndian.PutUint32(b[2:6], uint32(ms))
	b[6] = b[6]&0x0f | 0x70 // version 7
	b[8] = b[8]&0x3f | 0x80 // variant 10xx
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
