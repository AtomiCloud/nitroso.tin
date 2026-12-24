package ktmb

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestLogoutSendsABody(t *testing.T) {
	for name, tc := range map[string]struct {
		accept string // the body KTMB is happy with
		bodies string
		ok     bool
	}{
		"any body will do":   {accept: "{}", bodies: "{}", ok: true},
		"it wants the token": {accept: `{"userData":"secret-token"}`, bodies: `{} {"userData":"secret-token"}`, ok: true},
		"it refuses":         {accept: "-", bodies: `{} {"userData":"secret-token"}`},
	} {
		t.Run(name, func(t *testing.T) {
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				bodies = append(bodies, string(raw))
				if r.URL.Path != "/v1/account/Logout" || r.Header.Get("userData") != "secret-token" || r.Header.Get("Content-Type") != "application/json" {
					t.Errorf("%s %v", r.URL.Path, r.Header)
				}
				if string(raw) == tc.accept {
					_, _ = w.Write([]byte(`{"status":true,"messages":[]}`))
					return
				}
				_, _ = w.Write([]byte(`{"status":false,"messages":["no"]}`))
			}))
			defer srv.Close()
			var out bytes.Buffer
			log := zerolog.New(&out)
			k := New(srv.URL, srv.URL, "sig", &log, nil, WarmConfig{})
			res, err := k.Logout("secret-token")
			if err != nil || res.Status != tc.ok || strings.Join(bodies, " ") != tc.bodies {
				t.Errorf("status %v, err %v, bodies %v", res.Status, err, bodies)
			}
			if strings.Contains(out.String(), "secret") {
				t.Errorf("the token is in the log: %s", out.String())
			}
		})
	}
}
