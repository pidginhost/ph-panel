package apiref

import (
	"fmt"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Docs reads the Go sources of the module rooted at moduleDir and maps
// each function and method to the first sentence of its doc comment, keyed
// by the name runtime.FuncForPC gives it, such as
// example.com/m/pkg.(*Handler).List.
func Docs(moduleDir string) (map[string]string, error) {
	module, err := modulePath(moduleDir)
	if err != nil {
		return nil, err
	}
	docs := make(map[string]string)
	var synopsis doc.Package
	err = filepath.WalkDir(moduleDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != moduleDir && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules" || d.Name() == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(moduleDir, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkgPath := module
		if rel != "." {
			pkgPath += "/" + filepath.ToSlash(rel)
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parsing %s: %w", path, err)
		}
		if file.Name.Name == "main" {
			pkgPath = file.Name.Name
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Doc == nil {
				continue
			}
			if summary := summarize(synopsis.Synopsis(fn.Doc.Text()), fn.Name.Name); summary != "" {
				docs[pkgPath+"."+qualifiedName(fn)] = bookPunctuation.Replace(summary)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading doc comments: %w", err)
	}
	return docs, nil
}

func modulePath(moduleDir string) (string, error) {
	data, err := fs.ReadFile(os.DirFS(moduleDir), "go.mod")
	if err != nil {
		return "", fmt.Errorf("reading module path: %w", err)
	}
	for line := range strings.Lines(string(data)) {
		if module, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(module), nil
		}
	}
	return "", fmt.Errorf("%s: no module line", filepath.Join(moduleDir, "go.mod"))
}

// qualifiedName spells a declaration the way runtime.FuncForPC does:
// F, T.M or (*T).M.
func qualifiedName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	typ := fn.Recv.List[0].Type
	pointer := false
	if star, ok := typ.(*ast.StarExpr); ok {
		pointer, typ = true, star.X
	}
	switch t := typ.(type) {
	case *ast.IndexExpr:
		typ = t.X
	case *ast.IndexListExpr:
		typ = t.X
	}
	ident, ok := typ.(*ast.Ident)
	if !ok {
		return fn.Name.Name
	}
	if pointer {
		return "(*" + ident.Name + ")." + fn.Name.Name
	}
	return ident.Name + "." + fn.Name.Name
}

// Older Go comments use punctuation outside the book's ASCII style.
var bookPunctuation = strings.NewReplacer("\u2014", "--", "\u2013", "-", "\u2192", "to", "\u2194", "/")

// summarize drops the leading declaration name Go doc comments start with,
// so "ListPlans returns plans." reads "Returns plans.".
func summarize(sentence, name string) string {
	rest, ok := strings.CutPrefix(sentence, name)
	if !ok || rest != "" && !strings.HasPrefix(rest, " ") {
		return sentence
	}
	rest = strings.TrimLeft(rest, " -:—–")
	r, size := utf8.DecodeRuneInString(rest)
	if size == 0 {
		return ""
	}
	return string(unicode.ToUpper(r)) + rest[size:]
}
