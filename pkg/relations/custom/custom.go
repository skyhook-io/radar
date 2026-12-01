// Package custom compiles user-declared relationship rules ("this field of
// this kind names that object") into relation families, so every surface that
// answers relationships reads them the same way it reads Radar's built-in
// families.
//
// A rules document is versioned YAML or JSON. Where it comes from (a local
// file, Helm values, Radar Hub) is the host's concern; this package only
// parses, validates, merges and compiles. A rule's answer depends only on the
// rule and the object: nothing here asks the cluster which group a kind is
// in, so a compiled rule never changes meaning when discovery does.
package custom

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"k8s.io/client-go/util/jsonpath"
	"sigs.k8s.io/yaml"

	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	// Version is the only document version this package reads.
	Version = 1
	// MaxDocumentBytes bounds one document before it is parsed.
	MaxDocumentBytes = 256 << 10
	// MaxRules bounds the rules in one document and in a merged set.
	MaxRules = 100
	// MaxWideRules bounds rules whose reverse search reads every namespace:
	// cross-namespace rules and rules naming a cluster-scoped target.
	MaxWideRules = 20
	// MaxTargetsPerObject bounds what one rule reads from one object.
	MaxTargetsPerObject = 100
	maxLabelLen         = 40
	// FamilyPrefix starts every compiled family's name, so a rule can never
	// share a name with a built-in family.
	FamilyPrefix = "custom:"
)

// Edge types a rule may declare. protects is not one: Radar reads every
// protects edge as network-policy coverage.
const (
	EdgeUses       = "uses"
	EdgeConfigures = "configures"
	EdgeManages    = "manages"
	EdgeExposes    = "exposes"
	EdgeRoutesTo   = "routes-to"
)

// Reference formats for a string value.
const (
	FormatName          = "name"
	FormatNamespaceName = "namespace/name"
)

// Target scopes.
const (
	ScopeNamespaced = "namespaced"
	ScopeCluster    = "cluster"
)

// Document is one rules file.
type Document struct {
	Version int    `json:"version"`
	Rules   []Rule `json:"rules"`
}

// Rule says that a field of every object of Source kind names other objects.
type Rule struct {
	// Name identifies the rule; it is unique within a merged set, and a layer
	// that defines the same name replaces the rule from a lower layer.
	Name   string    `json:"name"`
	Source GroupKind `json:"source"`
	// Edge is how the link is drawn and which relationship fields it fills.
	// Empty means uses.
	Edge  string `json:"edge,omitempty"`
	Label string `json:"label,omitempty"`
	Ref   *Ref   `json:"ref"`
}

// GroupKind is an API group and kind. The core group is "".
type GroupKind struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
}

func (g GroupKind) resourceID() resourceid.GroupKind {
	return resourceid.GroupKind{Group: g.Group, Kind: g.Kind}
}

// Ref is where a source object names its targets.
type Ref struct {
	// Path is a client-go JSONPath without braces, such as .spec.serviceName
	// or .spec.dependencies[*].serviceRef.
	Path string `json:"path"`
	// Format reads a string value: "name" (the default) or "namespace/name".
	Format string `json:"format,omitempty"`
	// CrossNamespace lets a value name a namespaced target outside the
	// source's namespace.
	CrossNamespace bool `json:"crossNamespace,omitempty"`
	// Fields renames the keys read from an object value.
	Fields *Fields `json:"fields,omitempty"`
	// Target is the one kind every value names. Exactly one of Target and
	// Targets is set.
	Target *Target `json:"target,omitempty"`
	// Targets are the kinds an object value may name by its own kind field.
	Targets []Target `json:"targets,omitempty"`
}

// Fields are the keys read from an object value. Empty keeps the default.
type Fields struct {
	Name       string `json:"name,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Group      string `json:"group,omitempty"`
	APIVersion string `json:"apiVersion,omitempty"`
}

// Target is a kind a rule may name.
type Target struct {
	Group string `json:"group"`
	Kind  string `json:"kind"`
	// Scope is namespaced (the default) or cluster. A built-in cluster-scoped
	// kind is cluster-scoped whatever Scope says.
	Scope string `json:"scope,omitempty"`
}

func (t Target) resourceID() resourceid.GroupKind {
	return resourceid.GroupKind{Group: t.Group, Kind: t.Kind}
}

func (t Target) clusterScoped() bool {
	if b, ok := resourceid.BuiltinForKind(t.Kind); ok && b.Group == t.Group {
		return !b.Namespaced
	}
	return t.Scope == ScopeCluster
}

// FieldError is one problem with one rule.
type FieldError struct {
	Rule    string `json:"rule"`
	Field   string `json:"field"`
	Message string `json:"message"`
}

func (e FieldError) String() string {
	if e.Rule == "" {
		return e.Field + ": " + e.Message
	}
	return fmt.Sprintf("rule %q: %s: %s", e.Rule, e.Field, e.Message)
}

// Errors lists every problem found in a document or a merged set.
type Errors []FieldError

func (e Errors) Error() string {
	parts := make([]string, len(e))
	for i, fe := range e {
		parts[i] = fe.String()
	}
	return strings.Join(parts, "; ")
}

// Parse reads and validates one document. Its error, when the document is
// invalid, is Errors.
func Parse(raw []byte) (Document, error) {
	if len(raw) > MaxDocumentBytes {
		return Document{}, Errors{{Field: "document", Message: fmt.Sprintf("is %d bytes; the limit is %d", len(raw), MaxDocumentBytes)}}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return Document{Version: Version}, nil
	}
	js, err := yaml.YAMLToJSON(raw)
	if err != nil {
		return Document{}, Errors{{Field: "document", Message: "is not valid YAML or JSON: " + err.Error()}}
	}
	var doc Document
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return Document{}, Errors{{Field: "document", Message: err.Error()}}
	}
	if doc.Version != Version {
		return Document{}, Errors{{Field: "version", Message: fmt.Sprintf("must be %d", Version)}}
	}
	if errs := validateSet(doc.Rules); len(errs) > 0 {
		return Document{}, errs
	}
	return doc, nil
}

// Compile parses one document and compiles it on its own.
func Compile(raw []byte) (*RuleSet, error) {
	doc, err := Parse(raw)
	if err != nil {
		return nil, err
	}
	return Build([]Layer{{Origin: "document", Rules: doc.Rules}})
}

// Layer is the rules from one source. Earlier layers win a name clash.
type Layer struct {
	Origin string
	Rules  []Rule
}

// Shadowed is a rule a higher layer replaced.
type Shadowed struct {
	Name     string `json:"name"`
	Winner   string `json:"winner"`
	Shadowed string `json:"shadowed"`
}

// RuleSet is a compiled, immutable set of rules.
type RuleSet struct {
	Revision string
	rules    []compiledRule
	shadowed []Shadowed
	families []*relations.Family
}

type compiledRule struct {
	Rule
	origin string
	wide   bool
}

// RuleInfo describes one active rule.
type RuleInfo struct {
	Name   string `json:"name"`
	Origin string `json:"origin"`
	Source string `json:"source"`
	Edge   string `json:"edge"`
	Wide   bool   `json:"wide,omitempty"`
}

// Build merges layers by rule name and compiles the result. Its error, when
// the merged set is invalid (each layer was valid on its own, but together
// they exceed a limit), is Errors.
func Build(layers []Layer) (*RuleSet, error) {
	seen := map[string]string{}
	var merged []compiledRule
	var shadowed []Shadowed
	for _, l := range layers {
		for _, r := range l.Rules {
			if winner, ok := seen[r.Name]; ok {
				if winner == l.Origin {
					return nil, Errors{{Rule: r.Name, Field: "name", Message: "is used by another rule"}}
				}
				shadowed = append(shadowed, Shadowed{Name: r.Name, Winner: winner, Shadowed: l.Origin})
				continue
			}
			seen[r.Name] = l.Origin
			merged = append(merged, compiledRule{Rule: r, origin: l.Origin})
		}
	}
	rules := make([]Rule, len(merged))
	for i, r := range merged {
		rules[i] = r.Rule
	}
	if errs := validateSet(rules); len(errs) > 0 {
		return nil, errs
	}
	set := &RuleSet{shadowed: shadowed}
	h := sha256.New()
	for i := range merged {
		r := &merged[i]
		r.wide = wide(r.Rule)
		f, err := compile(r.Rule)
		if err != nil {
			return nil, Errors{{Rule: r.Name, Field: "ref.path", Message: err.Error()}}
		}
		set.families = append(set.families, f)
		b, _ := json.Marshal(r.Rule)
		h.Write([]byte(r.origin))
		h.Write([]byte{0})
		h.Write(b)
		h.Write([]byte{0})
	}
	set.rules = merged
	set.Revision = hex.EncodeToString(h.Sum(nil))
	return set, nil
}

// Families are the compiled families, one per rule, in merged order.
func (s *RuleSet) Families() []*relations.Family {
	if s == nil {
		return nil
	}
	return s.families
}

// Rules describes every active rule.
func (s *RuleSet) Rules() []RuleInfo {
	if s == nil {
		return nil
	}
	out := make([]RuleInfo, len(s.rules))
	for i, r := range s.rules {
		out[i] = RuleInfo{Name: r.Name, Origin: r.origin, Source: kindString(r.Source.resourceID()), Edge: edgeOf(r.Rule), Wide: r.wide}
	}
	return out
}

// Shadowed lists the rules a higher layer replaced.
func (s *RuleSet) Shadowed() []Shadowed {
	if s == nil {
		return nil
	}
	return s.shadowed
}

// Kinds are every source and target kind the rules read.
func (s *RuleSet) Kinds() []resourceid.GroupKind {
	if s == nil {
		return nil
	}
	var out []resourceid.GroupKind
	add := func(gk resourceid.GroupKind) {
		if !slices.Contains(out, gk) {
			out = append(out, gk)
		}
	}
	for _, r := range s.rules {
		add(r.Source.resourceID())
		for _, t := range targets(r.Rule) {
			add(t.resourceID())
		}
	}
	return out
}

// RuleName is the rule a compiled family came from, or "" for a family that
// isn't custom.
func RuleName(family string) string {
	name, ok := strings.CutPrefix(family, FamilyPrefix)
	if !ok {
		return ""
	}
	return name
}

var ruleName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func validateSet(rules []Rule) Errors {
	var errs Errors
	if len(rules) > MaxRules {
		errs = append(errs, FieldError{Field: "rules", Message: fmt.Sprintf("has %d rules; the limit is %d", len(rules), MaxRules)})
	}
	names := map[string]bool{}
	wideCount := 0
	for i, r := range rules {
		id := r.Name
		if id == "" {
			id = fmt.Sprintf("#%d", i)
		}
		add := func(field, msg string) { errs = append(errs, FieldError{Rule: id, Field: field, Message: msg}) }
		switch {
		case !ruleName.MatchString(r.Name):
			add("name", "must be 1-63 lowercase letters, digits or dashes, starting with a letter or digit")
		case names[r.Name]:
			add("name", "is used by another rule")
		}
		names[r.Name] = true
		if r.Source.Kind == "" {
			add("source.kind", "is required")
		}
		if strings.Contains(r.Source.Group, "/") {
			add("source.group", "is an API group without a version, such as apps")
		}
		switch r.Edge {
		case "", EdgeUses, EdgeConfigures, EdgeManages, EdgeExposes, EdgeRoutesTo:
		case "protects":
			add("edge", "protects is not supported: Radar reads it as network-policy coverage")
		default:
			add("edge", "must be uses, configures, manages, exposes or routes-to")
		}
		if utf8.RuneCountInString(r.Label) > maxLabelLen {
			add("label", fmt.Sprintf("is longer than %d characters", maxLabelLen))
		}
		if r.Ref == nil {
			add("ref", "is required")
			continue
		}
		if err := validatePath(r.Ref.Path); err != "" {
			add("ref.path", err)
		}
		switch r.Ref.Format {
		case "", FormatName, FormatNamespaceName:
		default:
			add("ref.format", `must be "name" or "namespace/name"`)
		}
		switch {
		case r.Ref.Target != nil && len(r.Ref.Targets) > 0:
			add("ref", "set target or targets, not both")
		case r.Ref.Target == nil && len(r.Ref.Targets) == 0:
			add("ref", "set target or targets")
		}
		if len(r.Ref.Targets) > 0 && r.Ref.Format != "" {
			add("ref.format", "applies to string values, which only a single target can read")
		}
		var seen []resourceid.GroupKind
		for j, t := range targets(r) {
			field := "ref.target"
			if len(r.Ref.Targets) > 0 {
				field = fmt.Sprintf("ref.targets[%d]", j)
			}
			if t.Kind == "" {
				add(field+".kind", "is required")
			}
			if strings.Contains(t.Group, "/") {
				add(field+".group", "is an API group without a version, such as apps")
			}
			switch t.Scope {
			case "", ScopeNamespaced, ScopeCluster:
			default:
				add(field+".scope", `must be "namespaced" or "cluster"`)
			}
			if slices.Contains(seen, t.resourceID()) {
				add(field, "is listed twice")
			}
			seen = append(seen, t.resourceID())
		}
		if wide(r) {
			wideCount++
		}
	}
	if wideCount > MaxWideRules {
		errs = append(errs, FieldError{Field: "rules", Message: fmt.Sprintf("has %d rules that read every namespace (crossNamespace or a cluster-scoped target); the limit is %d", wideCount, MaxWideRules)})
	}
	return errs
}

func validatePath(path string) string {
	switch {
	case path == "":
		return "is required"
	case !strings.HasPrefix(path, "."):
		return `must start with "."`
	case strings.ContainsAny(path, "{}"):
		return "must be one path, without braces"
	case strings.Contains(path, ".."):
		return "must not use recursive descent (..)"
	}
	parsed, err := jsonpath.Parse("validate", "{"+path+"}")
	if err != nil {
		return "is not a valid JSONPath: " + err.Error()
	}
	// The parser also accepts template keywords (range, end) and bare words
	// as identifiers. A path is only fields, indexes and filters, and range
	// leaves an evaluator in a state the next evaluation would inherit.
	if word := identifierIn(parsed.Root); word != "" {
		return fmt.Sprintf("must be a path of fields, indexes and filters; %q is not one", word)
	}
	return ""
}

// identifierIn returns the first identifier (a keyword or bare word) in the
// parsed path, or "".
func identifierIn(n jsonpath.Node) string {
	switch n := n.(type) {
	case *jsonpath.ListNode:
		for _, c := range n.Nodes {
			if w := identifierIn(c); w != "" {
				return w
			}
		}
	case *jsonpath.IdentifierNode:
		return n.Name
	case *jsonpath.FilterNode:
		if w := identifierIn(n.Left); w != "" {
			return w
		}
		return identifierIn(n.Right)
	case *jsonpath.UnionNode:
		for _, c := range n.Nodes {
			if w := identifierIn(c); w != "" {
				return w
			}
		}
	}
	return ""
}

func targets(r Rule) []Target {
	if r.Ref == nil {
		return nil
	}
	if r.Ref.Target != nil {
		return []Target{*r.Ref.Target}
	}
	return r.Ref.Targets
}

func wide(r Rule) bool {
	if r.Ref == nil {
		return false
	}
	if r.Ref.CrossNamespace {
		return true
	}
	return slices.ContainsFunc(targets(r), Target.clusterScoped)
}

func edgeOf(r Rule) string {
	if r.Edge == "" {
		return EdgeUses
	}
	return r.Edge
}

func kindString(gk resourceid.GroupKind) string {
	if gk.Group == "" {
		return gk.Kind
	}
	return gk.Kind + "." + gk.Group
}
