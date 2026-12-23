package walletlow

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestClaimNotifyExactlyOneWinnerThenRearm(t *testing.T) {
	mr := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	ctx := context.Background()
	now := time.Now()

	won, err := ClaimNotify(ctx, r, now)
	if err != nil || !won {
		t.Fatalf("first claim = %v, %v; want true", won, err)
	}
	if won, _ := ClaimNotify(ctx, r, now); won {
		t.Fatal("a second claim in the same episode must lose")
	}
	if err := Rearm(ctx, r); err != nil {
		t.Fatal(err)
	}
	if won, _ := ClaimNotify(ctx, r, now); !won {
		t.Fatal("after re-arm the next episode must win")
	}
}

func TestReleaseKeepsTheRetryThrottle(t *testing.T) {
	mr := miniredis.RunT(t)
	r := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	ctx := context.Background()
	now := time.Now()
	_, _ = ClaimNotify(ctx, r, now)
	if err := ReleaseNotify(ctx, r); err != nil {
		t.Fatal(err)
	}
	if won, _ := ClaimNotify(ctx, r, now); won {
		t.Fatal("inside the retry window the claim must stay closed")
	}
	mr.FastForward(NotifyRetry + time.Second)
	if won, _ := ClaimNotify(ctx, r, now); !won {
		t.Fatal("after the retry window the claim must open again")
	}
}
