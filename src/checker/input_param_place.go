package checker

// input_param_place.go — place-match 寫入輸入參數的校驗（inparmut 的補集）。
//
// input_param_mut.go 的 walkStmt 只在 BlockMatchStatement 上遞歸臂體，從不看
// match 的主體表達式，所以下面這種「就地寫回」完全逃過檢查：
//
//	f = (a []byte) {
//	    a[0]: {
//	        ok -> it = 1
//	        -> _
//	    }
//	}
//
// 語義上 `a[0]: { ok -> it = 1 }` 就是 `a[0] = 1`（D9 place-write：臂內對 `it`
// 的賦值在降糖時合成 `a[__idx] = __place` 的寫回）。輸入參數是只讀借用，這條
// 寫入必須與 `a[0] ?= 1` 同等對待。
//
// 判據（只認「真的寫」）：
//   - match 主體必須以輸入參數為根（Identifier / IndexExpression / DotExpression
//     鏈）；裸 match（`{ cond -> ... }`，Matched == nil）不算。
//   - 至少一個臂對 `it` 賦值（`it = v` / `it = it + 1` / `it.f = v` /
//     `it, x = ...`）。只讀形態 `ok -> it` 是取值，不報。
//   - 同名局部遮蔽（`a []byte = ...` 的顯式型別重綁，isInPlaceShadow）豁免，
//     與 input_param_mut.go 同口徑。
//
// 為什麼獨立成檔而不是塞進 input_param_mut.go：那份文件的 walkStmt 正在別的
// 工作線上改（helper 副作用摘要），獨立檔避免同檔衝突；兩者共用
// InputParamMutViolation / inputParamMutMessage，診斷形態與 trace id 完全一致。

import (
	"github.com/lizongying/nolang/parser"
)

// ValidateInputParamPlaceMutation 回報「place-match 就地寫入輸入參數」的每一處。
func ValidateInputParamPlaceMutation(program *parser.Program) []InputParamMutViolation {
	if program == nil {
		return nil
	}
	var out []InputParamMutViolation
	for _, st := range program.Statements {
		fd, ok := st.(*parser.FunctionDefinition)
		if !ok || fd == nil || fd.IsMethodDef || fd.Body == nil || isSyntheticPrLiftedFunc(fd) {
			continue
		}
		inputs := map[string]bool{}
		for _, p := range fd.Parameters {
			if p != nil && p.Name != "" && isCompositeParamType(p.Type) {
				inputs[p.Name] = true
			}
		}
		if len(inputs) == 0 {
			continue
		}
		w := &placeWalker{program: program, fd: fd, inputs: inputs, shadow: map[string]bool{}}
		if program.Sem != nil {
			w.file = program.Sem.SourceFileOf(fd)
		}
		w.walkStmts(fd.Body.Statements)
		out = append(out, w.out...)
	}
	return out
}

type placeWalker struct {
	program *parser.Program
	fd      *parser.FunctionDefinition
	inputs  map[string]bool
	shadow  map[string]bool
	file    string
	out     []InputParamMutViolation
}

// walkStmts 走訪一層語句，邊走邊記錄同名局部遮蔽。
func (w *placeWalker) walkStmts(stmts []parser.Statement) {
	for _, st := range stmts {
		if st == nil {
			continue
		}
		if f := w.program.Sem.SourceFileOf(st); f != "" {
			w.file = f
		}
		switch x := st.(type) {
		case *parser.LetStatement:
			// 顯式型別的同名綁定是「本地重新宣告」：後續 place-match 寫的是
			// 新局部，不再穿透到輸入參數。（這種重綁本身由 input_param_mut
			// 的 assign 規則報，屬另一條診斷。）
			if x.Name != nil && w.inputs[x.Name.Value] && x.Type != nil {
				w.shadow[x.Name.Value] = true
			}
			w.walkExpr(x.Value)
		case *parser.MultiAssignStatement:
			w.walkExpr(x.Value)
		case *parser.UnwrapAssignStatement:
			w.walkExpr(x.Value)
		case *parser.ReturnStatement:
			w.walkExpr(x.ReturnValue)
		case *parser.ExpressionStatement:
			w.walkExpr(x.Expression)
		case *parser.BlockStatement:
			w.walkStmts(x.Statements)
		case *parser.BlockMatchStatement:
			if x.Match != nil {
				w.checkMatch(x.Match)
			}
			w.walkStmts(blockMatchChildStatements(x))
		case *parser.ForStatement:
			w.walkStmts([]parser.Statement{x.Init})
			w.walkStmts([]parser.Statement{x.Update})
			if x.Body != nil {
				w.walkStmts(x.Body.Statements)
			}
		}
	}
}

// walkExpr 只下鑽「語句值」語境裡可能出現的 place-match：糖 match 的表達式
// 形態（`v = a[0]: { ok -> it = 1 }`）與分支語句。
func (w *placeWalker) walkExpr(e parser.Expression) {
	switch x := e.(type) {
	case nil:
		return
	case *parser.SurfaceMatch:
		w.checkMatch(x)
	case *parser.IfExpression:
		if x.Consequence != nil {
			w.walkStmts(x.Consequence.Statements)
		}
		if x.Alternative != nil {
			w.walkStmts(x.Alternative.Statements)
		}
	case *parser.GroupedExpression:
		w.walkExpr(x.Expression)
	case *parser.CallExpression:
		for _, a := range x.Arguments {
			w.walkExpr(a)
		}
	}
}

// checkMatch 判斷一次 match 是否把結果就地寫回輸入參數。
func (w *placeWalker) checkMatch(sm *parser.SurfaceMatch) {
	if sm == nil || sm.Matched == nil {
		return
	}
	root, kind := placeRoot(sm.Matched)
	if root == "" || !w.inputs[root] || w.shadow[root] {
		return
	}
	if !matchArmWritesIt(sm) {
		return
	}
	pos := sm.Matched.Pos()
	w.out = append(w.out, InputParamMutViolation{
		Line: pos.Line, Column: pos.Column, File: w.file,
		Function: w.fd.Name, Param: root, Kind: kind, Detail: "place-match",
	})
}

// markSurfaceMatchPlaceAssign 把「place-match 就地寫回」記成對主體 base 的
// 一次賦值。checker.collectAssignedNames 用它，避免「只靠元素/欄位寫填結果
// 參數」的函式被 ValidateUnassignedReturns 誤報 never assigned（i3k422u3）。
// 只在 match 真的寫 `it` 時才記；只讀形態 `x = a[i]: { ok -> it }` 不算賦值。
func markSurfaceMatchPlaceAssign(sm *parser.SurfaceMatch, assigned map[string]bool) {
	if sm == nil || sm.Matched == nil || !matchArmWritesIt(sm) {
		return
	}
	if name := assignTargetBaseName(sm.Matched); name != "" {
		assigned[name] = true
	}
}

// placeRoot 取寫入目標的根標識與寫入類別（index-write / field-write / assign）。
func placeRoot(e parser.Expression) (string, string) {
	switch x := e.(type) {
	case *parser.Identifier:
		return x.Value, "assign"
	case *parser.GroupedExpression:
		return placeRoot(x.Expression)
	case *parser.IndexExpression:
		root, _ := placeRoot(x.Left)
		return root, "index-write"
	case *parser.DotExpression:
		root, kind := placeRoot(x.Receiver)
		if kind == "index-write" {
			return root, kind
		}
		return root, "field-write"
	}
	return "", ""
}

// matchArmWritesIt 回報是否有任何臂對 `it` 賦值（寫回）而不是只讀取值。
func matchArmWritesIt(sm *parser.SurfaceMatch) bool {
	wrote := false
	parser.WalkSurfaceMatchArmBodies(sm, func(stmts []parser.Statement) {
		if wrote {
			return
		}
		wrote = stmtsWriteIt(stmts)
	})
	return wrote
}

func stmtsWriteIt(stmts []parser.Statement) bool {
	for _, st := range stmts {
		switch x := st.(type) {
		case *parser.LetStatement:
			if x.Name != nil && x.Name.Value == "it" {
				return true
			}
			if x.Value != nil && stmtsWriteIt(nestedStmts(x.Value)) {
				return true
			}
		case *parser.MultiAssignStatement:
			for _, t := range x.Targets {
				if id, ok := t.(*parser.Identifier); ok && id.Value == "it" {
					return true
				}
			}
		case *parser.UnwrapAssignStatement:
			if x.Name != nil && x.Name.Value == "it" {
				return true
			}
		case *parser.ExpressionStatement:
			if writesItExpr(x.Expression) {
				return true
			}
		case *parser.BlockStatement:
			if stmtsWriteIt(x.Statements) {
				return true
			}
		}
	}
	return false
}

// nestedStmts 取出分支語句（if / match 的臂體），供 stmtsWriteIt 下鑽。
func nestedStmts(e parser.Expression) []parser.Statement {
	var out []parser.Statement
	switch x := e.(type) {
	case *parser.IfExpression:
		if x.Consequence != nil {
			out = append(out, x.Consequence.Statements...)
		}
		if x.Alternative != nil {
			out = append(out, x.Alternative.Statements...)
		}
	case *parser.SurfaceMatch:
		parser.WalkSurfaceMatchArmBodies(x, func(stmts []parser.Statement) {
			out = append(out, stmts...)
		})
	}
	return out
}

// writesItExpr 判斷表達式語句是否為對 `it`（或其欄位/元素）的賦值。
func writesItExpr(e parser.Expression) bool {
	if as, ok := e.(*parser.AssignExpression); ok {
		root, _ := placeRoot(as.Left)
		return root == "it"
	}
	return false
}
