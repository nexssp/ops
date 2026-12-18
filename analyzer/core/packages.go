package core

import (
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
)

type PackageInfo struct {
	ImportPath string
	Domain     string
	Package    string
}

var (
	moduleCache   = make(map[string]PackageInfo)
	moduleCacheMu sync.RWMutex
)

func getPackageInfo(filePath, pkgName string) PackageInfo {
	dir := filepath.Dir(filePath)
	moduleCacheMu.RLock()
	if info, ok := moduleCache[dir]; ok {
		moduleCacheMu.RUnlock()
		return info
	}
	moduleCacheMu.RUnlock()

	domain, importPath := pkgName, filepath.ToSlash(dir)
	curr := dir

	for {
		if data, err := os.ReadFile(filepath.Join(curr, "go.mod")); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				line = strings.TrimSpace(line)
				if strings.HasPrefix(line, "module ") {
					modPath := strings.TrimSpace(strings.TrimPrefix(line, "module"))
					rel, _ := filepath.Rel(curr, dir)
					if rel != "." && rel != "" {
						importPath = modPath + "/" + filepath.ToSlash(rel)
					} else {
						importPath = modPath
					}
					domain = filepath.Base(modPath)
					break
				}
			}
			break
		}
		parent := filepath.Dir(curr)
		if parent == curr || parent == "." {
			break
		}
		curr = parent
	}

	info := PackageInfo{ImportPath: importPath, Domain: domain, Package: pkgName}
	moduleCacheMu.Lock()
	moduleCache[dir] = info
	moduleCacheMu.Unlock()
	return info
}

func findLocalDependencies(baseDir string) ([]string, error) {
	base, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("resolve module directory %q: %w", baseDir, err)
	}
	data, err := os.ReadFile(filepath.Join(base, "go.mod"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read go.mod in %q: %w", base, err)
	}
	module, err := modfile.Parse(filepath.Join(base, "go.mod"), data, nil)
	if err != nil {
		return nil, fmt.Errorf("parse go.mod in %q: %w", base, err)
	}

	seen := map[string]bool{filepath.Clean(base): true}
	dirs := make([]string, 0, len(module.Replace))
	for _, replacement := range module.Replace {
		localPath := replacement.New.Path
		if replacement.New.Version != "" || !(filepath.IsAbs(localPath) || strings.HasPrefix(localPath, ".")) {
			continue
		}
		target := filepath.Clean(filepath.Join(base, filepath.FromSlash(localPath)))
		if seen[target] {
			continue
		}
		info, err := os.Stat(target)
		if err != nil {
			return nil, fmt.Errorf("inspect local module replacement %q from go.mod: %w", replacement.New.Path, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("local module replacement %q from go.mod is not a directory", replacement.New.Path)
		}
		seen[target] = true
		dirs = append(dirs, target)
	}
	return dirs, nil
}

// LocalDependencyRoots returns local replacement directories discovered from
// a root's go.mod, matching the source roots used by AnalyzeGoAll. Use
// LocalDependencyRootsWithError when discovery failures must be reported.
func LocalDependencyRoots(root string) []string {
	roots, _ := findLocalDependencies(root)
	return roots
}

// LocalDependencyRootsWithError returns local replacement directories and
// reports malformed go.mod files or unavailable local replacements.
func LocalDependencyRootsWithError(root string) ([]string, error) {
	return findLocalDependencies(root)
}

func collectFileImports(f *ast.File) map[string]string {
	imports := make(map[string]string)
	for _, imp := range f.Imports {
		path := strings.Trim(imp.Path.Value, "`\"")
		alias := filepath.Base(path)
		if imp.Name != nil {
			alias = imp.Name.Name
		}
		imports[alias] = path
	}
	return imports
}

func parseTypeRef(e ast.Expr, pkgInfo PackageInfo, imports map[string]string) TypeRef {
	if e == nil {
		return TypeRef{}
	}
	switch v := e.(type) {
	case *ast.StarExpr:
		return parseTypeRef(v.X, pkgInfo, imports)
	case *ast.IndexExpr:
		base := parseTypeRef(v.X, pkgInfo, imports)
		base.TypeArgs = []TypeRef{parseTypeRef(v.Index, pkgInfo, imports)}
		return base
	case *ast.IndexListExpr:
		base := parseTypeRef(v.X, pkgInfo, imports)
		base.TypeArgs = make([]TypeRef, len(v.Indices))
		for i, argument := range v.Indices {
			base.TypeArgs[i] = parseTypeRef(argument, pkgInfo, imports)
		}
		return base
	case *ast.Ident:
		if isBasicType(v.Name) {
			return TypeRef{Name: v.Name, Package: pkgInfo.Package, Domain: pkgInfo.Domain}
		}
		return TypeRef{Domain: pkgInfo.Domain, Package: pkgInfo.Package, ImportPath: pkgInfo.ImportPath, Name: v.Name}
	case *ast.SelectorExpr:
		pkgName := exprToString(v.X)
		importPath, domain := "", pkgName
		if imp, ok := imports[pkgName]; ok {
			importPath, domain = imp, filepath.Base(imp)
		}
		return TypeRef{ImportPath: importPath, Domain: domain, Package: pkgName, Name: v.Sel.Name}
	}
	s := exprToString(e)
	idx := strings.LastIndex(s, ".")
	if idx >= 0 {
		return TypeRef{Domain: s[:idx], Package: s[:idx], Name: s[idx+1:]}
	}
	return TypeRef{Name: strings.TrimPrefix(s, "*"), Package: pkgInfo.Package, Domain: pkgInfo.Domain}
}

func isBasicType(name string) bool {
	switch name {
	case "string", "int", "int32", "int64", "bool", "byte", "any", "error", "float32", "float64":
		return true
	}
	return false
}

func isBuildCall(call *ast.CallExpr) bool {
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fun.Sel.Name == "Build"
	case *ast.IndexListExpr:
		if sel, ok := fun.X.(*ast.SelectorExpr); ok {
			return sel.Sel.Name == "Build"
		}
	}
	return false
}

func exprToString(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.BasicLit:
		return v.Value
	case *ast.SelectorExpr:
		return exprToString(v.X) + "." + v.Sel.Name
	case *ast.IndexExpr:
		return exprToString(v.X) + "[" + exprToString(v.Index) + "]"
	case *ast.IndexListExpr:
		var args []string
		for _, argument := range v.Indices {
			args = append(args, exprToString(argument))
		}
		return exprToString(v.X) + "[" + strings.Join(args, ", ") + "]"
	case *ast.StarExpr:
		return "*" + exprToString(v.X)
	case *ast.ArrayType:
		return "[]" + exprToString(v.Elt)
	case *ast.MapType:
		return fmt.Sprintf("map[%s]%s", exprToString(v.Key), exprToString(v.Value))
	case *ast.CallExpr:
		var args []string
		for _, a := range v.Args {
			args = append(args, exprToString(a))
		}
		return fmt.Sprintf("%s(%s)", exprToString(v.Fun), strings.Join(args, ", "))
	case *ast.StructType:
		if v.Fields == nil || len(v.Fields.List) == 0 {
			return "struct{}"
		}
		return "struct{...}"
	}
	return ""
}

func cleanLiteral(s string) string { return strings.Trim(s, "\"`'") }
