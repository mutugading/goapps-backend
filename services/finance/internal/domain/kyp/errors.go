// Package kyp holds the KYP (Know Your Product) domain: master data (process types,
// classifications, material types) and, in later tasks, the KYP document.
package kyp

import "errors"

// Domain errors for KYP master data.
var (
	// ErrProcessTypeNotFound is returned when a process type does not exist.
	ErrProcessTypeNotFound = errors.New("kyp process type not found")
	// ErrClassificationNotFound is returned when a classification does not exist.
	ErrClassificationNotFound = errors.New("kyp classification not found")
	// ErrMaterialTypeNotFound is returned when a material type does not exist.
	ErrMaterialTypeNotFound = errors.New("kyp material type not found")
	// ErrAlreadyExists is returned when a code is already used.
	ErrAlreadyExists = errors.New("kyp master code already exists")
	// ErrEmptyCode is returned when the code is empty.
	ErrEmptyCode = errors.New("code cannot be empty")
	// ErrInvalidCode is returned when the code is not upper-case [A-Z][A-Z0-9_ -]* or exceeds 30 chars.
	ErrInvalidCode = errors.New("code must match ^[A-Z][A-Z0-9_ -]*$ and be at most 30 characters")
	// ErrEmptyName is returned when the name is empty.
	ErrEmptyName = errors.New("name cannot be empty")
	// ErrNameTooLong is returned when the name exceeds 100 characters.
	ErrNameTooLong = errors.New("name must be at most 100 characters")
	// ErrInvalidSortOrder is returned when the sort order is outside 0..10000.
	ErrInvalidSortOrder = errors.New("sort order must be between 0 and 10000")
	// ErrInvalidParam is returned when a parameter template row is invalid.
	ErrInvalidParam = errors.New("invalid parameter template row")
	// ErrTooManyParams is returned when a template has more than MaxTemplateParams rows.
	ErrTooManyParams = errors.New("parameter template has too many rows (max 50)")
	// ErrInvalidField is returned when a relevant field is not one of the allowed attribute fields.
	ErrInvalidField = errors.New("invalid relevant field")
	// ErrTooManyFields is returned when a material type lists more fields than allowed.
	ErrTooManyFields = errors.New("too many relevant fields (max 8)")
	// ErrDuplicateField is returned when a relevant field is listed twice.
	ErrDuplicateField = errors.New("duplicate relevant field")
	// ErrEmptyActor is returned when the acting user is empty.
	ErrEmptyActor = errors.New("created_by/updated_by cannot be empty")
)
