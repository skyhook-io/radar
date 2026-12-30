package poll

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxTextRunes caps every free-text answer.
const MaxTextRunes = 2000

// Answer is one question's response: chosen option ids, free text, or both
// where the question allows it.
type Answer struct {
	Choices []string `json:"choices,omitempty"`
	Text    string   `json:"text,omitempty"`
}

// Normalize validates answers against the round and returns only what this
// person could actually have been asked. Questions and options hidden by an
// earlier answer are dropped rather than rejected, because going Back and
// changing that answer legitimately strands them. Anything the UI could never
// produce is an error.
func (r Round) Normalize(answers map[string]Answer) (map[string]Answer, error) {
	for id := range answers {
		if _, ok := r.question(id); !ok {
			return nil, fmt.Errorf("unknown question %q", id)
		}
	}

	out := make(map[string]Answer, len(answers))
	for _, q := range r.Questions {
		if q.ShowIf != nil && !conditionMet(q.ShowIf, out) {
			continue
		}
		a, ok := answers[q.ID]
		if !ok {
			continue
		}
		clean, err := q.normalize(a, out)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", q.ID, err)
		}
		if len(clean.Choices) > 0 || clean.Text != "" {
			out[q.ID] = clean
		}
	}
	return out, nil
}

func conditionMet(c *Condition, answered map[string]Answer) bool {
	a, ok := answered[c.Question]
	if !ok {
		return false
	}
	for _, chosen := range a.Choices {
		for _, want := range c.AnyOf {
			if chosen == want {
				return true
			}
		}
	}
	return false
}

func (q Question) normalize(a Answer, answered map[string]Answer) (Answer, error) {
	text := strings.TrimSpace(a.Text)
	if utf8.RuneCountInString(text) > MaxTextRunes {
		return Answer{}, fmt.Errorf("text is longer than %d characters", MaxTextRunes)
	}

	if q.Kind == "text" {
		if len(a.Choices) > 0 {
			return Answer{}, fmt.Errorf("takes text only")
		}
		return Answer{Text: text}, nil
	}

	hidden := map[string]bool{}
	for _, o := range q.Options {
		hidden[o.ID] = o.HideIf != nil && conditionMet(o.HideIf, answered)
	}

	seen := map[string]bool{}
	var choices []string
	for _, c := range a.Choices {
		if !q.hasOption(c) {
			return Answer{}, fmt.Errorf("unknown option %q", c)
		}
		if !seen[c] && !hidden[c] {
			seen[c] = true
			choices = append(choices, c)
		}
	}

	switch q.Kind {
	case "single":
		if len(choices) > 1 {
			return Answer{}, fmt.Errorf("takes one option")
		}
	case "multi":
		if q.Exclusive != "" && seen[q.Exclusive] && len(choices) > 1 {
			return Answer{}, fmt.Errorf("%q can't be combined with other options", q.Exclusive)
		}
	default:
		return Answer{}, fmt.Errorf("unsupported question kind %q", q.Kind)
	}

	if q.TextOption == "" || !seen[q.TextOption] {
		text = ""
	}
	return Answer{Choices: choices, Text: text}, nil
}
