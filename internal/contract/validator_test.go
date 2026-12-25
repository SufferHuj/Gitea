package contract_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/qa-go-gitea/internal/contract"
)

type sampleUserDTO struct {
	ID    int64  `json:"id"    validate:"required,gt=0"`
	Login string `json:"login" validate:"required,min=3"`
	Email string `json:"email" validate:"required,email"`
	State string `json:"state" validate:"oneof=open closed"`
}

func TestValidateStruct_PassesValidDTOAndSlice(t *testing.T) {
	t.Parallel()

	dto := sampleUserDTO{
		ID:    42,
		Login: "qa-user",
		Email: "qa-user@example.local",
		State: "open",
	}
	require.NoError(t, contract.ValidateStruct(dto))
	require.NoError(t, contract.ValidateStruct(&dto))
	require.NoError(t, contract.ValidateStruct([]sampleUserDTO{dto}))
	require.NoError(t, contract.ValidateStruct(nil))
}

func TestValidateStruct_ReportsJSONFieldNamesOnViolation(t *testing.T) {
	t.Parallel()

	bad := sampleUserDTO{
		ID:    0,
		Login: "ab",
		Email: "not-an-email",
		State: "invalid",
	}

	err := contract.ValidateStruct(bad)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "id")
	assert.Contains(t, err.Error(), "login")
	assert.Contains(t, err.Error(), "email")
	assert.Contains(t, err.Error(), "state")

	sliceErr := contract.ValidateStruct([]sampleUserDTO{bad})
	require.Error(t, sliceErr)
	assert.Contains(t, sliceErr.Error(), "element[0]")
}
