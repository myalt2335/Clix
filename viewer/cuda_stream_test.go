package main

import (
	"os"
	"runtime"
	"sync"
	"testing"
)

func cudaStreamInput(blocks int) []float64 {
	in := make([]float64, blocks*64)
	for i := range in {
		in[i] = float64((i*7919)%65537-32768) / 7
	}
	return in
}

func checkCUDAStream(t *testing.T, b *cudaComputeBackend, in, want []float64) {
	t.Helper()
	got := make([]float64, len(in))
	consumed := 0
	b.IDCT8x8DecodeTo(in, func(first int, gpu []float32, cpu []float64) {
		runtime.Gosched()
		if first*64 != consumed {
			t.Errorf("non-contiguous chunk at %d, expected %d", first*64, consumed)
		}
		if gpu != nil {
			for i, v := range gpu {
				got[first*64+i] = float64(v)
			}
			consumed += len(gpu)
		} else {
			copy(got[first*64:], cpu)
			consumed += len(cpu)
		}
	})
	if consumed != len(in) {
		t.Fatalf("consumed %d samples, expected %d", consumed, len(in))
	}
	for i, v := range want {
		if got[i] != v {
			t.Errorf("sample %d: %.17g != %.17g", i, got[i], v)
			return
		}
	}
}

func TestCUDAStreamFallback(t *testing.T) {
	in := cudaStreamInput(513)
	want := make([]float64, len(in))
	cpuComputeBackend{}.IDCT8x8DecodeMany(in, want)
	checkCUDAStream(t, &cudaComputeBackend{failed: true, chunkBlocks: 257}, in, want)
}

func TestCUDAStreamOutput(t *testing.T) {
	if os.Getenv("CLIX_TEST_CUDA") == "" {
		t.Skip("set CLIX_TEST_CUDA=1 to exercise the GPU")
	}
	built, err := buildCUDAComputeBackend()
	if err != nil {
		t.Fatal(err)
	}
	b := built.(*cudaComputeBackend)
	in := cudaStreamInput(1050)
	want := make([]float64, len(in))
	b.IDCT8x8DecodeMany(in, want)
	for _, chunk := range []int{1, 257, 65536} {
		b.chunkBlocks = chunk
		checkCUDAStream(t, b, in, want)
	}
	other, err := buildCUDAComputeBackend()
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, backend := range []*cudaComputeBackend{b, other.(*cudaComputeBackend)} {
		wg.Add(1)
		go func(backend *cudaComputeBackend) {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				checkCUDAStream(t, backend, in, want)
			}
		}(backend)
	}
	wg.Wait()
	if b.hasFailed() || other.(*cudaComputeBackend).hasFailed() {
		t.Fatal("CUDA unexpectedly fell back to CPU")
	}
}

func TestCUDAStreamMidFailure(t *testing.T) {
	if os.Getenv("CLIX_TEST_CUDA") == "" {
		t.Skip("set CLIX_TEST_CUDA=1 to exercise the GPU")
	}
	built, err := buildCUDAComputeBackend()
	if err != nil {
		t.Fatal(err)
	}
	b := built.(*cudaComputeBackend)
	b.chunkBlocks = 257
	in := cudaStreamInput(513)
	want, gpuExpected, got := make([]float64, len(in)), make([]float64, len(in)), make([]float64, len(in))
	cpuComputeBackend{}.IDCT8x8DecodeMany(in, want)
	b.IDCT8x8DecodeMany(in, gpuExpected)
	copy(want[:257*64], gpuExpected[:257*64])
	b.IDCT8x8DecodeTo(in, func(first int, gpu []float32, cpu []float64) {
		if first == 0 {
			if gpu == nil {
				t.Error("first chunk did not use CUDA")
				return
			}
			for i, v := range gpu {
				got[i] = float64(v)
			}
			b.failed = true
		} else {
			if cpu == nil {
				t.Error("later chunk did not fall back")
			}
			copy(got[first*64:], cpu)
		}
	})
	for i, v := range want {
		if got[i] != v {
			t.Fatalf("sample %d: %.17g != %.17g", i, got[i], v)
		}
	}
}
