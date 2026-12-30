package upgradereadiness

import (
	"bytes"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/skyhook-io/radar/pkg/k8score"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8syaml "k8s.io/apimachinery/pkg/util/yaml"
)

var removedFeatureGates138 = map[string]bool{
	"AggregatedDiscoveryRemoveBetaType":           true,
	"AllowOverwriteTerminationGracePeriodSeconds": true,
	"CRDValidationRatcheting":                     true,
	"CustomResourceFieldSelectors":                true,
	"DisableAllocatorDualWrite":                   true,
	"DynamicResourceAllocation":                   true,
	"ExecProbeTimeout":                            true,
	"InPlacePodVerticalScaling":                   true,
	"JobManagedBy":                                true,
	"KubeletTracing":                              true,
	"MatchLabelKeysInPodAffinity":                 true,
	"MultiCIDRServiceAllocator":                   true,
	"NFTablesProxyMode":                           true,
	"NodeSwap":                                    true,
	"PodGroupPreemptionPolicy":                    true,
	"PodSchedulingReadiness":                      true,
	"PreferSameTrafficDistribution":               true,
	"RecoverVolumeExpansionFailure":               true,
	"RecursiveReadOnlyMounts":                     true,
	"RelaxedEnvironmentVariableValidation":        true,
	"SeparateTaintEvictionController":             true,
	"ServiceAccountTokenJTI":                      true,
	"ServiceAccountTokenNodeBinding":              true,
	"ServiceAccountTokenNodeBindingValidation":    true,
	"ServiceAccountTokenPodNodeInfo":              true,
	"SupplementalGroupsPolicy":                    true,
	"SystemdWatchdog":                             true,
	"WinDSR":                                      true,
	"WinOverlay":                                  true,
	"WindowsHostNetwork":                          true,
}

var lockedFeatureGates138 = map[string]bool{
	"AuthorizePodWebsocketUpgradeCreatePermission": true,
	"DRADeviceBindingConditions":                   true,
	"DRADeviceTaintRules":                          true,
	"DRADeviceTaints":                              true,
	"DRAPartitionableDevices":                      true,
	"ExtendWebSocketsToKubelet":                    true,
	"HPAGeneration":                                true,
	"InPlacePodLevelResourcesVerticalScaling":      true,
	"PodCertificateRequest":                        true,
	"PodLevelResources":                            true,
	"PodLevelResourcesFixDefaulting":               true,
	"PodLevelResourcesFixKubeletQOSClass":          true,
	"PortForwardWebsockets":                        true,
	"StrictIPCIDRValidation":                       true,
	"TranslateStreamCloseWebsocketRequests":        true,
	"WatchList":                                    true,
	"WatchListClient":                              true,
}

type featureGateRule struct {
	release      string
	defaultValue bool
	references   []Reference
}

// canonicalFeatureGateName strips the default Kubernetes component prefix
// ("kube:") accepted by component-base feature-gate parsing while keeping other
// component namespaces distinct.
func canonicalFeatureGateName(name string) string {
	name = strings.TrimSpace(name)
	return strings.TrimPrefix(name, "kube:")
}

func activeFeatureGateRules(crosses137, crosses138 bool) (map[string]featureGateRule, map[string]featureGateRule) {
	removed := map[string]featureGateRule{}
	locked := map[string]featureGateRule{}
	if crosses137 {
		for name := range removedFeatureGates137 {
			removed[name] = featureGateRule{
				release:    "1.37",
				references: append([]Reference(nil), removedFeatureGateReferences137[name]...),
			}
		}
		for name, defaultValue := range lockedFeatureGates137 {
			locked[name] = featureGateRule{
				release:      "1.37",
				defaultValue: defaultValue,
				references:   append([]Reference(nil), lockedFeatureGateReferences137[name]...),
			}
		}
	}
	if crosses138 {
		for name := range removedFeatureGates138 {
			if _, alreadyRemoved := removed[name]; alreadyRemoved {
				continue
			}
			removed[name] = featureGateRule{
				release:    "1.38",
				references: append([]Reference(nil), featureGateLifecycleReferences138...),
			}
		}
		for name, defaultValue := range lockedFeatureGates138 {
			if _, alreadyLocked := locked[name]; alreadyLocked {
				continue
			}
			refs := featureGateLifecycleReferences138
			if name == "WatchListClient" {
				refs = watchListClientGateReferences138
			}
			locked[name] = featureGateRule{
				release:      "1.38",
				defaultValue: defaultValue,
				references:   append([]Reference(nil), refs...),
			}
		}
	}
	return removed, locked
}

func lastCommandFlag(command, args []string, name string) (string, string, bool) {
	tokens := commandLineTokens(command, args)
	value := ""
	field := ""
	found := false
	for i := 0; i < len(tokens); i++ {
		if strings.HasPrefix(tokens[i].value, name+"=") {
			value = strings.TrimPrefix(tokens[i].value, name+"=")
			field = tokens[i].field
			found = true
			continue
		}
		if tokens[i].value == name && i+1 < len(tokens) && !strings.HasPrefix(tokens[i+1].value, "--") {
			i++
			value = tokens[i].value
			field = tokens[i-1].field
			found = true
		}
	}
	return value, field, found
}

func executableBaseName(bin string) string {
	// Handle both Unix and Windows path separators.
	bin = strings.ReplaceAll(strings.TrimSpace(bin), "\\", "/")
	return strings.ToLower(path.Base(bin))
}

func isShellBinary(bin string) bool {
	switch executableBaseName(bin) {
	case "sh", "bash", "dash", "ash", "zsh", "cmd", "cmd.exe", "powershell", "powershell.exe", "pwsh", "pwsh.exe":
		return true
	default:
		return false
	}
}

func isScriptArgument(arg string) bool {
	lower := strings.ToLower(strings.TrimSpace(arg))
	for _, ext := range []string{".ps1", ".sh", ".bat", ".cmd"} {
		if strings.HasSuffix(lower, ext) {
			return true
		}
	}
	return false
}

// isUninspectableKubeProxyInvocation reports whether a kube-proxy container
// invokes kube-proxy indirectly through a shell, /usr/bin/env wrapper, or
// script entrypoint (such as sig-windows-tools start.ps1) so direct argv flags
// cannot reliably determine its feature gates.
func isUninspectableKubeProxyInvocation(command, args []string) bool {
	if len(command) > 0 {
		if isShellBinary(command[0]) {
			return true
		}
		if executableBaseName(command[0]) == "env" {
			// Skip env flags (including those taking a value argument) and KEY=VAL
			// assignments to find the wrapped executable.
			rest := append(append([]string(nil), command[1:]...), args...)
			splitNext := false
			skipValue := false
			for i := 0; i < len(rest); i++ {
				tok := rest[i]
				if skipValue {
					skipValue = false
					continue
				}
				if splitNext {
					if fields := strings.Fields(tok); len(fields) > 0 {
						return isShellBinary(fields[0]) || isScriptArgument(fields[0])
					}
					return false
				}
				if tok == "--" {
					if i+1 < len(rest) {
						return isShellBinary(rest[i+1]) || isScriptArgument(rest[i+1])
					}
					return false
				}
				if tok == "-S" || tok == "--split-string" {
					splitNext = true
					continue
				}
				if strings.HasPrefix(tok, "--split-string=") {
					if fields := strings.Fields(strings.TrimPrefix(tok, "--split-string=")); len(fields) > 0 {
						return isShellBinary(fields[0]) || isScriptArgument(fields[0])
					}
					return false
				}
				switch tok {
				case "-u", "--unset", "-C", "--chdir", "-P":
					skipValue = true
					continue
				}
				if strings.HasPrefix(tok, "-") || strings.Contains(tok, "=") {
					continue
				}
				return isShellBinary(tok) || isScriptArgument(tok)
			}
			return false
		}
		if isScriptArgument(command[0]) {
			return true
		}
	}
	if len(args) > 0 && isScriptArgument(args[0]) {
		return true
	}
	return false
}

func scanKubeProxyFeatureGates(input *Input, check *Check, removed, locked map[string]featureGateRule, controlPlaneManaged bool) int {
	unknown := 0
	if !kubeSystemCovered(input, "daemonsets") {
		unknown++
		check.Caveat = appendCaveat(check.Caveat, "kube-system is outside the readable DaemonSet scope, so kube-proxy DaemonSet feature gates could not be inspected.")
	} else if input.DaemonSets == nil {
		unknown++
		check.Caveat = appendCaveat(check.Caveat, "DaemonSets were unavailable, so kube-proxy DaemonSet feature gates could not be inspected.")
	} else {
		for _, daemonSet := range input.DaemonSets {
			if daemonSet == nil || !isKubeProxy(daemonSet) {
				continue
			}
			check.Inspected++
			container := kubeProxyContainer(daemonSet)
			if container == nil {
				unknown++
				check.Caveat = appendCaveat(check.Caveat, fmt.Sprintf("%s/%s has multiple containers but none named kube-proxy, so kube-proxy feature gates could not be inspected.", daemonSet.Namespace, daemonSet.Name))
				continue
			}
			if isUninspectableKubeProxyInvocation(container.Command, container.Args) {
				unknown++
				check.Caveat = appendCaveat(check.Caveat, fmt.Sprintf("%s/%s runs kube-proxy through a shell or script wrapper; feature gates could not be inspected reliably.", daemonSet.Namespace, daemonSet.Name))
				continue
			}
			resource := &ResourceRef{Group: "apps", Kind: "DaemonSet", Namespace: daemonSet.Namespace, Name: daemonSet.Name}
			managedBy := managedByRef(daemonSet, *resource)
			if configPath, _, ok := lastCommandFlag(container.Command, container.Args, "--config"); ok && strings.TrimSpace(configPath) != "" {
				// Upstream kube-proxy ignores CLI --feature-gates when a non-empty --config path is supplied.
				if !kubeSystemCovered(input, "configmaps") {
					unknown++
					check.Caveat = appendCaveat(check.Caveat, fmt.Sprintf("%s/%s: kube-system is outside the readable ConfigMap scope, so kube-proxy --config=%s feature gates could not be inspected.", daemonSet.Namespace, daemonSet.Name, configPath))
					continue
				}
				raw, evidencePath, err := mountedConfigMapFile(input.ConfigMaps, daemonSet, container, configPath)
				if err != nil {
					unknown++
					check.Caveat = appendCaveat(check.Caveat, fmt.Sprintf("%s/%s: %v", daemonSet.Namespace, daemonSet.Name, err))
					continue
				}
				var object map[string]any
				if err := k8syaml.NewYAMLOrJSONDecoder(bytes.NewReader(raw), 4096).Decode(&object); err != nil {
					unknown++
					check.Caveat = appendCaveat(check.Caveat, fmt.Sprintf("%s/%s: kube-proxy config could not be parsed: %v", daemonSet.Namespace, daemonSet.Name, err))
					continue
				}
				rawGates, hasGates, err := unstructured.NestedMap(object, "featureGates")
				if err != nil {
					unknown++
					check.Caveat = appendCaveat(check.Caveat, fmt.Sprintf("%s/%s: kube-proxy featureGates has an invalid type.", daemonSet.Namespace, daemonSet.Name))
					continue
				}
				if !hasGates {
					continue
				}
				for rawName, rawVal := range rawGates {
					detail := fmt.Sprint(rawVal)
					parsedBool, ok := rawVal.(bool)
					if !ok {
						if v, parseErr := strconv.ParseBool(strings.TrimSpace(detail)); parseErr == nil {
							parsedBool, ok = v, true
						}
					}
					appendKubeProxyGateFinding(check, resource, managedBy, evidencePath+".featureGates."+rawName, rawName, detail, parsedBool, ok, removed, locked, controlPlaneManaged)
				}
				continue
			}
			for rawName, setting := range parsedFeatureGates(container.Command, container.Args) {
				parsedBool, err := strconv.ParseBool(setting.value)
				evidencePath := fmt.Sprintf("spec.template.spec.containers[%s].%s[--feature-gates].%s", container.Name, setting.field, rawName)
				appendKubeProxyGateFinding(check, resource, managedBy, evidencePath, rawName, setting.value, parsedBool, err == nil, removed, locked, controlPlaneManaged)
			}
		}
	}

	// Inspect static mirror-Pod kube-proxy instances independently of DaemonSets
	// so mixed clusters or restricted DaemonSet access still surface readable Pod
	// evidence.
	if kubeSystemCovered(input, "pods") && input.Pods != nil {
		for _, pod := range input.Pods {
			if pod == nil || pod.Namespace != "kube-system" || pod.Annotations[corev1.MirrorPodAnnotationKey] == "" {
				continue
			}
			for containerIndex := range pod.Spec.Containers {
				container := &pod.Spec.Containers[containerIndex]
				if container.Name != "kube-proxy" {
					continue
				}
				check.Inspected++
				if isUninspectableKubeProxyInvocation(container.Command, container.Args) {
					note := fmt.Sprintf("%s/%s runs kube-proxy through a shell or script wrapper; feature gates could not be inspected reliably.", pod.Namespace, pod.Name)
					if controlPlaneManaged {
						check.EvidenceNote = appendCaveat(check.EvidenceNote, note)
					} else {
						unknown++
						check.Caveat = appendCaveat(check.Caveat, note)
					}
					break
				}
				if configPath, _, ok := lastCommandFlag(container.Command, container.Args, "--config"); ok && strings.TrimSpace(configPath) != "" {
					note := fmt.Sprintf("%s/%s: static kube-proxy --config=%s is not readable through the Kubernetes API.", pod.Namespace, pod.Name, configPath)
					if controlPlaneManaged {
						check.EvidenceNote = appendCaveat(check.EvidenceNote, note)
					} else {
						unknown++
						check.Caveat = appendCaveat(check.Caveat, note)
					}
					break
				}
				resource := &ResourceRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}
				for rawName, setting := range parsedFeatureGates(container.Command, container.Args) {
					parsedBool, err := strconv.ParseBool(setting.value)
					evidencePath := fmt.Sprintf("spec.containers[%d].%s[--feature-gates].%s", containerIndex, setting.field, rawName)
					appendKubeProxyGateFinding(check, resource, nil, evidencePath, rawName, setting.value, parsedBool, err == nil, removed, locked, controlPlaneManaged)
				}
				break
			}
		}
	}
	return unknown
}

func appendKubeProxyGateFinding(check *Check, resource, managedBy *ResourceRef, evidencePath, rawName, detail string, configuredValue, parsedBool bool, removed, locked map[string]featureGateRule, controlPlaneManaged bool) {
	name := canonicalFeatureGateName(rawName)
	managedSubject := "reconciled DaemonSet"
	if resource != nil && resource.Kind == "Pod" {
		managedSubject = "provider-managed static Pod"
	}
	if rule, ok := removed[name]; ok {
		remediation := "Remove " + rawName + " from the kube-proxy feature-gates configuration before upgrading."
		if controlPlaneManaged {
			remediation = fmt.Sprintf("Remove %s through the provider-supported kube-proxy add-on or cluster configuration path before upgrading; do not edit a %s directly.", rawName, managedSubject)
		}
		check.Findings = append(check.Findings, Finding{
			RuleID:      check.ID,
			Title:       name + " is removed",
			Level:       LevelBlocker,
			Resource:    resource,
			ManagedBy:   managedBy,
			Evidence:    Evidence{Source: "live", Path: evidencePath, Detail: detail},
			AppliesFrom: rule.release,
			Impact:      fmt.Sprintf("kube-proxy %s no longer recognizes this feature gate and can fail during startup.", rule.release),
			Remediation: remediation,
			References:  append([]Reference(nil), rule.references...),
		})
		return
	}
	rule, isLocked := locked[name]
	if !isLocked || (parsedBool && configuredValue == rule.defaultValue) {
		return
	}
	remediation := fmt.Sprintf("Set %s=%t or remove the explicit setting from kube-proxy configuration before upgrading.", rawName, rule.defaultValue)
	if controlPlaneManaged {
		remediation = fmt.Sprintf("Set %s=%t or remove it through the provider-supported kube-proxy add-on or cluster configuration path before upgrading; do not edit a %s directly.", rawName, rule.defaultValue, managedSubject)
	}
	check.Findings = append(check.Findings, Finding{
		RuleID:      check.ID,
		Title:       name + " must use its locked default",
		Level:       LevelBlocker,
		Resource:    resource,
		ManagedBy:   managedBy,
		Evidence:    Evidence{Source: "live", Path: evidencePath, Detail: detail},
		AppliesFrom: rule.release,
		Impact:      fmt.Sprintf("Kubernetes %s locks this kube-proxy feature gate to %t and rejects a different configured value during startup.", rule.release, rule.defaultValue),
		Remediation: remediation,
		References:  append([]Reference(nil), rule.references...),
	})
}

type initLimitConflictKey struct {
	owner     workloadKey
	container string
	resource  string
}

func scanPodLevelInitContainerLimits(input *Input, index *workloadIndex) Check {
	check := Check{
		ID:          "pod-level-init-container-limits",
		Category:    "Workload configuration",
		Title:       "Init container limits exceeding pod-level limits",
		Status:      CheckPassed,
		Summary:     "No live workload sets an init container resource limit above its pod-level limit.",
		Scope:       "Pod specs across seven workload kinds",
		AppliesFrom: "1.38",
		References:  append([]Reference(nil), podLevelInitLimitsReferences138...),
	}
	if input.Namespaces != nil {
		check.Caveat = scopedCoverageNote(input.Namespaces, "live workloads")
		check.Summary = "No inspected workload in the selected namespace scope sets an init container resource limit above its pod-level limit."
	}
	controlPlaneManaged := managedControlPlane(input)
	optOutNote := ""
	if !controlPlaneManaged {
		optOutNote = " On self-managed clusters, setting PodLevelResourcesFixInitContainerLimits=false on kube-apiserver is available as a temporary opt-out while workloads are updated."
	}

	// Build controller subjects excluding scaled-to-zero Deployment-owned
	// ReplicaSets whose container resources are stripped by the cache transform.
	var controllerSubjects []podSpecSubject
	for _, deployment := range input.Deployments {
		if deployment != nil {
			controllerSubjects = append(controllerSubjects, podSpecSubject{obj: deployment, resource: ResourceRef{Group: "apps", Kind: "Deployment", Namespace: deployment.Namespace, Name: deployment.Name}, spec: deployment.Spec.Template.Spec, pathPrefix: "spec.template.spec"})
		}
	}
	for _, replicaSet := range input.ReplicaSets {
		if replicaSet == nil || k8score.IsHistoricalReplicaSet(replicaSet) || index.replicaSetCoveredByDeployment(replicaSet) {
			continue
		}
		controllerSubjects = append(controllerSubjects, podSpecSubject{obj: replicaSet, resource: ResourceRef{Group: "apps", Kind: "ReplicaSet", Namespace: replicaSet.Namespace, Name: replicaSet.Name}, spec: replicaSet.Spec.Template.Spec, pathPrefix: "spec.template.spec"})
	}
	for _, statefulSet := range input.StatefulSets {
		if statefulSet != nil {
			controllerSubjects = append(controllerSubjects, podSpecSubject{obj: statefulSet, resource: ResourceRef{Group: "apps", Kind: "StatefulSet", Namespace: statefulSet.Namespace, Name: statefulSet.Name}, spec: statefulSet.Spec.Template.Spec, pathPrefix: "spec.template.spec"})
		}
	}
	for _, daemonSet := range input.DaemonSets {
		if daemonSet != nil {
			controllerSubjects = append(controllerSubjects, podSpecSubject{obj: daemonSet, resource: ResourceRef{Group: "apps", Kind: "DaemonSet", Namespace: daemonSet.Namespace, Name: daemonSet.Name}, spec: daemonSet.Spec.Template.Spec, pathPrefix: "spec.template.spec"})
		}
	}
	for _, job := range input.Jobs {
		if job != nil && !index.jobCoveredByCronJob(job) && !isFinishedJob(job) {
			controllerSubjects = append(controllerSubjects, podSpecSubject{obj: job, resource: ResourceRef{Group: "batch", Kind: "Job", Namespace: job.Namespace, Name: job.Name}, spec: job.Spec.Template.Spec, pathPrefix: "spec.template.spec"})
		}
	}
	for _, cronJob := range input.CronJobs {
		if cronJob != nil {
			controllerSubjects = append(controllerSubjects, podSpecSubject{obj: cronJob, resource: ResourceRef{Group: "batch", Kind: "CronJob", Namespace: cronJob.Namespace, Name: cronJob.Name}, spec: cronJob.Spec.JobTemplate.Spec.Template.Spec, pathPrefix: "spec.jobTemplate.spec.template.spec"})
		}
	}

	// Track conflicts reported on owning templates so live Pods that only mirror
	// the template are deduplicated, while webhook-injected init/sidecar conflicts
	// on running Pods are still caught and grouped per owning controller.
	reportedTemplateConflicts := map[initLimitConflictKey]bool{}
	replicaSetToDeployment := map[workloadKey]workloadKey{}
	for _, rs := range input.ReplicaSets {
		if rs == nil {
			continue
		}
		owner := controllerOwner(rs.OwnerReferences)
		if owner == nil {
			continue
		}
		if depKey, ok := ownerKey(owner, rs.Namespace); ok {
			if _, exists := index.deployments[depKey]; exists {
				replicaSetToDeployment[workloadKey{group: "apps", kind: "ReplicaSet", namespace: rs.Namespace, name: rs.Name}] = depKey
			}
		}
	}
	jobToCronJob := map[workloadKey]workloadKey{}
	for _, job := range input.Jobs {
		if job == nil {
			continue
		}
		owner := controllerOwner(job.OwnerReferences)
		if owner == nil {
			continue
		}
		if cjKey, ok := ownerKey(owner, job.Namespace); ok {
			if _, exists := index.cronJobs[cjKey]; exists {
				jobToCronJob[workloadKey{group: "batch", kind: "Job", namespace: job.Namespace, name: job.Name}] = cjKey
			}
		}
	}

	check.Inspected = len(controllerSubjects)
	for _, subject := range controllerSubjects {
		owner := workloadKey{group: subject.resource.Group, kind: subject.resource.Kind, namespace: subject.resource.Namespace, name: subject.resource.Name}
		for _, conflict := range findInitContainerLimitConflicts(&subject.spec) {
			reportedTemplateConflicts[initLimitConflictKey{owner: owner, container: conflict.containerName, resource: conflict.resourceName}] = true
			finding := workloadFinding(
				subject,
				check,
				fmt.Sprintf("Init container %q %s limit exceeds pod-level limit", conflict.containerName, conflict.resourceName),
				LevelBlocker,
				fmt.Sprintf("%s.initContainers[%d].resources.limits.%s", subject.pathPrefix, conflict.containerIndex, conflict.resourceName),
				"Existing Pods can keep running. With the default Kubernetes 1.38 settings, replacement Pods created during node drains, rollouts, or scaling will be rejected by API validation.",
				fmt.Sprintf("Raise %s.resources.limits.%s to at least %s, lower init container %q's %s limit to at most %s, or remove the conflicting limit before upgrading.%s", subject.pathPrefix, conflict.resourceName, conflict.ctrLimit, conflict.containerName, conflict.resourceName, conflict.podLimit, optOutNote),
			)
			finding.Evidence.Detail = fmt.Sprintf("initContainer=%s limit=%s podLimit=%s", conflict.containerName, conflict.ctrLimit, conflict.podLimit)
			check.Findings = append(check.Findings, finding)
		}
	}

	type groupedPodConflict struct {
		pod           *corev1.Pod
		conflict      initContainerLimitConflict
		templateClean bool
		count         int
	}
	groupedByOwner := map[initLimitConflictKey]*groupedPodConflict{}
	for _, pod := range input.Pods {
		if pod == nil || pod.Status.Phase == corev1.PodSucceeded || pod.Status.Phase == corev1.PodFailed {
			continue
		}
		covered := index.podCoveredByScannedWorkload(pod)
		if !covered {
			check.Inspected++
		}
		conflicts := findInitContainerLimitConflicts(&pod.Spec)
		if len(conflicts) == 0 {
			continue
		}
		ownerRef := controllerOwner(pod.OwnerReferences)
		if ownerRef == nil {
			subject := podSpecSubject{obj: pod, resource: ResourceRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}, spec: pod.Spec, pathPrefix: "spec"}
			for _, conflict := range conflicts {
				finding := workloadFinding(
					subject,
					check,
					fmt.Sprintf("Init container %q %s limit exceeds pod-level limit", conflict.containerName, conflict.resourceName),
					LevelWarning,
					fmt.Sprintf("spec.initContainers[%d].resources.limits.%s", conflict.containerIndex, conflict.resourceName),
					"Existing Pods can keep running, but recreating a Pod with these limits under the default Kubernetes 1.38 settings will be rejected by API validation.",
					fmt.Sprintf("Raise spec.resources.limits.%s to at least %s, lower init container %q's %s limit to at most %s, or remove the conflicting limit before recreating this Pod.%s", conflict.resourceName, conflict.ctrLimit, conflict.containerName, conflict.resourceName, conflict.podLimit, optOutNote),
				)
				finding.Evidence.Detail = fmt.Sprintf("initContainer=%s limit=%s podLimit=%s", conflict.containerName, conflict.ctrLimit, conflict.podLimit)
				check.Findings = append(check.Findings, finding)
			}
			continue
		}
		// Resolve the canonical owning controller for deduplication against
		// scanned template findings and grouping across replicas (including Pods
		// owned by custom controllers or unreadable workload kinds).
		directOwner := workloadKey{kind: ownerRef.Kind, namespace: pod.Namespace, name: ownerRef.Name}
		if k, ok := ownerKey(ownerRef, pod.Namespace); ok {
			directOwner = k
		}
		owner := directOwner
		if dep, ok := replicaSetToDeployment[owner]; ok {
			owner = dep
		} else if cj, ok := jobToCronJob[owner]; ok {
			owner = cj
		}
		for _, conflict := range conflicts {
			if covered && (reportedTemplateConflicts[initLimitConflictKey{owner: directOwner, container: conflict.containerName, resource: conflict.resourceName}] ||
				reportedTemplateConflicts[initLimitConflictKey{owner: owner, container: conflict.containerName, resource: conflict.resourceName}]) {
				continue
			}
			key := initLimitConflictKey{owner: owner, container: conflict.containerName, resource: conflict.resourceName}
			if existing, ok := groupedByOwner[key]; ok {
				existing.count++
				existing.templateClean = existing.templateClean && covered
				if pod.Name < existing.pod.Name {
					existing.pod = pod
					existing.conflict = conflict
				}
				continue
			}
			groupedByOwner[key] = &groupedPodConflict{pod: pod, conflict: conflict, templateClean: covered, count: 1}
		}
	}
	for _, grouped := range groupedByOwner {
		pod := grouped.pod
		conflict := grouped.conflict
		subject := podSpecSubject{obj: pod, resource: ResourceRef{Kind: "Pod", Namespace: pod.Namespace, Name: pod.Name}, spec: pod.Spec, pathPrefix: "spec"}
		detail := fmt.Sprintf("initContainer=%s limit=%s podLimit=%s", conflict.containerName, conflict.ctrLimit, conflict.podLimit)
		if grouped.count > 1 {
			detail = fmt.Sprintf("%s (observed on %d Pods)", detail, grouped.count)
		}
		level := LevelBlocker
		title := fmt.Sprintf("Init container %q %s limit exceeds pod-level limit", conflict.containerName, conflict.resourceName)
		impact := "Existing Pods can keep running. With the default Kubernetes 1.38 settings, replacement Pods recreated by the owning controller during node drains or rollouts will be rejected by API validation."
		remediation := fmt.Sprintf("Update the owning controller's Pod template or operator resource settings so the pod-level %s limit is at least %s, or lower init container %q's %s limit to at most %s before upgrading.%s", conflict.resourceName, conflict.ctrLimit, conflict.containerName, conflict.resourceName, conflict.podLimit, optOutNote)
		if grouped.templateClean {
			level = LevelWarning
			title = fmt.Sprintf("Init container %q %s limit exceeds pod-level limit on running Pod", conflict.containerName, conflict.resourceName)
			impact = "Existing Pods can keep running. This conflict appears on live Pods even though the owning template is clean (for example, pre-update Pods under OnDelete or limits added at admission time); replacement Pods will only fail Kubernetes 1.38 validation if newly created Pods still receive the conflicting limit."
			remediation = fmt.Sprintf("Check whether newly created Pods still receive init container %q's %s limit (such as from an admission mutator), or cycle older Pods if the owning template is already fixed.%s", conflict.containerName, conflict.resourceName, optOutNote)
		}
		finding := workloadFinding(
			subject,
			check,
			title,
			level,
			fmt.Sprintf("spec.initContainers[%d].resources.limits.%s", conflict.containerIndex, conflict.resourceName),
			impact,
			remediation,
		)
		finding.Evidence.Detail = detail
		check.Findings = append(check.Findings, finding)
	}

	if len(check.Findings) > 0 {
		check.Summary = fmt.Sprintf("%d init container %s %s a pod-level resource limit.", len(check.Findings), plural(len(check.Findings), "limit", "limits"), plural(len(check.Findings), "exceeds", "exceed"))
	}
	if workloadsUnavailable(input) {
		check.Caveat = appendCaveat(check.Caveat, "One or more workload kinds were unavailable, so additional init container limit conflicts may exist.")
	}
	if len(check.Findings) == 0 && (workloadsUnavailable(input) || input.Namespaces != nil) {
		check.Status = CheckUnknown
		if input.Namespaces != nil {
			check.Summary = "No init container limit conflict was found in the selected namespace scope, but workload coverage is incomplete."
		} else {
			check.Summary = "Workload coverage is incomplete; init container limit conflicts could not be ruled out."
		}
	}
	return check
}

func isFinishedJob(job *batchv1.Job) bool {
	if job == nil {
		return false
	}
	for i := range job.Status.Conditions {
		c := &job.Status.Conditions[i]
		if (c.Type == batchv1.JobComplete || c.Type == batchv1.JobFailed) && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

type initContainerLimitConflict struct {
	containerIndex int
	containerName  string
	resourceName   string
	ctrLimit       string
	podLimit       string
}

func findInitContainerLimitConflicts(spec *corev1.PodSpec) []initContainerLimitConflict {
	if spec == nil || spec.Resources == nil || len(spec.Resources.Limits) == 0 {
		return nil
	}
	var out []initContainerLimitConflict
	for i, ctr := range spec.InitContainers {
		if len(ctr.Resources.Limits) == 0 {
			continue
		}
		resourceNames := make([]string, 0, len(ctr.Resources.Limits))
		for name := range ctr.Resources.Limits {
			resourceNames = append(resourceNames, string(name))
		}
		sort.Strings(resourceNames)
		for _, rawName := range resourceNames {
			name := corev1.ResourceName(rawName)
			podLimit, exists := spec.Resources.Limits[name]
			if !exists {
				continue
			}
			ctrLimit := ctr.Resources.Limits[name]
			if ctrLimit.Cmp(podLimit) <= 0 {
				continue
			}
			out = append(out, initContainerLimitConflict{
				containerIndex: i,
				containerName:  ctr.Name,
				resourceName:   rawName,
				ctrLimit:       ctrLimit.String(),
				podLimit:       podLimit.String(),
			})
		}
	}
	return out
}
