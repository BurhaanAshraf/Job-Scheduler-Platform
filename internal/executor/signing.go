package executor

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

const (
	HeaderSchedulerTimestamp = "X-Scheduler-Timestamp"
	HeaderSchedulerSignature = "X-Scheduler-Signature"

	DefaultMaxWebhookSkew = 5 * time.Minute
)

var (
	ErrMissingSecret    = errors.New("webhook secret not configured")
	ErrInvalidTimestamp = errors.New("missing or invalid scheduler timestamp")
	ErrTimestampSkew    = errors.New("scheduler timestamp outside allowed skew")
	ErrInvalidSignature = errors.New("invalid scheduler signature")
)

// SignWebhook computes the X-Scheduler-Timestamp and X-Scheduler-Signature
// headers over exact wire body bytes:
//
//	signature = "sha256=" + lowercaseHex(HMAC-SHA256(secret, unixTS + "." + rawBody))
func SignWebhook(secret []byte, unixTS int64, rawBody []byte) (string, string) {
	tsStr := strconv.FormatInt(unixTS, 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(tsStr))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return tsStr, sig
}

// VerifyWebhookSignature verifies X-Scheduler-Timestamp (overflow-safe ±maxSkew)
// and constant-time HMAC-SHA256 X-Scheduler-Signature over exact rawBody bytes.
func VerifyWebhookSignature(
	secret []byte,
	tsHeader string,
	sigHeader string,
	rawBody []byte,
	now time.Time,
	maxSkew time.Duration,
) error {
	if len(secret) == 0 {
		return ErrMissingSecret
	}
	if maxSkew <= 0 {
		maxSkew = DefaultMaxWebhookSkew
	}

	tsStr := strings.TrimSpace(tsHeader)
	if !isAllASCIIDigits(tsStr) {
		return ErrInvalidTimestamp
	}
	unixTS, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil || unixTS <= 0 {
		return ErrInvalidTimestamp
	}

	nowUTC := now.UTC()
	minAllowed := nowUTC.Add(-maxSkew)
	maxAllowed := nowUTC.Add(maxSkew)
	if unixTS < minAllowed.Unix() || unixTS > maxAllowed.Unix() {
		return ErrTimestampSkew
	}
	tsTime := time.Unix(unixTS, 0).UTC()
	if tsTime.Before(minAllowed) || tsTime.After(maxAllowed) {
		return ErrTimestampSkew
	}

	sigStr := strings.TrimSpace(sigHeader)
	const prefix = "sha256="
	if !strings.HasPrefix(sigStr, prefix) {
		return ErrInvalidSignature
	}
	providedDigest, err := hex.DecodeString(strings.TrimPrefix(sigStr, prefix))
	if err != nil || len(providedDigest) != sha256.Size {
		return ErrInvalidSignature
	}

	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(tsStr))
	mac.Write([]byte("."))
	mac.Write(rawBody)
	expectedDigest := mac.Sum(nil)

	if !hmac.Equal(expectedDigest, providedDigest) {
		return ErrInvalidSignature
	}
	return nil
}

func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
