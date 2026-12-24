package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/skyhook-io/radar/internal/ai"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/checks"
	"github.com/skyhook-io/radar/pkg/investigation"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourcecontext"
)

// canonicalDiagnoseTarget resolves the exact Kubernetes identity once, at the
// run boundary. The UI and CLI may use aliases/plural resource names, and an
// omitted group conventionally means the built-in kind. Persisting those raw
// inputs would make a Deployment look unrelated to its own `apps/v1` evidence
// and could collide with same-named CRDs after restart.
func canonicalDiagnoseTarget(ctx context.Context, kind, group, namespace, name string) (string, string) {
	canonicalKind := strings.TrimSpace(kind)
	canonicalGroup := strings.ToLower(strings.TrimSpace(group))
	if canonicalGroup == "" {
		if gvr, ok := k8s.BuiltinGVRAnyGroup(canonicalKind); ok {
			canonicalKind, _ = k8s.BuiltinKindForResource(gvr.Resource)
			canonicalGroup = gvr.Group
		}
	} else if gvr, ok := k8s.BuiltinGVR(canonicalKind, canonicalGroup); ok {
		canonicalKind, _ = k8s.BuiltinKindForResource(gvr.Resource)
		canonicalGroup = gvr.Group
	}
	conn := k8s.BoundOrCurrent(ctx)
	if cache := conn.ResourceCache(); cache != nil {
		if obj, err := cache.GetDynamicWithGroup(ctx, canonicalKind, namespace, name, canonicalGroup); err == nil && obj != nil {
			gvk := obj.GroupVersionKind()
			if gvk.Kind != "" {
				canonicalKind = gvk.Kind
			}
			canonicalGroup = gvk.Group
			return canonicalKind, canonicalGroup
		}
	}

	if discovery := conn.Discovery(); discovery != nil {
		if canonicalGroup != "" {
			if resource, ok := discovery.GetResourceWithGroup(canonicalKind, canonicalGroup); ok {
				return resource.Kind, resource.Group
			}
		} else if resource, ok := discovery.GetResource(canonicalKind); ok {
			canonicalKind = resource.Kind
			return canonicalKind, resource.Group
		}
	}
	return canonicalKind, canonicalGroup
}

// detectManagedBy reports which GitOps/Helm controller owns the target resource
// (or "" if none), from the resource's own labels/annotations — the markers Argo,
// Flux, and Helm stamp on what they manage. Used to warn before an Apply that a
// direct change will be reverted on the next reconcile. Best effort: a fetch miss
// or unknown kind yields "" (no warning), never an error to the caller.
func (s *Server) detectManagedBy(ctx context.Context, kind, group, namespace, name string) string {
	cache := k8s.BoundOrCurrent(ctx).ResourceCache()
	if cache == nil {
		return ""
	}
	obj, err := cache.GetDynamicWithGroup(ctx, kind, namespace, name, group)
	if err != nil || obj == nil {
		return ""
	}
	return managedByFromMeta(obj)
}

func (s *Server) detectDiagnoseHealth(r *http.Request, kind, group, namespace, name string) *ai.ResourceHealthSignal {
	conn := k8s.BoundOrCurrent(r.Context())
	cache := conn.ResourceCache()
	if cache == nil {
		return nil
	}
	obj, err := cache.GetDynamicWithGroup(r.Context(), kind, namespace, name, group)
	if err != nil || obj == nil {
		return nil
	}
	gvk := obj.GroupVersionKind()
	canonicalKind := gvk.Kind
	if canonicalKind == "" {
		canonicalKind = kind
	}
	issueSum, issueRows := computeIssueSummaryAndRows(conn, cache, s.issueClusterScopedAccess(r), s.issueRelatedResourceAccess(r), s.issueSubjectAccess(r), s.issueEvidenceAccess(r), gvk.Group, canonicalKind, namespace, name, true)
	auditSum, auditRows := s.computeAuditSummaryAndRows(r, cache, gvk.Group, canonicalKind, namespace, name)

	var issueCount int
	signal := &ai.ResourceHealthSignal{}
	if issueSum != nil {
		issueCount = issueSum.Count
		signal.IssueCount = issueSum.Count
		signal.HighestSeverity = issueSum.HighestSeverity
		signal.TopReason = issueSum.TopReason
		for _, row := range issueRows[:min(len(issueRows), maxHealthLines)] {
			line := ai.HealthLine{
				Severity: string(row.Severity),
				Reason:   row.Reason,
				Message:  capHealthMessage(row.Message),
			}
			if ref := issues.OtherSubject(row, gvk.Group, canonicalKind, namespace, name); ref != nil {
				line.Subject = ref.Kind + " " + strings.TrimPrefix(ref.Namespace+"/"+ref.Name, "/")
			}
			signal.Issues = append(signal.Issues, line)
		}
	}
	if summary := resourcecontext.BuildSummary(obj, resourcecontext.SummaryOptions{IssueCount: issueCount}); summary != nil {
		signal.Health = summary.Health
		signal.CrossplanePause = summary.CrossplanePause
	}
	if auditSum != nil {
		signal.AuditMissingInputs = auditSum.MissingInputs
		signal.AuditCount = auditSum.Count
		signal.AuditSeverity = auditSum.HighestSeverity
		signal.TopFinding = auditSum.TopFinding
		for _, row := range auditRows[:min(len(auditRows), maxHealthAuditLines)] {
			signal.AuditFindings = append(signal.AuditFindings, ai.HealthLine{
				Severity: string(checks.MapSeverity(row.Severity)),
				Reason:   row.CheckID,
				Message:  capHealthMessage(row.Message),
			})
		}
	}
	return signal
}

const (
	// maxHealthLines / maxHealthAuditLines cap the rows carried on the health
	// frame: enough to make the context card + prompt concrete, small enough to
	// stay a frame rather than a report (the agent reads the full state itself).
	maxHealthLines      = 3
	maxHealthAuditLines = 2
)

func capHealthMessage(msg string) string {
	const max = 220
	msg = aicontext.RedactSecrets(msg) // before a cut that could leave half a key
	if len(msg) <= max {
		return msg
	}
	return msg[:max-1] + "…"
}

func managedByFromMeta(obj *unstructured.Unstructured) string {
	labels, ann := obj.GetLabels(), obj.GetAnnotations()
	has := func(m map[string]string, k string) bool { _, ok := m[k]; return ok }
	switch {
	// Argo first (it can own a Helm-installed chart); then Flux (it owns the
	// HelmRelease even when Helm stamped the object), then plain Helm.
	case has(ann, "argocd.argoproj.io/tracking-id") || has(labels, "argocd.argoproj.io/instance"):
		return "Argo CD"
	case has(labels, "kustomize.toolkit.fluxcd.io/name") || has(labels, "helm.toolkit.fluxcd.io/name"):
		return "Flux"
	case has(ann, "meta.helm.sh/release-name") || labels["app.kubernetes.io/managed-by"] == "Helm":
		return "Helm"
	}
	return ""
}

// currentConsents reports whether the CURRENT disclosure version has been
// acknowledged, per surface (versions live in internal/config — one source of
// truth with the CLI). Machine-scoped (~/.radar/config.json): one
// acknowledgment covers the web panel and the CLI.
func currentConsents() map[string]bool {
	consents := make(map[string]bool)
	for _, surface := range ai.AllConsentSurfaces() {
		consents[surface] = config.AIConsentGiven(surface)
	}
	return consents
}

// handleListAgents reports local agent CLIs for the OSS "AI Agent" picker.
func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	// Answered rather than refused, so the UI reads it as "off here" instead of
	// a failed check. Nothing is detected: installed CLIs and their paths are
	// not the network's business.
	if status, _ := s.aiNetworkUnavailable(r); status != 0 {
		s.writeJSON(w, map[string]any{
			"agents":         []ai.AgentInfo{},
			"enabled":        false,
			"eligible":       false,
			"sharedListener": s.aiOffForSharedListener(r),
			"cliOverride":    false,
			"consented":      map[string]bool{},
		})
		return
	}
	// Version probing is slow (execs `<cli> --version`); only do it when asked
	// (e.g. a settings/picker view) so the Diagnose button's check stays instant.
	withVersions := r.URL.Query().Get("versions") == "1"
	// This is the "check again" the setup UI offers after an install, so a CLI
	// that appeared since startup turns investigations on here.
	s.refreshAIEngine(r.Context())
	diagnoser, runs := s.aiEngine()
	var agents []ai.AgentInfo
	// enabled: investigations can run now. The run manager outlives its CLIs (it
	// keeps history), so it also needs at least one backend it can drive.
	enabled := false
	if diagnoser != nil {
		// The initialized Diagnoser is authoritative when an explicit CLI override
		// narrows the backend set or points at a binary outside PATH.
		drivable := diagnoser.AgentInfos(r.Context(), withVersions)
		enabled = runs != nil && len(drivable) > 0
		agents = ai.DetectAgents(r.Context(), false)
		agents = mergeDetectedWithDrivable(agents, drivable)
	} else {
		agents = ai.DetectAgents(r.Context(), withVersions)
	}
	if agents == nil {
		// A nil slice encodes as null. Clients read this list as an array, and
		// "nothing installed" is the response the setup UI exists for.
		agents = []ai.AgentInfo{}
	}
	// Every local agent runs through the run manager, which performs the
	// confirmed apply turn and the verification that follows it.
	for i := range agents {
		agents[i].Apply = !s.mcpReadOnly()
		agents[i].Verification = true
		agents[i].Questions = true
	}
	// eligible: this deployment can run local BYO-agent investigations, the same
	// gate the engine uses. It's true even when no agent is installed, so the UI
	// can tell "install an agent to enable this" (eligible && !enabled) from "not
	// available in this deployment", where nudging an install wouldn't help.
	// unavailableReason says which: "shared" for a team installation (auth or
	// operator-managed config), where the answer is local Radar or Radar Cloud;
	// "no-mcp" when the MCP mount the agent works through is missing.
	eligible := s.aiDeploymentSupported()
	unavailableReason := ""
	switch {
	case s.authConfig.Enabled() || s.configManagement() == "operator":
		unavailableReason = "shared"
	case !eligible:
		unavailableReason = "no-mcp"
	}
	s.writeJSON(w, map[string]any{
		"agents":            agents,
		"enabled":           enabled,
		"eligible":          eligible,
		"unavailableReason": unavailableReason,
		"cliOverride":       strings.TrimSpace(os.Getenv("RADAR_AI_CLI_BIN")) != "",
		"consented":         currentConsents(),
	})
}

func mergeDetectedWithDrivable(detected, drivable []ai.AgentInfo) []ai.AgentInfo {
	byName := make(map[string]ai.AgentInfo, len(drivable))
	for _, info := range drivable {
		byName[info.Name] = info
	}
	seen := make(map[string]bool, len(detected))
	for i := range detected {
		seen[detected[i].Name] = true
		if actual, ok := byName[detected[i].Name]; ok {
			detected[i] = actual
		} else {
			detected[i].Supported = false
			detected[i].Profiles = nil
			detected[i].ConsentSurfaces = nil
		}
	}
	for _, actual := range drivable {
		if !seen[actual.Name] {
			detected = append(detected, actual)
		}
	}
	return detected
}

// handleDiagnoseConsent records the user's acknowledgment of the current
// disclosure for an execution profile. Doesn't require a connected cluster — consent can be
// given while Radar is still connecting.
func (s *Server) handleDiagnoseConsent(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	if s.aiRunManager() == nil {
		s.writeError(w, http.StatusNotImplemented, "AI investigations are not available")
		return
	}
	var body struct {
		Surface string `json:"surface"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if config.AIConsentVersion(body.Surface) == "" {
		s.writeError(w, http.StatusBadRequest, "unknown AI consent surface")
		return
	}
	if err := config.RecordAIConsent(body.Surface); err != nil {
		s.writeError(w, http.StatusInternalServerError, "couldn't record consent: "+err.Error())
		return
	}
	s.writeJSON(w, map[string]any{"ok": true, "consented": currentConsents()})
}

// handleAgentSignin asks an installed agent CLI whether it is signed in, so
// the consent card can say so before the user approves a run. GET
// ?agent=<name>[&profile=<execution profile>][&refresh=1]; the profile
// defaults to the agent's default one. Gated like consent: only where the engine exists
// (local, no auth, investigation MCP mounted, not operator-managed), and it
// needs no cluster. The agent name only selects one of the engine's own
// backends; the command and its arguments are fixed per backend. Answers are
// cached briefly and one status command runs per agent at a time, so
// repeated requests can't fan out into processes.
func (s *Server) handleAgentSignin(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	diagnoser, runs := s.aiEngine()
	if diagnoser == nil || runs == nil {
		s.writeError(w, http.StatusNotImplemented, "AI investigations are not available")
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("agent"))
	if name == "" {
		s.writeError(w, http.StatusBadRequest, "agent is required")
		return
	}
	profile := ai.ExecutionProfile(strings.TrimSpace(r.URL.Query().Get("profile")))
	if profile == "" {
		profile = ai.DefaultProfileFor(name)
	}
	if !ai.SupportsProfile(name, profile) {
		s.writeError(w, http.StatusBadRequest, "unsupported execution profile for "+ai.AgentLabel(name))
		return
	}
	status, ok := diagnoser.CheckSignin(r.Context(), name, profile, r.URL.Query().Get("refresh") == "1")
	if !ok {
		s.writeError(w, http.StatusNotFound, ai.AgentLabel(name)+" isn't installed")
		return
	}
	s.writeJSON(w, status)
}

// aiReady gates every diagnose endpoint: the engine exists only in no-auth
// standalone Radar with the investigation MCP mounted, once an agent CLI is found. Returns
// the run manager, or false (having written the error) when unavailable.
func (s *Server) aiReady(w http.ResponseWriter) (*ai.RunManager, bool) {
	runs := s.aiRunManager()
	if runs == nil {
		s.writeError(w, http.StatusNotImplemented, "no agent CLI available — install Claude Code, Codex, Cursor (cursor-agent), or OpenCode to enable AI investigations")
		return nil, false
	}
	return runs, s.requireConnected(w)
}

// maxDiagnoseNamespaces bounds where a question says to start looking; past a
// handful, "the whole cluster" is the honest scope.
const maxDiagnoseNamespaces = 20

// parseDiagnoseQuestion validates a run's opening question and where and since
// when to start looking. Namespaces and a look-back only mean something with a
// question. It returns a non-empty message for a 400.
func parseDiagnoseQuestion(rawQuestion string, rawNamespaces []string, rawLookBack string) (string, []string, string, string) {
	question := strings.TrimSpace(rawQuestion)
	lookBack := strings.TrimSpace(rawLookBack)
	if utf8.RuneCountInString(question) > investigation.MaxQuestionLength {
		return "", nil, "", fmt.Sprintf("question is too long (at most %d characters)", investigation.MaxQuestionLength)
	}
	if question == "" && (len(rawNamespaces) > 0 || lookBack != "") {
		return "", nil, "", "namespaces and lookBack need a question"
	}
	if lookBack != "" && !slices.Contains(investigation.LookBacks, lookBack) {
		return "", nil, "", "lookBack must be one of " + strings.Join(investigation.LookBacks, ", ")
	}
	if len(rawNamespaces) > maxDiagnoseNamespaces {
		return "", nil, "", fmt.Sprintf("at most %d namespaces", maxDiagnoseNamespaces)
	}
	var namespaces []string
	for _, ns := range rawNamespaces {
		ns = strings.TrimSpace(ns)
		if errs := validation.IsDNS1123Label(ns); len(errs) > 0 {
			return "", nil, "", "invalid namespace " + strconv.Quote(ns)
		}
		if !slices.Contains(namespaces, ns) {
			namespaces = append(namespaces, ns)
		}
	}
	return question, namespaces, lookBack, ""
}

// maxAskedAtAge bounds how far back a re-run or narrowed question may say it
// was first asked.
const maxAskedAtAge = 30 * 24 * time.Hour

// parseDiagnoseAskedAt reads when a question was first asked, for a run that
// re-runs or narrows an earlier one. Empty means now. It returns a non-empty
// message for a 400.
func parseDiagnoseAskedAt(raw, question string, now time.Time) (time.Time, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, ""
	}
	if question == "" {
		return time.Time{}, "askedAt needs a question"
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, "askedAt must be an RFC 3339 time"
	}
	if t.After(now.Add(time.Minute)) || t.Before(now.Add(-maxAskedAtAge)) {
		return time.Time{}, "askedAt must be within the last 30 days"
	}
	return t.UTC(), ""
}

// validReasoningEffort allows the empty (default) value or one of Codex's
// reasoning-effort levels — never an arbitrary string passed into CLI config.
func validReasoningEffort(e string) bool {
	switch e {
	case "", "minimal", "low", "medium", "high":
		return true
	}
	return false
}

// handleDiagnoseStart begins an investigation (or focuses a live one for the same
// target) and returns its run id. POST {kind, namespace, name}.
// diagnoseStartBodyLimit bounds a start request well above its largest valid
// body: a 2000-character question and 20 namespaces.
const diagnoseStartBodyLimit = 64 << 10

func (s *Server) handleDiagnoseStart(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	// Use the CLI installed now, not one that moved or went away since the
	// agent list was last fetched.
	s.refreshAIEngine(r.Context())
	runs, ok := s.aiReady(w)
	if !ok {
		return
	}
	var body struct {
		Kind, Namespace, Name string
		Group                 string   `json:"group"`
		Agent                 string   `json:"agent"`
		Profile               string   `json:"profile"`
		Model                 string   `json:"model"`
		Effort                string   `json:"effort"`
		Question              string   `json:"question"`
		Namespaces            []string `json:"namespaces"`
		LookBack              string   `json:"lookBack"`
		AskedAt               string   `json:"askedAt"`
		IssueID               string   `json:"issueId"`
	}
	// Unknown fields are ignored rather than refused, so a newer UI can start
	// a run on an older Radar.
	r.Body = http.MaxBytesReader(w, r.Body, diagnoseStartBodyLimit)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return
		}
		s.writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	kind := strings.TrimSpace(body.Kind)
	name := strings.TrimSpace(body.Name)
	namespace := strings.TrimSpace(body.Namespace)
	group := strings.ToLower(strings.TrimSpace(body.Group))
	question, namespaces, lookBack, msg := parseDiagnoseQuestion(body.Question, body.Namespaces, body.LookBack)
	if msg != "" {
		s.writeError(w, http.StatusBadRequest, msg)
		return
	}
	askedAt, msg := parseDiagnoseAskedAt(body.AskedAt, question, time.Now())
	if msg != "" {
		s.writeError(w, http.StatusBadRequest, msg)
		return
	}
	targeted := kind != "" || name != ""
	if targeted && (kind == "" || name == "") {
		s.writeError(w, http.StatusBadRequest, "kind and name are required")
		return
	}
	if !targeted && question == "" {
		s.writeError(w, http.StatusBadRequest, "a resource or a question is required")
		return
	}
	if len(group) > 253 {
		s.writeError(w, http.StatusBadRequest, "API group is too long")
		return
	}
	for _, ns := range append([]string{namespace}, namespaces...) {
		if ns == "" {
			continue
		}
		if allowed := s.getUserNamespaces(r, []string{ns}); readscope.NoNamespaceAccess(allowed) {
			s.writeError(w, http.StatusForbidden, "no access to namespace "+ns)
			return
		}
	}
	if targeted {
		kind, group = canonicalDiagnoseTarget(r.Context(), kind, group, namespace, name)
	}
	requested := strings.TrimSpace(body.Agent)
	agent := runs.AgentName(requested)
	if agent == "" {
		s.writeError(w, http.StatusNotImplemented, "the agent CLI Radar was using is no longer installed")
		return
	}
	// A named agent that isn't installed fails rather than starting another one:
	// the user picked it, and consent was given for it.
	if requested != "" && agent != requested {
		s.writeError(w, http.StatusConflict, ai.AgentLabel(requested)+" isn't installed, so the investigation didn't start. Try again with another agent.")
		return
	}
	profile := ai.ExecutionProfile(strings.TrimSpace(body.Profile))
	if profile == "" {
		profile = ai.DefaultProfileFor(agent)
	}
	if !ai.SupportsProfile(agent, profile) {
		s.writeError(w, http.StatusBadRequest, "selected execution profile is not available for this agent")
		return
	}
	// The server owns the consent store, so it enforces it: spawning an agent
	// and shipping cluster data to a model provider must not depend on client
	// code remembering to check. Surface derives from the effective agent and
	// profile because their disclosures can differ.
	if !config.AIConsentGiven(ai.ConsentSurfaceFor(agent, profile)) {
		s.writeError(w, http.StatusForbidden, "AI disclosure not acknowledged for this execution profile — approve the consent prompt first")
		return
	}
	model := strings.TrimSpace(body.Model)
	if len(model) > 100 {
		s.writeError(w, http.StatusBadRequest, "model name too long")
		return
	}
	effort := strings.TrimSpace(body.Effort)
	if !validReasoningEffort(effort) {
		s.writeError(w, http.StatusBadRequest, "invalid reasoning effort")
		return
	}
	// Authoritatively detect whether a GitOps/Helm controller owns this resource, so
	// the Apply confirmation can warn that a direct change will be reverted — rather
	// than relying on the agent to self-report it. Best effort: "" (unknown) on miss.
	var lease ai.ConnectionLease
	if admitted, ok := k8s.AdmissionFrom(r.Context()); ok {
		lease = admitted
	}
	spec := ai.StartSpec{
		Kind: kind, Group: group, Namespace: namespace, Name: name,
		Question: question, Namespaces: namespaces, LookBack: lookBack, AskedAt: askedAt,
		Agent: agent, Profile: profile, Model: model, Effort: effort,
		Lease: lease,
	}
	if targeted {
		spec.ManagedBy = s.detectManagedBy(r.Context(), kind, group, namespace, name)
		spec.Health = s.detectDiagnoseHealth(r, kind, group, namespace, name)
		spec.IssueSnapshot = s.diagnoseIssueSnapshot(r, issuesapi.Ref{Kind: kind, Group: group, Namespace: namespace, Name: name}, body.IssueID)
		if spec.IssueSnapshot != nil {
			spec.IssueID = body.IssueID
		}
	}
	if !k8s.StillBound(r.Context()) {
		s.writeErrorCode(w, http.StatusConflict, errCodeContextChanged,
			"The cluster changed while this investigation was being prepared. Start it again on the current cluster.")
		return
	}
	run, err := runs.Start(spec)
	if err != nil {
		if errors.Is(err, ai.ErrAtCapacity) {
			writeInvestigationCapacity(w, runs.MaxConcurrent(), k8s.BoundOrCurrent(r.Context()).ContextName())
			return
		}
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.writeJSON(w, run)
}

// handleDiagnoseList returns all retained runs (newest first). historyDegraded
// warns that persistence stopped working, so the UI can say history won't
// survive a restart instead of letting the user believe otherwise.
func (s *Server) handleDiagnoseList(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	runs, ok := s.aiReady(w)
	if !ok {
		return
	}
	s.writeJSON(w, map[string]any{
		"runs":            runs.List(),
		"historyDegraded": runs.HistoryDegraded(),
	})
}

// handleDiagnoseGet resolves one retained run by its stable id. Local Radar has
// no sharing boundary—all callers are the same local user—but the direct route
// keeps deep links independent of the bounded history list.
func (s *Server) handleDiagnoseGet(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	runs, ok := s.aiReady(w)
	if !ok {
		return
	}
	run := runs.Get(chi.URLParam(r, "id"))
	if run == nil {
		s.writeError(w, http.StatusNotFound, "investigation not found")
		return
	}
	s.writeJSON(w, run.Summary())
}

// handleDiagnoseHistoryClear wipes the persisted investigation history (and
// drops finished runs from memory). Live runs survive. POST, same-origin only.
func (s *Server) handleDiagnoseHistoryClear(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	// Deliberately NOT aiReady: clearing local history is a disk operation —
	// requiring a connected cluster (like starting a run does) would make the
	// privacy control fail exactly when a user is cleaning up a broken setup.
	runs := s.aiRunManager()
	if runs == nil {
		s.writeError(w, http.StatusNotImplemented, "AI investigations are not available")
		return
	}
	if err := runs.ClearHistory(); err != nil {
		s.writeError(w, http.StatusInternalServerError, "couldn't clear history: "+err.Error())
		return
	}
	s.writeJSON(w, map[string]any{"ok": true})
}

// handleDiagnoseTurn adds a follow-up or apply turn to a run. POST {question?,
// apply?, fix?}. Apply enables write tools and binds to the confirmed fix text.
func (s *Server) handleDiagnoseTurn(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	// Use the CLI installed now, not one that moved or went away since the
	// agent list was last fetched.
	s.refreshAIEngine(r.Context())
	runs, ok := s.aiReady(w)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	var body struct {
		Question          string `json:"question"`
		Apply             bool   `json:"apply"`
		Fix               string `json:"fix"`
		Verify            bool   `json:"verify"`
		ExplainAssessment *int   `json:"explainAssessment"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if body.Apply && body.Verify {
		s.writeError(w, http.StatusBadRequest, ai.ErrInvalidTurn.Error())
		return
	}
	if body.Apply && s.mcpReadOnly() {
		s.writeError(w, http.StatusForbidden, "AI apply is unavailable in read-only MCP mode. Restart Radar with --mcp-read-only=false to enable MCP write tools.")
		return
	}
	if body.Verify && strings.TrimSpace(body.Question) == "" {
		s.writeError(w, http.StatusBadRequest, ai.ErrVerificationQuestionRequired.Error())
		return
	}
	// An apply turn runs in a fresh, write-enabled session bound to the confirmed
	// fix. Without that text the agent would re-derive what to do from live cluster
	// data inside a write session — exactly the injection path fresh-session apply
	// is meant to close. Require the confirmed fix.
	if body.Apply && strings.TrimSpace(body.Fix) == "" {
		s.writeError(w, http.StatusBadRequest, "apply requires the confirmed fix text")
		return
	}
	var lease ai.ConnectionLease
	if admitted, ok := k8s.AdmissionFrom(r.Context()); ok {
		lease = admitted
	}
	var err error
	if body.ExplainAssessment != nil {
		if body.Apply || body.Verify || body.Question != "" || body.Fix != "" {
			s.writeError(w, http.StatusBadRequest, "explanation cannot be combined with a question, apply, fix, or verification")
			return
		}
		err = runs.AddExplanation(id, *body.ExplainAssessment, lease)
	} else {
		err = runs.AddTurn(id, strings.TrimSpace(body.Question), body.Apply, body.Fix, body.Verify, lease)
	}
	switch {
	case errors.Is(err, ai.ErrRunNotFound):
		s.writeError(w, http.StatusNotFound, "investigation not found")
	case errors.Is(err, ai.ErrTurnInFlight):
		s.writeError(w, http.StatusConflict, "a turn is already running")
	case errors.Is(err, ai.ErrAtCapacity):
		writeInvestigationCapacity(w, runs.MaxConcurrent(), k8s.BoundOrCurrent(r.Context()).ContextName())
	case errors.Is(err, ai.ErrHistoryUnavailable):
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, ai.ErrHistoryCorrupt):
		s.writeError(w, http.StatusInternalServerError, err.Error())
	case errors.Is(err, ai.ErrNoSession):
		s.writeError(w, http.StatusConflict, "investigation isn't ready for follow-ups yet")
	case err != nil:
		s.writeError(w, http.StatusBadRequest, err.Error())
	default:
		s.writeJSON(w, map[string]any{"ok": true})
	}
}

// handleDiagnoseStop cancels a run's in-flight agent.
func (s *Server) handleDiagnoseStop(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	runs, ok := s.aiReady(w)
	if !ok {
		return
	}
	if err := runs.Stop(chi.URLParam(r, "id")); err != nil {
		s.writeError(w, http.StatusNotFound, "investigation not found")
		return
	}
	s.writeJSON(w, map[string]any{"ok": true})
}

// historyUnavailableRetryMillis is the EventSource reconnect delay sent with a
// retryable hydration failure.
const historyUnavailableRetryMillis = 10000

// handleDiagnoseRunStream streams a run's events over SSE: a replay of everything
// after Last-Event-ID (or ?after=), then the live tail. Disconnecting does NOT
// stop the run — that's the whole point of server-side jobs.
func (s *Server) handleDiagnoseRunStream(w http.ResponseWriter, r *http.Request) {
	if !s.aiNetworkAllowed(w, r) {
		return
	}
	// Replaying an existing server-owned run does not require a live cluster.
	// Keeping this endpoint available during a connection outage preserves the
	// durable transcript and lets EventSource reconnect instead of misclassifying
	// a temporary outage as an evicted run.
	runs := s.aiRunManager()
	if runs == nil {
		s.writeError(w, http.StatusNotImplemented, "AI investigations are unavailable")
		return
	}
	run := runs.Get(chi.URLParam(r, "id"))
	if run == nil {
		s.writeError(w, http.StatusNotFound, "investigation not found")
		return
	}

	afterSeq := 0
	if le := r.Header.Get("Last-Event-ID"); le != "" {
		if n, err := strconv.Atoi(le); err == nil {
			afterSeq = n
		}
	} else if a := r.URL.Query().Get("after"); a != "" {
		if n, err := strconv.Atoi(a); err == nil {
			afterSeq = n
		}
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "Streaming not supported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	// Native EventSource does not reliably reconnect after a non-200 or a
	// non-SSE response. Keep hydration failure inside the SSE protocol: this
	// unsequenced, non-durable frame classifies the failure without advancing
	// Last-Event-ID. EOF retries transient reads; permanent corruption is followed
	// by the explicit closed frame below so the consumer stops reconnecting.
	backlog, ch, alreadyFinalized, cancel, err := run.Subscribe(afterSeq)
	if err != nil {
		retryable := !errors.Is(err, ai.ErrHistoryCorrupt)
		if retryable {
			// EventSource's default reconnect delay is a few seconds, and every
			// retry re-reads the transcript; a store outage does not clear that fast.
			fmt.Fprintf(w, "retry: %d\n", historyUnavailableRetryMillis)
		}
		sendSSEEvent(w, flusher, "history_unavailable", map[string]any{
			"type":      "history_unavailable",
			"error":     err.Error(),
			"retryable": retryable,
		})
		if !retryable {
			// A valid 200 event-stream EOF normally makes native EventSource retry.
			// Follow the permanent failure with an unsequenced closed frame so the
			// existing consumer stops this EventSource without advancing its durable
			// Last-Event-ID. Reopening the run remains an explicit user action.
			sendSSEEvent(w, flusher, "closed", map[string]string{
				"type":   "closed",
				"reason": "history_unavailable",
			})
		}
		return
	}
	defer cancel()

	send := func(e ai.RunEvent) bool {
		b, err := json.Marshal(e.Event)
		if err != nil {
			return true
		}
		// id: drives EventSource's Last-Event-ID for replay on reconnect.
		if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Event.Type, b); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}

	// This unsequenced, non-persisted marker is the boundary between history and
	// the live tail. It deliberately has no SSE id: Last-Event-ID must continue to
	// point at the last durable run event, so reconnect replay cannot skip data.
	replayComplete := func() {
		sendSSEEvent(w, flusher, "replay_complete", map[string]string{
			"type": "replay_complete", "recordedAt": time.Now().UTC().Format(time.RFC3339Nano),
		})
	}
	terminal, ok := sendDiagnoseBacklog(backlog, send, replayComplete)
	if !ok || terminal {
		return
	}
	for {
		select {
		case <-r.Context().Done():
			return // client went away — run keeps going server-side
		case e, ok := <-ch:
			if !ok {
				sendDiagnoseClosedIfFinalized(w, flusher, alreadyFinalized)
				return
			}
			if !send(e) {
				return
			}
			if e.Event.Type == "closed" {
				return
			}
		}
	}
}

// sendDiagnoseClosedIfFinalized resolves the two meanings of a closed Run
// subscription. A subscription born after finalization has no future durable
// event to stop EventSource's retry loop, so it gets an unsequenced closed control
// frame. A live subscription can instead close because its bounded buffer filled;
// bare EOF deliberately reconnects and replays the missing durable suffix.
func sendDiagnoseClosedIfFinalized(w http.ResponseWriter, flusher http.Flusher, alreadyFinalized bool) {
	if alreadyFinalized {
		sendSSEEvent(w, flusher, "closed", map[string]string{"type": "closed"})
	}
}

// sendDiagnoseBacklog emits the replay boundary before a retained closed
// sentinel. EventSource consumers close as soon as they receive closed; sending
// the marker afterward would make the explicit replay contract browser-dependent.
func sendDiagnoseBacklog(
	backlog []ai.RunEvent,
	send func(ai.RunEvent) bool,
	replayComplete func(),
) (terminal bool, ok bool) {
	for _, event := range backlog {
		if event.Event.Type == "closed" {
			replayComplete()
			return true, send(event)
		}
		if !send(event) {
			return false, false
		}
	}
	replayComplete()
	return false, true
}
