package k8score

import (
	"context"
	"log"
	"strings"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// CanI checks if the current user/service account can perform an action using
// SelfSubjectAccessReview. The group parameter specifies the API group
// (empty string for core resources like pods, secrets).
// Returns (allowed, apiErr) where apiErr=true means the API call itself failed
// (distinct from RBAC denial where allowed=false, apiErr=false).
func CanI(ctx context.Context, client kubernetes.Interface, namespace, group, resource, verb string) (allowed bool, apiErr bool) {
	status, apiErr := selfReview(ctx, client, namespace, group, resource, "", verb)
	return status.Allowed, apiErr
}

// CanIName is CanI for one object: name narrows the review the way a Role's
// resourceNames does, so a grant limited to that object answers yes. An empty
// name asks about every object of the resource. A review no authorizer
// decided (an evaluation error without an explicit denial) is reported as
// apiErr, so callers don't record it as a no.
func CanIName(ctx context.Context, client kubernetes.Interface, namespace, group, resource, name, verb string) (allowed bool, apiErr bool) {
	status, apiErr := selfReview(ctx, client, namespace, group, resource, name, verb)
	if !apiErr && !status.Allowed && !status.Denied && status.EvaluationError != "" {
		log.Printf("Warning: SelfSubjectAccessReview for %s %s/%s was not decided: %s", verb, resource, name, status.EvaluationError)
		return false, true
	}
	return status.Allowed, apiErr
}

func selfReview(ctx context.Context, client kubernetes.Interface, namespace, group, resource, name, verb string) (authv1.SubjectAccessReviewStatus, bool) {
	if ctx.Err() != nil {
		return authv1.SubjectAccessReviewStatus{}, true
	}

	if client == nil {
		log.Printf("Warning: K8s client nil in CanI check for %s %s", verb, resource)
		return authv1.SubjectAccessReviewStatus{}, true
	}

	// "pods/exec" names a subresource. RBAC matches either spelling, but webhook
	// authorizers (e.g. GKE IAM) only recognize the subresource in its own field.
	subresource := ""
	if i := strings.IndexByte(resource, '/'); i >= 0 {
		resource, subresource = resource[:i], resource[i+1:]
	}
	review := &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{
			ResourceAttributes: &authv1.ResourceAttributes{
				Namespace:   namespace, // Empty = cluster-wide
				Group:       group,     // API group (empty = core)
				Verb:        verb,
				Resource:    resource,
				Subresource: subresource,
				Name:        name,
			},
		},
	}

	result, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Warning: SelfSubjectAccessReview failed for %s %s: %v", verb, resource, err)
		}
		return authv1.SubjectAccessReviewStatus{}, true
	}

	return result.Status, false
}
