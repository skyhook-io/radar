package server

import (
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/csr"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

// A single-resource read can carry facts derived from the same authorized object.
type resourceReadResponse struct {
	topology.ResourceWithRelationships
	Sveltos                   *sveltos.ResourceFacts `json:"sveltos,omitempty"`
	CertificateSigningRequest *csr.Details           `json:"certificateSigningRequest,omitempty"`
	// SecretValuesWithheld explains why policy blocks an explicit reveal.
	SecretValuesWithheld *secretValuesWithheld `json:"secretValuesWithheld,omitempty"`
}

func newResourceReadResponse(read topology.ResourceWithRelationships) resourceReadResponse {
	out := resourceReadResponse{ResourceWithRelationships: read}
	if u, ok := read.Resource.(*unstructured.Unstructured); ok {
		out.Sveltos = sveltos.DescribeObject(u)
		if csr.IsObject(u.Object) {
			details := csr.Describe(u.Object, time.Now())
			out.CertificateSigningRequest = &details
		}
	}
	return out
}
