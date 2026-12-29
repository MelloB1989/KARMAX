package hosts

import (
	"sync"
)

// tailscaleSeen is what Tailscale said last, for calls that come together.
type tailscaleSeen struct{ mu sync.Mutex }

func (b *Book) closeWay(id string) {}
