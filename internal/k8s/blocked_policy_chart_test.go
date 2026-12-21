package k8s

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/cel-go/cel"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/engine"
	"helm.sh/helm/v3/pkg/strvals"
	admissionv1 "k8s.io/api/admissionregistration/v1"
	"sigs.k8s.io/yaml"
)

// renderChart renders the chart with the given --set values on Kubernetes
// 1.36, as Helm installs it, and returns every template's output.
func renderChart(t *testing.T, set string) map[string]string {
	t.Helper()
	chart, err := loader.Load(filepath.Join("..", "..", "deploy", "helm", "radar"))
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]interface{}{}
	if err := strvals.ParseInto(set, values); err != nil {
		t.Fatal(err)
	}
	caps := chartutil.DefaultCapabilities.Copy()
	caps.KubeVersion = chartutil.KubeVersion{Version: "v1.36.4", Major: "1", Minor: "36"}
	renderValues, err := chartutil.ToRenderValues(chart, values,
		chartutil.ReleaseOptions{Name: "radar", Namespace: "radar", IsInstall: true}, caps)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := engine.Render(chart, renderValues)
	if err != nil {
		t.Fatal(err)
	}
	return rendered
}

// renderPolicy returns the ValidatingAdmissionPolicy in one template.
func renderPolicy(t *testing.T, set, template string) admissionv1.ValidatingAdmissionPolicy {
	t.Helper()
	for _, doc := range strings.Split(renderChart(t, set)["radar/templates/"+template], "\n---") {
		var policy admissionv1.ValidatingAdmissionPolicy
		if err := yaml.Unmarshal([]byte(doc), &policy); err != nil {
			t.Fatal(err)
		}
		if policy.Kind == "ValidatingAdmissionPolicy" {
			return policy
		}
	}
	t.Fatalf("no ValidatingAdmissionPolicy rendered in %s", template)
	return admissionv1.ValidatingAdmissionPolicy{}
}

// renderBlockedPolicy renders namespaceProtection's ValidatingAdmissionPolicy with
// the given --set overrides added to blocking on.
func renderBlockedPolicy(t *testing.T, overrides string) admissionv1.ValidatingAdmissionPolicy {
	t.Helper()
	set := "auth.mode=proxy,namespaceProtection.enabled=true,namespaceProtection.admissionPolicy=true,namespaceProtection.additionalNamespaces={kube-system}"
	if overrides != "" {
		set += "," + overrides
	}
	return renderPolicy(t, set, "namespace-protection-policy.yaml")
}

// TestBlockedPolicyResourceRulesPassAPIValidation applies the API server's
// rule for admission resource lists (validateResources in
// k8s.io/kubernetes/pkg/apis/admissionregistration/validation): "*/*" must
// stand alone, "*" rules out every other top-level resource, and no entry
// repeats. The API server rejects the policy otherwise, and helm template
// alone doesn't catch it.
func TestBlockedPolicyResourceRulesPassAPIValidation(t *testing.T) {
	policy := renderBlockedPolicy(t, "")
	rules := append([]admissionv1.NamedRuleWithOperations{}, policy.Spec.MatchConstraints.ResourceRules...)
	rules = append(rules, policy.Spec.MatchConstraints.ExcludeResourceRules...)
	if len(policy.Spec.MatchConstraints.ResourceRules) == 0 {
		t.Fatal("policy has no resource rules")
	}
	for _, rule := range rules {
		resources := rule.Resources
		if len(resources) == 0 {
			t.Fatalf("rule %+v has no resources", rule)
		}
		if slices.Contains(resources, "*/*") && len(resources) > 1 {
			t.Fatalf("resources %q: if '*/*' is present, must not specify other resources", resources)
		}
		seen := map[string]bool{}
		hasStar := slices.Contains(resources, "*")
		for _, r := range resources {
			if seen[r] {
				t.Fatalf("resources %q: %q repeats", resources, r)
			}
			seen[r] = true
			if hasStar && r != "*" && !strings.Contains(r, "/") {
				t.Fatalf("resources %q: if '*' is present, must not specify other resources without subresources", resources)
			}
		}
	}
}

// TestBlockedPolicyCELOnRealRequestShapes evaluates the policy's match
// conditions and message the way the API server does, on request shapes it
// sends. A cluster-scoped request has no namespace field at all, so reading
// request.namespace there is an error, and with failurePolicy Fail an error
// refuses the request.
func TestBlockedPolicyCELOnRealRequestShapes(t *testing.T) {
	policy := renderBlockedPolicy(t, "namespaceProtection.exemptGroups={radar:owner}")
	env, err := cel.NewEnv(cel.Variable("request", cel.DynType))
	if err != nil {
		t.Fatal(err)
	}
	eval := func(expr string, request map[string]any) (any, error) {
		ast, iss := env.Compile(expr)
		if iss.Err() != nil {
			t.Fatalf("compile %q: %v", expr, iss.Err())
		}
		prg, err := env.Program(ast)
		if err != nil {
			t.Fatal(err)
		}
		out, _, err := prg.Eval(map[string]any{"request": request})
		if err != nil {
			return nil, err
		}
		return out.Value(), nil
	}
	member := []any{"radar:member", "radar:through-radar", "system:authenticated"}
	tests := []struct {
		name    string
		request map[string]any
		matches bool
	}{
		{"member creates a Pod in Radar's namespace", map[string]any{
			"namespace": "radar", "name": "p", "userInfo": map[string]any{"groups": member},
			"resource": map[string]any{"group": "", "resource": "pods"}}, true},
		{"member evicts a Pod in Radar's namespace", map[string]any{
			"namespace": "radar", "name": "radar-0", "subResource": "eviction", "userInfo": map[string]any{"groups": member},
			"resource": map[string]any{"group": "", "resource": "pods"}}, true},
		{"member deletes the radar Namespace", map[string]any{
			"name": "radar", "userInfo": map[string]any{"groups": member},
			"resource": map[string]any{"group": "", "resource": "namespaces"}}, true},
		{"member creates a ClusterRole", map[string]any{
			"name": "x", "userInfo": map[string]any{"groups": member},
			"resource": map[string]any{"group": "rbac.authorization.k8s.io", "resource": "clusterroles"}}, false},
		{"member cordons a Node", map[string]any{
			"name": "node-1", "userInfo": map[string]any{"groups": member},
			"resource": map[string]any{"group": "", "resource": "nodes"}}, false},
		{"owner creates a Pod in Radar's namespace", map[string]any{
			"namespace": "radar", "name": "p", "userInfo": map[string]any{"groups": []any{"radar:owner", "radar:through-radar"}},
			"resource": map[string]any{"group": "", "resource": "pods"}}, false},
		{"Helm without the marker", map[string]any{
			"namespace": "radar", "name": "p", "userInfo": map[string]any{"groups": []any{"system:masters"}},
			"resource": map[string]any{"group": "", "resource": "pods"}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			matched := true
			for _, cond := range policy.Spec.MatchConditions {
				out, err := eval(cond.Expression, tt.request)
				if err != nil {
					t.Fatalf("condition %s errors, so failurePolicy Fail refuses: %v", cond.Name, err)
				}
				if out != true {
					matched = false
					break
				}
			}
			if matched != tt.matches {
				t.Fatalf("matched = %v, want %v", matched, tt.matches)
			}
			if !matched {
				return
			}
			for _, v := range policy.Spec.Validations {
				msg, err := eval(v.MessageExpression, tt.request)
				if err != nil {
					t.Fatalf("message errors: %v", err)
				}
				if s, _ := msg.(string); !strings.Contains(s, "radar") {
					t.Fatalf("message %q doesn't name the namespace", s)
				}
			}
		})
	}
}
