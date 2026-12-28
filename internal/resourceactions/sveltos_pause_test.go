package resourceactions

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func TestSveltosResumeDrift(t *testing.T) {
	live := &unstructured.Unstructured{}
	live.SetAnnotations(map[string]string{sveltos.PauseAnnotation: "true"})
	var def ActionDefinition
	def.Key.Verb = "resume"
	for _, mode := range []string{"ContinuousWithDriftDetection", "Continuous"} {
		action := prepareSveltosPause(def, live, map[string]any{"syncMode": mode}, pkgactions.ResolvedTarget{}, pkgactions.ObjectRef{}, preparedPauseState{}, "")
		if strings.Contains(action.Summary, "Changes made directly on the clusters can be overwritten.") != (mode == "ContinuousWithDriftDetection") {
			t.Fatal(mode, action.Summary)
		}
	}
}
