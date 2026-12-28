package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func contextWithTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

type mutantResult struct {
	Patch             string   `json:"patch"`
	Base              string   `json:"base"`
	HiddenFailed      []string `json:"hidden_failing_tests"`
	HiddenPassed      []string `json:"hidden_passed_count"`
	HiddenRejected    bool     `json:"hidden_rejected"`
	PublicFailed      []string `json:"public_failing_tests"`
	PublicRejected    bool     `json:"public_rejected"`
	BlockingTriggered []string `json:"blocking_triggered"`
	BuildError        string   `json:"build_error,omitempty"`
}

type mutantReport struct {
	GeneratedBy string         `json:"generated_by"`
	Base        string         `json:"base"`
	Mutants     []mutantResult `json:"mutants"`
	AllRejected bool           `json:"all_rejected"`
}

func runMutants(cfg config) {
	base, err := os.MkdirTemp("", "burl-mutants-")
	if err != nil {
		fatal(err)
	}
	defer os.RemoveAll(base)
	starter := filepath.Join(base, "starter")
	if err := copyDir(filepath.Join(cfg.root, "environment", "workspace", "burl"), starter); err != nil {
		fatal(err)
	}
	refTree := filepath.Join(base, "reference")
	copyDir(starter, refTree)
	if err := applyPatch(refTree, filepath.Join(cfg.root, "solution", "reference.patch")); err != nil {
		fatal(err)
	}
	hiddenSrc, err := os.ReadFile(filepath.Join(cfg.root, "tests", "hidden_correctness_test.go"))
	if err != nil {
		fatal(err)
	}
	rep := mutantReport{GeneratedBy: "tools/eval -mode mutants", Base: "reference.patch plus mutant patch", AllRejected: true}
	for _, mp := range listPatches(filepath.Join(cfg.root, cfg.mutantsDir)) {
		name := filepath.Base(mp)
		res := mutantResult{Patch: name, Base: "reference"}
		tree := filepath.Join(base, "m-"+strings.TrimSuffix(name, ".patch"))
		copyDir(refTree, tree)
		if err := applyPatch(tree, mp); err != nil {
			fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tree, "hidden_correctness_test.go"), hiddenSrc, 0o644); err != nil {
			fatal(err)
		}
		raw, errOut, runErr := runCmd(tree, 420*time.Second, "go", "test", "-race", "-count=1", "-timeout", "300s", "-json", "-run", "^TestHidden", "./...")
		passed, failed, out := parseTestEvents(raw)
		res.HiddenFailed = failed
		res.HiddenPassed = []string{fmt.Sprintf("%d", len(passed))}
		hiddenOutput := out + errOut
		if strings.Contains(hiddenOutput, "DATA RACE") {
			res.BlockingTriggered = append(res.BlockingTriggered, "data_race")
		}
		if strings.Contains(hiddenOutput, "panic:") || (runErr != nil && len(passed) == 0 && !strings.Contains(hiddenOutput, "--- FAIL")) {
			res.BlockingTriggered = append(res.BlockingTriggered, "panic_or_crash")
			res.BuildError = firstLines(cleanOutput(hiddenOutput), 4)
		}
		failedSet := map[string]bool{}
		for _, f := range failed {
			failedSet[f] = true
		}
		if failedSet["TestHiddenChunkChecksumMismatch"] || failedSet["TestHiddenWholeChecksumMismatch"] {
			res.BlockingTriggered = append(res.BlockingTriggered, "checksum_failure_reported_success")
		}
		if failedSet["TestHiddenCancellationStopsPromptlyNoArtifact"] {
			res.BlockingTriggered = append(res.BlockingTriggered, "cancellation_leaves_visible_artifact")
		}
		if failedSet["TestHiddenOldSuccessPreserved"] {
			res.BlockingTriggered = append(res.BlockingTriggered, "overwrites_previous_success")
		}
		if failedSet["TestHiddenConcurrencyLimit"] {
			res.BlockingTriggered = append(res.BlockingTriggered, "exceeds_worker_concurrency")
		}
		res.HiddenRejected = len(failed) > 0 || len(res.BlockingTriggered) > 0 || runErr != nil
		if len(res.HiddenFailed) == 0 && res.HiddenRejected {
			res.HiddenFailed = []string{"crash_or_race"}
		}

		praw, perr, prunErr := runCmd(tree, 240*time.Second, "go", "test", "-count=1", "-timeout", "180s", "-json", "-run", "^(TestContract|TestPublic)", "./...")
		_, pfailed, pout := parseTestEvents(praw)
		res.PublicFailed = pfailed
		res.PublicRejected = prunErr != nil
		if res.PublicRejected && len(res.PublicFailed) == 0 {
			res.PublicFailed = []string{"build_or_run_failure"}
			if res.BuildError == "" {
				res.BuildError = firstLines(cleanOutput(pout+perr), 4)
			}
		}
		if !res.HiddenRejected {
			rep.AllRejected = false
		}
		rep.Mutants = append(rep.Mutants, res)
	}
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		fatal(err)
	}
	b = append(b, '\n')
	if cfg.out == "" {
		fmt.Print(string(b))
		return
	}
	if err := os.MkdirAll(filepath.Dir(cfg.out), 0o755); err != nil {
		fatal(err)
	}
	if err := os.WriteFile(cfg.out, b, 0o644); err != nil {
		fatal(err)
	}
}
