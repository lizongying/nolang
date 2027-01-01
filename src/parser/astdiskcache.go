package parser

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lizongying/nolang/lexer"
)

// # Cache-key policy (ASTVersion retired 2026-12-31)
//
// The on-disk cache key is (source content hash + ExternSignatureFingerprint
// salt + SrcSigKey). SrcSigKey — the build-time-injected hash of EVERY
// participating source (std .no files plus all parser/hir/mir/… Go sources,
// see src/hash.noml) — makes any change to the parse output shape, the gob
// wire layout, or any lowering input invalidate stale entries AUTOMATICALLY.
// The hand-written ASTVersion knob that used to drive this is gone: its only
// failure mode was a forgotten bump silently decoding old cache files into the
// new struct, and that class of staleness is now structurally impossible.
//
// The old two-sided split still holds and is worth restating: changes to what
// ParseProgram RETURNS (surface AST shape, gob layout, parse-time side tables)
// affect every cache consumer; changes strictly downstream of the cache
// (HIR lowering, monomorphisation, assembly renaming, clone isolation) never
// invalidate an AST blob. Downstream shapes are documented by hir.HIRVersion
// (documentation only — there is no HIR disk cache yet).
//
// The entries below are history. Everything before 2026-10-21.2 was written
// under the old "bump for any change to the lowering pass" rule, so several of
// them record lowering changes that would not have required a bump even then;
// they are kept verbatim because they document what the stale-blob failure
// looked like each time.

// 2026-10-11.1 — walkProgramNodes switched from per-unique-node to
// per-occurrence indexing (see the comment on walkProgramNodes): the old
// encoding attached nodeSem entries to the wrong nodes after a gob round-trip.
// The uint32 keys keep their type, so old entries would still DECODE — they
// must be invalidated by this bump or a stale blob would restore a wrong
// mapping instead of failing.
// 2026-10-11.2 — CachedProgram now implements GobEncoder/GobDecoder, so its
// serialization changed from "gob of the struct" to "gob of a deterministic
// shadow with key-sorted maps" (see astcache_det.go). Old entries decode into
// a different wire shape and must be invalidated.
// 2026-10-12.1 — the unified option rule (D6/D1) changed what ParseProgram
// PRODUCES without changing the wire shape: `x = a + b` (and `a - b`, `a * b`,
// and annotated arithmetic) now gets a synthesized `?T` type annotation from
// the lowering pass, and `#{overflow=…}` no longer downgrades it to a plain
// int. The added `matchArm.valueCtx` field is unexported, so gob ignores it and
// old blobs still decode — but they decode into the PRE-CHANGE lowering result.
// A stale entry therefore silently resurrects the old semantics (measured: a
// `no vet` false-positive `ovf-int-default` on `main` as the sole function with
// a 2-statement body, reproducible only on a cache HIT and gone under
// NOLANG_AST_CACHE_OFF=1). Bump so every stale entry is invalidated.
//
// 2026-10-12.3：D7-R1 反轉 —— 重新載入 bounds.go 的「可證明越界安全」豁免
// （p.inBoundsIdx / isSafeIndexBase 早退 / AnalyzInBoundsForFunc 合併 /
// checker + fmt 三方位接）。這會改變 lowering 的輸出形狀（無數取不再被降級成
// option、不再插入 __cap_N / match 區塊），屬必 bump 的 lowering 變更。
//
// 2026-10-13.2：15c72ccd 之後的提交（c721fe6c 裸 match 降級 + */** 速寫、
// 762ea045/33055cc5 解析期推斷區域變數與函式回傳型別）都改變了 ParseProgram
// 的**輸出形狀**卻沒有 bump——按上方 rule of thumb 這就該 bump。影響面只到
// Tier 1（入口檔 + 本地模組，見 build.parseFile / CompileTarget）：開發期設了
// NOLANG_STD_SRC 時，std 模組走 parseEmbeddedProgram，既不讀也不寫 Tier 1；
// Tier 0 blob 由 make 的 STDSIG_GEN 依賴（含 src/parser/*.go）自動重烤，加上
// ExternSignatureFingerprint 折入了 ASTVersion，雙重自洽，無需靠本次 bump。
// （更正：先前把 `no test test-std/src/ed25519.no` 的簽名 S 全 0 歸因於陳舊 Tier 1
// blob，為誤判——該症狀是 std 模組的 MIR 降級缺陷：lowerIf 在 arm body 走安全
// 索引後未替當前 block 接上 terminator，已由 src/mir/hir2mir.go 修正。當時 scratch
// 檔的內容是新增的，Tier 1 必然 miss；sc-muladd 所在的 std 又不經過 Tier 1，所以
// NOLANG_AST_CACHE_OFF 兩側看到的其實是不同世代的 bin/no（平行 session 在中間
// 重建過），那個 A/B 不成立。）
//
// 2026-10-14.1：補齊 parse 期區域變數型別推斷的兩個缺口，改變 ParseProgram 的
// 輸出（更多 LetStatement 帶上推斷型別，進而使 inferOptionArith 為更多算術綁定
// 合成 `?T`）：
//   - 裸標量字面量（`j = 1` / `f = 1.5` / `s = 'x'` / `b = true` / `c = "a"`）
//     的推斷型別原本只寫進 stmt.Type（IsInferred）而未登記語義表，導致
//     signedIntOperandType 對「推斷出的有號整數區域變數」查不到型別；
//   - 識別符賦值 `x = y` 未傳播 y 的已知型別，`i = 0; j = i` 這條鏈斷在 j。
//
// 兩者疊加使 `p-opt = j + 1` 推不出 `?i64`，ok arm 永不命中而落到 fallback。
// 實測 nojq dec-valid 的科學記數分支：`1e3`/`1E3`/`1.5e2`/`1e0` 被誤判 invalid，
// 且只在 Tier 1 cache HIT 時復現、`NOLANG_AST_CACHE_OFF=1` 即消失——正是本檔
// 開頭 rule of thumb 描述的陳舊 blob 症狀。按該規則 bump 以失效所有舊條目。
//
// 2026-10-15.1：D7 最終定案（兩層分離）—— isSafeIndexBase 不再依據 p.inBoundsIdx
// 對「可證明越界安全」的讀取早退，in-bounds 讀取照常降級為 option（用戶側必須
// 解包；內部消除改由 codegen/MIR 負責）。這改變 lowering 輸出形狀（更多 __cap_N
// / match 區塊），屬必 bump 的 lowering 變更。
// 2026-10-15.3：D9 place-match 寫入（多行形式；match 臂以换行分隔）—— lowering
// 在 statement 語境的安全索引 match ok 臂內把 `it = v` 改寫為寫回序列，並新增
// AssignExpression.IsSynthetic 欄位（gob 編碼形狀改變，舊緩存缺該欄位會讓
// idxwrite 檢查漏跳合成節點，故必須 bump）。
//
// 2026-10-16.2：`matchArm` → 導出 `MatchArm`，且**全部 18 個欄位改為導出**
// （含原本刻意保持未導出的 `valueCtx`）。動機：`SurfaceMatch.Arms` 的載荷在別的包
// （checker / formatter / `no ast`）完全不可見——這是「checker 前移」的根因，
// 見 docs/design/nolang-parser-lowering-invariants.md §15。
//
// **本次刻意不 bump**（維持 2026-10-16.1）。理由：本檔的 bump 判準是「改變
// ParseProgram 的**產出**」（rule of thumb：「a semantics-only change would
// otherwise be masked by cached blobs」），而本次是純 Go 可見性改名——
// ParseProgram 的 AST 逐位元組不變（由 532 檔語料門禁
// TestSkipLoweringMatchesDefaultPath 與 parser/hir/mir 全套綠燈證明）。
// gob/mm-ast 的線形確實變了（gob 只編碼導出欄位），但 `MatchArm` 值只存在於
// `SurfaceMatch` 內，而 SurfaceMatch 在 ParseProgram 內必被 lowering 展開、
// 永遠不會進 blob（見 MatchArm 的型別註解與 :750 的歷史註解），故沒有任何
// 既有 blob 會含 MatchArm 資料、沒有任何快取會解碼成不同結構。
// ⚠️ **若 S1 讓 SurfaceMatch 存活到序列化，那時必須 bump。**
// 另：把 `parseMatchExpression` 內的既有同名區域型別改名為 `deprecatedMatchArm`，
// 以免在該函式作用域內遮蔽包級 `MatchArm`。
// 2026-10-16.3：InBounds 從 IndexExpression 移至 NodeSemantics side-table，且 bounds
// analysis 在 ParseProgram 前置準備、只讀 AST。這改變 AST/gob shape 與 cached semantic
// metadata；舊 Tier-1 blob 既沒有 side-table proof，又可能把 AST InBounds 欄位解碼丟棄，
// 必須失效，避免 cache HIT 令 HIR 靜默漏掉 FlagInBounds。
//
// 2026-10-16.4：S3 修復——`inferOptionArith` / `synthesizeNullableType` 不再就地寫
// `s.Type = &NullableType{IsInferred: true}`，改把推斷 `?T` 字串記入
// `NodeSemantics.InferredType` side-table。AST 不再帶這個語義事實，舊 blob 若
// 反序列化會得到 `s.Type == nil` + 空的 InferredType，使 ASTToHIR 的 Type ID 變成
// NoID（不再輸出 `?i64`）；必須 bump，否則 cache HIT 會在 24/532 corpus 檔產生
// 與預設路徑不一致的 HIR（parser/dump/s3_breakdown_test.go 的 typeSynth 桶）。
// 2026-10-18.1：S1 翻轉——`ParseProgram()` 的默認路徑**保留 SurfaceMatch**
// （`deferMatchDesugar` 從「展開 match」改為「保留並只跑預檢」），
// `LowerSurface` 不再展開 match，降糖改由 `ASTToHIR` 的 `case *SurfaceMatch`
// 負責。ParseProgram 的**產出**因此改變：match 語句從降糖後的 IfExpression 鏈
// 變成 SurfaceMatch 節點。緩存鍵 = 源碼哈希 + ASTVersion + salt，**不含文件路徑、
// 不含二進制版本**（見 UserASTCache 註釋），所以不 bump 的話：舊二進制（翻轉前）
// 解析並寫入的已降糖 AST blob 會被新二進制命中，`no build` 拿到一棵沒有
// SurfaceMatch 的樹——S1 的行為被靜默退回翻轉前，且這種「假綠」只在緩存命中時
// 出現（NOLANG_AST_CACHE_OFF=1 復測即暴露）。2026-10-16.2 的註釋已預言此場景
// （「若 S1 讓 SurfaceMatch 存活到序列化，那時必須 bump」）。
// 2026-10-21.1：S5 stage 2–4 —— `LetStatement.IsModuleConst`、
// `CommentedNode.SourceFile`/`ModuleOwner`、`FuncSignature.VariadicUnion`/
// `GenericUnion` 共 5 個 AST 欄位刪除，事實遷入 SemanticContext side-table
// （nodeSem）。gob 版面改變：舊 blob 的欄位流會被新 decoder 靜默丟棄，
// 若不 bump，快取命中會讓這些事實「憑空消失」（nodeSem 鏡像雖已補齊，
// 但舊 blob 的 nodeSem 本就沒有這些鍵）。⚠️ stage 2/3 落地時漏了 bump，
// 本次一併作廢全部舊 blob。
// 2026-10-21.2：S5 stage 5 —— `LetStatement.Type` 的裝配期覆寫遷入
// `NodeSemantics.TypeOverride`（detNodeSem 鏡像同步）。嚴格說這次是**新增**
// 欄位（gob 向前相容、零值省略，且快取存的是解析產出、永遠不含 TypeOverride
// 條目），不 bump 也未必出事——但 stale-cache 故障只在 HIT 且難復現，
// bump 的代價是一次性作廢，故按慣例保守 bump。
//
// **2026-10-21 S6：本次刻意不 bump（維持 2026-10-21.2）** —— 這是新政策
// （上方 C9）的第一個適用者。S6 只做三件事：把 bump 規則改寫成兩向清單、
// 新增 `hir.HIRVersion` 承擔降糖/裝配形狀版本、補 G7 門禁
// （`TestCachedASTLowersToIdenticalHIR`）。三件都不改變 ParseProgram 的產出、
// 也不改變 gob 版面，按新規則不 bump。若這裡反而 bump，就等於用行動否定剛寫下
// 的政策——HIR 側的形狀變更永遠不該作廢 AST blob。
// 2026-10-22.2：同日的兩處 lowering 變更叠加（皆改變 ParseProgram 的輸出形狀）：
//  1. 捕獲 pass 的 `wasDeclared` 刪除 `localDeclaredType` 回退（見 2026-10-22.1
//     段）：解析期推斷型別不再冒充「已宣告」，捕獲目標現在一律補 `a ?T = nil`
//     預宣告。
//  2. 算術根的 inner 推導補正（lowering.go maybeCaptureOptionAssign）：結果型別
//     ≠ i64 的算術捕獲（浮點 `a * b` 兩側皆 ?f64 ⇒ ?f64；str 拼接 ⇒ ?str）不再
//     硬編碼 i64——舊行為會把預宣告弄成錯誤的 `c ?i64 = nil`（實測
//     tests/arr-test-tmp.no：checker 據此誤報格式串 'g' vs '?i64'）。整數算術
//     （任意寬度）結果 payload 一律 i64 的慣例不變（實測 aes-vectors：覆寫成
//     ?byte 會讓 codegen 的 option wrap 發出 trunc i64→i8 而 LLVM 驗證失敗）。
//
// 2026-10-22.3：移除 `#{intrinsic}` 註解——連帶刪除 `FunctionDefinition.Intrinsic`
// 這個 AST 欄位（parser/annotation.go 不再寫入、`no ast` 的 dump 欄位同步消失、
// checker 的 i3k422u3 抑制改由 `#{buildin}` 獨力承擔）。gob 版面改變：舊 blob 的
// Intrinsic 欄位會被新 decoder 靜默丟棄（該旗標只影響 checker 的返回值校驗、
// 不進 HIR），但按 C9 規則「刪除節點欄位」即屬必 bump（surface AST shape 改變），
// 2026-10-23.1：THIR Stage 2 —— RTFlags / OpeningBraceComment 從
// `NodeSemantics` 遷到獨立的 `FmtTrivia` 表（`Program.FmtTrivia`）。gob 版面
// 改變：`detNodeSem` 少了兩個欄位，舊 blob 解出的 NodeSemantics 會帶著已被
// 廢棄的位元；且新表**刻意不入 detProgram**（formatter-only trivia，fmt/LSP
// 一律 fresh parse 而從不讀快取），故解碼後 `Program.FmtTrivia` 為 nil。按
// C9 規則「detNodeSem 欄位增刪」即屬必 bump，作廢全部舊 blob。
//
// 2026-10-23.2：THIR Stage 3 —— `RawAnnotations` / `Annotations` /
// `PlatformKeys` / `GenericParams` 從 `NodeSemantics` 遷到獨立的 `AnnTable`
// （`SemanticContext.anns`）。gob 版面改變：`detNodeSem` 少四個欄位，註解改由
// `detCached.Anns`（occurrence 編號鍵）承載。🔴 這裡**必須** bump 且是雙向的：
// 舊 blob 解出的註解表為空，而註解驅動平台過濾 / 溢位處理 / 索引守衛——丟失
// 不報錯，只會靜默生成錯誤的程式。作廢全部舊 blob。
//
// 2026-10-23.3：THIR Stage 4 —— `InferredType` / `InferredByOptionArith` /
// `TypeOverride` 從 `NodeSemantics` 遷到獨立的 `TypeFacts` 表
// （`SemanticContext.typeFacts`）。gob 版面改變：`detNodeSem` 少三個欄位，
// 型別事實改由 `detCached.TypeFacts`（occurrence 編號鍵）承載。
// 🔴 必 bump（`astdiskcache.go` 的 MUST-bump 清單點名 `InferredType` 屬
// 「parse-time side table that HIR consumes」）：舊 blob 解出的型別事實表為空，
// `?T` 推斷消失 → KLet 的 HIR Type 變空、checker 四處 option 豁免失效；
// 裝配期有效型別覆寫丟失 → 退回宣告型別。全部靜默，不報錯。
//
// 2026-10-23.4：THIR Stage 5 —— 剩餘 9 個欄位（EmbedData / EmbedFiles /
// Callee / IndexInBounds / ModuleConst / SourceFile / ModuleOwner /
// VariadicUnion / GenericUnion）從 `NodeSemantics` 遷到獨立的 `NodeFacts` 表
// （`SemanticContext.nodeFacts`），`NodeSemantics` 自此成為空殼。gob 版面改變：
// `detNodeSem` 清空，事實改由 `detCached.NodeFacts`（occurrence 編號鍵）承載。
// 🔴 必 bump（MUST-bump 清單點名 `embed data` / `IndexInBounds` /
// `ModuleConst` / `SourceFile` / `ModuleOwner` 五項）：舊 blob 解出的節點事實表
// 為空，診斷歸因靜默回退成主檔路徑、常量傳播與索引守衛豁免靜默失效、
// union 單態化標記消失（Tier-0 std blob 路徑不重跑 monomorphizeUnions，
// 無法自行補回）。作廢全部舊 blob。
//
// 2026-10-23.5：THIR Stage 7 —— 刪除 `NodeSemantics` 空殼與整條 nodeSem 通道：
// `SemanticContext.nodeSem` / `ensure` / `HasSemantics`、`CachedProgram.NodeSem`、
// `SerializeNodeSem` / `RestoreNodeSem`、`detNodeSem` / `detU32Sem` /
// `detCached.NodeSem`。**無任何欄位搬運**：Stage 2–5 已把 18 個欄位全部遷到
// `FmtTrivia`（不進 blob）/ `AnnTable` / `TypeFacts` / `NodeFacts`，本輪是純機械
// 刪除；`SerializeNodeSem` 自 Stage 5 起恆回 nil、`RestoreNodeSem` 恆為 no-op，
// 故資料面零變化。
//
// gob 版面改變：`detCached` 少一個欄位。舊 blob **仍能**解碼（gob 忽略流裡多餘
// 的欄位，且 `NodeSem` 恆為空、解不出任何東西），但依 C9 MUST-bump 第 2 條
// 「gob 版面改變」**仍須 bump** —— 版本號是「blob 與本版編譯器匹配」的唯一憑證，
// 解碼容忍不等於語義正確。作廢全部舊 blob。
//
// 2026-10-26.1：註解回歸 AST —— 刪除 `AnnTable` 整條通道（`SemanticContext.anns`
// / `NewAnnTable` / `Set` / `Of` / `Len` / `Clone` / `Merge`、`CachedProgram.Anns`、
// `SerializeAnns` / `RestoreAnns`、`detCached.Anns` / `detU32Anns` /
// `detFromAnnsMap` / `detToAnnsMap`），`#{...}` 條目改為住在節點上
// （`AnnotatedNode`，嵌入 `CommentedNode` / `StructField` / `EnumValue` /
// `TaggedEnumVariant` / `AssignExpression` / `SurfaceMatch`）。
//
// 🔴 必 bump，理由有三層，每一層單獨就足夠：
//  1. surface AST 形狀變了（MUST-bump 第 1 條）：六類節點各多一個
//     `Annotations []*AnnotationEntry` 欄位，gob 會把它們一起編碼；
//  2. gob 版面變了（第 2 條）：`detCached` 少一個欄位 `Anns`；
//  3. 註解是 HIR 消費的 parse-time side table（第 3 條）：`#{index-out}` 驅動
//     索引守衛、`#{overflow}` 驅動算術處理、`#{platform}` 驅動平台過濾。
//
// 舊 blob **不能**靠 gob 的「忽略多餘欄位」容錯：舊 blob 的註解只活在流裡的
// `detCached.Anns` 中，而新版解碼器已無該欄位 ⇒ 解出的樹上零註解，全部
// 註解驅動行為靜默失效（不報錯，只生成錯誤的程式）。這正是本輪改動要消滅的
// 那種「靜默丟失」形態，所以**必須**作廢全部舊 blob。
//
// 2026-10-26.2：`TypeFact` 刪除 `ByOptionArith` 欄位。它是「`InferredType` 由誰
// 寫入」的一 bit 標記，唯一消費者是 `maybeCaptureOptionAssign` 的根-算術短路，
// 而該短路其實是 `inferOptionArith` 在**同一次 `LowerSurface` walk 內**的局部
// 判定結果 ⇒ 改為 walker 把回傳值直接傳參，不再進副表。
//
// 🔴 必 bump（第 2 條「gob 版面改變」）：`TypeFact` 是 `detCached.TypeFacts` 的
// 線值，少一個欄位即版面變更。舊 blob 仍能解碼（gob 丟棄多餘欄位），但此欄位的
// 存在本身就證明「blob 與本版編譯器匹配」不成立；且此輪同時改了
// `maybeCaptureOptionAssign` 的簽名與短路條件（屬 parse-time 產出形狀），
// 舊 blob 是舊 walk 的產物，語義上不可重用。
// 2026-10-26.3：`CachedProgram` 收斂為**只有 `Prog`** —— `TypeFacts` / `NodeFacts`
// 兩個欄位連同它們的 `detCached` 鏡像（`detU32Facts` / `detU32NodeFacts` /
// `detNodeFact` 及四個轉換函式）全部刪除；解碼後改由 `BuildSemViews`
// （semviews.go）重走整棵樹重建。
//
// 動機不是體積（實測 gzip 只差 0.09%），是**邊界**：這個 blob 是「結構化的原始碼」，
// 未來可能換序列化格式、且要作為**分發格式**，所以不得夾帶任何編譯器推導結果 ——
// 推導規則會隨編譯器版本變化，而快取鍵（內容哈希 + ASTVersion + salt）看不到
// 編譯器建置。同一件事有兩個真相來源（樹 vs 副表）本身也會漂移。
//
// 🔴 必 bump（第 2 條「gob 版面改變」，且是雙向的）：
//   - 舊 blob 裡多出來的 `TypeFacts` / `NodeFacts` 欄位會被新 decoder 靜默丟棄
//     （gob 忽略流裡多餘的欄位），所以「能解碼」不等於「語義正確」；
//   - 若沿用舊版本號，新二進位會 HIT 到舊 blob 並**看起來一切正常**，實際上
//     `?T` 推斷與索引證明全部缺失 —— 正是本輪要消滅的那類靜默失效。
//
// `TypeFacts` / `NodeFacts` 型別本身仍保留 `GobEncode`/`GobDecode` 空方法：它們
// 沒有導出字段，直接 gob 編碼 `*parser.Program` 的路徑（mmast_test.go 模擬舊格式）
// 仍會碰到，缺了會報 `no exported fields`。
//
// 2026-11-03.1：嵌套容器字面量的 let 預推斷改為遞迴展開（inferLiteralElemTypeName，
// src/parser/stmt.go）——`m = [[1, 2]]` 的 stmt.Type / sem.VarTypes 從壓平的
// `[]i64` 變成 `[][]i64`。屬 parse-time 產出形狀變化（IsInferred 型別節點與
// sem 型別表都會被序列化/重放），舊 blob 讓 checker 逐元素檢查誤報 os0j8ix4。
// 🔴 必 bump（第 3 條「parse-time 推斷形狀改變」）：不改內容只改編譯器 ⇒ 快取鍵
// 不動，舊 blob 恰好 HIT（2026-11-03 index-compare 實測被坑，靠 rm 緩存目錄繞過）。
//
// 2026-11-04.1：`...` 從「`..` + `.`」兩個 token 收成單一 token（ELLIPSIS3），
// 並在語句位置產生新的 AST 節點 EmptyStatement（佔位陳述，見 ast.go）。屬
// 「parse-time 產出形狀改變」：同一份原始碼的 AST 多了一種節點，
// `[0...count)` 由「合法（範圍+隱式 self）」變成語法錯誤。舊 blob 會把
// 三點寫法當成合法的 RangeExpression 直接餵給下游，與新語義衝突。
// 2026-11-06.1：新增陳述層級節點 BlockMatchStatement（`{ body }: { arms }`）。
// 屬「surface AST 形狀改變」：同一份原始碼的 AST 多出一種節點，舊 blob 會把
// `}: {` 餵成三個互不相干的陳述（bare block / stray COLON / bare match），
// 與新語義衝突，故必 bump。
// 2026-11-06.2：索引主體的值位置 match `x = c[i]: { ok -> … }` 现在**会**把
// `: { … }` 附加到索引表达式上（parser/expr.go 后缀循环之后的新分支）。同一份
// 原始碼的樹因此從「`x = c[i]` + 主體為空的裸 match」變成「`x` 的賦值右值是
// SurfaceMatch(主體=IndexExpression)」。舊 blob 仍是裂開的那棵樹，`-> DEF` 臂
// 形同不存在（越界取 0 而不是 DEF），故必 bump。
// 2026-11-07.1：索引基底判定統一（indexBaseContainerRaw）——`.field[i]` /
// `self.f[i]` / `a.b.f[i]` / `a[i].f[j]` 不再被當成「非安全索引基底」，讀取
// 因此**變成** `?T`（值位置 match 會歸一化成 `__match_subj ?elem`）；同時
// place-write 的寫回基底由「識別符名字」改為「基底表達式」，`.keys[i]: {
// ok -> it = v }` 從「靜默丟棄寫回」變成真的寫回元素。同一份原始碼的樹與
// 降糖結果都變了，舊 blob 仍是不 option 化、不寫回的那棵，故必 bump。
// 2026-11-08.1：lexer 不再按位元組判斷字母（isLetter 只看 ASCII），並把多字節
// 碼點整顆報成 ILLEGAL。同一份含非 ASCII 文字的源碼，樹從「IDENT("\xe5")
// + ILLEGAL 位元組碎片」變成「每個碼點一個 ILLEGAL」，故必 bump。
// 2026-11-08.2：值位 match 的主語是呼叫表達式時（`v = f(...): { ok -> it }`）
// 現在也會推出主語型別，合成的 `let it` 因而帶上 elemType。同一份原始碼的降糖
// 結果從「it 無型別」變成「it: T」，舊 blob 是前者，故必 bump。
// 2026-11-08.3：值位 `expr: { ... }` 的 `: {` 附加從「只認索引主語」擴到呼叫主語，
// 且 option 回傳的呼叫主語會歸一化成 `if 1 { let __match_subj ?T = <call>; ... }`。
// 同一份原始碼的樹從「`v = f()` + 裸 match 兩條陳述」變成「單一值位 match」，
// 舊 blob 是前者，故必 bump。
// 2026-11-08.4：值位 match 的**方法呼叫**主語現在真的歸一化成 `__match_subj ?T`
// 了。此前兩處簽名查表都落空（H0 scratch parser 用 fd.Results 把方法的隱含
// `self` 也算進回傳列表；LLVM 路的 callee 已降成帶點的 Identifier，方法簽名卻
// 在 methodSignatures 裡），`returnTypeFromCallExpr` 恆回空 ⇒ 不歸一化 ⇒ ok 臂
// 沒有 `let it` ⇒ 臂內讀到 0。同一份原始碼的樹從「裸呼叫 + 無 it 綁定」變成
// 「`if 1 { let __match_subj ?T = <call>; ... }` + `let it T`」，舊 blob 是前者，
// 故必 bump。
// 2026-11-08.5：值位 match 的主語放寬到**任意表達式**（典型是中綴算術
// `r = a % b: { ok -> it  -> 0 }`）。`: {` 的附加從 Pratt 中綴迴圈之前
// 挪到之後也補一次（CTX_EXPR 閘門），option 算術主語會歸一化成
// `if 1 { let __match_subj ?T = <expr>; ... }`；同時值位 match 的結果變數
// 會把 payload 型別登記進語義副表，讓後續算術／下一段 match 的 `let it`
// 有型別。同一份原始碼的樹從「`r = a % b` + 主體為空的裸 match 兩條陳述」
// 變成「單一 SurfaceMatch(主體=InfixExpression)」，舊 blob 是前者，故必 bump。
// 2026-11-09.1：option 算術主語的型別推斷鏈補上 *PrefixExpression（一元
// `-` / `+`）。`.cap - ((-idx) % .cap): { ok -> it  -> }` 過去因一元負號
// 不在 partialArithElem / operandAllowsIntFallback /
// optionArithSubjectOperandInt 而整棵樹回 ""，舊 blob 沒有對應的
// `__match_subj ?i64` 歸一化，故必 bump。
// 2026-11-09.2：欄位／索引目標賦值的**右值**改在 CTX_EXPR 下解析
// （parseAssignValueExpr）。`b.n = b.n + 1: { … }` 的 `: {` 從「掛在整個賦值
// 外層」變成「掛在右值上」：同一份原始碼的樹從
// `SurfaceMatch(主語 = AssignExpression(b.n, b.n+1))` 變成
// `AssignExpression(b.n, SurfaceMatch(主語 = InfixExpression))`，舊 blob 是
// 前者，故必 bump。
// 2026-11-09.3：新增 Program.Doc（模組 doc）。檔案開頭以「無點 doc 錨點」
// （`; [arr](#arr)`）收尾的那段註解，從「首個宣告的 Doc」改掛到 Program.Doc：
// 樹上多了一個欄位、且 detProgram 影子也多一個（gob 線格式變），舊 blob 的
// 首個宣告會多帶一段註解而 Program.Doc 是 nil，故必 bump。
// 2026-11-09.4：option 算術型別鏈補齊四條來源 —— `.len()` / `.cap()` 的
// i64 回傳（builtinContainerMethodReturnType）、呼叫運算元的
// signedIntOperandType 分支、字面量與 self RHS 的 astLocalVarType 回放、
// 以及 LowerSurface 綁定 p.prog（此前只有單測手動設定，生產路徑的 AST
// 回放恆回空字串）。同一份原始碼會多出／改變一批 let 的 InferredType
// （`n = data.len() / 16` 由「無型別」變 `?i64`），舊 blob 沒有這些事實，
// 重用會退回「ok 臂永不命中」的老症狀，故必 bump。
// 2026-11-09.5：astLocalVarType 的 AST 回放補上 range-for 迭代變數
// （gatherForStatementsInFuncScope + iterVarType）。此前 `i <- [a..b]` 的 `i`
// 不是 LetStatement、問不到型別，迴圈體裡 `t = i + 1` 不被發成 `?i64`，
// 值位 match 的 ok 臂因此永不命中（bigint._div-i64 的 rem 從不更新，
// f64.to-str 輸出退化成亂碼）。舊 blob 沒有這些 let 的 InferredType，故必 bump。
// 2026-11-09.6：三條型別鏈同時補齊 —— 位元／移位右值的型別登記
// （inferBitwiseResult）+ signedIntOperandType 的位元分支；`x.field` 的欄位
// 型別回放（astFieldAccessType，接上 computeAstLocalVarType 與
// signedIntOperandType）；以及值位 match 主語為欄位時的 `it` 綁定
// （buildItBinding 收 DotExpression）。同一份原始碼會多出一批 let 的
// InferredType（`c = a & 255` 之後的 `c % 10` 由裸 i64 變 `?i64`、
// `y = d.year` 由無型別變 i64）與一批先前沒有的 `it` 綁定；舊 blob 沒有這些
// 事實，重用會退回「ok 臂永不命中」「it 恆 0」的老症狀，故必 bump。
// 2026-11-10.1：UnwrapAssignStatement 新增 OverflowMode 欄位，並在降糖時複製到
// 合成的 `__unwrap_N = <rhs>`（及 option 運算元守衛 `__opt_N = ...`）。舊 blob
// 沒有這個欄位，重用會讓 `?=` 上方 #{overflow=wrap} 重新退回預設「溢出回 err」
// ——正是 `no fmt` 把該註解判成無效刪掉的同一批位置。故必 bump。
// 2026-11-10.2：parseStructLiteral 把無值欄位（`ops: []` 後另起一行的 `i64`
// 這類幽靈欄位）從「靜默收成 StructField{Value:nil}」改成硬錯誤並跳過。舊 blob
// 是解析成功的 AST，重用會連 parse 都跳過 ⇒ 新診斷完全不觸發。故必 bump。
// 2026-11-10.3：parseStructLiteral 現在把欄位上方的獨立 `;` 註解收進
// StructField.Doc（過去留在 p.comments，被字面量後第一條陳述收走）。舊 blob 的
// 欄位 Doc 是 nil，重用會讓 formatter 繼續把欄位說明印到 `}` 之後。故必 bump。
// 2026-11-12.1：parseAnnotationStatement 的可附加目標新增 DOT。`.n = .n + 1` /
// `.cnt == 0 -> …` 這類以接收者起首的陳述，過去拿到的是「獨立 AnnotationStatement
// + 目標陳述」兩條節點（註解等於死行）；現在註解掛到目標陳述本身並寫入
// OverflowMode。同一份原始碼的 AST 形狀因此改變（少一條 AnnotationStatement、
// 目標陳述多一條 side-table 記錄與 OverflowMode），舊 blob 重用會維持死行語義
// ——`src/std` 有 152 處 `#{overflow=wrap}` 因此從未生效。故必 bump。
// 2026-11-12.2：StructDefinition 新增 Builtin 欄位（`#{buildin}` 佈局聲明標記）。
// 舊 blob 沒有這個位元，重用會讓 str / txt / vec / arr 的佈局聲明重新被當成普通
// struct 參與模組前綴（改名成 `txt.txt`、方法改名成 `txt.txt.to-str`、型別引用
// 改寫成 `txt.txt`）⇒ `unknown callee txt.to-str` 與 `%txt_txt` 全面復發。
// 2026-11-13.1：FuncVarTypes 的 blob 口徑改為「解析期快照」（見 semviews.go
// 坑 7）。舊 blob 帶的是 lowerProgram 跑完的最終表，重用會讓重建走查起點多出
// 推斷條目 ⇒ ?T 推斷分叉（std/bigint.no / dom.no / yaml.no）。故必 bump。
// 2026-11-13.2：Parameter 刪除 DefaultExpr 欄位（參數默認值語法整體移除）。
// gob blob 形狀改變，舊 blob 重用會把已刪欄位當成 trailing data 或直接解碼失敗。
// 故必 bump。
// 2026-11-14.1：collectLocalTypes 新增「純別名到已知位置型容器」（`c = s`）的
// idxLocalTypes 登記。舊 blob 的 IdxLocalTypes 少這批條目，重用會讓
// `c0 ?= c[0]` 的元素型別重新推不出 ⇒ `__unwrap_N` 無型別 ⇒ ok 臂綁成
// `const c0:void`（§5.2q 的 deep-clone t4）。故必 bump。
// 2026-11-14.2：option 算術主體的型別推斷（optionArithOperandInt 系列）新增
// 「呼叫運算元」這一格（inferCallArithSubjectElem；回傳 `?T` 的呼叫取 T）。
// 舊 blob 帶的 `__match_subj_L_C` 型別條目少這批，重用會讓
// `n = data.len() - 1: { ok -> it }` 這類主體不歸一化 ⇒ ok 臂的 `it` 無綁定
// ⇒ 觀測值恆為 fallback 臂（§5.2v）。故必 bump。
// 2026-11-14.3：值位 match 的結果型別推斷（inferValueMatchResult）補上
// 「臂尾轉型」這一格：臂尾型別可靜態判定且與主語 option payload 不同時，
// 改登記臂尾型別（與 checker.inferExprType(*SurfaceMatch) 同口徑）。舊 blob
// 把 `v = fields[0]: { ok -> it.to-i64()  -> _ }` 的 v 記成 `str`，重用會讓
// src/std/net/net.no 的 Linux ifconfig-list 發出 `store i64 %str-long`
// （corpus-smoke 在 ubuntu 上以此紅）。故必 bump。
// 2026-11-17.2：新增 `chan[T]` 通道型別與通道語法：AST 多了 ChanType、
// ChanSendStatement 兩個節點，IterationExpr 多了 IsChan / ChanValue 兩個欄位，
// 且 `<- ch: { ... }` 會脫糖成 ForStatement。gob blob 形狀改變，舊 blob 重用會
// 把通道接收迴圈讀回成裸 match（語意全非），故必 bump。
// 2026-11-17.4：`i <- ch: { ... }` 的三態/元素形態改在**解析 body 之前**用 token
// 判定（parseChanLoopBody），並把 `{ ok -> ... }` 這種省略主語的寫法合成成
// 「對迴圈變數的 match」。舊 blob 把這類寫法記成元素形態（ChanValue=true）且主語
// 為空，重用會讓 `it` 綁到空值（`co f(it)` 的實參降成 void），故必 bump。
// 2026-11-18.1：`co` 改成「只能獨立成句的過程 spawn」，並新增閉包形式
// `co { ... }`（AST 上是 CoExpression 包一個零參數 FunctionLiteral）。舊 blob
// 裡的 `r = co f(x)` 會在新語義下少一個語句位置檢查，故必 bump。
// 2026-11-18.2：通道接收迴圈合成的 match 不再繼承外層的 CTX_EXPR
// （parseChanRecvSugar / parseChanLoopBody 都先 filterOut 掉）。舊 blob 若在值語境
// 裡帶過 `<- ch: { ok -> r = it }`，會記成解析失敗後被丟掉的空 block，故必 bump。
// 2026-11-24.1：Program 新增 SourcePath / ModulePath 兩個隱式註解，detProgram
// 影子同步攜帶；gob 往返的樹比舊版多兩個欄位，舊 blob 不解碼新欄位，故必 bump。
// 2026-11-27.1：prepareInferredTypes 現在綁定完整 Program，讓 fresh parse 與
// CachedProgram 重建都能解析 self 欄位型別；舊 blob 的推斷事實可能仍缺這批
// InferredType，重用會改變 option 算術與值位 match 的 HIR，故必 bump。
// 2026-11-27.2：receiver 型別恢復收斂到 value-match subject 的可達依賴，且
// AST replay 快取依接收者上下文分鍵；無關 self-field 算術不再取得推斷型別，
// 舊 blob 重建會保留舊的過度推斷，故必 bump。
// 2026-11-27.3：assignment RHS 上的 value match 也恢復 subject 依賴；欄位／
// 索引目標此前沒有 LetStatement 觸發推斷，舊 blob 會把 `temp == ok` 重建成
// 非 option match，故必 bump。
// 2026-11-28.2：resolveReceiverType 現在解析 identifier.field，讓結構欄位上的
// 容器方法取得回傳型別；舊 blob 可能缺少這批推斷事實，重用會讓 option 算術
// value match 失去合成主語與型別固定的 it，故必 bump。
// 2026-11-30.1：UseStatement / ExportStatement 新增 CurrentPackage 欄位，
// 用來區分 `# /mod`（當前包模組）與 `# mod`（包名路徑）；gob 配置
// 改變，舊 blob 解不出新欄位，故必 bump。
// 2026-12-02.1：FunctionDefinition 新增 SelfMutable 欄位（方法輸出位置顯式
// `self` 標記，解析期推斷值），gob 配置改變，舊 blob 解不出新欄位，故必 bump。
// 2026-12-04.1：export 別名與函數名相同（k0fwb241）由 error 降為 warning；
// Program.Warnings 會進 gob blob，舊 blob 的診斷分級不同，故必 bump。
// 2026-12-06.1：新增 `actor[T]` 句柄型別：AST 多了 ActorType 節點（型別位置、
// 欄位、參數、`?actor[T]` 都會產生它），gob 配置改變，舊 blob 解不出新節點，
// 故必 bump。
// 2026-12-06.2：`cond -> x ?= rhs` 的 inline body 現在是真正的
// UnwrapAssignStatement（此前被拆成 `x` / `nil` / `rhs` 三條陳述）。gob 配置沒變，
// 但快取鍵只看原始碼 + 版本 + salt；舊 blob 會繼續提供壞掉的 AST，故必 bump。
// 2026-12-07.1：`classifyBlock` 認得 `?actor[T]` / `&actor[T]` 欄位型別（此前
// 前綴鏈後跟 `[` 就判成 match 臂，整個結構體從未註冊）。gob 配置沒變，但舊 blob
// 會繼續提供「結構體被當成語句塊」的 AST，故必 bump。
// 2026-12-09.2：CoExpression 去掉 CancelOnLeave（cancel-on-leave 配置移除），
// coroutine 配置改成一个 struct 实参；gob 形状变了，旧快取必须失效。
// 2026-12-10.1：ProcessSpawnStatement 收窄成 `pr f(...)` / `pr { ... }` 两个形状，
// 旧的 Name/Template/Config 字段与 ActorConfigItem 节点删除 —— gob 形状变了，
// 旧 blob 解不出来，必 bump。
// 2026-12-10.2：`it.id()` 在 LowerSurface 里折叠成组内序号字面量，`pr { ... }`
// 的捕获检查（acsnap01 / acfrzn01 / acglb001）也挂在同一步。gob 形状没变，
// 但旧 blob 存的是**未折叠**的糖树，解出来之后 Rebuild 不会重跑 expandProcessSpawns
// ⇒ `it` 会留成未定义标识符。故必 bump。
// 2026-12-10.3：`actor[T]` 句柄型別隨 Actor 模型退場：ActorType 節點与
// `?actor[T]` / `&actor[T]` 的欄位判別一並刪除，gob 配置改變，舊 blob 解不出
// （且舊 blob 里的 ActorType 節點在新代碼里已無 visitor），故必 bump。
// 2026-12-10.4：ProcessSpawnStatement 新增 TimeoutMs（#{timeout} 落到 pr），
// gob 形狀改變，舊 blob 解出的 pr 語句會丟掉 deadline，故必 bump。
// 2026-12-10.5：`exprOptionInnerType` 不再把位元/比較/邏輯 Infix 當 `?i64`，
// 於是 `a[i] ?= (x >> 24) & 255` 這類寫入不再多繞一層 `__place_val_` 解包暫存
// （`it = __place_val` 會丟失位元運算形狀，byte 元素窄化被誤報 1mf3x79l）。
// 降糖形狀改變 ⇒ 舊 blob 解出的仍是帶暫存的糖樹，故必 bump。
// 2026-12-10.6：`ActorSpawnStatement` 改名 `ProcessSpawnStatement`（语言关键字
// 早已是 `pr`，内部命名跟上）。gob 用**型别名**注册，注册名随类型名变，
// 旧 blob 里的 `parser.ActorSpawnStatement` 解不回来，故必 bump。
// 2026-12-11.1：组尾从「一条丢弃返回值的 wait-all 调用」变成
// `__acworstG = task-group.wait-all(pids)` + `!= 0 -> { eprint(...) }`，
// 同时新增 `acnest01`（深层 `pr`）与 `acitid01`（孤儿 `it.id()`）两条降糖期
// 诊断。gob 形状没变，但旧 blob 存的是**旧组尾**，解出来不会重跑
// expandProcessSpawns ⇒ 子进程崩溃又变静默、新诊断也不报。故必 bump。
// 2026-12-11.2：`ProcessSpawnStatement` 新增 `Form`（"call" / "body"）。它是
// dump 的形态标签，取值恒等于 `Call != nil`，加字段的唯一理由是让
// `scripts/gen_ast_spec.py` 能从 `kv("form", n.Form)` 机械抽出那一条 SCALAR ——
// 局部变量形态会被抽取器记成 unclassified 丢掉，于是自举侧印不出 `{form: ...}`。
// 旧 blob 解出的 Form 是空串，`no ast` 会印成 `ProcessSpawnStatement{form: }`，故必 bump。
// 2026-12-23.1：`CoExpression` 新增 `IsThread`（`th` OS 线程 spawn）。旧 blob
// 解出的 IsThread 恒为 false，`th` 会被当成 `co` 协程，故必 bump。
// 2026-12-23.3：`awy { ... }: { ... }` 解析为带 Body.IsAwaitGroup 的
// `*BlockMatchStatement`（旧 blob 会解成 awy 块 + 独立 match 两条语句）；
// 同时避开 HIRVersion `2026-12-23.2`，保持 AST/HIR 两条版本轴独立。
// 2026-12-25.1：複合條件前置循環 `(a) && (b) { ... }` 由「表達式語句 + 裸區塊」
// 改為 `*ForStatement`（條件為整條二元鏈），且 Program.Warnings 新增 cmpndw01
// 歧義警告（W_COND_LOOP_PARENS）；舊 blob 會繼續提供一次迭代的壞 AST，故必 bump。
// 2026-12-25.2：`pr` 展開改形（實參父側預求值、keep/drop 分離 + last-handover、
// fork 失敗分支、子進程 __raw-exit、pr-step 哨兵），且 acmved01 判据改為裸重綁
// + 分支作用域、acfrzn01 補可變方法；舊 blob 會解出舊 fork 序列（仍用 libc exit、
// 無 last-handover）且不會重跑 expandProcessSpawns，故必 bump。
// 2026-12-25.3：未標註切片字面量的元素型別推斷（refineSliceLiteralElemType）
// 會把 `eps = [b1, b2]` 的 ls.Type 與 Sem 從默認 []i64 收窄成真實元素型別
// （如 []ipc.ep）；屬 parse-time 推斷形狀改變，舊 blob 仍帶 []i64 ⇒ 必 bump。
// 2026-12-26.1：新增 `?`（nil 兜底、err 保留）與 `??`（nil+err 兜底）的
// CoalesceExpression 糖節點及 QUESTION_QUESTION token；gob 節點集合與解析shape
// 改變，舊 blob 不解出新節點 ⇒ 必 bump。
// 2026-12-31.1：移除 `select` 关键字（改为普通标识符）；删除
// IterationExpr.SelectExplicit 字段，单通道 `i <- ch: { ch -> ... }` 按通道臂
// 推断 IsSelect。旧 blob 仍带旧字段/旧 IsSelect ⇒ 必 bump。
// 2026-12-31.3：单通道不再允许通道臂两层的写法（报 slctch01）；旧 blob 会把
// 单通道通道臂解析成 IsSelect=true 的 select 循环 ⇒ 必 bump 令其重新解析。
// 2026-12-31.5 — ASTVersion 常量退役：SrcSigKey（hash.noml 全源碼內容哈希，
// 構建期 -ldflags 注入）折入緩存鍵後，parse 輸出形狀 / gob 版面 / std 內容的
// 任何變更都自動失效，手寫版本號的 bump 紀律不再是正確性的依賴。本清單自
// 即日起僅為歷史記錄，不再有「必 bump」義務。

// SrcSigKey is the build-time-injected whole-source signature (same value and
// derivation as checker.StdSigKey: genstdsig hashes the src/hash.noml include
// set — std .no sources PLUS every participating Go source directory — and the
// Makefile injects it via -ldflags -X). It is folded into the Tier-1 disk
// cache key so that ANY participating-source change (parser lowering logic,
// AST node shapes, std content, …) invalidates on-disk entries AUTOMATICALLY.
// Before this axis, keying on the hand-written ASTVersion meant a forgotten
// bump after an AST/gob/lowering change silently decoded old cache files into
// the new struct — gob matches fields by name and fills missing ones with zero
// values. The hand-written ASTVersion knob was retired along with this axis
// (2026-12-31): no correctness property depends on remembering to bump a
// version string any more. Empty (non-`make` builds and `go test`
// binaries) keys those entries into a separate namespace, so test-written
// entries can never collide with make-built ones.
var SrcSigKey string

// UserASTCache is Tier 1 of the incremental-build AST cache: an on-disk,
// content-addressed store of parsed user-module Programs. It is independent
// of process and workspace, so a fresh `no build`/`no test` reuses the AST of
// every unchanged user file and only re-lexes+re-parses what actually changed.
//
// The cache key is (source content hash + an external-signature salt + the
// whole-source signature SrcSigKey). The salt covers exactly the
// inputs that ParseProgram consumes beyond
// the raw source text — injected cross-file function/struct signatures, the
// anonymous-fn-type flag, and the std signature key — so a restored Program is
// always identical to a fresh parse under the same inputs and is never used
// where it would be wrong. AST only: MIR/LLVM IR is never stored, so there is
// no target/opt-level/bounds-check dimension to the key.
type UserASTCache struct {
	dir    string
	max    int
	mu     sync.Mutex
	approx int  // in-process approximate on-disk entry count
	primed bool // approx has been synced with the real directory at least once
}

// NewUserASTCache creates a cache rooted at dir with the given max entry count.
// The directory is created if missing.
func NewUserASTCache(dir string, max int) (*UserASTCache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	if max <= 0 {
		max = 4096
	}
	return &UserASTCache{dir: dir, max: max}, nil
}

var (
	userASTCacheOnce sync.Once
	userASTCacheInst *UserASTCache
	userASTCacheErr  error
)

// DefaultUserASTCache returns the process-global on-disk user AST cache rooted
// at $NOLANG_AST_CACHE_DIR (default ~/.cache/nolang/ast). A nil, non-error
// result means caching is disabled (dir unwritable or NOLANG_AST_CACHE_OFF set);
// callers skip the cache silently. The instance is created at most once per
// process.
func DefaultUserASTCache() (*UserASTCache, error) {
	userASTCacheOnce.Do(func() {
		if os.Getenv("NOLANG_AST_CACHE_OFF") != "" {
			userASTCacheInst = nil
			return
		}
		dir := os.Getenv("NOLANG_AST_CACHE_DIR")
		if dir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				userASTCacheInst = nil
				return
			}
			dir = filepath.Join(home, ".cache", "nolang", "ast")
		}
		max := 4096
		if v := os.Getenv("NOLANG_AST_CACHE_MAX"); v != "" {
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				max = n
			}
		}
		c, err := NewUserASTCache(dir, max)
		if err != nil {
			userASTCacheInst = nil
			userASTCacheErr = err
			return
		}
		userASTCacheInst = c
	})
	return userASTCacheInst, userASTCacheErr
}

// KeyFor derives the content-addressed cache key for a source blob under a
// given external-signature salt. The salt must capture every ParseProgram
// input other than the source text itself (see the UserASTCache doc comment).
func (c *UserASTCache) KeyFor(content, sigSalt string) string {
	return cacheKey(content, sigSalt, SrcSigKey)
}

// cacheKey is KeyFor with the SrcSigKey axis exposed. It exists so the axes
// can be asserted rather than assumed: a test can show that the key moves when
// the whole-source signature moves, and that hir.HIRVersion is not an input at
// all (see TestASTCacheKeyCoversSrcSigKeyOnly).
func cacheKey(content, sigSalt, srcSigKey string) string {
	h := sha256.New()
	h.Write([]byte(sigSalt))
	h.Write([]byte{0})
	h.Write([]byte(srcSigKey))
	h.Write([]byte{0})
	h.Write([]byte(content))
	return hex.EncodeToString(h.Sum(nil))
}

func (c *UserASTCache) pathFor(key string) string {
	return filepath.Join(c.dir, key+".gob.gz")
}

func (c *UserASTCache) tmpPathFor(key string) string {
	return filepath.Join(c.dir, key+"."+strconv.Itoa(os.Getpid())+".tmp")
}

// UserASTCacheDir reports the directory the on-disk user AST cache lives in,
// applying the same env overrides as DefaultUserASTCache
// ($NOLANG_AST_CACHE_DIR, default ~/.cache/nolang/ast) without creating it.
// Used by the `no cache` management command.
func UserASTCacheDir() string {
	if dir := os.Getenv("NOLANG_AST_CACHE_DIR"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".cache", "nolang", "ast")
}

// CacheStats describes the on-disk state of the user AST cache. Collected by
// the `no cache stat` management command.
type CacheStats struct {
	Dir     string // cache directory ("" if caching is disabled)
	Entries int    // number of .gob.gz blobs
	Bytes   int64  // total size of the blobs
}

// Stats scans the cache directory. A nil receiver or missing directory yields
// a zero-valued Dir/Entries (caching disabled or never populated).
func (c *UserASTCache) Stats() CacheStats {
	if c == nil {
		return CacheStats{}
	}
	st := CacheStats{Dir: c.dir}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return st
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".gob.gz") {
			continue
		}
		st.Entries++
		if info, err := e.Info(); err == nil {
			st.Bytes += info.Size()
		}
	}
	return st
}

// Clear removes every .gob.gz blob from the cache directory (the directory
// itself and any non-blob files are left in place). Returns the number of
// entries removed. Used by `no cache clear` — the manual escape hatch when a
// stale cache is suspected (the normal invalidation is automatic via
// SrcSigKey in the cache key; see the KeyFor doc comment).
func (c *UserASTCache) Clear() (int, error) {
	if c == nil {
		return 0, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return 0, err
	}
	removed := 0
	var firstErr error
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".gob.gz") {
			continue
		}
		if err := os.Remove(filepath.Join(c.dir, e.Name())); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		removed++
	}
	return removed, firstErr
}

// Package-level helpers for the `no cache` management command. They operate
// directly on the resolved directory WITHOUT creating it or touching the
// sync.Once singleton (stat/clear must not have build-pipeline side effects).

// UserASTCacheOff reports whether caching is disabled via NOLANG_AST_CACHE_OFF.
func UserASTCacheOff() bool {
	return os.Getenv("NOLANG_AST_CACHE_OFF") != ""
}

// UserASTCacheStats scans the resolved cache directory without creating it.
func UserASTCacheStats() CacheStats {
	return (&UserASTCache{dir: UserASTCacheDir()}).Stats()
}

// UserASTCacheClear removes all cached blobs from the resolved directory.
func UserASTCacheClear() (int, error) {
	return (&UserASTCache{dir: UserASTCacheDir()}).Clear()
}

// VerifyASTCacheFreshness is the build-time stale-cache detector behind
// NOLANG_AST_CACHE_VERIFY=1. It re-parses source with the SAME config the
// cache entry was produced under and compares the inferred-type side table
// (sem.FuncVarTypes — every `x = <rhs>` inferred binding, including the
// ?T option-arith forms) between the fresh parse and the cache-served
// Program. A mismatch is direct evidence that the parse-time output shape
// changed while the cache key failed to move (entries written before SrcSigKey
// existed, or non-make builds in the empty-key namespace): old blobs keep
// hitting and serve pre-change inferred types ("old error still reported after
// the fix").
//
// Returns "" when the two agree, else a one-line human-readable summary of
// the first differing function. Deliberately expensive (a full second parse)
// and therefore env-gated, off by default; intended for development use right
// after touching parser inference code.
func VerifyASTCacheFreshness(source, sigSalt string, cfg SemRebuildConfig, cached *Program) string {
	if cached == nil || cached.Sem == nil {
		return ""
	}
	l := lexer.New(source)
	p := New(l)
	cfg.Apply(p)
	fresh := p.ParseProgram()
	if fresh == nil || fresh.Sem == nil {
		return ""
	}
	// Compare the per-function inferred-type tables function-by-function and
	// report the first divergence with a concrete variable, so the developer
	// sees WHICH inference moved, not just that something did.
	funcs := make([]string, 0, 2)
	seen := map[string]bool{}
	for fn := range fresh.Sem.FuncVarTypes {
		if !seen[fn] {
			seen[fn] = true
			funcs = append(funcs, fn)
		}
	}
	for fn := range cached.Sem.FuncVarTypes {
		if !seen[fn] {
			seen[fn] = true
			funcs = append(funcs, fn)
		}
	}
	sort.Strings(funcs)
	for _, fn := range funcs {
		fv := fresh.Sem.FuncVarTypes[fn]
		cv := cached.Sem.FuncVarTypes[fn]
		vars := make([]string, 0, len(fv)+len(cv))
		vseen := map[string]bool{}
		for v := range fv {
			vseen[v] = true
			vars = append(vars, v)
		}
		for v := range cv {
			if !vseen[v] {
				vars = append(vars, v)
			}
		}
		sort.Strings(vars)
		for _, v := range vars {
			fs := ""
			if t, ok := fv[v]; ok && t != nil {
				fs = t.Raw()
			}
			cs := ""
			if t, ok := cv[v]; ok && t != nil {
				cs = t.Raw()
			}
			if fs != cs {
				return fmt.Sprintf("function %q variable %q: fresh parse infers %q, cached blob has %q",
					fn, v, fs, cs)
			}
		}
	}
	return ""
}

// Get decodes and returns the cached Program for key, or (nil, false). The
// returned Program is freshly decoded (not shared across calls), preserving
// the "parse fresh per load" semantics the codegen pipeline relies on.
//
// cfg MUST describe the parse inputs the tree was produced under (see
// SemRebuildConfig). The blob carries the syntax tree only, so the derived
// semantic views are rebuilt here by BuildSemViews. Requiring cfg as a
// parameter is deliberate: a decode that skips the rebuild yields a Program
// whose fact tables are empty, which is silently wrong (missing `?T`, missing
// index proofs) rather than loudly broken.
func (c *UserASTCache) Get(key string, cfg SemRebuildConfig) (*Program, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	raw, err := os.ReadFile(c.pathFor(key))
	if err != nil {
		return nil, false
	}
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, false
	}
	defer zr.Close()
	var cp CachedProgram
	if err := gob.NewDecoder(zr).Decode(&cp); err != nil || cp.Prog == nil {
		return nil, false
	}
	BuildSemViews(cp.Prog, cfg)
	return cp.Prog, true
}

// Put serializes prog and writes it to the cache under key, evicting the
// oldest entries when over capacity. It never returns an error that should
// abort a build; failures are silent.
//
// Only the syntax tree is written: CachedProgram has a single Prog field, and
// everything the compiler derives from it (TypeFacts / NodeFacts / index
// proofs) is recomputed by Get. See the semviews.go header for why.
func (c *UserASTCache) Put(key string, prog *Program) {
	if c == nil || prog == nil {
		return
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	cp := &CachedProgram{Prog: prog}
	if err := gob.NewEncoder(zw).Encode(cp); err != nil {
		return
	}
	if err := zw.Close(); err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.primed {
		if es, err := os.ReadDir(c.dir); err == nil {
			c.approx = len(es)
		}
		c.primed = true
	}
	final := c.pathFor(key)
	tmp := c.tmpPathFor(key)
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return
	}
	if err := os.Rename(tmp, final); err != nil {
		os.Remove(tmp)
		return
	}
	c.approx++
	if c.approx > c.max {
		c.evict()
	}
}

// evict trims the oldest entries (by mtime) until the on-disk count is back at
// or below c.max. It recomputes the real count first so cross-process growth
// is also bounded.
func (c *UserASTCache) evict() {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	type fe struct {
		name string
		mt   time.Time
	}
	files := make([]fe, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		files = append(files, fe{e.Name(), info.ModTime()})
	}
	c.approx = len(files)
	over := c.approx - c.max
	if over <= 0 {
		return
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mt.Before(files[j].mt) })
	for i := 0; i < len(files) && over > 0; i++ {
		if strings.HasSuffix(files[i].name, ".tmp") {
			continue
		}
		if os.Remove(filepath.Join(c.dir, files[i].name)) == nil {
			over--
		}
	}
	c.approx = c.max
}
