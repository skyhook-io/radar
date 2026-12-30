package traffic

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// A DNS server that never answers stands in for a laptop whose resolver drops
// or stalls queries (VPN, split DNS, filtering). "localhost" itself resolves
// from the hosts file, so only an extra DNS query can stall the connection.
func TestDialRelayDoesNotWaitOnUnansweredDNS(t *testing.T) {
	dns, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dns.Close() })

	port := startRelayServer(t, nil, func(srv *grpc.Server) {
		healthpb.RegisterHealthServer(srv, health.NewServer())
	})

	conn, err := dialRelay(fmt.Sprintf("dns://%s/localhost:%d", dns.LocalAddr(), port), insecure.NewCredentials())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{}); err != nil {
		t.Fatalf("health check through localhost with an unanswering DNS server: %v", err)
	}
}
