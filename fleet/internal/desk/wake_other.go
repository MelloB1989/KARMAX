//go:build !linux && !darwin

package desk

import "context"

// wake is linux's and darwin's alone: elsewhere the list is looked at every SnapEvery.
func (m *Manager) wake(ctx context.Context) {}
