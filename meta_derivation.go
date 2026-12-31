// meta_derivation.go — the go port of the TS reference meta-derivation
// machinery (`getEntityPersistenceMeta`, entity-decorators.ts) plus the
// decorator-registration semantics the derivation consumes.
//
// Written ex-novo (GO-W05-D1, ledgered): no same-shaped convertible
// counterpart exists in the reference — materialize_decl is fixture logic
// the TS world never carries as an artifact. The shape mirrors the proven
// green python/rust runtime machines with comparative verification.
//
// The measured contract (fabric-spec surface `entity-meta-derivation`, 66
// frozen cases): a language-neutral wire-shaped declaration materializes
// into column registrations + class facts — the SAME facts the TS
// decorators write into META — and the derivation produces the persistence
// meta, or refuses with a byte-exact typed error. The refusal plane IS
// contract: 41 of the 66 frozen cases are validation refusals.
//
// Error typing: TS distinguishes TypeError from Error in the frozen
// messages ("TypeError: …" vs "Error: …") — mirrored by the two kinds of
// DeriveError; the outcome capture formats the prefix.

package dal

import (
	"crypto/sha256"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
	"time"

	core "github.com/michaelsogos/primebrick-v3-core-go/v3"
)

// ─── error vocabulary — the TS error-class distinction is contract ─────────

// deriveError is the fail-closed validation refusal. typeError mirrors TS
// `new TypeError(…)`, otherwise `new Error(…)` — the render carries the
// class prefix byte-exact.
type deriveError struct {
	typeError bool
	msg       string
}

func (e *deriveError) Error() string { return e.msg }

func typeErrf(format string, args ...any) *deriveError {
	return &deriveError{typeError: true, msg: fmt.Sprintf(format, args...)}
}
func jsErrf(format string, args ...any) *deriveError {
	return &deriveError{typeError: false, msg: fmt.Sprintf(format, args...)}
}

// render — the frozen outcome text, class prefix included.
func (e *deriveError) render() string {
	if e.typeError {
		return "TypeError: " + e.msg
	}
	return "Error: " + e.msg
}

// ─── sequence-bound deterministic uuid — entity-decorators.ts:910 mirror ───

func sequenceBoundUuid(seed string) string {
	h := sha256.Sum256([]byte("primebrick.sequence|" + seed))
	hexs := fmt.Sprintf("%x", h)
	variant := fmt.Sprintf("%x", (hexDigit(hexs[16])&0x3)|0x8)
	return hexs[0:8] + "-" + hexs[8:12] + "-5" + hexs[13:16] + "-" + variant + hexs[17:20] + "-" + hexs[20:32]
}

func hexDigit(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	}
	return 0
}

// ─── type inference — entity-ts-to-pg.ts runtime cascade ───────────────────

var pgTypeAliases = map[string]string{
	"smallint":                    "int2",
	"integer":                     "int4",
	"int":                         "int4",
	"bigint":                      "int8",
	"real":                        "float4",
	"double precision":            "float8",
	"bool":                        "boolean",
	"decimal":                     "numeric",
	"character varying":           "varchar",
	"timestamp with time zone":    "timestamptz",
	"timestamp without time zone": "timestamp",
	"time with time zone":         "timetz",
	"time without time zone":      "time",
}

var auditableTypePins = map[string]string{
	"CREATED_AT": "timestamptz",
	"CREATED_BY": "text",
	"UPDATED_AT": "timestamptz",
	"UPDATED_BY": "text",
	"VERSION":    "int4",
}
var deletableTypePins = map[string]string{
	"DELETED_AT": "timestamptz",
	"DELETED_BY": "text",
}
var synchronizableTypePins = map[string]string{
	"LAST_SYNCED_AT": "timestamptz",
}
var jsTypePins = map[string]string{
	"instant": "timestamptz",
	"decimal": "numeric",
	"vector":  "vector",
	"bigint":  "int8",
}

const columnDefaultUuidV7 = "uuidv7()"
const columnDefaultUuidV4 = "gen_random_uuid()"

func canonicalPgType(t string) string {
	k := strings.ToLower(strings.TrimSpace(t))
	if v, ok := pgTypeAliases[k]; ok {
		return v
	}
	return k
}

var hasModifiersRe = regexp.MustCompile(`\w\s*\(.*\)$`)

// applyTypeModifiers — length folds into varchar/char/vector, precision/scale
// into numeric or any base verbatim. Invalid modifiers refuse with the
// byte-exact reference messages (JsError class).
func applyTypeModifiers(baseType string, h map[string]any) (string, *deriveError) {
	t := strings.TrimSpace(baseType)
	if hasModifiersRe.MatchString(t) {
		return t, nil
	}
	prop, _ := h["propertyKey"].(string)
	if length, ok := h["length"]; ok && length != nil {
		lv, lok := asFloat(length)
		if !lok || lv <= 0 {
			return "", jsErrf("Invalid length for %s: %v", prop, displayNum(length))
		}
		if t == "text" || t == "varchar" || t == "character varying" {
			return fmt.Sprintf("varchar(%d)", int(lv)), nil
		}
		if t == "char" || t == "character" {
			return fmt.Sprintf("char(%d)", int(lv)), nil
		}
		if t == "vector" {
			return fmt.Sprintf("vector(%d)", int(lv)), nil
		}
	}
	_, hasP := h["precision"]
	_, hasS := h["scale"]
	pRaw, pOk := h["precision"]
	sRaw, sOk := h["scale"]
	if (hasP && h["precision"] != nil) || (hasS && h["scale"] != nil) {
		_ = pOk
		_ = sOk
		pv, pisnum := asFloat(pRaw)
		if pRaw == nil || !pisnum || pv <= 0 {
			return "", jsErrf("Invalid precision for %s: %v", prop, displayNum(pRaw))
		}
		var sv float64
		var sisnum bool
		if sRaw != nil {
			sv, sisnum = asFloat(sRaw)
			if !sisnum || sv < 0 {
				return "", jsErrf("Invalid scale for %s: %v", prop, displayNum(sRaw))
			}
		}
		if t == "numeric" || t == "decimal" {
			if sRaw == nil {
				return fmt.Sprintf("numeric(%d)", int(pv)), nil
			}
			return fmt.Sprintf("numeric(%d,%d)", int(pv), int(sv)), nil
		}
		if sRaw == nil {
			return fmt.Sprintf("%s(%d)", t, int(pv)), nil
		}
		return fmt.Sprintf("%s(%d,%d)", t, int(pv), int(sv)), nil
	}
	return t, nil
}

// inferPgType — the runtime cascade: explicit pgType wins, then semantic
// pins, then the jsType pin, then the non-authoritative "text" fallback. No
// annotation ever reaches this plane (erased at runtime in the reference).
func inferPgType(h map[string]any) (string, *deriveError) {
	var base string
	if explicit, ok := h["explicitPgType"].(string); ok && strings.TrimSpace(explicit) != "" {
		base = strings.TrimSpace(explicit)
	} else if at, ok := h["auditableType"].(string); ok {
		base = pinOr(auditableTypePins, at, "text")
	} else if dt, ok := h["deletableType"].(string); ok {
		base = pinOr(deletableTypePins, dt, "text")
	} else if st, ok := h["synchronizableType"].(string); ok {
		base = pinOr(synchronizableTypePins, st, "text")
	} else if isKey, _ := h["isKey"].(bool); isKey && strOr(h["keyGenerated"], "identity") == "identity" {
		base = "int8"
	} else if jt, ok := h["jsType"].(string); ok {
		base = pinOr(jsTypePins, jt, "text")
	} else {
		base = "text"
	}
	return applyTypeModifiers(base, h)
}

func pinOr(m map[string]string, k, fallback string) string {
	if v, ok := m[k]; ok {
		return v
	}
	return fallback
}

func strOr(v any, fallback string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fallback
}

// asFloat accepts the numeric forms the wire carries — float64 numbers and
// bigint values whose digits fit float64 exactly enough for length/precision
// validation (small ints by contract).
func asFloat(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case *big.Int:
		return float64(n.Int64()), true
	}
	return 0, false
}

func displayNum(v any) any {
	return v
}

// ─── the registration model — what the decorators write, mirror of META ────

// orderedMap — insertion-ordered string-keyed map. Validation order is
// contract (which refusal fires first), never cosmetic.
type orderedMap struct {
	keys []string
	m    map[string]map[string]any
}

func newOrderedMap() *orderedMap { return &orderedMap{m: map[string]map[string]any{}} }

func (o *orderedMap) get(k string) (map[string]any, bool) {
	v, ok := o.m[k]
	return v, ok
}
func (o *orderedMap) set(k string, v map[string]any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}
func (o *orderedMap) del(k string) {
	if _, ok := o.m[k]; !ok {
		return
	}
	delete(o.m, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

func touchColumn(columns *orderedMap, prop string) map[string]any {
	reg, ok := columns.get(prop)
	if !ok {
		reg = map[string]any{"sqlName": prop, "isKey": false, "isUnique": false}
		columns.set(prop, reg)
	}
	return reg
}

// entitySpec — the materialized class-level facts: what the fixture's
// decorator application leaves in META for one entity class.
type entitySpec struct {
	tableName        string
	tableSchema      string
	className        string
	columns          *orderedMap // propertyKey → registration, insertion order
	calculated       *orderedMap // propertyKey → calculated registration
	uniqueIndexes    *orderedMap // name → spec
	indexSpecs       *orderedMap // name → spec
	partitionChildOf map[string]any
	parentEntity     *targetSpec
	auditTrail       bool
	eventsSet        bool // declaration-absent sentinel — false IS a declared value
	events           any
}

// targetSpec — a synthesized FK/child-of target entity: the fixture
// materializes real decorator classes; the port carries the same facts.
type targetSpec struct {
	tableName   string
	tableSchema string
	className   string
	columns     *orderedMap
	isEntity    bool
}

func materializeFkTarget(tableName, schema string, partitioned, noKey bool) *targetSpec {
	columns := newOrderedMap()
	if !noKey {
		reg := touchColumn(columns, "uuid")
		reg["isKey"] = true
		reg["nullable"] = false
		reg["keyGenerated"] = "identity"
		reg["sqlName"] = "uuid"
		reg["pgType"] = "uuid"
	}
	if partitioned {
		reg := touchColumn(columns, "ts")
		reg["sqlName"] = "ts"
		reg["pgType"] = "timestamptz"
		reg["isPartition"] = true
		reg["partitionOpts"] = map[string]any{}
		reg["nullable"] = false
	}
	return &targetSpec{tableName, schema, "Target_" + tableName, columns, true}
}

func materializeChildOfParent(tableName, schema string, notEntity bool) *targetSpec {
	columns := newOrderedMap()
	reg := touchColumn(columns, "uuid")
	reg["isKey"] = true
	reg["nullable"] = false
	reg["keyGenerated"] = "identity"
	reg["sqlName"] = "uuid"
	reg["pgType"] = "uuid"
	reg = touchColumn(columns, "code")
	reg["sqlName"] = "code"
	reg["pgType"] = "text"
	reg = touchColumn(columns, "ts")
	reg["sqlName"] = "ts"
	reg["pgType"] = "timestamptz"
	reg["isPartition"] = true
	reg["partitionOpts"] = map[string]any{}
	reg["nullable"] = false
	return &targetSpec{tableName, schema, "Parent_" + tableName, columns, !notEntity}
}

// ─── materialize_decl — the fixture's decorator-application semantics ──────
// Applies the wire-shaped declaration with the EXACT decorator semantics and
// application order of the reference fixture: per column Calculated FIRST,
// Key before Column, then the facet decorators in fixture order; class-level
// specs after; Entity last. Decorator-time refusals fire here, byte-exact.

func materializeDecl(doc map[string]any) (*entitySpec, *deriveError) {
	schema := strOr(doc["schema"], "fixture")
	if s, ok := doc["schema"].(string); !ok || s == "" {
		schema = "fixture"
	}
	tableName, _ := doc["table_name"].(string)
	spec := &entitySpec{
		tableName:     tableName,
		tableSchema:   schema,
		className:     "FixtureEntity",
		columns:       newOrderedMap(),
		calculated:    newOrderedMap(),
		uniqueIndexes: newOrderedMap(),
		indexSpecs:    newOrderedMap(),
	}
	columns := spec.columns
	fkTargets := map[string]*targetSpec{}

	colDocs, _ := doc["columns"].([]any)
	for _, colRaw := range colDocs {
		col, ok := colRaw.(map[string]any)
		if !ok {
			continue
		}
		prop, _ := col["property_key"].(string)

		if calc, hasCalc := col["calculated"]; hasCalc && calc != nil {
			// @Calculated — registered FIRST; the deliberate-conflict scenario
			// (also_physical) lands the physical registration AFTER it.
			spec.calculated.set(prop, map[string]any{
				"sqlName":  prop,
				"expr":     calc,
				"pgType":   nil,
				"nullable": nil,
			})
			columns.del(prop)
			if ap, _ := col["also_physical"].(bool); !ap {
				continue
			}
		}

		// @Key() — applied BEFORE @Column in the fixture (W6.5 fidelity note:
		// Key accepts only generated/defaultSql by contract — type/storage
		// facts are Column's; the two-decorator shape is the real one).
		if key, _ := col["key"].(bool); key {
			reg := touchColumn(columns, prop)
			reg["isKey"] = true
			reg["nullable"] = false
			if _, ok := reg["keyGenerated"]; !ok {
				reg["keyGenerated"] = "identity"
			}
		}

		// @Column(opts) — the storage-fact registration.
		reg := touchColumn(columns, prop)
		if v, ok := col["sql_name"]; ok && v != nil {
			reg["sqlName"] = v
		}
		if v, ok := col["pg_type"]; ok && v != nil {
			reg["pgType"] = v
		}
		if v, ok := col["length"]; ok && v != nil {
			reg["length"] = v
		}
		if v, ok := col["precision"]; ok && v != nil {
			reg["precision"] = v
		}
		if v, ok := col["scale"]; ok && v != nil {
			reg["scale"] = v
		}
		if v, ok := col["nullable"]; ok && v != nil {
			reg["nullable"] = v
			reg["nullableAuthored"] = true
		}
		_, hasDefaultSql := col["default_sql"]
		_, hasDefaultEnum := col["default_enum"]
		if hasDefaultSql && col["default_sql"] != nil && hasDefaultEnum && col["default_enum"] != nil {
			return nil, typeErrf("@Column({ … }): 'default' (ColumnDefault enum) and 'defaultSql' (raw) are mutually exclusive")
		}
		if hasDefaultEnum && col["default_enum"] != nil {
			if col["default_enum"] == "UUID_V4_DEFAULT_GENERATED" {
				reg["defaultSql"] = columnDefaultUuidV4
			} else {
				reg["defaultSql"] = columnDefaultUuidV7
			}
		}
		if hasDefaultSql && col["default_sql"] != nil {
			reg["defaultSql"] = col["default_sql"]
		}
		if v, ok := col["js_type"]; ok && v != nil {
			reg["jsType"] = v
		}
		if v, ok := col["write_mode"]; ok && v != nil && v != "full" {
			reg["writeMode"] = v
		}

		// @Unique() / @Unique(name, order)
		if unique, _ := col["unique"].(bool); unique {
			reg["isUnique"] = true
			if _, ok := reg["nullable"]; !ok {
				reg["nullable"] = false
			}
		}
		if ugRaw, ok := col["unique_group"]; ok && ugRaw != nil {
			ug, _ := ugRaw.(map[string]any)
			reg["isUnique"] = true
			if _, ok := reg["nullable"]; !ok {
				reg["nullable"] = false
			}
			uniques, _ := reg["uniques"].([]map[string]any)
			name, _ := ug["name"].(string)
			order := numericOrZero(ug["order"])
			found := false
			for _, u := range uniques {
				if u["name"] == name {
					u["order"] = order
					found = true
				}
			}
			if !found {
				uniques = append(uniques, map[string]any{"name": name, "order": order})
			}
			reg["uniques"] = uniques
		}

		// @FieldSecured
		if fs, _ := col["field_secured"].(bool); fs {
			reg["fieldSecured"] = true
			if hot, _ := col["secured_hot"].(bool); hot {
				reg["securedHot"] = true
			}
			if pd, _ := col["personal_data"].(bool); pd {
				reg["personalData"] = true
			}
		}

		// @IanaOf — decorator-time: non-empty partner, never self-binding.
		if ianaRaw, ok := col["iana_of"]; ok && ianaRaw != nil {
			where := "FixtureEntity." + prop
			iana, isStr := ianaRaw.(string)
			if !isStr || strings.TrimSpace(iana) == "" {
				return nil, typeErrf("%s: @IanaOf requires the instant partner property name", where)
			}
			if iana == prop {
				return nil, typeErrf("%s: @IanaOf cannot bind the column to itself", where)
			}
			reg["ianaOf"] = iana
		}

		// @SequenceField — decorator-time validation mirror.
		if seqRaw, ok := col["sequence"]; ok && seqRaw != nil {
			where := "FixtureEntity." + prop
			decl, isMap := seqRaw.(map[string]any)
			if !isMap {
				return nil, typeErrf("%s: @SequenceField requires a decl {pattern, step, start, tz?}", where)
			}
			pattern, _ := decl["pattern"].(string)
			if _, perr := core.ParseSequencePattern(pattern); perr != nil {
				return nil, typeErrf("%s: @SequenceField pattern is invalid — %s", where, perr.Error())
			}
			step, stepOk := bigintOf(decl["step"])
			if !stepOk || step.Sign() == 0 {
				return nil, typeErrf("%s: @SequenceField step must be a non-zero bigint", where)
			}
			start, startOk := bigintOf(decl["start"])
			if !startOk {
				return nil, typeErrf("%s: @SequenceField start must be a bigint", where)
			}
			tz := decl["tz"]
			if stz, ok := col["sequence_tz"]; ok {
				tz = stz
			}
			if tz != nil {
				tzName, _ := tz.(string)
				if _, tzerr := time.LoadLocation(tzName); tzerr != nil {
					return nil, typeErrf("%s: @SequenceField tz must be an IANA zone or null", where)
				}
			}
			seq := map[string]any{"pattern": pattern, "step": step, "start": start}
			if tz != nil {
				seq["tz"] = tz
			}
			reg["seqBound"] = seq
		}

		// @Ref
		if v, ok := col["ref"]; ok && v != nil {
			reg["refEntity"] = v
		}

		// @AuditableField
		if v, ok := col["auditable"]; ok && v != nil {
			reg["isAuditable"] = true
			reg["auditableType"] = v
		}

		// @CloneField
		if cloneRaw, ok := col["clone"]; ok && cloneRaw != nil {
			cloneType := "CLONED_FROM"
			if s, isStr := cloneRaw.(string); isStr {
				cloneType = s
			}
			reg["cloneType"] = cloneType
			reg["nullable"] = true
			if cloneType == "CLONED_FROM" {
				reg["isClone"] = true
			}
		}

		// @DeletableField
		if delRaw, ok := col["deletable"]; ok && delRaw != nil {
			dtype := "DELETED_AT"
			if s, isStr := delRaw.(string); isStr {
				dtype = s
			}
			reg["isDeletable"] = true
			reg["deletableType"] = dtype
			reg["nullable"] = true
		}

		// @OwnershipEdge
		if v, ok := col["ownership_edge"]; ok && v != nil {
			reg["ownershipEdge"] = v
		}

		// @Partition — nullable forced false, partitioning semantics win.
		if p, _ := col["partition"].(bool); p {
			reg["isPartition"] = true
			if po, ok := col["partition_opts"].(map[string]any); ok {
				reg["partitionOpts"] = po
			} else {
				reg["partitionOpts"] = map[string]any{}
			}
			reg["nullable"] = false
		}

		// @Retention
		if v, ok := col["retention"]; ok && v != nil {
			reg["isRetention"] = true
			reg["retentionOpts"] = map[string]any{"duration": v}
		}

		// @Index (property membership)
		if ix, _ := col["index"].(bool); ix {
			if io, ok := col["index_opts"].(map[string]any); ok {
				reg["indexOpts"] = io
			} else {
				reg["indexOpts"] = map[string]any{}
			}
		}

		// @ReasonOf — decorator-time: non-empty parent, never self-binding.
		if roRaw, ok := col["reason_of"]; ok && roRaw != nil {
			where := "FixtureEntity." + prop
			ro, isStr := roRaw.(string)
			if !isStr || strings.TrimSpace(ro) == "" {
				return nil, typeErrf("%s: @ReasonOf requires the parent field property name", where)
			}
			if ro == prop {
				return nil, typeErrf("%s: @ReasonOf cannot bind the column to itself", where)
			}
			reg["reasonOf"] = ro
		}

		// @ForeignKey — the synthesized target spec, cached per shape.
		if fkRaw, ok := col["foreign_key"]; ok && fkRaw != nil {
			var fk map[string]any
			if s, isStr := fkRaw.(string); isStr {
				fk = map[string]any{"table": s}
			} else {
				fk, _ = fkRaw.(map[string]any)
			}
			table, _ := fk["table"].(string)
			partitioned, _ := fk["target_partitioned"].(bool)
			noKey, _ := fk["target_no_key"].(bool)
			cacheKey := table + "|"
			if partitioned {
				cacheKey += "P"
			}
			if noKey {
				cacheKey += "K"
			}
			target, ok := fkTargets[cacheKey]
			if !ok {
				target = materializeFkTarget(table, schema, partitioned, noKey)
				fkTargets[cacheKey] = target
			}
			reg["foreignKey"] = map[string]any{"target": target, "opts": map[string]any{}}
		}
	}

	// class-level @UniqueIndex specs
	if uqList, ok := doc["unique_indexes"].([]any); ok {
		for _, uqRaw := range uqList {
			uq, _ := uqRaw.(map[string]any)
			name, _ := uq["name"].(string)
			if name == "" {
				return nil, typeErrf("@UniqueIndex requires a name")
			}
			entry := map[string]any{"name": name}
			if v, ok := uq["where"]; ok && v != nil {
				entry["where"] = v
			}
			if v, ok := uq["alive_only"]; ok && v != nil {
				entry["aliveOnly"] = v
			}
			if v, ok := uq["nulls_not_distinct"]; ok && v != nil {
				entry["nullsNotDistinct"] = v
			}
			spec.uniqueIndexes.set(name, entry)
		}
	}

	// class-level @Index specs
	if ixList, ok := doc["index_specs"].([]any); ok {
		for _, ixRaw := range ixList {
			ix, _ := ixRaw.(map[string]any)
			name, _ := ix["name"].(string)
			if name == "" {
				return nil, typeErrf("@Index spec requires a name")
			}
			spec.indexSpecs.set(name, ix)
		}
	}

	// @PartitionChildOf
	if pcRaw, ok := doc["partition_child_of"]; ok && pcRaw != nil {
		pc, _ := pcRaw.(map[string]any)
		parentTable, _ := pc["parent_table"].(string)
		notEntity, _ := pc["parent_not_entity"].(bool)
		parent := materializeChildOfParent(parentTable, schema, notEntity)
		spec.parentEntity = parent
		pco := map[string]any{"parent": parent, "ref": pc["ref"]}
		if pr, ok := pc["parent_ref"]; ok && pr != nil {
			pco["parentRef"] = pr
		}
		spec.partitionChildOf = pco
	}

	if at, _ := doc["audit_trail"].(bool); at {
		spec.auditTrail = true
	}

	if ev, ok := doc["events"]; ok {
		spec.eventsSet = true
		spec.events = ev
	}

	return spec, nil
}

func numericOrZero(v any) float64 {
	f, ok := asFloat(v)
	if !ok {
		return 0
	}
	return f
}

// bigintOf — the wire carries step/start as decimal strings OR as native
// bigint values; both materialize to *big.Int (the re-typing IS the honest
// mirror of the reference JSON.parse boundary).
func bigintOf(v any) (*big.Int, bool) {
	switch n := v.(type) {
	case *big.Int:
		return n, true
	case string:
		if n == "" {
			return nil, false
		}
		neg := strings.HasPrefix(n, "-")
		digits := strings.TrimPrefix(n, "-")
		ok := digits != ""
		for _, c := range digits {
			if c < '0' || c > '9' {
				ok = false
			}
		}
		if !ok {
			return nil, false
		}
		i := new(big.Int)
		i.SetString(digits, 10)
		if neg {
			i.Neg(i)
		}
		return i, true
	case float64:
		if n == float64(int64(n)) {
			return big.NewInt(int64(n)), true
		}
	}
	return nil, false
}

// ─── the derivation machine — getEntityPersistenceMeta mirror ───────────────

var whereKeywords = map[string]bool{
	"and": true, "or": true, "not": true, "is": true, "null": true, "true": true, "false": true,
	"in": true, "exists": true, "between": true, "like": true, "ilike": true, "similar": true,
	"to": true, "case": true, "when": true, "then": true, "else": true, "end": true,
	"distinct": true, "all": true, "any": true, "some": true, "array": true, "now": true,
	"current_setting": true, "current_date": true, "current_timestamp": true, "coalesce": true,
	"nullif": true, "cast": true, "count": true, "lower": true, "upper": true, "length": true,
}

// collectUniqueMemberGroups — named memberships grouped by index name, plus a
// __single__:<col> group per bare-unique column.
func collectUniqueMemberGroups(columns *orderedMap) *orderedStringSets {
	groups := newOrderedStringSets()
	for _, pk := range columns.keys {
		c := columns.m[pk]
		isUnique, _ := c["isUnique"].(bool)
		if !isUnique {
			continue
		}
		sqlName, _ := c["sqlName"].(string)
		if uniques, ok := c["uniques"].([]map[string]any); ok && len(uniques) > 0 {
			for _, u := range uniques {
				name, _ := u["name"].(string)
				groups.add(name, sqlName)
			}
		} else {
			groups.add("__single__:"+sqlName, sqlName)
		}
	}
	return groups
}

type orderedStringSets struct {
	keys []string
	sets map[string][]string
}

func newOrderedStringSets() *orderedStringSets {
	return &orderedStringSets{sets: map[string][]string{}}
}

func (o *orderedStringSets) add(name, member string) {
	set, ok := o.sets[name]
	if !ok {
		o.keys = append(o.keys, name)
	}
	for _, m := range set {
		if m == member {
			return
		}
	}
	o.sets[name] = append(set, member)
}

func (o *orderedStringSets) has(name, member string) bool {
	for _, m := range o.sets[name] {
		if m == member {
			return true
		}
	}
	return false
}

// deriveTargetMeta — the recursive target derivation for foreign keys: the
// reference calls getEntityPersistenceMeta on the target class. The
// synthesized targets are minimal, so the derived facts needed are the
// schema/name/partition/key shape only.
func deriveTargetMeta(target *targetSpec, effectiveSchema string) map[string]any {
	columns := newOrderedMap()
	var partition map[string]any
	for _, prop := range target.columns.keys {
		reg := target.columns.m[prop]
		hints := map[string]any{
			"sqlName":        reg["sqlName"],
			"propertyKey":    prop,
			"isKey":          reg["isKey"],
			"explicitPgType": reg["pgType"],
			"length":         reg["length"],
			"precision":      reg["precision"],
			"scale":          reg["scale"],
			"auditableType":  reg["auditableType"],
			"deletableType":  reg["deletableType"],
			"keyGenerated":   reg["keyGenerated"],
			"jsType":         reg["jsType"],
		}
		inferred, _ := inferPgType(hints)
		entry := map[string]any{
			"propertyKey":    prop,
			"sqlName":        reg["sqlName"],
			"isKey":          boolOrFalse(reg["isKey"]),
			"isUnique":       boolOrFalse(reg["isUnique"]),
			"inferredPgType": inferred,
		}
		sqlName, _ := reg["sqlName"].(string)
		columns.set(sqlName, entry)
		if isPartition, _ := reg["isPartition"].(bool); isPartition {
			partition = map[string]any{"column": sqlName, "interval": "1 month", "keepTable": false}
		}
	}
	schema := target.tableSchema
	if schema == "" {
		schema = effectiveSchema
	}
	out := map[string]any{
		"tableSchema": schema,
		"tableName":   target.tableName,
		"columns":     columns,
	}
	if partition != nil {
		out["partition"] = partition
	}
	return out
}

func boolOrFalse(v any) bool {
	b, _ := v.(bool)
	return b
}

// derivePersistenceMeta — the full derivation machine. Input: the
// materialized entity spec. Output: the persistence meta as a go-native tree
// (bigintTag markers included), or a fail-closed refusal.
func derivePersistenceMeta(spec *entitySpec) (map[string]any, *orderedMap, *deriveError) {
	effectiveSchema := spec.tableSchema
	if effectiveSchema == "" {
		effectiveSchema = "public"
	}
	tableName := spec.tableName
	entityClassName := spec.className
	colMap := spec.columns
	columns := newOrderedMap() // sqlName → derived entry

	for _, pk := range colMap.keys {
		reg := colMap.m[pk]
		propertyKey := pk

		// semantic defaultSql pins — audit facts carry their stamps.
		if reg["defaultSql"] == nil {
			if at, ok := reg["auditableType"].(string); ok {
				switch at {
				case "CREATED_AT", "UPDATED_AT":
					reg["defaultSql"] = "clock_timestamp()"
				case "CREATED_BY", "UPDATED_BY":
					reg["defaultSql"] = "'system'"
				case "VERSION":
					reg["defaultSql"] = "1"
				}
			}
		}

		hints := map[string]any{
			"sqlName":        reg["sqlName"],
			"propertyKey":    propertyKey,
			"isKey":          reg["isKey"],
			"explicitPgType": reg["pgType"],
			"length":         reg["length"],
			"precision":      reg["precision"],
			"scale":          reg["scale"],
			"auditableType":  reg["auditableType"],
			"deletableType":  reg["deletableType"],
			"keyGenerated":   reg["keyGenerated"],
			"jsType":         reg["jsType"],
		}
		inferred, ierr := inferPgType(hints)
		if ierr != nil {
			return nil, nil, ierr
		}

		isKey := boolOrFalse(reg["isKey"])
		isUnique := boolOrFalse(reg["isUnique"])
		_, hasUniques := reg["uniques"]
		if reg["defaultSql"] == nil && inferred == "uuid" && (isKey || (isUnique && !hasUniques)) {
			reg["defaultSql"] = columnDefaultUuidV7
		}

		useIdentity := isKey && strOr(reg["keyGenerated"], "identity") == "identity" &&
			(inferred == "int2" || inferred == "int4" || inferred == "int8")

		entry := map[string]any{
			"propertyKey":         propertyKey,
			"sqlName":             reg["sqlName"],
			"isKey":               isKey,
			"isUnique":            isUnique,
			"inferredPgType":      inferred,
			"usePostgresIdentity": useIdentity,
		}
		if uniques, ok := reg["uniques"].([]map[string]any); ok {
			cp := make([]map[string]any, len(uniques))
			copy(cp, uniques)
			entry["uniques"] = cp
		}
		if v := reg["pgType"]; v != nil {
			entry["pgType"] = v
		}
		if v, ok := reg["nullable"]; ok && v != nil {
			entry["nullable"] = v
		} else {
			entry["nullable"] = false
		}
		if v, ok := reg["nullableAuthored"]; ok {
			entry["nullableAuthored"] = v
		}
		if v := reg["defaultSql"]; v != nil {
			entry["defaultSql"] = v
		}
		if v := reg["length"]; v != nil {
			entry["length"] = v
		}
		if v := reg["precision"]; v != nil {
			entry["precision"] = v
		}
		if v := reg["scale"]; v != nil {
			entry["scale"] = v
		}
		if v := reg["jsType"]; v != nil {
			entry["jsType"] = v
		}
		if v, ok := reg["isAuditable"]; ok {
			entry["isAuditable"] = v
		}
		if v := reg["auditableType"]; v != nil {
			entry["auditableType"] = v
		}
		if v, ok := reg["isDeletable"]; ok {
			entry["isDeletable"] = v
		}
		if v := reg["deletableType"]; v != nil {
			entry["deletableType"] = v
		}
		if v, ok := reg["isClone"]; ok {
			entry["isClone"] = v
		}
		if v := reg["cloneType"]; v != nil {
			entry["cloneType"] = v
		}
		if v := reg["refEntity"]; v != nil {
			entry["refEntity"] = v
		}

		if seqRaw := reg["seqBound"]; seqRaw != nil {
			facet := firstFacet(reg, true)
			if facet != "" {
				return nil, nil, typeErrf("%s.%s: @SequenceField on a %s column — seq-bound columns are plain business text columns",
					entityClassName, propertyKey, facet)
			}
			if inferred != "text" && !strings.HasPrefix(inferred, "varchar") {
				return nil, nil, typeErrf("%s.%s: @SequenceField requires text/varchar storage, got \"%s\"",
					entityClassName, propertyKey, inferred)
			}
			sqlName, _ := reg["sqlName"].(string)
			boundName := tableName + "." + sqlName
			seqDecl, _ := seqRaw.(map[string]any)
			seq := map[string]any{"pattern": seqDecl["pattern"]}
			if tz, ok := seqDecl["tz"]; ok {
				seq["tz"] = tz
			}
			step, _ := seqDecl["step"].(*big.Int)
			start, _ := seqDecl["start"].(*big.Int)
			seq["step"] = bigintTag(step.String())
			seq["start"] = bigintTag(start.String())
			seq["name"] = boundName
			seq["uuid"] = sequenceBoundUuid(boundName)
			entry["seqBound"] = seq
		}

		if wm := reg["writeMode"]; wm != nil {
			facet := firstFacetWriteMode(reg)
			if facet != "" {
				return nil, nil, typeErrf("%s.%s: writeMode:%q on a %s column — write lifecycles are user-write contracts on plain business columns",
					entityClassName, propertyKey, wm, facet)
			}
			entry["writeMode"] = wm
		}

		if v, ok := reg["isPartition"]; ok {
			entry["isPartition"] = v
		}
		if v, ok := reg["partitionOpts"]; ok && boolOrFalse(reg["isPartition"]) {
			entry["partitionOpts"] = v
		}
		if v, ok := reg["isRetention"]; ok {
			entry["isRetention"] = v
		}
		if v, ok := reg["retentionOpts"]; ok && boolOrFalse(reg["isRetention"]) {
			entry["retentionOpts"] = v
		}

		if fs, _ := reg["fieldSecured"].(bool); fs {
			entry["fieldSecured"] = true
			if hot, _ := reg["securedHot"].(bool); hot {
				entry["securedHot"] = true
			}
			if pd, _ := reg["personalData"].(bool); pd {
				entry["personalData"] = true
			}
			hot, _ := reg["securedHot"].(bool)
			if isUnique && !hot {
				return nil, nil, jsErrf("entity: column \"%s\" combines @Unique() + @FieldSecured() without hot — uniqueness enforcement requires the RAM query plane; declare @FieldSecured({ hot: true }) or drop @Unique()",
					reg["sqlName"])
			}
		}

		if v := reg["ownershipEdge"]; v != nil {
			entry["ownershipEdge"] = v
		}
		sqlName, _ := reg["sqlName"].(string)
		columns.set(sqlName, entry)
	}

	// ── FLE anonymize capability auto-derivation ──
	hasSecured := false
	for _, sn := range columns.keys {
		if fs, _ := columns.m[sn]["fieldSecured"].(bool); fs {
			hasSecured = true
		}
	}
	if hasSecured {
		if _, exists := columns.get("anonymized_at"); !exists {
			columns.set("anonymized_at", map[string]any{
				"propertyKey":         "anonymized_at",
				"sqlName":             "anonymized_at",
				"isKey":               false,
				"isUnique":            false,
				"inferredPgType":      "timestamptz",
				"usePostgresIdentity": false,
				"nullable":            true,
				"writeMode":           "once",
				"jsType":              "instant",
			})
		}
	}

	// ── @IanaOf resolution ──
	ianaBoundInstants := map[string]string{}
	for _, pk := range colMap.keys {
		reg := colMap.m[pk]
		if reg["ianaOf"] == nil {
			continue
		}
		propertyKey := pk
		where := entityClassName + "." + propertyKey
		sqlName, _ := reg["sqlName"].(string)
		entry, _ := columns.get(sqlName)
		if reg["seqBound"] != nil {
			return nil, nil, typeErrf("%s: @IanaOf cannot combine with @SequenceField — a column is either sequence-generated or a user-picked zone, never both", where)
		}
		if facet := firstFacet(reg, true); facet != "" {
			return nil, nil, typeErrf("%s: @IanaOf on a %s column — iana-partner columns are plain business text columns", where, facet)
		}
		inferred, _ := entry["inferredPgType"].(string)
		if inferred != "text" && !strings.HasPrefix(inferred, "varchar") {
			return nil, nil, typeErrf("%s: @IanaOf requires text/varchar storage, got \"%s\"", where, inferred)
		}
		partnerName, _ := reg["ianaOf"].(string)
		partnerReg, ok := colMap.get(partnerName)
		if !ok {
			return nil, nil, typeErrf("%s: @IanaOf(\"%s\") names no column on the entity class — the partner is referenced by its class property name", where, partnerName)
		}
		partnerSql, _ := partnerReg["sqlName"].(string)
		partnerEntry, _ := columns.get(partnerSql)
		partnerType, _ := partnerEntry["inferredPgType"].(string)
		if !strings.HasPrefix(partnerType, "timestamptz") {
			return nil, nil, typeErrf("%s: @IanaOf partner \"%s\" must be a timestamptz instant column, got \"%s\" — a wall-clock pick resolves to a UTC instant",
				where, partnerName, partnerType)
		}
		if existing, bound := ianaBoundInstants[partnerSql]; bound {
			return nil, nil, typeErrf("%s: instant column \"%s\" is already bound to IANA column \"%s\" — one zone partner per instant",
				where, partnerSql, existing)
		}
		ianaBoundInstants[partnerSql] = sqlName
		entry["ianaOf"] = partnerSql
	}

	// ── @ReasonOf resolution ──
	reasonBoundFields := map[string]string{}
	for _, pk := range colMap.keys {
		reg := colMap.m[pk]
		if reg["reasonOf"] == nil {
			continue
		}
		propertyKey := pk
		where := entityClassName + "." + propertyKey
		sqlName, _ := reg["sqlName"].(string)
		entry, _ := columns.get(sqlName)
		if reg["seqBound"] != nil {
			return nil, nil, typeErrf("%s: @ReasonOf cannot combine with @SequenceField — a column is either sequence-generated or a user-captured reason, never both", where)
		}
		if facet := firstFacet(reg, true); facet != "" {
			return nil, nil, typeErrf("%s: @ReasonOf on a %s column — reason columns are plain business text columns", where, facet)
		}
		inferred, _ := entry["inferredPgType"].(string)
		if inferred != "text" && !strings.HasPrefix(inferred, "varchar") {
			return nil, nil, typeErrf("%s: @ReasonOf requires text/varchar storage, got \"%s\" — the column persists the vocabulary row label_key verbatim", where, inferred)
		}
		if nullable, _ := entry["nullable"].(bool); !nullable {
			return nil, nil, typeErrf("%s: @ReasonOf requires a nullable column — the reason is empty until the first change of the parent field", where)
		}
		parentName, _ := reg["reasonOf"].(string)
		parentReg, ok := colMap.get(parentName)
		if !ok {
			return nil, nil, typeErrf("%s: @ReasonOf(\"%s\") names no column on the entity class — the parent field is referenced by its class property name", where, parentName)
		}
		parentSql, _ := parentReg["sqlName"].(string)
		if existing, bound := reasonBoundFields[parentSql]; bound {
			return nil, nil, typeErrf("%s: field \"%s\" is already bound to reason column \"%s\" — one reason column per parent field",
				where, parentSql, existing)
		}
		reasonBoundFields[parentSql] = sqlName
		entry["reasonOf"] = parentSql
	}

	// ── @Calculated resolution ──
	calculated := newOrderedMap()
	for _, pk := range spec.calculated.keys {
		creg := spec.calculated.m[pk]
		if _, conflict := colMap.get(pk); conflict {
			return nil, nil, typeErrf("%s.%s: @Calculated property is also registered as a physical column — remove the conflicting @Column/@Key/@Unique (or @IsNotColumn-style) registration",
				entityClassName, pk)
		}
		sqlName, _ := creg["sqlName"].(string)
		calculated.set(sqlName, map[string]any{
			"propertyKey": pk,
			"sqlName":     sqlName,
			"expr":        creg["expr"],
			"pgType":      creg["pgType"],
			"nullable":    creg["nullable"],
		})
	}

	// ── @Partition resolution + validation ──
	var partitionCols []map[string]any
	for _, sn := range columns.keys {
		if boolOrFalse(columns.m[sn]["isPartition"]) {
			partitionCols = append(partitionCols, columns.m[sn])
		}
	}
	var partition map[string]any
	if len(partitionCols) > 1 {
		names := []string{}
		for _, c := range partitionCols {
			names = append(names, c["sqlName"].(string))
		}
		return nil, nil, typeErrf("%s: multiple @PartitionField columns (%s) — exactly one is allowed", entityClassName, strings.Join(names, ", "))
	}
	if len(partitionCols) == 1 {
		pc := partitionCols[0]
		if nullable, _ := pc["nullable"].(bool); nullable {
			return nil, nil, typeErrf("%s.%s: @PartitionField column must be NOT NULL (RANGE partition keys cannot be null)",
				entityClassName, pc["propertyKey"])
		}
		pt, _ := pc["pgType"].(string)
		lt := strings.ToLower(pt)
		if lt != "" && !regexp.MustCompile(`^(date|timestamp|timestamptz)`).MatchString(lt) {
			return nil, nil, typeErrf("%s.%s: @PartitionField column must be date/timestamp/timestamptz (RANGE-time axis), got \"%s\"",
				entityClassName, pc["propertyKey"], pt)
		}
		groups := collectUniqueMemberGroups(columns)
		pcSql := pc["sqlName"].(string)
		for _, group := range groups.keys {
			if !groups.has(group, pcSql) {
				suggestion := group
				if group == "__single__:"+pcSql {
					suggestion = tableName + "_uq"
				}
				colsSorted := append([]string{}, groups.sets[group]...)
				sort.Strings(colsSorted)
				return nil, nil, typeErrf("%s: unique constraint \"%s\" (%s) does not include the partition key \"%s\" — PostgreSQL rejects partitioned tables whose unique constraints lack the partition column. Add @PartitionField's column to the @Unique group (e.g. @Unique(\"%s\", 1)).",
					entityClassName, group, strings.Join(colsSorted, ", "), pcSql, suggestion)
			}
		}
		popts, _ := pc["partitionOpts"].(map[string]any)
		interval := "1 month"
		if v, ok := popts["interval"].(string); ok && v != "" {
			interval = v
		}
		keepTable := boolOrFalse(popts["keepTable"])
		partition = map[string]any{"column": pcSql, "interval": interval, "keepTable": keepTable}
		if v, ok := popts["premake"]; ok {
			partition["premake"] = v
		}
	}

	// ── @Retention resolution + validation ──
	var retentionCols []map[string]any
	for _, sn := range columns.keys {
		if boolOrFalse(columns.m[sn]["isRetention"]) {
			retentionCols = append(retentionCols, columns.m[sn])
		}
	}
	var retention map[string]any
	if len(retentionCols) > 1 {
		names := []string{}
		for _, c := range retentionCols {
			names = append(names, c["sqlName"].(string))
		}
		return nil, nil, typeErrf("%s: multiple @Retention columns (%s) — exactly one is allowed", entityClassName, strings.Join(names, ", "))
	}
	if len(retentionCols) == 1 {
		rc := retentionCols[0]
		pt, _ := rc["pgType"].(string)
		lt := strings.ToLower(pt)
		if lt != "" && !regexp.MustCompile(`^(date|timestamp|timestamptz)`).MatchString(lt) {
			return nil, nil, typeErrf("%s.%s: @Retention column must be date/timestamp/timestamptz (expiry is a time axis), got \"%s\"",
				entityClassName, rc["propertyKey"], pt)
		}
		rcSql := rc["sqlName"].(string)
		if partition != nil && partition["column"] != rcSql {
			return nil, nil, typeErrf("%s: @Retention must sit on the @Partition column \"%s\" — retention drops aged partitions, got \"%s\"",
				entityClassName, partition["column"], rcSql)
		}
		ropts, _ := rc["retentionOpts"].(map[string]any)
		retention = map[string]any{"column": rcSql, "duration": ropts["duration"]}
	}

	// ── @PartitionChildOf resolution ──
	var partitionChildOf map[string]any
	if spec.partitionChildOf != nil {
		childOf := spec.partitionChildOf
		refName, _ := childOf["ref"].(string)
		refReg, ok := colMap.get(refName)
		if !ok {
			return nil, nil, typeErrf("%s: @PartitionChildOf ref \"%s\" is not a column of this entity", entityClassName, refName)
		}
		parent, _ := childOf["parent"].(*targetSpec)
		if parent != nil && !parent.isEntity {
			return nil, nil, typeErrf("%s: @PartitionChildOf parent must be an @Entity class", entityClassName)
		}
		parentRefKey := "uuid"
		if pr, ok := childOf["parentRef"].(string); ok && pr != "" {
			parentRefKey = pr
		}
		parentRefReg, ok := parent.columns.get(parentRefKey)
		if !ok {
			return nil, nil, typeErrf("%s: @PartitionChildOf parentRef \"%s\" is not a column of the parent entity", entityClassName, parentRefKey)
		}
		parentSchema := parent.tableSchema
		if parentSchema == "" {
			parentSchema = effectiveSchema
		}
		partitionChildOf = map[string]any{
			"parentTable":     parent.tableName,
			"parentSchema":    parentSchema,
			"refColumn":       refReg["sqlName"],
			"parentRefColumn": parentRefReg["sqlName"],
		}
	}

	// ── @Index resolution: property-level groups ──
	type indexGroup struct {
		cols    []map[string]any
		using   string
		opclass any
		where   any
		with    any
	}
	indexGroups := newOrderedMap()
	groupData := map[string]*indexGroup{}
	for _, pk := range colMap.keys {
		reg := colMap.m[pk]
		ioRaw, ok := reg["indexOpts"]
		if !ok || ioRaw == nil {
			continue
		}
		o, _ := ioRaw.(map[string]any)
		sqlName, _ := reg["sqlName"].(string)
		name, _ := o["name"].(string)
		if name == "" {
			name = tableName + "_" + sqlName + "_idx"
		}
		g, exists := groupData[name]
		if !exists {
			g = &indexGroup{using: "btree"}
			if v, ok := o["using"]; ok {
				g.using, _ = v.(string)
			}
			g.opclass = o["opclass"]
			g.where = o["where"]
			g.with = o["with"]
			groupData[name] = g
			indexGroups.set(name, map[string]any{"_ref": true})
		}
		inconsistent := false
		if v, ok := o["using"]; ok && v != nil && v != g.using {
			inconsistent = true
		}
		if v, ok := o["where"]; ok && v != nil && !anyEqual(v, g.where) {
			inconsistent = true
		}
		if v, ok := o["opclass"]; ok && v != nil && !anyEqual(v, g.opclass) {
			inconsistent = true
		}
		if v, ok := o["with"]; ok && v != nil && !anyEqual(v, g.with) {
			inconsistent = true
		}
		if inconsistent {
			return nil, nil, typeErrf("%s.%s: @Index group \"%s\" has inconsistent using/opclass/where/with across its columns — declare them identically on every member",
				entityClassName, sqlName, name)
		}
		if v, ok := o["using"]; ok && v != nil {
			g.using, _ = v.(string)
		}
		if v, ok := o["opclass"]; ok && v != nil {
			g.opclass = v
		}
		if v, ok := o["where"]; ok && v != nil {
			g.where = v
		}
		if v, ok := o["with"]; ok && v != nil {
			g.with = v
		}
		g.cols = append(g.cols, map[string]any{
			"sqlName": sqlName,
			"order":   numericOrZero(o["order"]),
			"sort":    o["sort"],
			"nulls":   o["nulls"],
		})
	}

	var indexes []map[string]any
	if len(indexGroups.keys) > 0 {
		for _, name := range indexGroups.keys {
			g := groupData[name]
			cols := append([]map[string]any{}, g.cols...)
			sort.SliceStable(cols, func(i, j int) bool {
				oi, _ := cols[i]["order"].(float64)
				oj, _ := cols[j]["order"].(float64)
				if oi != oj {
					return oi < oj
				}
				return cols[i]["sqlName"].(string) < cols[j]["sqlName"].(string)
			})
			idx := map[string]any{"name": name, "using": g.using}
			colNames := []string{}
			anySort := false
			anyNulls := false
			for _, c := range cols {
				colNames = append(colNames, c["sqlName"].(string))
				if c["sort"] != nil {
					anySort = true
				}
				if c["nulls"] != nil {
					anyNulls = true
				}
			}
			idx["columns"] = colNames
			if g.opclass != nil {
				idx["opclass"] = g.opclass
			}
			if g.where != nil {
				idx["where"] = g.where
			}
			if anySort {
				sorts := []string{}
				for _, c := range cols {
					sorts = append(sorts, strOr(c["sort"], "asc"))
				}
				idx["sort"] = sorts
			}
			if anyNulls {
				nulls := []string{}
				for _, c := range cols {
					if c["nulls"] != nil {
						nulls = append(nulls, c["nulls"].(string))
					} else if strOr(c["sort"], "asc") == "desc" {
						nulls = append(nulls, "first")
					} else {
						nulls = append(nulls, "last")
					}
				}
				idx["nulls"] = nulls
			}
			if g.with != nil {
				idx["with"] = g.with
			}
			indexes = append(indexes, idx)
		}
	}

	// ── class-level @Index specs ──
	if len(spec.indexSpecs.keys) > 0 {
		columnNames := map[string]bool{}
		for _, sn := range columns.keys {
			columnNames[sn] = true
		}
		for _, name := range spec.indexSpecs.keys {
			ispec := spec.indexSpecs.m[name]
			if indexGroups.m != nil {
				if _, collision := groupData[name]; collision {
					return nil, nil, typeErrf("%s: @Index spec \"%s\" collides with a property-level @Index group — one index is owned by either a class spec or column members, not both",
						entityClassName, name)
				}
			}
			var cols []map[string]any
			members, _ := ispec["columns"].([]any)
			for _, memberRaw := range members {
				var memberName string
				var memberMap map[string]any
				if s, isStr := memberRaw.(string); isStr {
					memberName = s
				} else {
					memberMap, _ = memberRaw.(map[string]any)
					memberName, _ = memberMap["name"].(string)
				}
				reg, ok := colMap.get(memberName)
				if !ok {
					return nil, nil, typeErrf("%s: @Index spec \"%s\" column \"%s\" is not a column of the entity",
						entityClassName, name, memberName)
				}
				entry := map[string]any{"sqlName": reg["sqlName"]}
				if memberMap != nil {
					entry["sort"] = memberMap["sort"]
					entry["nulls"] = memberMap["nulls"]
				}
				cols = append(cols, entry)
			}
			if where, ok := ispec["where"].(string); ok && where != "" {
				ids := whereIdentifiers(where)
				unknown := []string{}
				seen := map[string]bool{}
				for _, id := range ids {
					if !whereKeywords[id] && !columnNames[id] && !seen[id] {
						unknown = append(unknown, id)
						seen[id] = true
					}
				}
				if len(unknown) > 0 {
					return nil, nil, typeErrf("%s: @Index spec \"%s\".where references column(s) not on the entity: %s",
						entityClassName, name, strings.Join(unknown, ", "))
				}
			}
			idx := map[string]any{"name": name}
			colNames := []string{}
			anySort := false
			anyNulls := false
			for _, c := range cols {
				colNames = append(colNames, c["sqlName"].(string))
				if c["sort"] != nil {
					anySort = true
				}
				if c["nulls"] != nil {
					anyNulls = true
				}
			}
			idx["columns"] = colNames
			if u, ok := ispec["using"].(string); ok && u != "" {
				idx["using"] = u
			} else {
				idx["using"] = "btree"
			}
			if v := ispec["opclass"]; v != nil {
				idx["opclass"] = v
			}
			if v := ispec["where"]; v != nil {
				idx["where"] = v
			}
			if anySort {
				sorts := []string{}
				for _, c := range cols {
					sorts = append(sorts, strOr(c["sort"], "asc"))
				}
				idx["sort"] = sorts
			}
			if anyNulls {
				nulls := []string{}
				for _, c := range cols {
					if c["nulls"] != nil {
						nulls = append(nulls, c["nulls"].(string))
					} else if strOr(c["sort"], "asc") == "desc" {
						nulls = append(nulls, "first")
					} else {
						nulls = append(nulls, "last")
					}
				}
				idx["nulls"] = nulls
			}
			if v := ispec["with"]; v != nil {
				idx["with"] = v
			}
			indexes = append(indexes, idx)
		}
	}

	// ── @ForeignKey resolution ──
	var foreignKeys []map[string]any
	for _, pk := range colMap.keys {
		reg := colMap.m[pk]
		fkRaw, ok := reg["foreignKey"]
		if !ok || fkRaw == nil {
			continue
		}
		fk, _ := fkRaw.(map[string]any)
		target, _ := fk["target"].(*targetSpec)
		if target != nil && !target.isEntity {
			return nil, nil, typeErrf("%s.%s: @ForeignKey target must be an @Entity class (use a lazy thunk: () => TargetEntity)",
				entityClassName, pk)
		}
		targetMeta := deriveTargetMeta(target, effectiveSchema)
		if targetMeta["partition"] != nil {
			return nil, nil, typeErrf("%s.%s: @ForeignKey target \"%s.%s\" is a partitioned table — PostgreSQL requires every referenced unique constraint to include the partition key. Use @PartitionChildOf for partition-scoped children instead.",
				entityClassName, pk, targetMeta["tableSchema"], targetMeta["tableName"])
		}
		opts, _ := fk["opts"].(map[string]any)
		var refReg map[string]any
		for _, tprop := range target.columns.keys {
			treg := target.columns.m[tprop]
			if wantCol, ok := opts["column"].(string); ok && wantCol != "" {
				if treg["sqlName"] == wantCol {
					refReg = treg
					break
				}
			} else if boolOrFalse(treg["isKey"]) {
				refReg = treg
				break
			}
		}
		if refReg == nil {
			want := "marked @Key()"
			if c, ok := opts["column"].(string); ok && c != "" {
				want = "\"" + c + "\""
			}
			return nil, nil, typeErrf("%s.%s: @ForeignKey — target has no column %s to reference", entityClassName, pk, want)
		}
		sqlName, _ := reg["sqlName"].(string)
		foreignKeys = append(foreignKeys, map[string]any{
			"column":    sqlName,
			"refSchema": targetMeta["tableSchema"],
			"refTable":  targetMeta["tableName"],
			"refColumn": refReg["sqlName"],
			"onDelete":  strOr(opts["onDelete"], "restrict"),
			"onUpdate":  strOr(opts["onUpdate"], "no_action"),
			"name":      strOr(opts["name"], tableName+"_"+sqlName+"_fkey"),
		})
	}

	// ── @UniqueIndex merge + construction enforcement ──
	memberGroups := collectUniqueMemberGroups(columns)
	deletable := false
	for _, sn := range columns.keys {
		if dt, _ := columns.m[sn]["deletableType"].(string); dt == "DELETED_AT" {
			deletable = true
		}
	}
	columnNames := map[string]bool{}
	for _, sn := range columns.keys {
		columnNames[sn] = true
	}
	for _, name := range spec.uniqueIndexes.keys {
		uspec := spec.uniqueIndexes.m[name]
		members, hasMembers := memberGroups.sets[name]
		if !hasMembers || len(members) == 0 {
			return nil, nil, typeErrf("%s: @UniqueIndex(\"%s\") declares no member columns — add @Unique(\"%s\", <order>) on the participating column(s)",
				entityClassName, name, name)
		}
		if where, ok := uspec["where"].(string); ok && where != "" {
			if regexp.MustCompile(`(?i)\bdeleted_at\b`).MatchString(where) {
				return nil, nil, typeErrf("%s: @UniqueIndex(\"%s\").where must not reference \"deleted_at\" — declare aliveOnly instead (tombstone semantics live in the option, not the predicate)",
					entityClassName, name)
			}
			ids := whereIdentifiers(where)
			unknown := []string{}
			seen := map[string]bool{}
			for _, id := range ids {
				if !whereKeywords[id] && !columnNames[id] && !seen[id] {
					unknown = append(unknown, id)
					seen[id] = true
				}
			}
			if len(unknown) > 0 {
				return nil, nil, typeErrf("%s: @UniqueIndex(\"%s\").where references column(s) not on the entity: %s — partial-index predicates may only use the table's own columns",
					entityClassName, name, strings.Join(unknown, ", "))
			}
		}
		if ao, _ := uspec["aliveOnly"].(bool); ao && !deletable {
			return nil, nil, typeErrf("%s: @UniqueIndex(\"%s\").aliveOnly is only meaningful on Deletable entities (no \"deleted_at\" column to predicate on)",
				entityClassName, name)
		}
	}
	for _, sn := range columns.keys {
		c := columns.m[sn]
		uniques, _ := c["uniques"].([]map[string]any)
		for _, u := range uniques {
			uName, _ := u["name"].(string)
			if _, declared := spec.uniqueIndexes.get(uName); !declared {
				return nil, nil, typeErrf("%s.%s: @Unique(\"%s\") has no matching class-level @UniqueIndex({name:\"%s\", …}) declaration — index options (where/aliveOnly/nullsNotDistinct) are declared once at class level, never per-column",
					entityClassName, c["propertyKey"], uName, uName)
			}
		}
	}

	out := map[string]any{
		"entityClassName": entityClassName,
		"tableSchema":     effectiveSchema,
		"tableName":       tableName,
	}
	out["_columnsOrdered"] = columns
	out["_calculatedOrdered"] = calculated
	if spec.auditTrail {
		out["isAuditable"] = true
	}
	if partition != nil {
		out["partition"] = partition
	}
	if retention != nil {
		out["retention"] = retention
	}
	if spec.eventsSet {
		out["events"] = spec.events
	}
	if spec.partitionChildOf != nil && partitionChildOf != nil {
		out["partitionChildOf"] = partitionChildOf
	}
	if len(spec.uniqueIndexes.keys) > 0 {
		uis := []map[string]any{}
		for _, n := range spec.uniqueIndexes.keys {
			uis = append(uis, spec.uniqueIndexes.m[n])
		}
		out["uniqueIndexes"] = uis
	}
	if len(indexes) > 0 {
		out["indexes"] = indexes
	}
	if len(foreignKeys) > 0 {
		out["foreignKeys"] = foreignKeys
	}
	return out, columns, nil
}

// firstFacet — the facet precedence chain for seq/iana/reason refusals:
// ref, foreignKey, key, partition, retention, auditable, deletable, clone.
func firstFacet(reg map[string]any, includeKey bool) string {
	if reg["refEntity"] != nil {
		return "ref"
	}
	if reg["foreignKey"] != nil {
		return "foreignKey"
	}
	if boolOrFalse(reg["isKey"]) {
		return "key"
	}
	if boolOrFalse(reg["isPartition"]) {
		return "partition"
	}
	if boolOrFalse(reg["isRetention"]) {
		return "retention"
	}
	if boolOrFalse(reg["isAuditable"]) {
		return "auditable"
	}
	if boolOrFalse(reg["isDeletable"]) {
		return "deletable"
	}
	if boolOrFalse(reg["isClone"]) {
		return "clone"
	}
	return ""
}

// firstFacetWriteMode — the writeMode chain: key first, then the facets,
// sequence-bound last.
func firstFacetWriteMode(reg map[string]any) string {
	if boolOrFalse(reg["isKey"]) {
		return "key"
	}
	if boolOrFalse(reg["isPartition"]) {
		return "partition"
	}
	if boolOrFalse(reg["isRetention"]) {
		return "retention"
	}
	if boolOrFalse(reg["isAuditable"]) {
		return "auditable"
	}
	if boolOrFalse(reg["isDeletable"]) {
		return "deletable"
	}
	if boolOrFalse(reg["isClone"]) {
		return "clone"
	}
	if reg["seqBound"] != nil {
		return "sequence-bound"
	}
	return ""
}

var whereIdentRe = regexp.MustCompile(`(?i)\b[a-z_][a-z0-9_]*\b`)

func whereIdentifiers(where string) []string {
	matches := whereIdentRe.FindAllString(where, -1)
	out := []string{}
	for _, m := range matches {
		out = append(out, strings.ToLower(m))
	}
	return out
}

func anyEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return fmt.Sprintf("%v", a) == fmt.Sprintf("%v", b)
}

// ─── the deterministic serializer — serializeMeta mirror ────────────────────

// bigintTag marks a value that plays the TS bigint role — serialized as the
// tagged descriptor {k:"bigint",v:decimal-digits} (the M1.5 golden format).
type bigintTag string

// serializeMeta — recursive key-sorting, nil-dropping, bigint tagging.
// Arrays keep order (only object keys sort); internal carriers (keys
// prefixed "_") never reach the output — they exist for derivation-time
// ordering only. Input is the go-native derivation tree; output is the
// wire-shaped tree the adapter serializes verbatim.
func serializeMeta(value any) any {
	switch v := value.(type) {
	case bigintTag:
		return map[string]any{"k": "bigint", "v": string(v)}
	case *big.Int:
		return map[string]any{"k": "bigint", "v": v.String()}
	case []map[string]any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = serializeMeta(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = serializeMeta(item)
		}
		return out
	case []string:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = item
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := map[string]any{}
		for _, k := range keys {
			val := v[k]
			if val == nil {
				continue
			}
			out[k] = serializeMeta(val)
		}
		return out
	case *orderedMap:
		// the ordered carrier serializes as a plain object — keys sort anyway.
		out := map[string]any{}
		names := append([]string{}, v.keys...)
		sort.Strings(names)
		for _, k := range names {
			val := v.m[k]
			if val == nil {
				continue
			}
			out[k] = serializeMeta(val)
		}
		return out
	}
	return value
}

// finalizeMeta — assembles the wire-shaped outcome tree from the derivation
// output: internal ordered carriers become key-sorted objects, the internal
// "_"-prefixed carriers dissolve, everything serializes through the
// deterministic serializer.
func finalizeMeta(out map[string]any) any {
	shaped := map[string]any{}
	for k, v := range out {
		switch k {
		case "_columnsOrdered":
			shaped["columns"] = v
		case "_calculatedOrdered":
			shaped["calculated"] = v
		default:
			shaped[k] = v
		}
	}
	return serializeMeta(shaped)
}

// ─── the public seam — DeriveOutcome ────────────────────────────────────────

// DeriveOutcome — the measured contract seam: given the language-neutral
// wire-shaped entity declaration as a go-native tree, derive the persistence
// meta. Positive derivations return the wire-shaped serialized meta; a
// fail-closed validation refusal returns the typed error whose render is
// byte-exact contract.
func DeriveOutcome(decl map[string]any) (any, error) {
	spec, merr := materializeDecl(decl)
	if merr != nil {
		return nil, merr
	}
	out, _, derr := derivePersistenceMeta(spec)
	if derr != nil {
		return nil, derr
	}
	return finalizeMeta(out), nil
}

// DeriveOutcomeValue — the same seam consuming the ext-json value model: the
// wire input converts once into the go-native tree, bigint values preserved
// (the re-typing IS the honest mirror of the reference JSON.parse boundary).
func DeriveOutcomeValue(decl core.Value) (any, error) {
	native := valueToNative(decl)
	doc, ok := native.(map[string]any)
	if !ok {
		return nil, jsErrf("decl is not an object")
	}
	return DeriveOutcome(doc)
}

// valueToNative — ext-json tree → go-native tree. Objects preserve their
// keys into plain maps (input key order never matters — the declaration
// reads named keys); arrays keep order; bigint materializes as *big.Int.
func valueToNative(v core.Value) any {
	if v.IsNull() {
		return nil
	}
	if b, ok := v.AsBool(); ok {
		return b
	}
	if n, ok := v.AsNumber(); ok {
		return n
	}
	if s, ok := v.AsString(); ok {
		return s
	}
	if bi, ok := v.AsBigInt(); ok {
		return bi
	}
	if arr, ok := v.AsArray(); ok {
		out := make([]any, len(arr))
		for i, item := range arr {
			out[i] = valueToNative(item)
		}
		return out
	}
	if obj, ok := v.AsObject(); ok {
		out := map[string]any{}
		for i := 0; i < obj.Len(); i++ {
			k, val := obj.At(i)
			out[k] = valueToNative(val)
		}
		return out
	}
	return nil
}

// RenderDeriveError — the frozen outcome text of a refusal, class prefix
// included. The adapter captures refusals as {thrown: render} — never masks.
func RenderDeriveError(err error) string {
	if de, ok := err.(*deriveError); ok {
		return de.render()
	}
	return "Error: " + err.Error()
}

// ─── emission into the ext-json value model ─────────────────────────────────

// NativeToValue — the wire-shaped go-native tree converts into the ext-json
// value model for harness transport. Objects emit in sorted key order (the
// serializer already sorted them; the double sort is free and keeps every
// construction path honest); numbers emit as float numbers, integer digits
// preserved by the wire formatting.
func NativeToValue(v any) core.Value {
	switch t := v.(type) {
	case nil:
		return core.Null()
	case bool:
		return core.Bool(t)
	case string:
		return core.Str(t)
	case float64:
		return core.Number(t)
	case int:
		return core.Number(float64(t))
	case *big.Int:
		return core.BigInt(t)
	case []any:
		items := make([]core.Value, len(t))
		for i, item := range t {
			items[i] = NativeToValue(item)
		}
		return core.Array(items...)
	case []string:
		items := make([]core.Value, len(t))
		for i, item := range t {
			items[i] = core.Str(item)
		}
		return core.Array(items...)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		obj := core.NewOrderedObject()
		for _, k := range keys {
			obj.Set(k, NativeToValue(t[k]))
		}
		return core.Object(obj)
	}
	return core.Null()
}
