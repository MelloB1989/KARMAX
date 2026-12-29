package views

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func readFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The gallery and the examples are what a session copies from: each has to pass
// the check as it is, and may use only classes that are there.
func TestGalleryAndExamplesAreViews(t *testing.T) {
	pages, err := filepath.Glob("design/examples/*.html")
	if err != nil || len(pages) != 6 {
		t.Fatalf("there are %d examples, %v; want 6", len(pages), err)
	}
	inUse := regexp.MustCompile(`class="([^"]*)"`)
	classes := regexp.MustCompile(`\.([a-z][a-z0-9-]*)`)
	used := map[string]bool{}
	for _, name := range append(pages, "design/gallery.html") {
		html, css := readFile(t, name), ""
		if own := strings.TrimSuffix(name, ".html") + ".css"; fileThere(own) {
			css = readFile(t, own)
		}
		if err := Check(html, css); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		there := map[string]bool{}
		for _, m := range classes.FindAllStringSubmatch(Design+css, -1) {
			there[m[1]] = true
		}
		for _, m := range inUse.FindAllStringSubmatch(html, -1) {
			for c := range strings.FieldsSeq(m[1]) {
				if !there[c] {
					t.Errorf("%s uses the class %q, which no stylesheet has", name, c)
				}
				if strings.HasSuffix(name, "gallery.html") {
					used[c] = true
				}
			}
		}
	}
	for _, part := range strings.Fields("k-number k-card k-table k-list k-progress k-bars k-rank k-plot k-ring k-parts k-columns k-heat k-timeline k-badge k-empty k-facts k-stat") {
		if !used[part] {
			t.Errorf("the gallery does not show %s", part)
		}
	}
}

func fileThere(name string) bool { _, err := os.Stat(name); return err == nil }

// The stylesheet keeps to the rules of the pages it is for, but for its size.
func TestDesign(t *testing.T) {
	if len(Design) > 40<<10 {
		t.Errorf("karmax.css has %d bytes, and 40 KB is the most", len(Design))
	}
	if err := Check("<p>a</p>", Design); err != nil {
		t.Error(err)
	}
	if !strings.Contains(Design, "@media (prefers-reduced-motion: reduce)") {
		t.Error("a view's animations run on a phone that is set to less motion")
	}
	if DesignHash != hash([]byte(Design)) || len(DesignHash) != 16 {
		t.Errorf("the hash is %q", DesignHash)
	}
	for _, m := range regexp.MustCompile(`var\((--k-[a-z0-9-]+)\)`).FindAllStringSubmatch(Design, -1) {
		if !strings.Contains(Design, m[1]+":") {
			t.Errorf("%s is used and never set", m[1])
		}
	}
}
