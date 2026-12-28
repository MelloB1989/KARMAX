package runtime

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/recipes"
)

func TestALoopMayNotBeNamedCorrection(t *testing.T) {
	rt := runtimeWithScheduler(t)
	rt.applyRecipes(context.Background(), []recipes.Loaded{loadedRecipe("correction", "0 9 * * *"), loadedRecipe("digest", "0 9 * * *")})
	if scheduled(rt, "recipe:correction") || !scheduled(rt, "recipe:digest") {
		t.Errorf("correction %v, digest %v", scheduled(rt, "recipe:correction"), scheduled(rt, "recipe:digest"))
	}
}
