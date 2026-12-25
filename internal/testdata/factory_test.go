package testdata_test

import (
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/qa-go-gitea/internal/testdata"
)

func TestFactories_ConcurrentUniqueness(t *testing.T) {
	t.Parallel()

	const workers = 32
	results := make([]string, workers)

	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, pass := testdata.NewUserRequest("RBAC_User!")
			if pass == "" {
				return
			}
			results[idx] = req.Username
		}(i)
	}
	wg.Wait()

	seen := make(map[string]struct{}, workers)
	for _, u := range results {
		require.NotEmpty(t, u)
		assert.Contains(t, u, "qa-rbac-user-")
		assert.NotContains(t, u, "--")
		_, exists := seen[u]
		assert.False(t, exists, "duplicate generated username: %s", u)
		seen[u] = struct{}{}
	}
}

func TestUniqueSlug_NeverProducesConsecutiveDashesOnBoundaryTruncation(t *testing.T) {
	t.Parallel()

	edgePrefixes := []string{
		"abcde-test",     // "org-abcde-test"[:10] would end with "-" without trimming
		"123456789-rest", // 10th char is "-"
		"---___---",      // all separators -> fallback "item"
		"",
	}

	for _, p := range edgePrefixes {
		userSlug := testdata.UniqueUsername(p)
		orgSlug := testdata.UniqueOrgName(p)
		assert.NotContains(t, userSlug, "--", "prefix %q produced consecutive dashes in %q", p, userSlug)
		assert.NotContains(t, orgSlug, "--", "prefix %q produced consecutive dashes in %q", p, orgSlug)
	}
}
