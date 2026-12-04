package checker

// input_param_mut.go — 輸入參數唯讀校驗（NOLANG-OWNERSHIP-MODEL / syntax.md 的
// 「輸入參數唯讀，複合類型傳唯讀引用；禁止在函數體內寫入輸入參數及其子欄位」）。
//
// 這是 self_mut.go 的普通函數對應版本：self_mut 管方法接收者必須宣告 (self)，
// 本檔管普通函數的輸入參數不得被寫入。要原地修改容器，正確形態是把容器放到
// 輸出參數位置 `(src []T) (v ?[]T)` 並用就地構造，或寫成宣告 (self) 的方法。
//
// 「寫入輸入參數」包含：
//   - 索引寫：`v[i] ?= x`、`v[i] = x`、place-match `v[i]: { ok -> it = x }`
//   - 可變方法：`v.push(x)`、`v.fill(b)`、宣告 (self) 的方法呼叫
//   - 整體賦值：`v = expr`（重新綁定輸入參數名）
//   - 欄位寫：`v.field = expr`（輸入參數的子欄位）
//
// 豁免（不報）：
//   - 輸出參數/結果槽的同名寫入
//   - 方法接收者 self（由 self_mut.go 管）
//   - 局部遮蔽：同名綁定是函數體內新宣告（IsArmBinding / 明確型別註解的 KLet）
//   - 只讀用法：`v.len()`、`x = v[i]`（`?=` 的 RHS）、傳參 `f(v)`

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

const inputParamMutTraceID = "inparmut"

// InputParamMutViolation 描述一處「寫入輸入參數」。
type InputParamMutViolation struct {
	Line, Column int
	File         string
	Function     string
	Param        string
	Kind         string // index-write / mutable-call / assign / field-write
	Detail       string
}

// builtinMutatingMethods 是無需 .no 定義的內建可變方法。
// str/txt/vec 上這些方法會原地修改接收者（push 增長、fill 改位元組）。
var builtinMutatingMethods = map[string]bool{
	"push": true, "push-str": true, "push-txt": true,
	"fill": true, "fill-range": true,
}

// isMutatingMethodName 判斷呼叫的方法是否會原地修改接收者。
// 內建集合 + 程式內所有宣告 (self) 的方法（mutable 由呼叫方傳入）。
func isMutatingMethodName(name string, mutable map[string]bool) bool {
	if name == "" {
		return false
	}
	if builtinMutatingMethods[name] {
		return true
	}
	// 去掉接收者型別前綴（[]i64.push / str.fill / a.b.truncate → truncate）
	bare := name
	if i := strings.LastIndex(bare, "."); i >= 0 {
		bare = bare[i+1:]
	}
	if builtinMutatingMethods[bare] {
		return true
	}
	return isMutableMethodCall(mutable, name)
}

// paramRootIdent 回傳以容器參數為根的表達式標識名；只認 Identifier /
// DotExpression / IndexExpression / GroupedExpression 的讀取鏈，遇到呼叫或
// 運算就回 ""（那是值語境，不是寫入目標）。
func paramRootIdent(e parser.Expression) string {
	if e == nil {
		return ""
	}
	switch x := e.(type) {
	case *parser.Identifier:
		return x.Value
	case *parser.DotExpression:
		return paramRootIdent(x.Receiver)
	case *parser.IndexExpression:
		return paramRootIdent(x.Left)
	case *parser.GroupedExpression:
		return paramRootIdent(x.Expression)
	}
	return ""
}

// ValidateInputParamMutation 回傳所有「函數體寫入輸入參數」的違規。
// 與 ValidateSelfMutation 一樣只依賴 parser/lexer/i18n，可被 vet 與 fmt 共用。
func ValidateInputParamMutation(program *parser.Program) []InputParamMutViolation {
	var results []InputParamMutViolation
	if program == nil {
		return results
	}
	mutable := collectMutableMethods(program)

	var walkExpr func(e parser.Expression, inputs map[string]bool, fd *parser.FunctionDefinition, file string)
	var walkBlock func(b *parser.BlockStatement, inputs map[string]bool, fd *parser.FunctionDefinition, file string)
	var walkStmt func(stmts []parser.Statement, inputs map[string]bool, fd *parser.FunctionDefinition, file string)

	report := func(tok lexer.Token, fd *parser.FunctionDefinition, file, name, kind, detail string) {
		results = append(results, InputParamMutViolation{
			Line: tok.Line, Column: tok.Column, File: file,
			Function: fd.Name, Param: name, Kind: kind, Detail: detail,
		})
	}

	// checkWriteTarget 報告「把值寫到以輸入參數為根的目標」。
	checkWriteTarget := func(target parser.Expression, tok lexer.Token, inputs map[string]bool,
		fd *parser.FunctionDefinition, file string) {
		name := paramRootIdent(target)
		if name == "" || !inputs[name] {
			return
		}
		kind, detail := "assign", name
		switch target.(type) {
		case *parser.IndexExpression:
			kind = "index-write"
		case *parser.DotExpression:
			kind = "field-write"
		}
		report(tok, fd, file, name, kind, detail)
	}

	walkExpr = func(e parser.Expression, inputs map[string]bool, fd *parser.FunctionDefinition, file string) {
		if e == nil {
			return
		}
		if rv := reflect.ValueOf(e); rv.Kind() == reflect.Ptr && rv.IsNil() {
			return
		}
		switch x := e.(type) {
		case *parser.AssignExpression:
			checkWriteTarget(x.Left, x.Token, inputs, fd, file)
			walkExpr(x.Value, inputs, fd, file)
		case *parser.CallExpression:
			name := ""
			if d, ok := x.Function.(*parser.DotExpression); ok && d != nil {
				name = d.Property
				// `.push(x)` / `v.push(x)` — receiver 是輸入參數且方法可變
				if d.Receiver != nil && isMutatingMethodName(name, mutable) {
					rn := paramRootIdent(d.Receiver)
					if rn != "" && inputs[rn] {
						report(x.Token, fd, file, rn, "mutable-call", name)
					}
				}
			} else if id, ok := x.Function.(*parser.Identifier); ok && id != nil {
				name = id.Value
				// merged 形態：`[]i64.push(v, x)` / `str.fill(v, b)` — 首參是接收者
				if len(x.Arguments) > 0 && isMutatingMethodName(name, mutable) {
					rn := paramRootIdent(x.Arguments[0])
					if rn != "" && inputs[rn] {
						report(x.Token, fd, file, rn, "mutable-call", name)
					}
				}
			}
			walkExpr(x.Function, inputs, fd, file)
			for _, a := range x.Arguments {
				walkExpr(a, inputs, fd, file)
			}
			for _, a := range x.GenericArgs {
				walkExpr(a, inputs, fd, file)
			}
		case *parser.DotExpression:
			walkExpr(x.Receiver, inputs, fd, file)
		case *parser.InfixExpression:
			walkExpr(x.Left, inputs, fd, file)
			walkExpr(x.Right, inputs, fd, file)
		case *parser.PrefixExpression:
			walkExpr(x.Right, inputs, fd, file)
		case *parser.IndexExpression:
			walkExpr(x.Left, inputs, fd, file)
			walkExpr(x.Index, inputs, fd, file)
		case *parser.ConditionalExpression:
			walkExpr(x.Condition, inputs, fd, file)
			walkExpr(x.Consequence, inputs, fd, file)
			walkExpr(x.Alternative, inputs, fd, file)
		case *parser.CastExpression:
			walkExpr(x.Expr, inputs, fd, file)
		case *parser.ArrayLiteral:
			for _, el := range x.Elements {
				walkExpr(el, inputs, fd, file)
			}
		case *parser.GroupedExpression:
			walkExpr(x.Expression, inputs, fd, file)
		case *parser.IfExpression:
			walkExpr(x.Condition, inputs, fd, file)
			walkBlock(x.Consequence, inputs, fd, file)
			walkBlock(x.Alternative, inputs, fd, file)
		case *parser.SurfaceMatch:
			walkSurfaceMatchChildren(x, nil,
				func(ee parser.Expression) { walkExpr(ee, inputs, fd, file) },
				func(s parser.Statement) { walkStmt([]parser.Statement{s}, inputs, fd, file) })
		case *parser.SliceExpression:
			walkExpr(x.Left, inputs, fd, file)
			walkExpr(x.Range, inputs, fd, file)
		case *parser.RangeExpression:
			walkExpr(x.Start, inputs, fd, file)
			walkExpr(x.End, inputs, fd, file)
		}
	}

	walkBlock = func(b *parser.BlockStatement, inputs map[string]bool, fd *parser.FunctionDefinition, file string) {
		if b == nil {
			return
		}
		walkStmt(b.Statements, inputs, fd, file)
	}

	walkStmt = func(stmts []parser.Statement, inputs map[string]bool, fd *parser.FunctionDefinition, file string) {
		for _, st := range stmts {
			if st == nil {
				continue
			}
			if f := program.Sem.SourceFileOf(st); f != "" {
				file = f
			}
			switch x := st.(type) {
			case *parser.LetStatement:
				// 明確型別註解的同名綁定是「就地構造」的遮蔽，不報；
				// 無註解的重綁定纔是寫入輸入參數。
				if x.Name != nil && inputs[x.Name.Value] && !isInPlaceShadow(x, inputs) {
					report(x.Token, fd, file, x.Name.Value, "assign", "")
				}
				walkExpr(x.Value, inputs, fd, file)
			case *parser.MultiAssignStatement:
				for _, n := range x.Targets {
					checkWriteTarget(n, x.Token, inputs, fd, file)
				}
				walkExpr(x.Value, inputs, fd, file)
			case *parser.UnwrapAssignStatement:
				if x.Target != nil {
					checkWriteTarget(x.Target, x.Token, inputs, fd, file)
				} else if x.Name != nil && inputs[x.Name.Value] {
					report(x.Token, fd, file, x.Name.Value, "assign", "")
				}
				walkExpr(x.Value, inputs, fd, file)
			case *parser.ReturnStatement:
				walkExpr(x.ReturnValue, inputs, fd, file)
			case *parser.ExpressionStatement:
				walkExpr(x.Expression, inputs, fd, file)
			case *parser.BlockStatement:
				walkStmt(x.Statements, inputs, fd, file)
			case *parser.BlockMatchStatement:
				walkStmt(blockMatchChildStatements(x), inputs, fd, file)
			case *parser.ForStatement:
				if x.IterRange != nil {
					walkExpr(x.IterRange.Range, inputs, fd, file)
					walkExpr(x.IterRange.RangeExpr, inputs, fd, file)
				}
				walkExpr(x.Condition, inputs, fd, file)
				walkExpr(x.CountExpr, inputs, fd, file)
				walkStmt([]parser.Statement{x.Init}, inputs, fd, file)
				walkStmt([]parser.Statement{x.Update}, inputs, fd, file)
				walkBlock(x.Body, inputs, fd, file)
			case *parser.ChanSendStatement:
				walkExpr(x.Value, inputs, fd, file)
			}
		}
	}

	// 只檢查頂層函式定義（含帶 package 前綴者）。方法定義的接收者由 selfmut 管。
	for _, st := range program.Statements {
		fd, ok := st.(*parser.FunctionDefinition)
		if !ok || fd == nil || fd.IsMethodDef || fd.Body == nil {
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
		file := ""
		if program.Sem != nil {
			file = program.Sem.SourceFileOf(fd)
		}
		walkStmt(fd.Body.Statements, inputs, fd, file)
	}
	return results
}

// isCompositeParamType 判斷參數是否為複合型別（唯讀引用的載體）。
// scalar 按值傳遞，重綁不影響呼叫方，不屬本檢查範圍——與規範
// 「標量傳值，複合類型傳唯讀引用」同口徑。
// isBuiltinScalarName 判斷是否為內建標量型別名（按值傳遞，重綁不影響呼叫方）。
func isBuiltinScalarName(name string) bool {
	switch name {
	case "i8", "i16", "i32", "i64", "i128",
		"u8", "u16", "u32", "u64", "u128",
		"f32", "f64", "bool", "byte", "char", "int", "float":
		return true
	}
	return false
}

func isCompositeParamType(t parser.Type) bool {
	if t == nil {
		return false
	}
	switch x := t.(type) {
	case *parser.ArrayType: // []T / [N]T
		return true
	case *parser.NullableType:
		return isCompositeParamType(x.Type)
	case *parser.MapType:
		return false // map 是引用語義但從不釋放，不屬所有權寫入
	case *parser.NamedType:
		// 用戶自訂具名型別（struct）當複合處理；內建標量按值傳遞，
		// 重綁不影響呼叫方，排除。
		return !isBuiltinScalarName(x.Value)
	}
	name := t.String()
	return name == "str" || name == "txt" || name == "bytes" ||
		strings.HasPrefix(name, "[]") || strings.HasPrefix(name, "[") ||
		strings.Contains(name, ".") // 具名 struct（如 err.err、yaml.yaml-parser）
}

// isInPlaceShadow 判斷 let 是否為「命名輸出參數就地構造」的同名遮蔽：
// 有明確型別註解且名字其實是輸出參數。與 hir2mir 的 shadowedResults 同口徑。
func isInPlaceShadow(let *parser.LetStatement, inputs map[string]bool) bool {
	if let == nil || let.Name == nil || let.Type == nil {
		return false
	}
	return false // 輸入參數上的同名型別註解仍屬寫入，輸出參數不在 inputs 集合中
}

// InputParamMutFormatErrors 把違規轉成 `no fmt` 可回報的字串。
func InputParamMutFormatErrors(program *parser.Program) []string {
	var out []string
	for _, v := range ValidateInputParamMutation(program) {
		out = append(out, fmt.Sprintf("line %d, column %d: %s", v.Line, v.Column, inputParamMutMessage(v)))
	}
	return out
}

func inputParamMutMessage(v InputParamMutViolation) string {
	verb := "inparmut1"
	msg := "function '%s' writes to input parameter '%s' (%s), but input parameters are read-only; " +
		"return the modified container as a named output parameter instead: " +
		"'f = (src []T) (v ?[]T) { v []T = with-cap-len(n, n) ... }' and call 'a ?= f(a)', " +
		"or declare a mutable method with '(self)'."
	return i18n.T(verb, msg, v.Function, v.Param, v.Kind)
}
