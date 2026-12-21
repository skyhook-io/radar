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

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// ThroughRadarGroup is added to every request Radar sends as a signed-in
// person while blocked namespaces are on. Nothing is bound to it, so it grants
// nothing; it lets an admission policy tell a person acting through Radar from
// the same person using their own credentials.
const ThroughRadarGroup = "radar:through-radar"

// SelfUpgradeImagePolicySuffix ends the name of the chart's admission policy
// that lets Radar's ServiceAccount change only the image of its own
// Deployment. The self-upgrade handler finds that policy's refusal by it.
const SelfUpgradeImagePolicySuffix = "-self-upgrade-image-only"

// BlockedNamespacesConfig is the --namespace-protection settings.
type BlockedNamespacesConfig struct {
	// Enabled turns namespace protection on. Off, nothing below applies.
	Enabled bool
	// Namespaces are blocked in addition to the namespace Radar runs in.
	Namespaces []string
	// ExemptGroups are people still allowed in. radar:<x> and cloud:<x>
	// name the same Radar Cloud group.
	ExemptGroups []string
	// AllowSelfUpgrade keeps upgrading Radar from Radar Cloud available.
	AllowSelfUpgrade bool
}

var blockedConfig atomic.Pointer[BlockedNamespacesConfig]

// ConfigureBlockedNamespaces sets the blocked namespaces settings. Call it at
// startup, before the cluster connection is made.
func ConfigureBlockedNamespaces(cfg BlockedNamespacesConfig) {
	cfg.Namespaces = cleanList(cfg.Namespaces)
	cfg.ExemptGroups = cleanList(cfg.ExemptGroups)
	blockedConfig.Store(&cfg)
}

func cleanList(in []string) []string {
	var out []string
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func currentBlockedConfig() BlockedNamespacesConfig {
	if cfg := blockedConfig.Load(); cfg != nil {
		return *cfg
	}
	return BlockedNamespacesConfig{}
}

// BlockingEnabled reports whether blocked namespaces are on.
func BlockingEnabled() bool {
	return currentBlockedConfig().Enabled
}

// SelfUpgradeBlocked reports whether blocked namespaces turn off upgrading
// Radar from Radar Cloud, and the message to give.
func SelfUpgradeBlocked() (string, bool) {
	cfg := currentBlockedConfig()
	if !cfg.Enabled || cfg.AllowSelfUpgrade {
		return "", false
	}
	return "Upgrading Radar from Radar Cloud is off on this cluster because namespaceProtection is on. Upgrade Radar with Helm, or set rbac.selfUpgrade=true to allow it.", true
}

// installIdentity names the cluster Radar runs in and its namespace there.
type installIdentity struct {
	host      string // the in-cluster API server address, as rest.Config.Host
	namespace string
}

// installedIn is set when Radar reads the cluster it runs in with its
// ServiceAccount, and nil on a desktop and in remote cluster mode.
var installedIn atomic.Pointer[installIdentity]

// serviceAccountNamespaceFile is where the kubelet writes the namespace of
// the pod's ServiceAccount. A variable so tests can point it elsewhere.
var serviceAccountNamespaceFile = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// setInstallIdentity records where Radar runs, for the connection built from
// config. inCluster says config is Radar's own ServiceAccount config for the
// cluster its pod runs in. With namespace protection on it fails when there is nothing to
// block, because carrying on would leave Radar's namespace open with no sign
// of it.
func setInstallIdentity(config *rest.Config, inCluster bool) error {
	installedIn.Store(nil)
	cfg := currentBlockedConfig()
	if inCluster {
		ns, err := readInstallNamespace()
		if err != nil && cfg.Enabled {
			return err
		}
		if err == nil {
			installedIn.Store(&installIdentity{host: config.Host, namespace: ns})
		}
	}
	if !cfg.Enabled {
		return nil
	}
	blocked := BlockedNamespaces()
	if len(blocked) == 0 {
		return fmt.Errorf("--namespace-protection is on, but there is no namespace to block: Radar is not running in the cluster it reads. List the namespaces with --namespace-protection-additional-namespaces")
	}
	log.Printf("[blocked-namespaces] Blocked in Radar for signed-in people outside %v: %s", cfg.ExemptGroups, strings.Join(blocked, ", "))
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

// InstallNamespace returns the namespace Radar itself runs in, when it reads
// that same cluster with its ServiceAccount, and "" otherwise.
func InstallNamespace() string {
	if id := installedIn.Load(); id != nil {
		return id.namespace
	}
	return ""
}

// BlockedNamespaces returns the namespaces blocked in Radar: the one Radar
// runs in and the configured ones. It is empty with namespace protection off.
func BlockedNamespaces() []string {
	cfg := currentBlockedConfig()
	if !cfg.Enabled {
		return nil
	}
	return withOwnNamespace(InstallNamespace(), cfg.Namespaces)
}

// blockedNamespacesFor is BlockedNamespaces for the connection built from
// base: Radar's own namespace counts only on the cluster Radar runs in.
func blockedNamespacesFor(base *rest.Config) []string {
	cfg := currentBlockedConfig()
	if !cfg.Enabled {
		return nil
	}
	own := ""
	if id := installedIn.Load(); id != nil && base != nil && base.Host == id.host {
		own = id.namespace
	}
	return withOwnNamespace(own, cfg.Namespaces)
}

func withOwnNamespace(own string, configured []string) []string {
	out := make([]string, 0, len(configured)+1)
	if own != "" {
		out = append(out, own)
	}
	for _, ns := range configured {
		if !slices.Contains(out, ns) {
			out = append(out, ns)
		}
	}
	return out
}

// UserBlocked reports whether blocked namespaces apply to user: namespace
// protection is on, user is a signed-in person or identity, and none of their
// groups is allowed in. A nil user is Radar itself and is never blocked.
func UserBlocked(user *pkgauth.User) bool {
	cfg := currentBlockedConfig()
	if !cfg.Enabled || user == nil {
		return false
	}
	groups := user.Groups
	if user.HubGroups != nil {
		groups = user.HubGroups
	}
	for _, g := range groups {
		for _, allowed := range cfg.ExemptGroups {
			if sameRadarGroup(g, allowed) {
				return false
			}
		}
	}
	return true
}

// BlockedSecretNamespaces returns the blocked namespaces whose Secrets user
// gets none of, or nil. A read across all namespaces drops these, since a
// cluster-wide permission check alone would let them through.
func BlockedSecretNamespaces(user *pkgauth.User, group, resource string) []string {
	if group != "" || resource != "secrets" || !UserBlocked(user) {
		return nil
	}
	return BlockedNamespaces()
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
	if namespaces == nil {
		pool, cached := cachedSecretNamespaces(conn)
		if !cached {
			return nil, blockedAll, true
		}
		namespaces = pool
	}
	rest = []string{}
	for _, ns := range namespaces {
		if slices.Contains(blockedAll, ns) {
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

// sameRadarGroup compares groups, treating radar:<x> and the legacy cloud:<x>
// as one.
func sameRadarGroup(a, b string) bool {
	canonical := func(g string) string {
		if rest, ok := strings.CutPrefix(g, "cloud:"); ok {
			return "radar:" + rest
		}
		return g
	}
	return canonical(a) == canonical(b)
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

// BlockedRefusal reports whether a request user makes must be refused because
// it targets a blocked namespace, and the message to show them. In a blocked
// namespace a blocked person may only read, and not Secrets: whoever can write
// or run something in Radar's namespace can act as Radar's ServiceAccount, and
// whoever can read its Secrets can take its credentials. The Namespace object
// itself is read-only too.
//
// It is for requests made as a user. Radar's own requests and its checks of
// its own permissions are not subject to it.
func BlockedRefusal(user *pkgauth.User, namespace, verb, group, resource, subresource, name string) (message string, refused bool) {
	if !UserBlocked(user) {
		return "", false
	}
	return blockedRefusal(BlockedNamespaces(), namespace, verb, group, resource, subresource, name)
}

func blockedRefusal(blocked []string, namespace, verb, group, resource, subresource, name string) (string, bool) {
	target := ""
	switch {
	case slices.Contains(blocked, namespace):
		target = namespace
	case namespace == "" && group == "" && resource == "namespaces" && slices.Contains(blocked, name):
		target = name
	default:
		return "", false
	}
	if !readVerbs.Has(verb) || runSubresources.Has(subresource) {
		return blockedWriteRefusal(target), true
	}
	if group == "" && resource == "secrets" {
		return blockedSecretRefusal(target), true
	}
	return "", false
}

// blockedNamespacesTransport refuses the requests BlockedRefusal names before
// they leave Radar, answers the person's own access reviews to match, and
// keeps blocked namespaces out of a read of Secrets across all namespaces.
type blockedNamespacesTransport struct {
	next       http.RoundTripper
	namespaces []string
	pathPrefix string
}

func (t *blockedNamespacesTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	// The one path NewRequestInfo rejects, /api/v1/watch or /api/v1/proxy with
	// nothing after it, names no namespace. It still returns what it parsed,
	// so the rule runs on that and the API server answers the rest.
	info, _ := parseRequestInfo(req, t.pathPrefix)
	if info != nil && info.IsResourceRequest {
		if msg, refused := blockedRefusal(t.namespaces, info.Namespace, info.Verb, info.APIGroup, info.Resource, info.Subresource, info.Name); refused {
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
			req = withoutNamespaces(req, t.namespaces)
		}
	}
	return t.next.RoundTrip(req)
}

// answerSelfAccessReview answers a person's "may I" question itself when the
// rule would refuse the action asked about, so the UI does not offer what
// Radar will then refuse. Any other question goes to the API server: it
// returns a copy of req whose body can be read again.
func (t *blockedNamespacesTransport) answerSelfAccessReview(req *http.Request) (*http.Request, *http.Response, error) {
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
	msg, refused := blockedRefusal(t.namespaces, a.Namespace, a.Verb, a.Group, a.Resource, a.Subresource, a.Name)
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

// withoutNamespaces returns a copy of a list or watch request whose field
// selector also excludes namespaces. The terms go first: a selector ending in
// a backslash would otherwise swallow the comma in front of an appended term.
func withoutNamespaces(req *http.Request, namespaces []string) *http.Request {
	out := req.Clone(req.Context())
	query := out.URL.Query()
	terms := make([]string, 0, len(namespaces)+1)
	for _, ns := range namespaces {
		terms = append(terms, "metadata.namespace!="+ns)
	}
	terms = append(terms, query["fieldSelector"]...)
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
