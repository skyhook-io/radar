package k8s

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apiserver/pkg/endpoints/request"
	clientsetscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/cloud"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// The chart enables protection for Cloud installs. A kubeconfig may point
// elsewhere even when the process runs in a Pod.
type installIdentity struct {
	host, namespace string
}

var installedIn atomic.Pointer[installIdentity]

var serviceAccountNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

func setInstallIdentity(config *rest.Config, inCluster bool) error {
	if !inCluster || !cloud.Mode() || os.Getenv("RADAR_CLOUD_PROTECT_NAMESPACE") != "true" {
		installedIn.Store(nil)
		return nil
	}
	ns, err := readInstallNamespace()
	if err != nil {
		return err
	}
	installedIn.Store(&installIdentity{host: config.Host, namespace: ns})
	log.Printf("[cloud] Protecting Radar's namespace %q", ns)
	return nil
}

func readInstallNamespace() (string, error) {
	if data, err := os.ReadFile(serviceAccountNamespaceFile); err == nil {
		if ns := strings.TrimSpace(string(data)); ns != "" {
			return ns, nil
		}
	}
	if ns := strings.TrimSpace(os.Getenv("MY_POD_NAMESPACE")); ns != "" {
		return ns, nil
	}
	return "", fmt.Errorf("can't tell which namespace Radar runs in: %s is missing or empty and MY_POD_NAMESPACE is not set. Set MY_POD_NAMESPACE on the Radar container to its namespace, as the Helm chart does", serviceAccountNamespaceFile)
}

func ProtectedNamespace() string {
	if id := installedIn.Load(); id != nil {
		return id.namespace
	}
	return ""
}

func protectedNamespaceFor(base *rest.Config) string {
	if id := installedIn.Load(); id != nil && base != nil && base.Host == id.host {
		return id.namespace
	}
	return ""
}

// BlockedSecretNamespaces returns the blocked namespaces whose Secrets user
// gets none of, or nil. A read across all namespaces drops these, since a
// cluster-wide permission check alone would let them through.
func BlockedSecretNamespaces(user *pkgauth.User, group, resource string) []string {
	if group != "" || resource != "secrets" || user == nil {
		return nil
	}
	if ns := ProtectedNamespace(); ns != "" {
		return []string{ns}
	}
	return nil
}

// WithoutBlockedSecretNamespaces splits namespaces into the ones user may
// read Secrets in and the blocked ones. ok is false when nothing is blocked
// for this read, and the caller keeps its own scope.
//
// With namespaces nil (the whole cluster), rest is every namespace holding a
// cached Secret or collected as a Namespace, minus the blocked ones, so it
// covers every cached Secret row the user may see even when Radar doesn't
// collect Namespaces. With Secret collection off, rest stays nil: the read is
// live as the person, and their client already leaves the blocked namespaces
// out of a cluster-wide list.
func WithoutBlockedSecretNamespaces(conn *Connection, user *pkgauth.User, group, resource string, namespaces []string) (rest, blocked []string, ok bool) {
	blockedAll := BlockedSecretNamespaces(user, group, resource)
	if len(blockedAll) == 0 {
		return namespaces, nil, false
	}
	if namespaces != nil && !slices.Contains(namespaces, blockedAll[0]) {
		return namespaces, nil, false
	}
	if namespaces == nil {
		pool, cached := cachedSecretNamespaces(conn)
		if !cached {
			return nil, blockedAll, true
		}
		namespaces = pool
	}
	rest = []string{}
	for _, ns := range namespaces {
		if ns == blockedAll[0] {
			continue
		}
		rest = append(rest, ns)
	}
	return rest, blockedAll, true
}

// cachedSecretNamespaces returns every namespace a cached Secret read can
// reach: the collected Namespaces, the namespaces a namespace-scoped Secret
// collection is configured for (known before any of them finishes loading),
// and the namespace of every cached Secret. It reads the cache readers use,
// so it doesn't depend on Radar collecting Namespaces. It is false only when
// Secret collection is off: no Secret row is ever cached then. A cluster-wide
// Secret cache still loading gives what is known so far, never "the whole
// cluster", since it may finish before the read.
func cachedSecretNamespaces(conn *Connection) ([]string, bool) {
	if ForceDisableSecretCollection {
		return nil, false
	}
	pool := []string{}
	if conn == nil {
		return pool, true
	}
	pool = append(pool, conn.AllNamespaceNames()...)
	cache, syncing := conn.SnapshotCaches()
	if cache == nil {
		cache = syncing
	}
	if cache != nil {
		pool = append(pool, cache.KindNamespaces(k8score.Secrets)...)
		if lister := cache.Secrets(); lister != nil {
			secrets, err := lister.List(labels.Everything())
			if err != nil {
				return []string{}, true
			}
			for _, s := range secrets {
				pool = append(pool, s.Namespace)
			}
		}
	}
	slices.Sort(pool)
	return slices.Compact(pool), true
}

// runSubresources run code in a pod or open a connection into it. Over
// WebSocket they arrive as GET, so they are refused whatever the verb.
var runSubresources = streamSubresources.Union(sets.NewString("proxy"))

const (
	blockedRefusalStart = "Blocked in Radar: you can't "
	blockedRefusalEnd   = "or ask a cluster admin."
)

func blockedWriteRefusal(ns string) string {
	return fmt.Sprintf("%schange anything, open a shell or forward a port in namespace %q here. Use Helm or kubectl, %s", blockedRefusalStart, ns, blockedRefusalEnd)
}

func blockedSecretRefusal(ns string) string {
	return fmt.Sprintf("%sread Secrets in namespace %q here. Use kubectl, %s", blockedRefusalStart, ns, blockedRefusalEnd)
}

// IsBlockedRefusal reports whether msg carries Radar's refusal to act in a
// blocked namespace, rather than a refusal from the API server. It matches
// the text because handlers and Helm flatten the API error into their own
// messages.
func IsBlockedRefusal(msg string) bool {
	_, ok := BlockedRefusalIn(msg)
	return ok
}

// BlockedRefusalIn returns Radar's refusal to act in a blocked namespace when
// text carries it, without whatever a caller wrapped around it.
func BlockedRefusalIn(text string) (string, bool) {
	from := strings.Index(text, blockedRefusalStart)
	if from < 0 {
		return "", false
	}
	to := strings.Index(text[from:], blockedRefusalEnd)
	if to < 0 {
		return "", false
	}
	return text[from : from+to+len(blockedRefusalEnd)], true
}

// The Cloud policy applies to owners and background readers too. Radar's
// own operations, including self-upgrade, run without a user.
func BlockedRefusal(user *pkgauth.User, namespace, verb, group, resource, subresource, name string) (string, bool) {
	if user == nil {
		return "", false
	}
	return blockedRefusal(ProtectedNamespace(), namespace, verb, group, resource, subresource, name)
}

func blockedRefusal(protected, namespace, verb, group, resource, subresource, name string) (string, bool) {
	if namespace == "" && group == "" && resource == "namespaces" {
		namespace = name
	}
	if protected == "" || namespace != protected {
		return "", false
	}
	if !readVerbs.Has(verb) || runSubresources.Has(subresource) {
		return blockedWriteRefusal(namespace), true
	}
	if group == "" && resource == "secrets" {
		return blockedSecretRefusal(namespace), true
	}
	return "", false
}

// protectedNamespaceTransport refuses the requests BlockedRefusal names before
// they leave Radar, answers the person's own access reviews to match, and
// keeps blocked namespaces out of a read of Secrets across all namespaces.
type protectedNamespaceTransport struct {
	next       http.RoundTripper
	namespace  string
	pathPrefix string
}

func (t *protectedNamespaceTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The one path NewRequestInfo rejects, /api/v1/watch or /api/v1/proxy with
	// nothing after it, names no namespace. It still returns what it parsed,
	// so the rule runs on that and the API server answers the rest.
	info, _ := parseRequestInfo(req, t.pathPrefix)
	if info != nil && info.IsResourceRequest {
		if msg, refused := blockedRefusal(t.namespace, info.Namespace, info.Verb, info.APIGroup, info.Resource, info.Subresource, info.Name); refused {
			return deny(req, msg, metav1.StatusReasonForbidden)
		}
		if info.APIGroup == authv1.GroupName && info.Resource == "selfsubjectaccessreviews" && info.Verb == "create" && req.Body != nil {
			answered, resp, err := t.answerSelfAccessReview(req)
			if resp != nil || err != nil {
				return resp, err
			}
			req = answered
		}
		if info.Namespace == "" && info.APIGroup == "" && info.Resource == "secrets" {
			req = withoutNamespace(req, t.namespace)
		}
	}
	return t.next.RoundTrip(req)
}

// answerSelfAccessReview answers a person's "may I" question itself when the
// rule would refuse the action asked about, so the UI does not offer what
// Radar will then refuse. Any other question goes to the API server: it
// returns a copy of req whose body can be read again.
func (t *protectedNamespaceTransport) answerSelfAccessReview(req *http.Request) (*http.Request, *http.Response, error) {
	body, err := io.ReadAll(req.Body)
	_ = req.Body.Close()
	if err != nil {
		return nil, nil, err
	}
	out := req.Clone(req.Context())
	out.Body = io.NopCloser(bytes.NewReader(body))
	out.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil }

	obj, _, err := clientsetscheme.Codecs.UniversalDeserializer().Decode(body, nil, nil)
	review, ok := obj.(*authv1.SelfSubjectAccessReview)
	if err != nil || !ok || review.Spec.ResourceAttributes == nil {
		return out, nil, nil
	}
	a := review.Spec.ResourceAttributes
	msg, refused := blockedRefusal(t.namespace, a.Namespace, a.Verb, a.Group, a.Resource, a.Subresource, a.Name)
	if !refused {
		return out, nil, nil
	}
	review.TypeMeta = metav1.TypeMeta{Kind: "SelfSubjectAccessReview", APIVersion: authv1.SchemeGroupVersion.String()}
	review.Status = authv1.SubjectAccessReviewStatus{Allowed: false, Reason: msg}
	answer, err := json.Marshal(review)
	if err != nil {
		return nil, nil, err
	}
	return nil, &http.Response{
		StatusCode:    http.StatusCreated,
		Status:        "201 Created",
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(bytes.NewReader(answer)),
		ContentLength: int64(len(answer)),
		Request:       req,
	}, nil
}

// Put the exclusion first so a trailing escape in the caller's selector
// cannot consume its separator.
func withoutNamespace(req *http.Request, namespace string) *http.Request {
	out := req.Clone(req.Context())
	query := out.URL.Query()
	terms := append([]string{"metadata.namespace!=" + namespace}, query["fieldSelector"]...)
	query.Set("fieldSelector", strings.Join(terms, ","))
	out.URL.RawQuery = query.Encode()
	return out
}

// apiPathPrefix returns the proxy path in front of the API server, e.g.
// /k8s/clusters/c-1, or "" when there is none.
func apiPathPrefix(base *rest.Config) string {
	u, err := url.Parse(base.Host)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(u.Path, "/")
}

// parseRequestInfo reads the Kubernetes verb, namespace and resource from a
// request whose path may start with pathPrefix.
func parseRequestInfo(req *http.Request, pathPrefix string) (*request.RequestInfo, error) {
	parse := req
	if pathPrefix != "" && strings.HasPrefix(req.URL.Path, pathPrefix+"/") {
		parse = req.Clone(req.Context())
		parse.URL.Path = strings.TrimPrefix(req.URL.Path, pathPrefix)
	}
	return requestInfoFactory.NewRequestInfo(parse)
}
