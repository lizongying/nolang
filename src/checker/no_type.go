// no_type.go — the `no` type (uninhabited payload) placement rules.
//
// `no` is Nolang's uninhabited type: it has NO values. It is not storage, it is
// a MARKER for an option payload, and it exists so "this slot can only ever be
// nil" is expressible:
//
//	f = () (out i64, r ?no) {
//	    r = nil          ; the only value `?no` can take (err(...) is also legal)
//	    out ?= out + 1
//	}
//
// `?T` means `ok(T) | nil | err`, so `?no` means `nil | err` — a pure "did it
// fail?" channel with no payload. That is narrower than `?bool` on purpose:
// with `?bool` the reset can be written `r = false` OR `r = nil` (two spellings
// for one intent); with `?no` the payload cannot be constructed at all, so
// every author writes the same thing.
//
// The rules enforced here:
//
//  1. A BARE `no` may not appear in a value position — a variable / parameter /
//     result / struct-field / alias declaration. There is nothing to store, so
//     such a declaration could never be initialized. The diagnostic points at
//     `?no` as the meaningful spelling.
//  2. Only `nil` and `err(...)` may be assigned to a `?no` slot. The other
//     option constructor (`ok(...)`) would need a `no` value, which cannot
//     exist. Plain values (`r = false`) are already rejected by the general
//     assignment checker (a plain T never promotes to `?no`), so this pass only
//     covers the shape that checker cannot see — bare `ok(...)` is a
//     syntax-level constructor with no entry in any type table, so its inferred
//     type is "" and the general check is skipped for it.
package checker

import (
	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/ty"
)

// ValidateNoType enforces the `no` type placement rules (see the file header).
func ValidateNoType(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult

	// Pass 1: collect the `no` NamedType nodes that sit DIRECTLY under an
	// option (`?no`). Every other occurrence is a bare `no`.
	//
	// The AST walk is parent-blind, so the exemption is recorded as a node set:
	// when a NullableType is met, its own child is exempted. Doing it this way
	// (instead of hand-walking declaration nodes) keeps `[]?no`, `[str]?no`
	// and `??no` correct for free.
	exempt := map[parser.Node]bool{}
	parser.WalkProgramNodes(program, func(n parser.Node) {
		opt, ok := n.(*parser.NullableType)
		if !ok || opt == nil || opt.Type == nil {
			return
		}
		exempt[opt.Type] = true
	})

	parser.WalkProgramNodes(program, func(n parser.Node) {
		named, ok := n.(*parser.NamedType)
		if !ok || named == nil || named.Value != "no" {
			return
		}
		if exempt[named] {
			return
		}
		pos := named.Pos()
		results = append(results, ValidateResult{
			TraceID: "n0val001",
			Line:    pos.Line,
			Column:  pos.Column,
			Message: i18n.T("n0val001", "'no' is an uninhabited type and cannot be used as a value type: nothing can ever be assigned to it. Write '?no' instead — an option whose only values are nil and err(...)"),
		})
	})

	// Pass 2: `?no` accepts only nil / err(...). A bare `ok(...)` would have to
	// carry a `no` payload.
	//
	// topLevel carries the uninhabited MODULE-level declarations seen so far:
	// a top-level `r ?no` and a later top-level `r = ok(...)` are two separate
	// statements, so a per-statement map would forget the declaration between
	// them. Function-local declarations are registered by the statement walk
	// itself, which is why each top-level statement still gets its own copy —
	// a local `r ?no` inside one function must not leak into another.
	topLevel := map[string]bool{}
	for _, stmt := range program.Statements {
		inherited := map[string]bool{}
		for k := range topLevel {
			inherited[k] = true
		}
		if fd, ok := stmt.(*parser.FunctionDefinition); ok {
			for k := range optionNoTargets(fd) {
				inherited[k] = true
			}
		}
		if ls, ok := stmt.(*parser.LetStatement); ok && ls != nil && ls.Name != nil &&
			ls.Type != nil && ty.Parse(ls.Type.String()).IsUninhabited() {
			topLevel[ls.Name.Value] = true
		}
		results = append(results, noAssignChecks(stmt, inherited)...)
	}

	// Pass 3: an `ok` arm on a `?no` subject is impossible. `?no` = nil | err
	// (there is no payload to unwrap), so `ok -> it` can never match. Left
	// unchecked, the `ok` arm's impossible `no` payload leaks into arm-type
	// unification and surfaces as the misleading `kv3rm9ws` "no vs bool"
	// conflict (the reported repro), or — in statement position — compiles
	// silently. Report it here with a diagnostic that names the valid variants.
	results = append(results, validateNoTypeOkArms(program, noTypeOkArmMatches(program))...)

	return results
}

// noTypeOkArmTraceID is the diagnostic for an `ok` arm on a `?no` subject.
const noTypeOkArmTraceID = "n0val003"

// noTypeOkArmMatches returns the set of matches diagnosed by n0val003 — an
// `ok` arm on a statically `?no` subject. Callers share this set so the
// misleading arm-type conflict (kv3rm9ws) can be suppressed for exactly the
// same matches instead of duplicating the same error with a worse message.
func noTypeOkArmMatches(program *parser.Program) map[*parser.SurfaceMatch]bool {
	out := map[*parser.SurfaceMatch]bool{}
	if program == nil || program.Sem == nil {
		return out
	}
	roots, rootFunc, _, _ := collectSugarMatchRoots(program)
	for _, sm := range roots {
		if sm == nil || sm.Matched == nil || !sugarMatchVariants(sm)["ok"] {
			continue
		}
		if noTypeMatchSubjectIsNoOption(program, sm, rootFunc[sm]) {
			out[sm] = true
		}
	}
	return out
}

// validateNoTypeOkArms reports every match whose subject is statically `?no`
// but which declares an `ok` arm. `?no` has only nil and err states, so the
// payload arm is unreachable; authors must match nil / err (or a bare `->`)
// instead.
//
// Subject typing deliberately mirrors the two paths the checker already uses:
//   - `subjectIsNoOptionExpr` covers a bare `?no` identifier and a direct
//     `?no`-returning call (e.g. `fs.write-str(...): { ok -> ... }`);
//   - an identifier bound to a `?no` call (the reported `result =
//     fs.write-str(...)` shape) is resolved through its initializer, because
//     that binding is inferred rather than declared and is absent from the
//     parser sem table.
//
// When the subject type cannot be proven `?no` the rule stays silent, so a
// real `?T` option is never flagged.
func validateNoTypeOkArms(program *parser.Program, flagged map[*parser.SurfaceMatch]bool) []ValidateResult {
	if program == nil || program.Sem == nil {
		return nil
	}
	roots, _, rootFile, _ := collectSugarMatchRoots(program)
	var results []ValidateResult
	for _, sm := range roots {
		if !flagged[sm] {
			continue
		}
		pos := noTypeOkArmPos(sm)
		results = append(results, ValidateResult{
			TraceID: noTypeOkArmTraceID,
			Line:    pos.Line,
			Column:  pos.Column,
			File:    rootFile[sm],
			Message: "an 'ok' arm can never match a '?no' subject: '?no' has no payload — its only states are nil and err. Remove the 'ok' arm and match nil / err instead",
		})
	}
	return results
}

// noTypeMatchSubjectIsNoOption decides whether a match subject is `?no`,
// combining the sem-table lookup with inferred initializer resolution.
func noTypeMatchSubjectIsNoOption(program *parser.Program, sm *parser.SurfaceMatch, fn string) bool {
	if subjectIsNoOptionExpr(program, sm.Matched, fn) {
		return true
	}
	id, ok := sm.Matched.(*parser.Identifier)
	if !ok || id == nil || program.Sem == nil {
		return false
	}
	// Inferred binding: `result = fs.write-str(...)`. Resolve the initializer's
	// call result the same way argument checks do (calleeResultType), using the
	// visible variable types for receiver resolution.
	vars := make(map[string]string)
	for name, vt := range program.Sem.VarTypes {
		if vt != nil {
			vars[name] = vt.Raw()
		}
	}
	if locals := program.Sem.FuncVarTypes[fn]; locals != nil {
		for name, vt := range locals {
			if vt != nil {
				vars[name] = vt.Raw()
			}
		}
	}
	for _, init := range localInitializers(program)[fn][id.Value] {
		call, isCall := init.Expr.(*parser.CallExpression)
		if !isCall || call == nil {
			continue
		}
		if calleeResultType(call, nil, vars) == "?no" {
			return true
		}
	}
	return false
}

// noTypeOkArmPos returns the position of the first `ok` arm so the diagnostic
// points at the offending arm rather than the match keyword.
func noTypeOkArmPos(sm *parser.SurfaceMatch) lexer.Position {
	for i := range sm.Arms {
		arm := &sm.Arms[i]
		if arm.IsDotVal {
			return arm.Pos
		}
		if ident, ok := arm.Condition.(*parser.Identifier); ok && ident.Value == "ok" {
			return arm.Pos
		}
		for _, pat := range arm.MultiOptionPatterns {
			if pat == "ok" {
				return arm.Pos
			}
		}
	}
	return sm.Pos()
}

// optionNoTargets returns the names declared `?no` in a function's parameter and
// result lists (the out-parameter form the type exists for). Locals are tracked
// by the statement walk itself, so only declarations that live outside the body
// need to be passed in.
func optionNoTargets(fd *parser.FunctionDefinition) map[string]bool {
	targets := map[string]bool{}
	if fd == nil {
		return targets
	}
	for _, r := range fd.Results {
		if r == nil || r.Name == "" || r.Type == nil {
			continue
		}
		if ty.Parse(r.Type.String()).IsUninhabited() {
			targets[r.Name] = true
		}
	}
	for _, p := range fd.Parameters {
		if p == nil || p.Name == "" || p.Type == nil {
			continue
		}
		if ty.Parse(p.Type.String()).IsUninhabited() {
			targets[p.Name] = true
		}
	}
	return targets
}

// noAssignChecks walks one statement tree looking for assignments / declarations
// whose target is an uninhabited slot (`?no`, or a bare `no` that pass 1 already
// reported) and whose value is an `ok(...)` constructor.
func noAssignChecks(stmt parser.Statement, inherited map[string]bool) []ValidateResult {
	if stmt == nil {
		return nil
	}
	var results []ValidateResult
	declared := map[string]bool{}
	for k, v := range inherited {
		declared[k] = v
	}
	// The reflection walker takes a Program; a one-statement program is the
	// documented way to walk a single subtree without hand-writing a visitor
	// that would silently miss node kinds added later.
	parser.WalkProgramNodes(&parser.Program{Statements: []parser.Statement{stmt}}, func(n parser.Node) {
		switch s := n.(type) {
		case *parser.LetStatement:
			if s == nil || s.Name == nil {
				return
			}
			if s.Type != nil && ty.Parse(s.Type.String()).IsUninhabited() {
				declared[s.Name.Value] = true
			}
			if declared[s.Name.Value] && isBareOkConstructor(s.Value) {
				results = append(results, noOkAssignResult(s.Value, s.Name.Value))
			}
		case *parser.AssignExpression:
			if s == nil || s.Value == nil {
				return
			}
			id, ok := s.Left.(*parser.Identifier)
			if !ok || id == nil || !declared[id.Value] {
				return
			}
			if isBareOkConstructor(s.Value) {
				results = append(results, noOkAssignResult(s.Value, id.Value))
			}
		}
	})
	return results
}

// isBareOkConstructor reports whether expr is a bare `ok(...)` call. `ok` is a
// syntax-level option constructor: it appears in no signature table, so the
// general assignment checker infers "" for it and lets `r = ok(false)` through
// a `?no` target.
func isBareOkConstructor(expr parser.Expression) bool {
	call, ok := expr.(*parser.CallExpression)
	if !ok || call == nil {
		return false
	}
	id, ok := call.Function.(*parser.Identifier)
	return ok && id != nil && id.Value == "ok"
}

func noOkAssignResult(value parser.Expression, target string) ValidateResult {
	pos := value.Pos()
	return ValidateResult{
		TraceID: "n0val002",
		Line:    pos.Line,
		Column:  pos.Column,
		Message: i18n.T("n0val002", "cannot assign ok(...) to '%s': '?no' has no payload, so its only values are nil and err(...)", target),
	}
}
