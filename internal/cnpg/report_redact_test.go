package cnpg

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	integration "github.com/skyhook-io/radar/internal/integration"
)

// What every file of a report goes through.
func TestReportFilesHaveNoSecrets(t *testing.T) {
	pods := corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{{
		ObjectMeta: metav1.ObjectMeta{Name: "pg-1", Annotations: map[string]string{"password": "hunter2"}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "postgres", Args: []string{"--password", "hunter2"}}},
			Volumes:    []corev1.Volume{{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "pg-server"}}}},
		},
		Status: corev1.PodStatus{Message: "failed with DB_PASSWORD=hunter2"},
	}}}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	index := CNPGReportIndex{}
	b := &cnpgReportBuilder{z: &reportZip{zw: zw, root: "r", limit: reportTotalCap}, index: &index}
	b.write(CNPGReportItem{Item: "Pods"}, "pods.yaml", pods, 1)
	b.readJSON("Storage", "storage.json", map[string]any{"resize": "cannot reach postgres://app:hunter2@db/shop", "volumes": 2}, nil)
	b.readJSON("Runtime", "runtime.json", nil, io.ErrUnexpectedEOF)
	b.record(CNPGReportItem{Item: "Operator", ReadSource: integration.ReadSource{Reason: "cannot reach postgres://app:hunter2@db/shop"}})
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	z, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for _, f := range z.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(&got, r)
	}
	for _, item := range index.Contents {
		got.WriteString(item.Reason)
	}
	for _, want := range []string{"kind: PodList", "secretName: pg-server", `"volumes": 2`, "cannot reach postgres://app:"} {
		if !strings.Contains(got.String(), want) {
			t.Errorf("%q is missing", want)
		}
	}
	if strings.Contains(got.String(), "hunter2") {
		t.Error(got.String())
	}
}
