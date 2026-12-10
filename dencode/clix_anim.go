package main

import (
	"bufio"
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/color/palette"
	"image/draw"
	"image/gif"
	"os"
	"strconv"
	"strings"

	"clix/archivecodec"
	"github.com/klauspost/compress/zstd"
)

type clixAnimation struct {
	Width, Height int
	LoopCount     int
	Delay         []int
	Frames        []*image.NRGBA
}

func decodeGIFCanvas(path string) (*clixAnimation, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	g, err := gif.DecodeAll(f)
	if err != nil {
		return nil, err
	}
	if len(g.Image) == 0 {
		return nil, fmt.Errorf("GIF contains no frames")
	}
	w, h := g.Config.Width, g.Config.Height
	canvas := image.NewNRGBA(image.Rect(0, 0, w, h))
	var restore *image.NRGBA
	out := &clixAnimation{Width: w, Height: h, LoopCount: g.LoopCount}
	for i, src := range g.Image {
		if i > 0 {
			switch g.Disposal[i-1] {
			case gif.DisposalBackground:
				draw.Draw(canvas, g.Image[i-1].Bounds(), image.Transparent, image.Point{}, draw.Src)
			case gif.DisposalPrevious:
				if restore != nil {
					copy(canvas.Pix, restore.Pix)
				}
			}
		}
		if g.Disposal[i] == gif.DisposalPrevious {
			restore = image.NewNRGBA(canvas.Rect)
			copy(restore.Pix, canvas.Pix)
		}
		draw.Draw(canvas, src.Bounds(), src, src.Bounds().Min, draw.Over)
		frame := image.NewNRGBA(canvas.Rect)
		copy(frame.Pix, canvas.Pix)
		out.Frames = append(out.Frames, frame)
		d := 0
		if i < len(g.Delay) {
			d = g.Delay[i]
		}
		if d <= 0 {
			d = 1
		}
		out.Delay = append(out.Delay, d)
	}
	return out, nil
}

func clixAnimPixels(img *image.NRGBA) []RGBA { return imageToPixels(img) }

func clixAnimFrameTokensMode(cur, prev []RGBA, delta bool, allowPalette bool) ([]string, []RGBA) {
	var pal []RGBA
	var palIndex map[RGBA]int
	if allowPalette {
		palIndex = make(map[RGBA]int, 256)
		for i, p := range cur {
			if delta && p == prev[i] {
				continue
			}
			if _, ok := palIndex[p]; ok {
				continue
			}
			if len(pal) == 256 {
				pal = nil
				palIndex = nil
				break
			}
			palIndex[p] = len(pal)
			pal = append(pal, p)
		}
	}
	const hexDigits = "0123456789ABCDEF"
	var out []string
	for i := 0; i < len(cur); {
		if delta && cur[i] == prev[i] {
			j := i + 1
			for j < len(cur) && cur[j] == prev[j] {
				j++
			}
			out = append(out, "^"+strconv.Itoa(j-i))
			i = j
			continue
		}
		var tok string
		if palIndex != nil {
			idx := palIndex[cur[i]]
			tok = string([]byte{'i', hexDigits[idx>>4], hexDigits[idx&15]})
		} else {
			tok = rgbaToCLIXToken(cur[i])
		}
		j := i + 1
		for j < len(cur) && (!delta || cur[j] != prev[j]) && cur[j] == cur[i] {
			j++
		}
		if j-i > 1 {
			tok += "*" + strconv.Itoa(j-i)
		}
		out = append(out, tok)
		i = j
	}
	return out, pal
}

func clixAnimFrameTokens(cur, prev []RGBA, delta bool) ([]string, []RGBA) {
	palToks, pal := clixAnimFrameTokensMode(cur, prev, delta, true)
	if len(pal) == 0 {
		return palToks, nil
	}
	directToks, _ := clixAnimFrameTokensMode(cur, prev, delta, false)
	palCost := len(clixAnimPaletteLine(pal))
	for _, t := range palToks {
		palCost += len(t) + 1
	}
	directCost := 0
	for _, t := range directToks {
		directCost += len(t) + 1
	}
	if directCost < palCost {
		return directToks, nil
	}
	return palToks, pal
}

func clixAnimPaletteLine(pal []RGBA) string {
	var b strings.Builder
	b.WriteString("P=")
	for i, p := range pal {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(rgbaToCompactHex(p))
	}
	b.WriteByte('\n')
	return b.String()
}

func writeWrappedTokens(b *strings.Builder, tokens []string) {
	col := 0
	for _, t := range tokens {
		need := len(t)
		if col > 0 {
			need++
		}
		if col > 0 && col+need > 1024 {
			b.WriteByte('\n')
			col = 0
		}
		if col > 0 {
			b.WriteByte(' ')
			col++
		}
		b.WriteString(t)
		col += len(t)
	}
	b.WriteByte('\n')
}

func encodeAnimatedGIFCLIX(input, output string, st encodeSettings) error {
	a, err := decodeGIFCanvas(input)
	if err != nil {
		return err
	}
	for i, frame := range a.Frames {
		prepared, e := prepareImageForEncoding(frame, st)
		if e != nil {
			return e
		}
		a.Frames[i] = prepared
	}
	var raw strings.Builder
	fmt.Fprintf(&raw, "CLIX 3.0\nANIM=1\nRES=%dx%d\nFRAMES=%d\nTICK=1/100\nLOOP=%d\nMODE=%s\n\n", a.Width, a.Height, len(a.Frames), a.LoopCount, st.mode)
	var prev []RGBA
	for i, frame := range a.Frames {
		cur := clixAnimPixels(frame)
		key, keyPal := clixAnimFrameTokens(cur, nil, false)
		kind, chosen, chosenPal := "K", key, keyPal
		if prev != nil {
			delta, deltaPal := clixAnimFrameTokens(cur, prev, true)
			keySize, deltaSize := len(strings.Join(key, " "))+len(clixAnimPaletteLine(keyPal)), len(strings.Join(delta, " "))+len(clixAnimPaletteLine(deltaPal))
			if deltaSize < keySize {
				kind, chosen, chosenPal = "D", delta, deltaPal
			}
		}
		fmt.Fprintf(&raw, "F=%d,%s\n", a.Delay[i], kind)
		if len(chosenPal) > 0 {
			raw.WriteString(clixAnimPaletteLine(chosenPal))
		}
		writeWrappedTokens(&raw, chosen)
		prev = cur
	}
	if st.zpaqMethod != "" {
		packed, err := archivecodec.ZPAQCompress([]byte(raw.String()), st.zpaqMethod, "animation.clix.raw")
		if err != nil {
			return err
		}
		return os.WriteFile(output, packed, 0o644)
	}
	var packed bytes.Buffer
	enc, err := zstd.NewWriter(&packed, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(clampInt(st.zstdLevel, 1, 22))))
	if err != nil {
		return err
	}
	if _, err = enc.Write([]byte(raw.String())); err != nil {
		enc.Close()
		return err
	}
	if err = enc.Close(); err != nil {
		return err
	}
	return os.WriteFile(output, packed.Bytes(), 0o644)
}

func decodeAnimatedCLIX(raw []byte) (*clixAnimation, error) {
	s := bufio.NewScanner(bytes.NewReader(raw))
	s.Buffer(make([]byte, 1024), 16<<20)
	a := &clixAnimation{LoopCount: 0}
	declared := 0
	type spec struct {
		delay int
		delta bool
		toks  []string
		pal   []RGBA
	}
	var specs []spec
	var cur *spec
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
			if _, err := fmt.Sscanf(strings.TrimPrefix(line, "RES="), "%dx%d", &a.Width, &a.Height); err != nil {
				return nil, err
			}
		case strings.HasPrefix(line, "FRAMES="):
			declared, _ = strconv.Atoi(strings.TrimPrefix(line, "FRAMES="))
		case strings.HasPrefix(line, "LOOP="):
			a.LoopCount, _ = strconv.Atoi(strings.TrimPrefix(line, "LOOP="))
		case strings.HasPrefix(line, "F="):
			p := strings.Split(strings.TrimPrefix(line, "F="), ",")
			if len(p) != 2 {
				return nil, fmt.Errorf("bad frame header %q", line)
			}
			d, e := strconv.Atoi(p[0])
			if e != nil || d <= 0 {
				return nil, fmt.Errorf("bad frame delay %q", p[0])
			}
			if p[1] != "K" && p[1] != "D" {
				return nil, fmt.Errorf("bad frame kind %q", p[1])
			}
			specs = append(specs, spec{delay: d, delta: p[1] == "D"})
			cur = &specs[len(specs)-1]
		case strings.HasPrefix(line, "P="):
			if cur == nil {
				return nil, fmt.Errorf("palette before frame")
			}
			for _, h := range strings.Split(strings.TrimPrefix(line, "P="), ",") {
				p, e := parseHexTokenCompact(h)
				if e != nil || len(cur.pal) >= 256 {
					return nil, fmt.Errorf("bad animation palette")
				}
				cur.pal = append(cur.pal, p)
			}
		case strings.Contains(line, "="):
		default:
			if cur == nil {
				return nil, fmt.Errorf("pixel data before first frame")
			}
			cur.toks = append(cur.toks, strings.Fields(line)...)
		}
	}
	if err := s.Err(); err != nil {
		return nil, err
	}
	if a.Width <= 0 || a.Height <= 0 || declared != len(specs) {
		return nil, fmt.Errorf("invalid animated CLIX dimensions/frame count")
	}
	total := a.Width * a.Height
	var prev []RGBA
	for fi, sp := range specs {
		if sp.delta && prev == nil {
			return nil, fmt.Errorf("frame %d is delta without predecessor", fi)
		}
		pix := make([]RGBA, total)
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
				return nil, fmt.Errorf("bad pixel repeat %q", tok)
			}
			var px RGBA
			var e error
			if len(base) == 3 && base[0] == 'i' {
				v, x := strconv.ParseUint(base[1:], 16, 8)
				if x != nil || int(v) >= len(sp.pal) {
					return nil, fmt.Errorf("bad palette index %q", base)
				}
				px = sp.pal[v]
			} else {
				px, e = tokenToRGBA(base, nil, nil)
			}
			if e != nil {
				return nil, fmt.Errorf("frame %d token %q: %w", fi, base, e)
			}
			for j := 0; j < n; j++ {
				pix[pos] = px
				pos++
			}
		}
		if pos != total {
			return nil, fmt.Errorf("frame %d has %d pixels, want %d", fi, pos, total)
		}
		img := image.NewNRGBA(image.Rect(0, 0, a.Width, a.Height))
		for i, p := range pix {
			o := i * 4
			img.Pix[o] = p.R
			img.Pix[o+1] = p.G
			img.Pix[o+2] = p.B
			img.Pix[o+3] = p.A
		}
		a.Frames = append(a.Frames, img)
		a.Delay = append(a.Delay, sp.delay)
		prev = pix
	}
	return a, nil
}

func isAnimatedCLIXFile(path string) (bool, error) {
	data, e := os.ReadFile(path)
	if e != nil {
		return false, e
	}
	raw, e := decodeCLIXContainer(data)
	if e != nil {
		return false, e
	}
	return clixHeaderIsAnimated(raw), nil
}

func decodeAnimatedCLIXFile(path, out string) error {
	data, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	raw, e := decodeCLIXContainer(data)
	if e != nil {
		return e
	}
	a, e := decodeAnimatedCLIX(raw)
	if e != nil {
		return e
	}
	g := &gif.GIF{LoopCount: a.LoopCount}
	for i, src := range a.Frames {
		pal := exactFramePalette(src)
		if pal == nil {
			pal = palette.Plan9
		}
		p := image.NewPaletted(src.Rect, pal)
		draw.FloydSteinberg.Draw(p, p.Rect, src, image.Point{})
		g.Image = append(g.Image, p)
		g.Delay = append(g.Delay, a.Delay[i])
		g.Disposal = append(g.Disposal, gif.DisposalNone)
	}
	f, e := os.Create(out)
	if e != nil {
		return e
	}
	defer f.Close()
	return gif.EncodeAll(f, g)
}

func exactFramePalette(src *image.NRGBA) color.Palette {
	pal := make(color.Palette, 0, 256)
	seen := make(map[RGBA]uint8, 256)
	for y := src.Rect.Min.Y; y < src.Rect.Max.Y; y++ {
		for x := src.Rect.Min.X; x < src.Rect.Max.X; x++ {
			o := src.PixOffset(x, y)
			p := RGBA{src.Pix[o], src.Pix[o+1], src.Pix[o+2], src.Pix[o+3]}
			if _, ok := seen[p]; ok {
				continue
			}
			if len(pal) == 256 {
				return nil
			}
			seen[p] = uint8(len(pal))
			pal = append(pal, p.toColor())
		}
	}
	return pal
}

func clixHeaderIsAnimated(raw []byte) bool {
	hdr := raw
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 {
		hdr = raw[:i+1]
	}
	return bytes.Contains(hdr, []byte("\nANIM=1\n"))
}
