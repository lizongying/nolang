package checker

// self_mut.go — `self` 可寫性校驗。
//
// 新方法語法要求：方法要修改接收者，必須在輸出位置顯式宣告 `self`
// （`t.m = () (self) { ... }`）。未宣告的方法仍可讀取 self（內部 receiver
// 槽照常插入），但任何寫入 self 都必須報錯。
//
// 「修改 self」包含三類：
//  1. 欄位寫入：`.f = v`、`self.f = v`、`.a.b = v`、`self.a.b = v`
//  2. 整體賦值：`self = v`
//  3. 在 self 上呼叫一個**宣告了 (self) 的可變方法**：`.push(x)`、
//     `self.truncate(n)`。此規則具傳遞性——可變方法的名字集合由掃描
//     整個 program 的 FunctionDefinition.SelfMutable 取得。
//
// 本檔同時被 vet（no vet 的 lint step）與 fmt（格式驗證）使用，故刻意
// 只依賴 parser/lexer/i18n，不碰 build。

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

const selfMutTraceID = "selfmut"

// SelfMutViolation 描述一處「未宣告 (self) 的方法修改了 self」。
type SelfMutViolation struct {
	Line, Column int
	File         string
	Method       string // 違規方法名（完整名）
	Kind         string // field-write / self-assign / mutable-call
	Detail       string // 欄位名或被呼叫的方法名
}

// selfIsIdent 辨識 self 的兩種拼寫：顯式 `self`（IDENT/Value=="self"）與
// 裸 `.`（parser 脫糖為 Token.Type==DOT、Value=="self" 的 Identifier）。
func selfIsIdent(e parser.Expression) bool {
	id, ok := e.(*parser.Identifier)
	return ok && id != nil && id.Value == "self"
}

// selfFieldTarget 報告 e 是否為「以 self 為根」的欄位存取鏈，並回傳最外層欄位名。
// `.f`、`self.f`、`.a.b`、`self.a.b` 都算；根必須是 self（顯式或裸點）。
func selfFieldTarget(e parser.Expression) (string, bool) {
	d, ok := e.(*parser.DotExpression)
	if !ok || d == nil {
		return "", false
	}
	if selfIsIdent(d.Receiver) {
		return d.Property, true
	}
	// 鏈式 `.a.b`：繼續向內找 root，只要最終 root 是 self 即算。
	if _, ok := selfFieldTarget(d.Receiver); ok {
		return d.Property, true
	}
	return "", false
}

// selfMethodCall 報告 e 是否為「在 self 上呼叫方法」，回傳候選的完整方法名。
//
// 兩種 AST 形狀都要認得：
//
//   - surface（fmt / 直接 ParseProgram）：`.push(x)` / `self.push(x)` 的
//     CallExpression.Function 是 DotExpression，其 Receiver 為 self。此時
//     方法名要用外層方法的接收者型別補全，不能只拿裸名——不同型別可以有
//     同名方法（例如 yaml.get 唯讀，但 hashmap.get 可寫）。
//   - merged（no vet / build）：resolveSelfMethodCalls 已把呼叫去糖成
//     `Type.push(self, x)`，Function 是完整方法名 Identifier，第一個實參
//     是 self。只認前者會讓 vet 漏報所有 `.method()` 形式的可變呼叫。
func selfMethodCall(e parser.Expression, fd *parser.FunctionDefinition) (string, bool) {
	ce, ok := e.(*parser.CallExpression)
	if !ok || ce == nil || ce.Function == nil {
		return "", false
	}
	if d, ok := ce.Function.(*parser.DotExpression); ok && d != nil {
		if !selfIsIdent(d.Receiver) || fd == nil || len(fd.Results) == 0 ||
			fd.Results[0] == nil || fd.Results[0].Type == nil {
			return "", false
		}
		return fd.Results[0].Type.String() + "." + d.Property, true
	}
	if id, ok := ce.Function.(*parser.Identifier); ok && id != nil &&
		strings.Contains(id.Value, ".") && len(ce.Arguments) > 0 && selfIsIdent(ce.Arguments[0]) {
		return id.Value, true
	}
	return "", false
}

// isMutableMethodCall 判斷候選方法名是否對應某個宣告了 (self) 的方法。
// merged program 的方法名可能帶模組前綴（yaml.yaml.get），定義端與呼叫端
// 的前綴層數不一定相同，故除了全名精確比對，再比最後兩段 Type.method；
// 故意不比最後一段裸名，避免不同型別的同名方法互相污染。
func isMutableMethodCall(mutable map[string]bool, name string) bool {
	if mutable[name] {
		return true
	}
	suffix := selfMutTypeMethod(name)
	if suffix == name {
		return false
	}
	for full := range mutable {
		if selfMutTypeMethod(full) == suffix {
			return true
		}
	}
	return false
}

// selfMutTypeMethod 取方法名的最後兩段 Type.method；少於兩段時原樣回傳。
func selfMutTypeMethod(name string) string {
	parts := strings.Split(name, ".")
	if len(parts) <= 2 {
		return name
	}
	return strings.Join(parts[len(parts)-2:], ".")
}

// collectMutableMethods 掃描 program，收集所有顯式宣告 (self) 的方法完整名。
func collectMutableMethods(program *parser.Program) map[string]bool {
	out := map[string]bool{}
	if program == nil {
		return out
	}
	for _, s := range program.Statements {
		fd, ok := s.(*parser.FunctionDefinition)
		if !ok || fd == nil || !fd.SelfMutable {
			continue
		}
		out[fd.Name] = true
	}
	return out
}

func selfMutLastDot(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '.' {
			return i
		}
	}
	return -1
}

// ValidateSelfMutation 回傳所有「未宣告 (self) 的方法修改 self」的違規。
// 這是 vet 與 fmt 共用的核心檢查。
func ValidateSelfMutation(program *parser.Program) []SelfMutViolation {
	var results []SelfMutViolation
	if program == nil {
		return results
	}
	mutable := collectMutableMethods(program)

	// 四個 walker 互相遞迴，先全部宣告再指派，避免前向參考編譯錯誤。
	var walkExpr func(e parser.Expression, fd *parser.FunctionDefinition, file string)
	var walkBlock func(b *parser.BlockStatement, fd *parser.FunctionDefinition, file string)
	var walkStmt func(stmts []parser.Statement, fd *parser.FunctionDefinition, file string)
	var walkStmtSingle func(s parser.Statement, fd *parser.FunctionDefinition, file string)

	report := func(tok lexer.Token, fd *parser.FunctionDefinition, file, kind, detail string) {
		results = append(results, SelfMutViolation{
			Line: tok.Line, Column: tok.Column, File: file,
			Method: fd.Name, Kind: kind, Detail: detail,
		})
	}

	// checkAssign 檢查賦值目標是否寫到 self。
	checkAssign := func(left parser.Expression, tok lexer.Token, fd *parser.FunctionDefinition, file string) {
		if left == nil {
			return
		}
		if selfIsIdent(left) {
			report(tok, fd, file, "self-assign", "self")
			return
		}
		if field, ok := selfFieldTarget(left); ok {
			report(tok, fd, file, "field-write", field)
		}
	}

	walkExpr = func(e parser.Expression, fd *parser.FunctionDefinition, file string) {
		if e == nil {
			return
		}
		if rv := reflect.ValueOf(e); rv.Kind() == reflect.Ptr && rv.IsNil() {
			return
		}
		switch x := e.(type) {
		case *parser.AssignExpression:
			checkAssign(x.Left, x.Token, fd, file)
			walkExpr(x.Value, fd, file)
		case *parser.CallExpression:
			if name, ok := selfMethodCall(x, fd); ok && isMutableMethodCall(mutable, name) {
				report(x.Token, fd, file, "mutable-call", name)
			}
			walkExpr(x.Function, fd, file)
			for _, a := range x.Arguments {
				walkExpr(a, fd, file)
			}
			for _, a := range x.GenericArgs {
				walkExpr(a, fd, file)
			}
		case *parser.DotExpression:
			walkExpr(x.Receiver, fd, file)
		case *parser.InfixExpression:
			walkExpr(x.Left, fd, file)
			walkExpr(x.Right, fd, file)
		case *parser.PrefixExpression:
			walkExpr(x.Right, fd, file)
		case *parser.IndexExpression:
			walkExpr(x.Left, fd, file)
			walkExpr(x.Index, fd, file)
		case *parser.ConditionalExpression:
			walkExpr(x.Condition, fd, file)
			walkExpr(x.Consequence, fd, file)
			walkExpr(x.Alternative, fd, file)
		case *parser.CastExpression:
			walkExpr(x.Expr, fd, file)
		case *parser.ArrayLiteral:
			for _, el := range x.Elements {
				walkExpr(el, fd, file)
			}
		case *parser.GroupedExpression:
			walkExpr(x.Expression, fd, file)
		case *parser.IfExpression:
			walkExpr(x.Condition, fd, file)
			walkBlock(x.Consequence, fd, file)
			walkBlock(x.Alternative, fd, file)
		case *parser.FunctionLiteral:
			// 巢狀函式取得自己的 self 語境；不要把外層 fd 的可寫性套用過來。
			// FunctionLiteral 目前沒有 SelfMutable 欄位，視為不可寫。
			walkBlock(x.Body, fd, file)
		case *parser.SurfaceMatch:
			walkSurfaceMatchChildren(x, nil,
				func(ee parser.Expression) { walkExpr(ee, fd, file) },
				func(s parser.Statement) { walkStmtSingle(s, fd, file) })
		case *parser.SliceExpression:
			walkExpr(x.Left, fd, file)
			walkExpr(x.Range, fd, file)
		case *parser.RangeExpression:
			walkExpr(x.Start, fd, file)
			walkExpr(x.End, fd, file)
		}
	}

	walkBlock = func(b *parser.BlockStatement, fd *parser.FunctionDefinition, file string) {
		if b == nil {
			return
		}
		walkStmt(b.Statements, fd, file)
	}

	walkStmtSingle = func(s parser.Statement, fd *parser.FunctionDefinition, file string) {
		walkStmt([]parser.Statement{s}, fd, file)
	}

	walkStmt = func(stmts []parser.Statement, fd *parser.FunctionDefinition, file string) {
		for _, st := range stmts {
			if st == nil {
				continue
			}
			if f := program.Sem.SourceFileOf(st); f != "" {
				file = f
			}
			switch x := st.(type) {
			case *parser.LetStatement:
				checkAssign(x.Name, x.Token, fd, file)
				walkExpr(x.Value, fd, file)
			case *parser.MultiAssignStatement:
				for _, n := range x.Targets {
					checkAssign(n, x.Token, fd, file)
				}
				walkExpr(x.Value, fd, file)
			case *parser.UnwrapAssignStatement:
				if x.Name != nil {
					checkAssign(x.Name, x.Token, fd, file)
				}
				checkAssign(x.Target, x.Token, fd, file)
				walkExpr(x.Value, fd, file)
			case *parser.ReturnStatement:
				walkExpr(x.ReturnValue, fd, file)
			case *parser.ExpressionStatement:
				walkExpr(x.Expression, fd, file)
			case *parser.BlockStatement:
				walkStmt(x.Statements, fd, file)
			case *parser.BlockMatchStatement:
				walkStmt(blockMatchChildStatements(x), fd, file)
			case *parser.ForStatement:
				if x.IterRange != nil {
					walkExpr(x.IterRange.Range, fd, file)
					walkExpr(x.IterRange.RangeExpr, fd, file)
				}
				walkExpr(x.Condition, fd, file)
				walkExpr(x.CountExpr, fd, file)
				walkStmtSingle(x.Init, fd, file)
				walkStmtSingle(x.Update, fd, file)
				walkBlock(x.Body, fd, file)
			case *parser.ChanSendStatement:
				walkExpr(x.Value, fd, file)
			}
		}
	}

	// 只檢查宣告在 program 頂層的方法定義（含帶 package 前綴者）。
	for _, st := range program.Statements {
		fd, ok := st.(*parser.FunctionDefinition)
		if !ok || fd == nil || !fd.IsMethodDef || fd.SelfMutable || fd.Body == nil {
			continue
		}
		file := ""
		if program.Sem != nil {
			file = program.Sem.SourceFileOf(fd)
		}
		walkStmt(fd.Body.Statements, fd, file)
	}
	return results
}

// SelfMutationBuildErrors 是 `no build` 的硬錯誤入口。
//
// 背景：這條規則原本只在 `no vet`（RunAllLints）與 `no fmt`（fmtflow）可見，
// `no build` 一路放行——未宣告 `(self)` 的方法寫入接收者時，MIR 仍照常
// 生成（接收者被當成唯讀借用傳入），寫入落在別人的槽位上，行為未定義卻不報。
//
// 口徑必須與 lint 步完全一致，故直接復用 runLintSelfMutation，再過
// finalizeLintResults：merged program 帶進了 std 的函數體，而 std 的
// `#{overflow}` 註解在 lowering 重建節點後會查不到，raw 結果裡會混進
// `no vet src/std` 判為乾淨的假警報。finalize 的 std 歸屬過濾與
// 「多檔無法歸因」過濾正是為此而設，跳過它 build 就會無故變紅。
func SelfMutationBuildErrors(program *parser.Program, sourcePath string) []LintResult {
	if program == nil {
		return nil
	}
	opts := LintOptions{SourcePath: sourcePath}
	raw := runLintSelfMutation(program, opts)
	if program.Sem == nil {
		// 無語意側表時 finalize 的行號回退歸因無從下手，直接回報 raw。
		return raw
	}
	return finalizeLintResults(raw, program, opts)
}

// SelfMutFormatErrors 把 self 修改違規轉成 `no fmt` 可回報的錯誤字串。
// fmtflow 位於 checker / fmt 之上，靠這個入口取得與 vet 完全相同的判定與文案。
func SelfMutFormatErrors(program *parser.Program) []string {
	var out []string
	for _, v := range ValidateSelfMutation(program) {
		out = append(out, fmt.Sprintf("line %d, column %d: %s", v.Line, v.Column, selfMutMessage(v)))
	}
	return out
}

// selfMutMessage 產生診斷文案。
func selfMutMessage(v SelfMutViolation) string {
	switch v.Kind {
	case "field-write":
		return i18n.T("selfmut1", "method '%s' writes field '.%s' on self but did not declare '(self)' in its result position; add '(self)' to the method's outputs to allow modifying the receiver, or stop writing to self.", v.Method, v.Detail)
	case "self-assign":
		return i18n.T("selfmut2", "method '%s' assigns to self but did not declare '(self)' in its result position; add '(self)' to the method's outputs to allow modifying the receiver.", v.Method)
	case "mutable-call":
		return i18n.T("selfmut3", "method '%s' calls mutable method '.%s()' on self but did not declare '(self)' in its result position; add '(self)' to the method's outputs to allow modifying the receiver.", v.Method, v.Detail)
	}
	return i18n.T("selfmut4", "method '%s' modifies self but did not declare '(self)' in its result position.", v.Method)
}
