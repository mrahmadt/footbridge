package webhooks

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
)

// secretPrefix marks a webhook signing secret. The value after the prefix is
// standard base64 of the raw key bytes.
const secretPrefix = "whsec_"

func newSecret() ([]byte, error) {
	secret := make([]byte, 32)
	_, err := rand.Read(secret)
	return secret, err
}

// FormatSecret renders a secret for one-time display.
func FormatSecret(secret []byte) string {
	return secretPrefix + base64.StdEncoding.EncodeToString(secret)
}

// ParseSecret reverses FormatSecret.
func ParseSecret(value string) ([]byte, error) {
	encoded, ok := strings.CutPrefix(value, secretPrefix)
	if !ok {
		return nil, errors.New("secret must start with " + secretPrefix)
	}
	return base64.StdEncoding.DecodeString(encoded)
}

// Sign computes one signature over the exact request bytes:
// HMAC-SHA256(secret, "<webhook-id>.<timestamp>.<body>"), rendered as
// "v1,<base64>". This follows the Standard Webhooks signing scheme.
func Sign(secret []byte, webhookID string, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(webhookID))
	mac.Write([]byte{'.'})
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte{'.'})
	mac.Write(body)
	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// Verify checks a webhook-signature header value (space-separated
// signatures) against secret. Receivers must also check the timestamp.
func Verify(secret []byte, webhookID string, timestamp int64, body []byte, header string) bool {
	expected := Sign(secret, webhookID, timestamp, body)
	for _, candidate := range strings.Fields(header) {
		if hmac.Equal([]byte(candidate), []byte(expected)) {
			return true
		}
	}
	return false
}
