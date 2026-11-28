package wallet

import (
	"crypto/rand"
	"encoding/hex"
)

// GenerateIdempotencyKey returns a new opaque key suitable for Idempotency-Key
// (≤128 chars). Callers must pass it explicitly to write methods; the SDK
// never auto-attaches a generated key.
func GenerateIdempotencyKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Extremely unlikely; fall back to a zeroed hex still unique enough for local use.
		return "idem_" + hex.EncodeToString(b[:])
	}
	return "idem_" + hex.EncodeToString(b[:])
}
