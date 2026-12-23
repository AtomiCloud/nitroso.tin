package ktmb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

type tlsServer struct {
	*httptest.Server
	short, full, tcp atomic.Int32 // handshakes with the short and the default list, TCP connections
}

// newTLSServer accepts only the given curves; drop closes the connection instead of refusing it politely
func newTLSServer(t *testing.T, curves []tls.CurveID, drop bool) *tlsServer {
	s := &tlsServer{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	s.Config.ErrorLog = nil
	s.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			s.tcp.Add(1)
		}
	}
	s.TLS = &tls.Config{CurvePreferences: curves, GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
		if slices.Contains(h.SupportedCurves, tls.CurveP521) {
			s.full.Add(1)
			return nil, nil
		}
		s.short.Add(1)
		if drop {
			_ = h.Conn.Close()
		}
		return nil, nil
	}}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}

func fastClient(s *tlsServer, trusted bool) (*fastTLS, *http.Client) {
	logger := zerolog.Nop()
	roots := x509.NewCertPool()
	if trusted {
		roots.AddCert(s.Certificate())
	}
	f := &fastTLS{dial: (&net.Dialer{}).DialContext, base: &tls.Config{RootCAs: roots}, logger: &logger}
	return f, &http.Client{Transport: &http.Transport{DialTLSContext: f.dialTLS, ForceAttemptHTTP2: true, DisableKeepAlives: true}, Timeout: 10 * time.Second}
}

func TestFastTLS(t *testing.T) {
	p521 := []tls.CurveID{tls.CurveP521}
	for name, tc := range map[string]struct {
		curves      []tls.CurveID
		drop        bool
		short, full int32
		refused     bool
	}{
		"KTMB takes the short list":                        {curves: nil, short: 3, full: 0},
		"KTMB refuses it: no call fails, default from now": {curves: p521, short: 1, full: 3, refused: true},
		"KTMB hangs up on it: the same":                    {curves: p521, drop: true, short: 1, full: 3, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTLSServer(t, tc.curves, tc.drop)
			f, client := fastClient(s, true)
			for i := 0; i < 3; i++ {
				res, err := client.Get(s.URL)
				if err != nil {
					t.Fatalf("call %d failed: %v", i, err)
				}
				_ = res.Body.Close()
			}
			if s.short.Load() != tc.short || s.full.Load() != tc.full || f.refused.Load() != tc.refused {
				t.Errorf("short %d, default %d, refused %v; want %d, %d, %v", s.short.Load(), s.full.Load(), f.refused.Load(), tc.short, tc.full, tc.refused)
			}
		})
	}
}

func TestFastTLSStillChecksTheCertificateAndTheVersion(t *testing.T) {
	s := newTLSServer(t, nil, false)
	f, client := fastClient(s, false)
	if _, err := client.Get(s.URL); err == nil {
		t.Error("an unknown certificate was accepted")
	}
	if f.refused.Load() {
		t.Error("a bad certificate is not about the curves")
	}

	old := newTLSServer(t, nil, false)
	old.TLS.MaxVersion = tls.VersionTLS11
	old.TLS.GetConfigForClient = nil
	if _, client = fastClient(old, true); client != nil {
		if _, err := client.Get(old.URL); err == nil {
			t.Error("TLS 1.1 was accepted")
		}
	}
}

func TestAFailedConnectDoesNotTurnTheShortListOff(t *testing.T) {
	s := newTLSServer(t, nil, false)
	f, client := fastClient(s, true)
	dial, dials := f.dial, 0
	f.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dials++; dials == 1 {
			return nil, errors.New("connection refused")
		}
		return dial(ctx, network, addr)
	}
	if _, err := client.Get(s.URL); err == nil || dials != 1 {
		t.Errorf("err %v after %d connects, want the error of the first one", err, dials)
	}
	if res, err := client.Get(s.URL); err != nil || s.short.Load() != 1 || f.refused.Load() {
		t.Errorf("err %v, short %d, refused %v: want the short list again", err, s.short.Load(), f.refused.Load())
	} else {
		_ = res.Body.Close()
	}
}

func TestFastTLSGivesUpWithItsCaller(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // accepts, never answers
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	logger := zerolog.Nop()
	f := &fastTLS{dial: (&net.Dialer{}).DialContext, logger: &logger}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err = f.dialTLS(ctx, "tcp", ln.Addr().String()); err == nil || time.Since(start) > 2*time.Second {
		t.Errorf("err %v after %v", err, time.Since(start))
	}
	if f.refused.Load() {
		t.Error("a slow server is not about the curves")
	}
}
