package checker

// contract_prove.go — 合約驗證的命題/理論求解器。
//
// 證明目標：assumption ⇒ goal 有效。做法是反證：
//
//	¬(assumption ⇒ goal) ≡ assumption ∧ ¬goal
//
// 先構造期的 Not/And 已把否下推到比較與 De Morgan，公式只含 And/Or 與葉子
// 文字（kAtom / kNot(atom) / kEq / kNe / kLe / kLt）。接著轉成 DNF，對每個
// 子句做理論可滿足性判定：
//
//   1. 同余閉包（congruence closure）：處理等號、未解釋函數（含 len、add 等）
//      與不等式（!=）的一致性；
//   2. 線性整數約束（比較文字 + 型別值域 / 長度非負公理）以 Fourier–Motzkin
//      在有理數上判可行性。有理解不可行 ⇒ 整數解必不可行（對反證可靠）。
//
// 任何超出能力/预算的地方都回到「不可判（視為可能可滿足）」，因而只會漏證、
// 不會誤證（sound but incomplete）。

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

const (
	cMaxDNFClauses = 2048
	cMaxClauseLits = 256
	cMaxDNFSteps   = 200000
	cMaxFMCons     = 4096
	cMaxFMIter     = 256
)

// Prove 回傳 assumption ⇒ goal 是否被證明成立。
func (p *cPool) Prove(assumption, goal int) bool {
	formula := p.And(assumption, p.Not(goal))
	clauses, ok := p.toDNF(formula)
	if !ok {
		return false
	}
	for _, cl := range clauses {
		if p.clauseSat(cl) {
			return false
		}
	}
	return true
}

type dnfState struct {
	steps int
}

func (p *cPool) toDNF(id int) ([][]int, bool) {
	st := &dnfState{}
	clauses, ok := p.dnfRec(id, st)
	if !ok {
		return nil, false
	}
	return clauses, true
}

func (p *cPool) dnfRec(id int, st *dnfState) ([][]int, bool) {
	st.steps++
	if st.steps > cMaxDNFSteps {
		return nil, false
	}
	n := p.node(id)
	switch n.kind {
	case ckBool:
		if n.bval {
			return [][]int{{}}, true
		}
		return nil, true
	case ckOr:
		var out [][]int
		for _, a := range n.args {
			sub, ok := p.dnfRec(a, st)
			if !ok {
				return nil, false
			}
			for _, cl := range sub {
				if len(cl) > cMaxClauseLits {
					return nil, false
				}
				out = append(out, cl)
				if len(out) > cMaxDNFClauses {
					return nil, false
				}
			}
		}
		return out, true
	case ckAnd:
		cur := [][]int{{}}
		for _, a := range n.args {
			sub, ok := p.dnfRec(a, st)
			if !ok {
				return nil, false
			}
			if len(sub) == 0 {
				return nil, true
			}
			var next [][]int
			for _, base := range cur {
				for _, add := range sub {
					if len(base)+len(add) > cMaxClauseLits {
						return nil, false
					}
					merged := make([]int, 0, len(base)+len(add))
					merged = append(merged, base...)
					merged = append(merged, add...)
					next = append(next, merged)
					if len(next) > cMaxDNFClauses {
						return nil, false
					}
				}
			}
			cur = next
		}
		return cur, true
	default:
		return [][]int{{id}}, true
	}
}

type cUF struct {
	parent []int
	rank   []int
}

func newCUF(n int) *cUF {
	uf := &cUF{parent: make([]int, n), rank: make([]int, n)}
	for i := 0; i < n; i++ {
		uf.parent[i] = i
	}
	return uf
}

func (u *cUF) find(x int) int {
	for u.parent[x] != x {
		u.parent[x] = u.parent[u.parent[x]]
		x = u.parent[x]
	}
	return x
}

func (u *cUF) union(a, b int) bool {
	ra, rb := u.find(a), u.find(b)
	if ra == rb {
		return false
	}
	if u.rank[ra] < u.rank[rb] {
		ra, rb = rb, ra
	}
	u.parent[rb] = ra
	if u.rank[ra] == u.rank[rb] {
		u.rank[ra]++
	}
	return true
}

type cLinCon struct {
	c   int64
	cof map[int]int64
}

// clauseSat 判定子句（字面量合取）是否可能可滿足：
// 回傳 false 僅當子句確定不可滿足（理論衝突 / 線性不可行）。任何無法判定
// 的情形回傳 true（保守：不誤證）。
func (p *cPool) clauseSat(lits []int) bool {
	// 收集所有可達節點。
	inUniv := make(map[int]bool)
	var universe []int
	var collect func(id int)
	collect = func(id int) {
		if inUniv[id] {
			return
		}
		inUniv[id] = true
		universe = append(universe, id)
		for _, a := range p.node(id).args {
			collect(a)
		}
	}
	for _, l := range lits {
		collect(l)
	}
	// 布林常量永遠可作為真/假端點參與。
	collect(p.trueID)
	collect(p.falseID)

	uf := newCUF(len(p.nodes))
	var diseq [][2]int
	type cmpRef struct {
		kind cKind
		a, b int
	}
	var comps []cmpRef

	for _, l := range lits {
		n := p.node(l)
		switch n.kind {
		case ckBool:
			if !n.bval {
				return false
			}
		case ckNot:
			a := n.args[0]
			// 只對布林原子取反（建構期已保證）。
			if p.sortOf(a) != csBool {
				return true
			}
			uf.union(a, p.falseID)
		case ckAtom:
			if n.sort != csBool {
				return true
			}
			uf.union(l, p.trueID)
		case ckEq:
			if p.sortOf(n.args[0]) != p.sortOf(n.args[1]) {
				return true
			}
			uf.union(n.args[0], n.args[1])
		case ckNe:
			if p.sortOf(n.args[0]) == csInt && p.sortOf(n.args[1]) == csInt {
				// 建構期應已展開，這裡保守處理：當作非線性丟棄（不增強假設）。
				return true
			}
			diseq = append(diseq, [2]int{n.args[0], n.args[1]})
		case ckLe:
			comps = append(comps, cmpRef{kind: ckLe, a: n.args[0], b: n.args[1]})
		case ckLt:
			comps = append(comps, cmpRef{kind: ckLt, a: n.args[0], b: n.args[1]})
		default:
			return true
		}
	}

	// 同余閉包。
	for iter := 0; ; iter++ {
		if iter > 1024 {
			return true
		}
		changed := false
		sigs := make(map[string]int)
		var b strings.Builder
		for _, id := range universe {
			n := p.node(id)
			if n.kind != ckAtom {
				continue
			}
			b.Reset()
			b.WriteString(n.name)
			b.WriteByte('|')
			b.WriteString(strconv.Itoa(int(n.sort)))
			for _, a := range n.args {
				b.WriteByte('|')
				b.WriteString(strconv.Itoa(uf.find(a)))
			}
			sig := b.String()
			if prev, ok := sigs[sig]; ok {
				if uf.union(prev, id) {
					changed = true
				}
			} else {
				sigs[sig] = id
			}
		}
		if !changed {
			break
		}
	}
	if uf.find(p.trueID) == uf.find(p.falseID) {
		return false
	}
	for _, d := range diseq {
		if uf.find(d[0]) == uf.find(d[1]) {
			return false
		}
	}

	// 等價類中的整數常量。
	classConst := make(map[int]int64)
	for _, id := range universe {
		n := p.node(id)
		if n.kind != ckInt {
			continue
		}
		root := uf.find(id)
		if prev, ok := classConst[root]; ok && prev != n.ival {
			return false
		}
		classConst[root] = n.ival
	}

	linForm := func(id int) (map[int]int64, int64, bool) {
		n := p.node(id)
		switch n.kind {
		case ckInt:
			return nil, n.ival, true
		case ckAtom:
			if n.sort != csInt {
				return nil, 0, false
			}
			root := uf.find(id)
			if c, ok := classConst[root]; ok {
				return nil, c, true
			}
			return map[int]int64{root: 1}, 0, true
		default:
			return nil, 0, false
		}
	}

	var cons []cLinCon
	addCon := func(c int64, cof map[int]int64) bool {
		// 回傳 false 表示立即判定不可滿足（常量不等式 c > 0 且無變量）。
		cleaned := make(map[int]int64, len(cof))
		for k, v := range cof {
			if v != 0 {
				cleaned[k] = v
			}
		}
		if len(cleaned) == 0 {
			return c <= 0
		}
		cons = append(cons, cLinCon{c: c, cof: cleaned})
		return true
	}

	for _, cp := range comps {
		a, ca, ok := linForm(cp.a)
		if !ok {
			return true
		}
		b, cb, ok := linForm(cp.b)
		if !ok {
			return true
		}
		cof := make(map[int]int64)
		for k, v := range a {
			cof[k] += v
		}
		for k, v := range b {
			cof[k] -= v
		}
		cc := ca - cb
		if cp.kind == ckLt {
			cc++ // a < b ⇔ a - b + 1 <= 0（整数）
		}
		if !addCon(cc, cof) {
			return false
		}
	}

	// 型別值域 / 長度非負公理。
	for _, id := range universe {
		n := p.node(id)
		if n.kind != ckAtom || n.sort != csInt {
			continue
		}
		bnd, ok := p.atomBounds[id]
		if !ok {
			continue
		}
		root := uf.find(id)
		if c, ok := classConst[root]; ok {
			if c < bnd[0] || c > bnd[1] {
				return false
			}
			continue
		}
		if bnd[0] > bnd[1] {
			return false
		}
		// MinInt64 / MaxInt64 在 atomBounds 中是「無下界 / 無上界」哨兵：
		// 例如 u64 的上界 2^64-1 超出 int64 可表示範圍，絕不能夾到 MaxInt64
		// （那會把真實的廣值域收窄成假公理，導致誤證）。哨兵兩端跳過即可。
		if bnd[0] != math.MinInt64 {
			// v >= min ⇔ min - v <= 0
			if !addCon(bnd[0], map[int]int64{root: -1}) {
				return false
			}
		}
		if bnd[1] != math.MaxInt64 {
			// v <= max ⇔ v - max <= 0
			if !addCon(-bnd[1], map[int]int64{root: 1}) {
				return false
			}
		}
	}

	feasible, _ := fmFeasible(cons)
	return feasible
}

func safeMul64(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if a > 0 && b > 0 && a > (1<<62)/b {
		return 0, false
	}
	if a < 0 && b < 0 && -a > (1<<62)/(-b) {
		return 0, false
	}
	if a < 0 && b > 0 && -a > (1<<62)/b {
		return 0, false
	}
	if a > 0 && b < 0 && a > (1<<62)/(-b) {
		return 0, false
	}
	return a * b, true
}

func safeAdd64(a, b int64) (int64, bool) {
	if b > 0 && a > (1<<62)-b {
		return 0, false
	}
	if b < 0 && a < -(1<<62)-b {
		return 0, false
	}
	return a + b, true
}

// fmFeasible 以 Fourier–Motzkin 消去變量，判定線性約束
//
//	Σ coef_i·v_i + c <= 0
//
// 在**有理數**上是否可行。decided=false 表示超出預算/溢出（呼叫方按「可能
// 可滿足」處理）。有理不可行 ⇒ 整數不可行，故判定的不可行結論可靠。
func fmFeasible(cons []cLinCon) (feasible bool, decided bool) {
	cur := make([]cLinCon, 0, len(cons))
	for _, c := range cons {
		cof := make(map[int]int64, len(c.cof))
		for k, v := range c.cof {
			if v != 0 {
				cof[k] = v
			}
		}
		if len(cof) == 0 {
			if c.c > 0 {
				return false, true
			}
			continue
		}
		cur = append(cur, cLinCon{c: c.c, cof: cof})
	}
	for iter := 0; iter < cMaxFMIter; iter++ {
		if len(cur) == 0 {
			return true, true
		}
		// 選擇出現次數（pos*neg 乘積）最小的變量消去。
		bestVar := -1
		bestCost := int64(1) << 62
		posCnt := make(map[int]int)
		negCnt := make(map[int]int)
		for _, c := range cur {
			for k, v := range c.cof {
				if v > 0 {
					posCnt[k]++
				} else {
					negCnt[k]++
				}
			}
		}
		for k := range posCnt {
			cost := int64(posCnt[k]) * int64(negCnt[k]+1)
			if cost < bestCost || (cost == bestCost && k < bestVar) {
				bestCost = cost
				bestVar = k
			}
		}
		for k := range negCnt {
			if _, ok := posCnt[k]; ok {
				continue
			}
			cost := int64(negCnt[k])
			if cost < bestCost || (cost == bestCost && k < bestVar) {
				bestCost = cost
				bestVar = k
			}
		}
		if bestVar < 0 {
			return true, true
		}
		var pos, neg, zero []cLinCon
		for _, c := range cur {
			v := c.cof[bestVar]
			if v > 0 {
				pos = append(pos, c)
			} else if v < 0 {
				neg = append(neg, c)
			} else {
				zero = append(zero, c)
			}
		}
		// 沒有出現在任何約束的變量不會被選中；bestVar=0 只可能是鍵 0。
		// 以實際分割結果為準：若 pos 或 neg 為空，該變量可任意取值，直接丟棄含它的約束。
		next := make([]cLinCon, 0, len(zero)+len(pos)*len(neg))
		next = append(next, zero...)
		seen := make(map[string]bool)
		keyOf := func(c cLinCon) string {
			ks := make([]int, 0, len(c.cof))
			for k := range c.cof {
				ks = append(ks, k)
			}
			sort.Ints(ks)
			var b strings.Builder
			b.WriteString(strconv.FormatInt(c.c, 10))
			for _, k := range ks {
				b.WriteByte(',')
				b.WriteString(strconv.Itoa(k))
				b.WriteByte('=')
				b.WriteString(strconv.FormatInt(c.cof[k], 10))
			}
			return b.String()
		}
		push := func(c cLinCon) bool {
			clean := make(map[int]int64, len(c.cof))
			for k, v := range c.cof {
				if v != 0 {
					clean[k] = v
				}
			}
			if len(clean) == 0 {
				if c.c > 0 {
					return false // 不可行
				}
				return true
			}
			nc := cLinCon{c: c.c, cof: clean}
			k := keyOf(nc)
			if !seen[k] {
				seen[k] = true
				next = append(next, nc)
				if len(next) > cMaxFMCons {
					return true
				}
			}
			return true
		}
		for _, z := range zero {
			if !push(z) {
				return false, true
			}
		}
		for _, pc := range pos {
			for _, nc := range neg {
				pa := pc.cof[bestVar]
				nb := -nc.cof[bestVar]
				if pa <= 0 || nb <= 0 {
					return true, false
				}
				cof := make(map[int]int64, len(pc.cof)+len(nc.cof))
				addTo := func(k int, m int64) bool {
					sum, ok := safeAdd64(cof[k], m)
					if !ok {
						return false
					}
					cof[k] = sum
					return true
				}
				for k, v := range pc.cof {
					if k == bestVar {
						continue
					}
					m, ok := safeMul64(nb, v)
					if !ok {
						return true, false
					}
					if !addTo(k, m) {
						return true, false
					}
				}
				for k, v := range nc.cof {
					if k == bestVar {
						continue
					}
					m, ok := safeMul64(pa, v)
					if !ok {
						return true, false
					}
					if !addTo(k, m) {
						return true, false
					}
				}
				c1, ok := safeMul64(nb, pc.c)
				if !ok {
					return true, false
				}
				c2, ok := safeMul64(pa, nc.c)
				if !ok {
					return true, false
				}
				cc, ok := safeAdd64(c1, c2)
				if !ok {
					return true, false
				}
				if !push(cLinCon{c: cc, cof: cof}) {
					return false, true
				}
			}
		}
		if len(next) > cMaxFMCons {
			return true, false
		}
		cur = next
	}
	return true, false
}
