package k8s

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/pkg/karpenter"
)

type gpuRolloutOpts struct {
	replicas          int32
	strategyType      appsv1.DeploymentStrategyType
	maxSurge          *intstr.IntOrString
	maxUnavailable    *intstr.IntOrString
	resourceName      string
	nodeAlloc         string
	oldReq            string
	newReq            string
	schedMsg          string
	nodeCordoned      bool
	nodeNotReady      bool
	nodeDeleting      bool
	nodeTaint         *corev1.Taint
	newTolerations    []corev1.Toleration
	newNodeSelector   map[string]string
	schedulerName     string
	secondOldPod      bool
	unrelatedOldOwner bool
	oldRSRevision     string
	omitOldRSRevision bool
	oldRSDesiredZero  bool
	paused            bool
	staleGen          bool
	antiAffinity      bool
	topologySpread    bool
	hostPort          int32
	initHostPort      int32
	oldPVC            string
	newPVC            string
	ephemeralVol      bool
	draClaim          bool
	oldRuntimeClass   string
	newRuntimeClass   string
}

func defaultGPURolloutOpts() gpuRolloutOpts {
	return gpuRolloutOpts{
		replicas:        1,
		strategyType:    appsv1.RollingUpdateDeploymentStrategyType,
		resourceName:    "nvidia.com/gpu",
		nodeAlloc:       "4",
		oldReq:          "4",
		newReq:          "4",
		schedMsg:        "0/1 nodes are available: 1 Insufficient nvidia.com/gpu.",
		newNodeSelector: map[string]string{"gpu-pool": "l4"},
		oldRSRevision:   "1",
	}
}

func buildGPURolloutObjects(now time.Time, opts gpuRolloutOpts) []runtime.Object {
	depUID := types.UID("dep-gpu-uid")
	oldRSUID := types.UID("rs-old-uid")
	newRSUID := types.UID("rs-new-uid")
	created := metav1.NewTime(now.Add(-5 * time.Minute))

	readyStatus := corev1.ConditionTrue
	if opts.nodeNotReady {
		readyStatus = corev1.ConditionFalse
	}
	var taints []corev1.Taint
	if opts.nodeTaint != nil {
		taints = append(taints, *opts.nodeTaint)
	}
	nodeMeta := metav1.ObjectMeta{
		Name:   "gpu-node-1",
		Labels: map[string]string{"gpu-pool": "l4"},
	}
	if opts.nodeDeleting {
		delAt := metav1.NewTime(now.Add(-time.Minute))
		nodeMeta.DeletionTimestamp = &delAt
		nodeMeta.Finalizers = []string{"example.com/cleanup"}
	}
	node := &corev1.Node{
		ObjectMeta: nodeMeta,
		Spec: corev1.NodeSpec{
			Unschedulable: opts.nodeCordoned,
			Taints:        taints,
		},
		Status: corev1.NodeStatus{
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: readyStatus}},
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:                     resource.MustParse("48"),
				corev1.ResourceMemory:                  resource.MustParse("192Gi"),
				corev1.ResourcePods:                    resource.MustParse("110"),
				corev1.ResourceName(opts.resourceName): resource.MustParse(opts.nodeAlloc),
			},
		},
	}

	var ru *appsv1.RollingUpdateDeployment
	if opts.maxSurge != nil || opts.maxUnavailable != nil {
		ru = &appsv1.RollingUpdateDeployment{
			MaxSurge:       opts.maxSurge,
			MaxUnavailable: opts.maxUnavailable,
		}
	}
	obsGen := int64(2)
	if opts.staleGen {
		obsGen = 1
	}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "model",
			Namespace:   "ml",
			UID:         depUID,
			Generation:  2,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &opts.replicas,
			Paused:   opts.paused,
			Strategy: appsv1.DeploymentStrategy{
				Type:          opts.strategyType,
				RollingUpdate: ru,
			},
		},
		Status: appsv1.DeploymentStatus{ObservedGeneration: obsGen},
	}

	oldOwnerDepName := "model"
	oldOwnerDepUID := depUID
	if opts.unrelatedOldOwner {
		oldOwnerDepName = "other-model"
		oldOwnerDepUID = "dep-other-uid"
	}

	one := int32(1)
	oldDesired := int32(1)
	if opts.oldRSDesiredZero {
		oldDesired = 0
	}
	oldRSAnnotations := map[string]string{}
	if !opts.omitOldRSRevision {
		oldRSAnnotations["deployment.kubernetes.io/revision"] = opts.oldRSRevision
	}
	oldRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "model-old",
			Namespace:   "ml",
			UID:         oldRSUID,
			Annotations: oldRSAnnotations,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: oldOwnerDepName, UID: oldOwnerDepUID, Controller: new(true),
			}},
		},
		Spec:   appsv1.ReplicaSetSpec{Replicas: &oldDesired},
		Status: appsv1.ReplicaSetStatus{Replicas: 1},
	}
	newRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "model-new",
			Namespace:   "ml",
			UID:         newRSUID,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "model", UID: depUID, Controller: new(true),
			}},
		},
		Spec:   appsv1.ReplicaSetSpec{Replicas: &one},
		Status: appsv1.ReplicaSetStatus{Replicas: 1},
	}

	oldPodSpec := corev1.PodSpec{
		NodeName: "gpu-node-1",
		Containers: []corev1.Container{{
			Name: "server",
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:                     resource.MustParse("1"),
					corev1.ResourceMemory:                  resource.MustParse("4Gi"),
					corev1.ResourceName(opts.resourceName): resource.MustParse(opts.oldReq),
				},
				Limits: corev1.ResourceList{
					corev1.ResourceName(opts.resourceName): resource.MustParse(opts.oldReq),
				},
			},
		}},
	}
	if opts.oldPVC != "" {
		oldPodSpec.Volumes = append(oldPodSpec.Volumes, corev1.Volume{
			Name:         "weights",
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: opts.oldPVC}},
		})
	}
	if opts.oldRuntimeClass != "" {
		rc := opts.oldRuntimeClass
		oldPodSpec.RuntimeClassName = &rc
	}
	oldPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "model-old-a",
			Namespace:         "ml",
			UID:               "pod-old-a",
			CreationTimestamp: created,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "model-old", UID: oldRSUID, Controller: new(true),
			}},
		},
		Spec:   oldPodSpec,
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}

	newContainer := corev1.Container{
		Name: "server",
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:                     resource.MustParse("1"),
				corev1.ResourceMemory:                  resource.MustParse("4Gi"),
				corev1.ResourceName(opts.resourceName): resource.MustParse(opts.newReq),
			},
			Limits: corev1.ResourceList{
				corev1.ResourceName(opts.resourceName): resource.MustParse(opts.newReq),
			},
		},
	}
	if opts.hostPort > 0 {
		newContainer.Ports = []corev1.ContainerPort{{ContainerPort: 8000, HostPort: opts.hostPort}}
	}
	newPodSpec := corev1.PodSpec{
		SchedulerName: opts.schedulerName,
		NodeSelector:  opts.newNodeSelector,
		Tolerations:   opts.newTolerations,
		Containers:    []corev1.Container{newContainer},
	}
	if opts.initHostPort > 0 {
		always := corev1.ContainerRestartPolicyAlways
		newPodSpec.InitContainers = []corev1.Container{{
			Name:          "sidecar",
			RestartPolicy: &always,
			Ports:         []corev1.ContainerPort{{ContainerPort: 9090, HostPort: opts.initHostPort}},
		}}
	}
	if opts.newPVC != "" {
		newPodSpec.Volumes = append(newPodSpec.Volumes, corev1.Volume{
			Name:         "weights",
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: opts.newPVC}},
		})
	}
	if opts.ephemeralVol {
		newPodSpec.Volumes = append(newPodSpec.Volumes, corev1.Volume{
			Name:         "scratch",
			VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{}},
		})
	}
	if opts.draClaim {
		claimName := "gpu-claim"
		newPodSpec.ResourceClaims = []corev1.PodResourceClaim{{
			Name:              "gpu",
			ResourceClaimName: &claimName,
		}}
	}
	if opts.newRuntimeClass != "" {
		rc := opts.newRuntimeClass
		newPodSpec.RuntimeClassName = &rc
	}
	if opts.antiAffinity {
		newPodSpec.Affinity = &corev1.Affinity{
			PodAntiAffinity: &corev1.PodAntiAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
					TopologyKey: "kubernetes.io/hostname",
				}},
			},
		}
	}
	if opts.topologySpread {
		newPodSpec.TopologySpreadConstraints = []corev1.TopologySpreadConstraint{{
			MaxSkew:           1,
			TopologyKey:       "topology.kubernetes.io/zone",
			WhenUnsatisfiable: corev1.DoNotSchedule,
		}}
	}
	newPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "model-new-x",
			Namespace:         "ml",
			UID:               "pod-new-x",
			CreationTimestamp: created,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "model-new", UID: newRSUID, Controller: new(true),
			}},
		},
		Spec: newPodSpec,
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:               corev1.PodScheduled,
				Status:             corev1.ConditionFalse,
				Reason:             corev1.PodReasonUnschedulable,
				Message:            opts.schedMsg,
				LastTransitionTime: created,
			}},
		},
	}

	objs := []runtime.Object{node, dep, oldRS, newRS, oldPod, newPod}
	if opts.secondOldPod {
		p2 := oldPod.DeepCopy()
		p2.Name = "model-old-b"
		p2.UID = "pod-old-b"
		objs = append(objs, p2)
	}
	return objs
}

func TestDetectSchedulingProblems_GPURolloutHolderPositiveCases(t *testing.T) {
	one := intstr.FromInt32(1)
	zero := intstr.FromInt32(0)

	cases := []struct {
		name  string
		mut   func(*gpuRolloutOpts)
		wantR string
	}{
		{
			name:  "1-replica default RollingUpdate with nvidia.com/gpu",
			mut:   func(o *gpuRolloutOpts) {},
			wantR: "nvidia.com/gpu",
		},
		{
			name: "1-replica explicit maxSurge=1 maxUnavailable=0 with mixed node rejections",
			mut: func(o *gpuRolloutOpts) {
				o.maxSurge, o.maxUnavailable = &one, &zero
				o.schedMsg = "0/10 nodes are available: 1 Insufficient nvidia.com/gpu, 6 node(s) didn't match Pod's node affinity/selector, 3 node(s) had untolerated taint(s)."
			},
			wantR: "nvidia.com/gpu",
		},
		{
			name: "same PVC mounted by both old and new pod allows strategy advice",
			mut: func(o *gpuRolloutOpts) {
				o.oldPVC = "model-weights"
				o.newPVC = "model-weights"
			},
			wantR: "nvidia.com/gpu",
		},
		{
			name: "AMD GPU accelerator resource",
			mut: func(o *gpuRolloutOpts) {
				o.resourceName = "amd.com/gpu"
				o.schedMsg = "0/1 nodes are available: 1 Insufficient amd.com/gpu."
			},
			wantR: "amd.com/gpu",
		},
		{
			name: "NVIDIA MIG slice resource",
			mut: func(o *gpuRolloutOpts) {
				o.resourceName = "nvidia.com/mig-3g.40gb"
				o.nodeAlloc, o.oldReq, o.newReq = "2", "2", "2"
				o.schedMsg = "0/1 nodes are available: 1 Insufficient nvidia.com/mig-3g.40gb."
			},
			wantR: "nvidia.com/mig-3g.40gb",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetTestState()
			now := time.Now()
			opts := defaultGPURolloutOpts()
			tc.mut(&opts)
			if err := InitTestResourceCache(fake.NewClientset(buildGPURolloutObjects(now, opts)...)); err != nil {
				t.Fatal(err)
			}
			dets := DetectSchedulingProblems(GetResourceCache(), "ml")
			if len(dets) != 1 {
				t.Fatalf("got %d detections, want 1", len(dets))
			}
			d := dets[0]
			if !strings.Contains(d.Cause, "Old pod model-old-a of Deployment model holds") ||
				!strings.Contains(d.Cause, tc.wantR) || !strings.Contains(d.Cause, "on node gpu-node-1") {
				t.Fatalf("unexpected cause: %q", d.Cause)
			}
			if !strings.Contains(d.Action, "spec.strategy.type to Recreate (removing spec.strategy.rollingUpdate)") ||
				!strings.Contains(d.Action, "maxSurge: 0 with maxUnavailable: 1") ||
				!strings.Contains(d.Action, "no other placement constraint or pending pod") ||
				!strings.Contains(d.Action, "unavailable until the replacement schedules and becomes ready") ||
				strings.Contains(d.Action, "brief downtime") {
				t.Fatalf("unexpected action: %q", d.Action)
			}
			if len(d.RequiredReads) != 4 || d.Degraded == nil || !d.Degraded.KeepSubjectOnset {
				t.Fatalf("expected 4 exact/node reads and degraded fallback, got reads=%+v degraded=%+v", d.RequiredReads, d.Degraded)
			}
			if d.Degraded.Degraded == nil {
				t.Fatalf("expected inner non-holder degraded fallback behind holder form, got %+v", d.Degraded)
			}
			for fallback := d.Degraded.Degraded; fallback != nil; fallback = fallback.Degraded {
				if strings.Contains(fallback.Cause, "model-old-a") || strings.Contains(fallback.Action, "Recreate") {
					t.Fatalf("degraded fallback leaked holder details: %+v", fallback)
				}
			}
		})
	}
}

func TestDetectSchedulingProblems_GPURolloutHolderWithholdsDisruptiveAdviceOnUnresolvedConstraints(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*gpuRolloutOpts)
	}{
		{"new pod introduces a PVC not mounted by old pod", func(o *gpuRolloutOpts) {
			o.oldPVC = "weights-zone-a"
			o.newPVC = "weights-zone-b"
		}},
		{"new pod adds a generic ephemeral volume", func(o *gpuRolloutOpts) { o.ephemeralVol = true }},
		{"new pod declares a DRA ResourceClaim", func(o *gpuRolloutOpts) { o.draClaim = true }},
		{"new pod declares hostPort on regular container", func(o *gpuRolloutOpts) { o.hostPort = 8000 }},
		{"new pod declares hostPort on native sidecar init container", func(o *gpuRolloutOpts) { o.initHostPort = 9090 }},
		{"new pod has required pod anti-affinity", func(o *gpuRolloutOpts) { o.antiAffinity = true }},
		{"new pod has DoNotSchedule topologySpreadConstraints", func(o *gpuRolloutOpts) { o.topologySpread = true }},
		{"new pod changes runtimeClassName", func(o *gpuRolloutOpts) { o.newRuntimeClass = "nvidia" }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetTestState()
			now := time.Now()
			opts := defaultGPURolloutOpts()
			tc.mut(&opts)
			if err := InitTestResourceCache(fake.NewClientset(buildGPURolloutObjects(now, opts)...)); err != nil {
				t.Fatal(err)
			}
			dets := DetectSchedulingProblems(GetResourceCache(), "ml")
			if len(dets) != 1 {
				t.Fatalf("got %d detections, want 1", len(dets))
			}
			d := dets[0]
			if !strings.Contains(d.Cause, "Old pod model-old-a of Deployment model holds 4 nvidia.com/gpu on node gpu-node-1") {
				t.Fatalf("%s should preserve factual holder cause, got %q", tc.name, d.Cause)
			}
			if strings.Contains(d.Action, "Recreate") || strings.Contains(d.Action, "maxSurge") {
				t.Fatalf("%s must withhold disruptive strategy advice, got action=%q", tc.name, d.Action)
			}
			if !strings.Contains(d.Action, "Verify the replacement pod's placement constraints") {
				t.Fatalf("%s expected cautious constraint-verification action, got %q", tc.name, d.Action)
			}
		})
	}
}

func TestDetectSchedulingProblems_GPURolloutHolderRespectsFaultedAndQuarantinedNodes(t *testing.T) {
	t.Run("holder node with GPU fault condition withholds disruptive advice", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		objs := buildGPURolloutObjects(now, defaultGPURolloutOpts())
		node := objs[0].(*corev1.Node)
		node.Status.Conditions = append(node.Status.Conditions, corev1.NodeCondition{
			Type:   "GpuMemWatch",
			Status: corev1.ConditionTrue,
			Reason: "ECCError",
		})
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		dets := DetectSchedulingProblems(GetResourceCache(), "ml")
		if len(dets) != 1 {
			t.Fatalf("got %d detections, want 1", len(dets))
		}
		if !strings.Contains(dets[0].Cause, "Old pod model-old-a of Deployment model holds 4 nvidia.com/gpu on node gpu-node-1") {
			t.Fatalf("expected factual holder cause, got %q", dets[0].Cause)
		}
		if strings.Contains(dets[0].Action, "Recreate") || strings.Contains(dets[0].Action, "maxSurge") {
			t.Fatalf("faulted holder node must not receive disruptive reuse advice: %q", dets[0].Action)
		}
		if !strings.Contains(dets[0].Action, "active fault or quarantine mark") {
			t.Fatalf("expected fault/quarantine warning on holder node, got %q", dets[0].Action)
		}
	})

	t.Run("holder node with quarantine taint and wildcard toleration withholds disruptive advice", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		opts := defaultGPURolloutOpts()
		opts.nodeTaint = &corev1.Taint{Key: "nvidia.com/gpu-error", Value: "true", Effect: corev1.TaintEffectNoSchedule}
		opts.newTolerations = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
		if err := InitTestResourceCache(fake.NewClientset(buildGPURolloutObjects(now, opts)...)); err != nil {
			t.Fatal(err)
		}
		dets := DetectSchedulingProblems(GetResourceCache(), "ml")
		if len(dets) != 1 {
			t.Fatalf("got %d detections, want 1", len(dets))
		}
		if strings.Contains(dets[0].Action, "Recreate") || !strings.Contains(dets[0].Action, "active fault or quarantine mark") {
			t.Fatalf("quarantined holder node under wildcard toleration must withhold disruptive advice, got %q", dets[0].Action)
		}
	})

	t.Run("mixed cluster preserves NVSentinel quarantine warning for sibling candidate node", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		opts := defaultGPURolloutOpts()
		opts.schedMsg = "0/2 nodes are available: 1 Insufficient nvidia.com/gpu, 1 node(s) were unschedulable."
		objs := buildGPURolloutObjects(now, opts)
		quarantinedSibling := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "gpu-node-2",
				Labels: map[string]string{"gpu-pool": "l4"},
				Annotations: map[string]string{
					"quarantineHealthEvent":           `{"checkName":"GpuMemWatch"}`,
					"quarantineHealthEventIsCordoned": "True",
				},
			},
			Spec: corev1.NodeSpec{Unschedulable: true},
			Status: corev1.NodeStatus{
				Conditions: []corev1.NodeCondition{
					{Type: corev1.NodeReady, Status: corev1.ConditionTrue},
					{Type: "GpuMemWatch", Status: corev1.ConditionTrue},
				},
				Allocatable: corev1.ResourceList{
					corev1.ResourceCPU:                    resource.MustParse("48"),
					corev1.ResourceMemory:                 resource.MustParse("192Gi"),
					corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("4"),
				},
			},
		}
		objs = append(objs, quarantinedSibling)
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		dets := DetectSchedulingProblems(GetResourceCache(), "ml")
		if len(dets) != 1 {
			t.Fatalf("got %d detections, want 1", len(dets))
		}
		if !strings.Contains(dets[0].Cause, "Old pod model-old-a") || !strings.Contains(dets[0].Cause, "gpu-node-2 is cordoned by NVSentinel") {
			t.Fatalf("mixed cluster must preserve both holder and NVSentinel causes: %q", dets[0].Cause)
		}
		if !strings.Contains(dets[0].Action, "spec.strategy.type to Recreate") || !strings.Contains(dets[0].Action, "Don't uncordon node gpu-node-2") {
			t.Fatalf("mixed cluster must preserve NVSentinel quarantine warning alongside holder action: %q", dets[0].Action)
		}
	})

	t.Run("unrelated quarantined node outside pod nodeSelector does not pollute holder action", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		opts := defaultGPURolloutOpts()
		opts.schedMsg = "0/2 nodes are available: 1 Insufficient nvidia.com/gpu, 1 node(s) had untolerated taint {nvidia.com/gpu-error: true}."
		objs := buildGPURolloutObjects(now, opts)
		unrelatedQuarantined := &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{
				Name:   "a100-node-1",
				Labels: map[string]string{"gpu-pool": "a100"},
			},
			Spec: corev1.NodeSpec{
				Taints: []corev1.Taint{{Key: "nvidia.com/gpu-error", Value: "true", Effect: corev1.TaintEffectNoSchedule}},
			},
			Status: corev1.NodeStatus{
				Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
				Allocatable: corev1.ResourceList{
					corev1.ResourceCPU:                    resource.MustParse("48"),
					corev1.ResourceMemory:                 resource.MustParse("192Gi"),
					corev1.ResourceName("nvidia.com/gpu"): resource.MustParse("8"),
				},
			},
		}
		objs = append(objs, unrelatedQuarantined)
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		dets := DetectSchedulingProblems(GetResourceCache(), "ml")
		if len(dets) != 1 {
			t.Fatalf("got %d detections, want 1", len(dets))
		}
		if strings.Contains(dets[0].Action, "quarantine taint") || strings.Contains(dets[0].Action, "gpu-error") {
			t.Fatalf("unrelated non-target quarantined node must not add quarantine warning to holder action: %q", dets[0].Action)
		}
	})
}

func TestDetectSchedulingProblems_GPURolloutHolderControls(t *testing.T) {
	one := intstr.FromInt32(1)

	cases := []struct {
		name string
		mut  func(*gpuRolloutOpts)
	}{
		{"multi-replica deployment out of v1 scope", func(o *gpuRolloutOpts) { o.replicas = 2 }},
		{"Recreate strategy", func(o *gpuRolloutOpts) { o.strategyType = appsv1.RecreateDeploymentStrategyType }},
		{"maxUnavailable=1 allows evicting old pod", func(o *gpuRolloutOpts) { o.maxUnavailable = &one }},
		{"unrelated workload holds GPUs", func(o *gpuRolloutOpts) { o.unrelatedOldOwner = true }},
		{"two old pods cannot be attributed to one holder", func(o *gpuRolloutOpts) { o.secondOldPod = true }},
		{"old pod holds fewer GPUs than new pod requests", func(o *gpuRolloutOpts) { o.oldReq = "2"; o.newReq = "4" }},
		{"new pod nodeSelector excludes old pod node", func(o *gpuRolloutOpts) { o.newNodeSelector = map[string]string{"gpu-pool": "h100"} }},
		{"old pod node is cordoned", func(o *gpuRolloutOpts) { o.nodeCordoned = true }},
		{"old pod node is NotReady", func(o *gpuRolloutOpts) { o.nodeNotReady = true }},
		{"old pod node has deletionTimestamp (removing)", func(o *gpuRolloutOpts) { o.nodeDeleting = true }},
		{"old pod node has Karpenter disrupted taint even with wildcard toleration", func(o *gpuRolloutOpts) {
			o.nodeTaint = &corev1.Taint{Key: "karpenter.sh/disrupted", Effect: corev1.TaintEffectNoSchedule}
			o.newTolerations = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
		}},
		{"old pod node carries untolerated taint", func(o *gpuRolloutOpts) {
			o.nodeTaint = &corev1.Taint{Key: "dedicated", Value: "other", Effect: corev1.TaintEffectNoSchedule}
		}},
		{"old ReplicaSet missing revision annotation", func(o *gpuRolloutOpts) { o.omitOldRSRevision = true }},
		{"old ReplicaSet has duplicate current revision", func(o *gpuRolloutOpts) { o.oldRSRevision = "2" }},
		{"old ReplicaSet has newer revision", func(o *gpuRolloutOpts) { o.oldRSRevision = "3" }},
		{"old ReplicaSet already scaling down (spec.replicas=0)", func(o *gpuRolloutOpts) { o.oldRSDesiredZero = true }},
		{"non-default scheduler", func(o *gpuRolloutOpts) { o.schedulerName = "volcano" }},
		{"verdict has non-resource hard blocker", func(o *gpuRolloutOpts) {
			o.schedMsg = "0/2 nodes are available: 1 Insufficient nvidia.com/gpu, 1 didn't match pod anti-affinity rules."
		}},
		{"paused deployment", func(o *gpuRolloutOpts) { o.paused = true }},
		{"stale observedGeneration", func(o *gpuRolloutOpts) { o.staleGen = true }},
		{"non-accelerator resource shortage (CPU only)", func(o *gpuRolloutOpts) {
			o.schedMsg = "0/1 nodes are available: 1 Insufficient cpu."
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer ResetTestState()
			now := time.Now()
			opts := defaultGPURolloutOpts()
			tc.mut(&opts)
			if err := InitTestResourceCache(fake.NewClientset(buildGPURolloutObjects(now, opts)...)); err != nil {
				t.Fatal(err)
			}
			dets := DetectSchedulingProblems(GetResourceCache(), "ml")
			if len(dets) != 1 {
				t.Fatalf("got %d detections, want 1", len(dets))
			}
			if strings.Contains(dets[0].Cause, "holds ") || strings.Contains(dets[0].Action, "Recreate") {
				t.Fatalf("%s should not fire GPU rollout holder, got cause=%q action=%q", tc.name, dets[0].Cause, dets[0].Action)
			}
		})
	}
}

func TestDetectSchedulingProblems_GPURolloutHolderDefersToKarpenterAndDegradesCleanly(t *testing.T) {
	defer ResetTestState()
	timeline.ResetStore()
	t.Cleanup(timeline.ResetStore)
	if err := timeline.InitStore(timeline.StoreConfig{Type: timeline.StoreTypeMemory, MaxSize: 200}); err != nil {
		t.Fatalf("InitStore: %v", err)
	}
	now := time.Now().UTC()
	timeline.SetObservationStartForTest(now.Add(-time.Hour))
	ctxName := ActiveClusterContext()
	if err := timeline.GetStore().AppendBatch(context.Background(), []timeline.TimelineEvent{
		{
			ID: "gpu-nc-1-add", Timestamp: now.Add(-10 * time.Minute), ClusterContext: ctxName,
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-aaa", UID: "nc-1", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		},
		{
			ID: "gpu-nc-1-fail", Timestamp: now.Add(-10*time.Minute + time.Second), ClusterContext: ctxName,
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-aaa", UID: "nc-1", EventType: timeline.EventTypeWarning,
			Reason:  "LaunchFailed",
			Message: "creating instance, with fleet error(s), VcpuLimitExceeded: vCPU limit exceeded",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		},
		{
			ID: "gpu-nc-2-add", Timestamp: now.Add(-5 * time.Minute), ClusterContext: ctxName,
			Source: timeline.SourceInformer, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-bbb", UID: "nc-2", EventType: timeline.EventTypeAdd,
			Labels: map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		},
		{
			ID: "gpu-nc-2-fail", Timestamp: now.Add(-5*time.Minute + time.Second), ClusterContext: ctxName,
			Source: timeline.SourceK8sEvent, Kind: "NodeClaim", APIVersion: karpenter.APIVersionV1,
			Name: "gpu-batch-bbb", UID: "nc-2", EventType: timeline.EventTypeWarning,
			Reason:  "LaunchFailed",
			Message: "creating instance, with fleet error(s), VcpuLimitExceeded: vCPU limit exceeded",
			Labels:  map[string]string{karpenter.NodePoolLabelKey: "gpu-batch"},
		},
	}); err != nil {
		t.Fatalf("AppendBatch: %v", err)
	}

	pool := testReadyGPUNodePool("gpu-batch")
	pool.Object["spec"].(map[string]any)["template"].(map[string]any)["metadata"].(map[string]any)["labels"] = map[string]any{"gpu-pool": "l4"}
	pool.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["taints"] = nil
	specReqs := pool.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["requirements"].([]any)
	specReqs = append(specReqs, map[string]any{"key": "karpenter.sh/capacity-type", "operator": "In", "values": []any{"on-demand"}})
	pool.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["requirements"] = specReqs
	seedKarpenterNodePoolsForTest(t, pool, testReadyEC2NodeClass("playground-al2023"))

	opts := defaultGPURolloutOpts()
	objs := buildGPURolloutObjects(now, opts)
	if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
		t.Fatal(err)
	}
	dets := DetectSchedulingProblems(GetResourceCache(), "ml")
	if len(dets) != 1 {
		t.Fatalf("got %d detections, want 1", len(dets))
	}
	d := dets[0]
	if d.KarpenterPoolProvisioning == nil {
		t.Fatalf("expected KarpenterPoolProvisioning to trigger on repeated launch failures; got %+v", d)
	}
	if strings.Contains(d.Cause, "Old pod model-old-a") {
		t.Fatalf("Karpenter provisioning diagnosis must stay primary, got cause=%q", d.Cause)
	}
	if d.Degraded == nil || !strings.Contains(d.Degraded.Cause, "Old pod model-old-a") || len(d.Degraded.RequiredReads) != 4 {
		t.Fatalf("Karpenter degraded chain must retain independently gated GPU holder, got %+v", d.Degraded)
	}
	if d.Degraded.Degraded == nil || strings.Contains(d.Degraded.Degraded.Cause, "Old pod model-old-a") {
		t.Fatalf("holder's own degraded fallback must remain clean, got %+v", d.Degraded.Degraded)
	}
}
