package k8s

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"k8s.io/client-go/rest"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// SecretAccess is the --secret-access setting: whether Radar's own identities
// may read Secrets.
type SecretAccess string

const (
	// SecretAccessAuto collects Secrets whenever Radar's RBAC allows it.
	SecretAccessAuto SecretAccess = "auto"
	// SecretAccessManual collects Secrets only where a cluster admin granted
	// Radar access outside the chart; the chart itself grants none.
	SecretAccessManual SecretAccess = "manual"
	// SecretAccessNone never reads Secrets with Radar's own identities.
	SecretAccessNone SecretAccess = "none"
)

// ParseSecretAccess validates a --secret-access value.
func ParseSecretAccess(v string) (SecretAccess, error) {
	switch SecretAccess(v) {
	case SecretAccessAuto, SecretAccessManual, SecretAccessNone:
		return SecretAccess(v), nil
	}
	return "", fmt.Errorf("invalid --secret-access %q: must be auto, manual or none", v)
}

// ForceDisableSecretCollection is --secret-access=none: Radar starts no
// Secret informer, skips the Secret permission probe, and never reads
// Secrets with its ServiceAccount or its background identities (radar:system,
// the AI reader). Requests made as a person, under their own RBAC, are
// unaffected. Set once at startup.
var ForceDisableSecretCollection bool

// ManualSecretAccess is --secret-access=manual: Radar reads Secrets wherever
// its RBAC allows, as under auto, but the chart grants none, so that is
// wherever a cluster admin granted it. Only what capabilities report changes.
// Set once at startup.
var ManualSecretAccess bool

// SecretCollection is the capabilities value telling clients whether Radar
// collects Secrets.
type SecretCollection string

const (
	SecretCollectionEnabled SecretCollection = "enabled"
	// SecretCollectionManual: Radar collects Secrets only in the namespaces a
	// cluster admin granted it; coverage names the rest.
	SecretCollectionManual           SecretCollection = "manual"
	SecretCollectionDisabledByPolicy SecretCollection = "disabled-by-policy"
)

// CurrentSecretCollection reports the process-wide Secret collection setting.
func CurrentSecretCollection() SecretCollection {
	if ForceDisableSecretCollection {
		return SecretCollectionDisabledByPolicy
	}
	if ManualSecretAccess {
		return SecretCollectionManual
	}
	return SecretCollectionEnabled
}

// SecretCollectionDisabledMessage is the sentence every surface uses to say
// why Secret-derived data is missing.
const SecretCollectionDisabledMessage = "Radar doesn't collect Secrets on this cluster: a cluster admin turned off its access to Secrets (rbac.secretAccess: none)"

// SecretCollectionManualNoAccessMessage says why Secrets are missing under
// --secret-access=manual when Radar found no namespace it may list them in.
const SecretCollectionManualNoAccessMessage = "Radar reads Secrets only in the namespaces a cluster admin granted its ServiceAccount (rbac.secretAccess: manual), and it found none it may list them in"

// ErrSecretCollectionDisabled is returned instead of reading a Secret with
// one of Radar's own identities when Secret collection is turned off.
var ErrSecretCollectionDisabled = errors.New(SecretCollectionDisabledMessage)

// OwnSecretReadBlocked reports whether a Secret read made for user must not
// run: Secret collection is turned off, and the read would use Radar's own
// ServiceAccount (nil user) or one of its background identities. Background
// identities are matched by username alone, whatever groups they carry.
func OwnSecretReadBlocked(user *pkgauth.User) bool {
	return ForceDisableSecretCollection && (user == nil || pkgauth.IsBackgroundUsername(user.Username))
}

// guardOwnSecretRequests makes Radar's own client config refuse every request
// for core Secrets when Secret collection is turned off. Every client Radar
// builds for itself or for a background identity derives from this config,
// so a read that skips its caller's own check still never reaches the API
// server. A person's client is unaffected: an impersonated one names them in
// its Impersonate-User header, and a token one drops this config's transport
// wrappers.
func guardOwnSecretRequests(cfg *rest.Config) {
	if !ForceDisableSecretCollection {
		return
	}
	prefix := ""
	if u, err := url.Parse(cfg.Host); err == nil {
		prefix = strings.TrimSuffix(u.Path, "/")
	}
	// A kubeconfig can make Radar's own identity an impersonated one (`as:`).
	// Requests naming that user are still Radar's own.
	ownUser := cfg.Impersonate.UserName
	cfg.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return &ownSecretGuardTransport{next: rt, pathPrefix: prefix, ownUser: ownUser}
	})
}

type ownSecretGuardTransport struct {
	next       http.RoundTripper
	pathPrefix string // a proxy path in front of the API server, e.g. /k8s/clusters/c-1
	ownUser    string // the user Radar's own config impersonates, if any
}

func (t *ownSecretGuardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if user := req.Header.Get("Impersonate-User"); user != "" && user != t.ownUser && !pkgauth.IsBackgroundUsername(user) {
		return t.next.RoundTrip(req)
	}
	parse := req
	if t.pathPrefix != "" && strings.HasPrefix(req.URL.Path, t.pathPrefix+"/") {
		parse = req.Clone(req.Context())
		parse.URL.Path = strings.TrimPrefix(req.URL.Path, t.pathPrefix)
	}
	info, err := requestInfoFactory.NewRequestInfo(parse)
	if err != nil || (info.IsResourceRequest && info.APIGroup == "" && info.Resource == "secrets") {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, ErrSecretCollectionDisabled
	}
	return t.next.RoundTrip(req)
}
