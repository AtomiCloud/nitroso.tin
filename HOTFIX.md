# HOTFIX (do not merge): sealed pool sessions on v1.61.0

Branch `hotfix/poller-sealed-1.61` = tag `v1.61.0` + the commit of
https://github.com/AtomiCloud/nitroso.tin/pull/80 (sealed pollee sessions,
skip dead accounts). Both switches (`poller.sealSessions`,
`poller.skipDeadSessions`) default OFF: with them off the pollee Job is byte
for byte today's (golden test).

## The placeholders in `config/app/settings.yaml`

The rewritten `v1.61.0` carries placeholders where real values were (buyer
`contactNumber: '0000000000'`, enricher `email: owner-contact@example.invalid`).
The poller is not affected, for four reasons:

1. **The image holds no settings file.** `infra/Dockerfile` copies only the
   binary into the final image (`COPY --from=builder /app/nitroso-tin`).
2. **The pod reads its settings from the chart's ConfigMap.** Rendered from
   the published `root-chart` 1.61.0 with `values.raichu.yaml`: the poller
   Deployment sets `BASE_CONFIG=/app/config` and mounts `settings.yaml` and
   `settings.raichu.yaml` from ConfigMap `tin-poller-config`, which the chart
   builds from its own `app/` files (`consumer_chart/templates/configmap.yaml`).
   In that ConfigMap `enricher.email` and `buyer.contactNumber` are set and are
   NOT the placeholder values.
3. **The poller code path never reads them.** `go list -deps` of `lib/poller`,
   `lib/pool`, `lib/count` has no enricher, session, buyer or recoverer
   package, and `cmds/poller.go` / `lib/poller` / `lib/pool` / `lib/count` never
   mention `Enricher`, `Buyer` or `ContactNumber`.
4. **A test** (`TestPollerJobHoldsNothingOfEnricherOrBuyerSettings`) sets
   canary values for both and checks nothing of them reaches a pollee Job.

Other modules (buyer, enricher, recoverer, terminator) would use the
placeholders if they ran this image with the placeholder file: this hotfix is
for the **poller** only; do not roll it out to them.
