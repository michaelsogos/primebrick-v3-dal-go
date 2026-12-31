// navderivation.go — the go port of `deriveEntityNav`, measured byte-exact
// by the nav-derivation surface.
//
// Port of the python mirror `primebrick-v3-sdk-py/src/primebrick_sdk/
// nav_derivation.py` (itself the mirror of `@primebrick/sdk` http/
// derive-entity-nav.ts). Derivation is TOTAL and unconditional: an authored
// leaf is a COSMETIC override carrier only — icon/label/order/default merge
// onto the derived leaf by href, they NEVER suppress the autowire.
//
// HOME NOTE (go-lane ledger): sdk territory in the reference topology —
// lives here provisionally with errormap.go/configloader.go and migrates
// mechanically when sdk-go is born (pure tree logic, zero dal dependencies).
package dal

import (
	"sort"

	core "github.com/michaelsogos/primebrick-v3-core-go/v3"
)

// facetPresentNotNull mirrors the reference `getattr(...) is not None` —
// a present-but-null facet key is absence, never presence.
func facetPresentNotNull(svc *core.OrderedObject, key string) bool {
	v, ok := svc.Get(key)
	return ok && !v.IsNull()
}

// NavDerivationError — the reference plain Error vocabulary.
type NavDerivationError struct{ msg string }

func (e *NavDerivationError) Error() string { return e.msg }

func navDeriveFail(msg string) error { return &NavDerivationError{msg: msg} }

// DerivedNavGroupFactory — the module-namespaced group factory. Only the
// platform may invent structural labels: settings is module-namespaced,
// enumerators/operational_area are shared platform keys, authored custom
// groups follow the `<module>.nav.groups.<id>` convention. Key insertion
// order mirrors the reference literal exactly.
func DerivedNavGroupFactory(moduleNs string) core.NavGroupFactory {
	return func(groupID string, _ []string) *core.OrderedObject {
		group := core.NewOrderedObject()
		group.Set("kind", core.Str("group"))
		group.Set("id", core.Str(groupID))
		switch groupID {
		case "settings":
			group.Set("label_key", core.Str(moduleNs+".settings.nav.label"))
		case "enumerators":
			group.Set("label_key", core.Str("app.nav.enumerators"))
		case "operational_area":
			group.Set("label_key", core.Str("app.nav.groups.operational_area"))
		default:
			group.Set("label_key", core.Str(moduleNs+".nav.groups."+groupID))
		}
		if groupID == "settings" {
			group.Set("icon", core.Str("settings"))
		} else if groupID == "enumerators" {
			group.Set("icon", core.Str("tables-dictionary"))
		}
		group.Set("children", core.Array())
		return group
	}
}

// CosmeticNavMerge — href-identified leaf merge. The DERIVED leaf owns
// structure — id, href, sidebar semantics; the AUTHored leaf contributes
// ONLY cosmetics — label_key/icon/order/default. Insertion order mirrors
// the reference spread: incoming keys first, overrides replace in place or
// append in declaration order.
func CosmeticNavMerge(existing, incoming *core.OrderedObject) *core.OrderedObject {
	merged := core.NewOrderedObject()
	for _, k := range incoming.Keys() {
		v, _ := incoming.Get(k)
		merged.Set(k, v)
	}
	if v, ok := existing.Get("label_key"); ok {
		if s, isStr := v.AsString(); isStr && s != "" {
			merged.Set("label_key", v)
		}
	}
	if v, ok := existing.Get("icon"); ok {
		if s, isStr := v.AsString(); isStr && s != "" {
			merged.Set("icon", v)
		}
	}
	if v, ok := existing.Get("order"); ok && !v.IsNull() {
		merged.Set("order", v)
	}
	if v, ok := existing.Get("default"); ok && !v.IsNull() {
		merged.Set("default", v)
	}
	return merged
}

func navTruthy(v core.Value, present bool) bool {
	if !present || v.IsNull() {
		return false
	}
	if b, isBool := v.AsBool(); isBool {
		return b
	}
	return true
}

func navOrderOf(col *core.OrderedObject) float64 {
	v, ok := col.Get("order")
	if !ok || v.IsNull() {
		return 0
	}
	if f, isNum := v.AsNumber(); isNum {
		return f
	}
	if bi, isBi := v.AsBigInt(); isBi {
		return float64(bi.Int64())
	}
	return 0
}

// createFormFields — the create-form field projection: audit stamps, DB-
// filled keys and read-only materializations are never client-supplied;
// `immutable` IS editable on create so it stays. Ordered by meta order.
func createFormFields(meta *core.OrderedObject) []core.Value {
	colsV, ok := meta.Get("columns")
	if !ok {
		return []core.Value{}
	}
	arr, isArr := colsV.AsArray()
	if !isArr || len(arr) == 0 {
		return []core.Value{}
	}
	uid := ""
	if uv, ok := meta.Get("uid"); ok {
		uid, _ = uv.AsString()
	}
	type editableCol struct {
		key   string
		order float64
		idx   int
	}
	editable := []editableCol{}
	for i, cv := range arr {
		c, isObj := cv.AsObject()
		if !isObj {
			continue
		}
		if v, ok := c.Get("audited"); ok && navTruthy(v, true) {
			continue
		}
		if v, ok := c.Get("managed"); ok && navTruthy(v, true) {
			continue
		}
		if v, ok := c.Get("kind"); ok && navTruthy(v, true) {
			continue
		}
		if v, ok := c.Get("hidden"); ok && navTruthy(v, true) {
			continue
		}
		keyV, ok := c.Get("key")
		if !ok {
			continue
		}
		key, isStr := keyV.AsString()
		if !isStr {
			continue
		}
		if key == uid || key == "version" {
			continue
		}
		editable = append(editable, editableCol{key: key, order: navOrderOf(c), idx: i})
	}
	sort.SliceStable(editable, func(a, b int) bool { return editable[a].order < editable[b].order })
	out := make([]core.Value, len(editable))
	for i, e := range editable {
		f := core.NewOrderedObject()
		f.Set("key", core.Str(e.key))
		out[i] = core.Object(f)
	}
	return out
}

// DeriveEntityNav — the total, unconditional nav derivation. Returns the
// nav document unchanged (same object) when derivation is inert: absent/
// empty nav, empty decls, or missing primary route prefix.
func DeriveEntityNav(decls []core.Value, nav core.Value, moduleCode string, suppressEntities map[string]bool) (core.Value, error) {
	navObj, navIsObj := nav.AsObject()
	if nav.IsNull() || !navIsObj || navObj.Len() == 0 || len(decls) == 0 {
		return nav, nil
	}
	primary := ""
	if rpV, ok := navObj.Get("route_prefixes"); ok {
		if arr, isArr := rpV.AsArray(); isArr && len(arr) > 0 {
			primary, _ = arr[0].AsString()
		}
	}
	if primary == "" {
		return nav, nil
	}
	makeGroup := DerivedNavGroupFactory(moduleCode)
	selfRooted := primary == "/"+moduleCode

	tree := []core.Value{}
	if navV, ok := navObj.Get("nav"); ok {
		if arr, isArr := navV.AsArray(); isArr {
			tree = append(tree, arr...)
		}
	}
	routes := []core.Value{}
	if routesV, ok := navObj.Get("routes"); ok {
		if arr, isArr := routesV.AsArray(); isArr {
			routes = append(routes, arr...)
		}
	}

	operationalPath := func(metaPath []string) []string {
		if len(metaPath) > 0 {
			out := make([]string, len(metaPath))
			copy(out, metaPath)
			return out
		}
		if v, ok := navObj.Get("default_operational_group"); ok {
			if s, isStr := v.AsString(); isStr && s != "" {
				return []string{s}
			}
		}
		if selfRooted {
			return []string{"operational_area"}
		}
		return []string{}
	}

	var upsertErr error
	upsert := func(leaf *core.OrderedObject, groupPath []string) {
		if upsertErr != nil {
			return
		}
		newTree, err := core.UpsertNavLeaf(tree, leaf, groupPath, CosmeticNavMerge, makeGroup)
		if err != nil {
			upsertErr = err
			return
		}
		tree = newTree
	}

	hasRoute := func(href string) bool {
		for _, r := range routes {
			if ro, isObj := r.AsObject(); isObj {
				if rv, ok := ro.Get("route"); ok {
					if s, isStr := rv.AsString(); isStr && s == href {
						return true
					}
				}
			}
		}
		return false
	}

	for _, declV := range decls {
		if upsertErr != nil {
			return core.Value{}, upsertErr
		}
		decl, isObj := declV.AsObject()
		if !isObj {
			continue
		}
		entityName := ""
		if enV, ok := decl.Get("entity_name"); ok {
			entityName, _ = enV.AsString()
		}
		if navF, ok := decl.Get("nav"); ok {
			if b, isBool := navF.AsBool(); isBool && !b {
				continue
			}
		}
		if suppressEntities[entityName] {
			continue
		}
		svcV, svcOk := decl.Get("service")
		var svc *core.OrderedObject
		if svcOk {
			svc, _ = svcV.AsObject()
		}
		if svc != nil && facetPresentNotNull(svc, "relation_facet") {
			continue
		}
		table := ""
		if svc != nil {
			if tnV, ok := svc.Get("table_name"); ok {
				table, _ = tnV.AsString()
			}
		}
		if table == "" {
			return core.Value{}, navDeriveFail("deriveEntityNav: entity \"" + entityName + "\" exposes no service.tableName — " +
				"the nav derivation builds leaf paths from it. Expose the getter (dal-pg DomainService does) " +
				"or opt out explicitly with nav:false on the decl")
		}
		isDict := svc != nil && facetPresentNotNull(svc, "dict_facet")
		var meta *core.OrderedObject
		if metaV, ok := decl.Get("meta"); ok {
			meta, _ = metaV.AsObject()
		}
		if meta == nil {
			meta = core.NewOrderedObject()
		}
		metaGroupPath := []string{}
		if navM, ok := meta.Get("navigation"); ok {
			if navObj2, isObj := navM.AsObject(); isObj {
				if gpV, ok := navObj2.Get("group_path"); ok {
					if arr, isArr := gpV.AsArray(); isArr {
						for _, seg := range arr {
							if s, isStr := seg.AsString(); isStr {
								metaGroupPath = append(metaGroupPath, s)
							}
						}
					}
				}
			}
		}
		labelKey := moduleCode + "." + table + ".nav"

		if isDict {
			settingsPrefix := primary + "/settings"
			href := ""
			if svc != nil {
				if rcV, ok := svc.Get("reason_companion_facet"); ok {
					if rc, isObj := rcV.AsObject(); isObj {
						kindLeaf := "reason_graphs"
						if kv, ok := rc.Get("kind"); ok {
							if ks, isStr := kv.AsString(); isStr && ks == "vocab" {
								kindLeaf = "reasons"
							}
						}
						ownerTable, _ := rc.Get("owner_table")
						parentField, _ := rc.Get("parent_field")
						otS, _ := ownerTable.AsString()
						pfS, _ := parentField.AsString()
						href = settingsPrefix + "/" + otS + "/" + pfS + "/" + kindLeaf
					}
				}
			}
			if href == "" {
				href = settingsPrefix + "/" + table
			}
			leaf := core.NewOrderedObject()
			leaf.Set("id", core.Str(table))
			leaf.Set("label_key", core.Str(labelKey))
			leaf.Set("href", core.Str(href))
			gp := metaGroupPath
			if len(gp) == 0 {
				gp = []string{"settings", "enumerators"}
			}
			upsert(leaf, gp)
			if upsertErr != nil {
				return core.Value{}, upsertErr
			}
			if !hasRoute(href) {
				route := core.NewOrderedObject()
				route.Set("route", core.Str(href))
				route.Set("kind", core.Str("dict"))
				route.Set("entity", core.Str(entityName))
				route.Set("label_key", core.Str(labelKey))
				routes = append(routes, core.Object(route))
			}
			continue
		}

		var perms *core.OrderedObject
		if pv, ok := decl.Get("permissions"); ok {
			perms, _ = pv.AsObject()
		}
		listPerm := false
		if perms != nil {
			if lv, ok := perms.Get("list"); ok {
				listPerm = navTruthy(lv, true)
			}
		}
		if !listPerm {
			continue
		}
		listHref := primary + "/" + table
		placement := operationalPath(metaGroupPath)
		leaf := core.NewOrderedObject()
		leaf.Set("id", core.Str(table))
		leaf.Set("label_key", core.Str(labelKey))
		leaf.Set("href", core.Str(listHref))
		upsert(leaf, placement)
		if upsertErr != nil {
			return core.Value{}, upsertErr
		}
		createPerm := false
		if perms != nil {
			if cv, ok := perms.Get("create"); ok {
				createPerm = navTruthy(cv, true)
			}
		}
		createHref := listHref + "/create"
		if createPerm {
			createLeaf := core.NewOrderedObject()
			createLeaf.Set("id", core.Str(table+"-create"))
			createLeaf.Set("label_key", core.Str(moduleCode+"."+table+".nav.create"))
			createLeaf.Set("href", core.Str(createHref))
			createLeaf.Set("sidebar", core.Bool(false))
			upsert(createLeaf, placement)
			if upsertErr != nil {
				return core.Value{}, upsertErr
			}
		}
		if !hasRoute(listHref) {
			route := core.NewOrderedObject()
			route.Set("route", core.Str(listHref))
			route.Set("kind", core.Str("list"))
			route.Set("entity", core.Str(entityName))
			route.Set("label_key", core.Str(labelKey))
			routes = append(routes, core.Object(route))
		}
		if createPerm {
			if !hasRoute(createHref) {
				route := core.NewOrderedObject()
				route.Set("route", core.Str(createHref))
				route.Set("kind", core.Str("create"))
				route.Set("entity", core.Str(entityName))
				route.Set("label_key", core.Str(moduleCode+"."+table+".nav.create"))
				pageProps := core.NewOrderedObject()
				form := core.NewOrderedObject()
				form.Set("fields", core.Array(createFormFields(meta)...))
				pageProps.Set("form", core.Object(form))
				route.Set("page_props", core.Object(pageProps))
				routes = append(routes, core.Object(route))
			}
		}
	}
	if upsertErr != nil {
		return core.Value{}, upsertErr
	}

	result := core.NewOrderedObject()
	for _, k := range navObj.Keys() {
		v, _ := navObj.Get(k)
		result.Set(k, v)
	}
	result.Set("nav", core.Array(tree...))
	result.Set("routes", core.Array(routes...))
	return core.Object(result), nil
}
