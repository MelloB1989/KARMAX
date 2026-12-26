package fleetctl

import (
	"context"
	"net/url"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

var _ fleetapi.ViewFileClient = (*apiClient)(nil)

// ViewFile reads a view's file: source on fleetd's machine.
func (a *apiClient) ViewFile(ctx context.Context, project, path string) (*fleetapi.ViewFile, error) {
	var out fleetapi.ViewFile
	v := url.Values{"project": {project}, "path": {path}}
	if err := a.do(ctx, "GET", fleetapi.PathViewFile+"?"+v.Encode(), nil, &out, projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}

var _ fleetapi.ViewRunClient = (*apiClient)(nil)

// ViewRun runs a view's command through fleetd, which runs it on its
// machine once the operator approved it.
func (a *apiClient) ViewRun(ctx context.Context, r fleetapi.ViewRun) (*fleetapi.ViewRunResult, error) {
	var out fleetapi.ViewRunResult
	if err := a.do(ctx, "POST", fleetapi.PathViewRun, r, &out, fleetapi.ViewRunMax+projectTimeout); err != nil {
		return nil, err
	}
	return &out, nil
}
