package burl

import (
	"errors"
	"fmt"
)

// Errors returned by Fetch. Errors from a Source are returned wrapped by Fetch.
var (
	ErrInvalidSpec = errors.New("burl: invalid bundle spec")
	ErrChecksum    = errors.New("burl: checksum mismatch")
	ErrShortRead   = errors.New("burl: short read")
)

// ChunkSpec describes one contiguous, content-addressed chunk of a bundle.
type ChunkSpec struct {
	Index  int    `json:"index"`
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	SHA256 string `json:"sha256"`
}

// BundleSpec is the manifest of one bundle. SHA256 is the hex digest of the
// whole bundle; each chunk also carries its own hex digest.
type BundleSpec struct {
	Name      string      `json:"name"`
	Size      int64       `json:"size"`
	ChunkSize int64       `json:"chunk_size"`
	SHA256    string      `json:"sha256"`
	Chunks    []ChunkSpec `json:"chunks"`
}

func validHash(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func validName(name string) bool {
	if name == "" || len(name) > 128 || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		if r == '/' || r == '\\' || r == 0 || r < 0x20 {
			return false
		}
	}
	return true
}

// Validate checks that the manifest is internally consistent: a safe name,
// positive sizes, contiguous chunks that cover the whole bundle, and
// lowercase hex SHA-256 digests everywhere.
func (s BundleSpec) Validate() error {
	if !validName(s.Name) {
		return fmt.Errorf("%w: name must be a plain file stem", ErrInvalidSpec)
	}
	if s.Size <= 0 || s.ChunkSize <= 0 {
		return fmt.Errorf("%w: size and chunk_size must be positive", ErrInvalidSpec)
	}
	wantChunks := int((s.Size + s.ChunkSize - 1) / s.ChunkSize)
	if len(s.Chunks) != wantChunks {
		return fmt.Errorf("%w: want %d chunks, got %d", ErrInvalidSpec, wantChunks, len(s.Chunks))
	}
	if !validHash(s.SHA256) {
		return fmt.Errorf("%w: bundle sha256 must be lowercase hex", ErrInvalidSpec)
	}
	var off int64
	for i, c := range s.Chunks {
		want := s.ChunkSize
		if rem := s.Size - off; rem < want {
			want = rem
		}
		if c.Index != i || c.Offset != off || c.Length != want || !validHash(c.SHA256) {
			return fmt.Errorf("%w: chunk %d does not match layout", ErrInvalidSpec, i)
		}
		off += c.Length
	}
	if off != s.Size {
		return fmt.Errorf("%w: chunks cover %d bytes, want %d", ErrInvalidSpec, off, s.Size)
	}
	return nil
}
