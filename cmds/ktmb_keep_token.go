package cmds

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// tokenKeeper keeps the token of a test's login where tin keeps its own, until KTMB has confirmed
// the logout. Only the token can end a session: without a copy, a test that dies or a logout that
// is refused would lock the account.
type tokenKeeper struct {
	redis     redis.Cmdable
	key       string // ktmb.loginKey
	landscape string
	encrypt   func(string) (string, error)
	pause     time.Duration
	log       *zerolog.Logger
	kept      string // the encrypted value that stands in Redis
}

// ready must pass before the login: nobody else's session may be there, and Redis must take a write
func (t *tokenKeeper) ready(ctx context.Context) error {
	if t.landscape != "pikachu" && t.landscape != "lapras" {
		return errors.New("a test login may only be stored on staging")
	}
	n, err := t.redis.Exists(ctx, t.key).Result()
	if err != nil {
		return err
	}
	if n != 0 {
		return errors.New("a session is already cached: end it with logout-cached first, no login")
	}
	if _, err := t.encrypt("probe"); err != nil {
		return err
	}
	return t.redis.Set(ctx, t.key+":test-probe", "1", 5*time.Second).Err()
}

// keep must run directly after the login
func (t *tokenKeeper) keep(ctx context.Context, token string) error {
	encrypted, err := t.encrypt(token)
	for try := 0; try < 5 && err == nil; try++ {
		var stored bool
		// after a lost answer the value can already be there: it is ours
		if stored, err = t.redis.SetNX(ctx, t.key, encrypted, 0).Result(); err == nil && !stored {
			var there string
			if there, err = t.redis.Get(ctx, t.key).Result(); err == nil && there != encrypted {
				return errors.New("another session was cached in the meantime")
			}
		}
		if err == nil {
			t.kept = encrypted
			t.log.Info().Str("fingerprint", fingerprint(token)).Str("key", t.key).Msg("The token of this login is kept until KTMB confirms the logout")
			return nil
		}
		time.Sleep(t.pause)
		if try < 4 {
			err = nil
		}
	}
	return fmt.Errorf("could not keep the token: %w", err)
}

// drop must only run after KTMB has confirmed the logout. It deletes our own value and no other.
func (t *tokenKeeper) drop(ctx context.Context) error {
	if t.kept == "" {
		return nil
	}
	const script = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end return 0`
	return t.redis.Eval(ctx, script, []string{t.key}, t.kept).Err()
}
