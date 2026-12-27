package server

// layer is what each With... puts around the daemon's Ops: embed it, never Ops
// itself, and what lies below stays to be found whatever is put on top.
type layer struct{ Ops }

func (l layer) under() Ops { return l.Ops }

type layered interface{ under() Ops }

// layerOf is the layer T of ops, however deep it lies; false when there is none.
func layerOf[T Ops](ops Ops) (T, bool) {
	for {
		if t, ok := ops.(T); ok {
			return t, true
		}
		l, ok := ops.(layered)
		if !ok {
			var none T
			return none, false
		}
		ops = l.under()
	}
}
