// schemadomain.go — the multi-schema guard + resolution layer, go port.
//
// Port of the python mirror `primebrick-v3-dal-py/src/primebrick_dal/
// schema_domain.py` (itself the port of the TS reference). Contract truth:
// configure validates at construction (non-empty schemas, ident shape
// ^[a-z_][a-z0-9_]*$ for schemas AND sharedTables — violations throw
// verbatim before any resolution exists); resolve: the explicit entity
// schema pin wins, otherwise the domain primary, otherwise the legacy
// fallback "public" when NO domain is configured; a pinned/extracted schema
// outside the declared domain throws — UNLESS the table is shared.
package dal

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
)

var schemaIdentRe = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

const schemaIdentMessage = `/^[a-z_][a-z0-9_]*$/`

var platformSharedTables = map[string]bool{
	"user_profiles": true, "translations": true, "service_registry": true,
}

// SchemaDomainViolationError mirrors the reference error — carries the
// cross-language vocabulary name and code for the error projection.
type SchemaDomainViolationError struct {
	Message string
	Details map[string]any
}

func (e *SchemaDomainViolationError) Error() string { return e.Message }

// SchemaDomainViolationName is the js_name wire vocabulary.
const SchemaDomainViolationName = "SchemaDomainViolationError"

// SchemaDomainViolationCode is the contractual error code.
const SchemaDomainViolationCode = "SCHEMA_DOMAIN_VIOLATION"

// SchemaDomain is the configured multi-schema domain — declaration order,
// primary is schemas[0].
type SchemaDomain struct {
	Allowed      []string
	Primary      string
	SharedTables map[string]bool
}

// SortedSharedTables renders the shared-table inventory sorted — the
// configure outcome projection shape.
func (d *SchemaDomain) SortedSharedTables() []string {
	out := make([]string, 0, len(d.SharedTables))
	for t := range d.SharedTables {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// ConfigureSchemaDomain — construction-time validation with the verbatim
// violation vocabulary. The go port is instance-based (no global mutable
// domain — the reference module global is a process-singleton seam the
// adapter owns, never the library).
func ConfigureSchemaDomain(schemas []string, sharedTables []string) (*SchemaDomain, error) {
	if len(schemas) == 0 {
		return nil, &SchemaDomainViolationError{Message: "DalConfig.schemas must be a non-empty array of schema names"}
	}
	bad := []string{}
	for _, s := range schemas {
		if !schemaIdentRe.MatchString(s) {
			bad = append(bad, s)
		}
	}
	if len(bad) > 0 {
		return nil, &SchemaDomainViolationError{
			Message: fmt.Sprintf("DalConfig.schemas contains invalid name(s) [%s] — must match %s", strings.Join(bad, ", "), schemaIdentMessage),
		}
	}
	badTables := []string{}
	for _, t := range sharedTables {
		if !schemaIdentRe.MatchString(t) {
			badTables = append(badTables, t)
		}
	}
	if len(badTables) > 0 {
		return nil, &SchemaDomainViolationError{
			Message: fmt.Sprintf("DalConfig.sharedTables contains invalid name(s) [%s] — must match %s", strings.Join(badTables, ", "), schemaIdentMessage),
		}
	}
	shared := map[string]bool{}
	for t := range platformSharedTables {
		shared[t] = true
	}
	for _, t := range sharedTables {
		shared[t] = true
	}
	allowed := make([]string, len(schemas))
	copy(allowed, schemas)
	return &SchemaDomain{Allowed: allowed, Primary: schemas[0], SharedTables: shared}, nil
}

// ResolveEntitySchema — the pin wins, then the domain primary, then the
// legacy fallback. Outside-domain schemas throw — shared tables exempt.
// A nil domain renders the guard deliberately inert (standalone tooling).
func ResolveEntitySchema(domain *SchemaDomain, tableSchema string, hasPin bool, tableName string, fallback string) (string, error) {
	effective := tableSchema
	if !hasPin {
		if domain != nil {
			effective = domain.Primary
		} else {
			effective = fallback
		}
	}
	if domain != nil {
		inAllowed := false
		for _, s := range domain.Allowed {
			if s == effective {
				inAllowed = true
				break
			}
		}
		if !inAllowed {
			if tableName == "" || !domain.SharedTables[tableName] {
				return "", &SchemaDomainViolationError{
					Message: fmt.Sprintf("entity targets schema \"%s\" which is outside the declared domain [%s]", effective, strings.Join(domain.Allowed, ", ")),
					Details: map[string]any{"schema": effective, "allowed": domain.Allowed},
				}
			}
		}
	}
	return effective, nil
}
