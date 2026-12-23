// Command storagetests prints the internal/storage tests a change can reach.
//
//	storagetests BASE < changed-paths
//
// It prints "all" or the names of the tests, one per line (nothing when no test
// is reached). The answer comes from the code itself: a graph of which
// declaration mentions which, built from the type-checked sources, so no list
// of files is kept by hand. A test is chosen when it reaches a declaration
// whose text differs from the one in the BASE commit; a comment changes
// nothing.
//
// The graph errs on the side of more tests:
//   - a call through an interface counts as a call of every method with that
//     name on every type in reach; packages outside the module may call every
//     method of their exported interfaces that a type in reach satisfies;
//   - TestMain belongs to every test, an init function to every test that
//     reaches a package variable the function may set;
//   - a test that opens files itself is always chosen, for it may read sources;
//   - a path that is not Go (SQL, YAML, go.mod), a removed init function or
//     method that unchanged code may have called, a changed build line and an
//     empty input choose everything.
//
// main runs the whole suite before it publishes, so a wrong omission cannot
// reach a release. Used by .github/workflows/ci.yml.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/printer"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

const target = "./internal/storage"

func main() {
	var paths []string
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		if p := strings.TrimSpace(in.Text()); p != "" {
			paths = append(paths, p)
		}
	}
	root, err := os.Getwd()
	if err == nil && len(os.Args) != 2 {
		err = errors.New("usage: storagetests BASE < changed-paths")
	}
	if err == nil {
		var names []string
		var all string
		if names, all, err = affected(root, os.Args[1], paths); err == nil {
			if all != "" {
				fmt.Fprintln(os.Stderr, "storagetests: everything, because of", all)
				names = []string{"all"}
			}
			for _, n := range names {
				fmt.Println(n)
			}
			return
		}
	}
	fmt.Fprintln(os.Stderr, "storagetests:", err)
	os.Exit(1)
}

// affected picks the tests; all names the reason when no choice is possible.
func affected(root, base string, paths []string) (names []string, all string, err error) {
	if len(paths) == 0 {
		return nil, "an empty change", nil
	}
	changed := map[string]map[string]bool{} // file, then declaration
	removed := map[string]string{}          // declaration, then file
	for _, p := range paths {
		if !reaches(p) {
			continue
		}
		if !strings.HasSuffix(p, ".go") || strings.HasPrefix(p, "scripts/storagetests/") {
			return nil, p, nil
		}
		now, err := os.ReadFile(filepath.Join(root, p))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, "", err
		}
		before, err := atBase(root, base, p)
		if err != nil {
			return nil, "", err
		}
		decls, gone, whole, err := difference(before, now)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", p, err)
		}
		if whole != "" {
			return nil, whole + " in " + p, nil
		}
		changed[p] = decls
		for _, name := range gone {
			removed[name] = p
		}
	}
	if len(changed) == 0 {
		return nil, "", nil
	}
	g, err := load(root)
	if err != nil {
		return nil, "", err
	}
	for name, p := range removed {
		if g.stillNamed(name) {
			return nil, "the removed " + name + " in " + p, nil
		}
	}
	differs := func(o types.Object) bool { return changed[g.file[o]][g.decl[o]] }
	for o := range g.reach(g.always...) {
		if differs(o) {
			return nil, o.Name() + ", which every test runs", nil
		}
	}
	for _, t := range g.tests {
		for o := range g.reach(t) {
			if differs(o) || g.reads[o] {
				names = append(names, t.Name())
				break
			}
		}
	}
	slices.Sort(names)
	return names, "", nil
}

// atBase returns a file as it was in the base commit, nil when it had none.
func atBase(root, base, path string) ([]byte, error) {
	list := exec.Command("git", "ls-tree", "--name-only", base, "--", path)
	list.Dir, list.Stderr = root, os.Stderr
	if out, err := list.Output(); err != nil {
		return nil, fmt.Errorf("git ls-tree: %w", err)
	} else if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	show := exec.Command("git", "show", base+":"+path)
	show.Dir, show.Stderr = root, os.Stderr
	return show.Output()
}

// difference names the declarations that are new or read differently. whole
// says why the file cannot be judged by its declarations.
func difference(before, now []byte) (decls map[string]bool, removed []string, whole string, err error) {
	old, oldBuild, err := declarations(before)
	if err != nil {
		return nil, nil, "", err
	}
	cur, curBuild, err := declarations(now)
	if err != nil {
		return nil, nil, "", err
	}
	if before != nil && now != nil && oldBuild != curBuild {
		return nil, nil, "a changed build line or import", nil
	}
	// A name may now come from another package while the code reads the same.
	if before != nil && now != nil {
		was, is, err := imports(before, now)
		if err != nil {
			return nil, nil, "", err
		}
		gone := slices.DeleteFunc(slices.Clone(was), func(p string) bool { return slices.Contains(is, p) })
		come := slices.DeleteFunc(slices.Clone(is), func(p string) bool { return slices.Contains(was, p) })
		if len(gone) > 0 && len(come) > 0 {
			return nil, nil, "an import in place of another", nil
		}
	}
	decls = map[string]bool{}
	for name, text := range cur {
		if old[name] != text {
			decls[name] = true
		}
	}
	for name := range old {
		if _, kept := cur[name]; !kept {
			removed = append(removed, name)
		}
	}
	return decls, removed, "", nil
}

// declarations returns the text of every declaration without its comments. A
// const, var or type block is one text under each of its names, for the values
// of an iota block depend on their order. build holds what applies to the
// whole file: its constraints, directives and the imports that names hang on.
func declarations(src []byte) (decls map[string]string, build string, err error) {
	decls = map[string]string{}
	if src == nil {
		return decls, "", nil
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil, "", err
	}
	var directives []string
	for _, group := range f.Comments {
		for _, c := range group.List {
			if strings.HasPrefix(c.Text, "//go:") || strings.HasPrefix(c.Text, "// +build") {
				directives = append(directives, c.Text)
			}
		}
	}
	f.Comments = nil
	text := func(n ast.Node) (string, error) {
		var b strings.Builder
		err := printer.Fprint(&b, fset, n)
		return b.String(), err
	}
	for _, spec := range f.Imports {
		if spec.Name != nil {
			directives = append(directives, spec.Name.Name+" "+spec.Path.Value)
		}
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			d.Doc = nil
			t, err := text(d)
			if err != nil {
				return nil, "", err
			}
			decls[funcName(d)] += t // a file may hold several init functions
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			d.Doc = nil
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.ValueSpec:
					n.Doc, n.Comment = nil, nil
				case *ast.TypeSpec:
					n.Doc, n.Comment = nil, nil
				case *ast.Field:
					n.Doc, n.Comment = nil, nil
				}
				return true
			})
			t, err := text(d)
			if err != nil {
				return nil, "", err
			}
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					decls[s.Name.Name] = t
				case *ast.ValueSpec:
					for _, n := range s.Names {
						decls[n.Name] = t
					}
				}
			}
		}
	}
	return decls, strings.Join(directives, "\n"), nil
}

// funcName is Name or Type.Name.
func funcName(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return d.Name.Name
	}
	t := d.Recv.List[0].Type
	for {
		switch x := t.(type) {
		case *ast.StarExpr:
			t = x.X
		case *ast.ParenExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.Ident:
			return x.Name + "." + d.Name.Name
		default:
			return "?." + d.Name.Name
		}
	}
}

// reaches tells whether the storage tests may depend on a path at all, by the
// rule of scripts/classify-test-lanes.sh, which calls this program only for a
// change with such a path. Go files are judged by the graph instead.
func reaches(p string) bool {
	if strings.HasSuffix(p, ".go") && !strings.HasPrefix(p, "scripts/storagetests/") {
		return true
	}
	cmd := exec.Command("sh", "scripts/classify-test-lanes.sh")
	cmd.Stdin = strings.NewReader(p + "\n")
	out, err := cmd.Output()
	return err != nil || !bytes.Contains(out, []byte("storage_shards=false"))
}

type graph struct {
	edges  map[types.Object]map[types.Object]bool
	file   map[types.Object]string // the file of a declaration, from the root
	decl   map[types.Object]string // its name there, a method with its type
	called map[string]bool         // names of interface methods
	reads  map[types.Object]bool   // test code that opens files
	tests  []types.Object
	always []types.Object // what runs with every test
	inits  []types.Object
	sets   map[types.Object][]types.Object // a package variable to the init functions that reach it
}

func (g *graph) reach(roots ...types.Object) map[types.Object]bool {
	seen := map[types.Object]bool{}
	for todo := slices.Clone(roots); len(todo) > 0; {
		o := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[o] {
			continue
		}
		seen[o] = true
		todo = append(todo, g.sets[o]...)
		for next := range g.edges[o] {
			todo = append(todo, next)
		}
	}
	return seen
}

// stillNamed tells whether code that did not change may have used a removed
// declaration. Whoever named it had to change too, unless the name now means
// something else or an interface, maybe one outside the module, called it. Nothing names an init function.
func (g *graph) stillNamed(name string) bool {
	of, method, isMethod := strings.Cut(name, ".")
	if !isMethod {
		return of == "init" || of == "TestMain" || types.Universe.Lookup(of) != nil
	}
	if g.called[method] || ast.IsExported(method) {
		return true
	}
	for _, d := range g.decl {
		if strings.HasSuffix(d, "."+method) {
			return true
		}
	}
	return false
}

func (g *graph) link(from, to types.Object) {
	if g.edges[from] == nil {
		g.edges[from] = map[types.Object]bool{}
	}
	g.edges[from][to] = true
}

type listed struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
	Module                  *struct{ Main bool }
	ImportMap               map[string]string
	Error                   *struct{ Err string }
}

// hiddenMethods are called by packages outside the module through interfaces
// that they declare inside functions, where outside cannot see them.
var hiddenMethods = []string{"Is", "As", "Unwrap", "Timeout", "Temporary"}

func load(root string) (*graph, error) {
	cmd := exec.Command("go", "list", "-e", "-deps", "-test", "-export", "-json=ImportPath,Dir,Export,GoFiles,Module,ImportMap,Error", target)
	cmd.Dir, cmd.Stderr = root, os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	var packages []listed
	export := map[string]string{}
	for d := json.NewDecoder(bytes.NewReader(out)); ; {
		var p listed
		if err := d.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if p.Error != nil {
			return nil, fmt.Errorf("%s: %s", p.ImportPath, p.Error.Err)
		}
		packages = append(packages, p)
		export[p.ImportPath] = p.Export
	}

	g := &graph{sets: map[types.Object][]types.Object{}, edges: map[types.Object]map[types.Object]bool{}, file: map[types.Object]string{}, decl: map[types.Object]string{}, reads: map[types.Object]bool{}}
	g.called = map[string]bool{}
	for _, n := range hiddenMethods {
		g.called[n] = true
	}
	fset := token.NewFileSet()
	compiled := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(export[path]) })
	checked := map[string]*types.Package{}
	methods := map[types.Object][]types.Object{}
	for _, p := range packages { // dependencies come first
		if p.Module == nil || !p.Module.Main || strings.HasSuffix(p.ImportPath, ".test") {
			continue
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, err
			}
			files = append(files, f)
		}
		info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
		conf := types.Config{Importer: importFunc(func(path string) (*types.Package, error) {
			if mapped := p.ImportMap[path]; mapped != "" {
				path = mapped
			}
			if done := checked[path]; done != nil {
				return done, nil
			}
			return compiled.Import(path)
		})}
		path, _, _ := strings.Cut(p.ImportPath, " ")
		pkg, err := conf.Check(path, fset, files, info)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.ImportPath, err)
		}
		checked[p.ImportPath] = pkg
		for _, f := range files {
			name, err := filepath.Rel(root, fset.Position(f.Pos()).Filename)
			if err != nil {
				return nil, err
			}
			g.add(f, filepath.ToSlash(name), info, methods)
		}
	}
	if len(g.tests) == 0 {
		return nil, fmt.Errorf("no tests in %s", target)
	}
	// Whoever holds a type may call these methods without naming them.
	for of, list := range methods {
		for _, m := range list {
			if g.called[m.Name()] {
				g.link(of, m)
			}
		}
	}
	g.linkOutside(checked, methods)
	states := map[types.Object][]types.Object{}
	for _, start := range g.inits {
		own := false
		for o := range g.reach(start) {
			if v, ok := o.(*types.Var); ok && g.file[o] != "" && v.Parent() == v.Pkg().Scope() {
				states[o] = append(states[o], start)
				own = true
			}
		}
		if !own { // it can only act outside the module
			g.always = append(g.always, start)
		}
	}
	g.sets = states
	return g, nil
}

// linkOutside links a type to those of its methods that a package outside the
// module can call: the ones of every exported interface there that it satisfies.
func (g *graph) linkOutside(checked map[string]*types.Package, methods map[types.Object][]types.Object) {
	inside := map[*types.Package]bool{}
	for _, p := range checked {
		inside[p] = true
	}
	var interfaces []*types.Interface
	seen := map[*types.Package]bool{}
	var visit func(*types.Package)
	visit = func(p *types.Package) {
		if seen[p] {
			return
		}
		seen[p] = true
		for _, next := range p.Imports() {
			visit(next)
		}
		if inside[p] {
			return
		}
		for _, name := range p.Scope().Names() {
			o, ok := p.Scope().Lookup(name).(*types.TypeName)
			if !ok || !o.Exported() {
				continue
			}
			if named, ok := o.Type().(*types.Named); ok && named.TypeParams().Len() > 0 {
				continue
			}
			if i, ok := o.Type().Underlying().(*types.Interface); ok && i.NumMethods() > 0 && i.IsMethodSet() {
				interfaces = append(interfaces, i)
			}
		}
	}
	for p := range inside {
		visit(p)
	}
	interfaces = append(interfaces, types.Universe.Lookup("error").Type().Underlying().(*types.Interface))
	for o := range g.file {
		t, ok := o.(*types.TypeName)
		if !ok || types.IsInterface(t.Type()) {
			continue
		}
		if named, ok := t.Type().(*types.Named); ok && named.TypeParams().Len() > 0 {
			for _, m := range methods[o] { // satisfied or not depends on the instance
				g.link(o, m)
			}
			continue
		}
		ptr := types.NewPointer(t.Type())
		set := types.NewMethodSet(ptr)
		if set.Len() == 0 {
			continue
		}
		for _, i := range interfaces {
			if i.NumMethods() > set.Len() || !types.Implements(ptr, i) {
				continue
			}
			for n := range i.NumMethods() {
				if m := set.Lookup(i.Method(n).Pkg(), i.Method(n).Name()); m != nil {
					g.link(o, origin(m.Obj()))
				}
			}
		}
	}
}

// imports lists the paths that each version of a file imports.
func imports(before, now []byte) (was, is []string, err error) {
	for i, src := range [][]byte{before, now} {
		f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.ImportsOnly)
		if err != nil {
			return nil, nil, err
		}
		for _, spec := range f.Imports {
			if i == 0 {
				was = append(was, spec.Path.Value)
			} else {
				is = append(is, spec.Path.Value)
			}
		}
	}
	return was, is, nil
}

// runsCode reports whether the values of a variable call anything: such a
// variable is set up like an init function and may change what others read.
func runsCode(s *ast.ValueSpec, info *types.Info) bool {
	runs := false
	for _, v := range s.Values {
		ast.Inspect(v, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				fun := info.Types[call.Fun]
				runs = runs || !fun.IsType() && !fun.IsBuiltin()
			}
			return !runs
		})
	}
	return runs
}

// add puts the declarations of one file in the graph.
func (g *graph) add(f *ast.File, name string, info *types.Info, methods map[types.Object][]types.Object) {
	isTest := strings.HasSuffix(name, "_test.go")
	declare := func(n ast.Node, names ...*ast.Ident) []types.Object {
		var own []types.Object
		for _, id := range names {
			if o := info.Defs[id]; o != nil {
				own = append(own, o)
				g.file[o], g.decl[o] = name, id.Name
			}
		}
		ast.Inspect(n, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Ident:
				used := origin(info.Uses[n])
				if used == nil || used.Pkg() == nil {
					break
				}
				for _, o := range own {
					g.link(o, used)
					if isTest && opensFiles(used) {
						g.reads[o] = true
					}
				}
			case *ast.InterfaceType:
				for _, m := range n.Methods.List {
					for _, id := range m.Names {
						g.called[id.Name] = true
					}
				}
			}
			return true
		})
		return own
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			o := info.Defs[d.Name]
			if o == nil { // init has no object of its own
				o = types.NewFunc(d.Pos(), nil, d.Name.Name, types.NewSignatureType(nil, nil, nil, nil, nil, false))
				info.Defs[d.Name] = o
			}
			declare(d, d.Name)
			g.decl[o] = funcName(d)
			recv := o.Type().(*types.Signature).Recv()
			switch {
			case recv != nil:
				t := recv.Type()
				if ptr, ok := t.(*types.Pointer); ok {
					t = ptr.Elem()
				}
				if named, ok := t.(*types.Named); ok {
					of := named.Origin().Obj()
					methods[of] = append(methods[of], o)
				}
			case d.Name.Name == "init":
				g.inits = append(g.inits, o)
			case isTest && d.Name.Name == "TestMain":
				g.always = append(g.always, o)
			case isTest && strings.HasPrefix(d.Name.Name, "Test"):
				g.tests = append(g.tests, o)
			}
		case *ast.GenDecl:
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					declare(s, s.Name)
				case *ast.ValueSpec:
					own := declare(s, s.Names...)
					if d.Tok == token.VAR && len(own) > 0 && runsCode(s, info) {
						g.inits = append(g.inits, own[0])
					}
				}
			}
		}
	}
}

func opensFiles(o types.Object) bool {
	switch o.Pkg().Path() {
	case "os":
		return slices.Contains([]string{"ReadFile", "ReadDir", "Open", "OpenFile", "DirFS"}, o.Name())
	case "path/filepath":
		return slices.Contains([]string{"Glob", "Walk", "WalkDir"}, o.Name())
	case "go/parser":
		return true
	}
	return false
}

// origin is the declaration behind an instance of generic code.
func origin(o types.Object) types.Object {
	switch o := o.(type) {
	case nil:
		return nil
	case *types.Func:
		return o.Origin()
	case *types.Var:
		return o.Origin()
	}
	return o
}

type importFunc func(string) (*types.Package, error)

func (f importFunc) Import(path string) (*types.Package, error) { return f(path) }
