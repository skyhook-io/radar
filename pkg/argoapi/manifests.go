package argoapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
)

// ApplicationGeneration identifies the Application whose current source configuration
// GetManifests will render.
//
// Deprecated: Use ApplicationRenderIdentity instead, which avoids false conflicts
// when routine Argo CD status writes bump metadata.generation.
func (c *Client) ApplicationGeneration(ctx context.Context, q ApplicationQuery) (string, int64, error) {
	if q.AppName == "" {
		return "", 0, errors.New("argoapi: ApplicationGeneration requires AppName")
	}
	var out struct {
		Metadata struct {
			UID        string
			Generation int64
		}
	}
	params := url.Values{"fields": {"metadata.uid,metadata.generation"}, "appNamespace": {q.AppNamespace}}
	setNonEmpty(params, "project", q.Project)
	err := c.get(ctx, "/api/v1/applications/"+url.PathEscape(q.AppName), params, &out)
	return out.Metadata.UID, out.Metadata.Generation, err
}

// ApplicationRenderIdentity returns the Application UID and the spec fields
// that govern manifest rendering (project, source, sources, sourceHydrator,
// destination). Comparing these instead of metadata.generation avoids false
// 409 conflicts when routine Argo status writes bump generation (Argo's
// Application CRD has no /status subresource). Integer JSON numbers inside
// spec are preserved as int64 (matching Kubernetes unstructured decoding).
func (c *Client) ApplicationRenderIdentity(ctx context.Context, q ApplicationQuery) (string, map[string]any, error) {
	if q.AppName == "" {
		return "", nil, errors.New("argoapi: ApplicationRenderIdentity requires AppName")
	}
	var out struct {
		Metadata struct {
			UID string `json:"uid"`
		} `json:"metadata"`
		Spec json.RawMessage `json:"spec"`
	}
	params := url.Values{
		"fields":       {"metadata.uid,spec.project,spec.source,spec.sources,spec.sourceHydrator,spec.destination"},
		"appNamespace": {q.AppNamespace},
	}
	setNonEmpty(params, "project", q.Project)
	if err := c.get(ctx, "/api/v1/applications/"+url.PathEscape(q.AppName), params, &out); err != nil {
		return "", nil, err
	}
	spec, err := decodeJSONMapPreserveInts(out.Spec)
	if err != nil {
		return "", nil, err
	}
	return out.Metadata.UID, spec, nil
}

func decodeJSONMapPreserveInts(raw json.RawMessage) (map[string]any, error) {
	if len(bytes.TrimSpace(raw)) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	return convertJSONNumbers(m).(map[string]any), nil
}

func convertJSONNumbers(v any) any {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		if f, err := x.Float64(); err == nil {
			return f
		}
		return x.String()
	case map[string]any:
		for k, val := range x {
			x[k] = convertJSONNumbers(val)
		}
		return x
	case []any:
		for i, val := range x {
			x[i] = convertJSONNumbers(val)
		}
		return x
	default:
		return v
	}
}

// RevisionManifests reads the single-source Application's desired resources at a pinned commit.
func (c *Client) RevisionManifests(ctx context.Context, q ApplicationQuery, revision string) ([]string, error) {
	if q.AppName == "" || revision == "" {
		return nil, errors.New("argoapi: RevisionManifests requires AppName and revision")
	}
	var out *struct {
		Manifests []string
		Revision  string
	}
	params := url.Values{"revision": {revision}, "appNamespace": {q.AppNamespace}}
	setNonEmpty(params, "project", q.Project)
	if err := c.get(ctx, "/api/v1/applications/"+url.PathEscape(q.AppName)+"/manifests", params, &out); err != nil {
		return nil, err
	}
	// Current Argo concatenates repo-server results and omits the resolved
	// revision, even for single-source apps. Older versions forward it.
	// An empty successful render can omit the repeated manifests field.
	if out == nil || (out.Revision != "" && out.Revision != revision) {
		return nil, errors.New("Argo did not return the requested manifest revision")
	}
	return out.Manifests, nil
}
