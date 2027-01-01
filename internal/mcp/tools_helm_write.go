package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/Masterminds/semver/v3"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/redaction"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
)

type manageHelmInput struct {
	Action           string         `json:"action" jsonschema:"install, upgrade, rollback, or uninstall"`
	Namespace        string         `json:"namespace" jsonschema:"release storage namespace (target namespace for install)"`
	Name             string         `json:"name" jsonschema:"Helm release name"`
	Chart            string         `json:"chart,omitempty" jsonschema:"chart name; required for install"`
	Repository       string         `json:"repository,omitempty" jsonschema:"install: required configured repository name, URL or OCI prefix. upgrade: optional configured repository name; must match the release's confirmed saved source"`
	Version          string         `json:"version,omitempty" jsonschema:"exact chart version; required for install (choices: get_helm_chart); upgrade choices: get_helm_release include=versions; omission keeps the stored version only when latest and deployed history agree"`
	DryRun           bool           `json:"dry_run,omitempty" jsonschema:"upgrade or rollback: non-mutating advisory preview (upgrade: same merge and caller lookups; rollback: stored diff, live takeover/retention); default false executes"`
	ExpectedRevision int            `json:"expected_revision,omitempty" jsonschema:"upgrade or rollback: refuse if latest release revision differs; use revision from get_helm_release or currentRevision from preview; not an atomic lock"`
	Values           map[string]any `json:"values,omitempty" jsonschema:"install values or upgrade overrides; merge uses the deployed baseline, not necessarily the latest values read; replace_values=true resets overrides; no redacted output or literal credentials"`
	ReplaceValues    bool           `json:"replace_values,omitempty" jsonschema:"upgrade only: explicitly replace ALL stored overrides with values, including an empty object to reset; default false merges maps and refuses hidden-credential container replacement; true drops omitted overrides, including hidden credentials"`
	Revision         int            `json:"revision,omitempty" jsonschema:"positive target revision; required for rollback; inspect get_helm_release include=history first"`
	Confirm          string         `json:"confirm,omitempty" jsonschema:"uninstall only: omit to preview release resources; pass the reviewed preview token to uninstall (single-use, expires after 5 minutes)"`
}

func (in manageHelmInput) validate() error {
	if len(validation.IsDNS1123Label(in.Namespace)) > 0 {
		return fmt.Errorf("a valid namespace is required")
	}
	if len(validation.IsDNS1123Subdomain(in.Name)) > 0 || len(in.Name) > 53 {
		return fmt.Errorf("a valid Helm release name (at most 53 characters) is required")
	}
	switch in.Action {
	case "install":
		if in.Chart == "" || in.Repository == "" || in.Version == "" {
			return fmt.Errorf("install requires chart, repository and an exact version; list versions with get_helm_chart")
		}
	case "upgrade":
	case "rollback":
		if in.Revision <= 0 {
			return fmt.Errorf("rollback requires a positive revision from get_helm_release include=history")
		}
	case "uninstall":
	default:
		return fmt.Errorf("action must be install, upgrade, rollback, or uninstall")
	}
	if in.Action != "install" && in.Chart != "" {
		return fmt.Errorf("chart is only valid for install")
	}
	if in.Action != "install" && in.Action != "upgrade" && (in.Repository != "" || in.Version != "" || in.Values != nil) {
		return fmt.Errorf("repository, version and values are only valid for install or upgrade")
	}
	if in.Action != "rollback" && in.Revision != 0 {
		return fmt.Errorf("revision is only valid for rollback")
	}
	if in.Action != "uninstall" && in.Confirm != "" {
		return fmt.Errorf("confirm is only valid for uninstall")
	}
	if in.ExpectedRevision < 0 || (in.Action != "upgrade" && in.Action != "rollback" && (in.DryRun || in.ExpectedRevision != 0)) {
		return fmt.Errorf("dry_run and a positive expected_revision are only valid for upgrade or rollback")
	}
	if in.Version != "" {
		if _, err := semver.StrictNewVersion(strings.TrimPrefix(in.Version, "v")); err != nil {
			return fmt.Errorf("version must be an exact chart version, not a range or latest")
		}
	}
	if in.ReplaceValues && (in.Action != "upgrade" || in.Values == nil) {
		return fmt.Errorf("replace_values requires action=upgrade and an explicit values object")
	}
	if in.Values != nil {
		encoded, err := json.Marshal(in.Values)
		if err != nil {
			return fmt.Errorf("invalid values: %w", err)
		}
		if mark := hiddenMark(string(encoded)); mark != "" {
			return fmt.Errorf("values contain %s, which stands for a value that Radar hid from you or shortened; writing it would destroy that value. An upgrade with replace_values=false keeps what you leave out of a map, but replaces a list as a whole, so send every entry of a list that you change. An install, or an upgrade with replace_values=true, would go without what you leave out. If the value has to be sent, the user has to make the change", mark)
		}
	}
	return nil
}

// redactedError masks credential-like text in the error an agent reads (Helm
// render and API errors can echo chart text or values) and keeps the chain so
// typed errors still render as structured results. mask, when set, also masks
// known values; it defaults to pattern masking.
type redactedError struct {
	err  error
	mask func(string) string
}

func (e redactedError) Error() string {
	if e.mask != nil {
		return e.mask(e.err.Error())
	}
	return redaction.RedactSecrets(e.err.Error())
}
func (e redactedError) Unwrap() error { return e.err }

func handleManageHelm(ctx context.Context, req *mcp.CallToolRequest, in manageHelmInput) (*mcp.CallToolResult, any, error) {
	result, out, err := manageHelm(ctx, req, in)
	if err == nil {
		return result, out, nil
	}
	mask := errorMask(in, err)
	// readErrorResult serializes a readError's own message, so redact inside it.
	var re *readError
	if errors.As(err, &re) {
		redacted := *re
		redacted.err = errors.New(mask(re.err.Error()))
		return result, out, &redacted
	}
	return result, out, redactedError{err: err, mask: mask}
}

// errorMask masks the caller's own sensitive values and those err carries from
// the release's revisions, then credential patterns.
func errorMask(in manageHelmInput, err error) func(string) string {
	secrets := map[string]bool{}
	collectSensitiveValues(in.Values, secrets)
	var known *knownValuesError
	if errors.As(err, &known) {
		for secret := range known.secrets {
			secrets[secret] = true
		}
	}
	return func(text string) string { return redaction.RedactSecrets(maskKnownValues(text, secrets)) }
}

// knownValuesError carries the sensitive values stored in the release's
// revisions, so the error an agent reads can mask them: a template's fail or
// required, or an API validation error, can echo a stored password verbatim,
// which pattern masking misses.
type knownValuesError struct {
	err     error
	secrets map[string]bool
}

func (e *knownValuesError) Error() string { return e.err.Error() }
func (e *knownValuesError) Unwrap() error { return e.err }

// refuseFluxManagedRelease keeps ownership protection independent of whether
// the caller may read the controller's namespace and name.
func refuseFluxManagedRelease(detail *helm.HelmReleaseDetail) error {
	if detail.ManagedByFluxHelmRelease != "" {
		return fmt.Errorf("release is managed by Flux HelmRelease %s; change that HelmRelease's source configuration instead", detail.ManagedByFluxHelmRelease)
	}
	if detail.ManagedByFlux {
		return fmt.Errorf("release is managed by Flux, so Radar won't change it with Helm. The owning HelmRelease's namespace is unreadable or access couldn't be checked; change the release through Flux")
	}
	return nil
}

// storedSensitiveValues reads every stored revision's values as the caller,
// through the client the call is pinned to, and returns their sensitive values.
func storedSensitiveValues(ctx context.Context, client *helm.Client, in manageHelmInput, user *pkgauth.User) map[string]bool {
	secrets := map[string]bool{}
	if detail, readErr := client.GetReleaseAsUser(ctx, in.Namespace, in.Name, user, nil); readErr == nil {
		for _, revision := range detail.History {
			if v, readErr := client.GetValuesRevisionAsUser(ctx, in.Namespace, in.Name, true, revision.Revision, user); readErr == nil {
				collectSensitiveValues(v.UserSupplied, secrets)
				collectSensitiveValues(v.Computed, secrets)
			}
		}
	}
	return secrets
}

// minMaskedValueLength skips values so short that masking them would mangle
// ordinary words in the message.
const minMaskedValueLength = 4

// maskKnownValues replaces each known value in one pass, longest first, so a
// replacement never matches inside an earlier one.
func maskKnownValues(text string, secrets map[string]bool) string {
	forms := map[string]bool{}
	for secret := range secrets {
		if len(secret) < minMaskedValueLength {
			continue
		}
		forms[secret] = true
		// Kubernetes validation errors quote values with %q, and JSON bodies
		// escape them, so a value with quotes, backslashes or newlines appears
		// escaped in the message.
		forms[strings.Trim(strconv.Quote(secret), `"`)] = true
		if encoded, err := json.Marshal(secret); err == nil {
			forms[strings.Trim(string(encoded), `"`)] = true
		}
	}
	ordered := make([]string, 0, len(forms))
	for form := range forms {
		ordered = append(ordered, form)
	}
	if len(ordered) == 0 {
		return text
	}
	sort.Slice(ordered, func(i, j int) bool { return len(ordered[i]) > len(ordered[j]) })
	pairs := make([]string, 0, 2*len(ordered))
	for _, secret := range ordered {
		pairs = append(pairs, secret, "[REDACTED]")
	}
	return strings.NewReplacer(pairs...).Replace(text)
}

func manageHelm(ctx context.Context, _ *mcp.CallToolRequest, in manageHelmInput) (_ *mcp.CallToolResult, _ any, err error) {
	r := (&http.Request{Method: http.MethodPost, URL: &url.URL{Path: "/mcp"}}).WithContext(ctx)
	audit := auth.AuditActionDetails{Action: "helm_" + in.Action, Kind: "HelmRelease", Namespace: in.Namespace, Name: in.Name, Source: "mcp", Outcome: "refused"}
	defer func() { auth.AuditLogAction(r, audit) }()
	if err := in.validate(); err != nil {
		return nil, nil, err
	}
	if err := requireConnected(); err != nil {
		return nil, nil, err
	}
	operation := k8s.OperationContext()
	admission, err := k8s.CaptureServingConnection()
	if err != nil {
		return nil, nil, fmt.Errorf("nothing was changed: %w; retry after reconnecting", err)
	}
	ctx = admission.Bind(ctx)
	ctx = context.WithValue(ctx, confirmationContextKey{}, admission.ID())
	var confirmed *mutationConfirmation
	if in.Confirm != "" {
		confirmed, err = verifyMutationConfirmation(ctx, "uninstall_helm", in.Confirm)
		if err != nil {
			var mismatch *confirmationMismatch
			if errors.As(err, &mismatch) && mismatch.contextChanged {
				return nil, nil, fmt.Errorf("Radar's cluster connection changed since the preview; nothing was uninstalled. Check the current cluster, then omit confirm and review a fresh preview")
			}
			return nil, nil, fmt.Errorf("uninstall confirmation rejected; omit confirm and review a fresh preview")
		}
	}
	if _, err := helm.CheckWritePermission(ctx, in.Namespace); err != nil {
		return nil, nil, err
	}
	if admission.Connection().Config() == nil || operation.Err() != nil {
		return nil, nil, fmt.Errorf("cluster connection changed or is unavailable; retry after reconnecting")
	}
	// Pin every read and write in this call to the same cluster, even if the
	// local operator switches contexts while Helm downloads a chart.
	client := helm.GetClient(ctx)
	if client == nil {
		return nil, nil, fmt.Errorf("Helm client not initialized")
	}
	user := userFromContext(ctx)
	if in.Action != "install" {
		detail, err := client.GetReleaseAsUser(ctx, in.Namespace, in.Name, user, mcpHelmObjectScope(ctx, ""))
		if err != nil {
			return nil, nil, fmt.Errorf("read release before %s: %w", in.Action, err)
		}
		if operation.Err() != nil {
			return nil, nil, fmt.Errorf("cluster connection changed during release lookup; retry on the intended cluster")
		}
		status := release.Status(detail.Status)
		if status.IsPending() || status == release.StatusUninstalling {
			return nil, nil, fmt.Errorf("release is %s; wait for the active Helm operation, or ask an operator to recover a stranded release before retrying", detail.Status)
		}
		if err := refuseFluxManagedRelease(detail); err != nil {
			return nil, nil, err
		}
		if err := refuseControllerManagedRelease(in.Action, detail); err != nil {
			return nil, nil, err
		}
		if in.Action == "uninstall" {
			bindingBytes, err := json.Marshal(struct {
				Namespace, Name string
				Revision        int
				Updated         any
				Status          string
			}{in.Namespace, in.Name, detail.Revision, detail.Updated, detail.Status})
			if err != nil {
				return nil, nil, err
			}
			binding := string(bindingBytes)
			if in.Confirm != "" {
				if confirmed.Target != binding {
					return nil, nil, fmt.Errorf("release changed since the preview; omit confirm and review a new preview")
				}
			} else {
				preview, err := client.UninstallPreviewAsUser(ctx, in.Namespace, in.Name, user)
				if err != nil {
					return nil, nil, fmt.Errorf("read release for the uninstall preview: %w", err)
				}
				if preview.Revision != detail.Revision {
					return nil, nil, fmt.Errorf("release changed while preparing the preview; preview again")
				}
				token, err := issueMutationConfirmation(ctx, "uninstall_helm", binding)
				if err != nil {
					return nil, nil, err
				}
				audit.Outcome = "preview"
				return helmUninstallPreviewResult(in, detail.Status, token, preview)
			}
		}
	}
	// Uninstall can purge history before Helm returns an error, so capture the
	// values needed to redact that error while the revisions still exist.
	var uninstallSecrets map[string]bool
	if confirmed != nil {
		uninstallSecrets = storedSensitiveValues(ctx, client, in, user)
	}
	if operation.Err() != nil {
		return nil, nil, fmt.Errorf("cluster connection changed; retry on the intended cluster")
	}
	if confirmed != nil {
		if err := confirmed.consumeForUninstall(ctx); err != nil {
			return nil, nil, err
		}
	}
	audit.Outcome = "failed_or_unconfirmed"
	defer func() {
		if err == nil {
			return
		}
		secrets := uninstallSecrets
		if secrets == nil {
			secrets = storedSensitiveValues(ctx, client, in, user)
		}
		err = &knownValuesError{err: err, secrets: secrets}
	}()
	var upgrade *helm.MCPUpgradeResult
	var rollback *helm.MCPRollbackResult
	switch helmActionIDs[in.Action] {
	case resourceactions.ActionHelmInstall:
		_, err = client.InstallFreshAsUser(ctx, &helm.InstallRequest{ReleaseName: in.Name, Namespace: in.Namespace, ChartName: in.Chart, Repository: in.Repository, Version: in.Version, Values: in.Values}, user)
	case resourceactions.ActionHelmUpgrade:
		upgrade, err = client.UpgradeForMCPAsUser(ctx, helm.MCPUpgradeRequest{Namespace: in.Namespace, Name: in.Name, Version: in.Version, Repository: in.Repository, Values: in.Values, ReplaceValues: in.ReplaceValues, DryRun: in.DryRun, ExpectedRevision: in.ExpectedRevision}, user)
	case resourceactions.ActionHelmRollback:
		rollback, err = client.RollbackForMCPAsUser(ctx, helm.MCPRollbackRequest{Namespace: in.Namespace, Name: in.Name, Revision: in.Revision, ExpectedRevision: in.ExpectedRevision, DryRun: in.DryRun}, user)
	case resourceactions.ActionHelmUninstall:
		err = client.UninstallAsUser(ctx, in.Namespace, in.Name, user)
	}
	if err != nil {
		var preflight *helm.OperationPreflightError
		refused := errors.As(err, &preflight)
		switch {
		case refused:
			audit.Outcome = "refused"
		case in.DryRun:
			audit.Outcome = "failed" // a preview changes nothing
		}
		var history *helm.ReleaseHistoryError
		if errors.As(err, &history) {
			if history.Status == string(release.StatusFailed) || history.Status == string(release.StatusSuperseded) {
				return nil, nil, fmt.Errorf("%w; inspect get_helm_release include=history,values, then use action=upgrade with reviewed overrides if the stored chart and source are usable; install never recovers existing history", err)
			}
			return nil, nil, fmt.Errorf("%w; use a new release name or ask an operator to recover retained history; upgrade cannot reinstall an uninstalled release", err)
		}
		if !in.DryRun && (in.Action == "upgrade" || in.Action == "rollback") && errors.Is(err, driver.ErrReleaseExists) {
			// Helm stores the new revision before touching resources, so losing
			// that race to another writer leaves the release unchanged.
			audit.Outcome = "refused"
			return nil, nil, fmt.Errorf("Helm %s refused before applying changes: another operation stored the next revision of this release first (%w); inspect get_helm_release, then retry only if the change is still wanted", in.Action, err)
		}
		if in.Version != "" && helm.ChartVersionUnavailable(err) {
			// A wrong version only says it is missing; point at the real choices.
			lister := "get_helm_release include=versions"
			if in.Action == "install" {
				lister = "get_helm_chart"
			}
			err = fmt.Errorf("%w; if version %s may not exist, list exact versions with %s", err, in.Version, lister)
		}
		if (refused || in.DryRun) && helm.SourceTimedOut(err) {
			outcome := "refused before applying changes"
			if in.DryRun {
				outcome = "preview failed without applying changes"
			}
			return nil, nil, fmt.Errorf("Helm %s %s: %w; the chart source didn't respond in time (a large index, or a source throttling parallel downloads): retry in a minute", in.Action, outcome, err)
		}
		if in.DryRun && in.Action == "rollback" {
			return nil, nil, fmt.Errorf("Helm rollback preview failed without applying changes: %w; inspect get_helm_release include=history", err)
		}
		if in.DryRun {
			return nil, nil, fmt.Errorf("Helm upgrade preview failed without applying changes: %w; inspect get_helm_release; for source errors ask the Radar configuration owner to configure and confirm the release source", err)
		}
		if refused && in.Action == "rollback" {
			return nil, nil, fmt.Errorf("Helm rollback refused before applying changes: %w; inspect get_helm_release include=history", err)
		}
		if refused {
			return nil, nil, fmt.Errorf("Helm %s refused before applying changes: %w; inspect get_helm_release; for source errors ask the Radar configuration owner to configure and confirm the release source", in.Action, err)
		}
		var incomplete *helm.UninstallIncompleteError
		if errors.As(err, &incomplete) {
			return nil, nil, uninstallIncompleteForAgent(incomplete, err)
		}
		if in.Action == "uninstall" && uninstallPurgedDespiteError(ctx, client, in, user) {
			return nil, nil, fmt.Errorf("Helm uninstall removed the release and purged its history, then reported errors from a later step such as a post-delete hook: %w; the release can't be rolled back; resource deletion may still be in progress (finalizers), so check for leftover release and hook resources and external cleanup", err)
		}
		if in.Action == "uninstall" || in.Action == "rollback" {
			return nil, nil, fmt.Errorf("Helm %s failed: %w; inspect get_helm_release before retrying because the operation may have partially changed the release", in.Action, err)
		}
		return nil, nil, fmt.Errorf("Helm %s failed: %w; for source errors ask the Radar configuration owner to configure the source and confirm it for this release; inspect get_helm_release before retrying because the operation may have partially changed the release", in.Action, err)
	}
	if in.DryRun && rollback != nil {
		audit.Outcome = "preview"
		return helmRollbackPreviewResult(in, rollback)
	}
	if in.DryRun {
		audit.Outcome = "preview"
		return helmUpgradePreviewResult(in, upgrade)
	}
	audit.Outcome = "completed"
	message := "Helm operation completed. Use get_helm_release and wait_for to verify workload readiness; completion does not prove application behavior."
	if in.Action == "uninstall" {
		message = "Helm uninstall completed. Inspect retained resources and hooks; use wait_for condition=deleted for workloads expected to disappear. A missing Helm release alone does not prove all resources or data were deleted."
	}
	result := map[string]any{"action": in.Action, "state": "completed", "namespace": in.Namespace, "name": in.Name, "message": message}
	if upgrade != nil {
		result["chartVersion"], result["revision"], result["baselineRevision"] = upgrade.ChartVersion, upgrade.Revision, upgrade.BaselineRevision
	}
	if rollback != nil {
		result["chartVersion"], result["revision"], result["targetRevision"] = rollback.ChartVersion, rollback.Revision, rollback.TargetRevision
	}
	return toJSONResult(result)
}

func helmUpgradePreviewResult(in manageHelmInput, preview *helm.MCPUpgradeResult) (*mcp.CallToolResult, any, error) {
	result := map[string]any{"action": "upgrade", "state": "preview", "namespace": in.Namespace, "name": in.Name,
		"chartVersion": preview.ChartVersion, "currentRevision": preview.Revision - 1, "baselineRevision": preview.BaselineRevision,
		"valuesRedacted": true, "parseErrors": preview.ParseErrors,
		"message": "Advisory preview only; nothing was applied. Values compare stored overrides after merging, not all chart defaults; hidden changes may be redacted. Resource identities compare release manifests, exclude hooks and are incomplete when parsing or output is truncated; removal does not guarantee deletion (retention policies apply). Rendering uses caller-authorized lookups; hooks, admission, future lookups/random values and readiness are not verified. To execute, set dry_run=false with the same inputs and expected_revision=currentRevision. This precondition is not a lock against other writers."}
	buf := &cappedBuffer{limit: 16 * 1024}
	_, _ = buf.Write([]byte(preview.ValuesDiff))
	addTruncation(result, "valuesDiff", buf)
	for key, refs := range map[string][]helm.ResourceRef{"added": preview.Added, "changed": preview.Changed, "removed": preview.Removed} {
		addCappedList(result, key, refs)
	}
	return toJSONResult(result)
}

// addCappedList sets key to at most 100 items with keyCount and keyTruncated.
func addCappedList[T any](result map[string]any, key string, items []T) {
	result[key+"Count"] = len(items)
	result[key+"Truncated"] = len(items) > 100
	if len(items) > 100 {
		items = items[:100]
	}
	if items == nil {
		items = []T{}
	}
	result[key] = items
}

func helmRollbackPreviewResult(in manageHelmInput, preview *helm.MCPRollbackResult) (*mcp.CallToolResult, any, error) {
	result := map[string]any{"action": "rollback", "state": "preview", "namespace": in.Namespace, "name": in.Name,
		"targetRevision": preview.TargetRevision, "chartVersion": preview.ChartVersion, "currentRevision": preview.BaselineRevision,
		"valuesRedacted": true, "parseErrors": preview.ParseErrors, "liveChecked": preview.Live.Checked, "rollbackHooks": preview.Hooks,
		"message": "Advisory preview only; nothing was applied. Rollback re-applies the target revision's stored manifest and values without re-rendering; added/changed/removed compare stored manifests and exclude hooks. rollbackHooks run on execute (a failing pre-rollback hook stops the rollback); their contents aren't enumerated. takeovers exist live but aren't recorded as this release's (owner names another release; empty means no Helm owner recorded): rollback overwrites and claims them with no ownership check, so name each takeover to the user and get approval for it specifically before executing; a general go-ahead doesn't cover claiming another release's objects. kept is the part of removed that Helm leaves because the live resource-policy is keep; the rest of removed is deleted, except objects in liveUnknown, which could not be read as you, so their ownership and retention are unknown. To execute, set dry_run=false with the same revision and expected_revision=currentRevision. This precondition is not a lock against other writers."}
	buf := &cappedBuffer{limit: 16 * 1024}
	_, _ = buf.Write([]byte(preview.ValuesDiff))
	addTruncation(result, "valuesDiff", buf)
	for key, refs := range map[string][]helm.ResourceRef{"added": preview.Added, "changed": preview.Changed, "removed": preview.Removed, "kept": preview.Live.Kept, "liveUnknown": preview.Live.Unknown} {
		addCappedList(result, key, refs)
	}
	addCappedList(result, "takeovers", preview.Live.Takeovers)
	return toJSONResult(result)
}

// uninstallPurgedDespiteError reports whether a failed uninstall still removed
// the release: Helm purges history after deleting resources even when a later
// post-delete hook fails, and returns that hook's error.
func uninstallPurgedDespiteError(ctx context.Context, client *helm.Client, in manageHelmInput, user *pkgauth.User) bool {
	_, err := client.GetReleaseAsUser(ctx, in.Namespace, in.Name, user, nil)
	return errors.Is(err, driver.ErrReleaseNotFound)
}

// uninstallIncompleteForAgent says what an uninstall that couldn't delete every
// resource left behind, and who can finish it: this tool refuses a release that
// is uninstalling.
func uninstallIncompleteForAgent(incomplete *helm.UninstallIncompleteError, err error) error {
	outcome := "No resource of the release was deleted, but pre-delete hooks may have run"
	if others := incomplete.Requested - len(incomplete.Failures); others > 0 {
		outcome = fmt.Sprintf("The other %d are deleted or being deleted", others)
	} else if incomplete.Requested > 0 {
		outcome = "Kubernetes refused every deletion"
		if !incomplete.Refused() {
			outcome = "No deletion was confirmed, so check which resources are left"
		}
	}
	return fmt.Errorf("Helm %w. %s. The release and its history are still stored, normally as uninstalling, and manage_helm refuses a release in that state. To finish, fix the cause, then have someone allowed to delete every resource uninstall again in Radar's UI or with the Helm CLI. Deleting a refused resource by hand isn't enough: Kubernetes refuses a caller without permission even when the object is gone", err, outcome)
}

func helmUninstallPreviewResult(in manageHelmInput, status, token string, preview *helm.MCPUninstallPreview) (*mcp.CallToolResult, any, error) {
	message := fmt.Sprintf("%sRelease status: %s. resources are deleted; kept are left in place by helm.sh/resource-policy; deleteHooks run, each removed per its deletePolicies. A failing pre-delete hook stops the uninstall before anything is deleted; a failing post-delete hook doesn't, and history is still purged. If Kubernetes refuses to delete a resource, Helm still tries the others, then stops and keeps the history; otherwise the history is purged, so the release can't be rolled back afterwards, and deletion itself can still be in progress. Resources created by controllers, PVCs from StatefulSet templates and external data aren't listed; hook contents aren't enumerated. Review, then call again with confirm if the uninstall should go ahead.", uninstallAccessSummary(preview), status)
	if preview.HistoryOnly {
		message = "The release is already uninstalled with its history kept. Uninstall only purges the stored history: no hooks run and no resources are deleted. Review, then call again with confirm."
	}
	result := map[string]any{"action": "uninstall", "state": "preview", "namespace": in.Namespace, "name": in.Name, "revision": preview.Revision, "confirm": token,
		"historyOnly": preview.HistoryOnly, "parseErrors": preview.ParseErrors, "deleteHooks": preview.Hooks, "message": message}
	addCappedList(result, "resources", preview.Delete)
	addCappedList(result, "kept", preview.Kept)
	addCappedList(result, "cannotDelete", preview.CannotDelete)
	addCappedList(result, "unknownKind", preview.UnknownKind)
	addCappedList(result, "deleteUnchecked", preview.Unchecked)
	return toJSONResult(result)
}

// uninstallAccessSummary puts what would stop the uninstall first in the
// preview's message.
func uninstallAccessSummary(preview *helm.MCPUninstallPreview) string {
	if len(preview.Delete) == 0 {
		return ""
	}
	var out strings.Builder
	if n := len(preview.UnknownKind); n > 0 {
		fmt.Fprintf(&out, "WARNING: Helm can't currently find the kind and API version of %d of the resources in the cluster (unknownKind), usually because the CRD was removed. If that's still so when the uninstall runs, it fails without deleting any resource, though pre-delete hooks run. Fix that before confirming. ", n)
	}
	if n := len(preview.CannotDelete); n > 0 {
		fmt.Fprintf(&out, "WARNING: this caller may not delete %d of the %d resources (cannotDelete), so the uninstall can't finish. ", n, len(preview.Delete))
		if len(preview.UnknownKind) == 0 && n < len(preview.Delete) {
			out.WriteString("Helm would still try to delete the others, then stop, which can leave the release half removed. Tell the user and don't confirm unless they accept that; otherwise get the permission first or have someone who has it uninstall. ")
		}
	}
	if n := len(preview.Unchecked); n > 0 {
		fmt.Fprintf(&out, "Permission to delete %d of the %d resources couldn't be checked (deleteUnchecked). ", n, len(preview.Delete))
	}
	if n := preview.ParseErrors; n > 0 {
		fmt.Fprintf(&out, "%d documents in the release's manifest couldn't be read (parseErrors), so what they hold isn't listed or checked. ", n)
	}
	if out.Len() == 0 {
		return "No missing delete permission was found for the resources; admission policies, hooks and Helm's own release Secrets weren't checked. "
	}
	return out.String()
}

// refuseControllerManagedRelease refuses a write to a release a controller
// other than Flux installs, naming it only when the caller can read it.
func refuseControllerManagedRelease(action string, detail *helm.HelmReleaseDetail) error {
	if c := detail.Controller; c != nil && c.Tool != "flux" {
		return controllerRefusal(action, c)
	}
	if detail.Controller == nil && detail.ManagedByK3s {
		return fmt.Errorf("release is managed by the k3s/RKE2 helm-controller, so Radar won't change it with Helm: a change made here is overwritten when its install Job reruns. The owning HelmChart's namespace is unreadable or access couldn't be checked; change the release through its HelmChart")
	}
	return nil
}

// controllerRefusal says where a release's controller wants the change made.
func controllerRefusal(action string, c *helm.ReleaseController) error {
	owner := fmt.Sprintf("release is managed by %s %s %s", c.Tool, c.Kind, c.Ref())
	switch {
	case action == "uninstall" && c.Addon != "":
		return fmt.Errorf("%s, which k3s applies from the server manifest %q and re-applies if deleted; to remove it, start the k3s servers with --disable %s", owner, c.Addon, c.Addon)
	case action == "uninstall":
		return fmt.Errorf("%s; delete the %s instead (it would reinstall the release)", owner, c.Kind)
	case c.ValuesRef != nil && c.ValuesRef.Exists != nil && *c.ValuesRef.Exists:
		return fmt.Errorf("%s; change its values in %s %s/%s instead", owner, c.ValuesRef.Kind, c.ValuesRef.Namespace, c.ValuesRef.Name)
	case c.ValuesRef != nil && c.ValuesRef.Exists != nil:
		return fmt.Errorf("%s; create a %s %s/%s to change its values instead", owner, c.ValuesRef.Kind, c.ValuesRef.Namespace, c.ValuesRef.Name)
	case c.ValuesRef != nil:
		return fmt.Errorf("%s; change its values in %s %s/%s instead (create it if it does not exist)", owner, c.ValuesRef.Kind, c.ValuesRef.Namespace, c.ValuesRef.Name)
	}
	return fmt.Errorf("%s; change it through that %s instead", owner, c.Kind)
}
