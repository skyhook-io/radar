package kargo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stypes "k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

const actionNS = "shop"

func actionStage(t *testing.T, name, holds string, upstream ...string) *unstructured.Unstructured {
	t.Helper()
	u := parse(t, `
apiVersion: kargo.akuity.io/v1alpha1
kind: Stage
metadata: {namespace: shop}
spec:
  promotionTemplate:
    spec:
      steps: [{uses: git-clone}]
status: {}
`)
	u.SetName(name)
	u.SetGeneration(3)
	u.SetUID(k8stypes.UID(name + "-uid"))
	sources := map[string]any{"direct": len(upstream) == 0}
	if len(upstream) > 0 {
		stages := make([]any, len(upstream))
		for i, s := range upstream {
			stages[i] = s
		}
		sources["stages"] = stages
	}
	set(t, u, []any{map[string]any{"origin": map[string]any{"kind": "Warehouse", "name": "shop"}, "sources": sources}}, "spec", "requestedFreight")
	if holds != "" {
		set(t, u, []any{map[string]any{"items": map[string]any{"Warehouse/shop": map[string]any{
			"name": holds, "origin": map[string]any{"kind": "Warehouse", "name": "shop"},
		}}}}, "status", "freightHistory")
	}
	return u
}

func actionPromotion(t *testing.T, name, stage, phase string) *unstructured.Unstructured {
	t.Helper()
	u := parse(t, `
apiVersion: kargo.akuity.io/v1alpha1
kind: Promotion
metadata: {namespace: shop}
`)
	u.SetName(name)
	set(t, u, stage, "spec", "stage")
	set(t, u, "new", "spec", "freight")
	if phase != "" {
		set(t, u, phase, "status", "phase")
	}
	return u
}

// actionWorld: uat holds "new" (verified there), prod holds "old" with
// auto-promotion off, so prod's waiting version is "new".
type actionWorld struct {
	prod, uat *unstructured.Unstructured
	freight   []*unstructured.Unstructured
	promos    []*unstructured.Unstructured
}

func newActionWorld(t *testing.T) *actionWorld {
	t.Helper()
	newF := lagFreight(t, "new", 10, verified("uat"))
	newF.SetNamespace(actionNS)
	newF.SetLabels(map[string]string{AliasLabel: "singing-octopus"})
	oldF := lagFreight(t, "old", 8, verified("uat"))
	oldF.SetNamespace(actionNS)
	return &actionWorld{
		prod:    actionStage(t, "prod", "old", "uat"),
		uat:     actionStage(t, "uat", "new"),
		freight: []*unstructured.Unstructured{newF, oldF},
	}
}

func (w *actionWorld) client(t *testing.T) *dynamicfake.FakeDynamicClient {
	t.Helper()
	objs := []runtime.Object{w.prod, w.uat}
	for _, f := range w.freight {
		objs = append(objs, f)
	}
	for _, p := range w.promos {
		objs = append(objs, p)
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		StageGVR: "StageList", FreightGVR: "FreightList", PromotionGVR: "PromotionList",
	}, objs...)
}

// admit plays Kargo's mutating webhook: it names the Promotion and, when
// hold is set, stamps the auto-promotion hold.
func admit(client *dynamicfake.FakeDynamicClient, hold bool, created *[]*unstructured.Unstructured) {
	client.PrependReactor("create", "promotions", func(action clienttesting.Action) (bool, runtime.Object, error) {
		obj := action.(clienttesting.CreateAction).GetObject().(*unstructured.Unstructured).DeepCopy()
		*created = append(*created, obj.DeepCopy())
		obj.SetName("prod.01abc.c9e2bdd")
		if hold {
			obj.SetAnnotations(map[string]string{AutoPromotionHoldAnnotation: "Warehouse/shop"})
		}
		return true, obj, nil
	})
}

func reviewOf(t *testing.T, f StageFacts) PromoteReview {
	t.Helper()
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	r, err := DecodePromoteReview(raw)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func stageTarget(t *testing.T, client *dynamicfake.FakeDynamicClient, name string) StageTarget {
	t.Helper()
	snap, err := ReadProject(context.Background(), client, actionNS, now)
	if err != nil {
		t.Fatal(err)
	}
	target, ok := snap.Stage(name)
	if !ok {
		t.Fatalf("no stage %s", name)
	}
	return target
}

func refusalCode(err error) string {
	var r *Refusal
	if errors.As(err, &r) {
		return r.Code
	}
	return ""
}

func TestPromoteCreatesWhatKargosAPICreates(t *testing.T) {
	w := newActionWorld(t)
	client := w.client(t)
	var created []*unstructured.Unstructured
	admit(client, true, &created)
	target := stageTarget(t, client, "prod")
	if target.Guard != "" || target.UID != "prod-uid" || target.Facts.Generation != 3 || !slices.Equal(target.Facts.Current, []string{"old"}) || len(target.Facts.Waiting) != 1 || target.Facts.Waiting[0] != (WaitingFact{Origin: "shop", Freight: "new", Promotable: true}) {
		t.Fatalf("prod target = %+v", target)
	}
	res, err := Promote(context.Background(), client, actionNS, "prod", target.UID, reviewOf(t, target.Facts), "new", now)
	if err != nil {
		t.Fatal(err)
	}
	if res.Promotion != "prod.01abc.c9e2bdd" || res.Freight != "new" || !res.AutoPromotionPaused {
		t.Fatalf("result = %+v", res)
	}
	if len(created) != 1 {
		t.Fatalf("created %d promotions", len(created))
	}
	p := created[0]
	spec, _, _ := unstructured.NestedMap(p.Object, "spec")
	if p.GetGenerateName() != "promo-" || p.GetNamespace() != actionNS || len(spec) != 2 || spec["stage"] != "prod" || spec["freight"] != "new" {
		t.Fatalf("promotion sent = %v", p.Object)
	}
}

func TestPromoteReportsNoHoldWhenKargoStampedNone(t *testing.T) {
	w := newActionWorld(t)
	client := w.client(t)
	var created []*unstructured.Unstructured
	admit(client, false, &created)
	target := stageTarget(t, client, "prod")
	res, err := Promote(context.Background(), client, actionNS, "prod", target.UID, reviewOf(t, target.Facts), "new", now)
	if err != nil || res.AutoPromotionPaused {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
}

func TestPromoteRefusesAStaleReview(t *testing.T) {
	for _, tc := range []struct {
		name   string
		review func(f *StageFacts, uid *string)
		world  func(t *testing.T, w *actionWorld)
	}{
		{name: "stage recreated", review: func(_ *StageFacts, uid *string) { *uid = "other" }},
		{name: "settings changed", review: func(f *StageFacts, _ *string) { f.Generation = 2 }},
		{name: "holds another version", review: func(f *StageFacts, _ *string) { f.Current = []string{"older"} }},
		{name: "a promotion finished", review: func(f *StageFacts, _ *string) { f.LastPromotion = "prod.00" }},
		{name: "someone queued a promotion", world: func(t *testing.T, w *actionWorld) {
			w.promos = append(w.promos, actionPromotion(t, "prod.02", "prod", "Pending"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newActionWorld(t)
			client := w.client(t)
			target := stageTarget(t, client, "prod")
			facts, uid := target.Facts, target.UID
			if tc.review != nil {
				tc.review(&facts, &uid)
			}
			if tc.world != nil {
				tc.world(t, w)
				client = w.client(t)
			}
			var created []*unstructured.Unstructured
			admit(client, false, &created)
			_, err := Promote(context.Background(), client, actionNS, "prod", uid, reviewOf(t, facts), "new", now)
			var r *Refusal
			if !errors.As(err, &r) || r.Code != RefusalChanged || r.Current == nil {
				t.Fatalf("err = %v, want a changed refusal with current facts", err)
			}
			if len(created) != 0 {
				t.Fatal("wrote after a stale review")
			}
		})
	}
}

func TestPromoteIgnoresFinishedPromotionsOfTheStage(t *testing.T) {
	w := newActionWorld(t)
	w.promos = []*unstructured.Unstructured{actionPromotion(t, "prod.00", "prod", "Succeeded"), actionPromotion(t, "uat.05", "uat", "Running")}
	client := w.client(t)
	target := stageTarget(t, client, "prod")
	if len(target.Facts.OpenPromotions) != 0 || !target.Facts.Waiting[0].Promotable {
		t.Fatalf("facts = %+v", target.Facts)
	}
}

func TestStageNotPromotable(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(t *testing.T, w *actionWorld)
		guard string
	}{
		{name: "promotion running", edit: func(t *testing.T, w *actionWorld) {
			set(t, w.prod, map[string]any{"name": "prod.01", "freight": map[string]any{"name": "new"}}, "status", "currentPromotion")
		}, guard: "A promotion to prod is running."},
		{name: "promotion queued", edit: func(t *testing.T, w *actionWorld) {
			w.promos = append(w.promos, actionPromotion(t, "prod.02", "prod", ""))
		}, guard: "A promotion to prod is waiting to start."},
		{name: "no steps", edit: func(t *testing.T, w *actionWorld) {
			unstructured.RemoveNestedField(w.prod.Object, "spec", "promotionTemplate")
		}, guard: "prod has no promotion steps, so Kargo moves versions through it on its own."},
		{name: "selects targets", edit: func(t *testing.T, w *actionWorld) {
			set(t, w.prod, map[string]any{"selector": map[string]any{}}, "spec", "targets")
		}, guard: "prod promotes to several targets, which Radar doesn't do. Promote it in Kargo."},
		{name: "not verified upstream", edit: func(t *testing.T, w *actionWorld) {
			unstructured.RemoveNestedField(w.freight[0].Object, "status")
		}, guard: "Nothing is waiting to be promoted to prod."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newActionWorld(t)
			tc.edit(t, w)
			client := w.client(t)
			target := stageTarget(t, client, "prod")
			if target.Guard != tc.guard || slices.ContainsFunc(target.Facts.Waiting, func(f WaitingFact) bool { return f.Promotable }) {
				t.Fatalf("target = %+v, want guard %q and nothing promotable", target, tc.guard)
			}
			var created []*unstructured.Unstructured
			admit(client, false, &created)
			// A forced request that claims the version was offered.
			_, err := Promote(context.Background(), client, actionNS, "prod", target.UID, reviewOf(t, offering(target.Facts, "new")), "new", now)
			if code := refusalCode(err); code != RefusalBlocked && code != RefusalNotAvailable {
				t.Fatalf("err = %v, want blocked or not available", err)
			}
			if len(created) != 0 {
				t.Fatal("wrote a Promotion Radar should refuse")
			}
		})
	}
}

func TestUnreadableFreightIsNeitherOfferedNorPromoted(t *testing.T) {
	w := newActionWorld(t)
	client := w.client(t)
	client.PrependReactor("list", "freights", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: Group, Resource: "freights"}, "", errors.New("denied"))
	})
	var created []*unstructured.Unstructured
	admit(client, false, &created)
	target := stageTarget(t, client, "prod")
	if len(target.Facts.Waiting) != 1 || target.Facts.Waiting[0].Promotable {
		t.Fatalf("waiting = %+v, want the version listed but not promotable", target.Facts.Waiting)
	}
	_, err := Promote(context.Background(), client, actionNS, "prod", target.UID, reviewOf(t, offering(target.Facts, "new")), "new", now)
	if refusalCode(err) != RefusalBlocked || len(created) != 0 {
		t.Fatalf("err = %v, created %d: Radar can't check availability, so it must not promote", err, len(created))
	}
}

// offering returns facts that claim freight was offered as promotable, as a
// forced request would send.
func offering(f StageFacts, freight string) StageFacts {
	f.Waiting = []WaitingFact{{Origin: "shop", Freight: freight, Promotable: true}}
	return f
}

func TestPromoteOnlyTheVersionTheReviewOffered(t *testing.T) {
	w := newActionWorld(t)
	older := lagFreight(t, "older", 6, verified("uat"))
	older.SetNamespace(actionNS)
	w.freight = append(w.freight, older)
	client := w.client(t)
	var created []*unstructured.Unstructured
	admit(client, false, &created)
	target := stageTarget(t, client, "prod")
	// "older" is available to prod, but promoting it is a rollback.
	_, err := Promote(context.Background(), client, actionNS, "prod", target.UID, reviewOf(t, target.Facts), "older", now)
	if refusalCode(err) != RefusalChanged || len(created) != 0 {
		t.Fatalf("err = %v, created %d; want changed and nothing written", err, len(created))
	}
	_, err = Promote(context.Background(), client, actionNS, "prod", target.UID, reviewOf(t, offering(target.Facts, "older")), "older", now)
	if refusalCode(err) != RefusalChanged || len(created) != 0 {
		t.Fatalf("forged review: err = %v, created %d; want changed and nothing written", err, len(created))
	}
}

// uat moved on to a newer version it hasn't verified: the one it did verify
// can still go to prod, and the newer one can't.
func TestPromoteTheVerifiedVersionWhileUpstreamChecksANewerOne(t *testing.T) {
	w := newActionWorld(t)
	newer := lagFreight(t, "newer", 11, nil)
	newer.SetNamespace(actionNS)
	w.freight = append(w.freight, newer)
	w.uat = actionStage(t, "uat", "newer")
	client := w.client(t)
	var created []*unstructured.Unstructured
	admit(client, false, &created)
	target := stageTarget(t, client, "prod")
	if want := []WaitingFact{{Origin: "shop", Freight: "newer"}, {Origin: "shop", Freight: "new", Promotable: true}}; target.Guard != "" || !slices.Equal(target.Facts.Waiting, want) {
		t.Fatalf("prod target = %+v, want waiting %+v", target, want)
	}
	review := reviewOf(t, target.Facts)
	if _, err := Promote(context.Background(), client, actionNS, "prod", target.UID, review, "newer", now); refusalCode(err) != RefusalChanged || len(created) != 0 {
		t.Fatalf("unverified version: err = %v, created %d; want changed and nothing written", err, len(created))
	}
	if res, err := Promote(context.Background(), client, actionNS, "prod", target.UID, review, "new", now); err != nil || res.Freight != "new" || len(created) != 1 {
		t.Fatalf("verified version: %+v, %v, created %d", res, err, len(created))
	}
}

func TestPromoteRefusesWhenTheWaitingVersionMoved(t *testing.T) {
	w := newActionWorld(t)
	client := w.client(t)
	review := reviewOf(t, stageTarget(t, client, "prod").Facts)
	newer := lagFreight(t, "newer", 11, verified("uat"))
	newer.SetNamespace(actionNS)
	w.freight = append(w.freight, newer)
	w.uat = actionStage(t, "uat", "newer")
	client = w.client(t)
	var created []*unstructured.Unstructured
	admit(client, false, &created)
	_, err := Promote(context.Background(), client, actionNS, "prod", "prod-uid", review, "new", now)
	var r *Refusal
	if !errors.As(err, &r) || r.Code != RefusalChanged || r.Current == nil || r.Current.Waiting[0].Freight != "newer" || len(created) != 0 {
		t.Fatalf("err = %v; want changed naming the new waiting version, nothing written", err)
	}
}

func TestPromoteReadFailureIsSafeToRepeat(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{name: "timeout", err: apierrors.NewTimeoutError("list stages", 1), code: RefusalUnavailable},
		{name: "denied stays a permission answer", err: apierrors.NewForbidden(schema.GroupResource{Group: Group, Resource: "stages"}, "", errors.New("no")), code: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newActionWorld(t)
			client := w.client(t)
			review := reviewOf(t, stageTarget(t, client, "prod").Facts)
			client.PrependReactor("list", "stages", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, tc.err })
			var created []*unstructured.Unstructured
			admit(client, false, &created)
			_, err := Promote(context.Background(), client, actionNS, "prod", "prod-uid", review, "new", now)
			if err == nil || refusalCode(err) != tc.code || len(created) != 0 {
				t.Fatalf("err = %v (code %q), want code %q and nothing written", err, refusalCode(err), tc.code)
			}
			if tc.code == "" && !apierrors.IsForbidden(err) {
				t.Fatalf("err = %v, want the apiserver's Forbidden", err)
			}
		})
	}
}

func TestUnlistablePromotionsBlockPromote(t *testing.T) {
	w := newActionWorld(t)
	client := w.client(t)
	client.PrependReactor("list", "promotions", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: Group, Resource: "promotions"}, "", errors.New("denied"))
	})
	target := stageTarget(t, client, "prod")
	if target.Facts.OpenPromotions != nil || target.Facts.Waiting[0].Promotable {
		t.Fatalf("facts = %+v", target.Facts)
	}
}

func TestPromoteMapsKargosAnswers(t *testing.T) {
	gk := schema.GroupKind{Group: Group, Kind: KindPromotion}
	for _, tc := range []struct {
		name string
		err  error
		code string
		want string
	}{
		{
			name: "webhook permission denial arrives as an internal error",
			err:  apierrors.NewInternalError(fmt.Errorf(`promotions.kargo.akuity.io "promo-x" is forbidden: subject "alice" is not permitted to create Promotions for Stage "prod"`)),
			code: RefusalDenied,
			want: "Kargo didn't let you promote to prod. You need the promote permission on stages/prod in shop.",
		},
		{
			name: "freight no longer available",
			err:  apierrors.NewInvalid(gk, "promo-x", field.ErrorList{field.Invalid(field.NewPath("spec", "freight"), "new", "Freight is not available to this Stage")}),
			code: RefusalNotAvailable,
			want: "Kargo won't promote singing-octopus to prod yet: it isn't available to this stage anymore. Open the stage in Radar to see why.",
		},
		{
			name: "plain RBAC denial",
			err:  apierrors.NewForbidden(schema.GroupResource{Group: Group, Resource: "promotions"}, "", errors.New("no")),
			code: RefusalDenied,
			want: "You can't create Promotions in shop (needs create promotions.kargo.akuity.io there).",
		},
		{
			name: "any other webhook refusal, which arrives as HTTP 500",
			err:  apierrors.NewInternalError(errors.New(`admission webhook "promotion.kargo.akuity.io" denied the request: Internal error occurred: failed to inflate Promotion steps: inflate task steps for task "deploy" ("task-1"): missing value for variable "env"`)),
			code: RefusalBlocked,
			want: `The promotion was refused, so nothing was promoted: Internal error occurred: failed to inflate Promotion steps: inflate task steps for task "deploy" ("task-1"): missing value for variable "env"`,
		},
		{
			name: "a policy engine's refusal is not a missing permission",
			err:  apierrors.NewForbidden(schema.GroupResource{Group: Group, Resource: "promotions"}, "promo-x", errors.New(`admission webhook "validate.kyverno.svc" denied the request: freeze window`)),
			code: RefusalBlocked,
			want: "The promotion was refused, so nothing was promoted: freeze window",
		},
		{
			name: "webhook down",
			err:  apierrors.NewInternalError(errors.New(`failed calling webhook "promotion.kargo.akuity.io": connection refused`)),
			code: RefusalWebhookUnavailable,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newActionWorld(t)
			client := w.client(t)
			client.PrependReactor("create", "promotions", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, tc.err })
			target := stageTarget(t, client, "prod")
			_, err := Promote(context.Background(), client, actionNS, "prod", target.UID, reviewOf(t, target.Facts), "new", now)
			var r *Refusal
			if !errors.As(err, &r) || r.Code != tc.code || (tc.want != "" && r.Message != tc.want) {
				t.Fatalf("err = %v, want %s %q", err, tc.code, tc.want)
			}
		})
	}
}

func TestDecodePromoteReviewNeedsEveryBoundFact(t *testing.T) {
	full := `{"generation":3,"current":["old"],"currentPromotion":"","lastPromotion":"","openPromotions":[],"waiting":[]}`
	if _, err := DecodePromoteReview(json.RawMessage(full)); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"generation", "current", "currentPromotion", "lastPromotion", "openPromotions", "waiting"} {
		var m map[string]any
		_ = json.Unmarshal([]byte(full), &m)
		delete(m, field)
		raw, _ := json.Marshal(m)
		if _, err := DecodePromoteReview(raw); refusalCode(err) != RefusalInvalid {
			t.Errorf("without %s: err = %v", field, err)
		}
	}
}
