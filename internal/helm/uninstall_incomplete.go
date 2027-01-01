package helm

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/kube"
	"helm.sh/helm/v3/pkg/release"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/redaction"
)

// UninstallIncompleteError is an uninstall Helm gave up on because it couldn't
// delete all of the release's resources. Once Helm starts deleting, it tries
// every resource before it gives up, so the others may be gone while the
// release and its history stay.
type UninstallIncompleteError struct {
	// Requested counts the resources Helm asked Kubernetes to delete. Zero
	// means it stopped before the first one; pre-delete hooks may have run.
	Requested int
	// Failures holds one error per failed delete, or why Helm never started.
	Failures []error
	// noPreDeleteHooks is set only when the stored release shows it has none.
	noPreDeleteHooks bool
}

// UninstallIncompleteCode marks these failures over REST and MCP. One refusal's
// own code would stand for all of them.
const UninstallIncompleteCode = "uninstall_incomplete"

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
	if !e.AllForbidden() {
		verb = "confirm deleting"
	}
	if e.Requested == 1 {
		return fmt.Sprintf("Helm couldn't %s the only resource it tried", verb)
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

// OtherResources says what happened to the resources that didn't fail, or is empty when
// there are none.
func (e *UninstallIncompleteError) OtherResources() string {
	switch others := e.Requested - len(e.Failures); {
	case others > 1:
		return fmt.Sprintf("The other %d are deleted or being deleted", others)
	case others == 1:
		return "The other one is deleted or being deleted"
	}
	return ""
}

// RetryEffects says what uninstalling again does besides deleting what is left,
// as a sentence with a leading space, or is empty.
func (e *UninstallIncompleteError) RetryEffects() string {
	var effects []string
	if !e.noPreDeleteHooks {
		effects = append(effects, "reruns any pre-delete hooks")
	}
	if e.Requested > 0 {
		effects = append(effects, "deletes anything recreated under the same names")
	}
	if len(effects) == 0 {
		return ""
	}
	return " That also " + strings.Join(effects, " and ") + "."
}

// AllForbidden reports whether every failed delete was denied. Any other
// failure, such as a lost response, can follow a delete that went through.
func (e *UninstallIncompleteError) AllForbidden() bool {
	for _, failure := range e.Failures {
		if !apierrors.IsForbidden(failure) {
			return false
		}
	}
	return true
}

func (e *UninstallIncompleteError) status() int {
	if e.AllForbidden() {
		return http.StatusForbidden
	}
	return http.StatusInternalServerError
}

// browserMessage is the text the uninstall dialog shows. Its first paragraph
// names no resource, because Radar's shared error log keeps it.
func (e *UninstallIncompleteError) browserMessage() string {
	reasons := redaction.RedactKnownSecrets(e.reasons("\n"))
	if e.Requested == 0 {
		return "Helm stopped before deleting any of the release's resources. Helm still has the release and its history.\n\n" +
			"Reason:\n" + reasons + "\n\nFix this, then uninstall again." + e.RetryEffects()
	}
	state := "Helm still has the release and its history."
	if others := e.OtherResources(); others != "" {
		state = others + ", and " + state
	}
	next := "Fix this, then uninstall again."
	if !e.AllForbidden() {
		next = "Fix this and check what's left, then uninstall again."
	}
	return fmt.Sprintf("%s. %s\n\nReason:\n%s\n\n%s", e.headline(), state, reasons, next+e.RetryEffects())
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
				failures = append(failures, fmt.Errorf("%s %s: %w", kind, strings.TrimPrefix(info.Namespace+"/"+info.Name, "/"), err))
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
	deleter := &resourceDeleter{}
	if client, ok := cfg.KubeClient.(*kube.Client); ok {
		deleter.Client = client
		run.KubeClient = deleter
		run.Log = func(format string, args ...any) {
			for _, arg := range args {
				if errs, ok := arg.([]error); ok {
					hidden = errs
				}
			}
			cfg.Log("%s", redaction.RedactKnownSecrets(fmt.Sprintf(format, args...)))
		}
	}
	uninstall := action.NewUninstall(&run)
	uninstall.Timeout = 120 * time.Second
	_, err := uninstall.Run(name)
	if err != nil && len(hidden) > 0 {
		incomplete := &UninstallIncompleteError{Requested: deleter.requested, Failures: hidden}
		if rel, relErr := cfg.Releases.Last(name); relErr == nil {
			incomplete.noPreDeleteHooks = !hasPreDeleteHook(rel)
		}
		return incomplete
	}
	return err
}

func hasPreDeleteHook(rel *release.Release) bool {
	return slices.ContainsFunc(rel.Hooks, func(h *release.Hook) bool {
		return slices.Contains(h.Events, release.HookPreDelete)
	})
}

// writeUninstallError answers a failed uninstall. The code tells an incomplete
// one apart from a refusal that changed nothing, which can also be a 403.
func writeUninstallError(w http.ResponseWriter, err error) {
	var incomplete *UninstallIncompleteError
	if errors.As(err, &incomplete) {
		writeErrorCode(w, incomplete.status(), UninstallIncompleteCode, incomplete.browserMessage())
	} else if k8s.IsBlockedRefusal(err.Error()) {
		writeError(w, http.StatusForbidden, redaction.RedactKnownSecrets(err.Error()))
	} else if IsForbiddenError(err) {
		writeHelmForbidden(w, "uninstall Helm release", err)
	} else {
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

// writeHelmForbidden answers a refused Helm write with what was refused: the
// caller may hold access to every other resource of the release.
func writeHelmForbidden(w http.ResponseWriter, action string, err error) {
	writeError(w, http.StatusForbidden, "insufficient permissions to "+action+": "+redaction.RedactKnownSecrets(err.Error()))
}

var _ kube.InterfaceDeletionPropagation = (*resourceDeleter)(nil)
