package helm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
)

const redactionManifestRev1 = `---
# Source: app/templates/secret.yaml
apiVersion: v1
kind: Secret
metadata:
  name: app-creds
type: Opaque
data:
  password: b2xkLXBhc3N3b3JkLXZhbHVl
stringData:
  apiKey: old-api-key-value
---
# Source: app/templates/configmap.yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: app-config
data:
  replicas: "1"`

const redactionManifestRev2 = `---
# Source: app/templates/secret.yaml
apiVersion: v1
kind: Secret
metadata:
  name: app-creds
type: Opaque
data:
  password: bmV3LXBhc3N3b3JkLXZhbHVl
  dbUrl: cG9zdGdyZXM6Ly91c2VyOnB3QGRi
stringData:
  apiKey: new-api-key-value
---
# Source: app/templates/configmap.yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: app-config
data:
  replicas: "2"
  note: "token ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghij"`

var redactionSecretValues = []string{
	"b2xkLXBhc3N3b3JkLXZhbHVl", "bmV3LXBhc3N3b3JkLXZhbHVl", "cG9zdGdyZXM6Ly91c2VyOnB3QGRi",
	"old-api-key-value", "new-api-key-value", "ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghij",
}

func TestComputeRedactedManifestDiffHidesSecretValuesAndKeepsTheRest(t *testing.T) {
	diff := computeRedactedManifestDiff(redactionManifestRev1, redactionManifestRev2, 1, 2)

	for _, v := range redactionSecretValues {
		if strings.Contains(diff, v) {
			t.Errorf("diff leaks %q:\n%s", v, diff)
		}
	}
	for _, want := range []string{
		"+  dbUrl: '[REDACTED]'",
		"  password: ",
		"-  replicas: \"1\"",
		"+  replicas: \"2\"",
		"# Source: app/templates/secret.yaml",
	} {
		if !strings.Contains(diff, want) {
			t.Errorf("diff missing %q:\n%s", want, diff)
		}
	}
}

func TestRedactSecretManifestsKeepsOnlySourceComments(t *testing.T) {
	const source = "# Source: chart/templates/secret.yaml"
	for _, comments := range []string{
		"# token: short-secret-123\n" + source,
		source + "\n# token: short-secret-123",
	} {
		manifest := comments + "\napiVersion: v1\nkind: Secret\nstringData:\n  password: secret-value\n"
		got := redactSecretManifests(manifest)
		for _, leak := range []string{"# token:", "short-secret-123", "secret-value"} {
			if strings.Contains(got, leak) {
				t.Errorf("redacted Secret contains %q:\n%s", leak, got)
			}
		}
		if !strings.Contains(got, source) {
			t.Errorf("redacted Secret missing source comment:\n%s", got)
		}
	}
}

func TestRedactSecretManifestsLeavesNonSecretDocumentsUntouched(t *testing.T) {
	manifest := "---\n# Source: a.yaml\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: c\ndata:\n  k:   \"spaced\"   # comment\n"
	if got := redactSecretManifests(manifest); got != manifest {
		t.Fatalf("non-Secret manifest changed:\n%q\nwant\n%q", got, manifest)
	}
}

func TestRedactSecretManifestsBlanksUnparseableSecret(t *testing.T) {
	manifest := "apiVersion: v1\nkind: Secret\ndata:\n  password: [unclosed s3cr3t-value\n"
	got := redactSecretManifests(manifest)
	if strings.Contains(got, "s3cr3t-value") {
		t.Fatalf("unparseable Secret leaked: %q", got)
	}
}

// Regression pin: the structured resource_diff already masks Secret values,
// so get_helm_release include=resource_diff needs no extra redaction.
func TestResourceDiffMasksSecretValues(t *testing.T) {
	left, _ := parseManifestResourceObjects(k8s.Current(), redactionManifestRev1, "default")
	right, _ := parseManifestResourceObjects(k8s.Current(), redactionManifestRev2, "default")
	_, _, common := diffResourceRefs(resourceRefsFromRendered(left), resourceRefsFromRendered(right))
	modified, _ := diffRenderedResourceObjects(common, left, right)

	var secretChanged bool
	for _, change := range modified {
		if change.Kind == "Secret" {
			secretChanged = true
		}
	}
	if !secretChanged {
		t.Fatalf("want a modified Secret in %#v", modified)
	}
	b, err := json.Marshal(modified)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range redactionSecretValues[:5] {
		if strings.Contains(string(b), v) {
			t.Errorf("resource diff leaks %q: %s", v, b)
		}
	}
}

func TestRedactSecretManifestsCoversCopiesAndLists(t *testing.T) {
	cases := map[string]string{
		"last-applied copy": `apiVersion: v1
kind: Secret
metadata:
  name: db
  annotations:
    kubectl.kubernetes.io/last-applied-configuration: '{"kind":"Secret","data":{"password":"czNjcjN0LXZhbHVl"}}'
data:
  password: czNjcjN0LXZhbHVl
`,
		"Secret inside a List": `apiVersion: v1
kind: List
items:
  - apiVersion: v1
    kind: Secret
    metadata:
      name: db
    stringData:
      password: s3cr3t-value
`,
		"kind-less items in a SecretList": `apiVersion: v1
kind: SecretList
items:
  - metadata:
      name: db
    data:
      password: czNjcjN0LXZhbHVl
  - metadata:
      name: api
    stringData:
      password: s3cr3t-value
`,
		"unparseable with a trailing comment": "apiVersion: v1\nkind: Secret # credential\ndata:\n  password: [unclosed s3cr3t-value\n",
	}
	for name, manifest := range cases {
		t.Run(name, func(t *testing.T) {
			got := redactSecretManifests(manifest)
			for _, leak := range []string{"s3cr3t-value", "czNjcjN0LXZhbHVl"} {
				if strings.Contains(got, leak) {
					t.Fatalf("Secret value leaked: %q", got)
				}
			}
		})
	}
}

func TestRedactSecretManifestsPreservesConfigMapInMixedLists(t *testing.T) {
	const manifest = `apiVersion: v1
kind: List
items:
  - apiVersion: v1
    kind: Secret
    metadata:
      name: db
    data:
      password: czNjcjN0LXZhbHVl
    stringData:
      password: s3cr3t-value
  - apiVersion: v1
    kind: ConfigMap
    metadata:
      name: config
    data:
      setting: config-value
`
	for _, kind := range []string{"List", "SecretList"} {
		t.Run(kind, func(t *testing.T) {
			got := redactSecretManifests(strings.Replace(manifest, "kind: List", "kind: "+kind, 1))
			for _, leak := range []string{"czNjcjN0LXZhbHVl", "s3cr3t-value"} {
				if strings.Contains(got, leak) {
					t.Errorf("Secret value leaked: %q", got)
				}
			}
			if strings.Count(got, "[REDACTED]") != 2 {
				t.Errorf("want two redacted Secret values: %q", got)
			}
			if !strings.Contains(got, "setting: config-value") {
				t.Errorf("ConfigMap value missing: %q", got)
			}
		})
	}
}

func TestManifestDiffHidesChangedValues(t *testing.T) {
	manifest := func(env, arg, image string) string {
		return "---\n# Source: app/templates/app.yaml\nkind: Deployment\napiVersion: apps/v1\nspec:\n  template:\n    spec:\n      containers:\n        - name: app\n          image: app:" + image +
			"\n          args:\n            - --db-password\n            - " + arg + "\n          env:\n            - name: DB_PASSWORD\n              value: " + env + "\n"
	}
	old := manifest("hunter2-old", "an-old-pass", "1")
	diff := computeRedactedManifestDiff(old, manifest("hunter2-new", "a-new-pass", "2"), 1, 2)
	for _, secret := range []string{"hunter2", "an-old-pass", "a-new-pass"} {
		if strings.Contains(diff, secret) {
			t.Errorf("%s in\n%s", secret, diff)
		}
	}
	if !strings.Contains(diff, "image: app:1") || !strings.Contains(diff, "image: app:2") {
		t.Errorf("the image change is missing:\n%s", diff)
	}
	if diff := computeRedactedManifestDiff(old, manifest("hunter2-new", "an-old-pass", "1"), 1, 2); !strings.Contains(diff, "-              value: [REDACTED]\n") || !strings.Contains(diff, "+              value: [REDACTED]\n") || strings.Contains(diff, "hunter2") {
		t.Errorf("a changed password looks like no change:\n%s", diff)
	}
	if diff := computeRedactedManifestDiff("kind: Secret\ndata: {b: YWFh, a: Y2Nj}\n", "kind: Secret\ndata: {b: YmJi, a: Y2Nj}\n", 1, 2); !strings.Contains(diff, "-  b: '[REDACTED]'\n") || !strings.Contains(diff, "+  b: '[REDACTED]'\n") || strings.Contains(diff, "-  a:") {
		t.Errorf("a changed Secret looks like no change:\n%s", diff)
	}
	if plain := "kind: ConfigMap\ndata:\n    b: \"1\" # why\n    a: x\n"; redactSecretManifests(plain) != plain {
		t.Error("a manifest without secrets was changed")
	}
}

func TestManifestDiffKeepsWhatIsNextToASecret(t *testing.T) {
	old := "---\n# Source: s.yaml\napiVersion: v1\nkind: Secret\nmetadata:\n  name: app\n  labels:\n    version: \"1\"\ndata:\n"
	diff := computeRedactedManifestDiff(old, "---\n# Source: s.yaml\napiVersion: v1\nkind: Secret\nmetadata:\n  name: app\n  labels:\n    version: \"2\"\ndata:\n  token: aHVudGVyMg==\n", 1, 2)
	if strings.Contains(diff, "aHVud") || !strings.Contains(diff, "token: '[REDACTED]'") || !strings.Contains(diff, "name: app") || !strings.Contains(diff, "version: \"2\"") {
		t.Error(diff)
	}
}

func TestDiffOfLargeManifests(t *testing.T) {
	lines := func(changed int, value string) []string {
		out := make([]string, 60000)
		for i := range out {
			out[i] = fmt.Sprintf("line %d", i)
		}
		out[changed] = value
		return out
	}
	if diff := computeUnifiedDiff(lines(30000, "old"), lines(30000, "new")); !strings.Contains(diff, "-old\n") || !strings.Contains(diff, "+new\n") || strings.Count(diff, "\n") > 12 {
		t.Errorf("%.300s", diff)
	}
	if got := computeLCS([]string{"a", "b", "c", "d"}, []string{"x", "b", "y", "d"}); !slices.Equal(got, []string{"b", "d"}) {
		t.Error(got)
	}
}

func TestManifestSecretsInCommentsAndSplitCommands(t *testing.T) {
	if got := redactSecretManifests("---\n# Source: db.yaml\n# postgres://app:hunter2@db:5432/shop\n---\n"); strings.Contains(got, "hunter2") {
		t.Error(got)
	}
	got := redactSecretManifests("kind: Pod\napiVersion: v1\nspec:\n  containers:\n  - command: [redis-cli, -a]\n    args: [hunter2]\n    env:\n    - name: DB_PASSWORD\n      value: hunter3\n")
	if strings.Contains(got, "hunter") || !strings.Contains(got, "value: '[REDACTED]'") {
		t.Error(got)
	}
}

func TestDiffShowsThatAHiddenValueChanged(t *testing.T) {
	manifest := func(tag, hash string) string {
		return "kind: Deployment\nmetadata:\n  annotations:\n    checksum/config: " + strings.Repeat(hash, 32) + "\nspec:\n  tag: " + tag + "\n  a: 1\n"
	}
	diff := computeRedactedManifestDiff(manifest("v1", "a1"), manifest("v2", "b2"), 1, 2)
	for _, want := range []string{"-    checksum/config: [REDACTED]\n", "+    checksum/config: [REDACTED]\n", "-  tag: v1\n", "+  tag: v2\n"} {
		if !strings.Contains(diff, want) {
			t.Errorf("no %q in\n%q", want, diff)
		}
	}
	if strings.Contains(diff, "~was-") || strings.Contains(diff, "a1a1") {
		t.Errorf("%q", diff)
	}
	if diff := computeRedactedManifestDiff(manifest("v1", "a1"), manifest("v2", "a1"), 1, 2); strings.Contains(diff, "-    checksum") {
		t.Errorf("a value that did not change is in the diff: %q", diff)
	}
}

func TestDiffOfALongManifestWithDistantChanges(t *testing.T) {
	lines := func(value string) []string {
		out := make([]string, 6000)
		for i := range out {
			out[i] = fmt.Sprint("line ", i)
		}
		out[3], out[5990] = value, value
		return out
	}
	if diff := computeUnifiedDiff(lines("old"), lines("new")); strings.Count(diff, "\n-") != 2 || strings.Count(diff, "\n+") != 2 {
		t.Errorf("%d lines", strings.Count(diff, "\n"))
	}
}

func TestDiffOfLongManifestsWithManyChanges(t *testing.T) {
	lines := func(value string) []string {
		out := make([]string, 45000)
		for i := range out {
			out[i] = fmt.Sprint("line ", i)
			if i%5 == 0 {
				out[i] += value
			}
		}
		return out
	}
	if got := len(computeLCS(lines("old"), lines("new"))); got != 36000 {
		t.Errorf("%d lines in common", got)
	}
}

// Every common subsequence has the length that the plain algorithm finds.
func TestLCSIsLongest(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	for range 3000 {
		text := func() []string {
			out := make([]string, rnd.IntN(14))
			for i := range out {
				out[i] = string(rune('a' + rnd.IntN(4)))
			}
			return out
		}
		a, b := text(), text()
		table := make([][]int, len(a)+1)
		for i := range table {
			table[i] = make([]int, len(b)+1)
		}
		for i := range a {
			for j := range b {
				table[i+1][j+1] = max(table[i][j+1], table[i+1][j])
				if a[i] == b[j] {
					table[i+1][j+1] = table[i][j] + 1
				}
			}
		}
		got := computeLCS(a, b)
		inOrder := func(text []string) bool {
			n := 0
			for _, line := range text {
				if n < len(got) && got[n] == line {
					n++
				}
			}
			return n == len(got)
		}
		if len(got) != table[len(a)][len(b)] || !inOrder(a) || !inOrder(b) {
			t.Fatalf("%v %v: %v", a, b, got)
		}
		if got = boundedLCS(a, b, 1+rnd.IntN(5)); !inOrder(a) || !inOrder(b) {
			t.Fatalf("bounded: %v %v: %v", a, b, got)
		}
	}
}

func TestDiffShowsASecretThatChangedNextToAnotherChange(t *testing.T) {
	manifest := func(password, tag string) string {
		return "---\nkind: Secret\napiVersion: v1\nstringData: {password: " + password + ", user: admin}\n---\nkind: Deployment\nspec: {tag: " + tag + "}\n"
	}
	diff := computeRedactedManifestDiff(manifest("hunter2", "v1"), manifest("hunter3", "v2"), 1, 2)
	for _, want := range []string{"-  password: '[REDACTED]'\n", "+  password: '[REDACTED]'\n", "tag: v1", "tag: v2"} {
		if !strings.Contains(diff, want) {
			t.Errorf("no %q in\n%s", want, diff)
		}
	}
	if strings.Contains(diff, "hunter") || strings.Contains(diff, "~was-") || strings.Contains(diff, "-  user") {
		t.Error(diff)
	}
}

func TestValuesDiffShowsThatAHiddenValueChanged(t *testing.T) {
	values := func(password, config string) *HelmValues {
		return &HelmValues{UserSupplied: map[string]any{
			"extraEnv": []any{map[string]any{"name": "DB_PASSWORD", "value": password}},
			"config":   "listen: 80\npassword: " + config + "\nmode: a\n",
			"pin":      map[string]any{"password": 1234},
		}}
	}
	old := values("hunter2", "hunter2")
	diff, err := computeRedactedValuesDiff(old, values("hunter3", "hunter4"), 1, 2, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-  password: [REDACTED]\n", "+  password: [REDACTED]\n", "value: '[REDACTED]'\n"} {
		if !strings.Contains(diff, want) {
			t.Errorf("no %q in\n%s", want, diff)
		}
	}
	if strings.Contains(diff, "hunter") || strings.Contains(diff, "~was-") || strings.Contains(diff, "-  password: '") {
		t.Error(diff)
	}
	if old.UserSupplied["pin"].(map[string]any)["password"] != 1234 {
		t.Error("the values themselves were changed")
	}
	if diff, _ := computeRedactedValuesDiff(old, values("hunter2", "hunter2"), 1, 2, false); strings.Contains(diff, "@@") {
		t.Errorf("the same values differ:\n%s", diff)
	}
}

func TestLongBase64InADocumentThatIsRewritten(t *testing.T) {
	long := strings.Repeat("MTIzNDU2Nzg5", 6)
	got := redactSecretManifests("kind: Pod\nmetadata:\n  annotations:\n    kubectl.kubernetes.io/last-applied-configuration: '{}'\nspec:\n  containers:\n  - env:\n    - name: PAYLOAD\n      value: " + long + "\n")
	if strings.Contains(got, long) || !strings.Contains(got, "PAYLOAD") {
		t.Error(got)
	}
}

func TestChangedChartValuesInAK3sHelmChart(t *testing.T) {
	manifest := func(replicas, set, tag string) string {
		return "apiVersion: helm.cattle.io/v1\nkind: HelmChart\nmetadata:\n  name: web\nspec:\n  set:\n    size: " + set + "\n  valuesContent: |\n    replicaCount: " + replicas + "\n---\nkind: Pod\nspec:\n  image: app:" + tag + "\n"
	}
	for _, next := range []string{manifest("5", "1", "v2"), manifest("2", "3", "v2")} {
		diff := computeRedactedManifestDiff(manifest("2", "1", "v1"), next, 1, 2)
		if strings.Count(diff, "\n-") != 2 || strings.Count(diff, "omitted") < 2 || strings.Contains(diff, "~was") {
			t.Error(diff)
		}
	}
}

func TestOnlyTheHiddenValueThatChangedIsInTheDiff(t *testing.T) {
	manifest := func(password, level, key string) string {
		return "kind: ConfigMap\ndata:\n  password: " + password + "\n  level: " + level + "\n  tls.key: |\n    -----BEGIN RSA PRIVATE " + "KEY-----\n    " + key + "\n    b3JjaGFyZDQyNDI=\n    -----END RSA PRIVATE " + "KEY-----\n  token: hunter2-token\n"
	}
	old := manifest("hunter2-old", "info", "aHVudGVyMnh5eg==")
	for name, next := range map[string]string{
		"password": manifest("hunter2-new", "info", "aHVudGVyMnh5eg=="),
		"level":    manifest("hunter2-old", "debug", "aHVudGVyMnh5eg=="),
		"key":      manifest("hunter2-old", "info", "cm9zZTQyNDJyb3Nl"),
	} {
		diff := computeRedactedManifestDiff(old, next, 1, 2)
		changed := regexp.MustCompile(`(?m)^[-+] .*`).FindAllString(diff, -1)
		if len(changed) != 2 || name != "key" && !strings.Contains(changed[0], name) || name == "key" && strings.Contains(changed[0], "password") || strings.Contains(diff, "~was") {
			t.Errorf("%s changed:\n%s", name, diff)
		}
	}
}

func TestChangedKeyIsMarkedAtItsOwnLine(t *testing.T) {
	key := func(body string) string {
		return "-----BEGIN RSA PRIVATE " + "KEY-----\n" + body + "\nb3JjaGFyZDQyNDI=\n-----END RSA PRIVATE " + "KEY-----\n"
	}
	for _, rest := range []string{"", "\nmode: a\n"} {
		lines := strings.Split(markHiddenLines(key("aHVudGVyMnh5eg==")+rest, aicontext.HiddenValue+"\n"+rest), "\n")
		other := strings.Split(markHiddenLines(key("cm9zZTQyNDJyb3Nl")+rest, aicontext.HiddenValue+"\n"+rest), "\n")
		if lines[0] == other[0] || !slices.Equal(lines[1:], other[1:]) || lines[1] != "" {
			t.Errorf("%q and %q", lines, other)
		}
	}
}

func TestChangedFieldInJSONInAValue(t *testing.T) {
	const config = `{"token": "hunter2-token", "region": "us-east-1", "primary": {"password": "hunter2-a"}, "replica": {"password": "hunter2-b"}, "apiKeys": ["hunter2-key", "hunter2-other"]}`
	const secretsOnly = `{"token": "hunter2-token", "password": "hunter2-a"}`
	for _, tc := range []struct{ config, old, new, line string }{
		{config, "", "", ""},
		{config, "us-east-1", "us-west-2", "region"},
		{config, "hunter2-token", "hunter2-new", "token"},
		{config, "hunter2-b", "hunter2-new", "password"},
		{config, "hunter2-other", "hunter2-new", `"[REDACTED]"`},
		{secretsOnly, "hunter2-token", "hunter2-new", "token"},
		{secretsOnly, "hunter2-a", "hunter2-new", "password"},
	} {
		for _, end := range []string{"", "\n", "\n\n"} {
			values := func(config string) *HelmValues {
				var out bytes.Buffer
				_ = json.Indent(&out, []byte(config), "", "    ")
				return &HelmValues{UserSupplied: map[string]any{"config": end + out.String() + end}}
			}
			diff, err := computeRedactedValuesDiff(values(tc.config), values(strings.Replace(tc.config, tc.old, tc.new, 1)), 1, 2, false)
			if err != nil {
				t.Fatal(err)
			}
			changed := regexp.MustCompile(`(?m)^[-+] .*`).FindAllString(diff, -1)
			if tc.line == "" && len(changed) > 0 || tc.line != "" && (len(changed) != 2 || !strings.Contains(changed[0], tc.line)) || strings.Contains(diff, "hunter") || strings.Contains(diff, "~was") {
				t.Fatalf("%q to %q:\n%s", tc.old, tc.new, diff)
			}
			if tc.old == "hunter2-b" && strings.Index(diff, "replica") > strings.Index(diff, changed[0]) {
				t.Errorf("the other password is marked:\n%s", diff)
			}
		}
	}
}

func TestListWithAnObjectThatIsNotShownIsNotReplaced(t *testing.T) {
	chart := func(values string) map[string]any {
		return map[string]any{"replicas": 2, "charts": []any{map[string]any{
			"apiVersion": "helm.cattle.io/v1", "kind": "HelmChart", "spec": map[string]any{"valuesContent": values},
		}}}
	}
	if err := validateOverrideReplacement(chart("password: hunter2\nmode: a\n"), chart("mode: b\n")); err == nil {
		t.Error("the list was replaced, with values that the agent did not see")
	}
	if err := validateOverrideReplacement(chart("mode: a\n"), map[string]any{"replicas": 3}); err != nil {
		t.Error(err)
	}
}
