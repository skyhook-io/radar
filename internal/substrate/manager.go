package substrate

import (
	"context"
	"log"
	"sync"
	"time"

	"go.ate.dev/substrate/api/ateapi/v1"
	"golang.org/x/sync/singleflight"

	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/portforward"
	model "github.com/skyhook-io/radar/pkg/substrate"
)

// Freshness is how long after its completion one snapshot serves requests
// without a refresh. MaxStale is how long after its completion the last good
// snapshot is still served, marked refreshing, while a refresh runs or after
// one failed; past it a failure is the answer.
const (
	Freshness = 5 * time.Second
	MaxStale  = 2 * time.Minute
)

// API tier states.
const (
	// TierConnected: the snapshot served was read; it may be stale while a
	// refresh runs or after one failed (APITier.Refreshing, LastError).
	TierConnected = "connected"
	// TierConnecting: the first read is running for the saved or managed connection.
	TierConnecting = "connecting"
	// TierNotConfigured: no identity is saved for this context.
	TierNotConfigured = "notConfigured"
	// TierDisabled: this Radar does not read Substrate's API for this
	// request: it has no sign-in (sharedRadar), or the operator disabled it
	// (apiDisabled).
	TierDisabled = "disabled"
	// TierFailed: the connection could not be established or no usable snapshot could be read.
	TierFailed = "failed"
)

// Identity is who Radar reads Substrate as.
type Identity struct {
	// Mode is shared, tokenFile, or sharedAsCaller: the shared identity,
	// minted with the requesting user's Kubernetes access.
	Mode string `json:"mode"`
	// Principal is who Substrate sees. Absent for tokenFile: Substrate does
	// not tell a client who its token authenticates as.
	Principal string `json:"principal,omitempty"`
}

// APITier is the state of Radar's connection to Substrate's API.
type APITier struct {
	// State is connected, connecting, notConfigured, disabled or failed.
	State string `json:"state"`
	// Reason says why, in a sentence; absent when connected.
	Reason string `json:"reason,omitempty"`
	// Code is set with notConfigured (notConfigured), disabled (sharedRadar,
	// apiDisabled) and failed (targetChanged, contextChanged, notInstalled,
	// tls, unreachable, unauthenticated, mintDenied, userTokenRequired,
	// invalidSettings, settingsFile or failed);
	// absent when connected or connecting.
	Code string `json:"code,omitempty"`
	// Identity and Endpoint describe the saved or managed connection, when known.
	Identity *Identity `json:"identity,omitempty"`
	Endpoint string    `json:"endpoint,omitempty"`
	// ReadStartedAt and ReadAt bound the read that produced the snapshot
	// served: its counts were observed over that interval. ReadAt is the
	// completion. Both absent when no read has completed.
	ReadStartedAt time.Time `json:"readStartedAt,omitzero"`
	ReadAt        time.Time `json:"readAt,omitzero"`
	// Refreshing: the snapshot served is older than Freshness and a newer
	// read is running, or the last one failed (LastError).
	Refreshing bool `json:"refreshing,omitempty"`
	// LastError is the newest read's failure while an older snapshot is
	// served; absent when the newest read succeeded.
	LastError *ReadError `json:"lastError,omitempty"`
}

// ReadError is a failed read.
type ReadError struct {
	Code    string    `json:"code"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
}

func identityOf(s Settings) *Identity {
	id := &Identity{Mode: s.Identity}
	if s.Identity == IdentityShared || s.Identity == IdentitySharedAsCaller {
		id.Principal = SharedPrincipal
	}
	return id
}

// Manager owns one admission's Substrate client, read caches and caller proofs.
type Manager struct {
	Store      *Store
	kube       Kube
	Now        func() time.Time
	CallerDial Settings

	lifetime  context.Context
	cancel    context.CancelFunc
	dialSlot  chan struct{}
	callerTok callerToken

	selectionMu          sync.Mutex
	mu                   sync.Mutex
	selection            *readSelection
	conn                 *conn
	callerTokenVersion   uint64
	good, failed         *cachedRead
	scoped               map[string]*scopedRead
	scopedActorsInFlight int
	scopedActorsCached   int
	scopedReaders        int
}

// A settings change ends reads using the previous credential and keeps new
// requests from joining its flights, even if the settings later change back.
type readSelection struct {
	key    string
	ctx    context.Context
	cancel context.CancelFunc
	flight singleflight.Group
}

type cachedRead struct {
	key  string
	at   time.Time
	snap *Snapshot
	err  *TierError
}

type scopedRead struct {
	at     time.Time
	result kindResult[model.Actor]
}

type readResult struct {
	snap *Snapshot
	err  *TierError
}

func NewManager(store *Store, kube Kube, callerDial Settings) *Manager {
	lifetime, cancel := context.WithCancel(context.Background())
	return &Manager{Store: store, kube: kube, Now: time.Now, CallerDial: callerDial,
		lifetime: lifetime, cancel: cancel, dialSlot: make(chan struct{}, 1), callerTok: callerToken{minting: make(chan struct{}, 1)}}
}

func (m *Manager) Closed() bool { return m == nil || m.lifetime.Err() != nil }

func (m *Manager) Close() error {
	if m == nil {
		return nil
	}
	m.cancel()
	m.mu.Lock()
	m.clearSelectionLocked()
	m.callerTok.mu.Lock()
	m.callerTok.clearLocked()
	m.callerTok.mu.Unlock()
	m.mu.Unlock()
	return nil
}

var errRetired = &TierError{Code: CodeContextChanged, Message: "The cluster connection or Substrate's settings changed during the read; try again."}

func (m *Manager) clearSelectionLocked() {
	if m.selection != nil {
		m.selection.cancel()
	}
	m.conn.close()
	m.selection, m.conn, m.good, m.failed, m.scoped = nil, nil, nil, nil, nil
	m.scopedActorsCached = 0
}

func (m *Manager) selectSettings(key string) *readSelection {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Closed() {
		return nil
	}
	if m.selection == nil || m.selection.key != key {
		m.clearSelectionLocked()
		ctx, cancel := context.WithCancel(m.lifetime)
		m.selection = &readSelection{key: key, ctx: ctx, cancel: cancel}
	}
	return m.selection
}

func (m *Manager) settings(ctx context.Context) (*Settings, *APITier, *readSelection) {
	if m == nil {
		return nil, &APITier{State: TierFailed, Code: CodeUnreachable, Reason: "Not connected to Kubernetes."}, nil
	}
	if m.Closed() {
		return nil, &APITier{State: TierFailed, Code: errRetired.Code, Reason: errRetired.Message}, nil
	}
	if c, ok := callerFrom(ctx); ok {
		s := m.callerSettings()
		tier := &APITier{Identity: identityOf(s), Endpoint: endpointLabel(s)}
		if err := m.ensureCallerToken(ctx, c); err != nil {
			tier.State, tier.Code, tier.Reason = TierFailed, err.Code, err.Message
			return nil, tier, nil
		}
		return &s, tier, m.selectSettings(connKey(s))
	}

	if err := m.kube.TargetError; err != nil {
		return nil, &APITier{State: TierFailed, Code: CodeUnreachable, Reason: "Not connected to Kubernetes: " + err.Error()}, nil
	}
	m.selectionMu.Lock()
	defer m.selectionMu.Unlock()
	saved, ok, revision, err := m.Store.GetRevision(m.kube.Binding)
	if err != nil || !ok || saved.Target != m.kube.Fingerprint {
		m.mu.Lock()
		m.clearSelectionLocked()
		m.mu.Unlock()
	}
	if err != nil {
		return nil, &APITier{State: TierFailed, Code: CodeSettingsFile, Reason: err.Error()}, nil
	}
	if !ok {
		return nil, &APITier{State: TierNotConfigured, Code: CodeNotConfigured, Reason: "Choose who Radar reads Substrate's API as."}, nil
	}
	tier := &APITier{Identity: identityOf(saved.Settings), Endpoint: endpointLabel(saved.Settings)}
	if saved.Target != m.kube.Fingerprint {
		tier.State, tier.Code = TierFailed, CodeTargetChanged
		tier.Reason = "This context now points at a different cluster than the one these settings were saved for. Save them again to use them here."
		return nil, tier, nil
	}
	return &saved.Settings, tier, m.selectSettings(revision)
}

func (m *Manager) client(ctx context.Context, s Settings, selection *readSelection) (*conn, error) {
	select {
	case m.dialSlot <- struct{}{}:
		defer func() { <-m.dialSlot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	m.mu.Lock()
	if selection.ctx.Err() != nil {
		m.mu.Unlock()
		return nil, errRetired
	}
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
	key := connKey(s)
	if m.conn != nil && m.conn.key == key && m.conn.alive() {
		c := m.conn
		m.mu.Unlock()
		return c, nil
	}
	m.conn.close()
	m.conn = nil
	m.mu.Unlock()

	var caller *callerSource
	if s.Identity == IdentitySharedAsCaller {
		caller = &callerSource{m: m}
	}
	c, err := dial(ctx, m.kube, s, caller)
	m.mu.Lock()
	defer m.mu.Unlock()
	if selection.ctx.Err() != nil {
		c.close()
		return nil, errRetired
	}
	if err != nil || ctx.Err() != nil {
		c.close()
		if err == nil {
			err = ctx.Err()
		}
		return nil, err
	}
	m.conn = c
	return c, nil
}

func (m *Manager) dropIf(c *conn) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.conn == c {
		m.conn.close()
		m.conn = nil
	}
}

// Snapshot returns the snapshot to serve. A read under Freshness old is
// served as it is. An older one, up to MaxStale, is served marked
// refreshing while a refresh runs in the background, and after that refresh
// fails, with its error. With nothing usable the caller waits for the read.
// Concurrent callers with the same settings share one read, and each
// gets that read's own result. The snapshot is nil unless the tier is
// connected.
func (m *Manager) Snapshot(ctx context.Context) (*Snapshot, APITier) {
	return m.snapshot(ctx, true, true)
}

// Peek is Snapshot that never waits: with nothing usable it starts the read
// and answers connecting. Status uses it, so it never waits on an actor walk.
func (m *Manager) Peek(ctx context.Context) (*Snapshot, APITier) {
	return m.snapshot(ctx, false, true)
}

// CachedSnapshot returns a usable snapshot if one already exists. Detail reads
// can enrich point lookups with it without scheduling a fleet walk.
func (m *Manager) CachedSnapshot(ctx context.Context) (*Snapshot, APITier) {
	return m.snapshot(ctx, false, false)
}

func (m *Manager) snapshot(ctx context.Context, wait, refresh bool) (*Snapshot, APITier) {
	s, tier, selection := m.settings(ctx)
	if s == nil {
		return nil, *tier
	}
	m.mu.Lock()
	if selection == nil || selection.ctx.Err() != nil {
		m.mu.Unlock()
		return nil, withRead(*tier, nil, errRetired)
	}
	now := m.Now()
	good, failed := m.good, m.failed
	m.mu.Unlock()

	if good != nil && now.Sub(good.at) < Freshness && failed == nil {
		return good.snap, withRead(*tier, good.snap, nil)
	}
	recentFailure := failed != nil && now.Sub(failed.at) < Freshness
	var result <-chan singleflight.Result
	if refresh {
		result = m.startRead(*s, selection, recentFailure)
	}
	if good != nil && now.Sub(good.at) < MaxStale {
		served := withRead(*tier, good.snap, nil)
		served.Refreshing = refresh
		if failed != nil {
			served.LastError = &ReadError{Code: failed.err.Code, Message: failed.err.Message, At: failed.at}
		}
		return good.snap, served
	}
	if !refresh {
		return nil, *tier
	}
	if recentFailure {
		return nil, withRead(*tier, nil, failed.err)
	}
	// A retry after a failure is not a first read: keep saying why the last
	// one failed while it runs, so a failing connection doesn't flicker
	// between failed and connecting.
	if failed != nil && !wait {
		served := withRead(*tier, nil, failed.err)
		served.Refreshing = true
		return nil, served
	}
	if !wait {
		tier.State, tier.Code, tier.Reason = TierConnecting, "", "Radar is reading Substrate's API for the first time."
		return nil, *tier
	}
	select {
	case <-selection.ctx.Done():
		return nil, withRead(*tier, nil, errRetired)
	case r := <-result:
		res := r.Val.(readResult)
		if selection.ctx.Err() != nil {
			return nil, withRead(*tier, nil, errRetired)
		}
		return res.snap, withRead(*tier, res.snap, res.err)
	case <-ctx.Done():
		return nil, APITier{State: TierFailed, Code: CodeUnreachable, Reason: "The request ended before Substrate's API answered.", Identity: tier.Identity, Endpoint: tier.Endpoint}
	}
}

func (m *Manager) startRead(s Settings, selection *readSelection, skip bool) <-chan singleflight.Result {
	if skip {
		return nil
	}
	return selection.flight.DoChan("snapshot", func() (any, error) {
		m.mu.Lock()
		tokenVersion := m.callerTokenVersion
		m.mu.Unlock()
		// The refresh serves other callers even if the initiating request ends.
		readCtx, cancel := context.WithTimeout(selection.ctx, readTimeout+5*time.Second)
		defer cancel()
		snap, tierErr := m.read(readCtx, s, selection)
		m.mu.Lock()
		defer m.mu.Unlock()
		if selection.ctx.Err() != nil {
			return readResult{err: errRetired}, nil
		}
		entry := &cachedRead{key: connKey(s), at: m.Now(), snap: snap, err: tierErr}
		if tierErr != nil {
			// A read already in flight can fail after a replacement was installed.
			if s.Identity != IdentitySharedAsCaller || tierErr.Code != CodeUnauthenticated || tokenVersion == m.callerTokenVersion {
				m.failed = entry
			}
		} else {
			m.good, m.failed = entry, nil
		}
		return readResult{snap: snap, err: tierErr}, nil
	})
}

func withRead(tier APITier, snap *Snapshot, err *TierError) APITier {
	if err != nil {
		tier.State, tier.Code, tier.Reason = TierFailed, err.Code, err.Message
		return tier
	}
	tier.State = TierConnected
	if snap != nil {
		tier.ReadStartedAt, tier.ReadAt = snap.ReadStartedAt, snap.ReadAt
	}
	return tier
}

func (m *Manager) read(ctx context.Context, s Settings, selection *readSelection) (*Snapshot, *TierError) {
	c, err := m.client(ctx, s, selection)
	if err != nil {
		code, msg := classify(err, nil)
		return nil, &TierError{Code: code, Message: msg}
	}
	snap, tierErr := readSnapshot(ctx, c, m.Now(), s.Atespaces)
	if selection.ctx.Err() != nil {
		return nil, errRetired
	}
	if snap != nil {
		snap.ReadAt = m.Now()
		model.MarkKagentSessions(snap.Actors, m.kube.servesKagent())
	}
	if tierErr != nil {
		if !tierErr.keepConn {
			m.dropIf(c)
		}
		log.Printf("[substrate] Read failed (%s)", tierErr.Code)
	}
	return snap, tierErr
}

// MaxScopedReads bounds the per-atespace actor reads kept.
const MaxScopedReads = 16

// AtespaceActors reads one atespace's actors directly, for a query the shared
// snapshot cannot answer in full. A read under Freshness old is reused.
func (m *Manager) AtespaceActors(ctx context.Context, atespace string) ([]model.Actor, Coverage, *APITier) {
	s, tier, selection := m.settings(ctx)
	if s == nil {
		return nil, Coverage{}, tier
	}
	m.mu.Lock()
	if selection == nil || selection.ctx.Err() != nil {
		m.mu.Unlock()
		retired := withRead(*tier, nil, errRetired)
		return nil, Coverage{}, &retired
	}
	if e := m.scoped[atespace]; e != nil && m.Now().Sub(e.at) < Freshness {
		m.mu.Unlock()
		return e.result.items, e.result.coverage, nil
	}
	m.mu.Unlock()
	ch := selection.flight.DoChan("atespace\x00"+atespace, func() (any, error) {
		m.mu.Lock()
		if selection.ctx.Err() != nil {
			m.mu.Unlock()
			return kindResult[model.Actor]{tierErr: errRetired}, nil
		}
		if e := m.scoped[atespace]; e != nil && m.Now().Sub(e.at) < Freshness {
			m.mu.Unlock()
			return e.result, nil
		}
		for key, entry := range m.scoped {
			if m.Now().Sub(entry.at) >= Freshness {
				delete(m.scoped, key)
				m.scopedActorsCached -= len(entry.result.items)
			}
		}
		if m.scopedReaders >= MaxScopedReads || m.scopedActorsInFlight+m.scopedActorsCached >= MaxActors {
			m.mu.Unlock()
			return kindResult[model.Actor]{coverage: Coverage{State: CoveragePartial, Code: CodeCapExceeded,
				Message:         "Radar's shared atespace read budget is in use. Try again after those reads expire.",
				UnreadAtespaces: []string{atespace}}}, nil
		}
		// Bound the temporary page buffers as well as the retained actors.
		m.scopedReaders++
		m.mu.Unlock()
		held := 0
		defer func() {
			m.mu.Lock()
			m.scopedReaders--
			m.scopedActorsInFlight -= held
			m.mu.Unlock()
		}()
		reserve := func() bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			if selection.ctx.Err() != nil || m.scopedActorsInFlight+m.scopedActorsCached >= MaxActors {
				return false
			}
			m.scopedActorsInFlight++
			held++
			return true
		}
		readCtx, cancel := context.WithTimeout(selection.ctx, readTimeout+5*time.Second)
		defer cancel()
		c, err := m.client(readCtx, *s, selection)
		if err != nil {
			code, msg := classify(err, nil)
			return kindResult[model.Actor]{tierErr: &TierError{Code: code, Message: msg}}, nil
		}
		r := readAtespaceActors(readCtx, c, atespace, reserve)
		model.MarkKagentSessions(r.items, m.kube.servesKagent())
		if selection.ctx.Err() != nil {
			return kindResult[model.Actor]{tierErr: errRetired}, nil
		}
		if r.tierErr != nil {
			m.dropIf(c)
			return r, nil
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if selection.ctx.Err() != nil {
			return kindResult[model.Actor]{tierErr: errRetired}, nil
		}
		if r.coverage.Code == CodeCapExceeded && len(r.items) == 0 {
			return r, nil
		}
		m.scopedActorsInFlight -= held
		held = 0
		if m.scoped == nil {
			m.scoped = map[string]*scopedRead{}
		}
		if len(m.scoped) >= MaxScopedReads {
			var oldest string
			for k, e := range m.scoped {
				if oldest == "" || e.at.Before(m.scoped[oldest].at) {
					oldest = k
				}
			}
			m.scopedActorsCached -= len(m.scoped[oldest].result.items)
			delete(m.scoped, oldest)
		}
		m.scoped[atespace] = &scopedRead{at: m.Now(), result: r}
		m.scopedActorsCached += len(r.items)
		return r, nil
	})
	select {
	case <-selection.ctx.Done():
		retired := withRead(*tier, nil, errRetired)
		return nil, Coverage{}, &retired
	case res := <-ch:
		r := res.Val.(kindResult[model.Actor])
		if selection.ctx.Err() != nil {
			r.tierErr = errRetired
		}
		if r.tierErr != nil {
			tier.State, tier.Code, tier.Reason = TierFailed, r.tierErr.Code, r.tierErr.Message
			return nil, Coverage{}, tier
		}
		return r.items, r.coverage, nil
	case <-ctx.Done():
		tier.State, tier.Code, tier.Reason = TierFailed, CodeUnreachable, "The request ended before Substrate's API answered."
		return nil, Coverage{}, tier
	}
}

// Call runs one RPC on the current client, for reads outside the snapshot
// (an actor's detail). It returns the tier when the call could not be made,
// and maps a failed RPC to a code and a scrubbed message.
func (m *Manager) Call(ctx context.Context, fn func(ctx context.Context, client ateapi.ControlClient) error) (*APITier, string, string) {
	s, tier, selection := m.settings(ctx)
	if s == nil {
		return tier, "", ""
	}
	if selection == nil {
		retired := withRead(*tier, nil, errRetired)
		return &retired, "", ""
	}
	ctx, release := portforward.WithLifetime(ctx, selection.ctx)
	defer release()
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	c, err := m.client(ctx, *s, selection)
	if selection.ctx.Err() != nil {
		retired := withRead(*tier, nil, errRetired)
		return &retired, "", ""
	}
	if err != nil {
		code, msg := classify(err, nil)
		tier.State, tier.Code, tier.Reason = TierFailed, code, msg
		return tier, "", ""
	}
	err = fn(ctx, c.client)
	if selection.ctx.Err() != nil {
		retired := withRead(*tier, nil, errRetired)
		return &retired, "", ""
	}
	if err != nil {
		code, msg := classify(err, c.creds)
		if connectionLevel(code) || c.creds.credentialFailed(err) {
			m.dropIf(c)
			tier.State, tier.Code, tier.Reason = TierFailed, code, msg
			return tier, "", ""
		}
		return nil, code, msg
	}
	return nil, "", ""
}

// ProbeTimeout bounds the check a save makes before it persists.
const ProbeTimeout = 10 * time.Second

// Probe makes one cheap read on an independent client and tunnel.
// PermissionDenied confirms Substrate authenticated the identity.
func (m *Manager) Probe(ctx context.Context, s Settings) *TierError {
	if m.Closed() {
		return errRetired
	}
	ctx, release := portforward.WithLifetime(ctx, m.lifetime)
	defer release()
	ctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	c, err := dial(ctx, m.kube, s, nil)
	defer c.close()
	if err != nil {
		if m.Closed() {
			return errRetired
		}
		code, msg := classify(err, nil)
		return &TierError{Code: code, Message: msg}
	}
	_, err = c.client.ListAtespaces(ctx, &ateapi.ListAtespacesRequest{Options: &ateapi.ListOptions{PageSize: 1}})
	if m.Closed() {
		return errRetired
	}
	if err == nil {
		return nil
	}
	code, msg := classify(err, c.creds)
	if code == CodeDenied {
		return nil
	}
	return &TierError{Code: code, Message: msg}
}

// Target is the context a connection grant is saved for: the binding and
// fingerprint of k8s.ProfileTarget, captured by the caller under the
// cluster-configuration guard after checking it is the target the user
// reviewed.
type Target struct {
	Binding     string
	Context     string
	Fingerprint string
	Identity    config.TargetIdentity
}

// SaveRevision saves (nil removes) the target's settings. The caller holds
// the cluster-configuration guard and verifies the reviewed target.
func (m *Manager) SaveRevision(ctx context.Context, target Target, revision string, s *Settings) error {
	var saved *Saved
	if s != nil {
		if err := s.Validate(); err != nil {
			return &TierError{Code: CodeInvalidSettings, Message: err.Error()}
		}
		saved = &Saved{Context: target.Context, Target: target.Fingerprint, Identity: target.Identity, Settings: *s}
	}
	m.selectionMu.Lock()
	defer m.selectionMu.Unlock()
	next, err := m.Store.Update(ctx, revision, target.Binding, saved)
	if err != nil {
		return err
	}
	if next != revision {
		m.selectSettings(next)
	}
	return nil
}

func (k Kube) servesKagent() bool { return k.KagentServed != nil && k.KagentServed() }
