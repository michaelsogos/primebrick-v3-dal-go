package dal

// schemadiff.go — go port of schema_diff/entity_snapshot.py + compare.py:
// the canonical entity-intent snapshot builder and the snapshot comparison
// machine. Byte-faithful to the python mirror (itself byte-faithful to the
// TS reference build-entity-snapshot.ts / compare-schema-snapshots.ts).
// The chain consumes the SAME derivation output the entity-meta-derivation
// surface produces — one derivation machine, never two truths.

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

func tableKey(schema, name string) string { return schema + "." + name }

// metaForSchemaDiff — shapes the Go derivation output (out + ordered columns)
// into the python-mirror meta dict shape the schema_diff plane consumes:
// insertion-ordered columns keyed by sqlName, camelCase entry keys.
func metaForSchemaDiff(out map[string]any, columns *orderedMap) *oo {
	meta := newOo()
	meta.set("entityClassName", out["entityClassName"])
	meta.set("tableSchema", out["tableSchema"])
	meta.set("tableName", out["tableName"])
	cols := newOo()
	for _, sn := range columns.keys {
		cols.set(sn, columns.m[sn])
	}
	meta.set("columns", cols)
	if v, ok := out["isAuditable"]; ok {
		meta.set("isAuditable", v)
	}
	if v, ok := out["partition"]; ok {
		meta.set("partition", v)
	}
	if v, ok := out["retention"]; ok {
		meta.set("retention", v)
	}
	if v, ok := out["auditRetention"]; ok {
		meta.set("auditRetention", v)
	}
	if v, ok := out["partitionChildOf"]; ok {
		meta.set("partitionChildOf", v)
	}
	if v, ok := out["uniqueIndexes"]; ok {
		meta.set("uniqueIndexes", mapSliceToAny(v))
	}
	if v, ok := out["indexes"]; ok {
		meta.set("indexes", mapSliceToAny(v))
	}
	if v, ok := out["foreignKeys"]; ok {
		meta.set("foreignKeys", mapSliceToAny(v))
	}
	return meta
}

// mapSliceToAny — the derivation carries declaration lists as []map[string]any;
// the schema-diff plane consumes python-style heterogeneous sequences.
// Normalizing here localizes the impedance boundary to one seam.
func mapSliceToAny(v any) any {
	if ms, ok := v.([]map[string]any); ok {
		out := make([]any, len(ms))
		for i, m := range ms {
			out[i] = m
		}
		return out
	}
	return v
}

// DeriveMetaForSchemaDiff — the chain seam: materialize + derive one wire
// declaration and shape the result for the schema-diff plane. Refusals
// propagate as the typed derivation error, byte-exact.
func DeriveMetaForSchemaDiff(decl map[string]any) (*oo, error) {
	spec, merr := materializeDecl(decl)
	if merr != nil {
		return nil, merr
	}
	out, columns, derr := derivePersistenceMeta(spec)
	if derr != nil {
		return nil, derr
	}
	return metaForSchemaDiff(out, columns), nil
}

// ─── entity_snapshot.py ─────────────────────────────────────────────────────

type uniqueGroupCol struct {
	col   string
	order float64
}

type uniqueGroup struct {
	cols []*uniqueGroupCol
	spec any
}

func uniqueOrderOf(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

// uniqueGroups — @Unique/@UniqueIndex declarations grouped into index metas.
// Mirror of _unique_groups: bare unique → auto `<table>_<col>_uq`; aliveOnly
// default ON for Deletable tables; predicate `(<where>) AND (deleted_at IS NULL)`;
// fieldSecured columns excluded.
func uniqueGroups(meta *oo) []any {
	deletable := false
	columns, _ := meta.get("columns")
	for _, sn := range okeys(columns) {
		c := og(columns, sn)
		if og(c, "deletableType") == "DELETED_AT" {
			deletable = true
			break
		}
	}
	decls := map[string]any{}
	if uis, ok := meta.get("uniqueIndexes"); ok {
		if arr, ok2 := uis.([]any); ok2 {
			for _, s := range arr {
				if m, ok3 := s.(map[string]any); ok3 {
					if nm, ok4 := m["name"].(string); ok4 {
						decls[nm] = s
					}
				}
			}
		}
	}
	groups := newOo()
	for _, sn := range okeys(columns) {
		c := og(columns, sn)
		isU, _ := og(c, "isUnique").(bool)
		if !isU {
			continue
		}
		if fs, _ := og(c, "fieldSecured").(bool); fs {
			continue
		}
		sqlName := strVal(og(c, "sqlName"))
		if uniques, ok := og(c, "uniques").([]map[string]any); ok && uniques != nil {
			for _, u := range uniques {
				uName := strVal(u["name"])
				gv, exists := groups.get(uName)
				var g *uniqueGroup
				if !exists {
					g = &uniqueGroup{cols: []*uniqueGroupCol{}, spec: decls[uName]}
					groups.set(uName, g)
				} else {
					g = gv.(*uniqueGroup)
				}
				g.cols = append(g.cols, &uniqueGroupCol{sqlName, uniqueOrderOf(u["order"])})
			}
		} else {
			autoName := strVal(og(meta, "tableName")) + "_" + sqlName + "_uq"
			g := &uniqueGroup{cols: []*uniqueGroupCol{{sqlName, 0}}, spec: nil}
			groups.set(autoName, g)
		}
	}
	out := []any{}
	for _, name := range groups.keys {
		gv, _ := groups.get(name)
		g := gv.(*uniqueGroup)
		spec := g.spec
		aliveOnly := deletable
		if spec != nil {
			if ao := og(spec, "aliveOnly"); ao != nil {
				aliveOnly, _ = ao.(bool)
			}
		}
		var where any
		if spec != nil && truthy(og(spec, "where")) {
			w := strVal(og(spec, "where"))
			if aliveOnly {
				where = "(" + w + ") AND (deleted_at IS NULL)"
			} else {
				where = w
			}
		} else if aliveOnly {
			where = "deleted_at IS NULL"
		}
		sortedCols := make([]*uniqueGroupCol, len(g.cols))
		copy(sortedCols, g.cols)
		sort.SliceStable(sortedCols, func(i, j int) bool { return sortedCols[i].order < sortedCols[j].order })
		colNames := make([]any, len(sortedCols))
		for i, cc := range sortedCols {
			colNames[i] = cc.col
		}
		idx := newOo()
		idx.set("name", name)
		idx.set("columns", colNames)
		idx.set("using", "btree")
		idx.set("isUnique", true)
		if spec != nil {
			if nnd, _ := og(spec, "nullsNotDistinct").(bool); nnd {
				idx.set("nullsNotDistinct", true)
			}
		}
		if where != nil {
			idx.set("where", where)
		}
		out = append(out, idx)
	}
	return out
}

func snapshotColumn(name string, ordinal int, c any) *oo {
	hint := og(c, "inferredPgType")
	col := newOo()
	col.set("name", name)
	col.set("ordinalPosition", float64(ordinal))
	col.set("dataType", hint)
	col.set("typname", hint)
	col.set("isPrimaryKey", og(c, "isKey"))
	col.set("isUnique", og(c, "isUnique"))
	col.set("isPostgresIdentity", og(c, "usePostgresIdentity"))
	col.set("propertyKey", og(c, "propertyKey"))
	col.set("isNullable", og(c, "nullable"))
	if ds := og(c, "defaultSql"); ds != nil {
		col.set("defaultSql", ds)
	}
	return col
}

// buildEntitySnapshot — canonical entity-intent snapshot including the FLE
// artifact derivation: `<table>_pii` extension tables plus per-schema
// `crypto_keys` in insertion order of first use.
func buildEntitySnapshot(metas []*oo, generatedAt string) *oo {
	tables := newOo()
	cryptoKeysSchemas := newOo() // insertion-ordered set
	for _, meta := range metas {
		tableSchema := strVal(og(meta, "tableSchema"))
		tableName := strVal(og(meta, "tableName"))
		key := tableKey(tableSchema, tableName)
		columnsV, _ := meta.get("columns")
		columns := newOo()
		ord := 1
		type secured struct {
			sn string
			c  any
		}
		securedColumns := []secured{}
		for _, sn := range okeys(columnsV) {
			c := og(columnsV, sn)
			if fs, _ := og(c, "fieldSecured").(bool); fs {
				securedColumns = append(securedColumns, secured{sn, c})
			}
		}
		for _, sn := range okeys(columnsV) {
			c := og(columnsV, sn)
			if fs, _ := og(c, "fieldSecured").(bool); fs {
				continue
			}
			columns.set(sn, snapshotColumn(sn, ord, c))
			ord++
		}
		ug := uniqueGroups(meta)
		tableMeta := newOo()
		tableMeta.set("kind", "table")
		tableMeta.set("schema", tableSchema)
		tableMeta.set("name", tableName)
		tableMeta.set("entityClassName", og(meta, "entityClassName"))
		tableMeta.set("isAuditable", og(meta, "isAuditable"))
		tableMeta.set("columns", columns)
		if v := og(meta, "partition"); v != nil {
			tableMeta.set("partition", v)
		}
		if v := og(meta, "retention"); v != nil {
			tableMeta.set("retention", v)
		}
		if v := og(meta, "auditRetention"); v != nil {
			tableMeta.set("auditRetention", v)
		}
		if v := og(meta, "partitionChildOf"); v != nil {
			tableMeta.set("partitionChildOf", v)
		}
		metaIdx, hasIdx := meta.get("indexes")
		if (hasIdx && metaIdx != nil) || len(ug) > 0 {
			merged := []any{}
			if arr, ok := metaIdx.([]any); ok {
				merged = append(merged, arr...)
			}
			merged = append(merged, ug...)
			tableMeta.set("indexes", merged)
		}
		if fks, ok := meta.get("foreignKeys"); ok && fks != nil {
			if arr, ok2 := fks.([]any); ok2 && len(arr) > 0 {
				outFks := []any{}
				for _, fv := range arr {
					f := newOo()
					f.set("name", og(fv, "name"))
					f.set("column", og(fv, "column"))
					f.set("refSchema", og(fv, "refSchema"))
					f.set("refTable", og(fv, "refTable"))
					f.set("refColumn", og(fv, "refColumn"))
					f.set("onDelete", og(fv, "onDelete"))
					f.set("onUpdate", og(fv, "onUpdate"))
					outFks = append(outFks, f)
				}
				tableMeta.set("foreignKeys", outFks)
			}
		}
		tables.set(key, tableMeta)
		if len(securedColumns) > 0 {
			extColumns := newOo()
			eu := newOo()
			eu.set("name", "entity_uuid")
			eu.set("ordinalPosition", float64(1))
			eu.set("dataType", "uuid")
			eu.set("typname", "uuid")
			eu.set("isPrimaryKey", true)
			eu.set("isNullable", false)
			extColumns.set("entity_uuid", eu)
			extOrd := 2
			for _, sc := range securedColumns {
				xc := newOo()
				xc.set("name", sc.sn)
				xc.set("ordinalPosition", float64(extOrd))
				xc.set("dataType", "text")
				xc.set("typname", "text")
				xc.set("isPrimaryKey", false)
				xc.set("isNullable", true)
				extColumns.set(sc.sn, xc)
				extOrd++
			}
			ext := newOo()
			ext.set("kind", "table")
			ext.set("schema", tableSchema)
			ext.set("name", tableName+"_pii")
			ext.set("artifact", "fle_ext")
			ext.set("columns", extColumns)
			tables.set(tableKey(tableSchema, tableName+"_pii"), ext)
			cryptoKeysSchemas.set(tableSchema, true)
		}
	}
	for _, schema := range cryptoKeysSchemas.keys {
		ckCols := newOo()
		sid := newOo()
		sid.set("name", "subject_id")
		sid.set("ordinalPosition", float64(1))
		sid.set("dataType", "text")
		sid.set("typname", "text")
		sid.set("isPrimaryKey", true)
		sid.set("isNullable", false)
		ckCols.set("subject_id", sid)
		wd := newOo()
		wd.set("name", "wrapped_dek")
		wd.set("ordinalPosition", float64(2))
		wd.set("dataType", "text")
		wd.set("typname", "text")
		wd.set("isPrimaryKey", false)
		wd.set("isNullable", true)
		ckCols.set("wrapped_dek", wd)
		ca := newOo()
		ca.set("name", "created_at")
		ca.set("ordinalPosition", float64(3))
		ca.set("dataType", "timestamptz")
		ca.set("typname", "timestamptz")
		ca.set("isPrimaryKey", false)
		ca.set("isNullable", false)
		ca.set("defaultSql", "clock_timestamp()")
		ckCols.set("created_at", ca)
		da := newOo()
		da.set("name", "destroyed_at")
		da.set("ordinalPosition", float64(4))
		da.set("dataType", "timestamptz")
		da.set("typname", "timestamptz")
		da.set("isPrimaryKey", false)
		da.set("isNullable", true)
		ckCols.set("destroyed_at", da)
		ck := newOo()
		ck.set("kind", "table")
		ck.set("schema", schema)
		ck.set("name", "crypto_keys")
		ck.set("artifact", "fle_crypto_keys")
		ck.set("columns", ckCols)
		tables.set(tableKey(schema, "crypto_keys"), ck)
	}
	snap := newOo()
	snap.set("version", float64(1))
	snap.set("generatedAt", generatedAt)
	snap.set("source", "entities")
	snap.set("tables", tables)
	return snap
}

// ─── compare.py ─────────────────────────────────────────────────────────────

var wsParenRe = regexp.MustCompile(`[\s()]+`)
var wsParenQuoteRe = regexp.MustCompile(`[\s()"]+`)

func normWhere(w any) string {
	s, _ := w.(string)
	return strings.ToLower(wsParenRe.ReplaceAllString(s, ""))
}

func normKeys(s string) string {
	return strings.ToLower(wsParenQuoteRe.ReplaceAllString(s, ""))
}

func entityKeySig(ei any) any {
	if exprs, ok := og(ei, "expressions").([]any); ok && exprs != nil && len(exprs) > 0 {
		parts := []string{}
		for _, e := range exprs {
			parts = append(parts, strVal(e))
		}
		if cols, ok2 := og(ei, "columns").([]any); ok2 {
			for _, c := range cols {
				parts = append(parts, strVal(c))
			}
		}
		return normKeys(strings.Join(parts, ","))
	}
	return nil
}

var usingRe = regexp.MustCompile(`(?i)\busing\s+\w+`)

func dbKeySig(di any) string {
	if sig := entityKeySig(di); sig != nil {
		return sig.(string)
	}
	definition := strVal(og(di, "definition"))
	m := usingRe.FindStringIndex(definition)
	var open int
	if m != nil {
		open = strings.Index(definition[m[0]:], "(")
		if open >= 0 {
			open += m[0]
		}
	} else {
		open = strings.Index(definition, "(")
	}
	if open < 0 {
		return ""
	}
	depth := 0
	for i := open; i < len(definition); i++ {
		if definition[i] == '(' {
			depth++
		} else if definition[i] == ')' {
			depth--
			if depth == 0 {
				return normKeys(definition[open+1 : i])
			}
		}
	}
	return ""
}

func anySlice(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case []string:
		out := make([]any, len(t))
		for i, s := range t {
			out[i] = s
		}
		return out
	case []map[string]any:
		out := make([]any, len(t))
		for i, m := range t {
			out[i] = m
		}
		return out
	}
	return nil
}

func sameIndexKeys(ei, di any) bool {
	eSig := entityKeySig(ei)
	if eSig != nil {
		return eSig.(string) == dbKeySig(di)
	}
	ec := anySlice(og(ei, "columns"))
	dc := anySlice(og(di, "columns"))
	if len(ec) != len(dc) {
		return false
	}
	for i := range ec {
		if strVal(ec[i]) != strVal(dc[i]) {
			return false
		}
	}
	return true
}

func keyFlags(ix any) string {
	sortArr := anySlice(og(ix, "sort"))
	nullsArr := anySlice(og(ix, "nulls"))
	cols := anySlice(og(ix, "columns"))
	flags := []string{}
	for i := range cols {
		desc := false
		if i < len(sortArr) && strVal(sortArr[i]) == "desc" {
			desc = true
		}
		var nullsI any
		if i < len(nullsArr) {
			nullsI = nullsArr[i]
		}
		nullsFirst := desc
		if nullsI != nil {
			nullsFirst = strVal(nullsI) == "first"
		}
		f := "a"
		if desc {
			f = "d"
		}
		if nullsFirst {
			f += "f"
		} else {
			f += "l"
		}
		flags = append(flags, f)
	}
	return strings.Join(flags, ",")
}

func sameKeyOrder(ei, di any) bool {
	if entityKeySig(ei) != nil {
		return true
	}
	return keyFlags(ei) == keyFlags(di)
}

func sameWith(ei, di any) bool {
	ew := og(ei, "with")
	if ew == nil {
		return true
	}
	dw := og(di, "with")
	for _, k := range okeys(ew) {
		ev := og(ew, k)
		dv := og(dw, k)
		if jsNumStr(ev) != jsNumStr(dv) {
			return false
		}
	}
	return true
}

// jsNumStr — python str() equivalence for the scalar families the with-options
// carry: strings pass through, bools Title-case (python str(True)), numbers
// render int when whole (python str(1) → "1", str(1.5) → "1.5").
func jsNumStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "None"
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int:
		return strconv.Itoa(t)
	}
	return ""
}

func equivIndex(ei, di any) bool {
	eu, _ := og(ei, "isUnique").(bool)
	du, _ := og(di, "isUnique").(bool)
	if eu != du {
		return false
	}
	eUsing := strVal(og(ei, "using"))
	if eUsing == "" {
		eUsing = "btree"
	}
	dUsing := strVal(og(di, "using"))
	if dUsing == "" {
		dUsing = "btree"
	}
	if eUsing != dUsing {
		return false
	}
	if !sameIndexKeys(ei, di) {
		return false
	}
	if !sameKeyOrder(ei, di) {
		return false
	}
	if normWhere(og(ei, "where")) != normWhere(og(di, "where")) {
		return false
	}
	return sameWith(ei, di)
}

func indexByName(list any) (*oo, []any) {
	out := newOo()
	arr := anySlice(list)
	for _, iv := range arr {
		nm := strVal(og(iv, "name"))
		out.set(nm, iv)
	}
	return out, arr
}

func nowIso() string {
	now := time.Now().UTC()
	return fmt.Sprintf("%s.%03dZ", now.Format("2006-01-02T15:04:05"), now.Nanosecond()/1000000)
}

// compareSnapshots — the full mirror: table sets, column sets, rename
// heuristics, type/nullability/default/index/fk comparison. The diff tree is
// insertion-ordered exactly as the python dict assembly.
func compareSnapshots(entitySnap, dbSnap *oo) *oo {
	eTables, _ := entitySnap.get("tables")
	dTables, _ := dbSnap.get("tables")
	entityKeys := okeys(eTables)
	dbKeys := okeys(dTables)
	dbKeySet := map[string]bool{}
	for _, k := range dbKeys {
		dbKeySet[k] = true
	}
	entityKeySet := map[string]bool{}
	for _, k := range entityKeys {
		entityKeySet[k] = true
	}
	onlyInEntityTables := []any{}
	for _, k := range entityKeys {
		if !dbKeySet[k] {
			onlyInEntityTables = append(onlyInEntityTables, k)
		}
	}
	onlyInDatabaseTables := []any{}
	for _, k := range dbKeys {
		if !entityKeySet[k] {
			onlyInDatabaseTables = append(onlyInDatabaseTables, k)
		}
	}
	tables := newOo()
	anyRenameHeuristicReview := false
	for _, key := range entityKeys {
		if !dbKeySet[key] {
			continue
		}
		et := og(eTables, key)
		dt := og(dTables, key)
		etCols := og(et, "columns")
		dtCols := og(dt, "columns")
		eColSet := map[string]bool{}
		for _, c := range okeys(etCols) {
			eColSet[c] = true
		}
		dColSet := map[string]bool{}
		for _, c := range okeys(dtCols) {
			dColSet[c] = true
		}
		rawOnlyInEntity := []string{}
		for _, c := range okeys(etCols) {
			if !dColSet[c] {
				rawOnlyInEntity = append(rawOnlyInEntity, c)
			}
		}
		rawOnlyInDb := []string{}
		for _, c := range okeys(dtCols) {
			if !eColSet[c] {
				rawOnlyInDb = append(rawOnlyInDb, c)
			}
		}
		rh := findLikelyRenames(strVal(og(et, "schema")), strVal(og(et, "name")), rawOnlyInEntity, rawOnlyInDb, etCols, dtCols)
		if rh.userReviewRequired {
			anyRenameHeuristicReview = true
		}
		applyHeuristic := !rh.userReviewRequired
		renamedFromDb := map[string]bool{}
		renamedFromEntity := map[string]bool{}
		if applyHeuristic {
			for _, r := range rh.likelyRenames {
				dc, _ := r.get("databaseColumn")
				ec, _ := r.get("entityColumn")
				renamedFromDb[dc.(string)] = true
				renamedFromEntity[ec.(string)] = true
			}
		}
		onlyInEntityColumns := []any{}
		for _, c := range rawOnlyInEntity {
			if !renamedFromEntity[c] {
				onlyInEntityColumns = append(onlyInEntityColumns, c)
			}
		}
		onlyInDatabaseColumns := []any{}
		for _, c := range rawOnlyInDb {
			if !renamedFromDb[c] {
				onlyInDatabaseColumns = append(onlyInDatabaseColumns, c)
			}
		}
		typeMismatches := []any{}
		nullabilityMismatches := []any{}
		defaultMismatches := []any{}
		for _, col := range okeys(etCols) {
			if !dColSet[col] {
				continue
			}
			ec := og(etCols, col)
			dc := og(dtCols, col)
			eComp := comparablePgType(ec)
			dComp := comparablePgType(dc)
			if eComp != "unknown" && eComp != dComp {
				tm := newOo()
				tm.set("column", col)
				tm.set("entityComparable", eComp)
				tm.set("databaseComparable", dComp)
				tm.set("entityType", og(ec, "dataType"))
				dbType := og(dc, "dataType")
				if dbType == nil {
					dbType = og(dc, "formatType")
				}
				tm.set("databaseType", dbType)
				tm.set("entityTypname", og(ec, "typname"))
				tm.set("databaseTypname", og(dc, "typname"))
				typeMismatches = append(typeMismatches, tm)
			}
			en := og(ec, "isNullable")
			dn := og(dc, "isNullable")
			if en != nil && dn != nil && en != dn {
				nm := newOo()
				nm.set("column", col)
				nm.set("entityNullable", en)
				nm.set("databaseNullable", dn)
				nullabilityMismatches = append(nullabilityMismatches, nm)
			}
			if cd, _ := dbSnap.get("capturesDefaults"); cd == true {
				eDef := normalizeDefaultExpr(og(ec, "defaultSql"))
				dDef := normalizeDefaultExpr(og(dc, "defaultSql"))
				if ds, ok := dDef.(string); ok && strings.HasPrefix(ds, "nextval(") {
					continue
				}
				if !scalarEq(eDef, dDef) {
					dm := newOo()
					dm.set("column", col)
					dm.set("entityDefault", eDef)
					dm.set("databaseDefault", dDef)
					defaultMismatches = append(defaultMismatches, dm)
				}
			}
		}
		eIdx, eIdxArr := indexByName(og(et, "indexes"))
		dIdx, dIdxArr := indexByName(og(dt, "indexes"))
		_ = eIdxArr
		onlyInEntityIndexes := []any{}
		for _, k := range eIdx.keys {
			if dIdx.has(k) {
				continue
			}
			ei, _ := eIdx.get(k)
			found := false
			for _, dv := range dIdxArr {
				if equivIndex(ei, dv) {
					found = true
					break
				}
			}
			if !found {
				onlyInEntityIndexes = append(onlyInEntityIndexes, k)
			}
		}
		onlyInDatabaseIndexes := []any{}
		for _, k := range dIdx.keys {
			if !eIdx.has(k) {
				onlyInDatabaseIndexes = append(onlyInDatabaseIndexes, k)
			}
		}
		indexMismatches := []any{}
		for _, nm := range eIdx.keys {
			ei, _ := eIdx.get(nm)
			if !dIdx.has(nm) {
				continue
			}
			di, _ := dIdx.get(nm)
			if !scalarEq(og(ei, "using"), og(di, "using")) || !sameIndexKeys(ei, di) || normWhere(og(ei, "where")) != normWhere(og(di, "where")) || !sameKeyOrder(ei, di) || !sameWith(ei, di) {
				mm := newOo()
				mm.set("name", nm)
				mm.set("entityUsing", og(ei, "using"))
				mm.set("databaseUsing", og(di, "using"))
				mm.set("entityColumns", og(ei, "columns"))
				mm.set("databaseColumns", og(di, "columns"))
				if ic, _ := og(di, "isConstraint").(bool); ic {
					mm.set("databaseIsConstraint", true)
				}
				indexMismatches = append(indexMismatches, mm)
			}
		}
		eFk, _ := indexByName(og(et, "foreignKeys"))
		dFk, _ := indexByName(og(dt, "foreignKeys"))
		onlyInEntityForeignKeys := []any{}
		for _, k := range eFk.keys {
			if !dFk.has(k) {
				onlyInEntityForeignKeys = append(onlyInEntityForeignKeys, k)
			}
		}
		onlyInDatabaseForeignKeys := []any{}
		for _, k := range dFk.keys {
			if !eFk.has(k) {
				onlyInDatabaseForeignKeys = append(onlyInDatabaseForeignKeys, k)
			}
		}
		foreignKeyMismatches := []any{}
		for _, nm := range eFk.keys {
			if !dFk.has(nm) {
				continue
			}
			ef, _ := eFk.get(nm)
			df, _ := dFk.get(nm)
			eRef := strVal(og(ef, "refSchema")) + "." + strVal(og(ef, "refTable")) + "." + strVal(og(ef, "refColumn"))
			dRef := strVal(og(df, "refSchema")) + "." + strVal(og(df, "refTable")) + "." + strVal(og(df, "refColumn"))
			if eRef != dRef || !nilAwareEq(og(ef, "onDelete"), og(df, "onDelete")) || !nilAwareEq(og(ef, "onUpdate"), og(df, "onUpdate")) {
				fm := newOo()
				fm.set("name", nm)
				fm.set("entityRef", eRef)
				fm.set("databaseRef", dRef)
				fm.set("entityOnDelete", og(ef, "onDelete"))
				fm.set("databaseOnDelete", og(df, "onDelete"))
				foreignKeyMismatches = append(foreignKeyMismatches, fm)
			}
		}
		if len(onlyInEntityColumns) > 0 || len(onlyInDatabaseColumns) > 0 || len(rh.likelyRenames) > 0 ||
			len(rh.ambiguities) > 0 || len(typeMismatches) > 0 || len(nullabilityMismatches) > 0 ||
			len(defaultMismatches) > 0 || len(onlyInEntityIndexes) > 0 || len(indexMismatches) > 0 ||
			len(onlyInEntityForeignKeys) > 0 || len(foreignKeyMismatches) > 0 {
			entry := newOo()
			entry.set("onlyInEntityColumns", onlyInEntityColumns)
			entry.set("onlyInDatabaseColumns", onlyInDatabaseColumns)
			entry.set("likelyRenames", oosToAny(rh.likelyRenames))
			if rh.userReviewRequired {
				entry.set("renameHeuristicUserReviewRequired", true)
				entry.set("renameHeuristicAmbiguities", oosToAny(rh.ambiguities))
			}
			entry.set("typeMismatches", typeMismatches)
			entry.set("nullabilityMismatches", nullabilityMismatches)
			entry.set("defaultMismatches", defaultMismatches)
			entry.set("onlyInEntityIndexes", onlyInEntityIndexes)
			entry.set("onlyInDatabaseIndexes", onlyInDatabaseIndexes)
			entry.set("indexMismatches", indexMismatches)
			entry.set("onlyInEntityForeignKeys", onlyInEntityForeignKeys)
			entry.set("onlyInDatabaseForeignKeys", onlyInDatabaseForeignKeys)
			entry.set("foreignKeyMismatches", foreignKeyMismatches)
			tables.set(key, entry)
		}
	}
	out := newOo()
	out.set("version", float64(2))
	out.set("generatedAt", nowIso())
	out.set("onlyInEntityTables", onlyInEntityTables)
	out.set("onlyInDatabaseTables", onlyInDatabaseTables)
	if anyRenameHeuristicReview {
		out.set("renameHeuristicUserReviewRequired", true)
		out.set("renameHeuristicAgentInstruction", renameHeuristicAgentInstruction)
	}
	out.set("tables", tables)
	return out
}

func oosToAny(list []*oo) []any {
	out := make([]any, len(list))
	for i, o := range list {
		out[i] = o
	}
	return out
}

func scalarEq(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a == b
}

func nilAwareEq(a, b any) bool {
	return scalarEq(a, b)
}
