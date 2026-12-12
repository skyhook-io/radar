// Package sveltos implements pure Sveltos delivery evaluation, overview and
// detail projections, single-object drawer facts, reverse-lookup manager
// matching, and inline-config stripping over unstructured Kubernetes objects.
package sveltos

import (
	"errors"
	"slices"

	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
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
	PauseAnnotation     = "profile.projectsveltos.io/paused"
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
	// MaxAutoEvidenceTargets is the largest target count for which include=evidence
	// without an explicit target auto-attaches per-target applied/plan evidence.
	MaxAutoEvidenceTargets = 10
	// MaxExplainTargets is the maximum number of clusters accepted by ?explain=.
	MaxExplainTargets = 10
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

const dryRunLabel = "Dry run · nothing applied"

// TargetState describes the evaluated delivery state of a profile on one target cluster.
// Non-cleanup states are ordered worst-first in StateOrder.
type TargetState string

const (
	StateFailed        TargetState = "failed"
	StateConflict      TargetState = "conflict"
	StateWouldConflict TargetState = "wouldConflict"
	StateBlocked       TargetState = "blocked"
	StateProvisioning  TargetState = "provisioning"
	StateWaiting       TargetState = "waiting"
	StatePrevious      TargetState = "previous"
	StateNotStarted    TargetState = "notStarted"
	StateUnknown       TargetState = "unknown"
	StatePaused        TargetState = "paused"
	StateDryRun        TargetState = "dryRun"
	StateDelivered     TargetState = "delivered"
	// StateCleanup ranks after all non-cleanup states and is excluded from non-cleanup counters and Worst.
	StateCleanup TargetState = "cleanup"
)

// StateOrder lists all non-cleanup TargetState values from worst to best.
var StateOrder = []TargetState{
	StateFailed,
	StateConflict,
	StateWouldConflict,
	StateBlocked,
	StateProvisioning,
	StateWaiting,
	StatePrevious,
	StateNotStarted,
	StateUnknown,
	StatePaused,
	StateDryRun,
	StateDelivered,
}

// stateRank returns the worst-first sort rank of state. StateCleanup ranks
// immediately after StateOrder; unrecognized or empty states rank last.
func stateRank(state TargetState) int {
	if idx := slices.Index(StateOrder, state); idx >= 0 {
		return idx
	}
	if state == StateCleanup {
		return len(StateOrder)
	}
	return len(StateOrder) + 1
}

// PauseState describes the reconciliation pause lifecycle of a profile.
type PauseState string

const (
	PauseActive          PauseState = "active"
	PausePaused          PauseState = "paused"
	PauseRequested       PauseState = "pauseRequested"
	PauseResumeRequested PauseState = "resumeRequested"
	PauseSuspended       PauseState = "suspended"
)

// TargetingVerdict is the evaluated targeting outcome for one profile and cluster.
type TargetingVerdict string

const (
	VerdictMatch   TargetingVerdict = "match"
	VerdictNoMatch TargetingVerdict = "noMatch"
	VerdictUnknown TargetingVerdict = "unknown"
)

// RecordedTargeting describes whether Sveltos recorded a cluster in a profile's
// status.matchingClusters.
type RecordedTargeting string

const (
	RecordedMatch        RecordedTargeting = "match"
	RecordedNoMatch      RecordedTargeting = "noMatch"
	RecordedNotEvaluated RecordedTargeting = "notEvaluated"
)

// TargetingCheck is one evaluated clause in a TargetExplanation, carrying the
// UI-facing evidence text plus optional structured identifiers (label key, set,
// or cluster/profile reference).
type TargetingCheck struct {
	Result TargetingVerdict `json:"result"`
	Text   string           `json:"text"`
	Kind   string           `json:"kind,omitempty"`
	Key    string           `json:"key,omitempty"`
	Set    string           `json:"set,omitempty"`
	Ref    string           `json:"ref,omitempty"`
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

	Recorded      RecordedTargeting `json:"recorded"`
	Disagreement  bool              `json:"disagreement,omitempty"`
	Delivery      *TargetSummary    `json:"delivery,omitempty"`
	ProfilePaused bool              `json:"profilePaused,omitempty"`
	SummaryPaused bool              `json:"summaryPaused,omitempty"`
	ClusterPaused bool              `json:"clusterPaused,omitempty"`
	Disconnected  bool              `json:"disconnected,omitempty"`
}

// ClusterProfileRow pairs a readable profile that does not record a cluster
// as a target with its evaluated TargetExplanation.

// RolloutPosition describes where a target sits in a staged rollout.
type RolloutPosition string

const (
	RolloutCurrent  RolloutPosition = "current"
	RolloutPrevious RolloutPosition = "previous"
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
	// ClusterComplete is true when a cluster-scoped kind list succeeded with
	// zero gaps.
	ClusterComplete bool
	// Covers reports whether namespace ns was verified read. Nil means no
	// namespace is verified read (unknown).
	Covers func(ns string) bool
	// GapCode, when non-nil, returns the uncapped readreason.Code explaining why
	// namespace ns was not covered, before wire coverage NameSet capping.
	GapCode func(ns string) readreason.Code
}

func (s ScopeRead) coversNamespace(ns string) bool {
	return ns != "" && s.Covers != nil && s.Covers(ns)
}

func (s ScopeRead) gapCodeFor(ns string, cov *resourceapi.Coverage) readreason.Code {
	if s.GapCode != nil {
		if code := s.GapCode(ns); code != "" {
			return code
		}
	}
	if cov != nil {
		if ns != "" {
			for _, g := range cov.Gaps {
				if g.Code != "" && g.Namespaces != nil && slices.Contains(g.Namespaces.Names, ns) {
					return g.Code
				}
			}
		}
		for _, g := range cov.Gaps {
			if g.Code != "" {
				return g.Code
			}
		}
	}
	return readreason.ReadError
}

// ScopeReadFromCoverage derives a conservative ScopeRead from a projected wire
// resourceapi.Coverage. When cov is nil, carries an unknown status or
// unrecognized/incompatible scope or read type, is partial or narrowed on
// all_namespaces, or when a namespace list was capped (Names omitted), Covers
// returns false so absence is reported as unknown rather than assumed empty.
// ScopeReadFromCoverage derives namespace read evidence from collection coverage.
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
			Complete:        noGaps && unnarrowed,
			ClusterComplete: noGaps,
			Covers:          never,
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
	APIVersion string `json:"apiVersion,omitempty"`
	Controller *bool  `json:"controller,omitempty"`
	Group      string `json:"group"`
	Kind       string `json:"kind,omitempty"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	UID        string `json:"uid,omitempty"`
}

// Key returns the normalized TargetKey for c (API version and UID excluded).
func (c Ref) Key() TargetKey {
	return TargetKey{
		Group:     c.Group,
		Kind:      c.Kind,
		Namespace: c.Namespace,
		Name:      c.Name,
	}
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

// HelmTarget names a literal Helm release eligible for deep-linking.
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

// DestinationIdentity carries sanitized cluster endpoint and CA fingerprints.
type DestinationIdentity struct {
	Server           string   `json:"server,omitempty"`
	PathHash         string   `json:"pathHash,omitempty"`
	CAFingerprints   []string `json:"caFingerprints,omitempty"`
	IdentitySource   string   `json:"identitySource,omitempty"`
	UnresolvedReason string   `json:"unresolvedReason,omitempty"`
}

// TargetSummary describes delivery for one target, including observed cleanup.
type TargetSummary struct {
	Ref                  Ref               `json:"ref"`
	State                TargetState       `json:"state"`
	HealthEligibility    HealthEligibility `json:"healthEligibility,omitempty"`
	Cleaning             bool              `json:"cleaning,omitempty"`
	Unmatched            bool              `json:"unmatched,omitempty"`
	Historical           bool              `json:"historical,omitempty"`
	Reason               string            `json:"reason,omitempty"`
	RolloutPosition      RolloutPosition   `json:"rolloutPosition,omitempty"`
	HasDrift             bool              `json:"hasDrift,omitempty"`
	DriftReconciled      bool              `json:"driftReconciled,omitempty"`
	LastApplied          string            `json:"lastApplied,omitempty"`
	LastAttemptTime      string            `json:"lastAttemptTime,omitempty"`
	SummaryRef           *Ref              `json:"summaryRef,omitempty"`
	StaleRegistration    bool              `json:"staleRegistration,omitempty"`
	HelmTargets          []HelmTarget      `json:"helmTargets,omitempty"`
	RecordedState        TargetState       `json:"recordedState,omitempty"`
	StopMatchingBehavior string            `json:"stopMatchingBehavior,omitempty"`
}

// ProfileSummary is one display-only board row for a ClusterProfile or Profile.
type ProfileSummary struct {
	ProfileRolloutHaltedBy []Ref             `json:"profileRolloutHaltedBy,omitempty"`
	ProfileWaitingTargets  int               `json:"profileWaitingTargets,omitempty"`
	ProfileTotalTargets    int               `json:"profileTotalTargets,omitempty"`
	ProfileRolloutPartial  bool              `json:"profileRolloutPartial,omitempty"`
	Kind                   string            `json:"kind"`
	Namespace              string            `json:"namespace"`
	Name                   string            `json:"name"`
	UID                    string            `json:"uid"`
	ResourceVersion        string            `json:"resourceVersion,omitempty"`
	Labels                 map[string]string `json:"labels,omitempty"`
	CreationTimestamp      string            `json:"creationTimestamp,omitempty"`
	DeletionTimestamp      string            `json:"deletionTimestamp,omitempty"`
	SyncMode               string            `json:"syncMode"`
	ModeNote               *ModeNoteInfo     `json:"modeNote,omitempty"`
	Paused                 bool              `json:"paused"`
	PauseAnnotationPresent bool              `json:"pauseAnnotationPresent"`
	PauseState             PauseState        `json:"pauseState"`
	ReconciliationLabel    string            `json:"reconciliationLabel,omitempty"`
	TargetsNotEvaluated    bool              `json:"targetsNotEvaluated,omitempty"`
	Tier                   *int64            `json:"tier,omitempty"`
	MaxUpdate              string            `json:"maxUpdate,omitempty"`
	DependsOn              []string          `json:"dependsOn,omitempty"`
	Source                 ProfileSource     `json:"source,omitzero"`

	Delivery DeliveryRollup `json:"delivery,omitzero"`

	Partial bool `json:"partial,omitempty"`
}

// registrationConnection is the single connection verdict for a SveltosCluster
// or CAPI Cluster registration.
type registrationConnection struct {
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
	RegistrationNotRegistered RegistrationState = "notRegistered"
	RegistrationUnknown       RegistrationState = "unknown"
)

// RegistrationRow describes one registered target (SveltosCluster or
// profile-derived CAPI Cluster).
type RegistrationRow struct {
	HasWorkloadIdentity bool              `json:"hasWorkloadIdentity,omitempty"`
	Ref                 Ref               `json:"ref"`
	APIVersion          string            `json:"apiVersion,omitempty"`
	Labels              map[string]string `json:"labels,omitempty"`
	Registered          bool              `json:"registered,omitempty"`
	RegistrationState   RegistrationState `json:"registrationState,omitempty"`
	Ready               *bool             `json:"ready,omitempty"`
	Disconnected        bool              `json:"disconnected,omitempty"`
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
	ProfileCount           int  `json:"profileCount"`
	HealthEligibleProfiles int  `json:"healthEligibleProfiles"`
	ProfilesPartial        bool `json:"profilesPartial"`
	UnevaluatedProfiles    int  `json:"unevaluatedProfiles"`
}

// clusterRowsInput feeds buildClusterRows to build registration rows with
// per-cluster delivery rollups.
type clusterRowsInput struct {
	ClusterProfiles              []*unstructured.Unstructured
	Profiles                     []*unstructured.Unstructured
	Summaries                    []*unstructured.Unstructured
	Reports                      []*unstructured.Unstructured
	SveltosClusters              []*unstructured.Unstructured
	CAPIClusters                 []*unstructured.Unstructured
	ClusterProfilesRead          ScopeRead
	ProfilesRead                 ScopeRead
	SummariesRead                ScopeRead
	RolloutSveltosClustersRead   ScopeRead
	RolloutCAPIClustersRead      ScopeRead
	IncludeDestinations          bool
	DestinationsDisabled         bool
	Destinations                 map[TargetKey]DestinationIdentity
	RegistrationNamespaceAllowed func(ns string) bool
	TargetNamespaceAllowed       func(ns string) bool
	DisplayNamespaceAllowed      func(ns string) bool
	Redact                       func(string) string
}

// ClusterDetailInput feeds BuildClusterDetail for GET /api/sveltos/clusters/{type}/{namespace}/{name}.
type ClusterDetailInput struct {
	Context           string
	Target            Ref
	Registration      *unstructured.Unstructured
	RegistrationState RegistrationState
	// RolloutRegistration supplies the registration object authorized for
	// rollout-slot eligibility under the shared per-kind registration policy.
	// When HasRolloutRegistration is true and RolloutRegistration is nil, the
	// rollout evaluator treats registration readiness as unread while
	// Registration still populates the registration header.
	RolloutRegistration           *unstructured.Unstructured
	HasRolloutRegistration        bool
	RolloutRegistrations          []*unstructured.Unstructured
	ClusterProfiles               []*unstructured.Unstructured
	Profiles                      []*unstructured.Unstructured
	Summaries                     []*unstructured.Unstructured
	Reports                       []*unstructured.Unstructured
	ClusterProfilesRead           ScopeRead
	ProfilesRead                  ScopeRead
	SummariesRead                 ScopeRead
	RolloutSveltosClustersRead    ScopeRead
	RolloutCAPIClustersRead       ScopeRead
	TargetNamespaceAllowed        func(ns string) bool
	IncludeApplied                bool
	Configuration                 *unstructured.Unstructured
	ConfigurationRead             ScopeRead
	IncludeNonTargeting           bool
	IncludeTargetingExplanations  bool
	ExplainRegistrationUnreadable bool
	TargetingDisagreementsLimit   int
	NonTargetingOffset            int
	NonTargetingLimit             int
	NonTargetingQuery             string
	Sets                          []*unstructured.Unstructured
	SetsRead                      ScopeRead
	ClusterSets                   []*unstructured.Unstructured
	ClusterSetsRead               ScopeRead
	Coverage                      map[string]*resourceapi.Coverage
	// ByteBudget caps the serialized ClusterDetail JSON size. Defaults to
	// DefaultByteBudget when <= 0 and is floored at minByteBudget.
	ByteBudget int
	// Redact, when non-nil, scrubs free-text diagnostic fields before clipping.
	Redact func(string) string
}

// ClusterProfileRow describes one profile targeting a cluster, with its
// evaluated per-target delivery state on that cluster.
type ClusterProfileRow struct {
	Profile    Ref            `json:"profile"`
	Delivery   *TargetSummary `json:"delivery,omitempty"`
	PauseState PauseState     `json:"pauseState,omitempty"`

	SyncMode             string `json:"syncMode,omitempty"`
	StopMatchingBehavior string `json:"stopMatchingBehavior,omitempty"`
	Paused               bool   `json:"paused,omitempty"`

	Explanation *TargetExplanation `json:"explanation,omitempty"`
}

// ClusterDetail is the wire response for GET /api/sveltos/clusters/{type}/{namespace}/{name}.
type ClusterDetail struct {
	Context      string                  `json:"context"`
	Registration RegistrationRow         `json:"registration"`
	Profiles     Page[ClusterProfileRow] `json:"profiles"`

	NonTargeting *Page[ClusterProfileRow] `json:"nonTargeting,omitempty"`
	Applied      Page[AppliedEvidence]    `json:"applied,omitzero"`

	AppliedState           AppliedState    `json:"appliedState,omitempty"`
	AppliedUnavailableCode readreason.Code `json:"appliedUnavailableCode,omitempty"`

	EnvelopeTruncated []string                         `json:"envelopeTruncated,omitempty"`
	Partial           bool                             `json:"partial,omitempty"`
	Coverage          map[string]*resourceapi.Coverage `json:"coverage"`
	// Pre-packing targeting disagreement summary computed for callers that set
	// IncludeTargetingExplanations (e.g. MCP), independent of response packing.
	TargetingDisagreements Page[ClusterProfileRow] `json:"targetingDisagreements,omitzero"`

	TargetingDisagreementsTotalIsLowerBound bool `json:"-"`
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
	Context                    string
	FilterHash                 string
	ProfilesFilterHash         string
	RegistrationsFilterHash    string
	ProfilesCoverage           map[string]*resourceapi.Coverage
	RegistrationsCoverage      map[string]*resourceapi.Coverage
	Installed                  *bool
	ClusterProfiles            []*unstructured.Unstructured
	Profiles                   []*unstructured.Unstructured
	Summaries                  []*unstructured.Unstructured
	Reports                    []*unstructured.Unstructured
	SveltosClusters            []*unstructured.Unstructured
	CAPIClusters               []*unstructured.Unstructured
	RolloutRegistrations       []*unstructured.Unstructured
	HasRolloutRegistrations    bool
	ClusterProfilesRead        ScopeRead
	ProfilesRead               ScopeRead
	SummariesRead              ScopeRead
	SveltosClustersRead        ScopeRead
	RolloutSveltosClustersRead ScopeRead
	RolloutCAPIClustersRead    ScopeRead
	IncludeProfiles            bool
	IncludeRegistrations       bool
	IncludeDestinations        bool
	DestinationsDisabled       bool
	Destinations               map[TargetKey]DestinationIdentity
	// ResolveDestinations supplies destination identities for visible registrations.
	// When set and enabled, its result takes precedence over Destinations.
	ResolveDestinations func(map[TargetKey]DestinationTarget) map[TargetKey]DestinationIdentity
	FilterTargets       map[TargetKey]bool
	ProfilesLimit       int
	ProfilesCursor      string
	RegistrationsLimit  int
	RegistrationsCursor string
	// TargetNamespaceAllowed, when non-nil, projects target membership through
	// the caller's target-namespace visibility before building rows, counts,
	// reasons, coverage, cursors, or revisions.
	TargetNamespaceAllowed func(ns string) bool
	// DisplayNamespaceAllowed, when non-nil, narrows displayed targets and counts
	// after caller-scoped rollout wave evaluation.
	DisplayNamespaceAllowed func(ns string) bool
	// RegistrationNamespaceAllowed, when non-nil, filters SveltosCluster and
	// profile-derived CAPI Cluster refs before building registrations[] and totals.
	RegistrationNamespaceAllowed func(ns string) bool
	Coverage                     map[string]*resourceapi.Coverage
	// ByteBudget caps the serialized Overview JSON size. 0 disables packing truncation.
	ByteBudget int
	// Redact, when non-nil, scrubs free-text diagnostic fields before clipping.
	Redact func(string) string
}

// OverviewCounts reports exact pre-truncation totals across the overview.
type OverviewCounts struct {
	ClusterProfiles int `json:"clusterProfiles"`
	Profiles        int `json:"profiles"`
	Registrations   int `json:"registrations"`
}

// OverviewPage carries display paging metadata for overview sections.

// Overview is the wire response for GET/POST /api/sveltos/overview.
type Overview struct {
	ProfilesPartial      bool          `json:"profilesPartial,omitempty"`
	RegistrationsPartial bool          `json:"registrationsPartial,omitempty"`
	Context              string        `json:"context"`
	Installed            *bool         `json:"installed,omitempty"`
	Scope                DeliveryScope `json:"scope"`

	Partial              bool                 `json:"partial,omitempty"`
	DestinationsDisabled bool                 `json:"destinationsDisabled,omitempty"`
	Counts               OverviewCounts       `json:"counts"`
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
	RemovalPreviewsCursor      string
	FilterHash                 string
	Limit                      int
	RemovalPreviewsLimit       int
	Query                      string
	StateFilter                TargetState
	IncludeEvidence            bool
	IncludePlanOverview        bool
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
	// projection's ReadPlanOptions for each ClusterReport so derived plans and
	// raw REST/MCP report projection always make the same D1 owner decision.
	PlanOptionsForReport     func(report *unstructured.Unstructured) ReadPlanOptions
	ExplainTargets           []TargetKey
	IncludeExplainCandidates bool
	ExplainCandidatesOnly    bool
	Sets                     []*unstructured.Unstructured
	SetsRead                 ScopeRead
	SiblingProfiles          []*unstructured.Unstructured
	SiblingProfilesRead      ScopeRead
	Coverage                 map[string]*resourceapi.Coverage
	// ByteBudget caps the serialized ProfileDetail JSON size. Defaults to
	// DefaultByteBudget when <= 0 and is floored at minByteBudget.
	ByteBudget int
	// Redact, when non-nil, scrubs free-text diagnostic fields before clipping.
	Redact func(string) string
	// PlanRedact, when non-nil, scrubs dry-run plan diffs and messages even when
	// Redact is nil. Falls back to Redact when nil.
	PlanRedact func(string) string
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
	SuspensionReason     string `json:"suspensionReason,omitempty"`
}

// FeatureDetail is the evaluated per-feature status inside TargetDetail and SummaryDrawerFacts.
type FeatureDetail struct {
	FeatureID           string        `json:"featureID"`
	Status              string        `json:"status"`
	Failing             bool          `json:"failing,omitempty"`
	Retrying            bool          `json:"retrying,omitempty"`
	NonRetriable        bool          `json:"nonRetriable,omitempty"`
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

// PendingItem describes one undeployed change recorded in ClusterSummary
// status.pendingFeatures[].items while reconciliation is suspended.
type PendingItem struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Change    string `json:"change"`
	Detail    string `json:"detail,omitempty"`
}

// PendingFeature describes a feature with undeployed changes while
// reconciliation of a ClusterSummary is suspended.
type PendingFeature struct {
	FeatureID      string        `json:"featureID"`
	Reason         string        `json:"reason"`
	Message        string        `json:"message,omitempty"`
	Items          []PendingItem `json:"items,omitempty"`
	ItemsTruncated bool          `json:"itemsTruncated,omitempty"`
}

// TargetDiagnostics holds feature and Helm reconciliation evidence for a summary.
type TargetDiagnostics struct {
	PendingFeatures []PendingFeature    `json:"pendingFeatures,omitempty"`
	ModeNote        *ModeNoteInfo       `json:"modeNote,omitempty"`
	Dependencies    string              `json:"dependencies,omitempty"`
	Features        []FeatureDetail     `json:"features"`
	HelmReleases    []HelmReleaseDetail `json:"helmReleases,omitempty"`
}

// TargetDetail holds the full per-target delivery evaluation for ProfileDetail.
type TargetDetail struct {
	TargetSummary
	TargetDiagnostics
	SummaryPaused     bool   `json:"summaryPaused,omitempty"`
	SummarySuspension string `json:"summarySuspension,omitempty"`

	HasNonRetriableFailure bool   `json:"hasNonRetriableFailure,omitempty"`
	ClusterPausedReason    string `json:"clusterPausedReason,omitempty"`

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
	MembershipRemovalPreview TargetMembership = "removalPreview"
	MembershipNotTargeted    TargetMembership = "notTargeted"
	MembershipUnverified     TargetMembership = "unverified"
)

// Page reports the number of observed rows before response bounds.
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
	Ref               Ref                              `json:"ref"`
	Membership        TargetMembership                 `json:"membership"`
	StaleRegistration bool                             `json:"staleRegistration,omitempty"`
	Target            *TargetDetail                    `json:"target,omitempty"`
	Cleanup           *TargetSummary                   `json:"cleanup,omitempty"`
	RemovalPreview    *TargetDetail                    `json:"removalPreview,omitempty"`
	Targeting         *TargetExplanation               `json:"targeting,omitempty"`
	Coverage          map[string]*resourceapi.Coverage `json:"coverage,omitempty"`
}

// ProfileDetail is the wire response for GET /api/sveltos/profiles/{kind}/{namespace}/{name}.
type ProfileDetail struct {
	EvidenceTruncated bool   `json:"evidenceTruncated,omitempty"`
	Context           string `json:"context"`
	ProfileSummary
	StateCounts            map[TargetState]int     `json:"stateCounts,omitempty"`
	HasClusterPausedTarget bool                    `json:"hasClusterPausedTarget,omitempty"`
	HasNonRetriableFailure bool                    `json:"hasNonRetriableFailure,omitempty"`
	Annotations            map[string]string       `json:"annotations,omitempty"`
	OwnerReferences        []Ref                   `json:"ownerReferences,omitempty"`
	Relationships          *topology.Relationships `json:"relationships,omitempty"`
	SpecSummary            SpecSummary             `json:"specSummary"`
	EnvelopeTruncated      []string                `json:"envelopeTruncated,omitempty"`
	Targets                Page[TargetDetail]      `json:"targets,omitzero"`
	SelectedTarget         *SelectedTarget         `json:"selectedTarget,omitempty"`
	Cleanup                Page[TargetSummary]     `json:"cleanup,omitzero"`

	RemovalPreviews Page[TargetDetail] `json:"removalPreviews,omitzero"`
	PlanOverview    Page[PlanGroup]    `json:"planOverview,omitzero"`

	PlanUnavailableCount int                      `json:"planUnavailableCount,omitempty"`
	Targeting            *Page[TargetExplanation] `json:"targeting,omitempty"`

	ExplainCandidates Page[Ref] `json:"explainCandidates,omitzero"`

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
	AppliedStateNoConfiguration AppliedState = "noConfiguration"
	// AppliedStateNoProfileGroup means the cluster's ClusterConfiguration exists
	// but contains no group entry for this profile.
	AppliedStateNoProfileGroup AppliedState = "noProfileGroup"
	// AppliedStateOwnerMismatch means a group with the profile's kind/name exists
	// in the ClusterConfiguration, but its recorded owner UID differs from the
	// profile's UID (e.g. a recreated profile before Sveltos reconciled).
	AppliedStateOwnerMismatch AppliedState = "ownerMismatch"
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
	ReleaseName             string `json:"releaseName"`
	StorageNamespace        string `json:"storageNamespace,omitempty"`
	StorageNamespaceMissing bool   `json:"storageNamespaceMissing,omitempty"`
	ChartVersion            string `json:"chartVersion,omitempty"`
	RepoURL                 string `json:"repoURL,omitempty"`
	LastAppliedTime         string `json:"lastAppliedTime,omitempty"`
}

// AppliedEvidence holds bounded applied-object evidence for one target on ProfileDetail.
type AppliedEvidence struct {
	Profile         *Ref                  `json:"profile,omitempty"`
	AppliedState    AppliedState          `json:"appliedState"`
	Historical      bool                  `json:"historical,omitempty"`
	Resources       Page[AppliedResource] `json:"resources,omitzero"`
	Charts          Page[AppliedChart]    `json:"charts,omitzero"`
	Unavailable     string                `json:"unavailable,omitempty"`
	UnavailableCode readreason.Code       `json:"unavailableCode,omitempty"`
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

// PlanState reports whether a target's dry-run plan was reported, is still
// pending from Sveltos, or could not be read.
type PlanState string

const (
	PlanStateReported    PlanState = "reported"
	PlanStatePending     PlanState = "pending"
	PlanStateUnavailable PlanState = "unavailable"
)

// PlanPreviewState classifies a reported dry-run plan by worst action
// precedence (error > wouldConflict > changes > other > clean).
type PlanPreviewState string

const (
	PlanPreviewError         PlanPreviewState = "error"
	PlanPreviewWouldConflict PlanPreviewState = "wouldConflict"
	PlanPreviewChanges       PlanPreviewState = "changes"
	PlanPreviewOther         PlanPreviewState = "other"
	PlanPreviewClean         PlanPreviewState = "clean"
)

// PlanActionCounts tallies exact upstream ClusterReport actions mapped into
// typed buckets.
type PlanActionCounts struct {
	Create   int `json:"create"`
	Update   int `json:"update"`
	Delete   int `json:"delete"`
	Conflict int `json:"conflict"`
	NoAction int `json:"noAction"`
	Error    int `json:"error"`
	Other    int `json:"other"`
}

// PlanFreshnessStatus states what Radar can honestly infer about whether a
// ClusterReport reflects the current profile spec.
type PlanFreshnessStatus string

const (
	PlanFreshnessUnknown      PlanFreshnessStatus = "unknown"
	PlanFreshnessPreviousSpec PlanFreshnessStatus = "previousSpec"
)

// PlanFreshnessBasis records the evidence source for a non-unknown freshness status.
type PlanFreshnessBasis string

const (
	PlanFreshnessBasisSpecCopyDiff PlanFreshnessBasis = "spec_copy_diff"
)

// PlanFreshness pairs freshness status with its evidence basis when known.
type PlanFreshness struct {
	Status PlanFreshnessStatus `json:"status"`
	Basis  PlanFreshnessBasis  `json:"basis,omitempty"`
}

// PlanEntryCategory distinguishes Kubernetes resource entries from Helm release entries.
type PlanEntryCategory string

const (
	PlanEntryCategoryResource    PlanEntryCategory = "resource"
	PlanEntryCategoryHelmRelease PlanEntryCategory = "helmRelease"
)

// PlanWithheldContent records whether a withheld entry's original content was a
// unified diff or a non-diff status/error message.
type PlanWithheldContent string

const (
	WithheldContentDiff    PlanWithheldContent = "diff"
	WithheldContentMessage PlanWithheldContent = "message"
)

// PlanStructureReason states why a plan was downgraded to structure-only detail.
type PlanStructureReason string

const (
	PlanStructureOwnerUnresolved PlanStructureReason = "owner_unresolved"
)

// PlanEntryRef identifies the Kubernetes object or Helm release named by a PlanEntry.
// Group is always serialized explicitly ("" means the core API group).
type PlanEntryRef struct {
	Group            string `json:"group"`
	Kind             string `json:"kind"`
	Namespace        string `json:"namespace,omitempty"`
	Name             string `json:"name"`
	ChartName        string `json:"chartName,omitempty"`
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
// PlanDetailLevel describes how much report content is visible to the caller.
type PlanDetailLevel string

const (
	PlanDetailStructure PlanDetailLevel = "structure"
	PlanDetailFull      PlanDetailLevel = "full"
)

// Plan is the evaluated dry-run plan for one target cluster derived from its
// redacted ClusterReport, profile spec, and optional ClusterSummary.
type Plan struct {
	Unavailable             string               `json:"unavailable,omitempty"`
	State                   PlanState            `json:"state"`
	Detail                  PlanDetailLevel      `json:"detail,omitempty"`
	StructureReason         PlanStructureReason  `json:"structureReason,omitempty"`
	PreviewState            PlanPreviewState     `json:"previewState,omitempty"`
	Summary                 string               `json:"summary,omitempty"`
	ActionCounts            *PlanActionCounts    `json:"actionCounts,omitempty"`
	Freshness               *PlanFreshness       `json:"freshness,omitempty"`
	Pending                 []string             `json:"pending,omitempty"`
	Failed                  []string             `json:"failed,omitempty"`
	WithheldReasons         []PlanWithheldReason `json:"withheldReasons,omitempty"`
	EntriesExcludedNoAction int                  `json:"entriesExcludedNoAction,omitempty"`
	Entries                 Page[PlanEntry]      `json:"entries,omitzero"`

	Truncated       bool            `json:"truncated,omitempty"`
	UnavailableCode readreason.Code `json:"unavailableCode,omitempty"`
}

// targetPlan pairs a target cluster reference with its evaluated Plan for plan grouping.
type targetPlan struct {
	Target Ref
	Plan   Plan
}

// PlanGroupingBasis identifies the evidence shared by targets in a plan group.
type PlanGroupingBasis string

// PlanGroupBasisActionOutline groups targets by their visible actions and references.
const PlanGroupBasisActionOutline PlanGroupingBasis = "action_outline"

// PlanGroup groups targets whose visible action/ref plan outlines match.
// Concrete per-target diffs are fetched on the selected target.
type PlanGroup struct {
	Plan
	GroupingBasis PlanGroupingBasis `json:"groupingBasis,omitempty"`
	Targets       Page[Ref]         `json:"targets"`
}

// DriftResourceRef identifies one drifted resource recorded in feature driftHistory.
type DriftResourceRef struct {
	Group        string `json:"group,omitempty"`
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

	DetailTarget *Ref   `json:"detailTarget,omitempty"`
	DetailLabel  string `json:"detailLabel,omitempty"`
}

// SummaryDrawerFacts holds single-object facts for ClusterSummary drawers.
type SummaryDrawerFacts struct {
	TargetDiagnostics
	OwnerProfile     *Ref        `json:"ownerProfile,omitempty"`
	Target           *Ref        `json:"target,omitempty"`
	State            TargetState `json:"state,omitempty"`
	StateLabel       string      `json:"stateLabel,omitempty"`
	Cleaning         bool        `json:"cleaning,omitempty"`
	Paused           bool        `json:"paused"`
	SuspensionReason string      `json:"suspensionReason,omitempty"`

	StopMatchingBehavior     string `json:"stopMatchingBehavior,omitempty"`
	FailureMessage           string `json:"failureMessage,omitempty"`
	IsOptimisticLockConflict bool   `json:"isOptimisticLockConflict,omitempty"`

	DetailTarget *Ref   `json:"detailTarget,omitempty"`
	DetailLabel  string `json:"detailLabel,omitempty"`
}

// ClusterDrawerFacts holds single-object facts for SveltosCluster drawers.
type ClusterDrawerFacts struct {
	RegistrationRow
	DetailTarget *Ref   `json:"detailTarget,omitempty"`
	DetailLabel  string `json:"detailLabel,omitempty"`
}

// ReportDrawerFacts carries server-derived single-object drawer facts for a ClusterReport.
type ReportDrawerFacts struct {
	OwnerProfile *Ref   `json:"ownerProfile,omitempty"`
	Target       *Ref   `json:"target,omitempty"`
	Plan         *Plan  `json:"plan,omitempty"`
	DetailTarget *Ref   `json:"detailTarget,omitempty"`
	DetailLabel  string `json:"detailLabel,omitempty"`
}

// ConfigurationDrawerFacts carries server-derived single-object drawer facts for a ClusterConfiguration.
type ConfigurationDrawerFacts struct {
	Target    *Ref                  `json:"target,omitempty"`
	HasStatus bool                  `json:"hasStatus,omitempty"`
	Groups    Page[AppliedEvidence] `json:"groups,omitzero"`

	DetailTarget *Ref   `json:"detailTarget,omitempty"`
	DetailLabel  string `json:"detailLabel,omitempty"`
}

// ResourceFacts is attached as resourceReadResponse.Sveltos for generic resource drawers.
type ResourceFacts struct {
	Profile       *ProfileDrawerFacts       `json:"profile,omitempty"`
	Summary       *SummaryDrawerFacts       `json:"summary,omitempty"`
	Cluster       *ClusterDrawerFacts       `json:"cluster,omitempty"`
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
	EvidenceDryRun      ManagerEvidence = "dryRun"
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
	AnnotatedTarget     *TargetKey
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
	name := nestedString(summary.Object, "spec", "clusterName")
	namespace := nestedString(summary.Object, "spec", "clusterNamespace")
	clusterType := nestedString(summary.Object, "spec", "clusterType")
	if name == "" || namespace == "" {
		return Ref{}, false
	}
	switch clusterType {
	case "Sveltos":
		return Ref{
			Group:     ClusterGroup,
			Kind:      "SveltosCluster",
			Namespace: namespace,
			Name:      name,
		}, true
	case "Capi":
		return Ref{
			Group:     CAPIGroup,
			Kind:      "Cluster",
			Namespace: namespace,
			Name:      name,
		}, true
	default:
		return Ref{}, false
	}
}

func profilePauseState(profile *unstructured.Unstructured) (PauseState, string) {
	state, label, _, _ := gitops.SveltosProfilePauseState(profile)
	return PauseState(state), label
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
