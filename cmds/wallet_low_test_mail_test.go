package cmds

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AtomiCloud/nitroso-tin/lib/zinc"
)

func TestWalletLowTestCallsOnceWithTestFlag(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1.0/Ops/ktmb-wallet-low" {
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
		}
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		if b["test"] != true {
			t.Errorf("body must carry test=true, got %v", b)
		}
		_, _ = w.Write([]byte(`{"recipients":1}`))
	}))
	defer srv.Close()
	zc, _ := zinc.NewClient(srv.URL)
	var out bytes.Buffer
	if err := runWalletLowTest(context.Background(), zc, &out); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !strings.Contains(out.String(), "status=200 recipients=1") {
		t.Errorf("calls=%d out=%q", calls, out.String())
	}
}

func TestWalletLowTestFailsOnErrorOrNobody(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"500":          {500, `{}`},
		"404":          {404, `{}`},
		"recipients 0": {200, `{"recipients":0}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		zc, _ := zinc.NewClient(srv.URL)
		var out bytes.Buffer
		if err := runWalletLowTest(context.Background(), zc, &out); err == nil {
			t.Errorf("%s: want a non-zero exit error", name)
		}
		if !strings.Contains(out.String(), "status=") {
			t.Errorf("%s: status must still be printed, got %q", name, out.String())
		}
		srv.Close()
	}
}
