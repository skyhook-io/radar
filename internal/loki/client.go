package loki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/intstr"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/prom"
)

// ErrNotConfigured: Loki is off for this connection: its settings are invalid.
var ErrNotConfigured = errors.New("Loki is not connected")

// ErrHeadersRequireURL: credentials are never sent to an auto-discovered
// endpoint, where anyone who can create a Service could receive them.
var ErrHeadersRequireURL = errors.New("Loki headers are set but no Loki URL; set the URL, or remove the headers to discover Loki")

// ErrUnavailable: Loki could not be found or reached.
var ErrUnavailable = errors.New("Loki is unavailable")

// UpstreamError is Loki answering with an error status. Message is redacted.
type UpstreamError struct {
	StatusCode int
	Message    string
}

func (e *UpstreamError) Error() string { return e.Message }

// Status is what may leave the server about the Loki connection: never a
// header value or a full URL.
type Status struct {
	Configured    bool          `json:"configured"`
	Connected     bool          `json:"connected"`
	Discovering   bool          `json:"discovering"`
	Address       string        `json:"address,omitempty"`
	Source        string        `json:"source,omitempty"` // "manual" | "discovered"
	Labels        *StreamLabels `json:"labels,omitempty"`
	HistoryReason string        `json:"historyReason,omitempty"`
	Error         string        `json:"error,omitempty"`
}

// forwardProbeTimeout bounds one candidate's probe through its forward, so
// a pod that accepts the connection and never answers can't use up the whole
// discovery budget.
var forwardProbeTimeout = 8 * time.Second

const (
	directProbeTimeout = 2 * time.Second
	discoveryTimeout   = 30 * time.Second
	requestTimeout     = 30 * time.Second
	retryAfter         = 30 * time.Second
	maxResponseBytes   = 8 << 20
)

// process holds what comes from how Radar runs, the same for every connection.
var process struct {
	mu sync.Mutex
	// cluster* come from --loki-cluster.
	clusterLabel, clusterValue string
	clusterRequired            bool
	discoveryRestricted        bool
	ownNamespace               string
}

// SetDiscoveryScope: restricted limits discovery to the known Loki
// namespaces and own (Radar's namespace, may be empty).
func SetDiscoveryScope(restricted bool, own string) {
	process.mu.Lock()
	defer process.mu.Unlock()
	process.discoveryRestricted, process.ownNamespace = restricted, own
}

// SetCluster sets this cluster's value for Loki's cluster label (label ""
// uses the detected one); required refuses History when Loki has a cluster
// label and no value is set.
func SetCluster(label, value string, required bool) {
	process.mu.Lock()
	defer process.mu.Unlock()
	process.clusterLabel, process.clusterValue, process.clusterRequired = label, value, required
}

func withCluster(l StreamLabels) StreamLabels {
	process.mu.Lock()
	defer process.mu.Unlock()
	if process.clusterLabel != "" {
		l.Cluster = process.clusterLabel
	}
	l.ClusterValue, l.ClusterRequired = process.clusterValue, process.clusterRequired
	return l
}

// Client is one cluster connection's Loki. Its settings are fixed when the
// connection's integrations are built; new settings build a new Client, and
// Close ends the attempt and the forward this one holds.
type Client struct {
	enabled   bool
	manualURL string
	headers   map[string]string

	// Seams for tests; NewClient points them at the connection.
	listServices func() ([]corev1.Service, bool)
	startForward func(ctx context.Context, ns, name string, port int) (string, error)
	stopForward  func()
	namedPodPort func(namespace string, selector map[string]string, name string) int

	mu         sync.Mutex
	closed     bool
	baseURL    string
	source     string
	labels     *StreamLabels
	lastErr    string
	inflight   chan struct{}      // closed when the running attempt ends
	cancel     context.CancelFunc // cancels the running attempt
	failedAt   time.Time          // when the last attempt failed
	generation int                // bumped by Close and each new connection

	// forward is the one tunnel this Client holds. Its own lock, never held
	// while taking mu, because stopForward runs under mu.
	forward struct {
		mu sync.Mutex
		t  tunnel
	}
}

// NewClient builds conn's Loki from its settings: a URL means that Loki, none
// means find it in the cluster. settingsErr turns Loki off and becomes the
// status error. conn nil leaves discovery without a cluster (tests).
func NewClient(conn *k8s.Connection, settings prom.Connection, settingsErr error) *Client {
	c := &Client{enabled: settingsErr == nil, manualURL: strings.TrimRight(settings.URL, "/"), headers: maps.Clone(settings.Headers)}
	c.listServices = func() ([]corev1.Service, bool) { return nil, false }
	c.startForward = func(context.Context, string, string, int) (string, error) {
		return "", errors.New("no cluster connection")
	}
	c.stopForward = c.releaseForward
	c.namedPodPort = func(string, map[string]string, string) int { return 0 }
	if conn != nil {
		c.listServices = func() ([]corev1.Service, bool) { return cachedServices(conn.ResourceCache()) }
		c.namedPodPort = func(ns string, sel map[string]string, name string) int {
			return cachedNamedPodPort(conn.ResourceCache(), ns, sel, name)
		}
		c.startForward = func(ctx context.Context, ns, name string, port int) (string, error) {
			h, err := conn.PortForwards().Start(ctx, portforward.OwnerLoki, ns, name, port)
			if err != nil {
				return "", err
			}
			c.holdForward(h)
			return h.Address(), nil
		}
	}
	if settingsErr != nil {
		c.lastErr = c.scrubLocked(settingsErr.Error())
		c.manualURL, c.headers = "", nil
	}
	return c
}

// Close forgets the connection and cancels a running attempt; reads through
// this Client fail from then on.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	c.generation++
	c.baseURL, c.source, c.labels = "", "", nil
	if c.cancel != nil {
		c.cancel()
	}
	c.stopForward()
	return nil
}

// Status describes the connection for the status endpoint.
func (c *Client) Status() Status {
	if c == nil {
		return Status{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	st := Status{Configured: c.enabled, Discovering: c.inflight != nil, Error: c.lastErr}
	address := c.manualURL
	if c.connectedLocked() {
		st.Connected, st.Source, address = true, c.source, c.baseURL
		if c.labels != nil {
			l := withCluster(*c.labels)
			st.Labels, st.HistoryReason = &l, l.HistoryReason()
		}
	}
	if address != "" {
		st.Address = prom.SafeAddress(address)
	}
	return st
}

func (c *Client) connectedLocked() bool {
	return c.enabled && !c.closed && c.baseURL != ""
}

// Kick starts a connection attempt in the background when Loki is
// configured but not connected, at most once per retryAfter after a failure,
// so polling the status never turns into repeated discovery.
func (c *Client) Kick() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.enabled && !c.closed && !c.connectedLocked() && c.inflight == nil && time.Since(c.failedAt) >= retryAfter {
		c.startAttemptLocked()
	}
}

func (c *Client) startAttemptLocked() chan struct{} {
	done := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), discoveryTimeout)
	c.inflight, c.cancel = done, cancel
	process.mu.Lock()
	scope := discoveryScope{process.discoveryRestricted, process.ownNamespace}
	process.mu.Unlock()
	go c.attempt(ctx, done, c.generation, scope)
	return done
}

// EnsureConnected finds and probes Loki unless a connection is already known.
// Concurrent callers share one attempt, which runs on its own and outlives a
// caller whose ctx ends first.
func (c *Client) EnsureConnected(ctx context.Context) error {
	if c == nil {
		return ErrNotConfigured
	}
	c.mu.Lock()
	switch {
	case c.closed:
		c.mu.Unlock()
		return errConnectionChanged
	case !c.enabled:
		c.mu.Unlock()
		return ErrNotConfigured
	case c.connectedLocked():
		c.mu.Unlock()
		return nil
	}
	wait := c.inflight
	if wait == nil && time.Since(c.failedAt) < retryAfter {
		lastErr := c.lastErr
		c.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrUnavailable, lastErr)
	}
	if wait == nil {
		wait = c.startAttemptLocked()
	}
	c.mu.Unlock()
	select {
	case <-wait:
	case <-ctx.Done():
		return ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.connectedLocked():
		return nil
	case c.closed:
		return errConnectionChanged
	}
	return fmt.Errorf("%w: %s", ErrUnavailable, c.lastErr)
}

// attempt connects for one generation. A Close during it wins: its result is
// dropped, and a forward it opened is stopped (no newer attempt can own one
// while this one is in flight).
func (c *Client) attempt(ctx context.Context, done chan struct{}, generation int, scope discoveryScope) {
	base, source, found, err := c.connect(ctx, scope)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cancel()
	c.inflight, c.cancel = nil, nil
	close(done)
	switch {
	case c.generation != generation:
		if err == nil && source == "discovered" {
			c.stopForward()
		}
	case err == nil:
		c.generation++ // a read through an older connection can't drop this one
		c.baseURL, c.source, c.labels, c.lastErr = base, source, &found, ""
	default:
		c.lastErr, c.failedAt = c.scrubLocked(err.Error()), time.Now()
	}
}

type discoveryScope struct {
	restricted bool
	own        string
}

func (c *Client) connect(ctx context.Context, scope discoveryScope) (base, source string, found StreamLabels, err error) {
	if c.manualURL != "" {
		found, err = probe(ctx, c.manualURL, c.headers)
		return c.manualURL, "manual", found, err
	}
	if len(c.headers) > 0 {
		return "", "", found, ErrHeadersRequireURL
	}
	services, ok := c.listServices()
	if !ok {
		return "", "", found, errors.New("Radar can't list Services, so it can't find Loki; set the Loki URL")
	}
	candidates := Candidates(services)
	if len(candidates) == 0 {
		return "", "", found, errors.New("no Loki Service among the Services Radar can read; set the Loki URL")
	}
	if candidates, err = chooseCandidates(candidates, scope.restricted, scope.own); err != nil {
		return "", "", found, err
	}
	var lastErr error
	for _, cand := range candidates {
		direct := fmt.Sprintf("http://%s.%s.svc:%d", cand.Name, cand.Namespace, cand.Port)
		probeCtx, cancel := context.WithTimeout(ctx, directProbeTimeout)
		found, err = probe(probeCtx, direct, c.headers)
		cancel()
		if err == nil {
			return direct, "discovered", found, nil
		}
		address, ferr := c.startForward(ctx, cand.Namespace, cand.Name, c.podPort(cand))
		if ferr != nil {
			lastErr = fmt.Errorf("%s/%s: %w", cand.Namespace, cand.Name, ferr)
			continue
		}
		probeCtx, cancel = context.WithTimeout(ctx, forwardProbeTimeout)
		found, err = probe(probeCtx, address, c.headers)
		cancel()
		if err == nil {
			return address, "discovered", found, nil
		}
		c.stopForward()
		lastErr = fmt.Errorf("%s/%s: %w", cand.Namespace, cand.Name, err)
	}
	return "", "", found, lastErr
}

// probe asks Loki for its label names, which both proves it answers and
// tells how its streams are labelled.
func probe(ctx context.Context, base string, headers map[string]string) (StreamLabels, error) {
	body, err := transport(base, headers).Do(ctx, http.MethodGet, "/loki/api/v1/labels", nil)
	if err != nil {
		return StreamLabels{}, err
	}
	var resp struct {
		Status string   `json:"status"`
		Data   []string `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Status != "success" {
		return StreamLabels{}, errors.New("the endpoint did not answer like Loki")
	}
	return DetectLabels(resp.Data), nil
}

func transport(base string, headers map[string]string) *prom.HTTPTransport {
	t := prom.NewHTTPTransport(base, "", &http.Client{Timeout: requestTimeout})
	t.Headers = headers
	t.MaxResponseBytes = maxResponseBytes
	return t
}

var errConnectionChanged = fmt.Errorf("%w: the connection changed; try again", ErrUnavailable)

// Get runs one read against Loki. A Loki error status comes back as
// *UpstreamError; an unreachable Loki as ErrUnavailable, and a discovered
// address is dropped so the next read finds Loki again. An answer that
// arrives after the connection changed (a lost forward found again, Close)
// belongs to the old one and is dropped.
func (c *Client) Get(ctx context.Context, path string, params url.Values) ([]byte, error) {
	if err := c.EnsureConnected(ctx); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if !c.connectedLocked() { // changed since EnsureConnected returned
		c.mu.Unlock()
		return nil, errConnectionChanged
	}
	base, headers, generation := c.baseURL, maps.Clone(c.headers), c.generation
	c.mu.Unlock()
	body, err := transport(base, headers).Do(ctx, http.MethodGet, path, params)
	c.mu.Lock()
	defer c.mu.Unlock()
	current := c.connectedLocked() && c.generation == generation
	var httpErr *prom.HTTPError
	var respErr *prom.ResponseError
	switch {
	case !current:
		return nil, errConnectionChanged
	case err == nil:
		return body, nil
	case errors.As(err, &httpErr):
		return nil, &UpstreamError{StatusCode: httpErr.StatusCode, Message: c.scrubLocked(httpErr.Error())}
	case errors.Is(err, prom.ErrResponseTooLarge):
		// Loki answered; the answer is just too big. Keep the connection.
		return nil, &UpstreamError{Message: "the answer is larger than Radar reads; choose a shorter window or fewer lines"}
	case ctx.Err() == nil && !isTimeout(err) && !errors.As(err, &respErr) && c.source == "discovered":
		// Loki didn't answer at all: find it again on the next read. A
		// cancelled or slow read, or a bad body, says nothing about that.
		c.baseURL = ""
	}
	return nil, fmt.Errorf("%w: %s", ErrUnavailable, c.scrubLocked(err.Error()))
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || (errors.As(err, &netErr) && netErr.Timeout())
}

// Labels is the detected stream labelling, once connected.
func (c *Client) Labels() (StreamLabels, bool) {
	if c == nil {
		return StreamLabels{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.connectedLocked() || c.labels == nil {
		return StreamLabels{}, false
	}
	return withCluster(*c.labels), true
}

// minScrubbedLength: shorter header values (a numeric tenant ID) aren't
// credentials, and replacing them would garble every number in a message.
const minScrubbedLength = 4

// scrubLocked removes every configured header value and URL from text.
func (c *Client) scrubLocked(text string) string {
	for _, v := range c.headers {
		if len(v) >= minScrubbedLength {
			text = strings.ReplaceAll(text, v, "<redacted>")
		}
	}
	return prom.RedactURLs(text)
}

// tunnel is the port-forward discovery opened; *portforward.Handle in production.
type tunnel interface {
	Address() string
	Done() <-chan struct{}
	Stop()
}

// holdForward makes t the tunnel this Client uses, stopping the one it replaces.
func (c *Client) holdForward(t tunnel) {
	c.forward.mu.Lock()
	old := c.forward.t
	c.forward.t = t
	c.forward.mu.Unlock()
	if old != nil {
		old.Stop()
	}
	go c.watchForward(t)
}

func (c *Client) releaseForward() {
	c.forward.mu.Lock()
	t := c.forward.t
	c.forward.t = nil
	c.forward.mu.Unlock()
	if t != nil {
		t.Stop()
	}
}

// watchForward drops the discovered address when t ends while still held: its
// pod went away or its connection closed. A tunnel stopped or replaced on
// purpose is no longer held by then.
func (c *Client) watchForward(t tunnel) {
	<-t.Done()
	c.forward.mu.Lock()
	lost := c.forward.t == t
	if lost {
		c.forward.t = nil
	}
	c.forward.mu.Unlock()
	if !lost {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.source == "discovered" && c.baseURL == t.Address() {
		c.baseURL = ""
	}
}

// cachedServices: ok is false when Radar can't list Services at all.
func cachedServices(cache *k8s.ResourceCache) ([]corev1.Service, bool) {
	if cache == nil || cache.Services() == nil {
		return nil, false
	}
	list, err := cache.Services().List(labels.Everything())
	if err != nil {
		return nil, false
	}
	out := make([]corev1.Service, 0, len(list))
	for _, s := range list {
		out = append(out, *s)
	}
	return out, true
}

// DefaultLimit is the most lines one read returns.
const DefaultLimit = 5000

// Line is one log line with the pod and container it came from.
type Line struct {
	Time           time.Time
	Pod, Container string
	Text           string
}

// Lines is a read's result, oldest first. Truncated: Loki returned the limit,
// so older lines in the window were left out.
type Lines struct {
	Items     []Line
	Truncated bool
}

// QueryRange reads the newest lines of selector in w, up to limit, and
// returns them oldest first. selector must come from PodSelector: nothing
// else reaches the query. labels map the streams back to
// pods and containers.
func (c *Client) QueryRange(ctx context.Context, labels StreamLabels, selector string, w Window, limit int) (Lines, error) {
	release, err := acquireRead(readerKey(ctx))
	if err != nil {
		return Lines{}, err
	}
	defer release()
	return c.queryRange(ctx, labels, func(stream map[string]string) string { return stream[labels.Container] }, selector, w, limit)
}

// queryRange is QueryRange for a caller that already holds a read;
// containerOf names a stream's container.
func (c *Client) queryRange(ctx context.Context, labels StreamLabels, containerOf func(map[string]string) string, selector string, w Window, limit int) (Lines, error) {
	params := url.Values{
		"query":     {selector},
		"start":     {strconv.FormatInt(w.Start.UnixNano(), 10)},
		"end":       {strconv.FormatInt(w.End.UnixNano(), 10)},
		"limit":     {strconv.Itoa(limit)},
		"direction": {"backward"},
	}
	body, err := c.Get(ctx, "/loki/api/v1/query_range", params)
	if err != nil {
		return Lines{}, err
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Stream map[string]string `json:"stream"`
				Values [][2]string       `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Status != "success" || resp.Data.ResultType != "streams" {
		return Lines{}, fmt.Errorf("%w: Loki's answer was not a list of streams", ErrUnavailable)
	}
	var out Lines
	for _, stream := range resp.Data.Result {
		// direction=backward lists each stream newest first: walk it from the end
		// so lines sharing a timestamp (a multi-line stack trace) keep their order.
		for i := len(stream.Values) - 1; i >= 0; i-- {
			v := stream.Values[i]
			ns, err := strconv.ParseInt(v[0], 10, 64)
			if err != nil {
				continue
			}
			out.Items = append(out.Items, Line{Time: time.Unix(0, ns).UTC(), Pod: stream.Stream[labels.Pod], Container: containerOf(stream.Stream), Text: v[1]})
		}
	}
	sort.SliceStable(out.Items, func(i, j int) bool { return out.Items[i].Time.Before(out.Items[j].Time) })
	out.Truncated = len(out.Items) >= limit
	return out, nil
}

// podPort is the port a forward to the Service's pod must use: the Service
// port's target, which may be named (Loki's gateway maps 80 to a named port).
func (c *Client) podPort(cand Candidate) int {
	switch {
	case cand.Target.Type == intstr.String:
		if p := c.namedPodPort(cand.Namespace, cand.Selector, cand.Target.StrVal); p > 0 {
			return p
		}
	case cand.Target.IntVal > 0:
		return int(cand.Target.IntVal)
	}
	return cand.Port
}

func cachedNamedPodPort(cache *k8s.ResourceCache, namespace string, selector map[string]string, name string) int {
	if cache == nil || cache.Pods() == nil || len(selector) == 0 {
		return 0
	}
	pods, err := cache.Pods().Pods(namespace).List(labels.SelectorFromSet(selector))
	if err != nil {
		return 0
	}
	for _, pod := range pods {
		for _, c := range pod.Spec.Containers {
			for _, p := range c.Ports {
				if p.Name == name {
					return int(p.ContainerPort)
				}
			}
		}
	}
	return 0
}
