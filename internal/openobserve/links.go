package openobserve

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/config"
	oo "github.com/skyhook-io/radar/pkg/prom/openobserve"
)

const linkTimeout = 10 * time.Second

// WorkloadLinks are addresses in OpenObserve's own web app. An empty one means
// OpenObserve has no such stream, or nothing in it to filter by.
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
		*link, _ = oo.WorkloadLink(conn.BaseURL, conn.Org, signal, fields, cluster, w)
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
