package cloud

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"
)

// JoinPhase is where this Radar stands with Radar Cloud, as far as its own
// enroll calls and tunnel dials can tell.
type JoinPhase string

const (
	// JoinConnecting: no answer yet, or a joined Radar between sessions.
	JoinConnecting JoinPhase = "connecting"
	// JoinJoined: a tunnel session is open.
	JoinJoined JoinPhase = "joined"
	// JoinPendingApproval: the Hub holds the cluster until an owner approves it.
	JoinPendingApproval JoinPhase = "pending_approval"
	// JoinKeyRejected: the enrollment key is refused (unknown, deleted,
	// replaced) or the key file does not hold a usable key.
	JoinKeyRejected JoinPhase = "key_rejected"
	// JoinServiceAccountTokenRejected: the Hub refused to let this Radar join with
	// its ServiceAccount token. HubMessage says why, and Refusal narrows it
	// for a Hub that sent no reason.
	JoinServiceAccountTokenRejected JoinPhase = "service_account_token_rejected"
	// JoinTokenRejected: a hand-configured cluster token got a 401.
	JoinTokenRejected JoinPhase = "token_rejected"
	// JoinUnreachable: the request never got an HTTP answer (DNS, TCP, TLS).
	JoinUnreachable JoinPhase = "unreachable"
	// JoinRemoved: an owner removed this cluster in the Hub.
	JoinRemoved JoinPhase = "removed"
	// JoinPlanLimit: the org's plan or license has no room for the cluster.
	JoinPlanLimit JoinPhase = "plan_limit"
	// JoinKeyFull: the enrollment key reached its own cluster limit.
	JoinKeyFull JoinPhase = "key_full"
	// JoinRefused: any other refusal; Reason says which.
	JoinRefused JoinPhase = "refused"
	// JoinStopped: Radar gave up because its Cloud settings cannot work.
	JoinStopped JoinPhase = "stopped"
)

// JoinRefusal narrows JoinRefused to the cases Radar can tell apart.
type JoinRefusal string

const (
	RefusalHubNotReady      JoinRefusal = "hub_not_ready"
	RefusalAlreadyConnected JoinRefusal = "already_connected"
	RefusalRateLimited      JoinRefusal = "rate_limited"
	RefusalNoAgentAddress   JoinRefusal = "no_agent_address"
	RefusalClusterIdentity  JoinRefusal = "cluster_identity"
	RefusalHubError         JoinRefusal = "hub_error"
	RefusalUnexpected       JoinRefusal = "unexpected"

	// With JoinServiceAccountTokenRejected. Empty means the token itself was refused.
	RefusalIdentityTaken     JoinRefusal = "identity_taken"
	RefusalTokenBeforeCutoff JoinRefusal = "token_before_cutoff"
	RefusalJoinNotSetUp      JoinRefusal = "join_not_set_up"
	RefusalJoinOff           JoinRefusal = "join_off"
	// RefusalTokenFile: Radar couldn't read its own token file, so it
	// never asked the Hub.
	RefusalTokenFile JoinRefusal = "token_file"
)

// JoinStatus is the latest outcome of joining Radar Cloud. It carries no
// key, token or raw error, so it is safe to show on a page. HubMessage is
// the Hub's own sanitized explanation, written for whoever runs the cluster.
type JoinStatus struct {
	Phase JoinPhase
	// Host is the address Radar could not reach (JoinUnreachable).
	Host string
	// UntrustedCert: Host answered with a certificate Radar does not trust
	// (JoinUnreachable).
	UntrustedCert bool
	// TokenMode is set with UntrustedCert when this Radar connects with a
	// cluster token: the chart only installs cloud.caBundle with a key.
	TokenMode bool
	// Refusal is set with JoinRefused and JoinServiceAccountTokenRejected.
	Refusal JoinRefusal
	// HubMessage is the Hub's reason for refusing the ServiceAccount token
	// join (JoinServiceAccountTokenRejected), when it sent one.
	HubMessage string
}

var currentJoinStatus atomic.Pointer[JoinStatus]

// CurrentJoinStatus returns the latest join outcome. Before the first
// answer it is JoinConnecting.
func CurrentJoinStatus() JoinStatus {
	if s := currentJoinStatus.Load(); s != nil {
		return *s
	}
	return JoinStatus{Phase: JoinConnecting}
}

func setJoinStatus(s JoinStatus) { currentJoinStatus.Store(&s) }

// RecordJoinStopped marks that Radar stopped trying to join, for a caller
// whose enrollment or tunnel loop returned for good.
func RecordJoinStopped() { setJoinStatus(JoinStatus{Phase: JoinStopped}) }

// keyFileError is a key file that is missing, empty or holds no rhe_ key.
type keyFileError struct{ err error }

func (e *keyFileError) Error() string { return e.err.Error() }
func (e *keyFileError) Unwrap() error { return e.err }

// serviceAccountTokenFileError is a projected ServiceAccount token file that
// is missing, empty or holds no token.
type serviceAccountTokenFileError struct{ err error }

func (e *serviceAccountTokenFileError) Error() string { return e.err.Error() }
func (e *serviceAccountTokenFileError) Unwrap() error { return e.err }

// enrollJoinStatus maps a failed enroll call to a join status. It follows
// classifyEnrollError, which words the same cases for the log. serviceAccountToken
// is set when Radar joins with its ServiceAccount token: it has no key, so a
// refusal is shown with the Hub's reason instead of advice about a key.
func enrollJoinStatus(err error, hubOrigin string, serviceAccountToken bool) JoinStatus {
	var tokenFileErr *serviceAccountTokenFileError
	if errors.As(err, &tokenFileErr) {
		return JoinStatus{Phase: JoinServiceAccountTokenRejected, Refusal: RefusalTokenFile}
	}
	var keyErr *keyFileError
	if errors.As(err, &keyErr) {
		return JoinStatus{Phase: JoinKeyRejected}
	}
	if errors.Is(err, errHubRedirect) {
		return refused(RefusalUnexpected)
	}
	var unreachable *HubUnreachableError
	if errors.As(err, &unreachable) {
		return JoinStatus{Phase: JoinUnreachable, Host: HostOf(hubOrigin), UntrustedCert: untrustedCert(err)}
	}
	var he *EnrollError
	if !errors.As(err, &he) {
		return refused(RefusalUnexpected)
	}
	switch {
	case he.StatusCode == http.StatusUnauthorized && serviceAccountToken:
		return JoinStatus{Phase: JoinServiceAccountTokenRejected, HubMessage: he.HubMessage}
	case he.StatusCode == http.StatusUnauthorized:
		return JoinStatus{Phase: JoinKeyRejected}
	case he.StatusCode == http.StatusPaymentRequired:
		return JoinStatus{Phase: JoinPlanLimit}
	case he.StatusCode == http.StatusForbidden && he.Code == "cluster_removed":
		return JoinStatus{Phase: JoinRemoved}
	case he.StatusCode == http.StatusForbidden && he.Code == "pending_approval":
		return JoinStatus{Phase: JoinPendingApproval}
	case he.StatusCode == http.StatusConflict && he.Code == "key_full":
		return JoinStatus{Phase: JoinKeyFull}
	case he.StatusCode == http.StatusConflict && he.Code == "already_connected":
		return refused(RefusalAlreadyConnected)
	case he.StatusCode == http.StatusConflict && he.Code == "no_agent_address":
		return refused(RefusalNoAgentAddress)
	case he.StatusCode == http.StatusServiceUnavailable && he.Code == "hub_not_ready":
		// Only the Hub's own code means no organization yet; a proxy's 503
		// during an outage carries none.
		return refused(RefusalHubNotReady)
	case he.StatusCode == http.StatusTooManyRequests:
		return refused(RefusalRateLimited)
	case he.StatusCode >= 500:
		return refused(RefusalHubError)
	case serviceAccountToken:
		return serviceAccountTokenRefusal(he)
	default:
		return refused(RefusalUnexpected)
	}
}

// serviceAccountTokenRefusal is a refusal of a ServiceAccount token join that has
// no phase of its own. The Hub words these for the cluster's operator, so
// the page shows its reason rather than an unexplained answer.
func serviceAccountTokenRefusal(he *EnrollError) JoinStatus {
	st := JoinStatus{Phase: JoinServiceAccountTokenRejected, HubMessage: he.HubMessage, Refusal: RefusalUnexpected}
	switch {
	case he.StatusCode == http.StatusForbidden && he.Code == "identity_mismatch":
		st.Refusal = RefusalIdentityTaken
	case he.StatusCode == http.StatusForbidden && he.Code == "token_issued_before_cutoff":
		st.Refusal = RefusalTokenBeforeCutoff
	case he.StatusCode == http.StatusConflict && he.Code == "cluster_api_join_unavailable":
		st.Refusal = RefusalJoinNotSetUp
	case he.StatusCode == http.StatusNotFound:
		// The Hub answers 404 when Cluster API join is off, and a Hub
		// without the feature has no such route.
		st.Refusal = RefusalJoinOff
	}
	return st
}

// tunnelJoinStatus maps a failed tunnel dial to a join status. An enrolled
// token that is refused is not shown: the enroller joins again for a new one.
func tunnelJoinStatus(err error, agentURL string, enrolled bool) JoinStatus {
	var answered *handshakeStatusError
	if !errors.As(err, &answered) {
		untrusted := untrustedCert(err)
		return JoinStatus{Phase: JoinUnreachable, Host: HostOf(agentURL), UntrustedCert: untrusted, TokenMode: untrusted && !enrolled}
	}
	switch {
	case answered.status == http.StatusUnauthorized && enrolled:
		return JoinStatus{Phase: JoinConnecting}
	case answered.status == http.StatusUnauthorized:
		return JoinStatus{Phase: JoinTokenRejected}
	case answered.status >= 500:
		return refused(RefusalHubError)
	default:
		return refused(RefusalUnexpected)
	}
}

func refused(r JoinRefusal) JoinStatus { return JoinStatus{Phase: JoinRefused, Refusal: r} }

// HostOf is the host[:port] of raw, never its path or query, which can
// carry a credential.
func HostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Host
}

// joinHub is the Radar Cloud API this process joins, recorded so the page
// can ask it for its browser address.
type joinHub struct {
	origin string
	tls    *tls.Config
}

var currentJoinHub atomic.Pointer[joinHub]

func setJoinHub(origin string, tlsCfg *tls.Config) {
	currentJoinHub.Store(&joinHub{origin: origin, tls: tlsCfg})
}

var (
	frontendMu        sync.Mutex
	frontendOrigin    string // the API origin frontendURL was read from
	frontendURL       string
	frontendFailedAt  time.Time
	frontendLookingUp bool
)

// frontendRetryAfter spaces lookups after a failed one, so a page load does
// not wait on an unreachable Hub every time.
var frontendRetryAfter = time.Minute

const frontendLookupTimeout = 3 * time.Second

// HubFrontendURL returns the browser address of the Radar Cloud this Radar
// joins, from its /api/config. It is read once and kept; false when no Hub
// is configured yet or the lookup failed.
func HubFrontendURL(ctx context.Context) (string, bool) {
	hub := currentJoinHub.Load()
	if hub == nil {
		return "", false
	}
	frontendMu.Lock()
	if frontendOrigin == hub.origin {
		if frontendURL != "" {
			url := frontendURL
			frontendMu.Unlock()
			return url, true
		}
		// Another page load is looking it up, or it failed moments ago.
		if frontendLookingUp || time.Since(frontendFailedAt) < frontendRetryAfter {
			frontendMu.Unlock()
			return "", false
		}
	}
	frontendOrigin, frontendURL, frontendLookingUp = hub.origin, "", true
	frontendMu.Unlock()

	client := &AgentStatusClient{ConnectClient: NewConnectClient(hub.origin)}
	client.HTTP.Timeout = frontendLookupTimeout
	if hub.tls != nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = hub.tls
		client.HTTP.Transport = transport
	}
	// Not the page request's context: a reload must not count as a failure.
	lookupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), frontendLookupTimeout)
	defer cancel()
	got, err := client.GetFrontendURL(lookupCtx)

	frontendMu.Lock()
	defer frontendMu.Unlock()
	frontendLookingUp = false
	if frontendOrigin != hub.origin {
		return "", false
	}
	if err != nil {
		frontendFailedAt = time.Now()
		return "", false
	}
	frontendURL = got
	return got, true
}
