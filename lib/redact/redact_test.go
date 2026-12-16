package redact

import (
	"strings"
	"testing"
)

// fakePassport is a synthetic passport-like value, never a real one.
const fakePassport = "X9999999Z"

func TestMessagesNeverEchoesContent(t *testing.T) {
	got := Messages([]string{"Duplicated passport number for onward trip : " + fakePassport + "."})
	if strings.Contains(got, fakePassport) || strings.Contains(got, "Duplicated") {
		t.Fatalf("Messages leaked content: %q", got)
	}
	if !strings.Contains(got, "1 ") {
		t.Fatalf("Messages should report the count, got %q", got)
	}
}

func TestBodyNeverEchoesContent(t *testing.T) {
	got := Body(`{"passport":"` + fakePassport + `"}`)
	if strings.Contains(got, fakePassport) {
		t.Fatalf("Body leaked content: %q", got)
	}
}

func TestIdentifierIsStableAndOpaque(t *testing.T) {
	a, b := Identifier("someone@example.com"), Identifier("someone@example.com")
	if a != b || a == Identifier("other@example.com") {
		t.Fatalf("Identifier not stable/distinct: %q %q", a, b)
	}
	if strings.Contains(a, "someone") || strings.Contains(a, "@") {
		t.Fatalf("Identifier leaked value: %q", a)
	}
}
