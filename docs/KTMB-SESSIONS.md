# KTMB sessions: operating rules

KTMB allows ONE session per account and REFUSES a new login while one is open
("Not allow multiple login. Please use "Forget Password" if you are unable to login.").
It does not replace the old session. tin never logs out (`ktmb.Logout` has no caller), so a
session ends only when KTMB ends it by itself, or by "Forget Password".

Where tin keeps sessions (main Redis, encrypted, no expiry):

- `login-session`: the funded account's session (enricher, recoverer, terminator, prober/spawner, ktmb cost).
  Written only on a cache miss by `session.Login`, with the module's `enricher.email`.
- `ktmb:pool`: one session per polling account, written by the loginer at pod start for accounts not yet in it.

## Never

- Never FLUSH or delete `login-session`, `ktmb:userData` or `ktmb:pool` (or an entry of it) by hand.
  The token is gone but its KTMB session stays open: that account is then refused at every login
  until KTMB ends the session (time unknown).
- Never remove an account from the poller/loginer config without logging its session out first:
  the loginer drops it from `ktmb:pool` with no logout (same lock-out).
- Never point two environments at the same funded account: the second login is refused.

## Known gaps (not fixed; BunnyBooker is maintenance-only)

- A successful KTMB login whose encrypt or Redis SET then fails drops the token with the session open
  (`lib/pool/pool.go`, `lib/session/client.go`). Same lock-out.
- There is no automatic recovery: the pool logs `Login rejected, skipping account`, the session client
  errors on every call.
- `ktmb.Logout` sends no request body; KTMB answers "A non-empty request body is required.".

## If an account is locked

1. Find who holds the session: the cached token in this environment's Redis (prove its account before
   any logout; a token that shows the account's real upcoming bookings must never be logged out by a test).
2. Log out that exact token (with a request body), or wait for KTMB, or use "Forget Password"
   (then update the stored password).
