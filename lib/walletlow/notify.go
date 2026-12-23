package walletlow

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// NotifiedKey marks "the owners were told about this episode". An episode runs
// from the first KTMB refusal until a Pay works; the key is set by the one
// caller that claims it and removed on every successful Pay (re-arm). The long
// TTL is only a safety net so a lost re-arm cannot silence alerts forever.
const NotifiedKey = "nitroso.tin:ktmb-wallet-low:notified"

// NotifyTryKey throttles retries after a failed alert to one per NotifyRetry.
const NotifyTryKey = "nitroso.tin:ktmb-wallet-low:notify-try"

const (
	NotifiedTTL = 7 * 24 * time.Hour
	NotifyRetry = 5 * time.Minute
)

// ClaimNotify returns true for exactly one caller per episode (and per retry
// window after a failed alert): that caller must tell zinc, then ReleaseNotify
// if telling failed.
func ClaimNotify(ctx context.Context, r redis.Cmdable, now time.Time) (bool, error) {
	if n, err := r.Exists(ctx, NotifiedKey).Result(); err != nil || n > 0 {
		return false, err
	}
	if ok, err := r.SetNX(ctx, NotifyTryKey, "1", NotifyRetry).Result(); err != nil || !ok {
		return false, err
	}
	return r.SetNX(ctx, NotifiedKey, strconv.FormatInt(now.Unix(), 10), NotifiedTTL).Result()
}

// ReleaseNotify gives the claim back after zinc could not be told; the retry
// throttle stays so the next attempt waits NotifyRetry.
func ReleaseNotify(ctx context.Context, r redis.Cmdable) error {
	return r.Del(ctx, NotifiedKey).Err()
}

// Rearm is called on every successful Pay: the next refusal starts a new
// episode and notifies again.
func Rearm(ctx context.Context, r redis.Cmdable) error {
	return r.Del(ctx, NotifiedKey, NotifyTryKey).Err()
}
