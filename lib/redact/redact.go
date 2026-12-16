// Package redact holds helpers for keeping personal data and KTMB secrets out
// of logs and error strings. KTMB rejection messages echo passenger details
// (e.g. "Duplicated passport number for onward trip : <passport>."), and KTMB
// response bodies / session tokens (UserData, BookingData, PassengerData) are
// credentials, so none of them may be logged verbatim.
package redact

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Messages summarises KTMB messages without exposing their content.
func Messages(messages []string) string {
	return fmt.Sprintf("%d KTMB message(s) redacted", len(messages))
}

// Body summarises an upstream response body without exposing its content.
func Body(body string) string {
	return fmt.Sprintf("<%d byte body redacted>", len(body))
}

// Identifier returns a short stable fingerprint of a sensitive identifier
// (e.g. an email) so log lines can still be correlated without leaking it.
func Identifier(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:4])
}
