package auth

import (
	"context"
	"errors"
	"fmt"
	"github.com/AtomiCloud/nitroso-tin/system/config"
	"github.com/descope/go-sdk/descope/client"
	"net/http"
	"sync"
	"time"
)

type CredentialsProvider interface {
	RequestEditor() func(ctx context.Context, req *http.Request) error
}

type DescopeM2MCredentialProvider struct {
	client    *client.DescopeClient
	accessKey string

	// mu guards the cached token + expiry PAIR only. It is never held across
	// the Descope exchange: a hung exchange (say, in the background owner
	// alert) must not block the buy loop.
	mu         sync.Mutex
	token      *string
	expiration *int64

	// exchange fetches a fresh token; nil = the real Descope exchange (tests inject a fake)
	exchange func(ctx context.Context) (string, int64, error)
}

func NewDescopeM2MCredentialProvider(cfg config.DescopeConfig) (CredentialsProvider, error) {
	c, err := client.NewWithConfig(&client.Config{
		ProjectID:     cfg.DescopeId,
		ManagementKey: cfg.DescopeAccessKey,
	})
	if err != nil {
		return nil, err
	}
	cred := DescopeM2MCredentialProvider{
		client:    c,
		accessKey: cfg.DescopeAccessKey,
	}

	return &cred, nil
}

func (d *DescopeM2MCredentialProvider) getTokenRaw(c context.Context) (string, int64, error) {
	authenticated, token, err := d.client.Auth.ExchangeAccessKey(c, d.accessKey)

	if err != nil {
		return "", 0, err
	}

	if authenticated {
		return token.JWT, token.Expiration, nil
	}

	return "", 0, errors.New("failed to authenticate")
}

func (d *DescopeM2MCredentialProvider) getToken(c context.Context) (string, error) {
	// read the pair under the lock, then release it
	d.mu.Lock()
	if d.expiration != nil && d.token != nil && !time.Now().After(time.Unix(*d.expiration, 0)) {
		token := *d.token
		d.mu.Unlock()
		return token, nil
	}
	d.mu.Unlock()

	// the exchange runs WITHOUT the lock
	exchange := d.exchange
	if exchange == nil {
		exchange = d.getTokenRaw
	}
	token, expiration, err := exchange(c)
	if err != nil {
		return "", err
	}

	// store the new pair under the lock
	d.mu.Lock()
	d.token = &token
	d.expiration = &expiration
	d.mu.Unlock()
	return token, nil
}

func (d *DescopeM2MCredentialProvider) RequestEditor() func(ctx context.Context, req *http.Request) error {
	return func(ctx context.Context, req *http.Request) error {
		token, err := d.getToken(ctx)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
		return nil
	}
}
