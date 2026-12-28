# Reference solution

`reference.patch` applies to the starter module root (`environment/workspace/burl`).
It modifies `fetch.go` and adds `contract_test.go`; nothing else changes.

```sh
# in a copy of environment/workspace/burl
git apply /path/to/solution/reference.patch
go test -race -count=1 ./...
```

## Design

1. **Arguments and idempotence.** `validateFetchArgs` rejects bad manifests,
   a nil source, an empty directory and `workers < 1` before creating anything.
   If `<name>.burl` already exists with the exact size and whole digest, the
   receipt is rewritten atomically and the call returns without contacting the
   source; this makes a repeated fetch cheap and keeps request counts monotone.
2. **Resumable state.** Progress lives in `.burl-state/<name>/`: `meta.json`
   identifies the manifest (name, size, chunk size, whole digest), `done.json`
   lists chunk indices whose bytes were persisted, and `chunk-NNNNNN` holds the
   verified bytes. A mismatching `meta.json` discards stale state. On resume,
   every chunk listed in `done.json` is re-hashed from disk; only chunks that
   still match their manifest digest are skipped. A marker alone is never
   trusted.
3. **Bounded parallel pipeline.** `fetchChunks` starts `min(workers, pending)`
   goroutines. Each pulls chunk indices from a channel, fetches and verifies a
   chunk, writes it through a hidden temporary file, then records it as done.
   The first error cancels the shared context so other workers stop promptly.
   No more than `workers` source streams are ever open.
4. **Retries and short reads.** Each chunk gets three attempts; `io.ReadFull`
   consumes the requested length even when the source returns short reads, then
   the chunk digest is checked. Source errors, short reads and corrupt bytes are
   all retried; context cancellation returns immediately.
5. **Atomic publication.** After all chunks exist, the reference streams them in
   order into a hidden temporary file while hashing the whole bundle. Only a
   matching whole digest is followed by `Sync`, close and `rename` over
   `<name>.burl`. The receipt is written the same way. A failed or cancelled
   call removes its temporary file and leaves any previous published bundle and
   receipt byte-identical.
6. **Cleanup.** After a successful publish the bundle's state directory is
   removed; hidden state directories and temporary files never appear as bundle
   artifacts.

## Contract tests

`contract_test.go` adds three public-API tests that pass on the starter:

* `TestContractResumeAfterCorruptChunk` - a corrupted chunk must not poison the
  resume record; the next healthy fetch must repair it (rejects mutant 01).
* `TestContractWorkersBounded` - in-flight source requests never exceed
  `workers` (rejects mutant 02).
* `TestContractShortReads` - chunk boundaries survive short reads (rejects
  mutant 03).

These tests are part of the reference delivery to show that the 20 test-quality
points are attainable with public-API-only tests. The grader checks the same
property for any candidate's added tests against all three mutants.

