// Package poll holds the in-product "help us improve Radar OSS" poll: the
// round being asked, who is eligible to see it, and how answers are validated
// before they leave the machine.
package poll

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"time"
)

// The same file the web UI renders from. round_test.go fails if the two copies
// drift, so the server never accepts ids the UI doesn't offer, or rejects ones
// it does.
//
//go:embed round.json
var roundJSON []byte

type Option struct {
	ID string `json:"id"`
}

// Condition shows a question only when an earlier one was answered with one
// of AnyOf.
type Condition struct {
	Question string   `json:"question"`
	AnyOf    []string `json:"anyOf"`
}

type Question struct {
	ID         string     `json:"id"`
	Kind       string     `json:"kind"`
	TextOption string     `json:"textOption,omitempty"`
	Exclusive  string     `json:"exclusive,omitempty"`
	ShowIf     *Condition `json:"showIf,omitempty"`
	Options    []Option   `json:"options"`
}

// Round is one set of questions. The id groups the answers. It stops being
// offered at EndsAt, which is compiled in so an old binary never keeps
// inviting people; the receiving end can also close it early by answering 410.
type Round struct {
	ID        string     `json:"id"`
	EndsAt    time.Time  `json:"endsAt"`
	Questions []Question `json:"questions"`
}

// Current is the round compiled into this binary.
var Current = mustParseRound(roundJSON)

func mustParseRound(data []byte) Round {
	r, err := parseRound(data)
	if err != nil {
		panic(err)
	}
	return r
}

func parseRound(data []byte) (Round, error) {
	var r Round
	if err := json.Unmarshal(data, &r); err != nil {
		return Round{}, fmt.Errorf("parse poll round: %w", err)
	}
	if r.ID == "" || len(r.Questions) == 0 || r.EndsAt.IsZero() {
		return Round{}, fmt.Errorf("poll round %q is incomplete", r.ID)
	}
	return r, nil
}

func (r Round) question(id string) (Question, bool) {
	for _, q := range r.Questions {
		if q.ID == id {
			return q, true
		}
	}
	return Question{}, false
}

func (q Question) hasOption(id string) bool {
	for _, o := range q.Options {
		if o.ID == id {
			return true
		}
	}
	return false
}
