// errormap.go — shared DAL → RFC 7807 error mapper.
//
// Port of the python mirror `primebrick-v3-sdk-py/src/primebrick_sdk/errors/
// dal_error_mapper.py` (itself the mirror of `sdk/src/errors/dal-error-mapper.ts`).
// A pure function, zero I/O, keyed structurally on the error's stable code
// and detail attributes.
//
// HOME NOTE (go-lane ledger): in the reference topology this module lives in
// the SDK (the RFC 7807 shape is sdk territory). sdk-go does not exist yet —
// the module lives here provisionally and migrates mechanically when sdk-go
// is born. It is a pure function with zero dal dependencies, so the move is
// a file copy, never a redesign.
//
// The ext-json bigint asymmetry (frozen in the golden, byte-parity contract):
// the reference parseDetail runs string details through extJsonParse, where
// every integer materializes as bigint — and typeof bigint is never "number",
// so the count key (stale/conflicts/missing/frozen) NEVER enters extra on the
// jsonb-string path. Native-object details carry genuine TS numbers, so the
// count key enters there. The go port carries the provenance explicitly
// (fromString) exactly like the python mirror: integers from a parsed string
// fail the number check, integers from a native object pass it, floats pass
// it everywhere.
package dal

import (
	core "github.com/michaelsogos/primebrick-v3-core-go/v3"
)

// StructuralError is the mapper input — the go mirror of the reference
// object-with-code shape: a message carrier with the stable code and the
// detail payload as a raw ext-json tree (string jsonb or native object).
type StructuralError struct {
	Message string
	Code    string
	Detail  core.Value // null when absent
	IsNull  bool       // the null-object negative sentinel
	IsBare  bool       // the bare-string negative sentinel
}

func parseDetail(err StructuralError) (info *core.OrderedObject, fromString bool) {
	if err.Detail.IsNull() {
		return nil, false
	}
	if obj, ok := err.Detail.AsObject(); ok {
		return obj, false
	}
	if s, ok := err.Detail.AsString(); ok {
		parsed, perr := core.ParseExtJSON(s)
		if perr != nil {
			return nil, true
		}
		if obj, ok := parsed.AsObject(); ok {
			return obj, true
		}
		return nil, true
	}
	return nil, false
}

func messageOf(err StructuralError, fallback string) string {
	if err.Message != "" {
		return err.Message
	}
	return fallback
}

// isReferenceNumber mirrors TS `typeof x === "number"` across the ext-json
// impedance: floats pass everywhere; integers (ext-json bigint) pass only
// when they did NOT come through the string channel.
func isReferenceNumber(v core.Value, fromString bool) bool {
	if _, ok := v.AsNumber(); ok {
		return true
	}
	if _, ok := v.AsBigInt(); ok {
		return !fromString
	}
	return false
}

// bulkExtra assembles the shared extra for bulk-raise details — key order
// count/issues/entity/table is wire contract (the reference spread order).
func bulkExtra(info *core.OrderedObject, countKey string, fromString bool) *core.OrderedObject {
	extra := core.NewOrderedObject()
	if info == nil {
		return extra
	}
	if v, ok := info.Get(countKey); ok && isReferenceNumber(v, fromString) {
		extra.Set(countKey, v)
	}
	if v, ok := info.Get("rows"); ok {
		if _, isArr := v.AsArray(); isArr {
			extra.Set("issues", v)
		}
	}
	if v, ok := info.Get("entity"); ok {
		if _, isStr := v.AsString(); isStr {
			extra.Set("entity", v)
		}
	}
	if v, ok := info.Get("table"); ok {
		if _, isStr := v.AsString(); isStr {
			extra.Set("table", v)
		}
	}
	return extra
}

func rfcBody(code string, status int, title, detail, severity, instance string, extra *core.OrderedObject, typeOverride string) core.Value {
	body := core.NewOrderedObject()
	if typeOverride != "" {
		body.Set("type", core.Str(typeOverride))
	} else {
		body.Set("type", core.Str("urn:primebrick:"+lowerASCII(code)))
	}
	body.Set("title", core.Str(title))
	body.Set("status", core.Number(float64(status)))
	body.Set("detail", core.Str(detail))
	if instance != "" {
		body.Set("instance", core.Str(instance))
	}
	body.Set("internal_code", core.Str(code))
	body.Set("severity", core.Str(severity))
	if extra != nil && extra.Len() > 0 {
		body.Set("extra", core.Object(extra))
	}
	out := core.NewOrderedObject()
	out.Set("status", core.Number(float64(status)))
	out.Set("body", core.Object(body))
	return core.Object(out)
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// MapDalError maps a DAL error to an RFC 7807 response {status, body}.
// The boolean is false for errors the DAL does not own (caller falls back
// to its own error path) — the None return of the reference.
func MapDalError(err StructuralError, instance string) (core.Value, bool) {
	if err.IsNull || err.IsBare {
		return core.Value{}, false
	}
	code := err.Code
	if code == "" {
		return core.Value{}, false
	}

	switch code {
	case "ERR01":
		info, fs := parseDetail(err)
		return rfcBody("ERR01", 409, "Optimistic concurrency violation",
			messageOf(err, "The record was modified by another user. Please refresh and try again."),
			"HIGH", instance, bulkExtra(info, "stale", fs), ""), true
	case "ERR02":
		info, fs := parseDetail(err)
		return rfcBody("ERR02", 400, "Missing version field",
			messageOf(err, "The version field is required for this operation."),
			"MEDIUM", instance, bulkExtra(info, "missing", fs), ""), true
	case "ERR03":
		info, fs := parseDetail(err)
		return rfcBody("ERR03", 404, "Record vanished",
			messageOf(err, "The record was deleted by another user."),
			"MEDIUM", instance, bulkExtra(info, "stale", fs), ""), true
	case "ERR04", "ERR05":
		info, fs := parseDetail(err)
		extra := core.NewOrderedObject()
		if info != nil {
			if v, ok := info.Get("uuid"); ok {
				if _, isStr := v.AsString(); isStr {
					extra.Set("uuid", v)
				}
			}
			if v, ok := info.Get("constraint"); ok {
				if _, isStr := v.AsString(); isStr {
					extra.Set("constraint", v)
				}
			}
			if v, ok := info.Get("keys"); ok {
				if _, isObj := v.AsObject(); isObj {
					extra.Set("keys", v)
				}
			}
		}
		bulk := bulkExtra(info, "conflicts", fs)
		for i := 0; i < bulk.Len(); i++ {
			k, v := bulk.At(i)
			extra.Set(k, v)
		}
		if code == "ERR05" {
			extra.Set("deleted", core.Bool(true))
		}
		title := "Record already exists"
		fallback := "A record with these unique fields already exists."
		if code == "ERR05" {
			title = "Record already exists (deleted)"
			fallback = "A record with these unique fields already exists but is deleted. Restore it instead."
		}
		return rfcBody(code, 409, title, messageOf(err, fallback), "MEDIUM", instance, extra, ""), true
	case "ERR06":
		return rfcBody("ERR06", 408, "Bulk operation timeout",
			messageOf(err, "The bulk operation exceeded its maximum execution time and was rolled back."),
			"HIGH", instance, nil, ""), true
	case "57014":
		return rfcBody("ERR07", 500, "Statement timeout",
			messageOf(err, "A database statement exceeded the configured timeout."),
			"HIGH", instance, nil, ""), true
	case "23505":
		return rfcBody("ERR08", 409, "Unique constraint violation",
			messageOf(err, "A record with these unique fields already exists."),
			"MEDIUM", instance, nil, ""), true
	case "ERR09":
		info, _ := parseDetail(err)
		return rfcBody("ERR09", 422, "Invalid match selector",
			messageOf(err, "The match selector does not uniquely identify a single row."),
			"MEDIUM", instance, info, ""), true
	case "ERR10":
		info, _ := parseDetail(err)
		extra := core.NewOrderedObject()
		if info != nil {
			if v, ok := info.Get("match"); ok {
				if _, isObj := v.AsObject(); isObj {
					extra.Set("match", v)
				}
			}
			if v, ok := info.Get("table"); ok {
				if _, isStr := v.AsString(); isStr {
					extra.Set("table", v)
				}
			}
		}
		return rfcBody("ERR10", 412, "Identity conflict",
			messageOf(err, "The supplied identity fields are inconsistent or ambiguous."),
			"HIGH", instance, extra, ""), true
	case "ERR11":
		info, fs := parseDetail(err)
		extra := core.NewOrderedObject()
		if info != nil {
			if v, ok := info.Get("uuid"); ok {
				if _, isStr := v.AsString(); isStr {
					extra.Set("uuid", v)
				}
			}
			if v, ok := info.Get("constraint"); ok {
				if _, isStr := v.AsString(); isStr {
					extra.Set("constraint", v)
				}
			}
			if v, ok := info.Get("keys"); ok {
				if _, isObj := v.AsObject(); isObj {
					extra.Set("keys", v)
				}
			}
		}
		bulk := bulkExtra(info, "conflicts", fs)
		for i := 0; i < bulk.Len(); i++ {
			k, v := bulk.At(i)
			extra.Set(k, v)
		}
		return rfcBody("ERR11", 409, "Circular reference conflict",
			messageOf(err, "This relationship already exists in the reverse direction — the pair cannot be duplicated mirrored."),
			"MEDIUM", instance, extra, ""), true
	case "ERR12":
		info, fs := parseDetail(err)
		return rfcBody("ERR12", 400, "Write-once fields cannot be changed",
			messageOf(err, "One or more rows already hold a value in a write-once field — the bulk update was rejected entirely."),
			"MEDIUM", instance, bulkExtra(info, "frozen", fs), ""), true
	case "ERR13":
		return rfcBody("ERR13", 422, "Page size exceeds maximum",
			messageOf(err, "The requested page size exceeds the maximum of 250."),
			"MEDIUM", instance, nil, ""), true
	case "ERR14":
		return rfcBody("ERR14", 400, "Reason deletion would orphan a graph path",
			messageOf(err, "The deletion would orphan an active reason-graph path — remove the path first, or keep one active reason."),
			"MEDIUM", instance, nil, ""), true
	case "PAGE_OUT_OF_RANGE":
		info, _ := parseDetail(err)
		return rfcBody("PAGE_OUT_OF_RANGE", 400, "Page out of range",
			messageOf(err, "The requested page is out of range."),
			"MEDIUM", instance, info, "/errors/validation-error"), true
	case "NOT_FOUND":
		return rfcBody("NOT_FOUND", 404, "Not found", messageOf(err, "Not found"),
			"MEDIUM", instance, nil, "/errors/not-found"), true
	case "VALIDATION", "UNKNOWN_COLUMN", "MULTIPLE_ROWS":
		return rfcBody(code, 400, "Validation error", messageOf(err, "Request validation failed"),
			"MEDIUM", instance, nil, "/errors/validation-error"), true
	}
	return core.Value{}, false
}
