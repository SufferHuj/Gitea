package contract_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/SufferHuj/Gitea/internal/contract"
)

type sampleUserDTO struct {
	ID    int64  `json:"id"    validate:"required,gt=0"`
	Login string `json:"login" validate:"required,min=3"`
	Email string `json:"email" validate:"required,email"`
	State string `json:"state" validate:"oneof=open closed"`
	Color string `json:"color" validate:"omitempty,hexcolor6"`
}

func TestValidateStruct_PassesValidDTOAndSlice(t *testing.T) {
	t.Parallel()

	dto := sampleUserDTO{
		ID:    42,
		Login: "qa-user",
		Email: "qa-user@example.local",
		State: "open",
		Color: "0075ca",
	}
	require.NoError(t, contract.ValidateStruct(dto))
	dtoWithHash := dto
	dtoWithHash.Color = "#0075CA"
	require.NoError(t, contract.ValidateStruct(dtoWithHash))
	require.NoError(t, contract.ValidateStruct(&dto))
	require.NoError(t, contract.ValidateStruct([]sampleUserDTO{dto}))
	require.NoError(t, contract.ValidateStruct(nil))
}

func TestValidateStruct_RejectsInvalidHexColor6Lengths(t *testing.T) {
	t.Parallel()

	base := sampleUserDTO{
		ID:    1,
		Login: "qa-user",
		Email: "qa-user@example.local",
		State: "open",
	}

	for _, invalidColor := range []string{"a", "12345", "deadbeef1234", "#123", "#zzzzzz"} {
		bad := base
		bad.Color = invalidColor
		err := contract.ValidateStruct(bad)
		require.Error(t, err, "expected color %q to fail hexcolor6 validation", invalidColor)
		assert.Contains(t, err.Error(), "color")
	}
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
