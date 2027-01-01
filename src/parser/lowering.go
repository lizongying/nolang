// lowering.go — lowering pass：表層 AST（SurfaceMatch）→ 核心 AST（IfExpression 鏈）。
//
// parser 在解析 match 語法（裸 match `{ cond -> body }`、matched match `x: { ... }`、
// deprecated switch/~match）時只產出表層節點 SurfaceMatch（記錄 arms 與解析期語義
// 快照），不立即 desugar。ParseProgram 結束時呼叫 lowerProgram，由 lowering pass
// 自底向上將所有 SurfaceMatch 展開為 if/elif/else 鏈（核心 AST）。
// 下游（transpiler/LSP/formatter）看到的 AST 與舊「解析期立即 desugar」實作一致。
package parser

import (
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"

	"github.com/lizongying/nolang/lexer"
	"github.com/lizongying/nolang/ty"
)

// ---- 表層 AST 節點 ----

// SurfaceMatch — match 語法的表層 AST 節點。
// parser 只負責收集 arms 與解析期語義快照；desugar 由 lowering pass 延後執行。
type SurfaceMatch struct {
	Token   lexer.Token // LBRACE（裸 match）或 matched match 的起始 token
	Matched Expression  // 被匹配的表達式；nil 表示裸 match（條件直接使用）
	Arms    []MatchArm

	// OpeningBraceComment 保留裸 match `{` 同行註釋，lowering 時轉移到 IfExpression。
	OpeningBraceComment *CommentGroup
	// RBracePos 保留裸 match 外層 `}` 的位置，由 SurfaceMatch.EndPos() 與
	// match_exhaustive（no fix 驅動）直接取用。
	RBracePos lexer.Position

	// PreChecked 標記本 match 的「解析期/降糖前」預檢（preRegisterEnumArmBindings +
	// rejectItInNonOkArm）是否已經跑過。S1 翻轉形態後，預檢從 lowerSurfaceMatch /
	// desugarSurfaceMatch 的展開入口搬到 lowerer.walk 的 defer 分支（每個 SugarMatch
	// 在預設路徑只走一次），以此欄位避免 js/wasm 展開路徑或 H0 desugar 二次重跑時
	// 重複報出 `it` 非法使用等診斷。SkipLowering 路徑下節點從未經過 walk，PreChecked
	// 為 false，desugarSurfaceMatch 仍會補跑預檢。
	PreChecked bool

	// 表層 match 節點自身的 `#{...}`（arm 級註解會複製到臂體陳述上，
	// 而 match 節點本身也可能被搬移註解）。
	AnnotatedNode
}

func (sm *SurfaceMatch) expressionNode()     {}
func (sm *SurfaceMatch) Pos() lexer.Position { return posFromToken(sm.Token) }
func (sm *SurfaceMatch) EndPos() lexer.Position {
	// RBracePos 記錄了外層 `}` 的位置，優先使用。
	if sm.RBracePos.Line > 0 {
		return sm.RBracePos
	}
	if n := len(sm.Arms); n > 0 && sm.Arms[n-1].Body != nil {
		return sm.Arms[n-1].Body.EndPos()
	}
	return posFromToken(sm.Token)
}

// newSurfaceMatch 建立表層 match 節點（不捕獲型別快照；類型推斷由 Resolver pass
// 寫入語義副表，lowering 時自 p.sem 讀取）。
func (p *Parser) newSurfaceMatch(tok lexer.Token, matched Expression, arms []MatchArm) *SurfaceMatch {
	return &SurfaceMatch{Token: tok, Matched: matched, Arms: arms}
}

// ---- lowering pass 驅動 ----

// LowerSurface 對整棵 AST 執行 lowering pass（兩階段；見 lowerProgram 與
// DesugarSurfaceMatches）：先展開除 *SurfaceMatch 外的糖節點，再把保留的
// *SurfaceMatch 展開為 IfExpression 鏈。由 ParseProgram 在解析結束、拷貝
// Warnings 之前呼叫。
// LowerSurface runs the surface-AST lowering pass in two phases: lowerProgram
// expands every sugar node except SurfaceMatch (left intact), then
// DesugarSurfaceMatches expands those deferred SurfaceMatch nodes into the core
// AST. The split lets S1 delete the match-desugaring phase once the checker /
// transpiler / H0 consume SurfaceMatch directly. It publishes the index side
// table and finalises the compound-assignment diagnostics.
//
// This is the **single** implementation of the lowering pass. ParseProgram calls
// it unless Parser.SkipLowering is set, so the deferred path (parse with
// SkipLowering → … → LowerSurface) and the default path cannot drift apart;
// src/parser/dump/lowering_seam_test.go proves they produce byte-identical trees
// over the whole tests/ corpus.
//
// It exists as a named entry point so that lowering can be *moved* out of
// ParseProgram without changing what it does — docs/design/nolang-parser-lowering-invariants.md
// migration step S1, which needs the checker to run on the sugar-bearing AST
// before this pass executes.
//
// It expects an UNLOWERED tree. Passing an already-lowered program is harmless
// but pointless: no sugar remains to expand.
func (p *Parser) LowerSurface(program *Program) {
	if program == nil {
		return
	}
	if os.Getenv("NOLANG_DEBUG_IT") != "" {
		fmt.Fprintf(os.Stderr, "[debug-it] LowerSurface called: %d top-level statements, filename=%s\n",
			len(program.Statements), p.Filename)
	}
	// astLocalVarType 的 AST 回放需要 p.prog。生產路徑原本從不賦值（只有單測
	// 手動 `p.prog = prog`），於是「語義副表查不到型別就回放 AST」這條兜底在
	// 真實編譯裡恆回空字串——降糖期所有依賴它解析接收者／區域變數型別的推斷
	//（option 算術鏈、值位 match 主語、`.len()` 呼叫的回傳型別）全部靜默失效。
	// 在這裏綁定：LowerSurface 是降糖唯一入口，program 已解析完成、AST 凍結。
	if p.prog == nil {
		p.prog = program
	}
	// select 的通道臂第二層狀態分派（`URLS -> { ok -> ... }`）改寫成對接收
	// 結果的 option match；必須在 lowerProgram 之前完成，後續型別登記與 H0
	// 降糖才會看到改寫後的樹。fmt 走 SkipLowering、不進這裡。
	p.rewriteSelectStatusBodies(program)

	// `pr` 的展开依赖解析期的局部型别表：块形态的捕获要判断「这个名字是不是
	// `ipc.ep`」、要不要进 keep 表。那张表（sem.FuncVarTypes）在 lowerProgram
	// **期间**才补齐 `a, b = ipc.pair()` 这类多值绑定的目标名 —— 放在
	// lowerProgram 之前跑，捕获端点的型别一个都查不到，块里的 `b` 会变成
	// 「未定义标识符」。
	//
	// 放在它之后是安全的：lowerProgram 不动 `awy` 组本身，而块体里的糖
	// （SurfaceMatch / `?=`）现在都保留到 H0 处理（S1 flip），不需要「先展开
	// 再让本轮 lowerProgram 看见」。
	// `?` / `??` 兜底展开必须在 lowerProgram 之前：它产生核心 AST 前置语句
	// （__co_N / __co_out_N + 语句级 match），并登记合成局部的 FuncVarTypes，
	// 供后续 lowerUnwrapAssign 与 H0 的 match desugar 推导 ?T。
	// 放在 LowerSurface 而非 ParseProgram 的 !SkipLowering 分支，是为了让
	// SkipLowering + LowerSurface 与默认路径逐位元一致（fmt/LSP 仍保留糖节点）。
	p.expandCoalesce(program)
	p.lowerProgram(program)
	// `??` / `?` 的 `__co_out_N` 型別由 `__co_N` 推導；當主語含迭代變數
	//（如 `sum + j ?? sum`）時，expandCoalesce 期還看不到 j 的型別，__co_N 要等
	// lowerProgram 才推得出來。解碼路徑會在 lowerProgram 之前補跑一次
	// rebuildCoalesceTypes（BuildSemViews），fresh 路徑必須在 lowerProgram 之後補回，
	// 否則同一份原始碼經 AST blob 往返會多出一條 __co_out_N 型別 ⇒ HIR 分叉
	//（tests/all.no 實測）。
	rebuildCoalesceTypes(p, program)
	p.expandProcessSpawns(program)
	// 折叠之后还活着的 `it.id()` 没有任何组能兑现它（见 checkOrphanItIDs）：
	// 不拦在这里，它会一路走到 codegen 报 `unknown callee it.id`。
	p.checkOrphanItIDs(program)
	// S1 flip (2026-10-17): the default pipeline now KEEPS *SurfaceMatch nodes
	// intact. The match is no longer expanded here — instead:
	//   - the native / H0 path desugars it directly at ASTToHIR
	//     (parser/tohir.go case *SurfaceMatch), which routes through the IR-agnostic
	//     resolve layer + emitSubjectMatchHIR;
	//   - the experimental js / wasm backends call p.DesugarSurfaceMatchesPlain(program)
	//     explicitly from their builders (build/builder.go) before codegen.
	//
	// The parser-side normalisation (safe-index subject rebind to __match_subj_*,
	// D9 place-write, D4 empty-arm default, it bindings, enum destructuring) lives
	// in the shared resolveSubjectMatch / resolveBareMatchPlan prep, so it runs on
	// BOTH the H0 and js/wasm desugar paths. P7 (design doc §5) deleted the legacy
	// buildMatchDesugar / emitSubjectMatchAST / desugarSurfaceMatch route.
	//
	// NOTE (design doc §15.6): flipping the default form is a user-visible change
	// to `no vet` output. Measured 2026-10-18 against baseline ab157ea7:
	//   - tests/*.no   : 478 files, 0 files differ.
	//   - src/std/*.no : 110 of 115 files differ — ALL of them gain HINTs only
	//     (median +7 hints/file; net modules such as http2 +695 / http +684 /
	//     ws +684 / tls +675 are large because vetting them pulls in dependency
	//     modules). 0 new ERRORs, 0 new WARNINGs, and no diagnostic disappears.
	//   The extra hints are the S4 sugar blind spot closing: with SurfaceMatch
	//   surviving to the checker, lint walkers now see inside match arms and
	//   report findings (nolang-range-index / nolang-index / …) that the lowered
	//   tree used to hide. They are true positives, not noise.
	//   (An earlier note here said "19 programs"; that count is stale.)
	if os.Getenv("NOLANG_DEBUG_SELF") != "" && strings.Contains(p.Filename, "txt") {
		dbgLeakState("POST-lower", program)
	}

	// 將「安全索引專用」本地型別表（idxLocalTypes）掛到語義副表匯出，供
	// checker 的 ValidateUnhandledIndex 複現 isSafeIndexBase 的型別查詢（parser
	// 實例在 ParseProgram 返回後即被丟棄）。
	if program.Sem != nil {
		program.Sem.IdxLocalTypes = p.idxLocalTypes
	}

	// 函式外的頂層複合賦算（沒有任何 option 結果可上拋）在此收尾定案。
	p.flushCompoundAssigns(nil)

	// 降糖階段也會產生 warning（複合賦算的棄用提示等）。預設路徑下 ParseProgram
	// 會在呼叫本函式之後才拷貝 Warnings，所以那裡自然涵蓋；但延後降糖的路徑
	//（SkipLowering）在 ParseProgram 返回時就已拷貝過一次，必須在這裡補齊，
	// 否則會靜默丟掉降糖期的診斷。
	program.Warnings = append([]string{}, p.Warnings()...)
}

// prepareInBoundsMetadata computes proof results before lowering and stores them
// in Program.Sem. The analysis remains read-only over the syntax AST; both the
// default and SkipLowering ParseProgram paths prepare the same node side-table.
func (p *Parser) prepareInBoundsMetadata(program *Program) {
	if program == nil {
		return
	}
	p.precomputeIdxLocalTypes(program)
	if program.Sem == nil {
		return
	}
	program.Sem.IdxLocalTypes = p.idxLocalTypes
	for idx := range AnalyzeInBoundsIndex(program).Accesses {
		program.Sem.SetIndexInBounds(idx, true)
	}
}

// prepareInferredTypes computes the parser-side inferred-type facts for every
// LetStatement (e.g. `x = a + b` → `?int`, `x = arr[i]` → `?elem`) and publishes
// them to Program.Sem. It is purely read-only on the AST and is invoked for both
// the default and SkipLowering paths so the AST→HIR / checker / formatter see the
// same ?T regardless of which pipeline produced the program.
//
// The SkipLowering path previously saw no inferred type at all (since the
// lowering pass never ran), causing 24/532 corpus files to diverge in HIR
// `t=?int` vs no-type for let-statements (see parser/dump/s3_breakdown_test.go
// typeSynth bucket). With this preparation, both paths populate the same
// side-table entry and ASTToHIR can produce identical Type IDs.
func (p *Parser) prepareInferredTypes(program *Program) {
	if program == nil || program.Sem == nil {
		return
	}
	// AST replay needs the complete program to recover method receiver types.
	// ParseProgram runs this pass before LowerSurface binds p.prog, while the
	// cache rebuild path already has it bound; align both paths here.
	savedProg := p.prog
	p.prog = program
	defer func() { p.prog = savedProg }()
	// Reuse the same walker as lowering so function-scope state
	// (curFuncName / declaredLocals) and surface sugar states are mirrored
	// exactly. The walker only invokes the pure analyzers below; no AST field
	// is written.
	l := &lowerer{
		p:              p,
		visited:        map[uintptr]bool{},
		declaredLocals: map[string]bool{},
		analysisOnly:   true,
	}
	l.runInferredTypeAnalysis(program)
}

func (p *Parser) lowerProgram(prog *Program) {
	if prog == nil {
		return
	}
	if os.Getenv("NOLANG_DEBUG_IT") != "" {
		fmt.Fprintf(os.Stderr, "[debug-it] lowerProgram called, %d top-level statements\n", len(prog.Statements))
	}
	// S3: skipSugarExpand=true 讓 walk 遇 UnwrapAssign 不再原地展開回寫 AST；
	// H0 (tohir.go case *UnwrapAssignStatement → lowerUnwrapAssignToHIR) 直接把
	// 糖節點降成基礎 HIR。checker 亦已糖感知（checker.go 多處 case *UnwrapAssignStatement）。
	// 側表推斷仍在 walk 其它分支進行。D9 下標寫入目標（a[i] ?= v，uas.Name == nil）
	// 仍走原展開（lowerUnwrapAssignToIndex）。
	l := &lowerer{p: p, visited: map[uintptr]bool{}, declaredLocals: map[string]bool{}, deferMatchDesugar: true, skipSugarExpand: true}
	l.walk(reflect.ValueOf(prog))
}

// renameGroupBindings 实现设计文档 §6 的「组内绑定不外泄」：
// 把 `awy` 组里用户命名的绑定（`pr h ...` 的 `h`、`co j ...` 的 `j`）alpha
// 重命名成 `__ag<N>_<原名>`，并把**组内**对该名字的引用同步改写。
//
// 为什么这么做而不是在 checker 里加「块作用域」：
//
//   - checker 现在根本不读 `BlockStatement.IsAwaitGroup`（`awy` 在 checker 眼里
//     就是普通块），要支持组作用域就得引进一套新的作用域规则，影响面远大于
//     一次重命名；
//   - 重命名之后，组外写 `h.add(1)` 自然变成「未定义标识符」，报错落点正好是
//     用户写错的那一行 —— 不需要新的诊断码，也不会误伤「组外另有一个同名局部
//     变量」这种合法写法（那个局部变量活在另一个块里，重命名后互不相干）。
//
// 重命名的方向是「组内的名字变长」，不是「组外的引用报错」：组外那个 `h`
// 保持原样，`no ast` / `no fmt` 看到的用户代码不变（fmt 走 SkipLowering，
// 压根不经过这里）。
//
// 为什么 N 用全局单调计数器而不是行号：同一行可以有多个组（`awy { ... } awy { ... }`），
// 行号会撞；计数器单调保证组间不撞，`__` 前缀保证不与用户标识符撞。
func (p *Parser) renameGroupBindings(bs *BlockStatement) {
	if bs == nil || len(bs.Statements) == 0 {
		return
	}
	renames := map[string]string{}
	record := func(name *Identifier) {
		if name == nil || name.Value == "" {
			return
		}
		if _, dup := renames[name.Value]; dup {
			// 同名二次绑定：`co` 有 E_CO_NAME_CONFLICT 把关，`pr` 同名在
			// 组里本来就会被后一条覆盖。保持首个映射即可，别把一个名字
			// 拆成两个新名字 —— 那会让组内引用只认得后者。
			return
		}
		p.entityBindSeq++
		orig := name.Value
		name.Value = fmt.Sprintf("__ag%d_%s", p.entityBindSeq, orig)
		renames[orig] = name.Value
		if p.entityOrigName == nil {
			p.entityOrigName = map[*Identifier]string{}
		}
		p.entityOrigName[name] = orig
	}
	// 收集阶段：只看本组自己的 `pr` / `co`，**不进嵌套 awy 组** —— 嵌套组有
	// 自己的作用域，由外层 walk 单独处理（否则同一名字会被包两层前缀）。
	p.collectGroupNames(bs.Statements, record)
	if len(renames) == 0 {
		return
	}
	p.rewriteIdents(bs.Statements, renames, map[uintptr]bool{})
}

// collectGroupNames 在组内语句里找出所有「用户命名的绑定」并回调 record。
// 嵌套的 awy 组整棵跳过（见 renameGroupBindings 的说明）。
func (p *Parser) collectGroupNames(root interface{}, record func(*Identifier)) {
	if root == nil {
		return
	}
	visited := map[uintptr]bool{}
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		if !v.IsValid() {
			return
		}
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() || !v.CanInterface() {
				return
			}
			ptr := v.Pointer()
			if visited[ptr] {
				return
			}
			visited[ptr] = true
			switch n := v.Interface().(type) {
			case *ProcessSpawnStatement:
				// 2026-12-10 起 `pr` 没有名字（只有调用或块），它自己不是绑定；
				// 块体里可能还有嵌套的 `awy`/`co`，继续往里走。
				walk(v.Elem())
				return
			case *CoExpression:
				// `co <name>` 已由 parser 拒绝（c0nm1a1a）；保留此分支让内部
				// 测试构造的具名 AST 不参与 alpha 重命名。匿名 co 无名字，
				// timeout 走语句级 #{timeout=...} 注解。块形式里仍可能有 pr。
				walk(v.Elem())
				return
			case *BlockStatement:
				if n.IsAwaitGroup {
					return
				}
			}
			walk(v.Elem())
		case reflect.Interface:
			if v.IsNil() {
				return
			}
			walk(v.Elem())
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.CanInterface() {
					walk(f)
				}
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				if e := v.Index(i); e.CanInterface() {
					walk(e)
				}
			}
		}
	}
	walk(reflect.ValueOf(root))
}

// rewriteIdents 把子树里所有 `*Identifier` 从旧名改成新名。
//
// 遮蔽处理：进入一个**自己声明了同名局部**的块时，把该名字从映射里摘掉再往下走
// —— 块内那个 `h` 是新变量，不是组里的绑定，改了就是张冠李戴。
// 判定「声明」只看直接子语句的 LetStatement / MultiAssignStatement 目标 /
// FunctionDefinition，不做控制流敏感分析：组内遮蔽一个 actor 句柄本来就不是
// 值得支持的写法，估宽一点（宁可少改）比猜错方向安全。
func (p *Parser) rewriteIdents(root interface{}, renames map[string]string, visited map[uintptr]bool) {
	if root == nil || len(renames) == 0 {
		return
	}
	var walk func(v reflect.Value, rn map[string]string)
	walk = func(v reflect.Value, rn map[string]string) {
		if !v.IsValid() || len(rn) == 0 {
			return
		}
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() || !v.CanInterface() {
				return
			}
			ptr := v.Pointer()
			if visited[ptr] {
				return
			}
			visited[ptr] = true
			if id, ok := v.Interface().(*Identifier); ok {
				if nn, hit := rn[id.Value]; hit {
					id.Value = nn
				}
				return
			}
			if bs, ok := v.Interface().(*BlockStatement); ok {
				if shadowed := declaredNames(bs); len(shadowed) > 0 {
					copied := false
					var next map[string]string
					for name := range shadowed {
						if _, hit := rn[name]; hit {
							if !copied {
								next = make(map[string]string, len(rn))
								for k, v := range rn {
									next[k] = v
								}
								copied = true
							}
							delete(next, name)
						}
					}
					if copied {
						rn = next
					}
				}
			}
			walk(v.Elem(), rn)
		case reflect.Interface:
			if v.IsNil() {
				return
			}
			walk(v.Elem(), rn)
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.CanInterface() {
					walk(f, rn)
				}
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				if e := v.Index(i); e.CanInterface() {
					walk(e, rn)
				}
			}
		}
	}
	walk(reflect.ValueOf(root), renames)
}

// declaredNames 返回一个块**直接**声明出来的名字集合（用于遮蔽判定）。
func declaredNames(bs *BlockStatement) map[string]bool {
	if bs == nil || len(bs.Statements) == 0 {
		return nil
	}
	out := map[string]bool{}
	for _, st := range bs.Statements {
		switch s := st.(type) {
		case *LetStatement:
			if s.Name != nil && s.Name.Value != "" {
				out[s.Name.Value] = true
			}
		case *MultiAssignStatement:
			for _, t := range s.Targets {
				if id, ok := t.(*Identifier); ok && id.Value != "" {
					out[id.Value] = true
				}
			}
		case *FunctionDefinition:
			if s.Name != "" {
				out[s.Name] = true
			}
		case *ExpressionStatement:
			if co, ok := s.Expression.(*CoExpression); ok && co.Name != nil && co.Name.Value != "" {
				out[co.Name.Value] = true
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// expandProcessSpawns 把 `awy { ... }` 组里的 `pr` 展开成 fork 序列。
//
// 为什么在 LowerSurface 里而不是解析期：`no fmt` 走 SkipLowering，拿的是糖
// AST，必须看到 `pr` 本身；只有 build / checker 这条路径需要展开后的形状。
// 把它放在解析期会让 `no fmt` 把用户的 `pr` 永久改写成 fork 序列。
//
// 为什么按「整组」而不是「逐语句」处理：组尾的 `task-group.wait-all` 必须追加
// 到组的 Statements 末尾，单语句替换够不到那个位置；而 `pr` 的合法性本身就以
// 「位于 awy 组内」为前提，所以组就是天然的展开单位。
//
// 这里自己走一遍 reflect，而不是复用 lowerer：lowerer 的 walk 是按节点类型
// 手写分支的（match / 中缀 / unwrap …），它的 interface 分支只会替换「当前
// 节点」，没有「往父 slice 尾部追加」的能力。这个 pass 只需要找 BlockStatement
// 与 FunctionDefinition，逻辑独立且更短。
//
// 函数上下文必须跟着走：块形态的捕获型别要从 sem.FuncVarTypes[<当前函数>] 查。
// 用错函数名就等于查不到捕获，块里的父侧局部一个都传不进提升函数 —— 症状是
// 提升函数体里报「未定义标识符」，位置在用户没写过的那行。
func (p *Parser) expandProcessSpawns(prog *Program) {
	if prog == nil {
		return
	}
	visited := map[uintptr]bool{}
	var defs []Statement
	// fn 是「当前所在的函数定义」，跟着递归走。捕获检查需要它做两件事：
	// 取参数名（参数也是父侧绑定），以及按源码位置区分「pr 之前已声明的
	// 名字」与「块内自己声明的同名局部」—— FuncVarTypes 是函数级全集，
	// 分不出先后，只有 AST 上的位置能分。
	var walk func(v reflect.Value, curFunc string, fn *FunctionDefinition)
	walk = func(v reflect.Value, curFunc string, fn *FunctionDefinition) {
		if !v.IsValid() {
			return
		}
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() || !v.CanInterface() {
				return
			}
			ptr := v.Pointer()
			if visited[ptr] {
				return
			}
			visited[ptr] = true
			switch n := v.Interface().(type) {
			case *FunctionDefinition:
				// 函数体里的组要用**这个函数**的型别表。函数名与 lowerer /
				// tohir 的 curFunc 是同一个键（sem.FuncVarTypes 的第一层）。
				//
				// 注意嵌套的 `f = () { ... }`（LetStatement + FunctionLiteral）
				// 走的不是这里：它们的函数体继承外层的 curFunc。这是既有行为，
				// 本次不改 —— 改了会让 co 的捕获一起变，超出 D 阶段范围。
				// `pr` 交出端点后的 use-after-move 必须在这里查、且在 walk
				// 展开组之前：展开后 pr 节点被 fork 序列替换，交出点无从辨认。
				p.checkMovedEndpointUses(n)
				if n.Body != nil {
					walk(reflect.ValueOf(n.Body), n.Name, n)
				}
				return
			case *BlockStatement:
				if n.IsAwaitGroup {
					// P6（组内绑定不外泄）必须在展开**之前**：展开会追加新的
					// 绑定，先改名，生成的绑定与改写后的引用才是同一个标识符。
					p.renameGroupBindings(n)
					p.expandProcessGroup(n, curFunc, fn, &defs)
				}
			case *ProcessSpawnStatement:
				// 走到这里 ⇒ 没有任何 `awy` 组吃掉它：展开是按组的**直接**
				// 子语句做的，pid 表与组尾 `task-group.wait-all` 都挂在组上，
				// 深处的 `pr` 没有落点。
				//
				// 组外的那些已经在解析期报过 acgrp01a（作用域问题：放进组里
				// 就好），这里让位不重复。真正需要这一条的是「在组内、却嵌在
				// 条件块/循环体/嵌套块里」的写法 —— 它过去被**静默丢弃**：
				// 进程根本没起，程序照跑，退出码 0。这是最难事后归因的失效
				// 方式，所以必须硬报，并且给出可走的出路（自己开一层组）。
				//
				// 不往 body 里走：这条语句在 tohir 里本来就是丢弃的，它体内
				// 的组也永远不会执行；再展开只会多出一堆用户看不懂的产物。
				if !p.hasDiagAt(n.Token.Line, n.Token.Column, "acgrp01a") &&
					!p.hasDiagAt(n.Token.Line, n.Token.Column, "c0prnest") &&
					!p.hasDiagAt(n.Token.Line, n.Token.Column, "thprnest") {
					p.errorf(n.Token, "acnest01", "E_AC_NESTED",
						"'pr' must be a direct statement of its 'awy { ... }' group: inside a conditional or a loop, open its own 'awy { ... }' group")
				}
				return
			}
			walk(v.Elem(), curFunc, fn)
		case reflect.Interface:
			if v.IsNil() {
				return
			}
			walk(v.Elem(), curFunc, fn)
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if f := v.Field(i); f.CanInterface() {
					walk(f, curFunc, fn)
				}
			}
		case reflect.Slice:
			for i := 0; i < v.Len(); i++ {
				if e := v.Index(i); e.CanInterface() {
					walk(e, curFunc, fn)
				}
			}
		}
	}
	// 捕获检查要用「可写的模块级变量」集合（eacglb01）。它在整棵树上统计
	// 写点，所以必须在任何展开之前算一次 —— 展开会往树里塞合成语句，那些
	// 语句的赋值目标全是 `__ac*` 之类的小写名，不会污染结果，但顺序仍然以
	// 「先看用户写的树」为准更可读。
	p.collectWritableModules(prog)
	walk(reflect.ValueOf(prog), "", nil)

	// 提升函数统一追加在模块末尾。必须先走一遍刚生成的函数体：里面可能还有
	// 嵌套的 `awy`（因而还有 `pr`），而它们从组的 Statements 里被搬走了，
	// 上面的 walk 已经够不到。defs 在循环里可能继续变长，所以用动态长度。
	for i := 0; i < len(defs); i++ {
		walk(reflect.ValueOf(defs[i]), "", defs[i].(*FunctionDefinition))
	}
	// 遍历结束后再入表：途中往 Statements 里 append 会让本轮 reflect 的
	// slice 视图失效（长度被快照，新元素不会出现在这一轮）。
	if len(defs) > 0 {
		prog.Statements = append(prog.Statements, defs...)
	}
}

// foldGroupItIDs 把组内每个任务的块体里的 `it.id()` 折叠成「组内序号」
// （从 1 起，`pr` 与 `co` 共用同一个计数器 —— 设计稿 §7.2）。
//
// 为什么是编译期常量而不是运行期取号：组内第几个任务在编译期完全确定，
// 序号就是它的身份。折叠之后子进程里一个字都不用算，同组的 id 也天然唯一
// 且不受调度顺序影响（运行期自增会按实际启动顺序发号，`co` 的启动时机本身
// 就不确定）。
//
// 两种块形态都要管：`pr { ... }`（ProcessSpawnStatement.Body）与
// `co { ... }`（CoExpression.Call 是 FunctionLiteral）。调用形态
// （`pr f(x)` / `co f(x)`）照样占一个序号，但体内没有块，无处可折。
func foldGroupItIDs(stmts []Statement) {
	taskID := int64(0)
	for _, st := range stmts {
		switch n := st.(type) {
		case *ProcessSpawnStatement:
			taskID++
			if n.Body != nil {
				foldItIDCalls(reflect.ValueOf(n.Body), taskID)
			}
		case *ExpressionStatement:
			co, ok := n.Expression.(*CoExpression)
			if !ok {
				continue
			}
			taskID++
			if fl, ok := co.Call.(*FunctionLiteral); ok && fl.Body != nil {
				foldItIDCalls(reflect.ValueOf(fl.Body), taskID)
			}
		}
	}
}

// expandProcessGroup 展开一个 `awy` 组内的全部 `pr`，并在组尾追加回收。
//
// 展开形状（每条 pr；G = 组号、K = 组内序号）：
//
//	__acargG_K_i = ARG_i                        ; 调用形态：实参在父侧按序预求值
//	__ackeepG_K []ipc.ep = with-cap(m)          ; 子进程保留的端点（捕获/传入）
//	__ackeepG_K.push(EP)                        ; m 条（含 []ipc.ep 逐元素 / struct 逐字段）
//	__acdropG_K []ipc.ep = with-cap(d)          ; 父侧交出的端点（仅 last-handover）
//	__acdropG_K.push(EP)                        ; d 条
//	__acpidG_K = process.process-fork()
//	__acpidG_K == 0 -> {                        ; 子进程
//	    ipc.child-reset(__ackeepG_K)            ; 义务 ①：关掉父侧端点
//	    __set-current-timeout(ms)               ; 可选：#{timeout} 在子进程写 deadline
//	    __acN(caps)  /  f(args)                 ; 跑执行体
//	    __raw-exit(0)                           ; 义务 ②：就地退出（_exit，不冲 stdio）
//	}
//	__acpidG_K > 0 -> {                         ; 父侧（fork 成功才交出）
//	    ipc.parent-drop(__acdropG_K)            ; 父侧交出（义务 ①的另一半）
//	    __acpidsG.push(__acpidG_K)
//	}
//	__acpidG_K < 0 -> { eprint('…fork failed') } ; fork 失败：不 drop、不登记
//	…组内其它语句…
//	__acworstG = task-group.wait-all(__acpidsG) ; 义务 ③：组尾回收 + 取最坏退出码
//	__acworstG != 0 -> { eprint(…) }            ; 义务 ④：子进程崩了要留一行痕迹
//
// 四条义务少一条都会坏，而且都不报错：漏 ① 时兄弟进程互相持有对方的管道，
// 「对端关闭」永远等不到、race 的读者数也不对；漏 ② 时子进程跑完会顺着父侧
// 的组尾替父进程 waitpid；漏 ③ 留一堆僵尸；漏 ④ 时子进程崩溃完全静默（pid
// 非 0 退出没人报，档还是绿的）。
//
// 端点交接的两条细化（2026-12-25）：
//   - keep 与 drop 解耦：keep 是「子进程保留的全部端点」（裸 ipc.ep、[]ipc.ep
//     逐元素、含 ep 字段 struct 逐字段、以及调用形态的实参快照），drop 只含
//     **按移动语义交出**的裸 ipc.ep 名字，且只在「该名字最后一次交接」的 pr
//     上 drop（同组 `pr a(b); pr b(b)` 由后者负责，避免前者提前关掉 fd）。
//   - 调用形态实参在 fork 之前由父侧从左到右求值一次；fork 后父子各求值一次
//     会让副作用翻倍、两边拿到不同值。
func (p *Parser) expandProcessGroup(bs *BlockStatement, curFunc string, fn *FunctionDefinition, defs *[]Statement) {
	if bs == nil || len(bs.Statements) == 0 {
		return
	}
	// it.id() 的折叠先做，而且与「有没有 pr」无关：计数器是组内共用的，
	// `co` 恰恰是最常见的那一侧（纯 co 组一个 pr 都没有）。
	foldGroupItIDs(bs.Statements)
	count := 0
	for _, st := range bs.Statements {
		if _, ok := st.(*ProcessSpawnStatement); ok {
			count++
		}
	}
	if count == 0 {
		return
	}
	g := p.acGroupSeq
	p.acGroupSeq++
	pidsName := fmt.Sprintf("__acpids%d", g)

	// last-handover：反向扫描组内顶层语句，只有「后面既没有同名 pr 交接、
	// 也没有裸重绑」的交接点才由父侧 parent-drop；否则提前关掉 fd 会让后续
	// 交接拿到已关闭/被复用的描述符。
	spawns := make([]*ProcessSpawnStatement, 0, count)
	for _, st := range bs.Statements {
		if as, ok := st.(*ProcessSpawnStatement); ok {
			spawns = append(spawns, as)
		}
	}
	dropAt := make([][]string, len(spawns))
	laterMove := map[string]bool{}
	si := len(spawns) - 1
	for i := len(bs.Statements) - 1; i >= 0; i-- {
		st := bs.Statements[i]
		if as, ok := st.(*ProcessSpawnStatement); ok {
			if si >= 0 && spawns[si] == as {
				var caps []*Parameter
				if as.Body != nil {
					caps = p.closureCaptures(as.Body, curFunc, selfTypeOfFunc(fn))
				}
				for _, name := range p.prMoveNames(as, curFunc, fn, caps) {
					if !laterMove[name] {
						dropAt[si] = append(dropAt[si], name)
					}
					laterMove[name] = true
				}
				si--
			}
			continue
		}
		for _, name := range prBareRebindNames(st) {
			delete(laterMove, name)
		}
	}

	kept := make([]Statement, 0, len(bs.Statements)+count*10+2)
	// pid 表是**组局部**的：组结束就回收，不需要跨组共用一张。
	kept = append(kept, prStepMarkLet(p.synthSliceCapLet(bs.Token, pidsName, "i64", count)))
	k := 0
	for _, st := range bs.Statements {
		if as, ok := st.(*ProcessSpawnStatement); ok {
			kept = append(kept, p.expandOneProcess(as, curFunc, fn, g, k, pidsName, dropAt[k], defs)...)
			k++
			continue
		}
		kept = append(kept, st)
	}
	// 组尾：回收 + 汇报。`wait-all` 返回「最坏退出码」（全好为 0），这里必须
	// **接住**它：只发一条丢弃返回值的调用，子进程崩了就一点痕迹都没有 ——
	// 设计稿 §4「组尾拿到非 0 退出码；eprint 一行，不让档变红」。
	//
	// 不让档变红是刻意的：一次失败的用例不该因为某个 worker 崩了就把整档判红，
	// 用户要看的是断言。汇报也只一行（最坏码），按 pid 逐条打会在并发组里淹掉
	// 真正的输出；要知道哪个 pid 崩了就自己调 `task-group.wait-all`。
	worstName := fmt.Sprintf("__acworst%d", g)
	kept = append(kept, &LetStatement{
		Token:       bs.Token,
		Name:        &Identifier{Token: bs.Token, Value: worstName},
		Value:       p.synthCall(bs.Token, p.synthDot(bs.Token, "task-group", "wait-all"), []Expression{&Identifier{Token: bs.Token, Value: pidsName}}),
		IsSynthetic: true,
	})
	kept = append(kept, &ExpressionStatement{
		Token: bs.Token,
		Expression: &SurfaceMatch{
			Token: bs.Token,
			Arms: []MatchArm{{
				Condition: &InfixExpression{
					Token:    bs.Token,
					Left:     &Identifier{Token: bs.Token, Value: worstName},
					Operator: "!=",
					Right:    &IntegerLiteral{Token: bs.Token, Value: 0},
				},
				Body: &BlockStatement{Token: bs.Token, Statements: []Statement{
					&ExpressionStatement{
						Token: bs.Token,
						Expression: p.synthCall(bs.Token,
							&Identifier{Token: bs.Token, Value: "eprint"},
							[]Expression{&StringLiteral{
								Token: bs.Token,
								Value: fmt.Sprintf("nolang: pr group: a child process exited with a non-zero code {%s}", worstName),
							}}),
					},
				}},
				IsBlockBody: true,
				Pos:         posFromToken(bs.Token),
			}},
		},
	})
	bs.Statements = kept
}

// expandOneProcess 把一条 `pr` 展开成 fork 序列（形状见 expandProcessGroup）。
// dropNames 是 expandProcessGroup 按 last-handover 算出的、本条 pr 负责在父侧
// parent-drop 的移动端点名字（已按源码序去重）。
func (p *Parser) expandOneProcess(as *ProcessSpawnStatement, curFunc string, fn *FunctionDefinition, g, k int, pidsName string, dropNames []string, defs *[]Statement) []Statement {
	tok := as.Token
	out := make([]Statement, 0, 12)
	selfType := selfTypeOfFunc(fn)

	// ① 执行体与端点来源。keep 与 drop 分开收集：
	//   - 裸 `ipc.ep`（调用形态标识符实参 / 块形态捕获）：移动，进 keep 也进 drop；
	//   - 非标识符 `ipc.ep` 实参（h.e / eps[0] / 调用结果）：父侧仍持有其 fd，
	//     只进 keep（实参快照进子进程 child-reset 的保留集），不进 drop；
	//   - `[]ipc.ep` 与含 ep 字段的 struct：共享，逐元素/逐字段进 keep，不进 drop。
	// 调用形态的所有实参先在父侧按从左到右预求值到 __acargG_K_i：fork 之后
	// 父子各求值一次会让副作用翻倍、两边拿到的值还可能不同。
	type prKeepItem struct {
		expr Expression
		typ  string
	}
	var keepItems []prKeepItem
	var callExp Expression
	if as.Body != nil {
		caps := p.checkProcessCaptureBlock(as.Body, curFunc, fn, as.Token)
		fname := fmt.Sprintf("__ac%d", p.acFuncSeq)
		p.acFuncSeq++
		*defs = append(*defs, &FunctionDefinition{
			Token:             tok,
			Name:              fname,
			FuncSignature:     FuncSignature{Parameters: caps},
			Body:              as.Body,
			IsSkipNamingCheck: true,
		})
		args := make([]Expression, 0, len(caps))
		for _, c := range caps {
			if c == nil {
				continue
			}
			args = append(args, &Identifier{Token: c.Token, Value: c.Name})
			if c.Name == "" || c.Type == nil {
				continue
			}
			t := c.Type.String()
			if prIsEpType(t) || prIsEpSliceType(t) || len(p.prStructEpFields(t)) > 0 {
				keepItems = append(keepItems, prKeepItem{expr: &Identifier{Token: c.Token, Value: c.Name}, typ: t})
			}
		}
		callExp = p.synthCall(tok, &Identifier{Token: tok, Value: fname}, args)
	} else if ce, ok := as.Call.(*CallExpression); ok && ce != nil {
		newArgs := make([]Expression, 0, len(ce.Arguments))
		for i, a := range ce.Arguments {
			at := p.prExprTypeString(a, curFunc, fn, selfType)
			tmpName := fmt.Sprintf("__acarg%d_%d_%d", g, k, i)
			out = append(out, prStepMarkLet(&LetStatement{
				Token:       tok,
				Name:        &Identifier{Token: tok, Value: tmpName},
				Value:       a,
				IsSynthetic: true,
			}))
			tmp := &Identifier{Token: tok, Value: tmpName}
			newArgs = append(newArgs, tmp)
			if id, ok := a.(*Identifier); ok && id.Value != "" && prIsEpType(at) {
				keepItems = append(keepItems, prKeepItem{expr: tmp, typ: at})
				continue
			}
			if prIsEpType(at) || prIsEpSliceType(at) || len(p.prStructEpFields(at)) > 0 {
				keepItems = append(keepItems, prKeepItem{expr: tmp, typ: at})
			}
		}
		callCopy := *ce
		callCopy.Arguments = newArgs
		callExp = &callCopy
	} else {
		// parser 已保证 Call 是调用；走到这里只可能是 AST 被别处改写，
		// 与其静默生成一个空分支，不如让展开退回「无端点」。
		callExp = as.Call
	}

	keepName := fmt.Sprintf("__ackeep%d_%d", g, k)
	pidName := fmt.Sprintf("__acpid%d_%d", g, k)
	dropName := fmt.Sprintf("__acdrop%d_%d", g, k)

	// ② keep 表。空表也建：`child-reset` 要靠它表达「一个都不留」，
	//   缺了这一步子进程会攥着父侧全部端点。
	out = append(out, prStepMarkLet(p.synthSliceCapLet(tok, keepName, "ipc.ep", len(keepItems))))
	for _, ki := range keepItems {
		out = append(out, p.prKeepStmtsFor(tok, keepName, ki.expr, ki.typ, g, k, len(out))...)
	}

	// ③ drop 表（父侧要 parent-drop 的移动端点）。在 fork 之前建好，避免
	//   fork 之后变量被重绑/求值时两边看到不同的表。
	if len(dropNames) > 0 {
		out = append(out, prStepMarkLet(p.synthSliceCapLet(tok, dropName, "ipc.ep", len(dropNames))))
		for _, dn := range dropNames {
			out = append(out, prStepMarkExpr(&ExpressionStatement{
				Token: tok,
				Expression: p.synthCall(tok, p.synthDot(tok, dropName, "push"),
					[]Expression{&Identifier{Token: tok, Value: dn}}),
			}))
		}
	}

	// ④ fork
	out = append(out, prStepMarkLet(&LetStatement{
		Token:       tok,
		Name:        &Identifier{Token: tok, Value: pidName},
		Value:       p.synthCall(tok, p.synthDot(tok, "process", "process-fork"), nil),
		IsSynthetic: true,
	}))

	// ⑤ 子进程分支：清场 → 写 deadline（可选）→ 跑执行体 → 就地退出。
	//
	// timeout 必须写在 fork 之后：父侧拿到的是 pid，不是 task handle；而且 fork
	// 之后的进程内存已分叉，父侧写 deadline 子进程根本看不到。这里写的进程级
	// 槽由 it.cancelled() / async.cancelled() 读取，与 co 的 task deadline 等价。
	//
	// 退出必须走 `_exit`（__raw-exit）：libc `exit` 会 flush 从父进程继承来的
	// stdio 缓冲、跑 atexit 处理器 —— 子进程会把父侧未刷出的输出再吐一遍。
	childStmts := []Statement{
		&ExpressionStatement{
			Token: tok,
			Expression: p.synthCall(tok, p.synthDot(tok, "ipc", "child-reset"),
				[]Expression{&Identifier{Token: tok, Value: keepName}}),
		},
	}
	if as.TimeoutMs > 0 {
		childStmts = append(childStmts, &ExpressionStatement{
			Token: tok,
			Expression: p.synthCall(tok,
				&Identifier{Token: tok, Value: "__set-current-timeout"},
				[]Expression{&IntegerLiteral{Token: tok, Value: as.TimeoutMs}}),
		})
	}
	childStmts = append(childStmts,
		&ExpressionStatement{Token: tok, Expression: callExp},
		&ExpressionStatement{
			Token: tok,
			Expression: p.synthCall(tok, &Identifier{Token: tok, Value: "__raw-exit"},
				[]Expression{&IntegerLiteral{Token: tok, Value: 0}}),
		},
	)
	out = append(out, prStepMarkExpr(&ExpressionStatement{
		Token: tok,
		Expression: &SurfaceMatch{
			Token: tok,
			Arms: []MatchArm{{
				Condition: &InfixExpression{
					Token:    tok,
					Left:     &Identifier{Token: tok, Value: pidName},
					Operator: "==",
					Right:    &IntegerLiteral{Token: tok, Value: 0},
				},
				Body:        &BlockStatement{Token: tok, Statements: childStmts},
				IsBlockBody: true,
				Pos:         posFromToken(tok),
			}},
		},
	}))

	// ⑥ 父侧分支：fork 成功（pid > 0）才交出移动端点并登记 pid；fork 失败
	//   （pid < 0）时没有子进程接管任何 fd，父侧绝不能 drop，也不能把负 pid
	//   登记进 pid 表 —— 留一行 stderr 痕迹。
	parentStmts := make([]Statement, 0, 2)
	if len(dropNames) > 0 {
		parentStmts = append(parentStmts, &ExpressionStatement{
			Token: tok,
			Expression: p.synthCall(tok, p.synthDot(tok, "ipc", "parent-drop"),
				[]Expression{&Identifier{Token: tok, Value: dropName}}),
		})
	}
	parentStmts = append(parentStmts, &ExpressionStatement{
		Token: tok,
		Expression: p.synthCall(tok, p.synthDot(tok, pidsName, "push"),
			[]Expression{&Identifier{Token: tok, Value: pidName}}),
	})
	out = append(out, prStepMarkExpr(&ExpressionStatement{
		Token: tok,
		Expression: &SurfaceMatch{
			Token: tok,
			Arms: []MatchArm{
				{
					Condition: &InfixExpression{
						Token:    tok,
						Left:     &Identifier{Token: tok, Value: pidName},
						Operator: ">",
						Right:    &IntegerLiteral{Token: tok, Value: 0},
					},
					Body:        &BlockStatement{Token: tok, Statements: parentStmts},
					IsBlockBody: true,
					Pos:         posFromToken(tok),
				},
				{
					Condition: &InfixExpression{
						Token:    tok,
						Left:     &Identifier{Token: tok, Value: pidName},
						Operator: "<",
						Right:    &IntegerLiteral{Token: tok, Value: 0},
					},
					Body: &BlockStatement{Token: tok, Statements: []Statement{
						&ExpressionStatement{
							Token: tok,
							Expression: p.synthCall(tok,
								&Identifier{Token: tok, Value: "eprint"},
								[]Expression{&StringLiteral{
									Token: tok,
									Value: "nolang: pr group: fork failed",
								}}),
						},
					}},
					IsBlockBody: true,
					Pos:         posFromToken(tok),
				},
			},
		},
	}))
	return out
}

// synthCall 造 `fn(args...)`。
func (p *Parser) synthCall(tok lexer.Token, fn Expression, args []Expression) *CallExpression {
	return &CallExpression{Token: tok, Function: fn, Arguments: args}
}

// synthDot 造 `recv.prop`。
func (p *Parser) synthDot(tok lexer.Token, recv, prop string) *DotExpression {
	return &DotExpression{
		Token:    tok,
		Receiver: &Identifier{Token: tok, Value: recv},
		Property: prop,
	}
}

// synthSliceCapLet 造 `name []T = with-cap(n)`。型别必须显式写出：
// `with-cap` 是内建，结果型别由赋值左侧推断，没有左侧就没有型别。
func (p *Parser) synthSliceCapLet(tok lexer.Token, name, elem string, cap int) *LetStatement {
	return &LetStatement{
		Token: tok,
		Name:  &Identifier{Token: tok, Value: name},
		Type:  &SliceType{Token: tok, Elem: &NamedType{Value: elem}},
		Value: p.synthCall(tok, &Identifier{Token: tok, Value: "with-cap"},
			[]Expression{&IntegerLiteral{Token: tok, Value: int64(cap)}}),
		IsSynthetic: true,
	}
}

// closureCaptures 返回 `pr { ... }` 块引用的、**当前函数**的局部名，按源序，
// 型别取自解析期的 sem.FuncVarTypes。
//
// 判据与 tohir 的 coClosure 一致：块内自己声明的名字遮蔽外层，不算捕获；
// 型别查不到的名字直接丢掉 —— 它们多半是函数名 / 模块名 / 全局，由后续按
// 顶层解析（`ipc` 模块、`exit` 这类正走这条路）。
//
// selfType 是「当前函数若是方法，其接收者型别」，否则为空。方法体里的
// `.field` / `.method()` 在 AST 上是 `self.<...>`（expr.go 的 DOT 分支），而
// `self` 不是局部变量、FuncVarTypes 里没有它 —— 不单独补一项，块里的 `.n`
// 在提升函数里就找不到接收者，MIR 报 `[m1rcg000] NoVal`。
func (p *Parser) closureCaptures(body *BlockStatement, curFunc, selfType string) []*Parameter {
	if body == nil || p.sem == nil {
		return nil
	}
	local := map[string]bool{}
	walkValue(reflect.ValueOf(body), func(n Node) {
		// 块内**自己声明**的名字不是捕获。两种声明形状都要收：`x = ...`
		//（LetStatement）与 `a, b = f()`（MultiAssignStatement）。漏了后者会
		// 把块内的多值绑定当成父侧变量传进来 —— 于是 `__acN(body, st, b)`
		// 的参数里出现两个在调用点根本不存在的名字，报「未定义标识符」，
		// 位置还落在用户没写过的合成语句上。
		switch s := n.(type) {
		case *LetStatement:
			if s.Name != nil {
				local[s.Name.Value] = true
			}
		case *MultiAssignStatement:
			for _, t := range s.Targets {
				if id, ok := t.(*Identifier); ok && id.Value != "" {
					local[id.Value] = true
				}
			}
		}
	}, map[Node]bool{})
	var out []*Parameter
	seen := map[string]bool{}
	selfSeen := false
	walkValue(reflect.ValueOf(body), func(n Node) {
		id, ok := n.(*Identifier)
		if !ok || id.Value == "" || local[id.Value] || seen[id.Value] {
			return
		}
		// 接收者：见函数头注释。`self` 本来就是块体里的写法（`.n` 折出来的
		// 就是 `self.n`），形参沿用同一个名字即可 —— 调用点在父函数里也正是
		// 这个名字。**不要**改成内部名：AST 是共享的，改名会漏进 `no fmt`。
		if id.Value == "self" && selfType != "" {
			selfSeen = true
			return
		}
		ts, found := p.sem.FuncVarType(curFunc, id.Value)
		if !found || ts == "" {
			return
		}
		t := typeFromInferredString(ts)
		if t == nil {
			return
		}
		seen[id.Value] = true
		out = append(out, &Parameter{Token: id.Token, Name: id.Value, Type: t})
	}, map[Node]bool{})
	if selfSeen {
		if t := typeFromInferredString(selfType); t != nil {
			// 接收者排第一：与 ABI 的 `self` 位置一致，读生成代码时不用来回找。
			out = append([]*Parameter{{Token: body.Token, Name: "self", Type: t}}, out...)
		}
	}
	return out
}

// DesugarSurfaceMatchesPlain is the js/wasm re-home entry point (design doc §5
// P7). It expands every deferred SurfaceMatch into the SAME core-AST IfExpression
// chain the main pipeline gets, but the chain carries NO match-specific fields
// (MatchedExpr / RangePattern / EqualityPattern / OptionPatterns / ValuePatterns /
// RawCond / DotValBody) and NO RTFlag — only Condition / Consequence /
// Alternative, exactly what the js/wasm backends consume. This decouples the
// experimental js/wasm backends from buildMatchDesugar / emitSubjectMatchAST, so
// P7 can delete the legacy desugar without touching them.
//
// Type-destructuring matches are routed through buildTypeMatchDesugar unchanged:
// it emits a nil-Condition IfExpression that only the MIR static-dispatch path can
// lower, so js/wasm already cannot handle them — re-homing them is out of scope.
func (p *Parser) DesugarSurfaceMatchesPlain(prog *Program) {
	if prog == nil {
		return
	}
	l := &lowerer{p: p, visited: map[uintptr]bool{}, declaredLocals: map[string]bool{}, skipCollectLocalTypes: true}
	l.walk(reflect.ValueOf(prog))
}

// desugarSurfaceMatchToIfExpr lowers a *SurfaceMatch to the core-AST IfExpression
// chain, consuming the IR-agnostic resolve layer + the field-less plain emitters.
// It is the SINGLE desugar path shared by the parser walk (lowerSurfaceMatch), the
// experimental js/wasm backends (DesugarSurfaceMatchesPlain), and every internal
// caller that synthesises a match (unwrap guards, capture propagation, index
// defaulting, …). P7 (design doc §5) deleted the legacy buildMatchDesugar /
// emitSubjectMatchAST / desugarSurfaceMatch that this now subsumes; the result
// carries only Condition/Consequence/Alternative, which is all the IfExpression
// consumers (ASTToHIR's case *IfExpression, the js/wasm backends) read.
func (p *Parser) desugarSurfaceMatchToIfExpr(sm *SurfaceMatch) Expression {
	if sm.Matched == nil {
		if plan := p.resolveBareMatchPlan(sm.Token, sm.Arms); plan != nil {
			return p.emitMatchIfPlain(sm.Token, plan)
		}
		return nil
	}
	if ident, ok := sm.Matched.(*Identifier); ok {
		t := p.matchSubjectUnionType(p.curFuncName, ident.Value)
		if !hasOptionMatchArm(sm.Arms) &&
			(p.isUnionType(t) || p.armsCarryTypePatterns(sm.Arms)) {
			return p.buildTypeMatchDesugar(sm, t)
		}
	}
	if prep := p.resolveSubjectMatch(sm); p.subjectMatchDirectHIR(prep) {
		return p.emitSubjectMatchPlain(prep)
	}
	return nil
}

type lowerer struct {
	p           *Parser
	visited     map[uintptr]bool    // 指標去重：AST 有共享節點（如 MatchedExpr），避免重複遍歷
	curFuncName string              // current function being lowered, for function-scoped VarType lookup
	curFuncDef  *FunctionDefinition // current function definition, for result param lookup
	optTmpSeq   int                 // 單調計數器：為 compound `?=` 的 __opt_N 暫存變數產生全函式唯一名
	capTmpSeq   int                 // 單調計數器：為捕獲賦值的 __cap_N 暫存變數產生全函式唯一名
	// captureRewritten 記錄 buildCaptureChain 產本的「最終賦值」語句指標。
	// AST 軌就地改寫後 walker 會繼續走訪取代節點；若不標記，最內層的
	// `name = __cap_N <op> rhs` 仍含 option 運算元，會被 maybeCaptureOptionAssign
	// 再次判定為可捕獲而無限外擴（HIR 軌不改寫 AST，故只在 AST 軌出現）。
	captureRewritten map[*LetStatement]bool
	// declaredLocals 記錄「本函式內已經出現過的 LetStatement 目標名」，按 walk
	// 順序累積。用途有二：
	//  1. 判斷捕獲目標是否為首次宣告 —— 只有首次宣告才需要補 `a ?T = nil`
	//     預宣告；對已存在的變數再發一次預宣告會摧毀它的既有值（`a = a + b / c`
	//     的 RHS 在 ok 臂才求值，預宣告先把 a 清成 nil，RHS 就讀到 nil）。
	//  2. 語義表（VarTypes）不記錄由字面量推斷出的型別（`mi = 0.0`），單靠它
	//     判斷「是否已宣告」會漏判，故這裡自行記錄。
	declaredLocals map[string]bool
	// analysisOnly 為 true 時，walker 只跑推斷型別分析（推斷 option／plain
	// 型別並寫入 Program.Sem 的 InferredType side-table），不做任何結構性改寫
	//（不替換 SurfaceMatch / UnwrapAssign / IndexExpression / LetStatement）。
	// 由 prepareInferredTypes 用於 SkipLowering 路徑下補齊側表，使
	// ASTToHIR / checker / formatter 看到與降糖路徑同樣的 ?T 事實。
	analysisOnly bool
	// warnMatchArms 為 true 時，analysisOnly 的走訪會在每個 SurfaceMatch
	// 上多跑一次「`->` 臂不可達」判定（parser/match_warn.go）。診斷已從降糖
	// 迴圈搬出來，故它對兩種形態都成立——見該檔案頂部的說明。
	warnMatchArms bool
	// deferMatchDesugar 為 true 時，walk 遇到介面欄位中的 *SurfaceMatch 不立即
	// 展開為 IfExpression 鏈，而是遞迴走訪其子節點（讓 arms 內的其它糖節點
	// UnwrapAssign / IndexExpression / LetStatement 仍在本輪 lowering 展開），
	// 把 SurfaceMatch→IfExpression 的展開延後到獨立的 DesugarSurfaceMatches pass。
	// 這是 S1 遷移的一步：使 match 降糖成為一個可單獨移除的 pass（未來 checker /
	// transpiler / H0 直接消費 SurfaceMatch 時即可刪除），且對 build/transpiler
	// 的 ~20 個 walker 零改動（它們仍看到 IfExpression 樹）。
	deferMatchDesugar bool
	// skipCollectLocalTypes 為 true 時，walk 在進入 FunctionDefinition 時不重跑
	// collectLocalTypes（避免 idxLocalTypes 副表被寫入兩次、因 Go map 迭代順序
	// 非確定而與單趟 lowering 產生差異）。專為 DesugarSurfaceMatches 第二階段：
	// 第一階段 lowerProgram 已經跑過 collectLocalTypes 並填好 idxLocalTypes，第二
	// 階段只需要補上 match 降糖，不該再動這張副表。其它糖節點展開與語義推斷仍照常
	// 進行（buildMatchDesugar 需要 p.sem.FuncVarType 等副表，必須保留）。
	skipCollectLocalTypes bool
	// skipSugarExpand 為 true 時，walk 遇到 UnwrapAssign / index-out / 結構捕獲
	// 等糖節點不做「原地展開回寫 AST」(v.Set 替換成 BlockStatement / match /
	// __cap_N)，只遞迴走訪其子節點；展開改由下游負責：LLVM 路徑由 H0 (ASTToHIR)
	// 直接把糖節點降成基礎 HIR，js/wasm 路徑由 DesugarSurfaceMatchesPlain 的泛化
	// 兜底 pass 展開成核心 AST。這是 S3 的目標：消除 parser 端 AST 回寫成本，以及
	// 「展開後整棵 AST 再整體轉 HIR」的冗餘轉換。注意：側表推斷（?T / 捕獲 inner
	// 型別）仍照常進行——checker / H0 需要這些事實。
	skipSugarExpand bool
	// resultNameOverride 非空時，lowerUnwrapAssign 用它作為 option 結果參數名，
	// 不再從 curFuncDef.Results 探測。H0 直出（tohir.go 的 lowerUnwrapAssignToHIR）
	// 用它傳入 hirConv.curResultName（funcLike 從 sig.Results 提取的 ?T 結果名），
	// 因為 H0 侧沒有 curFuncDef。
	resultNameOverride string

	// blockMatchSubject 非空時，這個 lowerer 正在展開被陳述層級塊 match
	// `{ body }: { arms }` 捕捉的 `?=`。lowerUnwrapAssign 會把「上拋目標」
	// 改成這個合成 subject（而非函式的 ?T 結果參數，見「最近的塊 match 捕捉」
	// 語意），且 nil/err 臂只寫入 subject、**不 return** —— 停止塊主體改由
	// block_match.go 的 `if __bm_N == nil` 守衛負責。
	blockMatchSubject string
	// unwrapTmpOverride 覆寫 `__unwrap_<line>`：同一行有兩個 `?=` 時這個
	// 名字會撞名，塊 match 改由 parse-time Subject 派生唯一名。
	// （`__match_subj_<line>_<col>` 已含欄位，不需覆寫。）
	unwrapTmpOverride string
}

var surfaceMatchPtrType = reflect.TypeOf((*SurfaceMatch)(nil))
var unwrapAssignPtrType = reflect.TypeOf((*UnwrapAssignStatement)(nil))
var statementIfaceType = reflect.TypeOf((*Statement)(nil)).Elem()

// walk 遞迴遍歷任意 AST 值。替換點是「介面欄位/介面切片元素中裝的 *SurfaceMatch」——
// AST 中 Expression/Statement 均以介面持有，且所有節點實作皆為指標，
// 因此經由指標 Elem() 抵達的介面欄位一定可設置（CanSet）。
func (l *lowerer) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		ptr := v.Pointer()
		if l.visited[ptr] {
			return
		}
		l.visited[ptr] = true
		l.walk(v.Elem())
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		// 陳述層級塊 match `{ body }: { arms }`。
		//
		// LLVM 主管線（skipSugarExpand）：**絕不 descend 進 Body**。D9 下標目標
		// `a[i] ?= v`（uas.Name == nil）在下方的 :420 會被 v.Set 原地改寫，而
		// H0 讀的是同一份 *Program；降進去會污染糖 AST。展開全權交給 H0 的
		// case *BlockMatchStatement。
		//
		// js/wasm（DesugarSurfaceMatchesPlain）：在原地換成展開後的核心 AST，
		// 再走一次 walk，讓合成的 SurfaceMatch 也降成 IfExpression 鏈。
		if v.Elem().Type() == blockMatchPtrType {
			if l.skipSugarExpand {
				return
			}
			if !l.analysisOnly && v.CanSet() {
				bm := v.Interface().(*BlockMatchStatement)
				if expanded := expandBlockMatch(l.p, bm, l.resultNameOverride); expanded != nil {
					v.Set(reflect.ValueOf(expanded))
					l.walk(v)
				}
				return
			}
			// analysisOnly：只收集推斷事實，不做任何結構改寫。
			l.walk(v.Elem())
			if l.warnMatchArms {
				// 塊 match 的 SurfaceMatch.Matched 保持 nil（no fmt 依此印 bare `{`），
				// 不會走 warnUnreachableArms；這裡直接以合成主體的 ?i64 型別檢查同一規則。
				bm := v.Interface().(*BlockMatchStatement)
				if bm.Match != nil && len(bm.Match.Arms) > 0 {
					l.checkUnreachableArms(bm.Match, "?i64", false, false, nil)
				}
			}
			return
		}
		// 運算符重載派發（post-order）：先遞迴把子節點（如巢狀 `a + b`、
		// `(a + b) * c`）降成 method-call，再嘗試把「本節點」的 `x OP y`
		// 重寫為 `x._op(y)`。僅 build 路徑（非 analysisOnly）改寫 AST；
		// fmt / LSP 的 analysisOnly 路徑跳過，保留 `a + b` 原樣輸出，
		// 故格式化源碼不受影響。
		if _, ok := v.Elem().Interface().(*InfixExpression); ok {
			l.walk(v.Elem()) // 先降子節點
			if !l.analysisOnly && v.CanSet() {
				if repl, ok := l.maybeDesugarInfix(v); ok {
					v.Set(reflect.ValueOf(repl))
				}
			}
			return
		}
		if v.Elem().Type() == surfaceMatchPtrType && v.CanSet() {
			if l.analysisOnly {
				// warnMatchArms 模式：由 warnMatchArmsPass 自行走訪子節點
				//（順序與 lowerSurfaceMatch 一致），並在最後做本層判定。
				if l.warnMatchArms {
					l.warnMatchArmsPass(v.Interface().(*SurfaceMatch))
					return
				}
				// 推斷模式：仍遞迴走訪 children 以便覆蓋其中的 LetStatement，
				// 但不替換 SurfaceMatch 為 IfExpression 鏈。
				l.walk(v.Elem())
				return
			}
			if l.deferMatchDesugar {
				// S1 flip (2026-10-17): the default pipeline now KEEPS the
				// SurfaceMatch node (H0 desugars it at ASTToHIR via
				// desugarSurfaceMatch). We still recurse into its children so nested
				// sugar (UnwrapAssign / IndexExpression / LetStatement) inside the
				// arms is lowered now; nested SurfaceMatch nodes are left for the
				// separate expand pass (js/wasm) or H0.
				//
				// We must ALSO run the parser-side pre-checks here (previously only
				// done inside lowerSurfaceMatch/desugarSurfaceMatch), so `it`-
				// validation and enum destructuring bindings still fire on the sugar
				// path. Guarded by sm.PreChecked to avoid double-reporting when the
				// same node is later expanded by js/wasm / H0.
				if sm, ok := v.Elem().Interface().(*SurfaceMatch); ok {
					if !sm.PreChecked {
						l.preRegisterEnumArmBindings(sm)
						l.rejectItInNonOkArm(sm)
						sm.PreChecked = true
					}
				}
				l.walk(v.Elem())
				return
			}
			sm := v.Interface().(*SurfaceMatch)
			if lowered := l.lowerSurfaceMatch(sm); lowered != nil {
				v.Set(reflect.ValueOf(lowered))
			} else {
				v.Set(reflect.Zero(v.Type()))
			}
			return
		}
		if v.Elem().Type() == unwrapAssignPtrType && v.CanSet() {
			uas := v.Interface().(*UnwrapAssignStatement)
			// UnwrapAssignStatement 一律展開為 BlockStatement（編譯器需要展開後的
			// IR）。formatter 現走糖 AST（SkipLowering），不經此路徑，故不再需要
			// SkipUnwrapLowering 跳過——該旗標已隨 §4.3 刪除。
			if l.analysisOnly {
				l.walk(v.Elem())
				return
			}
			// S3：LLVM 路徑（skipSugarExpand=true）不再原地展開——H0 (ASTToHIR 的
			// case *UnwrapAssignStatement → lowerUnwrapAssignToHIR) 直接把糖節點降成
			// 基礎 HIR，checker 亦已糖感知（checker.go 多處 case *UnwrapAssignStatement）。
			// 仍呼叫 lowerUnwrapAssign 執行校驗（resultName 檢查、rhsDefinitelyNonOption、
			// 型別副表推斷），但**丟棄**展開結果——不 v.Set 回寫 AST。這是 S3 的核心：
			// 側表推斷與診斷在 walk 進行，結構展開在 H0。
			// 限無廣義目標（Name != nil 或裸形態 `?= expr`，Target == nil）：
			// 下標/欄位目標（Target != nil，D9 寫入側 `a[i] ?= v`）H0 尚不支援，
			// 暫時仍走原展開。
			if l.skipSugarExpand && uas.Target == nil {
				l.walk(v.Elem())
				// 執行 lowerUnwrapAssign 以收集診斷與型別副表事實，但不回寫。
				l.lowerUnwrapAssign(uas)
				return
			}
			lowered := l.lowerUnwrapAssign(uas)
			if lowered != nil {
				// UnwrapAssignStatement 降級為 BlockStatement（Statement）。
				// 若此節點位於 Statement 介面欄位（如 BlockStatement.Statements
				// 元素），可直接替換；若位於 Expression 介面欄位（如 ?= 被當作
				// 值使用，屬非法用法），BlockStatement 無法賦回 Expression 介面，
				// 此時發出解析錯誤並清零，避免 reflect.Set panic。
				if v.Type() == statementIfaceType {
					v.Set(reflect.ValueOf(lowered))
				} else {
					l.p.saveErrorf("7t6loa4e", "line %d, column %d: `?=` is a statement operator and cannot be used as an expression",
						uas.Token.Line, uas.Token.Column)
					v.Set(reflect.Zero(v.Type()))
				}
			} else {
				v.Set(reflect.Zero(v.Type()))
			}
			return
		}
		l.walk(v.Elem())
	case reflect.Slice, reflect.Array:
		for i := 0; i < v.Len(); i++ {
			// D11：`#{index-out=DEF}` 已移除，安全索引只剩 option 自動傳播：
			// option 回傳函式內的裸 `x = v[5]`（arr/vec）→ 視為 `x ?= v[5]`，
			// 越界時向上傳播錯誤。
			replaced := false
			if v.Index(i).CanSet() {
				stmt := v.Index(i).Interface()
				// carryFrom 保存「未展開」的外層陳述：行註解（`#{overflow=...}`）
				// 掛在最外層陳述上（side-table 條目或 OverflowMode 欄位），
				// desugar 產生取代節點後必須由它把模式帶過去，否則註解失效。
				var carryFrom Node
				if n, isNode := stmt.(Node); isNode {
					carryFrom = n
				}
				// 展開 ExpressionStatement → AssignExpression：索引寫入
				//（`k[i] = key[i]`、`obj.field = arr[i]`）在 AST 上為
				// ExpressionStatement 包裹 AssignExpression；取出內層節點並把外層
				// 攜帶的泛型註解（如 `#{overflow=...}`）一併轉掛，使下游 pass
				// 能在正確節點上讀到 side-table。
				if es, ok := stmt.(*ExpressionStatement); ok {
					if l.p.sem != nil {
						if anns := l.p.sem.RawAnnotationsOf(es); len(anns) > 0 {
							switch tgt := es.Expression.(type) {
							case *AssignExpression:
								// 一筆就夠：`SetRawAnnotations` 寫的是節點本身
								// （`AnnotatedNode.Annotations`），`AnnotationsOf` 與
								// `RawAnnotationsOf` 讀的是同一份存儲。Stage 3 時代
								// 還要補 `ns.Annotations`（因 ResolveProgram 只對解析期
								// 直接收過註解的節點回填，而內層 ae 是 lowering 才有的），
								// 現在不存在這個差異。
								l.p.sem.SetRawAnnotations(tgt, anns)
								stmt = tgt
							case *SurfaceMatch:
								// place-match 主體是內層 SurfaceMatch；外層
								// ExpressionStatement 攜帶的泛型註解轉掛到 sm，
								// 使 buildMatchDesugar / rewriteItPlaceWrites 能讀到。
								l.p.sem.SetRawAnnotations(tgt, anns)
							}
						}
					}
				}
				// D11：徹底移除 `#{index-out=DEF}` 註解（parseAnnotationBody 對任何
				// 殘留的 index-out 鍵直接報錯 idxourmv）；安全索引預設值降糖
				//（maybeIndexOutAssign / desugarIndexOutReads）與相關函式已刪除。
				// 下方捕獲 / 推斷 pass 保持不變。
				// analysisOnly 模式（prepareInferredTypes）：推斷分析由 inferOptionArith
				// + maybeCaptureOptionAssign 內的 synthesizeNullableType 完成。
				// 有號整數 `/` `%` 本身就會產生 option（除零/溢出時為 err），
				// 因此以普通 `=` 綁定其結果時，變數型別必然是 `?T`：無需用戶
				// 顯式標註，在此就地補上推斷出的註解（等同寫 `q ?int = a / b`），
				// 讓下游 checker（ovfhndld / ovf-int-default）與 MIR（typeHint →
				// 除零守衛）走已驗證的顯式路徑。
				// fmt 路徑跳過，formatter 永遠看不到合成註解。
				// analysisOnly 模式下**必須**執行：對 SkipLowering 路徑補齊
				// `?T` 推斷事實，使 ASTToHIR 產生與預設路徑一致的 Type ID。
				// SkipUnwrapLowering 旗標已隨 §4.3 刪除，option 算術推斷在此一律進行。
				arithRoot := false
				if ls, ok := stmt.(*LetStatement); ok {
					// 本地 tagged-enum 構造器綁定（`value = integer(5)`）的型別要發布到
					// InferredType/VarTypes，否則後續 `value: { integer(iv) -> ... }` 的
					// 主語無型別，降糖退化成 `value === integer` 比較鏈而非 enum tag 匹配。
					if ls.Type == nil && ls.Value != nil {
						if call, ok := unwrapLowerExpr(ls.Value).(*CallExpression); ok {
							if et := l.p.enumConstructorType(call); et != "" {
								l.publishInferredType(ls, et)
							} else if et := l.inferAsyncChanCallType(call); et != "" {
								l.publishInferredType(ls, et)
							}
						}
					}
					arithRoot = l.inferOptionArith(ls)
					// 值位 match 的結果也是一個 plain 綁定：`x = opt: { ok -> it  -> 0 }`
					// 的 x 是 option payload（如 i64），不是 option。此前這條綁定完全
					// 沒進語義副表，於是緊接著的 `y-opt = x % b` 推不出 ?i64，下一次
					// match 的 `let it` 無型別、MIR 零填 ⇒ 連續兩段值位 match 的第二段
					// 永遠得到 0（tmp/zz-valmatch/q1-consec.no 實測）。補上型別登記後
					// 型別鏈即可延續，與 checker 的 inferExprType(SurfaceMatch) 口徑一致。
					l.inferValueMatchResult(ls)
					// 位元／移位運算的結果是 plain 整數，但仍是後續算術的「型別來源」：
					// `c = a & 255` 之後 `rem-opt = c % 10` 需要知道 c 是 i64。
					l.inferBitwiseResult(ls)
					// 無 `#{overflow=error}` 的浮點算術結果是 plain f64/f32（IEEE），
					// 同樣要登記：否則 `c = a + b`（f64）在 sem 裡查不到型別，
					// `c: { ok -> it }` 的 optmism1 被跳過、match 靜默不進任何臂。
					l.inferPlainFloatArith(ls)
					// 純別名綁定（`label-len = len-byte`）也要登記型別：它是
					// 型別鏈的一環，缺了會讓後續混合算術推不出 option（見
					// inferAliasType 註解）。
					l.inferAliasType(ls)
				}
				// 捕獲賦值：`a = b + c / d` 之類「普通 `=` 綁定含可錯源的運算式」
				// 就地改寫為捕獲（a 推斷為 ?T，nil/err 存進 a，流程繼續）。
				// 必須排在 inferOptionArith 之後：根為算術的情形由它處理。
				// analysisOnly 模式：仍呼叫以執行內部的 synthesizeNullableType
				// 推斷；該函式已被加上 `if l.analysisOnly { return nil }` 提早出口，
				// 不會建構取代節點。
				// SkipUnwrapLowering / SkipSafeIndexLowering 旗標已隨 §4.3 刪除，
				// 捕獲賦值在此一律進行。
				//
				// arithRoot 必須**在此處**由 inferOptionArith 的當次回傳值帶入，
				// 不能改成進副表再讀回：判據依賴 `signedIntOperandType` 當下可見的
				// 型別集合，而 inferOptionArith 自己會 setVarType 改動那份集合
				//（`x = x + 1` 自引用），重算會得到不同答案。
				if ls, ok := stmt.(*LetStatement); ok && !replaced {
					if repl := l.maybeCaptureOptionAssign(ls, arithRoot); !l.analysisOnly && repl != nil {
						l.carryOverflowAnnotation(carryFrom, repl)
						v.Index(i).Set(reflect.ValueOf(repl))
						replaced = true
					}
				}
				// 按 walk 順序登記使用者寫下的宣告名（必須在捕獲 pass 之後：
				// 捕獲 pass 要判斷的是「本陳述之前」是否已宣告同名變數，才能決定
				// 要不要補 `a ?T = nil` 預宣告。對已存在的變數補預宣告會先把它的
				// 值清成 nil，`a = a + b / c` 的 RHS 在 ok 臂才求值，就讀到 nil）。
				// 合成陳述（desugar 產物）不算使用者宣告。
				if ls, ok := stmt.(*LetStatement); ok && ls.Name != nil && !ls.IsSynthetic {
					l.declaredLocals[ls.Name.Value] = true
				}
				// 多返回值解構（`q, r = a.div-mod(b)`）：把每個目標按被呼叫者宣告的
				// 回傳型別順位登記進函數作用域型別表。缺這一步，之後 `q % b` 的
				// 運算符重載探測（resolveReceiverType → FuncVarType）查不到 `q`，
				// 便放棄改寫；InfixExpression 一路活到 MIR，對結構體 emit 原生
				// srem／add —— 輕則 LLVM operand-type 錯誤，重則 toolchain abort
				// （實測 tmp/bx/d1.no、d2.no；型別本身 checker 是知道的，
				// `q.abs-cmp(r)` 能過 vet，缺的只是這張派發表）。
				if mas, ok := stmt.(*MultiAssignStatement); ok {
					l.registerMultiAssignTargetTypes(mas)
				}
				// 未标注切片字面量的元素型别补推断：parseLetStatement 当时只认
				// 标量字面量，标识符（尤其 `a, b = f()` 这类多值绑定的目标，型别
				// 要到上面的 registerMultiAssignTargetTypes 才齐备）一律退回 i64。
				// `eps = [b1, b2]` 于是被记成 []i64，codegen 把 %ipc_ep 存进 i64
				// 元素槽报 m1rcg000。必须在源序 walk 中靠近多值绑定登记之后执行。
				if ls, ok := stmt.(*LetStatement); ok {
					l.refineSliceLiteralElemType(ls)
				}
			}
			l.walk(v.Index(i))
			_ = replaced
		}
	case reflect.Struct:
		t := v.Type()
		// A value match on an assignment RHS has no LetStatement result to drive
		// inferValueMatchResult. Recover its subject dependencies explicitly before
		// descending into the assignment, using the assignment as the source-order
		// boundary for prior declarations.
		if v.CanAddr() {
			if ae, ok := v.Addr().Interface().(*AssignExpression); ok {
				l.inferValueMatchAssignmentDependencies(ae)
			}
		}
		// 迴圈迭代變數（`i <- [a..b]` 的 i）沒有 LetStatement，語義副表裡沒有
		// 它的型別 ⇒ inferOptionArith / signedIntOperandType 解析算術運算元時
		// 查不到 ⇒ 涉及迴圈變數的整數算術整體逃出 D6 統一 option 規則。函式內
		// 的推斷綁定尚有 maybeCaptureOptionAssign 兜底、explicit-plain 綁定还有
		// checker 的 option-subject 守衛擋著；頂層兩道都不生效 —— 實測頂層
		// `k = sum + i #{overflow=wrap}` 後 `k: { ok -> it -> 0 }` 靜默走
		// fallback 臂，累加恆為 0（靜默錯誤值）。在此把迭代變數按 iterVarType
		// 的口徑（range → i64、字串字面量 → char；通道 / 切片來源保守不登記）
		// 記入副表：函式內進 FuncVarTypes、頂層經 setVarType 落全局 VarTypes，
		// 使兩條管線與函式內行為一致。必須在 descending 進 Body 之前登記，
		// 體內的 let 才能看到。
		//
		// 舊型別必須在 defer（本 walk() 呼叫返回 = 整個 Body 子樹走訪完）時
		// 還原：同一函式裡先 `i <- [0..3)` 再 `i <- c`（channel 接收）是合法的
		// 順序復用，第一個迴圈的 i64 登記若泄漏進後續語句，會污染第二個迴圈的
		// match 主語型別（與 checker 側的幀隔離同一理由）。
		if v.CanAddr() {
			if fs, ok := v.Addr().Interface().(*ForStatement); ok && fs.IterRange != nil &&
				fs.IterRange.Variable != "" && fs.IterRange.Variable != "_" {
				savedVarType, hadVarType := l.p.sem.FuncVarType(l.curFuncName, fs.IterRange.Variable)
				t := ""
				if fs.IterRange.IsSelect {
					t = l.selectChanType(fs.IterRange)
				} else {
					t = iterVarType(fs.IterRange, nil)
				}
				if t != "" {
					l.p.setVarType(fs.IterRange.Variable, t)
					defer func() {
						if hadVarType {
							l.p.setVarType(fs.IterRange.Variable, savedVarType)
						} else {
							// 還原「無登記」狀態：寫回空串會留下空型別條目，
							// IsOptionRaw 等判定對空串本就成立，但保險起見
							// 直接覆蓋為空型別與未登記等價（既有消費者都把
							// 空串當「查不到」）。
							l.p.setVarType(fs.IterRange.Variable, "")
						}
					}()
				}
			}
		}
		// Detect FunctionDefinition to track current function name for
		// function-scoped variable type lookups during match desugaring.
		var savedFuncName string
		var savedFuncDef *FunctionDefinition
		var savedDeclared map[string]bool
		var savedPFuncName string
		isFuncDef := false
		if v.CanAddr() {
			if fd, ok := v.Addr().Interface().(*FunctionDefinition); ok {
				savedFuncName = l.curFuncName
				savedFuncDef = l.curFuncDef
				savedDeclared = l.declaredLocals
				// p.curFuncName 必須與 l.curFuncName 同步：isSafeIndexBase 等函式
				// 作用域查詢（idxLocalTypes / FuncVarType）以它為鍵。過去只有
				// 安全索引降糖 pass 會順手同步它，SkipLowering 形態
				//（prepareInferredTypes 的 analysisOnly 走查）整個函式體都在錯誤的
				//（或上一個函式殘留的）作用域裡做索引查詢——巢狀安全索引捕獲因此
				// 漏記錄（captureFactsLen=0）、checker 的 S3-c 護欄也隨之落空，
				// LSP 診斷與 build 不一致。在此入口統一同步、出口還原，
				// full / H0 / SkipLowering 三形態一致。
				savedPFuncName = l.p.curFuncName
				l.p.curFuncName = fd.Name
				l.curFuncName = fd.Name
				l.curFuncDef = fd
				// 已宣告名單同樣獨立作用域：參數先入帳，函式內同名變數才不會
				// 被誤判為首次宣告。
				l.declaredLocals = map[string]bool{}
				for _, prm := range fd.Parameters {
					if prm != nil && prm.Name != "" {
						l.declaredLocals[prm.Name] = true
					}
				}
				// 預掃描區域變數容器型別（如 `av = a.to-vec()`），使其被安全索引
				// 降級辨識（isSafeIndexBase / inferIndexElemType 依賴 FuncVarType）。
				if !l.skipCollectLocalTypes {
					l.collectLocalTypes(fd)
				}
				// Bounds proof metadata was prepared for the whole Program before
				// this lowering walk, after precomputeIdxLocalTypes populated the table.
				isFuncDef = true
			}
		}
		// 非導出欄位一律跳過（AST 子節點欄位均導出；MatchArm 由 lowerSurfaceMatch
		// 顯式處理）。欄位索引按型別緩存，避免每個節點重複 t.Field(i)。
		for _, i := range exportedFieldIndices(t) {
			l.walk(v.Field(i))
		}
		if isFuncDef {
			l.curFuncName = savedFuncName
			l.curFuncDef = savedFuncDef
			l.declaredLocals = savedDeclared
			l.p.curFuncName = savedPFuncName
		}
		// 標籤條件迴圈包裝（`#N cond: { body }`）：解析期只掛上 SurfaceMatch，
		// lowering 後補齊 Body = IfExpression.Consequence（與舊解析期行為一致）。
		// analysisOnly 模式跳過此結構修補。
		if !l.analysisOnly && v.CanAddr() {
			if fs, ok := v.Addr().Interface().(*ForStatement); ok {
				if fs.IsCondWrapper && fs.Body == nil {
					if ife, ok := fs.Condition.(*IfExpression); ok {
						fs.Body = ife.Consequence
					}
				}
			}
		}
	}
}

// runInferredTypeAnalysis walks the program invoking the same analyzer pipeline
// that the lowering pass uses for inferOptionArith / synthesizeNullableType
// (via maybeCaptureOptionAssign's root-typing branch) but in analysisOnly mode:
// no AST field is written, no sugar node is replaced. Inferred option and plain
// types are published to Program.Sem's type-facts table via publishInferredType
// so the SkipLowering path produces the same HIR / checker / formatter output
// as the default path.
func (l *lowerer) runInferredTypeAnalysis(program *Program) {
	if program == nil {
		return
	}
	l.walk(reflect.ValueOf(program))
}

// maybeDesugarInfix 嘗試把介面 v 持有的 InfixExpression 重寫為對應的運算符重載
// 方法呼叫。呼叫此函數前，v 的子節點（Left / Right 中的巢狀 InfixExpression）
// 必須已先降成 method-call（post-order），否則左操作數型別可能尚未就位而探測失敗。
// v 必須是持有 *InfixExpression 的介面。傳回取代節點與是否成功改寫。
func (l *lowerer) maybeDesugarInfix(v reflect.Value) (Node, bool) {
	inf, ok := v.Interface().(*InfixExpression)
	if !ok || inf == nil {
		return nil, false
	}
	// 非可重載運算符（比較、位運算等）直接跳過，保留原 InfixExpression。
	if _, ok := OperatorMethod(inf.Operator); !ok {
		return nil, false
	}
	// 探測左操作數靜態型別是否定義對應運算符重載方法；無則不改寫。
	rt := l.p.OperatorOverloadReturnType(inf)
	if rt == "" {
		return nil, false
	}
	method, _ := OperatorMethod(inf.Operator)
	repl := &CallExpression{
		Token: inf.Token,
		Function: &DotExpression{
			Token:    inf.Token,
			Receiver: inf.Left,
			Property: method,
		},
		Arguments: []Expression{inf.Right},
	}
	return repl, true
}

// registerMultiAssignTargetTypes 把 `q, r = call()` 的每個裸識別符目標，按被呼叫
// 者宣告的回傳型別順序登記進「函數作用域型別表」（sem.FuncVarTypes + VarTypes）。
//
// 為什麼要在這裡登記：運算符重載的派發（`q % b` → `q._mod(b)`）以接收者的**靜態
// 型別**為唯一判據，而它查的是 parser 自己的函數作用域表。那張表由 LetStatement
// 的宣告／推斷、match 臂綁定、`#{index-out}` 暫存、for-range 變數等各自寫入，唯獨
// 漏了多返回值解構 —— 於是一個剛被正规定型成 bigint 的變數，在派發眼裡等於沒有
// 型別，探測回 ""，改寫被跳過，中綴運算帶著結構體操作數一路走到 MIR。
//
// 三條「不亂寫」的邊界：
//   - 只認裸識別符（`a[i], n = ...` 的索引目標與 `_` 佔位直接跳過）；
//   - 目標數必須與查到的回傳型數完全相等，否則整條不登記（寧可漏報，不要把
//     第 k 個型別安到第 j 個名字上）；
//   - 函數作用域已有條目就不覆寫（參數同名、先前已綁定等用戶意圖優先）。
//     這裡刻意只看**本函數**那一層，不看 FuncVarType 的全域回退：全域有個同名
//     `q` 不構成本函數內 `q` 的型別。
func (l *lowerer) registerMultiAssignTargetTypes(mas *MultiAssignStatement) {
	if mas == nil || len(mas.Targets) < 2 || mas.Value == nil {
		return
	}
	call, ok := unwrapLowerExpr(mas.Value).(*CallExpression)
	if !ok || call == nil {
		return
	}
	rets := l.p.multiReturnTypesFromCallExpr(call)
	if len(rets) != len(mas.Targets) {
		return
	}
	saved := l.p.curFuncName
	l.p.curFuncName = l.curFuncName
	defer func() { l.p.curFuncName = saved }()
	local := l.p.sem.FuncVarTypes[l.curFuncName]
	for i, tgt := range mas.Targets {
		id, ok := tgt.(*Identifier)
		if !ok || id.Value == "" || id.Value == "_" {
			continue
		}
		if rets[i] == "" {
			continue
		}
		if _, exists := local[id.Value]; exists {
			continue
		}
		l.p.sem.SetFuncVarType(l.curFuncName, id.Value, rets[i])
		l.p.setVarType(id.Value, rets[i])
		l.declaredLocals[id.Value] = true
	}
}

// refineSliceLiteralElemType 在 lowerProgram 的源序走查中補推未標註切片字面量
// 的元素型別。parseLetStatement 解析 `eps = [b1, b2]` 時只能從標量字面量推斷，
// 對識別符一律退回 `[]i64`；而 `a1, b1 = ipc.pair()` 這類多值綁定的目標型別要
// 到 registerMultiAssignTargetTypes 才寫進語義副表。結果 codegen 把 `%ipc_ep`
// 存進 i64 元素槽，報 `[m1rcg000] index-store of a '%ipc_ep' value into a 'i64'
// element`。這裡在適當的源序位置把 ls.Type 與語義表收窄成真實元素型別。
//
// 只處理 parser 推斷出的 `[]i64` 預設值：標量字面量（[]byte / []str / [][]i64 等）
// 與顯式標註一律保留原樣，冪等（重跑 lowerProgram 不會再改）。
func (l *lowerer) refineSliceLiteralElemType(ls *LetStatement) {
	if ls == nil || ls.Name == nil || ls.Value == nil || ls.Type == nil || ls.IsSynthetic {
		return
	}
	st, ok := ls.Type.(*SliceType)
	if !ok || !st.IsInferred || typeString(st.Elem) != "i64" {
		return
	}
	sl, ok := ls.Value.(*SliceLiteral)
	if !ok || len(sl.Elements) == 0 {
		return
	}
	saved := l.p.curFuncName
	l.p.curFuncName = l.curFuncName
	defer func() { l.p.curFuncName = saved }()
	elemRaw := l.inferSliceElemFromExpr(sl.Elements[0])
	if elemRaw == "" || elemRaw == "i64" {
		return
	}
	ls.Type = markInferred(&SliceType{Token: st.Token, Elem: buildType(elemRaw, st.Token)})
	l.p.setVarType(ls.Name.Value, "[]"+elemRaw)
}

// inferSliceElemFromExpr 從切片字面量首元素推斷元素型別字串；只接受「不會與
// 整數/浮點字面量寬度推斷打架」的已定型別（與 filterInferableType 同口徑）。
func (l *lowerer) inferSliceElemFromExpr(e Expression) string {
	e = unwrapLowerExpr(e)
	switch el := e.(type) {
	case *Identifier:
		if t, ok := l.p.funcVarType(l.curFuncName, el.Value); ok && t != "" {
			return l.p.filterInferableType(t)
		}
		if t := l.p.astLocalVarType(l.curFuncName, el.Value); t != "" {
			return l.p.filterInferableType(t)
		}
	case *CallExpression:
		if t := l.p.filterInferableType(l.p.returnTypeFromCallExpr(el)); t != "" {
			return t
		}
	case *DotExpression:
		if t := l.p.filterInferableType(l.p.resolveReceiverType(el)); t != "" {
			return t
		}
	}
	return ""
}

// collectLocalTypes 預掃描函數體，將「未標型別、但可由 RHS 推導容器型別」的
// 區域變數（如 `av = a.to-vec()`）記入函數作用域 FuncVarTypes，使安全索引
// 降級（isSafeIndexBase / inferIndexElemType）能辨識這類 vec/slice 基底。
// 否則其型別在解析期未知 → 安全索引降級不觸發 → vec/slice 索引仍走硬
// bounds_check，越界時崩潰（違反「一定要安全」要求）。目前處理 to-vec()
// 轉換（stdsig：[n]t.to-vec -> []t），回傳 slice 型別。
func (l *lowerer) collectLocalTypes(fd *FunctionDefinition) {
	if fd == nil || fd.Body == nil {
		return
	}
	savedP := l.p.curFuncName
	savedL := l.curFuncName
	l.p.curFuncName = fd.Name
	l.curFuncName = fd.Name
	localTypes := map[string]string{}
	// 參數型別：明確標註的容器型別（arr [N]T / []T / vec[T]）同樣記入「安全索引
	// 專用」本地型別表，使 `key[i]`（key 為參數）也能被 isSafeIndexBase 辨識、
	// 走安全降級（否則降級在 ResolveProgram 之前執行，參數型別尚未進入
	// sem.FuncVarType，isSafeIndexBase 查不到 → 參數基底的越界索引無法被
	// `#{index-out}` 處理，與 checker 的判定（ResolveProgram 之後，含參數型別）
	// 不一致，導致標註失效、索引仍被報未處理）。
	for _, prm := range fd.Parameters {
		if prm.Type == nil {
			continue
		}
		nm := prm.Name
		if nm == "" {
			continue
		}
		lt := typeString(prm.Type)
		if lt != "" {
			localTypes[nm] = lt
			l.recordIndexLocalType(fd.Name, nm, lt)
		}
	}
	// 掃描「同一函數作用域內」所有 LetStatement（含巢狀區塊 / 迴圈體 / if/match 臂體，
	// 但不跨越巢狀函式定義）。原本只掃描函式體頂層陳述，導致巢狀區塊內宣告的定長陣列
	//（如 tls.no prf 的 `p-tmp [32]byte` 位於 `(out-off < out-len) { ... }` 條件區塊內）
	// 不會記入 idxLocalTypes → isSafeIndexBase 查不到其容器型別 → 該陣列的 in-bounds
	// 讀取無法被推斷、配套 `#{index-out}` 註解也無法被 `no fmt` 移除。仍按 fd.Name 分鍵、
	// 不跨越巢狀函式，故不會造成跨函數 / 跨模組型別污染。
	for _, ls := range gatherLetsInFuncScope(fd.Body) {
		if ls == nil || ls.Name == nil {
			continue
		}
		name := ls.Name.Value
		if name == "" || ls.IsSynthetic {
			continue
		}
		if _, exists := localTypes[name]; exists {
			continue
		}
		// 1) 顯式型別標註：arr [N]T / x []T / x vec[T]
		if ls.Type != nil {
			lt := typeString(ls.Type)
			if lt != "" {
				localTypes[name] = lt
				// 寫入「安全索引專用」的解析器本地型別表（idxLocalTypes），
				// 不污染 p.sem.FuncVarTypes / VarTypes（後兩者會被 codegen
				// 讀取，寫入 `a`/`av` 等常見名會竄改 std 函式如 str.to-i8 的
				// 區域變數型別，造成跨函數型別污染崩潰）。
				l.recordIndexLocalType(fd.Name, name, lt)
			}
			continue
		}
		// 2) RHS 為 to-vec()：接收者須為已知容器，元素型別取其元素。
		if elem := l.toVecElemType(ls.Value, localTypes); elem != "" {
			lt := "[]" + elem // to-vec 回傳 slice
			localTypes[name] = lt
			l.recordIndexLocalType(fd.Name, name, lt)
			continue
		}
		// 2b) RHS 為切片表達式 `base[a..b)` / `base[..]`：parseLetStatement 刻意
		// 不為 SliceExpression 推斷 SliceType（「切片表達式總是走 clone 路徑，
		// 型別由 varLLVMType 從 RHS 推導」），所以 h 在 sem.VarTypes /
		// FuncVarTypes / idxLocalTypes 三層查表全 miss。後果：
		// `h = IV[..8); h[i]: { ok -> it = 999 -> _ }` 的 isSafeIndexBase 回
		// false，resolveSubjectMatch 不做索引主體歸一化，整條 option 位置寫被
		// 靜默丟棄（tests/slice-option-write.no 4 個 FAIL，顯式標註 `h []u64`
		// 則正常）。這裡只補「安全索引專用」的 idxLocalTypes 條目，不改
		// stmt.Type / sem.VarTypes，故不影響 codegen 的 slice-view clone 路徑。
		// str/txt 切片回傳的是 str/txt（不是 []char），以 `[` / `vec[` 前綴
		// 限制在位置型容器，避免把它們誤登記成 []char。
		if se, isSlice := ls.Value.(*SliceExpression); isSlice {
			if base := dotReceiverName(se.Left); base != "" {
				src := localTypes[base]
				if src == "" && l.p.sem != nil {
					if t, ok := l.p.sem.FuncVarType(fd.Name, base); ok {
						src = t
					}
					if src == "" {
						src = l.p.sem.VarTypeRaw(base)
					}
				}
				baseRaw := ty.StripOptionRaw(src)
				if isPositionContainerRaw(baseRaw) {
					if elem := containerElemType(baseRaw); elem != "" {
						lt := "[]" + elem
						localTypes[name] = lt
						l.recordIndexLocalType(fd.Name, name, lt)
						continue
					}
				}
			}
		}
		// 2c) RHS 為純別名 `c = s`（s 已是已知的位置型容器）：容器型別原樣
		// 複製給目標。這條與 2b 同一個病根 —— `c` 沒有型別標註，而 parse 期的
		// 純別名推斷（inferAliasType）**只登記純量**（容器/str/struct 帶所有權
		// 語意，寫進 sem.VarTypes 會打亂 MIR 的 retain/release 配對），於是 `c`
		// 在 indexBaseVarType 的三層查表（idxLocalTypes / FuncVarType /
		// VarTypes）全 miss ⇒ `c0 ?= c[0]` 的元素型別推不出 ⇒ 合成的
		// `__unwrap_N` 不掛型別 ⇒ ok 臂 `c0 = it` 取不到載荷，退化成
		// `const c0:void` ⇒ 後續比較生成 `icmp eq void undef, …`，整個函式
		// 連 LLVM 驗證都過不去（tests/mem-safety/deep-clone.no 的 t4：
		// `s []str` + `c = s` + 塊內 `c0 ?= c[0]`）。
		// 同 2b，只寫 idxLocalTypes，不動 stmt.Type / sem.VarTypes，所以
		// codegen 的 clone/ownership 判定完全不受影響。map 刻意不登記：
		// 寫側 `m[k] ?= v` 有自己的硬錯誤路徑（mapIndexBaseType），那裡的
		// 「未知型別 ⇒ 走通用路徑」是既有行為，不在本條的修復範圍內。
		if id, isID := ls.Value.(*Identifier); isID && id.Value != "" && id.Value != "self" {
			src := localTypes[id.Value]
			if src == "" && l.p.sem != nil {
				if t, ok := l.p.sem.FuncVarType(fd.Name, id.Value); ok {
					src = t
				}
				if src == "" {
					src = l.p.sem.VarTypeRaw(id.Value)
				}
			}
			srcRaw := ty.StripOptionRaw(src)
			if isPositionContainerRaw(srcRaw) && !IsMapTypeString(srcRaw) && containerElemType(srcRaw) != "" {
				localTypes[name] = srcRaw
				l.recordIndexLocalType(fd.Name, name, srcRaw)
				continue
			}
		}
		// 2d) RHS 為回傳位置型容器的函式呼叫（`s = make-slice()`，
		// make-slice 為跨模組函式、回傳 []i64）：與 r28 的
		// `v ?= make-slice()[0]` 同源 —— s 沒有標註型別，parse 期沒有把
		// 呼叫回傳型別記入 sem.VarTypes，indexBaseVarType 三層查表全 miss ⇒
		// `v ?= s[0]` 的 __unwrap_N 退化為無型別、ok 臂 `v = it` 下落空，
		// 後續 `out = v` 讀到 0。同 2b/2c，只補 idxLocalTypes（安全索引專用），
		// 不改 stmt.Type / sem.VarTypes，故不影響 codegen 的 clone/ownership 判定；
		// 僅限位置型容器、排除 map（map 寫側另有 mapIndexBaseType 路徑）。
		if call, isCall := ls.Value.(*CallExpression); isCall {
			cr := l.p.returnTypeFromCallExpr(call)
			// collectLocalTypes 跑在降糖前，跨模組呼叫的 callee 仍是裸識別符
			// （`make-slice`），而 funcSignatures 以「模組.函式」為鍵
			// （`repro-mod-slice.make-slice`）；returnTypeFromCallExpr 的
			// 裸名 + 目前模組兩次查表都會落空。此處僅在唯一後綴匹配時回退，
			// 多於一個候選就不猜（與 structFieldsOf 同名消歧策略一致）。
			if cr == "" {
				if id, isID := call.Function.(*Identifier); isID && id.Value != "" {
					suffix := "." + id.Value
					matches := 0
					for k, rets := range l.p.funcSignatures {
						if strings.HasSuffix(k, suffix) && len(rets) == 1 {
							matches++
							cr = rets[0]
						}
					}
					if matches != 1 {
						cr = ""
					}
				}
			}
			if cr != "" {
				srcRaw := ty.StripOptionRaw(cr)
				if isPositionContainerRaw(srcRaw) && !IsMapTypeString(srcRaw) && containerElemType(srcRaw) != "" {
					localTypes[name] = srcRaw
					l.recordIndexLocalType(fd.Name, name, srcRaw)
					continue
				}
			}
		}
		// 3) RHS 為方法 receiver self（源碼 `parts = .`，parser 把獨立 `.` 解析成
		// Identifier("self")）：登记方法 receiver 的容器型別。方法名形如
		// `[]txt.join` / `str.upper`，最後一個 '.' 之前即 receiver 型別。
		// 不登记的後果：`parts[i]: { ok -> … }` 的安全索引歸一化
		// （isSafeIndexBase / inferIndexElemType 三層查表——idxLocalTypes /
		// sem.FuncVarType / 全域 VarTypes——全部 miss，self 的型別任何一層都
		// 推不出）→ match 退化、全臂失效（2026-11-03 match-index-option 的
		// []txt.join 失敗根因：std join 內 `parts = .` 後逐元素 match 拿到空串，
		// 輸出 "..."）。非容器 receiver（str 等）登记後 containerElemType 為空、
		// isSafeIndexBase 仍 false，無副作用。
		if id, isID := ls.Value.(*Identifier); isID && id.Value == "self" {
			// 方法 receiver 的真實型別以合成的 self 結果參數為準，不能從 fd.Name 反推：
			// 泛型方法經 monomorphizeGenerics 單態化後會被改名，例如 `[]txt.join`
			// → `_xtxt.join`，`fd.Name[:LastIndex(".")]` 得到 `_xtxt`，
			// containerElemType 回空 → 不登记 → 方法體內 `parts[i]: { ok -> … }`
			// 的索引 option 型別推不出，安全索引歸一化失效（2026-11-05
			// match-index-option.no 的 []txt.join 印出 "..." 而不是 "a.b.c.d"）。
			// self 參數由 decl.go 插入、substituteType 會把 `[]t` 換成 `[]txt`，
			// 對模板與單態化實例都給出同一個正確答案。
			recv := ""
			if fd.IsMethodDef && len(fd.Results) > 0 {
				if r := fd.Results[0]; r != nil && r.Name == "self" && r.Type != nil {
					recv = typeString(r.Type)
				}
			}
			if recv == "" {
				if ridx := strings.LastIndex(fd.Name, "."); ridx > 0 {
					recv = fd.Name[:ridx]
				}
			}
			if recv != "" && containerElemType(recv) != "" {
				localTypes[name] = recv
				l.recordIndexLocalType(fd.Name, name, recv)
			}
		}
	}
	l.p.curFuncName = savedP
	l.curFuncName = savedL
}

// gatherMultiAssignsInFuncScope 與 gatherLetsInFuncScope 同構，收集的是
// *MultiAssignStatement（`_, mb = f(...)` 這類多目標賦值）。分開一個函式是因為
// 兩者節點型別不同，而收集口徑（同作用域、遇巢狀函式停、按指標去重）必須一致。
func gatherMultiAssignsInFuncScope(body *BlockStatement) []*MultiAssignStatement {
	return walkScopeNodes(body).multiAssigns
}

// gatherLetsInFuncScope 以反射走訪 body 子樹，依原始碼順序回傳「本函數作用域內」
// （含巢狀區塊 / 迴圈體 / if-match 臂體）的所有 *LetStatement；遇到巢狀
// FunctionDefinition（閉包 / 巢狀函式）即停止下钻——那是另一個作用域、另有自己的
// idxLocalTypes 鍵。反射僅讀取導出欄位，並按指標去重（AST 可能有共享節點）。
func gatherLetsInFuncScope(body *BlockStatement) []*LetStatement {
	return walkScopeNodes(body).lets
}

// gatherForStatementsInFuncScope 與 gatherLetsInFuncScope 同構，收集的是迴圈
// （*ForStatement）。存在理由：range-for 的迭代變數 `i <- [a..b]` 沒有對應的
// LetStatement，它是 IterRange.Variable 上的一個裸名字。少了這一遍，
// computeAstLocalVarType 對迴圈體內的 `i` 一律回空 ⇒ `t = i + 1` 不被發成
// ?i64 ⇒ `t: { ok -> … }` 的值位 match 主語是 plain i64 ⇒ ok 臂**永不命中**，
// 而整體沒有任何診斷（bigint._div-i64 的 `rem` 因此從不更新，f64.to-str 輸出
// 退化成亂碼）。收集口徑（遇巢狀函式停、按指標去重）與 gatherLetsInFuncScope
// 必須一致。
func gatherForStatementsInFuncScope(body *BlockStatement) []*ForStatement {
	return walkScopeNodes(body).fors
}

// astScopeNodes 是一個函式作用域內、computeAstLocalVarType 需要的三種節點清單。
//
// 三個 gather* 函式各自是一趟全樹反射走訪，而 computeAstLocalVarType 原本每次
// 被問一個變數就跑滿三趟（`let` 兩遍 + for + 多重賦值），於是單一函式的成本是
// O(變數數 × 節點數)。實測 hello world 這種單行程式也要 12s，profile 裡
// gatherLetsInFuncScope 一族吃掉 60% 取樣——其中絕大部分是重複走同一棵樹，
// 外加每步一次 reflect.Value.Field / exportedFieldIndices 查詢。
//
// 因此把三趟合成一趟（walkScopeNodes），結果按函式定義指標快取。收集口徑與
// 三個 gather* 逐一相同：遇巢狀 FunctionDefinition 停止下钻、按指標去重、
// 依原始碼順序。快取安全性與 astVarTypeCache 同源（H0 期 AST 已凍結），
// 且此處只快取「從 AST 讀出的事實」，不涉及任何遞迴推導，不會把在途的部分結果
// 固化下來。
type astScopeNodes struct {
	lets         []*LetStatement
	fors         []*ForStatement
	multiAssigns []*MultiAssignStatement
	// letArm 記錄每個 let 所處的 match 臂（只記直接／間接包在臂體內的 let）。
	// 臂內 `x = it` 的型別推斷需要回查該臂主語的 option 載荷型別（it 的綁定
	// 是降糖後才合成的，AST 上沒有顯式的 `it` 宣告可查）。
	letArm map[*LetStatement]astArmCtx
}

// astArmCtx 是 let 所屬 match 臂的快照（主語 match 指標 + 臂值副本）。
type astArmCtx struct {
	sm  *SurfaceMatch
	arm MatchArm
}

var matchArmStructType = reflect.TypeOf(MatchArm{})

// walkScopeNodes 一趟反射走訪 body，同時收集三類節點。
func walkScopeNodes(body *BlockStatement) *astScopeNodes {
	out := &astScopeNodes{letArm: map[*LetStatement]astArmCtx{}}
	if body == nil {
		return out
	}
	seen := map[uintptr]bool{}
	var curSm *SurfaceMatch
	var curArm *MatchArm
	var walk func(rv reflect.Value)
	walk = func(rv reflect.Value) {
		switch rv.Kind() {
		case reflect.Ptr:
			if rv.IsNil() {
				return
			}
			ptr := rv.Pointer()
			if seen[ptr] {
				return
			}
			seen[ptr] = true
			switch node := rv.Interface().(type) {
			case *FunctionDefinition:
				return // 巢狀函式：獨立作用域，不下钻
			case *SurfaceMatch:
				savedSm, savedArm := curSm, curArm
				curSm, curArm = node, nil
				walk(rv.Elem())
				curSm, curArm = savedSm, savedArm
				return
			case *LetStatement:
				out.lets = append(out.lets, node)
				if curSm != nil && curArm != nil {
					out.letArm[node] = astArmCtx{sm: curSm, arm: *curArm}
				}
			case *ForStatement:
				out.fors = append(out.fors, node)
			case *MultiAssignStatement:
				out.multiAssigns = append(out.multiAssigns, node)
			}
			walk(rv.Elem())
		case reflect.Interface:
			if rv.IsNil() {
				return
			}
			walk(rv.Elem())
		case reflect.Slice:
			for i := 0; i < rv.Len(); i++ {
				if curSm != nil && rv.Type().Elem() == matchArmStructType {
					savedArm := curArm
					armCopy := rv.Index(i).Interface().(MatchArm)
					curArm = &armCopy
					walk(rv.Index(i))
					curArm = savedArm
					continue
				}
				walk(rv.Index(i))
			}
		case reflect.Struct:
			t := rv.Type()
			for _, i := range exportedFieldIndices(t) {
				walk(rv.Field(i))
			}
		}
	}
	walk(reflect.ValueOf(body))
	return out
}

// scopeNodesOf 回傳（並快取）某個函式定義的作用域節點索引。
func (p *Parser) scopeNodesOf(fd *FunctionDefinition) *astScopeNodes {
	if fd == nil {
		return &astScopeNodes{}
	}
	if p == nil {
		return walkScopeNodes(fd.Body)
	}
	if nodes, ok := p.astScopeIndex[fd]; ok {
		return nodes
	}
	nodes := walkScopeNodes(fd.Body)
	if p.astScopeIndex == nil {
		p.astScopeIndex = make(map[*FunctionDefinition]*astScopeNodes)
	}
	p.astScopeIndex[fd] = nodes
	return nodes
}

// astArmItType 回報 ls（形如 `x = it`）所在 match 臂內隱含 `it` 的載荷型別。
// 只在該臂確實把 `it` 綁到 option 載荷（ok 路徑臂）時回傳，哨兵臂
// （err/nil）或非 option 主語一律回空。
func (p *Parser) astArmItType(funcName string, scope *astScopeNodes, ls *LetStatement, types map[string]string) string {
	ctx, ok := scope.letArm[ls]
	if !ok || ctx.sm == nil || ctx.sm.Matched == nil {
		return ""
	}
	if !optionArmCarriesPayload(ctx.sm, ctx.arm) {
		return ""
	}
	elem := ""
	if id, ok := unwrapLowerExpr(ctx.sm.Matched).(*Identifier); ok {
		if t := types[id.Value]; ty.IsOptionRaw(t) {
			elem = ty.StripOptionRaw(t)
		}
	}
	if elem == "" {
		elem = p.optionSubjectElemType(funcName, ctx.sm.Matched)
	}
	if elem == "" || ty.IsOptionRaw(elem) {
		return ""
	}
	return elem
}

// optionArmCarriesPayload 回報 option match 的該臂是否把 `it` 綁到 ok 載荷
// （口徑對齊 buildMatchDesugar 的 armType 判定：ok / ok(cond) / ok(v) /
// ok || ... 以及未顯式列 ok 的 `->` 補集臂）。err/nil 哨兵臂回 false。
func optionArmCarriesPayload(sm *SurfaceMatch, arm MatchArm) bool {
	if arm.SkipItBinding {
		return false
	}
	if len(arm.MultiOptionPatterns) > 0 {
		for _, pat := range arm.MultiOptionPatterns {
			if pat == "ok" {
				return true
			}
		}
		return false
	}
	if arm.IsRawCond {
		return true
	}
	if id, ok := arm.Condition.(*Identifier); ok {
		if id.Value == "ok" {
			return true
		}
		if id.Value == "err" || id.Value == "nil" {
			return false
		}
	}
	if _, ok := arm.Condition.(*NilLiteral); ok {
		return false
	}
	if arm.IsDotVal {
		return true
	}
	if arm.IsWildcard {
		// `->` 補集：只有沒有其它臂顯式列出 ok 時，補集才含 ok。
		for i := range sm.Arms {
			a := sm.Arms[i]
			if a.IsRawCond || a.IsDotVal {
				return false
			}
			for _, pat := range a.MultiOptionPatterns {
				if pat == "ok" {
					return false
				}
			}
			if id, ok := a.Condition.(*Identifier); ok && id.Value == "ok" {
				return false
			}
		}
		return true
	}
	return false
}

// gatherFuncDefs 以反射走訪整棵程式樹，回傳其中所有的 *FunctionDefinition
// （含巢狀函式 / 閉包——它們各有自己的 idxLocalTypes 鍵）。只讀導出欄位、
// 按指標去重（AST 是 DAG，可能有共享節點）。
//
// 存在的理由：idxLocalTypes 的填寫（collectLocalTypes）原本只在降糖 pass 的
// reflection walk 裡發生。跳過降糖時那趟 walk 不跑，表就是空的，所有以它為鍵
// 的規則（idxwrite / idxhndld / rngidx）會**靜默失效**——不是報錯，是沉默。
// 這張表描述的是**原始碼的事實**（哪個區域變數是容器），不是降糖的產物，
// 因此它必須能在不降糖的前提下算出來。見設計稿 §15.2(1)。
func gatherFuncDefs(root interface{}) []*FunctionDefinition {
	var out []*FunctionDefinition
	if root == nil {
		return out
	}
	seen := map[uintptr]bool{}
	var walk func(rv reflect.Value)
	walk = func(rv reflect.Value) {
		switch rv.Kind() {
		case reflect.Ptr:
			if rv.IsNil() {
				return
			}
			ptr := rv.Pointer()
			if seen[ptr] {
				return
			}
			seen[ptr] = true
			if fd, isFn := rv.Interface().(*FunctionDefinition); isFn {
				out = append(out, fd)
			}
			walk(rv.Elem())
		case reflect.Interface:
			if rv.IsNil() {
				return
			}
			walk(rv.Elem())
		case reflect.Slice:
			for i := 0; i < rv.Len(); i++ {
				walk(rv.Index(i))
			}
		case reflect.Struct:
			t := rv.Type()
			for _, i := range exportedFieldIndices(t) {
				walk(rv.Field(i))
			}
		}
	}
	walk(reflect.ValueOf(root))
	return out
}

// precomputeIdxLocalTypes 在不執行降糖 pass 的前提下算出 idxLocalTypes。
//
// 為什麼需要獨立入口：collectLocalTypes 只**讀** AST（收集函式作用域內的容器
// 型別區域變數），卻只被 lowerer.walk 呼叫。於是「跳過降糖」與「有這張表」
// 被意外綁在一起——S1 要把 checker 移到降糖之前，就會踩到這個耦合。
//
// 行為等價性：預設路徑**不呼叫**本函式（它仍走 lowerProgram 內的原地呼叫），
// 所以降糖路徑的行為逐位元不變；本函式只在 SkipLowering 分支補跑同一批
// collectLocalTypes，順序與 lowerer.walk 的「先預掃描、再遞進欄位」一致
// （即兩者都是對**未降糖**的函式體做預掃描）。
func (p *Parser) precomputeIdxLocalTypes(prog *Program) {
	if prog == nil {
		return
	}
	l := &lowerer{p: p, visited: map[uintptr]bool{}, declaredLocals: map[string]bool{}}
	for _, fd := range gatherFuncDefs(prog) {
		l.collectLocalTypes(fd)
	}
}

// toVecElemType 從 `a.to-vec()` / `a.to-vec` 這類 RHS 推導容器元素型別。
// to-vec 在固定陣列 [n]t 上回傳 []t（stdsig_gen.go），故元素取接收者陣列/
// 切片/vec 的元素型別。
func (l *lowerer) toVecElemType(val Expression, localTypes map[string]string) string {
	var recvName string
	switch v := val.(type) {
	case *CallExpression:
		de, ok := v.Function.(*DotExpression)
		if !ok || de.Property != "to-vec" {
			return ""
		}
		recvName = dotReceiverName(de.Receiver)
	case *DotExpression:
		if v.Property != "to-vec" {
			return ""
		}
		recvName = dotReceiverName(v.Receiver)
	default:
		return ""
	}
	if recvName == "" {
		return ""
	}
	recvType := ""
	if t, ok := localTypes[recvName]; ok {
		recvType = t
	} else if t, ok := l.p.sem.FuncVarType(l.curFuncName, recvName); ok {
		recvType = t
	} else if t, ok := l.p.sem.VarTypes[recvName]; ok {
		recvType = t.Raw()
	}
	return containerElemType(ty.StripOptionRaw(recvType))
}

// inferAsyncChanCallType returns the option type of `ch.recv()` / `ch.send(v)`
// when the assignment LHS has no explicit annotation. MIR's LHS-inferred
// builtin lowering reads Program.Sem to allocate the ?T / ?bool result slot;
// without it a match on the result reads uninitialised memory.
func (l *lowerer) inferAsyncChanCallType(call *CallExpression) string {
	dot, ok := call.Function.(*DotExpression)
	if !ok || dot.Receiver == nil || l.p == nil || l.p.sem == nil {
		return ""
	}
	name := dotReceiverName(dot.Receiver)
	if name == "" {
		return ""
	}
	var raw string
	if t, ok := l.p.sem.FuncVarType(l.curFuncName, name); ok {
		raw = t
	} else if t, ok := l.p.sem.VarTypes[name]; ok && t != nil {
		raw = t.Raw()
	}
	if !strings.HasPrefix(raw, "chan[") || !strings.HasSuffix(raw, "]") {
		return ""
	}
	switch dot.Property {
	case "send":
		return "?bool"
	case "recv":
		return "?" + raw[len("chan["):len(raw)-1]
	}
	return ""
}

// dotReceiverName 返回 `a` / `a.field` 這類接收者表達式中最左識別符名稱。
func dotReceiverName(recv Expression) string {
	switch r := recv.(type) {
	case *Identifier:
		return r.Value
	case *DotExpression:
		return dotReceiverName(r.Receiver)
	}
	return ""
}

// recordIndexLocalType 將區域變數容器型別寫入「安全索引專用」的解析器本地
// 型別表 idxLocalTypes（按函數作用域）。此表僅供 isSafeIndexBase /
// inferIndexElemType 查詢，不寫入 sem.FuncVarTypes / VarTypes，故不會影響
// codegen 對 std 函式區域變數的型別推斷（避免跨函數型別污染崩潰）。
func (l *lowerer) recordIndexLocalType(funcName, name, lt string) {
	if l.p.idxLocalTypes == nil {
		l.p.idxLocalTypes = make(map[string]map[string]*ty.Type)
	}
	if l.p.idxLocalTypes[funcName] == nil {
		l.p.idxLocalTypes[funcName] = make(map[string]*ty.Type)
	}
	l.p.idxLocalTypes[funcName][name] = tyPool.Parse(lt)
}

// inferOptionArith — 有號整數 `+ - * / %`（D6）本身產生 option（溢位／除零為
// err），故普通 `=` 綁定其結果時變數型別必然是 `?T`：無需用戶顯式標註，
// 在 lowering 階段把推斷出的 `?T` 型別字串記入 Program.Sem 的推斷型別
// side-table，並註冊變數型別，使 checker（ovfhndld declaredOption 豁免、
// ovf-int-default lint）與 MIR（KLet typeHint → 溢位／除零守衛）完全復用顯式
// 路徑 `q ?int = a + b`。P1：不再就地寫 `s.Type`（即不再於 lowering pass 內
// 變更 AST 語法節點），所有事實留在語義副表，由 AST→HIR / checker / formatter
// 顯式讀取。推斷不出（運算元型別未知／非有號整數）時保守不改寫，維持原有行為。
//
// D1：`#{overflow=...}` 註解不再阻止本推斷 —— 註解只影響「失敗時怎麼取值」的
// 行為（wrap／clamp0／…），不再把結果型別降級成 plain int。註解本身由
// carryOverflowAnnotation 原樣保留，MIR 端以 Inst.OvfAnnotated 消費（結果仍是
// %option，只是溢位臂不再點亮 tag=2）。字串拼接的 `+` 由 signedIntOperandType
// 的型別判定自然排除（str 非有號整數）。
//
// 回傳值 = 「本陳述的根-算術推斷是否成立」。呼叫端（walker）把它原值轉交給
// `maybeCaptureOptionAssign` 作短路判據，取代 S3 時期的 `InferredByOptionArith`
// 持久位（見 maybeCaptureOptionAssign 的註釋）。
func (l *lowerer) inferOptionArith(s *LetStatement) bool {
	if s == nil || s.IsSynthetic || s.Name == nil || s.Value == nil {
		return false
	}
	// 浮點 `#{overflow=error}`：`v = a / b` 的結果型別是 `?f64` / `?f32`
	// （求值後檢查是否非有限，inf / NaN → err）。與整數的差別是**有註解才**
	// 走 option：浮點預設是 IEEE（inf/NaN 是值不是錯誤），只有作者寫了
	// `error` 才要求呼叫方消費。此處只發布型別，不做整數那套捕獲鏈。
	if s.Type == nil && s.OverflowMode == "error" {
		l.inferOptionFloatArith(s)
	}
	// 顯式標註（含 ?T）一律不碰：用戶意圖優先，也保證冪等（重解析不重複改寫）。
	if s.Type != nil {
		return false
	}
	// 目標已宣告為非 option（`x i64 = 0` 之後的 `x = a + b`、純量出參 `r i64`）
	// → 不改寫。合成 `?T` 會就地改掉一個已存在變數的型別：它先前的所有普通值
	// 使用會突然拿到 option，且出參的 option 會被靜默取 payload 回傳（錯誤被丟
	// 棄）。交由既有診斷處理，維持與 maybeCaptureOptionAssign 同一條規則
	//（captureTargetAllowsOption）。
	if !l.captureTargetAllowsOption(s) {
		return false
	}
	inf, ok := unwrapLowerExpr(s.Value).(*InfixExpression)
	if !ok || !isOptionArithOperator(inf.Operator) {
		return false
	}
	lt, okLT := l.optionAwareOperandType(inf.Left)
	rt, okRT := l.optionAwareOperandType(inf.Right)
	if !okLT || !okRT {
		// 混合型別：`pos i64 + len-byte byte`。無符號窄整數（byte / u8..u32）
		// 單獨算術靜默回繞，但與有號整數混合時提升到有號側型別，溢出仍回 err
		// ⇒ 整體是 option 算術。
		//
		// 缺這條時 `pos-opt14 = pos + label-len` 不發 ?i64 ⇒ 主語無型別 ⇒
		// `pos-opt14: { ok -> pos = it  -> }` 的 ok 臂退化成 `slot == 0`、
		// 永不命中 ⇒ pos 不前進，src/std/net/dns.no 的 parse-name 只解出
		// 第一個標籤並以 next-pos=-1 結束（test-std/src/dns.no 的 parse-name 三條）。
		if okLT && l.unsignedNarrowIntOperand(inf.Right) {
			rt, okRT = lt, true
		} else if okRT && l.unsignedNarrowIntOperand(inf.Left) {
			lt, okLT = rt, true
		}
	}
	if !okLT || !okRT {
		return false
	}
	base := lt
	if len(rt) > len(base) {
		base = rt
	}
	// 推斷結果改走語義副表（Program.Sem 的 typeFacts），不再寫 AST。
	l.publishInferredType(s, "?"+base)
	// 運算元本身已是 option（`round-opt = round - 1`，round 為 ?i64）：
	// **型別照發**（否則整條 ?T 鏈斷掉，下游值位 match 主語無型別、ok 臂退化成
	// `<slot> == 0` 永不命中），但**不短路結構捕獲**。理由：option 運算元的
	// nil/err 傳播是 maybeCaptureOptionAssign 的職責（`__cap_N` 暫存 + if 鏈，
	// H0 讀 CaptureFacts 重建），根-算術短路只覆蓋「純量運算元」的 shape。
	// 兩件事拆開做才能同時滿足：型別鏈完整 + S3-c 捕獲契約不變
	//（capturefacts_test 的 opt-operand 條目正是在釘住後者）。
	if l.operandValueIsOption(inf.Left) || l.operandValueIsOption(inf.Right) {
		return false
	}
	return true
}

// operandValueIsOption 回報「運算元求值結果本身是 option」。
func (l *lowerer) operandValueIsOption(e Expression) bool {
	switch x := unwrapLowerExpr(e).(type) {
	case *Identifier:
		name := x.Value
		if name == "self" || name == "." {
			return false
		}
		typ := ""
		if l.p.sem != nil {
			if t, has := l.p.sem.FuncVarType(l.curFuncName, name); has {
				typ = t
			}
		}
		if typ == "" {
			typ = l.p.astLocalVarType(l.curFuncName, name)
		}
		return ty.IsOptionRaw(typ)
	case *CallExpression:
		return ty.IsOptionRaw(l.p.returnTypeFromCallExpr(x))
	case *IndexExpression:
		if !l.p.isSafeIndexBase(x) {
			return false
		}
		elem := l.p.inferIndexElemType(x)
		return elem != "" && ty.IsOptionRaw(elem)
	}
	return false
}

// optionAwareOperandType 是 inferOptionArith 專用的運算元型別解析。
func (l *lowerer) optionAwareOperandType(e Expression) (string, bool) {
	if t, ok := l.signedIntOperandType(e); ok {
		return t, true
	}
	if id, ok := unwrapLowerExpr(e).(*Identifier); ok {
		name := id.Value
		if name == "self" || name == "." {
			return "", false
		}
		typ := ""
		if l.p.sem != nil {
			if t, has := l.p.sem.FuncVarType(l.curFuncName, name); has {
				typ = t
			}
		}
		if typ == "" {
			typ = l.p.astLocalVarType(l.curFuncName, name)
		}
		if ty.IsOptionRaw(typ) {
			return lowerSignedIntName(ty.StripOptionRaw(typ))
		}
	}
	return "", false
}

// inferAliasType 把「純別名綁定」的靜態型別複製給目標：`label-len = len-byte`。
//
// 這類 let 的 RHS 既不是算術（inferOptionArith 不認）、也不是值位 match
// （inferValueMatchResult 不認）、更不是位元運算，於是語義副表裡沒有目標的型別。
// 單看這條陳述不會出事，但它會**掐斷型別鏈**：後續 `pos + label-len` 的右運算元
// 推不出型別 ⇒ inferOptionArith 放棄 ⇒ `pos-opt14` 不發 `?i64` ⇒ 主語無型別 ⇒
// `pos-opt14: { ok -> pos = it  -> }` 的 ok 臂退化成 `slot == 0`、永不命中。
//
// src/std/net/dns.no 的 parse-name 正是這樣：`label-len = len-byte`（len-byte 是
// `data[pos]` 解出的 byte）之後 pos 永不前進，只解出第一個標籤並以 next-pos=-1
// 結束（test-std/src/dns.no 的 parse-name 三條断言）。
//
// 只處理別名形態（RHS 為識別字／欄位／呼叫），且不登記 option 型別：
// option 別名會把 nil 傳播語意攪進來，那是 captureTargetAllowsOption 的職責。
func (l *lowerer) inferAliasType(s *LetStatement) {
	if s == nil || s.IsSynthetic || s.Name == nil || s.Value == nil || s.Type != nil {
		return
	}
	// 只認識別字／欄位這兩種**純別名**。呼叫回傳刻意排除：`a = g(b / c)` 的目標
	// 會不會變 option 取決於引數裡的捕獲，先給它登記一個 plain T 會讓後續的
	// 捕獲判定（captureTargetAllowsOption）把它當成「已確定非 option」而拒絕捕獲
	// ——TestCaptureCallArgDivMod / TestCaptureIdempotent 就是這樣斷的。
	switch unwrapLowerExpr(s.Value).(type) {
	case *Identifier, *DotExpression:
	default:
		return
	}
	// 目標已經有型別登記（簽名結果參數的 `?T`、parse 期推斷、先前的宣告）時不覆寫：
	// 別名只是型別鏈的一環，沒有資格改寫既定型別。少了這條，
	// `bigint._add = (b bigint) (c ?bigint) { c = b }` 會把 c 登記成 bigint。
	if l.p.sem != nil && s.Name.Value != "" {
		if t, ok := l.p.sem.FuncVarType(l.curFuncName, s.Name.Value); ok && t != "" {
			return
		}
		if l.p.curFuncName != l.curFuncName {
			if t, ok := l.p.sem.FuncVarType(l.p.curFuncName, s.Name.Value); ok && t != "" {
				return
			}
		}
	}
	typ := l.operandPlainType(s.Value)
	if !IsScalarAliasTypeRaw(typ) {
		return
	}
	l.publishPlainType(s, typ)
}

// publishPlainType 只把「純別名型別」登記進變數型別副表，**不寫 InferredType**。
//
// 純別名是區域型別鏈的事實，不是節點上的算術／值位 match 推斷結果；後者仍由
// publishInferredType 寫入。InferredType 現在可同時保存 option 與 plain 型別，
// 因此 option 專用消費者必須檢查實際字串（ty.IsOptionRaw），不能把
// HasInferredType 當成 option 判據。
func (l *lowerer) publishPlainType(s *LetStatement, typ string) {
	if s == nil || s.Name == nil || typ == "" || l == nil || l.p == nil {
		return
	}
	l.p.setVarType(s.Name.Value, typ)
}

// operandPlainType 回報 e 的靜態型別名（可能帶 option 前綴，由呼叫方判定）；
// 推不出時回 ""。與 signedIntOperandType 的分工：這支不篩有號整數，純粹是
// 「這個運算元在語義副表／宣告裡登記成什麼型別」。
func (l *lowerer) operandPlainType(e Expression) string {
	switch x := unwrapLowerExpr(e).(type) {
	case *IntegerLiteral:
		return "i64"
	case *FloatLiteral:
		return "f64"
	case *StringLiteral:
		return "str"
	case *BooleanLiteral:
		return "bool"
	case *CharLiteral:
		return "char"
	case *Identifier:
		// `it` / `_` 不是真實變數：降糖後每個 match 臂的 `it` 共用同一個函式內
		// 名字槽，副表裡存的是最後（或最先）寫進去的那個臂的載荷型別，跨臂
		// 不可信。拿它當型別來源會把錯型別大幅傳播 —— `pos = it`（`?i64` 的載荷）
		// 若抄到某個 byte 載荷的 `it`，`pos` 就變 byte，`end-pos = -1` 存進 u8
		// 回繞成 255，`next-pos` 也是 byte ⇒ dns 的畸形封包回 255 而非 -1。
		if x.Value == "self" || x.Value == "." || x.Value == "it" || x.Value == "_" {
			return ""
		}
		if l.p.sem != nil {
			if t, ok := l.p.sem.FuncVarType(l.curFuncName, x.Value); ok && t != "" {
				return t
			}
		}
		return l.p.astLocalVarType(l.curFuncName, x.Value)
	case *DotExpression:
		return l.p.astFieldAccessType(l.curFuncName, x)
	case *CallExpression:
		return l.p.returnTypeFromCallExpr(x)
	}
	return ""
}

// inferValueMatchResult 把「值位 option match 的結果」登記為 plain payload 型別。
//
// `x = opt: { ok -> it  -> 0 }` 的右值是 SurfaceMatch，不是 InfixExpression，
// inferOptionArith 不會碰它；checker 雖然能從臂尾推出 i64，但那是 checker 自己的
// varTypes，parser 的語義副表看不到。後果是 x 在語義副表裡「沒有型別」：
//   - 接著寫 `y-opt = x % b`：signedIntOperandType 查不到 x ⇒ inferOptionArith
//     不發 ?i64 ⇒ y-opt 無型別；
//   - 再寫 `y = y-opt: { ok -> it  -> 0 }`：resolveSubjectMatch 的
//     matchedVarType 為空 ⇒ `let it` 無型別 ⇒ MIR 把 it 零填，結果恆為 0。
//
// 只在能靜態判定 option payload 時發布，其他形狀一律保守跳過（與
// inferOptionArith 的「推不出就不改寫」同守則）。顯式標註與合成 let 不碰：
// 前者已有型別，後者是降糖產物。
func (l *lowerer) inferValueMatchResult(s *LetStatement) {
	if s == nil || s.IsSynthetic || s.Name == nil || s.Type != nil || s.Value == nil {
		return
	}
	sm, ok := unwrapLowerExpr(s.Value).(*SurfaceMatch)
	if !ok || sm.Matched == nil {
		return
	}
	// 必須真的有 ok／值臂承接 payload；純萬能臂或型別 match 的結果型別
	// 不一定等於 payload，交給既有推斷路徑。
	hasOkArm := false
	for i := range sm.Arms {
		a := &sm.Arms[i]
		if a.IsDotVal {
			hasOkArm = true
			break
		}
		if id, ok := a.Condition.(*Identifier); ok && id.Value == "ok" {
			hasOkArm = true
			break
		}
	}
	if !hasOkArm {
		return
	}
	// The parse-time method stack has unwound before this post-parse analysis.
	// Recover it only for this subject lookup; pushing it for the whole function
	// walk changes unrelated receiver facts and breaks cache reconstruction.
	restoreReceiver := l.scopeValueMatchReceiver()
	defer restoreReceiver()
	// A subject identifier may name an earlier receiver-dependent temporary whose
	// first-pass arithmetic inference ran without the method stack. Recover only
	// the declarations reachable from this subject, never the whole function.
	l.inferValueMatchSubjectDependencies(sm.Matched, s, map[*LetStatement]bool{})
	if subjElem := l.p.optionSubjectElemType(l.curFuncName, sm.Matched); subjElem != "" {
		// 與 checker.inferExprType(*SurfaceMatch) 對齊：值位 match 的結果型別由
		// 臂體末尾表達式決定，**不必**等於主語 option 的 payload。上面「結果型別
		// == 主語 payload」的恆等式只在 `ok -> it` / `-> 0` 這類同型臂成立；臂內
		// 一旦轉型（`v = fields[0]: { ok -> it.to-i64()  -> _ }`，主語 ?str、臂尾
		// ?i64），舊路徑仍把 v 登記成 `str`，但槽裡實際裝的是 `?i64`。後續
		// `v: { ok -> info.rx-bytes = it ... }` 便按 str 解包 payload、判空退化成
		// str_eq，最後發出 `store i64 %str-long`（src/std/net/net.no 的 Linux
		// ifconfig-list；corpus-smoke 在 ubuntu 上以此紅）。
		//
		// 只在臂尾型別能靜態判定且與主語 payload 不同時改登記；`ok -> it` 的
		// operandPlainType 對裸 it 回 ""，會走回下面的原路徑，行為不變。
		if armTy := l.valueMatchOkArmType(sm, subjElem); armTy != "" && armTy != subjElem {
			l.publishInferredType(s, armTy)
			return
		}
		l.publishInferredType(s, subjElem)
		return
	}
	// 主語型別推不出時仍要登記結果型別 —— 值位 match 的結果型別由**臂體末尾
	// 表達式**決定，與主語 option 的 payload 無關（與 checker.inferExprType
	// (*SurfaceMatch) 同口徑），故主語未知不構成「結果型別未知」。
	//
	// 缺這條時整條型別鏈斷在「無法解析的呼叫回傳型別」上：`r = a.div(3)` 中
	// `div` 宣告在 union 別名 `int` 上，簽名鍵是 `int.div`，而接收者的具體型別
	// 是 `i64`，parse 期的 <receiverType>.<prop> 查表因此落空（union 別名表在
	// 使用者檔案的 parse 期還是空的，成員回查也走不通）。於是 `k = r: { ok -> 7
	// ? -> 9 }` 的 k 無型別 ⇒ `nv = acc + k` 的 inferOptionArith 判不出運算元
	// ⇒ nv 不發 `?i64`，加法退化成裸 `add i64`（丟掉溢出/報錯語意）⇒ 下一次
	// `nv: { ok -> it ? -> 0 }` 的主語型別是裸 i64 ⇒ 條件被降級側折成字面
	// false ⇒ ok 臂永不命中，**靜默得 0**（本輪 tmp/place-probe/dbg6.no 實測）。
	//
	// 寧可不猜：臂尾型別推不出（裸 `it` / 未知呼叫）時 armTy 為空，維持原樣。
	if armTy := l.valueMatchOkArmType(sm, ""); armTy != "" {
		l.publishInferredType(s, armTy)
	}
}

// scopeValueMatchReceiver restores the method receiver after a scoped subject
// lookup. Both result bindings and assignment RHSs use this guard so unrelated
// self-field arithmetic elsewhere in the method remains untouched.
func (l *lowerer) scopeValueMatchReceiver() func() {
	savedDepth := len(l.p.methodStructStack)
	if savedDepth == 0 {
		if receiverType := functionSelfType(l.curFuncDef); receiverType != "" {
			l.p.methodStructStack = append(l.p.methodStructStack, receiverType)
			return func() { l.p.methodStructStack = l.p.methodStructStack[:savedDepth] }
		}
	}
	return func() {}
}

// inferValueMatchAssignmentDependencies covers `obj.field = opt: { ... }` and
// indexed/global assignment forms. These matches are not LetStatements, so the
// result-binding pass never visits them; without this hook a receiver-dependent
// subject temporary stays untyped and HIR falls back to `temp == ok`.
func (l *lowerer) inferValueMatchAssignmentDependencies(a *AssignExpression) {
	if a == nil || a.Value == nil {
		return
	}
	sm, ok := unwrapLowerExpr(a.Value).(*SurfaceMatch)
	if !ok || sm.Matched == nil {
		return
	}
	restoreReceiver := l.scopeValueMatchReceiver()
	defer restoreReceiver()
	l.inferValueMatchSubjectDependencies(sm.Matched, a, map[*LetStatement]bool{})
}

// inferValueMatchSubjectDependencies seeds type inference for prior local
// declarations reachable from a value-match subject. It runs only while a
// value-match receiver scope is active, so unrelated self-field arithmetic
// elsewhere in the method remains untouched.
func (l *lowerer) inferValueMatchSubjectDependencies(e Expression, before Node, visiting map[*LetStatement]bool) {
	if l == nil || l.p == nil || e == nil {
		return
	}
	switch x := unwrapLowerExpr(e).(type) {
	case *Identifier:
		if x.Value != "self" && x.Value != "." && x.Value != "it" && x.Value != "_" {
			l.inferValueMatchLocalDependency(x.Value, before, visiting)
		}
	case *DotExpression:
		l.inferValueMatchSubjectDependencies(x.Receiver, before, visiting)
	case *IndexExpression:
		l.inferValueMatchSubjectDependencies(x.Left, before, visiting)
		l.inferValueMatchSubjectDependencies(x.Index, before, visiting)
	case *CallExpression:
		// A bare callee names a function, not a local value. Method callees still
		// carry their receiver as a DotExpression and must be traversed.
		if _, isIdent := unwrapLowerExpr(x.Function).(*Identifier); !isIdent {
			l.inferValueMatchSubjectDependencies(x.Function, before, visiting)
		}
		for _, arg := range x.Arguments {
			l.inferValueMatchSubjectDependencies(arg, before, visiting)
		}
	case *InfixExpression:
		l.inferValueMatchSubjectDependencies(x.Left, before, visiting)
		l.inferValueMatchSubjectDependencies(x.Right, before, visiting)
	case *PrefixExpression:
		l.inferValueMatchSubjectDependencies(x.Right, before, visiting)
	case *GroupedExpression:
		l.inferValueMatchSubjectDependencies(x.Expression, before, visiting)
	case *SliceExpression:
		l.inferValueMatchSubjectDependencies(x.Left, before, visiting)
		if x.Range != nil {
			l.inferValueMatchSubjectDependencies(x.Range.Start, before, visiting)
			l.inferValueMatchSubjectDependencies(x.Range.End, before, visiting)
		}
	case *RangeExpression:
		l.inferValueMatchSubjectDependencies(x.Start, before, visiting)
		l.inferValueMatchSubjectDependencies(x.End, before, visiting)
	case *AssignExpression:
		l.inferValueMatchSubjectDependencies(x.Left, before, visiting)
		l.inferValueMatchSubjectDependencies(x.Value, before, visiting)
	}
}

// inferValueMatchLocalDependency reruns the guarded inference pipeline for the
// latest declaration of name preceding before. The rerun uses the declaration
// state that existed at that point, not the later state accumulated by the main
// walk; otherwise a first declaration is mistaken for a reassignment and
// captureTargetAllowsOption correctly refuses to give it an option type.
func (l *lowerer) inferValueMatchLocalDependency(name string, before Node, visiting map[*LetStatement]bool) {
	if name == "" || l.curFuncDef == nil {
		return
	}
	for _, prm := range l.curFuncDef.Parameters {
		if prm != nil && prm.Name == name {
			return
		}
	}
	dep := l.priorLetForValueMatch(name, before)
	if dep == nil || visiting[dep] || dep.Type != nil {
		return
	}
	if l.p.sem != nil && l.p.sem.InferredType(dep) != "" {
		return
	}
	// FuncVarTypes alone is not enough to skip: the cache serializes the
	// post-prepare symbol table but not TypeFacts, so a decoded dependency may
	// already know its type while its node-keyed inferred fact still needs republishing.
	visiting[dep] = true
	defer delete(visiting, dep)

	l.inferValueMatchSubjectDependencies(dep.Value, dep, visiting)
	savedDeclared := l.declaredLocals
	l.declaredLocals = l.valueMatchDeclaredLocalsBefore(dep)
	l.inferOptionArith(dep)
	l.inferValueMatchResult(dep)
	l.inferBitwiseResult(dep)
	l.inferPlainFloatArith(dep)
	l.inferAliasType(dep)
	l.declaredLocals = savedDeclared
}

// priorLetForValueMatch returns the latest same-named declaration before the
// match-result binding or assignment in source order. scopeNodesOf excludes
// nested function definitions, matching the main lowering walk's function scope.
func (l *lowerer) priorLetForValueMatch(name string, before Node) *LetStatement {
	if l == nil || l.p == nil || l.curFuncDef == nil || before == nil {
		return nil
	}
	lets := l.p.scopeNodesOf(l.curFuncDef).lets
	if binding, ok := before.(*LetStatement); ok {
		for i, ls := range lets {
			if ls != binding {
				continue
			}
			for j := i - 1; j >= 0; j-- {
				if prior := lets[j]; prior != nil && prior.Name != nil && prior.Name.Value == name {
					return prior
				}
			}
			return nil
		}
		return nil
	}
	pos := before.Pos()
	var found *LetStatement
	for _, ls := range lets {
		if ls == nil || ls.Name == nil || ls.Name.Value != name {
			continue
		}
		p := ls.Pos()
		if p.Line < pos.Line || (p.Line == pos.Line && p.Column < pos.Column) {
			found = ls
		}
	}
	return found
}

// valueMatchDeclaredLocalsBefore reconstructs the main walker's declaration
// set immediately before dep: parameters plus preceding user declarations.
func (l *lowerer) valueMatchDeclaredLocalsBefore(dep *LetStatement) map[string]bool {
	declared := map[string]bool{}
	if l == nil || l.curFuncDef == nil || dep == nil {
		return declared
	}
	for _, prm := range l.curFuncDef.Parameters {
		if prm != nil && prm.Name != "" {
			declared[prm.Name] = true
		}
	}
	for _, ls := range l.p.scopeNodesOf(l.curFuncDef).lets {
		if ls == dep {
			break
		}
		if ls != nil && ls.Name != nil && !ls.IsSynthetic {
			declared[ls.Name.Value] = true
		}
	}
	return declared
}

// valueMatchOkArmType 回報值位 match 的 ok 臂末尾表達式之靜態型別（可能帶
// `?` 前綴）；推不出時回 ""，讓呼叫方保守回退到主語 payload，與
// inferOptionArith 的「推不出就不改寫」同守則。
//
// `ok -> it.to-i64()` 這類臂內轉型是關鍵：接收者是隱含綁定 `it`，
// resolveReceiverType 認不得它，returnTypeFromCallExpr 會回空。此時 `it` 的
// 型別正是主語 option 的 payload，用它補查方法簽名表即可拿到 `?i64`。
func (l *lowerer) valueMatchOkArmType(sm *SurfaceMatch, subjElem string) string {
	for i := range sm.Arms {
		a := &sm.Arms[i]
		if !a.IsDotVal {
			if id, ok := a.Condition.(*Identifier); !ok || id.Value != "ok" {
				continue
			}
		}
		if a.Body == nil || len(a.Body.Statements) == 0 {
			continue
		}
		last, ok := a.Body.Statements[len(a.Body.Statements)-1].(*ExpressionStatement)
		if !ok {
			continue
		}
		expr := unwrapLowerExpr(last.Expression)
		// `ok -> it.<field>`: operandPlainType 對 it 走 astFieldAccessType 會拿到共享
		// it 槽的錯誤 receiver 型別。改用值 match 主語 payload 型別 subjElem 查 struct
		// 欄位，得到臂尾真實型別（std/json 的 `cd = .nodes[i]: { ok -> it.count -> 0 }`
		// 應登記 i64，而非 subjElem 的 struct 名）。structFieldsOf 已優先帶模組前綴，
		// blob 重建路徑亦可解析正確 struct。
		if dot, ok := expr.(*DotExpression); ok && subjElem != "" {
			if id, ok := dot.Receiver.(*Identifier); ok && (id.Value == "it" || id.Value == "_") {
				if fields, ok := l.p.structFieldsOf(subjElem); ok {
					if ft, ok := fields[dot.Property]; ok && ft != "" {
						return ft
					}
				}
			}
		}
		if t := l.operandPlainType(expr); t != "" {
			return t
		}
		if c, ok := expr.(*CallExpression); ok && subjElem != "" {
			if dot, ok := c.Function.(*DotExpression); ok {
				if id, ok := dot.Receiver.(*Identifier); ok && (id.Value == "it" || id.Value == "_") {
					key := subjElem + "." + dot.Property
					if rets, ok := l.p.methodSignatures[key]; ok && len(rets) == 1 {
						return rets[0]
					}
					if rets, ok := l.p.funcSignatures[key]; ok && len(rets) == 1 {
						return rets[0]
					}
				}
			}
		}
		return ""
	}
	return ""
}

// inferBitwiseResult 把「位元／移位運算的結果」登記為 plain 整數型別。
//
// 位元運算不會溢位，結果本身是 plain 整數（不是 ?T），但它同時是後續算術的
// 型別來源：`c = a & 255` 之後寫 `rem-opt = c % 10`，signedIntOperandType 必須
// 知道 c 是 i64 才能發 ?i64。少了這條登記，c 在語義副表裡無型別 ⇒
// inferOptionArith 直接放棄捕獲 ⇒ MIR 發出未檢查的裸 mod，而呼叫端寫的是
// `rem-opt: { ok -> rem = it  -> }`（拿「值 == ok 標籤」比對）⇒ ok 臂永不命中。
//
// std/bigint 的 `_div-i64` 正是此形態：`cur = (rem << 32) | (li & MASK)` 之後
// `rem-opt = cur % v` 從不賦值 ⇒ 餘數恆 0 ⇒ 商全錯、`to-str` 只剩個位數
// （`bigint.from-i64(4294967296).to-str()` 實測回 "6"）。yaml／toml／txt／
// num-conv 的浮點解析失敗同源（str-to-f64 的 bigint 累積鏈）。
//
// 型別取「兩側較寬者」：位元運算的結果槽型別由較寬一側決定（`byte & 127`
// 在 MIR 是 `bitand dst:i64`，`byte & byte` 才是 `bitand dst:byte`）。這一格
// 不能省 —— x509 的 `der-len` 是 `n = b & 127`（b 由 `data[pos]` 取出，型別
// 是 byte），取左運算元會得到 byte，下游 `adv-opt = 1 + n` 仍推不出 ?i64。
func (l *lowerer) inferBitwiseResult(s *LetStatement) {
	if l == nil || s == nil || s.IsSynthetic || s.Name == nil || s.Type != nil || s.Value == nil {
		return
	}
	inf, ok := unwrapLowerExpr(s.Value).(*InfixExpression)
	if !ok || !isBitwiseOperator(inf.Operator) {
		return
	}
	lt, ltW, okLT := l.bitwiseOperandIntType(inf.Left)
	if !okLT {
		return
	}
	if rt, rtW, okRT := l.bitwiseOperandIntType(inf.Right); okRT && rtW > ltW {
		lt = rt
	}
	l.publishInferredType(s, lt)
}

// bitwiseOperandIntType 解析位元／移位運算元的整數型別與位寬。
//
// 與 signedIntOperandType 的差別只有一處：位元運算對**無號與窄整數**也合法
// （且實際用途多半就是 `[]byte` 取出的 byte），而 signedIntOperandType 依 D6
// 只認有號整數。先在它那裡試一次（涵蓋巢狀算術／呼叫／self），失敗再補查
// 識別符與呼叫的原始型別。
func (l *lowerer) bitwiseOperandIntType(e Expression) (string, int, bool) {
	if t, ok := l.signedIntOperandType(e); ok {
		return t, intTypeWidth(t), true
	}
	raw := ""
	switch x := unwrapLowerExpr(e).(type) {
	case *Identifier:
		if x.Value == "self" || x.Value == "." {
			return "", 0, false
		}
		if l.p.sem != nil {
			if t, has := l.p.sem.FuncVarType(l.curFuncName, x.Value); has {
				raw = t
			}
		}
		if raw == "" {
			raw = l.p.astLocalVarType(l.curFuncName, x.Value)
		}
	case *CallExpression:
		raw = l.p.returnTypeFromCallExpr(x)
	}
	raw = ty.StripOptionRaw(raw)
	if w := intTypeWidth(raw); w > 0 {
		return raw, w, true
	}
	return "", 0, false
}

// intTypeWidth 回傳整數型別名稱的位寬；非整數型別回 0。口徑與 checker 的
// intTypeBits 一致（`int` 在 nolang 是 i64 的別名）。
func intTypeWidth(t string) int {
	t = strings.TrimSpace(t)
	if i := strings.LastIndex(t, "."); i >= 0 {
		t = t[i+1:]
	}
	switch t {
	case "i8", "u8", "byte":
		return 8
	case "i16", "u16":
		return 16
	case "i32", "u32":
		return 32
	case "int", "i64", "u64":
		return 64
	case "i128", "u128":
		return 128
	}
	return 0
}

// isBitwiseOperator 回報 op 是否為位元／移位運算子。這族與 D6 的五個算術不同：
// 不會溢位，結果是左運算元型別的 plain 整數。
func isBitwiseOperator(op string) bool {
	switch op {
	case "&", "|", "^", "<<", ">>":
		return true
	}
	return false
}

// optionSubjectElemType 回報「option match 主語」的 payload 型別。
// 涵蓋識別字（?T 變數）、option 算術（`a % b`）、option 回傳呼叫、安全索引，
// 與 resolveSubjectMatch 的 isOptMatch 歸一化判定同口徑。推不出時回傳 ""。
func (p *Parser) optionSubjectElemType(funcName string, m Expression) string {
	switch x := unwrapLowerExpr(m).(type) {
	case *Identifier:
		typ := ""
		if p.sem != nil {
			if t, ok := p.sem.FuncVarType(funcName, x.Value); ok {
				typ = t
			}
		}
		if typ == "" {
			typ = p.astLocalVarType(funcName, x.Value)
		}
		if ty.IsOptionRaw(typ) {
			return ty.StripOptionRaw(typ)
		}
	case *InfixExpression:
		return p.inferOptionArithSubjectElem(x)
	case *CallExpression:
		if rt := p.returnTypeFromCallExpr(x); ty.IsOptionRaw(rt) {
			return ty.StripOptionRaw(rt)
		}
	case *IndexExpression:
		if p.isSafeIndexBase(x) {
			if e := p.inferIndexElemType(x); e != "" && !ty.IsOptionRaw(e) {
				return e
			}
		}
	}
	return ""
}

// synthesizeNullableType 把推斷出的 `?inner` 型別字串記入 Program.Sem，
// 不再就地寫 AST `s.Type`。下游 checker（ovfhndld/idxhndld 的 declaredOption
// 豁免）與 MIR（KLet typeHint）由 AST→HIR 透過語義副表讀到同一事實，
// 完全復用「用戶顯式寫 ?T」的已驗證路徑。
//
// 與 `inferOptionArith` 的差別只剩「誰寫的」：本函式在**結構捕獲期間**對
// 索引根／混合運算元根合成型別，該路徑仍需要結構 desugar（構造 `__cap_N`
// 暫存），故呼叫端不會把它當成根-算術短路依據 —— 短路判據由 walker 從
// `inferOptionArith` 的回傳值傳遞，與本函式無關。
func (l *lowerer) synthesizeNullableType(s *LetStatement, inner string) {
	if s == nil || s.Name == nil || inner == "" {
		return
	}
	// 元素型别本身已是 option（`[4]?i64` 的 `b[i]`）时，索引读直接产出
	// `?T`，不能再套一层成 `??T`——`??T` 不是任何读取会产生的型别，
	// 下游 match/coalesce 按双层 option 解读会恒走兜底。
	l.publishInferredType(s, matchSubjectTypeRaw(inner))
}

// publishInferredType 為 s 推斷 ?T 型別字串並同時登記到語義副表 + VarTypes。
// 這是把原本 `s.Type = &NullableType{IsInferred: true}; setVarType(...)` 的
// 「AST 寫」/「副表寫」兩步合成為單一副表操作；前者已被 P1 禁止。
//
// 2026-10-26：本函式不再區分寫入來源。原本的 `byArith` 參數只為了拉起
// `InferredByOptionArith` 這個持久位，而該位的唯一消費者是
// `maybeCaptureOptionAssign` 的根-算術短路 —— 那條短路現在由 walker 把
// `inferOptionArith` 的回傳值直接傳參，不再經副表。故副表只剩「推斷出什麼」，
// 不再記錄「誰推斷的」。
func (l *lowerer) publishInferredType(s *LetStatement, typ string) {
	if s == nil || s.Name == nil || typ == "" || l == nil || l.p == nil {
		return
	}
	if l.p.sem != nil {
		l.p.sem.SetInferredType(s, typ)
	}
	l.p.setVarType(s.Name.Value, typ)
}

// captureNode 描述一個「可錯源」子表達式：它在運行期可能產生 nil/err。
type captureNode struct {
	expr  Expression // 原始子表達式，會被綁定到 __cap_N
	inner string     // option 內部型別 T
	name  string     // 綁定用的臨時變數名 __cap_N
}

// captureInfixInner 回報 `a + b` / `a - b` / `a * b` / `a / b` / `a % b` 這類
// 自身即為可錯源的 Infix 的內部型別（提升後的有號整型）。非 D6 涵蓋的算術運算子、
// 或運算元型別不可判定時回傳 ""。
//
// D6（2026-10-12）：運算子集合由 `/ %` 放寬為 `+ - * / %` —— 有號整數的這五個運算
// 一律可能溢位（`/ %` 另有除零），故自身即為 option 來源。原本的註解寫著「純算術
// 本身不是可錯源，否則所有算術都會變成 option」，正是本次要取消的舊規則。
// 無號整數、浮點、`str` 拼接、`char` 算術仍由 signedIntOperandType 排除。
func (l *lowerer) captureInfixInner(inf *InfixExpression) string {
	if inf == nil || !isOptionArithOperator(inf.Operator) {
		return ""
	}
	lt, okLT := l.signedIntOperandType(inf.Left)
	rt, okRT := l.signedIntOperandType(inf.Right)
	if !okLT || !okRT {
		return ""
	}
	if len(rt) > len(lt) {
		return rt
	}
	return lt
}

// callOptionInner 回報回傳 option 的呼叫的內部型別；非 option 回傳 ""。
func (l *lowerer) callOptionInner(c *CallExpression) string {
	if c == nil || l.p == nil {
		return ""
	}
	inferred := l.p.inferTypeFromCallExpr(c)
	if inferred != "" && ty.IsOptionRaw(inferred) {
		return inferred[1:]
	}
	return ""
}

// commonCaptureInner 回傳捕獲節點們一致的內部型別；為空、型別不一致
// （混合整/浮點等，理論上被 checker 擋）或無節點時回傳 ""，讓呼叫端保留
// 舊的預設（算術根 = i64）。呼叫端（maybeCaptureOptionAssign 的算術根
// inner 補正）只對結果型別 ≠ i64 的算術（浮點、str 拼接）採用它。
func commonCaptureInner(nodes []captureNode) string {
	common := ""
	for _, n := range nodes {
		if n.inner == "" {
			return ""
		}
		if common == "" {
			common = n.inner
		} else if common != n.inner {
			return ""
		}
	}
	return common
}

// intOperandTypeName 回傳運算元的整數型別名（任意寬度，含 byte/u8 等無號型別）。
// 與 signedIntOperandType 的差別：不限定有號、索引讀取按其元素型別解析
// （`hx[0][1]` 於 [][]byte 上回 "byte"）。型別不可判定時回 ""（呼叫端保留
// i64 慣例）。這是混型算術「結果取第一個運算元型別」規則的型別查詢端。
func (l *lowerer) intOperandTypeName(e Expression) string {
	switch x := unwrapLowerExpr(e).(type) {
	case *IntegerLiteral:
		return "i64"
	case *Identifier:
		name := x.Value
		if name == "self" || name == "." {
			if t, ok := l.lowerSelfType(); ok && t != "" {
				return ty.StripOptionRaw(t)
			}
			return ""
		}
		if l.p.sem != nil {
			if t, has := l.p.sem.FuncVarType(l.curFuncName, name); has && t != "" {
				return ty.StripOptionRaw(t)
			}
		}
		return ""
	case *IndexExpression:
		// indexContainerType 回傳的正是「這個讀取表達式本身的型別」
		// （IndexExpression 情形已剝過一層容器）：`hx[0][0]` 於 [][]byte 上
		// 直接回 "byte"。
		return l.indexContainerType(x)
	case *InfixExpression:
		// 巢狀算術運算元：其值為 option 的內部 payload，型別遞迴取其左運算元
		// （與本規則的根層判定一致）。
		if !isOptionArithOperator(x.Operator) {
			return ""
		}
		return l.intOperandTypeName(x.Left)
	}
	return ""
}

// indexContainerType 回傳「對 e 做下標讀取時的容器型別」，支援嵌套索引鏈：
// `hx`（[][]byte）→ "[][]byte"；`hx[0]` → 其元素型別 "[]byte"，恰為內層
// 讀取的容器。Identifier 走函數作用域語義表；IndexExpression 遞迴；點運算
// 解 struct 欄位。不可判定回 ""。
func (l *lowerer) indexContainerType(e Expression) string {
	switch b := unwrapLowerExpr(e).(type) {
	case *Identifier:
		if l.p.sem != nil {
			if t, has := l.p.sem.FuncVarType(l.curFuncName, b.Value); has && t != "" {
				return ty.StripOptionRaw(t)
			}
		}
	case *IndexExpression:
		if cont := l.indexContainerType(b.Left); cont != "" {
			return containerElemType(cont)
		}
	case *DotExpression:
		if rt := l.p.resolveReceiverType(b.Receiver); rt != "" {
			if fields, ok := l.p.structFieldsOf(rt); ok {
				if ft, ok := fields[b.Property]; ok {
					return strings.TrimPrefix(ft, "?")
				}
			}
		}
	}
	return ""
}

// chainOuterType 推断「读取一个表达式所得的值」的型别，用于链式 `?=` 的最外层
// 型别覆写。与 indexContainerType（只回答「e 作为容器的型别」）不同，这里对
// IndexExpression 返回其元素型别、对 DotExpression 返回字段型别，因此
// `.pool.nodes[idx].first` 会得到 i64，而不是链根元素 dom-node。
// 不可判定时返回空字符串。
func (l *lowerer) chainOuterType(e Expression) string {
	switch b := unwrapLowerExpr(e).(type) {
	case *Identifier:
		if l.p.sem != nil {
			if t, has := l.p.sem.FuncVarType(l.curFuncName, b.Value); has && t != "" {
				return ty.StripOptionRaw(t)
			}
		}
	case *IndexExpression:
		if cont := l.indexContainerType(b.Left); cont != "" {
			return ty.StripOptionRaw(containerElemType(cont))
		}
	case *DotExpression:
		if rt := l.chainOuterType(b.Receiver); rt != "" {
			if fields, ok := l.p.structFieldsOf(rt); ok {
				if ft, ok := fields[b.Property]; ok {
					return ty.StripOptionRaw(ft)
				}
			}
		}
	case *CallExpression:
		if t := l.p.inferTypeFromCallExpr(b); t != "" {
			return ty.StripOptionRaw(t)
		}
	}
	return ""
}

// addCaptureNode 把 e 登記為捕獲節點（分配 __cap_N、註冊型別），回傳替代 e 的識別符。
func (l *lowerer) addCaptureNode(e Expression, inner string, out *[]captureNode, tok lexer.Token) Expression {
	l.capTmpSeq++
	name := fmt.Sprintf("__cap_%d", l.capTmpSeq)
	l.p.setVarType(name, "?"+inner)
	*out = append(*out, captureNode{expr: e, inner: inner, name: name})
	return &Identifier{Token: tok, Value: name}
}

// collectCaptureNodes 按求值順序收集可錯源節點，並就地把它們替換成對應的
// __cap_N 識別符，回傳改寫後的表達式。
//
// inArithOperand 表示 e 目前位於「算術運算元」位置：只有在此位置才直接捕獲
// option 變數與回傳 option 的呼叫（作為呼叫引數的 option 交給被呼叫方，與
// guardInCallArg 的既有註釋一致）。
//
// analysisOnly=true（prepareInferredTypes 旗標）：讀 *out 但不改寫 AST——
// 仍依規則找到可錯源並把它記入 *out，但 `v.Left = ...`／`v.Arguments[i] = ...`
// 等就地改寫一律略過、回傳 nil。語義副表的 `publishInferredType` 由呼叫端
// （maybeCaptureOptionAssign 的 synthesizeNullableType 走線）負責，與結構
// pass 完全相同；只是不寫 AST 樹。修補 §3.2 之前 prepareInferredTypes 曾因
// 不小心寫入 `v.Left = __cap_1` 永久破壞 `ls.Value`，讓後續 structural pass
// 第二次 collectCaptureNodes 看不到原始的 b/c 樹——一個「sem 分析 pass」踩
// 到 AST 的 P1 紅線。
func (l *lowerer) collectCaptureNodes(e Expression, out *[]captureNode, tok lexer.Token, inArithOperand bool) Expression {
	switch v := e.(type) {
	case *GroupedExpression:
		if v.Expression != nil {
			if l.analysisOnly {
				l.collectCaptureNodes(v.Expression, out, tok, inArithOperand)
				return nil
			}
			v.Expression = l.collectCaptureNodes(v.Expression, out, tok, inArithOperand)
		}
		return v
	case *InfixExpression:
		// `/` `%` 自身即為可錯源，且只取最外層：巢狀 `(b / c) / d` 只捕獲外層，
		// 內部行為與 `?=` 現狀完全一致。
		if inner := l.captureInfixInner(v); inner != "" {
			return l.addCaptureNode(v, inner, out, tok)
		}
		if l.analysisOnly {
			l.collectCaptureNodes(v.Left, out, tok, true)
			l.collectCaptureNodes(v.Right, out, tok, true)
			return nil
		}
		v.Left = l.collectCaptureNodes(v.Left, out, tok, true)
		v.Right = l.collectCaptureNodes(v.Right, out, tok, true)
		return v
	case *IndexExpression:
		if l.analysisOnly {
			if v.Left != nil {
				l.collectCaptureNodes(v.Left, out, tok, false)
			}
			if v.Index != nil {
				l.collectCaptureNodes(v.Index, out, tok, false)
			}
			if l.p.isSafeIndexBase(v) {
				if elem := l.p.inferIndexElemType(v); elem != "" {
					l.addCaptureNode(v, elem, out, tok)
				}
			}
			return nil
		}
		if v.Left != nil {
			v.Left = l.collectCaptureNodes(v.Left, out, tok, false)
		}
		if v.Index != nil {
			v.Index = l.collectCaptureNodes(v.Index, out, tok, false)
		}
		// D7/D6：安全索引的捕獲不再以「所在函式有 ?T 結果參數」為閘門 ——
		// `x = arr[i]` 在任何函式（含頂層指令稿）裡都產生 `?elem`，與
		// `x = a + b` 的待遇一致（§3.2）。原本的閘門會讓非 ?T 函式裡的
		// `x = arr[i]` 保持 plain，只在 checker 端留下一條 idxhndld HINT，
		// 於是同一種寫法在不同函式裡語意不同。
		if l.p.isSafeIndexBase(v) {
			if elem := l.p.inferIndexElemType(v); elem != "" {
				return l.addCaptureNode(v, elem, out, tok)
			}
		}
		return v
	case *CallExpression:
		if l.analysisOnly {
			for _, arg := range v.Arguments {
				l.collectCaptureNodes(arg, out, tok, false)
			}
			if inArithOperand {
				if inner := l.callOptionInner(v); inner != "" {
					l.addCaptureNode(v, inner, out, tok)
				}
			}
			return nil
		}
		for i := range v.Arguments {
			v.Arguments[i] = l.collectCaptureNodes(v.Arguments[i], out, tok, false)
		}
		if inArithOperand {
			if inner := l.callOptionInner(v); inner != "" {
				return l.addCaptureNode(v, inner, out, tok)
			}
		}
		return v
	case *Identifier:
		if inArithOperand && v.Value != "self" {
			if inner := l.optionInnerOfVar(v.Value); inner != "" {
				return l.addCaptureNode(v, inner, out, tok)
			}
		}
		return v
	}
	return e
}

// maybeCaptureOptionAssign 偵測「普通 `=` 綁定含可錯源的運算式」並就地改寫為捕獲：
//
//	a = b + c / d
//	→ __cap_1 ?i64 = c / d
//	  a ?i64 = nil
//	  match __cap_1 { nil -> a = __cap_1
//	                  err -> a = __cap_1
//	                  ok  -> a = b + __cap_1 }
//
// 錯誤（nil/err）就地存進 a，流程繼續；之後用 `a: { ok -> ... }` 消費。
// 多個可錯源時綁定放進上一層的 ok 臂，保持由左至右的求值順序。
//
// 保守跳過的情形（維持今日行為，交由 checker 或既有路徑處理）：
//   - 顯式標註非 option 型別、或變數已確定為非 option（無法把 option 存進 plain）
//   - 根為算術且 inferOptionArith 已合成 `?T`、根為 option 變數（賦值即拷貝）
//   - 根為安全索引（僅合成 ?elem 註解，無結構 desugar）
//   - 根為呼叫但回傳型別未知、或回傳本身已是 option（整體拷貝語意）
//   - 根為其他型別（字面量、欄位存取…）語意未定
//   - 掃描後沒有任何可錯源節點（`len(nodes) == 0`）
//
// 參數 `byOptionArith` 是 walker 剛呼叫 `inferOptionArith` 的回傳值，語意為
// 「本陳述的根-算術推斷剛剛成立」。它取代了 S3 時期的 `InferredByOptionArith`
// 持久位（`TypeFact.ByOptionArith`）：那位在 S3 是為了不寫 AST 才搬進副表，
// 但它其實是**同一次 walk 內的局部判定結果**，不是可重建的程式事實 —— 存起來
// 既讓 blob 多一欄，又讓「只存 Prog + 重走重建」在 6 個語料上失效（重走時
// `signedIntOperandType` 的可見型別集合與首次 walk 不同）。改為值傳遞後，
// 判定與消費發生在同一時刻、同一份狀態上，與 walk 順序無關。
func (l *lowerer) maybeCaptureOptionAssign(stmt interface{}, byOptionArith bool) Statement {
	ls, ok := stmt.(*LetStatement)
	if !ok || ls == nil || ls.Name == nil || ls.Value == nil {
		return nil
	}
	if l.captureRewritten[ls] {
		return nil
	}
	// coalesce 糖（`??` / `?`）合成 `__co_N = <left>` 承载索引 / 算术的
	// option 结果；它必须进入捕获 pass，否则主模块读取导入模块全局数组时
	// `DVA-FRAMES[0] ?? 0` 的 `__co_N` 会保留裸 option 值，后续 match 恒走
	// fallback。合成 `__co_out_N` 是消费者（已经解包），不能被再次捕获。
	if ls.IsSynthetic && !(strings.HasPrefix(ls.Name.Value, "__co_") && !strings.HasPrefix(ls.Name.Value, "__co_out_")) {
		return nil
	}
	// coalesce 合成 let 只在真實 lowerProgram 走訪時進入捕獲判定；解碼路徑的
	// prepareInferredTypes（analysisOnly）跑在已展開 AST 上，fresh parse 的
	// 同一步驟則在 expandCoalesce 之前看不到它們。跳過可讓兩條路徑一致：
	// 正常上下文由 lowerProgram 重算，正式走訪不進入的區域（block-match
	// 主體）不留 stale CaptureFact / InferredType（tests/block-match.no、
	// std/set.no、std/yaml.no）。
	if l.analysisOnly && ls.IsSynthetic && strings.HasPrefix(ls.Name.Value, "__co_") {
		return nil
	}
	if !l.captureTargetAllowsOption(ls) {
		return nil
	}
	// place-write / match-payload 重綁定：`it = X` 屬 ok 臂語義，由
	// buildMatchDesugar 的 rewriteItPlaceWrites 統一處理元素寫回。若在此走
	// 通用捕獲 pass，會把 `it = rotr64(v[d]^v[a],32)` 改寫成 capture SurfaceMatch，
	// 使 itAssignParts 認不到、RHS 读取未被處理（capture 產物仍被 checker 視為
	// ?u64）→ fxxoptarg。直接跳過，交給 place-write lowering 處理。
	//
	// ⚠️ 編譯期降糖模式跳過：此時 D9 place-write desugar 會接管 `it`。糖形態
	// （no fmt / LSP，SkipLowering=true）不走此路徑，`it` 是普通暫存變數（std
	// 裡大量使用），必須走通用捕獲邏輯。SkipSafeIndexLowering 旗標已隨 §4.3 刪除，
	// 此處統一在編譯期（非 analysisOnly）跳過 `it` 捕獲。
	if ls.Name.Value == "it" {
		return nil
	}
	// D1：`#{overflow=...}` / `#{index-out=...}` 註解不再豁免捕獲 —— 註解只影響
	// 「失敗時怎麼取值」的行為，不再把結果型別降級成 plain int（也不再讓子樹免於
	// 檢查）。已標註的陳述同樣是「未消費的 option」，正是本次遷移的主體。
	// 顯式標註非 option 型別 → 用戶強制 plain，交 checker 報錯。
	//
	// 例外：parse 期替 `v = arr[i]` 推斷出的元素型別（IsInferred，見
	// parseLetStatement 的 `case *IndexExpression`）不是用戶意圖，捕獲 pass
	// 有權把它改寫成 `?elem`。少了這個例外，`v = arr[i]` 在 lowering 前就被
	// 標成 plain i64，根索引的捕獲分支永遠走不到（越界錯誤只能靠 checker 報）。
	if ls.Type != nil && !ty.IsOptionRaw(typeString(ls.Type)) && !typeIsInferred(ls.Type) {
		return nil
	}
	// 變數已確定為非 option → 交 checker 報錯（訊息建議 ?= / ?T / match）。
	//
	// 僅在陳述本身沒有型別節點時才據此拒絕：有型別節點代表這是（重新）宣告，
	// sem 中的型別正是本陳述剛登記的（如上面的 parse 期索引推斷），用它來否決
	// 自己是循環論證。真正「先宣告 plain、再賦值」的情形（`v i64 = 0` 之後的
	// `v = arr[i]`）其 ls.Type 為 nil，仍會被這一關擋下。
	//
	// 判定必須用 localDefinitelyNonOption（函式作用域）而非 isDefinitelyNonOptionVar
	// —— 後者經 FuncVarType 回退到全域 VarTypes，會被其他函式的同名參數污染。
	if !l.captureTargetAllowsOption(ls) {
		return nil
	}
	root := unwrapLowerExpr(ls.Value)
	// 布林結果的 infix（比較 == != < <= > >=、邏輯 && ||）不是「可錯算術」：
	// 比較在 emitCmp 直接對 ?T 取 payload 比較並得到 bool，邏輯運算同理，兩者
	// 都不傳遞 nil/err。若讓它們走本 pass 的 option 捕獲，下方 switch 會把
	// inner 硬編碼成 "i64"，使 `b = lb == 10` 的 b 合成為 ?i64 並生成
	// ok/err/nil 捕獲鏈；後續 `!b` 便把 %option 交給 `xor i1`，LLVM 驗證
	// 直接失敗（'%lv.N' defined with type '%option' but expected 'i1'）。
	// 安全索引越界的 nil 由 emitCmp 的 payload 比較自然給出 false（見
	// mir/index_compare_test.go 的語言契約），不需要、也不應該往外傳播 option。
	if inf, isInf := root.(*InfixExpression); isInf && isBoolResultInfixOperator(inf.Operator) {
		return nil
	}
	// 根為算術（`+ - * / %`）且已帶型別節點（inferOptionArith 剛合成的推斷型別，
	// 或用戶顯式寫的 ?T）→ 本 pass 不介入。
	//
	// 合成的 `?T` 即整體捕獲語意：巢狀的可錯子運算式（`a + b / c`、`a + b * c`）
	// 由 codegen 逐層包裹，不需結構 desugar（實測 m1／n1–n3 皆正確）。用戶顯式
	// `?T` 同理，且必須原樣保留（否則顯式標註會被改寫成捕獲，破壞冪等）。
	//
	// 只有「型別節點仍為空」才讓路：此時 inferOptionArith 推斷失敗，繼續走下方
	// 捕獲路徑，讓巢狀的 option 運算元（`a + b / c` 中 b 為 ?T）／安全索引仍被就地
	// 捕獲，不比今日更漏。
	//
	// S3（2026-10-16.4）：inferOptionArith 不再就地寫 `s.Type`；推斷結果改放
	// `sem.InferredType` side-table。`a = b + c` 算術根且雙運算元為有號整數時由
	// inferOptionArith 推斷出 `?i64`，walker 把該事實以 `byOptionArith` 傳入，
	// 本短路生效，跳過結構 desugar；`a = x + 1`（x 為 option）則 inferOptionArith
	// 推不出，`byOptionArith` 為 false，捕獲照走，建構 `__cap_N` 暫存。
	//
	// 兩條短路合併成一個條件是安全的：`ls.Type != nil` 時 inferOptionArith 必定
	// 提前返回 false（顯式標註不碰），故二者互斥且並集即「根-算術已被別處收手」。
	if inf, isInf := root.(*InfixExpression); isInf && isOptionArithOperator(inf.Operator) && (ls.Type != nil || byOptionArith) {
		// 根-算術短路意味著「本陳述不捕獲」，因此必須**主動清掉**先前寫入的
		// 捕獲事實：analysisOnly 那一趟（prepareInferredTypes）跑在型別集合尚未
		// 補齊的時機，`byOptionArith` 常為 false，於是它會替同一條陳述記下一筆
		// 結構捕獲；真實那一趟短路後不覆寫，H0 就讀到過期事實、多產一條
		// `__cap_N` + KIf 鏈，而 AST 軌（不讀表）沒有 —— 兩軌 HIR 逐字節發散
		// （tests/byte-option-index.no 的 `j = k - 1 - i #{overflow=wrap}`，
		// 2026-11-09 由「range-for 迭代變數補型別」觸發）。
		// 只在此處清：這是唯一「型別系統已收手、結構捕獲不得介入」的判定，
		// 且同一趟 walk 內對同一節點的判定是穩定的（H0 軌不改 AST，重訪同答案）。
		if l.p != nil && l.p.sem != nil {
			l.p.sem.DeleteCaptureFact(ls)
		}
		return nil
	}
	// 根為 option 變數：賦值本身即整體拷貝，現有行為已正確。
	if id, isID := root.(*Identifier); isID && l.optionInnerOfVar(id.Value) != "" {
		return nil
	}
	// 根為安全索引（無內部可錯子表達式）：只合成 ?elem，越界 → nil 即捕獲。
	//
	// D7/D6：不再要求「所在函式有 ?T 結果參數」（原 `enclosingFuncHasOptResult`
	// 閘門已刪）—— 索引捕獲全函式生效，`x = arr[i]` 一律得到 `?elem`。
	if idx, isIdx := root.(*IndexExpression); isIdx && l.p.isSafeIndexBase(idx) {
		if elem := l.p.inferIndexElemType(idx); elem != "" {
			l.synthesizeNullableType(ls, elem)
		}
		return nil
	}
	// 根型別決定 option 內部型別 T（方案 §1「T 推斷」）：
	//   - 算術 Infix（`+ - * <<` …）：T = i64 —— option 內部資料一律 i64，
	//     見 lowerUnwrapAssign 對 ?T 內部型別的說明。
	//   - 呼叫：T = 回傳型別去 `?`。`a = g(b / c)` 的捕獲點在引數內，結果型別
	//     仍是 g 的回傳型別；回傳本身已是 option（`?T`）時整個呼叫即為 option，
	//     屬既有「賦值即整體拷貝」語意，不由此 pass 處理（保守跳過）。
	//   - 其餘（字面量、欄位存取…）語意未定，保守不改寫。
	var inner string
	switch r := root.(type) {
	case *InfixExpression:
		inner = "i64"
	case *CallExpression:
		rt := l.p.returnTypeFromCallExpr(r)
		if rt == "" || ty.IsOptionRaw(rt) {
			return nil
		}
		inner = rt
	default:
		return nil
	}
	var nodes []captureNode
	// S3-b 雙軌：開關打開時 collectCaptureNodes **必須**走「不改寫 AST」的分支
	//（即 analysisOnly 那一路，見該函式的 `if l.analysisOnly` 各段）。
	//
	// 不這麼做的實測後果（本函式會被 walker 多次走到）：第一次就地把 `o` 換成
	// `__cap_1`，而 addCaptureNode 已用 setVarType 給它登記了 `?i64` ⇒ 後續
	// pass 把合成標識當成**新的可錯源**再捕獲一次，Binds 裡存的是 `__cap_1`
	// 本身而非原始表達式，副表直接失去意義。
	//
	// rewritten 在 HIR 軌不使用（回傳 nil）：替換成 `__cap_N` 的動作改由
	// tohir 依副表即席完成，不產生也不改寫任何 AST。
	savedAnalysisOnly := l.analysisOnly
	if HIRCaptureEnabled {
		l.analysisOnly = true
	}
	rewritten := l.collectCaptureNodes(ls.Value, &nodes, ls.Token, false)
	l.analysisOnly = savedAnalysisOnly
	if len(nodes) == 0 {
		return nil
	}
	// 算術根的 inner 推導補正：上方 `case *InfixExpression: inner = "i64"`
	// 只對「整數算術」成立——codegen 的 option payload 慣例是整數算術（任意
	// 寬度，含 byte/u32/char）的結果一律 zext 至 i64（窄型別已 zext／符號擴展，
	// 見 lowerUnwrapAssign 對 ?T 內部型別與 ?= 暫存的說明），故硬編碼 i64 對
	// 它們正確。需要覆寫的只有「結果型別 ≠ i64」的兩種：
	//   - 浮點算術：結果是運算元的浮點型別（`a * b`，a/b 皆 ?f64 ⇒ ?f64；
	//     實測 tests/arr-test-tmp.no，?i64 會讓 checker 誤報格式串 'g'）。
	//   - str 拼接（`+`）：結果是 str。
	// 其餘（整數、型別不一致、未知）保留 i64。⚠️ 實測教訓：把 byte 移位組合
	// （aes.no 的 `(ek[x] << 24) | …`）覆寫成 ?byte 會讓 codegen 的 option
	// wrap 發出 `trunc i64 %c614 to i8` 而 LLVM 驗證失敗（'%c614' defined
	// with type 'i8' but expected 'i64'，tests/aes-vectors.no）。
	//
	// 2026-11-03（混型寬度規則）：option-arith 根的整數結果型別改為**左運算元
	// 的型別**（語言規則：`byte + i64` 的結果是 byte、值必須落在其範圍內，
	// 溢出 ⇒ err；回繞需顯式 `#{overflow=wrap}`）。這同時對齊了 MIR 側：
	// KInfix 的 Dst 型別本來就取左運算元（hir2mir typeOfNode），此前 parser
	// 給 ?i64、MIR 給 byte，兩邊不一致只能靠 option-wrap 的 type-pun 硬湊，
	// 疊上 emitConst 缺 i8（折疊 byte 常量恆 0）就是混型加法順序敏感 bug 的
	// 全鏈。移位/位運根（`<<`、`|` 等）不在 isOptionArithOperator 內，維持
	// i64 慣例——aes.no 的教訓場景不受影響。
	if inf, isInf := root.(*InfixExpression); isInf {
		if common := commonCaptureInner(nodes); common == "f32" || common == "f64" ||
			(common == "str" && inf.Operator == "+") {
			inner = common
		} else if isOptionArithOperator(inf.Operator) {
			ltName := l.intOperandTypeName(inf.Left)
			if ltName != "" {
				inner = ltName
			}
		}
	}
	// 顯式標註 ?T 時補內部守衛（推斷內部型別以顯式為準）。
	if ls.Type != nil {
		if explicit := ty.StripOptionRaw(typeString(ls.Type)); explicit != "" {
			inner = explicit
		}
	}
	// S3-b 第一步：把捕獲判定結果**物化**進副表（當下只寫不讀，無消費方）。
	//
	// 走到這裡代表「本陳述確定要捕獲」已判定完畢：inner 是最終內層型別，
	// nodes 是由內至外的捕獲綁定。日後 tohir 可直接讀本表產出 `KLet` + `KIf`
	// 鏈，捕獲就不再需要在 AST 層注入 `__cap_N` 合成節點（V4 違規，S3 backlog）。
	//
	// ⚠️ 本段**不改任何行為**：下方的結構改寫（預宣告 / 巢狀 match / 取代節點）
	// 照舊執行，副表純屬旁路記錄。
	if l.p != nil && l.p.sem != nil {
		binds := make([]CaptureBind, 0, len(nodes))
		for _, cn := range nodes {
			binds = append(binds, CaptureBind{Expr: cn.expr, Inner: cn.inner, Name: cn.name})
		}
		// WasDeclared 必須在預宣告判斷之前取值，且隨表帶出：它活在 lowerer 的
		// 走查期作用域（declaredLocals）裡，tohir 拿不到。取值時機見下方同名
		// 註解——declaredLocals 在本陳述的捕獲跑完之後才登記本陳述的名字。
		wasDeclared := l.declaredLocals[ls.Name.Value]
		l.p.sem.SetCaptureFact(ls, &CaptureFact{Inner: inner, Binds: binds, WasDeclared: wasDeclared})
	}
	// S3-b 雙軌：開關打開時**只記錄、不改寫 AST** —— 巢狀 match / 預宣告 /
	// 取代節點的結構改寫全部略過，交由 H0（tohir）讀副表產出等價的
	// `KLet` + `KIf` 鏈。型別推斷（synthesizeNullableType → sem.InferredType）
	// 仍須執行：它是 H0 產出 `?T` 型別的唯一來源。
	//
	// ⚠️ 此刻 H0 側產出尚未實作 ⇒ 開關為 true 時捕獲語義**缺失**，僅供副表
	// 記錄面與 AST 凍結的驗證，不得用於端到端編譯（見 HIRCaptureEnabled）。
	if HIRCaptureEnabled {
		l.synthesizeNullableType(ls, inner)
		return nil
	}
	// 目標是否在原始碼中已宣告（供下面的預宣告判斷）。
	//
	// 判定只能用 declaredLocals（walk 順序的宣告名單，參數在函式入口入帳）：
	// 它在本陳述的捕獲跑完之後才登記本陳述的名字（見 walker 的
	// `l.declaredLocals[ls.Name.Value] = true`），所以這裡看到的名字必然是
	// 「先前陳述／參數」宣告的，正是預宣告要區分的兩種情形。
	//
	// 曾經還有一條 `localDeclaredType` 回退，已於 2026-10-22 刪除：它把
	// **本陳述自己**在解析期登記的型別也算成「已宣告」，而捕獲會把本陳述連同
	// 它的型別節點一起替換掉，預宣告才是唯一能把 `?T` 型別建立起來的地方——
	// 漏掉它，MIR 只能從第一條臂（nil 臂的 `a = __cap_N` option 傳播）推導
	// 目標型別，於是 `xs = shs-sub(ln, i + 1, rb)`（callee 回傳 str，
	// filterInferableType 保留 str）捕獲後 xs 被錯定型別，`xs.len-bytes()`
	// 在 emitBuiltinLen 報 "unsupported receiver type i64"。解析期會登記的
	// 兩種來源（呼叫回傳推斷的 str/[]T/struct、本陳述顯式 `?T` 標註）都落在
	// 這條回退裡，故一併刪除。
	//
	// 先前的 `?=` 目標／match 臂綁定不走 declaredLocals，但它們登记的型別是
	// plain（?= 记的是解箱後的內層型別），會被上面 captureTargetAllowsOption
	// 的 localDefinitelyNonOption 先擋下，走不到這裡；本陳述是它們的首次
	// let 時，預宣告只是把型別重新建立一次，安全。
	wasDeclared := l.declaredLocals[ls.Name.Value]
	l.synthesizeNullableType(ls, inner)

	// analysisOnly 模式（prepareInferredTypes）：分析到此結束，後續建巢
	// match / 預宣告 / 取代節點的結構改寫對側表已是多餘。直接返回 nil 即可。
	if l.analysisOnly {
		return nil
	}

	block := l.buildCaptureChain(ls, inner, nodes, wasDeclared, rewritten)
	// S3-c：AST 軌把被捕獲的 LetStatement 就地替換成 buildCaptureChain 產出的
	// BlockStatement，原節點隨即從 AST 消失；其 `#{...}` 註解（住在原節點上）
	// 若不相隨搬運，就會在進 HIR 前丟失。H0 軌看凍結形態、不經此替換，
	// 故保留註解（見 parser/dump/hir_equivalence_test.go 的 hirCaptureKnownDivergence
	// 與 tests/arr-test-tmp.no 的 `#{index-out=0.0}`）。這是 AST 軌的既有缺陷；此處把
	// 原節點的註解 remap 到取代它的 BlockStatement，使兩軌註解都進 HIR（落在同一個
	// KBlock 上）、S3-c 切換零行為變化。
	//
	// 只在 AST 軌執行：本路徑（maybeCaptureOptionAssign 對 buildCaptureChain 的呼叫）
	// 僅在 !HIRCaptureEnabled 時抵達（H0 軌在上方 1304 行早退，改由 tohir 的
	// lowerCaptureToHIR 建鏈並直接 annotate 原語句）。若在 buildCaptureChain 內無條件
	// remap，H0 軌會经 c.stmt(block) 的 annotate(block) 与外层 annotate(ls) 重複掛兩次。
	if bs, ok := block.(*BlockStatement); ok && l.p != nil && l.p.sem != nil {
		if anns := l.p.sem.RawAnnotationsOf(ls); len(anns) > 0 {
			l.p.sem.SetRawAnnotations(bs, anns)
		}
	}
	return block
}

// buildCaptureChain 由「已判定要捕獲」的素材建出巢狀 match 結構（預宣告 +
// 綁定 + 三臂），回傳取代原陳述的 BlockStatement。
//
// S3-b：本函式是**兩條軌道的唯一實作**——
//   - AST 軌（默認）：由 maybeCaptureOptionAssign 就地改寫 AST 前呼叫；
//   - H0 軌（HIRCaptureEnabled）：由 tohir 的 lowerCaptureToHIR 以副表
//     （CaptureFact）重建的素材呼叫，產物**不寫回**用戶的 AST。
//
// 共用同一個建構函式是「HIR 逐字節一致」的根本保證：兩軌餵進來的是同一套
// 素材、走的是同一段 code、也同樣經 c.stmt / case *IfExpression 折疊，
// 差別只在**合成發生在哪裡**（parser 走查 vs H0）。
//
// 參數 rewritten 是最終賦值（子表達式已換成 `__cap_N`）；AST 軌由
// collectCaptureNodes 就地改寫取得，H0 軌由 substCaptureExprs 非破壞性取得。
func (l *lowerer) buildCaptureChain(ls *LetStatement, inner string, nodes []captureNode, wasDeclared bool, rewritten Expression) Statement {
	tok := ls.Token
	// 由最內層節點往外建巢狀 match；最內層 body 即最終賦值。
	bodyLS := &LetStatement{
		Token:       tok,
		Name:        ls.Name,
		Value:       rewritten,
		IsSynthetic: true,
		// OverflowMode 繼承：原陳述的 `#{overflow=wrap}` 行注解經 setStmtOverflowMode
		// 寫在 ls.OverflowMode 欄位上，但捕獲鏈把原陳述替換成嵌套 match 後，
		// 真正的整數運算落在最內層 ok 臂的這條合成賦值裡。tohir 只從
		// LetStatement.OverflowMode 欄位編碼 HIR overflow flags（KBlock 不編碼、
		// S3-c 的側表 remap 進不了 Flags），漏掉它，內層 add 在 codegen 退回
		// checked `llvm.*.with.overflow`——即使 u64 鏈上加法真溢出也產生 err
		// option 並沿資料流污染後續計算（sha512 調度 w29 首個真溢出即觸發，
		// 2026-10-30 crypto 回歸根因）。
		OverflowMode: ls.OverflowMode,
	}
	if l.captureRewritten == nil {
		l.captureRewritten = map[*LetStatement]bool{}
	}
	l.captureRewritten[bodyLS] = true
	body := Statement(bodyLS)
	for i := len(nodes) - 1; i >= 0; i-- {
		n := nodes[i]
		capIdent := &Identifier{Token: tok, Value: n.name}
		// nil/err 臂：把整個 option 結構拷貝進目標（IsPropagation 鏡像 ?= 的
		// 傳播賦值，避免 codegen 對 arm 內哨兵 it 綁定的處理把這次 store 吞掉）。
		copyArm := func() *BlockStatement {
			return &BlockStatement{Token: tok, Statements: []Statement{
				&LetStatement{Token: tok, Name: ls.Name, Value: capIdent, IsSynthetic: true, IsPropagation: true},
			}}
		}
		arms := []MatchArm{
			{Condition: &Identifier{Token: tok, Value: "nil"}, Body: copyArm(), IsBlockBody: true, Pos: posFromToken(tok), SkipItBinding: true},
			{Condition: &Identifier{Token: tok, Value: "err"}, Body: copyArm(), IsBlockBody: true, Pos: posFromToken(tok), SkipItBinding: true},
			{Condition: &Identifier{Token: tok, Value: "ok"}, Body: &BlockStatement{Token: tok, Statements: []Statement{body}}, IsBlockBody: true, Pos: posFromToken(tok), SkipItBinding: true},
		}
		sm := &SurfaceMatch{Token: tok, Matched: capIdent, Arms: arms}
		savedFuncName := l.p.curFuncName
		l.p.curFuncName = l.curFuncName
		lowered := l.p.desugarSurfaceMatchToIfExpr(sm)
		l.p.curFuncName = savedFuncName
		if lowered == nil {
			return nil
		}
		bind := &LetStatement{
			Token:       tok,
			Name:        &Identifier{Token: tok, Value: n.name},
			IsSynthetic: true,
			// IsInferred：這個 `?inner` 是 lowering 合成的，原始碼裡沒有。
			// 少了它，checker 的冗餘型別標註 lint（tcpoxtfd）會把它當成用戶寫的
			// 顯式標註並建議刪除——指向一個用戶根本看不到的臨時變數
			//（`__cap_1 ?i64 = …`）。
			Type: &NullableType{Token: tok, Type: &NamedType{Token: tok, Value: n.inner}, IsInferred: true},
			// OverflowMode 同上繼承：bind 的值運算式（n.expr）也可能含整數運算。
			OverflowMode: ls.OverflowMode,
			Value:        n.expr,
		}
		body = &BlockStatement{Token: tok, Statements: []Statement{
			bind,
			&ExpressionStatement{Token: tok, Expression: lowered},
		}}
	}
	var stmts []Statement
	// 目標尚未宣告時預先 `a ?T = nil` 宣告：所有臂都會寫入 a，nil 槽無堆指標，
	// 後續覆寫安全。已宣告為 ?T 時只需臂內重賦值。
	if !wasDeclared {
		stmts = append(stmts, &LetStatement{
			Token:       tok,
			Name:        ls.Name,
			IsSynthetic: true,
			// IsInferred：同上方 bind 的說明——合成的預宣告 `a ?T = nil` 不是
			// 用戶寫的標註，不得被 tcpoxtfd 建議刪除。
			Type:  &NullableType{Token: tok, Type: &NamedType{Token: tok, Value: inner}, IsInferred: true},
			Value: &NilLiteral{Token: tok},
		})
	}
	stmts = append(stmts, body)
	return &BlockStatement{Token: tok, Statements: stmts, CommentedNode: ls.CommentedNode}
}

// signedIntOperandType 回傳運算元的有號整數型別名（int/i64/...）。僅在型別
//
//	statically 可知且有號時回傳 ok：整數字面量 → i64；識別符 → 語義表查詢
//
// （self 用方法 receiver 型別）；括號展開。型別未知或非整數回 ok=false，
// 保守跳過推斷（i128 除外：codegen 對其退化為 wrap，不產生 option）。
func (l *lowerer) signedIntOperandType(e Expression) (string, bool) {
	switch x := unwrapLowerExpr(e).(type) {
	case *IntegerLiteral:
		return "i64", true
	case *Identifier:
		name := x.Value
		if name == "self" || name == "." {
			return l.lowerSelfType()
		}
		typ := ""
		if l.p.sem != nil {
			if t, has := l.p.sem.FuncVarType(l.curFuncName, name); has {
				typ = t
			}
		}
		if typ == "" {
			// 語義副表沒收錄的區域變數（無標註、RHS 是呼叫／欄位讀取的 let）：
			// 改用 AST 回放推斷。少了這一步，`n = data.len()` 之後的
			// `c = n / 16` 兩側都判定失敗 ⇒ c 無型別 ⇒ `c: { ok -> ... }`
			// 的 ok 臂退化成 `c == 0`、永不命中。
			typ = l.p.astLocalVarType(l.curFuncName, name)
		}
		if t, ok := lowerSignedIntName(typ); ok {
			return t, true
		}
		return "", false
	case *InfixExpression:
		// 巢狀算術運算元（`a + b * c` 的右運算元 `b * c`）：其值為 option 的
		// 內部 payload，型別即兩側較寬的有號整數型別。這是 D6 統一規則的必要
		// 條件 —— 否則根運算元判定不出型別，整個綁定就推不出 `?T`。
		//
		// 位元／移位（`(rem << 32) | (li & MASK)` 的左運算元）：結果是左運算元
		// 型別的 plain 整數（與 checker.inferExprType 同口徑），照樣是上面這條
		// 型別鏈的一環 —— 缺這格時 `cur` 的型別推不出，`cur % v` 就退化成裸 mod。
		if isBitwiseOperator(x.Operator) {
			return l.signedIntOperandType(x.Left)
		}
		if !isOptionArithOperator(x.Operator) {
			return "", false
		}
		lt, okLT := l.signedIntOperandType(x.Left)
		rt, okRT := l.signedIntOperandType(x.Right)
		if !okLT || !okRT {
			// 巢狀運算元裡的混合型別（`(base + off) * n` 其中 off 是 byte）：
			// 與 inferOptionArith 同一口徑 —— 無符號窄整數提升到有號側。
			if okLT && l.unsignedNarrowIntOperand(x.Right) {
				rt, okRT = lt, true
			} else if okRT && l.unsignedNarrowIntOperand(x.Left) {
				lt, okLT = rt, true
			}
		}
		if !okLT || !okRT {
			return "", false
		}
		if len(rt) > len(lt) {
			return rt, true
		}
		return lt, true
	case *DotExpression:
		// 欄位運算元（`d.hour * 3600`、`d.sec`）：型別取結構體宣告的欄位型別。
		// 與 computeAstLocalVarType 的欄位回放同一條規則。缺這格時行內直接用
		// 欄位做算術的綁定（time.date-to-unix 的
		// `ts = days * 86400 + d.hour * 3600 + …`）整條鏈都發不出 ?i64。
		if ft := l.p.astFieldAccessType(l.curFuncName, x); ft != "" {
			if t, ok := lowerSignedIntName(ft); ok {
				return t, true
			}
		}
		return "", false
	case *CallExpression:
		// 呼叫運算元（`nr = ek.len() / 16 - 1`、`x = n.to-i64() + 1`）：回傳型別
		// 取自簽名表 / 內建容器方法表（見 builtinContainerMethodReturnType）。
		// 缺這支時，凡是以呼叫開頭的算術都推不出 `?T`——aes 的 `nr` 由
		// `ek.len()` 起算，於是整條輪次鏈（nr → round → round-opt）全部無型別，
		// `round-opt: { ok -> round = it  -> }` 的 ok 臂不執行，dec-block 掛死。
		if rt := l.p.returnTypeFromCallExpr(x); rt != "" {
			if t, ok := lowerSignedIntName(rt); ok {
				return t, true
			}
			if ty.IsOptionRaw(rt) {
				return lowerSignedIntName(ty.StripOptionRaw(rt))
			}
		}
		return "", false
	default:
		return "", false
	}
}

// isOptionArithOperator 回報運算子是否屬「統一 option 規則」（D6）涵蓋的整數
// 算術運算：`+ - * / %`。字串拼接的 `+`、浮點／char／無號運算皆由
// signedIntOperandType 的型別判定排除，不在此另作區分。
func isOptionArithOperator(op string) bool {
	switch op {
	case "+", "-", "*", "/", "%":
		return true
	}
	return false
}

// lowerFloatName 將型別名歸一到浮點家族（f64 / f32）；非浮點回 ok=false。
// `float` 是 f64 的別名（std/float.no 的原始型別方法掛在這個名字上）。
func lowerFloatName(t string) (string, bool) {
	switch t {
	case "f64", "float":
		return "f64", true
	case "f32":
		return "f32", true
	}
	return "", false
}

// floatOperandType 解析浮點算術運算元的型別（f64 / f32）。與
// signedIntOperandType 同構，但只認浮點家族：整數、str、未知型別一律
// ok=false。型別未知時**不**猜——浮點推斷只服務 `#{overflow=error}`，
// 猜錯會把整數運算錯誤地包成 `?f64`。
func (l *lowerer) floatOperandType(e Expression) (string, bool) {
	switch x := unwrapLowerExpr(e).(type) {
	case *FloatLiteral:
		return "f64", true
	case *Identifier:
		name := x.Value
		typ := ""
		if name == "self" || name == "." {
			// 原始型別方法的接收者（`float.div` 的 self）：取結果參數宣告型別。
			if l.curFuncDef != nil && len(l.curFuncDef.Results) > 0 {
				if r := l.curFuncDef.Results[0]; r != nil && r.Name == "self" && r.Type != nil {
					typ = typeString(r.Type)
				}
			}
		} else {
			if l.p.sem != nil {
				if t, has := l.p.sem.FuncVarType(l.curFuncName, name); has {
					// FuncVarType 的剝前綴 fallback 會跨到同名的別的模組函式
					//（math.pow 的 f64 res → number.pow 的 i64 res）。若本函式
					// 已有自己的局部變數表，只認精確鍵：表在、名字不在 ⇒ 對本
					// 函式而言該名字未知，不借用別人的。只有本函式整張表都不存在
					//（AST blob 回放少一層模組前綴）才需要 fallback。
					_, fnHasTable := l.p.sem.FuncVarTypes[l.curFuncName]
					_, exact := l.p.sem.FuncVarTypes[l.curFuncName][name]
					if !fnHasTable || exact {
						typ = t
					}
				}
			}
			if typ == "" {
				typ = l.p.astLocalVarType(l.curFuncName, name)
			}
		}
		if typ == "" {
			return "", false
		}
		if t, ok := lowerFloatName(ty.StripOptionRaw(typ)); ok {
			return t, true
		}
		return "", false
	case *GroupedExpression:
		return l.floatOperandType(x.Expression)
	case *PrefixExpression:
		return l.floatOperandType(x.Right)
	case *InfixExpression:
		// 巢狀算術運算元（`a + b * c` 的 `b * c`）：兩側皆浮點時結果是較寬那側。
		if !isOptionArithOperator(x.Operator) {
			return "", false
		}
		lt, okLT := l.floatOperandType(x.Left)
		rt, okRT := l.floatOperandType(x.Right)
		if !okLT || !okRT {
			return "", false
		}
		if rt == "f64" || lt == "f64" {
			return "f64", true
		}
		return "f32", true
	case *CastExpression:
		// `x as f64` / `n as f32`
		if x.Type != nil {
			if t, ok := lowerFloatName(typeString(x.Type)); ok {
				return t, true
			}
		}
		return "", false
	case *DotExpression:
		// 欄位運算元：型別取結構體宣告的欄位型別（與 signedIntOperandType 同口徑）。
		if ft := l.p.astFieldAccessType(l.curFuncName, x); ft != "" {
			return lowerFloatName(ty.StripOptionRaw(ft))
		}
		return "", false
	case *CallExpression:
		// 呼叫運算元：回傳型別取自簽名表 / 內建方法表。
		if rt := l.p.returnTypeFromCallExpr(x); rt != "" {
			return lowerFloatName(ty.StripOptionRaw(rt))
		}
		return "", false
	}
	return "", false
}

// inferOptionFloatArith 是浮點 `#{overflow=error}` 的型別推斷：把目標登記成
// `?f64` / `?f32`，讓下游（checker 的 option 檢查、MIR 的非有限檢查）復用顯式
// `v ?f64 = ...` 的路徑。推斷不出浮點型別時不改寫——寧可讓註解被判無效，
// 也不要把整數／字串運算錯誤地包成浮點 option。
func (l *lowerer) inferOptionFloatArith(s *LetStatement) bool {
	if s == nil || s.IsSynthetic || s.Name == nil || s.Value == nil || s.Type != nil {
		return false
	}
	if !l.captureTargetAllowsOption(s) {
		return false
	}
	inf, ok := unwrapLowerExpr(s.Value).(*InfixExpression)
	if !ok || !isOptionArithOperator(inf.Operator) {
		return false
	}
	lt, okLT := l.floatOperandType(inf.Left)
	rt, okRT := l.floatOperandType(inf.Right)
	if !okLT || !okRT {
		return false
	}
	base := lt
	if rt == "f64" || lt == "f64" {
		base = "f64"
	} else {
		base = "f32"
	}
	l.publishInferredType(s, "?"+base)
	return true
}

// inferPlainFloatArith 把「無 `#{overflow=error}` 的浮點算術綁定」登記為 plain
// f64 / f32（IEEE 預設語義：溢位得 ±inf、除零得 NaN，結果是普通浮點值而非 ?T）。
//
// 為什麼必須登記（2027-01-01 修正）：浮點算術結果是 plain 值，不進 option 推斷
// 鏈，於是 `c = a + b`（a/b 為 f64）在語義副表裡完全沒有型別。後果有兩個：
//   - `c: { ok -> it }` 的主語型別查不到，checker 的 optmism1（plain 主語配
//     option 臂）保守跳過；降糖卻仍按 option match 讀 tag，把 f64 的位模式當
//     tag 比較 → 任何臂都不進、it 得到垃圾（實測靜默無輸出）；
//   - 後續 `c / d`、`c.to-str()` 等也跟著失去型別鏈。
//
// 與 inferBitwiseResult 同定位：不產生 option 捕獲，只把 plain 型別發布進副表。
// 刻意用 publishPlainType（不寫 InferredType）：浮點算術本來就能由 MIR 依
// 運算元型別正確發碼，此處只補「變數型別副表」供 optmism1 / match 降糖查詢
// （`c: { ok -> … }` 需要知道 c 是 plain f64 才會報錯）；寫 InferredType 會讓
// enum 臂載荷綁定型別在 blob 重建路徑上多一條無法還原的事實。
// `#{overflow=error}` 的 ?f64/?f32 已由 inferOptionFloatArith 發出，這裡見到
// error 模式直接返回，絕不覆寫；運算元本身是 option（`?f64 + ?f64`）也不猜——
// 那走 nil/err 傳播，不是 plain 浮點。
func (l *lowerer) inferPlainFloatArith(s *LetStatement) {
	if l == nil || s == nil || s.IsSynthetic || s.Name == nil || s.Value == nil || s.Type != nil {
		return
	}
	if s.OverflowMode == "error" {
		return
	}
	inf, ok := unwrapLowerExpr(s.Value).(*InfixExpression)
	if !ok || !isOptionArithOperator(inf.Operator) {
		return
	}
	lt, okLT := l.floatOperandType(inf.Left)
	rt, okRT := l.floatOperandType(inf.Right)
	if !okLT && !okRT {
		return
	}
	if l.operandValueIsOption(inf.Left) || l.operandValueIsOption(inf.Right) {
		return
	}
	// 口徑與 infixOptionElemType 一致：任一側 f64 → f64，否則 f32（混合整數
	// 運算元由浮點側提升）。
	base := "f32"
	if (okLT && lt == "f64") || (okRT && rt == "f64") {
		base = "f64"
	}
	l.publishPlainType(s, base)
}

// charOperandType 回報算術運算元是否為 char（含 ?char）。Nolang 的 char 是
// 0..0x10FFFF 的碼點，不是 i64 的別名：char 算術保持 char 型別，結果越界
// （包括負數）由 option 路徑回 err，而不是悄悄拓寬成 i64 回繞。
// 與 floatOperandType 同構：型別未知時不猜，避免把 i64 誤判成 char。
func (l *lowerer) charOperandType(e Expression) bool {
	switch x := unwrapLowerExpr(e).(type) {
	case *CharLiteral:
		return true
	case *Identifier:
		name := x.Value
		typ := ""
		if name == "self" || name == "." {
			if l.curFuncDef != nil && len(l.curFuncDef.Results) > 0 {
				if r := l.curFuncDef.Results[0]; r != nil && r.Name == "self" && r.Type != nil {
					typ = typeString(r.Type)
				}
			}
		} else {
			if l.p.sem != nil {
				if t, has := l.p.sem.FuncVarType(l.curFuncName, name); has {
					_, fnHasTable := l.p.sem.FuncVarTypes[l.curFuncName]
					_, exact := l.p.sem.FuncVarTypes[l.curFuncName][name]
					if !fnHasTable || exact {
						typ = t
					}
				}
			}
			if typ == "" {
				typ = l.p.astLocalVarType(l.curFuncName, name)
			}
		}
		return typ != "" && ty.StripOptionRaw(typ) == "char"
	case *IndexExpression:
		if elem := l.p.inferIndexElemType(x); elem != "" {
			return ty.StripOptionRaw(elem) == "char"
		}
		return false
	case *DotExpression:
		if ft := l.p.astFieldAccessType(l.curFuncName, x); ft != "" {
			return ty.StripOptionRaw(ft) == "char"
		}
		return false
	case *CallExpression:
		if rt := l.p.returnTypeFromCallExpr(x); rt != "" {
			return ty.StripOptionRaw(rt) == "char"
		}
		return false
	case *CastExpression:
		return x.Type != nil && typeString(x.Type) == "char"
	case *PrefixExpression:
		return l.charOperandType(x.Right)
	case *InfixExpression:
		return isOptionArithOperator(x.Operator) &&
			(l.charOperandType(x.Left) || l.charOperandType(x.Right))
	}
	return false
}

// infixOptionElemType 回報算術 Infix 在 ?= 語境下應產生的 option payload 型別：
// 任一側是浮點 ⇒ f64/f32（非有限檢查），任一側是 char ⇒ char（碼點範圍檢查），
// 其餘 ⇒ i64（溢位檢查）。
// 位元/比較/邏輯運算子不是 option，但它們不會走到 ?= 的算術 payload 分支
// （rhsDefinitelyNonOption / infixMayOverflow 已擋），在此回 i64 不影響行為。
//
// 「任一側」而非「兩側皆浮點」是必要的：Nolang 的浮點算術會把整數運算元
// 提升為浮點（`a f64 * 2` / `a f64 * b i64` 的結果都是 f64，MIR 依宣告型別
// coerce），typed binding `q ?f64 = a * 2` 就是靠這條路徑得到 12。若只在兩側
// 皆浮點時判 f64，`a * 2` 會落回 i64 payload ⇒ fptosi + smul 把 12 當位模式
// （6e-323）。
//
// 必須與 typed binding `q ?f64 = a * b` 的浮點語意（hir2mir KInfix 在 resTyp
// 為 option 時由 payload 決定 fmul/有限檢查）同口徑，否則同一個 f64 乘法在
// `?=` 與 `?f64 =` 兩條路徑會產生不同 payload 型別。
func (l *lowerer) infixOptionElemType(v *InfixExpression) string {
	if v == nil || !infixMayOverflow(v.Operator) {
		return "i64"
	}
	lt, okL := l.floatOperandType(v.Left)
	rt, okR := l.floatOperandType(v.Right)
	if !okL && !okR {
		if l.charOperandType(v.Left) || l.charOperandType(v.Right) {
			return "char"
		}
		return "i64"
	}
	if lt == "f64" || rt == "f64" {
		return "f64"
	}
	return "f32"
}

// isBoolResultInfixOperator reports infix operators whose result is a plain
// bool (comparisons and logical connectives). Unlike the D6 arithmetic family,
// these CONSUME their option operands: emitCmp compares the ok-payload, and a
// nil/err operand simply makes the comparison false. They therefore yield a
// bool, not a ?T, and must not be rewritten into an option capture chain by
// maybeCaptureOptionAssign. See the comment at that call site.
func isBoolResultInfixOperator(op string) bool {
	switch op {
	case "==", "!=", "<", "<=", ">", ">=", "&&", "||":
		return true
	}
	return false
}

// lowerSelfType 回傳當前方法 receiver（self）的有號整數型別；非方法或
// 非整數接收者回 ok=false。
func (l *lowerer) lowerSelfType() (string, bool) {
	fd := l.curFuncDef
	if fd == nil || !fd.IsMethodDef || len(fd.Results) == 0 {
		return "", false
	}
	if r := fd.Results[0]; r != nil && r.Name == "self" && r.Type != nil {
		return lowerSignedIntName(typeString(r.Type))
	}
	return "", false
}

// unwrapLowerExpr 剝除括號節點，回傳內層表達式。
func unwrapLowerExpr(e Expression) Expression {
	for {
		g, ok := e.(*GroupedExpression)
		if !ok || g.Expression == nil {
			return e
		}
		e = g.Expression
	}
}

// lowerSignedIntName 判定型別字串是否為可產生 option 的有號整數型別：
// 接受 int/i8/i16/i32/i64（含 number.int 等限定名與 *int 指標形式），
// 拒絕無號（u8..u128/byte）、i128（codegen 退化 wrap）、f32/f64、str 等
// 已宣告型別、以及已為 option（?T）的型別。
func lowerSignedIntName(typ string) (string, bool) {
	typ = strings.TrimSpace(typ)
	if typ == "" || ty.IsOptionRaw(typ) {
		return "", false
	}
	typ = ty.StripPtrAllRaw(typ)
	if i := strings.LastIndex(typ, "."); i >= 0 {
		typ = typ[i+1:]
	}
	switch typ {
	case "int", "i8", "i16", "i32", "i64":
		return typ, true
	}
	return "", false
}

// unsignedNarrowIntType 回報型別名是否為「無符號窄整數」（byte / u8 / u16 / u32）。
//
// 這類型別**單獨**參與算術時靜默回繞 —— 語言約定 byte / char 沒有 option 機制、
// 不受 `#{overflow=...}` 管轄。但與有號整數**混合**時（`pos i64 + len-byte byte`）
// 會提升到有號側型別，結果是有號整數，溢出照樣回 err ⇒ 整體屬於 option 算術。
//
// u64 / u128 刻意不在列：它們比 i64 更寬，混合後的結果是無符號，溢出語意另有一套。
func unsignedNarrowIntType(typ string) bool {
	typ = ty.StripPtrAllRaw(strings.TrimSpace(typ))
	if ty.IsOptionRaw(typ) {
		typ = ty.StripOptionRaw(typ)
	}
	if i := strings.LastIndex(typ, "."); i >= 0 {
		typ = typ[i+1:]
	}
	switch typ {
	case "byte", "u8", "u16", "u32":
		return true
	}
	return false
}

// unsignedNarrowIntOperand 回報運算元 e 的靜態型別是否為無符號窄整數。
// 只認局部變數／參數：欄位與呼叫回傳走 signedIntOperandType 自己的分支，
// 那裡若是有號就已是 option 算術，不需要這條回落。
func (l *lowerer) unsignedNarrowIntOperand(e Expression) bool {
	id, ok := unwrapLowerExpr(e).(*Identifier)
	if !ok {
		return false
	}
	name := id.Value
	// 同 operandPlainType：`it` 的名字槽在函式內是共用的，跨臂型別不可信。
	if name == "self" || name == "." || name == "it" || name == "_" {
		return false
	}
	typ := ""
	if l.p.sem != nil {
		if t, has := l.p.sem.FuncVarType(l.curFuncName, name); has {
			typ = t
		}
	}
	if typ == "" {
		typ = l.p.astLocalVarType(l.curFuncName, name)
	}
	return unsignedNarrowIntType(typ)
}

// carryOverflowAnnotation 把被安全索引 desugar 取代的原陳述之 `#{overflow=...}`
// 條目轉掛到取代節點上。
//
// 安全索引 desugar 會以全新的 match/Block 取代原陳述（`arr[idx] = v` →
// `__tmp = arr[idx]` + match），而 `#{overflow=wrap}` 這類**行註解**是綁在原陳述
// 節點上的。若不轉移，取代節點就變成「未標註」：
//   - lint（checker.ValidateIntOverflow，跑在 lowering 之後的程式上）會把
//     索引算式 `arr[base + i]` 裡真正的整數運算當成未處理而繼續報告
//     （ovf-int-default），即使原始碼上方明明寫了 `#{overflow=wrap}`；
//   - 型別校驗（checker.overflowModeFromSem）也讀不到模式。
//
// 這正是「加了註解卻仍被誤報」的根因，故在此把 overflow 條目一併帶到取代節點
// （只帶 overflow，不帶 index-out：index-out 的語意已由 desugar 本身實現）。
//
// 註解來源有兩個：側表條目（Ident 開頭的陳述由 parser 直接附加），以及
// OverflowMode 欄位（`.field[i] = v` / `return ...` 這類無法直接附加的陳述，
// 行注解只寫欄位而不進側表，以免 formatter 把同一行註解印兩次）。
func (l *lowerer) carryOverflowAnnotation(from Node, to Statement) {
	if l.p.sem == nil || to == nil || isNil(from) {
		return
	}
	entries := l.p.overflowEntries(l.p.sem.RawAnnotationsOf(from))
	if len(entries) == 0 {
		entries = l.p.overflowEntries(l.p.sem.AnnotationsOf(from))
	}
	if len(entries) == 0 {
		if mode := overflowModeFieldOf(from); mode != "" {
			entries = []*AnnotationEntry{{
				Key:   "overflow",
				Value: &AnnotationIdentValue{Value: mode},
			}}
		}
	}
	if len(entries) == 0 {
		return
	}
	l.p.sem.SetRawAnnotations(to, entries)
}

// stmtHasOverflowAnnotation 回報陳述是否帶有 `#{overflow=...}` 行註解（側表條目
// 或 OverflowMode 欄位）。捕獲 pass 用它判斷「本陳述／外層陳述已由用戶顯式處理
// 溢出語義」而整棵子樹跳過改寫。
func (l *lowerer) stmtHasOverflowAnnotation(n Node) bool {
	if isNil(n) || l.p.sem == nil {
		return false
	}
	if len(l.p.overflowEntries(l.p.sem.RawAnnotationsOf(n))) > 0 {
		return true
	}
	if len(l.p.overflowEntries(l.p.sem.AnnotationsOf(n))) > 0 {
		return true
	}
	return overflowModeFieldOf(n) != ""
}

// overflowModeFieldOf 讀取陳述節點的 OverflowMode 欄位（行注解在無法直接附加
// 註解的陳述上只寫此欄位）。欄位集合與 setStmtOverflowMode 保持一致。
func overflowModeFieldOf(n Node) string {
	switch s := n.(type) {
	case *ForStatement:
		return s.OverflowMode
	case *ExpressionStatement:
		return s.OverflowMode
	case *LetStatement:
		return s.OverflowMode
	case *ReturnStatement:
		return s.OverflowMode
	case *MultiAssignStatement:
		return s.OverflowMode
	}
	return ""
}

// isContainerOrStructElem 報告元素型別 elem 是否為非标量（容器或結構體）。
// 容器以 [ 開頭（[]T / [N]T / [K]V）；其餘非标量識別字型別（如結構體）視為結構體。
func isContainerOrStructElem(elem string) bool {
	if elem == "" {
		return false
	}
	if strings.HasPrefix(elem, "[") {
		return true
	}
	switch elem {
	case "f64", "f32", "bool", "str", "txt", "byte", "char",
		"i8", "i16", "i32", "i64", "i128", "u8", "u16", "u32", "u64", "u128":
		return false
	}
	return true
}

// compositeElemKind 描述元素型別屬於哪一種複合型別。
const (
	compositeSlice  = iota // []T
	compositeArray         // [N]T
	compositeMap           // [K]V
	compositeStruct        // 具名結構體
)

// splitBracketType 拆分以 '[' 開頭的複合型別字串，取第一對方括號內的內容與其後
// 剩餘部分。例：[]i64 → ("", "i64")；[3]i64 → ("3", "i64")；[str]i64 → ("str","i64")。
func splitBracketType(elem string) (inner string, rest string, ok bool) {
	if !strings.HasPrefix(elem, "[") {
		return "", "", false
	}
	depth := 0
	for i := 0; i < len(elem); i++ {
		switch elem[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return elem[1:i], elem[i+1:], true
			}
		}
	}
	return "", "", false
}

// classifyCompositeElem 分類複合元素型別。
// elemType 是容器內的元素型別（映射則為值型別）；size 只在定長陣列時有意義；
// keyType 只在映射時有意義。
func classifyCompositeElem(elem string) (kind int, elemType string, size int64, keyType string) {
	if inner, rest, ok := splitBracketType(elem); ok {
		if inner == "" {
			return compositeSlice, rest, 0, ""
		}
		if n, err := strconv.ParseInt(inner, 10, 64); err == nil {
			return compositeArray, rest, n, ""
		}
		return compositeMap, rest, 0, inner
	}
	return compositeStruct, "", 0, ""
}

// zeroValueLiteralFor 依元素型別 elem 產生越界預設值字面量：
// 切片 → 空 ArrayLiteral（WasSliceLiteral）；定長陣列 → N 個零元素；
// 映射 → 空 MapLiteral；結構體 → 零 StructLiteral。
func zeroValueLiteralFor(tok lexer.Token, elem string) Expression {
	kind, elemType, size, _ := classifyCompositeElem(elem)
	switch kind {
	case compositeMap:
		return &MapLiteral{Token: tok, Pairs: nil}
	case compositeArray:
		elems := []Expression{}
		for i := int64(0); i < size; i++ {
			elems = append(elems, scalarZeroLiteral(tok, elemType))
		}
		return &ArrayLiteral{
			Token:    tok,
			Size:     &IntegerLiteral{Token: tok, Value: size, Raw: strconv.FormatInt(size, 10)},
			Elements: elems,
		}
	case compositeSlice:
		return &ArrayLiteral{Token: tok, Elements: []Expression{}, WasSliceLiteral: true}
	default:
		return &StructLiteral{Token: tok, Type: elem, Fields: nil}
	}
}

// scalarZeroLiteral 產生型別 typeName 的零值字面量；複合型別遞迴展開。
func scalarZeroLiteral(tok lexer.Token, typeName string) Expression {
	switch typeName {
	case "f64", "f32":
		return &FloatLiteral{Token: tok, Value: 0, Raw: "0"}
	case "bool":
		return &BooleanLiteral{Token: tok, Value: false}
	case "str", "txt":
		return &StringLiteral{Token: tok, Value: "", Raw: "''"}
	default:
		// 未列出的識別字型別可能是結構體 / 容器，遞迴取複合零值，
		// 其餘（整數族）一律 i64 0。typeName 在遞迴中嚴格變短，必然終止。
		if isContainerOrStructElem(typeName) {
			return zeroValueLiteralFor(tok, typeName)
		}
		return &IntegerLiteral{Token: tok, Value: 0, Raw: "0"}
	}
}

// preRegisterEnumArmBindings 在展開 match 之前，先依「被匹配變數的靜態型別」把
// 帶載荷變體析構臂（`some(v) ->` / `rect(w, h) ->`）的綁定名與其欄位型別登記進
// 函式作用域符號表。lowerSurfaceMatch 是先自底向上 walk arm 體（其中可能含有以該
// 綁定變數為主體的嵌套 match），之後才 buildMatchDesugar；若不預先登記，內層 match
// 在解析期查不到綁定變數的型別，就會把它自己的變體臂 `a(v)` 當成普通呼叫，導致
// `v` 未定義。此處登記後，內層 match 便能正確解析自身變體並繼續綁定載荷。
func (l *lowerer) preRegisterEnumArmBindings(sm *SurfaceMatch) {
	if sm == nil || len(sm.Arms) == 0 {
		return
	}
	p := l.p
	mt := ""
	if ident, ok := sm.Matched.(*Identifier); ok {
		if t, ok := p.funcVarType(l.curFuncName, ident.Value); ok {
			mt = t
		}
		if mt == "" {
			mt = p.astLocalVarType(l.curFuncName, ident.Value)
		}
	} else {
		mt = p.indexedEnumMatchElem(sm.Matched, sm.Arms)
	}
	if mt == "" {
		return
	}
	if _, isEnum := p.enumVariantsOf(mt); !isEnum {
		return
	}
	saved := p.curFuncName
	p.curFuncName = l.curFuncName
	defer func() { p.curFuncName = saved }()
	for i := range sm.Arms {
		a := &sm.Arms[i]
		call, ok := a.Condition.(*CallExpression)
		if !ok || len(call.Arguments) == 0 {
			continue
		}
		fn, ok := call.Function.(*Identifier)
		if !ok {
			continue
		}
		names := make([]string, 0, len(call.Arguments))
		allBare := true
		for _, arg := range call.Arguments {
			id, isID := arg.(*Identifier)
			if !isID {
				allBare = false
				break
			}
			names = append(names, id.Value)
		}
		if !allBare {
			continue
		}
		fts := p.enumVariantFieldTypes(mt, fn.Value)
		if len(fts) == 0 || len(fts) != len(names) {
			continue
		}
		if p.sem.DeclaredVars == nil {
			p.sem.DeclaredVars = make(map[string]bool)
		}
		for k, nm := range names {
			p.sem.DeclaredVars[nm] = true
			if fts[k] != "" {
				p.sem.SetFuncVarType(l.curFuncName, nm, fts[k])
				p.setVarType(nm, fts[k])
			}
		}
	}
}

// matchArmCovers reports which of the option's three cases (nil / err / ok) an
// arm claims. A combined arm (`nil || err ->`) claims both.
func matchArmCovers(a *MatchArm) (nilOK, errOK, okOK bool) {
	for _, pat := range a.MultiOptionPatterns {
		switch pat {
		case "nil":
			nilOK = true
		case "err":
			errOK = true
		case "ok":
			okOK = true
		}
	}
	switch c := a.Condition.(type) {
	case *NilLiteral:
		nilOK = true
	case *Identifier:
		switch c.Value {
		case "nil":
			nilOK = true
		case "err":
			errOK = true
		case "ok":
			okOK = true
		}
	}
	// `ok ->` is the dotVal arm; `ok(cond) ->` carries a raw boolean condition.
	if a.IsDotVal || a.IsRawCond {
		okOK = true
	}
	return nilOK, errOK, okOK
}

// rejectItInNonOkArm rejects `it` inside a catch-all `->` arm that is not
// provably the ok arm.
//
// `it` is meaningful only where the matched option is known to hold a value:
// an explicit `ok ->` arm, or a catch-all `->` that runs only after BOTH `nil`
// and `err` have been claimed by earlier arms. A bare `->` with no such arms
// still receives nil/err, so `it` there is uninitialized payload — the
// compiler must say so instead of silently emitting a deref.
func (l *lowerer) rejectItInNonOkArm(sm *SurfaceMatch) {
	if sm == nil {
		return
	}
	// 只對 option 型別的 match 生效。enum / 純值 match 的 catch-all 臂裡 `it`
	// 就是被匹配的值本身（不存在 nil / err 的可能），不能報錯。
	if ident, ok := sm.Matched.(*Identifier); ok {
		if t, ok := l.p.sem.FuncVarType(l.curFuncName, ident.Value); ok {
			if _, isEnum := l.p.enumVariantsOf(t); isEnum {
				return
			}
			if !ty.IsOptionRaw(t) && !strings.Contains(t, "|") {
				return
			}
		}
	} else {
		// 非識別符主體：無從判定是否為 option，不報。裸 match（`{ cond -> ... }`）
		// 沒有主體，`it` 指的是外層 match 綁的那個值，也不該由這裡判定。
		return
	}
	var nilCovered, errCovered, okCovered bool
	for i := range sm.Arms {
		n, e, o := matchArmCovers(&sm.Arms[i])
		nilCovered = nilCovered || n
		errCovered = errCovered || e
		okCovered = okCovered || o
	}
	// The catch-all arm gets every case the explicit arms did NOT claim. `it`
	// has a single well-defined meaning only when exactly one case is left:
	//   nil+err claimed -> `->` is ok  (it = the value)
	//   ok+nil  claimed -> `->` is err (it = the error message)
	//   ok+err  claimed -> `->` is nil (it = nil)
	// Anything else means `it` may be any of several unrelated things.
	remaining := 0
	if !nilCovered {
		remaining++
	}
	if !errCovered {
		remaining++
	}
	if !okCovered {
		remaining++
	}
	if remaining <= 1 {
		return
	}
	for i := range sm.Arms {
		a := &sm.Arms[i]
		// Only the catch-all `->` arm is ambiguous. `ok ->` (isDotVal) and
		// explicit pattern arms are fine.
		if !a.IsWildcard || a.IsDotVal || a.SkipItBinding {
			continue
		}
		if !armUsesIt(a.Body) {
			continue
		}
		line, col := a.Pos.Line, a.Pos.Column
		if line == 0 && a.Body != nil && len(a.Body.Statements) > 0 {
			line = a.Body.Statements[0].Pos().Line
			col = a.Body.Statements[0].Pos().Column
		}
		var missing []string
		if !nilCovered {
			missing = append(missing, "nil")
		}
		if !errCovered {
			missing = append(missing, "err")
		}
		if !okCovered {
			missing = append(missing, "ok")
		}
		l.p.saveErrorf("rgzkvjhx", "line %d, column %d: `it` is not valid in this arm: the catch-all `->` arm may receive %s; claim them with explicit arms (e.g. `nil ->` / `err ->`) or use `ok ->` before reading `it`",
			line, col, strings.Join(missing, " / "))
	}
}

// armUsesIt reports whether an arm body references the implicit `it` binding.
// Nested matches are NOT scanned except for their subject: their arms bind
// their own `it`, which belongs to the inner match, not this one.
func armUsesIt(body *BlockStatement) bool {
	if body == nil {
		return false
	}
	seen := make(map[uintptr]bool)
	var scan func(v reflect.Value) bool
	scan = func(v reflect.Value) bool {
		switch v.Kind() {
		case reflect.Ptr:
			if v.IsNil() {
				return false
			}
			p := v.Pointer()
			if seen[p] {
				return false
			}
			seen[p] = true
			switch n := v.Interface().(type) {
			case *Identifier:
				return n.Value == "it"
			case *SurfaceMatch:
				return n.Matched != nil && scan(reflect.ValueOf(n.Matched))
			}
			return scan(v.Elem())
		case reflect.Interface:
			if v.IsNil() {
				return false
			}
			if v.Elem().Type() == surfaceMatchPtrType {
				sm, ok := v.Elem().Interface().(*SurfaceMatch)
				if ok {
					return sm.Matched != nil && scan(reflect.ValueOf(sm.Matched))
				}
			}
			return scan(v.Elem())
		case reflect.Slice, reflect.Array:
			for i := 0; i < v.Len(); i++ {
				if scan(v.Index(i)) {
					return true
				}
			}
		case reflect.Struct:
			for i := 0; i < v.NumField(); i++ {
				if scan(v.Field(i)) {
					return true
				}
			}
		}
		return false
	}
	return scan(reflect.ValueOf(body))
}

// lowerSurfaceMatch 將單個表層 match 節點展開為核心 AST。
// 先自底向上處理 matched 與各 arm 內部（嵌套 match），再建 if 鏈。
func (l *lowerer) lowerSurfaceMatch(sm *SurfaceMatch) Expression {
	if os.Getenv("NOLANG_DEBUG_IT") != "" {
		if ident, ok := sm.Matched.(*Identifier); ok {
			fmt.Fprintf(os.Stderr, "[debug-it] lowerSurfaceMatch: matched=%q curFuncName=%q\n", ident.Value, l.curFuncName)
		} else if sm.Matched == nil {
			fmt.Fprintf(os.Stderr, "[debug-it] lowerSurfaceMatch: matched=nil (bare match) curFuncName=%q\n", l.curFuncName)
		} else {
			fmt.Fprintf(os.Stderr, "[debug-it] lowerSurfaceMatch: matched=%T curFuncName=%q\n", sm.Matched, l.curFuncName)
		}
	}
	// 先把析構綁定名/型別登記進符號表，內層 match 才能解析其主體型別。
	// PreChecked 由 lowerer.walk 的 defer 分支在預設路徑上已設（S1 翻轉後），
	// 此處跳過以免 js/wasm 展開路徑二次重報 `it` 非法使用等診斷。
	if !sm.PreChecked {
		l.preRegisterEnumArmBindings(sm)
		// `it` 只在「可證明是 ok」的臂裡有效：catch-all `->` 臂若前面沒有把 nil 與
		// err 都處理掉，走到這裡時值仍可能是 nil 或 err，讀 `it` 沒有意義（且會
		// 讀到未初始化的載荷）。此時若臂體用到 `it`，直接報錯——必須改用 `ok ->`
		// 或補上 `nil ->` / `err ->`。檢查必須在 walk 之前做：walk 會把內層 match
		// 展開成 if/else 並插入它自己的合成 `let it`，那之後就分不清 `it` 屬於哪層。
		l.rejectItInNonOkArm(sm)
		sm.PreChecked = true
	}
	l.walk(reflect.ValueOf(&sm.Matched))
	for i := range sm.Arms {
		a := &sm.Arms[i]
		l.walk(reflect.ValueOf(&a.Condition))
		for j := range a.MultiValuePatterns {
			l.walk(reflect.ValueOf(&a.MultiValuePatterns[j]))
		}
		if a.Body != nil {
			l.walk(reflect.ValueOf(a.Body))
		}
	}

	if sm.Matched == nil {
		// Sync curFuncName to parser for function-scoped VarType lookups.
		savedFuncName := l.p.curFuncName
		l.p.curFuncName = l.curFuncName
		var result Expression
		if plan := l.p.resolveBareMatchPlan(sm.Token, sm.Arms); plan != nil {
			result = l.p.emitMatchIfPlain(sm.Token, plan)
		}
		l.p.curFuncName = savedFuncName
		if ifExpr, ok := result.(*IfExpression); ok && ifExpr != nil {
			l.p.fmtTrivia.SetOpeningBraceComment(ifExpr, sm.OpeningBraceComment)
		}
		return result
	}
	// Sync curFuncName to parser for function-scoped VarType lookups.
	savedFuncName := l.p.curFuncName
	l.p.curFuncName = l.curFuncName
	// 類型解構 match 偵測：被匹配值靜態型別是 union（如 num）時，按型別臂靜態
	// 單態化派發，完全繞開 match 的 `matched == X` 運行期條件生成。
	//
	// 臂形態是第二條（S1 翻轉後必需的）判據：union 單態化複本的主體已是具體成員
	// 型別、且語義表沒有以複本名為鍵的條目，單靠「主體是 union」永遠判不出來
	// ——見 armsCarryTypePatterns 的註解（tests/type-match.no 迴歸案）。
	if ident, ok := sm.Matched.(*Identifier); ok {
		// 臂形前置守衛：含 option 臂（ok/nil/err）的 match 絕不可能是靜態型別
		// 派發 match，即使 subject 型別被（跨模組污染的）全域回退解析成 union。
		t := l.p.matchSubjectUnionType(l.curFuncName, ident.Value)
		if !hasOptionMatchArm(sm.Arms) &&
			(l.p.isUnionType(t) || l.p.armsCarryTypePatterns(sm.Arms)) {
			result := l.p.buildTypeMatchDesugar(sm, t)
			l.p.curFuncName = savedFuncName
			return result
		}
	}
	var result Expression
	// P7 (design doc §5): the SINGLE desugar path is the IR-agnostic resolve layer
	// + the field-less plain emitters; the legacy buildMatchDesugar / emitSubjectMatchAST
	// route has been deleted, and js/wasm already went through this path via
	// DesugarSurfaceMatchesPlain (plainMatch=true).
	if prep := l.p.resolveSubjectMatch(sm); l.p.subjectMatchDirectHIR(prep) {
		result = l.p.emitSubjectMatchPlain(prep)
	}
	l.p.curFuncName = savedFuncName
	return result
}

// armPreChecks 跑展開 match 前的兩道預檢：先登記析構綁定型別（供嵌套 match 解析
// 自身主體），再檢查 catch-all 臂裡的 `it` 用法。兩者本來都是 *lowerer 方法，
// 但都只讀 sm 與函式作用域符號表、只寫診斷與作用域內的綁定型別表 —— 不碰 AST，
// 所以可以掛在一隻暫存 lowerer 上給非變更的 desugarSurfaceMatch 用。
func (p *Parser) armPreChecks(sm *SurfaceMatch) {
	l := &lowerer{
		p:              p,
		curFuncName:    p.curFuncName,
		visited:        map[uintptr]bool{},
		declaredLocals: map[string]bool{},
	}
	if !sm.PreChecked {
		l.preRegisterEnumArmBindings(sm)
		l.rejectItInNonOkArm(sm)
		sm.PreChecked = true
	}
}

// findFuncDef returns the top-level FunctionDefinition named name in prog, or nil.
func findFuncDef(prog *Program, name string) *FunctionDefinition {
	if prog == nil || name == "" {
		return nil
	}
	for _, st := range prog.Statements {
		if fd, ok := st.(*FunctionDefinition); ok && fd != nil && fd.Name == name {
			return fd
		}
	}
	return nil
}

// astLocalVarType derives the static type of a function-local variable directly
// from the source AST, used as the S1-flip fallback when
// sem.FuncVarType(curFunc, subject) misses.
//
// Why this is needed: after the flip, std modules arrive from the baked blob in
// SURFACE form and are desugared at H0 (AST→HIR). Their local-let types were
// never collected into FuncVarTypes during baking (the match desugar that would
// register them was deferred past the bake), so the H0 dispatch lookup misses
// and would otherwise fall back to the GLOBAL, unscoped VarTypes — which can pick
// up a SAME-NAMED variable from a DIFFERENT module and emit wrong codegen.
// Deriving the type from the source declaration is sound and module-scoped.
//
// Resolution order mirrors how the variable is declared:
//  1. a function parameter with an explicit type,
//  2. a `let x : T = …` with an explicit annotation (typeString),
//  3. a `let x = call(…)` whose return type is known (returnTypeFromCallExpr),
//  4. a `let x = other` chain that resolves to one of the above.
//
// The parser must carry the Program (Parser.prog, set on the H0 scratch parser);
// if it is nil we return "" and the caller keeps its existing (weaker) fallback.
func (p *Parser) astLocalVarType(funcName, varName string) string {
	if p == nil || p.prog == nil || varName == "" || funcName == "" {
		return ""
	}
	// 在途守衛：本函式為「RHS 是呼叫」的 let 會問 returnTypeFromCallExpr，
	// 而它解析接收者型別時又會回到這裡（`x = f(x)`、`a = b` / `b = a`）。
	// 環上再問一次只會同義反覆，直接回空讓呼叫端用它的弱回退。
	if p.astVarTypeBusy == nil {
		p.astVarTypeBusy = make(map[string]bool)
	}
	busyKey := p.astVarTypeContextKey(funcName, varName)
	if p.astVarTypeBusy[busyKey] {
		return ""
	}
	// 結果快取：本函式每次都要 gatherLetsInFuncScope 走完整個函式體，而 H0
	// 降糖期 resolveReceiverType 會對同一個 (函式, 變數) 反覆發問（每個臂、每個
	// 巢狀 match 各一次）。沒有快取時 genstdsig 直接跑不完（O(N·M)，被 OOM/超時
	// 砍掉）。H0 期 AST 已凍結，快取安全；快取掛在 *Parser 上，不同 Program
	// 用不同 parser，不會互相污染。receiver-scoped field lookup 還依賴
	// methodStructStack，故 key 必須包含當前接收者；否則無 stack 時記下的負
	// 快取會讓隨後 value-match dependency 的 scoped lookup 永遠 miss。
	if v, ok := p.astVarTypeCache[busyKey]; ok {
		return v
	}
	p.astVarTypeBusy[busyKey] = true
	defer delete(p.astVarTypeBusy, busyKey)
	t := p.computeAstLocalVarType(funcName, varName)
	if p.astVarTypeCache == nil {
		p.astVarTypeCache = make(map[string]string)
	}
	p.astVarTypeCache[busyKey] = t
	return t
}

// astVarTypeContextKey scopes AST-replay results by the active method receiver.
// Only the top receiver participates in self/field resolution, but including it
// keeps both positive and negative cache entries valid across scoped pushes.
func (p *Parser) astVarTypeContextKey(funcName, varName string) string {
	key := funcName + "\x00" + varName
	if p != nil && len(p.methodStructStack) > 0 {
		key += "\x00receiver=" + p.methodStructStack[len(p.methodStructStack)-1]
	}
	return key
}

// selectLoopVarType recovers the channel type of a select loop variable
// (`i <- c1 | c2: { ... }`) from the source AST. The semantic side table entry
// for the loop variable is restored when the lowering walk leaves the loop, so
// H0 match desugaring (which runs later) needs this fallback to infer
// `i.try-recv()` -> ?T and bind `it` / `i` in the ok arm.
func (p *Parser) selectLoopVarType(funcName, varName string) string {
	if p == nil || p.prog == nil || funcName == "" || varName == "" || p.sem == nil {
		return ""
	}
	fd := findFuncDef(p.prog, funcName)
	if fd == nil || fd.Body == nil {
		return ""
	}
	sub := &Program{Statements: []Statement{fd}}
	result := ""
	WalkProgramNodes(sub, func(n Node) {
		if result != "" {
			return
		}
		fs, ok := n.(*ForStatement)
		if !ok || fs.IterRange == nil || !fs.IterRange.IsSelect ||
			fs.IterRange.Variable != varName || len(fs.IterRange.ChanSources) == 0 {
			return
		}
		src, ok := fs.IterRange.ChanSources[0].(*Identifier)
		if !ok {
			return
		}
		t := ""
		if ft, ok := p.funcVarType(funcName, src.Value); ok {
			t = ft
		}
		if t == "" {
			t = p.sem.VarTypeRaw(src.Value)
		}
		if t == "" {
			t = p.astLocalVarType(funcName, src.Value)
		}
		if chanElemTypeString(t) != "" {
			result = t
		}
	})
	return result
}

// selectChanType 回報多通道 select 迴圈變數的通道型別（`chan[T]`）。iterVarType
// 對 select 取第一條通道來源的型別，但需要一份型別表，這裡從語義副表組出來；
// 有了它，通道臂第二層的合成 `<i>.try-recv()` 才能推出 `?T` 並綁定 `it`。
func (l *lowerer) selectChanType(ie *IterationExpr) string {
	if ie == nil || !ie.IsSelect || len(ie.ChanSources) == 0 {
		return ""
	}
	types := map[string]string{}
	if l.p.sem != nil {
		if m, ok := l.p.sem.FuncVarTypes[l.curFuncName]; ok {
			for k, t := range m {
				if t != nil {
					types[k] = t.Raw()
				}
			}
		}
		for k, t := range l.p.sem.VarTypes {
			if t != nil {
				types[k] = t.Raw()
			}
		}
	}
	return iterVarType(ie, types)
}

// iterVarType 推導 range-for 迭代變數的靜態型別。口徑與 checker.iterElemType
// 一致（見 checker/checker.go）：純區間 `[a..b]` 的迭代變數是 i64；字串來源
// （RangeStr / 字串字面量 / 已知為 str 的識別符）是 char；`[]T` 來源是 T。
// 其餘（hashmap、未知型別）一律回空——寧可讓呼叫端維持舊的弱回退，也不猜。
func iterVarType(ie *IterationExpr, types map[string]string) string {
	if ie == nil || ie.Variable == "" {
		return ""
	}
	if ie.RangeStr != "" {
		return "char"
	}
	if ie.Range != nil {
		return "i64"
	}
	// 通道接收迴圈：每輪綁定三態 ?T（ok=有值 / nil=已關閉 / err=打開但空）。
	// ChanValue 形態（body 不對迴圈變數 match）只要元素本身，nil/err 直接結束。
	if ie.IsChan {
		src := ie.RangeExpr
		if ie.IsSelect && len(ie.ChanSources) > 0 {
			src = ie.ChanSources[0]
		}
		id, ok := src.(*Identifier)
		if !ok {
			return ""
		}
		if st := types[id.Value]; st != "" {
			if ie.IsSelect {
				if strings.HasPrefix(st, "chan[") && strings.HasSuffix(st, "]") {
					return st
				}
				return ""
			}
			if elem := chanElemTypeString(st); elem != "" {
				if ie.ChanValue {
					return elem
				}
				return "?" + elem
			}
		}
		return ""
	}
	src := ie.RangeExpr
	if src == nil {
		return ""
	}
	if _, ok := src.(*StringLiteral); ok {
		return "char"
	}
	id, ok := src.(*Identifier)
	if !ok {
		return ""
	}
	st := types[id.Value]
	switch {
	case st == "":
		return ""
	case st == "str", st == "txt":
		return "char"
	}
	// 切片 `[]T` 與定長陣列 `[N]T`（及 `vec[T]`）的元素型別。
	// 缺定長陣列這格時 `v <- a`（a [256]byte）的 v 無型別 ⇒ `s + v ?? s`
	// 推不出 ?i64 ⇒ 合成 `__co_N` 未登記型別，下游當裸 i64 發碼 ⇒ `??`
	// 恆走兜底（test-std/src/tls-server-keys.no 的 sum-of 指紋）。
	return containerElemType(st)
}

// astFieldAccessType 解析 `x.field` 的宣告型別（供 AST 回放式推斷）。
//
// 這是「`y = d.year` 之後 y 才有型別」的那一環：date-to-unix 的
// `y = d.year` / `m = d.month` / `d.day` / `d.hour` 全是欄位讀取，缺這一步
// 時 y、m2 無型別 ⇒ `y-opt = y - 1`、`m2-opt = m2 - 3` 推不出 ?i64 ⇒
// ok 臂不賦值 ⇒ 1970-01-01 的年沒減成 1969、月份沒對齊到「3 月為年初」，
// 換算出的 Unix 秒全錯（test-std/src/time.no 的 date-to-unix/parse-date 五條）。
//
// 欄位表一律走 structFieldsOf（parse 期由 decl.go 登記、blob 載入後由
// mergeLocalStructFields 補回）。**不要**改用「在 p.prog 裡按名字找
// StructDefinition」：`p.prog` 在多檔編譯下可能同時看到多個模組的同名結構體，
// 按名字取會撞錯（實測 test-std/src/ 目錄模式下 dom.no 的實體解碼因此回歸）。
// structFieldsOf 是模組感知的，同名跨模組時直接拒答。
//
// 只認「接收者是識別符或另一層欄位」的形態；其餘（指標成員、泛型實例、
// 介面、未知型別）一律回空，讓呼叫端維持舊的弱回退。
func (p *Parser) astFieldAccessType(funcName string, e *DotExpression) string {
	if p == nil || e == nil || e.Property == "" {
		return ""
	}
	recvType := ""
	switch r := unwrapLowerExpr(e.Receiver).(type) {
	case *Identifier:
		name := r.Value
		if name == "self" || name == "." {
			// Receiver recovery is deliberately scoped. The post-parse walker has
			// no method stack except while inferValueMatchResult resolves a match
			// subject and its dependencies (and computeAstLocalVarType pushes the
			// function's own receiver for its replay scope); recovering from
			// p.prog here would give every unrelated self-field expression an
			// inferred option type.
			if len(p.methodStructStack) > 0 {
				recvType = p.methodStructStack[len(p.methodStructStack)-1]
			}
		} else {
			if p.sem != nil {
				if t, ok := p.sem.FuncVarType(funcName, name); ok {
					recvType = t
				}
			}
			if recvType == "" {
				recvType = p.astLocalVarType(funcName, name)
			}
		}
	case *DotExpression:
		recvType = p.astFieldAccessType(funcName, r)
	case *IndexExpression:
		// `frames[count].length`（archive/quic parse-frames）：索引讀取的結果
		// 型別是容器的元素型別（`[32]frame` → frame）。缺這支時
		// `r-pos + frames[count].length ?? 0` 的右運算元無型別，coalesce 推不出
		// `?i64`，`__co_N` 不登記型別 ⇒ 下游當裸 i64 發碼 ⇒ `??` 恆走兜底 0。
		baseType := ""
		switch b := unwrapLowerExpr(r.Left).(type) {
		case *Identifier:
			if p.sem != nil {
				if t, ok := p.sem.FuncVarType(funcName, b.Value); ok {
					baseType = t
				}
			}
			if baseType == "" {
				baseType = p.astLocalVarType(funcName, b.Value)
			}
		case *DotExpression:
			baseType = p.astFieldAccessType(funcName, b)
		}
		if baseType != "" {
			recvType = containerElemType(ty.StripOptionRaw(baseType))
		}
	}
	recvType = strings.TrimSpace(recvType)
	if recvType == "" {
		return ""
	}
	recvType = ty.StripOptionRaw(ty.StripPtrAllRaw(recvType))
	if i := strings.LastIndex(recvType, "."); i >= 0 {
		recvType = recvType[i+1:]
	}
	fields, ok := p.structFieldsOf(recvType)
	if !ok {
		return ""
	}
	return fields[e.Property]
}

// enumConstructorType returns the tagged-enum type produced by an
// unqualified variant constructor. As in MIR, an ambiguous variant name is not
// guessed: the call is only usable when exactly one enum declares that variant.
func (p *Parser) enumConstructorType(call *CallExpression) string {
	if call == nil || p.sem == nil {
		return ""
	}
	ident, ok := call.Function.(*Identifier)
	if !ok || ident.Value == "" {
		return ""
	}
	match := ""
	for enumName, variants := range p.sem.EnumVariants {
		found := false
		for _, variant := range variants {
			if variant == ident.Value {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		if match != "" {
			return ""
		}
		match = enumName
	}
	return match
}

// computeAstLocalVarType is the uncached body of astLocalVarType.
// simpleExprTypeOf 推導「字面量 + 一元前綴 + 括號」靜態型別（供 astLocalVarType
// 第一趟登記 `x = -1` / `x = (-1)` 這類無註解綁定的型別）。
func simpleExprTypeOf(e Expression, types map[string]string) string {
	switch v := e.(type) {
	case *IntegerLiteral:
		return "i64"
	case *FloatLiteral:
		return "f64"
	case *BooleanLiteral:
		return "bool"
	case *StringLiteral:
		return "str"
	case *CharLiteral:
		return "char"
	case *PrefixExpression:
		switch v.Operator {
		case "!":
			return "bool"
		case "-", "+":
			inner := simpleExprTypeOf(v.Right, types)
			if inner == "" {
				if id, ok := v.Right.(*Identifier); ok {
					inner = types[id.Value]
				}
			}
			if lname, ok := lowerSignedIntName(ty.StripOptionRaw(inner)); ok {
				return lname
			}
		}
	case *GroupedExpression:
		return simpleExprTypeOf(v.Expression, types)
	case *Identifier:
		return types[v.Value]
	}
	return ""
}

func (p *Parser) computeAstLocalVarType(funcName, varName string) string {
	fd := findFuncDef(p.prog, funcName)
	if fd == nil {
		// Monomorphized / suffixed copies keep the original declaration under a
		// base name; strip a trailing "@…" suffix and retry.
		if idx := strings.IndexByte(funcName, '@'); idx > 0 {
			fd = findFuncDef(p.prog, funcName[:idx])
		}
	}
	if fd == nil || fd.Body == nil {
		return ""
	}
	// 單態化方法（`hashmap-str-i64.rehash`）在 H0/AST 回放期已無 parse 期的方法
	// 堆疊，但回放該函式自身時 `.field` / `self.field` 必須解出接收者欄位；
	// 只在這一次回放的範圍內補推接收者，維持 astFieldAccessType 的「預設不
	// 跨函式回收接收者」邊界（見 option_arith_chain_infer_test 的作用域測試）。
	savedStackDepth := len(p.methodStructStack)
	if st := functionSelfType(fd); st != "" {
		p.methodStructStack = append(p.methodStructStack, st)
		defer func() { p.methodStructStack = p.methodStructStack[:savedStackDepth] }()
	}
	savedCurFunc := p.curFuncName
	p.curFuncName = funcName
	defer func() { p.curFuncName = savedCurFunc }()
	types := map[string]string{}
	for _, prm := range fd.Parameters {
		if prm != nil && prm.Name != "" && prm.Type != nil {
			if t := typeString(prm.Type); t != "" {
				types[prm.Name] = t
			}
		}
	}
	// 方法接收者型別：`n = .` / `n = self` 的 RHS 是識別符 `.`／`self`，識別符
	// 鏈第二遍查不到它（`.` 不是變數名）。缺這一步，`i64.sqrt` 的 `n = .` 無型別
	// ⇒ `hi = n / 2` 不發 ?i64 ⇒ `mid = (lo + hi) / 2`、`lo-opt`／`hi-opt` 全無
	// 型別 ⇒ 二分迴圈的 ok 臂不執行 ⇒ sqrt 掛死。取法與 lowerer.lowerSelfType 同源。
	selfType := ""
	if fd.IsMethodDef && len(fd.Results) > 0 {
		if r := fd.Results[0]; r != nil && r.Name == "self" && r.Type != nil {
			selfType = typeString(r.Type)
		}
	}
	scope := p.scopeNodesOf(fd)
	// First pass: explicit annotations + call-RHS return types.
	for _, ls := range scope.lets {
		if ls == nil || ls.Name == nil || ls.Name.Value == "" {
			continue
		}
		name := ls.Name.Value
		// 合成语句通常不参与 AST 回放，但 coalesce 展开产生的 `__co_N = <left>`
		// 没有显式型别：模板方法单态化后（hashmap-str-i64.rehash 等）其
		// FuncVarTypes 条目只登记在模板名下，H0 只能靠 AST 回放推导，跳过会让
		// `??` 主语的 ?T 丢失而恒走兜底。
		if ls.IsSynthetic && !strings.HasPrefix(name, "__co_") {
			continue
		}
		// coalesce 的合成输出 `__co_out_N`：`??` 的值位 match（Value 是 SurfaceMatch）
		// 产出裸 T；`?`（Value 是 `__co_N` 标识符）保留 ?T。都需要从主语类型派生，
		// 否则下游 `k = <interval> ??` 的 k 也链条断裂。
		if strings.HasPrefix(name, "__co_out_") {
			subj := "__co_" + strings.TrimPrefix(name, "__co_out_")
			if st, ok := types[subj]; ok && ty.IsOptionRaw(st) {
				if _, isMatch := ls.Value.(*SurfaceMatch); isMatch {
					types[name] = ty.StripOptionRaw(st)
				} else {
					types[name] = st
				}
			}
			if _, ok := types[name]; ok {
				continue
			}
		}
		if _, exists := types[name]; exists {
			continue
		}
		if ls.Type != nil {
			if t := typeString(ls.Type); t != "" {
				types[name] = t
				continue
			}
		}
		// 純量字面量：無標註的 `i = 0` / `scale = 1.5`。整數字面量在 checker 的
		// 口徑是 i64（`x = 1; y i64 = x` 通過、`y str = x` 報 5jsd564o），浮點是
		// f64。少了這支，`str-to-f64` 的 `i = 0` 無型別 ⇒ `i-opt = i + 1` 不發
		// ?i64 ⇒ `ok -> i = it` 從不執行 ⇒ 掃描位標記不前進，解析結果是垃圾。
		// match 臂內的 `x = it`：it 的綁定是降糖後才合成的（AST 上沒有 `it`
		// 宣告），型別取自該臂主語的 option 載荷（如 `v ?i64` 的 ok 臂 → i64）。
		// 少了這支，無標註別名 `i = it` 無型別 ⇒ 後續 `s + i` 推不出 ?i64 ⇒
		// `??` 合成鏈退化成素值匹配，ok 臂永不命中（chan-features bounded
		// 通道 sum 由 15 變 0；no fmt 移除冗餘標註後即觸發）。
		if id, ok := unwrapLowerExpr(ls.Value).(*Identifier); ok && id.Value == "it" {
			if t := p.astArmItType(funcName, scope, ls, types); t != "" {
				types[name] = t
				continue
			}
		}
		switch v := ls.Value.(type) {
		case *IntegerLiteral:
			types[name] = "i64"
			continue
		case *FloatLiteral:
			types[name] = "f64"
			continue
		case *PrefixExpression:
			// 字面量取負/取反（`cl = -1`）與加括號字面量也必須登記型別：
			// 少了這支，`cl + body-start ?? 0` 的 `cl` 無型別 ⇒ 合成 `__co_N`
			// 不登記 `?i64` ⇒ 執行期恒走兜底（http 回應 Content-Length 路徑
			// `need = cl + body-start ?? 0` 得 0，body 變空）。
			if t := simpleExprTypeOf(v, types); t != "" {
				types[name] = t
				continue
			}
		case *GroupedExpression:
			if t := simpleExprTypeOf(v, types); t != "" {
				types[name] = t
				continue
			}
		case *Identifier:
			// ⚠️ union 別名（`int.int` 這種泛型模板的接收者）與泛型模板本體不可套用：
			// `int.int` 的末段 `int` 會被 lowerSignedIntName 當成有號整數，於是在模板
			// 體裡 `x = n / 10` 被發成 `?int`（走整數除法 + 除零守衛），單態化到
			// `bigint.bigint` 後就變成 `icmp eq %bigint_bigint …, 0`（number.no 實測
			// 編譯失敗）。模板體的型別應由單態化複本自己決定，此處一律不猜。
			if (v.Value == "." || v.Value == "self") && selfType != "" &&
				!p.isUnionType(selfType) && !strings.Contains(funcName, "_TEMPLATE") {
				types[name] = selfType
				continue
			}
		case *DotExpression:
			// 欄位讀取：`y = d.year`（time.date-to-unix 的整條換算鏈起點）。
			// 只有接收者型別可解析、且欄位在 prog 裡真的存在時才登記。
			if t := p.astFieldAccessType(funcName, v); t != "" {
				types[name] = t
				continue
			}
		case *InfixExpression:
			// 算術/位元綁定的型別：`base = .pos + offset`（`.field` 起頭的
			// 算術在方法體內）。少了這支，無標註的算術綁定在 H0 回放期無型別，
			// 後續 `base + i ?? 0` 的 coalesce 推不出 `?T`，合成 `__co_N` 沒
			// 登記型別 ⇒ 下游當裸 i64 發碼 ⇒ `??` 恆走兜底 0
			// （src/std/archive/tar.no base.write-octal 八進制編碼）。
			//
			// 運算元查詢用 coalesceSignedIntBaseLocal（只讀 local `types` 與
			// 語義副表，不回問 astLocalVarType）：computeAstLocalVarType 會為
			// 一個變數掃完整個作用域的 let，若 Infix 分支遞迴回問
			// astLocalVarType，`digits`→`target`→`dlen`→`digits.len-bytes()`
			// 這類跨 let 鏈會成環，被在途守衛截斷成「查無」後又被結果快取
			// 永久記住（std/fmt.no 的 dlen / target 如此丟型，連帶
			// `body-len = dlen + prefix-len` 的 ?i64 在 fresh 路徑消失，與
			// blob 重建分叉）。
			if t, ok := p.coalesceSignedIntBaseLocal(funcName, v, types); ok {
				if isOptionArithOperator(v.Operator) {
					types[name] = "?" + t
				} else {
					types[name] = t
				}
				continue
			}
		case *IndexExpression:
			// 安全索引讀取：`x = arr[i]` / `x = .limbs[i]` 推斷為 `?elem`。
			// 單態化副本缺失 FuncVarTypes，基底為同作用域局部時優先取本趟
			// 已推出的型別（old-keys = .keys 等鏈式別名）。
			elem := ""
			if id, ok := unwrapLowerExpr(v.Left).(*Identifier); ok {
				if bt := types[id.Value]; bt != "" {
					elem = containerElemType(ty.StripOptionRaw(bt))
				}
			}
			if elem == "" {
				elem = p.inferIndexElemType(v)
			}
			if elem != "" {
				types[name] = matchSubjectTypeRaw(elem)
				continue
			}
		}
		if call, ok := ls.Value.(*CallExpression); ok {
			if rt := p.returnTypeFromCallExpr(call); rt != "" {
				types[name] = rt
			} else if rt := builtinFreeCallType(call); rt != "" {
				// 自由呼叫的內建（`len(x)` / `cap(x)`）不在簽名表裡，但回傳
				// 型別靜態確定為 i64；缺這支時 `sz = len(content)` 無型別，
				// 依賴它的算術鏈（`rem = sz % TAR-BLOCK`、`pad = TAR-BLOCK - rem`、
				// `.pos + pad ?? 0`）全部推不出 `?i64`（archive/tar add-file）。
				types[name] = rt
			} else if rt := p.enumConstructorType(call); rt != "" {
				types[name] = rt
			}
		}
	}
	// Iteration-variable pass: `i <- [a..b]` / `ch <- s` 的變數沒有 LetStatement，
	// 它是 IterRange.Variable 上的裸名字。口徑對齊 checker 的 iterElemType（區間
	// 迭代 → i64、字串來源 → char、`[]T` 來源 → T）。缺這遍時迴圈體內的 `i` 無型別。
	for _, fs := range scope.fors {
		if fs == nil || fs.IterRange == nil {
			continue
		}
		name := fs.IterRange.Variable
		if name == "" || name == "_" {
			continue
		}
		if _, exists := types[name]; exists {
			continue
		}
		if t := iterVarType(fs.IterRange, types); t != "" {
			types[name] = t
		}
	}
	// Second pass: follow identifier RHS chains (`x = otherVar`).
	for _, ls := range scope.lets {
		if ls == nil || ls.Name == nil || ls.Name.Value == "" {
			continue
		}
		name := ls.Name.Value
		if ls.IsSynthetic && !strings.HasPrefix(name, "__co_") {
			continue
		}
		if _, ok := types[name]; ok {
			continue
		}
		if id, ok := ls.Value.(*Identifier); ok {
			if t, ok := types[id.Value]; ok {
				types[name] = t
			}
		}
		if pe, ok := ls.Value.(*PrefixExpression); ok {
			if pe.Operator == "!" {
				types[name] = "bool"
			} else if pe.Operator == "-" || pe.Operator == "+" {
				if id, ok := pe.Right.(*Identifier); ok {
					if t, ok := types[id.Value]; ok {
						if lname, ok := lowerSignedIntName(ty.StripOptionRaw(t)); ok {
							types[name] = lname
						}
					}
				}
			}
		}
		if gr, ok := ls.Value.(*GroupedExpression); ok {
			if id, ok := gr.Expression.(*Identifier); ok {
				if t, ok := types[id.Value]; ok {
					types[name] = t
				}
			}
		}
	}
	// Third pass: 多重賦值 `_, mb = f(...)` —— 目標型別按位置取 RHS 呼叫的多值
	// 返回值簽名。缺這遍時 `mb`（src/std/str.no 的 str-to-f64：
	// `_, mb = mw.div-mod(two52)`）兩邊都查不到——不在參數、不是 let（多目標
	// 賦值是 MultiAssignStatement），於是 `mb.to-i64()` 的接收者型別為空、回傳
	// 型別推不出、值位 match 主語不歸一化、臂內 `it` 沒有綁定，最後在 codegen
	// 炸成 `unknown callee byte.to-f64`。
	for _, ma := range scope.multiAssigns {
		if ma == nil || len(ma.Targets) == 0 {
			continue
		}
		call, ok := ma.Value.(*CallExpression)
		if !ok {
			continue
		}
		rets := p.multiReturnTypesFromCallExpr(call)
		if len(rets) == 0 {
			continue
		}
		for i, tgt := range ma.Targets {
			if i >= len(rets) {
				break
			}
			id, ok := tgt.(*Identifier)
			if !ok || id.Value == "" || id.Value == "_" {
				continue
			}
			if _, exists := types[id.Value]; exists {
				continue
			}
			if rets[i] != "" {
				types[id.Value] = rets[i]
			}
		}
	}
	return types[varName]
}

// prepareSurfaceMatch clones the match, carries annotations onto the clone,
// and runs the arm pre-checks. Every step here has side effects that later
// lowering depends on:
//
//   - the clone is what the emitters mutate (arm bodies get the narrowing let
//     prepended), so the caller's SurfaceMatch stays untouched — required, since
//     the same tree is walked more than once (checker, sugar diagnostics);
//   - annotations are keyed by node pointer, so a bare clone loses them and
//     the arm-body rewrites (rewriteItPlaceWrites) silently stop seeing them;
//   - armPreChecks registers destructuring bindings so an INNER match can
//     resolve its own subject type, and validates `it` usage while that is
//     still unambiguous (before any synthetic `let it` exists).
//
// Both the AST chain and the streaming HIR emitter call it (S-a).
func (p *Parser) prepareSurfaceMatch(sm *SurfaceMatch) *SurfaceMatch {
	arms := make([]MatchArm, len(sm.Arms))
	copy(arms, sm.Arms)
	clone := *sm
	clone.Arms = arms
	if anns := p.sem.RawAnnotationsOf(sm); len(anns) > 0 {
		p.sem.SetRawAnnotations(&clone, anns)
	}
	p.armPreChecks(&clone)
	return &clone
}

// matchSubjectUnionType 解析「類型解構 match 主體」的靜態型別，且刻意繞開
// SemanticContext.FuncVarType 對全域 VarTypes 的回退。單態化複本／模板（名字含
// "__"）在語義表裡沒有以自己函數名為鍵的條目，若回退到全域 VarTypes，主體參數名
// 可能被 OTHER 模組的同名全域變數污染（例：bigint._add 的運算元 `b` 抓到
// tests/type-match.no 模組級 `b: num`），把臂拿去對錯誤 union 校驗而誤報
// "arm pattern X is not a member of union num"（lowering.go 頂部已記錄此類跨模組
// 污染案）。複本的正解是 matchedVarType==""（跳過成員集校驗，改由臂形態 + MIR 具體
// 型別靜態選臂），故對 "__" 函數名不回退全域；原始函數仍走 per-func→全域→AST-local。
func (p *Parser) matchSubjectUnionType(funcName, varName string) string {
	if p.sem != nil && p.sem.FuncVarTypes != nil {
		if vars, ok := p.sem.FuncVarTypes[funcName]; ok {
			if t, ok := vars[varName]; ok && t.Raw() != "" {
				return t.Raw()
			}
		}
	}
	if strings.Contains(funcName, "__") {
		// 單態化複本／模板：不回退全域，交由臂形態判據 + 具體型別選臂。
		return ""
	}
	if t, ok := p.sem.VarTypes[varName]; ok && t.Raw() != "" {
		return t.Raw()
	}
	if at := p.astLocalVarType(funcName, varName); at != "" {
		return at
	}
	return ""
}

// typeDestructuringSubjectType reports whether sm is a type-destructuring match
// and returns the subject type to dispatch on, with the union alias recovered
// for union-monomorphized clones (see recoverUnionFromMember).
//
// A union-monomorphized clone carries a CONCRETE member type (e.g. i32) as its
// subject instead of the union (num), so agreeing on "is this a type match" is
// not enough — the recovered type has to agree too, or the two emitters would
// validate different member sets.
func (p *Parser) typeDestructuringSubjectType(sm *SurfaceMatch) (string, bool) {
	if sm == nil || sm.Matched == nil || len(sm.Arms) == 0 {
		return "", false
	}
	ident, ok := sm.Matched.(*Identifier)
	if !ok {
		return "", false
	}
	t := p.matchSubjectUnionType(p.curFuncName, ident.Value)
	var armPatterns []string
	for i := range sm.Arms {
		a := &sm.Arms[i]
		if a.IsTypeArm {
			armPatterns = append(armPatterns, a.TypePattern)
		} else if id, ok := a.Condition.(*Identifier); ok && p.isUnionMemberName(id.Value) {
			armPatterns = append(armPatterns, id.Value)
		}
	}
	if !hasOptionMatchArm(sm.Arms) && p.armsCarryTypePatterns(sm.Arms) {
		return p.recoverUnionFromMember(t, armPatterns), true
	}
	return "", false
}

// isOptionMatchArm reports whether a match arm is an option arm (ok/nil/err)
// rather than a type-pattern arm. hasOptionMatchArm is the slice-level form.
//
// Why this exists (measured, not assumed): SemanticContext.FuncVarType falls back
// to a GLOBAL VarTypes table that has NO file/module scoping
// (parser/resolver.go:617-628). After the S1 flip, std modules arrive from the
// baked blob in SURFACE form and are desugared at H0, where their per-function
// type table was never collected. A match on a LOCAL therefore resolves through
// the global fallback and can pick up a SAME-NAMED GLOBAL from a different
// module. Measured failure: building tests/type-match.no desugared fs.no's
// `fs.file.read-str` match on local `b` as a *type* match, because VarTypes["b"]
// held type-match.no's module-level `b` (type `num`, a union) — producing
// `type match arm pattern "err" is not a member of union "num"` against arms that
// are actually ok/nil/default.
//
// Arm shape is the sound discriminator: option arms and type-pattern arms are
// mutually exclusive by construction, so a match carrying any option arm is never
// a static type-dispatch match — whatever the subject's (possibly mis-resolved)
// type says. Guarding on this avoids having to make VarTypes module-scoped.
func isOptionMatchArm(a *MatchArm) bool {
	if a == nil {
		return false
	}
	switch c := a.Condition.(type) {
	case *NilLiteral:
		return true
	case *CallExpression:
		if id, ok := c.Function.(*Identifier); ok {
			switch id.Value {
			case "ok", "err":
				return true
			}
		}
	case *Identifier:
		switch c.Value {
		case "ok", "nil", "err":
			return true
		}
	}
	return a.IsDotVal
}

func hasOptionMatchArm(arms []MatchArm) bool {
	for i := range arms {
		if isOptionMatchArm(&arms[i]) {
			return true
		}
	}
	return false
}

// isUnionMemberName reports whether name is a member of ANY known union alias
// (e.g. i64 is a member of `num = i32 | i64 | f64`). Only DIRECT members are
// recorded (parser/type.go:728-741), so a member reached through a nested
// alias (`mixed = num | str` ⇒ i64) is found because i64 is ALSO a direct
// member of num.
func (p *Parser) isUnionMemberName(name string) bool {
	tbl := p.unionTable()
	if name == "" || tbl == nil {
		return false
	}
	// 前綴化具體型別（`bigint.bigint`）與裸名成員（`bigint`）末段一致即同一型別；
	// 內建純量末段==原名，比對退化为精確匹配，无行为变化。
	nameTail := matchTypeTail(name)
	for _, members := range tbl {
		for _, m := range members {
			if m == name || matchTypeTail(m) == nameTail {
				return true
			}
		}
	}
	return false
}

// armsCarryTypePatterns reports whether any arm is a type-destructuring
// pattern: the explicit `v T ->` form (parser sets IsTypeArm,
// parser/expr.go:1152-1158) or a BARE `T ->` arm whose condition names a
// union member type.
//
// Why the arm shape must be able to drive the dispatch on its own: both
// dispatch sites (lowerSurfaceMatch / desugarSurfaceMatch) keyed on the
// SUBJECT's static type being a union. After union monomorphization
// (build/transpiler_monomorph.go cloneUnionVariant) the subject is the
// CONCRETE member (i64) and the clone carries no
// SemanticContext.FuncVarTypes entry under its own name, so the union test
// can never fire for a clone. Measured regressions from the S1 flip (which
// moved desugaring to H0, i.e. AFTER monomorphization):
//
//	tests/type-match.no — `v i64 -> v.to-str()` desugared as the runtime
//	  value comparison `x == i64` against an undefined identifier ⇒
//	  "unknown callee v.to-str in func classify__i64" (compile error).
//	a bare-arm program (`r = x: { i32 -> lo, i64 -> hi, -> x }`) — same
//	  mis-desugar, but it compiles and TRAPS at runtime (SIGTRAP, exit 133).
//
// Before the flip this could not happen: the parser desugared the match
// BEFORE monomorphization cloned the function, so the clone carried an
// already-desugared if-chain. The arm shape is the only signal that survives
// cloning, and it is sound: option arms are excluded by hasOptionMatchArm,
// and a value match never names a union member as its pattern.
func (p *Parser) armsCarryTypePatterns(arms []MatchArm) bool {
	for i := range arms {
		a := &arms[i]
		if a.IsTypeArm {
			return true
		}
		if id, ok := a.Condition.(*Identifier); ok && p.isUnionMemberName(id.Value) {
			return true
		}
	}
	return false
}

// buildTypeMatchDesugar 建立「類型解構 match」的核心 AST（union / type-set
// 靜態單態化派發）。
//
// 被匹配值靜態型別是 union（如 num = i32 | i64 | f64）；arm 模式為型別名
// （i32 ->）、帶綁定（v i32 ->）或預設臂（->）。不產生 `matched == X` 運行期
// 條件：選臂在 MIR 階段按單態化後的具體型別完成（靜態派發，零執行期開銷、
// 零 type tag）。每個型別臂內注入 `it = matched`（或 `v = matched`）並收窄為
// 該成員型別，供 checker 型別推斷與臂內操作使用。
func (p *Parser) buildTypeMatchDesugar(sm *SurfaceMatch, matchedVarType string) Expression {
	tok, arms := sm.Token, sm.Arms
	if len(arms) == 0 {
		return nil
	}
	resolved := p.resolveTypeMatchArms(sm, matchedVarType)
	if len(resolved) == 0 {
		return nil
	}
	// 由內而外建 if/elif/else 鏈；MIR 按單態化後的具體型別選臂（不依賴此鏈結構）。
	var ifExpr *IfExpression
	for i := len(resolved) - 1; i >= 0; i-- {
		ra := resolved[i]
		node := &IfExpression{
			Token:       tok,
			Condition:   nil,
			Consequence: ra.body,
		}
		if ifExpr != nil {
			node.Alternative = &BlockStatement{
				Token:      tok,
				Statements: []Statement{&ExpressionStatement{Token: tok, Expression: ifExpr}},
			}
		}
		ifExpr = node
	}
	return ifExpr
}

// typeMatchArm is the IR-agnostic result of resolving one arm of a
// type-destructuring match: the member type it selects, the optional binding
// name, whether it is the default arm, and its body with the narrowing let
// (`it = matched` / `v = matched`) already prepended.
//
// S-a (design doc §5.2): this is what keeps the two emitters from drifting.
// buildTypeMatchDesugar turns it into the legacy IfExpression chain, while
// lowerTypeMatchToHIR streams KTypeArm nodes straight out of it. Both run the
// SAME per-arm decisions and side effects because both call
// resolveTypeMatchArms.
type typeMatchArm struct {
	typePattern string
	bindingName string
	isDefault   bool
	body        *BlockStatement
}

// resolveTypeMatchArms validates every arm against the union's member set and
// injects the narrowing binding. It is deliberately IR-agnostic: it returns
// resolved arms rather than AST nodes.
func (p *Parser) resolveTypeMatchArms(sm *SurfaceMatch, matchedVarType string) []typeMatchArm {
	tok, matched, arms := sm.Token, sm.Matched, sm.Arms
	if len(arms) == 0 {
		return nil
	}
	// 成員表用於「臂模式是否屬於該 union」的靜態校驗。主體型別未知時
	// （matchedVarType == ""，例如 union 單態化複本：cloneUnionVariant 只改
	// 函數簽名，語義表沒有以複本名為鍵的條目）跳過校驗——flattenUnion 對
	// 未知型別會回傳 [""] 這個葉子佔位，若拿它當成員集，每個型別臂都會被
	// 誤判成 "not a member of union \"\""（S1 翻轉後單態化複本在 H0 降糖的
	// 必經之路，見 armsCarryTypePatterns 註釋）。
	members := p.flattenUnion(matchedVarType, nil)
	if matchedVarType == "" {
		members = nil
	}
	memberSet := make(map[string]bool, len(members))
	for _, m := range members {
		memberSet[m] = true
	}

	resolved := make([]typeMatchArm, len(arms))
	for i := range arms {
		a := &arms[i]
		var ra typeMatchArm
		ra.body = a.Body
		if a.IsTypeArm {
			ra.typePattern = a.TypePattern
			ra.bindingName = a.TypeBindingName
			if len(members) > 0 && !memberSet[a.TypePattern] {
				p.saveErrorf("qkce8wnr", "line %d, column %d: type match arm pattern %q is not a member of union %q",
					a.Pos.Line, a.Pos.Column, a.TypePattern, matchedVarType)
			}
		} else if a.IsWildcard {
			ra.isDefault = true
		} else if ident, ok := a.Condition.(*Identifier); ok {
			ra.typePattern = ident.Value
			if len(members) > 0 && !memberSet[ident.Value] {
				p.saveErrorf("plsdygti", "line %d, column %d: type match arm pattern %q is not a member of union %q",
					a.Pos.Line, a.Pos.Column, ident.Value, matchedVarType)
			}
		} else {
			p.saveErrorf("75yiyise", "line %d, column %d: type match on union %q requires type patterns (e.g. %q ->) or a default arm (->)",
				a.Pos.Line, a.Pos.Column, matchedVarType, firstMember(members))
			ra.isDefault = true
		}
		// 注入收窄綁定：型別臂內 `it`（或 v）按成員型別可見。
		if !ra.isDefault && ra.typePattern != "" {
			bindName := ra.bindingName
			if bindName == "" {
				bindName = "it"
			}
			if bindName != "it" {
				if p.sem.DeclaredVars == nil {
					p.sem.DeclaredVars = make(map[string]bool)
				}
				p.sem.DeclaredVars[bindName] = true
				p.sem.SetFuncVarType(p.curFuncName, bindName, ra.typePattern)
				p.setVarType(bindName, ra.typePattern)
			}
			bind := &LetStatement{
				Token:        tok,
				Name:         &Identifier{Token: tok, Value: bindName},
				Value:        matched,
				Type:         &NamedType{Value: ra.typePattern},
				IsSynthetic:  true,
				IsArmBinding: true,
			}
			ra.body = p.prependStmt(ra.body, bind)
		}
		resolved[i] = ra
	}
	return resolved
}

// firstMember 回傳 union 成員清單的第一個（用於錯誤訊息示例），空則回傳 "i32"。
func firstMember(members []string) string {
	if len(members) > 0 {
		return members[0]
	}
	return "i32"
}

// ---- desugar 構建器（原 desugar.go，現屬 lowering 層） ----

// buildBareMatchDesugar 建立 if/elif/else 鏈（無 matched expression，條件直接使用）
//
// 當所有 arm 都是非 wildcard 且數量大於 1 時，使用 independent-guard 語義：
// 每個條件獨立判定，所有命中的 arm 都會執行（而非 elif 只走第一個 true 臂）。
// 這對應 uuid.no 之类的 guard 模式：
//
//	{ i+1 < 16 -> { ... }  i+2 < 16 -> { ... }  i+3 < 16 -> { ... } }
//
// 三個條件可同時成立，elif 會丟棄第 2/3 個字節寫入。
// 結構化為 `if(1){ if(c1){B1}; if(c2){B2}; ... }`，hir2mir lowerBlock
// 逐條 lowerStmt 使每個 KIf 獨立求值。
//
// 含有 wildcard 臂（→ default）或僅一個臂時沿用既有 elif 鏈語義。
// matchIfPlan is the IR-agnostic shape of an if/elif/else chain lowered from a
// match — bare (no subject) and subject matches alike. One decision function per
// match kind fills the plan, and both emitters consume it, so they cannot drift:
//
//   - resolveBareMatchPlan      -> buildBareMatchDesugar -> emitMatchIfAST;
//   - resolveSubjectMatchPlan   -> emitSubjectMatchAST / emitSubjectMatchHIR (S-c1).
//
// alt vs altBody matters for byte-identical HIR: an else branch that is a nested
// guard is wrapped in BlockStatement{ExpressionStatement{...}} (which lowers to
// KBlock -> KExprStmt -> KIf), while a default arm's body is Alternative
// directly (which lowers to that body's own KBlock).
//
// The subject-only fields (matched / optionPatterns / valuePatterns / rawCond)
// are nil for a bare match, so the bare emitter ignores them; they exist because
// a subject match's KIf carries nine slots, not six (see emitMatchIfHIR).
type matchIfPlan struct {
	// isWrapper marks the `if(1){ ... }` form used by the bare-match
	// independent-guard pattern and, later, by the subject-match tail wrappers.
	isWrapper      bool
	cond           Expression
	eqPattern      Expression
	rangePattern   *RangeExpression
	dotValBody     *BlockStatement
	body           *BlockStatement
	alt            *matchIfPlan
	altBody        *BlockStatement
	stmts          []*matchIfPlan
	rtFlags        RTFlag
	matched        Expression
	optionPatterns []string
	valuePatterns  []Expression
	rawCond        Expression
}

// resolveBareMatchPlan builds the bare-match plan. Faithful port of the original
// in-buildBareMatchDesugar logic: same fast path condition, same dotVal /
// wildcard / defaultBody rules, same arm order.
func (p *Parser) resolveBareMatchPlan(tok lexer.Token, arms []MatchArm) *matchIfPlan {
	if len(arms) == 0 {
		return nil
	}

	// ---- independent-guard fast path ----
	allNonWildcard := true
	for _, arm := range arms {
		if arm.IsWildcard {
			allNonWildcard = false
			break
		}
	}
	if allNonWildcard && len(arms) > 1 {
		w := &matchIfPlan{
			isWrapper: true,
			cond:      &IntegerLiteral{Token: tok, Value: 1},
		}
		for i := range arms {
			sub := &matchIfPlan{
				cond:    arms[i].Condition,
				body:    arms[i].Body,
				rtFlags: RTBareMatch,
			}
			if rng, isRange := arms[i].Condition.(*RangeExpression); isRange {
				sub.rangePattern = rng
			} else {
				sub.eqPattern = arms[i].Condition
			}
			w.stmts = append(w.stmts, sub)
		}
		return w
	}

	// ---- elif chain (original logic) ----
	var cur *matchIfPlan
	var defaultBody *BlockStatement
	for i := len(arms) - 1; i >= 0; i-- {
		arm := arms[i]
		if arm.IsWildcard {
			if cur == nil {
				switch {
				case defaultBody != nil && arm.IsDotVal:
					// dotVal arm (ok->) after a regular -> wildcard (else):
					// treat as conditional arm: if ok { body } else { defaultBody }
					cur = &matchIfPlan{
						cond:       &Identifier{Token: tok, Value: "ok"},
						body:       arm.Body,
						altBody:    defaultBody,
						eqPattern:  &Identifier{Token: tok, Value: "ok"},
						dotValBody: arm.Body,
						rtFlags:    RTBareMatch | RTMatchWildcard,
					}
				case arm.IsDotVal:
					// dotVal arm without prior default — standalone ok condition
					cur = &matchIfPlan{
						cond:       &Identifier{Token: tok, Value: "ok"},
						body:       arm.Body,
						eqPattern:  &Identifier{Token: tok, Value: "ok"},
						dotValBody: arm.Body,
						rtFlags:    RTBareMatch | RTMatchWildcard,
					}
				default:
					// Regular wildcard (->): store as defaultBody for next arm's else
					cur = &matchIfPlan{
						cond:    &IntegerLiteral{Token: tok, Value: 1},
						body:    arm.Body,
						rtFlags: RTBareMatch | RTMatchWildcard,
					}
				}
			} else {
				if arm.IsDotVal {
					// dotVal arm (ok->) when other arms already processed: wrap as outer condition
					cur = &matchIfPlan{
						cond:       &Identifier{Token: tok, Value: "ok"},
						body:       arm.Body,
						alt:        cur,
						eqPattern:  &Identifier{Token: tok, Value: "ok"},
						dotValBody: arm.Body,
						rtFlags:    RTBareMatch | RTMatchWildcard,
					}
				} else {
					if cur.alt == nil && cur.altBody == nil {
						cur.altBody = arm.Body
					}
				}
			}
			if !arm.IsDotVal && defaultBody == nil {
				defaultBody = arm.Body
			}
		} else {
			sub := &matchIfPlan{
				cond:    arm.Condition,
				body:    arm.Body,
				rtFlags: RTBareMatch,
			}
			if rng, isRange := arm.Condition.(*RangeExpression); isRange {
				sub.rangePattern = rng
			} else {
				sub.eqPattern = arm.Condition
			}
			if cur != nil {
				sub.alt = cur
			}
			cur = sub
		}
	}
	return cur
}

// emitMatchIfPlain is the js/wasm re-home counterpart of emitMatchIfAST (design
// doc §5 P7). It builds the SAME if/elif/else chain structure — identical
// Condition / Consequence / Alternative nesting — but writes NONE of the
// match-specific IfExpression fields (EqualityPattern / RangePattern / DotValBody)
// and no RTFlag. The js/wasm backends consume only the if-chain shape (they never
// read those fields), so the emitted JS/WASM is byte-identical to the legacy
// route while keeping js/wasm off buildMatchDesugar's dependency chain.
func (p *Parser) emitMatchIfPlain(tok lexer.Token, plan *matchIfPlan) Expression {
	if plan.isWrapper {
		stmts := make([]Statement, 0, len(plan.stmts))
		for _, s := range plan.stmts {
			stmts = append(stmts, &ExpressionStatement{
				Token:      tok,
				Expression: p.emitMatchIfPlain(tok, s),
			})
		}
		return &IfExpression{
			Token:     tok,
			Condition: plan.cond,
			Consequence: &BlockStatement{
				Token:      tok,
				Statements: stmts,
			},
		}
	}
	node := &IfExpression{
		Token:       tok,
		Condition:   plan.cond,
		Consequence: plan.body,
	}
	if plan.alt != nil {
		node.Alternative = &BlockStatement{
			Token:      tok,
			Statements: []Statement{&ExpressionStatement{Token: tok, Expression: p.emitMatchIfPlain(tok, plan.alt)}},
		}
	} else if plan.altBody != nil {
		node.Alternative = plan.altBody
	}
	return node
}

// subjectMatchPrep is the IR-agnostic state buildMatchDesugar computes BEFORE
// it starts emitting arms (design doc §5.2.9, segments A+B+C). Everything here is
// either a decision (which subject variable to match on, what `it` type each arm
// binds, which variant a wildcard else arm stands for) or a side effect already
// applied to the tree (arm bodies rewritten for the zero-default / place-write /
// destructuring-binding cases).
//
// The split exists so the S-c HIR emitter can share the preparation exactly the
// way S-a/S-b do: resolveSubjectMatch runs the side effects once, then
// emitSubjectMatchAST and (S-c1) emitSubjectMatchHIR consume the same prep. Two
// emitters over one prep is what keeps the AST and HIR routes from drifting.
//
// ⚠️ placeWriteUsed is MUTATED by the emitter (rewriteItPlaceWrites reports back
// through it) and then READ by the tail wrappers, so it lives on the prep rather
// than being a local of either phase.
type subjectMatchPrep struct {
	tok         lexer.Token
	matched     Expression
	arms        []MatchArm
	origMatched Expression
	subjName    string
	subjElem    string
	origIdxExpr Expression
	idxTempName string
	// idxOptElem 非空時，下標運算元是「可溢出的有號整數算術」，需先提升成
	// option 綁定 `__idx_L_C ?idxOptElem = <arith>`，讀取／寫回都改走該暫存。
	// 這個 option 與索引本身的 `?elem` 是**疊加**的：任何一步非 ok 都會短路，
	// 由同一個 match 的失敗臂消費（見 resolveSubjectMatch 的提升判定）。
	idxOptElem string
	// baseLeft 是寫回的容器基底**表達式**（不是名字）：`a[i]` 的 `a`、`.limit[i]`
	// 的 `.limit`、`a.b.f[i]` 的 `a.b.f`。早期只存 string 名字，欄位基底因此
	// 拿不到、place-write 靜默不寫回（lowering.go 舊 baseName == "" 早退）。
	baseLeft           Expression
	placeWriteUsed     bool
	anyArmValueCtx     bool
	matchedVarType     string
	isEnumType         bool
	enumVariants       []string
	elemType           string
	itStmt             *LetStatement
	hasRawCond         bool
	hasExplicitOk      bool
	hasExplicitErr     bool
	hasExplicitNil     bool
	enumListedVariants map[string]bool
	matchedIsEnum      bool
	// enumIndex marks a safe-index subject whose arms are tagged-enum patterns.
	// The option read is evaluated once, then the ok arm binds a plain enum to
	// `it` before running the ordinary enum match chain.
	enumIndex         bool
	enumIndexFallback *BlockStatement
	enumValueName     string
	enumValueStmt     *LetStatement
}

// matchSubjectTypeRaw is the declared type of a synthesised `__match_subj`
// binding, given the ELEMENT type of the indexed container.
//
// It is `?<element>` for an ordinary container, but a container OF OPTIONS
// (`[]?T`) has an element that is already `?T`, and the index read yields it
// directly — `??T` is not a type any read can produce. All three places that
// need this string (the semantic side table, emitSubjectMatchAST and
// emitSubjectMatchHIR) go through here so they cannot drift: when the AST/HIR
// node said `??str` while the side table said `?str`, the arm's `it`
// (correctly `str`) was read out of a doubly-wrapped slot and `it + '-'` fed a
// `%option` to @str_concat.
func matchSubjectTypeRaw(elem string) string {
	if ty.IsOptionRaw(elem) {
		return elem
	}
	return "?" + elem
}

// subjTypeRaw is the prep-level spelling of matchSubjectTypeRaw.
func (p *subjectMatchPrep) subjTypeRaw() string { return matchSubjectTypeRaw(p.subjElem) }

// idxTypeRaw 是 `__idx_L_C` 暫存的宣告型別（`?T`）。只在 idxOptElem 非空時使用：
// 那時暫存要承接下標算術的 option（溢位即 err），由外層 match 的失敗臂消費。
func (p *subjectMatchPrep) idxTypeRaw() string { return matchSubjectTypeRaw(p.idxOptElem) }

// inferOptionArithSubjectElem 回報 option 算術主語（`a % b`、`x + y * z` …）
// 的 payload 型別，供 resolveSubjectMatch 把它歸一化成
// `__match_subj_L_C ?elem`。規則與 lowerer.inferOptionArith / D6 一致：
// 只認 `+ - * / %`，結果型別取兩側較寬的有號整數；比較／邏輯運算子
// 的結果是 plain bool，不在 option 範圍內。
//
// 推斷不出時回傳空字串，呼叫端保守跳過歸一化（維持既有行為，不猜型別）。
// 這裡刻意做成 *Parser 方法而非 lowerer 方法：resolveSubjectMatch 是 H0
// 直出與 AST 降糖共用的準備層，手上只有 *Parser 的語義副表；型別查找因此
// 同時走 FuncVarType（正式註冊路徑）與 astLocalVarType（H0 scratch parser
// 的 AST 回放路徑），與 resolveReceiverType 的雙來源同口徑。
//
// 2026-11-09：新增「單側已知」回退。std 模組烘焙成 AST blob 後，函式內以
// 欄位讀取／索引讀取／呼叫回傳建立的局部變數（如 bzip2 的 `zn = .min-len`）
// 常沒有語義副表條目，AST 回放也只認顯式標註與呼叫簽名 ⇒ 兩側同時要求
// 「查得到」會讓 `zn + 1: { ok -> it  -> }` 整段放棄歸一化，ok 臂的 it 沒有
// 綁定、值語境空臂又因 elemType 未知而報 hcdpwnpp。語言層面 `x + 1` 的 `1`
// 已經是有號整數字面量，另一側只要不是**明確的非整數**（str/u8/f64/…），
// 該運算就仍是整數算術，結果仍是 `?T`。故取已知側當 payload，詳見
// operandAllowsIntFallback 的守衛。
func (p *Parser) inferOptionArithSubjectElem(e Expression) string {
	if elem := optionArithElem(e, p.arithTypeLookup()); elem != "" {
		return elem
	}
	return p.inferCallArithSubjectElem(e)
}

// inferCallArithSubjectElem 補上 optionArithElem 刻意不認的那一類運算元：**呼叫**。
//
// operandAllowsIntFallback 把「呼叫、索引、欄位讀取」一律視為不可證明（避免把
// `str-fn() + 1` 誤判成整數算術），但呼叫的回傳型別本來就是靜態可查的
// —— returnTypeFromCallExpr 同時涵蓋簽名表、模組限定名與 `.len()` / `.cap()`
// 這類內建容器方法。對「這段算術是不是有號整數」而言，這份證據與識別字的宣告
// 型別同級，所以這裡按同一口徑補一條：只有「回傳型別可查且（去 option 後）
// 是有號整數」的呼叫才放行；查不到型別、回傳 str / 容器的，一律維持原本的
// 保守跳過。
//
// 少了這一支，`n = data.len() - 1: { ok -> it  -> 0 }` 的主體不會歸一化成
// `__match_subj ?i64`，ok 臂因此沒有 `let it`，觀測值恆為 fallback 臂的 0。
// 識別字形態（`len - 1`）早已被 optionArithOperandInt 覆蓋，只有呼叫形態漏掉。
func (p *Parser) inferCallArithSubjectElem(e Expression) string {
	inf, ok := unwrapLowerExpr(e).(*InfixExpression)
	if !ok || !isOptionArithOperator(inf.Operator) {
		return ""
	}
	lt, okL := p.callArithOperandInt(inf.Left)
	rt, okR := p.callArithOperandInt(inf.Right)
	if !okL || !okR {
		return ""
	}
	if len(rt) > len(lt) {
		return rt
	}
	return lt
}

// callArithOperandInt 是 optionArithOperandInt 再加上「呼叫運算元」的版本。
// 先問原本那套（字面量／識別字／巢狀中綴），落空後才看呼叫與其巢狀：這樣既有
// 判定與回退順序完全不動，新增的只有原本一律回 false 的那一格。
func (p *Parser) callArithOperandInt(e Expression) (string, bool) {
	if name, ok := optionArithOperandInt(e, p.arithTypeLookup()); ok {
		return name, true
	}
	switch x := unwrapLowerExpr(e).(type) {
	case *CallExpression:
		raw := p.returnTypeFromCallExpr(x)
		if raw == "" {
			return "", false
		}
		// 回傳 `?T` 的呼叫與 `?T` 區域變數同口徑：算術會把失敗標籤往外傳，
		// 主體因此是 `?T`，payload 就是 `T`。識別字那條路徑
		// （operandAllowsIntFallbackWith 先 StripOptionRaw 再判）早就這樣處理，
		// 這裡只是把呼叫補到同一口徑 —— 少了它，`maybe() - 1: { ok -> it }`
		// 一樣靜默落兜底臂（實測 `pick(ok(5))` 得 0，應為 4）。
		return lowerSignedIntName(ty.StripOptionRaw(raw))
	case *InfixExpression:
		if !isOptionArithOperator(x.Operator) {
			return "", false
		}
		lt, okL := p.callArithOperandInt(x.Left)
		rt, okR := p.callArithOperandInt(x.Right)
		if !okL || !okR {
			return "", false
		}
		if len(rt) > len(lt) {
			return rt, true
		}
		return lt, true
	case *PrefixExpression:
		if x.Operator != "-" && x.Operator != "+" {
			return "", false
		}
		return p.callArithOperandInt(x.Right)
	}
	return "", false
}

// arithTypeLookup 回報 name 在兩個型別來源裡的宣告型別：語義副表（semType）與
// AST 回放（astType）。兩者語意不同 —— 副表可能撿到別處同名的殘值，AST 回放
// 只認宣告式與呼叫簽名 —— 故下游一律按「先副表、再回放」的順序消費這一對，
// 不合成單一字串。
//
// 抽成回調是為了讓 checker 能複用**完全相同**的判定（見 IndexOperandArithElem）：
// 「這個下標算術會不會被 lowering 提升成 option」必須是同一段程式碼，否則
// HINT 的抑制條件與實際提升條件遲早漂移。
type arithTypeLookup func(name string) (semType, astType string)

// arithTypeLookup 綁定 *Parser 的兩個型別來源。
func (p *Parser) arithTypeLookup() arithTypeLookup {
	return func(name string) (string, string) {
		semType := ""
		if p.sem != nil {
			if t, has := p.sem.FuncVarType(p.curFuncName, name); has {
				semType = t
			}
		}
		return semType, p.astLocalVarType(p.curFuncName, name)
	}
}

// unsignedNarrowIntOperandWith 回報運算元是否為無符號窄整數（byte / u8 / u16 /
// u32）的局部變數；與 lowerer.unsignedNarrowIntOperand 同口徑，供 inferOptionArith
// 之外的值位 match 主語推斷（optionArithElem / optionArithOperandInt）使用。
//
// 語言約定（見 unsignedNarrowIntType）：無符號窄整數單獨參與算術時回繞、不產生
// option；與有號整數混合時提升到有號側型別，結果是 option（溢位仍回 err）。
// 少了這條，`sv-end = sv-pos + sv-list-len: { ok -> it -> 0 }`（sv-pos i64、
// sv-list-len byte）推不出主語 ?i64，ok 臂被降成常數 false、恆走兜底 0。
func unsignedNarrowIntOperandWith(e Expression, lookup arithTypeLookup) bool {
	id, ok := unwrapLowerExpr(e).(*Identifier)
	if !ok {
		return false
	}
	name := id.Value
	if name == "self" || name == "." || name == "it" || name == "_" {
		return false
	}
	semType, astType := lookup(name)
	typ := semType
	if typ == "" {
		typ = astType
	}
	return unsignedNarrowIntType(typ)
}

// optionArithElem 是 inferOptionArithSubjectElem 的型別來源參數化版本。
func optionArithElem(e Expression, lookup arithTypeLookup) string {
	inf, ok := unwrapLowerExpr(e).(*InfixExpression)
	if !ok || !isOptionArithOperator(inf.Operator) {
		return ""
	}
	lt, okL := optionArithOperandInt(inf.Left, lookup)
	rt, okR := optionArithOperandInt(inf.Right, lookup)
	// 與 inferOptionArith 同口徑的混合型別提升：有號整數 + 無符號窄整數 → 有號側。
	if okL && !okR && unsignedNarrowIntOperandWith(inf.Right, lookup) {
		rt, okR = lt, true
	} else if okR && !okL && unsignedNarrowIntOperandWith(inf.Left, lookup) {
		lt, okL = rt, true
	}
	if okL && okR {
		if len(rt) > len(lt) {
			return rt
		}
		return lt
	}
	if okL && !okR && operandAllowsIntFallbackWith(inf.Right, lookup) {
		return lt
	}
	if okR && !okL && operandAllowsIntFallbackWith(inf.Left, lookup) {
		return rt
	}
	// 兩側都查不到（std blob 載入後副表缺條目的典型形狀，如
	// `start - i`、`days * 86400 + d.hour * 3600`）：整棵樹只要沒有明確的
	// 非整數葉子，就按語言預設整數 i64 處理，讓使用者不必補 `?i64` 標註。
	return partialArithElemWith(inf, lookup)
}

// IndexOperandArithElem 回報「這個索引運算元會被自動提升成 option 綁定」時
// 該 option 的 payload 型別（`i64` …），不會被提升時回 ""。
//
// 提升發生在 resolveSubjectMatch：option match 的主體是安全索引
// （`seed[8 + i]: { ok -> … -> _ }`）時，下標算術先綁成 `__idx_L_C ?T`，再由
// 同一個 match 的失敗臂一次消費兩步 —— 下標的 err 會在越界檢查之前短路。
// 因此該站點的溢出**是有人管的**，checker 的 ovf-int-default HINT 必須閉嘴；
// 判定就靠本函式，與 lowering 共用同一段型別推斷。
func IndexOperandArithElem(idx *IndexExpression, lookup arithTypeLookup) string {
	if idx == nil {
		return ""
	}
	return optionArithElem(idx.Index, lookup)
}

// partialArithElem 從整棵 option 算術樹收集整數證據：每個葉子要嘛能判定為
// 有號整數，要嘛只是「查不到型別」（副表缺條目），明確的非整數葉子一律否決。
// 回傳其中最寬的有號整數型別；查不到型別者記為語言預設 i64。
func (p *Parser) partialArithElem(e Expression) string {
	return partialArithElemWith(e, p.arithTypeLookup())
}

// partialArithElemWith 是 partialArithElem 的型別來源參數化版本。
func partialArithElemWith(e Expression, lookup arithTypeLookup) string {
	switch x := unwrapLowerExpr(e).(type) {
	case *InfixExpression:
		if !isOptionArithOperator(x.Operator) {
			return ""
		}
		l, r := partialArithElemWith(x.Left, lookup), partialArithElemWith(x.Right, lookup)
		if l == "" || r == "" {
			return ""
		}
		if len(r) > len(l) {
			return r
		}
		return l
	case *PrefixExpression:
		// 一元負號／正號不改變運算元的整數型別：`(-idx) % .cap` 的證據
		// 由 `-idx` 的運算元提供。少了這支，deque 的
		// `.cap - ((-idx) % .cap): { ok -> it  -> }` 整棵樹回 ""，值語境
		// 空臂推不出型別而報 s8gh6opt。`!` 等布林前綴一律否決。
		if x.Operator != "-" && x.Operator != "+" {
			return ""
		}
		return partialArithElemWith(x.Right, lookup)
	default:
		if t, ok := optionArithOperandInt(e, lookup); ok {
			return t
		}
		if operandAllowsIntFallbackWith(e, lookup) {
			return "i64"
		}
		return ""
	}
}

// operandAllowsIntFallback 判斷「推不出有號整數型別」的運算元是否只是語義
// 副表缺資料（blob-loaded std 的局部變數），而不是明確的非整數。明確的非整數
// 必須維持原本的保守跳過：`s str = …; s + 1` 不是 option 算術，`u8 + 1` 也不
// 產生 option，硬猜 i64 會合成錯誤型別的 `__match_subj ?i64`。
//
// 只認三種形狀：整數字面量、識別字、同類運算子的巢狀中綴式。其餘（呼叫、
// 索引、欄位讀取）一律不放行，避免把 `str-fn() + 1` 誤當整數算術。
func (p *Parser) operandAllowsIntFallback(e Expression) bool {
	return operandAllowsIntFallbackWith(e, p.arithTypeLookup())
}

// operandAllowsIntFallbackWith 是 operandAllowsIntFallback 的型別來源參數化版本。
func operandAllowsIntFallbackWith(e Expression, lookup arithTypeLookup) bool {
	switch x := unwrapLowerExpr(e).(type) {
	case *IntegerLiteral:
		return true
	case *Identifier:
		if x.Value == "self" || x.Value == "." {
			return false
		}
		semType, astType := lookup(x.Value)
		typ := semType
		if typ == "" {
			typ = astType
		}
		if typ == "" {
			// 副表與 AST 回放都沒有條目：無法證明它不是整數，放行回退。
			return true
		}
		if ty.IsOptionRaw(typ) {
			typ = ty.StripOptionRaw(typ)
		}
		_, ok := lowerSignedIntName(typ)
		return ok
	case *InfixExpression:
		if !isOptionArithOperator(x.Operator) {
			return false
		}
		return operandAllowsIntFallbackWith(x.Left, lookup) && operandAllowsIntFallbackWith(x.Right, lookup)
	case *DotExpression:
		// 欄位讀取（`d.hour`）在 AST 回放／語義副表裡通常沒有條目，但欄位
		// 參與整數算術時就是有號整數；視為「未知」而非「明確非整數」。
		// 明確宣告成 str 的運算元仍會在上面 *Identifier 分支被否決。
		return true
	case *PrefixExpression:
		// 一元 `-` / `+` 只看運算元：`(-idx)` 仍是有號整數。`!` 是布林，
		// 參與 option 整數算術時不能放行。
		if x.Operator != "-" && x.Operator != "+" {
			return false
		}
		return operandAllowsIntFallbackWith(x.Right, lookup)
	default:
		return false
	}
}

// optionArithSubjectOperandInt 回報運算元的有號整數型別名；字面量→i64、
// 識別字→語義表／AST 回放、巢狀 option 算術→遞迴取較寬者。與
// lowerer.signedIntOperandType 的差別只在型別表的取得方式（*Parser 版本），
// 判定本身複用同一個 lowerSignedIntName。
func (p *Parser) optionArithSubjectOperandInt(e Expression) (string, bool) {
	return optionArithOperandInt(e, p.arithTypeLookup())
}

// optionArithOperandInt 是 optionArithSubjectOperandInt 的型別來源參數化版本。
func optionArithOperandInt(e Expression, lookup arithTypeLookup) (string, bool) {
	switch x := unwrapLowerExpr(e).(type) {
	case *IntegerLiteral:
		return "i64", true
	case *Identifier:
		if x.Value == "self" || x.Value == "." {
			return "", false
		}
		semType, astType := lookup(x.Value)
		if name, ok := lowerSignedIntName(semType); ok {
			return name, true
		}
		// 語義副表的精確鍵落空時會退回全域 VarTypes，可能撿到別處同名變數的
		// `?T`；變數本身也可能因 option 捕捉而被升級成 `?T`。兩者都不是「這個
		// 運算元的宣告型別」，`lowerSignedIntName` 必須拒絕，但拒絕之後不能就此
		// 放棄 —— 再走一次函式作用域的 AST 回放（來源是宣告式／呼叫簽名），
		// 它不受全域同名殘值影響。少了這一步，`close + 1` 這類主語就推不出
		// `?i64`，`ok -> it` 的 it 沒有綁定，觀測值恆為 0（markdown.inline
		// 的迴圈索引因此永不推進）。
		if name, ok := lowerSignedIntName(astType); ok {
			return name, true
		}
		return "", false
	case *InfixExpression:
		if !isOptionArithOperator(x.Operator) {
			return "", false
		}
		lt, okL := optionArithOperandInt(x.Left, lookup)
		rt, okR := optionArithOperandInt(x.Right, lookup)
		// 巢狀混合型別：有號整數 + 無符號窄整數 → 有號側（同 inferOptionArith）。
		if okL && !okR && unsignedNarrowIntOperandWith(x.Right, lookup) {
			rt, okR = lt, true
		} else if okR && !okL && unsignedNarrowIntOperandWith(x.Left, lookup) {
			lt, okL = rt, true
		}
		if !okL || !okR {
			return "", false
		}
		if len(rt) > len(lt) {
			return rt, true
		}
		return lt, true
	case *PrefixExpression:
		// 與 partialArithElem / operandAllowsIntFallback 同口徑：一元 `-` / `+`
		// 透傳運算元的有號整數型別，`(-idx) % .cap` 才能走精確推斷路徑。
		if x.Operator != "-" && x.Operator != "+" {
			return "", false
		}
		return optionArithOperandInt(x.Right, lookup)
	default:
		return "", false
	}
}

// resolveSubjectMatch runs every side effect buildMatchDesugar performs on the
// tree and on the parser side tables, and returns the resulting plan. It is
// deliberately free of any emission: no IfExpression is built here.
//
// The side effects, in order (§5.2.9 segments A-C):
//
//	A. subject normalisation — an index-expression subject of an option match is
//	   replaced by a synthesised `__match_subj_L_C ?elem` identifier (registered
//	   in FuncVarType/VarTypes), and the D9 place-write scratch names are chosen;
//	B. type inference + empty-arm defaults — matchedVarType / enumVariants /
//	   elemType come from the semantic side tables (with the astLocalVarType
//	   fallback), and value-context empty arms get their zero-value body;
//	C. `it` binding + enum destructuring — the shared binding is built, hasRawCond
//	   is probed, and `some(v) ->` payload-destructuring arms are normalised while
//	   the explicit-variant bookkeeping (hasExplicit*, enumListedVariants) is
//	   filled in.

// indexedEnumMatchElem recognises a safe-index subject whose arms name
// variants of the element's tagged enum. Scalar value matches deliberately do
// not qualify: `values[i]: { 5 -> ... }` keeps element-comparison semantics.
func (p *Parser) indexedEnumMatchElem(matched Expression, arms []MatchArm) string {
	idx, ok := unwrapLowerExpr(matched).(*IndexExpression)
	if !ok || !p.isSafeIndexBase(idx) {
		return ""
	}
	elem := p.inferIndexElemType(idx)
	variants, ok := p.enumVariantsOf(elem)
	if !ok {
		return ""
	}
	members := make(map[string]bool, len(variants))
	for _, variant := range variants {
		members[variant] = true
	}
	isVariant := func(cond Expression) bool {
		switch c := cond.(type) {
		case *Identifier:
			return members[c.Value]
		case *CallExpression:
			fn, ok := c.Function.(*Identifier)
			if !ok || !members[fn.Value] {
				return false
			}
			if len(c.Arguments) == 0 {
				return true
			}
			_, ok = enumPayloadVariantOf(p, elem, c)
			return ok
		default:
			return false
		}
	}
	for i := range arms {
		a := &arms[i]
		if a.BindingVariant != "" && members[a.BindingVariant] {
			return elem
		}
		if a.IsDotVal && members["ok"] {
			return elem
		}
		for _, pattern := range a.MultiOptionPatterns {
			if members[pattern] {
				return elem
			}
		}
		for _, pattern := range a.MultiValuePatterns {
			if isVariant(pattern) {
				return elem
			}
		}
		if isVariant(a.Condition) {
			return elem
		}
	}
	return ""
}

func (p *Parser) resolveSubjectMatch(sm *SurfaceMatch) *subjectMatchPrep {
	prep := &subjectMatchPrep{}
	tok, matched, arms := sm.Token, sm.Matched, sm.Arms
	// 括號是純語法、無語意（H0 對 GroupedExpression 一律透傳，見 tohir.go
	// 的 case *GroupedExpression）。主語正規化下方的三個分支直接對
	// *IndexExpression / *CallExpression / *InfixExpression 做型別斷言；若主語
	// 被 `(...)` 包住，三個分支全不命中 ⇒ 不合成 `__match_subj` ⇒ ok 臂沒有
	// `let it` ⇒ MIR 零填，觀測值恆為 fallback。此處先剝括號，讓
	// `(a + b): { … }` 與 `a + b: { … }` 逐字節同義（optionSubjectElemType
	// 與 checker 早已走 unwrapLowerExpr，兩側口徑一致）。
	if unwrapped := unwrapLowerExpr(matched); unwrapped != matched {
		matched = unwrapped
	}
	// NOTE: prep.matched is deliberately NOT captured here. When the subject is a
	// safe-index expression in an option match (e.g. `a[i]: { ok -> ... }`), the
	// block below normalises `matched` to a synthetic `__match_subj` option
	// identifier so the inner match reuses the identifier option-match path
	// (tag comparison + correct `it` binding). prep.matched must reflect that
	// *normalised* value, otherwise the chain conditions and `it` binding still
	// reference the raw `a[i]` index expression and degrade into a value
	// comparison (`a[i] == 0`) instead of a `__match_subj == ok` tag check.
	// prep.origMatched intentionally keeps the raw index for the wrapper that
	// builds `__match_subj ?elem = <origMatched>`.
	prep.tok, prep.arms, prep.origMatched = tok, arms, matched
	if len(arms) == 0 {
		return nil
	}

	// 索引表達式主體（如 `parts[i]`）的安全索引回傳 Option（?elem）。當 match
	// 是 option match（arm 含 ok/nil/err 或 `ok ->`）時，把主體歸一化為合成的
	// ?elem 區域變數，複用識別符 option-match desugar 路徑：
	//
	//   `parts[i]: { ok -> ... -> ... }`  →
	//   `if 1 { __match_subj_L_C ?elem = parts[i]; __match_subj_L_C: { ok -> ... -> ... } }`
	//
	// 這樣 `it` 正確綁定 payload、條件走 tag 比較，而非退化成
	// `streq(parts[i], '')` 字串比較（那會讓 `s = it` 變成 void，codegen 後
	// 報 "receiver has no slot"）。歸一化只在 option match 上觸發：值 match
	// （如 `arr[i]: { 0 -> }`）保持原本的裸元素比對，不受影響。
	origMatched := matched
	subjName := ""
	subjElem := ""
	// 「這是不是 option match」——臂裡出現 `ok ->`（IsDotVal）或 ok/nil/err 模式
	// 即成立。索引與呼叫兩種主語的歸一化共用此判定。安全索引上的標籤列舉
	// 變體臂也需要 option 讀取，但隨後必須剝成 plain enum 再跑變體鏈。
	indexedEnumElem := p.indexedEnumMatchElem(matched, arms)
	isOptMatch := indexedEnumElem != ""
	for _, a := range arms {
		if a.IsDotVal {
			isOptMatch = true
			break
		}
		if ident, ok := a.Condition.(*Identifier); ok {
			if ident.Value == "ok" || ident.Value == "nil" || ident.Value == "err" {
				isOptMatch = true
				break
			}
		} else if _, ok := a.Condition.(*NilLiteral); ok {
			isOptMatch = true
			break
		}
	}
	if isOptMatch {
		subjValueElem := ""
		if indexedEnumElem != "" {
			subjValueElem = indexedEnumElem
		} else if idx, ok := matched.(*IndexExpression); ok && p.isSafeIndexBase(idx) {
			subjValueElem = p.inferIndexElemType(idx)
		} else if call, ok := matched.(*CallExpression); ok {
			// 呼叫主語（`v = mb.to-i64(): { ok -> it.to-f64()  -> 0.0 }`）：回傳
			// `?T` 時同樣歸一化。不歸一化會同時壞兩件事——
			//   ① buildItBinding 只認 Identifier / IndexExpression，主語是呼叫時
			//      `it` 根本沒有綁定，臂內 `it.<method>()` 拿接收者殘型別猜
			//      （yaml 的 `unknown callee byte.to-f64`）；
			//   ② `it = <call>` 若真的生成，呼叫會在每個臂裡重求值一次，而條件鏈
			//      又求值一次 —— 有副作用的呼叫會多跑。
			// 歸一化走既有的 `if 1 { let __match_subj ?T = <orig>; <chain> }`
			// wrapper（下方 emitSubjectMatchPlain 4028 段），呼叫恰好求值一次。
			// 只認 option 回傳；union（`i64 | err`）主語維持原樣，不在本次擴張。
			if rt := p.returnTypeFromCallExpr(call); rt != "" && ty.IsOptionRaw(rt) {
				subjValueElem = ty.StripOptionRaw(rt)
			}
		} else if inf, ok := matched.(*InfixExpression); ok {
			// option 算術主語（`r = a % b: { ok -> it  -> 0 }`）：D6 統一規則下
			// `+ - * / %` 的結果是 `?T`，不是 plain。不歸一化時 buildItBinding
			// 認不出中綴主語 ⇒ ok 臂的 `it` 沒有綁定 ⇒ MIR 把 it 零填，
			// 觀測結果永遠是 0；而且 `<expr>` 會在條件鏈與每個臂裡重複求值。
			// 走同一個 `__match_subj_L_C ?T = <orig>` wrapper 後，tag 比較、
			// `it` 綁定、單次求值三者都與識別字／索引／呼叫主語同口徑。
			// 只認兩側型別都可靜態判定的有號整數算術；其餘（比較運算、
			// 字串拼接、型別未知）保守維持原樣，交由既有路徑處理。
			subjValueElem = p.inferOptionArithSubjectElem(inf)
		}
		if subjValueElem != "" {
			subjElem = subjValueElem
			subjName = fmt.Sprintf("__match_subj_%d_%d", tok.Line, tok.Column)
			subjType := matchSubjectTypeRaw(subjElem)
			p.sem.SetFuncVarType(p.curFuncName, subjName, subjType)
			p.setVarType(subjName, subjType)
			matched = &Identifier{Token: tok, Value: subjName}
		}
	}
	// Capture the (possibly normalised) subject now that the index→`__match_subj`
	// rewrite above has run. For an option match on a safe-index subject this is
	// the synthetic `__match_subj` identifier; for every other subject it is the
	// original expression. The chain conditions and `it` binding in both emitters
	// read prep.matched, so this single assignment is what makes the normalised
	// identifier path actually used.
	prep.matched = matched

	// D9 place-write 準備：statement 語境的安全索引 match（`a[i]: { ok -> it = v,
	// -> _ }`）的 ok 臂裡，`it` 指代**元素位置**而非載荷副本。為了讓「option 讀取」
	// 與「寫回 store」共用同一次下標求值（下標表達式可能有副作用，只能求值一次），
	// 把原下標表達式綁定到合成變數 __idx_L_C，讀取與寫回都透過它索引。只有臂裡
	// 真的出現 `it = v` 時才產生這個綁定（placeWriteUsed）——純讀取 match 零額外
	// 開銷。origIdxExpr 必須在任何改寫之前捕獲（寫回前讀取的 Index 會被替換成
	// 暫存識別符）。
	var origIdxExpr Expression
	idxTempName := ""
	var baseLeft Expression
	if subjName != "" {
		if idx, ok := origMatched.(*IndexExpression); ok {
			origIdxExpr = idx.Index
			idxTempName = fmt.Sprintf("__idx_%d_%d", tok.Line, tok.Column)
			// 基底可以是表達式：`a[i]` 的識別符、`.limit[i]`／`self.f[i]`／
			// `a.b.f[i]` 的 DotExpression（含元素作接收者的 `a[i].f[j]`）。
			// 深拷貝避免寫回節點與原下標共享同一棵子樹（同時被走訪兩次）。
			baseLeft = cloneIndexBase(idx.Left)
			// 下標運算元是可溢出的有號整數算術時，把它提升成 option 綁定
			// `__idx_L_C ?T = <arith>`，讀取改寫成 `arr[__idx_L_C]`。
			//
			// 為什麼要提升：原地 `arr[8 + i]` 的算術在 MIR 是**裸** add（無
			// `*.with.overflow`），溢位靜默回繞，既不報錯也不受 `#{overflow}`
			// 影響（實測 `arr[i * i]`，i = 2^32 ⇒ 回繞成 0 ⇒ 取到 `arr[0]`）。
			// 提升成 `?T` 綁定後，MIR 對該算術發 overflow 內建，而**下標本身
			// 是 option** 時索引讀取會傳播失敗 tag（短路在越界檢查之前），
			// 於是 `seed[8 + i]: { ok -> … -> _ }` 一個 match 就消費了
			// 「下標算術溢位」與「越界」兩步 —— 使用者不必再寫兩段。
			//
			// 判定與 checker 的 HINT 抑制共用 IndexOperandArithElem（同一段
			// 型別推斷），兩者不可能漂移。
			if elem := IndexOperandArithElem(idx, p.arithTypeLookup()); elem != "" {
				prep.idxOptElem = elem
				idxType := matchSubjectTypeRaw(elem)
				p.sem.SetFuncVarType(p.curFuncName, idxTempName, idxType)
				p.setVarType(idxTempName, idxType)
			}
		}
	}
	placeWriteUsed := false
	anyArmValueCtx := false
	for _, a := range arms {
		if a.ValueCtx {
			anyArmValueCtx = true
		}
	}

	// D11：`#{index-out=DEF}` 註解已徹底移除，不再有「越界取 DEF」的臂內 RHS
	// 降糖，故不再需要取出其預設值（原 idxOutDef 計算鏈已刪除）。

	// 類型推斷結果取自語義副表（Resolver pass 寫入 p.sem），不再依賴解析期快照。
	// Use function-scoped lookup (curFuncName) to avoid cross-function type
	// pollution when same-named locals exist in different functions.
	matchedVarType := ""
	isEnumType := false
	var enumVariants []string
	if ident, ok := matched.(*Identifier); ok {
		if t, ok := p.funcVarType(p.curFuncName, ident.Value); ok && t != "" {
			matchedVarType = t
			if vs, ok := p.enumVariantsOf(t); ok {
				isEnumType = true
				enumVariants = vs
			}
			if os.Getenv("NOLANG_DEBUG_IT") != "" {
				fmt.Fprintf(os.Stderr, "[debug-it] buildMatchDesugar: matched=%q matchedVarType=%q\n", ident.Value, matchedVarType)
			}
		} else {
			// S1 flip fallback: FuncVarType can miss for blob-loaded std
			// functions whose local-let types were never collected into the
			// side table (the match desugar that would register them was
			// deferred past the bake). Derive the subject type directly from the
			// source AST (let annotation / call return type / identifier chain)
			// instead of the unscoped global VarTypes fallback.
			if at := p.astLocalVarType(p.curFuncName, ident.Value); at != "" {
				matchedVarType = at
				if vs, ok := p.enumVariantsOf(at); ok {
					isEnumType = true
					enumVariants = vs
				}
			}
			if os.Getenv("NOLANG_DEBUG_IT") != "" {
				if matchedVarType != "" {
					fmt.Fprintf(os.Stderr, "[debug-it] buildMatchDesugar: matched=%q AST-derived matchedVarType=%q\n", ident.Value, matchedVarType)
				} else {
					fmt.Fprintf(os.Stderr, "[debug-it] buildMatchDesugar: matched=%q FuncVarType NOT FOUND curFunc=%q\n", ident.Value, p.curFuncName)
					// Dump FuncVarTypes for curFuncName to see what's registered
					if vars, ok := p.sem.FuncVarTypes[p.curFuncName]; ok {
						for k, v := range vars {
							fmt.Fprintf(os.Stderr, "[debug-it]   FuncVarTypes[%q][%q]=%q\n", p.curFuncName, k, v)
						}
					} else {
						fmt.Fprintf(os.Stderr, "[debug-it]   FuncVarTypes[%q] map not found\n", p.curFuncName)
					}
				}
			}
		}
	}

	// 模組合併期（build.prefixModuleStatements Phase 4）只改寫 AST 上的型別節點，
	// 解析期寫入語義副表的型別字串仍是模組內的裸名。多個 std 模組定義同名型別時
	// （net/server.no 與 net/tls.no 都有 server-conn），裸名在 HIR 解析不到帶前綴
	// 的方法（`unknown callee server-conn.handshake`）。AST 註解已帶模組限定，
	// 據此升級副表型別。
	if ident, ok := matched.(*Identifier); ok && bareModuleType(matchedVarType) {
		if at := p.astLocalVarType(p.curFuncName, ident.Value); typeQualifiedOver(at, matchedVarType) {
			matchedVarType = at
		}
	}

	// 主語是呼叫表達式時的型別推斷。option 回傳（`?T`）的情形已被上方的
	// `__match_subj` 歸一化接管——matched 那時已換成識別符，走第一條路徑。
	// 此處只剩**非 option** 回傳的兜底：union（`T | err`）主語不歸一化，
	// 但 elemType 仍要能算出來，否則值語境的空臂（`-> 0.0`）取不到零值。
	if matchedVarType == "" {
		if call, ok := matched.(*CallExpression); ok {
			matchedVarType = p.returnTypeFromCallExpr(call)
		}
	}
	if indexedEnumElem != "" {
		// The synthetic __match_subj is ?enum, but variant destructuring and
		// payload projection operate on a plain enum. The ok wrapper first peels
		// the option into `it`, then moves that independently-owned enum into a
		// named subject for the ordinary variant chain.
		matchedVarType = indexedEnumElem
		enumVariants, isEnumType = p.enumVariantsOf(indexedEnumElem)
		prep.enumValueName = fmt.Sprintf("__match_value_%d_%d", tok.Line, tok.Column)
		p.sem.SetFuncVarType(p.curFuncName, prep.enumValueName, indexedEnumElem)
		p.setVarType(prep.enumValueName, indexedEnumElem)
		matched = &Identifier{Token: tok, Value: prep.enumValueName}
		prep.matched = matched
	}

	// Determine element type from option type for per-arm `it` type inference.
	// For ?i64, elemType = "i64"; for result unions (i64 | err), extract the payload type.
	elemType := ""
	if matchedVarType != "" {
		if ty.IsOptionRaw(matchedVarType) {
			elemType = ty.StripOptionRaw(matchedVarType)
		} else if strings.Contains(matchedVarType, "|") {
			// 聯合型別（如 i64 | err）：提取 payload 型別（i64）
			elemType = unionElemType(matchedVarType)
		} else if isEnumType {
			// For enum match, set elemType to trigger per-arm it binding path
			elemType = matchedVarType
		}
	}
	if elemType == "" && subjElem != "" {
		// 索引主體歸一化（上方 subjName）已確定內部型別時，以其為準。
		elemType = subjElem
	}

	// D4：值-match 的空臂（`->` 後不寫任何東西）= 被匹配 option 內部型別的預設零值。
	// 僅對**值語境**的臂生效（MatchArm.valueCtx，由 validateMatchArmReturns 寫入）；
	// 陳述語境的空臂是 no-op（既有行為，如 `parsed: { ok -> {...}  nil ->  err -> }`）。
	// 值語境但型別推不出來時報錯（不猜）。裸 match（buildBareMatchDesugar）不走本路徑。
	for i := range arms {
		if !arms[i].ValueCtx {
			continue
		}
		if arms[i].Body != nil && len(arms[i].Body.Statements) > 0 {
			continue
		}
		if elemType == "" {
			p.saveErrorf("hcdpwnpp", "line %d, column %d: empty match arm cannot determine a value (matched expression type is unknown)",
				tok.Line, tok.Column)
			continue
		}
		zb := &BlockStatement{
			Token: tok,
			Statements: []Statement{
				&ExpressionStatement{Token: tok, Expression: scalarZeroLiteral(tok, elemType)},
			},
		}
		// 標記合成語句本身（而非 body 區塊）：desugar 可能把 body 重新包成新的
		// BlockStatement，區塊指標不保證存活到 formatter；語句指標則一定存活。
		// Formatter 據此把該語句濾掉、還原成空臂輸出（否則 `->` 會被改寫成 `-> 0`，
		// 破壞 `no fmt` 冪等）。
		p.fmtTrivia.SetRTFlag(zb.Statements[0], RTEmptyArmDefault)
		if arms[i].Body != nil {
			zb.IsInline = arms[i].Body.IsInline
			zb.TrailingComments = arms[i].Body.TrailingComments
			zb.ClosingBraceComment = arms[i].Body.ClosingBraceComment
			zb.RBrace = arms[i].Body.RBrace
		}
		arms[i].Body = zb
	}

	// A plain wildcard is both the enum chain's unmatched-variant fallback and
	// the safe-read failure fallback. Keep its original body before arm rewrites
	// prepend enum bindings; the option-failure path has no enum payload.
	enumIndex := indexedEnumElem != ""
	var enumIndexFallback *BlockStatement
	if enumIndex {
		for i := range arms {
			if arms[i].IsWildcard && !arms[i].IsDotVal {
				enumIndexFallback = arms[i].Body
				break
			}
		}
	}

	// Shared it binding (used for hasRawCond or fallback)
	itStmt := p.buildItBinding(tok, matched)

	// For hasRawCond, set the element type on the shared binding for LSP inference
	if itStmt != nil && elemType != "" {
		itStmt.Type = &NamedType{Value: elemType}
	}
	if enumIndex && itStmt != nil {
		// This binding is the ok-only option peel. MIR sees a plain enum sink
		// initialized from ?enum and emits move+clone for owning payloads.
		itStmt.Value = &Identifier{Token: tok, Value: subjName}
		itStmt.IsArmBinding = true
		prep.enumValueStmt = &LetStatement{
			Token:       tok,
			Name:        &Identifier{Token: tok, Value: prep.enumValueName},
			Type:        buildType(indexedEnumElem, tok),
			Value:       &Identifier{Token: tok, Value: "it"},
			IsSynthetic: true,
		}
	}

	// Check if any arm uses ok(cond) — if so, `it` must be bound BEFORE the if-chain
	// (not inside arm bodies) because the condition references `it`.
	hasRawCond := false
	for _, arm := range arms {
		if arm.IsRawCond {
			hasRawCond = true
			break
		}
	}

	// Check which variants are explicitly listed (for computing else arm complement)
	hasExplicitOk, hasExplicitErr, hasExplicitNil := false, false, false
	// For enum types, track which enum variant identifiers are listed
	enumListedVariants := make(map[string]bool)
	matchedIsEnum := isEnumType

	// 標籤列舉析構綁定泛化：`some(v) -> ...`（不限於 ok）。
	// 解析期無法判定（尚不知被匹配變數的靜態型別），故在此依 matchedVarType 決定：
	// 僅當 X 是本枚舉的「帶載荷變體」且括號內為單一裸識別符時，才視為析構綁定——
	// 把 arm.condition 規範化為 Identifier{X}，載荷綁定到 v。其餘 IDENT(expr) 形態
	// （如 ok(it > 127) 這類條件臂）保持原樣，不受影響。
	if matchedIsEnum {
		for i := range arms {
			a := &arms[i]
			if a.BindingName != "" || len(a.BindingNames) > 0 {
				continue
			}
			call, ok := a.Condition.(*CallExpression)
			if !ok || len(call.Arguments) == 0 {
				continue
			}
			fn, ok := call.Function.(*Identifier)
			if !ok {
				continue
			}
			// 括號內必須全為裸識別符（綁定名）。
			names := make([]string, 0, len(call.Arguments))
			allBare := true
			for _, arg := range call.Arguments {
				id, isId := arg.(*Identifier)
				if !isId {
					allBare = false
					break
				}
				names = append(names, id.Value)
			}
			if !allBare {
				continue
			}
			fieldTypes := p.enumVariantFieldTypes(matchedVarType, fn.Value)
			if len(fieldTypes) == 0 || len(fieldTypes) != len(names) {
				continue
			}
			if len(names) == 1 {
				a.BindingName = names[0]
			} else {
				a.BindingNames = names
				a.BindingFields = fieldTypes
			}
			a.BindingVariant = fn.Value
			a.Condition = &Identifier{Token: fn.Token, Value: fn.Value}
		}
	}

	for _, a := range arms {
		if len(a.MultiOptionPatterns) > 0 {
			// Combined option patterns: mark all as explicit
			for _, pat := range a.MultiOptionPatterns {
				if pat == "err" {
					hasExplicitErr = true
				} else if pat == "nil" {
					hasExplicitNil = true
				} else if pat == "ok" {
					hasExplicitOk = true
				}
			}
		} else if a.IsDotVal {
			hasExplicitOk = true
		} else if a.Condition != nil {
			if ident, ok := a.Condition.(*Identifier); ok {
				if ident.Value == "err" {
					hasExplicitErr = true
				} else if ident.Value == "nil" {
					hasExplicitNil = true
				} else if ident.Value == "ok" {
					hasExplicitOk = true
				} else if matchedIsEnum {
					enumListedVariants[ident.Value] = true
				}
			} else if _, ok := a.Condition.(*NilLiteral); ok {
				hasExplicitNil = true
			}
		}
	}

	prep.subjName = subjName
	prep.subjElem = subjElem
	prep.origIdxExpr = origIdxExpr
	prep.idxTempName = idxTempName
	prep.baseLeft = baseLeft
	prep.placeWriteUsed = placeWriteUsed
	prep.anyArmValueCtx = anyArmValueCtx
	prep.matchedVarType = matchedVarType
	prep.isEnumType = isEnumType
	prep.enumVariants = enumVariants
	prep.elemType = elemType
	prep.itStmt = itStmt
	prep.hasRawCond = hasRawCond
	prep.hasExplicitOk = hasExplicitOk
	prep.hasExplicitErr = hasExplicitErr
	prep.hasExplicitNil = hasExplicitNil
	prep.enumListedVariants = enumListedVariants
	prep.matchedIsEnum = matchedIsEnum
	prep.enumIndex = enumIndex
	prep.enumIndexFallback = enumIndexFallback
	return prep
}

// emitSubjectMatchAST builds the IfExpression chain from a resolved prep. This is
// the legacy route (and what the no-flip control path keeps using); the streaming
// HIR emitter is the S-c counterpart.

// rewriteSubjectArm is the per-arm body rewrite half of the D segment (§5.2.9):
// it computes the arm's variant type, injects the `it` (or `v`) binding, applies
// the D9 place-write rewrite, and fills in the value-context zero default. It
// mutates arm.Body in place and registers names in the semantic side tables.
//
// It is shared by BOTH emitters (emitSubjectMatchAST and emitSubjectMatchHIR) so
// the two routes cannot disagree about what an arm's body looks like. It has no
// cross-arm dependency: armType, the injected statements and the side-table
// registrations are all per-arm, and the only shared variable it touches is
// prep.placeWriteUsed, which is a monotonic OR-accumulation. That is what lets
// the emitters run this as a separate pass over the arms before assembling the
// chain.
func (p *Parser) rewriteSubjectArm(prep *subjectMatchPrep, arm *MatchArm) {
	// Guard from the original in-loop code (see the comment block below on why
	// the per-arm path is skipped when the shared binding is absent or an
	// ok(cond) arm will bind `it` before the chain).
	if prep.itStmt == nil || prep.hasRawCond {
		return
	}
	tok := prep.tok
	matched := prep.matched
	itStmt := prep.itStmt
	matchedIsEnum := prep.matchedIsEnum
	matchedVarType := prep.matchedVarType
	enumVariants := prep.enumVariants
	enumListedVariants := prep.enumListedVariants
	hasExplicitOk := prep.hasExplicitOk
	hasExplicitErr := prep.hasExplicitErr
	hasExplicitNil := prep.hasExplicitNil
	elemType := prep.elemType
	isEnumType := prep.isEnumType
	idxTempName := prep.idxTempName
	anyArmValueCtx := prep.anyArmValueCtx
	origMatched := prep.origMatched
	baseLeft := prep.baseLeft
	placeWriteUsed := prep.placeWriteUsed

	var armType string
	// 標籤列舉帶載荷的變體臂：armType/綁定型別取「載荷型別」而非變體名，
	// 使 `some(v) ->` 的 v 與隱含 `it` 得到正確型別（如 i64/f64/str）。
	armBindingType := ""
	skipItBinding := false
	if arm.SkipItBinding {
		// Generated sentinel arms (e.g. ?= / #{index-out} err/nil arms)
		// never reference `it`; opt out so a sentinel arm's %str-long/nil
		// `it` type can't clobber the ok arm's element-type `it`.
		skipItBinding = true
	}
	if len(arm.MultiOptionPatterns) > 0 {
		// Combined option patterns: compute armType from pattern set
		hasOk, hasErr, hasNil := false, false, false
		for _, pat := range arm.MultiOptionPatterns {
			switch pat {
			case "ok":
				hasOk = true
			case "err":
				hasErr = true
			case "nil":
				hasNil = true
			}
		}
		if hasOk && hasErr && hasNil {
			armType = "ok_err_nil"
		} else if hasOk && hasErr {
			armType = "ok_err"
		} else if hasOk && hasNil {
			armType = "ok_nil"
		} else if hasErr && hasNil {
			armType = "else" // err | nil
		} else if hasOk {
			armType = "ok"
		} else if hasErr {
			armType = "err"
		} else if hasNil {
			armType = "nil"
		}
	} else if arm.IsWildcard {
		if arm.IsDotVal {
			armType = "ok" // ok-> is explicit ok case
			// 標籤列舉：`ok(v) ->` 這類走 dotVal 路徑的析構綁定，其綁定型別
			// 同樣取載荷型別（由 bindingVariant 在本枚舉內解析）。
			if matchedIsEnum && arm.BindingVariant != "" {
				if pt := p.enumVariantPayload(matchedVarType, arm.BindingVariant); pt != "" {
					armType = pt
					armBindingType = pt
				}
			}
		} else {
			// Compute complement: which variants remain for -> else arm
			if matchedIsEnum {
				// For enum types, compute complement dynamically
				var remaining []string
				for _, v := range enumVariants {
					if !enumListedVariants[v] {
						remaining = append(remaining, v)
					}
				}
				if len(remaining) == 0 {
					// All enum variants listed — the else arm is dead code
					//
					// 診斷已搬到解析期（parser/match_warn.go 的
					// warnUnreachableArms）：這條提示原本在此發出，等於
					// 它是「降糖的副產物」——SkipLowering 下整段不執行，
					// 消費方翻到糖形態就靜默丟掉它（設計稿 §17.1）。
					skipItBinding = true
				} else {
					armType = strings.Join(remaining, " | ")
				}
			} else {
				// Three variants: ok(elemType), err, nil
				okListed, errListed, nilListed := hasExplicitOk, hasExplicitErr, hasExplicitNil
				if okListed && errListed && nilListed {
					// All three option variants listed — the else arm is
					// dead code. 診斷同列舉分支：已搬到解析期
					// （parser/match_warn.go），這裡只保留結構性的
					// skipItBinding。
					skipItBinding = true
				} else if okListed && !errListed && nilListed {
					armType = "err" // only err remains
				} else if okListed && errListed && !nilListed {
					armType = "nil" // only nil remains
				} else if okListed && !errListed && !nilListed {
					armType = "else" // err | nil
				} else if !okListed && errListed && nilListed {
					armType = "ok" // only i64 remains
				} else if !okListed && !errListed && nilListed {
					armType = "ok_err" // i64 | err
				} else if !okListed && errListed && !nilListed {
					armType = "ok_nil" // i64 | nil
				} else if !okListed && !errListed && !nilListed {
					armType = "ok_err_nil" // i64 | err | nil
				}
			}
		}
	} else if ident, ok := arm.Condition.(*Identifier); ok {
		if ident.Value == "err" || ident.Value == "nil" {
			armType = ident.Value
		} else if ident.Value == "ok" {
			armType = "ok"
		} else if matchedIsEnum {
			armType = ident.Value // Use variant name as arm type for it binding
			// 帶載荷變體（some(v) ->）：綁定型別 = 載荷型別。
			// 由被匹配變數的靜態型別（matchedVarType）在解析期補全查得。
			if pt := p.enumVariantPayload(matchedVarType, ident.Value); pt != "" {
				armType = pt
				armBindingType = pt
			}
		}
	} else if _, ok := arm.Condition.(*NilLiteral); ok {
		armType = "nil"
	} else if arm.IsDotVal {
		// ok-> arm (dotVal wildcard): it should be the unwrapped elemType
		armType = "ok"
	}
	// D9 place-write：statement 語境 + 安全索引主體 + ok 路徑臂 ⇒ 臂內使用者
	// 寫的 `it = v`（let / assign 形態）改寫為「求值一次 → 寫回元素 → 重綁 it」。
	// 值語境（anyArmValueCtx）的 match 保持讀語義：it 是載荷副本，`it = v` 只
	// 重綁局部，與今天一致。nil/err 臂沒有元素位置可寫，不改寫。
	// SkipSafeIndexLowering 旗標已隨 §4.3 刪除：編譯期一律做 place-write 寫回；
	// 糖形態（SkipLowering=true）不走此路徑，formatter 直接渲染 surface 語法。
	if idxTempName != "" && !anyArmValueCtx && isOKPathArmType(armType) {
		writeInBounds := false
		strTxtBase := false
		if idx, ok := origMatched.(*IndexExpression); ok {
			writeInBounds = p.sem.IndexIsInBounds(idx)
			// str / txt 的下標寫已全域禁止（直寫走 checker idxwrite）；
			// place-match 是剩下的唯一寫回路徑，必須在這裡一併攔下。
			switch p.indexBaseContainerRaw(idx) {
			case "str", "txt":
				strTxtBase = true
			}
		}
		arm.Body = p.rewriteItPlaceWrites(arm.Body, tok, baseLeft, idxTempName, elemType, &placeWriteUsed, writeInBounds, strTxtBase)
	}
	if armType != "" {
		// 析構綁定 `ok(v) -> ...`：把載荷綁到 v 而非隱含的 `it`。
		// 嵌套 match 時這能保住外層的 `it`（否則內層會把它覆蓋掉）。
		bindName := arm.BindingName
		if bindName == "" {
			bindName = "it"
		}
		// Use per-arm position so walker/index can distinguish synthetic bindings
		var armTok lexer.Token
		if arm.Condition != nil {
			pos := arm.Condition.Pos()
			armTok = lexer.Token{Type: lexer.IDENT, Literal: bindName, Line: pos.Line, Column: pos.Column}
		} else if len(arm.Body.Statements) > 0 {
			pos := arm.Body.Statements[0].Pos()
			armTok = lexer.Token{Type: lexer.IDENT, Literal: bindName, Line: pos.Line, Column: pos.Column}
		} else {
			armTok = tok
		}
		if arm.BindingName != "" {
			// 讓 checker / codegen 知道 v 的型別（等同 `it` 在 ok 臂的 elemType）。
			// DeclaredVars 必須註冊，否則 ValidateUndefinedVars 會報
			// "'v' is not defined"（`it` 是 checker 裡寫死的關鍵字，自訂名沒有這待遇）。
			if p.sem.DeclaredVars == nil {
				p.sem.DeclaredVars = make(map[string]bool)
			}
			p.sem.DeclaredVars[arm.BindingName] = true
			bt := elemType
			if armBindingType != "" {
				bt = armBindingType
			} else if armType == "err" && !matchedIsEnum {
				// 內建 option 的 err 載荷恆為 str
				//（option { ok(v t), nil, err(e str) }），與 codegen 端
				// hir2mir 的 err-marker 剝皮語義一致；不可誤用 ok 載荷型別。
				bt = "str"
			}
			if bt != "" {
				p.sem.SetFuncVarType(p.curFuncName, arm.BindingName, bt)
				p.setVarType(arm.BindingName, bt)
			}
		}
		if arm.StatusAlias != "" && elemType != "" && isOKPathArmType(armType) {
			// 先放 `i = it`；緊接著 prependStmt(armIt) 會把 `it = payload`
			// 放到最前面，執行順序成為 it 再 i。
			p.prependStatusAliasBinding(arm, armTok, elemType)
		}
		if armIt := p.buildItBindingForArm(armTok, matched, armType, elemType, matchedVarType, isEnumType, bindName); armIt != nil {
			// A multi-field pattern projects positional payloads from the whole
			// tagged enum. Keep the complete enum type on the synthetic source
			// binding; the variant payload type only describes one field and has
			// no layout for the other `it.fN` projections.
			if len(arm.BindingNames) > 0 {
				armIt.Type = buildType(matchedVarType, armTok)
			}
			// Set the synthetic end position to cover the arm body
			bodyEnd := arm.Body.EndPos()
			if bodyEnd.Line == 0 && bodyEnd.Column == 0 && len(arm.Body.Statements) > 0 {
				bodyEnd = arm.Body.Statements[len(arm.Body.Statements)-1].EndPos()
			}
			armIt.SyntheticEnd = bodyEnd
			// 多欄位析構綁定（`rect(w, h) -> ...`）：按位置把 it.f0 / it.f1
			// 綁到各欄位名。逆序 prepend，使最終語句順序為 `it; w; h; body`。
			if len(arm.BindingNames) > 0 {
				for j := len(arm.BindingNames) - 1; j >= 0; j-- {
					fname := arm.BindingNames[j]
					ftype := ""
					if j < len(arm.BindingFields) {
						ftype = arm.BindingFields[j]
					}
					if p.sem.DeclaredVars == nil {
						p.sem.DeclaredVars = make(map[string]bool)
					}
					p.sem.DeclaredVars[fname] = true
					if ftype != "" {
						p.sem.SetFuncVarType(p.curFuncName, fname, ftype)
						p.setVarType(fname, ftype)
					}
					extract := &LetStatement{
						Token: tok,
						Name:  &Identifier{Token: tok, Value: fname},
						Type:  buildType(ftype, tok),
						Value: &DotExpression{
							Token:    tok,
							Receiver: &Identifier{Token: tok, Value: bindName},
							Property: fmt.Sprintf("f%d", j),
						},
						IsSynthetic:  true,
						IsArmBinding: true,
					}
					arm.Body = p.prependStmt(arm.Body, extract)
				}
			}
			arm.Body = p.prependStmt(arm.Body, armIt)
		} else if !skipItBinding && !isSentinelArmType(armType) {
			// ok/else arm whose matched type is unknown at parse time:
			// fall back to the shared `it` binding (best-effort). Safe,
			// because `it` is only meaningful in the ok arm where the
			// option is non-nil, so the struct-deref is guarded by the
			// live variant. Sentinel (nil/err) arms must NOT receive any
			// `it` binding here — doing so would emit an unconditional
			// deref of the option's data field (null when nil/err).
			arm.Body = p.prependStmt(arm.Body, p.namedItBinding(itStmt, bindName))
		}
		// Sentinel arms with unknown matched type: intentionally bind nothing.
	} else if !skipItBinding && !arm.IsWildcard {
		// Non-wildcard arm: safe to bind shared `it`.
		// Wildcard arms (->) with unknown matched type must NOT receive
		// shared `it` binding: when the matched var is an option and the
		// arm is the else/catch-all, the option may be nil (data=0),
		// and the shared binding unconditionally dereferences the data
		// field, causing null pointer dereference / segfault.
		arm.Body = p.prependStmt(arm.Body, itStmt)
	}
	prep.placeWriteUsed = placeWriteUsed
}

// armCondPlan is the outcome of resolveArmCond: the if-condition plus the six
// match-specific operands case *IfExpression turns into KIf slots. Keeping them
// in one struct is what lets the AST emitter (which fills IfExpression fields)
// and the HIR emitter (which fills KIf slots directly) share the classification
// instead of drifting on which pattern kind an arm is.
type armCondPlan struct {
	cond            Expression
	rangePattern    *RangeExpression
	equalityPattern Expression
	optionPatterns  []string
	valuePatterns   []Expression
	rawCond         Expression
}

// resolveArmCond classifies a NON-wildcard arm's condition (§5.2.9, slice S-c1's
// shared core). Six mutually exclusive shapes, in the original order:
//
//	MultiOptionPatterns  -> (matched == p1) || (matched == p2) || ...
//	MultiValuePatterns   -> (matched == v1) || (matched == v2) || ...
//	IsRawCond            -> (matched == ok) && <arm cond>
//	RangeExpression      -> matched >= a && matched <= b (desugarRangeCondition)
//	otherwise            -> matched == <arm cond>
//
// The condition tree is built left-folded, so the FIRST pattern is the outermost
// left operand and later patterns nest on the right; both emitters depend on that
// shape, and it is why this is one function rather than two.
func (p *Parser) resolveArmCond(tok lexer.Token, matched Expression, arm MatchArm) armCondPlan {
	var plan armCondPlan
	var cond Expression
	var rangePattern *RangeExpression
	var equalityPattern Expression
	var optionPatterns []string
	var valuePatterns []Expression
	var rawCond Expression
	if len(arm.MultiOptionPatterns) > 0 {
		// Combined option patterns: (matched == p1) || (matched == p2) || ...
		optionPatterns = arm.MultiOptionPatterns
		for i, pat := range arm.MultiOptionPatterns {
			patCond := &InfixExpression{
				Token:    tok,
				Left:     matched,
				Operator: "==",
				Right:    &Identifier{Token: tok, Value: pat},
			}
			if i == 0 {
				cond = patCond
			} else {
				cond = &InfixExpression{
					Token:    tok,
					Left:     cond,
					Operator: "||",
					Right:    patCond,
				}
			}
		}
	} else if len(arm.MultiValuePatterns) > 0 {
		// Combined value patterns: 1 || 3 || 5 → (matched == 1) || (matched == 3) || (matched == 5)
		valuePatterns = arm.MultiValuePatterns
		for i, pat := range arm.MultiValuePatterns {
			patCond := &InfixExpression{
				Token:    tok,
				Left:     matched,
				Operator: "==",
				Right:    pat,
			}
			if i == 0 {
				cond = patCond
			} else {
				cond = &InfixExpression{
					Token:    tok,
					Left:     cond,
					Operator: "||",
					Right:    patCond,
				}
			}
		}
	} else if arm.IsRawCond {
		// ok(cond) arm: condition is (matched == ok) && cond
		rawCond = arm.Condition
		cond = &InfixExpression{
			Token: tok,
			Left: &InfixExpression{
				Token:    tok,
				Left:     matched,
				Operator: "==",
				Right:    &Identifier{Token: tok, Value: "ok"},
			},
			Operator: "&&",
			Right:    arm.Condition,
		}
	} else if rng, isRange := arm.Condition.(*RangeExpression); isRange {
		// Range condition: [a..b] → matched >= a && matched <= b
		rangePattern = rng
		cond = p.desugarRangeCondition(tok, matched, rng)
	} else {
		// matched == condition
		// 對 option 變數，condition 為 err/nil 時由 transpiler 生成 tag 比較
		equalityPattern = arm.Condition
		cond = &InfixExpression{
			Token:    tok,
			Left:     matched,
			Operator: "==",
			Right:    arm.Condition,
		}
	}
	plan.cond = cond
	plan.rangePattern = rangePattern
	plan.equalityPattern = equalityPattern
	plan.optionPatterns = optionPatterns
	plan.valuePatterns = valuePatterns
	plan.rawCond = rawCond
	return plan
}

// emitSubjectMatchPlain is the js/wasm re-home counterpart of emitSubjectMatchAST
// (design doc §5 P7). It builds the SAME if/elif/else chain — identical
// Condition / Consequence / Alternative nesting and the identical `if 1 { ... }`
// wrappers for the ok(cond) and index-subject-normalisation cases — but writes
// NONE of the match-specific IfExpression fields (MatchedExpr / RangePattern /
// EqualityPattern / OptionPatterns / ValuePatterns / RawCond / DotValBody) and no
// RTFlag. The js/wasm backends consume only the if-chain shape, so the emitted
// JS/WASM is byte-identical to the legacy route while keeping js/wasm off
// buildMatchDesugar's dependency chain.
func (p *Parser) emitSubjectMatchPlain(prep *subjectMatchPrep) Expression {
	tok := prep.tok
	matched := prep.matched
	arms := prep.arms
	origMatched := prep.origMatched
	subjName := prep.subjName
	subjElem := prep.subjElem
	origIdxExpr := prep.origIdxExpr
	idxTempName := prep.idxTempName
	placeWriteUsed := prep.placeWriteUsed
	itStmt := prep.itStmt
	hasRawCond := prep.hasRawCond

	var ifExpr *IfExpression
	var defaultBody *BlockStatement
	var defaultDotValBody *BlockStatement

	for i := len(arms) - 1; i >= 0; i-- {
		arm := arms[i]

		p.rewriteSubjectArm(prep, &arm)

		if arm.IsWildcard {
			if ifExpr == nil {
				if defaultBody != nil && arm.IsDotVal {
					cond := &InfixExpression{
						Token:    tok,
						Left:     matched,
						Operator: "==",
						Right:    &Identifier{Token: tok, Value: "ok"},
					}
					newIf := &IfExpression{
						Token:       tok,
						Condition:   cond,
						Consequence: arm.Body,
						Alternative: defaultBody,
					}
					ifExpr = newIf
				} else {
					defaultBody = arm.Body
					if arm.IsDotVal {
						defaultDotValBody = arm.Body
					}
				}
			} else {
				if arm.IsDotVal {
					cond := &InfixExpression{
						Token:    tok,
						Left:     matched,
						Operator: "==",
						Right:    &Identifier{Token: tok, Value: "ok"},
					}
					newIf := &IfExpression{
						Token:       tok,
						Condition:   cond,
						Consequence: arm.Body,
						Alternative: &BlockStatement{
							Token:      tok,
							Statements: []Statement{&ExpressionStatement{Token: tok, Expression: ifExpr}},
						},
					}
					ifExpr = newIf
				} else {
					ifExpr.Alternative = arm.Body
				}
			}
		} else {
			plan := p.resolveArmCond(tok, matched, arm)
			newIf := &IfExpression{
				Token:       tok,
				Condition:   plan.cond,
				Consequence: arm.Body,
				Alternative: nil,
			}
			if ifExpr != nil {
				newIf.Alternative = &BlockStatement{
					Token:      tok,
					Statements: []Statement{&ExpressionStatement{Token: tok, Expression: ifExpr}},
				}
			} else if defaultBody != nil {
				newIf.Alternative = defaultBody
			}
			ifExpr = newIf
		}
	}

	if ifExpr == nil {
		if defaultBody != nil {
			if defaultDotValBody == defaultBody {
				ifExpr = &IfExpression{
					Token: tok,
					Condition: &InfixExpression{
						Token:    tok,
						Left:     matched,
						Operator: "==",
						Right:    &Identifier{Token: tok, Value: "ok"},
					},
					Consequence: defaultBody,
				}
			} else {
				ifExpr = &IfExpression{
					Token:       tok,
					Condition:   &IntegerLiteral{Token: tok, Value: 1},
					Consequence: defaultBody,
				}
			}
		} else {
			return nil
		}
	}

	// ok(cond): `if 1 { it = matched; <chain> }` — must mirror emitSubjectMatchAST.
	//
	// placeWriteUsed 的取值時點在這裡很關鍵：它在上面那圈 rewriteSubjectArm 裡才被
	// 累積出來（rewriteItPlaceWrites 透過 *bool 回報），函式開頭抓到的是**進入時**
	// 的值。早期版本整段直接用開頭那個 snapshot，於是「臂裡確實有 `it = v`」的
	// match 仍然拿不到 `let __idx = <orig>`、讀取也不改寫成 `__idx`，而寫回 store
	// 卻照樣用 `__idx_L_C` —— 產生一個**從未宣告的索引暫存**，MIR 靜默讀到 0，
	// 用戶可見症狀就是 `?=` 寫入整批消失（`?= ` 由 lowerUnwrapAssignToIndex 直接
	// 呼叫本函式，必經此路徑；用戶手寫的 `ok -> it = v` 走 walk 版 buildMatchDesugar，
	// 那邊每個臂都即時更新，故只有 `?=` 形態壞掉）。
	// H0（tohir.go 的 emitSubjectMatchHIR）本來就讀 prep.placeWriteUsed 的即時值，
	// 兩條路徑必須一致。
	placeWriteUsed = prep.placeWriteUsed
	if hasRawCond && itStmt != nil {
		ifExpr = &IfExpression{
			Token:     tok,
			Condition: &IntegerLiteral{Token: tok, Value: 1},
			Consequence: &BlockStatement{
				Token: tok,
				Statements: []Statement{
					itStmt,
					&ExpressionStatement{Token: tok, Expression: ifExpr},
				},
			},
		}
	}

	// Safe-index enum matches have two stages: the outer guard consumes index
	// failure, then binds a plain enum for the ordinary variant chain. The same
	// wildcard body remains the inner chain's unmatched-variant fallback.
	if prep.enumIndex && subjName != "" && itStmt != nil && ifExpr != nil {
		ifExpr = &IfExpression{
			Token: tok,
			Condition: &InfixExpression{
				Token:    tok,
				Left:     &Identifier{Token: tok, Value: subjName},
				Operator: "==",
				Right:    &Identifier{Token: tok, Value: "ok"},
			},
			Consequence: &BlockStatement{
				Token: tok,
				Statements: []Statement{
					itStmt,
					prep.enumValueStmt,
					&ExpressionStatement{Token: tok, Expression: ifExpr},
				},
			},
			Alternative: prep.enumIndexFallback,
		}
	}

	// Index-subject normalisation: `if 1 { [let __idx = <orig>;] let __match_subj ?elem = <orig>; <chain> }`.
	if subjName != "" && subjElem != "" && ifExpr != nil {
		var preStmts []Statement
		subjValue := origMatched
		// 何時需要 `__idx_L_C` 暫存：
		//   - place-write（`it = v` 要寫回同一個元素位置）—— 讀寫共用一次下標求值；
		//   - 下標算術被提升成 option（idxOptElem 非空）—— 讀取改走該 option 暫存，
		//     下標溢位才能在越界檢查之前短路。
		needIdxTemp := origIdxExpr != nil && (placeWriteUsed || prep.idxOptElem != "")
		if needIdxTemp {
			idxLet := &LetStatement{
				Token:       tok,
				Name:        &Identifier{Token: tok, Value: idxTempName},
				IsSynthetic: true,
				Value:       origIdxExpr,
			}
			// 提升形態要**顯式** `?T` 型別節點：MIR 對「結果型別是 option」的
			// 整數算術才發 `*.with.overflow`。少了這個節點，暫存退回 plain
			// ⇒ 算術仍是裸 add，等於沒提升（實測 `arr[i * i]`，i = 2^32 靜默取到
			// `arr[0]`）。型別字串與上方副表登記的同一個 idxTypeRaw。
			if prep.idxOptElem != "" {
				idxLet.Type = buildType(prep.idxTypeRaw(), tok)
			}
			preStmts = append(preStmts, idxLet)
			// 讀取索引改寫成 __idx 暫存 —— **建新節點，絕不就地改寫
			// origMatched**（與 tohir.go 的 emitSubjectMatchHIR 同口徑）。
			//
			// 曾經這裡寫的是 `idx.Index = &Identifier{…idxTempName}`，直接改掉
			// 用戶 AST 上那顆 *IndexExpression。同一份 AST 只要被降糖兩趟
			//（`?=` 的目標索引節點在 block-match 展開與 H0 直出之間是共享的），
			// 第二趟 prepareSurfaceMatch 取到的 origIdxExpr 就已經是 `__idx_L_C`，
			// 於是宣告變成自我引用的 `let __idx_L_C = __idx_L_C`：讀取那個從未
			// 初始化的暫存、寫回也落在同一個 0 索引 ⇒ `a[i] ?= v` 靜默無效
			//（x8 探針：期望 99，實際 0；HIR dump 可見 `let s=__idx_4_14` 的初值
			// 是 `ident s=__idx_4_14`）。
			if idx, ok := origMatched.(*IndexExpression); ok {
				fresh := &IndexExpression{
					Token: idx.Token,
					Left:  idx.Left,
					Index: &Identifier{Token: tok, Value: idxTempName},
				}
				// 借用原節點（bounds 分析已證明）的 InBounds 事實；寫入主體另
				// 標「這是寫主體」，但**不改變門控**：寫與讀同一條界
				// `0 <= i < len`，下標寫不增長容器。與 emitSubjectMatchHIR
				// 逐條對應，少了它兩軌在 MIR 上分叉（mir/d9_write_bce_test.go 會紅）。
				//
				// 純提升（無 place-write）的讀取**不得**標：它不是寫主體。
				if p.sem != nil {
					if p.sem.IndexIsInBounds(origMatched) {
						p.sem.SetIndexInBounds(fresh, true)
					}
					if placeWriteUsed {
						p.sem.SetGrowWrite(fresh, true)
					}
				}
				subjValue = fresh
			}
		}
		// The type NODE must be the same string the semantic table was given
		// above — see subjTypeRaw for why `[]?T` must not be wrapped twice.
		subjAssign := &LetStatement{
			Token:       tok,
			Name:        &Identifier{Token: tok, Value: subjName},
			IsSynthetic: true,
			Type:        buildType(prep.subjTypeRaw(), tok),
			Value:       subjValue,
		}
		wrapperStmts := make([]Statement, 0, len(preStmts)+2)
		wrapperStmts = append(wrapperStmts, preStmts...)
		wrapperStmts = append(wrapperStmts, subjAssign, &ExpressionStatement{Token: tok, Expression: ifExpr})
		ifExpr = &IfExpression{
			Token:     tok,
			Condition: &IntegerLiteral{Token: tok, Value: 1},
			Consequence: &BlockStatement{
				Token:      tok,
				Statements: wrapperStmts,
			},
		}
	}

	return ifExpr
}

// resolveSubjectMatchPlan assembles the if/elif/else chain of a subject match as
// a matchIfPlan tree — the plan counterpart of emitSubjectMatchAST's D segment
// plus its all-wildcard tail.
//
// ⚠️ Why a tree and not a direct mirror: D's plain-wildcard branch executes
// `ifExpr.Alternative = arm.Body`, i.e. it patches the ELSE SLOT of a node that
// was already built. On the HIR side Builder.Add copies its argument and
// b.nodes is unreachable from this package (AppendChild can only append at the
// END of the child chain, while `else` is KIf's third child), so an emitted KIf
// can never gain that slot. Building the tree first and emitting it afterwards
// is the only way to keep the slot order identical.
//
// Every decision here is shared with the AST route: the per-arm body rewrites go
// through rewriteSubjectArm and the condition classification through
// resolveArmCond, so the two routes cannot disagree about an arm's shape.
func (p *Parser) resolveSubjectMatchPlan(prep *subjectMatchPrep) *matchIfPlan {
	tok, matched, arms := prep.tok, prep.matched, prep.arms

	// Chain state, exactly as in emitSubjectMatchAST.
	var head *matchIfPlan
	var defaultBody *BlockStatement       // 最內層 wildcard body（直接作為 else，避免 if 1 {} 包裝）
	var defaultDotValBody *BlockStatement // track val branch body separately

	okCond := func() Expression {
		return &InfixExpression{
			Token:    tok,
			Left:     matched,
			Operator: "==",
			Right:    &Identifier{Token: tok, Value: "ok"},
		}
	}
	okIdent := func() Expression { return &Identifier{Token: tok, Value: "ok"} }

	for i := len(arms) - 1; i >= 0; i-- {
		arm := arms[i]
		p.rewriteSubjectArm(prep, &arm)
		if arm.IsWildcard {
			if head == nil {
				if defaultBody != nil && arm.IsDotVal {
					// dotVal arm (ok->) after a regular -> wildcard (else):
					// treat as conditional arm: if matched == ok { body } else { defaultBody }
					head = &matchIfPlan{
						cond:       okCond(),
						body:       arm.Body,
						altBody:    defaultBody,
						matched:    matched,
						eqPattern:  okIdent(),
						dotValBody: arm.Body,
						rtFlags:    RTBareMatch | RTMatchWildcard,
					}
				} else {
					// 最內層 wildcard：儲存 body 作為下一個條件 arm 的 else
					defaultBody = arm.Body
					if arm.IsDotVal {
						defaultDotValBody = arm.Body
					}
				}
			} else {
				if arm.IsDotVal {
					// ok-> when other arms already processed (e.g., {ok ->, nil ->, ->}):
					// wrap as outer condition instead of overwriting the alternative
					head = &matchIfPlan{
						cond:       okCond(),
						body:       arm.Body,
						alt:        head,
						matched:    matched,
						eqPattern:  okIdent(),
						dotValBody: arm.Body,
						rtFlags:    RTBareMatch | RTMatchWildcard,
					}
				} else {
					// The late `ifExpr.Alternative = arm.Body` from the AST route.
					// On a plan tree this is a plain overwrite — and it is a real
					// overwrite: an earlier wildcard's body is discarded, which is
					// the behaviour the AST route has too.
					head.altBody = arm.Body
				}
			}
		} else {
			acp := p.resolveArmCond(tok, matched, arm)
			n := &matchIfPlan{
				cond:           acp.cond,
				body:           arm.Body,
				matched:        matched,
				rangePattern:   acp.rangePattern,
				eqPattern:      acp.equalityPattern,
				optionPatterns: acp.optionPatterns,
				valuePatterns:  acp.valuePatterns,
				rawCond:        acp.rawCond,
				rtFlags:        RTBareMatch,
			}
			if head != nil {
				n.alt = head
			} else if defaultBody != nil {
				// 直接使用 wildcard body 作為 else，避免 if 1 {} 包裝
				n.altBody = defaultBody
				if defaultDotValBody == defaultBody {
					n.dotValBody = defaultBody
				}
			}
			head = n
		}
	}

	// 若所有 arm 都是 wildcard，或只有 wildcard 而無條件 arm
	if head == nil {
		if defaultBody == nil {
			return nil
		}
		// 唯一 arm 是 wildcard。對 ok-> (dotVal) arm 生成 `matched == ok` 條件而非
		// 硬編碼 true——否則 option 為 nil 時仍進入 ok 分支，解引用空指針導致段錯誤。
		if defaultDotValBody == defaultBody {
			head = &matchIfPlan{
				cond:       okCond(),
				body:       defaultBody,
				matched:    matched,
				eqPattern:  okIdent(),
				dotValBody: defaultBody,
				rtFlags:    RTBareMatch | RTMatchWildcard,
			}
		} else {
			// 非 dotVal wildcard：用 if 1 {} 包裝（無法避免）
			head = &matchIfPlan{
				cond:    &IntegerLiteral{Token: tok, Value: 1},
				body:    defaultBody,
				matched: matched,
				rtFlags: RTBareMatch | RTMatchWildcard,
			}
		}
	}
	return head
}

// subjectMatchDirectHIR reports whether this subject match can be streamed to HIR
// by emitSubjectMatchHIR. It is the S-c coverage gate: false sends the match
// down the legacy two-hop route, so widening coverage can never change the
// behaviour of a form this slice does not emit yet.
//
// Allowed forms (S-c1 + S-c2 + S-c3 + index-subject normalisation, all landed
// and verified by the equivalence gate):
//   - plain-identifier subject (the S-c1 case);
//   - ok(cond) matches (hasRawCond): emitSubjectMatchWrappersHIR wraps the chain
//     in `if 1 { it = matched; <chain> }`, with no index-subject interaction, so
//     the InBounds side-table proof is unaffected;
//   - matchedIsEnum (enum-complement / payload-destructuring matches): the per-arm
//     binding type and the wildcard-else complement are computed in the SHARED
//     rewriteSubjectArm + resolveArmCond, which both emitters call, so the HIR
//     chain is byte-identical to the legacy IfExpression chain;
//   - subjName != "" (index-subject normalisation, D9 place-write): the H0 direct
//     path lowers a *shallow* clone of the SurfaceMatch (prepareSurfaceMatch), so
//     prep.origMatched is the SAME *IndexExpression the bounds analyzer proved
//     in-bounds. emitSubjectMatchWrappersHIR rewrites the read to a fresh
//     `base[__idx]` node and transfers the InBounds proof onto it (c.sem ==
//     prog.Sem == p.sem), so lowerSafeIndex keeps the provable-in-bounds fast
//     path and mir/d9_write_bce_test.go stays green.
//
// The gate is now fully open: every subject match that reaches here (type-
// destructuring and bare matches are handled earlier by S-a / S-b and never reach
// this point) is streamed to HIR. The equivalence gate remains the byte-equality
// backstop.
func (p *Parser) subjectMatchDirectHIR(prep *subjectMatchPrep) bool {
	if prep == nil {
		return false
	}
	return true
}

// desugarRangeCondition 將 match arm 中的 RangeExpression 條件 desugar 為布爾表達式。
// 有界（4 種）：
//
//	[a..b] → matched >= a && matched <= b
//	[a..b) → matched >= a && matched < b
//	(a..b] → matched > a && matched <= b
//	(a..b) → matched > a && matched < b
//
// 無上限（4 種，End=nil）：
//
//	[a..)  → matched >= a
//	[a..]  → matched >= a
//	(a..)  → matched > a
//	(a..]  → matched > a
//
// 無下限（4 種，Start=nil）：
//
//	[..b]  → matched <= b
//	[..b)  → matched < b
//	(..b]  → matched <= b
//	(..b)  → matched < b
//
// 完全無界（4 種，Start=nil 且 End=nil）：
//
//	[..]   → true (匹配所有值)
//	[..)   → true
//	(..]   → true
//	(..)   → true
func (p *Parser) desugarRangeCondition(tok lexer.Token, matched Expression, rng *RangeExpression) Expression {
	var leftOp string
	if rng.LeftInc {
		leftOp = ">="
	} else {
		leftOp = ">"
	}
	var rightOp string
	if rng.RightInc {
		rightOp = "<="
	} else {
		rightOp = "<"
	}

	if rng.Start != nil && rng.End != nil {
		leftCond := &InfixExpression{
			Token:    tok,
			Left:     matched,
			Operator: leftOp,
			Right:    rng.Start,
		}
		rightCond := &InfixExpression{
			Token:    tok,
			Left:     matched,
			Operator: rightOp,
			Right:    rng.End,
		}
		return &InfixExpression{
			Token:    tok,
			Left:     leftCond,
			Operator: "&&",
			Right:    rightCond,
		}
	}
	if rng.Start != nil {
		return &InfixExpression{
			Token:    tok,
			Left:     matched,
			Operator: leftOp,
			Right:    rng.Start,
		}
	}
	if rng.End != nil {
		return &InfixExpression{
			Token:    tok,
			Left:     matched,
			Operator: rightOp,
			Right:    rng.End,
		}
	}
	// 完全無界 [..], [..), (..], (..) — 永真，匹配所有值
	return &IntegerLiteral{Token: tok, Value: 1}
}

// bareModuleType reports whether t is an option of a bare (unqualified)
// non-builtin type name — the only shape a module-prefix rewrite can upgrade.
// Gate for the AST fallback below, so the FuncVarTypes hit path stays O(1) for
// the common `?i64` / `?str` cases.
func bareModuleType(t string) bool {
	if !ty.IsOptionRaw(t) {
		return false
	}
	inner := ty.StripOptionRaw(t)
	return inner != "" && !strings.Contains(inner, ".") && !isBuiltinTypeName(inner)
}

// typeQualifiedOver reports whether type a is the module-qualified form of
// type b (e.g. "tls.server-conn" over "server-conn" or "?tls.server-conn"
// over "?server-conn"), i.e. the same type with a module prefix that b lacks.
// Used to prefer the post-merge AST annotation over the parse-time semantic
// side table. Option and non-option forms are never interchangeable.
func typeQualifiedOver(a, b string) bool {
	if a == b || ty.IsOptionRaw(a) != ty.IsOptionRaw(b) {
		return false
	}
	ai, bi := a, b
	if ty.IsOptionRaw(a) {
		ai, bi = ty.StripOptionRaw(a), ty.StripOptionRaw(b)
	}
	if ai == bi || bi == "" {
		return false
	}
	return strings.HasSuffix(ai, "."+bi)
}

// buildItBinding creates `it = matched` LetStatement when matched is an Identifier.
// Returns nil if matched is not an Identifier.
//
// When the variable has a known parse-time type (in varDeclTypes), the binding
// is created normally. When the type is unknown at parse time (e.g. the variable
// was assigned from a generic method call whose return type is only resolved
// after monomorphization, like v = m.get('a') where get returns ?v), a fallback
// binding with Type = nil is created. The codegen determines the type from
// g.varTypes at generation time.
func (p *Parser) buildItBinding(tok lexer.Token, matched Expression) *LetStatement {
	// 識別符、索引與欄位讀取（如 `parts[i]`、`rec.i`）都可作為 option-match 主體：
	// 索引／欄位主體回傳的選項 rvalue 需綁定到 `it`，後續臂體 `s = it` 才能取到
	// payload。缺 DotExpression 這格時 `v = box.i: { ok -> it  -> -1 }` 的 ok 臂
	// 拿不到綁定，MIR 把 `it` 零填 ⇒ 恆得 0（test-std/src/index-out.no 的
	// `option 欄位直接指派值 → ok(42)`）。
	switch matched.(type) {
	case *Identifier, *IndexExpression, *DotExpression:
	default:
		return nil
	}
	// Create the binding regardless of whether the type is known at parse time.
	// When varDeclTypes doesn't have the variable, Type is left nil so codegen
	// can infer it from g.varTypes (e.g. %option for option-returning calls).
	return &LetStatement{
		Token:       tok,
		Name:        &Identifier{Token: tok, Value: "it"},
		Value:       matched,
		IsSynthetic: true,
	}
}

// isOKPathArmType reports whether an arm's computed type includes the ok
// variant — i.e. the arm body executes on the ok path where the element place
// exists. D9 place-write only rewrites `it = v` in such arms; nil/err arms
// have no element to write through.
func isOKPathArmType(t string) bool {
	switch t {
	case "ok", "ok_err", "ok_nil", "ok_err_nil":
		return true
	}
	return false
}

// itAssignParts recognises a user-written `it = v` binding in a match arm
// body. Two surface shapes reach lowering: a LetStatement (the common arm
// form — `it = 2` parses as a redeclaration) and an AssignExpression wrapped
// in an ExpressionStatement (when `it` is already declared in an enclosing
// scope). Compiler-generated bindings (IsSynthetic) are never rewritten.
func itAssignParts(s Statement) (Expression, bool) {
	switch n := s.(type) {
	case *LetStatement:
		if n.IsSynthetic || n.Name == nil || n.Name.Value != "it" || n.Value == nil {
			return nil, false
		}
		return n.Value, true
	case *ExpressionStatement:
		if as, ok := n.Expression.(*AssignExpression); ok && !as.IsSynthetic {
			if id, ok := as.Left.(*Identifier); ok && id.Value == "it" && as.Value != nil {
				return as.Value, true
			}
		}
	}
	return nil, false
}

// cloneIndexBase 淺拷貝索引基底的 AST 節點。
//
// place-write 把基底塞進寫回的 IndexExpression（`<base>[__idx] = it`），而原下標
// 節點仍留在樹上供讀取與診斷使用。共享同一指標會讓同一棵子樹被走訪兩次（H0
// 降糖、bounds 分析、fmt 都會踩到），故必須獨立一份。
func cloneIndexBase(e Expression) Expression {
	switch x := e.(type) {
	case *Identifier:
		if x == nil {
			return nil
		}
		c := *x
		return &c
	case *DotExpression:
		if x == nil {
			return nil
		}
		c := *x
		c.Receiver = cloneIndexBase(x.Receiver)
		return &c
	case *GroupedExpression:
		if x == nil {
			return nil
		}
		c := *x
		c.Expression = cloneIndexBase(x.Expression)
		return &c
	}
	return e
}

// rewriteItPlaceWrites rewrites user-written `it = v` bindings inside a
// place-match ok arm into a write-through sequence (D9):
//
//	it = v   ⇒   it = v
//	             a[__idx_L_C] = it
//
// The rebind comes FIRST and writes straight into the arm's own `it`: `it` is
// the element VALUE the rest of the arm reads, and it has to be a plain
// assignment (see the inline comment — a second `let it` shadows the arm's
// binding, and a __place temp is consumed by the store's option wrap when the
// container is a `[]?T`). The index store is marked IsSynthetic so the idxwrite
// validator does not reject the compiler's own output, and both the read
// (__match_subj) and this store index through the shared __idx_L_C temp, so a
// side-effecting index expression is evaluated exactly once.
//
// Nested matches — already lowered into RTBareMatch-flagged IfExpressions by
// the time this runs — are skipped: their `it` belongs to the inner match.
// User-written if/for blocks are descended into.
func (p *Parser) rewriteItPlaceWrites(body *BlockStatement, tok lexer.Token, baseLeft Expression, idxTempName, elemType string, used *bool, writeInBounds, strTxtBase bool) *BlockStatement {
	if body == nil || baseLeft == nil || idxTempName == "" {
		return body
	}
	stmts, changed := p.rewriteItPlaceWritesStmts(body.Statements, tok, baseLeft, idxTempName, elemType, used, writeInBounds, strTxtBase)
	if !changed {
		return body // nothing rewritten
	}
	nb := &BlockStatement{Token: body.Token, Statements: stmts, IsInline: body.IsInline}
	nb.TrailingComments = body.TrailingComments
	nb.ClosingBraceComment = body.ClosingBraceComment
	nb.RBrace = body.RBrace
	return nb
}

func (p *Parser) rewriteItPlaceWritesStmts(stmts []Statement, tok lexer.Token, baseLeft Expression, idxTempName, elemType string, used *bool, writeInBounds, strTxtBase bool) ([]Statement, bool) {
	changed := false
	out := make([]Statement, 0, len(stmts)+2)
	for _, s := range stmts {
		if val, ok := itAssignParts(s); ok {
			// str / txt 的元素位置不可寫：D9 place-match 是 `s[i] = v` 直寫被
			// idxwrite 禁止後剩下的唯一寫回路徑，但 str/txt 的基底是位元組
			// 緩衝，`it` 的靜態型別是 char，右值只要不是 char 就會被 MIR
			// 按位搬進 i8 槽（實測 `v str = 'b'` 寫入 0x01 tag 位元組）。
			// 既然語言層面已禁止 str/txt 下標寫，這條後門也必須在 checker
			// 之前的 lowering 階段明確攔下，給出可替換寫法的診斷。
			if strTxtBase {
				pos := s.Pos()
				p.saveErrorf("stridxwr", "line %d, column %d: cannot write through an index of a str or txt (place-match `s[i]: { ok -> it = v }` is not allowed); strings are immutable positions: append with `s.push(c)` / `s.push-str(t)`, overwrite bytes with `s.fill(b)`, replace the whole value with `s = ...` / concatenation, or build a `[]byte` and call `to-str()`", pos.Line, pos.Column)
				continue
			}
			// D11：`#{index-out=DEF}` 註解已移除，臂內 RHS 不再做「越界取 DEF」
			// 降糖（desugarIndexOutReads 已刪除）。newVal 直接取原值，後續的
			// __place_val_ 提升修復與寫回保持不變。
			newVal := val
			// D11: `it = <value match>`（例如 `ok -> it = a[9]: { ok(it1) -> it1
			// / -> 0 }`）不能把 SurfaceMatch 直接留在合成 AssignExpression 的
			// RHS 上。H0 在 expression 位置降糖这种值 match 时會產出 cond/then
			// 皆空的退化 KIf，導致整條 `it = …` 指派消失，隨後的寫回 store 仍
			// 讀到 match 之前綁定的原始元素值（用戶可見症狀：寫回靜默失效）。
			//
			// 改成已驗證可用的「提升」形狀：先用合成 LetStatement 求值
			// （`__place_val_L_C = <match>` 與源碼 `t = a[i]: { … }` 同構，
			// H0 會正確展開），再讓 `it` 從該暫存重綁。暫存名帶陳述座標，
			// 同一函式內多處 `it = <match>` 不會撞名；`__` 前綴只禁用於
			// 使用者源碼，編譯器合成名本就沿用 `__idx_` / `__match_subj_`。
			if _, isValueMatch := newVal.(*SurfaceMatch); isValueMatch {
				pos := s.Pos()
				tmpName := fmt.Sprintf("__place_val_%d_%d", pos.Line, pos.Column)
				out = append(out, &LetStatement{
					Token:       tok,
					Name:        &Identifier{Token: tok, Value: tmpName},
					Value:       newVal,
					IsSynthetic: true,
				})
				newVal = &Identifier{Token: tok, Value: tmpName}
			}
			writeIndex := &IndexExpression{
				Token: tok,
				Left:  cloneIndexBase(baseLeft),
				Index: &Identifier{Token: tok, Value: idxTempName},
			}
			if writeInBounds {
				p.sem.SetIndexInBounds(writeIndex, true)
			}
			out = append(out,
				// Rebind `it` FIRST, with a plain assignment — never a second
				// `let it = ...`, and never through a separate __place temp.
				//
				// `let it = ...` declares a NEW local `it` for the whole
				// enclosing block, so every read of `it` in the arm — including
				// the RHS of this very statement — resolved to that fresh,
				// still-unassigned slot. `ok -> it = it + 'x'` therefore read
				// `it` as the empty string (and `it = it + 1` as 0), while a
				// read AFTER the write looked right, which is what hid it. The
				// iteration form (`x <- a: { x: { ok -> it = it + 'x' } }`) never
				// had the bug: it goes through mir/elemplace.go, where the arm's
				// `it` aliases the element place instead of being re-declared.
				//
				// The temp is gone for a reason of its own. The store below has
				// to WRAP the value into the element when the container is a
				// `[]?T` (`a[__idx] = ok(<value>)`), and a wrap TAKES OWNERSHIP
				// of its operand. With `__place = v; a[__idx] = __place;
				// it = __place` the wrap consumed __place and the rebind then
				// read it back after the move — a use-after-free that showed up
				// as `signal: trace/BPT trap` (double free) on
				// `[]?str` + `ok -> it = it + '-'`. Writing through `it`
				// instead means the store reads a local that is still live
				// afterwards, which is the shape the move analysis already
				// handles (it promotes the wrap to a clone).
				&ExpressionStatement{Token: tok, Expression: &AssignExpression{
					Token:       tok,
					Left:        &Identifier{Token: tok, Value: "it"},
					Value:       newVal,
					IsSynthetic: true,
				}},
				&ExpressionStatement{Token: tok, Expression: &AssignExpression{
					Token:       tok,
					Left:        writeIndex,
					Value:       &Identifier{Token: tok, Value: "it"},
					IsSynthetic: true,
				}},
			)
			*used = true
			changed = true
			continue
		}
		// 下降：使用者寫的區塊 / if / for 裡可能也有 `it = v`（指的是本層 it）。
		// 已降糖的巢狀 match（RTBareMatch 旗標）整棵跳過——它的 it 屬於內層。
		switch n := s.(type) {
		case *BlockStatement:
			if ns, ch := p.rewriteItPlaceWritesStmts(n.Statements, tok, baseLeft, idxTempName, elemType, used, writeInBounds, strTxtBase); ch {
				n.Statements = ns
				changed = true
			}
		case *ExpressionStatement:
			if ie, ok := n.Expression.(*IfExpression); ok && !p.fmtTrivia.HasRTFlag(ie, RTBareMatch) {
				if ie.Consequence != nil {
					if ns, ch := p.rewriteItPlaceWritesStmts(ie.Consequence.Statements, tok, baseLeft, idxTempName, elemType, used, writeInBounds, strTxtBase); ch {
						ie.Consequence.Statements = ns
						changed = true
					}
				}
				if ie.Alternative != nil {
					if ns, ch := p.rewriteItPlaceWritesStmts(ie.Alternative.Statements, tok, baseLeft, idxTempName, elemType, used, writeInBounds, strTxtBase); ch {
						ie.Alternative.Statements = ns
						changed = true
					}
				}
			}
		case *ForStatement:
			if n.Body != nil {
				if ns, ch := p.rewriteItPlaceWritesStmts(n.Body.Statements, tok, baseLeft, idxTempName, elemType, used, writeInBounds, strTxtBase); ch {
					n.Body.Statements = ns
					changed = true
				}
			}
		}
		out = append(out, s)
	}
	return out, changed
}

// unionElemType 從聯合型別字串中提取 payload（非 err/nil）型別。
// "?i64" → "i64"；"i64 | err" → "i64"；"i64 | err | nil" → "i64"。
// 若無法唯一確定（如多個非變體型別）則回傳空字串。
func unionElemType(t string) string {
	if t == "" {
		return ""
	}
	if ty.IsOptionRaw(t) {
		return ty.StripOptionRaw(t)
	}
	parts := strings.Split(t, "|")
	var elem []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "err" || p == "nil" {
			continue
		}
		elem = append(elem, p)
	}
	if len(elem) == 1 {
		return elem[0]
	}
	return ""
}

// enumVariantsOf 查詢枚舉變體名列表。模組前綴化只改寫 AST 型別名，
// 解析期的 EnumVariants 仍以裸名登記，因此精確鍵落空時再去掉模組前綴。
func (p *Parser) enumVariantsOf(enumType string) ([]string, bool) {
	if p.sem == nil || enumType == "" {
		return nil, false
	}
	if vs, ok := p.sem.EnumVariantsOf(enumType); ok {
		return vs, true
	}
	if idx := strings.LastIndex(enumType, "."); idx > 0 {
		return p.sem.EnumVariantsOf(enumType[idx+1:])
	}
	return nil, false
}

// enumVariantPayload 查詢枚舉變體的載荷型別，回傳 "" 表示單元變體或不存在。
// 同時嘗試原樣鍵與去模組前綴的裸名鍵（解析期以裸名登記，模組前綴化後可能不一致）。
func (p *Parser) enumVariantPayload(enumType, variant string) string {
	if p.sem == nil || enumType == "" {
		return ""
	}
	if pt, ok := p.sem.EnumVariantPayloadOf(enumType, variant); ok {
		return pt
	}
	if idx := strings.LastIndex(enumType, "."); idx > 0 {
		if pt, ok := p.sem.EnumVariantPayloadOf(enumType[idx+1:], variant); ok {
			return pt
		}
	}
	return ""
}

// enumVariantFieldTypes 查詢枚舉變體的載荷欄位型別列表（單元變體回傳 nil）。
// 同時嘗試原樣鍵與去模組前綴的裸名鍵。
func (p *Parser) enumVariantFieldTypes(enumType, variant string) []string {
	if p.sem == nil || enumType == "" {
		return nil
	}
	if fs := p.sem.EnumVariantFieldsOf(enumType, variant); len(fs) > 0 {
		return fs
	}
	if idx := strings.LastIndex(enumType, "."); idx > 0 {
		if fs := p.sem.EnumVariantFieldsOf(enumType[idx+1:], variant); len(fs) > 0 {
			return fs
		}
	}
	return nil
}

// isSentinelArmType reports whether armType denotes only the nil/err variants
// (no payload), e.g. "nil", "err", or "err | nil". For these arms `it` is a
// placeholder and must never trigger the struct-deref codegen path
// (stmt.go:6339), which would load the option's data field unconditionally —
// including when the option is nil/err (data == 0 → null deref → segfault).
func isSentinelArmType(armType string) bool {
	if armType == "" {
		return false
	}
	// "else" denotes the complement of ok (i.e., err | nil) — both are
	// sentinels with no payload, so it must be treated as sentinel.
	if strings.TrimSpace(armType) == "else" {
		return true
	}
	for _, part := range ty.UnionMembersOrSelfRaw(armType) {
		part = strings.TrimSpace(part)
		if part == "err" || part == "nil" || part == "" {
			continue
		}
		return false
	}
	return true
}

// buildItBindingForArm creates `it = matched` LetStatement with the correct type
// for the specific match arm. For option types (e.g., ?i64):
//
//	err arm -> it: err (variant type)
//	nil arm -> it: nil (variant type)
//	ok arm  -> it: elemType (e.g., i64 for ?i64)
//
// 型別資訊取自 sm 的解析期快照（MatchedVarType/IsEnumType）。
func (p *Parser) buildItBindingForArm(tok lexer.Token, matched Expression, armType string, elemType string, matchedVarType string, isEnumType bool, name string) *LetStatement {
	if name == "" {
		name = "it"
	}
	_, ok := matched.(*Identifier)
	if !ok {
		return nil
	}
	t := matchedVarType

	// When matchedVarType is unknown at parse time (e.g., variable assigned from
	// a method call whose return type is resolved later), we still need to create
	// `it` bindings for err and nil arms so the codegen can unwrap the error
	// message at runtime. Without this, the err arm body (e.g. `content = err(it)`)
	// would reference `it` from the ok arm's collectVarDecls, causing a type
	// mismatch (e.g., %vec instead of %str-long).
	// For ok arms (armType "ok", "else", "ok_err", etc.) with unknown type,
	// return nil so the caller falls back to the shared `it` binding (safe,
	// because the option is non-nil in ok arms, so the struct-deref is guarded
	// by the live variant).
	if t == "" {
		switch armType {
		case "err":
			return &LetStatement{
				Token:        tok,
				Name:         &Identifier{Token: tok, Value: name},
				Value:        matched,
				Type:         &NamedType{Value: "err"},
				IsSynthetic:  true,
				IsArmBinding: true,
			}
		case "nil":
			return &LetStatement{
				Token:        tok,
				Name:         &Identifier{Token: tok, Value: name},
				Value:        matched,
				Type:         &NamedType{Value: "nil"},
				IsSynthetic:  true,
				IsArmBinding: true,
			}
		default:
			return nil
		}
	}

	var typeStr string
	if ty.IsOptionRaw(t) && elemType != "" {
		// Option type: map armType to specific type string
		switch armType {
		case "err":
			typeStr = "err"
		case "nil":
			typeStr = "nil"
		case "ok":
			typeStr = elemType
		case "else":
			typeStr = "err | nil"
		case "ok_err", "ok_nil", "ok_err_nil":
			// For codegen, `it` in ok-containing arms is the payload type.
			// The union type (e.g. "file | nil") is only meaningful for the
			// type checker; using it in codegen causes method dispatch to
			// generate invalid function names with `|` characters.
			typeStr = elemType
		default:
			return nil
		}
	} else if !isEnumType && elemType != "" && (strings.Contains(t, "err") || strings.Contains(t, "nil")) {
		// 結果聯合型別（如 i64 | err / i64 | err | nil）：按 armType 收窄 it。
		// 與 ?X 選項型別類似，但變體為 err/nil（而非 ok/err/nil）。
		var remaining []string
		for _, v := range []string{"err", "nil"} {
			if strings.Contains(t, v) {
				remaining = append(remaining, v)
			}
		}
		remStr := strings.Join(remaining, " | ")
		switch armType {
		case "err":
			typeStr = "err"
		case "nil":
			typeStr = "nil"
		case "ok":
			typeStr = elemType
		case "else":
			typeStr = remStr
		case "ok_err", "ok_nil", "ok_err_nil":
			// For codegen, `it` in ok-containing arms is the payload type.
			typeStr = elemType
		default:
			return nil
		}
	} else if isEnumType {
		// Enum type: armType is the variant name or union expression (e.g., "status1" or "status2 | status3")
		typeStr = armType
	} else {
		return nil
	}

	return &LetStatement{
		Token:        tok,
		Name:         &Identifier{Token: tok, Value: name},
		Value:        matched,
		Type:         &NamedType{Value: typeStr},
		IsSynthetic:  true,
		IsArmBinding: true,
	}
}

// prependStatusAliasBinding 為 select 通道臂第二層的 ok 臂補上 `i <elem> = it`：
// i 是外層的接收變數（MatchArm.StatusAlias）。`it` 由緊接的 armIt prepend 放在
// 它前面，因此使用者在 ok 臂裡寫 `it` 或 `i` 都拿得到收到的值。型別直接寫在
// 合成 let 上（不污染 sem 的變數型別表）。
func (p *Parser) prependStatusAliasBinding(arm *MatchArm, tok lexer.Token, elemType string) {
	name := arm.StatusAlias
	if name == "" || elemType == "" {
		return
	}
	alias := &LetStatement{
		Token:        tok,
		Name:         &Identifier{Token: tok, Value: name},
		Type:         buildType(elemType, tok),
		Value:        &Identifier{Token: tok, Value: "it"},
		IsSynthetic:  true,
		IsArmBinding: true,
	}
	arm.Body = p.prependStmt(arm.Body, alias)
}

// namedItBinding 把共享的 `it = matched` 綁定改名為 `name = matched`
// （析構綁定 `ok(v) -> ...` 用）。name 為空或 "it" 時直接回傳原節點。
func (p *Parser) namedItBinding(it *LetStatement, name string) *LetStatement {
	if it == nil || name == "" || name == "it" {
		return it
	}
	nb := *it
	nb.Name = &Identifier{Token: it.Token, Value: name}
	nb.IsArmBinding = true
	return &nb
}

// prependStmt prepends a statement to a BlockStatement, returning a new BlockStatement.
func (p *Parser) prependStmt(body *BlockStatement, stmt Statement) *BlockStatement {
	if body == nil {
		return &BlockStatement{Statements: []Statement{stmt}}
	}
	stmts := make([]Statement, 0, len(body.Statements)+1)
	stmts = append(stmts, stmt)
	stmts = append(stmts, body.Statements...)
	nb := &BlockStatement{Token: body.Token, Statements: stmts, IsInline: body.IsInline}
	// Preserve the original body block's comments when the desugar injects an
	// `it` binding. The arm-body block is REPLACED by nb, so without this the
	// comments that live inside the block (trailing comments before `}`, the
	// closing-brace comment and the `{`-line comment) are silently dropped.
	// Symptom: option-match arms such as `ok -> { s ; tail }` lost `; tail` on
	// format (notools/nonpm tests). Bare-match arms never call prependStmt,
	// which is why only `v: { ok -> { ... } }` regressed.
	nb.TrailingComments = body.TrailingComments
	nb.ClosingBraceComment = body.ClosingBraceComment
	nb.RBrace = body.RBrace
	if obc := p.fmtTrivia.OpeningBraceCommentOf(body); obc != nil {
		p.fmtTrivia.SetOpeningBraceComment(nb, obc)
	}
	// 保留原 body 區塊的 #{overflow=...} 等註解：裸配對臂的溢出模式掛在
	// bodyBlock 上，desugar 插入 `it` 綁定時若丟棄註解，generateIfExpression
	// 便無法從 Consequence/Alternative 區塊讀到模式，導致臂體條件內的整數
	// 運算（如 `n >= 0 - 128` 的 `0 - 128`）退回預設 option 模式。
	if an := p.sem.AnnotationsOf(body); len(an) > 0 {
		p.sem.SetRawAnnotations(nb, an)
	}
	return nb
}

// SplitIndexReceiverChain 拆解「以安全索引為接收者的方法／欄位呼叫鏈」：
//
//	.names[i].to-lower()   → root = .names[i]
//	a[i].f().g(x)          → root = a[i]
//	obj.f[i].field         → root = obj.f[i]
//
// 回傳鏈根的 *IndexExpression 與一個「把鏈根換成別的表達式」的重建函式。
// 重建一律複製節點、共享未變子樹（H0 直出不得改寫使用者 AST）。
// 非此形狀回傳 (nil, nil)；鏈根恰好就是 e 本身時回傳 identity 重建。
//
// 關鍵：只沿 CallExpression.Function / DotExpression.Receiver 下探，**不**進入
// Arguments —— `f(a[i])` 的索引是呼叫引數，不是接收者，不能當成 `?=` 的傳播點。
// checker 亦以此函式判定 `?=` RHS 鏈根的裸索引已被顯式消費（idxbruse 豁免）。
func SplitIndexReceiverChain(e Expression) (*IndexExpression, func(Expression) Expression) {
	switch v := e.(type) {
	case *IndexExpression:
		return v, func(r Expression) Expression { return r }
	case *DotExpression:
		if v.Receiver == nil {
			return nil, nil
		}
		root, rebuild := SplitIndexReceiverChain(v.Receiver)
		if root == nil {
			return nil, nil
		}
		return root, func(r Expression) Expression {
			nd := *v
			nd.Receiver = rebuild(r)
			return &nd
		}
	case *CallExpression:
		if v.Function == nil {
			return nil, nil
		}
		root, rebuild := SplitIndexReceiverChain(v.Function)
		if root == nil {
			return nil, nil
		}
		return root, func(r Expression) Expression {
			nc := *v
			nc.Function = rebuild(r)
			return &nc
		}
	}
	return nil, nil
}

// lowerUnwrapAssign desugars `v ?= expr` into a match/if chain:
//
//	__unwrap_N = expr
//	__unwrap_N: {
//	    nil || err -> {
//	        result = __unwrap_N
//	        return
//	    }
//	    -> v = it
//	}
//
// The result param name is found from the current function definition's Results.
// If no option-typed result param is found, the desugar produces a parse error
// (the checker will report it).
// seedUnwrapIndexBaseTypes 在**單條 `?=` 降糖期間**為基底是純別名的安全索引補上
// 容器型別，回傳還原函式（nil 表示無需補）。
//
// r47：`ct = num`（num 為 str 參數）的型別未進 idxLocalTypes（2c 只收位置型容器，
// 避免把 str 別名註冊成全域安全索引基底而改動 `c = code-str[i]` 的既有行為），
// 也未進 sem.VarTypes（parse 期純別名只登記純量）。深層嵌套塊內 `ci3 ?= ct[t]`
// 的 indexBaseContainerRaw 查不到 ct ⇒ __unwrap_N 無型別 ⇒ ci3 退化為 void ⇒
// 後續 `ci3.to-i64()` 報 unknown callee / LLVM void。
//
// 由 astLocalVarType 回放「參數 / 顯式標註 / 已知呼叫回傳 / 純識別符別名鏈」補出
// ct 的 str，且只寫入本次 lowerer 自己的 idxLocalTypes 副本（H0 共用 c.sem.IdxLocalTypes，
// 直接改會污染整次編譯）；降糖結束即還原，不影響 `=` 索引與其他陳述。
func (l *lowerer) seedUnwrapIndexBaseTypes(uas *UnwrapAssignStatement) func() {
	if uas == nil || l.p == nil || l.curFuncName == "" {
		return nil
	}
	idx, ok := unwrapLowerExpr(uas.Value).(*IndexExpression)
	if !ok || idx.Left == nil {
		return nil
	}
	id, ok := idx.Left.(*Identifier)
	if !ok || id.Value == "" {
		return nil
	}
	fname := l.curFuncName
	if _, exists := l.p.idxLocalTypes[fname][id.Value]; exists {
		return nil
	}
	t := l.p.astLocalVarType(fname, id.Value)
	if t == "" {
		return nil
	}
	raw := ty.StripOptionRaw(t)
	if IsMapTypeString(raw) || containerElemType(raw) == "" {
		return nil
	}
	saved := l.p.idxLocalTypes
	updated := make(map[string]map[string]*ty.Type, len(saved)+1)
	for k, v := range saved {
		updated[k] = v
	}
	inner := make(map[string]*ty.Type, len(saved[fname])+1)
	for k, v := range saved[fname] {
		inner[k] = v
	}
	inner[id.Value] = tyPool.Parse(raw)
	updated[fname] = inner
	l.p.idxLocalTypes = updated
	return func() { l.p.idxLocalTypes = saved }
}

func (l *lowerer) lowerUnwrapAssign(uas *UnwrapAssignStatement) Statement {
	tok := uas.Token
	if restore := l.seedUnwrapIndexBaseTypes(uas); restore != nil {
		defer restore()
	}

	// ok 臂要寫給 LHS 的值。一般情形是解箱後的 `it`；當 RHS 是「以安全索引
	// 為接收者的方法鏈」（如 `h ?= .names[i].to-lower()`）時改成 `it.to-lower()`
	// —— option 由鏈根索引產生，方法只作用在解箱後的值上。
	itIdent := &Identifier{Token: tok, Value: "it"}
	okValue := Expression(itIdent)
	// 鏈式 RHS 的最外層回傳型別（可能不同於鏈根元素型別，例如
	// `h ?= .names[i].len()` 的 elem=str / result=i64）。空值代表沿用 elemType。
	var lhsTypeOverride string

	// `.field[i]` 的基底解析（indexBaseContainerRaw → indexBaseReceiverType →
	// resolveReceiverType）要靠 `Parser.methodStructStack` 把隱含的 `self`
	// 解成 struct 名。解析期由 decl.go 在 parseFunctionBody 前後 push/pop，
	// 而 lowering / H0 走查發生在 parse **之後**，那時棧早已清空。
	//
	// `?=` 的**兩側**都可能是結構欄位下標：寫側目標 `a[i] ?= v` 的
	// uas.Target，以及讀側 RHS `v ?= self.f[i]`。故補推必須覆蓋整次降糖，
	// 不能只放在寫側分支裡。補推層級維持「單一 `?=` 呼叫」：若改成在走查
	// 進入 FunctionDefinition 時就 push，會改變所有 `.field` 接收者解析的既有
	// 結果，使 BuildSemViews 的重建路徑（不走走查、只回放事實）與 fresh parse
	// 分叉，semviews_test.go 的 TestBuildSemViewsMatchesFreshParse 會在
	// std/bigint.no 上報 `?bigint||-` vs `||-`。此處進來就 push、函式返回前
	// pop（defer），影響面僅限本次 `?=` 降糖。與 tohir.go:1493 同口徑：
	// H0 直出由 scratchParser 以 c.curSelfType 補齊，這裡 savedLen != 0 時
	// 不重複推。
	if savedLen := len(l.p.methodStructStack); savedLen == 0 {
		if st := functionSelfType(l.curFuncDef); st != "" {
			l.p.methodStructStack = append(l.p.methodStructStack, st)
			defer func() { l.p.methodStructStack = l.p.methodStructStack[:savedLen] }()
		}
	}

	if os.Getenv("NOLANG_DEBUG_IT") != "" {
		nm := ""
		if uas.Name != nil {
			nm = uas.Name.Value
		}
		fmt.Fprintf(os.Stderr, "[debug-it] lowerUnwrapAssign: name=%q line=%d curFunc=%q\n", nm, tok.Line, l.curFuncName)
	}

	// 值位 match 的 `?=` 在 resultName 算出後短路（見下方），嵌套 SurfaceMatch
	// 的 walk 推遲到短路之後 —— 短路一旦成立就不再需要展開右值，而 walk 必須在
	// rhs 被真正使用（guards / tmpAssign）之前跑完。

	// Find the option-typed result param name from the current function def.
	// H0 直出（lowerUnwrapAssignToHIR）透過 resultNameOverride 傳入（funcLike
	// 已從 sig.Results 提取），此處僅在 walk 路徑（curFuncDef 可用）時探測。
	resultName := l.resultNameOverride
	if resultName == "" && l.curFuncDef != nil {
		for _, res := range l.curFuncDef.Results {
			if res.Type != nil {
				ts := typeString(res.Type)
				if ty.IsOptionRaw(ts) {
					resultName = res.Name
					break
				}
			}
		}
	}
	// 最近的塊 match 永遠捕捉：即使所在函式本身有 ?T 結果參數，也改用
	// 合成 subject 作為上拋目標（塊 match 語意 #4）。
	if l.blockMatchSubject != "" {
		resultName = l.blockMatchSubject
	}

	// --- 值位 match 的 `?=`：`v ?= subj: { … }` ---
	//
	// RHS 是**值位 match**：它的臂自己就處理了 nil/err（`-> 0` 兜底），整體產出
	// 裸 `T`，`?=` 因此在右側找不到可解包的 option。此時 `?=` 的語意只剩「把
	// match 的結果當 option 值重新賦給目標」——目標維持 option 型別 `?T`，賦值點
	// 做隱式 `ok()` 包裝：
	//
	//	flags-hi ?= data[2]: { ok -> it  -> 0 }
	//	; 等價於
	//	flags-hi ?byte = data[2]: { ok -> it  -> 0 }
	//
	// 不短路的話，下面會把裸 `T` 當 `?T` 去解包：合成的 `__unwrap_N` 沒有型別
	// 標註 ⇒ MIR 取不到 option payload ⇒ 目標恆 undef/0（std/net/dns.no 的
	// `flags-hi` 實測恆 0，rcode 判定因此全走錯分支）。
	//
	// T 取 match 主語的 option payload（`data[i]` → 元素型別、`o ?T` → T）。
	// 推不出時不登記型別、仍退回普通 let（目標得裸 T）——那至少是 match 的真實
	// 結果，不會像解包路徑讀出垃圾值。
	if sm, ok := unwrapLowerExpr(uas.Value).(*SurfaceMatch); ok && uas.Name != nil && uas.Target == nil {
		let := &LetStatement{Token: tok, Name: uas.Name, Value: uas.Value}
		// 結果參數本身已是 `?T`：不改寫它的型別，賦值照既有 LetStatement 路徑。
		if uas.Name.Value != resultName {
			if inner := l.p.optionSubjectElemType(l.curFuncName, sm.Matched); inner != "" {
				l.synthesizeNullableType(let, inner)
			}
		}
		return let
	}

	// First, walk into the Value expression to lower any nested SurfaceMatch.
	l.walk(reflect.ValueOf(&uas.Value))

	// --- D9 寫入側 ?=：`a[i] ?= v` ---
	// 寫入目標為安全索引時，option 性來自「下標讀取」（a[i] 越界回傳 nil），
	// **不是**右側值 v。現有 generic 檢查（`rhsDefinitelyNonOption(uas.Value)`
	// 會把字面量 v 當非 option 報錯）在此是錯的，必須走專用分支：構造安全索引
	// match，ok 臂把 v 經 place 寫回元素位置、nil/err 臂向上傳播錯誤。
	// 僅當目標是「安全索引基底」（直接 arr/vec/slice 變數）時接管；struct-field
	// 基底 / map / 未知型別落在 wave 1 豁免區，交回既有 ?= 路徑（其報錯會在 P2
	// idxwrite 啟用後被更精確的寫入側指引取代）。
	// map 基底必须在 isSafeIndexBase 之前拦下（D9 §12.2.1）：map 的写是 put，
	// 任何键恒有定义，没有可传播的 nil；而 ?= 的 ok 臂是「读出 a[i] 再写回元素
	// **位置**」，map 读出的 ?V 只是 get 的 out-param 副本，写回它不会回到 map。
	// 放任它落到 isSafeIndexBase 分支（containerElemType 把 [str]i64 当数组，
	// 故该分支确实会命中），降糖出的控制流会让同一张 map 在多条路径上各 drop
	// 一次 —— pristine HEAD 是编译期 `lencap struct: len/cap unsupported on
	// struct hashmap-str-i64`；MIR 补上 map 下标降糖后变成**编译成功、运行期
	// SIGBUS** 的三重 free。故此处必须是硬错误。
	if uas.Name == nil {
		// 寫入側 `?=`：methodStructStack 已在函式開頭補推（見上），此處直接
		// 用 isSafeIndexBase / mapIndexBaseType 判定 `.field[i]` 基底。
		if idx, ok := uas.Target.(*IndexExpression); ok {
			if mt := l.p.mapIndexBaseType(idx); mt != "" {
				l.p.saveErrorf("pvma2wsn", "line %d, column %d: `?=` on a map subscript is not supported (base type `%s`); write `%s = v` directly — a map key has no out-of-range case, so the write is a put and cannot fail",
					tok.Line, tok.Column, mt, exprToString(uas.Target))
				return nil
			}
			if l.p.isSafeIndexBase(idx) {
				return l.lowerUnwrapAssignToIndex(uas, idx, resultName)
			}
		}
	}

	// --- 複合 / 非 option ?= 檢查與 option 運算元守衛注入 ---
	// 解析期能確定的「明確非 option」右側（字面量、已知非 option 區域變數）直接使用
	// ?= 無意義，報錯提示改用 `=`。其餘（呼叫回傳型別、未知型別變數）在解析期尚不可判
	// 定，交由檢查器處理，避免誤報（見 v ?= bar() 之類的 option 回傳呼叫）。
	// 若右側含 option 運算元（如 a ?= b + c + d、a ?= f(b + c)），為每個 option 運算元
	// 綁定臨時變數並注入傳播守衛（nil/err → result = __opt_N; return）。
	var guards []Statement
	rhs := uas.Value
	if resultName != "" {
		if l.rhsDefinitelyNonOption(uas.Value) {
			if uas.IsBare() {
				l.p.saveErrorf("5l952ztl", "line %d, column %d: `?=` RHS `%s` is not an option — remove `?=` and write the expression on its own",
					tok.Line, tok.Column, exprToString(uas.Value))
			} else {
				l.p.saveErrorf("5l952ztl", "line %d, column %d: `?=` RHS `%s` is not an option — use `=` instead",
					tok.Line, tok.Column, uas.String())
			}
			return nil
		}
		// `h ?= .names[i].to-lower()`：option 來自**鏈根的安全索引**，不是最外層
		// 呼叫的回傳值。把 RHS 換成鏈根索引，讓下面 `case *IndexExpression`
		// 正確標註 __unwrap_N 為 `?elem`；ok 臂再把 `it` 放回鏈根呼叫方法。
		// 這樣寫法與 `h = .names[i]: { ok -> it.to-lower() -> '' }` 等價，但
		// 由 `?=` 一肩上拋 nil/err，不需額外宣告 `h str = ''`。
		if root, rebuild := SplitIndexReceiverChain(uas.Value); root != nil {
			rhs = root
			okValue = rebuild(itIdent)
			if call, ok := uas.Value.(*CallExpression); ok {
				// `x ?= s[0].to-i64()`：降糖後 ok 臂是 `it.to-i64()`，
				// resolveReceiverType(it) 查不到接收者型別，須由鏈根索引的
				// 元素型別提供（char）。另須用 returnTypeFromCallExpr 而非
				// inferTypeFromCallExpr：後者會把 plain i64 濾成 ""，令 x
				// 退回鏈根元素型別 char（r45：結果槽仍是 char、print 出 'b'）。
				recv := ""
				if dot, ok := call.Function.(*DotExpression); ok {
					if _, isRoot := dot.Receiver.(*IndexExpression); isRoot {
						if elem := l.p.inferIndexElemType(root); elem != "" {
							recv = ty.StripOptionRaw(elem)
						}
					}
				}
				if t := l.p.returnTypeFromCallExprWithReceiver(call, recv); t != "" {
					lhsTypeOverride = ty.StripOptionRaw(t)
				}
			} else if t := l.chainOuterType(uas.Value); t != "" {
				// 純字段鏈（`.nodes[i].first`）：最外層是 DotExpression，
				// 需要取該字段的宣告型別；否則 LHS 會拿到鏈根的
				// 元素型別（整個 struct），下游把它當純量用會炸。
				lhsTypeOverride = t
			}
		} else {
			rhs = l.guardOptionOperands(uas.Value, &guards, resultName, tok)
		}
	}

	// Create a unique temporary variable name for the option value.
	tmpName := fmt.Sprintf("__unwrap_%d", tok.Line)
	if l.unwrapTmpOverride != "" {
		tmpName = l.unwrapTmpOverride
	}
	tmpIdent := &Identifier{Token: tok, Value: tmpName}

	// Infer the type of the temp variable from the RHS expression.
	// This allows buildMatchDesugar to resolve elemType for `it` bindings.
	savedFuncName2 := l.p.curFuncName
	l.p.curFuncName = l.curFuncName
	if call, ok := rhs.(*CallExpression); ok {
		if inferred := l.p.inferTypeFromCallExpr(call); inferred != "" {
			l.p.setVarType(tmpName, inferred)
		}
	}
	l.p.curFuncName = savedFuncName2

	// 對於算術 RHS（如 `a ?= b - c`），?= 需要 option 接收端才能傳播溢出錯誤。
	// 將暫存變數標註為 ?i64：overflow 預設回傳的 option 內部資料一律為 i64
	//（窄型別已 zext / 符號擴展至 i64），故 option 結構 %option 與內部型別無關。
	// 必須在 LetStatement 上顯式掛 NullableType 節點，否則 checker 會從 RHS
	//（未標註減法預設 wrap）推斷成純 i64，導致後續 `r = __unwrap_N` 報
	// i64 -> ?i64 型別錯誤。
	var tmpType Type
	var elemType string // 安全索引的元素型別（v[i] 的 i）；用於標註 LHS 區域變數型別
	switch v := rhs.(type) {
	case *InfixExpression:
		// 算術 ?= 的 option payload 型別跟隨運算元：整數運算（溢位檢查）
		// 的 payload 是 i64，浮點運算（非有限檢查）的 payload 是 f64/f32。
		// 舊版一律寫死 ?i64，f64 算術會被 fptosi 成整數再做 smul.with.overflow，
		// 再把整數結果 12 塞進 %option 的 i64 payload，prop 到 ?f64 結果參數時
		// 被當成 double 位模式 0xC ⇒ 6e-323（`t ?= a * b`，a=3.0 b=4.0）。
		// 直接 `q ?f64 = a * b` 走 typed binding 路徑正確（fmul + nan check），
		// 這裡對齊同一套浮點型別推斷（floatOperandType）。
		arithElem := l.infixOptionElemType(v)
		l.p.setVarType(tmpName, "?"+arithElem)
		tmpType = &NullableType{
			Token: tok,
			Type:  &NamedType{Token: tok, Value: arithElem},
		}
		// 解箱後內部值型別：整數 overflow 的 payload 一律 i64（窄型別已
		// zext / 符號擴展至 i64）；浮點非有限檢查的 payload 是 f64/f32。
		// 標註 LHS 區域變數型別，避免 codegen 退回被全域 VarTypes 同名污染
		//（std 常見 a:str → %str-long）→ `%a.val defined with type '%str-long'
		// but expected '<elem>'（見 q_probe_c / q_probe_ab A）。
		elemType = arithElem
		if uas.Name != nil && uas.Name.Value != resultName {
			l.p.sem.SetFuncVarType(l.curFuncName, uas.Name.Value, arithElem)
		}
	case *CallExpression:
		// 函式呼叫 RHS（如 a ?= f(n)）：從呼叫回傳型別推導解箱後內部值型別，
		// 標註 LHS 區域變數，避免 codegen 退回被全域 VarTypes 同名污染（std
		// 常見 a:str → %str-long）的型別 → `%a.val defined with type '%str-long'
		// but expected 'i64'（見 q_probe_ab A）。LHS 為結果參數時不標註（結果
		// 參數本身已是 ?T，走既有 wrap 路徑，保持 res ?= f(21) 既有行為）。
		if inferred := l.p.inferTypeFromCallExpr(v); inferred != "" {
			inner := ty.StripOptionRaw(inferred)
			elemType = inner
			l.p.setVarType(tmpName, inferred)
			// 必須同時在 LetStatement 上掛 NullableType 節點：H0 直出（tohir.go
			// 的 lowerUnwrapAssignToHIR）只從 s.Type 取型別 ID，讀不到 FuncVarTypes。
			// 漏設時 `let __unwrap_N` 的 HIR Type=0（無型別），MIR 取不到 ?T 的
			// payload ⇒ ok 臂 `let it = __unwrap_N` 無值 ⇒ 目標變數恆 undef
			//（fs.no 的 `size ?= fs.fstat-size(.fd)` 即為 CallExpression 分支）。
			// Infix / Index 兩分支早已如此，此處為對齊補齊。
			if ty.IsOptionRaw(inferred) {
				tmpType = &NullableType{
					Token: tok,
					Type:  &NamedType{Token: tok, Value: inner},
				}
			}
			if uas.Name != nil && uas.Name.Value != resultName {
				l.p.sem.SetFuncVarType(l.curFuncName, uas.Name.Value, inner)
			}
		}
	case *IndexExpression:
		// 安全索引：`v[i]` 越界回傳 err（D11 起 nil 只代表值確實不存在）；
		// `?=` 解箱並向上傳播。基底可以是直接變數（`a[i]`）或結構欄位下標
		// （`.field[i]` / `obj.field[i]` / `a[i].f[j]`）——兩者都由
		// indexBaseContainerRaw 統一判定，且 codegen / MIR 的安全索引降糖
		// 早已涵蓋 DotExpression 基底（isSafeIndexBase 對它回傳 true）。
		// 舊版在此以 `v.Left.(*Identifier)` 硬擋結構欄位（gcvwum3g），
		// 與其餘索引語意不一致，D11 後移除：讀側 `v ?= .field[i]` 與寫側
		// `.field[i] ?= v` 現在共用同一套基底解析。
		// 推斷元素型別以便讓 match desugar 的 it 綁定拿到正確型別。
		if elem := l.p.inferIndexElemType(v); elem != "" {
			// `[N]?T` / `[]?T` 的下標讀取本身**就是** `?T`（三態 ok/nil/err
			// 全在同一個 option 的 tag 上），不是 `??T`。containerElemType
			// 回傳的是宣告的元素型別原文 `?T`，直接用會把 __unwrap_N 標成
			// `??T`、把 LHS 標成 `?T`，ok 臂再把整個 option 結構當成純量
			// 讀出 → 執行期出現指標大小的垃圾值。故這裡剝掉一層 option：
			// 暫存變數 `?T`、it / LHS 都是 `T`。
			elemType = ty.StripOptionRaw(elem)
			l.p.setVarType(tmpName, "?"+elemType)
			tmpType = &NullableType{
				Token: tok,
				Type:  &NamedType{Token: tok, Value: elemType},
			}
			// 記錄 LHS 區域變數（如未標型別的 x）的元素型別到「函數作用域」
			// FuncVarTypes，避免 codegen 退回被全域 VarTypes 同名污染
			// （std 常見 x:str → %str-long）而把 x 誤當字串，導致
			// `%x.val defined with type '%str-long' but expected 'i64'`
			// （見 safe-index-utl.no 的 safe-utl）。寫入當前函數作用域
			// （非全域）確保不跨函數污染 std。
			if uas.Name != nil {
				l.p.sem.SetFuncVarType(l.curFuncName, uas.Name.Value, elemType)
			}
		}
	}

	// 後備推斷：若 elemType/tmpType 仍未設定（例如 RHS 是直接識別符 `inner ?= res`，
	// 而非 Infix/Index 表達式），從 RHS 變數的選項型別推導元素型別。
	// 否則 codegen 會退回被全域 VarTypes 同名污染（std 常見 inner/x/v:str → %str-long）
	// 的型別，導致 inner 被誤配為 %str-long、且 __unwrap_N 被誤配為 i64（8 位元組）
	// 卻以 %option（16 位元組）存取 → 記憶體損壞與崩潰（見 test-iso-q.no）。
	if elemType == "" {
		if ident, ok := rhs.(*Identifier); ok {
			t := ""
			if tt, ok2 := l.p.sem.FuncVarType(l.curFuncName, ident.Value); ok2 {
				t = tt
			} else if tt, ok2 := l.p.sem.VarTypes[ident.Value]; ok2 {
				t = tt.Raw()
			}
			if ty.IsOptionRaw(t) {
				elemType = ty.StripOptionRaw(t)
				l.p.setVarType(tmpName, "?"+elemType)
				tmpType = &NullableType{
					Token: tok,
					Type:  &NamedType{Token: tok, Value: elemType},
				}
				if uas.Name != nil {
					l.p.sem.SetFuncVarType(l.curFuncName, uas.Name.Value, elemType)
				}
			}
		}
	}

	// LHS 的型別標註：一般與 __unwrap_N 的內部型別相同；鏈式 RHS 則以最外層
	// 呼叫的回傳型別為準（`h ?= .names[i].len()` 的 h 是 i64，不是 str）。
	lhsType := elemType
	if lhsTypeOverride != "" {
		lhsType = lhsTypeOverride
		if uas.Name != nil && uas.Name.Value != resultName {
			l.p.sem.SetFuncVarType(l.curFuncName, uas.Name.Value, lhsType)
		}
	}

	// 守衛語句（`__opt_N = <右式裡的 option 運算元>`）是右式的一部分，同樣受
	// 本條 `?=` 的 #{overflow=...} 管轄。`a ?= a * 16 + b` 會被拆成
	// `__opt_1 = a * 16` + 傳播守衛 + `__unwrap_N = __opt_1 + b`；只給後者標
	// 模式的話，前後兩半的溢出語意會分叉（`a * 16` 回 err、`+ b` 回繞）。
	if uas.OverflowMode != "" {
		for _, g := range guards {
			if ls, ok := g.(*LetStatement); ok && ls.OverflowMode == "" {
				ls.OverflowMode = uas.OverflowMode
			}
		}
	}

	// Build the temporary variable assignment: __unwrap_N = expr
	//
	// OverflowMode 必須跟著右式搬到這條合成 let 上：`#{overflow=wrap}` 管轄的
	// 就是右式裡的整數運算，而降糖後它們只在這條 let 裡求值。漏帶此欄位 ⇒
	// HIR 的 KLet 旗標為空 ⇒ MIR 不設 Inst.OvfAnnotated ⇒ 標了 wrap 仍回 err。
	tmpAssign := &LetStatement{
		Token:        tok,
		Name:         tmpIdent,
		Type:         tmpType,
		Value:        rhs,
		OverflowMode: uas.OverflowMode,
	}

	// Build match arms.
	var arms []MatchArm

	var preStmts []Statement
	// 傳播賦值目標是否「就是」option 結果參數本身（`r ?= ...`）。
	// 僅此情形才能把 `r = __unwrap_N` 提前到 match 之前：此時 r 與 __unwrap_N
	// 型別一致（同為 ?T），整體 option 結構淺拷貝即語意正確。
	// 若目標是其他局部變數（如 `size ?= fstat-size(.fd)`，size:i64 而結果參數
	// content:?[]byte），提前拷貝會把 ?i64 的整個 option 結構（ok 時 data=原始
	// i64）塞進 ?[]byte 的結果槽 —— 之後 codegen 對 content 的 freeOldHeapValue
	// /clone 會把該 i64 當 box 指標解引用 → segfault（見 fs.no file.read-bytes）。
	// 此時改為在 nil/err arm 內才拷貝（僅傳播 err/nil 結果），ok 路徑不污染
	// 結果槽，由用戶程式碼自行賦值。
	targetIsResult := uas.Name != nil && uas.Name.Value == resultName
	// 塊 match 的 subject 是合成名，使用者不可能寫出 `?=` 目標剛好等於它；
	// 即使寫了也必須走「僅在 nil/err 臂寫入」的路徑，否則 match 前就先把
	// 整個 option（含 ok）塞進 subject，成功路徑會讓 arms 看到 ok。
	if l.blockMatchSubject != "" {
		targetIsResult = false
	}
	if resultName != "" && targetIsResult {
		// 將 `result = __unwrap_N` 提前到 match 之前：三個 arm 都不再寫回 r，
		// 因為 match 前的這次賦值已把 opt 結果（ok/err/nil）寫入 r，arm 內
		// 只需 return（nil/err）或提取內部值（ok 臂的 v = it）。
		// 關鍵：若把 `r = __unwrap_N` 放在 err/nil arm 內，該賦值會因 arm 內的
		// sentinel `it` 綁定而未被 codegen 發出（codegen 僅對 ok 臂發出 store
		// %option 到 %r），導致 r 停留初始 nil、呼叫方匹配到 nil 而非 err。
		// 提前可徹底規避此 codegen 坑。
		//
		// 形式必須是**賦值**而非 `let`（這是 2026-12-05 修的靜默錯值）：
		// `let r = __unwrap_N` 在 h2m 裡是「聲明一個新局部」，會把結果參數
		// `r` 遮蔽掉；此後函式的隱式出口（跑到函式尾、或在 guard 條件不成立
		// 時直接離開塊）拷回呼叫方的是那個**新局部**。若這條 `?=` 位於條件塊
		// 內而未執行，該局部仍是 undef ⇒ 出口發 `option-wrap(undef)` ⇒ tag 0
		// = `ok(0)`。實測 `json.pool.get-key` 未命中回 `ok(0)` 而非 nil，
		// 全庫 10 個測試檔因此轉紅。改成賦值寫穿參數槽，遮蔽就不存在了。
		preStmts = append(preStmts, &ExpressionStatement{
			Token: tok,
			Expression: &AssignExpression{
				Token:       tok,
				Left:        &Identifier{Token: tok, Value: resultName},
				Value:       tmpIdent,
				IsSynthetic: true,
			},
		})
		// nil -> return；err -> return（r 已在 match 前寫入 __unwrap_N）。
		// 分別展開為兩個獨立 arm（而非 multiOptionPatterns 的
		// `matched == nil || matched == err` 組合條件），因為組合 OR 條件會
		// 觸發 option 變數的「值比較」代碼路徑（對 err/nil 關鍵字做 load，
		// 產生未定義的 %err / 錯誤的 %nil 比較）；獨立 arm 走 tag 比較路徑。
		arms = append(arms, MatchArm{
			Condition:     &Identifier{Token: tok, Value: "nil"},
			Body:          &BlockStatement{Token: tok, Statements: []Statement{&ReturnStatement{Token: tok}}},
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: true,
		})
		arms = append(arms, MatchArm{
			Condition:     &Identifier{Token: tok, Value: "err"},
			Body:          &BlockStatement{Token: tok, Statements: []Statement{&ReturnStatement{Token: tok}}},
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: true,
		})
	} else if resultName != "" {
		// 非結果參數目標（`v ?= ...` 且 v != 結果參數）：把 option 結構的傳播
		// 拷貝放進 nil/err arm 內，ok 路徑完全不動結果參數。
		propagate := func() *BlockStatement {
			// whole-option 拷貝（IsPropagation）保留 err.err 的 msg/code/file/
			// line/col 原樣；塊 match 不 return，由 `if __bm_N == nil` 守衛
			// 停止塊主體後讓 arms 以 err 跑一次。
			stmts := []Statement{
				&LetStatement{
					Token:         tok,
					Name:          &Identifier{Token: tok, Value: resultName},
					Value:         tmpIdent,
					IsPropagation: true,
				},
			}
			stmts = append(stmts, blockMatchTail(l.blockMatchSubject, tok)...)
			return &BlockStatement{Token: tok, Statements: stmts}
		}
		arms = append(arms, MatchArm{
			Condition:     &Identifier{Token: tok, Value: "nil"},
			Body:          propagate(),
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: true,
		})
		arms = append(arms, MatchArm{
			Condition:     &Identifier{Token: tok, Value: "err"},
			Body:          propagate(),
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: true,
		})
	} else {
		// No option result param — emit a parse error placeholder body.
		//
		// 複合賦算降糖來的（DeprecatedOp != ""）不重複報 generic 錯誤：parser 在
		// 函式定義解析完時已就「所在函式沒有 option 結果參數」發過一條更具體的
		// ERROR（含 `a + 1: { ok -> a = it, -> }` 這兩種可寫法，見
		// flushCompoundAssigns）。同一行再補一句「`?=` can only be used …」只會
		// 讓用戶以為解決方案是去掉 `?=`，而去掉之後仍是條死路。
		if uas.DeprecatedOp == "" && l.blockMatchSubject == "" {
			l.p.saveErrorf("l86f91me", "line %d, column %d: `?=` can only be used inside a function with an option-typed result param", tok.Line, tok.Column)
		}
		arms = append(arms, MatchArm{
			Condition:     &Identifier{Token: tok, Value: "nil"},
			Body:          &BlockStatement{Token: tok, Statements: []Statement{&ReturnStatement{Token: tok}}},
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: true,
		})
		arms = append(arms, MatchArm{
			Condition:     &Identifier{Token: tok, Value: "err"},
			Body:          &BlockStatement{Token: tok, Statements: []Statement{&ReturnStatement{Token: tok}}},
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: true,
		})
	}

	// -> { v = okValue }（wildcard / ok 臂：r 已在 match 前寫入 __unwrap_N，
	// 此處僅把內部值解箱給 v）。一般 okValue 就是 `it`；鏈式 RHS 則是
	// `it.method(...)`。欄位/索引目標改用 AssignExpression（target = okValue）。
	// 裸形態 `?= expr`（Name/Target 皆 nil）沒有目標：ok 臂直接留空，僅求值
	// 並讓 nil/err 上拋。
	var okStmts []Statement
	if !uas.IsBare() {
		var okArm Statement
		if uas.Target != nil {
			okArm = &ExpressionStatement{
				Token: tok,
				Expression: &AssignExpression{
					Token: tok,
					Left:  uas.Target,
					Value: okValue,
				},
			}
		} else if uas.Name != nil && uas.Name.Value != resultName {
			// 非結果參數目標（v != result）：v 已在 match 前預宣告（見下方 stmts 組裝），
			// 此處僅賦值 `v = okValue`（AssignExpression 寫入預宣告的 slot）。若用 LetStatement
			// 會把 v 定義成臂內局部，臂外 `r = v` 讀不到 ⇒ MIR "move src slot"（bug #85 鄰域）。
			okArm = &ExpressionStatement{
				Token: tok,
				Expression: &AssignExpression{
					Token: tok,
					Left:  uas.Name,
					Value: okValue,
				},
			}
		} else {
			// 結果參數目標（`r ?= …`）：r 是 out-param，寫回它自己的槽。
			//
			// 形式必須是「賦值 + 顯式 ok(...)」，不能是帶載荷型別標註的 let
			// （2026-12-05 修的靜默錯值）：那條 let 在 MIR 裡等於「把結果參數當
			// 就地構造的載荷槽」（shadowedResults），MIR 會在**每個**函式出口
			// 補一次 `r = ok(payload)`。一旦這條 `?=` 位於條件塊 / 迴圈內而未
			// 執行，該出口讀到的是從未定義的載荷值 ⇒ `ok(0)`（實測
			// `json.pool.get-key` 未命中回 ok(0) 而非 nil，10 個 std 測試檔轉紅）。
			// 顯式 `ok(...)` 讓 RHS 型別就是 `?T`，走一般的「整值寫入 out-param」
			// 路徑，三條臂各自把自己那份寫進去，不再依賴出口回寫。
			var okVal Expression = okValue
			if lhsType == "" || !ty.IsOptionRaw(lhsType) {
				// okValue 是載荷（`it` 或鏈式 `it.method(...)` 的回傳值），
				// 需要自己補上 ok 包裝；lhsType 已是 option（鏈式 RHS 回傳 ?T）
				// 時直接整值寫入。
				okVal = &CallExpression{
					Token:     tok,
					Function:  &Identifier{Token: tok, Value: "ok"},
					Arguments: []Expression{okValue},
				}
			}
			okArm = &ExpressionStatement{
				Token: tok,
				Expression: &AssignExpression{
					Token: tok,
					Left:  uas.Name,
					Value: okVal,
				},
			}
		}
		okStmts = []Statement{okArm}
		if resultName == "" {
			// 無 result param（理論上不會發生，lowerUnwrapAssign 已報錯）：
			// 僅解箱給 v。
			okStmts = []Statement{
				&LetStatement{
					Token: tok,
					Name:  uas.Name,
					Value: itIdent,
				},
			}
		}
	}
	okBody := &BlockStatement{
		Token:      tok,
		Statements: okStmts,
	}
	arms = append(arms, MatchArm{
		IsWildcard:    true,
		Body:          okBody,
		IsBlockBody:   true,
		Pos:           posFromToken(tok),
		SkipItBinding: uas.IsBare(),
	})

	// Build SurfaceMatch and desugar it.
	sm := &SurfaceMatch{
		Token:   tok,
		Matched: tmpIdent,
		Arms:    arms,
	}

	// Set the var type for the temp variable so desugarSurfaceMatchToIfExpr can infer elemType.
	// Try to infer from the Value expression (e.g. function call returning ?T).
	savedFuncName := l.p.curFuncName
	l.p.curFuncName = l.curFuncName
	lowered := l.p.desugarSurfaceMatchToIfExpr(sm)
	l.p.curFuncName = savedFuncName

	if lowered == nil {
		return nil
	}

	// Wrap in a block: { [__opt_N = operand; match {nil/err -> propagate}]; __unwrap_N = expr; [result = __unwrap_N]; <lowered match> }
	// guards（option 運算元守衛）必須在 __unwrap_N 指派與 match 之前，確保任一
	// option 運算元為 nil/err 時先上拋；preStmts（result = __unwrap_N）亦須在
	// match 之前，確保 r 在 arm 內的 return 前已被賦值為 opt 結果（ok/err/nil）。
	stmts := make([]Statement, 0, len(guards)+len(preStmts)+3)
	// 非結果參數目標（v != result）：需要一條 `v <elemType> = <zero>` 預宣告，使 v
	// 在臂外可見且有 slot；ok 臂以 AssignExpression 寫入此預宣告的 slot，避免臂內
	// LetStatement 把 v 定義成臂內局部（MIR "move src slot"）。
	//
	// ⚠️ 位置是語意攸關的：它必須排在 tmpAssign（`__unwrap_N = <RHS>`）**之後**。
	// 這條預宣告本質上是「把 v 清零」，而 RHS 可以引用 v 本身——最典型的是自我
	// 引用的解箱 `p ?= lf[p]`（BWT 反變換的 LF 鏈、鏈式 next 走訪）。放在前面時，
	// 求值 RHS 用的是剛被清零的 v，索引恆為 0：p 每輪都讀 lf[0]，鏈條原地打轉。
	//   p = 2
	//   p ?= lf[p]  ; 舊： preDecl(p=0) → 讀 lf[0] → p = 1（永遠）
	//               ; 新： 讀 lf[p]（p 的既有值）→ preDecl(p=0) → match 覆寫 p
	// 自我索引的 `?=` 解箱（`p ?= lf[p]`）與 `=` 型寫法同受此位置約束。
	// 移到之後仍滿足原目的：match 的兩條臂都會寫 v，預宣告的零值從不被讀到，
	// 它只負責「建立 slot / 讓臂外可見」這一件事。
	var preDecls []Statement
	if uas.Name != nil && uas.Name.Value != resultName && lhsType != "" {
		if zero := scalarZeroLiteral(tok, lhsType); zero != nil {
			preDecls = append(preDecls, &LetStatement{
				Token: tok,
				Name:  uas.Name,
				Type:  &NamedType{Token: tok, Value: lhsType},
				Value: zero,
			})
		}
	}
	tail := []Statement{tmpAssign}
	tail = append(tail, preDecls...)
	tail = append(tail, preStmts...)
	tail = append(tail, &ExpressionStatement{Token: tok, Expression: lowered})
	if l.blockMatchSubject != "" && len(guards) > 0 {
		// guardOptionOperands 的失敗臂會寫入 subject；塊 match 下它不 return，
		// 故 tmpAssign 與 match 必須一併關進 `if __bm_N == nil`，否則守衛失敗
		// 後仍會繼續求值 RHS 並跑一次 match。
		tail = []Statement{&ExpressionStatement{
			Token: tok,
			Expression: &IfExpression{
				Token:       tok,
				Condition:   blockMatchNilGuard(tok, l.blockMatchSubject),
				Consequence: &BlockStatement{Token: tok, Statements: tail},
			},
		}}
	}
	stmts = append(stmts, guards...)
	stmts = append(stmts, tail...)
	return &BlockStatement{
		Token:      tok,
		Statements: stmts,
	}
}

// lowerUnwrapAssignToIndex desugars the D9 write-side `?=`:
//
//	a[i] ?= v
//
// into a safe-index match whose option-ness comes from the INDEX READ
// (a[i] returns ?elem, nil on out-of-bounds) — NOT from the RHS value v:
//
//	a[i]: {
//	    nil -> { result = __match_subj_L_C; return }   // OOB → 向上傳播
//	    err -> { result = __match_subj_L_C; return }
//	    -> { it = v }                                    // ok 臂：經 place 寫回元素位置
//	}
//
// The ok arm's non-synthetic `it = v` triggers the place-write rewrite already
// implemented in buildMatchDesugar (D9), turning it into
//
//	__place = v
//	a[__idx] = __place   (IsSynthetic store — idxwrite validator 不誤傷)
//	it = __place
//
// The nil/err propagation arms reference the same `__match_subj_L_C` name that
// buildMatchDesugar synthesizes (it normalizes the index subject to a `?elem`
// temp of exactly that name), so no separate temp is introduced here.
func (l *lowerer) lowerUnwrapAssignToIndex(uas *UnwrapAssignStatement, idx *IndexExpression, resultName string) Statement {
	tok := uas.Token
	// 塊 match 捕捉時改用合成 subject 作為上拋目標，壓掉 jib2tpel 且不 return nil。
	if l.blockMatchSubject != "" {
		resultName = l.blockMatchSubject
	}

	// 若所在函式沒有 option 結果參數，無法向上傳播越界錯誤 ⇒ 報既有口径錯誤。
	// （D9 的 idxwrite ERROR 會在 P2 提供更具體的寫入側指引；此處保持 ?= 既有語義。）
	if resultName == "" {
		if uas.DeprecatedOp == "" {
			l.p.saveErrorf("jib2tpel", "line %d, column %d: `?=` can only be used inside a function with an option-typed result param", tok.Line, tok.Column)
		}
		return nil
	}

	// 推不出元素型別（基底型別未知）⇒ 無法 place-write，報錯。
	if l.p.inferIndexElemType(idx) == "" {
		l.p.saveErrorf("g1v1b6qi", "line %d, column %d: cannot determine element type of index target `%s` for `?=` write",
			tok.Line, tok.Column, exprToString(uas.Target))
		return nil
	}

	// `a[i] ?= b[j]` / `a[i] ?= s.byte(j)`：RHS 本身也是 option。若直接放進 ok
	// 臂的 `it = <RHS>`，`?T -> T` 的隱式解包會把 nil/err 靜默丟掉 —— 寫入不
	// 發生、錯誤也不上拋（探針 `dst[0] ?= src[9]` 會得到 ok(0) 而非 err）。
	// D11 的「越界即 err、`?=` 負責上拋」要求這裡先用讀側 `?=` 把 RHS 解箱到
	// 純值暫存變數（同一個 resultName / blockMatchSubject 傳播），再把純值寫回
	// place。兩段都復用既有降糖，不新增控制流形狀。
	if inner := ty.StripOptionRaw(l.exprOptionInnerType(uas.Value)); inner != "" && resultName != "" {
		valName := fmt.Sprintf("__place_val_%d_%d", tok.Line, tok.Column)
		valIdent := &Identifier{Token: tok, Value: valName}
		first := &UnwrapAssignStatement{
			Token:        tok,
			Name:         valIdent,
			Value:        uas.Value,
			OverflowMode: uas.OverflowMode,
		}
		// 同一行可能已有別的 `?=` 用到 `__unwrap_<line>`，給讀側一個獨立暫存名。
		savedOverride := l.unwrapTmpOverride
		l.unwrapTmpOverride = fmt.Sprintf("__unwrap_val_%d_%d", tok.Line, tok.Column)
		loweredFirst := l.lowerUnwrapAssign(first)
		l.unwrapTmpOverride = savedOverride
		if loweredFirst != nil {
			second := &UnwrapAssignStatement{
				Token:  tok,
				Target: idx,
				Value:  valIdent,
			}
			if loweredSecond := l.lowerUnwrapAssignToIndex(second, idx, resultName); loweredSecond != nil {
				return &BlockStatement{
					Token:      tok,
					Statements: []Statement{loweredFirst, loweredSecond},
				}
			}
		}
	}

	// subjName 與 buildMatchDesugar 內部歸一化命名一致（__match_subj_L_C），
	// 供傳播臂引用越界 option。
	// 注意：subjName 必須與 resolveSubjectMatch 為索引主體歸一化的名字一致
	//（__match_subj_<line>_<col>），不可覆寫；line+col 已保證同行唯一。
	subjName := fmt.Sprintf("__match_subj_%d_%d", tok.Line, tok.Column)

	// nil / err 傳播臂：result = __match_subj; return（塊 match 下不 return）。
	propagate := func() *BlockStatement {
		stmts := []Statement{
			&LetStatement{
				Token:         tok,
				Name:          &Identifier{Token: tok, Value: resultName},
				Value:         &Identifier{Token: tok, Value: subjName},
				IsPropagation: true,
			},
		}
		stmts = append(stmts, blockMatchTail(l.blockMatchSubject, tok)...)
		return &BlockStatement{Token: tok, Statements: stmts}
	}
	arms := []MatchArm{
		{
			Condition:     &Identifier{Token: tok, Value: "nil"},
			Body:          propagate(),
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: true,
		},
		{
			Condition:     &Identifier{Token: tok, Value: "err"},
			Body:          propagate(),
			IsBlockBody:   true,
			Pos:           posFromToken(tok),
			SkipItBinding: true,
		},
		{
			IsWildcard:  true,
			IsBlockBody: true,
			Pos:         posFromToken(tok),
			Body: &BlockStatement{
				Token: tok,
				Statements: []Statement{
					&LetStatement{
						Token: tok,
						Name:  &Identifier{Token: tok, Value: "it"},
						Value: uas.Value, // 非合成：觸發 place-write 改寫
					},
				},
			},
		},
	}

	sm := &SurfaceMatch{
		Token:   tok,
		Matched: idx,
		Arms:    arms,
	}
	return &ExpressionStatement{Token: tok, Expression: l.p.desugarSurfaceMatchToIfExpr(sm)}
}

// optionInnerOfVar 回傳變數 name 的 option 元素型別（? 後的 T），非 option 回傳 ""。
// 優先查函數作用域（避免跨函數同名區域變數污染），回退查全域 VarTypes。
func (l *lowerer) optionInnerOfVar(name string) string {
	// FuncVarTypeRef already falls back to the global table, so one lookup covers
	// both scopes; the answer is structural, so `?` is never re-scanned by hand.
	if t, ok := l.p.sem.FuncVarTypeRef(l.curFuncName, name); ok && t.IsOption() {
		return t.OptionInner().Raw()
	}
	return ""
}

// exprOptionInnerType 若表達式 e 為 option 值（option 變數、option 回傳呼叫、
// 安全索引），回傳其元素型別（?T 的 T）；否則回傳 ""。
//
// 算術 Infix（`+ - * / %`）視為 option 值（溢位回傳 ?i64），以相容既有溢位傳播語意。
// ⚠️ 但**位元運算與比較/邏輯運算不是 option**：`& | ^ << >>` 不受溢位檢查約束
// （見 docs/docs/lang/syntax.md「位元運算安全窄化」），`== != < > <= >= && ||`
// 回 bool。把它們一併當 `?i64` 會在 `?=` 下標寫入時多造一層 `__place_val_`
// 解包暫存，於是寫回變成 `it = __place_val`（純 i64）—— 元素是 byte 時
// 窄化放行規則（isSafeBitwiseNarrowing）就再也看不到原本的位元運算形狀，
// 報 `1mf3x79l cannot assign i64 value to byte variable 'it'`。
// 2026-12-10 實測 `pkt[pos] ?= (pn >> 24) & 255`（src/std/net/quic.no）。
func (l *lowerer) exprOptionInnerType(e Expression) string {
	switch v := e.(type) {
	case *Identifier:
		return l.optionInnerOfVar(v.Value)
	case *CallExpression:
		if inferred := l.p.inferTypeFromCallExpr(v); inferred != "" && ty.IsOptionRaw(inferred) {
			return ty.StripOptionRaw(inferred)
		}
		return ""
	case *IndexExpression:
		if elem := l.p.inferIndexElemType(v); elem != "" {
			return elem
		}
		return ""
	case *InfixExpression:
		if !infixMayOverflow(v.Operator) {
			return ""
		}
		return l.infixOptionElemType(v)
	}
	return ""
}

// infixMayOverflow 回報運算子是否屬於「算術、結果為 ?T」的一族。
// 其餘（位元、比較、邏輯）都不可能回傳 nil。
func infixMayOverflow(op string) bool {
	switch op {
	case "+", "-", "*", "/", "%":
		return true
	}
	return false
}

// isDefinitelyNonOptionVar 回報變數 name 是否「確定為非 option」：僅當其型別在
// 解析期已知且不以 ? 開頭時成立。型別未知（未宣告 / 尚未推斷）或非 option 回傳
// 的呼叫則回傳 false —— 解析期無法判定，交由檢查器處理，避免誤報。
func (l *lowerer) isDefinitelyNonOptionVar(name string) bool {
	if t, ok := l.p.sem.FuncVarTypeRef(l.curFuncName, name); ok {
		return !t.IsOption()
	}
	return false
}

// localDeclaredType 回報 name 在「當前函式作用域」已知的型別：優先函式參數
// （含方法 self），其次 FuncVarTypes 的本函式條目；頂層（curFuncName == ""）才查
// 全域 VarTypes。
//
// 刻意**不做** FuncVarType 的全域回退：全域 VarTypes 會被其他函式的同名參數／
// 區域變數覆寫（std 常見 `c i64` 參數），回退會讓本函式的判斷被別人的型別否決。
// 實測：`f = (b i64, c i64, d i64) { a = b + c / d }` 之後，
// `h = (m i64) { c = y + 1 }` 的捕獲被靜默跳過（`FuncVarType("h","c")` 回退到 f
// 的參數型別 i64），連帶使 `c` 不再是 option、溢出檢查消失、後續 match 走錯臂。
func (l *lowerer) localDeclaredType(name string) (string, bool) {
	if name == "" {
		return "", false
	}
	if l.curFuncDef != nil {
		for _, prm := range l.curFuncDef.Parameters {
			if prm != nil && prm.Name == name && prm.Type != nil {
				return typeString(prm.Type), true
			}
		}
	}
	if l.curFuncName != "" {
		if l.p.sem != nil {
			if vars, ok := l.p.sem.FuncVarTypes[l.curFuncName]; ok {
				if t, ok := vars[name]; ok {
					return t.Raw(), true
				}
			}
		}
		return "", false
	}
	if l.p.sem != nil {
		if t, ok := l.p.sem.VarTypes[name]; ok {
			return t.Raw(), true
		}
	}
	return "", false
}

// localDefinitelyNonOption 回報 name 在當前作用域是否「已宣告且非 option」。
func (l *lowerer) localDefinitelyNonOption(name string) bool {
	t, ok := l.localDeclaredType(name)
	return ok && !ty.IsOptionRaw(t)
}

// captureTargetAllowsOption 回報捕獲 pass 是否可以把 s 的目標改寫成 option 變數。
//
// 規則是「已存在的變數不改變其型別」：
//   - 目標在本函式內已出現過（declaredLocals，含參數）→ 只有當它本來就是 option
//     才允許；否則改寫會讓它之前的所有使用（普通值語境）突然拿到 option，
//     且無法把 option 存進已宣告的純量變數（方案 §1：「變數已宣告為非 option
//     型別 → 不碰，交 checker 報」）。
//   - 目標是首次宣告 → 只要型別表沒有明確的非 option 型別（如函式參數）就允許。
//
// 判定刻意不直接讀全域 VarTypes：它會被其他函式的同名參數污染（f 的 `c i64`
// 讓 h 的區域 `c` 被當成已宣告），且方法體在解析期的 curFuncName 與 lowering 期
// 不一致，`v i64 = 0` 的型別可能只落在全域表 —— 兩種情況都會讓判定失準。
func (l *lowerer) captureTargetAllowsOption(s *LetStatement) bool {
	if s == nil || s.Name == nil {
		return false
	}
	name := s.Name.Value
	if l.declaredLocals[name] {
		t, ok := l.localDeclaredType(name)
		return ok && ty.IsOptionRaw(t)
	}
	if s.Type == nil && l.localDefinitelyNonOption(name) {
		return false
	}
	return true
}

// rhsDefinitelyNonOption 判斷 ?= 右側是否「明確非 option」且解析期可判定：
// 字面量、或已知非 option 的區域變數。此類右側使用 ?= 無意義，應報錯提示改用 `=`。
// 算術（可溢位）、安全索引、option 變數/呼叫、以及型別未知者皆回傳 false，
// 交由後續（檢查器或既有 desugar）處理。
func (l *lowerer) rhsDefinitelyNonOption(e Expression) bool {
	switch v := e.(type) {
	case *IntegerLiteral, *FloatLiteral, *StringLiteral, *BooleanLiteral:
		return true
	case *Identifier:
		return l.isDefinitelyNonOptionVar(v.Value)
	case *IndexExpression:
		return false // 安全索引回傳 option
	case *InfixExpression:
		// 若整個算術運算「明確為 plain」（所有葉節點皆為字面量或已知非 option
		// 區域變數、且不含任何呼叫），則結果必為非 option（如 10+20、x+1 且
		// x 為 i64），使用 ?= 無意義，應報錯提示改用 `=`。只要任一運算元是 option
		// 變數、未知型別變數或呼叫（可能回傳 option），即視為「可能 option」，
		// 算術 ?= 的右側（如 `a ?= b - c`）：?= 要求以 option（溢出）模式求值 RHS，
		// 溢出時向上傳播錯誤；故即使運算元皆為已知非 option 變數（b/c 為 i64），也算
		// 「可能為 option」（運算本身可能溢出 → 回傳 %option），不應在此報錯。
		// 僅「純字面」算術（如 `v ?= 10 + 20`，編譯期常量永遠不溢出、?= 無意義）
		// 才保留報錯提示改用 `=`。
		if l.infixAllLiterals(v) {
			return true
		}
		return false
	case *CallExpression:
		// `x ?= s[i].to-i64()` 的 option 來自鏈根索引，不是呼叫本身 —— 交回
		// SplitIndexReceiverChain 分支處理，不可在此誤拒。
		if root, _ := SplitIndexReceiverChain(v); root != nil {
			return false
		}
		// 已知回傳 plain（非 option）的呼叫遇到 ?= 沒有可解包的 option：
		// 舊版一律放行，降糖出的 `__unwrap_N` 無 option 型別 ⇒ MIR 比對
		// tag 恆失敗、ok 臂不執行，目標靜默得 0（r46：`cw ?= ci9.to-i64()`）。
		// 復用既有 5l952ztl 報錯提示改用 `=`；推不出回傳型別時維持保守放行。
		if ret := l.p.returnTypeFromCallExpr(v); ret != "" && !ty.IsOptionRaw(ret) {
			return true
		}
		return false
	}
	return false
}

// infixDefinitelyPlain 遞迴判斷算術運算是否「明確為非 option」：僅由字面量與
// 已知非 option 區域變數組成、且不含任何呼叫 / option 運算元時成立。只要出現
// 未知型別變數、option 變數或函式呼叫（可能回傳 option），即回傳 false。
func (l *lowerer) infixDefinitelyPlain(e Expression) bool {
	switch v := e.(type) {
	case *IntegerLiteral, *FloatLiteral, *StringLiteral, *BooleanLiteral:
		return true
	case *Identifier:
		return l.isDefinitelyNonOptionVar(v.Value)
	case *InfixExpression:
		return l.infixDefinitelyPlain(v.Left) && l.infixDefinitelyPlain(v.Right)
	case *CallExpression:
		return false // 呼叫可能回傳 option
	}
	return false
}

// infixAllLiterals 遞迴判斷算術運算是否「全為字面量」（不含任何識別符或呼叫）。
// 純字面算術（如 10 + 20、1 * 3 - 2）為編譯期常量，永不溢出，故 `?=` 對其無意義；
// 一旦出現任何變數或呼叫（運算可能溢出），即應放行 ?= 以啟用溢出傳播。
func (l *lowerer) infixAllLiterals(e Expression) bool {
	switch v := e.(type) {
	case *IntegerLiteral, *FloatLiteral, *StringLiteral, *BooleanLiteral:
		return true
	case *InfixExpression:
		return l.infixAllLiterals(v.Left) && l.infixAllLiterals(v.Right)
	}
	return false
}

// guardOptionOperands 遍歷 ?= 右側表達式，為其中的 option 運算元注入傳播守衛。
// 僅在「算術運算元」位置直接解包 option 運算元；呼叫引數位置則只遞迴下探
// （如 f(b+c) 的 b+c），不直接解包作為引數的 option 變數（交給被呼叫方或 ?= 豁免）。
// 守衛語句會被附加到 *guards。
//
// C6（H0 不動 AST）：回傳**新的**表達式樹（不變的子樹共享原節點），不原地改寫
// 傳入的 e —— H0 直出（lowerUnwrapAssignToHIR）呼叫時不得污染原 AST。walk 路徑
// 用回傳值替換 uas.Value 即可，行為一致。
func (l *lowerer) guardOptionOperands(e Expression, guards *[]Statement, resultName string, tok lexer.Token) Expression {
	switch v := e.(type) {
	case *InfixExpression:
		left := l.guardInArithmetic(v.Left, guards, resultName, tok)
		right := l.guardInArithmetic(v.Right, guards, resultName, tok)
		if left == v.Left && right == v.Right {
			return v
		}
		return &InfixExpression{Token: v.Token, Left: left, Operator: v.Operator, Right: right}
	case *CallExpression:
		changed := false
		args := make([]Expression, len(v.Arguments))
		for i := range v.Arguments {
			args[i] = l.guardInCallArg(v.Arguments[i], guards, resultName, tok)
			if args[i] != v.Arguments[i] {
				changed = true
			}
		}
		if !changed {
			return v
		}
		return &CallExpression{Token: v.Token, Function: v.Function, Arguments: args}
	}
	return e
}

func (l *lowerer) guardInArithmetic(e Expression, guards *[]Statement, resultName string, tok lexer.Token) Expression {
	if inner := l.exprOptionInnerType(e); inner != "" {
		return l.bindAndGuard(e, inner, guards, resultName, tok)
	}
	switch v := e.(type) {
	case *InfixExpression:
		left := l.guardInArithmetic(v.Left, guards, resultName, tok)
		right := l.guardInArithmetic(v.Right, guards, resultName, tok)
		if left == v.Left && right == v.Right {
			return v
		}
		return &InfixExpression{Token: v.Token, Left: left, Operator: v.Operator, Right: right}
	case *CallExpression:
		changed := false
		args := make([]Expression, len(v.Arguments))
		for i := range v.Arguments {
			args[i] = l.guardInCallArg(v.Arguments[i], guards, resultName, tok)
			if args[i] != v.Arguments[i] {
				changed = true
			}
		}
		if !changed {
			return v
		}
		return &CallExpression{Token: v.Token, Function: v.Function, Arguments: args}
	}
	return e
}

func (l *lowerer) guardInCallArg(e Expression, guards *[]Statement, resultName string, tok lexer.Token) Expression {
	switch v := e.(type) {
	case *InfixExpression:
		left := l.guardInArithmetic(v.Left, guards, resultName, tok)
		right := l.guardInArithmetic(v.Right, guards, resultName, tok)
		if left == v.Left && right == v.Right {
			return v
		}
		return &InfixExpression{Token: v.Token, Left: left, Operator: v.Operator, Right: right}
	case *CallExpression:
		changed := false
		args := make([]Expression, len(v.Arguments))
		for i := range v.Arguments {
			args[i] = l.guardInCallArg(v.Arguments[i], guards, resultName, tok)
			if args[i] != v.Arguments[i] {
				changed = true
			}
		}
		if !changed {
			return v
		}
		return &CallExpression{Token: v.Token, Function: v.Function, Arguments: args}
	}
	return e
}

// bindAndGuard 將 option 運算元 e 綁定到新臨時變數 __opt_N，並注入傳播守衛
// （nil/err → result = __opt_N; return），回傳替代原運算元的臨時變數識別符。
func (l *lowerer) bindAndGuard(e Expression, inner string, guards *[]Statement, resultName string, tok lexer.Token) Expression {
	l.optTmpSeq++
	name := fmt.Sprintf("__opt_%d", l.optTmpSeq)
	tmpIdent := &Identifier{Token: tok, Value: name}
	l.p.setVarType(name, "?"+inner)
	// __opt_N = e
	*guards = append(*guards, &LetStatement{
		Token: tok,
		Name:  tmpIdent,
		Type:  &NullableType{Token: tok, Type: &NamedType{Token: tok, Value: inner}},
		Value: e,
	})
	// match __opt_N { nil/err -> result = __opt_N; return }
	*guards = append(*guards, l.makePropagateGuard(name, resultName, tok))
	return tmpIdent
}

// makePropagateGuard 產生 `match __opt_N { nil/err -> result = __opt_N; return }`
// 的 Statement（ok 情況落空、繼續執行後續語句）。
func (l *lowerer) makePropagateGuard(optName, resultName string, tok lexer.Token) Statement {
	tmpIdent := &Identifier{Token: tok, Value: optName}
	mkBody := func() *BlockStatement {
		// 這是編譯器合成的「整個 option 結構」上拋拷貝：nil/err 的 tag 與
		// err.err 載荷必須原樣轉送，內部型別 T 與結果參數的 T 可以不同
		// （`dst[i] ?= s.byte(k)` 在 `?message` 函式裡，守衛的 __opt_N 是
		// ?i64、結果是 ?message）。與 lowerUnwrapAssign / lowerUnwrapAssignToIndex
		// 的傳播臂同口徑，一律標 IsPropagation，讓 checker 跳過 15w45dqk
		// 的型別比對；過去只在塊 match 下標記，會讓一般函式裡的 option
		// 運算元守衛誤報「cannot assign ?i64 value to ?message variable」。
		assignRes := &LetStatement{
			Token:         tok,
			Name:          &Identifier{Token: tok, Value: resultName},
			Value:         tmpIdent,
			IsPropagation: true,
		}
		stmts := []Statement{assignRes}
		stmts = append(stmts, blockMatchTail(l.blockMatchSubject, tok)...)
		return &BlockStatement{Token: tok, Statements: stmts}
	}
	nilArm := MatchArm{
		Condition:     &Identifier{Token: tok, Value: "nil"},
		Body:          mkBody(),
		IsBlockBody:   true,
		Pos:           posFromToken(tok),
		SkipItBinding: true,
	}
	errArm := MatchArm{
		Condition:     &Identifier{Token: tok, Value: "err"},
		Body:          mkBody(),
		IsBlockBody:   true,
		Pos:           posFromToken(tok),
		SkipItBinding: true,
	}
	sm := &SurfaceMatch{Token: tok, Matched: tmpIdent, Arms: []MatchArm{nilArm, errArm}}
	saved := l.p.curFuncName
	l.p.curFuncName = l.curFuncName
	desugared := l.p.desugarSurfaceMatchToIfExpr(sm)
	l.p.curFuncName = saved
	if desugared == nil {
		return &BlockStatement{Token: tok, Statements: mkBody().Statements}
	}
	return &ExpressionStatement{Token: tok, Expression: desugared}
}
