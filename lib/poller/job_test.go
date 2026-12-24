package poller

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/lib/pool"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// a test-only key, built from pieces so no secret scanner mistakes it for a real one
var testKey = strings.Repeat("0123", 8)

const (
	testEmail = "pool-one@example.test"
	testToken = "plain-ktmb-userdata-token"
)

// creatorWithPool builds a job creator over an in-memory pool holding one account, and returns
// that account as the poller would pick it. No kube client, no real redis.
func creatorWithPool(t *testing.T, seal bool) (HeliumJobCreator, pool.Account) {
	t.Helper()
	l := zerolog.Nop()
	mr := miniredis.RunT(t)
	enc := encryptor.NewSymEncryptor[string](testKey, &l)
	sealed, err := enc.Encrypt(testToken)
	if err != nil {
		t.Fatal(err)
	}
	mr.HSet("ktmb:pool", testEmail, sealed)
	p := pool.New(nil, &otelredis.OtelRedis{Client: redis.NewClient(&redis.Options{Addr: mr.Addr()})},
		&l, "ktmb:pool", enc, nil)
	h := HeliumJobCreator{
		namespace:    "nitroso",
		image:        "ghcr.io/example/helium",
		version:      "1.0.0",
		appConfig:    config.AppConfig{Landscape: "raichu", Platform: "nitroso"},
		configMapRef: "helium-pollee-config",
		secretRef:    "helium",
		logger:       &l,
		pool:         &p,
		sealSessions: seal,
	}
	acct, err := p.PickAccount(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return h, acct
}

func TestSealedJobHoldsNoTokenAnywhere(t *testing.T) {
	h, acct := creatorWithPool(t, true)
	jb, err := h.buildMultiJob([]HeliumJob{{Date: "05-01-2027", From: "JToW"}}, 10, acct)
	if err != nil {
		t.Fatal(err)
	}

	// the whole rendered Job, as the cluster would store it: command, env, volumes, labels, everything
	whole, err := json.Marshal(jb)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{testToken, testEmail, testKey} {
		if strings.Contains(string(whole), secret) {
			t.Fatalf("the rendered Job holds %q", secret)
		}
	}
	if strings.Contains(string(whole), `\"token\"`) {
		t.Fatal("the settings carry a token field")
	}

	// what is there: the sealed session and the account's short id, in -s
	cmd := jb.Spec.Template.Spec.Containers[0].Command
	settings := argAfter(t, cmd, "-s")
	var got []HeliumSetting
	if err := json.Unmarshal([]byte(settings), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Token != "" || got[0].Sealed != acct.Sealed ||
		got[0].Account != acct.ID || got[0].AccountFp != acct.Fp {
		t.Fatalf("settings were %+v", got)
	}
	if got[0].Mode != "mobile" || got[0].Type != "held" || got[0].Delay != 10 || !got[0].SpoofIp || got[0].Proxy {
		t.Fatalf("the stream itself changed: %+v", got[0])
	}
	// and the sealed text opens with the key to exactly the token
	if tok, err := h.pool.Open(acct); err != nil || tok != testToken {
		t.Fatalf("Open gave %q %v", tok, err)
	}
	if argAfter(t, cmd, "-i") != "120" || argAfter(t, cmd, "-d") != `[{"date":"05-01-2027","from":"JToW"}]` {
		t.Fatalf("the command changed: %v", cmd[:5])
	}
}

// With the switch off the Job is what it always was: the plain token, no account fields, and the
// exact command. The golden is the whole rendered Job (only the random name is normalised).
func TestSwitchOffJobIsExactlyTodays(t *testing.T) {
	h, acct := creatorWithPool(t, false)
	jb, err := h.buildMultiJob([]HeliumJob{{Date: "05-01-2027", From: "JToW"}}, 10, acct)
	if err != nil {
		t.Fatal(err)
	}
	cmd := jb.Spec.Template.Spec.Containers[0].Command
	wantSettings := `[{"mode":"mobile","type":"held","delay":10,"proxy":false,"spoofIp":true,"token":"` + testToken + `"}]`
	if got := argAfter(t, cmd, "-s"); got != wantSettings {
		t.Fatalf("settings changed:\n got  %s\n want %s", got, wantSettings)
	}
	jb.Name = "helium-pollee-NAME"
	// compared as JSON values: the formatter may lay the golden file out differently
	rendered, err := json.Marshal(jb)
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/multi_job_today.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var gotV, wantV any
	if err := json.Unmarshal(rendered, &gotV); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &wantV); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotV, wantV) {
		t.Fatalf("the Job with the switch off differs from today's (testdata/multi_job_today.golden.json):\n%s", rendered)
	}
}

func argAfter(t *testing.T, cmd []string, flag string) string {
	t.Helper()
	for i, c := range cmd {
		if c == flag && i+1 < len(cmd) {
			return cmd[i+1]
		}
	}
	t.Fatalf("no %s in %v", flag, cmd[:4])
	return ""
}
