package checker

import (
	"fmt"
	"math"

	"github.com/lizongying/nolang/i18n"
	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/parser"
)

// D9（2026-10-12 用户定案）：match 的空 `->` 兜底臂需要区分两种状态。
//
// 统一 option 规则（D6）下 `x = a + b` / `x = arr[i]` 一律产出 ?T，用户为了拿到值
// 必须写 match；而 match 的穷尽性要求（D8）又强制写出 `->` 兜底臂。于是「看得见不会
// 失败」的表达式也会被套上一个空兜底臂，看起来很多余：
//
//	ao = 1 + 2
//	a  = ao: {
//	    ok -> it
//	    ->      ; ← 主要影响这里
//	}
//
// 用户定案这个兜底臂**不能移除**（match 必须所有分支），**也不改语法**（保留还有一层
// 意义：未来可能出错、也可能正确，语法不用动）。编译器该做的是把状态告诉用户：
//
//   - 可证明恒为 ok（字面量算术不会溢出/除零、索引可证明在界内…）→ **HINT**
//     `arm-unreach`：这个分支不会走到。
//   - 无法证明 → **WARNING** `arm-should`：这个分支可能会走到，请决定它该做什么
//     （例如 `log('...')` / `print('...')`），而不是静默落入空臂的默认零值。
//
// 两者都只提示、不阻断：空兜底臂本身合法（D4：空臂 = 默认零值兼兜底臂）。
//
// 与 match_exhaustive.go 的分工：那边管「缺臂」（non-exhaustive），这边管「兜底臂
// 是否死代码 / 是否该写点东西」。S-d 后 match 只以糖形态 *parser.SurfaceMatch 存在，
// 两边共用同一批糖形态走訪工具（collectSugarMatchRoots / sugarMatchVariants /
// sugarMatchHasCatchAll / sugarMatchSubjectName / subjectIsDeclaredEnumExpr），
// 因此「什么叫恒为 ok」不会漂移。
const (
	armUnreachTraceID = "fw8rehzu"
	armShouldTraceID  = "chbx2waz"
)

// maxSubjectResolveDepth 限制「標識符 → 其初始器」的追蹤深度。區域變數的初始器
// 又是另一個區域變數時（`a = 1 + 2` / `b = a`）需遞迴；深度上限防止異常 AST
// （自我引用 / 環）造成無限展開。
const maxSubjectResolveDepth = 8

// CatchAllArm 描述一条 option match 的**空** `->` 兜底臂。
//
// S-d（2026-10-19）后 match 只以糖形态 *parser.SurfaceMatch 存在（pipeline 中
// Lower() 不被调用，只有 ParseProgram 的 LowerSurface，它不降 match），故结构里
// 只保留 Sugar 字段。诊断锚点来自 Sugar 节点自身（Pos/EndColumn）。
type CatchAllArm struct {
	Sugar     *parser.SurfaceMatch // 糖形态：match 节点；降糖形态为 nil
	Pos       lexer.Position       // 诊断锚点（整条 match 的位置）
	EndColumn int
	Body      []parser.Statement // 终端兜底臂的语句体（已知为空）
	AlwaysOk  bool               // true = 编译器可静态证明主体恒为 ok（死臂，報 arm-unreach）
	// Declared：主体受 `#{overflow = wrap|clamp0|min|max|saturate}` 管轄 —— 使用者
	// 已显式声明失败语义（环绕/夹值一定有结果），兜底臂永远不执行。这类臂既不报
	// arm-should（它不会失败）也不报 arm-unreach（用户早知道，且臂删不掉）。
	Declared bool
	Subject  string // 可打印的主体名（诊断信息用）
	FuncName string // 所在函数（匹配 collectMatchRoots 的口径）
	File     string // 糖形态节点的來源档（merged 程式下不帶就会被 finalizeLintResults 丟棄）
}

// CollectEmptyCatchAllArms 回傳程式中所有「以空 `->` 兜底臂結尾」的 option match，
// 並判定该兜底臂是否可证明不会被执行。
//
// 只收錄兜底臂「什麼都沒寫」（把失敗處理留給 D4 默認零值）的 match —— 见
// catchAllArmIsUnwritten。顯式寫了 `-> log('x')`、`-> 0`、`-> <空字串>` 的臂都用戶已經
// 決定失敗時做什麼，無需再提示。
func CollectEmptyCatchAllArms(program *parser.Program) []CatchAllArm {
	if program == nil {
		return nil
	}
	inb := parser.ProvablyInBoundsIndexAccesses(program)
	inits := localInitializers(program)

	var out []CatchAllArm
	// S-d（2026-10-19）：降糖后的 if/else 形态已删除，match 只以 *parser.SurfaceMatch
	// 存在（pipeline 中 Lower() 不被调用）。collectSugarCatchAllArms 直接处理糖形态。
	out = append(out, collectSugarCatchAllArms(program, inb, inits)...)
	return out
}

// ValidateCatchAllArms 是 CollectEmptyCatchAllArms 的上报包装（D9）。
func ValidateCatchAllArms(program *parser.Program) []ValidateResult {
	if program == nil {
		return nil
	}
	var results []ValidateResult
	for _, a := range CollectEmptyCatchAllArms(program) {
		if a.Declared {
			// 主體受 `#{overflow = ...}` 管轄：失敗語義已被使用者定義掉，兜底臂是
			// 純粹為滿足 match 窮盡性而存在的樣板 —— 提示它「可能失敗」是錯的，
			// 提示它「永遠不會執行」也只是複述使用者的宣告，且臂刪不掉。
			continue
		}
		pos := a.Pos
		if a.AlwaysOk {
			results = append(results, ValidateResult{
				File:      a.File,
				Line:      pos.Line,
				Column:    pos.Column,
				EndColumn: a.EndColumn,
				TraceID:   "fw8rehzu",
				Message: i18n.T("fw8rehzu", "the empty `->` catch-all arm is unreachable: the compiler can prove '%s' is always ok (literal arithmetic cannot overflow or divide by zero, or the index is provably in bounds). The arm still has to stay for match exhaustiveness, and keeping it means a later change in semantics needs no syntax edit.",
					a.Subject),
			})
			continue
		}
		results = append(results, ValidateResult{
			File:      a.File,
			Line:      pos.Line,
			Column:    pos.Column,
			EndColumn: a.EndColumn,
			TraceID:   "chbx2waz",
			Message: i18n.T("chbx2waz", "the empty `->` catch-all arm may be taken (the compiler cannot prove '%s' is always ok). Decide what should happen on failure, e.g. `-> log('...')` / `-> print('...')`; leaving it empty silently yields the default zero value.",
				a.Subject),
		})
	}
	return results
}

// ---- 糖形态的 match 根（S-d 后唯一形态）-------------------------------------
//
// S-d（2026-10-19）删除了降糖后的 if/else 形态：pipeline 中 Lower() 不被调用，
// match 只以 *parser.SurfaceMatch 存在。下面的 collectSugarMatchRoots /
// collectSugarCatchAllArms 直接处理糖形态，与 match_exhaustive.go 的
// collectSugarNonExhaustiveMatches 共用语义助手（optionSubjectAlwaysOk /
// localInitializers / isDefaultZeroValueExpr），因此不会在「什么叫恒为 ok」上漂移。
//
// 为什么这不是「加一个 walker 下降 case」：规则要的不只是「走进臂体」，而是
// 「把整条 match 识别成一个单元」——需要主体、变体集合、末端兜底臂三样同时到手，
// 而糖形态下它们就在一个 SurfaceMatch 节点里。

// collectSugarMatchRoots 收集程式中每一个 *parser.SurfaceMatch、其所在函数名、来源
// 档，以及**包着它的宿主陈述**的溢出模式。
//
// 与 collectMatchRoots 的差别：糖形态下不存在「链节」——每个 SurfaceMatch 都是
// 用户手写的一个 match，故**全部**收集（含嵌在别的臂体里的）。降糖形态要靠
// matchChainedChild 排除链节，这里不需要。
//
// 走法交给 programWalker（与 localInitializers 共用同一份遍历偶），这样「match 被
// 找得到 / 变量初始器找不到」这类清单漂移不会再次发生。
func collectSugarMatchRoots(program *parser.Program) (
	[]*parser.SurfaceMatch, map[*parser.SurfaceMatch]string,
	map[*parser.SurfaceMatch]string, map[*parser.SurfaceMatch]string) {
	var all []*parser.SurfaceMatch
	rootFunc := make(map[*parser.SurfaceMatch]string)
	rootFile := make(map[*parser.SurfaceMatch]string)
	rootMode := make(map[*parser.SurfaceMatch]string)
	if program == nil {
		return all, rootFunc, rootFile, rootMode
	}
	w := &programWalker{
		program: program,
		onMatch: func(fn, file, mode string, sm *parser.SurfaceMatch) {
			all = append(all, sm)
			rootFunc[sm] = fn
			rootFile[sm] = file
			rootMode[sm] = mode
		},
	}
	w.run()
	return all, rootFunc, rootFile, rootMode
}

func sugarMatchVariants(sm *parser.SurfaceMatch) map[string]bool {
	vs := make(map[string]bool)
	if sm == nil {
		return vs
	}
	for i := range sm.Arms {
		a := &sm.Arms[i]
		// 合并模式（`nil || err ->`）的每个变体都要算上，否则穷尽性会误判。
		for _, v := range a.MultiOptionPatterns {
			if optionMatchVariants[v] {
				vs[v] = true
			}
		}
		switch c := a.Condition.(type) {
		case *parser.Identifier:
			if optionMatchVariants[c.Value] {
				vs[c.Value] = true
			}
		case *parser.NilLiteral:
			vs["nil"] = true
		}
		// `ok ->` 在糖形态是一个 dot-val 分支（Condition 为 nil、IsDotVal 为 true）。
		if a.IsDotVal {
			vs["ok"] = true
		}
	}
	return vs
}

// sugarMatchSubjectName 取糖形态 match 的主体名（等价于已删除的降糖版
// matchSubjectName）。命名口径与降糖版一致（Identifier → 名字、Dot → 属性名、
// Call → callee()），使诊断文案不因形态而变。
// sugarExprLabel 給內聯算術的運算元取一個可讀標籤（診斷文案用；只求可辨識，
// 不求完整重現語法）。
func sugarExprLabel(e parser.Expression) string {
	switch v := e.(type) {
	case *parser.Identifier:
		return v.Value
	case *parser.DotExpression:
		return v.Property
	case *parser.IntegerLiteral:
		return fmt.Sprintf("%d", v.Value)
	case *parser.GroupedExpression:
		return "(" + sugarExprLabel(v.Expression) + ")"
	case *parser.PrefixExpression:
		return v.Operator + sugarExprLabel(v.Right)
	case *parser.InfixExpression:
		return sugarExprLabel(v.Left) + " " + v.Operator + " " + sugarExprLabel(v.Right)
	case *parser.CallExpression:
		switch fn := v.Function.(type) {
		case *parser.Identifier:
			return fn.Value + "()"
		case *parser.DotExpression:
			return fn.Property + "()"
		}
		return "?"
	}
	return "?"
}

func sugarMatchSubjectName(sm *parser.SurfaceMatch) string {
	if sm == nil || sm.Matched == nil {
		return "?"
	}
	switch m := sm.Matched.(type) {
	case *parser.Identifier:
		// `{ body }: { arms }` 的合成 subject（`__bm_N`）不該出現在診斷裡：
		// 使用者看不到這個名字。見 block_match.go 的 blockMatchSubjectLabel。
		if isBlockMatchSubject(m.Value) {
			return blockMatchSubjectLabel
		}
		return m.Value
	case *parser.DotExpression:
		return m.Property
	case *parser.InfixExpression:
		// 主體是內聯算術（`idx % .cap`）時要把運算式印出來：診斷說「無法證明
		// '?' 恆 ok」對使用者毫無幫助，必須讓他知道是哪個算式。
		return sugarExprLabel(m.Left) + " " + m.Operator + " " + sugarExprLabel(m.Right)
	case *parser.CallExpression:
		switch fn := m.Function.(type) {
		case *parser.Identifier:
			return fn.Value + "()"
		case *parser.DotExpression:
			return fn.Property + "()"
		}
	}
	return "?"
}

// collectSugarCatchAllArms 收集糖形态 match 的空兜底臂（S-d 后 match 的唯一形态）。
//
// 判定链：
//   - 是 option match（有臂声明 ok/nil/err）↔ sugarMatchVariants(sm) 非空；
//   - 末端臂是裸 `->`（wildcard 且不是 ok 的 dot-val 分支）↔ sugar 形态下直接看末臂；
//   - 该臂「什么都没写」↔ catchAllArmIsUnwritten；
//   - 主体是否恒为 ok、以及靠「静态证明」还是「使用者注解声明」↔ optionSubjectOkKind。
//
// 语义等价于已删除的降糖版 CollectEmptyCatchAllArms 的 if/else 分支。
//
// 空臂在两种形态下的 AST 不同：糖形态是空切片（parser 不合成零值），D4 降糖形态是
// `[it = <零值>（合成）, <零值表达式>]`。catchAllArmIsUnwritten 两种都认；而用户
// 显式写的 `[<零值表达式>]`（如 `-> 0`）不被当成空臂。
func collectSugarCatchAllArms(program *parser.Program,
	inb map[*parser.IndexExpression]bool,
	inits map[string]map[string][]localInitializer) []CatchAllArm {

	var out []CatchAllArm
	roots, rootFunc, rootFile, rootMode := collectSugarMatchRoots(program)
	for _, sm := range roots {
		if len(sm.Arms) == 0 {
			continue
		}
		if len(sugarMatchVariants(sm)) == 0 {
			continue
		}
		last := &sm.Arms[len(sm.Arms)-1]
		if !last.IsWildcard || last.IsDotVal || last.Body == nil {
			continue
		}
		if !catchAllArmIsUnwritten(last.Body.Statements) {
			continue
		}
		fn := rootFunc[sm]
		kind := optionSubjectOkKind(sm.Matched, fn, inb, inits, rootMode[sm], 0)
		out = append(out, CatchAllArm{
			Sugar:     sm,
			Pos:       sm.Pos(),
			EndColumn: sm.EndPos().Column,
			Body:      last.Body.Statements,
			AlwaysOk:  kind == subjectProvenOk,
			Declared:  kind == subjectDeclaredOk,
			Subject:   sugarMatchSubjectName(sm),
			FuncName:  fn,
			File:      rootFile[sm],
		})
	}
	return out
}

// catchAllArmIsUnwritten 報告终端兜底臂是否「什麼都沒寫」—— 使用者把失敗的處理留給
// 了 D4 的默認零值。
//
// 🔴 為什麼要看「有沒有陳述」而不是「值是不是零值」：`->`（空臂）與 `-> 0` 的 AST
// 形狀**不同**——空臂的 Body 是空切片（parser 不合成零值陳述），`-> 0` 是一條帶真實
// 位置的字面量陳述（實測 pos 指向 `0` 本身）。舊實現把兩者都認作「默認零值」，於是
// 顯式寫了 `-> <空字串>` / `-> 0` / `-> false` 的使用者照樣被提示「你沒決定失敗時做什麼」
// —— 那恰恰是他剛剛決定的事。rust2no 的 unwrap 兜底臂幾乎全是這種顯式零值形態。
//
// 保留 D4 降糖形態的判別：某些路徑上（HIR 重建 / 舊 lowering）空臂會被降級成
// `[it = <零值>（合成）, <零值表達式>]` 兩條陳述，合成 let 即「使用者沒寫」的證據。
func catchAllArmIsUnwritten(body []parser.Statement) bool {
	if len(body) == 0 {
		return true
	}
	if ls, ok := body[0].(*parser.LetStatement); ok && ls.IsSynthetic {
		// D4 空臂降級後的標準形態：合成 `it = <零值>` + 零值表達式。
		if len(body) == 1 {
			return true
		}
		if len(body) != 2 {
			return false
		}
		es, ok := body[1].(*parser.ExpressionStatement)
		return ok && isDefaultZeroValueExpr(es.Expression)
	}
	return false
}

// isDefaultZeroValueExpr 判斷 e 是否為 D4 的默認零值（與 parser 的
// zeroValueLiteralFor / scalarZeroLiteral 產生的形態對齊）。
func isDefaultZeroValueExpr(e parser.Expression) bool {
	switch v := e.(type) {
	case *parser.IntegerLiteral:
		return v.Value == 0
	case *parser.FloatLiteral:
		return v.Value == 0
	case *parser.StringLiteral:
		return v.Value == ""
	case *parser.CharLiteral:
		return v.Value == "" || v.Value == "\x00"
	case *parser.BooleanLiteral:
		return !v.Value
	case *parser.NilLiteral:
		return true
	case *parser.ArrayLiteral:
		return len(v.Elements) == 0
	case *parser.MapLiteral:
		return len(v.Pairs) == 0
	case *parser.StructLiteral:
		return len(v.Fields) == 0
	case *parser.GroupedExpression:
		return isDefaultZeroValueExpr(v.Expression)
	}
	return false
}

// subjectOkKind 是「match 主體的成敗」判定結果。三態而不是 bool，是因為「恆 ok」
// 有兩個**性質不同**的來源，處理方式必須不同：
//   - 靜態事實（字面量算術可折疊、安全除數、可證明界內的索引）：使用者未必意識到
//     失敗不可能 → 值得提示（arm-unreach HINT，「你這個臂是死臂」）；
//   - 使用者自己寫的 `#{overflow = wrap|clamp0|min|max|saturate}`：失敗語義是被他
//     **顯式定義掉**的（環繞 / 夾值一定有結果），提示等於複述他的宣告；而兜底臂受
//     match 窮盡性強制、刪不掉 ⇒ 提示不可操作，故靜默。
//
// 這條分界同時是 rust2no 生成碼的出口：轉譯器寫的正是「注解 + 解包」形態，工具
// 從一開始就把失敗語義聲明清楚了，不該被 lint 二次指點。
type subjectOkKind int

const (
	subjectMayFail    subjectOkKind = iota // 無法證明 → arm-should（WARNING）
	subjectProvenOk                        // 靜態可證明 → arm-unreach（HINT）
	subjectDeclaredOk                      // 使用者以注解聲明不會失敗 → 不報
)

// optionSubjectOkKind 判定 match 主體是否恆為 ok，並區分「靜態證明」與「使用者聲明」。
//
// 可證明的來源（與 D7-R1 的 bounds.go 同一套静態分析，保持口径一致）：
//   - 索引讀取 `a[i]`：可证明在界内（定長陣列 / with-len(K) 切片 + 界内下標）；
//   - 整數算術 `a OP b`：可常量折疊且不失敗；`/` `%` 的除數為非零字面量且不是
//     (MIN, -1) 這對危險組合；或整條陳述受 `#{overflow = wrap|clamp0|min|max|
//     saturate}` 管轄（溢出被定義成確定值）；
//   - 標識符：追蹤到它唯一的初始器（連同那條陳述的溢出模式）後遞迴判斷。
//
// mode 是**當前正在判定的那條陳述**的溢出模式：入口是包著 match 的那條陳述，
// 追進標識符時換成初始器所在陳述的模式 —— `t = a + b`（注解在這條）與
// `v = t: { ... }`（這條沒有注解）是兩條不同陳述，主體的恆 ok 性只由前者決定。
func optionSubjectOkKind(subj parser.Expression, funcName string,
	inb map[*parser.IndexExpression]bool,
	inits map[string]map[string][]localInitializer, mode string, depth int) subjectOkKind {
	if depth > maxSubjectResolveDepth {
		return subjectMayFail
	}
	switch s := subj.(type) {
	case *parser.GroupedExpression:
		return optionSubjectOkKind(s.Expression, funcName, inb, inits, mode, depth+1)
	case *parser.IndexExpression:
		if inb[s] {
			return subjectProvenOk
		}
		return subjectMayFail
	case *parser.InfixExpression:
		return arithOkKind(s, mode, depth)
	case *parser.Identifier:
		// 全部綁定都恆 ok 才算恆 ok：任何一次綁定可能失敗，主體就可能失敗（靜態
		// 分析不追位置，只能取最保守的結論）。只要有一處是靠使用者注解成立的，
		// 整體就按「已聲明」處理 —— 那才是呼叫方要用來決定「報不報」的資訊。
		bound, ok := inits[funcName][s.Value]
		if !ok || len(bound) == 0 {
			return subjectMayFail
		}
		kind := subjectProvenOk
		for _, init := range bound {
			switch optionSubjectOkKind(init.Expr, funcName, inb, inits, init.Mode, depth+1) {
			case subjectMayFail:
				return subjectMayFail
			case subjectDeclaredOk:
				kind = subjectDeclaredOk
			}
		}
		return kind
	}
	return subjectMayFail
}

// arithOkKind 判斷一棵算術樹是否「可證明不會失敗」（不溢位 / 不除零）。與
// foldIntArith 的分工：foldIntArith 只能處理「整棵都是字面量」的情形；這裡額外
// 收錄用戶最常見的 **除數為非零字面量**（`x / 2`、`n % 8`）——被除數是變數也無妨，
// 因為除零與 (MIN,-1) 溢位都只取決於除數。
//
// 🔴 注解只管溢位，管不到除零：`#{overflow=wrap}` 的 `x / y` 仍會因 y == 0 失敗。
// 所以模式只把 `+ - *`（以及除式的**被除數**）認作恆 ok，`/ %` 還必須另外證明
// 除數安全 —— 否則「注解」會被當成萬能豁免，把真正會失敗的臂說成死臂。
func arithOkKind(inf *parser.InfixExpression, mode string, depth int) subjectOkKind {
	if depth > maxSubjectResolveDepth || inf == nil {
		return subjectMayFail
	}
	declared := overflowModeMakesArithTotal(mode)
	switch inf.Operator {
	case "/", "%":
		// 除數必須是非零字面量，且不是 -1（`MIN / -1` 會溢位；|除數| >= 2 或
		// 除數 == 1 都安全）。`x / 2` 因此可證明安全，`x / y` 不可。
		if !nonOverflowingDivisorLiteral(inf.Right) {
			return subjectMayFail
		}
		// 被除數自身也可能是算術（`(a + b) / 2`），必須同樣不引入失敗。
		k := operandOkKind(inf.Left, mode, depth+1)
		if k == subjectMayFail {
			return subjectMayFail
		}
		if declared {
			// 除零已被安全的除數排除，剩下的溢位由注解管住 ⇒ 整式恆 ok；且使用者
			// 已對這條陳述聲明過意圖，按「聲明即尊重」靜默。
			return subjectDeclaredOk
		}
		return k
	case "+", "-", "*":
		if declared {
			// 溢位是這三個運算子唯一可能的失敗，已被注解定義掉。
			return subjectDeclaredOk
		}
		// 加減乘的溢位取決於兩側，只有整棵可常量折疊時才可證明。
		if _, ok := foldIntArith(inf, depth); ok {
			return subjectProvenOk
		}
	}
	return subjectMayFail
}

// operandOkKind 判斷運算元是否「自身不會再引入失敗」。
//
// 🔴 只有除式需要這層檢查：`(a + b) / 2` 的除零已經由除數消掉，但 `a + b` 自己可能
// 溢位，所以被除數若是算術就必須遞迴。反之 `x / 2` 的被除數是個普通變數 —— 變數
// （與字面量）不可能在求值時「失敗」，可以直接放行；這正是用戶舉的 `x / 2` 場景。
// 呼叫 / 索引 / 屬性存取的結果本身可能就是 option，一律保守判為不可證明。
func operandOkKind(e parser.Expression, mode string, depth int) subjectOkKind {
	if depth > maxSubjectResolveDepth || e == nil {
		return subjectMayFail
	}
	switch v := e.(type) {
	case *parser.Identifier, *parser.IntegerLiteral, *parser.FloatLiteral,
		*parser.StringLiteral, *parser.CharLiteral, *parser.BooleanLiteral:
		return subjectProvenOk
	case *parser.GroupedExpression:
		return operandOkKind(v.Expression, mode, depth+1)
	case *parser.InfixExpression:
		return arithOkKind(v, mode, depth+1)
	}
	return subjectMayFail
}

// stmtOverflowMode 回傳陳述節點上的 overflow 模式（"" = 未註解）。
//
// 讀取方式刻意與 checker.overflowAnnotatedNode 保持一致（註解 side-table 的解析期
// /解析後兩份 + 節點欄位）：活躍的「行注解」路徑只把模式寫進節點的 OverflowMode
// 欄位，而 side-table 只在解析期存在。少查一處，同一條注解在單檔（解析期）與
// merged 程式（side-table 已丟）就會得到不同答案 —— 規則在 CLI 上靜默的老毛病。
func stmtOverflowMode(program *parser.Program, n parser.Node) string {
	if program == nil || n == nil {
		return ""
	}
	if sem := program.Sem; sem != nil {
		if m := overflowModeOfEntries(sem.AnnotationsOf(n)); m != "" {
			return m
		}
		if m := overflowModeOfEntries(sem.RawAnnotationsOf(n)); m != "" {
			return m
		}
	}
	switch s := n.(type) {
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

// overflowModeOfEntries 從註解條目裡取 `overflow` 的值並正規化成模式名。
func overflowModeOfEntries(entries []*parser.AnnotationEntry) string {
	for _, e := range entries {
		if e == nil || e.Key != "overflow" || e.Value == nil {
			continue
		}
		if m := parser.NormalizeOverflowMode(e.Value.String()); m != "" {
			return m
		}
	}
	return ""
}

// overflowModeMakesArithTotal 報告該模式是否把**溢位**定義成一個確定的值（因而
// 不存在失敗路徑）：wrap 環繞到型別範圍內的另一個值；clamp0 / min / max /
// saturate 夾到邊界。
//
// 不在此列：`error` 恰恰是「產生 err」（浮點 overflow=error 使結果成為 ?f64）；
// `inf` 是浮點專用（本規則只看整數算術的成敗）；空字串 = 未註解。
func overflowModeMakesArithTotal(mode string) bool {
	switch mode {
	case "wrap", "clamp0", "min", "max", "saturate":
		return true
	}
	return false
}

// nonOverflowingDivisorLiteral 報告 e 是否為「不會造成除零 / 除式溢位」的字面量
// 除數：非零，且不是 -1（`INT64_MIN / -1` 溢位）。
// 注意前綴 `-`：有效除數是 **-il.Value**，所以危險的那個是 il.Value == 1。
func nonOverflowingDivisorLiteral(e parser.Expression) bool {
	switch v := e.(type) {
	case *parser.IntegerLiteral:
		return v.Value != 0 && v.Value != -1
	case *parser.PrefixExpression:
		if v.Operator != "-" {
			return false
		}
		il, ok := v.Right.(*parser.IntegerLiteral)
		if !ok {
			return false
		}
		return il.Value != 0 && il.Value != 1
	}
	return false
}

// foldIntArith 折疊一棵「葉子全是整數字面量」的算術樹，回傳折疊值。
// ok=false 表示無法證明安全：有非字面量葉子、會溢位、除數為 0、或除式為
// (INT64_MIN, -1) 這對會溢位的危險組合。呼叫方只關心 ok，不關心值。
func foldIntArith(e parser.Expression, depth int) (int64, bool) {
	if depth > maxSubjectResolveDepth {
		return 0, false
	}
	switch v := e.(type) {
	case *parser.IntegerLiteral:
		return v.Value, true
	case *parser.GroupedExpression:
		return foldIntArith(v.Expression, depth+1)
	case *parser.PrefixExpression:
		if v.Operator != "-" {
			return 0, false
		}
		x, ok := foldIntArith(v.Right, depth+1)
		if !ok || x == math.MinInt64 {
			return 0, false
		}
		return -x, true
	case *parser.InfixExpression:
		l, okL := foldIntArith(v.Left, depth+1)
		r, okR := foldIntArith(v.Right, depth+1)
		if !okL || !okR {
			return 0, false
		}
		switch v.Operator {
		case "+":
			if (l > 0 && r > 0 && l > math.MaxInt64-r) || (l < 0 && r < 0 && l < math.MinInt64-r) {
				return 0, false
			}
			return l + r, true
		case "-":
			if (l >= 0 && r < 0 && l > math.MaxInt64+r) || (l < 0 && r > 0 && l < math.MinInt64+r) {
				return 0, false
			}
			return l - r, true
		case "*":
			if l == 0 || r == 0 {
				return 0, true
			}
			if (l > 0) == (r > 0) {
				// 同號：正乘積必 > 0，負乘積必 < 0；反向即溢位。
				if l > math.MaxInt64/r || l < math.MinInt64/r {
					return 0, false
				}
			} else if l < math.MinInt64/r {
				return 0, false
			}
			return l * r, true
		case "/", "%":
			if r == 0 {
				return 0, false // 除零
			}
			if l == math.MinInt64 && r == -1 {
				return 0, false // (MIN, -1) 溢位
			}
			if v.Operator == "/" {
				return l / r, true
			}
			return l % r, true
		}
	}
	return 0, false
}

// localInitializer 描述某個區域變數的唯一初始器，以及**承載該初始器的陳述**所帶的
// 溢出模式。
//
// 為什麼初始器要連著模式一起搬：`#{overflow = wrap}` 管轄的是「整條陳述的整數
// 算術」，它把溢位定義成環繞值（clamp0/min/max/saturate 同理）——這類算術**沒有
// 失敗語義**，所以它產出的 `?i64` 其實恆為 ok。判定「兜底臂是不是死臂」時必須把
// 這條語言事實算進去，否則 rust2no 那種「注解 + 解包」的生成碼會被一律誤報成
// 「可能失敗、你該處理」。
//
// 模式必須跟著**初始器所在的陳述**走，不能只看 match 那一行：`t = a + b`（注解
// 這一條）與 `v = t: { ... }`（這一條沒有注解）是兩條陳述，主體 `t` 的恆 ok 性
// 只由前者決定。
type localInitializer struct {
	Expr parser.Expression
	Mode string // 承載該初始器的陳述上的 overflow 模式；"" = 未註解
}

// localInitializers 回傳「函數名 → 變數名 → **全部**綁定的初始器（按出現順序）」。
//
// 🔴 為什麼收全部而不是只收「只綁定一次」的變數：轉譯產物會覆用同一批臨時名
// （`r2no-t0 = a + b` 之後又 `r2no-t0 = s + v`），一律剔除等於「這個名字我什麼都
// 不知道」，於是每個覆用名都被判成「可能失敗」。但結論其實可以從**全部**綁定推出：
// 只要每一次綁定都恆 ok，主體就恆 ok（無論它讀到哪一次）。判定在
// optionSubjectOkKind 的 Identifier 分支做「全部都要 ok」的聚合。
//
// 走訪必須與 collectSugarMatchRoots 完全一致（同一個 programWalker）：規則要證明
// 「主體恆 ok」，靠的是「主體 → 初始器 → 那條陳述的 overflow 模式」這條鏈；若初始器
// 收集漏掉某類容器（迴圈體 / guard 塊 / match 臂體裡綁定的變數），鏈條在那裡就斷，
// 主體被誤判成「可能失敗」。
func localInitializers(program *parser.Program) map[string]map[string][]localInitializer {
	out := map[string]map[string][]localInitializer{}
	if program == nil {
		return out
	}

	w := &programWalker{
		program: program,
		onStmt: func(fn, file, mode string, s parser.Statement) {
			st, ok := s.(*parser.LetStatement)
			if !ok || st.Name == nil || st.Value == nil || st.IsSynthetic {
				return
			}
			// 合成陳述（lowering 產物）不算用戶綁定；具名 tuple/多重宣告結構複雜，同樣略過。
			if out[fn] == nil {
				out[fn] = map[string][]localInitializer{}
			}
			out[fn][st.Name.Value] = append(out[fn][st.Name.Value],
				localInitializer{Expr: st.Value, Mode: mode})
		},
	}
	w.run()
	return out
}
