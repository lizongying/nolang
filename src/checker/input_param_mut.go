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
				if d.Receiver != nil && name == "close" {
					if rn := paramRootIdent(d.Receiver); rn != "" && inputs[rn] {
						report(x.Token, fd, file, rn, "chan-close", "")
					}
				}
				if d.Receiver != nil && isMutatingMethodName(name, mutable) {
					rn := paramRootIdent(d.Receiver)
					if rn != "" && inputs[rn] {
						report(x.Token, fd, file, rn, "mutable-call", name)
					}
				}
			} else if id, ok := x.Function.(*parser.Identifier); ok && id != nil {
				name = id.Value
				// merged 形態：`[]i64.push(v, x)` / `str.fill(v, b)` — 首參是接收者
				if len(x.Arguments) > 0 && name == "close" {
					if rn := paramRootIdent(x.Arguments[0]); rn != "" && inputs[rn] {
						report(x.Token, fd, file, rn, "chan-close", "")
					}
				}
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
					if x.IterRange.IsChan {
						for _, src := range x.IterRange.ChanSources {
							if rn := paramRootIdent(src); rn != "" && inputs[rn] {
								report(x.IterRange.Token, fd, file, rn, "chan-recv", "")
							}
						}
						if len(x.IterRange.ChanSources) == 0 {
							if rn := paramRootIdent(x.IterRange.RangeExpr); rn != "" && inputs[rn] {
								report(x.IterRange.Token, fd, file, rn, "chan-recv", "")
							}
						}
					}
					walkExpr(x.IterRange.Range, inputs, fd, file)
					walkExpr(x.IterRange.RangeExpr, inputs, fd, file)
					for _, src := range x.IterRange.ChanSources {
						walkExpr(src, inputs, fd, file)
					}
				}
				walkExpr(x.Condition, inputs, fd, file)
				walkExpr(x.CountExpr, inputs, fd, file)
				walkStmt([]parser.Statement{x.Init}, inputs, fd, file)
				walkStmt([]parser.Statement{x.Update}, inputs, fd, file)
				walkBlock(x.Body, inputs, fd, file)
			case *parser.ChanSendStatement:
				if rn := paramRootIdent(x.Chan); rn != "" && inputs[rn] {
					report(x.Token, fd, file, rn, "chan-send", "")
				}
				walkExpr(x.Value, inputs, fd, file)
			}
		}
	}

	// 跨函式副作用摘要：找出哪些函式的哪些參數位置會被（直接或間接）寫入。
	fnMut := computeMutatedParams(program)

	// 只檢查頂層函式定義（含帶 package 前綴者）。方法定義的接收者由 selfmut 管。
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
		file := ""
		if program.Sem != nil {
			file = program.Sem.SourceFileOf(fd)
		}
		walkStmt(fd.Body.Statements, inputs, fd, file)

		// 間接寫：呼叫 helper(arg...)，helper 的第 i 參數會被寫且 arg_i 是本函式參數
		walkCalls(fd.Body, func(call *parser.CallExpression) {
			callee := baseName(callName(call.Function))
			helperMut := fnMut[callee]
			if len(helperMut) == 0 {
				return
			}
			for pos := range helperMut {
				if pos >= len(call.Arguments) {
					continue
				}
				if id, ok := call.Arguments[pos].(*parser.Identifier); ok && inputs[id.Value] {
					// 直接寫已在 walkStmt 報過；只在「本函式未直接寫該參數」時報間接
					directAlready := false
					for _, v := range results {
						if v.Function == fd.Name && v.Param == id.Value {
							directAlready = true
							break
						}
					}
					if !directAlready {
						results = append(results, InputParamMutViolation{
							Line: call.Token.Line, Column: call.Token.Column, File: file,
							Function: fd.Name, Param: id.Value, Kind: "indirect-call",
							Detail: callee,
						})
					}
					break
				}
			}
		})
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
	case *parser.ChanType:
		return true // 通道：send / recv / close 都會改變通道狀態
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
	return i18n.T("inparmut", `function '%s' writes to input parameter '%s' (%s), but the read-only parameter group is a read-only borrow; move the modified container into the writable output parameter group so the caller lends its own slot: 'f = (off i64, src []T) (p []T) { p []T = with-len-cap(n, n) ... }' and bind at the call site 'p = f(off, src)', or declare a mutable method with '(self)'. Do not pass the container in and copy/clone it back out.`, v.Function, v.Param, v.Kind)
}

// ── 跨函數副作用摘要 ──────────────────────────────────────────────────────────
//
// 「寫入輸入參數」不只在函式體直接發生，也可能透過呼叫 helper 間接發生：
//
//   ge-add = (r []i64, p []i64, q []i64) { set-coord(r, 0, x) }  ; r 被間接寫
//   set-coord = (p []i64, off i64, src []i64) { p[off] ?= src[i] } ; p 被直接寫
//
// 若檢查器只看直接寫，ge-add 的 r 就會漏檢，規則形同虛設。本摘要用不動點迭代
// 算出每個函式「哪些輸入參數位置會被寫入」（含透過 helper 傳遞），直到收斂。

// mutatedParams 是函式名 → 被寫入的輸入參數位置集合。
type mutatedParams map[string]map[int]bool

// isSyntheticPrLiftedFunc 识别 `pr { ... }` 展开时提升出来的顶层函数 `__acN`。
// 它们的形参是父侧捕获值的快照（每个子进程一份），对形参的写入只影响子进程
// 私有副本，不是对调用方只读借用的写入 —— inparmut 不该对合成函数报。
func isSyntheticPrLiftedFunc(fd *parser.FunctionDefinition) bool {
	return fd != nil && strings.HasPrefix(baseName(fd.Name), "__ac")
}

// baseName 取函式名的最後一段（去掉模組前綴），供 surface/merged 形態比對。
func baseName(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

// computeMutatedParams 計算每個函式的輸入參數寫入位置（不動點）。
// 只統計「寫入」——直接寫 + 呼叫 helper時把被寫位置從實參传染回本函式參數。
func computeMutatedParams(program *parser.Program) mutatedParams {
	res := mutatedParams{}
	if program == nil {
		return res
	}
	mutable := collectMutableMethods(program)

	// funcs[baseName] = 函式定義（同名取第一個；跨模組同名罕見，保守合併）
	funcs := map[string]*parser.FunctionDefinition{}
	var order []string
	for _, st := range program.Statements {
		fd, ok := st.(*parser.FunctionDefinition)
		if !ok || fd == nil || fd.Body == nil || isSyntheticPrLiftedFunc(fd) {
			continue
		}
		key := baseName(fd.Name)
		if _, seen := funcs[key]; !seen {
			funcs[key] = fd
			order = append(order, key)
		}
		// 初始化：空集合
		if res[key] == nil {
			res[key] = map[int]bool{}
		}
	}

	// 直接寫收集：回傳 (fnKey → 被寫的參數名集合)
	directWrites := map[string]map[string]bool{}
	for key, fd := range funcs {
		set := map[string]bool{}
		collectDirectParamWrites(fd, mutable, set)
		directWrites[key] = set
	}

	// 不動點迭代：直接寫 + 呼叫傳染
	changed := true
	for changed {
		changed = false
		for _, key := range order {
			fd := funcs[key]
			// 從直接寫播種：把參數名轉成位置
			for i, p := range fd.Parameters {
				if p != nil && directWrites[key][p.Name] {
					if !res[key][i] {
						res[key][i] = true
						changed = true
					}
				}
			}
			// 呼叫傳染：helper(args...) 中 helper 的被寫位置 → 本函式實參
			walkCalls(fd.Body, func(call *parser.CallExpression) {
				callee := baseName(callName(call.Function))
				helperMut, ok := res[callee]
				if !ok || len(helperMut) == 0 {
					return
				}
				for pos := range helperMut {
					if pos >= len(call.Arguments) {
						continue
					}
					// surface：實參是 Identifier 且是本函式參數名
					if id, ok := call.Arguments[pos].(*parser.Identifier); ok {
						for i, p := range fd.Parameters {
							if p != nil && p.Name == id.Value && !res[key][i] {
								res[key][i] = true
								changed = true
							}
						}
					}
				}
			})
		}
	}
	return res
}

// collectDirectParamWrites 收集函式體內直接被寫的參數名（複用主 walker 的寫入判定）。
func collectDirectParamWrites(fd *parser.FunctionDefinition, mutable map[string]bool, out map[string]bool) {
	params := map[string]bool{}
	for _, p := range fd.Parameters {
		if p != nil && p.Name != "" && isCompositeParamType(p.Type) {
			params[p.Name] = true
		}
	}
	if len(params) == 0 {
		return
	}
	mark := func(name string) {
		if params[name] {
			out[name] = true
		}
	}
	var walkE func(parser.Expression)
	var walkS func([]parser.Statement)
	walkE = func(e parser.Expression) {
		if e == nil {
			return
		}
		if rv := reflect.ValueOf(e); rv.Kind() == reflect.Ptr && rv.IsNil() {
			return
		}
		switch x := e.(type) {
		case *parser.AssignExpression:
			mark(paramRootIdent(x.Left))
			walkE(x.Value)
		case *parser.CallExpression:
			if d, ok := x.Function.(*parser.DotExpression); ok && d != nil && isMutatingMethodName(d.Property, mutable) {
				mark(paramRootIdent(d.Receiver))
			}
			walkE(x.Function)
			for _, a := range x.Arguments {
				walkE(a)
			}
		case *parser.DotExpression:
			walkE(x.Receiver)
		case *parser.InfixExpression:
			walkE(x.Left)
			walkE(x.Right)
		case *parser.PrefixExpression:
			walkE(x.Right)
		case *parser.IndexExpression:
			walkE(x.Left)
			walkE(x.Index)
		case *parser.GroupedExpression:
			walkE(x.Expression)
		case *parser.SurfaceMatch:
			walkSurfaceMatchChildren(x, nil,
				func(ee parser.Expression) { walkE(ee) },
				func(s parser.Statement) { walkS([]parser.Statement{s}) })
		}
	}
	walkS = func(stmts []parser.Statement) {
		for _, st := range stmts {
			if st == nil {
				continue
			}
			switch x := st.(type) {
			case *parser.LetStatement:
				if x.Name != nil {
					mark(x.Name.Value)
				}
				walkE(x.Value)
			case *parser.MultiAssignStatement:
				for _, n := range x.Targets {
					mark(paramRootIdent(n))
				}
				walkE(x.Value)
			case *parser.UnwrapAssignStatement:
				if x.Target != nil {
					mark(paramRootIdent(x.Target))
				} else if x.Name != nil {
					mark(x.Name.Value)
				}
				walkE(x.Value)
			case *parser.ReturnStatement:
				walkE(x.ReturnValue)
			case *parser.ExpressionStatement:
				walkE(x.Expression)
			case *parser.BlockStatement:
				walkS(x.Statements)
			case *parser.BlockMatchStatement:
				walkS(blockMatchChildStatements(x))
			case *parser.ForStatement:
				if x.IterRange != nil {
					walkE(x.IterRange.Range)
					walkE(x.IterRange.RangeExpr)
				}
				walkE(x.Condition)
				walkE(x.CountExpr)
				walkS([]parser.Statement{x.Init})
				walkS([]parser.Statement{x.Update})
				walkS(x.Body.Statements)
			case *parser.ChanSendStatement:
				walkE(x.Value)
			}
		}
	}
	walkS(fd.Body.Statements)
}

// walkCalls 遍歷函式體內所有呼叫表達式。
func walkCalls(b *parser.BlockStatement, fn func(*parser.CallExpression)) {
	if b == nil {
		return
	}
	var walkE func(parser.Expression)
	var walkS func([]parser.Statement)
	walkE = func(e parser.Expression) {
		if e == nil {
			return
		}
		if rv := reflect.ValueOf(e); rv.Kind() == reflect.Ptr && rv.IsNil() {
			return
		}
		if call, ok := e.(*parser.CallExpression); ok {
			fn(call)
		}
		switch x := e.(type) {
		case *parser.CallExpression:
			walkE(x.Function)
			for _, a := range x.Arguments {
				walkE(a)
			}
		case *parser.AssignExpression:
			walkE(x.Left)
			walkE(x.Value)
		case *parser.DotExpression:
			walkE(x.Receiver)
		case *parser.InfixExpression:
			walkE(x.Left)
			walkE(x.Right)
		case *parser.PrefixExpression:
			walkE(x.Right)
		case *parser.IndexExpression:
			walkE(x.Left)
			walkE(x.Index)
		case *parser.GroupedExpression:
			walkE(x.Expression)
		case *parser.SurfaceMatch:
			walkSurfaceMatchChildren(x, nil,
				func(ee parser.Expression) { walkE(ee) },
				func(s parser.Statement) { walkS([]parser.Statement{s}) })
		}
	}
	walkS = func(stmts []parser.Statement) {
		for _, st := range stmts {
			if st == nil {
				continue
			}
			switch x := st.(type) {
			case *parser.LetStatement:
				walkE(x.Value)
			case *parser.MultiAssignStatement:
				walkE(x.Value)
			case *parser.UnwrapAssignStatement:
				walkE(x.Value)
			case *parser.ReturnStatement:
				walkE(x.ReturnValue)
			case *parser.ExpressionStatement:
				walkE(x.Expression)
			case *parser.BlockStatement:
				walkS(x.Statements)
			case *parser.BlockMatchStatement:
				walkS(blockMatchChildStatements(x))
			case *parser.ForStatement:
				if x.IterRange != nil {
					walkE(x.IterRange.Range)
					walkE(x.IterRange.RangeExpr)
				}
				walkE(x.Condition)
				walkE(x.CountExpr)
				walkS([]parser.Statement{x.Init})
				walkS([]parser.Statement{x.Update})
				walkS(x.Body.Statements)
			case *parser.ChanSendStatement:
				walkE(x.Value)
			}
		}
	}
	walkS(b.Statements)
}
