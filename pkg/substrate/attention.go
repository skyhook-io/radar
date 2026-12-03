package substrate

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/timeutil"
)

// Severities of a needs-attention row, the house's four steps.
const (
	// SeverityCritical: something is already lost or down.
	SeverityCritical = "critical"
	// SeverityAlert: at risk, nothing lost yet.
	SeverityAlert   = "alert"
	SeverityWarning = "warning"
	// SeverityInfo: expected and still within its budget, shown so the
	// operator knows it is in progress.
	SeverityInfo = "info"
)

var severityRank = map[string]int{SeverityCritical: 0, SeverityAlert: 1, SeverityWarning: 2, SeverityInfo: 3}

// Needs-attention rules.
const (
	RuleCrashedActors     = "crashedActors"
	RuleStuckTransition   = "stuckTransition"
	RuleGoldenFailed      = "goldenSnapshotFailed"
	RuleNoMatchingPool    = "noMatchingPool"
	RuleMissingTemplate   = "missingTemplate"
	RuleWorkerUnavailable = "workerUnavailable"
	RuleWorkerDraining    = "workerDraining"
	RuleWorkerRestarting  = "workerRestarting"
	RulePoolShort         = "poolShort"
	RulePoolFull          = "poolFull"
	// RulePoolNoRoom: a pool's free slots lack the CPU or memory an actor of
	// any template that can run on it books.
	RulePoolNoRoom    = "poolNoRoom"
	RuleUploadOverdue = "uploadOverdue"
	// RuleNodeUploadsOverdue is atelet's own count of uploads past their
	// deadline, read from Prometheus.
	RuleNodeUploadsOverdue = "nodeUploadsOverdue"
)

// Thresholds a state must hold, at least, before it needs attention.
const (
	StuckAfter       = 5 * time.Minute
	UnavailableAfter = 5 * time.Minute
	// DefaultDrainGrace is the termination grace Substrate gives worker Pods
	// (workerpool_apply.go), used when Radar cannot read the Pod's own
	// deadline. The worker allows its applications 30 minutes of it.
	DefaultDrainGrace = 60 * time.Minute
	// UploadPendingAfter is how long a suspended actor with a pending newest
	// snapshot must have gone without an update before it is listed. It is
	// Radar's threshold on the actor's last change, not Substrate's upload
	// deadline, which atelet tracks (RuleNodeUploadsOverdue).
	UploadPendingAfter   = 10 * time.Minute
	attentionSampleLimit = 20
)

// Subject kinds name the workspace objects and filtered actor lists a finding links to.
const (
	SubjectActor         = "Actor"
	SubjectActorTemplate = "ActorTemplate"
	SubjectWorker        = "Worker"
	SubjectWorkerPool    = "WorkerPool"
	SubjectNode          = "Node"
	SubjectPod           = "Pod"
	SubjectActors        = "Actors"
)

// Subject is what a row or link points at. Kind is Actor, ActorTemplate,
// Worker, WorkerPool, Node, Pod, or Actors (a filtered actor list, with
// Filter holding the /actors query parameters).
type Subject struct {
	Kind      string            `json:"kind"`
	Atespace  string            `json:"atespace,omitempty"`
	Namespace string            `json:"namespace,omitempty"`
	Name      string            `json:"name,omitempty"`
	Filter    map[string]string `json:"filter,omitempty"`
}

// Tally is a count of one thing: actors per template, crashes per message.
type Tally struct {
	Subject *Subject `json:"subject,omitempty"`
	Text    string   `json:"text,omitempty"`
	Count   int      `json:"count"`
	// Cause is what every crash in a template group shares, when Substrate's
	// messages name one: CauseMemoryLimit. Absent otherwise.
	Cause string `json:"cause,omitempty"`
	// NextStep and Command are the group's remedy when Cause names one;
	// ThenCommand runs after Command when the remedy takes two.
	NextStep    string `json:"nextStep,omitempty"`
	Command     string `json:"command,omitempty"`
	ThenCommand string `json:"thenCommand,omitempty"`
	// Kagent: some actor in the group is kagent's (a session or a sandbox),
	// which kagent recovers itself. No command is offered, since one command
	// runs for every actor in the group, and NextStep names kagent.
	Kagent bool `json:"kagent,omitempty"`
}

// Attention is one needs-attention row.
type Attention struct {
	// ID is stable across reads for the same rule and subject.
	ID       string `json:"id"`
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	Title    string `json:"title"`
	// Reading is what Radar read, in a sentence.
	Reading string `json:"reading"`
	// NextStep is one action in a short sentence.
	NextStep string `json:"nextStep"`
	// Command runs the next step, when one command does; absent otherwise. A
	// row covering several actors writes <name> and <atespace> for them;
	// ActorAttention fills them in.
	Command string `json:"command,omitempty"`
	// ThenCommand runs after Command when the step takes two, as a
	// memory-limit crash's revert and then its template update.
	ThenCommand string  `json:"thenCommand,omitempty"`
	Subject     Subject `json:"subject"`
	// Related are links beside the subject, such as a worker's Pod and node.
	Related []Subject `json:"related,omitempty"`
	// Count is how many things the row covers (actors, workers).
	Count int `json:"count"`
	// Since is the newest change among them, for ordering; it is a lower
	// bound on how long the condition has held.
	Since time.Time `json:"since,omitzero"`
	// Groups breaks the count down by subject, such as crashes by template.
	Groups []Tally `json:"groups,omitempty"`
	// Messages are the most common Substrate messages, largest first.
	Messages []Tally `json:"messages,omitempty"`
	// Nodes breaks an upload row down by the node holding the files, most
	// actors first.
	Nodes []UploadNode `json:"nodes,omitempty"`
	// Sample is up to 20 of the actors covered, for display. Which actors a
	// row covers is ActorAttention's to say, not the sample's.
	Sample []Ref `json:"sample,omitempty"`

	// key is the rule's subject: the state, node, worker or template a
	// membership predicate compares against. epoch is a restarting worker's
	// registered epoch.
	key   string
	epoch int64
}

// Node states of an upload row's node, from Radar's Node cache.
const (
	NodeReady    = "ready"
	NodeNotReady = "notReady"
	// NodeGone: Radar's Node list was read and does not hold it.
	NodeGone = "gone"
	// NodeUnknown: Nodes were not read, or Substrate names no node.
	NodeUnknown = "unknown"
)

// UploadNode is one node's share of the snapshots not yet stored.
type UploadNode struct {
	// Node is empty when Substrate names none.
	Node  string `json:"node"`
	State string `json:"state"`
	Count int    `json:"count"`
	// Oldest is the earliest last update among them; the wait is at least
	// since then.
	Oldest time.Time `json:"oldest,omitzero"`
}

// Inputs holds the rules' evidence. Read/Usable allows partial results.
// Complete permits conclusions that require the whole list.
type Inputs struct {
	Actors     []Actor
	ActorsRead bool
	// ActorsComplete permits exact assignment counts and fleet-wide absence claims.
	ActorsComplete bool
	Templates      []Template
	TemplatesRead  bool
	Workers        []Worker
	WorkersRead    bool
	// WorkersComplete allows the worker registry to establish a pool shortfall
	// or absence of free slots.
	WorkersComplete bool
	Pools           []Pool
	// TemplatesComplete: every template was read, none denied, so a template
	// an actor names and the list lacks does not exist.
	TemplatesComplete bool
	// PoolsUsable: some WorkerPools were read. PoolsComplete: all of them,
	// which a rule needs before it says no pool exists.
	PoolsUsable   bool
	PoolsComplete bool
	// NodeReady maps each Kubernetes Node to its Ready condition; nil when
	// Nodes were not read.
	NodeReady map[string]bool
	// WorkerPods are the worker Pods Radar's cache holds: the evidence for
	// whether Kubernetes or Substrate holds an unavailable worker back, and a
	// draining Pod's deadline.
	WorkerPods WorkerPods
	// Service is what Prometheus says about delivery; nil when not queried.
	Service *Service
	Now     time.Time
}

// Service is Substrate's own measurements of pools and nodes, from
// Prometheus. Pools and Nodes hold only subjects Radar asked about.
type Service struct {
	// Read: Prometheus was connected and queried. Why says why not.
	Read bool
	Why  string
	// Collecting: not read only because Radar's first collection from a
	// connected Prometheus has not answered yet; a later read has it.
	Collecting bool
	// ReadAt is when the answer was collected; it may be up to a minute old.
	ReadAt time.Time
	// Window is the range the resume and crash facts cover, such as 1h.
	Window string
	Pools  map[string]PoolService
	Nodes  map[string]NodeService
}

// Pool service verdicts, the pool verdicts of Radar's Substrate metrics.
const (
	ServiceWorkerShortfall      = "workerShortfall"
	ServiceNoFreeActorSlots     = "noFreeActorSlots"
	ServiceFreeActorSlots       = "freeActorSlots"
	ServiceNoSchedulableWorkers = "noSchedulableWorkers"
	ServiceUploadsOverdue       = "uploadsOverdue"
	ServiceNoUploadsOverdue     = "noUploadsOverdue"
	ServiceUnknown              = "unknown"
)

// PoolService is one pool's verdict and facts. A nil fact is unknown: not
// collected, no series, or the query failed; Reason says which when the
// verdict is unknown.
type PoolService struct {
	Verdict string `json:"verdict"`
	Reason  string `json:"reason,omitempty"`
	// ResumeP95Seconds and FailedResumesPercent cover resumes placed on the
	// pool; a resume that fails before placement names no pool.
	ResumeP95Seconds     *float64 `json:"resumeP95Seconds,omitempty"`
	FailedResumesPercent *float64 `json:"failedResumesPercent,omitempty"`
	Crashes              *float64 `json:"crashes,omitempty"`
	// SchedulableWorkers out of DesiredWorkers, when the pool is short.
	SchedulableWorkers *float64 `json:"schedulableWorkers,omitempty"`
	DesiredWorkers     *float64 `json:"desiredWorkers,omitempty"`
}

// NodeService is one node's snapshot upload verdict.
type NodeService struct {
	Verdict string
	Reason  string
	// OverdueUploads is atelet's count of uploads past their deadline, by
	// band (1m_to_5m, 5m_to_15m, over_15m).
	OverdueUploads *float64
	Bands          map[string]float64
	// OldestUnsavedSeconds is the oldest actor state on the node not yet in
	// durable storage, whatever the actor's state.
	OldestUnsavedSeconds *float64
}

// ruleRank orders rows of one severity: what already broke actors first,
// what may lose state last.
var ruleRank = map[string]int{
	RuleCrashedActors: 0, RuleNoMatchingPool: 1, RuleMissingTemplate: 2,
	RuleWorkerUnavailable: 3, RuleWorkerDraining: 4, RuleWorkerRestarting: 5,
	RulePoolShort: 6, RulePoolFull: 7, RulePoolNoRoom: 8,
	RuleStuckTransition: 9, RuleGoldenFailed: 10, RuleNodeUploadsOverdue: 11, RuleUploadOverdue: 12,
}

// NeedsAttention applies every rule whose inputs were read (Checks lists
// them): critical first, then alert, warning and info, then by rule
// (ruleRank), then newest first.
func NeedsAttention(in Inputs) []Attention {
	out := []Attention{}
	if in.ActorsRead {
		out = append(out, crashedActors(in)...)
		out = append(out, stuckTransitions(in)...)
		out = append(out, uploadsOverdue(in)...)
		if in.TemplatesComplete {
			out = append(out, missingTemplates(in)...)
		}
	}
	if in.TemplatesRead {
		out = append(out, goldenFailed(in)...)
		if in.PoolsComplete {
			out = append(out, noMatchingPool(in)...)
		}
	}
	if in.WorkersRead {
		out = append(out, workerRows(in)...)
	}
	if in.PoolsUsable || in.WorkersRead || serviceRead(in) {
		out = append(out, poolRows(in)...)
	}
	if serviceRead(in) {
		out = append(out, nodeUploadRows(in)...)
	}
	sortAttention(out)
	return out
}

func sortAttention(out []Attention) {
	slices.SortStableFunc(out, func(a, b Attention) int {
		if c := cmp.Compare(severityRank[a.Severity], severityRank[b.Severity]); c != 0 {
			return c
		}
		if c := cmp.Compare(ruleRank[a.Rule], ruleRank[b.Rule]); c != 0 {
			return c
		}
		if c := b.Since.Compare(a.Since); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// ActorDetailAttention evaluates the fresh actor independently of fleet findings.
func ActorDetailAttention(in Inputs, a Actor, worker *Worker) []Attention {
	in.Actors = []Actor{a}
	in.ActorsRead, in.ActorsComplete = true, false
	rows := crashedActors(in)
	rows = append(rows, stuckTransitions(in)...)
	rows = append(rows, uploadsOverdue(in)...)
	if in.TemplatesComplete {
		rows = append(rows, missingTemplates(in)...)
	}
	rows = append(rows, goldenFailed(in)...)
	if in.TemplatesRead && in.PoolsComplete {
		rows = append(rows, noMatchingPool(in)...)
	}
	if worker != nil {
		// A stronger finding for a different worker, or another actor on this
		// worker, must not decide what this actor's detail reports.
		if row := WorkerAttention(in, *worker, in.Actors); row != nil {
			if impact := WorkerImpactOf(a, *worker, in.WorkerPods); impact != nil {
				row.NextStep, row.Command = impact.NextStep, impact.Command
			}
			rows = append(rows, *row)
		}
	}
	sortAttention(rows)
	return ActorAttention(rows, a, in.Templates, in.Now)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func refName(r Ref) string { return r.Atespace + " / " + r.Name }

func tallies(counts map[string]int, subjects map[string]*Subject, limit int) []Tally {
	keys := slices.Collect(maps.Keys(counts))
	slices.SortFunc(keys, func(a, b string) int {
		if c := cmp.Compare(counts[b], counts[a]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	if limit > 0 && len(keys) > limit {
		keys = keys[:limit]
	}
	out := make([]Tally, 0, len(keys))
	for _, k := range keys {
		t := Tally{Count: counts[k]}
		if s := subjects[k]; s != nil {
			t.Subject = s
		} else {
			t.Text = k
		}
		out = append(out, t)
	}
	return out
}

func newestFirst(actors []Actor) {
	slices.SortFunc(actors, func(a, b Actor) int {
		if c := b.UpdateTime.Compare(a.UpdateTime); c != 0 {
			return c
		}
		return strings.Compare(a.Atespace+"/"+a.Name, b.Atespace+"/"+b.Name)
	})
}

func sample(actors []Actor) []Ref {
	n := min(len(actors), attentionSampleLimit)
	out := make([]Ref, 0, n)
	for _, a := range actors[:n] {
		out = append(out, a.Ref())
	}
	return out
}

func crashTime(a Actor) time.Time {
	if a.Crash != nil && !a.Crash.Time.IsZero() {
		return a.Crash.Time
	}
	return a.UpdateTime
}

// Rule 1: crashed actors, one row, grouped by template.
func crashedActors(in Inputs) []Attention {
	var crashed []Actor
	byTemplate := map[string]int{}
	templateSubjects := map[string]*Subject{}
	messages := map[string]int{}
	// mixed holds the templates with a crash that is not a memory-limit kill.
	mixed := map[string]bool{}
	// kagentCrashed holds each template's crashed actors kagent runs, which
	// kagent recovers itself.
	kagentCrashed := map[string][]Actor{}
	var kagentAll []Actor
	for _, a := range in.Actors {
		if a.State != StateCrashed {
			continue
		}
		// A failed golden build's actor is its template's row: moving or
		// reverting it leaves the template's terminal error in place.
		if in.TemplatesRead && failedGoldenBuilder(a, in.Templates) != nil {
			continue
		}
		crashed = append(crashed, a)
		key := a.Template.Atespace + "/" + a.Template.Name
		byTemplate[key]++
		templateSubjects[key] = &Subject{Kind: SubjectActorTemplate, Atespace: a.Template.Atespace, Name: a.Template.Name}
		msg := ""
		if a.Crash != nil {
			msg = a.Crash.Message
		}
		if !IsMemoryLimitCrash(a) {
			mixed[key] = true
		}
		if isKagent(a) {
			kagentCrashed[key] = append(kagentCrashed[key], a)
			kagentAll = append(kagentAll, a)
		}
		if msg == "" {
			msg = "No crash message"
		}
		messages[msg]++
	}
	if len(crashed) == 0 {
		return nil
	}
	slices.SortFunc(crashed, func(a, b Actor) int {
		if c := crashTime(b).Compare(crashTime(a)); c != 0 {
			return c
		}
		return strings.Compare(a.Atespace+"/"+a.Name, b.Atespace+"/"+b.Name)
	})
	groups := tallies(byTemplate, templateSubjects, 0)
	allMemory := true
	for i := range groups {
		key := groups[i].Subject.Atespace + "/" + groups[i].Subject.Name
		if mixed[key] {
			allMemory = false
		} else {
			groups[i].Cause, groups[i].NextStep, groups[i].Command, groups[i].ThenCommand = CauseMemoryLimit, CrashedMemoryNextStep, revertCommand, retemplateCommand
		}
		// A group's command runs for each of its actors, so it is offered
		// only when kagent runs none of them.
		if k := kagentCrashed[key]; len(k) > 0 {
			sessions, sandboxes := kagentCounts(k)
			groups[i].Kagent = true
			groups[i].Command, groups[i].ThenCommand = "", ""
			if len(k) == groups[i].Count {
				groups[i].NextStep = kagentStep(sessions, sandboxes, false)
			} else {
				if groups[i].NextStep == "" {
					groups[i].NextStep = crashedNextStep
				}
				groups[i].NextStep += kagentAsideOf(sessions, sandboxes)
			}
		}
	}
	nextStep, command, then := crashedNextStep, revertCommand, ""
	sessions, sandboxes := kagentCounts(kagentAll)
	switch {
	case len(kagentAll) == len(crashed):
		nextStep, command = kagentStep(sessions, sandboxes, false), ""
	case len(kagentAll) > 0:
		nextStep += kagentAsideOf(sessions, sandboxes)
		command = ""
	case allMemory:
		nextStep, command, then = CrashedMemoryNextStep, revertCommand, retemplateCommand
	}
	// Which template most crashes share is Groups' to say, beside the title.
	title := plural(len(crashed), "actor is crashed", "actors are crashed")
	latest := crashed[0]
	reading := fmt.Sprintf("Latest: %s", refName(latest.Ref()))
	if latest.Crash != nil && latest.Crash.Message != "" {
		reading += ". Substrate's message: " + latest.Crash.Message
	}
	return []Attention{{
		ID: RuleCrashedActors, Rule: RuleCrashedActors, Severity: SeverityCritical,
		Title: title, Reading: reading,
		NextStep: nextStep, Command: command, ThenCommand: then,
		Subject: Subject{Kind: SubjectActors, Filter: map[string]string{"state": StateCrashed}},
		Count:   len(crashed), Since: crashTime(latest),
		Groups: groups, Messages: tallies(messages, nil, 3), Sample: sample(crashed),
	}}
}

// Crash causes Radar can name from Substrate's message.
const (
	// CauseMemoryLimit: the worker killed the sandbox for exceeding the
	// actor's memory limit.
	CauseMemoryLimit = "memoryLimit"
)

// memoryLimitMessage is the worker's crash report for a sandbox it killed
// over its memory limit, alone or wrapping the exit error.
const memoryLimitMessage = "killed for exceeding its memory limit"

// IsMemoryLimitCrash reports a crashed actor whose worker killed it for
// exceeding its memory limit.
func IsMemoryLimitCrash(a Actor) bool {
	return a.State == StateCrashed && a.Crash != nil && strings.Contains(a.Crash.Message, memoryLimitMessage)
}

// The crashed next steps offer only what can be done after a crash: Substrate
// clears the worker assignment, so no worker holds the actor's output.
const (
	crashedNextStep = "Fix the cause Substrate's crash message names, then revert each actor to its newest stored generation."
	// CrashedMemoryNextStep is the step for memory-limit kills. Templates
	// cannot be edited, but an actor's template can be changed. A snapshot
	// stamped with the template it was taken under restores only its volumes
	// under another (Substrate's templateReplaced); an unstamped one restores
	// whole, so the group step says "may".
	CrashedMemoryNextStep = "Revert the actors, move them to a template with more memory and identical volumes, mounts and snapshot location, then resume. Snapshots may keep only volumes."
	// crashedActorNextStep is crashedNextStep on one actor's own page.
	crashedActorNextStep = "Fix the cause Substrate's crash message names, then revert this actor to its newest stored generation."
)

// Commands of the next steps, in kubectl ate's and kubectl's own syntax.
const (
	revertCommand     = "kubectl ate revert actor <name> -a <atespace>"
	retemplateCommand = "kubectl ate update actor <name> -a <atespace> --template <new-template>"
	resumeCommand     = "kubectl ate resume actor <name> -a <atespace>"
	suspendCommand    = "kubectl ate suspend actor <name> -a <atespace>"
	apiServerLogs     = "kubectl logs -n ate-system deploy/ate-api-server"
	controllerLogs    = "kubectl logs -n ate-system deploy/ate-controller"
	describePodFmt    = "kubectl describe pod %s -n %s"
	getPodFmt         = "kubectl get pod %s -n %s"
)

// CrashedMemoryActorStep is the memory-limit remedy on a's own page, worded
// by the snapshot its revert keeps (RecoverySource) and what that snapshot
// restores under the new template. The page also says what the snapshot
// holds and how it resumes as things stand ("holds memory"), so a step that
// loses some of it says the move is what drops it: the two never read as
// contradicting each other. A snapshot stamped with its template restores
// only its volumes under another (templateReplaced); an unstamped one
// restores whole.
func CrashedMemoryActorStep(a Actor) string {
	const step = "Revert, move to a template with more memory and identical volumes, mounts and snapshot location, then resume."
	src := RecoverySource(a)
	switch {
	case src == nil:
		return step + " No stored snapshot, so it boots fresh."
	case src.Fidelity == FidelityVolumes:
		return step + " It resumes from its volumes."
	case src.ActorTemplateUID != "" && src.Fidelity == FidelityMemory:
		return step + " The move drops saved memory and files."
	case src.ActorTemplateUID != "" && src.Fidelity == FidelityRootFS:
		return step + " The move drops its saved files."
	case src.ActorTemplateUID != "":
		return step + " The move keeps only its volumes."
	case src.Fidelity == FidelityRootFS:
		return step + " It resumes from its saved files."
	case src.Fidelity == FidelityMemory:
		return step + " It resumes from memory on a compatible runtime."
	}
	return step + " What it restores is unknown: no snapshot fidelity."
}

// CrashedMemoryCommand updates the actor to a new template after it reverts to suspended.
func CrashedMemoryCommand(a Actor) string { return forActor(retemplateCommand, a) }

// RevertCommand reverts the actor to suspended.
func RevertCommand(a Actor) string { return forActor(revertCommand, a) }

func forActor(command string, a Actor) string {
	return strings.NewReplacer("<name>", a.Name, "<atespace>", a.Atespace).Replace(command)
}

// stuckNextStep follows what each state holds: a resume or suspend continues
// only on the next call; a revert or delete is the API server's to finish,
// whether or not the actor still holds a worker.
var stuckNextStep = map[string]string{
	StateResuming:   "Resume each again: Substrate continues an unfinished resume only on the next resume call. If it stalls again, read its worker's log.",
	StateSuspending: "Suspend each again: Substrate continues an unfinished suspend only on the next suspend call. If it stalls again, read its worker's log.",
	StateReverting:  "Read the Substrate API server's log for the revert.",
	StateDeleting:   "Read the Substrate API server's log for the delete.",
}

// stuckActorNextStep is stuckNextStep on one actor's own page.
var stuckActorNextStep = map[string]string{
	StateResuming:   "Resume it again: Substrate continues an unfinished resume only on the next resume call. If it stalls again, read its worker's log.",
	StateSuspending: "Suspend it again: Substrate continues an unfinished suspend only on the next suspend call. If it stalls again, read its worker's log.",
	StateReverting:  stuckNextStep[StateReverting],
	StateDeleting:   stuckNextStep[StateDeleting],
}

var stuckCommand = map[string]string{
	StateResuming: resumeCommand, StateSuspending: suspendCommand,
	StateReverting: apiServerLogs, StateDeleting: apiServerLogs,
}

// stuckWhere groups a stuck state's actors by the worker they wait on
// (WaitingOn), largest first, and says it in a sentence: "2 placed and
// restoring on agent-ns/worker-1; 1 on agent-ns/worker-3."
func stuckWhere(state string, actors []Actor) ([]Tally, string) {
	counts := map[string]int{}
	subjects := map[string]*Subject{}
	unrecorded := 0
	for _, a := range actors {
		w := WaitingOn(a)
		if w == nil || w.Worker == nil {
			if state == StateResuming || state == StateSuspending {
				unrecorded++
			}
			continue
		}
		key := w.Worker.Namespace + "/" + w.Worker.Pod
		counts[key]++
		subjects[key] = &Subject{Kind: SubjectWorker, Namespace: w.Worker.Namespace, Name: w.Worker.Pod}
	}
	if len(counts) == 0 && unrecorded == 0 {
		return nil, ""
	}
	groups := tallies(counts, subjects, 0)
	verb := map[string]string{StateResuming: "placed and restoring", StateSuspending: "checkpointing"}[state]
	// One namespace is said once, not before every Pod.
	namespaces := map[string]bool{}
	for _, g := range groups {
		namespaces[g.Subject.Namespace] = true
	}
	var parts []string
	for i, g := range groups {
		// Four or more workers: three by name, then the rest counted. A
		// fourth alone is named rather than called "1 more worker".
		if i == 3 && len(groups) > 4 {
			parts = append(parts, fmt.Sprintf("%d on %d more workers", sumCounts(groups[3:]), len(groups)-3))
			break
		}
		name := g.Subject.Name
		if len(namespaces) > 1 {
			name = g.Subject.Namespace + "/" + name
		}
		if i == 0 {
			parts = append(parts, fmt.Sprintf("%d %s on %s", g.Count, verb, name))
		} else {
			parts = append(parts, fmt.Sprintf("%d on %s", g.Count, name))
		}
	}
	if unrecorded > 0 {
		parts = append(parts, fmt.Sprintf("%d with no worker recorded", unrecorded))
	}
	where := strings.Join(parts, "; ")
	if len(namespaces) == 1 {
		for ns := range namespaces {
			where += " (namespace " + ns + ")"
		}
	}
	return groups, where + ". "
}

func sumCounts(ts []Tally) int {
	n := 0
	for _, t := range ts {
		n += t.Count
	}
	return n
}

// Rule 2: actors held in a transition longer than StuckAfter, one row per state.
func stuckTransitions(in Inputs) []Attention {
	byState := map[string][]Actor{}
	for _, a := range in.Actors {
		if stuck(a, in.Now) {
			byState[a.State] = append(byState[a.State], a)
		}
	}
	var out []Attention
	for _, state := range slices.Sorted(maps.Keys(byState)) {
		actors := byState[state]
		newestFirst(actors)
		oldest := actors[len(actors)-1]
		groups, where := stuckWhere(state, actors)
		out = append(out, Attention{
			ID: RuleStuckTransition + ":" + state, Rule: RuleStuckTransition, Severity: SeverityWarning, key: state,
			Title:    fmt.Sprintf("%s %s for more than %s", plural(len(actors), "actor has been", "actors have been"), state, timeutil.FormatAgeShort(StuckAfter)),
			Reading:  fmt.Sprintf("%sThe longest, %s, has been %s for at least %s.", where, refName(oldest.Ref()), state, timeutil.FormatAgeShort(HeldFor(oldest.UpdateTime, in.Now))),
			NextStep: stuckNextStep[state], Command: stuckCommand[state],
			Subject: Subject{Kind: SubjectActors, Filter: map[string]string{"state": state}},
			Count:   len(actors), Since: actors[0].UpdateTime, Sample: sample(actors), Groups: groups,
		})
	}
	return out
}

// IsStuck reports an actor held in a transition longer than StuckAfter, the
// stuckTransition rule's own test.
func IsStuck(a Actor, now time.Time) bool { return stuck(a, now) }

func stuck(a Actor, now time.Time) bool {
	return transitional[a.State] && HeldFor(a.UpdateTime, now) > StuckAfter
}

// uploadOverdue reports a suspended actor whose newest snapshot is pending
// upload and which was last updated more than UploadPendingAfter ago, and the
// node holding its files.
func uploadOverdue(a Actor, now time.Time) (string, bool) {
	if a.State != StateSuspended {
		return "", false
	}
	s := NewestSnapshot(a)
	if s == nil || s.Durable != DurablePending || HeldFor(a.UpdateTime, now) <= UploadPendingAfter {
		return "", false
	}
	return cmp.Or(s.Locality, ActorNode(a)), true
}

// Rule 8: suspended actors whose newest snapshot is pending upload, last
// updated more than UploadPendingAfter ago, one row with a per-node
// breakdown. An alert however long it waits, critical when a node holding
// the only copy is NotReady or gone. It
// reads the API only: an actor that keeps resuming and suspending resets its
// update time and never shows here, which is what atelet's own durability
// clock (RuleNodeUploadsOverdue) covers.
func uploadsOverdue(in Inputs) []Attention {
	var actors []Actor
	byNode := map[string]*UploadNode{}
	for _, a := range in.Actors {
		node, ok := uploadOverdue(a, in.Now)
		if !ok {
			continue
		}
		actors = append(actors, a)
		n := byNode[node]
		if n == nil {
			n = &UploadNode{Node: node, State: nodeState(in.NodeReady, node)}
			byNode[node] = n
		}
		n.Count++
		if n.Oldest.IsZero() || a.UpdateTime.Before(n.Oldest) {
			n.Oldest = a.UpdateTime
		}
	}
	if len(actors) == 0 {
		return nil
	}
	newestFirst(actors)
	nodes := make([]UploadNode, 0, len(byNode))
	for _, n := range byNode {
		nodes = append(nodes, *n)
	}
	slices.SortFunc(nodes, func(a, b UploadNode) int {
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return strings.Compare(a.Node, b.Node)
	})
	oldestWait := HeldFor(actors[len(actors)-1].UpdateTime, in.Now)

	title := "1 suspended actor's newest snapshot is pending upload"
	if len(actors) > 1 {
		title = fmt.Sprintf("%d suspended actors' newest snapshots are pending upload", len(actors))
	}
	// The first sentence is what the row shows; the mechanics follow it.
	reading := fmt.Sprintf("Until each is stored, its state is only on its node; the oldest was last updated %s ago.", timeutil.FormatAgeShort(oldestWait))
	reading += fmt.Sprintf(" Each is suspended with its newest snapshot pending upload and was last updated at least %s ago. Substrate does not record when an upload started.", timeutil.FormatAgeShort(UploadPendingAfter))
	// Nothing is lost while the node holding the files is up, however long
	// the wait: alert. A node that is down may have taken them: critical.
	severity := SeverityAlert
	var lost []string
	for _, n := range nodes {
		switch n.State {
		case NodeNotReady:
			lost = append(lost, n.Node+" is NotReady")
		case NodeGone:
			lost = append(lost, n.Node+" is gone")
		}
	}
	if len(lost) > 0 {
		severity = SeverityCritical
		reading = "Node " + strings.Join(lost, ", node ") + ", so the snapshots it holds may be lost. " + reading
	}
	return []Attention{{
		ID: RuleUploadOverdue, Rule: RuleUploadOverdue, Severity: severity,
		Title:    title,
		Reading:  reading,
		NextStep: "Keep these nodes until the uploads finish, and check that each node's atelet can reach object storage.",
		Subject:  Subject{Kind: SubjectActors, Filter: map[string]string{"state": StateSuspended}},
		Count:    len(actors), Since: actors[0].UpdateTime, Nodes: nodes, Sample: sample(actors),
	}}
}

func nodeState(ready map[string]bool, node string) string {
	if ready == nil || node == "" {
		return NodeUnknown
	}
	r, ok := ready[node]
	switch {
	case !ok:
		return NodeGone
	case r:
		return NodeReady
	}
	return NodeNotReady
}

// Rule 3: templates whose golden snapshot failed terminally.
func goldenFailed(in Inputs) []Attention {
	var out []Attention
	for _, t := range in.Templates {
		g := GoldenOf(t)
		if g.State != GoldenFailed {
			continue
		}
		step := "Fix the cause in Substrate's message, then recreate the template: templates can't be edited, and each new one gets a golden snapshot build."
		reading := "Substrate's message: " + GoldenMessage(g.Error) + ". Substrate does not retry a failed build."
		// The cause leads, once; Substrate's own words follow it.
		if g.Cause == CauseMemoryLimit {
			step = "Recreate the template with a higher memory limit; templates can't be edited."
			reading = "Its golden actor was killed for exceeding its memory limit before the snapshot was taken. Substrate does not retry a failed build. Substrate's message: " + GoldenMessage(g.Error) + "."
		}
		out = append(out, Attention{
			ID: RuleGoldenFailed + ":" + t.Atespace + "/" + t.Name, Rule: RuleGoldenFailed, Severity: SeverityWarning,
			Title:    fmt.Sprintf("%s has no golden snapshot, so new actors not seeded from a tag start from a cold boot", refName(t.Ref())),
			Reading:  reading,
			NextStep: step,
			Subject:  Subject{Kind: SubjectActorTemplate, Atespace: t.Atespace, Name: t.Name},
			Count:    1, Since: t.UpdateTime,
		})
	}
	return out
}

// GoldenBuilderOf returns the template a builds the golden snapshot of:
// Substrate creates that actor in the template's atespace, named the
// template's UID.
func GoldenBuilderOf(a Actor, templates []Template) *Template {
	for i := range templates {
		if t := &templates[i]; t.UID != "" && t.UID == a.Name && t.Atespace == a.Atespace {
			return t
		}
	}
	return nil
}

func failedGoldenBuilder(a Actor, templates []Template) *Template {
	if t := GoldenBuilderOf(a, templates); t != nil && GoldenOf(*t).State == GoldenFailed {
		return t
	}
	return nil
}

// GoldenMessage is a golden snapshot error without Substrate's reason code:
// its template reconciler records "<Reason>: <message>".
func GoldenMessage(err string) string {
	reason, msg, ok := strings.Cut(err, ": ")
	if !ok || reason == "" || strings.ContainsAny(reason, " .") || reason[0] < 'A' || reason[0] > 'Z' {
		return err
	}
	return msg
}

// Rule 4: templates whose selector matches no known pool.
func noMatchingPool(in Inputs) []Attention {
	pools := KnownPools(in.Pools, in.Workers)
	waiting := map[Ref]int{}
	if in.ActorsRead {
		for _, a := range in.Actors {
			if a.State != StateRunning {
				waiting[a.Template]++
			}
		}
	}
	var out []Attention
	for _, t := range in.Templates {
		if len(MatchingPools(t, pools)) > 0 {
			continue
		}
		// Nothing it runs is lost, but nothing of it can be placed: alert,
		// with or without actors waiting.
		reading := "No pool's labels match its worker selector, so Substrate can place none of its actors"
		if n := waiting[t.Ref()]; n > 0 {
			reading += fmt.Sprintf(", and %s not running", plural(n, "of them is", "of them are"))
		}
		reading += "."
		if GoldenOf(t).State == GoldenBuilding {
			reading += " Its golden snapshot cannot be built either: the build runs on a worker too."
		}
		out = append(out, Attention{
			ID: RuleNoMatchingPool + ":" + t.Atespace + "/" + t.Name, Rule: RuleNoMatchingPool, Severity: SeverityAlert, key: t.Atespace + "/" + t.Name,
			Title:    fmt.Sprintf("No pool matches the selector of %s", refName(t.Ref())),
			Reading:  reading,
			NextStep: "Label a pool to match the template's worker selector, or recreate the template with a selector a pool matches.",
			Subject:  Subject{Kind: SubjectActorTemplate, Atespace: t.Atespace, Name: t.Name},
			Count:    1, Since: t.UpdateTime,
		})
	}
	return out
}

// actorsByWorker groups the actors holding a worker by its name, newest
// first, in one pass.
func actorsByWorker(actors []Actor) map[string][]Actor {
	out := map[string][]Actor{}
	for _, a := range actors {
		if a.Assignment != nil && a.Assignment.Worker != "" {
			out[a.Assignment.Worker] = append(out[a.Assignment.Worker], a)
		}
	}
	for _, as := range out {
		newestFirst(as)
	}
	return out
}

// workerActors links to the actors on w that its state affects that way.
func workerActors(w Worker, impact string) Subject {
	return Subject{Kind: SubjectActors, Filter: map[string]string{"pool": w.PoolRef().Key(), "worker": w.Pod, "impact": impact}}
}

// LostActors are the actors assigned to w that ran under an earlier process
// of it (ImpactRestarted): their sandboxes are gone.
func LostActors(w Worker, assigned []Actor) []Actor {
	var lost []Actor
	for _, a := range assigned {
		if WorkerImpactKind(a, w) == ImpactRestarted {
			lost = append(lost, a)
		}
	}
	return lost
}

func workerSubjects(w Worker) (Subject, []Subject) {
	related := []Subject{{Kind: SubjectPod, Namespace: w.Namespace, Name: w.Pod}, {Kind: SubjectWorkerPool, Namespace: w.Namespace, Name: w.Pool}}
	if w.Node != "" {
		related = append(related, Subject{Kind: SubjectNode, Name: w.Node})
	}
	return Subject{Kind: SubjectWorker, Namespace: w.Namespace, Name: w.Pod}, related
}

// Rules 5 and 6: workers unavailable or draining too long, and workers whose
// process restarted before Substrate released the actors it ran.
func workerRows(in Inputs) []Attention {
	var out []Attention
	var byWorker map[string][]Actor
	if in.ActorsRead {
		byWorker = actorsByWorker(in.Actors)
	}
	for _, w := range in.Workers {
		if row := WorkerAttention(in, w, byWorker[w.Name]); row != nil {
			out = append(out, *row)
		}
	}
	return out
}

// WorkerAttention returns the strongest finding for a worker and its assignments.
func WorkerAttention(in Inputs, w Worker, assigned []Actor) *Attention {
	if (w.State == WorkerUnavailable || w.State == WorkerDraining) && slices.ContainsFunc(assigned, func(a Actor) bool { return a.State == StateSuspended }) {
		assigned = slices.DeleteFunc(slices.Clone(assigned), func(a Actor) bool { return a.State == StateSuspended })
	}
	var out []Attention
	subject, related := workerSubjects(w)
	held := HeldFor(w.UpdateTime, in.Now)
	switch {
	case w.State == WorkerUnavailable && held > UnavailableAfter:
		// At risk, not yet lost: Substrate still records its actors as
		// assigned. One tone whether or not any are, as on its chip.
		podState := in.WorkerPods.PodStateOf(w)
		title := fmt.Sprintf("Worker %s has been unavailable for at least %s", w.Pod, timeutil.FormatAgeShort(held))
		// The title names the actors; the reading leads with the cause.
		reading := workerUnavailableCause[podState] + " Substrate places no new actors on it."
		rowRelated := related
		if len(assigned) > 0 {
			title = fmt.Sprintf("%s still assigned to %s, unavailable for at least %s", plural(len(assigned), "actor is", "actors are"), w.Pod, timeutil.FormatAgeShort(held))
			if !in.ActorsComplete {
				title = "At least " + title
			}
			rowRelated = append([]Subject{workerActors(w, ImpactUnavailable)}, related...)
		}
		step := workerUnavailableStep[podState]
		out = append(out, Attention{
			ID: RuleWorkerUnavailable + ":" + w.Name, Rule: RuleWorkerUnavailable, Severity: SeverityAlert, key: w.Name,
			Title:    title,
			Reading:  reading,
			NextStep: step.text, Command: step.command(w),
			Subject: subject, Related: rowRelated, Count: max(len(assigned), 1), Since: w.UpdateTime, Sample: sample(assigned),
		})
	case w.State == WorkerDraining && (len(assigned) > 0 || !in.ActorsComplete):
		out = append(out, drainingRow(in, w, held, assigned, subject, related))
	}
	if w.RegisteredEpoch > w.ObservedEpoch {
		lost := LostActors(w, assigned)
		row := Attention{
			ID: RuleWorkerRestarting + ":" + w.Name, Rule: RuleWorkerRestarting, Severity: SeverityWarning, key: w.Name, epoch: w.RegisteredEpoch,
			Title:    fmt.Sprintf("Worker %s's registration is being reconciled", w.Pod),
			Reading:  fmt.Sprintf("No actor still assigned ran under the worker's earlier process. Substrate has not yet reconciled its registration (registered epoch %d, observed %d).", w.RegisteredEpoch, w.ObservedEpoch),
			NextStep: "Wait a few minutes for Substrate to reconcile the worker; if it does not, read the Substrate API server's log.",
			Command:  apiServerLogs,
			Subject:  subject, Related: related, Count: 1, Since: w.UpdateTime,
		}
		if !in.ActorsComplete {
			row.Reading = fmt.Sprintf("Actor coverage is incomplete, so Radar cannot rule out actors that ran under the worker's earlier process. Substrate has not yet reconciled its registration (registered epoch %d, observed %d).", w.RegisteredEpoch, w.ObservedEpoch)
		}
		// The actors' sandboxes are already gone; Substrate only records it.
		if len(lost) > 0 {
			row.Severity = SeverityCritical
			row.Title = fmt.Sprintf("%s when %s restarted", plural(len(lost), "actor lost its sandbox", "actors lost their sandboxes"), w.Pod)
			// The title says they are lost; what the reader sees next is
			// that the lists may still call them running.
			lead := "They may still show running until Substrate reconciles the worker and marks them crashed."
			if len(lost) == 1 {
				lead = "It may still show running until Substrate reconciles the worker and marks it crashed."
			}
			row.Reading = fmt.Sprintf("%s %s under an earlier process of the worker, replaced at epoch %d; Substrate has observed epoch %d.",
				lead, plural(len(lost), "actor ran", "actors ran"), w.RegisteredEpoch, w.ObservedEpoch)
			if !in.ActorsComplete {
				row.Title = "At least " + row.Title
				row.Reading += " Other assigned actors may be outside the read."
			}
			row.NextStep, row.Command = lostActorsStep(lost)
			row.Subject = workerActors(w, ImpactRestarted)
			row.Related = append([]Subject{subject}, related...)
			row.Count, row.Sample = len(lost), sample(lost)
		}
		out = append(out, row)
	}
	if len(out) == 0 {
		return nil
	}
	best := slices.MinFunc(out, func(a, b Attention) int {
		return cmp.Compare(severityRank[a.Severity], severityRank[b.Severity])
	})
	return &best
}

// workerUnavailableCause says, from the worker's Pod, which side holds an
// unavailable worker back: Substrate's controller marks a worker unavailable
// when its Pod stops being Ready with an IP, and available once it is again.
var workerUnavailableCause = map[string]string{
	PodNotReady: "Its Pod is not Ready, so Kubernetes is the cause.",
	PodNoIP:     "Its Pod has no IP, so Kubernetes is the cause.",
	PodReady:    "Its Pod is Ready with an IP, so Kubernetes is not the cause: Substrate's controller has not marked the worker available again.",
	PodUnread:   "Radar could not read its Pod, so it cannot tell whether the Pod is not Ready or Substrate's controller has not marked the worker available.",
}

type workerStep struct {
	text string
	// format takes the Pod's name and namespace; a fixed command has none.
	format string
}

func (s workerStep) command(w Worker) string {
	if strings.Contains(s.format, "%s") {
		return fmt.Sprintf(s.format, w.Pod, w.Namespace)
	}
	return s.format
}

var workerUnavailableStep = map[string]workerStep{
	PodNotReady: {"Find why the worker Pod is not Ready in its events and container statuses.", describePodFmt},
	PodNoIP:     {"Find why the worker Pod has no IP in its events.", describePodFmt},
	PodReady:    {"Read Substrate's controller log: it marks a worker available once its Pod is Ready with an IP.", controllerLogs},
	PodUnread:   {"Check whether the worker Pod is Ready; if it is, read Substrate's controller log.", getPodFmt},
}

// PoolSettleAfter allows time for new pools and scaling workers to become ready.
const PoolSettleAfter = 5 * time.Minute

// convergingReasons are pkg/health's WorkerPool readings of a controller still
// working toward the spec, not stuck.
var convergingReasons = map[string]string{"Pending": "pending", "Resolving": "resolving its sandbox classes", "Scaling down": "scaling down"}

// poolConverging reports a pool whose shortfall is expected for now: its
// health says it is converging, or it is younger than PoolSettleAfter.
func poolConverging(p Pool, now time.Time) (bool, string) {
	if p.HealthReason == "Scaling" {
		// No unready Pod yet: the controller is still creating the new ones.
		return p.Pods == nil || p.Pods.OldestNotReadySince.IsZero() ||
			HeldFor(p.Pods.OldestNotReadySince, now) < PoolSettleAfter, "scaling"
	}
	if why, ok := convergingReasons[p.HealthReason]; ok {
		return true, why
	}
	if !p.CreateTime.IsZero() && HeldFor(p.CreateTime, now) < PoolSettleAfter {
		return true, "less than " + timeutil.FormatAgeShort(PoolSettleAfter) + " old"
	}
	return false, ""
}

// Rule 7: pools short of workers, with no free actor slots, or whose free
// slots lack the CPU or memory for an actor, from the inventory and, when
// Prometheus was read, Substrate's own pool verdicts. One row per pool: a
// verdict confirms an inventory row or stands alone.
func poolRows(in Inputs) []Attention {
	var out []Attention
	for _, r := range JoinPools(in) {
		if row := PoolAttention(in, r); row != nil {
			out = append(out, *row)
		}
	}
	return out
}

// PoolAttention is the finding for one pool, shared by fleet and detail reads.
func PoolAttention(in Inputs, r PoolRow) *Attention {
	subject := Subject{Kind: SubjectWorkerPool, Namespace: r.Namespace, Name: r.Name}
	name := r.Namespace + " / " + r.Name
	var ps PoolService
	var hasSvc bool
	if serviceRead(in) {
		ps, hasSvc = in.Service.Pools[r.Ref().Key()]
	}
	var row *Attention
	switch r.Capacity {
	case CapacityShort:
		desired := *r.Kubernetes.Desired
		taking, _ := r.Kubernetes.ReadyWorkers()
		source := "ready"
		if r.Placement != nil && r.Placement.Complete {
			taking = int64(r.Placement.Workers.Active)
			source = "active"
		}
		severity := SeverityWarning
		reading := fmt.Sprintf("%d of %d desired workers are %s.", taking, desired, source)
		if pods := r.Kubernetes.Pods; pods != nil {
			if !pods.OldestNotReadySince.IsZero() {
				reading += " A worker Pod has been not Ready for " + timeutil.FormatAgeShort(HeldFor(pods.OldestNotReadySince, in.Now)) + "."
			}
			if int64(pods.Created) < desired {
				reading += fmt.Sprintf(" Kubernetes has created %d of %d worker Pods.", pods.Created, desired)
			}
			if reported := r.Kubernetes.ReportedReady; reported != nil && int64(pods.Ready) != *reported {
				reading += fmt.Sprintf(" Radar holds %d ready worker Pods; the WorkerPool's status says %d.", pods.Ready, *reported)
			}
		}
		reading += " New and resuming actors may wait or fail to start."
		if converging, why := poolConverging(*r.Kubernetes, in.Now); converging {
			reading += " The pool is " + why + ", so this may be temporary."
		} else if taking == 0 {
			severity = SeverityCritical
		}
		row = &Attention{
			ID: RulePoolShort + ":" + r.Ref().Key(), Rule: RulePoolShort, Severity: severity,
			Title:    name + " is short of workers",
			Reading:  reading,
			NextStep: "Open the pool: compare its worker Pods with Substrate's worker states to see which side is missing.",
			Subject:  subject, Count: int(desired - taking),
		}
	case CapacityFull:
		row = &Attention{
			ID: RulePoolFull + ":" + r.Ref().Key(), Rule: RulePoolFull, Severity: SeverityWarning,
			Title:    name + " has no free actor slots",
			Reading:  fmt.Sprintf("None of its %s has a free actor slot, so Substrate places no more actors on it. New actors whose selectors match only this pool cannot start.", plural(r.Placement.Workers.Active, "active worker", "active workers")),
			NextStep: "Add workers to the pool, or let templates select another pool.",
			Subject:  subject, Count: r.Placement.Workers.Active,
		}
	case CapacityNoRoom:
		row = noRoomRow(in, r, name, subject)
	}
	if hasSvc {
		row = withPoolVerdict(row, ps, name, subject, r.Ref())
	}
	if k := r.Kubernetes; k != nil && (k.Health == "unhealthy" || k.Health == "degraded" && k.HealthDetail != "") {
		severity := SeverityWarning
		if k.Health == "unhealthy" {
			severity = SeverityCritical
		}
		if row != nil && severityRank[row.Severity] < severityRank[severity] {
			return row
		}
		if row == nil {
			row = &Attention{ID: RulePoolShort + ":" + r.Ref().Key(), Rule: RulePoolShort, Subject: subject}
		}
		row.Severity = severity
		row.Title = name + " · Sandbox configuration unresolved"
		row.NextStep = "Review the sandbox class conditions and check the requested SandboxConfig."
		if k.HealthDetail != "" {
			row.Reading = k.HealthDetail
		}
		switch k.HealthReason {
		case "SandboxConfigNotFound":
			row.Title = name + " · Sandbox configuration missing"
			row.NextStep = "Restore the missing SandboxConfig or select an existing configuration for this sandbox class."
		case "Provisioning stalled":
			row.Title = name + " · Provisioning stalled"
			row.NextStep = "Check the Substrate controller logs for worker Deployment creation errors."
		}
	}
	return row
}

// lackingWords names what a pool's free slots lack, as a reading says it.
var lackingWords = map[string]string{LackingCPU: "CPU", LackingMemory: "memory", LackingCPUAndMemory: "CPU or memory"}

// noRoomRow is a pool whose active workers have free slots but not the CPU or
// memory an actor of any template that can run on it books. Like a full pool,
// it places nothing new and loses nothing: a warning.
func noRoomRow(in Inputs, r PoolRow, name string, subject Subject) *Attention {
	what := lackingWords[r.Lacking]
	templates, asks := "the template that can run on it", "the worker would book at least"
	if r.room.templates > 1 {
		templates, asks = fmt.Sprintf("any of the %d templates that can run on it", r.room.templates), "the smallest booking is"
	}
	reading := fmt.Sprintf("None of its active workers with a free actor slot has the %s left to start a fresh actor of %s.", what, templates)
	if r.Lacking != LackingMemory && r.room.ask.CPUMillicores > r.room.unbooked.CPUMillicores {
		reading += fmt.Sprintf(" The most CPU unbooked on such a worker is %s; %s %s.", cpuText(r.room.unbooked.CPUMillicores), asks, cpuText(r.room.ask.CPUMillicores))
	}
	if r.Lacking != LackingCPU && r.room.ask.MemoryBytes > r.room.unbooked.MemoryBytes {
		reading += fmt.Sprintf(" The most memory unbooked on such a worker is %s; %s %s.", bytesText(r.room.unbooked.MemoryBytes), asks, bytesText(r.room.ask.MemoryBytes))
	}
	limits := map[string]string{LackingCPU: "lower CPU limits", LackingMemory: "lower memory limits", LackingCPUAndMemory: "lower CPU and memory limits"}[r.Lacking]
	step := fmt.Sprintf("Add workers to the pool, or give its templates %s (templates can't be edited: recreate them).", limits)
	// kagent makes an agent's templates from its Helm values, so lowering
	// them there is the change that sticks.
	if in.ActorsRead && kagentSessionsRunOn(in, subject) {
		values := map[string]string{LackingCPU: "config.runtimeDefaults.cpu (and .memory)", LackingMemory: "config.runtimeDefaults.memory (and .cpu)", LackingCPUAndMemory: "config.runtimeDefaults.cpu and .memory"}[r.Lacking]
		step = fmt.Sprintf("Add workers, or for actors that look like kagent sessions, check kagent's %s before lowering limits.", values)
	}
	return &Attention{
		ID: RulePoolNoRoom + ":" + r.Ref().Key(), Rule: RulePoolNoRoom, Severity: SeverityWarning,
		Title:    fmt.Sprintf("%s has no %s left for another actor", name, what),
		Reading:  reading,
		NextStep: step,
		Subject:  subject, Count: r.Placement.Workers.Active,
	}
}

// kagentSessionsRunOn reports a kagent chat session whose template can run
// on the pool: an Agent's templates take their limits from kagent's
// config.runtimeDefaults; a standalone sandbox's are not known to.
func kagentSessionsRunOn(in Inputs, pool Subject) bool {
	var labels map[string]string
	for _, p := range KnownPools(in.Pools, in.Workers) {
		if p.Ref.Namespace == pool.Namespace && p.Ref.Name == pool.Name {
			labels = p.Labels
		}
	}
	runs := map[Ref]bool{}
	for _, t := range in.Templates {
		runs[t.Ref()] = SelectorMatches(t.WorkerSelector, labels)
	}
	for _, a := range in.Actors {
		if isKagent(a) && !isKagentSandbox(a) && runs[a.Template] {
			return true
		}
	}
	return false
}

// cpuText is millicores in words: "1 CPU", "1.5 CPU", "930m CPU".
func cpuText(m int64) string {
	switch {
	case m%1000 == 0:
		return fmt.Sprintf("%d CPU", m/1000)
	case m > 1000 && m%100 == 0:
		return fmt.Sprintf("%.1f CPU", float64(m)/1000)
	}
	return fmt.Sprintf("%dm CPU", m)
}

// bytesText is a memory amount in binary units: "1Gi", "1.5Gi", "512Mi".
func bytesText(b int64) string {
	switch {
	case b >= 1<<30 && b%(1<<30) == 0:
		return fmt.Sprintf("%dGi", b>>30)
	case b >= 1<<30:
		return fmt.Sprintf("%.1fGi", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%dMi", b>>20)
	}
	return fmt.Sprintf("%d bytes", b)
}

// withPoolVerdict folds Substrate's pool verdict into the inventory row, or
// makes a row from a definite verdict the inventory did not raise.
func withPoolVerdict(row *Attention, ps PoolService, name string, subject Subject, ref PoolRef) *Attention {
	switch ps.Verdict {
	case ServiceWorkerShortfall:
		confirm := "Substrate's own capacity alert condition has held for 5 minutes: fewer schedulable workers than desired"
		if ps.SchedulableWorkers != nil && ps.DesiredWorkers != nil {
			confirm += fmt.Sprintf(" (%.0f of %.0f)", *ps.SchedulableWorkers, *ps.DesiredWorkers)
		}
		confirm += "."
		if row != nil && row.Rule == RulePoolShort {
			row.Reading += " " + confirm
			return row
		}
		count := 1
		if ps.SchedulableWorkers != nil && ps.DesiredWorkers != nil && *ps.DesiredWorkers > *ps.SchedulableWorkers {
			count = int(*ps.DesiredWorkers - *ps.SchedulableWorkers)
		}
		return &Attention{
			ID: RulePoolShort + ":" + ref.Key(), Rule: RulePoolShort, Severity: SeverityWarning,
			Title: name + " is short of workers", Reading: confirm + " New and resuming actors may wait or fail to start.",
			NextStep: "Open the pool: its charts show which workers Substrate counts and when the shortfall began.",
			Subject:  subject, Count: count,
		}
	case ServiceNoSchedulableWorkers:
		if row != nil {
			row.Reading += " Substrate's API servers count no schedulable worker of a known sandbox class in it."
			row.Severity = SeverityCritical
			return row
		}
		return &Attention{
			ID: RulePoolShort + ":" + ref.Key(), Rule: RulePoolShort, Severity: SeverityCritical,
			Title:    name + " has no schedulable workers",
			Reading:  "Substrate's API servers count no schedulable worker of a known sandbox class in it, so Substrate places nothing on it.",
			NextStep: "Open the pool: compare its worker Pods with Substrate's worker states.",
			Subject:  subject, Count: 1,
		}
	case ServiceNoFreeActorSlots:
		if row != nil {
			if row.Rule == RulePoolFull {
				row.Reading += " Substrate's API servers agree: none sees a free slot."
			}
			return row
		}
		return &Attention{
			ID: RulePoolFull + ":" + ref.Key(), Rule: RulePoolFull, Severity: SeverityWarning,
			Title:    name + " has no free actor slots",
			Reading:  "No Substrate API server sees a free actor slot on its workers. New actors whose selectors match only this pool cannot start.",
			NextStep: "Add workers to the pool, or let templates select another pool.",
			Subject:  subject, Count: 1,
		}
	}
	return row
}

func serviceRead(in Inputs) bool { return in.Service != nil && in.Service.Read }

// RuleNodeUploadsOverdue: nodes whose atelet counts snapshot uploads past
// their deadline. atelet's clock runs from when the state stopped being
// durable, across suspend and resume cycles, so it covers active actors the
// API-only upload rule cannot.
func nodeUploadRows(in Inputs) []Attention {
	var out []Attention
	for _, node := range slices.Sorted(maps.Keys(in.Service.Nodes)) {
		ns := in.Service.Nodes[node]
		if ns.Verdict != ServiceUploadsOverdue || ns.OverdueUploads == nil {
			continue
		}
		n := int(*ns.OverdueUploads)
		reading := fmt.Sprintf("atelet on this node counts %s past their deadline", plural(n, "snapshot upload", "snapshot uploads"))
		state := nodeState(in.NodeReady, node)
		if len(ns.Bands) > 0 {
			var parts []string
			for _, b := range []string{"over_15m", "5m_to_15m", "1m_to_5m"} {
				if v := ns.Bands[b]; v > 0 {
					parts = append(parts, fmt.Sprintf("%.0f %s", v, strings.ReplaceAll(strings.ReplaceAll(b, "_to_", "–"), "_", " ")))
				}
			}
			if len(parts) > 0 {
				reading += " (" + strings.Join(parts, ", ") + " overdue)"
			}
		}
		reading += ". Until they are stored, that actor state is only on this node."
		if ns.OldestUnsavedSeconds != nil {
			reading += " The oldest state not yet stored is " + timeutil.FormatAgeShort(time.Duration(*ns.OldestUnsavedSeconds*float64(time.Second))) + " old."
		}
		// As with the API's own upload rule: alert while the node is up,
		// critical once it is down.
		severity := SeverityAlert
		switch state {
		case NodeNotReady:
			severity, reading = SeverityCritical, "The node is NotReady, so the actor state not yet stored there may be lost. "+reading
		case NodeGone:
			severity, reading = SeverityCritical, "The node is gone, so the actor state not yet stored there may be lost. "+reading
		}
		out = append(out, Attention{
			ID: RuleNodeUploadsOverdue + ":" + node, Rule: RuleNodeUploadsOverdue, Severity: severity, key: node,
			Title:    "Snapshot uploads are overdue on " + node,
			Reading:  reading,
			NextStep: "Keep the node until its uploads finish, and check that its atelet can reach object storage: open the node's Substrate charts.",
			Subject:  Subject{Kind: SubjectNode, Name: node}, Count: n,
		})
	}
	return out
}

// RuleMissingTemplate: actors naming a template Substrate does not have.
// Resuming one fails before its state changes, so it stays as it is and no
// other rule sees it. Only on a complete template read: a denied or partial
// list cannot tell a missing template from one Radar did not see.
func missingTemplates(in Inputs) []Attention {
	have := map[Ref]bool{}
	for _, t := range in.Templates {
		have[t.Ref()] = true
	}
	byTemplate := map[Ref][]Actor{}
	for _, a := range in.Actors {
		if !have[a.Template] {
			byTemplate[a.Template] = append(byTemplate[a.Template], a)
		}
	}
	var out []Attention
	for _, ref := range slices.SortedFunc(maps.Keys(byTemplate), func(a, b Ref) int { return strings.Compare(a.Atespace+"/"+a.Name, b.Atespace+"/"+b.Name) }) {
		actors := byTemplate[ref]
		newestFirst(actors)
		out = append(out, Attention{
			ID: RuleMissingTemplate + ":" + ref.Atespace + "/" + ref.Name, Rule: RuleMissingTemplate, Severity: SeverityWarning, key: ref.Atespace + "/" + ref.Name,
			Title:    fmt.Sprintf("%s %s, which Substrate does not have", plural(len(actors), "actor uses template", "actors use template"), refName(ref)),
			Reading:  "Substrate refuses to resume an actor whose template is gone (FailedPrecondition) without changing its state, so these stay as they are. Deleting a template does not delete its actors.",
			NextStep: "Recreate the template under the same atespace and name, or delete the actors.",
			Subject:  Subject{Kind: SubjectActors, Filter: map[string]string{"template": ref.Atespace + "/" + ref.Name}},
			Count:    len(actors), Since: actors[0].UpdateTime, Sample: sample(actors),
		})
	}
	return out
}

// drainingRow reads a draining worker that still holds actors. Draining only
// stops new placements: Substrate does not suspend or move the actors. They
// run until their applications shut down or someone suspends or deletes
// them; when the Pod is gone Substrate crashes any still assigned. So it is
// informational until the Pod's termination deadline, and stalled after it.
func drainingRow(in Inputs, w Worker, held time.Duration, assigned []Actor, subject Subject, related []Subject) Attention {
	pod, _ := in.WorkerPods.Of(w)
	deadline, known := pod.Deadline, !pod.Deadline.IsZero()
	if !known && !w.UpdateTime.IsZero() {
		deadline = w.UpdateTime.Add(DefaultDrainGrace)
	}
	// The row shows its first sentence: when the Pod goes, and what happens
	// to the actors then. How draining works follows it.
	const crashes = "once the Pod is gone, Substrate marks any actor still assigned crashed."
	how := fmt.Sprintf(" Draining stops new placements; it does not suspend or move actors. %s still assigned and run until their applications shut down, or until someone suspends or deletes them.", plural(len(assigned), "actor is", "actors are"))
	row := Attention{
		ID: RuleWorkerDraining + ":" + w.Name, Rule: RuleWorkerDraining, Severity: SeverityInfo, key: w.Name,
		Title:   fmt.Sprintf("Worker %s is draining with %s", w.Pod, plural(len(assigned), "actor", "actors")),
		Subject: subject, Related: related, Count: len(assigned), Since: w.UpdateTime, Sample: sample(assigned),
	}
	switch {
	case deadline.IsZero():
		row.Reading = "Radar cannot tell when the drain began or when the Pod is killed; " + crashes + how
		row.NextStep = "Suspend any actor whose state must be kept before its worker Pod is gone."
	case in.Now.Before(deadline):
		when := "Its Pod's termination deadline is in " + timeutil.FormatAgeShort(deadline.Sub(in.Now)) + "; " + crashes
		if !known {
			when = "Radar cannot read the Pod's deadline; Substrate gives worker Pods " + timeutil.FormatAgeShort(DefaultDrainGrace) + ", which from the drain's start ends in about " + timeutil.FormatAgeShort(deadline.Sub(in.Now)) + ". Then, " + crashes
		}
		row.Reading = when + how
		row.NextStep = "Nothing to do unless an actor's state must be kept: suspend it before the deadline."
	default:
		row.Severity = SeverityWarning
		row.Title = fmt.Sprintf("Worker %s is past its Pod's termination deadline with %s", w.Pod, plural(len(assigned), "actor", "actors"))
		passed := "Its Pod's termination deadline passed " + timeutil.FormatAgeShort(in.Now.Sub(deadline)) + " ago; " + crashes
		if !known {
			passed = fmt.Sprintf("It has been draining for at least %s, longer than the %s Substrate gives worker Pods; Radar cannot read the Pod's own deadline. Then, %s", timeutil.FormatAgeShort(held), timeutil.FormatAgeShort(DefaultDrainGrace), crashes)
		}
		row.Reading = passed + how
		row.NextStep = "Check the worker Pod: whether it is still terminating, and the worker's log for applications that did not stop."
	}
	if !in.ActorsComplete {
		row.Title = fmt.Sprintf("Worker %s is draining", w.Pod)
		if row.Severity == SeverityWarning {
			row.Title = fmt.Sprintf("Worker %s is past its Pod's termination deadline", w.Pod)
		}
		row.Reading = strings.TrimSuffix(row.Reading, how) + " Draining stops new placements. The actor read is incomplete, so the total still assigned is unknown."
		if len(assigned) > 0 {
			row.Reading += fmt.Sprintf(" Radar read %s still assigned.", plural(len(assigned), "actor", "actors"))
		}
		row.Count = max(len(assigned), 1)
	}
	if row.Severity == SeverityInfo {
		row.NextStep = "Check the phases of assigned actors. Running actors can be suspended to keep their state before the Pod is gone."
	}
	return row
}

// Check is one needs-attention rule and whether it ran on this read.
type Check struct {
	// Rule is an attention rule or CheckPoolService.
	Rule  string `json:"rule"`
	Label string `json:"label"`
	Ran   bool   `json:"ran"`
	// Why says what was missing when it did not run.
	Why string `json:"why,omitempty"`
	// Collecting: it did not run only because its input is still being
	// collected (Service.Collecting); it runs on a later read.
	Collecting bool `json:"collecting,omitempty"`
}

// NotAssessed are health surfaces no check reads, so an empty list never
// means they are healthy.
var NotAssessed = []string{
	"API operation errors (resume, suspend and tag calls)",
	"Resumes that fail before placement for the actor's own reasons, such as its selector, snapshot or runtime fitting no worker",
	"Request routing and egress",
	"Worker log collection",
}

// CheckPoolService tracks whether pool capacity verdicts were read from Prometheus.
const CheckPoolService = "poolService"

// Checks lists the rules and whether each ran on these inputs, so an empty
// NeedsAttention can say which checks found nothing.
func Checks(in Inputs) []Check {
	type req = struct {
		ok         bool
		why        string
		collecting bool
	}
	need := func(rule, label string, reqs ...req) Check {
		for _, r := range reqs {
			if !r.ok {
				return Check{Rule: rule, Label: label, Why: r.why, Collecting: r.collecting}
			}
		}
		return Check{Rule: rule, Label: label, Ran: true}
	}
	actors := req{ok: in.ActorsRead, why: "actors were not read"}
	templates := req{ok: in.TemplatesRead, why: "templates were not read"}
	templatesAll := req{ok: in.TemplatesComplete, why: "the template list is incomplete"}
	workers := req{ok: in.WorkersRead, why: "workers were not read"}
	workersAll := req{ok: in.WorkersComplete, why: "the worker list is incomplete"}
	poolsAll := req{ok: in.PoolsComplete, why: "the WorkerPool list is incomplete"}
	pools := req{ok: in.PoolsUsable || in.WorkersRead, why: "neither WorkerPools nor workers were read"}
	svcWhy := "Prometheus was not queried"
	if in.Service != nil && in.Service.Why != "" {
		svcWhy = in.Service.Why
	}
	svc := req{ok: serviceRead(in), why: svcWhy, collecting: in.Service != nil && in.Service.Collecting}
	poolSvc := svc
	if svc.ok {
		poolSvc.ok = len(in.Service.Pools) > 0
		for _, pool := range in.Service.Pools {
			if pool.Verdict == "" || pool.Verdict == ServiceUnknown {
				poolSvc.ok = false
				break
			}
		}
		poolSvc.why = "Prometheus pool verdicts are incomplete"
	}
	nodes := req{ok: svc.ok && len(in.Service.Nodes) > 0, why: "no node holding actor state was known"}
	if nodes.ok {
		for _, node := range in.Service.Nodes {
			if node.Verdict == "" || node.Verdict == ServiceUnknown {
				nodes.ok = false
				nodes.why = "Prometheus node upload verdicts are incomplete"
				break
			}
		}
	}
	return []Check{
		need(RuleCrashedActors, "Crashed actors", actors),
		need(RuleStuckTransition, "Actors stuck resuming, suspending, reverting or deleting", actors),
		need(RuleUploadOverdue, "Suspended actors with a snapshot pending upload", actors),
		need(RuleMissingTemplate, "Actors whose template is gone", actors, templatesAll),
		need(RuleGoldenFailed, "Failed golden snapshots", templates),
		need(RuleNoMatchingPool, "Templates whose selector matches no pool", templates, poolsAll),
		need(RuleWorkerUnavailable, "Unavailable workers", workers),
		need(RuleWorkerDraining, "Draining workers", workers),
		need(RuleWorkerRestarting, "Worker registrations not yet reconciled", workers),
		need(RulePoolShort, "Pools short of workers", pools),
		need(RulePoolFull, "Pools with no free actor slots", req{ok: in.WorkersComplete || poolSvc.ok, why: "the worker list is incomplete and " + poolSvc.why, collecting: poolSvc.collecting}),
		need(RulePoolNoRoom, "Pools whose free slots lack the CPU or memory for an actor", workers, workersAll, templatesAll),
		need(CheckPoolService, "Substrate's pool capacity verdicts (Prometheus)", poolSvc),
		need(RuleNodeUploadsOverdue, "Overdue snapshot uploads per node (Prometheus)", svc, nodes),
	}
}

// ActorAttention returns the rows that cover actor a, judged by each rule's
// own predicate on a, which may be fresher than the read the rows came from.
// It specializes steps for that actor. A failed golden build supplies the
// template's finding in place of the builder's crash row.
func ActorAttention(rows []Attention, a Actor, templates []Template, now time.Time) []Attention {
	out := []Attention{}
	builds := failedGoldenBuilder(a, templates)
	for _, r := range rows {
		if builds != nil && r.Rule == RuleGoldenFailed && r.Subject.Atespace == builds.Atespace && r.Subject.Name == builds.Name {
			out = append(out, r)
			continue
		}
		if builds != nil && r.Rule == RuleCrashedActors {
			continue
		}
		if !covers(r, a, now) {
			continue
		}
		switch r.Rule {
		case RuleCrashedActors:
			r.NextStep, r.Command, r.ThenCommand = crashedActorNextStep, revertCommand, ""
			switch {
			case isKagent(a):
				r.NextStep, r.Command = KagentActorStep(a, IsMemoryLimitCrash(a)), ""
			case IsMemoryLimitCrash(a):
				r.NextStep, r.Command, r.ThenCommand = CrashedMemoryActorStep(a), revertCommand, retemplateCommand
			}
		case RuleStuckTransition:
			r.NextStep = stuckActorNextStep[r.key]
		}
		r.Command, r.ThenCommand = forActor(r.Command, a), forActor(r.ThenCommand, a)
		out = append(out, r)
	}
	return out
}

func covers(r Attention, a Actor, now time.Time) bool {
	worker := ""
	var epoch int64
	if a.Assignment != nil {
		worker, epoch = a.Assignment.Worker, a.Assignment.Epoch
	}
	switch r.Rule {
	case RuleCrashedActors:
		return a.State == StateCrashed
	case RuleStuckTransition:
		return a.State == r.key && stuck(a, now)
	case RuleUploadOverdue:
		_, ok := uploadOverdue(a, now)
		return ok
	case RuleNoMatchingPool:
		return a.State != StateRunning && a.Template.Atespace+"/"+a.Template.Name == r.key
	case RuleMissingTemplate:
		return a.Template.Atespace+"/"+a.Template.Name == r.key
	case RuleWorkerUnavailable, RuleWorkerDraining:
		return worker != "" && worker == r.key && a.State != StateSuspended
	case RuleWorkerRestarting:
		return worker != "" && worker == r.key && epoch > 0 && epoch < r.epoch && a.State != StateResuming && a.State != StateSuspended
	}
	return false
}

// ServiceSummary is the workspace's one-line reading of Service. When Read is
// false, the zero-valued counters carry no observations.
type ServiceSummary struct {
	Read bool   `json:"read"`
	Why  string `json:"why,omitempty"`
	// Collecting is Service.Collecting: the first collection has not
	// answered yet.
	Collecting bool      `json:"collecting,omitempty"`
	ReadAt     time.Time `json:"readAt,omitzero"`
	Window     string    `json:"window,omitempty"`
	// Crashes sums the pools that reported one; absent when none did.
	Crashes *float64 `json:"crashes,omitempty"`
	// SlowestResume is the pool with the highest resume p95.
	SlowestResume *PoolFact `json:"slowestResume,omitempty"`
	// MostFailedResumes is the pool with the highest positive failed-resume share.
	// Absent when no pool reported a positive share.
	MostFailedResumes *PoolFact `json:"mostFailedResumes,omitempty"`
	// PoolsUnknown counts pools Prometheus gave no verdict for.
	PoolsUnknown int `json:"poolsUnknown"`
	// NodesOverdue counts nodes whose atelet reports overdue uploads;
	// NodesUnknown those without a verdict.
	NodesOverdue int `json:"nodesOverdue"`
	NodesUnknown int `json:"nodesUnknown"`
}

// PoolFact is one pool's number.
type PoolFact struct {
	Pool  PoolRef `json:"pool"`
	Value float64 `json:"value"`
}

// SummarizeService reads the fleet out of the per-pool and per-node verdicts.
func SummarizeService(svc *Service) ServiceSummary {
	if svc == nil {
		return ServiceSummary{Why: "Prometheus was not queried"}
	}
	out := ServiceSummary{Read: svc.Read, Why: svc.Why, Collecting: svc.Collecting, ReadAt: svc.ReadAt, Window: svc.Window}
	for _, key := range slices.Sorted(maps.Keys(svc.Pools)) {
		ps := svc.Pools[key]
		ns, name, _ := strings.Cut(key, "/")
		ref := PoolRef{Namespace: ns, Name: name}
		if ps.Verdict == ServiceUnknown {
			out.PoolsUnknown++
		}
		if ps.Crashes != nil {
			total := *ps.Crashes
			if out.Crashes != nil {
				total += *out.Crashes
			}
			out.Crashes = &total
		}
		if v := ps.ResumeP95Seconds; v != nil && (out.SlowestResume == nil || *v > out.SlowestResume.Value) {
			out.SlowestResume = &PoolFact{Pool: ref, Value: *v}
		}
		if v := ps.FailedResumesPercent; v != nil && *v > 0 && (out.MostFailedResumes == nil || *v > out.MostFailedResumes.Value) {
			out.MostFailedResumes = &PoolFact{Pool: ref, Value: *v}
		}
	}
	for _, ns := range svc.Nodes {
		switch ns.Verdict {
		case ServiceUploadsOverdue:
			out.NodesOverdue++
		case ServiceUnknown:
			out.NodesUnknown++
		}
	}
	return out
}
