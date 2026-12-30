package k8s

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

type startupProbeFixtureOpts struct {
	deadlineExceeded bool
	started          *bool
	restartCount     int32
	withReadiness    bool
	withRWOPVC       bool
	withOldRS        bool
	withEvictedPod   bool
	elapsed          time.Duration
	periodSeconds    int32
	failureThreshold int32
	paused           bool
	staleGen         bool
}

func startupProbeFixture(now time.Time, opts startupProbeFixtureOpts) []runtime.Object {
	replicas := int32(1)
	deadline := int32(600)
	depUID := types.UID("dep-slow-uid")
	rsUID := types.UID("rs-slow-uid")
	created := metav1.NewTime(now.Add(-12 * time.Minute))

	conds := []appsv1.DeploymentCondition{{
		Type:               appsv1.DeploymentAvailable,
		Status:             corev1.ConditionFalse,
		LastTransitionTime: created,
	}}
	if opts.deadlineExceeded {
		conds = append(conds, appsv1.DeploymentCondition{
			Type:               appsv1.DeploymentProgressing,
			Status:             corev1.ConditionFalse,
			Reason:             "ProgressDeadlineExceeded",
			Message:            `ReplicaSet "slow-model-abc" has timed out progressing.`,
			LastTransitionTime: metav1.NewTime(now.Add(-2 * time.Minute)),
		})
	}

	obsGen := int64(2)
	if opts.staleGen {
		obsGen = 1
	}

	container := corev1.Container{
		Name:  "server",
		Image: "busybox:1.36",
		StartupProbe: &corev1.Probe{
			ProbeHandler:     corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"cat", "/tmp/ready"}}},
			PeriodSeconds:    opts.periodSeconds,
			FailureThreshold: opts.failureThreshold,
		},
	}
	if opts.withReadiness {
		container.ReadinessProbe = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"cat", "/tmp/ready"}}},
		}
	}

	var volumes []corev1.Volume
	if opts.withRWOPVC {
		container.VolumeMounts = []corev1.VolumeMount{{Name: "cache", MountPath: "/models"}}
		volumes = []corev1.Volume{{
			Name:         "cache",
			VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "model-cache"}},
		}}
	}

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "slow-model",
			Namespace:         "ml",
			UID:               depUID,
			Generation:        2,
			CreationTimestamp: created,
			Annotations:       map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
		Spec: appsv1.DeploymentSpec{
			Replicas:                &replicas,
			ProgressDeadlineSeconds: &deadline,
			Paused:                  opts.paused,
			Strategy:                appsv1.DeploymentStrategy{Type: appsv1.RollingUpdateDeploymentStrategyType},
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{container},
					Volumes:    volumes,
				},
			},
		},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration:  obsGen,
			Replicas:            1,
			UpdatedReplicas:     1,
			UnavailableReplicas: 1,
			AvailableReplicas:   0,
			Conditions:          conds,
		},
	}

	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "slow-model-abc",
			Namespace:   "ml",
			UID:         rsUID,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "slow-model", UID: depUID, Controller: new(true),
			}},
		},
		Spec: appsv1.ReplicaSetSpec{Replicas: &replicas},
	}

	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "slow-model-abc-0",
			Namespace:         "ml",
			UID:               "pod-slow-uid",
			CreationTimestamp: created,
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "slow-model-abc", UID: rsUID, Controller: new(true),
			}},
		},
		Spec: corev1.PodSpec{
			NodeName:   "node-1",
			Containers: []corev1.Container{container},
			Volumes:    volumes,
		},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			Conditions: []corev1.PodCondition{
				{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: created},
			},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:         "server",
				Ready:        false,
				Started:      opts.started,
				RestartCount: opts.restartCount,
				State: corev1.ContainerState{
					Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-opts.elapsed))},
				},
			}},
		},
	}

	objs := []runtime.Object{dep, rs, pod}
	if opts.withOldRS {
		oldRSUID := types.UID("rs-slow-old-uid")
		zero := int32(0)
		oldRS := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:        "slow-model-old",
				Namespace:   "ml",
				UID:         oldRSUID,
				Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1", Kind: "Deployment", Name: "slow-model", UID: depUID, Controller: new(true),
				}},
			},
			Spec: appsv1.ReplicaSetSpec{Replicas: &zero},
		}
		oldPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "slow-model-old-0",
				Namespace:         "ml",
				UID:               "pod-old-uid",
				CreationTimestamp: created,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "slow-model-old", UID: oldRSUID, Controller: new(true),
				}},
			},
			Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "server", Image: "busybox:1.35"}}},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name: "server", Ready: false, RestartCount: 5,
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				}},
			},
		}
		objs = append(objs, oldRS, oldPod)
	}
	if opts.withEvictedPod {
		evicted := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "slow-model-abc-evicted",
				Namespace:         "ml",
				UID:               "pod-evicted-uid",
				CreationTimestamp: created,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "slow-model-abc", UID: rsUID, Controller: new(true),
				}},
			},
			Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{container}},
			Status: corev1.PodStatus{
				Phase:  corev1.PodFailed,
				Reason: "Evicted",
			},
		}
		objs = append(objs, evicted)
	}
	if opts.withRWOPVC {
		objs = append(objs, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "model-cache", Namespace: "ml"},
			Spec: corev1.PersistentVolumeClaimSpec{
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				VolumeName:  "pv-cache",
			},
			Status: corev1.PersistentVolumeClaimStatus{
				Phase:       corev1.ClaimBound,
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			},
		})
	}
	return objs
}

func TestDeploymentStartupProbeDiagnosis_AvailabilityAndRolloutStuck(t *testing.T) {
	notStarted := false
	started := true

	t.Run("0/1 available before deadline explains startupProbe without blaming readinessProbe", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		objs := startupProbeFixture(now, startupProbeFixtureOpts{
			deadlineExceeded: false, started: &notStarted, withReadiness: true,
			elapsed: 6 * time.Minute, periodSeconds: 10, failureThreshold: 180,
		})
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "slow-model", "0/1 available")
		if !ok {
			t.Fatal("want 0/1 available detection")
		}
		if p.Severity != "critical" {
			t.Fatalf("severity = %q, want critical", p.Severity)
		}
		if !strings.Contains(p.Cause, "slow-model-abc-0") || !strings.Contains(p.Cause, `container "server"`) ||
			!strings.Contains(p.Cause, "elapsed of ~30m configured startup window") ||
			!strings.Contains(p.Cause, "does not run its readinessProbe") {
			t.Fatalf("unexpected cause: %q", p.Cause)
		}
		if !strings.Contains(p.Action, "Check pod logs") || strings.Contains(p.Action, "progressDeadlineSeconds") {
			t.Fatalf("unexpected action before deadline: %q", p.Action)
		}
		if len(p.RequiredReads) != 2 || p.Degraded == nil || !p.Degraded.KeepSubjectOnset || p.Degraded.Cause != "" {
			t.Fatalf("expected gated degraded fallback, got reads=%+v degraded=%+v", p.RequiredReads, p.Degraded)
		}
	})

	t.Run("durations over an hour and under two minutes preserve precision", func(t *testing.T) {
		cases := []struct {
			name       string
			elapsed    time.Duration
			window     time.Duration
			wantTiming string
		}{
			{"65m of 90m window", 65 * time.Minute, 90 * time.Minute, "65m elapsed of ~90m configured startup window"},
			{"65s of 110s window", 65 * time.Second, 110 * time.Second, "65s elapsed of ~110s configured startup window"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				cause, _, ok := formatStartupProbeDiagnosis(1, []startupProbeWait{{
					podName:           "slow-model-abc-0",
					containerName:     "server",
					hasReadinessProbe: true,
					elapsed:           tc.elapsed,
					hasElapsed:        true,
					window:            tc.window,
				}}, true)
				if !ok || !strings.Contains(cause, tc.wantTiming) {
					t.Fatalf("ok=%v cause=%q, want %q", ok, cause, tc.wantTiming)
				}
			})
		}
	})

	t.Run("availability row during surge rollout does not blame starting surge pod when old RS pod is unhealthy", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		created := metav1.NewTime(now.Add(-8 * time.Minute))
		two := int32(2)
		one := int32(1)
		depUID := types.UID("dep-surge-uid")
		oldRSUID := types.UID("rs-surge-old")
		newRSUID := types.UID("rs-surge-new")
		probe := &corev1.Probe{
			ProbeHandler:     corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"cat", "/tmp/ready"}}},
			PeriodSeconds:    10,
			FailureThreshold: 180,
		}
		objs := []runtime.Object{
			&appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{
					Name: "surge-model", Namespace: "ml", UID: depUID, Generation: 2, CreationTimestamp: created,
					Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
				},
				Spec: appsv1.DeploymentSpec{Replicas: &two},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration:  2,
					Replicas:            3,
					UpdatedReplicas:     1,
					AvailableReplicas:   1,
					UnavailableReplicas: 1,
					Conditions: []appsv1.DeploymentCondition{{
						Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, LastTransitionTime: created,
					}},
				},
			},
			&appsv1.ReplicaSet{
				ObjectMeta: metav1.ObjectMeta{
					Name: "surge-model-old", Namespace: "ml", UID: oldRSUID,
					Annotations:     map[string]string{"deployment.kubernetes.io/revision": "1"},
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "surge-model", UID: depUID, Controller: new(true)}},
				},
				Spec: appsv1.ReplicaSetSpec{Replicas: &two},
			},
			&appsv1.ReplicaSet{
				ObjectMeta: metav1.ObjectMeta{
					Name: "surge-model-new", Namespace: "ml", UID: newRSUID,
					Annotations:     map[string]string{"deployment.kubernetes.io/revision": "2"},
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "surge-model", UID: depUID, Controller: new(true)}},
				},
				Spec: appsv1.ReplicaSetSpec{Replicas: &one},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: "surge-model-old-unready", Namespace: "ml", UID: "pod-old-unready", CreationTimestamp: created,
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "surge-model-old", UID: oldRSUID, Controller: new(true)}},
				},
				Spec: corev1.PodSpec{NodeName: "n1", Containers: []corev1.Container{{Name: "server", ReadinessProbe: probe}}},
				Status: corev1.PodStatus{
					Phase:             corev1.PodRunning,
					ContainerStatuses: []corev1.ContainerStatus{{Name: "server", Ready: false, Started: &started, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: created}}}},
				},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name: "surge-model-new-starting", Namespace: "ml", UID: "pod-new-starting", CreationTimestamp: created,
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "surge-model-new", UID: newRSUID, Controller: new(true)}},
				},
				Spec: corev1.PodSpec{NodeName: "n2", Containers: []corev1.Container{{Name: "server", StartupProbe: probe, ReadinessProbe: probe}}},
				Status: corev1.PodStatus{
					Phase:             corev1.PodRunning,
					ContainerStatuses: []corev1.ContainerStatus{{Name: "server", Ready: false, Started: &notStarted, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-4 * time.Minute))}}}},
				},
			},
		}
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "surge-model", "1/2 available")
		if !ok {
			t.Fatal("want 1/2 available detection")
		}
		if p.Cause != "" {
			t.Fatalf("availability drop during active surge rollout must not blame starting surge pod, got cause=%q", p.Cause)
		}
	})

	t.Run("elapsed past configured startup window warns kubelet may be restarting container", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		objs := startupProbeFixture(now, startupProbeFixtureOpts{
			deadlineExceeded: true, started: &notStarted, withReadiness: true,
			elapsed: 31 * time.Minute, periodSeconds: 10, failureThreshold: 180,
		})
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "slow-model", "Rollout stuck")
		if !ok {
			t.Fatal("want Rollout stuck detection")
		}
		if !strings.Contains(p.Cause, "elapsed of ~30m configured startup window") {
			t.Fatalf("unexpected cause: %q", p.Cause)
		}
		if !strings.Contains(p.Action, "configured startup window has elapsed") ||
			!strings.Contains(p.Action, "startupProbe thresholds/timeouts first") ||
			!strings.Contains(p.Action, "progressDeadlineSeconds") {
			t.Fatalf("unexpected action past window: %q", p.Action)
		}
	})

	t.Run("ignores older ReplicaSet pods and historical evicted pods on current ReplicaSet", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		objs := startupProbeFixture(now, startupProbeFixtureOpts{
			deadlineExceeded: true, started: &notStarted, withReadiness: true,
			withOldRS: true, withEvictedPod: true,
			elapsed: 11 * time.Minute, periodSeconds: 10, failureThreshold: 180,
		})
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "slow-model", "Rollout stuck")
		if !ok {
			t.Fatal("want Rollout stuck detection")
		}
		if !strings.Contains(p.Cause, "Pod slow-model-abc-0 is running") {
			t.Fatalf("old RS or evicted pod must not suppress or pollute diagnosis: %q", p.Cause)
		}
	})

	t.Run("Rollout stuck suppresses RWO detail and preserves it in degraded form", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		objs := startupProbeFixture(now, startupProbeFixtureOpts{
			deadlineExceeded: true, started: &notStarted, withReadiness: true, withRWOPVC: true,
			elapsed: 11 * time.Minute, periodSeconds: 10, failureThreshold: 180,
		})
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "slow-model", "Rollout stuck")
		if !ok {
			t.Fatal("want Rollout stuck detection")
		}
		if strings.Contains(p.Message, "ReadWriteOnce") {
			t.Fatalf("authorized Rollout stuck message must suppress RWO surge detail when pod is running startupProbe: %q", p.Message)
		}
		if !strings.Contains(p.Cause, "elapsed of ~30m configured startup window") {
			t.Fatalf("unexpected cause: %q", p.Cause)
		}
		if !strings.Contains(p.Action, "progressDeadlineSeconds limits the time allowed without rollout progress") ||
			strings.Contains(p.Action, "readiness probe") {
			t.Fatalf("unexpected Rollout stuck action: %q", p.Action)
		}
		if p.Degraded == nil || !strings.Contains(p.Degraded.Message, "ReadWriteOnce") || !strings.Contains(p.Degraded.Action, "readiness probe") || !p.Degraded.KeepSubjectOnset {
			t.Fatalf("degraded form must restore original Rollout stuck message+RWO detail and action, got %+v", p.Degraded)
		}
	})

	t.Run("restarted container reports earlier restarts and keeps window/deadline guidance", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		objs := startupProbeFixture(now, startupProbeFixtureOpts{
			deadlineExceeded: true, started: &notStarted, restartCount: 2, withReadiness: false,
			elapsed: 31 * time.Minute, periodSeconds: 10, failureThreshold: 180,
		})
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "slow-model", "Rollout stuck")
		if !ok {
			t.Fatal("want Rollout stuck detection")
		}
		if !strings.Contains(p.Cause, "after 2 earlier restart(s)") || strings.Contains(p.Cause, "readinessProbe") {
			t.Fatalf("unexpected restarted cause (and must omit readinessProbe when absent): %q", p.Cause)
		}
		if !strings.Contains(p.Action, "Check previous container logs and pod events for why the container exited") ||
			!strings.Contains(p.Action, "configured startup window has elapsed on the current attempt") ||
			!strings.Contains(p.Action, "progressDeadlineSeconds") ||
			strings.Contains(p.Action, "earlier startup attempt") {
			t.Fatalf("unexpected restarted action: %q", p.Action)
		}
	})

	t.Run("started=nil fails closed instead of assuming startupProbe has not passed", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		objs := startupProbeFixture(now, startupProbeFixtureOpts{
			deadlineExceeded: true, started: nil, withReadiness: true,
			elapsed: 11 * time.Minute, periodSeconds: 10, failureThreshold: 180,
		})
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "slow-model", "Rollout stuck")
		if !ok {
			t.Fatal("want Rollout stuck detection")
		}
		if p.Cause != "" || len(p.RequiredReads) != 0 {
			t.Fatalf("started=nil must fail closed, got cause=%q reads=%+v", p.Cause, p.RequiredReads)
		}
	})

	t.Run("started=true keeps default Rollout stuck advice", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		objs := startupProbeFixture(now, startupProbeFixtureOpts{
			deadlineExceeded: true, started: &started, withReadiness: true,
			elapsed: 11 * time.Minute, periodSeconds: 10, failureThreshold: 180,
		})
		if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "slow-model", "Rollout stuck")
		if !ok {
			t.Fatal("want Rollout stuck detection")
		}
		if p.Cause != "" || !strings.Contains(p.Action, "readiness probe") || len(p.RequiredReads) != 0 {
			t.Fatalf("started=true should keep default advice, got cause=%q action=%q reads=%+v", p.Cause, p.Action, p.RequiredReads)
		}
	})

	t.Run("stale observedGeneration or paused deployment fails closed", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			paused   bool
			staleGen bool
		}{
			{"paused", true, false},
			{"stale generation", false, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				defer ResetTestState()
				now := time.Now()
				objs := startupProbeFixture(now, startupProbeFixtureOpts{
					deadlineExceeded: true, started: &notStarted, withReadiness: true,
					elapsed: 11 * time.Minute, periodSeconds: 10, failureThreshold: 180,
					paused: tc.paused, staleGen: tc.staleGen,
				})
				if err := InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
					t.Fatal(err)
				}
				p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "slow-model", "Rollout stuck")
				if !ok {
					t.Fatal("want Rollout stuck detection")
				}
				if p.Cause != "" {
					t.Fatalf("%s should fail closed, got cause=%q", tc.name, p.Cause)
				}
			})
		}
	})
}

func TestDeploymentStartupProbeDiagnosis_MultiPodMixedContainersAndGuards(t *testing.T) {
	notStarted := false
	started := true
	replicas := int32(2)
	depUID := types.UID("dep-multi-uid")
	rsUID := types.UID("rs-multi-uid")

	makeBase := func(now time.Time, pods ...*corev1.Pod) []runtime.Object {
		created := metav1.NewTime(now.Add(-12 * time.Minute))
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name: "svc", Namespace: "ml", UID: depUID, Generation: 1, CreationTimestamp: created,
				Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
			},
			Spec: appsv1.DeploymentSpec{Replicas: &replicas},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration: 1, Replicas: 2, UpdatedReplicas: 2, UnavailableReplicas: 2,
				Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentAvailable, Status: corev1.ConditionFalse, LastTransitionTime: created}},
			},
		}
		rs := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name: "svc-rs", Namespace: "ml", UID: rsUID,
				Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1", Kind: "Deployment", Name: "svc", UID: depUID, Controller: new(true),
				}},
			},
		}
		objs := []runtime.Object{dep, rs}
		for _, p := range pods {
			objs = append(objs, p)
		}
		return objs
	}

	t.Run("different containers starting across pods uses generic summary", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		specs := []corev1.Container{
			{Name: "model", StartupProbe: &corev1.Probe{PeriodSeconds: 10, FailureThreshold: 120}, ReadinessProbe: &corev1.Probe{}},
			{Name: "proxy", StartupProbe: &corev1.Probe{PeriodSeconds: 5, FailureThreshold: 60}, ReadinessProbe: &corev1.Probe{}},
		}
		podA := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "svc-rs-a", Namespace: "ml", OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "svc-rs", UID: rsUID, Controller: new(true)}}},
			Spec:       corev1.PodSpec{NodeName: "n1", Containers: specs},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "model", Ready: false, Started: &notStarted, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-5 * time.Minute))}}},
					{Name: "proxy", Ready: true, Started: &started, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-5 * time.Minute))}}},
				},
			},
		}
		podB := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "svc-rs-b", Namespace: "ml", OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "svc-rs", UID: rsUID, Controller: new(true)}}},
			Spec:       corev1.PodSpec{NodeName: "n2", Containers: specs},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "model", Ready: true, Started: &started, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-5 * time.Minute))}}},
					{Name: "proxy", Ready: false, Started: &notStarted, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-5 * time.Minute))}}},
				},
			},
		}
		if err := InitTestResourceCache(fake.NewClientset(makeBase(now, podA, podB)...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "svc", "0/2 available")
		if !ok {
			t.Fatal("want 0/2 available")
		}
		if !strings.Contains(p.Cause, "2 pods are running containers still waiting for their startupProbes to pass") ||
			strings.Contains(p.Cause, `"model"`) || strings.Contains(p.Cause, `"proxy"`) {
			t.Fatalf("mixed containers must not fabricate a single container name: %q", p.Cause)
		}
	})

	t.Run("sibling pod in CrashLoopBackOff fails closed", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		spec := []corev1.Container{{Name: "model", StartupProbe: &corev1.Probe{PeriodSeconds: 10, FailureThreshold: 120}}}
		starting := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "svc-rs-a", Namespace: "ml", OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "svc-rs", UID: rsUID, Controller: new(true)}}},
			Spec:       corev1.PodSpec{NodeName: "n1", Containers: spec},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "model", Ready: false, Started: &notStarted, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-5 * time.Minute))}}},
				},
			},
		}
		crashing := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "svc-rs-b", Namespace: "ml", OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "svc-rs", UID: rsUID, Controller: new(true)}}},
			Spec:       corev1.PodSpec{NodeName: "n2", Containers: spec},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "model", Ready: false, RestartCount: 3, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}},
				},
			},
		}
		if err := InitTestResourceCache(fake.NewClientset(makeBase(now, starting, crashing)...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "svc", "0/2 available")
		if !ok {
			t.Fatal("want 0/2 available")
		}
		if p.Cause != "" {
			t.Fatalf("mixed crashing sibling must fail closed, got cause=%q", p.Cause)
		}
	})

	t.Run("missing container status fails closed", func(t *testing.T) {
		defer ResetTestState()
		now := time.Now()
		specs := []corev1.Container{
			{Name: "model", StartupProbe: &corev1.Probe{PeriodSeconds: 10, FailureThreshold: 120}},
			{Name: "sidecar"},
		}
		incomplete := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "svc-rs-a", Namespace: "ml", OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "svc-rs", UID: rsUID, Controller: new(true)}}},
			Spec:       corev1.PodSpec{NodeName: "n1", Containers: specs},
			Status: corev1.PodStatus{
				Phase: corev1.PodRunning,
				ContainerStatuses: []corev1.ContainerStatus{
					{Name: "model", Ready: false, Started: &notStarted, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-5 * time.Minute))}}},
				},
			},
		}
		if err := InitTestResourceCache(fake.NewClientset(makeBase(now, incomplete)...)); err != nil {
			t.Fatal(err)
		}
		p, ok := lookupProblem(DetectProblems(GetResourceCache(), "ml"), "Deployment", "svc", "0/2 available")
		if !ok {
			t.Fatal("want 0/2 available")
		}
		if p.Cause != "" {
			t.Fatalf("incomplete container statuses must fail closed, got cause=%q", p.Cause)
		}
	})
}
