package circle

import "github.com/MelloB1989/karmax/internal/memory"

// SessionKeyFor is the key of the session under key that answers who.
func SessionKeyFor(key string, who memory.Asker) string { return key }

// SessionKeyOf is key without whom its session answers, and whether it named
// anybody but the operator.
func SessionKeyOf(key string) (string, bool) { return key, false }
