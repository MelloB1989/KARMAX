#!/usr/bin/env bash
# Installs the example's packages with npm, from the lockfile when there is one.
set -euo pipefail

cd "$EXAMPLE"
if [ -f package-lock.json ]; then
  npm ci --no-audit --no-fund
else
  npm install --no-audit --no-fund
fi
