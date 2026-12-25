package mcp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/k8score"
)

// secretWriteError rewrites an error from a core Secret write so it carries
// no Secret value. Kubernetes' message, a webhook's message and a validator's
// quoted value can each repeat the stored or submitted Secret, so the error is
// rebuilt from parts that can't: the action, a known reason, the HTTP code,
// and per field its path, error type and the validator's explanation.
func secretWriteError(err error, action string, known *unstructured.Unstructured) error {
	var inputErr k8score.ApplyInputError
	if errors.As(err, &inputErr) {
		return inputErr
	}
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded, k8score.ErrUnknownResourceKind, k8score.ErrUnsupportedAPIVersion, k8score.ErrDiscoveryIncomplete} {
		if errors.Is(err, cause) {
			return fmt.Errorf("Secret %s failed: %w", action, cause)
		}
	}
	var statusErr *apierrors.StatusError
	if !errors.As(err, &statusErr) {
		return fmt.Errorf("the Secret %s failed. Radar left out the error because it can contain Secret values", action)
	}
	return &apierrors.StatusError{ErrStatus: rebuiltSecretStatus(statusErr.ErrStatus, action, known)}
}

// rebuiltSecretStatus keeps what an agent needs to fix the request and drops
// every free-text message.
func rebuiltSecretStatus(status metav1.Status, action string, known *unstructured.Unstructured) metav1.Status {
	var problems []string
	if status.Details != nil {
		causes := make([]metav1.StatusCause, 0, len(status.Details.Causes))
		for _, cause := range status.Details.Causes {
			// Admission controllers can supply every string in the status.
			// Retain only known cause types, Secret paths and bounded diagnostics.
			var kept metav1.StatusCause
			kept.Field = secretCauseField(cause.Field, known)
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
			if safeSecretExplanation.MatchString(explanation) {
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
			if problem != "" {
				problems = append(problems, problem)
			}
		}
		status.Details = &metav1.StatusDetails{Causes: causes}
	}
	// An admission webhook sets its own reason text; only Kubernetes' known
	// reasons are repeated.
	if !knownStatusReasons[status.Reason] {
		status.Reason = metav1.StatusReasonUnknown
	}
	msg := fmt.Sprintf("Kubernetes rejected the Secret %s (HTTP %d)", action, status.Code)
	if status.Reason != metav1.StatusReasonUnknown {
		msg = fmt.Sprintf("Kubernetes rejected the Secret %s (%s, HTTP %d)", action, status.Reason, status.Code)
	}
	if len(problems) > 0 {
		msg += ": " + strings.Join(problems, "; ")
	}
	status.Message = msg + ". Radar left out the rest of Kubernetes' message because it can contain Secret values."
	return metav1.Status{Status: metav1.StatusFailure, Reason: status.Reason, Code: status.Code, Message: status.Message, Details: status.Details}
}

// Preserve SSA and validation paths, but never repeat a webhook-supplied
// key unless it is present in the submitted or previously read object.
func secretCauseField(field string, known *unstructured.Unstructured) string {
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
		if known != nil {
			fields := append(strings.Split(root, "."), key)
			if _, present, _ := unstructured.NestedFieldNoCopy(known.Object, fields...); present {
				return field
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
var safeSecretExplanation = regexp.MustCompile("^(?:illegal base64 data at input byte [0-9]{1,9}|field is immutable(?: when `immutable` is set)?|may not be more than [0-9]{1,9} bytes|must have at most [0-9]{1,9} items?)$")
