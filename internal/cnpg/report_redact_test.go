package cnpg

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

func TestReportPodsHaveNoSecrets(t *testing.T) {
	list := corev1.PodList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "PodList"}, Items: []corev1.Pod{{
		ObjectMeta: metav1.ObjectMeta{Name: "pg-1", Annotations: map[string]string{"password": "hunter2"}},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{{Name: "postgres", Args: []string{"--password", "hunter2"}}},
			Volumes:    []corev1.Volume{{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "pg-server"}}}},
		},
		Status: corev1.PodStatus{Message: "failed with DB_PASSWORD=hunter2"},
	}}}
	out, err := yaml.Marshal(cnpgReportCleanList(list))
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	if strings.Contains(got, "hunter2") || !strings.Contains(got, "kind: PodList") || !strings.Contains(got, "secretName: pg-server") {
		t.Error(got)
	}
}
