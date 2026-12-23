package ktmb

import (
	"bytes"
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
