# Caveman plugin in the fleet image

Upstream: https://github.com/JuliusBrussee/caveman, v5.1.0, Apache-2.0. It is the
pinned submodule `fleet/third_party/caveman`, and nothing inside it is edited.
The Dockerfile assembles `/opt/fleet/plugins/fleet-tools/caveman/` at image
build from the submodule plus the files in this directory.

Ours (this directory): `.claude-plugin/plugin.json` (upstream's hooks, with a
fleet description), this file.

Taken from the submodule: `src/hooks/{caveman-activate,caveman-config,
caveman-mode-tracker,caveman-parse,caveman-stats}.js` and `package.json`,
`skills/caveman`, `skills/megacave`, `skills/cavecrew`, `agents/cavecrew-*.md`, `LICENSE`, `NOTICE`
(upstream's NOTICE also names third-party code from parts not copied here).

Left out: every other skill (caveman-compress sends files to a provider), the
engine, proxy, MCP, browse, cloud code, installers, statusline scripts,
`cavecrew-model-overrides.js`, `checksums.sha256`.

Hooks kept (all local): SessionStart and SubagentStart (`caveman-activate.js`),
UserPromptSubmit (`caveman-mode-tracker.js`), SessionEnd
(`caveman-stats.js --record`).

Safety is by configuration, not by patching (`settings.json` `env`):
- `CAVEMAN_DEFAULT_MODE=megacave` (operator, 2026-12-22; `off` where fleet.yaml says
  `voice: english`), `CAVEMAN_REINFORCE=1`: env is read before any
  config file, so no repo or user config file is read.
- `CAVEMAN_*_MODEL` variables are never set, so the model-override code, the
  only thing that writes plugin files, does nothing.
- The statusline nudge fires only when `settings.json` has no `statusLine`; the
  image sets one.
- `DO_NOT_TRACK=1`.

Precedence: upstream's SKILL.md is unedited. Its "When to break the rules"
already exempts persisted text and questions; the fleet-agent skill's formats
(reports, review findings) win over caveman and cavecrew output formats.
