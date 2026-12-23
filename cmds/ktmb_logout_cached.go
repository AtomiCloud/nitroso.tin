package cmds

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// logoutCached ends the KTMB sessions that this environment's tin left in its own Redis:
// KTMB refuses a second login while one is open. It only reads Redis, so tin has to log in
// again afterwards. The tokens are never logged.
func (state *State) logoutCached(ctx context.Context, k *ktmb.Ktmb) error {
	cfg := state.Config
	mainRedis := otelredis.New(cfg.Cache["main"])
	defer func() { _ = mainRedis.Close() }()
	encr := encryptor.NewSymEncryptor[ktmb.LoginRes](cfg.Encryptor.Key, state.Logger)
	sources := []tokenSource{
		{"login session", func() (string, error) { return mainRedis.Get(ctx, cfg.Ktmb.LoginKey).Result() }},
		{"user data", func() (string, error) { return mainRedis.Get(ctx, cfg.Enricher.UserDataKey).Result() }},
		// only the entry of this account, the other accounts of the pool stay as they are
		{"pool entry", func() (string, error) { return mainRedis.HGet(ctx, cfg.Pool.Key, cfg.Enricher.Email).Result() }},
	}
	return logoutTokens(sources, encr.Decrypt, k.Logout, time.Second, state.Logger)
}

type tokenSource struct {
	name string
	read func() (string, error)
}

func logoutTokens(sources []tokenSource, decrypt func(string) (string, error),
	logout func(string) (ktmb.GenericRes[*interface{}], error), pause time.Duration, log *zerolog.Logger) error {
	var tokens []string
	var failed error
	for _, source := range sources {
		encrypted, err := source.read()
		if errors.Is(err, redis.Nil) {
			log.Info().Str("source", source.name).Msg("nothing cached")
			continue
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("could not read the %s: %w", source.name, err))
			continue
		}
		token, err := decrypt(encrypted)
		if err != nil || token == "" {
			failed = errors.Join(failed, fmt.Errorf("could not decrypt the %s", source.name))
			continue
		}
		known := slices.Contains(tokens, token)
		log.Info().Str("source", source.name).Bool("sameAsBefore", known).Msg("found a session")
		if !known {
			tokens = append(tokens, token)
		}
	}
	ended := 0
	for i, token := range tokens {
		var err error
		for try := 0; try < 3; try++ {
			var res ktmb.GenericRes[*interface{}]
			if res, err = logout(token); err == nil && res.Status {
				ended++
				break
			} else if err == nil {
				// KTMB answered: the session is over already, or it does not know it
				err = fmt.Errorf("KTMB refused the logout: %v", res.Messages)
				break
			}
			time.Sleep(pause)
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("session %d: %w", i+1, err))
		}
	}
	log.Info().Int("sessions", len(tokens)).Msgf("logged out %d session(s)", ended)
	return failed
}
