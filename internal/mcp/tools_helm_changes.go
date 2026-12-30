package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"

	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/issuecorrelation"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// helmRecentChangesForContext returns the Helm changes it could read and the
// namespaces whose release storage it couldn't ("" for a cluster-wide read),
// so a partial answer isn't mistaken for a complete one.
func helmRecentChangesForContext(ctx context.Context, input getChangesInput, since time.Duration) (changes []issuesapi.RecentChange, unread []string, err error) {
	if input.Kind != "" && !issues.KindFilterIncludes([]string{input.Kind}, "HelmRelease", "helmreleases") {
		return nil, nil, nil
	}
	ctx = k8s.CaptureConnection(ctx)
	helmClient := helm.GetClient(ctx)
	if helmClient == nil {
		return nil, nil, nil
	}
	user := userFromContext(ctx)
	namespaces, checked, skipped := resolveHelmStorageScope(ctx, input.Namespace)
	if !checked {
		return nil, nil, helm.ErrAccessCheckFailed
	}
	releases, _, denied, err := helmClient.ListReleasesRecordingAccess(ctx, namespaces, user, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list Helm releases: %w", err)
	}
	denied = append(denied, skipped...)
	slices.Sort(denied)
	denied = slices.Compact(denied)
	now := time.Now()
	return issuecorrelation.HelmRecentChanges(releases, input.Name, issuecorrelation.Window{From: now.Add(-since), To: now, OpenEnded: true}), denied, nil
}

// helmUnreadNote says which namespaces' Helm history a read left out.
func helmUnreadNote(unread []string) string {
	if slices.Contains(unread, "") {
		return "helm: release history not read in any namespace (Radar or your access doesn't allow reading Helm's Secrets)"
	}
	return "helm: release history not read in " + strings.Join(unread, ", ") + " (Radar or your access doesn't allow reading Helm's Secrets there)"
}
