// SPDX-FileCopyrightText: 2026 Philip Eklöf
//
// SPDX-License-Identifier: MIT

package screenshots

import (
	"bytes"
	"crypto/sha256"
	"flag"
	"fmt"
	"image"
	"image/gif"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/skip2/go-qrcode"
	"pxy.se/go/croc-client/src/comm"
	"pxy.se/go/croc-client/src/relaytest"
	"pxy.se/go/croc-client/src/tcp"
)

var output = flag.String("record", "", "directory for the two GIFs")

const ticket = `{"from":"Göteborg","to":"København","train":94,"platform":4,"departure":"18:09","seat":"12A"}`

// TestRecord uses the same local relay as QROC's integration tests.
// Only make screenshots supplies the emulator and the output directory.
func TestRecord(t *testing.T) {
	if *output == "" {
		t.Skip("run make screenshots to record the README examples")
	}
	if !strings.HasPrefix(os.Getenv("ANDROID_SERIAL"), "emulator-") {
		t.Fatal("the recorder needs a dedicated emulator")
	}
	relay := relaytest.Start(t, "demo", 1)
	// The relay assigns its data port at startup. Ask it for the port
	// before forwarding both connections from the emulator.
	conn, err := comm.Dial(t.Context(), relay, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	ports, err := tcp.Join(t.Context(), conn, "demo", "screenshots")
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	_, control, _ := strings.Cut(relay, ":")
	for _, port := range append(ports, control) {
		adb(t, nil, "reverse", "tcp:"+port, "tcp:"+port)
	}
	rd := newRenderer(t)
	for _, name := range []string{"receive", "files"} {
		t.Run(name, func(t *testing.T) {
			d := demo{t: t, renderer: rd}
			adb(t, nil, "shell", "am start -S -W -n se.pxy.qroc/.MainActivity")
			find(t, "Pair")
			if name == "receive" {
				d.receive(relay)
			} else {
				d.files(relay)
			}
			d.save(name)
		})
	}
}

type demo struct {
	t *testing.T
	renderer
	*terminal
	frames []frame
}

// add holds the two screens together for the given number of centiseconds.
func (d *demo) add(screen string, phone image.Image, hold int) {
	d.mark(screen, phone, hold, "", image.Point{})
}

func (d *demo) mark(screen string, phone image.Image, hold int, key string, point image.Point) {
	left, _ := d.renderer.terminal(d.t, screen, key)
	d.frames = append(d.frames, frame{compose(left, phone, point), time.Duration(hold) * gifTick})
}

func (d *demo) button(screen, label string, hold int) {
	bounds := find(d.t, label)
	point := image.Pt(bounds.Max.X-76, (bounds.Min.Y+bounds.Max.Y)/2)
	phone := screenshot(d.t)
	d.add(screen, phone, hold)
	d.mark(screen, phone, 36, "", point)
	tap(d.t, point)
}

func (d *demo) pair() {
	for i := 1; ; i++ {
		screen := d.read("Keep private")
		_, footer, ok := strings.Cut(screen, "Frame ")
		var n, count int
		if _, err := fmt.Sscanf(footer, "%d/%d", &n, &count); !ok || err != nil || n != i || count < 6 {
			d.t.Fatalf("unexpected invitation frame %d/%d", n, count)
		}
		// The phone needs the whole invitation. Publish just a few frames
		// from the middle and end, omitting the codes at the start.
		var capture func()
		if n == 3 || n == 4 || n == count-1 || n == count {
			capture = func() { d.add(screen, screenshot(d.t), 45) }
		}
		left, r := d.renderer.terminal(d.t, screen, "")
		d.t.Logf("Scanning invitation frame %d/%d", n, count)
		scan(d.t, left.SubImage(r), capture)
		if i == count {
			break
		}
	}
	screen := d.read("signs the confirmation")
	left, r := d.renderer.terminal(d.t, screen, "")
	scan(d.t, left.SubImage(r), func() { d.add(screen, screenshot(d.t), 155) })
}

func (d *demo) receive(relay string) {
	t := d.t
	// The save notice goes into the GIF. Keep the path short and avoid
	// publishing the user's TMPDIR.
	dir, err := os.MkdirTemp("/tmp", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	d.terminal = start(t, relay, dir)
	d.pair()
	waiting := d.read("Waiting for a scan")
	d.button(waiting, "Scan QR", 150)
	qr, err := qrcode.New(ticket, qrcode.Medium)
	if err != nil {
		t.Fatal(err)
	}
	scan(t, qr.Image(640), func() { d.add(waiting, screenshot(t), 115) })
	d.button(waiting, "Send >>", 200)
	screen := d.read("Verified JSON")
	find(t, "Sent")
	receipt := screenshot(t)
	d.add(screen, receipt, 245)
	d.mark(screen, receipt, 38, "S Save", image.Point{})
	d.press("s")
	d.add(d.read("Saved "), receipt, 265)
	d.press("q")
	paths, err := filepath.Glob(filepath.Join(dir, "qroc-*", "*.json"))
	if err != nil || len(paths) != 1 {
		t.Fatalf("expected one saved scan, got %v (%v)", paths, err)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != ticket {
		t.Fatal("the saved scan differs from the original")
	}
}

func (d *demo) files(relay string) {
	t := d.t
	dir := t.TempDir()
	var paths []string
	var sums []string
	for i, file := range []struct {
		name string
		size int
	}{
		{"Göteborg.pdf", 8_500_000},
		{"København.jpg", 12_400_000},
	} {
		path := filepath.Join(dir, file.name)
		data := bytes.Repeat([]byte{byte(i + 1)}, file.size)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
		sums = append(sums, fmt.Sprintf("%x", sha256.Sum256(data)))
	}
	d.terminal = start(t, relay, dir, paths...)
	screen := d.read("Enter Continue")
	phone := screenshot(t)
	d.add(screen, phone, 205)
	d.mark(screen, phone, 40, "Enter Continue", image.Point{})
	d.press("\r")
	d.pair()
	d.button(d.read("Waiting for phone"), "Accept and save >>", 185)
	for _, label := range []string{"Documents", "Trips", "Use this folder", "Allow"} {
		r := find(t, label)
		tap(t, r.Min.Add(r.Max).Div(2))
	}
	for range 45 {
		screen = d.read("%")
		if strings.Contains(screen, "Transfer complete") {
			break
		}
		d.add(screen, screenshot(t), 35)
	}
	if !strings.Contains(screen, "100%") {
		t.Fatal("the transfer did not finish")
	}
	find(t, "Saved")
	d.add(screen, screenshot(t), 280)
	d.press("\r")
	for i, path := range paths {
		sum := adb(t, nil, "shell", "sha256sum /sdcard/Documents/Trips/QROC-*/"+filepath.Base(path))
		if !strings.HasPrefix(string(sum), sums[i]+" ") {
			t.Fatalf("phone copy of %s differs", path)
		}
	}
}

func (d *demo) save(name string) {
	var b bytes.Buffer
	if err := encodeLoop(&b, d.frames); err != nil {
		d.t.Fatal(err)
	}
	loop, err := gif.DecodeAll(bytes.NewReader(b.Bytes()))
	if err != nil {
		d.t.Fatal(err)
	}
	if len(loop.Image) < 2 || loop.LoopCount != 0 {
		d.t.Fatal("expected a looping animation")
	}
	if err := os.WriteFile(filepath.Join(*output, name+".gif"), b.Bytes(), 0644); err != nil {
		d.t.Fatal(err)
	}
}
