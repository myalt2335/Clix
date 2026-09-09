# VLIX2 decoder optimization — 2026-09-08

For the latest changes and measurements, see [the second-pass report](VLIX_PERFORMANCE_ROUND2.md).
The measurements below document the first optimization pass.

The viewer now retains coefficient, transform-output, and DC-prediction scratch
buffers for the lifetime of each VLIX2 decoder. Returned image planes remain
independent, preserving reference-frame ownership. Coefficients are cleared
before reuse; transform output and DC prediction entries are overwritten.

The native AVX2 batch IDCT prepares weights and selects its backend once per
batch, skips all-zero blocks, and computes four independent output columns at
a time in the second pass. Arithmetic ordering matches the previous AVX2 path;
the original single-block implementation remains the regression-test oracle.
The scalar fallback is unchanged. No bitstream or encoder changes are required.

## Headless measurements

AMD Ryzen 7 9800X3D (8 cores / 16 threads), Windows amd64, Go 1.25.1,
CGO enabled, CPU compute backend / AVX2 IDCT. Each result is the median of
three runs of the first 300 frames. Before/after execution order alternates.
These measurements include RGBA conversion, exclude display and audio playback,
and describe average throughput rather than worst-frame latency.

| Input | Resolution | Before fps | After fps | Gain |
| --- | --- | ---: | ---: | ---: |
| Among Us vs Moonbase Alpha | 1920×1080 | 50.09 | 63.94 | 27.7% |
| whats_up_guys | 1280×720 | 83.26 | 118.53 | 42.4% |
| xoHFNJG8sjf4e2z7 | 720×884 | 188.30 | 256.36 | 36.1% |

Raw timings, original source backups, before/after executables, and the
benchmark script are in `../scratch/vlix-perf/`. The ready-to-run updated binary
is `view.exe` in this directory. Rebuild normally with `go build -o view.exe .`.

```powershell
# From the project root; uses the supplied encoded-video directory by default.
.\scratch\vlix-perf\benchmark.ps1

# From viewer/; hashes every frame, including display indices in coding order.
$env:CLIX_TEST_VIDEO_DIR = 'C:\Users\man78\Downloads\scripts\Projects\Clix\test\encoded\videos'
go test -run TestVLIXVideoHashes -v -count=1 -timeout 10m .
```

## Validation

All 5,497 frames across the three complete videos match the original RGBA
SHA-256 hashes (4,566, 374, and 557 frames respectively). Logs are saved as
`hashes-before.txt` and `hashes-after.txt` in the benchmark directory.
Full-video allocation counters dropped from 105.35 to 57.42 MB/frame,
76.08 to 39.92 MB/frame, and 33.09 to 17.63 MB/frame respectively
(decimal MB, including decoder allocations). Hashing runs are separate from
the throughput measurements above.

`TestIDCTBatchMatchesSingle` checks exact numeric equality on 1,024 randomized
zero, DC-only, sparse, and dense blocks. `TestDCTScratchReuse` exercises changing
and cropped dimensions, dirty buffers, block skipping, DC prediction, and
truncated input. Both also pass with the Go race detector.

The viewer suite passes with `go test -skip '^TestViewerDecodesAnimatedCLIXFixtures$' .`.
The excluded test fails because the existing animated CLIX fixture
`../test/7DFBB949-DB82-4D5A-A400-BE6AEDAC1F7A.clix` is absent.
A CGO-disabled test build is blocked by existing missing archivecodec ZPAQ
symbols. CUDA performance was not measured.
