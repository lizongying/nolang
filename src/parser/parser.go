package parser

import (
	"fmt"
	"os"
	"strings"

	"github.com/lizongying/nolang/lexer"

	"github.com/lizongying/nolang/ty"
)

type Parser struct {
	lexer *lexer.Lexer
	diags []Diagnostic // structured errors + warnings, in source order

	currentToken lexer.Token
	peekToken    lexer.Token
	prevToken    lexer.Token

	// entityBindSeq 给「组内绑定 alpha 重命名」发号（renameGroupBindings）。
	// 单调递增保证不同组的 `__ag<N>_x` 不撞名；它只在 LowerSurface 期间使用，
	// 不进任何序列化产物。
	entityBindSeq int

	// entityOrigName 记录「重命名前的用户写法」，键是**被改名的那个
	// Identifier 指针**。诊断必须印用户写下的名字（`pr h`），不能印
	// `pr __ag3_h` —— 内部前缀泄进错误信息是实打实的可用性缺陷
	// （与 acspawn0 那次同类）。只活到 LowerSurface 结束。
	entityOrigName map[*Identifier]string

	// acGroupSeq 给 `awy` 组编号（`__acpids<G>`）；acFuncSeq 给 `pr { ... }`
	// 提升出来的顶层函数编号（`__ac<N>`）。两者都只在 LowerSurface 期间使用，
	// 不进 Program、不进 AST cache。
	acGroupSeq int
	acFuncSeq  int

	// acWritableGlobals 是「可写的模块级名字」集合，由 collectWritableModules
	// 在 LowerSurface 期间扫一遍程序得出，只给 `pr { ... }` 的 eacglb01 用。
	//
	// 为什么必须扫全文而不是查某张表：语言里没有 `const` 关键字，模块级绑定
	// 的「常量性」不是声明属性而是**使用事实** —— 顶层 `LIMIT = 8` 只有一条
	// 声明就是常量；一旦某处再写 `LIMIT = 9`，它就成了可写状态。查表查不到
	// 这件事，只能扫。
	acWritableGlobals map[string]bool

	tk       []lexer.Token // 定长 ring buffer（注释包含）：最近从 lexer 拉取的 token
	tkFilled int           // 已从 lexer 拉取的 token 总数（注释包含，单调递增）
	cur      int           // currentToken 在 tk 中的绝对索引（注释包含）
	peek     int           // peekToken 的绝对索引

	ctx contextStack // replaces inForCond, inMatchCond, inMatchArm, inExprContext
	// awaitGroupDepth 是当前词法嵌套的 `awy { ... }` 协程组深度；co <call> 只允许
	// 在深度 > 0 处出现。进入函数字面量时须临时归零（函数体不是组的直接语句）。
	awaitGroupDepth int
	// spawnScopes 是当前词法上处于哪些 spawn 块体内（co/th/pr { ... }），
	// 用于 co 下禁 th/pr、th 下禁 pr 的层级诊断。函数体须清空，见 resetGroupContext。
	spawnScopes []spawnKind
	comments    []lexer.Token // collected comment tokens
	// moduleDocEndLine 是模組 doc 最後一行（0 = 本檔沒有模組 doc）。由
	// takeModuleDoc 在 ParseProgram 開頭寫入，只給「剔除首個宣告 Doc 裡的
	// 模組註解」用，不是語義資訊，故不入 Sem。見 takeModuleDoc。
	moduleDocEndLine int
	warnedSemiEat    map[int]bool     // 已警告過的「; 註釋疑似吞代碼」token 絕對索引（回溯重放去重）
	reportedIllegal  map[string]int   // 已報告的 ILLEGAL token 位置 → 報告時 len(p.diags)（回溯丟棄診斷時同步撤銷）
	sem              *SemanticContext // 語義副表（類型推斷 + 註解/平台鍵/embed/泛型）
	// fmtTrivia 是 formatter 專用的表層 trivia 表（RTFlags / `{` 同行註釋）。
	// 與 sem 並列的第二張副表：sem 服務編譯管線，fmtTrivia 只服務 fmt / LSP。
	// ParseProgram 收尾時掛到 program.FmtTrivia。見 fmttrivia.go 檔案頭。
	fmtTrivia *FmtTrivia
	// prog 是正在 lower 的合併 Program（AST→HIR 階段由 hirConv 注入，
	// 經 scratchParser 傳給 H0 match desugar）。S1 翻轉後 std 模組以 surface
	// 形態從 blob 載入、在 H0 才降糖；其區域 let 型別在烘焙期未被收進
	// FuncVarTypes，故 FuncVarType 查表未命中。此欄位供 astLocalVarType 在
	// 查表未命中時直接從源碼宣告（let 標註 / 呼叫回傳型別 / 識別符鏈）推導
	// subject 型別，取代無作用域的全域 VarTypes 回退。
	prog             *Program
	funcSignatures   map[string][]string          // 函數名 → 結果型別字串列表（用於 let 型別推斷）
	methodSignatures map[string][]string          // 結構體方法 → 結果型別字串列表（鍵：module.struct.method）
	structFields     map[string]map[string]string // struct 名 → 欄位名 → 型別字串

	// astVarTypeBusy 是 astLocalVarType 的在途集合（鍵含 func／var／接收者上下文）。
	// astLocalVarType 會為「let 的 RHS 是呼叫」去問 returnTypeFromCallExpr，
	// 後者又要解析接收者型別，可能再回到 astLocalVarType（`x = f(x)`、
	// `a = b` / `b = a` 之類的自引用或環）。沒有這道守衛就是無限遞迴——
	// 表現為 genstdsig 在 runtime 疊爆堆疊（mgc.go 崩）。
	astVarTypeBusy map[string]bool
	// astVarTypeCache 是 astLocalVarType 的結果快取（同鍵），含「查無」的負快取。
	// H0 降糖期同一個 (函式, 變數, 接收者) 會被反覆發問，每次都重走函式體
	// 會讓 genstdsig 跑不完；接收者上下文必須入鍵，避免 scoped lookup 讀到
	// 無 methodStructStack 時留下的負快取。
	astVarTypeCache map[string]string
	// astScopeIndex 是 computeAstLocalVarType 的函式體作用域索引（鍵：函式定義
	// 指標）。原本每個被查詢的變數都要重跑三趟全樹反射走訪（實測佔單次建置
	// 60% 取樣），此處讓每個函式只走一遍，見 lowering.go walkScopeNodes。
	astScopeIndex map[*FunctionDefinition]*astScopeNodes

	// extern* 記錄 SetExternSignatures / SetExternEnumVariants 收到的**注入**
	// 表（僅記引用，不複製）。刻意與 funcSignatures/methodSignatures/structFields
	// 分開：後三者在解析過程中會被本地定義續寫（decl.go），而這裡要回答的是
	// 「這個 parser 被配置成什麼」，不是「解析後累積了什麼」。
	// 消費者：ExternSignatureFingerprint —— Tier-0 用它在 blob 裡烤下
	// 「生成時實際使用的解析配置」，執行期再與內嵌表推導出的期望值比對，
	// 使「用裸 parser 烤 blob」這類配置漂移無法靜默通過（見 checker/stdast.go）。
	externFuncSigs     map[string][]string
	externMethodSigs   map[string][]string
	externStructFields map[string]map[string]string
	externVarTypes     map[string]string
	externEnumVariants map[string][]string
	methodStructStack  []string            // 當前方法所屬的 struct 名稱棧
	typeAliasNames     map[string]bool     // 已定義的類型別名名稱（用於等號語法偵測）
	unionMembers       map[string][]string // union 別名名 → 直接成員型別名（用於類型解構 match 偵測）

	// curFuncName tracks the current function being parsed, for function-scoped
	// variable type tracking. Empty when parsing module-level code.
	curFuncName string

	// blockMatchSeq assigns stable synthetic subject names to block matches
	// (`{ body }: { arms }`). The name is baked into the AST at parse time so
	// the H0, js/wasm, checker and formatter paths all see the same identifier.
	blockMatchSeq int

	// idxLocalTypes 是「安全索引專用」的解析器本地型別表（函數作用域）：
	// lowering 預掃描區域變數容器型別（如 `av = a.to-vec()`）後寫入此處，
	// 僅供 isSafeIndexBase / inferIndexElemType 查詢。刻意不寫入
	// sem.FuncVarTypes / VarTypes，避免 `a`/`av` 等常見名竄改 std 函式
	// 區域變數型別（跨函數型別污染會讓 str.to-i8 等 std 函式 codegen 崩潰）。
	idxLocalTypes map[string]map[string]*ty.Type

	// armVarTypes holds lexical type overrides for synthetic match-arm bindings.
	// The semantic symbol table is keyed by function and name, so it cannot
	// represent sibling arms whose implicit `it` has different types. H0 pushes
	// one map while lowering each rewritten arm body and scratch parsers inherit
	// the active stack for nested matches.
	armVarTypes []map[string]string

	// pendingAnnotations 暫存待附加到宣告的註解條目
	pendingAnnotations []*AnnotationEntry

	// pendingOverloadDefs 收集被 #{...} 註解修飾、緊接其後的「同名多載」函式
	// 定義（nolang 以連續 `name = ...` 表達 arity 多載）。parseAnnotationStatement
	// 解析首個定義後，會繼續掃描並解析後續同名定義、為其標記 BuiltinGroup，
	// 暫存於此；呼叫方（ParseProgram / parseBlockStatement）在取得註解陳述後
	// 將其接續附加到陳述序列，確保多載群組的每個定義都進入 AST。
	pendingOverloadDefs []Statement

	// pendingCompoundAssigns 暫存「目前函式主體內」解析出的複合賦算語句
	// （`a += 1` 一族，見 parseCompoundAssignStatement）。它們必須等所屬函式
	// 定義解析完才能定案，因為建議形態取決於**所在函式有沒有 option 型別的
	// 結果參數**：
	//   - 有 → 降糖成 `a ?= a + 1`（失敗即上拋），發棄用 WARNING；
	//   - 沒有 → 不能上拋，也不代為降糖成 match（非 ok 分支怎麼處理只能用戶
	//     自己決定），改發 ERROR 並把兩種可寫法都印出來。
	// 以 save/restore 包住每個函式主體的解析（同 prevFuncName 的手法），
	// 頂層（函式外）的殘留由 ParseProgram 收尾。
	pendingCompoundAssigns []*UnwrapAssignStatement

	// Filename is the source file name (e.g. "sqlite.no").
	// Used for diagnostics and error reporting.
	Filename string

	// AllowAnonymousFnType controls whether anonymous function type syntax
	// (e.g. `cb ()()`) is permitted in parameter lists. When false, only
	// named function type aliases (e.g. `test-cb = ()` then
	// `f = (cb test-cb) {}`) are accepted. Defaults to false (zero value).
	AllowAnonymousFnType bool

	// §4.3（2026-10-17）已刪除 SkipUnwrapLowering / SkipSafeIndexLowering 兩個局部
	// 跳過旗標與依賴它們的 surface 形態；唯一保留的形態開關是下方的 SkipLowering。

	// SkipLowering 控制是否跳過 ParseProgram 收尾的**整個** lowering pass
	//（lowerProgram + flushCompoundAssigns）。預設 false：編譯器需要降糖後的 IR。
	//
	// 設為 true 時 ParseProgram 回傳**含糖 AST**：SurfaceMatch、UnwrapAssignStatement、
	// GroupedExpression 等糖節點原樣保留，不做任何語義展開、不合成 __cap_N/__opt_N/
	// __idx_out_N，也不發與降糖相關的 warning/error。呼叫方之後顯式呼叫
	// (*Parser).LowerSurface(prog) 即可得到與預設路徑**逐位元相同**的輸出
	//（門禁：src/parser/dump/lowering_seam_test.go 的 TestSkipLoweringMatchesDefaultPath）。
	//
	// 用途：docs/design/nolang-parser-lowering-invariants.md 遷移步驟 S1 的接縫。
	// 含糖 AST 是「Parser 不變量」（P1）的可觀測形態，也是把 checker 前移到
	// lowering 之前的前提 —— checker 必須能直接對糖節點做檢查。
	//
	// ⚠️ 歷史關係：本開關（SkipLowering，**整體**跳過 lowering）與已於 §4.3
	//（2026-10-17）刪除的 SkipUnwrapLowering / SkipSafeIndexLowering（**局部**
	// 跳過，只為 formatter 保留兩種糖的原始寫法）是不同層級的開關。surface 形態
	// 隨旗標退役，糖形態（SkipLowering）成為唯一非編譯形態。
	SkipLowering bool

	// LegacyBlockOverflowPropagation 啟用「區塊級 #{overflow=...}」的**遺留**
	// 傳播語意（propagateBlockScopedOverflow）。預設 false。
	//
	// 現行語意：`#{overflow=...}` 是**行注解**——只作用於其上緊跟的那一條陳述
	//（見 applyLineOverflowAnnotations），不向區塊其餘陳述或巢狀區塊傳播，
	// 函式/方法定義上方的註解也不再涵蓋整個函式體。這使註解所見即所得，
	// 不會被 formatter 去重折疊、也不會因傳播疏漏而靜默改變整數語意。
	//
	// 設為 true 可還原舊的區塊作用域行為，僅供**手動 A/B 對照**：以「傳播 ON」
	// 重解析原始碼，檢查逐行注解是否與舊行為等價。目前沒有任何工具會設定它
	//（預設恆為 false），故上述分支在正常建置下不會被走到。
	LegacyBlockOverflowPropagation bool
	preserveInnerBlock             bool
}

// blockType — { body } 內部的型別分類
type blockType int

const (
	blockUnknown    blockType = iota
	blockStruct               // name { field type\n }
	blockEnum                 // name { a, b, c }
	blockIface                // name { method() }
	blockTaggedEnum           // name { a t, b u }
	blockMatch                // { pattern-> body } or { cond-> body }
)

// skipFieldAnnotation returns the look-index of the token that follows the
// `#{...}` group beginning at look-index start (the `#{` itself), together with
// that token and the one after it. Newlines between the group and its member
// are skipped. ok is false when the group is unterminated or runs into EOF.
//
// Only look-ahead is used: no token is consumed, so classifyBlock stays a pure
// predicate.
func (p *Parser) skipFieldAnnotation(start int) (int, lexer.Token, lexer.Token, bool) {
	var zero lexer.Token
	const maxLook = 256
	i := start
	depth := 0
	for n := 0; n < maxLook; n++ {
		t := p.look(i)
		if t.Type == lexer.EOF {
			return 0, zero, zero, false
		}
		switch t.Type {
		case lexer.HASH_LBRACE:
			depth++
		case lexer.RBRACE:
			depth--
			if depth <= 0 {
				i++ // step past the closing `}`
				for m := 0; m < maxLook; m++ {
					t := p.look(i)
					if t.Type == lexer.EOF {
						return 0, zero, zero, false
					}
					if t.Type != lexer.NEWLINE {
						return i, t, p.look(i + 1), true
					}
					i++
				}
				return 0, zero, zero, false
			}
		}
		i++
	}
	return 0, zero, zero, false
}

// scanAnnotationClose 從 lexer 的「絕對索引」annStart（應指向註解群組開頭的
// `#{`）出發，掃描到配對的 `}`，回傳緊接其後的第一個非 NEWLINE token。
//
// 為何不重用 skipFieldAnnotation：後者以 p.look 的相對偏移掃描，而 look 在較深
// 前向偏移會回傳陳舊 token（實測 look(5) 直接呼叫得到 COMMA，在深層掃描內卻得到
// NEWLINE，源自 ring-buffer / lexer.TokenAt 的狀態）。改以 lexer.TokenAt 的絕對
// 索引讀取可繞開此問題。掃描越界或遇 EOF 時回傳零值 token（Type == EOF）。
func (p *Parser) scanAnnotationClose(annStart int) lexer.Token {
	var zero lexer.Token
	const maxLook = 1024
	depth := 0
	i := annStart
	for n := 0; n < maxLook; n++ {
		t := p.lexer.TokenAt(i)
		if t.Type == lexer.EOF {
			return zero
		}
		switch t.Type {
		case lexer.HASH_LBRACE:
			depth++
		case lexer.RBRACE:
			depth--
			if depth <= 0 {
				// 跳過 `}` 後的空行/換行，取下一個實質 token。
				for m := 0; m < maxLook; m++ {
					i++
					nt := p.lexer.TokenAt(i)
					if nt.Type == lexer.EOF {
						return zero
					}
					if nt.Type != lexer.NEWLINE {
						return nt
					}
				}
				return zero
			}
		}
		i++
	}
	return zero
}

// isFieldTypeStart reports whether tok can begin the type of a `name <type>`
// struct field. Used to confirm that a member following a leading field
// annotation really is a field and not a statement.
func isFieldTypeStart(t lexer.TokenType) bool {
	switch t {
	case lexer.IDENT, lexer.PTR, lexer.MUL, lexer.AND, lexer.QUESTION, lexer.LBRACKET:
		return true
	}
	return false
}

// isStructFieldValueShape reports whether `tok3` (the token right after the
// COLON of a `name : ...` member) begins a struct-literal field VALUE.
//
// This exists because the caller's shape list is a hand-maintained allowlist of
// value shapes, and an incomplete one silently misclassifies the whole `{ ... }`
// as a match block: only the FIRST field is inspected, so
//
//	P { items: [1, 2, 3] }      ; first field value starts with '[' → blockMatch
//	P { name: 'x'  items: [1] } ; first field value is a literal → blockStruct
//
// behaved differently, and the first form reported "'P' is not defined".
// `tok3 == LBRACE` is intentionally excluded: `name : {` is a labelled
// block/match, not a struct literal.
func isStructFieldValueShape(tok3, tok4 lexer.Token) bool {
	switch tok3.Type {
	// Value shapes that can only start an expression, never a match arm.
	case lexer.LBRACKET, lexer.LPAREN, lexer.NOT, lexer.SUB,
		lexer.UNDERSCORE, lexer.FLOAT, lexer.CHAR, lexer.REGEX:
		return true
	}
	// name : <literal> <binop> ...   e.g. 1 + 2, 'a' - 'b' - 'c'
	if isFieldValueStart(tok3.Type) && isBinaryOp(tok4.Type) {
		return true
	}
	// name : <ident>[...]            e.g. arr[0], arr[0..2]
	if tok3.Type == lexer.IDENT && tok4.Type == lexer.LBRACKET {
		return true
	}
	return false
}

// isFieldValueStart reports whether t can begin the value expression of a
// `name : value` struct-literal field.
func isFieldValueStart(t lexer.TokenType) bool {
	switch t {
	case lexer.IDENT, lexer.INT, lexer.FLOAT, lexer.STRING, lexer.CHAR,
		lexer.REGEX, lexer.TRUE, lexer.FALSE, lexer.NIL,
		lexer.LBRACKET, lexer.LPAREN, lexer.NOT, lexer.SUB, lexer.UNDERSCORE:
		return true
	}
	return false
}

// isBinaryOp reports whether t is an infix binary operator.
func isBinaryOp(t lexer.TokenType) bool {
	switch t {
	case lexer.ADD, lexer.SUB, lexer.MUL, lexer.QUO, lexer.MOD,
		lexer.AND, lexer.OR, lexer.XOR, lexer.SHL, lexer.SHR,
		lexer.EQUALS, lexer.NOT_EQUALS, lexer.LESS, lexer.LESS_EQUALS,
		lexer.GREATER, lexer.GREATER_EQUALS, lexer.LAND, lexer.LOR:
		return true
	}
	return false
}

// classifyBlock 分類 `{ body }` 的型別（預測：不消耗 token，只讀 peekToken）
// 必須在 p.peekToken == LBRACE 時呼叫。
// 使用有限預測：檢查 { 後第一個非 NEWLINE token + 第二個 token。
func (p *Parser) classifyBlock() blockType {
	if p.peekToken.Type != lexer.LBRACE {
		return blockUnknown
	}
	// 預測 { 後的第一個非 NEWLINE token（lexer 已在 { 後）
	skip := 0
	for {
		tok := p.look(skip)
		if tok.Type != lexer.NEWLINE {
			break
		}
		skip++
	}
	tok1 := p.look(skip)
	tok2 := p.look(skip + 1)

	// The FIRST member of a struct may carry a field annotation:
	//
	//     holder {
	//         #{inline} p pt
	//     }
	//
	// tok1 is then HASH_LBRACE, which fell through to blockUnknown, so the whole
	// `{ ... }` was parsed as a block statement and the struct was never
	// registered ("'holder' is not defined"). Skip the annotation group and let
	// the annotated member decide. The skip is only accepted when the member
	// that follows has a field-declaration shape, so a statement block that
	// merely starts with an annotation is left untouched.
	if tok1.Type == lexer.HASH_LBRACE {
		if s, t1, t2, ok := p.skipFieldAnnotation(skip); ok {
			if t1.Type == lexer.IDENT && isFieldTypeStart(t2.Type) {
				skip, tok1, tok2 = s, t1, t2
			} else if t1.Type == lexer.IDENT || t1.Type == lexer.NIL {
				// 標籤列舉 / 列舉：變體上方獨立成行 `#{...}` 註解，後接變體名
				// （如 `color { #{a} red, green, blue }`）。否則 tok1 停留於
				// HASH_LBRACE，整個區塊被誤判為 blockUnknown 而解析失敗。
				skip, tok1, tok2 = s, t1, t2
			}
		}
	}

	// 接口合并（體內形式）：首成員是「獨佔一行的裸接口名」。
	//
	//	serialize {
	//	    json
	//	    noml
	//	}
	//
	// struct 欄位要求同行有型別（`a i64` ⇒ tok2=IDENT），C 風格列舉要求逗號
	// （`red,` ⇒ tok2=COMMA），標籤列舉要嘛有裸變體逗號、要嘛帶括號載荷，兩者
	// 都不會出現「裸名 + NEWLINE」，因此本判定不與它們衝突。點號開頭的父接口
	// （`sql.db⏎`）已由下方 case lexer.DOT 覆蓋。
	if tok1.Type == lexer.IDENT && tok2.Type == lexer.NEWLINE {
		return blockIface
	}
	// 空介面體 `name { }`：內容無從取証；語句位置的 `IDENT { }` 別無其他
	// 合法用途（空 struct 字面量作語句是死碼），故判為介面。
	if tok1.Type == lexer.RBRACE {
		return blockIface
	}

	// Tokens that only appear in match arms, not struct/enum/iface
	switch tok1.Type {
	case lexer.UNDERSCORE, lexer.RARROW, lexer.COLON, lexer.LPAREN:
		return blockMatch
	case lexer.INT, lexer.FLOAT, lexer.STRING, lexer.CHAR, lexer.REGEX, lexer.TRUE, lexer.FALSE:
		return blockMatch
	}

	if tok1.Type != lexer.IDENT && tok1.Type != lexer.NIL {
		return blockUnknown
	}
	switch tok2.Type {
	case lexer.COMMA:
		// 首個成員為裸變體（`fail,`）：可能是 C 風格枚舉（blockEnum），也可能是
		// 「首變體為單元變體」的標籤列舉（如 `a-res { fail, ok(v i64) }`）。
		// 於深度 0 掃描是否存在「變體名後接 `(`」的成員來消歧。
		if p.blockHasParenVariant(skip) {
			return blockTaggedEnum
		}
		return blockEnum
	case lexer.HASH_LBRACE:
		// 首個成員後接同行尾隨 `#{...}` 註解，例如 `color { red #{a}, green, blue }`
		// 或 `option { nil #{x}, ok(v i64) }`。tok1 為成員名（IDENT/NIL）、tok2 為
		// HASH_LBRACE 表示成員名後方緊接註解群組；跳過群組後緊接的 token 即為
		// ',' / '}'（C 風格列舉）或 '('（標籤列舉帶括號載荷變體），據以沿用 COMMA
		// 分支的消歧邏輯。skip 仍指向成員名，使 paren 掃描能涵蓋整個區塊。
		//
		// 注意：不能經由 skipFieldAnnotation / look 掃描註解群組——look 在較深前向
		// 偏移會回傳陳舊 token（已驗證 look(5) 直接呼叫得到 COMMA、在深層掃描內卻
		// 得到 NEWLINE，源自 ring-buffer / lexer.TokenAt 的狀態）。改用 lexer 的
		// 「絕對索引」TokenAt 直接掃描：tok1 在 look(skip)，對應絕對索引
		// p.cur+skip+2，故 `#{` 在 p.cur+(skip+1)+2。
		annStart := p.cur + (skip + 1) + 2
		tok2b := p.scanAnnotationClose(annStart)
		// 區塊內容首 token 的絕對索引：p.cur 為列舉名、peekToken 為 `{`，故內容自
		// p.cur+2 起。paren 掃描必須用絕對索引版本（見 blockHasParenVariantAbs 註解）。
		blockStart := p.cur + 2
		switch tok2b.Type {
		case lexer.COMMA, lexer.RBRACE:
			if p.blockHasParenVariantAbs(blockStart) {
				return blockTaggedEnum
			}
			return blockEnum
		case lexer.LPAREN:
			if p.blockIsTaggedEnumWithParens(skip) || p.blockIsTaggedEnumAllParens(skip) {
				return blockTaggedEnum
			}
			return blockIface
		default:
			return blockUnknown
		}
	case lexer.ASSIGN:
		// enum 顯式賦值：Name { VARIANT = value, ... }
		return blockEnum
	case lexer.LPAREN:
		// 區分介面方法 (name(...)) 與帶括號載荷欄位的標籤列舉變體 (ok(v t), err(e str))。
		// 介面每個成員都是 `name(...)`；標籤列舉至少含一個「裸變體」（IDENT/NIL 後
		// 不接 `(`，如 `nil,`）。`#{buildin}` 前置註解亦強制視為標籤列舉。
		if p.blockIsTaggedEnumWithParens(skip) || p.blockIsTaggedEnumAllParens(skip) {
			return blockTaggedEnum
		}
		return blockIface
	case lexer.DOT:
		// Generic-receiver method form: t.method(...)
		// e.g. ord { t.gt(b t) (res bool) }
		return blockIface
	case lexer.RARROW:
		return blockMatch
	case lexer.COLON:
		// Distinguish struct field/literal from match arm
		tok3 := p.look(skip + 2)
		tok4 := p.look(skip + 3)
		// Struct definition: name : type\n (type is IDENT)
		if (tok3.Type == lexer.IDENT || tok3.Type == lexer.PTR) &&
			(tok4.Type == lexer.NEWLINE || tok4.Type == lexer.RBRACE || tok4.Type == lexer.COMMA) {
			return blockStruct
		}
		// Struct literal: name : <literal_value>\n (value is STRING/INT/BOOL/NIL)
		if (tok3.Type == lexer.STRING || tok3.Type == lexer.INT ||
			tok3.Type == lexer.TRUE || tok3.Type == lexer.FALSE || tok3.Type == lexer.NIL) &&
			(tok4.Type == lexer.NEWLINE || tok4.Type == lexer.RBRACE || tok4.Type == lexer.COMMA) {
			return blockStruct
		}
		// Struct literal field with dot expression value: name : .field or name : obj.field
		// Match arms never have "name: .expr" form, so DOT → struct literal.
		if tok3.Type == lexer.DOT {
			return blockStruct
		}
		// Struct literal with expression value: name : <expr> , or name : <expr> }
		// Scan forward to find `,` or `}` (skipping nested brackets); if we hit `->`
		// before any top-level `,`/`}`, it's a match arm. Otherwise it's a struct literal.
		if tok3.Type == lexer.IDENT {
			// Heuristic: only treat as struct literal if tok4 looks like an operator
			// (|, &, ^, +, -, *, /, %, <<, >>) suggesting "name : expr" where expr is
			// a compound expression that will be followed by , or }.
			if tok4.Type == lexer.OR || tok4.Type == lexer.AND || tok4.Type == lexer.XOR ||
				tok4.Type == lexer.ADD || tok4.Type == lexer.SUB || tok4.Type == lexer.MUL ||
				tok4.Type == lexer.QUO || tok4.Type == lexer.MOD ||
				tok4.Type == lexer.SHL || tok4.Type == lexer.SHR {
				return blockStruct
			}
			// Struct literal field with function call value: name : func(args)
			// Match arms never have "name: ident(" form, so LPAREN → struct literal.
			if tok4.Type == lexer.LPAREN {
				return blockStruct
			}
			// Struct literal field with nested struct literal value: name : TypeName{...}
			// Match arms never have "name: ident{" form, so LBRACE → struct literal.
			if tok4.Type == lexer.LBRACE {
				return blockStruct
			}
		}
		// Struct literal: name : <value expression>
		//
		// Only the FIRST field decides how the whole `{ ... }` is classified, and
		// the shapes above only cover bare literals plus a few identifier-led
		// expressions. Every other value shape fell through to blockMatch, so a
		// struct literal whose first field was e.g. `items: [1, 2, 3]` was parsed
		// as a match arm and the struct name was then reported as undefined
		// ("'P' is not defined"). `name : {` is deliberately NOT covered here —
		// that form is a labelled block/match.
		if isStructFieldValueShape(tok3, tok4) {
			return blockStruct
		}
		return blockMatch
	case lexer.EQUALS, lexer.NOT_EQUALS, lexer.LESS, lexer.GREATER,
		lexer.LESS_EQUALS, lexer.GREATER_EQUALS, lexer.LAND, lexer.LOR:
		return blockMatch
	case lexer.LBRACKET:
		// [N]type or []type — struct field with array/slice type (e.g., bytes [16]byte)
		return blockStruct
	case lexer.MUL, lexer.AND, lexer.QUESTION:
		// Field type with a prefix operator: `f *T`, `f &T` (a VIEW borrow) or
		// `f ?T` / `f ?&T`. Without this case the block was classified
		// blockUnknown and the whole `{ ... }` was parsed as a block statement,
		// so the struct was never registered ("'holder' is not defined").
		// `&` is ambiguous with a match arm (`a & b -> ...`), so require the
		// prefix chain to be followed by a type name and then a field
		// terminator (NEWLINE / RBRACE / COMMA), which no match arm has.
		i := skip + 2
		for p.look(i).Type == lexer.MUL || p.look(i).Type == lexer.AND ||
			p.look(i).Type == lexer.QUESTION {
			i++
		}
		t := p.look(i)
		if t.Type != lexer.IDENT && t.Type != lexer.PTR {
			return blockMatch
		}
		switch p.look(i + 1).Type {
		case lexer.NEWLINE, lexer.RBRACE, lexer.COMMA:
			return blockStruct
		case lexer.HASH_LBRACE:
			// 尾隨欄位註解（`f ?T #{inline}`）：註解是合法的欄位結尾，視為欄位。
			return blockStruct
		}
		return blockMatch
	case lexer.IDENT, lexer.NIL:
		// Distinguish struct field (name type\n) from tagged enum variant (name type, ...)
		tok3 := p.look(skip + 2)
		// Type-match binding arm: `v T -> ...` (tok1=bind, tok2=type, tok3=->).
		// Must be checked before the struct-field scan below, which would
		// otherwise walk past the `->` and misclassify the block as blockStruct.
		if tok3.Type == lexer.RARROW {
			return blockMatch
		}
		if tok3.Type == lexer.NEWLINE || tok3.Type == lexer.RBRACE {
			return blockStruct
		}
		// Trailing field annotation: `name type #{...}` — struct field form.
		if tok3.Type == lexer.HASH_LBRACE {
			return blockStruct
		}
		// `name type = value` is a let statement, not a struct field.
		if tok3.Type == lexer.ASSIGN {
			return blockUnknown
		}
		if tok3.Type == lexer.COMMA {
			// Pure tagged enum: read, write, append, ...
			// (struct fields are "name type," — IDENT+IDENT+COMMA, not IDENT+COMMA)
			if tok1.Type == lexer.NIL {
				return blockTaggedEnum
			}
			// For IDENT, need to check if next is COMMA (tagged enum) or IDENT (struct field)
			// peek one more: if IDENT, struct; if COMMA, tagged enum
			// (already at COMMA here means the simple case read, write, ...)
			return blockTaggedEnum
		}
		// 3+ tokens before newline — could be struct with modifier or tagged enum
		// Scan forward to find comma (tagged enum) or newline (struct).
		// For struct fields: pattern is IDENT IDENT , (skip IDENT type, then comma)
		// For tagged enum: pattern is IDENT , (then next IDENT, or end)
		for i := skip + 3; i < skip+30; i++ {
			t := p.look(i)
			// Skip annotation groups `#{...}` — their contents must not be
			// mistaken for struct-field / match-arm tokens.
			if t.Type == lexer.HASH_LBRACE {
				for i < skip+30 && t.Type != lexer.RBRACE {
					i++
					t = p.look(i)
				}
				continue
			}
			if t.Type == lexer.NEWLINE || t.Type == lexer.RBRACE || t.Type == lexer.EOF {
				return blockStruct
			}
			// `->` encountered during the scan means this is a match arm
			// (e.g. type-match binding arm), not a struct field.
			if t.Type == lexer.RARROW {
				return blockMatch
			}
			if t.Type == lexer.COMMA {
				// Look at next: if IDENT, could still be struct (more fields) or tagged enum (more variants)
				// Use the previous token: if previous was IDENT (type-like), it's struct; if previous was IDENT (variant), could be either
				// Heuristic: scan 2 ahead — if IDENT then IDENT after (i.e. ", IDENT IDENT"), it's likely struct
				prev := p.look(i - 1)
				next1 := p.look(i + 1)
				next2 := p.look(i + 2)
				if prev.Type == lexer.IDENT && next1.Type == lexer.IDENT {
					// ", IDENT IDENT" → could be struct field continuation or tagged enum variant with no payload
					// If next2 is COMMA or RBRACE/NEWLINE: tagged enum (variant, ...)
					// If next2 is anything else: ambiguous, but likely struct
					if next2.Type == lexer.COMMA || next2.Type == lexer.RBRACE || next2.Type == lexer.NEWLINE {
						return blockTaggedEnum
					}
					// Otherwise keep scanning — likely struct
				} else {
					return blockTaggedEnum
				}
			}
		}
		return blockUnknown
	default:
		return blockUnknown
	}
}

// blockIsTaggedEnumWithParens 判斷 `name { ... }` 區塊（首個成員形如 `name(...)`）是否
// 實為標籤列舉（變體帶括號載荷欄位），而非介面（方法）。於深度 0 掃描成員名：若出現
// IDENT/NIL 之後不接 `(` 的裸變體（如 `nil,`），即為標籤列舉。`#{buildin}` 前置註解
// 亦強制視為標籤列舉（內建列舉如 option 的載荷由 runtime 提供）。
// start 為 tok1（`{` 後首個非 NEWLINE token）的 look 索引。
func (p *Parser) blockIsTaggedEnumWithParens(start int) bool {
	for _, e := range p.pendingAnnotations {
		if e != nil && e.Key == "buildin" {
			return true
		}
	}
	depth := 0
	for i := start; i < start+200; i++ {
		t := p.look(i)
		switch t.Type {
		case lexer.EOF:
			return false
		case lexer.LPAREN, lexer.LBRACKET, lexer.LBRACE:
			depth++
		case lexer.RPAREN, lexer.RBRACKET:
			depth--
			if depth < 0 {
				return false
			}
		case lexer.RBRACE:
			if depth == 0 {
				return false // 區塊結束，未見裸變體
			}
			depth--
		case lexer.IDENT, lexer.NIL:
			if depth == 0 && p.look(i+1).Type != lexer.LPAREN {
				return true
			}
		}
	}
	return false
}

// blockHasParenVariant 於深度 0 掃描 `name { ... }` 區塊，判斷是否存在「變體名後接 `(`」
// 的成員（如 ok(v i64)）。用於把首個成員為裸變體的區塊（`fail, ok(v i64)`）從
// C 風格枚舉（blockEnum）糾正為標籤列舉（blockTaggedEnum）。
// start 為 tok1 的 look 索引（可為 -1，對應 peekToken）。
func (p *Parser) blockHasParenVariant(start int) bool {
	depth := 0
	for i := start; i < start+200; i++ {
		t := p.look(i)
		switch t.Type {
		case lexer.EOF:
			return false
		case lexer.LPAREN:
			if depth == 0 && i-1 >= -1 {
				if prev := p.look(i - 1); prev.Type == lexer.IDENT || prev.Type == lexer.NIL {
					return true
				}
			}
			depth++
		case lexer.LBRACKET, lexer.LBRACE:
			depth++
		case lexer.RPAREN, lexer.RBRACKET:
			depth--
			if depth < 0 {
				return false
			}
		case lexer.RBRACE:
			if depth == 0 {
				return false
			}
			depth--
		}
	}
	return false
}

// blockHasParenVariantAbs 與 blockHasParenVariant 同語義，但改以 lexer 的「絕對索引」
// 掃描（自區塊內容首 token 的絕對索引 blockStart 起，跳過 COMMENT）。用於已用
// scanAnnotationClose 掃過註解群組之後的消歧：此時 look 的相對偏移可能因 ring-buffer /
// lexer.TokenAt 狀態而回傳陳舊 token，故必須以絕對索引重掃。
func (p *Parser) blockHasParenVariantAbs(blockStart int) bool {
	depth := 0
	var prev lexer.Token
	for i := blockStart; i < blockStart+400; i++ {
		t := p.lexer.TokenAt(i)
		if t.Type == lexer.COMMENT {
			continue
		}
		switch t.Type {
		case lexer.EOF:
			return false
		case lexer.LPAREN:
			if depth == 0 && (prev.Type == lexer.IDENT || prev.Type == lexer.NIL) {
				return true
			}
			depth++
		case lexer.LBRACKET, lexer.LBRACE, lexer.HASH_LBRACE:
			// HASH_LBRACE（`#{`）視為開括號：成員的尾隨註解 `#{...}` 其 `}` 不應被
			// 誤判為區塊結尾。否則帶註解的首個成員會讓掃描在第一個 `}` 就提前結束。
			depth++
		case lexer.RPAREN, lexer.RBRACKET:
			depth--
			if depth < 0 {
				return false
			}
		case lexer.RBRACE:
			if depth == 0 {
				return false
			}
			depth--
		}
		prev = t
	}
	return false
}

// blockIsTaggedEnumAllParens 判斷「所有成員皆為 name(...) 形態」的區塊是標籤列舉還是介面
// （如 `shape { circle(r f64), rect(w f64, h f64) }` vs `enter { enter() }`）。
// 消歧規則（有界確定性前瞻，使用者無需多寫任何東西）：
//   - 任一成員在 `)` 後緊跟 `(`（結果組，如 `t.gt(b t) (res bool)`）→ 介面；
//   - 否則若至少一個成員的參數列表非空（如 `circle(r f64)`）→ 標籤列舉；
//   - 否則（全部為空參數 `name()`）→ 介面。
//
// 即：無結果組的介面方法請使用空參數列表（std 中僅有的介面 enter()/leave() 即如此）。
func (p *Parser) blockIsTaggedEnumAllParens(start int) bool {
	hasNonEmptyParams := false
	for i := start; i < start+200; i++ {
		t := p.look(i)
		switch t.Type {
		case lexer.EOF, lexer.RBRACE:
			return hasNonEmptyParams
		case lexer.LPAREN:
			prev := lexer.Token{}
			if i-1 >= -1 {
				prev = p.look(i - 1)
			}
			if prev.Type != lexer.IDENT {
				continue
			}
			if p.look(i+1).Type != lexer.RPAREN {
				hasNonEmptyParams = true
			}
			// 找匹配的 `)`；其後若緊跟 `(` 則為介面的結果組。
			d := 0
			for k := i; k < i+200; k++ {
				switch p.look(k).Type {
				case lexer.LPAREN:
					d++
				case lexer.RPAREN:
					d--
					if d == 0 {
						if p.look(k+1).Type == lexer.LPAREN {
							return false
						}
						i = k
						goto nextMember
					}
				case lexer.EOF:
					return hasNonEmptyParams
				}
			}
		nextMember:
		}
	}
	return hasNonEmptyParams
}

// classifyBlockAtCurrent 分類 `{ body }` 的型別，當 currentToken == LBRACE 時呼叫。
func (p *Parser) classifyBlockAtCurrent() blockType {
	if p.currentToken.Type != lexer.LBRACE {
		return blockUnknown
	}

	// peekToken is 1st token after {, look(0) is 2nd, look(1) is 3rd, etc.
	var tok1, tok2 lexer.Token
	base := 0 // look offset base for tok1
	if p.peekToken.Type != lexer.NEWLINE {
		tok1 = p.peekToken
		base = -1 // peekToken is before look(0)
		tok2 = p.look(0)
	} else {
		skip := 0
		for {
			t := p.look(skip)
			if t.Type != lexer.NEWLINE {
				tok1 = t
				base = skip
				break
			}
			skip++
		}
		tok2 = p.look(base + 1)
	}

	switch tok1.Type {
	case lexer.UNDERSCORE, lexer.RARROW, lexer.COLON, lexer.LPAREN:
		return blockMatch
	case lexer.INT, lexer.FLOAT, lexer.STRING, lexer.CHAR, lexer.REGEX, lexer.TRUE, lexer.FALSE:
		return blockMatch
	case lexer.NOT:
		// Bare match arm starting with !expr (negated condition),
		// e.g. { ! fs.is-file(filename) -> ... }
		return blockMatch
	case lexer.DOT:
		// Bare match arm starting with .field (self.field access),
		// e.g. { .scheme == 'http' -> ... }
		// But if .field is followed by = (assignment), it's a statement block,
		// not a match arm. e.g. -> { .connected = false ... }
		// A .method() prefix can be either a statement or an arm condition.
		// Scan its balanced call for a top-level -> before deciding.
		if tok2.Type == lexer.IDENT {
			var tok3 lexer.Token
			if base == -1 {
				tok3 = p.look(1)
			} else {
				tok3 = p.look(base + 2)
			}
			if tok3.Type == lexer.ASSIGN {
				return blockUnknown // statement block, not match
			}
			if tok3.Type == lexer.LPAREN {
				depth := 0
				for i := base + 2; i < base+40; i++ {
					t := p.look(i)
					switch t.Type {
					case lexer.LPAREN, lexer.LBRACE, lexer.LBRACKET:
						depth++
					case lexer.RPAREN, lexer.RBRACKET:
						if depth == 0 {
							return blockUnknown
						}
						depth--
					case lexer.RBRACE:
						if depth == 0 {
							return blockUnknown
						}
						depth--
					case lexer.RARROW:
						if depth == 0 {
							return blockMatch
						}
					case lexer.NEWLINE, lexer.EOF:
						if depth == 0 {
							return blockUnknown
						}
					}
				}
				return blockUnknown
			}
		}
		return blockMatch
	case lexer.RBRACE:
		// 空 {} 可能是結構體字面量（如 bigint{}）或空匹配
		// 在表達式上下文中處理為結構體字面量
		if !p.ctx.contains(CTX_MATCH_COND) {
			return blockStruct
		}
		return blockMatch
	}

	if tok1.Type != lexer.IDENT && tok1.Type != lexer.NIL && tok1.Type != lexer.IN {
		return blockUnknown
	}

	switch tok2.Type {
	case lexer.COMMA:
		// 同 classifyBlock：首個成員為裸變體時，掃描是否存在帶括號載荷變體來區分
		// C 風格枚舉與標籤列舉。
		if p.blockHasParenVariant(base) {
			return blockTaggedEnum
		}
		return blockEnum
	case lexer.ASSIGN:
		// enum 顯式賦值：Name { VARIANT = value, ... }
		//
		// ⚠️ 這個回傳值只有在「名稱已經消耗、currentToken 就是 `{`」的呼叫情境下
		// 才有意義，而那種情境下它其實是**死的**：classifyBlockAtCurrent() 的所有
		// 呼叫點只比較 blockMatch / blockStruct / blockUnknown，沒有任何一處比較
		// blockEnum（全 repo 唯一消費 blockEnum 的是 stmt.go 的 classifyBlock()
		// 分支，那是名稱尚未消耗的宣告路徑）。因此宣告形式的判定請一律以
		// classifyBlock() 為準；在**語句位置**的裸 `{` 由 stmt.go 的 LBRACE 分支
		// 強制當成語句區塊（見該處註解）。
		return blockEnum
	case lexer.LPAREN:
		if p.blockIsTaggedEnumWithParens(base) || p.blockIsTaggedEnumAllParens(base) {
			return blockTaggedEnum
		}
		return blockIface
	case lexer.RARROW:
		return blockMatch
	case lexer.COLON:
		// Distinguish struct field/literal from match arm
		var tok3, tok4 lexer.Token
		if base == -1 {
			tok3 = p.look(1)
			tok4 = p.look(2)
		} else {
			tok3 = p.look(base + 2)
			tok4 = p.look(base + 3)
		}
		// Struct definition: name : type\n
		if (tok3.Type == lexer.IDENT || tok3.Type == lexer.PTR) &&
			(tok4.Type == lexer.NEWLINE || tok4.Type == lexer.RBRACE || tok4.Type == lexer.COMMA) {
			return blockStruct
		}
		// Struct literal: name : <literal_value>\n
		if (tok3.Type == lexer.STRING || tok3.Type == lexer.INT ||
			tok3.Type == lexer.TRUE || tok3.Type == lexer.FALSE || tok3.Type == lexer.NIL) &&
			(tok4.Type == lexer.NEWLINE || tok4.Type == lexer.RBRACE || tok4.Type == lexer.COMMA) {
			return blockStruct
		}
		// Struct literal: name : -<int>\n (unary minus on integer literal)
		if tok3.Type == lexer.SUB {
			var tok4b, tok5b lexer.Token
			if base == -1 {
				tok4b = p.look(2)
				tok5b = p.look(3)
			} else {
				tok4b = p.look(base + 3)
				tok5b = p.look(base + 4)
			}
			if tok4b.Type == lexer.INT &&
				(tok5b.Type == lexer.NEWLINE || tok5b.Type == lexer.RBRACE || tok5b.Type == lexer.COMMA) {
				return blockStruct
			}
		}
		// Struct literal field with dot expression value: name : .field or name : obj.field
		// Match arms never have "name: .expr" form, so DOT → struct literal.
		if tok3.Type == lexer.DOT {
			return blockStruct
		}
		// Struct literal with bitwise/arithmetic expression: name : <IDENT> <OP> <IDENT>
		// e.g. mode: o-wronly | o-creat → name: IDENT OR IDENT
		// Without this, the parser falls back to blockMatch and parses the field
		// as the condition of an if-expression.
		if tok3.Type == lexer.IDENT {
			if tok4.Type == lexer.OR || tok4.Type == lexer.AND || tok4.Type == lexer.XOR ||
				tok4.Type == lexer.ADD || tok4.Type == lexer.SUB || tok4.Type == lexer.MUL ||
				tok4.Type == lexer.QUO || tok4.Type == lexer.MOD ||
				tok4.Type == lexer.SHL || tok4.Type == lexer.SHR {
				return blockStruct
			}
			// Struct literal field with function call value: name : func(args)
			// Match arms never have "name: ident(" form, so LPAREN → struct literal.
			if tok4.Type == lexer.LPAREN {
				return blockStruct
			}
			// Struct literal: name : EnumName.Variant ... (then operator, comma, or brace)
			// e.g. mode: FileMode.WRITE | FileMode.CREATE
			//      perm: FilePerm.PERM_600
			if tok4.Type == lexer.DOT {
				var tok5, tok6 lexer.Token
				if base == -1 {
					tok5 = p.look(3)
					tok6 = p.look(4)
				} else {
					tok5 = p.look(base + 4)
					tok6 = p.look(base + 5)
				}
				// name: EnumName.Variant [op] ... → struct literal
				//
				// LPAREN covers `name: recv.method(args)`, e.g.
				//
				//     holder { s str }
				//     h = holder { s: n.to-str() }
				//
				// The arm separator in a match is `:`, so `s: n.to-str()` also
				// *looks* like an arm whose pattern is `s`; the disambiguator is
				// the token after `ident.ident` — a method call can only be a
				// struct-literal field value. Without LPAREN here the block fell
				// through to blockMatch and the struct name was reported as
				// undefined ("'holder' is not defined").
				if tok5.Type == lexer.IDENT {
					if tok6.Type == lexer.LPAREN ||
						tok6.Type == lexer.OR || tok6.Type == lexer.AND || tok6.Type == lexer.XOR ||
						tok6.Type == lexer.ADD || tok6.Type == lexer.SUB || tok6.Type == lexer.MUL ||
						tok6.Type == lexer.QUO || tok6.Type == lexer.MOD ||
						tok6.Type == lexer.SHL || tok6.Type == lexer.SHR ||
						tok6.Type == lexer.NEWLINE || tok6.Type == lexer.RBRACE || tok6.Type == lexer.COMMA {
						return blockStruct
					}
				}
			}
			// Struct literal field with nested struct literal value: name : TypeName{...}
			// Match arms never have "name: ident{" form, so LBRACE → struct literal.
			if tok4.Type == lexer.LBRACE {
				return blockStruct
			}
		}
		// Struct literal: name : <value expression>
		//
		// Only the FIRST field decides how the whole `{ ... }` is classified, and
		// the shapes above only cover bare literals plus a few identifier-led
		// expressions. Every other value shape fell through to blockMatch, so a
		// struct literal whose first field was e.g. `items: [1, 2, 3]` was parsed
		// as a match arm and the struct name was then reported as undefined
		// ("'P' is not defined"). `name : {` is deliberately NOT covered here —
		// that form is a labelled block/match.
		if isStructFieldValueShape(tok3, tok4) {
			return blockStruct
		}
		return blockMatch
	case lexer.DOT:
		// IDENT.method(...) -> ... : method call expression as match arm condition.
		// Scan forward to find RARROW at depth 0 (match arm). If NEWLINE/EOF/RBRACE
		// is encountered at depth 0 first, it's a statement block, not a match.
		depth := 0
		for i := base + 2; i < base+40; i++ {
			t := p.look(i)
			switch t.Type {
			case lexer.LPAREN, lexer.LBRACE, lexer.LBRACKET:
				depth++
			case lexer.RPAREN, lexer.RBRACKET:
				if depth == 0 {
					return blockUnknown
				}
				depth--
			case lexer.RBRACE:
				if depth == 0 {
					return blockUnknown
				}
				depth--
			case lexer.RARROW:
				if depth == 0 {
					return blockMatch
				}
			case lexer.NEWLINE, lexer.EOF:
				if depth == 0 {
					return blockUnknown
				}
			}
		}
		return blockUnknown
	case lexer.NEWLINE:
		// 首成員是「裸名獨佔一行」：在表達式位置它不是合法的 match 臂，也不是
		// struct 欄位宣告。最常見的誤寫是 struct literal 的**第一個**欄位就漏了
		// `: value`（例如 `box { i64` 換行 `a: [] }`）——那個 `i64` 是幽靈欄位，
		// 過去會被當成一個無值的 let 宣告靜默吞掉，連 parseStructLiteral 都進不來。
		// 向後掃到 `name :` 就按 struct literal 解析，讓 parseStructLiteral 以
		// nu59u6hp 報錯；其餘形狀維持原本的 blockUnknown / match 判定。
		if tok1.Type == lexer.IDENT || tok1.Type == lexer.IN {
			prevIdent := false
			for i := base + 2; i < base+40; i++ {
				t := p.look(i)
				switch t.Type {
				case lexer.IDENT:
					prevIdent = true
				case lexer.COLON:
					if prevIdent {
						return blockStruct
					}
					return blockUnknown
				case lexer.RARROW:
					return blockMatch
				case lexer.RBRACE, lexer.EOF:
					return blockUnknown
				case lexer.NEWLINE:
					prevIdent = false
				}
			}
		}
		return blockUnknown
	case lexer.EQUALS, lexer.NOT_EQUALS, lexer.LESS, lexer.GREATER,
		lexer.LESS_EQUALS, lexer.GREATER_EQUALS, lexer.LAND, lexer.LOR:
		return blockMatch
	case lexer.IDENT, lexer.NIL:
		// Distinguish struct field (name type\n) from tagged enum variant (name type, ...)
		tok3 := p.look(base + 2)
		// Type-match binding arm: `v T -> ...` (tok1=bind, tok2=type, tok3=->).
		// Must be checked before the struct-field scan below, which would
		// otherwise walk past the `->` and misclassify the block as blockStruct.
		if tok3.Type == lexer.RARROW {
			return blockMatch
		}
		if tok3.Type == lexer.NEWLINE || tok3.Type == lexer.RBRACE {
			return blockStruct
		}
		// Trailing field annotation: `name type #{...}` — struct field form.
		if tok3.Type == lexer.HASH_LBRACE {
			return blockStruct
		}
		// `name type = value` is a let statement, not a struct field.
		if tok3.Type == lexer.ASSIGN {
			return blockUnknown
		}
		if tok3.Type == lexer.COMMA {
			return blockTaggedEnum
		}
		// 3+ tokens before newline — could be struct with modifier or tagged enum
		// Scan forward to find comma (tagged enum) or newline (struct)
		for i := base + 3; i < base+15; i++ {
			t := p.look(i)
			// Skip annotation groups `#{...}` — their contents must not be
			// mistaken for struct-field / match-arm tokens.
			if t.Type == lexer.HASH_LBRACE {
				for i < base+15 && t.Type != lexer.RBRACE {
					i++
					t = p.look(i)
				}
				continue
			}
			if t.Type == lexer.COMMA {
				return blockTaggedEnum
			}
			// `->` encountered during the scan means this is a match arm
			// (e.g. type-match binding arm), not a struct field.
			if t.Type == lexer.RARROW {
				return blockMatch
			}
			if t.Type == lexer.NEWLINE || t.Type == lexer.RBRACE || t.Type == lexer.EOF {
				return blockStruct
			}
		}
		return blockUnknown
	default:
		// For patterns like `i % 4 == 0 -> ...` or `a + b > 10 -> ...`,
		// scan forward to find RARROW at depth 0 (match arm condition).
		// Also handle `in[i] == ... -> ...` where `in` is the IN keyword
		// used as a parameter name.
		if tok1.Type == lexer.IDENT || tok1.Type == lexer.IN {
			// If tok2 is an opening bracket, start depth at 1 to account
			// for it, since the scan starts AFTER tok2. Without this,
			// patterns like `s[i] > 0 -> ...` are misclassified because
			// the closing `]` is seen at depth 0, returning blockUnknown
			// instead of blockMatch. This causes the bare match block to
			// be parsed incorrectly, leaking subsequent statements to the
			// top level.
			depth := 0
			if tok2.Type == lexer.LPAREN || tok2.Type == lexer.LBRACE || tok2.Type == lexer.LBRACKET {
				depth = 1
			}
			for i := base + 2; i < base+40; i++ {
				t := p.look(i)
				switch t.Type {
				case lexer.LPAREN, lexer.LBRACE, lexer.LBRACKET:
					depth++
				case lexer.RPAREN, lexer.RBRACKET:
					if depth == 0 {
						return blockUnknown
					}
					depth--
				case lexer.RBRACE:
					if depth == 0 {
						return blockUnknown
					}
					depth--
				case lexer.RARROW:
					if depth == 0 {
						return blockMatch
					}
				case lexer.NEWLINE, lexer.EOF:
					if depth == 0 {
						return blockUnknown
					}
				}
			}
		}
		return blockUnknown
	}
}

type parserState struct {
	cur                 int // ring cursor (absolute token index of currentToken)
	peek                int // ring cursor of peekToken
	prevToken           lexer.Token
	ctx                 contextStack                   // snapshot of context stack
	comments            []lexer.Token                  // snapshot of collected comments
	semVarTypes         map[string]*ty.Type            // snapshot of variable type table
	semEnumVariants     map[string][]string            // snapshot of enum variant table
	semDeclaredVars     map[string]bool                // snapshot of declared variable set
	semFuncVarTypes     map[string]map[string]*ty.Type // snapshot of per-function var types
	semFuncDeclaredVars map[string]map[string]bool     // snapshot of per-function declared vars
}

func New(lx *lexer.Lexer) *Parser {
	p := &Parser{
		lexer:           lx,
		tk:              make([]lexer.Token, tokenBufferSize),
		cur:             -1,
		peek:            -1,
		ctx:             contextStack{CTX_GLOBAL},
		warnedSemiEat:   map[int]bool{},
		reportedIllegal: map[string]int{},
		sem:             NewSemanticContext(),
		fmtTrivia:       NewFmtTrivia(),
	}

	p.nextToken()

	return p
}

// setVarType 記錄變數宣告型別到 varDeclTypes。
// varDeclTypes 在 New() 中已初始化，此處無需 nil 檢查。
// 集中管理寫入點，避免散佈的 lazy init 模式。
// When inside a function body (curFuncName != ""), also records in the
// per-function FuncVarTypes map to prevent same-named locals in different
// functions from colliding during lowering.
func (p *Parser) setVarType(name, typ string) {
	// Function-local variables belong in the per-function FuncVarTypes map so
	// that same-named locals in different functions do NOT collide. Writing them
	// into the module-level global VarTypes pollutes it: e.g. function A with a
	// result `(info ?str)` that declares a local `info-opt ?str` would stamp the
	// global VarTypes["info-opt"] = "?str", and function B's independent local
	// `info-opt` (e.g. bound to a `?json` value) would then read that polluted
	// global via FuncVarType's fallback and be mis-typed as `?str`. The global
	// VarTypes is reserved for module-level (top-level) variables, which are
	// declared outside any function body (curFuncName == "").
	if p.curFuncName == "" {
		p.sem.SetVarType(name, typ)
	}
	if p.curFuncName != "" {
		p.sem.SetFuncVarType(p.curFuncName, name, typ)
	}
}

// SetExternSignatures 注入外部（跨文件）函數簽名和 struct 欄位型別，
// 供 parseLetStatement 的型別推斷使用。由 transpiler 在解析前呼叫。
func (p *Parser) SetExternSignatures(funcSigs map[string][]string, methodSigs map[string][]string, structFields map[string]map[string]string) {
	p.externFuncSigs = funcSigs
	p.externMethodSigs = methodSigs
	p.externStructFields = structFields
	if p.funcSignatures == nil {
		p.funcSignatures = make(map[string][]string)
	}
	for k, v := range funcSigs {
		p.funcSignatures[k] = v
	}
	if p.methodSignatures == nil {
		p.methodSignatures = make(map[string][]string)
	}
	for k, v := range methodSigs {
		p.methodSignatures[k] = v
	}
	// 同步快照到語義副表：H0 降糖的 scratch parser 不繼承本 Parser 的簽名表，
	// 需要從 c.sem 讀回內置 / 跨文件簽名來推斷 ?= 解箱後的內部型別（見
	// SemanticContext.ExternFuncSigs 註解）。不覆蓋既有鍵，保持本地優先語義。
	if p.sem != nil {
		if p.sem.ExternFuncSigs == nil {
			p.sem.ExternFuncSigs = make(map[string][]string)
		}
		for k, v := range funcSigs {
			if _, exists := p.sem.ExternFuncSigs[k]; !exists {
				p.sem.ExternFuncSigs[k] = v
			}
		}
		if p.sem.ExternMethodSigs == nil {
			p.sem.ExternMethodSigs = make(map[string][]string)
		}
		for k, v := range methodSigs {
			if _, exists := p.sem.ExternMethodSigs[k]; !exists {
				p.sem.ExternMethodSigs[k] = v
			}
		}
	}
	if p.structFields == nil {
		p.structFields = make(map[string]map[string]string)
	}
	for k, v := range structFields {
		p.structFields[k] = v
	}
	// 同一份欄位表也要進語義副表：H0 的 scratchParser 只能從當前模塊的樹上撿
	// struct 定義，std / 其它模塊的欄位只能從這裡讀（見
	// SemanticContext.ExternStructFields 註解）。不覆蓋既有鍵。
	if p.sem != nil && len(structFields) > 0 {
		if p.sem.ExternStructFields == nil {
			p.sem.ExternStructFields = make(map[string]map[string]string, len(structFields))
		}
		for k, v := range structFields {
			if _, exists := p.sem.ExternStructFields[k]; !exists {
				p.sem.ExternStructFields[k] = v
			}
		}
	}
}

// SetExternEnumVariants 注入外部（跨文件）枚舉型別的變體名列表，
// 供 match desugar 使用，使跨模組枚舉 match 能正確識別型別。
// 由 transpiler 在解析前呼叫。
func (p *Parser) SetExternEnumVariants(enumVariants map[string][]string) {
	p.externEnumVariants = enumVariants
	if p.sem.EnumVariants == nil {
		p.sem.EnumVariants = make(map[string][]string)
	}
	for k, v := range enumVariants {
		if _, exists := p.sem.EnumVariants[k]; !exists {
			p.sem.EnumVariants[k] = v
		}
	}
}

// SetExternVarTypes 注入导入模块的顶层全局变量型别（供主模块解析
// `IMPORTED-ARR[0]` 等索引读取时识别容器型别；不覆盖本地已有声明）。
func (p *Parser) SetExternVarTypes(vars map[string]string) {
	if len(vars) == 0 || p == nil {
		return
	}
	if p.externVarTypes == nil {
		p.externVarTypes = make(map[string]string, len(vars))
	}
	for k, v := range vars {
		if _, exists := p.externVarTypes[k]; !exists {
			p.externVarTypes[k] = v
		}
		if p.sem != nil {
			if _, exists := p.sem.VarTypes[k]; !exists {
				p.sem.SetVarType(k, v)
			}
		}
	}
}

func (p *Parser) saveState() parserState {
	commentsCopy := make([]lexer.Token, len(p.comments))
	copy(commentsCopy, p.comments)
	// 深拷貝類型推斷符號表（位於語義副表 sem 內），避免試探性解析中的寫入
	// 在 restoreState 後污染後續解析。
	varDeclTypesCopy := make(map[string]*ty.Type, len(p.sem.VarTypes))
	for k, v := range p.sem.VarTypes {
		varDeclTypesCopy[k] = v
	}
	enumVariantsCopy := make(map[string][]string, len(p.sem.EnumVariants))
	for k, v := range p.sem.EnumVariants {
		cp := make([]string, len(v))
		copy(cp, v)
		enumVariantsCopy[k] = cp
	}
	declaredVarsCopy := make(map[string]bool, len(p.sem.DeclaredVars))
	for k, v := range p.sem.DeclaredVars {
		declaredVarsCopy[k] = v
	}
	// Deep copy per-function var types
	funcVarTypesCopy := make(map[string]map[string]*ty.Type, len(p.sem.FuncVarTypes))
	for fn, vars := range p.sem.FuncVarTypes {
		cp := make(map[string]*ty.Type, len(vars))
		for k, v := range vars {
			cp[k] = v
		}
		funcVarTypesCopy[fn] = cp
	}
	// Deep copy per-function declared vars
	funcDeclaredVarsCopy := make(map[string]map[string]bool, len(p.sem.FuncDeclaredVars))
	for fn, vars := range p.sem.FuncDeclaredVars {
		cp := make(map[string]bool, len(vars))
		for k, v := range vars {
			cp[k] = v
		}
		funcDeclaredVarsCopy[fn] = cp
	}
	return parserState{
		cur:                 p.cur,
		peek:                p.peek,
		prevToken:           p.prevToken,
		ctx:                 p.ctx.copy(),
		comments:            commentsCopy,
		semVarTypes:         varDeclTypesCopy,
		semEnumVariants:     enumVariantsCopy,
		semDeclaredVars:     declaredVarsCopy,
		semFuncVarTypes:     funcVarTypesCopy,
		semFuncDeclaredVars: funcDeclaredVarsCopy,
	}
}

// lexState 是純前瞻（lookahead）用的輕量狀態快照：只記錄 token 游標與
// comments/ctx 的長度，不深拷貝語義符號表。僅可用於「保證不寫入 sem 表、
// 且 context push/pop 平衡」的掃描式判定（如 isFunctionDefinition）。
type lexState struct {
	cur       int
	peek      int
	prevToken lexer.Token
	nComments int
	ctxDepth  int
}

func (p *Parser) saveLexState() lexState {
	return lexState{
		cur:       p.cur,
		peek:      p.peek,
		prevToken: p.prevToken,
		nComments: len(p.comments),
		ctxDepth:  len(p.ctx),
	}
}

func (p *Parser) restoreLexState(s lexState) {
	p.cur = s.cur
	p.peek = s.peek
	p.currentToken = p.tokAt(s.cur)
	p.peekToken = p.tokAt(s.peek)
	p.prevToken = s.prevToken
	if len(p.comments) > s.nComments {
		p.comments = p.comments[:s.nComments]
	}
	if len(p.ctx) > s.ctxDepth {
		p.ctx = p.ctx[:s.ctxDepth]
	}
}

func (p *Parser) restoreState(state parserState) {
	p.cur = state.cur
	p.peek = state.peek
	// 从 ring 重读 current/peek（回溯后重新推进时注释会由 advanceCollect 重新收集）
	p.currentToken = p.tokAt(p.cur)
	p.peekToken = p.tokAt(p.peek)
	p.prevToken = state.prevToken
	p.ctx = state.ctx
	p.comments = state.comments
	p.sem.VarTypes = state.semVarTypes
	p.sem.EnumVariants = state.semEnumVariants
	p.sem.DeclaredVars = state.semDeclaredVars
	p.sem.FuncVarTypes = state.semFuncVarTypes
	p.sem.FuncDeclaredVars = state.semFuncDeclaredVars
}

// discardDiagnosticsRecordsSince 丟棄自 snapshot（len(p.diags) 的舊值）之後記錄的
// 全部診斷。用於「試探性解析失敗、且呼叫端保證會用另一條路徑重新解析同一段原始碼」
// 的場合：那條路徑會自己重新報錯，試探階段產生的訊息純屬噪音，最壞情況下還是
// **誤報**（例：`{ keys []i64 }` 被試探性地當成裸 match 的臂條件求值，`keys []`
// 成了 IndexExpression、殘留的 `i64` 便撞上後綴 cast 診斷 tlwmf1le）。
//
// 刻意不把這段邏輯放進 restoreState：有呼叫端（如 dot-field 型別宣告的拒絕分支）
// 是「先報錯、再 restoreState 回到行首重建」，若 restoreState 無條件截斷，
// 那條**本來要留下**的診斷會被靜默吞掉。因此回滾必須由呼叫端明確決定
// （同樣的做法見 type.go isFunctionTypeAlias）。
func (p *Parser) discardDiagnosticsRecordsSince(snapshot int) {
	if snapshot >= 0 && snapshot < len(p.diags) {
		p.diags = p.diags[:snapshot]
	}
	// reportedIllegal is a deduplication side table for reportIllegalToken.
	// Roll back its entries alongside the diagnostics they guarded, otherwise
	// the fallback re-parse sees the same ILLEGAL token again and suppresses
	// the only report (e.g. `__x = 5` inside a bare block).
	for key, at := range p.reportedIllegal {
		if at >= snapshot {
			delete(p.reportedIllegal, key)
		}
	}
}

func (p *Parser) nextToken() {
	p.prevToken = p.currentToken
	if p.peek < 0 {
		// 初始状态：cur/peek 均未定位，各自前进并收集注释
		p.cur, p.currentToken = p.advanceCollect(p.cur)
	} else {
		// cur 直接接管 peek 的位置——cur..peek 之间的注释在上一轮
		// 计算 peek 时已收集过，避免重复收集
		p.cur, p.currentToken = p.peek, p.peekToken
	}
	p.peek, p.peekToken = p.advanceCollect(p.cur)
}

// collectDocComments collects all accumulated comment tokens into a CommentGroup
func (p *Parser) collectDocComments() *CommentGroup {
	if len(p.comments) == 0 {
		return nil
	}
	group := commentGroupFromTokens(p.comments)
	p.comments = nil
	return group
}

// commentGroupFromTokens 把收集到的註釋 token 轉成 CommentGroup。
// 與 collectDocComments 相同的轉換，但**不**清空 p.comments —— 供「只取其中一段」
// 的呼叫方使用（例如註解行與目標陳述之間的註釋要掛成目標陳述的 Doc）。
func commentGroupFromTokens(toks []lexer.Token) *CommentGroup {
	if len(toks) == 0 {
		return nil
	}
	group := &CommentGroup{}
	for _, c := range toks {
		comment := &Comment{
			Pos:    posFromToken(c),
			End:    lexer.Position{Line: c.Line, Column: c.Column + len(c.Literal)},
			Kind:   NormalComment,
			Text:   c.Literal,
			Marker: c.Marker,
		}
		group.List = append(group.List, comment)
	}
	group.Start = group.List[0].Pos
	group.End = group.List[len(group.List)-1].End
	return group
}

// takeCommentsBetween 從註釋緩衝取出「位於 (afterLine, beforeLine) 之間」的註釋
// token，並把它們從緩衝移除（其餘原樣保留）。
//
// 用於「註解行與目標陳述之間的註釋屬於同一 node」的歸位（見 parseAnnotationStatement）。
// 以行號判定而非緩衝長度，因為 nextToken 為了算出 peekToken 會預先收集更前方的
// 註釋（advanceCollect），跳過註解群組 `}` 的那一步就已把下一行的註釋收進緩衝。
func (p *Parser) takeCommentsBetween(afterLine, beforeLine int) []lexer.Token {
	if len(p.comments) == 0 {
		return nil
	}
	var taken, keep []lexer.Token
	for _, c := range p.comments {
		if c.Line > afterLine && (beforeLine <= 0 || c.Line < beforeLine) {
			taken = append(taken, c)
			continue
		}
		keep = append(keep, c)
	}
	if len(taken) == 0 {
		return nil
	}
	p.comments = keep
	return taken
}

// setComment sets the Comment field on any Statement that supports it
func setComment(stmt Statement, comment *CommentGroup) {
	if comment == nil || stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *LetStatement:
		s.Comment = comment
	case *ReturnStatement:
		s.Comment = comment
	case *ExpressionStatement:
		s.Comment = comment
	case *FunctionDefinition:
		s.Comment = comment
	case *ForStatement:
		s.Comment = comment
	case *BreakStatement:
		s.Comment = comment
	case *ContinueStatement:
		s.Comment = comment
	case *UseStatement:
		s.Comment = comment
	case *ExportStatement:
		s.Comment = comment
	case *EnumDefinition:
		s.Comment = comment
	case *TaggedEnumDefinition:
		s.Comment = comment
	case *InterfaceDefinition:
		s.Comment = comment
	case *StructDefinition:
		s.Comment = comment
	case *MultiAssignStatement:
		s.Comment = comment
	case *TypeAlias:
		// 類型別名同樣繼承 CommentedNode。漏掉這個分支時，`bytes = []byte ; 說明`
		// 的行內註釋既不會掛到別名上、也不會退化成下一條陳述的 Doc，而是在
		// fmt 重排時**靜默丟失**——註釋是使用者寫下的內容，丟失等同資料遺失。
		s.Comment = comment
	case *EmptyStatement:
		// `...  ; TODO` 的行尾註釋同理：佔位符幾乎總是被寫成「這裡還沒做」，
		// 註釋就是它的全部資訊量，丟掉等於把 TODO 刪了。
		s.Comment = comment
	case *UnwrapAssignStatement:
		// `v ?= expr ; 說明` 的行內註釋。此型別在 setDoc 有分支、在 setComment
		// 卻沒有，於是「同一行尾隨」這一種寫法的註釋誰也掛不上，fmt 重排時
		// **靜默丟失**（寫在上面一行反而不會丢）。註釋是使用者寫下的內容，
		// 丟失等同資料遺失。
		s.Comment = comment
	case *BlockMatchStatement:
		s.Comment = comment
	}
}

// attachInlineComment checks if the first collected comment is on the same line
// as the statement's last token. If so, it's an inline comment — move it to stmt.Comment.
func (p *Parser) attachInlineComment(stmt Statement) {
	p.attachInlineCommentOnLine(stmt, stmtTokenEndLine(stmt))
}

// attachInlineCommentOnLine 把緩衝區中第一條、且位於 line 行上的註釋掛成 stmt 的
// 行內註釋（`stmt ; comment` 的 comment）。
//
// 之所以需要指定行號的變體：尾隨 `#{...}` 群組（`stmt #{ann}`）解析完之後，同一行
// 後方可能還有註釋（`stmt #{ann} ; comment`）。此時 stmtTokenEndLine 可能與實際的
// 尾隨行不同（例如多行值），而尾隨註解群組的 `#{` 行號才是唯一可靠的錨點，故由
// 呼叫方傳入。輸出規範為「語句、註解、註釋」：這條註釋必須留在原行，否則會退化成
// 下一條陳述的 Doc（整條註釋搬到下一行、註解與註釋被拆散）。
func (p *Parser) attachInlineCommentOnLine(stmt Statement, line int) {
	if stmt == nil || line <= 0 || len(p.comments) == 0 {
		return
	}
	if p.comments[0].Line != line {
		return
	}
	setComment(stmt, commentGroupFromTokens(p.comments[:1]))
	p.comments = p.comments[1:]
}

// stmtTokenEndLine returns the line number of the last source token in a
// statement. It delegates to the AST node's EndPos(), which already recurses
// into the correct sub-position (multi-line blocks, calls, struct literals,
// inline bodies, …). The previous hand-maintained per-type switch returned
// START-line tokens for several shapes — LetStatement→Name, FunctionDefinition→
// opening `{`, inline-body ForStatement→the NEWLINE after the body — so a
// trailing same-line comment written on those statements' real end line failed
// attachInlineComment's same-line test and detached onto its own line; for
// inline loop bodies that detach made `no fmt` oscillate (joined <-> split) and
// lose the author's intended binding. This mirrors the identical delegation
// already done in the formatter (see src/fmt/comments.go stmtTokenEndLine).
func stmtTokenEndLine(stmt Statement) int {
	if stmt == nil {
		return 0
	}
	// Defensive: parse-failure nodes can carry a nil Body whose EndPos() would
	// nil-dereference (see tmp/bug-comment/test-type.no SIGSEGV). Fall back to
	// the statement's own token line in that case.
	switch s := stmt.(type) {
	case *FunctionDefinition:
		if s.Body == nil {
			return s.Token.Line
		}
	case *ForStatement:
		if s.Body == nil {
			return s.Token.Line
		}
	}
	// Degenerate nodes (e.g. an empty-body standalone if `cond ->` whose
	// consequence block has no statements and no `}`) report EndPos().Line == 0.
	// For those the statement occupies only its start line, so anchor there;
	// otherwise a trailing same-line comment would fail to attach.
	if line := stmt.EndPos().Line; line > 0 {
		return line
	}
	return stmt.Pos().Line
}

// setDoc sets the Doc field on any Statement that supports it
func setDoc(stmt Statement, doc *CommentGroup) {
	if doc == nil || stmt == nil {
		return
	}
	switch s := stmt.(type) {
	case *LetStatement:
		s.Doc = doc
	case *ReturnStatement:
		s.Doc = doc
	case *ExpressionStatement:
		s.Doc = doc
	case *BlockStatement:
		// 裸 `{ ... }` guard 區塊（statement 位置、無條件）在 parseStatement 的
		// LBRACE 分支直接回傳 BlockStatement；setDoc 若不認識它，區塊上方的
		// doc 註釋會被丟棄（如 path.no 的 `; '.' 必須在 '/' 之後`）。
		s.Doc = doc
	case *FunctionDefinition:
		s.Doc = doc
	case *ForStatement:
		s.Doc = doc
	case *BreakStatement:
		s.Doc = doc
	case *ContinueStatement:
		s.Doc = doc
	case *UseStatement:
		s.Doc = doc
	case *ExportStatement:
		s.Doc = doc
	case *EnumDefinition:
		s.Doc = doc
	case *TaggedEnumDefinition:
		s.Doc = doc
	case *InterfaceDefinition:
		s.Doc = doc
	case *StructDefinition:
		s.Doc = doc
	case *MultiAssignStatement:
		s.Doc = doc
	case *UnwrapAssignStatement:
		// `v ?= expr` 的前置註釋也要掛上，否則 fmt 會把註釋吞掉。
		s.Doc = doc
	case *BlockMatchStatement:
		s.Doc = doc
	case *TypeAlias:
		s.Doc = doc
	case *EmptyStatement:
		// `...` 只有一個 token，所以解析迴圈在算 peekToken 時就已經把同一行後方的
		// 註釋預收進緩衝（nextToken 的 advanceCollect），接著 collectDocComments
		// 把它當成「前置 Doc」交給這裡。位置上它明明在 `...` 之後 ⇒ 它是行內註釋。
		// 不區分的話 `... ; TODO` 會被印成「上面一行註釋 + 下一行 `...`」，並多出
		// 一個空行；更糟的是多數時候 Doc 掛在下一條陳述上、`...` 的 TODO 就搬走了。
		if doc.Start.Line == s.Token.Line {
			s.Comment = doc
		} else {
			s.Doc = doc
		}
	case *AnnotationStatement:
		s.Doc = doc
		if os.Getenv("NOLANG_FMTDBG") != "" && doc != nil {
			fmt.Fprintf(os.Stderr, "[DBG setDoc] AnnotationStatement got doc=%q\n", doc.List[0].Text)
		}
	case *ProcessSpawnStatement:
		// `pr worker(ep)` / `pr { ... }` 上方的註釋同樣要留住：`no fmt` 走
		// SkipLowering，拿到的正是带 `pr` 的糖 AST，丢了 Doc 就等于把用户的
		// 说明整段删掉。
		s.Doc = doc
	case *ExternStatement:
		// FFI 宣告（`#{c}` 前綴）由 parseAnnotationFFIDeclaration 直接產出
		// ExternStatement，主解析迴圈已透過 collectDocComments 把 `#{...}`
		// 上方的註釋群組收進 doc 並呼叫 setDoc；此前 setDoc 不認得
		// ExternStatement，導致這些 Doc 註釋在 `no fmt` 下整組遺失
		// （見 example/sqlite-driver）。現補上，使其與其它宣告同樣保留 Doc。
		s.Doc = doc
	}
}

func (p *Parser) Errors() []string {
	return formatDiags(p.diags, SeverityError)
}

func (p *Parser) peekError(t lexer.TokenType) {
	p.errorf(p.currentToken, "m1yd7r5x", "E_UNEXPECTED_TOKEN",
		"expected next token to be %s, got %s instead",
		t.String(), p.peekToken.Type.String())
}

func dbgLeakState(tag string, prog *Program) {
	bodyLen := -1
	topLets := 0
	for _, st := range prog.Statements {
		if fd, ok := st.(*FunctionDefinition); ok && fd.Name == "txt.from-hex" && fd.Body != nil {
			bodyLen = len(fd.Body.Statements)
		}
		if ls, ok := st.(*LetStatement); ok && ls.Name != nil {
			if ls.Name.Value == "n" || ls.Name.Value == "out2" || ls.Name.Value == "out" {
				topLets++
			}
		}
	}
	fmt.Fprintf(os.Stderr, "[debug-self][%s] from-hex bodyLen=%d topLeakedLets=%d totalTop=%d\n", tag, bodyLen, topLets, len(prog.Statements))
}

// takeModuleDoc 取出檔案開頭的**模組 doc** 註解群組（Program.Doc）。
//
// 判定規則刻意只有兩條，都與「已經在用的寫法」對齊，不引入新語法：
//
//  1. 這一段必須從檔案開頭開始（允許前置空行）。這裡直接從 token 流的索引 0
//     往後掃，而不是看 p.comments：進入 ParseProgram 時註解緩衝裡只有緊鄰
//     前兩個 token 的那一兩行（advanceCollect 遇到 NEWLINE 就停），檔案頭的
//     其餘註解要等 parse 迴圈推進時才陸續收集——所以「檔案開頭那段」這件事
//     只有 token 流說得準。
//  2. 這一段的**第一條無點 doc 錨點行**（`; [arr](#arr)`，見 doclink.go）是它的
//     結尾——含錨點那一行在內、從檔案首行到此為止全部歸模組。錨點記在
//     p.moduleDocEndLine，parse 迴圈隨後把這些行從首個宣告的 Doc 裡剔掉，
//     錨點之後的註解則原樣留給下面的宣告。
//
// 為什麼用「無點錨點」當界線而不是空行：doclink 的既有規則要求錨點是註解群組的
// **最後一行**（「注解在下」，兩端唯一可無歧義定位的端點），模組錨點沿用同一條
// 規則就自然得到「從檔案頭到錨點為止」的區間；而空行在註解緩衝裡根本不是
// token（advanceCollect 只收 COMMENT），靠空行分段會讓 parser 與 docscan 各猜
// 一次，正是 docscan 檔頭警告的那類分歧。用 `.` 區分模組/成員錨點也有語料依據：
// 全庫 2275 條錨點無一例外都帶 `.`（成員），無點錨點是尚未被佔用的命名空間。
//
// 找不到無點錨點時回傳 nil，緩衝與 parse 行為完全不變（舊行為：整段併進首個
// 宣告的 Doc）。
func (p *Parser) takeModuleDoc() *CommentGroup {
	var toks []lexer.Token
	for idx := 0; ; idx++ {
		t := p.tokAt(idx)
		switch t.Type {
		case lexer.NEWLINE:
			continue
		case lexer.COMMENT:
			// 只有普通的 `;` 行能參與（`;;` / `;;block` 的內文行在原始碼裡沒有
			// marker，docscan 端也照同一條規則排除，見 CommentCarriesDocLink）。
			if !CommentCarriesDocLink(t.Marker) {
				return nil
			}
			toks = append(toks, t)
			_, anchor, ok := ParseDocLinkLine(t.Literal)
			if !ok || strings.Contains(anchor, ".") {
				continue
			}
			p.moduleDocEndLine = t.Line
			return commentGroupFromTokens(toks)
		default:
			// 已經走到程式碼（或 EOF）：檔案開頭那段沒有模組錨點。
			return nil
		}
	}
}

// dropCommentsUpTo 回傳一個去掉「行號 <= endLine」註解的新群組。
// 用於把已經掛在 Program.Doc 上的模組註解從首個陳述的 Doc 裡剔除。
func dropCommentsUpTo(cg *CommentGroup, endLine int) *CommentGroup {
	if cg == nil || endLine <= 0 {
		return cg
	}
	kept := &CommentGroup{}
	for _, c := range cg.List {
		if c.Pos.Line > endLine {
			kept.List = append(kept.List, c)
		}
	}
	if len(kept.List) == 0 {
		return nil
	}
	kept.Start = kept.List[0].Pos
	kept.End = kept.List[len(kept.List)-1].End
	return kept
}

// checkExternBlockSolo 報告緊跟在 ExternStatement 之後、缺少自己 `#{c}` 塊的
// 第二個 extern 形宣告。註解語法把 `#{c}` 綁定到**恰好一個**宣告；其後的
// `name = (params) (results)` 行會被語句分派解析成具名函式**型別別名**
// （別名裡的參數名毫無意義），extern 從未註冊，呼叫端只在很後面收到一句
// 莫名的 "unknown callee" [m1rcg000]。在源頭（別名所在行列）直接給出指向
// 真正問題的診斷。判據收窄到「參數/回傳帶名字」——裸型別的 `f = (i64) (i64)`
// 是合法型別別名，不受影響。
func (p *Parser) checkExternBlockSolo(program *Program) {
	for i := 1; i < len(program.Statements); i++ {
		prev, ok := program.Statements[i-1].(*ExternStatement)
		if !ok || prev.Name == nil {
			continue
		}
		ta, ok := program.Statements[i].(*TypeAlias)
		if !ok || ta == nil {
			continue
		}
		ft, ok := ta.Type.(*FunctionType)
		if !ok {
			continue
		}
		named := false
		for _, grp := range [][]*Parameter{ft.Params, ft.Results} {
			for _, prm := range grp {
				if prm != nil && prm.Name != "" {
					named = true
				}
			}
		}
		if !named {
			continue
		}
		p.saveErrorf("cbdecln1",
			"line %d, column %d: each `#{c}` block declares exactly one extern; `%s` looks like a second extern declaration (a `name = (params) (results)` line with no function body) — move it into its own `#{c}` block",
			ta.Token.Line, ta.Token.Column, ta.Name)
	}
}

func (p *Parser) ParseProgram() *Program {
	program := &Program{Statements: []Statement{}}
	// 模組 doc 必須在任何陳述被解析前取走：它只認檔案開頭那段。
	program.Doc = p.takeModuleDoc()
	for p.currentToken.Type != lexer.EOF {
		// 尾隨註解（`stmt #{...}`，與上一條陳述同一行、位於其後方）屬於該陳述。
		// 不攔截的話註解會退化成「下一條陳述的前置註解」，`#{index-out}` 便套用到
		// 錯誤的目標（見 parseBlockStatement 的同名分支）。
		if p.currentToken.Type == lexer.HASH_LBRACE && len(program.Statements) > 0 {
			if prev := program.Statements[len(program.Statements)-1]; prev != nil && (prev.EndPos().Line == p.currentToken.Line || p.annotationImmediatelyTrails()) {
				annLine := p.currentToken.Line
				if trailing := p.parseTrailingAnnotation(); len(trailing) > 0 {
					p.attachAnnotations(prev, trailing)
					// 尾隨註解之後、同一行的註釋仍屬於同一條陳述：輸出規範為
					// 「語句、註解、註釋」，註釋必須留在原行（見
					// attachInlineCommentOnLine），不能退化成下一條陳述的 Doc。
					p.attachInlineCommentOnLine(prev, annLine)
					continue
				}
			}
		}
		doc := p.collectDocComments()
		// 模組 doc 已經掛在 Program.Doc 上，不能再重複成為首個宣告的 Doc。
		doc = dropCommentsUpTo(doc, p.moduleDocEndLine)
		stmt := p.recoverStatement()
		if stmt != nil {
			setDoc(stmt, doc)
			p.attachInlineComment(stmt)
			if os.Getenv("NOLANG_DEBUG_SELF") != "" && strings.Contains(p.Filename, "txt") {
				nm := ""
				switch v := stmt.(type) {
				case *FunctionDefinition:
					nm = v.Name
				case *LetStatement:
					if v.Name != nil {
						nm = v.Name.Value
					}
				}
				fmt.Fprintf(os.Stderr, "[debug-self][parseLoop] %T name=%q bodyLen=%d\n", stmt, nm, func() int {
					if fd, ok := stmt.(*FunctionDefinition); ok && fd.Body != nil {
						return len(fd.Body.Statements)
					}
					return -1
				}())
			}
			program.Statements = append(program.Statements, stmt)
		}
		// 交付多載掃描中已消費的後續同名定義（見 parseAnnotationStatement）。
		if len(p.pendingOverloadDefs) > 0 {
			program.Statements = append(program.Statements, p.pendingOverloadDefs...)
			p.pendingOverloadDefs = nil
		}

		if stmt == nil {
			// 當陳述句為 nil（例如 NEWLINE）時，將 Doc 註釋還原供下一個陳述句使用
			if doc != nil {
				for _, c := range doc.List {
					p.comments = append(p.comments, lexer.Token{
						Type:    lexer.COMMENT,
						Literal: c.Text,
						Marker:  c.Marker,
						Line:    c.Pos.Line,
						Column:  c.Pos.Column,
					})
				}
			}
			p.nextToken()
		}
	}

	// 語義副表：連接 parser 增量推斷結果，並執行獨立 Resolver pass
	// （平台鍵/泛型參數/embed 由註解收尾計算），實現解析/语义分离。
	program.Sem = p.sem
	p.checkExternBlockSolo(program)
	// 排版 trivia 表（formatter 專用，獨立於語義副表）。掛在這裡＝落在
	// SkipLowering 分叉之前，故「含糖給 fmt/LSP」與「降糖給編譯」兩條路徑
	// 都拿得到同一張表。
	program.FmtTrivia = p.fmtTrivia
	if os.Getenv("NOLANG_DEBUG_SELF") != "" && strings.Contains(p.Filename, "txt") {
		dbgLeakState("PRE-Resolve", program)
	}
	ResolveProgram(program)
	p.consumeModuleNativeAnnotation(program)
	p.checkNativeModuleRequirement(program)
	if os.Getenv("NOLANG_DEBUG_SELF") != "" && strings.Contains(p.Filename, "txt") {
		dbgLeakState("POST-Resolve", program)
	}

	// union 別名表：parseTypeAlias 只寫 *Parser.unionMembers，而 parser 實例在
	// ParseProgram 返回後即被丟棄。今天沒問題（lowering 就在同一個 parser 裡），
	// 但降糖搬到 H0 後 H0 只拿到 Program，這張表會整個消失 ⇒ isUnionType 一律回
	// false ⇒ 所有 union match 靜默改走 `x === i32` 執行期比較。故無論是否降糖
	// 都在這裡匯出（兩條分支之前）。
	if p.unionMembers != nil && program.Sem != nil {
		for name, members := range p.unionMembers {
			program.Sem.SetUnionMembers(name, members)
		}
	}

	// Lowering pass：將解析期產出的表層糖節點（SurfaceMatch、UnwrapAssignStatement、
	// GroupedExpression…）展開為核心 AST（IfExpression 鏈等）。必須在 Resolver 之後
	// 執行，因為 desugar 需要 sem 中的類型推斷結果；也必須在拷貝 Warnings 之前執行。
	//
	// 安全索引的證明與局部型別表是解析期 side-table，不是 lowering 產物。
	// 兩條路徑都先建立同一份資料，確保 SkipLowering→ASTToHIR 不會丟掉 HIR 標記。
	// `?` / `??` 兜底展开放在 LowerSurface 内：fmt / LSP 走 SkipLowering 保留
	// 糖节点，编译路径与 SkipLowering+LowerSurface 双路径必须逐位元一致。
	p.prepareInBoundsMetadata(program)
	// LetStatement 推斷型別（`x = a + b` → `?int`、`x = arr[i]` → `?elem`）
	// 同樣是 side-table 事實而非 AST 寫入。兩條路徑都先準備，使 ASTToHIR /
	// checker / formatter 看到與對方同樣的 ?T。See parser/dump/s3_breakdown_test.go
	// typeSynth 桶（24/532）—— 修補後歸零。
	p.prepareInferredTypes(program)
	// 「'->' 臂不可達」診斷：解析期判定（parser/match_warn.go），兩條形態都跑，
	// 且必須在降糖之前——它讀的是 SurfaceMatch 自己的語法欄位。
	p.warnUnreachableMatchArms(program)
	// 快取協定（見 semviews.go 坑 7）：在 LowerSurface 之前拍下解析期
	// FuncVarTypes。ParseProgram 回傳的 program.Sem 仍帶「最終表」（所有編譯
	// 消費者都讀它），但序列化時 detFromSem 只把這份快照放上線；解碼後由
	// BuildSemViews 補跑 lowerProgram 把最終表算回來。
	// SkipLowering 也要拍：該路徑沒有 lowerProgram，快照與最終表本就相同。
	if program.Sem != nil {
		program.Sem.funcVarTypesParsed = cloneFuncVarTypes(program.Sem.FuncVarTypes)
	}
	if !p.SkipLowering {
		p.LowerSurface(program)
	}

	program.TrailingComments = p.collectDocComments()
	program.Warnings = append([]string{}, p.Warnings()...)

	return program
}

// recoverStatement runs parseStatement inside a panic/recover so a deep call
// can abort an unrecoverable statement with (*Parser).fatalf and have the
// Diagnostic recorded here, then the outer loop continues with the next
// statement. Real panics (compiler bugs) are re-raised so they surface in
// tests instead of being swallowed.
func (p *Parser) recoverStatement() (stmt Statement) {
	defer func() {
		if r := recover(); r != nil {
			if pp, ok := r.(*parsePanic); ok {
				p.diags = append(p.diags, *pp.diag)
				stmt = nil
				return
			}
			panic(r)
		}
	}()
	return p.parseStatement()
}

func (p *Parser) saveError(msg string) {
	pos, clean := stripLocPrefix(msg)
	p.addDiagnostic(Diagnostic{
		Filename: p.Filename,
		Pos:      pos,
		Severity: SeverityError,
		Code:     "E_GENERAL",
		Message:  clean,
	})
}

func (p *Parser) saveWarning(msg string) {
	pos, clean := stripLocPrefix(msg)
	p.addDiagnostic(Diagnostic{
		Filename: p.Filename,
		Pos:      pos,
		Severity: SeverityWarning,
		Code:     "W_GENERAL",
		Message:  clean,
	})
}

// saveWarningWithCode 记录一条带指定诊断码的警告（与 saveWarning 相同，但允许
// 指定 Code，便于按码过滤/选择性输出，如高风险的 W_CHAIN_IF）。
func (p *Parser) saveWarningWithCode(code, msg string) {
	pos, clean := stripLocPrefix(msg)
	p.addDiagnostic(Diagnostic{
		Filename: p.Filename,
		Pos:      pos,
		Severity: SeverityWarning,
		Code:     code,
		Message:  clean,
	})
}

func (p *Parser) Warnings() []string {
	return formatDiags(p.diags, SeverityWarning)
}

// WarnSemiSwallow 是「單個 ; 行尾註釋疑似吞掉代碼」警告的穩定診斷碼。
const WarnSemiSwallow = "W_SEMI_EAT"

// WarnChainedIf 是「链式 -> 条件（a -> b -> c）」不推荐写法的警告诊断码。
// 链式 if 容易产生微妙的缩域/作用域问题（曾导致 str.replace-n 静默生成错误
// 代码：尾部语句被错误并入条件块），建议把多个条件用 &&/|| 合并，或改用 { }
// 块写法。lint 提示，不影响编译（修复 parser/lowering 后链式 -> 已能正确嵌套）。
const WarnChainedIf = "W_CHAIN_IF"

// WarningsByCode 返回指定診斷碼的警告訊息（格式化後）。
// 供編譯入口（transpiler/builder）選擇性輸出高危警告（如 W_SEMI_EAT）。
func (p *Parser) WarningsByCode(code string) []string {
	var out []string
	for _, d := range p.diags {
		if d.Severity == SeverityWarning && d.Code == code {
			out = append(out, d.Error())
		}
	}
	return out
}

// skipToStatementEnd advances tokens until a statement boundary is reached.
func (p *Parser) skipToStatementEnd() {
	for p.currentToken.Type != lexer.EOF && !isStatementBoundary(p.currentToken.Type) {
		p.nextToken()
	}
}

func (p *Parser) expectPeek(t lexer.TokenType) bool {
	if p.peekToken.Type == t {
		p.nextToken()
		return true
	}

	p.peekError(t)
	return false
}
