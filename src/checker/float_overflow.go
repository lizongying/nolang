package checker

import (
	"fmt"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/parser"
	"github.com/lizongying/nolang/ty"
)

// 浮點算術的溢出行為（`#{overflow=inf|error}`）。
//
// 背景：整數的 `+ - * / %` 一律產生 `?T`（溢位／零除 → err），缺註解由
// ovfhndld / xmicjezl 提示。浮點過去完全沒有這條軸——codegen 對 `isFloat`
// 直接繞過溢出檢查，`a / b` 恆為裸 fdiv，inf / NaN 靜默產生。於是同一個
// 操作數（`nolang-overflow` 家族）在浮點上既沒有診斷、也沒有表達「我要
// 檢查它」的語法，只剩兩個壞結果：
//
//   - 型別推不出來的浮點運算元會被保守當成有號整數，報成**整數**溢出
//     （「integer `a OP b` has no ...」）——錯誤的診斷；
//   - 作者真的想處理 inf / NaN 時沒有出路。
//
// 現在浮點有兩個模式（NormalizeOverflowMode 認識的值）：
//
//	#{overflow=inf}    —— IEEE 語義明示：溢位／零除得 ±inf、0/0 得 NaN，
//	                        結果是普通 f64 / f32。這是預設行為，寫出來只是
//	                        「我知道，別提示我」。
//	#{overflow=error}  —— 結果改為 `?f64` / `?f32`：求值後若結果非有限
//	                        （inf 或 NaN）則回 err（code.overflow），呼叫方
//	                        必須以 `?=` / match / `?T` 綁定消費。
//	                        lowering 的 inferOptionFloatArith 負責發布 `?T`，
//	                        MIR 的 option 提升 + codegen 的 fcmp uno 檢查負責
//	                        運行期兌現。
//
// 本規則只報「浮點算術沒有聲明溢出行為」與「浮點模式用在非浮點運算上」，
// 不改變任何既有程式的語義：未標註的浮點運算是 IEEE，與過去一致。

// isFloatType 報告型別名是否屬浮點家族。`float` 是 f64 的別名。
func isFloatType(t string) bool {
	switch t {
	case "f64", "f32", "float":
		return true
	}
	return false
}

// floatOperandKind 解析運算元在檢查器側可見的浮點型別；非浮點或推斷不出時
// 回空字串。與 lowering.floatOperandType 同口徑，但這裡刻意**只認已宣告的
// 型別**（含 inferExprType 的結果）：推不出就靜音——浮點的預設語義是 IEEE，
// 沒有「保守假定是浮點」這種方向，猜錯會把整數運算誤報成浮點溢出。
func floatOperandKind(e parser.Expression, declared, funcTypes map[string]string, selfType string) string {
	switch x := e.(type) {
	case *parser.FloatLiteral:
		return "f64"
	case *parser.GroupedExpression:
		return floatOperandKind(x.Expression, declared, funcTypes, selfType)
	case *parser.PrefixExpression:
		return floatOperandKind(x.Right, declared, funcTypes, selfType)
	case *parser.InfixExpression:
		switch x.Operator {
		case "+", "-", "*", "/", "%":
			lt := floatOperandKind(x.Left, declared, funcTypes, selfType)
			rt := floatOperandKind(x.Right, declared, funcTypes, selfType)
			if lt != "" && rt != "" {
				if lt == "f64" || rt == "f64" {
					return "f64"
				}
				return "f32"
			}
			return ""
		}
		return ""
	}
	// 轉換方法本身的回傳型別就決定浮點性：`i.to-f64()` / `x.to-f32()`。
	// 接收者型別未知時（如 for-range 變數、多重賦值目標）inferExprType 會回空，
	// 於是 `i.to-f64() / 4.0` 整條被判成「無浮點運算」，`#{overflow=inf}` 反被
	// 報成 fltovfms。方法名是確定的，不必依賴接收者推斷。
	if call, ok := e.(*parser.CallExpression); ok {
		if dot, ok := call.Function.(*parser.DotExpression); ok {
			switch dot.Property {
			case "to-f64":
				return "f64"
			case "to-f32":
				return "f32"
			}
		}
	}
	t := inferExprType(e, declared, funcTypes, selfType)
	t = ty.StripOptionRaw(t)
	if isFloatType(t) {
		if t == "f32" {
			return "f32"
		}
		return "f64"
	}
	return ""
}

// floatStatementMode 取出陳述上的 #{overflow=...} 模式（side-table 原值優先，
// 節點欄位兜底——HIR 重建後 side-table 已不可用，見 parser.setStmtOverflowMode）。
func floatStatementMode(sem *parser.SemanticContext, stmt parser.Statement) string {
	readEntries := func(entries []*parser.AnnotationEntry) string {
		for _, e := range entries {
			if e == nil || e.Key != "overflow" || e.Value == nil {
				continue
			}
			var raw string
			switch v := e.Value.(type) {
			case *parser.AnnotationIdentValue:
				raw = v.Value
			case *parser.AnnotationStringValue:
				raw = v.Value
			}
			if m := parser.NormalizeOverflowMode(raw); m != "" {
				return m
			}
		}
		return ""
	}
	if sem != nil {
		if m := readEntries(sem.AnnotationsOf(stmt)); m != "" {
			return m
		}
		if m := readEntries(sem.RawAnnotationsOf(stmt)); m != "" {
			return m
		}
	}
	switch s := stmt.(type) {
	case *parser.ForStatement:
		return s.OverflowMode
	case *parser.ExpressionStatement:
		return s.OverflowMode
	case *parser.LetStatement:
		return s.OverflowMode
	case *parser.ReturnStatement:
		return s.OverflowMode
	case *parser.MultiAssignStatement:
		return s.OverflowMode
	case *parser.UnwrapAssignStatement:
		return s.OverflowMode
	}
	return ""
}

// ValidateFloatOverflow 報告浮點算術缺少溢出行為聲明（HINT），以及浮點模式
// 落在非浮點運算上（HINT）。兩者都是提示級，--strict 亦不升級為 error。
// fltovflw 的語氣是「預設 IEEE inf 合理、無需改；若不想要 inf 才設 error」，
// 不是「你漏了標註」。
func ValidateFloatOverflow(program *parser.Program) []ValidateResult {
	return ValidateFloatOverflowTHIR(program, nil)
}

// ValidateFloatOverflowTHIR 是帶 THIR 視圖的變體（view 非 nil 時宣告型別走
// declTypeOf，與其他 lint 的來源切換口令一致）。
func ValidateFloatOverflowTHIR(program *parser.Program, view *THIRView) []ValidateResult {
	if program == nil {
		return nil
	}
	sem := program.Sem
	funcTypes := snapshotValidationFuncTypes()
	var results []ValidateResult
	seen := map[string]bool{}

	report := func(file string, line, col int, trace, msg string) {
		key := fmt.Sprintf("%s|%d:%d|%s", file, line, col, trace)
		if seen[key] {
			return
		}
		seen[key] = true
		results = append(results, ValidateResult{
			File: file, Line: line, Column: col,
			Message: msg, TraceID: trace,
		})
	}

	// floatSites 走查一條語句的表達式樹，登記所有浮點算術站點（行、列）。
	var floatSites func(e parser.Expression, declared map[string]string, selfType string) [][2]int
	var floatStatementSites func(stmt parser.Statement, file string, declared map[string]string, selfType string) [][2]int
	var walkStmt func(stmt parser.Statement, file string, declared map[string]string, selfType string)

	// reportUnchecked 把一條語句的浮點站點按「是否已聲明溢出行為」分流：
	//   - 模式 inf / error：已聲明，靜音；
	//   - 目標本身是 `?f64` / `?f32`：option 就代表「呼叫方會檢查」，
	//     MIR 會提升成 option 並做非有限檢查，靜音；
	//   - 其餘：提示可寫 `#{overflow=inf}` 或 `#{overflow=error}`。
	reportUnchecked := func(stmt parser.Statement, file string, sites [][2]int, declared map[string]string) {
		if len(sites) == 0 {
			return
		}
		// S3-c 行為保持（與 ovfhndld / optunuse 同一口徑）：H0 軌看到的是凍結的
		// 使用者語句，AST 軌（生產默認）在被捕獲處已把它換成 `__cap_N ?T = …`
		// 合成鏈——合成陳述不參與本規則，於是同一段 `x = f1 * f2` 在 H0 軌會多報
		// 一條 fltovflw。對「確實被結構捕獲」的站點豁免，兩軌診斷才逐鍵相同
		// （parser/dump 的 checker parity 門禁）。CaptureFactOf 對 nil sem 回 nil，
		// 所以 AST 軌與無副表情形都不受影響。
		if sem != nil && sem.CaptureFactOf(stmt) != nil {
			return
		}
		mode := floatStatementMode(sem, stmt)
		if mode == "inf" || mode == "error" {
			return
		}
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil {
			if ty.IsOptionRaw(declared[ls.Name.Value]) {
				return
			}
			if ls.Type != nil && ty.IsOptionRaw(declTypeOfRaw(view, ls, ls.Type.String())) {
				return
			}
		}
		for _, s := range sites {
			report(file, s[0], s[1], "fltovflw", i18n.T("fltovflw",
				"floating-point `a OP b` follows IEEE-754 by default (overflow yields ±inf, division by zero yields nan); this is the standard behavior and needs no change. If an inf / nan result is not wanted, annotate the statement with `#{overflow=error}`: the result becomes `?f64`/`?f32` and a non-finite result is reported as err, which must be consumed with `?=` / match / a `?T` binding."))
		}
	}

	// reportMisfit：浮點模式寫在非浮點算術上——不報的話它是徹底靜默的
	// （整數側會把它當「已標註」而跳過 ovfhndld，浮點側又找不到浮點站點）。
	reportMisfit := func(stmt parser.Statement, file string) {
		mode := floatStatementMode(sem, stmt)
		if mode != "inf" && mode != "error" {
			return
		}
		report(file, stmt.Pos().Line, stmt.Pos().Column, "fltovfms", i18n.T("fltovfms",
			"`#{overflow=...}` mode `%s` only applies to floating-point arithmetic, but this statement contains no floating-point arithmetic operation (addition / subtraction / multiplication / division / remainder on f64 or f32). Use one of the integer modes instead (`wrap` / `clamp0` / `min` / `max` / `saturate`), or remove the annotation.", mode))
	}

	floatSites = func(e parser.Expression, declared map[string]string, selfType string) [][2]int {
		if e == nil {
			return nil
		}
		var out [][2]int
		switch x := e.(type) {
		case *parser.InfixExpression:
			switch x.Operator {
			case "+", "-", "*", "/", "%":
				if floatOperandKind(x.Left, declared, funcTypes, selfType) != "" &&
					floatOperandKind(x.Right, declared, funcTypes, selfType) != "" {
					line := x.Token.Line
					if line == 0 {
						line = x.Pos().Line
					}
					out = append(out, [2]int{line, x.Token.Column})
				}
			}
			out = append(out, floatSites(x.Left, declared, selfType)...)
			out = append(out, floatSites(x.Right, declared, selfType)...)
		case *parser.PrefixExpression:
			out = append(out, floatSites(x.Right, declared, selfType)...)
		case *parser.CallExpression:
			out = append(out, floatSites(x.Function, declared, selfType)...)
			for _, a := range x.Arguments {
				out = append(out, floatSites(a, declared, selfType)...)
			}
		case *parser.IfExpression:
			out = append(out, floatSites(x.Condition, declared, selfType)...)
			if x.Consequence != nil {
				for _, s := range x.Consequence.Statements {
					out = append(out, floatStatementSites(s, fileOfStmt(sem, s), declared, selfType)...)
				}
			}
			if x.Alternative != nil {
				for _, s := range x.Alternative.Statements {
					out = append(out, floatStatementSites(s, fileOfStmt(sem, s), declared, selfType)...)
				}
			}
		case *parser.IndexExpression:
			out = append(out, floatSites(x.Left, declared, selfType)...)
			out = append(out, floatSites(x.Index, declared, selfType)...)
		case *parser.DotExpression:
			out = append(out, floatSites(x.Receiver, declared, selfType)...)
		case *parser.AssignExpression:
			out = append(out, floatSites(x.Left, declared, selfType)...)
			out = append(out, floatSites(x.Value, declared, selfType)...)
		case *parser.ArrayLiteral:
			for _, el := range x.Elements {
				out = append(out, floatSites(el, declared, selfType)...)
			}
		}
		return out
	}

	// floatStatementSites 讓巢狀語句（if 臂體 / 塊）也走同一條分流：它登記子
	// 語句的站點，同時把子語句自身的模式判定織進去。
	floatStatementSites = func(stmt parser.Statement, file string, declared map[string]string, selfType string) [][2]int {
		var sites [][2]int
		switch s := stmt.(type) {
		case *parser.LetStatement:
			sites = floatSites(s.Value, declared, selfType)
		case *parser.ReturnStatement:
			sites = floatSites(s.ReturnValue, declared, selfType)
		case *parser.ExpressionStatement:
			// 語句級 `cond -> { ... }`（guard，standalone if-then）：臂體是獨立
			// 陳述，必須各自用自己的 #{overflow=...} 判定。先前把臂體站點並進父
			// 陳述，用父陳述的模式（guard 本身沒有注解 ⇒ 空）去判，臂體裡的
			// `#{overflow=inf}` 等於完全失效：rust2no 為 for-range 發的
			// `(end) > (start) -> { ... }` 空迴圈守衛一包，浮點註解就全被誤報。
			if ifx, ok := s.Expression.(*parser.IfExpression); ok {
				condSites := floatSites(ifx.Condition, declared, selfType)
				if ifx.Consequence != nil {
					for _, b := range ifx.Consequence.Statements {
						walkStmt(b, file, declared, selfType)
					}
				}
				if ifx.Alternative != nil {
					for _, b := range ifx.Alternative.Statements {
						walkStmt(b, file, declared, selfType)
					}
				}
				reportUnchecked(stmt, file, condSites, declared)
				if len(condSites) == 0 {
					reportMisfit(stmt, file)
				}
				return nil
			}
			sites = floatSites(s.Expression, declared, selfType)
		case *parser.MultiAssignStatement:
			sites = floatSites(s.Value, declared, selfType)
		case *parser.UnwrapAssignStatement:
			sites = floatSites(s.Value, declared, selfType)
		case *parser.ForStatement:
			sites = floatSites(s.Condition, declared, selfType)
			if s.Body != nil {
				for _, b := range s.Body.Statements {
					walkStmt(b, file, declared, selfType)
				}
			}
			return nil
		case *parser.BlockStatement:
			for _, b := range s.Statements {
				walkStmt(b, file, declared, selfType)
			}
			return nil
		case *parser.BlockMatchStatement:
			for _, b := range blockMatchChildStatements(s) {
				walkStmt(b, file, declared, selfType)
			}
			return nil
		}
		reportUnchecked(stmt, file, sites, declared)
		if len(sites) == 0 {
			// 只有「本陳述一個浮點站點都沒有」才算錯位；有站點時模式本身
			// 已由 reportUnchecked 判為「已聲明」，兩者互斥。
			reportMisfit(stmt, file)
		}
		return sites
	}

	walkStmt = func(stmt parser.Statement, file string, declared map[string]string, selfType string) {
		if stmt == nil {
			return
		}
		if fn, ok := stmt.(*parser.FunctionDefinition); ok {
			if fn.Body == nil {
				return
			}
			fnFile := fileOfStmt(sem, fn)
			if fnFile == "" {
				fnFile = file
			}
			fnDeclared := collectFuncDeclared(fn, funcTypes, view)
			mergeMultiAssignTargetTypes(fnDeclared, sem, fn.Name, fn.Body.Statements)
			st := ""
			if fn.IsMethodDef && len(fn.Parameters) > 0 && fn.Parameters[0] != nil && fn.Parameters[0].Type != nil {
				st = declTypeOfRaw(view, fn.Parameters[0], fn.Parameters[0].Type.String())
			}
			for _, b := range fn.Body.Statements {
				walkStmt(b, fnFile, fnDeclared, st)
			}
			return
		}
		if f := fileOfStmt(sem, stmt); f != "" {
			file = f
		}
		floatStatementSites(stmt, file, declared, selfType)
	}

	topDeclared := collectTopLevelLets(program, funcTypes, view, false)
	mergeMultiAssignTargetTypes(topDeclared, sem, "", program.Statements)
	for _, stmt := range program.Statements {
		if fn, ok := stmt.(*parser.FunctionDefinition); ok {
			walkStmt(fn, fileOfStmt(sem, fn), topDeclared, "")
			continue
		}
		// 頂層（指令稿）語句的目標型別表是共享的：型別在前面的 let 登記後，
		// 後面的 `v = p + q` 才判得出浮點。
		if ls, ok := stmt.(*parser.LetStatement); ok && ls.Name != nil && ls.Type != nil {
			topDeclared[ls.Name.Value] = declTypeOfRaw(view, ls, ls.Type.String())
		}
		walkStmt(stmt, fileOfStmt(sem, stmt), topDeclared, "")
	}
	return results
}

// fileOfStmt 取陳述的來源檔（nil 安全）。
func fileOfStmt(sem *parser.SemanticContext, stmt parser.Statement) string {
	if sem == nil || stmt == nil {
		return ""
	}
	return sem.SourceFileOf(stmt)
}

// isDirectFloatArith 報告中綴節點是否是「兩側型別都確定為浮點」的算術。供
// #{overflow} 註解的「有效性」判定使用：一條只含浮點算術的陳述若被判為
// 不相關，`no fmt` 會把管它的 `#{overflow=inf|error}` 當冗餘刪掉，而刪掉
// 之後 `error` 的 `?f64` 就沒了（語義靜默改變）。
func isDirectFloatArith(e *parser.InfixExpression, declared map[string]string) bool {
	if e == nil {
		return false
	}
	switch e.Operator {
	case "+", "-", "*", "/", "%":
	default:
		return false
	}
	return floatOperandKind(e.Left, declared, nil, "") != "" &&
		floatOperandKind(e.Right, declared, nil, "") != ""
}
