package server

import (
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/csr"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

// resourceReadResponse is a single-resource read plus what Radar derives on
// the server for kinds whose payload the UI cannot decode or should not
// re-evaluate client-side: a CertificateSigningRequest's base64 DER inside PEM,
// and single-object Sveltos drawer facts.
type resourceReadResponse struct {
	topology.ResourceWithRelationships
	CertificateSigningRequest *csr.Details           `json:"certificateSigningRequest,omitempty"`
	Sveltos                   *sveltos.ResourceFacts `json:"sveltos,omitempty"`
	// SecretValuesWithheld explains why policy blocks an explicit reveal.
	SecretValuesWithheld *secretValuesWithheld `json:"secretValuesWithheld,omitempty"`
}

func newResourceReadResponse(read topology.ResourceWithRelationships) resourceReadResponse {
	out := resourceReadResponse{ResourceWithRelationships: read}
	if u, ok := read.Resource.(*unstructured.Unstructured); ok {
		if csr.IsObject(u.Object) {
			details := csr.Describe(u.Object, time.Now())
			out.CertificateSigningRequest = &details
		}
		out.Sveltos = sveltos.DescribeObjectRedacted(u, aicontext.RedactSecrets)
	}
	return out
}
