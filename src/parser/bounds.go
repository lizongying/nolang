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
//     迭代值全部越界。所以符號形態只收 `[0..X.len())`、巢狀 `[i..X.len())`
//     （i 本身以同一個 X.len() 為上界），以及由早退守衛證明過 `X.len() >= lo`
//     的 `[lo..X.len())`（見 computeLenLower）；
//   - 從取長度那一刻到最後一次用 `i` 下標，該容器的長度**不會變短**。
//     長度只會變長是安全的（i < 舊 len <= 新 len），變短才是致命方向，所以只需要
//     排除「縮短」的寫法（見 identMayShrinkLen）。
type boundsRange struct {
	lo     int64  // 取值下界（閉），保證 >= 0
	hi     int64  // 取值上界（閉），僅當 hiBase == "" 時有效
	hiBase string // 非空：上界符號化為 base.len()-1
	// hiLenOff：上界的偏移，`x <= base.len() + hiLenOff`。零值表示「未設定」，
	// 由 lenOffOf 當作 -1 處理，因此既有的 `hiBase` 形態不必逐處改寫。
	// `while (j < m)` 且 `m <= v.len()-1` 這種仿射形態靠它表達（hiLenOff = -2）。
	hiLenOff int64
}

// lenOffOf 取符號上界的偏移，未顯式設定時視為 -1（`x <= base.len()-1`）。
func (r boundsRange) lenOffOf() int64 {
	if r.hiLenOff == 0 {
		return -1
	}
	return r.hiLenOff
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
	// lenUB：本作用域內「上界可符號化到某容器長度」的別名 → (base, off)，
	// 語義 `name <= base.len() + off`。由 computeLenUB 在進入函數作用域時計算，
	// 收 `n = v.len()`、`last = n - 1`、`m = last - i`（i 恆非負）這條減法鏈。
	// 它把「`while (j < m)` 裡的 `v[j]`」接到 `v.len()` 上，是 read 側界檢查
	// 得以整段刪掉的唯一來源。
	lenUB map[string]lenUBEntry
	// nonNeg：本作用域內取值恆 >= 0 的變數。只收「初值是非負字面量，且此後每次
	// 賦值都是 `self + c`（c >= 0）」這種歸納形態 —— 見 computeNonNeg。
	nonNeg map[string]bool
	// paramTypes：**本函數自己**的參數 / 結果參數型別（名 → 原始型別串）。
	//
	// IdxLocalTypes 只登記函式體內的 `x T = …`，參數不在其中 —— 於是
	// `f = (v []i64) { v[i] }` 這種最常見的形態，typeOf 一律回空、isContainerBase
	// 一律 false，整條界內證明對切片參數從未生效。這裡補的是**本函數簽名**，
	// 不查全域表，所以不存在 typeOf 註解裡擔心的跨模組同名污染。
	paramTypes map[string]string
	// kill 是當前純條件迴圈的受控下標名（`(j < m)` 的 j），非空時
	// markStmtsTracked / markBlock 一旦看到本體改寫它，就撤掉它的區間。
	// 用欄位而非參數傳遞，是因為條件塊的臂體（`a > b -> { … }`）經
	// markExpr → markBlock 遞迴，那條路徑沒有 kill 參數可傳 —— 而臂體裡
	// 恰好就是 `v[j] ?= b` 這種寫側形態。嵌套迴圈靠保存/恢復維持。
	kill string
	// lenLower 是本作用域內「某容器長度的下界」：容器名 → `base.len() >= v`。
	// 來源只有一種 —— 函數體頂層的**早退守衛** `x <= c -> return`
	// （之後 x >= c+1）或 `x < c -> return`（之後 x >= c），x 是容器本身或它的
	// len 別名（`n = v.len()`）。它存在的唯一理由是放行 `i <- [1..n)`：區間是
	// 雙向的，`n == 0` 時 `[1..n)` 降序會以 i == 1 執行一次，所以只有能證明
	// `n >= 1` 時才安全。
	// 由 computeLenLower 在進入函數作用域時計算，且要求守衛排在「任何以該容器
	// 為基底的索引存取」之前 —— 否則守衛之前的迴圈會借用守衛之後才成立的下界。
	lenLower map[string]int64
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
	// 本函數簽名裡的參數 / 結果參數。只查這一層，不回退 FuncVarTypes / VarTypes
	// （那才是跨模組污染的來源）。
	if t, ok := a.paramTypes[name]; ok && t != "" {
		return ty.StripOptionRaw(t)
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
		a.markWithBound(e, id.Value, b)
	case *InfixExpression:
		// `v[i + c]` / `v[i - c]`：把下標的區間整體平移。`+c` 抬高上界（更容易
		// 越界，所以 c 必須是已知非負字面量才能平移），`-c` 同時壓低下界。
		// 這是 `v[j + 1]` 能被證明的唯一入口：`j <= len-2` ⇒ `j+1 <= len-1`。
		if idx.Operator != "+" && idx.Operator != "-" {
			return
		}
		c, ok := literalInt(idx.Right)
		if !ok || c < 0 {
			return
		}
		base, ok := idx.Left.(*Identifier)
		if !ok {
			return
		}
		b, ok := ctx[base.Value]
		if !ok {
			return
		}
		if idx.Operator == "+" {
			b.hiLenOff = b.lenOffOf() + c
			b.lo += c
		} else {
			b.hiLenOff = b.lenOffOf() - c
			b.lo -= c
		}
		if b.lo < 0 {
			return
		}
		a.markWithBound(e, id.Value, b)
	}
}

// markWithBound 用一個已平移好的區間判定 `recv[idx]` 是否在界內。
func (a *boundsAnalyzer) markWithBound(e *IndexExpression, recv string, b boundsRange) {
	if b.hiBase != "" {
		// 符號上界：`i <= base.len() + off`，只有當基底就是取長度的那個容器、
		// 且 off <= -1（即 i <= len-1）時才在界內。
		// （`i <- [0..v.len())` 配 `w[i]` 無法證明——w 的長度與 v 無關。）
		if b.hiBase == recv && b.lenOffOf() <= -1 {
			a.inb[e] = true
		}
		return
	}
	if n, ok := a.staticLen(recv); ok && b.hi < n {
		a.inb[e] = true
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
		a.markBlock(v.Consequence, a.refineCtx(ctx, v.Condition))
		a.markBlock(v.Alternative, ctx)
	case *SurfaceMatch:
		// place-match 的被匹配表达式（a[1]: { ok -> ... } 中的 a[1]）本身是一
		// 次安全索引读，必须纳入 in-bounds 标记；否则下标写入的零开销消除永远
		// 拿不到 InBounds 旗标（写侧被读侧支配）。臂体内也可能含下标读。
		a.markExpr(v.Matched, ctx)
		for _, arm := range v.Arms {
			armCtx := ctx
			// 裸條件塊（`{ cond -> … }`，Matched == nil）：該臂的條件在臂體內成立，
			// 於是可以精化下標範圍。`{ l < n -> { v[l] } }` 這類「先判範圍再取」
			// 的寫法全靠這一條 —— 它不是 while 條件，markWhile 收不到。
			if v.Matched == nil && arm.Condition != nil {
				armCtx = a.refineCtx(ctx, arm.Condition)
			}
			a.markBlock(arm.Body, armCtx)
		}
	case *ConditionalExpression:
		a.markExpr(v.Condition, ctx)
		a.markExpr(v.Consequence, a.refineCtx(ctx, v.Condition))
		a.markExpr(v.Alternative, ctx)
	case *CoalesceExpression:
		// `opt ?? fallback` / `opt ? fallback` 未降糖時仍包著左右子式；兩側都是
		// 可被證明界內的讀取來源（如迴圈內的 `all[i] ?? ''`）。漏掉這支會讓
		// fresh parse（糖態）沒有 IndexInBounds，而快取重建（已展開成
		// `__co_N = all[i]`）有，語義副表對拍分叉。
		a.markExpr(v.Left, ctx)
		a.markExpr(v.Right, ctx)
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
	// 走 tracked 版本：區塊內的單名綁定會為後續陳述擴充 ctx，while 的
	// 受控下標被改寫時也會立刻撤掉區間。條件塊的臂體正是靠這一條拿到
	// `__idx_11_18 = j` 的別名 —— 寫側 `v[j] ?= b` 降糖時把下標緩存成
	// 合成變數，不跟進這層綁定，寫側的界檢查就永遠消不掉。
	a.markStmtsTracked(b.Statements, ctx, a.kill)
}

func (a *boundsAnalyzer) markStmts(list []Statement, ctx boundsCtx) {
	a.markStmtsTracked(list, ctx, "")
}

// markStmtsTracked 逐條標記；`kill` 非空時，遇到任何改寫該名字的陳述就撤掉它的
// 區間（while 迴圈體的語義：條件給的區間只在「還沒被本體改寫」之前成立）。
// 另外，`name = <以 ctx 裡的區間為基礎的仿射式>` 會為**後續陳述**擴充 ctx ——
// 每次擴充都換一個新 map，因此只影響本區塊的後半段，不會污染同級 / 上層。
func (a *boundsAnalyzer) markStmtsTracked(list []Statement, ctx boundsCtx, kill string) { // 標記各陳述子樹的 in-bounds 讀取（含遞迴進巢狀區塊 / 函數）。
	for _, s := range list {
		a.markStmt(s, ctx)
		if kill != "" {
			if _, live := ctx[kill]; live && stmtAssignsIdent(s, kill) {
				delete(ctx, kill)
			}
		}
		if name, val, ok := singleBinding(s); ok && name != "" && name != kill {
			if b, ok := a.affineOf(val, ctx); ok {
				nc := ctx.clone()
				nc[name] = b
				ctx = nc
			} else if _, live := ctx[name]; live {
				// 重新綁定但推不出新的區間（`j ?= j - 10`、`j = 0`）：舊區間作廢。
				//
				// 🔴 不撤掉就是**越界**：`j = i` 給出「j 恆在 [0, len-1]」，若之後
				// `j ?= j - 10` 把 j 推到負值，而 affineOf 因為新下界 < 0 拒絕更新，
				// 陳舊區間會留在 ctx 裡，於是 `v[j]` 被證明在界內、跳過檢查後讀寫
				// 負下標。這裡是「證明失效」而非「證明更弱」的分界，必須撤。
				nc := ctx.clone()
				delete(nc, name)
				ctx = nc
			}
		} else if name := invalidatingTarget(s); name != "" {
			// 多重賦值 / 目標為識別符的 `?=`：同樣無法重新推導，撤掉舊區間。
			if _, live := ctx[name]; live {
				nc := ctx.clone()
				delete(nc, name)
				ctx = nc
			}
		}
	}
}

// invalidatingTarget 取一條陳述裡「被寫入、但 singleBinding 認不出來」的識別符名。
// 目前只有多重賦值的目標與 `x ?= …` 的識別符 Target 兩種。
func invalidatingTarget(s Statement) string {
	switch v := s.(type) {
	case *MultiAssignStatement:
		for _, t := range v.Targets {
			if id, ok := t.(*Identifier); ok && id.Value != "" {
				return id.Value
			}
		}
	case *UnwrapAssignStatement:
		if v.Name == nil {
			if id, ok := v.Target.(*Identifier); ok && id.Value != "" {
				return id.Value
			}
		}
	}
	return ""
}

// affineOf 解析「以 ctx 裡某個區間為基礎的仿射式」：`x`、`x + c`、`x - c`
// （c 為非負字面量）。回傳平移後的區間。
func (a *boundsAnalyzer) affineOf(e Expression, ctx boundsCtx) (boundsRange, bool) {
	switch v := e.(type) {
	case *Identifier:
		b, ok := ctx[v.Value]
		return b, ok
	case *GroupedExpression:
		return a.affineOf(v.Expression, ctx)
	case *InfixExpression:
		if v.Operator != "+" && v.Operator != "-" {
			return boundsRange{}, false
		}
		c, ok := literalInt(v.Right)
		if !ok || c < 0 {
			return boundsRange{}, false
		}
		b, ok := a.affineOf(v.Left, ctx)
		if !ok {
			return boundsRange{}, false
		}
		if v.Operator == "+" {
			b.hiLenOff = b.lenOffOf() + c
			b.lo += c
		} else {
			b.hiLenOff = b.lenOffOf() - c
			b.lo -= c
		}
		if b.lo < 0 {
			return boundsRange{}, false
		}
		return b, true
	}
	return boundsRange{}, false
}

// singleBinding 取一條「單名綁定」陳述的 (名字, 右式)：`name = <expr>` 與
// `name ?= <expr>`。其餘形態（索引 / 欄位目標、多重賦值）一律回 false。
//
// 合成的下標緩存 `__idx_<line>_<col> = <下標式>` 也要收：`v[j] ?= b` 在降糖時
// 把下標求值一次存進它（避免讀寫各算一次下標），之後的 store 用的是
// `v[__idx_…]`。不跟進這條綁定，寫側就永遠拿不到 `j <= len-2` 這個事實 ——
// 讀側卻拿得到，於是同一行程式碼出現「讀免費、寫收費」的落差。
func singleBinding(s Statement) (string, Expression, bool) {
	switch v := s.(type) {
	case *LetStatement:
		if v.Name != nil && v.Name.Value != "" && (!v.IsSynthetic || strings.HasPrefix(v.Name.Value, "__idx_")) {
			return v.Name.Value, v.Value, true
		}
	case *UnwrapAssignStatement:
		if v.Name != nil && v.Name.Value != "" {
			return v.Name.Value, v.Value, true
		}
	}
	return "", nil, false
}

// stmtAssignsIdent 報告單條陳述（含其整棵子樹）是否改寫 name。
func stmtAssignsIdent(s Statement, name string) bool {
	found := false
	walkNodes(s, func(n interface{}) {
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
	if fs.IterRange != nil && fs.IterRange.Variable != "" && fs.IterRange.Range != nil {
		bodyCtx := ctx
		if r, ok := a.rangeBounds(fs.IterRange.Range, ctx, fs.Body); ok {
			// 迴圈體（含巢狀子迴圈頭）若對同名變數赋值 / 重綁，保守放棄此迴圈的
			// 界內推斷（該變數取值不再恆等於迭代值）。
			if !reassignsIdent(fs.Body, fs.IterRange.Variable) {
				bodyCtx = ctx.clone()
				bodyCtx[fs.IterRange.Variable] = r
			}
		}
		a.markBlock(fs.Body, bodyCtx)
		return
	}
	a.markWhile(fs, ctx)
}

// markWhile 處理 `(cond) { body }` 這種純條件迴圈。
//
// 只認一種條件：`<var> < <expr>`，且 `<expr>` 的上界能符號化到某容器的長度
// （`n = v.len()` / `last = n - 1` / `m = last - i` 這條減法鏈，見 computeLenUB）。
// 於是迴圈頭給出 `var <= base.len() + off - 1`，`off <= 0` 時 `base[var]` 就在界內。
//
// 兩個必須把關的方向：
//   - `var` 必須恆非負（computeNonNeg），否則 `var` 取到負值時 `base[var]` 會往
//     下越界，而 `var < len` 這個比較是無號的，擋不住；
//   - 迴圈體一旦改寫 `var`，區間立刻作廢（見 markStmtsTracked 的 kill）——
//     `j ?= j + 1` 之後的 `v[j]` 不再有 `j < m` 這個事實。
func (a *boundsAnalyzer) markWhile(fs *ForStatement, ctx boundsCtx) {
	if fs.Body == nil {
		return
	}
	var (
		name string
		rng  boundsRange
	)
	if id, e, ok := whileCondLT(fs.Condition); ok && a.nonNeg[id] {
		if en, ok := a.symUB(e); ok && en.off <= 0 && !identMayShrinkLen(fs.Body.Statements, en.base) {
			// `id < E` 且 `E <= base.len()+off` ⇒ `id <= base.len()+off-1`。
			name = id
			rng = boundsRange{lo: 0, hiBase: en.base, hiLenOff: en.off - 1}
		}
	}
	bodyCtx := ctx
	if name != "" {
		bodyCtx = ctx.clone()
		bodyCtx[name] = rng
	}
	saved := a.kill
	a.kill = name
	a.markStmtsTracked(fs.Body.Statements, bodyCtx, name)
	a.kill = saved
}

// whileCondLT 把 `X < E` 拆成 (X, E)。只收裸識別符在左、嚴格小於。
func whileCondLT(cond Expression) (string, Expression, bool) {
	for {
		g, ok := cond.(*GroupedExpression)
		if !ok {
			break
		}
		cond = g.Expression
	}
	inf, ok := cond.(*InfixExpression)
	if !ok || inf.Operator != "<" {
		return "", nil, false
	}
	id, ok := inf.Left.(*Identifier)
	if !ok || id.Value == "" {
		return "", nil, false
	}
	return id.Value, inf.Right, true
}

// symUB 解析 `<expr> <= base.len() + off`。來源是 computeLenUB 的減法鏈。
func (a *boundsAnalyzer) symUB(e Expression) (lenUBEntry, bool) {
	for {
		g, ok := e.(*GroupedExpression)
		if !ok {
			break
		}
		e = g.Expression
	}
	if b, ok := lenCallBase(e); ok {
		return lenUBEntry{base: b, off: 0}, true
	}
	if id, ok := e.(*Identifier); ok {
		if en, ok := a.lenUB[id.Value]; ok {
			return en, true
		}
	}
	return lenUBEntry{}, false
}

// refineCtx 把一條「成立時才進得來」的條件加進 ctx。只在 If / 條件塊的**臂體**
// 裡使用，而且只加真值方向的事實：`A && B` 兩者都成立，`A || B` 一無所獲。
//
// 目前只認 `X < E` / `X <= E`，且 E 能符號化到某容器的長度。這正是
//
//	{ l < n -> { lv ?= v[l] } }
//
// 這種「先判範圍、再取下標」的寫法 —— 它和 markWhile 是同一條推理，差別只在事實
// 來自臂的條件而不是迴圈頭。noleetcode 堆排序的 `l < n` / `rr < n` 就是後者。
//
// 🔴 兩個保守方向：`off` 必須嚴格小於 0（`X <= base.len()` 推不出「在界內」，
// 而 boundsRange 的 hiLenOff 零值被當成 -1，表達不了 0，所以直接放棄）；
// 名字的恆非負必須另有來源（ctx 已有的下界，或守衛 / computeNonNeg）。
func (a *boundsAnalyzer) refineCtx(ctx boundsCtx, cond Expression) boundsCtx {
	for {
		g, ok := cond.(*GroupedExpression)
		if !ok {
			break
		}
		cond = g.Expression
	}
	inf, ok := cond.(*InfixExpression)
	if !ok {
		return ctx
	}
	if inf.Operator == "&&" {
		return a.refineCtx(a.refineCtx(ctx, inf.Left), inf.Right)
	}
	if inf.Operator != "<" && inf.Operator != "<=" {
		return ctx
	}
	id, ok := inf.Left.(*Identifier)
	if !ok || id.Value == "" {
		return ctx
	}
	en, ok := a.symUB(inf.Right)
	if !ok || en.base == "" {
		return ctx
	}
	off := en.off
	if inf.Operator == "<" {
		off--
	}
	if off >= 0 {
		return ctx
	}
	lo := int64(0)
	if b, ok := ctx[id.Value]; ok {
		lo = b.lo
	} else if !a.nonNeg[id.Value] {
		return ctx
	}
	nc := ctx.clone()
	nc[id.Value] = boundsRange{lo: lo, hiBase: en.base, hiLenOff: off}
	return nc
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
	// 這個假設只在 `lo <= len` 時成立。能靜態證明 `lo <= len` 的有三種下界：
	//   - 字面量 0（len 恆 >= 0，且 len == 0 時 start == end 為空迴圈）；
	//   - ctx 裡另一個**同樣以 X.len() 為上界**的迴圈變數（它的取值恆 <= len-1）；
	//   - 字面量 lo，但早退守衛已證明 `X.len() >= lo`（computeLenLower）——
	//     `i <- [1..n)` 全靠這一條。
	// 其餘（如 `i <- [gap..n)` 的運行期 gap）一律放棄——空容器上它會以降序執行，
	// 跳過檢查就是讀越界。
	lo, ok := symbolicLowerBound(rng.Start, ctx, base, a.lenLower[base])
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
//
// baseLower 是 `base.len()` 的已知下界（computeLenLower 從早退守衛取得，0 表示未知）。
// 它放行的是 `i <- [1..n)` 這種**帶正下界**的寫法：插入排序、希爾排序、`for i = 1`
// 這類「跳過首元素」的遍歷全都長這樣，而它們之前一律因為「下界 1 可能大於 len，
// 區間降序會以 i == 1 越界」被整條否掉。有了 `n >= 1` 這個事實，`1 <= len` 成立，
// 區間必為升序（或空），`i` 恆 < len。
func symbolicLowerBound(e Expression, ctx boundsCtx, base string, baseLower int64) (int64, bool) {
	switch v := e.(type) {
	case *IntegerLiteral:
		if v.Value == 0 {
			return 0, true
		}
		// 正下界：`k <= base.len()` 由守衛保證時才收。
		if v.Value > 0 && v.Value <= baseLower {
			return v.Value, true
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
	savedUB, savedNN := a.lenUB, a.nonNeg
	savedLower := a.lenLower
	a.idxLocal = resolveIdxLocal(a.sem, fd.Name)
	a.funcName = fd.Name
	seed := a.loadScopeFacts(fd.Body.Statements)
	savedPT := a.paramTypes
	a.paramTypes = signatureTypes(fd)
	a.markStmts(fd.Body.Statements, seed)
	a.funcName, a.idxLocal = savedName, savedLocal
	a.sliceFixedLen, a.lenAlias = savedSliceLen, savedAlias
	a.lenUB, a.nonNeg = savedUB, savedNN
	a.lenLower = savedLower
	a.paramTypes = savedPT
}

// loadScopeFacts 在進入一個作用域時把四張表算齊，回傳函數體的初始 ctx。
//
// 順序有依賴，不能換：
//
//	lenAlias  → lenUB（綁定鏈）→ 守衛事實（會就地擴充 lenUB）→ nonNeg（吃守衛
//	給的非負性，並沿綁定做不動點）→ 初始 ctx（守衛給的「已驗證下標」）
func (a *boundsAnalyzer) loadScopeFacts(stmts []Statement) boundsCtx {
	a.sliceFixedLen = computeSliceFixedLen(stmts)
	a.lenAlias = computeLenAlias(stmts)
	a.lenUB = computeLenUB(stmts)
	if a.lenUB == nil {
		a.lenUB = map[string]lenUBEntry{}
	}
	gf := collectGuardFacts(stmts, a.lenAlias, a.lenUB)
	var seedNonNeg map[string]bool
	a.lenLower = nil
	if gf != nil {
		a.lenLower = gf.lenLower
		seedNonNeg = gf.nonNeg
	}
	a.nonNeg = computeNonNeg(stmts, seedNonNeg)
	return gf.rangeSeed(a.nonNeg)
}

// signatureTypes 收集函數簽名裡的名字 → 原始型別串（參數 + 結果參數）。
func signatureTypes(fd *FunctionDefinition) map[string]string {
	if fd == nil {
		return nil
	}
	out := map[string]string{}
	add := func(ps []*Parameter) {
		for _, p := range ps {
			if p == nil || p.Name == "" || p.Name == "_" || p.Type == nil {
				continue
			}
			if r := p.Type.String(); r != "" {
				out[p.Name] = r
			}
		}
	}
	add(fd.Parameters)
	add(fd.Results)
	if len(out) == 0 {
		return nil
	}
	return out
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
	a.paramTypes = nil
	if body != nil {
		seed := a.loadScopeFacts(body.Statements)
		a.markStmts(body.Statements, seed)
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
	seed := a.loadScopeFacts(prog.Statements)
	a.markStmts(prog.Statements, seed)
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

// guardFacts 是函數體前導區的**早退守衛**能給出的全部事實。
//
// 三類，都是「守衛成立之後」才成立、且對整個函數體餘下部分適用的：
//
//	lenLower  容器名 → base.len() >= v     （`X <= 1 -> return` ⇒ len >= 2）
//	nonNeg    名字   → 取值恆 >= 0          （`X < 0 -> return` ⇒ X >= 0）
//	upper     名字   → name <= base.len()+off（`X >= v.len() -> return` ⇒ X <= len-1）
//
// 為什麼要有 upper 這一類：`heap-sink(start, n)` 這種「n 是長度、start 是下標」
// 的函數，形參和 `v.len()` 之間沒有任何可靜態推導的聯繫，於是 `v[l]`（`l < n`）、
// `v[big]`（`big = start`）全都要留運行期檢查。實測（noleetcode 堆排序，200000
// 元素）：把這 4 個檢查都證明掉、並把 `v-swap` 內聯之後，heap 從 21.3 → 15.5 ms
// （−27%）；只證掉一半或只內聯都只有 1%–3% —— 兩者缺一不可。
type guardFacts struct {
	lenLower map[string]int64
	nonNeg   map[string]bool
	upper    map[string]lenUBEntry
}

func newGuardFacts() *guardFacts {
	return &guardFacts{
		lenLower: map[string]int64{},
		nonNeg:   map[string]bool{},
		upper:    map[string]lenUBEntry{},
	}
}

func (f *guardFacts) empty() bool {
	return len(f.lenLower) == 0 && len(f.nonNeg) == 0 && len(f.upper) == 0
}

func (f *guardFacts) merge(g *guardFacts) {
	for k, v := range g.lenLower {
		if cur, ok := f.lenLower[k]; !ok || v > cur {
			f.lenLower[k] = v
		}
	}
	for k, v := range g.nonNeg {
		if v {
			f.nonNeg[k] = true
		}
	}
	for k, v := range g.upper {
		f.upper[k] = v
	}
}

// rangeSeed 把「名字恆非負且 <= base.len()-1」的守衛事實轉成函數體的初始 ctx ——
// 也就是「這個名字已經是一個驗證過的下標」。只有 off 恰為 -1 且非負性同時成立時才收，
// 兩個條件缺一不可：`boundsRange.lo` 被下游當作「恆 >= 0」使用，`hiLenOff` 則必須
// 嚴格小於 0 才推得出 `name < base.len()`。
func (f *guardFacts) rangeSeed(nonNeg map[string]bool) boundsCtx {
	out := boundsCtx{}
	if f == nil {
		return out
	}
	for name, en := range f.upper {
		if en.off != -1 || en.base == "" || !nonNeg[name] {
			continue
		}
		out[name] = boundsRange{lo: 0, hiBase: en.base, hiLenOff: -1}
	}
	return out
}

// collectGuardFacts 只掃函數體的**前導區**：一連串 let 與早退守衛，遇到第一條
// 其他陳述（迴圈、賦值、呼叫…）就停。
//
// 用「前導區」而不是「逐條判位置」是刻意的：事實是守衛之後才成立的，若把它記進
// 函數作用域的表卻不做位置檢查，守衛之前的迴圈會白白借到它。前導區這個結構約束
// 讓「守衛在前、用法在後」由構造保證，不必再逐處判斷。額外還要兩條：
//
//   - 守衛是頂層 ExpressionStatement 裡的 IfExpression，**沒有** Alternative，
//     且 Consequence 只有一條裸 `return`（有 else 就不是無條件早退）；
//   - 守衛之前沒有以事實涉及的容器為基底的索引存取（前導區裡的 let 右端可能有）。
//
// lenUB 會被就地擴充：守衛給出的 upper 事實對後面的守衛同樣可見，所以
// `n > v.len() -> return` 之後寫 `i >= n -> return` 能推出 `i <= v.len()-1`。
//
// 🔴 事實必須在**整個函數體**裡都成立，不是「守衛之後到下一個寫入為止」：
// 這些表是函數作用域級的，一旦收進去就會被後面所有區塊借走。所以先把整個函數體
// 掃一遍，凡是被**單名綁定改寫**（`n = 100` / `n ?= f()`）的名字一律不收 ——
// 否則
//
//	n <= 1 -> return
//	n = 100
//	i <- [1..n): { v[i] }      ← 白白借到「len >= 2」
//
// 這種形態就會跳過界檢查去讀越界下標。容器基底同理：`v = 新切片` 之後
// `n <= v.len()` 不再成立。
func collectGuardFacts(stmts []Statement, lenAlias map[string]string, lenUB map[string]lenUBEntry) *guardFacts {
	if lenUB == nil {
		lenUB = map[string]lenUBEntry{}
	}
	f := newGuardFacts()
	// 先收集候選，全部收完才知道要查哪些名字的綁定情況。
	var guards []*guardFacts
	// 守衛就地擴充 lenUB 之後可能又被上面的失效檢查撤回，這裡記下原值以便還原
	// （`n = v.len()` 本來就在 lenUB 裡，被守衛覆蓋成 {v,-1} 再撤回時要放回去）。
	type savedUB struct {
		en  lenUBEntry
		had bool
	}
	saved := map[string]savedUB{}
	symUB := func(e Expression) (lenUBEntry, bool) { return symUBIn(e, lenUB, nil) }
	for i, s := range stmts {
		es, ok := s.(*ExpressionStatement)
		if !ok {
			if _, isLet := s.(*LetStatement); isLet {
				continue
			}
			break
		}
		ie, ok := es.Expression.(*IfExpression)
		if !ok || ie.Alternative != nil || !isBareReturn(ie.Consequence) {
			break
		}
		one := newGuardFacts()
		if !one.addCond(ie.Condition, lenAlias, symUB) {
			break
		}
		bad := false
		for _, en := range one.upper {
			if indexesBase(stmts[:i], en.base) {
				bad = true
			}
		}
		for base := range one.lenLower {
			if indexesBase(stmts[:i], base) {
				bad = true
			}
		}
		if bad {
			break
		}
		guards = append(guards, one)
		for name, en := range one.upper {
			if _, seen := saved[name]; !seen {
				prev, had := lenUB[name]
				saved[name] = savedUB{prev, had}
			}
			lenUB[name] = en
		}
	}
	if len(guards) == 0 {
		return nil
	}
	names := map[string]bool{}
	for _, one := range guards {
		for n := range one.upper {
			names[n] = true
			if one.upper[n].base != "" {
				names[one.upper[n].base] = true
			}
		}
		for b := range one.lenLower {
			names[b] = true
		}
		for n := range one.nonNeg {
			names[n] = true
		}
	}
	bind, rewritten := countBindings(stmts, names)
	for _, one := range guards {
		for n, en := range one.upper {
			// 名字被改寫 ⇒ 上界失效；基底被改寫 ⇒ 長度不再是當初那個。
			if bind[n] != 0 || rewritten[n] || bind[en.base] != 0 {
				delete(one.upper, n)
			}
		}
		for b := range one.lenLower {
			// lenLower 說的是**容器的長度**，名字只是別名（`n = v.len()` 就會
			// 給 n 記一次綁定），所以只查基底，不查名字。
			if bind[b] != 0 {
				delete(one.lenLower, b)
			}
		}
		for n := range one.nonNeg {
			if bind[n] != 0 || rewritten[n] {
				delete(one.nonNeg, n)
			}
		}
		if !one.empty() {
			f.merge(one)
		}
	}
	for name, sv := range saved {
		if _, live := f.upper[name]; live {
			continue
		}
		if sv.had {
			lenUB[name] = sv.en
		} else {
			delete(lenUB, name)
		}
	}
	if f.empty() {
		return nil
	}
	return f
}

// isBareReturn 報告區塊體是否「只有一條裸 `return`」——早退守衛的唯一形態。
func isBareReturn(b *BlockStatement) bool {
	if b == nil || len(b.Statements) != 1 {
		return false
	}
	rs, ok := b.Statements[0].(*ReturnStatement)
	return ok && rs.ReturnValue == nil
}

// indexesBase 報告 stmts 子樹內是否出現以 base 為基底的索引存取（讀或寫）。
func indexesBase(stmts []Statement, base string) bool {
	if base == "" {
		return true
	}
	found := false
	for _, s := range stmts {
		if found {
			break
		}
		walkNodes(s, func(n interface{}) {
			if found {
				return
			}
			if idx, ok := n.(*IndexExpression); ok {
				if id, ok := idx.Left.(*Identifier); ok && id.Value == base {
					found = true
				}
			}
		})
	}
	return found
}

// addCond 把「一條會早退的條件」拆成事實。回傳 false 表示形態不認得（呼叫方會
// 就此停止收集，前面的守衛仍然有效）。
//
// 認得的形態：
//
//	A || B              兩者都會早退 ⇒ 兩者的事實同時成立
//	X <  0              ⇒ X >= 0
//	X <= c / X <  c     ⇒ 容器長度下界（X 是容器或它的 len 別名）
//	X >  E / X >= E     ⇒ X <= E / X <= E-1，E 經 symUB 化成 base.len()+off
//	X <  E / X <= E     ⇒ X <= E-1 / X <= E
func (f *guardFacts) addCond(cond Expression, lenAlias map[string]string, symUB func(Expression) (lenUBEntry, bool)) bool {
	for {
		g, ok := cond.(*GroupedExpression)
		if !ok {
			break
		}
		cond = g.Expression
	}
	inf, ok := cond.(*InfixExpression)
	if !ok {
		return false
	}
	if inf.Operator == "||" {
		// 短路「或」：任一支成立都會早退，所以兩支各自的事實都成立。
		// 一支認得就夠 —— 不認得的那支只是不貢獻事實，不會讓已收集的失效。
		okA := f.addCond(inf.Left, lenAlias, symUB)
		okB := f.addCond(inf.Right, lenAlias, symUB)
		return okA || okB
	}
	name := ""
	switch left := inf.Left.(type) {
	case *Identifier:
		name = left.Value
	case *CallExpression, *DotExpression:
		// 守衛直接寫在容器上：`v.len() <= 1 -> return`。
		if b, ok := lenCallBase(left); ok {
			name = b
		}
	}
	if name == "" {
		return false
	}
	if c, isLit := literalInt(inf.Right); isLit {
		// `X < c -> return` ⇒ 之後 X >= c；`X <= c -> return` ⇒ 之後 X >= c+1。
		// c == 0 的 `<` 形態額外給出「X 恆非負」。
		bound := int64(-1)
		switch inf.Operator {
		case "<":
			bound = c
			if c == 0 {
				f.nonNeg[name] = true
			}
		case "<=":
			bound = c + 1
		default:
			return false
		}
		if bound <= 0 {
			return bound == 0
		}
		base := name
		if b, ok := lenAlias[name]; ok && b != "" {
			base = b
		}
		if cur, ok := f.lenLower[base]; !ok || bound > cur {
			f.lenLower[base] = bound
		}
		return true
	}
	en, ok := symUB(inf.Right)
	if !ok {
		return false
	}
	switch inf.Operator {
	case ">":
		f.upper[name] = en
	case ">=":
		f.upper[name] = lenUBEntry{base: en.base, off: en.off - 1}
	case "<":
		f.upper[name] = lenUBEntry{base: en.base, off: en.off - 1}
	case "<=":
		f.upper[name] = en
	default:
		return false
	}
	return true
}

// lenUBEntry 表示 `name <= base.len() + off`（base 非空）。
type lenUBEntry struct {
	base string
	off  int64
}

// computeLenUB 在函數體頂層掃出「上界可符號化到某容器長度」的別名：
//
//	n    = v.len()   -> {v, 0}
//	last = n - 1     -> {v, -1}
//	m    = last - i  -> {v, -1}      （要求 i 恆非負，見 computeNonNeg）
//
// 為什麼需要這條鏈：`while (j < m)` 裡的 `v[j]` 只有在能把 `m` 接到 `v.len()` 上時
// 才證得出界內，而真實程式幾乎都寫成 `n = v.len()` / `last = n - 1` / `m = last - i`
// 這幾層減法。量測（noleetcode 冒泡，5000 元素）：只消掉**讀側**的兩次界檢查就
// 7.09 ms → 4.33 ms（−39%），寫側那兩次一併消掉毫無額外收益 —— 所以這條鏈的
// 目標就是讓讀側拿到證明。
//
// 收錄條件與 computeLenAlias 同口徑：單一綁定、從未被重寫、且綁定之後該容器的
// 長度不會變短（長度變長是安全的，`i < 舊len <= 新len`）。
func computeLenUB(stmts []Statement) map[string]lenUBEntry {
	nonNeg := computeNonNeg(stmts, nil)
	// 綁定可能嵌在迴圈體裡（`(i < last) { m ?= last - i; ... }`），所以按**先序**
	// 把整棵子樹裡的單名綁定攤平，再前向推導：先序保證 `n = v.len()` 一定排在
	// `last = n - 1` 之前、後者又排在 `m = last - i` 之前。
	var order []struct {
		name string
		val  Expression
	}
	for _, st := range stmts {
		walkNodes(st, func(n interface{}) {
			if s, ok := n.(Statement); ok {
				if name, val, ok := singleBinding(s); ok {
					order = append(order, struct {
						name string
						val  Expression
					}{name, val})
				}
			}
		})
	}
	out := map[string]lenUBEntry{}
	for _, b := range order {
		if en, ok := symUBIn(b.val, out, nonNeg); ok {
			out[b.name] = en
		}
	}
	if len(out) == 0 {
		return nil
	}
	names := make(map[string]bool, len(out))
	for n := range out {
		names[n] = true
	}
	bind, rewritten := countBindings(stmts, names)
	for n, en := range out {
		// `?=` 是**定義**（`last ?= n - 1`），不是重寫 —— collectRebinds 把兩者
		// 混為一談，所以這裡用 countBindings：只要求「恰好綁定一次、且從未被
		// 普通賦值 / 多重賦值 / for-range 重綁改寫」。
		if rewritten[n] || bind[n] != 1 || en.base == n {
			delete(out, n)
			continue
		}
		// 整個函數體都不能縮短 base 的長度：綁定可能嵌在迴圈裡，逐處判斷「綁定
		// 之後」反而容易漏，這裡取保守方向（長度只增不減時 `i < 舊len <= 新len`）。
		if identMayShrinkLen(stmts, en.base) {
			delete(out, n)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// symUBIn 解析 `expr <= base.len() + off`，known 是「更早的綁定」表。
//
// 減法只接受兩種右式：非負字面量，或已知恆非負的變數 —— `a - b <= a` 只在
// `b >= 0` 時成立，否則 `a - b` 反而更大。這條是本分析唯一可能不安全的算術步驟，
// 所以兩個分支都要求「右式可證非負」。
func symUBIn(e Expression, known map[string]lenUBEntry, nonNeg map[string]bool) (lenUBEntry, bool) {
	switch v := e.(type) {
	case *CallExpression, *DotExpression:
		if b, ok := lenCallBase(e); ok {
			return lenUBEntry{base: b, off: 0}, true
		}
	case *Identifier:
		if en, ok := known[v.Value]; ok {
			return en, true
		}
	case *GroupedExpression:
		return symUBIn(v.Expression, known, nonNeg)
	case *InfixExpression:
		switch v.Operator {
		case "-":
			if c, ok := literalInt(v.Right); ok {
				if c < 0 {
					return lenUBEntry{}, false
				}
				en, ok := symUBIn(v.Left, known, nonNeg)
				if !ok {
					return lenUBEntry{}, false
				}
				en.off -= c
				return en, true
			}
			// `a - b <= a` 只在 `b >= 0` 時成立。b 的界由 computeNonNeg 給。
			if id, ok := v.Right.(*Identifier); ok && nonNeg[id.Value] {
				return symUBIn(v.Left, known, nonNeg)
			}
		case "+":
			if c, ok := literalInt(v.Right); ok && c >= 0 {
				en, ok := symUBIn(v.Left, known, nonNeg)
				if !ok {
					return lenUBEntry{}, false
				}
				en.off += c
				return en, true
			}
		}
	}
	return lenUBEntry{}, false
}

// computeNonNeg 找出取值恆 >= 0 的變數。
//
// 用途有兩處：`a - b <= a` 的減法前提（symUBIn），以及「名字能不能當下標」
// （boundsRange.lo 被下游當作恆 >= 0）。seed 是守衛給的非負性（`X < 0 -> return`）。
//
// 做法是在「單名綁定」上跑不動點：一個名字恆非負，當且僅當它的**每一次**綁定
// （let 或 `?=`）的右式都可證非負，且沒有其它寫入形態（普通賦值、多重賦值、
// for-range 重綁）能改到它。可證非負的右式見 nonNegExpr。
//
// 比舊版（唯一初值必須是非負字面量 + 每次更新自保持）寬的部分：`l = i*2+1` 這種
// 「非負 * 非負 + 非負」的形態現在也能證 —— 堆排序的 `v[l]` 就卡在 `l` 的非負性上。
func computeNonNeg(stmts []Statement, seed map[string]bool) map[string]bool {
	nonNeg := map[string]bool{}
	seeded := map[string]bool{}
	for k, v := range seed {
		if v {
			nonNeg[k] = true
			seeded[k] = true
		}
	}
	binds := map[string][]Expression{}
	bad := map[string]bool{}
	for _, s := range stmts {
		walkNodes(s, func(n interface{}) {
			switch v := n.(type) {
			case *LetStatement:
				if v.Name == nil || v.Name.Value == "" {
					return
				}
				binds[v.Name.Value] = append(binds[v.Name.Value], v.Value)
			case *UnwrapAssignStatement:
				switch {
				case v.Name != nil && v.Name.Value != "":
					binds[v.Name.Value] = append(binds[v.Name.Value], v.Value)
				case v.Target != nil:
					if id, ok := v.Target.(*Identifier); ok {
						bad[id.Value] = true
					}
				}
			case *AssignExpression:
				if id, ok := v.Left.(*Identifier); ok {
					bad[id.Value] = true
				}
			case *MultiAssignStatement:
				// 多重賦值的右式與目標是位置對應的，這裡不展開 —— 保守視為未知。
				for _, t := range v.Targets {
					if id, ok := t.(*Identifier); ok {
						bad[id.Value] = true
					}
				}
			case *ForStatement:
				if v.IterRange != nil && v.IterRange.Variable != "" {
					// 迭代變數的取值由區間決定，這裡不推（區間下界另由 ctx 管）。
					bad[v.IterRange.Variable] = true
				}
			}
		})
	}
	// 樂觀不動點：先把「只由單名綁定定義」的名字全部假設為非負，再逐輪反駁。
	//
	// 為什麼不能只做最小不動點：`i = start` / `i = big` 與 `big = i` 會構成一個環
	// （`i` 是循環攜帶變數，`big` 在臂體裡被賦成 `i` / `l` / `rr`），環上只有
	// `i = start` 一個接地點。最小不動點推不進去，樂觀不動點可以。這個環一定
	// 接地 —— 本語言要求先定義後使用，純環（`a = b` 且 `b = a`）在型別檢查期
	// 就被拒，所以「假設為真 → 逐輪反駁」不會停在無接地的環上。
	for name := range binds {
		if !bad[name] {
			nonNeg[name] = true
		}
	}
	for round := 0; round <= len(binds)+1; round++ {
		changed := false
		for name := range nonNeg {
			if bad[name] {
				// 有綁定以外的寫入形態（普通賦值 / 多重賦值 / for 重綁）：
				// 非負性無從保證，守衛給的種子也一併撤。
				delete(nonNeg, name)
				changed = true
				continue
			}
			if len(binds[name]) == 0 {
				// 守衛直接給的事實（`start < 0 -> return`）落在**形參**上，
				// 形參本來就沒有綁定可查 —— 這種名字要留住，否則種子等於白給。
				if seeded[name] {
					continue
				}
				delete(nonNeg, name)
				changed = true
				continue
			}
			okAll := true
			for _, e := range binds[name] {
				if !nonNegExpr(e, nonNeg) {
					okAll = false
					break
				}
			}
			if !okAll {
				delete(nonNeg, name)
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	return nonNeg
}

// nonNegExpr 報告表達式是否可證非負。
//
// 只認保守的構造：非負字面量、已知非負的名字、`+`/`*` 兩側皆非負、除以正字面量。
// 減法一律不收（`a - b` 可能翻號）；除法要求除數是正字面量（0 會 err，負數翻號）。
// 溢位方向不影響結論：預設 `#{overflow}` 下溢出的算式走 err 分支，成功路徑上
// 的值仍在非負域內。
func nonNegExpr(e Expression, nonNeg map[string]bool) bool {
	for {
		g, ok := e.(*GroupedExpression)
		if !ok {
			break
		}
		e = g.Expression
	}
	switch v := e.(type) {
	case *IntegerLiteral:
		return v.Value >= 0
	case *Identifier:
		return nonNeg[v.Value]
	case *InfixExpression:
		switch v.Operator {
		case "+", "*":
			return nonNegExpr(v.Left, nonNeg) && nonNegExpr(v.Right, nonNeg)
		case "/":
			c, ok := literalInt(v.Right)
			return ok && c > 0 && nonNegExpr(v.Left, nonNeg)
		}
	}
	return false
}

// countBindings 統計每個名字的**定義次數**與「被普通賦值改寫」標記。
//
// 與 collectRebinds 的差別只有一點，但很關鍵：`name ?= expr` 算**定義**，不算
// 重寫。`last ?= n - 1` / `m ?= last - i` 是 `?=` 形態，若照 collectRebinds 的
// 口徑它們全被當成「被重寫」，整條減法鏈就永遠收不進來 —— 而這條鏈正是
// `while (j < m)` 裡 `v[j]` 唯一能拿到界內證明的來源。
func countBindings(stmts []Statement, names map[string]bool) (bind map[string]int, rewritten map[string]bool) {
	bind = map[string]int{}
	rewritten = map[string]bool{}
	for _, s := range stmts {
		walkNodes(s, func(n interface{}) {
			switch v := n.(type) {
			case *LetStatement:
				if v.Name != nil && names[v.Name.Value] {
					bind[v.Name.Value]++
				}
			case *UnwrapAssignStatement:
				if v.Name != nil && names[v.Name.Value] {
					bind[v.Name.Value]++
				}
				if id, ok := v.Target.(*Identifier); ok && names[id.Value] {
					rewritten[id.Value] = true
				}
			case *AssignExpression:
				if id, ok := v.Left.(*Identifier); ok && names[id.Value] {
					rewritten[id.Value] = true
				}
			case *MultiAssignStatement:
				for _, t := range v.Targets {
					if id, ok := t.(*Identifier); ok && names[id.Value] {
						rewritten[id.Value] = true
					}
				}
			case *ForStatement:
				if v.IterRange != nil && names[v.IterRange.Variable] {
					rewritten[v.IterRange.Variable] = true
				}
			}
		})
	}
	return bind, rewritten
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
