package dal

// schemaemit.go — go port of schema_diff/emit.py: patch emitter v2 —
// entity intent → SQL with execution sections. Byte fidelity is the
// contract — whitespace, quoting, section assembly and the final
// newline-collapse are replicated exactly.

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func entityPgType(col any) string {
	t := strVal(og(col, "formatType"))
	if t == "" {
		t = strVal(og(col, "typname"))
	}
	if t == "" {
		t = strVal(og(col, "dataType"))
	}
	t = strings.TrimSpace(t)
	if t != "" {
		return t
	}
	return "text"
}

func columnTypeDdl(col any) string {
	if pi, _ := og(col, "isPostgresIdentity").(bool); pi {
		return "bigint generated always as identity"
	}
	return entityPgType(col)
}

func defaultClause(col any) string {
	if !truthy(og(col, "defaultSql")) {
		return ""
	}
	if pi, _ := og(col, "isPostgresIdentity").(bool); pi {
		return ""
	}
	return " DEFAULT " + strVal(og(col, "defaultSql"))
}

func nullClause(col any) string {
	if n, ok := og(col, "isNullable").(bool); ok {
		if n {
			return ""
		}
		return " NOT NULL"
	}
	if pk, _ := og(col, "isPrimaryKey").(bool); pk {
		return " NOT NULL"
	}
	if uq, _ := og(col, "isUnique").(bool); uq {
		return " NOT NULL"
	}
	return ""
}

var slugNonAlnumRe = regexp.MustCompile(`[^a-zA-Z0-9_]`)
var slugMultiUnderscoreRe = regexp.MustCompile(`_+`)

func slugifyIdent(s string) string {
	out := slugMultiUnderscoreRe.ReplaceAllString(slugNonAlnumRe.ReplaceAllString(s, "_"), "_")
	if len(out) > 63 {
		out = out[:63]
	}
	if out == "" {
		return "uq"
	}
	return out
}

func indexDdl(ix any, t any, concurrently bool) string {
	fq := quoteIdent(strVal(og(t, "schema"))) + "." + quoteIdent(strVal(og(t, "name")))
	keys := []string{}
	for _, e := range anySlice(og(ix, "expressions")) {
		keys = append(keys, "("+strVal(e)+")")
	}
	opclass := strVal(og(ix, "opclass"))
	sortArr := anySlice(og(ix, "sort"))
	nullsArr := anySlice(og(ix, "nulls"))
	for i, cv := range anySlice(og(ix, "columns")) {
		c := strVal(cv)
		var s string
		if opclass != "" {
			s = quoteIdent(c) + " " + opclass
		} else {
			s = quoteIdent(c)
		}
		var sortI, nullsI string
		if i < len(sortArr) {
			sortI = strVal(sortArr[i])
		}
		if i < len(nullsArr) {
			nullsI = strVal(nullsArr[i])
		}
		if sortI == "desc" {
			s += " DESC"
		}
		if nullsI == "first" && sortI != "desc" {
			s += " NULLS FIRST"
		}
		if nullsI == "last" && sortI == "desc" {
			s += " NULLS LAST"
		}
		keys = append(keys, s)
	}
	keysJoined := strings.Join(keys, ", ")
	unique := ""
	if uq, _ := og(ix, "isUnique").(bool); uq {
		unique = "UNIQUE "
	}
	using := ""
	if u := strVal(og(ix, "using")); u == "btree" {
		using = ""
	} else if u != "" {
		using = " USING " + u
	}
	nnd := ""
	if uq2, _ := og(ix, "isUnique").(bool); uq2 {
		if n, _ := og(ix, "nullsNotDistinct").(bool); n {
			nnd = " NULLS NOT DISTINCT"
		}
	}
	withClause := ""
	if w := og(ix, "with"); w != nil {
		parts := []string{}
		for _, k := range okeys(w) {
			parts = append(parts, k+"='"+strVal(og(w, k))+"'")
		}
		if len(parts) > 0 {
			withClause = " WITH (" + strings.Join(parts, ", ") + ")"
		}
	}
	where := ""
	if truthy(og(ix, "where")) {
		where = " WHERE " + strVal(og(ix, "where"))
	}
	conc := ""
	if concurrently {
		conc = " CONCURRENTLY"
	}
	return "CREATE " + unique + "INDEX" + conc + " IF NOT EXISTS " + quoteIdent(slugifyIdent(strVal(og(ix, "name")))) +
		" ON " + fq + using + " (" + keysJoined + ")" + nnd + withClause + where + ";"
}

// jsStr — TS template-literal rendering for review-section comments:
// true/false/null lowercase literals, strings pass through.
func jsStr(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		if t {
			return "true"
		}
		return "false"
	case string:
		return t
	case float64:
		return strconvTrim(t)
	}
	return ""
}

// strconvTrim — shortest round-trip float rendering (python str() for the
// numeric families these paths carry: whole numbers render without the
// decimal point).
func strconvTrim(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func intStr(i int64) string {
	return strconv.FormatInt(i, 10)
}

func fkActionSql(action string) string {
	switch action {
	case "restrict":
		return "RESTRICT"
	case "cascade":
		return "CASCADE"
	case "set_null":
		return "SET NULL"
	case "set_default":
		return "SET DEFAULT"
	case "no_action":
		return "NO ACTION"
	}
	return strings.ToUpper(action)
}

func partitionSetupSql(t any) []string {
	p := og(t, "partition")
	fq := strVal(og(t, "schema")) + "." + strVal(og(t, "name"))
	premake := ""
	if pm := og(p, "premake"); pm != nil {
		premake = ", p_premake => " + pyNumStr(pm)
	}
	lines := []string{
		"SELECT partman.create_parent('" + fq + "', '" + strVal(og(p, "column")) + "', '" + strVal(og(p, "interval")) + "', 'range'" + premake + ");",
	}
	sets := []string{}
	if og(t, "retention") != nil {
		sets = append(sets, "retention = '"+strVal(og(og(t, "retention"), "duration"))+"'")
	}
	keepTable := "false"
	if kt, _ := og(p, "keepTable").(bool); kt {
		keepTable = "true"
	}
	sets = append(sets, "retention_keep_table = "+keepTable)
	lines = append(lines, "UPDATE partman.part_config SET "+strings.Join(sets, ", ")+" WHERE parent_table = '"+fq+"';")
	return lines
}

// pyNumStr — python f-string rendering of a partition numeric (premake):
// ints render bare, floats trim trailing zeros.
func pyNumStr(v any) string {
	switch t := v.(type) {
	case float64:
		if t == float64(int64(t)) {
			return intStr(int64(t))
		}
		return strconvTrim(t)
	case int:
		return intStr(int64(t))
	case string:
		return t
	}
	return ""
}

func createTableSql(t any) []string {
	lines := []string{}
	fq := quoteIdent(strVal(og(t, "schema"))) + "." + quoteIdent(strVal(og(t, "name")))
	colsV := og(t, "columns")
	type colOrd struct {
		c   any
		ord float64
	}
	cols := []colOrd{}
	for _, name := range okeys(colsV) {
		c := og(colsV, name)
		o, ok := ordinalOf(c)
		if !ok {
			o = 9999
		}
		cols = append(cols, colOrd{c, o})
	}
	sort.SliceStable(cols, func(i, j int) bool { return cols[i].ord < cols[j].ord })
	parts := []string{}
	for _, co := range cols {
		c := co.c
		parts = append(parts, "  "+quoteIdent(strVal(og(c, "name")))+" "+columnTypeDdl(c)+defaultClause(c)+nullClause(c))
	}
	pkCols := []string{}
	for _, co := range cols {
		if pk, _ := og(co.c, "isPrimaryKey").(bool); pk {
			pkCols = append(pkCols, strVal(og(co.c, "name")))
		}
	}
	if part := og(t, "partition"); part != nil {
		pcol := strVal(og(part, "column"))
		found := false
		for _, p := range pkCols {
			if p == pcol {
				found = true
			}
		}
		if !found {
			pkCols = append(pkCols, pcol)
		}
	}
	if len(pkCols) > 0 {
		quoted := make([]string, len(pkCols))
		for i, c := range pkCols {
			quoted[i] = quoteIdent(c)
		}
		parts = append(parts, "  PRIMARY KEY ("+strings.Join(quoted, ", ")+")")
	}
	for _, fv := range anySlice(og(t, "foreignKeys")) {
		parts = append(parts,
			"  CONSTRAINT "+quoteIdent(slugifyIdent(strVal(og(fv, "name"))))+" FOREIGN KEY ("+quoteIdent(strVal(og(fv, "column")))+")"+
				" REFERENCES "+quoteIdent(strVal(og(fv, "refSchema")))+"."+quoteIdent(strVal(og(fv, "refTable")))+" ("+quoteIdent(strVal(og(fv, "refColumn")))+")"+
				" ON DELETE "+fkActionSql(strVal(og(fv, "onDelete")))+" ON UPDATE "+fkActionSql(strVal(og(fv, "onUpdate"))))
	}
	partitioned := og(t, "partition") != nil
	lines = append(lines, "CREATE TABLE IF NOT EXISTS "+fq+" (")
	lines = append(lines, strings.Join(parts, ",\n"))
	partitionTail := ""
	if partitioned {
		partitionTail = " PARTITION BY RANGE (" + quoteIdent(strVal(og(og(t, "partition"), "column"))) + ")"
	}
	lines = append(lines, ")"+partitionTail+";")
	return lines
}

var multiNewlineRe = regexp.MustCompile(`\n{3,}`)

// buildSqlPatchFromMetaDiff — best-effort SQL to move the TARGET database
// toward entity intent. Destructive changes never emitted — DB-only objects
// are WARNs.
func buildSqlPatchFromMetaDiff(entitySnap, diff *oo) string {
	safe := []string{}
	notx := []string{}
	review := []string{}
	warns := []string{}
	eTables, _ := entitySnap.get("tables")
	needsPgcrypto := false
	needsUuidOssp := false
	for _, tk := range okeys(eTables) {
		t := og(eTables, tk)
		for _, cn := range okeys(og(t, "columns")) {
			ds := strVal(og(og(og(t, "columns"), cn), "defaultSql"))
			if strings.Contains(ds, "gen_random_uuid()") {
				needsPgcrypto = true
			}
			if strings.Contains(ds, "uuid_generate_v4()") {
				needsUuidOssp = true
			}
		}
	}
	if needsPgcrypto {
		safe = append(safe, `CREATE EXTENSION IF NOT EXISTS "pgcrypto";`)
		safe = append(safe, "")
	} else if needsUuidOssp {
		safe = append(safe, `CREATE EXTENSION IF NOT EXISTS "uuid-ossp";`)
		safe = append(safe, "")
	}
	for _, kv := range anySlice(og(diff, "onlyInEntityTables")) {
		key := strVal(kv)
		t := og(eTables, key)
		if t == nil {
			continue
		}
		if strVal(og(t, "schema")) != "public" {
			safe = append(safe, "CREATE SCHEMA IF NOT EXISTS "+quoteIdent(strVal(og(t, "schema")))+";")
			safe = append(safe, "")
		}
		safe = append(safe, createTableSql(t)...)
		safe = append(safe, "")
		if og(t, "partition") != nil {
			safe = append(safe, partitionSetupSql(t)...)
			safe = append(safe, "")
		}
		for _, ix := range anySlice(og(t, "indexes")) {
			safe = append(safe, indexDdl(ix, t, false))
		}
		safe = append(safe, "")
		if aud, _ := og(t, "isAuditable").(bool); aud {
			auditTableName := strVal(og(t, "name")) + "_audit"
			fqAudit := quoteIdent(strVal(og(t, "schema"))) + "." + quoteIdent(auditTableName)
			fqAuditReg := strVal(og(t, "schema")) + "." + auditTableName
			hasSurrogate := og(og(t, "columns"), "id") != nil
			auditRetention := strVal(og(t, "auditRetention"))
			if auditRetention == "" {
				auditRetention = "12 months"
			}
			safe = append(safe, "CREATE TABLE IF NOT EXISTS "+fqAudit+" (")
			safe = append(safe, `  "uuid" uuid NOT NULL DEFAULT uuidv7(),`)
			if hasSurrogate {
				safe = append(safe, `  "entity_id" bigint NOT NULL,`)
			}
			safe = append(safe, `  "entity_uuid" uuid NOT NULL,`)
			safe = append(safe, `  "action" text NOT NULL,`)
			safe = append(safe, `  "changed_at" timestamptz NOT NULL,`)
			safe = append(safe, `  "changed_by" text NOT NULL DEFAULT 'system',`)
			safe = append(safe, `  "version" integer NOT NULL,`)
			safe = append(safe, `  "delta" jsonb NOT NULL,`)
			safe = append(safe, `  PRIMARY KEY ("uuid", "changed_at")`)
			safe = append(safe, `) PARTITION BY RANGE ("changed_at");`)
			safe = append(safe, "")
			safe = append(safe, "SELECT partman.create_parent('"+fqAuditReg+"', 'changed_at', '1 month', 'range');")
			safe = append(safe, "UPDATE partman.part_config SET retention = '"+auditRetention+"', retention_keep_table = false WHERE parent_table = '"+fqAuditReg+"';")
			safe = append(safe, "")
			safe = append(safe, "CREATE INDEX IF NOT EXISTS "+quoteIdent(auditTableName+"_entity_uuid_idx")+" ON "+fqAudit+` ("entity_uuid");`)
			safe = append(safe, "CREATE INDEX IF NOT EXISTS "+quoteIdent(auditTableName+"_action_idx")+" ON "+fqAudit+` ("action");`)
			safe = append(safe, "")
		}
	}
	diffTables := og(diff, "tables")
	for _, key := range okeys(diffTables) {
		tab := og(diffTables, key)
		tmeta := og(eTables, key)
		if tmeta == nil {
			continue
		}
		fq := quoteIdent(strVal(og(tmeta, "schema"))) + "." + quoteIdent(strVal(og(tmeta, "name")))
		tableReview := false
		if v := og(tab, "renameHeuristicUserReviewRequired"); v == true {
			tableReview = true
		}
		for _, cv := range anySlice(og(tab, "onlyInEntityColumns")) {
			col := strVal(cv)
			cmeta := og(og(tmeta, "columns"), col)
			if cmeta == nil {
				continue
			}
			safe = append(safe, "ALTER TABLE "+fq+" ADD COLUMN IF NOT EXISTS "+quoteIdent(col)+" "+columnTypeDdl(cmeta)+defaultClause(cmeta)+nullClause(cmeta)+";")
			if pk, _ := og(cmeta, "isPrimaryKey").(bool); pk {
				warns = append(warns, `-- WARN: PK column "`+col+`" added; ensure table/backfill before relying on NOT NULL + PK`)
			}
		}
		for _, nv := range anySlice(og(tab, "onlyInEntityIndexes")) {
			name := strVal(nv)
			var ix any
			for _, iv := range anySlice(og(tmeta, "indexes")) {
				if strVal(og(iv, "name")) == name {
					ix = iv
					break
				}
			}
			if ix == nil {
				continue
			}
			notx = append(notx, indexDdl(ix, tmeta, true))
		}
		if renames := anySlice(og(tab, "likelyRenames")); len(renames) > 0 {
			review = append(review, "")
			diffReview := false
			if v := og(diff, "renameHeuristicUserReviewRequired"); v == true {
				diffReview = true
			}
			if tableReview || diffReview {
				review = append(review, "/* Heuristic RENAME — ambiguity detected; uncomment after choice:")
				for _, rv := range renames {
					review = append(review, "-- "+strVal(og(rv, "suggestedSql")))
				}
				review = append(review, "*/")
			} else {
				review = append(review, "-- Heuristic renames (no ambiguity flag on this table):")
				for _, rv := range renames {
					review = append(review, strVal(og(rv, "suggestedSql")))
				}
			}
			review = append(review, "")
		}
		for _, mv := range anySlice(og(tab, "typeMismatches")) {
			colName := strVal(og(mv, "column"))
			cm := og(og(tmeta, "columns"), colName)
			target := entityPgType(cm)
			if cm == nil {
				target = entityPgType(map[string]any{"name": colName})
			}
			review = append(review, `-- REVIEW type change "`+colName+`" entity≈`+strVal(og(mv, "entityComparable"))+` db≈`+strVal(og(mv, "databaseComparable"))+` (may rewrite the table)`)
			review = append(review, "ALTER TABLE "+fq+" ALTER COLUMN "+quoteIdent(colName)+" TYPE "+target+";")
		}
		for _, mv := range anySlice(og(tab, "nullabilityMismatches")) {
			colName := strVal(og(mv, "column"))
			op := "DROP NOT NULL"
			if en, ok := og(mv, "entityNullable").(bool); ok && !en {
				op = "SET NOT NULL"
			}
			review = append(review, `-- REVIEW nullability "`+colName+`" entity=`+jsStr(og(mv, "entityNullable"))+" db="+jsStr(og(mv, "databaseNullable"))+" (SET NOT NULL fails on existing NULLs)")
			review = append(review, "ALTER TABLE "+fq+" ALTER COLUMN "+quoteIdent(colName)+" "+op+";")
		}
		for _, mv := range anySlice(og(tab, "defaultMismatches")) {
			colName := strVal(og(mv, "column"))
			var authored any
			if cm := og(og(tmeta, "columns"), colName); cm != nil {
				authored = og(cm, "defaultSql")
			}
			dbDef := "(none)"
			if dd := og(mv, "databaseDefault"); dd != nil {
				dbDef = strVal(dd)
			}
			if authored == nil {
				review = append(review, `-- drop default "`+colName+`" (db=`+dbDef+`)`)
				review = append(review, "ALTER TABLE "+fq+" ALTER COLUMN "+quoteIdent(colName)+" DROP DEFAULT;")
			} else {
				review = append(review, `-- set default "`+colName+`" → `+strVal(authored)+` (db=`+dbDef+`)`)
				review = append(review, "ALTER TABLE "+fq+" ALTER COLUMN "+quoteIdent(colName)+" SET DEFAULT "+strVal(authored)+";")
			}
		}
		for _, mv := range anySlice(og(tab, "indexMismatches")) {
			name := strVal(og(mv, "name"))
			var ix any
			for _, iv := range anySlice(og(tmeta, "indexes")) {
				if strVal(og(iv, "name")) == name {
					ix = iv
					break
				}
			}
			if ix == nil {
				continue
			}
			var drop string
			if og(mv, "databaseIsConstraint") == true {
				drop = "ALTER TABLE " + fq + " DROP CONSTRAINT IF EXISTS " + quoteIdent(name) + ";"
			} else {
				drop = "DROP INDEX IF EXISTS " + quoteIdent(strVal(og(tmeta, "schema"))) + "." + quoteIdent(name) + ";"
			}
			review = append(review,
				`-- REVIEW index "`+name+`" redefined (entity using=`+jsStr(og(mv, "entityUsing"))+
					" cols="+joinStrs(anySlice(og(mv, "entityColumns")))+" vs db using="+jsStr(og(mv, "databaseUsing"))+
					" cols="+joinStrs(anySlice(og(mv, "databaseColumns")))+")")
			review = append(review, drop)
			review = append(review, indexDdl(ix, tmeta, false))
		}
		for _, nv := range anySlice(og(tab, "onlyInEntityForeignKeys")) {
			name := strVal(nv)
			var f any
			for _, fv := range anySlice(og(tmeta, "foreignKeys")) {
				if strVal(og(fv, "name")) == name {
					f = fv
					break
				}
			}
			if f == nil {
				continue
			}
			review = append(review, `-- REVIEW new foreign key "`+name+`" on existing table`)
			review = append(review,
				"ALTER TABLE "+fq+" ADD CONSTRAINT "+quoteIdent(slugifyIdent(strVal(og(f, "name"))))+" FOREIGN KEY ("+quoteIdent(strVal(og(f, "column")))+")"+
					" REFERENCES "+quoteIdent(strVal(og(f, "refSchema")))+"."+quoteIdent(strVal(og(f, "refTable")))+" ("+quoteIdent(strVal(og(f, "refColumn")))+")"+
					" ON DELETE "+fkActionSql(strVal(og(f, "onDelete")))+" ON UPDATE "+fkActionSql(strVal(og(f, "onUpdate")))+";")
		}
		for _, cv := range anySlice(og(tab, "onlyInDatabaseColumns")) {
			warns = append(warns, `-- WARN: DB-only column "`+strVal(cv)+`" on `+key+` — not dropped`)
		}
		for _, nv := range anySlice(og(tab, "onlyInDatabaseIndexes")) {
			warns = append(warns, `-- WARN: DB-only index "`+strVal(nv)+`" on `+key+` — not dropped`)
		}
		for _, nv := range anySlice(og(tab, "onlyInDatabaseForeignKeys")) {
			warns = append(warns, `-- WARN: DB-only foreign key "`+strVal(nv)+`" on `+key+` — not dropped`)
		}
	}
	for _, kv := range anySlice(og(diff, "onlyInDatabaseTables")) {
		warns = append(warns, "-- WARN: table only in database: "+strVal(kv)+" — not dropped")
	}
	header := []string{"-- Primebrick: entity → database patch"}
	hasReview := len(review) > 0 || og(diff, "renameHeuristicUserReviewRequired") == true
	if hasReview {
		header = append(header, "-- pb:requires-review")
	}
	if len(notx) > 0 {
		header = append(header, "-- pb:segments")
	}
	header = append(header, "-- generatedAt: "+strVal(og(diff, "generatedAt")))
	header = append(header, "")
	if og(diff, "renameHeuristicUserReviewRequired") == true {
		header = append(header, "-- WARN: renameHeuristicUserReviewRequired — ambiguous renames commented below; resolve before approval.")
		header = append(header, "")
	}
	out := append(append([]string{}, header...), safe...)
	if len(notx) > 0 {
		out = append(out, "-- pb:begin-no-transaction")
		out = append(out, notx...)
		out = append(out, "-- pb:end-no-transaction")
		out = append(out, "")
	}
	if len(review) > 0 {
		out = append(out, "-- ── review section (runs only after approval) ──")
		out = append(out, review...)
		out = append(out, "")
	}
	if len(warns) > 0 {
		out = append(out, warns...)
	}
	return strings.TrimRight(multiNewlineRe.ReplaceAllString(strings.Join(out, "\n"), "\n\n"), " \t\n\r") + "\n"
}

func joinStrs(arr []any) string {
	parts := make([]string, len(arr))
	for i, v := range arr {
		parts[i] = strVal(v)
	}
	return strings.Join(parts, ",")
}
