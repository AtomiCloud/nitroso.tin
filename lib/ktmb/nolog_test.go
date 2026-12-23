package ktmb

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestALoginAnswerIsNeverLogged(t *testing.T) {
	// the balance as a text cannot be decoded
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":true,"data":{"userData":"the-session-token","eWalletAmount":"many"}}`))
	}))
	defer server.Close()
	var out bytes.Buffer
	log := zerolog.New(&out)
	k := New(server.URL, server.URL, "", &log, nil, WarmConfig{})
	if _, err := k.Login("a@b.c", "the-password"); err == nil {
		t.Fatal("the answer was decoded")
	}
	if !strings.Contains(out.String(), "Failed to decode response") {
		t.Errorf("no error in the log: %s", out.String())
	}
	if strings.Contains(out.String(), "the-session-token") || strings.Contains(out.String(), "the-password") {
		t.Errorf("a secret is in the log: %s", out.String())
	}
}

func TestARefusalIsNeverLoggedWhole(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("passport-of-a-customer"))
	}))
	defer server.Close()
	var out bytes.Buffer
	log := zerolog.New(&out)
	k := New(server.URL, server.URL, "", &log, nil, WarmConfig{})
	_, err := k.Reserve("u", "a", "s", "t")
	var refused *HttpStatusError
	if !errors.As(err, &refused) || refused.StatusCode != 403 || refused.Body != "passport-of-a-customer" {
		t.Fatalf("the caller needs the status and the body: %v", err)
	}
	if text := out.String() + err.Error(); strings.Contains(text, "passport-of") || !strings.Contains(text, "403") {
		t.Errorf("log: %s", text)
	}
}
