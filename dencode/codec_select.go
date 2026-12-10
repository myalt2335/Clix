package main

import (
	"fmt"
	"strings"
)

type codecSelection struct {
	video string
	audio string
	image string
	clix  string
	blix  string
}

func parseCodecSelection(spec string) (codecSelection, error) {
	var sel codecSelection
	for _, part := range strings.Split(spec, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		switch {
		case name == "" || name == "auto":
		case name == "vlix1" || name == "vlix2" || name == "vlix3":
			if sel.video != "" {
				return sel, fmt.Errorf("--codec names two video codecs (%s, %s)", sel.video, name)
			}
			sel.video = name
		case name == "alix" || name == "alix1" || name == "alix2" || name == "alix3" || name == "dpcm" || name == "dpcm16":
			if sel.audio != "" {
				return sel, fmt.Errorf("--codec names two audio codecs (%s, %s)", sel.audio, name)
			}
			sel.audio = name
		case name == "clix" || name == "clix-legacy":
			if err := sel.setImage("clix", name); err != nil {
				return sel, err
			}
			sel.clix = "auto"
			if name == "clix-legacy" {
				sel.clix = "legacy"
			}
		case name == "blix" || strings.HasPrefix(name, "blix-"):
			sub := strings.TrimPrefix(strings.TrimPrefix(name, "blix"), "-")
			if sub == "" {
				sub = "auto"
			}
			switch sub {
			case "auto", "legacy", "residual", "palette", "dictionary":
			default:
				return sel, fmt.Errorf("unknown BLIX codec %q (want blix, blix-legacy, blix-residual, blix-palette, or blix-dictionary)", name)
			}
			if err := sel.setImage("blix", name); err != nil {
				return sel, err
			}
			sel.blix = sub
		case name == "trix":
			if err := sel.setImage("trix", name); err != nil {
				return sel, err
			}
		default:
			return sel, fmt.Errorf("unknown codec %q (want vlix1-3, alix1-3, dpcm, clix[-legacy], blix[-legacy|-residual|-palette|-dictionary], or trix)", name)
		}
	}
	return sel, nil
}

func (s *codecSelection) setImage(family, name string) error {
	if s.image != "" {
		return fmt.Errorf("--codec names two image codecs (%s, %s)", s.image, name)
	}
	s.image = family
	return nil
}

type codecFlagTargets struct {
	video, audio, binary, clix, blix *string
	trix                             *bool
}

func applyCodecSelection(job jobKind, sel codecSelection, t codecFlagTargets, changed map[string]bool) error {
	set := func(dst *string, flag, v string) error {
		if changed[flag] && !strings.EqualFold(*dst, v) {
			return fmt.Errorf("--codec %s conflicts with --%s %s", v, flag, *dst)
		}
		*dst = v
		changed[flag] = true
		return nil
	}
	switch job {
	case jobImageEncode:
		if sel.video != "" || sel.audio != "" {
			return fmt.Errorf("--codec %s does not apply to an image input; image codecs are clix, blix, or trix", firstNonEmpty(sel.video, sel.audio))
		}
	case jobAudioEncode:
		if sel.video != "" {
			return fmt.Errorf("--codec %s needs a video input; audio inputs encode to ALIX (alix1, alix2, alix3, dpcm)", sel.video)
		}
		if sel.image != "" {
			return fmt.Errorf("--codec %s does not apply to an audio input", sel.image)
		}
	case jobVideoEncode:
		if sel.image == "trix" {
			return fmt.Errorf("--codec trix is a still-image codec and does not apply to video")
		}
	default:
		if sel != (codecSelection{}) {
			return fmt.Errorf("--codec only applies when encoding")
		}
		return nil
	}
	*t.video = sel.video
	if sel.audio != "" {
		if err := set(t.audio, "audio-codec", sel.audio); err != nil {
			return err
		}
	}
	switch sel.image {
	case "clix":
		if err := set(t.binary, "binary", "false"); err != nil {
			return err
		}
		if sel.clix != "auto" {
			if err := set(t.clix, "clix-codec", sel.clix); err != nil {
				return err
			}
		}
	case "blix":
		if err := set(t.binary, "binary", "true"); err != nil {
			return err
		}
		if sel.blix != "auto" {
			if err := set(t.blix, "blix-codec", sel.blix); err != nil {
				return err
			}
		}
	case "trix":
		*t.trix = true
		changed["trix"] = true
	}
	return nil
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
