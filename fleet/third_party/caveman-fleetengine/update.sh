#!/usr/bin/env bash
# Re-pin the caveman submodule to a release tag and point this module at it:
#   fleet/third_party/caveman-fleetengine/update.sh v5.2.0
# Then build and test fleetctl (go test ./cmd/fleetctl/ from fleet/), fix this
# shim where caveman's internal API moved, and commit the submodule, both
# go.mod/go.sum pairs and fleetengine.Version together.
set -euo pipefail
tag=${1:?usage: update.sh <tag>}
here=$(cd "$(dirname "$0")" && pwd)
sub=$here/../caveman
git -C "$sub" fetch --depth 1 origin "refs/tags/$tag:refs/tags/$tag"
git -C "$sub" checkout --quiet "refs/tags/$tag^{commit}"
sha=$(git -C "$sub" rev-parse HEAD)
when=$(TZ=UTC git -C "$sub" log -1 --format=%cd --date=format-local:%Y%m%d%H%M%S)
pseudo=v0.0.0-$when-${sha:0:12}
(cd "$here" && go mod edit -require="github.com/JuliusBrussee/caveman@$pseudo" && go mod tidy)
(cd "$here/../.." && go mod edit -require="github.com/JuliusBrussee/caveman@$pseudo" && go mod tidy)
echo "caveman $tag = $sha ($pseudo); now set fleetengine.Version to $tag"
