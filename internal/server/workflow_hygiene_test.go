package server

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type workflowStep struct {
	ID   string
	Uses string
	With map[string]any
	Run  string
	Env  map[string]string
}

func (step workflowStep) usesGoReleaser() bool {
	return strings.HasPrefix(strings.ToLower(step.Uses), "goreleaser/goreleaser-action@")
}

type workflowJob struct {
	ContinueOnError any `yaml:"continue-on-error"`
	If              string
	Needs           any
	Outputs         map[string]string
	Uses            string
	Permissions     any
	Steps           []workflowStep
}

type workflowFile struct {
	On          any
	Permissions any
	Jobs        map[string]workflowJob
	Runs        struct{ Steps []workflowStep }
}

func TestWorkflowHygiene(t *testing.T) {
	root := filepath.Join("..", "..", ".github")
	workflows := make(map[string]workflowFile)
	var releaseVersion string
	version := regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	for _, pattern := range []string{"workflows/*", "actions/*/action.*"} {
		paths, err := filepath.Glob(filepath.Join(root, pattern))
		if err != nil || len(paths) == 0 {
			t.Fatalf("finding %s: %v, %d matches", pattern, err, len(paths))
		}
		for _, path := range paths {
			ext := strings.ToLower(filepath.Ext(path))
			if ext != ".yml" && ext != ".yaml" {
				continue
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var file workflowFile
			if err := yaml.Unmarshal(data, &file); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			if strings.HasPrefix(pattern, "actions/") {
				checkWorkflowSteps(t, path, file.Runs.Steps)
				continue
			}
			workflows[filepath.Base(path)] = file
			if !readOnlyPermissions(file.Permissions) {
				t.Errorf("%s: declare read-only permissions at workflow level, grant writes per job", path)
			}
			if triggersPullRequestTarget(file.On) {
				t.Errorf("%s: pull_request_target is not allowed", path)
			}
			for id, job := range file.Jobs {
				where := path + " job " + id
				if job.Permissions == "write-all" {
					t.Errorf("%s: grant only the required scopes", where)
				}
				checkWorkflowSteps(t, where, job.Steps)
				for _, step := range job.Steps {
					if !step.usesGoReleaser() {
						continue
					}
					v, _ := step.With["version"].(string)
					switch {
					case !version.MatchString(v):
						t.Errorf("%s: pin an exact GoReleaser version, got %q", where, v)
					case releaseVersion == "":
						releaseVersion = v
					case v != releaseVersion:
						t.Errorf("%s: expected GoReleaser %s, got %s", where, releaseVersion, v)
					}
					if step.Env["GORELEASER_CURRENT_TAG"] == "" {
						t.Errorf("%s: specify which tag to build when several point at HEAD", where)
					}
				}
			}
		}
	}
	t.Run("release package credentials", func(t *testing.T) {
		const stable = "steps.version.outputs.is_prerelease == 'false'"
		classified, found := false, false
		for _, step := range workflows["release.yml"].Jobs["release"].Steps {
			if step.ID == "version" {
				classified = strings.Contains(step.Run, "is_prerelease=true") && strings.Contains(step.Run, "is_prerelease=false")
			}
			if !step.usesGoReleaser() {
				continue
			}
			found = true
			if !classified {
				t.Error("release.yml: the version step must set is_prerelease before GoReleaser")
			}
			if step.With["args"] != "${{ "+stable+" && 'release --clean' || 'release --clean --skip=publish' }}" {
				t.Error("release.yml: publish only for an explicitly stable release")
			}
			for _, key := range []string{"HOMEBREW_TAP_TOKEN", "SCOOP_BUCKET_TOKEN"} {
				if _, ok := step.Env[key]; ok {
					t.Errorf("release.yml: %s belongs to the publish job, not to the build", key)
				}
			}
		}
		if !found {
			t.Error("release.yml: missing GoReleaser step")
		}
	})
	t.Run("release goes public last", func(t *testing.T) {
		data, err := os.ReadFile(filepath.Join(root, "..", ".goreleaser.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		type upload struct {
			SkipUpload any `yaml:"skip_upload"`
		}
		var config struct {
			Release struct{ Draft bool }
			Brews   []upload
			Scoops  []upload
		}
		if err := yaml.Unmarshal(data, &config); err != nil {
			t.Fatal(err)
		}
		if !config.Release.Draft {
			t.Error(".goreleaser.yaml: create a draft, the publish job makes it public")
		}
		packages := append(config.Brews, config.Scoops...)
		if len(packages) != 2 {
			t.Errorf(".goreleaser.yaml: expected one formula and one manifest, got %d", len(packages))
		}
		for _, p := range packages {
			if p.SkipUpload != true {
				t.Error(".goreleaser.yaml: Homebrew and Scoop must not point at a draft's files")
			}
		}

		publish := workflows["release.yml"].Jobs["publish"]
		needs, _ := publish.Needs.([]any)
		if !slices.Contains(needs, "helm") || publish.If != "needs.release.outputs.is_prerelease == 'false'" {
			t.Error("release.yml: publish only a stable release, after its image and chart")
		}
		order := func(steps []workflowStep, wants ...string) {
			t.Helper()
			last := -1
			for _, want := range wants {
				at := slices.IndexFunc(steps, func(s workflowStep) bool { return strings.Contains(s.Run, want) })
				if at <= last {
					t.Errorf("expected a step with %q after step %d, found it at %d", want, last, at)
				}
				last = at
			}
		}
		// "sort -V" is the check against publishing an older release over a newer one.
		order(publish.Steps, "helm show chart radar", "sort -V", "homebrew-tap.git")
		order(publish.Steps, "--draft=false", "scoop-bucket.git")
		desktop := workflows["release-desktop.yml"].Jobs["publish"].Steps
		order(desktop, "gh release upload", "sort -V", "homebrew-tap.git")
		order(desktop, "sort -V", "scoop-bucket.git")
	})
	t.Run("Krew isolation", func(t *testing.T) {
		jobs := workflows["release.yml"].Jobs
		krew := jobs["krew"]
		if !readOnlyPermissions(krew.Permissions) || krew.ContinueOnError != true {
			t.Error("release.yml: keep Krew read-only and best-effort at job level")
		}
		if needs, _ := krew.Needs.([]any); !slices.Contains(needs, "publish") || krew.If != "needs.release.outputs.is_prerelease == 'false' && !contains(github.ref_name, '-')" {
			t.Error("release.yml: run Krew only for explicitly stable tags, once the release is public")
		}
		const botImage = "docker://ghcr.io/rajatjindal/krew-release-bot"
		var botJobs []string
		for id, job := range jobs {
			deps, _ := job.Needs.([]any)
			if job.Needs == "krew" || slices.Contains(deps, "krew") {
				t.Errorf("release.yml: %s must not depend on Krew", id)
			}
			for _, step := range job.Steps {
				source, _, _ := strings.Cut(strings.ToLower(step.Uses), "@")
				if source == "rajatjindal/krew-release-bot" {
					t.Errorf("release.yml: %s uses the Krew wrapper, which pulls a mutable image tag", id)
				}
				if source == botImage || strings.HasPrefix(source, botImage+":") {
					botJobs = append(botJobs, id)
				}
			}
		}
		if len(botJobs) != 1 || botJobs[0] != "krew" {
			t.Errorf("release.yml: expected the Krew bot only in its own job, found %v", botJobs)
		}
	})
	t.Run("Docker release artifact", func(t *testing.T) {
		jobs := workflows["release.yml"].Jobs
		if jobs["release"].Outputs["binaries_id"] != "${{ steps.binaries.outputs.artifact-id }}" {
			t.Error("release.yml: expose the uploaded binaries' artifact ID")
		}
		const byID = "${{ needs.release.outputs.binaries_id || 'missing-artifact-id' }}"
		for _, step := range jobs["docker"].Steps {
			if !strings.HasPrefix(strings.ToLower(step.Uses), "actions/download-artifact@") {
				continue
			}
			if step.With["artifact-ids"] != byID || step.With["name"] != nil {
				t.Error("release.yml: download only the release artifact by ID and fail if the ID is missing")
			}
			return
		}
		t.Error("release.yml: missing Docker artifact download")
	})
	t.Run("MCP registry publication", func(t *testing.T) {
		jobs := workflows["release.yml"].Jobs
		if jobs["release"].Outputs["is_prerelease"] != "${{ steps.version.outputs.is_prerelease }}" {
			t.Error("release.yml: expose the version step's is_prerelease output to downstream jobs")
		}
		if jobs["mcp-registry"].If != "needs.release.outputs.is_prerelease == 'false'" {
			t.Error("release.yml: publish to the MCP Registry only for an explicitly stable release")
		}
	})
	t.Run("pinned actions", func(t *testing.T) {
		for _, name := range []string{
			"release.yml", "release-desktop.yml", "release-image.yml",
			"publish-k8s-ui.yml", "publish-radar-app.yml",
			"dev-image.yml", "docker-build.yml", "govulncheck.yml",
		} {
			file, ok := workflows[name]
			if !ok {
				t.Errorf("missing workflow %s", name)
				continue
			}
			for id, job := range file.Jobs {
				if !pinnedWorkflowRef(job.Uses) {
					t.Errorf("%s job %s: pin reusable workflow %q to a full commit SHA", name, id, job.Uses)
				}
				for i, step := range job.Steps {
					if !pinnedWorkflowRef(step.Uses) {
						t.Errorf("%s job %s step %d: pin %q to a full commit SHA or image digest", name, id, i+1, step.Uses)
					}
				}
			}
		}
	})
}

var (
	actionCommit = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	imageDigest  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func pinnedWorkflowRef(uses string) bool {
	if uses == "" || strings.HasPrefix(uses, "./") {
		return true
	}
	source, ref, _ := strings.Cut(uses, "@")
	if strings.HasPrefix(source, "docker://") {
		return imageDigest.MatchString(ref)
	}
	return actionCommit.MatchString(ref)
}

func readOnlyPermissions(value any) bool {
	switch p := value.(type) {
	case string:
		return p == "read-all"
	case map[string]any:
		for _, scope := range p {
			if scope != "read" && scope != "none" {
				return false
			}
		}
		return true
	}
	return false
}

func triggersPullRequestTarget(on any) bool {
	const trigger = "pull_request_target"
	switch events := on.(type) {
	case string:
		return events == trigger
	case []any:
		for _, event := range events {
			if event == trigger {
				return true
			}
		}
	case map[string]any:
		_, ok := events[trigger]
		return ok
	}
	return false
}

func checkWorkflowSteps(t *testing.T, where string, steps []workflowStep) {
	t.Helper()
	for i, step := range steps {
		for _, issue := range workflowStepIssues(step) {
			t.Errorf("%s step %d: %s", where, i+1, issue)
		}
	}
}

func workflowStepIssues(step workflowStep) []string {
	var issues []string
	// Even env and step outputs can carry user input. Keep expressions out of
	// shell source instead of trying to follow the value across jobs.
	if strings.Contains(step.Run, "${{") {
		issues = append(issues, "pass expressions through env and quote the variable in run")
	}
	if strings.HasPrefix(strings.ToLower(step.Uses), "actions/checkout@") {
		v := step.With["persist-credentials"]
		if v != false && v != "false" {
			issues = append(issues, "set persist-credentials: false on checkout")
		}
	}
	return issues
}

func TestWorkflowHygieneChecks(t *testing.T) {
	const sha = "3d3c42e5aac5ba805825da76410c181273ba90b1"
	for _, tc := range []struct {
		uses string
		want bool
	}{
		{"", true},
		{"./.github/actions/local", true},
		{"actions/checkout@" + sha, true},
		{"actions/cache/restore@" + sha, true},
		{"owner/repo/.github/workflows/build.yml@" + sha, true},
		{"owner/repo/.github/workflows/build.yml@main", false},
		{"actions/checkout@v7", false},
		{"actions/checkout@v7.0.1", false},
		{"actions/checkout@" + sha[:12], false},
		{"docker://alpine:latest", false},
		{"docker://alpine@sha256:" + strings.Repeat("a", 64), true},
	} {
		if pinnedWorkflowRef(tc.uses) != tc.want {
			t.Errorf("incorrect pin decision for %q", tc.uses)
		}
	}
	for _, tc := range []struct {
		on, permissions     string
		forbidden, readOnly bool
	}{
		{"push", "{}", false, true},
		{"[pull_request, push]", "read-all", false, true},
		{"pull_request_target", "null", true, false},
		{"[push, pull_request_target]", "write-all", true, false},
		{"{pull_request_target: {}}", "{contents: read, id-token: write}", true, false},
		{"{pull_request: {}}", "{contents: read, actions: none}", false, true},
	} {
		data := fmt.Sprintf("on: %s\npermissions: %s\n", tc.on, tc.permissions)
		var f workflowFile
		if err := yaml.Unmarshal([]byte(data), &f); err != nil {
			t.Fatal(err)
		}
		if triggersPullRequestTarget(f.On) != tc.forbidden || readOnlyPermissions(f.Permissions) != tc.readOnly {
			t.Errorf("incorrect trigger or permission decision for %s", data)
		}
	}
	for _, tc := range []struct {
		step   string
		unsafe bool
	}{
		{"uses: actions/checkout@v7", true},
		{"uses: Actions/Checkout@v7\nwith: {persist-credentials: true}", true},
		{"uses: actions/checkout@v7\nwith: {persist-credentials: false}", false},
		{"run: echo ${{ github.event.inputs.tag }}", true},
		{"run: echo ${{ env.TITLE }}", true},
		{"run: echo ${{ steps.version.outputs.version }}", true},
		{"env:\n  TITLE: ${{ inputs.title }}\nrun: echo \"$TITLE\"", false},
	} {
		var step workflowStep
		if err := yaml.Unmarshal([]byte(tc.step), &step); err != nil {
			t.Fatal(err)
		}
		if (len(workflowStepIssues(step)) > 0) != tc.unsafe {
			t.Errorf("incorrect step decision for %s", tc.step)
		}
	}
}
