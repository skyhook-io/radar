package imagesource

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// MaxProvenanceBytes is the maximum raw in-toto statement size ParseProvenanceStatement accepts.
const MaxProvenanceBytes = 1 << 20

const (
	inTotoStatementV01 = "https://in-toto.io/Statement/v0.1"
	inTotoStatementV1  = "https://in-toto.io/Statement/v1"

	slsaProvenanceV02 = "https://slsa.dev/provenance/v0.2"
	slsaProvenanceV1  = "https://slsa.dev/provenance/v1"
)

var (
	ErrStatementTooLarge        = errors.New("provenance statement exceeds maximum size")
	ErrUnsupportedStatementType = errors.New("unsupported in-toto statement type")
	ErrUnsupportedPredicateType = errors.New("unsupported provenance predicate type")
	ErrSubjectDigestMismatch    = errors.New("provenance subject digest does not match")
)

// Narrow decoding structs ensure unrelated fields (emails, commit messages,
// build args, GitHub event payloads) are never unmarshaled or retained.
type inTotoStatement struct {
	Type          string          `json:"_type"`
	PredicateType string          `json:"predicateType"`
	Subject       []inTotoSubject `json:"subject"`
	Predicate     json.RawMessage `json:"predicate"`
}

type inTotoSubject struct {
	Digest struct {
		SHA256 string `json:"sha256"`
	} `json:"digest"`
}

type vcsMetadata struct {
	Source   string `json:"source"`
	Revision string `json:"revision"`
}

type configSourceMetadata struct {
	URI    string `json:"uri"`
	Digest struct {
		SHA1      string `json:"sha1"`
		GitCommit string `json:"gitCommit"`
	} `json:"digest"`
}

type slsaV02Predicate struct {
	Invocation struct {
		ConfigSource *configSourceMetadata `json:"configSource"`
	} `json:"invocation"`
	Metadata struct {
		BuildKit struct {
			VCS *vcsMetadata `json:"vcs"`
		} `json:"https://mobyproject.org/buildkit@v1#metadata"`
	} `json:"metadata"`
}

type slsaV1Predicate struct {
	BuildDefinition struct {
		ExternalParameters struct {
			ConfigSource *configSourceMetadata `json:"configSource"`
		} `json:"externalParameters"`
	} `json:"buildDefinition"`
	RunDetails struct {
		Metadata struct {
			BuildKitMetadata struct {
				VCS *vcsMetadata `json:"vcs"`
			} `json:"buildkit_metadata"`
		} `json:"metadata"`
	} `json:"runDetails"`
}

// ParseProvenanceStatement extracts BuildKit VCS metadata from a raw JSON in-toto
// SLSA v0.2 or v1 provenance statement. It reads both BuildKit's resolved remote
// Git configSource and the optional client-supplied vcs extension, preferring
// configSource when both are present and keeping a differing vcs hint for
// Alternatives. If subjectDigest is non-empty, at least one subject must have a
// matching sha256 digest.
func ParseProvenanceStatement(statement []byte, subjectDigest string) (*Provenance, error) {
	if len(statement) > MaxProvenanceBytes {
		return nil, ErrStatementTooLarge
	}

	var stmt inTotoStatement
	if err := json.Unmarshal(statement, &stmt); err != nil {
		return nil, fmt.Errorf("decode in-toto statement: %w", err)
	}

	switch stmt.Type {
	case inTotoStatementV01, inTotoStatementV1:
	default:
		return nil, ErrUnsupportedStatementType
	}

	switch stmt.PredicateType {
	case slsaProvenanceV02, slsaProvenanceV1:
	default:
		return nil, ErrUnsupportedPredicateType
	}

	if subjectDigest != "" {
		if !matchesSubjectSHA256(stmt.Subject, subjectDigest) {
			return nil, ErrSubjectDigestMismatch
		}
	}

	var vcs *vcsMetadata
	var cfgSrc *configSourceMetadata
	switch stmt.PredicateType {
	case slsaProvenanceV02:
		var pred slsaV02Predicate
		if len(stmt.Predicate) > 0 {
			if err := json.Unmarshal(stmt.Predicate, &pred); err != nil {
				return nil, fmt.Errorf("decode slsa v0.2 predicate: %w", err)
			}
			cfgSrc = pred.Invocation.ConfigSource
			vcs = pred.Metadata.BuildKit.VCS
		}
	case slsaProvenanceV1:
		var pred slsaV1Predicate
		if len(stmt.Predicate) > 0 {
			if err := json.Unmarshal(stmt.Predicate, &pred); err != nil {
				return nil, fmt.Errorf("decode slsa v1 predicate: %w", err)
			}
			cfgSrc = pred.BuildDefinition.ExternalParameters.ConfigSource
			vcs = pred.RunDetails.Metadata.BuildKitMetadata.VCS
		}
	}

	cfgRepo, cfgRev := parseConfigSource(cfgSrc)

	var vcsRepo, vcsRev string
	var vcsDirty bool
	if vcs != nil {
		if norm, ok := NormalizeRepositoryURL(vcs.Source); ok {
			vcsRepo = norm
		}
		if sha, dirty, ok := parseProvenanceRevision(vcs.Revision); ok {
			vcsRev = sha
			vcsDirty = dirty
		}
	}

	var prov Provenance
	switch {
	case cfgRepo != "":
		prov.Source = cfgRepo
		if vcsRepo != "" && !reposEqual(cfgRepo, vcsRepo) {
			prov.HintSource = vcsRepo
		}
	case vcsRepo != "":
		prov.Source = vcsRepo
	}

	switch {
	case cfgRev != "":
		prov.Revision = cfgRev
		if vcsRev != "" && !revisionsAgree(cfgRev, vcsRev) {
			prov.HintRevision = vcsRev
			prov.HintDirty = vcsDirty
		}
	case vcsRev != "":
		if cfgRepo == "" || vcsRepo == "" || reposEqual(cfgRepo, vcsRepo) {
			prov.Revision = vcsRev
			prov.Dirty = vcsDirty
		} else {
			prov.HintRevision = vcsRev
			prov.HintDirty = vcsDirty
		}
	}

	if prov.Source == "" && prov.Revision == "" {
		return nil, nil
	}
	return &prov, nil
}

func parseConfigSource(cs *configSourceMetadata) (repo, rev string) {
	if cs == nil {
		return "", ""
	}
	rawURI := strings.TrimSpace(cs.URI)
	if rawURI == "" {
		return "", ""
	}
	// BuildKit remote-Git URIs carry "#ref" or "#ref:subdir" fragments; strip
	// before normalization so SCP-style and hierarchical Git URIs both normalize.
	stripped, frag, hasFrag := strings.Cut(rawURI, "#")
	isGitPlusHTTPS := strings.HasPrefix(strings.ToLower(stripped), "git+https://")
	if isGitPlusHTTPS {
		stripped = stripped[4:]
	}
	if !isGitPlusHTTPS && !looksLikeGitConfigURI(stripped, frag, hasFrag) {
		return "", ""
	}
	norm, ok := NormalizeRepositoryURL(stripped)
	if !ok {
		return "", ""
	}
	repo = norm
	if sha, dirty, ok := parseProvenanceRevision(cs.Digest.SHA1); ok && !dirty && len(sha) == 40 {
		rev = sha
	} else if sha, dirty, ok := parseProvenanceRevision(cs.Digest.GitCommit); ok && !dirty {
		rev = sha
	}
	return repo, rev
}

func looksLikeGitConfigURI(stripped, frag string, hasFrag bool) bool {
	lower := strings.ToLower(stripped)
	if strings.HasPrefix(lower, "git://") || strings.HasPrefix(lower, "ssh://") {
		return true
	}
	if !strings.Contains(stripped, "://") {
		// SCP-style git@host:org/repo(.git)
		_, ok := scpToSSHURL(stripped)
		return ok
	}
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return false
	}
	beforeQuery, _, _ := strings.Cut(lower, "?")
	if strings.HasSuffix(strings.TrimRight(beforeQuery, "/"), ".git") {
		return true
	}
	if hasFrag {
		frag = strings.TrimSpace(frag)
		return frag != "" && !strings.ContainsAny(frag, " \t\\") && isSafeValue(frag)
	}
	return false
}

func matchesSubjectSHA256(subjects []inTotoSubject, want string) bool {
	lower := strings.ToLower(want)
	if trimmed, found := strings.CutPrefix(lower, "sha256:"); found {
		lower = trimmed
	}
	if lower == "" {
		return false
	}
	for _, s := range subjects {
		if s.Digest.SHA256 != "" && strings.EqualFold(s.Digest.SHA256, lower) {
			return true
		}
	}
	return false
}
