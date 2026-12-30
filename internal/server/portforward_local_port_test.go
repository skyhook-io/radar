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

func TestFindLocalPortFallsBackWhenAnotherLocalAddressHoldsThePort(t *testing.T) {
	for _, holder := range []string{"127.0.0.1", "0.0.0.0", "::", "::1"} {
		for _, listenAddr := range []string{"127.0.0.1", "0.0.0.0"} {
			t.Run(holder+"/"+listenAddr, func(t *testing.T) {
				occupied, err := net.Listen("tcp", net.JoinHostPort(holder, "0"))
				if err != nil {
					t.Skipf("cannot listen on %s: %v", holder, err)
				}
				defer occupied.Close()
				busyPort := occupied.Addr().(*net.TCPAddr).Port

				got, err := findLocalPort(busyPort, listenAddr)
				if err != nil {
					t.Fatalf("findLocalPort(%d, %s): %v", busyPort, listenAddr, err)
				}
				if got == busyPort {
					t.Fatalf("findLocalPort(%d, %s) returned the port %s holds", busyPort, listenAddr, holder)
				}
			})
		}
	}
}

func TestAutoLocalPortSkipsAPortAnUnboundForwardHolds(t *testing.T) {
	// Neither has the port bound: one still sets up its Kubernetes connection,
	// the other has closed its listener and binds the same port again.
	for _, status := range []string{"starting", "reconnecting"} {
		t.Run(status, func(t *testing.T) { testAutoLocalPortSkipsAHeldPort(t, status) })
	}
}

func testAutoLocalPortSkipsAHeldPort(t *testing.T, status string) {
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve a free port: %v", err)
	}
	port := reserved.Addr().(*net.TCPAddr).Port
	_ = reserved.Close()

	m := &PortForwardManager{sessions: map[string]*PortForwardSession{
		"pf-1": {ID: "pf-1", LocalPort: port, Status: status},
	}}

	got, err := m.autoLocalPort(port, "127.0.0.1")
	if err != nil {
		t.Fatalf("autoLocalPort(%d): %v", port, err)
	}
	if got == port {
		t.Fatalf("autoLocalPort(%d) returned the port a %s forward holds", port, status)
	}

	m.sessions["pf-1"].Status = "stopped"
	got, err = m.autoLocalPort(port, "127.0.0.1")
	if err != nil {
		t.Fatalf("autoLocalPort(%d): %v", port, err)
	}
	if got != port {
		t.Fatalf("autoLocalPort(%d) = %d after the forward stopped, want the remote port", port, got)
	}
}
