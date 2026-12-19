package mcp

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/summarycontext"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// With Secret collection off, a signed-in person's list_resources and
// get_resource for Secrets read live as them through the same reader as REST
// (k8s.ListSecretsLive, k8s.GetSecretLive). The namespace target and the exact
// Secret checks before it are the cached path's own, and rows go through the
// same minifier, which never emits Secret values.

func liveSecretRead(ctx context.Context, kind, group string) bool {
	return kind == k8score.Secrets && group == "" && k8s.LiveSecretReadAvailable(pkgauth.UserFromContext(ctx))
}

// secretValuesAllowedByCeiling mirrors REST's Secret detail ceiling check so
// cached Secret reads do not parse tls.crt when constrained impersonation
// withholds Secret values for this caller in namespace.
func secretValuesAllowedByCeiling(ctx context.Context, namespace string) bool {
	user := pkgauth.UserFromContext(ctx)
	if user == nil || !pkgauth.ConstrainedImpersonation() {
		return true
	}
	if k8s.ImpersonationBlockReason(ctx, user) != "" {
		return false
	}
	allowed, _ := k8s.CeilingDecision(ctx, authv1.ResourceAttributes{Verb: "get", Resource: "secrets", Namespace: namespace})
	return allowed
}

// listSecretsLive lists Secrets in readable (nil: the whole cluster), the
// namespaces of target the caller may list Secrets in; gaps already holds the
// ones they may not. started is the cache the read was planned against on
// conn: rows read after the connection moved on belong to the old cluster.
func listSecretsLive(ctx context.Context, conn *k8s.Connection, started *k8s.ResourceCache, target readTarget, readable []string, gaps gapSet, opts listOptions) (*mcp.CallToolResult, any, error) {
	if !resourceReadCacheIsCurrent(conn, started) {
		return nil, nil, errConnectionChanged()
	}
	selectorQuery := ""
	if opts.selector != nil {
		selectorQuery = opts.selector.String()
	}
	list, err := k8s.ListSecretsLiveWithSelector(ctx, readable, k8s.LiveSecretListDefaultMax, selectorQuery)
	if !resourceReadCacheIsCurrent(conn, started) {
		return nil, nil, errConnectionChanged()
	}
	if errors.Is(err, k8s.ErrLiveSecretUserTokenRequired) {
		return nil, nil, userTokenRequiredError(err)
	}
	if err != nil {
		return nil, nil, withListCoverage(ctx, liveSecretListError(ctx, err, readable), k8score.Secrets, target, false)
	}
	for code, namespaces := range list.Failed {
		gaps.add(code, liveSecretListError(ctx, list.FirstErr[code], namespaces), namespaces...)
	}
	if list.Read != nil && len(list.Read) == 0 {
		return nil, nil, withListCoverage(ctx, gaps.failure(), k8score.Secrets, target, false)
	}
	objs := make([]runtime.Object, 0, len(list.Items))
	for _, secret := range list.Items {
		if opts.selector != nil && (secret == nil || !opts.selector.Matches(labels.Set(secret.Labels))) {
			continue
		}
		objs = append(objs, secret)
	}
	results, err := aicontext.MinifyList(objs, aicontext.LevelSummary)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to minify: %w", err)
	}
	if opts.includeLabels {
		aicontext.AttachLabelsToList(results, objs)
	}
	if !contextNone(opts.contextMode) {
		attachLiveSecretContext(ctx, results, objs, list.Read)
	}
	// Enrichment reads the connection's caches too; rows enriched across a
	// connection change are no more the current cluster's than rows read
	// across one.
	if !resourceReadCacheIsCurrent(conn, started) {
		return nil, nil, errConnectionChanged()
	}
	return listResult(ctx, k8score.Secrets, results, listCoverageFor(false, target, list.Read, list.Read == nil, gaps.gaps(ctx, resourceapi.MCPSetLimit, false)), opts.selectorText)
}

// attachLiveSecretContext adds the issue summary a cached list carries to
// live Secret rows. A variable so a test can change the connection while it
// runs.
var attachLiveSecretContext = func(ctx context.Context, results []any, objs []runtime.Object, namespaces []string) {
	builder, cancel := summarycontext.WithBudget(ctx, func(ctx context.Context) summarycontext.Builder {
		return newResourceSummaryContextBuilder(ctx, namespaces)
	})
	defer cancel()
	summarycontext.AttachToTypedList(results, objs, builder)
}

// liveSecretListError explains a failed live Secret list of namespaces (nil:
// the whole cluster).
func liveSecretListError(ctx context.Context, err error, namespaces []string) error {
	scope := ""
	if namespaces != nil {
		scope = namespaceForError(namespaces)
	}
	switch code := k8s.LiveSecretErrorCode(err); {
	case code == readreason.RadarCeiling:
		return readErrorf(code, "%s: needs secrets in %s.", k8s.RadarCeilingMessage, scope)
	case code == readreason.ListTooLarge:
		return readErrorf(code, "There are more Secrets in this scope than Radar reads at once (%d), so it returned none. Call list_resources again with namespace set.", k8s.LiveSecretListDefaultMax)
	case code == readreason.UserForbidden:
		return resourcePermissionError(ctx, true, "list", "", k8score.Secrets, scope)
	case errors.Is(err, context.DeadlineExceeded):
		return readErrorf(readreason.ReadError, "Reading Secrets from Kubernetes didn't finish in time, so Radar can't say which exist. Call list_resources again with namespace set.")
	default:
		return readErrorf(readreason.ReadError, "Radar couldn't read Secrets from Kubernetes, so it can't say which exist (%w).", err)
	}
}

// userTokenRequiredError keeps the reason a tokenless person in user-token
// mode was refused: their own access may allow the read, so it must not
// read as a permission problem.
func userTokenRequiredError(err error) error {
	return fmt.Errorf("%s: %w", pkgauth.UserTokenRequiredReason, err)
}

// getSecretLive reads one Secret as the caller.
func getSecretLive(ctx context.Context, namespace, name string) (runtime.Object, error) {
	secret, err := k8s.GetSecretLive(ctx, namespace, name)
	switch {
	case err == nil:
		return secret, nil
	case errors.Is(err, k8s.ErrLiveSecretUserTokenRequired):
		return nil, userTokenRequiredError(err)
	case isObjectNotFound(err):
		return nil, resourceGetError(ctx, err, k8score.Secrets, namespace, name)
	case k8s.LiveSecretErrorCode(err) == readreason.RadarCeiling:
		return nil, readErrorf(readreason.RadarCeiling, "%s: needs secrets in %s.", k8s.RadarCeilingMessage, namespace)
	case k8s.LiveSecretErrorCode(err) == readreason.UserForbidden:
		return nil, resourcePermissionError(ctx, true, "get", "", k8score.Secrets, namespace)
	default:
		return nil, readErrorf(readreason.ReadError, "Radar couldn't read Secret %q in namespace %q from Kubernetes (%w).", name, namespace, err)
	}
}
