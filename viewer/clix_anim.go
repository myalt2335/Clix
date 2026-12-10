package main

import (
	"bufio"
	"bytes"
	"fmt"
	"image"
	"image/color"
	"os"
	"strconv"
	"strings"

	"clix/archivecodec"
	"github.com/klauspost/compress/zstd"
)

type animatedClix struct {
	width, height, loop int
	delays              []int
	frames              []image.Image
}

func clixRawFile(path string) ([]byte, error) {
	d, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	t := bytes.TrimSpace(d)
	if bytes.HasPrefix(t, []byte("CLIX")) {
		return d, nil
	}
	if archivecodec.IsZPAQ(d) {
		return archivecodec.ZPAQDecompress(d)
	}
	z, e := zstd.NewReader(nil)
	if e != nil {
		return nil, e
	}
	defer z.Close()
	return z.DecodeAll(d, nil)
}

func decodeAnimatedClixRaw(raw []byte) (*animatedClix, error) {
	s := bufio.NewScanner(bytes.NewReader(raw))
	s.Buffer(make([]byte, 1024), 16<<20)
	a := &animatedClix{}
	declared := 0
	type fs struct {
		delay int
		delta bool
		toks  []string
		pal   []color.RGBA
	}
	var specs []fs
	var cur *fs
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "CLIX "):
			if line != "CLIX 3.0" {
				return nil, fmt.Errorf("not animated CLIX 3.0")
			}
		case strings.HasPrefix(line, "RES="):
			if _, e := fmt.Sscanf(strings.TrimPrefix(line, "RES="), "%dx%d", &a.width, &a.height); e != nil {
				return nil, e
			}
		case strings.HasPrefix(line, "FRAMES="):
			declared, _ = strconv.Atoi(strings.TrimPrefix(line, "FRAMES="))
		case strings.HasPrefix(line, "LOOP="):
			a.loop, _ = strconv.Atoi(strings.TrimPrefix(line, "LOOP="))
		case strings.HasPrefix(line, "F="):
			p := strings.Split(strings.TrimPrefix(line, "F="), ",")
			if len(p) != 2 {
				return nil, fmt.Errorf("bad frame header %q", line)
			}
			d, e := strconv.Atoi(p[0])
			if e != nil || d <= 0 {
				return nil, fmt.Errorf("bad delay")
			}
			if p[1] != "K" && p[1] != "D" {
				return nil, fmt.Errorf("bad frame kind")
			}
			specs = append(specs, fs{delay: d, delta: p[1] == "D"})
			cur = &specs[len(specs)-1]
		case strings.HasPrefix(line, "P="):
			if cur == nil {
				return nil, fmt.Errorf("palette before frame")
			}
			for _, h := range strings.Split(strings.TrimPrefix(line, "P="), ",") {
				p, e := parseCompactHexStrict(h)
				if e != nil || len(cur.pal) >= 256 {
					return nil, fmt.Errorf("bad animation palette")
				}
				cur.pal = append(cur.pal, p)
			}
		case strings.Contains(line, "="):
		default:
			if cur == nil {
				return nil, fmt.Errorf("data before frame")
			}
			cur.toks = append(cur.toks, strings.Fields(line)...)
		}
	}
	if e := s.Err(); e != nil {
		return nil, e
	}
	if a.width <= 0 || a.height <= 0 || declared != len(specs) {
		return nil, fmt.Errorf("invalid animated CLIX header")
	}
	total := a.width * a.height
	var prev []color.RGBA
	for fi, sp := range specs {
		if sp.delta && prev == nil {
			return nil, fmt.Errorf("delta frame %d has no predecessor", fi)
		}
		pix := make([]color.RGBA, total)
		pos := 0
		for _, tok := range sp.toks {
			if strings.HasPrefix(tok, "^") {
				n, e := strconv.Atoi(tok[1:])
				if !sp.delta || e != nil || n <= 0 || pos+n > total {
					return nil, fmt.Errorf("bad temporal copy %q", tok)
				}
				copy(pix[pos:pos+n], prev[pos:pos+n])
				pos += n
				continue
			}
			base, n := tok, 1
			if x := strings.LastIndexByte(tok, '*'); x >= 0 {
				base = tok[:x]
				n, _ = strconv.Atoi(tok[x+1:])
			}
			if n <= 0 || pos+n > total {
				return nil, fmt.Errorf("bad repeat %q", tok)
			}
			var p color.RGBA
			var e error
			if len(base) == 3 && base[0] == 'i' {
				v, x := strconv.ParseUint(base[1:], 16, 8)
				if x != nil || int(v) >= len(sp.pal) {
					return nil, fmt.Errorf("bad palette index %q", base)
				}
				p = sp.pal[v]
			} else {
				p, e = tokenToRGBAe(base, nil, nil)
			}
			if e != nil {
				return nil, fmt.Errorf("frame %d token %q: %w", fi, base, e)
			}
			for j := 0; j < n; j++ {
				pix[pos] = p
				pos++
			}
		}
		if pos != total {
			return nil, fmt.Errorf("frame %d has %d pixels, want %d", fi, pos, total)
		}
		img := image.NewNRGBA(image.Rect(0, 0, a.width, a.height))
		for i, p := range pix {
			o := i * 4
			img.Pix[o] = p.R
			img.Pix[o+1] = p.G
			img.Pix[o+2] = p.B
			img.Pix[o+3] = p.A
		}
		a.frames = append(a.frames, img)
		a.delays = append(a.delays, sp.delay)
		prev = pix
	}
	return a, nil
}

func gcdAnim(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func decodeAnimatedClixFile(path string) ([]image.Image, float64, bool, bool, error) {
	raw, e := clixRawFile(path)
	if e != nil {
		return nil, 0, false, false, e
	}
	if !clixHeaderIsAnimated(raw) {
		return nil, 0, false, false, nil
	}
	a, e := decodeAnimatedClixRaw(raw)
	if e != nil {
		return nil, 0, true, false, e
	}
	tick := 0
	for _, d := range a.delays {
		if tick == 0 {
			tick = d
		} else {
			tick = gcdAnim(tick, d)
		}
	}
	if tick < 1 {
		tick = 1
	}
	var frames []image.Image
	for i, img := range a.frames {
		for n := 0; n < a.delays[i]/tick; n++ {
			frames = append(frames, img)
		}
	}
	return frames, 100 / float64(tick), true, a.loop == 0, nil
}

func clixHeaderIsAnimated(raw []byte) bool {
	hdr := raw
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 {
		hdr = raw[:i+1]
	}
	return bytes.Contains(hdr, []byte("\nANIM=1\n"))
}
