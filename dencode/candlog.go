package main


import (
	"bytes"
	"clix/archivecodec"
	"encoding/json"
	"io"
	"math"
	"os"
	"sync"
	"time"
)

var (
	candLogPath = os.Getenv("CLIX_CANDLOG")
	candLogID   = os.Getenv("CLIX_CANDLOG_ID")
	candLogMu   sync.Mutex
)

func candLogEnabled() bool { return candLogPath != "" }

func candSample(raw []byte, total, chunks int) []byte {
	if len(raw) <= total {
		return raw
	}
	c := total / chunks
	out := make([]byte, 0, total)
	step := (len(raw) - c) / (chunks - 1)
	for i := 0; i < chunks; i++ {
		out = append(out, raw[i*step:i*step+c]...)
	}
	return out
}

func candZstd(raw []byte, level int) int {
	var b bytes.Buffer
	z, err := newZstdWriter(&b, level)
	if err != nil {
		return -1
	}
	io.Copy(z, bytes.NewReader(raw))
	if z.Close() != nil {
		return -1
	}
	return b.Len()
}

func candEntropy(raw []byte) float64 {
	var h [256]int
	for _, c := range raw {
		h[c]++
	}
	e := 0.0
	n := float64(len(raw))
	for _, c := range h {
		if c > 0 {
			p := float64(c) / n
			e -= p * math.Log2(p)
		}
	}
	return e * n / 8
}

func candLog(format, label string, raw []byte, zstdLevel int) {
	if !candLogEnabled() {
		return
	}
	rec := map[string]any{"img": candLogID, "fmt": format, "cand": label, "raw": len(raw), "h0": int(candEntropy(raw))}
	timed := func(key string, f func() int) {
		t := time.Now()
		rec[key] = f()
		rec[key+"_ms"] = time.Since(t).Milliseconds()
	}
	zp := func(data []byte, m string) int {
		zpaqSlots <- struct{}{}
		p, err := archivecodec.ZPAQCompressResearch(data, m)
		<-zpaqSlots
		if err != nil {
			return -1
		}
		return len(p)
	}
	timed("zstd", func() int { return candZstd(raw, zstdLevel) })
	timed("zstd1", func() int { return candZstd(raw, 1) })
	timed("zpaq5", func() int { return zp(raw, "5") })
	timed("zpaq1", func() int { return zp(raw, "1") })
	timed("zpaq2", func() int { return zp(raw, "2") })
	timed("zpaq3", func() int { return zp(raw, "3") })
	timed("zpaq4", func() int { return zp(raw, "4") })
	for _, s := range []struct {
		key           string
		total, chunks int
	}{{"s5_256k", 256 << 10, 8}, {"s5_1m", 1 << 20, 16}, {"s5_4m", 4 << 20, 32}} {
		smp := candSample(raw, s.total, s.chunks)
		timed(s.key, func() int { return zp(smp, "5") })
	}
	line, _ := json.Marshal(rec)
	candLogMu.Lock()
	defer candLogMu.Unlock()
	f, err := os.OpenFile(candLogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	f.Write(append(line, '\n'))
	f.Close()
}
