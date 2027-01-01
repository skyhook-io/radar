// Package kubevirt reads what KubeVirt reports on a VirtualMachine and a
// VirtualMachineInstance (kubevirt.io/v1). Checked against KubeVirt v1.10. A
// field KubeVirt didn't write reads as unknown, never as healthy.
package kubevirt

import (
	"fmt"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/health"
)

const Group = "kubevirt.io"

// Reasons for problems KubeVirt doesn't name with a single token of its own.
const (
	// ReasonSyncFailed: virt-handler couldn't apply the spec to the guest.
	// KubeVirt's own reason is the sentence "Synchronizing with the Domain failed."
	ReasonSyncFailed = "GuestSyncFailed"
	// ReasonGuestFailed: the VMI's phase is Failed.
	ReasonGuestFailed = "GuestFailed"
	// ReasonStateUnknown: KubeVirt can't tell the guest's state, usually because
	// it can't reach the node.
	ReasonStateUnknown = "GuestStateUnknown"
)

// Status is one reading of a VM or VMI, shared by tables, Issues and AI
// summaries. getVirtualMachineStatus and getVirtualMachineInstanceStatus in
// k8s-ui mirror it over the same fixtures.
type Status struct {
	Text  string
	Level health.Level
	// Reason and Message explain the text. A degraded or unhealthy status
	// always has a Reason; an intentional state never does.
	Reason  string
	Message string
	// Since is when the condition behind Reason last changed, zero when
	// KubeVirt didn't record it.
	Since time.Time
}

// Failing reports whether the status is a problem to raise.
func (s Status) Failing() bool {
	return s.Level == health.LevelDegraded || s.Level == health.LevelUnhealthy
}

// unhealthyReasons are the failures that leave the guest down until someone acts;
// the startup ones are critical on a Pod too. Everything else is degraded.
var unhealthyReasons = map[string]bool{
	"CrashLoopBackOff": true, "ErrImagePull": true, "ImagePullBackOff": true, "InvalidImageName": true,
	"ErrorPvcNotFound": true, "FailedPvcNotFound": true, ReasonGuestFailed: true, "PausedIOError": true,
}

// VirtualMachine reads status.printableStatus, KubeVirt's own summary, together
// with the conditions it leaves out: a VM whose guest can't start stays
// "Starting" and one whose guest fails its readiness probe stays "Running".
// Not being ready is expected while a VM is stopped, starting or stopping.
func VirtualMachine(vm *unstructured.Unstructured) Status {
	if vm.GetDeletionTimestamp() != nil {
		return Status{Text: "Terminating", Level: health.LevelNeutral}
	}
	text, _, _ := unstructured.NestedString(vm.Object, "status", "printableStatus")
	if text == "" {
		return Status{Text: "Not reported", Level: health.LevelUnknown}
	}
	switch text {
	case "Running", "Migrating":
		return running(vm, text)
	case "Paused":
		return paused(vm)
	case "Unknown":
		return failing(text, ReasonStateUnknown, "KubeVirt can't get the state of this virtual machine", time.Time{})
	case "CrashLoopBackOff":
		return failing(text, text, startFailureMessage(vm), time.Time{})
	case "DataVolumeError":
		return failing(text, text, "A DataVolume this virtual machine uses reports an error", time.Time{})
	}
	if strings.HasPrefix(text, "Err") || strings.HasSuffix(text, "BackOff") {
		message, since := failedCondition(vm)
		return failing(text, text, message, since)
	}
	if text == "Starting" && startFailures(vm) > 0 {
		return failing(text, "CrashLoopBackOff", startFailureMessage(vm), time.Time{})
	}
	if s, ok := blocked(vm, text); ok {
		return s
	}
	return Status{Text: text, Level: health.LevelNeutral}
}

// VirtualMachineInstance reads the VMI's phase and conditions. A VMI can exist
// without a VirtualMachine.
func VirtualMachineInstance(vmi *unstructured.Unstructured) Status {
	if vmi.GetDeletionTimestamp() != nil {
		return Status{Text: "Terminating", Level: health.LevelNeutral}
	}
	phase, _, _ := unstructured.NestedString(vmi.Object, "status", "phase")
	switch phase {
	case "":
		return Status{Text: "Not reported", Level: health.LevelUnknown}
	case "Running":
		if condition(vmi, "Paused").Status == "True" {
			return paused(vmi)
		}
		return running(vmi, phase)
	case "Succeeded":
		return Status{Text: phase, Level: health.LevelNeutral}
	case "Failed":
		message, since := failedCondition(vmi)
		if message == "" {
			message = "The instance failed; KubeVirt reported no details"
		}
		return failing(phase, ReasonGuestFailed, message, since)
	case "Unknown":
		return failing(phase, ReasonStateUnknown, "KubeVirt can't get the state of this virtual machine instance", time.Time{})
	}
	if s, ok := blocked(vmi, phase); ok {
		return s
	}
	return Status{Text: phase, Level: health.LevelNeutral}
}

// RunStrategy is what the VM asks for. spec.running is the older form of
// Always and Halted.
func RunStrategy(vm *unstructured.Unstructured) string {
	if strategy, _, _ := unstructured.NestedString(vm.Object, "spec", "runStrategy"); strategy != "" {
		return strategy
	}
	on, found, _ := unstructured.NestedBool(vm.Object, "spec", "running")
	switch {
	case !found:
		return ""
	case on:
		return "Always"
	}
	return "Halted"
}

func running(obj *unstructured.Unstructured, text string) Status {
	if s, ok := refused(obj, text); ok {
		return s
	}
	if sync := condition(obj, "Synchronized"); sync.Status == "False" {
		return failing(text, syncReason(sync.Reason), sync.Message, sync.since)
	}
	ready := condition(obj, "Ready")
	switch ready.Status {
	case "True":
		return Status{Text: text, Level: health.LevelHealthy}
	case "False":
		if text == "Migrating" || migrating(obj) {
			return Status{Text: text, Level: health.LevelNeutral}
		}
		return failing(text, orDefault(ready.Reason, "NotReady"), ready.Message, ready.since)
	}
	return Status{Text: text, Level: health.LevelUnknown}
}

// migrating reports a live migration in progress, which a VMI records beside its
// phase. KubeVirt moves Ready to the new launcher Pod during the switch.
func migrating(obj *unstructured.Unstructured) bool {
	start, _, _ := unstructured.NestedString(obj.Object, "status", "migrationState", "startTimestamp")
	end, _, _ := unstructured.NestedString(obj.Object, "status", "migrationState", "endTimestamp")
	return start != "" && end == ""
}

func paused(obj *unstructured.Unstructured) Status {
	pause := condition(obj, "Paused")
	if pause.Reason != "PausedIOError" {
		if s, ok := refused(obj, "Paused"); ok {
			return s
		}
	}
	if conditions.IsSuspended(obj) || pause.Reason == "PausedByMigrationMonitor" {
		return Status{Text: "Paused", Level: health.LevelNeutral}
	}
	if pause.Reason == "PausedByUser" {
		if ready := condition(obj, "Ready"); ready.Status == "False" {
			return failing("Paused", orDefault(ready.Reason, "NotReady"), ready.Message, ready.since)
		}
		return Status{Text: "Paused", Level: health.LevelNeutral}
	}
	return failing("Paused", orDefault(pause.Reason, "PausedUnknown"), pause.Message, pause.since)
}

// refused reads the conditions KubeVirt's VM controller sets, in any state, only
// while it can't do what the VM asks.
func refused(obj *unstructured.Unstructured, text string) (Status, bool) {
	for _, typ := range []string{"Failure", "ManualRecoveryRequired"} {
		if c := condition(obj, typ); c.Status == "True" {
			return failing(text, orDefault(c.Reason, typ), orDefault(c.Message, "KubeVirt reports "+typ), c.since), true
		}
	}
	return Status{}, false
}

// blocked finds why a guest that should be coming up isn't.
func blocked(obj *unstructured.Unstructured, text string) (Status, bool) {
	if s, ok := refused(obj, text); ok {
		return s, true
	}
	if text == "Stopped" || text == "Stopping" {
		return Status{}, false
	}
	if c := condition(obj, "Synchronized"); c.Status == "False" {
		return failing(text, syncReason(c.Reason), c.Message, c.since), true
	}
	if c := condition(obj, "PodScheduled"); c.Status == "False" && c.Reason == "Unschedulable" {
		return failing(text, c.Reason, c.Message, c.since), true
	}
	return Status{}, false
}

func failing(text, reason, message string, since time.Time) Status {
	level := health.LevelDegraded
	if unhealthyReasons[reason] {
		level = health.LevelUnhealthy
	}
	return Status{Text: text, Level: level, Reason: reason, Message: message, Since: since}
}

// failedCondition is the message behind an error printableStatus or a Failed
// phase. Ready only repeats that the guest isn't running.
func failedCondition(obj *unstructured.Unstructured) (string, time.Time) {
	for _, typ := range []string{"Synchronized", "PodScheduled"} {
		if c := condition(obj, typ); c.Status == "False" && c.Message != "" {
			return c.Message, c.since
		}
	}
	return "", time.Time{}
}

func startFailures(vm *unstructured.Unstructured) int64 {
	n, _, _ := unstructured.NestedInt64(vm.Object, "status", "startFailure", "consecutiveFailCount")
	return n
}

// startFailureMessage adds the cause while an attempt is running; KubeVirt
// drops it with the failed VMI.
func startFailureMessage(vm *unstructured.Unstructured) string {
	message := "The guest failed to start; KubeVirt keeps retrying"
	if n := startFailures(vm); n > 1 {
		message = fmt.Sprintf("The guest failed to start %d times in a row; KubeVirt keeps retrying", n)
	}
	if cause, _ := failedCondition(vm); cause != "" {
		message += ". Last error: " + cause
	}
	return message
}

// syncReason turns KubeVirt's sentence into a token. Its other reasons
// (FailedPvcNotFound, ImagePullBackOff, FailedCreate) already are.
func syncReason(reason string) string {
	if reason == "" || strings.Contains(reason, " ") {
		return ReasonSyncFailed
	}
	return reason
}

type conditionState struct {
	conditions.State
	since time.Time
}

func condition(obj *unstructured.Unstructured, typ string) conditionState {
	field, _, _ := unstructured.NestedFieldNoCopy(obj.Object, "status", "conditions")
	list, _ := field.([]any)
	for _, raw := range list {
		c, _ := raw.(map[string]any)
		if t, _ := c["type"].(string); t != typ {
			continue
		}
		var s conditionState
		s.Status, _ = c["status"].(string)
		s.Reason, _ = c["reason"].(string)
		s.Message, _ = c["message"].(string)
		at, _ := c["lastTransitionTime"].(string)
		s.since, _ = time.Parse(time.RFC3339, at)
		return s
	}
	return conditionState{}
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
