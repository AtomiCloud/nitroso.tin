package walletlow

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// An episode is the wallet-low flag (Key): it is up until the hold time after
// the LATEST refusal. The owners are mailed once per episode: only the first
// refusal while no episode is running sends, and a new mail needs a quiet
// stretch of the full hold time first. A paid ticket in the middle of an
// outage re-arms nothing.
//
// NotifiedKey carries that state:
//
//	"claim" - a caller is telling zinc right now (TTL NotifyRetry: a pod killed
//	          mid-call is retried after that)
//	"sent"  - zinc answered 200; lives as long as the episode (extended on every
//	          refusal, like the flag)
const NotifiedKey = "nitroso.tin:ktmb-wallet-low:notified"

// NotifyTryKey throttles retries after a failed alert to one per NotifyRetry.
const NotifyTryKey = "nitroso.tin:ktmb-wallet-low:notify-try"

const (
	NotifyRetry = 5 * time.Minute

	stateClaim = "claim"
	stateSent  = "sent"
)

// ClaimNotify returns true for exactly one caller per episode (and per retry
// window after a failed alert): that caller must tell zinc, then MarkNotified
// on a 200 or ReleaseNotify on a failure. The claim lives only NotifyRetry.
func ClaimNotify(ctx context.Context, r redis.Cmdable) (bool, error) {
	if n, err := r.Exists(ctx, NotifiedKey).Result(); err != nil || n > 0 {
		return false, err
	}
	if ok, err := r.SetNX(ctx, NotifyTryKey, "1", NotifyRetry).Result(); err != nil || !ok {
		return false, err
	}
	return r.SetNX(ctx, NotifiedKey, stateClaim, NotifyRetry).Result()
}

// MarkNotified records that zinc answered 200: the episode stays "told" for
// hold, and ExtendNotified keeps it alive while refusals continue.
func MarkNotified(ctx context.Context, r redis.Cmdable, hold time.Duration) error {
	if hold <= 0 {
		return errors.New("walletlow: hold must be positive")
	}
	return r.Set(ctx, NotifiedKey, stateSent, hold).Err()
}

// ExtendNotified keeps a "sent" episode alive for hold after this refusal (like
// the flag itself). A pending claim is left alone.
func ExtendNotified(ctx context.Context, r redis.Cmdable, hold time.Duration) error {
	v, err := r.Get(ctx, NotifiedKey).Result()
	if errors.Is(err, redis.Nil) {
		return nil
	}
	if err != nil {
		return err
	}
	if v != stateSent {
		return nil
	}
	return r.Expire(ctx, NotifiedKey, hold).Err()
}

// ReleaseNotify gives the claim back after zinc could not be told; the retry
// throttle stays so the next attempt waits NotifyRetry.
func ReleaseNotify(ctx context.Context, r redis.Cmdable) error {
	return r.Del(ctx, NotifiedKey).Err()
}
