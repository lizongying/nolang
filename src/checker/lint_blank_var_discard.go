package checker

// `_ = expr` is a real statement with one job no other syntax expresses: it
// DISCARDS the result of a side-effecting expression —
// `_ = fs.write-str(..)`, `_ = arr[i]` (the documented out-of-range probe),
// `_ = p.get()`. That shape stays legal.
//
// `_ = x` where `x` is a bare local does nothing at all. Nolang has no
// reference counting: an owned local is released by the memory analysis on
// every exit path, so "dropping the copy" neither frees nor consumes
// anything. Measured: the MIR of `a ?str = fb()` with and without a following
// `_ = a` contains the same OpDrop instructions (src/mir/blank_discard_test.go
// pins the exit-path drop). The statement only ever spoke to the checker's
// option-consumption rule, and that rule is a HINT as of 2026-12-04 — so the
// shape has no remaining job and is removed.
//
// This validator reports every `_ = <bare identifier>` as an error. The fix is
// always "delete the statement": the value is already released at scope exit.

import (
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
)

// BlankVarDiscardTraceID is the stable diagnostic code for `_ = <bare local>`.
const BlankVarDiscardTraceID = "blnkvref"

// ValidateBlankVarDiscard reports `_ = <bare identifier>` statements.
//
// `_ = <call>` / `_ = arr[i]` / `_ = m['k']` / `_ = <arith>` are expressions
// and stay silent; only a bare identifier is a no-op discard.
func ValidateBlankVarDiscard(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult
	var walk func(stmts []parser.Statement)
	walk = func(stmts []parser.Statement) {
		for _, s := range stmts {
			results = append(results, blankVarDiscardOf(program, s)...)
			switch t := s.(type) {
			case *parser.FunctionDefinition:
				if t.Body != nil {
					walk(t.Body.Statements)
				}
			case *parser.ForStatement:
				if t.Body != nil {
					walk(t.Body.Statements)
				}
			case *parser.BlockStatement:
				walk(t.Statements)
			case *parser.BlockMatchStatement:
				if t.Body != nil {
					walk(t.Body.Statements)
				}
			}
		}
	}
	walk(program.Statements)
	return results
}

// blankVarDiscardOf matches the two AST shapes a discard can take:
//
//	LetStatement{Name: "_", Value: <ident>}            (the common shape)
//	MultiAssignStatement{Targets: ["_"], Value: <ident>} (defensive: single
//	                                                     target routed as multi)
func blankVarDiscardOf(program *parser.Program, s parser.Statement) []ValidateResult {
	var (
		stmtLine int
		value    parser.Expression
	)
	switch t := s.(type) {
	case *parser.LetStatement:
		if t.Name == nil || t.Name.Value != "_" {
			return nil
		}
		stmtLine = t.Pos().Line
		value = t.Value
	case *parser.MultiAssignStatement:
		if len(t.Targets) != 1 {
			return nil
		}
		id, ok := t.Targets[0].(*parser.Identifier)
		if !ok || id.Value != "_" {
			return nil
		}
		stmtLine = t.Pos().Line
		value = t.Value
	default:
		return nil
	}
	id, ok := value.(*parser.Identifier)
	if !ok || id.Value == "" || id.Value == "_" {
		return nil
	}
	name := id.Value
	file := ""
	if program.Sem != nil {
		file = program.Sem.SourceFileOf(s)
	}
	return []ValidateResult{{
		Line: stmtLine, Column: id.Pos().Column, EndColumn: id.Pos().Column + len(name),
		File: file,
		Message: i18n.T("blnkvref",
			"`_ = %s` has no effect: `%s` is a local owned by this scope and is released automatically when the scope exits, so an explicit discard neither frees nor consumes anything. Delete this statement. To discard a call result write `_ = f(...)`; to consume an option use `?=` or a match.",
			name, name),
		TraceID: BlankVarDiscardTraceID,
		Fixes: []parser.DiagnosticFix{{
			Description: "delete this statement; the local is released at scope exit",
		}},
	}}
}
