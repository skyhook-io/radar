package resourceactions

import (
	"context"
	"fmt"
	"net/url"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/configrefs"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerCertificateRenewAction)
}

const (
	certificateConditionsPath      = "/status/conditions"
	letsEncryptProductionHost      = "acme-v02.api.letsencrypt.org"
	certificateRenewWarningsBudget = 2 * time.Second
)

type preparedCertificateRenewState struct {
	gvr        schema.GroupVersionResource
	apiVersion string
	live       *unstructured.Unstructured
}

func registerCertificateRenewAction(e *Engine) error {
	def, err := e.newAction(pkgactions.ActionCertificateRenew)
	if err != nil {
		return err
	}
	def.SignInWhenShared = true
	def.ResolveGVR = resolveServedGVR(configrefs.CertManagerGroup, "Certificate", "certificates")
	// cert-manager's edit role grants update, not patch, on certificates/status.
	def.Permissions = []Permission{
		{Group: configrefs.CertManagerGroup, Resource: "certificates", Verb: "get"},
		{Group: configrefs.CertManagerGroup, Resource: "certificates", Subresource: "status", Verb: "update"},
	}
	def.ValidateGuard = requireStrategyGuard(def.ID, PreconditionResourceVersion)

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		gvr, apiVersion, live, uid, err := fetchDynamicTarget(ctx, def, call)
		if err != nil {
			return nil, err
		}
		targetDesc := formatTargetDesc("Certificate", call.Target.Namespace, call.Target.Name)
		if !live.GetDeletionTimestamp().IsZero() {
			return nil, ErrActionNotApplicable(targetDesc+" is terminating", nil)
		}
		conds, issuingAt, err := certificateIssuingCondition(live)
		if err != nil {
			return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, certificateConditionsPath), err)
		}
		before := "no Issuing condition"
		if issuingAt >= 0 {
			status, _ := conds[issuingAt].(map[string]any)["status"].(string)
			if status == "True" {
				return nil, ErrActionNotApplicable("cert-manager is already issuing a certificate for "+targetDesc+"; a renewal does nothing until that attempt ends", nil)
			}
			before = "Issuing=" + status
		}
		inputs := map[string]any{"generation": live.GetGeneration()}
		for _, field := range []string{"revision", "failedIssuanceAttempts"} {
			n, _, err := readInt64Field(live.Object, "status", field)
			if err != nil {
				return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable /status/%s field", targetDesc, field), err)
			}
			inputs[field] = n
		}

		target := pkgactions.ResolvedTarget{
			Namespace:  call.Target.Namespace,
			Name:       call.Target.Name,
			UID:        uid,
			APIVersion: apiVersion,
		}
		objRef := targetObjectRef(apiVersion, "Certificate", call.Target.Namespace, call.Target.Name, uid)
		changes := []pkgactions.Change{{
			Object:     objRef,
			ChangeType: pkgactions.ChangeTypeUpdate,
			Deltas:     []pkgactions.Delta{{Path: certificateConditionsPath, Before: before, After: "Issuing=True"}},
		}}
		var warnings []pkgactions.Warning
		// Execute sets ExpectedUID and shows no warnings, so it skips their reads.
		if call.ExpectedUID == "" {
			warnings = certificateRenewWarnings(ctx, call, gvr, live)
		}
		return &PreparedAction{
			Target:   target,
			Summary:  fmt.Sprintf("Ask cert-manager to issue a new certificate for %s now. cert-manager replaces the certificate in %s when the new one is issued.", targetDesc, certificateSecret(live)),
			Changes:  changes,
			Warnings: warnings,
			Preconditions: []Precondition{{
				Object:          objRef,
				Strategy:        PreconditionResourceVersion,
				UID:             uid,
				ResourceVersion: live.GetResourceVersion(),
			}},
			DigestInput:  buildDigestInput(def, target, map[string]any{}, changes, inputs),
			TargetObject: live,
			State:        preparedCertificateRenewState{gvr: gvr, apiVersion: apiVersion, live: live},
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, prepared *PreparedAction, _ string, pres []Precondition, _ string) (*ExecuteResult, error) {
		st := prepared.State.(preparedCertificateRenewState)
		targetDesc := formatTargetDesc("Certificate", call.Target.Namespace, call.Target.Name)
		next, err := withCertificateIssuing(st.live, call.Now)
		if err != nil {
			return nil, ErrActionNotApplicable(fmt.Sprintf("%s has an unreadable %s field", targetDesc, certificateConditionsPath), err)
		}
		updated, err := call.Client.Resource(st.gvr).Namespace(call.Target.Namespace).UpdateStatus(ctx, next, metav1.UpdateOptions{})
		if err != nil {
			return nil, ClassifyRVGuardedWriteError(err, targetDesc)
		}
		if state, _ := conditions.Find(updated, "Issuing"); string(updated.GetUID()) != pres[0].UID || state.Status != "True" {
			return nil, ErrDispatchUnknown("Kubernetes accepted the Certificate status write for "+targetDesc+" but did not confirm the Issuing condition", nil)
		}
		return &ExecuteResult{
			Outcome: pkgactions.OutcomeApplied,
			Effects: singleObjectEffect(st.apiVersion, "Certificate", updated),
		}, nil
	}
	return e.Register(def)
}

// certificateIssuingCondition returns a copy of the Certificate's conditions
// and the position of Issuing in it, or -1.
func certificateIssuingCondition(cert *unstructured.Unstructured) ([]any, int, error) {
	raw, found, err := unstructured.NestedFieldCopy(cert.Object, "status", "conditions")
	if err != nil || !found || raw == nil {
		return nil, -1, err
	}
	conds, ok := raw.([]any)
	if !ok {
		return nil, -1, fmt.Errorf("expected a list, got %T", raw)
	}
	issuingAt := -1
	for i, c := range conds {
		cond, ok := c.(map[string]any)
		if !ok {
			return nil, -1, fmt.Errorf("expected an object at index %d, got %T", i, c)
		}
		if cond["type"] == "Issuing" {
			issuingAt = i
		}
	}
	return conds, issuingAt, nil
}

// withCertificateIssuing sets the condition cmctl renew sets and keeps the rest
// of the status, because the write replaces all of it.
func withCertificateIssuing(cert *unstructured.Unstructured, now time.Time) (*unstructured.Unstructured, error) {
	next := cert.DeepCopy()
	conds, issuingAt, err := certificateIssuingCondition(next)
	if err != nil {
		return nil, err
	}
	// cert-manager reports the previous attempt's failure as this one's unless
	// that failure is older than the condition, compared in whole seconds.
	since := now.UTC().Truncate(time.Second)
	failedAt, _, _ := unstructured.NestedString(next.Object, "status", "lastFailureTime")
	if failed, err := time.Parse(time.RFC3339, failedAt); err == nil && !since.After(failed) {
		since = failed.UTC().Truncate(time.Second).Add(time.Second)
	}
	issuing := map[string]any{
		"type":               "Issuing",
		"status":             "True",
		"reason":             "ManuallyTriggered",
		"message":            "Certificate re-issuance manually triggered",
		"observedGeneration": next.GetGeneration(),
		"lastTransitionTime": since.Format(time.RFC3339),
	}
	if issuingAt >= 0 {
		conds[issuingAt] = issuing
	} else {
		conds = append(conds, issuing)
	}
	return next, unstructured.SetNestedSlice(next.Object, conds, "status", "conditions")
}

func certificateSecret(cert *unstructured.Unstructured) string {
	name, _, _ := unstructured.NestedString(cert.Object, "spec", "secretName")
	return "Secret " + name
}

func certificateRenewWarnings(ctx context.Context, call ActionCall, gvr schema.GroupVersionResource, cert *unstructured.Unstructured) []pkgactions.Warning {
	ctx, cancel := context.WithTimeout(ctx, certificateRenewWarningsBudget)
	defer cancel()
	var out []pkgactions.Warning
	warn := func(code, message string) {
		out = append(out, pkgactions.Warning{Code: code, Severity: pkgactions.WarningSeverityWarn, Message: message})
	}

	lastAttempt, _ := conditions.Find(cert, "Issuing")
	rateLimitNote, rateLimited := issues.CertificateRateLimitNote(lastAttempt.Message)
	if rateLimited {
		warn("last_attempt_rate_limited", "The certificate authority's rate limit refused the last attempt. "+rateLimitNote)
	}

	if ref, ok := configrefs.CertManagerIssuer(cert); ok {
		issuerDesc := formatTargetDesc(ref.Ref.Kind, ref.Ref.Namespace, ref.Ref.Name)
		issuer, err := readCertificateIssuer(ctx, call, ref)
		switch {
		case apierrors.IsNotFound(err):
			warn("issuer_not_ready", issuerDesc+" doesn't exist. cert-manager holds the request until it does, and Radar can't cancel a requested renewal.")
		case err != nil:
			if !rateLimited {
				warn("issuer_unchecked", "Radar couldn't read "+issuerDesc+", so it can't tell whether it uses a public certificate authority. Those limit how often they issue for the same names.")
			}
		default:
			if acme, _, _ := unstructured.NestedMap(issuer.Object, "spec", "acme"); acme != nil && !rateLimited {
				warn("issuer_rate_limits", acmeRateLimitWarning(issuerDesc, acme))
			}
			if ready, _ := conditions.Find(issuer, "Ready"); ready.Status != "True" {
				warn("issuer_not_ready", issuerDesc+" isn't ready. cert-manager holds the request until it is, and Radar can't cancel a requested renewal.")
			}
		}
	}

	if sharing, err := certificatesSharingSecret(ctx, call, gvr, cert); err != nil {
		if ready, _ := conditions.Find(cert, "Ready"); ready.Status == "False" && ready.Reason == "IncorrectCertificate" {
			warn("secret_shared", certificateSecret(cert)+" holds a certificate issued for another Certificate. If that one still uses it, this renewal replaces its certificate.")
		}
	} else if len(sharing) > 0 {
		others := "Certificate "
		if len(sharing) > 1 {
			others = "Certificates "
		}
		warn("secret_shared", certificateSecret(cert)+" is also used by "+others+cappedList(sharing)+". This renewal replaces the certificate in it, whichever Certificate it was issued for.")
	}
	switch policy, _, _ := unstructured.NestedString(cert.Object, "spec", "privateKey", "rotationPolicy"); policy {
	case "Never":
		warn("private_key_reused", "If "+certificateSecret(cert)+" already has a private key, the new certificate keeps it, because spec.privateKey.rotationPolicy is Never. If that key leaked, change the policy to Always first.")
	case "":
		warn("private_key_reused", "The new certificate may keep the private key in "+certificateSecret(cert)+", because spec.privateKey.rotationPolicy isn't set. cert-manager before 1.18 keeps the key then. If that key leaked, set the policy to Always first.")
	}
	return out
}

// certificatesSharingSecret names the other Certificates that write the same
// Secret. cert-manager doesn't issue for the ones that don't own it, but a
// manual renewal skips that check.
func certificatesSharingSecret(ctx context.Context, call ActionCall, gvr schema.GroupVersionResource, cert *unstructured.Unstructured) ([]string, error) {
	list, err := call.Client.Resource(gvr).Namespace(cert.GetNamespace()).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var names []string
	for i := range list.Items {
		if other := &list.Items[i]; other.GetName() != cert.GetName() && certificateSecret(other) == certificateSecret(cert) {
			names = append(names, other.GetName())
		}
	}
	return names, nil
}

func acmeRateLimitWarning(issuerDesc string, acme map[string]any) string {
	server, _ := acme["server"].(string)
	host := ""
	if parsed, err := url.Parse(server); err == nil {
		host = parsed.Hostname()
	}
	message := issuerDesc + " uses an ACME server."
	if host != "" {
		message = issuerDesc + " uses the ACME server " + host + "."
	}
	message += " Public certificate authorities limit how often they issue for the same names."
	if host == letsEncryptProductionHost {
		message += " Let's Encrypt allows 5 certificates for the same set of names in 7 days and 5 failed checks per name and account in an hour."
	}
	return message
}

func readCertificateIssuer(ctx context.Context, call ActionCall, ref configrefs.PathRef) (*unstructured.Unstructured, error) {
	resource := "issuers"
	if ref.Ref.Kind == "ClusterIssuer" {
		resource = "clusterissuers"
	}
	gvr, _, err := resolveServedGVR(ref.Ref.Group, ref.Ref.Kind, resource)(call.ResolveGVR)
	if err != nil {
		return nil, err
	}
	return call.Client.Resource(gvr).Namespace(ref.Ref.Namespace).Get(ctx, ref.Ref.Name, metav1.GetOptions{})
}
