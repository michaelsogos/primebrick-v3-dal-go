// entityfieldvalidator.go — port of primebrick-v3-sdk/src/http/
// entity-field-validator.ts through the python mirror sdk-py
// entity_field_validator.py, verbatim semantics.
//
// Provisional home ledgered in GO-W06: the reference artifact lives in the
// SDK layer and sdk-go does not exist yet — the pure function lands here
// beside errormap.go under the same migration-on-sdk-go-birth contract.
// The machine depends only on core.CheckEntityFields; migration is mechanical.
//
// entityFieldValidator(meta) validates the {entity, translations?} write
// envelope strictly and runs the SAME predicates the form binds into zod —
// meta-declared field rules enforced server-side without per-service wiring.
// assertDerivedEntityFields is the entity CONTRACT: it can never be bypassed
// by declaring an explicit schema, and runs on the RAW wire entity (the
// predicate reads wire values, never coerced ones).

package dal

import (
	"fmt"

	core "github.com/michaelsogos/primebrick-v3-core-go/v3"
)

// ValidationError — stable machine code surfaced in the RFC 7807 body; FE
// error handling keys off InternalCode, never off the message.
type ValidationError struct {
	Message      string
	Name         string
	InternalCode string
	Extra        map[string]any
}

func (e *ValidationError) Error() string { return e.Message }

// NewValidationError — the constructor mirror: internal_code defaults to
// VALIDATION_ERROR (the envelope shape errors carry it implicitly).
func NewValidationError(message, internalCode string, extra map[string]any) *ValidationError {
	if internalCode == "" {
		internalCode = "VALIDATION_ERROR"
	}
	return &ValidationError{
		Message:      message,
		Name:         "ValidationError",
		InternalCode: internalCode,
		Extra:        extra,
	}
}

func summarizeIssues(issues []core.FieldIssue) string {
	shown := ""
	limit := len(issues)
	if limit > 3 {
		limit = 3
	}
	for i := 0; i < limit; i++ {
		if i > 0 {
			shown += "; "
		}
		shown += issues[i].Path + ": " + issues[i].Message
	}
	if len(issues) > 3 {
		return fmt.Sprintf("%s (+%d more)", shown, len(issues)-3)
	}
	return shown
}

func issuesExtra(issues []core.FieldIssue) map[string]any {
	arr := make([]any, len(issues))
	for i, iss := range issues {
		arr[i] = map[string]any{"path": iss.Path, "code": iss.Code, "message": iss.Message}
	}
	return map[string]any{"issues": arr}
}

func validationFailure(issues []core.FieldIssue) *ValidationError {
	return NewValidationError(
		"Entity validation failed: "+summarizeIssues(issues),
		"VALIDATION_ERROR",
		issuesExtra(issues),
	)
}

// EntityFieldValidate — validates the write envelope strictly. Returns the
// {"entity": ...} result map, or the typed ValidationError.
func EntityFieldValidate(meta map[string]any, body any, partial bool) (map[string]any, *ValidationError) {
	bodyMap, ok := body.(map[string]any)
	if !ok {
		return nil, NewValidationError("Body must be the { entity } envelope", "", nil)
	}
	for key := range bodyMap {
		if key != "entity" && key != "translations" {
			return nil, NewValidationError(fmt.Sprintf("Body has unrecognized key %q", key), "", nil)
		}
	}
	entityRaw := bodyMap["entity"]
	entity, ok := entityRaw.(map[string]any)
	if !ok {
		return nil, NewValidationError("Body.entity must be an object", "", nil)
	}
	issues := core.CheckEntityFields(meta, entity, partial, nil)
	if len(issues) > 0 {
		return nil, validationFailure(issues)
	}
	return map[string]any{"entity": entity}, nil
}

// AssertDerivedEntityFields — the entity contract on the RAW wire entity;
// error return mirrors the raise, nil means clean.
func AssertDerivedEntityFields(meta, entity map[string]any, partial bool) *ValidationError {
	issues := core.CheckEntityFields(meta, entity, partial, nil)
	if len(issues) > 0 {
		return validationFailure(issues)
	}
	return nil
}
