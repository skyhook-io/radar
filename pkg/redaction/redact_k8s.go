package redaction

import (
	"fmt"
	"regexp"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	lastAppliedConfigAnnotation = "kubectl.kubernetes.io/last-applied-configuration"
	wranglerAppliedAnnotation   = "objectset.rio.cattle.io/applied"
)

// IsAppliedManifestAnnotation reports whether key names an annotation that
// holds a full copy of an applied manifest (kubectl's last-applied, Rancher
// wrangler's objectset). Such a copy repeats values that redaction hides in
// the live fields.
func IsAppliedManifestAnnotation(key string) bool {
	return key == lastAppliedConfigAnnotation || key == wranglerAppliedAnnotation
}

// dropAppliedCopies removes the copies of obj in its annotations, where the
// fields that only we know as credentials are still readable.
func dropAppliedCopies(obj map[string]any) {
	metadata, _ := obj["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	delete(annotations, wranglerAppliedAnnotation)
	delete(annotations, lastAppliedConfigAnnotation)
}

// RedactUnstructuredSecrets redacts inline secret-shaped values in a CRD's
// spec/status, and in a core PodTemplate's template. Core Secret bodies are
// handled structurally elsewhere; this is the only value-level pass that
// reaches arbitrary CRD specs (e.g. a Traefik Middleware basicAuth user) before
// they go to an LLM.
func RedactUnstructuredSecrets(obj map[string]any) {
	redactCredentialFields(obj)
	if spec, ok := obj["spec"]; ok {
		RedactInlineSecrets(spec)
	}
	if status, ok := obj["status"]; ok {
		RedactInlineSecrets(status)
	}
	if template, ok := obj["template"]; ok {
		RedactInlineSecrets(template)
	}
}

// stripK3sHelmValues replaces a k3s HelmChart's or HelmChartConfig's inline
// values with their size: valuesContent, values and set carry chart values,
// which can hold credentials in any key, so pattern redaction is not enough.
func stripK3sHelmValues(obj map[string]any) {
	apiVersion, _ := obj["apiVersion"].(string)
	if resourceid.GroupFromAPIVersion(apiVersion) != "helm.cattle.io" {
		return
	}
	spec, _ := obj["spec"].(map[string]any)
	if values, ok := spec["valuesContent"].(string); ok && strings.TrimSpace(values) != "" {
		spec["valuesContent"] = fmt.Sprintf("[%d lines omitted]", len(strings.Split(strings.TrimRight(values, "\n"), "\n")))
	}
	// An inline chart archive: large, and its default values may hold secrets too.
	if _, ok := spec["chartContent"].(string); ok {
		spec["chartContent"] = "[chart archive omitted]"
	}
	// k3s (wrangler) and kubectl keep a full copy of the applied object in an
	// annotation, values included.
	dropAppliedCopies(obj)
	switch values := spec["values"].(type) {
	case nil:
	case map[string]any:
		spec["values"] = fmt.Sprintf("[%d top-level keys omitted]", len(values))
	default:
		spec["values"] = "[values omitted]"
	}
	if set, ok := spec["set"].(map[string]any); ok {
		keys := make(map[string]any, len(set))
		for k := range set {
			keys[k] = "[omitted]"
		}
		spec["set"] = keys
	}
}

// redactUpgradePlanEnvs blanks every env value of a system-upgrade-controller
// Plan (spec.upgrade.envs, spec.prepare.envs): they are passed to upgrade Jobs
// and can be credentials under any name, so pattern redaction is not enough.
// Names stay, so the model still sees what is configured.
func redactUpgradePlanEnvs(obj map[string]any) {
	apiVersion, _ := obj["apiVersion"].(string)
	if resourceid.GroupFromAPIVersion(apiVersion) != "upgrade.cattle.io" {
		return
	}
	spec, _ := obj["spec"].(map[string]any)
	for _, container := range []string{"upgrade", "prepare"} {
		c, _ := spec[container].(map[string]any)
		envs, _ := c["envs"].([]any)
		for _, e := range envs {
			if env, ok := e.(map[string]any); ok {
				if _, has := env["value"]; has {
					dropAppliedCopies(obj)
					env["value"] = HiddenValue
				}
			}
		}
	}
}

// redactSecretFindings blanks the matched text of secret-scan findings (Trivy
// Operator's ExposedSecretReport: report.secrets[].match, plus the code lines
// around it). The finding's rule, target and severity stay: they say what was
// found where without repeating the secret.
func redactSecretFindings(obj map[string]any) {
	report, _ := obj["report"].(map[string]any)
	secrets, _ := report["secrets"].([]any)
	for _, item := range secrets {
		finding, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if _, ok := finding["match"]; ok {
			finding["match"] = HiddenValue
		}
		delete(finding, "code")
	}
}

// RedactCloudInit blanks the inline cloud-init of KubeVirt volumes at any depth,
// also in YAML text such as an Application's Helm values, and reports whether
// there was any. It is a script or config that usually sets passwords and keys,
// often base64-encoded, so pattern redaction is not enough. Secret references
// stay. The applied manifests that may keep another copy are dropped.
func RedactCloudInit(node any) (found bool) {
	switch node := node.(type) {
	case map[string]any:
		for key, value := range node {
			if (key == "cloudInitNoCloud" || key == "cloudInitConfigDrive") && !isFlag(value) {
				found = true
				// Helm values may hold the source or a payload in any shape the chart renders.
				source, ok := value.(map[string]any)
				if !ok && value != nil {
					node[key] = HiddenValue
					continue
				}
				hideCloudInitPayload(source)
			}
			if text, ok := value.(string); ok {
				if clean, changed := redactCloudInitText(text); changed {
					node[key], found = clean, true
				}
				continue
			}
			found = RedactCloudInit(value) || found
		}
		// A payload set by path: an Argo CD Helm parameter {name, value} or a
		// JSON Patch operation {path, value}.
		for _, key := range []string{"name", "path"} {
			path, _ := node[key].(string)
			switch last := path[strings.LastIndexAny(path, "./")+1:]; {
			case node["value"] == nil || isFlag(node["value"]):
			case last == "cloudInitNoCloud" || last == "cloudInitConfigDrive":
				found = true
				if source, ok := node["value"].(map[string]any); ok {
					hideCloudInitPayload(source)
				} else {
					node["value"] = HiddenValue
				}
			case cloudInitPath.MatchString(path):
				node["value"], found = HiddenValue, true
			}
		}
		if found {
			dropAppliedCopies(node)
		}
	case []any:
		for i, value := range node {
			if text, ok := value.(string); ok {
				if clean, changed := redactCloudInitText(text); changed {
					node[i], found = clean, true
				}
				continue
			}
			found = RedactCloudInit(value) || found
		}
	}
	return found
}

var cloudInitPayloads = []string{"userData", "userDataBase64", "networkData", "networkDataBase64"}

func hideCloudInitPayload(source map[string]any) {
	for _, field := range cloudInitPayloads {
		if source[field] != nil && !isFlag(source[field]) {
			source[field] = HiddenValue
		}
	}
}

// isFlag reports whether a chart's value only turns cloud-init on or off.
func isFlag(value any) bool {
	_, flag := value.(bool)
	return flag
}

var (
	yamlDocumentMark    = regexp.MustCompile(`(?m)^(?:---|\.\.\.)(?:\s|$)`)
	cloudInitAssignment = regexp.MustCompile(`(?:userData|networkData)(?:Base64)?["']?\s*:`)
	// The path of a JSON Patch operation or a Helm parameter, whose value is a field of its own.
	cloudInitPath = regexp.MustCompile(`(?m)cloudInit(?:NoCloud|ConfigDrive)[./](?:userData|networkData)(?:Base64)?["']?\s*(?:[,}]|$)`)
	yamlAlias     = regexp.MustCompile(`(?m)[:\-\[{,]\s*\*[\w-]+\s*(?:[,}\]#]|$)`)
)

// redactCloudInitText is RedactCloudInit for a string that holds YAML documents.
func redactCloudInitText(text string) (string, bool) {
	if !strings.Contains(text, "cloudInit") {
		return text, false
	}
	var out strings.Builder
	found, start := false, 0
	document := func(raw string) {
		if !strings.Contains(raw, "cloudInit") {
			out.WriteString(raw)
			return
		}
		lead := ""
		if start > 0 {
			lead = "\n"
		}
		var doc any
		if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
			// A chart template doesn't parse; a message that only names the field stays.
			if cloudInitAssignment.MatchString(raw) || cloudInitPath.MatchString(raw) && strings.Contains(raw, "value") {
				raw, found = lead+HiddenValue+"\n", true
			}
		} else if RedactCloudInit(doc) {
			clean := HiddenValue + "\n" // an anchor elsewhere in the document can hold the payload too
			if !yamlAlias.MatchString(raw) {
				document, _ := yaml.Marshal(doc)
				clean = string(document)
			}
			raw, found = lead+clean, true
		}
		out.WriteString(raw)
	}
	for _, mark := range yamlDocumentMark.FindAllStringIndex(text, -1) {
		// What follows the mark on its line already belongs to the next document.
		end := mark[0] + len("---")
		document(text[start:mark[0]])
		out.WriteString(text[mark[0]:end])
		start = end
	}
	document(text[start:])
	return out.String(), found
}
