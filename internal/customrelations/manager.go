// Package customrelations holds the user-declared relationship rules in
// effect: the rule files in a local folder (~/.radar/relations), kept current
// while Radar runs, and the rules Radar Hub sends, merged by rule name with
// local rules winning. The compiled rules are published to pkg/relations,
// which every relationship answer and the topology read.
package customrelations

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/relations/custom"
)

// Origins name where a rule came from, in precedence order. A local rule's
// origin is OriginFile followed by its file's name, as in "file:apps.yaml".
const (
	OriginFile = "file"
	OriginHub  = "hub"
)

// Status is what GET /api/custom-relations/status reports.
type Status struct {
	Local     *SourceStatus     `json:"local,omitempty"`
	Hub       *SourceStatus     `json:"hub,omitempty"`
	Effective EffectiveStatus   `json:"effective"`
	Rules     []custom.RuleInfo `json:"rules"`
	Shadowed  []custom.Shadowed `json:"shadowedRules,omitempty"`
}

// SourceStatus is one layer: the last document it delivered and whether that
// document was usable. A rejected document leaves the layer's previous rules
// in effect.
type SourceStatus struct {
	// Path is the local folder Radar reads rule files from.
	Path      string              `json:"path,omitempty"`
	Revision  string              `json:"revision,omitempty"`
	RuleCount int                 `json:"ruleCount"`
	UpdatedAt time.Time           `json:"updatedAt"`
	Error     string              `json:"error,omitempty"`
	Problems  []custom.FieldError `json:"problems,omitempty"`
	Files     []FileStatus        `json:"files,omitempty"`
}

// FileStatus is one local rule file. A file Radar can't use is reported here
// and its last usable version, if any, stays in effect.
type FileStatus struct {
	Name      string              `json:"name"`
	RuleCount int                 `json:"ruleCount"`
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

// localFile is the last usable version of one local rule file.
type localFile struct {
	name  string
	rules []custom.Rule
}

// Manager holds the local files, the Hub layer and the merged set in effect.
type Manager struct {
	mu          sync.Mutex
	files       []localFile
	local       SourceStatus
	localSet    bool
	localDigest string
	hub         layer
	current     *custom.RuleSet
	mergeErr    error
	listeners   []func()
	// hubPending is Hub's latest document when it was valid on its own but
	// rejected together with the local rules. Each change to the local files
	// tries it again, so it applies as soon as they make room, without
	// asking Hub, which would answer that nothing changed.
	hubPending *layer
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

// ruleFile is one file read from the local folder.
type ruleFile struct {
	name string
	raw  []byte
	err  error
}

// readDir reads the rule files in dir: regular files (or links to them)
// ending in .yaml, .yml or .json, not hidden, in name order. A missing
// folder has no files; a folder Radar can't read is an error, so a passing
// permission or I/O problem doesn't read as every file being removed.
func readDir(dir string) ([]ruleFile, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []ruleFile
	for _, e := range entries {
		name := e.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if strings.HasPrefix(name, ".") || (ext != ".yaml" && ext != ".yml" && ext != ".json") {
			continue
		}
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err == nil && !info.Mode().IsRegular() {
			continue
		}
		var raw []byte
		switch {
		case err != nil:
		case info.Size() > custom.MaxDocumentBytes:
			// Not read: a large file dropped here by mistake would otherwise
			// be read and hashed on every poll.
			err = fmt.Errorf("is %d bytes; the limit is %d", info.Size(), custom.MaxDocumentBytes)
		default:
			raw, err = os.ReadFile(path)
		}
		// A file that can't be read (a broken link, no permission) is reported
		// and keeps its last usable version, like a file with bad content.
		out = append(out, ruleFile{name: name, raw: raw, err: err})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

func digestOf(files []ruleFile) string {
	h := sha256.New()
	for _, f := range files {
		h.Write([]byte(f.name))
		h.Write([]byte{0})
		h.Write(f.raw)
		if f.err != nil {
			h.Write([]byte(f.err.Error()))
		}
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// LoadDir reads the rule files in dir and applies them. Each file is checked
// on its own: one Radar can't use is reported in Status and keeps its last
// usable version in effect, so a typo never takes down the other files'
// rules or stops Radar. Unchanged files are not re-applied.
func (m *Manager) LoadDir(dir string) {
	files, err := readDir(dir)
	if err != nil {
		m.mu.Lock()
		if m.local.Error == "" || m.local.Path != displayPath(dir) {
			log.Printf("[custom-relations] can't read %s; keeping the rules in effect: %v", dir, err)
		}
		m.local.Path, m.localSet, m.localDigest = displayPath(dir), true, ""
		m.local.Error = "the folder couldn't be read; the rules in effect stay: " + describeFSError(err)
		m.local.Problems = nil
		m.mu.Unlock()
		return
	}
	digest := digestOf(files)
	m.mu.Lock()
	if m.localSet && m.local.Path == displayPath(dir) && m.localDigest == digest {
		m.mu.Unlock()
		return
	}
	previous := map[string]localFile{}
	for _, f := range m.files {
		previous[f.name] = f
	}
	var usable []localFile
	status := SourceStatus{Path: displayPath(dir), Revision: digest, UpdatedAt: time.Now()}
	for _, f := range files {
		fs := FileStatus{Name: f.name}
		var err error
		var doc custom.Document
		if f.err != nil {
			err = f.err
		} else if doc, err = custom.Parse(f.raw); err == nil {
			// Compile on its own, so a bad path is reported against this file.
			_, err = custom.Build([]custom.Layer{{Origin: OriginFile, Rules: doc.Rules}})
		}
		if err != nil {
			setFileError(&fs, err)
			if prev, ok := previous[f.name]; ok {
				usable = append(usable, prev)
				fs.RuleCount = len(prev.rules)
				fs.Error += "; its previous version stays in effect"
			}
			log.Printf("[custom-relations] %s: %v", filepath.Join(dir, f.name), err)
		} else {
			usable = append(usable, localFile{name: f.name, rules: doc.Rules})
			fs.RuleCount = len(doc.Rules)
		}
		status.RuleCount += fs.RuleCount
		status.Files = append(status.Files, fs)
	}
	prevFiles, prevStatus := m.files, m.local
	m.files, m.local, m.localSet, m.localDigest = usable, status, true, digest
	var changed bool
	adopted := false
	if m.hubPending != nil {
		// Try these files with Hub's rejected document first.
		prevHub := m.hub
		m.hub = *m.hubPending
		if changed = m.applyLocked(); m.mergeErr == nil {
			m.hubPending, adopted = nil, true
		} else {
			m.hub = prevHub
		}
	}
	if !adopted {
		changed = m.applyLocked()
	}
	if m.mergeErr != nil {
		// Together with Hub's rules the files exceed a limit: keep the rules
		// in effect and report the problem.
		m.files = prevFiles
		m.local.RuleCount = prevStatus.RuleCount
		setError(&m.local, m.mergeErr)
	}
	m.mu.Unlock()
	m.notify(changed)
}

// WatchDir loads dir now and again whenever a rule file in it is added,
// changed or removed, checking every interval until stop is closed.
func (m *Manager) WatchDir(dir string, interval time.Duration, stop <-chan struct{}) {
	m.LoadDir(dir)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				m.LoadDir(dir)
			}
		}
	}()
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
		// A newer document supersedes any held one, usable or not, and so
		// does its merge error: recompute what is in effect.
		if m.hubPending != nil {
			m.hubPending = nil
			m.applyLocked()
		}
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
	m.hubPending = nil
	if m.local.Error != "" {
		// Local files rejected alongside the previous Hub rules may fit with
		// these: the next read of the folder tries them again.
		m.localDigest = ""
	}
	if mergeErr != nil {
		// Keep the rules still in effect, reporting the rejected revision,
		// and hold the document for the next change to the local files.
		rejected := m.hub
		m.hubPending = &rejected
		m.hub = previous
		m.hub.status.Revision, m.hub.status.UpdatedAt = rejected.status.Revision, rejected.status.UpdatedAt
		setError(&m.hub.status, mergeErr)
	}
	m.mu.Unlock()
	m.notify(changed)
	return mergeErr
}

// applyLocked merges the local files, in name order, and Hub's rules. A
// merged set over a limit keeps the previous set in effect, so a Hub change
// can't drop working local rules. Two local files defining the same rule
// name are not an error: the file first by name wins, and Status lists the
// other as shadowed.
func (m *Manager) applyLocked() bool {
	var layers []custom.Layer
	for _, f := range m.files {
		layers = append(layers, custom.Layer{Origin: OriginFile + ":" + f.name, Rules: f.rules})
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
	if m.localSet {
		s := m.local
		out.Local = &s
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

func setFileError(s *FileStatus, err error) {
	var problems custom.Errors
	if errors.As(err, &problems) {
		s.Error = "the file was rejected"
		s.Problems = problems
		return
	}
	s.Error = describeFSError(err)
}

// The status endpoint can be read by others than the person running Radar,
// so it names the folder from the home directory and file errors without
// their absolute path. The log keeps the full path.
func displayPath(dir string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, dir); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(filepath.Join("~", rel))
		}
	}
	return filepath.Base(dir)
}

func describeFSError(err error) string {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Op + ": " + pathErr.Err.Error()
	}
	return err.Error()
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
