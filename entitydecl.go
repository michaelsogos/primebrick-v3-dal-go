// entitydecl.go — generator-facing entity declaration model.
//
// Port of the python mirror `primebrick-v3-dal-py/src/primebrick_dal/entity.py`
// (itself the mirror of the TS reference declaration semantics). The
// declaration is DATA, not ceremony: an ordered column inventory with
// per-column metadata drives every SQL generator. The canonical column order
// (audit group → deletable group → key → domain in declaration order) is a
// construction rule — it is how the reference implementation assembles
// EntityBase + Auditable + Deletable, frozen in the golden transcripts.
package dal

import "strconv"

// Audit/deletable type vocabulary — mirrors AuditableFieldType/DeletableFieldType.
const (
	AuditCreatedAt = "created_at"
	AuditCreatedBy = "created_by"
	AuditUpdatedAt = "updated_at"
	AuditUpdatedBy = "updated_by"
	AuditVersion   = "version"

	DeletableDeletedAt = "deleted_at"
	DeletableDeletedBy = "deleted_by"
)

// Column is one physical column fact as the SQL generators consume it. Only
// the fields the generators read are modeled here — the authoring/derivation
// planes carry the full vocabulary elsewhere.
type Column struct {
	Name          string
	PgType        string // resolved base type (varchar/int4/timestamptz…)
	Key           bool
	Unique        bool
	Nullable      bool
	Audit         string // discriminated audit type ("" = not an audit column)
	Deletable     string // discriminated deletable type ("" = not a deletable column)
	Length        *int   // varchar/char length when pinned
	DefaultSql    string // physical DEFAULT expression ("" = none); HasDefaultSql discriminates the explicit null
	HasDefaultSql bool
	Identity      bool          // usePostgresIdentity — server-managed key generation
	RefEntity     string        // @Ref target entity ("" = not a ref)
	Sequence      *SequenceDecl // @SequenceField binding (nil = none)
	IanaOf        string        // @IanaOf partner datetime column ("" = none)
	WriteOnce     bool          // @WriteOnce — insert-writable, never update-writable
	WriteMode     string        // "once" | "only" ("" = none)
	FieldSecured  bool          // @FieldSecured — FLE sensitive data
	SecuredHot    bool          // @FieldSecured({hot:true}) — RAM query index
	PersonalData  bool          // @FieldSecured({personal_data:true}) — erasure marker
}

// SequenceDecl is the @SequenceField binding declaration — allocation is
// the engine's frontier, the merge only derives the wire contract.
type SequenceDecl struct {
	Pattern string
	Step    int64
	Start   int64
	Tz      string
}

// IsAudited mirrors the reference discriminated-type check — an audit or
// deletable column participates in the audit family.
func (c Column) IsAudited() bool { return c.Audit != "" || c.Deletable != "" }

// IsAuditActor — created_by/updated_by/deleted_by carry the actor lazy-ref
// contract; these alone serve options_source audit.actors.
func (c Column) IsAuditActor() bool {
	return c.Audit == AuditCreatedBy || c.Audit == AuditUpdatedBy || c.Deletable == DeletableDeletedBy
}

// EffectiveDefaultSql — the semantic-default block: explicit defaultSql
// wins; otherwise created/updated _at → clock_timestamp(), _by → 'system',
// version → 1, uuid key/unique → uuidv7().
func (c Column) EffectiveDefaultSql() (string, bool) {
	if c.HasDefaultSql {
		return c.DefaultSql, true
	}
	if c.Audit == AuditCreatedAt || c.Audit == AuditUpdatedAt {
		return "clock_timestamp()", true
	}
	if c.Audit == AuditCreatedBy || c.Audit == AuditUpdatedBy {
		return "'system'", true
	}
	if c.Audit == AuditVersion {
		return "1", true
	}
	if c.InferredPgType() == "uuid" && (c.Key || c.Unique) {
		return "uuidv7()", true
	}
	return "", false
}

// InferredPgType renders the resolved storage type exactly as the TS
// inference chain renders it — `varchar(120)` when a length is pinned.
func (c Column) InferredPgType() string {
	if c.Length != nil {
		switch c.PgType {
		case "varchar", "char", "character varying", "character":
			return c.PgType + "(" + strconv.Itoa(*c.Length) + ")"
		}
	}
	return c.PgType
}

// EntityDecl is the generator-facing entity declaration. Columns is the
// canonical ordered inventory; DomainColumns the declaration-order writable
// fields (name, note, enabled for the conformance entity).
type EntityDecl struct {
	EntityClass   string // e.g. "TestItemEntity" — appears verbatim in error texts
	Table         string // e.g. "test_items"
	Schema        string // e.g. "boilerplate"
	Columns       []Column
	DomainColumns []Column
	AuditTrail    bool
}

// KeyColumn returns the entity key column — panic-free lookup, the
// conformance declarations always carry one.
func (e EntityDecl) KeyColumn() Column {
	for _, c := range e.Columns {
		if c.Key {
			return c
		}
	}
	return Column{}
}

// Qualified renders `"schema"."table"`.
func (e EntityDecl) Qualified() string {
	return `"` + e.Schema + `"."` + e.Table + `"`
}

// Dotted renders `schema.table` — the form carried inside error payloads.
func (e EntityDecl) Dotted() string {
	return e.Schema + "." + e.Table
}

func intPtr(n int) *int { return &n }

// TestItem is the conformance entity — mirrors boilerplate TestItemEntity.
// Canonical order evidence: golden RETURNING/SELECT projections —
// created_at, created_by, updated_at, updated_by, version, deleted_at,
// deleted_by, uuid, then domain in declaration order.
var TestItem = EntityDecl{
	EntityClass: "TestItemEntity",
	Table:       "test_items",
	Schema:      "boilerplate",
	Columns: []Column{
		{Name: "created_at", PgType: "timestamptz", Audit: AuditCreatedAt},
		{Name: "created_by", PgType: "text", Audit: AuditCreatedBy},
		{Name: "updated_at", PgType: "timestamptz", Audit: AuditUpdatedAt},
		{Name: "updated_by", PgType: "text", Audit: AuditUpdatedBy},
		{Name: "version", PgType: "int4", Audit: AuditVersion},
		{Name: "deleted_at", PgType: "timestamptz", Deletable: DeletableDeletedAt, Nullable: true},
		{Name: "deleted_by", PgType: "text", Deletable: DeletableDeletedBy, Nullable: true},
		{Name: "uuid", PgType: "uuid", Key: true},
		{Name: "name", PgType: "varchar", Length: intPtr(120), Unique: true},
		{Name: "note", PgType: "text", Nullable: true},
		{Name: "enabled", PgType: "boolean"},
	},
	DomainColumns: []Column{
		{Name: "name", PgType: "varchar", Length: intPtr(120), Unique: true},
		{Name: "note", PgType: "text", Nullable: true},
		{Name: "enabled", PgType: "boolean"},
	},
}

// EntityByName resolves the registry the testee consumes — mirrors
// sql-fixture.ts:140.
func EntityByName(name string) (EntityDecl, error) {
	if name == "test_item" {
		return TestItem, nil
	}
	return EntityDecl{}, &deriveError{msg: "unknown entity " + name}
}
