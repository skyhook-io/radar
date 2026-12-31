package redaction

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactCloudInit(t *testing.T) {
	template := `{"spec":{"volumes":[
		{"name":"a","cloudInitNoCloud":{"userData":"#cloud-config\nruncmd: [SENTINEL]","networkData":"SENTINEL","secretRef":{"name":"keep-me"}}},
		{"name":"b","cloudInitConfigDrive":{"userDataBase64":"U0VOVElORUw=","networkDataBase64":"U0VOVElORUw="}},
		{"name":"c","persistentVolumeClaim":{"claimName":"keep-me-too"}}]}}`
	for name, manifest := range map[string]string{
		"VirtualMachine": `{"apiVersion":"kubevirt.io/v1","kind":"VirtualMachine",
			"metadata":{"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"SENTINEL"}},"spec":{"template":` + template + `}}`,
		"VirtualMachineInstance": `{"apiVersion":"kubevirt.io/v1","kind":"VirtualMachineInstance",` + strings.TrimPrefix(template, "{"),
		"VirtualMachinePool":     `{"apiVersion":"pool.kubevirt.io/v1beta1","kind":"VirtualMachinePool","spec":{"virtualMachineTemplate":{"spec":{"template":` + template + `}}}}`,
		"snapshot content":       `{"apiVersion":"snapshot.kubevirt.io/v1beta1","kind":"VirtualMachineSnapshotContent","spec":{"source":{"virtualMachine":{"spec":{"template":` + template + `}}}}}`,
		"Flux Helm values":       `{"apiVersion":"helm.toolkit.fluxcd.io/v2","kind":"HelmRelease","spec":{"values":{"vm":` + template + `}}}`,
		"Argo CD Helm values":    `{"apiVersion":"argoproj.io/v1alpha1","kind":"Application","spec":{"source":{"helm":{"valuesObject":{"vm":` + template + `}}}}}`,
		"start revision":         `{"apiVersion":"apps/v1","kind":"ControllerRevision","data":{"spec":{"template":` + template + `}}}`,
		// The live object moved its cloud-init to a Secret; the applied copy hasn't.
		"old applied copy": `{"apiVersion":"kubevirt.io/v1","kind":"VirtualMachine","metadata":{"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"SENTINEL"}},
			"spec":{"template":{"spec":{"volumes":[{"cloudInitNoCloud":{"secretRef":{"name":"keep-me"}}},{"persistentVolumeClaim":{"claimName":"keep-me-too"}}]}}}}`,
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
			for _, kept := range []string{`"keep-me"`, `"keep-me-too"`} {
				if !strings.Contains(string(raw), kept) {
					t.Errorf("%s was removed: %s", kept, raw)
				}
			}
		})
	}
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
