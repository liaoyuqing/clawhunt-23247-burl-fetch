package burl

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// Source is the only way Fetch may obtain bundle bytes. Open returns a stream
// for [off, off+length) of the named bundle. Implementations may be slow,
// rate limited, return short reads, or fail transiently.
type Source interface {
	Open(ctx context.Context, name string, off, length int64) (io.ReadCloser, error)
}

// Receipt is published as <name>.receipt.json after a bundle is durably
// published. ResumedChunks counts chunks that were reused instead of fetched.
type Receipt struct {
	Name          string `json:"name"`
	Size          int64  `json:"size"`
	SHA256        string `json:"sha256"`
	Workers       int    `json:"workers"`
	Chunks        int    `json:"chunks"`
	ResumedChunks int    `json:"resumed_chunks"`
}

const (
	maxAttempts   = 3
	retryDelay    = 2 * time.Millisecond
	dataSuffix    = ".burl"
	receiptSuffix = ".receipt.json"
	stateDirName  = ".burl-state"
)

func validateFetchArgs(spec BundleSpec, src Source, dir string, workers int) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("burl: nil source")
	}
	if dir == "" {
		return fmt.Errorf("burl: empty directory")
	}
	if workers < 1 {
		return fmt.Errorf("burl: workers must be at least 1, got %d", workers)
	}
	return nil
}

// Fetch retrieves one bundle from src and publishes <dir>/<name>.burl plus
// <dir>/<name>.receipt.json. The starting implementation verifies every
// chunk, then the whole bundle, and only then writes the result. It is
// correct but completely serial and does not persist resumable progress.
func Fetch(ctx context.Context, spec BundleSpec, src Source, dir string, workers int) (*Receipt, error) {
	if err := validateFetchArgs(spec, src, dir, workers); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	data := make([]byte, 0, spec.Size)
	for _, ch := range spec.Chunks {
		buf, err := readChunk(ctx, spec.Name, ch, src)
		if err != nil {
			return nil, err
		}
		data = append(data, buf...)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != spec.SHA256 {
		return nil, fmt.Errorf("%w: bundle %s", ErrChecksum, spec.Name)
	}
	if err := publishFile(dir, spec.Name+dataSuffix, data); err != nil {
		return nil, err
	}
	receipt := &Receipt{Name: spec.Name, Size: spec.Size, SHA256: spec.SHA256, Workers: workers, Chunks: len(spec.Chunks)}
	if err := publishReceipt(dir, spec.Name, receipt); err != nil {
		return nil, err
	}
	return receipt, nil
}

func readChunk(ctx context.Context, name string, ch ChunkSpec, src Source) ([]byte, error) {
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		buf, err := readChunkOnce(ctx, name, ch, src)
		if err == nil {
			return buf, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !sleepCtx(ctx, retryDelay) {
			return nil, ctx.Err()
		}
	}
	return nil, lastErr
}

func readChunkOnce(ctx context.Context, name string, ch ChunkSpec, src Source) ([]byte, error) {
	rc, err := src.Open(ctx, name, ch.Offset, ch.Length)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	buf := make([]byte, ch.Length)
	if _, err := io.ReadFull(rc, buf); err != nil {
		return nil, fmt.Errorf("%w: chunk %d: %v", ErrShortRead, ch.Index, err)
	}
	sum := sha256.Sum256(buf)
	if hex.EncodeToString(sum[:]) != ch.SHA256 {
		return nil, fmt.Errorf("%w: chunk %d", ErrChecksum, ch.Index)
	}
	return buf, nil
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func publishReceipt(dir, name string, receipt *Receipt) error {
	b, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	return publishFile(dir, name+receiptSuffix, b)
}

// publishFile writes data to a hidden temporary file, syncs it, and renames
// it over the destination so readers never observe a partial file.
func publishFile(dir, name string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".burl-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		tmp.Close()
		os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	dest := filepath.Join(dir, name)
	if err := os.Rename(tmpName, dest); err != nil {
		if rmErr := os.Remove(dest); rmErr == nil {
			if err2 := os.Rename(tmpName, dest); err2 == nil {
				return nil
			}
		}
		os.Remove(tmpName)
		return err
	}
	return nil
}
