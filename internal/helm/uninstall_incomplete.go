package helm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/kube"
	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"

	"golang.org/x/sync/errgroup"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/redaction"
)

// UninstallIncompleteError is an uninstall Helm gave up on because it couldn't
// delete all of the release's resources. Helm tries every resource before it
// gives up, so the others may be gone while the release and its history stay.
type UninstallIncompleteError struct {
	// Requested counts the resources Helm asked Kubernetes to delete. Zero
	// means it stopped before the first one; pre-delete hooks may have run.
	Requested int
	Failures  []error
}

const uninstallIncompleteCode = "uninstall_incomplete"

// maxReportedUninstallFailures keeps a message about a large release readable.
const maxReportedUninstallFailures = 10

func (e *UninstallIncompleteError) Error() string {
	if e.Requested == 0 {
		return "Helm stopped before deleting any of the release's resources: " + e.reasons("; ")
	}
	return e.headline() + ": " + e.reasons("; ")
}

// headline counts what Helm tried: a release can also hold resources its chart
// tells Helm to keep.
func (e *UninstallIncompleteError) headline() string {
	verb := "delete"
	if !e.Refused() {
		verb = "confirm deleting"
	}
	return fmt.Sprintf("Helm couldn't %s %d of the %d resources it tried", verb, len(e.Failures), e.Requested)
}

func (e *UninstallIncompleteError) Unwrap() []error { return e.Failures }

func (e *UninstallIncompleteError) reasons(separator string) string {
	reasons := make([]string, 0, len(e.Failures))
	for _, failure := range e.Failures {
		reasons = append(reasons, failure.Error())
	}
	slices.Sort(reasons) // Helm deletes concurrently, so failures arrive in any order
	if extra := len(reasons) - maxReportedUninstallFailures; extra > 0 {
		reasons = append(reasons[:maxReportedUninstallFailures], fmt.Sprintf("and %d more", extra))
	}
	return strings.Join(reasons, separator)
}

// Refused reports whether Kubernetes denied every failed delete. Any other
// failure, such as a lost response, can follow a delete that went through.
func (e *UninstallIncompleteError) Refused() bool {
	for _, failure := range e.Failures {
		if !apierrors.IsForbidden(failure) {
			return false
		}
	}
	return true
}

func (e *UninstallIncompleteError) status() int {
	if e.Refused() {
		return http.StatusForbidden
	}
	return http.StatusInternalServerError
}

// browserMessage is the text the uninstall dialog shows. Its first paragraph
// names no resource, because Radar's shared error log keeps it.
func (e *UninstallIncompleteError) browserMessage() string {
	reasons := redaction.RedactKnownSecrets(e.reasons("\n"))
	if e.Requested == 0 {
		return "Helm stopped before deleting any of the release's resources, though its pre-delete hooks may have run. The release is still in Helm's list.\n\n" +
			"Reason:\n" + reasons + "\n\nFix this, then uninstall again."
	}
	state := "The release is still in Helm's list."
	if others := e.Requested - len(e.Failures); others > 0 {
		state = fmt.Sprintf("The other %d are deleted or being deleted, and the release is still in Helm's list.", others)
	}
	next := "Fix this, then uninstall again. If permission is missing, someone who has it can run the uninstall."
	if !e.Refused() {
		next = "Fix this and check what's left, then uninstall again."
	}
	return fmt.Sprintf("%s. %s\n\nReason:\n%s\n\n%s", e.headline(), state, reasons, next)
}

// resourceDeleter deletes as Helm's client does, and keeps count. It hands Helm
// one resource at a time because the errors Helm collects don't say which
// resource each is about, and not every Kubernetes error does either.
type resourceDeleter struct {
	*kube.Client
	requested int
}

func (d *resourceDeleter) DeleteWithPropagationPolicy(resources kube.ResourceList, policy metav1.DeletionPropagation) (*kube.Result, []error) {
	d.requested += len(resources)
	result := &kube.Result{}
	var failures []error
	var mu sync.Mutex
	var sameKind sync.WaitGroup
	previous := ""
	for _, info := range resources {
		// Helm finishes one kind before it starts the next.
		kind := info.Object.GetObjectKind().GroupVersionKind().Kind
		if kind != previous {
			sameKind.Wait()
			previous = kind
		}
		sameKind.Go(func() {
			one, errs := d.Client.DeleteWithPropagationPolicy(kube.ResourceList{info}, policy)
			mu.Lock()
			defer mu.Unlock()
			if one != nil {
				result.Deleted = append(result.Deleted, one.Deleted...)
			}
			for _, err := range errs {
				if !strings.Contains(err.Error(), strconv.Quote(info.Name)) {
					err = fmt.Errorf("%s %q: %w", kind, info.Name, err)
				}
				failures = append(failures, err)
			}
		})
	}
	sameKind.Wait()
	if len(failures) > 0 {
		return nil, failures
	}
	return result, nil
}

// runUninstall runs Helm's uninstall and recovers the errors Helm hides. When
// a resource can't be deleted, Helm returns only "failed to delete release"
// and passes the per-resource errors, as an []error, to its logger.
func runUninstall(cfg *action.Configuration, name string) error {
	run := *cfg
	var hidden []error
	run.Log = func(format string, args ...any) {
		for _, arg := range args {
			if errs, ok := arg.([]error); ok {
				hidden = errs
			}
		}
		cfg.Log(format, args...)
	}
	deleter := &resourceDeleter{}
	if client, ok := cfg.KubeClient.(*kube.Client); ok {
		deleter.Client = client
		run.KubeClient = deleter
	}
	uninstall := action.NewUninstall(&run)
	uninstall.Timeout = 120 * time.Second
	_, err := uninstall.Run(name)
	if err != nil && len(hidden) > 0 {
		return &UninstallIncompleteError{Requested: deleter.requested, Failures: hidden}
	}
	return err
}

const (
	// maxUninstallAccessReviews and uninstallAccessTimeout bound what one
	// uninstall preview asks the API server. What they leave out is reported
	// as unchecked.
	maxUninstallAccessReviews = 100
	uninstallAccessTimeout    = 5 * time.Second
)

// checkUninstallAccess fills in which of p.Delete would stop the uninstall. It
// asks with the identity and kind mapping Helm deletes with. Kubernetes checks
// permission before it looks an object up, so an object that is already gone
// still stops a caller who may not delete it.
func (p *MCPUninstallPreview) checkUninstallAccess(ctx context.Context, cfg *action.Configuration) {
	if len(p.Delete) == 0 {
		return
	}
	config, err := cfg.RESTClientGetter.ToRESTConfig()
	if err != nil {
		p.Unchecked = slices.Clone(p.Delete)
		return
	}
	// client-go's default of 5 requests a second would outlast the timeout.
	config.QPS, config.Burst = 50, 100
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		p.Unchecked = slices.Clone(p.Delete)
		return
	}
	mapper, err := cfg.RESTClientGetter.ToRESTMapper()
	if err != nil {
		p.Unchecked = slices.Clone(p.Delete)
		return
	}

	ctx, cancel := context.WithTimeout(ctx, uninstallAccessTimeout)
	defer cancel()

	type mapped struct {
		mapping *meta.RESTMapping
		err     error
	}
	kinds := map[schema.GroupVersionKind]mapped{}
	type target struct{ group, version, resource, namespace string }
	targets := map[target][]ResourceRef{}
	for _, ref := range p.Delete {
		gvk := schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind)
		kind, seen := kinds[gvk]
		if !seen {
			if kind.err = ctx.Err(); kind.err == nil {
				kind.mapping, kind.err = meta.ToRESTMapperWithContext(mapper).RESTMappingWithContext(ctx, gvk.GroupKind(), gvk.Version)
			}
			kinds[gvk] = kind
		}
		mapping, err := kind.mapping, kind.err
		switch {
		case meta.IsNoMatchError(err):
			p.UnknownKind = append(p.UnknownKind, ref)
			continue
		case err != nil:
			p.Unchecked = append(p.Unchecked, ref)
			continue
		}
		t := target{group: mapping.Resource.Group, version: mapping.Resource.Version, resource: mapping.Resource.Resource}
		if mapping.Scope.Name() == meta.RESTScopeNameNamespace {
			t.namespace = ref.Namespace
		}
		targets[t] = append(targets[t], ref)
	}

	var mu sync.Mutex
	reviews := 0
	review := func(t target, name string) k8s.AccessReason {
		mu.Lock()
		reviews++
		over := reviews > maxUninstallAccessReviews
		mu.Unlock()
		if over {
			return k8s.ReasonCheckFailed
		}
		got, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{Verb: "delete", Group: t.group, Version: t.version, Resource: t.resource, Namespace: t.namespace, Name: name},
		}}, metav1.CreateOptions{})
		if err != nil {
			return k8s.ReasonCheckFailed
		}
		return k8s.ReviewStatusReason(got.Status)
	}
	record := func(reason k8s.AccessReason, refs ...ResourceRef) {
		mu.Lock()
		defer mu.Unlock()
		switch reason {
		case "":
		case k8s.ReasonCheckFailed:
			p.Unchecked = append(p.Unchecked, refs...)
		default:
			p.CannotDelete = append(p.CannotDelete, refs...)
		}
	}
	var group errgroup.Group
	group.SetLimit(8)
	for t, refs := range targets {
		group.Go(func() error {
			// Radar protects its own Namespace by name, so a review without a
			// name can't clear Namespaces.
			byName := t.group == "" && t.resource == "namespaces"
			if len(refs) > 1 && !byName {
				reason := review(t, "")
				if reason == "" || reason == k8s.ReasonCheckFailed {
					record(reason, refs...)
					return nil
				}
			}
			// A Role can allow deleting only named objects, which the review
			// without a name answers no to.
			for _, ref := range refs {
				record(review(t, ref.Name), ref)
			}
			return nil
		})
	}
	_ = group.Wait()
	byKey := func(a, b ResourceRef) int { return strings.Compare(resourceRefKey(a), resourceRefKey(b)) }
	slices.SortFunc(p.CannotDelete, byKey)
	slices.SortFunc(p.Unchecked, byKey)
}

// writeUninstallError answers a failed uninstall. The code tells an incomplete
// one apart from a refusal that changed nothing, which can also be a 403.
func writeUninstallError(w http.ResponseWriter, err error) {
	var incomplete *UninstallIncompleteError
	switch {
	case errors.As(err, &incomplete):
		writeErrorCode(w, incomplete.status(), uninstallIncompleteCode, incomplete.browserMessage())
	case IsForbiddenError(err):
		writeHelmForbidden(w, "uninstall Helm release", err)
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// writeHelmForbidden answers a refused Helm write with what was refused: the
// caller may hold access to every other resource of the release.
func writeHelmForbidden(w http.ResponseWriter, action string, err error) {
	writeError(w, http.StatusForbidden, "insufficient permissions to "+action+": "+redaction.RedactKnownSecrets(err.Error()))
}

var _ kube.InterfaceDeletionPropagation = (*resourceDeleter)(nil)
