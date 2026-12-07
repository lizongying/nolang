// bounds.go — 靜態「可證明越界安全」索引讀取分析。
//
// 背景：arr/vec/slice 的直接變數索引「讀取」`v[i]` 預設回傳 option<elem>（越界為
// nil），必須被顯式處理（D11：`?=` 上拋 / 值 match / place·block match / 宣告為
// option 綁定 / `_ =` 丟棄）。這一定義**用戶側一律成立**，即使編譯器能證明下標恆落於
// `[0, len)`（D7 最終定案，兩層分離）——用戶仍須寫 option 並解包。
//
// 本檔提供一個**保守**的判定：只有在下列全部成立時，才把一個索引讀取標為
// 「可證明在界內」（in-bounds）——
//
//  1. 基底的長度 `N` 可靜態確定，來源有三（見 staticLen）：
//     a) **定長陣列** `[N]T`（N 為整數字面量）；
//     b) 切片由本作用域頂層 `v []T = with-len(<整數字面量 K>)` 綁定且從未被重寫
//     （sliceFixedLen）；
//     c) **不需要知道 N** —— 下標的上界本身就寫成同一個容器的 `.len()`
//     （`i <- [0..v.len())`，或 `n = v.len()` 後的 `i <- [0..n)`）。此時命題退化為
//     「i < v.len()」，與 codegen 的運行期檢查是同一個式子，只是提前在編譯期成立。
//  2. 下標 `i` 可證明恆在 `[0, N)`：
//     a) 整數字面量 `k` 且 `0 <= k < N`；或
//     b) `i` 恰為「外層 for-range 迴圈變數」，該迴圈形如 `i <- [a..b)`，套用開閉
//     區間後取值區間 `[lo..hi]` 滿足 `lo >= 0 && hi < N`，且迴圈體內從未對 `i`
//     賦值 / 重新宣告 / 被巢狀同名 for-range 重綁。
//
// 判定的用途（D7 兩層分離）：
//   - **內部消除（codegen/MIR）**：可證明安全的讀取，option 包裝與解包在生成碼中
//     被省略（nil 檢查、match 分支消除），這是**不可見的優化**，不改變用戶可見類型。
//   - **診斷降噪**：`rngidx` 等 HINT 在可證明安全處可選擇性降噪（僅影響提示頻率，
//     不影響 idxhndld / optunuse 的正確性判定——用戶側仍需解包）。
//
// 注意：判定結果**不再**影響 isSafeIndexBase / 用戶側類型推斷——in-bounds 讀取
// 照常降級為 option。三方若共用本判定，必須各自只在其「優化 / 提示」層面消費，
// 不得洩漏到用戶側類型。
package parser

import (
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/lizongying/nolang/ty"
)

// arrayStaticLen 解析定長陣列型別字串 `[N]T` → (N, true)。
// 切片 `[]T`（中括號內空）、`vec[T]`、`[?]T`、`[n]T`（n 為識別符）等一律回傳 false，
// 因為其運行期長度無法靜態確定（保守）。
func arrayStaticLen(lt string) (int64, bool) {
	lt = ty.StripOptionRaw(lt)
	if !strings.HasPrefix(lt, "[") {
		return 0, false
	}
	i := strings.Index(lt, "]")
	if i < 0 {
		return 0, false
	}
	inner := lt[1:i]
	if inner == "" {
		return 0, false // 切片 []T
	}
	n, err := strconv.ParseInt(inner, 10, 64)
	if err != nil || n < 0 {
		return 0, false // [?] / [name] / 非數字：保守視為不定長
	}
	return n, true
}

// rangeLiteralBounds 計算 for-range `i <- rng` 實際迭代的下標閉區間 [lo..hi]。
// 僅當 Start/End 皆為整數字面量時回傳 ok。空迴圈（無迭代）回傳 ok 且 lo > hi。
func rangeLiteralBounds(rng *RangeExpression) (lo, hi int64, ok bool) {
	if rng == nil || rng.Start == nil || rng.End == nil {
		return 0, 0, false
	}
	s, isInt := rng.Start.(*IntegerLiteral)
	if !isInt {
		return 0, 0, false
	}
	e, isInt := rng.End.(*IntegerLiteral)
	if !isInt {
		return 0, 0, false
	}
	lo, hi = rangeInterval(s.Value, e.Value, rng.LeftInc, rng.RightInc)
	return lo, hi, true
}

// rangeInterval 把「起點 / 終點 + 開閉性」換算成實際迭代值的閉區間 [lo..hi]。
//
// 🔴 區間是**雙向**的：`start > end` 時不是空迴圈，而是從 start 降序走到 end
// （`[5..2)` 迭代 5、4、3；`[1..0)` 迭代 1）。所以 [lo..hi] 必須涵蓋兩個端點之間
// 的**全部**值，取較大者為 hi。這一點是符號上界證明的致命前提：`i <- [1..v.len())`
// 在空容器上（len == 0）會以 i == 1 執行一次，若把它當成「上界 = len、恆 < len」
// 就會跳過越界檢查去讀第 1 個元素——實測為 trace/BPT trap。
func rangeInterval(start, end int64, leftInc, rightInc bool) (lo, hi int64) {
	if start <= end {
		lo = start
		if !leftInc {
			lo = start + 1
		}
		hi = end
		if !rightInc {
			hi = end - 1
		}
		return lo, hi
	}
	// 降序區間（如 [5..1)）：迭代值從高到低，端點同樣決定取值上下界。
	hi = start
	if !leftInc {
		hi = start - 1
	}
	lo = end
	if !rightInc {
		lo = end + 1
	}
	return lo, hi
}

// boundsRange 是 for-range 迴圈變數的取值區間，兩種形態（`hiBase` 空與否互斥）：
//
//   - 常量：閉區間 `[lo, hi]`，hiBase == ""。
//   - 符號：閉區間 `[lo, base.len()-1]`，即半開區間 `[lo, base.len())`，hiBase == base。
//
// 符號形態存在的理由：`i <- [0..v.len())` 與 `n = v.len()` 之後的 `i <- [0..n)` 是
// 最常見的遍歷寫法，而 `v` 的運行期長度通常靜態未知（切片來自參數 / `with-len(變數)`）。
// 這裡證明的不是「i < 某個常量」，而是「i < v.len()」—— 與 codegen 在越界檢查裡算的
// 是同一個式子，只是提前在編譯期成立，因此那一段檢查可以整段刪掉。
//
// 這個證明比常量形態多兩個前提（都由 rangeBounds 檢查）：
//   - 上界是**同一個容器**的 `.len()`（base 必須等於索引基底的名字）；
//   - 下界必須保證 `<= len`：區間是雙向的，`[lo..len)` 在 `lo > len` 時是降序，
//     迭代值全部越界。所以符號形態只收 `[0..X.len())` 與巢狀 `[i..X.len())`
//     （i 本身以同一個 X.len() 為上界），`[1..n)` 這種帶正下界的寫法不在此列；
//   - 從取長度那一刻到最後一次用 `i` 下標，該容器的長度**不會變短**。
//     長度只會變長是安全的（i < 舊 len <= 新 len），變短才是致命方向，所以只需要
//     排除「縮短」的寫法（見 identMayShrinkLen）。
type boundsRange struct {
	lo     int64  // 取值下界（閉），保證 >= 0
	hi     int64  // 取值上界（閉），僅當 hiBase == "" 時有效
	hiBase string // 非空：上界符號化為 base.len()-1
}

// boundsCtx 記錄當前作用域內每個 for-range 迴圈變數的取值區間。
type boundsCtx map[string]boundsRange

func (c boundsCtx) clone() boundsCtx {
	n := make(boundsCtx, len(c))
	for k, v := range c {
		n[k] = v
	}
	return n
}

// boundsAnalyzer 在一個函數作用域內執行標記遍歷（pass A）。
type boundsAnalyzer struct {
	sem      *SemanticContext
	funcName string
	idxLocal map[string]*ty.Type
	inb      map[*IndexExpression]bool
	// sliceFixedLen：本作用域內「運行期長度可靜態確定」的切片基底 → 其長度。
	// 由 computeSliceFixedLen 在進入每個函數作用域時計算：僅收錄以函數體頂層
	//（無條件）`name []T = with-len(<整數字面量 K>)` 綁定、且在本函數內從未被
	// 重新賦值 / 重新切片 / 多重賦值 / ?= 目標 / for-range 重綁 / 再次 let 绑定的
	// 切片變數。此類變數的 len() 恆等於 K，故 `v[字面量<K]` 可證明在界內。
	sliceFixedLen map[string]int64
	// lenAlias：本作用域內「等於某容器當前長度」的別名 → 容器名（`n = v.len()`）。
	// 由 computeLenAlias 在進入每個函數作用域時計算；條件比 sliceFixedLen 嚴：除了
	// 單一綁定且從未被重寫，還要求被取長度的容器在整個作用域內長度不會變短。
	lenAlias map[string]string
}

// typeOf 取該名稱在「當前函數作用域」的靜態型別，**僅查 idxLocal**（即
// IdxLocalTypes，lower 預掃描所得）。刻意不回退 FuncVarType / 全域 VarTypes：
// 合併 std 的 vet 下，這些回退會被其它模組的同名變數污染（checker.ValidateUnhandledIndex
// 的 isSafeBase 同樣只用 IdxLocalTypes，見其註解）。本分析必須與 isSafeBase 對
// 「何為容器基底」的取值口徑完全一致，否則會出現「codegen 已把該讀取判為 in-bounds
// 並停止 option 降級，但 checker 重新分析時口徑不同 → 未標記 → 誤報 ERROR」。
// 回傳去 `?` 前綴的型別字串（查不到回傳 ""）。
func (a *boundsAnalyzer) typeOf(name string) string {
	if t, ok := a.idxLocal[name]; ok && t.Raw() != "" {
		return ty.StripOptionRaw(t.Raw())
	}
	return ""
}

// resolveIdxLocal 依函數名取 IdxLocalTypes[fn]。合併 std vet 時 AST 裡的函數名可能
// 帶多餘模組前綴（如 "path.path.join"），而 IdxLocalTypes 的鍵是 lower 期記錄的單
// 前綴名（"path.join"）。與 checker.ValidateUnhandledIndex 的 isSafeBase 同口徑：先試
// 原名，再試「去掉第一段前綴」的名字，命中哪個用哪個。
func resolveIdxLocal(sem *SemanticContext, name string) map[string]*ty.Type {
	if sem == nil || sem.IdxLocalTypes == nil {
		return nil
	}
	if m := sem.IdxLocalTypes[name]; m != nil {
		return m
	}
	if i := strings.Index(name, "."); i >= 0 {
		if m := sem.IdxLocalTypes[name[i+1:]]; m != nil {
			return m
		}
	}
	return nil
}

// isContainerBase 報告索引基底是否為「直接變數基底的 arr/vec/slice」（會產生 option
// 讀取的那類）。與 isSafeIndexBase 同口徑：僅 Identifier 基底、容器型別。
func (a *boundsAnalyzer) isContainerBase(e *IndexExpression) bool {
	if e == nil {
		return false
	}
	id, ok := e.Left.(*Identifier)
	if !ok {
		return false
	}
	return containerElemType(a.typeOf(id.Value)) != ""
}

// staticLen 取容器的靜態已知長度：定長陣列 `[N]T` 的 N，或
// `v []T = with-len(<字面量 K>)` 且從未被重寫時的 K。
func (a *boundsAnalyzer) staticLen(name string) (int64, bool) {
	if n, ok := arrayStaticLen(a.typeOf(name)); ok {
		return n, true
	}
	// 型別不是定長陣列（切片 []T / vec）：運行期長度通常未知，保守跳過。
	// 唯一例外——基底由本函數頂層 `v []T = with-len(<整數字面量 K>)` 綁定，
	// 且在函數內從未被重寫（見 sliceFixedLen / computeSliceFixedLen），其 len()
	// 恆等於 K，可用 K 作界內判定基準。
	if k, ok := a.sliceFixedLen[name]; ok && k > 0 {
		return k, true
	}
	return 0, false
}

// mark 在給定 ctx 下判定 e 是否可證明在界內，是則記入 inb。
func (a *boundsAnalyzer) mark(e *IndexExpression, ctx boundsCtx) {
	if !a.isContainerBase(e) {
		return
	}
	id := e.Left.(*Identifier)
	switch idx := e.Index.(type) {
	case *IntegerLiteral:
		if n, ok := a.staticLen(id.Value); ok && idx.Value >= 0 && idx.Value < n {
			a.inb[e] = true
		}
	case *Identifier:
		b, ok := ctx[idx.Value]
		if !ok || b.lo < 0 {
			return
		}
		if b.hiBase != "" {
			// 符號上界：`i < base.len()` 只在基底就是取長度的那個容器時成立。
			// （`i <- [0..v.len())` 配 `w[i]` 無法證明——w 的長度與 v 無關。）
			if b.hiBase == id.Value {
				a.inb[e] = true
			}
			return
		}
		if n, ok := a.staticLen(id.Value); ok && b.hi < n {
			a.inb[e] = true
		}
	}
}

// markExpr 遞迴走訪表達式子樹，標記 in-bounds 讀取。
func (a *boundsAnalyzer) markExpr(e Expression, ctx boundsCtx) {
	switch v := e.(type) {
	case nil:
		return
	case *IndexExpression:
		a.mark(v, ctx)
		a.markExpr(v.Left, ctx)
		a.markExpr(v.Index, ctx)
	case *AssignExpression:
		// Left 為寫入目標（不產生 option 讀取）：仍遞迴其 Index 內層讀取，
		// 但不在此 mark 該寫入節點本身。
		a.markWriteTargetExpr(v.Left, ctx)
		a.markExpr(v.Value, ctx)
	case *InfixExpression:
		a.markExpr(v.Left, ctx)
		a.markExpr(v.Right, ctx)
	case *PrefixExpression:
		a.markExpr(v.Right, ctx)
	case *GroupedExpression:
		a.markExpr(v.Expression, ctx)
	case *CallExpression:
		a.markExpr(v.Function, ctx)
		for _, arg := range v.Arguments {
			a.markExpr(arg, ctx)
		}
	case *DotExpression:
		a.markExpr(v.Receiver, ctx)
	case *ArrayLiteral:
		for _, el := range v.Elements {
			a.markExpr(el, ctx)
		}
	case *SliceExpression:
		a.markExpr(v.Left, ctx)
		if v.Range != nil {
			a.markExpr(v.Range.Start, ctx)
			a.markExpr(v.Range.End, ctx)
		}
	case *IfExpression:
		a.markExpr(v.Condition, ctx)
		a.markBlock(v.Consequence, ctx)
		a.markBlock(v.Alternative, ctx)
	case *SurfaceMatch:
		// place-match 的被匹配表达式（a[1]: { ok -> ... } 中的 a[1]）本身是一
		// 次安全索引读，必须纳入 in-bounds 标记；否则下标写入的零开销消除永远
		// 拿不到 InBounds 旗标（写侧被读侧支配）。臂体内也可能含下标读。
		a.markExpr(v.Matched, ctx)
		for _, arm := range v.Arms {
			a.markBlock(arm.Body, ctx)
		}
	case *ConditionalExpression:
		a.markExpr(v.Condition, ctx)
		a.markExpr(v.Consequence, ctx)
		a.markExpr(v.Alternative, ctx)
	case *CastExpression:
		a.markExpr(v.Expr, ctx)
	}
	// 未列舉的運算式型別：保守略過（不標記 → 不會誤刪）。
}

// markWriteTargetExpr 處理寫入目標（assign-left）。下標寫入 `v[i] = x` 的下標
// **與讀取共用同一個證明**：`v[i]` 能不能證明落在 `[0, len)`，跟這一步是取還是存
// 無關。所以這裡照樣 mark 目標節點本身（歷史上刻意排除，那是把「讀取的證明」
// 當成了「只屬於讀取的證明」），另外遞迴下標與基底的內層讀取。
func (a *boundsAnalyzer) markWriteTargetExpr(e Expression, ctx boundsCtx) {
	if idx, ok := e.(*IndexExpression); ok {
		a.mark(idx, ctx)
		a.markExpr(idx.Index, ctx)
		a.markExpr(idx.Left, ctx)
		return
	}
	a.markExpr(e, ctx)
}

// markStmt 遞迴走訪陳述，維護 for-range 迴圈變數 ctx，標記 in-bounds 讀取。
func (a *boundsAnalyzer) markStmt(s Statement, ctx boundsCtx) {
	switch v := s.(type) {
	case nil:
		return
	case *LetStatement:
		a.markExpr(v.Value, ctx)
	case *ReturnStatement:
		a.markExpr(v.ReturnValue, ctx)
	case *ExpressionStatement:
		a.markExpr(v.Expression, ctx)
	case *MultiAssignStatement:
		for _, t := range v.Targets {
			a.markWriteTargetExpr(t, ctx)
		}
		a.markExpr(v.Value, ctx)
	case *UnwrapAssignStatement:
		a.markWriteTargetExpr(v.Target, ctx)
		a.markExpr(v.Value, ctx)
	case *BlockStatement:
		a.markBlock(v, ctx)
	case *FunctionDefinition:
		a.markFunc(v)
	case *ForStatement:
		a.markFor(v, ctx)
	}
}

func (a *boundsAnalyzer) markBlock(b *BlockStatement, ctx boundsCtx) {
	if b == nil {
		return
	}
	a.markStmts(b.Statements, ctx)
}

func (a *boundsAnalyzer) markStmts(list []Statement, ctx boundsCtx) {
	// 標記各陳述子樹的 in-bounds 讀取（含遞迴進巢狀區塊 / 函數）。
	for _, s := range list {
		a.markStmt(s, ctx)
	}
}

// markFor 處理 for 迴圈：若為「i <- [a..b)」且 i 在迴圈體內未被重寫/重綁，
// 則在走訪迴圈體時把 i 的取值區間加入 ctx（新建 map，避免污染同級其它陳述）。
func (a *boundsAnalyzer) markFor(fs *ForStatement, ctx boundsCtx) {
	if fs.Init != nil {
		a.markStmt(fs.Init, ctx)
	}
	if fs.Condition != nil {
		a.markExpr(fs.Condition, ctx)
	}
	if fs.Update != nil {
		a.markStmt(fs.Update, ctx)
	}
	bodyCtx := ctx
	if it := fs.IterRange; it != nil && it.Variable != "" && it.Range != nil {
		if r, ok := a.rangeBounds(it.Range, ctx, fs.Body); ok {
			// 迴圈體（含巢狀子迴圈頭）若對同名變數赋值 / 重綁，保守放棄此迴圈的
			// 界內推斷（該變數取值不再恆等於迭代值）。
			if !reassignsIdent(fs.Body, it.Variable) {
				bodyCtx = ctx.clone()
				bodyCtx[it.Variable] = r
			}
		}
	}
	a.markBlock(fs.Body, bodyCtx)
}

// rangeBounds 解析 for-range 的取值區間。全部路徑都要求右端**開區間**
// （`[a..b]` 含 b，可能等於 len，不能證明在界內）：
//
//  1. 端點皆字面量：交給 rangeLiteralBounds，得常量閉區間。
//  2. 右端是 `X.len()`（直接寫，或經由 `n = X.len()` 別名），且 X 的長度靜態已知
//     （定長陣列 / `with-len(<字面量>)`）：把 len() 換成那個常量，仍走常量路徑。
//  3. 右端是 `X.len()` 而 X 的長度是運行期值：得符號上界，但下界必須能證明
//     **不超過 X 的長度**（見下方對降序的說明）。
//  4. 其餘：放棄。
func (a *boundsAnalyzer) rangeBounds(rng *RangeExpression, ctx boundsCtx, body *BlockStatement) (boundsRange, bool) {
	if rng == nil || rng.Start == nil || rng.End == nil || rng.RightInc {
		return boundsRange{}, false
	}
	if lo, hi, ok := rangeLiteralBounds(rng); ok {
		return boundsRange{lo: lo, hi: hi}, true
	}
	base, ok := a.lenBaseOf(rng.End)
	if !ok {
		return boundsRange{}, false
	}
	// 2) 長度靜態已知：`v.len()` 就是常量，降序 / 開閉性交給 rangeInterval 處理。
	if start, isLit := literalInt(rng.Start); isLit {
		if n, known := a.staticLen(base); known {
			lo, hi := rangeInterval(start, n, rng.LeftInc, rng.RightInc)
			return boundsRange{lo: lo, hi: hi}, true
		}
	}
	// 3) 運行期長度：只有「下界保證 <= len」才安全。
	//
	// 🔴 區間是雙向的（見 rangeInterval）：`[lo..len)` 在 `lo > len` 時是**降序**，
	// 迭代值 lo、lo-1 …，全部越界；在 `lo == len` 時才是空迴圈。所以「上界 = len-1」
	// 這個假設只在 `lo <= len` 時成立。能靜態證明 `lo <= len` 的只有兩種下界：
	//   - 字面量 0（len 恆 >= 0，且 len == 0 時 start == end 為空迴圈）；
	//   - ctx 裡另一個**同樣以 X.len() 為上界**的迴圈變數（它的取值恆 <= len-1）。
	// 其餘（如 `i <- [1..n)` 的 1）一律放棄——空容器上它會以 i == 1 執行一次，
	// 跳過檢查就是讀越界。
	lo, ok := symbolicLowerBound(rng.Start, ctx, base)
	if !ok {
		return boundsRange{}, false
	}
	if identMayShrinkLen([]Statement{body}, base) {
		return boundsRange{}, false
	}
	return boundsRange{lo: lo, hiBase: base}, true
}

// literalInt 取整數字面量的值。
func literalInt(e Expression) (int64, bool) {
	if v, ok := e.(*IntegerLiteral); ok {
		return v.Value, true
	}
	return 0, false
}

// symbolicLowerBound 判斷符號上界迴圈的下界是否保證 `<= base.len()`，是則回傳一個
// 不超過它的非負常量（只用作下界，取保守值即可）。
func symbolicLowerBound(e Expression, ctx boundsCtx, base string) (int64, bool) {
	switch v := e.(type) {
	case *IntegerLiteral:
		if v.Value == 0 {
			return 0, true
		}
	case *Identifier:
		// 巢狀迴圈：外層變數的取值恆在 [0, base.len())，故它 <= len-1 < len。
		if b, ok := ctx[v.Value]; ok && b.hiBase == base && b.lo >= 0 {
			return b.lo, true
		}
	}
	return 0, false
}

// lenBaseOf 把 `X.len()` / `n`（n 為 `n = X.len()` 的別名）解析成 X。
func (a *boundsAnalyzer) lenBaseOf(e Expression) (string, bool) {
	if b, ok := lenCallBase(e); ok {
		return b, true
	}
	if id, ok := e.(*Identifier); ok {
		if b, ok := a.lenAlias[id.Value]; ok && b != "" {
			return b, true
		}
	}
	return "", false
}

// lenCallBase 報告 e 是否形如 `X.len()`（也接受已廢棄的裸屬性 `X.len`），
// 是則回傳基底名 X。基底必須是裸識別符：`s.buf.len()` 這類欄位接收者不在此列。
func lenCallBase(e Expression) (string, bool) {
	if ce, ok := e.(*CallExpression); ok {
		if len(ce.Arguments) != 0 {
			return "", false
		}
		e = ce.Function
	}
	de, ok := e.(*DotExpression)
	if !ok || de.Property != "len" {
		return "", false
	}
	id, ok := de.Receiver.(*Identifier)
	if !ok || id.Value == "" {
		return "", false
	}
	return id.Value, true
}

// markFunc 為巢狀函數定義建立獨立作用域（型別表、清空外層迴圈 ctx）。
func (a *boundsAnalyzer) markFunc(fd *FunctionDefinition) {
	if fd == nil || fd.Body == nil {
		return
	}
	savedName, savedLocal := a.funcName, a.idxLocal
	savedSliceLen, savedAlias := a.sliceFixedLen, a.lenAlias
	a.idxLocal = resolveIdxLocal(a.sem, fd.Name)
	a.funcName = fd.Name
	a.sliceFixedLen = computeSliceFixedLen(fd.Body.Statements)
	a.lenAlias = computeLenAlias(fd.Body.Statements)
	a.markStmts(fd.Body.Statements, boundsCtx{})
	a.funcName, a.idxLocal = savedName, savedLocal
	a.sliceFixedLen, a.lenAlias = savedSliceLen, savedAlias
}

// reassignsIdent 報告 body 內是否出現對 name 的賦值 / 重新宣告 / for-range 重綁
// （任何會改變其取值的手段）。用泛型走訪，寧多勿少：任何可疑寫入都算。
func reassignsIdent(body *BlockStatement, name string) bool {
	if body == nil {
		return false
	}
	found := false
	walkNodes(body, func(n interface{}) {
		if found {
			return
		}
		switch v := n.(type) {
		case *LetStatement:
			if v.Name != nil && v.Name.Value == name {
				found = true
			}
		case *AssignExpression:
			if id, ok := v.Left.(*Identifier); ok && id.Value == name {
				found = true
			}
		case *UnwrapAssignStatement:
			if v.Name != nil && v.Name.Value == name {
				found = true
			}
			if id, ok := v.Target.(*Identifier); ok && id.Value == name {
				found = true
			}
		case *MultiAssignStatement:
			for _, t := range v.Targets {
				if id, ok := t.(*Identifier); ok && id.Value == name {
					found = true
				}
			}
		case *ForStatement:
			if v.IterRange != nil && v.IterRange.Variable == name {
				found = true
			}
		}
	})
	return found
}

// identMayShrinkLen 報告 nodes 子樹內是否存在可能讓 name 的**長度變短**的寫法。
//
// 用途：符號上界證明（`i <- [0..v.len())`）的前提。長度只增不減時 `i < 舊len`
// 仍然推出 `i < 新len`，所以只需要攔「變短」這一方向；而本分析不區分 push / pop /
// 任意方法呼叫的語義，只認一條保守規則——**除了 `.len()`，任何以 name 為接收者的
// 方法呼叫、把 name 當實參傳出去、以及對 name 本身的賦值 / 重新綁定，都算「可能
// 變短」**。
//
// 🔴 重新綁定在本語言裡是 LetStatement 而不是 AssignExpression：`v = v[0..0]` 解析
// 出來是 `LetStatement{name: v}`（見 `no ast`）。所以 LetStatement 必須算作變短——
// 這一點踩過：漏掉它時 `i <- [0..v.len()) { v[i] ...; v = v[0..0] }` 會被判成界內，
// 跳過檢查後讀到野值（實測印出 6666534976）。呼叫方負責只把「宣告之後」的陳述傳進來，
// 這樣任何 LetStatement 都只能是重新綁定。
//
// 刻意放行的一類（不動 len）：`v[i] = x` 下標寫入改的是元素，len 最多被抬到 idx+1
// （變長，安全）。
func identMayShrinkLen(nodes []Statement, name string) bool {
	if name == "" {
		return true
	}
	shrink := false
	for _, s := range nodes {
		if shrink {
			break
		}
		walkNodes(s, func(n interface{}) {
			if shrink {
				return
			}
			switch v := n.(type) {
			case *LetStatement:
				if v.Name != nil && v.Name.Value == name {
					shrink = true
				}
			case *AssignExpression:
				if id, ok := v.Left.(*Identifier); ok && id.Value == name {
					shrink = true
				}
			case *UnwrapAssignStatement:
				if v.Name != nil && v.Name.Value == name {
					shrink = true
				}
				if id, ok := v.Target.(*Identifier); ok && id.Value == name {
					shrink = true
				}
			case *MultiAssignStatement:
				for _, t := range v.Targets {
					if id, ok := t.(*Identifier); ok && id.Value == name {
						shrink = true
					}
				}
			case *ForStatement:
				if v.IterRange != nil && v.IterRange.Variable == name {
					shrink = true
				}
			case *CallExpression:
				if de, ok := v.Function.(*DotExpression); ok {
					if id, ok := de.Receiver.(*Identifier); ok && id.Value == name && de.Property != "len" {
						shrink = true
					}
				}
				// 當實參傳出去：callee 可能以可寫借用（輸出參數）接收，看不到它做什麼。
				for _, arg := range v.Arguments {
					if id, ok := arg.(*Identifier); ok && id.Value == name {
						shrink = true
					}
				}
			}
		})
	}
	return shrink
}

// InBoundsIndex 是分析結果。
type InBoundsIndex struct {
	// Accesses：可證明在界內的索引**存取**節點集合 —— 讀與寫共用同一個集合，
	// 因為證明是關於「下標落在當前長度內」，與這一步是取還是存無關。
	// 供 codegen/MIR 內部消除與 rngidx 等診斷降噪使用；**不影響**用戶側類型
	// （in-bounds 讀取仍產生 option）。
	Accesses map[*IndexExpression]bool
}

// analyzeFunc 在一個函數作用域上執行分析：markStmts 已就地填妥 inb。
func analyzeFunc(sem *SemanticContext, funcName string, idxLocal map[string]*ty.Type, body *BlockStatement) map[*IndexExpression]bool {
	a := &boundsAnalyzer{
		sem: sem, funcName: funcName, idxLocal: idxLocal,
		inb: map[*IndexExpression]bool{},
	}
	if body != nil {
		a.sliceFixedLen = computeSliceFixedLen(body.Statements)
		a.lenAlias = computeLenAlias(body.Statements)
		a.markStmts(body.Statements, boundsCtx{})
	}
	return a.inb
}

// AnalyzeInBoundsIndex 對整份程式執行分析（含所有函數定義）。供 fmt / checker 使用。
// 型別表取自 program.Sem（IdxLocalTypes / FuncVarTypes / VarTypes），與 lowering
// 期一致。markStmts 走訪時會就地、在正確函數作用域下填妥 inb。
func AnalyzeInBoundsIndex(prog *Program) InBoundsIndex {
	res := InBoundsIndex{Accesses: map[*IndexExpression]bool{}}
	if prog == nil {
		return res
	}
	sem := prog.Sem
	var idxLocal map[string]*ty.Type
	if sem != nil {
		idxLocal = sem.IdxLocalTypes[""]
	}
	a := &boundsAnalyzer{
		sem:      sem,
		funcName: "",
		idxLocal: idxLocal,
		inb:      map[*IndexExpression]bool{},
	}
	a.sliceFixedLen = computeSliceFixedLen(prog.Statements)
	a.lenAlias = computeLenAlias(prog.Statements)
	a.markStmts(prog.Statements, boundsCtx{})
	for k, v := range a.inb {
		res.Accesses[k] = v
	}
	return res
}

// isSliceType 報告型別節點是否為切片 `[]T`。解析器可能以 *SliceType 表示，也可能
// 以 Size 為 nil 的 *ArrayType 表示；兩者皆算切片。定長陣列 `[N]T`（Size 非 nil）
// 由 arrayStaticLen 處理，不在此列。
func isSliceType(t Type) bool {
	switch v := t.(type) {
	case *SliceType:
		return v.Elem != nil
	case *ArrayType:
		return v.Size == nil && v.Elem != nil
	}
	return false
}

// calleeLeafName 取呼叫目標的最後段名稱（去掉模組前綴）：
//   - Identifier "with-len" / "global.with-len" → "with-len"
//   - DotExpression（接收者.方法）→ 屬性名
//
// 合併模式下內建函式可能帶 `global.` 前綴，此處以末段比對。
func calleeLeafName(e Expression) string {
	switch v := e.(type) {
	case *Identifier:
		name := v.Value
		if i := strings.LastIndex(name, "."); i >= 0 {
			name = name[i+1:]
		}
		return name
	case *DotExpression:
		return v.Property
	}
	return ""
}

// withLenLiteral 報告 e 是否為 `with-len(<非負整數字面量>)`，是則回傳該字面量。
// 引數為變數 / 運算式（如 `with-len(content-len)`、`with-len(1 + lb)`）時回傳 false
// ——其長度無法靜態確定。
func withLenLiteral(e Expression) (int64, bool) {
	ce, ok := e.(*CallExpression)
	if !ok || len(ce.Arguments) != 1 || calleeLeafName(ce.Function) != "with-len" {
		return 0, false
	}
	il, ok := ce.Arguments[0].(*IntegerLiteral)
	if !ok || il.Value < 0 {
		return 0, false
	}
	return il.Value, true
}

// computeSliceFixedLen 掃描一個作用域的頂層陳述，回傳「運行期長度可靜態確定」的
// 切片變數名 → 長度。收錄條件（全部成立，任一違反即保守剔除）：
//  1. 頂層（無條件執行，非巢狀區塊內）LetStatement `name []T = with-len(<字面量 K>)`；
//  2. name 在本作用域（含巢狀區塊，且 walkNodes 亦會跨入巢狀函式——皆為保守多剔）
//     只被唯一一條 LetStatement 綁定（nolang 禁止重複宣告，>1 視為遮蔽/衝突而剔除）；
//  3. name 從未被重新賦值（AssignExpression）、多重賦值、?= 目標、for-range 重綁。
//
// 切片傳給函式/內建（如 fs.read）不會改變呼叫端 name 的 len（slice 以 (ptr,len,cap)
// 傳值），故只要變數本身未被重寫，其 len() 恆等於 K，`name[<K]` 即為可證明界內讀取。
func computeSliceFixedLen(stmts []Statement) map[string]int64 {
	candLen := map[string]int64{}
	for _, s := range stmts {
		ls, ok := s.(*LetStatement)
		if !ok || ls.Name == nil || ls.IsSynthetic || ls.Type == nil {
			continue
		}
		if !isSliceType(ls.Type) {
			continue
		}
		k, ok := withLenLiteral(ls.Value)
		if !ok {
			continue
		}
		name := ls.Name.Value
		if _, dup := candLen[name]; dup {
			continue // 頂層重複綁定：保守（下方 letCount 也會剔除）
		}
		candLen[name] = k
	}
	if len(candLen) == 0 {
		return nil
	}
	names := make(map[string]bool, len(candLen))
	for name := range candLen {
		names[name] = true
	}
	letCount, written := collectRebinds(stmts, names)
	out := map[string]int64{}
	for name, k := range candLen {
		if written[name] || letCount[name] != 1 {
			continue
		}
		out[name] = k
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// computeLenAlias 掃描一個作用域的頂層陳述，回傳「len 別名」→ 被取長度的容器
// （`n = v.len()` 給出 n → v）。收錄條件（全部成立）：
//
//  1. 頂層 LetStatement，值是 `X.len()`（`X` 為裸識別符）；
//  2. 別名只被綁定一次且從未被重新賦值（與 computeSliceFixedLen 同口徑）；
//  3. X 在別名**之後**的陳述裡長度不會變短（identMayShrinkLen）——別名之前的
//     重新綁定無害，別名讀的就是那之後的長度。
//
// 有了別名，`i <- [0..n)` 與 `i <- [0..v.len())` 就是同一個證明。
func computeLenAlias(stmts []Statement) map[string]string {
	type aliasCand struct {
		base string
		idx  int
	}
	cand := map[string]aliasCand{}
	for i, s := range stmts {
		ls, ok := s.(*LetStatement)
		if !ok || ls.Name == nil || ls.IsSynthetic {
			continue
		}
		b, ok := lenCallBase(ls.Value)
		if !ok {
			continue
		}
		name := ls.Name.Value
		if name == b {
			continue
		}
		if _, dup := cand[name]; dup {
			continue // 頂層重複綁定：保守（下方 letCount 也會剔除）
		}
		cand[name] = aliasCand{base: b, idx: i}
	}
	if len(cand) == 0 {
		return nil
	}
	names := make(map[string]bool, len(cand))
	for name := range cand {
		names[name] = true
	}
	letCount, written := collectRebinds(stmts, names)
	out := map[string]string{}
	for name, c := range cand {
		if written[name] || letCount[name] != 1 {
			continue
		}
		// 只檢查別名**之後**的陳述：在那之前的重新綁定無害（別名讀的是之後的長度），
		// 之後的任何寫入 / 重新綁定都會讓 `n` 與 `base.len()` 脫鉤。
		if identMayShrinkLen(stmts[c.idx+1:], c.base) {
			continue
		}
		out[name] = c.base
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// collectRebinds 統計 names 裡的每個名字在 stmts 子樹中的宣告次數與「被重寫」標記。
// 供 computeSliceFixedLen / computeLenAlias 共用：宣告次數 != 1 或曾被重寫，都代表
// 該名字的取值不再由唯一那條綁定決定，必須保守剔除。
func collectRebinds(stmts []Statement, names map[string]bool) (letCount map[string]int, written map[string]bool) {
	letCount = map[string]int{}
	written = map[string]bool{}
	for _, s := range stmts {
		walkNodes(s, func(n interface{}) {
			switch v := n.(type) {
			case *LetStatement:
				if v.Name != nil && names[v.Name.Value] {
					letCount[v.Name.Value]++
				}
			case *AssignExpression:
				if id, ok := v.Left.(*Identifier); ok && names[id.Value] {
					written[id.Value] = true
				}
			case *MultiAssignStatement:
				for _, t := range v.Targets {
					if id, ok := t.(*Identifier); ok && names[id.Value] {
						written[id.Value] = true
					}
				}
			case *UnwrapAssignStatement:
				if v.Name != nil && names[v.Name.Value] {
					written[v.Name.Value] = true
				}
				if id, ok := v.Target.(*Identifier); ok && names[id.Value] {
					written[id.Value] = true
				}
			case *ForStatement:
				if v.IterRange != nil && v.IterRange.Variable != "" && names[v.IterRange.Variable] {
					written[v.IterRange.Variable] = true
				}
			}
		})
	}
	return letCount, written
}

// AnalyzInBoundsForFunc 供 lowering 呼叫：在一個函數定義上計算 in-bounds 讀取集合。
// idxLocal 為該函數的「安全索引專用」本地型別表（p.idxLocalTypes[fd.Name]）。
func AnalyzInBoundsForFunc(sem *SemanticContext, fd *FunctionDefinition, idxLocal map[string]*ty.Type) map[*IndexExpression]bool {
	if fd == nil || fd.Body == nil {
		return nil
	}
	return analyzeFunc(sem, fd.Name, idxLocal, fd.Body)
}

// ProvablyInBoundsIndexAccesses 回傳整份程式中「可證明越界安全」的索引存取節點集合
// —— 讀與寫同在一個集合裡，因為證明是關於下標落在當前長度內，與取/存無關。
// 供 checker / MIR 在優化與診斷降噪層面消費（口徑與 codegen 一致），不改變用戶側
// 的 option 消費義務。
func ProvablyInBoundsIndexAccesses(prog *Program) map[*IndexExpression]bool {
	return AnalyzeInBoundsIndex(prog).Accesses
}

// ---- 泛型 AST 走訪（反射）----
//
// 覆蓋所有 AST 節點型別，避免逐型別 switch 遺漏導致「少收集到一個讀取 → 誤判全在
// 界內 → 誤刪註解」的不安全方向。AST 以介面持有子節點、皆為指標，可能共享（DAG），
// 故以指標去重。

// walkFieldCache 按 AST 節點型別緩存「可導出欄位的索引」。
//
// reflect.Type.Field(i) 每次呼叫都構造一個完整的 StructField（含名稱、型別與 tag
// 解析），在大型 AST 上約佔 walkReflect 40% 的取樣時間；AST 節點型別數量有限，
// 因此每個型別只需計算一次，之後直接以索引走訪。
var walkFieldCache sync.Map // reflect.Type -> []int

// exportedFieldIndices 回傳 t 的可導出欄位索引（非導出欄位的 Interface() 會 panic）。
func exportedFieldIndices(t reflect.Type) []int {
	if cached, ok := walkFieldCache.Load(t); ok {
		return cached.([]int)
	}
	idxs := make([]int, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		if t.Field(i).PkgPath == "" {
			idxs = append(idxs, i)
		}
	}
	walkFieldCache.Store(t, idxs)
	return idxs
}

// walkNodes 走訪 root 子樹，對每個可尋址節點（指標背後的值）呼叫 visit(node)。
func walkNodes(root interface{}, visit func(node interface{})) {
	if root == nil || visit == nil {
		return
	}
	seen := map[uintptr]bool{}
	walkReflect(reflect.ValueOf(root), visit, seen)
}

func walkReflect(v reflect.Value, visit func(interface{}), seen map[uintptr]bool) {
	switch v.Kind() {
	case reflect.Ptr:
		if v.IsNil() {
			return
		}
		ptr := v.Pointer()
		if seen[ptr] {
			return
		}
		seen[ptr] = true
		if visit != nil {
			visit(v.Interface())
		}
		walkReflect(v.Elem(), visit, seen)
	case reflect.Interface:
		if v.IsNil() {
			return
		}
		walkReflect(v.Elem(), visit, seen)
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			walkReflect(v.Index(i), visit, seen)
		}
	case reflect.Struct:
		t := v.Type()
		for _, i := range exportedFieldIndices(t) {
			walkReflect(v.Field(i), visit, seen)
		}
	}
}
