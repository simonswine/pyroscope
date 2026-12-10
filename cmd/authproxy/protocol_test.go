package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	pushv1 "github.com/grafana/pyroscope/api/gen/proto/go/push/v1"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
)

type testPusher struct {
	pushv1.UnimplementedPusherServiceServer
}

func (testPusher) Push(ctx context.Context, _ *pushv1.PushRequest) (*pushv1.PushResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if got := md.Get(tenantHeader); len(got) != 1 || got[0] != "team-a" || len(md.Get("authorization")) != 0 {
		return nil, fmt.Errorf("unexpected forwarded authentication metadata")
	}
	grpc.SetTrailer(ctx, metadata.Pairs("test-trailer", "forwarded"))
	return &pushv1.PushResponse{}, nil
}

func TestMicroservicesHTTP2AndGRPC(t *testing.T) {
	grpcServer := grpc.NewServer()
	defer grpcServer.Stop()
	pushv1.RegisterPusherServiceServer(grpcServer, testPusher{})
	distributorServer := httptest.NewUnstartedServer(grpcServer)
	distributorServer.Config.Protocols = new(http.Protocols)
	distributorServer.Config.Protocols.SetUnencryptedHTTP2(true)
	distributorServer.Start()
	defer distributorServer.Close()

	queryH2C := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "%d %s %s", r.ProtoMajor, r.URL.RequestURI(), r.Header.Get(tenantHeader))
	}))
	queryH2C.Config.Protocols = new(http.Protocols)
	queryH2C.Config.Protocols.SetUnencryptedHTTP2(true)
	queryH2C.Start()
	defer queryH2C.Close()

	hash, err := bcrypt.GenerateFromPassword([]byte("test-password"), bcrypt.DefaultCost)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := newHandler(config{Mode: "multi-tenant", Users: map[string]user{"agent": {string(hash), "team-a"}}, Microservices: map[string]string{
		distributor:   strings.Replace(distributorServer.URL, "http://", "h2c://", 1),
		queryFrontend: strings.Replace(queryH2C.URL, "http://", "h2c://", 1),
	}})
	if err != nil {
		t.Fatal(err)
	}
	proxy := httptest.NewUnstartedServer(handler)
	proxy.EnableHTTP2 = true
	proxy.Config.Protocols = tlsProtocols()
	proxy.StartTLS()
	defer proxy.Close()

	for uri, want := range map[string]int{"/pyroscope/render?query=cpu": 200, "/settings.v1.SettingsService/Get": 404, "/admin": 404} {
		req, err := http.NewRequest(http.MethodGet, proxy.URL+uri, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("agent", "test-password")
		resp, err := proxy.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var proto int
		var path, tenant string
		_, scanErr := fmt.Fscan(resp.Body, &proto, &path, &tenant)
		resp.Body.Close()
		if resp.StatusCode != want || resp.ProtoMajor != 2 {
			t.Fatalf("%s: status %d, protocol %s", uri, resp.StatusCode, resp.Proto)
		}
		if want == 200 && (scanErr != nil || proto != 2 || path != uri || tenant != "team-a") {
			t.Fatalf("upstream saw %d %q %q (%v)", proto, path, tenant, scanErr)
		}
	}
	tlsConfig := proxy.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	conn, err := grpc.NewClient(strings.TrimPrefix(proxy.URL, "https://"), grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.SetBasicAuth("agent", "test-password")
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", req.Header.Get("Authorization"), tenantHeader, "untrusted")
	var trailer metadata.MD
	if _, err := pushv1.NewPusherServiceClient(conn).Push(ctx, &pushv1.PushRequest{}, grpc.Trailer(&trailer)); err != nil {
		t.Fatal(err)
	}
	if got := trailer.Get("test-trailer"); len(got) != 1 || got[0] != "forwarded" {
		t.Fatalf("unexpected trailers: %v", trailer)
	}
}
