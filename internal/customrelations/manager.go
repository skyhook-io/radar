// Package customrelations holds the user-declared relationship rules in
// effect: a local file read at startup and the rules Radar Hub sends, merged by
// rule name with the local file winning. The compiled rules are published to
// pkg/relations, which every relationship answer and the topology read.
package customrelations

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/relations/custom"
)

// Origins name where a rule came from, in precedence order.
const (
	OriginFile = "file"
	OriginHub  = "hub"
)

// Status is what GET /api/custom-relations/status reports.
type Status struct {
	File      *SourceStatus     `json:"file,omitempty"`
	Hub       *SourceStatus     `json:"hub,omitempty"`
	Effective EffectiveStatus   `json:"effective"`
	Rules     []custom.RuleInfo `json:"rules"`
	Shadowed  []custom.Shadowed `json:"shadowedRules,omitempty"`
}

// SourceStatus is one layer: the last document it delivered and whether that
// document was usable. A rejected document leaves the layer's previous rules
// in effect.
type SourceStatus struct {
	Path      string              `json:"path,omitempty"`
	Revision  string              `json:"revision,omitempty"`
	RuleCount int                 `json:"ruleCount"`
	UpdatedAt time.Time           `json:"updatedAt"`
	Error     string              `json:"error,omitempty"`
	Problems  []custom.FieldError `json:"problems,omitempty"`
}

// EffectiveStatus is the merged set in effect.
type EffectiveStatus struct {
	Revision  string              `json:"revision"`
	RuleCount int                 `json:"ruleCount"`
	Error     string              `json:"error,omitempty"`
	Problems  []custom.FieldError `json:"problems,omitempty"`
}

type layer struct {
	status SourceStatus
	rules  []custom.Rule
	set    bool
}

// Manager holds both layers and the merged set in effect.
type Manager struct {
	mu        sync.Mutex
	file, hub layer
	current   *custom.RuleSet
	mergeErr  error
	listeners []func()
}

// Default is the process's manager.
var Default = &Manager{}

// OnChange registers fn to run after the rules in effect change. It runs on
// the goroutine that changed them and must not block.
func (m *Manager) OnChange(fn func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listeners = append(m.listeners, fn)
}

// LoadFile reads the local rules file. An invalid file is an error, so a
// startup with a broken file fails instead of running without its rules.
func (m *Manager) LoadFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read relations file: %w", err)
	}
	doc, err := custom.Parse(raw)
	if err != nil {
		return fmt.Errorf("relations file %s: %w", path, err)
	}
	m.mu.Lock()
	m.file = layer{set: true, rules: doc.Rules, status: SourceStatus{Path: path, Revision: revisionOf(raw), RuleCount: len(doc.Rules), UpdatedAt: time.Now()}}
	changed := m.applyLocked()
	mergeErr := m.mergeErr
	m.mu.Unlock()
	if mergeErr != nil {
		return fmt.Errorf("relations file %s: %w", path, mergeErr)
	}
	m.notify(changed)
	return nil
}

func revisionOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SetHub applies the document Radar Hub sent. An empty document clears the
// Hub's rules. An invalid one is reported in Status and leaves the previous
// Hub rules in effect.
func (m *Manager) SetHub(revision, yaml string) error {
	doc, err := custom.Parse([]byte(yaml))
	m.mu.Lock()
	if err != nil {
		m.hub.status.Revision = revision
		m.hub.status.UpdatedAt = time.Now()
		setError(&m.hub.status, err)
		m.mu.Unlock()
		log.Printf("[custom-relations] Hub rules revision %s rejected; keeping the previous rules: %v", revision, err)
		return err
	}
	previous := m.hub
	m.hub = layer{set: true, rules: doc.Rules, status: SourceStatus{Revision: revision, RuleCount: len(doc.Rules), UpdatedAt: time.Now()}}
	changed := m.applyLocked()
	mergeErr := m.mergeErr
	if mergeErr != nil {
		// Keep the rules still in effect, reporting the rejected revision.
		rejected := m.hub.status
		m.hub = previous
		m.hub.status.Revision, m.hub.status.UpdatedAt = rejected.Revision, rejected.UpdatedAt
		setError(&m.hub.status, mergeErr)
	}
	m.mu.Unlock()
	m.notify(changed)
	return mergeErr
}

// applyLocked merges both layers. A merged set over a limit keeps the
// previous set in effect, so a Hub change can't drop a working local file.
func (m *Manager) applyLocked() bool {
	var layers []custom.Layer
	if m.file.set {
		layers = append(layers, custom.Layer{Origin: OriginFile, Rules: m.file.rules})
	}
	if m.hub.set {
		layers = append(layers, custom.Layer{Origin: OriginHub, Rules: m.hub.rules})
	}
	set, err := custom.Build(layers)
	m.mergeErr = err
	if err != nil {
		log.Printf("[custom-relations] merged rules rejected; keeping the previous rules: %v", err)
		return false
	}
	if m.current != nil && m.current.Revision == set.Revision {
		return false
	}
	m.current = set
	relations.SetCustomFamilies(set.Families())
	log.Printf("[custom-relations] %d rule(s) in effect (revision %.12s)", len(set.Rules()), set.Revision)
	return true
}

func (m *Manager) notify(changed bool) {
	if !changed {
		return
	}
	m.mu.Lock()
	listeners := append([]func(){}, m.listeners...)
	m.mu.Unlock()
	for _, fn := range listeners {
		fn()
	}
}

// HubRevision is the revision of the last Hub document applied or rejected,
// sent back to Hub so an unchanged document isn't sent again.
func (m *Manager) HubRevision() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hub.status.Revision
}

// Status reports both layers and the merged set.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := Status{Rules: m.current.Rules(), Shadowed: m.current.Shadowed()}
	if out.Rules == nil {
		out.Rules = []custom.RuleInfo{}
	}
	if m.file.set || m.file.status.Error != "" {
		s := m.file.status
		out.File = &s
	}
	if m.hub.set || m.hub.status.Error != "" {
		s := m.hub.status
		out.Hub = &s
	}
	if m.current != nil {
		out.Effective = EffectiveStatus{Revision: m.current.Revision, RuleCount: len(out.Rules)}
	}
	if m.mergeErr != nil {
		var problems custom.Errors
		out.Effective.Error = "the merged rules were rejected; the previous rules stay in effect"
		if errors.As(m.mergeErr, &problems) {
			out.Effective.Problems = problems
		}
	}
	return out
}

func setError(s *SourceStatus, err error) {
	var problems custom.Errors
	if errors.As(err, &problems) {
		s.Error = "the document was rejected; the previous rules stay in effect"
		s.Problems = problems
		return
	}
	s.Error = err.Error()
}
