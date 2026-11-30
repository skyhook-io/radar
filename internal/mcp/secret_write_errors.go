package mcp

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const redactedValue = "[REDACTED]"

// secretWriteError rewrites an error from a core Secret write so it carries
// no Secret value. Kubernetes' message, a webhook's message and a validator's
// quoted value can each repeat the stored or submitted Secret, so the error is
// rebuilt from parts that can't: the action, a known reason, the HTTP code,
// and per field its path, error type and the validator's explanation.
func secretWriteError(err error, action string) error {
	var statusErr *apierrors.StatusError
	if !errors.As(err, &statusErr) {
		var urlErr *url.Error
		var netErr net.Error
		if errors.As(err, &urlErr) || errors.As(err, &netErr) {
			// A connection error names the API server, never the body.
			return err
		}
		return fmt.Errorf("the Secret %s failed. Radar left out the error because it can contain Secret values", action)
	}
	return &apierrors.StatusError{ErrStatus: rebuiltSecretStatus(statusErr.ErrStatus, action)}
}

// rebuiltSecretStatus keeps what an agent needs to fix the request and drops
// every free-text message.
func rebuiltSecretStatus(status metav1.Status, action string) metav1.Status {
	var problems []string
	if status.Details != nil {
		details := *status.Details
		causes := make([]metav1.StatusCause, 0, len(details.Causes))
		for _, cause := range details.Causes {
			kept := metav1.StatusCause{Field: cause.Field, Message: causeExplanation(cause.Message)}
			if strings.HasPrefix(string(cause.Type), "FieldValue") {
				kept.Type = cause.Type
			}
			causes = append(causes, kept)
			problem := strings.TrimSpace(strings.Join(nonEmpty(kept.Field, string(kept.Type)), " "))
			if kept.Message != "" {
				problem = strings.TrimSpace(problem + ": " + kept.Message)
			}
			if problem != "" {
				problems = append(problems, problem)
			}
		}
		details.Causes = causes
		status.Details = &details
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
	return status
}

func nonEmpty(values ...string) []string {
	out := values[:0]
	for _, v := range values {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// secretWarnings stands in for the warnings Kubernetes returned on a Secret
// write: an admission webhook writes them, and they can quote the Secret.
func secretWarnings(warnings []string) []string {
	if len(warnings) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("Kubernetes returned %d warning(s). Radar left them out because they can contain Secret values.", len(warnings))}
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

// causeExplanation returns the part of a field error's message (ErrorBody:
// `Invalid value: "v": reason`, `Forbidden: reason`, `Too long: ...`) that
// explains the problem, without the value. A message not in that format
// yields "". A message that starts with a quoted
// value loses the explanation when the explanation repeats it; a kind that
// prints its value unquoted loses it always. A bare kind ("Required value")
// yields "", since the cause's type already says it.
func causeExplanation(message string) string {
	kind, body, found := strings.Cut(message, ": ")
	if !found || !fieldErrorKinds[kind] {
		return ""
	}
	quoted, err := strconv.QuotedPrefix(body)
	if err != nil {
		if valueKinds[kind] {
			return ""
		}
		return body
	}
	value, _ := strconv.Unquote(quoted)
	explanation, ok := strings.CutPrefix(body[len(quoted):], ": ")
	if !ok || (value != "" && strings.Contains(explanation, value)) {
		return ""
	}
	return explanation
}

// fieldErrorKinds are the message prefixes Kubernetes' field errors use
// (field.ErrorType.String). A cause in any other words came from a webhook
// and is dropped, as is "Internal error", which wraps an unknown type's text.
var fieldErrorKinds = map[string]bool{
	"Not found": true, "Required value": true, "Duplicate value": true, "Invalid value": true,
	"Unsupported value": true, "Forbidden": true, "Too long": true, "Too many": true,
	"Too few": true, "Too short": true,
}

// valueKinds are the field error kinds whose message prints the offending
// value before the explanation.
var valueKinds = map[string]bool{
	"Invalid value": true, "Unsupported value": true, "Duplicate value": true, "Not found": true,
}

// YAML parse errors quote the scalar they couldn't use (cannot decode !!str
// `value` as a !!int; unsupported map key ... value: "value"). A document that
// failed to parse can't be checked for its kind, so quoted text is masked for
// every document.
var yamlQuotedScalar = regexp.MustCompile("`[^`]*`|\"(?:[^\"\\\\]|\\\\.)*\"")

func withoutQuotedScalars(err error) error {
	masked := yamlQuotedScalar.ReplaceAllString(err.Error(), redactedValue)
	if masked == err.Error() {
		return err
	}
	return errors.New(masked)
}
