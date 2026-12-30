// Package diagnose holds vocabulary-neutral domain parsing for GitOps
// controller errors (ArgoCD operation messages + Application conditions, Flux
// condition reasons). It is the shared "what does this error mean" layer
// consumed by BOTH the per-Application insights engine (pkg/gitops/insights)
// and the cluster-wide issues engine (internal/k8s/detect_gitops.go).
//
// Design rule: this package returns PRIMITIVE parsed facts (plain strings) —
// never a UI Issue struct, an insights Remediation, or the issuesapi wire
// model. Each consumer maps these facts onto its own vocabulary. That keeps
// the package importable by everyone without an import cycle (stdlib only) and
// prevents either engine's wire shape from leaking into shared parsing.
package diagnose

import (
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// ParsedFailure carries facts extracted from Argo operation messages or
// Application condition messages.
// Unparsed parts of the original message remain available to the caller as the
// raw error — the parser only adds structure, never replaces or hides text.
//
// Remediation is expressed as primitives (kind/target/hint strings) rather
// than a typed struct so this package stays vocabulary-neutral; the caller
// maps RemediationKind onto its own remediation type.
type ParsedFailure struct {
	Reason string // stable diagnosis name; empty when no specific diagnosis matches
	// Summary is a meaning-first headline for a diagnosis whose controller
	// message leads with noise (a revision SHA). Callers that show it keep the
	// original message as the raw error.
	Summary              string
	Action               string // complete operator guidance; empty when the caller should use its default next step
	ActionPrimary        string
	ActionSecondaryTitle string
	ActionSecondary      []string
	Cause                string // plain-English root cause; empty if unrecognized
	AffectedKind         string
	AffectedName         string
	RetryCount           int
	Stuck                bool
	// RemediationKind is non-empty only for patterns with an unambiguous,
	// safe one-click fix. Today the sole value is RemediationCreateNamespace
	// ("create-namespace"), which must equal the insights/issues remediation
	// kind constant the consumers dispatch on.
	RemediationKind   string
	RemediationTarget string
	RemediationHint   string
}

// RemediationCreateNamespace mirrors the consumers' remediation-kind constant
// (insights.RemediationCreateNamespace) and the frontend literal in
// IssuesView.tsx. Kept as a literal here to avoid importing either engine; a
// divergence would silently break the one-click fix wiring, so the equality
// with insights.RemediationCreateNamespace is pinned by a test in
// pkg/gitops/insights (the only package that can import both).
const RemediationCreateNamespace = "create-namespace"

// stuckRetryThreshold is the retry count at which we stop calling a failure
// "transient" and start calling it stuck. Argo retries with backoff up to 5
// times by default; reaching that ceiling means the controller has given up
// hoping for self-recovery, which is exactly when the user needs the
// stronger visual.
const stuckRetryThreshold = 5

// Capture group: <Kind>(.<group>...)? "<name>". Examples this matches:
//
//	CustomResourceDefinition.apiextensions.k8s.io "scaledjobs.keda.sh"
//	Deployment.apps "billing"
//	Service "billing"
//
// We don't need the group; the leading kind + quoted name is what users read.
var argoAffectedRefRE = regexp.MustCompile(`([A-Z][A-Za-z0-9]+)(?:\.[A-Za-z0-9.\-]+)?\s+"([^"]+)"`)

// "(retried N times)" suffix Argo appends when its retry policy has fired.
var argoRetryRE = regexp.MustCompile(`\(retried (\d+) times?\)`)

var argoGRPCEnvelopeRE = regexp.MustCompile(`(?i)rpc error:\s*code\s*=\s*[^\s]+\s+desc\s*=\s*`)

// `namespaces "<name>" not found` — fires when the Application targets a
// namespace that doesn't exist and CreateNamespace=false. The most common
// "why won't this sync" case for new environments. Captured separately so
// the parser can populate a structured Remediation (Create namespace button)
// rather than relying on the generic affected-ref regex.
var argoMissingNamespaceRE = regexp.MustCompile(`namespaces "([^"]+)" not found`)

// Pattern table: ordered list of (matcher, plain-English cause). First match
// wins. Keep patterns specific — generic catch-alls would mask more useful
// matches. Cases below cover the failure modes operators see most: validation
// limits, admission rejection, RBAC, conflicts, registration, connectivity.
var argoErrorPatterns = []struct {
	match *regexp.Regexp
	cause string
}{
	// Missing namespace pattern: keep this first so a more specific
	// match wins over the generic "not found" message.
	{regexp.MustCompile(`namespaces "[^"]+" not found`), "The destination namespace does not exist. Create it, or enable CreateNamespace=true in the Application's syncOptions so Argo creates it on sync."},
	{regexp.MustCompile(`metadata\.annotations:\s*Too long`), "An annotation on the desired manifest exceeds Kubernetes' 256 KB metadata limit. Switch to server-side apply (Sync options → Server-side apply) or shrink the offending annotation."},
	{regexp.MustCompile(`metadata\.labels:\s*Too long`), "Labels exceed Kubernetes' 64-character-per-key limit. Shorten label keys or values."},
	// Webhook unreachable (backend down) — "failed calling webhook … no
	// endpoints available / connection refused / timeout". A very common apply
	// blocker when a webhook controller (CNPG, cert-manager, Kyverno, …) isn't
	// running. Matched BEFORE the hook patterns so it isn't shadowed, and the
	// \bhook\b word boundaries below stop "webhook" from matching the hook case.
	{regexp.MustCompile(`(?i)(?:failed calling webhook|webhook .*?).*?(?:no endpoints available|connection refused|i/o timeout|context deadline exceeded|no route to host|EOF)`), "Kubernetes couldn't reach an admission/mutating webhook to validate the apply — its backend Service has no ready endpoints or is unreachable. The webhook's controller is likely down; check that Deployment and its Service."},
	// Hook word-boundaried so it can't match the "hook" inside "webhook".
	{regexp.MustCompile(`(?i)\b(presync|postsync|sync(?:fail)?|postdelete|skipdryrun)\b.*?(?:\bhook\b|\bphase\b).*?(?:failed|error)`), "A sync hook failed. Inspect the hook resource (Job/Pod) for events and logs to see why it errored."},
	{regexp.MustCompile(`(?i)\bhook\b.*?\bfailed\b`), "A sync hook failed. Open Activity for the hook's exit reason; the failed hook resource itself usually has events that explain it."},
	{regexp.MustCompile(`admission webhook ".*?" denied the request`), "An admission webhook rejected the apply. Check the webhook's policy or its target server."},
	{regexp.MustCompile(`is forbidden:\s*User`), "RBAC denied this operation. The Argo controller's ServiceAccount lacks the required permissions."},
	{regexp.MustCompile(`already exists`), "A resource with this name already exists in the cluster. It may have been created outside of GitOps or owned by a different application."},
	{regexp.MustCompile(`no matches for kind`), "The CustomResourceDefinition for this kind isn't registered in the cluster. Install or wait for the operator that owns this CRD."},
	{regexp.MustCompile(`(?i)dial tcp.*(?:i/o timeout|connection refused|no route to host)`), "Cluster unreachable from the Argo controller. Check API server connectivity and network policies."},
	{regexp.MustCompile(`field is immutable`), "Tried to change a field Kubernetes treats as immutable. Recreate the resource (delete + reapply) or revert the change."},
	{regexp.MustCompile(`unable to recognize`), "The manifest references an API version the cluster doesn't recognize. Check apiVersion against the installed CRDs."},
	{regexp.MustCompile(`Operation cannot be fulfilled.*the object has been modified`), "The resource was modified concurrently between Argo's read and write. The next sync attempt should resolve it; investigate if it persists."},
}

// ParseArgoOperationError extracts structured facts from an Argo
// operation or Application condition message. Returns a zero ParsedFailure
// for an empty or unrecognized message (the caller still surfaces the raw text).
func ParseArgoOperationError(msg string) ParsedFailure {
	if msg == "" {
		return ParsedFailure{}
	}
	out := ParsedFailure{}
	if strings.Contains(msg, "auto-sync will wipe out all resources") {
		out.Reason = ReasonAutoSyncBlockedEmpty
		out.Summary = "Auto-sync blocked to prevent deleting managed resources"
		out.Cause = "Argo CD blocked auto-sync because its reported render included none of this Application's managed resources."
		out.ActionPrimary = emptyRenderActionPrimary
		out.ActionSecondaryTitle = "If removing all managed resources is intended"
		out.ActionSecondary = []string{
			"To remove this Application: if generated, remove it from the ApplicationSet generator first (otherwise it will be recreated). For a surviving generated child or a plain Application, choose whether managed resources should be deleted or retained, then delete the Application explicitly with the intended cascade choice. Cleanup follows your cascade/resources finalizer choice and Delete=false / Delete=confirm, not Prune options.",
			"To keep an empty Application: set syncPolicy.automated.allowEmpty: true on the Application or its ApplicationSet template. This disables the empty-render guard for all future syncs.",
		}
		out.Action = out.ActionPrimary + " " + strings.Join(out.ActionSecondary, " ")
	}
	for _, p := range argoErrorPatterns {
		if out.Cause == "" && p.match.MatchString(msg) {
			out.Cause = p.cause
			break
		}
	}
	if m := argoAffectedRefRE.FindStringSubmatch(msg); len(m) == 3 {
		if !isHTTPVerb(m[1]) {
			out.AffectedKind = m[1]
			out.AffectedName = m[2]
		}
	}
	if m := argoRetryRE.FindStringSubmatch(msg); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil {
			out.RetryCount = n
			out.Stuck = n >= stuckRetryThreshold
		}
	}
	// Structured remediation: only the missing-namespace pattern offers a
	// one-click fix in v1. Other patterns surface diagnosis-only via Cause.
	if m := argoMissingNamespaceRE.FindStringSubmatch(msg); len(m) == 2 {
		out.RemediationKind = RemediationCreateNamespace
		out.RemediationTarget = m[1]
		out.RemediationHint = "Creates the missing namespace and re-triggers reconciliation."
	}
	// Telemetry: when nothing matched (no Cause, no AffectedRef), log once
	// so operators can grep server logs for "operation errors that escaped
	// the recognizer" and tune the pattern table. The dedup is necessary
	// because the GitOps detail page polls every 2s during a running op —
	// a single unrecognized failure would otherwise spam the log.
	if out.Cause == "" && out.AffectedKind == "" {
		logUnrecognizedOpError(msg)
	}
	return out
}

// WithCreateNamespaceState adjusts a missing-namespace diagnosis for whether the
// Application already enables the CreateNamespace sync option. When it does,
// re-suggesting the option is a dead end, so the Cause drops that suggestion and
// points at why the namespace is still missing instead. A no-op for any other
// diagnosis, or when the option is not set. Call it right after
// ParseArgoOperationError; pass the same createNamespaceSet to
// WithoutLocalRemediation so the remote-destination guidance stays consistent.
func WithCreateNamespaceState(p ParsedFailure, createNamespaceSet bool) ParsedFailure {
	if p.RemediationKind != RemediationCreateNamespace || !createNamespaceSet {
		return p
	}
	p.Cause = fmt.Sprintf("Namespace %q is missing on the destination, but the Application already sets CreateNamespace=true, so adding it again won't help. Argo only auto-creates the Application's destination namespace — the failing resource may target a different namespace, or a manifest may pin its own. Check which namespace the failing resource declares.", p.RemediationTarget)
	return p
}

// WithoutLocalRemediation drops a structured remediation that acts on the
// cluster Radar is connected to. For an Application deploying elsewhere the
// fix belongs on the destination cluster, so it returns the next step to
// state instead. When createNamespaceSet is true the Application already enables
// the option, so the returned action omits the dead-end "add CreateNamespace=true"
// suggestion and points at why the namespace is still missing.
func WithoutLocalRemediation(p ParsedFailure, createNamespaceSet bool) (ParsedFailure, string) {
	if p.RemediationKind != RemediationCreateNamespace {
		return p, ""
	}
	action := fmt.Sprintf("Create namespace %q on the destination cluster, or add the CreateNamespace=true sync option.", p.RemediationTarget)
	if createNamespaceSet {
		action = fmt.Sprintf("Namespace %q is missing on the destination cluster, but the Application already sets CreateNamespace=true. Create it on the destination, or find why it is still missing — the failing resource may target a namespace other than the destination, or a manifest may pin its own.", p.RemediationTarget)
	}
	p.RemediationKind, p.RemediationTarget, p.RemediationHint = "", "", ""
	return p, action
}

// CleanArgoControllerMessage strips transport envelopes from Argo controller
// messages while preserving the original text when no meaningful tail remains.
func CleanArgoControllerMessage(msg string) string {
	original := strings.TrimSpace(msg)
	if original == "" {
		return ""
	}
	cleaned := argoGRPCEnvelopeRE.ReplaceAllString(original, "")
	cleaned = strings.TrimLeft(strings.TrimSpace(cleaned), " :")
	if cleaned == "" {
		return original
	}
	return cleaned
}

func CleanArgoControllerMessageWithRaw(msg string) (cleaned, raw string) {
	original := strings.TrimSpace(msg)
	cleaned = CleanArgoControllerMessage(original)
	if original != "" && cleaned != original {
		raw = original
	}
	return cleaned, raw
}

var unrecognizedOpErrorLogged sync.Map

func logUnrecognizedOpError(msg string) {
	// Truncate at 200 chars: typical Argo error messages are short; outlier
	// stack-trace dumps would otherwise flood the log line.
	key := msg
	if len(key) > 200 {
		key = key[:200]
	}
	if _, loaded := unrecognizedOpErrorLogged.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	log.Printf("[gitops/diagnose] unrecognized argo operation error (no pattern matched): %q", key)
}

func isHTTPVerb(s string) bool {
	switch strings.ToUpper(s) {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		return true
	default:
		return false
	}
}

// ReasonAutoSyncBlockedEmpty names Argo's empty-render auto-sync guard.
const ReasonAutoSyncBlockedEmpty = "AutoSyncBlockedEmpty"

// emptyRenderActionPrimary is shared by AutoSyncBlockedEmpty.ActionPrimary and
// ArgoSyncHazardAction(prunesEverything=true, comparisonFailed=false) so
// cluster Issues deduplicates hazard vs action_primary cleanly while both
// surfaces stay aligned.
const emptyRenderActionPrimary = "Argo CD marked every listed resource for pruning (usually because the source rendered none of them), so a sync with Prune enabled could delete all of them (pruning a rendered Namespace deletes its contents, regardless of their Prune options). Prune=false blocks direct Argo pruning; Prune=confirm requires confirmation. Check the source path, targetRevision, Helm values, and Kustomize or directory include/exclude settings first."

// argoSharedResourceRE matches Argo's SharedResourceWarning message:
// "<Kind>/<name> is part of applications <this app> and <other app>".
var argoSharedResourceRE = regexp.MustCompile(`^\S+ is part of applications \S+ and (\S+)$`)

// argoSharedResourceTrackers returns the other Applications named by Argo
// SharedResourceWarning messages, sorted and deduplicated. Messages in another
// shape contribute nothing.
func argoSharedResourceTrackers(messages []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, msg := range messages {
		m := argoSharedResourceRE.FindStringSubmatch(strings.TrimSpace(msg))
		if len(m) != 2 || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		out = append(out, m[1])
	}
	sort.Strings(out)
	return out
}

func applicationList(names []string) string {
	const maxNamed = 3
	shown := names
	if len(shown) > maxNamed {
		shown = shown[:maxNamed]
	}
	list := strings.Join(shown, ", ")
	if len(names) > maxNamed {
		list += fmt.Sprintf(" and %d more", len(names)-maxNamed)
	}
	if len(names) == 1 {
		return "Application " + list
	}
	return "Applications " + list
}

// ArgoConditionGuidance preserves the complete action and separates the shared-resource move steps.
// appName is the Application as the argocd CLI addresses it; empty omits the command.
func ArgoConditionGuidance(condType, appName string, messages []string) ParsedFailure {
	switch condType {
	case "SharedResourceWarning":
		owner := "the Application that tracks it now"
		if owners := argoSharedResourceTrackers(messages); len(owners) > 0 {
			owner = applicationList(owners)
		}
		return sharedResourceAdvice(owner)
	case "OrphanedResourceWarning":
		if appName != "" {
			return ParsedFailure{Action: orphanedResourceAction(fmt.Sprintf("run \"argocd app resources %s --orphaned\" or ", appName))}
		}
	}
	return ParsedFailure{Action: ActionForCondition(condType)}
}

// ArgoSyncHazardAction replaces "review the diff, then sync" advice when a sync
// would do more than reconcile drift: prune every managed resource, or take
// resources over from another Application. Empty when neither applies. When
// the latest comparison reported an error, the resource list does not establish
// the current render, so the advice asks for a successful comparison first.
func ArgoSyncHazardAction(prunesEverything, comparisonFailed bool, sharedResourceMessages []string) string {
	if prunesEverything && comparisonFailed {
		return "Argo CD marked every listed resource for pruning, but the latest comparison may be incomplete — the resource list may be stale or partial. Resolve any comparison issue and confirm a clean refresh before syncing; if pruning is still proposed on a fresh render, a sync with Prune enabled could delete them (pruning a rendered Namespace deletes its contents, regardless of their Prune options). Prune=false blocks direct Argo pruning; Prune=confirm requires confirmation."
	}
	if prunesEverything {
		return emptyRenderActionPrimary
	}
	if len(sharedResourceMessages) == 0 {
		return ""
	}
	owner := "another Application"
	if owners := argoSharedResourceTrackers(sharedResourceMessages); len(owners) > 0 {
		owner = applicationList(owners)
	}
	return "Resolve shared ownership before syncing: some resources are also tracked by " + owner + ". A successful sync can take over their tracking unless FailOnSharedResource=true is set; while " + owner + " still declares them, its next sync can take tracking back. If they should stay with " + owner + ", remove them from this Application's source before syncing."
}

// Pause the current tracker so it cannot take tracking back before its source
// drops the resource and then prune it. Stopping an operation cannot undo a
// deletion already submitted, and a template edit may not update a live child.
func sharedResourceAdvice(owner string) ParsedFailure {
	out := ParsedFailure{
		ActionPrimary:        "To leave it with " + owner + ", remove it from this Application's source.",
		ActionSecondaryTitle: "To move it to this Application",
		ActionSecondary: []string{
			"Check this Application's sync options for FailOnSharedResource=true — if set, sync refuses takeover. Stop unless taking ownership is intended and allowed.",
			"Note the resource's live UID first.",
			"Note the current auto-sync settings on " + owner + " (including prune and self-heal), then disable auto-sync if it is on. Do not sync " + owner + " manually during the move. If an ApplicationSet or parent Application manages it, disable auto-sync in its template or Git too.",
			"Confirm live auto-sync is off on " + owner + " (ApplicationSet sync policies can block template updates), then finish or terminate any active or retrying operation and confirm none remains (disabling auto-sync does not stop a running sync).",
			"Confirm neither " + owner + " nor the resource is being deleted (if deletion has started, stop and recover).",
			"Sync this Application, then confirm the live resource's tracking metadata names this Application and its UID is unchanged. If tracking did not move, the UID changed, or the resource is deleting, was deleted, or was replaced, stop and recover.",
			"Remove the resource from the source of " + owner + ", then restore the previous auto-sync settings on " + owner + " (including its ApplicationSet template or Git, if changed).",
		},
	}
	out.Action = out.ActionPrimary + " " + out.ActionSecondaryTitle + ": " + strings.Join(out.ActionSecondary, " ")
	return out
}

func orphanedResourceAction(cliHint string) string {
	return "Resources exist in the destination namespace that Argo CD doesn't associate with any Application, and it reports only how many. To see which, " + cliHint + "open the Application in the Argo CD UI and show orphaned resources. Add them to an Application if they should be managed, or configure spec.orphanedResources.ignore on the AppProject; spec.orphanedResources.warn controls whether warnings are emitted."
}

// IsArgoFailedAttemptCondition matches a condition message starting exactly with
// "Failed sync attempt to " or "Failed last sync attempt to " when operationMessage
// is nonblank. It does not compare message bodies or revisions: the caller must
// establish that the condition belongs to the current failed operation.
func IsArgoFailedAttemptCondition(message, operationMessage string) bool {
	return strings.TrimSpace(operationMessage) != "" &&
		(strings.HasPrefix(message, "Failed sync attempt to ") || strings.HasPrefix(message, "Failed last sync attempt to "))
}

// SeverityForConditionType maps an Argo Application status.conditions[].type to
// a neutral severity token ("critical"|"warning"|"info"). Follows Argo's own
// convention: types ending in "Error" are critical, "Warning" types are
// warning except RepeatedResourceWarning (an override can be intentional).
// Everything else is info. `recognized` is false for the info default
// so callers can elide unknown/empty condition types when they carry no
// message.
func SeverityForConditionType(condType string) (token string, recognized bool) {
	switch {
	case condType == "RepeatedResourceWarning":
		return "info", true
	case strings.HasSuffix(condType, "Error"):
		return "critical", true
	case strings.HasSuffix(condType, "Warning"):
		return "warning", true
	default:
		return "info", false
	}
}

// ActionForCondition returns operator-facing guidance for a known Argo
// Application condition type. Empty for unrecognized types.
func ActionForCondition(condType string) string {
	switch condType {
	case "ComparisonError":
		return "Verify the repo URL, branch/tag, and credentials. Check argocd-repo-server logs for fetch errors."
	case "InvalidSpecError":
		return "Fix the Application spec — check destination, source, and project references."
	case "SyncError":
		return "The last sync reported an error. Open the application's sync operation details for the failure, then retry."
	case "OrphanedResourceWarning":
		return orphanedResourceAction("")
	case "RepeatedResourceWarning":
		return "The same resource is rendered more than once by this Application's sources. Argo keeps the last rendered occurrence. Review the rendered manifests and source order, and remove the duplicate if the override is unintended."
	case "ExcludedResourceWarning":
		return "A managed resource is excluded by the Argo controller's resource.exclusions. Adjust controller config or remove the resource."
	case "SharedResourceWarning":
		return sharedResourceAdvice("the Application that tracks it now").Action
	default:
		return ""
	}
}

// ActionForFluxReason maps a Flux condition reason to operator-facing guidance.
func ActionForFluxReason(reason string) string {
	switch reason {
	case "DependencyNotReady":
		return "Inspect the dependency chain in the graph."
	case "ArtifactFailed", "ChartNotReady":
		return "Inspect the Flux source and reconcile it."
	case "BuildFailed":
		return "Check the source path and rendered manifests."
	case "HealthCheckFailed":
		return "Open unhealthy managed resources for events and status."
	case "InstallFailed", "UpgradeFailed", "TestFailed":
		return "Inspect HelmRelease conditions and controller events."
	default:
		return "Review conditions and reconcile after fixing the source of failure."
	}
}
