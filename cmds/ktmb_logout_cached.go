package cmds

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// logoutCached ends the KTMB sessions that this environment's tin left in its own Redis:
// KTMB refuses a second login while one is open. It only touches a session that is PROVEN to
// belong to this environment's account. A token is deleted from Redis only after KTMB confirmed
// its logout, and only if Redis still has the same value. The tokens are never logged.
func (state *State) logoutCached(ctx context.Context, k *ktmb.Ktmb, dryRun bool, approved string) error {
	cfg := state.Config
	mainRedis := otelredis.New(cfg.Cache["main"])
	defer func() { _ = mainRedis.Close() }()
	encr := encryptor.NewSymEncryptor[ktmb.LoginRes](cfg.Encryptor.Key, state.Logger)
	forgetKey := func(key string) func(string) error {
		return func(encrypted string) error {
			const script = `if redis.call("GET", KEYS[1]) == ARGV[1] then return redis.call("DEL", KEYS[1]) end return 0`
			return mainRedis.Eval(context.WithoutCancel(ctx), script, []string{key}, encrypted).Err()
		}
	}
	l := logoutCached{
		account: cfg.Enricher.Email,
		sources: []tokenSource{
			{"login session", func() (string, error) { return mainRedis.Get(ctx, cfg.Ktmb.LoginKey).Result() }, forgetKey(cfg.Ktmb.LoginKey)},
			{"user data", func() (string, error) { return mainRedis.Get(ctx, cfg.Enricher.UserDataKey).Result() }, forgetKey(cfg.Enricher.UserDataKey)},
			// only the entry of this account, the other accounts of the pool stay as they are
			{"pool entry", func() (string, error) { return mainRedis.HGet(ctx, cfg.Pool.Key, cfg.Enricher.Email).Result() }, func(encrypted string) error {
				const script = `if redis.call("HGET", KEYS[1], ARGV[1]) == ARGV[2] then return redis.call("HDEL", KEYS[1], ARGV[1]) end return 0`
				return mainRedis.Eval(context.WithoutCancel(ctx), script, []string{cfg.Pool.Key}, cfg.Enricher.Email, encrypted).Err()
			}},
		},
		decrypt: encr.Decrypt,
		// the list of upcoming tickets: a call that only reads
		tickets: func(token string) (ktmb.GenericRes[json.RawMessage], error) {
			client := ktmb.NewHttp[ktmb.TicketListReq, ktmb.GenericRes[json.RawMessage]](k.NewApi())
			return client.SendWithContext(ctx, "POST", "v1/booking/UpcomingShuttleList", ktmb.TicketListReq{Page: 1},
				map[string]string{"Host": "online-api.ktmb.com.my"}, map[string]string{"userData": token})
		},
		logout:   k.Logout,
		dryRun:   dryRun,
		approved: approved,
		pause:    time.Second,
		log:      state.Logger,
	}
	return l.run()
}

// fingerprintCached only says which sessions tin has in this environment's Redis: two reads, no
// call to KTMB, no write. Two environments with different fingerprints have different sessions.
func (state *State) fingerprintCached(ctx context.Context) error {
	cfg := state.Config
	mainRedis := otelredis.New(cfg.Cache["main"])
	defer func() { _ = mainRedis.Close() }()
	encr := encryptor.NewSymEncryptor[ktmb.LoginRes](cfg.Encryptor.Key, state.Logger)
	return printFingerprints([]string{cfg.Ktmb.LoginKey, cfg.Enricher.UserDataKey},
		func(key string) (string, error) { return mainRedis.Get(ctx, key).Result() }, encr.Decrypt, state.Logger)
}

func printFingerprints(keys []string, read func(key string) (string, error), decrypt func(string) (string, error), log *zerolog.Logger) error {
	var failed error
	for _, key := range keys {
		encrypted, err := read(key)
		if errors.Is(err, redis.Nil) {
			log.Info().Str("source", key).Msg("nothing cached")
			continue
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("could not read %s: %w", key, err))
			continue
		}
		token, err := decrypt(encrypted)
		if err != nil || token == "" {
			failed = errors.Join(failed, fmt.Errorf("could not decrypt %s", key))
			continue
		}
		log.Info().Str("source", key).Str("fingerprint", fingerprint(token)).Int("length", len(token)).Msg("cached session")
	}
	return failed
}

type tokenSource struct {
	name string
	read func() (string, error)
	// forget deletes the value that was read, unless something newer stands there
	forget func(encrypted string) error
}

type logoutCached struct {
	account string
	sources []tokenSource
	decrypt func(string) (string, error)
	tickets func(string) (ktmb.GenericRes[json.RawMessage], error)
	logout  func(string) (ktmb.GenericRes[*interface{}], error)
	dryRun  bool
	// approved is the fingerprint of a session whose account KTMB does not name, and that a person
	// has decided about. It is still only ended when its account has no upcoming booking at all.
	approved string
	pause    time.Duration
	log      *zerolog.Logger
}

func (l logoutCached) run() error {
	var tokens []string
	var forget [][]func() error // per token, every place it was found in
	var failed error
	for _, source := range l.sources {
		encrypted, err := source.read()
		if errors.Is(err, redis.Nil) {
			l.log.Info().Str("source", source.name).Msg("nothing cached")
			continue
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("could not read the %s: %w", source.name, err))
			continue
		}
		token, err := l.decrypt(encrypted)
		if err != nil || token == "" {
			failed = errors.Join(failed, fmt.Errorf("could not decrypt the %s", source.name))
			continue
		}
		n := slices.Index(tokens, token)
		if n < 0 {
			tokens, forget, n = append(tokens, token), append(forget, nil), len(tokens)
		}
		drop := source.forget // go 1.21: the loop variable is one and the same in every round
		forget[n] = append(forget[n], func() error { return drop(encrypted) })
		l.log.Info().Str("source", source.name).Int("token", n+1).Msg("found a session")
	}

	ended := 0
	for i, token := range tokens {
		mine, why := l.isMine(i+1, token)
		if !mine {
			l.log.Warn().Msgf("SKIPPED token #%d: %s", i+1, why)
			continue
		}
		if l.dryRun {
			l.log.Info().Msgf("token #%d can be logged out (%s), a run without --dry-run logs it out", i+1, why)
			continue
		}
		if err := l.end(token); err != nil {
			failed = errors.Join(failed, fmt.Errorf("token #%d: %w", i+1, err))
			continue
		}
		ended++
		for _, f := range forget[i] {
			if err := f(); err != nil {
				failed = errors.Join(failed, fmt.Errorf("token #%d is logged out but still in Redis, delete it: %w", i+1, err))
			}
		}
	}
	l.log.Info().Int("sessions", len(tokens)).Bool("dryRun", l.dryRun).Msgf("logged out %d session(s)", ended)
	return failed
}

// isMine is only true when the token itself, or KTMB's answer to it, names our account and
// no other one.
func (l logoutCached) isMine(n int, token string) (bool, string) {
	inside := emails(readable(token)...)
	line := l.log.Info().Int("token", n).Int("length", len(token)).Str("fingerprint", fingerprint(token)).Strs("accountsInTheToken", masked(inside))

	res, err := l.tickets(token)
	var answered []string
	empty := false
	if err == nil && res.Status {
		answered = emails(plain(res.Data))
		// a pointer: a count that is missing is not the same as zero
		var list struct {
			TotalCount *int64            `json:"totalCount"`
			Bookings   []json.RawMessage `json:"bookings"`
		}
		decoded := json.Unmarshal(res.Data, &list)
		if list.TotalCount != nil {
			line = line.Int64("upcomingBookings", *list.TotalCount)
		}
		empty = decoded == nil && list.TotalCount != nil && *list.TotalCount == 0 && len(list.Bookings) == 0
		line = line.Str("ktmb", "accepts it").Int("bookingsInTheAnswer", len(list.Bookings)).Bool("provenEmpty", empty).Strs("accountsInTheAnswer", masked(answered))
	} else if err == nil {
		line = line.Str("ktmb", "refuses it").Strs("messages", res.Messages)
	} else {
		line = line.Str("ktmb", "no usable answer")
	}
	line.Msg("Whose session is it")

	// what stands in the token itself counts first: an answer can also name other people
	for _, found := range [][]string{inside, answered} {
		if len(found) == 0 {
			continue
		}
		if len(found) == 1 && strings.EqualFold(found[0], l.account) {
			return true, "proven"
		}
		return false, fmt.Sprintf("account %v, not only --account", masked(found))
	}
	if l.approved != "" && l.approved == fingerprint(token) {
		if empty {
			return true, "approved by its fingerprint, no upcoming booking"
		}
		return false, "approved by its fingerprint, but KTMB did not say that it has no bookings"
	}
	return false, "account unknown"
}

func (l logoutCached) end(token string) (err error) {
	for try := 0; try < 3; try++ {
		var res ktmb.GenericRes[*interface{}]
		if res, err = l.logout(token); err == nil {
			if res.Status {
				return nil
			}
			// KTMB answered: the session is over already, or it does not know it
			return fmt.Errorf("KTMB refused the logout: %v", res.Messages)
		}
		time.Sleep(l.pause)
	}
	return err
}

// fingerprint tells two tokens apart, nobody can get the token back from it
func fingerprint(token string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(token)))[:8]
}

// plain writes an answer without escapes, so that an address in it is always recognised
func plain(raw json.RawMessage) string {
	var value any
	if json.Unmarshal(raw, &value) != nil {
		return string(raw)
	}
	return fmt.Sprintf("%v", value)
}

// readable is the token as it is, and every part of it that is base64
func readable(token string) []string {
	texts := []string{token}
	for _, part := range append(strings.Split(token, "."), token) {
		part = strings.TrimRight(part, "=")
		for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
			if raw, err := encoding.DecodeString(part); err == nil {
				texts = append(texts, string(raw))
			}
		}
	}
	return texts
}

var emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+`)

func emails(texts ...string) []string {
	var found []string
	for _, text := range texts {
		for _, email := range emailPattern.FindAllString(text, -1) {
			if email = strings.ToLower(email); !slices.Contains(found, email) {
				found = append(found, email)
			}
		}
	}
	return found
}

// masked: k***@g***.com
func masked(emails []string) []string {
	out := make([]string, len(emails))
	for i, email := range emails {
		name, domain, _ := strings.Cut(email, "@")
		out[i] = name[:1] + "***@" + domain[:1] + "***" + domain[strings.LastIndex(domain, "."):]
	}
	return out
}
