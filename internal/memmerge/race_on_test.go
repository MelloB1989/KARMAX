//go:build race

package memmerge

// raceOn: the race detector makes a calculation many times slower.
const raceOn = true
