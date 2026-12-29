package tools

import (
	"reflect"
	"strings"
	"testing"
)

func TestInputForLog(t *testing.T) {
	in := map[string]any{"id": "day", "title": strings.Repeat("ä", 200), "html": "<p>ä</p>", "restore": float64(12)}
	if got := InputForLog(ToolManifest{}, in); !reflect.DeepEqual(got, in) {
		t.Errorf("a tool that says nothing: %v", got)
	}
	want := map[string]any{"id": "day", "title": strings.Repeat("ä", 100) + "…", "html": "9 bytes", "restore": "2 bytes"}
	if got := InputForLog(ToolManifest{LogsOnly: []string{"id", "title"}}, in); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if in["html"] != "<p>ä</p>" {
		t.Error("the input itself was changed")
	}
	if got := InputForLog(ToolManifest{LogsOnly: []string{"id"}}, map[string]any{"id": []any{"p"}}); got["id"] != "5 bytes" {
		t.Errorf("a field that is no text: %v", got)
	}
}
