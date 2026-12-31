package kargo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// Actions write to Kargo through the Kubernetes API as the caller: every
// function here takes a dynamic client the host built for the caller and
// never falls back to another identity. Kargo's admission webhooks see the
// caller's username and groups, so Kargo records the caller as the actor.
// Hosts (HTTP, MCP) decode requests, audit and map refusals; the checks
// before a write live here so every host makes the same ones.

// Version is the Kargo API version Radar writes (Kargo v1.12).
const Version = "v1alpha1"

var (
	StageGVR     = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "stages"}
	FreightGVR   = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "freights"}
	PromotionGVR = schema.GroupVersionResource{Group: Group, Version: Version, Resource: "promotions"}
)

// AutoPromotionHoldAnnotation is what Kargo's Promotion webhook stamps on a
// Promotion of a version auto-promotion would not pick. Once that Promotion
// runs, Kargo pauses auto-promotion for the origin it names.
const AutoPromotionHoldAnnotation = "kargo.akuity.io/auto-promotion-hold"

// Refusal codes. Hosts map each to their own status: changed and blocked
// are conflicts, invalid is a bad request, denied a permission refusal,
// not_available Kargo's own validation, webhook_unavailable a Kargo outage.
const (
	RefusalChanged            = "changed"
	RefusalBlocked            = "blocked"
	RefusalInvalid            = "invalid"
	RefusalDenied             = "rbac_denied"
	RefusalNotAvailable       = "freight_not_available"
	RefusalWebhookUnavailable = "kargo_webhook_unavailable"
	// RefusalUnavailable: Radar couldn't read what it checks before writing,
	// so it wrote nothing and the request is safe to repeat.
	RefusalUnavailable = "unavailable"
)

// Refusal is an action Radar or Kargo refused before anything was written.
// Current carries the stage's facts as they are now for a changed refusal.
type Refusal struct {
	Code    string
	Message string
	Current *StageFacts
}

func (r *Refusal) Error() string { return r.Message }

func refuse(code, format string, args ...any) *Refusal {
	return &Refusal{Code: code, Message: fmt.Sprintf(format, args...)}
}

// StageFacts are what a Promote confirmation binds: what the stage holds,
// which Promotions are in flight or finished last, and the spec generation,
// which moves when its promotion steps or sources change. Waiting is not
// bound; it says which versions each origin waits for.
type StageFacts struct {
	Generation int64 `json:"generation"`
	// Current are the names of the Freight the stage holds, sorted.
	Current          []string `json:"current"`
	CurrentPromotion string   `json:"currentPromotion"`
	LastPromotion    string   `json:"lastPromotion"`
	// OpenPromotions are the stage's Promotions that haven't finished, Pending
	// ones included, sorted. Nil when the caller can't list Promotions.
	OpenPromotions []string      `json:"openPromotions"`
	Waiting        []WaitingFact `json:"waiting"`
}

// WaitingFact is a version one origin of the stage waits for: the newest one
// and, while that is held back upstream, the newest that can go now.
// Promotable: Radar may offer to promote it now. It requires a known version
// that is available to the stage and not older than the one it holds,
// promotion steps, a stage Kargo promotes with a plain Promotion, and no
// Promotion of the stage in flight.
type WaitingFact struct {
	Origin     string `json:"origin"`
	Freight    string `json:"freight"`
	Promotable bool   `json:"promotable"`
}

// PromoteReview is the part of StageFacts a Promote request must send back.
// Pointers tell a missing field from an empty one. Waiting binds the version:
// a request may promote only a Freight its reviewed facts offered.
type PromoteReview struct {
	Generation       *int64         `json:"generation"`
	Current          *[]string      `json:"current"`
	CurrentPromotion *string        `json:"currentPromotion"`
	LastPromotion    *string        `json:"lastPromotion"`
	OpenPromotions   *[]string      `json:"openPromotions"`
	Waiting          *[]WaitingFact `json:"waiting"`
}

// DecodePromoteReview reads the reviewed facts of a Promote request and
// refuses one that leaves any of them out.
func DecodePromoteReview(raw json.RawMessage) (PromoteReview, error) {
	var r PromoteReview
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &r); err != nil {
			return r, refuse(RefusalInvalid, "facts: %v", err)
		}
	}
	missing := ""
	switch {
	case r.Generation == nil:
		missing = "generation"
	case r.Current == nil:
		missing = "current"
	case r.CurrentPromotion == nil:
		missing = "currentPromotion"
	case r.LastPromotion == nil:
		missing = "lastPromotion"
	case r.OpenPromotions == nil:
		missing = "openPromotions"
	case r.Waiting == nil:
		missing = "waiting"
	}
	if missing != "" {
		return r, refuse(RefusalInvalid, "facts.%s is required: the confirmation must send back the facts it showed", missing)
	}
	return r, nil
}

// Snapshot is one project read live as the caller, for capability answers
// and the checks before a write.
type Snapshot struct {
	Namespace       string
	stages          map[string]*unstructured.Unstructured
	parsed          map[string]Stage
	project         Project
	freight         FreightIndex
	freightRead     bool
	promotions      []Promotion
	promotionsRead  bool
	now             time.Time
	stageNamesOrder []string
}

// ReadProject lists the project's Stages, Freight and Promotions as the
// caller. Stages are required; Freight and Promotions the caller may not
// list are read as unknown, never as none.
func ReadProject(ctx context.Context, dyn dynamic.Interface, namespace string, now time.Time) (*Snapshot, error) {
	stages, err := dyn.Resource(StageGVR).Namespace(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{Namespace: namespace, stages: map[string]*unstructured.Unstructured{}, parsed: map[string]Stage{}, now: now}
	var parsed []Stage
	for i := range stages.Items {
		u := &stages.Items[i]
		snap.stages[u.GetName()] = u
		st := ParseStage(u)
		snap.parsed[st.Name] = st
		parsed = append(parsed, st)
		snap.stageNamesOrder = append(snap.stageNamesOrder, st.Name)
	}
	slices.Sort(snap.stageNamesOrder)

	var freight []*unstructured.Unstructured
	switch list, err := dyn.Resource(FreightGVR).Namespace(namespace).List(ctx, metav1.ListOptions{}); {
	case err == nil:
		snap.freightRead = true
		for i := range list.Items {
			freight = append(freight, &list.Items[i])
		}
	case apierrors.IsForbidden(err):
	default:
		return nil, err
	}
	snap.freight = IndexFreight(freight)
	snap.project = NewProject(parsed, freight, snap.freightRead)

	switch list, err := dyn.Resource(PromotionGVR).Namespace(namespace).List(ctx, metav1.ListOptions{}); {
	case err == nil:
		snap.promotionsRead = true
		for i := range list.Items {
			snap.promotions = append(snap.promotions, ParsePromotion(&list.Items[i]))
		}
	case apierrors.IsForbidden(err):
	default:
		return nil, err
	}
	return snap, nil
}

// StageNames are the project's Stages, sorted.
func (s *Snapshot) StageNames() []string { return s.stageNamesOrder }

// StageTarget is one Stage as a capability answer gives it.
type StageTarget struct {
	UID   string
	Facts StageFacts
	// Guard says why nothing can be promoted to the stage now; empty when an
	// origin is promotable.
	Guard string
}

// Stage answers the stage's facts; false when the project has no such Stage.
func (s *Snapshot) Stage(name string) (StageTarget, bool) {
	u, ok := s.stages[name]
	if !ok {
		return StageTarget{}, false
	}
	st := s.parsed[name]
	facts := StageFacts{Generation: u.GetGeneration(), Current: []string{}, Waiting: []WaitingFact{}}
	for _, f := range st.Current {
		facts.Current = append(facts.Current, f.Name)
	}
	slices.Sort(facts.Current)
	if st.CurrentPromotion != nil {
		facts.CurrentPromotion = st.CurrentPromotion.Name
	}
	if st.LastPromotion != nil {
		facts.LastPromotion = st.LastPromotion.Name
	}
	if s.promotionsRead {
		facts.OpenPromotions = []string{}
		for _, p := range s.promotions {
			if p.Stage == name && !PromotionTerminal(p.Phase) {
				facts.OpenPromotions = append(facts.OpenPromotions, p.Name)
			}
		}
		slices.Sort(facts.OpenPromotions)
	}
	guard := s.stageGuard(st, facts)
	for _, lag := range WhyNotHere(st, s.project, s.now) {
		if lag.Newest == nil || lag.State == LagCurrent {
			continue
		}
		facts.Waiting = append(facts.Waiting, WaitingFact{
			Origin:     lag.Origin.Name,
			Freight:    lag.Newest.Name,
			Promotable: guard == "" && s.availableTo(st, lag.Newest.Name) && !(lag.Current != nil && s.project.older(*lag.Newest, *lag.Current)),
		})
		if lag.Ready != nil {
			facts.Waiting = append(facts.Waiting, WaitingFact{Origin: lag.Origin.Name, Freight: lag.Ready.Name, Promotable: guard == ""})
		}
	}
	if guard == "" && !slices.ContainsFunc(facts.Waiting, func(w WaitingFact) bool { return w.Promotable }) {
		guard = "Nothing is waiting to be promoted to " + name + "."
	}
	return StageTarget{UID: string(u.GetUID()), Facts: facts, Guard: guard}, true
}

// stageGuard is why the stage can't take a Promotion from Radar now,
// whatever version it would be.
func (s *Snapshot) stageGuard(st Stage, facts StageFacts) string {
	switch {
	case st.ControlFlow:
		return st.Name + " has no promotion steps, so Kargo moves versions through it on its own."
	case st.TargetAware:
		return st.Name + " promotes to several targets, which Radar doesn't do. Promote it in Kargo."
	case facts.CurrentPromotion != "":
		return "A promotion to " + st.Name + " is running."
	case facts.OpenPromotions == nil:
		return "Radar can't list Promotions in " + s.Namespace + " as you, so it can't tell whether one is already waiting for " + st.Name + "."
	case len(facts.OpenPromotions) > 0:
		return "A promotion to " + st.Name + " is waiting to start."
	}
	return ""
}

// availableTo applies Kargo's availability rule (Stage.IsFreightAvailable in
// Kargo v1.12): approved for the stage, from a direct Warehouse, or verified
// and soaked upstream. Unknown (Freight unread or missing) is not available.
func (s *Snapshot) availableTo(st Stage, freight string) bool {
	if !s.freightRead {
		return false
	}
	obj := s.freight.Object(freight)
	if obj == nil {
		return false
	}
	f := ParseFreight(obj)
	req, ok := st.RequestFor(f.Origin)
	if !ok {
		return false
	}
	if StatusIn(obj, st.Name).Approved || req.Direct {
		return true
	}
	return len(req.Stages) > 0 && upstreamBlock(obj, req, s.now) == nil
}

// FreightLabel is how copy names a Freight: its alias, else its short name.
func (s *Snapshot) FreightLabel(name string) string {
	if obj := s.freight.Object(name); obj != nil {
		if alias := Alias(obj); alias != "" {
			return alias
		}
	}
	return shortSHA(name)
}

// PromoteResult is the Promotion Kargo accepted.
type PromoteResult struct {
	Promotion string `json:"promotion"`
	Freight   string `json:"freight"`
	// AutoPromotionPaused: Kargo stamped the auto-promotion hold, so once the
	// Promotion runs, auto-promotion is paused for this stage's origin.
	AutoPromotionPaused bool `json:"autoPromotionPaused"`
}

// Promote creates a Promotion of freight to stage, as Kargo's own API does
// (spec.stage and spec.freight; Kargo's webhook names it, copies the steps
// and records the actor). freight must be the version the reviewed facts
// offered as promotable and still one the stage waits for: promoting any
// other available version is a rollback, which Promote doesn't do. Before
// writing it re-reads the project and refuses when the stage is no longer the
// one the caller reviewed (uid), its settings or contents moved (generation,
// current Freight, current, last and open Promotions), it can't take a plain
// Promotion, or the Freight isn't available to it. A Promotion someone
// creates between these checks and the create still gets through; Kargo then
// runs the two one after the other. Every refusal and read failure comes
// before the create, so only a failed create can leave the outcome unknown.
func Promote(ctx context.Context, dyn dynamic.Interface, namespace, stage, uid string, review PromoteReview, freight string, now time.Time) (*PromoteResult, error) {
	if freight == "" {
		return nil, refuse(RefusalInvalid, "params.freight is required")
	}
	snap, err := ReadProject(ctx, dyn, namespace, now)
	if err != nil {
		// A denied read is a permission answer; anything else (timeout,
		// unreachable apiserver) stopped Radar before it wrote.
		if apierrors.IsForbidden(err) {
			return nil, err
		}
		return nil, refuse(RefusalUnavailable, "Radar couldn't read project %s to check it before promoting, so nothing was promoted. Try again. (%v)", namespace, err)
	}
	target, ok := snap.Stage(stage)
	if !ok {
		return nil, refuse(RefusalChanged, "Stage %s no longer exists in %s.", stage, namespace)
	}
	changed := func(format string, args ...any) error {
		r := refuse(RefusalChanged, format, args...)
		r.Current = &target.Facts
		return r
	}
	f := target.Facts
	switch {
	case target.UID != uid:
		return nil, changed("%s was deleted and created again since you opened this. Review it again.", stage)
	case *review.Generation != f.Generation:
		return nil, changed("%s's settings changed since you opened this. Review it again.", stage)
	case !slices.Equal(sorted(*review.Current), f.Current):
		return nil, changed("%s got a different version since you opened this. Review it again.", stage)
	case *review.CurrentPromotion != f.CurrentPromotion,
		f.OpenPromotions != nil && !slices.Equal(sorted(*review.OpenPromotions), f.OpenPromotions):
		return nil, changed("Someone started a promotion to %s since you opened this. Review it again.", stage)
	case *review.LastPromotion != f.LastPromotion:
		return nil, changed("A promotion to %s finished since you opened this. Review it again.", stage)
	}
	st := snap.parsed[stage]
	if guard := snap.stageGuard(st, f); guard != "" {
		return nil, refuse(RefusalBlocked, "%s", guard)
	}
	label := snap.FreightLabel(freight)
	offered := func(w WaitingFact) bool { return w.Freight == freight && w.Promotable }
	if !slices.ContainsFunc(*review.Waiting, offered) {
		return nil, changed("%s isn't the version waiting for %s. Review the stage again.", label, stage)
	}
	if !slices.ContainsFunc(f.Waiting, offered) {
		switch {
		case !slices.ContainsFunc(f.Waiting, func(w WaitingFact) bool { return w.Freight == freight }):
			return nil, changed("The version waiting for %s changed since you opened this. Review it again.", stage)
		case snap.freightRead:
			return nil, notAvailable(label, stage)
		default:
			return nil, refuse(RefusalBlocked, "Radar can't read Freight in %s as you, so it can't check that %s can go to %s.", namespace, label, stage)
		}
	}

	promotion := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": Group + "/" + Version,
		"kind":       KindPromotion,
		"metadata": map[string]any{
			// Kargo's webhook replaces the name; the API server needs one first.
			"generateName": "promo-",
			"namespace":    namespace,
		},
		"spec": map[string]any{"stage": stage, "freight": freight},
	}}
	created, err := dyn.Resource(PromotionGVR).Namespace(namespace).Create(ctx, promotion, metav1.CreateOptions{})
	if err != nil {
		return nil, ClassifyPromoteError(err, namespace, stage, label)
	}
	_, held := created.GetAnnotations()[AutoPromotionHoldAnnotation]
	return &PromoteResult{Promotion: created.GetName(), Freight: freight, AutoPromotionPaused: held}, nil
}

func notAvailable(label, stage string) *Refusal {
	return refuse(RefusalNotAvailable, "Kargo won't promote %s to %s yet: it isn't available to this stage anymore. Open the stage in Radar to see why.", label, stage)
}

// webhookDenial is how the API server words an admission webhook's refusal.
const webhookDenial = "denied the request:"

// ClassifyPromoteError words what Kargo or Kubernetes answered a Promotion
// create with. Kargo's webhook wraps its own permission denial as an internal
// error (HTTP 500), which would otherwise read as an unknown outcome; it
// refused before anything was stored.
func ClassifyPromoteError(err error, namespace, stage, freightLabel string) error {
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return err
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "is not permitted to create Promotions for Stage"):
		return refuse(RefusalDenied, "Kargo didn't let you promote to %s. You need the promote permission on stages/%s in %s.", stage, stage, namespace)
	case strings.Contains(msg, "Freight is not available to this Stage"):
		return notAvailable(freightLabel, stage)
	case strings.Contains(msg, "defines no promotion steps"):
		return refuse(RefusalBlocked, "%s has no promotion steps, so Kargo moves versions through it on its own.", stage)
	case strings.Contains(msg, "failed calling webhook"):
		return refuse(RefusalWebhookUnavailable, "Kargo's webhook didn't answer, so nothing was promoted. Check that Kargo is running, then try again. %s", msg)
	case strings.Contains(msg, webhookDenial):
		// Any other admission refusal, Kargo's own or a policy engine's. It
		// often arrives as HTTP 500, but nothing was stored.
		_, why, _ := strings.Cut(msg, webhookDenial)
		return refuse(RefusalBlocked, "The promotion was refused, so nothing was promoted: %s", strings.TrimSpace(why))
	case apierrors.IsForbidden(err):
		return refuse(RefusalDenied, "You can't create Promotions in %s (needs create promotions.kargo.akuity.io there).", namespace)
	}
	return err
}

func sorted(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return out
}
