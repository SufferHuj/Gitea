package contract

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"github.com/go-playground/validator/v10"
)

// Validator wraps go-playground/validator/v10 with JSON tag field resolution
// so contract failures report API field names instead of Go struct identifiers.
type Validator struct {
	engine *validator.Validate
}

var defaultValidator = sync.OnceValue(func() *Validator {
	return NewValidator()
})

// NewValidator constructs a concurrency-safe DTO validator with custom domain tags.
func NewValidator() *Validator {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.RegisterTagNameFunc(func(fld reflect.StructField) string {
		name, _, _ := strings.Cut(fld.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			return fld.Name
		}
		return name
	})
	_ = v.RegisterValidation("hexcolor6", validateHexColor6)
	return &Validator{engine: v}
}

func validateHexColor6(fl validator.FieldLevel) bool {
	s := strings.TrimPrefix(fl.Field().String(), "#")
	if len(s) != 6 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// Validate checks struct or slice-of-struct invariants annotated with `validate:"..."` tags.
// Non-struct primitives or nil values are ignored safely.
func (v *Validator) Validate(target any) error {
	if target == nil {
		return nil
	}
	rv := reflect.ValueOf(target)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}

	switch rv.Kind() {
	case reflect.Struct:
		if err := v.engine.Struct(rv.Interface()); err != nil {
			return formatValidationError(err)
		}
	case reflect.Slice, reflect.Array:
		for i := range rv.Len() {
			elem := rv.Index(i)
			for elem.Kind() == reflect.Pointer && !elem.IsNil() {
				elem = elem.Elem()
			}
			if elem.Kind() == reflect.Struct {
				if err := v.engine.Struct(elem.Interface()); err != nil {
					return fmt.Errorf("element[%d]: %w", i, formatValidationError(err))
				}
			}
		}
	}
	return nil
}

// DefaultValidator returns the shared concurrency-safe Validator singleton.
func DefaultValidator() *Validator {
	return defaultValidator()
}

// ValidateStruct validates target using the shared thread-safe default Validator instance.
func ValidateStruct(target any) error {
	return defaultValidator().Validate(target)
}

func formatValidationError(err error) error {
	var fieldErrs validator.ValidationErrors
	if !errors.As(err, &fieldErrs) {
		return fmt.Errorf("contract validation failed: %w", err)
	}
	parts := make([]string, 0, len(fieldErrs))
	for _, fe := range fieldErrs {
		if fe.Param() != "" {
			parts = append(parts, fmt.Sprintf("%s failed %q (%s)", fe.Namespace(), fe.Tag(), fe.Param()))
		} else {
			parts = append(parts, fmt.Sprintf("%s failed %q", fe.Namespace(), fe.Tag()))
		}
	}
	return fmt.Errorf("dto contract violation: %s", strings.Join(parts, "; "))
}
