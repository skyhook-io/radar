package k8s

import (
	"bytes"
	"crypto/x509"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"

	"k8s.io/client-go/rest"
)

// UserTokenServer is where Radar sends the calls it makes with a person's own
// token in user-token mode, when that is not the API server Radar itself
// uses. Some clusters accept identity provider tokens only through a proxy in
// front of the API server, while Radar's ServiceAccount still talks to the
// API server directly.
type UserTokenServer struct {
	Host       string
	ServerName string // "": the host in Host

	authority string       // host[:port] of Host, the only one token requests may go to
	ca        *userTokenCA // nil: the system roots
}

var userTokenServer atomic.Pointer[UserTokenServer]

// SetUserTokenServer sets the process-wide user-token server. Nil sends
// user-token calls to the API server Radar uses. Called once at startup.
func SetUserTokenServer(s *UserTokenServer) { userTokenServer.Store(s) }

// UserTokenServerSet reports whether calls made with a person's token go to a
// user-token server rather than the API server.
func UserTokenServerSet() bool { return userTokenServer.Load() != nil }

// ErrUserTokenServerPinsContext refuses a switch to another context while a
// user-token server is set (--auth-k8s-user-token-server, Helm
// auth.userTokenServer.url): that server fronts the cluster Radar started on,
// so people's calls would reach that cluster while Radar shows another. The
// message shows in the UI, so it names neither the flag nor the chart value.
var ErrUserTokenServerPinsContext = errors.New("Radar can't switch to another cluster here. It sends people's calls through a proxy that serves only the cluster Radar started on. Run a separate Radar for each cluster")

// ParseUserTokenServer validates the user-token server settings. All empty
// means none is set. A blank value, a non-https URL, or a CA file without a
// certificate is an error, never a reason to fall back to the API server.
func ParseUserTokenServer(rawURL, caFile, serverName string) (*UserTokenServer, error) {
	if rawURL == "" {
		if caFile != "" || serverName != "" {
			return nil, errors.New("a CA file or TLS server name needs the server URL")
		}
		return nil, nil
	}
	host := strings.TrimSpace(rawURL)
	u, err := url.Parse(host)
	// url.Parse keeps an empty query or fragment ("https://p?", "https://p#")
	// and spaces in the path; the chart refuses them, and so does Radar.
	if err != nil || strings.ContainsAny(host, "?#") || strings.IndexFunc(host, func(r rune) bool { return r <= ' ' || r == 0x7f }) >= 0 ||
		u.Scheme != "https" || u.Host == "" || u.Hostname() == "" || u.User != nil || u.Opaque != "" {
		return nil, fmt.Errorf("the server URL must be an https:// address with no user, query, fragment or spaces, not %q", rawURL)
	}
	s := &UserTokenServer{Host: strings.TrimSuffix(host, "/"), authority: u.Host}
	if caFile != "" {
		path := strings.TrimSpace(caFile)
		if path == "" {
			return nil, errors.New("the CA file path is blank")
		}
		s.ca = &userTokenCA{path: path}
		if _, err := s.ca.load(); err != nil {
			return nil, err
		}
	}
	if serverName != "" {
		s.ServerName = strings.TrimSpace(serverName)
		if s.ServerName == "" || strings.ContainsAny(s.ServerName, " \t\r\n/:") {
			return nil, fmt.Errorf("the TLS server name must be a host name, not %q", serverName)
		}
	}
	return s, nil
}

// userTokenCA is the CA file for the user-token server. Radar reads it again
// when the file changes, so a rotated CA (a renewed ConfigMap or Secret
// mounted into the pod) applies to the next call without a restart. The
// kubelet updates a mounted ConfigMap or Secret with a delay, usually a minute
// or two. An inline caBundle in the chart is a different case: the chart
// restarts Radar when it changes (checksum annotation on the pod).
type userTokenCA struct {
	path string

	mu   sync.Mutex
	seen os.FileInfo // the file the last read saw; nil: not read, or unreadable
	data []byte
	err  error
}

// load returns the certificates in the CA file, reading it again only when
// the file changed. A file that can't be read or holds no certificate is an
// error, for every call until it is fixed: Radar never falls back to the
// system roots or to certificates the file no longer holds.
func (c *userTokenCA) load() ([]byte, error) {
	// Stat before reading: if the file changes in between, the next call sees
	// a different file and reads it again.
	info, statErr := os.Stat(c.path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if statErr == nil && c.seen != nil && os.SameFile(c.seen, info) && info.ModTime().Equal(c.seen.ModTime()) && info.Size() == c.seen.Size() {
		return c.data, c.err
	}
	data, err := readUserTokenCA(c.path, statErr)
	if err != nil {
		info = nil
		data = nil
	}
	// The first read is at startup, where an error stops Radar.
	first := c.seen == nil && c.err == nil
	switch {
	case first:
	case err != nil && (c.err == nil || c.err.Error() != err.Error()):
		log.Printf("[auth] Calls made with a person's token fail until the user-token server CA file is fixed: %v", err)
	case err == nil && c.seen != nil:
		log.Printf("[auth] Reloaded the user-token server CA file %s", c.path)
	case err == nil && c.err != nil:
		log.Printf("[auth] The user-token server CA file %s reads correctly again", c.path)
	}
	c.seen, c.data, c.err = info, data, err
	return data, err
}

func readUserTokenCA(path string, statErr error) ([]byte, error) {
	if statErr != nil {
		return nil, fmt.Errorf("read the CA file: %w", statErr)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the CA file: %w", err)
	}
	if !x509.NewCertPool().AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("the CA file %s holds no PEM certificates", path)
	}
	return data, nil
}

// userTokenConfig returns a config that carries only token, aimed at the
// user-token server when one is set. Its TLS settings replace the API
// server's: Radar trusts the CA configured for that server and nothing else,
// and a failed connection fails the call rather than trying the API server.
func userTokenConfig(base *rest.Config, token string) *rest.Config {
	cfg := rest.AnonymousClientConfig(base)
	if s := userTokenServer.Load(); s != nil {
		cfg.Host = s.Host
		cfg.APIPath = ""
		cfg.TLSClientConfig = rest.TLSClientConfig{ServerName: s.ServerName}
		if s.ca != nil {
			// The certificates themselves, not the path: client-go keys its
			// shared transports on the config, so a new CA gets a new
			// transport while the path would keep the old one. An unreadable
			// file leaves CAData empty; the guard refuses every request then.
			cfg.TLSClientConfig.CAData, _ = s.ca.load()
		}
		caData := cfg.TLSClientConfig.CAData
		cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
			return &userTokenServerOnly{next: rt, authority: s.authority, ca: s.ca, caData: caData}
		})
	}
	cfg.BearerToken = token
	return cfg
}

// userTokenServerOnly refuses any request that isn't for the user-token
// server over https. The HTTP client follows redirects, and client-go adds
// the token again below them, so without it a redirect from the proxy would
// carry the token to another host or over plain http. It also checks the CA
// file before each request: a client kept across a CA change (a long Helm
// operation) must not go on trusting certificates the file no longer holds,
// so its requests are refused while the file can't be read or holds other
// certificates than the client was built with. It sits below the token, so
// a refused request is never sent.
type userTokenServerOnly struct {
	next      http.RoundTripper
	authority string
	ca        *userTokenCA // nil: the system roots
	caData    []byte       // what the transport below trusts
}

func (t *userTokenServerOnly) RoundTrip(req *http.Request) (*http.Response, error) {
	refuse := func(err error) (*http.Response, error) {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, err
	}
	if t.ca != nil {
		data, err := t.ca.load()
		if err != nil {
			return refuse(fmt.Errorf("Radar can't check the certificate of the user-token server %s: %w", t.authority, err))
		}
		if !bytes.Equal(data, t.caData) {
			return refuse(fmt.Errorf("Radar stopped this call: the CA for the user-token server %s changed while it ran. Try again", t.authority))
		}
	}
	if req.URL.Scheme != "https" || !strings.EqualFold(req.URL.Host, t.authority) {
		return refuse(fmt.Errorf("Radar refused to send a token to %s://%s: only the user-token server %s may receive it", req.URL.Scheme, req.URL.Host, t.authority))
	}
	return t.next.RoundTrip(req)
}
