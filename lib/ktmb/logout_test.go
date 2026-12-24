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
		status int // the HTTP status of a refusal, 0 = 200
		ok     bool
		fails  bool
	}{
		"any body will do":      {accept: "{}", bodies: "{}", ok: true},
		"it wants the token":    {accept: `{"userData":"secret-token"}`, bodies: `{} {"userData":"secret-token"}`, ok: true},
		"400 without the token": {accept: `{"userData":"secret-token"}`, bodies: `{} {"userData":"secret-token"}`, status: 400, ok: true},
		"400 in any case":       {accept: "-", bodies: `{} {"userData":"secret-token"}`, status: 400, fails: true},
		"it refuses":            {accept: "-", bodies: `{} {"userData":"secret-token"}`},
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
				if tc.status != 0 {
					w.WriteHeader(tc.status)
				}
				_, _ = w.Write([]byte(`{"status":false,"messages":["The value secret-token is not valid"]}`))
			}))
			defer srv.Close()
			var out bytes.Buffer
			log := zerolog.New(&out)
			k := New(srv.URL, srv.URL, "sig", &log, nil, WarmConfig{})
			res, err := k.Logout("secret-token")
			if (err != nil) != tc.fails || res.Status != tc.ok || strings.Join(bodies, " ") != tc.bodies {
				t.Errorf("status %v, err %v, bodies %v", res.Status, err, bodies)
			}
			if strings.Contains(out.String(), "secret") {
				t.Errorf("the token is in the log: %s", out.String())
			}
		})
	}
}
