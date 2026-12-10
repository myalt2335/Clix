package main

import (
	"bufio"
	"clix/archivecodec"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	vlixCodecV3 = "VLIX3"
	vlx3KeyQPOffset = -3
	vlx3BQPOffset   = 3
	vlx3BRefQPDelta    = -2
	vlx3DefaultQP      = 28
	vlx3DefaultBFrames = 3
	vlx3DefaultSearch  = 32
	vlx3ChromaQPOffset = 0
	vlx3DefaultKeyint = 250
	vlx3LookaheadDepth = 40
	vlx3ZstdLevel = 3
)

func init() {
	envF := func(k string) float64 { v, _ := strconv.ParseFloat(os.Getenv(k), 64); return v }
	archivecodec.VLIX3Tune(envF("VLX3_LAMBDA"), envF("VLX3_DZI"), envF("VLX3_DZP"), os.Getenv("VLX3_NORDOQ") == "", os.Getenv("VLX3_NOT4") == "")
	archivecodec.VLIX3TuneDeblock(int(envF("VLX3_DBA")), int(envF("VLX3_DBB")), int(envF("VLX3_DBT")))
	archivecodec.VLIX3SetCoarseRange(int(envF("VLX3_CRANGE")))
	archivecodec.VLIX3SetFinalRDOQ(os.Getenv("VLX3_ALLRDOQ") == "")
	archivecodec.VLIX3SetIntraMargin(envF("VLX3_IMARGIN"))
}

func vlx3Kind(ftype byte) int {
	switch ftype {
	case vlxFrameDelta:
		return archivecodec.VLIX3FrameP
	case vlxFrameB, vlxFrameBRef:
		return archivecodec.VLIX3FrameB
	}
	return archivecodec.VLIX3FrameKey
}

func vlx3IsRef(ftype byte) bool { return ftype != vlxFrameB }

func buildVLIX3Plan(total, keyInterval, bframes int, cuts, anchors []int) ([]vlix2FramePlan, []int) {
	if total <= 0 {
		return nil, nil
	}
	keyInterval = max(keyInterval, 1)
	bframes = max(bframes, 0)
	isKey := make([]bool, total)
	isRef := make([]bool, total)
	ci := 0
	for k := 0; k < total; {
		isKey[k], isRef[k] = true, true
		if k > 0 {
			isRef[k-1] = true
		}
		next := k + keyInterval
		for ci < len(cuts) && cuts[ci] <= k {
			ci++
		}
		if ci < len(cuts) && cuts[ci] < next {
			next = cuts[ci]
		}
		k = next
	}
	isRef[total-1] = true
	for _, a := range anchors {
		if a >= 0 && a < total {
			isRef[a] = true
		}
	}
	prev := 0
	for i := 1; i < total; i++ {
		if isRef[i] {
			for r := prev + bframes + 1; r < i; r += bframes + 1 {
				isRef[r] = true
			}
			prev = i
		}
	}
	plans := make([]vlix2FramePlan, total)
	var coding []int
	var span func(prev, next int)
	span = func(prev, next int) {
		if next-prev < 2 {
			return
		}
		if next-prev == 2 {
			b := prev + 1
			plans[b] = vlix2FramePlan{idx: b, ftype: vlxFrameB, refPrev: prev, refNext: next}
			coding = append(coding, b)
			return
		}
		m := (prev + next) / 2
		plans[m] = vlix2FramePlan{idx: m, ftype: vlxFrameBRef, refPrev: prev, refNext: next}
		coding = append(coding, m)
		span(prev, m)
		span(m, next)
	}
	prevRef := 0
	for i := 0; i < total; i++ {
		switch {
		case isKey[i]:
			plans[i] = vlix2FramePlan{idx: i, ftype: vlxFrameKey, refPrev: -1, refNext: -1}
			coding = append(coding, i)
		case isRef[i]:
			plans[i] = vlix2FramePlan{idx: i, ftype: vlxFrameDelta, refPrev: prevRef, refNext: prevRef}
			coding = append(coding, i)
			span(prevRef, i)
		default:
			continue
		}
		prevRef = i
	}
	return plans, coding
}

func vlx3ChromaSub(mode string) (int, int) {
	switch mode {
	case "422":
		return 2, 1
	case "420":
		return 2, 2
	}
	return 1, 1
}

func planeToU8(p []float64) []uint8 {
	out := make([]uint8, len(p))
	for i, v := range p {
		out[i] = uint8(math.Max(0, math.Min(255, math.Round(v))))
	}
	return out
}

type vlx3YUVSource struct {
	w, h  int
	color int
}

func probeVLIX3YUV(path, chromaMode string) *vlx3YUVSource {
	if chromaMode != "420" || os.Getenv("VLX3_RGBIN") != "" || !videoStreamIsOpaque(path) {
		return nil
	}
	ffprobePath, err := findTool("ffprobe")
	if err != nil || ffprobePath == "" {
		return nil
	}
	out, err := exec.Command(ffprobePath, "-v", "error", "-select_streams", "v:0",
		"-show_entries", "stream=width,height,color_space,color_range", "-of", "default=nw=1", path).Output()
	if err != nil {
		return nil
	}
	kv := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			kv[k] = v
		}
	}
	w, _ := strconv.Atoi(kv["width"])
	h, _ := strconv.Atoi(kv["height"])
	if w <= 0 || h <= 0 {
		return nil
	}
	full := kv["color_range"] == "pc" || kv["color_range"] == "jpeg"
	bt709 := kv["color_space"] == "bt709"
	src := &vlx3YUVSource{w: w, h: h}
	switch {
	case bt709 && full:
		src.color = archivecodec.VLIX3ColorBT709F
	case bt709:
		src.color = archivecodec.VLIX3ColorBT709
	case full:
		src.color = archivecodec.VLIX3ColorJFIF
	default:
		src.color = archivecodec.VLIX3ColorBT601
	}
	return src
}

func extractVLIX3YUV(path, outDir, ffmpegPath string) error {
	cmd := exec.Command(ffmpegPath, "-v", "error", "-i", path, "-vsync", "0",
		"-pix_fmt", "yuv420p", "-c:v", "rawvideo", "-f", "image2", filepath.Join(outDir, "frame_%06d.yuv"))
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ffmpeg failed: %w", err)
	}
	return nil
}

var vlx3MaxCompression bool

func encodeVLIX3(dirPath, outPath string, st encodeSettings, fps float64, keyInterval int, audio []byte, ffmpegPath string, chromaMode string, qp, searchRadius, bframes int, fast bool, yuv *vlx3YUVSource) error {
	defer vlx3StartProfile()()
	if keyInterval <= 0 {
		keyInterval = 1
	}
	keyOff, bOff, bRefDelta := vlx3KeyQPOffset, vlx3BQPOffset, vlx3BRefQPDelta
	if v := os.Getenv("VLX3_BREF"); v != "" {
		bRefDelta, _ = strconv.Atoi(v)
	}
	if v := os.Getenv("VLX3_KOFF"); v != "" {
		keyOff, _ = strconv.Atoi(v)
	}
	if v := os.Getenv("VLX3_BOFF"); v != "" {
		bOff, _ = strconv.Atoi(v)
	}
	frames, err := listFrameFiles(dirPath)
	if err != nil {
		return err
	}
	if len(frames) == 0 {
		return errors.New("no frames found")
	}
	vlixSt := st
	if vlixSt.mode == "safe" && vlixSt.roundStep == 2 {
		vlixSt.roundStep = 0
	}
	loadFrame := func(path string) (ycbcrPlanes, error) {
		raw, err := decodeImageFile(path, ffmpegPath)
		if err != nil {
			return ycbcrPlanes{}, err
		}
		img, err := prepareImageForEncoding(raw, vlixSt)
		if err != nil {
			return ycbcrPlanes{}, err
		}
		return buildYCbCrPlanes(img, chromaMode), nil
	}
	var width, height int
	if yuv != nil {
		width, height = yuv.w, yuv.h
	} else {
		first, err := loadFrame(frames[0])
		if err != nil {
			return err
		}
		width, height = first.w, first.h
	}
	alphaEnabled := false
	if !fast && yuv == nil {
		if alphaEnabled, err = detectFramesAlpha(frames, vlixSt, ffmpegPath); err != nil {
			return err
		}
	}
	subX, subY := vlx3ChromaSub(chromaMode)
	cfg := &archivecodec.VLIX3Config{Width: width, Height: height, SubX: subX, SubY: subY, Alpha: alphaEnabled, SearchRange: searchRadius}
	cfg.SliceRows, _ = strconv.Atoi(os.Getenv("VLX3_SLICE"))
	cfg.NoDeblock = os.Getenv("VLX3_NODB") != ""
	cfg.Fast = fast
	cfg.MaxCompression = vlx3MaxCompression
	if yuv != nil {
		cfg.Color = yuv.color
	}
	cfg.ChromaQPOffset = vlx3ChromaQPOffset
	if v := os.Getenv("VLX3_CQP"); v != "" {
		cfg.ChromaQPOffset, _ = strconv.Atoi(v)
	}

	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	enc, err := newZstdWriter(out, vlx3ZstdLevel)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(enc)
	header := []string{
		"VLIX " + vlixVersion,
		"CODEC=" + vlixCodecV3,
		"ENCODER=" + encoderVersion,
		fmt.Sprintf("WIDTH=%d", width),
		fmt.Sprintf("HEIGHT=%d", height),
		fmt.Sprintf("FPS=%.6g", fps),
		fmt.Sprintf("FRAMES=%d", len(frames)),
		fmt.Sprintf("KEY_INTERVAL=%d", keyInterval),
		fmt.Sprintf("BFRAMES=%d", bframes),
		"CHROMA=" + strings.ToUpper(chromaMode),
		fmt.Sprintf("ALPHA=%d", boolToInt(alphaEnabled)),
		fmt.Sprintf("QP=%d", qp),
		"COLOR=" + archivecodec.VLIX3ColorNames[cfg.Color],
	}
	if len(audio) > 0 {
		header = append(header, "AUDIO_CODEC=ALIX1", fmt.Sprintf("AUDIO_BYTES=%d", len(audio)))
	}
	for _, line := range append(header, "") {
		if _, err := bw.WriteString(line + "\n"); err != nil {
			return err
		}
	}

	load := func(idx int) (*archivecodec.VLIX3Frame, error) {
		if yuv != nil {
			return loadVLIX3YUV(cfg, frames[idx])
		}
		p, err := loadFrame(frames[idx])
		if err == nil && (p.w != width || p.h != height) {
			err = fmt.Errorf("frame size mismatch for %s (got %dx%d, expected %dx%d)", frames[idx], p.w, p.h, width, height)
		}
		if err != nil {
			return nil, err
		}
		var a []uint8
		if alphaEnabled {
			a = planeToU8(p.a)
		}
		return archivecodec.VLIX3FrameFromPlanes(cfg, planeToU8(p.y), planeToU8(p.cb), planeToU8(p.cr), a, p.cw, p.ch)
	}
	var cuts, anchors []int
	findCuts := keyInterval > 1 && os.Getenv("VLX3_NOCUT") == ""
	if findCuts || bframes > 0 {
		if cuts, anchors, err = vlx3Analyse(cfg, len(frames), bframes, findCuts, load); err != nil {
			return err
		}
	}
	plans, coding := buildVLIX3Plan(len(frames), keyInterval, bframes, cuts, anchors)
	if vlixStats != nil {
		archivecodec.VLIX3Stats = &archivecodec.VLIX3StatsT{}
	}
	var sizes [3]int64
	var counts [3]int
	type loaded struct {
		f   *archivecodec.VLIX3Frame
		err error
	}
	ahead := make([]chan loaded, len(coding))
	sem := make(chan struct{}, 4)
	for i := range ahead {
		ahead[i] = make(chan loaded, 1)
	}
	go func() {
		for step, idx := range coding {
			sem <- struct{}{}
			go func(step, idx int) {
				f, err := load(idx)
				ahead[step] <- loaded{f: f, err: err}
			}(step, idx)
		}
	}()
	laDepth := vlx3LookaheadDepth
	if v := os.Getenv("VLX3_LA"); v != "" {
		laDepth, _ = strconv.Atoi(v)
	}
	if v := os.Getenv("VLX3_MBTREE"); v != "" {
		archivecodec.VLIX3MBTreeStrength, _ = strconv.ParseFloat(v, 64)
	}
	var la *archivecodec.VLIX3Lookahead
	if laDepth > 0 {
		la = archivecodec.NewVLIX3Lookahead(cfg)
	}
	jobs := make([]*archivecodec.VLIX3Enc, len(coding))
	var sim archivecodec.VLIX3Refs
	stepOf := map[*archivecodec.VLIX3Frame]int{}
	placeholders := make([]*archivecodec.VLIX3Frame, len(coding))
	lastUse := make([]int, len(coding))
	var live []int
	var lastOfKind [3]*archivecodec.VLIX3Enc
	mbs := ((cfg.Width + 15) / 16) * ((cfg.Height + 15) / 16)
	maxInFlight := max(3, min(8, 8*8160/max(1, mbs)))
	if v, err := strconv.Atoi(os.Getenv("VLX3_INFLIGHT")); err == nil && v > 0 {
		maxInFlight = v
	}
	var rc *vlx3RateControl
	if vlx3TargetKbps > 0 {
		rc = newVlx3RateControl(len(coding), vlx3TargetKbps*1000/fps, qp)
		fmt.Printf("[*] VLIX3 rate control: %.0f kbit/s video, QP %d or higher\n", vlx3TargetKbps, qp)
	}
	written := 0
	writeNext := func() error {
		payload, _, err := jobs[written].Wait()
		if err != nil {
			return err
		}
		plan := plans[coding[written]]
		kind := vlx3Kind(plan.ftype)
		if err := bw.WriteByte(plan.ftype); err != nil {
			return err
		}
		writeUvarint(bw, uint64(plan.idx))
		if kind != archivecodec.VLIX3FrameKey {
			writeUvarint(bw, uint64(plan.refPrev))
			writeUvarint(bw, uint64(plan.refNext))
		}
		writeUvarint(bw, uint64(len(payload)))
		if _, err := bw.Write(payload); err != nil {
			return err
		}
		if rc != nil {
			rc.bits[written] = float64(8 * len(payload))
		}
		sizes[kind] += int64(len(payload))
		counts[kind]++
		written++
		keep := live[:0]
		for _, d := range live {
			if d < written && lastUse[d] < written && !sim.Holds(placeholders[d]) {
				jobs[d] = nil
			} else {
				keep = append(keep, d)
			}
		}
		live = keep
		printProgress(written, len(frames))
		return nil
	}
	srcs := make([]*archivecodec.VLIX3Frame, len(coding))
	for t := 0; t < len(coding)+laDepth; t++ {
		if t < len(coding) {
			ld := <-ahead[t]
			<-sem
			if ld.err != nil {
				return ld.err
			}
			srcs[t] = ld.f
			if la != nil {
				plan := plans[coding[t]]
				la.Add(coding[t], vlx3Kind(plan.ftype), plan.refPrev, plan.refNext, vlx3IsRef(plan.ftype), ld.f)
			}
		}
		step := t - laDepth
		if step < 0 || step >= len(coding) {
			continue
		}
		idx := coding[step]
		src := srcs[step]
		srcs[step] = nil
		var offsets []int8
		if la != nil {
			offsets = la.Offsets(idx, 0)
		}
		plan := plans[idx]
		kind := vlx3Kind(plan.ftype)
		base := qp
		if rc != nil {
			base = rc.qp(step + 1 - maxInFlight)
			rc.base[step] = base
		}
		fqp := base
		switch kind {
		case archivecodec.VLIX3FrameKey:
			fqp += keyOff
		case archivecodec.VLIX3FrameB:
			fqp += bOff
			if plan.ftype == vlxFrameBRef {
				fqp += bRefDelta
			}
		}
		ph0, ph1, err := sim.For(kind, plan.idx, plan.refPrev, plan.refNext)
		if err != nil {
			return err
		}
		refs0 := make([]*archivecodec.VLIX3Frame, len(ph0))
		for i, f := range ph0 {
			refs0[i] = jobs[stepOf[f]].Out()
			lastUse[stepOf[f]] = step
		}
		var ref1 *archivecodec.VLIX3Frame
		if ph1 != nil {
			ref1 = jobs[stepOf[ph1]].Out()
			lastUse[stepOf[ph1]] = step
		}
		if kind == archivecodec.VLIX3FrameKey {
			lastOfKind = [3]*archivecodec.VLIX3Enc{}
		}
		isRef := vlx3IsRef(plan.ftype)
		jobs[step] = archivecodec.StartVLIX3Frame(cfg, kind, fqp, src, refs0, ref1, offsets, lastOfKind[kind], isRef)
		lastOfKind[kind] = jobs[step]
		placeholder := &archivecodec.VLIX3Frame{}
		stepOf[placeholder] = step
		placeholders[step] = placeholder
		lastUse[step] = step
		live = append(live, step)
		sim.Push(kind, plan.idx, placeholder, isRef)
		for step+1-written >= maxInFlight {
			if err := writeNext(); err != nil {
				return err
			}
		}
	}
	for written < len(coding) {
		if err := writeNext(); err != nil {
			return err
		}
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
	if vlixStats != nil {
		names := [3]string{"key", "P", "B"}
		for k := range sizes {
			if counts[k] > 0 {
				fmt.Printf("[*] VLIX3 %s frames: %d, %.1f KB total, %.1f KB avg\n", names[k], counts[k], float64(sizes[k])/1024, float64(sizes[k])/1024/float64(counts[k]))
				st := archivecodec.VLIX3Stats
				b := st.Bits[k]
				fmt.Printf("      est KB: header %.1f  Y %.1f  chroma %.1f  alpha %.1f  intra-modes %.1f\n", b[0]/8192, b[1]/8192, b[2]/8192, b[3]/8192, b[4]/8192)
				m := st.MBs[k]
				fmt.Printf("      MBs: skip %d  fwd %d  bwd %d  bi %d  intra %d\n", m[0], m[1], m[2], m[3], m[4])
				fmt.Printf("      coded 8x8: Y %d/%d  chroma %d/%d\n", st.Coded[k][0], st.Blocks[k][0], st.Coded[k][1], st.Blocks[k][1])
			}
		}
	}
	return out.Sync()
}

var (
	vlx3SceneCut    = 0.875
	vlx3MinSceneGap = 12
)

func vlx3Analyse(cfg *archivecodec.VLIX3Config, n, bframes int, findCuts bool, load func(int) (*archivecodec.VLIX3Frame, error)) (cuts, anchors []int, err error) {
	if v := os.Getenv("VLX3_SCENECUT"); v != "" {
		vlx3SceneCut, _ = strconv.ParseFloat(v, 64)
	}
	if v := os.Getenv("VLX3_BW"); v != "" {
		archivecodec.VLIX3BCostWeight, _ = strconv.ParseFloat(v, 64)
	}
	debug := os.Getenv("VLX3_CUTDEBUG") != ""
	adaptive := bframes > 0 && os.Getenv("VLX3_NOBADAPT") == ""
	type res struct {
		f   *archivecodec.VLIX3Frame
		err error
	}
	ch := make([]chan res, n)
	for i := range ch {
		ch[i] = make(chan res, 1)
	}
	sem := make(chan struct{}, 8)
	go func() {
		for i := 0; i < n; i++ {
			sem <- struct{}{}
			go func(i int) {
				f, err := load(i)
				ch[i] <- res{f, err}
			}(i)
		}
	}()
	an := archivecodec.NewVLIX3FrameAnalyser(cfg)
	window := 3 * (bframes + 1)
	from := 0
	last := 0
	for i := 0; i < n; i++ {
		r := <-ch[i]
		<-sem
		if r.err != nil {
			for j := i + 1; j < n; j++ {
				<-ch[j]
				<-sem
			}
			return nil, nil, r.err
		}
		ratio := an.Add(r.f)
		if debug {
			fmt.Printf("scene %d %.3f\n", i, ratio)
		}
		if findCuts && i > 0 && ratio > vlx3SceneCut && i-last >= vlx3MinSceneGap {
			cuts = append(cuts, i)
			last = i
		}
		for adaptive && from < n-1 {
			cut := -1
			if len(cuts) > 0 && cuts[len(cuts)-1] > from {
				cut = cuts[len(cuts)-1]
			}
			var end int
			closed := true
			switch {
			case cut >= 0:
				end = cut - 1
			case i == n-1:
				end = n - 1
			case i >= from+window:
				end, closed = from+window, false
			}
			if end == 0 && !(cut >= 0 || i == n-1) {
				break
			}
			if end > from {
				refs := an.Decide(from, end, bframes)
				if !closed {
					refs = refs[:1]
				}
				anchors = append(anchors, refs...)
				from = refs[len(refs)-1]
			}
			if cut >= 0 && from >= cut-1 {
				from = cut
			}
			an.Forget(from)
		}
		if !adaptive {
			an.Forget(i)
		}
	}
	if len(cuts) > 0 {
		fmt.Printf("[*] Scene cuts (keyframes): %v\n", cuts)
	}
	if debug {
		fmt.Printf("references: %v\n", anchors)
	}
	return cuts, anchors, nil
}

func loadVLIX3YUV(cfg *archivecodec.VLIX3Config, path string) (*archivecodec.VLIX3Frame, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	w, h := cfg.Width, cfg.Height
	cw, ch := (w+1)/2, (h+1)/2
	if len(data) != w*h+2*cw*ch {
		return nil, fmt.Errorf("%s: %d bytes, expected %d for %dx%d 4:2:0", path, len(data), w*h+2*cw*ch, w, h)
	}
	return archivecodec.VLIX3FrameFromPlanes(cfg, data[:w*h], data[w*h:w*h+cw*ch], data[w*h+cw*ch:], nil, cw, ch)
}

type vlx3Header struct {
	cfg            archivecodec.VLIX3Config
	chromaMode     string
	framesExpected int
	audioBytes     int
}

func vlx3ParseColor(v string) int {
	for i, n := range archivecodec.VLIX3ColorNames {
		if strings.EqualFold(v, n) {
			return i
		}
	}
	return archivecodec.VLIX3ColorJFIF
}

func parseVLIX3Header(kv map[string]string) (vlx3Header, error) {
	var h vlx3Header
	atoi := func(k string) int { v, _ := strconv.Atoi(kv[k]); return v }
	h.cfg.Width, h.cfg.Height = atoi("WIDTH"), atoi("HEIGHT")
	h.framesExpected = atoi("FRAMES")
	h.audioBytes = atoi("AUDIO_BYTES")
	mode, err := resolveChromaMode(strings.ToLower(kv["CHROMA"]))
	if err != nil {
		return h, err
	}
	h.chromaMode = mode
	h.cfg.SubX, h.cfg.SubY = vlx3ChromaSub(mode)
	h.cfg.Alpha = kv["ALPHA"] == "1"
	h.cfg.Color = vlx3ParseColor(kv["COLOR"])
	if h.cfg.Width <= 0 || h.cfg.Height <= 0 {
		return h, errors.New("invalid VLIX header (WIDTH/HEIGHT)")
	}
	return h, nil
}

func decodeVLIX3(br *bufio.Reader, outDir string, h vlx3Header) ([]byte, error) {
	cfg := &h.cfg
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	var refs archivecodec.VLIX3Refs
	state := archivecodec.NewVLIX3State()
	maxPayload := uint64(16*cfg.Width*cfg.Height) + 1<<20
	n := 0
	early := func() ([]byte, error) {
		fmt.Fprintf(os.Stderr, "[!] VLIX3 file ends early after %d of %d frames (incomplete encode?)\n", n, h.framesExpected)
		return nil, nil
	}
	for h.framesExpected <= 0 || n < h.framesExpected {
		ftype, err := br.ReadByte()
		if err == io.EOF && h.framesExpected <= 0 {
			break
		}
		if err != nil {
			return early()
		}
		if ftype != vlxFrameKey && ftype != vlxFrameDelta && ftype != vlxFrameB && ftype != vlxFrameBRef {
			return nil, fmt.Errorf("unknown frame type 0x%X", ftype)
		}
		kind := vlx3Kind(ftype)
		idx, err := binary.ReadUvarint(br)
		if err != nil {
			return early()
		}
		var prev, next uint64
		if kind != archivecodec.VLIX3FrameKey {
			var err1, err2 error
			prev, err1 = binary.ReadUvarint(br)
			next, err2 = binary.ReadUvarint(br)
			if err1 != nil || err2 != nil {
				return early()
			}
		}
		refs0, ref1, err := refs.For(kind, int(idx), int(prev), int(next))
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", idx, err)
		}
		size, err := binary.ReadUvarint(br)
		if err != nil {
			return early()
		}
		if err := vlxCheckByteLen(size, maxPayload); err != nil {
			return nil, err
		}
		payload := make([]byte, size)
		if _, err := io.ReadFull(br, payload); err != nil {
			return early()
		}
		f, err := archivecodec.DecodeVLIX3Frame(cfg, state, kind, payload, refs0, ref1)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", idx, err)
		}
		refs.Push(kind, int(idx), f, vlx3IsRef(ftype))
		if os.Getenv("VLX3_YUVOUT") != "" {
			var raw []byte
			for p := 0; p < 3; p++ {
				raw = append(raw, f.Tight(cfg, p)...)
			}
			if err := os.WriteFile(filepath.Join(outDir, fmt.Sprintf("frame_%06d.yuv", idx)), raw, 0o644); err != nil {
				return nil, err
			}
		} else if err := writeVLIX3PNG(outDir, int(idx), cfg, h.chromaMode, f); err != nil {
			return nil, err
		}
		n++
	}
	if h.audioBytes > 0 {
		buf := make([]byte, h.audioBytes)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	return nil, nil
}

func writeVLIX3PNG(outDir string, idx int, cfg *archivecodec.VLIX3Config, mode string, f *archivecodec.VLIX3Frame) error {
	img := image.NewNRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	archivecodec.VLIX3ToRGBA(cfg, f, img.Pix, img.Stride, false)
	w, err := os.Create(filepath.Join(outDir, fmt.Sprintf("frame_%06d.png", idx)))
	if err != nil {
		return err
	}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(w, img); err != nil {
		w.Close()
		return err
	}
	return w.Close()
}

var vlx3TargetKbps float64

type vlx3RateControl struct {
	perFrame float64
	minQP    int
	base     []int
	bits     []float64
}

func newVlx3RateControl(n int, perFrame float64, minQP int) *vlx3RateControl {
	return &vlx3RateControl{perFrame: perFrame, minQP: minQP, base: make([]int, n), bits: make([]float64, n)}
}

func (rc *vlx3RateControl) qp(known int) int {
	if known <= 0 {
		return max(rc.minQP, 30)
	}
	const ref = 30.0
	var c, t, actual float64
	w := 1.0
	for i := known - 1; i >= 0; i-- {
		c += w * rc.bits[i] * math.Pow(2, (float64(rc.base[i])-ref)/6)
		t += w * rc.perFrame
		w *= 0.993
		actual += rc.bits[i]
	}
	q := ref + 6*math.Log2(max(c, 1)/t)
	q += 3 * math.Log2(max(actual, 1)/(float64(known)*rc.perFrame))
	return max(rc.minQP, min(51, int(math.Round(q))))
}
