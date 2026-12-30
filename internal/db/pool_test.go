package db_test

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/db"
)

func TestValidateReadOnlySQL_AllowsSafeSelectCommentTableAndDollarLiterals(t *testing.T) {
	t.Parallel()

	allowed := []string{
		`SELECT id, lower_name, is_admin FROM public."user" WHERE lower_name = $1`,
		`SELECT id, issue_id, content FROM public.comment WHERE issue_id = $1`,
		`  -- leading comment with UTF-8: проверка комментария
		   SELECT id, title FROM public.issue WHERE content LIKE '%delete; drop table%';`,
		`SELECT $$DELETE FROM public.issue;$$ AS literal_sample WHERE $1 = 1`,
		`SELECT 'it''s ok; DELETE' AS esc, "weird""col" FROM public."user" WHERE id = $1`,
		`/* block comment */ WITH open_issues AS (
			SELECT id, repo_id FROM public.issue WHERE is_closed = false
		) SELECT count(*) FROM open_issues`,
	}

	for _, q := range allowed {
		require.NoError(t, db.ValidateReadOnlySQL(q), "expected query to pass guard: %s", q)
	}
}

func TestValidateReadOnlySQL_RejectsMutationsStackedQueriesAndModifyingCTEs(t *testing.T) {
	t.Parallel()

	rejected := []struct {
		name        string
		sql         string
		errContains string
	}{
		{
			name:        "empty query",
			sql:         "   -- only comment\n ",
			errContains: "empty",
		},
		{
			name:        "direct DELETE",
			sql:         `DELETE FROM public."user" WHERE id = 1`,
			errContains: "must start with SELECT or WITH",
		},
		{
			name:        "direct COMMENT ON DDL",
			sql:         `COMMENT ON TABLE public.issue IS 'mutated'`,
			errContains: "must start with SELECT or WITH",
		},
		{
			name:        "session SET override",
			sql:         `SET transaction_read_only = off`,
			errContains: "must start with SELECT or WITH",
		},
		{
			name:        "data-modifying DELETE CTE",
			sql:         `WITH purged AS (DELETE FROM public.issue RETURNING id) SELECT * FROM purged`,
			errContains: "DELETE",
		},
		{
			name:        "data-modifying MERGE CTE",
			sql:         `WITH upserted AS (MERGE INTO public.issue USING public.issue ON true WHEN MATCHED THEN DO NOTHING) SELECT 1`,
			errContains: "MERGE",
		},
		{
			name:        "SELECT INTO table creation",
			sql:         `SELECT id INTO evil_copy FROM public.issue`,
			errContains: "INTO",
		},
		{
			name:        "SELECT FOR UPDATE row lock",
			sql:         `SELECT id FROM public.issue FOR UPDATE`,
			errContains: "UPDATE",
		},
		{
			name:        "stacked SQL injection attempt",
			sql:         `SELECT 1; DROP TABLE public.repository`,
			errContains: "stacked",
		},
		{
			name:        "unterminated dollar-quoted literal",
			sql:         `SELECT $tag$unclosed literal`,
			errContains: "unterminated dollar-quoted",
		},
		{
			name:        "unterminated block comment",
			sql:         `SELECT 1 /* unclosed comment`,
			errContains: "unterminated block comment",
		},
		{
			name:        "unterminated string literal",
			sql:         `SELECT 'unclosed string`,
			errContains: "unterminated string literal",
		},
		{
			name:        "unterminated quoted identifier",
			sql:         `SELECT "unclosed_ident FROM public.issue`,
			errContains: "unterminated quoted identifier",
		},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := db.ValidateReadOnlySQL(tc.sql)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.errContains)
		})
	}
}

func TestStore_WithReadOnlyTx_BlocksMutatingSQLBeforeTouchingPool(t *testing.T) {
	t.Parallel()

	var zeroStore db.Store
	called := false
	err := zeroStore.WithReadOnlyTx(t.Context(), `DELETE FROM public.issue`, func(_ pgx.Tx) error {
		called = true
		return nil
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sql read-only guard")
	assert.False(t, called)

	// Valid SELECT reaches pool check and fails cleanly on uninitialized zero Store.
	nilStoreErr := zeroStore.WithReadOnlyTx(t.Context(), `SELECT 1`, func(_ pgx.Tx) error {
		return nil
	})
	require.Error(t, nilStoreErr)
	assert.Contains(t, nilStoreErr.Error(), "db store is nil")
}
