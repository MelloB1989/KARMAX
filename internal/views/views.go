// Package views keeps the pages that sessions make for the operator's phone. A
// view is a small page of HTML and CSS. The daemon checks it, keeps its last
// versions and gives it out; the app shows it, with no code and no network.
package views

import "time"

// The limits of a view and of all of them.
const (
	MaxHTML     = 256 << 10
	MaxCSS      = 64 << 10
	MaxViews    = 50
	MaxNarrow   = 10 // of them, for callers marked with OnlyOwn
	MaxVersions = 10
	maxTitle    = 60
	maxNote     = 200
)

// View is what a list says of a view.
type View struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Icon      string    `json:"icon"`
	Version   int       `json:"version"`
	UpdatedAt time.Time `json:"updated_at"`
	// UpdatedBy is what the daemon knows of who saved it, never a claim.
	UpdatedBy string `json:"updated_by"`
	Note      string `json:"note"`
	Bytes     int    `json:"bytes"`
	// Narrow says that it was saved by a caller marked with OnlyOwn, which has
	// a small share of the places.
	Narrow bool `json:"narrow,omitempty"`
}

// Page is one view with what it shows.
type Page struct {
	View
	HTML string `json:"html"`
	CSS  string `json:"css"`
}

// Icons are the words a view's icon is chosen from; the app has a picture for
// each.
var Icons = []string{
	"page", "calendar", "clock", "check", "list", "table", "chart", "trend", "target", "flag",
	"star", "heart", "sun", "moon", "cloud", "leaf", "home", "map", "pin", "plane",
	"train", "car", "bag", "cart", "wallet", "coins", "receipt", "book", "pen", "music",
	"camera", "film", "food", "cup", "run", "bed", "people", "chat", "bell", "code",
}
