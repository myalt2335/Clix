package main

import "C"

import (
	"fmt"
	"os"
	"strconv"
	"sync"
	"unsafe"
)

var cudaBackendMu sync.Mutex

type cudaComputeBackend struct {
	warnDCTOnce  sync.Once
	warnIDCTOnce sync.Once
	chunkBlocks  int
	failed       bool
}

func (b *cudaComputeBackend) Name() string {
	cudaBackendMu.Lock()
	failed := b.failed
	cudaBackendMu.Unlock()
	if failed {
		return "cpu-fallback"
	}
	return "cuda"
}

func (b *cudaComputeBackend) hasFailed() bool {
	cudaBackendMu.Lock()
	failed := b.failed
	cudaBackendMu.Unlock()
	return failed
}

func (b *cudaComputeBackend) DCT8x8EncodeMany(blocksIn []float64, coeffOut []float64) {
	if len(blocksIn) == 0 {
		return
	}
	blocks := len(blocksIn) / 64
	if blocks == 0 {
		return
	}
	if b.hasFailed() {
		cpuComputeBackend{}.DCT8x8EncodeMany(blocksIn, coeffOut)
		return
	}
	chunkBlocks := b.chunkBlocks
	if chunkBlocks <= 0 {
		chunkBlocks = blocks
	}
	for off := 0; off < blocks; off += chunkBlocks {
		n := blocks - off
		if n > chunkBlocks {
			n = chunkBlocks
		}
		inChunk := blocksIn[off*64 : (off+n)*64]
		outChunk := coeffOut[off*64 : (off+n)*64]
		cudaBackendMu.Lock()
		err := C.vlx_cuda_dct_many_f64(
			(*C.double)(unsafe.Pointer(&inChunk[0])),
			C.int(n),
			(*C.double)(unsafe.Pointer(&outChunk[0])),
		)
		var msg string
		if err != nil {
			b.failed = true
			msg = C.GoString(err)
		}
		cudaBackendMu.Unlock()
		if err != nil {
			b.warnDCTOnce.Do(func() {
				fmt.Fprintf(os.Stderr, "[!] Viewer CUDA DCT path failed once (%s); falling back to CPU for failed chunks\n", msg)
			})
			cpuComputeBackend{}.DCT8x8EncodeMany(inChunk, outChunk)
			continue
		}
	}
}

func (b *cudaComputeBackend) IDCT8x8DecodeMany(coeffBlocks []float64, outBlocks []float64) {
	if len(coeffBlocks) == 0 {
		return
	}
	blocks := len(coeffBlocks) / 64
	if blocks == 0 {
		return
	}
	if b.hasFailed() {
		cpuComputeBackend{}.IDCT8x8DecodeMany(coeffBlocks, outBlocks)
		return
	}
	chunkBlocks := b.chunkBlocks
	if chunkBlocks <= 0 {
		chunkBlocks = blocks
	}
	for off := 0; off < blocks; off += chunkBlocks {
		n := blocks - off
		if n > chunkBlocks {
			n = chunkBlocks
		}
		inChunk := coeffBlocks[off*64 : (off+n)*64]
		outChunk := outBlocks[off*64 : (off+n)*64]
		cudaBackendMu.Lock()
		err := C.vlx_cuda_idct_many_f64(
			(*C.double)(unsafe.Pointer(&inChunk[0])),
			C.int(n),
			(*C.double)(unsafe.Pointer(&outChunk[0])),
		)
		var msg string
		if err != nil {
			b.failed = true
			msg = C.GoString(err)
		}
		cudaBackendMu.Unlock()
		if err != nil {
			b.warnIDCTOnce.Do(func() {
				fmt.Fprintf(os.Stderr, "[!] Viewer CUDA IDCT path failed once (%s); falling back to CPU for failed chunks\n", msg)
			})
			cpuComputeBackend{}.IDCT8x8DecodeMany(inChunk, outChunk)
			continue
		}
	}
}

func (b *cudaComputeBackend) IDCT8x8DecodeTo(coeff []float64, consume func(int, []float32, []float64)) {
	cudaBackendMu.Lock()
	defer cudaBackendMu.Unlock()
	blocks := len(coeff) / 64
	chunk := b.chunkBlocks
	if chunk <= 0 {
		chunk = max(1, blocks)
	}
	for first := 0; first < blocks; first += chunk {
		n := min(chunk, blocks-first)
		in := coeff[first*64 : (first+n)*64]
		if !b.failed {
			var result *C.float
			err := C.vlx_cuda_idct_host_view((*C.double)(unsafe.Pointer(&in[0])), C.int(n), &result)
			if err == nil {
				consume(first, unsafe.Slice((*float32)(unsafe.Pointer(result)), n*64), nil)
				continue
			}
			b.failed = true
			msg := C.GoString(err)
			b.warnIDCTOnce.Do(func() { fmt.Fprintf(os.Stderr, "[!] Viewer CUDA IDCT failed (%s); falling back to CPU\n", msg) })
		}
		out := make([]float64, n*64)
		cpuComputeBackend{}.IDCT8x8DecodeMany(in, out)
		consume(first, nil, out)
	}
}

func buildCUDAComputeBackend() (computeBackend, error) {
	cudaBackendMu.Lock()
	defer cudaBackendMu.Unlock()
	var t [64]float32
	for r := 0; r < 8; r++ {
		for c := 0; c < 8; c++ {
			t[r*8+c] = float32(0.5 * dctScale[r] * dctCos[r][c])
		}
	}
	cerr := C.vlx_cuda_init_f32((*C.float)(unsafe.Pointer(&t[0])))
	if cerr != nil {
		return nil, fmt.Errorf("CUDA init failed: %s", C.GoString(cerr))
	}
	chunkBlocks := 65536
	if s := os.Getenv("VIEWER_CUDA_CHUNK_BLOCKS"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			chunkBlocks = v
		}
	}
	if s := os.Getenv("CLIX_CUDA_CHUNK_BLOCKS"); s != "" {
		if v, err := strconv.Atoi(s); err == nil && v > 0 {
			chunkBlocks = v
		}
	}
	return &cudaComputeBackend{chunkBlocks: chunkBlocks}, nil
}

func buildVulkanComputeBackend() (computeBackend, error) {
	return nil, fmt.Errorf("Vulkan backend not implemented yet")
}
