package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "image/jpeg"

	"clix/archivecodec"

	"github.com/klauspost/compress/zstd"
	"github.com/spf13/pflag"
)

type RGBA struct{ R, G, B, A uint8 }

func (p RGBA) toColor() color.NRGBA { return color.NRGBA{R: p.R, G: p.G, B: p.B, A: p.A} }
func fromColor(c color.Color) RGBA {
	if nc, ok := c.(color.NRGBA); ok {
		return RGBA{nc.R, nc.G, nc.B, nc.A}
	}
	nc := color.NRGBAModel.Convert(c).(color.NRGBA)
	return RGBA{nc.R, nc.G, nc.B, nc.A}
}

const (
	encoderVersion          = "2.21"
	encoderAuxiliaryVersion = "2.A038.01.261119.K9ENUS@78ccb"
	clixVersion             = "3.0"
	blixVersion             = "3.0"
	blixLegacyVersion       = "2.1"
	trixVersion             = "1.0"
	vlixVersion             = "2.5"
	vlixCodecV1             = "VLIX1"
	vlixCodecV2             = "VLIX2"
	alixVersion             = "1.4"
	alixCodec               = "ALIX"
	alix2Codec              = "ALIX2"
	alix3Codec              = "ALIX3"
)

var PURE_COLOR_TOKENS = map[RGBA]string{{0, 0, 0, 255}: "K", {255, 255, 255, 255}: "W", {255, 0, 0, 255}: "R", {0, 255, 0, 255}: "G", {0, 0, 255, 255}: "B", {255, 255, 0, 255}: "Y", {255, 165, 0, 255}: "O", {128, 0, 128, 255}: "P"}
var NT_PURE_COLOR_TOKENS = map[RGBA]string{{0, 0, 0, 255}: "K", {255, 255, 255, 255}: "W", {255, 0, 0, 255}: "R", {0, 255, 0, 255}: "G", {0, 0, 255, 255}: "U", {255, 255, 0, 255}: "Y", {255, 165, 0, 255}: "O", {128, 0, 128, 255}: "P"}
var PURE_LOOKUP = func() map[string]RGBA {
	m := make(map[string]RGBA, len(PURE_COLOR_TOKENS))
	for k, v := range PURE_COLOR_TOKENS {
		m[v] = k
	}
	return m
}()
var NT_PURE_LOOKUP = func() map[string]RGBA {
	m := make(map[string]RGBA, len(NT_PURE_COLOR_TOKENS))
	for px, tok := range NT_PURE_COLOR_TOKENS {
		m[tok] = px
	}
	return m
}()

var vlxYCbCrLookup = func() [4][256]int32 {
	var t [4][256]int32
	for i := 0; i < 256; i++ {
		c := int32(i - 128)
		t[0][i] = 91881 * c
		t[1][i] = -46802 * c
		t[2][i] = -22554 * c
		t[3][i] = 116130 * c
	}
	return t
}()

func vlxYCbCrToRGB(y, cb, cr uint8) (uint8, uint8, uint8) {
	yy := int32(y) * 0x10101
	r := yy + vlxYCbCrLookup[0][cr]
	g := yy + vlxYCbCrLookup[1][cr] + vlxYCbCrLookup[2][cb]
	b := yy + vlxYCbCrLookup[3][cb]
	if uint32(r)&0xff000000 == 0 {
		r >>= 16
	} else {
		r = ^(r >> 31)
	}
	if uint32(g)&0xff000000 == 0 {
		g >>= 16
	} else {
		g = ^(g >> 31)
	}
	if uint32(b)&0xff000000 == 0 {
		b >>= 16
	} else {
		b = ^(b >> 31)
	}
	return uint8(r), uint8(g), uint8(b)
}

func isSpace(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }
func isDigit(b byte) bool { return b >= '0' && b <= '9' }
func isHexDigit(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'A' && b <= 'F') || (b >= 'a' && b <= 'f')
}
func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}
func isAllHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isHexDigit(s[i]) {
			return false
		}
	}
	return true
}

func hexNibble(b byte) (uint8, bool) {
	switch {
	case b >= '0' && b <= '9':
		return b - '0', true
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10, true
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10, true
	default:
		return 0, false
	}
}

func parseHexBytePair(s string, pos int) (uint8, bool) {
	if pos+2 > len(s) {
		return 0, false
	}
	hi, ok := hexNibble(s[pos])
	if !ok {
		return 0, false
	}
	lo, ok := hexNibble(s[pos+1])
	if !ok {
		return 0, false
	}
	return hi<<4 | lo, true
}

func channelRefValue(ref byte, vals *[4]uint8, channel int) (uint8, bool) {
	switch ref {
	case 'R':
		if channel > 0 {
			return vals[0], true
		}
	case 'G':
		if channel > 1 {
			return vals[1], true
		}
	case 'Z':
		if channel > 2 {
			return vals[2], true
		}
	}
	return 0, false
}

func scanCompactRGBALiteral(s string, pos int) (end int, hasRef bool, ok bool) {
	return scanCompactLiteral(s, pos, 4, true)
}

func scanCompactRGBLiteral(s string, pos int) (end int, hasRef bool, ok bool) {
	return scanCompactLiteral(s, pos, 3, false)
}

func scanCLIXShortToken(s string, pos int) (int, bool) {
	if pos >= len(s) {
		return pos, false
	}
	length := 0
	switch s[pos] {
	case 'g':
		length = 3
	case 'j':
		length = 5
	case 'q':
		length = 4
	case 'v':
		length = 5
	case 'd':
		length = 4
	case 'u', 'p', 'm':
		length = 4
	case 'l', 't', 'w', 'n':
		length = 4
	case 'c', 'k':
		length = 2
	default:
		return pos, false
	}
	if pos+length > len(s) {
		return pos, false
	}
	if strings.ContainsRune("ltwn", rune(s[pos])) {
		for _, ch := range []byte(s[pos+1 : pos+length]) {
			if clixDelta64Value(ch) < 0 {
				return pos, false
			}
		}
	} else if !isAllHex(s[pos+1 : pos+length]) {
		return pos, false
	}
	return pos + length, true
}

const clixHexUpper = "0123456789ABCDEF"

func clixDeltaToken(from, to RGBA) (string, bool) {
	if from.A != to.A {
		return "", false
	}
	dr := int(to.R) - int(from.R)
	dg := int(to.G) - int(from.G)
	db := int(to.B) - int(from.B)
	if dr < -8 || dr > 7 || dg < -8 || dg > 7 || db < -8 || db > 7 {
		return "", false
	}
	return string([]byte{'d', clixHexUpper[dr+8], clixHexUpper[dg+8], clixHexUpper[db+8]}), true
}

const clixDelta64Alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"

func clixDelta64Value(ch byte) int {
	return strings.IndexByte(clixDelta64Alphabet, ch)
}

func clixPredictAverage(left, above RGBA) RGBA {
	return RGBA{uint8((int(left.R) + int(above.R)) / 2), uint8((int(left.G) + int(above.G)) / 2), uint8((int(left.B) + int(above.B)) / 2), left.A}
}

func clixPaethByte(left, above, upperLeft uint8) uint8 {
	p := int(left) + int(above) - int(upperLeft)
	pa, pb, pc := absInt(p-int(left)), absInt(p-int(above)), absInt(p-int(upperLeft))
	if pa <= pb && pa <= pc {
		return left
	}
	if pb <= pc {
		return above
	}
	return upperLeft
}

func clixPredictPaeth(left, above, upperLeft RGBA) RGBA {
	return RGBA{clixPaethByte(left.R, above.R, upperLeft.R), clixPaethByte(left.G, above.G, upperLeft.G), clixPaethByte(left.B, above.B, upperLeft.B), left.A}
}

func clixPredictorDeltaToken(pred, to RGBA, smallPrefix, largePrefix byte) (string, bool) {
	if pred.A != to.A {
		return "", false
	}
	d := [3]int{int(to.R) - int(pred.R), int(to.G) - int(pred.G), int(to.B) - int(pred.B)}
	if d[0] >= -8 && d[0] <= 7 && d[1] >= -8 && d[1] <= 7 && d[2] >= -8 && d[2] <= 7 {
		return string([]byte{smallPrefix, clixHexUpper[d[0]+8], clixHexUpper[d[1]+8], clixHexUpper[d[2]+8]}), true
	}
	if d[0] < -32 || d[0] > 31 || d[1] < -32 || d[1] > 31 || d[2] < -32 || d[2] > 31 {
		return "", false
	}
	return string([]byte{largePrefix, clixDelta64Alphabet[d[0]+32], clixDelta64Alphabet[d[1]+32], clixDelta64Alphabet[d[2]+32]}), true
}

func clixBestSpatialDelta(decoded []RGBA, pos, width int, to RGBA) (string, bool) {
	x, y := pos%width, pos/width
	best := ""
	consider := func(pred RGBA, small, large byte) {
		if token, ok := clixPredictorDeltaToken(pred, to, small, large); ok && (best == "" || token < best) {
			best = token
		}
	}
	if x > 0 {
		consider(decoded[pos-1], 'd', 'l')
	}
	if y > 0 {
		consider(decoded[pos-width], 'u', 't')
	}
	if x > 0 && y > 0 {
		left, above, upperLeft := decoded[pos-1], decoded[pos-width], decoded[pos-width-1]
		consider(clixPredictPaeth(left, above, upperLeft), 'p', 'w')
		consider(clixPredictAverage(left, above), 'm', 'n')
	}
	return best, best != ""
}

func clixBestSpatialDeltaL1(decoded []RGBA, pos, width int, to RGBA) (string, bool) {
	x, y := pos%width, pos/width
	best := ""
	bestCost := int(^uint(0) >> 1)
	consider := func(pred RGBA, small, large byte) {
		if pred.A != to.A {
			return
		}
		dr := int(to.R) - int(pred.R)
		dg := int(to.G) - int(pred.G)
		db := int(to.B) - int(pred.B)
		l1 := absInt(dr) + absInt(dg) + absInt(db)
		if dr >= -8 && dr <= 7 && dg >= -8 && dg <= 7 && db >= -8 && db <= 7 {
			tok := string([]byte{small, clixHexUpper[dr+8], clixHexUpper[dg+8], clixHexUpper[db+8]})
			cost := l1
			if cost < bestCost || (cost == bestCost && (best == "" || tok < best)) {
				best = tok
				bestCost = cost
			}
			return
		}
		if dr >= -32 && dr <= 31 && dg >= -32 && dg <= 31 && db >= -32 && db <= 31 {
			tok := string([]byte{large, clixDelta64Alphabet[dr+32], clixDelta64Alphabet[dg+32], clixDelta64Alphabet[db+32]})
			cost := l1 + 1000
			if cost < bestCost || (cost == bestCost && (best == "" || tok < best)) {
				best = tok
				bestCost = cost
			}
		}
	}
	if x > 0 {
		consider(decoded[pos-1], 'd', 'l')
	}
	if y > 0 {
		consider(decoded[pos-width], 'u', 't')
	}
	if x > 0 && y > 0 {
		left, above, upperLeft := decoded[pos-1], decoded[pos-width], decoded[pos-width-1]
		consider(clixPredictPaeth(left, above, upperLeft), 'p', 'w')
		consider(clixPredictAverage(left, above), 'm', 'n')
	}
	return best, best != ""
}

func clixIsDeltaToken(token string) bool {
	return len(token) == 4 && strings.ContainsRune("dupmltwn", rune(token[0]))
}

func clixDecodeDeltaComponents(token string) ([3]int, error) {
	var delta [3]int
	if !clixIsDeltaToken(token) {
		return delta, fmt.Errorf("invalid delta token %q", token)
	}
	if strings.ContainsRune("dupm", rune(token[0])) {
		for i := range delta {
			nibble, ok := hexNibble(token[i+1])
			if !ok {
				return delta, fmt.Errorf("invalid delta token %q", token)
			}
			delta[i] = int(nibble) - 8
		}
		return delta, nil
	}
	for i := range delta {
		value := clixDelta64Value(token[i+1])
		if value < 0 {
			return delta, fmt.Errorf("invalid large delta token %q", token)
		}
		delta[i] = value - 32
	}
	return delta, nil
}

func clixCacheTouch(cache []RGBA, px RGBA) []RGBA {
	found := -1
	for i, cached := range cache {
		if cached == px {
			found = i
			break
		}
	}
	if found == 0 {
		return cache
	}
	if found > 0 {
		copy(cache[1:found+1], cache[:found])
		cache[0] = px
		return cache
	}
	if len(cache) < 16 {
		cache = append(cache, RGBA{})
	}
	copy(cache[1:], cache[:len(cache)-1])
	cache[0] = px
	return cache
}

func clixCacheIndex(cache []RGBA, px RGBA) int {
	for i, cached := range cache {
		if cached == px {
			return i
		}
	}
	return -1
}

func clixBuildPalette(pixels []RGBA, tokenFor func(RGBA) string) ([]RGBA, map[RGBA]int) {
	counts := make(map[RGBA]int)
	for _, px := range pixels {
		counts[px]++
	}
	type entry struct {
		px      RGBA
		count   int
		savings int
	}
	entries := make([]entry, 0, len(counts))
	for px, count := range counts {
		perUse := len(tokenFor(px)) - 2
		savings := perUse*count - 9
		if perUse > 0 && savings > 0 {
			entries = append(entries, entry{px: px, count: count, savings: savings})
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].savings != entries[j].savings {
			return entries[i].savings > entries[j].savings
		}
		return packRGBA(entries[i].px) < packRGBA(entries[j].px)
	})
	if len(entries) > 16 {
		entries = entries[:16]
	}
	palette := make([]RGBA, len(entries))
	indices := make(map[RGBA]int, len(entries))
	for i, entry := range entries {
		palette[i] = entry.px
		indices[entry.px] = i
	}
	return palette, indices
}

func scanCLIXRowCopy(s string, pos int) (int, bool) {
	if pos >= len(s) || s[pos] != 'V' {
		return pos, false
	}
	j := pos + 1
	start := j
	for j < len(s) && isDigit(s[j]) {
		j++
	}
	if j == start || j >= len(s) || s[j] != ';' {
		return pos, false
	}
	return j + 1, true
}

func scanCompactLiteral(s string, pos, channels int, allowDelimitedRGB bool) (end int, hasRef bool, ok bool) {
	var vals [4]uint8
	v, ok := parseHexBytePair(s, pos)
	if !ok {
		return pos, false, false
	}
	vals[0] = v
	pos += 2
	for channel := 1; channel < channels; channel++ {
		if allowDelimitedRGB && channel == 3 && (pos >= len(s) || isSpace(s[pos]) || s[pos] == '*' || s[pos] == ')') {
			return pos, hasRef, true
		}
		if pos >= len(s) {
			return pos, hasRef, false
		}
		if v, ok := channelRefValue(s[pos], &vals, channel); ok {
			vals[channel] = v
			hasRef = true
			pos++
			continue
		}
		v, ok := parseHexBytePair(s, pos)
		if !ok {
			return pos, hasRef, false
		}
		vals[channel] = v
		pos += 2
	}
	return pos, hasRef, true
}
func rgbaToCompactHex(px RGBA) string {
	return string([]byte{
		clixHexUpper[px.R>>4], clixHexUpper[px.R&15],
		clixHexUpper[px.G>>4], clixHexUpper[px.G&15],
		clixHexUpper[px.B>>4], clixHexUpper[px.B&15],
		clixHexUpper[px.A>>4], clixHexUpper[px.A&15],
	})
}

func rgbaToCompactRefToken(px RGBA) string {
	vals := [4]uint8{px.R, px.G, px.B, px.A}
	refs := [4]byte{'R', 'G', 'Z', 0}
	var buf [8]byte
	buf[0] = clixHexUpper[vals[0]>>4]
	buf[1] = clixHexUpper[vals[0]&15]
	n := 2
	for i := 1; i < 4; i++ {
		ref := byte(0)
		for j := 0; j < i; j++ {
			if vals[i] == vals[j] {
				ref = refs[j]
				break
			}
		}
		if ref != 0 {
			buf[n] = ref
			n++
		} else {
			buf[n] = clixHexUpper[vals[i]>>4]
			buf[n+1] = clixHexUpper[vals[i]&15]
			n += 2
		}
	}
	return string(buf[:n])
}

func rgbaToToken(px RGBA) string {
	if tok, ok := PURE_COLOR_TOKENS[px]; ok {
		return tok
	}
	return rgbaToCompactRefToken(px)
}

func rgbaToCLIXToken(px RGBA) string {
	if tok, ok := PURE_COLOR_TOKENS[px]; ok {
		return tok
	}
	if px.R == px.G && px.G == px.B {
		if px.A == 0xFF {
			return string([]byte{'g', clixHexUpper[px.R>>4], clixHexUpper[px.R&15]})
		}
		return string([]byte{'j', clixHexUpper[px.R>>4], clixHexUpper[px.R&15], clixHexUpper[px.A>>4], clixHexUpper[px.A&15]})
	}
	if px.R>>4 == px.R&0xF && px.G>>4 == px.G&0xF && px.B>>4 == px.B&0xF {
		if px.A == 0xFF {
			return string([]byte{'q', clixHexUpper[px.R&0xF], clixHexUpper[px.G&0xF], clixHexUpper[px.B&0xF]})
		}
		if px.A>>4 == px.A&0xF {
			return string([]byte{'v', clixHexUpper[px.R&0xF], clixHexUpper[px.G&0xF], clixHexUpper[px.B&0xF], clixHexUpper[px.A&0xF]})
		}
	}
	if px.A == 0xFF {
		return string([]byte{
			clixHexUpper[px.R>>4], clixHexUpper[px.R&15],
			clixHexUpper[px.G>>4], clixHexUpper[px.G&15],
			clixHexUpper[px.B>>4], clixHexUpper[px.B&15],
		})
	}
	return rgbaToCompactRefToken(px)
}

func rgbaToCLIXLegacyToken(px RGBA) string {
	if tok, ok := PURE_COLOR_TOKENS[px]; ok {
		return tok
	}
	if px.A == 0xFF {
		return string([]byte{
			clixHexUpper[px.R>>4], clixHexUpper[px.R&15],
			clixHexUpper[px.G>>4], clixHexUpper[px.G&15],
			clixHexUpper[px.B>>4], clixHexUpper[px.B&15],
		})
	}
	return rgbaToCompactRefToken(px)
}

func rgbaToCLIXRGBToken(px RGBA) string {
	if tok, ok := NT_PURE_COLOR_TOKENS[px]; ok {
		return tok
	}
	if px.R == px.G && px.G == px.B {
		return string([]byte{'g', clixHexUpper[px.R>>4], clixHexUpper[px.R&15]})
	}
	if px.R>>4 == px.R&0xF && px.G>>4 == px.G&0xF && px.B>>4 == px.B&0xF {
		return string([]byte{'q', clixHexUpper[px.R&0xF], clixHexUpper[px.G&0xF], clixHexUpper[px.B&0xF]})
	}
	return rgbaToCLIXLegacyRGBToken(px)
}

func rgbaToCLIXLegacyRGBToken(px RGBA) string {
	if tok, ok := NT_PURE_COLOR_TOKENS[px]; ok {
		return tok
	}
	vals := [3]uint8{px.R, px.G, px.B}
	refs := [3]byte{'R', 'G', 0}
	var buf [6]byte
	buf[0] = clixHexUpper[vals[0]>>4]
	buf[1] = clixHexUpper[vals[0]&15]
	n := 2
	for i := 1; i < 3; i++ {
		ref := byte(0)
		for j := 0; j < i; j++ {
			if vals[i] == vals[j] {
				ref = refs[j]
				break
			}
		}
		if ref != 0 {
			buf[n] = ref
			n++
		} else {
			buf[n] = clixHexUpper[vals[i]>>4]
			buf[n+1] = clixHexUpper[vals[i]&15]
			n += 2
		}
	}
	return string(buf[:n])
}

var macroNameAlphabet = []rune{
	'A', 'B', 'C', 'D', 'E', 'F', 'G', 'H', 'I', 'J', 'K', 'L', 'M', 'N', 'O', 'P', 'Q', 'R', 'S', 'T', 'U', 'V', 'W', 'X', 'Y', 'Z',
	'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', 'j', 'k', 'l', 'm', 'n', 'o', 'p', 'q', 'r', 's', 't', 'u', 'v', 'w', 'x', 'y', 'z',
	'0', '1', '2', '3', '4', '5', '6', '7', '8', '9',
	'!', '@', '$', '%', '^', '&', '-', '_', '=', '+', ';', ':', ',', '.', '/', '?', '<', '>', '[', ']', '{', '}', '|', '~', '`',
}

func generateMacroNames(n int) []string {
	names := make([]string, 0, n)
	for _, r := range macroNameAlphabet {
		names = append(names, "M"+string(r))
		if len(names) == n {
			return names
		}
	}
	return names
}

func tokenizeLine(s string, rgbOnly ...bool) ([]string, error) {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	var tokens []string
	i := 0
	n := len(s)
	readRepeat := func(j int) (int, bool) {
		if j < n && s[j] == '*' {
			j++
			start := j
			for j < n && isDigit(s[j]) {
				j++
			}
			if start == j {
				return j, false
			}
			return j, true
		}
		return j, false
	}
	for i < n {
		for i < n && isSpace(s[i]) {
			i++
		}
		if i >= n {
			break
		}
		if s[i] == '(' {
			depth := 0
			j := i
			for j < n {
				c := s[j]
				if c == '(' {
					depth++
				} else if c == ')' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
			if depth != 0 {
				return nil, fmt.Errorf("unbalanced parentheses at: %q", s[i:])
			}
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if strings.HasPrefix(s[i:], "BG") {
			j := i + 2
			j, _ = readRepeat(j)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if j, ok := scanCLIXShortToken(s, i); ok {
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if j, ok := scanCLIXRowCopy(s, i); ok {
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if s[i] == 'S' || (!nt && (s[i] == 'K' || s[i] == 'W' || s[i] == 'R' || s[i] == 'G' || s[i] == 'B' || s[i] == 'Y' || s[i] == 'O' || s[i] == 'P')) || (nt && strings.ContainsRune("KWRGUYOP", rune(s[i]))) {
			if isHexDigit(s[i]) && i+1 < n && isHexDigit(s[i+1]) {
			} else {
				j := i + 1
				j, _ = readRepeat(j)
				tokens = append(tokens, s[i:j])
				i = j
				continue
			}
		}
		if s[i] == '#' {
			j := i + 1
			for j < n && !isSpace(s[j]) {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if isHexDigit(s[i]) {
			start := i
			parsed := false
			for i < n && isHexDigit(s[i]) {
				var j int
				var ok bool
				if nt {
					j, _, ok = scanCompactRGBLiteral(s, i)
				} else {
					j, _, ok = scanCompactRGBALiteral(s, i)
				}
				if !ok {
					break
				}
				k, repeated := readRepeat(j)
				tok := s[i:j]
				if repeated {
					tok = s[i:k]
				}
				tokens = append(tokens, tok)
				i = k
				parsed = true
				if repeated {
					break
				}
			}
			if parsed {
				continue
			}
			j := start
			for j < n && isHexDigit(s[j]) {
				j++
			}
			return nil, fmt.Errorf("bad compact RGBA token at: %q", s[start:j])
		}
		j := i
		for j < n && !isSpace(s[j]) {
			j++
		}
		tokens = append(tokens, s[i:j])
		i = j
	}
	return tokens, nil
}

func expandGroupToken(token string, rgbOnly ...bool) ([]string, error) {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	token = strings.TrimSpace(token)
	count := 1
	var inner string
	if strings.Contains(token, ")*") {
		pos := strings.LastIndex(token, ")*")
		inner = token[1:pos]
		cntStr := token[pos+2:]
		if !isAllDigits(cntStr) {
			return nil, fmt.Errorf("bad repeat in %q", token)
		}
		v, _ := strconv.Atoi(cntStr)
		count = v
	} else {
		r := strings.LastIndexByte(token, ')')
		if r == -1 {
			return nil, fmt.Errorf("malformed group: %s", token)
		}
		inner = token[1:r]
		tail := token[r+1:]
		if strings.HasPrefix(tail, "*") {
			cnt := tail[1:]
			if !isAllDigits(cnt) {
				return nil, fmt.Errorf("bad repeat in %q", token)
			}
			v, _ := strconv.Atoi(cnt)
			count = v
		}
	}
	innerTokens, err := tokenizeLine(inner, nt)
	if err != nil {
		return nil, err
	}
	expandedInner, err := expandTokens(innerTokens, nt)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(expandedInner)*count)
	for i := 0; i < count; i++ {
		out = append(out, expandedInner...)
	}
	return out, nil
}

func expandSimpleOrRepeatToken(token string) []string {
	if strings.Contains(token, "*") && !strings.HasPrefix(token, "(") {
		i := strings.LastIndexByte(token, '*')
		if i >= 0 && i+1 < len(token) {
			base := token[:i]
			cnt := token[i+1:]
			if isAllDigits(cnt) {
				n, _ := strconv.Atoi(cnt)
				if n > 0 {
					out := make([]string, n)
					for k := 0; k < n; k++ {
						out[k] = base
					}
					return out
				}
			}
		}
	}
	return []string{token}
}

func expandTokens(tokens []string, rgbOnly ...bool) ([]string, error) {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	out := make([]string, 0, len(tokens))
	for _, t := range tokens {
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "(") {
			exp, err := expandGroupToken(t, nt)
			if err != nil {
				return nil, err
			}
			out = append(out, exp...)
		} else {
			out = append(out, expandSimpleOrRepeatToken(t)...)
		}
	}
	return out, nil
}

func rleTokens(tokens []string) []string {
	if len(tokens) == 0 {
		return nil
	}
	out := make([]string, 0, len(tokens))
	prev := tokens[0]
	prevEmit := tokens[0]
	count := 1
	for _, t := range tokens[1:] {
		canon := t
		if t == "S" {
			canon = prev
		}
		if canon == prev {
			count++
		} else {
			if count > 1 {
				out = append(out, prevEmit+"*"+strconv.Itoa(count))
			} else {
				out = append(out, prevEmit)
			}
			prev = canon
			prevEmit = t
			count = 1
		}
	}
	if count > 1 {
		out = append(out, prevEmit+"*"+strconv.Itoa(count))
	} else {
		out = append(out, prevEmit)
	}
	return out
}

func rleCLIXContextSafe(tokens []string) []string {
	out := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); {
		if tokens[i] != "S" && tokens[i] != "c0" {
			out = append(out, tokens[i])
			i++
			continue
		}
		j := i + 1
		for j < len(tokens) && tokens[j] == tokens[i] {
			j++
		}
		if tokens[i] == "S" && len(out) > 0 {
			previous := out[len(out)-1]
			_, literal := clixLiteralCanonicalHex(previous)
			_, pure := PURE_LOOKUP[previous]
			isPalette := len(previous) == 2 && previous[0] == 'k'
			if literal || pure || previous == "BG" || isPalette {
				out[len(out)-1] = previous + "*" + strconv.Itoa(j-i+1)
				i = j
				continue
			}
		}
		if j-i > 1 {
			out = append(out, tokens[i]+"*"+strconv.Itoa(j-i))
		} else {
			out = append(out, tokens[i])
		}
		i = j
	}
	return out
}

func sequenceRLE(tokens []string, maxSeqLen int, compactGroups ...bool) []string {
	compact := len(compactGroups) > 0 && compactGroups[0]
	joinSequence := func(seq []string) string {
		if !compact {
			return strings.Join(seq, " ")
		}
		var b strings.Builder
		for i, tok := range seq {
			if i > 0 {
				prev := seq[i-1]
				star := strings.LastIndexByte(prev, '*')
				if star >= 0 && star+1 < len(prev) && isAllDigits(prev[star+1:]) && len(tok) > 0 && isDigit(tok[0]) {
					b.WriteByte(' ')
				}
			}
			b.WriteString(tok)
		}
		return b.String()
	}
	if maxSeqLen <= 0 {
		maxSeqLen = 64
	}
	n := len(tokens)
	if n == 0 {
		return []string{}
	}
	ids := make([]int32, n)
	idOf := make(map[string]int32, n)
	for i, t := range tokens {
		id, ok := idOf[t]
		if !ok {
			id = int32(len(idOf))
			idOf[t] = id
		}
		ids[i] = id
	}
	equalRun := func(a, b, L int) bool {
		for k := 0; k < L; k++ {
			if ids[a+k] != ids[b+k] {
				return false
			}
		}
		return true
	}
	out := make([]string, 0, n)
	i := 0
	for i < n {
		bestLen, bestCount, bestSavings := 1, 1, 0
		limit := maxSeqLen
		if rem := n - i; rem < limit {
			limit = rem
		}
		for L := 1; L <= limit; L++ {
			count := 1
			j := i + L
			for j+L <= n && equalRun(i, j, L) {
				count++
				j += L
			}
			if count > 1 {
				innerLen := len(joinSequence(tokens[i : i+L]))
				rawLen := 0
				for _, tok := range tokens[i : i+L] {
					rawLen += len(tok)
				}
				rawLen *= count
				encodedLen := innerLen + len(strconv.Itoa(count)) + 3
				savings := rawLen - encodedLen
				if savings > bestSavings || (savings == bestSavings && savings > 0 && L*count > bestLen*bestCount) {
					bestLen, bestCount, bestSavings = L, count, savings
				}
			}
		}
		if bestSavings > 0 {
			out = append(out, fmt.Sprintf("(%s)*%d", joinSequence(tokens[i:i+bestLen]), bestCount))
			i += bestLen * bestCount
		} else {
			out = append(out, tokens[i])
			i++
		}
	}
	return out
}

func tokensToLines(tokens []string, perLine int) []string {
	if perLine <= 0 {
		perLine = len(tokens)
	}
	lines := make([]string, 0, (len(tokens)+perLine-1)/perLine)
	for i := 0; i < len(tokens); i += perLine {
		end := i + perLine
		if end > len(tokens) {
			end = len(tokens)
		}
		lines = append(lines, strings.Join(tokens[i:end], ""))
	}
	return lines
}

func tokenizeLineWithMacros(s string, macroNames map[string]struct{}, rgbOnly ...bool) ([]string, error) {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	if len(macroNames) == 0 {
		return tokenizeLine(s, nt)
	}
	var tokens []string
	i := 0
	n := len(s)
	readRepeat := func(j int) (int, bool) {
		if j < n && s[j] == '*' {
			j++
			start := j
			for j < n && isDigit(s[j]) {
				j++
			}
			if start == j {
				return j, false
			}
			return j, true
		}
		return j, false
	}
	for i < n {
		for i < n && isSpace(s[i]) {
			i++
		}
		if i >= n {
			break
		}
		if s[i] == '(' {
			depth := 0
			j := i
			for j < n {
				c := s[j]
				if c == '(' {
					depth++
				} else if c == ')' {
					depth--
					if depth == 0 {
						j++
						break
					}
				}
				j++
			}
			if depth != 0 {
				return nil, fmt.Errorf("unbalanced parentheses at: %q", s[i:])
			}
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if strings.HasPrefix(s[i:], "BG") {
			j := i + 2
			j, _ = readRepeat(j)
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if j, ok := scanCLIXShortToken(s, i); ok {
			k, _ := readRepeat(j)
			tokens = append(tokens, s[i:k])
			i = k
			continue
		}
		if j, ok := scanCLIXRowCopy(s, i); ok {
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if s[i] == 'S' || (!nt && (s[i] == 'K' || s[i] == 'W' || s[i] == 'R' || s[i] == 'G' || s[i] == 'B' || s[i] == 'Y' || s[i] == 'O' || s[i] == 'P')) || (nt && strings.ContainsRune("KWRGUYOP", rune(s[i]))) {
			if isHexDigit(s[i]) && i+1 < n && isHexDigit(s[i+1]) {
			} else {
				j := i + 1
				j, _ = readRepeat(j)
				tokens = append(tokens, s[i:j])
				i = j
				continue
			}
		}
		if s[i] == '#' {
			j := i + 1
			for j < n && !isSpace(s[j]) {
				j++
			}
			tokens = append(tokens, s[i:j])
			i = j
			continue
		}
		if isHexDigit(s[i]) {
			start := i
			parsed := false
			for i < n && isHexDigit(s[i]) {
				var j int
				var ok bool
				if nt {
					j, _, ok = scanCompactRGBLiteral(s, i)
				} else {
					j, _, ok = scanCompactRGBALiteral(s, i)
				}
				if !ok {
					break
				}
				k, repeated := readRepeat(j)
				tok := s[i:j]
				if repeated {
					tok = s[i:k]
				}
				tokens = append(tokens, tok)
				i = k
				parsed = true
				if repeated {
					break
				}
			}
			if parsed {
				continue
			}
			j := start
			for j < n && isHexDigit(s[j]) {
				j++
			}
			return nil, fmt.Errorf("bad compact RGBA token at: %q", s[start:j])
		}
		if s[i] == 'M' {
			matched := ""
			if i+3 <= n {
				cand := s[i : i+3]
				if _, ok := macroNames[cand]; ok {
					matched = cand
					i += 3
				}
			}
			if matched == "" && i+2 <= n {
				cand := s[i : i+2]
				if _, ok := macroNames[cand]; ok {
					matched = cand
					i += 2
				}
			}
			if matched == "" {
				return nil, fmt.Errorf("unknown macro at: %q", s[i:])
			}
			j := i
			j, _ = readRepeat(j)
			tokens = append(tokens, matched+s[i:j])
			i = j
			continue
		}
		j := i
		for j < n && !isSpace(s[j]) {
			j++
		}
		tokens = append(tokens, s[i:j])
		i = j
	}
	return tokens, nil
}

func equalSlice(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func packRGBA(p RGBA) uint32 { return uint32(p.R)<<24 | uint32(p.G)<<16 | uint32(p.B)<<8 | uint32(p.A) }
func unpackRGBA(u uint32) RGBA {
	return RGBA{uint8(u >> 24), uint8(u >> 16), uint8(u >> 8), uint8(u)}
}

func detectBackground(pixels []RGBA) (RGBA, float64) {
	counts := make(map[uint32]int)
	for _, px := range pixels {
		counts[packRGBA(px)]++
	}
	var maxKey uint32
	maxCnt := -1
	for k, c := range counts {
		if c > maxCnt {
			maxCnt = c
			maxKey = k
		}
	}
	bg := unpackRGBA(maxKey)
	share := float64(maxCnt) / float64(len(pixels))
	return bg, share
}

func clixBaseCandidates(pixels []RGBA, limit int) []RGBA {
	counts := make(map[uint32]int)
	for _, px := range pixels {
		counts[packRGBA(px)]++
	}
	type candidate struct {
		key   uint32
		count int
	}
	candidates := make([]candidate, 0, len(counts))
	for key, count := range counts {
		candidates = append(candidates, candidate{key: key, count: count})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].count != candidates[j].count {
			return candidates[i].count > candidates[j].count
		}
		return candidates[i].key < candidates[j].key
	})
	if limit > 0 && len(candidates) > limit {
		candidates = candidates[:limit]
	}
	out := make([]RGBA, len(candidates))
	for i, c := range candidates {
		out[i] = unpackRGBA(c.key)
	}
	return out
}

type clixRectRunKey struct {
	color uint32
	x0    int
	x1    int
}

type clixRect struct {
	x     int
	y     int
	w     int
	h     int
	color RGBA
}

type clixComponent struct {
	x0    int
	y0    int
	w     int
	h     int
	color RGBA
	mask  []bool
}

func clixEllipseContains(localX, localY, w, h int) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	dx := int64(2*localX + 1 - w)
	dy := int64(2*localY + 1 - h)
	ww := int64(w)
	hh := int64(h)
	lhs := dx*dx*hh*hh + dy*dy*ww*ww
	rhs := ww * ww * hh * hh
	return lhs <= rhs
}

func clixRoundedRectContains(localX, localY, w, h, radius int) bool {
	if w <= 0 || h <= 0 || localX < 0 || localY < 0 || localX >= w || localY >= h {
		return false
	}
	radius = clampInt(radius, 0, minInt(w, h)/2)
	if radius == 0 || (localX >= radius && localX < w-radius) || (localY >= radius && localY < h-radius) {
		return true
	}
	cx := 2*radius - 1
	if localX >= w-radius {
		cx = 2*(w-radius) - 1
	}
	cy := 2*radius - 1
	if localY >= h-radius {
		cy = 2*(h-radius) - 1
	}
	dx, dy := 2*localX-cx, 2*localY-cy
	return dx*dx+dy*dy <= 4*radius*radius
}

func clixLineContains(x, y, x0, y0, x1, y1, thickness int) bool {
	if thickness <= 0 {
		return false
	}
	px, py := float64(x), float64(y)
	ax, ay := float64(x0), float64(y0)
	dx, dy := float64(x1-x0), float64(y1-y0)
	den := dx*dx + dy*dy
	t := 0.0
	if den > 0 {
		t = ((px-ax)*dx + (py-ay)*dy) / den
	}
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	ex, ey := px-(ax+t*dx), py-(ay+t*dy)
	r := float64(thickness) / 2
	return ex*ex+ey*ey <= r*r+1e-12
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clixTriangleContains(localX, localY, w, h, orient int) bool {
	if w <= 0 || h <= 0 {
		return false
	}
	fx := float64(2*localX+1) / float64(2*w)
	fy := float64(2*localY+1) / float64(2*h)
	const eps = 1e-12
	switch orient {
	case 0:
		return fy <= 1.0-fx+eps
	case 1:
		return fy <= fx+eps
	case 2:
		return fy+eps >= fx
	case 3:
		return fy+eps >= 1.0-fx
	case 4:
		return math.Abs(fx-0.5) <= fy*0.5+eps
	case 5:
		return math.Abs(fy-0.5) <= fx*0.5+eps
	case 6:
		return math.Abs(fx-0.5) <= (1.0-fy)*0.5+eps
	case 7:
		return math.Abs(fy-0.5) <= (1.0-fx)*0.5+eps
	default:
		return false
	}
}

func clixMatchEllipseMask(mask []bool, w, h int) bool {
	if w <= 0 || h <= 0 || len(mask) != w*h {
		return false
	}
	for y := 0; y < h; y++ {
		rowOff := y * w
		for x := 0; x < w; x++ {
			if mask[rowOff+x] != clixEllipseContains(x, y, w, h) {
				return false
			}
		}
	}
	return true
}

func clixMatchTriangleMask(mask []bool, w, h int) (int, bool) {
	if w <= 0 || h <= 0 || len(mask) != w*h {
		return 0, false
	}
	for orient := 0; orient < 8; orient++ {
		ok := true
		for y := 0; y < h && ok; y++ {
			rowOff := y * w
			for x := 0; x < w; x++ {
				if mask[rowOff+x] != clixTriangleContains(x, y, w, h, orient) {
					ok = false
					break
				}
			}
		}
		if ok {
			return orient, true
		}
	}
	return 0, false
}

func clixMatchRoundedRectMask(mask []bool, w, h int) (int, bool) {
	for radius := 1; radius <= minInt(w, h)/2; radius++ {
		ok := true
		for y := 0; y < h && ok; y++ {
			for x := 0; x < w; x++ {
				if mask[y*w+x] != clixRoundedRectContains(x, y, w, h, radius) {
					ok = false
					break
				}
			}
		}
		if ok {
			return radius, true
		}
	}
	return 0, false
}

type clixLineSpec struct{ x0, y0, x1, y1, thickness int }

func clixMatchLineMask(c clixComponent) (clixLineSpec, bool) {
	maxT := minInt(32, maxInt(c.w, c.h))
	for t := 1; t <= maxT; t++ {
		r := t / 2
		cx, cy := c.x0+(c.w-1)/2, c.y0+(c.h-1)/2
		left, right := c.x0+r, c.x0+c.w-1-r
		top, bottom := c.y0+r, c.y0+c.h-1-r
		cands := [][4]int{{left, cy, right, cy}, {cx, top, cx, bottom}, {left, top, right, bottom}, {left, bottom, right, top}}
		for _, q := range cands {
			if q[0] > q[2] || q[1] > c.y0+c.h-1 || q[3] < c.y0 {
				continue
			}
			ok := true
			for y := 0; y < c.h && ok; y++ {
				for x := 0; x < c.w; x++ {
					if c.mask[y*c.w+x] != clixLineContains(c.x0+x, c.y0+y, q[0], q[1], q[2], q[3], t) {
						ok = false
						break
					}
				}
			}
			if ok {
				return clixLineSpec{q[0], q[1], q[2], q[3], t}, true
			}
		}
	}
	return clixLineSpec{}, false
}

func buildCLIXComponentsForBase(pixels []RGBA, width, height int, base RGBA) []clixComponent {
	total := width * height
	if width <= 0 || height <= 0 || len(pixels) != total {
		return nil
	}
	visited := make([]bool, total)
	comps := make([]clixComponent, 0)
	for idx := 0; idx < total; idx++ {
		if visited[idx] || pixels[idx] == base {
			continue
		}
		color := pixels[idx]
		queue := []int{idx}
		visited[idx] = true
		cells := make([]int, 0, 64)
		x0, y0 := idx%width, idx/width
		x1, y1 := x0, y0
		for q := 0; q < len(queue); q++ {
			cur := queue[q]
			cells = append(cells, cur)
			x := cur % width
			y := cur / width
			if x < x0 {
				x0 = x
			}
			if x > x1 {
				x1 = x
			}
			if y < y0 {
				y0 = y
			}
			if y > y1 {
				y1 = y
			}
			if x > 0 {
				n := cur - 1
				if !visited[n] && pixels[n] == color {
					visited[n] = true
					queue = append(queue, n)
				}
			}
			if x+1 < width {
				n := cur + 1
				if !visited[n] && pixels[n] == color {
					visited[n] = true
					queue = append(queue, n)
				}
			}
			if y > 0 {
				n := cur - width
				if !visited[n] && pixels[n] == color {
					visited[n] = true
					queue = append(queue, n)
				}
			}
			if y+1 < height {
				n := cur + width
				if !visited[n] && pixels[n] == color {
					visited[n] = true
					queue = append(queue, n)
				}
			}
			for _, d := range [][2]int{{-1, -1}, {1, -1}, {-1, 1}, {1, 1}} {
				nx, ny := x+d[0], y+d[1]
				if nx < 0 || nx >= width || ny < 0 || ny >= height {
					continue
				}
				n := ny*width + nx
				if !visited[n] && pixels[n] == color {
					visited[n] = true
					queue = append(queue, n)
				}
			}
		}
		w := x1 - x0 + 1
		h := y1 - y0 + 1
		mask := make([]bool, w*h)
		for _, c := range cells {
			x := c%width - x0
			y := c/width - y0
			mask[y*w+x] = true
		}
		comps = append(comps, clixComponent{
			x0:    x0,
			y0:    y0,
			w:     w,
			h:     h,
			color: color,
			mask:  mask,
		})
	}
	return comps
}

func buildCLIXRectanglesForMask(mask []bool, bx, by, bw, bh int, color RGBA) []clixRect {
	if bw <= 0 || bh <= 0 || len(mask) != bw*bh {
		return nil
	}
	rects := make([]clixRect, 0, bh)
	active := make(map[[2]int]int)
	for y := 0; y < bh; y++ {
		next := make(map[[2]int]int)
		rowOff := y * bw
		for x := 0; x < bw; {
			if !mask[rowOff+x] {
				x++
				continue
			}
			x0 := x
			x++
			for x < bw && mask[rowOff+x] {
				x++
			}
			x1 := x - 1
			key := [2]int{x0, x1}
			if idx, ok := active[key]; ok {
				rects[idx].h++
				next[key] = idx
				continue
			}
			rects = append(rects, clixRect{
				x:     bx + x0,
				y:     by + y,
				w:     x1 - x0 + 1,
				h:     1,
				color: color,
			})
			next[key] = len(rects) - 1
		}
		active = next
	}
	return rects
}

func buildCLIXApproxEllipsePatchTokens(c clixComponent, fillToken, baseToken string, allowLossySnap bool) ([]string, int, bool) {
	area := c.w * c.h
	if area <= 0 || len(c.mask) != area {
		return nil, 0, false
	}
	extra := make([]bool, area)
	miss := make([]bool, area)
	xor := 0
	for y := 0; y < c.h; y++ {
		rowOff := y * c.w
		for x := 0; x < c.w; x++ {
			i := rowOff + x
			inE := clixEllipseContains(x, y, c.w, c.h)
			inM := c.mask[i]
			if inE != inM {
				xor++
				if inE {
					extra[i] = true
				} else {
					miss[i] = true
				}
			}
		}
	}
	if xor == 0 {
		return nil, 0, false
	}
	if allowLossySnap && xor <= 256 && xor*500 <= area {
		return []string{fmt.Sprintf("@C,%d,%d,%d,%d=%s", c.x0, c.y0, c.w, c.h, fillToken)}, 1, true
	}
	if xor > 4096 || xor*20 > area {
		return nil, 0, false
	}
	extraRects := buildCLIXRectanglesForMask(extra, c.x0, c.y0, c.w, c.h, c.color)
	missRects := buildCLIXRectanglesForMask(miss, c.x0, c.y0, c.w, c.h, c.color)
	tokens := make([]string, 0, 1+len(extraRects)+len(missRects))
	tokens = append(tokens, fmt.Sprintf("@C,%d,%d,%d,%d=%s", c.x0, c.y0, c.w, c.h, fillToken))
	for _, r := range extraRects {
		tokens = append(tokens, fmt.Sprintf("@%d,%d,%d,%d=%s", r.x, r.y, r.w, r.h, baseToken))
	}
	for _, r := range missRects {
		tokens = append(tokens, fmt.Sprintf("@%d,%d,%d,%d=%s", r.x, r.y, r.w, r.h, fillToken))
	}
	return tokens, len(tokens), true
}

func buildCLIXApproxTrianglePatchTokens(c clixComponent, fillToken, baseToken string, allowLossySnap bool) ([]string, int, bool) {
	area := c.w * c.h
	if area <= 0 || len(c.mask) != area {
		return nil, 0, false
	}
	bestOrient := -1
	bestXor := area + 1
	var bestExtra, bestMiss []bool
	for orient := 0; orient < 8; orient++ {
		extra := make([]bool, area)
		miss := make([]bool, area)
		xor := 0
		for y := 0; y < c.h; y++ {
			rowOff := y * c.w
			for x := 0; x < c.w; x++ {
				i := rowOff + x
				inT := clixTriangleContains(x, y, c.w, c.h, orient)
				inM := c.mask[i]
				if inT != inM {
					xor++
					if inT {
						extra[i] = true
					} else {
						miss[i] = true
					}
				}
			}
		}
		if xor < bestXor {
			bestXor = xor
			bestOrient = orient
			bestExtra = extra
			bestMiss = miss
		}
	}
	if bestOrient < 0 || bestXor == 0 {
		return nil, 0, false
	}
	if allowLossySnap && bestXor <= 8192 && bestXor*20 <= area {
		return []string{fmt.Sprintf("@T,%d,%d,%d,%d,%d=%s", c.x0, c.y0, c.w, c.h, bestOrient, fillToken)}, 1, true
	}
	if bestXor > 16384 || bestXor*4 > area {
		return nil, 0, false
	}
	extraRects := buildCLIXRectanglesForMask(bestExtra, c.x0, c.y0, c.w, c.h, c.color)
	missRects := buildCLIXRectanglesForMask(bestMiss, c.x0, c.y0, c.w, c.h, c.color)
	tokens := make([]string, 0, 1+len(extraRects)+len(missRects))
	tokens = append(tokens, fmt.Sprintf("@T,%d,%d,%d,%d,%d=%s", c.x0, c.y0, c.w, c.h, bestOrient, fillToken))
	for _, r := range extraRects {
		tokens = append(tokens, fmt.Sprintf("@%d,%d,%d,%d=%s", r.x, r.y, r.w, r.h, baseToken))
	}
	for _, r := range missRects {
		tokens = append(tokens, fmt.Sprintf("@%d,%d,%d,%d=%s", r.x, r.y, r.w, r.h, fillToken))
	}
	return tokens, len(tokens), true
}

func buildCLIXShapeTokensForBase(pixels []RGBA, width, height int, base RGBA, baseToken string, allowLossySnap, rgbOnly bool) ([]string, int) {
	total := width * height
	if total <= 0 {
		return nil, 0
	}
	tokens := []string{fmt.Sprintf("%s*%d", baseToken, total)}
	cmdCount := 0
	comps := buildCLIXComponentsForBase(pixels, width, height, base)
	for _, c := range comps {
		fill := rgbaToCLIXToken(c.color)
		if rgbOnly {
			fill = rgbaToCLIXRGBToken(c.color)
		}
		if clixMatchEllipseMask(c.mask, c.w, c.h) {
			tokens = append(tokens, fmt.Sprintf("@C,%d,%d,%d,%d=%s", c.x0, c.y0, c.w, c.h, fill))
			cmdCount++
			continue
		}
		if radius, ok := clixMatchRoundedRectMask(c.mask, c.w, c.h); ok {
			tokens = append(tokens, fmt.Sprintf("@R,%d,%d,%d,%d,%d=%s", c.x0, c.y0, c.w, c.h, radius, fill))
			cmdCount++
			continue
		}
		if line, ok := clixMatchLineMask(c); ok {
			tokens = append(tokens, fmt.Sprintf("@L,%d,%d,%d,%d,%d=%s", line.x0, line.y0, line.x1, line.y1, line.thickness, fill))
			cmdCount++
			continue
		}
		if orient, ok := clixMatchTriangleMask(c.mask, c.w, c.h); ok {
			tokens = append(tokens, fmt.Sprintf("@T,%d,%d,%d,%d,%d=%s", c.x0, c.y0, c.w, c.h, orient, fill))
			cmdCount++
			continue
		}
		if approxTokens, approxCmds, ok := buildCLIXApproxEllipsePatchTokens(c, fill, baseToken, allowLossySnap); ok {
			tokens = append(tokens, approxTokens...)
			cmdCount += approxCmds
			continue
		}
		if approxTokens, approxCmds, ok := buildCLIXApproxTrianglePatchTokens(c, fill, baseToken, allowLossySnap); ok {
			tokens = append(tokens, approxTokens...)
			cmdCount += approxCmds
			continue
		}
		rects := buildCLIXRectanglesForMask(c.mask, c.x0, c.y0, c.w, c.h, c.color)
		for _, r := range rects {
			tokens = append(tokens, fmt.Sprintf("@%d,%d,%d,%d=%s", r.x, r.y, r.w, r.h, fill))
		}
		cmdCount += len(rects)
	}
	return tokens, cmdCount
}

func buildCLIXRectanglesForBase(pixels []RGBA, width, height int, base RGBA) []clixRect {
	if width <= 0 || height <= 0 || len(pixels) == 0 {
		return nil
	}
	baseKey := packRGBA(base)
	rects := make([]clixRect, 0, height)
	active := make(map[clixRectRunKey]int)
	for y := 0; y < height; y++ {
		next := make(map[clixRectRunKey]int)
		rowOff := y * width
		for x := 0; x < width; {
			px := pixels[rowOff+x]
			key := packRGBA(px)
			if key == baseKey {
				x++
				continue
			}
			x0 := x
			x++
			for x < width && packRGBA(pixels[rowOff+x]) == key {
				x++
			}
			x1 := x - 1
			runKey := clixRectRunKey{color: key, x0: x0, x1: x1}
			if idx, ok := active[runKey]; ok {
				rects[idx].h++
				next[runKey] = idx
				continue
			}
			rects = append(rects, clixRect{
				x:     x0,
				y:     y,
				w:     x1 - x0 + 1,
				h:     1,
				color: px,
			})
			next[runKey] = len(rects) - 1
		}
		active = next
	}
	return rects
}

func clixLiteralCanonicalHex(tok string) (string, bool) {
	switch tok {
	case "BG", "S", "T":
		return "", false
	}
	if clixIsDeltaToken(tok) || strings.HasPrefix(tok, "c") || strings.HasPrefix(tok, "k") || strings.HasPrefix(tok, "V") {
		return "", false
	}
	if _, ok := PURE_LOOKUP[tok]; ok {
		return "", false
	}
	if strings.HasPrefix(tok, "@") {
		return "", false
	}
	px, err := tokenToRGBA(tok, nil, nil)
	if err != nil {
		return "", false
	}
	return rgbaToCompactHex(px), true
}

func buildCLIXMacroMapping(tokens []string) (map[string]string, [][2]string) {
	type usage struct {
		count int
		bytes int
	}
	uses := map[string]usage{}
	for _, t := range tokens {
		if h, ok := clixLiteralCanonicalHex(t); ok {
			u := uses[h]
			u.count++
			u.bytes += len(t)
			uses[h] = u
		}
	}
	type kv struct {
		hex     string
		count   int
		savings int
	}
	list := make([]kv, 0, len(uses))
	for h, u := range uses {
		savings := u.bytes - u.count*2 - 10
		if savings > 0 {
			list = append(list, kv{hex: h, count: u.count, savings: savings})
		}
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].savings != list[j].savings {
			return list[i].savings > list[j].savings
		}
		if list[i].count != list[j].count {
			return list[i].count > list[j].count
		}
		return list[i].hex < list[j].hex
	})
	limit := len(macroNameAlphabet)
	if len(list) > limit {
		list = list[:limit]
	}
	totalSavings := 0
	for _, it := range list {
		totalSavings += it.savings
	}
	if totalSavings <= 8 {
		return map[string]string{}, nil
	}
	macroHexToName := map[string]string{}
	macrosOrdered := make([][2]string, 0, len(list))
	names := generateMacroNames(len(list))
	for i, it := range list {
		name := names[i]
		macroHexToName[it.hex] = name
		macrosOrdered = append(macrosOrdered, [2]string{name, it.hex})
	}
	return macroHexToName, macrosOrdered
}

func clixTokensToLines(tokens []string, macrosOrdered [][2]string, perLine int, rgbOnly ...bool) []string {
	nt := len(rgbOnly) > 0 && rgbOnly[0]
	if perLine <= 0 {
		perLine = len(tokens)
	}
	if perLine <= 0 {
		perLine = 1
	}
	macroNamesSet := make(map[string]struct{}, len(macrosOrdered))
	for _, p := range macrosOrdered {
		macroNamesSet[p[0]] = struct{}{}
	}
	makeLine := func(slice []string) string {
		compact := strings.Join(slice, "")
		if len(slice) == 0 {
			return compact
		}
		if toks, err := tokenizeLineWithMacros(compact, macroNamesSet, nt); err == nil {
			if equalSlice(toks, slice) {
				return compact
			}
		}
		return strings.Join(slice, " ")
	}
	lines := make([]string, 0, (len(tokens)+perLine-1)/perLine)
	for i := 0; i < len(tokens); i += perLine {
		end := i + perLine
		if end > len(tokens) {
			end = len(tokens)
		}
		lines = append(lines, makeLine(tokens[i:end]))
	}
	return lines
}

func clixPlanScore(lines []string, macrosOrdered [][2]string, useBG bool) int {
	score := 0
	for _, ln := range lines {
		score += len(ln) + 1
	}
	if useBG {
		score += len("BG=00000000") + 1
	}
	if len(macrosOrdered) > 0 {
		score += 1
		score += len("M_SM_E") + 10*len(macrosOrdered) + 1
	}
	return score
}

type clixPresetDefaults struct {
	roundStep          int
	deltaSnapThreshold int
	paletteSize        int
	paletteDither      bool
	blockSize          int
	blockVarThreshold  float64
}

func clixDefaultsForMode(mode string) clixPresetDefaults {
	switch mode {
	case "lossless":
		return clixPresetDefaults{
			roundStep:          0,
			deltaSnapThreshold: 0,
			paletteSize:        0,
			paletteDither:      false,
			blockSize:          0,
			blockVarThreshold:  12.0,
		}
	case "unsafe":
		return clixPresetDefaults{
			roundStep:          3,
			deltaSnapThreshold: 3,
			paletteSize:        64,
			paletteDither:      false,
			blockSize:          2,
			blockVarThreshold:  12.0,
		}
	case "double-unsafe":
		return clixPresetDefaults{
			roundStep:          16,
			deltaSnapThreshold: 12,
			paletteSize:        16,
			paletteDither:      false,
			blockSize:          4,
			blockVarThreshold:  20000.0,
		}
	case "safe":
		return clixPresetDefaults{
			roundStep:          2,
			deltaSnapThreshold: 2,
			paletteSize:        0,
			paletteDither:      false,
			blockSize:          0,
			blockVarThreshold:  12.0,
		}
	case "experimental":
		return clixPresetDefaults{
			roundStep:          2,
			deltaSnapThreshold: 2,
			paletteSize:        0,
			paletteDither:      false,
			blockSize:          0,
			blockVarThreshold:  12.0,
		}
	default:
		return clixPresetDefaults{
			roundStep:          2,
			deltaSnapThreshold: 2,
			paletteSize:        0,
			paletteDither:      false,
			blockSize:          0,
			blockVarThreshold:  12.0,
		}
	}
}

func applyRound(px RGBA, step int) RGBA {
	if step <= 0 {
		return px
	}
	rr := func(v uint8) uint8 {
		q := int(float64(v)/float64(step) + 0.5)
		q *= step
		if q < 0 {
			q = 0
		}
		if q > 255 {
			q = 255
		}
		return uint8(q)
	}
	return RGBA{rr(px.R), rr(px.G), rr(px.B), px.A}
}

func withinDelta(p1, p2 RGBA, thr int) bool {
	ad := func(a, b uint8) int {
		if a > b {
			return int(a - b)
		}
		return int(b - a)
	}
	return ad(p1.R, p2.R) <= thr && ad(p1.G, p2.G) <= thr && ad(p1.B, p2.B) <= thr && ad(p1.A, p2.A) <= thr
}

func snapPixelRows(pixels []RGBA, width, threshold int) {
	if width <= 1 || threshold <= 0 {
		return
	}
	for row := 0; row < len(pixels); row += width {
		end := row + width
		if end > len(pixels) {
			end = len(pixels)
		}
		sourcePrev := pixels[row]
		for i := row + 1; i < end; i++ {
			source := pixels[i]
			nextChanges := i+1 >= end || pixels[i+1] != source
			if source != sourcePrev && nextChanges && withinDelta(source, pixels[i-1], threshold) {
				pixels[i] = pixels[i-1]
			}
			sourcePrev = source
		}
	}
}

var rgbaPartRe = regexp.MustCompile(`[RGBA]\d+`)

func parseHexTokenHash(tok string) (RGBA, error) {
	if tok[0] != '#' {
		return RGBA{}, fmt.Errorf("not a hex token: %q", tok)
	}
	hex := tok[1:]
	if strings.ContainsAny(hex, "RGZ") {
		return parseHexTokenCompact(hex)
	}
	if len(hex) != 6 && len(hex) != 8 {
		return RGBA{}, fmt.Errorf("bad hex token length: %q", tok)
	}
	parseByte := func(s string) (uint8, error) {
		v, err := strconv.ParseUint(s, 16, 8)
		if err != nil {
			return 0, err
		}
		return uint8(v), nil
	}
	r, err := parseByte(hex[0:2])
	if err != nil {
		return RGBA{}, err
	}
	g, err := parseByte(hex[2:4])
	if err != nil {
		return RGBA{}, err
	}
	b, err := parseByte(hex[4:6])
	if err != nil {
		return RGBA{}, err
	}
	a := uint8(255)
	if len(hex) == 8 {
		a, err = parseByte(hex[6:8])
		if err != nil {
			return RGBA{}, err
		}
	}
	return RGBA{r, g, b, a}, nil
}

func parseHexTokenCompact(tok string) (RGBA, error) {
	if strings.ContainsAny(tok, "RGZ") {
		var vals [4]uint8
		v, ok := parseHexBytePair(tok, 0)
		if !ok {
			return RGBA{}, fmt.Errorf("bad compact RGBA token: %q", tok)
		}
		vals[0] = v
		pos := 2
		for channel := 1; channel < 4; channel++ {
			if pos >= len(tok) {
				return RGBA{}, fmt.Errorf("bad compact RGBA token: %q", tok)
			}
			if v, ok := channelRefValue(tok[pos], &vals, channel); ok {
				vals[channel] = v
				pos++
				continue
			}
			v, ok := parseHexBytePair(tok, pos)
			if !ok {
				return RGBA{}, fmt.Errorf("bad compact RGBA token: %q", tok)
			}
			vals[channel] = v
			pos += 2
		}
		if pos != len(tok) {
			return RGBA{}, fmt.Errorf("bad compact RGBA token: %q", tok)
		}
		return RGBA{vals[0], vals[1], vals[2], vals[3]}, nil
	}
	if len(tok) != 6 && len(tok) != 8 {
		return RGBA{}, fmt.Errorf("bad compact hex length: %q", tok)
	}
	if !isAllHex(tok) {
		return RGBA{}, fmt.Errorf("invalid hex: %q", tok)
	}
	parseByte := func(s string) (uint8, error) {
		v, err := strconv.ParseUint(s, 16, 8)
		if err != nil {
			return 0, err
		}
		return uint8(v), nil
	}
	r, err := parseByte(tok[0:2])
	if err != nil {
		return RGBA{}, err
	}
	g, err := parseByte(tok[2:4])
	if err != nil {
		return RGBA{}, err
	}
	b, err := parseByte(tok[4:6])
	if err != nil {
		return RGBA{}, err
	}
	a := uint8(255)
	if len(tok) == 8 {
		a, err = parseByte(tok[6:8])
		if err != nil {
			return RGBA{}, err
		}
	}
	return RGBA{r, g, b, a}, nil
}

func parseHexTokenCompactRGB(tok string) (RGBA, error) {
	var vals [4]uint8
	vals[3] = 255
	v, ok := parseHexBytePair(tok, 0)
	if !ok {
		return RGBA{}, fmt.Errorf("bad compact RGB token: %q", tok)
	}
	vals[0] = v
	pos := 2
	for channel := 1; channel < 3; channel++ {
		if pos >= len(tok) {
			return RGBA{}, fmt.Errorf("bad compact RGB token: %q", tok)
		}
		if v, ok := channelRefValue(tok[pos], &vals, channel); ok {
			vals[channel] = v
			pos++
			continue
		}
		v, ok := parseHexBytePair(tok, pos)
		if !ok {
			return RGBA{}, fmt.Errorf("bad compact RGB token: %q", tok)
		}
		vals[channel] = v
		pos += 2
	}
	if pos != len(tok) {
		return RGBA{}, fmt.Errorf("bad compact RGB token: %q", tok)
	}
	return RGBA{vals[0], vals[1], vals[2], 255}, nil
}

func parseCLIXShortToken(tok string) (RGBA, bool, error) {
	if len(tok) == 0 {
		return RGBA{}, false, nil
	}
	expand := func(n byte) uint8 { return n<<4 | n }
	switch tok[0] {
	case 'g':
		if len(tok) != 3 {
			return RGBA{}, true, fmt.Errorf("bad grayscale shorthand: %q", tok)
		}
		v, ok := parseHexBytePair(tok, 1)
		if !ok {
			return RGBA{}, true, fmt.Errorf("bad grayscale shorthand: %q", tok)
		}
		return RGBA{v, v, v, 255}, true, nil
	case 'j':
		if len(tok) != 5 {
			return RGBA{}, true, fmt.Errorf("bad grayscale-alpha shorthand: %q", tok)
		}
		v, ok := parseHexBytePair(tok, 1)
		a, aOK := parseHexBytePair(tok, 3)
		if !ok || !aOK {
			return RGBA{}, true, fmt.Errorf("bad grayscale-alpha shorthand: %q", tok)
		}
		return RGBA{v, v, v, a}, true, nil
	case 'q', 'v':
		want := 4
		if tok[0] == 'v' {
			want = 5
		}
		if len(tok) != want || !isAllHex(tok[1:]) {
			return RGBA{}, true, fmt.Errorf("bad doubled-nibble shorthand: %q", tok)
		}
		r, _ := hexNibble(tok[1])
		g, _ := hexNibble(tok[2])
		b, _ := hexNibble(tok[3])
		a := uint8(255)
		if tok[0] == 'v' {
			n, _ := hexNibble(tok[4])
			a = expand(n)
		}
		return RGBA{expand(r), expand(g), expand(b), a}, true, nil
	default:
		return RGBA{}, false, nil
	}
}

func tokenToRGBA(tok string, bg *RGBA, prev *RGBA) (RGBA, error) {
	switch tok {
	case "S":
		if prev == nil {
			return RGBA{}, errors.New("encountered 'S' before any previous pixel")
		}
		return *prev, nil
	case "BG":
		if bg == nil {
			return RGBA{}, errors.New("BG token without BG")
		}
		return *bg, nil
	}
	if px, ok := PURE_LOOKUP[tok]; ok {
		return px, nil
	}
	if px, matched, err := parseCLIXShortToken(tok); matched {
		return px, err
	}
	if strings.HasPrefix(tok, "#") {
		return parseHexTokenHash(tok)
	}
	if (len(tok) == 6 || len(tok) == 8) && isAllHex(tok) {
		return parseHexTokenCompact(tok)
	}
	if len(tok) >= 5 && isHexDigit(tok[0]) && strings.ContainsAny(tok, "RGZ") {
		return parseHexTokenCompact(tok)
	}
	parts := rgbaPartRe.FindAllString(tok, -1)
	if len(parts) == 0 {
		return RGBA{}, fmt.Errorf("unexpected token: %q", tok)
	}
	m := map[byte]int{}
	for _, p := range parts {
		ch := p[0]
		num := p[1:]
		v, err := strconv.Atoi(num)
		if err != nil {
			return RGBA{}, fmt.Errorf("malformed token: %s", tok)
		}
		m[ch] = v
	}
	r := m['R']
	g := m['G']
	b := m['B']
	a := m['A']
	if _, ok := m['A']; !ok {
		a = 255
	}
	clamp := func(v int) uint8 {
		if v < 0 {
			return 0
		}
		if v > 255 {
			return 255
		}
		return uint8(v)
	}
	return RGBA{clamp(r), clamp(g), clamp(b), clamp(a)}, nil
}

func blockSmooth(img image.Image, block int, varThreshold float64) image.Image {
	if block <= 1 {
		return img
	}
	b := img.Bounds()
	out := image.NewNRGBA(b)
	if src, ok := img.(*image.NRGBA); ok {
		w := b.Dx() * 4
		for y := 0; y < b.Dy(); y++ {
			so := src.PixOffset(b.Min.X, b.Min.Y+y)
			do := out.PixOffset(b.Min.X, b.Min.Y+y)
			copy(out.Pix[do:do+w], src.Pix[so:so+w])
		}
	} else {
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				out.SetNRGBA(x, y, color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA))
			}
		}
	}
	for y0 := b.Min.Y; y0 < b.Max.Y; y0 += block {
		for x0 := b.Min.X; x0 < b.Max.X; x0 += block {
			x1 := min(x0+block, b.Max.X)
			y1 := min(y0+block, b.Max.Y)
			var rs, gs, bs, count float64
			var r2, g2, b2 float64
			for y := y0; y < y1; y++ {
				o := out.PixOffset(x0, y)
				for x := x0; x < x1; x++ {
					r := float64(out.Pix[o+0])
					g := float64(out.Pix[o+1])
					bl := float64(out.Pix[o+2])
					rs += r
					gs += g
					bs += bl
					r2 += r * r
					g2 += g * g
					b2 += bl * bl
					count++
					o += 4
				}
			}
			if count == 0 {
				continue
			}
			mr, mg, mb := rs/count, gs/count, bs/count
			vr := r2/count - mr*mr
			vg := g2/count - mg*mg
			vb := b2/count - mb*mb
			avgVar := (vr + vg + vb) / 3.0
			if avgVar <= varThreshold {
				R := uint8(mr + 0.5)
				G := uint8(mg + 0.5)
				B := uint8(mb + 0.5)
				for y := y0; y < y1; y++ {
					o := out.PixOffset(x0, y)
					for x := x0; x < x1; x++ {
						out.Pix[o+0] = R
						out.Pix[o+1] = G
						out.Pix[o+2] = B
						o += 4
					}
				}
			}
		}
	}
	return out
}

type encodeSettings struct {
	clixCodec            string
	blixCodec            string
	mode                 string
	useGlobalStream      bool
	enableTokenRLE       bool
	enableSequenceRLE    bool
	enableShapes         bool
	enableBackground     bool
	backgroundMinShare   float64
	chromaMode           string
	roundStep            int
	deltaSnapThreshold   int
	paletteSize          int
	paletteDither        bool
	blockSize            int
	blockVarThreshold    float64
	sequenceRLEMaxSeqLen int
	zstdLevel            int
	zpaqMethod           string
	zpaqScoreAll         bool
	zpaqScoreAuto        bool
	noTransparency       bool
}

var zpaqSlots = make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))

func zpaqCompressLimited(raw []byte, method, name string) ([]byte, error) {
	zpaqSlots <- struct{}{}
	defer func() { <-zpaqSlots }()
	return archivecodec.ZPAQCompress(raw, method, name)
}

func compositeNRGBAOnBlack(img *image.NRGBA) {
	for y := 0; y < img.Bounds().Dy(); y++ {
		row := img.PixOffset(img.Bounds().Min.X, img.Bounds().Min.Y+y)
		for x := 0; x < img.Bounds().Dx(); x++ {
			o := row + x*4
			a := uint32(img.Pix[o+3])
			img.Pix[o] = uint8((uint32(img.Pix[o])*a + 127) / 255)
			img.Pix[o+1] = uint8((uint32(img.Pix[o+1])*a + 127) / 255)
			img.Pix[o+2] = uint8((uint32(img.Pix[o+2])*a + 127) / 255)
			img.Pix[o+3] = 255
		}
	}
}

func applyImageModeSettings(img *image.NRGBA, st encodeSettings) (*image.NRGBA, error) {
	switch st.mode {
	case "lossless":
	case "safe", "experimental":
		if st.roundStep > 0 {
			img = applyRoundImage(img, st.roundStep)
		}
	case "unsafe", "double-unsafe":
		if st.paletteSize > 0 {
			img = paletteQuantizeNRGBA(img, st.paletteSize, st.paletteDither)
		}
		if st.blockSize > 1 {
			img = imageToNRGBA(blockSmooth(img, st.blockSize, st.blockVarThreshold))
		}
		if st.roundStep > 0 {
			img = applyRoundImage(img, st.roundStep)
		}
	default:
		return nil, errors.New("mode must be 'lossless', 'safe', 'unsafe', 'double-unsafe', or 'experimental'")
	}
	return img, nil
}

func prepareImageForEncoding(src image.Image, st encodeSettings) (*image.NRGBA, error) {
	img := imageToNRGBA(src)
	if st.chromaMode != "" && st.chromaMode != "444" {
		img = applyChromaSubsample(img, st.chromaMode)
	}
	return applyImageModeSettings(img, st)
}

func imageToPixels(img *image.NRGBA) []RGBA {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	pixels := make([]RGBA, 0, w*h)
	for y := 0; y < h; y++ {
		row := img.PixOffset(b.Min.X, b.Min.Y+y)
		line := img.Pix[row : row+w*4]
		for x := 0; x < len(line); x += 4 {
			pixels = append(pixels, RGBA{line[x], line[x+1], line[x+2], line[x+3]})
		}
	}
	return pixels
}

var dctCos = func() [8][8]float64 {
	var c [8][8]float64
	for u := 0; u < 8; u++ {
		for x := 0; x < 8; x++ {
			c[u][x] = math.Cos((float64(2*x+1) * float64(u) * math.Pi) / 16.0)
		}
	}
	return c
}()

var dctScale = func() [8]float64 {
	var s [8]float64
	for i := 0; i < 8; i++ {
		s[i] = 1.0
	}
	s[0] = 1.0 / math.Sqrt2
	return s
}()

var zigZagOrder = [64]int{
	0, 1, 8, 16, 9, 2, 3, 10,
	17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34,
	27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36,
	29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46,
	53, 60, 61, 54, 47, 55, 62, 63,
}

var jpegLumaQuant = [64]int{
	16, 11, 10, 16, 24, 40, 51, 61,
	12, 12, 14, 19, 26, 58, 60, 55,
	14, 13, 16, 24, 40, 57, 69, 56,
	14, 17, 22, 29, 51, 87, 80, 62,
	18, 22, 37, 56, 68, 109, 103, 77,
	24, 35, 55, 64, 81, 104, 113, 92,
	49, 64, 78, 87, 103, 121, 120, 101,
	72, 92, 95, 98, 112, 100, 103, 99,
}

var jpegChromaQuant = [64]int{
	17, 18, 24, 47, 99, 99, 99, 99,
	18, 21, 26, 66, 99, 99, 99, 99,
	24, 26, 56, 99, 99, 99, 99, 99,
	47, 66, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99,
}

func scaleQuantTable(base [64]int, quality int) [64]int {
	if quality < 1 {
		quality = 1
	}
	if quality > 100 {
		quality = 100
	}
	var scale int
	if quality < 50 {
		scale = 5000 / quality
	} else {
		scale = 200 - 2*quality
	}
	var out [64]int
	for i := 0; i < 64; i++ {
		v := (base[i]*scale + 50) / 100
		if v < 1 {
			v = 1
		}
		if v > 255 {
			v = 255
		}
		out[i] = v
	}
	return out
}

type bitWriter struct {
	buf   []byte
	cur   byte
	nbits uint8
}

func (w *bitWriter) WriteBit(bit uint8) {
	if bit != 0 {
		w.cur |= 1 << (7 - w.nbits)
	}
	w.nbits++
	if w.nbits == 8 {
		w.buf = append(w.buf, w.cur)
		w.cur = 0
		w.nbits = 0
	}
}

func (w *bitWriter) WriteBits(v uint64, n uint8) {
	for n > 0 {
		avail := 8 - w.nbits
		if n < avail {
			shift := avail - n
			mask := uint64((1 << n) - 1)
			w.cur |= byte((v & mask) << shift)
			w.nbits += n
			return
		}
		shift := n - avail
		mask := uint64((1 << avail) - 1)
		w.cur |= byte((v >> shift) & mask)
		w.buf = append(w.buf, w.cur)
		w.cur = 0
		w.nbits = 0
		n -= avail
	}
}

func (w *bitWriter) WriteZeroBits(n uint32) {
	if n == 0 {
		return
	}
	if w.nbits > 0 {
		avail := uint32(8 - w.nbits)
		if n < avail {
			w.nbits += uint8(n)
			return
		}
		w.buf = append(w.buf, w.cur)
		w.cur = 0
		w.nbits = 0
		n -= avail
	}
	fullBytes := n >> 3
	for fullBytes > 0 {
		var zeros [64]byte
		chunk := fullBytes
		if chunk > 64 {
			chunk = 64
		}
		w.buf = append(w.buf, zeros[:chunk]...)
		fullBytes -= chunk
	}
	w.nbits = uint8(n & 7)
}

func (w *bitWriter) Bytes() []byte {
	if w.nbits > 0 {
		w.buf = append(w.buf, w.cur)
		w.cur = 0
		w.nbits = 0
	}
	return w.buf
}

func (w *bitWriter) WriteFrom(src *bitWriter) {
	if w.nbits == 0 {
		w.buf = append(w.buf, src.buf...)
		w.cur = src.cur
		w.nbits = src.nbits
		return
	}
	for _, b := range src.buf {
		w.WriteBits(uint64(b), 8)
	}
	if src.nbits > 0 {
		w.WriteBits(uint64(src.cur>>(8-src.nbits)), src.nbits)
	}
}

type bitReader struct {
	data  []byte
	idx   int
	nbits uint8
	cur   byte
}

func newBitReader(data []byte) *bitReader {
	return &bitReader{data: data}
}

func (r *bitReader) ReadBit() (uint8, error) {
	if r.nbits == 0 {
		if r.idx >= len(r.data) {
			return 0, io.EOF
		}
		r.cur = r.data[r.idx]
		r.idx++
		r.nbits = 8
	}
	r.nbits--
	bit := (r.cur >> r.nbits) & 1
	return bit, nil
}

func (r *bitReader) ReadBits(n uint8) (uint64, error) {
	var v uint64
	for n > 0 {
		if r.nbits == 0 {
			if r.idx >= len(r.data) {
				return 0, io.EOF
			}
			r.cur = r.data[r.idx]
			r.idx++
			r.nbits = 8
		}
		take := n
		if take > r.nbits {
			take = r.nbits
		}
		shift := r.nbits - take
		mask := uint16(1)<<take - 1
		v = v<<take | uint64((uint16(r.cur)>>shift)&mask)
		r.nbits -= take
		n -= take
	}
	return v, nil
}

func (r *bitReader) ReadUnaryZeros() (uint32, error) {
	var zeros uint32
	if r.nbits > 0 {
		mask := uint16(1)<<r.nbits - 1
		remaining := r.cur & byte(mask)
		if remaining != 0 {
			z := bits.LeadingZeros8(remaining) - (8 - int(r.nbits))
			r.nbits -= uint8(z + 1)
			return uint32(z), nil
		}
		zeros += uint32(r.nbits)
		r.nbits = 0
	}
	for r.idx < len(r.data) {
		b := r.data[r.idx]
		r.idx++
		if b == 0 {
			zeros += 8
			continue
		}
		z := bits.LeadingZeros8(b)
		zeros += uint32(z)
		r.cur = b
		r.nbits = uint8(7 - z)
		return zeros, nil
	}
	return 0, io.EOF
}

func writeRiceSigned(w *bitWriter, v int, k uint8) {
	u := uint32(int32(v<<1) ^ int32(v>>31))
	q := u >> k
	if q > 0 {
		w.WriteZeroBits(q)
	}
	if k == 0 {
		w.WriteBit(1)
		return
	}
	mask := uint32((1 << k) - 1)
	w.WriteBits((uint64(1)<<k)|uint64(u&mask), k+1)
}

func writeRiceUnsigned(w *bitWriter, v uint32, k uint8) {
	q := v >> k
	if q > 0 {
		w.WriteZeroBits(q)
	}
	if k == 0 {
		w.WriteBit(1)
		return
	}
	mask := uint32((1 << k) - 1)
	w.WriteBits((uint64(1)<<k)|uint64(v&mask), k+1)
}

func readRiceSigned(r *bitReader, k uint8) (int, error) {
	q, err := r.ReadUnaryZeros()
	if err != nil {
		return 0, err
	}
	var rem uint64
	if k > 0 {
		v, err := r.ReadBits(k)
		if err != nil {
			return 0, err
		}
		rem = v
	}
	u := (q << k) | uint32(rem)
	s := int32(u>>1) ^ -int32(u&1)
	return int(s), nil
}

func readRiceUnsigned(r *bitReader, k uint8) (uint32, error) {
	q, err := r.ReadUnaryZeros()
	if err != nil {
		return 0, err
	}
	var rem uint64
	if k > 0 {
		v, err := r.ReadBits(k)
		if err != nil {
			return 0, err
		}
		rem = v
	}
	return (q << k) | uint32(rem), nil
}

func dct8x8Into(block []float64, out []float64) {
	var tmp [64]float64
	for y := 0; y < 8; y++ {
		row := y * 8
		for u := 0; u < 8; u++ {
			sum := 0.0
			crow := dctCos[u]
			for x := 0; x < 8; x++ {
				sum += block[row+x] * crow[x]
			}
			tmp[row+u] = sum
		}
	}
	for v := 0; v < 8; v++ {
		sv := dctScale[v]
		crow := dctCos[v]
		for u := 0; u < 8; u++ {
			sum := 0.0
			for y := 0; y < 8; y++ {
				sum += tmp[y*8+u] * crow[y]
			}
			out[v*8+u] = 0.25 * dctScale[u] * sv * sum
		}
	}
}

func dct8x8(block [64]float64) [64]float64 {
	var out [64]float64
	dct8x8Into(block[:], out[:])
	return out
}

func idct8x8(coeff [64]float64) [64]float64 {
	var out [64]float64
	var tmp [64]float64
	for v := 0; v < 8; v++ {
		for x := 0; x < 8; x++ {
			sum := 0.0
			for u := 0; u < 8; u++ {
				sum += dctScale[u] * coeff[v*8+u] * dctCos[u][x]
			}
			tmp[v*8+x] = sum
		}
	}
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			sum := 0.0
			for v := 0; v < 8; v++ {
				sum += dctScale[v] * tmp[v*8+x] * dctCos[v][y]
			}
			out[y*8+x] = 0.25 * sum
		}
	}
	return out
}

type ycbcrPlanes struct {
	y      []float64
	cb     []float64
	cr     []float64
	a      []float64
	w, h   int
	cw, ch int
	mode   string
}

func buildYCbCrPlanes(img *image.NRGBA, mode string) ycbcrPlanes {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "444"
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	cw, ch := w, h
	switch mode {
	case "422":
		cw = (w + 1) / 2
	case "420":
		cw = (w + 1) / 2
		ch = (h + 1) / 2
	default:
		mode = "444"
	}
	y := make([]float64, w*h)
	a := make([]float64, w*h)
	cb := make([]float64, cw*ch)
	cr := make([]float64, cw*ch)
	if w > 0 && h > 0 {
		sx, sy := 1, 1
		if mode == "422" {
			sx = 2
		} else if mode == "420" {
			sx, sy = 2, 2
		}
		nativeBuildYCbCr(img.Pix[img.PixOffset(b.Min.X, b.Min.Y):], img.Stride, w, h, sx, sy, y, cb, cr, a)
		return ycbcrPlanes{y: y, cb: cb, cr: cr, a: a, w: w, h: h, cw: cw, ch: ch, mode: mode}
	}
	counts := make([]int, cw*ch)
	for yy := 0; yy < h; yy++ {
		for xx := 0; xx < w; xx++ {
			o := img.PixOffset(xx+b.Min.X, yy+b.Min.Y)
			r := img.Pix[o+0]
			g := img.Pix[o+1]
			bl := img.Pix[o+2]
			al := img.Pix[o+3]
			iy := yy*w + xx
			yyc, cbv, crv := color.RGBToYCbCr(r, g, bl)
			y[iy] = float64(yyc)
			a[iy] = float64(al)
			cx, cy := xx, yy
			switch mode {
			case "422":
				cx = xx / 2
			case "420":
				cx = xx / 2
				cy = yy / 2
			}
			ci := cy*cw + cx
			cb[ci] += float64(cbv)
			cr[ci] += float64(crv)
			counts[ci]++
		}
	}
	for i := range cb {
		if counts[i] > 0 {
			cb[i] /= float64(counts[i])
			cr[i] /= float64(counts[i])
		}
	}
	return ycbcrPlanes{y: y, cb: cb, cr: cr, a: a, w: w, h: h, cw: cw, ch: ch, mode: mode}
}

func planesToNRGBA(p ycbcrPlanes) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, p.w, p.h))
	if p.w == 0 || p.h == 0 {
		return img
	}
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > p.h {
		workers = p.h
	}
	if workers == 1 {
		workers = 0
	}
	processRows := func(y0, y1 int) {
		switch p.mode {
		case "422":
			for yy := y0; yy < y1; yy++ {
				rowOff := yy * img.Stride
				for xx := 0; xx < p.w; xx++ {
					ci := yy*p.cw + (xx / 2)
					yv := uint8(p.y[yy*p.w+xx])
					cb := uint8(p.cb[ci])
					cr := uint8(p.cr[ci])
					av := uint8(p.a[yy*p.w+xx])
					r, g, b := vlxYCbCrToRGB(yv, cb, cr)
					off := rowOff + xx*4
					img.Pix[off+0] = r
					img.Pix[off+1] = g
					img.Pix[off+2] = b
					img.Pix[off+3] = av
				}
			}
		case "420":
			for yy := y0; yy < y1; yy++ {
				rowOff := yy * img.Stride
				cy := yy / 2
				for xx := 0; xx < p.w; xx++ {
					ci := cy*p.cw + (xx / 2)
					yv := uint8(p.y[yy*p.w+xx])
					cb := uint8(p.cb[ci])
					cr := uint8(p.cr[ci])
					av := uint8(p.a[yy*p.w+xx])
					r, g, b := vlxYCbCrToRGB(yv, cb, cr)
					off := rowOff + xx*4
					img.Pix[off+0] = r
					img.Pix[off+1] = g
					img.Pix[off+2] = b
					img.Pix[off+3] = av
				}
			}
		default:
			for yy := y0; yy < y1; yy++ {
				rowOff := yy * img.Stride
				for xx := 0; xx < p.w; xx++ {
					ci := yy*p.cw + xx
					yv := uint8(p.y[yy*p.w+xx])
					cb := uint8(p.cb[ci])
					cr := uint8(p.cr[ci])
					av := uint8(p.a[yy*p.w+xx])
					r, g, b := vlxYCbCrToRGB(yv, cb, cr)
					off := rowOff + xx*4
					img.Pix[off+0] = r
					img.Pix[off+1] = g
					img.Pix[off+2] = b
					img.Pix[off+3] = av
				}
			}
		}
	}
	if workers == 0 {
		processRows(0, p.h)
		return img
	}
	rowsPer := (p.h + workers - 1) / workers
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		y0 := i * rowsPer
		if y0 >= p.h {
			break
		}
		y1 := y0 + rowsPer
		if y1 > p.h {
			y1 = p.h
		}
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			processRows(a, b)
		}(y0, y1)
	}
	wg.Wait()
	return img
}

func encodePlaneDCTRiceEx(w *bitWriter, plane []float64, pw, ph int, qtable [64]int, center bool, k uint8, predDC, zeroRun, blockSkip, acMag bool) error {
	_, err := encodePlaneDCTRiceExWithRecon(w, plane, pw, ph, qtable, center, k, predDC, zeroRun, blockSkip, acMag, false, false)
	return err
}

func encodePlaneDCTRiceExWithRecon(w *bitWriter, plane []float64, pw, ph int, qtable [64]int, center bool, k uint8, predDC, zeroRun, blockSkip, acMag bool, wantRecon bool, clampRecon bool) ([]float64, error) {
	bw := (pw + 7) / 8
	bh := (ph + 7) / 8
	blocks := bw * bh
	blockAll := make([]float64, blocks*64)
	coeffAll := make([]float64, blocks*64)
	var dcVals []int
	if predDC {
		dcVals = make([]int, bw*bh)
	}
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			off := (by*bw + bx) * 64
			for y := 0; y < 8; y++ {
				sy := by*8 + y
				if sy >= ph {
					sy = ph - 1
				}
				for x := 0; x < 8; x++ {
					sx := bx*8 + x
					if sx >= pw {
						sx = pw - 1
					}
					v := plane[sy*pw+sx]
					if center {
						v -= 128.0
					}
					blockAll[off+y*8+x] = v
				}
			}
		}
	}
	dctEncodeMany(blockAll, coeffAll)
	quantAll := nativeQuant(coeffAll, blocks, &qtable)
	lossyResidual := !center && qtable[63] > 1
	var stBlocks, stSkipped, stNonzeroAC, stSkipBits, stDCBits, stACBits, stRunBits, stValBits, stDZ, stRDO int64
	dzDC, dzAC := 0.65, 0.78
	if !wantRecon {
		dzDC, dzAC = 0.75, 0.88
	}
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			off := (by*bw + bx) * 64
			var quant [64]int
			allZero := true
			absSum := 0
			lastSimpleIdx := -1
			for i := 0; i < 64; i++ {
				q := int(quantAll[off+i])
				if lossyResidual && (q == 1 || q == -1) {
					dz := dzAC
					if i == 0 {
						dz = dzDC
					}
					if math.Abs(coeffAll[off+i]) < dz*float64(qtable[i]) {
						q = 0
						quantAll[off+i] = 0
						stDZ++
					}
				}
				quant[i] = q
				if q != 0 {
					allZero = false
					if q < 0 {
						absSum -= q
					} else {
						absSum += q
					}
					lastSimpleIdx = i
				}
			}
			if lossyResidual && !allZero && blockSkip {
				if absSum == 1 && lastSimpleIdx >= 0 {
					limit := 1.15
					if !wantRecon {
						limit = 1.25
					}
					if math.Abs(coeffAll[off+lastSimpleIdx]) < limit*float64(qtable[lastSimpleIdx]) {
						quant[lastSimpleIdx] = 0
						quantAll[off+lastSimpleIdx] = 0
						allZero = true
						stRDO++
					}
				} else if !wantRecon && absSum == 2 {
					canSkip := true
					for i := 0; i < 64; i++ {
						if quant[i] != 0 && math.Abs(coeffAll[off+i]) >= 1.15*float64(qtable[i]) {
							canSkip = false
							break
						}
					}
					if canSkip {
						stRDO += 2
						for i := 0; i < 64; i++ {
							quant[i] = 0
							quantAll[off+i] = 0
						}
						allZero = true
					}
				}
				if !allZero && zeroRun {
					lastPos := 63
					for lastPos >= 1 && quant[zigZagOrder[lastPos]] == 0 {
						lastPos--
					}
					if lastPos >= 1 {
						zIdx := zigZagOrder[lastPos]
						qLast := quant[zIdx]
						if qLast == 1 || qLast == -1 {
							prevPos := lastPos - 1
							for prevPos >= 1 && quant[zigZagOrder[prevPos]] == 0 {
								prevPos--
							}
							precedingZeros := lastPos - 1 - prevPos
							if precedingZeros >= 8 && math.Abs(coeffAll[off+zIdx]) < 1.05*float64(qtable[zIdx]) {
								quant[zIdx] = 0
								quantAll[off+zIdx] = 0
								stRDO++
								if prevPos == 0 && quant[0] == 0 {
									allZero = true
								}
							}
						}
					}
				}
			}
			stBlocks++
			if blockSkip {
				stSkipBits++
				if allZero {
					stSkipped++
					w.WriteBit(1)
					if predDC {
						dcVals[by*bw+bx] = 0
					}
					continue
				}
				w.WriteBit(0)
			}
			if vlixStats != nil {
				for i := 1; i < 64; i++ {
					if quant[i] != 0 {
						stNonzeroAC++
					}
				}
			}
			dcStart := w.bitLen()

			if predDC {
				dc := quant[0]
				pred := 0
				if bx > 0 && by > 0 {
					left := dcVals[by*bw+bx-1]
					up := dcVals[(by-1)*bw+bx]
					pred = (left + up) / 2
				} else if bx > 0 {
					pred = dcVals[by*bw+bx-1]
				} else if by > 0 {
					pred = dcVals[(by-1)*bw+bx]
				}
				writeRiceSigned(w, dc-pred, k)
				dcVals[by*bw+bx] = dc
			} else {
				writeRiceSigned(w, quant[0], k)
			}
			acStart := w.bitLen()
			stDCBits += acStart - dcStart

			if zeroRun {
				pos := 1
				for pos < 64 {
					run := 0
					for pos+run < 64 && quant[zigZagOrder[pos+run]] == 0 {
						run++
					}
					remaining := 64 - pos
					runStart := w.bitLen()
					writeRiceUnsigned(w, uint32(run), k)
					stRunBits += w.bitLen() - runStart
					if run == remaining {
						break
					}
					pos += run
					val := quant[zigZagOrder[pos]]
					if acMag {
						if val < 0 {
							w.WriteBit(1)
							val = -val
						} else {
							w.WriteBit(0)
						}
						writeRiceUnsigned(w, uint32(val), k)
					} else {
						writeRiceSigned(w, val, k)
					}
					pos++
				}
			} else {
				for i := 1; i < 64; i++ {
					writeRiceSigned(w, quant[zigZagOrder[i]], k)
				}
			}
			stACBits += w.bitLen() - acStart
		}
	}
	if st := vlixStats; st != nil {
		c := &st.coeff[vlixCoeffRes]
		if center {
			c = &st.coeff[vlixCoeffKey]
		}
		stValBits = stACBits - stRunBits
		c.blocks.Add(stBlocks)
		c.skipped.Add(stSkipped)
		c.nonzeroAC.Add(stNonzeroAC)
		c.skipBits.Add(stSkipBits)
		c.dcBits.Add(stDCBits)
		c.acBits.Add(stACBits)
		c.zeroRunBits.Add(stRunBits)
		c.acValueBits.Add(stValBits)
		c.deadZoneZeroed.Add(stDZ)
		c.rdoZeroed.Add(stRDO)
	}
	if !wantRecon {
		return nil, nil
	}
	for i := 0; i < blocks*64; i++ {
		coeffAll[i] = float64(quantAll[i]) * float64(qtable[i&63])
	}
	idctDecodeMany(coeffAll, blockAll)
	recon := make([]float64, pw*ph)
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			off := (by*bw + bx) * 64
			for y := 0; y < 8; y++ {
				sy := by*8 + y
				if sy >= ph {
					continue
				}
				for x := 0; x < 8; x++ {
					sx := bx*8 + x
					if sx >= pw {
						continue
					}
					v := blockAll[off+y*8+x]
					if center {
						v += 128.0
					}
					if clampRecon {
						if v < 0 {
							v = 0
						} else if v > 255 {
							v = 255
						}
					}
					recon[sy*pw+sx] = v
				}
			}
		}
	}
	return recon, nil
}

func encodePlaneDCTRice(w *bitWriter, plane []float64, pw, ph int, qtable [64]int, center bool, k uint8) error {
	return encodePlaneDCTRiceEx(w, plane, pw, ph, qtable, center, k, false, false, false, false)
}

func encodePlaneDCTRicePred(w *bitWriter, plane []float64, pw, ph int, qtable [64]int, center bool, k uint8) error {
	return encodePlaneDCTRiceEx(w, plane, pw, ph, qtable, center, k, true, false, false, false)
}

func decodePlaneDCTRiceEx(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8, predDC, zeroRun, blockSkip, acMag bool) ([]float64, error) {
	bw := (pw + 7) / 8
	bh := (ph + 7) / 8
	blocks := bw * bh
	out := make([]float64, pw*ph)
	coeffAll := make([]float64, blocks*64)
	blockAll := make([]float64, blocks*64)
	var dcVals []int
	if predDC {
		dcVals = make([]int, bw*bh)
	}
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			base := (by*bw + bx) * 64
			if blockSkip {
				bit, err := r.ReadBit()
				if err != nil {
					return nil, err
				}
				if bit == 1 {
					if predDC {
						dcVals[by*bw+bx] = 0
					}
					continue
				}
			}
			if predDC {
				pred := 0
				if bx > 0 && by > 0 {
					left := dcVals[by*bw+bx-1]
					up := dcVals[(by-1)*bw+bx]
					pred = (left + up) / 2
				} else if bx > 0 {
					pred = dcVals[by*bw+bx-1]
				} else if by > 0 {
					pred = dcVals[(by-1)*bw+bx]
				}
				diff, err := readRiceSigned(r, k)
				if err != nil {
					return nil, err
				}
				dc := pred + diff
				dcVals[by*bw+bx] = dc
				coeffAll[base] = float64(dc) * float64(qtable[0])
			} else {
				v, err := readRiceSigned(r, k)
				if err != nil {
					return nil, err
				}
				coeffAll[base] = float64(v) * float64(qtable[0])
			}
			if zeroRun {
				pos := 1
				for pos < 64 {
					remaining := 64 - pos
					runU, err := readRiceUnsigned(r, k)
					if err != nil {
						return nil, err
					}
					run := int(runU)
					if run > remaining {
						return nil, fmt.Errorf("zero-run overflow: %d > %d", run, remaining)
					}
					pos += run
					if run == remaining {
						break
					}
					var v int
					if acMag {
						sign, err := r.ReadBit()
						if err != nil {
							return nil, err
						}
						magU, err := readRiceUnsigned(r, k)
						if err != nil {
							return nil, err
						}
						v = int(magU)
						if sign == 1 {
							v = -v
						}
					} else {
						val, err := readRiceSigned(r, k)
						if err != nil {
							return nil, err
						}
						v = val
					}
					idx := zigZagOrder[pos]
					coeffAll[base+idx] = float64(v) * float64(qtable[idx])
					pos++
				}
			} else {
				for i := 1; i < 64; i++ {
					v, err := readRiceSigned(r, k)
					if err != nil {
						return nil, err
					}
					idx := zigZagOrder[i]
					coeffAll[base+idx] = float64(v) * float64(qtable[idx])
				}
			}
		}
	}
	idctDecodeMany(coeffAll, blockAll)
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			base := (by*bw + bx) * 64
			for y := 0; y < 8; y++ {
				sy := by*8 + y
				if sy >= ph {
					continue
				}
				for x := 0; x < 8; x++ {
					sx := bx*8 + x
					if sx >= pw {
						continue
					}
					v := blockAll[base+y*8+x]
					if center {
						v += 128.0
					}
					if clamp {
						if v < 0 {
							v = 0
						} else if v > 255 {
							v = 255
						}
					}
					out[sy*pw+sx] = v
				}
			}
		}
	}
	return out, nil
}

func decodePlaneDCTRice(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8) ([]float64, error) {
	return decodePlaneDCTRiceEx(r, pw, ph, qtable, center, clamp, k, false, false, false, false)
}

func decodePlaneDCTRicePred(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8) ([]float64, error) {
	return decodePlaneDCTRiceEx(r, pw, ph, qtable, center, clamp, k, true, false, false, false)
}

func reconstructPlaneFromQuantizedDCT(plane []float64, pw, ph int, qtable [64]int, center bool, clamp bool) []float64 {
	bw := (pw + 7) / 8
	bh := (ph + 7) / 8
	blocks := bw * bh
	blockAll := make([]float64, blocks*64)
	coeffAll := make([]float64, blocks*64)
	reconBlocks := make([]float64, blocks*64)
	out := make([]float64, pw*ph)
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			off := (by*bw + bx) * 64
			for y := 0; y < 8; y++ {
				sy := by*8 + y
				if sy >= ph {
					sy = ph - 1
				}
				for x := 0; x < 8; x++ {
					sx := bx*8 + x
					if sx >= pw {
						sx = pw - 1
					}
					v := plane[sy*pw+sx]
					if center {
						v -= 128.0
					}
					blockAll[off+y*8+x] = v
				}
			}
		}
	}
	dctEncodeMany(blockAll, coeffAll)
	nativeQuantDequant(coeffAll, blocks, &qtable)
	idctDecodeMany(coeffAll, reconBlocks)
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			off := (by*bw + bx) * 64
			for y := 0; y < 8; y++ {
				sy := by*8 + y
				if sy >= ph {
					continue
				}
				for x := 0; x < 8; x++ {
					sx := bx*8 + x
					if sx >= pw {
						continue
					}
					v := reconBlocks[off+y*8+x]
					if center {
						v += 128.0
					}
					if clamp {
						if v < 0 {
							v = 0
						} else if v > 255 {
							v = 255
						}
					}
					out[sy*pw+sx] = v
				}
			}
		}
	}
	return out
}

func diffPlane(cur, prev []float64) []float64 {
	out := make([]float64, len(cur))
	for i := range cur {
		out[i] = cur[i] - prev[i]
	}
	return out
}

func planeAllZero(p []float64, eps float64) bool {
	if len(p) == 0 {
		return true
	}
	for _, v := range p {
		if v > eps || v < -eps {
			return false
		}
	}
	return true
}

func planeAllValue(p []float64, v float64, eps float64) bool {
	if len(p) == 0 {
		return true
	}
	for _, x := range p {
		if math.Abs(x-v) > eps {
			return false
		}
	}
	return true
}

func filledPlane(n int, v float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func clampToByte(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(math.Round(v))
}

func clampRoundByte(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return math.Round(v)
}

func normalizePlaneToByteInPlace(p []float64) {
	for i := range p {
		p[i] = clampRoundByte(p[i])
	}
}

func normalizeRefPlanesInPlace(p *ycbcrPlanes) {
	if p == nil {
		return
	}
	normalizePlaneToByteInPlace(p.y)
	normalizePlaneToByteInPlace(p.cb)
	normalizePlaneToByteInPlace(p.cr)
	normalizePlaneToByteInPlace(p.a)
}

func imageHasAlpha(img *image.NRGBA) bool {
	if img == nil {
		return false
	}
	pix := img.Pix
	for i := 3; i < len(pix); i += 4 {
		if pix[i] != 255 {
			return true
		}
	}
	return false
}

func pngFileDefinitelyOpaque(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".jpg" || ext == ".jpeg" {
		return true
	}
	if ext != ".png" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var buf [512]byte
	n, err := f.Read(buf[:])
	if err != nil || n < 41 {
		return false
	}
	const pngSig = "\x89PNG\r\n\x1a\n"
	if string(buf[:8]) != pngSig {
		return false
	}
	if binary.BigEndian.Uint32(buf[8:12]) != 13 || string(buf[12:16]) != "IHDR" {
		return false
	}
	colorType := buf[25]
	if colorType != 0 && colorType != 2 {
		return false
	}
	pos := 33
	for pos+8 <= n {
		chunkLen := int(binary.BigEndian.Uint32(buf[pos : pos+4]))
		chunkType := string(buf[pos+4 : pos+8])
		if chunkType == "IDAT" {
			return true
		}
		if chunkType == "tRNS" || chunkLen < 0 {
			return false
		}
		pos += 8 + chunkLen + 4
	}
	return false
}

func detectFramesAlpha(frames []string, st encodeSettings, ffmpegPath string) (bool, error) {
	if st.noTransparency {
		return false, nil
	}
	ambiguous := make([]string, 0)
	for _, framePath := range frames {
		if !pngFileDefinitelyOpaque(framePath) {
			ambiguous = append(ambiguous, framePath)
		}
	}
	if len(ambiguous) == 0 {
		return false, nil
	}
	workers := clampInt(runtime.GOMAXPROCS(0), 1, len(ambiguous))
	var foundAlpha atomic.Bool
	var nextIdx atomic.Int64
	var firstErr error
	var errMu sync.Mutex
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !foundAlpha.Load() {
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(ambiguous) {
					return
				}
				framePath := ambiguous[idx]
				raw, err := decodeImageFile(framePath, ffmpegPath)
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					foundAlpha.Store(true)
					return
				}
				if nrgba, ok := raw.(*image.NRGBA); ok && !imageHasAlpha(nrgba) {
					continue
				}
				if rgba, ok := raw.(*image.RGBA); ok {
					hasAlpha := false
					pix := rgba.Pix
					for p := 3; p < len(pix); p += 4 {
						if pix[p] != 255 {
							hasAlpha = true
							break
						}
					}
					if !hasAlpha {
						continue
					}
				}
				img, err := prepareImageForEncoding(raw, st)
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					errMu.Unlock()
					foundAlpha.Store(true)
					return
				}
				if imageHasAlpha(img) {
					foundAlpha.Store(true)
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil {
		return false, firstErr
	}
	return foundAlpha.Load(), nil
}

func addPlane(base, delta []float64) []float64 {
	out := base
	n := len(base)
	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > n/16384 {
		workers = n / 16384
	}
	if workers < 1 {
		workers = 1
	}
	if workers == 1 {
		for i := range base {
			v := base[i] + delta[i]
			if v < 0 {
				v = 0
			} else if v > 255 {
				v = 255
			}
			out[i] = v
		}
		return out
	}
	chunk := (n + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		start := w * chunk
		if start >= n {
			break
		}
		end := start + chunk
		if end > n {
			end = n
		}
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			for i := a; i < b; i++ {
				v := base[i] + delta[i]
				if v < 0 {
					v = 0
				} else if v > 255 {
					v = 255
				}
				out[i] = v
			}
		}(start, end)
	}
	wg.Wait()
	return out
}

func applyChromaSubsample(img *image.NRGBA, mode string) *image.NRGBA {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" || mode == "444" {
		return img
	}
	b := img.Bounds()
	out := image.NewNRGBA(b)
	w := b.Dx()
	h := b.Dy()
	getYCbCr := func(x, y int) (uint8, uint8, uint8, uint8) {
		o := img.PixOffset(x+b.Min.X, y+b.Min.Y)
		r := img.Pix[o+0]
		g := img.Pix[o+1]
		bl := img.Pix[o+2]
		a := img.Pix[o+3]
		yy, cb, cr := color.RGBToYCbCr(r, g, bl)
		return yy, cb, cr, a
	}
	switch mode {
	case "422":
		for y := 0; y < h; y++ {
			for x := 0; x < w; x += 2 {
				yy0, cb0, cr0, a0 := getYCbCr(x, y)
				yy1, cb1, cr1, a1 := yy0, cb0, cr0, a0
				if x+1 < w {
					yy1, cb1, cr1, a1 = getYCbCr(x+1, y)
				}
				cb := uint8((int(cb0) + int(cb1)) / 2)
				cr := uint8((int(cr0) + int(cr1)) / 2)
				r0, g0, b0 := vlxYCbCrToRGB(yy0, cb, cr)
				r1, g1, b1 := vlxYCbCrToRGB(yy1, cb, cr)
				o0 := out.PixOffset(x+b.Min.X, y+b.Min.Y)
				out.Pix[o0+0] = r0
				out.Pix[o0+1] = g0
				out.Pix[o0+2] = b0
				out.Pix[o0+3] = a0
				if x+1 < w {
					o1 := out.PixOffset(x+1+b.Min.X, y+b.Min.Y)
					out.Pix[o1+0] = r1
					out.Pix[o1+1] = g1
					out.Pix[o1+2] = b1
					out.Pix[o1+3] = a1
				}
			}
		}
	case "420":
		for y := 0; y < h; y += 2 {
			for x := 0; x < w; x += 2 {
				var ys [4]uint8
				var alphas [4]uint8
				cbs := 0
				crs := 0
				count := 0
				for dy := 0; dy < 2; dy++ {
					for dx := 0; dx < 2; dx++ {
						ix := x + dx
						iy := y + dy
						if ix >= w || iy >= h {
							continue
						}
						yy, cb, cr, a := getYCbCr(ix, iy)
						ys[dy*2+dx] = yy
						alphas[dy*2+dx] = a
						cbs += int(cb)
						crs += int(cr)
						count++
					}
				}
				if count == 0 {
					continue
				}
				cb := uint8(cbs / count)
				cr := uint8(crs / count)
				for dy := 0; dy < 2; dy++ {
					for dx := 0; dx < 2; dx++ {
						ix := x + dx
						iy := y + dy
						if ix >= w || iy >= h {
							continue
						}
						yy := ys[dy*2+dx]
						a := alphas[dy*2+dx]
						r, g, bl := vlxYCbCrToRGB(yy, cb, cr)
						o := out.PixOffset(ix+b.Min.X, iy+b.Min.Y)
						out.Pix[o+0] = r
						out.Pix[o+1] = g
						out.Pix[o+2] = bl
						out.Pix[o+3] = a
					}
				}
			}
		}
	default:
		return img
	}
	return out
}

func encodeCLIXLegacy(imagePath, clixPath string, st encodeSettings, ffmpegPath string) error {
	src, err := decodeImageFile(imagePath, ffmpegPath)
	if err != nil {
		return err
	}
	img := imageToNRGBA(src)
	if st.noTransparency {
		compositeNRGBAOnBlack(img)
	}
	img, err = applyImageModeSettings(img, st)
	if err != nil {
		return err
	}
	b := img.Bounds()
	width := b.Dx()
	height := b.Dy()
	pixels := imageToPixels(img)
	bg, _ := detectBackground(pixels)
	grayShortCount := 0
	for _, px := range pixels {
		if _, pure := PURE_COLOR_TOKENS[px]; pure {
			continue
		}
		if px.R == px.G && px.G == px.B {
			grayShortCount++
		}
	}
	const clixShortFamilyMinUses = 65536
	useGrayShort := grayShortCount >= clixShortFamilyMinUses
	tokenFor := func(px RGBA) string {
		if useGrayShort && px.R == px.G && px.G == px.B {
			return rgbaToCLIXToken(px)
		}
		return rgbaToCLIXLegacyToken(px)
	}
	if st.noTransparency {
		tokenFor = func(px RGBA) string {
			if useGrayShort && px.R == px.G && px.G == px.B {
				return rgbaToCLIXRGBToken(px)
			}
			return rgbaToCLIXLegacyRGBToken(px)
		}
	}
	bgToken := tokenFor(bg)
	palette, paletteIndices := clixBuildPalette(pixels, tokenFor)
	buildStreamRaw := func(useBG, useRowCopy bool, deltaMode int, useCache bool, stablePalette map[RGBA]int) []string {
		streamRaw := make([]string, 0, len(pixels))
		var prev *RGBA
		var recent []RGBA
		decoded := make([]RGBA, len(pixels))
		emitColor := func(px RGBA) string {
			if index, ok := stablePalette[px]; ok {
				var b [2]byte
				b[0] = 'k'
				b[1] = clixHexUpper[index&0xF]
				return string(b[:])
			}
			return tokenFor(px)
		}
		for i := 0; i < len(pixels); {
			if useRowCopy && i >= width {
				run := 0
				for i+run < len(pixels) && i+run-width >= 0 && pixels[i+run] == decoded[i+run-width] {
					run++
				}
				if run >= 4 {
					streamRaw = append(streamRaw, "V"+strconv.Itoa(run)+";")
					for n := 0; n < run; n++ {
						decoded[i+n] = decoded[i+n-width]
					}
					tmp := decoded[i+run-1]
					prev = &tmp
					i += run
					continue
				}
			}
			px := pixels[i]
			if prev != nil && px == *prev {
				streamRaw = append(streamRaw, "S")
				decoded[i] = px
				tmp := px
				prev = &tmp
				i++
				continue
			}
			if useBG && px == bg {
				streamRaw = append(streamRaw, "BG")
				decoded[i] = px
				tmp := px
				prev = &tmp
				i++
				continue
			}
			if prev == nil {
				streamRaw = append(streamRaw, emitColor(px))
				if useCache {
					recent = clixCacheTouch(recent, px)
				}
				decoded[i] = px
				tmp := px
				prev = &tmp
				i++
				continue
			}
			nextChanges := i+1 >= len(pixels) || (i+1)%width == 0 || pixels[i+1] != px
			if i%width != 0 && px != pixels[i-1] && nextChanges && st.deltaSnapThreshold > 0 && withinDelta(px, *prev, st.deltaSnapThreshold) {
				streamRaw = append(streamRaw, "S")
				decoded[i] = *prev
			} else {
				cacheIndex := -1
				if useCache {
					cacheIndex = clixCacheIndex(recent, px)
				}
				if cacheIndex >= 0 {
					var cb [2]byte
					cb[0] = 'c'
					cb[1] = clixHexUpper[cacheIndex&0xF]
					streamRaw = append(streamRaw, string(cb[:]))
				} else if _, ok := stablePalette[px]; ok {
					streamRaw = append(streamRaw, emitColor(px))
				} else if deltaToken, ok := clixDeltaToken(*prev, px); deltaMode == 1 && ok {
					streamRaw = append(streamRaw, deltaToken)
				} else if deltaToken, ok := clixBestSpatialDelta(decoded, i, width, px); deltaMode == 2 && ok {
					streamRaw = append(streamRaw, deltaToken)
				} else if deltaToken, ok := clixBestSpatialDeltaL1(decoded, i, width, px); deltaMode == 3 && ok {
					streamRaw = append(streamRaw, deltaToken)
				} else {
					streamRaw = append(streamRaw, emitColor(px))
				}
				decoded[i] = px
				if useCache {
					recent = clixCacheTouch(recent, px)
				}
				tmp := px
				prev = &tmp
			}
			i++
		}
		return streamRaw
	}
	level := clampInt(st.zstdLevel, 1, 22)

	type clixPlan struct {
		lines         []string
		macrosOrdered [][2]string
		useBG         bool
		bgToken       string
		palette       []RGBA
		score         int
		commandCount  int
		packed        []byte
	}
	buildPlan := func(raw []string, planUseBG bool, planBGToken string, planPalette []RGBA, allowMacros bool, commandCount int) clixPlan {
		tokens := append([]string(nil), raw...)
		hasContextualTokens := false
		for _, token := range tokens {
			if strings.HasPrefix(token, "c") || strings.HasPrefix(token, "V") || clixIsDeltaToken(token) {
				hasContextualTokens = true
				break
			}
		}
		macrosOrdered := [][2]string{}
		if allowMacros && !st.noTransparency {
			macroHexToName, ordered := buildCLIXMacroMapping(tokens)
			macrosOrdered = ordered
			if len(macroHexToName) > 0 {
				for i := range tokens {
					h, isLit := clixLiteralCanonicalHex(tokens[i])
					if !isLit {
						continue
					}
					if repl, ok := macroHexToName[h]; ok {
						tokens[i] = repl
					}
				}
			}
		}
		if hasContextualTokens {
			if st.enableTokenRLE {
				tokens = rleCLIXContextSafe(tokens)
			}
		} else {
			if st.enableTokenRLE {
				tokens = rleTokens(tokens)
			}
			if st.enableSequenceRLE {
				tokens = sequenceRLE(tokens, st.sequenceRLEMaxSeqLen, st.noTransparency)
			}
		}
		lines := clixTokensToLines(tokens, macrosOrdered, 1024, st.noTransparency)
		return clixPlan{
			lines:         lines,
			macrosOrdered: macrosOrdered,
			useBG:         planUseBG,
			bgToken:       planBGToken,
			palette:       planPalette,
			score:         clixPlanScore(lines, macrosOrdered, planUseBG),
			commandCount:  commandCount,
		}
	}
	scorePlan := func(plan clixPlan) clixPlan {
		var raw strings.Builder
		prefix, suffix := "", ""
		if st.clixCodec == "auto" {
			prefix, suffix = clixScoringHeader(st, width, height, level)
		}
		raw.WriteString(prefix)
		if plan.useBG {
			raw.WriteString("BG=")
			raw.WriteString(plan.bgToken)
			raw.WriteByte('\n')
		}
		if len(plan.palette) > 0 {
			raw.WriteString("PAL=")
			for i, px := range plan.palette {
				if i > 0 {
					raw.WriteByte(',')
				}
				raw.WriteString(rgbaToCompactHex(px))
			}
			raw.WriteByte('\n')
		}
		raw.WriteString(suffix)
		if len(plan.macrosOrdered) > 0 {
			raw.WriteString("\nM_S")
			for _, pair := range plan.macrosOrdered {
				raw.WriteString(pair[0])
				raw.WriteString(pair[1])
			}
			raw.WriteString("M_E\n")
		}
		raw.WriteByte('\n')
		for _, line := range plan.lines {
			raw.WriteString(line)
			raw.WriteByte('\n')
		}
		var compressed bytes.Buffer
		enc, err := newZstdWriter(&compressed, level)
		if err != nil {
			return plan
		}
		_, writeErr := io.WriteString(enc, raw.String())
		closeErr := enc.Close()
		if writeErr != nil || closeErr != nil {
			return plan
		}
		plan.score = compressed.Len()
		if candLogEnabled() {
			candLog("clix", fmt.Sprintf("bg%t-pal%d-mac%d-cmd%d", plan.useBG, len(plan.palette), len(plan.macrosOrdered), plan.commandCount), []byte(raw.String()), level)
		}
		if st.clixCodec == "auto" && st.zpaqMethod == "" {
			plan.packed = compressed.Bytes()
		}
		if st.clixCodec == "auto" && st.zpaqMethod != "" && st.zpaqScoreAll {
			if packed, err := zpaqCompressLimited([]byte(raw.String()), st.zpaqMethod, filepath.Base(clixPath)+".raw"); err == nil {
				plan.score = len(packed)
				plan.packed = packed
			}
		}
		return plan
	}
	bestLiteralPlan := func(raw []string, planUseBG bool, planPalette []RGBA) clixPlan {
		best := scorePlan(buildPlan(raw, planUseBG, bgToken, planPalette, false, 0))
		withMacros := buildPlan(raw, planUseBG, bgToken, planPalette, true, 0)
		if len(withMacros.macrosOrdered) > 0 {
			withMacros = scorePlan(withMacros)
			if withMacros.score < best.score {
				best = withMacros
			}
		}
		return best
	}

	type streamJob struct {
		useBG      bool
		useRowCopy bool
		deltaMode  int
		useCache   bool
		indices    map[RGBA]int
		palette    []RGBA
	}
	streamFeatures := []struct{ row, delta bool }{
		{row: true}, {delta: true},
	}
	var jobs []streamJob
	jobs = append(jobs, streamJob{useBG: false, useRowCopy: false, deltaMode: 0, useCache: false})
	for _, deltaMode := range []int{1, 2} {
		for _, features := range []struct{ row, cache bool }{{cache: true}, {row: true, cache: true}} {
			jobs = append(jobs, streamJob{useBG: false, useRowCopy: features.row, deltaMode: deltaMode, useCache: features.cache})
		}
	}
	for _, paletteVariant := range []bool{false, true} {
		var indices map[RGBA]int
		var planPalette []RGBA
		if paletteVariant && len(palette) > 0 {
			indices, planPalette = paletteIndices, palette
		}
		for _, features := range streamFeatures {
			deltaMode := 0
			if features.delta {
				deltaMode = 2
			}
			jobs = append(jobs, streamJob{useBG: false, useRowCopy: features.row, deltaMode: deltaMode, useCache: false, indices: indices, palette: planPalette})
		}
	}
	if st.clixCodec == "auto" {
		for _, cfg := range []struct {
			row, cache, pal bool
			delta           int
		}{
			{cache: true}, {row: true, delta: 2},
			{row: true, cache: true, pal: true, delta: 2},
			{row: true, pal: true, delta: 2},
			{row: true, cache: true, pal: true, delta: 3},
			{row: true, cache: true, delta: 3},
		} {
			var indices map[RGBA]int
			var pal []RGBA
			if cfg.pal {
				indices, pal = paletteIndices, palette
			}
			jobs = append(jobs, streamJob{useBG: false, useRowCopy: cfg.row, deltaMode: cfg.delta, useCache: cfg.cache, indices: indices, palette: pal})
		}
	}
	nonBGCount := len(jobs)
	if st.enableBackground && len(bgToken) >= len("BG") {
		jobs = append(jobs, streamJob{useBG: true, useRowCopy: false, deltaMode: 0, useCache: false})
		for _, deltaMode := range []int{1, 2} {
			for _, features := range []struct{ row, cache bool }{{cache: true}, {row: true, cache: true}} {
				jobs = append(jobs, streamJob{useBG: true, useRowCopy: features.row, deltaMode: deltaMode, useCache: features.cache})
			}
		}
		for _, paletteVariant := range []bool{false, true} {
			var indices map[RGBA]int
			var planPalette []RGBA
			if paletteVariant && len(palette) > 0 {
				indices, planPalette = paletteIndices, palette
			}
			for _, features := range streamFeatures {
				deltaMode := 0
				if features.delta {
					deltaMode = 2
				}
				jobs = append(jobs, streamJob{useBG: true, useRowCopy: features.row, deltaMode: deltaMode, useCache: false, indices: indices, palette: planPalette})
			}
		}
		if st.clixCodec == "auto" {
			for _, cfg := range []struct {
				row, cache, pal bool
				delta           int
			}{
				{row: true, cache: true, pal: true, delta: 3},
				{row: true, cache: true, delta: 3},
			} {
				var indices map[RGBA]int
				var pal []RGBA
				if cfg.pal {
					indices, pal = paletteIndices, palette
				}
				jobs = append(jobs, streamJob{useBG: true, useRowCopy: cfg.row, deltaMode: cfg.delta, useCache: cfg.cache, indices: indices, palette: pal})
			}
		}
	}

	results := make([]clixPlan, len(jobs))
	if len(jobs) > 1 {
		workers := runtime.GOMAXPROCS(0)
		if workers < 1 {
			workers = 1
		}
		if workers > len(jobs) {
			workers = len(jobs)
		}
		var nextIdx uint32
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					idx := int(atomic.AddUint32(&nextIdx, 1) - 1)
					if idx >= len(jobs) {
						return
					}
					j := jobs[idx]
					results[idx] = bestLiteralPlan(buildStreamRaw(j.useBG, j.useRowCopy, j.deltaMode, j.useCache, j.indices), j.useBG, j.palette)
				}
			}()
		}
		wg.Wait()
	} else {
		for i, j := range jobs {
			results[i] = bestLiteralPlan(buildStreamRaw(j.useBG, j.useRowCopy, j.deltaMode, j.useCache, j.indices), j.useBG, j.palette)
		}
	}

	streamPlan := results[0]
	for i := 1; i < nonBGCount; i++ {
		if results[i].score < streamPlan.score {
			streamPlan = results[i]
		}
	}
	useBG := false
	if nonBGCount < len(results) {
		bgPlan := results[nonBGCount]
		for i := nonBGCount + 1; i < len(results); i++ {
			if results[i].score < bgPlan.score {
				bgPlan = results[i]
			}
		}
		if bgPlan.score < streamPlan.score {
			streamPlan = bgPlan
			useBG = true
		}
	}

	selected := streamPlan
	if st.enableShapes {
		allowLossyShapeSnap := st.mode != "lossless"
		for _, base := range clixBaseCandidates(pixels, 4) {
			baseToken := tokenFor(base)
			baseVariants := []struct {
				fill  string
				useBG bool
			}{{fill: baseToken}}
			if st.enableBackground && len(baseToken) >= len("BG") {
				baseVariants = append(baseVariants, struct {
					fill  string
					useBG bool
				}{fill: "BG", useBG: true})
			}
			for _, variant := range baseVariants {
				rects := buildCLIXRectanglesForBase(pixels, width, height, base)
				rectRaw := make([]string, 0, len(rects)+1)
				rectRaw = append(rectRaw, fmt.Sprintf("%s*%d", variant.fill, width*height))
				for _, r := range rects {
					rectRaw = append(rectRaw, fmt.Sprintf("@%d,%d,%d,%d=%s", r.x, r.y, r.w, r.h, tokenFor(r.color)))
				}
				candidates := []clixPlan{
					scorePlan(buildPlan(rectRaw, variant.useBG, baseToken, nil, false, len(rects))),
				}
				shapeRaw, shapeCmdCount := buildCLIXShapeTokensForBase(pixels, width, height, base, variant.fill, allowLossyShapeSnap, st.noTransparency)
				candidates = append(candidates, scorePlan(buildPlan(shapeRaw, variant.useBG, baseToken, nil, false, shapeCmdCount)))
				for _, candidate := range candidates {
					if candidate.score < selected.score {
						selected = candidate
					}
				}
			}
		}
	}

	if len(selected.packed) > 0 {
		return os.WriteFile(clixPath, selected.packed, 0o644)
	}

	lines := selected.lines
	macrosOrdered := selected.macrosOrdered
	useBG = selected.useBG
	bgToken = selected.bgToken

	var rawBuf bytes.Buffer
	prefix, suffix := clixScoringHeader(st, width, height, level)
	rawBuf.WriteString(prefix)
	if useBG {
		rawBuf.WriteString("BG=")
		rawBuf.WriteString(bgToken)
		rawBuf.WriteByte('\n')
	}
	if len(selected.palette) > 0 {
		rawBuf.WriteString("PAL=")
		for i, px := range selected.palette {
			if i > 0 {
				rawBuf.WriteByte(',')
			}
			rawBuf.WriteString(rgbaToCompactHex(px))
		}
		rawBuf.WriteByte('\n')
	}
	rawBuf.WriteString(suffix)
	if len(macrosOrdered) > 0 {
		rawBuf.WriteString("\nM_S")
		for _, pair := range macrosOrdered {
			rawBuf.WriteString(pair[0])
			rawBuf.WriteString(pair[1])
		}
		rawBuf.WriteString("M_E\n")
	}
	rawBuf.WriteByte('\n')
	for _, ln := range lines {
		rawBuf.WriteString(ln)
		rawBuf.WriteByte('\n')
	}
	if st.zpaqMethod != "" {
		packed, err := archivecodec.ZPAQCompress(rawBuf.Bytes(), st.zpaqMethod, filepath.Base(clixPath)+".raw")
		if err != nil {
			return err
		}
		return os.WriteFile(clixPath, packed, 0o644)
	}
	out, err := os.Create(clixPath)
	if err != nil {
		return err
	}
	defer out.Close()
	enc, err := newZstdWriter(out, level)
	if err != nil {
		return err
	}
	if _, err := enc.Write(rawBuf.Bytes()); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	return out.Sync()
}

const (
	opRepeat = 0x80
	opSeq    = 0x81
	opBlock  = 0x82
	opMotion = 0x83
	opPure0  = 0xF0
	opBG     = 0xFA
	opS      = 0xFB
	opRGBA   = 0xFC
	opT      = 0xFD
	opMacro  = 0xFE
)

const (
	vlxFrameKey   = 0x01
	vlxFrameDelta = 0x02
	vlxFrameB     = 0x03
	vlxFrameBRef  = 0x04
	vlxFlagBG     = 0x01
)

const (
	vlxDefaultBlockDim        = 8
	vlx2DefaultBlockDim       = 16
	vlxDefaultSearchRadius    = 4
	vlxDefaultMotionThreshold = 1
	vlxDefaultBFrames         = 2
)

const (
	vlxDctRiceK    = 3
	vlxDctResRiceK = 2
	vlxMvRiceK     = 2
)

var blxPureList = []RGBA{{0, 0, 0, 255}, {255, 255, 255, 255}, {255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}, {255, 255, 0, 255}, {255, 165, 0, 255}, {128, 0, 128, 255}}
var blxPureIndex = map[string]byte{"K": 0, "W": 1, "R": 2, "G": 3, "B": 4, "Y": 5, "O": 6, "P": 7}

const (
	blxMacroMaxEntries = 64
	blxMacroMinUses    = 4
)

func blxLiteralHex(tok string) (string, error) {
	switch tok {
	case "BG", "S", "T":
		return "", nil
	}
	if _, ok := blxPureIndex[tok]; ok {
		return "", nil
	}
	var px RGBA
	var err error
	switch {
	case len(tok) == 8 && isAllHex(tok):
		px, err = parseHexTokenCompact(tok)
	case strings.HasPrefix(tok, "#"):
		px, err = parseHexTokenHash(tok)
	default:
		px, err = tokenToRGBA(tok, nil, nil)
	}
	if err != nil {
		return "", err
	}
	return rgbaToCompactHex(px), nil
}

func blxCollectLiteralFreq(tokens []string) (map[string]int, error) {
	freq := make(map[string]int)
	for _, t := range tokens {
		if strings.HasPrefix(t, "(") {
			in, _, err := blxParseGroup(t)
			if err != nil {
				return nil, err
			}
			for _, inner := range in {
				h, err := blxLiteralHex(inner)
				if err != nil {
					return nil, err
				}
				if h != "" {
					freq[h]++
				}
			}
			continue
		}
		base := t
		if strings.Contains(t, "*") {
			i := strings.LastIndexByte(t, '*')
			if i > 0 {
				cntStr := t[i+1:]
				if isAllDigits(cntStr) {
					base = t[:i]
				}
			}
		}
		h, err := blxLiteralHex(base)
		if err != nil {
			return nil, err
		}
		if h != "" {
			freq[h]++
		}
	}
	return freq, nil
}

func blxBuildMacros(tokens []string) ([]RGBA, map[string]byte, error) {
	freq, err := blxCollectLiteralFreq(tokens)
	if err != nil {
		return nil, nil, err
	}
	type kv struct {
		hex string
		n   int
	}
	list := make([]kv, 0, len(freq))
	for h, n := range freq {
		list = append(list, kv{hex: h, n: n})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].n != list[j].n {
			return list[i].n > list[j].n
		}
		return list[i].hex < list[j].hex
	})
	macros := make([]RGBA, 0, blxMacroMaxEntries)
	macroHexToIndex := make(map[string]byte, blxMacroMaxEntries)
	for _, it := range list {
		if it.n < blxMacroMinUses || len(macros) >= blxMacroMaxEntries {
			break
		}
		px, err := parseHexTokenCompact(it.hex)
		if err != nil {
			return nil, nil, err
		}
		macroHexToIndex[it.hex] = byte(len(macros))
		macros = append(macros, px)
	}
	return macros, macroHexToIndex, nil
}

func writeUvarint(w io.Writer, x uint64) error {
	var buf [10]byte
	n := binary.PutUvarint(buf[:], x)
	_, err := w.Write(buf[:n])
	return err
}

func blxWriteSimpleToken(w io.Writer, tok string, macroHexToIndex map[string]byte) error {
	if tok == "BG" {
		_, err := w.Write([]byte{opBG})
		return err
	}
	if tok == "S" {
		_, err := w.Write([]byte{opS})
		return err
	}
	if idx, ok := blxPureIndex[tok]; ok {
		_, err := w.Write([]byte{opPure0 + idx})
		return err
	}
	var px RGBA
	var err error
	switch {
	case len(tok) == 8 && isAllHex(tok):
		px, err = parseHexTokenCompact(tok)
	case strings.HasPrefix(tok, "#"):
		px, err = parseHexTokenHash(tok)
	default:
		px, err = tokenToRGBA(tok, nil, nil)
	}
	if err != nil {
		return err
	}
	if len(macroHexToIndex) > 0 {
		if idx, ok := macroHexToIndex[rgbaToCompactHex(px)]; ok {
			if _, err := w.Write([]byte{opMacro}); err != nil {
				return err
			}
			return writeUvarint(w, uint64(idx))
		}
	}
	if _, err := w.Write([]byte{opRGBA}); err != nil {
		return err
	}
	_, err = w.Write([]byte{px.R, px.G, px.B, px.A})
	return err
}

func blxParseGroup(token string) (innerTokens []string, count int, err error) {
	token = strings.TrimSpace(token)
	count = 1
	var inner string
	if strings.Contains(token, ")*") {
		pos := strings.LastIndex(token, ")*")
		inner = token[1:pos]
		cntStr := token[pos+2:]
		if !isAllDigits(cntStr) {
			return nil, 0, fmt.Errorf("bad repeat in %q", token)
		}
		v, _ := strconv.Atoi(cntStr)
		count = v
	} else {
		r := strings.LastIndexByte(token, ')')
		if r < 0 {
			return nil, 0, fmt.Errorf("malformed group: %q", token)
		}
		inner = token[1:r]
		tail := token[r+1:]
		if strings.HasPrefix(tail, "*") {
			nStr := tail[1:]
			if !isAllDigits(nStr) {
				return nil, 0, fmt.Errorf("bad repeat in %q", token)
			}
			v, _ := strconv.Atoi(nStr)
			count = v
		}
	}
	toks, err := tokenizeLine(inner)
	if err != nil {
		return nil, 0, err
	}
	exp, err := expandTokens(toks)
	if err != nil {
		return nil, 0, err
	}
	return exp, count, nil
}

func blxWriteRepeat(w io.Writer, base string, count int, macroHexToIndex map[string]byte) error {
	if count <= 0 {
		return nil
	}
	if _, err := w.Write([]byte{opRepeat}); err != nil {
		return err
	}
	if err := blxWriteSimpleToken(w, base, macroHexToIndex); err != nil {
		return err
	}
	return writeUvarint(w, uint64(count))
}

func blxWriteSeq(w io.Writer, inner []string, count int, macroHexToIndex map[string]byte) error {
	if count <= 0 || len(inner) == 0 {
		return nil
	}
	if _, err := w.Write([]byte{opSeq}); err != nil {
		return err
	}
	if err := writeUvarint(w, uint64(len(inner))); err != nil {
		return err
	}
	if err := writeUvarint(w, uint64(count)); err != nil {
		return err
	}
	for _, t := range inner {
		if err := blxWriteSimpleToken(w, t, macroHexToIndex); err != nil {
			return err
		}
	}
	return nil
}

func encodeBLIXLegacy(imagePath, blixPath string, st encodeSettings, ffmpegPath string) error {
	src, err := decodeImageFile(imagePath, ffmpegPath)
	if err != nil {
		return err
	}
	img, err := applyImageModeSettings(imageToNRGBA(src), st)
	if err != nil {
		return err
	}
	b := img.Bounds()
	width, height := b.Dx(), b.Dy()
	pixels := imageToPixels(img)
	var bg RGBA
	var bgShare float64
	var bgToken string
	if st.enableBackground {
		bg, bgShare = detectBackground(pixels)
		bgToken = rgbaToToken(bg)
	}
	useBG := st.enableBackground && bgShare >= st.backgroundMinShare
	if useBG && len(bgToken) < len("BG") {
		useBG = false
	}
	var tokens []string
	var prev *RGBA
	for i, px := range pixels {
		if useBG && px == bg {
			tokens = append(tokens, "BG")
			tmp := px
			prev = &tmp
			continue
		}
		if prev == nil {
			tokens = append(tokens, rgbaToToken(px))
			tmp := px
			prev = &tmp
			continue
		}
		nextChanges := i+1 >= len(pixels) || (i+1)%width == 0 || pixels[i+1] != px
		if i%width != 0 && px != pixels[i-1] && nextChanges && st.deltaSnapThreshold > 0 && withinDelta(px, *prev, st.deltaSnapThreshold) {
			tokens = append(tokens, "S")
		} else {
			tokens = append(tokens, rgbaToToken(px))
			tmp := px
			prev = &tmp
		}
	}
	tmp := tokens
	if st.enableTokenRLE {
		tmp = rleTokens(tmp)
	}
	if st.enableSequenceRLE {
		tmp = sequenceRLE(tmp, st.sequenceRLEMaxSeqLen)
	}
	blxMacros, blxMacroHexToIndex, err := blxBuildMacros(tmp)
	if err != nil {
		return err
	}
	out, err := os.Create(blixPath)
	if err != nil {
		return err
	}
	defer out.Close()
	level := clampInt(st.zstdLevel, 1, 22)
	enc, err := newZstdWriter(out, level)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(enc)
	if _, err := fmt.Fprintf(bw, "BLIX %s\nWIDTH=%d\nHEIGHT=%d\nZSTD_LEVEL=%d\n", blixLegacyVersion, width, height, level); err != nil {
		return err
	}
	if useBG {
		if _, err := fmt.Fprintf(bw, "BG=%02X%02X%02X%02X\n", bg.R, bg.G, bg.B, bg.A); err != nil {
			return err
		}
	}
	if len(blxMacros) > 0 {
		var m strings.Builder
		m.WriteString("MACROS=")
		for i, px := range blxMacros {
			if i > 0 {
				m.WriteByte(',')
			}
			m.WriteString(rgbaToCompactHex(px))
		}
		if _, err := bw.WriteString(m.String() + "\n"); err != nil {
			return err
		}
	}
	if _, err := bw.WriteString("\n"); err != nil {
		return err
	}
	for _, t := range tmp {
		if strings.HasPrefix(t, "(") {
			in, cnt, e := blxParseGroup(t)
			if e != nil {
				return e
			}
			if err := blxWriteSeq(bw, in, cnt, blxMacroHexToIndex); err != nil {
				return err
			}
			continue
		}
		if strings.Contains(t, "*") {
			i := strings.LastIndexByte(t, '*')
			base := t[:i]
			cntStr := t[i+1:]
			if !isAllDigits(cntStr) {
				return fmt.Errorf("bad repeat: %q", t)
			}
			n, _ := strconv.Atoi(cntStr)
			if err := blxWriteRepeat(bw, base, n, blxMacroHexToIndex); err != nil {
				return err
			}
			continue
		}
		if err := blxWriteSimpleToken(bw, t, blxMacroHexToIndex); err != nil {
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	return nil
}

func vlxBuildTokens(pixels []RGBA, prevFrame []RGBA, st encodeSettings, useTemporal bool) (tokens []string, bg *RGBA, useBG bool) {
	var bgVal RGBA
	var bgShare float64
	var bgToken string
	if st.enableBackground {
		bgVal, bgShare = detectBackground(pixels)
		bgToken = rgbaToToken(bgVal)
	}
	useBG = st.enableBackground && bgShare >= st.backgroundMinShare
	if useBG && len(bgToken) < len("BG") {
		useBG = false
	}
	var prev *RGBA
	for i, px := range pixels {
		if useTemporal && prevFrame != nil && i < len(prevFrame) && px == prevFrame[i] {
			tokens = append(tokens, "T")
			tmp := px
			prev = &tmp
			continue
		}
		if useBG && px == bgVal {
			tokens = append(tokens, "BG")
			tmp := px
			prev = &tmp
			continue
		}
		if prev == nil {
			tokens = append(tokens, rgbaToToken(px))
			tmp := px
			prev = &tmp
			continue
		}
		if st.deltaSnapThreshold > 0 && withinDelta(px, *prev, st.deltaSnapThreshold) {
			tokens = append(tokens, "S")
		} else {
			tokens = append(tokens, rgbaToToken(px))
			tmp := px
			prev = &tmp
		}
	}
	if useBG {
		bg = &bgVal
	}
	return tokens, bg, useBG
}

func vlxBuildBlockTokens(pixels []RGBA, st encodeSettings, useBG bool, bg RGBA, blockX, blockY, blockW, blockH, frameW int) []string {
	var tokens []string
	var prev *RGBA
	for y := 0; y < blockH; y++ {
		for x := 0; x < blockW; x++ {
			idx := (blockY+y)*frameW + (blockX + x)
			px := pixels[idx]
			if useBG && px == bg {
				tokens = append(tokens, "BG")
				tmp := px
				prev = &tmp
				continue
			}
			if prev == nil {
				tokens = append(tokens, rgbaToToken(px))
				tmp := px
				prev = &tmp
				continue
			}
			if st.deltaSnapThreshold > 0 && withinDelta(px, *prev, st.deltaSnapThreshold) {
				tokens = append(tokens, "S")
			} else {
				tokens = append(tokens, rgbaToToken(px))
				tmp := px
				prev = &tmp
			}
		}
	}
	return tokens
}

func blockMatchScore(pixels, prev []RGBA, frameW int, curX, curY, srcX, srcY, blockW, blockH, threshold int) (int, bool) {
	sad := 0
	limit := threshold * blockW * blockH * 4
	if threshold == 0 {
		for y := 0; y < blockH; y++ {
			for x := 0; x < blockW; x++ {
				cur := pixels[(curY+y)*frameW+(curX+x)]
				ref := prev[(srcY+y)*frameW+(srcX+x)]
				if cur != ref {
					return 1, false
				}
			}
		}
		return 0, true
	}
	for y := 0; y < blockH; y++ {
		for x := 0; x < blockW; x++ {
			cur := pixels[(curY+y)*frameW+(curX+x)]
			ref := prev[(srcY+y)*frameW+(srcX+x)]
			sad += absInt(int(cur.R) - int(ref.R))
			sad += absInt(int(cur.G) - int(ref.G))
			sad += absInt(int(cur.B) - int(ref.B))
			sad += absInt(int(cur.A) - int(ref.A))
			if sad > limit {
				return sad, false
			}
		}
	}
	return sad, true
}

func findMotionVector(pixels, prev []RGBA, frameW, frameH int, curX, curY, blockW, blockH, radius, threshold int) (int, int, bool) {
	if prev == nil {
		return 0, 0, false
	}
	if _, ok := blockMatchScore(pixels, prev, frameW, curX, curY, curX, curY, blockW, blockH, threshold); ok {
		return 0, 0, true
	}
	for dy := -radius; dy <= radius; dy++ {
		for dx := -radius; dx <= radius; dx++ {
			if dx == 0 && dy == 0 {
				continue
			}
			sx := curX + dx
			sy := curY + dy
			if sx < 0 || sy < 0 || sx+blockW > frameW || sy+blockH > frameH {
				continue
			}
			if _, ok := blockMatchScore(pixels, prev, frameW, curX, curY, sx, sy, blockW, blockH, threshold); ok {
				return dx, dy, true
			}
		}
	}
	return 0, 0, false
}

func planeToMatchI16(p []float64) []int16 {
	if p == nil {
		return nil
	}
	out := make([]int16, len(p))
	for i, v := range p {
		out[i] = int16(v + 0.5)
	}
	return out
}

func blockMatchScoreI16(cur, ref []int16, frameW, frameH, curX, curY, srcX, srcY, blockW, blockH, threshold int) (int, bool) {
	if curX < 0 || curY < 0 || srcX < 0 || srcY < 0 || curX+blockW > frameW || curY+blockH > frameH || srcX+blockW > frameW || srcY+blockH > frameH {
		return 0, false
	}
	sad := nativeSADI16(cur, curY*frameW+curX, frameW, ref, srcY*frameW+srcX, frameW, blockW, blockH)
	if threshold == 0 {
		return sad, sad == 0
	}
	limit := threshold * blockW * blockH
	return sad, sad <= limit
}

func exhaustiveMotionI16(cur, ref []int16, frameW, frameH, curX, curY, blockW, blockH, radius, threshold int) (int, int, int, bool) {
	bestSad := int(^uint(0) >> 1)
	bestDx, bestDy := 0, 0
	found := false
	for dy := -radius; dy <= radius; dy++ {
		for dx := -radius; dx <= radius; dx++ {
			sad, ok := blockMatchScoreI16(cur, ref, frameW, frameH, curX, curY, curX+dx, curY+dy, blockW, blockH, threshold)
			if !ok {
				continue
			}
			if sad < bestSad {
				bestSad, bestDx, bestDy, found = sad, dx, dy, true
				if sad == 0 {
					return bestDx, bestDy, bestSad, true
				}
			}
		}
	}
	return bestDx, bestDy, bestSad, found
}

func blockSADI16(cur, ref []int16, frameW, frameH, curX, curY, srcX, srcY, blockW, blockH int) (int, bool) {
	if curX < 0 || curY < 0 || srcX < 0 || srcY < 0 || curX+blockW > frameW || curY+blockH > frameH || srcX+blockW > frameW || srcY+blockH > frameH {
		return 0, false
	}
	return nativeSADI16(cur, curY*frameW+curX, frameW, ref, srcY*frameW+srcX, frameW, blockW, blockH), true
}

func mvRiceBitCost(v int, k uint8) int {
	u := uint32(int32(v<<1) ^ int32(v>>31))
	return int(u>>k) + 1 + int(k)
}

func diamondMotionI16(cur, ref []int16, frameW, frameH, curX, curY, blockW, blockH, radius, threshold int) (int, int, int, bool) {
	type pt struct{ dx, dy int }
	large := [...]pt{{0, -2}, {0, 2}, {-2, 0}, {2, 0}, {-1, -1}, {-1, 1}, {1, -1}, {1, 1}}
	const refine = 2

	bestDx, bestDy := 0, 0
	bestSad := int(^uint(0) >> 1)
	bestScore := int(^uint(0) >> 1)
	found := false

	mvCost := func(dx, dy int) int {
		if threshold <= 0 || (dx == 0 && dy == 0) {
			return 0
		}
		return 2 * (mvRiceBitCost(dx, vlxMvRiceK) + mvRiceBitCost(dy, vlxMvRiceK) - 2*int(1+vlxMvRiceK))
	}

	eval := func(dx, dy int) (int, int, bool) {
		if dx < -radius || dx > radius || dy < -radius || dy > radius {
			return 0, 0, false
		}
		sad, ok := blockSADI16(cur, ref, frameW, frameH, curX, curY, curX+dx, curY+dy, blockW, blockH)
		if !ok {
			return 0, 0, false
		}
		return sad, sad + mvCost(dx, dy), true
	}

	accept := func() (int, int, int, bool) {
		if !found {
			return 0, 0, 0, false
		}
		if bestSad > threshold*blockW*blockH {
			return bestDx, bestDy, bestSad, false
		}
		return bestDx, bestDy, bestSad, true
	}

	if sad, score, ok := eval(0, 0); ok {
		bestSad, bestScore, bestDx, bestDy, found = sad, score, 0, 0, true
		if sad == 0 {
			return 0, 0, 0, true
		}
	}

	for steps := 0; steps < 4*radius+4; steps++ {
		moveDx, moveDy := bestDx, bestDy
		improved := false
		for _, p := range large {
			dx, dy := bestDx+p.dx, bestDy+p.dy
			sad, score, ok := eval(dx, dy)
			if !ok {
				continue
			}
			if !found || score < bestScore || (score == bestScore && sad < bestSad) {
				bestSad, bestScore, moveDx, moveDy, found, improved = sad, score, dx, dy, true, true
			}
		}
		if !improved {
			break
		}
		bestDx, bestDy = moveDx, moveDy
		if bestSad == 0 {
			return bestDx, bestDy, 0, true
		}
	}

	cx, cy := bestDx, bestDy
	for dy := cy - refine; dy <= cy+refine; dy++ {
		for dx := cx - refine; dx <= cx+refine; dx++ {
			if dx == cx && dy == cy {
				continue
			}
			sad, score, ok := eval(dx, dy)
			if !ok {
				continue
			}
			if !found || score < bestScore || (score == bestScore && sad < bestSad) {
				bestSad, bestScore, bestDx, bestDy, found = sad, score, dx, dy, true
			}
		}
	}

	return accept()
}

func findBestMotionVectorI16(cur, ref []int16, frameW, frameH, curX, curY, blockW, blockH, radius, threshold int) (int, int, int, bool) {
	if ref == nil {
		return 0, 0, 0, false
	}
	if radius < 0 {
		radius = 0
	}
	if threshold == 0 || radius <= 1 {
		return exhaustiveMotionI16(cur, ref, frameW, frameH, curX, curY, blockW, blockH, radius, threshold)
	}
	return diamondMotionI16(cur, ref, frameW, frameH, curX, curY, blockW, blockH, radius, threshold)
}

func blockSADBiI16(cur, refA, refB []int16, frameW, frameH, curX, curY, blockW, blockH, dxA, dyA, dxB, dyB int) (int, bool) {
	if refA == nil || refB == nil {
		return 0, false
	}
	sxA := curX + dxA
	syA := curY + dyA
	sxB := curX + dxB
	syB := curY + dyB
	if sxA < 0 || syA < 0 || sxB < 0 || syB < 0 || sxA+blockW > frameW || syA+blockH > frameH || sxB+blockW > frameW || syB+blockH > frameH {
		return 0, false
	}
	return nativeSADBiI16(cur, curY*frameW+curX, frameW, refA, syA*frameW+sxA, frameW, refB, syB*frameW+sxB, frameW, blockW, blockH), true
}

func fillPredBlock(pred, ref []float64, frameW, frameH int, bx, by, bw, bh, dx, dy int) {
	if ref == nil {
		return
	}
	sx := bx + dx
	sy := by + dy
	if sx < 0 || sy < 0 || sx+bw > frameW || sy+bh > frameH {
		return
	}
	nativeCopyBlock(pred, by*frameW+bx, frameW, ref, sy*frameW+sx, frameW, bw, bh)
}

func fillPredBlockBi(pred, refA, refB []float64, frameW, frameH int, bx, by, bw, bh, dxA, dyA, dxB, dyB int) {
	if refA == nil || refB == nil {
		return
	}
	sxA := bx + dxA
	syA := by + dyA
	sxB := bx + dxB
	syB := by + dyB
	if sxA < 0 || syA < 0 || sxB < 0 || syB < 0 || sxA+bw > frameW || syA+bh > frameH || sxB+bw > frameW || syB+bh > frameH {
		return
	}
	nativeCopyBlockBi(pred, by*frameW+bx, frameW, refA, syA*frameW+sxA, frameW, refB, syB*frameW+sxB, frameW, bw, bh)
}

func floorDivPositiveDenom(a, b int) int {
	q := a / b
	r := a % b
	if r != 0 && a < 0 {
		q--
	}
	return q
}

func fillPredBlockChroma(pred, ref []float64, cw, ch, subX, subY int, bx, by, bw, bh, dx, dy int) {
	if ref == nil {
		return
	}
	cbx := bx / subX
	cby := by / subY
	cbw := (bw + subX - 1) / subX
	cbh := (bh + subY - 1) / subY
	cdx := floorDivPositiveDenom(dx, subX)
	cdy := floorDivPositiveDenom(dy, subY)
	fx := dx - cdx*subX
	fy := dy - cdy*subY
	sx := cbx + cdx
	sy := cby + cdy
	extraX := 0
	extraY := 0
	if fx != 0 {
		extraX = 1
	}
	if fy != 0 {
		extraY = 1
	}
	if sx < 0 || sy < 0 || sx+cbw+extraX > cw || sy+cbh+extraY > ch {
		return
	}
	if fx == 0 && fy == 0 {
		for y := 0; y < cbh; y++ {
			for x := 0; x < cbw; x++ {
				pred[(cby+y)*cw+(cbx+x)] = ref[(sy+y)*cw+(sx+x)]
			}
		}
		return
	}
	wx := float64(fx) / float64(subX)
	wy := float64(fy) / float64(subY)
	for y := 0; y < cbh; y++ {
		for x := 0; x < cbw; x++ {
			i00 := (sy+y)*cw + (sx + x)
			p00 := ref[i00]
			p10 := p00
			p01 := p00
			p11 := p00
			if fx != 0 {
				p10 = ref[i00+1]
				p11 = p10
			}
			if fy != 0 {
				i01 := (sy+y+1)*cw + (sx + x)
				p01 = ref[i01]
				p11 = p01
				if fx != 0 {
					p11 = ref[i01+1]
				}
			}
			v0 := p00 + (p10-p00)*wx
			v1 := p01 + (p11-p01)*wx
			pred[(cby+y)*cw+(cbx+x)] = v0 + (v1-v0)*wy
		}
	}
}

func fillPredBlockChromaBi(pred, refA, refB []float64, cw, ch, subX, subY int, bx, by, bw, bh, dxA, dyA, dxB, dyB int) {
	if refA == nil || refB == nil {
		return
	}
	cbx := bx / subX
	cby := by / subY
	cbw := (bw + subX - 1) / subX
	cbh := (bh + subY - 1) / subY
	cdxA := floorDivPositiveDenom(dxA, subX)
	cdyA := floorDivPositiveDenom(dyA, subY)
	cdxB := floorDivPositiveDenom(dxB, subX)
	cdyB := floorDivPositiveDenom(dyB, subY)
	fxA := dxA - cdxA*subX
	fyA := dyA - cdyA*subY
	fxB := dxB - cdxB*subX
	fyB := dyB - cdyB*subY
	sxA := cbx + cdxA
	syA := cby + cdyA
	sxB := cbx + cdxB
	syB := cby + cdyB
	extraXA, extraYA := 0, 0
	extraXB, extraYB := 0, 0
	if fxA != 0 {
		extraXA = 1
	}
	if fyA != 0 {
		extraYA = 1
	}
	if fxB != 0 {
		extraXB = 1
	}
	if fyB != 0 {
		extraYB = 1
	}
	if sxA < 0 || syA < 0 || sxB < 0 || syB < 0 || sxA+cbw+extraXA > cw || syA+cbh+extraYA > ch || sxB+cbw+extraXB > cw || syB+cbh+extraYB > ch {
		return
	}
	wxA := float64(fxA) / float64(subX)
	wyA := float64(fyA) / float64(subY)
	wxB := float64(fxB) / float64(subX)
	wyB := float64(fyB) / float64(subY)

	sample := func(ref []float64, sx, sy, x, y int, fx, fy int, wx, wy float64) float64 {
		i00 := (sy+y)*cw + (sx + x)
		p00 := ref[i00]
		p10 := p00
		p01 := p00
		p11 := p00
		if fx != 0 {
			p10 = ref[i00+1]
			p11 = p10
		}
		if fy != 0 {
			i01 := (sy+y+1)*cw + (sx + x)
			p01 = ref[i01]
			p11 = p01
			if fx != 0 {
				p11 = ref[i01+1]
			}
		}
		v0 := p00 + (p10-p00)*wx
		v1 := p01 + (p11-p01)*wx
		return v0 + (v1-v0)*wy
	}

	for y := 0; y < cbh; y++ {
		for x := 0; x < cbw; x++ {
			a := sample(refA, sxA, syA, x, y, fxA, fyA, wxA, wyA)
			b := sample(refB, sxB, syB, x, y, fxB, fyB, wxB, wyB)
			pred[(cby+y)*cw+(cbx+x)] = (a + b) / 2
		}
	}
}

func vlxWriteSimpleToken(w io.Writer, tok string) error {
	switch tok {
	case "BG":
		_, err := w.Write([]byte{opBG})
		return err
	case "S":
		_, err := w.Write([]byte{opS})
		return err
	case "T":
		_, err := w.Write([]byte{opT})
		return err
	}
	if idx, ok := blxPureIndex[tok]; ok {
		_, err := w.Write([]byte{opPure0 + idx})
		return err
	}
	var px RGBA
	var err error
	switch {
	case len(tok) == 8 && isAllHex(tok):
		px, err = parseHexTokenCompact(tok)
	case strings.HasPrefix(tok, "#"):
		px, err = parseHexTokenHash(tok)
	default:
		px, err = tokenToRGBA(tok, nil, nil)
	}
	if err != nil {
		return err
	}
	if _, err := w.Write([]byte{opRGBA}); err != nil {
		return err
	}
	_, err = w.Write([]byte{px.R, px.G, px.B, px.A})
	return err
}

func vlxWriteRepeat(w io.Writer, base string, count int) error {
	if count <= 0 {
		return nil
	}
	if _, err := w.Write([]byte{opRepeat}); err != nil {
		return err
	}
	if err := vlxWriteSimpleToken(w, base); err != nil {
		return err
	}
	return writeUvarint(w, uint64(count))
}

func vlxWriteSeq(w io.Writer, inner []string, count int) error {
	if count <= 0 || len(inner) == 0 {
		return nil
	}
	if _, err := w.Write([]byte{opSeq}); err != nil {
		return err
	}
	if err := writeUvarint(w, uint64(len(inner))); err != nil {
		return err
	}
	if err := writeUvarint(w, uint64(count)); err != nil {
		return err
	}
	for _, t := range inner {
		if err := vlxWriteSimpleToken(w, t); err != nil {
			return err
		}
	}
	return nil
}

func listFrameFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		files = append(files, filepath.Join(dir, ent.Name()))
	}
	sort.Strings(files)
	return files, nil
}

func encodeVLIX(dirPath, outPath string, st encodeSettings, fps float64, keyInterval int, audio []byte, ffmpegPath string, motion bool, blockDim, searchRadius, motionThreshold int, codec string) error {
	if keyInterval <= 0 {
		keyInterval = 1
	}
	frames, err := listFrameFiles(dirPath)
	if err != nil {
		return err
	}
	if len(frames) == 0 {
		return errors.New("no frames found")
	}
	firstFile := frames[0]
	firstImgRaw, err := decodeImageFile(firstFile, ffmpegPath)
	if err != nil {
		return err
	}
	firstImg, err := prepareImageForEncoding(firstImgRaw, st)
	if err != nil {
		return err
	}
	b := firstImg.Bounds()
	width, height := b.Dx(), b.Dy()

	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	level := clampInt(st.zstdLevel, 1, 22)
	enc, err := newZstdWriter(out, level)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(enc)
	writeLine := func(s string) error { _, err := bw.WriteString(s + "\n"); return err }
	writeLines := func(lines ...string) error {
		for _, line := range lines {
			if err := writeLine(line); err != nil {
				return err
			}
		}
		return nil
	}
	headerLines := []string{
		"VLIX " + vlixVersion,
		"CODEC=" + codec,
		"ENCODER=" + encoderVersion,
		"CLIX=" + clixVersion,
		"BLIX=" + blixVersion,
		fmt.Sprintf("WIDTH=%d", width),
		fmt.Sprintf("HEIGHT=%d", height),
		fmt.Sprintf("FPS=%.6g", fps),
		fmt.Sprintf("FRAMES=%d", len(frames)),
		fmt.Sprintf("KEY_INTERVAL=%d", keyInterval),
		fmt.Sprintf("MODE=%s", st.mode),
		fmt.Sprintf("ROUND_STEP=%d", st.roundStep),
		fmt.Sprintf("DELTA_SNAP_THRESHOLD=%d", st.deltaSnapThreshold),
		fmt.Sprintf("PALETTE_SIZE=%d", st.paletteSize),
		fmt.Sprintf("PALETTE_DITHER=%d", boolTo01(st.paletteDither)),
		fmt.Sprintf("BLOCK_SIZE=%d", st.blockSize),
		fmt.Sprintf("BLOCK_VAR_THRESHOLD=%g", st.blockVarThreshold),
		fmt.Sprintf("ZSTD_LEVEL=%d", level),
		"HEX_ALPHA=1",
	}
	if motion {
		headerLines = append(headerLines,
			"MOTION=1",
			fmt.Sprintf("BLOCK_DIM=%d", blockDim),
			fmt.Sprintf("SEARCH_RADIUS=%d", searchRadius),
			fmt.Sprintf("MOTION_THRESHOLD=%d", motionThreshold),
		)
	}
	if len(audio) > 0 {
		headerLines = append(headerLines,
			"AUDIO_CODEC=ALIX1",
			fmt.Sprintf("AUDIO_BYTES=%d", len(audio)),
		)
	}
	headerLines = append(headerLines, "")
	if err := writeLines(headerLines...); err != nil {
		return err
	}

	var prevFrame []RGBA
	for i, framePath := range frames {
		raw, err := decodeImageFile(framePath, ffmpegPath)
		if err != nil {
			return err
		}
		img, err := prepareImageForEncoding(raw, st)
		if err != nil {
			return err
		}
		if img.Bounds().Dx() != width || img.Bounds().Dy() != height {
			return fmt.Errorf("frame size mismatch for %s (got %dx%d, expected %dx%d)", framePath, img.Bounds().Dx(), img.Bounds().Dy(), width, height)
		}
		pixels := imageToPixels(img)
		keyframe := i%keyInterval == 0
		frameType := byte(vlxFrameDelta)
		useTemporal := true
		if keyframe || prevFrame == nil {
			frameType = vlxFrameKey
			useTemporal = false
		}
		if err := bw.WriteByte(frameType); err != nil {
			return err
		}
		if motion {
			flags := byte(0)
			var bg RGBA
			var useBG bool
			if st.enableBackground {
				var share float64
				bg, share = detectBackground(pixels)
				if share >= st.backgroundMinShare && len(rgbaToToken(bg)) >= len("BG") {
					useBG = true
				}
			}
			if useBG {
				flags |= vlxFlagBG
			}
			if err := bw.WriteByte(flags); err != nil {
				return err
			}
			if useBG {
				if _, err := bw.Write([]byte{bg.R, bg.G, bg.B, bg.A}); err != nil {
					return err
				}
			}
			blockW := blockDim
			blockH := blockDim
			for by := 0; by < height; by += blockH {
				hh := blockH
				if by+hh > height {
					hh = height - by
				}
				for bx := 0; bx < width; bx += blockW {
					ww := blockW
					if bx+ww > width {
						ww = width - bx
					}
					if useTemporal && prevFrame != nil {
						if dx, dy, ok := findMotionVector(pixels, prevFrame, width, height, bx, by, ww, hh, searchRadius, motionThreshold); ok {
							if err := bw.WriteByte(opMotion); err != nil {
								return err
							}
							if err := bw.WriteByte(byte(int8(dx))); err != nil {
								return err
							}
							if err := bw.WriteByte(byte(int8(dy))); err != nil {
								return err
							}
							continue
						}
					}
					if err := bw.WriteByte(opBlock); err != nil {
						return err
					}
					tokens := vlxBuildBlockTokens(pixels, st, useBG, bg, bx, by, ww, hh, width)
					if st.enableTokenRLE {
						tokens = rleTokens(tokens)
					}
					if st.enableSequenceRLE {
						tokens = sequenceRLE(tokens, st.sequenceRLEMaxSeqLen)
					}
					for _, t := range tokens {
						if strings.HasPrefix(t, "(") {
							in, cnt, e := blxParseGroup(t)
							if e != nil {
								return e
							}
							if err := vlxWriteSeq(bw, in, cnt); err != nil {
								return err
							}
							continue
						}
						if strings.Contains(t, "*") {
							i := strings.LastIndexByte(t, '*')
							base := t[:i]
							cntStr := t[i+1:]
							if !isAllDigits(cntStr) {
								return fmt.Errorf("bad repeat: %q", t)
							}
							n, _ := strconv.Atoi(cntStr)
							if err := vlxWriteRepeat(bw, base, n); err != nil {
								return err
							}
							continue
						}
						if err := vlxWriteSimpleToken(bw, t); err != nil {
							return err
						}
					}
				}
			}
		} else {
			tokens, bgPtr, useBGTokens := vlxBuildTokens(pixels, prevFrame, st, useTemporal)
			if st.enableTokenRLE {
				tokens = rleTokens(tokens)
			}
			if st.enableSequenceRLE {
				tokens = sequenceRLE(tokens, st.sequenceRLEMaxSeqLen)
			}
			flags := byte(0)
			if useBGTokens {
				flags |= vlxFlagBG
			}
			if err := bw.WriteByte(flags); err != nil {
				return err
			}
			if useBGTokens && bgPtr != nil {
				if _, err := bw.Write([]byte{bgPtr.R, bgPtr.G, bgPtr.B, bgPtr.A}); err != nil {
					return err
				}
			}
			for _, t := range tokens {
				if strings.HasPrefix(t, "(") {
					in, cnt, e := blxParseGroup(t)
					if e != nil {
						return e
					}
					if err := vlxWriteSeq(bw, in, cnt); err != nil {
						return err
					}
					continue
				}
				if strings.Contains(t, "*") {
					i := strings.LastIndexByte(t, '*')
					base := t[:i]
					cntStr := t[i+1:]
					if !isAllDigits(cntStr) {
						return fmt.Errorf("bad repeat: %q", t)
					}
					n, _ := strconv.Atoi(cntStr)
					if err := vlxWriteRepeat(bw, base, n); err != nil {
						return err
					}
					continue
				}
				if err := vlxWriteSimpleToken(bw, t); err != nil {
					return err
				}
			}
		}
		prevFrame = pixels
		printProgress(i+1, len(frames))
	}
	if len(audio) > 0 {
		if _, err := bw.Write(audio); err != nil {
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	return nil
}

func encodeVLIX2(dirPath, outPath string, st encodeSettings, fps float64, keyInterval int, audio []byte, ffmpegPath string, chromaMode string, dctQuality, dctResQuality int, motion bool, blockDim, searchRadius, motionThreshold int, bframes int, fast bool) error {
	if keyInterval <= 0 {
		keyInterval = 1
	}
	dctPred := true
	dctZeroRun := true
	dctBlockSkip := true
	dctAcMag := true
	dctPlaneMask := true
	frames, err := listFrameFiles(dirPath)
	if err != nil {
		return err
	}
	if len(frames) == 0 {
		return errors.New("no frames found")
	}
	firstFile := frames[0]
	firstImgRaw, err := decodeImageFile(firstFile, ffmpegPath)
	if err != nil {
		return err
	}
	vlixSt := st
	if vlixSt.mode == "safe" && vlixSt.roundStep == 2 {
		vlixSt.roundStep = 0
	}
	firstImg, err := prepareImageForEncoding(firstImgRaw, vlixSt)
	if err != nil {
		return err
	}
	b := firstImg.Bounds()
	width, height := b.Dx(), b.Dy()

	alphaEnabled := true
	if !fast {
		alphaEnabled, err = detectFramesAlpha(frames, vlixSt, ffmpegPath)
		if err != nil {
			return err
		}
	}

	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	level := clampInt(st.zstdLevel, 1, 22)
	enc, err := newZstdWriter(out, level)
	if err != nil {
		return err
	}
	var bw *bufio.Writer
	if vlixStats != nil {
		bw = bufio.NewWriter(countingWriter{w: enc, n: &vlixStats.rawBytes})
	} else {
		bw = bufio.NewWriter(enc)
	}
	writeLine := func(s string) error { _, err := bw.WriteString(s + "\n"); return err }
	writeLines := func(lines ...string) error {
		for _, line := range lines {
			if err := writeLine(line); err != nil {
				return err
			}
		}
		return nil
	}
	headerLines := []string{
		"VLIX " + vlixVersion,
		"CODEC=" + vlixCodecV2,
		"ENCODER=" + encoderVersion,
		fmt.Sprintf("WIDTH=%d", width),
		fmt.Sprintf("HEIGHT=%d", height),
		fmt.Sprintf("FPS=%.6g", fps),
		fmt.Sprintf("FRAMES=%d", len(frames)),
		fmt.Sprintf("KEY_INTERVAL=%d", keyInterval),
		fmt.Sprintf("CHROMA=%s", strings.ToUpper(chromaMode)),
		fmt.Sprintf("BLOCK_DIM=%d", blockDim),
		fmt.Sprintf("BFRAMES=%d", bframes),
		"DCT_BLOCK=8",
		fmt.Sprintf("DCT_QUALITY=%d", dctQuality),
		fmt.Sprintf("DCT_RES_QUALITY=%d", dctResQuality),
		fmt.Sprintf("DCT_DC_PRED=%d", boolToInt(dctPred)),
		fmt.Sprintf("DCT_ZERO_RUN=%d", boolToInt(dctZeroRun)),
		fmt.Sprintf("DCT_BLOCK_SKIP=%d", boolToInt(dctBlockSkip)),
		fmt.Sprintf("DCT_AC_MAG=%d", boolToInt(dctAcMag)),
		fmt.Sprintf("DCT_PLANE_MASK=%d", boolToInt(dctPlaneMask)),
		fmt.Sprintf("DCT_RICE_K=%d", vlxDctRiceK),
		fmt.Sprintf("DCT_RES_RICE_K=%d", vlxDctResRiceK),
		fmt.Sprintf("MV_RICE_K=%d", vlxMvRiceK),
		fmt.Sprintf("MOTION=%d", boolToInt(motion)),
		fmt.Sprintf("SEARCH_RADIUS=%d", searchRadius),
		fmt.Sprintf("MOTION_THRESHOLD=%d", motionThreshold),
		fmt.Sprintf("ZSTD_LEVEL=%d", level),
		fmt.Sprintf("ALPHA=%d", boolToInt(alphaEnabled)),
	}
	if len(audio) > 0 {
		headerLines = append(headerLines,
			"AUDIO_CODEC=ALIX1",
			fmt.Sprintf("AUDIO_BYTES=%d", len(audio)),
		)
	}
	headerLines = append(headerLines, "")
	if err := writeLines(headerLines...); err != nil {
		return err
	}

	qY := scaleQuantTable(jpegLumaQuant, dctQuality)
	qC := scaleQuantTable(jpegChromaQuant, dctQuality)
	qYRes := scaleQuantTable(jpegLumaQuant, dctResQuality)
	qCRes := scaleQuantTable(jpegChromaQuant, dctResQuality)
	encodePlane := func(w *bitWriter, plane []float64, pw, ph int, qtable [64]int, center bool, k uint8, wantRecon, clampRecon bool) ([]float64, error) {
		return encodePlaneDCTRiceExWithRecon(w, plane, pw, ph, qtable, center, k, dctPred, dctZeroRun, dctBlockSkip, dctAcMag, wantRecon, clampRecon)
	}
	type planeTask struct {
		enabled    bool
		plane      []float64
		pw         int
		ph         int
		qtable     [64]int
		center     bool
		k          uint8
		wantRecon  bool
		clampRecon bool
	}
	type planeTaskResult struct {
		bw    bitWriter
		recon []float64
	}
	encodePlaneTasks := func(tasks []planeTask) ([]planeTaskResult, error) {
		outParts := make([]planeTaskResult, len(tasks))
		var wg sync.WaitGroup
		var mu sync.Mutex
		var firstErr error
		for i := range tasks {
			t := tasks[i]
			if !t.enabled {
				continue
			}
			wg.Add(1)
			go func(idx int, task planeTask) {
				defer wg.Done()
				var bw bitWriter
				recon, err := encodePlane(&bw, task.plane, task.pw, task.ph, task.qtable, task.center, task.k, task.wantRecon, task.clampRecon)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					return
				}
				outParts[idx] = planeTaskResult{bw: bw, recon: recon}
			}(i, t)
		}
		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}
		return outParts, nil
	}

	plans, coding := buildVLIX2Plan(len(frames), keyInterval, bframes)
	refUses := buildVLIX2RefUseCounts(plans, coding)
	encodedCount := 0
	subX, subY := 1, 1
	switch strings.ToLower(strings.TrimSpace(chromaMode)) {
	case "422":
		subX = 2
	case "420":
		subX = 2
		subY = 2
	}
	refPlanes := make(map[int]ycbcrPlanes)
	bwBlocks := (width + blockDim - 1) / blockDim
	bhBlocks := (height + blockDim - 1) / blockDim
	opaqueAlphaPlane := filledPlane(width*height, 255)

	type prefetchedFrame struct {
		planes ycbcrPlanes
		err    error
	}
	prefetchWindow := clampInt(runtime.GOMAXPROCS(0), 2, 12)
	if prefetchWindow > len(coding) && len(coding) > 0 {
		prefetchWindow = len(coding)
	}
	prefetchChans := make([]chan prefetchedFrame, len(coding))
	for i := range prefetchChans {
		prefetchChans[i] = make(chan prefetchedFrame, 1)
	}
	prefetchSem := make(chan struct{}, prefetchWindow)
	stopPrefetch := make(chan struct{})
	defer close(stopPrefetch)
	go func() {
		for step, idx := range coding {
			select {
			case <-stopPrefetch:
				return
			case prefetchSem <- struct{}{}:
			}
			go func(step, idx int) {
				if idx < 0 || idx >= len(frames) {
					prefetchChans[step] <- prefetchedFrame{err: fmt.Errorf("frame index out of range: %d", idx)}
					return
				}
				framePath := frames[idx]
				raw, err := decodeImageFile(framePath, ffmpegPath)
				if err != nil {
					prefetchChans[step] <- prefetchedFrame{err: err}
					return
				}
				img, err := prepareImageForEncoding(raw, vlixSt)
				if err != nil {
					prefetchChans[step] <- prefetchedFrame{err: err}
					return
				}
				if img.Bounds().Dx() != width || img.Bounds().Dy() != height {
					prefetchChans[step] <- prefetchedFrame{err: fmt.Errorf("frame size mismatch for %s (got %dx%d, expected %dx%d)", framePath, img.Bounds().Dx(), img.Bounds().Dy(), width, height)}
					return
				}
				planes := buildYCbCrPlanes(img, chromaMode)
				if !alphaEnabled {
					planes.a = opaqueAlphaPlane
				}
				prefetchChans[step] <- prefetchedFrame{planes: planes}
			}(step, idx)
		}
	}()

	for step, idx := range coding {
		pf := <-prefetchChans[step]
		<-prefetchSem
		if pf.err != nil {
			return pf.err
		}
		plan := plans[idx]
		planes := pf.planes

		if err := bw.WriteByte(plan.ftype); err != nil {
			return err
		}
		if err := writeUvarint(bw, uint64(plan.idx)); err != nil {
			return err
		}

		if plan.ftype == vlxFrameKey {
			var coeffBits bitWriter
			keyMask := uint8(0x1 | 0x2 | 0x4)
			keyAlphaEncoded := alphaEnabled && !planeAllValue(planes.a, 255, 1e-6)
			if keyAlphaEncoded {
				keyMask |= 0x8
			}
			if dctPlaneMask {
				coeffBits.WriteBits(uint64(keyMask), 8)
			}
			needRecon := refUses[plan.idx] > 0
			tasks := []planeTask{
				{enabled: true, plane: planes.y, pw: planes.w, ph: planes.h, qtable: qY, center: true, k: vlxDctRiceK, wantRecon: needRecon, clampRecon: true},
				{enabled: true, plane: planes.cb, pw: planes.cw, ph: planes.ch, qtable: qC, center: true, k: vlxDctRiceK, wantRecon: needRecon, clampRecon: true},
				{enabled: true, plane: planes.cr, pw: planes.cw, ph: planes.ch, qtable: qC, center: true, k: vlxDctRiceK, wantRecon: needRecon, clampRecon: true},
				{enabled: keyAlphaEncoded, plane: planes.a, pw: planes.w, ph: planes.h, qtable: qY, center: true, k: vlxDctRiceK, wantRecon: needRecon, clampRecon: true},
			}
			parts, err := encodePlaneTasks(tasks)
			if err != nil {
				return err
			}
			for i := range tasks {
				if tasks[i].enabled {
					coeffBits.WriteFrom(&parts[i].bw)
					if vlixStats != nil {
						vlixStats.planeBits[vlixStatKey][i].Add(parts[i].bw.bitLen())
					}
				}
			}
			if vlixStats != nil {
				vlixStats.frames[vlixStatKey].Add(1)
			}
			coeffBytes := coeffBits.Bytes()
			if vlixStats != nil {
				vlixStats.coeffStream[vlixStatKey] = append(vlixStats.coeffStream[vlixStatKey], coeffBytes...)
			}
			if err := writeUvarint(bw, uint64(len(coeffBytes))); err != nil {
				return err
			}
			if _, err := bw.Write(coeffBytes); err != nil {
				return err
			}
			if needRecon {
				reconPlanes := ycbcrPlanes{
					y:    parts[0].recon,
					cb:   parts[1].recon,
					cr:   parts[2].recon,
					a:    filledPlane(planes.w*planes.h, 255),
					w:    planes.w,
					h:    planes.h,
					cw:   planes.cw,
					ch:   planes.ch,
					mode: planes.mode,
				}
				if keyAlphaEncoded {
					reconPlanes.a = parts[3].recon
				} else if alphaEnabled && !dctPlaneMask {
					reconPlanes.a = reconstructPlaneFromQuantizedDCT(planes.a, planes.w, planes.h, qY, true, true)
				}
				normalizeRefPlanesInPlace(&reconPlanes)
				refPlanes[plan.idx] = reconPlanes
			}
			encodedCount++
			printProgress(encodedCount, len(frames))
			continue
		}

		prevRef, ok := refPlanes[plan.refPrev]
		if !ok {
			return fmt.Errorf("missing reference frame %d", plan.refPrev)
		}
		nextRef := prevRef
		if plan.ftype == vlxFrameB {
			nr, ok := refPlanes[plan.refNext]
			if !ok {
				return fmt.Errorf("missing reference frame %d", plan.refNext)
			}
			nextRef = nr
		}

		if err := writeUvarint(bw, uint64(plan.refPrev)); err != nil {
			return err
		}
		if err := writeUvarint(bw, uint64(plan.refNext)); err != nil {
			return err
		}

		predY := make([]float64, width*height)
		var predA []float64
		if alphaEnabled {
			predA = make([]float64, width*height)
		}
		predCb := make([]float64, planes.cw*planes.ch)
		predCr := make([]float64, planes.cw*planes.ch)

		blockMVs := computeVLIX2BlockMVs(plan.ftype, planes.y, prevRef.y, nextRef.y, width, height, blockDim, searchRadius, motionThreshold, motion)
		var mvBits bitWriter
		for by := 0; by < bhBlocks; by++ {
			for bx := 0; bx < bwBlocks; bx++ {
				bi := by*bwBlocks + bx
				bxPix := bx * blockDim
				byPix := by * blockDim
				bwPix := blockDim
				bhPix := blockDim
				if bxPix+bwPix > width {
					bwPix = width - bxPix
				}
				if byPix+bhPix > height {
					bhPix = height - byPix
				}
				mv := blockMVs[bi]
				mvBits.WriteBits(uint64(mv.mode), 2)
				vecStart := mvBits.bitLen()
				switch mv.mode {
				case 1, 2:
					writeRiceSigned(&mvBits, mv.dx1, vlxMvRiceK)
					writeRiceSigned(&mvBits, mv.dy1, vlxMvRiceK)
				case 3:
					writeRiceSigned(&mvBits, mv.dx1, vlxMvRiceK)
					writeRiceSigned(&mvBits, mv.dy1, vlxMvRiceK)
					writeRiceSigned(&mvBits, mv.dx2, vlxMvRiceK)
					writeRiceSigned(&mvBits, mv.dy2, vlxMvRiceK)
				}
				if st := vlixStats; st != nil {
					ft := vlixStatP
					if plan.ftype == vlxFrameB {
						ft = vlixStatB
					}
					st.mvModeBits[ft].Add(2)
					st.mvVecBits[ft].Add(mvBits.bitLen() - vecStart)
					st.mvModes[ft][mv.mode&3].Add(1)
					if mv.mode != 0 && mv.dx1 == 0 && mv.dy1 == 0 && mv.dx2 == 0 && mv.dy2 == 0 {
						st.mvZero[ft].Add(1)
					}
				}

				switch mv.mode {
				case 1:
					fillPredBlock(predY, prevRef.y, width, height, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1)
					if alphaEnabled {
						fillPredBlock(predA, prevRef.a, width, height, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1)
					}
					fillPredBlockChroma(predCb, prevRef.cb, planes.cw, planes.ch, subX, subY, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1)
					fillPredBlockChroma(predCr, prevRef.cr, planes.cw, planes.ch, subX, subY, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1)
				case 2:
					fillPredBlock(predY, nextRef.y, width, height, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1)
					if alphaEnabled {
						fillPredBlock(predA, nextRef.a, width, height, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1)
					}
					fillPredBlockChroma(predCb, nextRef.cb, planes.cw, planes.ch, subX, subY, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1)
					fillPredBlockChroma(predCr, nextRef.cr, planes.cw, planes.ch, subX, subY, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1)
				case 3:
					fillPredBlockBi(predY, prevRef.y, nextRef.y, width, height, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1, mv.dx2, mv.dy2)
					if alphaEnabled {
						fillPredBlockBi(predA, prevRef.a, nextRef.a, width, height, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1, mv.dx2, mv.dy2)
					}
					fillPredBlockChromaBi(predCb, prevRef.cb, nextRef.cb, planes.cw, planes.ch, subX, subY, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1, mv.dx2, mv.dy2)
					fillPredBlockChromaBi(predCr, prevRef.cr, nextRef.cr, planes.cw, planes.ch, subX, subY, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1, mv.dx2, mv.dy2)
				}
			}
		}

		mvBytes := mvBits.Bytes()
		if vlixStats != nil {
			ft := vlixStatP
			if plan.ftype == vlxFrameB {
				ft = vlixStatB
			}
			vlixStats.mvStream[ft] = append(vlixStats.mvStream[ft], mvBytes...)
		}
		if err := writeUvarint(bw, uint64(len(mvBytes))); err != nil {
			return err
		}
		if len(mvBytes) > 0 {
			if _, err := bw.Write(mvBytes); err != nil {
				return err
			}
		}

		resY := diffPlane(planes.y, predY)
		resCb := diffPlane(planes.cb, predCb)
		resCr := diffPlane(planes.cr, predCr)
		var resA []float64
		if alphaEnabled {
			resA = diffPlane(planes.a, predA)
		}
		var coeffBits bitWriter
		mask := uint8(0x1 | 0x2 | 0x4)
		if alphaEnabled {
			mask |= 0x8
		}
		if dctPlaneMask {
			mask = 0
			if !planeAllZero(resY, 1e-3) {
				mask |= 0x1
			}
			if !planeAllZero(resCb, 1e-3) {
				mask |= 0x2
			}
			if !planeAllZero(resCr, 1e-3) {
				mask |= 0x4
			}
			if alphaEnabled && !planeAllZero(resA, 1e-3) {
				mask |= 0x8
			}
			coeffBits.WriteBits(uint64(mask), 8)
		}
		needDeltaRecon := plan.ftype == vlxFrameDelta && refUses[plan.idx] > 0
		tasks := []planeTask{
			{enabled: !dctPlaneMask || mask&0x1 != 0, plane: resY, pw: planes.w, ph: planes.h, qtable: qYRes, center: false, k: vlxDctResRiceK, wantRecon: needDeltaRecon, clampRecon: false},
			{enabled: !dctPlaneMask || mask&0x2 != 0, plane: resCb, pw: planes.cw, ph: planes.ch, qtable: qCRes, center: false, k: vlxDctResRiceK, wantRecon: needDeltaRecon, clampRecon: false},
			{enabled: !dctPlaneMask || mask&0x4 != 0, plane: resCr, pw: planes.cw, ph: planes.ch, qtable: qCRes, center: false, k: vlxDctResRiceK, wantRecon: needDeltaRecon, clampRecon: false},
			{enabled: alphaEnabled && (!dctPlaneMask || mask&0x8 != 0), plane: resA, pw: planes.w, ph: planes.h, qtable: qYRes, center: false, k: vlxDctResRiceK, wantRecon: needDeltaRecon, clampRecon: false},
		}
		parts, err := encodePlaneTasks(tasks)
		if err != nil {
			return err
		}
		ftStat := vlixStatP
		if plan.ftype == vlxFrameB {
			ftStat = vlixStatB
		}
		for i := range tasks {
			if tasks[i].enabled {
				coeffBits.WriteFrom(&parts[i].bw)
				if vlixStats != nil {
					vlixStats.planeBits[ftStat][i].Add(parts[i].bw.bitLen())
				}
			}
		}
		if vlixStats != nil {
			vlixStats.frames[ftStat].Add(1)
		}
		coeffBytes := coeffBits.Bytes()
		if vlixStats != nil {
			vlixStats.coeffStream[ftStat] = append(vlixStats.coeffStream[ftStat], coeffBytes...)
		}
		if err := writeUvarint(bw, uint64(len(coeffBytes))); err != nil {
			return err
		}
		if len(coeffBytes) > 0 {
			if _, err := bw.Write(coeffBytes); err != nil {
				return err
			}
		}

		if needDeltaRecon {
			reconYRes := filledPlane(planes.w*planes.h, 0)
			if tasks[0].enabled {
				reconYRes = parts[0].recon
			}
			reconCbRes := filledPlane(planes.cw*planes.ch, 0)
			if tasks[1].enabled {
				reconCbRes = parts[1].recon
			}
			reconCrRes := filledPlane(planes.cw*planes.ch, 0)
			if tasks[2].enabled {
				reconCrRes = parts[2].recon
			}
			reconARes := filledPlane(planes.w*planes.h, 0)
			if tasks[3].enabled {
				reconARes = parts[3].recon
			}
			reconA := filledPlane(planes.w*planes.h, 255)
			if alphaEnabled {
				reconA = addPlane(predA, reconARes)
			}
			recon := ycbcrPlanes{
				y:    addPlane(predY, reconYRes),
				cb:   addPlane(predCb, reconCbRes),
				cr:   addPlane(predCr, reconCrRes),
				a:    reconA,
				w:    planes.w,
				h:    planes.h,
				cw:   planes.cw,
				ch:   planes.ch,
				mode: planes.mode,
			}
			normalizeRefPlanesInPlace(&recon)
			refPlanes[plan.idx] = recon
		}
		switch plan.ftype {
		case vlxFrameDelta:
			consumeVLIX2Ref(refUses, plan.refPrev, refPlanes)
		case vlxFrameB:
			consumeVLIX2Ref(refUses, plan.refPrev, refPlanes)
			if plan.refNext != plan.refPrev {
				consumeVLIX2Ref(refUses, plan.refNext, refPlanes)
			}
		}
		encodedCount++
		printProgress(encodedCount, len(frames))
	}
	if len(audio) > 0 {
		if _, err := bw.Write(audio); err != nil {
			return err
		}
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := enc.Close(); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return err
	}
	if vlixStats != nil {
		vlixStats.audioBytes = int64(len(audio))
		printVLIX2Stats(vlixStats, outPath, width, height, level)
	}
	return nil
}

type simpleSym struct {
	kind byte
	px   RGBA
}

type vlix2FramePlan struct {
	idx     int
	ftype   byte
	refPrev int
	refNext int
}

type vlix2BlockMV struct {
	mode     uint8
	dx1, dy1 int
	dx2, dy2 int
}

func computeVLIX2BlockMVs(
	planType byte,
	curY []float64,
	prevY []float64,
	nextY []float64,
	width, height int,
	blockDim int,
	searchRadius int,
	motionThreshold int,
	motionEnabled bool,
) []vlix2BlockMV {
	bwBlocks := (width + blockDim - 1) / blockDim
	bhBlocks := (height + blockDim - 1) / blockDim
	total := bwBlocks * bhBlocks
	if total == 0 {
		return nil
	}
	if !motionEnabled {
		defaultMode := uint8(1)
		if planType == vlxFrameB {
			defaultMode = 3
		}
		mvs := make([]vlix2BlockMV, total)
		for bi := range mvs {
			mvs[bi].mode = defaultMode
		}
		return mvs
	}
	effectiveThreshold := motionThreshold
	if motionThreshold > 0 {
		effectiveThreshold = 255
	}
	curI := planeToMatchI16(curY)
	prevI := planeToMatchI16(prevY)
	nextI := planeToMatchI16(nextY)

	if mvs, ok := tryComputeMotionMVs(planType, curY, prevY, nextY, width, height, blockDim, searchRadius, effectiveThreshold, motionEnabled); ok {
		if motionThreshold > 0 {
			for bi := range mvs {
				mv := mvs[bi]
				if mv.dx1 == 0 && mv.dy1 == 0 && mv.dx2 == 0 && mv.dy2 == 0 {
					continue
				}
				bx := bi % bwBlocks
				by := bi / bwBlocks
				bxPix := bx * blockDim
				byPix := by * blockDim
				bwPix := blockDim
				bhPix := blockDim
				if bxPix+bwPix > width {
					bwPix = width - bxPix
				}
				if byPix+bhPix > height {
					bhPix = height - byPix
				}
				skipLimit := motionThreshold * bwPix * bhPix
				switch mv.mode {
				case 1:
					sadMV, okMV := blockSADI16(curI, prevI, width, height, bxPix, byPix, bxPix+mv.dx1, byPix+mv.dy1, bwPix, bhPix)
					sad0, ok0 := blockSADI16(curI, prevI, width, height, bxPix, byPix, bxPix, byPix, bwPix, bhPix)
					mvExtra := 2 * (mvRiceBitCost(mv.dx1, vlxMvRiceK) + mvRiceBitCost(mv.dy1, vlxMvRiceK) - 2*int(1+vlxMvRiceK))
					if ok0 && (!okMV || sad0 <= sadMV+mvExtra || sad0 <= skipLimit) {
						mvs[bi].dx1, mvs[bi].dy1 = 0, 0
					}
				case 2:
					sadMV, okMV := blockSADI16(curI, nextI, width, height, bxPix, byPix, bxPix+mv.dx1, byPix+mv.dy1, bwPix, bhPix)
					sad0, ok0 := blockSADI16(curI, nextI, width, height, bxPix, byPix, bxPix, byPix, bwPix, bhPix)
					mvExtra := 2 * (mvRiceBitCost(mv.dx1, vlxMvRiceK) + mvRiceBitCost(mv.dy1, vlxMvRiceK) - 2*int(1+vlxMvRiceK))
					if ok0 && (!okMV || sad0 <= sadMV+mvExtra || sad0 <= skipLimit) {
						mvs[bi].dx1, mvs[bi].dy1 = 0, 0
					}
				case 3:
					sadMV, okMV := blockSADBiI16(curI, prevI, nextI, width, height, bxPix, byPix, bwPix, bhPix, mv.dx1, mv.dy1, mv.dx2, mv.dy2)
					sad0, ok0 := blockSADBiI16(curI, prevI, nextI, width, height, bxPix, byPix, bwPix, bhPix, 0, 0, 0, 0)
					mvExtra := 2 * (mvRiceBitCost(mv.dx1, vlxMvRiceK) + mvRiceBitCost(mv.dy1, vlxMvRiceK) + mvRiceBitCost(mv.dx2, vlxMvRiceK) + mvRiceBitCost(mv.dy2, vlxMvRiceK) - 4*int(1+vlxMvRiceK))
					if ok0 && (!okMV || sad0 <= sadMV+mvExtra || sad0 <= skipLimit) {
						mvs[bi].dx1, mvs[bi].dy1, mvs[bi].dx2, mvs[bi].dy2 = 0, 0, 0, 0
					}
				}
			}
		}
		ensureVLIX2Predictors(planType, mvs)
		return mvs
	}
	mvs := make([]vlix2BlockMV, total)

	workers := runtime.GOMAXPROCS(0)
	if workers < 1 {
		workers = 1
	}
	if workers > total {
		workers = total
	}
	batch := (total + workers - 1) / workers
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		start := w * batch
		end := start + batch
		if end > total {
			end = total
		}
		if start >= end {
			continue
		}
		wg.Add(1)
		go func(a, b int) {
			defer wg.Done()
			for bi := a; bi < b; bi++ {
				bx := bi % bwBlocks
				by := bi / bwBlocks
				bxPix := bx * blockDim
				byPix := by * blockDim
				bwPix := blockDim
				bhPix := blockDim
				if bxPix+bwPix > width {
					bwPix = width - bxPix
				}
				if byPix+bhPix > height {
					bhPix = height - byPix
				}
				mv := vlix2BlockMV{}
				switch planType {
				case vlxFrameDelta:
					if motionThreshold > 0 {
						if sad0, ok0 := blockSADI16(curI, prevI, width, height, bxPix, byPix, bxPix, byPix, bwPix, bhPix); ok0 && sad0 <= motionThreshold*bwPix*bhPix {
							mv.mode = 1
							break
						}
					}
					dx, dy, sad, ok := findBestMotionVectorI16(curI, prevI, width, height, bxPix, byPix, bwPix, bhPix, searchRadius, effectiveThreshold)
					if ok && (motionThreshold > 0 || sad == 0) {
						mv.mode = 1
						mv.dx1, mv.dy1 = dx, dy
					}
				case vlxFrameB:
					if motionThreshold > 0 {
						if sadBi0, ok0 := blockSADBiI16(curI, prevI, nextI, width, height, bxPix, byPix, bwPix, bhPix, 0, 0, 0, 0); ok0 && sadBi0 <= motionThreshold*bwPix*bhPix {
							mv.mode = 3
							break
						}
					}
					dxP, dyP, sadP, okP := findBestMotionVectorI16(curI, prevI, width, height, bxPix, byPix, bwPix, bhPix, searchRadius, effectiveThreshold)
					dxN, dyN, sadN, okN := findBestMotionVectorI16(curI, nextI, width, height, bxPix, byPix, bwPix, bhPix, searchRadius, effectiveThreshold)
					bestScore := int(^uint(0) >> 1)
					if okP {
						costP := sadP + 2*(mvRiceBitCost(dxP, vlxMvRiceK)+mvRiceBitCost(dyP, vlxMvRiceK))
						mv.mode = 1
						bestScore = costP
						mv.dx1, mv.dy1 = dxP, dyP
					}
					if okN {
						costN := sadN + 2*(mvRiceBitCost(dxN, vlxMvRiceK)+mvRiceBitCost(dyN, vlxMvRiceK))
						if costN < bestScore {
							mv.mode = 2
							bestScore = costN
							mv.dx1, mv.dy1 = dxN, dyN
						}
					}
					if okP && okN {
						if sadBi, ok := blockSADBiI16(curI, prevI, nextI, width, height, bxPix, byPix, bwPix, bhPix, dxP, dyP, dxN, dyN); ok {
							limit := effectiveThreshold * bwPix * bhPix
							if motionThreshold == 0 {
								limit = 0
							}
							costBi := sadBi + 2*(mvRiceBitCost(dxP, vlxMvRiceK)+mvRiceBitCost(dyP, vlxMvRiceK)+mvRiceBitCost(dxN, vlxMvRiceK)+mvRiceBitCost(dyN, vlxMvRiceK))
							if sadBi <= limit && costBi < bestScore {
								mv.mode = 3
								bestScore = costBi
								mv.dx1, mv.dy1, mv.dx2, mv.dy2 = dxP, dyP, dxN, dyN
							}
						}
						if (dxP != 0 || dyP != 0 || dxN != 0 || dyN != 0) && motionThreshold > 0 {
							if sadBi0, ok := blockSADBiI16(curI, prevI, nextI, width, height, bxPix, byPix, bwPix, bhPix, 0, 0, 0, 0); ok {
								costBi0 := sadBi0 + 8*int(1+vlxMvRiceK)
								if costBi0 <= bestScore {
									mv.mode = 3
									bestScore = costBi0
									mv.dx1, mv.dy1, mv.dx2, mv.dy2 = 0, 0, 0, 0
								}
							}
						}
					}
				}
				mvs[bi] = mv
			}
		}(start, end)
	}
	wg.Wait()
	ensureVLIX2Predictors(planType, mvs)
	return mvs
}

func ensureVLIX2Predictors(planType byte, mvs []vlix2BlockMV) {
	defaultMode := uint8(1)
	if planType == vlxFrameB {
		defaultMode = 3
	}
	for i := range mvs {
		if mvs[i].mode == 0 {
			mvs[i].mode = defaultMode
		}
	}
}

func buildVLIX2Plan(total, keyInterval, bframes int) ([]vlix2FramePlan, []int) {
	if keyInterval <= 0 {
		keyInterval = 1
	}
	if bframes < 0 {
		bframes = 0
	}
	pInterval := bframes + 1
	plans := make([]vlix2FramePlan, total)
	var coding []int
	for gopStart := 0; gopStart < total; gopStart += keyInterval {
		gopEnd := gopStart + keyInterval
		if gopEnd > total {
			gopEnd = total
		}
		refs := []int{gopStart}
		if pInterval > 0 {
			for r := gopStart + pInterval; r < gopEnd; r += pInterval {
				refs = append(refs, r)
			}
		}
		if refs[len(refs)-1] != gopEnd-1 {
			refs = append(refs, gopEnd-1)
		}
		prevRef := refs[0]
		plans[prevRef] = vlix2FramePlan{idx: prevRef, ftype: vlxFrameKey, refPrev: -1, refNext: -1}
		coding = append(coding, prevRef)
		for i := 1; i < len(refs); i++ {
			ref := refs[i]
			plans[ref] = vlix2FramePlan{idx: ref, ftype: vlxFrameDelta, refPrev: prevRef, refNext: prevRef}
			coding = append(coding, ref)
			for b := prevRef + 1; b < ref; b++ {
				plans[b] = vlix2FramePlan{idx: b, ftype: vlxFrameB, refPrev: prevRef, refNext: ref}
				coding = append(coding, b)
			}
			prevRef = ref
		}
	}
	return plans, coding
}

func buildVLIX2RefUseCounts(plans []vlix2FramePlan, coding []int) map[int]int {
	uses := make(map[int]int)
	for _, idx := range coding {
		if idx < 0 || idx >= len(plans) {
			continue
		}
		p := plans[idx]
		switch p.ftype {
		case vlxFrameDelta:
			if p.refPrev >= 0 {
				uses[p.refPrev]++
			}
		case vlxFrameB:
			if p.refPrev >= 0 {
				uses[p.refPrev]++
			}
			if p.refNext >= 0 {
				uses[p.refNext]++
			}
		}
	}
	return uses
}

func consumeVLIX2Ref(refUses map[int]int, refIdx int, refs map[int]ycbcrPlanes) {
	if refIdx < 0 || refUses == nil {
		return
	}
	n, ok := refUses[refIdx]
	if !ok {
		return
	}
	n--
	if n <= 0 {
		delete(refUses, refIdx)
		delete(refs, refIdx)
		return
	}
	refUses[refIdx] = n
}

const (
	sKindLit  = 1
	sKindBG   = 2
	sKindS    = 3
	sKindPure = 4
	sKindT    = 5
)

func readSimpleSymFromOp(op byte, br *bufio.Reader, macros []RGBA) (simpleSym, error) {
	switch {
	case op >= opPure0 && op <= opPure0+7:
		return simpleSym{kind: sKindPure, px: blxPureList[int(op-opPure0)]}, nil
	case op == opBG:
		return simpleSym{kind: sKindBG}, nil
	case op == opS:
		return simpleSym{kind: sKindS}, nil
	case op == opRGBA:
		b := make([]byte, 4)
		if _, err := io.ReadFull(br, b); err != nil {
			return simpleSym{}, err
		}
		return simpleSym{kind: sKindLit, px: RGBA{b[0], b[1], b[2], b[3]}}, nil
	case op == opMacro:
		idx, err := binary.ReadUvarint(br)
		if err != nil {
			return simpleSym{}, err
		}
		if idx >= uint64(len(macros)) {
			return simpleSym{}, fmt.Errorf("macro index %d out of range", idx)
		}
		return simpleSym{kind: sKindLit, px: macros[idx]}, nil
	default:
		return simpleSym{}, fmt.Errorf("unknown opcode 0x%X", op)
	}
}

func readSimpleSym(br *bufio.Reader, macros []RGBA) (simpleSym, error) {
	op, err := br.ReadByte()
	if err != nil {
		return simpleSym{}, err
	}
	return readSimpleSymFromOp(op, br, macros)
}

func emitSimpleSym(sym simpleSym, bg *RGBA, prev **RGBA, out *[]RGBA) error {
	switch sym.kind {
	case sKindPure, sKindLit:
		*out = append(*out, sym.px)
		tmp := sym.px
		*prev = &tmp
		return nil
	case sKindBG:
		if bg == nil {
			return errors.New("BG token but no BG in header")
		}
		*out = append(*out, *bg)
		tmp := *bg
		*prev = &tmp
		return nil
	case sKindS:
		if *prev == nil {
			return errors.New("s before previous")
		}
		*out = append(*out, **prev)
		tmp := **prev
		*prev = &tmp
		return nil
	default:
		return errors.New("bad simple kind")
	}
}

func clixCheckRepeat(cnt uint64, remaining int) error {
	if remaining < 0 {
		remaining = 0
	}
	if cnt > uint64(remaining) {
		return fmt.Errorf("repeat count %d exceeds remaining %d pixels", cnt, remaining)
	}
	return nil
}

func clixCheckSeq(stepCount, reps uint64, remaining int) error {
	if remaining < 0 {
		remaining = 0
	}
	r := uint64(remaining)
	if stepCount > r || reps > r || stepCount*reps > r {
		return fmt.Errorf("sequence %d steps x %d reps exceeds remaining %d pixels", stepCount, reps, remaining)
	}
	return nil
}

func vlxCheckByteLen(n, maxBytes uint64) error {
	if n > maxBytes {
		return fmt.Errorf("declared frame data length %d exceeds maximum %d", n, maxBytes)
	}
	return nil
}

func decodeBLIX(path, outputPNG string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	raw, err := decodeCLIXContainer(data)
	if err != nil {
		return err
	}
	if archivecodec.IsBinaryImage(raw) {
		img, _, err := archivecodec.DecodeBinaryImage(raw)
		if err != nil {
			return err
		}
		f, err := os.Create(outputPNG)
		if err != nil {
			return err
		}
		defer f.Close()
		return png.Encode(f, img)
	}
	br := bufio.NewReader(bytes.NewReader(raw))
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	h1, err := readLine()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(h1, "BLIX") {
		return fmt.Errorf("not a BLIX stream: %q", h1)
	}
	wline, err := readLine()
	if err != nil {
		return err
	}
	hline, err := readLine()
	if err != nil {
		return err
	}
	var bg *RGBA
	var macros []RGBA
	for {
		line, e := readLine()
		if e != nil {
			return e
		}
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "BG=") {
			hex := strings.TrimPrefix(line, "BG=")
			p, e2 := parseHexTokenCompact(hex)
			if e2 != nil {
				return e2
			}
			bg = &p
		}
		if strings.HasPrefix(line, "MACROS=") {
			body := strings.TrimSpace(strings.TrimPrefix(line, "MACROS="))
			if body == "" {
				continue
			}
			parts := strings.Split(body, ",")
			macros = make([]RGBA, 0, len(parts))
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p == "" {
					continue
				}
				px, e2 := parseHexTokenCompact(p)
				if e2 != nil {
					return fmt.Errorf("invalid BLIX macro %q: %w", p, e2)
				}
				macros = append(macros, px)
			}
		}
	}
	var width, height int
	if strings.HasPrefix(wline, "WIDTH=") {
		width, _ = strconv.Atoi(strings.SplitN(wline, "=", 2)[1])
	}
	if strings.HasPrefix(hline, "HEIGHT=") {
		height, _ = strconv.Atoi(strings.SplitN(hline, "=", 2)[1])
	}
	if width <= 0 || height <= 0 {
		return errors.New("invalid BLIX header (WIDTH/HEIGHT)")
	}
	pixels := make([]RGBA, 0, width*height)
	var prev *RGBA
	for len(pixels) < width*height {
		op, e := br.ReadByte()
		if e != nil {
			return e
		}
		switch op {
		case opRepeat:
			sub, e2 := readSimpleSym(br, macros)
			if e2 != nil {
				return e2
			}
			cnt, e3 := binary.ReadUvarint(br)
			if e3 != nil {
				return e3
			}
			if err := clixCheckRepeat(cnt, width*height-len(pixels)); err != nil {
				return err
			}
			for i := uint64(0); i < cnt; i++ {
				if e := emitSimpleSym(sub, bg, &prev, &pixels); e != nil {
					return e
				}
			}
		case opSeq:
			L, e2 := binary.ReadUvarint(br)
			if e2 != nil {
				return e2
			}
			N, e3 := binary.ReadUvarint(br)
			if e3 != nil {
				return e3
			}
			if err := clixCheckSeq(L, N, width*height-len(pixels)); err != nil {
				return err
			}
			steps := make([]simpleSym, L)
			for i := uint64(0); i < L; i++ {
				sym, e4 := readSimpleSym(br, macros)
				if e4 != nil {
					return e4
				}
				steps[i] = sym
			}
			for r := uint64(0); r < N; r++ {
				for i := 0; i < len(steps); i++ {
					if e := emitSimpleSym(steps[i], bg, &prev, &pixels); e != nil {
						return e
					}
				}
			}
		default:
			sym, e2 := readSimpleSymFromOp(op, br, macros)
			if e2 != nil {
				return e2
			}
			if e := emitSimpleSym(sym, bg, &prev, &pixels); e != nil {
				return e
			}
		}
	}
	if len(pixels) != width*height {
		return fmt.Errorf("decoded %d pixels, expected %d", len(pixels), width*height)
	}
	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	i := 0
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			out.SetNRGBA(x, y, pixels[i].toColor())
			i++
		}
	}
	f2, err := os.Create(outputPNG)
	if err != nil {
		return err
	}
	defer f2.Close()
	return png.Encode(f2, out)
}

const (
	trixDefaultBlockDim = 8
	trixMethodBLX       = 0
	trixMethodDCT       = 1
)

type trixStats struct {
	blocks, dct, lossless int
	intra                 [4]int
	deblock               bool
	bytes                 int
}

func encodeTRIX(imagePath, trixPath string, st encodeSettings, ffmpegPath string, dctQuality, nearLossless int) (trixStats, error) {
	var stats trixStats
	src, err := decodeImageFile(imagePath, ffmpegPath)
	if err != nil {
		return stats, err
	}
	img, err := applyImageModeSettings(imageToNRGBA(src), st)
	if err != nil {
		return stats, err
	}
	opt := archivecodec.TRIXOptions{
		QP:           archivecodec.TRIXQPForQuality(dctQuality),
		ChromaOffset: 6,
		Lossless:     st.mode == "lossless",
		NearLossless: nearLossless,
	}
	data, s, err := archivecodec.EncodeTRIX(img, opt)
	if err != nil {
		return stats, err
	}
	stats = trixStats{blocks: s.Blocks, dct: s.DCT, lossless: s.Lossless, intra: s.Intra, deblock: s.Deblock, bytes: len(data)}
	if nearLossless > 0 {
		if s.NearLossless > 0 {
			fmt.Printf("[*] TRIX near-lossless: every RGB value within %d of the source\n", s.NearLossless)
		} else {
			fmt.Println("[*] TRIX near-lossless: the exact lossless encode was smaller, so it was kept")
		}
	}
	return stats, os.WriteFile(trixPath, data, 0o644)
}

func trixDecodeBLXBlock(payload []byte, count int) ([]RGBA, error) {
	br := bufio.NewReader(bytes.NewReader(payload))
	macroCount, err := binary.ReadUvarint(br)
	if err != nil {
		return nil, err
	}
	if macroCount > blxMacroMaxEntries {
		return nil, fmt.Errorf("TRIX BLX macro count %d exceeds max %d", macroCount, blxMacroMaxEntries)
	}
	macros := make([]RGBA, int(macroCount))
	for i := range macros {
		var b [4]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return nil, err
		}
		macros[i] = RGBA{b[0], b[1], b[2], b[3]}
	}
	pixels := make([]RGBA, 0, count)
	var prev *RGBA
	for len(pixels) < count {
		op, err := br.ReadByte()
		if err != nil {
			return nil, err
		}
		switch op {
		case opRepeat:
			sub, err := readSimpleSym(br, macros)
			if err != nil {
				return nil, err
			}
			cnt, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, err
			}
			if err := clixCheckRepeat(cnt, count-len(pixels)); err != nil {
				return nil, err
			}
			for i := uint64(0); i < cnt; i++ {
				if err := emitSimpleSym(sub, nil, &prev, &pixels); err != nil {
					return nil, err
				}
			}
		case opSeq:
			l, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, err
			}
			n, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, err
			}
			if err := clixCheckSeq(l, n, count-len(pixels)); err != nil {
				return nil, err
			}
			steps := make([]simpleSym, l)
			for i := uint64(0); i < l; i++ {
				sym, err := readSimpleSym(br, macros)
				if err != nil {
					return nil, err
				}
				steps[i] = sym
			}
			for r := uint64(0); r < n; r++ {
				for i := range steps {
					if err := emitSimpleSym(steps[i], nil, &prev, &pixels); err != nil {
						return nil, err
					}
				}
			}
		default:
			sym, err := readSimpleSymFromOp(op, br, macros)
			if err != nil {
				return nil, err
			}
			if err := emitSimpleSym(sym, nil, &prev, &pixels); err != nil {
				return nil, err
			}
		}
	}
	if len(pixels) > count {
		return nil, fmt.Errorf("TRIX BLX block overrun: got %d pixels, expected %d", len(pixels), count)
	}
	return pixels, nil
}

func trixDecodeSingle8x8Plane(r *bitReader, qtable *[64]int, k uint8, out *[64]uint8) error {
	bit, err := r.ReadBit()
	if err != nil {
		return err
	}
	if bit == 1 {
		for i := range out {
			out[i] = 128
		}
		return nil
	}
	var coeff [64]float64
	dc, err := readRiceSigned(r, k)
	if err != nil {
		return err
	}
	coeff[0] = float64(dc) * float64(qtable[0])
	pos := 1
	for pos < 64 {
		remaining := 64 - pos
		runU, err := readRiceUnsigned(r, k)
		if err != nil {
			return err
		}
		run := int(runU)
		if run > remaining {
			return fmt.Errorf("zero-run overflow: %d > %d", run, remaining)
		}
		pos += run
		if run == remaining {
			break
		}
		sign, err := r.ReadBit()
		if err != nil {
			return err
		}
		magU, err := readRiceUnsigned(r, k)
		if err != nil {
			return err
		}
		v := int(magU)
		if sign == 1 {
			v = -v
		}
		idx := zigZagOrder[pos]
		coeff[idx] = float64(v) * float64(qtable[idx])
		pos++
	}
	block := idct8x8(coeff)
	for i := 0; i < 64; i++ {
		out[i] = clampToByte(block[i] + 128.0)
	}
	return nil
}

func trixDecodeDCTBlock(payload []byte, w, h int, qY, qC [64]int) ([]RGBA, error) {
	if len(payload) == 0 {
		return nil, errors.New("empty TRIX DCT block")
	}
	mask := payload[0]
	if mask&0x7 != 0x7 {
		return nil, fmt.Errorf("TRIX DCT block missing YCbCr planes: mask=0x%X", mask)
	}
	r := newBitReader(payload[1:])
	if w == 8 && h == 8 {
		var yBytes, cbBytes, crBytes, aBytes [64]uint8
		if err := trixDecodeSingle8x8Plane(r, &qY, vlxDctRiceK, &yBytes); err != nil {
			return nil, err
		}
		if err := trixDecodeSingle8x8Plane(r, &qC, vlxDctRiceK, &cbBytes); err != nil {
			return nil, err
		}
		if err := trixDecodeSingle8x8Plane(r, &qC, vlxDctRiceK, &crBytes); err != nil {
			return nil, err
		}
		hasAlpha := mask&0x8 != 0
		if hasAlpha {
			if err := trixDecodeSingle8x8Plane(r, &qY, vlxDctRiceK, &aBytes); err != nil {
				return nil, err
			}
		}
		pixels := make([]RGBA, 64)
		if hasAlpha {
			for i := 0; i < 64; i++ {
				rr, gg, bb := vlxYCbCrToRGB(yBytes[i], cbBytes[i], crBytes[i])
				pixels[i] = RGBA{rr, gg, bb, aBytes[i]}
			}
		} else {
			for i := 0; i < 64; i++ {
				rr, gg, bb := vlxYCbCrToRGB(yBytes[i], cbBytes[i], crBytes[i])
				pixels[i] = RGBA{rr, gg, bb, 255}
			}
		}
		return pixels, nil
	}
	yPlane, err := decodePlaneDCTRiceEx(r, w, h, qY, true, true, vlxDctRiceK, true, true, true, true)
	if err != nil {
		return nil, err
	}
	cbPlane, err := decodePlaneDCTRiceEx(r, w, h, qC, true, true, vlxDctRiceK, true, true, true, true)
	if err != nil {
		return nil, err
	}
	crPlane, err := decodePlaneDCTRiceEx(r, w, h, qC, true, true, vlxDctRiceK, true, true, true, true)
	if err != nil {
		return nil, err
	}
	aPlane := filledPlane(w*h, 255)
	if mask&0x8 != 0 {
		aPlane, err = decodePlaneDCTRiceEx(r, w, h, qY, true, true, vlxDctRiceK, true, true, true, true)
		if err != nil {
			return nil, err
		}
	}
	pixels := make([]RGBA, w*h)
	for i := range pixels {
		yy := clampToByte(yPlane[i])
		cb := clampToByte(cbPlane[i])
		cr := clampToByte(crPlane[i])
		rr, gg, bb := vlxYCbCrToRGB(yy, cb, cr)
		pixels[i] = RGBA{rr, gg, bb, clampToByte(aPlane[i])}
	}
	return pixels, nil
}

func decodeTRIXToImage(path string) (*image.NRGBA, []byte, int, error) {
	if raw, err := os.ReadFile(path); err != nil {
		return nil, nil, 0, err
	} else if archivecodec.IsTRIX1(raw) {
		img, methods, err := archivecodec.DecodeTRIXBlocks(raw)
		if err != nil {
			return nil, nil, 0, err
		}
		return img, methods, archivecodec.TRIXBlockSize, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, 0, err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return nil, nil, 0, err
	}
	defer zr.Close()
	br := bufio.NewReader(zr)
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	hdr, err := readLine()
	if err != nil {
		return nil, nil, 0, err
	}
	if !strings.HasPrefix(hdr, "TRIX") {
		return nil, nil, 0, fmt.Errorf("not a TRIX stream: %q", hdr)
	}
	planar := false
	if f := strings.Fields(hdr); len(f) >= 2 && f[1] != "0.1" {
		planar = true
	}
	width, height := 0, 0
	blockDim := trixDefaultBlockDim
	dctQuality := 75
	for {
		line, err := readLine()
		if err != nil {
			return nil, nil, 0, err
		}
		if line == "" {
			break
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		switch key {
		case "WIDTH":
			width, _ = strconv.Atoi(val)
		case "HEIGHT":
			height, _ = strconv.Atoi(val)
		case "BLOCK":
			if v, err := strconv.Atoi(val); err == nil && v > 0 {
				blockDim = v
			}
		case "DCT_QUALITY":
			if v, err := strconv.Atoi(val); err == nil {
				dctQuality = clampInt(v, 1, 100)
			}
		}
	}
	if width <= 0 || height <= 0 {
		return nil, nil, 0, errors.New("invalid TRIX header (WIDTH/HEIGHT)")
	}
	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	blocksX := (width + blockDim - 1) / blockDim
	blocksY := (height + blockDim - 1) / blockDim
	numBlocks := blocksX * blocksY
	maxBlockBytes := uint64(blockDim)*uint64(blockDim)*8 + 4096
	methods := make([]byte, 0, numBlocks)
	qY := scaleQuantTable(jpegLumaQuant, dctQuality)
	qC := scaleQuantTable(jpegChromaQuant, dctQuality)
	var planeMethods []byte
	var planeLens []uint64
	if planar {
		planeMethods = make([]byte, numBlocks)
		if _, err := io.ReadFull(br, planeMethods); err != nil {
			return nil, nil, 0, err
		}
		planeLens = make([]uint64, numBlocks)
		for i := range planeLens {
			n, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, nil, 0, err
			}
			if n > maxBlockBytes {
				return nil, nil, 0, fmt.Errorf("TRIX payload length %d exceeds max %d", n, maxBlockBytes)
			}
			planeLens[i] = n
		}
	}
	if planar {
		planePayloads := make([][]byte, numBlocks)
		for i := 0; i < numBlocks; i++ {
			payload := make([]byte, planeLens[i])
			if _, err := io.ReadFull(br, payload); err != nil {
				return nil, nil, 0, err
			}
			planePayloads[i] = payload
		}
		workers := runtime.GOMAXPROCS(0)
		if workers < 1 {
			workers = 1
		}
		if workers > numBlocks {
			workers = numBlocks
		}
		var nextIdx uint32
		var wg sync.WaitGroup
		var mu sync.Mutex
		var firstErr error
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					idx := int(atomic.AddUint32(&nextIdx, 1) - 1)
					if idx >= numBlocks {
						return
					}
					bx := (idx % blocksX) * blockDim
					by := (idx / blocksX) * blockDim
					bwBlock := blockDim
					if bx+bwBlock > width {
						bwBlock = width - bx
					}
					bh := blockDim
					if by+bh > height {
						bh = height - by
					}
					method := planeMethods[idx]
					payload := planePayloads[idx]
					var pixels []RGBA
					var err error
					switch method {
					case trixMethodBLX:
						pixels, err = trixDecodeBLXBlock(payload, bwBlock*bh)
					case trixMethodDCT:
						pixels, err = trixDecodeDCTBlock(payload, bwBlock, bh, qY, qC)
					default:
						err = fmt.Errorf("unknown TRIX block method 0x%X", method)
					}
					if err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					pIdx := 0
					for y := 0; y < bh; y++ {
						rowOff := out.PixOffset(bx, by+y)
						for x := 0; x < bwBlock; x++ {
							px := pixels[pIdx]
							off := rowOff + x*4
							out.Pix[off+0] = px.R
							out.Pix[off+1] = px.G
							out.Pix[off+2] = px.B
							out.Pix[off+3] = px.A
							pIdx++
						}
					}
				}
			}()
		}
		wg.Wait()
		if firstErr != nil {
			return nil, nil, 0, firstErr
		}
		return out, planeMethods, blockDim, nil
	}
	blockIdx := 0
	for by := 0; by < height; by += blockDim {
		bh := blockDim
		if by+bh > height {
			bh = height - by
		}
		for bx := 0; bx < width; bx += blockDim {
			bwBlock := blockDim
			if bx+bwBlock > width {
				bwBlock = width - bx
			}
			m, err := br.ReadByte()
			if err != nil {
				return nil, nil, 0, err
			}
			n, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, nil, 0, err
			}
			if n > maxBlockBytes {
				return nil, nil, 0, fmt.Errorf("TRIX payload length %d exceeds max %d", n, maxBlockBytes)
			}
			method, payloadLen := m, n
			blockIdx++
			payload := make([]byte, payloadLen)
			if _, err := io.ReadFull(br, payload); err != nil {
				return nil, nil, 0, err
			}
			var pixels []RGBA
			switch method {
			case trixMethodBLX:
				pixels, err = trixDecodeBLXBlock(payload, bwBlock*bh)
			case trixMethodDCT:
				pixels, err = trixDecodeDCTBlock(payload, bwBlock, bh, qY, qC)
			default:
				err = fmt.Errorf("unknown TRIX block method 0x%X", method)
			}
			if err != nil {
				return nil, nil, 0, err
			}
			methods = append(methods, method)
			i := 0
			for y := 0; y < bh; y++ {
				for x := 0; x < bwBlock; x++ {
					px := pixels[i]
					off := out.PixOffset(bx+x, by+y)
					out.Pix[off+0] = px.R
					out.Pix[off+1] = px.G
					out.Pix[off+2] = px.B
					out.Pix[off+3] = px.A
					i++
				}
			}
		}
	}
	return out, methods, blockDim, nil
}

func decodeTRIX(path, outputPNG string) error {
	img, _, _, err := decodeTRIXToImage(path)
	if err != nil {
		return err
	}
	f, err := os.Create(outputPNG)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, img)
}

func readVlxSimpleSymFromOp(op byte, br *bufio.Reader) (simpleSym, error) {
	switch {
	case op >= opPure0 && op <= opPure0+7:
		return simpleSym{kind: sKindPure, px: blxPureList[int(op-opPure0)]}, nil
	case op == opBG:
		return simpleSym{kind: sKindBG}, nil
	case op == opS:
		return simpleSym{kind: sKindS}, nil
	case op == opT:
		return simpleSym{kind: sKindT}, nil
	case op == opRGBA:
		b := make([]byte, 4)
		if _, err := io.ReadFull(br, b); err != nil {
			return simpleSym{}, err
		}
		return simpleSym{kind: sKindLit, px: RGBA{b[0], b[1], b[2], b[3]}}, nil
	default:
		return simpleSym{}, fmt.Errorf("unknown opcode 0x%X", op)
	}
}

func readVlxSimpleSym(br *bufio.Reader) (simpleSym, error) {
	op, err := br.ReadByte()
	if err != nil {
		return simpleSym{}, err
	}
	return readVlxSimpleSymFromOp(op, br)
}

func emitVlxSym(sym simpleSym, bg *RGBA, prev **RGBA, prevFrame []RGBA, out *[]RGBA, allowTemporal bool) error {
	switch sym.kind {
	case sKindPure, sKindLit:
		*out = append(*out, sym.px)
		tmp := sym.px
		*prev = &tmp
		return nil
	case sKindBG:
		if bg == nil {
			return errors.New("BG token but no BG in header")
		}
		*out = append(*out, *bg)
		tmp := *bg
		*prev = &tmp
		return nil
	case sKindS:
		if *prev == nil {
			return errors.New("s before previous")
		}
		*out = append(*out, **prev)
		tmp := **prev
		*prev = &tmp
		return nil
	case sKindT:
		if !allowTemporal {
			return errors.New("T token in keyframe")
		}
		if prevFrame == nil {
			return errors.New("T token but no previous frame")
		}
		idx := len(*out)
		if idx >= len(prevFrame) {
			return errors.New("T token out of range")
		}
		px := prevFrame[idx]
		*out = append(*out, px)
		tmp := px
		*prev = &tmp
		return nil
	default:
		return errors.New("bad simple kind")
	}
}

func emitVlxSymBlock(sym simpleSym, bg *RGBA, prev **RGBA, out *[]RGBA) error {
	switch sym.kind {
	case sKindPure, sKindLit:
		*out = append(*out, sym.px)
		tmp := sym.px
		*prev = &tmp
		return nil
	case sKindBG:
		if bg == nil {
			return errors.New("BG token but no BG in header")
		}
		*out = append(*out, *bg)
		tmp := *bg
		*prev = &tmp
		return nil
	case sKindS:
		if *prev == nil {
			return errors.New("s before previous")
		}
		*out = append(*out, **prev)
		tmp := **prev
		*prev = &tmp
		return nil
	case sKindT:
		return errors.New("T token in block stream")
	default:
		return errors.New("bad simple kind")
	}
}

func decodeVLIX(path, outDir string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	br := bufio.NewReader(zr)
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	h1, err := readLine()
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(h1, "VLIX") {
		return nil, fmt.Errorf("not a VLIX stream: %q", h1)
	}
	var width, height int
	var fps float64
	var framesExpected int
	var keyInterval int
	var bframes int
	var audioBytes int
	var motion bool
	blockDim := vlxDefaultBlockDim
	codec := ""
	chromaMode := "444"
	dctQuality := 75
	dctResQuality := 70
	dctRiceK := vlxDctRiceK
	dctResRiceK := vlxDctResRiceK
	mvRiceK := vlxMvRiceK
	dctPred := false
	dctZeroRun := false
	dctBlockSkip := false
	dctAcMag := false
	dctPlaneMask := false
	alphaEnabled := true
	kv := map[string]string{}
	for {
		line, e := readLine()
		if e != nil {
			return nil, e
		}
		if line == "" {
			break
		}
		if !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		kv[key] = val
		switch key {
		case "CODEC":
			codec = strings.ToUpper(val)
		case "DCT_RICE_K":
			if v, err := strconv.Atoi(val); err == nil {
				dctRiceK = v
			}
		case "DCT_DC_PRED":
			dctPred = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_ZERO_RUN":
			dctZeroRun = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_BLOCK_SKIP":
			dctBlockSkip = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_AC_MAG":
			dctAcMag = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_PLANE_MASK":
			dctPlaneMask = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "ALPHA":
			alphaEnabled = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "DCT_RES_RICE_K":
			if v, err := strconv.Atoi(val); err == nil {
				dctResRiceK = v
			}
		case "MV_RICE_K":
			if v, err := strconv.Atoi(val); err == nil {
				mvRiceK = v
			}
		case "CHROMA":
			chromaMode = strings.ToLower(val)
		case "DCT_QUALITY":
			if v, err := strconv.Atoi(val); err == nil {
				dctQuality = v
			}
		case "DCT_RES_QUALITY":
			if v, err := strconv.Atoi(val); err == nil {
				dctResQuality = v
			}
		case "WIDTH":
			width, _ = strconv.Atoi(val)
		case "HEIGHT":
			height, _ = strconv.Atoi(val)
		case "FPS":
			fps, _ = strconv.ParseFloat(val, 64)
		case "FRAMES":
			framesExpected, _ = strconv.Atoi(val)
		case "KEY_INTERVAL":
			if v, err := strconv.Atoi(val); err == nil && v > 0 {
				keyInterval = v
			}
		case "BFRAMES":
			if v, err := strconv.Atoi(val); err == nil && v >= 0 {
				bframes = v
			}
		case "AUDIO_BYTES":
			audioBytes, _ = strconv.Atoi(val)
		case "MOTION":
			motion = val == "1" || strings.EqualFold(val, "true") || strings.EqualFold(val, "yes")
		case "BLOCK_DIM":
			if v, err := strconv.Atoi(val); err == nil && v > 0 {
				blockDim = v
			}
		}
	}
	if width <= 0 || height <= 0 {
		return nil, errors.New("invalid VLIX header (WIDTH/HEIGHT)")
	}
	if codec == "" {
		codec = vlixCodecV1
	}
	if codec == vlixCodecV3 {
		h, err := parseVLIX3Header(kv)
		if err != nil {
			return nil, err
		}
		return decodeVLIX3(br, outDir, h)
	}
	if codec == vlixCodecV2 {
		if v, err := resolveChromaMode(chromaMode); err == nil {
			chromaMode = v
		} else {
			return nil, fmt.Errorf("invalid VLIX chroma mode: %s", chromaMode)
		}
		if dctQuality < 1 {
			dctQuality = 1
		} else if dctQuality > 100 {
			dctQuality = 100
		}
		if dctResQuality < 1 {
			dctResQuality = 1
		} else if dctResQuality > 100 {
			dctResQuality = 100
		}
		return decodeVLIX2(br, outDir, width, height, framesExpected, keyInterval, bframes, audioBytes, chromaMode, dctQuality, dctResQuality, blockDim, alphaEnabled, dctPred, dctZeroRun, dctBlockSkip, dctAcMag, dctPlaneMask, dctRiceK, dctResRiceK, mvRiceK)
	}
	if codec != vlixCodecV1 {
		return nil, fmt.Errorf("unsupported VLIX codec: %s", codec)
	}
	if fps <= 0 {
		fps = 30
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	var prevFrame []RGBA
	framesDecoded := 0
	for {
		if framesExpected > 0 && framesDecoded >= framesExpected {
			break
		}
		frameType, e := br.ReadByte()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		flags, e := br.ReadByte()
		if e != nil {
			return nil, e
		}
		var bg *RGBA
		if flags&vlxFlagBG != 0 {
			b := make([]byte, 4)
			if _, err := io.ReadFull(br, b); err != nil {
				return nil, err
			}
			tmp := RGBA{b[0], b[1], b[2], b[3]}
			bg = &tmp
		}
		allowTemporal := frameType == vlxFrameDelta
		if allowTemporal && prevFrame == nil {
			return nil, errors.New("delta frame with no previous frame")
		}
		var pixels []RGBA
		if motion {
			pixels = make([]RGBA, width*height)
			blockW := blockDim
			blockH := blockDim
			for by := 0; by < height; by += blockH {
				hh := blockH
				if by+hh > height {
					hh = height - by
				}
				for bx := 0; bx < width; bx += blockW {
					ww := blockW
					if bx+ww > width {
						ww = width - bx
					}
					op, e2 := br.ReadByte()
					if e2 != nil {
						return nil, e2
					}
					switch op {
					case opMotion:
						if !allowTemporal {
							return nil, errors.New("motion block in keyframe")
						}
						if prevFrame == nil {
							return nil, errors.New("motion block without previous frame")
						}
						bdx, err := br.ReadByte()
						if err != nil {
							return nil, err
						}
						bdy, err := br.ReadByte()
						if err != nil {
							return nil, err
						}
						dx := int(int8(bdx))
						dy := int(int8(bdy))
						for y := 0; y < hh; y++ {
							for x := 0; x < ww; x++ {
								sx := bx + x + dx
								sy := by + y + dy
								if sx < 0 || sy < 0 || sx >= width || sy >= height {
									return nil, errors.New("motion vector out of bounds")
								}
								pixels[(by+y)*width+(bx+x)] = prevFrame[sy*width+sx]
							}
						}
					case opBlock:
						blockPixels := make([]RGBA, 0, ww*hh)
						var prev *RGBA
						for len(blockPixels) < ww*hh {
							op2, e3 := br.ReadByte()
							if e3 != nil {
								return nil, e3
							}
							switch op2 {
							case opRepeat:
								sub, e4 := readVlxSimpleSym(br)
								if e4 != nil {
									return nil, e4
								}
								cnt, e5 := binary.ReadUvarint(br)
								if e5 != nil {
									return nil, e5
								}
								if err := clixCheckRepeat(cnt, ww*hh-len(blockPixels)); err != nil {
									return nil, err
								}
								for i := uint64(0); i < cnt; i++ {
									if e := emitVlxSymBlock(sub, bg, &prev, &blockPixels); e != nil {
										return nil, e
									}
								}
							case opSeq:
								L, e4 := binary.ReadUvarint(br)
								if e4 != nil {
									return nil, e4
								}
								N, e5 := binary.ReadUvarint(br)
								if e5 != nil {
									return nil, e5
								}
								if err := clixCheckSeq(L, N, ww*hh-len(blockPixels)); err != nil {
									return nil, err
								}
								steps := make([]simpleSym, L)
								for i := uint64(0); i < L; i++ {
									sym, e6 := readVlxSimpleSym(br)
									if e6 != nil {
										return nil, e6
									}
									steps[i] = sym
								}
								for r := uint64(0); r < N; r++ {
									for i := 0; i < len(steps); i++ {
										if e := emitVlxSymBlock(steps[i], bg, &prev, &blockPixels); e != nil {
											return nil, e
										}
									}
								}
							default:
								sym, e4 := readVlxSimpleSymFromOp(op2, br)
								if e4 != nil {
									return nil, e4
								}
								if e := emitVlxSymBlock(sym, bg, &prev, &blockPixels); e != nil {
									return nil, e
								}
							}
						}
						if len(blockPixels) != ww*hh {
							return nil, fmt.Errorf("block pixel mismatch: got %d expected %d", len(blockPixels), ww*hh)
						}
						i := 0
						for y := 0; y < hh; y++ {
							for x := 0; x < ww; x++ {
								pixels[(by+y)*width+(bx+x)] = blockPixels[i]
								i++
							}
						}
					default:
						return nil, fmt.Errorf("unknown block opcode 0x%X", op)
					}
				}
			}
		} else {
			pixels = make([]RGBA, 0, width*height)
			var prev *RGBA
			for len(pixels) < width*height {
				op, e2 := br.ReadByte()
				if e2 != nil {
					return nil, e2
				}
				switch op {
				case opRepeat:
					sub, e3 := readVlxSimpleSym(br)
					if e3 != nil {
						return nil, e3
					}
					cnt, e4 := binary.ReadUvarint(br)
					if e4 != nil {
						return nil, e4
					}
					if err := clixCheckRepeat(cnt, width*height-len(pixels)); err != nil {
						return nil, err
					}
					for i := uint64(0); i < cnt; i++ {
						if e := emitVlxSym(sub, bg, &prev, prevFrame, &pixels, allowTemporal); e != nil {
							return nil, e
						}
					}
				case opSeq:
					L, e3 := binary.ReadUvarint(br)
					if e3 != nil {
						return nil, e3
					}
					N, e4 := binary.ReadUvarint(br)
					if e4 != nil {
						return nil, e4
					}
					if err := clixCheckSeq(L, N, width*height-len(pixels)); err != nil {
						return nil, err
					}
					steps := make([]simpleSym, L)
					for i := uint64(0); i < L; i++ {
						sym, e5 := readVlxSimpleSym(br)
						if e5 != nil {
							return nil, e5
						}
						steps[i] = sym
					}
					for r := uint64(0); r < N; r++ {
						for i := 0; i < len(steps); i++ {
							if e := emitVlxSym(steps[i], bg, &prev, prevFrame, &pixels, allowTemporal); e != nil {
								return nil, e
							}
						}
					}
				default:
					sym, e3 := readVlxSimpleSymFromOp(op, br)
					if e3 != nil {
						return nil, e3
					}
					if e := emitVlxSym(sym, bg, &prev, prevFrame, &pixels, allowTemporal); e != nil {
						return nil, e
					}
				}
			}
			if len(pixels) != width*height {
				return nil, fmt.Errorf("decoded %d pixels, expected %d", len(pixels), width*height)
			}
		}
		out := image.NewNRGBA(image.Rect(0, 0, width, height))
		i := 0
		for y := 0; y < height; y++ {
			for x := 0; x < width; x++ {
				out.SetNRGBA(x, y, pixels[i].toColor())
				i++
			}
		}
		outPath := filepath.Join(outDir, fmt.Sprintf("frame_%06d.png", framesDecoded))
		f2, err := os.Create(outPath)
		if err != nil {
			return nil, err
		}
		if err := png.Encode(f2, out); err != nil {
			f2.Close()
			return nil, err
		}
		if err := f2.Close(); err != nil {
			return nil, err
		}
		prevFrame = pixels
		framesDecoded++
	}
	if framesExpected > 0 && framesDecoded != framesExpected {
		return nil, fmt.Errorf("decoded %d frames, expected %d", framesDecoded, framesExpected)
	}
	if audioBytes > 0 {
		buf := make([]byte, audioBytes)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	return nil, nil
}

func decodeVLIX2(br *bufio.Reader, outDir string, width, height, framesExpected, keyInterval, bframes, audioBytes int, chromaMode string, dctQuality, dctResQuality int, blockDim int, alphaEnabled, dctPred, dctZeroRun, dctBlockSkip, dctAcMag, dctPlaneMask bool, dctRiceK, dctResRiceK, mvRiceK int) ([]byte, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	if blockDim <= 0 {
		blockDim = vlxDefaultBlockDim
	}
	qY := scaleQuantTable(jpegLumaQuant, dctQuality)
	qC := scaleQuantTable(jpegChromaQuant, dctQuality)
	qYRes := scaleQuantTable(jpegLumaQuant, dctResQuality)
	qCRes := scaleQuantTable(jpegChromaQuant, dctResQuality)
	maxFrameBytes := uint64(64)*uint64(width)*uint64(height) + (1 << 16)
	decodePlane := func(r *bitReader, pw, ph int, qtable [64]int, center bool, clamp bool, k uint8) ([]float64, error) {
		return decodePlaneDCTRiceEx(r, pw, ph, qtable, center, clamp, k, dctPred, dctZeroRun, dctBlockSkip, dctAcMag)
	}

	subX, subY := 1, 1
	switch chromaMode {
	case "422":
		subX = 2
	case "420":
		subX = 2
		subY = 2
	}

	refPlanes := make(map[int]ycbcrPlanes)
	var refUses map[int]int
	if framesExpected > 0 && keyInterval > 0 {
		plans, coding := buildVLIX2Plan(framesExpected, keyInterval, bframes)
		refUses = buildVLIX2RefUseCounts(plans, coding)
	}
	framesDecoded := 0
	for {
		if framesExpected > 0 && framesDecoded >= framesExpected {
			break
		}
		frameType, e := br.ReadByte()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		if frameType != vlxFrameKey && frameType != vlxFrameDelta && frameType != vlxFrameB {
			return nil, fmt.Errorf("unknown frame type 0x%X", frameType)
		}
		idxU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		displayIdx := int(idxU)

		if frameType == vlxFrameKey {
			coeffLen, err := binary.ReadUvarint(br)
			if err != nil {
				return nil, err
			}
			if err := vlxCheckByteLen(coeffLen, maxFrameBytes); err != nil {
				return nil, err
			}
			coeffBytes := make([]byte, coeffLen)
			if _, err := io.ReadFull(br, coeffBytes); err != nil {
				return nil, err
			}
			coeffReader := newBitReader(coeffBytes)
			mask := uint8(0x1 | 0x2 | 0x4 | 0x8)
			if dctPlaneMask {
				m, err := coeffReader.ReadBits(8)
				if err != nil {
					return nil, err
				}
				mask = uint8(m)
			}
			if mask&0x1 == 0 || mask&0x2 == 0 || mask&0x4 == 0 {
				return nil, fmt.Errorf("missing required planes in keyframe mask: 0x%X", mask)
			}
			yPlane, err := decodePlane(coeffReader, width, height, qY, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, err
			}
			cw, ch := width, height
			switch chromaMode {
			case "422":
				cw = (width + 1) / 2
			case "420":
				cw = (width + 1) / 2
				ch = (height + 1) / 2
			}
			cbPlane, err := decodePlane(coeffReader, cw, ch, qC, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, err
			}
			crPlane, err := decodePlane(coeffReader, cw, ch, qC, true, true, uint8(dctRiceK))
			if err != nil {
				return nil, err
			}
			var aPlane []float64
			if alphaEnabled && (mask&0x8 != 0) {
				ap, err := decodePlane(coeffReader, width, height, qY, true, true, uint8(dctRiceK))
				if err != nil {
					return nil, err
				}
				aPlane = ap
			} else {
				aPlane = filledPlane(width*height, 255)
			}
			planes := ycbcrPlanes{
				y:    yPlane,
				cb:   cbPlane,
				cr:   crPlane,
				a:    aPlane,
				w:    width,
				h:    height,
				cw:   cw,
				ch:   ch,
				mode: chromaMode,
			}
			normalizeRefPlanesInPlace(&planes)
			img := planesToNRGBA(planes)
			outPath := filepath.Join(outDir, fmt.Sprintf("frame_%06d.png", displayIdx))
			f2, err := os.Create(outPath)
			if err != nil {
				return nil, err
			}
			if err := png.Encode(f2, img); err != nil {
				f2.Close()
				return nil, err
			}
			if err := f2.Close(); err != nil {
				return nil, err
			}
			refPlanes[displayIdx] = planes
			framesDecoded++
			continue
		}

		refPrevU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		refNextU, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		refPrevIdx := int(refPrevU)
		refNextIdx := int(refNextU)
		prevRef, ok := refPlanes[refPrevIdx]
		if !ok {
			return nil, fmt.Errorf("missing reference frame %d", refPrevIdx)
		}
		nextRef := prevRef
		if frameType == vlxFrameB {
			nr, ok := refPlanes[refNextIdx]
			if !ok {
				return nil, fmt.Errorf("missing reference frame %d", refNextIdx)
			}
			nextRef = nr
		}

		mvLen, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		if err := vlxCheckByteLen(mvLen, maxFrameBytes); err != nil {
			return nil, err
		}
		mvBytes := make([]byte, mvLen)
		if mvLen > 0 {
			if _, err := io.ReadFull(br, mvBytes); err != nil {
				return nil, err
			}
		}
		coeffLen, err := binary.ReadUvarint(br)
		if err != nil {
			return nil, err
		}
		if err := vlxCheckByteLen(coeffLen, maxFrameBytes); err != nil {
			return nil, err
		}
		coeffBytes := make([]byte, coeffLen)
		if coeffLen > 0 {
			if _, err := io.ReadFull(br, coeffBytes); err != nil {
				return nil, err
			}
		}

		predY := make([]float64, width*height)
		var predA []float64
		if alphaEnabled {
			predA = make([]float64, width*height)
		} else {
			predA = filledPlane(width*height, 255)
		}
		predCb := make([]float64, prevRef.cw*prevRef.ch)
		predCr := make([]float64, prevRef.cw*prevRef.ch)
		mvReader := newBitReader(mvBytes)
		bwBlocks := (width + blockDim - 1) / blockDim
		bhBlocks := (height + blockDim - 1) / blockDim
		for by := 0; by < bhBlocks; by++ {
			for bx := 0; bx < bwBlocks; bx++ {
				bxPix := bx * blockDim
				byPix := by * blockDim
				bwPix := blockDim
				bhPix := blockDim
				if bxPix+bwPix > width {
					bwPix = width - bxPix
				}
				if byPix+bhPix > height {
					bhPix = height - byPix
				}
				modeBits, err := mvReader.ReadBits(2)
				if err != nil {
					return nil, err
				}
				mode := uint8(modeBits)
				dx1, dy1, dx2, dy2 := 0, 0, 0, 0
				switch mode {
				case 1, 2:
					dx1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
					dy1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
				case 3:
					dx1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
					dy1, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
					dx2, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
					dy2, err = readRiceSigned(mvReader, uint8(mvRiceK))
					if err != nil {
						return nil, err
					}
				}
				switch mode {
				case 1:
					fillPredBlock(predY, prevRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					if alphaEnabled {
						fillPredBlock(predA, prevRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					}
					fillPredBlockChroma(predCb, prevRef.cb, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					fillPredBlockChroma(predCr, prevRef.cr, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
				case 2:
					fillPredBlock(predY, nextRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					if alphaEnabled {
						fillPredBlock(predA, nextRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					}
					fillPredBlockChroma(predCb, nextRef.cb, nextRef.cw, nextRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
					fillPredBlockChroma(predCr, nextRef.cr, nextRef.cw, nextRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1)
				case 3:
					fillPredBlockBi(predY, prevRef.y, nextRef.y, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					if alphaEnabled {
						fillPredBlockBi(predA, prevRef.a, nextRef.a, width, height, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					}
					fillPredBlockChromaBi(predCb, prevRef.cb, nextRef.cb, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
					fillPredBlockChromaBi(predCr, prevRef.cr, nextRef.cr, prevRef.cw, prevRef.ch, subX, subY, bxPix, byPix, bwPix, bhPix, dx1, dy1, dx2, dy2)
				}
			}
		}

		coeffReader := newBitReader(coeffBytes)
		mask := uint8(0x1 | 0x2 | 0x4 | 0x8)
		if dctPlaneMask {
			m, err := coeffReader.ReadBits(8)
			if err != nil {
				return nil, err
			}
			mask = uint8(m)
		}
		var yRes, cbRes, crRes, aRes []float64
		if !dctPlaneMask || mask&0x1 != 0 {
			yRes, err = decodePlane(coeffReader, width, height, qYRes, false, false, uint8(dctResRiceK))
			if err != nil {
				return nil, err
			}
		} else {
			yRes = filledPlane(width*height, 0)
		}
		if !dctPlaneMask || mask&0x2 != 0 {
			cbRes, err = decodePlane(coeffReader, prevRef.cw, prevRef.ch, qCRes, false, false, uint8(dctResRiceK))
			if err != nil {
				return nil, err
			}
		} else {
			cbRes = filledPlane(prevRef.cw*prevRef.ch, 0)
		}
		if !dctPlaneMask || mask&0x4 != 0 {
			crRes, err = decodePlane(coeffReader, prevRef.cw, prevRef.ch, qCRes, false, false, uint8(dctResRiceK))
			if err != nil {
				return nil, err
			}
		} else {
			crRes = filledPlane(prevRef.cw*prevRef.ch, 0)
		}
		if alphaEnabled {
			if !dctPlaneMask || mask&0x8 != 0 {
				aRes, err = decodePlane(coeffReader, width, height, qYRes, false, false, uint8(dctResRiceK))
				if err != nil {
					return nil, err
				}
			} else {
				aRes = filledPlane(width*height, 0)
			}
		} else {
			aRes = filledPlane(width*height, 0)
		}
		planes := ycbcrPlanes{
			y:    addPlane(predY, yRes),
			cb:   addPlane(predCb, cbRes),
			cr:   addPlane(predCr, crRes),
			a:    addPlane(predA, aRes),
			w:    width,
			h:    height,
			cw:   prevRef.cw,
			ch:   prevRef.ch,
			mode: chromaMode,
		}
		normalizeRefPlanesInPlace(&planes)
		img := planesToNRGBA(planes)
		outPath := filepath.Join(outDir, fmt.Sprintf("frame_%06d.png", displayIdx))
		f2, err := os.Create(outPath)
		if err != nil {
			return nil, err
		}
		if err := png.Encode(f2, img); err != nil {
			f2.Close()
			return nil, err
		}
		if err := f2.Close(); err != nil {
			return nil, err
		}
		if frameType == vlxFrameDelta {
			refPlanes[displayIdx] = planes
		}
		switch frameType {
		case vlxFrameDelta:
			consumeVLIX2Ref(refUses, refPrevIdx, refPlanes)
		case vlxFrameB:
			consumeVLIX2Ref(refUses, refPrevIdx, refPlanes)
			if refNextIdx != refPrevIdx {
				consumeVLIX2Ref(refUses, refNextIdx, refPlanes)
			}
		}
		framesDecoded++
	}
	if framesExpected > 0 && framesDecoded != framesExpected {
		return nil, fmt.Errorf("decoded %d frames, expected %d", framesDecoded, framesExpected)
	}
	if audioBytes > 0 {
		buf := make([]byte, audioBytes)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	return nil, nil
}

func decodeCLIX(clixPath, outputPNG string) error {
	data, err := os.ReadFile(clixPath)
	if err != nil {
		return err
	}
	raw, err := decodeCLIXContainer(data)
	if err != nil {
		return err
	}
	rawText := string(raw)
	rawLines := strings.Split(strings.ReplaceAll(rawText, "\r\n", "\n"), "\n")
	for i := range rawLines {
		rawLines[i] = strings.TrimRight(rawLines[i], "\n")
	}
	var width, height int
	var bg *RGBA
	noTransparency := false
	var palette []RGBA
	var dataLines []string
	macros := make(map[string]RGBA)

	for _, ln := range rawLines {
		line := strings.TrimSpace(ln)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "CLIX") {
			continue
		}
		if strings.HasPrefix(line, "RES=") {
			val := strings.TrimPrefix(line, "RES=")
			parts := strings.SplitN(val, "x", 2)
			if len(parts) == 2 {
				width, _ = strconv.Atoi(parts[0])
				height, _ = strconv.Atoi(parts[1])
			}
			continue
		}
		if strings.HasPrefix(line, "WIDTH=") {
			width, _ = strconv.Atoi(strings.SplitN(line, "=", 2)[1])
			continue
		}
		if strings.HasPrefix(line, "HEIGHT=") {
			height, _ = strconv.Atoi(strings.SplitN(line, "=", 2)[1])
			continue
		}
		if strings.HasPrefix(line, "BG=") {
			bgTok := strings.TrimSpace(strings.SplitN(line, "=", 2)[1])
			var p RGBA
			var err error
			if noTransparency {
				if short, matched, shortErr := parseCLIXShortToken(bgTok); matched {
					p, err = short, shortErr
				} else if pure, ok := NT_PURE_LOOKUP[bgTok]; ok {
					p = pure
				} else {
					p, err = parseHexTokenCompactRGB(strings.TrimPrefix(bgTok, "#"))
				}
			} else {
				p, err = tokenToRGBA(bgTok, nil, nil)
			}
			if err != nil {
				return err
			}
			tmp := p
			bg = &tmp
			continue
		}
		if strings.HasPrefix(line, "PAL=") {
			for _, encoded := range strings.Split(strings.TrimPrefix(line, "PAL="), ",") {
				px, err := parseHexTokenCompact(strings.TrimSpace(encoded))
				if err != nil || len(palette) >= 16 {
					return fmt.Errorf("invalid CLIX palette entry %q", encoded)
				}
				palette = append(palette, px)
			}
			continue
		}
		if line == "NT" {
			noTransparency = true
			continue
		}
		if strings.Contains(line, "M_S") && strings.Contains(line, "M_E") {
			start := strings.Index(line, "M_S")
			end := strings.LastIndex(line, "M_E")
			if start >= 0 && end > start+3 {
				body := line[start+3 : end]
				for len(body) >= 10 {
					name := body[:2]
					hex := body[2:10]
					if name[0] != 'M' || !isAllHex(hex) {
						break
					}
					px, e := parseHexTokenCompact(hex)
					if e != nil {
						return e
					}
					macros[name] = px
					body = body[10:]
				}
			}
			continue
		}
		if strings.Contains(line, "=") {
			key := strings.SplitN(line, "=", 2)[0]
			switch key {
			case "ORDER", "ENCODING", "MODE", "ROUND_STEP", "DELTA_SNAP_THRESHOLD", "PALETTE_SIZE", "PALETTE_DITHER", "BLOCK_SIZE", "BLOCK_VAR_THRESHOLD", "ZSTD_LEVEL", "HEX_ALPHA":
				continue
			}
		}
		dataLines = append(dataLines, line)
	}
	if width == 0 || height == 0 {
		return errors.New("missing RES or WIDTH/HEIGHT in CLIX header")
	}
	macroNames := make(map[string]struct{}, len(macros))
	for name := range macros {
		macroNames[name] = struct{}{}
	}
	var tokens []string
	for li, ln := range dataLines {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		ts, err := tokenizeLineWithMacros(ln, macroNames, noTransparency)
		if err != nil {
			snippet := ln
			if len(snippet) > 120 {
				snippet = snippet[:120] + "..."
			}
			return fmt.Errorf("tokenization error on data line %d: %v\nline: %s", li+1, err, snippet)
		}
		tokens = append(tokens, ts...)
	}
	expanded, err := expandTokens(tokens, noTransparency)
	if err != nil {
		return err
	}
	total := width * height
	pixels := make([]RGBA, total)
	filled := make([]bool, total)
	var prev *RGBA
	var recent []RGBA
	cursor := 0
	resolvePixel := func(base string) (RGBA, error) {
		if base == "S" {
			if prev == nil {
				return RGBA{}, errors.New("encountered 'S' before any previous pixel")
			}
			return *prev, nil
		}
		if len(base) == 2 && base[0] == 'c' {
			idx, ok := hexNibble(base[1])
			if !ok || int(idx) >= len(recent) {
				return RGBA{}, fmt.Errorf("invalid recent-color reference %q", base)
			}
			px := recent[idx]
			recent = clixCacheTouch(recent, px)
			return px, nil
		}
		if len(base) == 2 && base[0] == 'k' {
			idx, ok := hexNibble(base[1])
			if !ok || int(idx) >= len(palette) {
				return RGBA{}, fmt.Errorf("invalid palette reference %q", base)
			}
			px := palette[idx]
			recent = clixCacheTouch(recent, px)
			return px, nil
		}
		if clixIsDeltaToken(base) {
			var predictor RGBA
			switch base[0] {
			case 'd', 'l':
				if prev == nil {
					return RGBA{}, errors.New("left delta token before previous pixel")
				}
				predictor = *prev
			case 'u', 't':
				if cursor < width {
					return RGBA{}, errors.New("above delta token in first row")
				}
				predictor = pixels[cursor-width]
			case 'p', 'w', 'm', 'n':
				if cursor < width || cursor%width == 0 {
					return RGBA{}, errors.New("two-dimensional delta token without neighbors")
				}
				left, above := pixels[cursor-1], pixels[cursor-width]
				if base[0] == 'p' || base[0] == 'w' {
					predictor = clixPredictPaeth(left, above, pixels[cursor-width-1])
				} else {
					predictor = clixPredictAverage(left, above)
				}
			}
			delta, err := clixDecodeDeltaComponents(base)
			if err != nil {
				return RGBA{}, err
			}
			values := [3]int{int(predictor.R) + delta[0], int(predictor.G) + delta[1], int(predictor.B) + delta[2]}
			px := RGBA{uint8(values[0]), uint8(values[1]), uint8(values[2]), predictor.A}
			recent = clixCacheTouch(recent, px)
			return px, nil
		}
		if pxm, ok := macros[base]; ok {
			recent = clixCacheTouch(recent, pxm)
			return pxm, nil
		}
		if noTransparency && base != "BG" {
			if short, matched, err := parseCLIXShortToken(base); matched {
				if err == nil {
					recent = clixCacheTouch(recent, short)
				}
				return short, err
			}
			if px, ok := NT_PURE_LOOKUP[base]; ok {
				recent = clixCacheTouch(recent, px)
				return px, nil
			}
			px, err := parseHexTokenCompactRGB(strings.TrimPrefix(base, "#"))
			if err == nil {
				recent = clixCacheTouch(recent, px)
			}
			return px, err
		}
		px, err := tokenToRGBA(base, bg, prev)
		if err != nil {
			return RGBA{}, err
		}
		if base != "BG" {
			recent = clixCacheTouch(recent, px)
		}
		return px, nil
	}
	type clixShapeSpec struct {
		kind byte
		x    int
		y    int
		w    int
		h    int
		o    int
		x2   int
		y2   int
		lx1  int
		ly1  int
		fill string
	}
	parseShape := func(tok string) (clixShapeSpec, bool, error) {
		if !strings.HasPrefix(tok, "@") {
			return clixShapeSpec{}, false, nil
		}
		body := tok[1:]
		eq := strings.IndexByte(body, '=')
		if eq <= 0 || eq+1 >= len(body) {
			return clixShapeSpec{}, true, fmt.Errorf("expected @x,y,w,h=TOKEN or @C,x,y,w,h=TOKEN or @T,x,y,w,h,o=TOKEN")
		}
		spec := clixShapeSpec{kind: 'R', fill: body[eq+1:]}
		shapeHead := body[:eq]
		if strings.HasPrefix(shapeHead, "C,") {
			spec.kind = 'C'
			shapeHead = shapeHead[2:]
		} else if strings.HasPrefix(shapeHead, "T,") {
			spec.kind = 'T'
			shapeHead = shapeHead[2:]
		} else if strings.HasPrefix(shapeHead, "R,") {
			spec.kind = 'Q'
			shapeHead = shapeHead[2:]
		} else if strings.HasPrefix(shapeHead, "L,") {
			spec.kind = 'L'
			shapeHead = shapeHead[2:]
		}
		parts := strings.Split(shapeHead, ",")
		wantParts := 4
		if spec.kind == 'T' || spec.kind == 'Q' || spec.kind == 'L' {
			wantParts = 5
		}
		if len(parts) != wantParts {
			switch spec.kind {
			case 'R':
				return clixShapeSpec{}, true, fmt.Errorf("rectangle must have 4 comma-separated numbers")
			case 'C':
				return clixShapeSpec{}, true, fmt.Errorf("circle/ellipse must have 4 comma-separated numbers")
			default:
				return clixShapeSpec{}, true, fmt.Errorf("triangle must have 5 comma-separated numbers (x,y,w,h,orient)")
			}
		}
		nums := make([]int, len(parts))
		for i, p := range parts {
			v, e := strconv.Atoi(strings.TrimSpace(p))
			if e != nil {
				return clixShapeSpec{}, true, fmt.Errorf("invalid shape number %q", p)
			}
			nums[i] = v
		}
		spec.x, spec.y, spec.w, spec.h = nums[0], nums[1], nums[2], nums[3]
		if spec.kind == 'L' {
			spec.lx1, spec.ly1, spec.x2, spec.y2, spec.o = nums[0], nums[1], nums[2], nums[3], nums[4]
			r := (spec.o + 1) / 2
			spec.x, spec.y = clampInt(minInt(spec.lx1, spec.x2)-r, 0, width-1), clampInt(minInt(spec.ly1, spec.y2)-r, 0, height-1)
			xmax, ymax := clampInt(maxInt(spec.lx1, spec.x2)+r, 0, width-1), clampInt(maxInt(spec.ly1, spec.y2)+r, 0, height-1)
			spec.w, spec.h = xmax-spec.x+1, ymax-spec.y+1
		}
		if spec.w <= 0 || spec.h <= 0 {
			return clixShapeSpec{}, true, fmt.Errorf("shape width/height must be > 0")
		}
		if spec.kind == 'T' {
			spec.o = nums[4]
			if spec.o < 0 || spec.o > 7 {
				return clixShapeSpec{}, true, fmt.Errorf("triangle orientation must be 0..7")
			}
		}
		if spec.kind == 'Q' {
			spec.o = nums[4]
			if spec.o < 0 || spec.o > minInt(spec.w, spec.h)/2 {
				return clixShapeSpec{}, true, fmt.Errorf("rounded rectangle radius is out of range")
			}
		}
		if spec.kind == 'L' && spec.o <= 0 {
			return clixShapeSpec{}, true, fmt.Errorf("line thickness must be > 0")
		}
		return spec, true, nil
	}
	for ti, base := range expanded {
		if strings.HasPrefix(base, "V") && strings.HasSuffix(base, ";") {
			count, err := strconv.Atoi(base[1 : len(base)-1])
			if err != nil || count <= 0 || cursor < width || cursor+count > total {
				return fmt.Errorf("invalid previous-row copy at token %d: %q", ti, base)
			}
			for n := 0; n < count; n++ {
				pixels[cursor] = pixels[cursor-width]
				filled[cursor] = true
				cursor++
			}
			tmp := pixels[cursor-1]
			prev = &tmp
			continue
		}
		spec, isShape, serr := parseShape(base)
		if serr != nil {
			return fmt.Errorf("bad shape token at index %d: %q (%v)", ti, base, serr)
		}
		if isShape {
			if spec.x < 0 || spec.y < 0 || spec.x+spec.w > width || spec.y+spec.h > height || (spec.kind == 'L' && (spec.x2 < 0 || spec.y2 < 0 || spec.x2 >= width || spec.y2 >= height)) {
				return fmt.Errorf("shape out of bounds at index %d: %q for image %dx%d", ti, base, width, height)
			}
			px, err := resolvePixel(spec.fill)
			if err != nil {
				return fmt.Errorf("bad shape fill token at index %d: %q (%v)", ti, spec.fill, err)
			}
			for y := 0; y < spec.h; y++ {
				rowOff := (spec.y + y) * width
				for x := 0; x < spec.w; x++ {
					write := false
					switch spec.kind {
					case 'R':
						write = true
					case 'C':
						write = clixEllipseContains(x, y, spec.w, spec.h)
					case 'T':
						write = clixTriangleContains(x, y, spec.w, spec.h, spec.o)
					case 'Q':
						write = clixRoundedRectContains(x, y, spec.w, spec.h, spec.o)
					case 'L':
						write = clixLineContains(spec.x+x, spec.y+y, spec.lx1, spec.ly1, spec.x2, spec.y2, spec.o)
					}
					if write {
						idx := rowOff + (spec.x + x)
						pixels[idx] = px
						filled[idx] = true
					}
				}
			}
			tmp := px
			prev = &tmp
			continue
		}
		if cursor >= total {
			return fmt.Errorf("decoded pixel count mismatch: got more than %d pixels", total)
		}
		px, err := resolvePixel(base)
		if err != nil {
			return fmt.Errorf("pixel token %d at cursor %d (%q): %w", ti, cursor, base, err)
		}
		pixels[cursor] = px
		filled[cursor] = true
		cursor++
		tmp := px
		prev = &tmp
	}
	for idx, ok := range filled {
		if !ok {
			x := idx % width
			y := idx / width
			return fmt.Errorf("decoded pixel map incomplete: missing pixel at (%d,%d)", x, y)
		}
	}
	out := image.NewNRGBA(image.Rect(0, 0, width, height))
	i := 0
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			out.SetNRGBA(x, y, pixels[i].toColor())
			i++
		}
	}
	f, err := os.Create(outputPNG)
	if err != nil {
		return err
	}
	defer f.Close()
	return png.Encode(f, out)
}

func decodeCLIXContainer(data []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(data)
	if bytes.HasPrefix(trimmed, []byte("CLIX")) || bytes.HasPrefix(trimmed, []byte("BLIX")) {
		return data, nil
	}
	if archivecodec.IsZPAQ(data) {
		return archivecodec.ZPAQDecompress(data)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return nil, err
	}
	defer dec.Close()
	raw, err := dec.DecodeAll(data, nil)
	if err != nil {
		return nil, fmt.Errorf("unsupported or corrupt CLIX container: %w", err)
	}
	return raw, nil
}

func parseBoolLoose(s string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "t", "true", "yes", "y", "on":
		return true, nil
	case "0", "f", "false", "no", "n", "off":
		return false, nil
	}
	return false, fmt.Errorf("invalid bool: %q", s)
}

func isImageFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	_, _, err = image.DecodeConfig(f)
	return err == nil
}

func isVideoExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".mp4", ".mov", ".mkv", ".webm", ".avi", ".m4v":
		return true
	default:
		return false
	}
}

func isAudioExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".mp3", ".wav", ".flac", ".ogg", ".opus", ".m4a", ".aac":
		return true
	default:
		return false
	}
}

type ffprobeStream struct {
	CodecType    string `json:"codec_type"`
	NbFrames     string `json:"nb_frames"`
	AvgFrameRate string `json:"avg_frame_rate"`
}

type ffprobeFormat struct {
	Duration string `json:"duration"`
}

type ffprobeOutput struct {
	Streams []ffprobeStream `json:"streams"`
	Format  ffprobeFormat   `json:"format"`
}

type mediaProbe struct {
	hasVideo    bool
	hasAudio    bool
	videoFrames int
	avgRate     float64
	duration    float64
}

func probeMedia(path, ffprobePath string) (mediaProbe, error) {
	cmd := exec.Command(
		ffprobePath,
		"-v", "error",
		"-show_entries", "stream=codec_type,nb_frames,avg_frame_rate",
		"-show_entries", "format=duration",
		"-of", "json",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return mediaProbe{}, fmt.Errorf("ffprobe failed: %w", err)
	}
	var parsed ffprobeOutput
	if err := json.Unmarshal(out, &parsed); err != nil {
		return mediaProbe{}, fmt.Errorf("ffprobe parse error: %w", err)
	}
	probe := mediaProbe{}
	for _, stream := range parsed.Streams {
		switch stream.CodecType {
		case "video":
			probe.hasVideo = true
			if probe.videoFrames == 0 && stream.NbFrames != "" {
				if v, err := strconv.Atoi(stream.NbFrames); err == nil {
					probe.videoFrames = v
				}
			}
			if probe.avgRate == 0 && stream.AvgFrameRate != "" {
				if v, err := parseRate(stream.AvgFrameRate); err == nil {
					probe.avgRate = v
				}
			}
		case "audio":
			probe.hasAudio = true
		}
	}
	if parsed.Format.Duration != "" {
		if v, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil {
			probe.duration = v
		}
	}
	return probe, nil
}

func detectMediaJob(path string, isDir bool) (jobKind, bool) {
	if isDir {
		return jobVideoEncode, false
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch {
	case isVideoExt(ext):
		return jobVideoEncode, false
	case isAudioExt(ext):
		return jobAudioEncode, false
	case ext == ".alix" || ext == ".clxa" || ext == ".vla":
		return jobAudioConvert, false
	case ext == ".clix" || strings.HasSuffix(strings.ToLower(path), ".clix.raw") || ext == ".blix" || ext == ".trix":
		return jobImageDecode, false
	case ext == ".vlix":
		return jobVideoDecode, false
	}
	ffprobePath, err := findTool("ffprobe")
	if err != nil || ffprobePath == "" {
		return jobImageEncode, false
	}
	probe, err := probeMedia(path, ffprobePath)
	if err != nil {
		return jobImageEncode, false
	}
	if probe.hasVideo {
		if !probe.hasAudio && isImageFile(path) {
			return jobImageEncode, true
		}
		isStill := !probe.hasAudio && (probe.videoFrames == 1 || probe.duration == 0 || probe.avgRate == 0)
		if isStill {
			return jobImageEncode, true
		}
		return jobVideoEncode, false
	}
	if probe.hasAudio {
		return jobAudioEncode, false
	}
	if isImageFile(path) {
		return jobImageEncode, true
	}
	return jobImageEncode, false
}

const (
	alixBlockFrames = 1024
	alixOpSilence   = 0x00
	alixOpPCM       = 0x01
	alixOpD8        = 0x02
	alixOpD16       = 0x03
)

func findTool(name string) (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("%s not found in PATH", name)
	}
	dir := filepath.Dir(exe)
	candidates := []string{name}
	if !strings.HasSuffix(strings.ToLower(name), ".exe") {
		candidates = append(candidates, name+".exe")
	}
	for _, c := range candidates {
		p := filepath.Join(dir, c)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("%s not found alongside executable or in PATH", name)
}

func parseRate(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty rate")
	}
	if strings.Contains(s, "/") {
		parts := strings.SplitN(s, "/", 2)
		if len(parts) != 2 {
			return 0, fmt.Errorf("bad rate: %q", s)
		}
		num, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		if err != nil {
			return 0, err
		}
		den, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil {
			return 0, err
		}
		if den == 0 {
			return 0, fmt.Errorf("zero rate denominator: %q", s)
		}
		return num / den, nil
	}
	return strconv.ParseFloat(s, 64)
}

func probeVideoKbps(path, ffprobePath string) (float64, error) {
	out, err := exec.Command(ffprobePath, "-v", "error",
		"-show_entries", "stream=codec_type,bit_rate", "-show_entries", "format=bit_rate,duration,size",
		"-of", "json", path).Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe failed: %w", err)
	}
	var parsed struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			BitRate   string `json:"bit_rate"`
		} `json:"streams"`
		Format struct {
			BitRate  string `json:"bit_rate"`
			Duration string `json:"duration"`
			Size     string `json:"size"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return 0, err
	}
	total, _ := strconv.ParseFloat(parsed.Format.BitRate, 64)
	if total <= 0 {
		size, _ := strconv.ParseFloat(parsed.Format.Size, 64)
		dur, _ := strconv.ParseFloat(parsed.Format.Duration, 64)
		if dur > 0 {
			total = size * 8 / dur
		}
	}
	other := 0.0
	for _, st := range parsed.Streams {
		v, _ := strconv.ParseFloat(st.BitRate, 64)
		if st.CodecType == "video" && v > 0 {
			return v / 1000, nil
		}
		if st.CodecType != "video" {
			if v <= 0 && st.CodecType == "audio" {
				v = 128000
			}
			other += v
		}
	}
	if total-other > 0 {
		return (total - other) / 1000, nil
	}
	return 0, errors.New("no video bitrate found")
}

func probeVideoFPS(path, ffprobePath string) (float64, error) {
	cmd := exec.Command(
		ffprobePath,
		"-v", "error",
		"-select_streams", "v:0",
		"-show_entries", "stream=avg_frame_rate,r_frame_rate",
		"-of", "default=nk=1:nw=1",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe failed: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || line == "0/0" || line == "0" {
			continue
		}
		if v, err := parseRate(line); err == nil && v > 0 {
			return v, nil
		}
	}
	return 0, errors.New("no valid fps found")
}

func probeAudioInfo(path, ffprobePath string) (int, int, error) {
	cmd := exec.Command(
		ffprobePath,
		"-v", "error",
		"-select_streams", "a:0",
		"-show_entries", "stream=sample_rate,channels",
		"-of", "default=nk=1:nw=1",
		path,
	)
	out, err := cmd.Output()
	if err != nil {
		return 0, 0, fmt.Errorf("ffprobe failed: %w", err)
	}
	var nums []int
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if v, err := strconv.Atoi(line); err == nil {
			nums = append(nums, v)
		}
	}
	if len(nums) == 0 {
		return 0, 0, errors.New("no audio stream info found")
	}
	sr := nums[0]
	ch := 2
	if len(nums) > 1 {
		ch = nums[1]
	}
	if sr <= 0 {
		return 0, 0, errors.New("invalid audio sample rate")
	}
	if ch <= 0 {
		ch = 2
	}
	return sr, ch, nil
}

func videoStreamIsOpaque(path string) bool {
	ffprobePath, err := findTool("ffprobe")
	if err == nil && ffprobePath != "" {
		cmd := exec.Command(
			ffprobePath,
			"-v", "error",
			"-select_streams", "v:0",
			"-show_entries", "stream=pix_fmt",
			"-of", "default=nk=1:nw=1",
			path,
		)
		if out, err := cmd.Output(); err == nil {
			pf := strings.ToLower(strings.TrimSpace(string(out)))
			if pf != "" {
				if strings.Contains(pf, "rgba") || strings.Contains(pf, "bgra") || strings.Contains(pf, "argb") || strings.Contains(pf, "abgr") || strings.Contains(pf, "yuva") || strings.Contains(pf, "gbra") || strings.Contains(pf, "ya") || strings.Contains(pf, "pal8") {
					return false
				}
				return true
			}
		}
	}
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".mp4" || ext == ".m4v"
}

func extractVideoFrames(path, outDir, ffmpegPath string) error {
	args := []string{
		"-v", "error",
		"-i", path,
		"-vsync", "0",
	}
	if videoStreamIsOpaque(path) {
		args = append(args, "-pix_fmt", "rgb24")
	}
	args = append(args, filepath.Join(outDir, "frame_%06d.png"))
	cmd := exec.Command(ffmpegPath, args...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg failed: %w", err)
	}
	return nil
}

func extractAudioPCM(path, ffmpegPath string, sampleRate, channels int) ([]byte, error) {
	if channels < 1 {
		channels = 2
	}
	cmd := exec.Command(
		ffmpegPath,
		"-v", "error",
		"-i", path,
		"-vn",
		"-acodec", "pcm_s16le",
		"-ar", strconv.Itoa(sampleRate),
		"-ac", strconv.Itoa(channels),
		"-f", "s16le",
		"-",
	)
	var out bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		return nil, fmt.Errorf("ffmpeg failed: %s", errMsg)
	}
	return out.Bytes(), nil
}

func probeAudioBits(path, ffprobePath string) int {
	out, err := exec.Command(ffprobePath, "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=sample_fmt,bits_per_raw_sample,bits_per_sample",
		"-of", "default=nw=1", path).Output()
	if err != nil {
		return 16
	}
	fields := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			fields[k] = v
		}
	}
	fmtName := fields["sample_fmt"]
	if !strings.HasPrefix(fmtName, "s32") && !strings.HasPrefix(fmtName, "s24") {
		return 16
	}
	for _, key := range []string{"bits_per_raw_sample", "bits_per_sample"} {
		if v, err := strconv.Atoi(fields[key]); err == nil && v > 16 && v <= 32 {
			return v
		}
	}
	return 32
}

func extractAudioSamples(path, ffmpegPath string, sampleRate, channels, bits int) ([]int32, error) {
	if bits == 16 {
		pcm, err := extractAudioPCM(path, ffmpegPath, sampleRate, channels)
		if err != nil {
			return nil, err
		}
		return pcm16ToSamples(pcm), nil
	}
	cmd := exec.Command(ffmpegPath, "-v", "error", "-i", path, "-vn",
		"-acodec", "pcm_s32le", "-ar", strconv.Itoa(sampleRate), "-ac", strconv.Itoa(channels),
		"-f", "s32le", "-")
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("ffmpeg failed: %s", msg)
	}
	raw := out.Bytes()
	samples := make([]int32, len(raw)/4)
	for i := range samples {
		samples[i] = int32(binary.LittleEndian.Uint32(raw[i*4:])) >> (32 - bits)
	}
	return samples, nil
}

func samplesToS32LE(samples []int32, bits int) []byte {
	out := make([]byte, len(samples)*4)
	for i, v := range samples {
		binary.LittleEndian.PutUint32(out[i*4:], uint32(v)<<(32-bits))
	}
	return out
}

func decodeImageWithFFmpeg(path, ffmpegPath string) (image.Image, error) {
	cmd := exec.Command(
		ffmpegPath,
		"-v", "error",
		"-i", path,
		"-vframes", "1",
		"-f", "image2pipe",
		"-vcodec", "png",
		"-",
	)
	var out bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		return nil, fmt.Errorf("ffmpeg failed: %s", errMsg)
	}
	img, _, err := image.Decode(bytes.NewReader(out.Bytes()))
	if err != nil {
		return nil, err
	}
	return img, nil
}

func decodeImageFile(path, ffmpegPath string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err == nil {
		return img, nil
	}
	if ffmpegPath == "" {
		return nil, err
	}
	img, ffErr := decodeImageWithFFmpeg(path, ffmpegPath)
	if ffErr == nil {
		return img, nil
	}
	return nil, fmt.Errorf("image decode failed: %v; ffmpeg decode failed: %v", err, ffErr)
}

func encodeALIXBlockRaw(pcm []byte, channels, blockFrames int) ([]byte, error) {
	if channels <= 0 {
		return nil, errors.New("invalid channels")
	}
	if blockFrames <= 0 {
		return nil, errors.New("invalid ALIX block size")
	}
	frameSize := 2 * channels
	if len(pcm)%frameSize != 0 {
		return nil, errors.New("pcm buffer not aligned to frame size")
	}
	frames := len(pcm) / frameSize
	prev := make([]int16, channels)
	var raw bytes.Buffer
	deltas := make([]int16, 0, blockFrames*channels)
	var buf2 [2]byte
	for base := 0; base < frames; base += blockFrames {
		n := blockFrames
		if base+n > frames {
			n = frames - base
		}
		start := base * frameSize
		end := (base + n) * frameSize
		allZero := true
		for i := start; i < end; i += 2 {
			if pcm[i] != 0 || pcm[i+1] != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			raw.WriteByte(alixOpSilence)
			for ch := range prev {
				prev[ch] = 0
			}
			continue
		}
		deltas = deltas[:0]
		d8OK := true
		for i := 0; i < n; i++ {
			for ch := 0; ch < channels; ch++ {
				off := (base+i)*channels + ch
				sample := int16(binary.LittleEndian.Uint16(pcm[off*2:]))
				delta := sample - prev[ch]
				prev[ch] = sample
				deltas = append(deltas, delta)
				if delta < -128 || delta > 127 {
					d8OK = false
				}
			}
		}
		if d8OK {
			raw.WriteByte(alixOpD8)
			for _, d := range deltas {
				raw.WriteByte(byte(int8(d)))
			}
		} else {
			raw.WriteByte(alixOpD16)
			for _, d := range deltas {
				binary.LittleEndian.PutUint16(buf2[:], uint16(d))
				if _, err := raw.Write(buf2[:]); err != nil {
					return nil, err
				}
			}
		}
	}
	return raw.Bytes(), nil
}

func encodeALIXVarintRaw(pcm []byte, channels int) ([]byte, error) {
	if channels <= 0 {
		return nil, errors.New("invalid channels")
	}
	frameSize := 2 * channels
	if len(pcm)%frameSize != 0 {
		return nil, errors.New("pcm buffer not aligned to frame size")
	}
	frames := len(pcm) / frameSize
	prev := make([]int16, channels)
	var raw bytes.Buffer
	var varintBuf [binary.MaxVarintLen32]byte
	for i := 0; i < frames; i++ {
		for ch := 0; ch < channels; ch++ {
			off := (i*channels + ch) * 2
			sample := int16(binary.LittleEndian.Uint16(pcm[off:]))
			delta := int32(sample) - int32(prev[ch])
			prev[ch] = sample
			zigzag := uint32((delta << 1) ^ (delta >> 31))
			n := binary.PutUvarint(varintBuf[:], uint64(zigzag))
			if _, err := raw.Write(varintBuf[:n]); err != nil {
				return nil, err
			}
		}
	}
	return raw.Bytes(), nil
}

const (
	alix2DefaultBlock = 4096
	alix2MaxOrder     = 3
	alix2MaxK         = 30
)

func alix2ZigZag(v int32) uint32 { return uint32((v << 1) ^ (v >> 31)) }

func alix2FixedResidual(x []int32, order int, dst []int32) {
	get := func(j int) int32 {
		if j < 0 {
			return 0
		}
		return x[j]
	}
	for i := range x {
		var pred int32
		switch order {
		case 1:
			pred = get(i - 1)
		case 2:
			pred = 2*get(i-1) - get(i-2)
		case 3:
			pred = 3*get(i-1) - 3*get(i-2) + get(i-3)
		}
		dst[i] = x[i] - pred
	}
}

func alix2RiceCost(res []int32, k uint8) int {
	cost := 0
	for _, v := range res {
		cost += int(alix2ZigZag(v)>>k) + 1 + int(k)
	}
	return cost
}

func alix2BestK(res []int32) (uint8, int) {
	if len(res) == 0 {
		return 0, 0
	}
	var sumU, sumSteady uint64
	for i, v := range res {
		u := uint64(alix2ZigZag(v))
		sumU += u
		if i >= 3 {
			sumSteady += u
		}
	}
	mean := sumU / uint64(len(res))
	k0 := 0
	for k0 < alix2MaxK && uint64(1)<<uint(k0+1) <= mean+1 {
		k0++
	}
	ks := k0
	if len(res) > 3 {
		ms := sumSteady / uint64(len(res)-3)
		ks = 0
		for ks < alix2MaxK && uint64(1)<<uint(ks+1) <= ms+1 {
			ks++
		}
	}
	lo := k0
	if ks < lo {
		lo = ks
	}
	lo--
	if lo < 0 {
		lo = 0
	}
	hi := k0
	if ks > hi {
		hi = ks
	}
	hi++
	if hi > alix2MaxK {
		hi = alix2MaxK
	}
	bestK := uint8(lo)
	bestCost := -1
	for k := lo; k <= hi; k++ {
		c := alix2RiceCost(res, uint8(k))
		if bestCost < 0 || c < bestCost {
			bestCost = c
			bestK = uint8(k)
		}
	}
	return bestK, bestCost
}

type alix2ChannelPlan struct {
	order int
	k     uint8
	res   []int32
	cost  int
}

func alix2PlanChannelGo(x []int32, scratch []int32) alix2ChannelPlan {
	bestOrder := 0
	bestK := uint8(0)
	bestCost := -1
	for order := 0; order <= alix2MaxOrder; order++ {
		alix2FixedResidual(x, order, scratch[:len(x)])
		k, cost := alix2BestK(scratch[:len(x)])
		if bestCost < 0 || cost < bestCost {
			bestCost = cost
			bestOrder = order
			bestK = k
		}
	}
	res := make([]int32, len(x))
	alix2FixedResidual(x, bestOrder, res)
	return alix2ChannelPlan{order: bestOrder, k: bestK, res: res, cost: bestCost}
}

func alix2PlanChannel(x []int32, scratch []int32) alix2ChannelPlan {
	order, k, res, cost := nativeALIXAnalyze(x)
	return alix2ChannelPlan{order: order, k: k, res: res, cost: cost}
}

func alix2EmitChannel(w *bitWriter, p alix2ChannelPlan) {
	w.WriteBits(uint64(p.order), 2)
	w.WriteBits(uint64(p.k), 5)
	for _, v := range p.res {
		writeRiceSigned(w, int(v), p.k)
	}
}

func encodeALIX2Raw(pcm []byte, channels, blockFrames int) ([]byte, error) {
	if channels <= 0 {
		return nil, errors.New("invalid channels")
	}
	if blockFrames <= 0 {
		return nil, errors.New("invalid ALIX2 block size")
	}
	frameSize := 2 * channels
	if len(pcm)%frameSize != 0 {
		return nil, errors.New("pcm buffer not aligned to frame size")
	}
	frames := len(pcm) / frameSize
	var w bitWriter
	series := make([][]int32, channels)
	for c := range series {
		series[c] = make([]int32, blockFrames)
	}
	scratch := make([]int32, blockFrames)
	var midBuf, sideBuf []int32
	if channels == 2 {
		midBuf = make([]int32, blockFrames)
		sideBuf = make([]int32, blockFrames)
	}
	sampleAt := func(frame, ch int) int32 {
		off := (frame*channels + ch) * 2
		return int32(int16(binary.LittleEndian.Uint16(pcm[off:])))
	}
	for base := 0; base < frames; base += blockFrames {
		n := blockFrames
		if base+n > frames {
			n = frames - base
		}
		start := base * frameSize
		end := (base + n) * frameSize
		allZero := true
		for i := start; i < end; i += 2 {
			if pcm[i] != 0 || pcm[i+1] != 0 {
				allZero = false
				break
			}
		}
		if allZero {
			w.WriteBit(1)
			continue
		}
		w.WriteBit(0)
		for c := 0; c < channels; c++ {
			s := series[c][:n]
			for i := 0; i < n; i++ {
				s[i] = sampleAt(base+i, c)
			}
		}
		if channels == 2 {
			l := series[0][:n]
			r := series[1][:n]
			planL := alix2PlanChannel(l, scratch)
			planR := alix2PlanChannel(r, scratch)
			mid := midBuf[:n]
			side := sideBuf[:n]
			for i := 0; i < n; i++ {
				mid[i] = (l[i] + r[i]) >> 1
				side[i] = l[i] - r[i]
			}
			planM := alix2PlanChannel(mid, scratch)
			planS := alix2PlanChannel(side, scratch)
			if planM.cost+planS.cost < planL.cost+planR.cost {
				w.WriteBit(1)
				alix2EmitChannel(&w, planM)
				alix2EmitChannel(&w, planS)
			} else {
				w.WriteBit(0)
				alix2EmitChannel(&w, planL)
				alix2EmitChannel(&w, planR)
			}
		} else {
			for c := 0; c < channels; c++ {
				plan := alix2PlanChannel(series[c][:n], scratch)
				alix2EmitChannel(&w, plan)
			}
		}
	}
	return w.Bytes(), nil
}

func compressALIXRaw(raw []byte, level int) ([]byte, error) {
	var payload bytes.Buffer
	enc, err := newZstdWriter(&payload, level)
	if err != nil {
		return nil, err
	}
	if _, err := enc.Write(raw); err != nil {
		enc.Close()
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return payload.Bytes(), nil
}

func encodeALIXFromPCM(pcm []byte, sampleRate, channels, zstdLevel, blockFrames int) ([]byte, int, error) {
	if channels <= 0 {
		return nil, 0, errors.New("invalid channels")
	}
	if sampleRate <= 0 {
		return nil, 0, errors.New("invalid sample rate")
	}
	frameSize := 2 * channels
	if len(pcm)%frameSize != 0 {
		return nil, 0, errors.New("pcm buffer not aligned to frame size")
	}
	frames := len(pcm) / frameSize
	level := clampInt(zstdLevel, 1, 22)

	const (
		candKindALIX  = 0
		candKindALIX2 = 1
		candKindDPCM  = 2
		candKindALIX3 = 3
	)
	type candidateSpec struct {
		codec string
		kind  int
		block int
	}
	var specs []candidateSpec
	alixBlocks := []int{256, 512, alixBlockFrames, 2048}
	alix2Blocks := []int{256, 512, 1024, 2048, alix2DefaultBlock, 8192}
	if blockFrames > 0 {
		alixBlocks = []int{blockFrames}
		alix2Blocks = []int{blockFrames}
	}
	seenALIX := make(map[int]struct{}, len(alixBlocks))
	for _, b := range alixBlocks {
		if b <= 0 {
			continue
		}
		if _, ok := seenALIX[b]; ok {
			continue
		}
		seenALIX[b] = struct{}{}
		specs = append(specs, candidateSpec{codec: alixCodec, kind: candKindALIX, block: b})
	}
	seenALIX2 := make(map[int]struct{}, len(alix2Blocks))
	for _, b := range alix2Blocks {
		if b <= 0 {
			continue
		}
		if _, ok := seenALIX2[b]; ok {
			continue
		}
		seenALIX2[b] = struct{}{}
		specs = append(specs, candidateSpec{codec: alix2Codec, kind: candKindALIX2, block: b})
	}
	specs = append(specs, candidateSpec{codec: alix3Codec, kind: candKindALIX3})
	specs = append(specs, candidateSpec{codec: "DPCM16", kind: candKindDPCM, block: 0})
	if alixForcedCodec == "" {
		var kept []candidateSpec
		for _, sp := range specs {
			if sp.codec == alix3Codec {
				kept = append(kept, sp)
			}
		}
		specs = kept
	}
	if alixForcedCodec != "" {
		var kept []candidateSpec
		for _, sp := range specs {
			if sp.codec == alixForcedCodec {
				kept = append(kept, sp)
			}
		}
		specs = kept
	}

	compressed := make([][]byte, len(specs))
	adapts := make([]string, len(specs))
	errsList := make([]error, len(specs))
	var wg sync.WaitGroup
	for i := range specs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := specs[i]
			var raw []byte
			var err error
			switch s.kind {
			case candKindALIX:
				raw, err = encodeALIXBlockRaw(pcm, channels, s.block)
			case candKindALIX2:
				raw, err = encodeALIX2Raw(pcm, channels, s.block)
			case candKindDPCM:
				raw, err = encodeALIXVarintRaw(pcm, channels)
			case candKindALIX3:
				raw, adapts[i], err = encodeALIX3Best(pcm16ToSamples(pcm), channels, 16, sampleRate)
			}
			if err != nil {
				errsList[i] = err
				return
			}
			compressed[i], errsList[i] = compressALIXRaw(raw, level)
		}(i)
	}
	wg.Wait()

	bestCodec := ""
	bestBlock := 0
	var bestPayload []byte
	best := -1
	for i := range specs {
		if errsList[i] != nil {
			return nil, 0, errsList[i]
		}
		if compressed[i] == nil {
			continue
		}
		if best < 0 || len(compressed[i]) < len(compressed[best]) {
			best = i
		}
	}
	if best < 0 {
		return nil, 0, errors.New("failed to encode ALIX payload")
	}
	bestCodec = specs[best].codec
	bestBlock = specs[best].block
	bestPayload = compressed[best]
	if len(bestPayload) == 0 || bestCodec == "" {
		return nil, 0, errors.New("failed to encode ALIX payload")
	}

	return alixContainer(sampleRate, channels, frames, bestCodec, level, bestBlock, 16, adapts[best], bestPayload), frames, nil
}

var alixAdaptive, alixFast bool

func alixAdaptSegment(sampleRate int) int {
	return max(archivecodec.ALIX3AdaptSegment, sampleRate*12)
}

func encodeALIX3Best(samples []int32, channels, bits, sampleRate int) ([]byte, string, error) {
	opts := alixEncodeOptions()
	opts.AdaptSegment = alixAdaptSegment(sampleRate)
	if !alixAdaptive {
		raw, err := archivecodec.EncodeALIX3Opts(samples, channels, bits, opts)
		return raw, "", err
	}
	var araw, quick []byte
	var ok bool
	var aerr, qerr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		araw, ok, aerr = archivecodec.EncodeALIX3Adaptive(samples, channels, bits, archivecodec.ALIX3DefaultStages, opts)
	}()
	go func() {
		defer wg.Done()
		quick, qerr = archivecodec.EncodeALIX3Opts(samples, channels, bits, archivecodec.ALIX3Options{Fast: true})
	}()
	wg.Wait()
	if aerr != nil {
		return nil, "", aerr
	}
	if qerr != nil {
		return nil, "", qerr
	}
	spec := archivecodec.FormatALIX3Stages(archivecodec.ALIX3DefaultStages)
	if ok && int64(len(araw))*1000 <= int64(len(quick))*997 {
		return araw, spec, nil
	}
	plain := quick
	if !opts.Fast {
		var err error
		if plain, err = archivecodec.EncodeALIX3Opts(samples, channels, bits, opts); err != nil {
			return nil, "", err
		}
	}
	if ok && len(araw) < len(plain) {
		return araw, spec, nil
	}
	return plain, "", nil
}

func alixEncodeOptions() archivecodec.ALIX3Options {
	return archivecodec.ALIX3Options{Fast: alixFast}
}

var alixForcedCodec string

func resolveALIXCodec(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "auto":
		return "", nil
	case "alix1", "alix":
		return alixCodec, nil
	case "alix2":
		return alix2Codec, nil
	case "alix3":
		return alix3Codec, nil
	case "dpcm", "dpcm16":
		return "DPCM16", nil
	}
	return "", fmt.Errorf("unknown ALIX codec %q (want auto, alix1, alix2, alix3, or dpcm)", v)
}

func alixContainer(sampleRate, channels, frames int, codec string, level, block, bits int, adapt string, payload []byte) []byte {
	var out bytes.Buffer
	header := []string{
		"ALIX " + alixVersion,
		"ENCODER=" + encoderVersion,
		fmt.Sprintf("SR=%d", sampleRate),
		fmt.Sprintf("CH=%d", channels),
		fmt.Sprintf("SAMPLES=%d", frames),
		"CODEC=" + codec,
		fmt.Sprintf("ZSTD_LEVEL=%d", level),
	}
	if (codec == alixCodec || codec == alix2Codec) && block > 0 {
		header = append(header, fmt.Sprintf("BLOCK=%d", block))
	}
	if codec == alix3Codec {
		header = append(header, fmt.Sprintf("BITS=%d", bits), "VARBLOCK=1")
		if adapt != "" {
			header = append(header, "ADAPT="+adapt, fmt.Sprintf("ADAPT_SEG=%d", alixAdaptSegment(sampleRate)))
		}
	}
	for _, line := range header {
		out.WriteString(line)
		out.WriteString("\n")
	}
	out.WriteString("\n")
	out.Write(payload)
	return out.Bytes()
}

func pcm16ToSamples(pcm []byte) []int32 {
	out := make([]int32, len(pcm)/2)
	for i := range out {
		out[i] = int32(int16(binary.LittleEndian.Uint16(pcm[i*2:])))
	}
	return out
}

func samplesToPCM16(samples []int32, bits int) []byte {
	pcm := make([]byte, len(samples)*2)
	for i, v := range samples {
		if bits > 16 {
			v >>= bits - 16
		} else if bits < 16 {
			v <<= 16 - bits
		}
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(int16(v)))
	}
	return pcm
}

func encodeALIXFromSamples(samples []int32, bits, sampleRate, channels, zstdLevel, blockFrames int) ([]byte, int, error) {
	if bits == 16 {
		return encodeALIXFromPCM(samplesToPCM16(samples, 16), sampleRate, channels, zstdLevel, blockFrames)
	}
	if alixForcedCodec != "" && alixForcedCodec != alix3Codec {
		return nil, 0, fmt.Errorf("%s only supports 16-bit audio; use --audio-codec alix3 or --audio-bits 16 for this %d-bit source", alixForcedCodec, bits)
	}
	if channels <= 0 || sampleRate <= 0 || len(samples)%channels != 0 {
		return nil, 0, errors.New("invalid ALIX sample layout")
	}
	raw, adapt, err := encodeALIX3Best(samples, channels, bits, sampleRate)
	if err != nil {
		return nil, 0, err
	}
	level := clampInt(zstdLevel, 1, 22)
	payload, err := compressALIXRaw(raw, level)
	if err != nil {
		return nil, 0, err
	}
	frames := len(samples) / channels
	return alixContainer(sampleRate, channels, frames, alix3Codec, level, 0, bits, adapt, payload), frames, nil
}

func decodeALIXContainer(data []byte) ([]byte, error) {
	br := bufio.NewReader(bytes.NewReader(data))
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	h1, err := readLine()
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(h1, "ALIX") && !strings.HasPrefix(h1, "CLXA") && !strings.HasPrefix(h1, "VLA") {
		return nil, fmt.Errorf("not an ALIX stream: %q", h1)
	}
	encoding := ""
	for {
		line, e := readLine()
		if e != nil {
			return nil, e
		}
		if line == "" {
			break
		}
		if !strings.Contains(line, "=") {
			continue
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		val := strings.TrimSpace(parts[1])
		if strings.EqualFold(key, "ENCODING") {
			encoding = val
		}
	}
	payload, err := io.ReadAll(br)
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(encoding, "BASE64") {
		return data, nil
	}
	clean := make([]byte, 0, len(payload))
	for _, b := range payload {
		if b == '\n' || b == '\r' || b == ' ' || b == '\t' {
			continue
		}
		clean = append(clean, b)
	}
	out := make([]byte, base64.StdEncoding.DecodedLen(len(clean)))
	n, err := base64.StdEncoding.Decode(out, clean)
	if err != nil {
		return nil, err
	}
	return out[:n], nil
}

func decodeALIXToPCM(container []byte) (pcm []byte, sampleRate, channels int, err error) {
	return decodeALIXInto(container, nil, nil)
}

func decodeALIXToSamples(container []byte) (samples []int32, sampleBits, sampleRate, channels int, err error) {
	var hiRes []int32
	bits := 16
	pcm, sampleRate, channels, err := decodeALIXInto(container, &hiRes, &bits)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	if hiRes != nil {
		return hiRes, bits, sampleRate, channels, nil
	}
	return pcm16ToSamples(pcm), 16, sampleRate, channels, nil
}

func decodeALIXInto(container []byte, hiRes *[]int32, hiResBits *int) (pcm []byte, sampleRate, channels int, err error) {
	data, err := decodeALIXContainer(container)
	if err != nil {
		return nil, 0, 0, err
	}
	br := bufio.NewReader(bytes.NewReader(data))
	readLine := func() (string, error) {
		s, e := br.ReadString('\n')
		if e != nil {
			return "", e
		}
		return strings.TrimRight(s, "\r\n"), nil
	}
	h1, err := readLine()
	if err != nil {
		return nil, 0, 0, err
	}
	if !strings.HasPrefix(h1, "ALIX") && !strings.HasPrefix(h1, "VLA") && !strings.HasPrefix(h1, "CLXA") {
		return nil, 0, 0, fmt.Errorf("not an ALIX stream: %q", h1)
	}
	var samples int
	blockFrames := alixBlockFrames
	codec := ""
	sampleBits := 16
	varBlock := false
	adaptSpec := ""
	adaptSeg := 0
	for {
		line, e := readLine()
		if e != nil {
			return nil, 0, 0, e
		}
		if line == "" {
			break
		}
		parts := strings.SplitN(line, "=", 2)
		if len(parts) != 2 {
			continue
		}
		key, val := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		switch key {
		case "SR":
			sampleRate, _ = strconv.Atoi(val)
		case "CH":
			channels, _ = strconv.Atoi(val)
		case "SAMPLES":
			samples, _ = strconv.Atoi(val)
		case "CODEC":
			codec = strings.ToUpper(val)
		case "BLOCK":
			if v, e := strconv.Atoi(val); e == nil && v > 0 {
				blockFrames = v
			}
		case "BITS":
			if v, e := strconv.Atoi(val); e == nil {
				sampleBits = v
			}
		case "VARBLOCK":
			varBlock = val == "1"
		case "ADAPT":
			adaptSpec = val
		case "ADAPT_SEG":
			if v, e := strconv.Atoi(val); e == nil && v >= 0 {
				adaptSeg = v
			}
		}
	}
	if sampleRate <= 0 || channels <= 0 || samples <= 0 {
		return nil, 0, 0, fmt.Errorf("invalid ALIX header")
	}
	payload, err := io.ReadAll(br)
	if err != nil {
		return nil, 0, 0, err
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return nil, 0, 0, err
	}
	raw, err := dec.DecodeAll(payload, nil)
	dec.Close()
	if err != nil {
		return nil, 0, 0, err
	}
	total := samples * channels
	prev := make([]int16, channels)
	out := make([]int16, 0, total)
	r := bytes.NewReader(raw)
	clampS16 := func(v int32) int16 {
		if v > 32767 {
			return 32767
		}
		if v < -32768 {
			return -32768
		}
		return int16(v)
	}
	switch {
	case codec == "" || codec == "DPCM16":
		for i := 0; i < samples; i++ {
			for ch := 0; ch < channels; ch++ {
				u, e := binary.ReadUvarint(r)
				if e != nil {
					return nil, 0, 0, e
				}
				delta := int32(u>>1) ^ -int32(u&1)
				prev[ch] = clampS16(int32(prev[ch]) + delta)
				out = append(out, prev[ch])
			}
		}
	case codec == "ALIX" || codec == "CLXA":
		framesLeft := samples
		for framesLeft > 0 {
			n := blockFrames
			if n > framesLeft {
				n = framesLeft
			}
			op, e := r.ReadByte()
			if e != nil {
				return nil, 0, 0, e
			}
			switch op {
			case alixOpSilence:
				for i := 0; i < n*channels; i++ {
					out = append(out, 0)
				}
				for ch := range prev {
					prev[ch] = 0
				}
			case alixOpPCM:
				for i := 0; i < n; i++ {
					for ch := 0; ch < channels; ch++ {
						var b [2]byte
						if _, e := io.ReadFull(r, b[:]); e != nil {
							return nil, 0, 0, e
						}
						prev[ch] = int16(binary.LittleEndian.Uint16(b[:]))
						out = append(out, prev[ch])
					}
				}
			case alixOpD8:
				for i := 0; i < n; i++ {
					for ch := 0; ch < channels; ch++ {
						b, e := r.ReadByte()
						if e != nil {
							return nil, 0, 0, e
						}
						prev[ch] = int16(int32(prev[ch]) + int32(int8(b)))
						out = append(out, prev[ch])
					}
				}
			case alixOpD16:
				for i := 0; i < n; i++ {
					for ch := 0; ch < channels; ch++ {
						var b [2]byte
						if _, e := io.ReadFull(r, b[:]); e != nil {
							return nil, 0, 0, e
						}
						delta := int16(binary.LittleEndian.Uint16(b[:]))
						prev[ch] = int16(int32(prev[ch]) + int32(delta))
						out = append(out, prev[ch])
					}
				}
			default:
				return nil, 0, 0, fmt.Errorf("unknown ALIX op 0x%X", op)
			}
			framesLeft -= n
		}
	case codec == "ALIX3":
		var samplesOut []int32
		var e error
		if adaptSpec != "" {
			stages, perr := archivecodec.ParseALIX3Stages(adaptSpec)
			if perr != nil {
				return nil, 0, 0, perr
			}
			samplesOut, e = archivecodec.DecodeALIX3Adaptive(raw, channels, samples, sampleBits, stages, adaptSeg)
		} else {
			samplesOut, e = archivecodec.DecodeALIX3(raw, channels, samples, sampleBits, blockFrames, varBlock)
		}
		if e != nil {
			return nil, 0, 0, e
		}
		if hiRes != nil {
			*hiRes = samplesOut
			*hiResBits = sampleBits
			return nil, sampleRate, channels, nil
		}
		return samplesToPCM16(samplesOut, sampleBits), sampleRate, channels, nil
	case codec == "ALIX2":
		br2 := newBitReader(raw)
		seriesBuf := make([][]int32, channels)
		for c := range seriesBuf {
			seriesBuf[c] = make([]int32, min(blockFrames, samples))
		}
		decodeSeries := func(x []int32) ([]int32, error) {
			ob, e := br2.ReadBits(2)
			if e != nil {
				return nil, e
			}
			kb, e := br2.ReadBits(5)
			if e != nil {
				return nil, e
			}
			order := int(ob)
			k := uint8(kb)
			n := len(x)
			for i := 0; i < n; i++ {
				rv, e := readRiceSigned(br2, k)
				if e != nil {
					return nil, e
				}
				var pred int32
				switch order {
				case 1:
					if i >= 1 {
						pred = x[i-1]
					}
				case 2:
					var a, b int32
					if i >= 1 {
						a = x[i-1]
					}
					if i >= 2 {
						b = x[i-2]
					}
					pred = 2*a - b
				case 3:
					var a, b, c int32
					if i >= 1 {
						a = x[i-1]
					}
					if i >= 2 {
						b = x[i-2]
					}
					if i >= 3 {
						c = x[i-3]
					}
					pred = 3*a - 3*b + c
				}
				x[i] = int32(rv) + pred
			}
			return x, nil
		}
		framesLeft := samples
		for framesLeft > 0 {
			n := blockFrames
			if n > framesLeft {
				n = framesLeft
			}
			silence, e := br2.ReadBit()
			if e != nil {
				return nil, 0, 0, e
			}
			if silence == 1 {
				for i := 0; i < n*channels; i++ {
					out = append(out, 0)
				}
				framesLeft -= n
				continue
			}
			if channels == 2 {
				decorr, e := br2.ReadBit()
				if e != nil {
					return nil, 0, 0, e
				}
				a, e := decodeSeries(seriesBuf[0][:n])
				if e != nil {
					return nil, 0, 0, e
				}
				b, e := decodeSeries(seriesBuf[1][:n])
				if e != nil {
					return nil, 0, 0, e
				}
				if decorr == 1 {
					for i := 0; i < n; i++ {
						mid, side := a[i], b[i]
						l := mid + ((side + (side & 1)) >> 1)
						out = append(out, clampS16(l), clampS16(l-side))
					}
				} else {
					for i := 0; i < n; i++ {
						out = append(out, clampS16(a[i]), clampS16(b[i]))
					}
				}
			} else {
				for c := 0; c < channels; c++ {
					_, e := decodeSeries(seriesBuf[c][:n])
					if e != nil {
						return nil, 0, 0, e
					}
				}
				for i := 0; i < n; i++ {
					for c := 0; c < channels; c++ {
						out = append(out, clampS16(seriesBuf[c][i]))
					}
				}
			}
			framesLeft -= n
		}
	case codec == "PCM16" || codec == "PCM" || codec == "RAW":
		expected := total * 2
		if len(raw) < expected {
			return nil, 0, 0, fmt.Errorf("invalid PCM payload: got %d bytes, expected %d", len(raw), expected)
		}
		for i := 0; i < expected; i += 2 {
			out = append(out, int16(binary.LittleEndian.Uint16(raw[i:i+2])))
		}
	default:
		return nil, 0, 0, fmt.Errorf("unsupported ALIX codec: %s", codec)
	}
	pcm = make([]byte, len(out)*2)
	for i, s := range out {
		binary.LittleEndian.PutUint16(pcm[i*2:], uint16(s))
	}
	return pcm, sampleRate, channels, nil
}

func writeWAV(path string, pcm []byte, sampleRate, channels int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr bytes.Buffer
	hdr.WriteString("RIFF")
	binary.Write(&hdr, binary.LittleEndian, uint32(36+len(pcm)))
	hdr.WriteString("WAVE")
	hdr.WriteString("fmt ")
	binary.Write(&hdr, binary.LittleEndian, uint32(16))
	binary.Write(&hdr, binary.LittleEndian, uint16(1))
	binary.Write(&hdr, binary.LittleEndian, uint16(channels))
	binary.Write(&hdr, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&hdr, binary.LittleEndian, uint32(sampleRate*channels*2))
	binary.Write(&hdr, binary.LittleEndian, uint16(channels*2))
	binary.Write(&hdr, binary.LittleEndian, uint16(16))
	hdr.WriteString("data")
	binary.Write(&hdr, binary.LittleEndian, uint32(len(pcm)))
	if _, err := f.Write(hdr.Bytes()); err != nil {
		return err
	}
	_, err = f.Write(pcm)
	return err
}

func writeWAVSamples(path string, samples []int32, bits, sampleRate, channels int) error {
	if bits <= 16 {
		return writeWAV(path, samplesToPCM16(samples, bits), sampleRate, channels)
	}
	container := 24
	if bits > 24 {
		container = 32
	}
	bytesPer := container / 8
	data := make([]byte, len(samples)*bytesPer)
	for i, v := range samples {
		u := uint32(v) << (container - bits)
		for b := 0; b < bytesPer; b++ {
			data[i*bytesPer+b] = byte(u >> (8 * b))
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var hdr bytes.Buffer
	hdr.WriteString("RIFF")
	binary.Write(&hdr, binary.LittleEndian, uint32(36+len(data)))
	hdr.WriteString("WAVE")
	hdr.WriteString("fmt ")
	binary.Write(&hdr, binary.LittleEndian, uint32(16))
	binary.Write(&hdr, binary.LittleEndian, uint16(1))
	binary.Write(&hdr, binary.LittleEndian, uint16(channels))
	binary.Write(&hdr, binary.LittleEndian, uint32(sampleRate))
	binary.Write(&hdr, binary.LittleEndian, uint32(sampleRate*channels*bytesPer))
	binary.Write(&hdr, binary.LittleEndian, uint16(channels*bytesPer))
	binary.Write(&hdr, binary.LittleEndian, uint16(container))
	hdr.WriteString("data")
	binary.Write(&hdr, binary.LittleEndian, uint32(len(data)))
	if _, err := f.Write(hdr.Bytes()); err != nil {
		return err
	}
	_, err = f.Write(data)
	return err
}

func samplesToFLAC(ffmpegPath, outPath string, samples []int32, bits, sampleRate, channels int) error {
	if bits <= 16 {
		return pcmToFLAC(ffmpegPath, outPath, samplesToPCM16(samples, bits), sampleRate, channels)
	}
	args := []string{"-v", "error", "-y",
		"-f", "s32le", "-ar", strconv.Itoa(sampleRate), "-ac", strconv.Itoa(channels),
		"-i", "-", "-c:a", "flac", "-sample_fmt", "s32", "-bits_per_raw_sample", strconv.Itoa(bits)}
	if bits > 24 {
		args = append(args, "-strict", "experimental")
	}
	cmd := exec.Command(ffmpegPath, append(args, outPath)...)
	cmd.Stdin = bytes.NewReader(samplesToS32LE(samples, bits))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("ffmpeg flac: %s", msg)
	}
	return nil
}

func pcmToFLAC(ffmpegPath, outPath string, pcm []byte, sampleRate, channels int) error {
	cmd := exec.Command(ffmpegPath, "-v", "error", "-y",
		"-f", "s16le", "-ar", strconv.Itoa(sampleRate), "-ac", strconv.Itoa(channels),
		"-i", "-", "-c:a", "flac", outPath)
	cmd.Stdin = bytes.NewReader(pcm)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("ffmpeg flac: %s", msg)
	}
	return nil
}

func framesToMP4(ffmpegPath, framesDir, outPath string, fps float64, audioWav string) error {
	if fps <= 0 {
		fps = 30
	}
	args := []string{"-v", "error", "-y",
		"-framerate", fmt.Sprintf("%g", fps),
		"-start_number", "0",
		"-i", filepath.Join(framesDir, "frame_%06d.png")}
	if audioWav != "" {
		args = append(args, "-i", audioWav)
	}
	args = append(args, "-c:v", "libx264", "-pix_fmt", "yuv420p", "-crf", "18")
	if audioWav != "" {
		args = append(args, "-c:a", "aac", "-b:a", "192k", "-shortest")
	}
	args = append(args, outPath)
	cmd := exec.Command(ffmpegPath, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("ffmpeg mp4: %s", msg)
	}
	return nil
}

func vlixHeaderFPS(path string) float64 {
	f, err := os.Open(path)
	if err != nil {
		return 30
	}
	defer f.Close()
	zr, err := zstd.NewReader(f)
	if err != nil {
		return 30
	}
	defer zr.Close()
	br := bufio.NewReader(zr)
	fps := 0.0
	for {
		line, e := br.ReadString('\n')
		if e != nil {
			break
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if strings.HasPrefix(line, "FPS=") {
			fps, _ = strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "FPS=")), 64)
		}
	}
	if fps <= 0 {
		fps = 30
	}
	return fps
}

func buildEncodeSettings(
	base string,
	dither bool,
	palette int,
	blocksize int,
	blockvar float64,
	roundstep int,
	deltasnap int,
	shapes bool,
	zstdLevelFlag int,
	changed map[string]bool,
	fast bool,
) (encodeSettings, string, int) {
	if base != "lossless" && base != "unsafe" && base != "double-unsafe" && base != "safe" && base != "experimental" {
		base = "safe"
	}
	var rs, ds, pal, blk int
	var dith bool
	defaultShapes := false
	blkVar := blockvar
	switch base {
	case "lossless":
		rs, ds, pal, blk, dith = 0, 0, 0, 0, false
	case "unsafe":
		rs, ds, pal, blk, dith = 3, 3, 64, 2, dither
	case "double-unsafe":
		rs, ds, pal, blk, dith = 16, 12, 16, 4, dither
		blkVar = 20000
	case "experimental":
		rs, ds, pal, blk, dith = 2, 2, 0, 0, false
		defaultShapes = true
	default:
		rs, ds, pal, blk, dith = 2, 2, 0, 0, false
		base = "safe"
	}
	shapesEnabled := shapes
	if !changed["shapes"] {
		shapesEnabled = defaultShapes
	}
	custom := false
	if changed["roundstep"] {
		rs = roundstep
		custom = true
	}
	if changed["deltasnap"] {
		ds = deltasnap
		custom = true
	}
	if changed["palette"] && palette > 0 {
		pal = clampInt(palette, 1, 256)
		custom = true
	}
	if changed["blocksize"] && blocksize > 0 {
		blk = blocksize
		custom = true
	}
	if changed["blockvar"] {
		blkVar = blockvar
		custom = true
	}
	if changed["dither"] {
		dith = dither
		custom = true
	}
	if changed["shapes"] && shapesEnabled != defaultShapes {
		custom = true
	}
	zstdLevel := clampInt(zstdLevelFlag, 1, 22)
	if fast && zstdLevel > 5 {
		zstdLevel = 5
	}
	st := encodeSettings{
		mode:                 base,
		useGlobalStream:      true,
		enableTokenRLE:       true,
		enableSequenceRLE:    !fast,
		enableShapes:         shapesEnabled,
		enableBackground:     true,
		backgroundMinShare:   0.20,
		chromaMode:           "444",
		roundStep:            rs,
		deltaSnapThreshold:   ds,
		paletteSize:          pal,
		paletteDither:        dith,
		blockSize:            blk,
		blockVarThreshold:    blkVar,
		sequenceRLEMaxSeqLen: 64,
		zstdLevel:            zstdLevel,
	}
	presetStr := base
	if custom {
		presetStr = fmt.Sprintf("custom (base=%s)", base)
	}
	return st, presetStr, zstdLevel
}

func resolveTrixDCTQuality(mode string, requested int, explicit bool) int {
	if explicit {
		return requested
	}
	switch mode {
	case "lossless":
		return 100
	case "unsafe":
		return 50
	case "double-unsafe":
		return 20
	default:
		return requested
	}
}

type jobKind int

const (
	jobUnknown jobKind = iota
	jobImageEncode
	jobImageDecode
	jobVideoEncode
	jobVideoDecode
	jobAudioEncode
	jobAudioConvert
)

var (
	flagGroupGeneral = []string{"help", "version", "simd-backend", "compute", "binary", "fast", "zstd-level", "zpaq", "zpaq-score", "zpaq-jobs", "frames", "wav"}
	flagGroupImage   = []string{"preset", "dither", "palette", "blocksize", "blockvar", "roundstep", "deltasnap", "shapes", "no-transparency", "trix", "trix-ab-test-all", "near-lossless", "dct-quality", "clix-codec", "blix-codec"}
	flagGroupVlix    = []string{"fps", "keyint", "motion", "block-size", "search", "motion-threshold", "bframes", "chroma", "codec", "dct-quality", "dct-res-quality", "qp", "bitrate", "match-source", "max-compression", "no-audio", "keep-audio", "sep-audio", "vlix-stats"}
	flagGroupAlix    = []string{"audio-zstd", "audio-block", "audio-ch", "audio-rate", "audio-bits", "audio-codec", "audio-adaptive"}
)

func classifyJob(input string, isDir bool) jobKind {
	job, _ := detectMediaJob(input, isDir)
	return job
}

func jobLabel(job jobKind) string {
	switch job {
	case jobImageEncode:
		return "image encode (clix/blix)"
	case jobImageDecode:
		return "image decode (clix/blix)"
	case jobVideoEncode:
		return "video/frames encode (vlix)"
	case jobVideoDecode:
		return "video decode (vlix)"
	case jobAudioEncode:
		return "audio encode (alix)"
	case jobAudioConvert:
		return "audio convert (alix container)"
	default:
		return "unknown operation"
	}
}

func flagSet(groups ...[]string) map[string]bool {
	out := make(map[string]bool)
	for _, g := range groups {
		for _, name := range g {
			out[name] = true
		}
	}
	return out
}

func allowedFlagsFor(job jobKind) map[string]bool {
	base := []string{"help", "version", "simd-backend", "compute"}
	commonEncode := []string{"fast", "zstd-level", "zpaq", "zpaq-score", "zpaq-jobs", "codec"}
	binary := []string{"binary"}
	switch job {
	case jobImageEncode:
		return flagSet(base, commonEncode, binary, flagGroupImage)
	case jobImageDecode:
		return flagSet(base)
	case jobVideoEncode:
		return flagSet(base, commonEncode, binary, flagGroupImage, flagGroupVlix, flagGroupAlix)
	case jobVideoDecode:
		return flagSet(base, binary, []string{"frames"})
	case jobAudioEncode:
		return flagSet(base, commonEncode, binary, flagGroupAlix)
	case jobAudioConvert:
		return flagSet(base, binary, []string{"wav"})
	default:
		return flagSet(base)
	}
}

func validateFlagUsage(job jobKind, changed map[string]bool) error {
	if len(changed) == 0 {
		return nil
	}
	allowed := allowedFlagsFor(job)
	var invalid []string
	for name := range changed {
		if !allowed[name] {
			invalid = append(invalid, "--"+name)
		}
	}
	if len(invalid) == 0 {
		return nil
	}
	sort.Strings(invalid)
	return fmt.Errorf("flags not valid for %s: %s", jobLabel(job), strings.Join(invalid, ", "))
}

func printFlagGroup(w io.Writer, title string, names []string) {
	if len(names) == 0 {
		return
	}
	fmt.Fprintf(w, "%s:\n", title)
	for _, name := range names {
		f := pflag.Lookup(name)
		if f == nil {
			continue
		}
		label := "--" + f.Name
		if f.Shorthand != "" {
			label += ", -" + f.Shorthand
		}
		if f.DefValue != "" {
			fmt.Fprintf(w, "  %-24s %s (default: %s)\n", label, f.Usage, f.DefValue)
		} else {
			fmt.Fprintf(w, "  %-24s %s\n", label, f.Usage)
		}
	}
	fmt.Fprintln(w, "")
}

func printUsage() {
	out := os.Stderr
	exe := filepath.Base(os.Args[0])
	fmt.Fprintf(out, "Usage: %s [flags] <input>\n", exe)
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "Inputs:")
	fmt.Fprintln(out, "  Images -> .clix/.blix/.trix")
	fmt.Fprintln(out, "  Video or frames dir -> .vlix")
	fmt.Fprintln(out, "  Audio -> .alix")
	fmt.Fprintln(out, "  Decode: .clix/.blix/.trix -> .png | .vlix -> .mp4 (--frames for PNGs) | .alix -> .flac (--wav for WAV)")
	fmt.Fprintln(out, "")
	fmt.Fprintln(out, "Flags by type:")
	printFlagGroup(out, "General", flagGroupGeneral)
	printFlagGroup(out, "Image Quality (CLIX/BLIX/VLIX)", flagGroupImage)
	printFlagGroup(out, "Video (VLIX)", flagGroupVlix)
	printFlagGroup(out, "Audio (ALIX)", flagGroupAlix)
	fmt.Fprintln(out, "Notes:")
	fmt.Fprintln(out, "  - Image quality flags apply to CLIX/BLIX/TRIX encoding and VLIX frame encoding.")
	fmt.Fprintln(out, "  - Audio flags apply to ALIX encoding and VLIX audio when present.")
	fmt.Fprintln(out, "  - Zstd output uses the largest window supported by the Go zstd backend for better long-range matches.")
	fmt.Fprintln(out, "  - CLIX may use --zpaq=4, --zpaq=54, or --zpaq=5; Zstd remains the default. Raw .clix.raw inputs are also supported.")
	fmt.Fprintln(out, "  - CLIX remains textual. --binary=true selects BLIX; --blix-codec=auto compares binary candidates.")
	fmt.Fprintln(out, "  - --chroma defaults to 420 for VLIX to reduce size with minimal impact.")
	fmt.Fprintln(out, "  - --codec defaults to vlix2 (DCT-based, smaller, lossy); set --codec=vlix1 for legacy mode.")
	fmt.Fprintln(out, "  - --dct-quality/--dct-res-quality tune VLIX2 size vs quality (1-100).")
	fmt.Fprintln(out, "  - TRIX uses preset-aware DCT defaults unless --dct-quality is set: lossless=100, safe/experimental=75, unsafe=50, double-unsafe=20.")
	fmt.Fprintln(out, "  - --bframes controls VLIX2 B-frames (0=off, higher=smaller/slower).")
	fmt.Fprintln(out, "  - Use --binary=true for smallest .alix/.blix output (avoids base64); add --trix for mixed block image encoding.")
	fmt.Fprintln(out, "  - --fast disables motion unless --motion is explicitly set.")
	fmt.Fprintln(out, "  - --audio-zstd defaults to --zstd-level capped at 10 unless overridden.")
	fmt.Fprintln(out, "  - --audio-block=0 auto-tests ALIX (256/512/1024/2048) and ALIX2 (256/512/1024/2048/4096/8192) block sizes for smaller output.")
	fmt.Fprintln(out, "  - --audio-rate defaults to 44100 when source is higher, unless overridden.")
	fmt.Fprintln(out, "  - --shapes defaults to false, except preset=experimental enables shapes by default.")
	fmt.Fprintln(out, "  - Set --motion-threshold=0 for lossless motion matching.")
	fmt.Fprintln(out, "  - --simd-backend prints the active VLIX2 IDCT backend (avx2/sse2/scalar).")
	fmt.Fprintln(out, "  - --compute selects numerical backend scaffold: auto|cpu|cuda|cuda-f32|vulkan.")
	fmt.Fprintln(out, "  - Flags are validated against input type; incompatible flags will error.")
}

func resolveAudioZstd(base int, audioOverride int, audioOverrideSet bool, fast bool) int {
	level := base
	if level > 10 {
		level = 10
	}
	if audioOverrideSet {
		level = audioOverride
	}
	level = clampInt(level, 1, 22)
	if fast && level > 5 {
		level = 5
	}
	return level
}

func resolveAlixBlock(blockFlag int) int {
	if blockFlag > 0 {
		return blockFlag
	}
	return 0
}

func resolveAudioChannels(probed int, override int) int {
	if override == 1 || override == 2 {
		return override
	}
	if probed == 1 || probed == 2 {
		return probed
	}
	if probed <= 0 {
		return 2
	}
	return 2
}

func resolveAudioRate(probed int, spec string) (int, error) {
	s := strings.TrimSpace(strings.ToLower(spec))
	switch s {
	case "auto":
		if probed > 44100 {
			return 44100, nil
		}
		if probed > 0 {
			return probed, nil
		}
		return 44100, nil
	case "", "source", "src":
		if probed > 0 {
			return probed, nil
		}
		return 44100, nil
	default:
		v, err := strconv.Atoi(s)
		if err != nil || v <= 0 {
			return 0, fmt.Errorf("invalid audio rate: %q", spec)
		}
		return v, nil
	}
}

func resolveChromaMode(spec string) (string, error) {
	s := strings.TrimSpace(strings.ToLower(spec))
	switch s {
	case "", "444":
		return "444", nil
	case "422":
		return "422", nil
	case "420":
		return "420", nil
	default:
		return "", fmt.Errorf("invalid chroma mode: %q", spec)
	}
}

func resolveVlixCodec(spec string) (string, error) {
	s := strings.TrimSpace(strings.ToLower(spec))
	switch s {
	case "":
		return vlixCodecV2, nil
	case "vlix1":
		return vlixCodecV1, nil
	case "vlix2":
		return vlixCodecV2, nil
	case "vlix3":
		return vlixCodecV3, nil
	default:
		return "", fmt.Errorf("invalid codec: %q", spec)
	}
}

func printProgress(current, total int) {
	if total <= 0 {
		return
	}
	if current < 0 {
		current = 0
	}
	if current > total {
		current = total
	}
	if progressStart.IsZero() || progressTotal != total || current <= 1 {
		progressStart = time.Now()
		progressTotal = total
	}
	const width = 40
	filled := width * current / total
	pct := 100 * current / total
	bar := make([]byte, width)
	for i := range bar {
		if i < filled {
			bar[i] = '='
		} else if i == filled {
			bar[i] = '>'
		} else {
			bar[i] = ' '
		}
	}
	eta := "--:--"
	if current > 0 {
		elapsed := time.Since(progressStart)
		remaining := total - current
		if remaining <= 0 {
			eta = "00:00"
		} else if elapsed > 0 {
			perItem := elapsed / time.Duration(current)
			eta = formatETA(perItem * time.Duration(remaining))
		}
	}
	fmt.Fprintf(os.Stderr, "\r  [%s] %3d%%  frame %d/%d  ETA %s",
		bar, pct, current, total, eta)
	if current >= total {
		fmt.Fprintln(os.Stderr)
	}
}

var progressStart time.Time
var progressTotal int

func formatETA(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int((d + time.Second/2) / time.Second)
	h := secs / 3600
	m := (secs % 3600) / 60
	s := secs % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func printEncoderVersionInfo() {
	fmt.Printf("Clix Encoder %s\n", encoderVersion)
	fmt.Printf("Vanta Version: %s\n", encoderAuxiliaryVersion)
	fmt.Printf("Formats: CLIX %s  BLIX %s  TRIX %s  VLIX %s  ALIX %s\n", clixVersion, blixVersion, trixVersion, vlixVersion, alixVersion)
	fmt.Printf("Platform: %s/%s  Go: %s\n", runtime.GOOS, runtime.GOARCH, runtime.Version())
	fmt.Printf("Runtime: CPUs=%d  GOMAXPROCS=%d\n", runtime.NumCPU(), runtime.GOMAXPROCS(0))
	fmt.Printf("Backends: IDCT=%s  Compute=%s\n", idctBackendName(), computeBackendName())
	if note := computeBackendNote(); note != "" {
		fmt.Printf("Compute note: %s\n", note)
	}
	fmt.Printf("Defaults: codec=vlix2  chroma=420  dct-quality=75  dct-res-quality=70  bframes=%d\n", vlxDefaultBFrames)
	fmt.Println("TRIX DCT quality: safe=75  experimental=75  unsafe=50  double-unsafe=20 (overridden by --dct-quality); lossless preset codes every block losslessly")
}

func main() {
	helpFlag := pflag.BoolP("help", "h", false, "Show this help and exit")
	preset := pflag.String("preset", "safe", "Compression preset base for CLIX/BLIX/VLIX: lossless | safe | unsafe | double-unsafe | experimental")
	clixCodecFlag := pflag.String("clix-codec", "auto", "Text CLIX encoding: auto | legacy")
	blixCodecFlag := pflag.String("blix-codec", "auto", "Binary BLIX encoding: auto | legacy | residual | palette | dictionary (requires --binary=true)")
	dither := pflag.Bool("dither", false, "Enable Floyd-Steinberg dithering in palette mode (unsafe, CLIX/BLIX/VLIX)")
	palette := pflag.Int("palette", 0, "Palette size (1-256, unsafe mode only, CLIX/BLIX/VLIX)")
	blocksize := pflag.Int("blocksize", 0, "Block smoothing size (e.g., 2 or 4, unsafe mode only, CLIX/BLIX/VLIX)")
	blockvar := pflag.Float64("blockvar", 12.0, "Variance threshold for block smoothing (unsafe, CLIX/BLIX/VLIX)")
	roundstep := pflag.Int("roundstep", -1, "Channel rounding step (0=off, CLIX/BLIX/VLIX)")
	deltasnap := pflag.Int("deltasnap", -1, "Delta snap threshold (0=off, CLIX/BLIX/VLIX)")
	shapesStr := pflag.String("shapes", "false", "Enable shape primitives in CLIX encode. Accepts: true|false")
	noTransparencyFlag := pflag.Bool("no-transparency", false, "Composite transparency onto black and encode textual CLIX in compact NT mode")
	trixFlag := pflag.Bool("trix", false, "Encode still images as TRIX mixed DCT/BLIX-style blocks")
	nearLosslessFlag := pflag.Int("near-lossless", 0, "TRIX near-lossless: every R, G and B value within N of the source (1-127; alpha stays exact; 0 = off)")
	trixABTestAllFlag := pflag.Bool("trix-ab-test-all", false, "Deprecated: TRIX 1.0 always chooses each block by rate-distortion cost")
	_ = pflag.CommandLine.MarkDeprecated("trix-ab-test-all", "TRIX 1.0 always chooses each block by rate-distortion cost")
	zstdLevelFlag := pflag.Int("zstd-level", 22, "Zstd compression level for CLIX/BLIX/TRIX/VLIX (1-22)")
	zpaqFlag := pflag.String("zpaq", "", "Use ZPAQ for CLIX/BLIX images: 4, 54 (method 5/16 MiB blocks), or 5")
	pflag.Lookup("zpaq").NoOptDefVal = "54"
	zpaqScoreFlag := pflag.String("zpaq-score", "auto", "How ZPAQ picks among CLIX/BLIX candidates: auto (all for BLIX, zstd for CLIX) | zstd (rank with zstd, ZPAQ only the winner; fast) | all (ZPAQ every candidate, keep the smallest; slower)")
	zpaqJobsFlag := pflag.Int("zpaq-jobs", 0, "Max concurrent ZPAQ compressions for --zpaq-score=all (0 = CPU count)")
	fastFlag := pflag.Bool("fast", false, "Faster encode (lower zstd and simpler RLE)")
	vlixStatsFlag := pflag.Bool("vlix-stats", false, "Print a VLIX2 bit breakdown (keyframe/residual coefficients, motion vectors, headers) after encoding")
	versionFlag := pflag.Bool("version", false, "Print version and exit")
	simdBackendFlag := pflag.Bool("simd-backend", false, "Print active VLIX2 IDCT backend and continue (or exit if no input)")
	computeFlag := pflag.String("compute", "auto", "Compute backend scaffold: auto|cpu|cuda|cuda-f32|vulkan")
	binaryStr := pflag.String("binary", "false", "Write binary output where supported (e.g., .blix/.alix). Accepts: true|false")
	fpsFlag := pflag.Float64("fps", 30, "Frames per second for Vlix encoding")
	keyintFlag := pflag.Int("keyint", 30, "Keyframe interval for Vlix encoding (frames)")
	motionFlag := pflag.Bool("motion", true, "Enable motion search for Vlix (slower, can reduce size)")
	blockSizeFlag := pflag.Int("block-size", vlxDefaultBlockDim, "Motion block size in pixels for Vlix (VLIX2 default: 16)")
	searchFlag := pflag.Int("search", vlxDefaultSearchRadius, "Motion search radius in pixels for Vlix")
	motionThreshFlag := pflag.Int("motion-threshold", vlxDefaultMotionThreshold, "Motion match threshold for Vlix (0=lossless, higher=more compression)")
	bframesFlag := pflag.Int("bframes", vlxDefaultBFrames, "Number of B-frames between references for VLIX2 (0=off)")
	chromaFlag := pflag.String("chroma", "420", "Chroma subsampling for Vlix: 444|422|420")
	codecFlag := pflag.String("codec", "auto", "Codec, chosen within the input's format family; comma-separate to set video and audio together (e.g. vlix3,alix2). Video: vlix2 (default) | vlix3 | vlix1. Audio: alix3 (default) | alix2 | alix1 | dpcm. Image: clix | clix-legacy | blix | blix-legacy | blix-residual | blix-palette | blix-dictionary | trix")
	dctQualityFlag := pflag.Int("dct-quality", 75, "DCT quality for TRIX blocks and VLIX2 keyframes (1-100, higher=better)")
	bitrateFlag := pflag.Float64("bitrate", 0, "VLIX3: target video bitrate in kbit/s (default: the source video's bitrate; --qp is then the best quality used)")
	matchSourceFlag := pflag.Bool("match-source", true, "VLIX3: aim for the source video's bitrate unless --qp or --bitrate is given, so an already compressed video does not grow")
	maxCompFlag := pflag.Bool("max-compression", false, "VLIX3: try every coding option in full instead of the best few (about 0.5% smaller, about 1.5-2x slower encode)")
	qpFlag := pflag.Int("qp", vlx3DefaultQP, "VLIX3 quantizer (0-51, lower=better; keyframes use qp-3, B-frames qp+3, with per-macroblock adjustments from the lookahead)")
	dctResQualityFlag := pflag.Int("dct-res-quality", 70, "DCT quality for VLIX2 residuals (1-100, higher=better)")
	noAudioFlag := pflag.Bool("no-audio", false, "Disable audio extraction for video input")
	keepAudioFlag := pflag.BoolP("keep-audio", "k", false, "Keep a .alix file alongside the .vlix output")
	separateAudioFlag := pflag.Bool("sep-audio", false, "Write audio to .alix and keep .vlix video-only")
	framesOutFlag := pflag.Bool("frames", false, "Decode .vlix to a folder of PNG frames instead of an .mp4")
	wavOutFlag := pflag.Bool("wav", false, "Decode .alix to .wav instead of .flac")
	audioZstdFlag := pflag.Int("audio-zstd", 0, "Zstd level for ALIX audio (1-22, 0=use --zstd-level capped at 10)")
	audioBlockFlag := pflag.Int("audio-block", 0, "ALIX block size in frames (0=auto size optimize)")
	audioChFlag := pflag.Int("audio-ch", 0, "Audio channels for ALIX encoding (0=source, 1=mono, 2=stereo)")
	audioAdaptiveFlag := pflag.Bool("audio-adaptive", true, "Code ALIX3 through an adaptive (NLMS) filter cascade when smaller (~2% smaller audio); --audio-adaptive=false for plain ALIX3. Off with --fast unless set explicitly")
	audioCodecFlag := pflag.String("audio-codec", "auto", "ALIX codec: auto (ALIX3) | alix3 | alix2 | alix1 | dpcm")
	audioBitsFlag := pflag.Int("audio-bits", 0, "ALIX bit depth: 0=auto (keep 24/32-bit lossless sources, else 16), 16, 24, or 32")
	audioRateFlag := pflag.String("audio-rate", "source", "Audio sample rate: source (keep, lossless) | auto (downsample >44100 to 44100) | <Hz>")
	pflag.Usage = printUsage
	pflag.Parse()
	if *helpFlag {
		pflag.Usage()
		return
	}
	if *versionFlag {
		if pflag.NArg() == 0 {
			printEncoderVersionInfo()
			return
		}
		fmt.Fprintln(os.Stderr, "Error: --version cannot be combined with an input path.")
		os.Exit(2)
	}
	if *simdBackendFlag && pflag.NArg() == 0 {
		if err := setComputeBackend(*computeFlag); err != nil {
			fmt.Fprintln(os.Stderr, "[-] Flag error for --compute:", err)
			os.Exit(2)
		}
		if note := computeBackendNote(); note != "" {
			fmt.Fprintf(os.Stderr, "[!] Compute backend %q requested; using scaffold fallback (%s)\n", computeBackendName(), note)
		}
		fmt.Printf("VLIX2 IDCT backend: %s\n", idctBackendName())
		fmt.Printf("Compute backend: %s\n", computeBackendName())
		return
	}
	if pflag.NArg() < 1 {
		pflag.Usage()
		os.Exit(2)
	}
	input := pflag.Arg(0)
	changedFlags := map[string]bool{}
	pflag.Visit(func(f *pflag.Flag) {
		changedFlags[f.Name] = true
	})
	changed := map[string]bool{
		"roundstep": changedFlags["roundstep"],
		"deltasnap": changedFlags["deltasnap"],
		"palette":   changedFlags["palette"],
		"blocksize": changedFlags["blocksize"],
		"blockvar":  changedFlags["blockvar"],
		"dither":    changedFlags["dither"],
		"shapes":    changedFlags["shapes"],
		"trix":      changedFlags["trix"],
		"fps":       changedFlags["fps"],
		"keyint":    changedFlags["keyint"],
	}
	info, statErr := os.Stat(input)
	isDir := statErr == nil && info.IsDir()
	job := classifyJob(input, isDir)
	if changedFlags["codec"] {
		sel, err := parseCodecSelection(*codecFlag)
		if err == nil {
			err = applyCodecSelection(job, sel, codecFlagTargets{
				video: codecFlag, audio: audioCodecFlag, binary: binaryStr,
				clix: clixCodecFlag, blix: blixCodecFlag, trix: trixFlag,
			}, changedFlags)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] Flag error for --codec:", err)
			os.Exit(2)
		}
		changed["trix"] = changedFlags["trix"]
	} else {
		*codecFlag = ""
	}
	computeSpec := *computeFlag
	if !*simdBackendFlag && !changedFlags["compute"] && job != jobVideoEncode && job != jobVideoDecode {
		computeSpec = "cpu"
	}
	if err := setComputeBackend(computeSpec); err != nil {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --compute:", err)
		os.Exit(2)
	}
	if note := computeBackendNote(); note != "" {
		fmt.Fprintf(os.Stderr, "[!] Compute backend %q requested; using scaffold fallback (%s)\n", computeBackendName(), note)
	}
	if *simdBackendFlag {
		fmt.Printf("VLIX2 IDCT backend: %s\n", idctBackendName())
		fmt.Printf("Compute backend: %s\n", computeBackendName())
	}
	if err := validateFlagUsage(job, changedFlags); err != nil {
		fmt.Fprintln(os.Stderr, "[-] Flag error:", err)
		pflag.Usage()
		os.Exit(2)
	}
	if changedFlags["audio-zstd"] && *audioZstdFlag != 0 && (*audioZstdFlag < 1 || *audioZstdFlag > 22) {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --audio-zstd: must be 0 or between 1 and 22")
		os.Exit(2)
	}
	if *zpaqFlag != "" && *zpaqFlag != "4" && *zpaqFlag != "54" && *zpaqFlag != "5" {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --zpaq: must be 4, 54, or 5")
		os.Exit(2)
	}
	if *zpaqScoreFlag != "auto" && *zpaqScoreFlag != "zstd" && *zpaqScoreFlag != "all" {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --zpaq-score: must be auto, zstd or all")
		os.Exit(2)
	}
	if *zpaqJobsFlag < 0 {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --zpaq-jobs: must be 0 or greater")
		os.Exit(2)
	}
	if (changedFlags["zpaq-score"] || changedFlags["zpaq-jobs"]) && *zpaqFlag == "" {
		fmt.Fprintln(os.Stderr, "[-] --zpaq-score and --zpaq-jobs require --zpaq")
		os.Exit(2)
	}
	if *zpaqJobsFlag > 0 {
		zpaqSlots = make(chan struct{}, *zpaqJobsFlag)
	}
	alixAdaptive = *audioAdaptiveFlag && (!*fastFlag || changedFlags["audio-adaptive"])
	alixFast = *fastFlag
	vlx3MaxCompression = *maxCompFlag
	if v, err := resolveALIXCodec(*audioCodecFlag); err != nil {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --audio-codec:", err)
		os.Exit(2)
	} else {
		alixForcedCodec = v
	}
	if b := *audioBitsFlag; b != 0 && b != 16 && b != 24 && b != 32 {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --audio-bits: must be 0 (auto), 16, 24, or 32")
		os.Exit(2)
	}
	if changedFlags["audio-block"] && *audioBlockFlag < 0 {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --audio-block: must be >= 0")
		os.Exit(2)
	}
	if changedFlags["audio-ch"] && *audioChFlag != 0 && *audioChFlag != 1 && *audioChFlag != 2 {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --audio-ch: must be 0, 1, or 2")
		os.Exit(2)
	}
	if changedFlags["block-size"] && *blockSizeFlag <= 0 {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --block-size: must be > 0")
		os.Exit(2)
	}
	if changedFlags["search"] && *searchFlag < 0 {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --search: must be >= 0")
		os.Exit(2)
	}
	if changedFlags["motion-threshold"] && *motionThreshFlag < 0 {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --motion-threshold: must be >= 0")
		os.Exit(2)
	}
	if changedFlags["bframes"] && *bframesFlag < 0 {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --bframes: must be >= 0")
		os.Exit(2)
	}
	if changedFlags["dct-quality"] && (*dctQualityFlag < 1 || *dctQualityFlag > 100) {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --dct-quality: must be between 1 and 100")
		os.Exit(2)
	}
	if changedFlags["dct-res-quality"] && (*dctResQualityFlag < 1 || *dctResQualityFlag > 100) {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --dct-res-quality: must be between 1 and 100")
		os.Exit(2)
	}
	bin, err := parseBoolLoose(*binaryStr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --binary:", err)
		os.Exit(2)
	}
	shapesEnabled, err := parseBoolLoose(*shapesStr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "[-] Flag error for --shapes:", err)
		os.Exit(2)
	}
	trixEnabled := *trixFlag
	switch strings.ToLower(*clixCodecFlag) {
	case "auto", "legacy":
	default:
		fmt.Fprintln(os.Stderr, "[-] --clix-codec must be auto or legacy; binary candidates use --binary=true --blix-codec")
		os.Exit(2)
	}
	switch strings.ToLower(*blixCodecFlag) {
	case "auto", "legacy", "residual", "palette", "dictionary":
	default:
		fmt.Fprintln(os.Stderr, "[-] --blix-codec must be auto, legacy, residual, palette, or dictionary")
		os.Exit(2)
	}
	if changedFlags["blix-codec"] && (job != jobImageEncode || !bin || trixEnabled) {
		fmt.Fprintln(os.Stderr, "[-] --blix-codec requires BLIX image output (--binary=true)")
		os.Exit(2)
	}
	if changedFlags["clix-codec"] && (job != jobImageEncode || bin || trixEnabled) {
		fmt.Fprintln(os.Stderr, "[-] --clix-codec is supported only for CLIX image encoding")
		os.Exit(2)
	}
	if *zpaqFlag != "" && (job != jobImageEncode || trixEnabled) {
		fmt.Fprintln(os.Stderr, "[-] --zpaq is supported only for CLIX/BLIX image encoding")
		os.Exit(2)
	}
	if *noTransparencyFlag && (job != jobImageEncode || bin || trixEnabled) {
		fmt.Fprintln(os.Stderr, "[-] --no-transparency is supported only for CLIX image encoding")
		os.Exit(2)
	}
	if changedFlags["near-lossless"] && *nearLosslessFlag != 0 {
		if !trixEnabled || job != jobImageEncode {
			fmt.Fprintln(os.Stderr, "[-] --near-lossless applies to TRIX image encoding (--codec trix)")
			os.Exit(2)
		}
		if *nearLosslessFlag < 0 || *nearLosslessFlag > 127 {
			fmt.Fprintln(os.Stderr, "[-] --near-lossless must be 0-127")
			os.Exit(2)
		}
		if changedFlags["preset"] && !strings.EqualFold(*preset, "lossless") {
			fmt.Fprintf(os.Stderr, "[-] --near-lossless bounds the error against the source, so it cannot be combined with --preset %s\n", *preset)
			os.Exit(2)
		}
		*preset = "lossless"
	}
	if *trixABTestAllFlag && !trixEnabled {
		fmt.Fprintln(os.Stderr, "[-] --trix-ab-test-all requires --trix")
		os.Exit(2)
	}
	motionEnabled := *motionFlag
	if *vlixStatsFlag {
		vlixStats = &vlix2Stats{}
	}
	if *fastFlag && !changedFlags["motion"] {
		motionEnabled = false
	}
	blockDim := *blockSizeFlag
	if blockDim <= 0 {
		blockDim = vlxDefaultBlockDim
	}
	searchRadius := *searchFlag
	if searchRadius < 0 {
		searchRadius = 0
	}
	motionThreshold := *motionThreshFlag
	if motionThreshold < 0 {
		motionThreshold = 0
	}
	bframes := *bframesFlag
	if bframes < 0 {
		bframes = 0
	}
	chromaMode := "444"
	if job == jobVideoEncode {
		if v, err := resolveChromaMode(*chromaFlag); err == nil {
			chromaMode = v
		} else {
			fmt.Fprintln(os.Stderr, "[-] Flag error for --chroma:", err)
			os.Exit(2)
		}
	}
	codec := vlixCodecV2
	if job == jobVideoEncode {
		if v, err := resolveVlixCodec(*codecFlag); err == nil {
			codec = v
			if codec == vlixCodecV2 && !changedFlags["block-size"] {
				blockDim = vlx2DefaultBlockDim
			}
			if codec == vlixCodecV3 && !changedFlags["bframes"] {
				bframes = vlx3DefaultBFrames
			}
			if codec == vlixCodecV3 && !changedFlags["search"] {
				searchRadius = vlx3DefaultSearch
			}
		} else {
			fmt.Fprintln(os.Stderr, "[-] Flag error for --codec:", err)
			os.Exit(2)
		}
		if codec == vlixCodecV1 && (changedFlags["dct-quality"] || changedFlags["dct-res-quality"]) {
			fmt.Fprintln(os.Stderr, "[-] DCT quality flags require --codec=vlix2")
			os.Exit(2)
		}
		if codec == vlixCodecV1 && changedFlags["bframes"] {
			fmt.Fprintln(os.Stderr, "[-] --bframes requires --codec=vlix2")
			os.Exit(2)
		}
	}
	logStep := func(format string, args ...interface{}) {
		fmt.Printf("[*] "+format+"\n", args...)
	}
	ffmpegPath := ""
	if job == jobVideoEncode || job == jobAudioEncode || job == jobImageEncode {
		if p, err := findTool("ffmpeg"); err == nil {
			ffmpegPath = p
		} else if job == jobVideoEncode || job == jobAudioEncode {
			if !isDir {
				fmt.Fprintln(os.Stderr, "[-]", err)
				os.Exit(1)
			}
		}
	}
	if isDir {
		out := filepath.Clean(input) + ".vlix"
		logStep("Encoding frames from %s", input)
		st, presetStr, zstdLevel := buildEncodeSettings(
			strings.ToLower(*preset),
			*dither,
			*palette,
			*blocksize,
			*blockvar,
			*roundstep,
			*deltasnap,
			shapesEnabled,
			*zstdLevelFlag,
			changed,
			*fastFlag,
		)
		if codec == vlixCodecV3 {
			if err := encodeVLIX3(input, out, st, *fpsFlag, *keyintFlag, nil, ffmpegPath, chromaMode, *qpFlag, searchRadius, bframes, *fastFlag, nil); err != nil {
				fmt.Fprintln(os.Stderr, "[-] Vlix3 encode error:", err)
				os.Exit(1)
			}
		} else if codec == vlixCodecV2 {
			st.chromaMode = "444"
			if err := encodeVLIX2(input, out, st, *fpsFlag, *keyintFlag, nil, ffmpegPath, chromaMode, *dctQualityFlag, *dctResQualityFlag, motionEnabled, blockDim, searchRadius, motionThreshold, bframes, *fastFlag); err != nil {
				fmt.Fprintln(os.Stderr, "[-] Vlix2 encode error:", err)
				os.Exit(1)
			}
		} else {
			st.chromaMode = chromaMode
			if err := encodeVLIX(input, out, st, *fpsFlag, *keyintFlag, nil, ffmpegPath, motionEnabled, blockDim, searchRadius, motionThreshold, codec); err != nil {
				fmt.Fprintln(os.Stderr, "[-] Vlix encode error:", err)
				os.Exit(1)
			}
		}
		fmt.Printf("[+] Encoded %s -> %s (preset=%s, fps=%.3g, keyint=%d, zstd=%d)\n", input, out, presetStr, *fpsFlag, *keyintFlag, zstdLevel)
		return
	}
	name := strings.TrimSuffix(input, filepath.Ext(input))
	ext := strings.ToLower(filepath.Ext(input))
	if job == jobVideoEncode {
		ffprobePath, _ := findTool("ffprobe")
		fps := *fpsFlag
		if !changed["fps"] {
			if ffprobePath == "" {
				fmt.Fprintln(os.Stderr, "[!] ffprobe not found; using default fps", fps)
			} else if v, err := probeVideoFPS(input, ffprobePath); err == nil && v > 0 {
				fps = v
			} else {
				fmt.Fprintln(os.Stderr, "[!] Could not detect fps; using default", fps)
			}
		}
		keyint := *keyintFlag
		if !changed["keyint"] {
			keyint = int(math.Round(fps))
			if keyint < 1 {
				keyint = 1
			}
		}
		if codec == vlixCodecV3 && !changed["keyint"] {
			keyint = vlx3DefaultKeyint
		}
		logStep("Decoding video: %s", input)
		tmpDir, err := os.MkdirTemp("", "vlix_frames_*")
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] Temp dir error:", err)
			os.Exit(1)
		}
		defer os.RemoveAll(tmpDir)
		logStep("Extracting frames")
		var yuvSrc *vlx3YUVSource
		if codec == vlixCodecV3 {
			yuvSrc = probeVLIX3YUV(input, chromaMode)
		}
		if yuvSrc != nil {
			err = extractVLIX3YUV(input, tmpDir, ffmpegPath)
		} else {
			err = extractVideoFrames(input, tmpDir, ffmpegPath)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] Frame extraction error:", err)
			os.Exit(1)
		}
		var audioBlob []byte
		wroteAudio := false
		audioSidecarPath := ""
		if !*noAudioFlag {
			logStep("Extracting audio")
			sr := 48000
			ch := 2
			if ffprobePath != "" {
				if v, c, err := probeAudioInfo(input, ffprobePath); err == nil {
					sr = v
					ch = c
				} else {
					fmt.Fprintln(os.Stderr, "[!] Could not probe audio; using defaults", sr, "Hz,", ch, "ch")
				}
			}
			ch = resolveAudioChannels(ch, *audioChFlag)
			if v, err := resolveAudioRate(sr, *audioRateFlag); err == nil {
				sr = v
			} else {
				fmt.Fprintln(os.Stderr, "[-] Flag error for --audio-rate:", err)
				os.Exit(2)
			}
			if pcm, err := extractAudioPCM(input, ffmpegPath, sr, ch); err == nil && len(pcm) > 0 {
				logStep("Encoding ALIX audio")
				audioOverrideSet := changedFlags["audio-zstd"] && *audioZstdFlag != 0
				audioZstd := resolveAudioZstd(*zstdLevelFlag, *audioZstdFlag, audioOverrideSet, *fastFlag)
				alixBlock := resolveAlixBlock(*audioBlockFlag)
				if blob, _, err := encodeALIXFromPCM(pcm, sr, ch, audioZstd, alixBlock); err == nil {
					audioBlob = blob
					if *keepAudioFlag || *separateAudioFlag {
						audioExt := ".alix"
						audioOut := audioBlob
						outPath := name + audioExt
						if err := os.WriteFile(outPath, audioOut, 0o644); err == nil {
							logStep("Wrote %s", outPath)
							wroteAudio = true
							audioSidecarPath = outPath
						}
					}
					if *separateAudioFlag {
						audioBlob = nil
					}
				} else {
					fmt.Fprintln(os.Stderr, "[!] Audio encode failed:", err)
				}
			} else if err != nil {
				fmt.Fprintln(os.Stderr, "[!] Audio extraction failed:", err)
			}
		}
		out := name + ".vlix"
		st, presetStr, zstdLevel := buildEncodeSettings(
			strings.ToLower(*preset),
			*dither,
			*palette,
			*blocksize,
			*blockvar,
			*roundstep,
			*deltasnap,
			shapesEnabled,
			*zstdLevelFlag,
			changed,
			*fastFlag,
		)
		logStep("Encoding VLIX")
		if codec == vlixCodecV2 && motionEnabled && !computeSupportsMotionSearch() {
			logStep("Motion search backend: cpu (compute=%s currently accelerates DCT/IDCT only)", computeBackendName())
		}
		if codec == vlixCodecV3 {
			vlx3TargetKbps = *bitrateFlag
			if vlx3TargetKbps <= 0 && *matchSourceFlag && !changedFlags["qp"] && ffprobePath != "" {
				if v, err := probeVideoKbps(input, ffprobePath); err == nil {
					vlx3TargetKbps = v
					logStep("Matching the source video bitrate (%.0f kbit/s); use --qp for fixed quality", v)
				}
			}
			if err := encodeVLIX3(tmpDir, out, st, fps, keyint, audioBlob, ffmpegPath, chromaMode, *qpFlag, searchRadius, bframes, *fastFlag, yuvSrc); err != nil {
				fmt.Fprintln(os.Stderr, "[-] Vlix3 encode error:", err)
				os.Exit(1)
			}
		} else if codec == vlixCodecV2 {
			st.chromaMode = "444"
			if err := encodeVLIX2(tmpDir, out, st, fps, keyint, audioBlob, ffmpegPath, chromaMode, *dctQualityFlag, *dctResQualityFlag, motionEnabled, blockDim, searchRadius, motionThreshold, bframes, *fastFlag); err != nil {
				fmt.Fprintln(os.Stderr, "[-] Vlix2 encode error:", err)
				os.Exit(1)
			}
		} else {
			st.chromaMode = chromaMode
			if err := encodeVLIX(tmpDir, out, st, fps, keyint, audioBlob, ffmpegPath, motionEnabled, blockDim, searchRadius, motionThreshold, codec); err != nil {
				fmt.Fprintln(os.Stderr, "[-] Vlix encode error:", err)
				os.Exit(1)
			}
		}
		if wroteAudio && *separateAudioFlag && audioSidecarPath != "" {
			logStep("Wrote %s (audio only, vlix video-only)", audioSidecarPath)
		}
		fmt.Printf("[+] Encoded %s -> %s (preset=%s, fps=%.3g, keyint=%d, zstd=%d)\n", input, out, presetStr, fps, keyint, zstdLevel)
		return
	}
	if job == jobAudioEncode {
		ffprobePath, _ := findTool("ffprobe")
		logStep("Decoding audio: %s", input)
		sr := 48000
		ch := 2
		if ffprobePath != "" {
			if v, c, err := probeAudioInfo(input, ffprobePath); err == nil {
				sr = v
				ch = c
			} else {
				fmt.Fprintln(os.Stderr, "[!] Could not probe audio; using defaults", sr, "Hz,", ch, "ch")
			}
		}
		ch = resolveAudioChannels(ch, *audioChFlag)
		if v, err := resolveAudioRate(sr, *audioRateFlag); err == nil {
			sr = v
		} else {
			fmt.Fprintln(os.Stderr, "[-] Flag error for --audio-rate:", err)
			os.Exit(2)
		}
		bits := *audioBitsFlag
		if bits == 0 {
			bits = 16
			if ffprobePath != "" {
				bits = probeAudioBits(input, ffprobePath)
			}
		}
		samples, err := extractAudioSamples(input, ffmpegPath, sr, ch, bits)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] Audio extraction error:", err)
			os.Exit(1)
		}
		logStep("Encoding ALIX (%d-bit)", bits)
		audioOverrideSet := changedFlags["audio-zstd"] && *audioZstdFlag != 0
		audioZstd := resolveAudioZstd(*zstdLevelFlag, *audioZstdFlag, audioOverrideSet, *fastFlag)
		alixBlock := resolveAlixBlock(*audioBlockFlag)
		blob, _, err := encodeALIXFromSamples(samples, bits, sr, ch, audioZstd, alixBlock)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] ALIX encode error:", err)
			os.Exit(1)
		}
		outExt := ".alix"
		outData := blob
		out := name + outExt
		if err := os.WriteFile(out, outData, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "[-] ALIX write error:", err)
			os.Exit(1)
		}
		fmt.Printf("[+] Encoded %s -> %s\n", input, out)
		return
	}
	if ext == ".alix" || ext == ".clxa" || ext == ".vla" {
		raw, err := os.ReadFile(input)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] ALIX read error:", err)
			os.Exit(1)
		}
		samples, bits, sr, ch, err := decodeALIXToSamples(raw)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] ALIX decode error:", err)
			os.Exit(1)
		}
		ffPath, _ := findTool("ffmpeg")
		if !*wavOutFlag {
			if ffPath != "" {
				out := name + ".flac"
				if err := samplesToFLAC(ffPath, out, samples, bits, sr, ch); err != nil {
					fmt.Fprintln(os.Stderr, "[!] FLAC encode failed, writing WAV instead:", err)
				} else {
					fmt.Printf("[+] Decoded %s -> %s\n", input, out)
					return
				}
			} else {
				fmt.Fprintln(os.Stderr, "[!] ffmpeg not found; writing WAV (install ffmpeg for FLAC, or pass --wav)")
			}
		}
		out := name + ".wav"
		if err := writeWAVSamples(out, samples, bits, sr, ch); err != nil {
			fmt.Fprintln(os.Stderr, "[-] WAV write error:", err)
			os.Exit(1)
		}
		fmt.Printf("[+] Decoded %s -> %s\n", input, out)
		return
	}
	if ext == ".clix" || strings.HasSuffix(strings.ToLower(input), ".clix.raw") {
		if strings.HasSuffix(strings.ToLower(input), ".clix.raw") {
			name = input[:len(input)-len(".clix.raw")]
		}
		if animated, err := isAnimatedCLIXFile(input); err == nil && animated {
			if err := decodeAnimatedCLIXFile(input, name+".gif"); err != nil {
				fmt.Fprintln(os.Stderr, "[-] Decode error:", err)
				os.Exit(1)
			}
			fmt.Printf("[+] Decoded %s -> %s.gif\n", input, name)
			return
		}
		if err := decodeCLIX(input, name+".png"); err != nil {
			fmt.Fprintln(os.Stderr, "[-] Decode error:", err)
			os.Exit(1)
		}
		fmt.Printf("[+] Decoded %s -> %s.png\n", input, name)
		return
	}
	if ext == ".trix" {
		if err := decodeTRIX(input, name+".png"); err != nil {
			fmt.Fprintln(os.Stderr, "[-] Decode error:", err)
			os.Exit(1)
		}
		fmt.Printf("[+] Decoded %s -> %s.png\n", input, name)
		return
	}
	if ext == ".blix" {
		if data, readErr := os.ReadFile(input); readErr == nil {
			if raw, rawErr := decodeCLIXContainer(data); rawErr == nil && isAnimatedBLIXRaw(raw) {
				if err := decodeAnimatedBLIXFile(input, name+".gif"); err != nil {
					fmt.Fprintln(os.Stderr, "[-] Decode error:", err)
					os.Exit(1)
				}
				fmt.Printf("[+] Decoded %s -> %s.gif\n", input, name)
				return
			}
		}
		if err := decodeBLIX(input, name+".png"); err != nil {
			fmt.Fprintln(os.Stderr, "[-] Decode error:", err)
			os.Exit(1)
		}
		fmt.Printf("[+] Decoded %s -> %s.png\n", input, name)
		return
	}
	if ext == ".vlix" {
		framesDir := name + "_frames"
		audioBlob, err := decodeVLIX(input, framesDir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] Vlix decode error:", err)
			os.Exit(1)
		}
		ffPath, _ := findTool("ffmpeg")
		if !*framesOutFlag {
			if ffPath != "" {
				audioWav := ""
				if len(audioBlob) > 0 {
					if pcm, sr, ch, aerr := decodeALIXToPCM(audioBlob); aerr == nil {
						if tf, terr := os.CreateTemp("", "vlxaudio*.wav"); terr == nil {
							tf.Close()
							if writeWAV(tf.Name(), pcm, sr, ch) == nil {
								audioWav = tf.Name()
								defer os.Remove(audioWav)
							}
						}
					} else {
						fmt.Fprintln(os.Stderr, "[!] embedded audio decode failed; muxing video only:", aerr)
					}
				}
				out := name + ".mp4"
				if err := framesToMP4(ffPath, framesDir, out, vlixHeaderFPS(input), audioWav); err != nil {
					fmt.Fprintln(os.Stderr, "[!] mp4 mux failed, keeping frames:", err)
				} else {
					os.RemoveAll(framesDir)
					fmt.Printf("[+] Decoded %s -> %s\n", input, out)
					return
				}
			} else {
				fmt.Fprintln(os.Stderr, "[!] ffmpeg not found; emitting frames (install ffmpeg for .mp4, or pass --frames)")
			}
		}
		fmt.Printf("[+] Decoded %s -> %s/\n", input, framesDir)
		if len(audioBlob) > 0 {
			audioOut := audioBlob
			audioPath := name + ".alix"
			if err := os.WriteFile(audioPath, audioOut, 0o644); err != nil {
				fmt.Fprintln(os.Stderr, "[!] Audio write error:", err)
			} else {
				fmt.Printf("[+] Extracted audio -> %s\n", audioPath)
			}
		}
		return
	}
	st, presetStr, zstdLevel := buildEncodeSettings(
		strings.ToLower(*preset),
		*dither,
		*palette,
		*blocksize,
		*blockvar,
		*roundstep,
		*deltasnap,
		shapesEnabled,
		*zstdLevelFlag,
		changed,
		*fastFlag,
	)
	st.noTransparency = *noTransparencyFlag
	st.zpaqMethod = *zpaqFlag
	st.zpaqScoreAll = *zpaqScoreFlag == "all"
	st.zpaqScoreAuto = *zpaqScoreFlag == "auto"
	st.clixCodec = strings.ToLower(*clixCodecFlag)
	st.blixCodec = strings.ToLower(*blixCodecFlag)
	var out string
	if trixEnabled {
		out = name + ".trix"
		trixDCTQuality := resolveTrixDCTQuality(st.mode, *dctQualityFlag, changedFlags["dct-quality"])
		stats, err := encodeTRIX(input, out, st, ffmpegPath, trixDCTQuality, *nearLosslessFlag)
		if err != nil {
			fmt.Fprintln(os.Stderr, "[-] Encode error:", err)
			os.Exit(1)
		}
		fmt.Printf("[*] TRIX blocks: total=%d DCT=%d lossless=%d intra(DC/V/H/avg)=%v deblock=%v size=%d bytes\n", stats.blocks, stats.dct, stats.lossless, stats.intra, stats.deblock, stats.bytes)
	} else if bin {
		out = name + ".blix"
		var encodeErr error
		if ext == ".gif" {
			encodeErr = encodeAnimatedGIFBLIX(input, out, st, ffmpegPath, *searchFlag)
		} else {
			encodeErr = encodeBLIX(input, out, st, ffmpegPath)
		}
		if encodeErr != nil {
			fmt.Fprintln(os.Stderr, "[-] Encode error:", encodeErr)
			os.Exit(1)
		}
	} else {
		out = name + ".clix"
		var encodeErr error
		if ext == ".gif" {
			encodeErr = encodeAnimatedGIFCLIX(input, out, st)
		} else {
			encodeErr = encodeCLIX(input, out, st, ffmpegPath)
		}
		if encodeErr != nil {
			fmt.Fprintln(os.Stderr, "[-] Encode error:", encodeErr)
			os.Exit(1)
		}
	}
	container := fmt.Sprintf("zstd=%d", zstdLevel)
	if *zpaqFlag != "" {
		container = "zpaq=" + *zpaqFlag
	}
	fmt.Printf("[+] Encoded %s -> %s (preset=%s, %s)\n", input, out, presetStr, container)
}

func imageToNRGBA(img image.Image) *image.NRGBA {
	b := img.Bounds()
	out := image.NewNRGBA(b)
	if src, ok := img.(*image.NRGBA); ok {
		w := b.Dx()
		for y := 0; y < b.Dy(); y++ {
			srcRow := src.PixOffset(b.Min.X, b.Min.Y+y)
			dstRow := out.PixOffset(b.Min.X, b.Min.Y+y)
			copy(out.Pix[dstRow:dstRow+w*4], src.Pix[srcRow:srcRow+w*4])
		}
		return out
	}
	if src, ok := img.(*image.RGBA); ok {
		w, h := b.Dx(), b.Dy()
		for y := 0; y < h; y++ {
			srcRow := src.PixOffset(b.Min.X, b.Min.Y+y)
			dstRow := out.PixOffset(b.Min.X, b.Min.Y+y)
			sLine := src.Pix[srcRow : srcRow+w*4]
			dLine := out.Pix[dstRow : dstRow+w*4]
			rowOpaque := true
			for i := 3; i < len(sLine); i += 4 {
				if sLine[i] != 0xff {
					rowOpaque = false
					break
				}
			}
			if rowOpaque {
				copy(dLine, sLine)
				continue
			}
			for i := 0; i < len(sLine); i += 4 {
				a := sLine[i+3]
				switch a {
				case 0xff:
					dLine[i+0] = sLine[i+0]
					dLine[i+1] = sLine[i+1]
					dLine[i+2] = sLine[i+2]
					dLine[i+3] = 0xff
				case 0:
					dLine[i+0] = 0
					dLine[i+1] = 0
					dLine[i+2] = 0
					dLine[i+3] = 0
				default:
					a32 := uint32(a)
					dLine[i+0] = uint8(((uint32(sLine[i+0]) * 0xffff) / a32) >> 8)
					dLine[i+1] = uint8(((uint32(sLine[i+1]) * 0xffff) / a32) >> 8)
					dLine[i+2] = uint8(((uint32(sLine[i+2]) * 0xffff) / a32) >> 8)
					dLine[i+3] = a
				}
			}
		}
		return out
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			out.SetNRGBA(x, y, color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA))
		}
	}
	return out
}

func applyRoundImage(img *image.NRGBA, step int) *image.NRGBA {
	if step <= 0 {
		return img
	}
	out := image.NewNRGBA(img.Bounds())
	copy(out.Pix, img.Pix)
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
			o := img.PixOffset(x, y)
			R := out.Pix[o+0]
			G := out.Pix[o+1]
			B := out.Pix[o+2]
			A := out.Pix[o+3]
			p := applyRound(RGBA{R, G, B, A}, step)
			out.Pix[o+0] = p.R
			out.Pix[o+1] = p.G
			out.Pix[o+2] = p.B
			out.Pix[o+3] = p.A
		}
	}
	return out
}

func boolTo01(b bool) int {
	if b {
		return 1
	}
	return 0
}
func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func newZstdWriter(w io.Writer, level int) (*zstd.Encoder, error) {
	level = clampInt(level, 1, 22)
	return zstd.NewWriter(
		w,
		zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(level)),
		zstd.WithWindowSize(8<<20),
	)
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
