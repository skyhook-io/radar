package redaction

import (
	"encoding/json"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestRedactCloudInit(t *testing.T) {
	template := `{"spec":{"volumes":[
		{"name":"a","cloudInitNoCloud":{"userData":"#cloud-config\nruncmd: [SENTINEL]","networkData":"SENTINEL","secretRef":{"name":"keep-a-secret"}}},
		{"name":"b","cloudInitConfigDrive":{"userDataBase64":"U0VOVElORUw=","networkDataBase64":"U0VOVElORUw="}},
		{"name":"c","persistentVolumeClaim":{"claimName":"keep-a-claim"}}]}}`
	for name, manifest := range map[string]string{
		"VirtualMachine": `{"apiVersion":"kubevirt.io/v1","kind":"VirtualMachine",
			"metadata":{"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"SENTINEL"}},"spec":{"template":` + template + `}}`,
		"VirtualMachineInstance": `{"apiVersion":"kubevirt.io/v1","kind":"VirtualMachineInstance",` + strings.TrimPrefix(template, "{"),
		"VirtualMachinePool":     `{"apiVersion":"pool.kubevirt.io/v1beta1","kind":"VirtualMachinePool","spec":{"virtualMachineTemplate":{"spec":{"template":` + template + `}}}}`,
		"snapshot content":       `{"apiVersion":"snapshot.kubevirt.io/v1beta1","kind":"VirtualMachineSnapshotContent","spec":{"source":{"virtualMachine":{"spec":{"template":` + template + `}}}}}`,
		"Flux Helm values":       `{"apiVersion":"helm.toolkit.fluxcd.io/v2","kind":"HelmRelease","spec":{"values":{"vm":` + template + `}}}`,
		"Argo CD Helm values":    `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","spec":{"source":{"helm":{"valuesObject":{"vm":` + template + `}}}}}`,
		"start revision":         `{"apiVersion":"apps/v1","kind":"ControllerRevision","data":{"spec":{"template":` + template + `}}}`,
		"Argo CD Helm values text": `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application",
			"spec":{"source":{"helm":{"values":` + yamlText(t, `{"vm":`+template+`}`) + `}}},
			"status":{"history":[{"source":{"helm":{"values":` + yamlText(t, `{"vm":`+template+`}`) + `}}}]}}`,
		"Argo CD Helm parameter": `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","spec":{"a":` + template + `,
			"source":{"helm":{"parameters":[{"name":"vm.cloudInitNoCloud.userData","value":"SENTINEL"},{"name":"vm.cloudInitNoCloud.secretRef.name","value":"keep-a-parameter"}]}}}}`,
		"Flux patches": `{"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"Kustomization","spec":{"patches":[{"patch":` + yamlText(t, template) + `}]}}`,
		"text with several documents": `{"apiVersion":"v1","kind":"ConfigMap","data":{"all":` +
			quote("a: 1\n---\n"+unquote(t, yamlText(t, template))+"\n---\nb: 2") + `}}`,
		"JSON Patch": `{"apiVersion":"kustomize.toolkit.fluxcd.io/v1","kind":"Kustomization","spec":{"a":` + template + `,"patches":[{"patch":` +
			quote("- op: replace\n  path: /spec/template/spec/volumes/0/cloudInitNoCloud/userData\n  value: SENTINEL\n- op: add\n  path: /spec/template/spec/volumes/0/cloudInitNoCloud\n  value: {userData: SENTINEL}\n") + `}]}}`,
		"documents with CRLF": `{"apiVersion":"v1","kind":"ConfigMap","data":{"a":` + quote("a: 1\r\n---\r\ncloudInitNoCloud:\r\n  userData: SENTINEL\r\n") +
			`,"b":` + quote("a: 1\n--- # VM\ncloudInitNoCloud:\n  userData: SENTINEL") + `,"c":` + yamlText(t, template) + `}}`,
		"one-line chart template": `{"apiVersion":"v1","kind":"ConfigMap","data":{"a":` + quote("{{ if .x }}cloudInitNoCloud: {userData: SENTINEL}{{ end }}") + `,"b":` + yamlText(t, template) + `}}`,
		"document on the line of its mark": `{"apiVersion":"v1","kind":"ConfigMap","data":{"a":` + quote("a: 1\n--- {cloudInitNoCloud: {userData: SENTINEL}}\n") +
			`,"b":` + quote("a: 1\n...\ncloudInitNoCloud: {userData: SENTINEL}\n") + `,"c":` + yamlText(t, template) + `}}`,
		"JSON Patch in a chart template": `{"apiVersion":"v1","kind":"ConfigMap","data":{"a":` +
			quote("{{ if .x }}\n- op: replace\n  path: /spec/volumes/0/cloudInitNoCloud/userData\n  value: SENTINEL\n{{ end }}") + `,"b":` + yamlText(t, template) + `}}`,
		"payload behind a YAML anchor": `{"apiVersion":"v1","kind":"ConfigMap","data":{"a":` +
			quote("boot: &boot |\n  runcmd: [SENTINEL]\nvolumes:\n- cloudInitNoCloud:\n    userData: *boot\n") + `,"b":` + yamlText(t, template) + `}}`,
		"list of texts":  `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","spec":{"patches":[` + yamlText(t, template) + `]}}`,
		"chart template": `{"apiVersion":"v1","kind":"ConfigMap","data":{"a":` + quote("{{ if .x }}\ncloudInitNoCloud:\n  userData: SENTINEL\n{{ end }}") + `,"b":` + yamlText(t, template) + `}}`,
		"foreign group":  `{"apiVersion":"kro.run/v1alpha1","kind":"ResourceGraphDefinition","spec":{"resources":[{"template":` + template + `}]}}`,
		// The live object moved its cloud-init to a Secret; the applied copy hasn't.
		"old applied copy": `{"apiVersion":"kubevirt.io/v1","kind":"VirtualMachine","metadata":{"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"SENTINEL"}},
			"spec":{"template":{"spec":{"volumes":[{"cloudInitNoCloud":{"secretRef":{"name":"keep-a-secret"}}},{"persistentVolumeClaim":{"claimName":"keep-a-claim"}}]}}}}`,
		"list": `{"apiVersion":"v1","kind":"List","items":[{"apiVersion":"kubevirt.io/v1","kind":"VirtualMachine","spec":{"template":` + template + `}}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var obj map[string]any
			if err := json.Unmarshal([]byte(manifest), &obj); err != nil {
				t.Fatal(err)
			}
			RedactUnstructuredSecrets(obj)
			raw, _ := json.Marshal(obj)
			for _, leak := range []string{"SENTINEL", "U0VOVElORUw"} {
				if strings.Contains(string(raw), leak) {
					t.Errorf("%s survived: %s", leak, raw)
				}
			}
			if name == "Argo CD Helm parameter" && !strings.Contains(string(raw), "keep-a-parameter") {
				t.Errorf("the parameter naming a Secret was removed: %s", raw)
			}
			for _, kept := range []string{"keep-a-secret", "keep-a-claim"} {
				if !strings.Contains(string(raw), kept) {
					t.Errorf("%s was removed: %s", kept, raw)
				}
			}
		})
	}
}

func TestRedactCloudInitKeepsUnrelatedText(t *testing.T) {
	const applied = "kubectl.kubernetes.io/last-applied-configuration"
	const message = "admission webhook denied the request: volumes[0].cloudInitNoCloud: must have at least one userdatasource set\nfix the VM and retry"
	obj := map[string]any{"apiVersion": "example.com/v1", "kind": "Thing",
		"metadata": map[string]any{"annotations": map[string]any{applied: `{"kind":"Thing"}`}},
		"spec": map[string]any{"cloudInitNoCloud": false, "fields": []any{
			map[string]any{"name": "cloudInitDashboard.userData", "value": "display-name"},
			map[string]any{"name": "vm.cloudInitNoCloud.userData", "value": true}}},
		"status": map[string]any{"message": message}}
	RedactUnstructuredSecrets(obj)
	if raw, _ := json.Marshal(obj); !strings.Contains(string(raw), "last-applied") || !strings.Contains(string(raw), "display-name") || strings.Contains(string(raw), HiddenValue) || obj["status"].(map[string]any)["message"] != message {
		t.Errorf("an object without cloud-init changed: %s", raw)
	}
}

func quote(text string) string {
	raw, _ := json.Marshal(text)
	return string(raw)
}

func unquote(t *testing.T, raw string) (text string) {
	t.Helper()
	if err := json.Unmarshal([]byte(raw), &text); err != nil {
		t.Fatal(err)
	}
	return text
}

// yamlText is a JSON string that holds the manifest as YAML.
func yamlText(t *testing.T, manifest string) string {
	t.Helper()
	raw, err := yaml.JSONToYAML([]byte(manifest))
	if err != nil {
		t.Fatal(err)
	}
	return quote(string(raw))
}

func TestRedactHelmValuesCloudInit(t *testing.T) {
	for name, source := range map[string]any{
		"text":           map[string]any{"userDataBase64": "SENTINEL"},
		"nested map":     map[string]any{"userData": map[string]any{"write_files": []any{map[string]any{"content": "SENTINEL"}}}},
		"list":           map[string]any{"networkData": []any{"SENTINEL"}},
		"rendered block": "userData: SENTINEL",
	} {
		values := map[string]any{"metadata": []any{map[string]any{"name": "init", "cloudInitNoCloud": source}}}
		RedactHelmValues(values)
		if raw, _ := json.Marshal(values); strings.Contains(string(raw), "SENTINEL") {
			t.Errorf("%s: cloud-init survived: %s", name, raw)
		}
	}
}

func TestRedactHelmValuesUserDataKeys(t *testing.T) {
	values := map[string]any{"vm": map[string]any{"userData": "SENTINEL", "network_data": "SENTINEL", "userDataBase64": "SENTINEL", "userDataSecretRef": "keep-me", "exportNetworkData": "daily", "user-data": false}}
	RedactHelmValues(values)
	raw, _ := json.Marshal(values)
	if strings.Contains(string(raw), "SENTINEL") || !strings.Contains(string(raw), "keep-me") || !strings.Contains(string(raw), "daily") || !strings.Contains(string(raw), `"user-data":false`) {
		t.Errorf("got %s", raw)
	}
}

func TestRedactCloudInitTextKeepsOtherDocuments(t *testing.T) {
	const before, after = "\n# first\nuserData: {{ .x }}\n", " # last\nb: 2"
	got, changed := redactCloudInitText(before + "---\ncloudInitNoCloud:\n  userData: SENTINEL\n---" + after)
	if want := before + "---\ncloudInitNoCloud:\n  userData: '[REDACTED]'\n---" + after; !changed || got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRedactToolArgsCloudInit(t *testing.T) {
	for _, patch := range []string{
		`[{"op":"replace","path":"/spec/template/spec/volumes/0/cloudInitNoCloud/userData","value":"SENTINEL"}]`,
		`{"spec":{"volumes":[{"cloudInitConfigDrive":{"networkData":"SENTINEL"}}]}}`,
	} {
		args, _ := json.Marshal(map[string]any{"kind": "VirtualMachine", "patch": patch})
		if got := string(RedactToolArgs(args)); strings.Contains(got, "SENTINEL") || !strings.Contains(got, "VirtualMachine") {
			t.Errorf("got %s", got)
		}
	}
}
