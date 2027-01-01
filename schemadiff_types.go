package dal

// schemadiff_types.go — go port of schema_diff/types.py + type_normalize.py +
// rename_heuristics.py: the comparison-support plane of the schema-diff
// machine. Byte-faithful to the python mirror, which is byte-faithful to the
// TS reference (schema-types.ts / schema-type-normalize.ts /
// schema-rename-heuristics.ts). Ordered-object semantics mirror python dicts:
// insertion order is contract-visible throughout the diff outcome.

import (
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strings"
)

// ─── ordered object — python dict semantics ─────────────────────────────────

type oo struct {
	keys []string
	m    map[string]any
}

func newOo() *oo { return &oo{m: map[string]any{}} }

func (o *oo) set(k string, v any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *oo) get(k string) (any, bool) {
	v, ok := o.m[k]
	if !ok {
		return nil, false
	}
	return v, true
}

func (o *oo) has(k string) bool {
	_, ok := o.m[k]
	return ok
}

// og — python dict.get semantics over *oo or map[string]any: missing → nil.
func og(v any, k string) any {
	switch t := v.(type) {
	case *oo:
		if x, ok := t.m[k]; ok {
			return x
		}
	case map[string]any:
		if x, ok := t[k]; ok {
			return x
		}
	}
	return nil
}

// okeys — insertion-ordered key list of *oo; plain maps degrade to sorted
// (never contract-visible — the ordered conversion feeds every visible path).
func okeys(v any) []string {
	switch t := v.(type) {
	case *oo:
		out := make([]string, len(t.keys))
		copy(out, t.keys)
		return out
	case map[string]any:
		out := make([]string, 0, len(t))
		for k := range t {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	return nil
}

func truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case float64:
		return t != 0
	case int:
		return t != 0
	case []any:
		return len(t) > 0
	case *oo:
		return len(t.keys) > 0
	case map[string]any:
		return len(t) > 0
	}
	return true
}

func lowerStr(v any) string {
	if s, ok := v.(string); ok {
		return strings.ToLower(s)
	}
	return ""
}

func strVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func ordinalOf(meta any) (float64, bool) {
	v := og(meta, "ordinalPosition")
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case *big.Int:
		return float64(n.Int64()), true
	}
	return 0, false
}

// ─── type_normalize.py ──────────────────────────────────────────────────────

var timestampAliases = map[string]bool{
	"timestamp": true, "timestamptz": true,
	"timestamp without time zone": true, "timestamp with time zone": true,
}

func spatialBucket(typname, typcategory string) string {
	n := strings.ToLower(typname)
	if typcategory == "G" || n == "geometry" || n == "geography" || n == "box2d" || n == "box3d" {
		if n == "" {
			n = "geometry"
		}
		return "spatial:" + n
	}
	return ""
}

var vectorDimRe = regexp.MustCompile(`vector\((\d+)\)`)

func comparablePgType(meta any) string {
	typname := lowerStr(og(meta, "typname"))
	typcat := strVal(og(meta, "typcategory"))
	dt := lowerStr(og(meta, "dataType"))
	fmtS := lowerStr(og(meta, "formatType"))
	if s := spatialBucket(typname, typcat); s != "" {
		return s
	}
	if strings.HasSuffix(typname, "[]") || strings.HasSuffix(fmtS, "[]") || (dt == "array" && strings.HasPrefix(typname, "_")) {
		var base string
		if strings.HasSuffix(fmtS, "[]") {
			base = fmtS[:len(fmtS)-2]
		} else if strings.HasSuffix(typname, "[]") {
			base = typname[:len(typname)-2]
		} else {
			base = strings.TrimPrefix(typname, "_")
		}
		return "array:" + comparablePgType(map[string]any{"typname": base})
	}
	switch typname {
	case "int4", "integer":
		return "int4"
	case "int8", "bigint":
		return "int8"
	case "int2", "smallint":
		return "int2"
	case "bool", "boolean":
		return "bool"
	case "float4", "real":
		return "float4"
	case "float8", "double precision":
		return "float8"
	case "numeric":
		return "numeric"
	case "varchar", "character varying":
		return "varchar"
	case "bpchar", "char", "character":
		return "char"
	case "text":
		return "text"
	case "uuid":
		return "uuid"
	case "json", "jsonb":
		return typname
	case "date":
		return "date"
	case "time", "timetz":
		return typname
	}
	if strings.HasPrefix(typname, "varchar(") {
		return "varchar"
	}
	if timestampAliases[typname] || timestampAliases[dt] {
		if strings.Contains(typname, "tz") || strings.Contains(dt, "time zone") || strings.Contains(fmtS, "tz") {
			return "timestamptz"
		}
		return "timestamp"
	}
	if typname == "vector" || strings.HasPrefix(typname, "vector(") || fmtS == "vector" || strings.HasPrefix(fmtS, "vector(") {
		var dim string
		if m := vectorDimRe.FindStringSubmatch(typname); m != nil {
			dim = m[1]
		} else if m := vectorDimRe.FindStringSubmatch(fmtS); m != nil {
			dim = m[1]
		}
		if dim != "" {
			return "vector(" + dim + ")"
		}
		return "vector"
	}
	if typname != "" {
		return "raw:" + typname
	}
	if dt != "" {
		return "ischema:" + dt
	}
	if fmtS != "" {
		return "format:" + fmtS
	}
	return "unknown"
}

func metaWithTypname(meta any, tn string) map[string]any {
	out := map[string]any{}
	switch t := meta.(type) {
	case *oo:
		for _, k := range t.keys {
			out[k] = t.m[k]
		}
	case map[string]any:
		for k, v := range t {
			out[k] = v
		}
	}
	out["typname"] = tn
	return out
}

func typesCompatibleForRename(a, b any) bool {
	ca := comparablePgType(a)
	cb := comparablePgType(b)
	if ca != "unknown" && cb != "unknown" && ca == cb {
		return true
	}
	if strVal(og(a, "dataType")) != "" && strVal(og(b, "typname")) != "" {
		if comparablePgType(metaWithTypname(a, strVal(og(a, "dataType")))) == cb {
			return true
		}
	}
	if strVal(og(b, "dataType")) != "" && strVal(og(a, "typname")) != "" {
		if ca == comparablePgType(metaWithTypname(b, strVal(og(b, "dataType")))) {
			return true
		}
	}
	return false
}

var castRe = regexp.MustCompile(`(?i)^::\s*"?(?:pg_catalog\.)?\w+"?(?:\s+varying|\s+precision|\s+with\s+time\s+zone|\s+without\s+time\s+zone)*(?:\s*\(\s*\d+(?:\s*,\s*\d+)*\s*\))?(?:\s*\[\s*\])*`)

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
}

// normalizeDefaultExpr — pg_get_expr canonical-form alignment: strip ::<type>
// casts and redundant outer parens, collapse whitespace — strictly outside
// single-quoted literals. nil input = no default.
func normalizeDefaultExpr(expr any) any {
	s0, ok := expr.(string)
	if !ok {
		return nil
	}
	src := strings.TrimSpace(s0)
	var out strings.Builder
	i := 0
	inQ := false
	for i < len(src) {
		ch := src[i]
		if inQ {
			out.WriteByte(ch)
			if ch == '\'' && i+1 < len(src) && src[i+1] == '\'' {
				out.WriteByte('\'')
				i++
			} else if ch == '\'' {
				inQ = false
			}
			i++
			continue
		}
		if ch == '\'' {
			inQ = true
			out.WriteByte(ch)
			i++
			continue
		}
		if ch == ':' && i+1 < len(src) && src[i+1] == ':' {
			if m := castRe.FindString(src[i:]); m != "" {
				i += len(m)
				continue
			}
		}
		if isSpaceByte(ch) {
			s := out.String()
			if len(s) > 0 && !strings.HasSuffix(s, " ") {
				out.WriteByte(' ')
			}
			i++
			for i < len(src) && isSpaceByte(src[i]) {
				i++
			}
			continue
		}
		out.WriteByte(ch)
		i++
	}
	s := strings.TrimSpace(out.String())
	for {
		if !(strings.HasPrefix(s, "(") && strings.HasSuffix(s, ")")) {
			break
		}
		inner := s[1 : len(s)-1]
		depth := 0
		q := false
		balanced := true
		for _, c := range inner {
			if c == '\'' {
				q = !q
			}
			if q {
				continue
			}
			if c == '(' {
				depth++
			} else if c == ')' {
				depth--
				if depth < 0 {
					balanced = false
					break
				}
			}
		}
		if !balanced || depth != 0 {
			break
		}
		s = strings.TrimSpace(inner)
	}
	if s == "" {
		return nil
	}
	return s
}

// ─── rename_heuristics.py ───────────────────────────────────────────────────

var renameMatchRuleLabels = []string{
	"compatible_type_same_ordinal",
	"compatible_type_adjacent_ordinal",
	"compatible_type_ordinal_delta_2",
	"weak_untyped_entity_same_ordinal_same_nullability",
	"weak_untyped_entity_adjacent_ordinal_same_nullability",
	"compatible_type_ordinal_metadata_unavailable",
}

const renameHeuristicAgentInstruction = "renameHeuristicUserReviewRequired is true: ambiguous rename candidates were detected. " +
	"You MUST ask the user which renames (if any) to apply before running suggested ALTER ... " +
	"RENAME COLUMN or generating migrations from likelyRenames."

func ordinalDelta(eMeta, dMeta any) (float64, bool) {
	eo, ok1 := ordinalOf(eMeta)
	do, ok2 := ordinalOf(dMeta)
	if !ok1 || !ok2 {
		return 0, false
	}
	d := eo - do
	if d < 0 {
		d = -d
	}
	return d, true
}

func weakUntypedEntity(eMeta any) bool {
	return strVal(og(eMeta, "typname")) == "" && strVal(og(eMeta, "dataType")) == ""
}

func sameNullability(eMeta, dMeta any) bool {
	en := og(eMeta, "isNullable")
	dn := og(dMeta, "isNullable")
	if en == nil || dn == nil {
		return false
	}
	eb, eok := en.(bool)
	db2, dok := dn.(bool)
	if !eok || !dok {
		return false
	}
	return eb == db2
}

func bothPrimaryKey(eMeta, dMeta any) bool {
	eb, _ := og(eMeta, "isPrimaryKey").(bool)
	db2, _ := og(dMeta, "isPrimaryKey").(bool)
	return eb && db2
}

type renamePairClass struct {
	matchTier int
	reasons   []string
}

func classifyRenamePair(eMeta, dMeta any) *renamePairClass {
	delta, hasDelta := ordinalDelta(eMeta, dMeta)
	typ := typesCompatibleForRename(eMeta, dMeta)
	ct := comparablePgType(eMeta)
	if typ && hasDelta && delta == 0 {
		return &renamePairClass{0, []string{"compatible_type:" + ct, "same_ordinal_position"}}
	}
	if typ && hasDelta && delta == 1 {
		return &renamePairClass{1, []string{"compatible_type:" + ct, "adjacent_ordinal_position"}}
	}
	if typ && hasDelta && delta == 2 {
		return &renamePairClass{2, []string{"compatible_type:" + ct, "ordinal_delta_2"}}
	}
	if !typ && weakUntypedEntity(eMeta) && sameNullability(eMeta, dMeta) && hasDelta && delta == 0 {
		return &renamePairClass{3, []string{"weak_no_entity_type_hint", "same_ordinal_position", "same_nullability"}}
	}
	if !typ && weakUntypedEntity(eMeta) && sameNullability(eMeta, dMeta) && hasDelta && delta == 1 {
		return &renamePairClass{4, []string{"weak_no_entity_type_hint", "adjacent_ordinal_position", "same_nullability"}}
	}
	if typ && !hasDelta {
		return &renamePairClass{5, []string{"compatible_type:" + ct, "ordinal_metadata_unavailable"}}
	}
	return nil
}

func buildOrdinalIndex(onlyNames []string, columns any) map[float64][]string {
	m := map[float64][]string{}
	for _, name := range onlyNames {
		o, ok := ordinalOf(og(columns, name))
		if !ok {
			continue
		}
		m[o] = append(m[o], name)
	}
	return m
}

func collectNamesAtOrds(idx map[float64][]string, ords []float64, allowed map[string]bool) []string {
	out := []string{}
	for _, o := range ords {
		for _, n := range idx[o] {
			if allowed[n] {
				out = append(out, n)
			}
		}
	}
	return out
}

func candidateDatabaseColumnsForEntity(e string, entityColumns, databaseColumns any, databaseOnlySet map[string]bool, dbOrdinalIndex map[float64][]string, databaseOnly []string) []string {
	em := og(entityColumns, e)
	eo, ok := ordinalOf(em)
	out := []string{}
	seen := map[string]bool{}
	if !ok {
		for _, d := range databaseOnly {
			if databaseOnlySet[d] && !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
		return out
	}
	ordWindow := []float64{eo, eo - 1, eo + 1, eo - 2, eo + 2}
	for _, d := range collectNamesAtOrds(dbOrdinalIndex, ordWindow, databaseOnlySet) {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	for _, d := range databaseOnly {
		if !databaseOnlySet[d] {
			continue
		}
		if _, hasOrd := ordinalOf(og(databaseColumns, d)); !hasOrd && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

type tierCandidate struct {
	e, d      string
	matchTier int
	reasons   []string
}

func sortCandidatesInTier(lst []*tierCandidate, entityColumns, databaseColumns any) {
	sort.SliceStable(lst, func(i, j int) bool {
		pki, pkj := 1, 1
		if bothPrimaryKey(og(entityColumns, lst[i].e), og(databaseColumns, lst[i].d)) {
			pki = 0
		}
		if bothPrimaryKey(og(entityColumns, lst[j].e), og(databaseColumns, lst[j].d)) {
			pkj = 0
		}
		if pki != pkj {
			return pki < pkj
		}
		if lst[i].e != lst[j].e {
			return lst[i].e < lst[j].e
		}
		return lst[i].d < lst[j].d
	})
}

func findAmbiguityInTier(tier int, candidates []*tierCandidate) *oo {
	if len(candidates) == 0 {
		return nil
	}
	eDeg := map[string]int{}
	dDeg := map[string]int{}
	for _, p := range candidates {
		eDeg[p.e]++
		dDeg[p.d]++
	}
	compE := []string{}
	compD := []string{}
	for name, n := range eDeg {
		if n > 1 {
			compE = append(compE, name)
		}
	}
	for name, n := range dDeg {
		if n > 1 {
			compD = append(compD, name)
		}
	}
	sort.Strings(compE)
	sort.Strings(compD)
	if len(compE) == 0 && len(compD) == 0 {
		return nil
	}
	pairs := make([]any, 0, len(candidates))
	for _, p := range candidates {
		po := newOo()
		po.set("entityColumn", p.e)
		po.set("databaseColumn", p.d)
		pairs = append(pairs, po)
	}
	sort.SliceStable(pairs, func(i, j int) bool {
		a, b := pairs[i].(*oo), pairs[j].(*oo)
		ae, _ := a.get("entityColumn")
		be, _ := b.get("entityColumn")
		if ae.(string) != be.(string) {
			return ae.(string) < be.(string)
		}
		ad, _ := a.get("databaseColumn")
		bd, _ := b.get("databaseColumn")
		return ad.(string) < bd.(string)
	})
	rule := fmt.Sprintf("tier_%d", tier)
	if tier < len(renameMatchRuleLabels) {
		rule = renameMatchRuleLabels[tier]
	}
	out := newOo()
	out.set("matchTier", float64(tier))
	out.set("matchRule", rule)
	out.set("competingEntityColumns", strsToAny(compE))
	out.set("competingDatabaseColumns", strsToAny(compD))
	out.set("pairs", pairs)
	return out
}

func strsToAny(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}

type renameResult struct {
	likelyRenames      []*oo
	ambiguities        []*oo
	userReviewRequired bool
}

func findLikelyRenames(schema, table string, entityOnly, databaseOnly []string, entityColumns, databaseColumns any) *renameResult {
	databaseOnlySet := map[string]bool{}
	for _, d := range databaseOnly {
		databaseOnlySet[d] = true
	}
	dbOrdinalIndex := buildOrdinalIndex(databaseOnly, databaseColumns)
	maxTier := len(renameMatchRuleLabels) - 1
	buckets := make([][]*tierCandidate, maxTier+1)
	pairSeen := make([]map[string]bool, maxTier+1)
	for i := range buckets {
		buckets[i] = []*tierCandidate{}
		pairSeen[i] = map[string]bool{}
	}
	for _, e := range entityOnly {
		em := og(entityColumns, e)
		toCheck := candidateDatabaseColumnsForEntity(e, entityColumns, databaseColumns, databaseOnlySet, dbOrdinalIndex, databaseOnly)
		for _, d := range toCheck {
			dm := og(databaseColumns, d)
			c := classifyRenamePair(em, dm)
			if c == nil {
				continue
			}
			key := e + "\x00" + d
			if pairSeen[c.matchTier][key] {
				continue
			}
			pairSeen[c.matchTier][key] = true
			buckets[c.matchTier] = append(buckets[c.matchTier], &tierCandidate{e, d, c.matchTier, c.reasons})
		}
	}
	ambiguities := []*oo{}
	for tier := 0; tier <= maxTier; tier++ {
		if amb := findAmbiguityInTier(tier, buckets[tier]); amb != nil {
			ambiguities = append(ambiguities, amb)
		}
	}
	userReviewRequired := len(ambiguities) > 0
	usedE := map[string]bool{}
	usedD := map[string]bool{}
	out := []*oo{}
	fq := `"` + schema + `"."` + table + `"`
	for tier := 0; tier <= maxTier; tier++ {
		lst := buckets[tier]
		sortCandidatesInTier(lst, entityColumns, databaseColumns)
		rule := fmt.Sprintf("tier_%d", tier)
		if tier < len(renameMatchRuleLabels) {
			rule = renameMatchRuleLabels[tier]
		}
		for _, p := range lst {
			if usedE[p.e] || usedD[p.d] {
				continue
			}
			usedE[p.e] = true
			usedD[p.d] = true
			r := newOo()
			r.set("databaseColumn", p.d)
			r.set("entityColumn", p.e)
			r.set("matchTier", float64(p.matchTier))
			r.set("matchRule", rule)
			r.set("reasons", strsToAny(p.reasons))
			r.set("suggestedSql", `ALTER TABLE `+fq+` RENAME COLUMN "`+p.d+`" TO "`+p.e+`";`)
			out = append(out, r)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		ti, _ := out[i].get("matchTier")
		tj, _ := out[j].get("matchTier")
		if ti.(float64) != tj.(float64) {
			return ti.(float64) < tj.(float64)
		}
		ei, _ := out[i].get("entityColumn")
		ej, _ := out[j].get("entityColumn")
		if ei.(string) != ej.(string) {
			return ei.(string) < ej.(string)
		}
		di, _ := out[i].get("databaseColumn")
		dj, _ := out[j].get("databaseColumn")
		return di.(string) < dj.(string)
	})
	return &renameResult{out, ambiguities, userReviewRequired}
}
