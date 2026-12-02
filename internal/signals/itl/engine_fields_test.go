package itl

import (
	"go/ast"
	"go/types"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/tools/go/packages"

	"github.com/llm-d-incubation/llm-d-scaling-manager/internal/domain"
)

// An engine's row of a LeaderWorkerSet group (domain.EngineRows) carries
// only what domain.EngineReading keeps, and what it takes from its group
// (its identity and its request lengths); every
// other field reads zero. The line reads its rows through this package
// (Observe, Admission, the settle), the saturation analyzer's itlRows (the
// per-token reading) and settlerow.Key, and through the ReplicaMetrics
// methods and the functions taking a ReplicaMetrics those call. This test
// reads, from the type-checked sources, every ReplicaMetrics field those
// paths read, and fails when one is neither kept by EngineReading nor taken
// from the group: a field newly read there would otherwise be silently
// zero on every engine's row.

const modulePath = "github.com/llm-d-incubation/llm-d-scaling-manager/"

// engineIdentity is what an engine's row takes from its group
// (EngineReading.rowOf): its identity, and the group's request lengths, its
// mean prompt and output, E[O^2] and prefix-cache hit (RowShape reads them).
var engineIdentity = []string{"PodName", "VariantName", "Namespace", "ModelID", "Ready", "ReadySince",
	"FromWarmPool", "Revision",
	"AvgInputTokens", "AvgOutputTokens", "AvgOutputTokensSquared", "AvgOutputTokensSquaredKnown", "PrefixCacheHitRate"}

// setNonZero sets v, a field of a row, to a value other than its zero, and
// reports whether it knows v's kind.
func setNonZero(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(2)
	case reflect.Float64:
		v.SetFloat(1.5)
	case reflect.Struct:
		if v.Type() != reflect.TypeFor[time.Time]() {
			return false
		}
		v.Set(reflect.ValueOf(time.Unix(1, 0)))
	default:
		return false
	}
	return true
}

func TestEngineRows_CarryEveryFieldTheLineReads(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedSyntax | packages.NeedTypes |
		packages.NeedTypesInfo | packages.NeedImports}
	paths := []string{modulePath + "internal/signals/itl", modulePath + "internal/domain",
		modulePath + "internal/engines/analyzers/saturation", modulePath + "internal/signals/settle/settlerow"}
	pkgs, err := packages.Load(cfg, paths...)
	require.NoError(t, err)
	require.Len(t, pkgs, len(paths))

	rmType := reflect.TypeFor[domain.ReplicaMetrics]()
	isRM := func(t types.Type) bool {
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem()
		}
		n, ok := t.(*types.Named)
		return ok && n.Obj().Name() == rmType.Name() && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == modulePath+"internal/domain"
	}
	// takesRM reports whether a function's parameters include a ReplicaMetrics,
	// a pointer to one or a slice of them.
	takesRM := func(sig *types.Signature) bool {
		for v := range sig.Params().Variables() {
			t := v.Type()
			if s, ok := t.(*types.Slice); ok {
				t = s.Elem()
			}
			if isRM(t) {
				return true
			}
		}
		return false
	}
	type fn struct {
		decl *ast.FuncDecl
		info *types.Info
	}
	// methods is ReplicaMetrics' methods by name, and funcs every package-level
	// function of the loaded packages that takes a ReplicaMetrics, by its
	// types.Func: a call to one is followed.
	methods := map[string]fn{}
	funcs := map[*types.Func]fn{}
	var roots []fn
	found := map[string]bool{}
	for _, p := range pkgs {
		require.Empty(t, p.Errors, "loading %s", p.PkgPath)
		for _, f := range p.Syntax {
			for _, d := range f.Decls {
				fd, ok := d.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				obj, _ := p.TypesInfo.Defs[fd.Name].(*types.Func)
				require.NotNil(t, obj, "precondition: %s has a type", fd.Name.Name)
				sig := obj.Signature()
				if fd.Recv == nil && takesRM(sig) {
					funcs[obj] = fn{fd, p.TypesInfo}
				}
				switch p.PkgPath {
				case modulePath + "internal/signals/itl":
					roots = append(roots, fn{fd, p.TypesInfo})
				case modulePath + "internal/domain":
					if sig.Recv() != nil && isRM(sig.Recv().Type()) {
						methods[fd.Name.Name] = fn{fd, p.TypesInfo}
					}
				case modulePath + "internal/engines/analyzers/saturation":
					if fd.Name.Name == "itlRows" && fd.Recv != nil {
						roots, found["itlRows"] = append(roots, fn{fd, p.TypesInfo}), true
					}
				case modulePath + "internal/signals/settle/settlerow":
					if fd.Name.Name == "Key" && fd.Recv == nil {
						roots, found["Key"] = append(roots, fn{fd, p.TypesInfo}), true
					}
				}
			}
		}
	}
	require.True(t, found["itlRows"], "precondition: saturation's itlRows was found; renamed, name it here")
	require.True(t, found["Key"], "precondition: settlerow.Key was found; renamed, name it here")
	require.GreaterOrEqual(t, len(roots), 30, "precondition: the itl package's functions were found")
	require.Contains(t, methods, "KvUsageForITL", "precondition: the ReplicaMetrics methods were found")

	read := map[string]bool{}
	seen := map[string]bool{}
	followed := map[*types.Func]bool{}
	var walk func(f fn)
	walk = func(f fn) {
		ast.Inspect(f.decl.Body, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				if obj, ok := f.info.Uses[id].(*types.Func); ok {
					if g, ok := funcs[obj]; ok && !followed[obj] {
						followed[obj] = true
						walk(g)
					}
				}
				return true
			}
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			s, ok := f.info.Selections[sel]
			if !ok || !isRM(s.Recv()) {
				return true
			}
			switch s.Kind() {
			case types.FieldVal:
				read[sel.Sel.Name] = true
			case types.MethodVal:
				if m, ok := methods[sel.Sel.Name]; ok && !seen[sel.Sel.Name] {
					seen[sel.Sel.Name] = true
					walk(m)
				}
			}
			return true
		})
	}
	for _, r := range roots {
		walk(r)
	}
	require.Contains(t, read, "AvgITL", "precondition: the walk reads the ITL")

	// The engine's row itself, read through domain.EngineRows: a group row
	// with the fields it lends set, and an engine with every field it keeps
	// set. A field the line reads that is zero there is carried by neither,
	// a field EngineReading keeps that rowOf drops included.
	var group domain.ReplicaMetrics
	gv := reflect.ValueOf(&group).Elem()
	for _, name := range engineIdentity {
		require.True(t, setNonZero(gv.FieldByName(name)), "precondition: the group's %s is set", name)
	}
	var engine domain.EngineReading
	ev := reflect.ValueOf(&engine).Elem()
	for i := range ev.NumField() {
		require.True(t, setNonZero(ev.Field(i)), "precondition: EngineReading.%s is set", ev.Type().Field(i).Name)
	}
	group.GroupEngines = []domain.EngineReading{engine}
	rows := domain.EngineRows([]domain.ReplicaMetrics{group})
	require.Len(t, rows, 1, "precondition: the group reads as its one engine's row")
	row := reflect.ValueOf(rows[0])
	var missing []string
	for name := range read {
		if row.FieldByName(name).IsZero() {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	assert.Empty(t, missing, "ReplicaMetrics fields the line reads that an engine's row does not carry: "+
		"add them to domain.EngineReading (and EngineReadingOf, rowOf), or take them from the group in rowOf "+
		"and name them in engineIdentity")
	t.Logf("the line reads %d ReplicaMetrics fields through %d methods and %d functions", len(read), len(seen), len(followed))
}
