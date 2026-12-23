package walletlow

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func rig(t *testing.T) (*miniredis.Miniredis, *redis.Client) {
	mr := miniredis.RunT(t)
	return mr, redis.NewClient(&redis.Options{Addr: mr.Addr()})
}

func TestClaimNotifyExactlyOneWinnerAndTheClaimIsShort(t *testing.T) {
	mr, r := rig(t)
	ctx := context.Background()
	won, err := ClaimNotify(ctx, r)
	if err != nil || !won {
		t.Fatalf("first claim = %v, %v; want true", won, err)
	}
	if ttl := mr.TTL(NotifiedKey); ttl != NotifyRetry {
		t.Errorf("claim TTL = %v, want %v (a killed pod must be retried soon)", ttl, NotifyRetry)
	}
	if won, _ := ClaimNotify(ctx, r); won {
		t.Fatal("a second claim must lose")
	}
}

func TestMarkNotifiedLivesAsLongAsTheEpisodeAndExtends(t *testing.T) {
	mr, r := rig(t)
	ctx := context.Background()
	_, _ = ClaimNotify(ctx, r)
	if err := MarkNotified(ctx, r, time.Hour); err != nil {
		t.Fatal(err)
	}
	mr.FastForward(40 * time.Minute)
	if err := ExtendNotified(ctx, r, time.Hour); err != nil {
		t.Fatal(err)
	}
	if ttl := mr.TTL(NotifiedKey); ttl != time.Hour {
		t.Errorf("extended TTL = %v, want 1h", ttl)
	}
	if won, _ := ClaimNotify(ctx, r); won {
		t.Fatal("inside the episode nobody may claim")
	}
	mr.FastForward(61 * time.Minute)
	if won, _ := ClaimNotify(ctx, r); !won {
		t.Fatal("after a quiet hold time the next episode must win")
	}
}

func TestExtendLeavesAPendingClaimAlone(t *testing.T) {
	mr, r := rig(t)
	ctx := context.Background()
	_, _ = ClaimNotify(ctx, r)
	if err := ExtendNotified(ctx, r, time.Hour); err != nil {
		t.Fatal(err)
	}
	if ttl := mr.TTL(NotifiedKey); ttl != NotifyRetry {
		t.Errorf("a claim must keep its short TTL, got %v", ttl)
	}
}

func TestReleaseKeepsTheRetryThrottle(t *testing.T) {
	mr, r := rig(t)
	ctx := context.Background()
	_, _ = ClaimNotify(ctx, r)
	if err := ReleaseNotify(ctx, r); err != nil {
		t.Fatal(err)
	}
	if won, _ := ClaimNotify(ctx, r); won {
		t.Fatal("inside the retry window the claim must stay closed")
	}
	mr.FastForward(NotifyRetry + time.Second)
	if won, _ := ClaimNotify(ctx, r); !won {
		t.Fatal("after the retry window the claim must open again")
	}
}
