package server

import (
	"context"
	"log"
	"net/http"

	"github.com/skyhook-io/radar/internal/connectionruntime"

	"github.com/skyhook-io/radar/internal/ai"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
)

// aiEngine returns the AI investigation engine, both nil while it is off.
func (s *Server) aiEngine() (*ai.Diagnoser, *ai.RunManager) {
	s.aiMu.RLock()
	defer s.aiMu.RUnlock()
	return s.aiDiagnoser, s.aiRuns
}

func (s *Server) aiRunManager() *ai.RunManager {
	_, runs := s.aiEngine()
	return runs
}

// aiDeploymentSupported reports whether this Radar can run local AI
// investigations at all, whatever is installed. The engine drives the CLI
// against this server's own investigation MCP mount with no credentials, which
// only works when MCP is mounted and unauthenticated. Under proxy/OIDC auth
// (team and cloud deployments) the MCP requires identity headers a local CLI
// can't supply, and investigations are the embedding host's job (e.g. Radar
// Hub). An operator-managed shared installation is never a user's own machine,
// and neither is one answering beyond loopback (see aiNetworkUnavailable).
func (s *Server) aiDeploymentSupported() bool {
	return s.aiLocalDeployment() && !s.sharedListener()
}

// aiLocalDeployment is aiDeploymentSupported without the listener rule: what
// the operator can't change by restarting Radar on loopback.
func (s *Server) aiLocalDeployment() bool {
	return s.configManagement() != "operator" && !s.authConfig.Enabled() &&
		s.mcpInvestigationHandler != nil && s.aiInvestigationRefs != nil
}

// aiOffForSharedListener reports whether restarting Radar on loopback is all
// that stands between the user and an investigation. False for Radar Hub users,
// who can't restart it, and where investigations are off anyway. A non-loopback
// Host on a loopback listener needs no advice of its own: an auth-off Radar
// refuses it for every route (protectUnauthenticatedHost).
func (s *Server) aiOffForSharedListener(r *http.Request) bool {
	return s.sharedListener() && s.aiLocalDeployment() &&
		!cloud.IsAuthenticatedTunnelRequest(r.Context())
}

// aiNetworkUnavailable is the local terminal's network rule, applied to every
// investigation endpoint. The agent CLI runs commands on this machine, so only
// the machine's own user may start, steer or read an investigation: not a Radar
// Hub user reaching this Radar through the tunnel, and not a network caller,
// who sends no Origin for the same-origin guard to check.
func (s *Server) aiNetworkUnavailable(r *http.Request) (int, string) {
	if cloud.IsAuthenticatedTunnelRequest(r.Context()) {
		return http.StatusForbidden, "AI investigations are unavailable over the Radar Hub tunnel"
	}
	if s.sharedListener() || !requestHostIsLoopback(r) {
		return http.StatusForbidden, "AI investigations are only available over a loopback address"
	}
	return 0, ""
}

// aiNetworkAllowed writes the refusal and reports false when
// aiNetworkUnavailable applies.
func (s *Server) aiNetworkAllowed(w http.ResponseWriter, r *http.Request) bool {
	if status, message := s.aiNetworkUnavailable(r); status != 0 {
		s.writeError(w, status, message)
		return false
	}
	return true
}

// refreshAIEngine brings the engine in line with the agent CLIs installed now:
// it turns the engine on when the first one appears, and keeps a running
// engine's backends current (Diagnoser.Refresh). Called at startup, whenever a
// client asks which agents exist, and before a run or follow-up starts, so
// installing, moving or removing a CLI never needs a Radar restart. Detection
// only resolves paths; it runs nothing.
func (s *Server) refreshAIEngine(ctx context.Context) {
	if !s.aiDeploymentSupported() {
		return
	}
	s.aiMu.Lock()
	defer s.aiMu.Unlock()
	defer func() { s.aiChecked = true }()
	if s.aiDiagnoser != nil {
		if changed := s.aiDiagnoser.Refresh(ctx); len(changed) > 0 {
			log.Printf("[ai] agent CLIs installed, moved or removed since startup: %v (default now %q)",
				changed, s.aiDiagnoser.DefaultAgent())
		}
		return
	}
	d, err := ai.NewDetected(ctx, s.aiInvestigationRefs)
	if err != nil {
		return
	}
	// History store opens only when the engine actually enables, so a
	// disabled feature never creates the DB. Open failure degrades to
	// memory-only runs (the historical behavior), never blocks startup.
	var store ai.RunStore
	historyBroken := false
	if s.aiHistoryDB != "" {
		if st, err := ai.OpenRunStore(s.aiHistoryDB); err != nil {
			log.Printf("[ai] run history disabled: could not open %s: %v", s.aiHistoryDB, err)
			historyBroken = true
		} else {
			store = st
		}
	}
	runs := ai.NewRunManager(d, s.ActualAddr, s.basePath, k8s.GetContextName, store)
	runs.OriginalIssue = s.recheckDiagnoseIssue
	runs.MetricsAvailability = func(ctx context.Context) ai.MetricsAvailability {
		state := connectionruntime.Capture(ctx).MetricsAvailability(ctx)
		return ai.MetricsAvailability{
			Connected: state.State == prometheuspkg.AvailabilityConnected,
			Address:   state.Address,
		}
	}
	if historyBroken {
		// Persistence was requested but isn't working. The UI must say history
		// won't survive a restart, not just a log line.
		runs.MarkHistoryUnavailable(s.aiHistoryDB)
	}
	s.aiDiagnoser, s.aiRuns = d, runs
	go s.attachRestoredRuns()
	if s.aiChecked {
		// The startup block reports the engine chosen at boot; this is the
		// only record of one turned on later.
		log.Printf("[ai] AI investigations enabled via %s (agent CLI found since startup)", d.DefaultAgent())
	}
}

// attachRestoredRuns ties investigations restored from history to the serving
// connection. Nothing is serving yet at startup; the connected status retries.
// The connected status is published while the admission still holds the
// context-operation gate, so this reads the admission without waiting on it.
func (s *Server) attachRestoredRuns() {
	runs := s.aiRunManager()
	if runs == nil {
		return
	}
	if admission, ok := k8s.ServingAdmission(); ok {
		runs.AttachRestored(admission)
	}
}
