package burl_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"burl"
)

type pubSource struct {
	data  []byte
	limit int
}

func (s *pubSource) Open(ctx context.Context, name string, off, length int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	end := off + length
	if end > int64(len(s.data)) {
		end = int64(len(s.data))
	}
	return &pubReader{data: s.data[off:end], limit: s.limit}, nil
}

type pubReader struct {
	data  []byte
	limit int
	pos   int
}

func (r *pubReader) Read(p []byte) (int, error) {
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
	return n, nil
}

func (r *pubReader) Close() error { return nil }

func pubBuildSpec(t *testing.T, name string, data []byte, chunkSize int) burl.BundleSpec {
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
		t.Fatalf("test manifest is invalid: %v", err)
	}
	return spec
}

func pubPayload(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31) ^ seed
	}
	return b
}

func TestPublicFetchCleanBundle(t *testing.T) {
	data := pubPayload(3*1024*1024+17, 7)
	spec := pubBuildSpec(t, "demo.tar", data, 256*1024)
	dir := t.TempDir()
	src := &pubSource{data: data, limit: 4096}
	receipt, err := burl.Fetch(context.Background(), spec, src, dir, 4)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if receipt.Name != spec.Name || receipt.Size != spec.Size || receipt.SHA256 != spec.SHA256 || receipt.Chunks != len(spec.Chunks) {
		t.Fatalf("unexpected receipt: %+v", receipt)
	}
	got, err := os.ReadFile(filepath.Join(dir, spec.Name+".burl"))
	if err != nil {
		t.Fatalf("read published data: %v", err)
	}
	if sha256.Sum256(got) != sha256.Sum256(data) {
		t.Fatalf("published data differs from source")
	}
	rb, err := os.ReadFile(filepath.Join(dir, spec.Name+".receipt.json"))
	if err != nil {
		t.Fatalf("read receipt: %v", err)
	}
	var parsed burl.Receipt
	if err := json.Unmarshal(rb, &parsed); err != nil {
		t.Fatalf("receipt is not valid JSON: %v", err)
	}
	if parsed.SHA256 != spec.SHA256 {
		t.Fatalf("receipt digest mismatch: %s", parsed.SHA256)
	}
}

func TestPublicFetchRejectsCorruptChunk(t *testing.T) {
	data := pubPayload(512*1024, 1)
	spec := pubBuildSpec(t, "corrupt.tar", data, 128*1024)
	bad := append([]byte(nil), data...)
	bad[200] ^= 0xff
	dir := t.TempDir()
	if _, err := burl.Fetch(context.Background(), spec, &pubSource{data: bad}, dir, 2); err == nil {
		t.Fatalf("expected a checksum error")
	}
	if _, err := os.Stat(filepath.Join(dir, spec.Name+".burl")); !os.IsNotExist(err) {
		t.Fatalf("partial artifact was published: %v", err)
	}
}

func TestPublicFetchRejectsBadWorkers(t *testing.T) {
	data := pubPayload(1024, 1)
	spec := pubBuildSpec(t, "workers.tar", data, 512)
	if _, err := burl.Fetch(context.Background(), spec, &pubSource{data: data}, t.TempDir(), 0); err == nil {
		t.Fatalf("expected an error for workers=0")
	}
}
