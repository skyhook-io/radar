package investigation

import (
	"os"
	"strings"
	"testing"
)

// The goldens are the exact text MCP clients receive as server instructions.
// A change to the guidance must update them deliberately.
func TestGeneralGuidanceMatchesGoldens(t *testing.T) {
	cases := []struct {
		name   string
		writes bool
		got    string
		golden string
	}{
		{"full", true, GeneralGuidanceFull, "testdata/general_guidance_full.golden"},
		{"exec", true, GeneralGuidanceExec, "testdata/general_guidance_exec.golden"},
		{"read-only", false, GeneralGuidanceReadOnly, "testdata/general_guidance_readonly.golden"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, err := os.ReadFile(tc.golden)
			if err != nil {
				t.Fatal(err)
			}
			if tc.got != string(want) {
				t.Fatalf("%s guidance changed:\n got %q\nwant %q", tc.name, tc.got, want)
			}
			if tc.name != "exec" && GeneralGuidance(tc.writes) != tc.got {
				t.Fatalf("GeneralGuidance(%v) does not return the %s constant", tc.writes, tc.name)
			}
		})
	}
}

func TestOmitChecksDropsCheckToolMentions(t *testing.T) {
	if got := GeneralGuidanceFor(true, false, false); got != GeneralGuidanceFull {
		t.Fatal("GeneralGuidanceFor(true, false, false) diverged from GeneralGuidanceFull")
	}
	if got := GeneralGuidanceFor(true, true, false); got != GeneralGuidanceExec {
		t.Fatal("GeneralGuidanceFor(true, true, false) diverged from GeneralGuidanceExec")
	}
	if got := GeneralGuidanceFor(false, false, false); got != GeneralGuidanceReadOnly {
		t.Fatal("GeneralGuidanceFor(false, false, false) diverged from GeneralGuidanceReadOnly")
	}

	omitted := GeneralGuidanceFor(true, true, true)
	if strings.Contains(omitted, "get_cluster_audit") {
		t.Errorf("GeneralGuidanceFor(..., omitChecks=true) still mentions get_cluster_audit")
	}
	if !strings.Contains(omitted, "issues") {
		t.Errorf("GeneralGuidanceFor(..., omitChecks=true) lost issues guidance")
	}

	opts := Options{OmitChecks: true}
	prompts := []string{
		TaskPrompt(Target{Kind: "Deployment", Namespace: "app", Name: "web"}, nil, opts),
		FollowUpPrompt("what happened?", opts),
		VerificationPrompt("verify fix", opts),
		QuestionTaskPrompt(Question{Text: "why is checkout slow?"}, opts),
		TargetQuestionPrompt(Target{Kind: "Deployment", Namespace: "app", Name: "web"}, nil, Question{Text: "check"}, opts),
	}
	for i, p := range prompts {
		for _, tool := range []string{"get_cluster_audit", "get_cluster_upgrade_readiness"} {
			if strings.Contains(p, tool) {
				t.Errorf("prompt[%d] with OmitChecks=true mentions %q", i, tool)
			}
		}
	}
}
