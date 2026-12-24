package cmds

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

func TestTokenKeeper(t *testing.T) {
	ctx := context.Background()
	setup := func(landscape string) (*miniredis.Miniredis, *tokenKeeper, *bytes.Buffer) {
		mr := miniredis.RunT(t)
		var out bytes.Buffer
		log := zerolog.New(&out)
		return mr, &tokenKeeper{redis: redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1}), key: "login-session", landscape: landscape,
			encrypt: func(s string) (string, error) { return "sealed:" + s, nil }, log: &log}, &out
	}

	t.Run("kept after the login, gone after the confirmed logout", func(t *testing.T) {
		mr, k, out := setup("pikachu")
		if err := errors.Join(k.ready(ctx), k.keep(ctx, "my-token")); err != nil {
			t.Fatal(err)
		}
		if got, _ := mr.Get("login-session"); got != "sealed:my-token" || mr.TTL("login-session") != 0 {
			t.Errorf("stored %q", got)
		}
		if err := k.drop(ctx); err != nil || mr.Exists("login-session") {
			t.Errorf("err %v, keys %v", err, mr.Keys())
		}
		if strings.Contains(out.String(), "my-token") {
			t.Errorf("the token is in the log: %s", out.String())
		}
	})
	t.Run("not on production", func(t *testing.T) {
		mr, k, _ := setup("raichu")
		if k.ready(ctx) == nil || len(mr.Keys()) != 0 {
			t.Error("allowed")
		}
	})
	t.Run("a session that is there stays, and there is no login", func(t *testing.T) {
		mr, k, _ := setup("pikachu")
		_ = mr.Set("login-session", "old")
		if k.ready(ctx) == nil {
			t.Error("allowed")
		}
		if k.keep(ctx, "my-token") == nil {
			t.Error("overwritten")
		}
		_ = k.drop(ctx)
		if got, _ := mr.Get("login-session"); got != "old" {
			t.Errorf("now %q", got)
		}
	})
	t.Run("drop leaves a newer session alone", func(t *testing.T) {
		mr, k, _ := setup("pikachu")
		if err := k.keep(ctx, "my-token"); err != nil {
			t.Fatal(err)
		}
		_ = mr.Set("login-session", "newer")
		_ = k.drop(ctx)
		if got, _ := mr.Get("login-session"); got != "newer" {
			t.Errorf("now %q", got)
		}
	})
	t.Run("Redis is away", func(t *testing.T) {
		mr, k, _ := setup("pikachu")
		mr.Close()
		if k.ready(ctx) == nil || k.keep(ctx, "my-token") == nil {
			t.Error("no error")
		}
	})
}
