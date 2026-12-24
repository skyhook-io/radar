package architecture

import (
	"context"
	"sync"
	"time"
)

type archMemoEntry[T any] struct {
	value     T
	etag      string
	jsonBytes []byte
	expiresAt time.Time
}

type archInflightCall[T any] struct {
	done      chan struct{}
	value     T
	etag      string
	jsonBytes []byte
}

// archMemoCache deduplicates concurrent builds (singleflight) and memoizes
// results for a short TTL with soonest-expiry eviction so concurrent tabs or
// polls never repeat CRD lists, flow queries, or JSON encoding.
type archMemoCache[T any] struct {
	mu       sync.Mutex
	ttl      time.Duration
	maxItems int
	data     map[string]archMemoEntry[T]
	inflight map[string]*archInflightCall[T]
}

func newArchMemoCache[T any](ttl time.Duration, maxItems int) *archMemoCache[T] {
	return &archMemoCache[T]{
		ttl:      ttl,
		maxItems: maxItems,
		data:     make(map[string]archMemoEntry[T]),
		inflight: make(map[string]*archInflightCall[T]),
	}
}

func (c *archMemoCache[T]) getOrBuild(
	ctx context.Context,
	key string,
	shouldCache func(T) bool,
	buildFn func(buildCtx context.Context) (T, string, []byte),
) (T, string, []byte, error) {
	now := time.Now()
	c.mu.Lock()
	if ent, ok := c.data[key]; ok && now.Before(ent.expiresAt) {
		c.mu.Unlock()
		return ent.value, ent.etag, ent.jsonBytes, nil
	}
	if inflight, waiting := c.inflight[key]; waiting {
		c.mu.Unlock()
		select {
		case <-inflight.done:
			return inflight.value, inflight.etag, inflight.jsonBytes, nil
		case <-ctx.Done():
			var zero T
			return zero, "", nil, ctx.Err()
		}
	}
	call := &archInflightCall[T]{done: make(chan struct{})}
	c.inflight[key] = call
	c.mu.Unlock()

	// Detach shared singleflight builds from the leader's request cancellation so a
	// disconnected first caller cannot poison waiters.
	buildCtx, buildCancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer buildCancel()

	var (
		builtVal  T
		builtETag string
		builtJSON []byte
	)
	defer func() {
		call.value = builtVal
		call.etag = builtETag
		call.jsonBytes = builtJSON
		c.mu.Lock()
		delete(c.inflight, key)
		if shouldCache == nil || shouldCache(builtVal) {
			if len(c.data) >= c.maxItems {
				t := time.Now()
				for k, v := range c.data {
					if t.After(v.expiresAt) {
						delete(c.data, k)
					}
				}
				// Evict the soonest-expiring entry instead of wiping the entire cache.
				if len(c.data) >= c.maxItems {
					var oldestKey string
					var oldestExp time.Time
					for k, v := range c.data {
						if oldestKey == "" || v.expiresAt.Before(oldestExp) {
							oldestKey = k
							oldestExp = v.expiresAt
						}
					}
					if oldestKey != "" {
						delete(c.data, oldestKey)
					}
				}
			}
			c.data[key] = archMemoEntry[T]{
				value:     builtVal,
				etag:      builtETag,
				jsonBytes: builtJSON,
				expiresAt: time.Now().Add(c.ttl),
			}
		}
		c.mu.Unlock()
		close(call.done)
	}()

	builtVal, builtETag, builtJSON = buildFn(buildCtx)
	return builtVal, builtETag, builtJSON, nil
}
