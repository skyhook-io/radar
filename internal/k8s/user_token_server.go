package k8s

import (
	"bytes"
	"context"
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
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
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

// UseCASecret makes Radar read the user-token server's CA from a Secret
// through the Kubernetes API, with its own ServiceAccount, instead of from a
// file. The Secret may be in another namespace than Radar's, which a mounted
// Secret can't be. Radar reads it again every caSecretRefresh, so a rotated
// CA applies without a restart. Key "" is ca.crt. The first read happens in
// CheckUserTokenServerCA, once Radar has its Kubernetes client.
func (s *UserTokenServer) UseCASecret(namespace, name, key string) error {
	namespace, name, key = strings.TrimSpace(namespace), strings.TrimSpace(name), strings.TrimSpace(key)
	if s.ca != nil {
		return errors.New("set either a CA file or a CA Secret, not both")
	}
	if len(validation.IsDNS1123Label(namespace)) > 0 || len(validation.IsDNS1123Subdomain(name)) > 0 {
		return fmt.Errorf("the CA Secret must be <namespace>/<name> of a Secret, not %q", namespace+"/"+name)
	}
	if key == "" {
		key = "ca.crt"
	}
	if len(validation.IsConfigMapKey(key)) > 0 {
		return fmt.Errorf("the CA Secret key %q is not a valid Secret key", key)
	}
	s.ca = &userTokenCA{secret: &caSecretRef{namespace: namespace, name: name, key: key}}
	return nil
}

// CheckUserTokenServerCA reads a CA Secret set with UseCASecret for the first
// time, so a missing Secret or a missing permission stops Radar at startup
// rather than failing every person's first call. Nothing to do otherwise.
func CheckUserTokenServerCA() error {
	s := userTokenServer.Load()
	if s == nil || s.ca == nil || s.ca.secret == nil {
		return nil
	}
	conn := Current()
	if conn == nil {
		return errors.New("Radar has no Kubernetes client to read the CA Secret with")
	}
	return s.ca.useClient(conn.ClientInterface())
}

// useClient sets the client a CA Secret is read with, Radar's own
// ServiceAccount's and never a person's token, and reads it once. The
// connection stays the startup one: a user-token server refuses context
// switches.
func (c *userTokenCA) useClient(client kubernetes.Interface) error {
	c.mu.Lock()
	c.client = client
	c.mu.Unlock()
	_, err := c.load()
	return err
}

// caSecretRefresh is how long Radar keeps a CA read from a Secret before
// reading it again: about as long as the kubelet takes to update a mounted
// one.
var caSecretRefresh = time.Minute

// caSecretRetry is how soon Radar reads a CA Secret again after a read
// failed.
var caSecretRetry = 5 * time.Second

type caSecretRef struct{ namespace, name, key string }

// userTokenCA is the CA file for the user-token server. Radar reads it again
// when the file changes, so a rotated CA (a renewed ConfigMap or Secret
// mounted into the pod) applies to the next call without a restart. The
// kubelet updates a mounted ConfigMap or Secret with a delay, usually a minute
// or two. An inline caBundle in the chart is a different case: the chart
// restarts Radar when it changes (checksum annotation on the pod).
type userTokenCA struct {
	path   string
	secret *caSecretRef // set: read from this Secret, not from path

	read       time.Time            // when the Secret was last read
	wait       time.Duration        // how long that read stands
	refreshing bool                 // a read is in flight
	client     kubernetes.Interface // reads the Secret; set by useClient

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
	if c.secret != nil {
		return c.loadSecret()
	}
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

// loadSecret is load for a CA kept in a Secret: it reads the Secret again
// once caSecretRefresh has passed, and otherwise returns what it read last.
// One call reads while the others keep using the last answer, so a slow API
// server doesn't stall every person's call. A read that fails on the way
// (timeout, throttling, a restarting API server) keeps the last good CA and
// is retried after caSecretRetry; a Secret that is gone, denied or holds no
// certificate fails closed.
func (c *userTokenCA) loadSecret() ([]byte, error) {
	c.mu.Lock()
	if !c.read.IsZero() && (c.refreshing || time.Since(c.read) < c.wait) {
		data, err := c.data, c.err
		c.mu.Unlock()
		return data, err
	}
	c.refreshing = true
	client, ref := c.client, c.secret
	c.mu.Unlock()

	data, err := readUserTokenCASecret(client, ref)

	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshing = false
	where := ref.namespace + "/" + ref.name
	var transient *transientCAReadError
	if errors.As(err, &transient) && c.err == nil && c.data != nil {
		log.Printf("[auth] Couldn't read the user-token server CA Secret %s; keeping the CA it held and trying again in %s: %v", where, caSecretRetry, err)
		c.read, c.wait = time.Now(), caSecretRetry
		return c.data, nil
	}
	if err != nil {
		data = nil
	}
	first := c.read.IsZero()
	switch {
	case first:
	case err != nil && (c.err == nil || c.err.Error() != err.Error()):
		log.Printf("[auth] Calls made with a person's token fail until the user-token server CA Secret %s is fixed: %v", where, err)
	case err == nil && c.err != nil:
		log.Printf("[auth] The user-token server CA Secret %s reads correctly again", where)
	case err == nil && !bytes.Equal(data, c.data):
		log.Printf("[auth] Reloaded the user-token server CA Secret %s", where)
	}
	c.read, c.wait, c.data, c.err = time.Now(), caSecretRefresh, data, err
	if err != nil {
		c.wait = caSecretRetry
	}
	return data, err
}

// transientCAReadError is a CA Secret read that failed on the way to the
// Secret, not an answer about it.
type transientCAReadError struct{ err error }

func (e *transientCAReadError) Error() string { return e.err.Error() }
func (e *transientCAReadError) Unwrap() error { return e.err }

func readUserTokenCASecret(client kubernetes.Interface, ref *caSecretRef) ([]byte, error) {
	where := ref.namespace + "/" + ref.name
	if client == nil {
		return nil, fmt.Errorf("read the CA Secret %s: Radar has no Kubernetes client yet", where)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	secret, err := client.CoreV1().Secrets(ref.namespace).Get(ctx, ref.name, metav1.GetOptions{})
	if err != nil {
		err = fmt.Errorf("read the CA Secret %s: %w", where, err)
		if !apierrors.IsNotFound(err) && !apierrors.IsForbidden(err) && !apierrors.IsUnauthorized(err) {
			err = &transientCAReadError{err: err}
		}
		return nil, err
	}
	data, ok := secret.Data[ref.key]
	if !ok {
		return nil, fmt.Errorf("the CA Secret %s has no key %q", where, ref.key)
	}
	if !x509.NewCertPool().AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("the CA Secret %s key %q holds no PEM certificates", where, ref.key)
	}
	return data, nil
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
