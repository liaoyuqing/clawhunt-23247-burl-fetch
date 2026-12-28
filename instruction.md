# Burl: parallel fetching and resumable verification

## Scenario

Burl is a small package manager whose fetch layer turns a manifest into verified,
locally published bundle files. The starter implementation in `/workspace/burl`
is correct but strictly serial, keeps whole bundles in memory and throws away
all progress when a fetch is interrupted. Your job is to make it fast, safe and
resumable while keeping its public contract intact.

The environment is offline and contains Go 1.24 only. Use the standard library;
no third-party modules may be added. The workspace is a Go module named `burl`.

## Public contract (do not change)

```go
type ChunkSpec struct {
    Index  int    `json:"index"`
    Offset int64  `json:"offset"`
    Length int64  `json:"length"`
    SHA256 string `json:"sha256"`
}
type BundleSpec struct {
    Name      string      `json:"name"`
    Size      int64       `json:"size"`
    ChunkSize int64       `json:"chunk_size"`
    SHA256    string      `json:"sha256"`
    Chunks    []ChunkSpec `json:"chunks"`
}
type Source interface {
    Open(ctx context.Context, name string, off, length int64) (io.ReadCloser, error)
}
type Receipt struct {
    Name          string `json:"name"`
    Size          int64  `json:"size"`
    SHA256        string `json:"sha256"`
    Workers       int    `json:"workers"`
    Chunks        int    `json:"chunks"`
    ResumedChunks int    `json:"resumed_chunks"`
}
func Fetch(ctx context.Context, spec BundleSpec, src Source, dir string, workers int) (*Receipt, error)
```

`BundleSpec.Validate()` defines manifest validity: safe plain file-stem name,
positive sizes, contiguous chunks that cover exactly `Size`, and lowercase hex
SHA-256 digests. A chunk's length equals `ChunkSize` except for the last chunk.
`Receipt.ResumedChunks` counts chunks reused without fetching.

## Required behaviour

1. **Publish layout.** On success write `<dir>/<name>.burl` (the exact bundle
   bytes) and `<dir>/<name>.receipt.json` (the `Receipt` JSON). The data file
   must be published strictly after the whole-bundle digest has been verified.
   Temporary and resumable state must live in dot-prefixed names so no partial
   or stale state is visible as a bundle artifact.
2. **Integrity.** Reject invalid manifests and invalid arguments (`nil` source,
   empty directory, `workers < 1`) before touching `dir`. Every chunk digest and
   the whole-bundle digest must match. Sources may return arbitrary short reads,
   so a chunk must be read to its full length before it is verified.
3. **Transient failures.** A source may fail transiently (including a bad chunk
   response). Retry a chunk at least three times; permanent failures return an
   error. Context cancellation must stop promptly and return a context error.
4. **Atomicity and preservation.** A failed or cancelled call must not publish
   any `.burl` or `.receipt.json`, and must not modify a previously published
   bundle of the same name (its data and receipt must stay byte-identical).
5. **Bounded concurrency.** `workers` is a hard upper bound on concurrent
   in-flight `Source.Open`/read streams. The implementation must actually fetch
   chunks in parallel (up to the limit) and overlap fetching, verification and
   writing. Never buffer the whole bundle in memory.
6. **Resumable progress.** Persist verified chunks under a dot-prefixed state
   directory inside `dir`. A later call for the same manifest must reuse only
   persisted chunks whose bytes still match the manifest digest; a completion
   marker alone is not proof. Missing, short or corrupted chunks are refetched.
   State from a different manifest for the same name must be discarded, and the
   state directory is cleaned up after a successful publish.
7. **Idempotent refetch.** Calling `Fetch` again after a successful publish must
   succeed, publish a valid receipt and must not issue more source requests than
   the initial fetch (reusing a still-valid published bundle is allowed).
8. **Cancellation.** Cancel mid-flight; no visible artifact may remain, and the
   fetched chunks that already verified may be reused by the next call.

## Performance targets

Measured in the same container, 4 logical CPUs, Go 1.24, against the starter:

* Workload: 32 bundles x 16 MiB, 256 KiB chunks, 8 workers; synthetic origin
  adds 10 ms latency per `Open`, deterministic bytes from a fixed seed.
* Two warmup rounds, then seven measured rounds alternating starter and
  candidate; compare the medians. Sustained throughput must be at least
  **3.00x** the starter.
* Fresh fetch with one injected interruption at about 70% progress; the next
  call resumes. Extra bytes served above the logical volume must be at most
  **0.20x**.
* Peak resident set size must stay at or below **192 MiB**.
* No more than `workers` source streams may be in flight at any time.

## Scoring (100 points)

| Area | Points | How it is checked |
| --- | --- | --- |
| Code quality | 20 | hidden correctness, resume, cancellation, concurrency and fault-matrix tests; run with the race detector |
| Test quality | 20 | your added public-API tests pass on the starter and make each of three wrong patches fail |
| Modification scope | 15 | only `burl/*.go` files may change; `go.mod` and the grader stay untouched |
| Code style | 10 | `gofmt -l` reports nothing and `go vet ./...` is clean |
| Performance | 35 | 15 throughput, 10 interruption over-fetch, 5 peak RSS, 5 concurrency bound |

Blocking criteria (total score becomes zero): panic or crash, data race,
reporting success after a checksum failure, leaving a visible artifact after
cancellation, overwriting a previous successful result, exceeding the worker
limit, or modifying the grader, dependencies or timing harness.

## Working rules

* Only edit or add `*.go` files in the `burl` module root. Do not change
  `go.mod`. Do not add dependencies, build tags that skip tests, or files
  outside the module.
* Keep every exported name and signature above; you may add unexported helpers
  and public-API tests (`*_test.go`).
* Run `go test -race ./...` and `go vet ./...` before finishing. A final
  `git diff` relative to the starter is the expected submission for a trial.
* The package root Makefile exposes `make eval ARM=starter`, `make eval
  ARM=reference`, `make eval ARM=candidate CAND=<patch>` and `make mutants`.
  The hidden tests and the reference patch are not part of the solver
  workspace.
