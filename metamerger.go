// metamerger.go — the go port of `withColumnConstraints`, measured byte-exact
// by the entity-meta-merge surface.
//
// Port of the python mirror `primebrick-v3-dal-py/src/primebrick_dal/
// meta_merge.py` (itself the port of primebrick-dal-v3 src/meta/
// column-constraints.ts). The wire meta is a MERGE — authored UX fragment +
// entity-class facts. Object key insertion order is contract (the harness
// deep-equal is order-sensitive): every construction follows the reference
// spread order literally — overwriting an existing key preserves its
// position, exactly like the JS object spread. BYTE-CRITICAL divergence
// mirrored from the reference: derivation-constructed keys are ALWAYS
// present with null when the reference carries undefined; never present
// when the reference spreads conditionally.
package dal

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	core "github.com/michaelsogos/primebrick-v3-core-go/v3"
)

var mergeDerivedProps = []string{"nullable", "max_length", "pg_type"}

var mergeQueryFlags = []string{"sortable", "filterable", "searchable"}

const auditOrderBase = 2000

var standardAuditRank = map[string]int{
	"created_by": 100, "created_at": 110, "updated_by": 120, "updated_at": 130,
	"deleted_by": 140, "deleted_at": 150, "cloned_from": 160, "cloned_at": 170,
	"cloned_by": 180, "version": 900,
}

var commonSystemFieldKeys = map[string]bool{
	"id": true, "uuid": true, "version": true,
	"created_at": true, "created_by": true, "updated_at": true, "updated_by": true,
	"deleted_at": true, "deleted_by": true,
	"cloned_from": true, "cloned_at": true, "cloned_by": true,
}

var constantDefaultRe = regexp.MustCompile(`(?i)^'(?:[^']|'')*'$|^-?\d+(\.\d+)?$|^(true|false|null)$`)

var textlikePgTypes = map[string]bool{
	"character varying": true, "varchar": true, "character": true, "char": true,
	"text": true, "citext": true, "name": true, "uuid": true,
}

var pgTypeLengthStrip = regexp.MustCompile(`\(.*\)`)

func normalizePgType(pgType string) string {
	return strings.ToLower(strings.TrimSpace(pgTypeLengthStrip.ReplaceAllString(pgType, "")))
}

func isTextlikePgType(pgType string) bool {
	return textlikePgTypes[normalizePgType(pgType)]
}

// columnTypeForPg — entity-class inferredPgType → MetaColumn type.
func columnTypeForPg(pgType string) string {
	if pgType == "timestamptz" || pgType == "timestamp" {
		return "datetime"
	}
	if pgType == "date" {
		return "date"
	}
	if pgType == "boolean" || pgType == "bool" {
		return "boolean"
	}
	if strings.HasPrefix(pgType, "json") {
		return "text"
	}
	if matched, _ := regexp.MatchString(`^(int2|int4|int8|float4|float8|numeric|decimal|money|bigint|smallint|integer|real|double)`, pgType); matched {
		return "number"
	}
	return "text"
}

// defaultQueryFlag — the derived default for a query flag: filterable
// always; sortable never version; searchable never version/date/datetime
// and only textlike physical types otherwise.
func defaultQueryFlag(flag, key, metaType, physPgType string) bool {
	if flag == "filterable" {
		return true
	}
	if flag == "sortable" {
		return key != "version"
	}
	if key == "version" || metaType == "date" || metaType == "datetime" {
		return false
	}
	if physPgType == "" {
		return true
	}
	return isTextlikePgType(physPgType)
}

var integerLiteralRe = regexp.MustCompile(`^-?\d+$`)
var numericLiteralRe = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
var boolLiteralRe = regexp.MustCompile(`(?i)^(true|false)$`)
var nullLiteralRe = regexp.MustCompile(`(?i)^null$`)

// constantDefaultValue — constant defaultSql → the served wire default.
// Returns (wire value, true) or (nil, false) for volatile expressions and
// DEFAULT NULL. int8/bigint → bigint semantics (python int mirror);
// numeric/decimal → string; other numerics → int/float; 'literal' → string;
// true|false → bool.
func constantDefaultValue(defaultSql, pgType string) (core.Value, bool) {
	s := strings.TrimSpace(defaultSql)
	if !constantDefaultRe.MatchString(s) || nullLiteralRe.MatchString(s) {
		return core.Value{}, false
	}
	if strings.HasPrefix(s, "'") {
		lit := strings.ReplaceAll(s[1:len(s)-1], "''", "'")
		if pgType == "int8" || pgType == "bigint" {
			if integerLiteralRe.MatchString(lit) {
				if n, err := strconv.ParseInt(lit, 10, 64); err == nil {
					return core.Number(float64(n)), true
				}
			}
			return core.Str(lit), true
		}
		if pgType == "numeric" || pgType == "money" || pgType == "decimal" {
			return core.Str(lit), true
		}
		return core.Str(lit), true
	}
	if boolLiteralRe.MatchString(s) {
		return core.Bool(strings.ToLower(s) == "true"), true
	}
	switch pgType {
	case "int8", "bigint", "int4", "int2", "integer", "smallint":
		if integerLiteralRe.MatchString(s) {
			if n, err := strconv.ParseInt(s, 10, 64); err == nil {
				return core.Number(float64(n)), true
			}
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return core.Number(f), true
		}
		return core.Value{}, false
	case "numeric", "money", "decimal":
		return core.Str(s), true
	}
	if integerLiteralRe.MatchString(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			return core.Number(float64(n)), true
		}
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return core.Number(f), true
	}
	return core.Value{}, false
}

// mergeError is the plain reference Error — the wire renders "Error: msg".
type mergeError struct{ msg string }

func (e *mergeError) Error() string { return e.msg }

func mergeFail(format string, args ...any) error {
	return &mergeError{msg: fmt.Sprintf(format, args...)}
}

// cloneObject — shallow insertion-ordered copy, the python dict(col) mirror.
func cloneObject(o *core.OrderedObject) *core.OrderedObject {
	out := core.NewOrderedObject()
	for _, k := range o.Keys() {
		v, _ := o.Get(k)
		out.Set(k, v)
	}
	return out
}

func objStr(o *core.OrderedObject, key string) (string, bool) {
	v, ok := o.Get(key)
	if !ok {
		return "", false
	}
	s, isStr := v.AsString()
	return s, isStr
}

func objBool(o *core.OrderedObject, key string) (bool, bool) {
	v, ok := o.Get(key)
	if !ok {
		return false, false
	}
	b, isBool := v.AsBool()
	return b, isBool
}

// jsBoolLower renders the JS String(boolean) form for error messages.
func jsBoolLower(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// WithColumnConstraints merges the authored UX fragment with the entity-class
// facts into the served wire meta. Returns a NEW object — the reference
// spreads {...meta, columns} at the end.
func WithColumnConstraints(meta *core.OrderedObject, entity EntityDecl) (*core.OrderedObject, error) {
	cls := entity.EntityClass
	physByKey := map[string]Column{}
	for _, c := range entity.Columns {
		physByKey[c.Name] = c
	}
	ianaZoneByInstant := map[string]string{}
	for _, phys := range entity.Columns {
		if phys.IanaOf != "" {
			ianaZoneByInstant[phys.IanaOf] = phys.Name
		}
	}
	uid, _ := objStr(meta, "uid")
	displayField, _ := objStr(meta, "display_field")

	hiddenKeys := map[string]bool{}
	if colsV, ok := meta.Get("columns"); ok {
		if arr, isArr := colsV.AsArray(); isArr {
			for _, cv := range arr {
				if co, isObj := cv.AsObject(); isObj {
					if h, isBool := objBool(co, "hidden"); isBool && h {
						if k, _ := objStr(co, "key"); k != "" {
							hiddenKeys[k] = true
						}
					}
				}
			}
		}
	}

	extraAuditIdx := 0
	auditOrderFor := func(key string) int {
		if rank, ok := standardAuditRank[key]; ok {
			return auditOrderBase + rank
		}
		idx := extraAuditIdx
		extraAuditIdx++
		return auditOrderBase + idx*10
	}

	injectDerived := func(col *core.OrderedObject) *core.OrderedObject {
		key, _ := objStr(col, "key")
		phys, ok := physByKey[key]
		if !ok {
			return col
		}
		out := cloneObject(col)
		out.Set("nullable", core.Bool(phys.Nullable))
		if !col.Has("default") {
			if defaultSql, hasSql := phys.EffectiveDefaultSql(); hasSql {
				if dv, hasDefault := constantDefaultValue(defaultSql, normalizePgType(phys.InferredPgType())); hasDefault {
					out.Set("default", dv)
				}
			}
		}
		if defaultSql, hasSql := phys.EffectiveDefaultSql(); hasSql {
			if !regexp.MustCompile(`(?i)^\s*null\s*$`).MatchString(defaultSql) {
				out.Set("db_default", core.Bool(true))
			}
		}
		if phys.Length != nil {
			out.Set("max_length", core.Number(float64(*phys.Length)))
		}
		out.Set("pg_type", core.Str(phys.InferredPgType()))
		if phys.Identity {
			out.Set("managed", core.Bool(true))
		}
		if phys.IsAuditActor() {
			out.Set("options_source", core.Str("audit.actors"))
		}
		if phys.IsAudited() {
			out.Set("audited", core.Bool(true))
		}
		if phys.RefEntity != "" {
			out.Set("type", core.Str("ref"))
			if phys.IsAuditActor() {
				ref := core.NewOrderedObject()
				ref.Set("entity_field", core.Str(key+"_ref_entity"))
				ref.Set("key_field", core.Str(key+"_ref_key"))
				out.Set("ref", core.Object(ref))
			} else {
				ref := core.NewOrderedObject()
				ref.Set("entity", core.Str(phys.RefEntity))
				out.Set("ref", core.Object(ref))
			}
		}
		if phys.Sequence != nil {
			boundName := entity.Table + "." + phys.Name
			out.Set("format", core.Str("sequence"))
			out.Set("system_generated", core.Bool(true))
			seqMerged := core.NewOrderedObject()
			if seqV, ok := col.Get("seq"); ok {
				if seqObj, isObj := seqV.AsObject(); isObj {
					for _, k := range seqObj.Keys() {
						v, _ := seqObj.Get(k)
						seqMerged.Set(k, v)
					}
				}
			}
			seqMerged.Set("uuid", core.Str(sequenceBoundUuid(boundName)))
			seqMerged.Set("name", core.Str(boundName))
			out.Set("seq", core.Object(seqMerged))
		}
		if phys.FieldSecured {
			out.Set("secured", core.Bool(true))
			out.Set("hot", core.Bool(phys.SecuredHot))
			if phys.PersonalData {
				out.Set("personal_data", core.Bool(true))
			}
		}
		if phys.WriteOnce {
			out.Set("write_once", core.Bool(true))
		}
		if phys.WriteMode == "only" {
			out.Set("write_only", core.Bool(true))
		}
		if zoneField, bound := ianaZoneByInstant[key]; bound {
			toggle := core.NewOrderedObject()
			toggle.Set("record_iana_field", core.Str(zoneField))
			out.Set("datetime_iana_toggle", core.Object(toggle))
		}
		return out
	}

	withAuditOrder := func(col *core.OrderedObject) *core.OrderedObject {
		key, _ := objStr(col, "key")
		if audited, isBool := objBool(col, "audited"); isBool && audited && !col.Has("order") && key != uid {
			out := cloneObject(col)
			out.Set("order", core.Number(float64(auditOrderFor(key))))
			return out
		}
		return col
	}

	columns := []*core.OrderedObject{}
	if colsV, ok := meta.Get("columns"); ok {
		if arr, isArr := colsV.AsArray(); isArr {
			for _, cv := range arr {
				colObj, isObj := cv.AsObject()
				if !isObj {
					continue
				}
				key, _ := objStr(colObj, "key")
				if hiddenKeys[key] {
					continue
				}
				col := cloneObject(colObj)
				phys, hasPhys := physByKey[key]
				if !hasPhys {
					kind, hasKind := objStr(col, "kind")
					if hasKind && kind == "virtual" {
						columns = append(columns, col)
						continue
					}
					return nil, mergeFail("withColumnConstraints[%s]: meta column \"%s\" has no matching column on the entity class — "+
						"declare it on the class, or mark the column kind:\"calculated\" (@Calculated prop) / kind:\"virtual\" (decorate)", cls, key)
				}
				if kind, hasKind := objStr(col, "kind"); hasKind {
					return nil, mergeFail("withColumnConstraints[%s]: physical column \"%s\" declares kind:\"%s\" — "+
						"physical columns have no kind (drop it); the value already comes from SQL", cls, key, kind)
				}
				restated := []string{}
				for _, p := range mergeDerivedProps {
					if col.Has(p) {
						restated = append(restated, p)
					}
				}
				if len(restated) > 0 {
					return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" restates derived prop(s) %s — "+
						"the entity class is the source; remove the authored value(s)", cls, key, strings.Join(restated, ", "))
				}
				if phys.Sequence != nil {
					if col.Has("format") {
						return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors format on a @SequenceField column — "+
							"the binding derives format:\"sequence\"; drop the authored value", cls, key)
					}
					if seqV, ok := col.Get("seq"); ok {
						if seqObj, isObj := seqV.AsObject(); isObj {
							if seqObj.Has("uuid") || seqObj.Has("name") {
								return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors seq.uuid/seq.name — "+
									"the binding derives them (\"%s.%s\"); only seq.modes/default_mode/allow_create are authorable", cls, key, entity.Table, key)
							}
						}
					}
				} else {
					if fv, hasF := objStr(col, "format"); (hasF && fv == "sequence") || col.Has("seq") {
						return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors a sequence contract "+
							"without @SequenceField on the entity class — the class owns the binding", cls, key)
					}
				}
				if col.Has("system_generated") {
					return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors system_generated — "+
						"the flag is derived from the entity class (@SequenceField binding); never declared by hand", cls, key)
				}
				if _, bound := ianaZoneByInstant[key]; bound {
					if col.Has("datetime_iana_toggle") {
						return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors datetime_iana_toggle on a @IanaOf-bound column — "+
							"the binding derives it (\"%s\"); drop the authored value", cls, key, ianaZoneByInstant[key])
					}
				} else if col.Has("datetime_iana_toggle") {
					return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors datetime_iana_toggle "+
						"without @IanaOf on the entity class — the class owns the binding", cls, key)
				}
				if key == "id" && key != uid {
					return nil, mergeFail("withColumnConstraints[%s]: system column \"id\" must never be authored — "+
						"the surrogate PK is join/fkey plumbing only and stays out of the served contract", cls)
				}
				if commonSystemFieldKeys[key] {
					derivedType := columnTypeForPg(phys.InferredPgType())
					if tv, hasT := objStr(col, "type"); hasT && tv != derivedType {
						return nil, mergeFail("withColumnConstraints[%s]: system column \"%s\" authors type:\"%s\" but "+
							"the entity class %s is %s (→ \"%s\") — drop the authored type or fix the declaration",
							cls, key, tv, key, phys.InferredPgType(), derivedType)
					}
				}
				if !col.Has("kind") {
					physPgType := normalizePgType(phys.InferredPgType())
					colType, _ := objStr(col, "type")
					securedAuthored := false
					for _, k := range []string{"secured", "hot", "personal_data", "ownership_edge"} {
						if col.Has(k) {
							securedAuthored = true
						}
					}
					if securedAuthored {
						return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors the secured class fact — "+
							"secured/hot/personal_data/ownership_edge derive from the @FieldSecured/@OwnershipEdge declarations, never from authored meta", cls, key)
					}
					coldSecured := phys.FieldSecured && !phys.SecuredHot
					if coldSecured {
						contradicted := []string{}
						for _, f := range mergeQueryFlags {
							if fv, isBool := objBool(col, f); isBool && fv {
								contradicted = append(contradicted, f)
							}
						}
						if len(contradicted) > 0 {
							parts := []string{}
							for _, f := range contradicted {
								parts = append(parts, f+":true")
							}
							plural := ""
							if len(contradicted) != 1 {
								plural = "s"
							}
							return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors "+
								"%s on a cold secured column — ciphertext carries no query power; either drop the flag"+
								"%s or declare @FieldSecured({ hot: true }) (RAM query index)",
								cls, key, strings.Join(parts, ", "), plural)
						}
					}
					flagDefaultFor := func(f string) bool {
						if coldSecured {
							return false
						}
						return defaultQueryFlag(f, key, colType, physPgType)
					}
					restatedFlags := []string{}
					for _, f := range mergeQueryFlags {
						if fv, isBool := objBool(col, f); isBool && fv == flagDefaultFor(f) {
							restatedFlags = append(restatedFlags, f)
						}
					}
					if len(restatedFlags) > 0 {
						parts := []string{}
						for _, f := range restatedFlags {
							fv, _ := objBool(col, f)
							parts = append(parts, f+":"+jsBoolLower(fv))
						}
						that := "those are"
						plural := "s"
						if len(restatedFlags) == 1 {
							that = "that is"
							plural = ""
						}
						return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors "+
							"%s — %s the derived default; drop the flag%s (author flags only to narrow or to override a derived false)",
							cls, key, strings.Join(parts, ", "), that, plural)
					}
					flagDefaults := map[string]bool{}
					for _, f := range mergeQueryFlags {
						if _, isBool := objBool(col, f); !isBool && !flagDefaultFor(f) {
							flagDefaults[f] = false
						}
					}
					if sv, isBool := objBool(col, "searchable"); isBool && sv && !isTextlikePgType(physPgType) {
						return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors searchable:true on a non-ILIKE-safe column (pg type \"%s\") — "+
							"the wire search_in allowlist derives from the same physical types and would reject it; drop the flag", cls, key, physPgType)
					}
					merged := cloneObject(col)
					for _, f := range mergeQueryFlags {
						if dv, ok := flagDefaults[f]; ok {
							if !merged.Has(f) {
								merged.Set(f, core.Bool(dv))
							}
						}
					}
					columns = append(columns, withAuditOrder(injectDerived(merged)))
				} else {
					columns = append(columns, withAuditOrder(injectDerived(col)))
				}
			}
		}
	}

	declared := map[string]bool{}
	for _, c := range columns {
		k, _ := objStr(c, "key")
		declared[k] = true
	}
	ns := "system"
	if v, ok := objStr(meta, "entities_ns"); ok && v != "" {
		ns = v
	}
	entityKey := cls
	if v, ok := objStr(meta, "translation_key"); ok && v != "" {
		entityKey = v
	} else if v, ok := objStr(meta, "entity"); ok && v != "" {
		entityKey = v
	}
	derivedIdx := 0
	for _, phys := range entity.Columns {
		key := phys.Name
		if declared[key] || hiddenKeys[key] {
			continue
		}
		if phys.Key && key != uid {
			continue
		}
		isAudit := phys.IsAudited()
		auditedField := isAudit
		isUid := key == uid
		colType := columnTypeForPg(phys.InferredPgType())
		if phys.RefEntity != "" {
			colType = "ref"
		}
		var labelKey string
		if isAudit || isUid || commonSystemFieldKeys[key] {
			labelKey = "system.common.fields." + key
		} else {
			labelKey = ns + ".entities." + entityKey + ".fields." + key
		}
		var order float64
		if isUid {
			order = -1
		} else if auditedField {
			order = float64(auditOrderFor(key))
		} else {
			order = float64(1000 + derivedIdx)
			derivedIdx++
		}
		derived := core.NewOrderedObject()
		derived.Set("key", core.Str(key))
		derived.Set("label_key", core.Str(labelKey))
		derived.Set("type", core.Str(colType))
		derived.Set("order", core.Number(order))
		if isUid {
			derived.Set("sticky", core.Bool(true))
		} else {
			derived.Set("sticky", core.Null())
		}
		derived.Set("default_visible", core.Bool(false))
		if auditedField {
			derived.Set("audited", core.Bool(true))
		} else {
			derived.Set("audited", core.Null())
		}
		if defaultQueryFlag("searchable", key, colType, phys.InferredPgType()) {
			derived.Set("searchable", core.Null())
		} else {
			derived.Set("searchable", core.Bool(false))
		}
		if defaultQueryFlag("sortable", key, colType, "") {
			derived.Set("sortable", core.Null())
		} else {
			derived.Set("sortable", core.Bool(false))
		}
		if phys.IsAuditActor() {
			derived.Set("options_source", core.Str("audit.actors"))
		} else {
			derived.Set("options_source", core.Null())
		}
		if phys.RefEntity != "" {
			ref := core.NewOrderedObject()
			ref.Set("entity", core.Str(phys.RefEntity))
			derived.Set("ref", core.Object(ref))
		}
		columns = append(columns, injectDerived(derived))
	}

	servedKeys := map[string]bool{}
	for _, c := range columns {
		k, _ := objStr(c, "key")
		servedKeys[k] = true
	}
	soloGroups := map[string]string{}
	for _, phys := range entity.Columns {
		if phys.Unique && phys.Name != uid {
			soloGroups["solo:"+phys.Name] = phys.Name
		}
	}
	for colIdx, col := range columns {
		key, _ := objStr(col, "key")
		keys := []string{}
		for g, member := range soloGroups {
			if member == key && servedKeys[member] {
				keys = append(keys, g)
			}
		}
		sortStrings(keys)
		if len(keys) > 0 {
			if col.Has("remote_check") {
				return nil, mergeFail("withColumnConstraints[%s]: column \"%s\" authors remote_check but the entity class "+
					"already derives unique group(s) %s for it — a mechanically checkable group needs no authored "+
					"override; drop remote_check (or hide a member if the authored probe is genuinely richer)", cls, key, strings.Join(keys, ", "))
			}
			updated := cloneObject(col)
			arr := make([]core.Value, len(keys))
			for i, k := range keys {
				arr[i] = core.Str(k)
			}
			updated.Set("uniques", core.Array(arr...))
			columns[colIdx] = updated
		}
	}

	if uid != "" {
		uidIdx := -1
		for i, c := range columns {
			if k, _ := objStr(c, "key"); k == uid {
				uidIdx = i
				break
			}
		}
		if uidIdx == -1 {
			return nil, mergeFail("withColumnConstraints[%s]: uid column \"%s\" is not served — "+
				"the identity column can never be hidden:true or absent (order:-1, sticky, hidden-by-default, toggleable)", cls, uid)
		}
		uidCol := columns[uidIdx]
		contradictions := []string{}
		if sv, isBool := objBool(uidCol, "sticky"); isBool && !sv {
			contradictions = append(contradictions, "sticky:false")
		}
		if hv, isBool := objBool(uidCol, "hideable"); isBool && !hv {
			contradictions = append(contradictions, "hideable:false")
		}
		if dv, isBool := objBool(uidCol, "default_visible"); isBool && dv {
			contradictions = append(contradictions, "default_visible:true")
		}
		if uidCol.Has("order") {
			if ov, ok := uidCol.Get("order"); ok {
				if f, isNum := numericValue(ov); isNum && f != -1 {
					contradictions = append(contradictions, "order:"+jsNumberString(f))
				}
			}
		}
		if len(contradictions) > 0 {
			return nil, mergeFail("withColumnConstraints[%s]: uid column \"%s\" authors %s — "+
				"the uid contract is fixed (order:-1, sticky:true, default_visible:false, user-toggleable); drop the authored value(s)",
				cls, uid, strings.Join(contradictions, ", "))
		}
		fixed := cloneObject(uidCol)
		fixed.Set("order", core.Number(-1))
		fixed.Set("sticky", core.Bool(true))
		fixed.Set("default_visible", core.Bool(false))
		columns[uidIdx] = fixed
	}

	hasPin := false
	for _, c := range columns {
		if sv, isBool := objBool(c, "sticky"); isBool && sv {
			if hv, isBool := objBool(c, "hideable"); isBool && !hv {
				hasPin = true
				break
			}
		}
	}
	if !hasPin {
		dfIdx := -1
		if displayField != "" {
			for i, c := range columns {
				if k, _ := objStr(c, "key"); k == displayField {
					dfIdx = i
					break
				}
			}
		}
		if dfIdx == -1 {
			if displayField == "" {
				return nil, mergeFail("withColumnConstraints[%s]: no pinned column (sticky:true + hideable:false) and "+
					"display_field is not declared — every entity needs at least one always-visible identity column", cls)
			}
			return nil, mergeFail("withColumnConstraints[%s]: no pinned column (sticky:true + hideable:false) and "+
				"display_field \"%s\" names no served column — the pin cannot derive from a hidden/absent column", cls, displayField)
		}
		dfCol := columns[dfIdx]
		dfKey, _ := objStr(dfCol, "key")
		if dfKey == uid {
			return nil, mergeFail("withColumnConstraints[%s]: display_field \"%s\" is the uid — "+
				"the uid is always user-toggleable and can never carry the pinned-identity contract; "+
				"name a different display_field or pin another column explicitly", cls, displayField)
		}
		hv, hvBool := objBool(dfCol, "hideable")
		sv, svBool := objBool(dfCol, "sticky")
		if (hvBool && hv) || (svBool && !sv) {
			which := "sticky:false"
			if hvBool && hv {
				which = "hideable:true"
			}
			return nil, mergeFail("withColumnConstraints[%s]: display_field \"%s\" is explicitly "+
				"%s — un-pinning the mandatory identity pin needs an explicit pinned column (sticky:true + hideable:false) declared elsewhere",
				cls, displayField, which)
		}
		pinned := cloneObject(dfCol)
		pinned.Set("sticky", core.Bool(true))
		pinned.Set("hideable", core.Bool(false))
		columns[dfIdx] = pinned
	}

	if displayField != "" {
		wIdx := -1
		for i, c := range columns {
			if k, _ := objStr(c, "key"); k == displayField {
				wIdx = i
				break
			}
		}
		if wIdx != -1 {
			wCol := columns[wIdx]
			wKey, _ := objStr(wCol, "key")
			kind, _ := objStr(wCol, "kind")
			managed, managedBool := objBool(wCol, "managed")
			audited, auditedBool := objBool(wCol, "audited")
			writable := kind != "calculated" && kind != "virtual" &&
				!(managedBool && managed) && !(auditedBool && audited) && wKey != uid
			if writable {
				updated := cloneObject(wCol)
				updated.Set("nullable", core.Bool(false))
				if !wCol.Has("min_length") {
					updated.Set("min_length", core.Number(5))
				}
				if !wCol.Has("max_length") {
					updated.Set("max_length", core.Number(255))
				}
				columns[wIdx] = updated
			}
		}
	}

	out := cloneObject(meta)
	arr := make([]core.Value, len(columns))
	for i, c := range columns {
		arr[i] = core.Object(c)
	}
	out.Set("columns", core.Array(arr...))
	return out, nil
}

// numericValue tolerates the ext-json bigint materialization — integral
// numbers arrive as bigint through the wire.
func numericValue(v core.Value) (float64, bool) {
	if f, ok := v.AsNumber(); ok {
		return f, true
	}
	if bi, ok := v.AsBigInt(); ok {
		return float64(bi.Int64()), true
	}
	return 0, false
}

// jsNumberString renders an integral float the JS way — no trailing ".0".
func jsNumberString(f float64) string {
	if f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}
