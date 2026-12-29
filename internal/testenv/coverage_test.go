package testenv

import (
	"errors"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Every package with tests needs the guard: which of them reaches the home
// folder changes with each import, and the one that forgets reaches the real one.
func TestEveryPackageWithTestsIsGuarded(t *testing.T) {
	missing, err := unguarded(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range missing {
		t.Errorf("package %s has tests that run without the guard; give it a TestMain: func TestMain(m *testing.M) { os.Exit(testenv.Run(m)) }", pkg)
	}
}

func TestUnguardedNamesThePackagesThatForget(t *testing.T) {
	root := t.TempDir()
	const head = "package p\nimport (\"os\"; \"testing\")\n"
	const test = head + "func TestX(t *testing.T) { _ = os.Args }\n"
	for name, body := range map[string]string{
		"forgets/x_test.go":         test,
		"own/x_test.go":             head + "func TestMain(m *testing.M) { os.Exit(m.Run()) }\n",
		"linuxonly/x_test.go":       test,
		"linuxonly/m_linux_test.go": head + "func TestMain(m *testing.M) { os.Exit(testenv.Run(m)) }\n",
		"runs/x_test.go":            head + "func TestMain(m *testing.M) { os.Exit(testenv.Run(m)) }\n",
		"guards/x_test.go":          head + "func TestMain(m *testing.M) { c, _ := testenv.Guard(); c() }\n",
		"untested/x.go":             "package p\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := unguarded(root)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"forgets", "linuxonly", "own"}; !slices.Equal(got, want) {
		t.Errorf("unguarded = %v, want %v", got, want)
	}
}

// unguarded lists the packages below root whose tests, on Linux or on macOS,
// have no TestMain that calls testenv.Run or testenv.Guard.
func unguarded(root string) ([]string, error) {
	var missing []string
	err := filepath.WalkDir(root, func(dir string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		if dir != root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "testdata") {
			return filepath.SkipDir
		}
		for _, goos := range []string{"linux", "darwin"} {
			ctx := build.Default
			ctx.GOOS = goos
			pkg, err := ctx.ImportDir(dir, 0)
			var none *build.NoGoError
			if errors.As(err, &none) {
				continue
			}
			if err != nil {
				return err
			}
			files := slices.Concat(pkg.TestGoFiles, pkg.XTestGoFiles)
			ok := len(files) == 0
			for _, name := range files {
				file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, 0)
				if err != nil {
					return err
				}
				ok = ok || guardsTests(file)
			}
			if !ok {
				rel, err := filepath.Rel(root, dir)
				if err != nil {
					return err
				}
				missing = append(missing, filepath.ToSlash(rel))
				break
			}
		}
		return nil
	})
	return missing, err
}

func guardsTests(file *ast.File) bool {
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Name.Name != "TestMain" {
			continue
		}
		ast.Inspect(fn, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "testenv" && (sel.Sel.Name == "Run" || sel.Sel.Name == "Guard") {
					found = true
				}
			}
			return true
		})
	}
	return found
}
