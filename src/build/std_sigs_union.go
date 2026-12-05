package build

import (
	"sort"
	"strings"

	"github.com/lizongying/nolang/checker"
	"github.com/lizongying/nolang/parser"
)

// stdMethodSigsForParser 回傳「餵給 parser 的」std 方法簽名表：內嵌表原樣，
// 另外按成員展開 union 方法的別名鍵。
//
// ── 為什麼需要展開 ──
// 宣告在 union 別名上的方法只有一個鍵，例如 std/int.no 的
//
//	int.div = (b int) (q ?int) { q = . / b }      ⇒ methodSigs["int.div"] = ["?int"]
//
// 而呼叫點寫的是**具體型別**接收者：`a.div(3)`（a : i64）。parser 的型別推斷
// 走 `<receiverType>.<prop>`（`i64.div`）查表，鍵對不上就推不出回傳型別。
// parse 期又拿不到 std 的 union 別名表（`p.unionTable()` 只含本檔案宣告），
// 成員回查同樣落空。於是整條型別鏈斷在這裡：
//
//	r = a.div(3)          ; r 無型別
//	k = r: { ok -> it }   ; 主語 payload 未知 ⇒ 結果型別登記不出來 ⇒ k 無型別
//	nv = acc + k          ; 運算元型別判不出 ⇒ 不發 ?i64，退化為裸 add
//	acc = nv: { ok -> it } ; 主語是裸 i64 ⇒ 條件折成字面 false ⇒ ok 臂永不命中
//
// 最後一步是**靜默錯值**（不是編譯錯誤），本輪 tmp/place-probe/dbg6.no、rc1.no
// 實測輸出 0。把成員鍵展開後，`i64.div` 直接命中 `?i64`，鏈條即通。
//
// ── 為什麼展開在 build 層，而不是寫進內嵌簽名表 ──
// 成員鍵是純派生資料（union 名 + 成員名 + 回傳型別改寫），不是新事實；寫進
// 內嵌表等於把同一件事實存兩份，`make gen` 的產物與 src/std 一旦不同步就會
// 漂移。放在注入面則兩條 parser 入口（fresh parse 與 AST blob 重建）共用
// 同一份輸入，`TestBuildSemViewsMatchesFreshParse` 天然一致。
//
// ⚠️ 展開只加鍵、不改既有鍵，也**不**就地改 checker 的全域快取
// （CollectStdMethodSigs 回的是 stdMethodResultsCache，直接寫它會靜默污染
// 所有消費者）。回傳值是獨立副本，呼叫端可自由寫入。
func stdMethodSigsForParser() map[string][]string {
	src := checker.CollectStdMethodSigs()
	out := make(map[string][]string, len(src)+256)
	for k, v := range src {
		out[k] = v
	}
	aliases := checker.CollectStdUnionAliases()
	if len(aliases) == 0 {
		return out
	}
	// 鍵快照：展開時會往 out 寫新鍵，不能在 range out 的同時寫入。
	keys := make([]string, 0, len(src))
	for k := range src {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	// union 名排序：多個 union 可能共用成員（i64 同時屬於 int 與 num）。
	// 誰先命中決定 i64.div 的回傳型別，因此必須有確定順序，不能靠 map 迭代。
	unionNames := make([]string, 0, len(aliases))
	for name, ta := range aliases {
		if ta != nil && ta.Union != nil && len(ta.Union.Types) > 0 {
			unionNames = append(unionNames, name)
		}
	}
	sort.Strings(unionNames)

	for _, unionName := range unionNames {
		members := unionMemberNames(aliases, unionName, nil)
		if len(members) == 0 {
			continue
		}
		unionTail := typeAtomTail(unionName)
		for _, key := range keys {
			// 以**最後**一個點切分：`int.int.div` 是「模組前綴 + 方法全名」，
			// 方法名是 `div`，接收者名是 `int.int`（末段 int 才是 union 名）。
			// 用第一個點切會把 `int.int.div` 切出 prop="int.div"，展開成一堆
			// 垃圾鍵（`i64.int.div`）。
			dot := strings.LastIndexByte(key, '.')
			if dot <= 0 || dot+1 >= len(key) {
				continue
			}
			recv, prop := key[:dot], key[dot+1:]
			if typeAtomTail(recv) != unionTail {
				continue
			}
			rets := src[key]
			if len(rets) == 0 {
				continue
			}
			for _, m := range members {
				newKey := m + "." + prop
				if _, exists := out[newKey]; exists {
					// 更具體（或先前的 union）已經登記：保持既有語義不動。
					continue
				}
				rewritten := make([]string, len(rets))
				for i, r := range rets {
					rewritten[i] = rewriteUnionTypeRaw(r, unionName, m)
				}
				out[newKey] = rewritten
			}
		}
	}
	return out
}

// unionMemberNames 遞迴展平 union 別名，回傳其葉子成員型別名（去重、排序）。
// 巢狀 union（`mixed = num | bool`）要展到底，否則 `mixed` 的成員鍵只會展開出
// `num`，而 `i64` 仍查不到。visited 防循環別名。
func unionMemberNames(aliases map[string]*parser.TypeAlias, name string, visited map[string]bool) []string {
	if visited == nil {
		visited = make(map[string]bool)
	}
	if visited[name] {
		return nil
	}
	visited[name] = true
	ta := aliases[name]
	if ta == nil || ta.Union == nil {
		// 非 union 別名：本身就是葉子型別（呼叫端只在 union 名上起步，
		// 這裡出現在巢狀展開的中途）。
		if name == "" {
			return nil
		}
		return []string{name}
	}
	seen := make(map[string]bool)
	var out []string
	for _, m := range ta.Union.Types {
		for _, leaf := range unionMemberNames(aliases, typeStringOf(m), visited) {
			if leaf == "" || seen[leaf] {
				continue
			}
			seen[leaf] = true
			out = append(out, leaf)
		}
	}
	sort.Strings(out)
	return out
}

// typeStringOf 取型別節點的名字。union 成員在語法上只可能是具名型別；
// 其餘形態（含 nil）一律回空，呼叫端會跳過。
func typeStringOf(t parser.Type) string {
	if t == nil {
		return ""
	}
	if nt, ok := t.(*parser.NamedType); ok && nt != nil {
		return nt.Value
	}
	return t.String()
}
