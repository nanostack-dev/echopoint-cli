package chaos

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	signatureHeader    = "Stripe-Signature"
	signatureTolerance = 5 * time.Minute
)

func mac(secret string, t int64, body []byte) string {
	h := hmac.New(sha256.New, []byte(secret))
	h.Write([]byte(strconv.FormatInt(t, 10)))
	h.Write([]byte("."))
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// Sign builds a Stripe-Signature header value with only t and v1, over the
// raw body bytes.
func Sign(secret string, t int64, body []byte) string {
	return "t=" + strconv.FormatInt(t, 10) + ",v1=" + mac(secret, t, body)
}

// Verify checks a Stripe-Signature header: unknown entries (v0, ...) are
// ignored, any v1 may match, and t must be within the tolerance of now.
func Verify(secret, header string, body []byte, now time.Time) bool {
	var t int64
	var haveT bool
	var candidates []string
	for part := range strings.SplitSeq(header, ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch key {
		case "t":
			parsed, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return false
			}
			t, haveT = parsed, true
		case "v1":
			candidates = append(candidates, value)
		}
	}
	if !haveT || len(candidates) == 0 {
		return false
	}
	age := now.Sub(time.Unix(t, 0))
	if age > signatureTolerance || age < -signatureTolerance {
		return false
	}
	want := mac(secret, t, body)
	for _, c := range candidates {
		if hmac.Equal([]byte(c), []byte(want)) {
			return true
		}
	}
	return false
}

func unwrapURLError(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}
