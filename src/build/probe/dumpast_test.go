package probe

import (
	"fmt"
	"testing"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

func TestDumpGuard(t *testing.T) {
	src := "actor.boot() -> return\n"
	p := parser.New(lexer.New(src))
	prog := p.ParseProgram()
	for _, e := range prog.Errors {
		fmt.Println("ERR:", e)
	}
	for i, st := range prog.Statements {
		fmt.Printf("%d: %T %#v\n", i, st, st)
		if es, ok := st.(*parser.ExpressionStatement); ok {
			fmt.Printf("   expr: %T %#v\n", es.Expression, es.Expression)
			if be, ok := es.Expression.(*parser.InfixExpression); ok {
				fmt.Printf("   left: %T %#v\n", be.Left, be.Left)
				if ce, ok := be.Left.(*parser.CallExpression); ok {
					fmt.Printf("   fn: %T %#v\n", ce.Function, ce.Function)
					if de, ok := ce.Function.(*parser.DotExpression); ok {
						fmt.Printf("   recv: %T %#v prop=%q\n", de.Receiver, de.Receiver, de.Property)
					}
				}
				fmt.Printf("   right: %T %#v\n", be.Right, be.Right)
			}
		}
	}
}
