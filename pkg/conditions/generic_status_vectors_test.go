package conditions

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
)

// The same file drives the UI's generic-status.test.ts, so the vocabularies
// can't drift between Go and TypeScript.
func TestGenericStatusVocabularyMatchesSharedVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/generic_status.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		FailingWhenFalse  []string
		FailingWhenTrue   []string
		InProgressReasons []string
		CompletedReasons  []string
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fixture.FailingWhenFalse, DefaultFalseConditionTypes) {
		t.Errorf("failingWhenFalse = %v, Go has %v", fixture.FailingWhenFalse, DefaultFalseConditionTypes)
	}
	if !slices.Equal(fixture.FailingWhenTrue, DefaultTrueConditionTypes) {
		t.Errorf("failingWhenTrue = %v, Go has %v", fixture.FailingWhenTrue, DefaultTrueConditionTypes)
	}
	if len(fixture.CompletedReasons) != len(completedReasons) || slices.ContainsFunc(fixture.CompletedReasons, func(r string) bool { return !completedReasons[r] }) {
		t.Errorf("completedReasons = %v, Go has %v", fixture.CompletedReasons, completedReasons)
	}
	var inProgress []string
	for reason := range transientConditionReasons {
		if IsInProgressForIssues(reason) {
			inProgress = append(inProgress, reason)
		}
	}
	slices.Sort(inProgress)
	slices.Sort(fixture.InProgressReasons)
	if !slices.Equal(fixture.InProgressReasons, inProgress) {
		t.Errorf("inProgressReasons = %v, Go has %v", fixture.InProgressReasons, inProgress)
	}
}
