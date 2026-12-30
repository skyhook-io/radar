package resourceactions

import (
	"net/http"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestKEDAWebhookRefusalNeedsAnAPIServerAnswer(t *testing.T) {
	const text = `admission webhook "vscaledobject.kb.io" denied the request: already managed by the hpa 'web-other'`
	fromServer := &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden, Reason: metav1.StatusReasonForbidden, Message: text}}
	if kedaWebhookRefusal(fromServer) == nil {
		t.Error("the API server's webhook refusal was not passed on")
	}
	resource := schema.GroupResource{Group: "keda.sh", Resource: "scaledobjects"}
	fromProxy := apierrors.NewGenericServerResponse(http.StatusForbidden, "patch", resource, "web-scaler", text, 0, true)
	if refusal := kedaWebhookRefusal(fromProxy); refusal != nil {
		t.Errorf("a proxy's text was passed on as KEDA's: %v", refusal)
	}
}
