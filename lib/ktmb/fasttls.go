package ktmb

import (
	"context"
	"crypto/tls"
	"net"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
)

// fastTLS opens TLS connections that offer KTMB only the two quick key exchange
// curves. With Go's default list KTMB picks P-521: that needs a second round trip
// (Go did not send a key for it) and slow maths. Everything else stays as Go does it,
// the certificate check and the TLS versions included.
//
// If KTMB ever refuses the short list, the same call opens a connection with the
// default list, and so do all later ones.
type fastTLS struct {
	dial   func(ctx context.Context, network, addr string) (net.Conn, error)
	base   *tls.Config
	logger *zerolog.Logger
	// refused: KTMB did not accept the short list, but accepted the default one
	refused atomic.Bool
}

var fastCurves = []tls.CurveID{tls.CurveP256, tls.X25519}

// tlsHandshakeTimeout is the limit for one handshake, as in the plain client
const tlsHandshakeTimeout = 10 * time.Second

func (f *fastTLS) dialTLS(ctx context.Context, network, addr string) (net.Conn, error) {
	if f.refused.Load() {
		return f.handshake(ctx, network, addr, nil)
	}
	conn, err := f.handshake(ctx, network, addr, fastCurves)
	if err == nil || ctx.Err() != nil {
		return conn, err
	}
	conn, second := f.handshake(ctx, network, addr, nil)
	if second != nil {
		return nil, second // not the curves: the default list fails too
	}
	if !f.refused.Swap(true) {
		f.logger.Warn().Err(err).Msg("KTMB refused the short TLS curve list, using the default one from now on")
	}
	return conn, nil
}

func (f *fastTLS) handshake(ctx context.Context, network, addr string, curves []tls.CurveID) (net.Conn, error) {
	raw, err := f.dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	cfg := f.base.Clone()
	if cfg == nil {
		cfg = &tls.Config{}
	}
	cfg.CurvePreferences = curves
	cfg.NextProtos = []string{"h2", "http/1.1"} // what the plain client offers
	if cfg.ServerName == "" {
		host, _, splitErr := net.SplitHostPort(addr)
		if splitErr != nil {
			_ = raw.Close()
			return nil, splitErr
		}
		cfg.ServerName = host
	}
	conn := tls.Client(raw, cfg)
	hctx, cancel := context.WithTimeout(ctx, tlsHandshakeTimeout)
	defer cancel()
	if err = conn.HandshakeContext(hctx); err != nil {
		_ = raw.Close()
		return nil, err
	}
	return conn, nil
}
