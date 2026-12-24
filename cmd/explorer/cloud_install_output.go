package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/skyhook-io/radar/internal/cliui"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/cloudinstall"
	"github.com/skyhook-io/radar/internal/helm"
)

// cloudCommandTarget keeps copy-paste follow-up commands on the same cluster
// the installer inspected — shared with the Cloud install flow's status API so
// the two presenters render identical recovery commands.
type cloudCommandTarget = cloudinstall.CommandTarget

func printPreparedInstallPlan(w io.Writer, prepared *cloudinstall.PreparedProvision, enableCloudFeatures bool) {
	fmt.Fprintln(w, cliui.New(w).Bold("Plan:"))
	fmt.Fprintf(w, "  Kubernetes target: namespace %q, Helm release %q\n", prepared.Namespace(), prepared.ReleaseName())
	if prepared.Mode() == cloudinstall.ProvisionFresh {
		fmt.Fprintln(w, "  Action: install a new connected Radar release")
		fmt.Fprintf(w, "  Stable target: chart %s, Radar %s\n", prepared.ChartVersion(), prepared.AppVersion())
		fmt.Fprintln(w, "  Cloud feature RBAC: enabled for Helm, port-forward, and metrics")
		fmt.Fprintf(w, "  Secrets: %s\n", secretsPlan(""))
	} else {
		current := prepared.CurrentValues()
		fmt.Fprintln(w, "  Action: atomically upgrade and connect the existing native Helm release")
		fmt.Fprintf(w, "  Chart: %s -> %s\n", prepared.CurrentChartVersion(), prepared.ChartVersion())
		fmt.Fprintf(w, "  Radar image: %s -> %s\n", current.EffectiveImageTag, prepared.AppVersion())
		if current.ImageTag != "" {
			fmt.Fprintf(w, "  Pinned image.tag %q will be cleared so the selected chart's stable Radar %s runs. Use --chart-version to choose a different stable target.\n",
				current.ImageTag, prepared.AppVersion())
		}
		if current.ImageRepository != "" {
			fmt.Fprintf(w, "  Image repository %q is preserved.\n", current.ImageRepository)
		}
		if enableCloudFeatures {
			fmt.Fprintln(w, "  Cloud feature RBAC: explicitly enable Helm, port-forward, and metrics")
		} else {
			fmt.Fprintln(w, "  Cloud feature RBAC: preserve the existing release's Helm/port-forward/metrics settings")
		}
		if line := retainedExecPlan(cloudinstall.RetainsServiceAccountExec(current)); line != "" {
			fmt.Fprintln(w, "  "+line)
		}
		fmt.Fprintf(w, "  Secrets: %s\n", secretsPlan(current.SecretAccess))
		fmt.Fprintf(w, "  Failure rollback: Helm atomic rollback to the pre-adoption release (currently revision %d)\n", prepared.CurrentRevision())
	}
	if line := namespaceProtectionPlan(prepared.ProtectsNamespace(), prepared.NamespaceProtectionDisabled(), prepared.Namespace()); line != "" {
		fmt.Fprintf(w, "  Namespace protection: %s\n", line)
	}
	fmt.Fprintf(w, "  Future one-click agent upgrades: %s\n", selfUpgradePlan(prepared.SelfUpgradeDisabled(), prepared.SelfUpgradeOffReason()))
	fmt.Fprintln(w)
}

// secretsPlan is the plan's Secrets line for the release's rbac.secretAccess.
// A connected Radar reads Secrets under the default, whatever rbac.secrets
// says, so the plan names the setting that limits it.
func secretsPlan(secretAccess string) string {
	switch secretAccess {
	case "none":
		return "none collected (the release sets rbac.secretAccess: none)"
	case "manual":
		return "read only where you grant Radar access yourself (the release sets rbac.secretAccess: manual)"
	}
	return "read wherever the chart's RBAC grants it, cluster-wide by default, and each person sees only the ones their own access allows; rbac.secretAccess none or manual limits Radar's reads (chart 1.23.0 and later)"
}

// retainedExecPlan is the plan's line for a release that already grants
// Radar's ServiceAccount pods/exec: adoption keeps the release's values, and
// once connected nothing uses that grant.
func retainedExecPlan(retained bool) string {
	if !retained {
		return ""
	}
	return "Radar's own pod exec: the release's rbac.podExec: true is kept. Once connected, shells run as each signed-in person, so set rbac.podExec=false to drop the chart's exec rule for Radar"
}

// namespaceProtectionPlan is the plan's namespace protection line, or "" when
// neither the chart nor the operator says anything about it.
func namespaceProtectionPlan(on, disabledByFlag bool, namespace string) string {
	switch {
	case on:
		return fmt.Sprintf("on. People using Radar, owners included, can't change anything or read Secrets in %q through it; kubectl, Helm and GitOps still work (opt out with --no-namespace-protection)", namespace)
	case disabledByFlag:
		return "off, by --no-namespace-protection"
	}
	return ""
}

// selfUpgradePlan is the plan's self-upgrade line. offReason is the existing
// release's setting that kept it off by default.
func selfUpgradePlan(disabled bool, offReason string) string {
	switch {
	case offReason == "rbac.create: false":
		// The chart then renders no RBAC at all, so whether Radar can patch
		// its Deployment is up to the RBAC the operator manages.
		return "not granted by the chart, because the existing release sets rbac.create: false; your own RBAC decides whether Radar can patch its Deployment"
	case offReason != "":
		return "disabled because the existing release sets " + offReason
	case disabled:
		return "disabled by --no-self-upgrade"
	}
	return "enabled for organization owners; no upgrade runs automatically (opt out with --no-self-upgrade)"
}

func printGitOpsInstallPlan(w io.Writer, plan cloudInstallPlan, target helm.PreparedChartSummary, enableCloudFeatures, disableNamespaceProtection bool) {
	fmt.Fprintln(w, cliui.New(w).Bold("Plan:"))
	fmt.Fprintf(w, "  Kubernetes target: namespace %q, Helm release %q, Deployment %q\n",
		plan.Namespace, plan.Release, plan.Target.DeploymentName)
	fmt.Fprintln(w, "  Action: generate a source-of-truth handoff; do not mutate the live controller or workload")
	fmt.Fprintf(w, "  Current chart signal: %s\n", unknownCloudValue(plan.Target.Chart))
	fmt.Fprintf(w, "  Current image: %s\n", unknownCloudValue(plan.Target.Runtime.Image))
	fmt.Fprintf(w, "  Stable target: chart %s, Radar %s\n", target.ChartVersion, target.AppVersion)
	if enableCloudFeatures {
		fmt.Fprintln(w, "  Cloud feature RBAC: the merge fragment will explicitly enable Helm, port-forward, and metrics")
	} else {
		fmt.Fprintln(w, "  Cloud feature RBAC: omitted from the merge fragment so existing settings stay unchanged")
	}
	fmt.Fprintln(w, "  Secrets: with the chart's RBAC, read cluster-wide by default unless rbac.secretAccess is none or manual (chart 1.23.0 and later); each person sees only the ones their own access allows")
	if disableNamespaceProtection {
		fmt.Fprintln(w, "  Namespace protection: the merge fragment will turn it off, by --no-namespace-protection")
	} else {
		fmt.Fprintf(w, "  Namespace protection: with chart 1.25.0 and later, on unless your source sets namespaceProtection.enabled. People using Radar, owners included, can't change anything or read Secrets in %q through it (opt out with --no-namespace-protection)\n", plan.Namespace)
	}
	fmt.Fprintln(w, "  Future one-click agent upgrades: disabled because live image patches would drift from Git")
	fmt.Fprintln(w)
}

func unknownCloudValue(value string) string {
	if strings.TrimSpace(value) == "" {
		return "unknown"
	}
	return value
}

func printCloudPermissionFailure(
	w io.Writer,
	pf cloudinstall.PreflightResult,
	contextName, hubURL string,
	prepared *cloudinstall.PreparedProvision,
	clusterName string,
) {
	marker := cliui.New(w).Marker(cliui.Failure)
	cause := pf.Cause()
	switch cause {
	case cloudinstall.BlockCausePermissions:
		fmt.Fprintf(w, "%s Your Kubernetes identity can't do this install.\n", marker)
	case cloudinstall.BlockCauseVerification:
		fmt.Fprintf(w, "%s This version of Radar can't install this chart version from here.\n", marker)
	default:
		fmt.Fprintf(w, "%s The cluster blocked part of this install.\n", marker)
	}
	operation := "a fresh Helm install of"
	if prepared.Mode() == cloudinstall.ProvisionAdopt {
		operation = "a Helm upgrade of your existing"
	}
	fmt.Fprintf(w, "\nWhat Radar tried: %s release %q in namespace %q (chart %s) with the Cloud connection enabled, dry-run against the cluster as your kubeconfig identity. Nothing was changed.\n",
		operation, prepared.ReleaseName(), prepared.Namespace(), prepared.ChartVersion())
	fmt.Fprintln(w, "\nWhy it stopped:")
	switch cause {
	case cloudinstall.BlockCausePermissions:
		fmt.Fprintln(w, "  The dry run was refused because your credentials lack permissions the install needs. Anyone with them can complete this exact install.")
	case cloudinstall.BlockCauseVerification:
		fmt.Fprintln(w, "  The chart renders something this Radar build can't check before applying, so it refuses rather than install it unseen. A limitation of this Radar, not of your cluster or your access.")
	default:
		fmt.Fprintln(w, "  The cluster itself refused: something already there conflicts with the install, or a policy rejects it. More permission would not change that.")
	}
	for _, detail := range pf.Blocking {
		fmt.Fprintf(w, "  • %s\n", detail)
	}
	fmt.Fprintln(w, "\nWhat to do:")
	fmt.Fprintln(w, "  Have a cluster admin get the install command from Radar Cloud's install page — pick Helm, Argo CD or Flux, whatever this cluster normally uses; it shows exactly what it changes first —")
	fmt.Fprintf(w, "  or run `radar cloud install` against this cluster (your context %q; theirs may be named differently).\n", contextName)
	if cause == cloudinstall.BlockCauseVerification {
		// This binary's preflight would meet the same marker for them too.
		fmt.Fprintln(w, "  Prefer the install page here: it installs the same chart with Helm directly.")
	}
	fmt.Fprintf(w, "  Preserve Hub %q, namespace %q, Helm release %q, Radar cluster name %q, and chart target %q.\n",
		hubURL, prepared.Namespace(), prepared.ReleaseName(), clusterName, prepared.ChartVersion())
}

func printCloudPermissionAdvisories(w io.Writer, pf cloudinstall.PreflightResult) {
	if len(pf.Advisory) == 0 {
		return
	}
	style := cliui.New(w)
	fmt.Fprintf(w, "%s %s\n", style.Marker(cliui.Attention), style.Tone(cliui.Attention, "Preflight notes:"))
	for _, detail := range pf.Advisory {
		fmt.Fprintf(w, "  • %s\n", detail)
	}
	fmt.Fprintln(w)
}

func printApprovedGitOpsHandoff(
	w io.Writer,
	plan cloudInstallPlan,
	target helm.PreparedChartSummary,
	cloudURL, clusterID, token string,
	enableCloudFeatures, disableNamespaceProtection bool,
) error {
	handoff, err := buildGitOpsHandoff(plan, target, cloudURL, clusterID, enableCloudFeatures, disableNamespaceProtection)
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "\n  %s Approved. No live Kubernetes resource was changed.\n", cliui.New(w).Marker(cliui.Success))
	fmt.Fprintln(w)
	fmt.Fprintln(w, handoff.Guidance)
	fmt.Fprintln(w, "\nOne-time connection token (store it through your existing secret-management workflow; never place it in Helm values or Git):")
	fmt.Fprintf(w, "  %s\n", token)
	fmt.Fprintln(w, "Set RADAR_CLOUD_TOKEN in your shell without putting it in shell history, then run the manifest-generation command shown above.")
	return nil
}

func buildGitOpsHandoff(
	plan cloudInstallPlan,
	target helm.PreparedChartSummary,
	cloudURL, clusterID string,
	enableCloudFeatures, disableNamespaceProtection bool,
) (cloudinstall.GitOpsHandoff, error) {
	if plan.Target == nil {
		return cloudinstall.GitOpsHandoff{}, errors.New("verified GitOps target is missing")
	}
	handoff, err := cloudinstall.BuildGitOpsHandoff(cloudinstall.GitOpsHandoffConfig{
		Target:    *plan.Target,
		CloudURL:  cloudURL,
		ClusterID: clusterID,
		Current: cloudinstall.GitOpsVersionSummary{
			Chart: plan.Target.Chart,
			App:   plan.Target.Runtime.Image,
		},
		TargetVersion: cloudinstall.GitOpsVersionSummary{
			Chart: target.ChartVersion,
			App:   target.AppVersion,
		},
		EnableCloudFeatures:        enableCloudFeatures,
		DisableNamespaceProtection: disableNamespaceProtection,
	})
	if err != nil {
		return cloudinstall.GitOpsHandoff{}, err
	}
	return handoff, nil
}

func printGitOpsHandoffFailure(w io.Writer, err error, clusterID, clusterURL string) {
	fmt.Fprintf(w, "\n%s Could not generate the source-of-truth handoff for Hub cluster %q: %v.\n", cliui.New(w).Marker(cliui.Failure), clusterID, err)
	fmt.Fprintln(w, "The Hub approval already created this cluster, but no live Kubernetes resource was changed and no GitOps instructions or token Secret were generated.")
	fmt.Fprintln(w, "Do not rerun `radar cloud install`, because that would create another pending cluster.")
	fmt.Fprintln(w, "The credentials from this attempt were not handed off and cannot be recovered after this command exits.")
	fmt.Fprintln(w, "An organization owner can open this cluster and choose Resume install to rotate credentials and generate a fresh command, or delete it before deliberately starting over:")
	fmt.Fprintf(w, "  %s\n", clusterURL)
}

func printGitOpsPendingHandoff(w io.Writer, err error, clusterID, clusterURL string) {
	reason := err.Error()
	switch {
	case errors.Is(err, cloud.ErrConnectConsumptionTimeout):
		reason = "the five-minute convenience wait elapsed"
	case errors.Is(err, cloud.ErrConnectPickupExpired):
		reason = "the approval pickup window ended before the reconciled agent connected"
	case errors.Is(err, context.Canceled):
		reason = "the local wait was canceled"
	}
	fmt.Fprintf(w, "\n%s GitOps handoff generated for Hub cluster %q, but its in-cluster connection was not confirmed: %s.\n", cliui.New(w).Marker(cliui.Attention), clusterID, reason)
	fmt.Fprintln(w, "The configuration handoff is ready. Commit the generated configuration and token Secret through the source of truth; the existing Hub cluster remains the one to connect.")
	fmt.Fprintln(w, "Do not rerun `radar cloud install`, because that would create another pending cluster.")
	fmt.Fprintf(w, "Open or recover this cluster in Radar: %s\n", clusterURL)
}

func printAdoptionRollbackGuidance(w io.Writer, recovery cloudProvisionRecovery, clusterURL string, target cloudCommandTarget) {
	g := cloudinstall.AdoptionRollbackGuidance(recovery, clusterURL, target)
	fmt.Fprintf(w, "  %s\n", g.Summary)
	for i, step := range g.Inspect {
		fmt.Fprintf(w, "    %d. %s\n", i+1, step)
	}
	for _, line := range g.Lines {
		fmt.Fprintf(w, "  %s\n", line)
	}
	if g.ClusterURL != "" {
		fmt.Fprintf(w, "  Open: %s\n", g.ClusterURL)
	}
}
