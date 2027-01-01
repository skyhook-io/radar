package issues

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

var (
	vmGVR  = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachines"}
	vmiGVR = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances"}
)

func kubevirtFixture(t *testing.T, list, name string) *unstructured.Unstructured {
	t.Helper()
	raw, err := os.ReadFile("../../pkg/kubevirt/testdata/status.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string][]struct {
		Name   string         `json:"name"`
		Object map[string]any `json:"object"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, f := range fixtures[list] {
		if f.Name == name {
			u := &unstructured.Unstructured{Object: f.Object}
			u.SetAPIVersion("kubevirt.io/v1")
			u.SetKind(map[string]string{"vms": kubevirtVM, "vmis": kubevirtVMI}[list])
			u.SetNamespace("vms")
			u.SetName("db")
			return u
		}
	}
	t.Fatalf("no %s fixture %q", list, name)
	return nil
}

func TestKubeVirtIssues(t *testing.T) {
	for _, name := range []string{"running", "halted", "manual, never started", "paused by a user", "restart required", "starting"} {
		if got := KubeVirtIssues(vmGVR, kubevirtFixture(t, "vms", name)); len(got) != 0 {
			t.Errorf("%s: raised %+v", name, got)
		}
	}

	pvc := KubeVirtIssues(vmGVR, kubevirtFixture(t, "vms", "missing PVC"))
	if len(pvc) != 1 || pvc[0].Severity != SeverityCritical || pvc[0].Reason != "ErrorPvcNotFound" || pvc[0].Message == "" ||
		pvc[0].Category != issuesapi.CategoryOperatorConditionFail || pvc[0].OnsetUnknown {
		t.Fatalf("missing PVC: %+v", pvc)
	}
	sync := KubeVirtIssues(vmGVR, kubevirtFixture(t, "vms", "guest rejected by the hypervisor"))
	if len(sync) != 1 || sync[0].Severity != SeverityWarning || sync[0].Reason != "GuestSyncFailed" {
		t.Fatalf("rejected guest: %+v", sync)
	}
}

func TestKubeVirtVMIGroupsWithItsVM(t *testing.T) {
	vm := kubevirtFixture(t, "vms", "missing PVC")
	vmi := kubevirtFixture(t, "vmis", "missing PVC")
	owner := map[string]any{"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine", "name": vm.GetName(), "uid": "u", "controller": true}
	if err := unstructured.SetNestedSlice(vmi.Object, []any{owner}, "metadata", "ownerReferences"); err != nil {
		t.Fatal(err)
	}
	a, b := KubeVirtIssues(vmGVR, vm), KubeVirtIssues(vmiGVR, vmi)
	if len(a) != 1 || len(b) != 1 || a[0].ID != b[0].ID {
		t.Fatalf("the VM and its VMI must share an issue: %+v / %+v", a, b)
	}

	// A foreign "VirtualMachine" owner is not this VM.
	owner["apiVersion"] = "vmoperator.example.com/v1"
	if err := unstructured.SetNestedSlice(vmi.Object, []any{owner}, "metadata", "ownerReferences"); err != nil {
		t.Fatal(err)
	}
	if b := KubeVirtIssues(vmiGVR, vmi); len(b) != 1 || b[0].ID == a[0].ID || b[0].Owner.Kind != "" {
		t.Fatalf("got %+v", b)
	}
}

func TestFoldKubeVirtLauncherPods(t *testing.T) {
	row := func(kind, namespace, name, reason string) Issue {
		return newConditionIssue(vmGVR, kind, namespace, name, SeverityWarning, reason, "", time.Time{}, false, "", time.Time{})
	}
	pod := func(vmi string, category issuesapi.Category) Issue {
		i := Issue{Source: SourceProblem, Kind: "Pod", Namespace: "vms", Name: "virt-launcher-" + vmi, Category: category,
			Owner: Ref{Group: "kubevirt.io", Kind: "VirtualMachineInstance", Namespace: "vms", Name: vmi}}
		enrichIdentity(&i)
		return i
	}
	const vm, vmi = "VirtualMachine", "VirtualMachineInstance"
	owned := row(vmi, "vms", "db", "ErrImagePull")
	owned.Owner = Ref{Group: "kubevirt.io", Kind: vm, Namespace: "vms", Name: "db"}
	for _, tc := range []struct {
		name string
		in   []Issue
		want []string // subject kind/name reason
	}{
		{"no Pod row", []Issue{row(vm, "vms", "db", "ErrorUnschedulable"), row(vmi, "vms", "db", "Unschedulable")},
			[]string{"VirtualMachine/db ErrorUnschedulable", "VirtualMachineInstance/db Unschedulable"}},
		{"unschedulable", []Issue{pod("db", issuesapi.CategoryUnschedulable), row(vm, "vms", "db", "ErrorUnschedulable"), row(vmi, "vms", "db", "Unschedulable")},
			[]string{"VirtualMachine/db "}},
		{"image pull", []Issue{row(vm, "vms", "db", "ImagePullBackOff"), row(vmi, "vms", "db", "ErrImagePull"), pod("db", issuesapi.CategoryImagePullFailed)},
			[]string{"VirtualMachine/db "}},
		{"only the VMI has the copy yet", []Issue{pod("db", issuesapi.CategoryImagePullFailed), owned},
			[]string{"VirtualMachine/db "}},
		{"a different failure stays", []Issue{pod("db", issuesapi.CategoryUnschedulable), row(vm, "vms", "db", "ImagePullBackOff")},
			[]string{"VirtualMachineInstance/db ", "VirtualMachine/db ImagePullBackOff"}},
		{"another VM or namespace stays", []Issue{pod("db", issuesapi.CategoryUnschedulable), row(vm, "vms", "web", "ErrorUnschedulable"), row(vm, "other", "db", "ErrorUnschedulable")},
			[]string{"VirtualMachineInstance/db ", "VirtualMachine/web ErrorUnschedulable", "VirtualMachine/db ErrorUnschedulable"}},
		{"standalone VMI", []Issue{pod("solo", issuesapi.CategoryUnschedulable), row(vmi, "vms", "solo", "Unschedulable")},
			[]string{"VirtualMachineInstance/solo "}},
	} {
		var got []string
		for _, i := range foldKubeVirtLauncherPods(tc.in) {
			subject := Ref{Kind: i.Kind, Name: i.Name}
			if i.Owner.Kind != "" {
				subject = i.Owner
			}
			got = append(got, subject.Kind+"/"+subject.Name+" "+i.Reason)
			want := i
			enrichIdentity(&want)
			if i.ID != want.ID {
				t.Errorf("%s: %s keeps the ID of its old subject", tc.name, i.Name)
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// KubeVirt closes a launcher Pod's readiness gate while its guest is paused.
func TestPausedGuestIsExpectedOnItsLauncherPod(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()
	controller := true
	launcher := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "virt-launcher-db", Namespace: "vms", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour)),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "kubevirt.io/v1", Kind: "VirtualMachineInstance", Name: "db", UID: "vmi", Controller: &controller}}},
		Spec: corev1.PodSpec{NodeName: "n", ReadinessGates: []corev1.PodReadinessGate{{ConditionType: "kubevirt.io/virtual-machine-unpaused"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionFalse, Reason: "ReadinessGatesNotReady", LastTransitionTime: metav1.NewTime(time.Now().Add(-30 * time.Minute))},
			{Type: corev1.ContainersReady, Status: corev1.ConditionTrue},
			{Type: "kubevirt.io/virtual-machine-unpaused", Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().Add(-30 * time.Minute))},
		}},
	}
	allow := func(r EvidenceRead) bool {
		return r == EvidenceRead{Group: "kubevirt.io", Resource: "virtualmachineinstances", Namespace: "vms", Verb: "list", Exact: true}
	}
	deny := func(EvidenceRead) bool { return false }
	otherGate := launcher.DeepCopy()
	otherGate.Spec.ReadinessGates = append(otherGate.Spec.ReadinessGates, corev1.PodReadinessGate{ConditionType: "example.com/registered"})
	for _, tc := range []struct {
		fixture string
		pod     *corev1.Pod
		canRead func(EvidenceRead) bool
		want    bool
	}{
		{"paused by a user", launcher, allow, false},
		{"paused by a user", launcher, deny, true},
		{"paused by a user", otherGate, allow, true},
		{"running", launcher, allow, true},
		{"waiting for a DataVolume", launcher, allow, true},
	} {
		provider := kubevirtProvider(t, tc.pod, kubevirtFixture(t, "vmis", tc.fixture))
		found := false
		for _, i := range Compose(provider, Filters{Namespaces: []string{"vms"}, Limit: NoLimit, CanReadEvidence: tc.canRead}) {
			found = found || i.Reason == "ReadinessGatesNotReady"
		}
		if found != tc.want {
			t.Errorf("%s: gate reported = %v, want %v", tc.fixture, found, tc.want)
		}
		k8s.ResetTestDynamicState()
		k8s.ResetTestState()
	}
}

func kubevirtProvider(t *testing.T, pod *corev1.Pod, objects ...runtime.Object) Provider {
	t.Helper()
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod)); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		vmGVR: "VirtualMachineList", vmiGVR: "VirtualMachineInstanceList"}, objects...)
	verbs := []string{"get", "list", "watch"}
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{
		{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachine", Name: "virtualmachines", Namespaced: true, IsCRD: true, Verbs: verbs},
		{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachineInstance", Name: "virtualmachineinstances", Namespaced: true, IsCRD: true, Verbs: verbs},
	}); err != nil {
		t.Fatal(err)
	}
	for _, gvr := range []schema.GroupVersionResource{vmGVR, vmiGVR} {
		if _, err := k8s.GetDynamicResourceCache().ListBlocking(gvr, "vms", 2*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	return NewCacheProviderFor(k8s.Current())
}

// A stopped VM can keep the VMI whose guest failed: the VM reads Stopped, and
// the failure is only on the VMI.
func TestVMFilterKeepsItsInstancesIssues(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()
	vmi := kubevirtFixture(t, "vmis", "failed")
	controller := true
	vmi.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "kubevirt.io/v1", Kind: "VirtualMachine", Name: "db", UID: "vm", Controller: &controller}})
	provider := kubevirtProvider(t, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: "vms"}}, kubevirtFixture(t, "vms", "halted"), vmi)
	for kind, want := range map[string]int{"VirtualMachine": 1, "Deployment": 0} {
		got := Compose(provider, Filters{Namespaces: []string{"vms"}, Kinds: []string{kind}, Grouped: true, Limit: NoLimit})
		if len(got) != want || (want == 1 && (got[0].Kind != "VirtualMachine" || got[0].Reason != "GuestFailed")) {
			t.Errorf("kind=%s: got %+v", kind, got)
		}
	}
}

// The flat list indexes issues by the object they are on, so the VM keeps its own.
func TestFlatIssuesKeepTheVMRow(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()
	controller := true
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "virt-launcher-db", Namespace: "vms", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour)),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "kubevirt.io/v1", Kind: "VirtualMachineInstance", Name: "db", UID: "vmi", Controller: &controller}}},
		Spec:   corev1.PodSpec{Containers: []corev1.Container{{Name: "compute", Image: "x"}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{Name: "compute", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "Back-off"}}}}},
	}
	provider := kubevirtProvider(t, pod, kubevirtFixture(t, "vms", "image pull"))
	filters := Filters{Namespaces: []string{"vms"}, Kinds: []string{"VirtualMachine"}, Limit: NoLimit}
	if got := Compose(provider, filters); len(got) != 1 || got[0].Kind != "VirtualMachine" || got[0].Source != SourceCondition {
		t.Errorf("flat: got %+v", got)
	}
	filters.Grouped = true
	if got := Compose(provider, filters); len(got) != 1 || got[0].Kind != "VirtualMachine" || got[0].Category != issuesapi.CategoryImagePullFailed {
		t.Errorf("grouped: got %+v", got)
	}
}
