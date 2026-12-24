// Package sveltos implements pure Sveltos delivery evaluation, overview and
// detail projections, single-object drawer facts, reverse-lookup manager
// matching, and inline-config stripping over unstructured Kubernetes objects.
// Radar Hub imports these rules and types.
package sveltos

import (
	"errors"
	"slices"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// API groups and pause markers identify Sveltos objects and their managed clusters.
const (
	ConfigGroup         = "config.projectsveltos.io"
	ClusterGroup        = "lib.projectsveltos.io"
	CAPIGroup           = "cluster.x-k8s.io"
	PauseAnnotation     = gitops.SveltosPauseAnnotation
	CAPIPauseAnnotation = "cluster.x-k8s.io/paused"
	dryRunMessage       = "mode is DryRun. Nothing is reconciled"

	// DefaultByteBudget is the default pre-serialization JSON size cap (2 MiB).
	DefaultByteBudget = 2 << 20
	// minByteBudget is the minimum byte budget enforced by BuildProfileDetail (4 KiB).
	minByteBudget = 4 << 10
	// DefaultTargetsLimit is the default page size for BuildProfileDetail.
	DefaultTargetsLimit = 50
	// MaxTargetsLimit is the maximum page size for BuildProfileDetail.
	MaxTargetsLimit = 200
	// maxDiagnosticBytes caps repeated diagnostic strings (reasons, failure messages, annotations).
	maxDiagnosticBytes = 4096
	// maxSpecSummaryItems caps each SpecSummary list, selector collection, and profile dependency list.
	maxSpecSummaryItems = 50
	// maxEnvelopeAnnotations caps the number of annotations included in ProfileDetail.
	maxEnvelopeAnnotations = 50
	// maxEnvelopeLabels caps the number of labels included in ProfileDetail.
	maxEnvelopeLabels = 50
	// maxAutoEvidenceTargets caps automatic MCP evidence attachment when no target is selected.
	maxAutoEvidenceTargets = 10
	// maxAppliedResourcesPerTarget caps applied resources per target on ProfileDetail.
	maxAppliedResourcesPerTarget = 500
	// maxAppliedChartsPerTarget caps applied Helm charts per target on ProfileDetail.
	maxAppliedChartsPerTarget = 200
	// maxClusterAppliedResources caps total applied resources across groups on ClusterDetail.
	maxClusterAppliedResources = 2000
	// maxClusterAppliedCharts caps total applied Helm charts across groups on ClusterDetail.
	maxClusterAppliedCharts = 500
	// maxPlanEntriesPerTarget caps dry-run plan entries per target or plan group.
	maxPlanEntriesPerTarget = 500
	// maxPlanDiffBytes caps each individual unified diff string in a dry-run plan (8 KiB).
	maxPlanDiffBytes = 8 << 10
	// maxPlanTotalDiffBytes caps total unified diff bytes across a response (256 KiB).
	maxPlanTotalDiffBytes = 256 << 10
)

// ErrDetailTooLarge means the minimum response exceeds its byte budget.
var ErrDetailTooLarge = errors.New("Sveltos response exceeds byte budget")

const dryRunLabel = "Dry run · no new changes"

// TargetState describes the evaluated delivery state of a profile on one target cluster.
// Non-cleanup states are ordered worst-first in StateOrder.
type TargetState string

const (
	StateFailed        TargetState = "failed"
	StateConflict      TargetState = "conflict"
	StateWouldConflict TargetState = "would_conflict"
	StateBlocked       TargetState = "blocked"
	StateProvisioning  TargetState = "provisioning"
	StateWaiting       TargetState = "waiting"
	StateNotStarted    TargetState = "not_started"
	StateUnknown       TargetState = "unknown"
	StatePaused        TargetState = "paused"
	StateDryRun        TargetState = "dry_run"
	StateDelivered     TargetState = "delivered"
	// StateCleanup ranks after all non-cleanup states and is excluded from non-cleanup counters and Worst.
	StateCleanup TargetState = "cleanup"
)

var stateOrder = []TargetState{
	StateFailed,
	StateConflict,
	StateWouldConflict,
	StateBlocked,
	StateProvisioning,
	StateWaiting,
	StateNotStarted,
	StateUnknown,
	StatePaused,
	StateDryRun,
	StateDelivered,
}

// StateOrder lists all non-cleanup states from worst to best.
func StateOrder() []TargetState { return slices.Clone(stateOrder) }

// stateRank returns the worst-first sort rank of state. StateCleanup ranks
// immediately after those states; unrecognized or empty states rank last.
func stateRank(state TargetState) int {
	if idx := slices.Index(stateOrder, state); idx >= 0 {
		return idx
	}
	if state == StateCleanup {
		return len(stateOrder)
	}
	return len(stateOrder) + 1
}

// TargetingVerdict is the evaluated targeting outcome for one profile and cluster.
type TargetingVerdict string

const (
	VerdictMatch   TargetingVerdict = "match"
	VerdictNoMatch TargetingVerdict = "no_match"
	VerdictUnknown TargetingVerdict = "unknown"
)

// RecordedTargeting describes whether Sveltos recorded a cluster in a profile's
// status.matchingClusters.
type RecordedTargeting string

const (
	RecordedMatch        RecordedTargeting = "match"
	RecordedNoMatch      RecordedTargeting = "no_match"
	RecordedNotEvaluated RecordedTargeting = "not_evaluated"
)

// TargetingCheck is one evaluated clause in a TargetExplanation.
type TargetingCheck struct {
	Result TargetingVerdict `json:"result"`
	Text   string           `json:"text"`
	kind   string
}

// targetingInput feeds explainTargeting.
type targetingInput struct {
	Profile             *unstructured.Unstructured
	Cluster             Ref
	Registration        *unstructured.Unstructured
	Sets                []*unstructured.Unstructured
	SetRead             ScopeRead
	RelatedProfiles     []*unstructured.Unstructured
	SiblingProfilesRead ScopeRead
	Summary             *unstructured.Unstructured
	Delivery            *TargetSummary
	Redact              func(string) string
}

// TargetExplanation explains why a ClusterProfile or Profile does or does not
// target one cluster, alongside Sveltos' recorded matching status.
type TargetExplanation struct {
	Ref     Ref                  `json:"ref"`
	Verdict TargetingVerdict     `json:"verdict"`
	Reason  string               `json:"reason"`
	Checks  Page[TargetingCheck] `json:"checks"`

	Recorded       RecordedTargeting `json:"recorded"`
	Disagreement   bool              `json:"disagreement,omitempty"`
	TargetDelivery *TargetSummary    `json:"targetDelivery,omitempty"`
	ProfilePaused  bool              `json:"profilePaused,omitempty"`
	SummaryPaused  bool              `json:"summaryPaused,omitempty"`
	ClusterPaused  bool              `json:"clusterPaused,omitempty"`
	Disconnected   bool              `json:"disconnected,omitempty"`
}

// RolloutPosition describes where a target sits in a staged rollout.
type RolloutPosition string

const (
	RolloutUpdated  RolloutPosition = "updated"
	RolloutUpdating RolloutPosition = "updating"
	RolloutWaiting  RolloutPosition = "waiting"
)

// ScopeRead is an uncapped predicate describing which namespaces or cluster
// scope a read actually covered. Callers that hold an uncapped list result
// should populate this directly before projecting a capped resourceapi.Coverage.
// A zero ScopeRead means nothing is verified read (unknown).
type ScopeRead struct {
	// Complete is true when the entire cluster / all-namespaces scope was read
	// with zero gaps and zero narrowing.
	Complete bool
	// Covers reports whether namespace ns was verified read. Nil means no
	// namespace is verified read (unknown).
	Covers func(ns string) bool
}

func (s ScopeRead) coversNamespace(ns string) bool {
	return ns != "" && s.Covers != nil && s.Covers(ns)
}

// ScopeReadFromCoverage derives a conservative ScopeRead from a projected wire
// resourceapi.Coverage. When cov is nil, carries an unknown status or
// unrecognized/incompatible scope or read type, is partial or narrowed on
// all_namespaces, or when a namespace list was capped (Names omitted), Covers
// returns false so absence is reported as unknown rather than assumed empty.
func ScopeReadFromCoverage(cov *resourceapi.Coverage) ScopeRead {
	never := func(string) bool { return false }
	if cov == nil || cov.Read == nil {
		return ScopeRead{Covers: never}
	}
	if cov.Status != resourceapi.CoverageComplete && cov.Status != resourceapi.CoveragePartial {
		return ScopeRead{Covers: never}
	}
	noGaps := cov.Status == resourceapi.CoverageComplete && len(cov.Gaps) == 0
	unnarrowed := len(cov.NarrowedBy) == 0

	switch cov.Scope.Type {
	case resourceapi.ScopeCluster:
		if cov.Read.Type != resourceapi.ScopeCluster {
			return ScopeRead{Covers: never}
		}
		return ScopeRead{
			Complete: noGaps && unnarrowed,
			Covers:   never,
		}
	case resourceapi.ScopeAllNamespaces:
		switch cov.Read.Type {
		case resourceapi.ScopeAllNamespaces:
			if !noGaps || !unnarrowed {
				return ScopeRead{Covers: never}
			}
			return ScopeRead{
				Complete: true,
				Covers:   func(ns string) bool { return ns != "" },
			}
		case resourceapi.ScopeNamespaces:
			return listedNamespacesScopeRead(cov.Read.Namespaces, never)
		default:
			return ScopeRead{Covers: never}
		}
	case resourceapi.ScopeNamespaces:
		if cov.Read.Type != resourceapi.ScopeNamespaces {
			return ScopeRead{Covers: never}
		}
		return listedNamespacesScopeRead(cov.Read.Namespaces, never)
	default:
		return ScopeRead{Covers: never}
	}
}

func listedNamespacesScopeRead(nsSet *resourceapi.NameSet, never func(string) bool) ScopeRead {
	if nsSet == nil || nsSet.Extent != "" || len(nsSet.Names) == 0 {
		return ScopeRead{Covers: never}
	}
	// Names are omitted past the response cap; never infer membership when
	// Count disagrees with the listed names.
	if nsSet.Count < 0 || (nsSet.Count > 0 && len(nsSet.Names) != nsSet.Count) {
		return ScopeRead{Covers: never}
	}
	covered := make(map[string]bool, len(nsSet.Names))
	for _, ns := range nsSet.Names {
		if ns != "" {
			covered[ns] = true
		}
	}
	if len(covered) == 0 {
		return ScopeRead{Covers: never}
	}
	return ScopeRead{
		Covers: func(ns string) bool { return covered[ns] },
	}
}

// Ref identifies a Kubernetes object in responses (ClusterSummary, Profile, etc.).
type Ref struct {
	Group     string `json:"group"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

// Key returns the normalized TargetKey for c (API version and UID excluded).
func (c Ref) Key() TargetKey {
	return normalizeTargetKey(TargetKey{
		Group:     c.Group,
		Kind:      c.Kind,
		Namespace: c.Namespace,
		Name:      c.Name,
	})
}

// TargetKey is the normalized map key (Group, Kind, Namespace, Name); API version is ignored.
type TargetKey struct {
	Group     string
	Kind      string
	Namespace string
	Name      string
}

func normalizeTargetKey(k TargetKey) TargetKey {
	if k.Group == "" {
		switch k.Kind {
		case "SveltosCluster":
			k.Group = ClusterGroup
		case "Cluster":
			k.Group = CAPIGroup
		}
	}
	return k
}

// HelmTarget names a Helm release from the profile spec or the summary status. It may not be installed.
type HelmTarget struct {
	ReleaseNamespace string `json:"releaseNamespace"`
	ReleaseName      string `json:"releaseName"`
}

// ProfileSource summarizes a profile's chart or referenced ConfigMap/Secret source.
type ProfileSource struct {
	Kinds         []string `json:"kinds,omitempty"`
	Count         int      `json:"count,omitempty"`
	RepositoryURL string   `json:"repositoryURL,omitempty"`
	ChartName     string   `json:"chartName,omitempty"`
	ChartVersion  string   `json:"chartVersion,omitempty"`

	Label string `json:"label,omitempty"`
}

// EffectiveFeature is the shared output of EffectiveFeatureState used by
// delivery evaluation, Issues, drawer facts, and Timeline diffs.
type EffectiveFeature struct {
	FeatureID           string
	RawStatus           string
	DisplayStatus       string
	Failing             bool
	Retrying            bool
	NonRetriable        bool
	Cleaning            bool
	FailureMessage      string
	FailureReason       string
	ConsecutiveFailures int64
	LastAppliedTime     string
	LastAttemptTime     string
}

// DestinationUnresolvedReason says why a registration's API server endpoint
// is unknown. Radar Hub reads these values.
type DestinationUnresolvedReason string

const (
	// DestinationPullMode: the managed cluster connects out, so its
	// registration has no endpoint.
	DestinationPullMode DestinationUnresolvedReason = "pull_mode"
	// DestinationNoEndpoint: the kubeconfig Secret is missing, or names no
	// API server.
	DestinationNoEndpoint DestinationUnresolvedReason = "no_endpoint"
	// DestinationInvalidURL: the registered API server URL can't be parsed or
	// carries credentials.
	DestinationInvalidURL DestinationUnresolvedReason = "invalid_url"
	// DestinationSecretUnreadable: Radar couldn't read the kubeconfig Secret,
	// so the endpoint may exist.
	DestinationSecretUnreadable DestinationUnresolvedReason = "secret_unreadable"
	// DestinationAmbiguousKey: the Secret has several keys and the
	// registration names none, so the endpoint may exist.
	DestinationAmbiguousKey DestinationUnresolvedReason = "ambiguous_key"
)

// DestinationIdentity carries sanitized cluster endpoint and CA fingerprints.
type DestinationIdentity struct {
	Server         string   `json:"server,omitempty"`
	PathHash       string   `json:"pathHash,omitempty"`
	CAFingerprints []string `json:"caFingerprints,omitempty"`
	// UnresolvedReason is set only when Server is empty.
	UnresolvedReason DestinationUnresolvedReason `json:"unresolvedReason,omitempty"`
}

// TargetSummary describes delivery for one target, including observed cleanup.
type TargetSummary struct {
	ConflictOwner        *Ref            `json:"conflictOwner,omitempty"`
	Ref                  Ref             `json:"ref"`
	State                TargetState     `json:"state"`
	Cleaning             bool            `json:"cleaning,omitempty"`
	Unmatched            bool            `json:"unmatched,omitempty"`
	Historical           bool            `json:"historical,omitempty"`
	Reason               string          `json:"reason,omitempty"`
	RolloutPosition      RolloutPosition `json:"rolloutPosition,omitempty"`
	HasDrift             bool            `json:"hasDrift,omitempty"`
	DriftReconciled      bool            `json:"driftReconciled,omitempty"`
	LastAppliedTime      string          `json:"lastAppliedTime,omitempty"`
	SummaryRef           *Ref            `json:"summaryRef,omitempty"`
	HelmTargets          []HelmTarget    `json:"helmTargets,omitempty"`
	RecordedState        TargetState     `json:"recordedState,omitempty"`
	StopMatchingBehavior string          `json:"stopMatchingBehavior,omitempty"`
}

// ProfileSummary is one display-only board row for a ClusterProfile or Profile.
type ProfileSummary struct {
	ProfileRollout    *ProfileRollout   `json:"profileRollout,omitempty"`
	Kind              string            `json:"kind"`
	Namespace         string            `json:"namespace"`
	Name              string            `json:"name"`
	UID               string            `json:"uid"`
	ResourceVersion   string            `json:"resourceVersion,omitempty"`
	Generation        int64             `json:"generation"`
	Labels            map[string]string `json:"labels,omitempty"`
	CreationTimestamp string            `json:"creationTimestamp,omitempty"`
	DeletionTimestamp string            `json:"deletionTimestamp,omitempty"`
	SyncMode          string            `json:"syncMode"`
	ModeNote          *ModeNoteInfo     `json:"modeNote,omitempty"`
	// Paused is true for every PauseState except active, so readers need not know each state.
	Paused                 bool                     `json:"paused"`
	PauseAnnotationPresent bool                     `json:"pauseAnnotationPresent"`
	PauseState             gitops.SveltosPauseState `json:"pauseState"`
	SuspensionReason       string                   `json:"suspensionReason,omitempty"`
	ReconciliationLabel    string                   `json:"reconciliationLabel,omitempty"`
	TargetsNotEvaluated    bool                     `json:"targetsNotEvaluated,omitempty"`
	Tier                   *int64                   `json:"tier,omitempty"`
	MaxUpdate              string                   `json:"maxUpdate,omitempty"`
	DependsOn              []string                 `json:"dependsOn,omitempty"`
	Source                 ProfileSource            `json:"source,omitzero"`

	Delivery DeliveryRollup `json:"delivery,omitzero"`
}

// RegistrationConnection is the single connection verdict for a SveltosCluster
// or CAPI Cluster registration.
type RegistrationConnection struct {
	Ready            *bool
	Connected        bool
	Disconnected     bool
	ConnectionStatus string
	Reason           string
}

// RegistrationState explains why a registration object is absent on a cluster view.
type RegistrationState string

const (
	RegistrationUnreadable    RegistrationState = "unreadable"
	RegistrationNotRegistered RegistrationState = "not_registered"
	RegistrationUnknown       RegistrationState = "unknown"
)

// RegistrationRow describes one registered target (SveltosCluster or
// profile-derived CAPI Cluster).
type RegistrationRow struct {
	HasWorkloadIdentity bool              `json:"hasWorkloadIdentity,omitempty"`
	Ref                 Ref               `json:"ref"`
	APIVersion          string            `json:"apiVersion,omitempty"`
	Labels              map[string]string `json:"labels,omitempty"`
	RegistrationState   RegistrationState `json:"registrationState,omitempty"`
	Ready               *bool             `json:"ready,omitempty"`
	ConnectionStatus    string            `json:"connectionStatus,omitempty"`
	Reason              string            `json:"reason,omitempty"`
	KubernetesVersion   string            `json:"kubernetesVersion,omitempty"`
	Paused              bool              `json:"paused,omitempty"`
	PullMode            bool              `json:"pullMode,omitempty"`
	AgentLastReportTime string            `json:"agentLastReportTime,omitempty"`
	KubeconfigSecret    string            `json:"kubeconfigSecret,omitempty"`
	*RegistrationProfileCounts
	Delivery    *DeliveryRollup      `json:"delivery,omitempty"`
	Partial     bool                 `json:"partial,omitempty"`
	Destination *DestinationIdentity `json:"destination,omitempty"`
}

// RegistrationProfileCounts holds the observed profile counts and their completeness for a registration.
type RegistrationProfileCounts struct {
	ProfileCount        int  `json:"profileCount"`
	ProfilesPartial     bool `json:"profilesPartial"`
	UnevaluatedProfiles int  `json:"unevaluatedProfiles"`
}

// ClusterDetailInput feeds BuildClusterDetail for GET /api/sveltos/clusters/{type}/{namespace}/{name}.
type ClusterDetailInput struct {
	Context                    string
	Target                     Ref
	Registration               *unstructured.Unstructured
	RegistrationState          RegistrationState
	RolloutRegistrations       []*unstructured.Unstructured
	ClusterProfiles            []*unstructured.Unstructured
	Profiles                   []*unstructured.Unstructured
	Summaries                  []*unstructured.Unstructured
	Reports                    []*unstructured.Unstructured // Report text must be projected for the caller.
	ClusterProfilesRead        ScopeRead
	ProfilesRead               ScopeRead
	SummariesRead              ScopeRead
	RolloutSveltosClustersRead ScopeRead
	RolloutCAPIClustersRead    ScopeRead
	TargetNamespaceAllowed     func(ns string) bool
	IncludeApplied             bool
	Configuration              *unstructured.Unstructured
	ConfigurationRead          ScopeRead
	Coverage                   map[string]*resourceapi.Coverage
	// ByteBudget caps the serialized ClusterDetail JSON size. Defaults to
	// DefaultByteBudget when <= 0 and is floored at minByteBudget.
	ByteBudget int
	// Redact, when non-nil, scrubs free-text diagnostic fields before clipping.
	Redact func(string) string
}

// ClusterProfileRow describes one profile targeting a cluster, with its
// evaluated per-target delivery state on that cluster.
type ClusterProfileRow struct {
	Profile        Ref                      `json:"profile"`
	TargetDelivery *TargetSummary           `json:"targetDelivery,omitempty"`
	PauseState     gitops.SveltosPauseState `json:"pauseState,omitempty"`

	SyncMode string `json:"syncMode,omitempty"`
	Paused   bool   `json:"paused,omitempty"`
}

// ClusterDetail is the wire response for GET /api/sveltos/clusters/{type}/{namespace}/{name}.
type ClusterDetail struct {
	Context      string                  `json:"context"`
	Registration RegistrationRow         `json:"registration"`
	Profiles     Page[ClusterProfileRow] `json:"profiles"`
	Applied      Page[AppliedEvidence]   `json:"applied,omitzero"`

	AppliedState AppliedState `json:"appliedState,omitempty"`

	EnvelopeTruncated []string                         `json:"envelopeTruncated,omitempty"`
	Partial           bool                             `json:"partial,omitempty"`
	Coverage          map[string]*resourceapi.Coverage `json:"coverage"`
}

// DestinationTarget identifies a registration for destination resolution.
type DestinationTarget struct {
	PullMode                 bool
	Endpoint                 string
	CASecretName             string
	WorkloadIdentityInsecure bool
	SecretName               string
	SecretKey                string
}

// OverviewInput feeds BuildOverview. Objects should be unstripped.
type OverviewInput struct {
	Context string

	ProfilesFilterHash      string
	RegistrationsFilterHash string
	ProfilesCoverage        map[string]*resourceapi.Coverage
	ClusterProfiles         []*unstructured.Unstructured
	Profiles                []*unstructured.Unstructured
	Summaries               []*unstructured.Unstructured
	Reports                 []*unstructured.Unstructured
	SveltosClusters         []*unstructured.Unstructured
	CAPIClusters            []*unstructured.Unstructured
	RolloutRegistrations    []*unstructured.Unstructured
	ClusterProfilesRead     ScopeRead
	ProfilesRead            ScopeRead
	SummariesRead           ScopeRead

	RolloutSveltosClustersRead ScopeRead
	RolloutCAPIClustersRead    ScopeRead
	IncludeProfiles            bool
	IncludeRegistrations       bool
	IncludeDestinations        bool
	DestinationsDisabled       bool
	// ResolveDestinations supplies destination identities for visible registrations.
	ResolveDestinations func(map[TargetKey]DestinationTarget) map[TargetKey]DestinationIdentity
	FilterTargets       map[TargetKey]bool
	Limit               int
	ProfilesCursor      string
	RegistrationsCursor string
	// TargetNamespaceAllowed, when non-nil, projects target membership through
	// the caller's target-namespace visibility before building rows, counts,
	// reasons, coverage, cursors, or revisions.
	TargetNamespaceAllowed func(ns string) bool
	// DisplayNamespaceAllowed, when non-nil, narrows displayed targets and counts
	// after caller-scoped rollout wave evaluation.
	DisplayNamespaceAllowed func(ns string) bool
	Coverage                map[string]*resourceapi.Coverage
	// ByteBudget caps the serialized Overview JSON size. 0 disables packing truncation.
	ByteBudget int
	// Redact, when non-nil, scrubs free-text diagnostic fields before clipping.
	Redact func(string) string
}

// OverviewCounts reports pre-truncation profile totals.
type OverviewCounts struct {
	ClusterProfiles int `json:"clusterProfiles"`
	Profiles        int `json:"profiles"`
}

// Overview is the wire response for GET /api/sveltos/overview.
type Overview struct {
	ProfilesPartial      bool   `json:"profilesPartial,omitempty"`
	RegistrationsPartial bool   `json:"registrationsPartial,omitempty"`
	Context              string `json:"context"`

	Partial              bool                 `json:"partial,omitempty"`
	DestinationsDisabled bool                 `json:"destinationsDisabled,omitempty"`
	Counts               *OverviewCounts      `json:"counts,omitempty"`
	Profiles             Page[ProfileSummary] `json:"profiles,omitzero"`

	Registrations Page[RegistrationRow] `json:"registrations,omitzero"`

	Coverage map[string]*resourceapi.Coverage `json:"coverage"`
}

// ProfileDetailInput feeds BuildProfileDetail.
type ProfileDetailInput struct {
	Context                    string
	Profile                    *unstructured.Unstructured
	Summaries                  []*unstructured.Unstructured
	SummariesRead              ScopeRead
	SveltosClusters            []*unstructured.Unstructured
	CAPIClusters               []*unstructured.Unstructured
	RolloutSveltosClustersRead ScopeRead
	RolloutCAPIClustersRead    ScopeRead
	TargetNamespaceAllowed     func(ns string) bool
	DisplayNamespaceAllowed    func(ns string) bool
	Relationships              *topology.Relationships
	SelectedTarget             *TargetKey
	Cursor                     string
	FilterHash                 string
	Limit                      int
	Query                      string
	StateFilter                TargetState
	IncludeEvidence            bool
	IncludePlanOverview        bool
	PlanOnly                   bool
	TargetingOnly              bool
	Configurations             []*unstructured.Unstructured
	ConfigurationsRead         ScopeRead
	Reports                    []*unstructured.Unstructured
	ReportsRead                ScopeRead
	// ReportsFullRead names the namespaces where the caller has exact
	// clusterreports access and receives full (standard-redacted) diffs and
	// messages even when the profile reads from a Secret. Namespaces covered
	// only by ReportsRead still receive diffs/messages on plain profiles, with
	// all diffs and messages withheld when the profile reads from a Secret.
	ReportsFullRead ScopeRead
	// PlanOptionsForReport, when non-nil, supplies the shared report
	// projection options so derived plans and direct reads agree on
	// which content to withhold.
	PlanOptionsForReport    func(report *unstructured.Unstructured) ReadPlanOptions
	ExplainTarget           *TargetKey
	Sets                    []*unstructured.Unstructured
	SetsRead                ScopeRead
	RelatedDeliveryProfiles []*unstructured.Unstructured
	SiblingProfiles         []*unstructured.Unstructured
	SiblingProfilesRead     ScopeRead
	Coverage                map[string]*resourceapi.Coverage
	// ByteBudget caps the serialized ProfileDetail JSON size. Defaults to
	// DefaultByteBudget when <= 0 and is floored at minByteBudget.
	ByteBudget int
	// Redact, when non-nil, scrubs free-text diagnostic fields before clipping.
	Redact func(string) string
	// PlanRedact, when non-nil, scrubs dry-run plan diffs and messages even when
	// Redact is nil. Falls back to Redact when nil.
	PlanRedact func(string) string
}

type ProfileCandidatesInput struct {
	Profile                 *unstructured.Unstructured
	SveltosClusters         []*unstructured.Unstructured
	CAPIClusters            []*unstructured.Unstructured
	TargetNamespaceAllowed  func(ns string) bool
	DisplayNamespaceAllowed func(ns string) bool
	Limit                   int
	Query                   string
	Coverage                map[string]*resourceapi.Coverage
	ByteBudget              int
}

// LabelSelectorRequirement mirrors a Kubernetes label selector match expression.
type LabelSelectorRequirement struct {
	Key      string       `json:"key"`
	Operator string       `json:"operator"`
	Values   Page[string] `json:"values,omitzero"`
}

// LabelMatch is one key/value match in a profile selector.
type LabelMatch struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// LabelSelector summarizes a profile's spec.clusterSelector.
type LabelSelector struct {
	MatchLabels Page[LabelMatch] `json:"matchLabels,omitzero"`

	MatchExpressions Page[LabelSelectorRequirement] `json:"matchExpressions,omitzero"`
}

// PolicyRefSummary summarizes one spec.policyRefs entry.
type PolicyRefSummary struct {
	Kind           string `json:"kind"`
	Namespace      string `json:"namespace,omitempty"`
	Name           string `json:"name"`
	DeploymentType string `json:"deploymentType,omitempty"`
}

// HelmChartSummary summarizes one spec.helmCharts entry with inline values omitted.
type HelmChartSummary struct {
	RepositoryURL    string `json:"repositoryURL,omitempty"`
	RepositoryName   string `json:"repositoryName,omitempty"`
	ChartName        string `json:"chartName,omitempty"`
	ChartVersion     string `json:"chartVersion,omitempty"`
	ReleaseName      string `json:"releaseName,omitempty"`
	ReleaseNamespace string `json:"releaseNamespace,omitempty"`
	HelmChartAction  string `json:"helmChartAction,omitempty"`
}

// KustomizationRefSummary summarizes one spec.kustomizationRefs entry with inline values omitted.
type KustomizationRefSummary struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Path      string `json:"path,omitempty"`
}

// SpecSummary holds the safe, inline-config-free summary of a profile spec.
type SpecSummary struct {
	ClusterSelector *LabelSelector `json:"clusterSelector,omitempty"`
	ClusterRefs     Page[Ref]      `json:"clusterRefs,omitzero"`

	SetRefs Page[string] `json:"setRefs,omitzero"`

	HelmCharts Page[HelmChartSummary] `json:"helmCharts,omitzero"`

	PolicyRefs Page[PolicyRefSummary] `json:"policyRefs,omitzero"`

	KustomizationRefs Page[KustomizationRefSummary] `json:"kustomizationRefs,omitzero"`

	StopMatchingBehavior string `json:"stopMatchingBehavior,omitempty"`
}

// FeatureDetail is the evaluated per-feature status inside TargetDetail and SummaryDrawerFacts.
type FeatureDetail struct {
	FeatureID           string        `json:"featureID"`
	Status              string        `json:"status"`
	Failing             bool          `json:"failing,omitempty"`
	Retrying            bool          `json:"-"`
	FailureMessage      string        `json:"failureMessage,omitempty"`
	FailureReason       string        `json:"failureReason,omitempty"`
	ConsecutiveFailures int64         `json:"consecutiveFailures,omitempty"`
	LastAppliedTime     string        `json:"lastAppliedTime,omitempty"`
	LastAttemptTime     string        `json:"lastAttemptTime,omitempty"`
	Drift               *FeatureDrift `json:"drift,omitempty"`
}

// HelmReleaseDetail is the evaluated per-release status inside TargetDetail and SummaryDrawerFacts.
type HelmReleaseDetail struct {
	ReleaseNamespace      string `json:"releaseNamespace"`
	ReleaseName           string `json:"releaseName"`
	Status                string `json:"status"`
	RawStatus             string `json:"rawStatus,omitempty"`
	ChartVersion          string `json:"chartVersion,omitempty"`
	LatestVersion         string `json:"latestVersion,omitempty"`
	ConflictMessage       string `json:"conflictMessage,omitempty"`
	FailureMessage        string `json:"failureMessage,omitempty"`
	RepeatsFeatureFailure bool   `json:"repeatsFeatureFailure,omitempty"`
}

// TargetDiagnostics holds feature and Helm reconciliation evidence for a summary.
type TargetDiagnostics struct {
	ModeNote     *ModeNoteInfo       `json:"modeNote,omitempty"`
	Dependencies string              `json:"dependencies,omitempty"`
	Features     []FeatureDetail     `json:"features"`
	HelmReleases []HelmReleaseDetail `json:"helmReleases,omitempty"`
	// PendingFeatures is what Sveltos recorded as waiting while this delivery is
	// paused. Absence is not proof that nothing waits: Sveltos before 1.19 never
	// records it, later versions only when they next evaluate the ClusterSummary,
	// and edits to a paused profile's own spec are never included.
	PendingFeatures []PendingFeature `json:"pendingFeatures,omitempty"`
}

// PendingFeature is one feature with changes that wait for reconciliation to resume.
type PendingFeature struct {
	FeatureID string            `json:"featureID,omitempty"`
	Reason    string            `json:"reason,omitempty"`
	Message   string            `json:"message,omitempty"`
	Items     Page[PendingItem] `json:"items"`
	// ItemsTruncated means Sveltos recorded only part of what changed.
	ItemsTruncated bool `json:"itemsTruncated,omitempty"`
}

// PendingItem is one chart or referenced resource that changed since the last delivery.
type PendingItem struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	// Change is Added, Removed or Changed.
	Change string `json:"change,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// TargetDetail holds the full per-target delivery evaluation for ProfileDetail.
type TargetDetail struct {
	TargetSummary
	TargetDiagnostics
	SummaryPaused     bool   `json:"summaryPaused,omitempty"`
	SummarySuspension string `json:"summarySuspension,omitempty"`

	ClusterPausedReason string `json:"clusterPausedReason,omitempty"`

	ProfileFailure                         string `json:"profileFailure,omitempty"`
	ProfileFailureIsOptimisticLockConflict bool   `json:"profileFailureIsOptimisticLockConflict,omitempty"`
	SummaryFailure                         string `json:"summaryFailure,omitempty"`
	SummaryFailureIsOptimisticLockConflict bool   `json:"summaryFailureIsOptimisticLockConflict,omitempty"`

	DependencyBlockers []string `json:"dependencyBlockers,omitempty"`

	Applied   *AppliedEvidence `json:"applied,omitempty"`
	Plan      *Plan            `json:"plan,omitempty"`
	Truncated bool             `json:"truncated,omitempty"`
}

// TargetMembership classifies how a requested target relates to a profile.
type TargetMembership string

const (
	MembershipActive         TargetMembership = "active"
	MembershipCleanup        TargetMembership = "cleanup"
	MembershipRemovalPreview TargetMembership = "removal_preview"
	MembershipNotTargeted    TargetMembership = "not_targeted"
	MembershipUnverified     TargetMembership = "unverified"
)

// Page reports the number of observed rows before response bounds, even for lists without cursors.
type Page[T any] struct {
	Items      []T    `json:"items"`
	Total      int    `json:"total"`
	NextCursor string `json:"nextCursor,omitempty"`
	Reset      bool   `json:"reset,omitempty"`
}

// Truncated reports whether fewer than Total rows are present on this page.
func (p Page[T]) Truncated() bool {
	return len(p.Items) < p.Total
}

func newPage[T any](items []T) Page[T] {
	return Page[T]{Items: nonNilSlice(items), Total: len(items)}
}

// SelectedTarget is the complete target slot populated whenever ?target=<key>
// is set on ProfileDetail or MCP diagnose(target=...), independent of list filters.
type SelectedTarget struct {
	Ref            Ref                `json:"ref"`
	Membership     TargetMembership   `json:"membership"`
	Target         *TargetDetail      `json:"target,omitempty"`
	Cleanup        *TargetSummary     `json:"cleanup,omitempty"`
	RemovalPreview *TargetDetail      `json:"removalPreview,omitempty"`
	Targeting      *TargetExplanation `json:"targeting,omitempty"`
}

// ProfileDetail is the wire response for GET /api/sveltos/profiles/{kind}/{namespace}/{name}.
type ProfileDetail struct {
	Context string `json:"context"`
	ProfileSummary
	Partial bool `json:"partial,omitempty"`
	// StateCounts backs the per-state filters. Delivery.Counts merges not-started and unknown targets.
	StateCounts            map[TargetState]int     `json:"stateCounts,omitempty"`
	HasClusterPausedTarget bool                    `json:"hasClusterPausedTarget,omitempty"`
	HasNonRetriableFailure bool                    `json:"hasNonRetriableFailure,omitempty"`
	Annotations            map[string]string       `json:"annotations,omitempty"`
	Relationships          *topology.Relationships `json:"relationships,omitempty"`
	SpecSummary            SpecSummary             `json:"specSummary"`
	EnvelopeTruncated      []string                `json:"envelopeTruncated,omitempty"`
	Targets                Page[TargetDetail]      `json:"targets"`
	SelectedTarget         *SelectedTarget         `json:"selectedTarget,omitempty"`
	Cleanup                Page[TargetSummary]     `json:"cleanup"`

	RemovalPreviews Page[TargetDetail]               `json:"removalPreviews"`
	Coverage        map[string]*resourceapi.Coverage `json:"coverage"`
}

// ProfileDetailResult carries the page and optional evidence used by the dedicated reads and MCP.
type ProfileDetailResult struct {
	ProfileDetail
	EvidenceTruncated    bool            `json:"-"`
	PlanOverview         Page[PlanGroup] `json:"planOverview,omitzero"`
	PlanUnavailableCount int             `json:"planUnavailableCount,omitempty"`
	targeting            *TargetExplanation
}

// ProfilePlan is the wire response for the profile's /plan route.
type ProfilePlan struct {
	PlanOverview         Page[PlanGroup]                  `json:"planOverview"`
	PlanUnavailableCount int                              `json:"planUnavailableCount,omitempty"`
	EvidenceTruncated    bool                             `json:"evidenceTruncated,omitempty"`
	Partial              bool                             `json:"partial,omitempty"`
	Coverage             map[string]*resourceapi.Coverage `json:"coverage"`
}

// ProfileTargeting is the wire response for the profile's /targeting route.
type ProfileTargeting struct {
	Explanation TargetExplanation                `json:"explanation"`
	Coverage    map[string]*resourceapi.Coverage `json:"coverage"`
}

// ProfileCandidates is the wire response for the profile's /targeting/candidates route.
type ProfileCandidates struct {
	Items    []Ref                            `json:"items"`
	Total    int                              `json:"total"`
	Coverage map[string]*resourceapi.Coverage `json:"coverage"`
}

// AppliedState distinguishes why an applied-objects view is populated, empty,
// or withheld instead of collapsing distinct absence cases into {}.
type AppliedState string

const (
	// AppliedStateRecorded means a matching profile group was present in the
	// ClusterConfiguration (it may legitimately contain zero resources/charts).
	AppliedStateRecorded AppliedState = "recorded"
	// AppliedStateNoConfiguration means ClusterConfigurations were verified read
	// and no ClusterConfiguration object exists for this target cluster.
	AppliedStateNoConfiguration AppliedState = "no_configuration"
	// AppliedStateNoProfileGroup means the cluster's ClusterConfiguration exists
	// but contains no group entry for this profile.
	AppliedStateNoProfileGroup AppliedState = "no_profile_group"
	// AppliedStateOwnerMismatch means a group with the profile's kind/name exists
	// in the ClusterConfiguration, but its recorded owner UID differs from the
	// profile's UID (e.g. a recreated profile before Sveltos reconciled).
	AppliedStateOwnerMismatch AppliedState = "owner_mismatch"
	// AppliedStateUnavailable means ClusterConfigurations could not be read
	// (denied, permission check failed, unsynced, or read error).
	AppliedStateUnavailable AppliedState = "unavailable"
)

// AppliedResource describes one Kubernetes resource recorded in a ClusterConfiguration.
// Ref.Group is always serialized explicitly ("" means the core API group).
// An unrecorded deployment type is projected as "Remote".
type AppliedResource struct {
	Ref             `json:"ref"`
	LastAppliedTime string `json:"lastAppliedTime,omitempty"`
	DeploymentType  string `json:"deploymentType,omitempty"`
}

// AppliedChart describes one Helm release recorded in a ClusterConfiguration.
type AppliedChart struct {
	ReleaseName      string `json:"releaseName"`
	ReleaseNamespace string `json:"releaseNamespace,omitempty"`
	ChartVersion     string `json:"chartVersion,omitempty"`
	RepositoryURL    string `json:"repositoryURL,omitempty"`
	LastAppliedTime  string `json:"lastAppliedTime,omitempty"`
}

// AppliedEvidence holds bounded applied-object evidence for one target on ProfileDetail.
type AppliedEvidence struct {
	Profile      *Ref                  `json:"profile,omitempty"`
	AppliedState AppliedState          `json:"appliedState"`
	Historical   bool                  `json:"historical,omitempty"`
	Resources    Page[AppliedResource] `json:"resources,omitzero"`
	Charts       Page[AppliedChart]    `json:"charts,omitzero"`
	Unavailable  string                `json:"unavailable,omitempty"`
}

// Truncated reports whether either applied member page omits observed rows.
func (e AppliedEvidence) Truncated() bool {
	return e.Resources.Truncated() || e.Charts.Truncated()
}

// AppliedEvidenceTruncated reports whether applied groups or their members were clipped.
func (d ClusterDetail) AppliedEvidenceTruncated() bool {
	if d.Applied.Truncated() {
		return true
	}
	for _, e := range d.Applied.Items {
		if e.Truncated() {
			return true
		}
	}
	return false
}

// PlanWithheldReason identifies why a dry-run diff or message was withheld.
type PlanWithheldReason = k8score.SveltosWithheldReason

const (
	WithheldSecretObject        PlanWithheldReason = k8score.SveltosWithheldSecretObject
	WithheldHelmValues          PlanWithheldReason = k8score.SveltosWithheldHelmValues
	WithheldSecretSourceProfile PlanWithheldReason = k8score.SveltosWithheldSecretSourceProfile
	WithheldOwnerUnresolved     PlanWithheldReason = k8score.SveltosWithheldOwnerUnresolved
)

// planState reports whether a target's dry-run plan was reported, is still
// pending from Sveltos, or could not be read.
type planState string

const (
	planStateReported    planState = "reported"
	planStatePending     planState = "pending"
	planStateUnavailable planState = "unavailable"
)

// PlanPreviewState classifies a reported dry-run plan by worst action
// precedence (error > wouldConflict > changes > other > clean).
type PlanPreviewState string

const (
	PlanPreviewError         PlanPreviewState = "error"
	PlanPreviewWouldConflict PlanPreviewState = "would_conflict"
	PlanPreviewChanges       PlanPreviewState = "changes"
	PlanPreviewOther         PlanPreviewState = "other"
	PlanPreviewClean         PlanPreviewState = "clean"
)

// PlanActionCounts tallies exact upstream ClusterReport actions mapped into
// typed buckets. Entries that would change nothing are not counted.
type PlanActionCounts struct {
	Create   int `json:"create"`
	Update   int `json:"update"`
	Delete   int `json:"delete"`
	Conflict int `json:"conflict"`
	Error    int `json:"error"`
	Other    int `json:"other"`
}

// PlanEntryCategory distinguishes Kubernetes resource entries from Helm release entries.
type PlanEntryCategory string

const (
	PlanEntryCategoryResource    PlanEntryCategory = "resource"
	PlanEntryCategoryHelmRelease PlanEntryCategory = "helm_release"
)

// PlanWithheldContent records whether a withheld entry's original content was a
// unified diff or a non-diff status/error message.
type PlanWithheldContent string

const (
	WithheldContentDiff    PlanWithheldContent = "diff"
	WithheldContentMessage PlanWithheldContent = "message"
)

// PlanEntryRef identifies the Kubernetes object or Helm release named by a PlanEntry.
// Group is always serialized explicitly ("" means the core API group).
type PlanEntryRef struct {
	Group            string `json:"group"`
	Kind             string `json:"kind,omitempty"`
	Namespace        string `json:"namespace,omitempty"`
	Name             string `json:"name,omitempty"`
	ReleaseName      string `json:"releaseName,omitempty"`
	ReleaseNamespace string `json:"releaseNamespace,omitempty"`
}

// PlanEntry describes one previewed resource or Helm release action from a ClusterReport.
type PlanEntry struct {
	Source          string              `json:"source"`
	Category        PlanEntryCategory   `json:"category,omitempty"`
	Action          string              `json:"action"`
	Ref             PlanEntryRef        `json:"ref"`
	Version         string              `json:"version,omitempty"`
	Diff            string              `json:"diff,omitempty"`
	DiffTruncated   bool                `json:"diffTruncated,omitempty"`
	Note            string              `json:"note,omitempty"`
	WithheldReason  PlanWithheldReason  `json:"withheldReason,omitempty"`
	WithheldContent PlanWithheldContent `json:"withheldContent,omitempty"`
}

// PlanDetailLevel states how much of a dry-run ClusterReport the caller was
// authorized to see: structure-only (entry identity + action, used when
// failing closed because the owning profile cannot be resolved or the exact
// check budget was exhausted) or full (diffs and secret-redacted messages,
// with per-entry withheld reasons where needed).
type PlanDetailLevel string

const (
	PlanDetailStructure PlanDetailLevel = "structure"
	PlanDetailFull      PlanDetailLevel = "full"
)

// Plan is the evaluated dry-run plan for one target cluster derived from its
// redacted ClusterReport, profile spec, and optional ClusterSummary.
type Plan struct {
	Unavailable             string `json:"unavailable,omitempty"`
	state                   planState
	Detail                  PlanDetailLevel      `json:"detail,omitempty"`
	PreviewState            PlanPreviewState     `json:"previewState,omitempty"`
	Summary                 string               `json:"summary,omitempty"`
	ActionCounts            *PlanActionCounts    `json:"actionCounts,omitempty"`
	RemovalPreviewPending   bool                 `json:"removalPreviewPending,omitempty"`
	Pending                 []string             `json:"pending,omitempty"`
	Failed                  []string             `json:"failed,omitempty"`
	WithheldReasons         []PlanWithheldReason `json:"withheldReasons,omitempty"`
	EntriesExcludedNoAction int                  `json:"entriesExcludedNoAction,omitempty"`
	Entries                 Page[PlanEntry]      `json:"entries,omitzero"`

	Truncated bool `json:"truncated,omitempty"`
}

// targetPlan pairs a target cluster reference with its evaluated Plan for plan grouping.
type targetPlan struct {
	Target Ref
	Plan   Plan
}

// PlanGroup groups targets whose visible action/ref plan outlines match.
// Concrete per-target diffs are fetched on the selected target.
type PlanGroup struct {
	Plan
	Targets Page[Ref] `json:"targets"`
}

// DriftResourceRef identifies one drifted resource recorded in feature driftHistory.
type DriftResourceRef struct {
	Group        string `json:"group"`
	Kind         string `json:"kind"`
	Namespace    string `json:"namespace,omitempty"`
	Name         string `json:"name"`
	DetectedTime string `json:"detectedTime,omitempty"`
}

// FeatureDrift summarizes a feature's driftHistory.
type FeatureDrift struct {
	LastDetected string             `json:"lastDetected"`
	Reconciled   bool               `json:"reconciled"`
	Truncated    bool               `json:"truncated,omitempty"`
	Latest       []DriftResourceRef `json:"latest,omitempty"`
	Other        []DriftResourceRef `json:"other,omitempty"`
	OtherLabel   string             `json:"otherLabel,omitempty"`
}

// ProfileDrawerFacts holds single-object facts for ClusterProfile and Profile drawers.
type ProfileDrawerFacts struct {
	ProfileSummary
	MatchingCount int `json:"matchingCount"`

	SpecSummary SpecSummary `json:"specSummary"`
}

// SummaryDrawerFacts holds single-object facts for ClusterSummary drawers.
type SummaryDrawerFacts struct {
	TargetDiagnostics
	OwnerProfile     *Ref        `json:"ownerProfile,omitempty"`
	Target           *Ref        `json:"target,omitempty"`
	State            TargetState `json:"state,omitempty"`
	Cleaning         bool        `json:"cleaning,omitempty"`
	Paused           bool        `json:"paused"`
	SuspensionReason string      `json:"suspensionReason,omitempty"`

	StopMatchingBehavior     string `json:"stopMatchingBehavior,omitempty"`
	FailureMessage           string `json:"failureMessage,omitempty"`
	IsOptimisticLockConflict bool   `json:"isOptimisticLockConflict,omitempty"`
}

// ReportDrawerFacts carries server-derived single-object drawer facts for a ClusterReport.
type ReportDrawerFacts struct {
	OwnerProfile *Ref  `json:"ownerProfile,omitempty"`
	Target       *Ref  `json:"target,omitempty"`
	Plan         *Plan `json:"plan,omitempty"`
}

// ConfigurationDrawerFacts carries server-derived single-object drawer facts for a ClusterConfiguration.
type ConfigurationDrawerFacts struct {
	Target    *Ref                  `json:"target,omitempty"`
	HasStatus bool                  `json:"hasStatus,omitempty"`
	Groups    Page[AppliedEvidence] `json:"groups,omitzero"`
}

// ResourceFacts is attached as resourceReadResponse.Sveltos for generic resource drawers.
type ResourceFacts struct {
	Profile       *ProfileDrawerFacts       `json:"profile,omitempty"`
	Summary       *SummaryDrawerFacts       `json:"summary,omitempty"`
	Cluster       *RegistrationRow          `json:"cluster,omitempty"`
	Report        *ReportDrawerFacts        `json:"report,omitempty"`
	Configuration *ConfigurationDrawerFacts `json:"configuration,omitempty"`
}

// ManagerEvidence classifies how a profile manages a target Helm release or object.
type ManagerEvidence string

const (
	EvidenceProvisioned ManagerEvidence = "provisioned"
	EvidenceManaging    ManagerEvidence = "managing"
	EvidenceFailed      ManagerEvidence = "failed"
	EvidenceRemoving    ManagerEvidence = "removing"
	EvidencePaused      ManagerEvidence = "paused"
	EvidenceDryRun      ManagerEvidence = "dry_run"
	EvidenceConflict    ManagerEvidence = "conflict"
)

// ManagersInput feeds EvaluateManagers for per-management-cluster reverse lookup.
type ManagersInput struct {
	Kind                string
	Group               string
	Namespace           string
	Name                string
	Helm                bool
	Targets             []TargetKey
	OwnerKind           string
	OwnerName           string
	Summaries           []*unstructured.Unstructured
	ClusterProfiles     []*unstructured.Unstructured
	Profiles            []*unstructured.Unstructured
	SveltosClusters     []*unstructured.Unstructured
	CAPIClusters        []*unstructured.Unstructured
	SveltosClustersRead ScopeRead
	CAPIClustersRead    ScopeRead
	Redact              func(string) string
}

// ManagerMatch is one UID-verified profile managing a spoke Helm release or object.
type ManagerMatch struct {
	Profile        Ref             `json:"profile"`
	ClusterSummary Ref             `json:"clusterSummary"`
	RegisteredAs   Ref             `json:"registeredAs"`
	Evidence       ManagerEvidence `json:"evidence"`
	Message        string          `json:"message,omitempty"`
}

// ManagersResponse is the wire response for GET /api/sveltos/managers.
type ManagersResponse struct {
	Context  string                           `json:"context"`
	Managers []ManagerMatch                   `json:"managers"`
	Coverage map[string]*resourceapi.Coverage `json:"coverage"`
	Partial  bool                             `json:"partial,omitempty"`
}

// PauseAnnotationPresent reports whether obj carries the Sveltos pause annotation
// (any value, including empty string, pauses reconciliation).
func PauseAnnotationPresent(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	_, ok := obj.GetAnnotations()[PauseAnnotation]
	return ok
}

// isPaused reports whether a ClusterProfile, Profile, or ClusterSummary is paused.
// Profiles pause via profile.projectsveltos.io/paused or status.reconciliationSuspended;
// ClusterSummaries pause via cluster.x-k8s.io/paused or status.reconciliationSuspended
// (addon-controller ignores profile.projectsveltos.io/paused on ClusterSummary).
func isPaused(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	isSummary := obj.GetKind() == "ClusterSummary" &&
		(obj.GetAPIVersion() == "" || resourceid.GroupFromAPIVersion(obj.GetAPIVersion()) == ConfigGroup)
	if isSummary {
		if _, ok := obj.GetAnnotations()[CAPIPauseAnnotation]; ok {
			return true
		}
	} else if PauseAnnotationPresent(obj) {
		return true
	}
	suspended, _, _ := unstructured.NestedBool(obj.Object, "status", "reconciliationSuspended")
	return suspended
}

// SummaryTarget extracts the target Ref from a ClusterSummary's spec.
// Returns ok=false when clusterName, clusterNamespace, or clusterType is missing or unknown.
func SummaryTarget(summary *unstructured.Unstructured) (Ref, bool) {
	if summary == nil {
		return Ref{}, false
	}
	return clusterRefFromTypeLabel(
		nestedString(summary.Object, "spec", "clusterNamespace"),
		nestedString(summary.Object, "spec", "clusterName"),
		nestedString(summary.Object, "spec", "clusterType"),
	)
}

func isProfileObject(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	if resourceid.GroupFromAPIVersion(obj.GetAPIVersion()) != ConfigGroup {
		return false
	}
	k := obj.GetKind()
	return k == "ClusterProfile" || k == "Profile"
}

func isSummaryObject(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	return resourceid.GroupFromAPIVersion(obj.GetAPIVersion()) == ConfigGroup && obj.GetKind() == "ClusterSummary"
}

func isSveltosClusterObject(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	return resourceid.GroupFromAPIVersion(obj.GetAPIVersion()) == ClusterGroup && obj.GetKind() == "SveltosCluster"
}

func isCAPIClusterObject(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	return resourceid.GroupFromAPIVersion(obj.GetAPIVersion()) == CAPIGroup && obj.GetKind() == "Cluster"
}

func isValidClusterTarget(ref Ref) bool {
	if ref.Namespace == "" || ref.Name == "" {
		return false
	}
	return (ref.Group == ClusterGroup && ref.Kind == "SveltosCluster") ||
		(ref.Group == CAPIGroup && ref.Kind == "Cluster")
}

type appliedProfileKey struct{ kind, namespace, name string }
