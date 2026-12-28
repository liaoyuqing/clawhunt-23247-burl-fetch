# Burl: parallel fetching and resumable verification

A self-contained Go performance-engineering benchmark: turn a correct but serial
package-bundle fetcher into a bounded-concurrency pipeline with verified,
resumable progress, atomic publication and predictable resource use.

The package is a Harbor-style task: task text, offline environment, starter code,
reference solution, hidden grading tests, wrong-patch calibration, a benchmark
harness, an executable evaluator, a rubric with blocking criteria, and recorded
evidence. Everything is reproducible from this repository using only Go 1.24
and the `golang:1.24-bookworm` image.

## What the solver receives

* `instruction.md` - the task statement, public contract, performance targets
  and scoring summary.
* `environment/Dockerfile` - builds the offline workspace image.
* `environment/workspace/burl/` - Go module `burl` with the starter
  implementation (`spec.go`, `fetch.go`, `fetch_test.go`, `go.mod`).

The solver may change only `burl/*.go`, sees no hidden tests and no reference
patch, and works on a 4-CPU, 4 GiB, network-free container.

## What the grader receives

* `tests/hidden_correctness_test.go` - 16 correctness, resume, cancellation,
  concurrency and fault-matrix tests, run under the race detector.
* `tests/perf/main.go` - deterministic synthetic origin and benchmark for
  throughput, interruption over-fetch, peak RSS and concurrency peaks.
* `rubric/rubric.yaml`, `rubric/blocking.yaml` - the 100-point rubric and the
  zero-score blocking criteria.
* `tools/eval/` - the executable evaluator (`go run .`) that produces every
  number in `evidence/` at run time; no score is written by hand.
* `solution/reference.patch` - the reference implementation.
* `mutants/01-trust-done-marker.patch`, `mutants/02-unbounded-memory.patch`,
  `mutants/03-short-read-append.patch` - three plausible wrong patches.

## Repository layout

```text
instruction.md              task statement (CC BY 4.0)
environment/                Dockerfile and starter module
solution/reference.patch    reference patch over the starter
mutants/                    three wrong patches over the reference
tests/                      hidden correctness tests and benchmark source
rubric/                     rubric.yaml and blocking.yaml
tools/eval/                 evaluator (module burlgrader)
evidence/                   measured JSON, CSV, build log, model trial
licenses/                   CC BY 4.0 notice and third-party notes
Makefile                    build, test, eval and mutants targets
LICENSE                     MIT for code, tests and evaluator
```

## Quick start

From the repository root, with Docker available:

```sh
# build the task environment image
docker build -t burl-task environment

# run the starter public tests inside the offline image
docker run --rm --cpus=4 --memory=4g -v "$PWD:/repo" -w /repo/environment/workspace/burl \
  golang:1.24-bookworm go test -race -count=1 ./...

# score the starter (expected: functional tests pass, performance gate fails, exit 1)
docker run --rm --cpus=4 --memory=4g -v "$PWD:/repo" -w /repo golang:1.24-bookworm \
  make eval ARM=starter

# score the reference (expected: 100/100, gate pass, exit 0)
docker run --rm --cpus=4 --memory=4g -v "$PWD:/repo" -w /repo golang:1.24-bookworm \
  make eval ARM=reference

# score any candidate patch
docker run --rm --cpus=4 --memory=4g -v "$PWD:/repo" -w /repo golang:1.24-bookworm \
  make eval ARM=candidate CAND=solution/reference.patch

# prove that the hidden tests and public tests reject all three wrong patches
docker run --rm -v "$PWD:/repo" -w /repo golang:1.24-bookworm make mutants
```

`make eval` writes `evidence/starter.json`, `evidence/reference.json` or
`evidence/candidate.json`; the reference run also writes
`evidence/bench/rounds.csv`. Each JSON report contains the per-test result,
test-quality mutants, changed paths, style checks, per-round timings and the
final rubric lines.

## Scoring in one screen

| Area | Points | Gate |
| --- | --- | --- |
| Code quality | 20 | 16 hidden tests under `-race`; proportional |
| Test quality | 20 | added public tests pass on starter and reject all three mutants; all-or-nothing |
| Modification scope | 15 | only `burl/*.go` changed; all-or-nothing |
| Code style | 10 | `gofmt` clean (5) and `go vet` clean (5) |
| Performance | 35 | throughput 15, interruption over-fetch 10, peak RSS 5, concurrency 5 |

Performance checks on the fixed workload (32 bundles x 16 MiB, 256 KiB chunks,
8 workers, 20 ms source latency, 2 warmup rounds then 7 alternating measured
rounds, medians compared):

* median throughput at least 3.00x the starter;
* extra bytes served during an interrupted-then-resumed fresh fetch at most
  0.20x the logical volume;
* peak RSS at most 192 MiB;
* at most `workers` source streams in flight.

Blocking criteria (score becomes zero): panic or crash, data race, accepting a
checksum failure, leaving a visible artifact after cancellation, overwriting a
previous successful result, exceeding the worker limit, or touching the grader
or dependencies. See `rubric/blocking.yaml`.

## Evidence index

| File | Produced by | Contents |
| --- | --- | --- |
| `evidence/build.log` | `make build`, `make test`, `make eval` | real command output |
| `evidence/starter.json` | `make eval ARM=starter` | starter score and per-round numbers |
| `evidence/reference.json` | `make eval ARM=reference` | reference score and per-round numbers |
| `evidence/bench/rounds.csv` | evaluator | seven alternating pairs of measured rounds |
| `evidence/mutants.json` | `make mutants` | hidden/public tests each wrong patch fails |
| `evidence/model-trial/` | independent clean-room trial | prompt digest, raw output summary, final patch, scored rerun |

## Recorded results (2026-12-28 run)

All values below come from the machine-readable reports in `evidence/`; they are
not hand-entered scores.

| Submission | Gate | Score | Hidden tests | Throughput | Over-fetch | Peak RSS | Concurrency |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Starter | fail | 55 / 100 | 16/16 | 10.03 MiB/s | 0.70x | 52.86 MiB | 1 |
| Reference | pass | 100 / 100 | 16/16 | 46.95 vs 10.15 MiB/s = 4.62x | 0.00x | 9.01 MiB | 8 |
| Clean-room trial | pass | 100 / 100 | 16/16 | 58.54 vs 10.20 MiB/s = 5.74x | 0.00x | 26.41 MiB | 8 |

The starter passes every functional test (code quality 20) and earns the RSS
and concurrency performance points, but fails the throughput gate (1.00x;
the identical starter binary is mirrored for both arms) and the interruption
over-fetch gate (0.70x), so `make eval
ARM=starter` fails the gate. The reference and the trial patch pass all four
performance checks and every blocking criterion.

## Provenance and licenses

All names, code, payloads, tests and prose are original to this task. Payload
bytes are synthetic, generated from fixed seeds; there is no production data,
credential, personal information or restricted third-party content. Code and
tests are MIT (root `LICENSE`); task text and rubric are CC BY 4.0
(`licenses/CC-BY-4.0.txt`); toolchain and container attribution is in
`licenses/THIRD-PARTY.md`.
