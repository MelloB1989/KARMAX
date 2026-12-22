# Changes from upstream

Upstream: https://github.com/JuliusBrussee/caveman, tag v5.1.0, commit
`35c0b3066f039a5e49f07faec2585270da15e37f`, Apache-2.0 (see LICENSE, NOTICE).
NOTICE is upstream's and lists third-party code from parts of the repository
that are not vendored here.

Vendored unchanged: `LICENSE`, `NOTICE`, `.claude-plugin/plugin.json`,
`agents/cavecrew-*.md`, `skills/cavecrew/*`, `skills/caveman/README.md`,
`src/hooks/{caveman-config,caveman-mode-tracker,caveman-parse}.js`,
`src/hooks/package.json`.

Not vendored: caveman-compress and every other skill, the engine, proxy, MCP
servers, browse, cloud/blocks code, installers, statusline scripts,
`cavecrew-model-overrides.js`, `checksums.sha256` (upstream's checksum list no
longer matches the patched hooks).

Changed upstream files:

1. `src/hooks/caveman-activate.js`
   - Removed the call to `cavecrew-model-overrides` (it rewrote the plugin's
     agent files from env vars).
   - Removed the statusline setup nudge and the copying of statusline scripts
     into `~/.claude/hooks`.
2. `src/hooks/caveman-stats.js`: the compressed-file scan covers only the
   Claude config dir, no longer the working directory.
3. `skills/caveman/SKILL.md`: added rule 8 under "When to break the rules": the
   fleet-agent skill wins on report, question, review-findings, commit and PR
   formats.

Configuration (in the image's `settings.json` `env`, not in this tree):
`CAVEMAN_DEFAULT_MODE=caveman` and `CAVEMAN_REINFORCE=1` (env wins before any
config file is read, so no repo or user config file is read), `DO_NOT_TRACK=1`.
