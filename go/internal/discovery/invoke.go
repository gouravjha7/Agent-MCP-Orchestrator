package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// CallA2A performs one bounded JSON-RPC exchange through the same endpoint and
// DNS policy as discovery. It never retries an ambiguous remote dispatch.
func (c *Client) CallA2A(ctx context.Context, endpoint, bearer string, payload any) (json.RawMessage, error) {
	if _, err := c.ValidateEndpoint(endpoint); err != nil {
		return nil, err
	}
	if len(bearer) > 8192 || strings.ContainsAny(bearer, "\r\n\x00") {
		return nil, failure("invalid_metadata")
	}
	raw, err := json.Marshal(payload)
	if err != nil || len(raw) > 64<<10 {
		return nil, failure("invalid_metadata")
	}
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, bytes.NewReader(raw))
	if err != nil {
		return nil, failure("invalid_endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	transport := c.http.Transport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 35 * time.Second
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 40 * time.Second, CheckRedirect: c.http.CheckRedirect}
	resp, err := client.Do(req)
	if err != nil {
		return nil, failure("upstream_failure")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, failure("upstream_failure")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, (128<<10)+1))
	var checked any
	if err != nil || len(body) > 128<<10 || safeJSON(body, &checked) != nil {
		return nil, failure("invalid_metadata")
	}
	if bearer != "" && containsString(body, bearer) {
		return nil, failure("invalid_metadata")
	}
	var result struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &result) != nil || result.JSONRPC != "2.0" || len(result.Result) == 0 || len(result.Error) > 0 {
		return nil, failure("invalid_metadata")
	}
	var sent struct {
		ID json.RawMessage `json:"id"`
	}
	_ = json.Unmarshal(raw, &sent)
	if !bytes.Equal(result.ID, sent.ID) {
		return nil, failure("invalid_metadata")
	}
	return result.Result, nil
}
