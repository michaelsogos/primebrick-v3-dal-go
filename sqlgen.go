// sqlgen.go — SQL generators for the Repository write/read operations.
//
// Port of the python mirror `primebrick-v3-dal-py/src/primebrick_dal/sqlgen.py`
// (itself reverse-engineered from the TS reference contract, byte-exact
// against the fabric-spec sql-generation golden vectors). Pure builders:
// every operation returns an ordered list of steps (sql, params) — the exact
// text the client would send. No execution, no I/O.
//
// Construction rules reverse-engineered from the contract (never guessed):
//
//   - params are allocated LOGICALLY per operation (write positions first,
//     then identity, then version) — their $N numbering does not follow the
//     textual order of appearance across the CTE chain, it follows the write
//     positions.
//   - integer-typed temp-table slots coerce bigint inputs to number semantics
//     (in go: float64 — the honest analog of the TS `number` descriptor).
//   - audit stamps use clock_timestamp() inline, never a param.
//   - single-row add does NOT write version (server default); bulk add writes
//     version=1 explicitly as a number param.
package dal

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
)

const fixedTimeoutMs = 1800000

// SqlStep is one (sql, params) step of a generation transcript.
type SqlStep struct {
	Sql    string
	Params []any
}

func returningAll(entity EntityDecl) string {
	parts := make([]string, len(entity.Columns))
	for i, c := range entity.Columns {
		parts[i] = `"` + c.Name + `" AS "` + c.Name + `"`
	}
	return strings.Join(parts, ", ")
}

func selectList(entity EntityDecl) string {
	q := entity.Qualified()
	parts := make([]string, len(entity.Columns))
	for i, c := range entity.Columns {
		parts[i] = q + `."` + c.Name + `" AS "` + c.Name + `"`
	}
	return strings.Join(parts, ", ")
}

func hex16() string {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}

func colIndex(cols []Column, c Column) int {
	for i, x := range cols {
		if x.Name == c.Name {
			return i
		}
	}
	return -1
}

// ───────────────────────────── single-row add ─────────────────────────────

func buildAdd(entity EntityDecl, values map[string]any, actor string) []SqlStep {
	cols := []Column{}
	for _, c := range entity.DomainColumns {
		if _, ok := values[c.Name]; ok {
			cols = append(cols, c)
		}
	}
	colNames := make([]string, len(cols))
	for i, c := range cols {
		colNames[i] = `"` + c.Name + `"`
	}
	colList := strings.Join(colNames, ", ")
	auditTail := `"created_at", "created_by", "updated_at", "updated_by"`
	insertCols := auditTail
	if len(cols) > 0 {
		insertCols = colList + ", " + auditTail
	}

	params := []any{}
	for _, c := range cols {
		params = append(params, values[c.Name])
	}
	createdByIx := len(params) + 1
	params = append(params, actor)
	updatedByIx := len(params) + 1
	params = append(params, actor)

	placeholders := make([]string, len(cols))
	for i := range cols {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
	}
	valuesSql := fmt.Sprintf("(%s, clock_timestamp(), $%d, clock_timestamp(), $%d)",
		strings.Join(placeholders, ", "), createdByIx, updatedByIx)

	uniqueCols := []Column{}
	for _, c := range cols {
		if c.Unique {
			uniqueCols = append(uniqueCols, c)
		}
	}
	cases := []string{}
	wheres := []string{}
	for _, c := range uniqueCols {
		ix := colIndex(cols, c) + 1
		pred := fmt.Sprintf(`(t."%s" IS NOT DISTINCT FROM $%d AND $%d IS NOT NULL)`, c.Name, ix, ix)
		cases = append(cases,
			fmt.Sprintf("         CASE WHEN %s THEN '%s' END AS c_constraint,\n", pred, c.Name)+
				fmt.Sprintf("         CASE WHEN %s THEN jsonb_build_object('%s', $%d) END AS c_keys", pred, c.Name, ix))
		wheres = append(wheres, pred)
	}
	var whereSql string
	if len(wheres) == 1 {
		whereSql = "  WHERE " + wheres[0]
	} else {
		whereSql = "  WHERE " + strings.Join(wheres, "\n    OR ")
	}

	sql := "WITH ins AS (\n" +
		fmt.Sprintf("  INSERT INTO %s (%s) VALUES %s\n", entity.Qualified(), insertCols, valuesSql) +
		"  ON CONFLICT DO NOTHING\n" +
		fmt.Sprintf("  RETURNING %s\n", returningAll(entity)) +
		"),\n" +
		"conflict AS (\n" +
		`  SELECT t."uuid" AS c_uuid, t."deleted_at" AS c_deleted_at,` + "\n" +
		strings.Join(cases, ",\n") + "\n" +
		fmt.Sprintf("  FROM %s t\n", entity.Qualified()) +
		whereSql + "\n" +
		"  LIMIT 1\n" +
		"),\n" +
		"raised AS (\n" +
		"  SELECT public.pg_raise(\n" +
		"    CASE WHEN c.c_deleted_at IS NULL THEN 'ERR04' ELSE 'ERR05' END,\n" +
		fmt.Sprintf("    'add: unique constraint violation on %s',\n", entity.EntityClass) +
		"    jsonb_build_object(\n" +
		fmt.Sprintf("      'entity', '%s',\n", entity.EntityClass) +
		fmt.Sprintf("      'table', '%s',\n", entity.Dotted()) +
		"      'uuid', c.c_uuid::text,\n" +
		"      'constraint', c.c_constraint,\n" +
		"      'keys', c.c_keys\n" +
		"    )::text\n" +
		"  ) AS _raised\n" +
		"  FROM conflict c\n" +
		")\n" +
		"SELECT ins.* FROM ins WHERE NOT EXISTS (SELECT 1 FROM raised)"
	return []SqlStep{{Sql: sql, Params: params}}
}

// ───────────────────────────── single-row update ──────────────────────────

func buildUpdate(entity EntityDecl, payload map[string]any, actor string) []SqlStep {
	key := entity.KeyColumn().Name
	uuidV := payload[key]
	versionV := payload["version"]

	changed := []Column{}
	for _, c := range entity.DomainColumns {
		if _, ok := payload[c.Name]; ok {
			changed = append(changed, c)
		}
	}

	// allocation: $1 updated_by actor, $2.. changed domain values,
	// then key, then version
	params := []any{actor}
	slots := map[string]int{}
	for _, c := range changed {
		slots[c.Name] = len(params) + 1
		params = append(params, payload[c.Name])
	}
	keyIx := len(params) + 1
	params = append(params, uuidV)
	verIx := len(params) + 1
	params = append(params, versionV)

	setParts := []string{
		`"updated_at" = clock_timestamp()`,
		`"updated_by" = $1`,
		`"version" = "version" + 1`,
	}
	for _, c := range changed {
		setParts = append(setParts, fmt.Sprintf(`"%s" = $%d`, c.Name, slots[c.Name]))
	}
	setSql := strings.Join(setParts, ", ")

	uniqueChanged := []Column{}
	for _, c := range changed {
		if c.Unique {
			uniqueChanged = append(uniqueChanged, c)
		}
	}
	conflictCte := ""
	notExists := ""
	if len(uniqueChanged) > 0 {
		cases := []string{}
		preds := []string{}
		for _, c := range uniqueChanged {
			ix := slots[c.Name]
			pred := fmt.Sprintf(`(t."%s" IS NOT DISTINCT FROM $%d AND $%d IS NOT NULL)`, c.Name, ix, ix)
			cases = append(cases,
				fmt.Sprintf("         CASE WHEN %s THEN '%s' END AS c_constraint,\n", pred, c.Name)+
					fmt.Sprintf("         CASE WHEN %s THEN jsonb_build_object('%s', $%d) END AS c_keys", pred, c.Name, ix))
			preds = append(preds, pred)
		}
		var orSql string
		if len(preds) == 1 {
			orSql = preds[0]
		} else {
			orSql = strings.Join(preds, " OR ")
		}
		conflictCte = "conflict AS (\n" +
			`  SELECT t."uuid" AS c_uuid, t."deleted_at" AS c_deleted_at,` + "\n" +
			strings.Join(cases, ",\n") + "\n" +
			fmt.Sprintf("  FROM t0, %s t\n", entity.Qualified()) +
			fmt.Sprintf(`  WHERE t."uuid" IS DISTINCT FROM $%d`, keyIx) + "\n" +
			fmt.Sprintf("    AND (%s)\n", orSql) +
			"  LIMIT 1\n" +
			"),\n" +
			"raised AS (\n" +
			"  SELECT public.pg_raise(\n" +
			"    CASE WHEN c.c_deleted_at IS NULL THEN 'ERR04' ELSE 'ERR05' END,\n" +
			fmt.Sprintf("    'update: unique constraint violation on %s',\n", entity.EntityClass) +
			"    jsonb_build_object(\n" +
			fmt.Sprintf("      'entity', '%s',\n", entity.EntityClass) +
			fmt.Sprintf("      'table', '%s',\n", entity.Dotted()) +
			"      'uuid', c.c_uuid::text,\n" +
			"      'constraint', c.c_constraint,\n" +
			"      'keys', c.c_keys\n" +
			"    )::text\n" +
			"  ) AS _raised\n" +
			"  FROM conflict c\n" +
			"),\n"
		notExists = "\n    AND NOT EXISTS (SELECT 1 FROM raised)"
	}

	sql := "WITH matched AS (\n" +
		fmt.Sprintf(`  SELECT * FROM %s WHERE "uuid" = $%d`, entity.Qualified(), keyIx) + "\n" +
		"),\n" +
		"guard AS (\n" +
		"  SELECT public.pg_raise(\n" +
		"    'ERR10',\n" +
		"    'update: identity match resolved to multiple rows',\n" +
		"    jsonb_build_object(\n" +
		fmt.Sprintf(`      'table', '"%s"."%s"',`, entity.Schema, entity.Table) + "\n" +
		fmt.Sprintf(`      'match', jsonb_build_object('uuid', $%d)`, keyIx) + "\n" +
		"    )::text\n" +
		"  ) AS _raised\n" +
		"  WHERE (SELECT count(*) FROM matched) > 1\n" +
		"),\n" +
		"t0 AS (\n" +
		fmt.Sprintf(`  SELECT * FROM matched WHERE 1=1 AND "version" = $%d`, verIx) + "\n" +
		"),\n" +
		conflictCte +
		"upd AS (\n" +
		fmt.Sprintf(`  UPDATE %s SET %s WHERE "uuid" = $%d AND "version" = $%d`, entity.Qualified(), setSql, keyIx, verIx) +
		notExists + "\n" +
		fmt.Sprintf("  RETURNING %s\n", returningAll(entity)) +
		")\n" +
		"SELECT * FROM upd"
	return []SqlStep{{Sql: sql, Params: params}}
}

// ───────────────────────────── single-row delete ──────────────────────────

func buildDelete(entity EntityDecl, match map[string]any, actor string) []SqlStep {
	key := entity.KeyColumn().Name
	// allocation: $1 deleted_by actor, $2 updated_by actor, $3 key, $4 version
	params := []any{actor, actor, match[key], match["version"]}
	keyIx, verIx := 3, 4

	sql := "WITH matched AS (\n" +
		fmt.Sprintf(`  SELECT * FROM %s WHERE "uuid" = $%d`, entity.Qualified(), keyIx) + "\n" +
		"),\n" +
		"guard AS (\n" +
		"  SELECT public.pg_raise(\n" +
		"    'ERR10',\n" +
		"    'delete: identity match resolved to multiple rows',\n" +
		"    jsonb_build_object(\n" +
		fmt.Sprintf(`      'table', '"%s"."%s"',`, entity.Schema, entity.Table) + "\n" +
		fmt.Sprintf(`      'match', jsonb_build_object('uuid', $%d)`, keyIx) + "\n" +
		"    )::text\n" +
		"  ) AS _raised\n" +
		"  WHERE (SELECT count(*) FROM matched) > 1\n" +
		"),\n" +
		"w AS (\n" +
		fmt.Sprintf(`  UPDATE %s SET "deleted_at" = clock_timestamp(), "deleted_by" = $1, `, entity.Qualified()) +
		`"updated_at" = clock_timestamp(), "updated_by" = $2, "version" = "version" + 1 ` +
		fmt.Sprintf(`WHERE "uuid" = $%d AND "version" = $%d`, keyIx, verIx) + "\n" +
		"    AND NOT EXISTS (SELECT 1 FROM guard)\n" +
		fmt.Sprintf("  RETURNING %s\n", returningAll(entity)) +
		")\n" +
		"SELECT * FROM w"
	return []SqlStep{{Sql: sql, Params: params}}
}

// ───────────────────────────── reads ──────────────────────────────────────

func buildFindByUUID(entity EntityDecl, uuid string) []SqlStep {
	sql := fmt.Sprintf("SELECT %s FROM %s ", selectList(entity), entity.Qualified()) +
		fmt.Sprintf(`WHERE %s."deleted_at" IS NULL AND %s."uuid" = $1`, entity.Qualified(), entity.Qualified())
	return []SqlStep{{Sql: sql, Params: []any{uuid}}}
}

func buildFindAll(entity EntityDecl, includeDeleted bool) []SqlStep {
	where := ""
	if !includeDeleted {
		where = fmt.Sprintf(` WHERE %s."deleted_at" IS NULL`, entity.Qualified())
	}
	sql := fmt.Sprintf("SELECT %s FROM %s%s", selectList(entity), entity.Qualified(), where)
	return []SqlStep{{Sql: sql, Params: []any{}}}
}

// ───────────────────────────── bulk: shared pieces ────────────────────────

func bulkPrefix() []SqlStep {
	return []SqlStep{
		{Sql: "BEGIN", Params: []any{}},
		{Sql: fmt.Sprintf("SET LOCAL statement_timeout TO %d", fixedTimeoutMs), Params: []any{}},
	}
}

func dupCheck(opName string, entity EntityDecl, tmp string) string {
	return "WITH dup AS (\n" +
		"  SELECT tmp.row_ix, count(*) AS hits\n" +
		fmt.Sprintf(`  FROM "%s" tmp`, tmp) + "\n" +
		fmt.Sprintf(`  JOIN %s t ON t."uuid" = tmp."uuid"`, entity.Qualified()) + "\n" +
		"  GROUP BY tmp.row_ix\n" +
		"  HAVING count(*) > 1\n" +
		"),\n" +
		"det AS (\n" +
		"  SELECT coalesce(jsonb_agg(to_jsonb(x)), '[]'::jsonb) AS rows\n" +
		"  FROM (SELECT row_ix, hits FROM dup ORDER BY row_ix LIMIT 10) x\n" +
		")\n" +
		"SELECT public.pg_raise(\n" +
		"  'ERR10',\n" +
		fmt.Sprintf("  '%s: ambiguous identity — item(s) matched multiple rows on %s',\n", opName, entity.EntityClass) +
		"  jsonb_build_object(\n" +
		fmt.Sprintf("    'entity', '%s',\n", entity.EntityClass) +
		fmt.Sprintf("    'table', '%s',\n", entity.Dotted()) +
		"    'rows', det.rows\n" +
		"  )::text\n" +
		")\n" +
		"FROM det\n" +
		"WHERE EXISTS (SELECT 1 FROM dup)"
}

func staleCheck(opName string, entity EntityDecl, tmp string) string {
	return "WITH st AS (\n" +
		`  SELECT tmp.row_ix AS s_ix, jsonb_build_object('uuid', tmp."uuid") AS s_match,` + "\n" +
		`         t."uuid" AS s_pk,` + "\n" +
		`         t."version" AS s_actual, tmp.expected_version AS s_expected,` + "\n" +
		`         (t."uuid" IS NULL) AS s_vanished` + "\n" +
		fmt.Sprintf(`  FROM "%s" tmp`, tmp) + "\n" +
		fmt.Sprintf(`  LEFT JOIN %s t ON t."uuid" = tmp."uuid"`, entity.Qualified()) + "\n" +
		`  WHERE t."uuid" IS NULL OR t."version" IS DISTINCT FROM tmp.expected_version` + "\n" +
		"),\n" +
		"agg AS (SELECT count(*) AS n, CASE WHEN bool_and(s_vanished) THEN 'ERR03' ELSE 'ERR01' END AS code FROM st),\n" +
		"det AS (\n" +
		"  SELECT coalesce(jsonb_agg(to_jsonb(x)), '[]'::jsonb) AS rows\n" +
		"  FROM (\n" +
		"    SELECT s_ix AS row_ix, s_pk AS pk, s_match AS match,\n" +
		"           s_expected AS expected_version, s_actual AS actual_version,\n" +
		"           s_vanished AS vanished,\n" +
		"           CASE WHEN s_vanished THEN 'ERR03' ELSE 'ERR01' END AS code\n" +
		"    FROM st ORDER BY s_ix LIMIT 10\n" +
		"  ) x\n" +
		")\n" +
		"SELECT public.pg_raise(\n" +
		"  agg.code,\n" +
		fmt.Sprintf("  '%s: stale or missing rows on %s',\n", opName, entity.EntityClass) +
		"  jsonb_build_object(\n" +
		fmt.Sprintf("    'entity', '%s',\n", entity.EntityClass) +
		fmt.Sprintf("    'table', '%s',\n", entity.Dotted()) +
		"    'stale', agg.n,\n" +
		"    'rows', det.rows\n" +
		"  )::text\n" +
		")\n" +
		"FROM agg, det\n" +
		"WHERE agg.n > 0"
}

// ───────────────────────────── bulk add ───────────────────────────────────

func buildAddMany(entity EntityDecl, rows []map[string]any, actor string) []SqlStep {
	tmp := fmt.Sprintf("tmp_add_%s_%s", entity.Table, hex16())
	steps := bulkPrefix()

	domCols := entity.DomainColumns
	domNames := make([]string, len(domCols))
	for i, c := range domCols {
		domNames[i] = `"` + c.Name + `"`
	}
	domList := strings.Join(domNames, ", ")
	tmpCols := domList + `, "created_at", "created_by", "updated_at", "updated_by", "version"`

	steps = append(steps, SqlStep{
		Sql: fmt.Sprintf(`CREATE TEMP TABLE "%s" ON COMMIT DROP AS SELECT %s `, tmp, tmpCols) +
			fmt.Sprintf("FROM %s WHERE false", entity.Qualified()),
		Params: []any{},
	})

	params := []any{}
	tuples := []string{}
	for _, row := range rows {
		slots := []string{}
		for _, c := range domCols {
			slots = append(slots, fmt.Sprintf("$%d", len(params)+1))
			params = append(params, row[c.Name])
		}
		createdIx := len(params) + 1
		params = append(params, actor)
		updatedIx := len(params) + 1
		params = append(params, actor)
		verIx := len(params) + 1
		params = append(params, float64(1))
		tuples = append(tuples,
			fmt.Sprintf("(%s, clock_timestamp(), $%d, clock_timestamp(), $%d, $%d)",
				strings.Join(slots, ", "), createdIx, updatedIx, verIx))
	}
	steps = append(steps, SqlStep{
		Sql:    fmt.Sprintf(`INSERT INTO "%s" (%s) VALUES `, tmp, tmpCols) + strings.Join(tuples, ", "),
		Params: params,
	})

	cases := []string{}
	joins := []string{}
	for _, c := range domCols {
		if c.Unique {
			pred := fmt.Sprintf(`(t."%[1]s" IS NOT DISTINCT FROM tmp."%[1]s" AND tmp."%[1]s" IS NOT NULL)`, c.Name)
			cases = append(cases,
				fmt.Sprintf("         CASE WHEN %s THEN '%s' END AS c_constraint,\n", pred, c.Name)+
					fmt.Sprintf(`         CASE WHEN %s THEN jsonb_build_object('%s', tmp."%s") END AS c_keys`, pred, c.Name, c.Name))
			joins = append(joins, pred)
		}
	}
	var joinSql string
	if len(joins) == 1 {
		joinSql = joins[0]
	} else {
		joinSql = strings.Join(joins, " OR ")
	}
	steps = append(steps, SqlStep{
		Sql: "WITH conf AS (\n" +
			`  SELECT t."uuid" AS c_uuid, NULL AS c_input_uuid,` + "\n" +
			`         t."deleted_at" AS c_deleted_at,` + "\n" +
			strings.Join(cases, ",\n") + "\n" +
			fmt.Sprintf(`  FROM "%s" tmp`, tmp) + "\n" +
			fmt.Sprintf("  JOIN %s t ON %s\n", entity.Qualified(), joinSql) +
			"),\n" +
			"agg AS (SELECT count(*) AS n, bool_and(c_deleted_at IS NOT NULL) AS all_del FROM conf),\n" +
			"det AS (\n" +
			"  SELECT coalesce(jsonb_agg(to_jsonb(x)), '[]'::jsonb) AS rows\n" +
			"  FROM (\n" +
			"    SELECT c_uuid AS uuid, c_input_uuid AS input_uuid,\n" +
			"           CASE WHEN c_deleted_at IS NULL THEN 'ERR04' ELSE 'ERR05' END AS code,\n" +
			`           (c_deleted_at IS NOT NULL) AS deleted, c_constraint AS "constraint",` + "\n" +
			"           c_keys AS keys\n" +
			"    FROM conf LIMIT 10\n" +
			"  ) x\n" +
			")\n" +
			"SELECT public.pg_raise(\n" +
			"  CASE WHEN agg.all_del THEN 'ERR05' ELSE 'ERR04' END,\n" +
			fmt.Sprintf("  'addMany: unique constraint violation on %s',\n", entity.EntityClass) +
			"  jsonb_build_object(\n" +
			fmt.Sprintf("    'entity', '%s',\n", entity.EntityClass) +
			fmt.Sprintf("    'table', '%s',\n", entity.Dotted()) +
			"    'conflicts', agg.n,\n" +
			"    'rows', det.rows\n" +
			"  )::text\n" +
			")\n" +
			"FROM agg, det\n" +
			"WHERE agg.n > 0",
		Params: []any{},
	})

	steps = append(steps, SqlStep{
		Sql:    fmt.Sprintf(`INSERT INTO %s (%s) SELECT %s FROM "%s"`, entity.Qualified(), tmpCols, tmpCols, tmp),
		Params: []any{},
	})
	steps = append(steps, SqlStep{Sql: "COMMIT", Params: []any{}})
	return steps
}

// ───────────────────────────── bulk update ────────────────────────────────

func buildUpdateMany(entity EntityDecl, rows []map[string]any, actor string) []SqlStep {
	tmp := fmt.Sprintf("tmp_update_%s_%s", entity.Table, hex16())
	steps := bulkPrefix()

	// updatable domain columns present in ANY row
	present := []Column{}
	for _, c := range entity.DomainColumns {
		found := false
		for _, r := range rows {
			if _, ok := r[c.Name]; ok {
				found = true
				break
			}
		}
		if found {
			present = append(present, c)
		}
	}
	presentNames := make([]string, len(present))
	for i, c := range present {
		presentNames[i] = `"` + c.Name + `"`
	}
	colsList := strings.Join(presentNames, ", ")
	tmpCols := `NULL::bigint AS row_ix, "uuid", ` + colsList + `, "updated_at", "updated_by", ` +
		"NULL::integer AS expected_version"
	steps = append(steps, SqlStep{
		Sql: fmt.Sprintf(`CREATE TEMP TABLE "%s" ON COMMIT DROP AS SELECT %s `, tmp, tmpCols) +
			fmt.Sprintf("FROM %s WHERE false", entity.Qualified()),
		Params: []any{},
	})

	insertCols := fmt.Sprintf(`(row_ix, "uuid", %s, "updated_at", "updated_by", "expected_version")`, colsList)
	params := []any{}
	tuples := []string{}
	for ix, row := range rows {
		slots := []string{}
		slots = append(slots, fmt.Sprintf("$%d", len(params)+1))
		params = append(params, float64(ix)) // row_ix — loop counter, number semantics
		slots = append(slots, fmt.Sprintf("$%d", len(params)+1))
		params = append(params, row["uuid"])
		for _, c := range present {
			slots = append(slots, fmt.Sprintf("$%d", len(params)+1))
			params = append(params, row[c.Name])
		}
		actorIx := len(params) + 1
		params = append(params, actor)
		verIx := len(params) + 1
		ver, _ := row["version"].(int64)
		verf, isFloat := row["version"].(float64)
		if isFloat {
			params = append(params, verf)
		} else {
			params = append(params, float64(ver)) // integer-typed slot — number coercion
		}
		// tuple layout: row_ix, uuid, <domain...>, clock, actor, expected_version
		head := slots[:2+len(present)]
		tuples = append(tuples,
			fmt.Sprintf("(%s, clock_timestamp(), $%d, $%d)", strings.Join(head, ", "), actorIx, verIx))
	}
	steps = append(steps, SqlStep{
		Sql:    fmt.Sprintf(`INSERT INTO "%s" %s VALUES `, tmp, insertCols) + strings.Join(tuples, ", "),
		Params: params,
	})

	steps = append(steps, SqlStep{Sql: dupCheck("updateMany", entity, tmp), Params: []any{}})
	steps = append(steps, SqlStep{Sql: staleCheck("updateMany", entity, tmp), Params: []any{}})

	setParts := []string{}
	for _, c := range present {
		setParts = append(setParts, fmt.Sprintf(`"%s" = tmp."%s"`, c.Name, c.Name))
	}
	setParts = append(setParts,
		`"updated_at" = tmp."updated_at"`,
		`"updated_by" = tmp."updated_by"`,
		fmt.Sprintf(`"version" = %s."version" + 1`, entity.Qualified()),
	)
	steps = append(steps, SqlStep{
		Sql: fmt.Sprintf("UPDATE %s SET %s ", entity.Qualified(), strings.Join(setParts, ", ")) +
			fmt.Sprintf(`FROM "%s" tmp WHERE %s."uuid" = tmp."uuid" `, tmp, entity.Qualified()) +
			fmt.Sprintf(`AND %s."version" = tmp.expected_version`, entity.Qualified()),
		Params: []any{},
	})
	steps = append(steps, SqlStep{Sql: "COMMIT", Params: []any{}})
	return steps
}

// ───────────────────────────── bulk delete ────────────────────────────────

func buildDeleteMany(entity EntityDecl, rows []map[string]any, actor string) []SqlStep {
	tmp := fmt.Sprintf("tmp_delete_%s_%s", entity.Table, hex16())
	steps := bulkPrefix()

	steps = append(steps, SqlStep{
		Sql: fmt.Sprintf(`CREATE TEMP TABLE "%s" ON COMMIT DROP AS SELECT NULL::bigint AS row_ix, `, tmp) +
			fmt.Sprintf(`"uuid", NULL::integer AS expected_version FROM %s WHERE false`, entity.Qualified()),
		Params: []any{},
	})

	params := []any{}
	tuples := []string{}
	for ix, row := range rows {
		r := len(params) + 1
		params = append(params, float64(ix))
		u := len(params) + 1
		params = append(params, row["uuid"])
		v := len(params) + 1
		ver, _ := row["version"].(int64)
		verf, isFloat := row["version"].(float64)
		if isFloat {
			params = append(params, verf)
		} else {
			params = append(params, float64(ver))
		}
		tuples = append(tuples, fmt.Sprintf("($%d, $%d, $%d)", r, u, v))
	}
	steps = append(steps, SqlStep{
		Sql:    fmt.Sprintf(`INSERT INTO "%s" (row_ix, "uuid", expected_version) VALUES `, tmp) + strings.Join(tuples, ", "),
		Params: params,
	})

	steps = append(steps, SqlStep{Sql: dupCheck("deleteMany", entity, tmp), Params: []any{}})
	steps = append(steps, SqlStep{Sql: staleCheck("deleteMany", entity, tmp), Params: []any{}})

	steps = append(steps, SqlStep{
		Sql: fmt.Sprintf(`UPDATE %s SET "deleted_at" = clock_timestamp(), "deleted_by" = $1, `, entity.Qualified()) +
			`"updated_at" = clock_timestamp(), "updated_by" = $2, ` +
			fmt.Sprintf(`"version" = %s."version" + 1 `, entity.Qualified()) +
			fmt.Sprintf(`FROM "%s" tmp WHERE %s."uuid" = tmp."uuid" `, tmp, entity.Qualified()) +
			fmt.Sprintf(`AND %s."version" = tmp.expected_version`, entity.Qualified()),
		Params: []any{actor, actor},
	})
	steps = append(steps, SqlStep{Sql: "COMMIT", Params: []any{}})
	return steps
}

// ───────────────────────────── dispatcher ─────────────────────────────────

// GenerateSQL is the sql-generation dispatcher — mirrors the python generate().
func GenerateSQL(entity EntityDecl, operation string, args map[string]any, actor string) ([]SqlStep, error) {
	switch operation {
	case "add":
		values, _ := args["values"].(map[string]any)
		return buildAdd(entity, values, actor), nil
	case "update":
		payload, _ := args["payload"].(map[string]any)
		return buildUpdate(entity, payload, actor), nil
	case "delete":
		match, _ := args["match"].(map[string]any)
		return buildDelete(entity, match, actor), nil
	case "findByUUID":
		uuid, _ := args["uuid"].(string)
		return buildFindByUUID(entity, uuid), nil
	case "findAll":
		include := false
		if filt, ok := args["filter"].(map[string]any); ok {
			if v, ok := filt["includeDeleted"].(bool); ok {
				include = v
			}
		}
		return buildFindAll(entity, include), nil
	case "addMany":
		rows := rowsOf(args["rows"])
		return buildAddMany(entity, rows, actor), nil
	case "updateMany":
		rows := rowsOf(args["rows"])
		return buildUpdateMany(entity, rows, actor), nil
	case "deleteMany":
		rows := rowsOf(args["rows"])
		return buildDeleteMany(entity, rows, actor), nil
	}
	return nil, fmt.Errorf("unknown operation %s", operation)
}

func rowsOf(v any) []map[string]any {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]map[string]any, len(arr))
	for i, x := range arr {
		if m, ok := x.(map[string]any); ok {
			out[i] = m
		} else {
			out[i] = map[string]any{}
		}
	}
	return out
}
