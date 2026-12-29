package views

import _ "embed"

// Design is the stylesheet every view is shown with: the design system. The app
// fetches it once and again when DesignHash is another.
//
//go:embed design/karmax.css
var Design string

// DesignHash names this version of Design.
var DesignHash = hash([]byte(Design))

//go:generate go run ./design/colours ../../fleet/expo-chat/src/themes.ts design/karmax.css
