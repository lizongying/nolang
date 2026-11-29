package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func txt(g *parser.CommentGroup) string {
	if g == nil || len(g.List) == 0 {
		return ""
	}
	var parts []string
	for _, c := range g.List {
		parts = append(parts, strings.TrimSpace(c.Text))
	}
	return strings.Join(parts, "|")
}

func main() {
	src, err := os.ReadFile(os.Args[1])
	if err != nil {
		panic(err)
	}
	lx := lexer.New(string(src))
	p := parser.New(lx)
	prog := p.ParseProgram()
	var walk func(sts []parser.Statement, depth int)
	walk = func(sts []parser.Statement, depth int) {
		for _, s := range sts {
			fmt.Printf("%s%T doc=%q cmt=%q\n", strings.Repeat("  ", depth), s,
				txt(getDoc(s)), txt(getCmt(s)))
			switch v := s.(type) {
			case *parser.BlockStatement:
				walk(v.Statements, depth+1)
			case *parser.FunctionDefinition:
				if v.Body != nil {
					walk(v.Body.Statements, depth+1)
				}
			}
		}
	}
	walk(prog.Statements, 0)
}

func getDoc(s parser.Statement) *parser.CommentGroup {
	type gd interface{ GetDoc() *parser.CommentGroup }
	if d, ok := s.(gd); ok {
		return d.GetDoc()
	}
	return nil
}

func getCmt(s parser.Statement) *parser.CommentGroup {
	type gc interface{ GetComment() *parser.CommentGroup }
	if c, ok := s.(gc); ok {
		return c.GetComment()
	}
	return nil
}
