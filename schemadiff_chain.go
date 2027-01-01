package dal

// schemadiff_chain.go — the exported seam of the schema-diff machine: the
// testee chains (ddl-generation creation plane, diff-evolution against a
// synthetic database document) plus the order-preserving conversions the
// contract requires. Insertion order is byte-contract on this surface —
// never route these trees through the key-sorted serializer.

import (
	"math/big"

	core "github.com/michaelsogos/primebrick-v3-core-go/v3"
)

// ValueToOrderedNative — ext-json tree → go-native ordered tree. Objects
// become *oo preserving wire insertion order (contract-visible in the
// database document: table and column key iteration order IS the input
// order); arrays keep order; integers materialize as *big.Int exactly like
// the plain conversion (numeric tolerance lives in the consumers).
func ValueToOrderedNative(v core.Value) any {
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
			out[i] = ValueToOrderedNative(item)
		}
		return out
	}
	if obj, ok := v.AsObject(); ok {
		out := newOo()
		for i := 0; i < obj.Len(); i++ {
			k, val := obj.At(i)
			out.set(k, ValueToOrderedNative(val))
		}
		return out
	}
	return nil
}

// OrderedToValue — the inverse emission into the ext-json model: *oo objects
// emit in INSERTION order (never sorted — the diff tree's key order is
// contract), arrays keep order, scalars pass through the canonical scalar
// constructors.
func OrderedToValue(v any) core.Value {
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
			items[i] = OrderedToValue(item)
		}
		return core.Array(items...)
	case *oo:
		obj := core.NewOrderedObject()
		for _, k := range t.keys {
			obj.Set(k, OrderedToValue(t.m[k]))
		}
		return core.Object(obj)
	case map[string]any:
		obj := core.NewOrderedObject()
		for k, val := range t {
			obj.Set(k, OrderedToValue(val))
		}
		return core.Object(obj)
	case []string:
		items := make([]core.Value, len(t))
		for i, item := range t {
			items[i] = core.Str(item)
		}
		return core.Array(items...)
	}
	return core.Null()
}

// deriveMetas — the shared chain head: materialize + derive every wire
// declaration in order. Refusals abort the chain as the typed error.
func deriveMetas(declsV core.Value) ([]*oo, error) {
	arr, ok := declsV.AsArray()
	if !ok {
		return nil, typeErrf("decls is not an array")
	}
	metas := make([]*oo, 0, len(arr))
	for _, item := range arr {
		native := valueToNative(item)
		doc, isMap := native.(map[string]any)
		if !isMap {
			return nil, typeErrf("decl is not an object")
		}
		meta, err := DeriveMetaForSchemaDiff(doc)
		if err != nil {
			return nil, err
		}
		metas = append(metas, meta)
	}
	return metas, nil
}

const snapshotPinnedGeneratedAt = "2026-01-01T00:00:00.000Z"

// SchemaDdlGenerationOutcome — the creation plane: decls → metas → snapshot →
// compare against the EMPTY database → SQL patch. The volatile generatedAt is
// normalized exactly like the reference testee. Outcome shape: {"patch"}.
func SchemaDdlGenerationOutcome(declsV core.Value) (any, error) {
	metas, err := deriveMetas(declsV)
	if err != nil {
		return nil, err
	}
	snap := buildEntitySnapshot(metas, snapshotPinnedGeneratedAt)
	emptyDb := newOo()
	emptyDb.set("version", float64(1))
	emptyDb.set("generatedAt", snapshotPinnedGeneratedAt)
	emptyDb.set("source", "database")
	emptyDb.set("tables", newOo())
	diff := compareSnapshots(snap, emptyDb)
	diff.set("generatedAt", "NORMALIZED")
	outcome := newOo()
	outcome.set("patch", buildSqlPatchFromMetaDiff(snap, diff))
	return outcome, nil
}

// SchemaDiffEvolutionOutcome — the evolution plane: decls → metas → snapshot →
// compare against the synthetic NON-empty database document (capturesDefaults
// always true on this surface) → diff + SQL patch. The database document
// converts order-preserving — table/column iteration order is contract.
// Outcome shape: {"diff", "patch"}.
func SchemaDiffEvolutionOutcome(declsV, databaseV core.Value) (any, error) {
	metas, err := deriveMetas(declsV)
	if err != nil {
		return nil, err
	}
	snap := buildEntitySnapshot(metas, snapshotPinnedGeneratedAt)
	dbSnap := newOo()
	dbSnap.set("version", float64(1))
	dbSnap.set("generatedAt", snapshotPinnedGeneratedAt)
	dbSnap.set("source", "database")
	dbSnap.set("capturesDefaults", true)
	if dbTree := ValueToOrderedNative(databaseV); dbTree != nil {
		if obj, ok := dbTree.(*oo); ok {
			for _, k := range obj.keys {
				dbSnap.set(k, obj.m[k])
			}
		}
	}
	diff := compareSnapshots(snap, dbSnap)
	diff.set("generatedAt", "NORMALIZED")
	outcome := newOo()
	outcome.set("diff", diff)
	outcome.set("patch", buildSqlPatchFromMetaDiff(snap, diff))
	return outcome, nil
}
