// authproxy is a standalone Basic authentication reverse proxy for Pyroscope.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

type config struct {
	Listen        string            `json:"listen"`
	TLSCert       string            `json:"tls_cert"`
	TLSKey        string            `json:"tls_key"`
	Upstream      string            `json:"upstream"`
	Microservices map[string]string `json:"microservices"`
	Mode          string            `json:"mode"`
	Users         map[string]user   `json:"users"`
}

type user struct {
	PasswordHash string `json:"password_hash"`
	Tenant       string `json:"tenant,omitempty"`
}

const tenantHeader = "X-Scope-OrgID"

var (
	identifier = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	tenantID   = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,149}$`)
	rpcMethod  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]*$`)
)

const (
	distributor    = "distributor"
	queryFrontend  = "query-frontend"
	tenantSettings = "tenant-settings"
	adHocProfiles  = "ad-hoc-profiles"
)

func clientComponent(p string) string {
	switch p {
	case "/ingest", "/pyroscope/ingest", "/v1development/profiles", "/opentelemetry.proto.collector.profiles.v1development.ProfilesService/Export":
		return distributor
	case "/pyroscope/render", "/pyroscope/render-diff", "/pyroscope/label-values":
		return queryFrontend
	}
	service, method, ok := strings.Cut(strings.TrimPrefix(p, "/"), "/")
	if !ok || !rpcMethod.MatchString(method) {
		return ""
	}
	switch service {
	case "push.v1.PusherService":
		return distributor
	case "querier.v1.QuerierService", "vcs.v1.VCSService":
		return queryFrontend
	case "settings.v1.SettingsService", "settings.v1.RecordingRulesService":
		return tenantSettings
	case "adhocprofiles.v1.AdHocProfileService":
		return adHocProfiles
	}
	return ""
}

func parseOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "h2c") || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawPath != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("expected an http, https, or h2c origin without credentials, a path prefix, query, or fragment")
	}
	return u, nil
}

func configuredOrigins(c config) (map[string]*url.URL, error) {
	if c.Microservices == nil {
		u, err := parseOrigin(c.Upstream)
		if err != nil {
			return nil, fmt.Errorf("upstream: %w", err)
		}
		return map[string]*url.URL{"": u}, nil
	}
	if c.Upstream != "" || c.Mode == "admin" {
		return nil, errors.New("microservices is mutually exclusive with upstream and is only supported in client modes")
	}
	origins := make(map[string]*url.URL, len(c.Microservices))
	for component, raw := range c.Microservices {
		switch component {
		case distributor, queryFrontend, tenantSettings, adHocProfiles:
		default:
			return nil, fmt.Errorf("unknown microservices component %q", component)
		}
		u, err := parseOrigin(raw)
		if err != nil {
			return nil, fmt.Errorf("microservices %s: %w", component, err)
		}
		origins[component] = u
	}
	if origins[distributor] == nil || origins[queryFrontend] == nil {
		return nil, errors.New("microservices requires distributor and query-frontend origins")
	}
	return origins, nil
}

func newHandler(c config) (http.Handler, error) {
	if c.Mode != "single-tenant" && c.Mode != "multi-tenant" && c.Mode != "admin" {
		return nil, errors.New("mode must be single-tenant, multi-tenant, or admin")
	}
	origins, err := configuredOrigins(c)
	if err != nil {
		return nil, err
	}
	if len(c.Users) == 0 {
		return nil, errors.New("at least one user is required")
	}
	// Compare against a hash of the same cost for unknown usernames.
	var dummyHash string
	var cost int
	for name, u := range c.Users {
		if !identifier.MatchString(name) {
			return nil, errors.New("usernames may contain only letters, digits, underscores, and hyphens")
		}
		n, err := bcrypt.Cost([]byte(u.PasswordHash))
		if err != nil || len(u.PasswordHash) != 60 || n < bcrypt.DefaultCost || n > 14 {
			return nil, fmt.Errorf("user %q: expected a bcrypt hash with cost 10 through 14", name)
		}
		if dummyHash == "" {
			dummyHash, cost = u.PasswordHash, n
		} else if n != cost {
			return nil, errors.New("all bcrypt hashes must use the same cost")
		}
		if c.Mode == "multi-tenant" && !tenantID.MatchString(u.Tenant) {
			return nil, fmt.Errorf("user %q: a valid tenant is required in multi-tenant mode", name)
		}
		if c.Mode != "multi-tenant" && u.Tenant != "" {
			return nil, fmt.Errorf("user %q: tenant is only allowed in multi-tenant mode", name)
		}
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	transport.Protocols.SetHTTP2(true)
	h2cTransport := transport.Clone()
	h2cTransport.Protocols = new(http.Protocols)
	h2cTransport.Protocols.SetUnencryptedHTTP2(true)
	// Assign tenant headers in Rewrite, after ReverseProxy strips hop-by-hop headers.
	makeProxy := func(upstream *url.URL, tenant string) *httputil.ReverseProxy {
		target := *upstream
		roundTripper := transport
		if target.Scheme == "h2c" {
			target.Scheme = "http"
			roundTripper = h2cTransport
		}
		return &httputil.ReverseProxy{Transport: roundTripper, Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&target)
			pr.SetXForwarded()
			pr.Out.Header.Del("Authorization")
			pr.Out.Header.Del(tenantHeader)
			if tenant != "" {
				pr.Out.Header.Set(tenantHeader, tenant)
			}
		}}
	}
	proxies := make(map[string]map[string]*httputil.ReverseProxy)
	for _, u := range c.Users {
		if proxies[u.Tenant] != nil {
			continue
		}
		byComponent := make(map[string]*httputil.ReverseProxy, len(origins))
		for component, origin := range origins {
			byComponent[component] = makeProxy(origin, u.Tenant)
		}
		proxies[u.Tenant] = byComponent
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if r.Method == http.MethodConnect || p == "" || p[0] != '/' || r.URL.IsAbs() {
			http.NotFound(w, r)
			return
		}
		var component string
		if c.Mode != "admin" {
			component = clientComponent(p)
			if component == "" || p != path.Clean(p) || r.URL.EscapedPath() != p {
				http.NotFound(w, r)
				return
			}
			if c.Microservices == nil {
				component = ""
			}
			if origins[component] == nil {
				http.NotFound(w, r)
				return
			}
		}
		name, password, basic := r.BasicAuth()
		u, found := c.Users[name]
		if !found {
			u.PasswordHash = dummyHash
		}
		if !basic || bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)) != nil || !found {
			w.Header().Set("WWW-Authenticate", `Basic realm="Pyroscope", charset="UTF-8"`)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		proxies[u.Tenant][component].ServeHTTP(w, r)
	}), nil
}

func loadConfig(r io.Reader) (config, error) {
	var c config
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&c); err != nil {
		return c, err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return c, errors.New("expected a single JSON configuration object")
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8443"
	}
	if c.TLSCert == "" || c.TLSKey == "" {
		return c, errors.New("tls_cert and tls_key are required")
	}
	return c, nil
}

func tlsProtocols() *http.Protocols {
	p := new(http.Protocols)
	p.SetHTTP1(true)
	p.SetHTTP2(true)
	return p
}

func main() {
	configPath := flag.String("config", "authproxy.json", "path to JSON configuration")
	flag.Parse()
	file, err := os.Open(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	c, err := loadConfig(file)
	_ = file.Close()
	if err != nil {
		log.Fatal(err)
	}
	handler, err := newHandler(c)
	if err != nil {
		log.Fatal(err)
	}
	srv := &http.Server{Addr: c.Listen, Handler: handler, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, Protocols: tlsProtocols()}
	log.Printf("serving Pyroscope authproxy in %s mode on %s", c.Mode, srv.Addr)
	log.Fatal(srv.ListenAndServeTLS(c.TLSCert, c.TLSKey))
}
