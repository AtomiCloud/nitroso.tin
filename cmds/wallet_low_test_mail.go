package cmds

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/AtomiCloud/nitroso-tin/lib/zinc"
	"github.com/urfave/cli/v2"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
)

// WalletLowTest is a one-off check of the real alert path: it asks zinc ONCE to
// send the "KTMB wallet is empty" email marked [TEST], with tin's normal zinc
// client and Descope M2M auth. It never touches Redis or the episode keys.
func (state *State) WalletLowTest(c *cli.Context) error {
	buyerConfig := state.Config.Buyer
	endpoint := fmt.Sprintf("%s://%s:%s", buyerConfig.Scheme, buyerConfig.Host, buyerConfig.Port)
	zClient, err := zinc.NewClient(endpoint,
		zinc.WithHTTPClient(otelhttp.DefaultClient),
		zinc.WithRequestEditorFn(state.Credential.RequestEditor()))
	if err != nil {
		return fmt.Errorf("create zinc client: %w", err)
	}
	return runWalletLowTest(c.Context, zClient, os.Stdout)
}

// runWalletLowTest sends the test alert once, prints the HTTP status and the
// recipients, and errors (non-zero exit) unless zinc answered 200.
func runWalletLowTest(ctx context.Context, zc *zinc.Client, out io.Writer) error {
	test := true
	resp, err := zc.PostApiVVersionOpsKtmbWalletLow(ctx, "1.0", zinc.PostApiVVersionOpsKtmbWalletLowJSONBody{Test: &test})
	if err != nil {
		return fmt.Errorf("call zinc: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var res struct {
		Recipients *int `json:"recipients"`
	}
	_ = json.Unmarshal(body, &res)
	recipients := "unknown"
	if res.Recipients != nil {
		recipients = fmt.Sprint(*res.Recipients)
	}
	_, _ = fmt.Fprintf(out, "status=%d recipients=%s\n", resp.StatusCode, recipients)
	if resp.StatusCode != 200 {
		return fmt.Errorf("zinc answered %d: %s", resp.StatusCode, string(body))
	}
	if res.Recipients != nil && *res.Recipients == 0 {
		return fmt.Errorf("zinc had nobody to email (recipients 0): is App:KtmbWalletAlert:OwnerUserId set?")
	}
	return nil
}
