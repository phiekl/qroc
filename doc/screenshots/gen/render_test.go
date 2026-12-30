// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package screenshots

import (
	"fmt"
	"image"
	"image/color"
	"regexp"
	"strings"
	"testing"

	"github.com/go-fonts/dejavu/dejavusansmono"
	"github.com/go-fonts/dejavu/dejavusansmonobold"
	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const (
	cols = 54
	rows = 27
	cell = 16
)

func rgb(v uint32) color.RGBA {
	return color.RGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255}
}

var (
	background = rgb(0x090806)
	colours    = map[string]color.RGBA{
		"0": rgb(0xffe2ac), "1;38;5;215": rgb(0xffaf5f), "38;5;223": rgb(0xffd7af),
		"38;5;137": rgb(0xaf875f), "97;40": rgb(0xfff8eb),
		"34": rgb(0x83c5ff), "32": rgb(0xbadc83), "36": rgb(0x7adadd), "35": rgb(0xd798e2),
	}
)

func fill(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
}

type renderer struct{ regular, bold font.Face }

func newRenderer(t *testing.T) renderer {
	load := func(data []byte) font.Face {
		f, err := opentype.Parse(data)
		if err != nil {
			t.Fatal(err)
		}
		face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: 26.6, DPI: 72, Hinting: font.HintingFull})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := face.Close(); err != nil {
				t.Error(err)
			}
		})
		return face
	}
	return renderer{load(dejavusansmono.TTF), load(dejavusansmonobold.TTF)}
}

// QROC writes a complete screen using absolute positions and SGR colours.
var sequence = regexp.MustCompile(`\x1b\[([0-9;?]*)([a-zA-Z])([^\x1b]*)`)

func (rd renderer) terminal(t *testing.T, screen, highlight string) (*image.RGBA, image.Rectangle) {
	img := image.NewRGBA(image.Rect(0, 0, (cols+2)*cell, (rows+1)*2*cell))
	fill(img, img.Bounds(), background)
	var qr image.Rectangle
	var x, y int
	style := "0"
	for _, seq := range sequence.FindAllStringSubmatch(screen, -1) {
		switch seq[2] {
		case "H":
			if seq[1] != "" {
				if _, err := fmt.Sscanf(seq[1], "%d;%d", &y, &x); err != nil {
					t.Fatal(err)
				}
			}
		case "m":
			style = seq[1]
		}
		face := rd.regular
		if strings.HasPrefix(style, "1;") {
			face = rd.bold
		}
		ink, ok := colours[style]
		if !ok {
			t.Fatalf("unknown terminal colour %q", style)
		}
		for i, r := range seq[3] {
			left, top := x*cell, (2*y-1)*cell
			rect := image.Rect(left, top, left+cell, top+2*cell)
			x++
			if style == "97;40" {
				qr = qr.Union(rect)
			}
			fg := ink
			if i < len(highlight) && strings.HasPrefix(seq[3], highlight) {
				fill(img, rect, rgb(0xffb849))
				fg = background
			}
			// The QR decoder needs square modules with no gaps between cells.
			switch r {
			case ' ':
				continue
			case '█', '▄', '▀', '━', '─', '░':
				switch r {
				case '▀':
					rect.Max.Y -= cell
				case '▄':
					rect.Min.Y += cell
				case '━', '─':
					weight := 1
					if r == '━' {
						weight = 2
					}
					rect.Min.Y += cell - weight
					rect.Max.Y -= cell - weight
				case '░':
					fg = rgb(0x443222)
				}
				fill(img, rect, fg)
			default:
				d := font.Drawer{Dst: img, Src: image.NewUniform(fg), Face: face, Dot: fixed.P(left, top+25)}
				d.DrawString(string(r))
			}
		}
	}
	return img, qr
}

// compose puts the app next to the terminal without Android's system bars.
// The ring marks the point that the recorder taps.
func compose(left, phone image.Image, tap image.Point) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, 1460, 952))
	fill(img, img.Bounds(), rgb(0x1b1713))
	terminal := left.Bounds().Add(image.Pt(28, 28))
	right := image.Rect(952, 28, 1432, 924)
	draw.Draw(img, terminal, left, image.Point{}, draw.Src)
	crop := image.Rect(0, 48, 720, 1344)
	draw.CatmullRom.Scale(img, right, phone, crop, draw.Src, nil)
	for _, r := range []image.Rectangle{terminal, right} {
		border(img, r)
	}
	if tap != (image.Point{}) {
		center := right.Min.Add(image.Pt(tap.X*right.Dx()/crop.Dx(), (tap.Y-crop.Min.Y)*right.Dy()/crop.Dy()))
		for y := -26; y <= 26; y++ {
			for x := -26; x <= 26; x++ {
				d := x*x + y*y
				c := rgb(0x422f1b)
				switch {
				case d > 26*26:
					continue
				case d < 9*9:
					c = rgb(0xffbf55)
				case d >= 15*15 && d <= 22*22:
					c = rgb(0xffedc9)
				}
				img.SetRGBA(center.X+x, center.Y+y, c)
			}
		}
	}
	return img
}

// border rounds the corners of each screen and draws a thin outline.
func border(img *image.RGBA, r image.Rectangle) {
	const radius = 16
	inside := r.Inset(radius)
	outer := r.Inset(-3)
	for y := outer.Min.Y; y < outer.Max.Y; y++ {
		for x := outer.Min.X; x < outer.Max.X; x++ {
			p := image.Pt(x, y)
			if p.In(inside) {
				continue
			}
			dx := max(inside.Min.X-p.X, p.X-inside.Max.X+1, 0)
			dy := max(inside.Min.Y-p.Y, p.Y-inside.Max.Y+1, 0)
			switch distance := dx*dx + dy*dy; {
			case distance > (radius+3)*(radius+3):
				img.SetRGBA(p.X, p.Y, rgb(0x1b1713))
			case distance > radius*radius:
				img.SetRGBA(p.X, p.Y, rgb(0x6a5132))
			}
		}
	}
}
