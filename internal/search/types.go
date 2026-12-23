package search

import (
	"net/netip"

	"github.com/skyhook-io/radar/internal/filter"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
)

const (
	DefaultLimit = 50
	MaxLimit     = 500
)

// CELFilter is the optional structured predicate applied AFTER the
// modifier + free-token match. When set, only candidates that compile
// down to truthy under the CEL program are kept. False excludes normally;
// evaluation errors exclude the object, increment FilterErrors, and make
// coverage partial because whether that object matches is unknown.
type CELFilter = filter.Filter

// Query is a parsed search request.
//
// Free Tokens are AND'd: a hit must match every token in at least one site.
// Modifiers (KindFilter, NSFilter, LabelFilter, ImageFilter) act as hard
// boolean filters — a candidate that doesn't satisfy them is excluded
// before scoring.
type Query struct {
	Tokens      []string  // free tokens; each must match somewhere; sum of best per-site scores = total
	KindFilter  []string  // kind:Foo modifiers as written; matches Kind name (singular or plural), case-insensitively
	NSFilter    []string  // ns:foo modifiers; restrict namespaced kinds, and exclude cluster-scoped kinds unless a kind: names them
	LabelFilter []LabelEq // label:k=v equality or label:k presence checks; AND'd
	ImageFilter []string  // image:foo modifiers; substring match on container images
	Cluster     string    // cluster: modifier — radar ignores; hub uses for routing
	Raw         string    // original query string, for debugging / round-tripping

	// ips holds the free tokens that are IP addresses, keyed by token.
	ips map[string]netip.Addr

	// shortNames holds the kubectl short names discovery reports, so a kind:
	// filter can name a kind by one.
	shortNames map[shortNameKey]bool
}

// LabelEq is a label equality or presence filter parsed from "label:k=v" or
// "label:k". An empty Value (including "label:k=") checks key presence only.
type LabelEq struct {
	Key   string
	Value string
}

// Hit is a single ranked search result.
type Hit struct {
	Score     int    `json:"score"`
	Cluster   string `json:"cluster,omitempty"`
	Kind      string `json:"kind"`
	Group     string `json:"group,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Summary   any    `json:"summary,omitempty"`
	// Raw is detail-minified content (wire include=raw), with Secrets redacted
	// and heavy fields pruned; it is not the original Kubernetes object.
	Raw      any            `json:"raw,omitempty"`
	Matched  []MatchedField `json:"matched,omitempty"`
	Snippets []MatchSnippet `json:"snippets,omitempty"`
	// SummaryContext is the compact per-row enrichment (managedBy, health,
	// issueCount). Populated by handlers via Options.SummaryBuilder; nil
	// when the caller opted out (context=none), no fields apply, or context
	// preparation exceeded its budget. Absence does not prove no context exists.
	SummaryContext *resourcecontext.ResourceSummaryContext `json:"summaryContext,omitempty"`
}

// MatchedField records where a query token landed (debug + UI highlight).
type MatchedField struct {
	Token string `json:"token"`
	Site  string `json:"site"` // "name" | "namespace" | "label:k" | "annotation:k" | "image" | "kind" | "content:path" | "ip:role" (see ipField)
	Score int    `json:"score"`
}

// MatchSnippet is a short excerpt from a content field that matched a free
// token. It lets agents use search as a cheap grep-like first pass without
// fetching the full resource body for every hit.
type MatchSnippet struct {
	Token   string `json:"token"`
	Path    string `json:"path"`
	Snippet string `json:"snippet"`
}

// Result is the full response shape for a search request.
type Result struct {
	// Coverage says whether this result can rule out a match for what you
	// asked. Status "partial" means something was loading or failed, a kind or
	// namespace you named couldn't be searched, or the filter couldn't be
	// evaluated on some objects — gaps say which. NarrowedBy says a broad
	// query searched only what your access and Radar's collection allow, so
	// even "complete" is no proof that nothing exists outside them. Result
	// limits (Total vs TotalMatched) are separate.
	Coverage resourceapi.SearchCoverage `json:"coverage"`
	Hits     []Hit                      `json:"hits"`
	Total    int                        `json:"total"`    // number of hits returned (after limit)
	Searched int                        `json:"searched"` // approx. number of objects scanned
	// TotalMatched is the count of hits BEFORE truncation by Limit.
	// Equals Total when no truncation occurred. Surfaced so callers
	// (the hub's fleet aggregator, agents, the frontend) can report honest
	// "X of N" counts when the limit clips the result set — without
	// it the caller has no way to tell it's looking at a windowed view.
	TotalMatched int `json:"total_matched"`
	// FilterErrors counts rows the CEL filter rejected with an eval
	// error (not parse — parse errors fail compile and return 400).
	// Zero on a healthy filter; non-zero means some rows had missing
	// fields or type mismatches the filter assumed away. Agents
	// reading this can self-correct: "filter excluded everything" vs
	// "cluster has nothing matching" become distinguishable.
	FilterErrors int `json:"filter_errors,omitempty"`
	// FilterErrorSample is the first eval error message verbatim so
	// the caller has an actionable hint. Empty when FilterErrors=0.
	FilterErrorSample string `json:"filter_error_sample,omitempty"`
}

// IncludeMode controls per-hit verbosity.
type IncludeMode int

const (
	IncludeSummary IncludeMode = iota
	IncludeRaw                 // wire include=raw: detail-minified, with redaction and pruning
	IncludeNone                // omit Summary and Raw; matching evidence and requested context remain
)

// TermFields are the fields of a Result that hold the words of the search that
// matched. They are called token but hold no secret: the caller sent them.
var TermFields = []string{"hits.matched.token", "hits.snippets.token"}
