package ai

import "testing"

// stubCursorSafeguards pins what the installed cursor-agent is taken to offer,
// so a test does not depend on the CLI on this machine.
func stubCursorSafeguards(t *testing.T, available bool) {
	t.Helper()
	prev := cursorSafeguardsAvailable
	cursorSafeguardsAvailable = func() bool { return available }
	t.Cleanup(func() { cursorSafeguardsAvailable = prev })
}

// Cursor offers safeguards, and defaults to them, only on a CLI that can be
// limited to Radar's tools.
func TestCursorProfilesFollowTheInstalledCLI(t *testing.T) {
	stubCursorSafeguards(t, true)
	if got := ProfilesFor("cursor-agent"); len(got) != 2 || got[0] != ExecutionProfileSafeguarded || got[1] != ExecutionProfileFullLocal {
		t.Errorf("ProfilesFor = %v, want safeguarded then full-local", got)
	}
	if got := ConsentSurfaceFor("cursor-agent", DefaultProfileFor("cursor-agent")); got != "cursor-agent:safeguarded" {
		t.Errorf("default consent surface = %q", got)
	}
	stubCursorSafeguards(t, false)
	if SupportsProfile("cursor-agent", ExecutionProfileSafeguarded) {
		t.Error("a CLI with no permission rules must not offer safeguards")
	}
}

func TestExecutionProfiles(t *testing.T) {
	stubCursorSafeguards(t, false)
	cases := []struct {
		agent string
		want  []ExecutionProfile
	}{
		{"claude", []ExecutionProfile{ExecutionProfileSafeguarded, ExecutionProfileFullLocal}},
		{"codex", []ExecutionProfile{ExecutionProfileSafeguarded, ExecutionProfileFullLocal}},
		{"cursor-agent", []ExecutionProfile{ExecutionProfileFullLocal}},
		{"opencode", []ExecutionProfile{ExecutionProfileFullLocal}},
		{"gemini", nil},
	}
	for _, c := range cases {
		got := ProfilesFor(c.agent)
		if len(got) != len(c.want) {
			t.Errorf("ProfilesFor(%q) = %v, want %v", c.agent, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("ProfilesFor(%q) = %v, want %v", c.agent, got, c.want)
			}
		}
	}
	if !SupportsProfile("claude", ExecutionProfileFullLocal) {
		t.Error("Claude must advertise its intentional full-local implementation")
	}
}

func TestEverySupportedAgentDeclaresProfiles(t *testing.T) {
	for _, agent := range agentCLICandidates {
		if len(ProfilesFor(agent)) == 0 {
			t.Errorf("supported agent %q declares no execution profiles", agent)
		}
	}
}

func TestConsentSurfacesMatchTheExactAgentProfile(t *testing.T) {
	cases := []struct {
		agent   string
		profile ExecutionProfile
		want    string
	}{
		{"claude", ExecutionProfileSafeguarded, "claude:safeguarded"},
		{"claude", ExecutionProfileFullLocal, "claude:full-local"},
		{"codex", ExecutionProfileSafeguarded, "codex:safeguarded"},
		{"codex", ExecutionProfileFullLocal, "codex:full-local"},
		{"cursor-agent", ExecutionProfileFullLocal, "cursor-agent:full-local"},
		{"opencode", ExecutionProfileFullLocal, "opencode:full-local"},
	}
	for _, c := range cases {
		if got := ConsentSurfaceFor(c.agent, c.profile); got != c.want {
			t.Errorf("ConsentSurfaceFor(%q, %q) = %q, want %q", c.agent, c.profile, got, c.want)
		}
	}
}

func TestEffectiveAgentMatchesServerResolution(t *testing.T) {
	stubCursorSafeguards(t, false)
	agents := []AgentInfo{
		{Name: "claude", Supported: false},
		{Name: "cursor-agent", Supported: true},
		{Name: "codex", Supported: true},
	}
	cases := []struct{ pick, want string }{
		{"", "cursor-agent"},       // empty pick → first SUPPORTED, not first listed
		{"codex", "codex"},         // supported pick honored
		{"claude", "cursor-agent"}, // unsupported pick falls back like AgentName
		{"nope", "cursor-agent"},   // unknown pick falls back
	}
	for _, c := range cases {
		if got := EffectiveAgent(c.pick, agents); got != c.want {
			t.Errorf("EffectiveAgent(%q) = %q, want %q", c.pick, got, c.want)
		}
	}
	if got := EffectiveAgent("", nil); got != "" {
		t.Errorf("no supported agents should resolve to \"\", got %q", got)
	}
	effective := EffectiveAgent("", agents)
	if ConsentSurfaceFor(effective, DefaultProfileFor(effective)) != "cursor-agent:full-local" {
		t.Error("empty pick with Cursor as default must gate on Cursor's full-local surface")
	}
}
