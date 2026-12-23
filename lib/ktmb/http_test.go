package ktmb

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestHTTPClientHasTotalTimeout(t *testing.T) {
	client := newHTTPClient(nil, nil, 0)
	if client.Timeout != 60*time.Second {
		t.Fatalf("HTTP timeout = %s, want 60s", client.Timeout)
	}
}

func TestSendWithContextReturnsTypedHTTPStatusError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"messages":["rate limit"]}`))
	}))
	defer server.Close()
	logger := zerolog.Nop()
	client := NewHttp[map[string]string, map[string]string](HttpConfig{Url: server.URL, Header: map[string]string{}, logger: &logger, client: server.Client()})
	_, err := client.SendWithContext(context.Background(), http.MethodPost, "reserve", map[string]string{"x": "y"})
	var statusErr *HttpStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusTooManyRequests || statusErr.Body == "" {
		t.Fatalf("err = %#v, want typed 429 with body", err)
	}
}

func TestSendWithContextHonorsCancellation(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer server.Close()
	logger := zerolog.Nop()
	client := NewHttp[map[string]string, map[string]string](HttpConfig{Url: server.URL, Header: map[string]string{}, logger: &logger, client: server.Client()})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	_, err := client.SendWithContext(ctx, http.MethodPost, "reserve", map[string]string{})
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context deadline", err)
	}
}

func TestHTTPFailureLogsAndErrorOmitUpstreamBody(t *testing.T) {
	const secret = "X9999999Z"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"messages":["Duplicated passport number for onward trip : ` + secret + `."]}`))
	}))
	defer server.Close()
	var logs bytes.Buffer
	logger := zerolog.New(&logs)
	client := NewHttp[map[string]string, map[string]string](HttpConfig{Url: server.URL, Header: map[string]string{}, logger: &logger, client: server.Client()})
	_, err := client.SendWith(http.MethodPost, "x", map[string]string{"a": "b"})
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(logs.String(), secret) || strings.Contains(err.Error(), secret) {
		t.Fatalf("upstream body leaked. logs=%q err=%q", logs.String(), err.Error())
	}
	var statusErr *HttpStatusError
	if !errors.As(err, &statusErr) || !strings.Contains(statusErr.Body, secret) {
		t.Fatal("typed error must still carry the body for callers that classify it")
	}
}
