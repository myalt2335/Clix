package main

import (
	"fmt"
	"io"
	"os"
	"sync/atomic"

	"github.com/klauspost/compress/zstd"
)

var vlixStats *vlix2Stats

const (
	vlixStatKey = iota
	vlixStatP
	vlixStatB
)

const (
	vlixCoeffKey = iota
	vlixCoeffRes
)

type vlix2CoeffStats struct {
	blocks, skipped, nonzeroAC atomic.Int64
	skipBits, dcBits, acBits   atomic.Int64
	zeroRunBits, acValueBits   atomic.Int64
	deadZoneZeroed, rdoZeroed  atomic.Int64
}

type vlix2Stats struct {
	frames                [3]atomic.Int64
	planeBits             [3][4]atomic.Int64
	mvModeBits, mvVecBits [3]atomic.Int64
	mvModes               [3][4]atomic.Int64
	mvZero                [3]atomic.Int64
	coeff                 [2]vlix2CoeffStats
	rawBytes              atomic.Int64
	audioBytes            int64

	mvStream    [3][]byte
	coeffStream [3][]byte
}

func vlixZstdSize(b []byte, level int) int64 {
	if len(b) == 0 {
		return 0
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.EncoderLevelFromZstd(level)))
	if err != nil {
		return -1
	}
	defer enc.Close()
	return int64(len(enc.EncodeAll(b, nil)))
}

type countingWriter struct {
	w io.Writer
	n *atomic.Int64
}

func (c countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n.Add(int64(n))
	return n, err
}

func (w *bitWriter) bitLen() int64 { return int64(len(w.buf))*8 + int64(w.nbits) }

func printVLIX2Stats(s *vlix2Stats, outPath string, width, height, level int) {
	fileSize := int64(-1)
	if fi, err := os.Stat(outPath); err == nil {
		fileSize = fi.Size()
	}
	raw := s.rawBytes.Load()
	names := [3]string{"key", "P", "B"}
	planes := [4]string{"Y", "Cb", "Cr", "A"}
	pct := func(part, whole int64) float64 {
		if whole <= 0 {
			return 0
		}
		return 100 * float64(part) / float64(whole)
	}
	kb := func(bits int64) string { return fmt.Sprintf("%10.1f KB", float64(bits)/8/1024) }

	var sectionBits int64
	out := os.Stderr
	fmt.Fprintf(out, "\n==== VLIX2 bit breakdown (%dx%d) ====\n", width, height)
	fmt.Fprintf(out, "file on disk: %.1f KB   pre-zstd stream: %.1f KB   zstd saved: %.1f%%\n",
		float64(fileSize)/1024, float64(raw)/1024, 100-pct(fileSize, raw))
	fmt.Fprintln(out, "(percentages below are of the pre-zstd stream)")
	for ft := 0; ft < 3; ft++ {
		n := s.frames[ft].Load()
		if n == 0 {
			continue
		}
		var ftBits int64
		for p := 0; p < 4; p++ {
			ftBits += s.planeBits[ft][p].Load()
		}
		ftBits += s.mvModeBits[ft].Load() + s.mvVecBits[ft].Load()
		sectionBits += ftBits
		fmt.Fprintf(out, "\n%s frames: %d   total %s (%.1f%%)   avg %.1f KB/frame\n",
			names[ft], n, kb(ftBits), pct(ftBits, raw*8), float64(ftBits)/8/1024/float64(n))
		fmt.Fprintf(out, "  after zstd (section alone): coeffs %.1f KB", float64(vlixZstdSize(s.coeffStream[ft], level))/1024)
		if ft != vlixStatKey {
			fmt.Fprintf(out, ", MVs %.1f KB", float64(vlixZstdSize(s.mvStream[ft], level))/1024)
		}
		fmt.Fprintln(out)
		for p := 0; p < 4; p++ {
			if b := s.planeBits[ft][p].Load(); b > 0 {
				fmt.Fprintf(out, "  coeff %-3s %s (%.1f%%)\n", planes[p], kb(b), pct(b, raw*8))
			}
		}
		if ft != vlixStatKey {
			mb, vb := s.mvModeBits[ft].Load(), s.mvVecBits[ft].Load()
			fmt.Fprintf(out, "  MV modes  %s (%.1f%%)\n", kb(mb), pct(mb, raw*8))
			fmt.Fprintf(out, "  MV values %s (%.1f%%)\n", kb(vb), pct(vb, raw*8))
			var total int64
			for m := 0; m < 4; m++ {
				total += s.mvModes[ft][m].Load()
			}
			fmt.Fprintf(out, "  block modes: 0=%d 1(prev)=%d 2(next)=%d 3(bi)=%d   zero-MV blocks: %.1f%%\n",
				s.mvModes[ft][0].Load(), s.mvModes[ft][1].Load(), s.mvModes[ft][2].Load(), s.mvModes[ft][3].Load(),
				pct(s.mvZero[ft].Load(), total))
		}
	}
	audioBits := s.audioBytes * 8
	other := raw*8 - sectionBits - audioBits
	fmt.Fprintf(out, "\naudio            %s (%.1f%%)\n", kb(audioBits), pct(audioBits, raw*8))
	fmt.Fprintf(out, "headers/framing  %s (%.1f%%)\n", kb(other), pct(other, raw*8))

	for kind, label := range []string{"keyframe coefficients", "residual coefficients"} {
		c := &s.coeff[kind]
		blocks := c.blocks.Load()
		if blocks == 0 {
			continue
		}
		coded := blocks - c.skipped.Load()
		all := c.skipBits.Load() + c.dcBits.Load() + c.acBits.Load()
		fmt.Fprintf(out, "\n%s: %d blocks, %.1f%% skipped, %.2f nonzero AC per coded block\n",
			label, blocks, pct(c.skipped.Load(), blocks), float64(c.nonzeroAC.Load())/float64(max(coded, 1)))
		fmt.Fprintf(out, "  skip flags %s (%.1f%%)\n", kb(c.skipBits.Load()), pct(c.skipBits.Load(), all))
		fmt.Fprintf(out, "  DC         %s (%.1f%%)\n", kb(c.dcBits.Load()), pct(c.dcBits.Load(), all))
		fmt.Fprintf(out, "  AC         %s (%.1f%%)  [zero runs %.1f%%, values %.1f%%]\n", kb(c.acBits.Load()), pct(c.acBits.Load(), all),
			pct(c.zeroRunBits.Load(), c.acBits.Load()), pct(c.acValueBits.Load(), c.acBits.Load()))
		if kind == vlixCoeffRes {
			fmt.Fprintf(out, "  zeroed by dead-zone: %d coeffs, by +-1 RDO: %d coeffs\n", c.deadZoneZeroed.Load(), c.rdoZeroed.Load())
		}
	}
	fmt.Fprintln(out)
}
