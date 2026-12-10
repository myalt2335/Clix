package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"io"
	"strconv"
	"strings"
)

func trixWriteBLXTokens(w io.Writer, tokens []string, macros map[string]byte) error {
	for _, t := range tokens {
		if strings.HasPrefix(t, "(") {
			in, cnt, e := blxParseGroup(t)
			if e != nil {
				return e
			}
			if err := blxWriteSeq(w, in, cnt, macros); err != nil {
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
			if err := blxWriteRepeat(w, base, n, macros); err != nil {
				return err
			}
			continue
		}
		if err := blxWriteSimpleToken(w, t, macros); err != nil {
			return err
		}
	}
	return nil
}

func trixBuildBLXBlockTokens(pixels []RGBA, st encodeSettings) []string {
	tokens := make([]string, 0, len(pixels))
	var prev *RGBA
	for _, px := range pixels {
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
	if st.enableTokenRLE {
		tokens = rleTokens(tokens)
	}
	if st.enableSequenceRLE {
		tokens = sequenceRLE(tokens, st.sequenceRLEMaxSeqLen)
	}
	return tokens
}

func trixBLXSimpleTokenSize(tok string, macroHexToIndex map[string]byte) (int, error) {
	if tok == "BG" || tok == "S" {
		return 1, nil
	}
	if _, ok := blxPureIndex[tok]; ok {
		return 1, nil
	}
	hex, err := blxLiteralHex(tok)
	if err != nil {
		return 0, err
	}
	if len(macroHexToIndex) > 0 {
		if idx, ok := macroHexToIndex[hex]; ok {
			return 1 + uvarintLen(uint64(idx)), nil
		}
	}
	return 5, nil
}

func trixMeasureBLXTokens(tokens []string, macros []RGBA, macroHexToIndex map[string]byte) (int, error) {
	size := uvarintLen(uint64(len(macros))) + len(macros)*4
	for _, t := range tokens {
		if strings.HasPrefix(t, "(") {
			in, cnt, err := blxParseGroup(t)
			if err != nil {
				return 0, err
			}
			size += 1 + uvarintLen(uint64(len(in))) + uvarintLen(uint64(cnt))
			for _, inner := range in {
				n, err := trixBLXSimpleTokenSize(inner, macroHexToIndex)
				if err != nil {
					return 0, err
				}
				size += n
			}
			continue
		}
		if strings.Contains(t, "*") {
			i := strings.LastIndexByte(t, '*')
			base := t[:i]
			cntStr := t[i+1:]
			if !isAllDigits(cntStr) {
				return 0, fmt.Errorf("bad repeat: %q", t)
			}
			n, _ := strconv.Atoi(cntStr)
			baseSize, err := trixBLXSimpleTokenSize(base, macroHexToIndex)
			if err != nil {
				return 0, err
			}
			size += 1 + baseSize + uvarintLen(uint64(n))
			continue
		}
		n, err := trixBLXSimpleTokenSize(t, macroHexToIndex)
		if err != nil {
			return 0, err
		}
		size += n
	}
	return size, nil
}

func trixPrepareBLXBlock(pixels []RGBA, st encodeSettings) ([]string, []RGBA, map[string]byte, int, error) {
	tokens := trixBuildBLXBlockTokens(pixels, st)
	macros, macroMap, err := blxBuildMacros(tokens)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	payloadLen, err := trixMeasureBLXTokens(tokens, macros, macroMap)
	if err != nil {
		return nil, nil, nil, 0, err
	}
	return tokens, macros, macroMap, payloadLen, nil
}

func trixEncodePreparedBLXBlock(tokens []string, macros []RGBA, macroMap map[string]byte) ([]byte, error) {
	var buf bytes.Buffer
	if err := writeUvarint(&buf, uint64(len(macros))); err != nil {
		return nil, err
	}
	for _, px := range macros {
		buf.Write([]byte{px.R, px.G, px.B, px.A})
	}
	if err := trixWriteBLXTokens(&buf, tokens, macroMap); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func trixEncodeBLXBlock(pixels []RGBA, st encodeSettings) ([]byte, error) {
	tokens, macros, macroMap, _, err := trixPrepareBLXBlock(pixels, st)
	if err != nil {
		return nil, err
	}
	return trixEncodePreparedBLXBlock(tokens, macros, macroMap)
}

func trixBlockPixels(img *image.NRGBA, x0, y0, w, h int) []RGBA {
	pixels := make([]RGBA, 0, w*h)
	for y := 0; y < h; y++ {
		row := img.PixOffset(x0, y0+y)
		for x := 0; x < w; x++ {
			off := row + x*4
			pixels = append(pixels, RGBA{img.Pix[off], img.Pix[off+1], img.Pix[off+2], img.Pix[off+3]})
		}
	}
	return pixels
}

func uvarintLen(x uint64) int {
	var tmp [10]byte
	return binary.PutUvarint(tmp[:], x)
}
