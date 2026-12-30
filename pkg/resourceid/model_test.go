package resourceid

import (
	"errors"
	"testing"
)

func TestSplitAPIVersion(t *testing.T) {
	for _, tc := range []struct {
		in, group, version string
	}{
		{"", "", ""},
		{"v1", "", "v1"},
		{"apps/v1", "apps", "v1"},
		{"cluster.x-k8s.io/v1beta1", "cluster.x-k8s.io", "v1beta1"},
		// Kubernetes treats any slash-less apiVersion as a core-group version.
		{"v1beta1", "", "v1beta1"},
	} {
		group, version := SplitAPIVersion(tc.in)
		if group != tc.group || version != tc.version {
			t.Errorf("SplitAPIVersion(%q) = (%q, %q), want (%q, %q)", tc.in, group, version, tc.group, tc.version)
		}
		if got := GroupFromAPIVersion(tc.in); got != tc.group {
			t.Errorf("GroupFromAPIVersion(%q) = %q, want %q", tc.in, got, tc.group)
		}
	}
}

func TestParseAPIVersion(t *testing.T) {
	for _, tc := range []struct {
		in          string
		wantGroup   string
		wantVersion string
	}{
		{in: "v1", wantGroup: "", wantVersion: "v1"},
		{in: "apps/v1", wantGroup: "apps", wantVersion: "v1"},
		{in: "gateway.networking.k8s.io/v1beta1", wantGroup: "gateway.networking.k8s.io", wantVersion: "v1beta1"},
	} {
		group, version, err := ParseAPIVersion(tc.in)
		if err != nil {
			t.Errorf("ParseAPIVersion(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if group != tc.wantGroup || version != tc.wantVersion {
			t.Errorf("ParseAPIVersion(%q) = (%q, %q), want (%q, %q)", tc.in, group, version, tc.wantGroup, tc.wantVersion)
		}
	}

	for _, in := range []string{"", "/", "/v1", "apps/", "a/b/c", "apps//v1", " v1", "v1 ", "apps/ v1", "apps /v1", "   ", "not found"} {
		_, _, err := ParseAPIVersion(in)
		if !errors.Is(err, ErrInvalidAPIVersion) {
			t.Errorf("ParseAPIVersion(%q) err = %v, want ErrInvalidAPIVersion", in, err)
		}
	}
}

func TestAPIVersionRoundTrips(t *testing.T) {
	for _, av := range []string{"v1", "apps/v1", "batch.volcano.sh/v1alpha1"} {
		if got := APIVersion(SplitAPIVersion(av)); got != av {
			t.Errorf("APIVersion(SplitAPIVersion(%q)) = %q", av, got)
		}
	}
}

func TestNormalizeGroup(t *testing.T) {
	for in, want := range map[string]string{"": "", "core": "", "apps": "apps", "cert-manager.io": "cert-manager.io"} {
		if got := NormalizeGroup(in); got != want {
			t.Errorf("NormalizeGroup(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRef(t *testing.T) {
	core := NewRef("", "Job", "ml", "train")
	volcano := NewRef("batch.volcano.sh", "Job", "ml", "train")
	if NewRef("core", "Job", "ml", "train").Key() == core.Key() {
		t.Fatal(`NewRef treated a group named "core" as the core group`)
	}
	if core.Key() == volcano.Key() {
		t.Fatalf("refs in different groups share a key: %q", core.Key())
	}
	if core.Key() != ResourceKey("", "Job", "ml", "train") {
		t.Fatalf("Ref.Key diverged from ResourceKey: %q", core.Key())
	}
	if got := volcano.String(); got != "Job.batch.volcano.sh ml/train" {
		t.Errorf("String() = %q", got)
	}
	if got := NewRef("", "Node", "", "n1").String(); got != "Node n1" {
		t.Errorf("cluster-scoped String() = %q", got)
	}
}
