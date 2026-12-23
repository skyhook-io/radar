package k8score

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestCreateEphemeralContainerAutomaticSetsNoSecurityContext(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "app-0",
		},
	})

	ec, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace:       "team-a",
		PodName:         "app-0",
		TargetContainer: "app",
		Image:           "busybox:latest",
		ContainerName:   "debugger",
	})
	if err != nil {
		t.Fatalf("CreateEphemeralContainer returned error: %v", err)
	}
	if ec.SecurityContext != nil {
		t.Fatalf("returned security context = %#v, want nil", ec.SecurityContext)
	}

	updated := updatedPodFromEphemeralAction(t, client.Actions())
	if len(updated.Spec.EphemeralContainers) != 1 {
		t.Fatalf("updated pod has %d ephemeral containers, want 1", len(updated.Spec.EphemeralContainers))
	}
	got := updated.Spec.EphemeralContainers[0]
	if got.Name != "debugger" || got.TargetContainerName != "app" {
		t.Fatalf("updated ephemeral container = %#v", got)
	}
	if got.SecurityContext != nil {
		t.Fatalf("submitted security context = %#v, want nil", got.SecurityContext)
	}
}

func TestCreateEphemeralContainerRetriesWithRestrictedSecurityContextAfterPodSecurityRejection(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "app-0",
		},
	})
	rejectFirstRestrictedPodSecurityUpdate(client)

	ec, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace:       "team-a",
		PodName:         "app-0",
		TargetContainer: "app",
		Image:           "busybox:latest",
		ContainerName:   "debugger",
	})
	if err != nil {
		t.Fatalf("CreateEphemeralContainer returned error: %v", err)
	}

	want := &corev1.SecurityContext{
		AllowPrivilegeEscalation: boolPtr(false),
		Capabilities: &corev1.Capabilities{
			Drop: []corev1.Capability{"ALL"},
		},
		RunAsNonRoot: boolPtr(true),
		RunAsUser:    int64Ptr(defaultDebugRunAsUser),
		SeccompProfile: &corev1.SeccompProfile{
			Type: corev1.SeccompProfileTypeRuntimeDefault,
		},
	}
	if !reflect.DeepEqual(ec.SecurityContext, want) {
		t.Fatalf("returned security context = %#v, want %#v", ec.SecurityContext, want)
	}

	updates := updatedPodsFromEphemeralActions(t, client.Actions())
	if len(updates) != 2 {
		t.Fatalf("got %d ephemeral container updates, want 2", len(updates))
	}
	if got := updates[0].Spec.EphemeralContainers[0].SecurityContext; got != nil {
		t.Fatalf("first submitted security context = %#v, want nil", got)
	}
	if got := updates[1].Spec.EphemeralContainers[0].SecurityContext; !reflect.DeepEqual(got, want) {
		t.Fatalf("retry submitted security context = %#v, want %#v", got, want)
	}
}

func TestCreateEphemeralContainerDoesNotRetryNonRestrictedError(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "app-0",
		},
	})
	client.PrependReactor("update", "pods", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "ephemeralcontainers" {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(
			schema.GroupResource{Resource: "pods"},
			"app-0",
			fmt.Errorf("ephemeral containers are disabled"),
		)
	})

	_, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace:       "team-a",
		PodName:         "app-0",
		TargetContainer: "app",
		Image:           "busybox:latest",
		ContainerName:   "debugger",
	})
	if err == nil {
		t.Fatal("CreateEphemeralContainer returned nil error, want failure")
	}

	updates := updatedPodsFromEphemeralActions(t, client.Actions())
	if len(updates) != 1 {
		t.Fatalf("got %d ephemeral container updates, want 1", len(updates))
	}
}

func TestCreateEphemeralContainerUsesTargetContainerUserAndGroupOnRestrictedRetry(t *testing.T) {
	targetUser := int64(1001)
	targetGroup := int64(1002)
	podUser := int64(2002)
	podGroup := int64(2003)
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "app-0",
		},
		Spec: corev1.PodSpec{
			SecurityContext: &corev1.PodSecurityContext{
				RunAsGroup: &podGroup,
				RunAsUser:  &podUser,
			},
			Containers: []corev1.Container{{
				Name: "app",
				SecurityContext: &corev1.SecurityContext{
					RunAsGroup: &targetGroup,
					RunAsUser:  &targetUser,
				},
			}},
		},
	})
	rejectFirstRestrictedPodSecurityUpdate(client)

	ec, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace:       "team-a",
		PodName:         "app-0",
		TargetContainer: "app",
		Image:           "busybox:latest",
		ContainerName:   "debugger",
	})
	if err != nil {
		t.Fatalf("CreateEphemeralContainer returned error: %v", err)
	}
	if ec.SecurityContext == nil || ec.SecurityContext.RunAsUser == nil || *ec.SecurityContext.RunAsUser != targetUser {
		t.Fatalf("runAsUser = %#v, want %d", ec.SecurityContext, targetUser)
	}
	if ec.SecurityContext.RunAsGroup == nil || *ec.SecurityContext.RunAsGroup != targetGroup {
		t.Fatalf("runAsGroup = %#v, want %d", ec.SecurityContext, targetGroup)
	}
}

func TestCreateEphemeralContainerUsesPodUserAndGroupWhenTargetUnsetOnRestrictedRetry(t *testing.T) {
	podUser := int64(2002)
	podGroup := int64(2003)
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "app-0",
		},
		Spec: corev1.PodSpec{
			SecurityContext: &corev1.PodSecurityContext{
				RunAsGroup: &podGroup,
				RunAsUser:  &podUser,
			},
			Containers: []corev1.Container{{
				Name: "app",
			}},
		},
	})
	rejectFirstRestrictedPodSecurityUpdate(client)

	ec, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace:       "team-a",
		PodName:         "app-0",
		TargetContainer: "app",
		Image:           "busybox:latest",
		ContainerName:   "debugger",
	})
	if err != nil {
		t.Fatalf("CreateEphemeralContainer returned error: %v", err)
	}
	if ec.SecurityContext == nil || ec.SecurityContext.RunAsUser == nil || *ec.SecurityContext.RunAsUser != podUser {
		t.Fatalf("runAsUser = %#v, want %d", ec.SecurityContext, podUser)
	}
	if ec.SecurityContext.RunAsGroup == nil || *ec.SecurityContext.RunAsGroup != podGroup {
		t.Fatalf("runAsGroup = %#v, want %d", ec.SecurityContext, podGroup)
	}
}

func TestCreateEphemeralContainerDoesNotRetryWindowsPodWhenRestrictedContextUnavailable(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "win-0",
		},
		Spec: corev1.PodSpec{
			OS: &corev1.PodOS{Name: corev1.Windows},
		},
	})
	rejectFirstRestrictedPodSecurityUpdate(client)

	_, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace:     "team-a",
		PodName:       "win-0",
		Image:         "mcr.microsoft.com/windows/nanoserver:ltsc2022",
		ContainerName: "debugger",
	})
	if err == nil {
		t.Fatal("CreateEphemeralContainer returned nil error, want failure")
	}

	updates := updatedPodsFromEphemeralActions(t, client.Actions())
	if len(updates) != 1 {
		t.Fatalf("got %d ephemeral container updates, want 1", len(updates))
	}
	if got := updates[0].Spec.EphemeralContainers[0].SecurityContext; got != nil {
		t.Fatalf("submitted security context = %#v, want nil", got)
	}
}

func TestCreateEphemeralContainerOmitsLinuxSecurityContextForWindowsPod(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "win-0",
		},
		Spec: corev1.PodSpec{
			OS: &corev1.PodOS{Name: corev1.Windows},
		},
	})

	ec, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace:     "team-a",
		PodName:       "win-0",
		Image:         "mcr.microsoft.com/windows/nanoserver:ltsc2022",
		ContainerName: "debugger",
	})
	if err != nil {
		t.Fatalf("CreateEphemeralContainer returned error: %v", err)
	}
	if ec.SecurityContext != nil {
		t.Fatalf("returned security context = %#v, want nil", ec.SecurityContext)
	}

	updated := updatedPodFromEphemeralAction(t, client.Actions())
	if len(updated.Spec.EphemeralContainers) != 1 {
		t.Fatalf("updated pod has %d ephemeral containers, want 1", len(updated.Spec.EphemeralContainers))
	}
	if got := updated.Spec.EphemeralContainers[0].SecurityContext; got != nil {
		t.Fatalf("submitted security context = %#v, want nil", got)
	}
}

func updatedPodFromEphemeralAction(t *testing.T, actions []clienttesting.Action) *corev1.Pod {
	t.Helper()
	pods := updatedPodsFromEphemeralActions(t, actions)
	if len(pods) == 0 {
		t.Fatalf("no pods/ephemeralcontainers update action found in %#v", actions)
	}
	return pods[0]
}

func updatedPodsFromEphemeralActions(t *testing.T, actions []clienttesting.Action) []*corev1.Pod {
	t.Helper()
	var pods []*corev1.Pod
	for _, action := range actions {
		if action.GetVerb() != "update" || action.GetResource().Resource != "pods" || action.GetSubresource() != "ephemeralcontainers" {
			continue
		}
		update, ok := action.(clienttesting.UpdateAction)
		if !ok {
			t.Fatalf("ephemeralcontainers action has type %T, want UpdateAction", action)
		}
		pod, ok := update.GetObject().(*corev1.Pod)
		if !ok {
			t.Fatalf("ephemeralcontainers update object has type %T, want *corev1.Pod", update.GetObject())
		}
		pods = append(pods, pod)
	}
	return pods
}

func rejectFirstRestrictedPodSecurityUpdate(client *fake.Clientset) {
	attempts := 0
	client.PrependReactor("update", "pods", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if action.GetSubresource() != "ephemeralcontainers" {
			return false, nil, nil
		}
		attempts++
		if attempts == 1 {
			return true, nil, apierrors.NewForbidden(
				schema.GroupResource{Resource: "pods"},
				"app-0",
				fmt.Errorf("violates PodSecurity \"restricted:latest\": allowPrivilegeEscalation != false"),
			)
		}
		return false, nil, nil
	})
}

func int64Ptr(v int64) *int64 { return &v }

func TestCreateEphemeralContainerUsesNativeSidecarUserAndGroupOnRestrictedRetry(t *testing.T) {
	sidecarUser := int64(1001)
	sidecarGroup := int64(1002)
	podUser := int64(2002)
	always := corev1.ContainerRestartPolicyAlways
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "team-a",
			Name:      "app-0",
		},
		Spec: corev1.PodSpec{
			SecurityContext: &corev1.PodSecurityContext{RunAsUser: &podUser},
			InitContainers: []corev1.Container{{
				Name:          "log-shipper",
				RestartPolicy: &always,
				SecurityContext: &corev1.SecurityContext{
					RunAsGroup: &sidecarGroup,
					RunAsUser:  &sidecarUser,
				},
			}},
			Containers: []corev1.Container{{Name: "app"}},
		},
	})
	rejectFirstRestrictedPodSecurityUpdate(client)

	ec, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace:       "team-a",
		PodName:         "app-0",
		TargetContainer: "log-shipper",
		Image:           "busybox:latest",
		ContainerName:   "debugger",
	})
	if err != nil {
		t.Fatalf("CreateEphemeralContainer returned error: %v", err)
	}
	if ec.SecurityContext == nil || ec.SecurityContext.RunAsUser == nil || *ec.SecurityContext.RunAsUser != sidecarUser {
		t.Fatalf("runAsUser = %#v, want %d", ec.SecurityContext, sidecarUser)
	}
	if ec.SecurityContext.RunAsGroup == nil || *ec.SecurityContext.RunAsGroup != sidecarGroup {
		t.Fatalf("runAsGroup = %#v, want %d", ec.SecurityContext, sidecarGroup)
	}
}

func TestCreateEphemeralContainerRefusesReplacedPod(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Namespace: "team-a", Name: "app-0", UID: "new-uid",
	}})
	_, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace: "team-a", PodName: "app-0", PodUID: "reviewed-uid",
	})
	if !apierrors.IsConflict(err) {
		t.Fatalf("expected a conflict for a replaced Pod, got %v", err)
	}
	for _, action := range client.Actions() {
		if action.GetVerb() != "get" {
			t.Fatalf("unexpected %s after Pod replacement", action.GetVerb())
		}
	}
}

func TestReviewedPodDebugTargetStopped(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "demo", Name: "api", UID: "reviewed"},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{
			{Name: "api", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}},
		}},
	})
	_, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
		Namespace: "demo", PodName: "api", PodUID: "reviewed", TargetContainer: "api",
	})
	if !apierrors.IsConflict(err) || len(client.Actions()) != 1 {
		t.Fatalf("expected conflict after one GET; err=%v, actions=%v", err, client.Actions())
	}
}

func TestCreateEphemeralContainerProfileSecurityContexts(t *testing.T) {
	root, appUser, podUser, sharedUser := int64(0), int64(1001), int64(2002), defaultDebugRunAsUser
	general := &corev1.SecurityContext{
		RunAsUser:    &root,
		RunAsNonRoot: boolPtr(false),
		Capabilities: &corev1.Capabilities{Add: []corev1.Capability{"SYS_PTRACE"}},
	}
	restricted := func(user *int64) *corev1.SecurityContext {
		return &corev1.SecurityContext{
			AllowPrivilegeEscalation: boolPtr(false),
			Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
			RunAsNonRoot:             boolPtr(true),
			RunAsUser:                user,
			SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
		}
	}
	plain := corev1.PodSpec{Containers: []corev1.Container{{Name: "app"}}}
	podLevel := corev1.PodSpec{
		SecurityContext: &corev1.PodSecurityContext{RunAsUser: &podUser, RunAsNonRoot: boolPtr(true)},
		Containers:      []corev1.Container{{Name: "app"}},
	}
	containerLevel := corev1.PodSpec{Containers: []corev1.Container{{
		Name: "app", SecurityContext: &corev1.SecurityContext{RunAsUser: &appUser},
	}}}
	rootGroup := corev1.PodSpec{
		SecurityContext: &corev1.PodSecurityContext{RunAsGroup: &podUser},
		Containers:      []corev1.Container{{Name: "app", SecurityContext: &corev1.SecurityContext{RunAsUser: &appUser, RunAsGroup: &root}}},
	}
	restrictedRootGroup := restricted(&appUser)
	restrictedRootGroup.RunAsGroup = &root
	seccomp := func(profile corev1.SeccompProfileType) corev1.PodSpec {
		return corev1.PodSpec{
			SecurityContext: &corev1.PodSecurityContext{SeccompProfile: &corev1.SeccompProfile{Type: profile}},
			Containers:      []corev1.Container{{Name: "app"}},
		}
	}
	inheritsSeccomp := restricted(&sharedUser)
	inheritsSeccomp.SeccompProfile = nil

	for _, tc := range []struct {
		name    string
		spec    corev1.PodSpec
		profile DebugProfile
		want    *corev1.SecurityContext
	}{
		{"automatic, pod-level user", podLevel, DebugProfileAutomatic, nil},
		{"general, no user set", plain, DebugProfileGeneral, general},
		{"general, pod-level user", podLevel, DebugProfileGeneral, general},
		{"general, container-level user", containerLevel, DebugProfileGeneral, general},
		{"restricted, no user set", plain, DebugProfileRestricted, restricted(&sharedUser)},
		{"restricted, pod-level user", podLevel, DebugProfileRestricted, restricted(&podUser)},
		{"restricted, container-level user", containerLevel, DebugProfileRestricted, restricted(&appUser)},
		{"restricted, container-level root group over the Pod's", rootGroup, DebugProfileRestricted, restrictedRootGroup},
		{"restricted, Pod with a Localhost seccomp profile", seccomp(corev1.SeccompProfileTypeLocalhost), DebugProfileRestricted, inheritsSeccomp},
		{"restricted, Pod without syscall limits", seccomp(corev1.SeccompProfileTypeUnconfined), DebugProfileRestricted, restricted(&sharedUser)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "app-0"}, Spec: tc.spec})
			if _, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
				Namespace: "team-a", PodName: "app-0", TargetContainer: "app", Profile: tc.profile,
			}); err != nil {
				t.Fatal(err)
			}
			updates := updatedPodsFromEphemeralActions(t, client.Actions())
			if len(updates) != 1 {
				t.Fatalf("got %d updates, want 1", len(updates))
			}
			if got := updates[0].Spec.EphemeralContainers[0].SecurityContext; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("security context = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCreateEphemeralContainerNeverWeakensChosenProfile(t *testing.T) {
	for _, profile := range []DebugProfile{DebugProfileGeneral, DebugProfileRestricted} {
		t.Run(string(profile), func(t *testing.T) {
			client := fake.NewSimpleClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "app-0"}})
			rejectFirstRestrictedPodSecurityUpdate(client)
			_, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
				Namespace: "team-a", PodName: "app-0", TargetContainer: "app", Profile: profile,
			})
			if !apierrors.IsForbidden(err) {
				t.Fatalf("err = %v, want the policy's refusal", err)
			}
			if updates := updatedPodsFromEphemeralActions(t, client.Actions()); len(updates) != 1 {
				t.Fatalf("got %d updates, want only the chosen profile's", len(updates))
			}
		})
	}
}

func TestCreateEphemeralContainerRejectsUnusableProfile(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile DebugProfile
		os      corev1.OSName
	}{
		{"unknown", "sysadmin", corev1.Linux},
		{"general on Windows", DebugProfileGeneral, corev1.Windows},
		{"restricted on Windows", DebugProfileRestricted, corev1.Windows},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset(&corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "app-0"},
				Spec:       corev1.PodSpec{OS: &corev1.PodOS{Name: tc.os}},
			})
			_, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{
				Namespace: "team-a", PodName: "app-0", Profile: tc.profile,
			})
			if !apierrors.IsBadRequest(err) {
				t.Fatalf("err = %v, want BadRequest", err)
			}
			if updates := updatedPodsFromEphemeralActions(t, client.Actions()); len(updates) != 0 {
				t.Fatalf("got %d updates, want none", len(updates))
			}
		})
	}
}

func TestCreateEphemeralContainerRestrictedRetryKeepsPodSeccompProfile(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: "app-0"},
		Spec: corev1.PodSpec{
			SecurityContext: &corev1.PodSecurityContext{SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeLocalhost}},
			Containers:      []corev1.Container{{Name: "app"}},
		},
	})
	rejectFirstRestrictedPodSecurityUpdate(client)
	ec, err := CreateEphemeralContainer(context.Background(), client, EphemeralContainerOptions{Namespace: "team-a", PodName: "app-0", TargetContainer: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if ec.SecurityContext == nil || ec.SecurityContext.SeccompProfile != nil {
		t.Fatalf("security context = %+v, want the restricted settings with the Pod's seccomp profile", ec.SecurityContext)
	}
}
