package dal

// typemap.go — pg type mapping: the go port of dal-pg type-parsers/column-pg-io
// semantics, measured against the fabric-spec type-mapping golden vectors.
// Ex-novo port from the reference TS (column-pg-io.ts) with comparative
// verification against the python mirror (typemap.py) — never from the
// precedent alone.
//
// Three conversion planes, transcribed from the contract — never guessed:
//
//   - driver: pg wire text -> driver-native value. numeric stays VERBATIM
//     STRING at this plane (scale preserved, never parsed); json/jsonb parse
//     with JS number semantics INCLUDING the precision loss the contract
//     pins honestly; timestamp-without-tz interprets in the session zone.
//   - hydrate: driver value -> entity value, directed by pg_type. numeric
//     becomes decimal here (and only here); vector text becomes a Vector.
//   - param: entity value -> pg parameter form. decimal drops its marker;
//     jsonb serialization coerces bigint through float64 (precision loss
//     pinned, never hidden).
//   - wire: entity value -> ext-json wire form. decimal self-describes with
//     the trailing d; bytea degrades to an index-keyed object (the JS
//     serialization quirk the contract pins); vector erases to a plain array.
//
// Go type doctrine: number->float64, bigint->int64 (PG int8 domain is int64
// by construction — the width matches exactly), decimal->decimal.Decimal
// (the GO-W01 leaf), instant->time.Time UTC, bytea->[]byte, vector->Vector
// (a distinct type, never a plain slice).

import (
	"encoding/hex"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	decimal "github.com/michaelsogos/primebrick-decimal-go/v3"
)

// Vector is the pgvector value — a distinct type, never a plain slice: the
// wire plane erases it to an array, but hydration must tell it apart from one.
type Vector struct {
	Values []float64
}

// VectorFromText parses the `[1.5,2.5]` literal form.
func VectorFromText(text string) (Vector, error) {
	inner := strings.TrimSpace(text)
	if !strings.HasPrefix(inner, "[") || !strings.HasSuffix(inner, "]") {
		return Vector{}, fmt.Errorf("vector literal must be bracketed: %q", text)
	}
	body := strings.TrimSpace(inner[1 : len(inner)-1])
	if body == "" {
		return Vector{Values: []float64{}}, nil
	}
	parts := strings.Split(body, ",")
	values := make([]float64, len(parts))
	for i, p := range parts {
		f, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
		if err != nil {
			return Vector{}, fmt.Errorf("vector element %q does not parse: %v", p, err)
		}
		values[i] = f
	}
	return Vector{Values: values}, nil
}

// Literal renders the pgvector parameter form `[1.5,2.5]` — positional
// shortest form per element, mirroring the reference.
func (v Vector) Literal() string {
	parts := make([]string, len(v.Values))
	for i, f := range v.Values {
		parts[i] = plainNumber(f)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

func plainNumber(f float64) string {
	if f == float64(int64(f)) {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// Dec is the decimal constructor with the reference fail-closed vocabulary:
// non-finite inputs reject with the exact contractual error text. The error
// is the decimal-go DecimalError verbatim — the class name is contract.
func Dec(text string) (decimal.Decimal, error) {
	d, err := decimal.TryParse(text)
	if err != nil {
		return decimal.Decimal{}, err
	}
	return d, nil
}

// ── ECMAScript number rendering for the jsonb param plane ─────────────────
// Same ECMA-262 Number::toString policy the ext-json codec rides on (the
// arbitration of GO-W02: strconv produces the same shortest digits as
// JavaScript in 100% of measured cases — divergences are notation policy
// alone). Re-implemented here because the jsonb COLUMN codec is typemap
// semantics, not ext-json wire semantics — same reason the python mirror
// carries js_number_to_string inside typemap.py.
func jsNumberToString(f float64) string {
	if f != f || f > 1.7976931348623157e308 || f < -1.7976931348623157e308 {
		panic("non-finite number in jsonb param rendering")
	}
	if f == 0 {
		return "0"
	}
	neg := f < 0
	a := f
	if neg {
		a = -a
	}
	s := strconv.FormatFloat(a, 'e', -1, 64)
	ePos := strings.IndexByte(s, 'e')
	mantissa := s[:ePos]
	exp, _ := strconv.Atoi(s[ePos+1:])
	digits := mantissa[:1]
	if dot := strings.IndexByte(mantissa, '.'); dot >= 0 {
		digits += mantissa[dot+1:]
	}
	k := len(digits)
	n := exp + 1
	var out string
	switch {
	case k <= n && n <= 21:
		out = digits + strings.Repeat("0", n-k)
	case 0 < n && n <= 21:
		out = digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		out = "0." + strings.Repeat("0", -n) + digits
	default:
		var sb strings.Builder
		sb.WriteByte(digits[0])
		if k > 1 {
			sb.WriteByte('.')
			sb.WriteString(digits[1:])
		}
		sb.WriteByte('e')
		e := n - 1
		if e >= 0 {
			sb.WriteByte('+')
		} else {
			sb.WriteByte('-')
			e = -e
		}
		sb.WriteString(strconv.Itoa(e))
		out = sb.String()
	}
	if neg {
		return "-" + out
	}
	return out
}

// ── pg array literal parsing ──────────────────────────────────────────────

type pgArrayItem struct {
	text   string
	quoted bool
	null   bool
}

func parsePgArrayItems(text string) ([]pgArrayItem, error) {
	if !strings.HasPrefix(text, "{") || !strings.HasSuffix(text, "}") {
		return nil, fmt.Errorf("pg array literal must be braced: %q", text)
	}
	body := text[1 : len(text)-1]
	if body == "" {
		return []pgArrayItem{}, nil
	}
	items := []pgArrayItem{}
	var cur strings.Builder
	inQ := false
	esc := false
	quoted := false
	flush := func() {
		s := cur.String()
		items = append(items, pgArrayItem{text: s, quoted: quoted, null: s == "NULL" && !quoted})
		cur.Reset()
		quoted = false
	}
	for _, ch := range body {
		switch {
		case esc:
			cur.WriteRune(ch)
			esc = false
		case ch == '\\' && inQ:
			esc = true
		case ch == '"':
			inQ = !inQ
			quoted = true
		case ch == ',' && !inQ:
			flush()
		default:
			cur.WriteRune(ch)
		}
	}
	flush()
	return items, nil
}

// ── driver plane: pg wire text -> native ─────────────────────────────────

// DriverParse parses pg wire text oid-directed — mirrors ensureTypeParsers.
// tz is the session zone for timestamp-without-tz interpretation (default
// Europe/Rome, the contract pin).
func DriverParse(oid int, pgType, wire, tz string) (any, error) {
	switch oid {
	case 20: // int8 -> bigint
		return strconv.ParseInt(wire, 10, 64)
	case 23, 21: // int4/int2 -> number
		return strconv.ParseFloat(wire, 64)
	case 701, 700: // float8/float4
		return strconv.ParseFloat(wire, 64)
	case 1700: // numeric -> verbatim string at the driver plane
		return wire, nil
	case 16: // boolean
		return wire == "t", nil
	case 25, 2950, 1082, 1083: // text, uuid, date, time — verbatim
		return wire, nil
	case 1184: // timestamptz -> UTC instant (wire carries its own offset)
		return parsePgInstant(wire, "")
	case 1114: // timestamp naive -> interpreted in the session zone
		zone := tz
		if zone == "" {
			zone = "Europe/Rome"
		}
		return parsePgInstant(wire, zone)
	case 3802, 114: // jsonb/json — JS number semantics: every number float64,
		// precision loss included (the contract pins it honestly)
		return parseJSONWithFloat64(wire)
	case 17: // bytea hex format "\x…" -> bytes
		if strings.HasPrefix(wire, "\\x") {
			return hex.DecodeString(wire[2:])
		}
		return nil, fmt.Errorf("bytea wire format not hex-prefixed: %q", wire[:min(20, len(wire))])
	case 1009: // text[]
		items, err := parsePgArrayItems(wire)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(items))
		for i, it := range items {
			if it.null {
				out[i] = nil
			} else {
				out[i] = it.text
			}
		}
		return out, nil
	case 1016: // int8[] -> bigint elements
		items, err := parsePgArrayItems(wire)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(items))
		for i, it := range items {
			if it.null {
				out[i] = nil
				continue
			}
			v, err := strconv.ParseInt(it.text, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("int8 array element %q: %v", it.text, err)
			}
			out[i] = v
		}
		return out, nil
	case 1231: // numeric[] -> verbatim strings, same plane doctrine
		items, err := parsePgArrayItems(wire)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(items))
		for i, it := range items {
			if it.null {
				out[i] = nil
			} else {
				out[i] = it.text
			}
		}
		return out, nil
	default:
		// unknown oid (extension types — pgvector included): verbatim string
		return wire, nil
	}
}

// parsePgInstant parses the pg timestamp wire form `2025-03-15 10:30:00[.fff][+zz]`
// into a UTC instant. Naive forms (no offset) interpret in the given zone —
// empty zone means the wire carries its own offset.
func parsePgInstant(wire, zone string) (time.Time, error) {
	s := strings.TrimSpace(wire)
	s = strings.Replace(s, " ", "T", 1)
	// pg writes +02 / +02:30 — normalize to RFC3339-compatible +02:00 form
	// by letting time.Parse handle the numeric zone; Go accepts both.
	layouts := []string{
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05.999999999Z0700",
		"2006-01-02T15:04:05.999999999Z07",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	// naive — interpret in the zone
	if zone == "" {
		return time.Time{}, fmt.Errorf("timestamp wire %q carries no offset and no zone given", wire)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, fmt.Errorf("session zone %q unknown: %v", zone, err)
	}
	naiveLayouts := []string{
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
	}
	for _, layout := range naiveLayouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("timestamp wire %q does not parse", wire)
}

// parseJSONWithFloat64 parses json/jsonb wire with strict JS number semantics:
// every number becomes float64 — the precision loss the contract pins honestly.
// This is the pg jsonb COLUMN codec (database wire protocol), NOT the ext-json
// application wire: jsonb stores plain JSON by contract.
func parseJSONWithFloat64(wire string) (any, error) {
	dec := newJSONDecoder(wire)
	v, err := dec.parse()
	if err != nil {
		return nil, err
	}
	return v, nil
}

// jsonDecoder — minimal JSON parser with float64-only numbers (JS semantics).
// encoding/json UseNumber would preserve digits; the contract pins the LOSS,
// so a custom walk converts every numeric literal through float64.
type jsonDecoder struct {
	s   string
	pos int
}

func newJSONDecoder(s string) *jsonDecoder { return &jsonDecoder{s: s} }

func (d *jsonDecoder) parse() (any, error) {
	d.skipSpace()
	v, err := d.value()
	if err != nil {
		return nil, err
	}
	return v, nil
}

func (d *jsonDecoder) skipSpace() {
	for d.pos < len(d.s) && (d.s[d.pos] == ' ' || d.s[d.pos] == '\t' || d.s[d.pos] == '\n' || d.s[d.pos] == '\r') {
		d.pos++
	}
}

func (d *jsonDecoder) value() (any, error) {
	d.skipSpace()
	if d.pos >= len(d.s) {
		return nil, fmt.Errorf("unexpected end of json")
	}
	switch c := d.s[d.pos]; {
	case c == '{':
		return d.object()
	case c == '[':
		return d.array()
	case c == '"':
		return d.str()
	case c == 't':
		if strings.HasPrefix(d.s[d.pos:], "true") {
			d.pos += 4
			return true, nil
		}
	case c == 'f':
		if strings.HasPrefix(d.s[d.pos:], "false") {
			d.pos += 5
			return false, nil
		}
	case c == 'n':
		if strings.HasPrefix(d.s[d.pos:], "null") {
			d.pos += 4
			return nil, nil
		}
	default:
		return d.number()
	}
	return nil, fmt.Errorf("unexpected json token at %d", d.pos)
}

func (d *jsonDecoder) object() (any, error) {
	d.pos++ // {
	out := map[string]any{}
	d.skipSpace()
	if d.pos < len(d.s) && d.s[d.pos] == '}' {
		d.pos++
		return out, nil
	}
	for {
		d.skipSpace()
		k, err := d.str()
		if err != nil {
			return nil, err
		}
		d.skipSpace()
		if d.pos >= len(d.s) || d.s[d.pos] != ':' {
			return nil, fmt.Errorf("expected ':' in object")
		}
		d.pos++
		v, err := d.value()
		if err != nil {
			return nil, err
		}
		out[k.(string)] = v
		d.skipSpace()
		if d.pos >= len(d.s) {
			return nil, fmt.Errorf("unterminated object")
		}
		if d.s[d.pos] == '}' {
			d.pos++
			return out, nil
		}
		if d.s[d.pos] != ',' {
			return nil, fmt.Errorf("expected ',' in object")
		}
		d.pos++
	}
}

func (d *jsonDecoder) array() (any, error) {
	d.pos++ // [
	out := []any{}
	d.skipSpace()
	if d.pos < len(d.s) && d.s[d.pos] == ']' {
		d.pos++
		return out, nil
	}
	for {
		v, err := d.value()
		if err != nil {
			return nil, err
		}
		out = append(out, v)
		d.skipSpace()
		if d.pos >= len(d.s) {
			return nil, fmt.Errorf("unterminated array")
		}
		if d.s[d.pos] == ']' {
			d.pos++
			return out, nil
		}
		if d.s[d.pos] != ',' {
			return nil, fmt.Errorf("expected ',' in array")
		}
		d.pos++
	}
}

func (d *jsonDecoder) str() (any, error) {
	if d.pos >= len(d.s) || d.s[d.pos] != '"' {
		return nil, fmt.Errorf("expected string")
	}
	d.pos++
	var sb strings.Builder
	for d.pos < len(d.s) {
		c := d.s[d.pos]
		if c == '"' {
			d.pos++
			return sb.String(), nil
		}
		if c == '\\' && d.pos+1 < len(d.s) {
			d.pos++
			esc := d.s[d.pos]
			switch esc {
			case 'n':
				sb.WriteByte('\n')
			case 't':
				sb.WriteByte('\t')
			case 'r':
				sb.WriteByte('\r')
			case 'u':
				if d.pos+4 < len(d.s) {
					// bitSize 16: four hex digits carry at most 0xFFFF — the
					// parse itself bounds the value, the rune conversion can
					// never overflow (G115 discharged by construction).
					if n, err := strconv.ParseUint(d.s[d.pos+1:d.pos+5], 16, 16); err == nil {
						sb.WriteRune(rune(n))
						d.pos += 4
					}
				}
			default:
				sb.WriteByte(esc)
			}
			d.pos++
			continue
		}
		sb.WriteByte(c)
		d.pos++
	}
	return nil, fmt.Errorf("unterminated string")
}

func (d *jsonDecoder) number() (any, error) {
	start := d.pos
	for d.pos < len(d.s) && strings.ContainsRune("-+.eE0123456789", rune(d.s[d.pos])) {
		d.pos++
	}
	text := d.s[start:d.pos]
	if text == "" {
		return nil, fmt.Errorf("empty number")
	}
	// JS semantics: every number is float64 — precision loss pinned, never hidden
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, fmt.Errorf("number %q does not parse: %v", text, err)
	}
	return f, nil
}

// ── hydrate plane: driver value -> entity value, pg_type-directed ─────────

// Hydrate normalizes a driver value into the entity-side type, directed by
// pg_type — the go mirror of pgValueToJsValue.
func Hydrate(pgType string, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	base := strings.ToLower(pgType)
	switch base {
	case "numeric":
		if _, ok := value.(decimal.Decimal); ok {
			return value, nil
		}
		switch v := value.(type) {
		case string:
			return Dec(strings.TrimSuffix(v, "d"))
		case float64:
			return decimal.FromNumber(v), nil
		case int64:
			return decimal.FromBigInt(big.NewInt(v), 0), nil
		}
		return value, nil
	case "bigint[]", "int8[]":
		arr, ok := value.([]any)
		if !ok {
			return value, nil
		}
		out := make([]any, len(arr))
		for i, x := range arr {
			if x == nil {
				continue
			}
			switch v := x.(type) {
			case int64:
				out[i] = v
			case float64:
				out[i] = int64(v)
			case string:
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					return nil, fmt.Errorf("bigint array element %q: %v", v, err)
				}
				out[i] = n
			default:
				out[i] = x
			}
		}
		return out, nil
	case "numeric[]":
		arr, ok := value.([]any)
		if !ok {
			return value, nil
		}
		out := make([]any, len(arr))
		for i, x := range arr {
			if x == nil {
				continue
			}
			switch v := x.(type) {
			case decimal.Decimal:
				out[i] = v
			case string:
				d, err := Dec(strings.TrimSuffix(v, "d"))
				if err != nil {
					return nil, err
				}
				out[i] = d
			case float64:
				out[i] = decimal.FromNumber(v)
			case int64:
				out[i] = decimal.FromBigInt(big.NewInt(v), 0)
			default:
				out[i] = x
			}
		}
		return out, nil
	case "timestamptz", "timestamp":
		if t, ok := value.(time.Time); ok {
			return t, nil
		}
		s := strings.Replace(strings.TrimSpace(fmt.Sprint(value)), "Z", "+00:00", 1)
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return nil, fmt.Errorf("instant %q does not parse: %v", value, err)
		}
		return t.UTC(), nil
	case "vector":
		if v, ok := value.(Vector); ok {
			return v, nil
		}
		return VectorFromText(fmt.Sprint(value))
	}
	return value, nil
}

// ── param plane: entity value -> pg parameter form ────────────────────────

func jsonbCoerce(node any) any {
	switch v := node.(type) {
	case bool, nil, string:
		return v
	case int64:
		return float64(v)
	case int:
		return float64(v)
	case decimal.Decimal:
		return v.ToNumber()
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = jsonbCoerce(x)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = jsonbCoerce(x)
		}
		return out
	}
	return node
}

func jsonbDumps(node any) string {
	switch v := node.(type) {
	case nil:
		return "null"
	case bool:
		if v {
			return "true"
		}
		return "false"
	case float64:
		return jsNumberToString(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	case string:
		return jsonQuoteString(v)
	case []any:
		parts := make([]string, len(v))
		for i, x := range v {
			parts[i] = jsonbDumps(x)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case map[string]any:
		// insertion order is not preserved in a go map — the jsonb param
		// contract never depends on key order inside object literals (pg
		// normalizes jsonb key order anyway). Sorting makes output stable.
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sortStrings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = jsonQuoteString(k) + ":" + jsonbDumps(v[k])
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	panic(fmt.Sprintf("jsonb param cannot carry %T", node))
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func jsonQuoteString(s string) string {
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
			if r < 0x20 {
				sb.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

// ToParam converts an entity value into pg parameter form, directed by
// pg_type — the go mirror of jsValueToPgParam.
func ToParam(pgType string, value any) (any, error) {
	if value == nil {
		return nil, nil
	}
	base := strings.ToLower(pgType)
	switch base {
	case "numeric":
		if d, ok := value.(decimal.Decimal); ok {
			return decimal.ToPG(d), nil
		}
		return value, nil
	case "numeric[]":
		arr, ok := value.([]any)
		if !ok {
			return value, nil
		}
		out := make([]any, len(arr))
		for i, x := range arr {
			if d, ok := x.(decimal.Decimal); ok {
				out[i] = decimal.ToPG(d)
			} else {
				out[i] = x
			}
		}
		return out, nil
	case "vector":
		if v, ok := value.(Vector); ok {
			return v.Literal(), nil
		}
		return value, nil
	case "jsonb":
		return jsonbDumps(jsonbCoerce(value)), nil
	}
	return value, nil
}

// ── wire plane: entity value -> ext-json wire form ────────────────────────

// ToWire replicates the JSON-roundtrip degradation type by type from the
// contract — decimal self-describes, bytea degrades to an index-keyed
// object, vector erases to a plain array.
func ToWire(value any) any {
	switch v := value.(type) {
	case decimal.Decimal:
		return decimal.ToWire(v)
	case Vector:
		out := make([]any, len(v.Values))
		for i, f := range v.Values {
			out[i] = f
		}
		return out
	case []byte:
		out := make(map[string]any, len(v))
		for i, b := range v {
			out[strconv.Itoa(i)] = float64(b)
		}
		return out
	case time.Time:
		return v.UTC().Format("2006-01-02T15:04:05.000Z07:00")
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = ToWire(x)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			out[k] = ToWire(x)
		}
		return out
	}
	return value
}
