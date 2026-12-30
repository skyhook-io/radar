package poll

import (
	"bytes"
	"os"
	"testing"
)

func TestRoundMatchesWebCopy(t *testing.T) {
	web, err := os.ReadFile("../../web/src/components/poll/round.json")
	if err != nil {
		t.Fatalf("read web round: %v", err)
	}
	if !bytes.Equal(web, roundJSON) {
		t.Fatal("internal/poll/round.json differs from web/src/components/poll/round.json; copy the web file over")
	}
}

func TestCurrentRoundHasAnEndDate(t *testing.T) {
	if Current.EndsAt.IsZero() {
		t.Fatal("the current round has no end date")
	}
}

func TestConditionsReferToEarlierAnswers(t *testing.T) {
	seen := map[string]Question{}
	check := func(owner string, c *Condition) {
		if c == nil {
			return
		}
		q, ok := seen[c.Question]
		if !ok {
			t.Errorf("%s depends on %q, which isn't asked before it", owner, c.Question)
			return
		}
		for _, id := range c.AnyOf {
			if !q.hasOption(id) {
				t.Errorf("%s depends on %s=%q, which isn't an option", owner, c.Question, id)
			}
		}
	}
	for _, q := range Current.Questions {
		check(q.ID, q.ShowIf)
		for _, o := range q.Options {
			check(q.ID+"."+o.ID, o.HideIf)
		}
		seen[q.ID] = q
	}
}

func TestHasScreen(t *testing.T) {
	for id, want := range map[string]bool{"q1": true, "about_you": true, "better": true, ReachedCall: true, "role": false, "": false, "nope": false} {
		if got := Current.HasScreen(id); got != want {
			t.Errorf("HasScreen(%q) = %v, want %v", id, got, want)
		}
	}
}

func TestParseRoundRejectsIncomplete(t *testing.T) {
	for _, data := range []string{`{}`, `{"id":"x","questions":[]}`, `{"id":"x","questions":[{"id":"q","kind":"text"}]}`, `not json`} {
		if _, err := parseRound([]byte(data)); err == nil {
			t.Errorf("parseRound(%s) succeeded, want error", data)
		}
	}
}
