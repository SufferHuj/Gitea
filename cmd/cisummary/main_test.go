package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseJSONStreams_DeduplicatesParentContainersAndHandlesLargeLines(t *testing.T) {
	t.Parallel()

	largeNoise := strings.Repeat("x", 120*1024) // > 64 KiB default bufio.Scanner limit
	streamA := strings.Join([]string{
		`{"Action":"run","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestWebhook_Async"}`,
		`{"Action":"run","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestWebhook_Async/issues"}`,
		`{"Action":"run","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestWebhook_Async/push"}`,
		`{"Action":"output","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestWebhook_Async/issues","Output":"` + largeNoise + `\n"}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestWebhook_Async/issues","Elapsed":1.10}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestWebhook_Async/push","Elapsed":1.45}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestWebhook_Async","Elapsed":0.00}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Elapsed":2.60}`,
	}, "\n")

	streamB := strings.Join([]string{
		`{"Action":"run","Package":"github.com/SufferHuj/Gitea/tests/smoke","Test":"TestSmoke_Healthz"}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/smoke","Test":"TestSmoke_Healthz","Elapsed":0.25}`,
		`{"Action":"run","Package":"github.com/SufferHuj/Gitea/tests/smoke","Test":"TestSmoke_Optional"}`,
		`{"Action":"skip","Package":"github.com/SufferHuj/Gitea/tests/smoke","Test":"TestSmoke_Optional","Elapsed":0.00}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/smoke","Elapsed":0.30}`,
	}, "\n")

	report, err := ParseJSONStreams(strings.NewReader(streamA), strings.NewReader(streamB))
	require.NoError(t, err)
	assert.True(t, report.OverallPassed())
	assert.Equal(t, 3, report.TotalPassed, "parent t.Run container must not be double-counted alongside leaf subtests")
	assert.Zero(t, report.TotalFailed)
	assert.Equal(t, 1, report.TotalSkipped)
	assert.InDelta(t, 2.90, report.TotalElapsed, 0.001)
	require.Len(t, report.Packages, 2)
	require.NotEmpty(t, report.SlowestTests)
	assert.Equal(t, "TestWebhook_Async/push", report.SlowestTests[0].Name)
}

func TestParseJSONStreams_DetectsTestAndBuildFailuresAndRendersMarkdown(t *testing.T) {
	t.Parallel()

	stream := strings.Join([]string{
		`{"Action":"run","Package":"github.com/SufferHuj/Gitea/tests/api","Test":"TestAPI_BOLA"}`,
		`{"Action":"fail","Package":"github.com/SufferHuj/Gitea/tests/api","Test":"TestAPI_BOLA","Elapsed":0.42}`,
		`{"Action":"fail","Package":"github.com/SufferHuj/Gitea/tests/api","Elapsed":0.50}`,
		`{"Action":"build-fail","Package":"github.com/SufferHuj/Gitea/tests/broken"}`,
	}, "\n")

	report, err := ParseJSONStreams(strings.NewReader(stream))
	require.NoError(t, err)
	assert.False(t, report.OverallPassed())
	assert.True(t, report.BuildFailed)
	assert.Equal(t, 1, report.TotalFailed)
	require.Len(t, report.FailedTests, 1)
	assert.Equal(t, "TestAPI_BOLA", report.FailedTests[0].Name)

	md := RenderMarkdownSummary(report, "CI Quality Gate", "https://sufferhuj.github.io/Gitea/")
	assert.Contains(t, md, "## CI Quality Gate — `FAILED`")
	assert.Contains(t, md, "https://sufferhuj.github.io/Gitea/")
	assert.Contains(t, md, "### Failed Tests")
	assert.Contains(t, md, "`github.com/SufferHuj/Gitea/tests/api` :: `TestAPI_BOLA`")
}

func TestWriteAllureMetadata_AndRunCLI(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	resultsDir := filepath.Join(tmpDir, "allure-results")
	summaryFile := filepath.Join(tmpDir, "step-summary.md")
	jsonLogFile := filepath.Join(tmpDir, "unit.jsonl")

	sampleJSONL := strings.Join([]string{
		`{"Action":"run","Package":"github.com/SufferHuj/Gitea/internal/db","Test":"TestValidateReadOnlySQL"}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/internal/db","Test":"TestValidateReadOnlySQL","Elapsed":0.02}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/internal/db","Elapsed":0.05}`,
	}, "\n")
	require.NoError(t, os.WriteFile(jsonLogFile, []byte(sampleJSONL), 0o600))

	fakeEnv := map[string]string{
		"GITHUB_SERVER_URL": "https://github.com",
		"GITHUB_REPOSITORY": "SufferHuj/Gitea",
		"GITHUB_RUN_ID":     "987654321",
		"GITHUB_RUN_NUMBER": "42",
	}
	require.NoError(t, WriteAllureMetadata(resultsDir, "https://sufferhuj.github.io/Gitea/", func(k string) string {
		return fakeEnv[k]
	}))

	envBytes := readTempFile(t, filepath.Join(resultsDir, "environment.properties"))
	assert.Contains(t, string(envBytes), "SUT.Gitea=gitea/gitea:28.5.0-rootless")
	assert.Contains(t, string(envBytes), "Race.Detector=enabled")

	catBytes := readTempFile(t, filepath.Join(resultsDir, "categories.json"))
	assert.NotContains(t, string(catBytes), `\u0026`, "categories.json should not HTML-escape '&'")
	assert.Contains(t, string(catBytes), "Contract & OpenAPI Schema Violations")
	var cats []allureCategory
	require.NoError(t, json.Unmarshal(catBytes, &cats))
	require.Len(t, cats, 5)
	for _, cat := range cats {
		assert.True(t, strings.HasPrefix(cat.MessageRegex, "(?is)"), "category %q must enable case-insensitive DOTALL matching for multiline testify output", cat.Name)
	}

	execBytes := readTempFile(t, filepath.Join(resultsDir, "executor.json"))
	var execMeta allureExecutor
	require.NoError(t, json.Unmarshal(execBytes, &execMeta))
	assert.Equal(t, int64(42), execMeta.BuildOrder)
	assert.Equal(t, "https://github.com/SufferHuj/Gitea/actions/runs/987654321", execMeta.BuildURL)
	assert.Equal(t, "https://sufferhuj.github.io/Gitea/", execMeta.ReportURL)

	var outBuf bytes.Buffer
	err := run([]string{
		"-summary-out", summaryFile,
		"-report-url", "https://sufferhuj.github.io/Gitea/",
		jsonLogFile,
	}, &outBuf)
	require.NoError(t, err)

	summaryBytes := readTempFile(t, summaryFile)
	assert.Contains(t, string(summaryBytes), "`PASSED`")
	assert.Contains(t, string(summaryBytes), "`github.com/SufferHuj/Gitea/internal/db`")
}

func TestParseJSONStreams_DeepNestedSubtestsSlashInNameUTF8BOMAndEdgeErrors(t *testing.T) {
	t.Parallel()

	// Empty stream yields OverallPassed() == false (0 packages executed).
	emptyReport, err := ParseJSONStreams(strings.NewReader(""))
	require.NoError(t, err)
	assert.False(t, emptyReport.OverallPassed())

	// UTF-8 BOM on line 1 (Windows PowerShell Out-File -Encoding utf8), 3-level nested subtests,
	// and a single subtest whose name contains `/` ("head/base").
	bomStream := "\xef\xbb\xbf" + strings.Join([]string{
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestPR/head/base_refs","Elapsed":0.80}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestPR","Elapsed":0.00}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestTree/Group/Leaf","Elapsed":0.40}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestTree/Group","Elapsed":0.00}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Test":"TestTree","Elapsed":0.00}`,
		`{"Action":"pass","Package":"github.com/SufferHuj/Gitea/tests/webhooks","Elapsed":1.25}`,
	}, "\n")

	report, err := ParseJSONStreams(strings.NewReader(bomStream))
	require.NoError(t, err)
	assert.True(t, report.OverallPassed())
	assert.Equal(t, 2, report.TotalPassed, "only leaf tests TestPR/head/base_refs and TestTree/Group/Leaf must be counted")

	var buf bytes.Buffer
	require.Error(t, run([]string{"-unknown-flag"}, &buf))
	require.Error(t, run([]string{filepath.Join(t.TempDir(), "does-not-exist.jsonl")}, &buf))
}

func readTempFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Clean(path)) //nolint:gosec // G304: unit test reads files created inside t.TempDir().
	require.NoError(t, err)
	return data
}
