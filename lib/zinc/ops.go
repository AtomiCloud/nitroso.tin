package zinc

// This file hand-extends the generated client for zinc's Ops endpoints pending
// swagger regeneration.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"time"
)

// PostApiVVersionOpsKtmbWalletLowJSONBody tells zinc to email the owners that
// KTMB is refusing payments because the KTM wallet is empty
type PostApiVVersionOpsKtmbWalletLowJSONBody struct {
	// FirstRefusalAt is when the refusals started (UTC); omitted = "now"
	FirstRefusalAt *time.Time `json:"firstRefusalAt,omitempty"`
	// Test prefixes the subject with [TEST]
	Test *bool `json:"test,omitempty"`
}

func (c *Client) PostApiVVersionOpsKtmbWalletLow(ctx context.Context, version string, body PostApiVVersionOpsKtmbWalletLowJSONBody, reqEditors ...RequestEditorFn) (*http.Response, error) {
	req, err := NewPostApiVVersionOpsKtmbWalletLowRequest(c.Server, version, body)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(ctx)
	if err := c.applyEditors(ctx, req, reqEditors); err != nil {
		return nil, err
	}
	return c.Client.Do(req)
}

func NewPostApiVVersionOpsKtmbWalletLowRequest(server, version string, body PostApiVVersionOpsKtmbWalletLowJSONBody) (*http.Request, error) {
	serverURL, err := url.Parse(server)
	if err != nil {
		return nil, err
	}
	requestURL, err := serverURL.Parse(fmt.Sprintf("./api/v%s/Ops/ktmb-wallet-low", url.PathEscape(version)))
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, requestURL.String(), bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	return req, nil
}
