package app

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// TestOnlyTheStoreTouchesTheDatabase keeps every query on an exported method of the
// store, where TestNoMethodReachesIntoAnotherOrganisation tries it as another organisation.
// A query made anywhere else, or through an unexported method, is never tried.
func TestOnlyTheStoreTouchesTheDatabase(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var parsed []*ast.File
	// The store's unexported methods, and every other type's, by name: the check below
	// goes by name alone, so a name both use would fail the other type's calls.
	// The core's handle on the database, its scoping to an organisation and its history
	// log are exported from internal/store, but are the store's alone to use.
	private, others := map[string]bool{"DB": true}, map[string]bool{}
	for name := range withinTheStore {
		private[name] = true
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, f)
		for _, decl := range f.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv != nil {
				if !onStore(fn) {
					others[fn.Name.Name] = true
				} else if !fn.Name.IsExported() {
					private[fn.Name.Name] = true
				}
			}
		}
	}
	for name := range private {
		if others[name] {
			t.Errorf("Store.%s shares its name with another type's method, whose calls this test can't tell from the store's: rename one", name)
		}
	}
	for _, f := range parsed {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			// Open and connect make the store, so they reach its database.
			if !ok || fn.Body == nil || onStore(fn) || fn.Recv == nil && (fn.Name.Name == "Open" || fn.Name.Name == "connect" || fn.Name.Name == "connectTraced") {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && private[sel.Sel.Name] {
					t.Errorf("%s: %s reaches the database past the store's exported methods (.%s): give the store one", fset.Position(sel.Pos()), fn.Name.Name, sel.Sel.Name)
				}
				return true
			})
		}
	}
}

// TestOnlyStoresTouchTheDatabaseInsideInternal is the rule above for the packages under
// internal/, where a product's handlers live beside its store: there only the methods of
// a …Store type, and the functions their transactions are handed to, may reach the core.
func TestOnlyStoresTouchTheDatabaseInsideInternal(t *testing.T) {
	t.Parallel()
	// internal/app, this package, has the stricter rule above.
	files, err := filepath.Glob("../*/*.go")
	if err != nil {
		t.Fatal(err)
	}
	reach := map[string]bool{"DB": true}
	for name := range withinTheStore {
		reach[name] = true
	}
	fset := token.NewFileSet()
	for _, name := range files {
		pkg := filepath.Base(filepath.Dir(name))
		if pkg == "app" {
			continue
		}
		// The core itself, and the test fixtures that make databases.
		if strings.HasSuffix(name, "_test.go") || pkg == "store" || pkg == "dbtest" || pkg == "storetest" {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || strings.HasSuffix(receiver(fn), "Store") || handedATransaction(fn) {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && reach[sel.Sel.Name] {
					t.Errorf("%s: %s reaches the database (.%s) outside a store: give the store a method", fset.Position(sel.Pos()), fn.Name.Name, sel.Sel.Name)
				}
				return true
			})
		}
	}
}

// handedATransaction is a function a store method calls with its transaction.
func handedATransaction(fn *ast.FuncDecl) bool {
	for _, p := range fn.Type.Params.List {
		if star, ok := p.Type.(*ast.StarExpr); ok {
			if sel, ok := star.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "DB" {
				return true
			}
		}
	}
	return false
}

// withinTheStore are store methods that take or give back a handle on the database, for
// the store's own code: the core's helpers the areas' queries build on, and one area's
// query that another's calls inside its own transaction now the two are in different
// packages. TestOnlyTheStoreTouchesTheDatabase keeps them out of everything else.
var withinTheStore = map[string]bool{
	"InOrg": true, "Log": true, "LogAs": true,
	"Apply":               true, // runs an area's changes in one transaction, handing each the tx
	"SetDeal":             true, // prospecting writes a contact's deal through it
	"SetContactField":     true, // accepting a suggestion writes the contact in its own transaction
	"SuppressIn":          true, // a bounce, and an agent's address, suppress within their own work
	"Gate":                true, // outreach and research ask suppression who may be mailed
	"Marketable":          true,
	"MintUnsubscribeLink": true, // a campaign's mail carries a link made in its own transaction
	// Research holds back a company it finds, and suggests details, inside its own work.
	"HeldWhenFound": true, "HeldWhenReached": true, "SuggestDetails": true,
	// The search's query text, which agents' searches build on.
	"CompanyMatch": true, "ContactMatch": true,
	// Adding and taking out a member ask seat billing inside their own transaction.
	"AdmitMember": true, "MembersChanged": true,
}

// TestNoStoreMethodHandsOutTheDatabase keeps the rule above from being got round: a
// method that took or gave back a handle on the database would let its caller query.
func TestNoStoreMethodHandsOutTheDatabase(t *testing.T) {
	t.Parallel()
	handle := reflect.TypeFor[*gorm.DB]()
	store := reflect.TypeFor[*Store]()
	for m := range store.Methods() {
		if withinTheStore[m.Name] {
			continue
		}
		for in := range m.Type.Ins() {
			if in == handle {
				t.Errorf("Store.%s takes a *gorm.DB", m.Name)
			}
		}
		for out := range m.Type.Outs() {
			if out == handle {
				t.Errorf("Store.%s gives back a *gorm.DB", m.Name)
			}
		}
	}
}

// reachesNoDatabase are the store's methods that only work on what they are handed.
var reachesNoDatabase = map[string]bool{"Allowed": true, "CompanyMatch": true, "ContactMatch": true}

// TestEveryStoreMethodTakesItsContextFirst keeps a query under its request's or
// worker's ctx, so it is traced as their child and stops when they do. One handed a
// transaction has the ctx the transaction was begun with.
func TestEveryStoreMethodTakesItsContextFirst(t *testing.T) {
	t.Parallel()
	ctx := reflect.TypeFor[context.Context]()
	for m := range reflect.TypeFor[*Store]().Methods() {
		if withinTheStore[m.Name] || reachesNoDatabase[m.Name] {
			continue
		}
		if m.Type.NumIn() < 2 || m.Type.In(1) != ctx {
			t.Errorf("Store.%s doesn't take a context.Context first", m.Name)
		}
	}
}

// TestTheStoreKeepsFilesOfItsOwn keeps an area's queries apart from what the app and
// the API do with them, so the store can be split by area and moved out of main.
func TestTheStoreKeepsFilesOfItsOwn(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		var store, other string
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil {
				continue
			}
			if onStore(fn) {
				store = fn.Name.Name
			} else if r := receiver(fn); r == "App" || r == "apiServer" {
				other = r + "." + fn.Name.Name
			}
		}
		if store != "" && other != "" {
			t.Errorf("%s holds both Store.%s and %s: keep the store's methods in a file of their own, such as <area>_store.go", name, store, other)
		}
	}
}

// storeTypes are Store and the types it embeds: the core and each area's queries.
var storeTypes = func() map[string]bool {
	out := map[string]bool{"Store": true}
	typ := reflect.TypeFor[Store]()
	for f := range typ.Fields() {
		if f.Anonymous {
			t := f.Type
			if t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			out[t.Name()] = true
		}
	}
	return out
}()

func onStore(fn *ast.FuncDecl) bool { return storeTypes[receiver(fn)] }

func receiver(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return ""
	}
	typ := fn.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}
