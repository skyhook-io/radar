package context

import (
	"reflect"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

func int64Ptr(v int64) *int64 { return &v }

func kubeletDefaultTolerations() []corev1.Toleration {
	return []corev1.Toleration{
		{Key: "node.kubernetes.io/not-ready", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: int64Ptr(300)},
		{Key: "node.kubernetes.io/unreachable", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: int64Ptr(300)},
	}
}

func gpuPod(tolerations []corev1.Toleration, nodeName string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "trainer", Namespace: "ml"},
		Spec: corev1.PodSpec{
			Containers:        []corev1.Container{{Name: "app", Image: "cuda:12"}},
			Tolerations:       tolerations,
			NodeName:          nodeName,
			SchedulerName:     corev1.DefaultSchedulerName,
			PriorityClassName: "training",
		},
	}
}

func minifiedSpec(t *testing.T, obj any, level VerbosityLevel) map[string]any {
	t.Helper()
	var out any
	switch o := obj.(type) {
	case *corev1.Pod:
		var err error
		if out, err = Minify(o, level); err != nil {
			t.Fatal(err)
		}
	case *unstructured.Unstructured:
		out = MinifyUnstructured(o, level)
	}
	spec, _ := out.(map[string]any)["spec"].(map[string]any)
	if spec == nil {
		t.Fatalf("no spec in %#v", out)
	}
	return spec
}

func TestMinifyDetail_GPUPodWithToleration(t *testing.T) {
	gpu := corev1.Toleration{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}
	pod := gpuPod(append([]corev1.Toleration{gpu}, kubeletDefaultTolerations()...), "gpu-node-1")

	spec := minifiedSpec(t, pod, LevelDetail)
	want := []any{map[string]any{"key": "nvidia.com/gpu", "operator": "Exists", "effect": "NoSchedule"}}
	if !reflect.DeepEqual(spec["tolerations"], want) {
		t.Errorf("tolerations = %#v, want only the GPU toleration", spec["tolerations"])
	}
	if spec["nodeName"] != "gpu-node-1" {
		t.Errorf("nodeName = %v", spec["nodeName"])
	}
	if spec["priorityClassName"] != "training" {
		t.Errorf("priorityClassName = %v", spec["priorityClassName"])
	}
	if _, ok := spec["schedulerName"]; ok {
		t.Errorf("default schedulerName kept: %v", spec["schedulerName"])
	}

	compact := minifiedSpec(t, pod, LevelCompact)
	assertKeysAbsent(t, "compact spec", compact, goldenStripPodSchedulingFieldsCompact)
}

func TestMinifyDetail_GPUPodWithoutToleration(t *testing.T) {
	pod := gpuPod(kubeletDefaultTolerations(), "")
	pod.Spec.SchedulerName = "volcano"

	spec := minifiedSpec(t, pod, LevelDetail)
	if _, ok := spec["tolerations"]; ok {
		t.Errorf("only kubelet defaults, want tolerations absent: %#v", spec["tolerations"])
	}
	if spec["schedulerName"] != "volcano" {
		t.Errorf("non-default schedulerName = %v, want kept", spec["schedulerName"])
	}
}

func TestMinifyDetail_DefaultTolerationsDroppedOnlyOnExactMatch(t *testing.T) {
	custom := []corev1.Toleration{
		{Key: "node.kubernetes.io/not-ready", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: int64Ptr(30)},
		{Key: "node.kubernetes.io/unreachable", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute},
		{Key: "node.kubernetes.io/unreachable", Operator: corev1.TolerationOpEqual, Value: "x", Effect: corev1.TaintEffectNoExecute, TolerationSeconds: int64Ptr(300)},
	}
	pod := gpuPod(append(kubeletDefaultTolerations(), custom...), "")

	for name, obj := range map[string]any{
		"typed":        pod,
		"unstructured": toUnstructured(t, pod),
	} {
		got, _ := minifiedSpec(t, obj, LevelDetail)["tolerations"].([]any)
		if len(got) != len(custom) {
			t.Fatalf("%s: tolerations = %#v, want the %d custom ones", name, got, len(custom))
		}
		first := got[0].(map[string]any)
		if first["key"] != "node.kubernetes.io/not-ready" || first["tolerationSeconds"] == nil {
			t.Errorf("%s: same key with different seconds should stay: %#v", name, first)
		}
	}
}

func TestMinifyDetail_TemplateKeepsDeclaredEvictionTolerations(t *testing.T) {
	deploy := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Name: "trainer", Namespace: "ml"},
		Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: gpuPod(kubeletDefaultTolerations(), "").Spec}},
	}
	out, err := Minify(deploy, LevelDetail)
	if err != nil {
		t.Fatal(err)
	}
	tmpl, _ := nestedMapAt(out.(map[string]any), []string{"spec", "template", "spec"})
	if got, _ := tmpl["tolerations"].([]any); len(got) != 2 {
		t.Errorf("template tolerations = %#v, want both declared ones kept", tmpl["tolerations"])
	}
	if _, ok := tmpl["schedulerName"]; ok {
		t.Errorf("default schedulerName kept on template: %v", tmpl["schedulerName"])
	}
}

func toUnstructured(t *testing.T, pod *corev1.Pod) *unstructured.Unstructured {
	t.Helper()
	obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pod)
	if err != nil {
		t.Fatal(err)
	}
	obj["apiVersion"], obj["kind"] = "v1", "Pod"
	return &unstructured.Unstructured{Object: obj}
}

func TestMinify_KueueResourceFlavorKeepsTolerations(t *testing.T) {
	flavor := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta1",
		"kind":       "ResourceFlavor",
		"metadata":   map[string]any{"name": "gpu"},
		"spec": map[string]any{
			"nodeLabels":  map[string]any{"cloud.google.com/gke-accelerator": "nvidia-l4"},
			"nodeTaints":  []any{map[string]any{"key": "nvidia.com/gpu", "value": "present", "effect": "NoSchedule"}},
			"tolerations": []any{map[string]any{"key": "nvidia.com/gpu", "operator": "Exists", "effect": "NoSchedule"}},
		},
	}}
	for _, level := range []VerbosityLevel{LevelDetail, LevelCompact} {
		assertKeysPresent(t, "ResourceFlavor spec", minifiedSpec(t, flavor, level), []string{"nodeLabels", "nodeTaints", "tolerations"})
	}
}

func TestMinify_KueueWorkloadKeepsPriority(t *testing.T) {
	workload := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta1",
		"kind":       "Workload",
		"metadata":   map[string]any{"name": "job-trainer", "namespace": "ml"},
		"spec": map[string]any{
			"queueName":           "gpu-queue",
			"priority":            int64(1000),
			"priorityClassName":   "high",
			"priorityClassSource": "kueue.x-k8s.io/workloadpriorityclass",
			"podSets":             []any{map[string]any{"name": "main", "count": int64(1)}},
		},
	}}
	for _, level := range []VerbosityLevel{LevelDetail, LevelCompact} {
		assertKeysPresent(t, "Workload spec", minifiedSpec(t, workload, level), []string{"priority", "priorityClassName", "priorityClassSource", "queueName"})
	}
}
