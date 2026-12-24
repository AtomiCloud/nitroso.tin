package cmds

import (
	"github.com/AtomiCloud/nitroso-tin/lib/auth"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/AtomiCloud/nitroso-tin/system/telemetry"
	"github.com/rs/zerolog"
	"time"
)

type State struct {
	Landscape        string
	Config           config.RootConfig
	OtelConfigurator *telemetry.OtelConfigurator
	Logger           *zerolog.Logger
	Credential       auth.CredentialsProvider
	Location         *time.Location
	Psm              string
	Ps               string
}

// EnricherLoginCommands sign in to KTMB with the enricher account; main requires
// enricher.email for them before the command starts.
var EnricherLoginCommands = map[string]bool{
	"enricher": true, "terminator": true, "recoverer": true, "recover": true,
	"prober": true, "spawner": true, "print-ticket": true, "ktmb-cost-backfill": true,
}
