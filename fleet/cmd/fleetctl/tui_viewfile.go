package main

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
