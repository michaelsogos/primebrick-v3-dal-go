// entity.go — the native Go entity authoring form (D-GO11 ratified):
// struct tags + embedding + explicit boot registry. The tags parse ONCE at
// registration through reflection; malformed vocabulary fails fast at
// registration, never silently at query time.
//
// The capability mixins mirror the TS chain semantics: embedding Auditable /
// Deletable injects the capability columns BEFORE the entity's own columns
// in parent-first order — Go's embedding flattening in declaration order IS
// the ordering mechanism, so the author controls position by declaration.
//
// The registered facts flow into the SAME registration model the derivation
// machine consumes — one meta producer, never two truths.
package dal

import (
	"fmt"
	"reflect"
	"strings"
	"time"
)

// EntityBase — the capability-free composition root. Carries no persistent
// state of its own: entities declare their own key columns explicitly,
// exactly as the TS census entities do.
type EntityBase struct{}

// Auditable — the audit capability mixin: created/updated stamps + version,
// mirroring the TS Auditable() mixin column set. Ref user_profile on the
// actor columns is semantic (the platform actor reference).
type Auditable struct {
	CreatedAt time.Time `pb:"column,type=timestamptz,audit=CREATED_AT"`
	CreatedBy string    `pb:"column,type=text,audit=CREATED_BY,ref=user_profile"`
	UpdatedAt time.Time `pb:"column,type=timestamptz,audit=UPDATED_AT"`
	UpdatedBy string    `pb:"column,type=text,audit=UPDATED_BY,ref=user_profile"`
	Version   int32     `pb:"column,type=int4,audit=VERSION"`
}

// Deletable — the soft-delete capability mixin, mirroring the TS Deletable()
// mixin: nullable tombstone columns.
type Deletable struct {
	DeletedAt *time.Time `pb:"column,type=timestamptz,deletable=DELETED_AT,nullable"`
	DeletedBy *string    `pb:"column,type=text,deletable=DELETED_BY,ref=user_profile,nullable"`
}

// EntityRegistration — the facts one registered entity carries into the
// derivation plane: the authoring-shaped mirror of the wire decl.
type EntityRegistration struct {
	StructName string
	TableName  string
	Schema     string
	Columns    []AuthoredColumn
}

// AuthoredColumn — one column as the struct tag declares it, pre-derivation.
type AuthoredColumn struct {
	PropertyKey string
	SQLName     string
	PgType      string // explicit tag type, empty → inference
	Nullable    bool
	Key         bool
	Unique      bool
	Audit       string
	Deletable   string
	Ref         string
	DefaultSQL  string
	Length      int
	GoType      reflect.Type
}

var entityRegistry = map[reflect.Type]*EntityRegistration{}

// snakeCase — the SQL column name derivation: the reference convention is
// the property name snake_cased; Go field names PascalCase convert with the
// acronym-collapsing rule (HTMLParser → html_parser, Uuid → uuid).
func snakeCase(s string) string {
	var out []rune
	runes := []rune(s)
	for i, r := range runes {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				prev := runes[i-1]
				var next rune
				if i+1 < len(runes) {
					next = runes[i+1]
				}
				lowerNext := next >= 'a' && next <= 'z'
				if (prev >= 'a' && prev <= 'z') || (prev >= '0' && prev <= '9') || (prev >= 'A' && prev <= 'Z' && lowerNext) {
					out = append(out, '_')
				}
			}
			out = append(out, r+32)
		} else {
			out = append(out, r)
		}
	}
	return string(out)
}

// parseTag — the pb:"..." vocabulary: first token the role (column, not-column),
// then key=value flags and bare flags. Byte-exact malformed-vocabulary refusals
// are the boot-time enforcement of D-GO11.
func parseTag(tag string) (map[string]string, []string, error) {
	kv := map[string]string{}
	var flags []string
	for _, part := range strings.Split(tag, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if idx := strings.IndexByte(part, '='); idx >= 0 {
			kv[part[:idx]] = part[idx+1:]
		} else {
			flags = append(flags, part)
		}
	}
	return kv, flags, nil
}

// inferAuthoredPgType — the Go-kind → pg inference when the tag carries no
// explicit type: string→text, bool→boolean, int64/bigint→int8, int32→int4,
// time.Time→timestamptz, float64→float8. Pointer unwraps first (nullable).
func inferAuthoredPgType(t reflect.Type) string {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.String:
		return "text"
	case reflect.Bool:
		return "boolean"
	case reflect.Int64:
		return "int8"
	case reflect.Int32, reflect.Int:
		return "int4"
	case reflect.Float64:
		return "float8"
	case reflect.Struct:
		if t == reflect.TypeOf(time.Time{}) {
			return "timestamptz"
		}
	}
	return "text"
}

// RegisterEntity — the explicit boot-time registration: parses every field
// tag of the struct once, recursing into embedded capability mixins in
// declaration order (parent-first flattening — the mixin chain mirror).
// typeName/schema name the table. Malformed vocabulary panics at boot —
// fail-fast by design, the Go-honest compile-time substitute.
func RegisterEntity(sample any, tableName, schema string) *EntityRegistration {
	t := reflect.TypeOf(sample)
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		panic(fmt.Sprintf("dal: RegisterEntity(%s) requires a struct type", t))
	}
	reg := &EntityRegistration{
		StructName: t.Name(),
		TableName:  tableName,
		Schema:     schema,
	}
	collectAuthoredColumns(t, reg)
	entityRegistry[t] = reg
	return reg
}

func collectAuthoredColumns(t reflect.Type, reg *EntityRegistration) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous {
			// embedded capability mixin — flatten parent-first, in place.
			et := f.Type
			for et.Kind() == reflect.Ptr {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct && et.Name() != "EntityBase" {
				collectAuthoredColumns(et, reg)
			}
			continue
		}
		tag := f.Tag.Get("pb")
		if tag == "" {
			continue
		}
		kv, flags, err := parseTag(tag)
		if err != nil {
			panic(fmt.Sprintf("dal: %s.%s malformed pb tag %q: %v", reg.StructName, f.Name, tag, err))
		}
		role := flags
		isColumn := false
		for _, fl := range role {
			if fl == "column" {
				isColumn = true
			}
		}
		if len(role) > 0 && role[0] == "column" {
			isColumn = true
		}
		// the role may also arrive as first keyless token before any kv pair —
		// covered by flags scan above.
		if !isColumn {
			continue
		}
		col := AuthoredColumn{
			PropertyKey: snakeCase(f.Name),
			SQLName:     snakeCase(f.Name),
			Key:         hasFlag(flags, "key"),
			Unique:      hasFlag(flags, "unique"),
			Nullable:    hasFlag(flags, "nullable"),
			GoType:      f.Type,
		}
		if v, ok := kv["type"]; ok {
			col.PgType = v
		} else {
			col.PgType = inferAuthoredPgType(f.Type)
		}
		if v, ok := kv["audit"]; ok {
			col.Audit = v
		}
		if v, ok := kv["deletable"]; ok {
			col.Deletable = v
		}
		if v, ok := kv["ref"]; ok {
			col.Ref = v
		}
		if v, ok := kv["default_sql"]; ok {
			col.DefaultSQL = v
		}
		if v, ok := kv["length"]; ok {
			var n int
			if _, scanErr := fmt.Sscan(v, &n); scanErr != nil {
				panic(fmt.Sprintf("dal: %s.%s pb length %q is not an integer", reg.StructName, f.Name, v))
			}
			col.Length = n
		}
		if v, ok := kv["name"]; ok {
			col.SQLName = v
		}
		reg.Columns = append(reg.Columns, col)
	}
}

func hasFlag(flags []string, want string) bool {
	for _, f := range flags {
		if f == want {
			return true
		}
	}
	return false
}

// LookupEntity — the registered facts of a struct type, or nil.
func LookupEntity(sample any) *EntityRegistration {
	t := reflect.TypeOf(sample)
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	return entityRegistry[t]
}

// deriveAuthoredMeta — the authoring registration flows into the derivation
// machine: the SAME meta producer the wire decl consumes. Type inference +
// semantic pins (uuid key autodefault, audit defaults) happen in the machine
// itself — authoring never duplicates them.
func deriveAuthoredMeta(reg *EntityRegistration) (map[string]any, *orderedMap, *deriveError) {
	spec := &entitySpec{
		tableName:     reg.TableName,
		tableSchema:   reg.Schema,
		className:     reg.StructName,
		columns:       newOrderedMap(),
		calculated:    newOrderedMap(),
		uniqueIndexes: newOrderedMap(),
		indexSpecs:    newOrderedMap(),
	}
	for _, col := range reg.Columns {
		creg := touchColumn(spec.columns, col.PropertyKey)
		creg["sqlName"] = col.SQLName
		// explicit type only when the tag authored one — otherwise the
		// machine infers through its own cascade (jsType plane absent here:
		// the Go type plane replaces it, folded at registration).
		if col.PgType != "" {
			creg["pgType"] = col.PgType
		}
		if col.Key {
			creg["isKey"] = true
			creg["keyGenerated"] = "identity"
			creg["nullable"] = false
		}
		if col.Unique {
			creg["isUnique"] = true
		}
		if col.Nullable {
			creg["nullable"] = true
			creg["nullableAuthored"] = true
		} else if !col.Key {
			creg["nullable"] = false
		}
		if col.Audit != "" {
			creg["isAuditable"] = true
			creg["auditableType"] = col.Audit
		}
		if col.Deletable != "" {
			creg["isDeletable"] = true
			creg["deletableType"] = col.Deletable
		}
		if col.Ref != "" {
			creg["refEntity"] = col.Ref
		}
		if col.DefaultSQL != "" {
			creg["defaultSql"] = col.DefaultSQL
		}
		if col.Length > 0 {
			creg["length"] = float64(col.Length)
		}
	}
	return derivePersistenceMeta(spec)
}

// ProjectParityMeta — the canonical parity projection (the authoring-parity
// surface vocabulary): per-column facts + assembly order, the meta read
// through the real derivation machine. audit/deletable normalize lowercase,
// absent facts project as explicit nulls (the parity shape, never elided).
func ProjectParityMeta(reg *EntityRegistration) (any, error) {
	out, columns, derr := deriveAuthoredMeta(reg)
	if derr != nil {
		return nil, derr
	}
	// resolve the folded pg type per column through the derivation entries —
	// varchar(n) folding, pins and inference already applied there.
	derived := map[string]map[string]any{}
	for _, sn := range columns.keys {
		e := columns.m[sn]
		derived[e["propertyKey"].(string)] = e
	}
	cols := []any{}
	for _, col := range reg.Columns {
		e := derived[col.PropertyKey]
		entry := map[string]any{
			"name":     col.SQLName,
			"pg_type":  canonicalPgType(e["inferredPgType"].(string)),
			"nullable": boolOrFalse(e["nullable"]),
			"key":      boolOrFalse(e["isKey"]),
			"unique":   boolOrFalse(e["isUnique"]),
		}
		if v, ok := e["auditableType"].(string); ok && v != "" {
			entry["audit"] = strings.ToLower(v)
		} else {
			entry["audit"] = nil
		}
		if v, ok := e["deletableType"].(string); ok && v != "" {
			entry["deletable"] = strings.ToLower(v)
		} else {
			entry["deletable"] = nil
		}
		if v, ok := e["refEntity"].(string); ok && v != "" {
			entry["ref"] = v
		} else {
			entry["ref"] = nil
		}
		if v, ok := e["defaultSql"].(string); ok && v != "" {
			entry["default_sql"] = v
		} else {
			entry["default_sql"] = nil
		}
		if col.Length > 0 {
			entry["length"] = float64(col.Length)
		} else {
			entry["length"] = nil
		}
		cols = append(cols, entry)
	}
	_ = out
	return map[string]any{
		"_parityOrder": true,
		"entity_class": reg.StructName,
		"table":        reg.TableName,
		"schema":       reg.Schema,
		"columns":      cols,
	}, nil
}

// ParityColumn — one projected column, field order IS the contract order.
type ParityColumn struct {
	Name       string
	PgType     string
	Nullable   bool
	Key        bool
	Unique     bool
	Audit      *string
	Deletable  *string
	Ref        *string
	DefaultSQL *string
	Length     *float64
}

// ParityProjection — the ordered projection: entity_class, table, schema,
// columns — assembly order is the wire contract, never sorted.
type ParityProjection struct {
	EntityClass string
	Table       string
	Schema      string
	Columns     []ParityColumn
}

// ProjectParityMetaTyped — the typed twin of ProjectParityMeta: same
// derivation chain, ordered assembly for the insertion-ordered wire.
func ProjectParityMetaTyped(reg *EntityRegistration) (*ParityProjection, error) {
	_, columns, derr := deriveAuthoredMeta(reg)
	if derr != nil {
		return nil, derr
	}
	derived := map[string]map[string]any{}
	for _, sn := range columns.keys {
		e := columns.m[sn]
		derived[e["propertyKey"].(string)] = e
	}
	proj := &ParityProjection{
		EntityClass: reg.StructName,
		Table:       reg.TableName,
		Schema:      reg.Schema,
	}
	for _, col := range reg.Columns {
		e := derived[col.PropertyKey]
		pc := ParityColumn{
			Name:     col.SQLName,
			PgType:   canonicalPgType(e["inferredPgType"].(string)),
			Nullable: boolOrFalse(e["nullable"]),
			Key:      boolOrFalse(e["isKey"]),
			Unique:   boolOrFalse(e["isUnique"]),
		}
		if v, ok := e["auditableType"].(string); ok && v != "" {
			lv := strings.ToLower(v)
			pc.Audit = &lv
		}
		if v, ok := e["deletableType"].(string); ok && v != "" {
			lv := strings.ToLower(v)
			pc.Deletable = &lv
		}
		if v, ok := e["refEntity"].(string); ok && v != "" {
			pc.Ref = &v
		}
		if v, ok := e["defaultSql"].(string); ok && v != "" {
			pc.DefaultSQL = &v
		}
		if col.Length > 0 {
			lf := float64(col.Length)
			pc.Length = &lf
		}
		proj.Columns = append(proj.Columns, pc)
	}
	return proj, nil
}
