package api_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/SufferHuj/qa-go-gitea/internal/harness"
)

var suite *harness.Harness

func TestMain(m *testing.M) {
	os.Exit(runSuite(m))
}

func runSuite(m *testing.M) int {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	h, err := harness.New(ctx, harness.WithOpenAPI())
	if err != nil {
		fmt.Fprintf(os.Stderr, "api TestMain harness bootstrap failed: %v\n", err)
		return 1
	}
	defer h.Close()

	suite = h
	return m.Run()
}
