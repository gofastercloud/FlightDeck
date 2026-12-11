package repomap

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"sort"
	"strings"
)

func extractGoFile(absPath, relPath string) (FileMap, error) {
	src, err := readFileBounded(absPath, maxRepomapFileBytes)
	if err != nil {
		return FileMap{}, err
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, relPath, src, parser.SkipObjectResolution)
	if err != nil {
		return FileMap{}, err
	}

	fm := FileMap{
		Path:     relPath,
		Language: "go",
		Package:  file.Name.Name,
	}

	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.GenDecl:
			extractGoGenDecl(fset, d, &fm.Symbols)
		case *ast.FuncDecl:
			if sym, ok := extractGoFuncDecl(fset, d); ok {
				fm.Symbols = append(fm.Symbols, sym)
			}
		}
	}

	return fm, nil
}

func extractGoGenDecl(fset *token.FileSet, d *ast.GenDecl, out *[]Symbol) {
	switch d.Tok {
	case token.TYPE:
		for _, spec := range d.Specs {
			ts, ok := spec.(*ast.TypeSpec)
			if !ok || !ast.IsExported(ts.Name.Name) {
				continue
			}
			line := fset.Position(ts.Pos()).Line
			typeParams := formatTypeParams(fset, ts.TypeParams)

			switch t := ts.Type.(type) {
			case *ast.InterfaceType:
				sig := formatGoInterface(fset, ts.Name.Name, typeParams, t)
				*out = append(*out, Symbol{
					Kind:      KindInterface,
					Name:      ts.Name.Name,
					Signature: sig,
					Line:      line,
				})
			case *ast.StructType:
				sig := formatGoStruct(fset, ts.Name.Name, typeParams, t)
				*out = append(*out, Symbol{
					Kind:      KindStruct,
					Name:      ts.Name.Name,
					Signature: sig,
					Line:      line,
				})
			default:
				assign := " "
				if ts.Assign.IsValid() {
					assign = " = "
				}
				sig := fmt.Sprintf("type %s%s%s%s", ts.Name.Name, typeParams, assign, formatNodeCompact(fset, ts.Type))
				*out = append(*out, Symbol{
					Kind:      KindType,
					Name:      ts.Name.Name,
					Signature: sig,
					Line:      line,
				})
			}
		}
	case token.CONST, token.VAR:
		kind := KindConst
		kw := "const"
		if d.Tok == token.VAR {
			kind = KindVar
			kw = "var"
		}
		for _, spec := range d.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			typeStr := ""
			if vs.Type != nil {
				typeStr = " " + formatNodeCompact(fset, vs.Type)
			}
			for _, ident := range vs.Names {
				if !ast.IsExported(ident.Name) {
					continue
				}
				*out = append(*out, Symbol{
					Kind:      kind,
					Name:      ident.Name,
					Signature: fmt.Sprintf("%s %s%s", kw, ident.Name, typeStr),
					Line:      fset.Position(ident.Pos()).Line,
				})
			}
		}
	}
}

func formatGoInterface(fset *token.FileSet, name, typeParams string, iface *ast.InterfaceType) string {
	if iface.Methods == nil || len(iface.Methods.List) == 0 {
		return fmt.Sprintf("type %s%s interface{}", name, typeParams)
	}
	var methods []string
	for _, field := range iface.Methods.List {
		if len(field.Names) == 0 {
			methods = append(methods, formatNodeCompact(fset, field.Type))
			continue
		}
		ft, ok := field.Type.(*ast.FuncType)
		for _, n := range field.Names {
			if ok {
				methods = append(methods, n.Name+formatFuncSignatureOnly(fset, ft))
			} else {
				methods = append(methods, n.Name+" "+formatNodeCompact(fset, field.Type))
			}
		}
	}
	sort.Strings(methods)
	const maxShown = 6
	if len(methods) > maxShown {
		extra := len(methods) - maxShown
		methods = append(methods[:maxShown], fmt.Sprintf("+%d more", extra))
	}
	return fmt.Sprintf("type %s%s interface { %s }", name, typeParams, strings.Join(methods, "; "))
}

func formatGoStruct(fset *token.FileSet, name, typeParams string, st *ast.StructType) string {
	if st.Fields == nil || len(st.Fields.List) == 0 {
		return fmt.Sprintf("type %s%s struct{}", name, typeParams)
	}
	var fields []string
	for _, field := range st.Fields.List {
		typeStr := formatNodeCompact(fset, field.Type)
		if len(field.Names) == 0 {
			// Embedded field: include if exported.
			base := strings.TrimPrefix(typeStr, "*")
			if dot := strings.LastIndex(base, "."); dot >= 0 {
				base = base[dot+1:]
			}
			if ast.IsExported(base) {
				fields = append(fields, typeStr)
			}
			continue
		}
		for _, n := range field.Names {
			if ast.IsExported(n.Name) {
				fields = append(fields, n.Name+" "+typeStr)
			}
		}
	}
	if len(fields) == 0 {
		return fmt.Sprintf("type %s%s struct", name, typeParams)
	}
	const maxShown = 6
	if len(fields) > maxShown {
		extra := len(fields) - maxShown
		fields = append(fields[:maxShown], fmt.Sprintf("+%d more", extra))
	}
	return fmt.Sprintf("type %s%s struct { %s }", name, typeParams, strings.Join(fields, "; "))
}

func extractGoFuncDecl(fset *token.FileSet, fn *ast.FuncDecl) (Symbol, bool) {
	if fn.Name == nil || !ast.IsExported(fn.Name.Name) {
		return Symbol{}, false
	}
	line := fset.Position(fn.Pos()).Line
	sigRest := formatFuncSignatureOnly(fset, fn.Type)
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		recvStr := formatFieldListCompact(fset, fn.Recv)
		return Symbol{
			Kind:      KindMethod,
			Name:      fn.Name.Name,
			Receiver:  recvStr,
			Signature: fmt.Sprintf("func (%s) %s%s", recvStr, fn.Name.Name, sigRest),
			Line:      line,
		}, true
	}
	return Symbol{
		Kind:      KindFunc,
		Name:      fn.Name.Name,
		Signature: fmt.Sprintf("func %s%s", fn.Name.Name, sigRest),
		Line:      line,
	}, true
}

func formatTypeParams(fset *token.FileSet, tp *ast.FieldList) string {
	if tp == nil || len(tp.List) == 0 {
		return ""
	}
	return "[" + formatFieldListCompact(fset, tp) + "]"
}

func formatFuncSignatureOnly(fset *token.FileSet, ft *ast.FuncType) string {
	if ft == nil {
		return "()"
	}
	tp := formatTypeParams(fset, ft.TypeParams)
	params := formatFieldListCompact(fset, ft.Params)
	results := formatResultsCompact(fset, ft.Results)
	if results == "" {
		return fmt.Sprintf("%s(%s)", tp, params)
	}
	return fmt.Sprintf("%s(%s) %s", tp, params, results)
}

func formatFieldListCompact(fset *token.FileSet, fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 {
		return ""
	}
	var parts []string
	for _, f := range fl.List {
		typeStr := formatNodeCompact(fset, f.Type)
		if len(f.Names) == 0 {
			parts = append(parts, typeStr)
			continue
		}
		var names []string
		for _, n := range f.Names {
			names = append(names, n.Name)
		}
		parts = append(parts, strings.Join(names, ", ")+" "+typeStr)
	}
	return strings.Join(parts, ", ")
}

func formatResultsCompact(fset *token.FileSet, fl *ast.FieldList) string {
	if fl == nil || len(fl.List) == 0 {
		return ""
	}
	if len(fl.List) == 1 && len(fl.List[0].Names) == 0 {
		return formatNodeCompact(fset, fl.List[0].Type)
	}
	return "(" + formatFieldListCompact(fset, fl) + ")"
}

func formatNodeCompact(fset *token.FileSet, node any) string {
	if node == nil {
		return ""
	}
	var buf bytes.Buffer
	if err := format.Node(&buf, fset, node); err != nil {
		return ""
	}
	fields := strings.Fields(buf.String())
	return strings.Join(fields, " ")
}
