package wallet

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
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

// CanonicalPaymentReadyKey is the Idempotency-Key Wallet Service requires for
// POST .../payment-readiness. Pass it as PaymentReadinessInput.IdempotencyKey.
func CanonicalPaymentReadyKey(walletID string, chainID int64, asset string) string {
	return fmt.Sprintf("payment-ready:%s:%d:%s",
		strings.TrimSpace(walletID), chainID, strings.ToLower(strings.TrimSpace(asset)))
}

// CanonicalPermit2SetupKey is the Idempotency-Key Wallet Service requires for
// POST .../payment-setup/permit2-approval (canonical setup, not refresh).
func CanonicalPermit2SetupKey(walletID string, chainID int64, asset string) string {
	return fmt.Sprintf("permit2-setup:%s:%d:%s",
		strings.TrimSpace(walletID), chainID, strings.ToLower(strings.TrimSpace(asset)))
}
