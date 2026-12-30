package server

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/ownership"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/topology"
)

// With Secret collection off (--secret-access=none) a signed-in person's
// Secrets list and Secret page are read live as them (k8s.ListSecretsLive,
// k8s.GetSecretLive). Every gate before the read is the cached path's own:
// namespace access, the --namespace-scope pin, explicit namespaces and the
// exact list/get Secrets check in each namespace.

// liveSecretRead reports whether a read of kind is a core Secrets read that
// goes live as the caller.
func liveSecretRead(r *http.Request, kind, group string) bool {
	return informerKeyForKind(kind) == k8score.Secrets && (group == "" || k8s.TypedKindOwnsGroup(kind, group)) && k8s.LiveSecretReadAvailable(auth.UserFromContext(r.Context()))
}

// writeLiveSecretList answers a Secrets list read live as the caller. namespaces
// are the ones the caller may list Secrets in (nil: the whole cluster).
func (s *Server) writeLiveSecretList(w http.ResponseWriter, r *http.Request, conn *k8s.Connection, cache *k8s.ResourceCache, includeSummary bool, target listTarget, namespaces []string, limit int) {
	list, err := liveSecretListRead(r.Context(), namespaces, limit)
	if err != nil {
		s.writeLiveSecretFailure(w, err, &target)
		return
	}
	if readCache(conn) != cache {
		s.writeReadFailure(w, "secrets", errReadHandlesChanged, &target)
		return
	}
	// Live rows belong to this request. Clear them in place to keep the
	// additional memory within the live reader's budget, even for many keys.
	for _, row := range list.items {
		row.StringData = nil
		for key := range row.Data {
			row.Data[key] = nil
		}
	}
	var result any = list.items
	if includeSummary {
		result = applySummaryStrip(result)
	}
	// Core Secrets have no printer columns, so a table-mode list is the same
	// response. Stream the rows to avoid buffering the entire encoded list.
	resp := resourceTableResponse{Items: normalizeNilSlice(result), Coverage: target.coverage(list.read, list.gaps), Kind: "secrets"}
	w.Header().Set("Content-Type", "application/json")
	if err := jsonv2.MarshalWrite(w, resp, json.DefaultOptionsV1()); err != nil {
		log.Printf("[resources] Failed to write the live Secrets list: %v", err)
	}
}

type liveSecretRows struct {
	items []*corev1.Secret
	read  []string
	gaps  []resourceapi.Gap
}

// liveSecretListRead lists Secrets live and sorts what failed into gaps. It
// fails when nothing could be read or the list is over its budget; the error
// is a *resourceReadFailure, or ErrLiveSecretUserTokenRequired as it came.
func liveSecretListRead(ctx context.Context, namespaces []string, limit int) (liveSecretRows, error) {
	if namespaces != nil && len(namespaces) == 0 {
		return liveSecretRows{}, readFailuref(readreason.UserForbidden, "You can't list Secrets in any of the requested namespaces")
	}
	list, err := k8s.ListSecretsLive(ctx, namespaces, limit)
	if errors.Is(err, k8s.ErrLiveSecretUserTokenRequired) {
		return liveSecretRows{}, err
	}
	if err != nil {
		return liveSecretRows{}, liveSecretFailure(err, namespaces, limit)
	}
	rows := liveSecretRows{items: list.Items, read: list.Read}
	codes := make([]readreason.Code, 0, len(list.Failed))
	for code := range list.Failed {
		codes = append(codes, code)
	}
	slices.Sort(codes)
	for _, code := range codes {
		rows.gaps = append(rows.gaps, gapOf(code, list.Failed[code]))
	}
	if list.Read != nil && len(list.Read) == 0 {
		primary := readreason.Primary(codes)
		failure := liveSecretFailure(list.FirstErr[primary], list.Failed[primary], limit)
		failure.gaps = rows.gaps
		return liveSecretRows{}, failure
	}
	return rows, nil
}

// writeLiveSecretFailure answers a failed live Secret read. A person in
// user-token mode whose request carries no token is told that, in the shape
// every other live call uses, rather than that Kubernetes refused them.
func (s *Server) writeLiveSecretFailure(w http.ResponseWriter, err error, target *listTarget) {
	if errors.Is(err, k8s.ErrLiveSecretUserTokenRequired) {
		s.writeError(w, http.StatusForbidden, k8s.UserTokenRequiredMessage)
		return
	}
	s.writeReadFailure(w, "secrets", err, target)
}

// liveSecretFailure words a failed live Secret read. namespaces are the ones
// it reached (nil: the whole cluster).
func liveSecretFailure(err error, namespaces []string, limit int) *resourceReadFailure {
	where := "across the cluster"
	if len(namespaces) == 1 {
		where = fmt.Sprintf("in namespace %q", namespaces[0])
	} else if len(namespaces) > 1 {
		where = "in the requested namespaces"
	}
	if err == nil {
		return readFailuref(readreason.ReadError, "Radar couldn't read Secrets %s from Kubernetes", where)
	}
	refusal, blocked := k8s.BlockedRefusalIn(err.Error())
	switch code := k8s.LiveSecretErrorCode(err); {
	case blocked:
		return readFailuref(readreason.RadarNamespaceProtected, "%s", refusal)
	case code == readreason.RadarCeiling:
		return ceilingReadFailure(err, namespaces)
	case code == readreason.ListTooLarge:
		return &resourceReadFailure{code: code, message: "Too many Secrets to load; select fewer namespaces", limit: limit}
	case code == readreason.UserForbidden:
		return readFailuref(code, "Kubernetes doesn't allow you to list Secrets %s", where)
	case errors.Is(err, context.DeadlineExceeded):
		return readFailuref(readreason.ReadError, "Reading Secrets %s from Kubernetes didn't finish in time; retry with fewer namespaces", where)
	default:
		log.Printf("[resources] Failed to list Secrets live %s: %v", where, err)
		return readFailuref(readreason.ReadError, "Radar couldn't read Secrets %s from Kubernetes", where)
	}
}

// writeLiveSecret answers a Secret page read live as the caller, in the shape
// the cached path serves.
func (s *Server) writeLiveSecret(w http.ResponseWriter, r *http.Request, conn *k8s.Connection, cache *k8s.ResourceCache, namespace, name string) {
	secret, err := k8s.GetSecretLive(r.Context(), namespace, name)
	if err != nil {
		s.writeLiveSecretGetError(w, err, namespace, name)
		return
	}
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	response := topology.ResourceWithRelationships{
		RelatedFindings: issues.CachedStrimziEvidence(conn, secret, s.issueRelatedResourceAccess(r), func(c *ownership.Catalog) ownership.Access { return s.ownershipAccess(r, c) }),
		Resource:        withoutSecretValues(secret),
		Relationships:   s.relationshipsFor(r, secret),
		CertificateInfo: topology.ParseSecretCertificates(secret),
	}
	if readCache(conn) != cache {
		s.writeCollectionFailure(w, "secrets", errReadHandlesChanged)
		return
	}
	s.writeJSON(w, newResourceReadResponse(response))
}

func (s *Server) writeLiveSecretGetError(w http.ResponseWriter, err error, namespace, name string) {
	if errors.Is(err, k8s.ErrLiveSecretUserTokenRequired) {
		s.writeLiveSecretFailure(w, err, nil)
		return
	}
	switch code := k8s.LiveSecretErrorCode(err); code {
	case readreason.ObjectNotFound:
		s.writeErrorCode(w, http.StatusNotFound, string(code), fmt.Sprintf("Secret %q not found in namespace %q", name, namespace))
	case readreason.RadarCeiling:
		s.writeReadFailure(w, "secrets", ceilingReadFailure(err, []string{namespace}), nil)
	case readreason.UserForbidden:
		s.writeReadFailure(w, "secrets", readFailuref(code, "Kubernetes doesn't allow you to get Secret %q in namespace %q", name, namespace), nil)
	default:
		log.Printf("[resources] Failed to read Secret %s/%s live: %v", namespace, name, err)
		s.writeReadFailure(w, "secrets", readFailuref(readreason.ReadError, "Radar couldn't read Secret %q in namespace %q from Kubernetes", name, namespace), nil)
	}
}

// ceilingReadFailure is a live Secret read Radar's ceiling refused in
// namespaces, with what to grant.
func ceilingReadFailure(err error, namespaces []string) *resourceReadFailure {
	failure := readFailuref(readreason.RadarCeiling, "%s: needs secrets in %s.", k8s.RadarCeilingMessage, boundedNamespaces(namespaces))
	if need, ok := k8s.RadarCeilingNeed(err); ok {
		failure.ceiling = &need
	}
	return failure
}

// boundedNamespaces names the first few namespaces and counts the rest.
func boundedNamespaces(namespaces []string) string {
	const shown = 5
	if len(namespaces) <= shown {
		return strings.Join(namespaces, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(namespaces[:shown], ", "), len(namespaces)-shown)
}
