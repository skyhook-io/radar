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

const (
	ConfigGroup         = "config.projectsveltos.io"
	ClusterGroup        = "lib.projectsveltos.io"
	CAPIGroup           = "cluster.x-k8s.io"
	PauseAnnotation     = "profile.projectsveltos.io/paused"
	CAPIPauseAnnotation = "cluster.x-k8s.io/paused"
	DryRunMessage       = "mode is DryRun. Nothing is reconciled"

	// DefaultByteBudget is the default pre-serialization JSON size cap (2 MiB).
	DefaultByteBudget = 2 << 20
	// MinByteBudget is the minimum byte budget enforced by BuildProfileDetail (4 KiB).
	MinByteBudget = 4 << 10
	// MaxProblemTargets is the maximum number of non-delivered targets embedded per profile in Overview.
	MaxProblemTargets = 10
	// DefaultTargetsLimit is the default page size for BuildProfileDetail.
	DefaultTargetsLimit = 50
	// MaxTargetsLimit is the maximum page size for BuildProfileDetail.
	MaxTargetsLimit = 200
	// MaxDiagnosticBytes caps repeated diagnostic strings (reasons, failure messages, annotations).
	MaxDiagnosticBytes = 4096
	// MaxSpecSummaryItems caps each SpecSummary list, selector collection, and profile dependency list.
	MaxSpecSummaryItems = 50
	// MaxEnvelopeAnnotations caps the number of annotations included in ProfileDetail.
	MaxEnvelopeAnnotations = 50
	// MaxEnvelopeLabels caps the number of labels included in ProfileDetail.
	MaxEnvelopeLabels = 50
	// MaxAutoEvidenceTargets is the largest target count for which include=evidence
	// without an explicit target auto-attaches per-target applied/plan evidence.
	MaxAutoEvidenceTargets = 10
	// MaxExplainTargets is the maximum number of clusters accepted by ?explain=.
	MaxExplainTargets = 10
	// MaxAppliedResourcesPerTarget caps applied resources per target on ProfileDetail.
	MaxAppliedResourcesPerTarget = 500
	// MaxAppliedChartsPerTarget caps applied Helm charts per target on ProfileDetail.
	MaxAppliedChartsPerTarget = 200
	// MaxClusterAppliedResources caps total applied resources across groups on ClusterDetail.
	MaxClusterAppliedResources = 2000
	// MaxClusterAppliedCharts caps total applied Helm charts across groups on ClusterDetail.
	MaxClusterAppliedCharts = 500
	// MaxPlanEntriesPerTarget caps dry-run plan entries per target or plan group.
	MaxPlanEntriesPerTarget = 500
	// MaxPlanDiffBytes caps each individual unified diff string in a dry-run plan (8 KiB).
	MaxPlanDiffBytes = 8 << 10
	// MaxPlanTotalDiffBytes caps total unified diff bytes across a response (256 KiB).
	MaxPlanTotalDiffBytes = 256 << 10
)

// ErrDetailTooLarge is returned by BuildOverview, BuildProfileDetail, and
// BuildClusterDetail when the required minimum response exceeds the byte budget.
var ErrDetailTooLarge = errors.New("profile detail exceeds byte budget")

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
	StateNotStarted    TargetState = "not-started"
	StateUnknown       TargetState = "unknown"
	StatePaused        TargetState = "paused"
	StateDryRun        TargetState = "dry-run"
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

// StateRank returns the worst-first sort rank of state. StateCleanup ranks
// immediately after StateOrder; unrecognized or empty states rank last.
func StateRank(state TargetState) int {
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
	PauseRequested       PauseState = "pause-requested"
	PauseResumeRequested PauseState = "resume-requested"
	PauseSuspended       PauseState = "suspended"
)

// TargetingVerdict is the evaluated targeting outcome for one profile and cluster.
type TargetingVerdict string

const (
	VerdictMatch   TargetingVerdict = "match"
	VerdictNoMatch TargetingVerdict = "no-match"
	VerdictUnknown TargetingVerdict = "unknown"
)

// RecordedTargeting describes whether Sveltos recorded a cluster in a profile's
// status.matchingClusters.
type RecordedTargeting string

const (
	RecordedMatch        RecordedTargeting = "match"
	RecordedNoMatch      RecordedTargeting = "no-match"
	RecordedNotEvaluated RecordedTargeting = "not-evaluated"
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

// TargetingInput feeds ExplainTargeting.
type TargetingInput struct {
	Profile             *unstructured.Unstructured
	Cluster             ClusterRef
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
	Ref             ClusterRef        `json:"ref"`
	Verdict         TargetingVerdict  `json:"verdict"`
	Reason          string            `json:"reason"`
	Checks          []TargetingCheck  `json:"checks"`
	ChecksTotal     int               `json:"checksTotal,omitempty"`
	ChecksTruncated bool              `json:"checksTruncated,omitempty"`
	Recorded        RecordedTargeting `json:"recorded"`
	Disagreement    bool              `json:"disagreement,omitempty"`
	Delivery        *TargetSummary    `json:"delivery,omitempty"`
	ProfilePaused   bool              `json:"profilePaused,omitempty"`
	SummaryPaused   bool              `json:"summaryPaused,omitempty"`
	ClusterPaused   bool              `json:"clusterPaused,omitempty"`
	Disconnected    bool              `json:"disconnected,omitempty"`
}

// NonTargetingProfile pairs a readable profile that does not record a cluster
// as a target with its evaluated TargetExplanation.
type NonTargetingProfile struct {
	Kind        string            `json:"kind"`
	Namespace   string            `json:"namespace"`
	Name        string            `json:"name"`
	UID         string            `json:"uid,omitempty"`
	SyncMode    string            `json:"syncMode,omitempty"`
	Paused      bool              `json:"paused,omitempty"`
	Explanation TargetExplanation `json:"explanation"`
}

// RolloutPosition describes where a target sits in a staged rollout.
type RolloutPosition string

const (
	RolloutCurrent  RolloutPosition = "current"
	RolloutPrevious RolloutPosition = "previous"
	RolloutWaiting  RolloutPosition = "waiting"
	RolloutUnknown  RolloutPosition = "unknown"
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

// ObjectRef identifies a Kubernetes object in responses (ClusterSummary, Profile, etc.).
type ObjectRef struct {
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

// OwnerRef mirrors metadata.ownerReferences entries needed by GitOps write guards.
type OwnerRef struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	UID        string `json:"uid,omitempty"`
	Controller *bool  `json:"controller,omitempty"`
}

// ClusterRef identifies a target cluster (SveltosCluster or Cluster API Cluster).
type ClusterRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	UID       string `json:"uid,omitempty"`
}

// Key returns the normalized TargetKey for c (API version and UID excluded).
func (c ClusterRef) Key() TargetKey {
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

// SourceSummary summarizes the kinds of payload sources configured on a profile.
type SourceSummary struct {
	Kinds []string `json:"kinds,omitempty"`
	Count int      `json:"count"`
}

// ProfileSource summarizes a profile's chart or referenced ConfigMap/Secret source.
type ProfileSource struct {
	RepositoryURL   string `json:"repositoryURL,omitempty"`
	ChartName       string `json:"chartName,omitempty"`
	ChartVersion    string `json:"chartVersion,omitempty"`
	ReferencedCount int    `json:"referencedCount,omitempty"`
	Label           string `json:"label,omitempty"`
}

// EffectiveFeature is the shared output of EffectiveFeatureState used by
// delivery evaluation, Issues, drawer facts, and Timeline diffs.
type EffectiveFeature struct {
	FeatureID           string `json:"featureID"`
	RawStatus           string `json:"rawStatus,omitempty"`
	DisplayStatus       string `json:"displayStatus"`
	Failing             bool   `json:"failing"`
	Retrying            bool   `json:"retrying,omitempty"`
	NonRetriable        bool   `json:"nonRetriable,omitempty"`
	Cleaning            bool   `json:"cleaning,omitempty"`
	FailureMessage      string `json:"failureMessage,omitempty"`
	FailureReason       string `json:"failureReason,omitempty"`
	ConsecutiveFailures int64  `json:"consecutiveFailures,omitempty"`
	LastAppliedTime     string `json:"lastAppliedTime,omitempty"`
	LastAttemptTime     string `json:"lastAttemptTime,omitempty"`
}

// DestinationIdentity carries sanitized cluster endpoint and CA fingerprints.
type DestinationIdentity struct {
	Server           string   `json:"server,omitempty"`
	PathHash         string   `json:"pathHash,omitempty"`
	CAFingerprints   []string `json:"caFingerprints,omitempty"`
	IdentitySource   string   `json:"identitySource,omitempty"`
	UnresolvedReason string   `json:"unresolvedReason,omitempty"`
}

// HubMatch records cross-cluster correlation stamped by Radar Hub.
type HubMatch struct {
	ClusterID   string `json:"clusterId,omitempty"`
	ClusterName string `json:"clusterName,omitempty"`
	Match       string `json:"match"`
	Reason      string `json:"reason"`
}

// DeliveryCounts aggregates matched-target delivery states and cleanup records.
type DeliveryCounts struct {
	Total         int `json:"total"`
	Delivered     int `json:"delivered,omitempty"`
	Failed        int `json:"failed,omitempty"`
	Conflict      int `json:"conflict,omitempty"`
	WouldConflict int `json:"wouldConflict,omitempty"`
	Blocked       int `json:"blocked,omitempty"`
	Provisioning  int `json:"provisioning,omitempty"`
	Waiting       int `json:"waiting,omitempty"`
	Previous      int `json:"previous,omitempty"`
	NotStarted    int `json:"notStarted,omitempty"`
	Unknown       int `json:"unknown,omitempty"`
	Paused        int `json:"paused,omitempty"`
	DryRun        int `json:"dryRun,omitempty"`
	Cleanup       int `json:"cleanup,omitempty"`
	Attention     int `json:"attention,omitempty"`
}

// TargetSummary is the compact per-target record used in problemTargets[],
// projectedTargets[], and target lists.
type TargetSummary struct {
	Ref                       ClusterRef        `json:"ref"`
	State                     TargetState       `json:"state"`
	HealthEligibility         HealthEligibility `json:"healthEligibility,omitempty"`
	Cleaning                  bool              `json:"cleaning,omitempty"`
	Unmatched                 bool              `json:"unmatched,omitempty"`
	Historical                bool              `json:"historical,omitempty"`
	Reason                    string            `json:"reason,omitempty"`
	RolloutPosition           RolloutPosition   `json:"rolloutPosition,omitempty"`
	RolloutPositionUnverified bool              `json:"rolloutPositionUnverified,omitempty"`
	RolloutEvidenceGap        bool              `json:"rolloutEvidenceGap,omitempty"`
	HasDrift                  bool              `json:"hasDrift,omitempty"`
	DriftReconciled           bool              `json:"driftReconciled,omitempty"`
	LastApplied               string            `json:"lastApplied,omitempty"`
	LastAttemptTime           string            `json:"lastAttemptTime,omitempty"`
	SummaryRef                *ObjectRef        `json:"summaryRef,omitempty"`
	StaleRegistration         bool              `json:"staleRegistration,omitempty"`
	HelmTargets               []HelmTarget      `json:"helmTargets,omitempty"`
	HubMatch                  *HubMatch         `json:"hubMatch,omitempty"`
}

// ProfileOverview is one display-only board row for a ClusterProfile or Profile.
type ProfileOverview struct {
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
	Source                 ProfileSource     `json:"source"`
	SourceSummary          SourceSummary     `json:"sourceSummary"`
	Delivery               DeliveryRollup    `json:"delivery"`
	ProfileContext         *ProfileContext   `json:"profileContext,omitempty"`
	Partial                bool              `json:"partial,omitempty"`
}

// ScopedProfileView carries a profile's delivery projected onto a selected subset of target keys.
type ScopedProfileView struct {
	DeliveryLabel string      `json:"deliveryLabel"`
	Reason        string      `json:"reason,omitempty"`
	Worst         TargetState `json:"worst,omitempty"`
	BoardState    TargetState `json:"boardState,omitempty"`
	Attention     int         `json:"attention,omitempty"`
	CleanupCount  int         `json:"cleanupCount,omitempty"`
	LastApplied   string      `json:"lastApplied,omitempty"`
	Destination   string      `json:"destination"`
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
	RegistrationNotRegistered RegistrationState = "not-registered"
	RegistrationUnknown       RegistrationState = "unknown"
)

// RegistrationOverview describes one registered target (SveltosCluster or
// profile-derived CAPI Cluster).
type RegistrationOverview struct {
	Ref                 ClusterRef           `json:"ref"`
	APIVersion          string               `json:"apiVersion,omitempty"`
	Labels              map[string]string    `json:"labels,omitempty"`
	Registered          bool                 `json:"registered,omitempty"`
	RegistrationState   RegistrationState    `json:"registrationState,omitempty"`
	Ready               *bool                `json:"ready,omitempty"`
	Disconnected        bool                 `json:"disconnected,omitempty"`
	ConnectionStatus    string               `json:"connectionStatus,omitempty"`
	Reason              string               `json:"reason,omitempty"`
	KubernetesVersion   string               `json:"kubernetesVersion,omitempty"`
	Paused              bool                 `json:"paused,omitempty"`
	PullMode            bool                 `json:"pullMode,omitempty"`
	AgentLastReportTime string               `json:"agentLastReportTime,omitempty"`
	KubeconfigSecret    string               `json:"kubeconfigSecret,omitempty"`
	ProfileCount           int                  `json:"profileCount,omitempty"`
	HealthEligibleProfiles int                  `json:"healthEligibleProfiles,omitempty"`
	ProfilesPartial        bool                 `json:"profilesPartial,omitempty"`
	UnevaluatedProfiles    int                  `json:"unevaluatedProfiles,omitempty"`
	Delivery               *DeliveryRollup      `json:"delivery,omitempty"`
	Partial                bool                 `json:"partial,omitempty"`
	Destination            *DestinationIdentity `json:"destination,omitempty"`
	HubMatch               *HubMatch            `json:"hubMatch,omitempty"`
}

// ClusterRowsInput feeds BuildClusterRows to build registration rows with
// per-cluster delivery rollups.
type ClusterRowsInput struct {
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
	Context                       string
	Target                        ClusterRef
	Registration                  *unstructured.Unstructured
	RegistrationState             RegistrationState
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
	// DefaultByteBudget when <= 0 and is floored at MinByteBudget.
	ByteBudget int
	// Redact, when non-nil, scrubs free-text diagnostic fields before clipping.
	Redact func(string) string
}

// ClusterProfileTargeting describes one profile targeting a cluster, with its
// evaluated per-target delivery state on that cluster.
type ClusterProfileTargeting struct {
	Kind                      string             `json:"kind"`
	Namespace                 string             `json:"namespace"`
	Name                      string             `json:"name"`
	UID                       string             `json:"uid,omitempty"`
	SyncMode                  string             `json:"syncMode,omitempty"`
	StopMatchingBehavior      string             `json:"stopMatchingBehavior,omitempty"`
	Paused                    bool               `json:"paused,omitempty"`
	State                     TargetState        `json:"state"`
	Cleaning                  bool               `json:"cleaning,omitempty"`
	Historical                bool               `json:"historical,omitempty"`
	RolloutPosition           RolloutPosition    `json:"rolloutPosition,omitempty"`
	RolloutPositionUnverified bool               `json:"rolloutPositionUnverified,omitempty"`
	HasDrift                  bool               `json:"hasDrift,omitempty"`
	DriftReconciled           bool               `json:"driftReconciled,omitempty"`
	Reason                    string             `json:"reason,omitempty"`
	LastApplied               string             `json:"lastApplied,omitempty"`
	LastAttemptTime           string             `json:"lastAttemptTime,omitempty"`
	SummaryRef                *ObjectRef         `json:"summaryRef,omitempty"`
	Explanation               *TargetExplanation `json:"explanation,omitempty"`
}

// ClusterDetail is the wire response for GET /api/sveltos/clusters/{type}/{namespace}/{name}.
type ClusterDetail struct {
	Context                string                           `json:"context"`
	Registration           RegistrationOverview             `json:"registration"`
	Profiles               []ClusterProfileTargeting        `json:"profiles"`
	ProfilesTotal          int                              `json:"profilesTotal"`
	ProfilesTruncated      bool                             `json:"profilesTruncated,omitempty"`
	NonTargeting           []NonTargetingProfile            `json:"nonTargeting,omitzero"`
	NonTargetingTotal      int                              `json:"nonTargetingTotal,omitempty"`
	Offset                 int                              `json:"offset,omitempty"`
	Limit                  int                              `json:"limit,omitempty"`
	NextOffset             *int                             `json:"nextOffset,omitempty"`
	HasMore                bool                             `json:"hasMore,omitempty"`
	Applied                []AppliedGroup                   `json:"applied,omitzero"`
	AppliedOmittedGroups   int                              `json:"appliedOmittedGroups,omitempty"`
	AppliedState           AppliedState                     `json:"appliedState,omitempty"`
	AppliedUnavailableCode readreason.Code                  `json:"appliedUnavailableCode,omitempty"`
	AppliedTruncated       bool                             `json:"appliedTruncated,omitempty"`
	EnvelopeTruncated      []string                         `json:"envelopeTruncated,omitempty"`
	Partial                bool                             `json:"partial,omitempty"`
	Coverage               map[string]*resourceapi.Coverage `json:"coverage"`
	// Pre-packing targeting disagreement summary computed for callers that set
	// IncludeTargetingExplanations (e.g. MCP), independent of response packing.
	TargetingDisagreements                  []NonTargetingProfile `json:"-"`
	TargetingDisagreementsTotal             int                   `json:"-"`
	TargetingDisagreementsTruncated         bool                  `json:"-"`
	TargetingDisagreementsTotalIsLowerBound bool                  `json:"-"`
}

// OverviewInput feeds BuildOverview. Objects should be unstripped.
type OverviewInput struct {
	Context                 string
	SessionGen              string
	AuthDigest              string
	ProfilesAuthDigest      string
	RegistrationsAuthDigest string
	FilterHash              string
	ProfilesFilterHash      string
	RegistrationsFilterHash string
	ProfilesCoverage        map[string]*resourceapi.Coverage
	RegistrationsCoverage   map[string]*resourceapi.Coverage
	Installed                  bool
	ExpectedSatisfied          bool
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
	FilterTargets              map[TargetKey]bool
	ProfilesLimit              int
	ProfilesCursor             string
	RegistrationsLimit         int
	RegistrationsCursor        string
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
	ClusterProfiles   int `json:"clusterProfiles"`
	Profiles          int `json:"profiles"`
	Registrations     int `json:"registrations"`
	AttentionProfiles int `json:"attentionProfiles"`
}

// OverviewPage carries revision-bound display paging metadata for overview sections.
type OverviewPage struct {
	Total      int    `json:"total"`
	Limit      int    `json:"limit"`
	HasMore    bool   `json:"hasMore"`
	NextCursor string `json:"nextCursor,omitempty"`
	PageReset  bool   `json:"pageReset"`
	Revision   string `json:"revision,omitempty"`
	Partial    bool   `json:"partial,omitempty"`
}

// Overview is the wire response for GET/POST /api/sveltos/overview.
type Overview struct {
	Context                string                           `json:"context"`
	SessionGen             string                           `json:"sessionGen,omitempty"`
	Installed              bool                             `json:"installed"`
	ExpectedSatisfied      bool                             `json:"expectedSatisfied,omitempty"`
	Scope                  DeliveryScope                    `json:"scope"`
	Truncated              bool                             `json:"truncated,omitempty"`
	RegistrationsTruncated bool                             `json:"registrationsTruncated,omitempty"`
	Partial                bool                             `json:"partial,omitempty"`
	DestinationsDisabled   bool                             `json:"destinationsDisabled,omitempty"`
	Counts                 OverviewCounts                   `json:"counts"`
	Profiles               []ProfileOverview                `json:"profiles,omitzero"`
	ProfilesPage           *OverviewPage                    `json:"profilesPage,omitempty"`
	Registrations          []RegistrationOverview           `json:"registrations,omitzero"`
	RegistrationsPage      *OverviewPage                    `json:"registrationsPage,omitempty"`
	Coverage               map[string]*resourceapi.Coverage `json:"coverage"`
}

// ProfileDetailInput feeds BuildProfileDetail.
type ProfileDetailInput struct {
	Context                    string
	ExpectedSatisfied          bool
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
	CleanupCursor              string
	RemovalPreviewsCursor      string
	AuthDigest                 string
	FilterHash                 string
	Limit                      int
	CleanupLimit               int
	RemovalPreviewsLimit       int
	Query                      string
	StateFilter                TargetState
	IncludeEvidence            bool
	IncludePlanOverview        bool
	Configurations      []*unstructured.Unstructured
	ConfigurationsRead  ScopeRead
	Reports             []*unstructured.Unstructured
	ReportsRead         ScopeRead
	// ReportsFullRead names the namespaces where the caller has exact
	// clusterreports access and receives full (standard-redacted) diffs and
	// messages even when the profile reads from a Secret. Namespaces covered
	// only by ReportsRead still receive diffs/messages on plain profiles, with
	// all diffs and messages withheld when the profile reads from a Secret.
	ReportsFullRead ScopeRead
	// ReportsExactChecked, when non-nil, reports whether the exact
	// clusterreports check completed for namespace ns. Unchecked namespaces
	// covered by ReportsRead fail closed to PlanDetailStructure.
	ReportsExactChecked func(ns string) bool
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
	// DefaultByteBudget when <= 0 and is floored at MinByteBudget.
	ByteBudget int
	// Redact, when non-nil, scrubs free-text diagnostic fields before clipping.
	Redact func(string) string
	// PlanRedact, when non-nil, scrubs dry-run plan diffs and messages even when
	// Redact is nil. Falls back to Redact when nil.
	PlanRedact func(string) string
}

// LabelSelectorRequirement mirrors a Kubernetes label selector match expression.
type LabelSelectorRequirement struct {
	Key      string   `json:"key"`
	Operator string   `json:"operator"`
	Values   []string `json:"values,omitempty"`
}

// LabelSelector summarizes a profile's spec.clusterSelector.
type LabelSelector struct {
	MatchLabels           map[string]string          `json:"matchLabels,omitempty"`
	MatchLabelsTotal      int                        `json:"matchLabelsTotal,omitempty"`
	MatchExpressions      []LabelSelectorRequirement `json:"matchExpressions,omitempty"`
	MatchExpressionsTotal int                        `json:"matchExpressionsTotal,omitempty"`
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
	ClusterSelector        *LabelSelector            `json:"clusterSelector,omitempty"`
	ClusterRefs            []ClusterRef              `json:"clusterRefs,omitempty"`
	ClusterRefsTotal       int                       `json:"clusterRefsTotal,omitempty"`
	SetRefs                []string                  `json:"setRefs,omitempty"`
	SetRefsTotal           int                       `json:"setRefsTotal,omitempty"`
	HelmCharts             []HelmChartSummary        `json:"helmCharts,omitempty"`
	HelmChartsTotal        int                       `json:"helmChartsTotal,omitempty"`
	PolicyRefs             []PolicyRefSummary        `json:"policyRefs,omitempty"`
	PolicyRefsTotal        int                       `json:"policyRefsTotal,omitempty"`
	KustomizationRefs      []KustomizationRefSummary `json:"kustomizationRefs,omitempty"`
	KustomizationRefsTotal int                       `json:"kustomizationRefsTotal,omitempty"`
	StopMatchingBehavior   string                    `json:"stopMatchingBehavior,omitempty"`
	SuspensionReason       string                    `json:"suspensionReason,omitempty"`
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

// TargetDetail holds the full per-target delivery evaluation for ProfileDetail.
type TargetDetail struct {
	TargetSummary
	SummaryPaused          bool                `json:"summaryPaused,omitempty"`
	SummarySuspension      string              `json:"summarySuspension,omitempty"`
	PendingFeatures        []PendingFeature    `json:"pendingFeatures,omitempty"`
	HasNonRetriableFailure bool                `json:"hasNonRetriableFailure,omitempty"`
	ClusterPausedReason    string              `json:"clusterPausedReason,omitempty"`
	ModeNote               string              `json:"modeNote,omitempty"`
	StopMatchingBehavior   string              `json:"stopMatchingBehavior,omitempty"`
	ProfileFailure                         string              `json:"profileFailure,omitempty"`
	ProfileFailureIsOptimisticLockConflict bool                `json:"profileFailureIsOptimisticLockConflict,omitempty"`
	SummaryFailure                         string              `json:"summaryFailure,omitempty"`
	SummaryFailureIsOptimisticLockConflict bool                `json:"summaryFailureIsOptimisticLockConflict,omitempty"`
	Dependencies           string              `json:"dependencies,omitempty"`
	DependencyBlockers     []string            `json:"dependencyBlockers,omitempty"`
	Features               []FeatureDetail     `json:"features"`
	HelmReleases           []HelmReleaseDetail `json:"helmReleases,omitempty"`
	Applied                *AppliedEvidence    `json:"applied,omitempty"`
	Plan                   *PlanEvidence       `json:"plan,omitempty"`
	Truncated              bool                `json:"truncated,omitempty"`
}

// CleanupRecord describes an owned ClusterSummary that is terminating, removing
// features, or targeting a cluster no longer in matchingClusters.
type CleanupRecord struct {
	Ref                  ClusterRef  `json:"ref"`
	SummaryRef           ObjectRef   `json:"summaryRef"`
	Unmatched            bool        `json:"unmatched"`
	State                TargetState `json:"state"`
	Cleaning             bool        `json:"cleaning"`
	StopMatchingBehavior string      `json:"stopMatchingBehavior,omitempty"`
	Reason               string      `json:"reason,omitempty"`
	HubMatch             *HubMatch   `json:"hubMatch,omitempty"`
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

// TargetPage is the cursor-paginated targets envelope on ProfileDetail.
type TargetPage struct {
	Items      []TargetDetail `json:"items"`
	Total      int            `json:"total"`
	Limit      int            `json:"limit"`
	HasMore    bool           `json:"hasMore"`
	PageReset  bool           `json:"pageReset"`
	NextCursor string         `json:"nextCursor,omitempty"`
}

// SelectedTarget is the complete target slot populated whenever ?target=<key>
// is set on ProfileDetail or MCP diagnose(target=...), independent of list filters.
type SelectedTarget struct {
	Ref               ClusterRef                       `json:"ref"`
	Membership        TargetMembership                 `json:"membership"`
	StaleRegistration bool                             `json:"staleRegistration,omitempty"`
	Target            *TargetDetail                    `json:"target,omitempty"`
	Cleanup           *CleanupRecord                   `json:"cleanup,omitempty"`
	RemovalPreview    *TargetDetail                    `json:"removalPreview,omitempty"`
	Targeting         *TargetExplanation               `json:"targeting,omitempty"`
	Coverage          map[string]*resourceapi.Coverage `json:"coverage,omitempty"`
}

// ProfileDetail is the wire response for GET /api/sveltos/profiles/{kind}/{namespace}/{name}.
type ProfileDetail struct {
	Context string `json:"context"`
	ProfileOverview
	StateCounts                DeliveryCounts                   `json:"stateCounts,omitempty"`
	HasClusterPausedTarget     bool                             `json:"hasClusterPausedTarget,omitempty"`
	HasNonRetriableFailure     bool                             `json:"hasNonRetriableFailure,omitempty"`
	Annotations                map[string]string                `json:"annotations,omitempty"`
	OwnerReferences            []OwnerRef                       `json:"ownerReferences,omitempty"`
	Relationships              *topology.Relationships          `json:"relationships,omitempty"`
	SpecSummary                SpecSummary                      `json:"specSummary"`
	EnvelopeTruncated          []string                         `json:"envelopeTruncated,omitempty"`
	Targets                    TargetPage                       `json:"targets"`
	SelectedTarget             *SelectedTarget                  `json:"selectedTarget,omitempty"`
	ExpectedSatisfied          bool                             `json:"expectedSatisfied,omitempty"`
	Cleanup                    []CleanupRecord                  `json:"cleanup"`
	CleanupTotal               int                              `json:"cleanupTotal,omitempty"`
	CleanupTruncated           bool                             `json:"cleanupTruncated,omitempty"`
	CleanupCursor              string                           `json:"cleanupCursor,omitempty"`
	CleanupPageReset           bool                             `json:"cleanupPageReset,omitempty"`
	RemovalPreviews            []TargetDetail                   `json:"removalPreviews,omitempty"`
	RemovalPreviewsTotal       int                              `json:"removalPreviewsTotal,omitempty"`
	RemovalPreviewsTruncated   bool                             `json:"removalPreviewsTruncated,omitempty"`
	RemovalPreviewsCursor      string                           `json:"removalPreviewsCursor,omitempty"`
	RemovalPreviewsPageReset   bool                             `json:"removalPreviewsPageReset,omitempty"`
	PlanOverview               []PlanGroup                      `json:"planOverview,omitzero"`
	PlanOverviewTotal          int                              `json:"planOverviewTotal,omitempty"`
	PlanOverviewOmittedGroups  int                              `json:"planOverviewOmittedGroups,omitempty"`
	PlanUnavailableCount       int                              `json:"planUnavailableCount,omitempty"`
	Targeting                  []TargetExplanation              `json:"targeting,omitzero"`
	TargetingTotal             int                              `json:"targetingTotal,omitempty"`
	TargetingTruncated         bool                             `json:"targetingTruncated,omitempty"`
	ExplainCandidates          []ClusterRef                     `json:"explainCandidates,omitzero"`
	ExplainCandidatesTotal     int                              `json:"explainCandidatesTotal,omitempty"`
	ExplainCandidatesTruncated bool                             `json:"explainCandidatesTruncated,omitempty"`
	EvidenceTruncated          bool                             `json:"evidenceTruncated,omitempty"`
	Coverage                   map[string]*resourceapi.Coverage `json:"coverage"`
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
// Group is always serialized explicitly ("" means the core API group).
// DeploymentType is "Local" or "Remote" when Sveltos recorded it, and empty
// (unknown) when Sveltos did not record a deployment type.
type AppliedResource struct {
	Group           string `json:"group"`
	Kind            string `json:"kind"`
	Namespace       string `json:"namespace,omitempty"`
	Name            string `json:"name"`
	LastAppliedTime string `json:"lastAppliedTime,omitempty"`
	DeploymentType  string `json:"deploymentType,omitempty"`
}

// AppliedChart describes one Helm release recorded in a ClusterConfiguration.
type AppliedChart struct {
	ReleaseName      string `json:"releaseName"`
	ReleaseNamespace string `json:"releaseNamespace,omitempty"`
	ChartVersion     string `json:"chartVersion,omitempty"`
	RepoURL          string `json:"repoURL,omitempty"`
	LastAppliedTime  string `json:"lastAppliedTime,omitempty"`
}

// AppliedGroup holds the objects and Helm charts one profile applied to a cluster.
type AppliedGroup struct {
	State           AppliedState      `json:"state,omitempty"`
	Historical      bool              `json:"historical,omitempty"`
	Kind            string            `json:"kind"`
	Namespace       string            `json:"namespace,omitempty"`
	Name            string            `json:"name"`
	UID             string            `json:"uid,omitempty"`
	Resources       []AppliedResource `json:"resources,omitempty"`
	Charts          []AppliedChart    `json:"charts,omitempty"`
	ResourcesTotal  int               `json:"resourcesTotal,omitempty"`
	ChartsTotal     int               `json:"chartsTotal,omitempty"`
	Truncated       bool              `json:"truncated,omitempty"`
	Unavailable     string            `json:"unavailable,omitempty"`
	UnavailableCode readreason.Code   `json:"unavailableCode,omitempty"`
}

// AppliedEvidence holds bounded applied-object evidence for one target on ProfileDetail.
type AppliedEvidence struct {
	State           AppliedState      `json:"state"`
	Historical      bool              `json:"historical,omitempty"`
	UID             string            `json:"uid,omitempty"`
	Resources       []AppliedResource `json:"resources,omitempty"`
	Charts          []AppliedChart    `json:"charts,omitempty"`
	ResourcesTotal  int               `json:"resourcesTotal,omitempty"`
	ChartsTotal     int               `json:"chartsTotal,omitempty"`
	Truncated       bool              `json:"truncated,omitempty"`
	Unavailable     string            `json:"unavailable,omitempty"`
	UnavailableCode readreason.Code   `json:"unavailableCode,omitempty"`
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
	PlanStructureOwnerUnresolved       PlanStructureReason = "owner_unresolved"
	PlanStructureAccessCheckIncomplete PlanStructureReason = "access_check_incomplete"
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
type PlanDetailLevel string

const (
	PlanDetailStructure PlanDetailLevel = "structure"
	PlanDetailFull      PlanDetailLevel = "full"
)

// Plan is the evaluated dry-run plan for one target cluster derived from its
// redacted ClusterReport, profile spec, and optional ClusterSummary. Hash is
// computed over the full untruncated content visible to the caller before any
// entry or diff cap.
type Plan struct {
	State                   PlanState            `json:"state"`
	Detail                  PlanDetailLevel      `json:"detail,omitempty"`
	StructureReason         PlanStructureReason  `json:"structureReason,omitempty"`
	PreviewState            PlanPreviewState     `json:"previewState,omitempty"`
	Hash                    string               `json:"hash,omitempty"`
	Summary                 string               `json:"summary,omitempty"`
	ActionCounts            *PlanActionCounts    `json:"actionCounts,omitempty"`
	Freshness               *PlanFreshness       `json:"freshness,omitempty"`
	Pending                 []string             `json:"pending,omitempty"`
	Failed                  []string             `json:"failed,omitempty"`
	WithheldReasons         []PlanWithheldReason `json:"withheldReasons,omitempty"`
	EntriesExcludedNoAction int                  `json:"entriesExcludedNoAction,omitempty"`
	Entries                 []PlanEntry          `json:"entries,omitempty"`
	EntriesTotal            int                  `json:"entriesTotal,omitempty"`
	Truncated               bool                 `json:"truncated,omitempty"`
	UnavailableCode         readreason.Code      `json:"unavailableCode,omitempty"`
}

// PlanEvidence is the bounded dry-run plan attached to a TargetDetail.
type PlanEvidence struct {
	Plan
	Unavailable string `json:"unavailable,omitempty"`
}

// TargetPlan pairs a target cluster reference with its evaluated Plan for plan grouping.
type TargetPlan struct {
	Target ClusterRef
	Plan   Plan
}

// PlanGroup groups targets whose pre-truncation full-content plan hashes match.
type PlanGroup struct {
	Plan
	Targets      []ClusterRef `json:"targets"`
	TargetsTotal int          `json:"targetsTotal,omitempty"`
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

// DrawerDetailTarget carries structured GitOps detail navigation intent so each
// host (standalone Radar or embedded Hub) resolves its own route shape.
type DrawerDetailTarget struct {
	Group     string      `json:"group,omitempty"`
	Kind      string      `json:"kind"`
	Namespace string      `json:"namespace,omitempty"`
	Name      string      `json:"name"`
	Target    *ClusterRef `json:"target,omitempty"`
}

// ProfileDrawerFacts holds single-object facts for ClusterProfile and Profile drawers.
type ProfileDrawerFacts struct {
	MatchingCount          int                 `json:"matchingCount"`
	TargetsNotEvaluated    bool                `json:"targetsNotEvaluated,omitempty"`
	SyncMode               string              `json:"syncMode"`
	ModeNote               string              `json:"modeNote,omitempty"`
	SourceSummary          SourceSummary       `json:"sourceSummary"`
	Paused                 bool                `json:"paused"`
	PauseAnnotationPresent bool                `json:"pauseAnnotationPresent"`
	PauseState             PauseState          `json:"pauseState"`
	ReconciliationLabel    string              `json:"reconciliationLabel,omitempty"`
	SpecSummary            SpecSummary         `json:"specSummary"`
	MaxUpdate              string              `json:"maxUpdate,omitempty"`
	Tier                   *int64              `json:"tier,omitempty"`
	DependsOn              []string            `json:"dependsOn,omitempty"`
	DetailTarget           *DrawerDetailTarget `json:"detailTarget,omitempty"`
	DetailLabel            string              `json:"detailLabel,omitempty"`
}

// SummaryDrawerFacts holds single-object facts for ClusterSummary drawers.
type SummaryDrawerFacts struct {
	OwnerProfile             *ObjectRef          `json:"ownerProfile,omitempty"`
	Target                   *ClusterRef         `json:"target,omitempty"`
	State                    TargetState         `json:"state,omitempty"`
	StateLabel               string              `json:"stateLabel,omitempty"`
	Cleaning                 bool                `json:"cleaning,omitempty"`
	Paused                   bool                `json:"paused"`
	SuspensionReason         string              `json:"suspensionReason,omitempty"`
	PendingFeatures          []PendingFeature    `json:"pendingFeatures,omitempty"`
	ModeNote                 string              `json:"modeNote,omitempty"`
	StopMatchingBehavior     string              `json:"stopMatchingBehavior,omitempty"`
	FailureMessage           string              `json:"failureMessage,omitempty"`
	IsOptimisticLockConflict bool                `json:"isOptimisticLockConflict,omitempty"`
	Dependencies             string              `json:"dependencies,omitempty"`
	Features                 []FeatureDetail     `json:"features"`
	HelmReleases             []HelmReleaseDetail `json:"helmReleases,omitempty"`
	DetailTarget             *DrawerDetailTarget `json:"detailTarget,omitempty"`
	DetailLabel              string              `json:"detailLabel,omitempty"`
}

// ClusterDrawerFacts holds single-object facts for SveltosCluster drawers.
type ClusterDrawerFacts struct {
	Ready               *bool               `json:"ready,omitempty"`
	Disconnected        bool                `json:"disconnected"`
	ConnectionStatus    string              `json:"connectionStatus,omitempty"`
	FailureMessage      string              `json:"failureMessage,omitempty"`
	KubernetesVersion   string              `json:"kubernetesVersion,omitempty"`
	Paused              bool                `json:"paused"`
	PullMode            bool                `json:"pullMode"`
	HasWorkloadIdentity bool                `json:"hasWorkloadIdentity,omitempty"`
	AgentLastReportTime string              `json:"agentLastReportTime,omitempty"`
	KubeconfigSecret    string              `json:"kubeconfigSecret,omitempty"`
	DetailTarget        *DrawerDetailTarget `json:"detailTarget,omitempty"`
	DetailLabel         string              `json:"detailLabel,omitempty"`
}

// ReportDrawerFacts carries server-derived single-object drawer facts for a ClusterReport.
type ReportDrawerFacts struct {
	OwnerProfile *ObjectRef          `json:"ownerProfile,omitempty"`
	Target       *ClusterRef         `json:"target,omitempty"`
	Plan         *Plan               `json:"plan,omitempty"`
	DetailTarget *DrawerDetailTarget `json:"detailTarget,omitempty"`
	DetailLabel  string              `json:"detailLabel,omitempty"`
}

// ConfigurationDrawerFacts carries server-derived single-object drawer facts for a ClusterConfiguration.
type ConfigurationDrawerFacts struct {
	Target         *ClusterRef         `json:"target,omitempty"`
	HasStatus      bool                `json:"hasStatus,omitempty"`
	Groups         []AppliedGroup      `json:"groups,omitempty"`
	GroupsTotal    int                 `json:"groupsTotal,omitempty"`
	ResourcesTotal int                 `json:"resourcesTotal,omitempty"`
	ChartsTotal    int                 `json:"chartsTotal,omitempty"`
	Truncated      bool                `json:"truncated,omitempty"`
	DetailTarget   *DrawerDetailTarget `json:"detailTarget,omitempty"`
	DetailLabel    string              `json:"detailLabel,omitempty"`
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

// ManagersInput feeds FindManagers for per-management-cluster reverse lookup.
type ManagersInput struct {
	Kind            string
	Group           string
	Namespace       string
	Name            string
	Helm            bool
	Targets         []TargetKey
	AnnotatedTarget *TargetKey
	OwnerKind       string
	OwnerName       string
	Summaries       []*unstructured.Unstructured
	ClusterProfiles []*unstructured.Unstructured
	Profiles        []*unstructured.Unstructured
}

// ManagerMatch is one UID-verified profile managing a spoke Helm release or object.
type ManagerMatch struct {
	Profile        ObjectRef       `json:"profile"`
	ClusterSummary ObjectRef       `json:"clusterSummary"`
	RegisteredAs   ClusterRef      `json:"registeredAs"`
	Evidence       ManagerEvidence `json:"evidence"`
	Message        string          `json:"message,omitempty"`
}

// ManagersResponse is the wire response for GET /api/sveltos/managers.
type ManagersResponse struct {
	Context  string                           `json:"context"`
	Managers []ManagerMatch                   `json:"managers"`
	Coverage map[string]*resourceapi.Coverage `json:"coverage"`
}

// ModeNote returns the user-facing sync mode note for DryRun and OneTime modes,
// or an empty string for other sync modes.
func ModeNote(syncMode string) string {
	switch syncMode {
	case "DryRun":
		return dryRunLabel
	case "OneTime":
		return "OneTime: later spec changes are not applied"
	default:
		return ""
	}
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

// IsPaused reports whether a ClusterProfile, Profile, or ClusterSummary is paused.
// Profiles pause via profile.projectsveltos.io/paused or status.reconciliationSuspended;
// ClusterSummaries pause via cluster.x-k8s.io/paused or status.reconciliationSuspended
// (addon-controller ignores profile.projectsveltos.io/paused on ClusterSummary).
func IsPaused(obj *unstructured.Unstructured) bool {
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

// SummaryTarget extracts the target ClusterRef from a ClusterSummary's spec.
// Returns ok=false when clusterName, clusterNamespace, or clusterType is missing or unknown.
func SummaryTarget(summary *unstructured.Unstructured) (ClusterRef, bool) {
	if summary == nil {
		return ClusterRef{}, false
	}
	name := nestedString(summary.Object, "spec", "clusterName")
	namespace := nestedString(summary.Object, "spec", "clusterNamespace")
	clusterType := nestedString(summary.Object, "spec", "clusterType")
	if name == "" || namespace == "" {
		return ClusterRef{}, false
	}
	switch clusterType {
	case "Sveltos":
		return ClusterRef{
			Group:     ClusterGroup,
			Kind:      "SveltosCluster",
			Namespace: namespace,
			Name:      name,
		}, true
	case "Capi":
		return ClusterRef{
			Group:     CAPIGroup,
			Kind:      "Cluster",
			Namespace: namespace,
			Name:      name,
		}, true
	default:
		return ClusterRef{}, false
	}
}

// ProfilePauseState classifies a ClusterProfile or Profile pause state from
// metadata annotations and status.reconciliationSuspended.
func ProfilePauseState(profile *unstructured.Unstructured) (PauseState, string) {
	return profilePauseState(profile)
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

func isValidClusterTarget(ref ClusterRef) bool {
	if ref.Namespace == "" || ref.Name == "" {
		return false
	}
	return (ref.Group == ClusterGroup && ref.Kind == "SveltosCluster") ||
		(ref.Group == CAPIGroup && ref.Kind == "Cluster")
}
