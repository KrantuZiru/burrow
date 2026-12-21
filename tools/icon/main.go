// Command icon draws Bunshare's icon: rabbit ears poking out of a hole.
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
)

func inEllipse(x, y, cx, cy, rx, ry, deg float64) bool {
	s, c := math.Sincos(deg * math.Pi / 180)
	dx, dy := x-cx, y-cy
	u, v := (dx*c+dy*s)/rx, (dy*c-dx*s)/ry
	return u*u+v*v <= 1
}

// at gives the colour at a point of a 100x100 square.
func at(x, y float64) color.NRGBA {
	const r = 22.0
	dx, dy := math.Max(math.Abs(x-50)-(50-r), 0), math.Max(math.Abs(y-50)-(50-r), 0)
	if dx*dx+dy*dy > r*r {
		return color.NRGBA{}
	}
	hole := inEllipse(x, y, 50, 74, 37, 15, 0)
	if y < 76 || hole { // the rabbit is cut off by the front edge of the hole
		switch {
		case inEllipse(x, y, 37, 35, 4, 17, -10), inEllipse(x, y, 63, 35, 4, 17, 10):
			return color.NRGBA{244, 160, 170, 255}
		case inEllipse(x, y, 42.5, 67, 2.8, 3.8, 0), inEllipse(x, y, 57.5, 67, 2.8, 3.8, 0):
			return color.NRGBA{40, 30, 35, 255}
		case inEllipse(x, y, 37, 35, 8.5, 24, -10), inEllipse(x, y, 63, 35, 8.5, 24, 10), inEllipse(x, y, 50, 72, 21, 19, 0):
			return color.NRGBA{250, 246, 240, 255}
		}
	}
	if hole {
		return color.NRGBA{0x15, 0x15, 0x15, 255}
	}
	if y > 70 {
		return color.NRGBA{0x3f, 0x3f, 0x3f, 255}
	}
	t := x / 100 // BunnyBot's title gradient
	return color.NRGBA{uint8(0x9a + t*(0xff-0x9a)), uint8(0x36 + t*(0xa3-0x36)), uint8(t * 0x1a), 255}
}

func draw(n int) []byte {
	const ss = 8
	img := image.NewNRGBA(image.Rect(0, 0, n, n))
	for py := range n {
		for px := range n {
			var r, g, b, a float64
			for i := range ss * ss {
				c := at((float64(px)+(float64(i%ss)+.5)/ss)*100/float64(n), (float64(py)+(float64(i/ss)+.5)/ss)*100/float64(n))
				w := float64(c.A)
				r, g, b, a = r+float64(c.R)*w, g+float64(c.G)*w, b+float64(c.B)*w, a+w
			}
			if a > 0 {
				img.SetNRGBA(px, py, color.NRGBA{uint8(r / a), uint8(g / a), uint8(b / a), uint8(a / (ss * ss))})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		log.Fatal(err)
	}
	return buf.Bytes()
}

func main() {
	sizes := []int{16, 24, 32, 48, 64, 256}
	var head, body bytes.Buffer
	binary.Write(&head, binary.LittleEndian, []uint16{0, 1, uint16(len(sizes))})
	off := 6 + 16*len(sizes)
	for _, n := range sizes {
		p := draw(n)
		head.Write([]byte{byte(n), byte(n), 0, 0, 1, 0, 32, 0}) // 256 wraps to 0, as the format wants
		binary.Write(&head, binary.LittleEndian, []uint32{uint32(len(p)), uint32(off)})
		off += len(p)
		body.Write(p)
	}
	for path, b := range map[string][]byte{"internal/ui/icon.png": draw(512), "assets/bunshare.ico": append(head.Bytes(), body.Bytes()...)} {
		if err := os.WriteFile(path, b, 0o644); err != nil {
			log.Fatal(err)
		}
	}
}
