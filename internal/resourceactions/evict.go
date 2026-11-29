package resourceactions

import (
	"context"
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func init() {
	registerEngineActions(registerPodEvictAction)
}

type podEvictDetail struct {
	NodeName            string                         `json:"nodeName,omitempty"`
	Phase               corev1.PodPhase                `json:"phase,omitempty"`
	Controller          *k8score.PodEvictionController `json:"controller,omitempty"`
	RecreatedOnSameNode bool                           `json:"recreatedOnSameNode,omitempty"`
	BypassesPDB         bool                           `json:"bypassesPdb,omitempty"`
	PDBChecked          bool                           `json:"pdbChecked"`
	MatchingPDBs        []string                       `json:"matchingPdbs,omitempty"`
	PDBMayBlock         bool                           `json:"pdbMayBlock,omitempty"`
	BlockingPDB         string                         `json:"blockingPdb,omitempty"`
	PDBReason           string                         `json:"pdbReason,omitempty"`
}

func registerPodEvictAction(e *Engine) error {
	key := ActionKey{Group: "", Kind: "Pod", Action: "evict"}
	id := key.ID()

	def := ActionDefinition{
		Key:              key,
		ActionVersion:    1,
		Family:           FamilyPodEvict,
		Scope:            pkgactions.ScopeNamespaced,
		Observe:          false,
		NeedsTypedClient: true,
		ParametersSchema: pkgactions.EmptyParametersSchema,
		PreviewPermissions: []Permission{
			{Group: "", Resource: "pods", Verb: "get"},
		},
		ExecutePermissions: []Permission{
			{Group: "", Resource: "pods", Subresource: "eviction", Verb: "create"},
		},
		ValidateGuard: func(pre pkgactions.Precondition) error {
			if pre.Strategy != pkgactions.PreconditionUIDOnly {
				return fmt.Errorf("%s requires %q precondition strategy", id, pkgactions.PreconditionUIDOnly)
			}
			return nil
		},
	}

	def.Prepare = func(ctx context.Context, call ActionCall, _ any) (*PreparedAction, error) {
		targetDesc := fmt.Sprintf("Pod %s/%s", call.Target.Namespace, call.Target.Name)
		pod, err := call.TypedClient.CoreV1().Pods(call.Target.Namespace).Get(ctx, call.Target.Name, metav1.GetOptions{})
		if err != nil {
			return nil, ClassifyReadError(err, targetDesc)
		}
		uid := string(pod.UID)
		if call.ExpectedUID != "" && uid != call.ExpectedUID {
			return nil, ErrTargetReplaced(targetDesc + " was replaced after preview")
		}
		if uid == "" {
			return nil, ErrActionNotApplicable(targetDesc+" has no metadata.uid", nil)
		}

		// Best-effort PDB lookup as the caller: 403 or list failure degrades to
		// pdbChecked:false + warning rather than failing preview or switching identities.
		var pdbs []policyv1.PodDisruptionBudget
		if pdbList, pdbErr := call.TypedClient.PolicyV1().PodDisruptionBudgets(call.Target.Namespace).List(ctx, metav1.ListOptions{}); pdbErr == nil && pdbList != nil {
			pdbs = pdbList.Items
			if pdbs == nil {
				pdbs = []policyv1.PodDisruptionBudget{}
			}
		}

		assessment := k8score.AssessPodEviction(*pod, pdbs)
		if !assessment.Allowed {
			return nil, ErrActionNotApplicable(assessment.Reason, nil)
		}

		warnings := buildPodEvictionWarnings(assessment)
		objRef := pkgactions.ObjectRef{
			APIVersion: "v1",
			Kind:       "Pod",
			Namespace:  pod.Namespace,
			Name:       pod.Name,
			UID:        uid,
		}
		inputs := map[string]any{}
		if assessment.Controller != nil {
			inputs["controllerKind"] = assessment.Controller.Kind
			inputs["controllerName"] = assessment.Controller.Name
			inputs["controllerUid"] = string(assessment.Controller.UID)
		}

		return &PreparedAction{
			Target: pkgactions.ResolvedTarget{
				Namespace:  pod.Namespace,
				Name:       pod.Name,
				UID:        uid,
				APIVersion: "v1",
			},
			Summary: fmt.Sprintf("Evict Pod %s/%s (%s)", pod.Namespace, pod.Name, assessment.Reason),
			Changes: []pkgactions.Change{{
				Object:     objRef,
				ChangeType: pkgactions.ChangeTypeEvict,
				Deltas:     []pkgactions.Delta{},
			}},
			Warnings: warnings,
			Detail: podEvictDetail{
				NodeName:            assessment.NodeName,
				Phase:               assessment.Phase,
				Controller:          assessment.Controller,
				RecreatedOnSameNode: assessment.RecreatedOnSameNode,
				BypassesPDB:         assessment.BypassesPDB,
				PDBChecked:          assessment.PDBChecked,
				MatchingPDBs:        assessment.MatchingPDBs,
				PDBMayBlock:         assessment.PDBMayBlock,
				BlockingPDB:         assessment.BlockingPDB,
				PDBReason:           assessment.PDBReason,
			},
			Preconditions: []pkgactions.Precondition{{
				Object:   objRef,
				Strategy: pkgactions.PreconditionUIDOnly,
				UID:      uid,
			}},
			DigestInput: pkgactions.DigestInput{
				Version:       pkgactions.ContractVersion,
				ActionID:      id,
				ActionVersion: def.ActionVersion,
				Target: pkgactions.DigestTarget{
					Group:      "",
					Kind:       "Pod",
					Namespace:  pod.Namespace,
					Name:       pod.Name,
					UID:        uid,
					APIVersion: "v1",
				},
				Parameters: map[string]any{},
				Changes: []pkgactions.DigestChange{{
					Object: pkgactions.DigestObject{
						APIVersion: "v1",
						Kind:       "Pod",
						Namespace:  pod.Namespace,
						Name:       pod.Name,
						UID:        uid,
					},
					ChangeType: pkgactions.ChangeTypeEvict,
					Deltas:     []pkgactions.DigestDelta{},
				}},
				Inputs: inputs,
			},
			Noop: false,
		}, nil
	}

	def.Dispatch = func(ctx context.Context, call ActionCall, _ *PreparedAction, fp pkgactions.FromPreview, _ string) (*ExecuteResult, error) {
		pre := fp.Preconditions[0]
		targetDesc := fmt.Sprintf("Pod %s/%s", call.Target.Namespace, call.Target.Name)
		_, err := k8score.EvictPodOnce(ctx, call.TypedClient, k8score.PodEvictionRequest{
			Namespace: call.Target.Namespace,
			Name:      call.Target.Name,
			UID:       types.UID(pre.UID),
		})
		if err != nil {
			// Kubernetes eviction may update PDB status before returning a
			// conflict or rejection; report dispatch:unknown with no automatic retry
			// for every error after dispatch.
			return nil, ErrDispatchUnknown("eviction request for "+targetDesc+" did not return an accepted confirmation; inspect the Pod and PDB before retrying", err)
		}
		return &ExecuteResult{
			HTTPStatus: http.StatusAccepted,
			Outcome:    pkgactions.OutcomeAccepted,
			AuditState: "accepted",
		}, nil
	}

	return e.Register(def)
}

func buildPodEvictionWarnings(a k8score.PodEvictionAssessment) []pkgactions.Warning {
	var out []pkgactions.Warning
	if a.PDBMayBlock {
		msg := "a matching PodDisruptionBudget may block eviction"
		if a.BlockingPDB != "" && a.PDBReason != "" {
			msg = fmt.Sprintf("PodDisruptionBudget %s may block eviction: %s", a.BlockingPDB, a.PDBReason)
		}
		out = append(out, pkgactions.Warning{
			Code:     "pdb_may_block",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  msg,
		})
	}
	if !a.BypassesPDB && !a.PDBChecked {
		out = append(out, pkgactions.Warning{
			Code:     "pdb_unchecked",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  "PodDisruptionBudgets could not be read; Kubernetes will still enforce PDBs at eviction time",
		})
	}
	if a.BypassesPDB {
		out = append(out, pkgactions.Warning{
			Code:     "bypasses_pdb",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  "Kubernetes eviction bypasses PodDisruptionBudgets for Pending pods",
		})
	}
	if a.RecreatedOnSameNode {
		out = append(out, pkgactions.Warning{
			Code:     "recreated_on_same_node",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  "this DaemonSet Pod will be replaced on the same node",
		})
	}
	if a.Controller != nil && a.Controller.Kind == "Job" {
		out = append(out, pkgactions.Warning{
			Code:     "job_pod_eviction",
			Severity: pkgactions.WarningSeverityWarn,
			Message:  "evicting a Job Pod can count against backoffLimit and cause the Job to fail",
		})
	}
	return out
}
