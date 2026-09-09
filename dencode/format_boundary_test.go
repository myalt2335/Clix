package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"unicode/utf8"

	"clix/archivecodec"
)

func assertTextCLIX(t *testing.T, data []byte) {
	t.Helper()
	raw, err := decodeCLIXContainer(data)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, []byte("CLIX ")) || archivecodec.IsLegacyBinaryCLIX(raw) || !utf8.Valid(raw) {
		t.Fatal("CLIX payload is not the textual format")
	}
	for _, b := range raw {
		if b != '\n' && b != '\r' && b != '\t' && (b < 32 || b > 126) {
			t.Fatalf("non-text CLIX byte: %x", b)
		}
	}
}

func TestCLIXAlwaysText(t *testing.T) {
	for _, codec := range []string{"", "auto", "legacy"} {
		for _, method := range []string{"", "4"} {
			dir := t.TempDir()
			src := filepath.Join(dir, "source.png")
			writeTestPNG(t, src, opaqueTestImage())
			st := losslessSettings(t)
			st.clixCodec = codec
			st.zpaqMethod = method
			st.blixCodec = "residual"
			out := filepath.Join(dir, "image.clix")
			if err := encodeCLIX(src, out, st, ""); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			assertTextCLIX(t, data)
		}
	}
	st := losslessSettings(t)
	st.clixCodec = "residual"
	if err := encodeCLIX("unused", "unused", st, ""); err == nil {
		t.Fatal("accepted binary CLIX codec")
	}
}

func TestBLIXBinaryHeader(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source.png")
	writeTestPNG(t, src, opaqueTestImage())
	for _, codec := range []string{"", "auto", "legacy", "residual", "palette", "dictionary"} {
		st := losslessSettings(t)
		st.blixCodec = codec
		out := filepath.Join(dir, codec+".blix")
		if err := encodeBLIX(src, out, st, ""); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := decodeCLIXContainer(data)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(raw, []byte("BLIX ")) {
			t.Fatal("BLIX did not use its own format header")
		}
		if codec == "residual" || codec == "palette" || codec == "dictionary" {
			if !archivecodec.IsBinaryImage(raw) {
				t.Fatal("missing new BLIX header")
			}
		}
		decoded := out + ".png"
		if err := decodeBLIX(out, decoded); err != nil {
			t.Fatal(err)
		}
		assertPixEqual(t, opaqueTestImage(), loadNRGBA(t, decoded))
	}
}
