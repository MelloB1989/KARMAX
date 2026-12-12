//go:build !linux

package desk

import "context"

// wake is linux's alone: elsewhere the list is looked at every SnapEvery.
func (m *Manager) wake(ctx context.Context) {}
