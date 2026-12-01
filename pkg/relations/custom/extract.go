package custom

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/util/jsonpath"

	"github.com/skyhook-io/radar/pkg/relations"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// projections are what each edge type fills, read in declaration direction
// (the rule's source declares, its target is declared). configures runs from
// the declared object to the declaring one, as a ConfigMap configures the Pod
// that mounts it.
var projections = map[string]struct {
	reverse               bool
	references, referrers []string
}{
	EdgeUses:       {false, []string{"Dependencies"}, []string{"Dependents"}},
	EdgeConfigures: {true, []string{"ConfigRefs"}, []string{"Consumers"}},
	EdgeManages:    {false, []string{"Manages"}, []string{"Managers"}},
	EdgeExposes:    {false, []string{"Backends"}, []string{"RoutedFrom"}},
	EdgeRoutesTo:   {false, []string{"Backends"}, []string{"RoutedFrom"}},
}

// compile turns one validated rule into a relation family.
func compile(r Rule) (*relations.Family, error) {
	expr := "{" + r.Ref.Path + "}"
	if err := jsonpath.New(r.Name).AllowMissingKeys(true).Parse(expr); err != nil {
		return nil, err
	}
	// A parsed JSONPath keeps walk state, so one is never shared between
	// concurrent evaluations.
	pool := &sync.Pool{New: func() any {
		p := jsonpath.New(r.Name).AllowMissingKeys(true)
		_ = p.Parse(expr)
		return p
	}}
	p := projections[edgeOf(r)]
	var gks []resourceid.GroupKind
	for _, t := range targets(r) {
		gks = append(gks, t.resourceID())
	}
	x := &extractor{rule: r, pool: pool, path: declarationPath(r.Ref.Path)}
	return &relations.Family{
		Name: FamilyPrefix + r.Name,
		Projection: relations.Disposition{Rules: []relations.ProjectionRule{{
			Edge: edgeOf(r), Reverse: p.reverse, Label: r.Label,
			ReferenceFields: p.references, ReferrerFields: p.referrers,
		}}},
		Sources:        []relations.Source{{Kind: r.Source.resourceID()}},
		Targets:        gks,
		CrossNamespace: r.Ref.CrossNamespace,
		ScanRationale:  "a user-declared rule; its sources are few and indexing them per rule edit would leak indexes client-go cannot remove",
		Declared:       x.declared,
	}, nil
}

// declarationPath spells a rule's path the way family declarations do:
// without the leading dot, with [] for each list.
func declarationPath(path string) string {
	return strings.ReplaceAll(strings.TrimPrefix(path, "."), "[*]", "[]")
}

type extractor struct {
	rule Rule
	pool *sync.Pool
	path string
}

var errTooManyTargets = fmt.Errorf("names more than %d targets", MaxTargetsPerObject)

func (x *extractor) declared(obj runtime.Object, visit func(relations.Declaration)) error {
	content, namespace, err := objectContent(obj)
	if err != nil {
		return err
	}
	p := x.pool.Get().(*jsonpath.JSONPath)
	results, err := p.FindResults(content)
	if err != nil {
		// An evaluator that failed part-way may keep walk state; drop it.
		return fmt.Errorf("rule %s: %w", x.rule.Name, err)
	}
	x.pool.Put(p)
	var errs []error
	count := 0
	emit := func(v any) {
		ref, ok, err := x.resolve(v, namespace)
		if err != nil {
			errs = append(errs, err)
			return
		}
		if !ok {
			return
		}
		if count++; count > MaxTargetsPerObject {
			if count == MaxTargetsPerObject+1 {
				errs = append(errs, errTooManyTargets)
			}
			return
		}
		visit(relations.Declaration{Target: ref, Path: x.path})
	}
	for _, set := range results {
		for _, rv := range set {
			v := unwrap(rv)
			if list, ok := v.([]any); ok {
				for _, item := range list {
					emit(item)
				}
				continue
			}
			emit(v)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("rule %s: %w", x.rule.Name, errors.Join(errs...))
	}
	return nil
}

func objectContent(obj runtime.Object) (map[string]any, string, error) {
	if u, ok := obj.(*unstructured.Unstructured); ok {
		return u.Object, u.GetNamespace(), nil
	}
	accessor, err := apimeta.Accessor(obj)
	if err != nil {
		return nil, "", err
	}
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		return nil, "", err
	}
	return content, accessor.GetNamespace(), nil
}

func unwrap(rv reflect.Value) any {
	for rv.IsValid() && rv.Kind() == reflect.Interface {
		rv = rv.Elem()
	}
	if !rv.IsValid() {
		return nil
	}
	return rv.Interface()
}

// resolve reads one value as a reference. ok is false for a value that names
// nothing this rule covers: empty, null, or an object naming a kind outside
// the rule's targets.
func (x *extractor) resolve(v any, sourceNamespace string) (resourceid.Ref, bool, error) {
	ref := x.rule.Ref
	switch val := v.(type) {
	case nil:
		return resourceid.Ref{}, false, nil
	case string:
		if val == "" {
			return resourceid.Ref{}, false, nil
		}
		if ref.Target == nil {
			return resourceid.Ref{}, false, fmt.Errorf("value %q is a string, but this rule's targets are read from objects naming their kind", val)
		}
		namespace, name := "", val
		if ref.Format == FormatNamespaceName {
			if ns, n, found := strings.Cut(val, "/"); found {
				if ns == "" {
					return resourceid.Ref{}, false, fmt.Errorf("value %q has an empty namespace", val)
				}
				namespace, name = ns, n
			}
		}
		if name == "" || strings.Contains(name, "/") {
			return resourceid.Ref{}, false, fmt.Errorf("value %q is not a %s", val, formatName(ref.Format))
		}
		return x.place(*ref.Target, namespace, name, sourceNamespace)
	case map[string]any:
		fields := ref.Fields
		if fields == nil {
			fields = &Fields{}
		}
		name := stringField(val, fields.Name, "name")
		if name == "" {
			return resourceid.Ref{}, false, nil
		}
		namespace := stringField(val, fields.Namespace, "namespace")
		if ref.Target != nil {
			return x.place(*ref.Target, namespace, name, sourceNamespace)
		}
		t, ok, err := x.pick(val, fields)
		if err != nil || !ok {
			return resourceid.Ref{}, false, err
		}
		return x.place(t, namespace, name, sourceNamespace)
	default:
		return resourceid.Ref{}, false, fmt.Errorf("value of type %T is neither a name nor an object", v)
	}
}

// pick finds the target an object value names by its own kind. A value
// without a group names the kind's built-in group when that is listed, or the
// only listed target of that kind; otherwise it is ambiguous.
func (x *extractor) pick(val map[string]any, fields *Fields) (Target, bool, error) {
	kind := stringField(val, fields.Kind, "kind")
	if kind == "" {
		return Target{}, false, errors.New("object value has no kind")
	}
	group, hasGroup := "", false
	if g, ok := val[fieldName(fields.Group, "group")].(string); ok && (g != "" || stringField(val, fields.APIVersion, "apiVersion") == "") {
		group, hasGroup = g, true
	} else if av := stringField(val, fields.APIVersion, "apiVersion"); av != "" {
		group, hasGroup = resourceid.GroupFromAPIVersion(av), true
	}
	var matches []Target
	for _, t := range x.rule.Ref.Targets {
		if t.Kind == kind && (!hasGroup || t.Group == group) {
			matches = append(matches, t)
		}
	}
	if hasGroup || len(matches) <= 1 {
		if len(matches) == 0 {
			return Target{}, false, nil
		}
		return matches[0], true, nil
	}
	if builtin, ok := resourceid.BuiltinGroup(kind); ok {
		for _, t := range matches {
			if t.Group == builtin {
				return t, true, nil
			}
		}
	}
	return Target{}, false, fmt.Errorf("object value names kind %s without a group, and the rule lists it in several groups", kind)
}

func (x *extractor) place(t Target, namespace, name, sourceNamespace string) (resourceid.Ref, bool, error) {
	if t.clusterScoped() {
		return resourceid.NewRef(t.Group, t.Kind, "", name), true, nil
	}
	if namespace == "" {
		namespace = sourceNamespace
	}
	if namespace == "" {
		return resourceid.Ref{}, false, fmt.Errorf("%s %s is namespaced, but the value names no namespace and its source has none", t.Kind, name)
	}
	if namespace != sourceNamespace && !x.rule.Ref.CrossNamespace {
		if sourceNamespace == "" {
			return resourceid.Ref{}, false, fmt.Errorf("%s %s/%s is namespaced and its source is cluster-scoped; the rule needs crossNamespace", t.Kind, namespace, name)
		}
		return resourceid.Ref{}, false, fmt.Errorf("%s %s/%s is in another namespace, and the rule does not set crossNamespace", t.Kind, namespace, name)
	}
	return resourceid.NewRef(t.Group, t.Kind, namespace, name), true, nil
}

func fieldName(override, def string) string {
	if override != "" {
		return override
	}
	return def
}

func stringField(val map[string]any, override, def string) string {
	s, _ := val[fieldName(override, def)].(string)
	return s
}

func formatName(format string) string {
	if format == FormatNamespaceName {
		return `"namespace/name"`
	}
	return "name"
}
