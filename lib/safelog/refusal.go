package safelog

import (
	"regexp"
	"slices"
	"strings"
)

// KTMB explains a refusal in a sentence that can name the passenger, for example
// "Duplicated passport number for onward trip : A1234567.". The sentence itself is needed to
// understand what happens, so it stays and only the parts that can be personal are masked:
// everything after a colon, words with digits, addresses, and names (capitals inside a sentence).

// openers are the words a KTMB sentence may start with. Another first word could be a name.
var openers = []string{
	"you", "your", "not", "no", "the", "this", "there", "please", "duplicate", "duplicated", "invalid", "failed", "unable",
	"booking", "ticket", "passenger", "passport", "payment", "seat", "seats", "session", "service", "system", "server", "sorry", "error",
	"insufficient", "internal", "unauthorized", "something", "trip", "train", "wallet", "amount", "user", "account", "maximum", "exceeded",
	"kindly", "try", "request", "an", "a", "we", "it", "is", "in", "refund", "cannot", "can",
}

var (
	plainNumber = regexp.MustCompile(`^\W*\d{1,2}\W*$`)
	hasDigit    = regexp.MustCompile(`\d`)
	hasCapital  = regexp.MustCompile(`\p{Lu}`)
	lettersOnly = regexp.MustCompile(`[^\p{L}]`)
)

// Refusal masks what can be personal in one message of KTMB
func Refusal(message string) string {
	text, _, cut := strings.Cut(message, ":")
	words := strings.Fields(text)
	start := true
	for i, word := range words {
		bare := lettersOnly.ReplaceAllString(word, "")
		switch {
		case plainNumber.MatchString(word):
		case hasDigit.MatchString(word), strings.Contains(word, "@"):
			words[i] = "***"
		case hasCapital.MatchString(bare) && !(start && slices.Contains(openers, strings.ToLower(bare))):
			words[i] = "***"
		}
		start = strings.HasSuffix(word, ".") || strings.HasSuffix(word, "!") || strings.HasSuffix(word, "?")
	}
	out := strings.Join(words, " ")
	if cut {
		out += ": ***"
	}
	return out
}

// Refusals masks every message of a KTMB answer
func Refusals(messages []string) []string {
	out := make([]string, len(messages))
	for i, message := range messages {
		out[i] = Refusal(message)
	}
	return out
}
