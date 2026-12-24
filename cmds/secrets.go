package cmds

import (
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/urfave/cli/v2"
)

// RequireSecrets is the app's Before hook: it fails closed before any command
// starts when a secret that command needs is missing. Errors name keys only.
func RequireSecrets(cfg config.RootConfig) cli.BeforeFunc {
	return func(c *cli.Context) error {
		command := c.Args().First()
		if command == "buyer" {
			if err := cfg.ValidateBuyerContact(); err != nil {
				return err
			}
		}
		if EnricherLoginCommands[command] {
			return cfg.ValidateEnricherLogin()
		}
		return nil
	}
}
