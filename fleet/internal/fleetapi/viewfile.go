package fleetapi

import (
	"context"
	"strings"
)

// A view's file: source, read by fleetd on its own machine, so a TUI on
// another machine sees the same file.
const (
	PathViewFile    = "/v1/views/file" // GET ?project=&path=: ViewFile
	MaxViewFile     = 1 << 20
	ArtifactsPrefix = "@artifacts/" // a path under the project's artifacts, not its repo
)

// ViewFile is one file a view reads: Path as asked, Data its bytes.
type ViewFile struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
}

// ViewFileClient reads a view's file through fleetd; a Client may implement it.
type ViewFileClient interface {
	ViewFile(ctx context.Context, project, path string) (*ViewFile, error)
}

var _ ViewFileClient = (*Fake)(nil)

// ViewFile is a made-up JSON file for the demo.
func (f *Fake) ViewFile(ctx context.Context, project, path string) (*ViewFile, error) {
	data := `[{"name":"build","state":"done"},{"name":"tests","state":"running"}]`
	if strings.HasSuffix(path, ".md") {
		data = "# " + project + "\n\nA file view, read through fleetd.\n"
	}
	return &ViewFile{Path: path, Data: []byte(data)}, nil
}
