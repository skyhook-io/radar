package imagesource

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Origin identifies where a repository or revision fact came from, most trusted first.
type Origin string

const (
	OriginProvenance  Origin = "provenance"
	OriginOCILabel    Origin = "oci-label"
	OriginLabelSchema Origin = "label-schema"
	OriginPodEnv      Origin = "pod-env"
	OriginImageEnv    Origin = "image-env"
	OriginImageTag    Origin = "image-tag"
)

const (
	FieldRepository = "repository"
	FieldRevision   = "revision"
)

const (
	SuspectMayBeInherited = "may_be_inherited"
	SuspectDirtyCheckout  = "dirty_checkout"
	SuspectUnpaired       = "unpaired"
)

// Reasons a fact is SuspectMayBeInherited, most specific first: when several
// hold, the fact carries the first.
const (
	InheritedProvenanceDiffers   = "provenance_differs"
	InheritedNamesBaseImage      = "names_base_image"
	InheritedLabelOlderThanImage = "label_older_than_image"
)

const (
	maxValueBytes   = 512
	maxAlternatives = 4

	labelOCISource   = "org.opencontainers.image.source"
	labelOCIRevision = "org.opencontainers.image.revision"
	labelOCICreated  = "org.opencontainers.image.created"
	labelOCIBaseName = "org.opencontainers.image.base.name"

	labelSchemaVCSURL = "org.label-schema.vcs-url"
	labelSchemaVCSRef = "org.label-schema.vcs-ref"

	envDDGitRepoURL   = "DD_GIT_REPOSITORY_URL"
	envDDGitCommitSHA = "DD_GIT_COMMIT_SHA"
)

// Fact is a single observed repository or revision value together with its origin.
type Fact struct {
	Value   string `json:"value"`
	Origin  Origin `json:"from"`
	Suspect string `json:"suspect,omitempty"`
	// SuspectBecause is set only with SuspectMayBeInherited.
	SuspectBecause string `json:"suspectBecause,omitempty"`
}

// Alternative is a lower-precedence value that disagreed with the selected Fact
// for Field ("repository" or "revision").
type Alternative struct {
	Field string `json:"field"`
	Fact
}

// Evidence is the resolved source repository and commit evidence for one container image.
type Evidence struct {
	Repository        *Fact         `json:"repository,omitempty"`
	Revision          *Fact         `json:"revision,omitempty"`
	RevisionCandidate *Fact         `json:"revisionCandidate,omitempty"`
	Alternatives      []Alternative `json:"alternatives,omitempty"`
}

// Provenance holds the VCS source and revision extracted from a BuildKit SLSA attestation.
// When both BuildKit's resolved configSource and the client-supplied vcs extension are
// present and disagree, configSource populates Source/Revision and vcs is retained in
// HintSource/HintRevision so Resolve records it as an alternative.
type Provenance struct {
	Source       string
	Revision     string
	Dirty        bool
	HintSource   string
	HintRevision string
	HintDirty    bool
}

// Inputs gathers all metadata Radar observed for a single running container image.
type Inputs struct {
	Labels        map[string]string
	ImageEnv      []string
	PodEnv        map[string]string
	Tag           string
	ImageRef      string
	ConfigCreated time.Time
	Provenance    *Provenance
}

type originCandidate struct {
	origin Origin
	repo   string
	rev    string
	dirty  bool
}

// Resolve combines provenance, labels, environment variables, and image tag into Evidence.
// Precedence is provenance > oci-label > label-schema > pod-env > image-env; image-tag is
// only emitted as RevisionCandidate when no revision was resolved.
func Resolve(in Inputs) Evidence {
	var provRepo, provRev string
	var provDirty bool
	var hintRepo, hintRev string
	var hintDirty bool
	if in.Provenance != nil {
		if norm, ok := NormalizeRepositoryURL(in.Provenance.Source); ok {
			provRepo = norm
		}
		if sha, dirty, ok := parseProvenanceRevision(in.Provenance.Revision); ok {
			provRev = sha
			provDirty = dirty || in.Provenance.Dirty
		}
		if norm, ok := NormalizeRepositoryURL(in.Provenance.HintSource); ok {
			hintRepo = norm
		}
		if sha, dirty, ok := parseProvenanceRevision(in.Provenance.HintRevision); ok {
			hintRev = sha
			hintDirty = dirty || in.Provenance.HintDirty
		}
	}

	var ociRepo, ociRev string
	if in.Labels != nil {
		if norm, ok := NormalizeRepositoryURL(in.Labels[labelOCISource]); ok {
			ociRepo = norm
		}
		if sha, ok := parseCommitRevision(in.Labels[labelOCIRevision]); ok {
			ociRev = sha
		}
	}

	var schemaRepo, schemaRev string
	if in.Labels != nil {
		if norm, ok := NormalizeRepositoryURL(in.Labels[labelSchemaVCSURL]); ok {
			schemaRepo = norm
		}
		if sha, ok := parseCommitRevision(in.Labels[labelSchemaVCSRef]); ok {
			schemaRev = sha
		}
	}

	imgEnvRepo, imgEnvRev := parseImageEnv(in.ImageEnv)
	podEnvRepo, podEnvRev := parseEnvMap(in.PodEnv)

	createdStale := isCreatedLabelStale(in.Labels, in.ConfigCreated)
	baseName := ""
	if in.Labels != nil {
		baseName = in.Labels[labelOCIBaseName]
	}

	candidates := make([]originCandidate, 0, 5)
	candidates = append(candidates,
		originCandidate{origin: OriginProvenance, repo: provRepo, rev: provRev, dirty: provDirty},
		originCandidate{origin: OriginOCILabel, repo: ociRepo, rev: ociRev},
		originCandidate{origin: OriginLabelSchema, repo: schemaRepo, rev: schemaRev},
		originCandidate{origin: OriginPodEnv, repo: podEnvRepo, rev: podEnvRev},
		originCandidate{origin: OriginImageEnv, repo: imgEnvRepo, rev: imgEnvRev},
	)

	var ev Evidence
	for i, c := range candidates {
		canInherit := isInheritableOrigin(c.origin)
		baseMatch := canInherit && c.repo != "" && repoMatchesBaseImage(c.repo, baseName)

		if c.repo != "" {
			suspect, because := "", ""
			if canInherit {
				repoStale := createdStale && !repoOwnerMatchesImageRef(c.repo, in.ImageRef)
				because = inheritedReason(provRepo != "" && !reposEqual(c.repo, provRepo), baseMatch, repoStale)
				if because != "" {
					suspect = SuspectMayBeInherited
				}
			}
			f := Fact{Value: c.repo, Origin: c.origin, Suspect: suspect, SuspectBecause: because}
			ev.applyFact(FieldRepository, f, reposEqual)
		}

		if c.rev != "" {
			suspect, because := "", ""
			if c.origin == OriginProvenance && c.dirty {
				suspect = SuspectDirtyCheckout
			} else if canInherit {
				because = inheritedReason(provRev != "" && !revisionsAgree(c.rev, provRev), baseMatch, createdStale)
				if because != "" {
					suspect = SuspectMayBeInherited
				}
			}
			f := Fact{Value: c.rev, Origin: c.origin, Suspect: suspect, SuspectBecause: because}
			ev.applyFact(FieldRevision, f, revisionsAgree)
		}

		// Record client-supplied provenance hints right after primary provenance
		// as alternatives only (never promoted to winning Repository/Revision).
		if i == 0 {
			if hintRepo != "" && (ev.Repository == nil || !reposEqual(ev.Repository.Value, hintRepo)) {
				ev.appendAlternative(FieldRepository, Fact{Value: hintRepo, Origin: OriginProvenance}, reposEqual)
			}
			if hintRev != "" && (ev.Revision == nil || !revisionsAgree(ev.Revision.Value, hintRev)) {
				suspect := ""
				if hintDirty {
					suspect = SuspectDirtyCheckout
				}
				ev.appendAlternative(FieldRevision, Fact{Value: hintRev, Origin: OriginProvenance, Suspect: suspect}, revisionsAgree)
			}
		}
	}

	// When repository and revision come from different origins: if exactly one
	// origin is inheritable, mark that inheritable fact unpaired; if both are
	// inheritable, mark the lower-precedence fact unpaired.
	if ev.Repository != nil && ev.Revision != nil && ev.Repository.Origin != ev.Revision.Origin {
		repoInh := isInheritableOrigin(ev.Repository.Origin)
		revInh := isInheritableOrigin(ev.Revision.Origin)
		var target *Fact
		switch {
		case repoInh && !revInh:
			target = ev.Repository
		case !repoInh && revInh:
			target = ev.Revision
		case repoInh && revInh:
			target = ev.Revision
			if originRank(ev.Repository.Origin) > originRank(ev.Revision.Origin) {
				target = ev.Repository
			}
		}
		if target != nil && target.Suspect == "" {
			target.Suspect = SuspectUnpaired
		}
	}

	if ev.Revision == nil {
		if sha, ok := parseTagCandidate(in.Tag); ok {
			ev.RevisionCandidate = &Fact{
				Value:  sha,
				Origin: OriginImageTag,
			}
		}
	}

	return ev
}

func inheritedReason(provenanceDiffers, namesBaseImage, labelOlderThanImage bool) string {
	switch {
	case provenanceDiffers:
		return InheritedProvenanceDiffers
	case namesBaseImage:
		return InheritedNamesBaseImage
	case labelOlderThanImage:
		return InheritedLabelOlderThanImage
	}
	return ""
}

func isInheritableOrigin(o Origin) bool {
	return o == OriginOCILabel || o == OriginLabelSchema || o == OriginImageEnv
}

func originRank(o Origin) int {
	switch o {
	case OriginProvenance:
		return 1
	case OriginOCILabel:
		return 2
	case OriginLabelSchema:
		return 3
	case OriginPodEnv:
		return 4
	case OriginImageEnv:
		return 5
	default:
		return 6
	}
}

func (ev *Evidence) applyFact(field string, f Fact, same func(a, b string) bool) {
	slot := &ev.Repository
	if field == FieldRevision {
		slot = &ev.Revision
	}
	if *slot == nil {
		*slot = &f
		return
	}
	// A non-suspect pod-env fact (operator-set on the Pod spec, never inherited
	// across FROM) outranks an inheritable fact flagged may_be_inherited; keep
	// the displaced suspect fact in alternatives so the disagreement stays visible.
	if f.Origin == OriginPodEnv && f.Suspect == "" && (*slot).Suspect == SuspectMayBeInherited {
		prev := **slot
		*slot = &f
		// Drop any existing alternative for this field that agrees with the new winner.
		filtered := ev.Alternatives[:0]
		for _, alt := range ev.Alternatives {
			if alt.Field == field && same(alt.Value, f.Value) {
				continue
			}
			filtered = append(filtered, alt)
		}
		ev.Alternatives = filtered
		if !same(f.Value, prev.Value) {
			ev.appendAlternative(field, prev, same)
		}
		return
	}
	if !same((*slot).Value, f.Value) {
		ev.appendAlternative(field, f, same)
	}
}

func (ev *Evidence) appendAlternative(field string, f Fact, same func(a, b string) bool) {
	if len(ev.Alternatives) >= maxAlternatives {
		return
	}
	for _, alt := range ev.Alternatives {
		if alt.Field == field && same(alt.Value, f.Value) {
			return
		}
	}
	ev.Alternatives = append(ev.Alternatives, Alternative{Field: field, Fact: f})
}

// LooksLikeCommit reports whether s is a 7-to-40 character hexadecimal commit SHA.
func LooksLikeCommit(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	return isHex(s)
}

func isHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

func isSafeValue(s string) bool {
	if s == "" || len(s) > maxValueBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// NormalizeRevision validates and lowercases a commit SHA (7-to-40 or 64 hex chars).
func NormalizeRevision(raw string) (string, bool) {
	return parseCommitRevision(raw)
}

func parseCommitRevision(raw string) (string, bool) {
	if !isSafeValue(raw) {
		return "", false
	}
	if LooksLikeCommit(raw) || (len(raw) == 64 && isHex(raw)) {
		return strings.ToLower(raw), true
	}
	return "", false
}

func parseProvenanceRevision(raw string) (sha string, dirty bool, ok bool) {
	if !isSafeValue(raw) {
		return "", false, false
	}
	lower := strings.ToLower(raw)
	if trimmed, found := strings.CutSuffix(lower, "-dirty"); found {
		dirty = true
		lower = trimmed
	}
	if (len(lower) == 40 || len(lower) == 64) && isHex(lower) {
		return lower, dirty, true
	}
	return "", false, false
}

func parseTagCandidate(tag string) (string, bool) {
	if !isSafeValue(tag) {
		return "", false
	}
	lower := strings.ToLower(tag)
	candidate := strings.TrimPrefix(lower, "sha-")
	if !LooksLikeCommit(candidate) || !hasHexLetter(candidate) {
		return "", false
	}
	return candidate, true
}

func hasHexLetter(s string) bool {
	for i := 0; i < len(s); i++ {
		if (s[i] >= 'a' && s[i] <= 'f') || (s[i] >= 'A' && s[i] <= 'F') {
			return true
		}
	}
	return false
}

func parseImageEnv(entries []string) (repo, rev string) {
	// Later entries override earlier ones, matching container runtime ENV precedence.
	var rawRepo, rawRev string
	for _, entry := range entries {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch k {
		case envDDGitRepoURL:
			rawRepo = v
		case envDDGitCommitSHA:
			rawRev = v
		}
	}
	if norm, ok := NormalizeRepositoryURL(rawRepo); ok {
		repo = norm
	}
	if sha, ok := parseCommitRevision(rawRev); ok {
		rev = sha
	}
	return repo, rev
}

func parseEnvMap(env map[string]string) (repo, rev string) {
	if env == nil {
		return "", ""
	}
	if norm, ok := NormalizeRepositoryURL(env[envDDGitRepoURL]); ok {
		repo = norm
	}
	if sha, ok := parseCommitRevision(env[envDDGitCommitSHA]); ok {
		rev = sha
	}
	return repo, rev
}

func isCreatedLabelStale(labels map[string]string, configCreated time.Time) bool {
	if labels == nil || configCreated.IsZero() {
		return false
	}
	raw := labels[labelOCICreated]
	if !isSafeValue(raw) {
		return false
	}
	created, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return false
	}
	return configCreated.Sub(created) > 24*time.Hour
}

func reposEqual(a, b string) bool {
	return strings.EqualFold(a, b)
}

func revisionsAgree(a, b string) bool {
	if a == b {
		return true
	}
	// Short SHAs in labels commonly abbreviate a full 40-char provenance SHA.
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

// ParseImageIDDigest extracts the repository and sha256 digest from a
// kubelet-reported container status imageID (e.g.
// "docker-pullable://ghcr.io/acme/api@sha256:..."). Bare local "sha256:..."
// IDs without a repository prefix return ok=false.
func ParseImageIDDigest(imageID string) (repo, digest string, ok bool) {
	id := strings.TrimPrefix(imageID, "docker-pullable://")
	repo, digest, ok = strings.Cut(id, "@")
	if !ok || repo == "" || !strings.HasPrefix(digest, "sha256:") {
		return "", "", false
	}
	hex := strings.TrimPrefix(digest, "sha256:")
	if len(hex) != 64 {
		return "", "", false
	}
	for i := 0; i < len(hex); i++ {
		c := hex[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", "", false
		}
	}
	return repo, digest, true
}
