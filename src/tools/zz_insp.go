//go:build ignore

package main

import (
	"fmt"
	"os"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func txt(g interface{ GetDoc() *parser.CommentGroup }) string { return "" }

func main() {
	data, _ := os.ReadFile(os.Args[1])
	l := lexer.New(string(data))
	p := parser.New(l)
	prog := p.ParseProgram()
	for _, s := range prog.Statements {
		fmt.Printf("%T\n", s)
		if d, ok := s.(interface{ GetDoc() *parser.CommentGroup }); ok {
			g := d.GetDoc()
			if g != nil {
				fmt.Printf("  Doc=%q n=%d\n", g.List[0].Text, len(g.List))
			}
		}
		if c, ok := s.(interface{ GetComment() *parser.CommentGroup }); ok {
			g := c.GetComment()
			if g != nil {
				fmt.Printf("  Comment=%q n=%d\n", g.List[0].Text, len(g.List))
			}
		}
	}
}
