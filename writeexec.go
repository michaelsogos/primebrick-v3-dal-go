// writeexec.go — the live write executor: add/update/delete/restore against
// a real PostgreSQL, ported from the TS reference repository.ts write path.
// Behavioral fidelity is the contract — the fabric-spec write-path surface
// measures outcomes byte-exact: result projection shape, audit trail rows,
// error names/codes, optimistic-concurrency disambiguation.
//
// The executor consumes a runtime column meta (WriteEntityMeta) — the
// deliberate runtime projection of entity facts, mirroring the reference
// where EntityPersistenceMeta is the runtime truth distinct from authoring.
// Values flow as Go natives: int64 for bigint-semantic columns (including
// the int4-stored version pin — hydration widens by construction), int32
// for plain int4, time.Time for the timestamp family, string for text/uuid.
//
// pgx/v5 is the admitted driver (ratified batch admission, exact pin) —
// its first import lands atomically with this module by go module physics.

package dal

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ── runtime meta ────────────────────────────────────────────────────────────

// WriteColumnMeta — one persisted column as the write path needs it.
type WriteColumnMeta struct {
	SQLName             string
	PropertyKey         string
	PgType              string // effective storage type, lowercase ("text", "integer", "timestamptz", "uuid", …)
	IsKey               bool
	UsePostgresIdentity bool
	IsUnique            bool
	Nullable            bool
	DefaultSQL          string // empty — no default
	AuditableType       string // "", CREATED_AT, CREATED_BY, UPDATED_AT, UPDATED_BY, VERSION
	DeletableType       string // "", DELETED_AT, DELETED_BY
	WriteMode           string // "", "once" (write-once freeze), "only" (write-never-read)
}

// WriteEntityMeta — the entity runtime projection the executor runs against.
type WriteEntityMeta struct {
	EntityClassName string
	TableSchema     string
	TableName       string
	Columns         []*WriteColumnMeta // declaration order — the projection order contract
}

func (m *WriteEntityMeta) colByProp(prop string) *WriteColumnMeta {
	for _, c := range m.Columns {
		if c.PropertyKey == prop {
			return c
		}
	}
	return nil
}

func (m *WriteEntityMeta) colBySQL(sqlName string) *WriteColumnMeta {
	for _, c := range m.Columns {
		if c.SQLName == sqlName {
			return c
		}
	}
	return nil
}

func (m *WriteEntityMeta) pkColumn() *WriteColumnMeta {
	for _, c := range m.Columns {
		if c.IsKey {
			return c
		}
	}
	return nil
}

func (m *WriteEntityMeta) auditCol(kind string) *WriteColumnMeta {
	for _, c := range m.Columns {
		if c.AuditableType == kind {
			return c
		}
	}
	return nil
}

func (m *WriteEntityMeta) deletableCol(kind string) *WriteColumnMeta {
	for _, c := range m.Columns {
		if c.DeletableType == kind {
			return c
		}
	}
	return nil
}

// IsAuditable — runtime mirror of the reference predicate: any auditable
// column makes the entity auditable.
func (m *WriteEntityMeta) IsAuditable() bool {
	for _, c := range m.Columns {
		if c.AuditableType != "" {
			return true
		}
	}
	return false
}

func (m *WriteEntityMeta) qualifiedTable() string {
	if m.TableSchema == "" {
		return quoteIdent(m.TableName)
	}
	return quoteIdent(m.TableSchema) + "." + quoteIdent(m.TableName)
}

// ── write errors — the wire error contract: Class renders as the error name,
//    Message as the message, Code as error_code. PG-raised errors carry the
//    lowercase class "error" exactly as node-pg surfaces them. ──────────────

type WriteError struct {
	Class   string
	Message string
	Code    string
}

func (e *WriteError) Error() string { return e.Class + ": " + e.Message }

func newWriteError(class, code, msg string) *WriteError {
	return &WriteError{Class: class, Code: code, Message: msg}
}

func validationError(msg string) *WriteError {
	return newWriteError("ValidationError", "VALIDATION", msg)
}

// pgWriteError — a server-raised error surfaces with the lowercase "error"
// name and the SQLSTATE as the code, exactly as the reference wire shape.
func pgWriteError(pgErr *pgconn.PgError) *WriteError {
	return &WriteError{Class: "error", Code: pgErr.Code, Message: pgErr.Message}
}

// asPgError extracts the pgconn error when the failure is server-side.
func asPgError(err error) *pgconn.PgError {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr
	}
	return nil
}

// ── executor ────────────────────────────────────────────────────────────────

// WriteExecutor — the live write path against a pgx pool.
type WriteExecutor struct {
	Pool *pgxpool.Pool
}

func NewWriteExecutor(pool *pgxpool.Pool) *WriteExecutor { return &WriteExecutor{Pool: pool} }

// WriteRow — one ordered row flowing through the write path: RETURNING
// projections, pre-fetched old records, merge inputs. Insertion-ordered,
// values as Go natives.
type WriteRow struct {
	keys []string
	vals map[string]any
}

func NewWriteRow() *WriteRow { return &WriteRow{vals: map[string]any{}} }

func (r *WriteRow) Set(k string, v any) {
	if _, ok := r.vals[k]; !ok {
		r.keys = append(r.keys, k)
	}
	r.vals[k] = v
}

func (r *WriteRow) Get(k string) (any, bool) {
	v, ok := r.vals[k]
	return v, ok
}

func (r *WriteRow) Keys() []string { return append([]string(nil), r.keys...) }

// WritePayload — the ordered input record of one write op.
type WritePayload struct {
	keys []string
	vals map[string]any
}

func NewWritePayload() *WritePayload { return &WritePayload{vals: map[string]any{}} }

func (p *WritePayload) Set(k string, v any) {
	if _, ok := p.vals[k]; !ok {
		p.keys = append(p.keys, k)
	}
	p.vals[k] = v
}

func (p *WritePayload) Get(k string) (any, bool) {
	v, ok := p.vals[k]
	return v, ok
}

func (p *WritePayload) Has(k string) bool {
	_, ok := p.vals[k]
	return ok
}

func (p *WritePayload) Keys() []string { return append([]string(nil), p.keys...) }

// DalNow — the write-path sentinel: renders clock_timestamp() inline in SQL,
// never a bound parameter. Carried as a typed zero value through payloads.
type dalNowMarker struct{}

// DalNow — the singleton sentinel value for payload stamps.
var DalNow = dalNowMarker{}

const dalNowSQL = "clock_timestamp()"

// matchCondition — one identity predicate: WHERE <sqlName> = <param>.
type matchCondition struct {
	propertyKey string
	sqlName     string
	value       any
	col         *WriteColumnMeta
}

// ── small sql helpers ───────────────────────────────────────────────────────

func escapeSQLLiteral(s string) string { return `'` + strings.ReplaceAll(s, `'`, `''`) + `'` }

var uuidV7Re = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-7[0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)

func isUuidV7String(s string) bool { return uuidV7Re.MatchString(s) }

// identityWhere renders `a = $i AND b = $j …` over the conditions starting at
// paramStart, optionally alias-qualified.
func identityWhereSQL(conds []matchCondition, paramStart int, alias string) string {
	prefix := ""
	if alias != "" {
		prefix = alias + "."
	}
	parts := make([]string, len(conds))
	for i, c := range conds {
		parts[i] = fmt.Sprintf(`%s%s = $%d`, prefix, quoteIdent(c.sqlName), paramStart+i)
	}
	return strings.Join(parts, " AND ")
}

// pgParam converts a payload value into the driver parameter — the runtime
// io mirror of the reference jsValueToPgParam for the measured type family:
// timestamps pass as time.Time, the integer family widens to int64 uniformly,
// everything else unchanged. The column parameter mirrors the reference
// hints signature — codec hints (decimal/vector/jsonb) arrive with the waves
// that measure them.
func pgParam(value any, col *WriteColumnMeta) any {
	if value == nil {
		return nil
	}
	if _, ok := value.(dalNowMarker); ok {
		return value // sentinel handled upstream — never bound
	}
	// integer family widens to int64 uniformly — PG applies the assignment/
	// comparison casts exactly as it does for the reference bigint params.
	switch v := value.(type) {
	case int64:
		return v
	case int32:
		return int64(v)
	case int:
		return int64(v)
	}
	return value
}

// hydratePgValue widens driver values into entity-semantic types mirroring
// the reference pgValueToJsValue for the measured family: the VERSION pin
// and bigint columns read as int64, timestamps as time.Time, uuid as string.
func hydratePgValue(value any, col *WriteColumnMeta) any {
	if value == nil {
		return nil
	}
	if col.AuditableType == "VERSION" || col.PgType == "bigint" || col.PgType == "int8" {
		switch v := value.(type) {
		case int32:
			return int64(v)
		case int64:
			return v
		}
	}
	if t, ok := value.(time.Time); ok {
		return t
	}
	if b, ok := value.([16]byte); ok && col.PgType == "uuid" {
		return formatUUID(b)
	}
	return value
}

// formatUUID renders the 16-byte driver uuid in the canonical lowercase
// dashed text form — the value node-pg surfaces as a string.
func formatUUID(b [16]byte) string {
	const hexdig = "0123456789abcdef"
	var out [36]byte
	j := 0
	for i := 0; i < 16; i++ {
		if i == 4 || i == 6 || i == 8 || i == 10 {
			out[j] = '-'
			j++
		}
		out[j] = hexdig[b[i]>>4]
		out[j+1] = hexdig[b[i]&0x0f]
		j += 2
	}
	return string(out[:])
}

// normalizeScannedValue — rows.Values() returns driver-native shapes; the
// write path normalizes the measured family: uuid byte arrays to text form,
// everything else passes.
func normalizeScannedValue(v any) any {
	if b, ok := v.([16]byte); ok {
		return formatUUID(b)
	}
	return v
}

// ── delta calculation — the audit old/new diff ─────────────────────────────

// deltaScalarJSON renders one delta value in the exact normalization the
// reference bigintToNumber + JSON.stringify pair produces for the measured
// family: bigints widen-free as plain numbers, timestamps as ISO-millis
// strings, strings JSON-escaped, nil as null. jsonb re-canonicalizes key
// order on storage, so only content fidelity matters here.
func deltaScalarJSON(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case int64:
		return fmt.Sprintf("%d", t)
	case int32:
		return fmt.Sprintf("%d", t)
	case int:
		return fmt.Sprintf("%d", t)
	case string:
		return jsonStringEscape(t)
	case time.Time:
		return jsonStringEscape(formatISOMillis(t))
	case bool:
		if t {
			return "true"
		}
		return "false"
	case float64:
		return fmt.Sprintf("%v", t)
	}
	return jsonStringEscape(fmt.Sprintf("%v", v))
}

func jsonStringEscape(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			sb.WriteRune(r)
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// formatISOMillis — the JS Date.toISOString rendering: UTC, exactly three
// fractional digits (millisecond truncation — JS Date physics), Z suffix.
func formatISOMillis(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// calculateDelta — field-level old/new diff over the keys of the new record.
// Mirrors the reference exactly: a key ABSENT from the old record is the
// undefined case — JSON.stringify(undefined) never equals anything, so the
// entry always lands; the pair then carries NO "old" key at all (undefined
// values vanish at serialization — the jsonb evidence in the goldens). A
// key present-but-NULL compares as the explicit null and renders "old":null.
func calculateDelta(oldRec, newRec *WriteRow) *WriteRow {
	delta := NewWriteRow()
	for _, k := range newRec.keys {
		nv, _ := newRec.Get(k)
		ov, hasOld := oldRec.Get(k)
		if hasOld && deltaScalarJSON(ov) == deltaScalarJSON(nv) {
			continue
		}
		pair := NewWriteRow()
		if hasOld {
			pair.Set("old", ov)
		}
		pair.Set("new", nv)
		delta.Set(k, pair)
	}
	return delta
}

// calculateDeltaWithForcedFields — delta plus the forced keys even when
// unchanged (the audit stamps are evidence even when the clock collides).
func calculateDeltaWithForcedFields(oldRec, newRec *WriteRow, forced []string) *WriteRow {
	delta := calculateDelta(oldRec, newRec)
	for _, k := range forced {
		if _, inDelta := delta.Get(k); inDelta {
			continue
		}
		if nv, inNew := newRec.Get(k); inNew {
			ov, hasOld := oldRec.Get(k)
			if !hasOld {
				ov = nil // the forced entry carries "old":null even when absent — reference ?? null semantics
			}
			pair := NewWriteRow()
			pair.Set("old", ov)
			pair.Set("new", nv)
			delta.Set(k, pair)
		}
	}
	return delta
}

// deltaToJSON — serialize the delta tree as one JSON object text for the
// jsonb parameter. Key order is irrelevant (jsonb canonicalizes); values use
// the delta scalar normalization.
func deltaToJSON(delta *WriteRow) string {
	var sb strings.Builder
	sb.WriteByte('{')
	first := true
	for _, k := range delta.keys {
		v, _ := delta.Get(k)
		pair, ok := v.(*WriteRow)
		if !ok {
			continue
		}
		if !first {
			sb.WriteByte(',')
		}
		first = false
		sb.WriteString(jsonStringEscape(k))
		sb.WriteByte(':')
		sb.WriteByte('{')
		first := true
		if ov, hasOld := pair.Get("old"); hasOld {
			sb.WriteString(`"old":`)
			sb.WriteString(deltaScalarJSON(ov))
			first = false
		}
		if nv, hasNew := pair.Get("new"); hasNew {
			if !first {
				sb.WriteByte(',')
			}
			sb.WriteString(`"new":`)
			sb.WriteString(deltaScalarJSON(nv))
		}
		sb.WriteByte('}')
	}
	sb.WriteByte('}')
	return sb.String()
}

// applyWriteOnlyAuditDelta — the writeMode:"only" audit funnel (reference
// semantics verbatim): the change is evidence — the key stays in the delta as
// fact-of-change — but the VALUES never persist at-rest: entries the
// row-derived delta carries are emptied to bare facts, and payload-touched
// keys the RETURNING exclusion removed are re-added as bare facts. A bare
// fact is the empty object {} after JSON serialization drops both undefineds.
func applyWriteOnlyAuditDelta(meta *WriteEntityMeta, delta *WriteRow, touchedProps []string) {
	for _, c := range meta.Columns {
		if c.WriteMode != "only" {
			continue
		}
		for _, key := range []string{c.PropertyKey, c.SQLName} {
			if _, inDelta := delta.Get(key); inDelta {
				delta.Set(key, NewWriteRow()) // emptied to the bare fact
			}
		}
		touched := false
		for _, tp := range touchedProps {
			if tp == c.PropertyKey {
				touched = true
				break
			}
		}
		if touched {
			if _, inDelta := delta.Get(c.PropertyKey); !inDelta {
				delta.Set(c.PropertyKey, NewWriteRow())
			}
		}
	}
}

// ── audit writer ────────────────────────────────────────────────────────────

// writeAuditRow — the audit trail insert: one row in <schema>.<table>_audit
// carrying the entity identity, the action, the actor and the delta. The
// reference fires and forgets; the executor runs it synchronously and never
// fails the write over it — identical semantics on every measured path,
// deterministic under the fixture settle poll.
func (ex *WriteExecutor) writeAuditRow(ctx context.Context, meta *WriteEntityMeta, entityID any, entityUUID, action string, version int64, actor string, delta *WriteRow) {
	table := quoteIdent(meta.TableSchema) + "." + quoteIdent(meta.TableName+"_audit")
	changedByName := auditActorName(actor)
	sql := `INSERT INTO ` + table +
		` (entity_id, entity_uuid, action, changed_at, changed_by, changed_by_name, version, delta)` +
		` VALUES ($1, $2, $3, ` + dalNowSQL + `, $4, $5, $6, $7)`
	args := []any{entityID, entityUUID, action, actor, changedByName, version, deltaToJSON(delta)}
	_, _ = ex.Pool.Exec(ctx, sql, args...) // fire-and-forget — errors never fail the write
}

var actorUUIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// auditActorName — the frozen write-time attribution: a bare non-uuid actor
// names itself (fixture-actor → fixture-actor); uuid/machine actors resolve
// through the profile registry in the reference — outside the measured
// fixture scope, they degrade to the same null the reference degrades to
// when the lookup misses.
func auditActorName(actor string) any {
	if strings.HasPrefix(actor, "machine:") {
		return nil
	}
	if !actorUUIDRe.MatchString(actor) {
		return actor
	}
	return nil
}

// ── match resolution ────────────────────────────────────────────────────────

// resolveMatchConditions — the identity resolution of single-row writes:
// matchBy props must be @Unique/@Key columns, id/uuid present in the payload
// always AND in, every condition prop is stripped from the remaining SET
// payload. ERR09 shapes mirror the reference for the measured selector shape.
func resolveMatchConditions(meta *WriteEntityMeta, payload *WritePayload, matchBy string) ([]matchCondition, *WritePayload, *WriteError) {
	entityName := meta.EntityClassName
	required := []string{}
	seen := map[string]bool{}
	addRequired := func(prop string) {
		if !seen[prop] {
			seen[prop] = true
			required = append(required, prop)
		}
	}
	if matchBy != "" {
		col := meta.colByProp(matchBy)
		if col == nil {
			return nil, nil, newWriteError("MatchSelectorError", "ERR09",
				fmt.Sprintf("matchBy: '%s' is not a column of %s", matchBy, entityName))
		}
		pk := meta.pkColumn()
		isPk := pk != nil && pk.PropertyKey == matchBy
		if !isPk && !col.IsUnique {
			return nil, nil, newWriteError("MatchSelectorError", "ERR09",
				fmt.Sprintf("matchBy: '%s' on %s is not a @Unique/@Key column — writes must uniquely identify the target row(s)", matchBy, entityName))
		}
		addRequired(matchBy)
	}
	// auto-identity: id/uuid in the payload always AND into the match
	if pk := meta.pkColumn(); pk != nil && payload.Has(pk.PropertyKey) {
		addRequired(pk.PropertyKey)
	}
	if ucol := meta.colBySQL("uuid"); ucol != nil && payload.Has(ucol.PropertyKey) {
		addRequired(ucol.PropertyKey)
	}
	conds := []matchCondition{}
	remaining := NewWritePayload()
	for _, k := range payload.Keys() {
		if !seen[k] {
			v, _ := payload.Get(k)
			remaining.Set(k, v)
		}
	}
	for _, prop := range required {
		v, ok := payload.Get(prop)
		if !ok || v == nil {
			return nil, nil, newWriteError("MatchSelectorError", "ERR09",
				fmt.Sprintf("matchBy on %s: '%s' is required in the payload (composite @Unique group must be complete)", entityName, prop))
		}
		col := meta.colByProp(prop)
		if col == nil {
			return nil, nil, newWriteError("MatchSelectorError", "ERR09",
				fmt.Sprintf("matchBy: '%s' is not a column of %s", prop, entityName))
		}
		if col.SQLName == "uuid" {
			if s, isStr := v.(string); !isStr || !isUuidV7String(s) {
				return nil, nil, validationError(fmt.Sprintf("%s: '%s' must be a uuid v7 value, got %v", entityName, prop, v))
			}
		}
		conds = append(conds, matchCondition{propertyKey: prop, sqlName: col.SQLName, value: v, col: col})
	}
	return conds, remaining, nil
}

// extractVersion — optimistic concurrency control extraction: the version
// leaves the SET clause and becomes the WHERE guard. Missing on an auditable
// entity is ERR02 before any SQL.
func extractVersion(meta *WriteEntityMeta, payload *WritePayload) (int64, *WritePayload, *WriteError) {
	versionCol := meta.auditCol("VERSION")
	if versionCol == nil {
		return 0, payload, nil
	}
	v, ok := payload.Get(versionCol.PropertyKey)
	if !ok || v == nil {
		return 0, nil, newWriteError("MissingVersionError", "ERR02",
			fmt.Sprintf("Auditable entity write requires a 'version' field; entity %s is auditable but no version was provided.", meta.EntityClassName))
	}
	remaining := NewWritePayload()
	for _, k := range payload.Keys() {
		if k != versionCol.PropertyKey {
			kv, _ := payload.Get(k)
			remaining.Set(k, kv)
		}
	}
	switch n := v.(type) {
	case int64:
		return n, remaining, nil
	case int32:
		return int64(n), remaining, nil
	case int:
		return int64(n), remaining, nil
	case float64:
		return int64(n), remaining, nil
	}
	return 0, nil, validationError(fmt.Sprintf("%s: version must be an integer", meta.EntityClassName))
}

// ── returning projection ────────────────────────────────────────────────────

// returningClause — the default write echo: every persisted column except
// the surrogate bigint identity PK (not JSON-safe), aliased to its property
// key, in declaration order. Internal bookkeeping (id/uuid/version) always
// rides for the audit path and is stripped from the visible result.
type returningSpec struct {
	clause      string
	visibleKeys []string
	allKeys     []string // emission order — property keys
	keyToSQL    map[string]string
}

func buildReturningClause(meta *WriteEntityMeta) returningSpec {
	pk := meta.pkColumn()
	projections := []string{}
	visible := []string{}
	all := []string{}
	keyToSQL := map[string]string{}
	hasSurrogateID := meta.colBySQL("id") != nil
	for _, c := range meta.Columns {
		// writeMode:"only" — the write echo is a wire-shaped response, never
		// a read channel: the column is written but never returned.
		if c.WriteMode == "only" {
			continue
		}
		projections = append(projections, fmt.Sprintf(`%s AS %s`, quoteIdent(c.SQLName), quoteIdent(c.PropertyKey)))
		keyToSQL[c.PropertyKey] = c.SQLName
		all = append(all, c.PropertyKey)
		isPk := pk != nil && hasSurrogateID && c.SQLName == pk.SQLName
		if !isPk {
			visible = append(visible, c.PropertyKey)
		}
	}
	return returningSpec{
		clause:      "RETURNING " + strings.Join(projections, ", "),
		visibleKeys: visible,
		allKeys:     all,
		keyToSQL:    keyToSQL,
	}
}

// scanReturningRow — scan one RETURNING row into the ordered hydrated record:
// keys are property keys in emission order, values hydrated entity-side.
func scanReturningRow(meta *WriteEntityMeta, rows pgx.Rows, spec returningSpec) (*WriteRow, error) {
	vals, err := rows.Values()
	if err != nil {
		return nil, err
	}
	if vals == nil {
		return nil, nil
	}
	rec := NewWriteRow()
	fds := rows.FieldDescriptions()
	for i, fd := range fds {
		key := string(fd.Name)
		v := normalizeScannedValue(vals[i])
		sqlName := spec.keyToSQL[key]
		if sqlName == "" {
			sqlName = key
		}
		col := meta.colBySQL(sqlName)
		if col != nil {
			v = hydratePgValue(v, col)
		}
		rec.Set(key, v)
	}
	return rec, nil
}

// remapToSQLNames — rebuild a sqlName-keyed record from the property-keyed
// RETURNING row (the audit delta keyspace).
func remapToSQLNames(rec *WriteRow, spec returningSpec) *WriteRow {
	out := NewWriteRow()
	for _, k := range rec.keys {
		v, _ := rec.Get(k)
		sqlName := spec.keyToSQL[k]
		if sqlName == "" {
			sqlName = k
		}
		out.Set(sqlName, v)
	}
	return out
}

// visibleResult — strip internal bookkeeping: the result carries exactly the
// visible keys in emission order.
func visibleResult(rec *WriteRow, spec returningSpec) *WriteRow {
	out := NewWriteRow()
	for _, k := range spec.visibleKeys {
		v, ok := rec.Get(k)
		if !ok {
			v = nil
		}
		out.Set(k, v)
	}
	return out
}

// ── conflict probe machinery (add raise mode) ───────────────────────────────

// constantDefaultSQL — literal defaults safe to embed in a predicate (shares
// constantDefaultRe with the merge plane — identical pattern, one truth): quoted
// strings, numbers, booleans, NULL. Volatile/DB-generated defaults make the
// attempted value unknowable — the group is skipped.
func constantDefaultSQL(def string) (string, bool) {
	s := strings.TrimSpace(def)
	if s == "" {
		return "", false
	}
	if constantDefaultRe.MatchString(s) {
		return s, true
	}
	return "", false
}

// conflictPredicates — one probe per solo-unique group whose attempted values
// are all knowable (payload param or constant default). The fixture entity
// exercises solo groups; composite/relation machinery lands with the waves
// that measure it.
type conflictPredicate struct {
	name    string
	sql     string
	keyRefs []conflictKeyRef
}

type conflictKeyRef struct {
	sqlName string
	ref     string
}

func uniqueConflictPredicates(meta *WriteEntityMeta, attemptedParam map[string]string) []conflictPredicate {
	preds := []conflictPredicate{}
	for _, c := range meta.Columns {
		if !c.IsUnique {
			continue
		}
		var ref string
		if p, ok := attemptedParam[c.PropertyKey]; ok {
			ref = p
		} else if c.DefaultSQL != "" {
			if lit, ok := constantDefaultSQL(c.DefaultSQL); ok {
				ref = lit
			} else {
				continue // volatile default — unknowable, group skipped
			}
		} else {
			ref = "NULL"
		}
		if ref == "NULL" {
			continue // NULLS DISTINCT — a NULL attempted value can never conflict
		}
		sql := fmt.Sprintf(`t.%s IS NOT DISTINCT FROM %s AND %s IS NOT NULL`, quoteIdent(c.SQLName), ref, ref)
		preds = append(preds, conflictPredicate{
			name:    c.SQLName,
			sql:     sql,
			keyRefs: []conflictKeyRef{{sqlName: c.SQLName, ref: ref}},
		})
	}
	return preds
}

// buildGuardCte — the multi-row identity protection: matched rows counted,
// guard raises ERR10 before any write when identity resolves to many rows.
func buildGuardCte(table string, conds []matchCondition, condParamStart int, matchWhere, op string) string {
	matchObjParts := make([]string, len(conds))
	for i, c := range conds {
		matchObjParts[i] = fmt.Sprintf("%s, $%d", escapeSQLLiteral(c.sqlName), condParamStart+i)
	}
	return fmt.Sprintf(`matched AS (
  SELECT * FROM %s WHERE %s
),
guard AS (
  SELECT public.pg_raise(
    'ERR10',
    %s,
    jsonb_build_object(
      'table', %s,
      'match', jsonb_build_object(%s)
    )::text
  ) AS _raised
  WHERE (SELECT count(*) FROM matched) > 1
)`, table, matchWhere, escapeSQLLiteral(op+": identity match resolved to multiple rows"), escapeSQLLiteral(table), strings.Join(matchObjParts, ", "))
}

// ── ADD ─────────────────────────────────────────────────────────────────────

// Add — insert one row with audit stamping, unique-conflict reporting and
// the audit trail write. Returns the visible result row or the wire error.
func (ex *WriteExecutor) Add(ctx context.Context, meta *WriteEntityMeta, payload *WritePayload, actor string) (*WriteRow, *WriteError) {
	pk := meta.pkColumn()
	if meta.IsAuditable() && actor == "" {
		return nil, validationError(fmt.Sprintf("Write on auditable entity %s requires options.actor — audit columns cannot be stamped without it", meta.EntityClassName))
	}

	// keys: non-undefined payload fields, identity PK dropped
	keys := []string{}
	for _, k := range payload.Keys() {
		v, _ := payload.Get(k)
		if v == nil && !payload.Has(k) {
			continue
		}
		if pk != nil && pk.UsePostgresIdentity && k == pk.PropertyKey {
			continue
		}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil, validationError("add: no columns to insert (all undefined?)")
	}
	for _, k := range keys {
		if meta.colByProp(k) == nil {
			return nil, newWriteError("UnknownColumnError", "", fmt.Sprintf("add: unknown column/property %s", k))
		}
	}

	// app-injected uids must be v7
	if ucol := meta.colBySQL("uuid"); ucol != nil {
		if v, ok := payload.Get(ucol.PropertyKey); ok && v != nil {
			if s, isStr := v.(string); !isStr || !isUuidV7String(s) {
				return nil, validationError(fmt.Sprintf("%s: '%s' must be a uuid v7 value, got %v", meta.EntityClassName, ucol.PropertyKey, v))
			}
		}
	}

	values := []any{}
	colsSQL := []string{}
	params := []string{}
	attemptedParam := map[string]string{}

	for _, k := range keys {
		col := meta.colByProp(k)
		colsSQL = append(colsSQL, quoteIdent(col.SQLName))
		rawVal, _ := payload.Get(k)
		if _, isNow := rawVal.(dalNowMarker); isNow {
			if !acceptsDalNowType(col.PgType) {
				return nil, validationError(fmt.Sprintf("%s.%s: DAL_NOW requires a timestamp column", meta.EntityClassName, k))
			}
			params = append(params, dalNowSQL)
			attemptedParam[k] = dalNowSQL
			continue
		}
		values = append(values, pgParam(rawVal, col))
		params = append(params, fmt.Sprintf("$%d", len(values)))
		attemptedParam[k] = fmt.Sprintf("$%d", len(values))
	}

	// audit stamping — inline clock for the timestamps, bound actor for the authors
	if meta.IsAuditable() && actor != "" {
		stamp := func(kind string, inline bool) {
			col := meta.auditCol(kind)
			if col == nil {
				return
			}
			present := false
			for _, k := range keys {
				if k == col.PropertyKey {
					present = true
					break
				}
			}
			if present {
				return
			}
			colsSQL = append(colsSQL, quoteIdent(col.SQLName))
			if inline {
				params = append(params, dalNowSQL)
				attemptedParam[col.PropertyKey] = dalNowSQL
			} else {
				values = append(values, actor)
				params = append(params, fmt.Sprintf("$%d", len(values)))
				attemptedParam[col.PropertyKey] = fmt.Sprintf("$%d", len(values))
			}
		}
		stamp("CREATED_AT", true)
		stamp("CREATED_BY", false)
		stamp("UPDATED_AT", true)
		stamp("UPDATED_BY", false)
	}

	ret := buildReturningClause(meta)
	insertSQL := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", meta.qualifiedTable(), strings.Join(colsSQL, ", "), strings.Join(params, ", "))

	predicates := uniqueConflictPredicates(meta, attemptedParam)
	var sql string
	reporting := false
	if len(predicates) == 0 {
		sql = insertSQL + " " + ret.clause
	} else {
		reporting = true
		uuidSel := "NULL"
		if meta.colBySQL("uuid") != nil {
			uuidSel = `t."uuid"`
		}
		deletedSel := "NULL"
		if dc := meta.deletableCol("DELETED_AT"); dc != nil {
			deletedSel = `t.` + quoteIdent(dc.SQLName)
		}
		whereOrs := make([]string, len(predicates))
		for i, p := range predicates {
			whereOrs[i] = "(" + p.sql + ")"
		}
		constraintCases := make([]string, len(predicates))
		keysCases := make([]string, len(predicates))
		for i, p := range predicates {
			constraintCases[i] = fmt.Sprintf("WHEN (%s) THEN %s", p.sql, escapeSQLLiteral(p.name))
			krParts := make([]string, len(p.keyRefs))
			for j, kr := range p.keyRefs {
				krParts[j] = fmt.Sprintf("%s, %s", escapeSQLLiteral(kr.sqlName), kr.ref)
			}
			keysCases[i] = fmt.Sprintf("WHEN (%s) THEN jsonb_build_object(%s)", p.sql, strings.Join(krParts, ", "))
		}
		errCodeExpr := `CASE WHEN c.c_deleted_at IS NULL THEN 'ERR04' ELSE 'ERR05' END`
		sql = fmt.Sprintf(`WITH ins AS (
  %s
  ON CONFLICT DO NOTHING
  %s
),
conflict AS (
  SELECT %s AS c_uuid, %s AS c_deleted_at,
         CASE %s END AS c_constraint,
         CASE %s END AS c_keys
  FROM %s t
  WHERE %s
  LIMIT 1
),
raised AS (
  SELECT public.pg_raise(
    %s,
    %s,
    jsonb_build_object(
      'entity', %s,
      'table', %s,
      'uuid', c.c_uuid::text,
      'constraint', c.c_constraint,
      'keys', c.c_keys
    )::text
  ) AS _raised
  FROM conflict c
)
SELECT ins.* FROM ins WHERE NOT EXISTS (SELECT 1 FROM raised)`,
			insertSQL, ret.clause,
			uuidSel, deletedSel,
			strings.Join(constraintCases, " "), strings.Join(keysCases, " "),
			meta.qualifiedTable(), strings.Join(whereOrs, "\n        OR "),
			errCodeExpr,
			escapeSQLLiteral(fmt.Sprintf("add: unique constraint violation on %s", meta.EntityClassName)),
			escapeSQLLiteral(meta.EntityClassName),
			escapeSQLLiteral(meta.TableSchema+"."+meta.TableName))
	}

	rows, err := ex.Pool.Query(ctx, sql, values...)
	if err != nil {
		if pgErr := asPgError(err); pgErr != nil {
			return nil, pgWriteError(pgErr)
		}
		return nil, newWriteError("error", "", err.Error())
	}
	var inserted *WriteRow
	if rows.Next() {
		inserted, err = scanReturningRow(meta, rows, ret)
		rows.Close()
		if err != nil {
			return nil, newWriteError("error", "", err.Error())
		}
	} else {
		rows.Close()
	}
	if rows.Err() != nil {
		if pgErr := asPgError(rows.Err()); pgErr != nil {
			return nil, pgWriteError(pgErr)
		}
		return nil, newWriteError("error", "", rows.Err().Error())
	}

	if inserted == nil && reporting {
		return nil, newWriteError("DuplicateRecordError", "ERR04",
			fmt.Sprintf("add: unique constraint violation on %s — conflicting row not identifiable", meta.EntityClassName))
	}
	if inserted == nil {
		return nil, nil // onConflict ignore no-op — undefined in the reference
	}

	insertedRecord := remapToSQLNames(inserted, ret)

	// audit trail — INSERT action, version 1, delta from empty
	if meta.IsAuditable() && actor != "" {
		delta := calculateDelta(NewWriteRow(), insertedRecord)
		applyWriteOnlyAuditDelta(meta, delta, payload.Keys())
		entityID, _ := insertedRecord.Get("id")
		entityUUID, _ := insertedRecord.Get("uuid")
		uuidStr, _ := entityUUID.(string)
		ex.writeAuditRow(ctx, meta, entityID, uuidStr, "INSERT", 1, actor, delta)
	}

	return visibleResult(inserted, ret), nil
}

func acceptsDalNowType(pgType string) bool {
	t := strings.ToLower(pgType)
	return strings.HasPrefix(t, "timestamp") || t == "date" || t == "timestamptz"
}

// ── shared update-like write machinery (update/delete/restore) ─────────────

// fetchOldRecord — pre-write row state for the audit delta: SELECT * over the
// identity match, hydrated entity-side, sqlName-keyed.
func (ex *WriteExecutor) fetchOldRecord(ctx context.Context, meta *WriteEntityMeta, conds []matchCondition) (*WriteRow, error) {
	where := identityWhereSQL(conds, 1, "")
	sql := fmt.Sprintf("SELECT * FROM %s WHERE %s", meta.qualifiedTable(), where)
	args := make([]any, len(conds))
	for i, c := range conds {
		args[i] = pgParam(c.value, c.col)
	}
	rows, err := ex.Pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, nil
	}
	vals, err := rows.Values()
	if err != nil {
		return nil, err
	}
	rec := NewWriteRow()
	fds := rows.FieldDescriptions()
	for i, fd := range fds {
		sqlName := string(fd.Name)
		v := normalizeScannedValue(vals[i])
		if col := meta.colBySQL(sqlName); col != nil {
			v = hydratePgValue(v, col)
		}
		rec.Set(sqlName, v)
	}
	return rec, nil
}

// disambiguateZeroRows — a zero-row versioned write is either a stale version
// (row exists — PG raises ERR01) or a vanished row (ERR03 app-side), with the
// partial-identity incoherence probe first (ERR10).
func (ex *WriteExecutor) disambiguateZeroRows(ctx context.Context, meta *WriteEntityMeta, conds []matchCondition, expectedVersion int64) *WriteError {
	condSQL := make([]string, len(conds))
	args := make([]any, len(conds))
	for i, c := range conds {
		condSQL[i] = fmt.Sprintf("%s = $%d", quoteIdent(c.sqlName), i+1)
		args[i] = pgParam(c.value, c.col)
	}
	checkSQL := fmt.Sprintf("SELECT 1 FROM %s WHERE %s LIMIT 1", meta.qualifiedTable(), strings.Join(condSQL, " AND "))
	var one int
	scanErr := ex.Pool.QueryRow(ctx, checkSQL, args...).Scan(&one)
	if scanErr != nil && scanErr != pgx.ErrNoRows {
		if pgErr := asPgError(scanErr); pgErr != nil {
			return pgWriteError(pgErr)
		}
		return newWriteError("error", "", scanErr.Error())
	}
	if scanErr == pgx.ErrNoRows {
		// identity incoherence probe — a row under ANY SINGLE identity field
		for _, c := range conds {
			partialSQL := fmt.Sprintf("SELECT 1 FROM %s WHERE %s = $1 LIMIT 1", meta.qualifiedTable(), quoteIdent(c.sqlName))
			var p int
			pErr := ex.Pool.QueryRow(ctx, partialSQL, pgParam(c.value, c.col)).Scan(&p)
			if pErr == nil {
				return newWriteError("IdentityConflictError", "ERR10",
					fmt.Sprintf("Entity %s: identity mismatch — a row exists for %s but the supplied identity fields do not converge on it.", meta.EntityClassName, c.sqlName))
			}
		}
		return newWriteError("RecordVanishedError", "ERR03",
			fmt.Sprintf("Entity %s: record vanished — the row was deleted by another writer between read and write.", meta.EntityClassName))
	}
	// row exists but version doesn't match — PG itself raises ERR01
	raiseSQL := fmt.Sprintf(`DO $$ BEGIN RAISE EXCEPTION 'Optimistic Concurrency Violation' USING ERRCODE = 'ERR01', DETAIL = 'The record exists but the provided version (%d) does not match the current version of %s.'; END $$;`,
		expectedVersion, meta.EntityClassName)
	_, raiseErr := ex.Pool.Exec(ctx, raiseSQL)
	if raiseErr != nil {
		if pgErr := asPgError(raiseErr); pgErr != nil {
			return pgWriteError(pgErr)
		}
		return newWriteError("error", "", raiseErr.Error())
	}
	return newWriteError("error", "", fmt.Sprintf("Entity %s: disambiguation failed to raise ERR01", meta.EntityClassName))
}

// updateLikeWrite — the shared spine of update/delete/restore: match
// resolution, version extraction and guard, SET clause assembly, guard CTE,
// zero-row disambiguation, audit delta with forced fields.
type updateLikeSpec struct {
	op           string   // "update" | "delete" | "restore"
	setClauses   []string // pre-assembled non-user SET terms (audit/soft-delete stamps)
	setValues    []any    // values of the pre-assembled terms, in order
	forcedFields []string // audit delta forced columns (sqlNames)
	auditAction  string   // INSERT/UPDATE/SOFT_DELETE/RESTORE
}

func (ex *WriteExecutor) updateLike(ctx context.Context, meta *WriteEntityMeta, payload *WritePayload, actor, matchBy string, spec updateLikeSpec) (*WriteRow, *WriteError) {
	if meta.IsAuditable() && actor == "" {
		return nil, validationError(fmt.Sprintf("Write on auditable entity %s requires options.actor — audit columns cannot be stamped without it", meta.EntityClassName))
	}
	conds, remainingPayload, werr := resolveMatchConditions(meta, payload, matchBy)
	if werr != nil {
		return nil, werr
	}
	expectedVersion, afterVersion, werr := extractVersion(meta, payload)
	if werr != nil {
		return nil, werr
	}
	versionCol := meta.auditCol("VERSION")
	_ = afterVersion

	// user SET fields — the remaining payload minus match keys minus version
	userKeys := []string{}
	for _, k := range remainingPayload.Keys() {
		if versionCol != nil && k == versionCol.PropertyKey {
			continue
		}
		userKeys = append(userKeys, k)
	}

	values := []any{}
	setClauses := []string{}

	if spec.op == "update" {
		if len(userKeys) == 0 {
			return nil, validationError("update: no fields to update")
		}
		for _, k := range userKeys {
			col := meta.colByProp(k)
			if col == nil {
				return nil, newWriteError("UnknownColumnError", "", fmt.Sprintf("update: unknown column/property %s", k))
			}
			rawVal, _ := remainingPayload.Get(k)
			if _, isNow := rawVal.(dalNowMarker); isNow {
				if !acceptsDalNowType(col.PgType) {
					return nil, validationError(fmt.Sprintf("%s.%s: DAL_NOW requires a timestamp column", meta.EntityClassName, k))
				}
				setClauses = append(setClauses, fmt.Sprintf("%s = %s", quoteIdent(col.SQLName), dalNowSQL))
				continue
			}
			values = append(values, pgParam(rawVal, col))
			setClauses = append(setClauses, fmt.Sprintf("%s = $%d", quoteIdent(col.SQLName), len(values)))
		}
	}
	// pre-assembled stamps (delete/restore tombstones, audit stamps) —
	// placeholders bind in clause order, one value per $? occurrence
	stampValueIdx := 0
	for _, clause := range spec.setClauses {
		if strings.Contains(clause, "$?") {
			values = append(values, spec.setValues[stampValueIdx])
			stampValueIdx++
			setClauses = append(setClauses, strings.Replace(clause, "$?", fmt.Sprintf("$%d", len(values)), 1))
		} else {
			setClauses = append(setClauses, clause)
		}
	}
	// version increment rides every auditable write
	if versionCol != nil && meta.IsAuditable() {
		setClauses = append(setClauses, fmt.Sprintf("%s = %s + 1", quoteIdent(versionCol.SQLName), quoteIdent(versionCol.SQLName)))
	}

	condParamStart := len(values) + 1
	for _, c := range conds {
		values = append(values, pgParam(c.value, c.col))
	}
	matchWhere := identityWhereSQL(conds, condParamStart, "")

	// write-once freeze — a touch is the payload key present with a defined
	// value (explicit null IS defined — the null-out is a write attempt). The
	// row load is unconditional when a write-once column is touched: the
	// freeze must never piggyback the audit-conditional fetch.
	writeOnceTouched := []*WriteColumnMeta{}
	if spec.op == "update" {
		for _, k := range userKeys {
			col := meta.colByProp(k)
			if col != nil && col.WriteMode == "once" {
				writeOnceTouched = append(writeOnceTouched, col)
			}
		}
	}

	// pre-write row state for the audit delta — or the freeze enforcement
	var oldRecord *WriteRow
	if (meta.IsAuditable() && actor != "") || len(writeOnceTouched) > 0 {
		rec, err := ex.fetchOldRecord(ctx, meta, conds)
		if err == nil {
			oldRecord = rec
		}
	}

	// absolute lifecycle: once a write-once column holds a value ANY write
	// touching it is rejected — same-value rewrite and clearing included.
	if len(writeOnceTouched) > 0 && oldRecord != nil {
		frozen := []*WriteColumnMeta{}
		for _, c := range writeOnceTouched {
			cur, has := oldRecord.Get(c.SQLName)
			if has && cur != nil && cur != "" {
				frozen = append(frozen, c)
			}
		}
		if len(frozen) > 0 {
			names := make([]string, len(frozen))
			for i, c := range frozen {
				names[i] = meta.EntityClassName + "." + c.PropertyKey
			}
			colWord, holdWord := "column", "holds"
			if len(frozen) > 1 {
				colWord, holdWord = "columns", "hold"
			}
			return nil, validationError(fmt.Sprintf("update: write-once %s %s already %s a value — the write-once lifecycle is absolute (no correction path)",
				colWord, strings.Join(names, ", "), holdWord))
		}
	}

	whereClause := "WHERE " + matchWhere
	if versionCol != nil && meta.IsAuditable() {
		values = append(values, expectedVersion)
		whereClause += fmt.Sprintf(" AND %s = $%d", quoteIdent(versionCol.SQLName), len(values))
	}

	ret := buildReturningClause(meta)
	sql := fmt.Sprintf(`WITH %s,
w AS (
  UPDATE %s SET %s %s
    AND NOT EXISTS (SELECT 1 FROM guard)
  %s
)
SELECT * FROM w`,
		buildGuardCte(meta.qualifiedTable(), conds, condParamStart, matchWhere, spec.op),
		meta.qualifiedTable(), strings.Join(setClauses, ", "), whereClause,
		ret.clause)

	rows, err := ex.Pool.Query(ctx, sql, values...)
	if err != nil {
		if pgErr := asPgError(err); pgErr != nil {
			return nil, pgWriteError(pgErr)
		}
		return nil, newWriteError("error", "", err.Error())
	}
	var written *WriteRow
	rowCount := 0
	if rows.Next() {
		rowCount++
		written, err = scanReturningRow(meta, rows, ret)
		if err != nil {
			rows.Close()
			return nil, newWriteError("error", "", err.Error())
		}
		for rows.Next() {
			rowCount++
		}
	}
	rows.Close()
	if rows.Err() != nil {
		if pgErr := asPgError(rows.Err()); pgErr != nil {
			return nil, pgWriteError(pgErr)
		}
		return nil, newWriteError("error", "", rows.Err().Error())
	}

	if rowCount == 0 {
		if versionCol != nil && meta.IsAuditable() {
			return nil, ex.disambiguateZeroRows(ctx, meta, conds, expectedVersion)
		}
		return nil, newWriteError("NotFoundError", "",
			fmt.Sprintf("No %s found with %s", meta.qualifiedTable(), renderMatchDescription(conds)))
	}

	writtenRecord := remapToSQLNames(written, ret)

	// audit trail — merged old/new delta with forced stamp fields
	if meta.IsAuditable() && actor != "" && oldRecord != nil {
		merged := NewWriteRow()
		for _, k := range oldRecord.keys {
			v, _ := oldRecord.Get(k)
			merged.Set(k, v)
		}
		for _, k := range writtenRecord.keys {
			v, _ := writtenRecord.Get(k)
			merged.Set(k, v)
		}
		delta := calculateDeltaWithForcedFields(oldRecord, merged, spec.forcedFields)
		if spec.op == "update" {
			applyWriteOnlyAuditDelta(meta, delta, userKeys)
		} else {
			applyWriteOnlyAuditDelta(meta, delta, []string{})
		}
		entityID, _ := writtenRecord.Get("id")
		if entityID == nil {
			entityID, _ = oldRecord.Get("id")
		}
		entityUUID, _ := writtenRecord.Get("uuid")
		uuidStr, _ := entityUUID.(string)
		var newVersion int64 = 1
		if versionCol != nil {
			if vv, ok := writtenRecord.Get(versionCol.SQLName); ok {
				switch n := vv.(type) {
				case int64:
					newVersion = n
				case int32:
					newVersion = int64(n)
				}
			}
		}
		ex.writeAuditRow(ctx, meta, entityID, uuidStr, spec.auditAction, newVersion, actor, delta)
	}

	return visibleResult(written, ret), nil
}

func renderMatchDescription(conds []matchCondition) string {
	parts := make([]string, len(conds))
	for i, c := range conds {
		parts[i] = fmt.Sprintf("%s = %v", c.sqlName, c.value)
	}
	return strings.Join(parts, " AND ")
}

// ── UPDATE ──────────────────────────────────────────────────────────────────

// Update — single-row update with optimistic concurrency, audit stamping and
// the audit trail write.
func (ex *WriteExecutor) Update(ctx context.Context, meta *WriteEntityMeta, payload *WritePayload, actor, matchBy string) (*WriteRow, *WriteError) {
	updatedAtCol := meta.auditCol("UPDATED_AT")
	updatedByCol := meta.auditCol("UPDATED_BY")
	setClauses := []string{}
	setValues := []any{}
	forced := []string{}
	if updatedAtCol != nil {
		setClauses = append(setClauses, fmt.Sprintf("%s = %s", quoteIdent(updatedAtCol.SQLName), dalNowSQL))
		forced = append(forced, updatedAtCol.SQLName)
	}
	if updatedByCol != nil {
		setClauses = append(setClauses, fmt.Sprintf("%s = $?", quoteIdent(updatedByCol.SQLName)))
		setValues = append(setValues, actor)
		forced = append(forced, updatedByCol.SQLName)
	}
	return ex.updateLike(ctx, meta, payload, actor, matchBy, updateLikeSpec{
		op:           "update",
		setClauses:   setClauses,
		setValues:    setValues,
		forcedFields: forced,
		auditAction:  "UPDATE",
	})
}

// ── DELETE / RESTORE ────────────────────────────────────────────────────────

// Delete — soft delete: tombstone stamps, version increment, audit trail.
func (ex *WriteExecutor) Delete(ctx context.Context, meta *WriteEntityMeta, payload *WritePayload, actor, matchBy string) (*WriteRow, *WriteError) {
	isDeletable := false
	for _, c := range meta.Columns {
		if c.DeletableType != "" {
			isDeletable = true
			break
		}
	}
	if !isDeletable {
		return nil, newWriteError("error", "", fmt.Sprintf("Entity %s has no @DeletableField — cannot soft delete", meta.EntityClassName))
	}
	deletedAtCol := meta.deletableCol("DELETED_AT")
	deletedByCol := meta.deletableCol("DELETED_BY")
	updatedAtCol := meta.auditCol("UPDATED_AT")
	updatedByCol := meta.auditCol("UPDATED_BY")
	setClauses := []string{}
	setValues := []any{}
	forced := []string{}
	if deletedAtCol != nil {
		setClauses = append(setClauses, fmt.Sprintf("%s = %s", quoteIdent(deletedAtCol.SQLName), dalNowSQL))
		forced = append(forced, deletedAtCol.SQLName)
	}
	if deletedByCol != nil && meta.IsAuditable() && actor != "" {
		setClauses = append(setClauses, fmt.Sprintf("%s = $?", quoteIdent(deletedByCol.SQLName)))
		setValues = append(setValues, actor)
		forced = append(forced, deletedByCol.SQLName)
	}
	if updatedAtCol != nil && meta.IsAuditable() && actor != "" {
		setClauses = append(setClauses, fmt.Sprintf("%s = %s", quoteIdent(updatedAtCol.SQLName), dalNowSQL))
		forced = append(forced, updatedAtCol.SQLName)
	}
	if updatedByCol != nil && meta.IsAuditable() && actor != "" {
		setClauses = append(setClauses, fmt.Sprintf("%s = $?", quoteIdent(updatedByCol.SQLName)))
		setValues = append(setValues, actor)
		forced = append(forced, updatedByCol.SQLName)
	}
	return ex.updateLike(ctx, meta, payload, actor, matchBy, updateLikeSpec{
		op:           "delete",
		setClauses:   setClauses,
		setValues:    setValues,
		forcedFields: forced,
		auditAction:  "SOFT_DELETE",
	})
}

// Restore — tombstone removal: NULL the delete stamps, version increment,
// audit trail.
func (ex *WriteExecutor) Restore(ctx context.Context, meta *WriteEntityMeta, payload *WritePayload, actor, matchBy string) (*WriteRow, *WriteError) {
	isDeletable := false
	for _, c := range meta.Columns {
		if c.DeletableType != "" {
			isDeletable = true
			break
		}
	}
	if !isDeletable {
		return nil, newWriteError("error", "", fmt.Sprintf("Entity %s has no @DeletableField — cannot restore", meta.EntityClassName))
	}
	deletedAtCol := meta.deletableCol("DELETED_AT")
	deletedByCol := meta.deletableCol("DELETED_BY")
	updatedAtCol := meta.auditCol("UPDATED_AT")
	updatedByCol := meta.auditCol("UPDATED_BY")
	setClauses := []string{}
	setValues := []any{}
	forced := []string{}
	if deletedAtCol != nil {
		setClauses = append(setClauses, fmt.Sprintf("%s = NULL", quoteIdent(deletedAtCol.SQLName)))
		forced = append(forced, deletedAtCol.SQLName)
	}
	if deletedByCol != nil {
		setClauses = append(setClauses, fmt.Sprintf("%s = NULL", quoteIdent(deletedByCol.SQLName)))
		forced = append(forced, deletedByCol.SQLName)
	}
	if updatedAtCol != nil && meta.IsAuditable() && actor != "" {
		setClauses = append(setClauses, fmt.Sprintf("%s = %s", quoteIdent(updatedAtCol.SQLName), dalNowSQL))
		forced = append(forced, updatedAtCol.SQLName)
	}
	if updatedByCol != nil && meta.IsAuditable() && actor != "" {
		setClauses = append(setClauses, fmt.Sprintf("%s = $?", quoteIdent(updatedByCol.SQLName)))
		setValues = append(setValues, actor)
		forced = append(forced, updatedByCol.SQLName)
	}
	return ex.updateLike(ctx, meta, payload, actor, matchBy, updateLikeSpec{
		op:           "restore",
		setClauses:   setClauses,
		setValues:    setValues,
		forcedFields: forced,
		auditAction:  "RESTORE",
	})
}
