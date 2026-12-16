package images

import (
	"net"
	"testing"
)

func TestPrivateAfterNamedNeedsAnAllPrivateRegistry(t *testing.T) {
	second := net.ParseIP("10.0.0.12")
	mk := func() *guardedTransport {
		g := newGuardedTransport(true)
		g.privateAfterNamed = true
		return g
	}

	g := mk()
	if g.ipAllowed(second, false) {
		t.Fatal("no named dial yet: a second private host must be blocked")
	}
	g.noteNamedDial([]net.IP{net.ParseIP("10.0.0.10"), net.ParseIP("100.64.0.5")})
	if !g.ipAllowed(second, false) {
		t.Fatal("named registry entirely private: a second private host is allowed")
	}

	// A name answering with a public address too never opens private space,
	// even if the first connection happened to land on the private one.
	g = mk()
	g.noteNamedDial([]net.IP{net.ParseIP("10.0.0.10"), net.ParseIP("198.51.100.7")})
	if g.ipAllowed(second, false) {
		t.Fatal("mixed public/private named registry must not allow a second private host")
	}

	// A later connection to the named registry landing in public closes it again.
	g = mk()
	g.noteNamedDial([]net.IP{net.ParseIP("10.0.0.10")})
	g.noteNamedDial([]net.IP{net.ParseIP("198.51.100.7")})
	if g.ipAllowed(second, false) {
		t.Fatal("a public connection to the named registry must close private access")
	}
}
