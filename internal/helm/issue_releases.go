package helm

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/helmhistory"
	"github.com/skyhook-io/radar/pkg/issuesapi"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/release"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/metadata"
)

// issueStatuses are the statuses a release's newest revision must have for
// helmhistory.Analyze to report a live operation, which is the only operation
// a Helm issue is raised from. Any other newest revision raises no issue.
var issueStatuses = map[string]bool{
	release.StatusFailed.String():          true,
	release.StatusPendingInstall.String():  true,
	release.StatusPendingUpgrade.String():  true,
	release.StatusPendingRollback.String(): true,
	release.StatusUninstalling.String():    true,
}

// issueReleaseNamesPerList bounds the length of one `name in (...)` selector.
const issueReleaseNamesPerList = 100

var secretsResource = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

// ListIssueReleasesAcrossNamespaces returns the releases that issue detection
// needs, under the same namespace and permission rules as
// ListReleasesAcrossNamespaces, without per-release resource health.
//
// Helm labels every release Secret with the release name, revision and
// status. Those labels are read first, without the encoded releases, and only
// releases whose newest revision is failed or pending are read in full, along
// with any release sharing their name in the same read so revisions are
// grouped exactly as a full read groups them. Every other release is left
// out: it cannot raise an issue.
//
// Unlike ListReleasesAcrossNamespaces, a namespace whose read fails does not
// discard the others: their releases come back with a *PartialReadError.
func (c *Client) ListIssueReleasesAcrossNamespaces(ctx context.Context, namespaces []string, user *pkgauth.User) ([]HelmRelease, error) {
	c, ctx = c.capture(ctx)
	if namespaces != nil && len(namespaces) == 0 {
		return []HelmRelease{}, nil
	}
	client, labelsClient, err := c.issueStorageClients(user)
	if err != nil {
		return nil, err
	}
	return c.memo().listIssueReleasesWithClients(ctx, client, labelsClient, namespaces)
}

// IssueReadDenied reports whether a failed ListIssueReleasesAcrossNamespaces
// was Kubernetes refusing the caller's release Secret list. A 401 is not: it
// is Radar's own credentials failing. Neither is Radar's ServiceAccount being
// refused impersonation of the caller.
func IssueReadDenied(err error) bool {
	return ReleaseReadDeniedForCaller(err)
}

// ReleaseReadDeniedForCaller reports whether err is Kubernetes refusing the
// caller's own read of release storage, as opposed to a failure of Radar's
// access: rejected credentials (401), or a ServiceAccount without the
// impersonate permission, which refuses every user the same way. Radar's own
// refusal of a request without a user token isn't either: the caller's RBAC
// was never asked.
func ReleaseReadDeniedForCaller(err error) bool {
	return err != nil && isReleaseReadForbidden(err) && !isImpersonationDenied(err) && !k8s.IsUserTokenRequired(err.Error())
}

// isImpersonationDenied matches the API server refusing Radar's identity
// permission to impersonate the caller ("... cannot impersonate resource
// \"users\" ..."). The request never reached the caller's own RBAC.
func issueReadReason(err error) issuesapi.UncheckedReason {
	if isImpersonationDenied(err) {
		return issuesapi.UncheckedReasonCollectorAccessDenied
	}
	return issuesapi.UncheckedReasonReadFailed
}

func isImpersonationDenied(err error) bool {
	return err != nil && strings.Contains(err.Error(), "cannot impersonate")
}

// IssueReadUnchecked reports what a failed ListIssueReleasesAcrossNamespaces
// leaves unchecked, if anything. A caller denied all of it gets no Helm issues,
// and is told, because the Helm view still lists releases for them and "no
// issues" would otherwise read as those releases being fine. A caller that left
// leaves nothing unchecked, since nobody gets the answer. Radar's own request
// deadline does: the caller is still waiting. A *PartialReadError names the
// namespaces that failed; the releases returned with it are still valid.
func IssueReadUnchecked(ctx context.Context, err error) (issuesapi.UncheckedSource, bool) {
	if err == nil || errors.Is(ctx.Err(), context.Canceled) {
		return issuesapi.UncheckedSource{}, false
	}
	// A partial read comes first: it wraps the first namespace's error, which
	// can itself be a denial, and it names only the namespaces that failed.
	var partial *PartialReadError
	if errors.As(err, &partial) {
		unchecked := issuesapi.UncheckedSource{Source: issuesapi.UncheckedSourceHelm, Reason: uncheckedReason(partial.Err)}
		unchecked.Namespaces = slices.Clone(partial.Namespaces)
		slices.Sort(unchecked.Namespaces)
		for _, e := range partial.Errs {
			unchecked.Reason = sharedReason(unchecked.Reason, uncheckedReason(e))
		}
		return unchecked, true
	}
	unchecked := issuesapi.UncheckedSource{Source: issuesapi.UncheckedSourceHelm, Reason: uncheckedReason(err)}
	// Radar refuses only its own namespace, so the entry covers nothing else.
	if own := k8s.ProtectedNamespace(); own != "" && unchecked.Reason == issuesapi.UncheckedReasonNamespaceProtected {
		unchecked.Namespaces = []string{own}
	}
	return unchecked, true
}

// sharedReason is the reason for an entry covering namespaces unread for a and
// for b. A specific one is only honest when every namespace shares it. Radar's
// protected namespace doesn't count: SplitProtected gives it its own entry.
func sharedReason(a, b issuesapi.UncheckedReason) issuesapi.UncheckedReason {
	switch {
	case a == b, b == issuesapi.UncheckedReasonNamespaceProtected:
		return a
	case a == issuesapi.UncheckedReasonNamespaceProtected:
		return b
	}
	return issuesapi.UncheckedReasonReadFailed
}

// SplitProtected moves Radar's protected namespace out of an entry it shares
// with namespaces that are unread for another reason, so that reason isn't
// given for it, and a limit everyone has isn't counted as a failure.
func SplitProtected(unchecked issuesapi.UncheckedSource) []issuesapi.UncheckedSource {
	own := k8s.ProtectedNamespace()
	if own == "" || len(unchecked.Namespaces) < 2 || !slices.Contains(unchecked.Namespaces, own) {
		return []issuesapi.UncheckedSource{unchecked}
	}
	unchecked.Namespaces = slices.DeleteFunc(slices.Clone(unchecked.Namespaces), func(ns string) bool { return ns == own })
	return []issuesapi.UncheckedSource{unchecked, {
		Source: unchecked.Source, Reason: issuesapi.UncheckedReasonNamespaceProtected, Namespaces: []string{own},
	}}
}

func uncheckedReason(err error) issuesapi.UncheckedReason {
	if err != nil && k8s.IsBlockedRefusal(err.Error()) {
		return issuesapi.UncheckedReasonNamespaceProtected
	}
	if errors.Is(err, k8s.ErrSecretCollectionDisabled) {
		return issuesapi.UncheckedReasonCollectionDisabledByPolicy
	}
	if ReleaseReadDeniedForCaller(err) {
		return issuesapi.UncheckedReasonCallerAccessDenied
	}
	return issueReadReason(err)
}

// AddUnreadNamespaces adds to an Issues read's unchecked entry the namespaces
// the read never tried: the storage scope left them out because the caller
// can't list Secrets there (checked) or because that check went unanswered
// (not checked). A read that already left everything unchecked stays so, with
// the generic reason if the two reasons differ.
func AddUnreadNamespaces(unchecked issuesapi.UncheckedSource, incomplete bool, unread []string, checked bool) (issuesapi.UncheckedSource, bool) {
	// Collection disabled by policy leaves every namespace unchecked for the
	// same reason, the unread ones included.
	if incomplete && unchecked.Reason == issuesapi.UncheckedReasonCollectionDisabledByPolicy {
		return unchecked, incomplete
	}
	// A refusal can't be blamed on the caller when a check behind the storage
	// scope went unanswered: the namespaces it would have allowed were never
	// read. That holds even when the scope left nothing out, as when no check
	// succeeded and the read fell back to one cluster-wide list.
	if !checked && incomplete && unchecked.Reason == issuesapi.UncheckedReasonCallerAccessDenied {
		unchecked.Reason = issuesapi.UncheckedReasonReadFailed
	}
	if len(unread) == 0 {
		return unchecked, incomplete
	}
	reason := issuesapi.UncheckedReasonCallerAccessDenied
	if !checked {
		reason = issuesapi.UncheckedReasonReadFailed
	} else if len(unread) == 1 && unread[0] != "" && unread[0] == k8s.ProtectedNamespace() {
		reason = issuesapi.UncheckedReasonNamespaceProtected
	}
	if !incomplete {
		namespaces := slices.Clone(unread)
		slices.Sort(namespaces)
		return issuesapi.UncheckedSource{Source: issuesapi.UncheckedSourceHelm, Reason: reason, Namespaces: namespaces}, true
	}
	unchecked.Reason = sharedReason(unchecked.Reason, reason)
	if len(unchecked.Namespaces) == 0 {
		return unchecked, true
	}
	unchecked.Namespaces = append(slices.Clone(unchecked.Namespaces), unread...)
	slices.Sort(unchecked.Namespaces)
	unchecked.Namespaces = slices.Compact(unchecked.Namespaces)
	return unchecked, true
}

var (
	issueReadDeniedLogged  sync.Map
	issueReadFailureLogged sync.Map
)

// ReportIssueRead classifies the outcome of ListIssueReleasesAcrossNamespaces
// for the issue stream and logs a failure once per identity and failure class
// rather than once per poll: open tabs and the alerts worker poll this
// constantly. A successful read clears only the failure log for that identity
// and namespace scope, so a success elsewhere (another user, or the same user
// viewing other namespaces) can't make an ongoing failure log again, while a
// failure that comes back after recovering is logged again. A denial is
// logged once per identity.
func ReportIssueRead(ctx context.Context, err error, username string, groups []string, namespaces []string) (issuesapi.UncheckedSource, bool) {
	scope := slices.Clone(namespaces)
	slices.Sort(scope)
	readKey := pkgauth.IdentityCacheKey(username, groups) + "\x00" + strings.Join(scope, ",") + "\x00"
	if err == nil {
		issueReadFailureLogged.Range(func(k, _ any) bool {
			if key, _ := k.(string); strings.HasPrefix(key, readKey) {
				issueReadFailureLogged.Delete(k)
			}
			return true
		})
		return issuesapi.UncheckedSource{}, false
	}
	unchecked, ok := IssueReadUnchecked(ctx, err)
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		// The caller went away; nobody is left to tell.
	case unchecked.Reason == issuesapi.UncheckedReasonCollectionDisabledByPolicy, unchecked.Reason == issuesapi.UncheckedReasonNamespaceProtected:
		// A setting, logged once at startup, not a failure to log per poll.
	case unchecked.Reason == issuesapi.UncheckedReasonCallerAccessDenied:
		if _, seen := issueReadDeniedLogged.LoadOrStore(pkgauth.IdentityCacheKey(username, groups), struct{}{}); !seen {
			// Without this a cluster with no Secret-read binding would drop
			// Helm alerts with no trace anywhere.
			log.Printf("[issues] Helm release issues omitted for %q: Kubernetes denied listing release Secrets", username)
		}
	default:
		if _, seen := issueReadFailureLogged.LoadOrStore(readKey+issueReadFailureClass(err), struct{}{}); !seen {
			log.Printf("[issues] Helm releases couldn't be checked for issues (logged once until a read succeeds): %v", err)
		}
	}
	return unchecked, ok
}

func issueReadFailureClass(err error) string {
	partial := ""
	var p *PartialReadError
	if errors.As(err, &p) {
		partial = "partial:"
	}
	switch {
	case isImpersonationDenied(err):
		return partial + "impersonation"
	case apierrors.IsUnauthorized(err):
		return partial + "unauthorized"
	case errors.Is(err, context.DeadlineExceeded):
		return partial + "deadline"
	default:
		return partial + "other"
	}
}

// Only a caller denial skips a namespace here. Any other failure is recorded
// against its namespace, and the rest are still read, so one failing namespace
// can't hide the issues of the others.
func (m *UninstallMemo) listIssueReleasesWithClients(ctx context.Context, client kubernetes.Interface, labelsClient metadata.Interface, namespaces []string) ([]HelmRelease, error) {
	return m.listReleaseRows(ctx, namespaces, false, nil, true, ReleaseReadDeniedForCaller, func(ctx context.Context, namespace string) (*helmReleaseStorageSnapshot, error) {
		snapshot, skipped, err := helmIssueStorageSnapshot(ctx, client, labelsClient, namespace)
		if err != nil {
			return nil, err
		}
		m.forgetUninstallStarts(skipped)
		return snapshot, nil
	})
}

// issueStorageClients builds the label and Secret clients from one config,
// so a context switch between the two lists can't send them to different
// clusters. With Secret collection turned off it refuses Radar's own
// identities.
func (c *Client) issueStorageClients(user *pkgauth.User) (kubernetes.Interface, metadata.Interface, error) {
	if k8s.OwnSecretReadBlocked(user) {
		return nil, nil, k8s.ErrSecretCollectionDisabled
	}
	restConfig := c.config()
	if restConfig == nil {
		return nil, nil, fmt.Errorf("kubernetes config not initialized for release storage lookup")
	}
	if user != nil {
		restConfig = k8s.UserRESTConfig(restConfig, user)
	}
	client, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to build client for release storage lookup: %w", err)
	}
	labelsClient, err := metadata.NewForConfig(restConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to build client for release storage lookup: %w", err)
	}
	return client, labelsClient, nil
}

// storedRelease is one release's revisions in one storage namespace, as its
// Secret labels describe them.
type storedRelease struct {
	namespace string
	name      string
	revision  int
	status    string
}

// helmIssueStorageSnapshot is helmReleaseStorageSnapshotWithClient limited to
// the releases that can raise an issue. It also returns the releases it
// skipped. When any release Secret lacks Helm's labels it falls back to the
// full read.
func helmIssueStorageSnapshot(ctx context.Context, client kubernetes.Interface, labelsClient metadata.Interface, namespace string) (*helmReleaseStorageSnapshot, []storedRelease, error) {
	list, err := labelsClient.Resource(secretsResource).Namespace(namespace).List(ctx, metav1.ListOptions{
		LabelSelector: "owner=helm",
	})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to inspect release storage namespaces: %w", err)
	}
	newest := make(map[string]storedRelease)
	for _, item := range list.Items {
		name, status := item.Labels["name"], item.Labels["status"]
		revision, err := strconv.Atoi(item.Labels["version"])
		if name == "" || status == "" || err != nil {
			snapshot, err := helmReleaseStorageSnapshotWithClient(ctx, client, namespace)
			return snapshot, nil, err
		}
		// Helm keys a release's history by storage namespace and name. A
		// full read keys it by the release's own namespace instead, which
		// differs only if one stored history holds revisions installed
		// into two namespaces.
		key := item.Namespace + "/" + name
		if seen, ok := newest[key]; !ok || seen.revision <= revision {
			newest[key] = storedRelease{namespace: item.Namespace, name: name, revision: revision, status: status}
		}
	}

	read := make(map[string]bool)
	for _, rel := range newest {
		if issueStatuses[rel.status] {
			read[rel.name] = true
		}
	}
	var skipped []storedRelease
	for _, rel := range newest {
		if !read[rel.name] {
			skipped = append(skipped, rel)
		}
	}

	names := make([]string, 0, len(read))
	for name := range read {
		names = append(names, name)
	}
	slices.Sort(names)
	var secrets []corev1.Secret
	for chunk := range slices.Chunk(names, issueReleaseNamesPerList) {
		named, err := labels.NewRequirement("name", selection.In, chunk)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to select release Secrets: %w", err)
		}
		owned, err := labels.NewRequirement("owner", selection.Equals, []string{"helm"})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to select release Secrets: %w", err)
		}
		page, err := client.CoreV1().Secrets(namespace).List(ctx, metav1.ListOptions{
			LabelSelector: labels.NewSelector().Add(*owned, *named).String(),
		})
		if err != nil {
			return nil, nil, fmt.Errorf("failed to inspect release storage namespaces: %w", err)
		}
		secrets = append(secrets, page.Items...)
	}
	snapshot, err := helmReleaseStorageSnapshotFromSecrets(ctx, secrets)
	if err != nil {
		return nil, nil, err
	}
	return snapshot, skipped, nil
}

// forgetUninstallStarts does for skipped releases what analyzeReleaseHistory
// does for a release whose newest revision is not uninstalling: it clears the
// release's uninstall start.
func (m *UninstallMemo) forgetUninstallStarts(skipped []storedRelease) {
	if len(skipped) == 0 {
		return
	}
	now := time.Now()
	for _, rel := range skipped {
		// A full read never analyses a release outside Helm's list states.
		if action.ListAll&action.ListAll.FromName(rel.status) == 0 {
			continue
		}
		key := uninstallStartKey{storageNamespace: rel.namespace, name: rel.name}
		m.observe(key, helmhistory.Revision{Revision: rel.revision, Status: rel.status}, now)
	}
}
