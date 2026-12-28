// Command burlbench is the performance harness for the Burl task. It is not
// part of the candidate workspace: the evaluator compiles a fresh copy of this
// file against the candidate package.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"burl"
)

var errInjected = errors.New("bench origin injected interruption")

type specFile struct {
	BaseSeed    uint64           `json:"base_seed"`
	Bundles     int              `json:"bundles"`
	BundleBytes int64            `json:"bundle_bytes"`
	ChunkBytes  int64            `json:"chunk_bytes"`
	Seeds       []uint64         `json:"seeds"`
	Specs       []burl.BundleSpec `json:"specs"`
}

type result struct {
	Mode            string  `json:"mode"`
	ElapsedMS       float64 `json:"elapsed_ms"`
	LogicalBytes    int64   `json:"logical_bytes"`
	ServedBytes     int64   `json:"served_bytes"`
	ExtraRatio      float64 `json:"extra_ratio"`
	Opens           int64   `json:"opens"`
	MaxConcurrent   int64   `json:"max_concurrent"`
	RSSBytes        int64   `json:"rss_bytes"`
	Workers         int     `json:"workers"`
	Bundles         int     `json:"bundles"`
	Attempts        int     `json:"attempts"`
	Verified        bool    `json:"verified"`
	Error           string  `json:"error,omitempty"`
}

func bpMix(x uint64) uint64 {
	z := x + 0x9E3779B97F4A7C15
	z = (z ^ (z >> 30)) * 0xBF58476D1CE4E5B9
	z = (z ^ (z >> 27)) * 0x94D049BB133111EB
	return z ^ (z >> 31)
}

func bpFill(p []byte, seed uint64, absOff int64) {
	for i := 0; i < len(p); {
		block := (absOff + int64(i)) / 8
		inBlock := int((absOff + int64(i)) % 8)
		w := bpMix(seed ^ (uint64(block) * 0x9E3779B97F4A7C15))
		var tmp [8]byte
		binary.LittleEndian.PutUint64(tmp[:], w)
		n := 8 - inBlock
		if n > len(p)-i {
			n = len(p) - i
		}
		copy(p[i:i+n], tmp[inBlock:inBlock+n])
		i += n
	}
}

func genSpecs(bundles, mib, chunkKib int) *specFile {
	const baseSeed uint64 = 0x4255524C31
	chunkBytes := chunkKib * 1024
	bundleBytes := mib * 1024 * 1024
	sf := &specFile{BaseSeed: baseSeed, Bundles: bundles, BundleBytes: int64(bundleBytes), ChunkBytes: int64(chunkBytes)}
	chunkBuf := make([]byte, chunkBytes)
	for b := 0; b < bundles; b++ {
		seed := baseSeed + uint64(b)*0x9E3779B97F4A7C15 + 17
		sf.Seeds = append(sf.Seeds, seed)
		spec := burl.BundleSpec{Name: fmt.Sprintf("pkg-%02d.tar", b), Size: int64(bundleBytes), ChunkSize: int64(chunkBytes)}
		whole := sha256.New()
		for off := 0; off < bundleBytes; off += chunkBytes {
			n := chunkBytes
			if off+n > bundleBytes {
				n = bundleBytes - off
			}
			buf := chunkBuf[:n]
			bpFill(buf, seed, int64(off))
			sum := sha256.Sum256(buf)
			spec.Chunks = append(spec.Chunks, burl.ChunkSpec{Index: len(spec.Chunks), Offset: int64(off), Length: int64(n), SHA256: hex.EncodeToString(sum[:])})
			whole.Write(buf)
		}
		spec.SHA256 = hex.EncodeToString(whole.Sum(nil))
		if err := spec.Validate(); err != nil {
			panic(err)
		}
		sf.Specs = append(sf.Specs, spec)
	}
	return sf
}

type origin struct {
	latency   time.Duration
	seeds     map[string]uint64
	mu        sync.Mutex
	failures  map[string]int
	opens     atomic.Int64
	served    atomic.Int64
	active    atomic.Int64
	maxActive atomic.Int64
}

func newOrigin(sf *specFile, latency time.Duration) *origin {
	o := &origin{latency: latency, seeds: map[string]uint64{}, failures: map[string]int{}}
	for i, spec := range sf.Specs {
		o.seeds[spec.Name] = sf.Seeds[i]
	}
	return o
}

func (o *origin) bumpActive() {
	cur := o.active.Add(1)
	for {
		prev := o.maxActive.Load()
		if cur <= prev || o.maxActive.CompareAndSwap(prev, cur) {
			return
		}
	}
}

func (o *origin) Open(ctx context.Context, name string, off, length int64) (io.ReadCloser, error) {
	o.bumpActive()
	release := func() { o.active.Add(-1) }
	if o.latency > 0 {
		t := time.NewTimer(o.latency)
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
	o.opens.Add(1)
	seed, ok := o.seeds[name]
	if !ok {
		release()
		return nil, fmt.Errorf("bench origin: unknown bundle %q", name)
	}
	key := name + "@" + strconv.FormatInt(off, 10)
	o.mu.Lock()
	rem := o.failures[key]
	if rem > 0 {
		if rem == 1 {
			delete(o.failures, key)
		} else {
			o.failures[key] = rem - 1
		}
	}
	o.mu.Unlock()
	if rem > 0 {
		release()
		return nil, errInjected
	}
	return &originReader{o: o, ctx: ctx, seed: seed, absOff: off, length: length, release: release}, nil
}

type originReader struct {
	o       *origin
	ctx     context.Context
	seed    uint64
	absOff  int64
	length  int64
	pos     int64
	once    sync.Once
	release func()
}

func (r *originReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.pos >= r.length {
		return 0, io.EOF
	}
	n := int64(len(p))
	if rem := r.length - r.pos; n > rem {
		n = rem
	}
	bpFill(p[:n], r.seed, r.absOff+r.pos)
	r.pos += n
	r.o.served.Add(n)
	return int(n), nil
}

func (r *originReader) Close() error {
	r.once.Do(r.release)
	return nil
}

func readRSS() int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "VmHWM:") {
			f := strings.Fields(line)
			if len(f) >= 2 {
				kb, err := strconv.ParseInt(f[1], 10, 64)
				if err == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}

func verifyBundle(dir string, spec burl.BundleSpec) error {
	f, err := os.Open(filepath.Join(dir, spec.Name+".burl"))
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != spec.Size {
		return fmt.Errorf("size %d, want %d", st.Size(), spec.Size)
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != spec.SHA256 {
		return fmt.Errorf("bundle digest mismatch")
	}
	rb, err := os.ReadFile(filepath.Join(dir, spec.Name+".receipt.json"))
	if err != nil {
		return err
	}
	var rec burl.Receipt
	if err := json.Unmarshal(rb, &rec); err != nil {
		return fmt.Errorf("receipt: %w", err)
	}
	if rec.Name != spec.Name || rec.SHA256 != spec.SHA256 || rec.Size != spec.Size {
		return fmt.Errorf("receipt fields mismatch")
	}
	return nil
}

func runThroughput(sf *specFile, workers int, latency time.Duration) result {
	dir, err := os.MkdirTemp("", "burl-bench-")
	if err != nil {
		return result{Mode: "throughput", Error: err.Error()}
	}
	defer os.RemoveAll(dir)
	src := newOrigin(sf, latency)
	logical := int64(len(sf.Specs)) * sf.BundleBytes
	ctx := context.Background()
	start := time.Now()
	var errs []string
	for _, spec := range sf.Specs {
		if _, err := burl.Fetch(ctx, spec, src, dir, workers); err != nil {
			errs = append(errs, spec.Name+": "+err.Error())
			break
		}
	}
	elapsed := time.Since(start)
	res := result{Mode: "throughput", ElapsedMS: float64(elapsed.Microseconds()) / 1000.0, LogicalBytes: logical, ServedBytes: src.served.Load(), Opens: src.opens.Load(), MaxConcurrent: src.maxActive.Load(), RSSBytes: readRSS(), Workers: workers, Bundles: len(sf.Specs), Attempts: 1}
	if len(errs) == 0 {
		res.Verified = true
		for _, spec := range sf.Specs {
			if err := verifyBundle(dir, spec); err != nil {
				res.Verified = false
				errs = append(errs, spec.Name+": "+err.Error())
				break
			}
		}
	}
	if len(errs) > 0 {
		res.Error = strings.Join(errs, "; ")
	}
	if logical > 0 {
		res.ExtraRatio = float64(src.served.Load()-logical) / float64(logical)
	}
	return res
}

func runInterrupt(sf *specFile, workers int, latency time.Duration) result {
	dir, err := os.MkdirTemp("", "burl-bench-")
	if err != nil {
		return result{Mode: "interrupt", Error: err.Error()}
	}
	defer os.RemoveAll(dir)
	src := newOrigin(sf, latency)
	totalChunks := 0
	for _, spec := range sf.Specs {
		totalChunks += len(spec.Chunks)
	}
	faultIdx := totalChunks * 7 / 10
	seen := 0
	faultSet := false
	for _, spec := range sf.Specs {
		for _, ch := range spec.Chunks {
			if seen == faultIdx {
				src.failures[spec.Name+"@"+strconv.FormatInt(ch.Offset, 10)] = 3
				faultSet = true
			}
			seen++
		}
	}
	if !faultSet {
		return result{Mode: "interrupt", Error: "no chunk available for fault injection"}
	}
	logical := int64(len(sf.Specs)) * sf.BundleBytes
	ctx := context.Background()
	start := time.Now()
	var errs []string
	attempts := 0
	succeeded := false
	for pass := 0; pass < 2 && !succeeded; pass++ {
		attempts++
		passOK := true
		for _, spec := range sf.Specs {
			if _, err := burl.Fetch(ctx, spec, src, dir, workers); err != nil {
				errs = append(errs, spec.Name+": "+err.Error())
				passOK = false
				break
			}
		}
		succeeded = passOK
	}
	elapsed := time.Since(start)
	res := result{Mode: "interrupt", ElapsedMS: float64(elapsed.Microseconds()) / 1000.0, LogicalBytes: logical, ServedBytes: src.served.Load(), Opens: src.opens.Load(), MaxConcurrent: src.maxActive.Load(), RSSBytes: readRSS(), Workers: workers, Bundles: len(sf.Specs), Attempts: attempts}
	if succeeded {
		res.Verified = true
		for _, spec := range sf.Specs {
			if err := verifyBundle(dir, spec); err != nil {
				res.Verified = false
				errs = append(errs, spec.Name+": "+err.Error())
				break
			}
		}
	}
	if !succeeded || !res.Verified {
		res.Error = strings.Join(errs, "; ")
		if res.Error == "" {
			res.Error = "interrupted fetch did not recover in two attempts"
		}
	}
	if logical > 0 {
		res.ExtraRatio = float64(src.served.Load()-logical) / float64(logical)
	}
	return res
}

func main() {
	mode := flag.String("mode", "throughput", "genspecs, throughput or interrupt")
	specsPath := flag.String("specs", "", "path to a generated spec file")
	outPath := flag.String("out", "", "output path for generated specs")
	bundles := flag.Int("bundles", 32, "number of bundles in a generated workload")
	mib := flag.Int("mib", 16, "MiB per bundle in a generated workload")
	chunkKib := flag.Int("chunk-kib", 256, "KiB per chunk in a generated workload")
	workers := flag.Int("workers", 8, "workers passed to Fetch")
	latencyMS := flag.Int("latency-ms", 10, "injected latency per source Open, in milliseconds")
	flag.Parse()

	switch *mode {
	case "genspecs":
		if *outPath == "" {
			fmt.Fprintln(os.Stderr, "genspecs requires -out")
			os.Exit(2)
		}
		sf := genSpecs(*bundles, *mib, *chunkKib)
		b, err := json.Marshal(sf)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(*outPath, b, 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Printf("{\"bundles\":%d,\"bundle_bytes\":%d,\"chunk_bytes\":%d}\n", sf.Bundles, sf.BundleBytes, sf.ChunkBytes)
		return
	case "throughput", "interrupt":
		if *specsPath == "" {
			fmt.Fprintln(os.Stderr, "missing -specs")
			os.Exit(2)
		}
		b, err := os.ReadFile(*specsPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		var sf specFile
		if err := json.Unmarshal(b, &sf); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		var res result
		if *mode == "throughput" {
			res = runThroughput(&sf, *workers, time.Duration(*latencyMS)*time.Millisecond)
		} else {
			res = runInterrupt(&sf, *workers, time.Duration(*latencyMS)*time.Millisecond)
		}
		b, err = json.MarshalIndent(res, "", "  ")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(string(b))
		if res.Error != "" || !res.Verified {
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "unknown mode %q\n", *mode)
		os.Exit(2)
	}
}
