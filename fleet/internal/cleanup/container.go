package cleanup

// ContainerGit is git in an agent's own container: the agent's to run, as
// sgit. It, and wt, which runs git, read no hooks, fsmonitor, untracked
// cache or signature checks from a repository's config, and see every
// untracked file and every change, whatever core.fileMode and core.checkStat
// say. sgit -C sees a name that differs from a tracked one only in case too,
// where the file system tells them apart (.GIT is not .git): where it does
// not, no such file can be, and git without core.ignoreCase would call a
// clean worktree dirty.
const ContainerGit = `export GIT_TERMINAL_PROMPT=0 GIT_CONFIG_COUNT=7 \
  GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/dev/null \
  GIT_CONFIG_KEY_1=core.fsmonitor GIT_CONFIG_VALUE_1=false \
  GIT_CONFIG_KEY_2=core.untrackedCache GIT_CONFIG_VALUE_2=false \
  GIT_CONFIG_KEY_3=log.showSignature GIT_CONFIG_VALUE_3=false \
  GIT_CONFIG_KEY_4=status.showUntrackedFiles GIT_CONFIG_VALUE_4=all \
  GIT_CONFIG_KEY_5=core.fileMode GIT_CONFIG_VALUE_5=true \
  GIT_CONFIG_KEY_6=core.checkStat GIT_CONFIG_VALUE_6=default
sgit() {
  _case=
  if [ "$1" = -C ] && ! [ "$2/.git" -ef "$2/.GIT" ]; then _case="-c core.ignoreCase=false"; fi
  git -c core.hooksPath=/dev/null -c core.fsmonitor=false -c core.untrackedCache=false -c log.showSignature=false -c status.showUntrackedFiles=all \
    -c core.fileMode=true -c core.checkStat=default $_case "$@"
}
`
