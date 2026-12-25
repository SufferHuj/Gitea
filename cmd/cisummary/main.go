package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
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

type allureCategory struct {
	Name          string   `json:"name"`
	Description   string   `json:"description,omitempty"`
	MatchedStates []string `json:"matchedStatuses,omitempty"`
	MessageRegex  string   `json:"messageRegex,omitempty"`
}

type allureExecutor struct {
	Name       string `json:"name"`
	Type       string `json:"type"`
	URL        string `json:"url,omitempty"`
	BuildOrder int64  `json:"buildOrder,omitempty"`
	BuildName  string `json:"buildName,omitempty"`
	BuildURL   string `json:"buildUrl,omitempty"`
	ReportName string `json:"reportName,omitempty"`
	ReportURL  string `json:"reportUrl,omitempty"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "cisummary error: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("cisummary", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	resultsDir := fs.String("results-dir", "", "Path to allure-results directory to enrich with environment/categories/executor metadata")
	summaryOut := fs.String("summary-out", os.Getenv("GITHUB_STEP_SUMMARY"), "Markdown output file path (defaults to GITHUB_STEP_SUMMARY, or stdout if empty)")
	reportURL := fs.String("report-url", "", "Public Allure Report URL (e.g. GitHub Pages link)")
	title := fs.String("title", "Go QA Automation — Test Execution Summary", "Heading for the generated Markdown report")

	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	if strings.TrimSpace(*resultsDir) != "" {
		if err := WriteAllureMetadata(strings.TrimSpace(*resultsDir), strings.TrimSpace(*reportURL), os.Getenv); err != nil {
			return fmt.Errorf("write allure metadata: %w", err)
		}
	}

	logFiles := fs.Args()
	if len(logFiles) == 0 {
		return nil
	}

	report, err := ParseJSONLogFiles(logFiles)
	if err != nil {
		return err
	}

	markdown := RenderMarkdownSummary(report, strings.TrimSpace(*title), strings.TrimSpace(*reportURL))
	target := strings.TrimSpace(*summaryOut)
	if target == "" {
		_, writeErr := io.WriteString(stdout, markdown)
		return writeErr
	}

	if err := appendSummaryFile(target, markdown); err != nil {
		return fmt.Errorf("write markdown summary to %q: %w", target, err)
	}
	return nil
}

// ParseJSONLogFiles parses one or more `go test -json` files into a consolidated SuiteReport.
func ParseJSONLogFiles(paths []string) (SuiteReport, error) {
	if len(paths) == 0 {
		return SuiteReport{}, errors.New("no go test -json files provided")
	}

	var readers []io.Reader
	var closers []io.Closer
	defer func() {
		for _, c := range closers {
			_ = c.Close()
		}
	}()

	for _, p := range paths {
		cleaned := filepath.Clean(p)
		f, err := os.Open(cleaned) //nolint:gosec // G304: CLI intentionally opens caller-supplied test log paths.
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
	type pkgAcc struct {
		status  string
		elapsed float64
		tests   []TestCaseResult
	}

	pkgs := make(map[string]*pkgAcc)
	var buildFailed bool

	ensurePkg := func(name string) *pkgAcc {
		if name == "" {
			name = "(unknown)"
		}
		acc, ok := pkgs[name]
		if !ok {
			acc = &pkgAcc{status: "pass"}
			pkgs[name] = acc
		}
		return acc
	}

	for _, stream := range streams {
		if stream == nil {
			continue
		}
		scanner := bufio.NewScanner(stream)
		// Support up to 4 MiB per JSON line so verbose failure dumps never trip bufio.ErrTooLong.
		scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

		lineNo := 0
		for scanner.Scan() {
			lineNo++
			line := bytes.TrimSpace(bytes.TrimPrefix(scanner.Bytes(), []byte("\xef\xbb\xbf")))
			if len(line) == 0 || line[0] != '{' {
				continue
			}

			var ev TestEvent
			if err := json.Unmarshal(line, &ev); err != nil {
				return SuiteReport{}, fmt.Errorf("decode go test -json line %d: %w", lineNo, err)
			}

			if ev.Action == "build-fail" {
				buildFailed = true
				if ev.Package != "" {
					ensurePkg(ev.Package).status = "fail"
				}
				continue
			}

			if ev.Action != "pass" && ev.Action != "fail" && ev.Action != "skip" {
				continue
			}

			acc := ensurePkg(ev.Package)
			if ev.Test == "" {
				acc.elapsed += ev.Elapsed
				acc.status = mergeStatus(acc.status, ev.Action)
				continue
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
		if err := scanner.Err(); err != nil {
			return SuiteReport{}, fmt.Errorf("scan go test -json stream: %w", err)
		}
	}

	pkgNames := make([]string, 0, len(pkgs))
	for name := range pkgs {
		pkgNames = append(pkgNames, name)
	}
	slices.Sort(pkgNames)

	var report SuiteReport
	report.BuildFailed = buildFailed
	var allLeafTests []TestCaseResult

	for _, name := range pkgNames {
		acc := pkgs[name]
		leaves := filterLeafTestResults(acc.tests)

		summary := PackageSummary{
			Package: name,
			Status:  acc.status,
			Elapsed: acc.elapsed,
		}
		for _, tc := range leaves {
			allLeafTests = append(allLeafTests, tc)
			switch tc.Status {
			case "pass":
				summary.Passed++
				report.TotalPassed++
			case "fail":
				summary.Failed++
				summary.Status = "fail"
				report.TotalFailed++
				report.FailedTests = append(report.FailedTests, tc)
			case "skip":
				summary.Skipped++
				report.TotalSkipped++
			}
		}
		report.TotalElapsed += summary.Elapsed
		report.Packages = append(report.Packages, summary)
	}

	slices.SortFunc(allLeafTests, func(a, b TestCaseResult) int {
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
	if len(allLeafTests) > 5 {
		report.SlowestTests = allLeafTests[:5]
	} else {
		report.SlowestTests = allLeafTests
	}

	return report, nil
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

// RenderMarkdownSummary formats a GitHub Actions Step Summary Markdown document from SuiteReport.
func RenderMarkdownSummary(report SuiteReport, title, reportURL string) string {
	if title == "" {
		title = "Go QA Automation — Test Execution Summary"
	}

	verdict := "PASSED"
	if !report.OverallPassed() {
		verdict = "FAILED"
	}
	totalTests := report.TotalPassed + report.TotalFailed + report.TotalSkipped

	var b strings.Builder
	fmt.Fprintf(&b, "## %s — `%s`\n\n", title, verdict)
	if reportURL != "" {
		fmt.Fprintf(&b, "> **Live Allure HTML Report:** [%s](%s)\n\n", reportURL, reportURL)
	}

	fmt.Fprintf(
		&b,
		"- **Total Leaf Tests:** `%d` (`%d` passed, `%d` failed, `%d` skipped)\n",
		totalTests,
		report.TotalPassed,
		report.TotalFailed,
		report.TotalSkipped,
	)
	fmt.Fprintf(&b, "- **Packages Executed:** `%d` | **Cumulative Package Time:** `%.2fs`\n\n", len(report.Packages), report.TotalElapsed)

	b.WriteString("### Package Breakdown\n\n")
	b.WriteString("| Package | Status | Passed | Failed | Skipped | Elapsed |\n")
	b.WriteString("|---|---|---:|---:|---:|---:|\n")
	for _, pkg := range report.Packages {
		fmt.Fprintf(
			&b,
			"| `%s` | `%s` | %d | %d | %d | %.2fs |\n",
			pkg.Package,
			strings.ToUpper(pkg.Status),
			pkg.Passed,
			pkg.Failed,
			pkg.Skipped,
			pkg.Elapsed,
		)
	}

	if len(report.FailedTests) > 0 {
		b.WriteString("\n### Failed Tests\n\n")
		for _, ft := range report.FailedTests {
			fmt.Fprintf(&b, "- `%s` :: `%s` (`%.2fs`)\n", ft.Package, ft.Name, ft.Elapsed)
		}
	}

	if len(report.SlowestTests) > 0 {
		b.WriteString("\n### Top Slowest Tests\n\n")
		b.WriteString("| Test | Package | Duration |\n")
		b.WriteString("|---|---|---:|\n")
		for _, st := range report.SlowestTests {
			fmt.Fprintf(&b, "| `%s` | `%s` | %.2fs |\n", st.Name, st.Package, st.Elapsed)
		}
	}

	return b.String()
}

// WriteAllureMetadata writes `environment.properties`, `categories.json`, and (when CI env vars exist)
// `executor.json` into resultsDir so generated Allure HTML reports include full system context.
func WriteAllureMetadata(resultsDir, reportURL string, getenv func(string) string) error {
	cleanedDir := filepath.Clean(resultsDir)
	if err := os.MkdirAll(cleanedDir, 0o750); err != nil {
		return fmt.Errorf("create allure results dir %q: %w", cleanedDir, err)
	}

	envProps := strings.Join([]string{
		"Go.Runtime=" + runtime.Version(),
		"Host.Platform=" + runtime.GOOS + "/" + runtime.GOARCH,
		"SUT.Gitea=gitea/gitea:28.5.0-rootless",
		"SUT.Database=postgres:16-alpine (triple-enforced read-only gitea_ro + pgx.ReadOnly)",
		"Race.Detector=enabled (CGO_ENABLED=1 -race)",
		"Contract.Validation=go-playground/validator/v10 + live kin-openapi v3",
		"Webhook.Transport=in-process ephemeral receiver (:0) + HMAC-SHA256",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(cleanedDir, "environment.properties"), []byte(envProps), 0o600); err != nil {
		return fmt.Errorf("write environment.properties: %w", err)
	}

	categories := []allureCategory{
		{
			Name:          "Contract & OpenAPI Schema Violations",
			MatchedStates: []string{"failed", "broken"},
			MessageRegex:  "(?is).*(openapi|schema|validate|dto|swagger).*",
		},
		{
			Name:          "Auth, RBAC & BOLA Security Boundaries",
			MatchedStates: []string{"failed"},
			MessageRegex:  "(?is).*(401|403|404|permission|scope|token|bola).*",
		},
		{
			Name:          "PostgreSQL State & Read-Only Guard Failures",
			MatchedStates: []string{"failed", "broken"},
			MessageRegex:  "(?is).*(postgres|pgx|sqlstate|read-only|hook_task|public\\.).*",
		},
		{
			Name:          "Async Webhook & HMAC-SHA256 Failures",
			MatchedStates: []string{"failed", "broken"},
			MessageRegex:  "(?is).*(X-Gitea-Signature|HMAC|await webhook delivery|dropped deliveries).*",
		},
		{
			Name:          "Concurrency, Race & TOCTOU Assertions",
			MatchedStates: []string{"failed", "broken"},
			MessageRegex:  "(?is).*(histogram|winner|contiguous|cross-talk|DATA RACE).*",
		},
	}
	catBytes, err := marshalJSONPretty(categories)
	if err != nil {
		return fmt.Errorf("marshal categories.json: %w", err)
	}
	if err := os.WriteFile(filepath.Join(cleanedDir, "categories.json"), catBytes, 0o600); err != nil {
		return fmt.Errorf("write categories.json: %w", err)
	}

	if getenv == nil {
		return nil
	}
	serverURL := strings.TrimRight(strings.TrimSpace(getenv("GITHUB_SERVER_URL")), "/")
	repo := strings.TrimSpace(getenv("GITHUB_REPOSITORY"))
	runID := strings.TrimSpace(getenv("GITHUB_RUN_ID"))
	runNumStr := strings.TrimSpace(getenv("GITHUB_RUN_NUMBER"))

	if serverURL != "" && repo != "" && runID != "" {
		var buildOrder int64
		_, _ = fmt.Sscanf(runNumStr, "%d", &buildOrder)

		execMeta := allureExecutor{
			Name:       "GitHub Actions",
			Type:       "github",
			URL:        serverURL,
			BuildOrder: buildOrder,
			BuildName:  fmt.Sprintf("CI Run #%s (%s)", runNumStr, runID),
			BuildURL:   fmt.Sprintf("%s/%s/actions/runs/%s", serverURL, repo, runID),
			ReportName: "Gitea Go QA Automation — Allure Report",
			ReportURL:  reportURL,
		}
		execBytes, marshalErr := marshalJSONPretty(execMeta)
		if marshalErr != nil {
			return fmt.Errorf("marshal executor.json: %w", marshalErr)
		}
		if writeErr := os.WriteFile(filepath.Join(cleanedDir, "executor.json"), execBytes, 0o600); writeErr != nil {
			return fmt.Errorf("write executor.json: %w", writeErr)
		}
	}

	return nil
}

func marshalJSONPretty(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func appendSummaryFile(path, content string) error {
	cleaned := filepath.Clean(path)
	if dir := filepath.Dir(cleaned); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o750); err != nil { //nolint:gosec // G703: GITHUB_STEP_SUMMARY parent directory comes from CI runner environment or CLI flag.
			return err
		}
	}
	f, err := os.OpenFile(cleaned, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // G304,G703: GITHUB_STEP_SUMMARY path is provided by CI runner or CLI flag.
	if err != nil {
		return err
	}
	defer func() {
		_ = f.Close()
	}()
	_, err = f.WriteString(content + "\n")
	return err
}
