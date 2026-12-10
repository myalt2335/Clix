# VLIX2 decoder: second optimization pass

Subsequent CUDA transport and reconstruction work is documented in
[CUDA_PERFORMANCE.md](../CUDA_PERFORMANCE.md).

The second pass improves CPU decode throughput by 71–74% over the previous
optimized build on the supplied videos. No re-encoding or format changes are
required. The measured executable is installed as `viewer/view.exe`.

## Results

Windows amd64, AMD Ryzen 7 9800X3D, Go 1.25.1, CGO enabled, CPU compute backend.
Results are medians of three runs per build, alternating execution order.
The 1080p test covers 600 frames; the shorter clips run to completion (374 and
557 frames). Both builds decode the same frames. Headless measurements include
RGBA conversion but exclude display and audio playback. These are average
throughput figures, not worst-frame latency or guaranteed playback rates.

| Video | Resolution | Previous build fps | New build fps | Gain |
| --- | --- | ---: | ---: | ---: |
| Among Us vs Moonbase Alpha | 1920×1080 | 58.23 | 100.04 | 71.8% |
| whats_up_guys | 1280×720 | 120.55 | 206.63 | 71.4% |
| xoHFNJG8sjf4e2z7 | 720×884 | 257.79 | 448.41 | 73.9% |

This uses a longer workload than the first pass's 300-frame results, so compare
the paired values here rather than mixing measurements between reports.

## Changes

- AVX2 YCbCr-to-RGBA conversion processes four pixels together, with the same
  integer coefficients, saturation, and alpha semantics as the Go converter.
  Handles 4:2:0, 4:2:2, 4:4:4 and odd widths; retains the Go fallback.
- Residual reconstruction writes directly into disposable prediction planes
  during IDCT block output. This removes the residual image allocation and
  separate addition pass. Missing residual planes still round fractional
  motion predictions before storing reference samples.
- Block output runs across independent groups of block rows, with cropped
  slices to avoid per-pixel edge checks. Scratch and reference ownership remain
  unchanged.
- Whole-pixel motion prediction copies contiguous rows instead of individual
  samples. Fractional chroma interpolation retains its original arithmetic.

The baseline profile attributed about 30% of CPU samples to RGBA conversion,
13% to native IDCT calls, and 8% to the separate residual-addition workers.

## Correctness and allocations

All 5,497 decoded RGBA frames, including their display indices in coding order,
match the original full-video SHA-256 hashes. No source video was re-encoded.

| Video | Previous allocated MB/frame | New allocated MB/frame |
| --- | ---: | ---: |
| Among Us vs Moonbase Alpha | 57.42 | 33.36 |
| whats_up_guys | 39.92 | 22.12 |
| xoHFNJG8sjf4e2z7 | 17.63 | 10.30 |

Decimal MB, measured separately across complete videos with Go allocation
counters. Allocation volume falls another 42–45%; these are not resident-memory
measurements.

Tests cover every one of the 16,777,216 byte-valued Y/Cb/Cr combinations against
the original scalar converter, plus odd widths, subsampled chroma, alpha,
fractional samples, cropped DCT blocks, parallel output, and fused reconstruction.
The targeted tests pass with the race detector. The viewer suite passes with
the same existing missing-fixture test excluded:

```powershell
go test -skip '^TestViewerDecodesAnimatedCLIXFixtures$' .
go test -race -run 'TestRGBA|TestScatterDCT|TestDCTScratchReuse|TestIDCTBatchMatchesSingle' .
```

`TestViewerDecodesAnimatedCLIXFixtures` remains blocked by the absent
`../test/7DFBB949-DB82-4D5A-A400-BE6AEDAC1F7A.clix`. CUDA performance was not
measured. The existing CGO-disabled archivecodec build limitation from the first
pass remains outside these changes.

## Reproduction

From the project root:

```powershell
.\scratch\vlix-perf\benchmark.ps1 -Frames 600 `
  -BeforeExe view-round2-before.exe -AfterExe view-round2-after.exe `
  -OutputFile timings-round2.csv
```

Raw timings, baseline profile, original source backup, and executables are in
`scratch/vlix-perf/`. Full-video verification is recorded in
`hashes-round2-after.txt`, matching `hashes-before.txt` from the original decoder.
The previous optimized allocation results are in `hashes-after.txt`.
