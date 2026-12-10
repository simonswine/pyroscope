package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestProxy(t *testing.T) {
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Error("proxy credential reached upstream")
		}
		w.Header().Set("Observed-Tenants", strings.Join(r.Header.Values(tenantHeader), ","))
		w.Header().Set("Observed-URI", r.URL.RequestURI())
		w.WriteHeader(http.StatusNoContent)
	}))
	defer upstream.Close()
	hash, err := bcrypt.GenerateFromPassword([]byte("test-only-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mode, target, username, password, tenant string
		want                                           int
	}{
		{"push", "multi-tenant", "/push.v1.PusherService/Push", "Agent", "test-only-password", "team-a", 204},
		{"query", "multi-tenant", "/pyroscope/render?query=cpu", "agent", "test-only-password", "team-b", 204},
		{"no credentials", "multi-tenant", "/ingest", "", "", "", 401},
		{"wrong password", "multi-tenant", "/ingest", "Agent", "wrong", "", 401},
		{"unknown user", "multi-tenant", "/ingest", "AGENT", "test-only-password", "", 401},
		{"admin denied", "multi-tenant", "/admin", "Agent", "test-only-password", "", 404},
		{"noncanonical route denied", "multi-tenant", "/%69ngest", "Agent", "test-only-password", "", 404},
		{"single tenant", "single-tenant", "/ingest", "Agent", "test-only-password", "", 204},
		{"admin separate credentials", "admin", "/admin", "Agent", "test-only-password", "", 401},
		{"admin allowed", "admin", "/admin", "Operator", "test-only-password", "", 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			users := map[string]user{"Agent": {PasswordHash: string(hash)}}
			switch tc.mode {
			case "multi-tenant":
				users = map[string]user{"Agent": {string(hash), "team-a"}, "agent": {string(hash), "team-b"}}
			case "admin":
				users = map[string]user{"Operator": {PasswordHash: string(hash)}}
			}
			handler, err := newHandler(config{Mode: tc.mode, Upstream: upstream.URL, Users: users})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, tc.target, nil)
			if tc.username != "" {
				req.SetBasicAuth(tc.username, tc.password)
			}
			req.Header.Add(tenantHeader, "untrusted-a")
			req.Header.Add(tenantHeader, "untrusted-b")
			req.Header.Set("Connection", tenantHeader)
			res := httptest.NewRecorder()
			before := requests.Load()
			handler.ServeHTTP(res, req)
			if res.Code != tc.want {
				t.Fatalf("status = %d, want %d", res.Code, tc.want)
			}
			if tc.want != http.StatusNoContent {
				if requests.Load() != before {
					t.Fatal("denied request reached upstream")
				}
				if tc.want == http.StatusUnauthorized && res.Header().Get("WWW-Authenticate") == "" {
					t.Fatal("missing Basic authentication challenge")
				}
				return
			}
			if got := res.Header().Get("Observed-Tenants"); got != tc.tenant {
				t.Errorf("upstream tenant = %q, want %q", got, tc.tenant)
			}
			if got := res.Header().Get("Observed-URI"); got != tc.target {
				t.Errorf("upstream request URI = %q, want %q", got, tc.target)
			}
		})
	}
}

func TestConfig(t *testing.T) {
	c, err := loadConfig(strings.NewReader(`{"tls_cert":"cert.pem","tls_key":"key.pem"}`))
	if err != nil || c.Listen != "127.0.0.1:8443" {
		t.Fatalf("default listen address: %q, error: %v", c.Listen, err)
	}
	for _, raw := range []string{`{}`, `{"tls_cert":"cert.pem","tls_key":"key.pem","typo":true}`, `{"tls_cert":"cert.pem","tls_key":"key.pem"}{}`} {
		if _, err := loadConfig(strings.NewReader(raw)); err == nil {
			t.Errorf("unexpectedly accepted %q", raw)
		}
	}
	if _, err := newHandler(config{Mode: "multi-tenant", Upstream: "http://localhost:4040", Users: map[string]user{"agent": {PasswordHash: "not-a-hash"}}}); err == nil {
		t.Error("accepted invalid password hash")
	}
}
