package main

import (
	"fmt"
	"math"
	"strings"
)

func clixScoringHeader(st encodeSettings, w, h, level int) (string, string) {
	prefix := fmt.Sprintf("CLIX %s\nRES=%dx%d\nMODE=%s\n", clixVersion, w, h, st.mode)
	if st.noTransparency {
		prefix += "NT\n"
	}
	flags := []string{}
	if st.enableTokenRLE {
		flags = append(flags, "RLE")
	}
	if st.enableSequenceRLE {
		flags = append(flags, "SEQ")
	}
	if len(flags) == 0 {
		flags = append(flags, "NONE")
	}
	if encoding := strings.Join(flags, "+"); encoding != "RLE+SEQ" {
		prefix += "ENCODING=" + encoding + "\n"
	}
	def := clixDefaultsForMode(st.mode)
	suffix := ""
	if st.roundStep != def.roundStep {
		suffix += fmt.Sprintf("ROUND_STEP=%d\n", st.roundStep)
	}
	if st.deltaSnapThreshold != def.deltaSnapThreshold {
		suffix += fmt.Sprintf("DELTA_SNAP_THRESHOLD=%d\n", st.deltaSnapThreshold)
	}
	if st.paletteSize != def.paletteSize {
		suffix += fmt.Sprintf("PALETTE_SIZE=%d\n", st.paletteSize)
	}
	if st.paletteDither != def.paletteDither {
		suffix += fmt.Sprintf("PALETTE_DITHER=%d\n", boolTo01(st.paletteDither))
	}
	if st.blockSize != def.blockSize {
		suffix += fmt.Sprintf("BLOCK_SIZE=%d\n", st.blockSize)
	}
	if math.Abs(st.blockVarThreshold-def.blockVarThreshold) > 1e-9 {
		suffix += fmt.Sprintf("BLOCK_VAR_THRESHOLD=%g\n", st.blockVarThreshold)
	}
	if level != 22 {
		suffix += fmt.Sprintf("ZSTD_LEVEL=%d\n", level)
	}
	return prefix, suffix
}

func encodeCLIX(imagePath, clixPath string, st encodeSettings, ffmpegPath string) error {
	if st.clixCodec == "" {
		st.clixCodec = "auto"
	}
	if st.clixCodec != "auto" && st.clixCodec != "legacy" {
		return fmt.Errorf("CLIX is textual; use --binary=true --blix-codec for binary candidates")
	}
	return encodeCLIXLegacy(imagePath, clixPath, st, ffmpegPath)
}
