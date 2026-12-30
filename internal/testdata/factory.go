// Package testdata provides concurrency-safe synthetic data factories backed by gofakeit/v7,
// crypto/rand, and atomic sequence counters for isolated parallel test execution.
package testdata

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/brianvoe/gofakeit/v7"

	"github.com/SufferHuj/Gitea/internal/client"
)

var seqCounter atomic.Uint64

// UniqueSlug builds a collision-free lowercase identifier (`qa-<prefix>-<8hex>-<seq>`)
// safe for concurrent tests across multiple parallel Go test binaries.
func UniqueSlug(prefix string) string {
	clean := sanitizeSlug(prefix)
	if len(clean) > 10 {
		clean = strings.TrimRight(clean[:10], "-")
	}
	if clean == "" {
		clean = "item"
	}
	n := seqCounter.Add(1)
	return fmt.Sprintf("qa-%s-%s-%d", clean, randomHex(4), n)
}

// UniqueUsername generates a valid, non-reserved Gitea username.
func UniqueUsername(prefix string) string {
	return UniqueSlug(prefix)
}

// UniqueOrgName generates a unique Gitea organization identifier.
func UniqueOrgName(prefix string) string {
	return UniqueSlug("org-" + prefix)
}

// UniqueRepoName generates a unique repository name.
func UniqueRepoName(prefix string) string {
	return UniqueSlug("repo-" + prefix)
}

// UniqueBranchName generates a unique Git branch name (`feat/<slug>`).
func UniqueBranchName(prefix string) string {
	return "feat/" + UniqueSlug(prefix)
}

// ValidPassword generates a strong synthetic password satisfying Gitea complexity rules.
func ValidPassword() string {
	return "QaGitea!" + randomHex(6) + "9Z"
}

// NewUserRequest constructs a ready-to-submit AdminCreateUser payload and returns the plaintext password.
func NewUserRequest(prefix string) (client.CreateUserRequest, string) {
	username := UniqueUsername(prefix)
	password := ValidPassword()
	return client.CreateUserRequest{
		Username:           username,
		Email:              username + "@qa-gitea.local",
		Password:           password,
		FullName:           gofakeit.Name(),
		MustChangePassword: new(false),
		SendNotify:         false,
		Visibility:         "public",
	}, password
}

// NewRepoRequest constructs a CreateRepoRequest with realistic synthetic metadata.
func NewRepoRequest(prefix string, private, autoInit bool) client.CreateRepoRequest {
	return client.CreateRepoRequest{
		Name:          UniqueRepoName(prefix),
		Description:   gofakeit.Sentence(6),
		Private:       private,
		AutoInit:      autoInit,
		DefaultBranch: "main",
	}
}

// NewOrgRequest constructs a CreateOrgRequest with the requested visibility (`public`, `limited`, `private`).
func NewOrgRequest(prefix, visibility string) client.CreateOrgRequest {
	if visibility == "" {
		visibility = "private"
	}
	return client.CreateOrgRequest{
		Username:    UniqueOrgName(prefix),
		FullName:    gofakeit.Company(),
		Description: gofakeit.Sentence(5),
		Visibility:  visibility,
	}
}

// NewIssueRequest constructs a CreateIssueRequest with unique title and markdown body.
func NewIssueRequest(prefix string) client.CreateIssueRequest {
	return client.CreateIssueRequest{
		Title: fmt.Sprintf("[%s] %s", UniqueSlug(prefix), gofakeit.Sentence(5)),
		Body:  gofakeit.Paragraph(1, 3, 8, "\n"),
	}
}

// NewLabelRequest constructs a CreateLabelRequest with a valid 6-digit hex color.
func NewLabelRequest(prefix string) client.CreateLabelRequest {
	color := strings.TrimPrefix(gofakeit.HexColor(), "#")
	if len(color) != 6 {
		color = "0075ca"
	}
	return client.CreateLabelRequest{
		Name:        UniqueSlug(prefix),
		Color:       "#" + color,
		Description: gofakeit.Sentence(4),
	}
}

func randomHex(numBytes int) string {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		panic(fmt.Errorf("crypto/rand.Read failed: %w", err))
	}
	return hex.EncodeToString(buf)
}

func sanitizeSlug(s string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		case (r == '-' || r == '_') && !lastDash && b.Len() > 0:
			b.WriteByte('-')
			lastDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}
