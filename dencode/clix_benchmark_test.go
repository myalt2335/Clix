package main

import (
	"bytes"
	"clix/archivecodec"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBLIXCandidateCorpus(t *testing.T) {
	if os.Getenv("BLIX_BENCH_CANDIDATES") == "" {
		t.Skip("opt-in candidate benchmark")
	}
	dir := filepath.Join("..", "test", "compression-results")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "blix-candidates.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	w.Write([]string{"image", "candidate", "bytes", "encode_seconds", "exact_rgba"})
	files, _ := filepath.Glob(filepath.Join("..", "test", "*"))
	for _, src := range files {
		if ext := filepath.Ext(src); ext != ".png" && ext != ".jpg" {
			continue
		}
		im, err := decodeImageFile(src, "")
		if err != nil {
			t.Fatal(err)
		}
		ref := imageToNRGBA(im)
		for _, c := range blixBinaryCandidates("auto", false) {
			start := time.Now()
			raw, err := archivecodec.EncodeBinaryImage(ref, "lossless", c.options)
			if err != nil {
				t.Fatal(err)
			}
			packed, err := compressImageCandidate(raw, losslessSettings(t), filepath.Base(src)+".clix")
			if err != nil {
				t.Fatal(err)
			}
			elapsed := time.Since(start).Seconds()
			got, _, err := archivecodec.DecodeBinaryImage(raw)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Pix, ref.Pix) {
				t.Fatalf("%s %s differs", src, c.name)
			}
			row := []string{filepath.Base(src), c.name, fmt.Sprint(len(packed)), fmt.Sprintf("%.3f", elapsed), "true"}
			w.Write(row)
			w.Flush()
			t.Log(row)
		}
	}
}

// Run explicitly: CLIX_BENCH_CODEC=legacy|auto go test -run TestCLIXCorpus -v -timeout 60m.
func TestCLIXCorpus(t *testing.T) {
	codec := os.Getenv("CLIX_BENCH_CODEC")
	if codec == "" {
		t.Skip("opt-in image corpus benchmark")
	}
	format := os.Getenv("CLIX_BENCH_FORMAT")
	if format == "" {
		format = "clix"
	}
	if format != "clix" && format != "blix" {
		t.Fatal("CLIX_BENCH_FORMAT must be clix or blix")
	}
	label := codec
	if format == "blix" {
		label = "blix-" + codec
	}
	dir := filepath.Join("..", "test", "compression-results", label)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, "results.csv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := csv.NewWriter(f)
	defer w.Flush()
	w.Write([]string{"image", "bytes", "encode_seconds", "decode_seconds", "exact_rgba"})
	files, err := filepath.Glob(filepath.Join("..", "test", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range files {
		ext := filepath.Ext(src)
		if ext != ".png" && ext != ".jpg" {
			continue
		}
		t.Run(filepath.Base(src), func(t *testing.T) {
			im, err := decodeImageFile(src, "")
			if err != nil {
				t.Fatal(err)
			}
			ref := imageToNRGBA(im)
			st := losslessSettings(t)
			st.clixCodec = codec
			st.blixCodec = codec
			encode, decode := encodeCLIX, decodeCLIX
			if format == "blix" {
				encode, decode = encodeBLIX, decodeBLIX
			}
			out := filepath.Join(dir, filepath.Base(src)+"."+format)
			start := time.Now()
			if err := encode(src, out, st, ""); err != nil {
				t.Fatal(err)
			}
			enc := time.Since(start).Seconds()
			if format == "clix" {
				data, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				assertTextCLIX(t, data)
			}
			start = time.Now()
			pngPath := filepath.Join(dir, filepath.Base(src)+".decoded.png")
			if err := decode(out, pngPath); err != nil {
				t.Fatal(err)
			}
			dec := time.Since(start).Seconds()
			assertPixEqual(t, ref, loadNRGBA(t, pngPath))
			info, err := os.Stat(out)
			if err != nil {
				t.Fatal(err)
			}
			row := []string{filepath.Base(src), fmt.Sprint(info.Size()), fmt.Sprintf("%.3f", enc), fmt.Sprintf("%.3f", dec), "true"}
			w.Write(row)
			w.Flush()
			t.Log(row)
		})
	}
}
