package health

import (
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/conditions"
)

const (
	KEDAPausedAnnotation         = "autoscaling.keda.sh/paused"
	KEDAPausedReplicasAnnotation = "autoscaling.keda.sh/paused-replicas"
	KEDAPausedScaleInAnnotation  = "autoscaling.keda.sh/paused-scale-in"
	KEDAPausedScaleOutAnnotation = "autoscaling.keda.sh/paused-scale-out"
)

// KEDAPause is the pause a ScaledObject or ScaledJob asks for in its
// annotations, and whether KEDA's status confirms it.
type KEDAPause struct {
	// Full stops scaling in both directions.
	Full bool
	// Replicas is the count KEDA is asked to hold. Nil when there is none or it
	// is unreadable.
	Replicas *int32
	// ReplicasUnreadable is set when the annotation is not a whole number of 0
	// or more. KEDA stops scaling but can't apply a count.
	ReplicasUnreadable bool
	// ReplicasReported is set when KEDA's status records the requested count.
	// Some versions, including 2.18 and 2.19, can leave out one the workload
	// already runs.
	ReplicasReported bool
	// ScaleIn and ScaleOut stop one direction only.
	ScaleIn, ScaleOut bool
	// Reported is set when KEDA's status confirms the requested pause. A failed
	// check never confirms one: KEDA reports Paused before it has finished.
	Reported bool
	// ResumeRequested is set when no annotation pauses scaling any more but
	// KEDA still reports a pause.
	ResumeRequested bool
}

// KEDAPauseOf applies KEDA's own annotation rules. It returns the zero value
// for anything but a keda.sh ScaledObject or ScaledJob.
func KEDAPauseOf(u *unstructured.Unstructured) KEDAPause {
	var p KEDAPause
	if !isKEDAScaler(u) {
		return p
	}

	annotations := u.GetAnnotations()
	p.Full = kedaBoolAnnotation(annotations, KEDAPausedAnnotation)
	if u.GetKind() == "ScaledObject" {
		// The key alone pauses, whatever its value, and wins over paused: "false".
		if raw, ok := annotations[KEDAPausedReplicasAnnotation]; ok {
			p.Full = true
			if n, err := strconv.ParseInt(raw, 10, 32); err == nil && n >= 0 {
				count := int32(n)
				p.Replicas = &count
			} else {
				p.ReplicasUnreadable = true
			}
		}
		p.ScaleIn = kedaBoolAnnotation(annotations, KEDAPausedScaleInAnnotation)
		p.ScaleOut = kedaBoolAnnotation(annotations, KEDAPausedScaleOutAnnotation)
	}

	// KEDA sets the same Paused=True for a full and a one-way pause.
	paused := kedaConditionStatus(u, "Paused") == "True"
	if p.Replicas != nil {
		held, found, _ := unstructured.NestedInt64(u.Object, "status", "pausedReplicaCount")
		p.ReplicasReported = found && held == int64(*p.Replicas)
	}
	if p.Full || p.ScaleIn || p.ScaleOut {
		// KEDA before 2.11 has no Paused condition, only the count.
		p.Reported = (paused || p.ReplicasReported) && kedaConditionStatus(u, "Ready") != "False"
	} else {
		p.ResumeRequested = paused
	}
	return p
}

// KEDAScalerVerdict returns the pause or fallback state to show, or false when
// Ready and Active should decide. A failed check outranks any pause, and an
// active fallback outranks both. Once KEDA has applied a full pause, a fallback
// no longer changes the replica count.
func KEDAScalerVerdict(u *unstructured.Unstructured) (Verdict, bool) {
	if !isKEDAScaler(u) {
		return Verdict{}, false
	}
	p := KEDAPauseOf(u)
	stopped := p.Full && (p.ReplicasReported || kedaConditionStatus(u, "Paused") == "True")
	reason := ""
	switch {
	case !stopped && kedaConditionStatus(u, "Fallback") == "True":
		return Verdict{Level: LevelUnhealthy, Reason: "Fallback"}, true
	case kedaConditionStatus(u, "Ready") == "False":
		return Verdict{}, false
	case p.ResumeRequested:
		reason = "Resume requested"
	case !p.Full && !p.ScaleIn && !p.ScaleOut:
		return Verdict{}, false
	case !p.Reported:
		reason = "Pause requested"
	case p.Full:
		reason = "Paused"
	case p.ScaleIn && p.ScaleOut:
		reason = "Scale-in/out paused"
	case p.ScaleIn:
		reason = "Scale-in paused"
	default:
		reason = "Scale-out paused"
	}
	return Verdict{Level: LevelNeutral, Reason: reason}, true
}

func isKEDAScaler(u *unstructured.Unstructured) bool {
	return u != nil && u.GroupVersionKind().Group == "keda.sh" && (u.GetKind() == "ScaledObject" || u.GetKind() == "ScaledJob")
}

// kedaBoolAnnotation reads a value KEDA can't parse as true.
func kedaBoolAnnotation(annotations map[string]string, key string) bool {
	raw, ok := annotations[key]
	if !ok {
		return false
	}
	value, err := strconv.ParseBool(raw)
	return err != nil || value
}

func kedaConditionStatus(u *unstructured.Unstructured, conditionType string) string {
	state, _ := conditions.Find(u, conditionType)
	return state.Status
}
