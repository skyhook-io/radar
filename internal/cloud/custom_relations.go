package cloud

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/skyhook-io/radar/pkg/prom"
	"github.com/skyhook-io/radar/pkg/relations/custom"
)

const customRelationsPath = "/api/agent/custom-relations"

// The agent asks Hub for its relationship rules at start, on each tunnel
// (re)connect, when Hub nudges it after an owner saves them, and every
// customRelationsResync in case a nudge was lost. Hub answers 304 when the
// revision the agent holds is current. A failed check keeps the rules in
// effect and is retried with backoff.
var (
	customRelationsResync   = 15 * time.Minute
	customRelationsMinGap   = 2 * time.Second
	customRelationsRetryMin = 30 * time.Second
	customRelationsRetryMax = 5 * time.Minute
	customRelationsTimeout  = 10 * time.Second
)

// CustomRelationsResponse is Hub's answer to GET /api/agent/custom-relations.
// Revision "empty" with no YAML means the org has no rules.
type CustomRelationsResponse struct {
	Revision string `json:"revision"`
	YAML     string `json:"yaml"`
}

var customRelationsPollers = struct {
	sync.Mutex
	set map[*customRelationsPoller]struct{}
}{set: map[*customRelationsPoller]struct{}{}}

// RequestCustomRelationsRefresh makes every running poller ask Hub for the
// rules now.
func RequestCustomRelationsRefresh() {
	customRelationsPollers.Lock()
	defer customRelationsPollers.Unlock()
	for p := range customRelationsPollers.set {
		p.requestPoll()
	}
}

type customRelationsPoller struct {
	hubOrigin string
	token     string
	client    *http.Client
	apply     func(CustomRelationsResponse)
	current   func() string
	nudge     chan struct{}
	lastError string
}

func newCustomRelationsPoller(cfg Config) (*customRelationsPoller, error) {
	origin, err := HubOriginFromWebSocketURL(cfg.URL)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = hubTLSConfig(cfg.CA, cfg.InsecureSkipVerify)
	return &customRelationsPoller{
		hubOrigin: origin,
		token:     cfg.Token,
		client: &http.Client{Timeout: customRelationsTimeout, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("Hub API redirects are not allowed")
		}},
		apply:   cfg.OnCustomRelations,
		current: cfg.CustomRelationsRevision,
		nudge:   make(chan struct{}, 1),
	}, nil
}

func (p *customRelationsPoller) requestPoll() {
	select {
	case p.nudge <- struct{}{}:
	default:
	}
}

func (p *customRelationsPoller) run(ctx context.Context) {
	customRelationsPollers.Lock()
	customRelationsPollers.set[p] = struct{}{}
	customRelationsPollers.Unlock()
	defer func() {
		customRelationsPollers.Lock()
		delete(customRelationsPollers.set, p)
		customRelationsPollers.Unlock()
	}()

	retry := customRelationsRetryMin
	ok := p.poll(ctx)
	last := time.Now()
	for {
		wait := customRelationsResync
		if !ok {
			wait = retry
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			if !ok {
				retry = min(retry*2, customRelationsRetryMax)
			}
		case <-p.nudge:
			timer.Stop()
			if gap := customRelationsMinGap - time.Since(last); gap > 0 && !sleep(ctx, gap) {
				return
			}
		}
		if ok = p.poll(ctx); ok {
			retry = customRelationsRetryMin
		}
		last = time.Now()
	}
}

func (p *customRelationsPoller) poll(ctx context.Context) bool {
	resp, unchanged, err := p.fetch(ctx)
	if err != nil {
		if ctx.Err() == nil && err.Error() != p.lastError {
			p.lastError = err.Error()
			log.Printf("[cloud] custom relations check failed; keeping the current rules: %s", err)
		}
		return false
	}
	p.lastError = ""
	if !unchanged {
		p.apply(resp)
	}
	return true
}

// fetch asks Hub for the rules. unchanged is true when Hub answered 304 for
// the revision the agent holds, and when a Hub that predates the endpoint
// answered 404, which leaves any rules from a newer Hub in place.
func (p *customRelationsPoller) fetch(ctx context.Context) (out CustomRelationsResponse, unchanged bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.hubOrigin+customRelationsPath, nil)
	if err != nil {
		return out, false, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	if p.current != nil {
		if rev := p.current(); rev != "" {
			req.Header.Set("If-None-Match", `"`+rev+`"`)
		}
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return out, false, fmt.Errorf("reach Radar Hub: %s", prom.RedactURLs(err.Error()))
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotModified, http.StatusNotFound:
		return out, true, nil
	case http.StatusUnauthorized:
		return out, false, errors.New("Radar Hub rejected this cluster's token")
	default:
		return out, false, fmt.Errorf("Radar Hub answered %s", resp.Status)
	}
	// The document is capped where it is parsed. JSON escaping can turn each
	// byte into six (Go escapes <, > and & as \u003c), so a document Hub
	// accepted always fits.
	const limit = 6*custom.MaxDocumentBytes + 4096
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return out, false, fmt.Errorf("read custom relations: %w", err)
	}
	if len(body) > limit {
		return out, false, errors.New("read custom relations: response is too large")
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return out, false, fmt.Errorf("decode custom relations: %w", err)
	}
	if out.Revision == "" {
		return out, false, errors.New("custom relations answer has no revision")
	}
	return out, false, nil
}
