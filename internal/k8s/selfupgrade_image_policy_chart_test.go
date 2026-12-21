package k8s

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/ext"
	"sigs.k8s.io/yaml"
)

// TestSelfUpgradeImagePolicyOnRadarsDeployment evaluates the image-only
// policy's rules, the way the API server does, on the Deployment the chart
// renders: a new tag or digest in the same repository passes, any other
// change is refused, and every rule answers without an error.
func TestSelfUpgradeImagePolicyOnRadarsDeployment(t *testing.T) {
	const set = "auth.mode=proxy,namespaceProtection.enabled=true,rbac.selfUpgrade=true,image.repository=ghcr.io/skyhook-io/radar,image.tag=1.25.0"
	policy := renderPolicy(t, set, "selfupgrade-image-policy.yaml")
	if !strings.HasSuffix(policy.Name, SelfUpgradeImagePolicySuffix) {
		t.Fatalf("policy %q doesn't end with %q, so the self-upgrade handler won't recognize its refusal", policy.Name, SelfUpgradeImagePolicySuffix)
	}
	var deployment map[string]any
	for _, doc := range strings.Split(renderChart(t, set)["radar/templates/deployment.yaml"], "\n---") {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			t.Fatal(err)
		}
		if obj["kind"] == "Deployment" {
			deployment = obj
		}
	}
	if deployment == nil {
		t.Fatal("no Deployment rendered")
	}

	env, err := cel.NewEnv(ext.Strings(),
		cel.Variable("object", cel.DynType), cel.Variable("oldObject", cel.DynType),
		cel.Variable("request", cel.DynType), cel.Variable("variables", cel.DynType))
	if err != nil {
		t.Fatal(err)
	}
	try := func(expr string, vars map[string]any) (any, error) {
		t.Helper()
		ast, iss := env.Compile(expr)
		if iss.Err() != nil {
			t.Fatalf("compile %q: %v", expr, iss.Err())
		}
		prg, err := env.Program(ast)
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := prg.Eval(vars)
		if err != nil {
			return nil, err
		}
		return out.Value(), nil
	}
	eval := func(expr string, vars map[string]any) any {
		t.Helper()
		out, err := try(expr, vars)
		if err != nil {
			t.Fatalf("%q errors, so failurePolicy Fail refuses: %v", expr, err)
		}
		return out
	}
	// decide runs the policy on one request. The API server evaluates a
	// variable only when a rule reads it, so a variable that errors here (on
	// a DELETE, object is null) fails the test only if a rule reaches it.
	decide := func(obj, old any, operation, subResource string) bool {
		t.Helper()
		// The API server leaves subResource out of the request when it's empty.
		request := map[string]any{
			"name": "radar", "operation": operation,
			"userInfo": map[string]any{"username": "system:serviceaccount:radar:radar"},
		}
		if subResource != "" {
			request["subResource"] = subResource
		}
		vars := map[string]any{"object": obj, "oldObject": old, "request": request}
		for _, cond := range policy.Spec.MatchConditions {
			if eval(cond.Expression, vars) != true {
				t.Fatalf("condition %s doesn't match Radar's own request", cond.Name)
			}
		}
		variables := map[string]any{}
		for _, v := range policy.Spec.Variables {
			if out, err := try(v.Expression, map[string]any{"object": obj, "oldObject": old, "request": request, "variables": variables}); err == nil {
				variables[v.Name] = out
			}
		}
		vars["variables"] = variables
		for _, v := range policy.Spec.Validations {
			if eval(v.Expression, vars) != true {
				return false
			}
		}
		return true
	}
	// admitted reports whether the policy lets Radar's ServiceAccount make
	// the change edit applies to its Deployment.
	withInit := func() map[string]any {
		base := deepCopyJSON(t, deployment)
		basePod := base["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		basePod["initContainers"] = []any{
			map[string]any{"name": "prepare", "image": "ghcr.io/skyhook-io/radar:1.24.0"},
			map[string]any{"name": "check", "image": "ghcr.io/skyhook-io/radar:1.24.0"},
		}
		meta := base["metadata"].(map[string]any)
		meta["uid"] = "0b1c2d3e"
		meta["resourceVersion"] = "100"
		meta["generation"] = 1
		meta["creationTimestamp"] = "2026-12-01T00:00:00Z"
		meta["managedFields"] = []any{map[string]any{"manager": "helm", "operation": "Apply"}}
		return base
	}
	admitted := func(edit func(pod map[string]any, radar map[string]any, spec map[string]any), editMeta ...func(meta map[string]any)) bool {
		t.Helper()
		base := withInit()
		old := deepCopyJSON(t, base)
		obj := deepCopyJSON(t, base)
		spec := obj["spec"].(map[string]any)
		pod := spec["template"].(map[string]any)["spec"].(map[string]any)
		edit(pod, pod["containers"].([]any)[0].(map[string]any), spec)
		for _, m := range editMeta {
			m(obj["metadata"].(map[string]any))
		}
		return decide(obj, old, "UPDATE", "")
	}

	for _, tt := range []struct {
		name string
		edit func(pod, radar, spec map[string]any)
		want bool
	}{
		{"no change", func(_, _, _ map[string]any) {}, true},
		{"a new tag in the same repository", func(_, c, _ map[string]any) { c["image"] = "ghcr.io/skyhook-io/radar:1.24.1" }, true},
		{"another repository", func(_, c, _ map[string]any) { c["image"] = "docker.io/evil/radar:1.24.1" }, false},
		{"a digest that is too short", func(_, c, _ map[string]any) { c["image"] = "ghcr.io/skyhook-io/radar@sha256:00" }, false},
		{"a tag hiding a path", func(_, c, _ map[string]any) { c["image"] = "ghcr.io/skyhook-io/radar:x/evil" }, false},
		{"the repository with no tag", func(_, c, _ map[string]any) { c["image"] = "ghcr.io/skyhook-io/radar" }, false},
		{"an environment variable", func(_, c, _ map[string]any) {
			c["env"] = append(c["env"].([]any), map[string]any{"name": "X", "value": "1"})
		}, false},
		{"the command", func(_, c, _ map[string]any) { c["command"] = []any{"/bin/sh"} }, false},
		{"the service account", func(p, _, _ map[string]any) { p["serviceAccountName"] = "default" }, false},
		{"a hostPath volume", func(p, _, _ map[string]any) {
			p["volumes"] = append(p["volumes"].([]any), map[string]any{"name": "h", "hostPath": map[string]any{"path": "/"}})
		}, false},
		{"another container", func(p, _, _ map[string]any) {
			p["containers"] = append(p["containers"].([]any), map[string]any{"name": "x", "image": "busybox"})
		}, false},
		{"an init container", func(p, _, _ map[string]any) {
			p["initContainers"] = []any{map[string]any{"name": "x", "image": "busybox"}}
		}, false},
		{"host networking", func(p, _, _ map[string]any) { p["hostNetwork"] = true }, false},
		{"the replica count", func(_, _, s map[string]any) { s["replicas"] = 3 }, false},
		{"a new tag on an init container", func(p, _, _ map[string]any) {
			p["initContainers"].([]any)[0].(map[string]any)["image"] = "ghcr.io/skyhook-io/radar:1.24.1"
		}, true},
		{"init containers reordered", func(p, _, _ map[string]any) {
			i := p["initContainers"].([]any)
			p["initContainers"] = []any{i[1], i[0]}
		}, false},
		{"an empty tag", func(_, c, _ map[string]any) { c["image"] = "ghcr.io/skyhook-io/radar:" }, false},
		{"a tag with another colon", func(_, c, _ map[string]any) { c["image"] = "ghcr.io/skyhook-io/radar:a:b" }, false},
		{"the pod template's labels", func(_, _, s map[string]any) {
			tm := s["template"].(map[string]any)["metadata"].(map[string]any)
			tm["labels"].(map[string]any)["x"] = "y"
		}, false},
		{"the pod template's annotations", func(_, _, s map[string]any) {
			s["template"].(map[string]any)["metadata"].(map[string]any)["annotations"] = map[string]any{"kubectl.kubernetes.io/default-container": "x"}
		}, false},
		{"an ephemeral container", func(p, _, _ map[string]any) {
			p["ephemeralContainers"] = []any{map[string]any{"name": "x", "image": "busybox"}}
		}, false},
		{"a field Deployments don't have yet", func(_, _, s map[string]any) { s["futureField"] = true }, false},
		{"a new tag and the pod template's annotations", func(_, c, s map[string]any) {
			c["image"] = "ghcr.io/skyhook-io/radar:1.24.1"
			s["template"].(map[string]any)["metadata"].(map[string]any)["annotations"] = map[string]any{"x": "y"}
		}, false},
		{"a new tag and an environment variable", func(_, c, _ map[string]any) {
			c["image"] = "ghcr.io/skyhook-io/radar:1.24.2"
			c["env"] = append(c["env"].([]any), map[string]any{"name": "X", "value": "1"})
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := admitted(tt.edit); got != tt.want {
				t.Fatalf("admitted = %v, want %v", got, tt.want)
			}
		})
	}

	none := func(_, _, _ map[string]any) {}
	for _, tt := range []struct {
		name string
		meta func(meta map[string]any)
		want bool
	}{
		{"a rollback request", func(m map[string]any) {
			m["annotations"] = map[string]any{"deprecated.deployment.rollback.to": "1"}
		}, false},
		{"another annotation", func(m map[string]any) { m["annotations"] = map[string]any{"x": "y"} }, false},
		{"Helm's release annotations", func(m map[string]any) {
			m["annotations"] = map[string]any{"meta.helm.sh/release-name": "radar", "meta.helm.sh/release-namespace": "radar"}
		}, true},
		{"Helm's release annotation naming another release", func(m map[string]any) {
			m["annotations"] = map[string]any{"meta.helm.sh/release-name": "other"}
		}, false},
		{"another meta.helm.sh annotation", func(m map[string]any) {
			m["annotations"] = map[string]any{"meta.helm.sh/x": "y"}
		}, false},
		{"a label", func(m map[string]any) { m["labels"].(map[string]any)["x"] = "y" }, false},
		{"a finalizer", func(m map[string]any) { m["finalizers"] = []any{"example.com/hold"} }, false},
		{"an owner reference added", func(m map[string]any) {
			m["ownerReferences"] = []any{map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": "gone", "uid": "dead"}}
		}, false},
		{"an unknown metadata field", func(m map[string]any) { m["futureMeta"] = "x" }, false},
		{"the fields the API server sets", func(m map[string]any) {
			m["resourceVersion"] = "101"
			m["generation"] = 2
			m["managedFields"] = []any{map[string]any{"manager": "radar", "operation": "Apply"}}
		}, true},
	} {
		t.Run("metadata: "+tt.name, func(t *testing.T) {
			if got := admitted(none, tt.meta); got != tt.want {
				t.Fatalf("admitted = %v, want %v", got, tt.want)
			}
		})
	}

	// A Deployment that already has an owner: changing or removing it is
	// refused, and a tag upgrade still passes.
	owned := func(edit func(meta, radar map[string]any)) bool {
		t.Helper()
		base := withInit()
		base["metadata"].(map[string]any)["ownerReferences"] = []any{
			map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": "owner", "uid": "1111"},
		}
		old := deepCopyJSON(t, base)
		obj := deepCopyJSON(t, base)
		radar := obj["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		edit(obj["metadata"].(map[string]any), radar)
		return decide(obj, old, "UPDATE", "")
	}
	for _, tt := range []struct {
		name string
		edit func(meta, radar map[string]any)
		want bool
	}{
		{"a new tag", func(_, c map[string]any) { c["image"] = "ghcr.io/skyhook-io/radar:1.24.1" }, true},
		{"the owner changed", func(m, _ map[string]any) {
			m["ownerReferences"].([]any)[0].(map[string]any)["uid"] = "dead"
		}, false},
		{"the owner removed", func(m, _ map[string]any) { delete(m, "ownerReferences") }, false},
	} {
		t.Run("owned: "+tt.name, func(t *testing.T) {
			if got := owned(tt.edit); got != tt.want {
				t.Fatalf("admitted = %v, want %v", got, tt.want)
			}
		})
	}

	// Image forms, from a tag-pinned, a digest-pinned and a mirrored image.
	// image sets the Radar container's image before and after the change.
	image := func(from, to string) bool {
		t.Helper()
		base := withInit()
		base["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = from
		old := deepCopyJSON(t, base)
		obj := deepCopyJSON(t, base)
		obj["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)["image"] = to
		return decide(obj, old, "UPDATE", "")
	}
	const (
		repo   = "ghcr.io/skyhook-io/radar"
		mirror = "mirror.corp:5000/radar"
		d1     = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		d2     = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)
	for _, tt := range []struct {
		from, to string
		want     bool
	}{
		// From a tag.
		{repo + ":1.24.0", repo + "@" + d1, true},
		{repo + ":1.24.0", repo + ":1.24.1@" + d1, true},
		{repo + ":1.24.0", repo + "@sha512:" + strings.Repeat("ab", 64), false},
		{repo + ":1.24.0", repo + "@sha256:" + strings.Repeat("a", 63), false},
		{repo + ":1.24.0", repo + "@sha256:" + strings.Repeat("a", 65), false},
		{repo + ":1.24.0", repo + "@" + strings.ToUpper(d1[:7]) + strings.ToUpper(d1[7:]), false},
		{repo + ":1.24.0", repo + "@sha256:" + strings.ToUpper(d1[7:]), false},
		{repo + ":1.24.0", repo + "@sha256:", false},
		{repo + ":1.24.0", repo + "@", false},
		{repo + ":1.24.0", repo + "@" + d1 + "@" + d2, false},
		{repo + ":1.24.0", repo + ":1.24.1@", false},
		{repo + ":1.24.0", repo + ":a:b@" + d1, false},
		{repo + ":1.24.0", repo + "@" + d1 + ":1.24.1", false},
		{repo + ":1.24.0", "docker.io/evil/radar@" + d1, false},
		{repo + ":1.24.0", repo + "-evil@" + d1, false},
		{repo + ":1.24.0", repo + "/evil:1.24.1", false},
		// From a digest.
		{repo + "@" + d1, repo + "@" + d2, true},
		{repo + "@" + d1, repo + ":1.24.1", true},
		{repo + "@" + d1, repo + ":1.24.1@" + d2, true},
		{repo + ":1.24.0@" + d1, repo + "@" + d2, true},
		{repo + ":1.24.0@" + d1, repo + ":1.24.1", true},
		{repo + "@" + d1, "docker.io/evil/radar@" + d2, false},
		{repo + "@" + d1, repo + "@sha256:", false},
		// A mirror whose host has a port.
		{mirror + ":1.24.0", mirror + ":1.24.1", true},
		{mirror + ":1.24.0", mirror + "@" + d1, true},
		{mirror + ":1.24.0", mirror + ":1.24.1@" + d1, true},
		{mirror + "@" + d1, mirror + ":1.24.1", true},
		{mirror, mirror + ":1.24.1", true},
		{mirror, "mirror.corp:5000/other:1.24.1", false},
		{mirror + ":1.24.0", "mirror.corp:5001/radar:1.24.1", false},
		{mirror + ":1.24.0", "mirror.corp/radar:1.24.1", false},
		{mirror + ":1.24.0", mirror + ":1.24.1:x", false},
		{mirror + ":1.24.0", repo + ":1.24.1", false},
	} {
		t.Run("image: "+tt.from+" to "+tt.to, func(t *testing.T) {
			if got := image(tt.from, tt.to); got != tt.want {
				t.Fatalf("admitted = %v, want %v", got, tt.want)
			}
		})
	}
	t.Run("a digest on an init container", func(t *testing.T) {
		if !admitted(func(p, _, _ map[string]any) {
			p["initContainers"].([]any)[1].(map[string]any)["image"] = repo + "@" + d1
		}) {
			t.Fatal("refused, want admitted")
		}
	})

	// Requests other rules could grant Radar's ServiceAccount.
	scale := map[string]any{"apiVersion": "autoscaling/v1", "kind": "Scale", "spec": map[string]any{"replicas": 0}}
	for _, tt := range []struct {
		name             string
		obj, old         any
		operation, subRe string
	}{
		{"deleting the Deployment", nil, withInit(), "DELETE", ""},
		{"scaling it", scale, scale, "UPDATE", "scale"},
		{"changing its status", withInit(), withInit(), "UPDATE", "status"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if decide(tt.obj, tt.old, tt.operation, tt.subRe) {
				t.Fatal("admitted, want refused")
			}
		})
	}
}

func deepCopyJSON(t *testing.T, in map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
