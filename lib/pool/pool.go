package pool

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math/rand"
	"sort"
	"strings"
	"sync"

	"github.com/AtomiCloud/nitroso-tin/lib/encryptor"
	"github.com/AtomiCloud/nitroso-tin/lib/ktmb"
	"github.com/AtomiCloud/nitroso-tin/lib/otelredis"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog"
)

// Pool maintains a multi-account KTMB userData pool in Redis, keyed by account
// email. It is deliberately separate from lib/session (the reserver/enricher
// single-session loginer) and never touches the ktmb:userData key.
//
// Storage is a Redis HASH (p.key): field = email, value = encrypted userData.
type Pool struct {
	ktmb      *ktmb.Ktmb
	main      *otelredis.OtelRedis
	logger    *zerolog.Logger
	key       string
	encryptor encryptor.Encryptor[string]
	creds     []config.Credential

	// live holds the dead-session markers helium's pollee writes (see DeadKey).
	// nil = no health check: every account is picked.
	live *otelredis.OtelRedis
	// intn picks the index of the chosen account (rand.Intn unless a test sets it).
	intn func(n int) int

	mu       sync.Mutex
	lastDead string // dead ids of the last pick, to log only when the set changes
}

// DeadKeyPrefix is the LIVE-redis key helium's pollee sets (SET NX EX 3600) when KTMB stops
// accepting a pool session: DeadKeyPrefix + account id + ":" + session fingerprint. The same key
// is the pollee's one-alarm-per-hour throttle, and what makes the poller stop handing the account
// out. It names the SESSION, so a re-login (a new session) is picked again at once.
const DeadKeyPrefix = "ktmb:pool:dead:"

// Account is one pool account as the poller sees it. It carries no email and no plain token: the
// ID is a hash of the email, Sealed is the encrypted userData exactly as it stands in the pool hash.
type Account struct {
	ID     string // first 12 hex of sha256(email)
	Fp     string // first 8 hex of sha256(Sealed): names this session
	Sealed string // nonce:cipher, useless without the encryptor key
}

// AccountID is the short id of an account: the email itself must never leave the pool.
// To find an account from an id: printf %s "<email>" | sha256sum | cut -c1-12
func AccountID(email string) string { return shortHash(email, 12) }

// SessionFp names one session of an account (a new login makes a new one).
func SessionFp(sealed string) string { return shortHash(sealed, 8) }

// DeadKey is the live-redis marker key of one session of one account.
func DeadKey(a Account) string { return DeadKeyPrefix + a.ID + ":" + a.Fp }

func shortHash(s string, n int) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:n]
}

// WithHealth makes picks skip the accounts whose session is marked dead in the live redis.
func (p *Pool) WithHealth(live *otelredis.OtelRedis) *Pool {
	p.live = live
	return p
}

func New(k *ktmb.Ktmb, main *otelredis.OtelRedis, logger *zerolog.Logger, key string,
	enc encryptor.Encryptor[string], creds []config.Credential) Pool {
	return Pool{
		ktmb:      k,
		main:      main,
		logger:    logger,
		key:       key,
		encryptor: enc,
		creds:     creds,
	}
}

// Sync reconciles the pool hash to match the configured accounts. It is
// idempotent: re-running with the same config performs no logins and no writes.
//
//   - add    (configured, not in pool) -> Login + HSET email -> encrypted userData
//   - remove (in pool, not configured) -> HDEL email
//   - keep   (in both)                 -> left untouched (no re-login)
//
// Partial-failure tolerant: a failed login on an add is logged and skipped; the
// remove set is config-driven and independent of login outcomes.
func (p *Pool) Sync(ctx context.Context) error {
	l := p.logger.With().Ctx(ctx).Str("poolKey", p.key).Logger()

	// desired set of emails from config
	desired := make(map[string]config.Credential, len(p.creds))
	for _, c := range p.creds {
		email := strings.TrimSpace(c.Email)
		if email == "" {
			l.Warn().Msg("Skipping credential with empty email")
			continue
		}
		desired[email] = c
	}

	// current set of emails already in the pool
	currentKeys, err := p.main.HKeys(ctx, p.key).Result()
	if err != nil {
		l.Error().Err(err).Msg("Failed to read current pool members")
		return err
	}
	current := make(map[string]struct{}, len(currentKeys))
	for _, e := range currentKeys {
		current[e] = struct{}{}
	}

	l.Info().
		Int("desired", len(desired)).
		Int("current", len(current)).
		Msg("Reconciling userData pool")

	// net-remove: in pool but no longer configured
	for email := range current {
		if _, ok := desired[email]; ok {
			continue
		}
		if er := p.main.HDel(ctx, p.key, email).Err(); er != nil {
			l.Error().Err(er).Str("email", email).Msg("Failed to remove account from pool")
			return er
		}
		l.Info().Str("email", email).Msg("Removed account from pool")
	}

	// net-add: configured but not in pool. Keep (already present) is skipped.
	added := 0
	for email, cred := range desired {
		if _, ok := current[email]; ok {
			l.Debug().Str("email", email).Msg("Account already in pool, leaving untouched")
			continue
		}

		l.Info().Str("email", email).Msg("Logging in new account")
		login, er := p.ktmb.Login(cred.Email, cred.Password)
		if er != nil {
			l.Error().Err(er).Str("email", email).Msg("Failed to login, skipping account")
			continue
		}
		if !login.Status {
			l.Error().Strs("errors", login.Messages).Str("email", email).Msg("Login rejected, skipping account")
			continue
		}

		enc, ee := p.encryptor.Encrypt(login.Data.UserData)
		if ee != nil {
			l.Error().Err(ee).Str("email", email).Msg("Failed to encrypt userData, skipping account")
			continue
		}

		if se := p.main.HSet(ctx, p.key, email, enc).Err(); se != nil {
			l.Error().Err(se).Str("email", email).Msg("Failed to store userData in pool")
			return se
		}
		added++
		l.Info().Str("email", email).Msg("Added account to pool")
	}

	l.Info().Int("added", added).Msg("Pool reconcile complete")
	return nil
}

// PickAccount returns one account chosen at random from the pool, skipping the accounts whose
// session helium has marked dead. If every session is marked dead it still returns one (polling a
// dead account is no worse than polling nothing, and a wrong mark must not stop all polling).
// Errors if the pool is empty.
func (p *Pool) PickAccount(ctx context.Context) (Account, error) {
	raw, err := p.main.HGetAll(ctx, p.key).Result()
	if err != nil {
		p.logger.Error().Ctx(ctx).Err(err).Msg("Failed to read the userData pool")
		return Account{}, err
	}
	if len(raw) == 0 {
		return Account{}, errors.New("userData pool is empty")
	}

	all := make([]Account, 0, len(raw))
	for email, sealed := range raw {
		all = append(all, Account{ID: AccountID(email), Fp: SessionFp(sealed), Sealed: sealed})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ID < all[j].ID })

	healthy := all
	if p.live != nil {
		if h, dead, ok := p.splitDead(ctx, all); ok {
			healthy = h
			p.noteDead(ctx, dead, len(all))
		}
	}
	if len(healthy) == 0 {
		healthy = all
	}

	intn := p.intn
	if intn == nil {
		intn = rand.Intn
	}
	return healthy[intn(len(healthy))], nil
}

// splitDead splits the accounts by the dead markers in the live redis. If the markers cannot be
// read (ok = false), every account counts as healthy (the check must never stop polling) and the
// last dead set is left as it was.
func (p *Pool) splitDead(ctx context.Context, all []Account) (healthy, dead []Account, ok bool) {
	pipe := p.live.Pipeline()
	cmds := make([]*redis.IntCmd, len(all))
	for i, a := range all {
		cmds[i] = pipe.Exists(ctx, DeadKey(a))
	}
	if _, err := pipe.Exec(ctx); err != nil {
		p.logger.Error().Ctx(ctx).Err(err).Msg("Failed to read the dead-session markers, using every pool account")
		return all, nil, false
	}
	for i, a := range all {
		if cmds[i].Val() > 0 {
			dead = append(dead, a)
		} else {
			healthy = append(healthy, a)
		}
	}
	return healthy, dead, true
}

// noteDead logs the dead set when it changes (not on every pick: a job is created every few seconds).
func (p *Pool) noteDead(ctx context.Context, dead []Account, total int) {
	ids := make([]string, len(dead))
	for i, a := range dead {
		ids[i] = a.ID
	}
	joined := strings.Join(ids, ",")
	p.mu.Lock()
	changed := joined != p.lastDead
	p.lastDead = joined
	p.mu.Unlock()
	if !changed {
		return
	}
	if len(dead) == 0 {
		p.logger.Info().Ctx(ctx).Msg("No pool session is marked dead any more")
		return
	}
	if len(dead) == total {
		p.logger.Error().Ctx(ctx).Strs("deadAccounts", ids).Int("total", total).
			Msg("Every pool session is marked dead, using them all anyway")
		return
	}
	p.logger.Warn().Ctx(ctx).Strs("deadAccounts", ids).Int("total", total).
		Msg("Skipping pool accounts whose session is marked dead")
}

// Open decrypts the session of an account. Only for the old way of handing a plain token to a job.
func (p *Pool) Open(a Account) (string, error) {
	return p.encryptor.Decrypt(a.Sealed)
}

// Pick returns one decrypted userData chosen at random from the healthy pool accounts.
// Errors if the pool is empty. Kept for consumers that need the plain token.
func (p *Pool) Pick(ctx context.Context) (string, error) {
	a, err := p.PickAccount(ctx)
	if err != nil {
		return "", err
	}
	return p.Open(a)
}

// Get reads and decrypts the entire pool, returning a map of email -> userData.
// Intended for the future helium consumer / tests.
func (p *Pool) Get(ctx context.Context) (map[string]string, error) {
	raw, err := p.main.HGetAll(ctx, p.key).Result()
	if err != nil {
		p.logger.Error().Ctx(ctx).Err(err).Msg("Failed to read userData pool")
		return nil, err
	}

	out := make(map[string]string, len(raw))
	var errs []string
	for email, enc := range raw {
		ud, de := p.encryptor.Decrypt(enc)
		if de != nil {
			p.logger.Error().Ctx(ctx).Err(de).Str("email", email).Msg("Failed to decrypt userData")
			errs = append(errs, email)
			continue
		}
		out[email] = ud
	}
	if len(errs) > 0 {
		return out, errors.New("failed to decrypt userData for: " + strings.Join(errs, ", "))
	}
	return out, nil
}
