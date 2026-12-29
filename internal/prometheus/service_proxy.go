package prometheus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	pathpkg "path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/skyhook-io/radar/pkg/prom"
	"k8s.io/client-go/rest"
)

const serviceProxyResponseLimit int64 = 10 << 20

// A proxy probe pass is bounded like the direct pass so slow candidates
// cannot consume the whole discovery deadline.
var serviceProxyProbeBudget = 4 * time.Second

// ErrServiceProxyForbidden identifies a GET endpoint rejected by
// services/proxy RBAC. PromQL queries use POST and need only create.
var ErrServiceProxyForbidden = errors.New("Kubernetes service proxy denied a GET request; grant get on services/proxy for this endpoint")

const serviceProxyGrant = "create services/proxy"

type serviceProxyTarget struct {
	namespace string
	name      string
	port      int
	basePath  string
}

func (t serviceProxyTarget) address() string {
	return "k8s-services-proxy://" + t.namespace + "/" + t.name + ":" + strconv.Itoa(t.port) + t.basePath
}

// displayAddress is what status shows people in place of address, which is
// Radar's own notation.
func (t serviceProxyTarget) displayAddress() string {
	return t.namespace + "/" + t.name + ":" + strconv.Itoa(t.port) + t.basePath + " through the Kubernetes API"
}

func (t serviceProxyTarget) path(path string) string {
	service := url.PathEscape("http:" + t.name + ":" + strconv.Itoa(t.port))
	return "/api/v1/namespaces/" + url.PathEscape(t.namespace) + "/services/" + service + "/proxy" + t.basePath + path
}

// serviceProxyClient shares the Kubernetes API server's authenticated transport
// across the per-request Prometheus transports built for one connection.
type serviceProxyClient struct {
	target       serviceProxyTarget
	host         string
	roundTripper http.RoundTripper
	// createDenied is set when Kubernetes, not the backend, refused a POST.
	createDenied atomic.Bool
}

func newServiceProxyClient(config *rest.Config, target serviceProxyTarget) (*serviceProxyClient, error) {
	if config == nil || strings.TrimSpace(config.Host) == "" {
		return nil, errors.New("Kubernetes API server configuration is unavailable")
	}
	cfg := rest.CopyConfig(config)
	transport, err := rest.TransportFor(cfg)
	if err != nil {
		return nil, fmt.Errorf("build Kubernetes API transport: %w", err)
	}
	return &serviceProxyClient{
		target:       target,
		host:         strings.TrimRight(cfg.Host, "/"),
		roundTripper: transport,
	}, nil
}

func (p *serviceProxyClient) transport(headers map[string]string, timeout time.Duration, maxResponseBytes int64) prom.Transport {
	return serviceProxyTransport{
		proxy:            p,
		headers:          copyHeaders(headers),
		timeout:          timeout,
		maxResponseBytes: maxResponseBytes,
	}
}

type serviceProxyTransport struct {
	proxy            *serviceProxyClient
	headers          map[string]string
	timeout          time.Duration
	maxResponseBytes int64
}

func (t serviceProxyTransport) Address() string {
	return t.proxy.target.address()
}

// Do routes a Prometheus API call through the Kubernetes service proxy. The
// proxy maps GET to the Kubernetes "get" verb and POST to "create", so PromQL
// query endpoints always use POST; other endpoints keep their original method.
func (t serviceProxyTransport) Do(ctx context.Context, method, path string, params url.Values) ([]byte, error) {
	requestMethod := method
	if requestMethod == http.MethodGet && isPromQLQueryPath(path) {
		requestMethod = http.MethodPost
	}

	endpoint := t.proxy.host + t.proxy.target.path(path)
	var body io.Reader
	if requestMethod == http.MethodPost {
		body = strings.NewReader(params.Encode())
	} else if encoded := params.Encode(); encoded != "" {
		endpoint += "?" + encoded
	}

	req, err := http.NewRequestWithContext(ctx, requestMethod, endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("prometheus service proxy: build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	for key, value := range t.headers {
		if !forwardableProxyHeader(key) {
			continue
		}
		req.Header.Set(key, value)
	}
	if requestMethod == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	client := &http.Client{
		Transport: t.proxy.roundTripper,
		Timeout:   t.timeout,
		CheckRedirect: func(next *http.Request, via []*http.Request) error {
			if len(via) == 0 {
				return errors.New("redirect has no original request")
			}
			if !withinProxyPath(next.URL.Path, t.proxy.target.path("")) {
				return errors.New("redirect outside Kubernetes service proxy path refused")
			}
			return nil
		},
	}
	resp, err := prom.SameOriginRedirectClient(client).Do(req)
	if err != nil {
		return nil, fmt.Errorf("prometheus service proxy: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	limit := t.maxResponseBytes
	if limit <= 0 {
		limit = serviceProxyResponseLimit
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("prometheus service proxy: read body: %w", &prom.ResponseError{StatusCode: resp.StatusCode, Err: err})
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("prometheus service proxy: %w (%d bytes)", &prom.ResponseError{StatusCode: resp.StatusCode, Err: prom.ErrResponseTooLarge}, limit)
	}
	if resp.StatusCode != http.StatusOK {
		httpErr := &prom.HTTPError{StatusCode: resp.StatusCode, URL: t.Address() + path, Body: data}
		if resp.StatusCode == http.StatusForbidden && requestMethod == http.MethodGet {
			return nil, fmt.Errorf("%w: GET %s: %v", ErrServiceProxyForbidden, path, httpErr)
		}
		if resp.StatusCode == http.StatusForbidden && isKubernetesStatus(data) {
			t.proxy.createDenied.Store(true)
		}
		return nil, httpErr
	}
	return data, nil
}

func isKubernetesStatus(body []byte) bool {
	var status struct {
		Kind string `json:"kind"`
	}
	return json.Unmarshal(body, &status) == nil && status.Kind == "Status"
}

func isPromQLQueryPath(path string) bool {
	return path == "/api/v1/query" || path == "/api/v1/query_range"
}

func withinProxyPath(nextPath, proxyPath string) bool {
	next := pathpkg.Clean(nextPath)
	proxy := pathpkg.Clean(proxyPath)
	return next == proxy || strings.HasPrefix(next, proxy+"/")
}

// tryServiceProxy gives the proxy pass its own budget. Exhausting only that
// budget is not a discovery failure: the caller goes on to its other lanes or
// its own error. denied reports that Kubernetes refused every candidate.
func (c *Client) tryServiceProxy(ctx context.Context, candidates []prom.Candidate, gen uint64) (endpoint *discoveredEndpoint, denied bool, err error) {
	proxyCtx, cancel := context.WithTimeout(ctx, serviceProxyProbeBudget)
	defer cancel()
	endpoint, denied, err = c.connectViaServiceProxy(proxyCtx, candidates, gen)
	if err != nil && ctx.Err() == nil && errors.Is(proxyCtx.Err(), context.DeadlineExceeded) {
		log.Printf("[prometheus] service proxy probe pass exceeded %s; continuing fallback", serviceProxyProbeBudget)
		return nil, false, nil
	}
	return endpoint, denied, err
}

// Kubernetes authentication and impersonation headers come from the rest
// config, never from Prometheus request headers.
func forwardableProxyHeader(name string) bool {
	lower := strings.ToLower(name)
	return lower != "authorization" && lower != "proxy-authorization" && !strings.HasPrefix(lower, "impersonate-")
}

// connectViaServiceProxy probes candidates through the Kubernetes API server
// proxy after the lanes before it failed. It returns nil without error when
// the proxy cannot reach a Prometheus, leaving the caller to decide the outcome.
func (c *Client) connectViaServiceProxy(ctx context.Context, candidates []prom.Candidate, gen uint64) (endpoint *discoveredEndpoint, denied bool, err error) {
	if c.k8sConfig == nil || strings.TrimSpace(c.k8sConfig.Host) == "" {
		return nil, false, nil
	}
	c.mu.RLock()
	headers := copyHeaders(c.headers)
	var timeout time.Duration
	if c.httpClient != nil {
		timeout = c.httpClient.Timeout
	}
	c.mu.RUnlock()

	refused := 0
	for _, candidate := range candidates {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		target := serviceProxyTarget{
			namespace: candidate.Namespace,
			name:      candidate.Name,
			port:      candidate.Port,
			basePath:  candidate.BasePath,
		}
		proxy, err := newServiceProxyClient(c.k8sConfig, target)
		if err != nil {
			log.Printf("[prometheus] service proxy unavailable for %s/%s: %v", candidate.Namespace, candidate.Name, err)
			continue
		}
		ok, reason := prom.NewClient(proxy.transport(headers, timeout, 0)).Probe(ctx)
		if !ok {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if proxy.createDenied.Load() {
				refused++
			}
			log.Printf("[prometheus] service proxy probe for %s/%s:%d rejected (%s)", candidate.Namespace, candidate.Name, candidate.Port, reason)
			continue
		}

		c.mu.Lock()
		connected := c.markConnectedLocked(target.address(), target.basePath, candidate.Key(), gen, nil)
		if connected {
			c.serviceProxy = proxy
			c.prom = nil
		}
		c.mu.Unlock()
		if !connected {
			return nil, false, errDiscoverySuperseded
		}
		c.setDiscoveryServiceFromCandidate(candidate)
		return &discoveredEndpoint{addr: target.address(), basePath: target.basePath}, false, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	return nil, len(candidates) > 0 && refused == len(candidates), nil
}
