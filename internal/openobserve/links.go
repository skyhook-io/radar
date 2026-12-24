package openobserve

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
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

	// How long an answer serves a link it shows, one it hides, and one it
	// couldn't decide. A yes lasts longer, so a collector that stops doesn't
	// soon hide the logs from before it did.
	showTTL    = time.Hour
	hideTTL    = 10 * time.Minute
	unknownTTL = time.Minute
)

// WorkloadLinks are addresses in OpenObserve's own web app. An empty one means
// OpenObserve has no such stream, nothing in it to filter by, no recent logs
// from this cluster, or no recent traces from this workload.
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
		if ok && mayHaveData(ctx, t, presenceKey{conn.BaseURL, conn.Org, conn.User, signal, cluster}, fields, w) {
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

// presenceEntry is what one search of one cluster found.
type presenceEntry struct {
	at      time.Time
	failed  bool
	logs    bool
	tracing oo.TracingWorkloads
}

// show reports whether to link w, and whether the entry is recent enough to say.
func (e presenceEntry) show(signal oo.LinkSignal, w oo.LinkWorkload) (show, fresh bool) {
	show, ttl := e.logs, hideTTL
	if signal == oo.LinkTraces {
		show = e.tracing.Include(w)
	}
	switch {
	case e.failed:
		show, ttl = true, unknownTTL
	case show:
		ttl = showTTL
	}
	return show, time.Since(e.at) < ttl
}

var presence = struct {
	mu      sync.Mutex
	entries map[presenceKey]presenceEntry
	flight  singleflight.Group
}{entries: map[presenceKey]presenceEntry{}}

func knownPresence(key presenceKey) presenceEntry {
	presence.mu.Lock()
	defer presence.mu.Unlock()
	return presence.entries[key]
}

// mayHaveData reports whether w's link is worth showing: false only when
// OpenObserve answered that the cluster sends no logs, or w no traces. One
// search answers for the whole cluster and is kept, so opening workloads
// doesn't search again. A search that fails, as for an account that may read
// metrics but not logs, says nothing about the data, and the person opening the
// link signs in as themselves.
func mayHaveData(ctx context.Context, t *prom.HTTPTransport, key presenceKey, fields []string, w oo.LinkWorkload) bool {
	if show, fresh := knownPresence(key).show(key.signal, w); fresh {
		return show
	}
	found, _, _ := presence.flight.Do(fmt.Sprintf("%q", key), func() (any, error) {
		e := knownPresence(key)
		if _, fresh := e.show(key.signal, w); fresh {
			return e, nil
		}
		// Others may be waiting on this search, so it outlives its request.
		searchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), presenceTimeout)
		defer cancel()
		e = presenceEntry{}
		var err error
		if key.signal == oo.LinkTraces {
			e.tracing, err = oo.ListTracingWorkloads(searchCtx, t, fields, key.cluster)
		} else {
			e.logs, err = oo.ClusterSendsLogs(searchCtx, t, fields, key.cluster)
		}
		if err != nil {
			e.failed = true
			log.Printf("[openobserve] Couldn't check whether this cluster sends %s: %s", key.signal, prom.RedactURLs(err.Error()))
		}
		e.at = time.Now()
		presence.mu.Lock()
		maps.DeleteFunc(presence.entries, func(_ presenceKey, old presenceEntry) bool { return time.Since(old.at) >= showTTL })
		presence.entries[key] = e
		presence.mu.Unlock()
		return e, nil
	})
	show, _ := found.(presenceEntry).show(key.signal, w)
	return show
}
