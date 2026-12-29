set -eu; umask 077
cd "$HOME"
mkdir -p .devpod/turns work
rm -f .devpod/profile.sum
tar -xi --no-same-owner --no-same-permissions -C .devpod
