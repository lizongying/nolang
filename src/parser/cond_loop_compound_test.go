package parser

import (
	"testing"

	"github.com/lizongying/nolang/lexer"
)

// TestCondLoopCompound guards the r06-compound-while fix: a prefix condition
// loop may spell its condition as a binary chain over parenthesised operands,
// e.g. `(i < 3) && (i >= 0) { i ?= i + 1 }`, which means
// `((i < 3) && (i >= 0)) { i ?= i + 1 }`. Before the fix the parser split this
// into a discarded expression statement plus a bare block that ran once.
func TestCondLoopCompound(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantLoop   bool
		wantLabel  string
		wantCondOp string // expected top-level InfixExpression operator ("" = skip)
		wantWarn   bool   // compound condition missing outer parens
	}{
		{
			name:       "and chain of parenthesised comparisons",
			input:      `i = 0` + "\n" + `(i < 3) && (i >= 0) { i = 1 }`,
			wantLoop:   true,
			wantCondOp: "&&",
			wantWarn:   true,
		},
		{
			name:       "or chain mixed with bare operand",
			input:      `(flag) || (done == false) && other { x = 1 }`,
			wantLoop:   true,
			wantCondOp: "||",
			wantWarn:   true,
		},
		{
			name:       "or chain ending with parenthesised operand",
			input:      `(a) || (b) { x = 1 }`,
			wantLoop:   true,
			wantCondOp: "||",
			wantWarn:   true,
		},
		{
			name:       "unary prefix on right operand",
			input:      `(a) && !b { x = 1 }`,
			wantLoop:   true,
			wantCondOp: "&&",
			wantWarn:   true,
		},
		{
			name:       "postfix call and field on right operand",
			input:      `(a) && obj.ok() && b.c { x = 1 }`,
			wantLoop:   true,
			wantCondOp: "&&",
			wantWarn:   true,
		},
		{
			name:       "labeled compound loop",
			input:      `#1 (i < 3) && (i >= 0) { break #1 }`,
			wantLoop:   true,
			wantLabel:  "1",
			wantCondOp: "&&",
			wantWarn:   true,
		},
		{
			// Canonical spelling: whole condition wrapped in one paren group.
			name:       "canonical outer parens has no warning",
			input:      `(i < 3 && i >= 0) { i = 1 }`,
			wantLoop:   true,
			wantCondOp: "&&",
		},
		{
			// Explicit double parens also has no warning.
			name:       "double outer parens has no warning",
			input:      `((i < 3) && (i >= 0)) { i = 1 }`,
			wantLoop:   true,
			wantCondOp: "&&",
		},
		{
			// `->` still means a one-shot standalone if, not a loop.
			name:     "arrow arm stays single if",
			input:    `(a) && (b) -> { x = 1 }`,
			wantLoop: false,
		},
		{
			// A newline before `{` keeps the bare-block statement spelling.
			name:     "newline before brace is not a loop",
			input:    `(a) && (b)` + "\n" + `{ x = 1 }`,
			wantLoop: false,
		},
		{
			// Existing parameter-list exclusion must stay intact.
			name:     "typed param list stays a function literal",
			input:    `(a i64) { a }`,
			wantLoop: false,
		},
		{
			name:     "comma param list stays a function literal",
			input:    `(a, b) { a }`,
			wantLoop: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l := lexer.New(tt.input)
			p := New(l)
			prog := p.ParseProgram()
			if errs := p.Errors(); len(errs) > 0 {
				t.Fatalf("parse errors: %v", errs)
			}
			warns := p.WarningsByCode(WarnCondLoopParens)
			if (len(warns) > 0) != tt.wantWarn {
				t.Fatalf("wantWarn=%v, got %d warnings: %v", tt.wantWarn, len(warns), warns)
			}
			if len(prog.Statements) == 0 {
				t.Fatalf("expected at least one statement, got 0")
			}
			last := prog.Statements[len(prog.Statements)-1]
			fs, isLoop := last.(*ForStatement)
			if isLoop != tt.wantLoop {
				t.Fatalf("wantLoop=%v, got statement of type %T", tt.wantLoop, last)
			}
			if !isLoop {
				return
			}
			if fs.Label != tt.wantLabel {
				t.Fatalf("expected label %q, got %q", tt.wantLabel, fs.Label)
			}
			if fs.Body == nil {
				t.Fatalf("loop has nil body")
			}
			if tt.wantCondOp != "" {
				infix, ok := fs.Condition.(*InfixExpression)
				if !ok {
					t.Fatalf("expected Condition to be *InfixExpression, got %T", fs.Condition)
				}
				if infix.Operator != tt.wantCondOp {
					t.Fatalf("expected condition operator %q, got %q", tt.wantCondOp, infix.Operator)
				}
			}
		})
	}
}
