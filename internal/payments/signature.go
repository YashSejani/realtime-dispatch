// Package payments receives signed events from the payment provider.
package payments

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"

	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
)

// tolerance is how old (or how far in the future) a signed timestamp may be. It
// limits how long a captured request can be replayed.
const tolerance = 5 * time.Minute

// Sign returns the X-Signature header for body, as the provider would send it.
func Sign(secret string, at time.Time, body []byte) string {
	t := strconv.FormatInt(at.Unix(), 10)
	return "t=" + t + ",v1=" + hex.EncodeToString(mac(secret, t, body))
}

// mac covers the timestamp and the body, so neither can be changed on its own.
func mac(secret, timestamp string, body []byte) []byte {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(timestamp + "."))
	h.Write(body)
	return h.Sum(nil)
}

// verify checks "t=<unix>,v1=<hex>[,v1=<hex>...]" against the raw body. Several v1
// values are allowed because providers send two while rotating their secret.
func verify(secret, header string, body []byte, now time.Time) error {
	var timestamp string
	var signatures [][]byte
	for part := range strings.SplitSeq(header, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch name {
		case "t":
			timestamp = value
		case "v1":
			sig, err := hex.DecodeString(value)
			if err != nil {
				return apierr.ErrBadSignatureHeader
			}
			signatures = append(signatures, sig)
		}
	}
	t, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || len(signatures) == 0 {
		return apierr.ErrBadSignatureHeader
	}
	if limit := int64(tolerance.Seconds()); t < now.Unix()-limit || t > now.Unix()+limit {
		return apierr.ErrStaleSignature
	}
	expected := mac(secret, timestamp, body)
	for _, sig := range signatures {
		// hmac.Equal takes the same time wherever the bytes differ, so an attacker
		// can't discover the signature byte by byte from response times.
		if hmac.Equal(sig, expected) {
			return nil
		}
	}
	return apierr.ErrInvalidSignature
}
