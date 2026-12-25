package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	authnv1 "k8s.io/api/authentication/v1"
	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// Error codes Radar returns for refusals that come from constrained
// impersonation rather than from the user's own permissions.
const (
	ErrorCodeRadarCeiling             = pkgauth.RadarCeilingErrorCode
	ErrorCodeIdentityUnsupported      = pkgauth.IdentityUnsupportedErrorCode
	ErrorCodeImpersonationUnavailable = pkgauth.ImpersonationUnavailableErrorCode
)

// RadarCeilingMessage starts every refusal by the operator's ceiling.
const RadarCeilingMessage = "Not enabled for Radar on this cluster"

const (
	MastersRefusalMessage           = pkgauth.MastersRefusalMessage
	ServiceAccountRefusalMessage    = pkgauth.ServiceAccountRefusalMessage
	ImpersonationUnavailableMessage = "Constrained impersonation isn't available on this cluster (Kubernetes 1.36+, or the feature enabled)."
)

// AccessReason says why an action is not available through Radar.
type AccessReason string

const (
	ReasonUserDenied               AccessReason = "user_denied"
	ReasonRadarCeiling             AccessReason = "radar_ceiling"
	ReasonIdentityUnsupported      AccessReason = "identity_unsupported"
	ReasonCheckFailed              AccessReason = "check_failed"
	ReasonImpersonationUnavailable AccessReason = "impersonation_unavailable"
	// ReasonRadarDisabled: an operator switch on this Radar (such as
	// --disable-helm-write) turned the action off, whatever the permissions.
	ReasonRadarDisabled      AccessReason = "radar_disabled"
	ReasonNamespaceProtected AccessReason = "radar_namespace_protected"
)

// RadarRefusal recognizes a refusal Radar's constrained transport made, by
// the Status reason it sets, never by message text: the API server echoes
// user input (label values, names) into its own messages. Outside
// constrained mode there is no such transport, so nothing is recognized.
func RadarRefusal(err error) (code string, status int, ok bool) {
	var apiStatus apierrors.APIStatus
	if err == nil || !pkgauth.ConstrainedImpersonation() || !errors.As(err, &apiStatus) {
		return "", 0, false
	}
	return refusalCode(string(apiStatus.Status().Reason))
}

func refusalCode(reason string) (string, int, bool) {
	switch reason {
	case ErrorCodeRadarCeiling, ErrorCodeIdentityUnsupported:
		return reason, http.StatusForbidden, true
	case ErrorCodeImpersonationUnavailable:
		return reason, http.StatusServiceUnavailable, true
	}
	return "", 0, false
}

// AccessReasonForError maps a failed access check to its reason.
func AccessReasonForError(err error) AccessReason {
	if err == nil {
		return ""
	}
	code, _, _ := RadarRefusal(err)
	return AccessReasonForCode(code)
}

// AccessReasonForCode maps a refusal's error code to its access reason:
// check_failed for anything that isn't one.
func AccessReasonForCode(code string) AccessReason {
	switch code {
	case ErrorCodeIdentityUnsupported:
		return ReasonIdentityUnsupported
	case ErrorCodeImpersonationUnavailable:
		return ReasonImpersonationUnavailable
	case ErrorCodeRadarCeiling:
		return ReasonRadarCeiling
	}
	return ReasonCheckFailed
}

// ReviewStatusReason maps a SelfSubjectAccessReview answer, sent through a
// user's client, to its reason: empty when allowed.
func ReviewStatusReason(status authv1.SubjectAccessReviewStatus) AccessReason {
	switch {
	case status.Allowed:
		return ""
	case IsBlockedRefusal(status.Reason):
		return ReasonNamespaceProtected
	case status.Reason == string(ReasonRadarCeiling):
		return ReasonRadarCeiling
	case status.EvaluationError != "" && !status.Denied:
		return ReasonCheckFailed
	}
	return ReasonUserDenied
}

// IdentityRefusal returns the refusal for a user Radar must not impersonate
// in constrained mode, or "" when the user is fine or the mode is not
// constrained.
func IdentityRefusal(user *pkgauth.User) string {
	if user == nil {
		return ""
	}
	return pkgauth.ConstrainedIdentityRefusal(user.Username, user.Groups)
}

// ImpersonationBlockReason is the reason every action is refused for user on
// ctx's connection before any check runs: an unsupported identity, or a
// failed startup check. Empty when nothing blocks the user.
func ImpersonationBlockReason(ctx context.Context, user *pkgauth.User) AccessReason {
	if user == nil || !pkgauth.ConstrainedImpersonation() {
		return ""
	}
	if IdentityRefusal(user) != "" {
		return ReasonIdentityUnsupported
	}
	if base := BoundOrCurrent(ctx).Config(); base != nil && impersonationUnavailable(base) {
		return ReasonImpersonationUnavailable
	}
	return ""
}

// ImpersonationBlockError is the refusal Radar's transport gives every request
// made for user while ImpersonationBlockReason blocks them, recorded for the
// request in ctx; nil when nothing blocks the user. Helm returns it before
// sending anything: its reachability check would flatten the refusal into
// "cluster unreachable" and lose the reason.
func ImpersonationBlockError(ctx context.Context, user *pkgauth.User) error {
	var code, message string
	status := http.StatusForbidden
	switch ImpersonationBlockReason(ctx, user) {
	case ReasonIdentityUnsupported:
		code, message = ErrorCodeIdentityUnsupported, IdentityRefusal(user)
	case ReasonImpersonationUnavailable:
		code, message, status = ErrorCodeImpersonationUnavailable, ImpersonationUnavailableMessage, http.StatusServiceUnavailable
	default:
		return nil
	}
	recordRefusal(ctx, refusalRecord{code: code, message: message})
	return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: int32(status), Reason: metav1.StatusReason(code), Message: message}}
}

// ImpersonationSystemGroups returns the groups a SubjectAccessReview for an
// impersonated user should carry in constrained mode: the API server adds
// system:authenticated to every impersonated user, and a review checks only
// the groups it is given. Legacy mode keeps the groups as they are.
func ImpersonationSystemGroups(username string, groups []string) []string {
	if !pkgauth.ConstrainedImpersonation() || username == "" || slices.Contains(groups, "system:authenticated") || slices.Contains(groups, "system:unauthenticated") {
		return groups
	}
	return append(slices.Clone(groups), "system:authenticated")
}

// --- The ceiling ------------------------------------------------------------

func ceilingVerb(verb string) string { return "impersonate-on:user-info:" + verb }

// CeilingAllows asks whether the operator's ceiling lets Radar act on attrs
// for a user, with a SelfSubjectAccessReview by Radar's own identity on the
// constrained verb. Outside constrained mode the ceiling doesn't exist and
// every answer is yes. Answers are cached for a minute per API server and
// credentials, shared by every user.
func CeilingAllows(ctx context.Context, attrs authv1.ResourceAttributes) (bool, error) {
	if !pkgauth.ConstrainedImpersonation() {
		return true, nil
	}
	base := BoundOrCurrent(ctx).Config()
	if base == nil {
		return false, errors.New("K8s config not initialized")
	}
	return ceilingAllows(ctx, base, authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &attrs})
}

// CeilingDecision ANDs the ceiling into a user verdict that already allowed
// the action, returning the reason when the ceiling refuses or can't be read.
func CeilingDecision(ctx context.Context, attrs authv1.ResourceAttributes) (bool, AccessReason) {
	allowed, err := CeilingAllows(ctx, attrs)
	if err != nil {
		log.Printf("[auth] Ceiling check for %s %s failed: %v", SanitizeForLog(attrs.Verb), SanitizeForLog(attrs.Resource), err)
		return false, ReasonCheckFailed
	}
	if !allowed {
		return false, ReasonRadarCeiling
	}
	return true, ""
}

// ceilingCheckConcurrency bounds the ceiling checks PartitionNamespacesByCeiling
// runs at once.
const ceilingCheckConcurrency = 8

// PartitionNamespacesByCeiling splits namespaces by whether the ceiling lets
// Radar do verb on group/resource there as a person, without sending the
// request: allowed, refused, and unchecked (the check failed or ctx ended).
// Checks are Radar's own cached reviews, a few at a time. Each part is sorted.
func PartitionNamespacesByCeiling(ctx context.Context, group, resource, verb string, namespaces []string) (allowed, refused, unchecked []string) {
	allowed, refused, unchecked = []string{}, []string{}, []string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, ceilingCheckConcurrency)
	for _, ns := range namespaces {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := false, ctx.Err()
			if err == nil {
				slots <- struct{}{}
				ok, err = CeilingAllows(ctx, authv1.ResourceAttributes{Namespace: ns, Group: group, Resource: resource, Verb: verb})
				<-slots
			}
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err != nil:
				unchecked = append(unchecked, ns)
			case ok:
				allowed = append(allowed, ns)
			default:
				refused = append(refused, ns)
			}
		}()
	}
	wg.Wait()
	slices.Sort(allowed)
	slices.Sort(refused)
	slices.Sort(unchecked)
	return allowed, refused, unchecked
}

// CeilingRefusalError is the error the constrained transport gives a request
// the ceiling refuses, for one Radar decided not to send.
func CeilingRefusalError(attrs authv1.ResourceAttributes) error {
	status := metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden, Reason: metav1.StatusReason(ErrorCodeRadarCeiling), Message: RadarCeilingMessage + "."}
	if n, ok := CeilingNeedFor(attrs); ok {
		status.Message = RadarCeilingMessage + ": needs " + n.String() + "."
		status.Details = ceilingNeedDetails(n)
	}
	return &apierrors.StatusError{ErrStatus: status}
}

func ceilingAllows(ctx context.Context, base *rest.Config, spec authv1.SelfSubjectAccessReviewSpec) (bool, error) {
	if a := spec.ResourceAttributes; a != nil {
		c := *a
		c.Verb = ceilingVerb(a.Verb)
		spec.ResourceAttributes = &c
	}
	if a := spec.NonResourceAttributes; a != nil {
		c := *a
		c.Verb = ceilingVerb(a.Verb)
		spec.NonResourceAttributes = &c
	}
	return subjectReviewer(base).selfAllowed(ctx, spec)
}

// selfAllowed runs a SelfSubjectAccessReview as Radar's own identity,
// cached like the reviewer's SubjectAccessReviews.
func (r *cachedSubjectReviewer) selfAllowed(ctx context.Context, spec authv1.SelfSubjectAccessReviewSpec) (bool, error) {
	if r.err != nil {
		return false, r.err
	}
	key := "self\x00" + subjectReviewKey(authv1.SubjectAccessReviewSpec{ResourceAttributes: spec.ResourceAttributes, NonResourceAttributes: spec.NonResourceAttributes})
	now := time.Now()
	r.mu.Lock()
	if e, ok := r.entries[key]; ok && now.Before(e.expires) {
		r.mu.Unlock()
		return e.allowed, nil
	}
	r.mu.Unlock()
	result, err := r.client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{Spec: spec}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	if !result.Status.Allowed && result.Status.EvaluationError != "" && !result.Status.Denied {
		return false, errors.New(result.Status.EvaluationError)
	}
	r.mu.Lock()
	if len(r.entries) > 4096 {
		r.entries = map[string]subjectReviewEntry{}
	}
	r.entries[key] = subjectReviewEntry{allowed: result.Status.Allowed, expires: now.Add(systemReviewTTL)}
	r.mu.Unlock()
	return result.Status.Allowed, nil
}

// --- Transport ---------------------------------------------------------------

// constrainedTransport carries a user's requests in constrained mode. It
// refuses unsupported identities and a cluster whose startup check failed
// before sending anything, explains a 403 the ceiling caused, and applies the
// ceiling to the user's own SelfSubjectAccessReviews, so every "can I" Radar
// asks through a user's client answers for Radar, not just for the user.
type constrainedTransport struct {
	next       http.RoundTripper
	base       *rest.Config
	user       *pkgauth.User
	refusal    string
	pathPrefix string
}

func newConstrainedTransport(next http.RoundTripper, base *rest.Config, user *pkgauth.User) *constrainedTransport {
	prefix := ""
	if u, err := url.Parse(base.Host); err == nil {
		prefix = strings.TrimSuffix(u.Path, "/")
	}
	return &constrainedTransport{next: next, base: base, user: user, refusal: IdentityRefusal(user), pathPrefix: prefix}
}

func (t *constrainedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.refusal != "" {
		recordRefusal(req.Context(), refusalRecord{code: ErrorCodeIdentityUnsupported, message: t.refusal})
		return deny(req, t.refusal, metav1.StatusReason(ErrorCodeIdentityUnsupported))
	}
	if impersonationUnavailable(t.base) {
		recordRefusal(req.Context(), refusalRecord{code: ErrorCodeImpersonationUnavailable, message: ImpersonationUnavailableMessage})
		return denyStatus(req, http.StatusServiceUnavailable, ImpersonationUnavailableMessage, metav1.StatusReason(ErrorCodeImpersonationUnavailable))
	}
	review := req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews")
	if review {
		req = req.Clone(req.Context())
		req.Header.Set("Accept", "application/json")
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil || resp == nil {
		return resp, err
	}
	switch {
	case resp.StatusCode == http.StatusForbidden:
		return t.explainForbidden(req, resp), nil
	case review && resp.StatusCode/100 == 2:
		return t.applyCeilingToReview(req, resp), nil
	}
	return resp, nil
}

// explainForbidden replaces a 403 with Radar's ceiling refusal when Radar's
// own SelfSubjectAccessReview for the request's exact attributes says the
// ceiling refused it. Otherwise, or when that check fails, the API server's
// answer stands. When the user's own permissions refuse the request too,
// their denial leads, as it does without a ceiling: a grant would not let
// them do it. A request with a field or label selector keeps the ceiling's
// refusal.
func (t *constrainedTransport) explainForbidden(req *http.Request, resp *http.Response) *http.Response {
	spec, what, ok := t.requestSpec(req)
	if !ok {
		return resp
	}
	allowed, err := ceilingAllows(req.Context(), t.base, spec)
	if err != nil {
		log.Printf("[auth] Could not explain a refused request with the ceiling: %v", err)
		return resp
	}
	if allowed {
		return resp
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	userDenied := !hasSelector(req) && t.userDenies(req.Context(), spec)
	message := RadarCeilingMessage + ": Radar isn't allowed to " + what + "."
	var details *metav1.StatusDetails
	var needed *CeilingNeed
	if spec.ResourceAttributes != nil {
		if n, ok := ceilingNeedForRequest(req.Context(), *spec.ResourceAttributes); ok {
			message = RadarCeilingMessage + ": needs " + n.String() + "."
			details, needed = ceilingNeedDetails(n), &n
			if !userDenied {
				log.Printf("[auth] Ceiling refused %s; needs %s", SanitizeForLog(what), SanitizeForLog(n.String()))
			}
		}
	}
	if userDenied {
		grant := ""
		if needed != nil {
			grant = "; needs " + needed.String()
		}
		log.Printf("[auth] Ceiling refused %s%s; answered with the user's own denial", SanitizeForLog(what), SanitizeForLog(grant))
		status := userForbiddenStatus(t.user.Username, spec)
		recordRefusal(req.Context(), refusalRecord{message: status.Message})
		return forbiddenResponse(req, status)
	}
	recordRefusal(req.Context(), refusalRecord{code: ErrorCodeRadarCeiling, message: message, need: needed})
	return forbiddenResponse(req, metav1.Status{
		TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
		Status:   metav1.StatusFailure,
		Message:  message,
		Reason:   metav1.StatusReason(ErrorCodeRadarCeiling),
		Details:  details,
		Code:     http.StatusForbidden,
	})
}

// userDenies asks whether the user's own permissions refuse spec, with a
// SubjectAccessReview by Radar's own identity on its ordinary client. The API
// server stops at the ceiling, so its 403 does not say. False when the user
// is allowed or the review gives no clear answer, and the ceiling's refusal
// then stands.
func (t *constrainedTransport) userDenies(ctx context.Context, spec authv1.SelfSubjectAccessReviewSpec) bool {
	reviewer := subjectReviewer(t.base)
	if reviewer.err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, userReviewTimeout)
	defer cancel()
	result, err := reviewer.client.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authv1.SubjectAccessReview{Spec: authv1.SubjectAccessReviewSpec{
		User:                  t.user.Username,
		Groups:                ImpersonationSystemGroups(t.user.Username, t.user.Groups),
		ResourceAttributes:    spec.ResourceAttributes,
		NonResourceAttributes: spec.NonResourceAttributes,
	}}, metav1.CreateOptions{})
	return err == nil && ReviewStatusReason(result.Status) == ReasonUserDenied
}

// hasSelector reports whether req narrows a read with a field or label
// selector. A review of the bare verb and resource says nothing about such a
// request: an authorizer may allow the narrowed read alone.
func hasSelector(req *http.Request) bool {
	query := req.URL.Query()
	return query.Get("labelSelector") != "" || query.Get("fieldSelector") != ""
}

// userReviewTimeout bounds the review of the user's own permissions.
var userReviewTimeout = 5 * time.Second

// userForbiddenStatus is the refusal the API server gives a user whose own
// permissions deny spec, in the API server's wording.
func userForbiddenStatus(username string, spec authv1.SelfSubjectAccessReviewSpec) metav1.Status {
	var resource schema.GroupResource
	name := ""
	message := ""
	if a := spec.ResourceAttributes; a != nil {
		resource, name = schema.GroupResource{Group: a.Group, Resource: a.Resource}, a.Name
		kind := a.Resource
		if a.Subresource != "" {
			kind += "/" + a.Subresource
		}
		message = fmt.Sprintf("User %q cannot %s resource %q in API group %q", username, a.Verb, kind, a.Group)
		if a.Namespace != "" {
			message += fmt.Sprintf(" in the namespace %q", a.Namespace)
		} else {
			message += " at the cluster scope"
		}
	} else if a := spec.NonResourceAttributes; a != nil {
		message = fmt.Sprintf("User %q cannot %s path %q", username, a.Verb, a.Path)
	}
	status := apierrors.NewForbidden(resource, name, errors.New(message)).Status()
	status.TypeMeta = metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}
	return status
}

// ceilingCapabilityCause is the StatusCause type that carries a refusal's
// CeilingNeed: one cause per capability, the namespace in Field. Errors keep
// their Status through Radar's clients, so the need reaches every error
// writer without parsing the message.
const ceilingCapabilityCause metav1.CauseType = "RadarCeilingCapability"

func ceilingNeedDetails(n CeilingNeed) *metav1.StatusDetails {
	d := &metav1.StatusDetails{}
	for _, c := range n.Capabilities {
		d.Causes = append(d.Causes, metav1.StatusCause{Type: ceilingCapabilityCause, Message: c, Field: n.Namespace})
	}
	return d
}

// RadarCeilingNeed returns what the operator would grant for the ceiling to
// allow the request err refused, when Radar's transport could name it.
func RadarCeilingNeed(err error) (CeilingNeed, bool) {
	code, _, ok := RadarRefusal(err)
	if !ok || code != ErrorCodeRadarCeiling {
		return CeilingNeed{}, false
	}
	var apiStatus apierrors.APIStatus
	errors.As(err, &apiStatus)
	var out CeilingNeed
	if d := apiStatus.Status().Details; d != nil {
		for _, c := range d.Causes {
			if c.Type == ceilingCapabilityCause {
				out.Capabilities = append(out.Capabilities, c.Message)
				out.Namespace = c.Field
			}
		}
	}
	return out, len(out.Capabilities) > 0
}

func (t *constrainedTransport) requestSpec(req *http.Request) (authv1.SelfSubjectAccessReviewSpec, string, bool) {
	parse := req
	if t.pathPrefix != "" && strings.HasPrefix(req.URL.Path, t.pathPrefix+"/") {
		parse = req.Clone(req.Context())
		parse.URL.Path = strings.TrimPrefix(req.URL.Path, t.pathPrefix)
	}
	info, err := requestInfoFactory.NewRequestInfo(parse)
	if err != nil {
		return authv1.SelfSubjectAccessReviewSpec{}, "", false
	}
	if !info.IsResourceRequest {
		return authv1.SelfSubjectAccessReviewSpec{NonResourceAttributes: &authv1.NonResourceAttributes{Path: info.Path, Verb: info.Verb}}, info.Verb + " " + info.Path, true
	}
	attrs := authv1.ResourceAttributes{Namespace: info.Namespace, Verb: authorizationVerb(info), Group: info.APIGroup, Version: info.APIVersion, Resource: info.Resource, Subresource: info.Subresource, Name: info.Name}
	return authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &attrs}, describeAttributes(attrs), true
}

func describeAttributes(a authv1.ResourceAttributes) string {
	resource := a.Resource
	if a.Group != "" {
		resource += "." + a.Group
	}
	if a.Subresource != "" {
		resource += "/" + a.Subresource
	}
	out := a.Verb + " " + resource
	if a.Name != "" {
		out += " " + strconv.Quote(a.Name)
	}
	if a.Namespace != "" && !(a.Resource == "namespaces" && a.Namespace == a.Name) {
		out += " in namespace " + strconv.Quote(a.Namespace)
	}
	return out
}

// applyCeilingToReview turns an allowed answer into a denial when the
// ceiling refuses the reviewed attributes. The denial carries the reason
// radar_ceiling; a ceiling that can't be read leaves an evaluation error, so
// callers treat the answer as unknown rather than as allowed.
func (t *constrainedTransport) applyCeilingToReview(req *http.Request, resp *http.Response) *http.Response {
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	var review authv1.SelfSubjectAccessReview
	if err == nil {
		err = json.Unmarshal(body, &review)
	}
	if err != nil || (review.Spec.ResourceAttributes == nil && review.Spec.NonResourceAttributes == nil) {
		review.Status = authv1.SubjectAccessReviewStatus{EvaluationError: "Radar couldn't read the permission check"}
	} else if review.Status.Allowed {
		allowed, cerr := ceilingAllows(req.Context(), t.base, review.Spec)
		switch {
		case cerr != nil:
			review.Status = authv1.SubjectAccessReviewStatus{EvaluationError: "Radar couldn't check what this cluster allows it to do: " + cerr.Error()}
		case !allowed:
			review.Status = authv1.SubjectAccessReviewStatus{Allowed: false, Reason: string(ReasonRadarCeiling)}
		}
	}
	out, _ := json.Marshal(review)
	resp.Body = io.NopCloser(bytes.NewReader(out))
	resp.ContentLength = int64(len(out))
	resp.Header = resp.Header.Clone()
	resp.Header.Set("Content-Type", "application/json")
	resp.Header.Del("Content-Encoding")
	resp.Header.Set("Content-Length", strconv.Itoa(len(out)))
	return resp
}

// --- Startup check -------------------------------------------------------------

// ImpersonationProbeIdentity is the user and group Radar impersonates for its
// startup check.
const ImpersonationProbeIdentity = "radar:impersonation-probe"

const (
	impersonationProbeInterval = 5 * time.Minute
	impersonationProbeRetry    = 30 * time.Second
	impersonationProbeTick     = 15 * time.Second
)

// ImpersonationAvailability is the latest startup-check answer for one API
// server and set of credentials. Available is nil until a check got an
// answer from the API server.
type ImpersonationAvailability struct {
	Available *bool
	CheckedAt time.Time
	Message   string
}

type impersonationProbeEntry struct {
	mu          sync.Mutex
	state       ImpersonationAvailability
	lastAttempt time.Time
	running     bool
}

var impersonationProbes sync.Map // reviewerKey -> *impersonationProbeEntry

func impersonationProbeEntryFor(base *rest.Config) *impersonationProbeEntry {
	e, _ := impersonationProbes.LoadOrStore(reviewerKey(base), &impersonationProbeEntry{})
	return e.(*impersonationProbeEntry)
}

// ImpersonationAvailabilityFor returns the latest startup-check answer for
// conn, starting a check in the background when none is fresh.
func ImpersonationAvailabilityFor(conn *Connection) ImpersonationAvailability {
	base := conn.Config()
	if base == nil || !pkgauth.ConstrainedImpersonation() {
		return ImpersonationAvailability{}
	}
	e := impersonationProbeEntryFor(base)
	e.mu.Lock()
	state, due := e.state, e.dueLocked(time.Now())
	e.mu.Unlock()
	if due {
		go probeImpersonation(context.Background(), base)
	}
	return state
}

// impersonationUnchecked reports whether constrained mode's startup check
// has not answered yet for conn: until it does, a cluster without the
// feature still allows every ceiling check, so answers are kept briefly.
func impersonationUnchecked(conn *Connection) bool {
	base := conn.Config()
	if base == nil || !pkgauth.ConstrainedImpersonation() {
		return false
	}
	e, ok := impersonationProbes.Load(reviewerKey(base))
	if !ok {
		return true
	}
	entry := e.(*impersonationProbeEntry)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.state.Available == nil
}

func impersonationUnavailable(base *rest.Config) bool {
	e, ok := impersonationProbes.Load(reviewerKey(base))
	if !ok {
		return false
	}
	entry := e.(*impersonationProbeEntry)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.state.Available != nil && !*entry.state.Available
}

func (e *impersonationProbeEntry) dueLocked(now time.Time) bool {
	if e.running || now.Sub(e.lastAttempt) < impersonationProbeRetry {
		return false
	}
	return e.state.CheckedAt.IsZero() || now.Sub(e.state.CheckedAt) >= impersonationProbeInterval
}

// probeImpersonation impersonates the probe identity and creates a
// SelfSubjectReview. A success means constrained impersonation works through
// the ceiling, and a refusal or other client error means it doesn't (on a
// cluster without the feature, the request falls back to the plain
// impersonate verb the chart no longer grants). No answer, a server error or
// throttling says nothing about the ceiling: it leaves the previous state and
// is retried sooner.
func probeImpersonation(ctx context.Context, base *rest.Config) {
	e := impersonationProbeEntryFor(base)
	e.mu.Lock()
	if e.running {
		e.mu.Unlock()
		return
	}
	e.running = true
	e.lastAttempt = time.Now()
	e.mu.Unlock()

	state, answered := runImpersonationProbe(ctx, base)

	e.mu.Lock()
	e.running = false
	if answered {
		prev := e.state.Available
		e.state = state
		if prev == nil || *prev != *state.Available {
			log.Printf("[auth] Constrained impersonation available: %v", *state.Available)
		}
	}
	e.mu.Unlock()
}

func runImpersonationProbe(ctx context.Context, base *rest.Config) (ImpersonationAvailability, bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cfg := pkgauth.ImpersonatedConfig(base, ImpersonationProbeIdentity, []string{ImpersonationProbeIdentity})
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return ImpersonationAvailability{}, false
	}
	_, err = client.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authnv1.SelfSubjectReview{}, metav1.CreateOptions{})
	now := time.Now()
	if err == nil {
		yes := true
		return ImpersonationAvailability{Available: &yes, CheckedAt: now}, true
	}
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Code >= 500 || status.Status().Code == http.StatusTooManyRequests {
		log.Printf("[auth] Constrained impersonation check got no answer: %v", err)
		return ImpersonationAvailability{}, false
	}
	log.Printf("[auth] Constrained impersonation check refused (HTTP %d): %v", status.Status().Code, err)
	no := false
	return ImpersonationAvailability{Available: &no, CheckedAt: now, Message: ImpersonationUnavailableMessage}, true
}

// RunImpersonationProbeLoop keeps the startup check fresh for the current
// connection: at once, every five minutes after, and within a tick of a
// context switch to a cluster not checked yet. It returns when ctx ends.
func RunImpersonationProbeLoop(ctx context.Context) {
	if !pkgauth.ConstrainedImpersonation() {
		return
	}
	tick := time.NewTicker(impersonationProbeTick)
	defer tick.Stop()
	for {
		if conn := Current(); conn != nil {
			if base := conn.Config(); base != nil {
				e := impersonationProbeEntryFor(base)
				e.mu.Lock()
				due := e.dueLocked(time.Now())
				e.mu.Unlock()
				if due {
					probeImpersonation(ctx, base)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// ImpersonationCapability is the impersonation section of /api/capabilities.
type ImpersonationCapability struct {
	Mode pkgauth.ImpersonationMode
	// Availability is the startup check (constrained only).
	Availability ImpersonationAvailability
	// IdentityRefusal is why Radar won't act for the requesting user.
	IdentityRefusal *IdentityRefusalInfo
}

// IdentityRefusalInfo names why Radar won't act for a user in constrained mode.
type IdentityRefusalInfo struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// MarshalJSON writes the contract's shape: available, checkedAt and message
// only in constrained mode, available null until a check has answered.
func (c ImpersonationCapability) MarshalJSON() ([]byte, error) {
	out := map[string]any{"mode": c.Mode}
	if c.Mode != pkgauth.ImpersonationConstrained {
		return json.Marshal(out)
	}
	out["available"] = c.Availability.Available
	if !c.Availability.CheckedAt.IsZero() {
		out["checkedAt"] = c.Availability.CheckedAt.UTC().Format(time.RFC3339)
	}
	if c.Availability.Message != "" {
		out["message"] = c.Availability.Message
	}
	if c.IdentityRefusal != nil {
		out["identityRefusal"] = c.IdentityRefusal
	}
	return json.Marshal(out)
}

// ImpersonationCapabilityFor describes how Radar impersonates user on conn,
// or nil when it doesn't impersonate (no signed-in user, or user-token mode).
func ImpersonationCapabilityFor(conn *Connection, user *pkgauth.User) *ImpersonationCapability {
	if user == nil || pkgauth.UserTokenMode() {
		return nil
	}
	cfg := pkgauth.CurrentImpersonationConfig()
	out := &ImpersonationCapability{Mode: cfg.Mode}
	if cfg.Mode != pkgauth.ImpersonationConstrained {
		return out
	}
	out.Availability = ImpersonationAvailabilityFor(conn)
	switch IdentityRefusal(user) {
	case MastersRefusalMessage:
		out.IdentityRefusal = &IdentityRefusalInfo{Code: "system_masters", Message: MastersRefusalMessage}
	case ServiceAccountRefusalMessage:
		out.IdentityRefusal = &IdentityRefusalInfo{Code: "service_account", Message: ServiceAccountRefusalMessage}
	}
	return out
}
