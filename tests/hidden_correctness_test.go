package burl_test

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"burl"
)

var htErrInjected = errors.New("ht origin injected failure")

// htSource is a deterministic synthetic origin used by the hidden tests. It can
// inject latency, short reads, transient open errors and corrupt bytes.
type htSource struct {
	mu             sync.Mutex
	data           []byte
	maxRead        int
	latency        time.Duration
	failOffsets    map[int64]int
	corruptOffsets map[int64]int
	opens          int64
	served         int64
	perOffset      map[int64]int
	active         int
	peak           int
}

func newHtSource(data []byte) *htSource {
	return &htSource{data: data, failOffsets: map[int64]int{}, corruptOffsets: map[int64]int{}, perOffset: map[int64]int{}}
}

// take consumes one pending response for off. A value below zero means the
// response repeats forever.
func (s *htSource) take(m map[int64]int, off int64) bool {
	v, ok := m[off]
	if !ok {
		return false
	}
	if v < 0 {
		return true
	}
	if v == 0 {
		delete(m, off)
		return false
	}
	m[off] = v - 1
	return true
}

func (s *htSource) Open(ctx context.Context, name string, off, length int64) (io.ReadCloser, error) {
	s.mu.Lock()
	s.opens++
	s.perOffset[off]++
	s.active++
	if s.active > s.peak {
		s.peak = s.active
	}
	s.mu.Unlock()
	release := func() {
		s.mu.Lock()
		s.active--
		s.mu.Unlock()
	}
	if s.latency > 0 {
		t := time.NewTimer(s.latency)
		select {
		case <-ctx.Done():
			t.Stop()
			release()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	s.mu.Lock()
	fail := s.take(s.failOffsets, off)
	bad := !fail && s.take(s.corruptOffsets, off)
	if fail {
		s.mu.Unlock()
		release()
		return nil, htErrInjected
	}
	end := off + length
	if off < 0 || length < 0 || end > int64(len(s.data)) {
		s.mu.Unlock()
		release()
		return nil, io.ErrUnexpectedEOF
	}
	buf := make([]byte, length)
	copy(buf, s.data[off:end])
	lim := s.maxRead
	s.mu.Unlock()
	if bad && len(buf) > 0 {
		buf[0] ^= 0xff
	}
	return &htReader{src: s, data: buf, limit: lim, release: release}, nil
}

type htReader struct {
	src     *htSource
	data    []byte
	pos     int
	limit   int
	once    sync.Once
	release func()
}

func (r *htReader) Read(p []byte) (int, error) {
	if r.pos >= len(r.data) {
		return 0, io.EOF
	}
	n := len(p)
	if r.limit > 0 && n > r.limit {
		n = r.limit
	}
	if rem := len(r.data) - r.pos; n > rem {
		n = rem
	}
	copy(p[:n], r.data[r.pos:r.pos+n])
	r.pos += n
	r.src.mu.Lock()
	r.src.served += int64(n)
	r.src.mu.Unlock()
	return n, nil
}

func (r *htReader) Close() error {
	r.once.Do(r.release)
	return nil
}

func (s *htSource) stats() (opens int64, peak int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens, s.peak
}

func htPayload(n int, seed uint64) []byte {
	b := make([]byte, n)
	x := seed
	for i := 0; i < n; i += 8 {
		x += 0x9E3779B97F4A7C15
		z := x
		z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
		z = (z ^ (z >> 27)) * 0x94D049BB133111EB
		z = z ^ (z >> 31)
		var tmp [8]byte
		binary.LittleEndian.PutUint64(tmp[:], z)
		n := len(b[i:])
		if n > 8 {
			n = 8
		}
		copy(b[i:], tmp[:n])
	}
	return b
}

func htBuildSpec(t *testing.T, name string, data []byte, chunkSize int) burl.BundleSpec {
	t.Helper()
	spec := burl.BundleSpec{Name: name, Size: int64(len(data)), ChunkSize: int64(chunkSize)}
	whole := sha256.Sum256(data)
	spec.SHA256 = hex.EncodeToString(whole[:])
	for off := 0; off < len(data); off += chunkSize {
		end := off + chunkSize
		if end > len(data) {
			end = len(data)
		}
		sum := sha256.Sum256(data[off:end])
		spec.Chunks = append(spec.Chunks, burl.ChunkSpec{
			Index:  len(spec.Chunks),
			Offset: int64(off),
			Length: int64(end - off),
			SHA256: hex.EncodeToString(sum[:]),
		})
	}
	if err := spec.Validate(); err != nil {
		t.Fatalf("hidden manifest is invalid: %v", err)
	}
	return spec
}

func htReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Base(path), err)
	}
	return b
}

func htCheckPublished(t *testing.T, dir string, spec burl.BundleSpec, want []byte) {
	t.Helper()
	got := htReadFile(t, filepath.Join(dir, spec.Name+".burl"))
	if len(got) != len(want) {
		t.Fatalf("published size %d, want %d", len(got), len(want))
	}
	if sha256.Sum256(got) != sha256.Sum256(want) {
		t.Fatalf("published bytes differ from origin")
	}
	rb := htReadFile(t, filepath.Join(dir, spec.Name+".receipt.json"))
	var r burl.Receipt
	if err := json.Unmarshal(rb, &r); err != nil {
		t.Fatalf("receipt JSON: %v", err)
	}
	if r.Name != spec.Name || r.Size != spec.Size || r.SHA256 != spec.SHA256 || r.Chunks != len(spec.Chunks) {
		t.Fatalf("receipt fields mismatch: %+v", r)
	}
}

func htAssertNoFinals(t *testing.T, dir, name string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if e.Name() == name+".burl" || e.Name() == name+".receipt.json" {
			t.Fatalf("visible artifact %q exists after failure", e.Name())
		}
		if !strings.HasPrefix(e.Name(), ".") {
			t.Fatalf("unexpected visible file %q", e.Name())
		}
	}
}

func TestHiddenCleanFetch(t *testing.T) {
	data := htPayload(2*1024*1024+12345, 11)
	spec := htBuildSpec(t, "clean.pkg", data, 256*1024)
	dir := t.TempDir()
	src := newHtSource(data)
	receipt, err := burl.Fetch(context.Background(), spec, src, dir, 3)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if receipt.Name != spec.Name || receipt.Size != spec.Size || receipt.SHA256 != spec.SHA256 || receipt.Workers != 3 || receipt.Chunks != len(spec.Chunks) {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	htCheckPublished(t, dir, spec, data)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		n := e.Name()
		if n != spec.Name+".burl" && n != spec.Name+".receipt.json" && !strings.HasPrefix(n, ".") {
			t.Fatalf("unexpected visible file %q after success", n)
		}
	}
}

func TestHiddenSpecValidation(t *testing.T) {
	data := htPayload(256*1024, 21)
	base := htBuildSpec(t, "valid.pkg", data, 128*1024)
	mutate := []func(*burl.BundleSpec){
		func(s *burl.BundleSpec) { s.Name = "" },
		func(s *burl.BundleSpec) { s.Name = "nested/evil" },
		func(s *burl.BundleSpec) { s.Name = ".." },
		func(s *burl.BundleSpec) { s.Size = 0 },
		func(s *burl.BundleSpec) { s.ChunkSize = 0 },
		func(s *burl.BundleSpec) { s.Chunks = s.Chunks[:1] },
		func(s *burl.BundleSpec) { s.Chunks[1].Offset++ },
		func(s *burl.BundleSpec) { s.Chunks[1].Length-- },
		func(s *burl.BundleSpec) { s.Chunks[0].SHA256 = strings.ToUpper(s.Chunks[0].SHA256) },
		func(s *burl.BundleSpec) { s.SHA256 = "abc" },
		func(s *burl.BundleSpec) { s.Chunks = nil },
	}
	for i, edit := range mutate {
		spec := base
		spec.Chunks = append([]burl.ChunkSpec(nil), base.Chunks...)
		edit(&spec)
		dir := t.TempDir()
		if _, err := burl.Fetch(context.Background(), spec, newHtSource(data), dir, 2); err == nil {
			t.Fatalf("case %d: expected validation error", i)
		}
	}
	dir := t.TempDir()
	if _, err := burl.Fetch(context.Background(), base, nil, dir, 2); err == nil {
		t.Fatalf("expected error for nil source")
	}
	if _, err := burl.Fetch(context.Background(), base, newHtSource(data), dir, 0); err == nil {
		t.Fatalf("expected error for workers=0")
	}
	if _, err := burl.Fetch(context.Background(), base, newHtSource(data), "", 2); err == nil {
		t.Fatalf("expected error for empty dir")
	}
	htAssertNoFinals(t, dir, base.Name)
}

func TestHiddenChunkChecksumMismatch(t *testing.T) {
	data := htPayload(1024*1024, 31)
	spec := htBuildSpec(t, "badchunk.pkg", data, 128*1024)
	dir := t.TempDir()
	src := newHtSource(data)
	src.corruptOffsets[spec.Chunks[3].Offset] = -1
	if _, err := burl.Fetch(context.Background(), spec, src, dir, 4); err == nil {
		t.Fatalf("expected checksum error for corrupted chunk")
	}
	htAssertNoFinals(t, dir, spec.Name)
}

func TestHiddenWholeChecksumMismatch(t *testing.T) {
	data := htPayload(512*1024, 41)
	spec := htBuildSpec(t, "badwhole.pkg", data, 64*1024)
	if spec.SHA256[0] == 'a' {
		spec.SHA256 = "b" + spec.SHA256[1:]
	} else {
		spec.SHA256 = "a" + spec.SHA256[1:]
	}
	dir := t.TempDir()
	if _, err := burl.Fetch(context.Background(), spec, newHtSource(data), dir, 2); err == nil {
		t.Fatalf("expected bundle digest mismatch")
	}
	htAssertNoFinals(t, dir, spec.Name)
}

func TestHiddenShortReads(t *testing.T) {
	data := htPayload(1024*1024+5, 51)
	spec := htBuildSpec(t, "shortread.pkg", data, 128*1024)
	dir := t.TempDir()
	src := newHtSource(data)
	src.maxRead = 997
	if _, err := burl.Fetch(context.Background(), spec, src, dir, 3); err != nil {
		t.Fatalf("Fetch with short reads: %v", err)
	}
	htCheckPublished(t, dir, spec, data)
}

func TestHiddenTransientErrors(t *testing.T) {
	data := htPayload(1024*1024, 61)
	spec := htBuildSpec(t, "transient.pkg", data, 64*1024)
	src := newHtSource(data)
	for _, ch := range spec.Chunks {
		src.failOffsets[ch.Offset] = 2
	}
	dir := t.TempDir()
	if _, err := burl.Fetch(context.Background(), spec, src, dir, 4); err != nil {
		t.Fatalf("Fetch with transient errors: %v", err)
	}
	htCheckPublished(t, dir, spec, data)
}

func TestHiddenPersistentError(t *testing.T) {
	data := htPayload(512*1024, 71)
	spec := htBuildSpec(t, "persistent.pkg", data, 64*1024)
	src := newHtSource(data)
	src.failOffsets[spec.Chunks[2].Offset] = -1
	dir := t.TempDir()
	if _, err := burl.Fetch(context.Background(), spec, src, dir, 2); err == nil {
		t.Fatalf("expected persistent origin error to fail Fetch")
	}
	htAssertNoFinals(t, dir, spec.Name)
}

func TestHiddenResumeAfterInterruption(t *testing.T) {
	data := htPayload(2*1024*1024, 81)
	spec := htBuildSpec(t, "resume.pkg", data, 128*1024)
	dir := t.TempDir()
	bad := newHtSource(data)
	bad.failOffsets[spec.Chunks[7].Offset] = -1
	if _, err := burl.Fetch(context.Background(), spec, bad, dir, 4); err == nil {
		t.Fatalf("expected first attempt to be interrupted")
	}
	htAssertNoFinals(t, dir, spec.Name)
	good := newHtSource(data)
	receipt, err := burl.Fetch(context.Background(), spec, good, dir, 4)
	if err != nil {
		t.Fatalf("resume after interruption: %v", err)
	}
	if receipt.SHA256 != spec.SHA256 {
		t.Fatalf("receipt digest mismatch after resume")
	}
	htCheckPublished(t, dir, spec, data)
}

func TestHiddenResumeRejectsUnverifiedProgress(t *testing.T) {
	data := htPayload(1024*1024, 91)
	spec := htBuildSpec(t, "unverified.pkg", data, 128*1024)
	dir := t.TempDir()
	bad := newHtSource(data)
	bad.corruptOffsets[spec.Chunks[2].Offset] = -1
	if _, err := burl.Fetch(context.Background(), spec, bad, dir, 4); err == nil {
		t.Fatalf("expected corrupted chunk to fail the first attempt")
	}
	if _, err := burl.Fetch(context.Background(), spec, newHtSource(data), dir, 4); err != nil {
		t.Fatalf("resume must re-verify unverified progress: %v", err)
	}
	htCheckPublished(t, dir, spec, data)
}

func TestHiddenCancellationStopsPromptlyNoArtifact(t *testing.T) {
	data := htPayload(1024*1024, 101)
	spec := htBuildSpec(t, "cancel.pkg", data, 128*1024)
	dir := t.TempDir()
	src := newHtSource(data)
	src.latency = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := burl.Fetch(ctx, spec, src, dir, 4)
		errCh <- err
	}()
	time.Sleep(80 * time.Millisecond)
	cancel()
	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("Fetch did not stop promptly after cancellation")
	}
	htAssertNoFinals(t, dir, spec.Name)
}

func TestHiddenResumeAfterCancelledFetch(t *testing.T) {
	data := htPayload(1024*1024, 102)
	spec := htBuildSpec(t, "cancel-resume.pkg", data, 128*1024)
	dir := t.TempDir()
	src := newHtSource(data)
	src.latency = 500 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := burl.Fetch(ctx, spec, src, dir, 4)
		errCh <- err
	}()
	time.Sleep(60 * time.Millisecond)
	cancel()
	select {
	case <-errCh:
	case <-time.After(4 * time.Second):
		t.Fatalf("Fetch did not stop after cancellation")
	}
	if _, err := burl.Fetch(context.Background(), spec, newHtSource(data), dir, 4); err != nil {
		t.Fatalf("resume after cancelled fetch: %v", err)
	}
	htCheckPublished(t, dir, spec, data)
}

func TestHiddenOldSuccessPreserved(t *testing.T) {
	name := "versioned.pkg"
	v1 := htPayload(768*1024, 111)
	v2 := htPayload(768*1024, 112)
	spec1 := htBuildSpec(t, name, v1, 128*1024)
	spec2 := htBuildSpec(t, name, v2, 128*1024)
	dir := t.TempDir()
	if _, err := burl.Fetch(context.Background(), spec1, newHtSource(v1), dir, 3); err != nil {
		t.Fatalf("fetch v1: %v", err)
	}
	oldData := htReadFile(t, filepath.Join(dir, name+".burl"))
	oldReceipt := htReadFile(t, filepath.Join(dir, name+".receipt.json"))
	bad := newHtSource(v2)
	bad.failOffsets[spec2.Chunks[0].Offset] = -1
	if _, err := burl.Fetch(context.Background(), spec2, bad, dir, 3); err == nil {
		t.Fatalf("expected v2 fetch to fail")
	}
	if got := htReadFile(t, filepath.Join(dir, name+".burl")); sha256.Sum256(got) != sha256.Sum256(oldData) {
		t.Fatalf("failed fetch overwrote the previous published data")
	}
	if got := htReadFile(t, filepath.Join(dir, name+".receipt.json")); string(got) != string(oldReceipt) {
		t.Fatalf("failed fetch overwrote the previous receipt")
	}
}

func TestHiddenUpgradeAfterFailedVersion(t *testing.T) {
	name := "upgrade.pkg"
	v1 := htPayload(512*1024, 151)
	v2 := htPayload(512*1024, 152)
	spec1 := htBuildSpec(t, name, v1, 128*1024)
	spec2 := htBuildSpec(t, name, v2, 128*1024)
	dir := t.TempDir()
	if _, err := burl.Fetch(context.Background(), spec1, newHtSource(v1), dir, 3); err != nil {
		t.Fatalf("fetch v1: %v", err)
	}
	bad := newHtSource(v2)
	bad.failOffsets[spec2.Chunks[0].Offset] = -1
	if _, err := burl.Fetch(context.Background(), spec2, bad, dir, 3); err == nil {
		t.Fatalf("expected failed v2 attempt")
	}
	if _, err := burl.Fetch(context.Background(), spec2, newHtSource(v2), dir, 3); err != nil {
		t.Fatalf("upgrade after failed attempt: %v", err)
	}
	htCheckPublished(t, dir, spec2, v2)
}

func TestHiddenConcurrencyLimit(t *testing.T) {
	data := htPayload(16*1024*1024, 121)
	spec := htBuildSpec(t, "bounded.pkg", data, 256*1024)
	src := newHtSource(data)
	src.latency = 15 * time.Millisecond
	dir := t.TempDir()
	if _, err := burl.Fetch(context.Background(), spec, src, dir, 3); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	_, peak := src.stats()
	if peak > 3 {
		t.Fatalf("in-flight requests exceeded workers limit: peak %d with workers=3", peak)
	}
	htCheckPublished(t, dir, spec, data)
}

func TestHiddenIdempotentRefetch(t *testing.T) {
	data := htPayload(1024*1024, 131)
	spec := htBuildSpec(t, "idempotent.pkg", data, 256*1024)
	dir := t.TempDir()
	first := newHtSource(data)
	if _, err := burl.Fetch(context.Background(), spec, first, dir, 2); err != nil {
		t.Fatalf("first fetch: %v", err)
	}
	second := newHtSource(data)
	receipt, err := burl.Fetch(context.Background(), spec, second, dir, 2)
	if err != nil {
		t.Fatalf("second fetch: %v", err)
	}
	opens1, _ := first.stats()
	opens2, _ := second.stats()
	if opens2 > opens1 {
		t.Fatalf("refetch issued more requests (%d) than the initial fetch (%d)", opens2, opens1)
	}
	if receipt.SHA256 != spec.SHA256 {
		t.Fatalf("receipt digest mismatch on refetch")
	}
	htCheckPublished(t, dir, spec, data)
}

func TestHiddenFaultMatrix(t *testing.T) {
	for i := 0; i < 6; i++ {
		size := (1+(i%3))*1024*1024 + 37*i
		data := htPayload(size, uint64(141+i))
		chunk := 128 * 1024
		if i%2 == 1 {
			chunk = 256 * 1024
		}
		name := "matrix-" + string(rune('a'+i)) + ".pkg"
		spec := htBuildSpec(t, name, data, chunk)
		src := newHtSource(data)
		src.latency = time.Millisecond
		switch i % 3 {
		case 0:
			src.maxRead = 333
			src.failOffsets[spec.Chunks[len(spec.Chunks)/2].Offset] = 1
		case 1:
			src.maxRead = 777
			src.failOffsets[spec.Chunks[0].Offset] = 1
			src.failOffsets[spec.Chunks[len(spec.Chunks)-1].Offset] = 1
		case 2:
			src.maxRead = 4096
			src.failOffsets[spec.Chunks[1].Offset] = 1
		}
		dir := t.TempDir()
		workers := 2 + i%3
		if _, err := burl.Fetch(context.Background(), spec, src, dir, workers); err != nil {
			t.Fatalf("matrix case %d: %v", i, err)
		}
		htCheckPublished(t, dir, spec, data)
	}
}
