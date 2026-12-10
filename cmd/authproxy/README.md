# Pyroscope authproxy (draft)

`authproxy` is a standalone Go alternative to the nginx Basic authentication examples. It terminates TLS and supports HTTP/1.1, HTTP/2, and native gRPC for allowed client API paths. It does not support SSO.

## Run a client proxy

Generate a bcrypt hash interactively, for example with `htpasswd -nB -C 10 alloy`, and copy the part after `alloy:` into a private JSON config file. Use the same bcrypt cost (10–14) for every account in an instance.

```json
{
  "listen": "127.0.0.1:8443",
  "tls_cert": "cert.pem",
  "tls_key": "key.pem",
  "upstream": "http://127.0.0.1:4040",
  "mode": "multi-tenant",
  "users": {
    "alloy": {"password_hash": "<bcrypt hash>", "tenant": "team-a"}
  }
}
```

```sh
go run ./cmd/authproxy -config authproxy.json
```

Enable Pyroscope multi-tenancy for `multi-tenant` mode. The proxy sets `X-Scope-OrgID` from the authenticated account and never passes through the client's value. Usernames are case-sensitive and may contain letters, digits, underscores, and hyphens. For `single-tenant` mode, disable Pyroscope multi-tenancy and omit `tenant` from each account. Both client modes forward only ingestion and client API paths, not the Pyroscope UI or admin endpoints. Configure Alloy, SDKs, and Grafana to use the proxy's HTTPS URL and their Basic authentication credentials.

## Route to microservices

In either client mode, replace `upstream` with a `microservices` object:

```json
"microservices": {
  "distributor": "h2c://pyroscope-distributor:4040",
  "query-frontend": "h2c://pyroscope-query-frontend:4040",
  "tenant-settings": "http://pyroscope-tenant-settings:4040",
  "ad-hoc-profiles": "http://pyroscope-ad-hoc-profiles:4040"
}
```

The distributor receives ingestion and OTLP requests. The query frontend receives queries, render requests, and VCS calls. Tenant settings and ad hoc profiles are optional; their routes return `404` if no origin is configured. Routing is based on the allowlisted API path, not on a client-supplied host or header.

Clients negotiate HTTP/2 over TLS with the proxy. For an upstream, use `https://` to negotiate HTTP/2 over TLS or `h2c://` for cleartext HTTP/2 with prior knowledge on a private network. `http://` uses HTTP/1.1 upstream and is not suitable for native gRPC. For gRPC, choose an HTTP/2 upstream that serves the requested RPC and send Basic credentials in the `authorization` metadata. The proxy replaces tenant metadata and forwards gRPC trailers; it is not a TCP or TLS passthrough.

## Run a separate operator proxy

Start Pyroscope with `-admin-server.mode=exclusive`. Run a second `authproxy` process with `mode` set to `admin`, a different listen address or port, the private admin origin (port `4042` by default), and a separate set of operator credentials without tenant mappings. This instance forwards operational routes without a client tenant header. **Give credentials only to operators trusted with data from every tenant.** This is not a tenant-scoped admin proxy.

Keep both Pyroscope listeners private so clients cannot bypass the proxy. Use a certificate your clients trust. Before production deployment, review request limits and add rate limiting in front of the proxy: bcrypt verification is intentionally expensive.

## Test

```sh
go test -race ./cmd/authproxy
```

Tests use local upstream servers, including a native gRPC server. They cover TLS HTTP/2 to the proxy, cleartext HTTP/2 upstream, component routing, and gRPC metadata and trailers. They do not start a Pyroscope cluster.
