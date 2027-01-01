package server

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/readreason"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readplan"
	"github.com/skyhook-io/radar/internal/readscope"
	"github.com/skyhook-io/radar/pkg/certs"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/topology"
)

const (
	certExpiryWarningDays  = 30
	certExpiryCriticalDays = 7
)

// Type aliases so existing server code continues to compile unchanged.
type CertificateInfo = topology.CertificateInfo
type SecretCertificateInfo = topology.SecretCertificateInfo
type CertExpiry = topology.CertExpiry

// handleCertificates returns the cluster's unified certificate inventory:
// cert-manager.io Certificate CRs + raw kubernetes.io/tls secrets, deduped and
// health-rated by pkg/certs. Backs Radar Hub's fleet Certs view; the merge
// lives in pkg/certs so the hub stays a thin pivot.
//
// Read pattern mirrors handleListPackages: the ServiceAccount-backed cache
// performs the read (so cert hygiene survives radar:viewer, whose K8s `view`
// role excludes secrets), but the response is post-filtered to the caller's
// RBAC-allowed namespaces. Only public certificate metadata (issuer / domains
// / expiry) is emitted — never tls.key. A cluster without cert-manager simply
// contributes no CR rows; that's not an error.
//
// The body is a bare array of rows. With ?envelope=1 it is a certificatesEnvelope
// instead, which can also say a source wasn't read; the array stays the default
// because Hubs that predate the envelope parse only the array.

// certificatesEnvelope is the ?envelope=1 body.
type certificatesEnvelope struct {
	Items []certs.Cert `json:"items"`
	// TLSSecretsUnchecked says why TLS Secrets weren't read, so certificates
	// kept only in them are missing from Items. Absent means they were read.
	TLSSecretsUnchecked issuesapi.UncheckedReason `json:"tlsSecretsUnchecked,omitempty"`
	// TLSSecretsGaps names the namespaces whose TLS Secrets weren't read when
	// Radar collects Secrets in only some of them, as with
	// rbac.secretAccess: manual, or some are still loading.
	TLSSecretsGaps []resourceapi.Gap `json:"tlsSecretsGaps,omitempty"`
}

// secretReadableNamespaces returns the subset of `namespaces` in which the
// calling user may list Secrets. The shared cache can hold every secret (the SA
// may have cluster-wide secrets RBAC the user lacks), so secret-derived data
// (TLS cert metadata) must be gated per-user even when the namespace is visible.
// Mirrors the secrets gate in preflightResourceList:
//   - nil in → all-namespace access: nil out (all) if the user can list secrets
//     cluster-wide, else empty (none).
//   - slice in → the per-namespace secrets-listable subset (possibly empty).
func (s *Server) secretReadableNamespaces(r *http.Request, namespaces []string) []string {
	readable, _ := s.secretReadableNamespacesDecision(r, namespaces)
	return readable
}

// secretReadableNamespacesDecision is secretReadableNamespaces that also
// reports whether every permission check answered; a failed check leaves its
// namespace out without it being known to be denied.
func (s *Server) secretReadableNamespacesDecision(r *http.Request, namespaces []string) ([]string, bool) {
	if namespaces == nil {
		allowed, decided := s.canReadDecision(r, "", "secrets", "", "list")
		if !allowed {
			return []string{}, decided
		}
		// A cluster-wide grant doesn't reach namespaces blocked in Radar.
		if rest, _, narrowed := k8s.WithoutBlockedSecretNamespaces(k8s.BoundOrCurrent(r.Context()), auth.UserFromContext(r.Context()), "", "secrets", nil); narrowed {
			return rest, decided
		}
		return nil, decided
	}
	return s.filterNamespacesByCanReadDecision(r, "", "secrets", "list", namespaces)
}

// onlyProtectedSecretsUnread reports whether the Secrets a caller can't see in
// namespaces are only those in the namespace Radar protects. readable is
// secretReadableNamespacesDecision's answer for namespaces.
func onlyProtectedSecretsUnread(user *auth.User, namespaces, readable []string) bool {
	protected := k8s.BlockedSecretNamespaces(user, "", "secrets")
	if len(protected) == 0 || readable == nil {
		return false
	}
	if namespaces == nil {
		// Only the protected namespace narrows a cluster-wide grant; without
		// the grant nothing is readable.
		return len(readable) > 0
	}
	unread := slices.DeleteFunc(slices.Clone(namespaces), func(ns string) bool { return slices.Contains(readable, ns) })
	return len(unread) > 0 && !slices.ContainsFunc(unread, func(ns string) bool { return !slices.Contains(protected, ns) })
}

func (s *Server) handleCertificates(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}
	cache := k8s.BoundOrCurrent(r.Context()).ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}

	writeRows := func(rows []certs.Cert, tlsUnchecked issuesapi.UncheckedReason, tlsGaps []resourceapi.Gap) {
		if r.URL.Query().Get("envelope") != "1" {
			s.writeJSON(w, rows)
			return
		}
		s.writeJSON(w, certificatesEnvelope{Items: rows, TLSSecretsUnchecked: tlsUnchecked, TLSSecretsGaps: tlsGaps})
	}

	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		writeRows([]certs.Cert{}, "", nil)
		return
	}

	src := certs.Sources{Now: time.Now().UTC()}

	// cert-manager Certificate CRs. ?group disambiguates from other ecosystems'
	// "Certificate" kinds. An absent CRD (ErrUnknownDynamicKind) just means the
	// cluster doesn't run cert-manager — not an error; the TLS-secret leg still
	// answers. Any OTHER error (RBAC denial, discovery not ready, transient)
	// would silently drop real cert-manager certs, so log it and remember the
	// failure rather than rendering a misleadingly-empty inventory.
	cmFailed, cmInstalled := false, true
	items, err := cache.ListDynamicWithGroup(r.Context(), "certificates", "", "cert-manager.io")
	switch {
	case err == nil:
		for _, it := range items {
			if in := projectCertManagerCert(it.Object); topology.MatchesNamespace(namespaces, in.Namespace) {
				src.CertManager = append(src.CertManager, in)
			}
		}
	case errors.Is(err, k8s.ErrUnknownDynamicKind):
		// cert-manager not installed — expected.
		cmInstalled = false
	default:
		log.Printf("[certificate] cert-manager Certificate list failed: %v", err)
		cmFailed = true
	}

	// With Secret collection turned off and no cert-manager, no source is
	// left: say so rather than answer an empty inventory that reads as
	// "no certificates". With cert-manager, its rows answer and the envelope
	// says TLS Secrets were skipped.
	if k8s.ForceDisableSecretCollection && !cmInstalled {
		s.writeErrorCode(w, readStatusFor(readreason.RadarKindNotCollected), string(readreason.RadarKindNotCollected),
			"Without cert-manager, Radar finds certificates only in TLS Secrets. "+k8s.SecretCollectionDisabledMessage+".")
		return
	}

	// kubernetes.io/tls secrets. We only read tls.crt (the public chain) and
	// emit metadata; tls.key never leaves the cluster. A nil error with no
	// secrets is a benign deferred-cache state; a non-nil error means we
	// genuinely couldn't read secrets.
	//
	// The cache holds every secret (the SA can have cluster-wide secrets RBAC
	// the calling user doesn't), so the TLS leg must respect per-user secrets
	// RBAC — namespace visibility alone is not enough. secretNS is the subset
	// of namespaces in which the user may list secrets (nil = all, empty = none).
	//
	// With Secret collection turned off by policy the leg is skipped, not
	// failed: the envelope says so, and cert-manager rows still answer.
	secFailed := false
	var tlsUnchecked issuesapi.UncheckedReason
	var tlsGaps []resourceapi.Gap
	if k8s.ForceDisableSecretCollection {
		tlsUnchecked = issuesapi.UncheckedReasonCollectionDisabledByPolicy
	} else {
		secretNS := s.secretReadableNamespaces(r, namespaces)
		switch {
		case k8s.ManualSecretAccess && cache.KindReadinessFor(k8score.Secrets) == k8s.KindUnavailable:
			// Under manual with no grant anywhere, Radar collects no Secrets:
			// the admin's choice, not a failure, whoever asks. The gap says
			// so, and cert-manager rows still answer. Without cert-manager
			// nothing is left to answer with.
			if !cmInstalled {
				s.writeErrorCode(w, readStatusFor(readreason.RadarForbidden), string(readreason.RadarForbidden),
					"Without cert-manager, Radar finds certificates only in TLS Secrets. "+k8s.SecretCollectionManualNoAccessMessage+".")
				return
			}
			gap := resourceapi.Gap{Code: readreason.RadarForbidden, Namespaces: resourceapi.AllNames()}
			if namespaces != nil {
				gap = gapOf(readreason.RadarForbidden, namespaces)
			}
			tlsGaps = []resourceapi.Gap{gap}
		case secretNS != nil && len(secretNS) == 0:
			// The caller may list Secrets in no namespace: no TLS Secret is
			// theirs to see.
		default:
			tlsGaps, secFailed = readTLSSecrets(cache, secretNS, &src)
		}
	}

	// An empty result caused by a read error reads as a healthy "no certs"
	// cluster. Surface it so the fleet view marks the cluster errored rather
	// than silently green. This matters most on a cluster without cert-manager,
	// where TLS secrets are the only source: there cmFailed stays false (an
	// absent CRD is benign), so gating on both legs would miss a failed secret
	// read. Gate on "no data AND something errored" instead — which still lets
	// a partial success (one leg returned certs) through.
	result := certs.Aggregate(src)
	if len(result) == 0 && (cmFailed || secFailed) {
		s.writeError(w, http.StatusServiceUnavailable, "certificate inventory temporarily unavailable")
		return
	}

	writeRows(result, tlsUnchecked, tlsGaps)
}

// readTLSSecrets adds the certificates in the TLS Secrets of secretNS (nil:
// every namespace) to src. gaps names the namespaces Radar's cache can't serve
// now; failed is set when the Secret read itself failed.
func readTLSSecrets(cache *k8s.ResourceCache, secretNS []string, src *certs.Sources) (gaps []resourceapi.Gap, failed bool) {
	readable, wholeKindReady, gaps := tlsSecretRead(cache, secretNS)
	var secrets []*corev1.Secret
	var err error
	if wholeKindReady || len(readable) == 0 {
		secrets, err = k8s.NewTopologyResourceProvider(cache).Secrets()
	} else {
		// Secrets still loading in some namespaces: read the ones whose own
		// informers have synced. The rest are already gaps.
		objs, ok := cache.ReadableObjects(k8score.Secrets, readable)
		if !ok {
			gaps = append(gaps, gapOf(readreason.KindSyncPending, readable))
		}
		for _, obj := range objs {
			if sec, isSecret := obj.(*corev1.Secret); isSecret {
				secrets = append(secrets, sec)
			}
		}
	}
	if err != nil {
		log.Printf("[certificate] TLS secret list failed: %v", err)
		return gaps, true
	}
	for _, sec := range secrets {
		if !topology.MatchesNamespace(secretNS, sec.Namespace) {
			continue
		}
		if in, ok := certs.FromTLSSecret(sec); ok {
			src.TLSSecrets = append(src.TLSSecrets, in)
		}
	}
	return gaps, false
}

// tlsSecretRead plans the TLS Secret read for target (nil: every namespace).
// readable lists the namespaces Radar's cache can serve now when the plan
// names them; wholeKindReady says the whole kind can be listed at once. gaps
// names the namespaces it can't serve, with the read reason for each. An
// all-namespaces target on a cache that collects Secrets in only some
// namespaces is checked against every namespace Radar knows, so the ones it
// doesn't collect are named instead of silently narrowing the answer.
func tlsSecretRead(cache *k8s.ResourceCache, target []string) (readable []string, wholeKindReady bool, gaps []resourceapi.Gap) {
	if target == nil && cache.KindNamespaces(k8score.Secrets) != nil {
		if known := namespaceNamesInCache(cache); known != nil {
			target = known
		}
	}
	plan := readplan.Typed(cache, cache.PermissionResult(), k8score.Secrets, target, false)
	for _, part := range plan.Partitions {
		switch {
		case part.Verdict.State != readplan.Readable:
			gaps = append(gaps, partitionGap(part))
		case part.Extent == readplan.NamespaceSet:
			readable = append(readable, part.Namespaces...)
		}
	}
	return readable, plan.WholeKindReady, gaps
}

// projectCertManagerCert maps a cert-manager.io Certificate CR (unstructured)
// to a certs.Input. status.notAfter is absent when the cert has no issued
// secret yet (and during some renewal-failure states), in which case NotAfter
// stays nil (pkg/certs renders it as unknown expiry).
func projectCertManagerCert(obj map[string]any) certs.Input {
	md, _ := obj["metadata"].(map[string]any)
	spec, _ := obj["spec"].(map[string]any)
	status, _ := obj["status"].(map[string]any)
	in := certs.Input{
		Name:       mapString(md, "name"),
		Namespace:  mapString(md, "namespace"),
		SecretName: mapString(spec, "secretName"),
		Source:     certs.SourceCertManager,
	}
	if ir, ok := spec["issuerRef"].(map[string]any); ok {
		in.Issuer = mapString(ir, "name")
	}
	if dns, ok := spec["dnsNames"].([]any); ok {
		for _, d := range dns {
			if ds, ok := d.(string); ok {
				in.Domains = append(in.Domains, ds)
			}
		}
	}
	if na := mapString(status, "notAfter"); na != "" {
		if t, err := time.Parse(time.RFC3339, na); err == nil {
			in.NotAfter = &t
		}
	}
	return in
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// handleSecretCertExpiry returns certificate expiry for all TLS secrets.
// Used by the frontend secrets list to show an "Expires" column without
// parsing certificates client-side.
func (s *Server) handleSecretCertExpiry(w http.ResponseWriter, r *http.Request) {
	if !s.requireConnected(w) {
		return
	}

	cache := k8s.BoundOrCurrent(r.Context()).ResourceCache()
	if cache == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Resource cache not available")
		return
	}

	provider := k8s.NewTopologyResourceProvider(cache)
	namespaces := s.parseNamespacesForUser(r)
	if readscope.NoNamespaceAccess(namespaces) {
		s.writeJSON(w, map[string]CertExpiry{})
		return
	}

	// Cert expiry is read from TLS Secrets — gate by per-user secrets RBAC.
	readable := s.secretReadableNamespaces(r, namespaces)
	if liveSecretRead(r, "secrets", "") {
		s.writeLiveSecretCertExpiry(w, r, readable)
		return
	}
	result, err := topology.GetCertificateExpiry(provider, readable)
	if err != nil {
		log.Printf("[certificate] Failed to get certificate expiry: %v", err)
		s.writeError(w, http.StatusInternalServerError, "Failed to list secrets")
		return
	}

	s.writeJSON(w, result)
}

// writeLiveSecretCertExpiry answers handleSecretCertExpiry from the Secrets
// the caller can read live. namespaces are the ones they may list Secrets in
// (nil: the whole cluster).
func (s *Server) writeLiveSecretCertExpiry(w http.ResponseWriter, r *http.Request, namespaces []string) {
	if namespaces != nil && len(namespaces) == 0 {
		s.writeJSON(w, map[string]CertExpiry{})
		return
	}
	list, err := liveSecretListRead(r.Context(), namespaces, k8s.LiveSecretListDefaultMax)
	if err == nil && len(list.gaps) > 0 {
		// A namespace that failed would show its TLS Secrets with no expiry,
		// which reads like no certificate rather than an unknown one.
		codes := make([]readreason.Code, len(list.gaps))
		for i, gap := range list.gaps {
			codes[i] = gap.Code
		}
		failure := readFailuref(readreason.Primary(codes), "Radar couldn't read certificate expiry in every namespace; refresh to retry")
		failure.gaps = list.gaps
		err = failure
	}
	if err != nil {
		s.writeLiveSecretFailure(w, err, nil)
		return
	}
	s.writeJSON(w, topology.CertificateExpiryOf(list.items, nil))
}

// DashboardCertificateHealth holds aggregate certificate health for the dashboard.
type DashboardCertificateHealth struct {
	Total    int `json:"total"`
	Healthy  int `json:"healthy"`
	Warning  int `json:"warning"`
	Critical int `json:"critical"`
	Expired  int `json:"expired"`
	// Partial: some of the scope's Secrets were not read, by the caller's
	// access or Radar's collection, so the counts may be short.
	Partial bool `json:"partial,omitempty"`
	// Unread: the caller may read Secrets nowhere in scope and no cert-manager
	// Certificate stood in, so the zero counts say nothing. Set with Partial.
	Unread bool `json:"unread,omitempty"`
	// OnlyProtectedUnread: every Secret left unread is in the namespace Radar
	// protects from everyone, which nobody can act on. Set with Partial.
	OnlyProtectedUnread bool `json:"onlyProtectedUnread,omitempty"`
	// CertManager counts the certificates taken from cert-manager Certificates
	// in namespaces whose TLS Secrets weren't read. Other TLS Secrets there
	// stay unknown, so it comes with Partial.
	CertManager int `json:"certManager,omitempty"`
	// Soonest names the certificates that expire first, expired ones included,
	// up to dashboardSoonestCerts of them.
	Soonest []DashboardCertificate `json:"soonest,omitempty"`
}

// DashboardCertificate is one certificate and the days until it expires;
// negative once it has.
type DashboardCertificate struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	DaysLeft  int    `json:"daysLeft"`
}

const dashboardSoonestCerts = 5

func (h *DashboardCertificateHealth) noteSoonest(c DashboardCertificate) {
	i, _ := slices.BinarySearchFunc(h.Soonest, c, func(a, b DashboardCertificate) int {
		if a.DaysLeft != b.DaysLeft {
			return a.DaysLeft - b.DaysLeft
		}
		if a.Namespace != b.Namespace {
			return strings.Compare(a.Namespace, b.Namespace)
		}
		return strings.Compare(a.Name, b.Name)
	})
	if i >= dashboardSoonestCerts {
		return
	}
	h.Soonest = slices.Insert(h.Soonest, i, c)
	if len(h.Soonest) > dashboardSoonestCerts {
		h.Soonest = h.Soonest[:dashboardSoonestCerts]
	}
}

// addCertManagerHealth counts, by expiry, the cert-manager Certificates in
// namespaces (nil: all) that lie outside secretNamespaces (nil: all), where
// the TLS Secret read didn't reach. A Certificate not yet issued has no
// expiry and isn't counted. It returns how many it counted.
// canList says whether the caller may list cert-manager Certificates in a
// namespace: they come from Radar's own cache, and their names reach the caller.
func addCertManagerHealth(ctx context.Context, cache *k8s.ResourceCache, namespaces, secretNamespaces []string, canList func(ns string) bool, health *DashboardCertificateHealth, now time.Time) int {
	if secretNamespaces == nil {
		return 0
	}
	items, err := cache.ListDynamicWithGroup(ctx, "certificates", "", "cert-manager.io")
	if err != nil {
		if !errors.Is(err, k8s.ErrUnknownDynamicKind) {
			log.Printf("[certificate] cert-manager Certificate list failed for dashboard health: %v", err)
		}
		return 0
	}
	added := 0
	for _, it := range items {
		in := projectCertManagerCert(it.Object)
		if in.NotAfter == nil || !topology.MatchesNamespace(namespaces, in.Namespace) || slices.Contains(secretNamespaces, in.Namespace) || !canList(in.Namespace) {
			continue
		}
		added++
		days := int(math.Floor(in.NotAfter.Sub(now).Hours() / 24))
		health.noteSoonest(DashboardCertificate{Namespace: in.Namespace, Name: in.Name, DaysLeft: days})
		switch {
		case !in.NotAfter.After(now):
			health.Expired++
		case days < certExpiryCriticalDays:
			health.Critical++
		case days < certExpiryWarningDays:
			health.Warning++
		default:
			health.Healthy++
		}
	}
	health.Total += added
	health.CertManager += added
	return added
}

// getDashboardCertificateHealth scans TLS secrets in the given
// namespaces and counts by expiry bucket. nil namespaces means
// "every namespace the cache exposes"; an empty slice means none
// (matches the MatchesNamespace contract used throughout this package).
func (s *Server) getDashboardCertificateHealth(cache *k8s.ResourceCache, namespaces []string) *DashboardCertificateHealth {
	if cache == nil {
		return nil
	}

	provider := k8s.NewTopologyResourceProvider(cache)

	expiry, err := topology.GetCertificateExpiry(provider, namespaces)
	if err != nil {
		log.Printf("[certificate] Failed to list secrets for dashboard health: %v", err)
		return nil
	}

	if len(expiry) == 0 {
		return nil
	}

	health := &DashboardCertificateHealth{}
	for key, ce := range expiry {
		health.Total++
		ns, name, _ := strings.Cut(key, "/")
		health.noteSoonest(DashboardCertificate{Namespace: ns, Name: name, DaysLeft: ce.DaysLeft})
		switch {
		case ce.Expired:
			health.Expired++
		case ce.DaysLeft < certExpiryCriticalDays:
			health.Critical++
		case ce.DaysLeft < certExpiryWarningDays:
			health.Warning++
		default:
			health.Healthy++
		}
	}
	return health
}
