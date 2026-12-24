//go:build !unix

package comms

// processExists cannot tell here, so a run is taken to live until its entry
// lapses.
func processExists(int) bool { return true }
