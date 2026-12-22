package cleanup

// ContainerGit is git in an agent's own container: the agent's to run, as
// sgit. It, and wt, which runs git, read no hooks, fsmonitor, untracked
// cache or signature checks from a repository's config, and see every
// untracked file.
const ContainerGit = `export GIT_TERMINAL_PROMPT=0 GIT_CONFIG_COUNT=5 \
  GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/dev/null \
  GIT_CONFIG_KEY_1=core.fsmonitor GIT_CONFIG_VALUE_1=false \
  GIT_CONFIG_KEY_2=core.untrackedCache GIT_CONFIG_VALUE_2=false \
  GIT_CONFIG_KEY_3=log.showSignature GIT_CONFIG_VALUE_3=false \
  GIT_CONFIG_KEY_4=status.showUntrackedFiles GIT_CONFIG_VALUE_4=all
sgit() { git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.untrackedCache=false -c log.showSignature=false -c status.showUntrackedFiles=all "$@"; }
`
