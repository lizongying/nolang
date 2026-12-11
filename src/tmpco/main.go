package main

import (
	"fmt"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/parser/dump"
)

var cases = []string{
	"f = () {\n    awy {\n        #{timeout = 40}\n        co { print(1) }\n        co worker(2)\n    }\n}\n",
	"f = () {\n    #{timeout = 40}\n    x = 1\n}\n",
	"f = () {\n    #{timeout = 40}\n    #{overflow = wrap}\n    co { print(1) }\n}\n",
}

func main() {
	for i, src := range cases {
		p := parser.New(lexer.New(src))
		p.SkipLowering = true
		prog := p.ParseProgram()
		fmt.Printf("===== CASE %d (errors: %d)\n", i, len(p.Errors()))
		for _, e := range p.Errors() {
			fmt.Println("ERR", e)
		}
		fmt.Print(dump.Dump(prog))
		fmt.Print("\n")
	}
}
