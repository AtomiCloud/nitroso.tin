package cmds

import (
	"testing"

	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/urfave/cli/v2"
)

func run(cfg config.RootConfig, command string) error {
	app := &cli.App{
		Before:   RequireSecrets(cfg),
		Commands: []*cli.Command{{Name: command, Action: func(*cli.Context) error { return nil }}},
	}
	return app.Run([]string{"tin", command})
}

func TestRequireSecretsBlocksCommandsMissingKeys(t *testing.T) {
	var empty config.RootConfig
	var full config.RootConfig
	full.Buyer.ContactNumber = "+10000000000"
	full.Enricher.Email = "someone@example.test"

	blocked := []string{"buyer", "enricher", "terminator", "recoverer", "recover",
		"ktmb-cost-backfill", "prober", "spawner", "print-ticket"}
	open := []string{"reserver", "poller", "loginer", "cdc", "withdrawer", "wallet-low-test",
		"manual-buy", "resend", "decrypt"}
	for _, c := range blocked {
		if err := run(empty, c); err == nil {
			t.Errorf("%s started with no secrets", c)
		}
		if err := run(full, c); err != nil {
			t.Errorf("%s refused with secrets set: %v", c, err)
		}
	}
	for _, c := range open {
		if err := run(empty, c); err != nil {
			t.Errorf("%s should not need these secrets: %v", c, err)
		}
	}
}

func TestBuyerNeedsContactEvenWithEmail(t *testing.T) {
	var cfg config.RootConfig
	cfg.Enricher.Email = "someone@example.test"
	if err := run(cfg, "buyer"); err == nil {
		t.Fatal("buyer started without contact number")
	}
}
