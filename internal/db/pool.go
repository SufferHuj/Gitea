package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultMaxPoolConns int32 = 4

// forbiddenSQLKeywords lists mutating/administrative SQL verbs disallowed anywhere in a read-only query.
// Note: table-compatible nouns like `comment` (`public.comment`) are intentionally excluded because
// top-level `COMMENT ON` is already rejected by the `SELECT`/`WITH` leading-verb requirement.
var forbiddenSQLKeywords = map[string]struct{}{
	"insert":     {},
	"update":     {},
	"delete":     {},
	"merge":      {},
	"into":       {},
	"drop":       {},
	"alter":      {},
	"create":     {},
	"truncate":   {},
	"grant":      {},
	"revoke":     {},
	"copy":       {},
	"call":       {},
	"do":         {},
	"set":        {},
	"reset":      {},
	"lock":       {},
	"vacuum":     {},
	"analyze":    {},
	"reindex":    {},
	"execute":    {},
	"prepare":    {},
	"deallocate": {},
	"listen":     {},
	"notify":     {},
	"discard":    {},
}

// Store wraps a bounded pgxpool.Pool connected as the read-only `gitea_ro` database role.
// Every query passes through a Go-side SELECT-only guard AND executes inside a `pgx.ReadOnly` transaction.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore opens a bounded connection pool to PostgreSQL and verifies read-only connectivity.
func NewStore(ctx context.Context, readOnlyDSN string, maxConns int32) (*Store, error) {
	poolCfg, err := pgxpool.ParseConfig(readOnlyDSN)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	if maxConns <= 0 {
		maxConns = defaultMaxPoolConns
	}
	poolCfg.MaxConns = maxConns
	poolCfg.MinConns = 0
	poolCfg.MaxConnLifetime = 10 * time.Minute
	poolCfg.MaxConnIdleTime = 2 * time.Minute

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create pgxpool: %w", err)
	}

	store := &Store{pool: pool}
	if err := store.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping read-only postgres store: %w", err)
	}
	return store, nil
}

// Close releases all pooled PostgreSQL connections.
func (s *Store) Close() {
	if s != nil && s.pool != nil {
		s.pool.Close()
	}
}

// Ping verifies database liveness inside an explicit read-only transaction.
func (s *Store) Ping(ctx context.Context) error {
	const q = `SELECT 1`
	return s.WithReadOnlyTx(ctx, q, func(tx pgx.Tx) error {
		var one int
		return tx.QueryRow(ctx, q).Scan(&one)
	})
}

// WithReadOnlyTx validates that query is strictly read-only (`SELECT` / non-mutating `WITH ... SELECT`)
// and runs fn inside a PostgreSQL `BEGIN READ ONLY` transaction.
func (s *Store) WithReadOnlyTx(ctx context.Context, query string, fn func(tx pgx.Tx) error) error {
	if err := ValidateReadOnlySQL(query); err != nil {
		return err
	}
	if s == nil || s.pool == nil {
		return errors.New("db store is nil")
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin read-only tx: %w", err)
	}
	defer func() {
		_ = tx.Rollback(ctx)
	}()

	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit read-only tx: %w", err)
	}
	return nil
}

// ValidateReadOnlySQL enforces at the Go layer that a SQL statement starts with `SELECT` or `WITH`,
// contains no stacked statements (`;`), and contains no DML/DDL/session-mutating keywords outside quotes
// (blocking `SELECT ... INTO`, `FOR UPDATE`, and data-modifying CTEs such as `WITH d AS (DELETE ...) SELECT *`).
func ValidateReadOnlySQL(query string) error {
	tokens, hasMidSemicolon, err := tokenizeUnquotedSQL(query)
	if err != nil {
		return err
	}
	if hasMidSemicolon {
		return errors.New("sql read-only guard: stacked SQL statements (';') are forbidden")
	}
	if len(tokens) == 0 {
		return errors.New("sql read-only guard: empty SQL query")
	}

	first := tokens[0]
	if first != "select" && first != "with" {
		return fmt.Errorf("sql read-only guard: query must start with SELECT or WITH, got %q", strings.ToUpper(first))
	}

	for _, tok := range tokens {
		if _, forbidden := forbiddenSQLKeywords[tok]; forbidden {
			return fmt.Errorf("sql read-only guard: forbidden mutating keyword %q detected", strings.ToUpper(tok))
		}
	}
	return nil
}

func tokenizeUnquotedSQL(sqlText string) ([]string, bool, error) {
	var (
		tokens            []string
		cur               strings.Builder
		sawSemicolon      bool
		sawTokenAfterSemi bool
	)

	flushToken := func() {
		if cur.Len() == 0 {
			return
		}
		if sawSemicolon {
			sawTokenAfterSemi = true
		}
		tokens = append(tokens, strings.ToLower(cur.String()))
		cur.Reset()
	}

	n := len(sqlText)
	for i := 0; i < n; i++ {
		ch := sqlText[i]

		// Line comment `-- ...`
		if ch == '-' && i+1 < n && sqlText[i+1] == '-' {
			flushToken()
			i += 2
			for i < n && sqlText[i] != '\n' {
				i++
			}
			continue
		}

		// Block comment `/* ... */`
		if ch == '/' && i+1 < n && sqlText[i+1] == '*' {
			flushToken()
			end := strings.Index(sqlText[i+2:], "*/")
			if end == -1 {
				return nil, false, errors.New("sql read-only guard: unterminated block comment")
			}
			i += end + 3
			continue
		}

		// Single-quoted string literal `'...'` (handles doubled `''`)
		if ch == '\'' {
			flushToken()
			if sawSemicolon {
				sawTokenAfterSemi = true
			}
			i++
			closed := false
			for i < n {
				if sqlText[i] == '\'' {
					if i+1 < n && sqlText[i+1] == '\'' {
						i += 2
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false, errors.New("sql read-only guard: unterminated string literal")
			}
			continue
		}

		// Double-quoted identifier `"..."` (e.g. `public."user"`, handles doubled `""`)
		if ch == '"' {
			flushToken()
			if sawSemicolon {
				sawTokenAfterSemi = true
			}
			i++
			closed := false
			for i < n {
				if sqlText[i] == '"' {
					if i+1 < n && sqlText[i+1] == '"' {
						i += 2
						continue
					}
					closed = true
					break
				}
				i++
			}
			if !closed {
				return nil, false, errors.New("sql read-only guard: unterminated quoted identifier")
			}
			continue
		}

		// PostgreSQL dollar-quoted string literal `$$...$$` or `$tag$...$tag$` (not positional `$1`).
		if ch == '$' {
			if tag, ok := matchDollarQuoteTag(sqlText, i); ok {
				flushToken()
				if sawSemicolon {
					sawTokenAfterSemi = true
				}
				afterOpen := i + len(tag)
				endRel := strings.Index(sqlText[afterOpen:], tag)
				if endRel == -1 {
					return nil, false, errors.New("sql read-only guard: unterminated dollar-quoted literal")
				}
				i = afterOpen + endRel + len(tag) - 1
				continue
			}
		}

		if ch == ';' {
			flushToken()
			if sawSemicolon {
				sawTokenAfterSemi = true
			}
			sawSemicolon = true
			continue
		}

		if isASCIIIdentChar(ch) {
			cur.WriteByte(ch)
			continue
		}

		flushToken()
		if !isASCIISpace(ch) && sawSemicolon {
			sawTokenAfterSemi = true
		}
	}
	flushToken()

	return tokens, sawTokenAfterSemi, nil
}

func matchDollarQuoteTag(s string, pos int) (string, bool) {
	if pos+1 >= len(s) || s[pos] != '$' {
		return "", false
	}
	if s[pos+1] == '$' {
		return "$$", true
	}
	// Positional parameters like `$1` start with a digit and are NOT dollar-quote tags.
	if !isASCIIIdentStart(s[pos+1]) {
		return "", false
	}
	for j := pos + 2; j < len(s); j++ {
		if s[j] == '$' {
			return s[pos : j+1], true
		}
		if !isASCIIIdentChar(s[j]) {
			return "", false
		}
	}
	return "", false
}

func isASCIIIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}

func isASCIIIdentChar(b byte) bool {
	return isASCIIIdentStart(b) || (b >= '0' && b <= '9')
}

func isASCIISpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' || b == '\v'
}
