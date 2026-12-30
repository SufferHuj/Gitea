// Command cisummary parses `go test -json` streams into a GitHub Actions Markdown summary
// and enriches an allure-results directory with environment, category, and executor metadata.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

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

	if dir := strings.TrimSpace(*resultsDir); dir != "" {
		if err := WriteAllureMetadata(dir, strings.TrimSpace(*reportURL), os.Getenv); err != nil {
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
