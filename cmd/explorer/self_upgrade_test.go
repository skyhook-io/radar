package main

import (
	"context"
	"errors"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	versionpkg "github.com/skyhook-io/radar/internal/version"
)

func setSelfUpgradeVersion(t *testing.T, v string) {
	previous := versionpkg.Current
	t.Cleanup(func() { versionpkg.SetCurrent(previous) })
	versionpkg.SetCurrent(v)
}

func TestCanSelfUpgradeProbesEveryOperationTheEndpointPerforms(t *testing.T) {
	setSelfUpgradeVersion(t, "1.24.0")
	kc := fake.NewSimpleClientset()
	var seen []authv1.ResourceAttributes
	kc.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview)
		seen = append(seen, *review.Spec.ResourceAttributes)
		return true, &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})

	if !canSelfUpgrade(context.Background(), kc, "radar", "radar") {
		t.Fatal("all probes allowed but capability reported unavailable")
	}

	// The Deployment reviews must be named — rbac.selfUpgrade's Role is
	// resourceNames-scoped, so an unnamed review answers no on correctly
	// configured clusters — and the Secret read must be probed too, because a
	// BYO-RBAC install can pass a patch-only probe and still fail mid-upgrade.
	want := []authv1.ResourceAttributes{
		{Namespace: "radar", Group: "apps", Resource: "deployments", Name: "radar", Verb: "get"},
		{Namespace: "radar", Group: "apps", Resource: "deployments", Name: "radar", Verb: "patch"},
		{Namespace: "radar", Resource: "secrets", Verb: "list"},
	}
	if len(seen) != len(want) {
		t.Fatalf("probes = %+v, want %d probes", seen, len(want))
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Fatalf("probe %d = %+v, want %+v", i, seen[i], want[i])
		}
	}
	t.Run("pinned dev builds require a local opt-in", func(t *testing.T) {
		setSelfUpgradeVersion(t, "dev-abc1234")
		t.Setenv("RADAR_SELF_UPGRADE_ALLOW_TEST_BUILDS", "")
		if canSelfUpgrade(t.Context(), kc, "radar", "radar") {
			t.Fatal("offered an upgrade that Radar would refuse")
		}
		t.Setenv("RADAR_SELF_UPGRADE_ALLOW_TEST_BUILDS", "true")
		if !canSelfUpgrade(t.Context(), kc, "radar", "radar") {
			t.Fatal("test install can't return to a stable release")
		}
	})
}

func TestCanSelfUpgradeFailsClosed(t *testing.T) {
	setSelfUpgradeVersion(t, "1.24.0")
	t.Run("any denied probe", func(t *testing.T) {
		kc := fake.NewSimpleClientset()
		kc.PrependReactor("create", "selfsubjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
			review := action.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview)
			allowed := review.Spec.ResourceAttributes.Verb != "patch"
			return true, &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: allowed}}, nil
		})
		if canSelfUpgrade(context.Background(), kc, "radar", "radar") {
			t.Fatal("patch denied but capability reported available")
		}
	})

	t.Run("probe error", func(t *testing.T) {
		kc := fake.NewSimpleClientset()
		kc.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
			return true, nil, errors.New("apiserver unavailable")
		})
		if canSelfUpgrade(context.Background(), kc, "radar", "radar") {
			t.Fatal("probe error but capability reported available")
		}
	})

	t.Run("missing identity or client", func(t *testing.T) {
		ctx := context.Background()
		if canSelfUpgrade(ctx, fake.NewSimpleClientset(), "", "radar") ||
			canSelfUpgrade(ctx, fake.NewSimpleClientset(), "radar", "") ||
			canSelfUpgrade(ctx, nil, "radar", "radar") {
			t.Fatal("capability advertised without identity or client")
		}
	})
}

// With --secret-access=none the upgrade can't read the Helm release manifest,
// so the capability is off and no probe reaches the apiserver.
func TestCanSelfUpgradeOffWhenSecretCollectionDisabled(t *testing.T) {
	setSelfUpgradeVersion(t, "1.24.0")
	previous := k8s.ForceDisableSecretCollection
	k8s.ForceDisableSecretCollection = true
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = previous })

	kc := fake.NewSimpleClientset()
	probes := 0
	kc.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		probes++
		return true, &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	if canSelfUpgrade(context.Background(), kc, "radar", "radar") {
		t.Fatal("self-upgrade advertised with Secret collection off")
	}
	if probes != 0 {
		t.Fatalf("ran %d access probes with Secret collection off, want none", probes)
	}
}

// --disable-self-upgrade wins over RBAC: with every probe allowed the
// capability is still off, and no probe reaches the apiserver.
func TestCanSelfUpgradeOffWhenDisabled(t *testing.T) {
	setSelfUpgradeVersion(t, "1.24.0")
	previous := k8s.ForceDisableSelfUpgrade
	k8s.ForceDisableSelfUpgrade = true
	t.Cleanup(func() { k8s.ForceDisableSelfUpgrade = previous })

	kc := fake.NewSimpleClientset()
	probes := 0
	kc.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		probes++
		return true, &authv1.SelfSubjectAccessReview{Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil
	})
	if canSelfUpgrade(context.Background(), kc, "radar", "radar") {
		t.Fatal("self-upgrade advertised with --disable-self-upgrade")
	}
	if probes != 0 {
		t.Fatalf("ran %d access probes with self-upgrade disabled, want none", probes)
	}
}
