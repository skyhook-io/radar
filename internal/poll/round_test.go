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

func TestParseRoundRejectsIncomplete(t *testing.T) {
	for _, data := range []string{`{}`, `{"id":"x","questions":[]}`, `{"id":"x","questions":[{"id":"q","kind":"text"}]}`, `not json`} {
		if _, err := parseRound([]byte(data)); err == nil {
			t.Errorf("parseRound(%s) succeeded, want error", data)
		}
	}
}
