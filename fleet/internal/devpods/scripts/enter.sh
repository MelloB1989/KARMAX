# Makes a chat's home (HOME, /work/<chat>), as the chat's own user.
set -eu; umask 077
mkdir -m 700 "$HOME"
cd "$HOME"
mkdir -p tmp work .devpod/turns .claude/projects
