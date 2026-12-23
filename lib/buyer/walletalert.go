package buyer

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/walletlow"
	"github.com/AtomiCloud/nitroso-tin/lib/zinc"
)

// walletAlertTimeout bounds the one zinc call that emails the owners
var walletAlertTimeout = 10 * time.Second

// notifyWalletLow tells zinc (which emails the owners) ONCE per episode: the
// first refusal after a working Pay. Redis decides who is first; a failed call
// gives the claim back so a later refusal retries (at most once per 5 minutes).
// Best effort: it never errors and never touches the booking.
func (c *Client) notifyWalletLow(ctx context.Context) {
	if c.mainRedis == nil || c.mainRedis.Client == nil {
		return
	}
	now := time.Now()
	first, err := walletlow.ClaimNotify(ctx, c.mainRedis.Client, now)
	if err != nil {
		c.logger.Error().Ctx(ctx).Err(err).Msg("Failed to check the KTMB wallet-low alert flag")
		return
	}
	if !first {
		return
	}
	if err := c.sendWalletLowAlert(ctx, now); err != nil {
		c.logger.Error().Ctx(ctx).Err(err).Msg("Failed to tell zinc to email the owners about the empty KTMB wallet (retrying on a later refusal)")
		if rerr := walletlow.ReleaseNotify(ctx, c.mainRedis.Client); rerr != nil {
			c.logger.Error().Ctx(ctx).Err(rerr).Msg("Failed to release the KTMB wallet-low alert claim")
		}
		return
	}
	c.logger.Warn().Ctx(ctx).Msg("Owners emailed: the KTMB wallet is empty")
}

func (c *Client) sendWalletLowAlert(ctx context.Context, since time.Time) error {
	actx, cancel := context.WithTimeout(ctx, walletAlertTimeout)
	defer cancel()
	resp, err := c.zinc.PostApiVVersionOpsKtmbWalletLow(actx, "1.0", zinc.PostApiVVersionOpsKtmbWalletLowJSONBody{FirstRefusalAt: &since})
	if err != nil {
		return err
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("zinc refused the wallet-low alert: status %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// rearmWalletAlert runs after every successful Pay: the next refusal is a new
// episode and emails the owners again. Best effort.
func (c *Client) rearmWalletAlert(ctx context.Context) {
	if c.mainRedis == nil || c.mainRedis.Client == nil {
		return
	}
	if err := walletlow.Rearm(ctx, c.mainRedis.Client); err != nil {
		c.logger.Error().Ctx(ctx).Err(err).Msg("Failed to re-arm the KTMB wallet-low alert")
	}
}
