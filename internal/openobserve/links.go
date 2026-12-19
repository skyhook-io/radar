package openobserve

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/pkg/prom"
	oo "github.com/skyhook-io/radar/pkg/prom/openobserve"
)

const (
	linkTimeout     = 10 * time.Second
	presenceTimeout = 5 * time.Second

	// A cluster found sending is trusted for longer, so a collector that stops
	// doesn't soon hide the logs from before it did.
	sendingTTL    = time.Hour
	notSendingTTL = 10 * time.Minute
	unknownTTL    = time.Minute
)

// WorkloadLinks are addresses in OpenObserve's own web app. An empty one means
// OpenObserve has no such stream, nothing in it to filter by, or nothing recent
// in it from this cluster.
type WorkloadLinks struct {
	Logs   string `json:"logs,omitempty"`
	Traces string `json:"traces,omitempty"`
}

// Links builds w's links from the fields OpenObserve's log and trace streams
// have now. It fails only when neither stream could be read.
func Links(ctx context.Context, cfg config.OpenObserveConfig, uid string, match config.OpenObserveMatch, w oo.LinkWorkload) (WorkloadLinks, error) {
	conn, err := Connection(cfg)
	if err != nil {
		return WorkloadLinks{}, err
	}
	t, err := conn.NewHTTPTransport(linkTimeout)
	if err != nil {
		return WorkloadLinks{}, err
	}
	cluster := oo.LinkCluster{UID: uid}
	if match.By != config.OpenObserveMatchByID {
		cluster.Label, cluster.Name = match.Label, match.Value
	}

	var links WorkloadLinks
	var logsErr, tracesErr error
	read := func(signal oo.LinkSignal, link *string, failed *error) {
		fields, err := oo.StreamFields(ctx, t, string(signal), oo.LinkStream)
		if err != nil {
			if !errors.Is(err, oo.ErrStreamNotFound) {
				*failed = err
			}
			return
		}
		built, ok := oo.WorkloadLink(conn.BaseURL, conn.Org, signal, fields, cluster, w)
		if ok && mayHaveData(ctx, t, presenceKey{conn.BaseURL, conn.Org, conn.User, signal, cluster}, fields) {
			*link = built
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() { read(oo.LinkLogs, &links.Logs, &logsErr) })
	wg.Go(func() { read(oo.LinkTraces, &links.Traces, &tracesErr) })
	wg.Wait()
	if logsErr != nil && tracesErr != nil {
		return WorkloadLinks{}, logsErr
	}
	return links, nil
}

type presenceKey struct {
	baseURL, org, user string
	signal             oo.LinkSignal
	cluster            oo.LinkCluster
}

type presenceEntry struct {
	show    bool
	expires time.Time
}

var presence = struct {
	mu      sync.Mutex
	entries map[presenceKey]presenceEntry
	flight  singleflight.Group
}{entries: map[presenceKey]presenceEntry{}}

func knownPresence(key presenceKey) (show, ok bool) {
	presence.mu.Lock()
	defer presence.mu.Unlock()
	e, ok := presence.entries[key]
	return e.show, ok && time.Now().Before(e.expires)
}

// mayHaveData reports whether a link is worth showing: false only when
// OpenObserve answered that the cluster sends nothing. The answer is kept per
// cluster, so opening workloads doesn't search again. A search that fails, as
// for an account that may read metrics but not logs, says nothing about the
// data, and the person opening the link signs in as themselves.
func mayHaveData(ctx context.Context, t *prom.HTTPTransport, key presenceKey, fields []string) bool {
	if show, ok := knownPresence(key); ok {
		return show
	}
	show, _, _ := presence.flight.Do(fmt.Sprintf("%q", key), func() (any, error) {
		if show, ok := knownPresence(key); ok {
			return show, nil
		}
		// Others may be waiting on this search, so it outlives its request.
		searchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), presenceTimeout)
		defer cancel()
		sends, err := oo.ClusterSends(searchCtx, t, key.signal, fields, key.cluster)
		ttl := notSendingTTL
		switch {
		case err != nil:
			log.Printf("[openobserve] Couldn't check whether this cluster sends %s: %s", key.signal, prom.RedactURLs(err.Error()))
			sends, ttl = true, unknownTTL
		case sends:
			ttl = sendingTTL
		}
		presence.mu.Lock()
		presence.entries[key] = presenceEntry{show: sends, expires: time.Now().Add(ttl)}
		presence.mu.Unlock()
		return sends, nil
	})
	return show.(bool)
}
