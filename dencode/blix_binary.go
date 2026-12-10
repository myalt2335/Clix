package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"clix/archivecodec"
)

type blixBinaryCandidate struct {
	name    string
	options archivecodec.ImageOptions
}

func blixBinaryCandidates(codec string, fast bool) []blixBinaryCandidate {
	var out []blixBinaryCandidate
	if codec == "auto" || codec == "residual" {
		for _, green := range []bool{false, true} {
			for _, predictor := range []int{-1, -2, 4, 5, 0} {
				if fast && predictor != -1 {
					continue
				}
				out = append(out, blixBinaryCandidate{fmt.Sprintf("residual-green%t-predict%d", green, predictor), archivecodec.ImageOptions{Green: green, Predictor: predictor}})
			}
		}
	}
	if codec == "auto" || codec == "palette" {
		for _, tile := range []int{16, 32, 64} {
			if fast && tile != 32 {
				continue
			}
			out = append(out, blixBinaryCandidate{fmt.Sprintf("palette-%d", tile), archivecodec.ImageOptions{Kind: 1, Green: true, Tile: tile}})
		}
	}
	if codec == "auto" || codec == "dictionary" {
		for _, green := range []bool{false, true} {
			if fast && !green {
				continue
			}
			out = append(out, blixBinaryCandidate{fmt.Sprintf("dictionary-green%t", green), archivecodec.ImageOptions{Kind: 2, Green: green}})
		}
	}
	return out
}

func compressImageCandidate(raw []byte, st encodeSettings, name string) ([]byte, error) {
	if st.zpaqMethod != "" {
		return zpaqCompressLimited(raw, st.zpaqMethod, filepath.Base(name)+".raw")
	}
	var b bytes.Buffer
	z, err := newZstdWriter(&b, clampInt(st.zstdLevel, 1, 22))
	if err != nil {
		return nil, err
	}
	if _, err = z.Write(raw); err != nil {
		z.Close()
		return nil, err
	}
	if err = z.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func encodeBLIX(imagePath, blixPath string, st encodeSettings, ffmpegPath string) error {
	codec := st.blixCodec
	if codec == "" {
		codec = "auto"
	}
	if codec != "legacy" && codec != "auto" && codec != "residual" && codec != "palette" && codec != "dictionary" {
		return fmt.Errorf("invalid BLIX codec %q", codec)
	}
	zpaqMethod := st.zpaqMethod
	st.zpaqMethod = ""
	zpaqAll := zpaqMethod != "" && (st.zpaqScoreAll || st.zpaqScoreAuto)
	finish := func(best, bestRaw []byte) error {
		if zpaqMethod != "" {
			if bestRaw == nil {
				raw, err := decodeCLIXContainer(best)
				if err != nil {
					return err
				}
				bestRaw = raw
			}
			packed, err := zpaqCompressLimited(bestRaw, zpaqMethod, filepath.Base(blixPath)+".raw")
			if err != nil {
				return err
			}
			best = packed
		}
		return os.WriteFile(blixPath, best, 0644)
	}
	var best, bestRaw []byte
	if codec == "auto" || codec == "legacy" {
		if err := encodeBLIXLegacy(imagePath, blixPath, st, ffmpegPath); err != nil {
			return err
		}
		var err error
		best, err = os.ReadFile(blixPath)
		if err != nil {
			return err
		}
		if codec == "legacy" {
			return finish(best, nil)
		}
		if candLogEnabled() {
			if raw, err := decodeCLIXContainer(best); err == nil {
				candLog("blix", "legacy", raw, clampInt(st.zstdLevel, 1, 22))
			}
		}
		if zpaqAll {
			raw, err := decodeCLIXContainer(best)
			if err != nil {
				return err
			}
			if best, err = zpaqCompressLimited(raw, zpaqMethod, filepath.Base(blixPath)+".raw"); err != nil {
				return err
			}
		}
	}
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
	if st.deltaSnapThreshold > 0 {
		pixels := imageToPixels(img)
		snapPixelRows(pixels, img.Bounds().Dx(), st.deltaSnapThreshold)
		for i, p := range pixels {
			copy(img.Pix[i*4:i*4+4], []byte{p.R, p.G, p.B, p.A})
		}
	}
	candidates := blixBinaryCandidates(codec, !st.enableSequenceRLE)
	var (
		mu       sync.Mutex
		firstErr error
		bestIdx  = len(candidates)
	)
	if best == nil {
		bestIdx = len(candidates) + 1
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, max(1, runtime.GOMAXPROCS(0)))
	for i, candidate := range candidates {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, cand blixBinaryCandidate) {
			defer wg.Done()
			defer func() { <-sem }()
			raw, err := archivecodec.EncodeBinaryImage(img, st.mode, cand.options)
			if err == nil && candLogEnabled() {
				candLog("blix", cand.name, raw, clampInt(st.zstdLevel, 1, 22))
			}
			var packed []byte
			if err == nil {
				if zpaqAll {
					packed, err = zpaqCompressLimited(raw, zpaqMethod, filepath.Base(blixPath)+".raw")
				} else {
					packed, err = compressImageCandidate(raw, st, blixPath)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			better := best == nil || len(packed) < len(best) ||
				(len(packed) == len(best) && idx < bestIdx && bestIdx < len(candidates))
			if !better {
				return
			}
			best, bestIdx = packed, idx
			bestRaw = nil
			if zpaqMethod != "" && !zpaqAll {
				bestRaw = raw
			}
		}(i, candidate)
	}
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	if zpaqAll {
		return os.WriteFile(blixPath, best, 0644)
	}
	return finish(best, bestRaw)
}
