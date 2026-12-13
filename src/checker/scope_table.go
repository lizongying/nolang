package checker

// scopeTable 是 checker 主链的詞法作用域表。
//
// flat 是唯一權威的「名字 → 型別」視圖，永遠不替換指標：newScopeTable 直接
// 引用呼叫方的頂層 map，所以頂層 let 的 Bind 會寫回呼叫方，後續頂層陳述照常
// 可見。這與原本「同一份 varTypes map 遞迴傳遞」的語意完全一致，未遷移到
// resolve 介面的 helper 可持續唯讀消費 st.Flat()。
//
// frames 只記錄「本幀綁定過哪些名字，以及綁定前的舊值」，供 Pop 還原。
// frames[0] 是頂層（不 Pop）；Push 開函式幀；結果參數在同一函式幀內 Bind，
// 位於最內，天然優先於外層同名。
//
// 本次範圍固定三層：頂層 → 函式局部 → 結果參數。刻意不引入塊級 scope：
// Block/For/BlockMatch 主體沿用同一函式幀（checker.go:11466-11467 既有語意）。
type scopeFrame struct {
	old map[string]string // name → 綁定前舊值
	had map[string]bool   // name → 本幀是否宣告過（BoundHere 語意）
	// existed 記錄「綁定前 flat 是否真的有這個鍵」。與 had 分開是必要的：
	// had 回答「本幀宣告過嗎」，existed 回答「宣告前它存在嗎」。少了 existed，
	// Pop 只能用 had 判斷要不要還原，於是「本幀新宣告」的名字會被還原成空字串
	// 而不是刪除 —— flat 留下一個 `name → ""` 的殘鍵，外層（頂層）之後的
	// `name = <option 表達式>` 就會被當成「已存在、型別未知」的再賦值，
	// 由 optionUnwrapRejectedBeyondConcrete 誤報 15w45dqk（實測：
	// 任一函式裡有局部 `v`，模組層 `v = safe-get(A, 2)` 就編不過）。
	existed map[string]bool // name → 綁定前 flat 是否存在該鍵
	order   []string        // 綁定順序，Pop 時逆序還原
}

type scopeTable struct {
	frames []*scopeFrame
	flat   map[string]string
}

func newScopeTable(top map[string]string) *scopeTable {
	if top == nil {
		top = map[string]string{}
	}
	return &scopeTable{
		frames: []*scopeFrame{newScopeFrame()},
		flat:   top,
	}
}

func newScopeFrame() *scopeFrame {
	return &scopeFrame{
		old:     map[string]string{},
		had:     map[string]bool{},
		existed: map[string]bool{},
		order:   nil,
	}
}

// Push 開一層新幀。
func (s *scopeTable) Push() {
	s.frames = append(s.frames, newScopeFrame())
}

// Pop 丟掉最內層幀，並把該幀遮蔽的名字還原成綁定前的值。
func (s *scopeTable) Pop() {
	if len(s.frames) <= 1 {
		return
	}
	f := s.frames[len(s.frames)-1]
	for i := len(f.order) - 1; i >= 0; i-- {
		name := f.order[i]
		if f.existed[name] {
			s.flat[name] = f.old[name]
		} else {
			delete(s.flat, name)
		}
	}
	s.frames = s.frames[:len(s.frames)-1]
}

// Bind 在目前幀宣告 name，同步寫入 flat（遮蔽外層同名）。
// 這就是 declare 語意：不看外層是否已有同名，直接覆寫並記錄舊值。
func (s *scopeTable) Bind(name, typ string) {
	if name == "" || len(s.frames) == 0 {
		return
	}
	f := s.frames[len(s.frames)-1]
	if !f.had[name] {
		f.had[name] = true
		prev, ok := s.flat[name]
		f.old[name] = prev
		f.existed[name] = ok
		f.order = append(f.order, name)
	}
	s.flat[name] = typ
}

// BoundHere 只問「目前幀是否宣告過 name」，用於显式 let 是否該登記的判定。
// 外層（含頂層）同名不算，因此函式內 `h0 u64` 能遮蔽頂層 `h0 u32`；
// 但同函式的結果參數已在該幀 Bind，仍會被攔住、不被 let 覆寫。
func (s *scopeTable) BoundHere(name string) bool {
	if len(s.frames) == 0 {
		return false
	}
	return s.frames[len(s.frames)-1].had[name]
}

// AtTopFrame 回報目前是否只在頂層幀（尚未 Push 任何函式幀）。
// 頂層沒有「外層」可言：只要 flat 裡有同名，就是再指派，必須照常檢查型別；
// 否則每條頂層語句各建一份 scopeTable 的改寫會讓頂層
// `x i64 = 1` 之後的 `x = 'hello'` 悄悄逃過 15w45dqk。
func (s *scopeTable) AtTopFrame() bool {
	return len(s.frames) <= 1
}

// Resolve 由 flat 查最近可見綁定（flat 已由 Bind/Pop  maintains 遮蔽關係）。
func (s *scopeTable) Resolve(name string) (string, bool) {
	v, ok := s.flat[name]
	return v, ok
}

// Unbind 從目前幀與 flat 移除 name（對應原本 delete(varTypes, name)）。
func (s *scopeTable) Unbind(name string) {
	if len(s.frames) > 0 {
		f := s.frames[len(s.frames)-1]
		if !f.had[name] {
			f.had[name] = true
			prev, ok := s.flat[name]
			f.old[name] = prev
			f.existed[name] = ok
			f.order = append(f.order, name)
		}
	}
	delete(s.flat, name)
}

// Flat 回傳穩定的展平視圖（永不替換指標），供唯讀 helper 與遞迴使用。
func (s *scopeTable) Flat() map[string]string {
	return s.flat
}
