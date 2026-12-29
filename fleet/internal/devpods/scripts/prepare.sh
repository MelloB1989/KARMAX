set -eu; umask 077
mkdir -p /home/dev/.devpod/turns /home/dev/work
rm -f /home/dev/.devpod/profile.sum
tar -xi --no-same-owner --no-same-permissions -C /home/dev/.devpod
