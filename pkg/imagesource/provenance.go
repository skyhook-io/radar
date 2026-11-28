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

type slsaV02Predicate struct {
	Metadata struct {
		BuildKit struct {
			VCS *vcsMetadata `json:"vcs"`
		} `json:"https://mobyproject.org/buildkit@v1#metadata"`
	} `json:"metadata"`
}

type slsaV1Predicate struct {
	RunDetails struct {
		Metadata struct {
			BuildKitMetadata struct {
				VCS *vcsMetadata `json:"vcs"`
			} `json:"buildkit_metadata"`
		} `json:"metadata"`
	} `json:"runDetails"`
}

// ParseProvenanceStatement extracts BuildKit VCS metadata from a raw JSON in-toto
// SLSA v0.2 or v1 provenance statement. If subjectDigest is non-empty, at least one
// subject must have a matching sha256 digest.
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
	switch stmt.PredicateType {
	case slsaProvenanceV02:
		var pred slsaV02Predicate
		if len(stmt.Predicate) > 0 {
			if err := json.Unmarshal(stmt.Predicate, &pred); err != nil {
				return nil, fmt.Errorf("decode slsa v0.2 predicate: %w", err)
			}
			vcs = pred.Metadata.BuildKit.VCS
		}
	case slsaProvenanceV1:
		var pred slsaV1Predicate
		if len(stmt.Predicate) > 0 {
			if err := json.Unmarshal(stmt.Predicate, &pred); err != nil {
				return nil, fmt.Errorf("decode slsa v1 predicate: %w", err)
			}
			vcs = pred.RunDetails.Metadata.BuildKitMetadata.VCS
		}
	}

	if vcs == nil {
		return nil, nil
	}

	var prov Provenance
	if norm, ok := NormalizeRepositoryURL(vcs.Source); ok {
		prov.Source = norm
	}
	if sha, dirty, ok := parseProvenanceRevision(vcs.Revision); ok {
		prov.Revision = sha
		prov.Dirty = dirty
	}
	if prov.Source == "" && prov.Revision == "" {
		return nil, nil
	}
	return &prov, nil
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
