// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package screenshots

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func adb(t *testing.T, input io.Reader, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "adb", args...)
	cmd.Stdin = input
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("adb %s: %v", args, err)
	}
	return out
}

func screenshot(t *testing.T) image.Image {
	data := adb(t, nil, "exec-out", "screencap", "-p")
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if img.Bounds() != image.Rect(0, 0, 720, 1440) {
		t.Fatalf("unexpected display size %v", img.Bounds())
	}
	return img
}

func tap(t *testing.T, p image.Point) {
	adb(t, nil, "shell", fmt.Sprintf("input tap %d %d", p.X, p.Y))
}

// find waits for the app or the system folder picker to show a label.
// A slow emulator can take several seconds to change screens.
func find(t *testing.T, label string) image.Rectangle {
	t.Helper()
	for range 4 {
		adb(t, nil, "shell", "uiautomator dump /sdcard/window.xml")
		data := adb(t, nil, "exec-out", "cat", "/sdcard/window.xml")
		d := xml.NewDecoder(bytes.NewReader(data))
		for {
			tok, err := d.Token()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			start, ok := tok.(xml.StartElement)
			if !ok {
				continue
			}
			var text, bounds string
			for _, a := range start.Attr {
				switch a.Name.Local {
				case "text":
					text = a.Value
				case "bounds":
					bounds = a.Value
				}
			}
			if strings.EqualFold(text, label) {
				var r image.Rectangle
				if _, err := fmt.Sscanf(bounds, "[%d,%d][%d,%d]", &r.Min.X, &r.Min.Y, &r.Max.X, &r.Max.Y); err != nil {
					t.Fatal(err)
				}
				return r
			}
		}
	}
	t.Fatalf("Android did not show %q", label)
	return image.Rectangle{}
}

// scan passes a still image to the emulator's camera. Wait for the camera
// to consume both files before giving it the next frame.
func scan(t *testing.T, code image.Image, capture func()) {
	t.Helper()
	var data bytes.Buffer
	if err := png.Encode(&data, code); err != nil {
		t.Fatal(err)
	}
	const run = "run-as se.pxy.qroc sh -c '"
	adb(t, &data, "shell", "-T", run+
		"cat > files/tmp && mv files/tmp files/frame.png && "+
		"while test -e files/frame.png; do sleep .02; done && test ! -e files/unreadable'")
	if capture != nil {
		time.Sleep(200 * time.Millisecond)
		capture()
	}
	adb(t, nil, "shell", run+"touch files/scan && while test -e files/scan; do sleep .02; done'")
}
