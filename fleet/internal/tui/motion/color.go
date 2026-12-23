package motion

import (
	"fmt"
	"image/color"
	"math"
	"regexp"
	"strconv"
)

// Fade is the color p of the way from a to b.
func Fade(a, b color.Color, p float64) color.Color {
	p = clamp(p)
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	return color.RGBA{R: mix(ar>>8, br>>8, p), G: mix(ag>>8, bg>>8, p), B: mix(ab>>8, bb>>8, p), A: 0xff}
}

func mix(a, b uint32, p float64) uint8 {
	return uint8(math.Round(float64(a) + (float64(b)-float64(a))*p))
}

var fgSGR = regexp.MustCompile(`38;2;(\d{1,3});(\d{1,3});(\d{1,3})`)

// Tint is styled text with each 24-bit foreground p of the way to c; the text
// and its width stay the same.
func Tint(s string, c color.Color, p float64) string {
	if p <= 0 {
		return s
	}
	return fgSGR.ReplaceAllStringFunc(s, func(m string) string {
		x := fgSGR.FindStringSubmatch(m)
		at := func(i int) uint8 { n, _ := strconv.Atoi(x[i]); return uint8(min(n, 255)) }
		r, g, b, _ := Fade(color.RGBA{R: at(1), G: at(2), B: at(3), A: 0xff}, c, p).RGBA()
		return fmt.Sprintf("38;2;%d;%d;%d", r>>8, g>>8, b>>8)
	})
}
