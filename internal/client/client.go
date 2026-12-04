// Package client is a Go port of cohesity-api-module/scripts/cohesity_api.sh:
// it authenticates to a Cohesity cluster (password or cluster API key) or to
// Helios (API key + accessClusterId) and performs one REST call per Do().
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	AuthPassword      = "password"
	AuthClusterAPIKey = "cluster_api_key"
	AuthHeliosAPIKey  = "helios_api_key"

	DefaultHeliosURL = "https://helios.cohesity.com"
)

// Config mirrors the provider block.
type Config struct {
	AuthMethod      string
	ClusterVIP      string
	Username        string
	Password        string
	Domain          string
	APIKey          string
	HeliosURL       string
	AccessClusterID string
	Insecure        bool
}

// Client is safe for concurrent use (Terraform runs resources in parallel).
type Client struct {
	cfg  Config
	http *http.Client

	mu          sync.Mutex
	baseURL     string
	authHeaders http.Header
	authed      bool
}

// APIError is returned for any non-2xx response.
type APIError struct {
	Method string
	URL    string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s returned HTTP %d: %s", e.Method, e.URL, e.Status, e.Body)
}

// IsNotFound reports whether err is an HTTP 404 from the API.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// Validate checks the config the same way the shell script's `case` block did.
func (c Config) Validate() error {
	switch c.AuthMethod {
	case AuthPassword:
		if c.ClusterVIP == "" {
			return errors.New("cluster_vip is required for auth_method=password")
		}
		if c.Username == "" || c.Password == "" {
			return errors.New("username and password are required for auth_method=password")
		}
	case AuthClusterAPIKey:
		if c.ClusterVIP == "" {
			return errors.New("cluster_vip is required for auth_method=cluster_api_key")
		}
		if c.APIKey == "" {
			return errors.New("api_key is required for auth_method=cluster_api_key")
		}
	case AuthHeliosAPIKey:
		if c.APIKey == "" {
			return errors.New("api_key is required for auth_method=helios_api_key")
		}
		if c.AccessClusterID == "" {
			return errors.New("access_cluster_id is required for auth_method=helios_api_key")
		}
	default:
		return fmt.Errorf("unknown auth_method %q (expected %s, %s or %s)",
			c.AuthMethod, AuthPassword, AuthClusterAPIKey, AuthHeliosAPIKey)
	}
	return nil
}

// New builds a client. No network traffic happens here: authentication is
// lazy, so `terraform validate`/`plan` against unrelated resources don't need
// the cluster to be reachable.
func New(cfg Config) (*Client, error) {
	if cfg.HeliosURL == "" {
		cfg.HeliosURL = DefaultHeliosURL
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.Insecure {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in, mirrors `curl -k`
	}
	return &Client{
		cfg:  cfg,
		http: &http.Client{Transport: tr, Timeout: 120 * time.Second},
	}, nil
}

// authenticate builds baseURL + auth headers. Caller must hold c.mu.
func (c *Client) authenticate(ctx context.Context) error {
	switch c.cfg.AuthMethod {
	case AuthPassword:
		c.baseURL = "https://" + c.cfg.ClusterVIP
		body, _ := json.Marshal(map[string]string{
			"username": c.cfg.Username,
			"password": c.cfg.Password,
			"domain":   c.cfg.Domain,
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost,
			c.baseURL+"/irisservices/api/v1/public/accessTokens", bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("reaching %s for authentication: %w", c.cfg.ClusterVIP, err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		var tok struct {
			AccessToken string `json:"accessToken"`
			TokenType   string `json:"tokenType"`
		}
		_ = json.Unmarshal(raw, &tok)
		if tok.AccessToken == "" {
			return fmt.Errorf("authentication failed (HTTP %d): %s", resp.StatusCode, string(raw))
		}
		if tok.TokenType == "" {
			tok.TokenType = "Bearer"
		}
		c.authHeaders = http.Header{"Authorization": {tok.TokenType + " " + tok.AccessToken}}

	case AuthClusterAPIKey:
		c.baseURL = "https://" + c.cfg.ClusterVIP
		c.authHeaders = http.Header{"Apikey": {c.cfg.APIKey}}

	case AuthHeliosAPIKey:
		c.baseURL = strings.TrimRight(c.cfg.HeliosURL, "/")
		// accessClusterId + clusterId both set to the same value, on every
		// call -- matches the community cohesity-api.ps1 helper.
		c.authHeaders = http.Header{
			"Apikey":          {c.cfg.APIKey},
			"Accessclusterid": {c.cfg.AccessClusterID},
			"Clusterid":       {c.cfg.AccessClusterID},
		}
	}
	c.authed = true
	return nil
}

func (c *Client) ensureAuth(ctx context.Context, force bool) (string, http.Header, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.authed || force {
		if err := c.authenticate(ctx); err != nil {
			return "", nil, err
		}
	}
	return c.baseURL, c.authHeaders.Clone(), nil
}

// URL builds the call URL exactly as cohesity_api.sh did:
//
//	v1: /irisservices/api/v1/public/<endpoint>, or /irisservices/api/v1<endpoint>
//	    when endpoint starts with "/" (e.g. "/backupsources", outside /public/)
//	v2: /v2/<endpoint>
func URL(baseURL, version, endpoint string) (string, error) {
	switch version {
	case "v1":
		if strings.HasPrefix(endpoint, "/") {
			return baseURL + "/irisservices/api/v1" + endpoint, nil
		}
		return baseURL + "/irisservices/api/v1/public/" + endpoint, nil
	case "v2":
		return baseURL + "/v2/" + strings.TrimPrefix(endpoint, "/"), nil
	}
	return "", fmt.Errorf("unknown api version %q (expected v1 or v2)", version)
}

// Do performs one call. body (if non-nil) is JSON-encoded; out (if non-nil)
// receives the decoded JSON response. Numbers decode as json.Number so large
// object IDs survive a round trip.
func (c *Client) Do(ctx context.Context, method, version, endpoint string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding request body: %w", err)
		}
	}

	for attempt := 0; ; attempt++ {
		base, hdr, err := c.ensureAuth(ctx, attempt > 0)
		if err != nil {
			return err
		}
		callURL, err := URL(base, version, endpoint)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, callURL, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		for k, v := range hdr {
			req.Header[k] = v
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("%s %s: %w", method, endpoint, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		// Password-auth tokens expire; re-auth once on 401.
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 && c.cfg.AuthMethod == AuthPassword {
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return &APIError{Method: method, URL: callURL, Status: resp.StatusCode, Body: strings.TrimSpace(string(raw))}
		}
		if out == nil || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(out); err != nil {
			return fmt.Errorf("decoding response from %s %s: %w (body: %s)", method, endpoint, err, string(raw))
		}
		return nil
	}
}
