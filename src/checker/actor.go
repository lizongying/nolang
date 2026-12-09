package checker

// 本檔承載 `actor[T]` 句柄在 checker 側的型別規則。設計正典：
// docs/design/nolang-actor.md §2（語言表面）與 §7（編譯器改造）。
//
// 核心不對稱，兩處都必須遵守：
//
//	c.get()   -- 本地方法，結果就是 i64
//	h.get()   -- 跨進程 call，結果是 ?i64（遠端調用必然可失敗）
//
// 所以「接收者型別 → 方法簽名」的解析不能只有一條路：句柄要先解包成 T
// 再去查 T 的方法，查到的結果再包一層 option。resolveMethodSig（引數檢查）
// 與 inferExprType（回傳推斷）是同一條規則的兩個消費者，必須同口徑——
// 否則會重現 callee_sig.go 頂註解記錄的那種「引數查得到、回傳查不到 ⇒
// 靜默拆包」的不對稱。

import (
	"strings"

	"github.com/lizongying/nolang/ty"
)

// actorElemRaw 解包 `actor[T]` 的 T（保留原拼寫，不做正規化）。
//
// 只做拼寫層剝離，不碰 ty.Type：句柄在執行期固定是 `{id, pid, gen, node, tmo}`，
// T 只決定「方法分派到哪個型別」與「載荷怎麼解碼」，所以不需要為它建
// 任何型別物件。不是 `actor[...]` 時回 ("", false)。
func actorElemRaw(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	const prefix = "actor["
	if !strings.HasPrefix(raw, prefix) || !strings.HasSuffix(raw, "]") {
		return "", false
	}
	inner := strings.TrimSpace(raw[len(prefix) : len(raw)-1])
	if inner == "" {
		return "", false
	}
	return inner, true
}

// actorHandleElem 報告 raw 是否是 `actor[T]` / `?actor[T]`，是則回 T。
//
// `?actor[T]` 也算：option 的零值是「沒有句柄」，但一旦解包拿到句柄，
// 它上面的方法調用與非 option 句柄完全一樣。這裡刻意接受 option 拼寫是
// 因為 `h ?actor[T] = ...` 之後 `h: { ok -> ... }` 的 `it` 常被推斷成
// `actor[T]`，而某些路徑（如結構體字段直讀）會把 `?actor[T]` 原樣遞進來。
func actorHandleElem(raw string) (string, bool) {
	return actorElemRaw(ty.StripOptionRaw(strings.TrimSpace(raw)))
}

// actorOptionizeResults 把一組結果型別就地包成 option。
//
// 無條件包一層，不檢查是否已經是 `?T`：`#{actor}` 類型的方法**不允許**
// 宣告 option 結果（設計 §2.2，與「狀態必須可序列化」同類的顯式約束），
// 所以這裡不會遇到 `?T` 再包成 `??T` 的情況。若真出現，說明那條校驗漏了，
// 應該去修校驗而不是在這裡猜。
func actorOptionizeResults(results []string) {
	for i, r := range results {
		if r == "" {
			continue
		}
		results[i] = "?" + r
	}
}

// actorNamespaceArity 回 `actor.<op>(...)` 的結果個數；ok = false 表示 op
// 不是生命週期入口。
//
// 為什麼需要這張表：`actor.*` 是**生命週期入口**，不是 std 模組函式 ——
// 它們的實作由編譯器按型別生成（src/build/actor_codec.go 的
// buildActorSpawnSource / buildActorStopSource / buildActorSyncSource），
// checker 看不到函式體，也就沒有簽名可查。
//
// 少了這張表的後果實測過：`lookupReturnCount` 對 DotExpression 的接收者
// 若是「不是變數的識別字」，會退到「裸方法名」查 std 簽名表。`stop` 在 std
// 裡另有同名且無結果的函式，於是 `code, sok = actor.stop(c)` 被判成
// 「function returns 0 value(s) but 2 target(s) provided」（rfzrw1nh）——
// 錯得很有說服力，因為它確實查到了一個叫 stop 的函式，只是不是這一個。
//
// 為什麼只給個數不給型別：`spawn` 的結果型別取決於實參
// （`actor.spawn(counter{})` → `?actor[counter]`），在這一層拿不到可靠的
// 實參型別；而呼叫點的宣告（`h ?actor[counter] = ...`）本來就寫了型別。
func actorNamespaceArity(op string) (int, bool) {
	switch op {
	case "spawn":
		return 1, true
	case "stop":
		return 2, true
	case "sync":
		return 1, true
	// `actor.self()` —— 本 Actor 的自身句柄（`actor[当前类型]`）。`awy` 组内
	// `ac {}` / `co {}` 块里的 `it` 绑到它上面：块内要给自己发消息、或把
	// 自身句柄交给子 Actor，都需要一个不依赖方法接收者的入口。
	case "self":
		return 1, true
	}
	return 0, false
}
