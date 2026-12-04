package server

import (
	"net/http"
	"slices"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/customrelations"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/relations/custom"
)

// handleCustomRelationsRefresh is Hub's nudge after an owner changed the
// org's relationship rules: the agent asks Hub for them again now. Tunnel-only
// like the metrics-source nudge; it carries no data.
func (s *Server) handleCustomRelationsRefresh(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !cloud.IsAuthenticatedTunnelRequest(r.Context()) || auth.UserFromContext(r.Context()) == nil {
		http.NotFound(w, r)
		return
	}
	cloud.RequestCustomRelationsRefresh()
	w.WriteHeader(http.StatusNoContent)
}

// customRelationsStatus is the rules in effect plus whether Radar holds the
// objects of each kind they read: a rule over a kind Radar can't watch is in
// effect and still links nothing.
type customRelationsStatus struct {
	customrelations.Status
	Kinds []k8s.CustomRelationKindState `json:"kinds"`
	// Matches, without authentication only, say what each rule found.
	Matches []customRelationMatch `json:"matches,omitempty"`
}

// customRelationMatch is what one rule found in Radar's cache: the objects of
// its source kinds, the targets they named, and how many of those Radar
// holds. A rule whose targets are all missing usually reads the wrong field,
// or a field that holds something other than a name, such as a pattern.
type customRelationMatch struct {
	Rule    string `json:"rule"`
	Sources int    `json:"sources"`
	Named   int    `json:"named"`
	Found   int    `json:"found"`
	Missing int    `json:"missing"`
	// Unread are named targets Radar couldn't check, as for a kind it
	// doesn't watch.
	Unread int `json:"unread,omitempty"`
	// ExampleMissing is one target that was named but not found.
	ExampleMissing string `json:"exampleMissing,omitempty"`
	// Incomplete lists why the counts may be short, such as a kind still
	// syncing or a field Radar couldn't read; empty when they are exact.
	Incomplete []string `json:"incomplete,omitempty"`
}

// handleCustomRelationsStatus reports the relationship rules in effect, where
// each came from, any document that was rejected, and the watch state of each
// kind they read. With authentication on it names rules and kinds, never
// objects, so it needs no per-namespace filtering. Without authentication,
// where whoever reaches Radar reads every object anyway, it also counts what
// each rule found, which is how someone writing a rule sees that it links
// nothing.
func (s *Server) handleCustomRelationsStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	out := customRelationsStatus{Status: customrelations.Default.Status(), Kinds: k8s.CustomRelationKindStates()}
	if !s.authConfig.Enabled() {
		// Only while serving a cluster; the rest of the status needs none.
		if admission, _, err := k8s.BoundServingAdmission(r.Context()); err == nil {
			conn := admission.Connection()
			out.Matches = customRelationMatches(conn, conn.ResourceCache())
		}
	}
	s.writeJSON(w, out)
}

// customRelationMatches evaluates each rule against every cached object of
// its source kinds on conn. It reads Radar's caches only, so it costs a pass
// over those objects and nothing on the API server.
func customRelationMatches(conn *k8s.Connection, cache *k8s.ResourceCache) []customRelationMatch {
	families := relations.CustomFamilies()
	if len(families) == 0 || cache == nil {
		return nil
	}
	read, err := k8s.BeginOwnershipReadFor(conn, cache)
	if err != nil {
		return nil
	}
	session, ok := read.(relations.Session)
	if !ok {
		return nil
	}
	view := relations.NewView(session, ownership.Unrestricted()).WithLimit(0)
	scope := ownership.SearchScope{AllNamespaces: true, IncludeClusterScoped: true}
	out := make([]customRelationMatch, 0, len(families))
	for _, f := range families {
		m := customRelationMatch{Rule: custom.RuleName(f.Name)}
		reasons := map[string]bool{}
		noteGaps := func(gaps []ownership.Gap) {
			for _, g := range gaps {
				reasons[string(g.Reason)] = true
			}
		}
		for _, src := range f.Sources {
			read := session.Indexed(src.Kind, "", nil, scope)
			noteGaps(read.Gaps)
			for _, o := range read.Objects {
				m.Sources++
				answer := view.References(f, o.Ref, o.Object)
				noteGaps(answer.Coverage.NotChecked)
				if answer.Coverage.Truncated {
					reasons["truncated"] = true
				}
				for _, d := range answer.Declared {
					m.Named++
					switch d.State {
					case relations.TargetPresent:
						m.Found++
					case relations.TargetAbsent:
						m.Missing++
						if m.ExampleMissing == "" {
							m.ExampleMissing = d.Ref.String()
						}
					default:
						m.Unread++
					}
				}
			}
		}
		for r := range reasons {
			m.Incomplete = append(m.Incomplete, r)
		}
		slices.Sort(m.Incomplete)
		out = append(out, m)
	}
	// Counts read across a context switch or cache rebuild describe no one
	// cluster: leave them out.
	if session.ValidateCaches() != nil {
		return nil
	}
	return out
}

// RefreshTopology asks every connected browser for a new topology, after
// something the graph is drawn from changed outside the cluster.
func (s *Server) RefreshTopology() {
	if s.broadcaster != nil {
		s.broadcaster.requestTopologyBroadcast()
	}
}
