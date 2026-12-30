package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	scannerInitBufBytes = 64 * 1024
	scannerMaxBufBytes  = 4 * 1024 * 1024
	maxSlowestDisplayed = 5
)

// TestEvent represents a single JSON event emitted by `go test -json`.
type TestEvent struct {
	Time    time.Time `json:"Time"`
	Action  string    `json:"Action"`
	Package string    `json:"Package"`
	Test    string    `json:"Test,omitempty"`
	Elapsed float64   `json:"Elapsed,omitempty"`
	Output  string    `json:"Output,omitempty"`
}

// TestCaseResult holds the final outcome of an individual test execution.
type TestCaseResult struct {
	Package string
	Name    string
	Status  string // pass | fail | skip
	Elapsed float64
}

// PackageSummary aggregates leaf test outcomes and package-level status for one Go package.
type PackageSummary struct {
	Package string
	Status  string // pass | fail | skip
	Elapsed float64
	Passed  int
	Failed  int
	Skipped int
}

// SuiteReport contains the aggregated metrics across one or more `go test -json` streams.
type SuiteReport struct {
	Packages     []PackageSummary
	FailedTests  []TestCaseResult
	SlowestTests []TestCaseResult
	TotalPassed  int
	TotalFailed  int
	TotalSkipped int
	TotalElapsed float64
	BuildFailed  bool
}

// OverallPassed reports whether the entire parsed test run succeeded with zero test or build failures.
func (r SuiteReport) OverallPassed() bool {
	if r.BuildFailed || r.TotalFailed > 0 {
		return false
	}
	for _, pkg := range r.Packages {
		if pkg.Status == "fail" {
			return false
		}
	}
	return len(r.Packages) > 0
}

type packageAccumulator struct {
	status  string
	elapsed float64
	tests   []TestCaseResult
}

// ParseJSONLogFiles parses one or more `go test -json` files into a consolidated SuiteReport.
func ParseJSONLogFiles(paths []string) (SuiteReport, error) {
	if len(paths) == 0 {
		return SuiteReport{}, errors.New("no go test -json files provided")
	}

	readers := make([]io.Reader, 0, len(paths))
	closers := make([]io.Closer, 0, len(paths))
	defer func() {
		for _, c := range closers {
			_ = c.Close()
		}
	}()

	for _, p := range paths {
		cleaned := filepath.Clean(p)
		f, err := os.Open(cleaned)
		if err != nil {
			return SuiteReport{}, fmt.Errorf("open test json log %q: %w", cleaned, err)
		}
		closers = append(closers, f)
		readers = append(readers, f)
	}

	return ParseJSONStreams(readers...)
}

// ParseJSONStreams parses one or more `go test -json` streams into a consolidated SuiteReport,
// counting leaf test executions so parent `t.Run` containers are not double-counted alongside subtests.
func ParseJSONStreams(streams ...io.Reader) (SuiteReport, error) {
	pkgs := make(map[string]*packageAccumulator)
	var buildFailed bool

	for _, stream := range streams {
		if stream == nil {
			continue
		}
		streamBuildFailed, err := scanTestStream(stream, pkgs)
		if err != nil {
			return SuiteReport{}, err
		}
		buildFailed = buildFailed || streamBuildFailed
	}

	return buildSuiteReport(pkgs, buildFailed), nil
}

func scanTestStream(stream io.Reader, pkgs map[string]*packageAccumulator) (bool, error) {
	scanner := bufio.NewScanner(stream)
	// Support up to 4 MiB per JSON line so verbose failure dumps never trip bufio.ErrTooLong.
	scanner.Buffer(make([]byte, scannerInitBufBytes), scannerMaxBufBytes)

	var buildFailed bool
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := bytes.TrimSpace(bytes.TrimPrefix(scanner.Bytes(), []byte("\xef\xbb\xbf")))
		if len(line) == 0 || line[0] != '{' {
			continue
		}

		var ev TestEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			return false, fmt.Errorf("decode go test -json line %d: %w", lineNo, err)
		}
		if ev.Action == "build-fail" {
			buildFailed = true
			if ev.Package != "" {
				ensurePackage(pkgs, ev.Package).status = "fail"
			}
			continue
		}
		recordTerminalEvent(pkgs, ev)
	}
	if err := scanner.Err(); err != nil {
		return false, fmt.Errorf("scan go test -json stream: %w", err)
	}
	return buildFailed, nil
}

func recordTerminalEvent(pkgs map[string]*packageAccumulator, ev TestEvent) {
	if ev.Action != "pass" && ev.Action != "fail" && ev.Action != "skip" {
		return
	}
	acc := ensurePackage(pkgs, ev.Package)
	if ev.Test == "" {
		acc.elapsed += ev.Elapsed
		acc.status = mergeStatus(acc.status, ev.Action)
		return
	}
	acc.tests = append(acc.tests, TestCaseResult{
		Package: ev.Package,
		Name:    ev.Test,
		Status:  ev.Action,
		Elapsed: ev.Elapsed,
	})
	if ev.Action == "fail" {
		acc.status = "fail"
	}
}

func ensurePackage(pkgs map[string]*packageAccumulator, name string) *packageAccumulator {
	if name == "" {
		name = "(unknown)"
	}
	acc, ok := pkgs[name]
	if !ok {
		acc = &packageAccumulator{status: "pass"}
		pkgs[name] = acc
	}
	return acc
}

func buildSuiteReport(pkgs map[string]*packageAccumulator, buildFailed bool) SuiteReport {
	pkgNames := make([]string, 0, len(pkgs))
	for name := range pkgs {
		pkgNames = append(pkgNames, name)
	}
	slices.Sort(pkgNames)

	report := SuiteReport{
		BuildFailed: buildFailed,
		Packages:    make([]PackageSummary, 0, len(pkgNames)),
	}
	var allLeafTests []TestCaseResult

	for _, name := range pkgNames {
		summary, leaves := summarizePackage(name, pkgs[name])
		allLeafTests = append(allLeafTests, leaves...)
		report.TotalPassed += summary.Passed
		report.TotalFailed += summary.Failed
		report.TotalSkipped += summary.Skipped
		report.TotalElapsed += summary.Elapsed
		for _, tc := range leaves {
			if tc.Status == "fail" {
				report.FailedTests = append(report.FailedTests, tc)
			}
		}
		report.Packages = append(report.Packages, summary)
	}

	report.SlowestTests = topSlowestTests(allLeafTests, maxSlowestDisplayed)
	return report
}

func summarizePackage(name string, acc *packageAccumulator) (PackageSummary, []TestCaseResult) {
	leaves := filterLeafTestResults(acc.tests)
	summary := PackageSummary{
		Package: name,
		Status:  acc.status,
		Elapsed: acc.elapsed,
	}
	for _, tc := range leaves {
		switch tc.Status {
		case "pass":
			summary.Passed++
		case "fail":
			summary.Failed++
			summary.Status = "fail"
		case "skip":
			summary.Skipped++
		}
	}
	return summary, leaves
}

func topSlowestTests(tests []TestCaseResult, limit int) []TestCaseResult {
	slices.SortFunc(tests, func(a, b TestCaseResult) int {
		if a.Elapsed > b.Elapsed {
			return -1
		}
		if a.Elapsed < b.Elapsed {
			return 1
		}
		if cmp := strings.Compare(a.Package, b.Package); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.Name, b.Name)
	})
	if len(tests) > limit {
		return tests[:limit]
	}
	return tests
}

func filterLeafTestResults(results []TestCaseResult) []TestCaseResult {
	if len(results) <= 1 {
		return results
	}
	parentPrefixes := make(map[string]struct{}, len(results))
	for _, r := range results {
		for i := range len(r.Name) {
			if r.Name[i] == '/' && i > 0 {
				parentPrefixes[r.Name[:i]] = struct{}{}
			}
		}
	}

	leaves := make([]TestCaseResult, 0, len(results))
	for _, r := range results {
		if _, isParent := parentPrefixes[r.Name]; isParent {
			continue
		}
		leaves = append(leaves, r)
	}
	return leaves
}

func mergeStatus(current, incoming string) string {
	if current == "fail" || incoming == "fail" {
		return "fail"
	}
	if incoming == "skip" && current == "pass" {
		return "skip"
	}
	return "pass"
}
