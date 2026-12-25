package issues

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/configrefs"
)

const certificateRequestRevisionAnnotation = "cert-manager.io/certificate-revision"

// chainGap is why a kind on the issuance chain couldn't be read. A gap is
// never evidence that the object doesn't exist.
type chainGap int

const (
	chainRead chainGap = iota
	chainDenied
	chainUnread
)

// issuanceExplanation is where a Certificate's current issuance attempt
// stands, from the deepest object the caller can read.
type issuanceExplanation struct {
	// Blocker is the object the attempt stopped at, unset when only the
	// Certificate itself says anything.
	Blocker Ref
	// Failed is set when cert-manager or the certificate authority recorded a
	// failure, as opposed to an attempt that is still waiting.
	Failed bool
	// IssuerMissing is set when the issuer was looked for and doesn't exist.
	IssuerMissing bool
	Message       string
	Action        string
	// Attempt lists the request, order and challenge of this attempt.
	Attempt []Ref
}

type chainListing struct {
	items []*unstructured.Unstructured
	// byOwner holds the items by namespace and controller UID.
	byOwner map[string][]*unstructured.Unstructured
	gap     chainGap
}

// certManagerChain reads the objects behind a Certificate's issuance for one
// compose, each kind and namespace at most once. Every read is authorized for
// the caller first by the rules that open these objects' own pages (namespace
// access, or the caller's own list access for ClusterIssuers), so an
// explanation holds nothing they couldn't open; a
// compose without an authorizer explains from the Certificate alone.
type certManagerChain struct {
	p     Provider
	f     Filters
	lists map[EvidenceRead]chainListing
}

func newCertManagerChain(p Provider, f Filters) *certManagerChain {
	return &certManagerChain{p: p, f: f, lists: map[EvidenceRead]chainListing{}}
}

func (c *certManagerChain) list(group, resource, kind, namespace string) chainListing {
	read := EvidenceRead{Group: group, Resource: resource, Namespace: namespace, Verb: "list"}
	if got, ok := c.lists[read]; ok {
		return got
	}
	got := c.read(read, kind)
	got.byOwner = map[string][]*unstructured.Unstructured{}
	for _, u := range got.items {
		if ref := metav1.GetControllerOf(u); ref != nil && ref.UID != "" {
			key := u.GetNamespace() + "/" + string(ref.UID)
			got.byOwner[key] = append(got.byOwner[key], u)
		}
	}
	c.lists[read] = got
	return got
}

func (c *certManagerChain) read(read EvidenceRead, kind string) chainListing {
	if c.f.CanReadEvidence == nil {
		return chainListing{gap: chainUnread}
	}
	// Some surfaces open related objects by stricter rules than they list them.
	// Asked for the kind and before the list, so the answer is the same whether
	// or not an object exists.
	if !c.f.CanReadEvidence(read) || c.f.CanReadRelated != nil && !c.f.CanReadRelated(Ref{Group: read.Group, Kind: kind, Namespace: read.Namespace}) {
		return chainListing{gap: chainDenied}
	}
	gvr := schema.GroupVersionResource{Group: read.Group, Version: "v1", Resource: read.Resource}
	// Asked before the list: a sync that finishes in between would pass off an
	// empty list as proof that nothing exists. The list still starts the watch.
	synced := true
	if sp, ok := c.p.(dynamicSyncProvider); ok {
		synced = sp.DynamicNamespaceSynced(gvr, read.Namespace)
	}
	items, err := c.p.ListDynamicReadOnly(gvr, read.Namespace)
	if err != nil || !synced {
		return chainListing{gap: chainUnread}
	}
	return chainListing{items: items}
}

func (c *certManagerChain) ownedBy(group, resource, kind string, owner *unstructured.Unstructured) chainListing {
	got := c.list(group, resource, kind, owner.GetNamespace())
	return chainListing{items: got.byOwner[owner.GetNamespace()+"/"+string(owner.GetUID())], gap: got.gap}
}

// currentRequest returns the CertificateRequest of the attempt in progress or
// last failed, chosen the way cert-manager chooses it: owned by this
// Certificate, for the revision after the issued one. A failed request older
// than the current Issuing=True belongs to the previous attempt, and
// cert-manager is about to replace it; so is one for an issuer the
// Certificate no longer names. After a failure (Issuing=False), a request that
// didn't fail isn't the one that ended the attempt: retrying a denied request
// can fail on the old denial just as its replacement is created, and nothing
// acts on the replacement, signed or not, until the next retry.
func (c *certManagerChain) currentRequest(cert *unstructured.Unstructured) (*unstructured.Unstructured, chainGap) {
	owned := c.ownedBy(configrefs.CertManagerGroup, "certificaterequests", "CertificateRequest", cert)
	if owned.gap != chainRead {
		return nil, owned.gap
	}
	revision, _, _ := unstructured.NestedInt64(cert.Object, "status", "revision")
	issuing, issuingSince, issuingSinceKnown := certManagerCondition(cert, "Issuing")
	var current []*unstructured.Unstructured
	for _, req := range owned.items {
		if req.GetDeletionTimestamp() != nil {
			continue
		}
		if n, err := strconv.ParseInt(req.GetAnnotations()[certificateRequestRevisionAnnotation], 10, 64); err != nil || n != revision+1 {
			continue
		}
		if issuerRefOf(req) != issuerRefOf(cert) {
			continue
		}
		ready, _ := conditions.Find(req, "Ready")
		if issuing.Status == "False" && !requestFailed(req) {
			continue
		}
		if issuing.Status == "True" && issuingSinceKnown && ready.Reason == "Failed" {
			failed, _, _ := unstructured.NestedString(req.Object, "status", "failureTime")
			if at, err := time.Parse(time.RFC3339, failed); err == nil && at.Before(issuingSince) {
				continue
			}
		}
		current = append(current, req)
	}
	// cert-manager doesn't act on several requests for one revision, and
	// neither can be called the current one.
	if len(current) != 1 {
		return nil, chainRead
	}
	return current[0], chainRead
}

// hasRequest reports whether the Certificate owns any request, of whatever
// attempt. Meaningful only once the requests were read.
func (c *certManagerChain) hasRequest(cert *unstructured.Unstructured) bool {
	return len(c.ownedBy(configrefs.CertManagerGroup, "certificaterequests", "CertificateRequest", cert).items) > 0
}

// requestFailed reports whether the request is in one of the states in which
// cert-manager fails an attempt.
func requestFailed(req *unstructured.Unstructured) bool {
	ready, _ := conditions.Find(req, "Ready")
	denied, _ := conditions.Find(req, "Denied")
	invalid, _ := conditions.Find(req, "InvalidRequest")
	return ready.Reason == "Failed" || denied.Status == "True" || invalid.Status == "True"
}

type issuerRef struct{ group, kind, name string }

func issuerRefOf(u *unstructured.Unstructured) issuerRef {
	var ref issuerRef
	ref.group, _, _ = unstructured.NestedString(u.Object, "spec", "issuerRef", "group")
	ref.kind, _, _ = unstructured.NestedString(u.Object, "spec", "issuerRef", "kind")
	ref.name, _, _ = unstructured.NestedString(u.Object, "spec", "issuerRef", "name")
	ref.group = cmp.Or(ref.group, configrefs.CertManagerGroup)
	ref.kind = cmp.Or(ref.kind, "Issuer")
	return ref
}

func (r issuerRef) builtin() bool {
	return r.group == configrefs.CertManagerGroup && (r.kind == "Issuer" || r.kind == "ClusterIssuer")
}

func (r issuerRef) String() string {
	if r.builtin() {
		return fmt.Sprintf("%s %q", r.kind, r.name)
	}
	return fmt.Sprintf("%s.%s %q", r.kind, r.group, r.name)
}

// explain says why the Certificate's current attempt hasn't produced a
// certificate. ok is false when nothing says more than the Ready condition.
func (c *certManagerChain) explain(cert *unstructured.Unstructured) (issuanceExplanation, bool) {
	issuing, _, _ := certManagerCondition(cert, "Issuing")
	req, gap := c.currentRequest(cert)
	if req == nil {
		ref := issuerRefOf(cert)
		switch {
		// With server-side apply, cert-manager records a success this way too.
		case issuing.Status == "False" && issuing.Reason != "Issued":
			return issuanceExplanation{
				Failed:  true,
				Message: withReport("The last attempt to issue this certificate failed", issuing.Message) + gapNote(gap, "CertificateRequests", cert.GetNamespace()),
				Action:  "Fix what is reported. " + retryAdvice(cert, issuing.Message),
			}, true
		case issuing.Status == "True" && gap != chainRead:
			return issuanceExplanation{
				Message: fmt.Sprintf("cert-manager is trying to issue this certificate from %s and hasn't finished.%s", ref, gapNote(gap, "CertificateRequests", cert.GetNamespace())),
				Action:  fmt.Sprintf("Check the Certificate's newest CertificateRequest and %s, or ask someone who can read them.", ref),
			}, true
		case issuing.Status == "True" && !c.hasRequest(cert):
			return issuanceExplanation{
				Message: "cert-manager hasn't created a request for this certificate yet.",
				Action:  fmt.Sprintf("Read the events of Certificate %q and the cert-manager controller's logs. A quota or an admission policy can keep cert-manager from creating the CertificateRequest.", cert.GetName()),
			}, true
		}
		return issuanceExplanation{}, false
	}

	reqRef := chainRef(req, configrefs.CertManagerGroup, "CertificateRequest")
	out := issuanceExplanation{Blocker: reqRef, Attempt: []Ref{reqRef}}
	ref := issuerRefOf(req)
	ready, _ := conditions.Find(req, "Ready")

	if denied, _ := conditions.Find(req, "Denied"); denied.Status == "True" {
		out.Failed = true
		out.Message = withReport("An approval policy denied this certificate", denied.Message)
		// A retry can fail on the old denial before cert-manager replaces the
		// request, so after a policy change it has to go first.
		out.Action = fmt.Sprintf("Change the Certificate to meet the policy, and cert-manager tries again right away. If you change the policy instead, delete CertificateRequest %q, then %s", req.GetName(), renewStep(cert))
		return out, true
	}
	if invalid, _ := conditions.Find(req, "InvalidRequest"); invalid.Status == "True" {
		out.Failed = true
		out.Message = withReport("cert-manager rejected the request for this certificate as invalid", invalid.Message)
		out.Action = "Correct the Certificate's spec, and cert-manager tries again right away."
		return out, true
	}
	if ready.Status == "True" {
		out.Blocker = Ref{}
		out.Message = fmt.Sprintf("%s signed the certificate, but cert-manager hasn't stored it in its Secret.", ref)
		out.Action = "Check the cert-manager controller's logs, and that no other Certificate writes the same Secret."
		return out, true
	}

	orders := c.ownedBy(configrefs.CertManagerACMEGroup, "orders", "Order", req)
	order := currentOrder(orders.items, ready.Message)
	if order != nil {
		out.Attempt = append(out.Attempt, chainRef(order, configrefs.CertManagerACMEGroup, "Order"))
		// A failed request is over, whatever its Order still waits for.
		withOrder := out
		if c.explainOrder(cert, order, ref, &withOrder) && (withOrder.Failed || ready.Reason != "Failed") {
			return withOrder, true
		}
	}

	if ready.Reason == "Failed" {
		out.Failed = true
		out.Message = withReport(fmt.Sprintf("%s could not issue the certificate", ref), ready.Message)
		if ordersMatter(ready.Message, orders.gap) {
			out.Message += gapNote(orders.gap, "Orders", cert.GetNamespace())
		}
		out.Action = "Fix what is reported. " + retryAdvice(cert, ready.Message)
		return out, true
	}

	// Only cert-manager's own Failed ends an attempt. Another issuer's reason
	// is still its failure report, but cert-manager keeps waiting on it.
	if ready.Status == "False" && ready.Reason != "" && !conditions.IsInProgressForIssues(ready.Reason) {
		out.Failed = true
		out.Message = withReport(fmt.Sprintf("%s reports a problem with the request for this certificate", ref), cmp.Or(ready.Message, ready.Reason))
		out.Action = fmt.Sprintf("Fix what is reported on %s.", ref)
		return out, true
	}

	issuerGap := chainRead
	if ref.builtin() && order == nil {
		var blocked bool
		if blocked, issuerGap = c.explainIssuer(cert, ref, &out); blocked {
			return out, true
		}
	}

	if approved, _ := conditions.Find(req, "Approved"); approved.Status != "True" {
		out.Message = fmt.Sprintf("CertificateRequest %q is waiting for approval; nothing is signed until it is approved.", req.GetName())
		out.Action = "Check the approval controller in this cluster, such as approver-policy."
		if !ref.builtin() {
			out.Action = fmt.Sprintf("cert-manager approves requests for its own issuers by default. For %s, check that its controller is installed, then give cert-manager permission to approve its requests or check the approval controller in this cluster.", ref)
		}
		return out, true
	}

	if ready.Status == "" {
		out.Message = fmt.Sprintf("Nothing has responded to CertificateRequest %q yet; it is waiting for %s.", req.GetName(), ref)
		out.Action = fmt.Sprintf("Check that the controller for %s is running and read its logs.", ref)
	} else {
		out.Message = withReport(fmt.Sprintf("The certificate is still waiting for %s", ref), ready.Message)
		out.Action = fmt.Sprintf("Check %s and the events of CertificateRequest %q.", ref, req.GetName())
	}
	if ordersMatter(ready.Message, orders.gap) {
		out.Message += gapNote(orders.gap, "Orders", cert.GetNamespace())
	} else {
		out.Message += issuerGapNote(issuerGap, ref, cert)
	}
	return out, true
}

// explainIssuer fills out when the request's issuer is missing or not ready.
func (c *certManagerChain) explainIssuer(cert *unstructured.Unstructured, ref issuerRef, out *issuanceExplanation) (bool, chainGap) {
	resource, namespace, where := "issuers", cert.GetNamespace(), fmt.Sprintf(" in namespace %q", cert.GetNamespace())
	if ref.kind == "ClusterIssuer" {
		resource, namespace, where = "clusterissuers", "", ""
	}
	got := c.list(ref.group, resource, ref.kind, namespace)
	if got.gap != chainRead {
		return false, got.gap
	}
	idx := slices.IndexFunc(got.items, func(u *unstructured.Unstructured) bool {
		return u.GetName() == ref.name && u.GetNamespace() == namespace
	})
	if idx < 0 {
		// The request stays the blocker: there is no issuer to link to.
		out.IssuerMissing = true
		out.Message = fmt.Sprintf("%s doesn't exist%s, so nothing can issue this certificate.", ref, where)
		out.Action = fmt.Sprintf("Create %s, or change the Certificate's spec.issuerRef to an issuer that exists.", ref)
		if ref.kind == "Issuer" {
			out.Action += " If you meant a ClusterIssuer, set spec.issuerRef.kind to ClusterIssuer."
		}
		return true, chainRead
	}
	ready, _ := conditions.Find(got.items[idx], "Ready")
	if ready.Status == "True" {
		return false, chainRead
	}
	out.Blocker = Ref{Group: ref.group, Kind: ref.kind, Namespace: namespace, Name: ref.name}
	out.Message = withReport(fmt.Sprintf("%s isn't ready, so it can't issue this certificate", ref), ready.Message)
	out.Action = fmt.Sprintf("Fix %s. cert-manager continues on its own once it is ready.", ref)
	return true, chainRead
}

// explainOrder fills out from an ACME Order and its Challenges, and reports
// whether they say more than the request does.
func (c *certManagerChain) explainOrder(cert, order *unstructured.Unstructured, ref issuerRef, out *issuanceExplanation) bool {
	state, _, _ := unstructured.NestedString(order.Object, "status", "state")
	if state == "valid" {
		return false
	}
	challenges := c.ownedBy(configrefs.CertManagerACMEGroup, "challenges", "Challenge", order)
	open := openChallenges(challenges.items)
	for _, ch := range open {
		out.Attempt = append(out.Attempt, chainRef(ch, configrefs.CertManagerACMEGroup, "Challenge"))
	}
	orderFailed := acmeFailed(state)
	if len(open) > 0 {
		chState, _, _ := unstructured.NestedString(open[0].Object, "status", "state")
		// cert-manager can give up on a domain check that the certificate
		// authority still accepts; the Order then moves on without it.
		if acmeFailed(chState) && state != "ready" && state != "processing" {
			c.explainChallenge(cert, open, state, out)
			return true
		}
	}
	issuerNote := ""
	// Orders and Challenges make no progress without a working issuer.
	if !orderFailed && ref.builtin() {
		blocked, gap := c.explainIssuer(cert, ref, out)
		if blocked {
			return true
		}
		issuerNote = issuerGapNote(gap, ref, cert)
	}
	if len(open) > 0 && (state == "pending" || state == "") {
		c.explainChallenge(cert, open, state, out)
		return true
	}
	reason, _, _ := unstructured.NestedString(order.Object, "status", "reason")
	out.Blocker = chainRef(order, configrefs.CertManagerACMEGroup, "Order")
	note := gapNote(challenges.gap, "Challenges", cert.GetNamespace())
	if state == "ready" || state == "processing" {
		out.Message = withReport("The domain checks passed, but the certificate authority hasn't issued the certificate yet", reason)
		out.Action = fmt.Sprintf("Read the events of Order %q and the cert-manager controller's logs.", order.GetName())
		return true
	}
	if orderFailed {
		out.Failed = true
		out.Message = withReport("The certificate authority didn't complete the order", cmp.Or(reason, "the order is "+state)) + note
		out.Action = "Fix what is reported. " + retryAdvice(cert, reason)
		return true
	}
	switch {
	case reason != "":
		out.Message = withReport("The order with the certificate authority hasn't gone through yet", reason) + note
		out.Action = fmt.Sprintf("Fix what is reported. If it doesn't clear, read the events of Order %q.", order.GetName())
	case note != "":
		out.Message = "The certificate authority hasn't confirmed yet that you control the domains on this certificate." + note
		out.Action = fmt.Sprintf("Check the Challenges of Order %q, or ask someone who can read them.", order.GetName())
	case len(challenges.items) > 0:
		out.Message = "The order with the certificate authority is still pending."
		out.Action = fmt.Sprintf("Read the events of Order %q and the cert-manager controller's logs.", order.GetName())
	default:
		out.Message = "cert-manager hasn't started the domain checks for this certificate." + issuerNote
		out.Action = fmt.Sprintf("Read the events of Order %q: cert-manager reports only there, or in its logs, that no HTTP-01 or DNS-01 solver on the issuer matches the domain, or that the certificate authority is failing.", order.GetName())
	}
	return true
}

func (c *certManagerChain) explainChallenge(cert *unstructured.Unstructured, open []*unstructured.Unstructured, orderState string, out *issuanceExplanation) {
	ch := open[0]
	domain, _, _ := unstructured.NestedString(ch.Object, "spec", "dnsName")
	checkedDomain := domain
	if wildcard, _, _ := unstructured.NestedBool(ch.Object, "spec", "wildcard"); wildcard {
		domain = "*." + domain
	}
	method, _, _ := unstructured.NestedString(ch.Object, "spec", "type")
	reason, _, _ := unstructured.NestedString(ch.Object, "status", "reason")
	presented, _, _ := unstructured.NestedBool(ch.Object, "status", "presented")
	out.Blocker = chainRef(ch, configrefs.CertManagerACMEGroup, "Challenge")
	state, _, _ := unstructured.NestedString(ch.Object, "status", "state")
	out.Failed = acmeFailed(state)

	fix := "Fix what is reported"
	switch {
	case state == "errored":
		// The check itself couldn't run; the domain may be set up correctly.
	case method == "HTTP-01":
		fix = fmt.Sprintf("Make sure %s resolves to this cluster and that requests under http://%s/.well-known/acme-challenge/ reach it on port 80, both from the certificate authority the issuer uses (for a public one, from the internet) and from the cert-manager Pod, which normally checks first (the full path ends with the spec.token of Challenge %q)", checkedDomain, checkedDomain, ch.GetName())
	case method == "DNS-01":
		fix = fmt.Sprintf("Make sure cert-manager can create the TXT record _acme-challenge.%s and that the certificate authority can look it up (for a public one, in public DNS)", checkedDomain)
	}
	switch {
	case out.Failed:
		retry := retryAdvice(cert, reason)
		if !acmeFailed(orderState) {
			retry = stalledOrderAdvice(cmp.Or(orderState, "pending"), out.Attempt[0].Name, reason)
		}
		out.Message = withReport(fmt.Sprintf("The domain check for %s failed", domain), reason)
		out.Action = fix + ". " + retry
	case reason == "":
		out.Message = fmt.Sprintf("The domain check for %s hasn't finished, and cert-manager gives no reason.", domain)
		out.Action = fmt.Sprintf("Read the events of Challenge %q and the cert-manager controller's logs.", ch.GetName())
	case !presented:
		out.Message = withReport(fmt.Sprintf("cert-manager couldn't set up the %s domain check for %s", method, domain), reason)
		out.Action = "Fix what is reported, usually the solver settings on the issuer. cert-manager keeps trying and continues on its own."
	default:
		out.Message = withReport(fmt.Sprintf("The domain check for %s hasn't passed yet", domain), reason)
		out.Action = fix + ". cert-manager keeps checking and continues on its own."
	}
	if others := len(open) - 1; others == 1 {
		out.Message += " 1 other domain check is also unfinished."
	} else if others > 1 {
		out.Message += fmt.Sprintf(" %d other domain checks are also unfinished.", others)
	}
}

// openChallenges returns the Challenges that haven't passed, failed ones
// first, then those that report a reason.
func openChallenges(items []*unstructured.Unstructured) []*unstructured.Unstructured {
	rank := func(u *unstructured.Unstructured) int {
		state, _, _ := unstructured.NestedString(u.Object, "status", "state")
		reason, _, _ := unstructured.NestedString(u.Object, "status", "reason")
		switch {
		case acmeFailed(state):
			return 0
		case reason != "":
			return 1
		}
		return 2
	}
	var open []*unstructured.Unstructured
	for _, u := range items {
		if state, _, _ := unstructured.NestedString(u.Object, "status", "state"); state != "valid" {
			open = append(open, u)
		}
	}
	slices.SortFunc(open, func(a, b *unstructured.Unstructured) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), cmp.Compare(a.GetName(), b.GetName()))
	})
	return open
}

func acmeFailed(state string) bool {
	return state == "invalid" || state == "expired" || state == "errored"
}

// currentOrder returns the request's Order. Changing the ACME profile leaves
// several; the request's own message then names the one it waits for.
func currentOrder(items []*unstructured.Unstructured, message string) *unstructured.Unstructured {
	if len(items) == 1 {
		return items[0]
	}
	for _, u := range items {
		if strings.Contains(message, `"`+u.GetName()+`"`) || strings.Contains(message, "/"+u.GetName()+":") {
			return u
		}
	}
	return nil
}

// ordersMatter keeps an unread Order out of the answer for issuers that never
// create one; an ACME request's own message names its Order.
func ordersMatter(message string, gap chainGap) bool {
	return gap != chainRead && strings.Contains(strings.ToLower(message), "order")
}

func gapNote(gap chainGap, kinds, namespace string) string {
	where := ""
	if namespace != "" {
		where = fmt.Sprintf(" in namespace %q", namespace)
	}
	switch gap {
	case chainDenied:
		return fmt.Sprintf(" You don't have access to %s%s, which may say more.", kinds, where)
	case chainUnread:
		return fmt.Sprintf(" Radar couldn't read %s%s, which may say more.", kinds, where)
	}
	return ""
}

func issuerGapNote(gap chainGap, ref issuerRef, cert *unstructured.Unstructured) string {
	if ref.kind == "ClusterIssuer" {
		return gapNote(gap, "ClusterIssuers", "")
	}
	return gapNote(gap, "Issuers", cert.GetNamespace())
}

// retryAdvice doesn't name a time: how long cert-manager waits after a
// failure is configurable.
func retryAdvice(cert *unstructured.Unstructured, reported string) string {
	if rateLimited(reported) {
		return "cert-manager retries on its own, by default after an hour and then less often. " + rateLimitNote
	}
	return "cert-manager retries on its own, by default after an hour and then less often; to retry now, " + renewStep(cert) + " (or use Renew now on the Certificate's page in Radar, if it is offered)"
}

// stalledOrderAdvice is for a failed domain check whose Order hasn't failed:
// cert-manager retries only once the Order has.
func stalledOrderAdvice(state, request, reported string) string {
	restart := fmt.Sprintf("delete CertificateRequest %q to start a new attempt.", request)
	if rateLimited(reported) {
		return rateLimitNote + fmt.Sprintf(" If the Order is still %q after it ends, ", state) + restart
	}
	return fmt.Sprintf("If the Order stays %q for more than a few minutes, cert-manager won't retry on its own: ", state) + restart
}

const rateLimitNote = "Retrying before the rate limit ends fails again and makes the wait longer."

// CertificateRateLimitNote is the retry advice for a certificate failure whose
// reported message says the authority's rate limit refused it, and false for
// any other failure.
func CertificateRateLimitNote(reported string) (string, bool) {
	if !rateLimited(reported) {
		return "", false
	}
	return rateLimitNote, true
}

func rateLimited(reported string) bool {
	return strings.Contains(reported, "rateLimited")
}

func renewStep(cert *unstructured.Unstructured) string {
	return fmt.Sprintf("run this against the certificate's cluster: cmctl renew %s -n %s", cert.GetName(), cert.GetNamespace())
}

// withReport ends a sentence with what the controller reported.
func withReport(sentence, reported string) string {
	reported = quoteReport(reported)
	if reported == "" {
		return strings.TrimRight(sentence, ".") + "."
	}
	if !strings.HasSuffix(reported, ".") && !strings.HasSuffix(reported, "…") {
		reported += "."
	}
	return sentence + ": " + reported
}

// quoteReport shortens a controller's message for a sentence. It hides known
// secrets itself, because GitOps and resource pages show Issue text without
// redacting it: once in the original lines, where a private key is found whole,
// and once joined, where a value from the next line sits beside its name.
func quoteReport(message string) string {
	const limit = 500
	message = strings.Join(strings.Fields(aicontext.RedactKnownSecrets(message)), " ")
	message = aicontext.RedactKnownSecrets(message)
	if runes := []rune(message); len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return message
}

func chainRef(u *unstructured.Unstructured, group, kind string) Ref {
	return Ref{Group: group, Kind: kind, Namespace: u.GetNamespace(), Name: u.GetName()}
}

func certManagerCondition(u *unstructured.Unstructured, condType string) (conditions.State, time.Time, bool) {
	state, found := conditions.Find(u, condType)
	if !found {
		return state, time.Time{}, false
	}
	conds, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
	for _, raw := range conds {
		if cond, ok := raw.(map[string]any); ok && cond["type"] == condType {
			at, known := conditionTransitionTime(cond)
			return state, at, known
		}
	}
	return state, time.Time{}, false
}
