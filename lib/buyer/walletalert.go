package buyer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/AtomiCloud/nitroso-tin/lib/walletlow"
	"github.com/AtomiCloud/nitroso-tin/lib/zinc"
)

// walletAlertTimeout bounds the one zinc call that emails the owner
var walletAlertTimeout = 10 * time.Second

// walletAlertTotalTimeout bounds the whole background alert: the Redis calls plus the zinc call
var walletAlertTotalTimeout = 20 * time.Second

// notifyWalletLowAsync runs notifyWalletLow in its own goroutine, detached from
// the queue message (it outlives the message's cancellation, with its own
// timeout) so the buy loop never waits for it. At most ONE alert is in flight:
// a refusal while one is running (or after Shutdown) just skips, so a hung zinc
// can never pile up goroutines. A panic inside is recovered and logged; nothing
// is returned.
func (c *Client) notifyWalletLowAsync(ctx context.Context) {
	c.alertMu.Lock()
	if c.alertClosed || c.alertInFlight {
		c.alertMu.Unlock()
		return
	}
	c.alertInFlight = true
	dctx := context.WithoutCancel(ctx)
	tctx, cancel := context.WithTimeout(dctx, walletAlertTotalTimeout)
	c.alertCancel = cancel
	c.alertWG.Add(1)
	c.alertMu.Unlock()

	go func() {
		defer c.alertWG.Done()
		defer func() {
			c.alertMu.Lock()
			c.alertInFlight = false
			c.alertCancel = nil
			c.alertMu.Unlock()
			cancel()
		}()
		defer func() {
			if r := recover(); r != nil {
				c.logger.Error().Ctx(dctx).Interface("panic", r).Msg("Panic in the KTMB wallet-low alert (ignored, buying is not affected)")
			}
		}()
		c.notifyWalletLow(tctx)
	}()
}

// Shutdown stops new alerts and waits for the in-flight one for up to grace;
// past that it cancels the call and waits for it to unwind (it honours the
// context, so this is quick). Never leaks the goroutine, never panics. A
// cancelled alert leaves only its 5-minute claim, so the next process retries.
func (c *Client) Shutdown(grace time.Duration) {
	c.alertMu.Lock()
	c.alertClosed = true
	c.alertMu.Unlock()

	done := make(chan struct{})
	go func() {
		c.alertWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return
	case <-time.After(grace):
	}
	c.alertMu.Lock()
	if c.alertCancel != nil {
		c.alertCancel()
	}
	c.alertMu.Unlock()
	<-done
}

// notifyWalletLow tells zinc (which emails the owner) ONCE per episode. An
// episode is the wallet-low flag: up until the hold time after the latest
// refusal. Only the first refusal while no episode is running sends; paid
// tickets in between change nothing; a new mail needs a full quiet hold time.
//
// The claim is taken (5 min) BEFORE zinc is called and turned into "sent"
// (lasting as long as the episode) only on a 200, so a pod killed mid-call is
// retried within 5 minutes. A failure gives the claim back and a 5-minute
// throttle spaces the retries. Best effort: never errors, never touches the
// booking.
func (c *Client) notifyWalletLow(ctx context.Context) {
	if c.mainRedis == nil || c.mainRedis.Client == nil {
		return
	}
	r := c.mainRedis.Client
	hold := c.walletLowHold()
	// refusals during an episode that was already told keep it alive
	if err := walletlow.ExtendNotified(ctx, r, hold); err != nil {
		c.logger.Error().Ctx(ctx).Err(err).Msg("Failed to extend the KTMB wallet-low alert episode")
	}
	now := time.Now()
	first, err := walletlow.ClaimNotify(ctx, r)
	if err != nil {
		c.logger.Error().Ctx(ctx).Err(err).Msg("Failed to check the KTMB wallet-low alert flag")
		return
	}
	if !first {
		return
	}
	if err := c.sendWalletLowAlert(ctx, now); err != nil {
		c.logger.Error().Ctx(ctx).Err(err).Msg("Failed to tell zinc to email the owner about the empty KTMB wallet (retrying on a later refusal)")
		if rerr := walletlow.ReleaseNotify(ctx, r); rerr != nil {
			c.logger.Error().Ctx(ctx).Err(rerr).Msg("Failed to release the KTMB wallet-low alert claim (it lapses in 5 minutes)")
		}
		return
	}
	if err := walletlow.MarkNotified(ctx, r, hold); err != nil {
		c.logger.Error().Ctx(ctx).Err(err).Msg("Failed to record the KTMB wallet-low alert (it may be sent again in 5 minutes)")
		return
	}
	c.logger.Warn().Ctx(ctx).Msg("Owner emailed: the KTMB wallet is empty")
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
	// zinc answers 200 with recipients 0 when nobody could be told (no alert user set)
	var res struct {
		Recipients *int `json:"recipients"`
	}
	if json.Unmarshal(body, &res) == nil && res.Recipients != nil && *res.Recipients == 0 {
		return fmt.Errorf("zinc had nobody to email (recipients 0)")
	}
	return nil
}
