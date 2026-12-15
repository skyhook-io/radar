package server

import (
	"net"
	"strconv"
	"testing"
)

func TestFindLocalPortPrefersRemotePort(t *testing.T) {
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a free port: %v", err)
	}
	preferred := reserved.Addr().(*net.TCPAddr).Port
	if err := reserved.Close(); err != nil {
		t.Fatalf("release the reserved port: %v", err)
	}

	got, err := findLocalPort(preferred, "127.0.0.1")
	if err != nil {
		t.Fatalf("findLocalPort(%d): %v", preferred, err)
	}
	if got != preferred {
		t.Fatalf("findLocalPort(%d) = %d, want the preferred port", preferred, got)
	}
}

func TestFindLocalPortFallsBackWhenRemotePortIsBusy(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen on the preferred port: %v", err)
	}
	defer occupied.Close()
	busyPort := occupied.Addr().(*net.TCPAddr).Port

	got, err := findLocalPort(busyPort, "127.0.0.1")
	if err != nil {
		t.Fatalf("findLocalPort(%d): %v", busyPort, err)
	}
	if got <= 0 || got > 65535 {
		t.Fatalf("findLocalPort(%d) = %d, want a usable port", busyPort, got)
	}
	if got == busyPort {
		t.Fatalf("findLocalPort(%d) returned the busy port", busyPort)
	}

	probe, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(got)))
	if err != nil {
		t.Fatalf("fallback port %d is not available: %v", got, err)
	}
	_ = probe.Close()
}

func TestFindLocalPortUsesEphemeralPortWhenNoRemotePortIsGiven(t *testing.T) {
	got, err := findLocalPort(0, "127.0.0.1")
	if err != nil {
		t.Fatalf("findLocalPort(0): %v", err)
	}
	if got <= 0 || got > 65535 {
		t.Fatalf("findLocalPort(0) = %d, want a usable port", got)
	}
}
