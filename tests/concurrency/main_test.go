package concurrency_test

import (
	"os"
	"testing"

	"github.com/SufferHuj/Gitea/internal/harness"
)

var suite harness.Harness

func TestMain(m *testing.M) {
	os.Exit(suite.Run(m, harness.WithDB(), harness.WithWebhooks(), harness.WithNoRetry()))
}
