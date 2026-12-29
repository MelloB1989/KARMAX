package devpods

import (
	"context"
	"io"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
)

// The files a person attaches lie in the devpod's /home/dev/work/files. The
// manager lays them out before each turn, so a backup leaves them out.
var _ agentchat.FileHost = (*Manager)(nil)

const lacksScript = `cd /home/dev/work || exit 1
for p; do [ -f "$p" ] && [ ! -L "$p" ] || printf '%s\n' "$p"; done
`

var layFileScript = `umask 077
size=$1 most=$2
mkdir -p /home/dev/work/files /home/dev/.devpod || exit 1
d=/home/dev/work/files
` + attach.Room + `set -eu
rm -rf /home/dev/.devpod/files; mkdir /home/dev/.devpod/files
tar -xi --no-same-owner --no-same-permissions -C /home/dev/.devpod/files
find /home/dev/.devpod/files ! -type f ! -type d -delete
cp -R /home/dev/.devpod/files/files/. /home/dev/work/files/
rm -rf /home/dev/.devpod/files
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
