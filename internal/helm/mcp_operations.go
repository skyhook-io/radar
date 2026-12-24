package helm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"

	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"helm.sh/helm/v3/pkg/action"
)

// InstallFreshAsUser refuses all existing release history and requires a locally
// configured source. Unlike the UI's recovery workflow, an agent's install never
// implicitly upgrades or replaces a failed/uninstalled release.
func (c *Client) InstallFreshAsUser(ctx context.Context, req *InstallRequest, user *pkgauth.User) (*HelmRelease, error) {
	cfg, err := c.actionConfigForRequest(ctx, req.Namespace, user)
	if err != nil {
		return nil, err
	}
	return c.installFreshWith(cfg, req)
}

// validateOverrideReplacement prevents a partial override from replacing a
// container whose current contents are hidden from an MCP client. Maps merge,
// but Helm replaces lists and null/type-changing values as whole units.
func validateOverrideReplacement(stored, overrides map[string]any) error {
	encoded, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	var whole, redacted map[string]any
	if err := json.Unmarshal(encoded, &whole); err != nil {
		return err
	}
	if err := json.Unmarshal(encoded, &redacted); err != nil {
		return err
	}
	aicontext.RedactHelmValues(redacted)
	var check func(old, shown, next any) error
	check = func(old, shown, next any) error {
		oldMap, oldIsMap := old.(map[string]any)
		shownMap, _ := shown.(map[string]any)
		nextMap, nextIsMap := next.(map[string]any)
		if oldIsMap && nextIsMap {
			for key, value := range nextMap {
				if err := check(oldMap[key], shownMap[key], value); err != nil {
					return err
				}
			}
			return nil
		}
		_, oldIsList := old.([]any)
		if (oldIsMap || oldIsList) && !reflect.DeepEqual(old, shown) {
			return fmt.Errorf("override would replace a list or object containing hidden credentials; omit that container, or ask the user for the complete configuration of all overrides, hidden values included, and pass it with replace_values=true, which drops every override it omits")
		}
		return nil
	}
	return check(whole, redacted, overrides)
}

// configuredInstallSource resolves an install's repository to a source Radar's
// configuration owner configured, before anything is fetched.
func (c *Client) configuredInstallSource(req *InstallRequest) (ChartSourceCandidate, error) {
	const notConfigured = "chart source is not configured: ask the Radar configuration owner to configure it (operator-managed installations use startup Helm configuration)"
	source, err := c.installChartSource(req)
	if errors.Is(err, errInvalidRepositoryRequest) {
		// Not echoed: the caller's repository string can carry credentials.
		return ChartSourceCandidate{}, fmt.Errorf("%s: %w: no configured repository has that name", notConfigured, errInvalidRepositoryRequest)
	}
	if err != nil {
		return ChartSourceCandidate{}, err
	}
	if source == nil {
		return ChartSourceCandidate{}, fmt.Errorf("install requires a configured, credential-free chart source")
	}
	selected, err := c.exactConfiguredSource(*source, req.ChartName)
	if err != nil {
		return selected, fmt.Errorf("%s: %w", notConfigured, err)
	}
	return selected, nil
}

func (c *Client) installFreshWith(cfg *action.Configuration, req *InstallRequest) (result *HelmRelease, err error) {
	started := false
	defer func() {
		if err != nil && !started {
			err = &OperationPreflightError{Err: err}
		}
	}()

	if err := freshInstallCheck(cfg, req.ReleaseName, req.Namespace); err != nil {
		return nil, err
	}
	selected, err := c.configuredInstallSource(req)
	if err != nil {
		return nil, err
	}
	// Reuse fresh authenticated index loading and exact metadata/dependency checks.
	// A mounted repository config needs no warmed local index cache.
	loaded, _, err := c.loadSourceChart(cfg, selected, req.ChartName, req.Version)
	if err != nil {
		return nil, err
	}
	if err := freshInstallCheck(cfg, req.ReleaseName, req.Namespace); err != nil {
		return nil, err
	}
	req.resolvedSource = &selected
	started = true
	rel, err := runInstallOrUpgrade(cfg, req, loaded, installFresh)
	if err != nil {
		return nil, fmt.Errorf("install failed: %w", err)
	}
	return installedHelmRelease(rel), nil
}
