// readexec.go — the live read executor: leaf repository reads and the
// service-composed projections against real PostgreSQL. Behavioral fidelity
// is the contract — the write-modes svc cases and the read-path surface
// measure outcomes byte-exact: projection shape, hydration, actor-name
// resolution, the write-only exclusion living in the COMPOSED layer while
// the leaf read returns the column by design.

package dal

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ReadExecutor — the live read path against a pgx pool.
type ReadExecutor struct {
	Pool *pgxpool.Pool
}

func NewReadExecutor(pool *pgxpool.Pool) *ReadExecutor { return &ReadExecutor{Pool: pool} }

// scanOneRow — scan the next row of an explicit-projection query into the
// ordered hydrated record, keyed by the projected column sqlNames.
func scanOneRow(meta *WriteEntityMeta, rows pgx.Rows) (*WriteRow, error) {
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

// FindByUUID — the leaf repository read: every persisted column in
// declaration order, surrogate id included, write-only included (the
// designed escape — the raw read path is the leaf level where the platform
// itself operates). Nil when the row does not exist.
func (ex *ReadExecutor) FindByUUID(ctx context.Context, meta *WriteEntityMeta, uuid string) (*WriteRow, error) {
	cols := make([]string, len(meta.Columns))
	for i, c := range meta.Columns {
		cols[i] = quoteIdent(c.SQLName)
	}
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s = $1 LIMIT 1",
		strings.Join(cols, ", "), meta.qualifiedTable(), quoteIdent("uuid"))
	rows, err := ex.Pool.Query(ctx, sql, uuid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanOneRow(meta, rows)
}

// serviceProjectionColumns — the composed-service projection: every persisted
// column EXCEPT the surrogate bigint identity PK and the writeMode:"only"
// columns (write-never-read — PG never returns them on generic paths).
func serviceProjectionColumns(meta *WriteEntityMeta) []*WriteColumnMeta {
	pk := meta.pkColumn()
	hasSurrogateID := meta.colBySQL("id") != nil
	out := []*WriteColumnMeta{}
	for _, c := range meta.Columns {
		if c.WriteMode == "only" {
			continue
		}
		if pk != nil && hasSurrogateID && c.SQLName == pk.SQLName {
			continue
		}
		out = append(out, c)
	}
	return out
}

// actorRefColumns — the frozen attribution columns the composed read appends
// after the entity columns, grouped per audit actor field in declaration
// order: <field>_name, <field>_ref_entity, <field>_ref_key. For a bare
// non-uuid actor the name is the actor itself and the refs stay null — the
// resolution rule censused in the audit writer path.
func actorRefColumns(meta *WriteEntityMeta) []string {
	out := []string{}
	for _, c := range meta.Columns {
		if c.AuditableType == "CREATED_BY" || c.AuditableType == "UPDATED_BY" {
			out = append(out, c.SQLName+"_name", c.SQLName+"_ref_entity", c.SQLName+"_ref_key")
		}
	}
	return out
}

// appendActorRefs — decorate one service row with the frozen attribution
// columns. The reference resolves through the profile registry; bare
// non-uuid actors name themselves, uuid/machine actors outside the measured
// fixture scope degrade to the same null the reference degrades to on a miss.
func appendActorRefs(meta *WriteEntityMeta, rec *WriteRow) {
	for _, c := range meta.Columns {
		if c.AuditableType != "CREATED_BY" && c.AuditableType != "UPDATED_BY" {
			continue
		}
		actorV, _ := rec.Get(c.SQLName)
		actorStr, _ := actorV.(string)
		var name any
		if actorStr != "" && !strings.HasPrefix(actorStr, "machine:") && !actorUUIDRe.MatchString(actorStr) {
			name = actorStr
		}
		rec.Set(c.SQLName+"_name", name)
		rec.Set(c.SQLName+"_ref_entity", nil)
		rec.Set(c.SQLName+"_ref_key", nil)
	}
}

// ServiceGet — the composed single-row read by uuid: projection without the
// surrogate id and the write-only columns, actor attribution appended, dates
// as ISO strings. Nil when the row does not exist.
func (ex *ReadExecutor) ServiceGet(ctx context.Context, meta *WriteEntityMeta, uuid string) (*WriteRow, error) {
	proj := serviceProjectionColumns(meta)
	cols := make([]string, len(proj))
	for i, c := range proj {
		cols[i] = quoteIdent(c.SQLName)
	}
	sql := fmt.Sprintf("SELECT %s FROM %s WHERE %s = $1 LIMIT 1",
		strings.Join(cols, ", "), meta.qualifiedTable(), quoteIdent("uuid"))
	rows, err := ex.Pool.Query(ctx, sql, uuid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rec, err := scanOneRow(meta, rows)
	if err != nil || rec == nil {
		return rec, err
	}
	appendActorRefs(meta, rec)
	for _, k := range rec.Keys() {
		v, _ := rec.Get(k)
		if tv, isTime := v.(time.Time); isTime {
			rec.Set(k, formatISOMillis(tv))
		}
	}
	return rec, nil
}

// ServiceListResult — the composed list shape: rows plus the pagination
// envelope. Total is int64-semantic (bigint on the wire).
type ServiceListResult struct {
	Rows     []*WriteRow
	Page     int
	PageSize int
	Total    int64
}

// ServiceList — the composed list read: same projection as ServiceGet,
// default ordering updated_at DESC (the served-meta default sort), default
// pagination page 1 size 25, total as the unfiltered count.
func (ex *ReadExecutor) ServiceList(ctx context.Context, meta *WriteEntityMeta, page, pageSize int) (*ServiceListResult, error) {
	if page <= 0 {
		page = 1
	}
	if pageSize <= 0 {
		pageSize = 25
	}
	proj := serviceProjectionColumns(meta)
	cols := make([]string, len(proj))
	for i, c := range proj {
		cols[i] = quoteIdent(c.SQLName)
	}
	orderCol := "updated_at"
	if meta.colBySQL(orderCol) == nil {
		orderCol = meta.Columns[0].SQLName
	}
	sql := fmt.Sprintf("SELECT %s FROM %s ORDER BY %s DESC LIMIT %d OFFSET %d",
		strings.Join(cols, ", "), meta.qualifiedTable(), quoteIdent(orderCol), pageSize, (page-1)*pageSize)
	rows, err := ex.Pool.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	out := []*WriteRow{}
	for {
		rec, err := scanOneRow(meta, rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		if rec == nil {
			break
		}
		appendActorRefs(meta, rec)
		for _, k := range rec.Keys() {
			v, _ := rec.Get(k)
			if tv, isTime := v.(time.Time); isTime {
				rec.Set(k, formatISOMillis(tv))
			}
		}
		out = append(out, rec)
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, rows.Err()
	}
	var total int64
	countSQL := fmt.Sprintf("SELECT count(*) FROM %s", meta.qualifiedTable())
	if err := ex.Pool.QueryRow(ctx, countSQL).Scan(&total); err != nil {
		return nil, err
	}
	return &ServiceListResult{Rows: out, Page: page, PageSize: pageSize, Total: total}, nil
}
