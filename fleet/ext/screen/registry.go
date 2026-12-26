package screen

// Spec is a stand-in until agent-01's registry is merged.
type Spec struct {
	Name, Extension string
	New             func() Screen
}
