package config

import "strings"

// BuiltInModel is what an agent runs when nothing names a model: the best its models: list allows, opus before sonnet
// before the list's first. fleetd and the FLEET_MODEL that agent-run starts a session on both take it from here.
func BuiltInModel(models []string) string {
	for _, fam := range []string{"opus", "sonnet"} {
		found := ""
		for _, m := range models {
			switch m = strings.ToLower(m); {
			case m == fam:
				return fam
			case found == "" && strings.Contains(m, fam):
				found = m
			}
		}
		if found != "" {
			return found
		}
	}
	if len(models) > 0 {
		return strings.ToLower(models[0])
	}
	return "sonnet" // what an empty list means (Parse)
}
