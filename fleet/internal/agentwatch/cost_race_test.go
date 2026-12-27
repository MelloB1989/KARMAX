//go:build race

package agentwatch

// The race detector makes the masking about 13 times slower: 0.24 s for a megabyte become 3 s.
const costLimitSeconds = 8
