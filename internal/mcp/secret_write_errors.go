package mcp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// secretWriteError rewrites an error from a core Secret write so it carries
// no Secret value. Kubernetes' message, a webhook's message and a validator's
// quoted value can each repeat the stored or submitted Secret, so the error is
// rebuilt from parts that can't: the action, a known reason, the HTTP code,
// and per field its path, error type and the validator's explanation.
func secretWriteError(ctx context.Context, err error, action, namespace string, before, desired *unstructured.Unstructured, dryRun bool) error {
	// Only Radar's per-request recorder can vouch for a refusal. Do not
	// forward the containing error or trust a server-supplied reason code.
	if refusal, ok := k8s.ImpersonationRefusalInContext(ctx, err.Error()); ok && refusal.Code != "" {
		return &apierrors.StatusError{ErrStatus: metav1.Status{
			Status: metav1.StatusFailure, Code: int32(refusal.Status),
			Reason: metav1.StatusReason(refusal.Code), Message: refusal.Message,
		}}
	}
	var inputErr k8score.ApplyInputError
	if errors.As(err, &inputErr) {
		return inputErr
	}
	outcome := "The outcome is unknown. Check the live object before retrying."
	if dryRun {
		outcome = "This was a dry run. No changes were saved."
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, cause) {
			return fmt.Errorf("Secret %s interrupted: %w. %s", action, cause, outcome)
		}
	}
	for _, cause := range []error{k8score.ErrUnknownResourceKind, k8score.ErrUnsupportedAPIVersion, k8score.ErrDiscoveryIncomplete} {
		if errors.Is(err, cause) {
			return fmt.Errorf("Secret %s failed: %w", action, cause)
		}
	}
	var statusErr *apierrors.StatusError
	if !errors.As(err, &statusErr) {
		var cert *tls.CertificateVerificationError
		var network net.Error
		switch {
		case errors.As(err, &cert):
			return fmt.Errorf("Secret %s failed TLS certificate verification", action)
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &network):
			return fmt.Errorf("Secret %s connection failed. %s", action, outcome)
		}
		return fmt.Errorf("Secret %s returned an error. %s Radar omitted details that may contain Secret values.", action, outcome)
	}
	status := statusErr.ErrStatus
	// A differently bound cluster can have the same namespace name. Only
	// recognize the exact refusal emitted by Radar's namespace transport.
	if apierrors.IsForbidden(statusErr) {
		verb := "patch" // apply uses server-side apply
		if action == "create" {
			verb = "create"
		}
		if msg, blocked := k8s.BlockedRefusal(pkgauth.UserFromContext(ctx), namespace, verb, "", "secrets", "", ""); blocked && status.Message == msg {
			return &apierrors.StatusError{ErrStatus: metav1.Status{
				Status: metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: 403, Message: msg,
			}}
		}
	}
	if d := status.Details; apierrors.IsNotFound(statusErr) && namespace != "" && d != nil && d.Group == "" && d.Kind == "namespaces" && d.Name == namespace {
		return apierrors.NewNotFound(corev1.Resource("namespaces"), namespace)
	}
	// Match delete_resource: a timeout or server failure is not proof of rejection.
	clean := rebuiltSecretStatus(status, action, before, desired)
	if !definitiveRejection(status.Code) || dryRun {
		clean.Message += " " + outcome
	}
	return &apierrors.StatusError{ErrStatus: clean}
}

// rebuiltSecretStatus keeps what an agent needs to fix the request and drops
// every free-text message.
func rebuiltSecretStatus(status metav1.Status, action string, before, desired *unstructured.Unstructured) metav1.Status {
	var problems []string
	if status.Details != nil {
		causes := make([]metav1.StatusCause, 0, len(status.Details.Causes))
		for _, cause := range status.Details.Causes {
			// Admission controllers can supply every string in the status.
			// Retain only known cause types, Secret paths and bounded diagnostics.
			var kept metav1.StatusCause
			kept.Field = secretCauseField(cause.Field, []*unstructured.Unstructured{before, desired})
			switch cause.Type {
			case metav1.CauseTypeFieldManagerConflict, metav1.CauseTypeFieldValueNotFound,
				metav1.CauseTypeFieldValueRequired, metav1.CauseTypeFieldValueDuplicate,
				metav1.CauseTypeFieldValueInvalid, metav1.CauseTypeFieldValueNotSupported,
				metav1.CauseTypeTypeInvalid, "FieldValueForbidden", "FieldValueTooLong", "FieldValueTooMany":
				kept.Type = cause.Type
			}
			explanation := cause.Message
			if i := strings.LastIndex(explanation, ": "); i >= 0 {
				explanation = explanation[i+2:]
			}
			if kept.Type == metav1.CauseTypeFieldManagerConflict && kept.Field == cause.Field {
				kept.Message = verifiedSecretConflict(before, cause)
			} else if safeSecretExplanation.MatchString(explanation) {
				kept.Message = explanation
			}
			if kept == (metav1.StatusCause{}) {
				continue
			}
			causes = append(causes, kept)
			problem := strings.TrimSpace(kept.Field + " " + string(kept.Type))
			if kept.Message != "" {
				problem = strings.TrimSpace(problem + ": " + kept.Message)
			}
			problems = append(problems, problem)
		}
		status.Details = &metav1.StatusDetails{Causes: causes}
	}
	// An admission webhook sets its own reason text; only Kubernetes' known
	// reasons are repeated.
	if !knownStatusReasons[status.Reason] {
		status.Reason = metav1.StatusReasonUnknown
	}
	summary := fmt.Sprintf("HTTP %d", status.Code)
	if status.Reason != metav1.StatusReasonUnknown {
		summary = string(status.Reason) + ", " + summary
	}
	msg := fmt.Sprintf("Secret %s request error (%s)", action, summary)
	if definitiveRejection(status.Code) {
		msg = fmt.Sprintf("Kubernetes rejected the Secret %s (%s)", action, summary)
	}
	// The API decoder can reject invalid base64 before producing field causes.
	if len(problems) == 0 {
		if diagnostic := base64Diagnostic.FindString(status.Message); diagnostic != "" {
			problems = append(problems, diagnostic)
		}
	}
	if len(problems) > 0 {
		msg += ": " + strings.Join(problems, "; ")
	}
	status.Message = msg + ". Radar left out the rest of Kubernetes' message because it can contain Secret values."
	return metav1.Status{Status: metav1.StatusFailure, Reason: status.Reason, Code: status.Code, Message: status.Message, Details: status.Details}
}

// Only report a manager the pre-write object records for the exact field.
// The submitted manifest and admission message cannot establish ownership.
var conflictManager = regexp.MustCompile(`^conflict with "([a-zA-Z0-9_.:/-]{1,128})"(?: using v1(?: at [0-9TZ:-]+)?)?$`)

func verifiedSecretConflict(before *unstructured.Unstructured, cause metav1.StatusCause) string {
	if before == nil || cause.Field == "" {
		return ""
	}
	match := conflictManager.FindStringSubmatch(cause.Message)
	if match == nil {
		return ""
	}
	// SSA uses dots between components, but keys can themselves contain dots.
	path := strings.SplitN(strings.TrimPrefix(cause.Field, "."), ".", 2)
	if path[0] == "metadata" {
		path = strings.SplitN(strings.TrimPrefix(cause.Field, "."), ".", 3)
	}
	fields := []string{"fieldsV1"}
	for _, part := range path {
		fields = append(fields, "f:"+part)
	}
	raw, _ := nestedValue(before, "metadata", "managedFields")
	entries, _ := raw.([]any)
	for _, entry := range entries {
		manager, _ := entry.(map[string]any)
		if manager["manager"] != match[1] || manager["subresource"] != nil && manager["subresource"] != "" {
			continue
		}
		if _, ok, _ := unstructured.NestedFieldNoCopy(manager, fields...); ok {
			return fmt.Sprintf("conflict with %q", match[1])
		}
	}
	return ""
}

// Preserve SSA and validation paths, but never repeat a webhook-supplied
// key unless Kubernetes defines it or it occurs in a known object.
func secretCauseField(field string, known []*unstructured.Unstructured) string {
	path := strings.TrimPrefix(field, ".")
	switch path {
	case "patch", "kind", "apiVersion", "type", "immutable", "metadata", "metadata.name", "metadata.namespace", "metadata.resourceVersion":
		return field
	}
	for _, root := range []string{"data", "stringData", "metadata.labels", "metadata.annotations"} {
		if path == root {
			return field
		}
		key, ok := strings.CutPrefix(path, root+".")
		if !ok && strings.HasPrefix(path, root+"[") && strings.HasSuffix(path, "]") {
			key, ok = path[len(root)+1:len(path)-1], true
		}
		if !ok {
			continue
		}
		if root == "data" || root == "stringData" {
			// A required key can be missing, and the API folds stringData into data.
			switch key {
			case corev1.TLSCertKey, corev1.TLSPrivateKeyKey, corev1.DockerConfigKey, corev1.DockerConfigJsonKey,
				corev1.BasicAuthUsernameKey, corev1.BasicAuthPasswordKey, corev1.SSHAuthPrivateKey, corev1.ServiceAccountTokenKey:
				return field
			}
			for _, obj := range known {
				_, data := nestedValue(obj, "data", key)
				_, plain := nestedValue(obj, "stringData", key)
				if data || plain {
					return field
				}
			}
		} else {
			for _, obj := range known {
				if _, present := nestedValue(obj, "metadata", strings.TrimPrefix(root, "metadata."), key); present {
					return field
				}
			}
		}
		return root
	}
	return ""
}

var yamlLine = regexp.MustCompile(`yaml: line ([0-9]{1,9}):`)

func safeManifestError(err error) error {
	if line := yamlLine.FindStringSubmatch(err.Error()); line != nil {
		return fmt.Errorf("invalid YAML at line %s. Check syntax and field types", line[1])
	}
	return errors.New("invalid YAML. Check syntax and field types. The parser message can contain Secret values")
}

var knownStatusReasons = map[metav1.StatusReason]bool{
	metav1.StatusReasonUnauthorized: true, metav1.StatusReasonForbidden: true,
	metav1.StatusReasonNotFound: true, metav1.StatusReasonAlreadyExists: true,
	metav1.StatusReasonConflict: true, metav1.StatusReasonGone: true,
	metav1.StatusReasonInvalid: true, metav1.StatusReasonServerTimeout: true,
	metav1.StatusReasonTimeout: true, metav1.StatusReasonTooManyRequests: true,
	metav1.StatusReasonBadRequest: true, metav1.StatusReasonMethodNotAllowed: true,
	metav1.StatusReasonNotAcceptable: true, metav1.StatusReasonRequestEntityTooLarge: true,
	metav1.StatusReasonUnsupportedMediaType: true, metav1.StatusReasonInternalError: true,
	metav1.StatusReasonExpired: true, metav1.StatusReasonServiceUnavailable: true,
}

// Webhooks can use Kubernetes-style prefixes for arbitrary text. Match the
// entire diagnostic instead of trusting a prefix or stripping quoted values.
var base64Diagnostic = regexp.MustCompile(`illegal base64 data at input byte [0-9]{1,9}$`)
var safeSecretExplanation = regexp.MustCompile("^(?:illegal base64 data at input byte [0-9]{1,9}|field is immutable(?: when `immutable` is set)?|may not be more than [0-9]{1,9} bytes|must have at most [0-9]{1,9} items?)$")
