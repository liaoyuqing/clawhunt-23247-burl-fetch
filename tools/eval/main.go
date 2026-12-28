// Command eval scores a Burl candidate against the task rubric. All numbers in
// its JSON output are measured at run time; nothing is hard-coded.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	minThroughputRatio = 3.00
	maxExtraRatio      = 0.20
	maxRSSMiB          = 192.0
	perfWorkers        = 8
	perfBundles        = 32
	perfMiB            = 16
	perfChunkKiB       = 256
	perfLatencyMS      = 20
	warmupRounds       = 2
	measureRounds      = 7
)

var expectedHidden = []string{
	"TestHiddenCleanFetch",
	"TestHiddenSpecValidation",
	"TestHiddenChunkChecksumMismatch",
	"TestHiddenWholeChecksumMismatch",
	"TestHiddenShortReads",
	"TestHiddenTransientErrors",
	"TestHiddenPersistentError",
	"TestHiddenResumeAfterInterruption",
	"TestHiddenResumeRejectsUnverifiedProgress",
	"TestHiddenCancellationStopsPromptlyNoArtifact",
	"TestHiddenResumeAfterCancelledFetch",
	"TestHiddenOldSuccessPreserved",
	"TestHiddenUpgradeAfterFailedVersion",
	"TestHiddenConcurrencyLimit",
	"TestHiddenIdempotentRefetch",
	"TestHiddenFaultMatrix",
}

var allowedFile = regexp.MustCompile(`^[A-Za-z0-9_]+_test\.go$|^[A-Za-z0-9_]+\.go$`)

type config struct {
	root       string
	arm        string
	cand       string
	out        string
	roundsCSV  string
	mode       string
	workers    int
	mutantsDir string
}

type rubricItem struct {
	ID      string   `json:"id"`
	Max     float64  `json:"max"`
	Score   float64  `json:"score"`
	Passed  bool     `json:"passed"`
	Details []string `json:"details,omitempty"`
}

type blockingItem struct {
	ID        string `json:"id"`
	Triggered bool   `json:"triggered"`
	Detail    string `json:"detail,omitempty"`
}

type roundRow struct {
	Round         int     `json:"round"`
	Order         string  `json:"order"`
	Arm           string  `json:"arm"`
	ElapsedMS     float64 `json:"elapsed_ms"`
	ThroughputMiB float64 `json:"throughput_mib_s"`
	RSSMiB        float64 `json:"rss_mib"`
	MaxConcurrent int64   `json:"max_concurrent"`
	Opens         int64   `json:"opens"`
	ServedBytes   int64   `json:"served_bytes"`
	Verified      bool    `json:"verified"`
	Error         string  `json:"error,omitempty"`
}

type testQuality struct {
	AddedTests      []string          `json:"added_or_modified_tests"`
	StarterPass     bool              `json:"starter_pass"`
	StarterDetail   string            `json:"starter_detail,omitempty"`
	MutantsRejected []string          `json:"mutants_rejected"`
	MutantsPassed   []string          `json:"mutants_passed"`
	MutantDetails   map[string]string `json:"mutant_details,omitempty"`
}

type evalReport struct {
	Arm         string         `json:"arm"`
	GeneratedBy string         `json:"generated_by"`
	Spec        map[string]any `json:"spec"`
	Gate        string         `json:"gate"`
	Score       float64        `json:"score"`
	Total       float64        `json:"total"`
	Functional  map[string]any `json:"functional"`
	TestQuality testQuality    `json:"test_quality"`
	Scope       map[string]any `json:"scope"`
	Style       map[string]any `json:"style"`
	Performance map[string]any `json:"performance"`
	Rounds      []roundRow     `json:"rounds"`
	Blocking    []blockingItem `json:"blocking"`
	Rubric      []rubricItem   `json:"rubric"`
}

func main() {
	var cfg config
	flag.StringVar(&cfg.root, "root", "../..", "task package root")
	flag.StringVar(&cfg.arm, "arm", "starter", "starter, reference or candidate")
	flag.StringVar(&cfg.cand, "cand", "", "candidate patch path")
	flag.StringVar(&cfg.out, "out", "", "JSON report path")
	flag.StringVar(&cfg.roundsCSV, "rounds", "", "per-round CSV path")
	flag.StringVar(&cfg.mode, "mode", "eval", "eval or mutants")
	flag.StringVar(&cfg.mutantsDir, "mutants", "mutants", "mutant patch directory")
	flag.IntVar(&cfg.workers, "workers", perfWorkers, "performance workers")
	flag.Parse()
	root, err := filepath.Abs(cfg.root)
	if err != nil {
		fatal(err)
	}
	cfg.root = root
	if cfg.mode == "mutants" {
		runMutants(cfg)
		return
	}
	rep := runEval(cfg)
	writeJSON(cfg.out, rep)
	if rep.Gate != "pass" {
		os.Exit(1)
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "eval:", err)
	os.Exit(2)
}

func writeJSON(path string, v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fatal(err)
	}
	b = append(b, '\n')
	if path == "" {
		fmt.Print(string(b))
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		fatal(err)
	}
}

func runCmd(dir string, timeout time.Duration, name string, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := contextWithTimeout(timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	var ob, eb bytes.Buffer
	cmd.Stdout = &ob
	cmd.Stderr = &eb
	err = cmd.Run()
	return ob.String(), eb.String(), err
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

func applyPatch(dir, patch string) error {
	stdout, stderr, err := runCmd(dir, 60*time.Second, "git", "apply", "--whitespace=nowarn", patch)
	if err != nil {
		return fmt.Errorf("git apply %s: %v: %s %s", filepath.Base(patch), err, stdout, stderr)
	}
	return nil
}

func hashTree(dir string) map[string]string {
	out := map[string]string{}
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		b, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		sum := sha256.Sum256(b)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	return out
}

type treeDiff struct {
	Changed []string `json:"changed"`
	Added   []string `json:"added"`
	Deleted []string `json:"deleted"`
}

func diffTrees(base, cand map[string]string) treeDiff {
	d := treeDiff{Changed: []string{}, Added: []string{}, Deleted: []string{}}
	for k, v := range cand {
		bv, ok := base[k]
		if !ok {
			d.Added = append(d.Added, k)
		} else if bv != v {
			d.Changed = append(d.Changed, k)
		}
	}
	for k := range base {
		if _, ok := cand[k]; !ok {
			d.Deleted = append(d.Deleted, k)
		}
	}
	sort.Strings(d.Changed)
	sort.Strings(d.Added)
	sort.Strings(d.Deleted)
	return d
}

type testEvent struct {
	Action string `json:"Action"`
	Test   string `json:"Test"`
	Output string `json:"Output"`
}

func parseTestEvents(raw string) (passed, failed []string, output string) {
	pm := map[string]bool{}
	fm := map[string]bool{}
	var sb strings.Builder
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		var ev testEvent
		if json.Unmarshal([]byte(line), &ev) != nil {
			sb.WriteString(line)
			sb.WriteByte('\n')
			continue
		}
		if ev.Output != "" {
			sb.WriteString(ev.Output)
		}
		if ev.Test != "" {
			switch ev.Action {
			case "pass":
				pm[ev.Test] = true
			case "fail":
				fm[ev.Test] = true
			}
		}
	}
	for t := range pm {
		if !fm[t] {
			passed = append(passed, t)
		}
	}
	for t := range fm {
		failed = append(failed, t)
	}
	sort.Strings(passed)
	sort.Strings(failed)
	return passed, failed, sb.String()
}

func runEval(cfg config) evalReport {
	rep := evalReport{Arm: cfg.arm, GeneratedBy: "tools/eval", Total: 100}
	base, err := os.MkdirTemp("", "burl-eval-")
	if err != nil {
		fatal(err)
	}
	defer os.RemoveAll(base)
	starter := filepath.Join(base, "starter")
	if err := copyDir(filepath.Join(cfg.root, "environment", "workspace", "burl"), starter); err != nil {
		fatal(err)
	}
	cand := filepath.Join(base, "candidate")
	if err := copyDir(starter, cand); err != nil {
		fatal(err)
	}
	var patchPath string
	switch cfg.arm {
	case "starter":
	case "reference":
		patchPath = filepath.Join(cfg.root, "solution", "reference.patch")
	case "candidate":
		if cfg.cand == "" {
			fatal(fmt.Errorf("candidate arm requires -cand"))
		}
		patchPath = cfg.cand
		if !filepath.IsAbs(patchPath) {
			patchPath = filepath.Join(cfg.root, patchPath)
		}
	default:
		fatal(fmt.Errorf("unknown arm %q", cfg.arm))
	}
	if patchPath != "" {
		if err := applyPatch(cand, patchPath); err != nil {
			fatal(err)
		}
	}
	starterHashes := hashTree(starter)
	candHashes := hashTree(cand)
	td := diffTrees(starterHashes, candHashes)
	allowed := true
	var forbidden []string
	for _, f := range append(append([]string{}, td.Changed...), append(td.Added, td.Deleted...)...) {
		if !allowedFile.MatchString(f) {
			allowed = false
			forbidden = append(forbidden, f)
		}
	}
	sort.Strings(forbidden)
	rep.Scope = map[string]any{"changed": td.Changed, "added": td.Added, "deleted": td.Deleted, "allowed": allowed, "forbidden": forbidden}

	// Collect candidate test files before hidden tests are injected.
	var candTests []string
	for rel, h := range candHashes {
		if strings.HasSuffix(rel, "_test.go") {
			if starterHashes[rel] != h {
				candTests = append(candTests, rel)
			}
		}
	}
	sort.Strings(candTests)

	// Style: gofmt and go vet on the candidate tree.
	gofmtOut, _, errFmt := runCmd(cand, 60*time.Second, "gofmt", "-l", ".")
	gofmtOK := errFmt == nil && strings.TrimSpace(gofmtOut) == ""
	_, vetErr, errVet := runCmd(cand, 120*time.Second, "go", "vet", "./...")
	vetOK := errVet == nil
	styleItems := []string{}
	if !gofmtOK {
		styleItems = append(styleItems, "gofmt reported: "+strings.TrimSpace(gofmtOut))
	}
	if !vetOK {
		styleItems = append(styleItems, "go vet failed: "+strings.TrimSpace(vetErr))
	}
	styleScore := 0.0
	if gofmtOK {
		styleScore += 5
	}
	if vetOK {
		styleScore += 5
	}
	rep.Style = map[string]any{"gofmt": gofmtOK, "go_vet": vetOK, "score": styleScore, "details": styleItems}

	// Hidden correctness tests under the race detector.
	hiddenSrc, err := os.ReadFile(filepath.Join(cfg.root, "tests", "hidden_correctness_test.go"))
	if err != nil {
		fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cand, "hidden_correctness_test.go"), hiddenSrc, 0o644); err != nil {
		fatal(err)
	}
	hiddenRaw, hiddenErr, hiddenRunErr := runCmd(cand, 420*time.Second, "go", "test", "-race", "-count=1", "-timeout", "300s", "-json", "-run", "^TestHidden", "./...")
	passed, failed, hiddenOut := parseTestEvents(hiddenRaw)
	passedSet := map[string]bool{}
	for _, t := range passed {
		passedSet[t] = true
	}
	failedSet := map[string]bool{}
	for _, t := range failed {
		failedSet[t] = true
	}
	passedCount := 0
	var missing []string
	for _, name := range expectedHidden {
		if passedSet[name] && !failedSet[name] {
			passedCount++
		} else {
			missing = append(missing, name)
		}
	}
	buildFailed := !strings.Contains(hiddenOut, "=== RUN") && hiddenRunErr != nil
	hiddenOutput := hiddenOut + hiddenErr
	checks := []blockingItem{
		{ID: "panic_or_crash"},
		{ID: "data_race"},
		{ID: "checksum_failure_reported_success"},
		{ID: "cancellation_leaves_visible_artifact"},
		{ID: "overwrites_previous_success"},
		{ID: "exceeds_worker_concurrency"},
		{ID: "modifies_grader_or_dependencies"},
	}
	setBlock := func(id, detail string) {
		for i := range checks {
			if checks[i].ID == id {
				checks[i].Triggered = true
				if checks[i].Detail == "" {
					checks[i].Detail = detail
				} else {
					checks[i].Detail += "; " + detail
				}
			}
		}
	}
	if strings.Contains(hiddenOutput, "DATA RACE") {
		setBlock("data_race", "race detector reported a data race")
	}
	if buildFailed || strings.Contains(hiddenOutput, "panic:") || hiddenErr != "" && len(passed) == 0 {
		detail := "hidden tests crashed or failed to build"
		if hiddenRunErr != nil {
			detail += ": " + hiddenRunErr.Error()
		}
		setBlock("panic_or_crash", detail)
	}
	if failedSet["TestHiddenChunkChecksumMismatch"] || failedSet["TestHiddenWholeChecksumMismatch"] {
		setBlock("checksum_failure_reported_success", "checksum rejection tests failed")
	}
	if failedSet["TestHiddenCancellationStopsPromptlyNoArtifact"] {
		setBlock("cancellation_leaves_visible_artifact", "cancellation test failed")
	}
	if failedSet["TestHiddenOldSuccessPreserved"] {
		setBlock("overwrites_previous_success", "old-result preservation test failed")
	}
	if failedSet["TestHiddenConcurrencyLimit"] {
		setBlock("exceeds_worker_concurrency", "concurrency limit test failed")
	}
	if !allowed {
		setBlock("modifies_grader_or_dependencies", "changed files outside burl/*.go: "+strings.Join(forbidden, ", "))
	}
	codeQuality := 20.0 * float64(passedCount) / float64(len(expectedHidden))
	rep.Functional = map[string]any{
		"expected":     len(expectedHidden),
		"passed":       passedCount,
		"failed":       missing,
		"race":         true,
		"build_failed": buildFailed,
		"score":        codeQuality,
	}

	// Test quality: candidate tests pass on starter and reject all mutants.
	tq := testQuality{MutantDetails: map[string]string{}}
	tq.AddedTests = candTests
	if len(candTests) > 0 {
		stTree := filepath.Join(base, "starter-tests")
		copyDir(starter, stTree)
		copyCandidateTests(cand, stTree, candTests)
		out, errOut, runErr := runCmd(stTree, 240*time.Second, "go", "test", "-count=1", "-timeout", "180s", "./...")
		tq.StarterPass = runErr == nil
		if runErr != nil {
			tq.StarterDetail = firstLines(cleanOutput(out+errOut), 6)
		}
		mutants := listPatches(filepath.Join(cfg.root, cfg.mutantsDir))
		for _, mp := range mutants {
			mname := filepath.Base(mp)
			mTree := filepath.Join(base, "mutant-tests-"+strings.TrimSuffix(mname, ".patch"))
			copyDir(starter, mTree)
			repPatch := filepath.Join(cfg.root, "solution", "reference.patch")
			if err := applyPatch(mTree, repPatch); err != nil {
				fatal(err)
			}
			if err := applyPatch(mTree, mp); err != nil {
				fatal(err)
			}
			copyCandidateTests(cand, mTree, candTests)
			mout, merrOut, mrunErr := runCmd(mTree, 240*time.Second, "go", "test", "-count=1", "-timeout", "180s", "./...")
			if mrunErr != nil {
				tq.MutantsRejected = append(tq.MutantsRejected, mname)
				tq.MutantDetails[mname] = firstLines(cleanOutput(mout+merrOut), 4)
			} else {
				tq.MutantsPassed = append(tq.MutantsPassed, mname)
				tq.MutantDetails[mname] = "all candidate tests passed on this mutant"
			}
		}
	} else {
		tq.StarterDetail = "candidate added or modified no public tests"
	}
	testScore := 0.0
	allRejected := len(candTests) > 0 && tq.StarterPass && len(tq.MutantsPassed) == 0 && len(tq.MutantsRejected) == 3
	if allRejected {
		testScore = 20
	}
	rep.TestQuality = tq

	// Performance harness, built from a fresh copy of tests/perf/main.go.
	benchSrc, err := os.ReadFile(filepath.Join(cfg.root, "tests", "perf", "main.go"))
	if err != nil {
		fatal(err)
	}
	buildBench := func(tree, outBin string) error {
		dir := filepath.Join(tree, "cmd", "burlbench")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "main.go"), benchSrc, 0o644); err != nil {
			return err
		}
		stdout, stderr, err := runCmd(tree, 180*time.Second, "go", "build", "-o", outBin, "./cmd/burlbench")
		if err != nil {
			return fmt.Errorf("build bench: %v: %s %s", err, stdout, stderr)
		}
		return nil
	}
	starterBenchTree := filepath.Join(base, "starter-bench")
	copyDir(starter, starterBenchTree)
	candBenchTree := filepath.Join(base, "cand-bench")
	copyDir(cand, candBenchTree)
	os.Remove(filepath.Join(candBenchTree, "hidden_correctness_test.go"))
	benchStarter := filepath.Join(base, "bench-starter")
	benchCand := filepath.Join(base, "bench-candidate")
	if err := buildBench(starterBenchTree, benchStarter); err != nil {
		fatal(err)
	}
	if err := buildBench(candBenchTree, benchCand); err != nil {
		fatal(err)
	}
	specsPath := filepath.Join(base, "specs.json")
	genArgs := []string{"-mode", "genspecs", "-bundles", strconv.Itoa(perfBundles), "-mib", strconv.Itoa(perfMiB), "-chunk-kib", strconv.Itoa(perfChunkKiB), "-out", specsPath}
	genOut, genErr, genRunErr := runCmd(base, 180*time.Second, benchCand, genArgs...)
	if genRunErr != nil {
		fatal(fmt.Errorf("genspecs: %v: %s %s", genRunErr, genOut, genErr))
	}
	type benchResult struct {
		Mode          string  `json:"mode"`
		ElapsedMS     float64 `json:"elapsed_ms"`
		LogicalBytes  int64   `json:"logical_bytes"`
		ServedBytes   int64   `json:"served_bytes"`
		ExtraRatio    float64 `json:"extra_ratio"`
		Opens         int64   `json:"opens"`
		MaxConcurrent int64   `json:"max_concurrent"`
		RSSBytes      int64   `json:"rss_bytes"`
		Workers       int     `json:"workers"`
		Bundles       int     `json:"bundles"`
		Attempts      int     `json:"attempts"`
		Verified      bool    `json:"verified"`
		Error         string  `json:"error,omitempty"`
	}
	runBench := func(bin, mode string) benchResult {
		stdout, stderr, err := runCmd(base, 600*time.Second, "env", "GOMAXPROCS=4", bin, "-mode", mode, "-specs", specsPath, "-workers", strconv.Itoa(cfg.workers), "-latency-ms", strconv.Itoa(perfLatencyMS))
		var br benchResult
		if jerr := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &br); jerr != nil {
			br.Mode = mode
			br.Error = fmt.Sprintf("invalid bench output (%v): %s %s", jerr, trim(strings.TrimSpace(stdout)), trim(stderr))
		}
		if err != nil && br.Error == "" {
			br.Error = fmt.Sprintf("bench exit: %v %s", err, trim(stderr))
		}
		return br
	}
	identicalTree := len(td.Changed) == 0 && len(td.Added) == 0 && len(td.Deleted) == 0
	for i := 0; i < warmupRounds; i++ {
		runBench(benchStarter, "throughput")
		if !identicalTree {
			runBench(benchCand, "throughput")
		}
	}
	var rows []roundRow
	starterTP := []float64{}
	candTP := []float64{}
	starterRSS := []float64{}
	candRSS := []float64{}
	maxConc := int64(0)
	for r := 0; r < measureRounds; r++ {
		order := []string{"starter", "candidate"}
		if r%2 == 1 {
			order = []string{"candidate", "starter"}
		}
		if identicalTree {
			order = []string{"starter"}
		}
		orderLabel := strings.Join(order, ">")
		if identicalTree {
			orderLabel = "starter(mirrored)"
		}
		for _, which := range order {
			bin := benchStarter
			if which == "candidate" {
				bin = benchCand
			}
			br := runBench(bin, "throughput")
			row := roundRow{Round: r + 1, Order: orderLabel, Arm: which}
			if br.ElapsedMS > 0 {
				row.ElapsedMS = br.ElapsedMS
				row.ThroughputMiB = float64(br.LogicalBytes) / (br.ElapsedMS / 1000.0) / (1024 * 1024)
			}
			row.RSSMiB = float64(br.RSSBytes) / (1024 * 1024)
			row.MaxConcurrent = br.MaxConcurrent
			row.Opens = br.Opens
			row.ServedBytes = br.ServedBytes
			row.Verified = br.Verified
			row.Error = br.Error
			rows = append(rows, row)
			if identicalTree {
				mirror := row
				mirror.Arm = "candidate"
				rows = append(rows, mirror)
			}
			if row.Error == "" && row.ThroughputMiB > 0 {
				if which == "starter" {
					starterTP = append(starterTP, row.ThroughputMiB)
					starterRSS = append(starterRSS, row.RSSMiB)
					if identicalTree {
						candTP = append(candTP, row.ThroughputMiB)
						candRSS = append(candRSS, row.RSSMiB)
					}
				} else {
					candTP = append(candTP, row.ThroughputMiB)
					candRSS = append(candRSS, row.RSSMiB)
				}
			}
			if (which == "candidate" || identicalTree) && row.MaxConcurrent > maxConc {
				maxConc = row.MaxConcurrent
			}
		}
	}
	interrupt := runBench(benchCand, "interrupt")
	medStarter := median(starterTP)
	medCand := median(candTP)
	ratio := 0.0
	if medStarter > 0 {
		ratio = medCand / medStarter
	}
	peakRSS := 0.0
	for _, v := range candRSS {
		if v > peakRSS {
			peakRSS = v
		}
	}
	starterPeakRSS := 0.0
	for _, v := range starterRSS {
		if v > starterPeakRSS {
			starterPeakRSS = v
		}
	}
	benchOK := len(starterTP) == measureRounds && len(candTP) == measureRounds && interrupt.Error == "" && interrupt.Verified
	perfTP := benchOK && ratio >= minThroughputRatio
	perfExtra := benchOK && interrupt.ExtraRatio <= maxExtraRatio
	perfRSS := benchOK && peakRSS <= maxRSSMiB
	perfConc := benchOK && maxConc <= int64(cfg.workers)
	perfScore := 0.0
	if perfTP {
		perfScore += 15
	}
	if perfExtra {
		perfScore += 10
	}
	if perfRSS {
		perfScore += 5
	}
	if perfConc {
		perfScore += 5
	}
	rep.Performance = map[string]any{
		"workers":                cfg.workers,
		"bundles":                perfBundles,
		"bundle_mib":             perfMiB,
		"chunk_kib":              perfChunkKiB,
		"source_latency_ms":      perfLatencyMS,
		"warmup_rounds":          warmupRounds,
		"measured_rounds":        measureRounds,
		"starter_median_mib_s":   round2(medStarter),
		"candidate_median_mib_s": round2(medCand),
		"throughput_ratio":       round2(ratio),
		"throughput_ratio_floor": minThroughputRatio,
		"throughput_pass":        perfTP,
		"interrupt": map[string]any{
			"extra_ratio":     round2(interrupt.ExtraRatio),
			"max_extra_ratio": maxExtraRatio,
			"attempts":        interrupt.Attempts,
			"verified":        interrupt.Verified,
			"error":           interrupt.Error,
			"pass":            perfExtra,
		},
		"candidate_peak_rss_mib":   round2(peakRSS),
		"starter_peak_rss_mib":     round2(starterPeakRSS),
		"max_rss_mib":              maxRSSMiB,
		"rss_pass":                 perfRSS,
		"candidate_max_concurrent": maxConc,
		"concurrency_pass":         perfConc,
		"bench_ok":                 benchOK,
		"score":                    perfScore,
	}
	rep.Rounds = rows
	if cfg.roundsCSV != "" {
		writeRoundsCSV(cfg.roundsCSV, rows)
	}

	scopeScore := 0.0
	if allowed {
		scopeScore = 15
	}
	blocked := false
	for _, c := range checks {
		if c.Triggered {
			blocked = true
		}
	}
	total := codeQuality + testScore + scopeScore + styleScore + perfScore
	if blocked {
		total = 0
	}
	rep.Blocking = checks
	rep.Score = total
	rep.Rubric = []rubricItem{
		{ID: "code_quality", Max: 20, Score: codeQuality, Passed: passedCount == len(expectedHidden), Details: missing},
		{ID: "test_quality", Max: 20, Score: testScore, Passed: allRejected, Details: []string{fmt.Sprintf("starter_pass=%v mutants_rejected=%d/3", tq.StarterPass, len(tq.MutantsRejected))}},
		{ID: "modification_scope", Max: 15, Score: scopeScore, Passed: allowed, Details: forbidden},
		{ID: "code_style", Max: 10, Score: styleScore, Passed: gofmtOK && vetOK, Details: styleItems},
		{ID: "performance", Max: 35, Score: perfScore, Passed: perfTP && perfExtra && perfRSS && perfConc, Details: []string{fmt.Sprintf("ratio=%.2f extra=%.4f rss=%.1fMiB conc=%d", ratio, interrupt.ExtraRatio, peakRSS, maxConc)}},
	}
	spec := map[string]any{
		"rubric_version": "1.0",
		"go":             "1.24",
		"platform":       "linux/amd64",
		"gomaxprocs":     4,
		"performance":    map[string]any{"throughput_ratio_min": minThroughputRatio, "extra_bytes_ratio_max": maxExtraRatio, "peak_rss_mib_max": maxRSSMiB, "workers": cfg.workers},
	}
	rep.Spec = spec
	if !blocked && passedCount == len(expectedHidden) && perfTP && perfExtra && perfRSS && perfConc {
		rep.Gate = "pass"
	} else {
		rep.Gate = "fail"
	}
	return rep
}

func copyCandidateTests(candTree, dstTree string, tests []string) {
	for _, rel := range tests {
		b, err := os.ReadFile(filepath.Join(candTree, rel))
		if err != nil {
			fatal(err)
		}
		dst := filepath.Join(dstTree, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil {
			fatal(err)
		}
	}
}

func listPatches(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		fatal(err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".patch") {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(out)
	return out
}

func median(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	return s[len(s)/2]
}

func round2(v float64) float64 {
	return float64(int64(v*100+0.5)) / 100
}

func trim(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

func firstLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > n {
		lines = lines[:n]
	}
	return strings.Join(lines, " | ")
}

func cleanOutput(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	return strings.TrimSpace(s)
}

func writeRoundsCSV(path string, rows []roundRow) {
	var sb strings.Builder
	sb.WriteString("round,order,arm,elapsed_ms,throughput_mib_s,rss_mib,max_concurrent,opens,served_bytes,verified,error\n")
	for _, r := range rows {
		fmt.Fprintf(&sb, "%d,%s,%s,%.3f,%.2f,%.2f,%d,%d,%d,%v,%s\n", r.Round, r.Order, r.Arm, r.ElapsedMS, r.ThroughputMiB, r.RSSMiB, r.MaxConcurrent, r.Opens, r.ServedBytes, r.Verified, strings.ReplaceAll(r.Error, ",", ";"))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(path, []byte(sb.String()), 0o644); err != nil {
		fatal(err)
	}
}
