package helm

import (
	"context"
	"log"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// InstalledRadarChart returns the version of the Helm chart that created
// Radar's own Deployment, from its helm.sh/chart label ("radar-1.21.5"). An
// image-only upgrade leaves the label as it was. "" means unknown.
func InstalledRadarChart(ctx context.Context, client kubernetes.Interface, namespace, deployment string) string {
	if namespace == "" || deployment == "" {
		return ""
	}
	lookupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	d, err := client.AppsV1().Deployments(namespace).Get(lookupCtx, deployment, metav1.GetOptions{})
	if err != nil {
		log.Printf("[helm] Failed to read Radar's chart version from Deployment %s/%s: %v", namespace, deployment, err)
		return ""
	}
	name, version := parseChartLabel(d.Labels["helm.sh/chart"])
	if name != "radar" {
		return ""
	}
	return version
}
