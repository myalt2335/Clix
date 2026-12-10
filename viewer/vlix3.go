package main

import (
	"bufio"
	"clix/archivecodec"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"time"
)

func vlx3ConfigFromHeader(hdr vlixHeader) (*archivecodec.VLIX3Config, error) {
	cfg := &archivecodec.VLIX3Config{Width: hdr.width, Height: hdr.height, SubX: 1, SubY: 1, Alpha: hdr.alphaEnabled}
	for i, n := range archivecodec.VLIX3ColorNames {
		if hdr.color == n {
			cfg.Color = i
		}
	}
	switch hdr.chromaMode {
	case "444":
	case "422":
		cfg.SubX = 2
	case "420":
		cfg.SubX, cfg.SubY = 2, 2
	default:
		return nil, fmt.Errorf("invalid VLIX chroma mode: %s", hdr.chromaMode)
	}
	if hdr.width <= 0 || hdr.height <= 0 {
		return nil, errors.New("invalid VLIX header (WIDTH/HEIGHT)")
	}
	return cfg, nil
}

func vlx3ToRGBA(cfg *archivecodec.VLIX3Config, f *archivecodec.VLIX3Frame) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	archivecodec.VLIX3ToRGBA(cfg, f, img.Pix, img.Stride, true)
	return img
}

func vlx3ReadRecord(br *bufio.Reader, maxPayload uint64) (kind, idx, prev, next int, isRef bool, payload []byte, ok bool, err error) {
	ftype, err := br.ReadByte()
	if err == io.EOF {
		return 0, 0, 0, 0, false, nil, false, nil
	}
	if err != nil {
		return
	}
	switch ftype {
	case vlxFrameKey:
		kind = archivecodec.VLIX3FrameKey
	case vlxFrameDelta:
		kind = archivecodec.VLIX3FrameP
	case vlxFrameB, vlxFrameBRef:
		kind = archivecodec.VLIX3FrameB
	default:
		err = fmt.Errorf("unknown frame type 0x%X", ftype)
		return
	}
	u, err := binary.ReadUvarint(br)
	if err != nil {
		return
	}
	idx = int(u)
	if kind != archivecodec.VLIX3FrameKey {
		var p, q uint64
		if p, err = binary.ReadUvarint(br); err != nil {
			return
		}
		if q, err = binary.ReadUvarint(br); err != nil {
			return
		}
		prev, next = int(p), int(q)
	}
	size, err := binary.ReadUvarint(br)
	if err != nil {
		return
	}
	if err = vlxCheckByteLen(size, maxPayload); err != nil {
		return
	}
	payload = make([]byte, size)
	if _, err = io.ReadFull(br, payload); err != nil {
		return
	}
	return kind, idx, prev, next, ftype != vlxFrameB, payload, true, nil
}

func decodeVlixV3Stream(br *bufio.Reader, hdr vlixHeader, onFrame func(int, image.Image) error) ([]byte, error) {
	cfg, err := vlx3ConfigFromHeader(hdr)
	if err != nil {
		return nil, err
	}
	var refs archivecodec.VLIX3Refs
	state := archivecodec.NewVLIX3State()
	maxPayload := uint64(16*cfg.Width*cfg.Height) + 1<<20
	n := 0
	for hdr.framesExpected <= 0 || n < hdr.framesExpected {
		kind, idx, prev, next, isRef, payload, ok, err := vlx3ReadRecord(br, maxPayload)
		if err != nil || !ok {
			if err != nil || hdr.framesExpected > 0 {
				fmt.Fprintf(os.Stderr, "[!] VLIX3 file ends early after %d of %d frames (incomplete encode?); playing what is there\n", n, hdr.framesExpected)
				return nil, nil
			}
			break
		}
		refs0, ref1, err := refs.For(kind, idx, prev, next)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", idx, err)
		}
		f, err := archivecodec.DecodeVLIX3Frame(cfg, state, kind, payload, refs0, ref1)
		if err != nil {
			return nil, fmt.Errorf("frame %d: %w", idx, err)
		}
		refs.Push(kind, idx, f, isRef)
		if err := onFrame(idx, vlx3ToRGBA(cfg, f)); err != nil {
			return nil, err
		}
		n++
	}
	if hdr.audioBytes > 0 {
		buf := make([]byte, hdr.audioBytes)
		if _, err := io.ReadFull(br, buf); err != nil {
			return nil, err
		}
		return buf, nil
	}
	return nil, nil
}

func decodeVlixV3(br *bufio.Reader, hdr vlixHeader) ([]image.Image, float64, []byte, error) {
	byIdx := map[int]image.Image{}
	maxIdx := -1
	audio, err := decodeVlixV3Stream(br, hdr, func(idx int, img image.Image) error {
		byIdx[idx] = img
		maxIdx = max(maxIdx, idx)
		return nil
	})
	if err != nil {
		return nil, 0, nil, err
	}
	if maxIdx < 0 {
		return nil, 0, nil, errors.New("no frames decoded")
	}
	var frames []image.Image
	for i := 0; i <= maxIdx; i++ {
		img, ok := byIdx[i]
		if !ok {
			break
		}
		frames = append(frames, img)
	}
	if len(frames) == 0 {
		return nil, 0, nil, errors.New("missing frame 0")
	}
	fps := hdr.fps
	if fps <= 0 {
		fps = 30
	}
	return frames, fps, audio, nil
}

func decodeVlixV3AudioOnly(path string) ([]byte, int, error) {
	vs, err := openVlixStream(path)
	if err != nil {
		return nil, 0, err
	}
	defer vs.Close()
	hdr := vs.hdr
	if hdr.audioBytes <= 0 {
		return nil, 0, nil
	}
	br := vs.br
	for n := 0; hdr.framesExpected <= 0 || n < hdr.framesExpected; n++ {
		ftype, err := br.ReadByte()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, err
		}
		fields := 2
		if ftype != vlxFrameKey {
			fields = 4
		}
		var size uint64
		for i := 0; i < fields; i++ {
			if size, err = binary.ReadUvarint(br); err != nil {
				return nil, 0, err
			}
		}
		if err := discardReaderBytes(br, size); err != nil {
			return nil, 0, err
		}
	}
	blob := make([]byte, hdr.audioBytes)
	if _, err := io.ReadFull(br, blob); err != nil {
		return nil, 0, err
	}
	decoded, err := decodeALIXContainer(blob)
	if err != nil {
		return nil, 0, err
	}
	pcm, sampleRate, _, err := decodeALIXBinary(decoded)
	if err != nil {
		return nil, 0, err
	}
	return pcm, sampleRate, nil
}

func startVlixV3StreamWorkers(path string, hdr vlixHeader, decodeAudio bool) (<-chan streamFrame, <-chan streamAudio, <-chan error, error) {
	vs, err := openVlixStream(path)
	if err != nil {
		return nil, nil, nil, err
	}
	frameChan := make(chan streamFrame, 8)
	audioChan := make(chan streamAudio, 1)
	errChan := make(chan error, 1)
	if decodeAudio && hdr.audioBytes > 0 {
		go func() {
			defer close(audioChan)
			pcm, sampleRate, err := decodeVlixV3AudioOnly(path)
			if err != nil {
				fmt.Fprintln(os.Stderr, "[!] VLIX3 audio decode error:", err)
				return
			}
			if len(pcm) > 0 && sampleRate > 0 {
				audioChan <- streamAudio{pcm: pcm, sampleRate: sampleRate}
			}
		}()
	} else {
		close(audioChan)
	}
	go func() {
		start := time.Now()
		defer close(frameChan)
		defer close(errChan)
		defer vs.Close()
		if _, err := decodeVlixV3Stream(vs.br, hdr, func(idx int, img image.Image) error {
			frameChan <- streamFrame{idx: idx, img: img}
			return nil
		}); err != nil {
			errChan <- err
			return
		}
		fmt.Printf("[*] VLIX3 decode finished in %s\n", time.Since(start).Round(time.Millisecond))
	}()
	return frameChan, audioChan, errChan, nil
}

func startVlixStreamWorkers(path string, hdr vlixHeader, decodeAudio bool) (<-chan streamFrame, <-chan streamAudio, <-chan error, error) {
	if hdr.codec == "VLIX3" {
		return startVlixV3StreamWorkers(path, hdr, decodeAudio)
	}
	return startVlixV2StreamWorkers(path, hdr, decodeAudio)
}
