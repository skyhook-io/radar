package resourceactions

import (
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/k8score"
)

// generatedAtExecute stands in for a request timestamp in a preview, which is
// only chosen when the action runs.
const generatedAtExecute = "<generated-at-execute>"

func readRequestAnnotation(live *unstructured.Unstructured, path []string, targetDesc string) (string, error) {
	raw, found, err := unstructured.NestedFieldNoCopy(live.Object, path...)
	if err != nil {
		return "", ErrActionNotApplicable(targetDesc+" has an unreadable "+k8score.JSONPointer(path...)+" annotation", err)
	}
	if !found || raw == nil {
		return "", nil
	}
	value, ok := raw.(string)
	if !ok {
		return "", ErrActionNotApplicable(targetDesc+" has an unreadable "+k8score.JSONPointer(path...)+" annotation", fmt.Errorf("expected string, got %T", raw))
	}
	return value, nil
}

// nextRequestTimestamp never repeats prior: a controller that compares the
// annotation's value would not notice the same one written twice.
func nextRequestTimestamp(now time.Time, prior string) string {
	ts := now.UTC().Format(time.RFC3339Nano)
	if ts == prior {
		ts = now.UTC().Add(time.Nanosecond).Format(time.RFC3339Nano)
	}
	return ts
}

func confirmRequestAnnotationStored(updated *unstructured.Unstructured, path []string, expectedUID, want string) bool {
	if updated == nil || string(updated.GetUID()) != expectedUID {
		return false
	}
	got, found, err := unstructured.NestedString(updated.Object, path...)
	return err == nil && found && got == want
}
