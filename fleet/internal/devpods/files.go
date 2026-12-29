package devpods

import (
	"context"
	"io"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
)

// The files a person attaches lie in the devpod's ~/work/files. The
// manager lays them out before each turn, so a backup leaves them out.
var _ agentchat.FileHost = (*Manager)(nil)

const lacksScript = `cd "$HOME/work" || exit 1
for p; do [ -f "$p" ] && [ ! -L "$p" ] || printf '%s\n' "$p"; done
`

var layFileScript = `umask 077
size=$1 most=$2
cd "$HOME" && mkdir -p work/files .devpod || exit 1
d=$HOME/work/files
` + attach.Room + `set -eu
rm -rf .devpod/files; mkdir .devpod/files
tar -xi --no-same-owner --no-same-permissions -C .devpod/files
find .devpod/files ! -type f ! -type d -delete
cp -R .devpod/files/files/. work/files/
rm -rf .devpod/files
`

func (m *Manager) Lacks(ctx context.Context, chat string, paths []string) ([]string, error) {
	out, err := m.in(ctx, nil, chat, lacksScript, paths...)
	return strings.Fields(string(out)), err
}

func (m *Manager) LayFile(ctx context.Context, chat string, size, most int64, tar io.Reader) error {
	out, err := m.in(ctx, tar, chat, layFileScript, attach.KB(size), attach.KB(most))
	if err != nil {
		return err
	}
	return attach.RoomErr(out)
}
