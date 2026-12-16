package substrate

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func rules(rows []Attention) []string {
	out := []string{}
	for _, r := range rows {
		out = append(out, r.ID)
	}
	return out
}

func find(t *testing.T, rows []Attention, id string) Attention {
	t.Helper()
	for _, r := range rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no row %s in %v", id, rules(rows))
	return Attention{}
}

func TestNeedsAttentionCrashedActors(t *testing.T) {
	tpl := func(name string) Ref { return Ref{"research", name} }
	actors := []Actor{
		{Atespace: "research", Name: "a1", Template: tpl("lang"), State: StateCrashed, Crash: &Crash{Message: "OOMKilled", Time: ago(4 * time.Minute)}},
		{Atespace: "research", Name: "a2", Template: tpl("lang"), State: StateCrashed, Crash: &Crash{Message: "OOMKilled", Time: ago(9 * time.Minute)}},
		{Atespace: "research", Name: "a3", Template: tpl("lang"), State: StateCrashed, Crash: &Crash{Message: "OOMKilled", Time: ago(20 * time.Minute)}},
		{Atespace: "code", Name: "b1", Template: Ref{"code", "review"}, State: StateCrashed, Crash: &Crash{Message: "exit 1"}, UpdateTime: ago(time.Hour)},
		{Atespace: "code", Name: "ok", Template: Ref{"code", "review"}, State: StateRunning},
	}
	row := find(t, NeedsAttention(Inputs{Actors: actors, ActorsRead: true, Now: now}), RuleCrashedActors)
	if row.Severity != SeverityCritical || row.Count != 4 {
		t.Fatalf("row = %+v", row)
	}
	if row.Title != "4 actors are crashed" {
		t.Errorf("title = %q", row.Title)
	}
	if row.Groups[0].Count != 3 || row.Groups[0].Subject.Name != "lang" || row.Messages[0].Text != "OOMKilled" || row.Messages[0].Count != 3 {
		t.Errorf("groups %+v messages %+v", row.Groups, row.Messages)
	}
	if row.Sample[0].Name != "a1" || !row.Since.Equal(ago(4*time.Minute)) {
		t.Errorf("latest crash must lead: sample %v since %v", row.Sample, row.Since)
	}
	if row.Subject.Kind != "Actors" || row.Subject.Filter["state"] != StateCrashed {
		t.Errorf("subject = %+v", row.Subject)
	}
}

func TestNeedsAttentionCrashedTieIsStable(t *testing.T) {
	at := ago(3 * time.Minute)
	a := Actor{Atespace: "research", Name: "b", State: StateCrashed, Crash: &Crash{Message: "OOMKilled", Time: at}}
	b := Actor{Atespace: "research", Name: "a", State: StateCrashed, Crash: &Crash{Message: "OOMKilled", Time: at}}
	for _, order := range [][]Actor{{a, b}, {b, a}} {
		row := find(t, NeedsAttention(Inputs{Actors: order, ActorsRead: true, Now: now}), RuleCrashedActors)
		if row.Sample[0].Name != "a" {
			t.Fatalf("same crash time must order by atespace/name whatever the read order; sample %v", row.Sample)
		}
	}
}

func TestNeedsAttentionStuckTransitions(t *testing.T) {
	actors := []Actor{
		{Atespace: "a", Name: "long", State: StateResuming, UpdateTime: ago(20 * time.Minute)},
		{Atespace: "a", Name: "recent", State: StateResuming, UpdateTime: ago(2 * time.Minute)},
		{Atespace: "a", Name: "rev", State: StateReverting, UpdateTime: ago(6 * time.Minute)},
		{Atespace: "a", Name: "untimed", State: StateSuspending},
		{Atespace: "a", Name: "fine", State: StateRunning, UpdateTime: ago(time.Hour)},
	}
	rows := NeedsAttention(Inputs{Actors: actors, ActorsRead: true, Now: now})
	if got := rules(rows); !slices.Equal(got, []string{"stuckTransition:reverting", "stuckTransition:resuming"}) {
		t.Fatalf("rows = %v: only transitions held past five minutes count", got)
	}
	r := find(t, rows, "stuckTransition:resuming")
	if r.Count != 1 || r.Sample[0].Name != "long" || r.Severity != SeverityWarning {
		t.Errorf("row = %+v", r)
	}
}

func TestNeedsAttentionGoldenFailed(t *testing.T) {
	templates := []Template{
		{Atespace: "dev", Name: "browser", GoldenError: "WarmupFailed: container browser exited 137", UpdateTime: ago(25 * time.Minute)},
		{Atespace: "dev", Name: "fine", GoldenTag: &Ref{"dev", "g"}},
	}
	rows := NeedsAttention(Inputs{Templates: templates, TemplatesRead: true, Now: now})
	r := find(t, rows, "goldenSnapshotFailed:dev/browser")
	if r.Severity != SeverityWarning || len(rows) != 1 {
		t.Errorf("rows = %v", rules(rows))
	}
	if want := "Substrate's message: container browser exited 137. Substrate does not retry a failed build."; r.Reading != want {
		t.Errorf("reading = %q", r.Reading)
	}
	if !strings.Contains(r.NextStep, "recreate the template") || strings.Contains(r.NextStep, "new version") {
		t.Errorf("next step must say to recreate: Substrate has no template update: %q", r.NextStep)
	}
	// Plain words for who boots cold: an actor seeded from a tag starts from that tag, not the golden snapshot.
	if want := "dev / browser has no golden snapshot, so new actors not seeded from a tag start from a cold boot"; r.Title != want {
		t.Errorf("title = %q, want %q", r.Title, want)
	}
}

// A failed golden build's actor (named the template's UID, in its atespace)
// is the template's finding, not a crashed actor to move and revert; an
// ordinary crash of the same template still is.
func TestFailedGoldenBuilderIsTheTemplatesFinding(t *testing.T) {
	templates := []Template{{Atespace: "dev", Name: "browser", UID: "uid-browser", GoldenError: "WarmupFailed: memory limit exceeded", UpdateTime: ago(25 * time.Minute)}}
	builder := Actor{Atespace: "dev", Name: "uid-browser", Template: Ref{"dev", "browser"}, State: StateCrashed, Crash: &Crash{Message: "memory limit exceeded", Time: ago(26 * time.Minute)}}
	ordinary := Actor{Atespace: "dev", Name: "session-1", Template: Ref{"dev", "browser"}, State: StateCrashed, Crash: &Crash{Message: "exit status 1", Time: ago(time.Minute)}}

	rows := NeedsAttention(Inputs{Templates: templates, TemplatesRead: true, Actors: []Actor{builder}, ActorsRead: true, Now: now})
	if got := rules(rows); !slices.Equal(got, []string{"goldenSnapshotFailed:dev/browser"}) {
		t.Errorf("builder only: rows %v, want just the template's", got)
	}
	if page := ActorAttention(rows, builder, templates, now); len(page) != 1 || page[0].Rule != RuleGoldenFailed || strings.Contains(page[0].NextStep, "revert") {
		t.Errorf("the builder's page points at its template: %+v", page)
	}

	rows = NeedsAttention(Inputs{Templates: templates, TemplatesRead: true, Actors: []Actor{builder, ordinary}, ActorsRead: true, Now: now})
	r := find(t, rows, RuleCrashedActors)
	if r.Count != 1 || r.Sample[0].Name != "session-1" {
		t.Errorf("only the ordinary actor is crashed: %+v", r)
	}
	if page := ActorAttention(rows, ordinary, templates, now); len(page) != 1 || page[0].Rule != RuleCrashedActors {
		t.Errorf("the ordinary actor's page keeps its crash row: %+v", page)
	}

	// Without the templates read, the builder can't be told from any actor.
	rows = NeedsAttention(Inputs{Actors: []Actor{builder}, ActorsRead: true, Now: now})
	if find(t, rows, RuleCrashedActors).Count != 1 {
		t.Errorf("templates unread: the builder counts as crashed")
	}
}

func TestNeedsAttentionNoMatchingPool(t *testing.T) {
	templates := []Template{
		{Atespace: "a", Name: "gpu", WorkerSelector: map[string]string{"class": "gpu"}},
		{Atespace: "a", Name: "gpu-idle", WorkerSelector: map[string]string{"class": "gpu"}},
		{Atespace: "a", Name: "ok", WorkerSelector: map[string]string{"class": "gvisor"}},
	}
	pools := []Pool{{Namespace: "ns", Name: "p", Labels: map[string]string{"class": "gvisor"}}}
	actors := []Actor{{Atespace: "a", Name: "waiting", Template: Ref{"a", "gpu"}, State: StateSuspended}}
	rows := NeedsAttention(Inputs{Templates: templates, TemplatesRead: true, Pools: pools, PoolsUsable: true, PoolsComplete: true, Actors: actors, ActorsRead: true, Now: now})
	if r := find(t, rows, "noMatchingPool:a/gpu"); strings.Contains(r.NextStep, "fix the selector") || !strings.Contains(r.NextStep, "Label a pool to match") || !strings.Contains(r.NextStep, "recreate the template") {
		t.Errorf("templates cannot be edited: label a pool, or recreate the template: %q", r.NextStep)
	}
	// Nothing it ran is lost, but none of its actors can be placed: alert,
	// waiting actors or not, so the template reads one tone everywhere.
	if r := find(t, rows, "noMatchingPool:a/gpu"); r.Severity != SeverityAlert || !strings.HasPrefix(r.Reading, "No pool's labels match its worker selector, so Substrate can place none of its actors, and 1 of them is not running.") {
		t.Errorf("a template with actors not running is an alert that counts them in its first sentence: %+v", r)
	}
	if r := find(t, rows, "noMatchingPool:a/gpu-idle"); r.Severity != SeverityAlert || strings.Contains(r.Reading, "not running") {
		t.Errorf("a template with no waiting actors is an alert too: %+v", r)
	}
	if slices.Contains(rules(rows), "noMatchingPool:a/ok") {
		t.Error("a matching template is not flagged")
	}
	if got := NeedsAttention(Inputs{Templates: templates, TemplatesRead: true, Now: now}); len(got) != 0 {
		t.Errorf("with no pool list read, the rule is skipped, not fired: %v", rules(got))
	}
	// A partial or still-syncing pool list cannot prove no pool matches.
	partial := NeedsAttention(Inputs{Templates: templates, TemplatesRead: true, Pools: pools, PoolsUsable: true, Workers: []Worker{{Pool: "p", Namespace: "ns"}}, WorkersRead: true, Now: now})
	for _, r := range partial {
		if r.Rule == RuleNoMatchingPool {
			t.Errorf("incomplete pool evidence fired %s", r.ID)
		}
	}
}

func TestNeedsAttentionWorkers(t *testing.T) {
	unavailable := worker("u", "p", WorkerUnavailable, 8, 3)
	unavailable.UpdateTime = ago(12 * time.Minute)
	recentUnavailable := worker("ru", "p", WorkerUnavailable, 8, 0)
	recentUnavailable.UpdateTime = ago(2 * time.Minute)
	draining := worker("d", "p", WorkerDraining, 8, 1)
	draining.UpdateTime = ago(20 * time.Minute)
	drainedEmpty := worker("de", "p", WorkerDraining, 8, 0)
	drainedEmpty.UpdateTime = ago(20 * time.Minute)
	restarting := worker("r", "p", WorkerActive, 8, 2)
	restarting.RegisteredEpoch, restarting.ObservedEpoch = 5, 4
	actors := []Actor{
		{Atespace: "a", Name: "on-u", State: StateCrashed, Assignment: &Assignment{Worker: "u"}},
		{Atespace: "a", Name: "on-d", State: StateSuspending, Assignment: &Assignment{Worker: "d"}},
		{Atespace: "a", Name: "old-epoch", State: StateRunning, Assignment: &Assignment{Worker: "r", Epoch: 4}},
		{Atespace: "a", Name: "new-epoch", State: StateRunning, Assignment: &Assignment{Worker: "r", Epoch: 5}},
	}
	rows := NeedsAttention(Inputs{
		Workers: []Worker{unavailable, recentUnavailable, draining, drainedEmpty, restarting}, WorkersRead: true,
		Actors: actors, ActorsRead: true, ActorsComplete: true, Now: now,
	})
	u := find(t, rows, "workerUnavailable:u")
	// At risk, not lost: an alert. The title counts the actors, so the
	// reading leads with the cause instead of saying it again.
	if u.Severity != SeverityAlert || u.Count != 1 || u.Title != "1 actor is still assigned to u-pod, unavailable for at least 12m" || !strings.HasPrefix(u.Reading, workerUnavailableCause[PodUnread]) || strings.Contains(u.Reading, "still assigned") {
		t.Errorf("unavailable with an actor assigned = %+v", u)
	}
	if slices.Contains(rules(rows), "workerUnavailable:ru") {
		t.Error("unavailable under five minutes is not flagged")
	}
	find(t, rows, "workerDraining:d")
	if slices.Contains(rules(rows), "workerDraining:de") {
		t.Error("a draining worker with no actors left is not flagged")
	}
	// Actors that ran under the earlier process lost their sandboxes: the
	// row leads with that, is critical and links to exactly those actors.
	r := find(t, rows, "workerRestarting:r")
	if r.Count != 1 || r.Sample[0].Name != "old-epoch" || r.Severity != SeverityCritical || r.Title != "1 actor lost its sandbox when r-pod restarted" {
		t.Errorf("restarting row must lead with the actors that lost their sandboxes: %+v", r)
	}
	if r.Subject.Kind != "Actors" || r.Subject.Filter["worker"] != "r-pod" || r.Subject.Filter["impact"] != ImpactRestarted || r.Command != revertCommand || strings.Contains(r.NextStep, "Wait") {
		t.Errorf("restarting row links the lost actors and says what to do: %+v", r)
	}
	// What a reader sees next, that lists may still call it running, leads;
	// the epochs are mechanics and follow.
	if !strings.HasPrefix(r.Reading, "It may still show running until Substrate reconciles the worker and marks it crashed. ") || !strings.Contains(r.Reading, "replaced at epoch 5") {
		t.Errorf("restarting reading = %q", r.Reading)
	}
	if !rankedBefore(rows, "workerRestarting:r", RuleUploadOverdue) {
		t.Errorf("lost sandboxes rank above pending uploads: %v", rules(rows))
	}
	if len(u.Related) != 4 || u.Related[0].Kind != "Actors" || u.Related[0].Filter["impact"] != ImpactUnavailable || u.Related[1].Kind != "Pod" {
		t.Errorf("related = %+v", u.Related)
	}
	// No actor from before the restart: a registration lag, a warning.
	lag := find(t, NeedsAttention(Inputs{Workers: []Worker{restarting}, WorkersRead: true, Actors: actors[3:], ActorsRead: true, Now: now}), "workerRestarting:r")
	if lag.Severity != SeverityWarning || lag.Subject.Kind != "Worker" {
		t.Errorf("a registration lag = %+v", lag)
	}
}

func TestNeedsAttentionPools(t *testing.T) {
	pools := []Pool{
		{Namespace: "ns", Name: "short", Desired: i64(2), ReportedReady: i64(2)},
		{Namespace: "ns", Name: "empty", Desired: i64(2), ReportedReady: i64(0)},
		{Namespace: "ns", Name: "full", Desired: i64(1), ReportedReady: i64(1)},
		{Namespace: "ns", Name: "free", Desired: i64(1), ReportedReady: i64(1)},
	}
	workers := []Worker{
		worker("s1", "short", WorkerActive, 8, 1), worker("s2", "short", WorkerUnavailable, 8, 0),
		worker("f1", "full", WorkerActive, 2, 2),
		worker("e1", "free", WorkerActive, 8, 1),
	}
	for i := range workers {
		workers[i].Namespace = "ns"
	}
	rows := NeedsAttention(Inputs{Pools: pools, PoolsUsable: true, PoolsComplete: true, Workers: workers, WorkersRead: true, WorkersComplete: true, Now: now})
	short := find(t, rows, "poolShort:ns/short")
	if short.Severity != SeverityWarning || short.Reading != "1 of 2 desired workers are active. New and resuming actors may wait or fail to start." {
		t.Errorf("short = %+v", short)
	}
	if r := find(t, rows, "poolShort:ns/empty"); r.Severity != SeverityCritical {
		t.Errorf("a pool with no worker taking actors is critical: %+v", r)
	}
	find(t, rows, "poolFull:ns/full")
	if slices.Contains(rules(rows), "poolFull:ns/free") || slices.Contains(rules(rows), "poolShort:ns/free") {
		t.Error("a pool with room is not flagged")
	}
	// Without Substrate's workers, only Kubernetes' ready count can say short.
	k8sOnly := NeedsAttention(Inputs{Pools: pools, PoolsUsable: true, PoolsComplete: true, Now: now})
	if got := rules(k8sOnly); !slices.Equal(got, []string{"poolShort:ns/empty"}) {
		t.Errorf("Kubernetes-only rows = %v", got)
	}
	// A partial worker list (a capped read) proves a free slot it saw, never
	// a shortfall or a full pool: a worker it did not see may have room.
	// Kubernetes' own ready count still says short.
	partial := NeedsAttention(Inputs{Pools: pools, PoolsUsable: true, PoolsComplete: true, Workers: workers, WorkersRead: true, Now: now})
	if got := rules(partial); !slices.Equal(got, []string{"poolShort:ns/empty"}) {
		t.Errorf("partial-worker rows = %v", got)
	}
	if r := find(t, partial, "poolShort:ns/empty"); !strings.HasPrefix(r.Reading, "0 of 2 desired workers are ready.") {
		t.Errorf("a partial worker list leaves the count to Kubernetes: %q", r.Reading)
	}
	for _, r := range JoinPools(Inputs{Pools: pools, Workers: workers, WorkersRead: true}) {
		want := map[string]string{"short": CapacityFree, "empty": CapacityShort, "full": "", "free": CapacityFree}[r.Name]
		if r.Capacity != want || r.Placement.Complete {
			t.Errorf("%s: capacity %q complete %v, want %q", r.Name, r.Capacity, r.Placement.Complete, want)
		}
	}
}

func TestNeedsAttentionUploadsOverdue(t *testing.T) {
	pending := func(node string) []Snapshot {
		return []Snapshot{{Generation: 3, Durable: DurablePending, Locality: node}}
	}
	actors := []Actor{
		{Atespace: "a", Name: "old", State: StateSuspended, Snapshots: pending("node-a"), UpdateTime: ago(30 * time.Minute)},
		{Atespace: "a", Name: "older", State: StateSuspended, Snapshots: pending("node-a"), UpdateTime: ago(45 * time.Minute)},
		{Atespace: "a", Name: "on-b", State: StateSuspended, Snapshots: pending("node-b"), UpdateTime: ago(20 * time.Minute)},
		{Atespace: "a", Name: "recent", State: StateSuspended, Snapshots: pending("node-a"), UpdateTime: ago(3 * time.Minute)},
		{Atespace: "a", Name: "stored", State: StateSuspended, Snapshots: []Snapshot{{Generation: 1, Durable: DurableCompleted}}, UpdateTime: ago(time.Hour)},
		{Atespace: "a", Name: "older-gen-pending", State: StateSuspended, UpdateTime: ago(time.Hour),
			Snapshots: []Snapshot{{Generation: 1, Durable: DurablePending}, {Generation: 2, Durable: DurableCompleted}}},
		{Atespace: "a", Name: "running", State: StateRunning, Snapshots: pending("node-a"), UpdateTime: ago(time.Hour)},
	}
	ready := map[string]bool{"node-a": true, "node-b": true}
	rows := NeedsAttention(Inputs{Actors: actors, ActorsRead: true, NodeReady: ready, Now: now})
	if len(rows) != 1 {
		t.Fatalf("one row for every node, not one per node: %v", rules(rows))
	}
	r := rows[0]
	if r.Severity != SeverityAlert || r.Count != 3 || r.Title != "3 suspended actors' newest snapshots are pending upload" {
		t.Errorf("row = %+v", r)
	}
	if !strings.HasPrefix(r.Reading, "Until each is stored, its state is only on its node; the oldest was last updated 45m ago. ") {
		t.Errorf("the reading leads with what is at risk: %q", r.Reading)
	}
	if len(r.Nodes) != 2 || r.Nodes[0] != (UploadNode{Node: "node-a", State: NodeReady, Count: 2, Oldest: ago(45 * time.Minute)}) || r.Nodes[1].Node != "node-b" {
		t.Errorf("nodes = %+v", r.Nodes)
	}
	one := NeedsAttention(Inputs{Actors: actors[:1], ActorsRead: true, Now: now})[0]
	if one.Title != "1 suspended actor's newest snapshot is pending upload" || one.Nodes[0].State != NodeUnknown {
		t.Errorf("singular row = %+v", one)
	}

	// A node that is down may have taken the files: critical, said first.
	// A long wait on nodes that are up loses nothing yet: still an alert.
	for _, tc := range []struct {
		name     string
		ready    map[string]bool
		now      time.Time
		severity string
		leads    string
	}{
		{"node NotReady", map[string]bool{"node-a": false, "node-b": true}, now, SeverityCritical, "Node node-a is NotReady, so the snapshots it holds may be lost. "},
		{"node gone", map[string]bool{"node-b": true}, now, SeverityCritical, "Node node-a is gone, so the snapshots it holds may be lost. "},
		{"over an hour", ready, now.Add(20 * time.Minute), SeverityAlert, "Until each is stored, its state is only on its node; the oldest was last updated 1h ago. "},
	} {
		r := NeedsAttention(Inputs{Actors: actors, ActorsRead: true, NodeReady: tc.ready, Now: tc.now})[0]
		if r.Severity != tc.severity || !strings.HasPrefix(r.Reading, tc.leads) {
			t.Errorf("%s: %s %q", tc.name, r.Severity, r.Reading)
		}
	}
}

func TestNeedsAttentionRankWithinSeverity(t *testing.T) {
	pending := []Snapshot{{Generation: 3, Durable: DurablePending, Locality: "gone-node"}}
	actors := []Actor{
		{Atespace: "a", Name: "crashed-long-ago", State: StateCrashed, UpdateTime: ago(3 * time.Hour)},
		{Atespace: "a", Name: "upload", State: StateSuspended, Snapshots: pending, UpdateTime: ago(20 * time.Minute)},
		{Atespace: "a", Name: "stuck", State: StateResuming, UpdateTime: ago(10 * time.Minute)},
	}
	templates := []Template{
		{Atespace: "a", Name: "nopool", WorkerSelector: map[string]string{"class": "gpu"}, UpdateTime: ago(time.Minute)},
		{Atespace: "a", Name: "golden", GoldenError: "x", WorkerSelector: map[string]string{"class": "gvisor"}, UpdateTime: ago(time.Minute)},
	}
	unavailable := worker("u", "p", WorkerUnavailable, 8, 0)
	unavailable.UpdateTime = ago(time.Hour)
	pools := []Pool{{Namespace: "agents", Name: "p", Labels: map[string]string{"class": "gvisor"}, Desired: i64(2), ReportedReady: i64(2)}}
	rows := NeedsAttention(Inputs{
		Actors: actors, ActorsRead: true, Templates: templates, TemplatesRead: true,
		Workers: []Worker{unavailable}, WorkersRead: true, WorkersComplete: true, Pools: pools, PoolsUsable: true, PoolsComplete: true,
		NodeReady: map[string]bool{}, Now: now,
	})
	want := []string{
		RuleCrashedActors, "poolShort:agents/p", RuleUploadOverdue, // critical
		"noMatchingPool:a/nopool", "workerUnavailable:u", // alert
		"stuckTransition:resuming", "goldenSnapshotFailed:a/golden", // warning
	}
	if got := rules(rows); !slices.Equal(got, want) {
		t.Errorf("order =\n%v\nwant\n%v", got, want)
	}
}

// Alert sits between critical and warning, whatever the rule: an
// unavailable worker (alert) ranks above an actor whose template is gone
// (warning), though the latter's rule ranks first within one severity.
func TestAlertRanksBetweenCriticalAndWarning(t *testing.T) {
	unavailable := worker("u", "p", WorkerUnavailable, 8, 0)
	unavailable.UpdateTime = ago(time.Hour)
	actors := []Actor{
		{Atespace: "a", Name: "c", Template: Ref{"a", "t"}, State: StateCrashed, UpdateTime: ago(time.Hour)},
		{Atespace: "a", Name: "orphan", Template: Ref{"a", "gone"}, State: StateSuspended, UpdateTime: ago(time.Hour)},
	}
	rows := NeedsAttention(Inputs{
		Actors: actors, ActorsRead: true, Templates: []Template{{Atespace: "a", Name: "t", GoldenDisabled: true}}, TemplatesRead: true, TemplatesComplete: true,
		Workers: []Worker{unavailable}, WorkersRead: true, Now: now,
	})
	want := []string{RuleCrashedActors, "workerUnavailable:u", "missingTemplate:a/gone"}
	if got := rules(rows); !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	for id, sev := range map[string]string{RuleCrashedActors: SeverityCritical, "workerUnavailable:u": SeverityAlert, "missingTemplate:a/gone": SeverityWarning} {
		if r := find(t, rows, id); r.Severity != sev {
			t.Errorf("%s: severity %s, want %s", id, r.Severity, sev)
		}
	}
}

func TestNeedsAttentionOrderAndUnknownInputs(t *testing.T) {
	if got := NeedsAttention(Inputs{Now: now}); len(got) != 0 {
		t.Errorf("nothing read means no rows, not all-clear rows: %v", rules(got))
	}
	actors := []Actor{{Atespace: "a", Name: "c", State: StateCrashed, UpdateTime: ago(time.Hour)}}
	templates := []Template{{Atespace: "a", Name: "t", GoldenError: "x", UpdateTime: ago(time.Minute)}}
	rows := NeedsAttention(Inputs{Actors: actors, ActorsRead: true, Templates: templates, TemplatesRead: true, Now: now})
	if got := rules(rows); !slices.Equal(got, []string{RuleCrashedActors, "goldenSnapshotFailed:a/t"}) {
		t.Errorf("critical rows lead, whatever their age: %v", got)
	}
}

func TestNewPoolShortIsNotCritical(t *testing.T) {
	desired := int64(1)
	for _, tc := range []struct {
		name string
		pool Pool
		want string
	}{
		{"pending pool", Pool{Namespace: "agents", Name: "p", Desired: &desired, ReportedReady: i64(0), Health: "degraded", HealthReason: "Pending"}, SeverityWarning},
		{"scaling pool with unread Pods", Pool{Namespace: "agents", Name: "p", Desired: &desired, ReportedReady: i64(0), HealthReason: "Scaling", CreateTime: ago(time.Hour)}, SeverityWarning},
		{"old pool scaling with a recent unready Pod", Pool{Namespace: "agents", Name: "p", Desired: &desired, HealthReason: "Scaling", CreateTime: ago(time.Hour),
			Pods: &PoolPods{Created: 1, OldestNotReadySince: ago(time.Minute)}}, SeverityWarning},
		{"scaling pool with a stuck unready Pod", Pool{Namespace: "agents", Name: "p", Desired: &desired, HealthReason: "Scaling", CreateTime: ago(2 * time.Hour),
			Pods: &PoolPods{Created: 1, OldestNotReadySince: ago(time.Hour)}}, SeverityCritical},
		{"old pool scaling up before its new Pods exist", Pool{Namespace: "agents", Name: "p", Desired: &desired, HealthReason: "Scaling", CreateTime: ago(2 * time.Hour),
			Pods: &PoolPods{}}, SeverityWarning},
		{"young pool", Pool{Namespace: "agents", Name: "p", Desired: &desired, ReportedReady: i64(0), HealthReason: "Provisioning stalled", CreateTime: ago(time.Minute)}, SeverityWarning},
		{"settled pool with none", Pool{Namespace: "agents", Name: "p", Desired: &desired, ReportedReady: i64(0), HealthReason: "Provisioning stalled", CreateTime: ago(time.Hour)}, SeverityCritical},
	} {
		r := find(t, NeedsAttention(Inputs{Pools: []Pool{tc.pool}, PoolsUsable: true, PoolsComplete: true, Now: now}), "poolShort:agents/p")
		if r.Severity != tc.want || r.Count != 1 {
			t.Errorf("%s: severity %s count %d, want %s with the shortfall kept", tc.name, r.Severity, r.Count, tc.want)
		}
		if pods := tc.pool.Pods; pods != nil && !pods.OldestNotReadySince.IsZero() {
			want := "1h"
			if tc.want == SeverityWarning {
				want = "1m"
			}
			if !strings.Contains(r.Reading, "not Ready for "+want) ||
				strings.Contains(r.Reading, "may be temporary") != (tc.want == SeverityWarning) {
				t.Errorf("%s: %s", tc.name, r.Reading)
			}
		}
	}
}

func TestActorAttentionUsesRulePredicates(t *testing.T) {
	var actors []Actor
	for i := range 25 {
		actors = append(actors, Actor{Atespace: "a", Name: fmt.Sprintf("c%02d", i), State: StateCrashed, UpdateTime: ago(time.Duration(i) * time.Minute)})
	}
	restarting := worker("w", "p", WorkerActive, 8, 2)
	restarting.RegisteredEpoch, restarting.ObservedEpoch = 5, 4
	unavailable := worker("u", "p", WorkerUnavailable, 8, 1)
	unavailable.UpdateTime = ago(time.Hour)
	in := Inputs{Actors: actors, ActorsRead: true, Workers: []Worker{restarting, unavailable}, WorkersRead: true, Now: now}
	rows := NeedsAttention(in)
	oldest := actors[24]
	if slices.Contains(find(t, rows, RuleCrashedActors).Sample, oldest.Ref()) {
		t.Fatal("fixture: the oldest crash should fall outside the sample")
	}
	if got := rules(ActorAttention(rows, oldest, nil, now)); !slices.Equal(got, []string{RuleCrashedActors}) {
		t.Errorf("a crashed actor beyond the sample = %v", got)
	}
	fresh := Actor{Atespace: "a", Name: "c24", State: StateRunning}
	if got := ActorAttention(rows, fresh, nil, now); len(got) != 0 {
		t.Errorf("the fresh read wins: an actor running now is not crashed: %v", rules(got))
	}
	old := Actor{Atespace: "a", Name: "x", State: StateRunning, Assignment: &Assignment{Worker: "w", Epoch: 4}}
	if got := rules(ActorAttention(rows, old, nil, now)); !slices.Equal(got, []string{"workerRestarting:w"}) {
		t.Errorf("an actor from before the restart = %v", got)
	}
	current := Actor{Atespace: "a", Name: "y", State: StateRunning, Assignment: &Assignment{Worker: "w", Epoch: 5}}
	if got := ActorAttention(rows, current, nil, now); len(got) != 0 {
		t.Errorf("an actor of the current epoch is not covered: %v", rules(got))
	}
	onU := Actor{Atespace: "a", Name: "z", State: StateCrashed, Assignment: &Assignment{Worker: "u"}}
	if got := rules(ActorAttention(rows, onU, nil, now)); !slices.Equal(got, []string{RuleCrashedActors, "workerUnavailable:u"}) {
		t.Errorf("an actor on an unavailable worker = %v", got)
	}
}

func rankedBefore(rows []Attention, first, second string) bool {
	i := slices.IndexFunc(rows, func(r Attention) bool { return r.ID == first })
	j := slices.IndexFunc(rows, func(r Attention) bool { return r.ID == second })
	return i >= 0 && (j < 0 || i < j)
}

// The pool's readiness is counted from the Pods Radar holds; the
// WorkerPool's status, which can lag, is cited only where it disagrees.
func TestPoolShortCountsPods(t *testing.T) {
	pools := []Pool{{Namespace: "ns", Name: "p", Desired: i64(5), ReportedReady: i64(3), Pods: &PoolPods{Created: 4, Ready: 2, Terminating: 1}}}
	r := find(t, NeedsAttention(Inputs{Pools: pools, PoolsUsable: true, PoolsComplete: true, Now: now}), "poolShort:ns/p")
	want := "2 of 5 desired workers are ready. Kubernetes has created 4 of 5 worker Pods. Radar holds 2 ready worker Pods; the WorkerPool's status says 3."
	if !strings.HasPrefix(r.Reading, want) {
		t.Errorf("reading = %q", r.Reading)
	}
	pools[0].Pods = &PoolPods{Created: 5, Ready: 3}
	r = find(t, NeedsAttention(Inputs{Pools: pools, PoolsUsable: true, PoolsComplete: true, Now: now}), "poolShort:ns/p")
	if strings.Contains(r.Reading, "status says") || strings.Contains(r.Reading, "has created") {
		t.Errorf("agreeing counts are said once: %q", r.Reading)
	}
	pools[0].Pods = &PoolPods{Created: 5, Ready: 5}
	if rows := NeedsAttention(Inputs{Pools: pools, PoolsUsable: true, PoolsComplete: true, Now: now}); slices.Contains(rules(rows), "poolShort:ns/p") {
		t.Error("five ready Pods are not short, whatever a stale status says")
	}
}

// A memory-limit cause gets its remedy wherever it shows: a golden snapshot
// that failed on it, and a crash group whose crashes all were.
func TestMemoryCauseRemedies(t *testing.T) {
	templates := []Template{{Atespace: "a", Name: "mcp", GoldenError: "GoldenActorCrashed: golden actor crashed before its snapshot was taken: killed for exceeding its memory limit"}}
	g := find(t, NeedsAttention(Inputs{Templates: templates, TemplatesRead: true, Now: now}), "goldenSnapshotFailed:a/mcp")
	if !strings.HasPrefix(g.NextStep, "Recreate the template with a higher memory limit") || strings.Contains(g.Reading, "GoldenActorCrashed") ||
		!strings.HasPrefix(g.Reading, "Its golden actor was killed for exceeding its memory limit") || strings.Contains(g.NextStep, "killed") {
		t.Errorf("golden = %+v", g)
	}
	actors := []Actor{
		{Atespace: "a", Name: "m", Template: Ref{"a", "big"}, State: StateCrashed, Crash: &Crash{Message: memoryLimitMessage}},
		{Atespace: "a", Name: "o", Template: Ref{"a", "other"}, State: StateCrashed, Crash: &Crash{Message: "gVisor sandbox exited"}},
	}
	c := find(t, NeedsAttention(Inputs{Actors: actors, ActorsRead: true, Now: now}), RuleCrashedActors)
	for _, grp := range c.Groups {
		memory := grp.Subject.Name == "big"
		if (grp.Cause == CauseMemoryLimit) != memory || (grp.NextStep == CrashedMemoryNextStep) != memory || (grp.Command == revertCommand) != memory || (grp.ThenCommand == retemplateCommand) != memory {
			t.Errorf("group %s = %+v", grp.Subject.Name, grp)
		}
	}
}

// A restarted worker's lost actors that are already deleting or reverting
// get no revert: Substrate refuses one during a delete, and a revert runs.
func TestRestartedWorkerDoesNotRevertDeletingActors(t *testing.T) {
	restarting := worker("r", "p", WorkerActive, 8, 1)
	restarting.RegisteredEpoch, restarting.ObservedEpoch = 5, 4
	rows := NeedsAttention(Inputs{
		Workers: []Worker{restarting}, WorkersRead: true,
		Actors: []Actor{{Atespace: "a", Name: "leaving", State: StateDeleting, Assignment: &Assignment{Worker: "r", Epoch: 4}}}, ActorsRead: true, Now: now,
	})
	r := find(t, rows, "workerRestarting:r")
	if r.Command != "" || strings.Contains(r.NextStep, "Revert") {
		t.Errorf("a deleting actor's row = %+v", r)
	}
}

func TestPoolFindingUsesControllerDiagnosis(t *testing.T) {
	broken := Pool{
		Namespace: "ns", Name: "broken", Desired: i64(3), Health: "unhealthy",
		HealthReason: "SandboxConfigNotFound", HealthDetail: "SandboxConfig gvisor-v2 was not found.",
	}
	in := Inputs{Pools: []Pool{broken}, PoolsUsable: true, Now: now}
	pools := JoinPools(in)
	if pools[0].Capacity != "" {
		t.Fatalf("capacity from unread readiness: %+v", pools[0])
	}
	finding := PoolAttention(in, pools[0])
	if finding == nil || finding.Severity != SeverityCritical || finding.Reading != broken.HealthDetail || finding.Title != "ns / broken · Sandbox configuration missing" {
		t.Fatalf("controller diagnosis: %+v", finding)
	}
	fleet := find(t, NeedsAttention(in), finding.ID)
	if fleet.Severity != finding.Severity || fleet.Reading != finding.Reading {
		t.Fatalf("fleet and detail differ: %+v vs %+v", fleet, finding)
	}
}

func TestWorkerAttentionUsesStrongestFindingOnce(t *testing.T) {
	w := Worker{Name: "w", Namespace: "ns", Pool: "p", Pod: "pod", State: WorkerDraining, UpdateTime: now.Add(-time.Minute)}
	assigned := []Actor{{Name: "a", State: StateRunning, Assignment: &Assignment{Worker: w.Name, Epoch: 1}}}
	in := Inputs{Now: now, ActorsRead: true, WorkersRead: true, Actors: assigned, Workers: []Worker{w}}
	if row := WorkerAttention(in, w, assigned); row == nil || row.Severity != SeverityInfo {
		t.Fatalf("in-budget drain = %+v", row)
	}
	w.UpdateTime = now.Add(-2 * DefaultDrainGrace)
	if row := WorkerAttention(in, w, assigned); row == nil || row.Severity != SeverityWarning {
		t.Fatalf("overdue drain = %+v", row)
	}
	w.RegisteredEpoch = 2
	w.ObservedEpoch = 1
	row := WorkerAttention(in, w, assigned)
	if row == nil || row.Severity != SeverityCritical || row.Rule != RuleWorkerRestarting {
		t.Fatalf("lost sandboxes outrank the overdue drain: %+v", row)
	}
	in.Workers[0] = w
	if rows := workerRows(in); len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("worker emitted multiple findings, or disagreed with detail: %+v", rows)
	}
}

func TestWorkerAttentionWithAnIncompleteActorList(t *testing.T) {
	w := Worker{Name: "w", Pod: "pod", State: WorkerActive, RegisteredEpoch: 2, ObservedEpoch: 1, UpdateTime: now}
	in := Inputs{ActorsRead: true, Now: now}
	if row := WorkerAttention(in, w, nil); row == nil || !strings.Contains(row.Reading, "Actor coverage is incomplete") || strings.Contains(row.Reading, "No actor still assigned") {
		t.Errorf("restarting with unknown assignments: %+v", row)
	}
	if reading := WorkerReadingOf(w, nil, false, nil); reading.Lost != nil || reading.Assigned != nil || !strings.Contains(reading.Reading, "unknown") {
		t.Errorf("uncertain worker counts: %+v", reading)
	}
	w.State, w.ObservedEpoch, w.UpdateTime = WorkerDraining, 2, now.Add(-2*DefaultDrainGrace)
	if row := WorkerAttention(in, w, nil); row == nil || row.Rule != RuleWorkerDraining || !strings.Contains(row.Reading, "total still assigned is unknown") {
		t.Errorf("drain with unknown assignments: %+v", row)
	}
}

func TestWorkerAttentionExcludesSuspendedActors(t *testing.T) {
	for state, rule := range map[string]string{WorkerUnavailable: RuleWorkerUnavailable, WorkerDraining: RuleWorkerDraining} {
		t.Run(state, func(t *testing.T) {
			w := Worker{Name: "w", Pod: "pod", State: state, UpdateTime: now.Add(-10 * time.Minute)}
			running := Actor{Name: "running", State: StateRunning, Assignment: &Assignment{Worker: w.Name}}
			suspended := Actor{Name: "suspended", State: StateSuspended, Assignment: running.Assignment}
			in := Inputs{Now: now, ActorsRead: true, ActorsComplete: true, WorkersRead: true}
			row := WorkerAttention(in, w, []Actor{suspended, running})
			if row == nil || row.Rule != rule || row.Count != 1 || len(row.Sample) != 1 || row.Sample[0].Name != running.Name {
				t.Fatalf("worker finding = %+v, want only the running actor", row)
			}
			hasRule := func(a Actor) bool {
				return slices.ContainsFunc(ActorDetailAttention(in, a, &w), func(row Attention) bool { return row.Rule == rule })
			}
			if !hasRule(running) || hasRule(suspended) {
				t.Errorf("worker finding must apply to the running actor only")
			}
			if w.State == WorkerDraining && WorkerAttention(in, w, []Actor{suspended}) != nil {
				t.Errorf("a draining worker with only a suspended actor has no affected actors")
			}
		})
	}
}

func TestPoolFullCheckRequiresCompleteWorkersOrPoolVerdicts(t *testing.T) {
	for _, tc := range []struct {
		name    string
		in      Inputs
		ranFull bool
		ranPool bool
	}{
		{name: "only Kubernetes pools", in: Inputs{PoolsUsable: true}},
		{name: "incomplete workers", in: Inputs{WorkersRead: true}},
		{name: "complete workers", in: Inputs{WorkersRead: true, WorkersComplete: true}, ranFull: true},
		{name: "node-only Prometheus", in: Inputs{Service: &Service{Read: true, Nodes: map[string]NodeService{
			"node": {Verdict: ServiceNoUploadsOverdue},
		}}}},
		{name: "unknown pool verdict", in: Inputs{Service: &Service{Read: true, Pools: map[string]PoolService{
			"ns/pool": {Verdict: ServiceFreeActorSlots}, "ns/other": {Verdict: ServiceUnknown},
		}}}},
		{name: "all pool verdicts", in: Inputs{Service: &Service{Read: true, Pools: map[string]PoolService{
			"ns/pool": {Verdict: ServiceFreeActorSlots}, "ns/other": {Verdict: ServiceNoFreeActorSlots},
		}}}, ranFull: true, ranPool: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := map[string]bool{RulePoolFull: tc.ranFull, CheckPoolService: tc.ranPool}
			for _, c := range Checks(tc.in) {
				if ran, ok := want[c.Rule]; ok && c.Ran != ran {
					t.Errorf("%+v, want Ran %v", c, ran)
				}
				if tc.name == "node-only Prometheus" && c.Rule == RuleNodeUploadsOverdue && !c.Ran {
					t.Errorf("node-only Prometheus should still check uploads: %+v", c)
				}
			}
		})
	}
}
