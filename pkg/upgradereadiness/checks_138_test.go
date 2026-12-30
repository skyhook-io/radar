package upgradereadiness

import (
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func scan138(t *testing.T, input *Input) *ScanResults {
	t.Helper()
	result, err := Scan(input, "1.37", "1.38")
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func completeInput137() *Input {
	input := completeInput()
	input.Nodes = []*corev1.Node{readyNode("node-a", "v1.37.2")}
	input.Pods = []*corev1.Pod{{
		ObjectMeta: metav1.ObjectMeta{Name: "control-plane-node-a", Namespace: "kube-system", Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "mirror"}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: "kube-apiserver"},
			{Name: "kube-controller-manager"},
			{Name: "kube-scheduler"},
		}},
	}}
	return input
}

func TestRemovedFeatureGatesCatalogCounts138(t *testing.T) {
	if got := len(removedFeatureGates138); got != 30 {
		t.Fatalf("removedFeatureGates138 count = %d, want 30", got)
	}
	if got := len(lockedFeatureGates138); got != 17 {
		t.Fatalf("lockedFeatureGates138 count = %d, want 17 (16 server + WatchListClient)", got)
	}
	for name := range removedFeatureGates138 {
		if _, dup := lockedFeatureGates138[name]; dup {
			t.Fatalf("gate %q present in both removed and locked 1.38 maps", name)
		}
	}
}

func TestRemovedAndLockedFeatureGates138(t *testing.T) {
	for _, tc := range []struct {
		name           string
		configure      func(*Input)
		wantStatus     CheckStatus
		wantPath       string
		wantImpact     string
		wantRemed      string
		wantNotInRemed string
		wantRef        string
	}{
		{
			name: "kubelet removed gate",
			configure: func(input *Input) {
				input.NodeRuntimeEvidence[0].FeatureGates["InPlacePodVerticalScaling"] = true
			},
			wantStatus: CheckBlocked,
			wantPath:   "kubeletconfig.featureGates.InPlacePodVerticalScaling",
			wantImpact: "Kubelet 1.38 no longer recognizes",
			wantRef:    "release-1.38/test/compatibility_lifecycle/reference/versioned_feature_list.yaml",
		},
		{
			name: "kubelet locked gate false",
			configure: func(input *Input) {
				input.NodeRuntimeEvidence[0].FeatureGates["PodLevelResources"] = false
			},
			wantStatus: CheckBlocked,
			wantPath:   "kubeletconfig.featureGates.PodLevelResources",
			wantImpact: "Kubernetes 1.38 locks this kubelet feature gate to true",
			wantRef:    "release-1.38/test/compatibility_lifecycle/reference/versioned_feature_list.yaml",
		},
		{
			name: "kubelet locked gate true is clean",
			configure: func(input *Input) {
				input.NodeRuntimeEvidence[0].FeatureGates["PodLevelResources"] = true
				input.NodeRuntimeEvidence[0].FeatureGates["WatchListClient"] = true
			},
			wantStatus: CheckPassed,
		},
		{
			name: "controller-manager SeparateTaintEvictionController tailored guidance",
			configure: func(input *Input) {
				input.Pods[0].Spec.Containers[1].Args = []string{"--feature-gates=SeparateTaintEvictionController=true"}
			},
			wantStatus: CheckBlocked,
			wantPath:   "spec.containers[1].args[--feature-gates].SeparateTaintEvictionController",
			wantImpact: "always runs taint-eviction-controller separately",
			wantRemed:  "--controllers='*,-taint-eviction-controller'",
			wantRef:    "release-1.38/test/compatibility_lifecycle/reference/versioned_feature_list.yaml",
		},
		{
			name: "apiserver SeparateTaintEvictionController omits controller-manager flag advice",
			configure: func(input *Input) {
				input.Pods[0].Spec.Containers[0].Args = []string{"--feature-gates=SeparateTaintEvictionController=true"}
			},
			wantStatus:     CheckBlocked,
			wantPath:       "spec.containers[0].args[--feature-gates].SeparateTaintEvictionController",
			wantNotInRemed: "--controllers",
		},
		{
			name: "apiserver kube-prefixed WatchListClient=false locked gate",
			configure: func(input *Input) {
				input.Pods[0].Spec.Containers[0].Args = []string{"--feature-gates=kube:WatchListClient=false"}
			},
			wantStatus: CheckBlocked,
			wantPath:   "spec.containers[0].args[--feature-gates].kube:WatchListClient",
			wantImpact: "Kubernetes 1.38 locks this kube-apiserver feature gate to true",
			wantRef:    "client-go/features/known_features.go",
		},
		{
			name: "non-kube component prefix stays distinct",
			configure: func(input *Input) {
				input.Pods[0].Spec.Containers[0].Args = []string{"--feature-gates=custom:WatchListClient=false"}
			},
			wantStatus: CheckPassed,
		},
		{
			name: "1.37-only gate ignored on 1.37 to 1.38 path",
			configure: func(input *Input) {
				input.NodeRuntimeEvidence[0].FeatureGates["SidecarContainers"] = true
			},
			wantStatus: CheckPassed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := completeInput137()
			tc.configure(input)
			check := checkByID(t, scan138(t, input), "removed-feature-gates")
			if check.Status != tc.wantStatus {
				t.Fatalf("check = %+v, want status %s", check, tc.wantStatus)
			}
			if check.AppliesFrom != "1.38" {
				t.Fatalf("AppliesFrom = %q, want 1.38", check.AppliesFrom)
			}
			if tc.wantPath != "" && (len(check.Findings) != 1 || check.Findings[0].Evidence.Path != tc.wantPath) {
				t.Fatalf("findings = %+v, want path %q", check.Findings, tc.wantPath)
			}
			if tc.wantImpact != "" && (len(check.Findings) != 1 || !strings.Contains(check.Findings[0].Impact, tc.wantImpact)) {
				t.Fatalf("findings = %+v, want impact containing %q", check.Findings, tc.wantImpact)
			}
			if tc.wantRemed != "" && (len(check.Findings) != 1 || !strings.Contains(check.Findings[0].Remediation, tc.wantRemed)) {
				t.Fatalf("findings = %+v, want remediation containing %q", check.Findings, tc.wantRemed)
			}
			if tc.wantNotInRemed != "" && (len(check.Findings) != 1 || strings.Contains(check.Findings[0].Remediation, tc.wantNotInRemed)) {
				t.Fatalf("findings = %+v, did not want remediation containing %q", check.Findings, tc.wantNotInRemed)
			}
			if tc.wantRef != "" {
				requireFindingReference(t, check.Findings, tc.wantRef)
			}
		})
	}
}

func TestRemovedFeatureGatesMultiMinor136To138(t *testing.T) {
	input := completeInput137()
	input.Nodes = []*corev1.Node{readyNode("node-a", "v1.36.4")}
	input.NodeRuntimeEvidence[0].FeatureGates["SidecarContainers"] = true
	input.NodeRuntimeEvidence[0].FeatureGates["NodeSwap"] = true

	result, err := Scan(input, "1.36", "1.38")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	var check Check
	for _, c := range result.Checks {
		if c.ID == "removed-feature-gates" {
			count++
			check = c
		}
	}
	if count != 1 {
		t.Fatalf("removed-feature-gates check count = %d, want 1 (no duplicate IDs)", count)
	}
	if check.Status != CheckBlocked || len(check.Findings) != 2 {
		t.Fatalf("multi-minor check = %+v, want 2 findings", check)
	}
	applies := map[string]string{}
	for _, f := range check.Findings {
		applies[f.Title] = f.AppliesFrom
	}
	if applies["SidecarContainers is removed"] != "1.37" || applies["NodeSwap is removed"] != "1.38" {
		t.Fatalf("finding AppliesFrom = %+v, want 1.37 and 1.38", applies)
	}
}

func TestKubeProxyFeatureGates138(t *testing.T) {
	kubeProxyConfigDS := func(args []string, mountConfig bool) *appsv1.DaemonSet {
		c := corev1.Container{Name: "kube-proxy", Args: args}
		var volumes []corev1.Volume
		if mountConfig {
			c.VolumeMounts = []corev1.VolumeMount{{Name: "config", MountPath: "/var/lib/kube-proxy"}}
			volumes = []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "kube-proxy"}}}}}
		}
		return &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-proxy", Namespace: "kube-system"},
			Spec:       appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{c}, Volumes: volumes}}},
		}
	}

	t.Run("configMap featureGates overrides CLI flag", func(t *testing.T) {
		input := completeInput137()
		input.DaemonSets = []*appsv1.DaemonSet{kubeProxyConfigDS([]string{"--config=/var/lib/kube-proxy/config.conf", "--feature-gates=WatchListClient=false"}, true)}
		input.ConfigMaps = []*corev1.ConfigMap{{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-proxy", Namespace: "kube-system"},
			Data:       map[string]string{"config.conf": "apiVersion: kubeproxy.config.k8s.io/v1alpha1\nkind: KubeProxyConfiguration\nfeatureGates:\n  NFTablesProxyMode: true\n"},
		}}
		check := checkByID(t, scan138(t, input), "removed-feature-gates")
		if check.Status != CheckBlocked || len(check.Findings) != 1 {
			t.Fatalf("kube-proxy configMap check = %+v, want 1 blocker from ConfigMap only", check)
		}
		f := check.Findings[0]
		if f.Title != "NFTablesProxyMode is removed" || f.Resource.Kind != "DaemonSet" || f.Evidence.Path != "ConfigMap/kube-system/kube-proxy.data.config.conf.featureGates.NFTablesProxyMode" {
			t.Fatalf("unexpected finding = %+v", f)
		}
	})

	t.Run("last --config wins and empty --config= falls back to CLI flags", func(t *testing.T) {
		input := completeInput137()
		input.DaemonSets = []*appsv1.DaemonSet{kubeProxyConfigDS([]string{"--config=/var/lib/kube-proxy/unused.conf", "--config=", "--feature-gates=WinDSR=true"}, true)}
		check := checkByID(t, scan138(t, input), "removed-feature-gates")
		if check.Status != CheckBlocked || len(check.Findings) != 1 || check.Findings[0].Title != "WinDSR is removed" {
			t.Fatalf("empty trailing --config= check = %+v, want CLI WinDSR blocker", check)
		}

		input2 := completeInput137()
		input2.DaemonSets = []*appsv1.DaemonSet{kubeProxyConfigDS([]string{"--config=/var/lib/kube-proxy/first.conf", "--config=/var/lib/kube-proxy/second.conf"}, true)}
		input2.ConfigMaps = []*corev1.ConfigMap{{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-proxy", Namespace: "kube-system"},
			Data: map[string]string{
				"first.conf":  "apiVersion: kubeproxy.config.k8s.io/v1alpha1\nkind: KubeProxyConfiguration\n",
				"second.conf": "apiVersion: kubeproxy.config.k8s.io/v1alpha1\nkind: KubeProxyConfiguration\nfeatureGates:\n  WinOverlay: true\n",
			},
		}}
		check2 := checkByID(t, scan138(t, input2), "removed-feature-gates")
		if check2.Status != CheckBlocked || len(check2.Findings) != 1 || check2.Findings[0].Title != "WinOverlay is removed" {
			t.Fatalf("last --config wins check = %+v, want WinOverlay blocker from second.conf", check2)
		}
	})

	t.Run("CLI featureGates without --config", func(t *testing.T) {
		input := completeInput137()
		input.DaemonSets = []*appsv1.DaemonSet{kubeProxyConfigDS([]string{"--feature-gates=WinDSR=true,WatchListClient=false"}, false)}
		check := checkByID(t, scan138(t, input), "removed-feature-gates")
		if check.Status != CheckBlocked || len(check.Findings) != 2 {
			t.Fatalf("kube-proxy CLI check = %+v, want 2 blockers", check)
		}
	})

	t.Run("managed cluster kube-proxy remediation distinguishes DaemonSet vs static Pod", func(t *testing.T) {
		input := completeInput137()
		input.Nodes[0].Labels = map[string]string{"eks.amazonaws.com/nodegroup": "workers"}
		input.DaemonSets = []*appsv1.DaemonSet{kubeProxyConfigDS([]string{"--feature-gates=NFTablesProxyMode=true"}, false)}
		check := checkByID(t, scan138(t, input), "removed-feature-gates")
		if check.Status != CheckBlocked || len(check.Findings) != 1 || !strings.Contains(check.Findings[0].Remediation, "reconciled DaemonSet") {
			t.Fatalf("managed DaemonSet kube-proxy = %+v, want reconciled DaemonSet remediation", check)
		}

		input2 := completeInput137()
		input2.Nodes[0].Labels = map[string]string{"cloud.google.com/gke-nodepool": "default-pool"}
		input2.Pods = append(input2.Pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-proxy-node-a", Namespace: "kube-system", Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "mirror"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "kube-proxy", Args: []string{"--feature-gates=NFTablesProxyMode=true"}}}},
		})
		check2 := checkByID(t, scan138(t, input2), "removed-feature-gates")
		if check2.Status != CheckBlocked || len(check2.Findings) != 1 || !strings.Contains(check2.Findings[0].Remediation, "provider-managed static Pod") || strings.Contains(check2.Findings[0].Remediation, "DaemonSet") {
			t.Fatalf("managed static Pod kube-proxy = %+v, want static Pod remediation", check2)
		}
	})

	t.Run("shell, env, PowerShell, and script wrappers yield honest unknown on self-managed DaemonSet", func(t *testing.T) {
		cases := []struct {
			name    string
			command []string
			args    []string
		}{
			{name: "sh -c", command: []string{"/bin/sh", "-c", "exec kube-proxy --feature-gates=NFTablesProxyMode=true"}},
			{name: "env bash", command: []string{"/usr/bin/env", "FOO=1", "bash", "-c", "kube-proxy"}},
			{name: "env -S bash", command: []string{"/usr/bin/env", "-S", "bash -c kube-proxy"}},
			{name: "env -u value before bash", command: []string{"/usr/bin/env", "-u", "BASH_ENV", "bash", "-c", "kube-proxy"}},
			{name: "env bare --default-signal before bash", command: []string{"/usr/bin/env", "--default-signal", "bash", "-c", "kube-proxy"}},
			{name: "env --default-signal=PIPE before bash", command: []string{"/usr/bin/env", "--default-signal=PIPE", "bash", "-c", "kube-proxy"}},
			{name: "windows cmd.exe", command: []string{`C:\Windows\System32\cmd.exe`, "/c", "kube-proxy.exe"}},
			{name: "sig-windows-tools start.ps1", args: []string{"start.ps1"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				input := completeInput137()
				input.DaemonSets = []*appsv1.DaemonSet{{
					ObjectMeta: metav1.ObjectMeta{Name: "kube-proxy", Namespace: "kube-system"},
					Spec: appsv1.DaemonSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "kube-proxy", Command: tc.command, Args: tc.args}},
					}}},
				}}
				check := checkByID(t, scan138(t, input), "removed-feature-gates")
				if check.Status != CheckUnknown || !strings.Contains(check.Caveat, "shell or script wrapper") {
					t.Fatalf("%s = %+v, want unknown with wrapper caveat", tc.name, check)
				}
			})
		}
	})

	t.Run("managed GKE static mirror Pod shell wrapper records EvidenceNote without failing coverage", func(t *testing.T) {
		input := completeInput137()
		input.Nodes[0].Labels = map[string]string{"cloud.google.com/gke-nodepool": "default-pool"}
		input.Pods = []*corev1.Pod{{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-proxy-node-a", Namespace: "kube-system", Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "mirror"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "kube-proxy", Command: []string{"/bin/sh", "-c", "exec kube-proxy --master=https://10.0.0.1"}}}},
		}}
		check := checkByID(t, scan138(t, input), "removed-feature-gates")
		if check.Status != CheckPassed || check.Caveat != "" || !strings.Contains(check.EvidenceNote, "shell or script wrapper") {
			t.Fatalf("managed mirror Pod wrapper = %+v, want passed with EvidenceNote and empty Caveat", check)
		}
		// 1.36->1.37 scan stays unaffected as well.
		check137 := checkByID(t, scan137(t, input), "removed-feature-gates")
		if check137.Status != CheckPassed || check137.Caveat != "" {
			t.Fatalf("1.37 scan with GKE mirror Pod = %+v, want passed with no caveat", check137)
		}
	})

	t.Run("mirror Pod inspected even when DaemonSet exists or DaemonSets unavailable", func(t *testing.T) {
		// Mixed cluster: clean DaemonSet + mirror Pod carrying WinDSR=true.
		input := completeInput137()
		input.DaemonSets = []*appsv1.DaemonSet{kubeProxyConfigDS([]string{"--proxy-mode=nftables"}, false)}
		input.Pods = append(input.Pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-proxy-win-a", Namespace: "kube-system", Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "mirror"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "kube-proxy", Args: []string{"--feature-gates=WinDSR=true"}}}},
		})
		check := checkByID(t, scan138(t, input), "removed-feature-gates")
		if check.Status != CheckBlocked || len(check.Findings) != 1 || check.Findings[0].Resource.Kind != "Pod" {
			t.Fatalf("mixed cluster mirror Pod = %+v, want Pod blocker", check)
		}

		// Restricted DaemonSets (nil) still surfaces readable mirror Pod blocker + DaemonSet caveat.
		input2 := completeInput137()
		input2.DaemonSets = nil
		input2.Pods = append(input2.Pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "kube-proxy-node-a", Namespace: "kube-system", Annotations: map[string]string{corev1.MirrorPodAnnotationKey: "mirror"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "kube-proxy", Args: []string{"--feature-gates=WinOverlay=true"}}}},
		})
		check2 := checkByID(t, scan138(t, input2), "removed-feature-gates")
		if check2.Status != CheckBlocked || len(check2.Findings) != 1 || !strings.Contains(check2.Caveat, "DaemonSets were unavailable") {
			t.Fatalf("DaemonSets nil with mirror Pod blocker = %+v, want blocker with DaemonSets caveat", check2)
		}
	})

	t.Run("unreadable kube-proxy configMap yields unknown", func(t *testing.T) {
		input := completeInput137()
		input.DaemonSets = []*appsv1.DaemonSet{kubeProxyConfigDS([]string{"--config=/var/lib/kube-proxy/config.conf"}, true)}
		check := checkByID(t, scan138(t, input), "removed-feature-gates")
		if check.Status != CheckUnknown || !strings.Contains(check.Caveat, "kube-proxy") {
			t.Fatalf("missing configMap kube-proxy = %+v, want unknown with caveat", check)
		}
	})
}

func TestPodLevelInitContainerLimits138(t *testing.T) {
	t.Run("flags controller init container and native sidecar as blocker", func(t *testing.T) {
		always := corev1.ContainerRestartPolicyAlways
		input := completeInput137()
		input.Deployments = []*appsv1.Deployment{{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "default"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Resources: &corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:    resource.MustParse("500m"),
						corev1.ResourceMemory: resource.MustParse("512Mi"),
					},
				},
				InitContainers: []corev1.Container{
					{
						Name: "migrate",
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:              resource.MustParse("1"),
								corev1.ResourceMemory:           resource.MustParse("512Mi"),
								corev1.ResourceEphemeralStorage: resource.MustParse("2Gi"),
							},
						},
					},
					{
						Name:          "mesh-proxy",
						RestartPolicy: &always,
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceMemory: resource.MustParse("1Gi"),
							},
						},
					},
				},
				Containers: []corev1.Container{{Name: "app"}},
			}}},
		}}
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckBlocked || len(check.Findings) != 2 {
			t.Fatalf("check = %+v, want blocked with 2 findings", check)
		}
		if check.Findings[0].Evidence.Path != "spec.template.spec.initContainers[0].resources.limits.cpu" {
			t.Fatalf("finding[0] path = %q", check.Findings[0].Evidence.Path)
		}
		if check.Findings[1].Evidence.Path != "spec.template.spec.initContainers[1].resources.limits.memory" {
			t.Fatalf("finding[1] path = %q", check.Findings[1].Evidence.Path)
		}
		if !strings.Contains(check.Findings[0].Evidence.Detail, "limit=1 podLimit=500m") {
			t.Fatalf("finding[0] detail = %q", check.Findings[0].Evidence.Detail)
		}
		if !strings.Contains(check.Findings[0].Impact, "Existing Pods can keep running") {
			t.Fatalf("finding[0] impact = %q", check.Findings[0].Impact)
		}
		if !strings.Contains(check.Findings[0].Remediation, "PodLevelResourcesFixInitContainerLimits=false") {
			t.Fatalf("self-managed remediation should mention opt-out: %q", check.Findings[0].Remediation)
		}
	})

	t.Run("flags bare Pod as warning with accurate bare-Pod copy", func(t *testing.T) {
		input := completeInput137()
		input.Pods = append(input.Pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "standalone", Namespace: "default"},
			Spec: corev1.PodSpec{
				Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}},
				InitContainers: []corev1.Container{{
					Name:      "init",
					Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
				}},
				Containers: []corev1.Container{{Name: "app"}},
			},
		})
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckWarning || len(check.Findings) != 1 {
			t.Fatalf("bare Pod check = %+v, want warning with 1 finding", check)
		}
		if !strings.Contains(check.Findings[0].Impact, "recreating a Pod") {
			t.Fatalf("bare Pod impact = %q", check.Findings[0].Impact)
		}
	})

	t.Run("flags custom-controller and unreadable-owner Pods as grouped blockers", func(t *testing.T) {
		controller := true
		spec := corev1.PodSpec{
			Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}},
			InitContainers: []corev1.Container{{
				Name:      "bootstrap",
				Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
			}},
			Containers: []corev1.Container{{Name: "postgres"}},
		}
		// Custom operator controller (e.g. CloudNativePG Cluster) not in the 7 built-in kinds.
		input := completeInput137()
		for _, name := range []string{"pg-1", "pg-2"} {
			input.Pods = append(input.Pods, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:            name,
					Namespace:       "db",
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: "pg", Controller: &controller}},
				},
				Spec: spec,
			})
		}
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckBlocked || len(check.Findings) != 1 {
			t.Fatalf("custom-controller Pods = %+v, want 1 grouped blocker", check)
		}
		if !strings.Contains(check.Findings[0].Evidence.Detail, "observed on 2 Pods") || !strings.Contains(check.Findings[0].Remediation, "owning controller") {
			t.Fatalf("custom-controller finding = %+v", check.Findings[0])
		}

		// Built-in ReplicaSets unreadable (nil): Pods owned by a ReplicaSet still block and group.
		input2 := completeInput137()
		input2.ReplicaSets = nil
		for _, name := range []string{"app-rs-1", "app-rs-2"} {
			input2.Pods = append(input2.Pods, &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:            name,
					Namespace:       "default",
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "app-rs", Controller: &controller}},
				},
				Spec: spec,
			})
		}
		check2 := checkByID(t, scan138(t, input2), "pod-level-init-container-limits")
		if check2.Status != CheckBlocked || len(check2.Findings) != 1 || !strings.Contains(check2.Findings[0].Evidence.Detail, "observed on 2 Pods") {
			t.Fatalf("unreadable-owner Pods = %+v, want 1 grouped blocker", check2)
		}
	})

	t.Run("catches webhook-injected init container on clean Deployment and groups replicas", func(t *testing.T) {
		controller := true
		always := corev1.ContainerRestartPolicyAlways
		input := completeInput137()
		input.Deployments = []*appsv1.Deployment{{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Resources:  &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")}},
				Containers: []corev1.Container{{Name: "app"}},
			}}},
		}}
		input.ReplicaSets = []*appsv1.ReplicaSet{{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "web-rs",
				Namespace:       "default",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", Controller: &controller}},
			},
			Spec: appsv1.ReplicaSetSpec{Template: input.Deployments[0].Spec.Template},
		}}
		injectedPod := func(name string) *corev1.Pod {
			return &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:            name,
					Namespace:       "default",
					OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-rs", Controller: &controller}},
				},
				Spec: corev1.PodSpec{
					Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")}},
					InitContainers: []corev1.Container{{
						Name:          "istio-proxy",
						RestartPolicy: &always,
						Resources:     corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}},
					}},
					Containers: []corev1.Container{{Name: "app"}},
				},
			}
		}
		input.Pods = append(input.Pods, injectedPod("web-rs-aaa"), injectedPod("web-rs-bbb"))
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckWarning || len(check.Findings) != 1 {
			t.Fatalf("clean-template running Pod check = %+v, want 1 grouped warning", check)
		}
		if check.Findings[0].Level != LevelWarning {
			t.Fatalf("clean-template running Pod level = %q, want warning", check.Findings[0].Level)
		}
		if check.Findings[0].Resource.Name != "web-rs-aaa" || !strings.Contains(check.Findings[0].Evidence.Detail, "observed on 2 Pods") {
			t.Fatalf("grouped clean-template finding = %+v", check.Findings[0])
		}
		if strings.Contains(strings.ToLower(check.Findings[0].Title), "injected") {
			t.Fatalf("title should not claim webhook injection when template is clean: %q", check.Findings[0].Title)
		}
	})

	t.Run("warns rather than blocks on OnDelete StatefulSet whose template is already fixed", func(t *testing.T) {
		controller := true
		input := completeInput137()
		input.StatefulSets = []*appsv1.StatefulSet{{
			ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod"},
			Spec: appsv1.StatefulSetSpec{
				UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType},
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					Resources:      &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}},
					InitContainers: []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}}}},
					Containers:     []corev1.Container{{Name: "db"}},
				}},
			},
		}}
		input.Pods = append(input.Pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "db-0",
				Namespace:       "prod",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "db", Controller: &controller}},
			},
			Spec: corev1.PodSpec{
				Resources:      &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")}},
				InitContainers: []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")}}}},
				Containers:     []corev1.Container{{Name: "db"}},
			},
			Status: corev1.PodStatus{Phase: corev1.PodRunning},
		})
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckWarning || len(check.Findings) != 1 || check.Findings[0].Level != LevelWarning {
			t.Fatalf("OnDelete fixed-template check = %+v, want warning", check)
		}
	})

	t.Run("skips finished Jobs and Pods", func(t *testing.T) {
		conflictSpec := corev1.PodSpec{
			Resources:      &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}},
			InitContainers: []corev1.Container{{Name: "init", Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}}}},
			Containers:     []corev1.Container{{Name: "app"}},
		}
		input := completeInput137()
		input.Jobs = append(input.Jobs,
			&batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{Name: "done-job", Namespace: "batch"},
				Spec:       batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: conflictSpec}},
				Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}},
			},
			&batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{Name: "failed-job", Namespace: "batch"},
				Spec:       batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: conflictSpec}},
				Status:     batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: batchv1.JobFailed, Status: corev1.ConditionTrue}}},
			},
		)
		input.Pods = append(input.Pods,
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "done-pod", Namespace: "batch"},
				Spec:       conflictSpec,
				Status:     corev1.PodStatus{Phase: corev1.PodSucceeded},
			},
			&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "failed-pod", Namespace: "batch"},
				Spec:       conflictSpec,
				Status:     corev1.PodStatus{Phase: corev1.PodFailed},
			},
		)
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckPassed || len(check.Findings) != 0 {
			t.Fatalf("finished Jobs/Pods check = %+v, want passed with 0 findings", check)
		}
	})

	t.Run("excludes historical scaled-to-zero Deployment ReplicaSets from inspected count", func(t *testing.T) {
		zero := int32(0)
		controller := true
		input := completeInput137()
		input.Pods = nil
		input.Pods = []*corev1.Pod{}
		input.Deployments = []*appsv1.Deployment{{
			ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "default"},
			Spec:       appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}}}},
		}}
		input.ReplicaSets = []*appsv1.ReplicaSet{{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "api-old",
				Namespace:       "default",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "api", Controller: &controller}},
			},
			Spec: appsv1.ReplicaSetSpec{
				Replicas: &zero,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "old:1"}}}},
			},
		}}
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Inspected != 1 {
			t.Fatalf("Inspected = %d, want 1 (Deployment only, historical ReplicaSet excluded)", check.Inspected)
		}
	})

	t.Run("deduplicates controller-owned Pod and handles CronJob", func(t *testing.T) {
		controller := true
		spec := corev1.PodSpec{
			Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}},
			InitContainers: []corev1.Container{{
				Name:      "init",
				Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
			}},
			Containers: []corev1.Container{{Name: "app"}},
		}
		input := completeInput137()
		input.Pods = append(input.Pods, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "worker-abc",
				Namespace:       "batch",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: "worker", Controller: &controller}},
			},
			Spec: spec,
		})
		input.Jobs = []*batchv1.Job{{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "worker",
				Namespace:       "batch",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly", Controller: &controller}},
			},
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: spec}},
		}}
		input.CronJobs = []*batchv1.CronJob{{
			ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "batch"},
			Spec:       batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: spec}}}},
		}}
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckBlocked || len(check.Findings) != 1 {
			t.Fatalf("deduplicated CronJob check = %+v, want 1 blocker", check)
		}
		if check.Findings[0].Resource.Kind != "CronJob" || check.Findings[0].Evidence.Path != "spec.jobTemplate.spec.template.spec.initContainers[0].resources.limits.cpu" {
			t.Fatalf("unexpected CronJob finding = %+v", check.Findings[0])
		}
	})

	t.Run("passes when init limits are within pod limits or pod limits unset", func(t *testing.T) {
		input := completeInput137()
		input.Deployments = []*appsv1.Deployment{{
			ObjectMeta: metav1.ObjectMeta{Name: "ok", Namespace: "default"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Resources: &corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")},
				},
				InitContainers: []corev1.Container{{
					Name:      "init",
					Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
				}},
				Containers: []corev1.Container{{Name: "app"}},
			}}},
		}}
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckPassed || len(check.Findings) != 0 {
			t.Fatalf("clean check = %+v, want passed", check)
		}
	})

	t.Run("cache-scoped workload kinds turn clean scan into unknown", func(t *testing.T) {
		input := completeInput137()
		input.CacheScopedKinds = map[string][]string{"deployments": {"team-a"}}
		check := checkByID(t, scan138(t, input), "pod-level-init-container-limits")
		if check.Status != CheckUnknown || !strings.Contains(check.Caveat, "deployments (team-a)") {
			t.Fatalf("cache-scoped check = %+v, want unknown with caveat", check)
		}
	})
}

func TestRemovedFeatureGates138ManagedAndEKSNodeadm(t *testing.T) {
	t.Run("EKS AL2023 nodeadm DynamicResourceAllocation=true is suppressed with info note", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			labels map[string]string
		}{
			{"managed nodegroup", map[string]string{"eks.amazonaws.com/nodegroup": "system-pool"}},
			{"karpenter AL2023 without nodegroup label", map[string]string{"karpenter.sh/nodepool": "core"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				input := completeInput137()
				input.Pods = nil
				input.Nodes[0].Labels = tc.labels
				input.Nodes[0].Status.NodeInfo.KubeletVersion = "v1.37.1-eks-9adbfea"
				input.Nodes[0].Status.NodeInfo.OSImage = "Amazon Linux 2023.12.20261118"
				input.NodeRuntimeEvidence[0].FeatureGates["DynamicResourceAllocation"] = true

				check := checkByID(t, scan138(t, input), "removed-feature-gates")
				if len(check.Findings) != 0 {
					t.Fatalf("EKS AL2023 nodeadm DRA=true should produce no findings, got %+v", check.Findings)
				}
				if !strings.Contains(check.EvidenceNote, "nodeadm") || !strings.Contains(check.EvidenceNote, "DynamicResourceAllocation=true") {
					t.Fatalf("expected nodeadm EvidenceNote, got %q", check.EvidenceNote)
				}
			})
		}
	})

	t.Run("EKS AL2023 with DynamicResourceAllocation=false or other removed gate warns", func(t *testing.T) {
		input := completeInput137()
		input.Pods = nil
		input.Nodes[0].Labels = map[string]string{"eks.amazonaws.com/nodegroup": "system-pool"}
		input.Nodes[0].Status.NodeInfo.KubeletVersion = "v1.37.1-eks-9adbfea"
		input.Nodes[0].Status.NodeInfo.OSImage = "Amazon Linux 2023.12.20261118"
		input.NodeRuntimeEvidence[0].FeatureGates["DynamicResourceAllocation"] = false
		input.NodeRuntimeEvidence[0].FeatureGates["NodeSwap"] = true

		check := checkByID(t, scan138(t, input), "removed-feature-gates")
		if check.Status != CheckWarning || len(check.Findings) != 2 {
			t.Fatalf("managed EKS custom gates = %+v, want warning with 2 findings", check)
		}
		for _, f := range check.Findings {
			if f.Level != LevelWarning {
				t.Fatalf("finding %s level = %s, want warning", f.Title, f.Level)
			}
		}
	})

	t.Run("GKE node with removed gate warns while self-managed node blocks", func(t *testing.T) {
		gke := completeInput137()
		gke.Pods = nil
		gke.Nodes[0].Labels = map[string]string{"cloud.google.com/gke-nodepool": "default-pool"}
		gke.Nodes[0].Status.NodeInfo.KubeletVersion = "v1.37.1-gke.100"
		gke.NodeRuntimeEvidence[0].FeatureGates["DynamicResourceAllocation"] = true
		gkeCheck := checkByID(t, scan138(t, gke), "removed-feature-gates")
		if gkeCheck.Status != CheckWarning || len(gkeCheck.Findings) != 1 || gkeCheck.Findings[0].Level != LevelWarning {
			t.Fatalf("GKE check = %+v, want warning", gkeCheck)
		}

		self := completeInput137()
		self.NodeRuntimeEvidence[0].FeatureGates["DynamicResourceAllocation"] = true
		selfCheck := checkByID(t, scan138(t, self), "removed-feature-gates")
		if selfCheck.Status != CheckBlocked || len(selfCheck.Findings) != 1 || selfCheck.Findings[0].Level != LevelBlocker {
			t.Fatalf("self-managed check = %+v, want blocker", selfCheck)
		}
	})
}
