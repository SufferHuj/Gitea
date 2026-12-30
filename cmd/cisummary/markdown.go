package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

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
