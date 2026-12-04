package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestURL(t *testing.T) {
	cases := []struct{ ver, ep, want string }{
		{"v1", "cluster", "https://x/irisservices/api/v1/public/cluster"},
		{"v1", "/backupsources", "https://x/irisservices/api/v1/backupsources"},
		{"v2", "data-protect/policies", "https://x/v2/data-protect/policies"},
	}
	for _, tc := range cases {
		got, err := URL("https://x", tc.ver, tc.ep)
		if err != nil || got != tc.want {
			t.Errorf("URL(%s,%s)=%q,%v want %q", tc.ver, tc.ep, got, err, tc.want)
		}
	}
	if _, err := URL("https://x", "v3", "a"); err == nil {
		t.Error("expected error for unknown version")
	}
}

func TestValidate(t *testing.T) {
	bad := []Config{
		{AuthMethod: "nope"},
		{AuthMethod: AuthPassword, ClusterVIP: "h"},
		{AuthMethod: AuthClusterAPIKey, ClusterVIP: "h"},
		{AuthMethod: AuthHeliosAPIKey, APIKey: "k"},
	}
	for _, c := range bad {
		if c.Validate() == nil {
			t.Errorf("expected validation error for %+v", c)
		}
	}
}

func TestHeliosHeadersAndDecode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("apiKey") != "k" || r.Header.Get("accessClusterId") != "42" || r.Header.Get("clusterId") != "42" {
			t.Errorf("bad auth headers: %v", r.Header)
		}
		if r.URL.Path != "/v2/data-protect/policies" {
			t.Errorf("bad path %s", r.URL.Path)
		}
		w.Write([]byte(`{"id": 9007199254740993}`))
	}))
	defer srv.Close()

	c, err := New(Config{AuthMethod: AuthHeliosAPIKey, APIKey: "k", AccessClusterID: "42", HeliosURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := c.Do(context.Background(), "GET", "v2", "data-protect/policies", nil, &out); err != nil {
		t.Fatal(err)
	}
	if n := out["id"].(json.Number).String(); n != "9007199254740993" {
		t.Errorf("large id lost precision: %s", n)
	}
}

func TestPasswordAuthAndReauthOn401(t *testing.T) {
	var tokens, calls int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/accessTokens") {
			n := atomic.AddInt32(&tokens, 1)
			w.Write([]byte(`{"accessToken":"t` + string(rune('0'+n)) + `","tokenType":"Bearer"}`))
			return
		}
		if atomic.AddInt32(&calls, 1) == 1 { // first call: pretend token expired
			w.WriteHeader(401)
			return
		}
		if r.Header.Get("Authorization") != "Bearer t2" {
			t.Errorf("expected refreshed token, got %q", r.Header.Get("Authorization"))
		}
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	c, _ := New(Config{AuthMethod: AuthPassword, ClusterVIP: strings.TrimPrefix(srv.URL, "https://"),
		Username: "u", Password: "p", Insecure: true})
	var out map[string]any
	if err := c.Do(context.Background(), "GET", "v1", "cluster", nil, &out); err != nil {
		t.Fatal(err)
	}
	if tokens != 2 {
		t.Errorf("expected 2 token fetches, got %d", tokens)
	}
}

func TestNotFound(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		w.Write([]byte(`gone`))
	}))
	defer srv.Close()
	c, _ := New(Config{AuthMethod: AuthHeliosAPIKey, APIKey: "k", AccessClusterID: "1", HeliosURL: srv.URL})
	err := c.Do(context.Background(), "GET", "v2", "x", nil, nil)
	if !IsNotFound(err) {
		t.Fatalf("expected not found, got %v", err)
	}
}
