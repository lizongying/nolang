# Nolang 自舉（Self-Hosting）技術方案：`compiler` 子項目

> **文檔定位**：前向設計（§0–§4／§7–§11）＋ as-built 實施日誌的活文檔。**最新一輪為 §184（续）**：`xmicjezl`（整數溢出標注提示）首輪實作——`ps-ovf-*` 走查＋首次綁定抑制狀態表＋內建回傳型別補斷＋點呼叫來源表；L3 FIXED 13／REGRESSED **0**、DIFF-vs-ctl 89→**76**（xmicjezl 站點 ctl=151／SUT=105、交集 90）、self-parse 16 模組逐位元相同、180 矩陣 SAME、L1／L2 PASS、smoke SAME。**§175**：6kryrbsq 收官——格式串 spec 尾綴型別字元、expr 點號分隔、merged 閉包抑制表（base+fs 548 名）、泛型模板體略過；L3 FIXED 25／REGRESSED 0（326/364 逐字相同，非環境性多報清零）、self-parse 16 模組逐位元相同、180 矩陣 SAME、L1／L2 PASS、smoke SAME。**§174**：`pvma2wsn`（map 基底 `?=` 不支援）收官＋6kryrbsq 兩大機械修正（格式串引用、同名 let 末者去重）——L3 FIXED 22／REGRESSED 0（250/364）。**§173**：`5l952ztl`（`?=` RHS 非 option，含 `exprToString`／常數摺疊呈現）與 g3 語句位裸 `{}`（應為 `ExpressionStatement{StructLiteral}`）收官——定向探針 SAME 13/13、180 矩陣全綠、L2／L1 PASS、self-parse 52,984 行逐位元相同、smoke 逐字相同；L3 MASS-NOOP、L4 UNAVAILABLE（golden 漂移）。**§172**：泛用 `?=` 降糖收官——D9 失敗後走 Go `__unwrap_<line>` 泛用路徑（含型別推斷），標準 180 支矩陣首次全綠，L3／L4 首測記錄 MASS-NOOP／FAIL。**§171**：`return <value>` 禁止語意——RETURN 臂補 Go `isReturnTerminator` 檢查（跳 COMMENT 後非 {NEWLINE, EOF, RBRACE, SEMICOLON} 即報 `tfwxqucs`）；FIXED 11／REGRESSED 0，self-parse 50,742 行逐位元相同、L2／L1 PASS、smoke 逐字相同。**§170**：前綴運算元起首陳述家族收官（`?`＝NilLiteral／`!` standalone／`!!`＝true，前綴 Right 缺席改 0 佔位，消除裸 `-`／`~`／`!` 的 SIGSEGV）。§157 以前的逐輪追記（⑰–㊻ 與 §①–§156）已歸檔至 [`nolang-selfhost-history.md`](nolang-selfhost-history.md)。
>
> **一句話目標**：在 `compiler/` 子項目中用 **Nolang 自身**實現一個完整編譯器 `noc`，使它能夠**編譯自己**，並以S0 → S1 → S2 → S3 定點的方式證明自舉成立；同時用**五級差分門禁**保證它與現有 Go 實作 `no` 的行為一致
>
> ⚠️ **語法現行（2026-11-17）**：歸檔文檔 §5.3.4 等歷史增量記錄中出現的 `run` / `awy <expr>` /
> `RunExpression` / `AwaitExpression` 都是**已移除語法的歷史證據**，不是現行寫法。
> 🔴 現行協程語法只有 `awy { co f(ch) }` / `co { ... }`（匿名、無結果位；結果走通道）；
> `co` 組外非法，具名 `co <name>` 報 `c0nm1a1a`，`run` 已是普通識別符。
>
> **命名**：`noc` = **No**lang **C**ompiler它是 `compiler/` 包構建出的可執行檔，與 Go 實作的 `no` **並存**互不干擾`no` 在本文中一律指 **S0（當前 Go 實作）**，`noc-s1/s2/s3` 指自舉的三個階段產物

> ⛔ **2026-11-12 後端佈局變更（Go 側已落地，`compiler/src` 尚未鏡像）**：Go `no` 的 `?T` 不再是單一
> `%option = { i64 tag, [3 x i64] }`，改為**按載荷定型**的 `%option_<key> = { i8 tag, [K x i64] }`
> ——標籤 1 位元組、載荷固定從**位元組偏移 8** 開始、`K = roundUp8(sizeof(T))/8`，超過
> `option-payload-inline-threshold`（預設 **256** 位元組載荷、不含標籤區，最小 8）的載荷改存堆指標；`err` 的載荷
> **恆裝箱**。標籤列舉同時改為 `%tenum_X = { iN tag, [K x i64] }`：`iN` 隨變體個數（`<=256` → `i8`）、
> `K` 取**最寬變體**（不再按整槽累加）、欄位按自然對齊以**位元組偏移**尋址。權威實作見
> `src/mir/layout.go`；語言文檔見 `docs/docs/lang/syntax.md`〈可空類型(option)・內存佈局〉與
> 〈內存佈局（棧式）〉。
>
> **歸檔文檔 §5.3.4 s25–s27、§5.3.4.be、§5.3.4.bv、§5.3.4.cx 等節記述的 `%option = { i64, [3 x i64] }`
> 全部視為歷史紀錄。** `compiler/src/cg-runtime.no` 的 `cg-runtime-option-type()` 仍是舊形，
> **把新佈局鏡像進 `noc` 是待辦（P4）**；在完成前 `noc` 與 `no` 的 option 佈局不同，跨 option
> 的 `L4` 差分以 `no` 的輸出為準。

> 📚 **文檔導航**：本文是**現行正典**（目標／架構／現況／缺口／最新追記）；126 節 §5.3.4 歷史增量、⑥–⑯ 追記與舊附錄 B 留在 [`nolang-selfhost-history.md`](nolang-selfhost-history.md)，所有實測證據可逐節回溯。
>
---



## 0. 決策快照（Executive Summary）

| #        | 決策        | 結論                                                                                                                                                           | 主要論據                                                                                                                          |
| -------- | --------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ | ----------------------------------------------------------------------------------------------------------------------------- |
| **DR-1** | 自舉的定義   | **三階段 + 定點**：S0（Go）編譯 `compiler/` → `noc-s1`；`noc-s1` 編譯同一份源碼 → `noc-s2`；`noc-s2` → `noc-s3`要求 **s2 與 s3 在全語料上 `(rc, sha256(stdout))` 完全一致**，並盡量要求二進制逐位元組一致 | 這是唯一能排除編譯器靠 S0 的某個隱含假設才跑得起來的判據；單純能用 nolang 寫個編譯器不叫自舉                                                                      |
| **DR-2** | 後端吃什麼吐什麼 | **吃自己的 MIR，吐 LLVM IR 文本**，再調用 `clang` 完成匯編 + 鏈接**不依賴 `opt` / `llc`**（`clang` 可直接吃 `.ll`），**不實現機器碼生成器不實現鏈接器**                                               | 沿用 `no` 今日已驗證的 MIR→IR 架構；跨平台（macOS arm64 / Linux x64 / Windows x64）由 `clang` 保證；把最大的不確定性（ISel/RA/obj writer/linker）整體排除在自舉範圍外 |
| **DR-3** | 堆記憶體策略    | **M4 階段一律用引用計數（RC）**：沿用 `no` 已有的 16 字節頭 ABI（`@nolang_rc_alloc` / `@nolang_rc_release`，`data = base + 16`）語義**精確的所有權分析（`insertDrops` 那一整套）延後到 M7**           | 見 §5.6：這一步把 `src/mir` 43k LOC 中**最難最容易出 UAF/double-free 的那一半**從自舉必需降級為生產化優化RC 的缺陷（循環洩漏）對一個**短命編譯器進程**是可接受的              |
| **DR-4** | 自舉子集（SHS） | 明確**禁止**：一等函式值`*` 指針動態介面分派匿名函式型別`any`/`obj``#{c}` FFI**強制使用**：標籤枚舉 + `match` 分派arena（`[]T` + `i64` 索引）`?T` + `?=`                                    | §2.2 有實測：fn 值在**除最平凡形狀外全部崩潰或 IR 驗證失敗**；arena+索引同時解決循環引用無法用所有權表達與`[]T` 擴容使元素位址失效兩個問題                                       |
| **DR-5** | 產物隔離      | `compiler/` 是獨立包，構建出 `noc`；**不改動** `no` 的任何行為；`-native`（nocg/nold，另一份設計文檔）不在本方案範圍                                                                            | 自舉期間 `no` 必須始終是一把**可信可回歸的尺子**；讓 S0 同時當被測物會毀掉差分門禁                                                                           |
| **DR-6** | 驗證門禁      | **五級差分** L0 單元 / L1 詞法 / L2 AST / L3 診斷 / L4 行為 / L5 定點，全部**複用既有基建**（`no ast``no vet``scripts/mir_golden.sh``tests/golden/mir-baseline.tsv`）              | §7：這套基建已在 repo 中被反覆驗證過（AST 全語料 593/594 一致；golden 488 條指紋）                                                                     |
| **DR-7** | 前置改動      | 4 項 P0 **原訂**先於 M1 落地：① `package.jsonc` 包級 `overflow` 默認；② `no tokens` 子命令；③ `no ast --annotations`；④ 一等函式值修復**M1 實測：② 已被繞過**——L1 的 oracle 改由 **repo 外**的只讀 dumper 提供（§7.1.1），**不動 `src/`**；② 仍對`noc` 自己當 oracle有價值                                                | §8：① 不做的話編譯器源碼每一行算術都要寫 `#{overflow=wrap}`；②③ 不做就沒有**內建**的詞法／註解差分 oracle（② 已由 §7.1.1 的外部 oracle 繞過）；④ 見 §2.2.1                                                           |
| **DR-8** | 信任鏈       | 反 Thompson 攻擊：**雙路交叉編譯**——除 `noc` 自身外，另用 JS 後端（`emit: "js"`）與 `no` 的 MIR 路徑各產一份，三方對拍                                                                         | §3.2：S0 是 TCB（trusted computing base），若不交叉驗證，一個被植入 S0 的後門可以自我複製進 S2/S3 且**永遠不會被差分測試發現**                                       |

---

## 1. 現狀盤點


### 1.1 規模（2026-10-09 實測）

| 組件                        | 檔案數 | 非測試 LOC      | 測試 LOC  | 自舉是否必需         |
| ------------------------- | --- | ------------ | ------- | -------------- |
| `src/lexer`               | 3   | 1,350        | 502     | ✅ M1           |
| `src/parser`（含 `dump.go`） | 21  | 22,313       | 7,584   | ✅ M2           |
| `src/checker`             | 14  | 22,739       | 7,942   | ✅ M3           |
| `src/hir`                 | 3   | 1,950        | 1,373   | ✅ M4           |
| `src/mir`                 | 20  | **43,177**   | 11,913  | ✅ M4（**最大單體**） |
| `src/build`               | 26  | 17,964       | 4,378   | ✅ M5           |
| `src/builtin`             | 17  | 2,423        | 203     | ✅ M4           |
| `src/package`             | 8   | 2,223        | 1,103   | ✅ M5           |
| `src/cmd/no`              | 5   | 4,607        | 641     | ✅ M5           |
| `src/cache`               | 1   | 106          | 82      | ✅ M5           |
| **核心流水線小計**               | —   | **≈118,850** | ≈39,700 | —              |
| `src/fmt`                 | 6   | 3,109        | 5,449   | ❌ 非必需（可後置）     |
| `src/lsp`                 | 18  | 6,424        | 5,531   | ❌ 非必需（可後置）     |
| `src/tools`               | 13  | 2,690        | 0       | ❌ 非必需          |
| **`src/` 合計**             | —   | **131,218**  | 46,701  | —              |

| 語言側資產                           | 數量                                    | 說明                                        |
| ------------------------------- | ------------------------------------- | ----------------------------------------- |
| `src/std/**/*.no`               | **118 個模組 / 75,154 LOC**              | 自舉編譯器**必須能編譯整個 std**（因為它要編譯自己，而自己會用到 std） |
| `tests/**/*.no`                 | **527 個檔案**                           | 行為差分語料                                    |
| `tests/golden/mir-baseline.tsv` | **488 條指紋**（`rc sha256(stdout) path`） | L4 門禁的基準                                  |
| `src/lexer/token.go`            | **92 個 TokenType**                    | M1 的完整目標                                  |
| `src/parser/*.go`               | **78 個 AST struct**（其中 **71** 個實作 `Node`；節點定義**全部**在 `ast.go`） | M2 的完整目標                                  |
| `src/mir/mir.go`                | **67 個 MIR op**                       | M4 的完整目標                                  |
| `src/checker`                   | **37 個 `Validate*` 函式**               | M3 的完整目標                                  |
| `src/std`                       | **158 處 `#{buildin}` 樁**              | 見 §5.4 的三條載入路徑陷阱                          |
| `src/checker/stdsig_gen.go`     | 7,179 行（`embeddedStdSigVersion = 2`）  | std 簽名表，**必須搬進 `compiler/`**              |

> **結論**：這是一個 **12 萬行級** 的移植工程，不是寫個玩具編譯器方案的全部設計目標就是**把 12 萬行拆成 8 個各自可獨立驗收的里程碑**，並讓每一步都有可執行的差分門禁


### 1.2 可直接複用的既有資產

| 資產                  | 位置                                                                           | 對自舉的用途                                                                                                                  |
| ------------------- | ---------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------- |
| **行為基準指紋**          | `tests/golden/mir-baseline.tsv` + `scripts/mir_golden.sh`                    | L4 門禁：全語料 `(rc, sha256(stdout))` 對比，已內建 517+ 檔案的並行 harness逾時歸一化bucket 分類（SAME/DIVERGE/REGRESS/IMPROVED/BOTH_FAIL/NEW） |
| **AST oracle**      | `no ast <file>` → `parser/dump.go`                                           | L2 門禁：repo 已用此法證明過全語料 593/594 AST 逐位元組一致                                                                              |
| **診斷 oracle**       | `no vet <file>`                                                              | L3 門禁：`<file>:<line>:<col>: [LEVEL] <source>: <msg> [<code>]`；⚠️ 歸一化後才可比（§7.3）                                          |
| **IR 檢視**           | `no build -v -o OUT F.no`（保留 `.ll`）；`NOLANG_MIR_DUMP_LL=1`（**驗證失敗時唯一窗口**）    | M4 調試                                                                                                                   |
| **runtime prelude** | `src/mir/codegen.go` 的 `windowsShimsIR()` / `%task` prelude / `@nolang_rc_*` | M4：**IR 文本可以直接照抄**，不需要重新設計 runtime                                                                                      |
| **標準庫**             | `src/std`（118 模組）                                                            | `noc` 自身的工具層（`fs` / `os` / `process` / `path` / `json` / `sort` / `str`）                                                |
| **測試框架**            | `test/src/runner.no`（2026-11-26 起由 `test/lib.no` 的 `@ test/src/runner` 轉出，測試檔寫 `# test/runner.*`；`runner.eq` / `runner.test` / `runner.summary`）             | L0 門禁；⚠️ **斷言失敗不會自動改變 rc**，測試檔必須自己 `f-count > 0 -> exit(1)`                                                          |
| **平台常量表**           | `src/mir/platform.go``src/package/platform.go`                              | M5：`targetGOOS()/targetGOARCH()` 是唯一真值來源；**絕不可用 `runtime.GOOS`，也絕不可寫在 package 級 `var`**                                 |


### 1.3 外部工具鏈接口（M5 的目標）

`no build` 今日的完整路徑（`src/build/builder.go`）：

```
main.no
  ↓ lexer → parser → checker              （M1–M3）
  ↓ hir.LowerHIR() / ASTToHIR             （M4）
  ↓ mir.LowerHIR()                        （M4）
  ↓ mir.OptimizeMIR()                     （預設 OFF）
  ↓ transpiler.emitMIR() → mod.EmitLLVM() （M4：MIR → LLVM IR 文本）
  ↓ verifyMIRIRViaOpt()                   （M4：可選，用 opt -passes=verify）
  ↓ WriteFile(<tmp>/<name>.ll)
  ↓ exec "opt"  -O2 -S                    （M4：可選）
  ↓ exec "llc"  -mtriple=…                （★ 自舉方案：跳過，交給 clang）
  ↓ exec clang/zig cc <out>               （★ 自舉方案：`clang -x ir` 一步到位）
  ↓ os.Chmod(out, 0755)
```

`noc` 的目標路徑（**只有兩處外部調用**）：

```
compiler/main.no
  ↓ noc 前端 + MIR + IR 文本（全部在 nolang 內）
  ↓ WriteFile(<tmp>/<name>.ll)
  ↓ process.start-with-opts("clang", ["-x","ir","-O2","-o",out,ll,"-lm"], "", "", true)
  ↓ chmod
```

`std/process.no` 已有 `process.start-with-opts(program str, args []str, dir str, input str, merge-err bool) (ok bool)`，`std/fs.no` 已有 `read-bytes` / `write-bytes` / `list-dir` / `exists`——**驅動層所需的系統調用全部已具備**，無需新增 FFI

---

## 2. 語言能力評估（全部為實測，非推論）


### 2.1 已驗證**可用**的慣用法

全部以 `./bin/no run <probe>` 實測通過（探針原文見附錄 B）：

| 慣用法                                                            | 結論                          | 實測輸出                                                             |
| -------------------------------------------------------------- | --------------------------- | ---------------------------------------------------------------- |
| **遞迴型別**（`next node #{inline=false}`）                          | ✅ 可用                        | 鏈式建構 + 讀取正確                                                      |
| **自引用切片欄位**（`kids []node`）                                     | ✅ 可用                        | `a.kids.push(c)` 後 `a.kids[0].kind == 2`                         |
| **arena 模式**（`[]node` + `i64` 索引）                              | ✅ 可用                        | 索引／欄位讀取正確                                                        |
| **方法 + out-param**（`arena.add = (k i64, v i64) (idx i64) {…}`） | ✅ 可用                        | 返回值正確                                                            |
| **map 作為符號表**（`m [str]i64`）                                    | ✅ 可用（`get` 回 `?V`，見 §2.2.6） | `put` / `get` / `len` 正確                                         |
| **`[]byte` 緩衝 + 手工字串構建**                                       | ✅ 可用                        | `b.push('hello ')` + `to-bytes-str()` 正確（完整 `sb` 樣板見 §5.1.2，已驗證） |
| **標籤枚舉 + `match`**                                             | ✅ 可用                        | 全語料大量使用                                                          |
| **`?T` + `?=` 錯誤上拋**                                           | ✅ 可用                        | std 全庫依賴                                                         |
| **具名函式型別 + 頂層函式作為參數**                                          | ⚠️ **僅最平凡形狀**               | `apply(inc, 41)` → `42`                                          |
| **結構體字面量作為呼叫引數**                                               | ✅ **必須多行**                  | 單行會 parse error（語言規則，非 bug）                                      |
| **結構體名 ≥ 2 字元**                                                | ⚠️ **硬約束**                  | 單字元結構體名 ⇒ `EmitLLVM: unsupported value type %x`                  |
| **`map.get` 回 `?V` + 三臂窮盡 match**                              | ⚠️ **必須處理 `err`**           | 少一臂 ⇒ `option match must handle all branches`                    |
| **`# /path/module.symbol [alias]` 導入**                         | ✅ 可用                        | 路徑**相對於 workspace 根**，不是檔案系統根                                    |
| **`exit` / `process.start-with-opts` / `fs.read-bytes`**    | ✅ 可用                        | 驅動層完備                                                            |

#### 2.1.1 語法陷阱（M1 實作時全部踩過；每一條都產生**誤導性**的錯誤訊息）

| 陷阱                                                                                             | 症狀（實際觀測）                                                                                                                                        | 正確寫法                                                                                |
| ---------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------------------------------------------------------- |
| 🔴 **`;` 是行註解，不是敘述分隔符**                                                                         | `c == X -> { typ = A; return }` 寫成**一行** ⇒ `; return }` 整段被註解掉 ⇒ 該區塊**永遠不閉合**33 個未閉合區塊會吞掉其後所有定義，而錯誤報在**很後面**的呼叫端：`'lx-emit' is not defined`（指向 200 行外的呼叫點） | 每個 `-> { … }` 臂**多行展開**；`;` 只允許出現在字串字面量裡                                                  |
| 🔴 **`x -> { … }` 不是迴圈**                                                                        | 以為 `go -> { … }` 是 while ⇒ 迴圈體**只執行一次**（它是 match 臂）症狀：只吐出第一個 token 就停                                                                            | `(cond) { … }`（前置式）或 `{ … } (cond)`（後綴式）；計數用 `n * { }`；範圍用 `i <- [a..b): { }`               |
| 🔴 **`err` 是保留標識符**                                                                            | 用它當參數名或局部變數名 ⇒ **整個函式不被註冊**，錯誤卻指向**呼叫端**（`'lx-emit' is not defined`）                                                                              | 改名（`lx.no` 用 `emsg`）                                                                 |
| 🔴 **導入形式有兩種，用錯的訊息不指向根因**                                                                       | `# /path/mod.Type` = **型別**導入（配 `<Type>.<method>`）；`# /path/mod` = **模組**導入（配 `<mod>.<定義名>`）用錯 ⇒ `unknown callee lx.dump` 或 `unknown function 'lx.dump': module 'lx' has no top-level function 'dump'` | `lx` 無結構體 ⇒ 模組形式；`sb` 是結構體 ⇒ 型別形式                                                     |
| ⚠️ **跨模組呼叫用的是定義名而非前綴名**                                                                     | 函式定義名 `lx-dump` ⇒ 呼叫端只能寫 `lx.lx-dump(...)`                                                                                                      | 對外進入點命名為 `dump` ⇒ `lx.dump(src)`                                                      |
| ⚠️ **`#{overflow=wrap}` 只作用於緊跟的那一條敘述**                                                       | `cond -> v = a + b` 寫成一行 ⇒ 標註無效 ⇒ `[ovfhndld]`                                                                                                    | 展開成多行區塊，把標註放在**真正含算術**的那一行之前                                                          |
| ⚠️ **`fs.read-str` 非逐位元組無損**                                                                   | 非 ASCII 位元組被二次編碼（5 → 15 位元組），**`rc` 測不出來**                                                                                                        | `fs.read-bytes` + `to-bytes-str()`；見 §2.2.9                                            |
| ⚠️ **跨模組常量只有入口檔直接 import時才正確**                                                                | 只被間接依賴時**靜默變成 0**，作為運算式運算元時**硬編譯失敗**                                                                                                            | 入口檔直接列出該模組（**未使用也要列**）；見 §2.2.8                                                        |
| 🔴 **(M2) arena kid 槽位必須對齊 spec 的 CHILD 計數**                                                       | LetStatement 缺 Type 時只 push 1 個 kid ⇒ dumper 會讀到**後續節點的 kid** ⇒ 樹錯位／成環 ⇒ `noc ast` **掛死**（rc 測不出，需超時包裝）            | 無推斷型別時也要 `kid-add(t, idx, 0)` 佔位，再無條件 push Value 槽；見 §6.3                                       |
| 🔴 **(M2) `name = (` 有兩種句法**                                                                       | 只看首個 `LPAREN` 就判函式定義 ⇒ `a = (x)` 被誤判為 FunctionLiteral，`ps-parse-block` 苦等 `RBRACE` 到 EOF ⇒ **掛死**              |  lookahead 到配平的 `)` 後第一個非 trivia token 是 `{` 才算函式（`ps-is-func`）；否則走 GroupedExpression；見 §6.3                    |
| ⚠️ **(M2) 複合標註是合法的**                                                                                | 逐條堆疊 `#{index-out=zero}` `#{overflow=wrap}` 很囉嗦                                                                                          | 同一行用逗號合併：`#{index-out=zero, overflow=wrap}`（先例：`src/std/crypto/x509.no`）                                       |
| 🔴 **(M2) `{ … cond -> { 大區塊 } … -> 運算式 }` 的尾臂不互斥**                                                    | 區塊內前面 `cond -> { idx = A }` 已把 `idx` 設好，但尾部 `-> idx = B` **會作為無條件尾隨陳述再執行一次** ⇒ 覆寫前面結果（實際症狀：`x = 1` dump 出 `Program{}`，`idx` 由 ASSIGN 臂設的 3 被覆寫為 ps-parse-expr-stmt 的 0）         | 用 `handled` 旗標：前面每個臂末尾寫 `handled = 1`，尾臂改寫為 `handled == 0 -> idx = …`；**原 `-> {}`**（空區塊）恰好因為 no-op 才讓舊版僥倖正確（`ps.no::ps-parse-stmt` 的 IDENT 分支）                                       |
| 🔴 **(M2) 迴圈內 ≥3 個區塊臂的 match 跳臂迭代誤編**                                                                       | `(pgo) { A -> {blk} B -> {blk} C -> {blk} -> {pgo=false} }`：兩臂時正常，加到第三個區塊臂後，某個**跨臂接連迭代**會提前退出迴圈（實測 `f(x)[2]`／`m[0][1]`／`a.b(1)` 三探針必其一在首臂後就 `pgo=false`，後續 `[]`/`()` 被當成独立陳述）；調整臂序只是把壞的轉移換一個，換預設臂為區塊形也無效 | 同上——用 `handled` 旗標把終止條件剝離 match：每臂尾 `handled = 1`，迴圈末尾 `handled == 0 -> pgo = false`（`ps.no` 後綴迴圈）                                       |
| 🔴 **(M2) match 各臂區塊的區域變數提升到同一函式作用域**                                                                     | 同一 `cond -> {…}` 多臂去糖成的 if/else 鏈，各臂區塊內宣告的變數**並非區塊作用域**而是共用外層函式作用域；若新臂沿用兄弟臂已佔用的名字但**型別不同**（如 `ps-parse-stmt` 內 `tn` 在明示型別標註臂是 `tt.lit`=str在多重指派臂卻當 i64），型別 checker/codegen 合併成 str ⇒ `tn > 0` 觸發 MIRordering comparison gt with a string operand`targets.push(tn)` 觸發cannot push 'str' into '[]i64'⇒ **build 直接失敗**（非 L2 dump 錯，故 fixture diff 看不到，只有 `no build` 會爆） | 同一個 match 的各臂，**區域變數名要全域唯一**：新臂所有地變數加語義前綴（`maTargets/maT0/maTn/maVal/maK`）；`idx`/`handled` 等跨臂同型別者可共用                                                          |

#### 2.1.2 位元組遍歷約定：**先 `str.to-bytes()`，再走 `[]byte`**

> 實測結論（2026-10-21）：`str.byte(i)` **本身**是 O(1)；壞掉的是**用結構體字段當接收者**

`emitBuiltinRawByteAt`（`src/mir/codegen.go:15115`）把 `s.byte(i)` 展開為
`GEP + load + zext`，純 O(1)——對**區域變數／參數**接收者完全沒有問題
真正的陷阱是另一件事：

> 🔴 **讀取 `str` 結構體字段是一次借用⇒ 整塊深拷貝 ⇒ O(N)**
> 一旦這種求值被放進逐位元組的掃描迴圈，每次迭代都拷一份，總量退化成 **O(N²)**

分離實驗（探針 `/tmp/fieldprobe3.no`；同一工具鏈同一迴圈形狀，**只差字段的型別**）：

| 接收者 | N=40K | N=80K | N=200K | 性質 |
|--------|-------|-------|--------|------|
| A：`bx.s` 為 `str` + `.byte(i)` | 0.040s | 0.158s | **0.852s** | **O(N²)** |
| B：同上但長度**先快取**到局部 | 0.043s | 0.138s | **0.836s** | **仍 O(N²)** |
| C：`bx.b` 為 `[]byte` + `[i]` | 0.009s | 0.010s | **0.010s** | **O(N)** |

B 仍二次 ⇒ 二次項**不在** `len-bytes()`，而在**字段借用本身**；
而 `[]byte` 的字段借用只拷描述符（3×i64，O(1)）並共享緩衝，故平坦

**約定**：需要在位元組層面遍歷字串時，**在入口處 `str.to-bytes()` 轉一次**，
此後一律用 `b[i]` 索引`b.len()` 取長度：

- 省去單獨快取長度的欄位（如 `lxst.n`），消除長度與實際緩衝漂移的風險；
- 不用 `len-bytes()`；
- 轉出來的 `[]byte` 可直接用於後續遍歷

🔴 **硬約束：`str.to-bytes()` 本身是一次 O(N) 拷貝**，不是零成本視圖
看實作就明白（`src/std/str.no:464`）：

```nolang
str.to-bytes = () (val []byte) {
    val = with-len(.len-bytes()); 新配置一塊緩衝
    i <- [0..self.len-bytes()): {
        val[i] = .byte(i); 逐位元組複製
    }
}
```

所以它**只能在入口／邊界呼叫一次**若放進逐位元組迴圈或每次
`push` 都轉一次，就會把 §2.1.2 另一條不變量（`vec.push` 攤還 O(1)）
重新打回 **O(N²)**

> 由此也得到一條**看似反直覺其實正確**的結論：
> `sb.push(s str)` 內部用 `s.byte(i)` 逐位元組追加是**對的**——
> 因為 `s` 是**參數（區域變數）**，`.byte(i)` 是 O(1)，且位元組終究要
> 拷進 `.buf`若改成 `sb.push(s []byte)` 並要求呼叫端先 `to-bytes()`，
> 只是多加一次 O(N) 拷貝與一次配置，沒有任何好處

**取捨通則**（決定要不要先轉 `[]byte`）：

| 情境 | 怎麼寫 | 理由 |
|------|--------|------|
| 接收者是**結構體字段**，且放在逐位元組迴圈裡 | ✅ **務必**在入口轉一次 `[]byte` | 否則每次迭代整塊拷貝 ⇒ O(N²) |
| 接收者是**參數／區域變數**，只做 O(1) 索引 | 直接用 `.byte(i)` 即可 | 轉 `[]byte` 反而**多一次 O(N) 拷貝** |
| 需要**反覆遍歷**同一份資料多次 | 轉一次 `[]byte` 留存 | 一趟拷貝換後續每趟省一次拷貝 |

> ⚠️ 已知代價：`lx-esc`／`lx-contains-dot` 改簽名為 `[]byte` 後，呼叫端
> `t.lit.to-bytes()` 會比原本 `lz-esc(t.lit)` **多一次拷貝**（字段借用 1 次
> ＋ `to-bytes()` 1 次）因為是**逐 token** 而非逐位元組且字面量短，
> 實測仍在噪聲內（236K：0.054s vs 0.049s）這是為了寫法統一
> 去掉長度快取付的常數代價，屬於**可接受**；但不要據此把 `to-bytes()`
> 套進熱迴圈

⚠️ 配套事實：`str.len()` 回的是**碼點數**，不是位元組數（`src/std/str.no:41-44`，
實作為 `n = .cp-index(.len-bytes())`）；`[]byte.len()` 才是位元組數——
這也是 `[]byte` 更適合當位元組遍歷載體的原因之一

⚠️ 方法真名是 **`str.to-bytes()`**（`src/std/str.no:464`），**沒有** `str.bytes()` 這個名字

---


### 2.2 實測**不可用 / 受限**——本方案的關鍵約束

> 這一節是本方案最重要的部分**每一條都改寫了架構決策**，全部有可重跑探針

#### 🔴 2.2.1 一等函式值：除最平凡形狀外**全部失敗**

| 形狀                                                 | 結果                                           |
| -------------------------------------------------- | -------------------------------------------- |
| 頂層函式作為引數傳入，在**被調用方直接調用**                           | ✅ `42`                                       |
| 存入區域變數後調用（`f cb = inc` + `f(41)`）                  | ❌ `signal: trace/BPT trap`                   |
| 從函式**返回**（`pick() (r cb) { r = inc }`）             | ❌ `opt-verify: use of undefined value '@r'`  |
| **再轉傳**一層（`twice(f, v) { apply(f, apply(f, v)) }`） | ❌ `opt-verify: use of undefined value '@f'`  |
| 存入**結構體欄位**後調用                                     | ❌ `EmitLLVM: unknown callee node.fn`         |
| 存入 **map** 後調用                                     | ❌ MIR 降級失敗（`consumer reads value 0 (NoVal)`） |
| **匿名**函式字面量作為引數                                    | ❌ parse error                                |
| 區域函式定義 / 閉包捕獲                                      | ❌ `'f' is not defined; call it as 'des.f'`   |

**語料事實**：`src/std` **0 處**使用具名函式型別；`tests/` 僅 **5 個檔案**（`named-fn-type.no``fn-type-params.no``fn-type-return.no``fn-type-result.no``mem-safety/ffi-str-return.no`）使用，且全部只用最平凡形狀

**架構後果（強制）**：

1. **SHS 禁止 fn 值**編譯器的分派一律用 **`kind i64` + `match`**，或 arena 索引 + `match`
2. 這一條**不阻塞自舉**——因為 std 不用它，編譯器自己也不用它
3. 但 **§8 P0-④ 必須修**：`noc` 作為一個完整編譯器，遲早要編譯使用 fn 值的**使用者程式**（語料裡就有 5 個）修復前的替代方案是SHS 檢查器 + 明確診斷

#### 🔴 2.2.2 整數運算默認返回 `option<int>`，且**只能逐敘述標註**

```no
f = () (r i64) {

    #{overflow=wrap}
    a = 1

    ; ← 只作用於緊跟其後的那一條敘述
    b = a + 2; ← 這裡仍然報錯 [ovfhndld]
    c = b * 3; ← 這裡也報錯
    r = c - 1
}
```

實測：區塊級標註**無效**；每一條含算術的敘述都要單獨寫 `#{overflow=wrap}``package.jsonc` 的 `compiler` 區塊**目前沒有** `overflow` 默認鍵

**後果**：一個 12 萬行以整數/索引運算為主的編譯器，會需要**數萬條** `#{overflow=wrap}`這在可讀性與維護性上都不可接受 ⇒ **§8 P0-①**

#### 🔴 2.2.3 深度遞迴的棧預算未測

`no` 的解析器是遞迴下降的，`noc` 也必然是已知 `src/mir` 有一條硬性約束：**每個 `alloca` 必須在 entry block**（否則迴圈裡每輪成長一次棧）這意味著**每個遞迴框架的棧佔用是函式全部區域變數之和**，不會隨分支收縮

**後果**：需要 **M2 的一個明確驗收項**——量測語料中嵌套最深的檔案所需棧深，並決定是否需要（a）把 `parseExpression` 的若干層迭代化，或（b）在 `noc` 的 `main` 中調用 `setrlimit`/換大棧**不要等到 M6 才發現**

#### 🔴 2.2.4 `str` 讀寫索引語義不對稱

`s[i]` **讀**是**碼點**索引，`s[i] = b` **寫**是**位元組**索引編譯器源碼會大量做位元組級掃描（詞法分析UTF-8 解碼hex 解析）

**後果（寫進 SHS 規則）**：**一切位元組級讀取一律用 `s.byte(i)`**（回無號數值），邊界一律用 `s.len-bytes()`；`.len()` 是**碼點數**這條規則在 repo 的歷史上曾造成過 109 處靜默錯值（`src/std/net/*` 的 TLS 記錄長度 `0x94` 被讀成 `1`）

#### 🔴 2.2.5 結構體名**必須 ≥ 2 個字元**（單字元名會炸 codegen）

實測：`a` / `b` / `c` … `z`（**24 個單字元名全部**）作為結構體名時，一律：

```
Error: compilation error: MIR codegen could not handle /tmp/pp.no:
  EmitLLVM: unsupported value type %h in func main
```

同一個程式把 `h` 改成 `hh` 或 `holder` 就正常（`5`）**這不是文件化的限制**，但它是硬事實

**後果**：SHS 必須加一條結構體／枚舉／介面名長度 ≥ 2，並由 `shs-check.no` 檢查**不要**用 `t` / `n` / `v` / `k` / `s` 這類名字——它們同時也是泛型的型別變數名

#### 🔴 2.2.6 `map.get` 回傳 `?V`（不是裸值），且 option match **必須處理 `err`**

`[K]V` 的 `get` 簽名是 `get = (key K) (result ?V)`（`src/std/collection/map.no`）實測：**選項 match 必須窮盡 `ok` / `nil` / `err` 三臂**，只寫兩臂是**編譯錯誤**：

```
parser errors: option match must handle all branches: err, nil, ok (missing: err)
```

同理，`fs.read-bytes` 回 `?[]byte`（仍需 ok/nil/err 三臂），而 `fs.write-bytes` 回 `?no`（nil=成功、err=失敗，只需 nil/err 兩臂），**`noc` 源碼裡的每一次 `get` / `read` / `write` 都是一個必須顯式處理的分支**

#### 🔴 2.2.7 跨模組調用**強制** `ShortName.` 前綴


`module.md` 明確：調用其他 `.no` 檔案定義的函式/常量，**必須**寫 `ShortName.`而隱式同目錄合併**不存在**（實測：同目錄另一檔案的 `greet` 直接不可見）

**後果**：編譯器拆成 40 個檔案時，**每一處跨檔調用**都要前綴這不是 bug，但直接影響**檔案切分策略**：

- 模組名要**短**（`lx` / `ps` / `ck` / `mr` / `cg`，而不是 `lexer` / `parser` / `checker` / `mir` / `codegen`）；
- 或者把**高度耦合的階段放在同一個檔案**（例如 parser + AST 定義同檔），只在階段邊界處跨模組；
- 兩種做法都要在 M0 就定下來——中途改切分等於全庫重寫

#### 🔴 2.2.8 跨模組常量：只有**入口檔直接 import** 的模組才會生成其頂層綁定

**最小重現（3 檔，全部可重跑）**

```no
; tmp/probeZ/lib.no
K = 42

; tmp/probeZ/dep.no
# /tmp/probeZ/lib

a = () (r i64) {
    r = lib.K
}

; tmp/probeZ/mn.no   ← 入口檔（頂層語句自動合成 main）
# /tmp/probeZ/dep

print(dep.a())
```

```
$ ./bin/no build -o /tmp/pD tmp/probeZ/mn.no && /tmp/pD
0          ← 不是 42
```

同一份程式，只要在**入口檔**多加一行**從未被使用**的 `# /tmp/probeZ/lib`：

```
$ printf '# /tmp/probeZ/lib\n# /tmp/probeZ/dep\n\nprint(dep.a())\n' > tmp/probeZ/n2.no
$ ./bin/no build -o /tmp/pD tmp/probeZ/n2.no && /tmp/pD
42
```

**判準（全部實測）**

| 入口檔的 import                                        | `dep` 內讀 `lib.K` |
| -------------------------------------------------- | ---------------- |
| 只 `# dep`                                           | ❌ `0`            |
| `# lib` + `# dep`（`lib` **未被使用**也算）                 | ✅ `42`           |
| 只 `# lib`（在 `main` 直接讀）                            | ✅ `42`           |
| `main → mid → dep → lib`，`mid` 有 `# lib`（**中間模組無效**） | ❌ `0`            |

- 入口檔= **含 `main`（或頂層語句自動合成 `main`）的那個檔案**中間模組直接 import `lib` **無效**
- import 的**順序無關**
- 同一個沒被生成的綁定被當作**運算式的運算元**時，會升級為**硬編譯失敗**（`bin/no` 的 bug #85 guard 抓到它）：

```
Error: compilation error: MIR codegen could not handle …/main.no:
  EmitLLVM: MIR->LLVM: func lx_regex_start: consumer reads value 0 (NoVal),
  which no instruction produced — a lowering failure previously emitted as
  `undef` (bug #85); the instruction feeding this operand has no Dst
```

實測對照（同一個**被 import** 的模組 `lxm.no`；`# /compiler/src/tok` 提供 `tok.X`）：

| 寫法                                     | 結果                          |
| -------------------------------------- | --------------------------- |
| `r = tok.X`（常數是**整個 RHS**）            | 編譯過，值為 **0**（靜默錯值）          |
| `p == tok.X -> …`（常數是 `==` 的**運算元**）  | ❌ 硬編譯失敗                     |
| `r = tok.X + 1`                        | ❌ 硬編譯失敗                     |
| `m(p == tok.X)`（**呼叫引數**位置）            | ❌ 硬編譯失敗                     |
| `{ … } (p == tok.X)`（**迴圈條件**）         | ❌ 硬編譯失敗                     |

**語料可達性**：全語料 1584 個 `.no`，符合被 import 的模組內以跨模組常量作運算式運算元的檔案數 = **0**（`compiler/` 除外）⇒ 這是**新暴露**的潛在缺陷，不是既有回歸

**架構後果（強制）**

1. `compiler/main.no` 必須**直接**列出**每一個**其常量/全局會被任何模組讀取的模組——即使 `main` 從不使用它們`noc` 目前的做法是在 `main.no` 直接寫 `# /compiler/src/tok` 與 `# /compiler/src/util/sb.sb`，並附為什麼的註釋
2. 這是**反組合（non-composable）**的約束：新增一個讀取新模組常量的檔案時，**必須同時**回到入口檔加一行⇒ 只能靠 **L1 全語料差分**兜底（錯值必然表現為 DIFF，不會表現為 `rc`）
3. 正解見 §8 **P0-⑤**（讓 codegen 依模組是否被引用而非是否被入口檔直接 import來生成綁定）

#### 🔴 2.2.9 `fs.read-str` **不是逐位元組無損**——詞法分析器必須走 `read-bytes`

`fs.read-str` → `file.read-str` → `[]byte.to-str()`，而 `[]byte.to-str()` 自 **2026-09-06** 起是**byte → 碼點 → UTF-8 重編碼**（`src/std/byte.no` 的註釋明說這是應需求方要求的語義變更；1:1 拷貝語義保留在 `[]byte.to-bytes-str()`）

實測：

```
$ printf '; \xe7\xbb\xbc\n' > /tmp/u1.txt          ; 5 位元組
$ xxd /tmp/u1.txt
3b20 e7bb bc0a
$ ./bin/no run /tmp/rb.no                          ; rb.no: print(fs.read-str(...).len-bytes())
15                                                 ; ← 不是 5
```

每個 `≥ 0x80` 的位元組變成 **4 位元組**（`0xE7 → F0 80 83 A7`）`bin/no` 自己（Go 實作）也是這個行為 ⇒ **不是 `noc` 的移植錯誤**

**對策**：`fs.read-bytes(p)` + `it.to-bytes-str()`（`src/std/byte.no` 的 1:1 逐位元組拷貝）

**後果**：編譯器的**每一次**原始碼讀取都必須用 `read-bytes` + `to-bytes-str`用 `fs.read-str` 會讓所有非 ASCII 註解／字串字面量被二次編碼，而 **`rc` 測不出來**——只有逐位元組差分（L1）能抓到見 §8 **P0-⑥**

#### 🔴 2.2.10 `fs.read-bytes` 對**空檔案**回 `nil`（不是 `ok` + 空切片）

`fs.read-bytes(p)` 的 `?[]byte` 三態實測：

| 檔案狀態      | 結果                    |
| --------- | --------------------- |
| 存在且有內容    | `ok`（`len()` 正確）      |
| **存在但 0 位元組** | **`nil`**             |
| 路徑不存在     | `err`                 |

⇒ 讀到空與讀失敗**必須分開處理**若把 `nil` 當錯誤，`noc tokens <空檔>` 會 **rc=1** 而 oracle 是 **rc=0**（oracle 對空檔吐單一 `1:1 EOF`）⇒ **L1 假 DIFF**

```
$ : > /tmp/empty.no
$ ./bin/no run <probe>      ; c = fs.read-bytes('/tmp/empty.no'); c: { ok->… nil->… err->… }
empty-file -> nil
$ ./bin/no tokens /tmp/empty.no        ; SUT（修復前）
noc: cannot read /tmp/empty.no         ; rc=1
$ /tmp/notok/notok tokens /tmp/empty.no
1:1 EOF - - - -                        ; rc=0
```

**語料中目前沒有 0 位元組的 `.no`**（674 檔全過 L1）⇒ 此缺陷是**潛伏**的，不是當前 DIFF 的來源`compiler/src/drv.no` 已把 `nil` 當成合法的空來源處理（見該檔註釋）見 §8 **P1-⑤**


### 2.3 自舉子集（SHS, Self-Hosting Subset）

**SHS 是 `compiler/` 源碼允許使用的語言特性白名單**，由 M0 的一個守護腳本強制（見 §7.6）

| 允許                                              | 禁止                                             | 理由                      |
| ----------------------------------------------- | ---------------------------------------------- | ----------------------- |
| 結構體 / 標籤枚舉 / `match`                            | 一等函式值                                          | §2.2.1                  |
| `[]T`（arena）/ `[N]T` / `str` / `txt` / `[]byte` | `*T` 指針（FFI 專用）                                | 語言規則                    |
| `[K]V` map                                      | `any` / `obj`（std 專用）                          | 語言規則                    |
| 方法 + out-param                                  | 動態介面分派（nolang 的 `iface` 是**單態化靜態分派**，非 vtable） | 架構選擇：用 `kind` + `match` |
| `?T` / `?=` / `err`                             | 匿名函式型別（需 `anonymous-fn-type: true`）            | 配置默認值                   |
| 泛型（`[n]t` / `[]t`）                              | `#{c}` FFI 宣告                                  | 保持可移植性                  |
| 模組（`# /path.mod.sym`）                           | 全局可變狀態（模組級 `let` 有特殊釋放語義）                      | 見 §5.1.4                |
| `#{overflow=wrap}`                              | `#{}` 位置前綴（parse error）                        | 語言規則                    |
| `awy { ... }` + 組內 `co`（**僅在驅動層並行調用 clang 時**）       | 舊 `run` / `awy <handle>` 手寫                     | 2026-11-17 移除手寫語法          |
| 組內 `pr f(...)` / `pr { ... }` + `#{timeout}` + `it.cancelled()`（**捕獲 `ipc.ep` 不算**，見下） | 捕獲 `ipc.ep` 端點（自行交接 / 快照型別檢查）            | s171／s178（2026-12-11）：fork / waitpid / `_exit` 三原語 + 進程 deadline 已補進自舉鏈 |

**SHS 命名硬規則**（`shs-check.no` 強制）：

| 規則                                                                                  | 理由        |
| ----------------------------------------------------------------------------------- | --------- |
| 結構體 / 枚舉 / 介面名 **≥ 2 字元**                                                           | §2.2.5 實測 |
| 型別名**不得**用 `t` / `n` / `v` / `k` / `s`                                              | 與泛型型別變數衝突 |
| 每個 `get` / `read-*` / `write-*` 的 `?T` 結果**必須顯式 match**，且三臂（`ok`/`nil`/`err`）**齊全** | §2.2.6 實測 |

**`pr` 在自舉鏈上的邊界（s171，2026-12-11；v1 同日續；v2 補 `#{timeout}`）**：底座是三個 libc 級原語
（`@nolang_process_fork` / `-waitpid` / `-exit` ⇒ MIR `OP-PROCFORK=130` /
`OP-PROCWAITPID=131` / `OP-PROCEXIT=132`），由 `h2m.no` 的 host builtin 路認領
`process.process-fork` / `-waitpid` / `-exit`，降糖在 `h2m-lower-process-spawn`。
**兩種形態都收**：調用形態 `pr f(args)` 展開成 `fork()` → `pid == 0` 分支 → 執行體 →
`process-exit(0)`；塊形態 `pr { ... }` 走**就地降級**（body 直接降進子進程分支，
不提升、不算捕獲清單 —— 自舉沒有型別表，而 fork 後的 CoW 副本讓「讀父側局部量」
天然就是快照）。塊末逐個 `waitpid`（跳過 `<= 0` 的 pid —— 對 -1 調 waitpid 等於
`waitpid(-1)`，會收走別的組的子進程），最壞碼用 SSA 鏈取 max，非 0 時 eprint 一行
（與 Go 同字）。`it.id()` 在降級期折成常量（`ctx.tid`，組內 1 起）。
`process-waitpid` 的 options 收**執行期值**（WNOHANG 可用）。
塊體的語義閘：塊內 `return` 與「指向塊體之外」的 `break` / `continue` 記 unsup（就地降級
下它們會從外層函數/循環生效，子進程順著跑父側代碼）；塊體自開循環裡的 `break` 放行。

**`#{timeout = <ms>}` 與 `cancelled()`（s178，2026-12-11）**：三層各一處 ——
① `ps.no` 把 `#{timeout}` 的值落進 `ProcessSpawnStatement` 第 2 個純量槽（只認 INT 且 > 0；
無注解也寫 `'0'`，否則 P-NON-ZERO 會印出空值）；② `dump.go` 用 `kvn` 印出（0 不印）並重生成
`asp.no` / `spec_gen_test.go` —— 這是自舉 parser 唯一可用來對拍的 oracle；③ 執行期
`@nolang_process_deadline_ms`（**進程全域**，fork 給子進程私有副本）+ `@nolang_now_ms` +
`@nolang_process_set_deadline` / `@nolang_process_cancelled`，MIR `OP-PROCSETDL=133` /
`OP-PROCCANCEL=134`。deadline 寫在 fork 子分支裡、**被調體之前**（順序即語義：寫晚了
自旋等 `cancelled()` 的被調函數永遠等不到）。`it.cancelled()` / `async.cancelled()` 同源，
只發「進程 deadline」一臂 —— 對 `pr` 子進程（`current_task` 為 null）而言這正是 Go 走的那一臂；
`co` 的 `%task.cancelled` 一臂不存在，因為自舉鏈沒有 `co`。
**仍不做**：端點交接（`ipc.child-reset` / `ipc.parent-drop`）—— 自舉鏈沒有 `ipc`，
`ipc.ep` 型別根本不存在；逐 pid 歸因（與 Go 同口徑，只報最壞碼）。
其餘缺口一律走 `agg.unsup` 誠實門禁，不靜默產碼。

---

## 3. 自舉策略


### 3.1 三階段與定點

```
        ┌──────────────────────────────────────────────┐
        │  S0 = bin/no （Go 實作，v0.3.19+，鎖定 SHA）  │  ← 唯一可信的尺子
        └───────────────┬──────────────────────────────┘
                        │  no build -o noc-s1 compiler
                        ▼
   ┌────────────────────────────────────────────────────┐
   │  S1 = noc-s1 ：用 S0 編譯 compiler/ 源碼得到        │  ← 自舉的第一步
   └───────────────┬────────────────────────────────────┘
                   │  noc-s1 build -o noc-s2 compiler
                   ▼
   ┌────────────────────────────────────────────────────┐
   │  S2 = noc-s2 ：完全由 nolang 編譯器產出             │
   └───────────────┬────────────────────────────────────┘
                   │  noc-s2 build -o noc-s3 compiler
                   ▼
   ┌────────────────────────────────────────────────────┐
   │  S3 = noc-s3                                        │
   └────────────────────────────────────────────────────┘

   定點判據（三者缺一不可）：
     ① 行為定點：∀f ∈ 語料， (rc, sha256(stdout))(noc-s2, f) == (rc, sha256(stdout))(noc-s3, f)
     ② 自舉定點：noc-s3 build compiler == noc-s2 build compiler（逐位元組）
     ③ 無回歸：noc-s3 的 L1–L4 門禁全部與 S0 一致
```

**為什麼需要 S3 而不止於 S2？** S2 是由 S1 產出，而 S1 是由 S0 產出若 `noc` 的某個行為**恰好**依賴 S0 的某個隱含假設（例如某個未定義行為被 LLVM 以特定方式折疊），S2 可能碰巧正確S2→S3 是**用同一個編譯器編譯它自己**，任何這類假設都會在這一輪暴露成 s2/s3 的差異

**為什麼要求逐位元組一致而不是只要求行為一致？** 行為一致是**必要**條件；逐位元組一致是**充分**證據若兩者只能取其一，**必須先做到行為一致**（這是門禁的硬性部分），逐位元組一致作為 M6 的**加分驗收項**（若後端含 Go map 迭代等非確定性來源，逐位元組一致可能不可達——見 §9 R6）


### 3.2 信任鏈與反 Thompson 攻擊

S0 是 TCB**一個被植入 S0 的後門，可以讓 S0 在編譯 `compiler/` 時注入惡意邏輯，而該邏輯會在 S2/S3 中自我複製——且任何差分測試都測不出來**（因為 s2 與 s3 都是自洽地錯）這是 Thompson 的 "Reflections on Trusting Trust"

**本方案的三重反制**（M6 必須全部執行）：

| 反制                 | 做法                                                                                                                          | 能抓到什麼                  |
| ------------------ | --------------------------------------------------------------------------------------------------------------------------- | ---------------------- |
| **① 三路交叉編譯**       | `compiler/` 源碼分別經 (a) S0 的 MIR/LLVM 路徑(b) S0 的 **JS 後端**（`compiler.emit: "js"`）(c) `noc` 路徑編譯，三份產物在同一語料上比對 `(rc, stdout)` | 任一後端的注入                |
| **② 非自產編譯器的 S2**   | 用 **S0 直接編譯 `noc` 的第二實現**（見下）                                                                                             | S0 對 `compiler/` 的定向注入 |
| **③ 源碼級審計 + 差分審計** | 對 `compiler/` 的**每一個** M6 里程碑版本做 `no fmt -d` + AST dump 的雙人複核，並要求 **S2 與 S3 的 `.ll` 輸出在排序後 diff 為空**                        | 輸出層注入                  |

> 反制 ② 的第二實現成本很高（等於寫兩遍）**務實的降級方案**：M6 只要求 ① 與 ③，並在文檔中明確記錄S0 是 TCB，其完整性由 repo 的 Git 歷史與 CI 保證，不由自舉流程保證**不要假裝自舉本身解決了信任問題**

### 3.3 為什麼不選用 nolang 重寫整個 Go 編譯器（含 LSP/fmt/tools）

| 選項                                                  | 工作量            | 對自舉的價值                                  |
| --------------------------------------------------- | -------------- | --------------------------------------- |
| 只做**核心流水線**（lexer→parser→checker→hir→mir→build→cmd） | ≈118.8k LOC Go | ✅ 這是自舉的**充分**條件：能編譯自己                   |
| 加上 `fmt`（3.1k）+ `lsp`（6.4k）+ `tools`（2.7k）          | +12.2k LOC     | ❌ 與能否編譯自己無關；`fmt` 可用 `no fmt`（S0）外部完成 |

**結論**：M0–M6 的範圍**嚴格限定在核心流水線**`fmt` / `lsp` / `tools` 列為 **M8（後置）**，不阻塞自舉定點

---

## 4. 子項目佈局


### 4.1 目錄結構

```
compiler/                          ← 新子項目（workspace 註冊為 "compiler"）
├── package.jsonc                  ; name: "compiler"，compiler.overflow: "wrap"（P0-① 落地後）
├── main.no                        ; 入口：no build -o noc compiler
├── README.md                      ; 構建與自舉步驟（S0→S1→S2→S3）
│
├── src/
│   ├── diag.no                    ; 診斷模型（位置級別碼渲染）
│   │
│   │   ── 前端 ──────────────────────────────────────────────
│   ├── tok.no                     ; 92 個 TokenType + 關鍵字表（對齊 lexer/token.go）
│   ├── lx.no                      ; 詞法分析（對齊 lexer/lexer.go，1,350 LOC）
│   ├── ast.no                     ; 71 個節點型別（ast.go 共 78 struct）+ arena 容器 + dump（對齊 parser/ast.go + dump.go）
│   ├── ps.no                      ; 解析器（對齊 parser/*.go，22,313 LOC —— 最大前端單體）
│   ├── ann.no                     ; 註解系統 #{...}（對齊 parser/annotation.go）
│   ├── ty.no                      ; 型別表示與解析（對齊 parser/type.go）
│   │
│   │   ── 語義 ──────────────────────────────────────────────
│   ├── ck.no                      ; 型別檢查主體（對齊 checker/checker.go）
│   ├── ck-args.no                 ; 呼叫引數檢查 + stdargtyp（對齊 checker/funcargs.go）
│   ├── ck-lint.no                 ; 37 個 Validate*（對齊 checker/lint.go）
│   ├── ck-sig.no                  ; std 簽名表（**由 stdsig_gen.go 生成的 .no 檔案**）
│   │
│   │   ── 中端 ──────────────────────────────────────────────
│   ├── hir.no                     ; HIR 樹（對齊 hir/*.go，1,950 LOC）
│   ├── hir2mir.no                 ; HIR → MIR 降級（對齊 mir/hir2mir.go）
│   ├── mir.no                     ; MIR 表示 + 67 個 op（對齊 mir/mir.go）
│   ├── mir-opt.no                 ; 可選：MIR 優化（對齊 mir/opt.go）
│   │
│   │   ── 後端 ──────────────────────────────────────────────
│   ├── cg.no                      ; MIR → LLVM IR 文本（對齊 mir/codegen.go）
│   ├── cg-builtin.no              ; 內建函式降級（對齊 mir/builtins.go + builtin_call.go）
│   ├── cg-runtime.no              ; runtime prelude IR 文本（**照抄** codegen.go 中的 raw string）
│   ├── cg-rc.no                   ; RC 頭 ABI：@nolang_rc_alloc / @nolang_rc_release
│   ├── cg-win.no                  ; Windows shim（對齊 mir/builtin_win_shims.go，可後置到 M7）
│   │
│   │   ── 驅動 ──────────────────────────────────────────────
│   ├── ws.no                      ; workspace.jsonc / package.jsonc 解析（用 std/json）
│   ├── mod.no                     ; `#` 導入解析 + 模組合併（對齊 build/transpiler.go 的 merge 部分）
│   ├── drv.no                     ; CLI：build / run / ast / vet / tokens
│   └── link.no                    ; 調用 clang（process.start-with-opts）
│
├── src/util/
│   ├── sb.no                      ; 字串構建器（std 目前沒有！見 §5.1.2）
│   ├── arena.no                   ; 通用 arena：push / get / len / reserve
│   ├── intern.no                  ; 識別符號／字串駐留（符號表map key 去重）
│   ├── idxmap.no                  ; [str]i64 的薄封裝 + 缺失語義
│   └── pathx.no                   ; 路徑拼接／規範化（基於 std/path）
│
├── tests/
│   ├── lx-test.no                 ; 詞法單元測試（對齊 src/lexer/lexer_test.go）
│   ├── ps_test.no                 ; 語法單元測試（對齊 src/parser/*_test.go）
│   ├── ck_test.no                 ; 語義單元測試
│   ├── cg_test.no                 ; 代碼生成單元測試（斷言 IR 片段）
│   └── e2e_test.no                ; 端到端：編譯 → 執行 → 比對
│
└── tools/
    ├── gen_stdsig/                ; 從 src/std 生成 src/ck-sig.no（Go 實作，一次性）
    └── shs-check.no               ; SHS 白名單守護（§7.6）
```


### 4.1.1 目標佈局 vs 當前實際（2026-10-30 歷史快照；2026-11-12 as-built 校正見本節末；**2026-11-23 最新現況見 §71**）

> ⚠️ §4.1 是**目標**佈局（全部里程碑完成後的形狀），不是現狀下表是 **2026-10-30 的歷史快照**，逐檔對到當時的 `find compiler/src -name '*.no'`——當日只有 **11 個 `.no`**（含 2 個生成物）、前端閉環而中端/後端缺席。**該描述已過期**：2026-11-12 as-built 為 `compiler/src/*.no` **14 檔**＋`compiler/src/util/*.no` **2 檔**，`h2m.no`／`mir.no`／`cg.no`／`cg-runtime.no`／`cg-rc.no` 均已落地，M4-e 已續推至 **s99n**（§5.3.4.eo）。下表「當時實際」欄保留原值作歷史證據，**現狀以本節末的 2026-11-12 校正、§6／§6.5／§11.2 B4／文末 2026-11-12 快照為準**（⚠️ **2026-11-23 校對**：上指「文末快照」已由 **2026-11-23 快照**接手，最新現況與工具鏈代次結論一律以 **§71** 為準）

| 檔案 | 目標（§4.1） | 當時實際（2026-10-30，歷史） | 里程碑 |
| --- | --- | --- | --- |
| `main.no` | ✅ 已列 | ✅ 存在（CLI 分派） | M0 |
| `src/tok.no` | ✅ | ✅ | M1 |
| `src/lx.no` | ✅ | ✅ | M1 |
| `src/ast.no` | ✅ | ✅ | M2 |
| `src/asp.no` | ❌ **未列** | ✅ **生成物**（`no ast` dump 規格表，`scripts/gen_ast_spec.py` 產出，勿手改） | M2 |
| `src/ps.no` | ✅ | ✅ | M2 |
| `src/ann.no` | ✅ | ⬜ **未建**——註解已內嵌 `ast.no` 的 `AnnotatedNode`（`AnnTable` 已刪，§5.3.1 演進），**很可能不需要獨立檔** | M2 |
| `src/ty.no` | ✅ | ⬜ 未建（型別解析暫在 `ps.no` 內） | M2 |
| `src/diag.no` | ✅ | ✅ | M3-a |
| `src/ck.no` | ✅ | ✅（首族 `'X' is not defined`，s13） | M3-c |
| `src/ck-sig.no` | ✅ | ✅ **生成物**（`compiler/tools/gen_ck_sig.py`） | M3-b |
| `src/ck-args.no` | ✅ | ⬜ 未建 | M3 |
| `src/ck-lint.no` | ✅ | ⬜ 未建——37 個 `Validate*` 按語料頻度**逐族併入 `ck.no`**（§6.4 s13），未必拆獨立檔 | M3 |
| `src/hir.no` | ✅ | ⬜ | M4 |
| `src/hir2mir.no` | ✅ | ⬜ | M4 |
| `src/mir.no` | ✅ | ⬜ | M4 |
| `src/mir-opt.no` | ✅ | ⬜（M4 可選，交 LLVM `-O2`） | M4 |
| `src/cg.no` | ✅ | ⬜ | M4 |
| `src/cg-builtin.no` | ✅ | ⬜ | M4 |
| `src/cg-runtime.no` | ✅ | ⬜ | M4 |
| `src/cg-rc.no` | ✅ | ⬜ | M4 |
| `src/cg-win.no` | ✅ | ⬜（後置 M7） | M7 |
| `src/ws.no` | ✅ | ⬜ | M5 |
| `src/mod.no` | ✅ | ⬜ | M5 |

| `src/link.no` | ✅ | ⬜ | M5 |
| `src/drv.no` | ✅ | ✅（`version` / `tokens` / `ast` / `vet`） | M0/M3 |
| `src/util/sb.no` | ✅ | ✅ | M0 |
| `src/util/intern.no` | ✅ | ✅ | M0/M1 |
| `src/util/arena.no` | ✅ | ⬜ | — |
| `src/util/idxmap.no` | ✅ | ⬜ | — |
| `src/util/pathx.no` | ✅ | ⬜ | — |

**測試側**（`compiler/tests/`，實際 10 個測試檔 + 68 個 `fixtures/t*.no`）：`tok-test` / `lx-test` / `ast-test` / `ps-test` / `ps-err-test` / `ck-test` / `ck-sig-test` / `diag-test` / `util-test` / `verify-struct-elem`——**全部已存在**（目標樹只列了 5 個，實際已超額）工具側實際只有 `gen_ck_sig.py` + `shs-check.no`（目標樹的 `gen_stdsig/` 目錄尚未建立，生成器暫為單檔 Python）

> **2026-11-12 as-built 校正（上表為 2026-10-30 歷史快照，勿當現狀）**：上表「當時實際」欄的 ⬜ 只代表 2026-10-30 該日；以 `ls compiler/src/*.no compiler/src/util/*.no` 逐檔重盤：
>
> - **合計 16 檔**：`compiler/src/*.no` **14** ＋ `compiler/src/util/*.no` **2**（`intern.no` 132 行／`sb.no` 70 行）；`arena.no`／`idxmap.no`／`pathx.no` 仍未建。
> - **前端（M1/M2）**：`tok.no` 406／`lx.no` 1,634／`ast.no` 2,002／`ps.no` 10,040／`asp.no` 915（**生成物**，`scripts/gen_ast_spec.py` 產出，勿手改）。`a4b7c66f`（11-10）把 `asp.no` 的規格表扁平化為「`tape` 每 5 個 `i64` 一條 `{op,a,b,c,d}`、`kinds` 每 4 個 `i64` 一種節點」；`0e055e11`（11-11）再重生為 `KIND-COUNT=74`／`STR-COUNT=191`／`INSTR-COUNT=315`，新增 `EmptyStatement` 節點。
> - **M3**：`diag.no` 59／`ck.no` 466／`ck-sig.no` 18,111。
> - **M4 中後端（上表全為 ⬜，現已落地）**：`h2m.no` 3,849（**上表未列**的 M4-e 主體，`ast.no` arena → `mir.no` 扁平指令流，s55–s99n）、`mir.no` 465（op 常量至 `OP-VEC-FREE = 94`）、`cg.no` 2,530、`cg-runtime.no` 411（`%str-long` prelude／`@str_eq`／`@str_concat`／`@vec_free`）、`cg-rc.no` 180（`check-rc-balance`）、`drv.no` 384。
> - **仍未建**：`hir.no`／`hir2mir.no`／`mir-opt.no`／`cg-builtin.no`／`cg-win.no`／`ws.no`／`mod.no`；自舉改走 `ast.no` → `h2m.no` → `mir.no` **直降**，未另立 `hir.no`／`hir2mir.no`（§6.5 的「M4-e＝`hir2mir` 降級主體」是命名沿用，載體實為 `h2m.no`）；~~`link.no`~~ **已建（2026-11-12，§11 後 ⑧：`link.compile` 只調 `clang -x ir`，DR-2）**，`drv.cmd-build`／`cmd-run` 自產 `.ll` 接線＝**M4-d 已落地**（殘差僅 L4 全語料行為門禁收斂）。
> - **測試側**：`compiler/tests/*.no` **15 檔**（上表記 10 檔；M4 新增 `h2m-test.no`／`cg-test.no` 4,179／`cg-runtime-test.no` 244，⑥ 再新增 `cg-str16-test.no` 280，⑧ 再新增 `drv-build-test.no` 109）、`compiler/tests/fixtures/*.no` **70 檔**（上表記 68；⑧ 新增 `m4d-exit.no`；行數為 2026-11-12 ⑧ 後實測）✅ `cg-test.no` 在 doc-only 輪次曾因 checker `15w45dqk` 收緊而整檔不可編譯（§5.3.4.eo），**已於 ⑦ 解鎖並校正 24B 斷言，現為 359/359 全綠**。


### 4.2 workspace / package 接入

**`workspace.jsonc`（倉庫根）**：新增一行

```jsonc
{
    "test1": "/example/test1",
    "test2": "/example/test2",
    "test": "/test",
    "compiler": "/compiler",     // ← 新增
}
```

**`compiler/package.jsonc`**：

```jsonc
{
  "name": "compiler",
  "mirrors": [],
  "dependencies": {},
  "compiler": {
    "version": "v0.3.19",
    "link-libs": [],
    "anonymous-fn-type": false,
    // ↓ P0-① 落地後才有這個鍵；落地前必須逐敘述寫 #{overflow=wrap}
    "overflow": "wrap",
  },
}
```

**構建與使用**：

```bash
make no                                    # 構建 S0（唯一可信的尺子）
./bin/no build -o /tmp/noc-s1 compiler     # S1：S0 編譯 compiler/
/tmp/noc-s1 build -o /tmp/noc-s2 compiler  # S2：S1 編譯 compiler/
/tmp/noc-s2 build -o /tmp/noc-s3 compiler  # S3：S2 編譯 compiler/
```

⚠️ **`no build` 的 flag 必須在檔案前**（`-o OUT FILE`）寫反會**靜默不產出rc 仍為 0**

⚠️ **不要**把 `noc` 安裝成 `no`（`/usr/local/bin/no`）——那會讓 S0 與被測物互相污染，並破壞所有既有 golden 流程

### 4.3 模塊劃分與依賴方向

依賴必須是**單向**的（無循環）這在 nolang 裡尤其重要，因為**跨模組調用強制前綴**且循環導入沒有隱式合併可以兜底

```
util/{sb,arena,intern,idxmap,pathx}
        ▲
        │
      diag
        ▲
        │
   tok ──► lx ──► ast ──► ps ──► ck ──► hir ──► hir2mir ──► mir ──► cg ──► link
                    │       │                            │
                    └───► ann / ty                    cg-builtin / cg-runtime / cg-rc
                                                        ▲
                                              ws ──► mod ──► drv ──► main.no
```

**規則**：

- 上游模組**絕不** import 下游（`ast` 不知道 `ps` 存在；`mir` 不知道 `cg` 存在）
- 共用資料結構（`ast.node``mir.inst`）**只在一處定義**，下游 import 上游
- `main.no` 只做 CLI 分派，不含邏輯

### 4.4 命名與前綴約定（直接影響全庫可讀性）

| 約定                                                          | 理由                      |
| ----------------------------------------------------------- | ----------------------- |
| 模組名 ≤ 3 字元（`lx` / `ps` / `ck` / `cg` / `drv`）               | §2.2.5：每處跨模組調用都要前綴      |
| 函式名**不重複模組名**（`lx.next-token` 而非 `lx.lexer-next-token`）     | repo 的 `module.md` 明文規定 |
| 避開關鍵字：`awy` / `match` / `in` / `for` / `co` / `it` / `self`（`run` 已非關鍵字） | 語言規則                    |
| 型別名用大寫開頭；區域變數小寫                                             | repo 的 `code-style.md`  |
| **禁止**頂層 `let` 作為可變狀態（模組全局釋放語義特殊）                           | 見 §5.1.4                |

---

## 5. 架構設計


### 5.1 資料結構總則

#### 5.1.1 Arena + 索引：解決循環引用與擴容失效

**問題**：編譯器的 AST / 符號表 / 型別圖本質上是**有向圖**（可能含環：型別互相引用符號互相引用）Nolang 的所有權模型**無法表達環**——環意味著兩個值互相擁有，兩邊都釋放就是 double free

**解法**：**一切圖狀結構都用 arena + `i64` 索引**

```no
; 節點資料與指向節點的引用分離
nodedata {
    kind i64
    a i64; 子索引 / 值 / 位置
    b i64
    s str; 詞素 / 名稱
}

ast {
    nodes []nodedata
    n i64
}

ast.push = (k i64, a i64, b i64, s str) (idx i64) {
    d = nodedata {
        kind: k
        a: a
        b: b
        s: s
    }
    .nodes.push(d)
    .n = .n + 1
    idx = .n - 1
}
```

**為什麼必須是索引而不是結構體欄位裡放 `node`**：

1. `[]T` **擴容會重新分配**，任何指向舊緩衝的位址立即失效索引永遠有效
2. 環可以自由表達（`nodes[i].a = j` 且 `nodes[j].a = i`）
3. `[]T` 的元素在 `push` 時若含擁有堆的欄位會被**深拷貝**；純 POD 的 `nodedata` 拷貝成本是固定的 `memcpy`

⚠️ **`nodedata` 必須是 POD**（只放 `i64` 與 `str`；`str` 欄位在 `push` 時仍會深拷貝，若詞素很長需改為索引到 intern 表）這條要在 M0 的 `arena.no` 裡寫成註釋約定，並由 `shs-check.no` 檢查

#### 5.1.2 字串構建器（`util/sb.no`）——**std 目前沒有**

`str` 的 `+` / `-` 是 `@str_concat`，每次都是 O(n) 拷貝若用它拼 12 萬行的 IR 文本，是 O(n²)


```no
sb {
    buf []byte
    n i64
}

sb.init = (cap i64) (r sb) {
    r = sb {
        buf: with-cap(cap)
        n: 0
    }
}

sb.push = (s str) {
    base = .buf.len()
    .buf.truncate(base); 確保 len 反映實際寫入
    i <- [0..s.len-bytes()): {
        .buf.push(s.byte(i))
    }
}

sb.push-byte = (b i64) {
    .buf.push(b)
}

sb.str = () (r str) {
    r = .buf.to-bytes-str()
}

sb.len = () (n i64) {
    n = .buf.len()
}
```

**驗收**：`sb` 在 M0 就要有單元測試（含 1 MiB 級別的 push 與 `len()` 校驗），並在 M4 用它產出 IR，量測峰值 RSS 是否為**平線**（用 `/usr/bin/time -l <binary>`，⚠️ macOS 的數字**在前面**，`awk '{print $1}'`）

#### 5.1.3 識別符號駐留（`util/intern.no`）

編譯器會反覆比較識別符號（關鍵字查找符號表map key）`str` 比較是 O(len)**駐留**把每個識別符號映射到一個 `i64`，之後比較是 O(1)

```no
intern {
    table [str]i64
    pool []str
    n i64
}

intern.get = (s str) (id i64) {
    v ?i64 = .table.get(s)
    v: {
        ok(x) -> id = x

        nil -> {
            .pool.push(s)
            .n = .n + 1
            .table.put(s, .n)
            id = .n
        }

        err(e) -> id = 0
    }
}
```

⚠️ **三臂必須齊全**（`ok` / `nil` / `err`），少一臂是編譯錯誤（§2.2.6 實測）上面的程式已驗證：`get('a')` 首次回 `1`再次回 `1``get('b')` 回 `2`

⚠️ 注意 `map.get` 的**缺失語義**是 `nil`（`?V`），不是 0M0 要為此寫一個明確的封裝（`util/idxmap.no`），**不要**在業務程式碼裡散落 `get` 的缺失判斷

#### 5.1.4 全局狀態：**禁止**

編譯器需要當前診斷緩衝當前檔案當前作用域這類上下文`memory.md` 的模組級變數釋放一節說明模組全局有特殊語義，且 `module.md` 建議模組中避免使用全局變量

**解法**：**一切可變狀態都放在一個顯式傳遞的 context 結構體裡**，並且因為Nolang 所有函式參數預設為引用型別，傳遞 context **不產生拷貝**

```no
ctx {
    diags []diag
    file str
    src str
    pos i64
}

ck.check = (c ctx, a ast, root i64) {
    ; c 是引用語義：c.diags.push(...) 直接作用於呼叫方的結構體
}
```

⚠️ **這條是 SHS 的硬規則**，`shs-check.no` 必須檢查：`compiler/src/**` 中不得出現模組級 `let`（`tok.no` 的關鍵字表等**只讀常量**除外，且必須在檔案頭以註釋聲明）


### 5.2 詞法分析（M1）

**目標**：完整復刻 92 個 `TokenType` 的掃描行為，逐 token 一致

**關鍵復刻點**（全部來自 `src/lexer/lexer.go`，每一條都曾在 repo 歷史上造成過 bug）：

| 點                  | 規則                                                                         |
| ------------------ | -------------------------------------------------------------------------- |
| **三種註釋**           | `;` 單行；`//` 單行；`;;` 後**緊跟換行**才進入塊註釋，結束的 `;;` 也必須後跟換行/EOF                   |
| **`/` 上下文敏感**      | `//` 是註釋，單個 `/` 是**正則字面量**還是**除法**取決於 `prevTokenType`（`isRegexStart`，仿 JS） |
| **`#{`**           | 註解指令的開始（`HASH_LBRACE`）                                                     |
| **`#1` `#2`**      | 標籤（`LABEL`），僅在後跟數字時                                                        |
| **`"x"` vs `'x'`** | 雙引號是 `CHAR`（單一碼點，底層 `i32`）；單引號是 `STRING`                                   |
| **反引號**            | 原始字串（可多行）                                                                  |
| **UTF-8**          | 識別符號與字串的碼點解碼必須與 Go 一致                                                      |

**Oracle**：**不是** `no tokens`（`no` 沒有這個子命令，§8 P0-②）——而是一個 **repo 之外**的只讀 dumper，介面 `<l1-ctl> tokens <file>`，它 `import` 的正是 `src/lexer`（即 P0-② 若實作也會走同一個包）這條路**完全不改動 `src/`**，接線方式與守衛見 **§7.1.1**

**驗收（已達成）**：`scripts/selfhost_diff.sh --levels L1 --l1-ctl <dumper>` 對**全語料 674 檔**（`tests` + `src` + `compiler` + `docs`）的 token 流**逐位元組一致**：

```
$ ./scripts/selfhost_diff.sh --sut /tmp/noc-l1c --levels L1 \
      --l1-ctl /tmp/notok/notok --corpus "tests src compiler docs"
  files=674  ctl_ok=674  ctl_empty=0  sut_ok=674  sut_empty=0
  SAME=674  DIFF=0
  L1  PASS
```

另有 L0 的 `compiler/tests/tok-test.no` **62/62** 單元斷言

⚠️ **兩個會讓一致變成假的陷阱**（都已寫進 harness）：
1. **oracle 必須真的有鑑別力**實測：把 `./bin/no` 當 L1 的 oracle 時，`no tokens <f>` 對**任何**輸入都印同一份 usage 且 **rc=0** ⇒ 差分器看到控制組輸出非空SUT 與之不同而**誤報 FAIL**（把oracle 不存在記成 SUT 的錯）harness 的 **G7** 守衛即為此：控制組在 ≥3 檔上只吐 **1 種** stdout 雜湊 ⇒ 報 **UNAVAILABLE**（§7.1.1）
2. **讀檔必須逐位元組無損**（§2.2.9）用 `fs.read-str` 會把 ≥0x80 的位元組二次編碼，**`rc` 不變**只有 L1 逐位元組差分抓得到

⚠️ **不要把詞法一致等同於AST 一致**詞法差分能抓到 AST 差分抓不到的錯誤（例如註釋與空白的處理位置資訊），反之亦然**兩級都要做**


### 5.3 語法分析（M2）

**目標**：完整復刻 **71 個 AST 節點**（`ast.go` 共 78 個 struct，其中 71 個實作 `Node`）與 `parser/dump.go` 的輸出格式完整的節點清單欄位建構函式與錯誤訊息目錄見 **[`nolang-ast-grammar.md`](nolang-ast-grammar.md)**（機械抽取，可重跑）

**已知的 parser 陷阱**（每一條都有 repo 內的實證，全部要在 `noc` 中復刻**相同的**判定）：

| 陷阱                                                                | 位置                             | 症狀                                                                              |
| ----------------------------------------------------------------- | ------------------------------ | ------------------------------------------------------------------------------- |
| `classifyBlock` 用**塊內第一個非換行 token** 判定塊的種類                        | `parser/parser.go`             | 新型語法（以 `#{``&T``*T` 開頭）會被誤判為語句塊 ⇒ `'x' is not defined`                        |
| `isStatementBoundary` 是**白名單**                                    | `parser/stmt.go`               | 漏一個 token ⇒ 該敘述連同其換行被吞掉；症狀是靜默少一條敘述                                            |
| 語句位置的裸 `{` **永遠不是宣告**                                             | `parseStatement` 的 `LBRACE` 分支 | 誤判成 enum/iface ⇒ 塊被吃掉，後續敘述**洩漏一層**（`print(1); {print(2)}; print(3)` 印出 `3,1,2`） |
| `->` 是**短路管道**，臂以**換行**分隔                                         | `parser/stmt.go`               | 內聯臂體裡的第二個 `->` 曾被當成新臂，靜默丟掉後面所有內容                                                |
| `(v) { … }` 是 **while-do 迴圈**（條件），**不是 match**；match 是 `v: { … }` | `parser/stmt.go`               | 誤用 ⇒ 失控迴圈                                                                       |
| 註解只有**兩個**合法位置：獨立上一行 / 同行尾隨                                       | `parser/annotation.go`         | 同行**前綴**是 parse error                                                           |
| 結構體字面量**必須多行**                                                    | —                              | 單行 ⇒ parse error（§2.1 實測）                                                       |
| 頂層綁定的**大小寫**決定全局/局部                                               | `hir2mir.go`                   | 語義差異                                                                            |

**Oracle**：`no ast [-annotations] <file>`驗收 = 全語料 **AST dump 逐位元組一致**`noc` 必須**照抄** `parser/dump.go` 的輸出格式（含 `<unknown *parser.X>` 這類 fallback 字樣）

✅ **2026-10-10：oracle 已補齊（P0-③ 完成）**原本 `dumpNode` 只覆蓋 40/71 個節點型別，其餘塌成 `<unknown>` 且**整個子樹不可見**現在：

- **71/71 個節點型別全部有 case**（含 9 種 Type 節點4 種 Statement10 種 Expression12 種輔助節點）；
- **每個 `Node` 欄位與每個 `Node` 切片元素都被遞迴**（型別成員變體參數註解值）；只印殼的節點已清零；
- 新增 **`-annotations`**：把 `#{...}` 註解 side-table 依**樹序**印出（預設不含，見 §5.3.1）；
- 有**回歸釘**：`src/parser/dump/dump_completeness_test.go` 走全語料，任何節點塌成 `<unknown>` 即 FAIL

⚠️ **dump 的穩定性**：`no ast` 的輸出必須是**確定性**的**已實測**：三張 node-keyed 表（`anns` / `typeFacts` / `nodeFacts`；Stage 7 前是 `SemanticContext.nodeSem` 的 `map[Node]*NodeSemantics`）**絕不可 range**（Go 隨機化 map 疊代序）；dumper 一律以**樹序**走訪並對每個節點做**點查詢**`TestDumpIsDeterministic` 對全語料連跑兩次逐位元組比對

#### 5.3.1 `no ast` 的可見範圍：**已補齊**（2026-10-10）

> **狀態：修復前的盲點已全部關閉** 本節同時保留修復前的實測數據（作為為什麼必須補齊的證據）
> 與**修復後的格式契約**（`noc` 必須照抄的那一份）

**為什麼這件事是 M2 驗收判據的大前提** `src/parser/dump/dump.go` 的 `dumpNode` 原本是一個**封閉的型別 switch**（331 行 / 40 個 case）任何**不在 switch 裡**的節點型別落到 `default` 分支，只印一行 `<unknown *parser.X>`，**子樹完全不印**——不是印得少，而是**整個子樹不可見**

##### 修復前的實測（歷史記錄，語料 = `tests/**/*.no`，528 檔 / 84,301 行 dump）

| `<unknown *parser.X>` | 行數      | 意義                      |
| --------------------- | ------- | ----------------------- |
| `MultiAssignStatement` | 154     | 多重賦值 `a, b = f()`       |
| `CoExpression`         | 47      | `co <call>` / `co { ... }`（匿名；具名已禁，AST 形狀仍保留） |
| （舊 `AwaitExpression` / `RunExpression`） | — | 2026-11-17 移除：改由 `awy { ... }` 協程組表示 |
| `MapLiteral`           | 29      | map 字面量 `[K]V{…}`       |
| `TypeAlias`            | 6       | `type x = y`            |
| `RegexLiteral`         | 2       | `/re/`                  |
| `ExternStatement`      | 1       | `extern`                |
| `AnnotationStatement`  | 1       | `#{…}` 敘述               |
| **合計**                | **319** | **9 種節點型別完全不可見**（佔 0.38%；其中 `AwaitExpression` 43 行 / `RunExpression` 36 行屬已被移除的舊語法） |

另有進得了 switch 但只印殼的節點（子節點不 dump）：

| 節點                                                              | 印出                  | **沒有** dump        |
| --------------------------------------------------------------- | ------------------- | ----------------- |
| `StructDefinition` / `EnumDefinition` / `TaggedEnumDefinition`  | 只有 `name`           | **所有欄位／成員／變體**    |
| `StructLiteral`                                                 | 只有 `type`           | **所有欄位初始化**       |
| `InterfaceDefinition`                                           | name + 方法名          | 方法簽名              |
| `ArrayLiteral` / `RangeExpression`                              | `nodeString(size/start/end)` | 子運算式              |

⚠️ 當時的**最壞後果**：一個把 map 字面量、`co`、舊 `run`/`awy` 前綴全部解析錯的 `noc`，只要**錯在同樣的地方**（都塌成一行 `<unknown>`），L2 就報完全一致而且語料中 145 處 struct literal 的欄位**從未被差分**。2026-11-17 後 `run` / `awy <handle>` 已移除，協程組統一走 `awy { ... }` + 組內 `co`。

##### 修復後的狀態（實測）

| 項目 | 修復前 | 修復後 |
| --- | --- | --- |
| `dumpNode` 的 case 數 | 40 | **71** |
| 未被覆蓋的 `Node` 型別 | 31 | **0** |
| 語料中 `<unknown>` 行數（528 檔） | 319（9 種） | **0** |
| 語料 dump 總行數 | 84,301 | 91,293（+8.3%） |
| `#{...}` 註解覆蓋 | 0 | **287 條 / 88 檔**（`-annotations`） |

**節點盤點（機械抽取，可重跑）**：`ast.go` 共 **78** 個 struct，其中 **71** 個實作 `Node`（`Statement` 18`Expression` 31`Type` 9無 marker 的純 `Node` 13），另 **7** 個是非 `Node` 的輔助 struct（`Comment` / `CommentGroup` / `CommentedNode` / `FuncSignature` / `AnnotationStructField` / `TaggedEnumField` / `InterfaceMethod`）完整清單欄位建構函式與**錯誤訊息目錄（168 個站點）**見 [`nolang-ast-grammar.md`](nolang-ast-grammar.md)

##### 格式契約（`noc` 必須逐位元組復刻）

1. **一行一個節點**，每層縮排 4 個空格
2. 節點自身的純量欄位寫成 `TypeName{field: value, …}`；**大括號恆存在**（無欄位 ⇒ `TypeName{}`）
3. 純量欄位分兩類：
   - **來源層資訊**（名稱字面值 + `raw`運算子型別摘要標籤種類範圍開閉 `leftInc`/`rightInc``slice`/`readonly`/`sealed``explicit``variadic` …）**一律印出**；
   - **parser 內部 desugar 狀態**（`synthetic``armBinding``propagation``moduleConst``inferred``wasSliceLiteral``condWrapper``propagated` …）**僅在為真／非空／非零時印出**，使常見情形保持乾淨而例外狀態仍可見可比
4. **每個 `Node` 欄位與每個 `Node` 切片的元素都遞迴**，順序即欄位宣告序型別節點（`NamedType` / `ArrayType` / `SliceType` / `MapType` / `FunctionType` / `UnionType`）**也在其中**——這是 `noc` 必須建出**同一棵型別樹**而非只印出同一個 `Type.String()` 摘要的原因
5. 父節點的 `{…}` 標頭可含**摘要**（`value: MapLiteral` 之類），摘要只是提示；**權威內容是子節點行**`nodeString` 的 `default` 回傳去掉 `*parser.` 前綴的型別名
6. `default` 分支印 `<unknown %T>`：這是**絆線**，正常情況下**永遠不該出現**
7. 註解：`Doc: //…` / `Comment: //…``#{...}` 註解 side-table **預設不印**，加 `-annotations` 才印（見下）
8. ⚠️ **旗標必須在檔名之前**（Go 的 flag 套件遇到第一個位置參數就停止解析）：`no ast -annotations a.no`

**修復後的最小重現（可重跑）**

```
$ ./bin/no ast tests/map.no
    LetStatement{name: m, type: [str]i64, value: MapLiteral}
        MapType{}
            NamedType{name: str}
            NamedType{name: i64}
        MapLiteral{pairs: 2}
            MapPair
                StringLiteral{value: a, raw: 'a'}
                IntegerLiteral{value: 0, raw: 0}
            …

$ ./bin/no ast tests/async-group.no | grep -A3 CoExpression
        CoExpression
            CallExpression{fn: …, args: N}
            …
```

##### `-annotations`：註解系統進入差分覆蓋

`#{...}` 註解住在 **AST 節點自己身上**（`AnnotatedNode.Annotations`，嵌入 `CommentedNode` / `StructField` / `EnumValue` / `TaggedEnumVariant` / `AssignExpression` / `SurfaceMatch`），不在 `Program.Sem` 的 side-table 裡歷史：Stage 7 之前整族住在 `map[Node]*NodeSemantics`；Stage 3 遷進 `AnnTable`（`SemanticContext.anns`，node-keyed）；2026-10-26 整條 `AnnTable` 刪除——因為尾隨註解（`stmt #{...}`）只存在於表裡AST 完全不承載，任何從 AST 重建註解的路徑都會靜默丟掉它們

🔴 **絕不可 range 一張註解 map**：Go 隨機化 map 疊代序，dump 會變成不可重現實作**依樹序走訪對每個節點做點查詢**（`Sem.AnnotationsOf(n)`，現為純查詢直接讀節點），因此輸出順序恆定`TestDumpIsDeterministic` 對全語料連跑兩次逐位元組比對以釘住這一點

**預設行為不變**：不加旗標時，dump 中**不得出現任何 `AnnotationEntry{` / `Annotation*Value{`**（`TestNoAnnotationsByDefault` 釘住）結構性的 `AnnotationStatement{entries: N}` 是**普通 AST 節點**，照常印出——它與註解內容是兩回事

##### 回歸釘（讓已補齊這句話可被證偽）

`src/parser/dump/dump_completeness_test.go` 走全語料，四個測試：

| 測試 | 釘住什麼 |
| --- | --- |
| `TestCorpusHasNoUnknownNodes` | 任何節點塌成 `<unknown>` ⇒ FAIL（預設 + `-annotations` 兩種模式） |
| `TestDumpIsDeterministic` | 同一 program 連 dump 兩次必須逐位元組相同 |
| `TestAnnotationsFlagIsWired` | `-annotations` **不是 no-op**：實測 **88 檔 / 287 條** |
| `TestNoAnnotationsByDefault` | 預設不得洩漏註解內容（P0-③ 的驗收判據） |

**已證偽**：把 `dumpNode` 的 `case *parser.MapLiteral:` 整塊刪掉後，`TestCorpusHasNoUnknownNodes` 立刻 FAIL，報 **24 檔 / 58 處 `<unknown *parser.MapLiteral>`**⇒ 這條釘子**會壞**，不是擺設

##### 仍然**不在** dump 裡的東西（刻意如此）

- **位置資訊**（`Token` / `lexer.Position`）——印位置會讓 dump 對同一語義不同排版過度敏感，且 L2 不負責格式
- `Program.Sem`（語義副表本體）`Program.BuiltinFuncNames`（`map[string]bool`，**不可 range**）
- 註解以外的 desugar 內部表（`VarTypes` / `EnumVariants` / `IfaceImpls` …）——那些屬於 M3 的 `no vet` 差分，不屬於 L2

#### 🔴 5.3.2 dump 曝露了**哪條建構路徑**造出這個節點——M2 必須複製的是**路徑**，不只是語義

（2026-10-10 實測，M2 開工前發現）

`-annotations` 與補齊節點型別讓 L2 覆蓋變完整，但也讓 oracle **比語義更嚴格**最清楚的一例是字串字面量的 `raw` 欄位：

```
$ printf "b = 'x'\nm [str]i64 = { 'k': 1 }\n" > /tmp/t2.no
$ ./bin/no ast /tmp/t2.no | grep -E 'Literal'
            LetStatement{name: b, type: str, value: x}
                StringLiteral{value: x}              ← 沒有 raw
                MapLiteral{pairs: 1}
                        StringLiteral{value: k}      ← 沒有 raw
```

但語料中**也存在** `StringLiteral{value: , raw: ''}`（空字串字面量）差異不是語義，是**路徑**：

| 建構點 | 設定 `Raw`？ | 來源 |
| --- | --- | --- |
| `parser/expr.go:753` `parseStringLiteral`（**直接解析**） | ❌ 不設 | 原始碼裡的 `'x'` |
| `parser/lowering.go:1244/1384`（**lowering 合成**） | ✅ `Raw: "'" + value + "'"` | 註解推導出的預設值等 |
| `parser/lowering.go:1247/1363`（空字串） | ✅ `Raw: "''"` | 同上 |

`IntegerLiteral` / `FloatLiteral` 則**一律**設 `Raw`（`lowering.go:1254/1224``type.go:799/1255`）

**⇒ 三個必須記住的結論**

1. **`noc` 的 AST 語義等價不等於L2 逐位元組一致** `raw``synthetic``armBinding``propagation``moduleConst``inferred``wasSliceLiteral``condWrapper``propagated` 這些旗標，記錄的都是 **parser/lowering 的內部路徑**`noc` 要綠燈，就必須在**同一批路徑上**建構節點——亦即 **M2 的範圍其實包含 `lowering.go` 的 desugar 邏輯**，不只是讀語法
2. **因此 `ast.no` 的節點模型必須能表達合成節點**（例如帶 `synthetic`/`propagation` 的 `LetStatement`），不能只建模原始碼語法這也是為什麼 §5.1.1 的 arena 模型要在 M2 就位
3. **這是嚴格但正確還是過度嚴格需要證據來判斷** 若某個旗標被證明無法在 `noc` 複製（例如它依賴 Go 的某個偶然順序），**登記為缺陷並附證據**，不要靜默放寬 oracle——但也不要假裝它不存在

⚠️ **`FloatLiteral.Value` 用 Go 的 `%v` 印**（最短可往返表示）語料中只有 10 處（首 120 檔），值全是 `0` / `1` / `1.5` / `24` / `30` 這類簡單數 ⇒ 目前可人工處理，但**這是一個未解的演算法風險**（一般情形需要 Ryu/Grisu 級演算法）登記於 §9 風險

#### 5.3.3 match 表示分歧 + `compiler/` 構建破損（2026-10-19 S7 調查；構建破損**已修** 2026-10-20）

**背景**：S1match 表示統一收官後（詳見 `nolang-parser-lowering-invariants.md` §22），bin/no 的 parser **保留 `SurfaceMatch`** 不展開（翻轉 `b918dba9`刪除舊降糖路徑 `d6965622`），降糖移到 H0 lowering pass 執行`noc`（§6.3 t23 片）仍在 **parse 期**把 match 展開成 if/else 鏈——這在 2026-10-19 之前是兩邊的共同事實，現在成為**單邊分歧**

**實測（2026-10-19；`bin/no` = `make bin/no` @ HEAD `4c3dfbf7` + 併發 WIP）**：

| 項目 | 實測值 |
| --- | --- |
| L2 預設語料（`find tests src/std -name '*.no' -type f`） | **653 檔** |
| 其中 `no ast` 產出含 `SurfaceMatch{`（⇒ noc 產 if/else 鏈，**必然 DIFF**） | **264 檔** |
| 探針 `tests/option.no`（2 陳述層 + 1 表達式層 + 1 裸 match） | bin/no 產 **4 個 `SurfaceMatch{arms: 3}`**零 IfExpression 鏈；noc 仍產 if/else 鏈 |

⇒ **L2 在 264/653 檔上必然偏離**；S7 的跑滿五級（G6）在分歧裁定前不可能全綠

**全量實測（2026-10-20，SUT＝構建修復後的 `noc-s0`）**：653 檔 DIFF=315 / SAME=338，另有 3 檔 sut 獨有 rc=124 挂起（**該三檔已於同日修復歸零，見下文三檔挂起已修（s58/s59）**）**跨 noc 對照歸因**：同一 CTL 下，`762ea045` 之前的 noc（`b805ed06`）DIFF=355 / sut 獨有失敗 8 檔；修後 `noc-s0` DIFF=315 / 3 檔，且 DIFF 集 ⊆ 舊集（唯一例外 `tests/1-test.no`——`762ea045` 推斷移植的過度推斷，因構建破损潛伏被修復激活，非本次修法引入），3 档挂起在舊 noc 上同樣复现⇒ 本次修法**零新增分歧/挂起**；`762ea045` 的移植（經修復激活）淨減 40 檔分歧歸因詳見 `nolang-parser-lowering-invariants.md` §11.1 第 4 條

**✅ 裁定①（2026-10-21，使用者拍板）**：`ps.no` 改為產出 `SurfaceMatch`（parser 忠實，即 P1），降糖留待 M4 的 `hir.no` 重新實作落地：`PS-SURFACE-MATCH` 預設翻 `1`（`compiler/src/ps.no`，開關保留為 A/B 回歸基線，翻 0 重編即得舊降糖形）；`ps-test.no` test 10 期望改為 oracle 的 `SurfaceMatch` 形（逐位元組對齊 `bin/no ast`）選①的理由：`asp.no` 的 `K_SURFACE_MATCH` 條目早已就位（§6.3/§18.3）surface 形已實測零回歸（§5.3.4.x：+45 檔 L2 收斂 / 0 回歸），而選②會讓自舉編譯器永久偏離 P1 並讓 L2 語料長期背豁免清單**裁定後 L2 結論**：match 表示分歧不再是登記項；剩餘 DIFF 歸正交 track（`?T` unwrap / type-inference），G6 五級全綠仍待這些 track 收斂

**🔴→✅ 前置發現：`compiler/` 曾自 2026-10-13 起無法構建（與上述分歧獨立，但曾阻塞 S7 全部五級驗收）——已於 2026-10-20 修復**：

| 事實 | 證據 |
| --- | --- |
| `./bin/no build -o /tmp/noc-s0 compiler` 曾失敗 | `EmitLLVM: MIR->LLVM: func ps_parse_func` / `func ps_parse_method_func`: `consumer reads value 0 (NoVal), which no instruction produced … (bug #85)`；**HEAD `4c3dfbf7` 乾淨工作樹（`git worktree`）復現**，非併發 WIP 所致 |
| 破壞者 commit | **`762ea045`**（2026-10-13 12:45refactor(parser): infer types of local variables and function return values during parsing）——手動二分實測鏈：`c721fe6c`（bare match 降糖）OK → `b805ed06` OK → **`762ea045` FAIL**（初現 8 處 NoVal，後續 commit 增至 12 處，同一對函式同一錯誤形態） |
| 根因（修時證實） | `762ea045` 給 ps.no 加的型別登記循環把索引讀（`params[rp]` 等）巢置於 call 引數內 ⇒ option 捕獲合成：nil/err 臂把賦值目標（如 `pd`）定型為 `?i64`，ok 臂寫 struct，合併點後續欄位讀 `pd.kid0` 按 option 解析 ⇒ MIR NoVal（HIR/MIR dump 實證：`params[rp]` → `__cap_20 t=?i64` → 三臂 match） |
| 修法（語言層，不動 Go 編譯器） | 索引讀提取為獨立陳述 + `#{index-out=zero}`（該注解只覆蓋陳述內直接讀**不覆蓋巢置於 call 引數內的讀**——v1→v4 最小復現階梯實證；與 ps.no 自身 `wildA[z]` 慣用法一致）共 **8 處**：`ps-parse-func` / `ps-parse-method-func` 各 4（params/outs 型別登記循環 + params/outs 泛型偵測循環） |
| 修復實證 | `./bin/no build -o /tmp/noc-s0 compiler` **成功**（`noc v0.0.1-m0`）；L2 全語料歸因：修後 `noc-s0` 與 `762ea045` 之前的 noc（`c721fe6c`/`b805ed06`）在挂起檔上行為一致，**未引入新分歧**（詳見 `nolang-parser-lowering-invariants.md` §11.1 第 4 條） |
| 無人發現的時長 | **6 天**：CI 無 `no build compiler` 門禁（`pr-verify` 此前只跑 Go 單測 / std 測試 / 語料冒煙） |
| 影響面 | 曾阻塞 L0–L4（全都需要可用的 `noc-s0`）與 DR-1 自舉三階段（每一步都以`no` 能編譯 `compiler/`為前提） |
| 防復發 | CI 已補閘：`pr-verify` 新增 `./bin/no build -o /tmp/noc-ci compiler` 步驟（2026-10-20，`.github/workflows/build.yml`） |

**✅ 三檔挂起已修（2026-10-20；兩個獨立根因，s58/s59）**：三檔 sut 獨有 rc=124 挂起全部归零此前二分一度误判为单方法不触发需 struct + 多方法上下文，实为**两个**独立缺陷：

| 根因 | 位置与实据 | 修法 |
| --- | --- | --- |
| **A. 陣列 let 分支** | `ps-parse-stmt` 明式元素型別臂（`name [N]T = expr`）無條件呼叫 `ps-parse-arr-lit`；RHS 非 `[` 開頭（`net.no:571` 的 `iv [12]byte = .gen-iv()`）時 `ps-expect(LBRACKET)` 靜默失敗元素循環把後續全部陳述當元素吞到 EOF | 復刻 Go `stmt.go:1333-1356`：RHS 先 `ps-skip-trivia`，為 `[` 才走 `ps-parse-arr-lit`，否則 `ps-parse-expr` |
| **B. IN 上下文關鍵字** | `ps-parse-expr-prec` primary 缺 IN 臂——Go `expr.go:96` 是 `case IDENT, IN, MATCH: parseIdentifier()`，表達式位的 `in` 是合法識別字`aes-cbc.no:222` / `tls.no:695` 的 `(in[i]) != pad-len -> { … }` ⇒ 空殼 GroupedExpression + pos 卡住 ⇒ 一行被撕成三個陳述 | primary 臂改 `tk.typ == tok.IDENT \|\| tk.typ == tok.IN`（MATCH 同類但語料無用例，未補） |

- **故障形態（根因 B，三種）**：① `it = in[i]` ⇒ let RHS 丟失`[i]` 拆成獨立 `SliceLiteral` 陳述；② `enc-block(in, ek)` ⇒ 引數 2→1（**靜默丟參**，比報錯危險）；③ 陳述層括號索引 + 比較 ⇒ 41+ 深 GroupedExpression 鏈 ⇒ dump 縮排 O(depth/行)總量 O(N²) ⇒ GB 級輸出 ⇒ 表現為挂起
- **挂起的兩個必要條件**（缺一不挂）：① 病理解剖出的超深節點鏈；② dump 的 `indent()` 二次方縮排定位手法：`ast.no` 的 `node()` 加 `depth > 40` 截斷守衛 ⇒ 挂起變成可完成 + 標記，暴露 `ArrayLiteral{size: 12, elements: 33}`／深 GroupedExpression 鏈
- **歸因（A/B 同一 harness同一 CTL同一 653 檔）**：verdict DIFF 309→311 / SAME 338→338 / 真挂起 2→0（+2 DIFF 係 aes-cbctls 由挂起轉為可解析但仍帶 match 分歧，非回歸）；**SAME→DIFF 真回歸 0 檔**逐檔差異行數 **210 971 → 210 111（-860），7 檔改善0 檔惡化**（`tdes` -372`aes-ctr` -278`rc4` -70`aes` -56`des` -38`ecdsa` -26`base32` -20）
- **回歸測試**：新增 `compiler/tests/ps-test.no`（`./bin/no run compiler/tests/ps-test.no`，5/5 通過）釘死四種 `in` 形態 + 一組無 `in` 對照；期望字串全取自 oracle 實測⚠️ **反空洞**：還原 IN 臂後該測試**挂起**（不是僅報錯）——正是缺陷本身
- ⚠️ **新發現的既有缺陷（未修，已登記）**：`no build` / `no run` 一個導入 `compiler/src/ps` 的獨立檔案時，若入口檔**未直接導入** `tok`（lx.no 的 `tok.NEWLINE` 等跨模組常量所依賴的模組），這些常量解析不到 ⇒ MIR 降成 `const void` + `eq NoVal` ⇒ bug #85 類 `EmitLLVM` 失敗**包內構建（`no build compiler`）不受影響**——故自舉構建與 CI 閘皆不受波及繞開方式：測試檔導入清單補齊傳遞依賴（ps-test.no 已如此）

**✅ 陣列／切片型別方法定義已修（2026-10-20；s64/s65，三小步）**：接續挂起归零後的 L2 非 match 分歧收斂對齊 Go `parseArrayTypeMethodDefinition`（`decl.go:192-575`）——它其實是**一個函式三種接收者**（`[n]t` / `[]t` / `[?]t`），noc 此前**一種都沒有**

| 步 | 缺口 | 實據（oracle vs noc） | 修法 |
| --- | --- | --- | --- |
| **s64** | 泛型陣列接收者 `[N]T.method = (…) { … }` | `[n]t.len` ⇒ `[]` 建成**幽靈 SliceLiteral 陳述**（並把 `Doc` 註解搶走），`t.len` 另起為普通方法 ⇒ 名稱丟 `[n]` 前綴self 降成 `NamedType{t}`泛型 `n` 缺席 | `ps-parse-stmt` 新增分派臂（守衛 `[ (IDENT\|INT) ] IDENT . IDENT = (`），建 ArrayType 後傳給 `ps-parse-method-func`（新增 `recvNode` 形參） |
| **s65a** | 參數位陣列型別的尺寸只收 INT | `[n]t.clone = () (dst [n]t)` 的 `(dst [n]t)` 退化成 `dst` / `n` / `t` **三個參數**（`ps-parse-type` 的 ArrayType 臂守衛寫死 `peek-at(1) == INT`）；對齊 Go `decl.go:301-303` 的 `INT \|\| IDENT` | 守衛改 `(INT \|\| IDENT)` |
| **s65b** | 切片接收者 `[]T.method` | 同 s64 形，語料分布最廣：`vec.no` 22 處`byte.no` 12`str.no``char.no``sort.no` 2 | 新增 `[] IDENT . IDENT = (` 臂，建 SliceType |

- ⚠️ **s65c（修 s64 自己引入的偏差）**：隱式泛型的**播種範圍**Go 只在 `[n]t` 分支呼叫 `addImplicitGeneric(size/elem)`（`decl.go:242-243`），`[]t` / `[?]t` 分支**不**呼叫；且三條方法路徑（`decl.go:569` / `94` / `2037`）都在 `detectImplicitGeneric`（`516-521` / `1750-1753`）**之後**才把 `selfParam` 插進 `Results` ⇒ **self 的型別永遠不被掃描**noc 原先順序是 `params → self → outs` 且對任何 `recvNode` 都播種 ⇒ 兩處偏差：① `[n]t.arr-stack-push` 產 `t, n`（應為 `n, t`）；② `[]t.len = () (out i64)` 憑 self 的 `SliceType{t}` 多出 `GenericParams: t`（oracle **無**）修：播種限 `kind == K_ARRAY_TYPE` 的接收者，並把 self 從探測序列移除
- **歸因（A/B 同一 harness同一 oracle同一 653 檔，三步各自量測）**：

  | 步驟 | 逐檔差異行數總計 | 改善／惡化 |
  | --- | --- | --- |
  | 基線（`a7160791`，s58+s59） | 223 232 | — |
  | +s64 | 222 248（−984） | 6 改善 / **0 惡化** |
  | +s65a/b | 221 648（−600） | 9 改善 / **0 惡化** |
  | +s65c | 221 626（−22） | 1 改善 / **0 惡化** |

  主要收斂：`arr.no` 565→153`vec.no` 1241→964`link.no` 1168→819`byte.no` 546→341`queue.no` 265→173`arr-stack.no` 94→**0**`tests/std-lib.no` 44→**0**`sort.no` 99→25`str.no` 6749→6735`char.no` 1129→1114
- **verdict 集合**：基線 DIFF 309 / SAME 338 / 逾時 6 → 終局 **DIFF 313 / SAME 340 / 逾時 0**；**SAME→非 SAME 真回歸 0 檔**；2 檔轉為**逐位元組一致**（`collection/arr-stack.no``tests/std-lib.no`）基線 6 檔逾時實為 8 workers × 20 s 的**假逾時**（`sha256` 14 s / `sha512` 17 s / `x509` 19 s / `yaml` 21 s 等），90 s 逾時重測全部完成
- **回歸測試**：`compiler/tests/ps-test.no` 由 5 個擴到 **9 個**（9/9 通過），新增：`[n]t.len``(dst [n]t)``[]t.len`（**無** `GenericParams` —— s65c 的反回歸錨點）`[]t.eq`（泛型來自 `b []t`）期望字串全取自 oracle 實測其餘 compiler 測試同綠：`ast` 47 / `lx` 45 / `tok` 62 / `util` 27

歸因細節見 `nolang-parser-lowering-invariants.md` §11.1 第 56 條


### 5.3.4 歷史逐輪增量索引（原文已歸檔）

> 2026-10-20 ~ 2026-11-09 的 126 節逐輪增量（S7 match 分歧、M2/M3 解析器與診斷、M4-c 發射層、M4-e AST→MIR 降級、struct/RC 家族）已**原樣遷至** [`nolang-selfhost-history.md` §一](nolang-selfhost-history.md)（每節標題前的 `<a id="hist-NNN">` 為穩定錨點）。本節只保留導航；歷史結論仍是現行設計的依據，不要因為移到歸檔就當作作廢。

| 章節 | 主題 | 原文 |
| --- | --- | --- |
| 5.3.4 S7 match 表示分歧 | 5.3.4 S7 match 表示分歧——形狀歸因與立项規格（2026-10-20 實測；98%更正見本節 L2 收斂量化） | [hist-001](nolang-selfhost-history.md#hist-001) |
| 第 ② 件的第一次嘗試 | 第 ② 件的第一次嘗試：已實測否決一次編輯就能翻的假設 | [hist-002](nolang-selfhost-history.md#hist-002) |
| 第 ② 件還缺的前置 | 第 ② 件還缺的前置：主體形態覆蓋率 | [hist-003](nolang-selfhost-history.md#hist-003) |
| ✅ 第 ② 件落地（2026-10-20） | ✅ 第 ② 件落地（2026-10-20）：`ps-parse-match` 改發 `SurfaceMatch` | [hist-004](nolang-selfhost-history.md#hist-004) |
| s66d | raw-cond 擴展，2026-10-20 實測） | [hist-005](nolang-selfhost-history.md#hist-005) |
| s67 | valueCtx 值語境修正（2026-10-20，本輪） | [hist-006](nolang-selfhost-history.md#hist-006) |
| 5.3.4.w S7 裁定①續 | 5.3.4.w S7 裁定①續——match 表示缺口 A→H 全鏈修（2026-10-21 本輪） | [hist-007](nolang-selfhost-history.md#hist-007) |
| 5.3.4.y S7 裁定①續二 | 5.3.4.y S7 裁定①續二——缺口 I 收尾 + 迴圈行內體根因（2026-10-21 本輪） | [hist-008](nolang-selfhost-history.md#hist-008) |
| 5.3.4.aa 正交軌首件 | 5.3.4.aa 正交軌首件——IndexExpression 元素型別推斷 + `tn` 同名靜默誤編（2026-10-21 … | [hist-009](nolang-selfhost-history.md#hist-009) |
| 5.3.4.ab L2 現狀複測與 WIP  | 5.3.4.ab L2 現狀複測與 WIP mass-noop（2026-10-24 本輪） | [hist-010](nolang-selfhost-history.md#hist-010) |
| s8q | pipeline 同位差——`let` 右側 `->` 鏈包成 value（2026-10-27 本輪） | [hist-011](nolang-selfhost-history.md#hist-011) |
| s8r | module-path 接收者的呼叫回傳型別推斷（2026-10-27 本輪） | [hist-012](nolang-selfhost-history.md#hist-012) |
| s8s | `[?]T` 回傳參數型別（ArrayType size=nil）（2026-10-27 本輪） | [hist-013](nolang-selfhost-history.md#hist-013) |
| s8t | match-test 死碼臂告警計數＋裸可空宣告 Doc 附着（2026-10-27 本輪） | [hist-014](nolang-selfhost-history.md#hist-014) |
| s8u | map 標註 let 複合值型別 → MapLiteral（2026-10-27 本輪） | [hist-015](nolang-selfhost-history.md#hist-015) |
| s8v | let-RHS 型別推斷家族：切片方法參數不傳播＋鏈式欄位回傳型（2026-10-27 本輪） | [hist-016](nolang-selfhost-history.md#hist-016) |
| s8w | 鏈式裸 if 尾隨 else 折疊＋切片方法參數補登記（2026-10-27） | [hist-017](nolang-selfhost-history.md#hist-017) |
| s8x | 多重指派逗號後目標專用解析器（2026-10-27） | [hist-018](nolang-selfhost-history.md#hist-018) |
| s8y | 收官雙檔——裸型名陳述＋運算符重載剥 `?`＋介面繼承清單（2026-10-27 本輪） | [hist-019](nolang-selfhost-history.md#hist-019) |
| s8z | M2 驗收收官＋ast-test 缺線哨兵遷移（2026-10-27 本輪） | [hist-020](nolang-selfhost-history.md#hist-020) |
| s9a | M3-a：`drv.cmd-vet` 骨架＋`diag.render` 行形補全（2026-10-27 本輪） | [hist-021](nolang-selfhost-history.md#hist-021) |
| s9b | M3-b：stdsig 表遷移（`gen_ck_sig.py` → `ck-sig.no`）（2026-10-27 本輪） | [hist-022](nolang-selfhost-history.md#hist-022) |
| s10 | M3-c 首族：ps.no 語法錯誤收集器 ⇒ L3 首條真診斷（2026-10-28 本輪） | [hist-023](nolang-selfhost-history.md#hist-023) |
| s11 | M3-c 缺口②清償：NEWLINE 坐標族（分組站點＋實參站點游標對齊）（2026-10-28 本輪） | [hist-024](nolang-selfhost-history.md#hist-024) |
| s12 | M3-c 缺口①清償：cascade 族（括號錯後同位got nil級聯）（2026-10-28 本輪） | [hist-025](nolang-selfhost-history.md#hist-025) |
| s13 | M3-c 正語義族首件：checker 骨架 `ck.no`（`'X' is not defined`）＋全語料零誤報清償（20… | [hist-026](nolang-selfhost-history.md#hist-026) |
| s13 | 工具鏈坑附錄——結構體按值傳參觸 MIR 聚合體缺陷 ⇒ checker 回值改打包串 vec（2026-10-29） | [hist-027](nolang-selfhost-history.md#hist-027) |
| s14 | M4-a：`cg-runtime`/`cg-rc` prelude 照抄 + `check-rc-balance` 骨架（202… | [hist-028](nolang-selfhost-history.md#hist-028) |
| s15 | M4-b：`mir.no` 表示 + `cg.no` 的 `EmitLLVM` 骨架（2026-10-30 本轮） | [hist-029](nolang-selfhost-history.md#hist-029) |
| s16 | M4-c 首件：控制流（多基本块 + `br`/`condbr`）（2026-10-30 本轮） | [hist-030](nolang-selfhost-history.md#hist-030) |
| s17 | M4-c 第二件：循环与回边（2026-10-30 本轮） | [hist-031](nolang-selfhost-history.md#hist-031) |
| s18 | M4-c 第三件：字符串（首个非 i64 型別 `%str-long`）（2026-10-30 本轮） | [hist-032](nolang-selfhost-history.md#hist-032) |
| s19 | M4-c 第四件：字符串拼接 `@str_concat`（首个 RC 消费者）（2026-10-30 本轮） | [hist-033](nolang-selfhost-history.md#hist-033) |
| s20 | M4-c 第五件：多參數調用（`OP-CALL` 的 `bs` 從佔位改為參數個數）（2026-10-30 本轮） | [hist-034](nolang-selfhost-history.md#hist-034) |
| s21 | M4-c 第六件：`%str-long` 跨基本塊（`SALLOC`/`SSTORE`/`SLOAD`）（2026-10-30 … | [hist-035](nolang-selfhost-history.md#hist-035) |
| s22 | M4-c 第七件：`vec`（`%vec` 向量，元素仅 i64）（2026-10-30 本轮） | [hist-036](nolang-selfhost-history.md#hist-036) |
| s23 | M4-c 第八件：带型别的函数签名（`str`/`vec` 形参与返回值）（2026-10-31 本轮） | [hist-037](nolang-selfhost-history.md#hist-037) |
| s24 | M4-c 第九件：带型别的 `CALL`（值型别表 `vty`）（2026-10-31 本轮） | [hist-038](nolang-selfhost-history.md#hist-038) |
| s25 | M4-c 第十件：`option`（`%option` tag + payload）（2026-10-31 本轮） | [hist-039](nolang-selfhost-history.md#hist-039) |
| s26 | M4-c 第十一件：STRCAT 的 `retain`/`release`（RC 發射原語 + 平衡校驗）（2026-10-31… | [hist-040](nolang-selfhost-history.md#hist-040) |
| s27 | M4-c 續件：STRCAT 實參為變數（堆上結果）的 RC 生命週期（2026-10-31 本輪） | [hist-041](nolang-selfhost-history.md#hist-041) |
| s28 | M4-c 續件：option 的 `str` 載荷讀寫與堆上裝箱（§11 B8，2026-10-31 本輪） | [hist-042](nolang-selfhost-history.md#hist-042) |
| s29 | M4-c 續件：`struct`（首個聚合型別 `%struct.point`，2026-10-31 本輪） | [hist-043](nolang-selfhost-history.md#hist-043) |
| s30 | M4-c 續件：結構體寫欄位 `STRUCT-SET` ＋ 結構體槽三件套（2026-10-31 本輪） | [hist-044](nolang-selfhost-history.md#hist-044) |
| s31 | M4-c 續件：多結構體型別（型別碼編 id）＋ 任意欄位數（2026-10-31 本輪） | [hist-045](nolang-selfhost-history.md#hist-045) |
| s32 | M4-c 續件：結構體欄位型別（`sft` 拼接表 + 欄位型別感知的 MK/GET/SET，2026-10-31 本輪） | [hist-046](nolang-selfhost-history.md#hist-046) |
| s33 | M4-c 續件：結構體欄位的 RC 原語（`STRUCT-RETAIN`/`STRUCT-RELEASE` + 欄位掩碼，202… | [hist-047](nolang-selfhost-history.md#hist-047) |
| s34 | M4-c 續件：結構體作為一等值（形參/返回值 + 嵌套欄位）與字面量全局唯一化（2026-10-31 本輪） | [hist-048](nolang-selfhost-history.md#hist-048) |
| s35 | M4-c 續件：ALU 家族（位運算／移位／除餘／其餘比較）（2026-11-01 本輪） | [hist-049](nolang-selfhost-history.md#hist-049) |
| s36 | M4-c 續件：無符號 ALU 家族（`lshr/udiv/urem` + 無符號比較）與 `TY-U64` 型別碼（2026-… | [hist-050](nolang-selfhost-history.md#hist-050) |
| s37 | M4-c 續件：`f64` 算術家族（`fadd/fsub/fmul/fdiv/frem` + `fcmp`）與 `TY-F64… | [hist-051](nolang-selfhost-history.md#hist-051) |
| s38 | M4-c 續件：整數除零 select 護欄的 `noc`↔Go 保真對齊（收斂 §11 B14 的 codegen 層缺口）（… | [hist-052](nolang-selfhost-history.md#hist-052) |
| s39 | M4-c 續件：整數除零 `divZeroReport` stderr 報告（收 §11 B14 的 codegen 層最後一塊… | [hist-053](nolang-selfhost-history.md#hist-053) |
| s40 | M4-c 續件：option 的 `vec` 載荷內聯讀寫（`?[]i64`，§11 B8 免裝箱半項）（2026-11-02 … | [hist-054](nolang-selfhost-history.md#hist-054) |
| s41 | M4-c 續件：option 跨基本塊槽（`alloca %option` / store / load 非 PHI，§11 B… | [hist-055](nolang-selfhost-history.md#hist-055) |
| s42 | M4-c 續件：`str` 結構相等（`@str_eq` helper ＋ `OP-STEREQ`／`OP-STNEQ`，非 `… | [hist-056](nolang-selfhost-history.md#hist-056) |
| s43 | M4-c 續件：`vec` 元素相等（`@__nolang_vec_eq_i64` helper ＋ `OP-VECEQ`，非 … | [hist-057](nolang-selfhost-history.md#hist-057) |
| s44 | M4-c 續件：`option` 值相等（`OP-OPTEQ`／`OP-OPTNEQ`，tag AND payload，單塊無需… | [hist-058](nolang-selfhost-history.md#hist-058) |
| s45 | M4-c 續件：`option` 的 `str` 載荷相等（`OP-OPTEQSTR`／`OP-OPTNEQSTR`，tag A… | [hist-059](nolang-selfhost-history.md#hist-059) |
| s46 | M4-c 續件：`option` 的 `f64`（double）載荷內聯讀寫（`OP-OPTMKF64`／`OP-OPTGETF… | [hist-060](nolang-selfhost-history.md#hist-060) |
| s47 | M4-c 續件：`option` 的 `f64`（double）載荷相等（`OP-OPTEQF64`／`OP-OPTNEQF64… | [hist-061](nolang-selfhost-history.md#hist-061) |
| s48 | M4-c 續件：一元 ALU 家族 NEG／NOT（`OP-NEG`／`OP-NOT`，fneg double／sub i64 … | [hist-062](nolang-selfhost-history.md#hist-062) |
| s49 | M4-c 續件：vec→str 重interpret（`OP-STRFROMVEC`，%vec 三欄位逐欄拷进 %str-lon… | [hist-063](nolang-selfhost-history.md#hist-063) |
| s50 | M4-c 續件：str 容量欄讀取（`OP-STRCAP`，extractvalue %str-long field 1，與 O… | [hist-064](nolang-selfhost-history.md#hist-064) |
| s51 | M4-c 續件：option 排序（`OP-OPTLT`／`OP-OPTLE`／`OP-OPTGT`／`OP-OPTGE`，只比… | [hist-065](nolang-selfhost-history.md#hist-065) |
| s52 | M4-c 續件：option 的 `f64` 載荷排序（`OP-OPTLTF64`／`OP-OPTLEF64`／`OP-OPTG… | [hist-066](nolang-selfhost-history.md#hist-066) |
| s53 | M4-c 續件：option 與純量的排序（`OP-OPTLTSC`／`OP-OPTLESC`／`OP-OPTGTSC`／`OP… | [hist-067](nolang-selfhost-history.md#hist-067) |
| s54 | M4-c 續件：option 與 f64 純量的排序（`OP-OPTLTSCF`／`OP-OPTLESCF`／`OP-OPTGT… | [hist-068](nolang-selfhost-history.md#hist-068) |
| s55 | M4-e 首件：AST → MIR 降級（新建 `compiler/src/h2m.no`，i64 直線式子集，`let` 直接… | [hist-069](nolang-selfhost-history.md#hist-069) |
| s56 | M4-e 第二件：簽名側與調用降級（`compiler/src/h2m.no` 擴面：輸入參數佔形參值 id，輸出參數型別定 `… | [hist-070](nolang-selfhost-history.md#hist-070) |
| s57 | M4-e 第三件：控制流降級與跨基本塊槽化（`compiler/src/h2m.no` 補基本塊切分 `OP-BR`／`OP-C… | [hist-071](nolang-selfhost-history.md#hist-071) |
| s58 | M4-e 第四件：花括號短路鏈降級（`compiler/src/h2m.no` 讀 `K-SURFACE-MATCH` 的 he… | [hist-072](nolang-selfhost-history.md#hist-072) |
| s59 | M4-e 第五件：塊終結形降級（`compiler/src/h2m.no` 認 `K-RETURN-STATEMENT`／`K-… | [hist-073](nolang-selfhost-history.md#hist-073) |
| s60m | M4-e 第六件：計數循環降級（`compiler/src/h2m.no` 認 `K-FOR-STATEMENT` 的計數位——… | [hist-074](nolang-selfhost-history.md#hist-074) |
| s61 | M4-e 第七件：區間遍歷降級（`compiler/src/h2m.no` 認 `K-FOR-STATEMENT` 的 `Ite… | [hist-075](nolang-selfhost-history.md#hist-075) |
| s62 | M4-e 第八件：容器遍歷降級（`compiler/src/h2m.no` 認 `K-ITERATION-EXPR` 的 `ki… | [hist-076](nolang-selfhost-history.md#hist-076) |
| s63 | M4-e 第九件：值匹配降級（`compiler/src/h2m.no` 認 `K-SURFACE-MATCH` 的 `kid[… | [hist-077](nolang-selfhost-history.md#hist-077) |
| s64 | M4-e 第十件：實參側池 `args`（`compiler/src/cg.no` 的 CALL 臂改按**池下標**取實參、`… | [hist-078](nolang-selfhost-history.md#hist-078) |
| s65 | M4-e 第十一件：值匹配臂的 `it` 隱式綁定（`compiler/src/h2m.no` 增 **`itv` 值 id 棧… | [hist-079](nolang-selfhost-history.md#hist-079) |
| s66 | M4-e 第十二件：前綴表達式 `-x`／`!x`（`compiler/src/h2m.no` 的 `h2m-lower-exp… | [hist-080](nolang-selfhost-history.md#hist-080) |
| s67 | M4-e 第十三件：二進制位運算 `&`／`|`／`^`／`<<`／`>>`（`compiler/src/h2m.no` 的 `… | [hist-081](nolang-selfhost-history.md#hist-081) |
| s68 | M4-e 第十四件：邏輯 `&&`／`||`（`compiler/src/h2m.no` 的 `h2m-lower-expr` … | [hist-082](nolang-selfhost-history.md#hist-082) |
| s69 | M4-e 第十五件：前綴位非 `~x`（`compiler/src/h2m.no` 的 `h2m-lower-expr` `K-… | [hist-083](nolang-selfhost-history.md#hist-083) |
| s70 | M4-e 第十六件：前綴 f64 負號 `-x`（`compiler/src/h2m.no` 的 `h2m-lower-expr… | [hist-084](nolang-selfhost-history.md#hist-084) |
| s71 | M4-e 第十七件：f64 二元算術 `+ - * /`（`compiler/src/h2m.no` 的 `h2m-lower-… | [hist-085](nolang-selfhost-history.md#hist-085) |
| s72 | M4-e 第十八件：f64 二元比較 `< <= > >= == !=`（`compiler/src/h2m.no` 的 `h2… | [hist-086](nolang-selfhost-history.md#hist-086) |
| s73 | M4-e 第十九件：f64 字面量降級（`compiler/src/h2m.no` 的 `h2m-lower-expr` **新… | [hist-087](nolang-selfhost-history.md#hist-087) |
| s74 | M4-e 第二十件：f64 局部變量／控制流槽化（`compiler/src/h2m.no` 槽機構認 `TY-F64`——`h… | [hist-088](nolang-selfhost-history.md#hist-088) |
| s75 | M4-e 第二十一件：i64 除／模除零護欄降級（`compiler/src/h2m.no` 運算符表補 `'%' ⇒ OP-M… | [hist-089](nolang-selfhost-history.md#hist-089) |
| s76 | M4-e 第二十二件：u64 除／模無符號護欄降級（`compiler/src/h2m.no` 新增 `uty` 分派——雙側整… | [hist-090](nolang-selfhost-history.md#hist-090) |
| s77 | M4-e 第二十三件：u64 比較族無符號降級（`compiler/src/h2m.no` 在既有 `uty` 分派上把 `OP… | [hist-091](nolang-selfhost-history.md#hist-091) |
| s78 | M4-e 第二十四件：u64 算術族 '+ - *' 放行（`compiler/src/h2m.no` 在既有 `uty` 分派… | [hist-092](nolang-selfhost-history.md#hist-092) |
| s79 | M4-e 第二十五件：u64 位運算／移位族 '& | ^ << >>' 放行（`compiler/src/h2m.no` 在既… | [hist-093](nolang-selfhost-history.md#hist-093) |
| s80 | M4-e 第二十六件：i64 '>>' 口徑裁定（'>>' 全族無條件重映射 OP-SHRU 恒發 lshr，鏡像 Go emi… | [hist-094](nolang-selfhost-history.md#hist-094) |
| s81 | M4-e 第二十七件：u64 前綴 `-x`／`~x` 放行（`compiler/src/h2m.no` 的 `h2m-lowe… | [hist-095](nolang-selfhost-history.md#hist-095) |
| s82 | M4 第二十八件：科學計數法字面量的 ILLEGAL 鏡像（`compiler/src/lx.no` 詞法檢測 + `compi… | [hist-096](nolang-selfhost-history.md#hist-096) |
| s83 | M4-e 第二十九件：u64 邏輯族 `&& ||` 放行（`compiler/src/h2m.no` u64 位運算臂撤 `i… | [hist-097](nolang-selfhost-history.md#hist-097) |
| s84 | M4-e 第三十件：前綴 `~` 與中綴綁定口徑複核＋哨兵重鑲（`compiler/src/ps.no` **實作零改**——§… | [hist-098](nolang-selfhost-history.md#hist-098) |
| s85 | M4-e 第三十一件：(MIN,-1) 護欄翼執行面實釘（h2m/cg **實作零改**——s75 自記「執行面留待專門件」之尾… | [hist-099](nolang-selfhost-history.md#hist-099) |
| s86 | M4-e 第三十二件：f64 主體 `~` 門禁裁定（§5.3.4.dn 關鍵點 3 頭號候選銷賬——Go 側非權威而是崩潰：運… | [hist-100](nolang-selfhost-history.md#hist-100) |
| s87 | M4-e 第三十三件：f64 `%` 放行（s71 算術族尾款——`compiler/src/h2m.no` 歸類區補 `OP-… | [hist-101](nolang-selfhost-history.md#hist-101) |
| s88 | M4-e 第三十四件：`!x` 值語義對齊 i1 低位列（`compiler/src/h2m.no` K-PREFIX `'!'… | [hist-102](nolang-selfhost-history.md#hist-102) |
| s89 | M4-e 第三十五件：非整型主体 `'!'` 門禁裁定紀實＋哨兵重鑲（`h2m.no` K-PREFIX `'!'` 臂三面實釘… | [hist-103](nolang-selfhost-history.md#hist-103) |
| s90 | M4-e 第三十六件：bool 字面量降级＋bool 型别码放行（`h2m.no` 補 K-BOOLEAN-LITERAL 降級… | [hist-104](nolang-selfhost-history.md#hist-104) |
| s91 | M4-e 第三十七件：char 字面量降级＋char 型别码放行（`h2m.no` 補 K-CHAR-LITERAL 降級臂（U… | [hist-105](nolang-selfhost-history.md#hist-105) |
| s92 | M4-e 第三十八件：默认参数调用点回填（`h2m.no` 簽名表補 fdef 預設式節點表＋調用臂尾部回填迴圈，鏡像 Go `… | [hist-106](nolang-selfhost-history.md#hist-106) |
| s93 | M4-e 第三十九件：語句位調用降級（結果丟棄）（`h2m.no` 的 K-EXPRESSION-STATEMENT 臂尾補「只… | [hist-107](nolang-selfhost-history.md#hist-107) |
| s94 | M4-e 第四十件：`?u64` option 三件套降級（簽名／nil 字面量／回值包裹）（`h2m.no` 新增 `h2m-… | [hist-108](nolang-selfhost-history.md#hist-108) |
| s95 | M4-e 第四十一件：`?i64` option 內層整型放寬（`h2m.no` 的 `h2m-tynode-code` K-N… | [hist-109](nolang-selfhost-history.md#hist-109) |
| s96 | M4-e 第四十二件：`?f64` option 內層載荷放寬（`h2m.no` 的 `h2m-tynode-code` K-N… | [hist-110](nolang-selfhost-history.md#hist-110) |
| s97 | M4-e 第四十三件：TY-OPT 控制流鋪槽（`h2m.no` 的 option 槽由直線式（mem==0）扩到控制流（mem… | [hist-111](nolang-selfhost-history.md#hist-111) |
| s98 | M4-e 第四十四件（cg 側 `OP-SHR` 清理，跨 M4-c 發射層）：cg `OP-SHR` ashr 死代碼清理（`… | [hist-112](nolang-selfhost-history.md#hist-112) |
| s99 | M4-e 第四十五件：struct 定義與欄位訪問（OP-STRUCT-MK/GET/SET 降級，`h2m.no` 三臂＋前掃… | [hist-113](nolang-selfhost-history.md#hist-113) |
| s99b | M4-e 第四十五件續：struct 作形參／返回值（型別名解析 + 签名透传）（2026-11-09 本輪） | [hist-114](nolang-selfhost-history.md#hist-114) |
| s99c | M4-e 第四十五件續：struct 跨基本塊槽（STALLOC/STSTORE/STLOAD）（2026-11-09 本輪） | [hist-115](nolang-selfhost-history.md#hist-115) |
| s99d | M4-e 第四十五件續：struct 跨函數調用（mem 模式，含控制流）（2026-11-09 本輪） | [hist-116](nolang-selfhost-history.md#hist-116) |
| s99e | M4-e 第四十五件續：結構體欄位型別擴充（str / f64 / 嵌套結構體）（2026-11-09 本輪） | [hist-117](nolang-selfhost-history.md#hist-117) |
| s99f | M4-e 第四十六件續：結構體欄位型別支援 []i64（vec 欄位）（2026-11-09 本輪） | [hist-118](nolang-selfhost-history.md#hist-118) |
| s99g | M4-e 第四十七件續：結構體 str 欄位 RC（取得所有權半邊）（2026-11-09 本輪） | [hist-119](nolang-selfhost-history.md#hist-119) |
| s99h | M4-e 第四十八件續：MK 欄位值 id 連續性假設（args 池方案，與 cg 協調）（2026-11-09 本輪） | [hist-120](nolang-selfhost-history.md#hist-120) |
| s99i | M4-e 第四十九件續：vec 欄位就地索引 `b.data[i]` / 本地 vec 變量（2026-11-09 本輪） | [hist-121](nolang-selfhost-history.md#hist-121) |
| s99j | M4-e 第五十件續：str 欄位 RC 的 scope-exit 釋放半邊（2026-11-09 本輪） | [hist-122](nolang-selfhost-history.md#hist-122) |
| s99k | M4-e 第五十一件續：控制流函數（mem==1）的 scope-exit 釋放（解除 s99j 的 `mem==0` 限制）（… | [hist-123](nolang-selfhost-history.md#hist-123) |
| s99l | M4-e 第五十二件續：純 str RC 的取得所有權站點（str 拼接 `'a' + 'b'` / `'a' - 'b'` ⇒… | [hist-124](nolang-selfhost-history.md#hist-124) |
| s99m | M4-e 第五十三件續：撤除 mem==1+含 OP-CALL 的整函數閘門（call 是借用；owner provenance… | [hist-125](nolang-selfhost-history.md#hist-125) |
| s99n | M4-e 第五十四件續：vec 的取得所有權站點 + scope-exit 釋放（切片字面量 ⇒ `OP-VECNEW`/`OP… | [hist-126](nolang-selfhost-history.md#hist-126) |

### 5.4 語義檢查（M3）

**目標**：復刻 37 個 `Validate*` 與型別推斷，使 `no vet` 的診斷集合一致

**關鍵復刻點**：

1. **診斷的三條通路**（一條規則要接三個地方，漏一個就會編輯器看得到`no build` 看不到或反之）：
   | 通路                                     | 入口                                                                                       |
   | -------------------------------------- | ---------------------------------------------------------------------------------------- |
   | `no build` / `no run` / `no test`（硬錯誤） | `checker.ValidateTypes` **加上** `src/build/transpiler.go` 的 `allValidateErrs` 明確列表        |
   | `no vet`（CLI）                          | `Transpiler.Compile` 先跑硬錯誤列表，再對**合併後**的程式跑 `checker.RunAllLints`（`SkipTypeChecks: true`） |
   | 編輯器                                    | `lsp/server.go` → `checker.RunAllLints` 對**原始未合併**的程式                                    |
2. **std 簽名表**：`src/checker/stdsig_gen.go`（**現況實測 4,461 行7 張表**：870 funcSigs / 2,371 methodSigs / 720 拍平 struct-fields / 1 alias / 105 struct-mod / 3 enum / 118 modules；舊文7,179 行859/1,983`embeddedStdSigVersion = 2`已過期，該版本常量在非測試 Go 碼不存在）**必須**搬進 `compiler/src/ck-sig.no`做法：寫一個一次性的 `compiler/tools/gen_ck_sig.py` 讀 `src/checker/stdsig_gen.go` 生成 `.no` 源碼，同步釘改用小表 **源檔 sha256（`CK-SIG-DIGEST`）****不要**在 `noc` 啟動時重新收集（那會讓每次啟動都變慢，且與 `no` 的時序不同）✅ 已落地（s9b，§5.3.4.an）：生成物現為惰性模組，尚無消費端，M3-c checker 接線後才生效**已接線（s13，§5.3.4.ar）**：`ck.no` 首族 `'X' is not defined` 已消費 ck-sig.no 的 bk/bv/bo 裸名門表＋mok 模組名（`CK-SIG-VERSION` 2→3）
3. **`#{buildin}` 樁的三條載入路徑**（**158 處**）：一個空的 `#{buildin}` 函式體是由 Go 內建表實作的**承諾**若任一路徑把它當真實函式生成，呼叫點就會綁到空符號 ⇒ **靜默錯值**（`f64.sqrt` 回堆疊垃圾`math.clamp` 回 0`os.get-env` 回 `''`）三條路徑與守衛：
   | 路徑                                                                           | 位置                                         | 守衛                                                                                       |
   | ---------------------------------------------------------------------------- | ------------------------------------------ | ---------------------------------------------------------------------------------------- |
   | std 自動載入                                                                     | `checker.loadStdModuleBodyForce`           | 跳過樁                                                                                      |
   | 剝除                                                                           | `stripBuiltinStubs`（`build/transpiler.go`） | 剝除樁                                                                                      |
   | **顯式 `# std/x` 導入**                                                          | `processUseAndMerge`                       | ⚠️ **曾漏掉**；修法是 `if fd.BuiltinStub { merged.BuiltinFuncNames[fd.Name] = true; continue }` |
   | **驗收**：`rc` **不能**偵測這個 bug（Nolang 測試 runner 斷言失敗仍 rc=0）⇒ **必須 hash stdout** |                                            |                                                                                          |
4. **診斷輸出的兩種形狀**（不要發明第三種）：
|  |  |  |
| --- | --- | --- |
   - 面向使用者：`<file>:<line>:<col>: [ERROR|WARNING|HINT] <source>: <message> [<code>]`
   - 中間編譯錯誤串：`<channel>: [<file>: ]line L, column C: <message> [<code>]`，多條以 `; ` 連接；`<channel>` ∈ `validation errors: ` / `parser errors: ` / `check error: `  
     ⚠️ **切分只能切後面跟著位置前綴的 `; `**——訊息文字本身可能含分號

**Oracle**：`no vet <file>`驗收 = 全語料**歸一化後**逐行一致（§7.3）


### 5.5 中端：HIR / MIR（M4）

**目標**：HIR 樹 + 67 個 MIR op + 降級規則

**M4 的範圍裁剪（關鍵決策）**：

| 子系統                                     | Go 側規模 | M4 是否必需          | 說明                                |
| --------------------------------------- | ------ | ---------------- | --------------------------------- |
| `hir2mir.go` 降級主體                       | 大      | ✅                | 語句/表達式 → MIR                      |
| `codegen.go` MIR→IR                     | 最大     | ✅                | 逐 op 發射 IR 文本                     |
| `builtin_call.go` / `builtins.go`       | 中      | ✅                | 內建函式降級                            |
| **`analysis.go` 所有權分析 + `insertDrops`** | 大      | ❌ **M4 用 RC 取代** | 見 §5.6                            |
| `alias_forward.go` 別名轉發優化               | 中      | ❌                | 純優化                               |
| `spawn_graph.go` / async                | 中      | ⚠️ M6 之後         | `noc` 自身不需要 async（除驅動層並行調用 clang） |
| `tier.go` 所有權層級推斷                       | 中      | ❌                | 報告用                               |
| `opt.go` MIR 優化                         | 中      | ❌                | 交給 LLVM `-O2`                     |

> **這一張表是本方案最大的槓桿**：它把 `src/mir` 的 43,177 LOC 中**約 40%** 從自舉必需降級為可選


### 5.6 代碼生成（M4）：RC 優先的堆策略

#### 5.6.1 為什麼用 RC 而不是精確所有權

Nolang 今日的堆管理是**編譯期精確所有權分析**：`insertDrops` 決定每個值的 drop 位置，`moveSrc`/`moveDst` 決定 move 的所有權轉移，四個述詞（`moveStructSharesHeap` / `moveStrSharesHeap` / `moveSliceSharesHeap` / `moveTransfersOwnership`）的**併集**決定來源是否仍擁有堆

這套機制的正確性極難達到，repo 的歷史就是一部又一次 double free的編年史（`txt` 佈局的 13 個站點`%vec` 元素寬度option 的 box投影與克隆別名轉發的順序……）**在自舉階段重寫它是最高風險的選擇**

**替代方案：引用計數（RC）**`no` 已經有完整的 RC 基礎設施（P4/P5 of the ownership model）：

```
%nolang_hdr = type { i64, i64 }   ; rc, flags;  data = base + 16
```

- `@nolang_rc_alloc(size)` — 分配 `size + 16`，寫頭，`rc = 1`
- `@nolang_rc_retain(p)` — `rc++`
- `@nolang_rc_release(p)` — `rc--`，到 0 時 `free(base)`
- `rc == 0` 是**借用哨兵**（FFI 指針字串常量`cap == 0` 的 `str→[]byte` 視圖），兩個 helper 對它**立即返回**

**RC 的發射規則（比所有權分析簡單得多）**：

| 事件                                                                            | 發射                                  |
| ----------------------------------------------------------------------------- | ----------------------------------- |
| 建立一個擁有堆的值（`str_concat` / `vec_new` / `map_put` / struct literal 含 owned leaf） | `rc_alloc`（rc=1）                    |
| `b = a`（值拷貝，兩邊都活）                                                             | `retain(a)`                         |
| 離開作用域（每個 owned 局部）                                                            | `release(v)`                        |
| 傳入函式參數                                                                        | 因為**參數是引用語義**，呼叫方保留所有權，**不 retain** |
| 存入容器 / 結構體欄位                                                                  | `retain`（容器成為第二個擁有者）                |
| 從容器/欄位取出                                                                      | `retain`                            |

**RC 的代價與接受理由**：

- ❌ **循環洩漏**：環永遠不會歸零→ **接受**：編譯器是短命進程，記憶體上界 = O(輸入大小 × 常數)
- ❌ **原子操作開銷**：`noc` 是單執行緒（除驅動層的 `co`），**用非原子計數**
- ❌ **retain/release 指令開銷**：比精確 drop 多，但 LLVM `-O2` 能消掉相當一部分
- ✅ **正確性論證是局部的**：每一處 retain/release 的正確性只依賴它自己的上下文，不需要全程序定點分析
- ✅ **不動 `noc` 自身的語義**：`noc` 源碼由 S0 編譯時，用的是 S0 的精確所有權；`noc` 產出的程式才用 RC**兩者互不干擾**

> ⚠️ **RC 的實作有一條必須遵守的鐵律**：**每個別名都必須攜帶自己的計數**漏一個 retain 是 **UAF**（不是洩漏）因此 M4 必須有 `check-rc-balance` 驗證器（沿 `handleAliasSet` 的同一套別名判定），並且**只檢查欠計數方向**——過計數是 §1.3.1 明確接受的洩漏，對它報錯會產生 false positive ⇒ 硬編譯失敗

#### 5.6.2 為什麼發射 LLVM IR 文本而不是 C / 機器碼

| 選項                     | 前端工作量                  | 需要新寫的 runtime                              | 跨平台     | 編譯速度 | 選擇           |
| ---------------------- | ---------------------- | ------------------------------------------ | ------- | ---- | ------------ |
| **LLVM IR 文本 → clang** | 中（照抄 `codegen.go` 的結構） | **0**（照抄既有 prelude）                        | ✅ clang | 中    | ✅ **DR-2**   |
| C 源碼 → cc              | 低（無 SSA/phi）           | **需要一整套 C runtime**（str/vec/map/option/RC） | ✅       | 慢    | ❌            |
| 自研機器碼 + 鏈接器（nocg/nold） | **極高**                 | 0                                          | ❌ 需三端口  | 快    | ❌ 另一份設計文檔的範圍 |

**LLVM IR 文本的關鍵優勢**：`src/mir/codegen.go` 裡的 runtime prelude 是**字串常量**（`windowsShimsConst``%task` preludeRC helper），可以**逐字節照抄**到 `compiler/src/cg-runtime.no`，不需要重新設計 ABI

⚠️ **照抄 IR 文本時的一條硬規則**：**Go raw string（反引號）內部不得出現反引號**若在 IR 註釋裡用反引號強調識別符號，會**終止 Go 字串字面量**，報錯是 Go 語法級的（`expected ';', found _truncate`），不是 IR 錯誤在 nolang 裡對應的規則同樣成立（`'...'` 是 str，\`\`\` 是原始字串）——**IR 註釋裡一律用普通雙引號引用識別符號**

#### 5.6.3 IR 生成的驗收

M4 的驗收**不能只靠程式跑得對**，因為：

- LLVM 的 UB 在 `-O0` 正確`-O2` 錯誤（佈局變化會把潛在的越界讀變成 UB）；
- 一個沉默的正確可能只是棧佈局的巧合

**四層驗收**：

1. **行為**：全語料 `(rc, sha256(stdout))` 與 golden 一致（L4）
2. **IR 形狀**：對**排序後**的 `.ll` 做 diff（宣告順序非確定，直接 diff 必有噪聲）要求關鍵函式（`@str_concat``@nolang_rc_*``@nolang_free`每個 `@__nolang_drop_*`）的**存在性**一致，而不是逐位元組一致
3. **`opt` 驗證**：對每個產出的 `.ll` 跑 `opt -passes=verify`，**0 失敗**⚠️ 驗證失敗時 `.ll` **不會被持久化**——必須用 `NOLANG_MIR_DUMP_LL=1`（該開關在驗證**之前**寫檔）才能看到出錯的 IR
4. **動態記憶體檢查（ASan）**：`clang -x ir -fsanitize=address x.ll` **默認不插樁**（ASan pass 只插樁帶 `sanitize_address` **函式屬性**的函式，而 clang 前端處理 `.ll` 輸入時不加該屬性）⇒ 只有 `malloc`/`free`/`memcpy` 等 libc 攔截器生效，裸 `load`/`store` 的 UAF **全部漏報****必須先跑 `scripts/asan_instrument.py <in.ll> <out.ll>` 補屬性**再交給 clang，且負向對照一律跑 `-O0`（`-O1/-O2` 會把常量構造整段折疊，漏 retain 也照樣通過）證據與最小反例見 §5.3.4.bm / §11 B12


### 5.7 驅動層（M5）

**目標**：`noc build/run/ast/vet/tokens`，含 workspace/package 解析`#` 導入模組合併調用 clang

| 子項               | 復刻點                                                                                                                                                          |
| ---------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| **workspace 查找** | 向上查找 `workspace.jsonc`（`pkg.FindWorkspaceRoot`）；找不到 ⇒ 相對路徑解析會錯成 `<root>/<絕對路徑>`（§2.1 實測）                                                                     |
| **`#` 導入**       | `# /path/module.symbol [alias]`，路徑**相對於 workspace 根**；`std/*` **自動載入**無需顯式導入；跨模組調用**必須** `ShortName.` 前綴                                                     |
| **模組合併**         | 同名常量**按名字去重取第一個**（`mergedGlobalConsts`）；這條規則曾導致第二個模組的函式被鎖在自己的常量之外                                                                                         |
| **target 解析**    | `parseTargetPlatform()`（`build/builder.go`）是唯一既有實作；**禁止** `runtime.GOOS`；**禁止**把平台常量寫在 package 級 `var`（會在驅動解析 `-target` 之前凍結成 HOST 的值）                       |
| **外部工具**         | `process.start-with-opts("clang", ["-x","ir","-O2","-o",out,ll], "", "", true)`；⚠️ Windows 上的 libc 差異（無 `realpath`/`utimensat`/`sync`/`lstat`，**無裸 `stat`**） |
| **快取**           | `src/cache`（106 LOC）：內容雜湊 + `stdsig` keyM5 可以先不做快取（每次都全量編譯），但**必須**保留 `stdsig` key 的語義，否則 §5.4 的簽名表會與 `no` 不同步                                              |

### 5.8 診斷模型（`diag.no`）

```no
diag {
    file str
    line i64
    col i64
    level i64; 0=HINT 1=WARNING 2=ERROR
    src str; "nolang-parser" / "nolang-lint" / ...
    msg str
    code str; 8 字元 base36 TraceID
}
```

⚠️ **TraceID 的來源**：`no` 的 TraceID 由 `scripts/stamp_traceid.sh` 在 `make` 時用 perl 把 `TraceID: "PLACEHOLDER"` 替換成隨機 8 字元 base36**`noc` 必須使用與 `no` 完全相同的 TraceID 表**（否則 L3 診斷差分全線不同）做法：把 `no` 的 TraceID 表**導出為一個 `.no` 常量表**（`compiler/src/diag-id.no`，由 `tools/gen_stdsig/` 一併生成）



## 6. 里程碑與進度

> 本節是**唯一**的實際進度來源：§0 是決策§5 是架構§7 是門禁**每完成一個里程碑就更新這裡的狀態與證據**（證據必須是可重跑命令 + 觀測值）

| 里程碑    | 範圍                                                                              | 狀態      | 證據（可重跑）                                                                                |
| ------ | ------------------------------------------------------------------------------- | ------- | -------------------------------------------------------------------------------------- |
| **M0** | 子項目骨架：`compiler/` 佈局`package.jsonc``main.no` 分派`util/sb.no``tools/shs-check.no``scripts/selfhost_diff.sh` | ✅ **完成** | `no run compiler/tools/shs-check.no compiler/` ⇒ **10 檔 / 0 違規 / OK**；`selfhost_diff.sh --self-test` ⇒ **無 FAIL** |
| **M1** | 詞法：`src/tok.no`（92 個 `TokenType`）+ `src/lx.no`（`scanToken()` 的忠實移植）              | ✅ **完成** | `no run compiler/tests/tok-test.no` ⇒ **62/62**；`lx-test.no` ⇒ **45/45**；L1 全語料 **675/675 SAME, 0 DIFF**（§7.1.1） |
| **M2** | 語法：71 個 AST 節點 + 復刻 `parser/dump.go` 的輸出格式                                     | ✅ **完成（2026-10-27，s8y `261ab91c`）** | **L2 已可執行**：`noc` 已實作 `ast` 子命令（`drv.cmd-ast`），`selfhost_diff.sh --self-test --levels L0,L2 --sut /tmp/noc-s0`（2026-10-11）⇒ **L0 4/4 SAMEL2 646/646 SAME0 DIFF**語料 `<unknown>` 0 行（71/71 節點全覆蓋）真實 noc↔oracle 逐位元組相同：**+1（独立 `AnnotationStatement{entries: N}` 節點增量，解锁 collection/*）0 回歸**——絕對數方法論敏感（parallelism × 逾時上限）：以 uniform 120s-alarm `-P 3` 同法量測 s31=137（AssignExpression）→s32=145（ReturnStatement）→s33=158（Annotation）→s34=159（UseStatement）→s35=202（ArrayLiteral 推論元素型別，**+43**，為 aes/zlib 等 `[N] = [int-literals]` 表檔解锁）→s36=203（self-dot `.field` 前綴 receiver，新匹配 `src/std/io.no`）→s37=204（独立 `AnnotationStatement{entries: N}` 節點——不可附著之語句級 `#{...}`，新匹配 `src/std/collection/stack.no`）→s38=213（**ForStatement bang/cond-loop 簇**——陳述位 `!! { }`（恆真無限）/`! { }`（恆假）/`(cond) { }`（前置條件），**+9**，新匹配 `src/std/bufio.no``collection/hash-set.no``collection/str-set.no``env.no``tests/dowhile.no``loop-test.no``split-loop.no``str-loop-assign.no``mem-safety/bug15-read-dowhile-copyfile.no`）→s39=222（**字面量型別推斷補齊**——`CharLiteral`→`char`十六進位 `0x/0X` `IntegerLiteral`→`byte`（十進位仍 i64），同時補 `ps-infer-type`（裸 RHS）與 `ps-elem-type-of`（陣列/切片首元素），**+9**，新匹配 `tests/char-*`（literal/new-method/new-syntax/old-syntax2/simple/step4/vet））→s40=253（**無值明示型別裸宣告 `name TYPE`**——陳述位 `result []byte`/`z [16]byte`/`x person`/`i8 i8` 此前被誤解析為 IndexExpression，**+31**，覆盖 crypto/archive 大量 `[]byte`/`[32]byte` 暫存宣告）→s41=262（**複合型別名**——`ps-parse-type` 補限定名 `a.b`（NamedType 續吃 `.IDENT`，對齊 Go stmt.go:1034）與巢狀元素 `[][]T`/`[N][]T`（SliceType/ArrayType 臂改為遞迴 ps-parse-type，元素 ∈ {IDENT,[,?}），同把 `ps-parse-typedecl-noval` 升級為通用 `ps-parse-typedecl`（新增 `= value` 分支），**+9**，新匹配 tls/tls-part3/http2/hpack/fs-error-{final,info}/fs-open-err/nested-vec-test/push-narrow）→s42=273（**無色 async 前綴運算子 `run`/`co`/`awy`**——`ps-parse-expr-prec` 缺此三前綴臂⇒`h = run f()` 的值被解析為空`f()` 漏成獨立 ExpressionStatement；補上後 `run e`→RunExpression{Call:e}`co e`→CoExpression{Call:e}`awy e`→AwaitExpression{Right:e}（三節點 dumper 早已支援纯 parser 缺口），**+11**，新匹配 async-{cancel,coop,rc,yield,handle-alias}/module-async/slot-rebind-unsafe/mem-safety/async-*）→s43=284（**區塊/程式尾註解 TrailingComments**——`ast.no` dumper 早已實作 OP-TRAILING（讀 ntrail/ct0/aux 印 `TrailingComments`＋每行 `//<text>`），唯 `ps.no` 的 `parse`（Program）與 `ps-parse-block`（BlockStatement）把 `}`/EOF 前的獨立尾註解群餵進 `ps-skip-trivia-doc` 後**丟棄**⇒語料中最後一條陳述之後`}`/EOF 之前的 standalone 註解從未進入 TrailingComments；新增三 helper（`ps-trail-region` 前瞻（不消費 token）判斷下一個非 trivia 是否 ∈ {RBRACE,EOF}`ps-collect-tail` 消費 NEWLINE/COMMENT 收集群——同條陳述行尾的首個行內註解仍走 set-cmt其餘全部入 trail`ps-attach-trailing` 走 aux-begin/aux-add/set-aux-counts(ntrail=len)），並接進 Program 與 BlockStatement 兩處**零回歸結構保證**：ntrail 預設 -1⇒renderer 跳過trail 空則不呼叫 attach⇒原匹配檔輸出位元組不變**+11**，新匹配 src/std/types.notests/{arr,duplicate,for2,i,str,range-test}.nomem-safety/{deep-free-nested-vec,deep-free-str,deep-free-struct-vec,minimal-str-map2}.no）→s44=283（**結構體欄位型別拓展 + 欄位尾註解跳過（ps-is-struct-def）**——裸結構定義 `name { field TYPE }` 之前仅在栏位 TYPE ∈ {IDENT, []IDENT, [INT]IDENT} 且无尾注时被识；限定名栏位 `conns [32]net.conn`（`]` 后 `net` 再 `.conn`）嵌套切片 `rows [][]str`栏位尾 `#{inline=…}` 注均使旧手筛扫描器回 0⇒整个结构退回 ExpressionStatement（而 ps-parse-struct-def 主体早已走 ps-parse-type（s41 已支援限定/嵌套）⇒**仅 gate 限**）修复：新增 ps-skip-type-idx（索引前视不消费 token）完整鏡像 ps-parse-type 四形（`a.b`/`?T`/`[]T`/`[N]T`元素递归∈{IDENT,[,?}）取代 gate 内的手写栏位型扫描；另新增 ps-skip-annot-idx（gate）/ps-skip-annot（body）跳过栏位尾 `#{...}`——`no ast`（无 -annotations）完全不渲染栏位注⇒跳过即可**零回归结构保证**：含限定/嵌套/注栏位的结构此前必已 NO（gate 拒→ExpressionStatement≠oracle StructDefinition），新能力只改善**+3**，新匹配 src/std/net/client.notests/field-{inline-annotation,tag}.no）→s45=284（**枚举/标签枚举定义 `name { red, green }` / `name { ok(v T), fail }`**——陈述位 IDENT+LBRACE 此前仅认 struct 形；Go parser.go:273 classifyBlock 把 blockEnum/blockTaggedEnum 与 blockStruct/blockInterface 分流（decl.go:749 parseEnumDefinitiondecl.go:1077 parseTaggedEnumDefinition），而 asp.no dumper（EnumDefinition=24/EnumValue=25/TaggedEnumDefinition=65/TaggedEnumVariant=66 + taggedEnumField HELPER 对）早已支援⇒纯 parser 缺口新增两函数：`ps-is-enum-def`（索引前视 gate，不消费 token）——成员 ∈ {IDENT/NIL 裸变体`名(字段…)` 括号载荷`名 = INT` 显式值`#{…}` 注NEWLINE/COMMA 分隔}，**保守分流**：括号+裸并存→2（标签）仅裸/显式→1（枚举）全括号无裸→0（与接口歧义）`) (` 返回组或 `t.` 限定→0（接口形）任何非预期 token→0——gate 拒者原本必走 ExpressionStatement≠oracle⇒结构上零回归；`ps-parse-enum-def`（body）——计数语义对齐 Go：显式 `V = INT`不推进 nextVal（decl.go:807–821）标签变体 index 逐变体+1；变体字段以 helper-begin/aux-add（name|type 成对）挂 taggedEnumField；Type kid 以首字段型别占位（Go 同口径 Fields[0].Type）⚠️ `#{…}` 变体注不渲染（默认无 -annotations）⇒跳过即可**+1**，新匹配 tests/chain-copy.no；t49-enum-defs fixture byte-identical⚠️ 语料其余 9 档首分歧即枚举（TaggedEnum 6+Enum 4+err.no 等）现结构已对，但随即在**下游 armBinding 裸 match desugar 主簇**再分歧（LetStatement 桶 107 档中 44 档为该簇）——该簇已确认为下一个最高价值增量⚠️ **方法学事故记录**：本增量中 t31-standalone-if 一度显示回归——隔离实验证明源于 `~/.cache/nolang/ast` 被并行会话（Go 侧 concurrent edits + bin/no 重建）污染的**非确定性构建**（同一 HEAD 源码两建不同行为），清缓存重建后 s44/s45f 行为一致arm 零回归；差分对照必须用**同一工具链代次**重建的新旧 noc⚠️ 其余 4 fixture（t37/t4/t7/t8）与 live oracle 的差异为 **noc-s0 时代既有**（fixture 门历史基线并非 live-oracle 对照），非本增量引入→s46=302（**明示 match 的 armBinding desugar 补齐**——三缺口：(a) err/nil 关键字臂（型样为裸关键字且紧接 `->`）→ 新 `ps-mk-it-let-arm` 建 `LetStatement{name:it, type:<变体>, value:subj, synthetic, armBinding:true}`（Go lowering.go buildItBindingForArm：被匹配型别未知时仅 err/nil臂带型别，ok/else 回落裸 synthetic——同文件 `ps-mk-it-let`；dumper 早已支持 armBinding 槽，纯 parser 缺口）；(b) 裸尾臂 `-> expr`＝else：peek 见 RARROW 直接视同 wildcard（不消费 token），其区块作前一 IfExpression 的 alternative，不再伪造 `subj == <nil>` 条件臂；(c) kvar 检测用 `ps-peek-at(p,1)==RARROW` 区分关键字臂与同名普通变量fixture `t50-match-arm-binding.no` 于晋级后 noc-s0 与 oracle 逐位元组相同**同代 A/B**（同一好代次工具链分别编译 HEAD ps.no＝ctl 与 s46 ps.no）：corpdiff(ctl→s46)＝ +20 档回归 0；**最终语料门禁** corpdiff(noc-s0[s45f]→noc-s46f)（live oracle 02:18 代）＝ **+19 档（match-*/option-*/vec-*/open-*/arr-* 等 armBinding 主簇）回归 0**283→302（旧基线 284→283 系 02:18 oracle 代对个别档预期漂移所致与本增量无关）；fixture 门 47/51（仅余既有 4 档 t37/t4/t7/t8）；单元 4 测试全 PASS；vet 错误集与 HEAD 完全同（仅行移 3309→3348）⚠️ **晋级阻塞——外部工具链回归**：当代 Go 源码（deac8377 已提交＋并行会话未提交 WIP）编译与 noc-r1/r2/r3 时代逐位元组相同的 HEAD ps.no，产出的 noc 在 t31-standalone-if 与 tests/mkdtemp-debug.no 丢失 standalone-if 链的 inline else（`BlockStatement{inline:true}` 消失，签名一致；284→283）；三代工具链 parse ps.no 自身 AST 逐位元组一致⇒纯 lowering/codegen静默误编译；且昨日 20:12 的好状态只存在于未提交WIP（fd3f2931 提交信息描述的 parser 工作并未含 Go 文件入仓），不可复现⚠️ **工具链事故升级与解法（s46 期间）**：主树当代 Go（deac8377+未提交 WIPbin/no@02:18）以cache-off编译 HEAD ps.no 仍丢失 standalone-if inline else（t31+mkdtemp 同签名）——属当代 lowering/codegen 真回归待 Go 侧修复；但 **纯 346d69ae（v0.4.4）与纯 c872721a 两代工具链 cache-off 均 GOOD**⇒破坏面锁定在 deac8377 及其后 WIP 区间处置：晋级二进制改用 **git 钉住的纯 v44 工具链 + NOLANG_AST_CACHE_OFF=1 构建**（/tmp/noc-s0＝noc-s46fsha 51de820a），旧基线存 /tmp/noc-s0-s45.bak⚠️ **二分期中踩到的缓存新坑**：ASTVersion 只在 commit 时 bump，相邻两代未 bump 的 WIP 共享同 key（content, ASTVersion, StdSigKey）⇒cache-on 的文件级二分结果全是假象（本会话曾被 b3GOOD误导数轮）；**任何差分/二分实验必须 NOLANG_AST_CACHE_OFF=1 或隔离 HOME**（该开关只保 user-module AST 盘缓存层））→s47=308（**后辍圆括号 range 切片 `f(a..b)`/`f(a..b]`**——语料 7 个 SIGBUS 档的元凶：Go expr.go LPAREN 臂有 isRange 探视（`(` 后跟 ELLIPSIS或 INT/IDENT 紧接 ELLIPSIS ⇒ parseSliceExpression，leftInc=false`]` 闭合 rightInc=true；否则普通 CALL），而 ps.no 后辍链把 LPAREN 一律当 CallExpression——`a(1..4]` 落入 call 参数循环的防呆步进＋外层 pgo 重循环⇒死循环/SIGBUS新增偏移 1/2 token 探视分支（鏡像 Go saveState 探视）；并补 LBRACKET 臂两处 en 条件缺 `!= RPAREN`（Go 双闭合）fixture `t51-range-call.no` 与 oracle 逐位元组相同门禁：fixture 48/52（仅余既有 t37/t4/t7/t8）；单元 util/tok/lx/ast 4/4 PASS；vet 错误集与基线完全同集（行号全 +40 位移）；语料门 corpdiff(noc-s0[s46]→noc-s47)＝ **+6 档0 回归**（arr/str/txt/vec-sliceslice-open-inclusivemem-safety/reverse-slice-clone 六个原 BUS 档全匹配）302→308⚠️ **方法学坑——超时误报第三机制**：首跑 -P 4/30s 并发扫描把 sha256/yaml 报成新增 SUT-FAIL 回归——实因该两档 noc 解析耗时 ~15-25s 处于临界，并发负载压爆 alarm；串行 -P 2/90s 复测 s0/s47 行为完全一致⇒**语料扫描须 -P ≤2 + alarm ≥90s**，否则慢档被误判回归（与缓存假象跨代误编并列第三独立机制）晋级同 s46：git 钉纯 v44 工具链 + NOLANG_AST_CACHE_OFF=1 构建，/tmp/noc-s0＝noc-s47sha1 fc0216b4，旧基线存 /tmp/noc-s0-s46.bak；余 SUT-FAIL 9 档（aes-cbc/net/fmt-heuristic/fn-type-{result,return}/map-key-leak/str-order 挂死tls SEGVhttps-server BUS——皆 noc-s0 时代既有，非本增量引入））→s48=370（**陈述位 `{ … }` 区块：BlockStatement wrapper + 裸 match desugar**——首分歧调查最大桶：抽样 200 档中 ≈48 档卡 `BlockStatement{}` wrapper 缺失≈22 档卡裸 match 合成 `IntegerLiteral{value:1}`此前 `ps-parse-stmt` 无 LBRACE 臂⇒防呆步进吃掉 `{`语句外泄一层；裸 match `{ cond -> body … -> else }` 完全未实现新增 `ps-parse-brace-stmt`（鏡像 Go stmt.go:402 saveState/restoreState：`ps-bm-scan` 探深度 0 `->`（排除 `{ IDENT : {` 结构化形）⇒先试 `ps-parse-bare-match`失败还 p.pos 回落普通 `ps-parse-block`+消费 `}`）；`ps-parse-bare-match` 鏡像 match.go:134 三形臂体（`{…}` 区块（先试嵌套裸 match）NEWLINE 块形（statements 至 isArmStart/`}`，inline:true）同行单语句）+ lowering.go:1727 buildBareMatchDesugar 两装配路：全臂非 wildcard 且 n>1⇒fast path `IfExpression{IntegerLiteral{1}(合成 ps-mk-true), Block{各臂兄弟 ExpressionStatement{IfExpression}}}`，否则倒序 elif 链（尾 wildcard `-> body`＝`IfExpression{IntegerLiteral 1, body}`）；中途 wildcard／臂首 `#{`／`ok->` 保守 bail 还原**⚠️ match 非排他/有状态守卫三新坑**：(1) wildcard 臂消费箭头后重评 `ps-peek!=RARROW` 因状态已变而误 fail⇒`ad` 快照旗标；(2) 倒序链 `w==1&&res>0→bail` 被本臂刚建的 res 再触发⇒`hdw` 快照；(3) 嵌套裸 match 尝试失败时 p.pos 已越过 `{`回退路再 bump⇒双消费⇒`j <- [0..N): {` 被吞成 SliceLiteral 整档挂死（http/server 180s rc=142）⇒尝试前 `nsave=p.pos`失败还原门禁：fixture 49/53（仅余既有 t37/t4/t7/t8）单元 4/4 PASS（⚠️ 当代 oracle 新增命名规范检查拒 `_test.no` 下划线路径⇒复制到 tmp/zz-s48gate/*-test.no 运行）vet 10 既有 ERROR 集不变；语料门（-P 2/90s 全 647 档）＝DIFF 330→268**新增匹配 62 档0 回归**（SUT-FAIL 集与 s47 完全同 9 档；http/server 由挂死转 rc=0 且与 oracle 差异行数 6435→1394 / 3089→433，仍属既有 DIFF 档）晋级：纯 v44 工具链 cache-off，/tmp/noc-s0＝noc-s48 sha1 c53a5641，旧基线存 /tmp/noc-s0-s47.bak）→s49=381（**语句位 `*`/`**` 速写 + `#N` 标签循环**——s48 后首分歧调查最大可解桶：oracle `BlockStatement{}`/`BreakStatement` 侧 ≈48 档中相分成两簇，其中 index-out desugar 簇（≈39 档，Go lowering.go maybeIndexOutAssign）需 sem 函数作域型别表（FuncVarType/idxLocalTypes）+ bounds.go 可证明界内豁免（inBoundsIdx）才可逐位元组复现，超出 parse-local 范畴留待后续；本增量取 `*`→break／`**`→continue 速写簇：Go parseStatement 对语句起始 MUL 走 parseStarBreakOrExpr（stmt.go:552/2913，peek(1) ∈ {NEWLINE,EOF,SEMI,RBRACE,LABEL,IDENT} 才成立可跟 `#N`/IDENT 标签）STAR_STAR 走 parseStarStarContinue（stmt.go:558/2937，无閘门）；ps.no 陈述位无 MUL/STAR_STAR 臂⇒`cond -> *` 被防呆拆成 `InfixExpression{op:*}[<nil>,next]`（http.no 首分歧即此）；新增 ps-parse-star-break/ps-parse-star-star-cont/ps-star-label/ps-mk-break-cont 四函数+两 dispatch 臂；另补 `#N` 标签前缀臂（parseLabeledStatement 保守版：消费 LABEL 后递回 ps-parse-stmt，若得 ForStatement 则改写 slot0 label）⚠️ 多返回值坑：`(label, kind)` 裸组尾式非法语法`x,y = f()` 解构仅适用已命名结果惯用法——改用 `[]str` out 参数传 label/kindfixture `t53-star-break.no`（裸 match 臂体 `*`/`**``{ }` 内裸 `*``* #1`/`** #1` 标签standalone-if 链）与 oracle 逐位元组相同门禁：fixture 50/54（仅余既有 t37/t4/t7/t8）单元 4/4vet 10 既有；语料门（-P 2/90s 全 647）＝DIFF 268→258**新增匹配 11 档0 回归**（tests/https-server.no 由 SUT-FAIL rc=138 SIGBUS 转 rc=0 DIFF属改善；http.no 与 oracle 差异 1394→185 行）晋级：/tmp/noc-s0＝noc-s49 sha1 bb07e0ed，旧基线存 /tmp/noc-s0-s48.bak）→s50=383（**区块内换行后 `-> else` 续接（standalone-if else-attach）+ 工具链纪律再确认**——oracle 当日三代重建（08:40→09:56→10:30），10:30 代把 wrapStandaloneChainDepth 定为递归形（stmt.go:1768 注释引 str.replace-n 事故）后， promoted noc-s49（当时误用主树 bin/no@08:40编译，违反 s46 钉死纪律）静默丢失链式 `a -> b -> f` 最内层 consequence 而被漂移照出；本增量起一切 noc 构建一律改用 /tmp/nolang-v44 自带 `./bin/no`（纯 v0.4.4 钉死 + cache-off）新特性：复刻 Go parseBlockStatement 迴圈开头 stmt.go:2168–2186——区块内上一条 standalone-if（RTStandaloneAlternative==nil）后换行的 `-> body` 挂为其 Alternative；实现弃用建节点后原地覆写 kids方案（ast.no kid-set），改在 ps-mk-standalone-if 组装前前探：跳 NEWLINE/SEMICOLON 后恰为 `->` 即就地吃掉并把 body 写进 alt 槽（节点一次成型零覆写）；psst 加 inBlk/inMatch 上下文位：program 顶层不挂（t31 系顶层 `d -> e -> f`+`-> g` 分离形）臂解析中抑制（裸 match/match 自行消化 wildcard 臂），ps-parse-block 进入时 inMatch 清零（臂 body `{ }` 内续接合法）fixture t54-newline-else.no（j1 形/块形 else/（A）wildcard 三连挂/顶层不挂）与 oracle 逐位元组相同门禁：fixture 51/55（仅余既有 t37/t4/t7/t8）单元 util/tok/lx/ast 4/4vet 10 既有 ERROR语料门（-P 2/90s 全 647，oracle 10:30 代）＝SAME 383 / DIFF 256 / SUT-FAIL 8（全 rc=142 慢档与 s49 同集）；vs s49 名单：新增 tests/{float-ne-nan,set}.no丢 0 档（漂移日净匹配受 oracle 三代重建主导，attach 本身解锁的是语料内裸 match 回退区块形如 json.no 内层块）晋级：/tmp/noc-s0＝noc-s50g sha1 c766715f，旧基线存 /tmp/noc-s0-s49.bak⚠️ **事故记录（归因错误）**：s50 期间一度把链式丢 consequence 误判为 ast.no 新增 kid-set（i64 vec 字段元素写入）污染全模组 codegen——单变量实验 s50e 因同时混入了错误工具链（主树 bin/no）构建而给出假象；真因＝工具链代次误用，kid-set 无罪（后因设计更优而保留弃用）差分对照一律同工具链代次重建；晋级前必须用 v44 `./bin/no` 重建并跑 fixture 门新基线首分歧分桶（256 档）：ORACLE+ LetStatement 104／BlockStatement 48（index-out 簇 ≈39 + 裸 match mid-wildcard bail 簇如 t54 旧 g/h 形）／FunctionDefinition 16／NOC+ ExpressionStatement 11）→s51=413（**同檔裸名呼叫之 parse 期回傳型別推斷**——s50 後最大桶：256 檔首分歧 LetStatement 家族 132（裸 63＋nullable 34＋合成 35），其中 44 檔直接分歧於 `value: CallExpression` 的型別蓋印復刻 Go parseLetStatement 的 CallExpression 推斷分支（stmt.go:1502–1533）＋ type.go 的 returnTypeFromCallExpr／filterInferableType／markInferred：RHS 為 `CallExpression{fn: 裸 Identifier}` 且簽名表有單值回傳 ⇒ 過濾（`?T` 恆留；排除精確 i64/i32/i16/i8/u64/u32/u16/u8/f64/f32/bool/byte/char/fd；含 `|` 排除——union 排除本增量未實作，風險已註於碼）再走三閘門：未宣告→蓋 Type＋setVarType；已宣告且回傳 `?T`→僅 setVarType 不蓋 Type；已宣告非 option 且既有 varType ∈ {'', 'i64'}→蓋 Type順序註冊（ps-parse-func 於 body 解析完後僅 outs.len()==1 才登記 sigN/sigP）⇒前向引用與遞迴不推斷（oracle 探針 inf2/inf3 釘死）；方法定義不進裸名表；形參/回傳 varType 註冊提前至 body 前（mirror decl.go:1756）psst 增 12 欄（fn/lastTp/sigN/sigP/dclF/dclV/gclN/fvF/fvV/fvT/gvN/gvT）實現 FuncVarType（fn→全域 fallback）與 IsFuncDeclared（tracked 函式僅查 pair）**克隆方案＝token 位置重入**：簽名存回傳型別起始 token 下標（ps-parse-param 捕 p.lastTp），使用處跳 p.pos 過去重跑 ps-parse-type 生成新節點（零既有節點突變）回pos；ps-mark-inferred 逐 kind 遞迴寫 'true'（NULLABLE 只蓋子節點——dumper 標頭不印 inferred）；被拒克隆成無 kid 引用孤兒⇒零回歸ps-parse-stmt 六明示型別分支＋typedecl 兩臂補 ps-reg-let 登記（復刻 Go parseLet 尾部 DeclaredVars+SetFuncDeclared）fixture t55-call-infer.no（首個 `?str` 蓋印／重指派抑制／i64 過濾排除／`[]str` SliceType 推斷／字面量恆蓋／後定義函式不推斷）與 oracle 逐位元組相同門禁：fixture 52/56（僅余既有 t37/t4/t7/t8）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR 集不變；語料門（-P 2/90s 全 647）＝**SAME 384→413（+29）0 回歸**（SUT-FAIL 8 檔 rc=142 與基線同集慢檔），新匹配 x25519-* 全系列mem-safety/struct-* 簇move/slice/view 諸檔；args.no 差異行數 103→91（剩餘皆 lowering D6 `?char`/`?i64` 合成偽影，超出 parse-local 範疇）⚠️ oracle 當日 12:26 因平行會話remove explicit main重構重建，基線探針全組復核 SAME 後才动工晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s51 sha1 33fd562b，舊基線存 /tmp/noc-s0-s50.bak）→s52=417（**前置 `#{buildin}`/`#{intrinsic}` 註解標記 ⇒ 節點旗標**——s51 後 226 檔首分歧重分桶：LetStatement 79（it-let 束縛 20／D6 option-index 23／CallExpression 残留 10 皆 lowering 产物）BlockStatement 48（index-out 簇）**builtinStub 10 檔**為最大單標記 parse-local 簇語料 17 檔 152 處 `#{buildin}`（裸形＋`#{buildin, intrinsic}` 組合形）`#{intrinsic}`（含 `#{win-amd64, …, intrinsic}` 平台組合形）鏡像 Go attachAnnotations（annotation.go:349–378）：FunctionDefinition 上 'intrinsic'⇒Intrinsic（slot5 'true'）'buildin'⇒BuiltinStub（slot6）＋可選 Value⇒BuiltinName（slot7，語料暫無 `=NAME` 形預留）；TaggedEnumDefinition 上 'buildin'⇒Builtin（slot1，global.no option 即此）槽序由 dump.go:272–279 渲染欄序列導出（name0 colonSyntax1 methodDef2 skipNamingCheck3 overflow4 builtinStub5 builtinName6 builtinGroup7；`#{intrinsic}` 已於 2026-10-22 從 Go 側移除，原 intrinsic5 槽消失其後各槽（builtinStub/builtinName/builtinGroup）整體前移一格）——dumper（asp.no strs 表）早已就緒⇒纯 ps.no 增量（新 helper ps-apply-builtin＋註解迴圈收集 bs/intr/bn＋尾端套用一點）；非函式/非列舉目標忽略旗標（`#{buildin} e = 1` 探針釘死）不可附著形仍走獨立 AnnotationStatement（Go 同口徑）多載繼承（後續同名定义 BuiltinGroup）與尾隨同行形語料暫無未實装fixture t56-buildin-annot.no 與 oracle 逐位元組相同門禁：fixture 53/57（僅余既有 t37/t4/t7/t8）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR 集不變；語料門（-P 2/90s 全 647）＝**SAME 413→417（+4）0 回歸**（SUT-FAIL 8 檔同集），新匹配 global/os/bool/net/unix；async.no 殘差 5 行為 `*i8` PointerType 參數（新缺口）time/fs/process/number 仍卡下游簇⚠️ oracle 當日多次重建（12:26→13:24→13:51），掃描後對新 oracle 複驗解鎖檔＋全探針 SAME晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s52 sha1 b71b1210，舊基線存 /tmp/noc-s0-s51.bak）→s53=423（**頂層型別別名——union / 單一 / 函式型別三形**——s52 後重分桶選 TypeAlias 簇：`float = i8|f64|…` 系首分歧 Go 為 `TypeAlias{…Union…}` 而 noc 拆成 LetStatement+InfixExpression復刻 Go stmt.go:151-170 分派序（isFnDef→isFnTypeAlias→looksLikeEqAlias→let）：type.go:554 looksLikeEqualsTypeAlias（IDENT+OR→scanIsUnionTypeAlias 深度 0 掃描（NEWLINE/EOF/;/閉合符→真；含 QUESTION 在內二元運算子→假；LPAREN 內容限 {IDENT,IN,RPAREN}）；IDENT+陳述邊界→內建 16 型名或 **typeAliasNames 註冊表**；`[]T`/`[N]T`/`?T` 形）type.go:688 parseTypeAlias（`|` 平鋪收集成 UnionType{types:N}）type.go:406/433/512 fn 別名形（首 `(...)` 後須陳述邊界或第二 `(...)`）**三項 ps.no 機械發現**：（a）kvc 計數頭部（`types:`/`params:`/`results:`）由 dumper 讀**字符串槽**渲染子節點遍歷讀 c 槽——builder 須 set-slot(.to-str()) 與 set-count 兩設（沿 CallExpression 既有範式）；（b）同塊多臂 match 中**裸 `->` 尾臂會被當尾隨無條件陳述執行**覆寫 idx——別名分派全臂加 `aliased == 0 &&` 守衛無裸臂；（c）Go fn 型別參數規則：`(...)` 內單 IDENT 為**無名具型參數** `Parameter{name: , type: NamedType}`（不同於 FD 形參）——新 helper ps-parse-ftype-param；且結果組換行探測須 `sp = p.pos` 保存未命中回滾，否則吃掉終結 NEWLINE 使下行文註錯掛為上陳述 Commentpsst 增 `alN []str` 註冊表⚠️ 記錄偏離：別名閘門用 `p.fn == ''`（僅頂層）替代 Go 的 saveState 試解析——語料函式體内 `x = (expr)` 形皆被 Go 內容掃描否決，頂層閘門安全fixture t57-type-alias.no（union/單一/註冊表引用/cb0 空參/fn 雙組/負形 `or-value = 1 | 2``x = (or-value)`）與 oracle 逐位元組相同門禁：fixture 54/58（僅余既有 t37/t4/t7/t8）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR語料門（-P 2/90s 全 647）＝**SAME 417→423（+6）0 回歸**（SUT-FAIL 8→6 恰為 fn-type-result/return 轉 SAME 脫離慢檔集），新匹配 src/std/{float,num}.notests/{fn-type-params,fn-type-result,fn-type-return,named-fn-type}.no；int.no 殘差 8 行=`?int` NullableType 推斷 let 形（新簇出列）⚠️ /tmp/nolang-v44 被 macOS /tmp 清理蒸發，重建：git clone + checkout v0.4.4 + make no晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s53 sha1 86907d51，舊基線存 /tmp/noc-s0-s52.bak）→s54=427（**D6 有號整數算術 option 推斷——inferOptionArith**——s53 後 218 DIFF 重分桶：LetStatement 86／BlockStatement 49，選中`type: ?i64/?int, value: InfixExpression`簇 16 檔（std 8＋tests 8）復刻 lowering.go:493 inferOptionArith（parse 完成後 walk 逐 LetStatement）：無明示型別非合成值剝括號後為 op ∈ {+ - * / %} 的 InfixExpression 且兩側皆靜態可知有號整數（IntegerLiteral→i64；Identifier→FuncVarType→lowerSignedIntName 僅收 {int,i8,i16,i32,i64}限定名取最後 '.' 段剝前導 *；self/`.`→接收者型別；巢狀算術遞迴取較寬者平手取左）⇒就地合成 NullableType{NamedType{base}}（dumper 對 NullableType 頭不印 inferred）＋setVarType(name,'?base')D1：`#{overflow=...}` 不豁免（d6f/sha3/time 探針釘死仍蓋印）ps.no 增量：五 helper（ps-unwrap-grouped／ps-is-arith-op／ps-lower-signed-int-name／ps-signed-int-operand／ps-mk-opt-arith-type）＋ps-parse-let 尾一鉤點＋ps-parse-method-func 預登記 self=接收者型別（鏡像 lowerSelfType 讀 Results[0]——裸 `.` noc 渲為 Identifier{self} 需在 body 前可查）⚠️ 偏離：單趟查表 vs parse 完後 walk——前向引用運算元不蓋印（語料未見）**閘門教訓（首掃曾丟 3 檔回歸）**：captureTargetAllowsOption 不是查 varType 空即放行！Go 以 declaredLocals（walk 序出現名單：函式作用域每次進入 FunctionDefinition 重置形參先入帳字面量 let 只入名單不入型別表）＋localDeclaredType（**刻意不做全域回退**，lowering.go:3377 事故註釋：他函式 `c i64` 參數污染）雙表判定——本作用域已出現且型別表查無 entry也拒，保護 `r = 0`→`r = 10/3` 重指派形與純量出參；新增 ps-walk-declared／ps-local-type＋psst.dclT（僅頂層名單）重造閘門後 net/ipsha256-simplifiednumber-div-mod-clamp 回 SAME⚠️ 誤編譯事故：臂內寫 `-> { r = 'int'; return }`——`;` 是行註解吞掉 ` return }`括號失衡使後續整檔併入前函式，報錯 `EmitLLVM: unknown callee ps-parse-if in func ps-parse-stmt` 距真因極遠；改互斥條件單表達式形fixture t58-d6-arith-option.no（正形：函式參數／剝括號／巢狀／方法 `.`；負形：u8純字面量變數運算元明示純量重指派出參union 別名接收者D1 overflow 仍蓋先字面量 let 後重指派拒蓋）與 oracle 逐位元組相同門禁：fixture 58/59（僅余既有 t7-group-nil-float）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR（無一落於新碼區）語料門（-P 2/90s 全 647）＝**SAME 423→427（+4）0 回歸**（SUT-FAIL 6 檔 rc=142 同集），新匹配 src/std/{int,net/hpack}.notests/{1-test,basic}.no；簇內其余 12 檔殘差屬 D7 安全索引 `?char`／armBinding 型別／Comment 附著等其他簇⚠️ oracle 當日漂移 15:02→16:16，晉級後對新 oracle 復核 25 探針＋抽樣 40 原 SAME 檔全 SAME晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s54 sha1 dedb47ef，舊基線存 /tmp/noc-s0-s53.bak）→s55=441（**armBinding it 合成綁定型別蓋印——buildItBindingForArm**——s54 後 214 DIFF 重分桶選中`LetStatement{name: it, type: T, …, armBinding: true}`it-let 簇 21 檔復刻 lowering.go:2809 buildItBindingForArm ＋ per-arm 補集表 :2176–2235：主題靜態可知 `?T` ⇒ err 臂→errnil 臂→nilok 臂→Twildcard 臂取補集（全列 ok/err/nil ⇒ Go skipItBinding 死臂**不建任何綁定**；列 ok+nil→err列 ok+err→nil僅列 ok→`err | nil`未列 ok→T）；型別未知（t==''）維持 s46 兼容形——僅 err/nil 關鍵字臂帶變體名ok/wildcard 落回裸 shared 綁定ps.no 三處增量：（a）`ps-mk-it-let-arm` 泛化為 `ps-mk-it-let-t(t, subj, bt, bname)`（bt 非空⇒NamedType{bt}+s1 synthetic+s2 armBinding；bt 空⇒同 ps-mk-it-let 裸形）；（b）`ps-match-listed` 深度追蹤 token 預掃（不消費不建節點）收集緊接 `->` 的 ok/err/nil 關鍵字臂名單，鏡像 Go parse 後 hasExplicitOk/Err/Nil（嵌套 {…}/(…)/[…] 增深度防内層臂污染補集判定）；（c）ps-parse-match 接線——listed 預掃`ok` 關鍵字臂 kvar 識別bt 計算dead 旗標（全列跳過整條 it 綁定）it varType 逐臂登記與還原（鏡像 collectVarTypesFromBody 作用域掃描，保巢狀 match 内層 it 不污染外層——match-it-type-scope 回归守）⚠️ 偏離：`Program{warnings:N}`（死臂 unreachable 警告計數）與未知型別主題 wildcard 裸綁定 vs 無綁定之別屬警告計數／下游簇，本增量未觸及（探針 e55a 剔除此二形後與 oracle 逐位元組相同）fixture t59-arm-binding.no（n ?i64：err/nil/wildcardok/wildcard僅 err/僅 nil/純 wildcard；m ?str：ok/nil/wildcard 補集 err；巢狀 match 作用域還原）與 oracle 逐位元組相同門禁：fixture 59/60（僅余既有 t7-group-nil-float）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR（無一落於新碼區）語料門（-P 2/90s 全 647）＝**SAME 427→441（+14）0 回歸**（SUT-FAIL 6 檔 rc=142 同集ORB-FAIL 0），新匹配 tests/{fs-error-complete,fs-error-simple,minimal-it,minimal-it2,opt-match-all,opt-match2,opt-match3,option-nil-predeclare,self-write-str,struct-field-leaf-clone,test-div-mod-option}.nomem-safety/{option-cmp2,option-match-basic,option-match-direct}.no；簇內其余 7 檔（match-it-type-scope/opt-box-drop/option-capture/tagged-enum/test-div-zero/str-field-set-clone）殘差屬複合指派／enum 載荷析構／D7 安全索引等其他簇⚠️ oracle 當日漂移 16:16→17:09，首掃 LOST=0 已對新 oracle 復核成立，晉級後復驗 14 新檔＋抽樣 39 原 SAME 檔全 SAME晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s55 sha1 054f3851，舊基線存 /tmp/noc-s0-s54.bak）→s56=445（**W_SEMI_EAT 行尾分號註釋計數——Program{warnings:N}**——s55 後 200 DIFF 首分歧分桶：LetStatement 62／BlockStatement 54／Program 9，選中 warnings 桶：4 檔唯一差異即 `Program{}` vs `Program{warnings:N}` 頭行復刻 Go buffer.go::warnSemiSwallow 啟發式（advanceCollect 對每個符合的 COMMENT token 發一條 SeverityWarning，parser.go::Warnings 將全部 warning 匯總進 Program.warnings）：① Marker == ';'（單分號行註釋；`;;`/`;;block` 系永不警告）② 註釋文字含 `{` 或 `}` ③ 前一非 COMMENT token 為同一行代碼 token（行尾而非行首）啟發式純詞法 ⇒ ps.no 以 `ps-semi-eat-count` 對 toks 前向預掃（last 指針跟蹤前一非註釋 token），`parse` 寫 Program 槽前疊加進 p.warn 總和——Go 的 warnedSemiEat[idx] 回溯去重在預掃下天然無需探針 tmp/p1-p3 釘死：`;;` 行首/同行→0同一行兩組大括號→僅 1（同屬一條 COMMENT token）rc4/move-eligibility-improved/range 三檔首行也是 warnings，但 noc 過度計數的根因是 `[1,2,3]:` 陣列字面量被誤析為 RangeExpression 的 body 大 diff（他桶）fixture t60-semi-eat.no（正形三行含括號／負形行首 `;{}``// {}``;; {}`無括號 `;`／同行雙括號串）與 oracle 逐位元組相同門禁：fixture 60/61（僅余既有 t7-group-nil-float）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR語料門（-P 2/90s 全 647）＝**SAME 441→445（+4）0 回歸**（SUT-FAIL 6 檔 rc=142 同集ORB-FAIL 0），新匹配 tests/{map-to-str,struct-to-str,scratch-fe,print-eprint-to-str}.no⚠️ oracle 當日漂移 17:09→18:16，首掃 LOST=0 對新 oracle 復核成立，晉級後復驗 4 新檔＋探針＋抽樣 40 原 SAME 檔全 SAME晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s56（構建 sha1 ceaf5862，晉級 codesign 後 1e872f5d），舊基線存 /tmp/noc-s0-s55.bak）→s57=448（**for 族語法補齊：range-for 匿名切片字面量源 + 計數循環雙形**——s56 後 196 DIFF 首分歧分桶：LetStatement 62／BlockStatement 54／ForStatement 6／Program 5，選 for 兩簇：（a）range 源 `i <- [1,2,3]:` 被 ps-for-source 一律當 RangeExpression 誤析（s56 副發現：rc4/move-elg/range 三檔过度 warnings 之真因即此）语料切片字面量源 4 檔；（b）計數循環 `N * { }`／`{ } * N` 完全缺臂（for3.no 前置形 8 行差）**鏡像 Go parseForRange LBRACKET 分類**（stmt.go:2582）：saveState→跳 `[`→peek ELLIPSIS 先行⇒kind1；否则 parseExpression(LOWEST) 後 ELLIPSIS⇒kind1（[a..b]/[a..]）COMMA|RBRACKET⇒kind2（匿名切片字面量 [a,b]/[a]）；restoreState；kind2 整段交 ps-parse-expr 之 LBRACKET 前綴臂建 SliceLiteral 填 IterationExpr.RangeExpr(kid1)（非 range 非切片之 kind0⇒保持舊無分類行為，Go saveError 形無以復現）分類期投機 parseExpression 所建節點不被任何 kid 引用即孤兒（s40/s51 先例）⇒零回歸**計數循環雙門+雙 builder**：s57-count-prefix-p 鏡像 isCountLoopPrefix（k=1 用 peekTokenk≥2 用 look(k-2)；`*` 後必緊接 `{` 与乘法區分）於陳述分派 INT/SUB 臂前；s57-count-blockfirst-p 鏡像 isCountedLoopBlockFirst（平衡大括號掃描+`#{` 群組跳過匹配 `}` 後 MUL [SUB] INT 且 INT 後必為 NEWLINE/EOF/SEMI/RBRACE 語句結束以免 `} * n` 乘法歧義）於 ps-parse-brace-stmt 入口優於裸 match/普通區塊；二者皆建 ForStatement{label:''} 6 guarded CHILD 僅 CountExpr/Body 非零，CountExpr=IntegerLiteral{value:字面量}（無 raw⇒slot1 空串不印，ps-mk-true 先例；Go ParseInt base10 拒 hex 故 hex 安全落回運算式形）負號形把字面量前綴 '-'（Go intToken.Literal = "-"+lit）；標籤形 `#1 N * { }` 由既有 LABEL 臂遞回+改 slot0 天然覆蓋（e1 探針釘死）⚠️ **新坑（MIR 層靜默誤讀）**：同一函式體內多次 ps-peek-at（含變量偏移）會讀到陳舊寄存器——探針实計：同體 pa1/pa2/pa3 局部正确，但嵌套臂內 `ps-peek-at(p, ko)`（ko==2）返回 ko==1 時的舊結果，而直接索引 `p.toks[p.pos+ko].typ` 恆正確；vet 的 fxxoptarg 錯位（ps.no:4401/4404/4415 等 6 處既有 `p.pos+1` 傳參）側证此族降格路径确有幉角⇒**新閘門一律改 ps-bm-scan 式直接索引掃描（index-out=zero 守衛）**fixture t61-for-shapes.no（切片源/範圍源對照/前置計數/後置計數/負計數/標籤前置形）與 oracle 逐位元組相同門禁：fixture 61/62（僅余既有 t7-group-nil-float）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR（無一落於新碼區）語料門（-P 2/90s 全 647）＝**SAME 445→448（+3）0 回歸**（SUT-FAIL 6 檔 rc=142 同集ORB-FAIL 0），新匹配 tests/{for3,range,call-heavy}.no（call-heavy 為分類修正的級聯紅利）晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s57（構建 sha1 b5c4ac9e，晉級 codesign 後 25a178bb），舊基線存 /tmp/noc-s0-s56.bak）→s58=451（**參數/型別特殊形狀 + 方法回傳型別推斷**——s57 後 193 DIFF 首分歧分桶：LetStatement 62／BlockStatement 55／Identifier 9／Parameter 5，選 B 簇型別形狀：（a）參數/回傳位 `*T`/`**T`/`T*`/`&T`/`?&T` 全缺臂（async.no `task *i8`view-basic `(v &view-point)`）；（b）參數名位缺 IN token（`in []byte` 被丟名）鏡像 Go parseParamTypeAfterName（type.go:997）：前綴 `?`/`&` 循環＋`*` 循環＋STAR_STAR＋base＋後綴 `*`/`**` 正規化為 `? & * base` 再 buildType（type.go:1206）逐層包節點——noc 單趟直接節點化等價：ps-parse-type 新增 MUL→PointerTypeSTAR_STAR→雙 PointerTypeAND→ViewType 三臂（遞迴先建內層 base 再包外層，子先於父）；IDENT 臂尾加後綴 `*`/`**` 包裹迴圈（`i8*`⇒`*i8`）；ps-parse-param 型別門擴 {MUL,STAR_STAR,AND}名門容 IN⚠️ 權威面探針釘死：oracle 函式字面量**參數位**不接 `&T`（isFunctionDefinition 掃描集無 AND，`(b &i64)` 落回 GroupedExpression）但 **results 位**接（掃描無條件跳過）——語料只用 results 位，noc 偵測比 Go 寬的偏差只在語料外形（e2 探針既有之偏離非本增量引入）；頂部明示 `x &str = 1` oracle 也落回運算式（let 型別門不碰 AND，未改）**級聯子簇：方法回傳型別推斷（s51 同族 DotExpression 臂，type.go:96 returnTypeFromCallExpr）**——view-basic `q = p.self-view()` 之 `type: &view-point` 為 parse 期推斷非明示：新增 psst.msN/msP 方法簽名表（鍵 'recv.method'，body 解析完才註冊outs==1 限定opos[0] 起點 token，鏡像 Go decl.go 尾註冊 methodSignatures 語意）＋ps-msig-find 反掃；ps-parse-let 推斷區加 DOT 臂：接收者 IDENT→ps-var-type 解接收者型別→查表→跳 token 重跑 ps-parse-type 克隆（未採用即孤兒零回歸，s51 法）＋filter-ok/declared 雙閘同裸名臂；StructLiteral let 臂僅登 varType 不蓋 stmt.Type（Go case *StructLiteral 語意，!exists 守衛）K_POINTER_TYPE=51/K_VIEW_TYPE=71 asp.no 早已註冊type-string ast.no:632/634 已渲 `*`/`&` 前綴dumper kind-name 通用⇒纯 parser 增量fixture t62-type-shapes.no（*T/**T/T* 後綴正規化/&T results/?&T+推斷/[]byte+IN 名對照/負形 `3 & 5``6 * 7` 保持 InfixExpression）與 oracle 逐位元組相同門禁：fixture 62/63（僅余既有 t7-group-nil-float）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR（無一落於新碼區）語料門（-P 2/90s 全 647）＝**SAME 448→451（+3）0 回歸**（SUT-FAIL 6 檔 rc=142 同集ORB-FAIL 0），新匹配 src/std/async.notests/{view-basic,view-optional}.no；Parameter 桶另兩檔 aes-ctr/tdes 首分歧已前移至 D7 安全索引簇（275/718 行殘差）晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s58（構建 sha1 cf4ee19f，晉級 codesign 後 e5dcc20d），舊基線存 /tmp/noc-s0-s57.bak）→s59=464（**match 臂区／區塊尾 註釋附着——armDoc 協議 + 區塊內部協議 + if 尾非破壞性預看**——s58 後 190 DIFF 首分歧分桶：Doc 7／Comment 7／TrailingComments 1（每檔僅 1–3 行差皆缺註釋附着欄位），選中此註釋附着簇鏡像 Go match.go 權威：臂循環頂 RBRACE/EOF 檢查先於 collectDocComments（:167-174）`armDoc := p.collectDocComments()` 於型樣前收集（:208）套用規則（:440-452）inline 體→`setDoc(bodyStmts[0], armDoc)`區塊體→TrailingComments（空則直設非空則 armDoc 併入最前）；區塊臂內部走 parseBlockStatement 委託（:265-431）：leading standalone→其後陳述 Doc行尾→前行Comment`}` 前→TrailingComments**探針 p4 釘死 bare≠explicit 不對稱**：裸 match `{ }` 區塊臂 armDoc→TrailingComments 最前且保留內層首陳述 Doc；明示 `subj: { }` 區塊臂 armDoc **覆寫**首條真陳述之 Doc（內層首 doc 被棄）；兩 form 之 inline 臂皆 armDoc→體首 ExpressionStatement.Doc + 同線行尾註釋→Comment（attachInlineComment）實作五批：① `ps-parse-if` else 預看由破壞性 `ps-skip-trivia` 改直接索引非破壞掃描（`p.toks[k].typ`index-out=zero 守衛，遵 s57 MIR 舊寄存器閘門），查無 ELSE 則 pos 不動⇒if 區塊後函式尾註釋不再被吃掉（root cause：move-clone-liveness 等函式尾 TrailingComments 遺失）；② `ps-parse-match` 臂循環重構（armDoc 收集區塊臂全協議 btrail/bprev/bfirst/bdoc 逐陳述 set-doc＋行尾 set-cmt循環後 armDoc 覆寫 bfirst.Doc 或入 btrail`ps-attach-trailing`）；③ inline 臂 armDoc→set-doc + 同線 COMMENT→set-cmt；④ `ps-parse-bare-match` 三體形（LBRACE 區塊／NEWLINE 區塊／同線單陳述）同協議；⑤ 新 helper `ps-premerge-trailing`——aux 區僅可附尾，prepend 需把舊區整段拷進新 aux 段（舊區孤兒無害：dumper 跟 ct0/ntrail 走訪）fixture t63-comment-attach.no（裸 match 臂首 doc+行尾 tail明示 match ok 區塊臂內部 doc/tail/trailerr inline 臂 tailwildcard 區塊臂頂層 standalone-if 行尾負形中段 standalone 屬其後陳述 Doc）與 oracle 逐位元組相同門禁：fixture 63/64（僅余既有 t7-group-nil-float）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR（無一落於新碼區）語料門（-P 2/90s 全 647）＝**SAME 451→464（+13）0 回歸**，新匹配 tests/{fs-struct,json-get-clone,map,map-generics,match,option,std-new,strconv,test-div-zero,yaml}.nomem-safety/{clone-reset-is-moved,if-branch-move-leak,move-clone-liveness}.no；**SUT-FAIL 6→4**——fmt-heuristic/str-order 因 ① 解掛升為 DIFF（結構仍分歧但可解析）殘差：ws.no（11 行）vec-push-leak.no（52 行）同簇檔被 D7 安全索引／`?T` 無值裸宣告 downstream 阻塞⚠️ 已接受偏離（語料未證形）：match 區塊 `}` 前 standalone 於臂循環頭被吃掉且其後無臂時丟棄（Go 留 buffer 給外層區塊）；`->` 與區塊體 `{` 之間註釋仍為跳過；嵌套裸臂 body 的 armDoc 未併入晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s59（構建 sha1 7c403081，晉級 codesign 後 70be6e56），舊基線存 /tmp/noc-s0-s58.bak）→s60=470（**tagged-enum／option 變體臂析構綁定**——s59 掃描後 oracle 漂移（3c2fa429，重基線 463/181/3），首分歧分桶 LetStatement 61／BlockStatement 56／Identifier 9，選 Identifier 簇 9 檔＝`ok(v)`／`err(e)`／`some(v)`／`rect(w,h)` 變體臂 decomp鏡像 Go 權威：expr.go:1021-1065 parse 期 `ok`／`err` + `( 裸識別符 )` 規範化為析構（condition 換 Identifier{ok|err}＋bindingName）；lowering.go:2049-2090 泛化改寫（主體為枚舉且呼叫臂全裸識別符參數元數==欄位數 ⇒ bindingNamescondition 換 Identifier{X}）；枚舉登記表（decl.go:1196-1224＋858：payload 單欄位=欄型別多欄位='enum.variant' 合成結構名單元=''，裸枚舉 kind==1 亦登記 payload 恒 ''）；typeStr 規則（:2900-2902 枚舉⇒typeStr=armType 直取）；armType 表（載荷替換單元=變體名wildcard 補集=登記序−已列' | ' join空⇒死臂 skipItBinding）；namedItBinding 回退（:2919-2927 未知主體 ok(v) 具名無型別仍 armBinding）；多欄位提欄（:2307-2334 `a = it.f0` DotExpression 逆序 prepend⇒it;a;b;body）；varType 登記（:2276-2296 elemType→armBindingType→err且非枚舉='str'）實作五批：① psst 新增 enN/evN/evP/evC/efE/efV/efT 平行陣列登記表＋六 helper（ps-enum-{row,has,payload,ncols,ftype,variants}，限定名剝落以 byte 尾掃回退）；② ps-parse-enum-def 每變體尾填表（ast.type-string）；③ ps-parse-match 型樣塊加 case A（ok(v)/err(e) 消費 4 token→Identifier）case B（枚舉呼叫臂掃描→Identifier＋參數名收集）裸變體臂 kvarE；④ bt 計算加 enum armType 補集塊reg 登記綁定名 bn plumbing（ps-mk-it-let-t armBinding 改 bt≠''∨具名）多欄位提欄（新 builder ps-mk-ext-let）；⑤ ps-match-listed 擴 cN/cA 元數候補＋ok(v)/err(e) 形 fl 置位（Go 改寫後掃描之預掃近似，首臂盲區以 caseA 就地置位補）fixture t64-tagged-enum-arms.no（已知 option ok/err/nil 析構未知主體回退單載荷/單元/雙變體補集多欄位提欄巢狀同名裸枚舉變體臂）與 oracle byte-identical門禁：fixture 64（僅余既有 t7-group-nil-float與基線既有紅同形）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR（無一落於新碼區）語料門（-P 2/90s 全 647）＝**SAME 463→470（+7）0 回歸**（SUT-FAIL 3 檔 rc=142 同集ORB-FAIL 0），新匹配 tests/{enum-annotation,option-match-silent-wrong,tagged-enum-{alias,cross-fn,payload-ownership,two-match}}.no＋**意外收復 view-basic.no**（s60 Step1 之 LOST 源於平行會污源檔已自行修復）殘差：err-binding（8 行）／match-arm-binding-scope（28 行）被**區塊級裸 match 臂續接合併**族阻塞（區塊臂體 `stmt; cond -> X; -> Y`：Go 將臂區合併為單一 if/else 且區塊 inline:truenoc 現拆為 standalone-if＋if(1) 包裹——下一候選增量）；tagged-enum-zero-match（5 行）殘 `_ = o10` discard 形（oracle 建 LetStatement{name: _, value}）⚠️ 已接受偏離：枚舉全列死臂之 unreachable warnings 計數（Program{warnings:N}s55 先例）；多行型樣 `X(\n a, b)` 不相鄰形不規範化晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s60（構建 sha1 daca5d8e，晉級 codesign 後 4cf6b9bd），舊基線存 /tmp/noc-s0-s59.bak（70be6e56）→s61=474（**區塊級裸 match 臂續接合併 + 明示臂體 inline**——s60 殘差族：err-binding（原 8 行）／match-arm-binding-scope（原 28 行）之 `cond -> { stmt; cond2 -> X` 換行 `-> Y }` 區塊臂體鏡像 Go 權威雙機制：① 換行後續接（stmt.go:2168）——`ps-mk-standalone-if` 已存換行後 `->` 併入前 if 的 Alternative路徑，於明示臂 `{ }` 體解析期間置 `inBlk=1/inMatch=0`，使 `stmt; cond2 -> X` 後之裸 `-> Y` 併入前 if 而非另起 `if(1)` wrapper；② 臂體 inline 標記（expr.go:1263Inline 語句形）——新增 `ps-bm-block-shape`（鏡像 classifyBlockAtCurrent parser.go:704-945，掃描起點 p.pos+1 跳過 LBRACE 本身）判別 `{ }` 首非 trivia token 形：回 blockMatch(1) ⇔ Go 走臂體提取路 ⇒ dump `BlockStatement{inline: true}`（具名區塊臂 `b: {``_ ->`INT/STR/CHAR 型樣臂`cond ==`/`&&`/`||` 比較臂 Go:943 直接 blockMatch）；回 0 ⇔ 普通區塊路（結構欄 `name: TYPE\n``name: 字面值\n``name: ident(``name: ident{``name: -INT``name: .x``name: Enum.Var``name: <value><binop>``IDENT NEWLINE``IDENT ,``IDENT }``IDENT (`）⚠️ `IDENT .` 首臂改用新 helper `ps-arrow-scan-line` 前視深度 0 `->`（鏡像 parser.go:912-942）——`it.v = 99` 無臂 ⇒ blockUnknown(0)，修回 view-optional.no 之誤標 inline⚠️ `bshape` 每臂重置（防上臂 blockMatch 洩漏至下臂）fixture t65-block-arm-continuation.no（具名區塊臂 `b: {`→inline區塊內 `cond -> X`＋換行 `-> Y` 續接嵌套 err(m) 不污染外層補集 else 與 wildcard 尾臂共存）與 oracle byte-identical門禁：fixture 全 SAME（僅余既有 t7-group-nil-float 基線紅與 s61 零差分）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR（無一落於新碼區）語料門（-P 2/90s 全 647）＝**SAME 470→474（+4）0 回歸（LOST=0）**，新匹配 tests/err-binding.notests/match-arm-binding-scope.notests/mem-safety/{json-nested-match,json-parse-option}.no（SUT-FAIL 3 檔 rc=142 同基線集：aes-cbc/net/tlsORB-FAIL 0）殘差：tagged-enum-zero-match（3 行）殘 `_ = o10` discard 形（oracle 建 LetStatement{name: _, value}，與 s60 同因）；`b:`＋換行（無大括號）之具名裸塊嵌套 match（r1/r2 探針）屬另一更深族，本增量未觸晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s61（構建 sha1 31901dcb，晉級 codesign 後 7dfdc91a），舊基線存 /tmp/noc-s0-s60.bak（4cf6b9bd）→s62=481（**`_ = expr` 空白標識符捨棄陳述 ⇒ `LetStatement{name: _}`**——s61 殘留候選族（tagged-enum-zero-match `_ = o10`）擴至全語料 7 檔首分歧鏡像 Go parseStatement stmt.go:49（case 含 UNDERSCORE）→ :149（peek==ASSIGN）→ :172 parseLetStatement——`_` 走與 IDENT 同一 let 路name 存字面 `'_'`此前 noc UNDERSCORE 非 IDENT陳述分派無臂⇒落預設 expr-stmt⇒`_`/`=` 被逐步防呆丟棄只剩右值成裸 `ExpressionStatement{RHS}`（正戳中 Go stmt.go:2075-2079 註解所述`_` 必須是語句邊界否則 `_ = expr` 靜默退化之 noc 對偶面）**實作最小兩批**：① ps-parse-stmt 主分派新增臂 `tk.typ==UNDERSCORE && ps-peek-at(p,1)==ASSIGN -> { ps-bump _; ps-bump =; idx = ps-parse-let(t,p,'_') }`（裸 `_`（無 `=`）不落本臂仍走原路＝零回歸，oracle 裸 `_`⇒`ExpressionStatement{nil}` 屬另族未觸）；② ps-parse-let 內 s54 option-算術合成塊加 `name != '_'` 守衛**關鍵對稱性（探針 a3/a4/b1/b2/b3 釘死）**：`_` 上字面量/slice/呼叫回傳型別推斷照常觸發（`_ = true`→bool`_ = [1,2,3]`→[]i64首個 `_ = g()`→?str），惟option-算術推斷（inferOptionArith）豁免（`_ = zz*2`⇒無型別）——因 Go captureTargetAllowsOption 拒 blank 目標；ps-mark-dcl('_') 自然令後續 `_ =` 落入已宣告閘（`_ = g()` 二次出現不再蓋 ?str，與 oracle 一致）fixture t66-blank-discard.no（ident/bool/slice/call/option-算術豁免/多次丟棄/緊接他陳述後 全覆蓋）與 oracle byte-identical門禁：fixture 全 SAME（僅余既有 t7-group-nil-float 基線紅）單元 util/tok/lx/ast 4/4vet 10 既有 ERROR（無一落於新碼區 ~985/~2769）語料門（-P 2/90s 全 647oracle 漂移 634a0bfa）＝**SAME 474→481（+7）0 回歸（LOST=0）**，新匹配 tests/{fs-error-final,fs-error-info,fs-open-err,option-copy,uninit-output,tagged-enum-zero-match}.notests/mem-safety/option-heap-leak.no（SUT-FAIL 3 檔 rc=142 同基線集：aes-cbc/net/tlsORB-FAIL 0）殘留：裸 `_`（無 `=`）⇒`ExpressionStatement{nil}` 另族；`found = true` 於 match 臂體內裸 ident 賦值誤析為 `ExpressionStatement{found}`（collection/* 5 檔首分歧涉臂體×賦值路由回歸面較大暫緩）晉級：v44 工具鏈 cache-off 構建，/tmp/noc-s0＝noc-s62（構建 sha1 fb51a0d4，晉級 codesign 後 c6095b8e），舊基線存 /tmp/noc-s0-s61.bak（0e1fa13c）⚠️ 其余 6 档（json/net-{http2,pool,sse,ws}/str-vec-push）结构已正确但仍于**下游 standalone-if desugar / index-out desugar / 裸 match 区块**再分歧（即下一个主簇，也即 LetStatement/IntegerLiteral/BlockStatement 三大桶）✅ **AnnotationStatement 主鑰匙已打通**（self-dot 揭示者）：語句級 `#{...}` 現依緊後首 token ∈ {IDENT,IN,RARROW}分流——可附著→寫 overflow 槽（t37）不可附著→發 `AnnotationStatement{entries:去重鍵名數}` 節點（t41）✅ **bang/cond-loop ForStatement 簇已打通**（AnnotationStatement 揭示之下游主簇）：`!! { }`/`! { }` 僅當 bang緊接LBRACE 才成立（否則退回 `!x` 取反運算式陳述）；`(cond) { }` 需平衡 `)` 後立即是 `{` 且括號內非參數列（含 `,` 或恰好兩 IDENT⇒ 匿名函式字面量，退回 `(expr)` 運算式陳述）三者皆 `ForStatement{label:''}` + `Condition`（BooleanLiteral/expr）+ 6 guarded CHILD 以 0 佔位，且不saveWarning（新式語法）✅ **字面量型別推斷補齊**（Go stmt.go:1227–1268 / 1274–1300）：推斷表既有 INT→i64/FLOAT→f64/STRING→str/BOOL→bool，本增量補上 CHAR→char 與 hex(0x)→byte——雙函數（`ps-infer-type``ps-elem-type-of`）同口徑修正✅ **無值明示型別裸宣告已打通**（Go parseLetStatement no-value 分支 stmt.go:1051–1060）：陳述位 `name TYPE`（TYPE∈{NamedType, SliceType, ArrayType, NullableType}）型別解析完後若緊接非`=` 而是陳述邊界（NEWLINE/RBRACE/EOF/;/行內註解）⇒ 建 `LetStatement{name, type, value: }`（Value guarded CHILD 以 0 佔位）復用既有 `ps-parse-type`（子先於父）；非裸宣告（有 `=`或索引 `x[i]`）則還原 p.pos——所建孤兒節點不被任何 kid 引用dumper 自 root 沿 kid 走訪永不觸及（ast.dump 語義）⇒ 零回歸✅ **複合型別名已打通**（接續 s40 揭示之同族）：`ps-parse-type` 先前只认單 IDENT 型別名，本增量補齊——（a）限定名 `a.b.c`：IDENT 臂建完 NamedType 前以迴圈續吃 `DOT IDENT`，整條字串存進 name 槽（type-string 直接讀 s0，不另建節點，對齊 Go stmt.go:1034）；（b）巢狀元素：SliceType/ArrayType 臂不再硬性要求元素為單 IDENT，改為遞迴 `ps-parse-type`（元素起 ∈ {IDENT, LBRACKET, QUESTION}），故 `[][]i64` 建為 SliceType{SliceType{NamedType{i64}}}`?fs.file` 建為 NullableType{NamedType{fs.file}}（type-string ast.no:610/630 遞迴渲染）各臂改用 `handled` 旗標防 match 非排他之跨臂重評級聯效益：`ps-parse-param`（`w io.writer`）可為空含值臂（`f ?fs.file = call`）無需改動即自動受益；另把 `ps-parse-typedecl-noval` 升級為通用 `ps-parse-typedecl`（新增 `= value` 分支）以接住限定/巢狀含值形（如 `d tls.conn = call-tls()`）⚠️ **未涵蓋**：`?T`無值裸宣告（如 `x1 ?str`）仍由可為空臂（需 `=`）誤吞——為避免觸碰众多 option-* 檔的回歸風險，留待下一個專門增量（需把可為空臂改為先解型別再判斷邊界 vs `=`）✅ **無色 async 前綴已打通**（接續 RunExpression/CoExpression 揭示之 async 簇）：Go expr.go:305–357——`run e`/`co e`/`awy e` 皆為前綴運算子包一層guarded-CHILD 節點（子先於父）`run`/`co` 需歧義消解：若 `peek-at(1)==DOT` 則不是 async 關鍵字而是模組名（`run.list(...)`）⇒建普通 Identifier 停於 DOT 交後綴迴圈；`awy` 無此歧義三節點（K_RUN_EXPRESSION=57 / K_CO_EXPRESSION=20 / K_AWAIT_EXPRESSION=13）asp.no 早已註冊⇒纯 parser 缺臂⚠️ 用預先算好的 `dotAfter` 旗標防 match 非排他⚠️ **下一個主簇**：heap.no/path.no/zlib.no 等仍於 **裸 match 區塊 `{ cond -> body … }` desugar**（首分歧位於 LetStatement/IntegerLiteral/BlockStatement 三大桶，oracle 包一層 `IfExpression{IntegerLiteral{value:1}(synthetic), BlockStatement{各臂}}`）再分歧；另有 `GenericParams`（泛型參數渲染）⚠️ USE 增量清掉 11 個 use-bucket 檔案的首分歧，但它們随即在**下游 match-block/standalone-if/BlockStatement 簇**（已确認為下一個高價值增量）或 **FloatLiteral value 精度**上再分歧，故僅 sha3.no 逹到全匹配——USE 本身結構正確（t38 byte-identical）⚠️ `tests/str-order.no` 於 s31/s32 **皆挂死**（既有 hang，非本增量回歸）單元證據：`ast_test``tok_test``lx_test``util_test` 皆 PASS；`no vet compiler/src` ERROR **0**（硬門檻滿足）WARNING **0**（既有 `overflow-ineffective` 已由當前 bin/no 降為 HINT，見下方 vet 現況）覆蓋進度見 §6.3（t0–t51） |
| **M3** | 語義：37 個 `Validate*` + `stdsig` 表（§5.4）                                           | 🟡 **M3-a 骨架＋M3-b stdsig＋M3-c 首族＋缺口②①清償＋正語義首件 ck.no 零誤報落地（s9a/s9b/s10/s11/s12/**s13**，2026-10-28→**10-29**，§5.3.4.am–.**as**/§6.4）＋**詞法 ILLEGAL 報告族鏡像（s82**，2026-11-05，§5.3.4.dk：lx.no 科學計數檢測＋ps.no operand 位 ILLEGAL 臂與 s12 預留 n-illegal 抑制閘接通） ** | L3 MASS-NOOP 已解除：`noc vet` 對語法錯誤檔輸出真診斷（三站點族rc 鉗制 1**parser 族含 cascade 第二條在內與 oracle 逐字節全等**）；**M3-c 正語義首件 `'X' is not defined`（ck.no／TraceID 4bek3xc6）已由 `drv.cmd-vet` 接線消費 ck-sig.no 裸名門表**，本輪補齊泛型/match 臂/tagged-enum 綁定 def 採集＋callee 回退沉默＋std 命名空間靜默 ⇒ **全語料 668 檔 ck 誤報 13→0**（ck-test 20/20L2 ast 逐位元組未受擾）；parser 族仍全語料零誤報L2 656/656 DIFF=0；s82：L1 全語料 **804/804 SAME**（notok↔noc-s82 逐字節）、lx-test 70/70、ps-err-test 46/46、vet 探針 p1/p6/p7 與 oracle 逐字節同文同位；L2/L3 全語料無回歸（與 HEAD 基線二进制 noc-s82base 對比：DIFF 集合與 sut 輸出逐檔一致，117/166 屬既有 oracle 分歧） |
| **M4** | 中端 + 代碼生成：HIR / MIR + RC 堆策略 + LLVM IR 文本                                       | 🟡 **M4-a/b 骨架 + M4-c 控制流/循環/字符串/拼接/多參調用/str 跨塊/vec/帶型別簽名/帶型別 CALL/option/RC 原語/嵌套 STRCAT 的 RC 週期/option 的 `?str` 載荷/`struct`（構造·讀欄位·寫欄位·跨塊槽·多型別·欄位型別·欄位 RC 原語·作形參/返回值·嵌套欄位）/**ALU 家族（位運算·移位·除餘·其餘比較）／無符號 ALU 家族（lshr/udiv/urem + ult/ule/ugt/uge + `TY-U64`）／`f64` 算術家族（fadd/fsub/fmul/fdiv/frem + fcmp 按型別分派 + `TY-F64`）／整數除零 select 護欄（`sdiv/srem/udiv/urem` 裹 select 安全除數，s38）／除零 `divZeroReport` stderr 報告（`__nolang_div_zero_report` + `@write`，s39）／option 的 `vec` 載荷內聯讀寫（`?[]i64`，24B slot 免裝箱，§11 B8 半項，s40）／option 跨基本塊槽（`alloca %option`，非 PHI，§11 B8，s41）／`str` 結構相等（`@str_eq`／`OP-STEREQ`·`OP-STNEQ`，s42）／`vec` 元素相等（`@__nolang_vec_eq_i64`／`OP-VECEQ`，i64 元素，s43）／`option` 值相等（`OP-OPTEQ`／`OP-OPTNEQ`，tag AND payload，i64 載荷，单块无 helper，s44）／`option` 的 `str` 載荷相等（`OP-OPTEQSTR`／`OP-OPTNEQSTR`，tag AND 重建 `%str-long` call `@str_eq`，s45）／`option` 的 `f64`（double）載荷內聯讀寫（`OP-OPTMKF64`／`OP-OPTGETF64`，bitcast double↔i64 落／取 slot[0]，無需 helper，s46）／`option` 的 `f64`（double）載荷相等（`OP-OPTEQF64`／`OP-OPTNEQF64`，tag AND 載荷 bitcast i64→double 後 fcmp oeq，無需 helper，s47）／一元 ALU NEG／NOT（`OP-NEG`／`OP-NOT`，`fneg double`／`sub i64 0,x` + `xor i64 1,x`，鏡像 Go emitNeg／emitNot，s48）／vec→str 重interpret（`OP-STRFROMVEC`，%vec 三欄位 len/cap/dat 逐欄拷进 %str-long + dat inttoptr i64→i8*，鏡像 Go emitStrFromVec，單塊無 helper，s49）／str 容量欄（`OP-STRCAP`，extractvalue %str-long field 1，與 STRLEN 成對，鏡像 Go emitLenCap OpCap/KindStr，單塊無 helper，s50）／option 排序（`OP-OPTLT`／`OP-OPTLE`／`OP-OPTGT`／`OP-OPTGE`，只比載荷 slot[0] 發 icmp slt/sle/sgt/sge 無 tag 項，鏡像 Go emitOptionValueOrder 有符號 int 分支，單塊無 helper，s51)／option 的 `f64` 載荷排序（`OP-OPTLTF64`／`OP-OPTLEF64`／`OP-OPTGTF64`／`OP-OPTGEF64`，slot[0] bitcast 後 fcmp olt/ole/ogt/oge 無 tag 項，鏡像 Go emitOptionValueOrder double 翼，單塊無 helper，s52）／option 與純量排序（OP-OPTLTSC／OP-OPTLESC／OP-OPTGTSC／OP-OPTGESC，vty 定側提載荷與純量 icmp，無 tag 項亦無 and，謂詞不翻轉，鏡像 Go emitCmp aOpt/bOpt 分支，單塊無 helper，s53）與 SCF 家族（`OP-OPTLTSCF`／`OP-OPTLESCF`／`OP-OPTGTSCF`／`OP-OPTGESCF`，option 與 f64 純量排序，vty 雙護欄判向且非 option 側須 TY-F64，載荷 bitcast→double 後與 %fd 純量 fcmp，同無 tag 項無 and 謂詞不翻轉紀律，s54）**完成**（s14–s54，2026-10-30/31–11-03，§5.3.4.at–.ci）；⚠️ **HEAD 工具鏈跨模組結構欄位回歸**（`setfield: buf not found on sb.sb`）⇒ 本族在釘死 `v0.4.13` 上驗；M4-c 餘項（vec 元素非 i64 的逐元素 RC**結構體逐欄位 RC 的自動放置（原語已備，B11）****跨函式所有權轉移（B13）**>24B 堆裝箱（vec 載荷內聯 s40 / option 跨塊槽 s41 已落地）option 非 i64／str／f64 以外載荷的 `==`／match（i64 已 s44，str 已 s45，f64 已 s47）struct 陣列/切片與多返回值）／**M4-e 首件 AST→MIR 降級**（新建 `compiler/src/h2m.no`：i64 直線式子集，`ast` arena → `mir` 指令流，值 id 無槽直綁＋`unsup` 誠實門禁；`h2m-test` **35/35**，探針前向 exit **73**／反向 **79** 與 Go oracle 同程序對拍；§5.3.4.cj，s55；標號說明：§6.5 原定降級主體為 M4-c，該標號已被 codegen 發射族用盡，故降級主體另立 M4-e）／**M4-e 第二件 簽名側與調用降級**（`h2m-func-sig` 讀形參／輸出參型別，形參由 `h2m-alloc` 依序佔值 id `1..nargs`，`retty` 取輸出參數聲明型別，模組級簽名表前置 pass 解前向引用，`OP-CALL` 帶 arity／型別／連續 id 三重校驗，未降級函式整函式不產碼；`h2m-test` **74/74**，探針前向 exit **47**／反向 **50** 與 Go oracle 同程序對拍，鑑別態 exit **101**；§5.3.4.ck，s56）／**M4-e 第三件 控制流與跨基本塊槽化**（`h2m-lower-if`／`h2m-lower-for` 切 entry/then/else/merge 與 hdr/body/exit 塊並發 `OP-BR`／`OP-CONDBR`，比較家族 → `OP-CMP*`，前掃描發現控制流即切 `mem` 模式把全部局部量（含形參）落 entry `alloca` 槽，讀 `LOAD`／寫 `STORE`，槽型與右值型不符則整函式不產碼，**零改 `cg.no`**；`h2m-test` **135/135**，探針前向 exit **92**／反向 **93**（then 塊常量）與 **86**（循環步長）並與 Go oracle 同程序對拍，鑑別態 exit **101**；§5.3.4.cl，s57）／**M4-e 第四件 花括號短路鏈降級**（`h2m-lower-surface` 讀 `K-SURFACE-MATCH` 的 helper/aux 臂群（12 槽/臂，只取兜底／條件／體三槽），逐臂發 `OP-CONDBR` 串成鏈／假路指向下一臂判定塊／兜底臂不發判定直落塊，無兜底時末臂假路落匯聚塊；前掃描經新增 `h2m-scan-arms` 為臂內 `let` 鋪槽，形狀校驗四條（臂數／臂體缺失／兜底與條件並存／兜底不在末位）觸發即整函式不產碼，**零改 `ps.no`／`cg.no`**；`h2m-test` **176/176**，探針前向 exit **188** 與 Go oracle 同程式對拍（IR 反向 189／195／190／189，源碼級三對變異兩側同值），鑑別態 exit **101**；v0.4.13 短路鏈的兩處 Go 側語義偏差記 §11 B19/B20；§5.3.4.cm，s58）／**M4-e 第五件 塊終結形降級**（`h2m-lower-term` 認 `K-RETURN/BREAK/CONTINUE-STATEMENT` 三種陳述：`return` 懶開全函式共享 ret 塊（終結處只發 `OP-BR`，收尾才發 `LOAD`+`OP-RET`，無 `return` 的函式 IR 逐位元組不變），`break`／`continue` 查 `h2m-lower-for` 壓入的 `(hdr, exit)` 對（`2p`=hdr／`2p+1`=exit），終結形非塊末／帶標籤／帶值 return／循環外裸形皆計 `unsup` 且不產碼，同塊第二條不可達終結指令實證由 LLVM 容忍（verify/llc/clang 三級 rc=0），**零改 `ps.no`／`cg.no`**；`h2m-test` **176→203/203**，探針前向 exit **72** 與 Go oracle 同程式對拍（逐值 14 6 0 37 10 5；源碼級三對變異兩側同值 76／70／74；IR 反向四刀 41／66／73／72），鑑別態四例 exit **101**；§5.3.4.cn，s59）／**M4-e 第六件 計數循環降級**（`h2m-lower-for` 的 `cnt != 0` 臂：計數位只求值一次並 `STORE` 進按 `ForStatement` 節點 id 合成的 entry `alloca` 槽（槽名 `@cnt<n>`，`@` 前綴避撞源碼變量，由前掃描 `h2m-scan` 鋪槽），發 hdr/body/update/exit 四塊——hdr `LOAD`+`CONST 0`+`CMPGT`+`CONDBR(body, exit)`，body 尾 `BR` update，update `SUB 1` 後 `BR` hdr，`N ≤ 0` 由 header 首判即假自然跳過（謂詞 `icmp sgt` 而非 `!= 0`）；`continue` 目標由 hdr 換為 update（跳過自減即活鎖），循環棧每層語義升級為 `(continue 目標, exit)`；count 與 cond 並存／標識符計數位／非 i64 計數位皆計 `unsup`，**零改 `ps.no`／`cg.no`，`mir.no` 未加 opcode**；`h2m-test` **203→255/255**，探針前向 exit **134** 與 Go oracle 同程式對拍（逐值 3 10 104 11 6 0；源碼級四對變異兩側同值 135／141／136／136；IR 反向五刀 132／131／135／132／131），鑑別態三例 exit **101**；§5.3.4.co，s60m）／**M4-e 第七件 區間遍歷降級**（`h2m-lower-range` 認 `K-FOR-STATEMENT` 的 `IterRange` 位：兩端點在 pre 塊各只求值一次，pre／hdr／upd 三處同發一條 `icmp sle lo, hi` 分派升降序雙臂（IR 無 select，方向靠分支定，`opt` 提出循環），`leftInc` 決定 init 的 `±off`，`rightInc` 決定終止謂詞 `LT`／`LE`（降序 `GT`／`GE`），循環變量槽按**源名**鋪 entry `alloca`（體內 `K-IDENTIFIER` 直接查得），共發 11 塊，`continue` 落 update；同名嵌套區間／開邊界／容器遍歷皆計 `unsup` 不產碼（後兩者需 `OP-LEN`／`OP-INDEX` 與不可鑑別的極值補齊，同名嵌套記 §11 B23），**零改 `ps.no`／`cg.no`，`mir.no` 未加 opcode**；`h2m-test` **255→324/324**，探針前向 exit **164** 與 Go oracle 同程式對拍（逐值 10 6 6 6 4 14 103 9 6；源碼級八對變異兩側同值 168／168／168／171／162／161／161／156；IR 反向八刀 169／161／163／158／163／160／194／155），鑑別態三例 exit **101**；§5.3.4.cp，s61）／**M4-e 第八件 容器遍歷降級**（`h2m-lower-coll` 認 `K-ITERATION-EXPR` 的 `kid[1]` 容器源：pre 發一條 `OP-VECLEN` 於循環外只求長度＋`STORE 0` 進合成索引槽 `@idx<n>`，hdr `LOAD`+`OP-CMPLT`+`CONDBR(body, exit)`，body `OP-VECGET` → `STORE` 進循環變量槽（讀副本），upd `ADD 1` 後 `BR` hdr，`continue` 落 upd／`break` 落 exit；`TY-VEC` 形參在 `mem` 模式下**不鋪槽**（cg 無 `alloca %vec` 的 op，而形參本身就是支配全函式的 entry SSA 值 ⇒ 綁定即 `%vc1` 跨塊可讀）；元素位寫入靠新增的活動名棧 `c.epl` 在 `h2m-var-write` 入口計 `unsup`（Go `bindElemPlace` 寫回容器 ⇒ 語義分岔寧缺勿錯）；`h2m-param-ty` 收 `[]i64` 形參，`h2m-func-sig` 閘掉 `vec` 返回；**零改 `ps.no`／`cg.no`，`mir.no` 未加 opcode**（復用 `OP-VECLEN`／`OP-VECGET`，s61 所記"需 `OP-LEN`／`OP-INDEX`"與其時的 `KindSlice` 假帳均已改實）；`h2m-test` **324→372/372**，探針前向 exit **134** 與 Go oracle 同程式對拍（逐值 6 3 101 5 6 6 7；源碼級六對變異兩側同值 136／133／140／134／148／140；IR 反向八刀 135／132／129／139／130／133／131／128），鑑別態六例 exit **101**；§5.3.4.cq，s62）／**M4-e 第九件 值匹配降級**（`h2m-lower-surface` 認 `K-SURFACE-MATCH` 的 `kid[0]` 主體：逐臂在**本臂判定塊內**重讀主體發 `OP-CMPEQ`＋`OP-CONDBR`，主體限已登記的 i64 裸標識符，型樣限裸整型字面量，aux 槽 0／1／2／3／5／6／8 非 0 即出局（解構綁定／`ok` 關鍵字臂／raw-cond／型別臂不收）；⚠️ 收閘前是**靜默錯碼**不是 `unsup`（型樣被當布爾條件發 `icmp ne i64 1, 0` 恆真，主體從未 `load`）；**零改 `ps.no`／`cg.no`，`mir.no` 未加 opcode**（復用 s35 的 `OP-CMPEQ`）；`h2m-test` **372→429/429**，探針前向 exit **221** 與 Go oracle 同程式對拍（逐值 10 20 30 1 7 3 4 10 1 111 8 9 7；源碼級七對變異兩側同值 216／227／222／226／65（真值 321 按位元截斷）／222／231，另兩對實參 241／220；IR 反向十刀 211／241／231／222／171／215／223／218／212／219），鑑別態七例 exit **101**；§5.3.4.cr，s63）／**M4-e 第十件 實參側池 `args`**（`OP-CALL` 實參改住與指令下標無關的側池：`xa`=池內基址下標、`bs`=個數、第 j 個實參值 id = `args[xa+j]`，段內值 id 可任意散布——**摘掉 §11 B16 連續 id 契約**；`cg-emit-func`／`cg-emit-cfg`／`cg-emit-cfg-t` 各增**必填**第 13 形參 `args`（漏改呼叫點是編譯錯誤而非靜默發 `%v0`），CALL 臂 `q = args[x + j] #{index-out=zero}` 取值 id 後仍按 `vty[q]` 定名與命名空間；`h2m` 側逐實參先落臨時 `al`、**校驗全過才整段入池**（邊降邊推時內層嵌套 CALL 的池項會插進外層段中間擠偏基址，`f(h(3),1)` 初版實測發成 `@f(%v1,%v2)`）；**`mir.no` 未加 opcode**；`h2m-test` **429→443/443**、`cg-test` **342→347/347**、`cg-runtime-test` **60/60**，探針前向 exit **91** 與 Go oracle 同程式對拍（逐值 25 21 17 13 15；IR 反向五刀 93／87／82／93／88；源碼級四對變異兩側同值 92／104／90／95），鑑別態三例 exit **101**；s55–s63 九式探針前向 73／47／92／188／72／134／164／134／221 零回歸；`OP-STRUCT-SET` 自帶連續約定殘留另記 §11 B26；§5.3.4.cs，s64）／**M4-e 第十一件 值匹配臂的 `it` 隱式綁定**（`h2m.no` 增 **`itv` 值 id 棧**——cond 臂複用判定塊主體 LOAD、wild 臂按 `h2m-subtree-uses-it` 懶發 LOAD、臂退出 `.pop()`；`it` 全程不進槽表（`h2m-lst-find('it')` 恆 -1）避臂間同名串型；`h2m-ty-of('it')` 補 TY-I64 特例銷預掃描雙 mark；同族 `stk`／`rnms`／`epl` 三棧退出補真 `.pop()`；**零改 ps/cg/mir**；`h2m-test` **443→453→471/471**，探針前向 exit **46** 與 Go oracle 同程式對拍（源碼級兩對變異 45／47、鑑別態 101；IR 反向五刀 39／44／36／45／41）；⚠️ Go 側嵌套 match 的 `it` 海森堡記 §11 B27；§5.3.4.ct，s65）／**M4-e 第十二件 前綴表達式 `-x`／`!x`**（`h2m-lower-expr` 新增 `K-PREFIX-EXPRESSION` 臂——`'-'`⇒`OP-NEG`（`sub i64 0`）、`'!'`⇒`OP-NOT`（`xor i64 1`），僅 i64 主體，`~`／非 i64 走 `unsup` 誠實門禁；`h2m-ty-of` 補 prefix 臂遞迴運算元型別供預掃描鋪 TY-I64 槽（規避 §5.3.4.ct 雙 mark）；**零改 ps/cg/mir**（op 發射 s48 已備）；`h2m-test` **471→485/485**，探針前向 exit **149** 與 Go oracle 同程式對拍（oracle p3/p5 用 `1-x`／真值臂 match 等價代換規避 Go `!x`→bool 型別差；IR 反向 NEG 三刀 150／151／148，XOR 兩刀因 p3 對稱輸入得 149——NOT 正確性由單元測 `xor i64 1` 斷言釘住）；§5.3.4.cu，s66）／**M4-e 第十三件 二進制位運算 `&`／`|`／`^`／`<<`／`>>`**（`h2m-lower-expr` `K-INFIX-EXPRESSION` 分派鏈補五條 `bop` 臂——`'&'`⇒`OP-AND`、`'|'`⇒`OP-OR`、`'^'`⇒`OP-XOR`、`'<<'`⇒`OP-SHL`、`'>>'`⇒`OP-SHR`（發 `ashr` 算術右移），僅 i64 雙元；`/ %`（`?i64` 除零 option 語義未建模）與 `&^`（`ps.no` 不成為運算子）仍走 `unsup` 誠實門禁；**零改 ps/cg/mir**（五 op `and/or/xor/shl/ashr i64` s35 已備）、**零改 `h2m-ty-of`**（復用既有 INFIX 節點，不同 s66 新增節點需補臂，雙 mark 坑本件不適用）；`h2m-test` **485→501/501**，探針前向 exit **109** 與 Go oracle 同程式對拍（IR 反向六刀逐助記符互換 **115／103／111／69／228／157** 全改 exit，六式取値非對稱無 s66 XOR 對稱盲區；須 mutate 未 opt 原始 IR 避常量摺疊）；s55–s66 前向 73／47／92／188／72／134／164／134／221／91／46／149 零回歸；⚠️ `no vet src/std` 本輪計數 **1 ERROR**（與 s66 所記 4 基線口徑不同，本件不觸 std 正交）；§5.3.4.cv，s67）／**M4-e 第十四件 邏輯 `&&`／`||`**（`h2m-lower-expr` `K-INFIX-EXPRESSION` 分派鏈補兩條 `bop` 臂——`'&&'`⇒`OP-AND`、`'||'`⇒`OP-OR`，**復用 s67 位運算同一組 op**，僅 i64 雙元；因 i64 子集布爾恆為 0/1（比較結果 zext），`and/or i64` 於 0/1 == 邏輯與/或，且 Go `emitLogic` 本身非短路（兩側都求值）→ 與 Go 逐值一致；真·短路 bool 控制流與 f64/u64 邏輯操作數仍 `unsup` 誠實門禁；**零改 ps/cg/mir**（`and/or i64` s35 已備）、**零改 `h2m-ty-of`**（復用既有 INFIX 節點，同 s67，s66 雙 mark 坑不適用）；`h2m-test` **501→511/511**，探針前向 exit **43** 與 Go oracle 同程式對拍（bool→i64 用 `v: { true -> r = 1 -> r = 0 }`；IR 反向四刀逐助記符互換 **47／33／59／11** 全改 exit，無對稱盲區；須 mutate 未 opt 原始 IR 避常量摺疊）；s55–s67 前向 73／47／92／188／72／134／164／134／221／91／46／149／109 零回歸；⚠️ `no vet src/std` 本輪計數 **1 ERROR**（與 s67 同，本件不觸 std 正交）；§5.3.4.cw，s68）／**M4-e 第十五件 前綴位非 `~x`**（`h2m-lower-expr` `K-PREFIX-EXPRESSION` 分派鏈補 `osym == '~'` 臂——`~x`⇒`OP-CONST(-1)`＋`OP-XOR(x, -1)`（鏡像 Go `hir2mir:8861`「`~` 非邏輯非、走全 1 常量 XOR」，`~x = x^-1 = -x-1`），僅 i64 主體；非 i64（如 `~s` str）仍 `unsup` 誠實門禁；**零改 ps/cg/mir**（`OP-XOR`／`OP-CONST` s35/s55 已備）、**零改 `h2m-ty-of`**（復用既有 prefix 節點，s66 雙 mark 坑不適用）；需**二發射**（先 materialize 常量 `-1` 成 SSA 值 id 才能作 XOR 右操作數）；`h2m-test` **511→521/521**（原 `test-prefix-gate` 改棧為 `~s` str），探針前向 exit **255** 與 Go oracle 同程式對拍（逐值 `-1 -6 -1 4 -1`；IR 反向三刀 `CONST -1→0`／`xor→add`／`xor→sub` **22／111／191** 全改 exit；須 mutate 未 opt 原始 IR）；🔴 **`ps.no` 前綴 `~` 鬆綁定（PREC 9 吞右側 `~(x+3)`）vs Go 前端緊綁定 `(~x)+3`——優先級分歧，probe/oracle 規避裸 `~ binop`，屬解析缺口待查非本件 h2m 範圍**；s55–s68 前向 73／47／92／188／72／134／164／134／221／91／46／149／109／43 零回歸；⚠️ `no vet src/std` 本輪計數 **1 ERROR**（與 s67/s68 同，本件不觸 std 正交）；§5.3.4.cx，s69）／**M4-e 第十六件 前綴 f64 負號 `-x`**（`h2m-lower-expr` `K-PREFIX-EXPRESSION` 分派鏈把既有 `'-'→OP-NEG` 臂的守衛從「僅 `TY-I64`」**放寬**為「`TY-I64` 或 `TY-F64`」——新增 `osym == '-' && h2m-vty-at(c, ov) == TY-F64` 臂（`mid = h2m-alloc(c, TY-F64)`、`h2m-emit(c, OP-NEG, mid, ov, 0, '', TY-F64)`），`-x`（f64）⇒`OP-NEG`，鏡像 Go `codegen.go:6235` `emitNeg` 的 float 分支（`fneg double %v`）、int 分支仍 `sub i64 0,x`；**零改 ps/cg/mir/h2m-ty-of**（`OP-NEG` 的 `fneg double` 發射 s48 已備、`cg` 依目的值型別分派）；這是 f64 值**首次端到端流經 h2m**（形參 `double`→`fneg double`→`ret double`）；⚠️ **操作數必為 f64 形參、無 f64 字面量**（`OP-CONST` 只發 `add i64 0, K` i64、無法產 `double` 常量），二元算術仍不收 f64；`!x`／`~x` 於 f64 主體仍 `unsup` 誠實門禁（`test-neg-f64-gate` 釘住邊界）；`h2m-test` **521→529/529**（新增 test-neg-f64-var／nested／gate 三函式），探針前向 exit **195** 與 Go oracle 同程式對拍（逐值 `-1 2 -6 3 -4`、總和 -61；`f64.to-i64` `#{buildin}` `llvm.fptosi.sat` 向零截斷；IR 反向三刀 `fneg→fadd 0.0`／雙負→單負／`fneg→fsub x,x` **237／19／216** 全改 exit；須 mutate 未 opt 原始 IR）；s55–s69 前向 73／47／92／188／72／134／164／134／221／91／46／149／109／43／255 零回歸；⚠️ `no vet src/std` 本輪計數 **1 ERROR**（與 s67/s68/s69 同，本件不觸 std 正交）；§5.3.4.cy，s70）／**M4-e 第十七件 f64 二元算術 `+ - * /`**（`h2m-lower-expr` `K-INFIX-EXPRESSION` 分派鏈把既有「僅 `TY-I64` 雙側」算術發射守衛**放寬**為「`TY-I64` 或 `TY-F64`」——新增 `fty`（兩側皆 `TY-F64`）發射臂，`x op y`（f64）⇒`OP-ADD/SUB/MUL/DIV`（目的值 `TY-F64`）發 `fadd/fsub/fmul/fdiv double`，鏡像 Go `emitBinop` 按型別分派；新增 `osym == '/' -> bop = OP-DIV` 映射供 f64 側發 `fdiv`，**但 i64 側明確以 `bop != OP-DIV` 排除（`/ %` 需 `?i64` 除零→`err` 的 option 語義未建模、仍誠實門禁）**——同一 `OP-DIV` 在 f64 侧放行、在 i64 侧仍門禁為本件關鍵不對稱；承接 s70 首開的 f64 端到端通道從一元拓展到二元；**零改 ps/cg/mir/h2m-ty-of**（`fadd/fsub/fmul/fdiv double` 發射 s37 已備、`OP-DIV` 早在 `mir.no` 已定義；嵌套 f64 靠發射時 `h2m-vty-at` 讀實際值 id 型別、靜態推斷 `h2m-ty-of` 對 INFIX 仍只回 `TY-I64` 不受影響）；⚠️ 兩側操作數必為 f64 形參、無 f64 字面量（`OP-CONST` 只發 `add i64 0, K`）；`h2m-test` **529→542/542**（新增 test-arith-f64-add／mul-nested／div／mixed-gate／i64-div-gate 五函式），探針前向 exit **30** 與 Go oracle 同程式對拍（逐值 `4 7 5 7 12`、總和 286 遮罩 8 位＝30；`f64.to-i64` `#{buildin}` `llvm.fptosi.sat` 向零截斷；IR 反向三刀 `q1 fadd→fsub`／`q4 fdiv→fmul`／`q5 丟外層 fmul` **27／222／158** 全改 exit；須 mutate 未 opt 原始 IR）；s55–s70 前向 73／47／92／188／72／134／164／134／221／91／46／149／109／43／255／195 零回歸；⚠️ `no vet src/std` 本輪計數 **1 ERROR**（與 s67–s70 同，本件不觸 std 正交）；§5.3.4.cz，s71）／**M4-e 第十八件 f64 二元比較 `< <= > >= == !=`**（`h2m-lower-expr` `K-INFIX-EXPRESSION` 分派鏈在原 s71「i64 臂＋f64 算術臂」外**新增 f64 比較臂**——以 `is-arith`/`is-cmp` 旗標對 `bop` 歸類，`fty==1 && is-cmp==1` ⇒`OP-CMPLT/CMPEQ/CMPNE/CMPLE/CMPGT/CMPGE`（目的值 `TY-I64`、非 f64）發 `fcmp <pred> double` 後 `zext i1→i64`（`!=` 用 `une` 保 NaN），鏡像 Go `emitCmp` 按左操作數型別分派；**順帶收緊 s71 過寬 f64 臂**（曾對一切 `bop` 放行、dest `TY-F64`）為算術+比較兩族——位/移位/邏輯於 f64 不落任一路 ⇒ 誠實門禁（`test-bit-f64-gate`/`test-logic-f64-gate` 以 `(r f64)` 釘住畸形 `and i64 %fd`）；**零改 ps/cg/mir/h2m-ty-of**（`fcmp`+`icmp`+`zext` s37 已備、六比較映射早已存在）；比較結果恆 i64（走 `%v`）與算術 dest `TY-F64`（`%fd`）分岔為本件關鍵；⚠️ 真 Nolang `x<y` 得 bool（`cannot assign bool value to i64`），self-host 型別表無 bool 故以「比較即 i64」等價建模、oracle 用 `b = x < y`＋`b -> r = 1` 折 0/1 對拍；`h2m-test` **542→560/560**（新增 test-cmp-f64-lt/eq/ne/arith-nested/mixed-gate＋bit/logic-gate 七函式），探針前向 exit **79** 與 Go oracle 同程式對拍（逐值 `1 1 1 1 0 0 1`、加權和 79；IR 反向五刀 c1 olt→ogt／c3 oeq→one／c5 ole→oge／c6 oge→ole／c7 內層 olt→ogt **78／75／95／111／15** 全改 exit、含 0↔1 兩向；須 mutate 未 opt 原始 IR）；s55–s71 前向零回歸＋i64 家族 s66–s69 IR 逐位元組相同；⚠️ `no vet src/std` 本輪計數 **1 ERROR**（與 s67–s71 同，本件不觸 std 正交）；§5.3.4.da，s72）／**M4-e 第十九件 f64 字面量降級**（`h2m-lower-expr` **新增 `K-FLOAT-LITERAL`（kind 29）臂**——讀 raw（slot1＝源 token 原文、非 slot0 %v 值）、誠實門控 `raw.contains('.')`、放行則 `h2m-alloc(TY-F64)`＋`h2m-emit(OP-CONST, cid, 0,0, raw, TY-F64)`（raw 置 sym 槽）；**同步改 `cg.no` OP-CONST 臂**——`cg-vty-at(vty,d)==TY-F64` ⇒ `%fd<d> = fadd double 0.0, <syms[k]>`（LLVM 無法命名裸雙精度常量、以 fadd 0.0 物化）、否則維持 `add i64 0,<x>`——**s55 起首件需動 cg.no 之降級件**（前十八件皆零改 cg，此件如實標注）；取 raw 非取值因 LLVM textual 雙精度字面量文法須含小數點（slot0 %v 吞 .0 ⇒ '2.0'→'2'），raw 無點者（如 '1e5'）誠實門禁；slot-decl 零初始化 OP-CONST 永不見 TY-F64（h2m.no:320）⇒ 新 cg 分支只由字面量路徑可達；`h2m-test` **560→572/572**（新增 test-f64-lit-arith/cmp/gate 三函式），探針前向 exit **91** 與 Go oracle 同程式對拍（逐值 `1 1 0 1 1 0 1`、加權和 91；IR 反向六刀改各函式 fadd 常數 **90／89／95／83／75／27** 全改 exit、含 0↔1 兩向；須 mutate 未 opt 原始 IR）；s55–s72 前向零回歸＋i64 家族 s66–s69 與 f64 形參家族 s70–s72 探針 IR 逐位元組相同；⚠️ `no vet src/std` 本輪計數 **1 ERROR**（與 s67–s72 同，本件不觸 std 正交）；§5.3.4.db，s73）／**M4-e 第二十件 f64 局部變量／控制流槽化**（槽機構認 TY-F64：h2m-ty-of 推 f64 字面量與算術/比較族、slot-decl 鋪 alloca double（零初始化攜 sym='0.0'）、var-read LOAD 白名單增 F64；cg OP-ALLOC/STORE/LOAD 依 cg-vty-at 分岔發 double 翼；h2m-test **587/587**、cg-test 347/347、cg-runtime 60/60；探針七函式全含控制流前向 exit **77** 與 Go oracle 同程式對拍；IR 反向七刀 **76／79／73／69／93／109／13** 全改 exit 含 0↔1 兩向；s66–s73 探針 IR 逐位元組相同；vet 計數 1 ERROR 與本件正交；§5.3.4.dc，s74）／**M4-e 第二十一件 i64 除／模除零護欄降級**（h2m 運算符表補 '%' ⇒ OP-MOD、i64 發射臂取消 bop != OP-DIV 排除；除/模落 cg 早在 s38/s39 就緒的 cg-div-guard plain 護欄路徑——除零結果定義化為 0 + stderr 報告，**零改 cg/ps/mir/ty-of**；實測發現 checker 口徑：`a i64 = x / d` 宣告＋初值被拒（?i64→i64），須先宣告 plain 再重賦值才達 Go plain 路；h2m-test **599/599**、cg-test 347/347、cg-runtime 60/60；探針七函式前向 exit **111** 與 Go oracle 同程式對拍（stderr 逐字一致）；IR 反向七刀 **110／109／107／103／127／79／47** 全改 exit；s66–s74 探針 IR 逐位元組相同；vet 計數 1 ERROR 與本件正交；§5.3.4.dd，s75）／**M4-e 第二十二件 u64 除／模無符號護欄降級**（h2m 新增 `uty` 分派——雙側整數族且至少一側 `TY-U64` ⇒ `OP-DIV/OP-MOD` 改寫為 `OP-DIVU/OP-MODU`（鏡像 Go `hir2mir` 的 `sourceUnsigned` 或路由）、新發射臂 dest `TY-U64`；落 cg 早在 s38/s39 就緒的 `cg-div-guard(..., sgn=0)` 路徑——查零、不查 (MIN,-1)，**零改 cg/ps/mir**；🔴 實測撞出 `h2m-ty-of` 與 `h2m-scan` 前掃描槽註冊的重耦合（缺 U64 infix 推斷臂 ⇒ 槽註冊 -1 ⇒ mem 模式三處 mark，register 模式全綠的誤導表象），同步補該臂；🔴 對拍撞出 Go 側編譯期常數摺疊對 u64 除法走有符號口徑（MAX/2 折成 0、MAX%10 折成 -1），執行期真實路徑正確 ⇒ oracle 高位元用例改經 env 取不透明值（正交既有 quirk，本件不改 `src/`）；h2m-test **619/619**（+20）、cg-test 347/347、cg-runtime 60/60；探針六式前向 exit **63** 與 Go oracle 同程式對拍（stderr 逐字一致）；IR 反向八刀 **62／61／59／55／47／31／59** 全改 exit（K5/K6 為簽／無簽分岔靶）、報告呼叫刀 exit 沒有變而 stderr 變空；s66–s75 探針 IR 逐位元組相同；vet 計數 1 ERROR 與本件正交；§5.3.4.de，s76）／**M4-e 第二十三件 u64 比較族無符號降級**（h2m 在既有 `uty` 分派上把 `OP-CMPLT/LE/GT/GE` 改寫為 `OP-CMPLTU/LEU/GTU/GEU`（鏡像 Go `hir2mir` 同一 `switch`）、`==`／`!=` 保持原 op（Go 口徑「eq/ne 與符號無關」）、比較發射臂 dest **恆 `TY-I64`**（0/1 而非 u64，與 s76 除模臂分岔）；落 cg 自 s36 就緒的 `icmp u* i64`＋`zext i1→i64` 四臂，**零改 cg/ps/mir**；🔴 `h2m-ty-of` 的整族 U64 推斷臂必須同步開比較例外（`.de` ④ 耦合的反方向——s76 靠「非除模必 mark」撐住槽寬推錯無害，本件解除比較門禁後該前提失效，mem 模式對 `f = x > y` 的後續 i64 寫全數 mark）；h2m-test **619/619→648/648**（+29，新增 9 測試＋門禁下移的 `test-arith-u64-bit-gate`）、cg-test 347/347、cg-runtime 60/60；探針八式（含 mem 槽 `>=`、高位 `>`／`<` 簽／無簽分岔靶、`==`／`!=`）前向 exit **255** 與 Go oracle 同程式對拍（oracle 守衛折 0/1、高位元經 env 取不透明值）；IR 反向九刀 **254／253／251／247／239／223／191／127／251** 全改 exit（K5/K6 簽／無簽靶、K9 實參次序刀與 K3 同位而刀類不同）；s66–s76 探針 IR 逐位元組相同；vet 計數 1 ERROR 與本件正交；§5.3.4.df，s77）／**M4-e 第二十四件 u64 算術族 '+ - *' 放行**（h2m 在既有 `uty` 分派上新增算術發射臂 dest `TY-U64`——**不重映射**（Go MIR 無 OpAddU/OpSubU/OpMulU，64 位寬簽／無簽位元相同）、**零改 cg/ps/mir/ty-of**（s77 的 ty-of「比較⇒I64、其餘⇒U64」拆分已天然對齊算術槽寬）；cg `!= TY-F64` 默認臂直接吞 U64 dest 發裸 `add/sub/mul i64`，鏡像 Go plain 路「bit-identical」；溢出 `with.overflow` 只在 option 路、`?u64` 仍不表達（同 s75/s76 口徑）；🔴 本件無簽/無簽分岔靶，s76 留的「非除模必 mark ⇒ 槽推 U64 無害」陳舊註解隨門禁解除改寫；h2m-test **648/648→670/670**（+22，新增 8 測試：裸三式／字面量翼／嵌套／mem 槽／slot-u64 耦合／mixed 仍門禁；s76 的 add-gate 紅測翻正拆除）、cg-test 347/347、cg-runtime 60/60、ast-test 系 HEAD 工具鏈既有 bug #85 正交失敗；探針八式（`+ - *`／`x+2`／`(x+y)*2`／mem 槽／MAX+1 與 0−1 回繞）前向 exit **255** 與 Go oracle 同程式對拍（env 不透明高位元、回繞不加 `#{overflow=wrap}`）；IR 反向八刀 **254／253／251／247／239／223／253／191** 全改 exit（刀型制：助記符互改＋實參次序＋mem 斷鏈＋回繞斷言翻轉）；s66–s77 探針 IR 逐位元組相同；vet 計數 1 ERROR 與本件正交；§5.3.4.dg，s78）／**M4-e 第二十五件 u64 位運算／移位族 '& | ^ << >>' 放行**（h2m 在既有 `uty` 分派上新增位運算發射臂 dest `TY-U64`——`& | ^ <<` **不重映射**發裸 `and/or/xor/shl i64`（Go 路由表無衍生可鏡像、逐位與符號性無關）；唯一重映射 `>>` ⇒ `OP-SHRU`發 `lshr i64`（鏡像 Go `emitBitwise` 對 OpShr **恒發 lshr**——「nolang >> 是邏輯移位」；`.dg` 留的「不收 vs 收 OP-SHRU」分歧裁定收；自舉 s35/s36 的「i64=ashr、u64=獨立 op」設計在 u64 側與 Go 會師；**零改 cg/ps/mir/ty-of**）；`&& ||` 與位運算 bop 同碼（s68 遺留），u64 上裸 and/or 不等價邏輯語義 ⇒ `is-logic` 旗標排除、門禁測下移至 `x && y`；🔴 i64 `>>` 口徑分歧陳帳（自舉 ashr vs Go lshr，負數右移分岔靶，待後續件定奪）；h2m-test **670/670→694/694**（+23，新增 9 測試：裸四式／shr-lshr 含 ashr 缺席負向／字面量移位量／嵌套／slot-u64 耦合／mem 槽）、cg-test 347/347、cg-runtime 60/60、ast-test/ck-sig 正交基線同 s78；探針八式（基礎五式／mem 槽 `f=x&y⇒f=f|1`／🔴 `MAX>>1` 簽/無簽分岔靶／`1<<63` 符號位回繞）前向 exit **255** 與 Go oracle 同程式對拍（env 不透明高位元、期望值顯式 u64 標注）；IR 反向八刀 **254／253／251／247／239／191／223／127** 全改 exit（K6 全 suite 唯一簽/無簽刀；K8 對調刀只落移位式——and/or/xor 可交換無鑑別力）；s66–s78 探針 IR 逐位元組相同（13/13）；vet 計數 1 ERROR 與本件正交；§5.3.4.dh，s79）／**M4-e 第二十六件 i64 '>>' 口徑裁定——全族無條件重映射 OP-SHRU 恒發 lshr**（鏡像 Go OpShr；s35 i64=ashr 推翻、cg ashr 臂轉死代碼；首個非加性件：s67 IR 單行差異重基線、執行值不變；h2m-test 698/698、oracle 同 exit 255、刀 8/8 含 4 枚分岔刀；§5.3.4.di，s80）／**M4-e 第二十七件 u64 前缀 `-x`／`~x` 放行**（`K-PREFIX-EXPRESSION` 分派鏈新增兩 `TY-U64` 發射臂：`'-'`⇒`OP-NEG`（dest `TY-U64`→`sub i64 0`，二補回繞 mod 2^64）與 `'~'`⇒`OP-CONST(-1)`＋`OP-XOR`（dest `TY-U64`→`xor i64`，bit-not）；`'!'` 於 u64 **保持誠實門禁**（裸 `xor 1` 翻最低位≠邏輯非）；🔴 `TY-U64` 與 `TY-I64` 同 LLVM 型別／`%v` 命名空間 ⇒ u64 前綴 IR 與 i64 前綴**逐字節相同**，型別正確性靠 (a) `h2m-test` 閘僅對 `TY-U64` 放寬＋dest 型別碼釘 `TY-U64`、(b) 值語義刀共同鎖；**零改 `cg`／`ps`／`mir`／`h2m-ty-of`**（整數發射臂 s35/s48/s55 已備、prefix 型別遞迴早已就緒）；h2m-test **698→715/715**、探針 exit 255、oracle 同 exit 255（`#{overflow=wrap}`）、刀 **7/7**；屬 s79「u64 前綴僅 i64」陳帳缺口的自然償還；§5.3.4.dj，s81）／**M4-e 第二十九件 u64 邏輯族 `&& ||` 放行**（h2m u64 位運算臂撤 `is-logic == 0` 排除、旗標退場——探針實釘 Go 對 u64 `&& ||` 即裸位形 `and/or i64` 非短路（12&&10⇒8、0||5⇒5），s79「同碼⇒不等價、與真短路後置」假設被推翻，放行即鏡像；門禁測 `test-arith-u64-bit-gate`／s67 `test-log-gate` 翻正為 `test-logic-u64-*`／`test-log-u64-mem`；**零改 cg/ps/mir/ck**（s68 同碼復用、cg 發射臂已備）；函數形「r u64=x&&y」Go checker 拒（表面 bool）⇒ oracle 走頂層形；h2m-test **715→721/721**、IR 探針 exit **15** == oracle 頂層形裸 exit **15**、刀 **5/5**、s66–s81 前向值全同；§5.3.4.dl，s83）／**M4-e 第三十件前綴 `~` 綁定口徑複核＋哨兵重鑲**（§5.3.4.cx 關鍵點 4 🔴 待查項三面實測緊綁定==Go 關閉；實作零改；ps-test 38→42 哨兵；刀 4/4、前向 IR 16/16 SAME；§5.3.4.dm，s84）／**M4-e 第三十一件 (MIN,-1) 護欄翼執行面實釘**（§5.3.4.dd「執行面留待專門件」尾款償清——值面 /⇒MIN、%⇒0 不觸 stderr、exit 7==oracle；實作零改；h2m-test 721→735 翼哨兵；刀 4/4、前向 IR 18/18 SAME；§5.3.4.dn，s85）M4-d ⬜   | M4-a：`cg-runtime.no`＋`cg-rc.no`＋`check-rc-balance`，**16/16**`opt` rc=0diff 0 刪除行M4-b：`mir.no`＋`cg.no` 發 CONST/ADD/SUB/MUL/CALL/ALLOC/STORE/LOAD/RET，**13/13**`let-add` 執行 **exit 6**M4-c：多基本塊 + `BR/CONDBR/CMPLT`（alloca 傳值無 PHI），含**回邊/循環**，`lt10(5)+lt10(15)`→**exit 3**`sum4()`→**exit 6**字符串（首个非 i64 型別 `%str-long`）：`@.s<k>` 全局字面量前置 pass＋三步 `insertvalue`＋`extractvalue` 取 len，`slen()`→**exit 3**字符串拼接（首个 RC 消费者）：`@str_concat` 13 行逐字照抄＋`prelude-full` 唯裝配點（順序有斷言），`cat()` 輸出 **`abcd`**exit **4**多參調用：`OP-CALL` 的 `bs` 從佔位改為**參數個數**（破壞性語義變更，已同步唯一呼叫點），`add2(3,4)`→**exit 7**`%str-long` 跨基本塊：`SALLOC/SSTORE/SLOAD` 三件套（第三個槽命名空間 `%ss<id>`），`pick(0)`→**exit 2**`pick(1)`→**exit 6**`vec`（第四個值命名空間 `%vc<id>`）：`%vec = { i64, i64, i64 }` + 4 個 helper（刻意不照抄 Go 的 inline 展開），十次 push 強制擴容 0→4→8→16 後求和 ⇒ **exit 45**ASan 無報告；`cg-test` **54/54**`cg-runtime-test` **30/30**帶型別簽名（`cg-emit-cfg-t` + `TY-I64/STR/VEC`）：形參/返回值可按型別取 `i64`/`%str-long`/`%vec`，值命名空間由 `cg-val-prefix` 單一來源決定（`mix(n i64, s str)` ⇒ `%v1`+`%sv2` 交錯），`mix/sident/mk` ⇒ **exit 14**帶型別 CALL（值型別表 `vty` 按值 id 索引 + `cty` 按指令索引）：`caller2` 在函式內發 `call i64 @mix(i64 %v1, %str-long %sv2)`，`caller2()`+`mk()`+`sident()` ⇒ **exit 14**`option`（`%option = { i64, [3 x i64] }`，第五個值命名空間 `%op<id>`）：`OPTNONE/OPTSOME/OPTTAG/OPTISOK/OPTGET` 五個 op，`OPTSOME` 用 Go 同形的一次 insertvalue 給 tag + slot[0]；`pick(n)=n<10?some(n):none` + `g(n)=isok+payload` ⇒ **exit 8**（`g(7)=8``g(15)=0`）；`cg-test` **78/78**`cg-runtime-test` **33/33**s26–s29 續：`RETAIN`/`RELEASE` 原語（只作用 TY-STR，`%dp<k>`/`%rel<k>` 按下標命名；`cg-rc.no` 事件碼改名 `RC-RETAIN`/`RC-RELEASE` 消同名衝突）⇒ `cg-test` 86/86`clang -O2` exit 4**ASan 零報告**；嵌套 `STRCAT`（中間堆串 `sv3`/`sv5` 各自 RETAIN+RELEASE）⇒ **99/99**exit 6ASan/LSan 零報告；option 的 `?str` 載荷**內聯**進 24B slot（`%str-long` 恰 24B ⇒ 免裝箱；data 指標須 `ptrtoint`/`inttoptr` 非 bitcast）⇒ **107/107**exit 4ASan 零報告；`struct`（`%struct.point` 收歸 prelude 唯一發射`%st<id>` 第六命名空間鏈式 `insertvalue` 中間名 `%sm0<k>`）⇒ **112/112**`cg-runtime-test` **35/35****雙函式模組 199 行 `opt` rc=0 + `clang -O2` exit 90 + ASan 零報告**型別重定義反證 `opt: …:7:1: error: redefinition of type`s30 續：`STRUCT-SET`（**讀舊出**新值，欄位值 id 走 `xa[k]+1` 連續約定）+ `STALLOC`/`STSTORE`/`STLOAD`（結構體槽 `%sts<id>`，第七命名空間）⇒ **119/119**四基本塊回邊的 `counter()`（`while i<5: st.count++`）206 行模組 `opt` rc=0`clang -O2` **exit 5**ASan 零報告；**兩個負向對照**（刪循環內 `STSTORE`SET 寫錯欄位）皆 **exit 0** ⇒ 證明 SET 是純 SSA 值不配槽等於沒寫s31 續：結構體**多型別**——型別碼改 `TY-STRUCT-BASE + 結構體 id`（`%struct.s<k>`），宣告改由 `cg-runtime-struct-decls(sfc)`（`sfc[id]`=欄位數）唯一發射prelude 不再帶結構體；`STRUCT-MK` 按 `bs[k]` 循環展開（初值 `zeroinitializer`中間名 `%sm<k>_<j>`）⇒ **123/123**`cg-runtime-test` **37/37**同模組兩個結構體（`s0`{3,4}=34`s1`{1,2,3}=123）206 行 `opt` rc=0 + `clang -O2` **exit 157** + ASan 零報告；**兩個負向對照**（`s1` 宣告成 2 欄位 ⇒ `invalid indices for insertvalue`；漏發 `s1` 宣告 ⇒ `invalid type for null constant`）s32 續：結構體**欄位型別**——`cg-runtime-ty-name` 收成型別碼→型名的唯一映射（從 `cg.no` 遷入 `cg-runtime`，`cg-ty-name` 只轉發），宣告側加 `sft`（欄位型別碼**拼接表**，游標展開無 stride 上限），`MK`/`GET`/`SET` 按值自身的 `vty`/`cty` 選型別名與命名空間 ⇒ **127/127**`cg-runtime-test` **37/37**`%struct.s0 = type { %str-long, i64 }` 的 `hold()`（`'abcd'.len + 9`）`opt` rc=0 + `clang -O2` **exit 13** + ASan 零報告；**負向對照**（宣告欄位順序寫反 ⇒ `insertvalue operand and field disagree in type`）⚠️ **str 欄位的 RC 未做（§11 B11）**：本輪 e2e 只用 `STRCONST`（無 RC 頭），ASan 乾淨**不**代表 str 欄位安全s33 續：結構體**欄位 RC 原語**——`OP-STRUCT-RETAIN=37`/`OP-STRUCT-RELEASE=38`（`xa`=結構體值 id`bs`=**欄位位掩碼**），逐位置位各發 `extractvalue %struct→%str-long→data` + `call @nolang_rc_retain/release` 三步；**刻意不讓 `STRUCT-MK` 自動 retain**（操作數可能是 `STRCONST` 全局常量，retain 會讀到全局對象之外的頭；且 `vty` 只有型別沒有所有權）⇒ **127→133/133**`cg-runtime-test` **37/37**`hold()`（`'no'+'lang'` 存入結構體取出後再拼 `'lang'`，`.len + 27`）的 204 行模組 `opt` rc=0 + `clang -O2` **exit 37** + 補屬性 ASan **exit 37 零報告**；**三个負向對照**：刪 `STRUCT-RETAIN` ⇒ **exit 134 `heap-use-after-free READ of size 6`**（`@str_concat` 的 `memcpy`）刪 `STRUCT-RELEASE` ⇒ exit 37 無報告（**無鑑別力**，洩漏方向）重複 `STRUCT-RELEASE` ⇒ **exit 134 `READ of size 8`**（`release` 讀 rc）🔴 **門禁口徑修正（§11 B12）**：`clang -x ir -fsanitize=address` 對 IR 輸入**完全不插樁**（最小反例 exit 0`__asan_load*` 零個）——ASan pass 只插樁帶 `sanitize_address` **函式屬性**的函式，clang 前端處理 `.ll` 輸入時不加 ⇒ s26–s32 的ASan 零報告只覆蓋 libc 攔截器s34 續：結構體**作一等值**——形參/返回值（`define %struct.s0 @bump(%struct.s0 %st1)`）與嵌套欄位（`%struct.s1 = type { %struct.s0, i64 }`）**零 emit 變更即通**，本件把有臂未實測變成有測試釘住⇒ **133→146/146**`cg-runtime-test` **37/37**三個 e2e（`mk/bump/total` **exit 8**嵌套 **exit 16**邊界 RC **exit 7**）`opt` rc=0 + `clang -O2` + 補屬性 ASan 零報告；🔴 **撞出真 bug 並修掉**：字面量全局從 `@.s<k>` 改 `@.s.<函式名>.<k>`（`cg-lit-name`）——兩個函式各自第 k 條 `STRCONST` 撞名 ⇒ `opt: redefinition of global`（實測訊息指名 `@.s1`），而 s29–s33 的 e2e 全是單一業務函式 + 無字面量的 main故從未觸發（判據：全局名只含指令下標 ⇒ 必撞，B10 從具名型別擴到全局符號）**五個對照**：父欄位宣告成 `i64` ⇒ `insertvalue operand and field disagree in type`漏發子宣告 ⇒ `invalid type for null constant`**宣告順序寫反 ⇒ 照樣 exit 16（否證子型別必須先宣告，LLVM 具名型別惰性解析）**`STRUCT-RELEASE` 挪到 call 前 ⇒ ASan `heap-use-after-free READ of size 6`（釘住參數是引用語義caller 的 release 必須晚於最後一次使用）s35 續：ALU 家族——`OP-CMPEQ/NE/LE/GT/GE=39–43 / OP-AND/OR/XOR/SHL/SHR/DIV/MOD=44–50`（12 op，全 `i64` 有符號標量：`and/or/xor/shl/ashr/sdiv/srem` + `icmp <pred>`+`zext`；`SHR` 必 `ashr` 非 `lshr`除零不插護欄 §11 B14）⇒ `cg-test` **146→160/160**（`test-alu` +14，含 `lshr` 缺席負向對照）`cg-runtime-test` **37/37**e2e `probe-s35.no`（djb2 鏈＋位運算＋6 比較）219 行 `opt` rc=0 + `clang -O2` **exit 161**；⚠️ 驗證在釘死 `v0.4.13`（HEAD Go 側跨模組結構欄位回歸，`cg/mir/cg-test` 逐位元組未變）s36 續：無符號 ALU 家族——`OP-SHRU/DIVU/MODU=51–53 / OP-CMPLTU/LEU/GTU/GEU=54–57`（7 op，全 `i64`/`%v`：`lshr/udiv/urem` + `icmp <u-pred>`+`zext`）＋型別碼 `TY-U64=4`（走 cg-ty-name/cg-val-prefix 默認臂 ⇒ 仍 i64/%v）⇒ `cg-test` **160→176/176**（`test-alu-unsigned` +16，含 not ashr/sdiv/slt 負向對照）`cg-runtime-test` **37/37**e2e `probe-s36.no`（無符號取值鏈）196 行 `opt` rc=0 + `clang -O2` **exit 18**（反向探針：CMPLTU 誤發 slt ⇒ exit 19，證符號性有鑑別力）；⚠️ 同 s35 驗證在釘死 `v0.4.13`且需 `DEVELOPER_DIR`s37 續：`f64` 算術家族——按型別分派（不新增 op）`OP-ADD/SUB/MUL/DIV/MOD` 依 `vty[d]==TY-F64` 發 `fadd/fsub/fmul/fdiv/frem double`，比較依 `vty[x]==TY-F64` 發 `fcmp oeq/une/olt/ole/ogt/oge`（`!=` 用 `une` 保 NaN）＋型別碼 `TY-F64=5`（真独立 LLVM 型別 `double` + 独立值命名空間 `%fd`）＋安全讀 `cg-vty-at`（越界回 TY-I64，修掉 s37 引入的越界段錯誤）⇒ `cg-test` **176→197/197**（`test-alu-f64` +21）`cg-runtime-test` **37/37**零回歸e2e `probe-s37.no` 198 行 IR `opt` rc=0 + `clang -O2` **exit 5**（反向探針：型別誤映射 opt rc=1；`oge` 誤發 `ogt` exit 5→4）⚠️ 同 s35/s36 驗證在釘死 `v0.4.13`且需 `DEVELOPER_DIR`下一步：逐欄位 RC 的**自動放置**（B11，需所有權位）→ 跨函式所有權轉移（B13）→ 整數除零的 option 語義降級（B14 語義半項，`select` 護欄 s38 + stderr 報告 s39 已落地）→ M4-d 接 M5 ／**M4-e `h2m` AST→MIR 降級已續推至 s99n（件號 54，§5.3.4.ea–.eo）**：s55–s97（2026-11-06，共 43 件，§5.3.4.cj–.dz）完成直線式 i64 → 簽名/調用 → 控制流/跨塊槽 → 花括號短路鏈 → 塊終結 → 計數/區間/容器遍歷 → 值匹配 → 實參池 args → 邏輯 `&&`/`||` → i64/u64 除零護欄 → u64 全族 → i64 `>>` 裁定 lshr → f64 槽化與 `%` → bool/char 字面量 → TY-OPT 控制流鋪槽（當時 `h2m-test` **845/852**、`cg` 347／`cg-runtime` 60／`ck` 20）；**其後 s98（2026-11-08，§5.3.4.ea）清掉 cg `OP-SHR` ashr 死臂；s99–s99n（2026-11-09，14 節，§5.3.4.eb–.eo）把 struct 定義／欄位訪問／形參返回值／跨塊槽／跨函數／欄位型別（str·f64·嵌套·`[]i64`）／欄位 RC 取得與 scope-exit 釋放／vec 欄位就地索引／所有權 provenance（`ownn`·`ownv`·`rdval`·`rdown`·`retset`，s99m）／vec 切片字面量（`K-SLICE-LITERAL`⇒`OP-VECNEW`/`OP-VECPUSH`、`@vec_free`、`OP-VEC-FREE = 94`，s99n）逐族落地**；`0fbbe684`（11-10）再重構 struct lowering 與所有權處理。現況 `h2m-test` **1031/1037**（紅 6 皆既有 s98 optmatch）、`cg-runtime-test` **84/84**、`cg-test` **358/358**（⑦ 解鎖並校正 16B 斷言）、`cg-str16-test` **41/41**；✅ 2026-11-11 Go 後端 `%str-long` 改 16B `{ i32, i32, i8* }`，selfhost `cg-runtime.no`／`cg.no` **已於 2026-11-12 同步清償**（§11.2 B28／§11 後 ⑥；`cg-runtime-test` 84/84、新增 `cg-str16-test` 41/41、Go helper 本文逐字相同）；**M4-d 接線已落地（2026-11-12，§11 後 ⑧）**：`h2m-lower-module` 在 AST 上就地合成 `main`（末位 `exit(E)` → 輸出參 `__noc_r`，無 `exit` ⇒ `0`）、新增 `compiler/src/link.no`（DR-2：只調 `clang -x ir`，不依賴 `opt`／`llc`）、`drv.cmd-build`／`cmd-run` 支援 `-o OUT FILE` 與 `FILE -o OUT` 雙序、`drv-build-test` **16/16**、e2e `build`／`run` 與 Go oracle 同值（**exit=42**）、`opt -passes=verify` rc=0；**s100 `print`／`eprint` 內建降級已落地（2026-11-12，§11 後 ⑨）**：新增 `OP-PRINT = 95`（`bs[k]` 為 kind，一 op 覆蓋 stdout/stderr × i64/str/換行/空格）、prelude 補 `@digits`／`@print_i64`／`@print_str`／`@eprint_*`／`@.nl`／`@.sp`、`h2m-lower-print` 含三條誠實門禁（值型別／插值擋板／語句位），`drv-build-test` **31/31**、`dump-print` 過 `opt`＋`clang` 執行輸出逐位元組等於 oracle；**L4 全語料首度量測**：169 檔中真 SAME **2**（`ifelse.no`／`colon-loop.no`，皆本輪由 0 起增益）、空 SAME 4（`tagged-enum-*`，oracle 亦建不過）、DIFF 163 且**無靜默錯碼**；**s101 `...` 佔位陳述＋s102 字面量插值已落地（2026-11-12，§11 後 ⑩）**：`tok.ELLIPSIS3 = 92` 與範圍運算子 `ELLIPSIS = 65` 分離、`ps` 建 `K-EMPTY-STATEMENT`、`h2m` no-op 臂消費（語料 74 檔含 `...`）；插值按「三檔分類（無字段／裸標識符／其它）」逐段發 `OP-PRINT`，無 spec 的 `{ident}` 與權威逐位元組同結果（`fmt-int(n,'')` 正文即 `n.to_str()`），`{name:spec}`／表達式字段／多實參模板形／`{{` `}}` 仍計 unsup；L4 真 SAME **2 → 4**（新綠 `for.no`／`guard.no`）、全語料 unsup **11,857 → 11,436**、86/169 檔下降、`drv-build-test` **42/42**、`lx-test` **81/81**；**s103 值位塊匹配（`r = { c -> v  -> d }`）已落地（2026-11-12，§11 後 ⑪）**：`h2m-scan` 前掃描按 LetStatement 節點 id 合成結果槽 `@smv<id>` 並在 entry 統一 `OP-ALLOC`（**不在降級途中補 alloca**——否則迴圈體每迭代新攤一份棧），`h2m-lower-surface` 加第 5 參 `snm`／出參 `r` 與值位分支（逐臂「降臂值 → `OP-STORE` 進槽」、匯聚塊 `OP-LOAD` 交回），臂值非 `i64`／臂體非「inline 塊包單表達式陳述」／`valueCtx` 未置位一律誠實門禁；`h2m-test` **1031/1037 → 1060/1066**、`drv-build-test` **42/42 → 53/53**；⚠️ 並記下一個**先於本件存在**的語義分歧——`{}` 無兜底臂的多臂鏈在權威側降成「獨立 if（每條命中的臂都跑）」而 noc 短路（`syntax.md` rule 1 與實現不一致，待拍板，本輪不動）；餘 `?str/?vec` 載荷、`option` match 臂解構、err/tag=2 裝箱、下標／方法調用／`#` 導入／block-as-value／`ok(...)` 條件臂（L4 主體殘差）、multi-out、TY-VOID、M5–M8 仍待續。**s104（見 §11 後 ⑫）**：`h2m` 補 `str` 相等/不等降級臂（`==`/`!=` 兩側皆 `TY-STR` ⇒ `OP-STEREQ`/`OP-STNEQ`，**零改 cg/mir**——兩 op 與 `@str_eq` 早已就位），並同步修 `h2m-ty-of` 的 `str` 對 `str` 分支（缺它則 str 比較/拼接只在 `mem==1` 掛——同一份碼直線式能編、進控制流就 5 條 unsup）；`h2m-test` **1060/1066 → 1080/1086**、`drv-build-test` **53/53 → 63/63**；全語料 unsup **11,354 → 11,163**（25 檔降、**0 檔升**），自舉模組合計 **2,456 → 2,368**；並以臨時插樁量出「unsup 落在哪個 AST 節點型別」的直方圖，據此判定**下一輪的閘是 `#` 模組導入**（611 條 `K-CALL-EXPRESSION` 標記全卡在「點號被調者」＝跨模組），非任何單一運算式族。**s105（解析器保真度）**：`ps-is-struct-def` 的「型別後終結符」只認 NEWLINE/COMMA/RBRACE/EOF，`COMMENT` 落進 fallback ⇒ **欄位帶 `;` 尾註釋的結構體整塊退回 `blockUnknown`、從未登記**（Go 的 `nextToken()` 自行跳過 COMMENT，故其 `look()` 看不見——兩側對「型別後面那個 token」判斷分歧）。修法是新增 `et == tok.COMMENT` 臂並**即時計數**（主迴圈的 NEWLINE 臂不計數，只跳過會讓「每個欄位都帶尾註釋」的結構體得 `nfield==0`）。影響：`ast.no` 的 `ast` 12 欄位裡 3 個帶註釋 ⇒ 該結構體未入表 ⇒ 155 個函式簽名被判 bad；修後 15 個自舉模組的簽名被拒 **250 → 166**、自舉模組**實際產碼函式數** `ast.no` 3→8／`lx.no` 2→3；⚠️ 自舉模組 unsup 反而 **2,362 → 3,198**（簽名通了 ⇒ 函式本體才被嘗試，body 內每條不支援各記一條），而**全語料 173 檔逐檔 `diff` 完全相同（11,315 → 11,315、`unsup==0` 5 → 5）**；`ps-test` **39/42 → 41/44**。**〔2026-11-23 as-built 補記，原文保留為歷史〕** M4-e 已續推至 **s152**（§12 ㉜–§70）：`h2m-test` **1365/1365**、`cg-test` **363/363**、`lx-test` **81/81**、`ps-test` **52/52**、`ck-test` **20/20**、`build-package-test` **8/8**、`drv-build-test` **63/63**、`pkg-ll-test` **10/10**、`pkg-sigs-test` **5/5**、`pkg-ll-call-test` **5/5**、`ps-err-test` **46/46**、`cg-str16-test` **41/41**、`cg-runtime-test` **114/114**、`ck-sig-test` **50/50**、`tok-test` **62/62**、`diag-test` **7/7**、`util-test` **27/27** 全綠；唯一紅燈 `ast-test` **43/48**（5 條 kind 期望過期，非工具鏈問題，見 §71 ③）。⚠️ **上列綠燈仅在 v0.4.28 代次工具鏈（`tmp/s148/wt`，`d21fbb35`）下可重現**——HEAD `d236a956` 的 v0.4.29+ 工具鏈對 `compiler/src` 報 **12 ERROR**、L0 僅 5/18 綠，詳見 §71。**〔2026-11-26 as-built 補記〕** M4-e 已再推至 **s175**（元素為具名結構體的切片：`TY-SVEC-BASE = 8` 取代 s162 的純 `TY-VECSTRUCT`，外加 `OP-VECGETSTP = 128`／`OP-OPTGETST = 129` 兩 op；改動四檔 `mir.no`／`cg-runtime.no`／`cg.no`／`h2m.no`，`h2m` 內 `TY-SVEC-BASE` 引用 11 處），並完成 v0.4.34→v0.4.37 的工具鏈代次漂移適配（**v0.4.37 另見 §97**：`# path _` 廢棄別名导入＋selfhost 佔位變數清理；v0.4.34→v0.4.36 內容為v0.4.35 `310e15a5` 47 站改寫、v0.4.36 `9b70438a` 41 站改三臂 option match＋`compiler/tests` 20 檔匯入路徑遷至 `test/src/`）。當日證據分兩段：① 以 v0.4.35-dirty 二進位 `./bin/no build compiler` **rc=0**、`Build successful`，產物 `compiler/dist/compiler version` ⇒ `'noc v0.0.1-m0'`（**S0→noc 層成立**）、`ast-test` **48/48 ALL TESTS PASSED**；② ⚠️ S0 二進位其後被重建為 **v0.4.36-dirty**（mtime 15:14），在新二進位下 **`no build compiler` 轉為 1 ERROR**（`lx.no:1666:16 nolang-codegen: unknown callee sb.init in func lx.dump`；**2026-11-26 第二輪已歸因**——乾淨重建後仍重現（真劣化），觸發點為 `compiler/main.no:32` 的 `# /compiler/src/util/sb.sb _`，規避見 §98）且全量 L0 重掃為 **16 綠／2 紅**（`h2m-test` **1395/1437**、42 條 FAIL：s99c 14／s99d 13／s99k 7／s99m 7／`s162 vecstruct len ty` 1；另一紅燈 `ck-test` rc=1）；輪內普查 LF 273／ID 21／dropped 191／unsup 464（⚠️ 非同台，不得作差額，詳 §95）。DR-1 定點**仍未收斂**（本輪未跑 L5；**第三輪**以乾淨二進位重跑普查得 **`'LF:` 7,940／`'ID:` 420／`'DB:` 16,213／unsup 8,034／dropped 94**，口徑與 §95 不同、只作新基線，且 `ck-test` 修法已驗證未落盤——詳 §99）。詳 **§95–§99** |
| **M5** | 驅動層：`build` / `run` / `vet` 的 CLI 與 clang 調用                                     | 🟡 **切片 1–5＋6① 已落地；端到端行為閘（6②）仍阻塞** | `build-package-test` 8/8、`pkg-sigs-test` 5/5、`pkg-ll-test` 10/10、`pkg-ll-call-test` 5/5（§6.6／⑭／⑮）；⬜ 擋在 h2m 整包本體降級（約 5,749 unsup），且 `#` 模組導入見 **B29**；⚠️ 現行 S0 另有**套件模式 1 ERROR**（`lx.no:1666 sb.init`，**B31**）；S0→noc 層見 ⑯——2026-11-26 曾以 v0.4.35-dirty 二進位重驗 `./bin/no build compiler` **rc=0**、產物 `compiler/dist/compiler version` ⇒ `'noc v0.0.1-m0'`；⚠️ S0 二進位其後重建為 **v0.4.36-dirty**（mtime 15:14），此 rc=0 **不再成立**（`lx.no:1666 sb.init` 1 ERROR）；**〔2026-11-26 第二輪〕** 已用乾淨重建的 v0.4.37 二進位確認為**真劣化**，並把觸發點定位到 `compiler/main.no:32` 的 `# /compiler/src/util/sb.sb _`——**規避（刪該行或改裸匯入）在副本上 `-check` rc=0，且能完整 build 出可執行的 `noc v0.0.1-m0`**；⚠️ 規避**尚未套用回 `compiler/`**，故 `compiler/` 本身仍是 rc=1；**第三輪**二進位再重建後複驗仍 rc=1（§99）；✅ **第四輪已把裸化規避落進 `compiler/main.no`，`compiler/` 恢復 rc=0 並 build 出 `tmp/noc-s1x`（L0 轉 17 綠／1 紅）——見 §100**。詳 **§98／§99／§100** |                                                                                      |
| **M6** | 定點：S0→S1→S2→S3 + 三路交叉編譯（§3.1 / §3.2）                                            | 🔴 **未收斂**：S0→S1 已達成（⑯）；S1→S2 阻塞於 `drv.pkg-ll` 整包 unsup，L5 未重跑 | ⑯（`tmp/s154/noc-s1`）／⑰；s175 後**未**重測定點（§95 DR-1 狀態）；三路交叉編譯見 §3.2 |                                                                                      |
| **M7** | 精確所有權分析（`insertDrops` 那一整套）                                                       | ⬜ 未開始   | —                                                                                      |
| **M8** | 後置：`fmt` / `lsp` / `tools`（不阻塞定點）                                                | ⬜ 未開始   | —                                                                                      |

**M2 收官（2026-10-27，s8y `261ab91c` 落地後驗收）**：

- **判據**（§7.1 L2）：全語料 `no ast` dump 逐位元組一致
- **實測**：語料 `tests src/std`（**655 檔**，含 mem-safety/golden 子目錄）以 `/tmp/noc-s81`（s8y 後代碼現建）對 `./bin/no`（當代 HEAD）串行掃描 ⇒ **DIFF 清單為空，655/655 SAME0 回歸**抽驗防橡皮圖章：`bigint.no`（175 KB dump）`database/sql.no``tests/2.no` 三檔 `(rc, sha256(stdout))` 兩側一致且 SUT 輸出非空
- **L0 全綠**：`no run compiler/tests/{util,tok,lx,ast,ps}-test.no` ⇒ **27/62/45/48/38 = 220 斷言 0 失敗**⚠️ 其中 ast-test 的 `test-unsupported-is-live` 哨兵本輪遷移：s8y 把 `interfaceMethod` helper 接線後，舊哨兵（dump `InterfaceDefinition` 必計 1 unsup）失效——改用仍未接線的 `annotationStructField`（`AnnotationStructValue` kind 9 tape 帶 `OP-HELPER`）作缺線計數感測器，`ast.unsupported` 機制的非假斷言證明得以延續
- **vet 門檻**：`no vet compiler/src` ⇒ 19 ERROR（既有基線，無一新增）
- **收斂軌跡**（2026-10-27 當日連續增量）：s8q（pipeline 同位差）→s8r（module-path 接收者回傳型）→s8s（`[?]T` 回傳參數）→s8t（死碼臂 warnings＋裸可空宣告 Doc）→s8u（MapLiteral 複合標註）→s8v（let-RHS 推斷家族）→s8w（鏈式裸 if 尾隨 else＋切片參數補登記）→s8x（多重指派逗號後目標專用解析器，`tests/2.no`）→**s8y（裸型名陳述＋運算符重載剥 `?`＋介面繼承清單，`bigint.no`＋`database/sql.no`）⇒ DIFF=0**逐輪記錄見 §5.3.4.ac–ak
- **晉級**：`./bin/no build -cc zig -o /tmp/noc-s81 compiler`（含 ast.no 收官註釋修訂，位元組级行為與 noc-s80 同源）


### 6.1 M1 的實作要點（與 §5.2 互補）

- **`lx.no` 是 `src/lexer/lexer.go::scanToken()` 的逐分支移植**；公開入口是 **`dump(src str) (out str)`**（`noc` 未來的 `tokens` 子命令與 L1 的 oracle 都走同一個包／同一份判準）`dump` 的輸出**刻意不帶尾端換行**（`print` 會自己加一個）
- **SHS 合規**：無一等函式值無指針無 `#{c}` FFI無模組級可變 `let`；所有可變狀態顯式傳遞（`lx lxst` 結構體，§5.1.4）
- ⚠️ **本檔踩過並寫進檔頭註釋的三個坑**（完整表見 §2.1.1）：
  1. **`;` 是行註解**，**不能**當敘述分隔符（初版因此產生 33 個未閉合塊）；
  2. **`x -> { … }` 是 match 臂**（最多執行一次），**不是** while 迴圈 —— 迴圈要寫 `(cond) { … }` 或 `{ … } (cond)`；
  3. **跨模組常量在間接依賴下靜默為 0**，作運算式運算元時**硬編譯失敗**（§2.2.8）
- **loop 重寫**：初版把 15 處 `go -> { … }` 當迴圈用 ⇒ **每個掃描迴圈都只跑一次**（SUT 對任何輸入只吐 1 個 token）全部改寫為前綴 while 形式後才對
- **regex flags 迴圈**曾**無限迴圈**（`tests/regex-literal.no` 逾時）：原因是 `hit` 同時當迴圈條件與迴圈內重置，遇到非字母時迴圈體既不前進也不改條件 ⇒ 改為在迴圈**體內**設 `stop` 旗標（對應 Go 的 `else { break }`）
- **讀檔必須逐位元組無損**：`drv.cmd-tokens` 用 `fs.read-bytes` + `to-bytes-str()`，**不是** `fs.read-str`（§2.2.9）；否則所有非 ASCII 註解被二次編碼，且 **`rc` 測不出來**


### 6.2 M2 的進度與**前置**（截至 2026-10-11）

**已完成的前置**（屬 M1 的詞法 API，但只為 M2 而做）：

- **`lx.scan-all(src) (r []tk)`**：把整份原始碼掃成結構化 token 陣列（含結尾 `EOF`）
  動機：M1 時 `lx-scan-token` 是掃描 + 渲染成字串，只有 `dump` 一個消費者
  若為解析器另寫一份掃描，兩份必然漂移，而 **L1 只保護其中一份**⇒ 重構為
  **掃描只填 `tk` 結構**；`dump`（經 `lx-fmt`）與 `scan-all` 都是它的下游
  重構後 **L1 675/675 不變**——這就是重構沒改行為的證據
- **`compiler/tests/lx-test.no`（45 斷言）**：其中 `test-no-alias` 專門釘住
  `push` 是**深拷貝**若 `[]tk` 的 push 退化成別名，`scan-all` 會全錯而
  `dump` 全對 ⇒ **L1 照不到**

**進度（2026-10-11 更新）**：`ast.no`（節點 + arena，1423 行）與 `ps.no`（解析器，2859 行）**已開工並持續增量推進**（見 §6.3）；`ty.no`（型別）`ann.no`（註解）尚未開始

**開工前必讀 §5.3.1**：該節現在是**格式契約**（`noc` 必須逐位元組復刻的那一份），不再是盲點警告

**原已知的驗收缺口——兩項均已關閉（2026-10-10）**：

| # | 缺口 | 處置 | 證據 |
| --- | --- | --- | --- |
| 1 | `no ast` **不印註解**（P0-③） | ✅ 新增 **`-annotations`**，依樹序點查 side-table（**絕不 range** 那張 map） | 語料實測 **287 條 / 88 檔**；`TestAnnotationsFlagIsWired``TestNoAnnotationsByDefault` |
| 2 | **節點覆蓋不全**（9 種塌成 `<unknown>` + 4 類只印殼） | ✅ `dumpNode` 由 40 → **71** 個 case；所有 `Node` 欄位/切片元素都遞迴 | 語料 `<unknown>` **319 → 0**；`TestCorpusHasNoUnknownNodes`（已證偽：刪一個 case ⇒ 24 檔 FAIL） |

✅ **已關閉（2026-10-10）**：`noc` 已實作 `ast` 子命令 ⇒ **L2 從 UNAVAILABLE 轉為可執行**，且 `--sut /tmp/noc-s0` 全語料 **30/30 SAME / 0 DIFF**（見 §6 表 M2 行與 §6.3）

**節點盤點與錯誤訊息目錄**：見 [`nolang-ast-grammar.md`](nolang-ast-grammar.md)（由 `scripts/ast_inventory.py` 從 Go 原始碼機械抽取；含 71 個節點的欄位／建構函式，以及 **168 個錯誤訊息站點**——這是 M2/M3 要逐字重現的清單）


### 6.3 M2 解析器覆蓋進度（逐增量，截至 2026-10-11）

`ps.no` 已支援的句法（每項都有 byte-identical fixture 釘住）：

| 增量 | 內容 | fixture |
| --- | --- | --- |
| 基礎 | Program / ExpressionStatement / IntegerLiteral / Identifier / 行尾無換行 | `t0``t1` |
| let 語句 | `x = expr`（含**僅字面量才合成** NamedType 推斷，見下） | `t2` |
| 函式定義 | `name = (params) { body }`（現經 `ps-is-func` 判定） | `t3` |
| 中綴優先級 | `ps-op-prec` 逐值復刻 Go `precedences` 表（含 quirks：`SHL/SHR/AND`→PRODUCT`OR/XOR`→SUM）；左結合用嚴格 `>` | `t4`（`1 + 2 * 3`）`t8`（跨行 `1 +\n2`） |
| 前綴 | `-` / `!`（`-3` **不摺疊**，仍是 PrefixExpression） | `t5` |
| 顯式型別標註 | `w i64 = 5`（NamedType **不帶** inferred） | `t6` |
| 括號 / nil / float | GroupedExpressionNilLiteralFloatLiteral（value 走 `to-f64().to-str()` 對齊 Go `%v`，raw 保留原文） | `t7` |
| **呼叫運算式** | `f(a, b, …)` ⇒ `CallExpression{fn, args}`，slot0=args 字串渲染 (NON-ZERO)，count slot0=迭代次數；Function kid + 每個 Argument kid | `t9`（`f(1, 2)`） |
| **成員運算式** | `a.b` ⇒ `DotExpression{receiver, property}`，slot0=property 名（OF-FIELD），一個 kid=Receiver | `t10`（`a.b`）`t11`（`y = a.b(1)` ⇒ Call 包 Dot） |
| **if / if-else** | `if cond { … } [else { … }]` ⇒ `IfExpression` **三 kid**（Condition/Consequence/Alternative），缺 alt 也要 push 0 占位；Header 為裸 `IfExpression`（無 `{}`） | `t12`（`if true { x = 1 } else { y = 2 }`）`t13`（函式體內 `if r == 1 { … }`） |
| **Program.warnings 計數** | `psst` 新增 `warn i64` 欄位；`ps-parse-if` 每遇到一個 `if` 就 `p.warn = p.warn + 1`（與 Go `expr.go::parseIfExpression` 中 `saveWarning` 同構）；`parse` 將 `p.warn.to-str()` 寫入 slot0，使得 `Program{warnings: N}` 能如實呈現 | `t12``t13` |
| **切片字面量** | `[e1, e2, …]` ⇒ `SliceLiteral{elements: N}`，slot0=元素數渲染 (NON-ZERO)count slot0=迭代次數每個元素一個 kid；`ps-parse-let` 偵測到 SliceLiteral RHS 時合成 `SliceType{inferred}`（包一層 `NamedType{elem, inferred}`），元素型別由首個元素 kind 推斷（INT→i64/FLOAT→f64/STRING→str/BOOL→bool/空或巢狀→預設 i64），復刻 Go `stmt.go` 的推断路徑 | `t14`（`[1,2,3]` / `['a','b']` / `[]`） |
| **索引運算式** | `left[index]` ⇒ `IndexExpression{Left, Index}`（裸標頭無 `{}`兩個 kid**無槽位**）；在後綴迴圈中與呼叫/成員一同分派（一律绑定不比較 prec）；index 用 LOWEST(0) 優先級解析鏈式 `m[0][1]`（左嵌套）`f(x)[2]`（Call 被索引）皆自然由後綴迴圈迭代舆 `a[1..3]` 範圍切片（SliceExpression）**共用同一 LBRACKET 臂**，由 `..` 分流（見下行） | `t15`（`a[0]` / `a[i+1]` / `m[0][1]` / `f(x)[2]`） |
| **定長陣列** | `name [N]T = [e1, …, eN]` ⇒ `LetStatement{type: ArrayType, value: ArrayLiteral}``ArrayType{size: N}`：slot0=inferred（明示→'false'不印）child0=Sizechild1=Elem（NamedType）；`ArrayLiteral{size, elements, wasSliceLiteral: true}`：slot0=elements 字串(OF-LEN)slot1='true'(OF-FIELD bool)count0=元素數(KIDS 迭代)kid0=Size（沿用型別側 sz 節點）+ 元素 kids`size` 欄位是 OF-NODE-STRING（由 child 推得**不占字串槽**）復刻 Go `stmt.go:1210-1218` 的 SliceLiteral→ArrayLiteral 轉換（`WasSliceLiteral=true`）分派守衛 `+3==RBRACKET && +5==ASSIGN` 专认 `] IDENT =`，自然排除 `a[0] = x`（那是 `] =`） | `t16`（`arr1 [3]i64 = [1,2,3]` / `arr2 [2]i64 = [10,20]`） |
| **範圍切片** | `a[lo..hi]` ⇒ `SliceExpression{Left, Range}`（裸標頭兩 kid：LeftRangeExpression）；`RangeExpression{start, end, leftInc, rightInc}`：**固定兩 kid [Start, End]**，缺席端以 0 占位（`node-string(0)='<nil>'` ⇒ 標頭印 `start: <nil>`，guarded CHILD 跳過不印）；slot0=leftInc（開 `[`→true）slot1=rightInc（閉 `]`→true / `)`→false）；start/end 皆 OF-NODE-STRING不占槽與 IndexExpression **共用後綴 LBRACKET 臂**，靠 `hasStart` 快照 + `..`(ELLIPSIS) 判定分流覆盤 Go `parseSliceExpression`；`a[1..3)``a[..3]``a[1..]``a[..]` 全同 | `t17`（五種範圍形） |
| **Map 字面量** | `name [K]V = { k1: v1, … }` ⇒ `LetStatement{type: MapType, value: MapLiteral}``MapType{}`（裸空標頭，inferred=false 不印）：slot0=inferredkid0=Key(NamedType)kid1=Value(NamedType)；`MapLiteral{pairs: N}`：slot0=pairs 字串(OF-LEN)count0=KIDS 迭代數**kid 序與 ArrayLiteral 相反**——dump 源碼序是先 `for Pairs`（KIDS）後 `node(MapType)`（CHILD），spec_gen 保留源碼序 ⇒ kid0..N-1=MapPair**最末 kid=MapType**；`MapPair`（裸標頭）：kid0=Keykid1=Value（皆 guarded CHILD）`[K]V` 舆 `[N]T` 共用 `name [` 前綴，靠 +2 令牌型別分流（INT→陣列 / IDENT→map）K/V 為單 IDENT 型名形（`[str]i64`）；巢狀值型 `[str][]i64`  deferred⚠️ **Nolang 字面量引號反转**：`"a"`=CharLiteral（僅單字元）`'text'`=StringLiteral；map key 可為 char / identifier / int，皆走 ps-parse-expr-prec | `t18`（`{"a":1,"b":2}` / `{}` / `{k1:10,k2:20}`） |
| **結構體字面量** | `Ident{ field: val, … }` ⇒ `StructLiteral{type, fields}`（type 是**字串**型别名非子節點）slot0=型别名slot1=fields 數(OF-LEN)count0=KIDS 迭代數；kid 序=各 StructField（僅 KIDS無 CHILD）`StructField{}`：slot0=nameslot1=arraySize('0'→kvn NON-ZERO 略過；未設會印空 `arraySize: `!)slice/readonly/sealed 留''(P-TRUE 略過)；kid0=Type(0 占位 guarded)kid1=Value（皆 CHILD）後綴 LBRACE 臂新增，由 `ps-is-struct-lit`（跳 trivia 後首非 trivia 為 `IDENT COLON` 或空 `{}`）守衛，避免误捕 match（`->`）/enum（`,`/`=`）；型别名由 `ps-dotted-name` 重組：Identifier→slot0 名（`Point`）DotExpression→`ps-dotted-name(kid0 Receiver) + '.' + slot0 property` 递归（`net.Conn` / `a.b.C` / `pkg.Sub.K`）其他回退 node-string空 `{}` / 巢狀 `Outer{inner: Point{x:1}}` / char值 `Box{v:"a"}` 皆同 | `t19`（`Point{x:1,y:2}` / `Empty{}` / `Box{v:"a"}` / `Outer{inner:Point{x:1}}`） |
| **明示切片型別標註** | `name []T = [e1, …]` ⇒ `LetStatement{type: SliceType, value: SliceLiteral}``SliceType{}`（裸空標頭inferred=false 不印）：slot0=inferredkid0=Elem（NamedType）；RHS `[..]` 經 primary 自然建 SliceLiteral（複用 t14 路徑，含空 `[]`→elements 0 不印）舆 `[N]T`（+2 INT）/`[K]V`（+2 IDENT）**共用 `name [` 前綴**，靠 +2 令牌分流——此臂要求 +2 為 RBRACKET（空括 `[]`）+3 IDENT elem+4 ASSIGN元素引號反轉同 map（`"a"`=CharLiteral）巢狀 `[][]T` / `[]net.Conn` deferred | `t20`（`[]i64=[1,2]` / `[]str=["a","b"]` / `[]i64=[]`） |
| **限定名 struct literal** | `net.Conn{…}` / `a.b.C{…}` 等**點分限定型名**的 StructLiteral：型别名不再是 kind-name `DotExpression`而是重組後的點分字串新增 `ps-dotted-name(t, node)` 递归：`Identifier`→slot0名`DotExpression`→`dotted(kid0 Receiver) + '.' + slot0 property`（slot0=propertykid0=Receiver，同後綴 DOT 臂的建法）LBRACE 臂由 `node-string(idx)` 改调 `ps-dotted-name(idx)`；非 struct 的 dot 链（`a.b.f()` / `x.y.z`）不受影响 | `t21`（`net.Conn{host:"x"}` / `a.b.C{x:1}` / `net.Conn{}` / `pkg.Sub.K{x:1,y:2}`） |
| **函式字面量（带型別參數）修正** | 復刻 `d.signature` 的子節點深度與 Parameter 的 kid 區`name = (a T, b T) { body }` ⇒ `FunctionDefinition{name}` 下依序挂 `Parameter`（各带 `NamedType`）+ `BlockStatement`**兩個真实 bug**：（一）`ast.no` OP-SIG 把 `signature` 误以 `depth`（非 `depth+1`）呼叫 ⇒ 0 參數不可見≥1 參數時 `Parameter` 塌成 Program 同層兄胏（修正：dump.go FunctionDefinition:281 / FunctionLiteral:409 皆 `d.signature(sig, depth+1)`，ast.no 改 `depth+1`）；（二）`ps-parse-param` 只 push Type 一個 kid，但 Parameter spec 有 **2 個 guarded CHILD**（TypeDefaultExpr），dumper 位置式讀 kid0/kid0+1 ⇒ kid0+1 读到下一個全域 kid（body 的 Identifier）⇒ 多一个幽靈子節點（修正：恒 push 兩槽，Type 缺席用 0DefaultExpr 恒 0） | `t22`（`(x i64){…}` / `(a i64,b i64){…}` / `(){…}`） |
| **match 明示形 desugar** | `subj: { pat -> body … }` ⇒ **parse 期** desugar 成 if/else 鏈（⚠️ **2026-10-19 分歧記錄**：此為 **noc 現態**；bin/no 的 parser 現已保留 `SurfaceMatch`不展開——S1 收官（翻轉 `b918dba9`刪舊降糖路徑 `d6965622`，詳見 `nolang-parser-lowering-invariants.md` §22），故 `DumpWithOptions` 對 bin/no 會印出 `SurfaceMatch{arms: N}` 而非 IfExpression 鏈本分歧使 L2 oracle 在含 match 的語料上偏離（實測 264/653 檔），裁定與收尾見 §5.3.3）規則：①非 wildcard 臂 `pat` ⇒ `IfExpression{cond: InfixExpression{==}[Ident subj, pat], consequence: 臂區塊, alternative}`；②**每個臂區塊先塞合成 `LetStatement{name: it, value: subj, synthetic: true}`**（slot0='it'slot1='true'kid[0]=Type 缺席以 0 佔位kid[1]=Ident）；③運算式臂 ⇒ `BlockStatement{inline: true}[it, ExpressionStatement{e}]`區塊臂 ⇒ `BlockStatement{}[it, stmts…]`（inline 未設）；④相鄰非 wildcard 臂 ⇒ 後臂包成非內聯 `BlockStatement{}[ExpressionStatement{IfExpression}]` 作 alternative；末臂無 else 時 alt=0；⑤wildcard `_`（`tok.UNDERSCORE`=88，**非** IDENT）⇒ 其臂區塊**直接**作前一 if 的 alternative；若最外層只是 wildcard ⇒ 包成 `IfExpression{IntegerLiteral{value:1}（ps-mk-true，無 raw）, blk, 0}`**範圍**：識別元主體 + 字面量/識別元/wildcard 型樣 + 運算式/區塊臂；**延後**守衛option/enum 完整型樣複雜主體（呼叫/索引）**坑**：相鄰兩條 `cond -> {blk}` 陳述若條件用**活的** `ps-peek(p)` 會在跨臂迭代時**随位置重評**誤觸（同 §2.1.1 LBRACE 臂教訓）⇒ 改快照 `at = ps-peek(p)` 後 `{ at == UNDERSCORE -> {…}  at != UNDERSCORE -> {…} }` 互斥雙臂另：區塊臂（`{ y = 5 }`）在 let-RHS（CTX_EXPR）為 oracle parse errormust end with expression，只准在**陳述層** match 出現 | `t23`（`n:{1->10}` / `k=n:{1->10;2->20}` / `w=n:{1->10;_->0}` / `b=n:{true->1}` / 陳述層區塊臂） |

|  |  |  |
| --- | --- | --- |
| **多重指派（MultiAssignStatement）** | `a, b, … = expr` ⇒ `MultiAssignStatement{targets: N}`（RHS 常為多返回值呼叫）slot0=targets 數（kvc NON-ZERO，未設會印空 `targets: `）overflow slot1 留''（kvs 空略過）；**kid 序依 dump 源碼序**：先 N 個 targets（KIDS`set-count(0,N)`）後 1 個 value（guarded CHILD，缺席以 0 佔位）**父後建**：先把所有 target 與 value 子樹解析完，再 `add(parent)`依序 `kid-add`（共享 kids 游標）分派守衛在 `ps-parse-stmt` 的 IDENT 分支：`nxt_typ == tok.COMMA`（首 token 為**裸識別元**且緊接逗號）；因 `ps-op-prec(COMMA)=0`，`ps-parse-expr-prec(t,p,0)` 自然在逗號處停下不會把 `a, b` 吞成單一運算式**範圍**：僅**識別元目標**（`a, b = f()``m, ok = fs.read()` 含點分方法呼叫 RHS）；**延後**索引/點分作目標（`x[0], y = f()`，首 token 非裸 IDENTgate 漏判）與巢狀 tuple（`a, b = 1, 2` 的 `, 2` 依 oracle 現況本就被拆成獨立 ExpressionStatement，noc 復刻一致）**坑（見 §2.1.1）**：match 去糖成的 if/else 鏈把各臂區塊的區域變數**提升到同一函式作用域**——若新臂用了兄弟臂已佔用的變數名（如 `tn` 在明示型別標註臂是 `tt.lit`=**str**，新臂卻當 **i64** 用），型別 checker/codegen 會合併成 str ⇒ `t0 > 0` 變成字串做 gt 比較`push` 變成str 塞進 []i64的 MIR codegen 錯修法：新臂所有區域變數加唯一前綴（`maTargets/maT0/maTn/maVal/maK`） | `t24`（`a, b = foo()` / `p, q, r = bar(1)` / `x, y = get-pair()` / `m, ok = fs.read()`） |
| **可為空型別（NullableType）** | `?T` 型別標註 ⇒ `NullableType`（**裸標頭無任何欄位**（連 IsInferred 也不印）**1 個 guarded CHILD=Type**）新增共用 `ps-parse-type(t, p)` 遞迴型別解析器（子先於父）：`IDENT`→NamedType（明示→不設 inferred）`? T`→NullableType[內層]`[] IDENT`→SliceType[NamedType]（elem 僅單 IDENT 形）接線兩處：①`ps-parse-stmt` IDENT 分支新增 `nxt_typ == tok.QUESTION -> { name; ps-parse-type; expect ASSIGN; expr }` 臂⇒ `LetStatement{type: NullableType, value}`（`IDENT ?` 於陳述層只可能是可為空標註——傳導 `?=` 是 `tok.QUESTION_ASSIGN`(77) 不同 token）；②`ps-parse-param` 型別段改用 `ps-parse-type`（原只認裸 IDENT），使輸入參數 `(x ?i64)` 正確建 Parameter{type:NullableType}（否則 `?` 不被消費→防呆 bump→`i64` 被當第二個參數→幽靈節點，部分形還可能掛死）dump 端 ast.no 早已有 `K_NULLABLE_TYPE -> '?' - type-string(kid0)`（ast.no:630），故本片**纯 parser 側**⚠️ **重大發現**：NullableType 在真實語料幾乎**只出現在回傳元組** `f = (params) (out ?T) { }`，而當時 `ps-is-func` 只認 `(...) {`——遇到 `(...) (...) {` 直接不判為函式整段 misparse**該回傳元組缺口已由下一片（t26）補足**，本片先釘住可單獨驗證的 `?T` let 標註 + nullable 輸入參數 | `t25`（`a ?i64 = 1` / `b ?[]i64 = [1,2]` / `c ?str = 'x'` / `f = (x ?i64) { y = 1 }`） |
| **回傳元組函式定義（FunctionDefinition results）** | `name = (params) (results) { body }` ⇒ `FunctionDefinition`，**回傳值也建為 Parameter**於 `signature()` 接在輸入參數之後Nolang 無獨立 return 節點：Go `d.signature` 先 `for Parameters` 再 `for Results` 平鋪渲染 ⇒ arena kid 區序為 `[generics…][inputs…][results…]` 連續，再掛 `body`（guarded CHILD）做法：`set-sig(t, idx, 0, inputs.len(), results.len())`（c3=泛型/c4=輸入/c5=回傳，ast.no:235signature() 由 base 依此三數切片，ast.no:1155）①**`ps-is-func`** 原只在首群組閉合後看 `nt`：`{`⇒函式否則 bail ⇒ 遇到 `(...) (` 直接判非函式改成三分岔快照臂：`nt==LBRACE`→r=1 停`nt==LPAREN`→**不中斷**（go 保持 true，續掃下一群組直到它閉合）其他→停（r=0）②**`ps-parse-func`** 於消費首 `(...)` 後加可選第二群組：`ps-peek(p)==LPAREN` 則再跑一次參數迴圈收进 `outs`，最後 `set-sig(0, params.len(), outs.len())` 並依序 kid-add inputs→outs→body**父後建**：所有 param（含 NullableType/SliceType 內層）與 body 子樹先建完再 `add(FD)`坑沿用：`nt` 用快照非活 `ps-peek`臂内不復用兄弟臂變數名（`outs`/`ro`/`m` 皆新名）`ps-is-func` 泛化後 `c = add(1)(2)`（鏈式呼叫）仍正確判非函式（第二群組閉合後 `nt` 非 `{`）**延後**：泛型參數 `[T]`（GenericParams，需 `set-sig` c3>0 + 另一條 `ps-is-func` 前置掃描）variadiccolon-syntax 方法定義 | `t26`（`(key str) (val i64, ok bool)` / `() (out ?i64)` / `(a i64, b i64, c []i64) (total i64)`） |
| **兵列迭代（ForStatement + IterationExpr）** | bare range-for：`var <- range-or-array [:] { body }`（**不使用 `for` 關鍵字**crc-64 等 std 主流形）新增 `ps-parse-for(t, p, vname)`，分派守衛在 `ps-parse-stmt` IDENT 分支 `nxt_typ == tok.ARROW`（`IDENT <-` 於述層即迭代）**兩個節點层位**：`ForStatement{label: }`（slot0=label`kv` 恆印；condWrapper/overflow 預設不印）有 **6 個 guarded CHILD**（dump 源碼序：Init,Condition,Update,CountExpr,IterRange,Body），迭代形仅後两者非零 ⇒ kid-add `0,0,0,0,ie,body`；`IterationExpr{var: i}`（slot0=var 名`kvs`）有 **2 個 guarded CHILD**（RangeRangeExpr）——区间形填 kid0（RangeExpression）陣列形填 kid1（運算式），另一方以 0 占位区间解析复用 t17 的 RangeExpression 建法（leftInc=開 `[`→true/`(`→falserightInc=閉 `]`→true/`)`→false两端可缺）⚠️ **两个坑**：（一）**冒號决定警告**——Go parseForStatement 在区间后：有 `:` 則消费（無警告）無 `:` 則 `saveWarning`（deprecated）故 `p.warn = p.warn + 1` 需同步（同 ps-parse-if），否则 Program 头 `warnings: N` 对不上；冒號检查用快照 `hd = ps-peek(p)`（活 `ps-peek` 在 ps-bump 消费 `:` 后会被下一臂重评⇒跨臂误加警告）（二）**陣列裸 IDENT 源与明示-match 相撞**——ps-parse-expr 后缀有 `IDENT COLON LBRACE`⇒match 臂（ps.no:833），`i <- a: { }` 的裸 ident 源会被该臂吃掉 `: {body}` ⇒SIGBUS修法：非区间源若 `IDENT` 且 `+1==COLON` 则**直接建 Identifier 节点**（不走 ps-parse-expr）；索引/呼叫形（`i <- a[0]:`idx 非裸 IDENT）不触发该臂仍走 ps-parse-expr**未验证但已知剩余缺口**：本增量解锁 crc-64.no 的 range-for（不再 SIGBUS），但该文件仍因 **`Doc:` 行註解**（noc 不发 comments）与 **u64 大常量的带符号值**（`18446744073709551615`→应 `-1`noc 误印 `20`）而 DIFF——**u64 常量部分已由 t28 `ps-int-lit-value` 解決**仅剩 `Doc:` 行註解為獨立增量**延后**：labelled `outer i <- r:`无大括號 inline 本体string 遍历（`i <- 'abc'`→RangeStr）；`for` 关键字形（`for i <- r { }`）已由 t29 解锁（见下方新列） | `t27`（`[0..8):` 含冒号 / `[0..a.len())` 无冒号→warning / `k <- a:` 陣列迭代） |
| **整數字面量值（IntegerLiteral value）** | 復刻 Go `parseIntegerLiteral`（expr.go:652-688）的 **value 計算**——`IntegerLiteral{value, raw}` slot0=`%d`(int64)slot1=`Raw`（原始文字）原 `tk.lit.to-i64().to-str()` 對 **hex/u64/i128 全錯**（`0xFF`→`35``18446744073709551615`→`20``10^22`→`20`）新增 `ps-int-lit-value(raw str) str`：①`0x/0X` 前綴⇒ base16否則 base10（Go 僅 `0x` 走 base0 自動偵測，十進位恒 base10 ⇒ `010`=`10` 非八進位）；②剝前綴+前導 0 後折疊低 64 位外層 `#{overflow=wrap}` ⇒ 自動得 `int64(uval)` 兩倍補數（`2^64-1`⇒`-1``2^63`⇒i64-min）；③**超出 u64⇒回 `0`**（Go `isBareIntToken` 分支：保留原始文字給 HIR S2）——hex 有效位 >16 即超十進位 >20 即超`==20` 逐位比 `'18446744073709551615'`探針覆蓋 `0x7fffffffffffffff`/`0xFFFFFFFFFFFFFFFF`/`18446744073709551616`/`9223372036854775808` 全 SAME⚠️ 純 dumper 側（ast.no 早渲染 slot0），**無須動 ast.no/asp.no**⚠️ **macOS 提升陷阱**（本增量踩到）：`cp noc-sN /tmp/noc-s0` 就地覆蓋 Mach-O 會令核心快取的代碼簽章失效 ⇒ 執行即 `killed: 9`（rc 137）輸出全空誤判29 fixtures 全 DIFF——實為簽章問題非代碼問題（同一 bytes 的 noc-sN 仍 OK）修法：**先 `rm` 再 `cp`**，或 `codesign -f -s - /tmp/noc-s0` 重簽另 **未納入**：hex 字面量的**型別推斷為 `byte`**（≤255 時 oracle 推 bytenoc 推 i64——屬 LetStatement 合成型別路徑，非 IntegerLiteral value 欄位）`1_000` 詞法（`_` 為合法識別元起始字元非分隔符⇒ oracle 拆成 `1` + `_000` ident，本就不在單 INT token 內無需處理） | `t28`（`0xff`/`0X1A`/`0xFFFFFFFFFFFFFFFF`/`007`/`010`/`18446744073709551615`/`9223372036854775808`） |
| **`for`/`while` 關鍵字迴圈（ForStatement 關鍵字形）** | Go `parseForStatement` 的 FOR 分支（stmt.go:2283+）`for` 與 `while` 在詞法層同 `tok.FOR`（靠 token `lit` 區分）新增 `ps-parse-for-kw(t, p)`，分派在 `ps-parse-stmt` 加 `tk.typ == tok.FOR ->`；共用 `ps-for-source(t, p)(src, srcExpr)`（從 bare `ps-parse-for` 抽出，僅回兩個 i64⇒**無結構體安全多回傳**）**三種帶 `{ }` 本體形體**：①`for { }` 無限⇒`Condition=BooleanLiteral{true}`（kid1）`warn+1`（2297）；②`for v <- range [:] { }`⇒`Condition=Identifier{v}`（kid1）+`IterRange=IterationExpr`（kid4）**無警告**（ARROW 分支跳過 2407；colon 可選有無都不警告）；③`for expr { }`/`while expr { }`⇒`Condition=expr`（kid1）`warn+1`（2407 for／2402 while）ForStatement kid-add `0,cond,0,0,ie,body`**關鍵區别**：bare 形（t27）**不設 Condition**（僅 IterRange+Body），關鍵字 range 形**多一個 Condition=Identifier**——這是兩者的 dump 差異來源⚠️ **不實作 C-style `for a; b; c`**：`;` 在 Nolang 是**行註解**⇒該形天然退化（`;` 註解掉後面全部），探針證實無合法 AST⚠️ **警告只計數**：`Program.warnings` 只是總數（slot0），個體順序不影響 dump⇒`p.warn=p.warn+warn` 放函式尾亦正確**延后**：labelled無大括號 inline 本體比較運算子退路（`for i < n:` 裸 ident 手動拼接形）C-style `,`/`;``in` 關鍵字（僅實作 `<-`） | `t29`（`for {}` / `for n>0 {}` / `for i<-a {}` / `for j<-a: {}` / `while n>0 {}` / `for k<-[0..3] {}`） |
| **`break` / `continue`（BreakStatement / ContinueStatement）** | Go `parseBreakStatement` / `parseContinueStatement`（stmt.go:1550/1570）`tok.BREAK`=19`tok.CONTINUE`=20新增 `ps-parse-break-continue(t, p, brk)`，分派在 `ps-parse-stmt` 加 `tk.typ == tok.BREAK/CONTINUE ->`**節點無 CHILD**，僅兩個字串 slot（均 `kv` 恆印）：slot0=labelslot1=kind（`labelKindName` ⇒ 'none'/'text'/'numeric'）⚠️ **kind 必须显式设**：`kv` 政策 P-ALWAYS（unset 也印）⇒ 裸 break 必须 `set-slot(1,'none')`，不能留空（否则印 `kind: `）⚠️ **標籤侦测不跳 trivia**：Go 消费关键字后直接看**紧邻** token——LABEL(`#N`)⇒numeric（literal 已剔 `#`）IDENT⇒text；否则（NEWLINE/RBRACE）⇒裸ps.no 的 NEWLINE **在 raw token 流里保留**（`ps-skip-trivia` 才跳），故 `ps-peek` 直接拿紧邻 token即可区分同列标签 vs 换行后的下一条陈述⚠️ **未覆盖（已由 t31 独立 if-then 增量解决）**：独立 `cond -> break` 箭頭形（parseStandaloneBody ⇒ IfExpression + **inline** BlockStatement 包裹）——break 節點本身已正确产出，但外围 standalone-箭頭形式待 t31labelled `outer: for`（oracle 拆成 `ExpressionStatement{outer}`+`ExpressionStatement{nil}` 退化形）亦待后续 | `t30`（裸 break/continue / `break #1` numeric / `continue #2` / if 内嵌裸 break） |
| **獨立 if-then desugar（`cond -> body` / wildcard `-> body`）** | Go `parseExpressionStatement` 的 standalone 分支（stmt.go:1695–1882）+ `parseStandaloneBody`（1593）+ `wrapStandaloneChainDepth`（1653）**這是 M2 目前解锁语料面最大的一片**（survey 显示 `ExpressionStatement{IfExpression}` 是 74 档的首个分歧节点）**无外层花括号的 `cond -> body` 在语句层被 desugar 成 `IfExpression`**（不是二元运算符——`ps-op-prec(RARROW)=0`，`ps-parse-expr` 天然停在 `->`）**形状（全部经 oracle 探针钉死 byte-identical）**：`cond -> expr` ⇒ `ExpressionStatement{IfExpression{cond, BlockStatement{inline:true}[ExpressionStatement{expr}], 0}}`；`cond -> { stmts }` ⇒ **非内联** `BlockStatement{}`（无 inline 标记）；`cond -> break/continue/return` 及 `cond -> IDENT = …`（let）⇒ 内联块**直接**包 `parseStatement` 产物（非 ExprStmt ⇒ 不可链）；行首裸 `-> body` ⇒ wildcard `IntegerLiteral{value:1}`（无 raw，复用 `ps-mk-true`）作 cond**链式** `a -> b -> c` 递归 nest 成 `if(a){ inline[ExprStmt{ if(b){ inline[c] } }] }`（每层的 body 表达式成为下层 cond）**rare else**：`cond -> {blk} -> alt` 当 wrap 吃光同列 `->` 后仍有 `->` ⇒ 作 alternative⚠️ **警告规则**：链式 lint（`WarnChainedIf`）仅在 `wrapStandaloneChainDepth` 进入时 `linkIdx==2`（即整条链已达第 3 个条件）触发**一次**，与链长无关——`a -> b`（2 条件）`a -> b -> c`（2 条件）⇒ warnings:0；`a -> b -> c -> d`（3 条件）⇒ warnings:1**实现**：新增 `ps-mk-standalone-if(t,p,cond)`（前置：当前 token 即 cond 后的第一个 `->`）`ps-standalone-body(t,p)(blk,tail)`（回两 i64无结构体⇒安全多回传；blk=本体块tail=可链的单元表达式）`ps-wrap-chain(t,p,blk,tail,linkIdx)`（递归，本层只需一次判定因递归已吃光后续 `->`）`ps-rarrow-same-line(p)`（`ps-peek==RARROW` 且 `p.toks[p.pos-1].typ != NEWLINE`，对齐 Go `prevToken.Type != NEWLINE`）`ps-parse-expr-stmt` 在 (A) 行首 `->`→wildcard(B) `expr` 后紧跟 `->`→standalone 两处 dispatch，**并把 standalone IfExpression 包一层 ExpressionStatement**（Go 回的是 `ExpressionStatement{IfExpression}`）⚠️ **本增量不触碰明示-match `subj: { arms }`**：探针证实 subject-match 输出 s26==s27 逐字节相同（standalone-if 只在无冒号处触发，不泄漏进 `ps-parse-match`）⚠️ **差分假象**：全语料 217 档输出变化，`diff` 行数指标对已严重分歧的大档（md5/ecdsa 数千行差）会因 diff 配对错位而虚报变差——真实回归检测须看s26 曾完全匹配 oracle 的档 s27 是否仍匹配（结果：0 真回归；view-optional.no 的 IfExpression 数 s26=18→s27=20=oracle，实证改善）**延后**：块状 bare-match `{ cond -> body }` 分类器（`classifyBlockAtCurrent`⇒blockMatch 与 struct-literal/普通块/`{name:{}}`/混合内容回退的高误分类风险）`(cond) { }` 前缀条件循环`x = A -> B` 的 let-管道值形（RTPipelineValue） | `t31`（`a -> b` / `c -> { x = 1 }` / `d -> e -> f`（2 条件无警告） / `-> g` wildcard / `h -> i = 9`（let 本体） / `j -> { y = 2 } -> k`（else）） |
| **註解歸位（`Doc:` 行前註解 + `Comment:` 行尾註解）** | Go `collectDocComments` + `setDoc` + `attachInlineComment`（stmt.go:2085 陳述迴圈parser.go:1354 setDocdump.go:850 comments()）**這是 M2 解鎖語料面最大的一片**（survey：`Doc:` 是 381/621 檔的首個分歧節點——幾乎每檔都有行前註解，而 noc 完全不發 comments）**noc 端 dumper 早已就緒**（`ast.no` 有 `doc`/`cmt` 欄位 + `set-doc`/`set-cmt` setter`comments()` 渲染器經 spec tape `OP-COMMENTS` 掛到對的節點），故本增量**純 ps.no 解析器改動**（ast.no/asp.no 不動）**語義（全部經 oracle 探針 d1–d7 釘死 byte-identical）**：①**行前註解**（獨立成行位於某陳述之上）⇒ 該陳述的 `Doc:`；同一群組可跨空行（空行不打斷群組），但 `commentGroupInline` **只渲染群組首條**（`List[0]`）②**行尾註解**（緊接前一陳述的同一行）⇒ 前一節點的 `Comment:`③`;` 與 `//` 兩種標記源碼等價，渲染一律正規化成 `//`（`.lit` 存標記之後的文字含前導空白）④附著於**陳述節點本身**（`LetStatement`/`ExpressionStatement`/`ForStatement`/定義節點皆收 Doc/Comment，非其內層表達式）**實現**：新增 `ps-skip-trivia-doc(t, p, prevIdx)`（跳 NEWLINE/COMMENT 的**同時**歸位：行前取首條回傳 docId行尾 `set-cmt` 到 prevIdx）與 `ps-cur-lit(p)`（`.copy()` 讀當前 token 的 lit，切斷與 toks 向量的共享——見檔頭釋放守則）改寫 `parse` 頂層迴圈與 `ps-parse-block`（兩者同形），以 `prev = s`（最後一個已建兄弟節點）驅動行尾附著`docId != 0 -> set-doc(t, s, docId)` 驅動行前附著⚠️ **換行偵測靠保留在 token 串中的 NEWLINE token**（本解析器不預先丟棄換行）：run 內尚未見 NEWLINE 且 `prevIdx>0` ⇒ 行尾，否則行前⚠️ **不重構 `ps-parse-stmt`**：迴圈先在呼叫前用 `ps-skip-trivia-doc` 掃淨 trivia，`ps-parse-stmt` 入口的 `ps-skip-trivia` 即成 no-op，不會重複吞註解；其內部其他 `ps-skip-trivia`（型別標註與值之間）均在子運算式**之前**非陳述尾，故行尾註解留在 `p.pos` 供迴圈捕捉**效果**：全語料逐位元組相同檔 **25 → 122（+97）**，`Doc:` 首分歧 381→4；差分回歸 **0**（s27 曾匹配 oracle 的 25 檔在 s28 全部仍匹配）**延後**：區塊收尾 `}` 前自成一行之註解（Go 歸 `block.TrailingComments`/`FreeComments`，本增量直接丟棄——僅 3–9 檔因此剩差）陳述中途（運算式 token 之間）的註解`#{...}` side-table | `t32`（行前多條含空行 / 行尾 Comment / `//` 標記 / 運算式陳述 Doc / for Doc / 函式內層 Doc+Comment） |
| **方法定義（`recvType.method = (params) [ (results) ] { body }`）** | Go `parseMethodDefinition`（decl.go:11–99，分派於 stmt.go:292–301）修復 `noc` 對 `str.to-i64 = () (val i64) { … }` 的 **busy-spin**（此前 `IDENT DOT IDENT =` 不匹配任何陳述臂→退回運算式→在 `=` `(` `{` 處誤吞`{` 永不閉合）**語義（oracle 探針 me1/me4/me5/me6 + dump-ast.no 釘死 byte-identical）**：desugar 成 `FunctionDefinition{name: 'recvType.method', methodDef: true}`，`self` 合成為首個輸出參數（Results非 inputs）`Parameter{name: self, type: NamedType{recvType}}`——`Results = prepend(selfParam)`，故 kid 區序 `[inputs…][self][results…][body]``set-sig` results 數 = 1 + 宣告回傳數⚠️ **methodDef = FunctionDefinition 第 3 個純量槽（slot2）**：該節點恰有 8 個 dump 純量欄（name/colonSyntax/methodDef/skipNamingCheck/overflow/builtinStub/builtinName/builtinGroup = s0..s7），`kvb` 需顯式 `set-slot(2,'true')`⚠️ **分派守衛** `IDENT DOT IDENT =` 且 `+4==LPAREN` 且 `ps-is-func==1`：`obj.field = value`（+4 非 LPAREN）或 `x = (expr)`（ps-is-func==0）一律 `p.pos = savePos` **還原**退回運算式陳述——非函式形的點號賦值絕不誤吞**實現**：新增 `ps-lit-at(p,k)`（向前看 k 讀 `.lit.copy()`）與 `ps-parse-method-func(t,p,fullName,recvType)`（進入時 pos 在輸入 LPAREN，重用 ps-parse-param/ps-parse-block，自建 self NamedType+Parameter 前置到 outs）**效果**：`tests/dump-ast.no` 由 busy-spin 轉為逐位元組相同；方法呼叫形 `s.to-i64()` 早已匹配**延後**：泛型方法 `IDENT DOT IDENT < …`（LESS 形）陣列/切片型別方法 `[n]t.method`（isArrayTypeMethodDefinition）限定接收者 `a.b.c.method``obj.field = value` 的 AssignExpression 形（屬獨立缺口） | `t33`（`point.zero = () (self point, ok i64) {…}` 明示 self 於 results / `vec.push = (v i64) {…}` 無回傳 / `grid.cell = (r i64, c i64) (idx i64) {…}` 輸入+回傳） |
|  |  |  |  |  |
| --- | --- | --- | --- | --- |
| **結構體定義（陳述位 `name { field TYPE ... }`）** | Go `parseStructDefinition`（decl.go:1257–1505，分派於 stmt.go:49–115 的 `IDENT LBRACE` + `classifyBlock`⇒blockStruct 守衛，parser.go:267–513）**注意與 t19 結構體字面量分流**：`Point{...}`（運算式右側）早已匹配；本片解鎖的是陳述位置的 `reader { fd i64 / buf []byte / pos i64 }` 型別宣告——此前 `noc` 把 `reader` 當成 `ExpressionStatement{reader}`把區塊內容拆成獨立陳述（survey：`StructDefinition` 是 80 檔首分歧節點）**語義（oracle 探針 s1/s2/s3 + bufio/tar 釘死 byte-identical）**：`StructDefinition` 恰 3 個純量槽——slot0=`name`slot1=`implements` 數（`kvc` NON-ZERO：設 '0' 即省略）slot2=`fields` 數（`kvc` OF-LEN，設 `flds.len().to-str()`）；另需 `set-count(idx, 0, flds.len())` 驱动 KIDS 迭代；kid 序=各 `StructField``StructField` 槽位：slot0=`name`（`type:` 為 OF-TYPE，由 dumper 自 kid0 合成**不佔槽**）slot1=`arraySize`（`kvn` NON-ZERO：'0'→省略）slot2=`slice`（`kvb`：'true'）slot3=`readonly`slot4=`sealed`；kid0=Type 節子（子先於父）kid1=Value（定義恆 0 佔位）**欄位型別形**（本檔前 25 struct 檔實測分布：NamedType ~84`[]T` ~40`[N]T` ~50 為主流）：`type: i64`→NamedType`[]byte`→SliceType（slice:'true'）`[8]i64`→ArrayType（arraySize:'8'）；`type:` 文字由 `ast.type-string`（ast.no:601）自 kid0 渲染（NamedType→nameSliceType→`[]`+elemArrayType→`[`+size+`]`+elem）**實現**：①擴充 `ps-parse-type` 加 `[N]T`⇒ArrayType 分支（復用 t13 陣列標註臂建法：消費 `[`→`ps-parse-expr` 建 size IntegerLiteral→`ps-expect RBRACKET`→建 elem NamedType→ArrayType set-slot(0,'false')→kid-add szelem）；②新增 `ps-is-struct-def(p)`不消費 token的保守分派守衛——要求 `IDENT LBRACE`，掃描每欄需 `IDENT (IDENT | []IDENT | [INT]IDENT)` 且後接 NEWLINE/RBRACE/COMMA/EOF，任何偏離（枚舉 `a, b`介面 `m()`實作清單 `name impl {`限定型別 `a.b`可為空 `?T``#{...}` 註解）一律回 0→交回原運算式陳述路徑（零回歸）；③新增 `ps-parse-struct-def(t,p,name)` 建 StructField（子先）再建 StructDefinition 父；④`ps-parse-stmt` IDENT 块加 dispatch 臂 `nxt_typ == tok.LBRACE && ps-is-struct-def(p) == 1 -> ps-parse-struct-def`（置 method-def 臂後`handled == 0` 前）⚠️ **踩到兩次同類坑（已入 §2.1.1 尾臂坑類）**：`ps-is-struct-def` 的 `okType == 1` 體與 `ps-parse-struct-def` 的 `tt` 型別分支鏈，皆因裸 `-> { default }` 未包在 `{ }` match 块內→**作為無條件尾隨陳述屢次執行**，前者把 `r` 强制覆寫為 0（struct 路徑永不觸發仍吐 ExpressionStatement）後者在 slice 分支後又重跑 `ty = ps-parse-type` 把 `ty` 清為 0（`[]byte` 吐 `slice: true` 卻空型別）修法：把多臂 match 分派包進顯式 `{ }` 块⚠️ **場域**：本增量主要價值是把 bufio/tar/zip 等檔的首分歧推後——這些檔仍因下游 `obj.field = value`（AssignExpression）與型別推斷（`inferred: true`）缺口而 DIFF，故 net 逐位元組相同僅 +1（`tests/arr-field-lit.no`），但為後兩片增量解鎖了更多可達節點**延後**：implements 清單enum/tagged-enum/iface 形限定型別 `a.b` 欄位可為空 `?T` 欄位`#{...}` 欄位註解（Go 走 side-table 不 dump） | `t34`（`point { x i64 / y i64 }` NamedType 欄 / `buffer { data []byte / pos i64 / table [8]i64 }` SliceType+NamedType+ArrayType 欄） |
|  |  |  |
| --- | --- | --- |
| **lvalue 賦值（`obj.field = v` / `arr[i] = v` / `mp[k] = v` ⇒ AssignExpression）** | Go `parseExpression` 尾部（expr.go:598–637，`=` 之後）**這是 M2 解鎖語料面最大的一片**（survey：`ExpressionStatement{AssignExpression}` 是 72 檔首分歧節點——幾乎每個有狀態物件/集合操作的 std 模組都用 `obj.x = v``m[k] = v`）此前 `noc` 把 `obj.x = 1` 拆成 `ExpressionStatement{DotExpression}` + `ExpressionStatement{1}`（`=` 被丢）**純解析器改動**：`AssignExpression`（K=12）**無純量槽**兩個 unguarded CHILD（LeftValue），dumper 早已就緒（`ExpressionStatement{...}` 標籤由 kid 的 nodeString 派生，`node_of: Expression`）**語義**：`=` 非中綴運算子（優先級 0）⇒ 中綴迴圈天然停在 ASSIGN；若此時左值（`ast.kind-at`）是 Dot/Index ⇒ 消費 `=`以 LOWEST 解右值建 `AssignExpression{Left: target, Value: val}`（右結合：`a.b = c.d = 7` → `AssignExpr(a.b, AssignExpr(c.d, 7))`）**實現**：在 `ps-parse-expr-prec` 尾部（中綴迴圈後`return idx` 前）加一段检查，用活`ps-peek(p) == tok.ASSIGN`（`=` 前若換行則 currentToken=NEWLINE不觸發，對齊 Go）；`isLval` 由兩個獨立 standalone-if（`k0 == DOT -> isLval = 1` / `k0 == INDEX -> isLval = 1`）累加（非同一 match 的臂，故不踩裸 `->` 坑）**與既有路徑不冲突**：`x = 1`（裸 IDENT ASSIGN）在 `ps-parse-stmt` 層已由 LetStatement 臂截走，不会到此；`obj.field = v`（IDENT DOT IDENT =）因 method-def 臂要求 `+4==LPAREN``f()=v` 因左值是 CallExpression（非 Dot/Index）而不誤触**效果**：全語料逐位元組相同 **122 → 137（+15）**，差分回歸 **0**（含 `tests/struct.no``src/std/crypto/rand.no``tests/oob-slice-assign.no``tests/vec-assign*.no` 等）**延後**：`?=` → UnwrapAssignStatement（另一節點）`f() = v` 的 `ExpressionStatement{nil}` 杂乱 `=` 错误恢复形（非法代碼語料未見str-order.no 既有 hang 亦属另一缺口） | `t35`（`obj.x = 1` DotExpression 目标 / `obj.y = obj.z` / `arr[0] = 9` `arr[i] = arr[j]` IndexExpression 目标 / `a.b = c.d = 7` 右结合链） |
| **裸 `return`（ReturnStatement）** | Go `parseReturnStatement`（stmt.go:1424–1441）**`return` 是 Nolang 常见陈述**（survey：`ReturnStatement{}` 是 21 檔首分歧節點——函式提前返回都先 `out = …; return`），此前 `noc` 完全丢弃它（ps-parse-stmt 無 RETURN 臂→走 ps-parse-expr-stmt→RETURN 無 primary 处理器→idx=0）**语义**：Nolang 以具名 out-param 傳值，`return` 恒裸（`ReturnValue` 永远 nil）——Go 对 `return <val>` 直接 `saveError`（parse error语料不会出现）**节点（/tmp/ast_spec.json + dump.go:235–241）**：`ReturnStatement`（K=56）**无纯量槽**`node_of: ReturnValue`（`braces: true``absent: ""`）CHILD(ReturnValue, guard=true)COMMENTS——ReturnValue 缺席 ⇒ 渲染 `ReturnStatement{}`**实现**：在 `ps-parse-stmt` 顶层 match 块（BREAK/CONTINUE 臂旁）加 `tk.typ == tok.RETURN -> { ps-bump(p); idx = ast.add(t, K_RETURN_STATEMENT) }`（仅消费 RETURN不消费终止符，同 Go）⚠️ **guarded-缺席仍须 `kid-add(idx,0)` 占位**（新坑同 §2.1.1 arena kid 对齐类）：不占位时 header pre-scan `childs.push(kid-at(cur))` 会读到**后续节点的 kid**⇒`node_of` 标签错为下一个陈述的 nodeString（实测 `ReturnStatement{LetStatement}` + 多带一个 kid）；补 `kid-add(idx, 0)` 后 guard 读到 0 ⇒ `{}` 且无 kid同时修复 `cond -> return`（ps-standalone-body 已将 tok.RETURN 归 isStmt=1 转 ps-parse-stmt，现该臂接上）**效果**：全语料逐位元组相同 **137 → 145（+8）**（`tests/getline.no``tests/str-repeat.no``tests/to-bytes.no``tests/u128-*.no` 等），差分回归 **0**`tests/env.no` 首分歧（return）已清→剩余为 `(cond){}` bare-block-loop⇒ForStatement 另一缺口**延后**：`return <val>` 错误恢复形（非法代码）ForStatement 前缀循环 | `t36`（`{ out = x; return }` 陈述尾裸 return / `flag == 1 -> { out = 9; return }` standalone 内联 / `return` 后接陈述的提前返回） |
|  |  |  |  |
| --- | --- | --- | --- |
| **语句级 `#{...}` 注解（overflow 槽）** | Go `parseStatement` 的 `HASH_LBRACE` 分支（`parseAnnotationStatement`）+ `attachAnnotations`→`setStmtOverflowMode`（annotation.go:315–342）**这是当前最大可治纯解析缺口**（survey：258 档 LetStatement 首分歧中 **83 档**是 `#{...}` 泄漏成假 `LetStatement{name: index-out/overflow, ...}`）`#{` 为单 token `HASH_LBRACE`（lx.no:1310），此前 ps.no 无处理⇒ Interior `overflow=wrap` 走 IDENT+ASSIGN→假 LetStatement且紧后陈述丢 `overflow` 槽**语义**：注解仅 `overflow=<mode>` 会 dump（写进语句节点的 `overflow` 纯量槽）；`index-out`/`platform`/`embed` 等只入语义副表**不影响 AST dump**⇒ 本增量只需整段吞掉不外泄+ 抽 overflow`NormalizeOverflowMode` 合法值 `wrap/clamp0/min/max/saturate`（语料中 4164 处几乎全为 `wrap`）**节点槽位（/tmp/ast_spec.json）**：非 child-derived 纯量序：`LetStatement`=s6`ForStatement`=s2`MultiAssignStatement`=s1`FunctionDefinition`=s4（`ExpressionStatement`/`ReturnStatement` 有 OverflowMode 字段但 dump 不渲染⇒略过）**实现**：新增 `ps-parse-annotation`（深度计数吃平衡 `#{...}`顶层捕捉 `overflow=<ident|string>`）`ps-normalize-overflow``ps-apply-overflow`；在 `ps-parse-stmt` 顶（`ps-skip-trivia` 后）连续消费前置 `#{...}`解析紧后陈述末尾按节点 kind 写对应槽因所有语句集合循环（parse/block/standalone/match 臂）皆走 `ps-parse-stmt`，单点拦截覆盖全上下文无 `#{` 时循环不执行⇒**零回归结构性保证**（已匹配的 145 档不含注解）**延后**：尾随同行注解 `stmt #{...}`（目前会被当作下一条的前置注解错标目标；语料以首行前置为主故本增量未触）；`i64-max` 型别前缀形式归一 | `t37`（`#{overflow=wrap}` 前置 / `#{index-out=zero}` 仅吞不 dump / `#{index-out=zero, overflow=wrap}` 合并取 overflow） |
|  |  |  |
| --- | --- | --- |
| **`#` 匯入（UseStatement）** | Go `parseUseStatement`（stmt.go:45`case lexer.USE`）`#`（非 `#{`）詞法回 `tok.USE`（lx.no:1328lit='#'）；語料形式恆為 `# std/number` / `# /example/...` 纯路径（11 檔 use-bucket 實測：無 `.fn` / `as`）此前 ps.no 無 USE 臂→走 expr-stmt⇒把 `std/number` 拆成 `InfixExpression{op: /}` 除法鏈**節點（ast_spec.json + dump.go:180）**：`UseStatement`（K=70）純量槽 path=s0function=s1alias=s2（三者 `kv` P-ALWAYS即使空也渲染 `function: , alias: `）as=s3（`kvb` policy=truefalse 則省略）；無 CHILDCOMMENTS（doc 由既有 ps-skip-trivia-doc 附上）**實現**：新增 `ps-parse-use`（消費 `#`→可選前導 `/`→以 `/``.` 分隔的 IDENT 段用 `+` 串接成 path（joinPathParts））+ ps-parse-stmt 加 `tk.typ == tok.USE -> ps-parse-use`因任何含 `#` 匯入的檔此前必已 NO，故新增 USE 臂嚴格只改善→**零回歸結構保證****效果**：全語料 **158 → 159（+1，`tests/sha3.no`）**USE 只清首分歧——其餘 10 檔随即在下游 match-block/standalone-if/BlockStatement 簇（`ExpressionStatement{IfExpression}`/`BlockStatement{}`）或 FloatLiteral value 精度（`1.41421` vs 全精度）再分歧，故僅 sha3 全匹配本增量價值在打通 import 前置為 match-block 主簇铺路**延後**：`.fn` 函式名分隔符 + `as alias`（語料未見） | `t38`（`# std/number` / `# test/runner` 前導斜線 / `# std/net/http` 多段） |
| **推論元素型別的定長陣列 `name [N] = [..]`（ArrayLiteral）** | Go `parseLetStatement` 的 `[N]` 分支（`stmt.go:947–959`）+ SliceLiteral→ArrayLiteral 轉換（`stmt.go:1210–1218`）survey：ArrayLiteral typed-let 是 LetStatement 桶最大子因（~47 檔首分歧）明示形 `name [N]T = [..]` 早已支援（+4==IDENT/+5==ASSIGN 臂），**但省略元素型別的 `name [N] = [..]`**（+4==ASSIGN/+5==LBRACKET）此前無臂→ `name [N]` 被誤解析為 IndexExpression`= [..]` 成 AssignExpression**關鍵路徑語義（探針實測非推論）**：① 元素型別恆為 `i64`——Go 對省略元素型別的 `[N]` 一律補 `NamedType{Value:"i64", IsInferred:true}`（stmt.go:957），不依首元素 kind 推論（bool/float/str 陣列在 oracle 也出 `[N]i64`）；② `ArrayType.IsInferred=false`（源碼顯式寫了 `[N]`→formatter 必須印回 `[N]`）；③ 僅 `Size>0`（IntegerLiteral value>0）才把 RHS SliceLiteral 轉 ArrayLiteral（設 `wasSliceLiteral:true`）——`[0] = [..]` 保留 SliceLiteral（探針 `e [0] = []` ⇒ `value: SliceLiteral{}`）**實現**：在 `ps-parse-stmt` 明示陣列臂後新增推論臂（守衛 `+2==INT && +3==RBRACKET && +4==ASSIGN && +5==LBRACKET`），復用既有 `ps-parse-arr-lit`；讀 `sz_lit`，`!='0'` 走 ArrayLiteral`=='0'` 走 `ps-parse-expr`（SliceLiteral）；建 `NamedType{i64, inferred:true}` → `ArrayType{size, elem}` → `LetStatement{name, type, value}`**零回歸結構保證**：任何含此形的檔此前必已被誤解析為 Index+Assign（已 NO），新臂只改善**效果**：全語料 **159 → 202（+43）**差分回歸 **0**（uniform 120s-alarm `-P 3`：s34=159→s35=202）為 aes/zlib 等大量 `[N] = [int-literals]` 表檔解锁 | `t39`（`a [3] = [10,20,30]` 推論 i64 / `b [4] = [1,2,3,4]` / `e [0] = []` Size==0 保留 SliceLiteral） |

| **方法體 `.field` 前導點（self 速記）** | Go `parsePrefixExpression` 的 `case lexer.DOT`（expr.go:230–245）survey：`DotExpression{receiver: …}` 是 25 檔首分歧節點（方法體大量使用 `.pos`/`.buf[i]`/`.fill()` 速記）`.field` ⇒ `DotExpression{Receiver: Identifier{"self"}, Property}`；裸 `.` ⇒ `Identifier{"self"}`**此前無前綴 DOT 臂** ⇒ `.field` 落到 ps-parse-expr-prec 預設臂（idx=0）再經**後綴** DOT 迴圈用 idx=0 作 receiver ⇒ dump `DotExpression{receiver: <nil>}`（oracle 為 `receiver: self`）**實現**：在 ps-parse-expr-prec 前綴 match 塊（ SliceLiteral 臂後預設臂前）新增 `tk.typ == tok.DOT` 臂：消費 `.`若緊接 IDENT 則**先建 self Identifier（子）再建 DotExpression（父）**（slot0=propertykid0=self Identifier）否則裸 `.` 建 `Identifier{"self"}``self` 名硬編碼（與 Go `&Identifier{Value:"self"}` 同）**零回歸結構保證**（含 `.field` 的檔此前必已 NO）**效果**：全語料 **202 → 203（+1，`src/std/io.no`）**差分回歸 **0**⚠️ **關鍵發現（下一個高價值增量）**：self-dot 清掉 25 檔首分歧後，其餘 24 檔立即在 **`AnnotationStatement{entries: N}` 節點**（collection/*bufioregexptxtyaml 等）或 **ForStatement `!! { }`/`(cond) { }` 迴圈簇**再分歧尤其 `AnnotationStatement`：增量 R 把陳述級 `#{...}` 全吞掉，但 oracle 對**無法附著的** `#{...}`（紧跟 ExpressionStatement/AssignExpression無 overflow 可渲染槽者）會**保留一個 `AnnotationStatement{entries: N}` 普通節點**（紧跟 LetStatement/ForStatement 等可附著者則無節點只設 overflow 槽—t37 已驗證）故 ** emitting AnnotationStatement 節點** 為解锁 collection/* 的主鑰匙 | `t40`（`.fill()` 呼叫 / `.buf[.pos]` 索引 rvalue / `.pos = .avail` lvalue+rvalue） |
| **独立 `AnnotationStatement{entries: N}` 節點（不可附著之語句級注解）** | 即上一列揭示的 collection/* 主鑰匙——已於本增量實現Go `parseAnnotationStatement`（annotation.go:188–309）+ `attachAnnotations`**關鍵規則**：語句級 `#{...}` 只在緊後陳述首 token ∈ {IDENT, IN, RARROW}時附著於該陳述（Go 247 分支：回傳 `parseStatement` 結果**不產生独立節點**；overflow 寫入陳述純量槽＝增量 R/t37 路徑）；**否則（首 token 為 DOT `.field=`LPARENLBRACE 等不可附著形）oracle 保留一個 `AnnotationStatement{entries: N}` 普通節點**作為兄弟陳述增量 R 全吞 `#{...}`從未發節點⇒ 此類檔永遠缺這一行**entries 計數（dump.go:306 + parseAnnotationBody:990 + dedupeAnnotationEntries:853）**：N = 合併連續 `#{...}` 群組後去重的頂層鍵名數（`kvc`：`0` 則省略）；鍵 IDENT 只在 `#{` 後或頂層 `,` 後（expect_key），值內 ident（如 `wrap`）/ 括號不計；同鍵名跨群組去重只計一次語料實測 404×`entries:1`25×`entries:2`（無更高）⚠️ 鍵名可含連字號（`index-out`/`win-amd64`）—— Go（lexer.go:959）與 noc（lx.no:175）皆以 `-` 為識別元內字元⇒ `index-out` 為**單一 IDENT**（僅 leading `-` 走運算子）**節點（ast_spec.json）**：`AnnotationStatement`（K=7）仅一顆 `entries` 純量（of:len/policy:count/render:int）經槽字串渲染（非 c0！`set-slot(0, keys.len().to-str())`），另 COMMENTS；ANNOTS 子行只在 `--annotations` 旗標下渲染（預設 `no ast` 不印）**實現**：將 `ps-parse-annotation`（舊只回 overflow）**內聯進 `ps-parse-stmt` 前置註解迴圈**，同段掃描同時產出 `ovf` 與去重 `keys []str`；以深度計數吃平衡（`#{ [ ( {`→+1`} ) ]`→−1），頂層鍵去重入 keys`overflow=` 取 `ps-normalize-overflow` 值**末尾新增分派**：`keys.len()>0 && 緊後首 token ∉ {IDENT, IN, RARROW}` ⇒ `ast.add(K_ANNOTATION_STATEMENT)` + `set-slot(0, …to-str())` 並就此 return（緊後陳述留待下輪 ps-parse-stmt，兩者成兄弟）**零回歸結構保證**：keys 空（無註解）時整段跳過；且任何含不可附著 `#{...}` 的檔此前必已 NO**效果**：全語料 **203 → 204（+1，`src/std/collection/stack.no`）**差分回歸 **0**⚠️ heap.no 等仍未完配——本節點修正後它們立即在**下游 `GenericParams`（泛型）與 `(cond) { }`/`!! { }` ForStatement 簇**再分歧（即下一個主簇） | `t41`（`.pos=` 前 `#{overflow=wrap}`→entries:1 / 雙鍵 `#{index-out=zero, overflow=wrap}`→entries:2 / 連群組 `#{index-out=zero}`+`#{overflow=wrap}`→entries:2 / 同鍵兩群組→entries:1 / IDENT 前附著→無節點） |
| **`!! { }` / `! { }` / `(cond) { }` 陳述位循環（ForStatement bang/cond-loop 簇）** | 即上一列揭示的下游主簇——已於本增量實現Go 三條入口：`parseBangLoop`（stmt.go:528–540 dispatch → 2577）——`case NOT`/`case BANG_BANG` 僅當 `peekToken==LBRACE` 才成循環，否則 `parseExpressionStatement`（`!x` 取反）；`case LPAREN`（stmt.go:381 `isCondLoopPrefix`→2686 `parseCondLoopPrefix`）**bang-loop**：`Condition=BooleanLiteral{loop}`（`!!`→true 無限`!`→false 不執行）`Body=parseBlockStatement`**cond-loop 判別（isCondLoopPrefix:2615）**：(1) 掃至平衡 `)`；(2) 其立即下一 token 須為 `{`（`tokAt(k+1)`，換行後の `{` 屬後綴式 `{ } (cond)`非本形）；(3) 括號內容含 `,` 或恰好兩個 IDENT（參數名+型別）⇒ 匿名函式字面量非循環；其餘（`()`單 IDENT `(flag)`）⇒ 循環`()` ⇒ `BooleanLiteral{false}`；`(expr)` ⇒ `Condition=parseExpression`**節點（ast_spec.json `ForStatement`）**：3 純量——`label`(s0,kv 恆印)`condWrapper`(s1,policy:true 僅 IsCondWrapper 印本三形均 false 故不印)`overflow`(s2,nonempty)；6guardedCHILD `Init,Condition,Update,CountExpr,IterRange,Body`——缺席者以 `kid-add(…,0)` 佔位（dumper 略過 0）⚠️ 三形皆不saveWarning（新式語法）⇒ 不累加 `p.warn`（否則 Program `warnings: N` 錯）**實現**：新增三個 helper `ps-parse-bang-loop`/`ps-is-cond-loop-prefix`（仿 `ps-is-func` 平衡括號掃描）/`ps-parse-cond-loop`，並在 `ps-parse-stmt` 主分派新增三臂（BANG_BANG/NOT 需 `peek-at(1)==LBRACE`LPAREN 需 `ps-is-cond-loop-prefix==1`，否則落回既有 expr-stmt ⇒ 零回歸）⚠️ **踩坑**：`ps-parse-cond-loop` 原在兩臂各呼叫 `ps-peek(p)`，首臂消費 `)` 後次臂重取看到 `{` ⇒ `()` 雙臂皆執行cond 被覆寫成 0（`BooleanLiteral{false}` 消失）；改預先取 `hd=ps-peek(p)` once（同 `ps-parse-for-kw` 守則）後修復**效果**：全語料 **204 → 213（+9：`src/std/bufio.no``collection/{hash-set,str-set}.no``env.no``tests/{dowhile,loop-test,split-loop,str-loop-assign}.no``mem-safety/bug15-read-dowhile-copyfile.no`）**差分回歸 **0**（`!!`/`(` 此前於 noc 挂死——無分派臂→expr-stmt 內圈不前進）⚠️ heap.no 修正後僅在 `GenericParams` 再分歧（即下一個主簇） | `t42`（`!! { }`→BooleanLiteral{true} / `! { }`→{false} / `(.i<3) { }`→InfixExpression / `() { }`→{false} / `(.flag) { }`→DotExpression 條件） |
|  |  |  |  |  |
| --- | --- | --- | --- | --- |
| **字面量型別推斷補齊（`CharLiteral`→`char`十六進位 `IntegerLiteral`→`byte`）** | 即 bang-loop 揭示後 path.no/char-* 檔的第一分歧子因（探針實測：`SEP = "/"` oracle 出 `LetStatement{name: SEP, type: char, value: /}` + `NamedType{name: char, inferred: true}`，noc 缺此 NamedType）Go 推斷在 `parseLetStatement` 的 `stmt.Type == nil` 分支（stmt.go:1227–1268），僅對字面量 RHS合成 `NamedType{IsInferred:true}`既有實作已覆 INT→i64/FLOAT→f64/STRING→str/BOOL→bool，**漏了兩項**：① `case *CharLiteral: Value:"char"`（stmt.go:1263）——雙引號 char 字面量未推；② `case *IntegerLiteral` 的十六進位分支（stmt.go:1229–1235）——`raw` 以 `0x/0X` 開頭且 len>2 ⇒ `byte`，否則 `i64`同一口徑亦見於 SliceLiteral 首元素推斷（stmt.go:1274–1300：Char→charhex-INT→byte）**實現**：新增 helper `ps-intlit-hex(raw)`（复用 `ps-int-lit-value` 已有的 base 偵測同寫法：`raw.len-bytes()>2 && raw.byte(0)==48 && (raw.byte(1)==120||raw.byte(1)==88)`）；`ps-infer-type` 舆 `ps-elem-type-of` 兩處同步：`K_INTEGER_LITERAL` 臂改為先 `raw = ast.str-at(t, ast.nd-s(d, 1))`（IntegerLiteral slot1=raw 源碼文字）`ps-intlit-hex(raw)==1 -> 'byte'` 否則 `'i64'`；新立 `K_CHAR_LITERAL -> 'char'` 臂`char` 名硬編碼（對應 Go `ValueTypeChar.String()`）**零回歸結構保證**：僅新錯位之前缺失的 inferred NamedType（原回 ''不推⇒無子節點），不觸碰已有型別標註路徑**效果**：全語料 **213 → 222（+9：皆 `tests/char-*`——`char-literal`/`char-new-method`/`char-new-syntax{,2,3}`/`char-old-syntax2`/`char-simple`/`char-step4`/`char-vet`）**差分回歸 **0**⚠️ path.no 的 char 推斷已修（首分歧從 line 2 推到 line 423）但仍於**下游裸 match desugar**再分歧（即下一個主簇） | `t43`（`SEP="/"`/`DOT="."`→char / `H=0x41``HBIG=0Xff`→byte / `DEC=65``ZRO=0x0`→i64byte 邊界 / `ARRHEX=[0x50,0x4b,0]`→[]byte / `ARRDEC`→[]i64 / `ARRCHAR=["a","b"]`→[]char） |
| **無值明示型別裸宣告 `name TYPE`（陳述位 LetStatement）** | 即上一列揭示後 crypto/archive 檔的第一分歧主因（探針實測：`result []byte` oracle 出 `LetStatement{name: result, type: []byte, value: }` + `SliceType{}`/`NamedType{byte}`，noc 把 `result [` 误解析為 `IndexExpression``byte` 成單獨 `ExpressionStatement`）survey：LetStatement 桶 173 檔，其中 **73 檔首分歧即此形**（oracle 行含 `value: }` 空值），跨 `[]byte`(17)/`[32]byte`(10)/`[]str`(7)/`[16]byte`(4)/str(4)/i64(4)/… 皆同**Go 规则（stmt.go:170–249 + 1051–1060）**：`IDENT LBRACKET` 於陳述位以`[` 前是否有空格区分標註 `name [N]T`（有空格）vs 索引 `name[i]`（无空格，行 181 column 比较）；`parseLetStatement` 解完型別後，若 current/peek 為 NEWLINE/RBRACE/EOF ⇒ **仅型別宣告无赋值**，回傳 `Value=nil` 的 LetStatement`IDENT IDENT`（无 `=`）同理只能為裸宣告（Nolang 无两 ident 无运算子的合法運算式）**实现**：新增 helper `ps-parse-typedecl-noval(t,p,name)`——`ps-bump` 消费 name IDENT → 復用既有 `ps-parse-type`（已支援 NamedType/NullableType/SliceType/ArrayType 全形子先於父）→ 预取 `hd=ps-peek(p)`，仅当 `hd ∈ {NEWLINE,RBRACE,EOF,SEMICOLON,COMMENT}` 且 `hd != ASSIGN` 时建 `LetStatement{name, type, value:0}`（Value guarded CHILD 以 0 占位⇒`ast.wanted` 的 OF-LOCAL/R-NODE-STRING 遇 `child<=0` 回 `''`⇒dump `value: `）；否则**还原 p.pos****分派**：`ps-parse-stmt` 主分派末尾（各含值臂之后`expr-stmt` 之前）新增一臂 `handled==0 && (nxt_typ==LBRACKET||nxt_typ==IDENT)`——含值臂皆要求 `=`（未命中⇒handled==0）才会进本臂；命中后设 handled=1**零回归结构保证**：（①`ps-parse-type` 对索引 `x[i]`（`[` 后 IDENT非`[`/INT`）`x[0]=v`（`]` 后 ASSIGN非 IDENT）均回 0⇒还原；②还原时所建的孤兒節點不被任何 kid 引用，dumper 自 root 沿 kid0/nkid 走訪（`ast.dump`→`ast.node`）永不触及，仅耗 arena；③nxt_typ 為固定快照，仅 LBRACKET/IDENT 两值进本臂，后续 COMMA/ARROW/DOT/LBRACE/QUESTION 臂的固定 nxt_typ 判定不匹配）⚠️ **未涵盖**：限定型别名 `name a.b`（`ps-parse-type` IDENT 臂不吞 DOT）舆嵌套 `[][]i64`（slice 臂需 `[]` 后立即 IDENT）——此两类 ps-parse-type 回 0⇒还原行为同前（无回归），留待后续**效果**：全语料 **222 → 253（+31）**差分回归 **0**（uniform 120s-alarm `-P 3`：新匹配 crypto/{sha256,hmac,aes-*,tls*}archivetests/{u128,vec-push-clear,words-test,…}）⚠️ zlib.no 修复首段后仍于**下游 `data.len` 独立 if 反化 / 裸 match desugar**再分歧（即下一个主簇）⚠️ 当时未涵盖的限定名/嵌套型已于下一列（s41）补齐 | `t44`（`result []byte`/`z [16]byte`/`items []str`/`x box`/`i8 i8` 裸宣告 / `a []i64 = [1,2,3]` 含值对照 / `x.n=a.len()` 非宣告） |
|  |  |  |
| --- | --- | --- |
| **複合型別名：限定名 `a.b` + 嵌套元素 `[][]T`/`[N][]T`（ps-parse-type 扩展）** | 即上一列揭示的未涵盖同族——已於本增量实现探针实測三类同根因（`ps-parse-type` 不认限定/嵌套）：`c tls.conn`（限定无值）oracle 出 `LetStatement{name: c, type: tls.conn, value: }` + `NamedType{name: tls.conn}`，noc 拆为 `ExpressionStatement{c}` + `DotExpression{tls, conn}`；`a [][]i64`（嵌套无值）oracle 出 `SliceType{ SliceType{ NamedType{i64} } }`，noc 拆为嵌套 `IndexExpression`；`f ?fs.file = call`（限定含值可空）oracle 出 `NullableType{ NamedType{fs.file} }`，noc 误为 `type: ?fs` + 剩 `.file` 泄入 AssignExpressionsurvey：**12 档首分歧即此类**（src/std/log.nonet/proxy.nofs-error-{complete,final,info,simple}fs-open-errhpackhttp2mem-safety/{deep-free-nested-vec,nested-container-clone}nested-vec-testnet-clientpush-narrowstd-newtls{,-part3}vec-elem-ownership）**Go 规则**：限定名 stmt.go:1034 `for cur==DOT { typeName += "."; next; if IDENT { typeName += lit; next } }`（整条存进单一 NamedType.Value，不另建节点）；嵌套型 stmt.go:937–946 `parseTypeExpression` 递归（`[N][M]T``[][]T`）**实现**（均仅改 `ps-parse-type`）：① IDENT 臂建 NamedType 前加 `go` 迴圈：`ps-peek==DOT && ps-peek-at(1)==IDENT` 则消费 `.段``nm = nm + '.' + seg`；② SliceType/ArrayType 臂的元素不再硬性要求单 IDENT，而是守卫元素起 ∈ {IDENT, LBRACKET, QUESTION}后递归 `elem = ps-parse-type(t,p)`（子先於父）；③ 各臂改用 `handled` 旗标（非互斥条件）防 match 非排他之跨臂重评**级联**：`ps-parse-param`（`w io.writer`）可為空含值臂 `nxt_typ==QUESTION`（`f ?fs.file = call`）均走 `ps-parse-type`→无需改动即自动受益**含值复合形**：将 `ps-parse-typedecl-noval` 升级为通用 `ps-parse-typedecl`（新增 `hd==ASSIGN → 消费 `=`+`ps-parse-expr` → `LetStatement{name,type,value}` 分支），分派守卫仍限 `nxt_typ∈{IDENT,LBRACKET}`（QUESTION 交由可為空臂），因此只接住各特化含值臂遗漏的 `d tls.conn = call-tls()``outer [][]i64 = with-len(1)` 等形**零回归结构保证**：限定/嵌套型此前 ps-parse-type 回 0⇒还原⇒这些档均已 NO，新能力只改善；孤兒节点不被 kid 引用⇒dumper 不触及**效果**：全语料 **253 → 262（+9：tls/tls-part3/http2/hpack/fs-error-{final,info}/fs-open-err/nested-vec-test/push-narrow）**差分回归 **0**⚠️ 其余 3 档（fs-error-simple/std-new/net-client）复合类型已正确但仍于**下游裸 match desugar / 空 StringLiteral / `{}` 结构字面量**再分歧（即下一个主簇）⚠️ **未涵盖**：`?T`无值裸宣告（`x1 ?str`）仍由可為空臂（需 `=`）误吞——为避免触碰众多 option-* 档回归风险，留待下一个专门增量 | `t45`（`c tls.conn`/`a [][]i64`/`z [16][]byte` 裸复合 / `f ?fs.file = call-fs()` 限定可空含值 / `d tls.conn = call-tls()` 限定含值 / 参數 `w io.writer, m [][]i64``k hpack.tables`） |
| **無色 async 前綴運算子 `run`/`co`/`awy`（RunExpression/CoExpression/AwaitExpression）** | 即 survey 揭示的 async 簇（10 檔首分歧即 `LetStatement{name: h, value: RunExpression}` 等）探针实測：`h = run worker-async(100)` oracle 出 `LetStatement{name: h, value: RunExpression}` + `RunExpression` + `CallExpression{...}`；noc 因 `ps-parse-expr-prec` 无 RUN/CO/AWY 前缀臂⇒值解析為空（`value: `）内层 `worker-async(100)` 漏成独立 `ExpressionStatement{CallExpression}`同理 `r = awy h` ⇒ AwaitExpression{Identifier h}`c = co child(n)` ⇒ CoExpression**Go 规则（expr.go:305–357）**：三个前缀 case均在 `parseExpression` 的 prefix 分发——`run e`/`co e`：若 `peekToken==DOT` 则**不是** async 关键字而是模組名（`run.list(...)`）⇒建 `Identifier{lit}`nextToken 停在 DOT 交由后缀 DOT 路径；否则消费关键字→`parseExpression(LOWEST)` 作内层→包 RunExpression{Call}/CoExpression{Call}`awy e`：无 DOT 歧义，直接消费 awy→`parseExpression(LOWEST)`→AwaitExpression{Right}**節點（ast_spec.json）**：RunExpression{Call}CoExpression{Call}AwaitExpression{Right}——均无标量单一 guarded CHILD；K_RUN_EXPRESSION=57 / K_CO_EXPRESSION=20 / K_AWAIT_EXPRESSION=13 均已於 asp.no 注册⇒**纯 parser 缺臂**（无需改 ast.no/asp.no）**实现**：在 `ps-parse-expr-prec` prefix match 块（NOT 臂后LBRACKET 臂前）新增三臂；子先於父（先 `child = ps-parse-expr-prec(t,p,0)` 再 `ast.add` 父 + `kid-add`）⚠️ `run`/`co` 的 DOT 歧义用**预先算好的 `dotAfter = ps-peek-at(p,1)==tok.DOT` 旗标**分两臂（`dotAfter==1` Identifier / `dotAfter==0` 包装），而非互补条件各自重取 ps-peek-at（match 非排他首臂消费 token 会使后臂误触）**零回归结构保证**：含 run/co/awy 的档此前必已 NO（值缺失）**效果**：全语料 **262 → 273（+11：async-{cancel,coop,rc,yield,handle-alias}module-asyncslot-rebind-unsafemem-safety/{async-alloca-escape,async-module-awy,async-str-result,async-str-stress}）**差分回归 **0**⚠️ go-async.no 的 CoExpression 已正确但仍于**下游行内註解附著（`b = co worker(20); // 註解`）/嵌套 BlockStatement**再分歧（即下一个主簇） | `t46`（`run worker(3)`/`co worker(4)`/`awy h` 三包节点 / `co.pool()` 模組名歧义→DotExpression{receiver: co} / 普通 `worker(5)` 不受影响） |
| **区块／程式尾注解 TrailingComments（BlockStatement + Program）** | 即 survey 揭示之 OTHER 桶——TrailingComments 20 档／TrailingComments 首分歧 11 档可纯 parser 翻转探针实測：`for2.no`（仅两行注解无语句）oracle 出 `Program{}` + `TrailingComments` + 两行 `// <text>`；`types.no` 文件头多行注解群同理noc 因 `ps.no` 的 `parse`（Program）与 `ps-parse-block`（BlockStatement）把这些 standalone 注解喂给 `ps-skip-trivia-doc` 后丢弃⇒从不产生 TrailingComments**Go 规则（stmt.go:2141）**：区块语句解完后 `block.TrailingComments = p.collectDocComments()`——取回全部剩余缓冲注解（再以 openBraceLine≤line≤closeBraceLine 过滤属于本区块者）；多注解群**全部**渲染（不同于 leading Doc 只印首条）**节点（ast_spec.json）**：BlockStatement/Program 的 `TrailingComments *CommentGroup`——dumper 早已用 OP-TRAILING（`ast.no:1058-1081`，读 `d.ntrail`/`d.ct0`/`ast.aux`）完整支援⇒**纯 parser 缺口**（无需改 ast.no/asp.no）**实现**（均仅改 `ps.no`）：新增三 helper——（a）`ps-trail-region(t,p)` 前瞻（不消费 token）判断跳完所有 NEWLINE/COMMENT 后首个实 token 是否 ∈ {RBRACE,EOF}（=处于尾注解区）；（b）`ps-collect-tail(t,p,prev,trail)` 消费尾区的 NEWLINE/COMMENT：同条陈述行尾的首个行内注解（`sawNL==0 && prev>0 && !cmtTaken`）仍走 `set-cmt`其余全部 `trail.push(put-str)`；（c）`ps-attach-trailing(t,idx,trail)` 在 `trail.len()>0` 时走 `aux-begin`+逐个 `aux-add`+`set-aux-counts(ntrail=len, nclos=-1, nimp=0)`在 `parse` 与 `ps-parse-block` 的语句循环开头与尾各做一次区域判断：region==0→照常 leading-doc（`docId`），region==1→`ps-collect-tail`；节点建完后 `ps-attach-trailing`**零回归结构保证**：ntrail 默认 -1⇒`trailing-comments` renderer `d.ntrail>=0` 不成立而跳过；trail 空⇒不呼叫 attach⇒原匹配档输出字节不变**效果**：全语料 **273 → 284（+11：src/std/types.notests/{arr,duplicate,for2,i,str,range-test}.nomem-safety/{deep-free-nested-vec,deep-free-str,deep-free-struct-vec,minimal-str-map2}.no）**差分回归 **0**（`corpdiff` M->N 列表为空）⚠️ ClosingBraceComment（`}` 同行右的 `nclos`）尚未实现——本语料无此形，留待后续 | `t47`（函式区块内陈述后的两条 standalone 尾注解→BlockStatement TrailingComments / 根层级最后陈述后的尾注解→Program TrailingComments） |
| **结构体栏位型别拓展 + 栏位尾注解跳过（ps-is-struct-def gate）** | 即 survey 揭示之 StructDefinition 桶（9 档首分歧）探针实測：`matrix { rows [][]str; name str }`（嵌套切片栏位）与 `pool { conns [32]net.conn; ... }`（限定名阵列栏位）与 `node { next node #{inline=false} }`（栏位尾注解）——oracle 均出 `StructDefinition{name, fields: N}` + `StructField{name, type, arraySize/slice}`（且 `no ast` 无 -annotations **从不渲染栏位注解**）；noc 因 `ps-is-struct-def` gate 内手写的栏位型扫描器仅认 {IDENT, `[]IDENT`, `[INT]IDENT} 且不允许尾注⇒遇限定/嵌套/注解即回 0⇒整个结构退回 `ExpressionStatement{name}` + 内部被当作独立陈述**关键**：body（`ps-parse-struct-def`）早已走 `ps-parse-type`（s41 已支援限定/嵌套）⇒**仅 gate 限****实现**（均仅改 `ps.no`）：（a）新增 `ps-skip-type-idx(p, i)`——以索引前视（不消费 token）完整鏡像 ps-parse-type 四形（`a.b`（IDENT (.IDENT)*）`?T``[]T``[N]T`（N=单 INT），元素递归∈{IDENT, [, ?}），合法回新索引非法回 −1；用它取代 gate 内的 `okType` 手写臂（b）新增 `ps-skip-annot-idx`（gate，索引前视）/`ps-skip-annot`（body，消费），以深度计数（`#{ [ ( {`→+1`} ) ]`→−1）跳过栏位尾 `#{...}` 群**零回归结构保证**：含限定/嵌套/注解栏位的结构此前必已 NO（gate 拒→ExpressionStatement ≠ oracle StructDefinition），新能力只改善；gate 与 body 共用同一型别语法⇒一致**效果**：全语料 **280 → 283（+3：src/std/net/client.notests/field-{inline-annotation,tag}.no）**差分回归 **0**（`corpdiff` M->N 列表为空）⚠️ 其余 6 档（json/net-{http2,pool,sse,ws}/str-vec-push）结构已正确但仍于**下游 standalone-if desugar / index-out desugar / 裸 match 区块**再分歧（即下一个主簇，LetStatement/IntegerLiteral/BlockStatement 三大桶） | `t48`（`next node #{inline=false}` 注解跳过 / `rows [][]str` 嵌套切片 / `conns [32]net.conn` 限定阵列 / `in-use [32]bool`） |

**路徑復刻（§5.3.2）的實測要點**（全部經 oracle 探針驗證，非推論）：

1. **型別推斷只對字面量合成 NamedType**：`x = 1 + 2``y = x` 的 LetStatement **沒有** Type 子節點；只有 INT→`i64`（但十六進位 `0x/0X` 形→`byte`）FLOAT→`f64`STRING→`str`BOOL→`bool`CHAR（雙引號）→`char` 字面量直接 RHS 才推`x = f()` RHS 是 CallExpression 也 **不推**
2. **kid 槽位佔位規則**（新坑，已入 §2.1.1 表）：LetStatement 的 spec CHILD 是 (Type, Value) 兩槽，缺 Type 時必須 `kid-add(t, idx, 0)` 佔位；IfExpression 同理三槽 (Condition, Consequence, Alternative)，缺 alt 時也要 push 0
3. **`a = (…)` 歧義規則**（新坑，已入 §2.1.1 表）：`ps-is-func` 從當前 LPAREN 掃到配平的 RPAREN，再看下一個非 trivia token：`{`⇒函式`(`⇒**回傳元組**（t26：不中斷續掃下一群組直到它閉合再看是否 `{`）其他⇒非函式否則 `a = (x)` 會被誤判為函式定義並掛死；`c = add(1)(2)`（鏈式呼叫）因第二群組閉合後非 `{`仍正確判非函式
4. **GroupedExpression / NilLiteral 的 dump 不帶括號／花括號**（探針實測）
5. **CallExpression 的 `fn:` 使用 nodeString**（dump.go:904）：Identifier 時取 name，其他節點取 kind-name（例 `a.b(1)` ⇒ `CallExpression{fn: DotExpression, args: 1}`，因为 fn 的 nodeString 預設回 kind name）
6. **args: 0 時 dump 不印**（kvc 政策 NON-ZERO）：slot0 存 `args.len().to-str()`，count slot0 同步 `args.len()`
7. **`return 42` 在 Nolang 中是 parse error**（out-param 風气），不納入 M2 復刻目標
8. **match 臂尾臂不互斥**（新坑，已入 §2.1.1）：同块 `cond -> { idx = A }  …  -> idx = B` 中，B 臂會**作為無條件尾隨陳述**再執行一次，覆寫 A 臂的 idx`ps-parse-stmt` 的 IDENT 分支靠 `handled` 旗標隔開
9. **單行 `-> { a; b }` 吃掉閉合 `}`**（§2.1.1 首行的實測復發）：SliceLiteral 元素迴圈若寫 `ps-peek(p) == tok.COMMA -> { ps-bump(p); ps-skip-trivia(p) }`（單行），`;` 會把 `ps-skip-trivia(p) }` 整段註解掉 ⇒ `{` 永不閉合 ⇒ 向後吞掉 `ps-parse-if` 等**所有頂層定義**，報錯卻指向遠端呼叫點：`EmitLLVM: unknown callee ps-parse-if in func ps-parse-stmt`修正＝展開成多行（與既有的 call-args 迴圈同形）
10. **ArrayLiteral / `[N]` 型別標註（已復刻）**：探針 `x [3]i64 = [1, 2, 3]`（明示）與 `x [3] = [1, 2, 3]`（推論）皆經 oracle 驗證 ⇒ `LetStatement{type: ArrayType{size:N}}` + `ArrayLiteral{size, elements, wasSliceLiteral: true}`**兩关键路徑要點**（t39）：明示 `[N]T` 用 `NamedType{T}`（不帶 inferred）；**推論 `[N]`（無元素型別）時 Go 一律補 `NamedType{"i64", inferred:true}`不依首元素 kind 推論**（bool/float/str 也出 `[N]i64`，stmt.go:957）；且 `ArrayType.IsInferred=false`（formatter 印回 `[N]`）；僅 `Size>0` 才轉 ArrayLiteral`[0] = [..]` 保留 SliceLiteral（stmt.go:1210）
11. **迴圈內多臂 match 的跳臂迭代不可靠**（新坑，已入 §2.1.1）：`ps-parse-expr-prec` 的後綴迴圈 `(pgo) { nt == A -> {…} nt == B -> {…} nt == C -> {…} -> {pgo=false} }`——只有兩個區塊臂時（LPAREN/DOT）跳臂迭代正常（t11 `a.b(1)` 同過），但**新增第三個區塊臂 LBRACKET 後**，某對跳臂轉移會誤編（表現在 `f(x)[2]``m[0][1]``a.b(1)` 三者中總有一個在第一臂後就退出迴圈，把後續 `[..]`/`(..)` 當成独立陳述），且**調整臂序只是把壞的轉移換了一個**穩定修法：用 `handled` 旗標——每臂末尾 `handled = 1`，終止改寫為顯式陳述 `handled == 0 -> pgo = false`（與 §2.1.1尾臂坑的處理同構）
12. **dump 標頭的 `size` 類欄位不占字串槽**（OF-NODE-STRING 機制）：`ast.no::scalar` 對 OF-TYPE / OF-NODE-STRING / OF-LOCAL(render=nodeString) 的純量，**從 child 现算** nodeString/typeString（ref 是 CHILD 序號）；只有 OF-FIELD/OF-LEN/… 才读字串槽 s0..⇒ ArrayType/ArrayLiteral 的 `size` 由 child0（Size 節點）推得，**不要**為它 `set-slot`；只需為 bool/len 類欄位（inferred / elements / wasSliceLiteral）依序佔用字串槽
13. **僅宣告無初始值 `e [3]i64`（無 `= …`）尚未復刻**（待辦）：oracle 對 `e [3]i64`（无 RHS）出 `LetStatement{name: e, type: [3]i64, value: }`（value 空）當前分派守衛硬性要求 `+5==ASSIGN`，故此形落入 expr-stmt 誤解析為 IndexExpression需放寬守衛（`] IDENT` 後無 ASSIGN 也走陣列宣告value=0 佔位）——本增量**只釘住有初始值的 `[N]T = [..]`**

**vet 現況（誠實記錄）**：`no vet compiler/src` ⇒ **0 ERROR / 0 WARNING / 123 hint**ERROR=0 滿足 nolang-vet 硬門檻⚠️ **基線遷移（2026-10-11）**：早期版本此處記錄的11 WARNING全為 `nolang-overflow-ineffective`（提示此 `#{overflow=...}` 對應陳述不含可證 i64 整數運算，建議刪除，針對 `x = x + intField` 類欄位算術——checker 無法證明 `intField` 為 i64（option/指標可能性）而誤報，非真實缺陷；舊分佈：`ast.no` 7`drv.no` 2`ps.no` 2）**當前的 `bin/no` 已把該檢查由 WARNING 降為 HINT**，故現在計入 123 hint 之中WARNING 歸 0——此為 oracle 端嚴重性重分類，**非本增量造成**（本增量只動 `ps.no`）註解歸位增量新增的 `#{overflow=wrap}` / `#{index-out=zero}` 均對應真實 i64 算術或數組讀取，不新增 ineffective 項

> ⚠️ 歷史上此處的 WARNING 計數會隨 oracle `bin/no` 對 `overflow-ineffective` 的嚴重性調整而變（曾為 0→未加入檢查後 11→降為 WARNING現 0→降為 HINT）；關鍵硬門檻始終是 **ERROR=0**

⚠️ **有意保留的偏離**：`*_test.no``shs-check.no` 的檔名含下劃線，違反 `fn-rule` 檔名 lint——但這些檔名由本設計文檔（§6 M0/M1 驗收證據）直接指定，屬文檔與 lint 的衝突，以文檔為準

**可重跑驗證（本增量的全部證據）**：

```sh
./bin/no build -o /tmp/noc-s0 compiler                     # Build successful
for f in compiler/tests/fixtures/*.no; do                  # t0–t48 全部逐位元組相同（原既有失敗 t32（`(expr) { }` cond-loop⇒ForStatement）已由 s38 bang/cond-loop 增量修復）
  diff <(./bin/no ast "$f") <(/tmp/noc-s0 ast "$f") && echo "SAME $f"
done
./scripts/selfhost_diff.sh --self-test --levels L0,L2 --limit 30 --sut /tmp/noc-s0   # L0 4/4L2 30/30PASS
./bin/no run compiler/tests/{ast,lx,tok,util}_test.no       # 44456227 全 PASS
./bin/no vet compiler/src                                   # 0 ERROR0 WARNING
```

⚠️ **超時包裝的坑**（本節命令若改寫成自製 harness 時必讀）：用 perl `fork`+`waitpid(WNOHANG)` 包裝時，被 SIGKILL 的進程 `$? >> 8` 是 **0**，會把掛死誤報成成功；必須用顯式 `$to` 旗標（或 `perl -e 'alarm N; exec @ARGV'`）回報 124


### 6.4 M3 啟動盤點（2026-10-27）

M2 收官（見 §6 表下方M2 收官段）後下一里程碑為 **M3 語義檢查**（§5.4）本節記錄啟動摸底，作為 M3 首增量的選型依據：

- **SUT 現狀**：`drv.no` 僅有 `version` / `tokens` / `ast` 三個子命令，**無 `vet`**；`compiler/src/` 無 checker 模組（`ck*.no` 不存在）無 `ck-sig.no`（stdsig 表）`/tmp/noc-s81 vet <file>` 落 usage 分支 ⇒ **L3 誠實基線 = SUT 整體缺席（UNAVAILABLE/全 FAIL），不是 PASS**（§7.5 G7 同源教訓）
- **門禁基建已就緒**：`scripts/selfhost_diff.sh` 的 L3 段（`run_diff_level L3 vet` + 歸一化 + `[ERROR]` 集合硬判據 + G5 oracle 穩定性守衛）早已接線（§7.3），M3 的每一步都能立刻上差分
- **vet 基線漂移註記**：§6.3 舊證據块的0 ERROR是各增量大当期快照；以當代 `bin/no` 量測，`no vet compiler/src` 現為 **19 ERROR**（皆 `nolang-index-write` 族，集中在 ps.no 既有 `out[i] = …` 形），為 M3 之前的既有基線非 L2 軌引入，留待 M3 期間一併清償或標記 grandfather
- **§5.4 四大復刻點**（工作量主體）：
  1. **診斷三通路**（`no build` 硬錯誤列表 / `no vet` 的 `RunAllLints`+`SkipTypeChecks` / LSP 原始程式）——noc 側需先立 `diag.no`（§5.8 診斷模型），再按通路接線；
  2. **stdsig 表遷移**：`src/checker/stdsig_gen.go`（859 funcSigs / 1,983 methodSigs）→ `compiler/src/ck-sig.no`，用一次性生成工具（`compiler/tools/`）讀 std 生成，**不在 `noc` 啟動時重收集**；
  3. **158 處 `#{buildin}` 樁的三條載入路徑**——s52 已在 AST 面復刻 `BuiltinStub`/`BuiltinName` 旗標（slot5/6/7），M3 只需消費端跳過樁，是三條路徑守衛的既有地基；
|  |  |
| --- | --- |
  4. **診斷輸出兩種形狀**（`<file>:<line>:<col>: [ERROR|…]` 與 `<channel>: line L, column C: …` 串），§7.3 歸一化依賴此契約，**不得發明第三種**
- **建議分期**（沿 M2 的增量方法論）：M3-a＝`diag.no`+`drv.cmd-vet` 骨架（連詞法/語法錯誤也走診斷形狀，讓 L3 先能跑誠實報 FAIL）→ M3-b＝stdsig 生成器＋簽名表 → M3-c＝`Validate*` 按語料觸發頻度逐族增量（L3 門禁 = `[ERROR]` 集合 diff 收斂 + 0 回歸）
- **M3-a 已完成（s9a，§5.3.4.am）**：`vet` 子命令落地，但範圍較原計劃有一處誠實縮減——ps.no 目前**不產錯**，故詞法/語法錯誤也走診斷形狀未隨骨架交付，現狀是契約齊全診斷源為空：L3 harness 如預期報 **G8 MASS-NOOP**（護欄生效，非 PASS）同輪 oracle 側盤點給出 M3-c 的真實工作面（樣本 40 檔：38 檔有診斷，ERROR/HINT/WARNING=594/10001/296，code 族 9 種），比 §5.4 的37 個 Validate*計數更寬下一增量建議 M3-b（stdsig 生成器），或先行給 ps.no 接第一條真診斷（語法錯誤收集器），二者皆可立刻上 L3 差分
- **M3-b 已完成（s9b，§5.3.4.an）**：`compiler/tools/gen_ck_sig.py` 把 stdsig_gen.go 的**全部 7 張表**（870/2,371/720/1/105/3/118）翻成 `compiler/src/ck-sig.no`，含逐字節 `ck-sig-lt`＋`ck-sig-bsearch` 查找層；L0 ck-sig-test **50 斷言全綠**`no vet compiler/src` 19 ERROR＝基線（ck-sig.no 零 ERROR）生成物**刻意惰性**（無模組 import 它，僅測試），故 M3 觀測面仍等價 s9a⚠️ 本輪 L2 全量掃未取得 DIFF=0ast-test/ps-test 有 5 條紅——**同因於 Go 側未提交軌道的工具鏈退化**（`str.to-i64` 髒工具鏈回 0`(cond) { }` 不認 for；HEAD worktree 建構同檔皆正確），非本增量；該軌修復後重跑 `/tmp/l2sweep.sh` 即可復核另外 `2f231fb0` 已把 `no vet src/std` 由 145 ERROR 清零 ⇒ 上一輪記下的src/std 基線漂移清償下一增量建議 M3-c 首族（給 ps.no 接語法錯誤收集器 ⇒ L3 首條真診斷）或 checker 骨架接線消費 ck-sig.no
- **M3-c 首族已完成（s10，§5.3.4.ao）**：`ps.no` 接上**結構化語法錯誤收集器**（`psst.eLn/eCl/eMsg/eCode` 四平行欄，對齊 `parser.Diagnostic`＋`saveError` 去重鍵），首批 3 站點復刻（分組缺 `)`／實參缺逗號／let RHS 落空，正文與 token 名逐字對齊 oracle），`drv.cmd-vet` 接線消費 ⇒ **L3 MASS-NOOP 解除**（s9a 記的診斷源為空自此有真信號）門禁：ps-err-test **17/17**L2 `/tmp/noc-s10b` **656/656 DIFF=0**（含 `parseCallExpression` 實參循環結構性重寫之回歸驗證）`noc vet` 全語料 663 檔**零誤報**vet 基線 19 不變；rc 鉗制 1 已對 authority 復核改正已錄三缺口（cascade 第二條／NEWLINE 坐標族／def 型別宣告族等其餘 saveError 站點）下一增量建議：NEWLINE 坐標族（游標對齊，修②並同時擰緊 ps-err-test 分組站點坐標）checker 骨架接線消費 ck-sig.no或按語料頻率續推 saveError 站點族
- **M3-c 缺口②已清（s11，§5.3.4.ap）**：**NEWLINE 坐標族**結清——分組站點刪前置 skip（報錯停在 NEWLINE ⇒ `2:0 got NEWLINE`）實參站點鏡像 Goarg 前後只跳 NEWLINE 再分派（報錯落換行後首個非換行 token ⇒ `foo(1\n2)` 報 `2:1 INT`）；19 個錯形檔＋6 個乾淨檔探針 parser 族與 oracle **逐字節全等**（含 p21 `foo(\n)`⇒2:2 EOFc6 前後換行形）ps-err-test 分組站點同步擰到 oracle 形（**17/17**）；L2 `/tmp/noc-s11g` **656/656 DIFF=0**；L3 全語料 **666 檔零誤報**；src/std 0 ERRORcompiler/src 19 基線；ps.no fmt 漂移順帶清零（清掃後重建復跑全部門禁）新工具鏈事實：單語句形 `(cond) stmt` **非循環**（只執行一次）`#` 裸名解析要求檔在專案內新增缺口④入口跳合一族（COMMENT/NEWLINE，語料無此形）剩餘缺口①cascade 第二條 nil 診斷③其餘 saveError 站點下一增量建議：checker 骨架接線消費 ck-sig.no或 cascade 族（①）或按語料頻率續推站點族（③）
|  |  |  |  |
| --- | --- | --- | --- |
- **M3-c 正語義族首件已完成（s13，§5.3.4.ar/.as）**：`compiler/src/ck.no`（扁平 arena 掃描器）落地首個正語義族 `'X' is not defined`（TraceID `4bek3xc6`，authority `checker.go:8180-8295`），`drv.cmd-vet` 在 `ps-errs==0` 時調用 `ck.check` ⇒ s9b 的 ck-sig.no 裸名門表（bk/bv/bo 1732 條）＋mok 118 模組名**首次被 checker 消費**（`CK-SIG-VERSION` 2→3）；跨模組回值改**打包串 vec** `L|C|CODE|MSG` 規避結構體按值傳參的 MIR 聚合體缺陷（§5.3.4.as）**本輪續完成**：committed 版 ck.no 全語料 668 檔跑出 **13 檔誤報**（違反檔頭少報不誤報硬門禁），根因為 def 採集遺漏多類綁定名——逐一對齊正主補齊：族 A 泛型參數（FD generic kids `[kid0,c3)`，`n` 76）族 B match 具名型別臂（SurfaceMatch HELPER 寬 12/臂 offset3 `typeBinding`，`w`）族 C tagged-enum 變體解構（臂 `mcond` CallExpression 參數 IDENT，`v/r/h`）callee 跨模組裸調回退沉默（單檔不解析 `#use`，ck.no 自檔 `ck-sig-bsearch/bare`）`std` 命名空間根入靜默集（global.no `@ std/...` 誤解析下游症狀）⇒ **誤報 13→0**坑紀律：nd-at 結構體欄位（c3/hcount/hbase）不得直入區塊臂條件（MIR NoVal），須先落地為局部門禁：ck-test **20/20**L3 ck 誤報全語料 **0**L2 ast 逐位元組未受擾（ast 不调 ck）parser 族仍 0；global.no 的 ast 差屬**既有** `@`-export parser 分歧（`noc-s13i`==`noc-s13fin` 哈希相同可證）下一增量建議：按語料觸發頻率續推其他 `Validate*`/型別推斷族（§5.4 剩 36 個）或清償缺口③/④或補 `@ <mod>/<fn> <alias>` export 糖 parser 解析使 global.no 進 L2 SAME 集

---


### 6.5 M4 啟動盤點（2026-10-29）

M3 收官（見 §6.4 s13）後下一里程碑為 **M4 中端＋代碼生成**（§5.5/§5.6）本節記錄啟動摸底，作為 M4 首增量選型依據：

- **SUT 現狀（2026-10-29 啟動摸底當日，歷史；現況見 §4.1.1 末 2026-11-12 校正，2026-11-23 最新見 §71）**：`compiler/src/` 當日現有 `lx.no` / `ps.no` / `ck.no` / `ck-sig.no` / `drv.no` / `diag.no` / `util/sb.no` —— **無中端無 codegen無 `cg-runtime.no`**；`drv.cmd-build` / `cmd-run` 仍走 `noc` 外殼（調用 `bin/no` 出後端，見 Q1(b) 臨時手段），尚未自產 IR`/tmp/noc-s13*` 現狀＝**前端閉環後端缺席**（L4 不可用，M4 之前是合理狀態）
- **門禁基建已就緒**：L0–L3 全線（`selfhost_diff.sh` §7.3）已接線；M4 的 **L4 行為門禁**（全語料 `(rc, sha256(stdout))` 與 golden 一致，§7）可直接套用，且 §5.6.3 已規定**四層驗收**（行為 / IR 形狀 / `opt -passes=verify` / ASan 需先補 `sanitize_address`，§11 B12）⚠️ `opt` 驗證失敗**不持久化** `.ll` ⇒ 調試唯一窗口是 `NOLANG_MIR_DUMP_LL=1`（該開關在 verify **之前**寫檔）
- **範圍裁剪是最大槓桿（§5.5 表）**：`src/mir` 43,177 LOC 中約 **40% 從自舉必需降級為可選**——`analysis.go`＋`insertDrops`（所有權分析）由 **RC 取代**（DR-3 / Q2(a)）`alias_forward.go` / `opt.go` / `tier.go` / `spawn_graph.go`(async) 全部延後（M6/M7/M8）M4 的**真目標**＝`hir2mir.go` 降級主體 ＋ `codegen.go` 逐 op 發射 ＋ `builtin_call.go` / `builtins.go` 內建降級 ＋ RC runtime prelude 照抄
- **RC 鐵律（§5.6.1，最高風險點）**：每個別名都必須攜帶自己的計數——漏一處 retain＝**UAF**（非洩漏）M4 必須先立 `check-rc-balance` 驗證器（沿 `handleAliasSet` 的別名判定），且**只查欠計數方向**（過計數是 §1.3.1 接受的洩漏，報錯會 false positive ⇒ 硬編譯失敗）§5.6.1 的 RC 發射規則表（建立擁有堆值 → `rc_alloc`；`b=a` → `retain`；離作用域 → `release`；參數引用語義不 retain；容器/欄位存入取出 → `retain`）是 M4-c 降級的逐條依據
- **IR 文本照抄硬規則（§5.6.2）**：`codegen.go` 的 prelude（`windowsShimsConst` / `%task` / RC helper）是**字串常量，可逐字節照抄**到 `compiler/src/cg-runtime.no`，0 新設計⚠️ 照抄時 **Go/IR 註釋內不得出現反引號**（會終止 raw string 字面量，報 Go 語法級錯誤）——一律用雙引號引用識別符號〔⚠️ 2026-11-12 核對：此「無條件逐字節照抄」僅適用於 RC helper／`%task` 等未變部分；`%str-long` 自 2026-11-11 起已改 16B，selfhost 已於 2026-11-12 同步並以 helper 本文逐字對齊，見 §11 後 ⑥／§11.2 B28〕
- **語料範圍（Q4(b)）**：M1–M3 已全語料（便宜）；M4 先 **SHS+std** 子集，再逐步擴大到全 527 tests第一個可編譯子集應鎖定最小能產 `.ll` 且 `opt -verify` 過的表達式族（字面量 / `let` / 函式呼叫 / 加法），而非一開始就吞下泛型與 async
- **建議分期**（沿 M2/M3 的增量方法論，每步可上 L4 差分）：
  - **M4-a**＝`cg-runtime.no` 照抄 prelude（`@nolang_rc_alloc` / `retain` / `release`16 字節頭 ABI `data = base + 16``%task`windowsShims）＋ `check-rc-balance` 驗證器骨架（只查欠計數）先立**正確性論證的局部性**地基，讓後續 emit 有守門
  - **M4-b**＝MIR op 子集＋`emitMIR` / `EmitLLVM` 骨架：照抄 `codegen.go` 的 67 個 op 中最小閉包（字面量 / `let` / 呼叫 / 算術 / 控制流），對**排序後** `.ll` 做**存在性** diff（§5.6.3 第②層，不追求逐位元組），先打通 `EmitLLVM` → `.ll` 管線
  - **M4-c**＝`hir2mir.go` 降級主體：語句/表達式逐族降級（按語料觸發頻度），嚴格照 §5.6.1 的 RC 發射規則表 emit retain/release；每族上 **L4 行為門禁**（全語料 `(rc, sha256(stdout))`）
  - **M4-d**＝與 M5 驅動層接線：`drv.cmd-build` / `cmd-run` 自產 `.ll` → 調用 `clang`（DR-2，不依賴 `opt` / `llc`）完成匯編＋鏈接；L4 全語料行為門禁收斂＋0 回歸
    - **✅ 2026-11-12 已落地（§11 後 ⑧）**：`h2m-lower-module` 在 AST 上就地合成 `main`（末位 `exit(E)` → 輸出參 `__noc_r`；無 `exit` ⇒ `0`）、新增 `compiler/src/link.no`（DR-2 只調 `clang -x ir`）、`drv.cmd-build`／`cmd-run` 支援 `-o OUT FILE` 與 `FILE -o OUT` 雙序、`compiler/tests/drv-build-test.no` **16/16**、e2e `build`／`run` 與 Go oracle 同值（exit=42）。**殘差＝L4 全語料行為門禁收斂**（尚未把 `test/`／`tests/` 全語料拉進 `noc run` 差分）
|  |  |  |
| --- | --- | --- |
  - **M4-e**＝`hir2mir` 降級主體（本檔新增標號，理由見上條 M4-c 的實際用盡情況；§5.3.4.cj 起於 s55）：`ast.no` arena → `mir.no` 扁平指令流，自 i64 直線式子集起步，簽名側參數與控制流隨後逐族補——**s55–s97（2026-11-06，共 43 件，§5.3.4.cj–.dz）**完成直線式 i64 子集 → 簽名側與調用 → 控制流與跨基本塊槽化 → 花括號短路鏈 → 塊終結形 → 計數/區間/容器遍歷 → 值匹配 → 實參側池 args → 邏輯 `&&`/`||` → i64/u64 除零護欄 → u64 全族 → i64 `>>` 裁定 lshr → f64 槽化與 `%` → bool/char 字面量 → TY-OPT 控制流鋪槽（當時 `h2m-test` **845/852**、`cg` 347／`cg-runtime` 60／`ck` 20）；**其後已續推至 s99n（件號 54）**：s98（2026-11-08，§5.3.4.ea）清掉 cg `OP-SHR` ashr 死臂；s99–s99n（2026-11-09，14 節，§5.3.4.eb–.eo）補齊 struct 全族（定義／欄位／形參返回值／跨塊槽／跨函數／欄位型別／欄位 RC 取得與 scope-exit 釋放／vec 欄位就地索引）、所有權 provenance（s99m `ownn`·`ownv`·`rdval`·`rdown`·`retset`）、vec 切片字面量與 `@vec_free`·`OP-VEC-FREE=94`（s99n）；`0fbbe684`（11-10）重構 struct lowering 與所有權處理。現況 `h2m-test` **1031/1037**（紅 6 皆既有 s98 optmatch）、`cg-runtime-test` **84/84**、`cg-test` **358/358**（⑦ 解鎖）、`cg-str16-test` **41/41**；✅ 2026-11-11 Go 後端 `%str-long` 改 16B，selfhost **已於 2026-11-12 同步清償**（§5.3.4.ax／§11.2 B28／§11 後 ⑥）；`?str/?vec` 載荷、`option` match 臂解構、`drv.cmd-build` 接線（M4-d）等仍待續〔**2026-11-23 補記**：M4-e 其後已續推至 **s152**（§12 ㉜–§70）；上文「現況 `h2m-test` 1031/1037」等數字為 **v0.4.28 代次前**的觀測，HEAD 代次下的實際門禁數字與工具鏈阻塞見 **§71**〕
- **已知風險/缺口（B4 表項，§11 同步記帳）**：① `opt -passes=verify` 失敗不持久化，調試必須 `NOLANG_MIR_DUMP_LL=1`（§5.6.3 已標）；② RC 遺漏 retain 的 UAF 是靜默運行期錯，只能靠 `check-rc-balance`＋L4 行為門禁雙重捕獲；③ 照抄 IR 文本的反引號陷阱（§5.6.2）；④ 規模仍大——即便砍 40%，剩餘 `hir2mir`＋`codegen`＋`builtins` 仍 ~26k LOC，須按語料頻率增量不可一口吞；⑤ async（`spawn_graph.go`）明確推到 M6 之後，M4 產出的 `noc` 自身不需要 async（除驅動層並行調 clang）；⑥ 精確所有權（`insertDrops` 那一整套）推到 M7，M4 不實作
- **M4-a 已完成（s14，§5.3.4.at）**：`compiler/src/cg-runtime.no`（`%nolang_hdr`/`%task` 類型＋`@malloc/@free` 聲明）＋`cg-rc.no`（四段 RC helper IR 文本，逐位元組照抄 Go 14712–14818；`HDR-MAGIC=7957698232306827265`；`check-rc-balance` 只查欠計數）＋`compiler/tests/cg-runtime-test.no`（**16/16**）驗證：`opt -passes=verify` **rc=0**（98 行 IR）Go 源重建 diff **0 刪除行**`no vet` 兩檔 **0 ERROR**刻意惰性（僅測試 import）；windowsShims 後置 M7；`check-rc-balance` 待 M4-c 由 MIR 餵事件下一增量建議 **M4-b**（`emitMIR`/`EmitLLVM` 骨架，照抄 `codegen.go` 67 op 的最小閉包，對排序後 `.ll` 做存在性 diff）
- **M4-b 已完成（s15，§5.3.4.au）**：`compiler/src/mir.no`（op 子集常量＋扁平 arena 表示：`ops/dsts/xa/bs/syms` 平行陣列）＋`cg.no`（`cg-emit-func` 發 CONST/ADD/SUB/MUL/CALL/ALLOC/STORE/LOAD/RET，單基本塊）＋`compiler/tests/cg-test.no`（**13/13**）驗證：`opt -passes=verify` **rc=0**（three/dbl/caller/let-add）**端到端** `let-add`（3+3）IR 經 clang 執行 **exit code 6**`no vet` 兩檔 **0 ERROR**實測坑：參數名 `as` 是保留字 ⇒ 改 `xa`刻意惰性（僅測試 import）；**未覆蓋**控制流（br/condbr/phi）與非 i64 型別（留 M4-c）下一增量建議 **M4-c**（`hir2mir` 降級主體：控制流 + 非 i64 型別 + 字符串/容器 op）
- **M4-c 控制流首件已完成（s16，§5.3.4.av）**：`mir.no` 增 `OP-BR/CONDBR/CMPLT` 與 `blks[]` 平行陣列；`cg.no` 增 `cg-label`＋`cg-emit-cfg`（多基本塊，塊切換發標籤），`cg-emit-func` 保留 7 參數 API 委託之跨塊傳值用 `alloca/store/load`（-O0 風格**不引入 PHI**）；`CONDBR` 三槽：`a`=條件`bs[k]`=真塊`dsts[k]`=假塊；`CMPLT` 發 `icmp slt`+`zext`門禁：`cg-test` **20/20**`opt` verify **rc=0**端到端 `lt10(5)+lt10(15)` 執行 **exit 3****未覆蓋**：PHI其他比較非 i64 型別字符串/容器 op（M4-c 續）
- **M4-c 循環/回邊已完成（s17，§5.3.4.aw）**：零新增 op零新增檔，僅擴 `cg-test.no` 的 `test-loop`（`sum4()` while 迴圈，`bb2→bb1` 回邊）回邊靠塊按序發射 ⇒ 目標已定義自然成立；循環變數用 `alloca/store/load`（無 PHI）門禁：`cg-test` 累計 **25/25**`opt` verify **rc=0**端到端 `sum4()`（0+1+2+3）執行 **exit 6****未覆蓋**：其他比較（NE/GT/GE/EQ）非 i64 型別字符串/容器 op（M4-c 續）
- **M4-c 字符串已完成（s18，§5.3.4.ax；⚠️ 24B／「與 Go 逐字相同」為 2026-11-11 前歷史，見 §5.3.4.ax／§11.2 B28；B28 已清償，見 §11 後 ⑥）**：首个**非 i64 型別** `%str-long { i64, i64, i8* }` 進場`cg-runtime.no` 增 `cg-runtime-str-type`（與 Go `emitPrelude` 逐字相同）；`mir.no` 增 `OP-STRCONST=12`/`OP-STRLEN=13`；`cg.no` 增 `cg-strlen1`（`len-bytes()+1`）**全局前置 pass**（`@.s<k> = private unnamed_addr constant [N x i8] c"...\00"` 必須在 `define` 之前）`STRCONST` 三步 `insertvalue` 構造`STRLEN` 用 `extractvalue ..., 0`定下**值命名空間規矩**：i64 住 `%v<id>``str` 住 `%sv<id>`（LLVM 不允許同名不同型）門禁：`cg-test` 累計 **32/32**`opt` verify **rc=0**端到端 `slen()`（`'abc'.len`）執行 **exit 3**實測坑：IR 裡的 `\00` 在 nolang 字面量必須寫 `'\\00'`（寫單反斜線會把真 NUL 塞進 IR 文本 ⇒ `opt: expected top-level entity`）**未覆蓋**：字符串拼接（需 `@malloc`+RC 頭）`str` 跨塊（`alloca %str-long`）vec/struct/optionPHI（M4-c 續）
|  |  |
| --- | --- |
- **M4-c 字符串拼接已完成（s19，§5.3.4.ay）**：`@str_concat` 13 行**逐字照抄** Go `codegen.go:3139` 進 `cg-runtime.no`，並新增 `cg-runtime-prelude-full()` 作為**完整 prelude 的唯裝配點**（類型 → libc → memcpy → 4 個 RC helper → `@str_concat`，順序用 `str.index` 斷言釘住）`mir.no` 增 `OP-STRCAT=14`；`cg.no` 發 `%sv<d> = call %str-long @str_concat(...)`**這是第一個真正呼叫 RC helper 的 op**（`@nolang_rc_alloc` 返回 `base+16`rc=1 ⇒ 結果是 owner），但**不發 retain/release**——那是 `hir2mir` 的責任門禁：`cg-test` **37/37**`cg-runtime-test` **21/21**全模組 123 行 `opt` verify **rc=0**端到端 `cat()`（`'ab' + 'cd'`）**stdout `abcd`exit 4**（比內容不只比長度）實測坑：BSD grep 的 `\|` 靜默失效 ⇒ clang 警告混進 `.ll`；過濾一律 `2>/dev/null` 或 `grep -E`**未覆蓋**：`str` 跨塊（`alloca %str-long`）`STRCAT` 的 retain/releasevec/struct/optionPHI（M4-c 續）
- **M4-c 多參調用已完成（s20，§5.3.4.az）**：`OP-CALL` 的 `bs[k]` 從無意義佔位正式改為**參數個數**，`a` = 首個參數值 id（**連續**）`cg.no` 的 CALL 分支改為循環展開（`q`/`j` 各帶 `#{overflow=wrap}`，否則 `+` 退化成 `option<i64>` 而 `.to-str()` 編不過）；`define` 側本來就按 `nargs` 循環，無需改⚠️ **這是本項目第一個破壞性語義變更**：漏改的呼叫點會退化成 `call i64 @f()`（實參被丟棄），而 **`opt -verify` 與 `no vet` 都全綠**——只有跑起來比數值才看得見；已同步 `test-call`（`bs` 0→1）門禁：`cg-test` **41/41**`cg-runtime-test` **21/21**`opt` verify **rc=0**端到端 `add2(3,4)` 執行 **exit 7**（單參退化會得到 3 或 4，故這個數字有鑑別力）**未覆蓋**：非 i64 形參多返回值跨塊 strvec/struct/optionPHI（M4-c 續）
- **M4-c `%str-long` 跨基本塊已完成（s21，§5.3.4.ba）**：`mir.no` 增 `OP-SALLOC=15`/`OP-SSTORE=16`/`OP-SLOAD=17`，槽位與 i64 的 `ALLOC/STORE/LOAD` 一一對應（`SSTORE` 無結果槽在 `bs`；`SLOAD` 有結果槽在 `a`），但槽住**第三個命名空間** `%ss<id>``cg.no` 發 `alloca %str-long` / `store %str-long ..., %str-long* %ss<y>` / `load %str-long, %str-long* %ss<x>`門禁：`cg-test` **47/47**`opt` verify **rc=0**端到端 `pick(0)`→**exit 2**`pick(1)`→**exit 6**（兩條分支都跑，只跑一條會讓`SSTORE` 沒發射也綠）⚠️ 實測坑：`alloca %str-long` 在**裸模組**裡報 `Cannot allocate unsized type`，訊息指向 `alloca` 那行但真因是**缺 `%str-long` 型別定義**——用 `SALLOC` 的 IR 必須與 prelude 一起鏈接**未覆蓋**：非 i64 形參vec/struct/option`STRCAT` 的 retain/releasePHI（M4-c 續）
- **M4-c `vec` 已完成（s22，§5.3.4.bb）**：`%vec = type { i64, i64, i64 }`（Go 逐字，data 是 **i64 裸指標**，每次取用 `inttoptr`存回 `ptrtoint`）+ 四個 helper `@vec_new`/`@vec_len`/`@vec_get_i64`/`@vec_push_i64`；`mir.no` 增 `OP-VECNEW=18`/`OP-VECPUSH=19`/`OP-VECLEN=20`/`OP-VECGET=21`，**第四個值命名空間** `%vc<id>`**刻意偏離 Go 的 inline 展開**（壓 IR 量級擴容邏輯收斂成唯一一份），記入 §11 B5擴容：`ncap=max(cap*2,4)` → `malloc` → **`len==0` 跳過 `memcpy`**（否則 `memcpy(dst,null,0)` 是 UB）→ `free` 舊緩衝 → `phi` 三前驅合流門禁：`cg-test` **54/54**`cg-runtime-test` **30/30**204 行全模組 `opt` verify **rc=0**十次 push（強制擴容 0→4→8→16）求和 ⇒ **exit 45****ASan 無報告**🔴 附帶發現**工具鏈 bug**（§11 B6）：`#{overflow=wrap}` 首次綁定算術表達式後 `vec.push(該變數)` 靜默壓 0（讀取/普通呼叫/字面量/插值全對）⇒ 規避：先裸宣告再帶註解重賦值**未覆蓋**：vec 元素非 i64（需逐元素 RC）vec 跨塊`.set`/`.pop`/切片struct/option非 i64 形參PHI
- **M4-c 帶型別簽名已完成（s23，§5.3.4.bc）**：`cg-emit-cfg-t(name, retty, nargs, ptyps, …)` 讓形參/返回值按型別取 `i64`/`%str-long`/`%vec`；型別碼 `TY-I64/TY-STR/TY-VEC` 進 `mir.no`，`cg-ty-name`/`cg-val-prefix` 成為**值命名空間的單一來源**（`mix(n i64, s str)` ⇒ `%v1` + `%sv2` 交錯，第幾個參數就用 `%v<幾>`在混合簽名上必崩）`cg-emit-cfg` 退成全 i64 的殼，**自己造全 0 型別表**而不是讓發射器空表即預設（s20 教訓）門禁：`cg-test` **63/63**`opt` rc=0`mix`+`sident`+`mk` ⇒ **exit 14**（4/4/6 各管 str 形參/str 返回值/函式內構造的 str）**未覆蓋**：帶型別的 CALLstruct/optionPHI（M4-c 續）
- **M4-c 帶型別 `CALL` 已完成（s24，§5.3.4.bd）**：引入**值型別表** `vty`（按值 id 索引）+ `cty`（按指令索引結果型別），`OP-CALL` 逐個實參查 `vty[q]`結果用 `cty[k]` 選前綴與型別別名**決策**：不用呼叫點簽名串（要解析字串型別本就屬於值不屬於呼叫點）不新開 `OP-CALLT`（兩個近似 op 必然 drift，s20 就是這麼出事的）門禁：`cg-test` **66/66**`cg-runtime-test` **30/30**`opt` rc=0`caller2()`（函式內發 `call i64 @mix(i64 %v1, %str-long %sv2)`）+`mk()`+`sident()` ⇒ **exit 14**附帶好處：API 從 10 參變 12 參是**編譯期硬錯**（`expects at least 12 argument(s), got 10`），不是 s20 那種無聲退化**未覆蓋**：struct/option/PHI`vty` 越界風險（§11 B7）
- **M4-c `option` 已完成（s25，§5.3.4.be）**：`%option = type { i64, [3 x i64] }`（Go `codegen.go:2938` 逐字，**32 位元組** = 8 tag + 24 payload slot），第五個值命名空間 `%op<id>`；五個 op `OPTNONE/OPTSOME/OPTTAG/OPTISOK/OPTGET`🔴 **`%option` 只有一個 LLVM 型別，元素型別只活在語義層** ⇒讀 payload不能由型別自動決定（`OPTGET` 讀的是 slot[0] 當 i64，對 `?str` 是錯的），與 `%vec` 元素不可見同族，記入 §11 B8門禁：`cg-test` **78/78**`cg-runtime-test` **33/33**（補 `%str-long`/`%vec`/`%option` 三條型別斷言）`opt` rc=0`pick(n)=n<10?some(n):none` + `g(n)=isok+payload` ⇒ **exit 8**（`g(7)=8``g(15)=0`）**未覆蓋**：str/vec 載荷讀寫（要 alloca+bitcast）`err('msg')`>24B 堆上裝箱option 跨塊`==`/`!=`match 臂〔2026-11-12 核對：`%option` 的 24B slot 與 32 位元組總寬**未變**，`optSlotDefaultBytes = 24`；變的是 `%str-long` 本體〕
- **M4-c `retain`/`release` 原語已完成（s26，§5.3.4.bf）**：`mir.no` 增 `OP-RETAIN=27`/`OP-RELEASE=28`（**只作用於 `TY-STR`**：`extractvalue %str-long, 2` 取 data 指標 + `call @nolang_rc_retain`/`@nolang_rc_release`）；`cg.no` 兩個 emit 分支（臨時值 `%dp<k>`/`%rel<k>` 按下標命名）；**命名衝突消解**——`cg-rc.no` 的校驗事件碼 `OP-RETAIN/OP-RELEASE`（0/1）改名為 `RC-RETAIN`/`RC-RELEASE`，消除與 MIR op 的同名衝突；`cg-test.no` 增 `test-strcat-rc`（8 斷言，含 `check-rc-balance` 平衡通過 + 漏 retain 欠計數捕捉）門禁：`cg-test` **86/86**（78+8）`cg-runtime-test` **33/33**`opt` rc=0**端到端 `clang -O2` 執行 exit 4**（`'abcd'.len`）**`clang -fsanitize=address` 執行 exit 4 且 ASan 零報告**（retain/release 平衡無 UAF/洩漏）🔴 這是 R3（漏 retain=UAF）的第一道靜態+動態雙重守門；`@str_concat` 返回 `rc=1` 視為隱式 RETAIN，scope 退出 RELEASE**未覆蓋**：vec 元素非 i64 的逐元素 RCstructPHI（本方案決定走 alloca 不引 PHI）option str/vec 載荷讀寫與堆裝箱——同屬 M4-c 續件（STRCAT 實參為變數的 RC 週期已由 s27 補齊）
- **M4-c `STRCAT` 實參為變數的 RC 生命週期已完成（s27，§5.3.4.bg）**：零新增 op/檔，沿用 s26 的 `OP-RETAIN`/`OP-RELEASE`；`cg-test.no` 增 `test-strcat-rc-nested`（13 斷言，嵌套 `catnested = (('ab'+'cd')+'ef').len`——sv1/sv2/sv4 為 `STRCONST` 全域常量無 RCsv3/sv5 為堆上 `STRCAT` 結果各記 RETAIN 各自 RELEASE）釘死判別：`STRCONST` 是全局常量（無 RC 頭絕不能 release），`STRCAT` 是堆上 rc=1 結果（每個結果含中間堆串都必須 release）；`check-rc-balance` 為逐值賬本只抓 UAF（release>retain）漏 release 屬過計數＝泄漏（§1.3.1 接受不報）門禁：`cg-test` **99/99**（86+13）`opt` rc=0端到端 `clang -O2` **exit 6**`clang -fsanitize=address` **exit 6 且 ASan/LSan 零報告**`no vet` 五檔 0 ERROR**未覆蓋**：vec 元素非 i64 的逐元素 RCstructoption str/vec 載荷讀寫與堆裝箱PHI（本方案決定走 alloca 不引故非必需）
- **M4-c option 的 `str` 載荷讀寫與堆上裝箱已完成（s28，§5.3.4.bh；⚠️「恰 24B 1:1 相容」為 2026-11-11 前歷史論證，`?str` 仍 inline 但只佔 16B，見 §5.3.4.ax／§11.2 B28；B28 已清償，見 §11 後 ⑥）**：`mir.no` 增 `OP-OPTMKSTR=29`/`OP-OPTGETSTR=30`；`cg.no` 兩個 emit 分支（str 載荷**內聯**進 `%option` 的 24B payload slot——因 `%str-long` 恰 24B 與 `[3 x i64]` 佈局相容，免堆裝箱；data 指標字段 i8*↔i64 須 `ptrtoint`/`inttoptr`，不能用 bitcast；`insertvalue` 須用中間名 `%om0/%om1/%om2`→`%op<d>``%og0/%og1`→`%sv<d>` 避免多重定義）RC：OPTMKSTR 只存儲不自動 retain，option 取得擁有權由呼叫方緊接 RETAIN（rc=2）；OPTGETSTR 讀出共享同一 data 指標的 `%str-long`（不增 rc）`cg-test.no` 增 `test-option-str`（8 斷言）門禁：`cg-test` **107/107**（99+8）`opt` rc=0端到端 `clang -O2` **exit 4**（`'abcd'.len`）`clang -fsanitize=address` **exit 4 且 ASan 零報告**`no vet` 五檔 0 ERROR**未覆蓋**：vec 元素非 i64 的逐元素 RCstructoption 的 vec 載荷讀寫與 >24B 堆裝箱option 跨塊/`==`/`!=`/match 臂PHI（本方案決定走 alloca 不引故非必需）
- **M4-c `struct` 已完成（s29，§5.3.4.bi）**：`TY-STRUCT = 4`；`mir.no` 增 `OP-STRUCT-MK=31`/`OP-STRUCT-GET=32`；`cg-runtime.no` 增 `cg-runtime-struct-type()`（`%struct.point = type { i64, i64 }`）並**併入 prelude**——修掉每個函式各發一次型別的模組級錯誤（兩個函式同時用結構體即 `error: redefinition of type`，實測反證見該節）；`cg.no` 加兩個 emit 分支（鏈式 `insertvalue` 用中間名 `%sm0<k>`，結構體值住第六個命名空間 `%st<id>`，欄位讀出落 i64 `%v`）`cg-test.no` 增 `test-struct-mk-get`（5 斷言）`cg-runtime-test.no` 補 2 條門禁：`cg-test` **112/112**`cg-runtime-test` **35/35**`opt` rc=0**雙函式模組**（`pt`=34`pt2`=56）`clang -O2` **exit 90**`clang -fsanitize=address` **exit 90 且 ASan 零報告**`no vet` 五檔 0 ERROR；順帶 `no fmt -w compiler/src/cg.no` 收乾本批自引入的 149 行格式差異（`#{overflow=wrap}` 8→8 保留）**未覆蓋**：寫欄位 `STRUCT-SET`（LLVM 結構不可變 ⇒ 讀舊+insertvalue 出新值）多 struct 型別（需型別描述符）str/vec/option 欄位的逐欄位 RCstruct 作形參/返回值（有臂未實測）struct 跨塊與嵌套
- **M4-c `STRUCT-SET` 與結構體槽已完成（s30，§5.3.4.bj）**：`mir.no` 增 `OP-STRUCT-SET=33`（dst=新結構體`xa`=舊結構體**`xa+1`=新欄位值**`bs`=欄位下標）`OP-STALLOC=34`/`OP-STSTORE=35`/`OP-STLOAD=36`（結構體槽 `%sts<id>`，第七個命名空間，與 `%st` 值只差一個 `s`）；`cg.no` 四個 emit 分支；`cg-test.no` 增 `test-struct-set`（7 斷言，含SET 不得發 store反向斷言）🔴 **SET 是讀舊出新值不是就地寫**：`insertvalue` 產新值舊值仍可用，就地必須 `STLOAD → STRUCT-SET → STSTORE` 三步門禁：`cg-test` **119/119**`cg-runtime-test` **35/35**四基本塊回邊的 `counter()`（206 行模組）`opt` rc=0 + `clang -O2` **exit 5** + ASan 零報告；**兩個負向對照**（刪循環內 `STSTORE`SET 寫錯欄位）皆 **exit 0**；`no vet` 三檔 0 ERROR三檔 `no fmt -d` 0 hunk**未覆蓋**：多 struct 型別（型別描述符——本族唯一結構性瓶頸）str/vec/option 欄位的逐欄位 RC（槽只搬位元）struct 作形參/返回值嵌套 struct 與 struct 陣列
- **M4-c 多結構體型別＋任意欄位數已完成（s31，§5.3.4.bk）**：`mir.no` 的 `TY-STRUCT = 4` 改為 **`TY-STRUCT-BASE = 100`**（結構體 #k 的型別碼 = base + k，值仍住 `%st<id>`）；`cg-runtime.no` 的單一 `%struct.point` 改為 `cg-runtime-struct-decl(id, nfields)` + `cg-runtime-struct-decls(sfc)`，**prelude 不再含結構體型別**；`cg.no` 的 `cg-ty-name`/`cg-val-prefix` 改範圍判斷（`t >= TY-STRUCT-BASE` → `%struct.s<k>`），`STRUCT-MK` 改**循環展開**（初值 `zeroinitializer`中間名 `%sm<k>_<j>`），`GET`/`SET`/`STALLOC`/`STSTORE`/`STLOAD` 按`cty[k]`／`vty[xa]`／`bs[k]`三種來源取型別 id門禁：`cg-test` **123/123**`cg-runtime-test` **37/37**同模組雙結構體（206 行）`opt` rc=0 + `clang -O2` **exit 157**（34+123）+ ASan 零報告；**兩個負向對照**（`s1` 宣告成 2 欄位 ⇒ `invalid indices for insertvalue`；漏發 `s1` 宣告 ⇒ `invalid type for null constant`）；`no vet` 五檔 0 ERROR五檔 `no fmt -d` 0 hunk**未覆蓋**：欄位型別清單（現只有欄位數）與 str/vec/option 欄位的逐欄位 RC具名 struct → id 的映射表（`hir2mir` 落地時建）struct 形參/返回值嵌套 struct 與 struct 陣列
- **M4-c 結構體欄位型別已完成（s32，§5.3.4.bl）**：`cg-runtime.no` 新增 `cg-runtime-ty-name(t)`（**全庫唯一**的型別碼→型名映射，自 `cg.no` 遷入；`cg-ty-name` 退化成一行轉發）與 `struct-decl(id,nf,ft)`／`struct-decls(sfc,sft)`（`sft` = 各結構體欄位型別碼的**拼接表**，游標展開無 stride 上限）；`cg.no` 的 `MK`/`GET`/`SET` 不再硬編 `i64 %v`，改按 `vty[fv]`／`cty[k]` 選型別名與命名空間（`str` 欄位落 `%sv`）門禁：`cg-test` **127/127**`cg-runtime-test` **37/37**`%struct.s0 = type { %str-long, i64 }` 的 `hold()`（`'abcd'.len + 9`）`opt` rc=0 + `clang -O2` **exit 13** + ASan 零報告；**負向對照**（宣告欄位順序寫反）⇒ `insertvalue operand and field disagree in type`；`no vet` 四檔 0 ERROR四檔 `no fmt -d` 0 hunk⚠️ **str 欄位的逐欄位 RC 未做（§11 B11）**：e2e 只用 `STRCONST`（無 RC 頭）故 ASan 乾淨，**不代表** str 欄位安全**未覆蓋**：逐欄位 RC（B11）嵌套 struct 欄位（技術上已通但未實測）struct 作形參/返回值具名 struct → id 映射表
- **M4-c 結構體欄位 RC 原語已完成（s33，§5.3.4.bm）**：`mir.no` 增 `OP-STRUCT-RETAIN=37`/`OP-STRUCT-RELEASE=38`（`xa[k]`=結構體值 id`bs[k]`=**欄位位掩碼**，bit j 置位 ⇒ 字段 j 持有堆）；`cg.no` 兩個 emit 分支逐位置位發三步 `%rf<k>_<j> = extractvalue %struct.s<id> %st<x>, <j>` → `%rp<k>_<j> = extractvalue %str-long …, 2` → `call void @nolang_rc_retain(i8* …)`（release 版多 `%rl<k>_<j> = call i1 @nolang_rc_release`）；`cg-test.no` 增 `test-struct-field-rc`（6 斷言，含掩碼未置位的字段不得被遍歷）🔴 **`STRUCT-MK` 刻意不自動 retain**：① 操作數可能是 `STRCONST` 全局常量（retain 會讀 `data-16`，即全局對象**之外**的記憶體）；② `vty` 只說型別**不說所有權**——要不要 retain由呼叫方用掩碼顯式聲明🔴 **UAF 只在真讀位元組時發生**：`%str-long` 的 len/cap 是**內聯值**，`STRLEN` 讀 SSA 值不碰堆 ⇒ s32 那種 `'abcd'.len` 的 e2e 對漏 retain**徹底靜默**；本輪 e2e 因此在取字段後再做一次 `STRCAT`（`@str_concat` 會 `memcpy` 源字節）才踩到已釋放緩衝門禁：`cg-test` **133/133**`cg-runtime-test` **37/37**204 行模組 `opt` rc=0 + `clang -O2` **exit 37** + 補屬性 ASan **exit 37 零報告**；**三個負向對照**（`tmp/s33ctl.py` 在 `.ll` 上做）：刪 `STRUCT-RETAIN` ⇒ **exit 134 `heap-use-after-free … READ of size 6`**（`@str_concat` 的 `memcpy`）刪 `STRUCT-RELEASE` ⇒ exit 37 無報告（**無鑑別力**，洩漏方向）重複 `STRUCT-RELEASE` ⇒ **exit 134 `READ of size 8`**（`@nolang_rc_release` 讀 rc 的那次 `load`，且 `rc==0` 借用哨兵把 double free 降級成一次越界讀）🔴 **門禁口徑修正（§11 B12）**：`clang -x ir -fsanitize=address x.ll` 對 **IR 輸入完全不插樁**——最小反例（`malloc`→`free`→`load`）exit 0二進位只有 `__asan_init`/`__version_mismatch`；ASan pass 只插樁帶 `sanitize_address` **函式屬性**的函式，clang 前端處理 `.ll` 時不加 ⇒ s26–s32 的ASan 零報告只覆蓋 libc 攔截器（`malloc`/`free`/`memcpy`），裸 `load`/`store` UAF 全漏修法：`scripts/asan_instrument.py` 補屬性再編（`opt -passes=asan` 手插亦可，但 LLVM22 在 MachO 報 COMDAT 錯）`no vet` 四檔 0 ERROR`no vet compiler/src` 34 ERROR 不變四檔 `no fmt -d` 0 hunk；`ps/ck/lx/tok/util/diag` 38/20/45/62/27/7 全綠**未覆蓋**：逐欄位 RC 的**自動放置**（B11，需值是否擁有堆的所有權位）掩碼 >64 字段（需分塊）`vec`/`option` 字段（B5/B8 同族）嵌套 struct 字段（掩碼只掃一層）洩漏方向無動態門禁（macOS arm64 無 LSan）
- **M4-c 結構體作一等值（形參/返回值 + 嵌套欄位）已完成（s34，§5.3.4.bn）**：**零 emit 變更**——`ptyps[q]`/`retty` 寫 `TY-STRUCT-BASE + id``sft` 的欄位型別寫子 id 即通（`define %struct.s0 @bump(%struct.s0 %st1)` / `ret %struct.s0 %st5` / `%st2 = call %struct.s0 @bump(%struct.s0 %st1)` / `%struct.s1 = type { %struct.s0, i64 }`），本件把它從有臂未實測變成有測試釘住🔴 **唯一的代碼修復是撞出來的真 bug**：`cg-lit-name(fname, k)` 把字面量全局從 `@.s<k>` 改為 `@.s.<函式名>.<k>`——兩個函式各自第 k 條 `STRCONST` 會撞成同名（`opt: redefinition of global '@.s1'`），而 s29–s33 的 e2e 全是單一業務函式 + 無字面量的 main故從未觸發判據：**全局名只含指令下標 ⇒ 必撞**（§11 B10 從具名型別擴到全局符號）`cg-test.no` 增 `test-struct-param-ret`（7 斷言）`test-struct-nested`（6 斷言），三條字面量斷言改新名 ⇒ **146/146**門禁：`cg-runtime-test` **37/37**三個 e2e（`mk/bump/total` ⇒ **exit 8**嵌套 ⇒ **exit 16**邊界 RC ⇒ **exit 7**）`opt` rc=0 + `clang -O2` + 補屬性 ASan 零報告；**五個對照**：父欄位宣告成 `i64` ⇒ `insertvalue operand and field disagree in type`漏發子宣告 ⇒ `invalid type for null constant`**宣告順序寫反 ⇒ 照樣 exit 16（否證子型別必須先宣告的猜想，LLVM 具名型別惰性解析）**`STRUCT-RELEASE` 挪到 call 前 ⇒ ASan `heap-use-after-free READ of size 6`（釘住參數是引用語義caller 的 release 必須晚於最後一次使用）；`no vet` 三檔 0 ERROR三檔 `no fmt -d` 0 hunk**未覆蓋**：跨函式所有權轉移（B13）嵌套欄位的 RCstruct 陣列/切片多返回值struct 作 vec 元素具名 struct → id 映射表
---

### 6.6 M5 啟動盤點（2026-11-13；詳見 §11 ⑭/⑮）

M5 目標＝拿下「自舉唯一剩餘結構性閘」——`#` 模組導入（whole-program 降級）。現況：

- ✅ 套件載入（`drv.build-package`，含路徑解析 + cycle 檢測）、全域簽名表（**395** 條）、單 `agg` struct 註冊、多模組 body 串接 + `@<mod>.<fn>` 命名、點號呼叫查全域表、emit 名統一（`.ll` 可連結）——切片 1–5 與 6① 全部實作並有回歸（`build-package-test` **8/8**、`pkg-sigs-test` **5/5**、`pkg-ll-test` **10/10**、`pkg-ll-call-test` **5/5**）。
- ⬜ 端到端行為閘（6②）：`noc build compiler` 產物執行 `version` 印版本 + 抽 `tests/` SHS 子集跑 L4。現仍擋在 h2m 函式本體降級能力（整包約 **5,749 unsupported**），本體降級是 M5/M6 的 h2m 能力擴張範疇。
- ⬜ M5 後續不收（⑭ ⑫）：workspace/package 合併、`target` 解析、快取；多 package 跨包解析；`as` 別名重綁；whole-program 體積/重複 emit 優化（reachability-based 按需 emit）。
- 🔴 語言面變更：`31cce183` 移除函式簽名預設參數 ⇒ self-host s92 成 Moot（詳 ⑮）。

---

## 7. 驗證策略（差分矩陣）


### 7.1 五級門禁總表

| 級      | 對象                    | Oracle                          | 判據                                        | 成本           |
| ------ | --------------------- | ------------------------------- | ----------------------------------------- | ------------ |
| **L0** | `compiler/tests/*-test.no`（**18 套**，2026-11-23 校正：原文寫作 `*_test.no`，該 glob **匹配不到任何檔**；同目錄另有 `cov-measure.no`／`pkg-ll-entry.no`／`probe-glob*.no`／`verify-struct-elem.no` 不帶 `-test` 後綴，非門禁） | `test/src/runner.no`（測試檔自檢；2026-11-26 起經 `test/lib.no` 由 `test/src/` 轉出） | 全綠；⚠️ 測試檔必須自己 `f-count > 0 -> exit(1)`⚠️ 執行方式必須是 **`no run <file>`**：`no <file>` 只印 usage 且 rc=0 ⇒ 每個測試檔的 stdout 都相同 ⇒ **G7 判 oracle 無鑑別力** | 秒            |
| **L1** | 詞法                    | `<l1-ctl> tokens`（**repo 外只讀 dumper**，§7.1.1） | 全語料 token 流逐位元組一致                         | 分鐘           |
| **L2** | 語法                    | `no ast`                        | 全語料 AST dump 逐位元組一致                       | 分鐘           |
| **L3** | 語義                    | `no vet`                        | 歸一化後逐行一致 + `[ERROR]` 集合 diff 為空           | 分鐘           |
| **L4** | 行為                    | `tests/golden/mir-baseline.tsv` | `REGRESS = 0`；所有 DIVERGE 逐一歸因             | **~7–17 分鐘** |
| **L5** | 自舉                    | s2 vs s3                        | 行為定點 + （加分）逐位元組定點                         | 分鐘           |

> ⚠️ **L5 現狀（2026-11-27 第二十五輪補註）**：本表標題作「**五級門禁總表**」卻列了 **6 列**（L0–L5），DR-6（`:42`）的「**五級差分**」亦然——這個不一致自始存在。更關鍵的是 `scripts/selfhost_diff.sh` **只實作 L0–L4**：`LEVELS` 預設 `L0,L1,L2,L3,L4`（`:70`）、全檔無任何 L5 方塊，而 `--levels L5` 會靜默回 `RESULT: PASS`、rc=0（詳見 **§121**）。L5 的驗證歷來靠每輪人工單行指令（例：`./tmp/s163/noc-s1 build -o tmp/s163/noc-s2 compiler`），從未進入差分矩陣，且其前提（s2 vs s3）在現行工作樹不可達。**在 L5 接進 harness 之前，「五級」應讀作「四條已實作＋一條已定義但未實作」。**

#### 7.1.1 L1 的 oracle：**repo 外的只讀 dumper**（繞過 P0-②）

**問題**：L1 要一把能吐出規範化 token 流的尺子文檔原訂靠 **P0-②（新增 `no tokens` 子命令）**，但那需要改 `src/`而自舉的 M0/M1 階段有一條硬約束：**`src/` 不得改動**（`no` 必須始終是一把可信可回歸的尺子，DR-5）

**繞法**：把 oracle 放在 **repo 之外**（`/tmp/notok/`；※ **§135 實作時因沙箱只能寫 workspace，改落 workspace 內 gitignored `tmp/notok/`，獨立 module＋`replace` 只讀引用不變**），它是一個 **Go** 程式，用 `replace` 指令 `import` 同一個 `src/lexer` 包——也就是說，**P0-② 若實作也會走同一個包**，兩者的判準天然一致它提供與 SUT 相同的 CLI 形狀：

```
notok tokens <file>          # `tokens` 被忽略，只為了與 SUT 共用同一組 argv
```

輸出每行一個 token：`<line>:<col> <TYPE> <esc(literal)> <esc(raw)> <esc(marker)> <esc(err)>`，其中 `esc()` 把 `\`→`\\``\n`→`\n``\t`→`\t``\r`→`\r`位元組 `<0x20` 或 `≥0x7f` → `\xHH`（小寫），空字串 → `-`**必須轉義**：不轉義的話，含換行的 raw string 會讓一個 token跨成多行，行數就對不上

**接線**：`scripts/selfhost_diff.sh --l1-ctl <path>`**沒給或路徑不可執行** ⇒ L1 誠實報 **UNAVAILABLE**（退出碼 4），**不是 PASS**

**兩個必須有的守衛**（否則 L1 會靜默變成橡皮圖章）：

| 守衛          | 觸發條件                                            | 為什麼需要                                                                                                          |
| ----------- | ----------------------------------------------- | -------------------------------------------------------------------------------------------------------------- |
| **缺 oracle** | `--l1-ctl` 未給 / 不可執行                              | `no` **沒有** `tokens` 子命令 ⇒ 不能拿 `bin/no` 當尺子                                                    |
| **G7（無鑑別力）** | 控制組在 **≥3** 個檔上只吐 **1 種** stdout 雜湊               | 實測踩過：`bin/no tokens <f>` 對**任何**輸入都印同一份 usage，**rc=0**stdout 非空 ⇒ G1/G2/G3 **全都攔不住**，會被記成SUT 與控制組不同的 **FAIL**（把責任推給 SUT）G7 改記 **UNAVAILABLE** |

**自檢契約的修正**：`--self-test` 在 L1 這一格必須把 `SUT` 設成 **`$L1_CTL`**（L1 的尺子），而不是 `bin/no`——用兩把**不同的**尺子量同一批檔當然會不同，那會在自檢裡誤報 FAIL

**P0-② 的處置**：仍然要做，但**不再阻塞 M1**它的價值在於`noc` 能自己當 oracle（自舉後 `noc` 必須能產出 `no` 的那份 token 流，不能永遠依賴一個 repo 外的 Go 程式），以及 §8 的同一 binary 跑 3 次雜湊一致確定性驗收


### 7.2 L4 的正確用法（repo 已有基建，直接複用）

```bash
# 一次 sweep（⚠️ 絕不並行跑兩次：$WORKDIR 是硬編碼的 /tmp/mir_golden）
GOLDEN=tests/golden/mir-baseline.tsv GOLDEN_MIR=default bash scripts/mir_golden.sh > /tmp/g.log 2>&1
```

**開跑前的 sanity check（每次必做）**：

```bash
./bin/no run tests/build-mo.no; echo $?   # 必須是 0（2026-11-23 校正：原寫 `tests/2.no`，該檔已於 `15618c3c`「merge similar cases」刪除，現況 `find . -name 2.no` 無結果；改用現存 80 B 語料 `tests/build-mo.no`，實測 rc=0）
pgrep -fl mir_golden                 # 必須為空
stat -f %Sm bin/no                   # 記錄 mtime：若 sweep 期間被別的 session 重建，本次 sweep 作廢
```

**收尾後的自檢**：`SAME + DIVERGE + REGRESS + IMPROVED + BOTH_FAIL + NEW == 語料檔案數`，且任一 bucket 內不得出現重複路徑

**最強的 A/B 形式**（不要 `diff fp.txt other.txt`，行序非確定）：

```python
load = lambda p: {l.split(' ', 2)[2].strip(): tuple(l.split(' ', 2)[:2]) for l in open(p)}
a, b = load('/tmp/fp_ctl.txt'), load('/tmp/fp_noc.txt')
diff = [k for k in sorted(set(a) | set(b)) if a.get(k) != b.get(k)]
print(len(a), len(b), len(diff))
```


### 7.3 L3 的歸一化（`no vet` 的**路徑前綴不一致**）

> **訂正（2026-10-09，`HEAD=f1cc56d3` 重測）**：本文早期版本聲稱 `no vet` 對導入 std 的檔案會打印 ~290 條 HINT且**歸屬逐次不同**（8 次跑出 5 個 stdout 雜湊）**該現象在當前樹上未複現**——同一個 binary同一個輸入，`no vet` 是**確定**的：

```
$ for i in 1 2 3 4; do ./bin/no vet src/std 2>/dev/null | shasum -a 256; done
92a6a19a0b6d3588…      ← 4/4 逐位元組相同（147 條 HINT）
```

HINT 總數也已由 ~290 變為 **147**（std 已變動）**不要把未複現寫成已修好**：它可能只是當年的輸入不同但至少在當前樹上，L3 **不需要**因非確定性而排序這一步

**仍然必須歸一化**——但理由是**路徑前綴不一致**（不是非確定性）：同一份輸出裡，目錄**頂層檔**報告為**相對路徑**，而被當作**依賴載入**的模組報告為**絕對路徑**實測（`no vet src/std`，147 行）：

| 前綴                                   | 行數  | 來源                                    |
| ------------------------------------ | --- | ------------------------------------- |
| `src/std/…`                          | 143 | `src/std` 下**直接被 vet** 的檔             |
| `/Users/…/no/src/std/str.no`         | 4   | `str.no` —— 以**依賴**身分被載入（故為絕對路徑）      |

⇒ 兩支 binary（或兩台機器兩個 checkout）只要對同一模組走了不同的載入路徑，就會產生**假 DIFF**歸一化（保留 `line:col: message`，丟掉檔名與目錄）：

```bash
norm() { sed -E 's#^[^ ]*/([^/ ]+):([0-9]+):([0-9]+): #\2:\3: #'; }
```

歸一化後 `line:col: message` 穩定，且**跨 binary / 跨 checkout 可比****並且**：A/B 的兩支 binary 必須以**相同方式**構建（`make no` vs `make no`），否則 `main.version` 的差異會讓**每個檔案**都吐一行 `warning: compiler version mismatch`，造成 **100% 假 DIFF 而 stdout 逐位元組全同**

### 7.4 L1 / L2 的失敗集合也要比

只比成功的檔案是否一致是不夠的必須**同時**比：

- **解析失敗的檔案集合**（兩邊必須完全相同）；
- **失敗訊息的位置**（line/col）

這是唯一能抓出`noc` 對某個語法過度寬鬆的方法

⚠️ **還是要印出 oracle 的 `<unknown>` 計數**（§5.3.1）：`no ast` 已補齊，**基準值是 0**因此這行現在的角色**反轉**了——它從警告盲點變成**回歸偵測**：

> 語料 528 檔的 dump 中出現 **任何** `<unknown>` ⇒ **有節點型別沒被 dump**（通常是 parser 新增了節點而 `dump.go` 沒跟上）⇒ oracle 在**那一個子樹上**已退化，L2 綠燈會靜默地比實際更強

`dump_completeness_test.go` 會在 `go test` 時就擋住這種退化；harness 的這一計數是第二道（且涵蓋 harness 自己的語料範圍）


### 7.5 差分的假通過偵測（**每一個自製 harness 都必須有**）

歷史教訓：一個 `PATH` 少了 `llvm`/`clang` 的 harness 會讓**每個檔案** `rc=1` + 空 stdout，然後0 differ看起來像完美結果（實測 97/97完全一致而實際上什麼都沒跑）

**每個 harness 的結尾必須打印**：

1. **控制組 `rc==0` 的檔案數**——≈0 ⇒ harness 壞了，整個比較作廢；
2. **`sha256(stdout) == e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855`（空字串雜湊）的檔案數**——偏高 ⇒ 什麼都沒執行；
3. **控制組與被測組各自的非空輸出數**

**實例（2026-10-10，G7 抓到的真 bug）**：L0 的呼叫一度寫成直接跑 `<bin> <file>`（子命令用 `"-"` 佔位）但 `no <file>` **不是**執行——它印出 usage 並 **rc=0**於是三個測試檔的 stdout 完全相同（同一份 usage），差分器看到的是三檔一致rc=0，**看起來完美**

```
$ ./bin/no compiler/tests/tok-test.no | shasum -a 256     # 錯的呼叫
febadc57a53b79d8a913838c9afed6d30f16736dfcc6ec3d1e20f8264442b718
$ ./bin/no compiler/tests/lx-test.no | shasum -a 256      # 同一個雜湊！
febadc57a53b79d8a913838c9afed6d30f16736dfcc6ec3d1e20f8264442b718
```

G7（控制組在 ≥3 檔上只吐 1 種 stdout 雜湊 ⇒ UNAVAILABLE）把這輪擋下來了**若沒有 G7，L0 會一直是綠燈而什麼都沒測** 修法：子命令改成 `run`

**G8（本節新增）：診斷訊息本身也可能是靜默的謊**（2026-10-10 實測）

harness 在 L1 無 oracle 時要印一段說明，其中三行原本寫成**雙引號內含反引號**：

```bash
echo "  用法：--l1-ctl /path/to/dumper   （必須支援 `<dumper> tokens <file>`）"
```

雙引號內的反引號是 **命令替換**，於是這行不是印出說明，而是**去執行** `` `<dumper> tokens <file>` ``——`<` `>` 被當成重導向 ⇒ bash 報 `syntax error near unexpected token 'newline'`，該行輸出變成殘缺的 `（必須支援 ）`另兩行的反引號則會**真的執行 `no`** 與 `bin/no tokens <f>`

**教訓**：診斷訊息是 harness 的**輸出**，它自己也可能壞掉，而壞掉的方式恰好是看起來像正常輸出——與 G7 同一類⇒ 修法＝這三行改用**單引號**；並在 `bash -n` 之外，**實際跑一次 UNAVAILABLE 路徑**（`--levels L1` 不給 `--l1-ctl`）確認訊息完整

⚠️ 注意 `bash -n` **抓不到**這個錯誤（它只檢查語法，而雙引號＋反引號本身語法合法）；只有**執行**到那一行才會炸⇒ 對只在失敗路徑才會印的訊息，必須**主動走一遍失敗路徑**


### 7.6 SHS 守護（`tools/shs-check.no`）

對 `compiler/src/**/*.no` 做**編譯器自身的解析**（用 `noc ast`，不是正則掃描），檢查：

| 檢查                 | 說明                                           |
| ------------------ | -------------------------------------------- |
| 無一等函式值             | 不得出現 `name = (params) (results)` 形式的具名函式型別定義 |
| 無指針 / FFI          | 不得出現 `*T` 型別`#{c}` 註解                       |
| 無匿名函式型別            | 不得出現 `cb ()()` 形式                            |
| 無模組級可變 `let`       | 白名單（只讀常量表）由檔案頭註釋聲明                           |
| 無 `any` / `obj`    | —                                            |
| 所有位元組讀取用 `.byte()` | 啟發式：`s[...]` 出現在以 `.len-bytes()` 為界的迴圈中 ⇒ 警告 |

⚠️ **不要用 Python/正則寫這個掃描器**Nolang 有**三種註釋形式**（`;` / `//` / `;;…;;`），且 `/` 是上下文敏感的（正則字面量 vs 除法）一個只認 `//` 與 `/* */` 的掃描器會把 `;` 註釋裡的中文當成程式碼（實測：442 個檔案報出 17 個假陽性，而真正的編譯器報 0）

---


## 8. 前置改動清單

> 這些是**對現有 `no` 的改動**，全部走 `nolang-compiler-change` 技能的流程（控制組A/Bgolden）它們不屬於自舉本身，但**不做的話自舉會寸步難行**

| ID       | 改動                                                                                               | 優先        | 影響                                                                                                                             | 驗收                                                             |
| -------- | ------------------------------------------------------------------------------------------------ | --------- | ------------------------------------------------------------------------------------------------------------------------------ | -------------------------------------------------------------- |
| **P0-①** | `package.jsonc` 的 `compiler` 區塊新增 `"overflow": "wrap"`，作為**包級默認**（現有的 `#{overflow=…}` 敘述級註解仍然優先） | 🔴 **最高** | 否則編譯器源碼每行算術都要註解（§2.2.2）                                                                                                        | 新鍵生效 ⇒ 一個含 10 條算術的函式在無註解下編譯通過；**且**現有語料的 `(rc, stdout)` 不變（L4） |
| **P0-②** | 新增 `no tokens <file>` 子命令                                                                        | 🔴 高      | M1 的 oracle⚠️ **已由 §7.1.1 的 repo 外只讀 dumper 繞過**（M1 因此不必先改 `src/`）；② 的剩餘價值＝**自舉後 `noc` 能自己當 oracle**，不再依賴外部 Go 程式                                                                                                                    | 對語料輸出確定性 token 流；同一 binary 跑 3 次雜湊一致                           |
| **P0-③** | `no ast --annotations`（或 dump 中加入註解節點）                                                           | ✅ **已完成** | M2 的註解覆蓋                                                                                                                       | ✅ 語料 **287 條 / 88 檔**註解進入覆蓋；預設行為不變（`TestNoAnnotationsByDefault`）；`dumpNode` 同時由 40 → **71** 個 case，語料 `<unknown>` **319 → 0**（§5.3.1） |
| **P0-④** | **一等函式值修復**（§2.2.1 的 6 種崩潰形狀）                                                                    | 🟠 中高     | M7 的語料完整覆蓋；`noc` 作為完整編譯器的必要條件                                                                                                | 6 種形狀全部正確；`tests/fn-type-*.no` 全綠；全語料 L4 無 REGRESS             |
| **P0-⑤** | **模組頂層綁定的生成條件**：改為模組被引用即生成，而非被**入口檔直接** import 才生成（§2.2.8）                                  | 🔴 **最高** | 否則跨模組常量在間接依賴下**靜默為 0**；作為運算式運算元時**硬編譯失敗**這是自舉期間**唯一**必須靠人工記住回入口檔補一行的反組合約束 | 最小重現（§2.2.8）三種配置全部輸出 `42`；`compiler/main.no` 移除那兩行未使用 import 後仍正確；全語料 L4 不變 |
| **P0-⑥** | `fs.read-str` 的**逐位元組無損**讀取（新增 `fs.read-str-bytes` 或讓呼叫端統一走 `read-bytes` + `to-bytes-str`）（§2.2.9）    | 🔴 高      | 詞法分析器必須看到**原始位元組**；否則所有非 ASCII 註解／字面量被二次編碼，且 `rc` 測不出來                                                                          | 讀 5 位元組檔 `len-bytes()` 回 5；全語料 L1 無 DIFF                                 |
| **P0-⑦** | `src/lexer/lexer.go` 的 `readRawString` **回捲是空操作**（`LexerState` 未存字元位置）⇒ 每個續行吃掉前導空白**再加一個字元**                  | 🟡 低      | 目前語料**不可達**（1584 檔中 0 個真正的 raw string 字面量）；但 `noc` 的 L1 必須與 `no` **逐位元組**相同 ⇒ 必須二選一：修 `no` 並同步 `noc`，或**照抄缺陷**  | 決定後寫進 `compiler/src/lx.no` 檔頭；附可重跑重現；全語料 L1 無 DIFF                          |
| **P1-①** | 解析器棧深的實測與（必要時）迭代化                                                                                | 🟠 中      | M2 的健壯性                                                                                                                        | 量測報告 + 極限嵌套測試                                                  |
| **P1-②** | `std` 新增字串構建器（或 `compiler/util/sb.no` 先做，M7 再上收）                                                 | 🟡 低      | M4 效能                                                                                                                          | 1 MiB push 的 RSS 平線                                            |
| **P1-③** | `no ast` / `no tokens` 的輸出**確定性**保證（arena 順序而非指標順序）                                              | 🟠 中      | L2 的可比性                                                                                                                        | 同一 binary 跑 3 次逐位元組一致                                          |
| **P1-④** | `std` 補上 `chmod`（`std/os.no` 或 `std/fs.no`）                                                      | 🟡 低      | M5 驅動層：`no` 用 `os.Chmod(out, 0755)`，但 **nolang std 目前沒有 chmod**（`grep -rn chmod src/std/` 為空）多數情況下 clang 產物自帶執行權限，但快取/複製路徑會丟失 | `fs.chmod(path, mode)` 可用；全語料 L4 不變                            |
| **P1-⑤** | `fs.read-bytes` 對 **0 位元組檔**回 `nil`（應回 `ok` + 空切片，或另加 `fs.read-bytes-or-empty`）（§2.2.10）             | 🟡 低      | 讀到空與讀失敗無法用回傳值區分（`nil` vs `err`）⇒ 每個呼叫端都要自己記住這條反直覺規則；漏了就是 rc 層級的假 DIFF（`noc tokens <空檔>`）         | 0 位元組檔回 `ok` 且 `len()==0`；不存在的路徑仍回 `err`；全語料 L1 不變                     |
| **P2-①** | `noc` 的 `-native` 對接（本方案不做，留給 nocg/nold 設計）                                                      | ⚪ 低       | 去 LLVM 依賴                                                                                                                      | —                                                              |

---


## 9. 風險登記

| ID      | 風險                                                                                                                          | 機率 | 影響 | 緩解                                                                                          |
| ------- | --------------------------------------------------------------------------------------------------------------------------- | -- | -- | ------------------------------------------------------------------------------------------- |
| **R1**  | **規模失控**：12 萬行 Go 移植，實際 nolang 行數可能更多                                                                                       | 高  | 極高 | 8 個里程碑各自可獨立驗收；M4 用 RC 砍掉 ~40% 的 `src/mir`；M8 明確排除 fmt/lsp/tools                             |
| **R2**  | **效能不可接受**：`noc` 比 `no` 慢 5–10×，導致開發循環崩潰                                                                                    | 中高 | 高  | 開發期**始終**用 S0；`noc` 只在門禁與自舉時跑；M7 才做效能；先量測再優化（**≥3 次取樣**，repo 的歷史顯示單次取樣無法分辨 1.5 s 的效應）       |
| **R3**  | **RC 的 UAF**：漏一個 retain 就是 UAF（不是洩漏）                                                                                        | 中  | 極高 | `check-rc-balance` 驗證器**只檢查欠計數方向**；**必須證明它會壞**（人為刪 retain ⇒ 它必須報錯）；每個里程碑跑全語料                |
| **R4**  | **把非確定輸出誤判為無害**：實測過一次——`tests/slice-heavy.no` 的輸出逐次不同，曾被記為ASLR 位址，不可歸因，實際上它**讀了已釋放的緩衝**（輸出裡赫然是 `@nolang_rc_alloc` 的頭魔數） | 中  | 高  | 差異檔案**必須讀輸出**；逐次不同只證明非確定，**不證明無害**判據：看起來像位址/魔數/可變長度 ⇒ **記憶體安全缺陷**，去找它                |
| **R5**  | **並行 session 污染**：repo 常有其他 session 的未提交改動                                                                                  | 高  | 中  | 動手前**鎖 SHA**；A/B **兩邊都從同一份 `rsync` 快照構建**（相隔幾分鐘各建一支不保證配對）；**未經確認不得 add/commit/tag/push**    |
| **R6**  | **逐位元組定點不可達**：Go 的 map 迭代順序非確定，`codegen` 的清理釋放順序隨之變化（repo 已實測：同 binary 5 次跑出 5 個不同的 dump 雜湊，而**程式的 stdout 逐位元組穩定**）         | 中  | 低  | 行為定點是**硬性**要求；逐位元組定點是**加分**項**永遠不要 hash MIR dump 做 A/B**；要比就比 `clone` 指令數或程式的 stdout       |
| **R7**  | **棧溢位**：`alloca` 必須在 entry block ⇒ 每個遞迴框架佔用函式全部區域變數之和                                                                     | 中  | 中  | M2 內實測；必要時迭代化最深的遞迴（表達式的括號/後綴鏈）                                                              |
| **R8**  | **`#{buildin}` 樁的三條路徑**：漏一條 ⇒ 靜默錯值，且 `rc` 測不出來                                                                              | 中  | 高  | M3 的明確驗收項；**必須 hash stdout**；掃描樁時**先剝 `;` 行註解**（否則 `database/sql.no:19` 的註釋會把模組數從 15 算成 16） |
| **R9**  | **跨模組前綴的維護成本**：每次跨檔調用都要 `ShortName.`                                                                                        | 高  | 低  | 模組名 ≤3 字元；高度耦合的階段同檔；M0 定死切分                                                                 |
| **R10** | **信任鏈（Thompson）**                                                                                                           | 低  | 極高 | §3.2 的三重反制；文檔中**明確記錄**S0 是 TCB                                                            |

---


## 10. 開放問題（需拍板）

| #      | 問題                                           | 選項                                     | 建議                                                               |
| ------ | -------------------------------------------- | -------------------------------------- | ---------------------------------------------------------------- |
| **Q1** | S1 是否允許部分借用 S0？例如 `noc` 只做前端，IR 生成仍調用 `no` | (a) 完全不借用 (b) 允許 M1–M3 只做前端用 `no` 出後端 | **(b)** 作為 M1–M3 的臨時驗證手段：讓 `noc ast` 先可用，提早拿到 L2 門禁；但 M4 必須自產 IR |
| **Q2** | RC 還是精確所有權作為 M4 的目標？                         | (a) RC 先行 (b) 直接移植 `analysis.go`       | **(a)**：見 §5.6.1                                                 |
| **Q3** | 是否移植 `src/fmt`？                              | (a) 移植 (b) 用 S0 的 `no fmt` 外部完成        | **(b)**；`fmt` 與自舉無關                                              |
| **Q4** | 語料範圍：全 527 tests 還是SHS 相容的子集？              | (a) 全語料 (b) 分階段擴大                      | **(b)**：M1–M3 全語料（便宜）；M4 先 SHS+std，再逐步擴大                         |
| **Q5** | 逐位元組定點（R6）是否作為 M6 的硬性驗收？                     | (a) 硬性 (b) 加分                          | **(b)**                                                          |
| **Q6** | `noc` 是否要暴露 `no nocg` / `no nold` 這類調試子命令？   | —                                      | 與 `nolang-native-backend.md` 的 Q5 合併討論                           |
| **Q7** | S0 的版本鎖定策略                                   | (a) 鎖 `HEAD` SHA (b) 鎖 tag（`v0.3.19`）  | **(a)** 用於門禁，(b) 用於對外發布                                          |

---

## 11. 已知缺口記帳（待補項清單）

> 本節是已知但未在本輪收斂的缺口的集中帳本每條都標註來源小節與現狀，供後續增量直接認領§5.3.4.w 的見 §11.1 記帳即指 §11.1


### 11.1 解析器／語法表示待補形（本輪累積）

| #   | 待補形                                                  | 正主（oracle）行為                          | 現狀                                                            | 來源                       |
| --- | ------------------------------------------------------ | ------------------------------------------ | -------------------------------------------------------------- | -------------------------- |
| F1  | `IDENT LPAREN` 起頭塊                                  | Go `blockIface`                            | 語料未見，未接線                                               | §5.3.4.w（:1363）          |
| F2  | `IDENT NEWLINE` 起頭塊                                | Go `blockUnknown`                          | 語料未見，未接線                                               | §5.3.4.w（:1363）          |
| F3  | `matchArm` helper 接線                                | `ast.no` 的 `helper` 分派僅接 `taggedEnumField`；`matchArm` 仍記 `t.unsup`（`ast.no:1221` 注釋已記錄） | 語料 653 檔因 ps.no 尚未產 `SurfaceMatch` 全部走不到，故無 L2 訊號；`interfaceMethod` 已移入已接線列（s8z 哨兵遷移，:1746） | §5.3.4.x（:1119）          |
| F4  | 僅宣告無初始值 `e [3]i64`（無 `= …`）                  | oracle 出 `LetStatement{name, type, value:空}` | 當前分派守衛硬性要求 `+5==ASSIGN` ⇒ 誤解析為 `IndexExpression`；本增量只釘住有初始值形 | §6.3（:2159）              |


### 11.2 既有基線與前置待辦（非本輪引入）

| #   | 項                                                                                                          | 狀態                                                                                     | 來源                          |
| --- | ---------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------- | ----------------------------- |
| B1  | `no vet compiler/src` 19 ERROR（`nolang-index-write` 族，ps.no 既有 `out[i] = …` 形）                          | M3 之前既有基線，待 M3 期間清償或標記 grandfather                                            | §6.4（:2187）。**〔2026-11-26 校正〕** 現行 `./bin/no vet compiler/src` = **64 ERROR**（**40 `nolang-lint`＋24 `nolang-compile`**；後者含 2 條「`?str` 須顯式 unwrap 當 `str` 實參」＋約 20 條 `arr[...]` bare index＋2 條 index-write），較原記帳的 19 大幅增加——主因 v0.4.29+ 的 option 化／安全索引把更多構造升為 ERROR（同 B30 族）⇒ L3 對 `compiler/src` **尚未全綠** |
| B2  | §8 前置改動清單未結項：P0-①/②/④/⑤/⑥/⑦P1-①~⑤P2-①                                                         | 多為不先做則自舉寸步難行或低優先；P0-③ 已完成                                             | §8（:2365-2377）              |
| B3  | M3-c 剩餘：`Validate*`/型別推斷族（§5.4 剩 36 個）缺口③其餘 saveError 站點／④入口跳合族`@ <mod>/<fn> <alias>` export 糖 parser 解析 | s13 已落地首族 `ck.no`，續推見 s13下一增量建議                                        | §5.3.4.ar（:1870）/§6.4（:2198） |
| B4  | M4–M8（中端/代碼生成驅動層定點所有權分析後置 fmt/lsp/tools）                                              | **M4-a/b 骨架＋M4-c 控制流/循環/字符串/拼接/多參調用/str 跨塊/vec/帶型別簽名/帶型別 CALL/option/retain·release 原語/STRCAT 實參為變數的 RC 週期/option 的 str 載荷讀寫（內聯，§11 B8）/struct（構造+讀欄位，型別收歸 prelude）/struct 寫欄位（`STRUCT-SET`，讀舊出新值）+ 結構體槽三件套（跨塊）/多結構體型別（型別碼編 id + `sfc` 描述符 + 任意欄位數）/結構體欄位型別（`sft` 拼接表 + 欄位型別感知的 MK/GET/SET）/結構體欄位 RC 原語（`STRUCT-RETAIN`/`STRUCT-RELEASE` + 欄位掩碼）/結構體作一等值（形參·返回值·嵌套欄位）＋字面量全局唯一化（`@.s.<函式名>.<k>`）／ALU 家族（位運算·移位·除餘·比較，`i64` 標量，§5.3.4.bo）／**無符號 ALU 家族（`lshr/udiv/urem` + `ult/ule/ugt/uge` + `TY-U64` 型別碼，§5.3.4.bp）** ／`f64` 算術家族（`fadd/fsub/fmul/fdiv/frem` + `fcmp` 按型別分派 + `TY-F64` 型別碼，§5.3.4.br）／整數除零 select 護欄（`noc`↔Go 保真對齊，§5.3.4.bs）／除零 `divZeroReport` stderr 報告（§5.3.4.bt）／option 的 `vec` 載荷內聯讀寫（§5.3.4.bu） 已落地（s14–s40，§5.3.4.at–.bu）**；M4-c 餘項（vec 元素非 i64 的逐元素 RC**結構體逐欄位 RC 的自動放置（原語已備，B11）**跨函式所有權轉移（B13）struct 陣列/切片>24B 堆上裝箱（`?vec`≤24B 內聯讀寫已 s40）整數除零的 option 降級（B14，`select` 護欄已 s38 落地）；`byte`/`f32` 窄型別算術（`u64` 已 s36，`f64` 已 s37 落地）；PHI 本方案決定走 alloca 不引故非必需）**M4-e `h2m` AST→MIR 降級已續推至 s99n（s98 2026-11-08／s99–s99n 2026-11-09，件號 54，§5.3.4.ea–.eo）**：s55–s97（2026-11-06，共 43 件，§5.3.4.cj–.dz）完成直線式 i64 → 簽名/調用 → 控制流/跨塊槽 → 花括號短路鏈 → 塊終結 → 計數/區間/容器遍歷 → 值匹配 → 實參池 args → 邏輯 `&&`/`||` → i64/u64 除零護欄（B14 半項償）→ u64 全族 → i64 `>>` 裁定 lshr → f64 槽化與 `%` → bool/char 字面量 → TY-OPT 控制流鋪槽（當時 `h2m-test` 845/852）；s98 清 cg `OP-SHR` ashr 死臂；s99–s99n 補 struct 全族／欄位 RC／所有權 provenance（s99m `ownn`·`ownv`·`rdval`·`rdown`·`retset`）／vec 切片字面量與 `OP-VEC-FREE=94`（s99n）；`0fbbe684`（11-10）重構 struct lowering 與 ownership；**現況 `h2m-test` 1060/1066（紅 6 皆既有 s98 optmatch）、`cg-runtime-test` 86/86、`cg-str16-test` 41/41、`cg-test` 359/359、`drv-build-test` 53/53**（⑦ 解鎖並校正 16B 斷言、⑨ 補 print 斷言、⑩ 補插值與 `...` 斷言、⑪ 補值位塊匹配斷言；詳 §5.3.4.eo／§6.5／文末 2026-11-12 快照）；✅ 2026-11-11 Go 後端 `%str-long` 改 16B `{ i32, i32, i8* }`，selfhost `cg-runtime.no`／`cg.no` **已於 2026-11-12 同步清償**（§5.3.4.ax、§11 後 ⑥／⑦）；✅ **M4-d 已落地（2026-11-12，§11 後 ⑧）**：`h2m-lower-module` 合成 `@main`、`link.no` 調 clang、`drv.cmd-build`／`cmd-run` 雙序 argv、e2e 與 Go oracle 同值；✅ **s100 `print`／`eprint` 已降級（§11 後 ⑨）**：`OP-PRINT=95`＋prelude 九助手，L4 真 SAME 由 0 → **2/169**；✅ **s101 `...` 佔位陳述＋s102 字面量插值已降級（§11 後 ⑩）**：`tok.ELLIPSIS3=92`＋`K-EMPTY-STATEMENT` no-op 臂、插值三檔分類逐段 `OP-PRINT`，L4 真 SAME 2 → **4/169**、全語料 unsup 11,857 → 11,436；✅ **s103 值位塊匹配（`r = { c -> v  -> d }`）已降級（§11 後 ⑪）**：`@smv<id>` 結果槽前掃描登記＋entry 統一 `OP-ALLOC`（不在降級途中補 alloca）、`h2m-lower-surface` 加值位分支（逐臂 `OP-STORE`、匯聚 `OP-LOAD`），臂值非 `i64`／臂體非單表達式／`valueCtx` 未置位一律誠實門禁，`h2m-test` 1031/1037 → **1060/1066**、`drv-build-test` 42/42 → **53/53**；✅ **s104 `str` 相等/不等已降級（§11 後 ⑫）**：`==`/`!=` 兩側皆 `TY-STR` ⇒ `OP-STEREQ`/`OP-STNEQ`（**零改 cg/mir**，兩 op 與 `@str_eq` 早已就位），並同步補 `h2m-ty-of` 的 `str`×`str` 分支（缺它則 str 比較/拼接只在 `mem==1` 掛），`h2m-test` 1060/1066 → **1080/1086**、`drv-build-test` 53/53 → **63/63**、全語料 unsup 11,354 → **11,163**（25 檔降 / 0 檔升）、自舉模組合計 2,456 → **2,368**；並以臨時插樁量出 unsup 的 AST 節點型別直方圖 ⇒ 判定 **`#` 模組導入為下一輪唯一結構性閘**（611 條 `K-CALL-EXPRESSION` 標記全卡在點號被調者＝跨模組）；**s105 修掉解析器保真度缺口**——`ps-is-struct-def` 不容忍欄位尾 `;` 註釋（Go 的 `nextToken()` 跳過 COMMENT、`ps-peek-at` 不跳過），使 `ast`/`h2m-ctx`/`lxst` 等結構體**從未登記**、155 個函式簽名被判 bad；修後 15 個自舉模組簽名被拒 **250 → 166**、實際產碼函式數 `ast.no` 3→8／`lx.no` 2→3，而**全語料 173 檔逐檔 `diff` 完全相同**（11,315、`unsup==0` 5 檔，零回歸零增益）；自舉模組 unsup 2,362 → **3,198** 屬「更多函式被嘗試」的預期上升（判據須同時看 `define` 行數）；餘 **L4 全語料行為門禁收斂**（主體殘差＝`#` 導入／下標讀／`ok(...)` 條件臂／值位匹配的 str/vec 臂值／空 match 臂與裸塊陳述，以及 B19 那條待拍板的鏈語義裁決）與 M5–M8 ⬜ 未開始                                                              | §6／§6.5／§5.3.4.ea–.eo    |

**〔2026-11-23 as-built 補記，B4 原文保留為歷史〕** M4-e 已續推至 **s152**（§12 ㉜–§70），M4-c 發射層与 M4-e 降級側門禁在 **v0.4.28 代次**（`tmp/s148/wt`，`d21fbb35`）下全綠（17/18，唯一紅燈 `ast-test` 43/48 為 kind 期望過期，見 §71 ③）；⚠️ **該綠燈不是現行 HEAD 的屬性**——HEAD `d236a956`（v0.4.29+）對 `compiler/src` 報 12 ERROR，M4-e 的「已續推至 s99n」等表述请一律以 §71 的代次結論為準。**〔2026-11-26 校正〕** 上述 v0.4.29+ 阻塞已由 **§96** 清償（B30），M4-e 續推 **s175**；全量 L0 重掃 **16 綠／2 紅**（紅：`h2m-test` 42 條 FAIL、`ck-test` rc=1，見 §95–§99），且 S0 在 **v0.4.36-dirty** 與**乾淨重建的 v0.4.37** 二進位下 `no build compiler` 皆 **1 ERROR**（`lx.no:1666 sb.init`；**第二輪已歸因**——觸發點 `compiler/main.no:32` 的 `_` 匯入，見 §98；**第三輪**二進位再重建後複驗仍 rc=1，見 §99）；M5 切片 1–5＋6① 已落地、M6 定點未收（見 §6 表）。
| B5  | `vec` 刻意偏離 Go 的 inline 展開（改用 4 個 helper），且數據緩衝用裸 `@malloc` 無 RC 頭                                    | 元素目前僅 i64，故無 RC 需求；擴容時 `@free` 舊緩衝 ⇒ 不泄漏**元素變成 `str`/`vec` 前必須換成 `@nolang_rc_alloc` + 逐元素 retain/release**，否則會 UAF偏離本身是為壓 IR 量級把擴容邏輯收斂成唯一一份（§5.3.4.bb） | §5.3.4.bb（:2500 附近） |
| B6  | 🔴 **工具鏈 bug（`no` 側）**：`#{overflow=wrap}` 首次綁定**算術**表達式後，該變數 `vec.push(v)` 靜默壓入 **0**（讀取/普通呼叫/字面量/插值全對） | 爆破半徑窄但**門禁全綠**（`opt`/`vet`/`no test` 都看不出來）⇒ 規避寫法：先裸宣告 `g = 0` 再帶註解重賦值`compiler/src` 現有代碼不觸發；已列為 SHS 檢查候選 | §5.3.4.bb（:2510 附近） |
| B7  | `vty`（值型別表）**按值 id 索引**，长度必须 ≥ 最大 id+1；漏填即越界读到脏型别（不会报错，只会发错 IR 或让 `opt` 报型别错） | s24 的唯一脆弱点**约束**：`hir2mir` 落地时必须分配值 id 的同一处写 `vty`，不得事后补填；`cg-emit-cfg` 壳已按 `n+1` 自动铺满，只有走 `-t` 入口的手写路径需要自律 | §5.3.4.bd |
| B8  | `%option` 在 IR 里只有**一个**型别（`{ i64, [3 x i64] }`），载荷的真实型别只活在语义层 ⇒ `OP-OPTGET` 只能读slot[0] 当 i64，对 `?str`/`?vec` 载荷是**错读** | 与 `%vec` 元素型别不可见是同一族问题（步长/布局靠声明而非型别）**约束**：`hir2mir` 必须按载荷型别选 op（i64 用 `OPTGET`，str 走 `OP-OPTMKSTR`/`OP-OPTGETSTR` 内联进 24B slot 且 data 指標須 ptrtoint/inttoptr 非 bitcast，vec ≤24B 走逐字段內聯（s40 已落地，免 alloca/bitcast），>24B 才 alloca+bitcast/堆裝箱），不能只看这是个 option`?str` 载荷内联读寫已落地（s28，§5.3.4.bh，免裝箱因 `%str-long` 恰 24B 与 `[3 x i64]` 佈局相容）`?vec`（`%vec` 恰 24B，三字段全 i64）內聯讀寫亦已落地（s40，§5.3.4.bu，走逐字段 extract/insertvalue 免 ptrtoint）>24 字节载荷（`?vec`/大結構）的堆上装箱（`tag==0` 才解引用）仍待實現〔⚠️ 2026-11-12 核對：本列「免裝箱因 `%str-long` 恰 24B 与 `[3 x i64]` 佈局相容」是 **2026-11-11 前的歷史論證**；slot 仍 24B、`?str` 仍 inline（16B ≤ 24B），但兩者已非 1:1 逐欄對應，三步 `insertvalue`／`ptrtoint` 還原 data 的理由過期。見 §5.3.4.ax／§5.3.4.bh／B28〕 | §5.3.4.be/.bh/.bu／§11.2 B28 |---
| B9  | 🔴 **跨模塊同名常數衝突**：`mir.no` 與 `cg-rc.no` 都曾定義 `OP-RETAIN`/`OP-RELEASE`（前者 MIR op 27/28，後者校驗事件碼 0/1）`compiler/tests/cg-test.no` 同時 import 兩者時未限定名會**同名衝突**（nolang 跨模塊調用須 `ShortName.` 前綴，見 R9） | 已消解：把 `cg-rc.no` 的事件碼改名為 `RC-RETAIN`/`RC-RELEASE`（同步改 `cg-rc-check-balance` 內參照）；MIR op 27/28 留給 `mir.no`**教訓**：新增 MIR op 前先 `grep` 全 `compiler/src` 的常數名，避免與既有模塊撞名 | §5.3.4.bf |
| B10 | 🔴 **模塊級實體在 LLVM 模塊內唯一（具名型別 **與全域符號**）**：`%struct.point` 原由 `cg-emit-cfg-t` 按本函式用到結構體就發一次發射；**同族的第二例在 s34 才暴露**——字面量全局 `@.s<k>` 只帶指令下標，兩個函式各自第 k 條 `STRCONST` 撞成同名 ⇒ `opt: redefinition of global` | 型別側已消解兩步：s29 收歸 prelude；**s31 起改由 `cg-runtime-struct-decls(sfc)` 這一支 API 唯一發射**（prelude 不再帶結構體型別，`cg-emit-cfg-t` 一個字都不發）⇒ 從一條註釋變成一個 API 形狀符號側由 **s34 的 `cg-lit-name(fname, k)` 修掉**（`@.s.<函式名>.<k>`，零 API 變更零模塊級狀態）**判據（可直接拿去審新 op）**：全局名裡**只含指令下標 `k`** ⇒ 必撞；含**函式名**或**模塊級常量** ⇒ 安全**教訓**：凡模塊級實體（具名型別全域常量宣告）都只能有**唯一**發射點；**單函式單元測試對此完全無鑒別力**——必須用≥2 個函式同時用同一型別/同一字面量的模組才驗得出 | §5.3.4.bi/.bk/.bn |
| B11 | 🟡 **結構體 `str`/`vec` 欄位 RC：原語已備，自動放置未做**s33 交付了 `OP-STRUCT-RETAIN=37`/`OP-STRUCT-RELEASE=38`（欄位位掩碼 + 逐字段三步 emit），但**誰在何處呼叫它們**尚未決定：`STRUCT-MK` 存欄位時**不 retain**`STSTORE`/`STRUCT-SET` 覆蓋舊結構體時**不 release** 舊欄位 | 現狀仍等價於淺拷貝 + 無所有權：欄位裡若是堆上 `str`（`@str_concat` 結果），源值一 release，結構體裡就是**懸垂指標**（UAF）**這條為什麼不能由發射器自動補**：`STRUCT-MK` 的操作數可能是 `STRCONST`（全局常量無 RC 頭，retain 會讀到全局對象之外的頭），而 `vty` 只帶**型別**不帶**所有權** ⇒ 要不要 retain必須由呼叫方用掩碼**顯式聲明**s32 的 e2e 只用 `STRCONST` 故 ASan 乾淨——**那不是安全性證據**；s33 的 e2e 用堆上串並已證明漏 retain= `heap-use-after-free`（§5.3.4.bm 負向對照 A）**剩餘約束**：`hir2mir` 降級str 欄位 struct前須補 ① 一個值是否擁有堆的所有權位（或等價的靜態判據）；② 在 `MK`/`SET`/`STSTORE` 存入處 retain覆蓋/離開作用域處 release 的**放置規則**與 B5（vec 元素非 i64）同一族 | §5.3.4.bl / §5.3.4.bm |
| B12 | 🔴 **ASan 門禁對 `.ll` 輸入默認不插樁**：`clang -x ir -fsanitize=address x.ll` 只鏈 runtime + libc 攔截器，**一行 `__asan_load*` 都不插** | 實測最小反例（`malloc`→`free`→`load`）：exit **0**二進位只有 `__asan_init`/`__version_mismatch`原因：ASan pass 只插樁帶 `sanitize_address` **函式屬性**的函式——clang 前端處理 `.no` 源碼時自動加，處理 `.ll` 輸入時**不加**⇒ **s26–s32 各節ASan 零報告只覆蓋 libc 攔截器**（`malloc`/`free`/`memcpy`/`memmove`），裸 `load`/`store` 的 UAF 全部漏報修法（已落地 `scripts/asan_instrument.py`）：給每個 `define` 補 `sanitize_address` 再交 clang（`opt -passes=asan` 手插亦可，但 LLVM22 在 MachO 上報 `doesn't support COMDATs, 'asan.module_ctor'`）**並行約束**：對照必須跑 `-O0`——`-O1/-O2` 會把常量串拼接整段折疊掉，負向對照變假綠 | §5.3.4.bm |
| B13 | 🟡 **跨函式邊界的所有權轉移未建模**：返回值把含堆欄位的結構體交給 caller 時，所有權轉移（callee 不得 releasecaller 收到即 owner）目前**只靠約定**；`check-rc-balance` 是按**值 id** 記賬的**函式內**靜態工具，跨函式看不見 | s34 用 e2e 釘住了傳參那一半（§5.3.4.bn：`STRUCT-RELEASE` 挪到 call 前 ⇒ ASan `heap-use-after-free READ of size 6`），但返回那一半沒有對照手段——callee 若在 `RET` 前把自己的堆欄位 release 掉，caller 拿到的是懸垂結構體，而**現有工具全綠**（`opt`/`no vet`/函式內賬本都不跨邊界）**約束**：`hir2mir` 落地返回含堆值前必須補：① 一個跨函式的擁有權傳遞判定（Go 側 `moveTransfersOwnership` 的 RC 版）；② 或更保守的做法——把返回值也納入 `check-rc-balance` 的記賬（把 `RET` 的堆值記成一次 RETAIN 事件交給 caller）與 B11 同一族 | §5.3.4.bn |
| B14 | 🟡 **整數除零護欄的 noc↔Go 保真缺口（`OP-DIV/MOD` 及無符號 `OP-DIVU/MODU`：`noc` 直發裸 `sdiv/srem/udiv/urem`，缺 Go 後端的 select 護欄）**：s35 的 ALU 家族把 `OP-DIV`/`OP-MOD` 直接發成 `sdiv`/`srem i64`，s36 的無符號族把 `OP-DIVU`/`OP-MODU` 直接發成 `udiv`/`urem i64`——但本件核實權威 Go 後端 `src/mir/codegen.go` 其實在 codegen 層就插了護欄（`icmp eq <divisor>,0` + `select` 安全除數，使除零結果有定義，僅 `isFloat` 跳過）——故 `sdiv/srem/udiv/urem` 指令本身無錯，真實缺口是 `noc`（自舉 codegen）把 `OP-DIV/MOD`（s35）與 `OP-DIVU/MODU`（s36）直發裸指令，缺了 Go 後端有的 select 護欄 ⇒ `noc` 產物除零是 SIGFPE，而 `no` 是定義值（保真缺口，非雙方都 UB） | Nolang 語義層本應把 `x/0` 就地降級為 `?i64` 的 `err`（AGENTS.md §3.5），但這屬 `hir2mir` 的**語義降級**職責不是 codegen 這層；`sdiv/srem/udiv/urem` 本身無錯，缺的是在除法處補 option 包裝的上游規則**約束**：`hir2mir` 落地整數除法時必須在發 `OP-DIV`/`OP-MOD`（及無符號版）前插入除零判定並降級為 `?i64`（或顯式選照抄 Go 的 UB並寫進 `compiler/src` 檔頭），否則 `noc` 產出的程式會把本該 `err` 的除零變成 SIGFPE，且 `rc`/`opt`/`no vet` 全綠測不出來 | §5.3.4.bo / §5.3.4.bp / §5.3.4.br（除零護欄更正）／§5.3.4.bs（s38 落地 codegen 層 `select` 護欄）／§5.3.4.bt（s39 落地 `divZeroReport` stderr 報告；本項 codegen 半項至此全收，僅餘 `hir2mir` 的 option 降級半項；註：s75/s76 已落地 `h2m` 側 i64/u64 除零護欄，與 codegen 半項對齊，剩餘僅 option 包裝降級）|
| B15 | 🔴 **入口檔缺 `ps` 的傳遞依賴（`asp`／`lx`／`tok`）時症狀不報錯**——只導入 `ast`／`ps`／自建檔時跨模組常量解析不到，要麼 `v0.4.13` 構建期 `EmitLLVM: consumer reads value 0 (NoVal) … bug #85` 泛濫（s55 實測 286 KB 日誌，含 `ps_parse_stmt` 165 條），要麼**構建成功但運行期無限循環掛起**（同目錄最小探針實測） | 未解析常量被靜默降成 `const void` 而非硬錯誤——正解在 Go 側把未解析常量報錯；本側只能靠入口檔自查補齊導入（依 §2 不改他人源碼） | §5.3.4.cj／`compiler/tests/ps-test.no` 檔頭（同記述先於 s55 存在）／`compiler/tests/h2m-test.no` 檔頭警告注 |
| B16 | ✅ **已銷帳（2026-11-04，s64，§5.3.4.cs：實參改走側池 `args`，`xa[k]`=池內基址下標、`bs`=個數，段內值 id 可任意散布）**——原缺口：🔴 **`cg` 的 `OP-CALL` 實參必須佔連續值 id（`xa[k]..xa[k]+bs[k]-1`），Go 側 `Instruction.Args` 是任意 `[]ValueID` 無此約束** | s56 的調用降級只能在"每個實參恰好吃一個新 id（字面量／零參調用）或復用上一個剛分配的 id"時產碼，`ad(a, 2 + 3)` 這類留空洞的實參被門禁抓走（計 `unsup`，整函式不產碼）**約束**：真實修法是把實參放進獨立 args arena（需改 `cg-emit-cfg-t` 的 12 條形參並觸及 342 條 `cg-test`）；未改前任何降級器都必須自證連續性，不得假設"按序分配就連續"**s64 銷帳**：按真實修法落地（側池＋必填第 13 形參）；同族殘留僅餘 `OP-STRUCT-SET` 的 `xa[k]+1` 自帶約定，另記 B26 | §5.3.4.ck（s56）／§5.3.4.bd（s24 連續約定源頭）／§5.3.4.cs（s64 銷帳） |
| B17 | 🔴 **多輸出函式的呼叫形式是 `a, b = f(x)`——把已有變量按位置傳入 `f(x, a, b)` 不回寫輸出，且 checker 不報任何錯（靜默）** | s56 開發期實測：四個輸出全部拿到呼叫方初值，函式名被降成空串（產出 `define i64 @()`），`rc`/`opt`/`no vet` 全綠——看不出任何異常**約束**：自舉側凡需讀多個輸出必須用逗號多賦值形（權威用法見 `compiler/src/ps.no` 的 `src, src-expr = ps-for-source(t, p)`）；未降級的函式必須走"不產碼"而非補零返回，否則差分看像通過而實值全錯 | §5.3.4.ck（s56） |
| B18 | 🔴 **呼叫直接嵌在另一呼叫的實參位時，傳出去的是內層函式的輸入參數值而非它的輸出參數值（Go 工具鏈側）** | s57 合成 AST 實測：`ast.kid-add(t, iff, mk-block1(t, then-s))` 把塊節點添成 `then-s`（內層的**輸入**）而非 `mk-block1` 的回傳值（它的**輸出**），降級因此把 LetStatement 當 BlockStatement，`unsup` 計 2；拆成"先落具名局部再傳參"即正確（`mk-infix(t, '>', idn, iz)` 一類純值巢狀未見異常，爆破面限"輸出參數作實參嵌入"）；**約束**：凡靠回傳值續建結構的呼叫一律先落局部變數（`h2m-test.no` 的 `test-flow-else-syn` 已寫成紀律注記）；依 §2 黃金法則不改他人代碼 | §5.3.4.cl（s57） |
| B19 | 🔴 **花括號短路鏈若沒有兜底臂，Go 工具鏈不短路——所有命中的臂都執行，最後寫入者贏**（規範上是 if/elif 只取首個命中臂） | s58 對拍實測：`tw = (n i64) (r i64) { r = 0 { n > 3 -> { print('L1')  r = 1 }  n > 1 -> { print('L2')  r = 2 } } }` 在 `n = 4` 印出 `L1` **與** `L2` 並回 **2**；同一鏈補上兜底臂 `-> { print('MW')  r = 9 }` 即短路正常（`n = 4` 只印 `M1` 回 1）⇒ 爆破面限"無兜底臂"，成因未定位（推測與末端不匯聚的折疊分支有關）；**約束**：自舉側 `h2m` 按規範產碼（首臂命中即 `BR` 匯聚），對拍程式必須為每條鏈補兜底臂方可比；最小反例 `tmp/s58-sem3.no`；依 §2 黃金法則只記錄不改他人代碼 | §5.3.4.cm（s58） |
| B20 | 🔴 **花括號鏈的全部臂體皆純賦值（無副作用）時，兜底臂的寫入被整個丟掉——鏈內讀得到／鏈外讀不到** | s58 對拍實測：`{ n > 3 -> r = 1  -> r = 9 }` 在 `n = 0` 時函式內 `print(r)` 得 **9**，呼叫方拿到 **0**（`tmp/s58-sem7.no` `e1(0)=0`）；副作用塞進任一臂即恢復（`e2` 首臂加 print ⇒ 9；`e3` 兜底臂加 print ⇒ 9）；改用局部量再賦給輸出參數同樣丟（`tmp/s58-sem8.no` `loc(0)=0`）；兜底臂是唯一臂時正常（`only(0)=9`）⇒ 爆破面是"多臂 + 全純賦值"；**約束**：`h2m` 按規範發射（兜底臂體真落塊並 `STORE`），對拍時讓兜底臂寫入值與鏈前預設值同數，使 Go 側丟不丟寫入都不影響結果（§5.3.4.cm 關鍵點 4）；依 §2 只記不改 | §5.3.4.cm（s58） |
| B21 | 🟡 **Go `hir2mir.lowerFor` 認到計數位時靜默吞掉條件位**：`src/mir/hir2mir.go:4871-4975` 在 `countID != NoID` 時直接轉入計數分支（`:5408-5474` `lowerCountFor`），既不檢查也不降級 `Condition`——像 `3 * (n < 2) { }` 這種計數位與條件位並存的節點，Go 側把條件當不存在 | `noc` 側採**有記錄的偏離**：`compiler/src/h2m.no:1053` 對 `cnt != 0 && cond != 0` 形狀計 `unsup` 並讓整函式不產碼，而不是照 Go 丟棄條件——理由是靜默丟棄會讓差分兩側拿到同一退出碼而中間求值路徑不同（假綠）**約束**：若要跟齊 Go，需先在語料中確認 "count 與 cond 並存" 的真實用例（本輪探針與 `h2m-test` 未見），否則保持門禁更穩；負例由 `test-cnt-gate` 釘住 | §5.3.4.co（s60m） |
| B22 | 🔴 **`ps.no` 不為標識符計數位建 `ForStatement`**：`n * { }`（計數位是標識符而非整數字面量）實測退化為 `K-EXPRESSION-STATEMENT`(kind 27) 包 `K-IDENT`(kind 35)，並在旁落一條 `K-LET`(kind 42)（`tmp/s60m-ast-out.txt` 的函式 `f` 段）；只有整數字面量形 `3 * { }` 與 `} * 3` 才產 `K-FOR-STATEMENT`(kind 30，`nkid=6`) | 降級側只能對該形計 `unsup` 不產碼（`tmp/probe-s60m-ir2.no` 實測 `unsup=1` 且函式 `g` 完全不進 IR），而不是去猜旁落的 `K-LET` 語義把它拼回循環——拼回去等於在 codegen 層重寫解析器**約束**：真正的修法在 `ps.no` 的前置掃描臂群補標識符計數位，依 §2 黃金法則本輪只記錄不改他人源碼 | §5.3.4.co（s60m） |
| B23 | 🟡 **Go `hir2mir.lowerRangeFor` 用 `l.locals[varName] = iSlot` 登記循環變量，同名嵌套時內層覆寫外層且循環結束後不恢復**：`src/mir/hir2mir.go:5095` 直接寫表，全函式範圍內無 save/restore——外層 `i <- [0..5)` 體內再寫 `i <- [0..2)` 時，內層結束後 `locals["i"]` 仍指向內層槽，外層其後對 `i` 的引用會讀到內層的最後值——外層自身的終止判與步進走已捕獲的 `iSlot` Go 變量（`:5145`／`:5148`／`:5167`／`:5170`），不受污染，故爆破面限"同名嵌套且內層之後仍引用該名"；`loopStack` 由 `defer` 恢復（`:5127`）而 `locals` 不會，兩者不同步；本輪**未做 Go 側 e2e 實測**，屬源碼研讀結論 | `noc` 側採**有記錄的偏離**：`compiler/src/h2m.no` 以活動名棧 `c.rnms`／`c.rnms-n`（:104-105／:1373-1378）判重，進區間循環 push 源名，退出 pop，同名嵌套即計 `unsup` 令整函式不產碼（鑑別態 `tmp/s61-g1-nested-same-name.no` 實測 exit **101**），而不是複製這個覆寫語義——理由是兩顆同名槽在 IR 文本上完全對稱，反向刀切不出差異，產碼等於未驗證**約束**：與計數循環的 `@cnt<node-id>` 合成槽（§5.3.4.co 關鍵點 2）是兩條路徑，計數位不判重因它不引入源碼可見名；日後若要收該形，先補 Go 側 e2e 釘住預期值再定方針 | §5.3.4.cp（s61） |
| B24 | 🟡 **Go 容器遍歷把循環變量綁到元素位址（`bindElemPlace`），體內寫 `v` 即寫回容器；`noc` 側 `OP-VECGET` 交回副本，寫 `v` 只改槽**：`src/mir/hir2mir.go:5179-5301` 的容器分支在 body 塊 `OpIndex` 之後對非 map 源調 `bindElemPlace(...)` 並 `defer restore()`，循環體內的賦值直接落到 `dat + i*8`；`restore` 於循環結束還原綁定 | `noc` 側採**有記錄的偏離**：`compiler/src/h2m.no` 以活動名棧 `c.epl`／`c.epl-n`（:118-119／:1610-1615）登記循環變量名，`h2m-var-write` 入口（:377-390）掃中即計 `unsup` 令整函式不產碼（鑑別態 `tmp/s62-g1-write-loopvar.no` 實測 exit **101**），而不是產出一個與 Go 語義不同的寫回；差分對拍因此只在**只讀循環變量**子集上同語義（`tmp/s62-oracle.no` 檔頭明載）**約束**：要收該形需在 `cg.no` 補一條回寫路徑（新增 `@vec_set_i64` helper 或直接發 `dat + i*8` 的 `getelementptr` 加 `store`），並以 e2e 釘住 Go 側寫回後的容器實況再定方針；依 §2 黃金法則不改他人代碼 | §5.3.4.cq（s62） |

| B25 | 🟡 **差分對拍的語料兩側都必須合法：算術結果是 `?i64`，不可直接賦給 `i64` 變量；`x - 1: { ... }` 這類表達式主體在 parse 期就脫離 Matched** | s63 實測：oracle 首版寫 `y i64 = x - 1` 被 Go checker 拒（`cannot assign ?i64 value to i64 variable 'y'`，錯誤尾碼 `15w45dqk`），改成拷貝 `y i64 = x` 才兩側同時合法——noc 側不會因 oracle 編不過而報錯，只有真跑差分才看得見，故 **oracle 的 `no build` 必須每輪實跑**，不能只跑自產 IR 那一側；同輪另測得三條語言邊界（Go 文案自證：the one-line form `k = <expr>: { ... }` only attaches when `<expr>` is a bare identifier; otherwise the match detaches；多值樣 `1, 2 ->` 報 `expected variable name after ','`；option 單 `ok ->` 臂報 `option match must handle all branches: err, nil, ok`）——三者屬語言邊界而非自舉缺口，`h2m-lower-surface` 對其計 `unsup` 是正確行為 | §5.3.4.cr（s63） |
| B26 | 🟡 **`OP-STRUCT-SET` 的新欄位值 id 仍走自帶連續約定（`xa[k]`=舊結構體值 id、`xa[k]+1`=新欄位值 id），s64 的側池只摘了 `OP-CALL` 一條**：`mir.no:393` 註已改口「本 op 自帶連續約定，⚠️ s64 後與 `OP-CALL` 非同形」；發射側仍按兩個相鄰 id 讀舊值與新值（s30 形制，§5.3.4.bj） | `h2m` 落地結構體寫欄位時必須先自證「舊結構體值 id 與新欄位值 id 恰相鄰」，不得假設任意散布；或把本 op 也併入側池形制（需同步 `cg` 的 STRUCT-SET 臂與 `cg-test` 斷言）**約束**：`h2m` 現對 `STRUCT-SET` 全計 `unsup` 不產碼，故本項暫無實彈路徑，落地形參／返回值結構體欄位寫入時才觸發 | §5.3.4.cs（s64 關鍵點 6）／§5.3.4.bj（s30 SET 連續約定源頭） |
| B27 | 🟡 **Go 嵌套 match 的 `it` 海森堡（no-print 得 2、print 下得 3）**：`n: { 1 -> { t0 = it; m: { 2 -> r = it; -> r = 9 }; r = r + t0 }  -> r = 0 }` 在 Go v0.4.13 與 HEAD 上無 print 時得 **2**（外 `it` 被內層 `it` 騎絕），語義值應為 **3**（外 it=1、內 it=2、`r = it + t0 = 3`）；向函式內任一處加 `print` 後鏈語轉到 3，noc 側恆穩 3。探針對不齊時 **不改合法源碼繞過**（黃金法則），改探針為「一切內層計算全放內臂」的 `2 -> r = it + t0` 穩形；證據文件 `tmp/s65-sem.no`/`s65-sem2..6.no`/`s65-sem4.no`/`s65-sem5w.no` | 未修（屬 Go 側 S0 hir/mir/checker 在途，非自舉線）；待 Go 側回銷後可重新以舊形開探針差分 | §5.3.4.ct（s65 驗證環境 Go oracle 對拍段） |
| B28 | ✅ **已清償（2026-11-12）：selfhost `%str-long` 由 24B `{ i64, i64, i8* }` 同步為 16B `{ i32, i32, i8* }`**（原記帳：`compiler/src/cg-runtime.no:44` 發 24B 型別、`:163` 發 `{ i64 0, i64 0, i8* null }, i64 %total, 0`；`cg.no` 檔頭寫「`%str-long` 恰 24B = `[3 x i64]` 槽」；`OP-OPTMKSTR`／`OP-OPTGETSTR` 按三欄 i64 逐欄 `insertvalue`） | **落地**：① prelude 型別改 `{ i32, i32, i8* }`；② `OP-STRCONST` 字面量直接給 `i32`、`OP-STRFROMVEC` 補 `trunc i64→i32`；③ `OP-STRLEN`／`OP-STRCAP` 補 `zext i32→i64`；④ `@str_eq`／`@str_concat` 欄位型別與 `{ i32 0, i32 0, i8* null }` 聚合常數同步，其函式本文與 Go `emitPrelude` **byte-identical**；⑤ `OP-OPTMKSTR` 存前 `zext i32→i64`、`OP-OPTGETSTR` 讀後 `trunc i64→i32`，`OP-OPTEQSTR`／`OP-OPTNEQSTR` 兩側重建 16B `%str-long` 並修掉 trunc 的 SSA def-before-use；`mir.no` 註釋一併改口。`%option` 的 24B slot（`optSlotDefaultBytes = 24`）**未變** ⇒ `?str` 仍 inline、只佔前 16 字節（結論不變、理由已更新）。**門禁**：`cg-runtime-test` 84/84、新增 `cg-str16-test` 41/41、完整 `.ll` 的 `opt -passes=verify` rc=0、`clang`＋C main 端到端 4/4 期望值、`h2m-test` 1031/1037 與基線一致無回歸。**殘差已清（⑦，2026-11-12 第四輪）**：`cg-test.no` 的 24B 時代文字斷言與 `15w45dqk` 編譯阻斷已一併校正，整檔 **358/358 全綠**；清償後 selfhost `.ll` 已可與現行 Go 後端做 L4 行為對拍 | §5.3.4.ax／§5.3.4.bh／§11 B8／§11 後 ⑥／⑦／`docs/docs/lang/memory.md`〈型別佈局〉 |
| B29 | 🔴 **`#` 模組導入（M5 入場券，自舉唯一剩餘結構性缺口）**：`ps-parse-use`（ps.no:985）不拆 `<path>.<symbol>`（把 `.dispatch` 符號吞進 path）、`h2m-sigs` 逐模組建（h2m.no:3952）、`h2m-lower-expr` 點號呼叫全擋（`cd.kind != asp.K-IDENTIFIER -> ok-call = 0`，h2m.no:2095）⇒ 611 條點號呼叫與 37 條 `K-USE-STATEMENT` 完全不被消費，`noc build compiler` 產物執行 `version` 不印 | **設計已立（2026-11-12，⑭）**：whole-program 降級（共享單 `agg = h2m-new()` + 全域簽名表 `key = mod.fn` + 多模組 body 串接 emit `@<mod>.<fn>`）；呼叫側 `K-DOT-EXPRESSION` 查全域表 emit `call @<mod.fn>`；**待實施**（⑭ ⑪ 六切片，首片＝`ps-parse-use` 拆分 `<path>.<symbol>`＋`as`，見 ⑭ ③ 修正點 1） | ⑭（2026-11-12 前向設計） |
| B30 | ✅ **已清償（2026-11-26）——工具鏈代次偏移（2026-11-23 新增，當時為自舉第一號阻塞）**：v0.4.29 起，**非字面量運算元的算術**與**`vec[i]` 索引讀**由 `T` 改為 **`?T`**（`dfe9be7d` 安全索引降級、`ff40c2e8` option 載荷型別追蹤），且 `#{overflow=wrap}` 只決定失敗值、**不回頭改型別**。`compiler/src` 現有 **12 個站點**未移居：`lx.no:263/268/273/327`（`v = c - B-DIG0` 等）、`ps.no:8175`（`it = ps-peek-token(p)`）、`cg.no:343`（`cur = bk`）、`h2m.no:3941`（`cn = cn2`）+ `h2m.no:1767/1772/1816/1821/3937`（`optunuse`）⇒ `no build compiler` **12 ERROR**、L0 18 套僅 5 套綠（紅：ast/build-package/cg-str16/cg/ck/drv-build/h2m/lx/pkg-ll-call/pkg-ll/pkg-sigs/ps-err/ps）；同一份 `compiler/src` 在 **v0.4.28 代次**（`tmp/s148/wt`，`d21fbb35`）下 `no build compiler` **rc=0**、17/18 綠 ⇒ **§66–§70 的綠燈與「自舉閉環已達成」結論是代次釘住的歷史事實，不是 HEAD 屬性**。對照：`no vet src/std` **0 error**（標準庫已移居），缺口只在 `compiler/src` | **待實施**：12 站逐站改寫為 `k = <expr>` + `v = k: { ok -> it; -> <default> }`（或 `?=`／`_ =`），每站須配 A/B 量測確認 unsup/dropped 不回歸；`no fix --filter=15w45dqk`／`--filter=optunuse` 可預覽自動修復。**清償內容（2026-11-26）**：這批站點已隨 v0.4.35／v0.4.36 的工具鏈漂移適配一併改寫（詳 **§96**），現行 `./bin/no build compiler` **rc=0**、L0 全量重掃 **16 綠／2 紅**（`h2m-test` 42 條 FAIL、`ck-test` rc=1，見 §95／§96）；且 S0 二進位重建為 v0.4.36-dirty 後 `no build compiler` **再現 1 ERROR**（`lx.no:1666 sb.init`；**2026-11-26 第二輪已歸因**——乾淨重建的 v0.4.37 二進位同樣重現，非 dirty artifact；觸發點 `compiler/main.no:32` 的 `_` 匯入，見 §98；第三輪二進位再重建後仍 rc=1，見 §99）；本列上半的 12 ERROR／13 紅數字為 v0.4.29+ 代次的歷史紀錄 | §71（2026-11-23 收口輪）／§98／§99 |
| B31 | 🟡 **已歸因（2026-11-26 第二輪，详 §98）：套件模式 callee 解析失效——`lx.no:1666:16 nolang-codegen: unknown callee sb.init in func lx.dump`**。原記：同一支 `./bin/no` 對 `compiler/src/lx.no` 做**單檔** `-check` 為 **rc=0**，僅**套件模式** `./bin/no build -check compiler` 報此 **1 ERROR**；`sb.init` 確在 `compiler/src/util/sb.no:23`，而 `lx.no:18` 以 `# /compiler/src/util/sb.sb` 匯入 ⇒ 指向 v0.4.36 的 import／模組別名解析（與 `# path _` 同批），非 `lx.no` 本身；**v0.4.37 既未引入也未修復** | **结论（§98）**：① **是真劣化**——以 `make FORCE=1 no` 乾淨重建出 `v0.4.37-1-gdcf134c4-dirty`（mtime 17:14）後錯誤**逐字重現**，非 15:14 那支 dirty 二進位的 artifact；② **觸發點收窄到 `compiler/main.no:32` 的 `# /compiler/src/util/sb.sb _`**——在整套副本（`tmp/pkg-c`，僅機械改寫匯入路徑）上，刪該行或改為**裸匯入**皆 **rc=0**，換成 `# …/tok _` 也 rc=0（`_` 本身不致命，**同一個已被其他模組裸匯入的模塊**才是）；③ **最小重現 `tmp/pkg-e`**：模塊同時被「他檔裸匯入」＋「`main` 以 `_` 匯入」時，其 `<別名>.<函式>` callee **全部失真**——`sb.init`／`sb.initialize`／`sb.push-byte`／`sb.clear`／`sb.str`／`sb.zzz`／`sb.foo`／`sb.mk` 皆 **rc=1 unknown callee**，`sb.new` 則**靜默錯值**（产出 `0` 而非 `1024`——`-check` 看似 rc=0 但語義已壞）；改成裸匯入後**全部正常**（`print(mod.dump())` ⇒ `1024`） **第三輪複驗（§99）**：`bin/no` 於 18:03 被平行會話再重建（同版本串，buildDate 由 09:14:42 → **10:03:08**），以該二進位重跑 `no build compiler` **仍 rc=1**、錯誤逐字相同（`tmp/check-compiler-now.out`）⇒ ①②③ 不受影響；**規避仍未套用回 `compiler/`**。✅ **第四輪（§100）已落盤**：`compiler/main.no:32` 改為裸匯入 ⇒ `no build compiler` rc=0、`-check` 零 hint，並 build 出可行駛的 `tmp/noc-s1x`（`noc v0.0.1-m0`）；② 的「阻塞」清掉，① 的真因仍留 | §98／§99／§100；證據 `tmp/pkg-c-check.out`、`tmp/pkg-c-probe{5,6,7,8}.out`、`tmp/pkg-e-check*.out`、`tmp/pkg-e-out{,2}`、`tmp/probe-two-unknown.out`、`tmp/probe-dotted.out`、`tmp/check-compiler-v37clean.out`、`tmp/check-compiler-now.out`、`tmp/check-compiler-sbbare.out`、`tmp/build-noc-s1x.out` |
| B32 | 🔴 **`compiler/tests/ck-test.no` 自 v0.4.35 起紅**：`:151:5 [ERROR] duplicate variable 'p'`——`test-order` 同一函式作用域內有兩處 `p str = ''`；`git show 310e15a5 -- compiler/tests/ck-test.no` 證實為 v0.4.35 遷移所加（`310e15a5^` 版無 `p`）。此為全量 L0 **16 綠／2 紅**（**第四輪之前**；第四輪後為 17 綠／1 紅）之一，修法前 L0 不可能全綠 | ✅ **修法已驗證（2026-11-26 第三輪，详 §99）**：真实文件**只刪** `:151` 那一處 `    p str = ''`（`diff` 僅此一行，探針 `tmp/ck-fix-probe.no`）⇒ `'passed:' 20 / 'failed:' 0 / 'total:' 20`、`ALL TESTS PASSED`、rc=0（`tmp/ck-fix-probe.out`）；✅ **第四輪已落盤**（§100）：真實 `compiler/tests/ck-test.no` 只刪該行，重跑 rc=0、20/20 `ALL TESTS PASSED`（`tmp/l0raw-v37fix/ck-test.out`），L0 因此由 16 綠／2 紅 → **17 綠／1 紅**。原建議（改名 `p2` 等）非必要 | §96 Residuals ⑤／§97 Residuals ②／§99／§100 |


### 2026-11-08 追記：表達式主語的值位 match（B25 第一項已於 Go 側解除）

`src/parser/expr.go` 的 `: {` 附加原本全部位在 Pratt 中綴迴圈**之前**，中綴運算結果
要等迴圈跑完才成形，故 `r = a % b: { ok -> it  -> 0 }` 會裂成 `r = a % b`＋一條
主體為空的裸 match。現在迴圈之後補一次附加（`precedence == LOWEST`＋CTX_EXPR＋
區塊須為 match 形狀），整段 match 成為單一 RHS，`expr: { ... }` 的優先級高於 `=`。

配套三處：`src/parser/lowering.go::resolveSubjectMatch` 為 option 算術主語
（`+ - * / %` 且兩側型別可判定）合成 `__match_subj_L_C ?T` wrapper，保證單次求值、
tag 比較與 `let it T` 綁定；`lowerer.inferValueMatchResult` 把值位 match 的結果
登記為 plain payload 型別，修掉「連續兩段值位 match 第二段 `it` 無型別 ⇒ MIR 零填」
（最小反例 `tmp/zz-valmatch/q1-consec.no`，修前 `1/0/0/0`、修後 `1/1/1/1`）；
`ASTVersion` bump 到 `2026-11-08.5`。`no fmt` 直接由 SurfaceMatch 渲然主語，實測
兩次格式化逐字相同、`no vet` 零 issue。門禁：
`src/parser/value_match_expr_subject_test.go`、`src/fmt/value_match_expr_subject_test.go`
（皆已實測判別力：關掉修復即失敗）。

> 本追記只描述 **Go 工具鏈**。上表 B25、`h2m-lower-surface` 的 `unsup` 與 s63 的
> 自舉差分語料屬 v0.4.13 歷史紀錄，自舉側尚未收表達式主語，維持原狀。


### 2026-11-12 追記：as-built 現況核對（只改文檔，未動 `compiler/`）

本輪是**文檔現況核對**：修正檔頭「`compiler/` 子項目目前不存在」、§4.1.1 的 2026-10-30 盤點、§6／§6.5／§11.2 B4／文末 2026-11-06 快照等過期表述，並補上 s98–s99n 與 2026-11-10／11-11 的變更。**未修改任何 `compiler/` 源碼**；§5.3.4 的歷史增量紀錄與實測證據全部保留，只加「歷史」標記，不覆寫。

**① 現況（2026-11-12，`HEAD = 0e055e11`）**

- `compiler/src/*.no` **14 檔**＋`compiler/src/util/*.no` **2 檔**；`compiler/tests/*.no` **13 檔**、`fixtures/*.no` **69 檔**（逐檔清單見 §4.1.1 末的 as-built 校正；⚠️ 此為 doc-only 輪次當日計數，⑥／⑦ 後 `compiler/tests/*.no` 為 **14 檔**）。
- M0–M3 完成；M4-a/b/c 已落地；**M4-e `h2m.no` AST→MIR 降級已續推至 s99n（件號 54，§5.3.4.eo，2026-11-09）**；**M4-d 已於 2026-11-12 接線落地（§11 後 ⑧：`h2m-lower-module` 合成 `@main`＋`link.no`＋`drv.cmd-build`／`cmd-run`，`drv-build-test` 16/16、e2e exit=42）**；`print`／`eprint` 已降級（§11 後 ⑨，`drv-build-test` 31/31）、`...` 佔位陳述與字面量插值已降級（§11 後 ⑩，`drv-build-test` 42/42、`lx-test` 81/81、L4 真 SAME 2→4），殘差為 L4 全語料行為門禁收斂（主體＝下標讀／方法調用／`#` 導入／block-as-value／`ok(...)` 條件臂）；M5–M8 未開始。
- s99 系列（14 節，§5.3.4.eb–.eo）補的是 **struct 全族＋所有權**：定義／欄位訪問／形參返回值／跨塊槽／跨函數／欄位型別（str·f64·嵌套·`[]i64`）／欄位 RC 取得與 scope-exit 釋放／vec 欄位就地索引；s99m 引入所有權 provenance（`ownn`／`ownv`／`rdval`／`rdown`／`retset`）並撤除 `mem==1` 且含 `OP-CALL` 的整函數閘門；s99n 補 vec 半邊——`K-SLICE-LITERAL` ⇒ `OP-VECNEW`／`OP-VECPUSH`、`@vec_free`／`OP-VEC-FREE = 94`、三條所有權外流門禁，使 str／struct／vec 三族的「取得所有權 ↔ scope-exit 釋放」配對齊備。

**② 2026-11-10 的兩筆重構**

- `a4b7c66f` `refactor(tape): optimize and flatten tape and kinds data structure`：`compiler/src/asp.no` 的 AST dump 規格表由嵌套陣列改成**扁平 `[]i64` 指令帶**——`tape` 每 **5** 個 `i64` 一條指令 `{op, a, b, c, d}`、`kinds` 每 **4** 個 `i64` 一種節點 `(name-id, first-instr, instr-count, reserved)`；同步改 `ast.no`／`ps.no`／`h2m.no`／`cg.no` 等讀表側與多檔 fixtures。`asp.no` 是**生成物**（`scripts/gen_ast_spec.py`），不可手改。
- `0fbbe684` `refactor(h2m): improve struct lowering and ownership handling`：重構 `h2m.no` 的 struct 降級與所有權處理（`h2m-test.no` +92 行），並把 `drv.no`／`shs-check.no` 與大批 `src/std/**`、fixtures 的結構字面量寫法統一為 `{...}` 緊貼型別的形式。

**③ 2026-11-11 的後端佈局變更（當日尚未同步到 selfhost；2026-11-12 已清償，見下方 ⑥）**

- `0e055e11` 在 §5.3.4.ax 補了 11 行警示：Go 後端 `src/mir/codegen.go::emitPrelude` 的 `%str-long` 已由 `{ i64, i64, i8* }`（24B）改為 **`{ i32, i32, i8* }`**（u32 len／u32 cap，16B），對外 API 仍是 `i64`（讀 `zext i32 -> i64`、寫 `trunc i64 -> i32`）；`docs/docs/lang/memory.md`／`str.md` 同步。
- 同一 commit 重生 `asp.no`：`KIND-COUNT 73→74`、`STR-COUNT 190→191`、`INSTR-COUNT 313→315`，新增 `EmptyStatement` 節點。
- **風險（2026-11-12 當日觀測，現已過期；修正見 ⑥）**：當日 `compiler/src/cg-runtime.no:44` 仍發 `%str-long = type { i64, i64, i8* }`、`:163` 仍發 `insertvalue %str-long { i64 0, i64 0, i8* null }, i64 %total, 0`；`cg.no` 檔頭仍寫「`%str-long` 恰 24B = `[3 x i64]` 槽」⇒ selfhost 產出的 IR 與現行 Go 後端 ABI **不相容**，§11 B8／§5.3.4.bh 的「24B 1:1 相容」論證亦一併過期（但 `?str` 仍為 inline，詳下條）。同步四步見 §5.3.4.ax 警示：① prelude 改 `{ i32, i32, i8* }`；② `OP-STRCONST` 的 `insertvalue` 先 `trunc i64 -> i32`；③ `OP-STRLEN` 的 `extractvalue` 後補 `zext i32 -> i64`；④ `OP-STRCAT` 等 helper 的聚合常數改 `{ i32 0, i32 0, i8* null }`。**本輪未處理**（依使用者裁定本輪只改文檔）；已正式記入 **§11.2 B28**，並於後續實作輪次清償（見 ⑥）。
- **對 `%option` 的精確影響（2026-11-12 核對）**：`%option = { i64 tag, [3 x i64] slot }` 的 **24B slot 未變**（`src/mir/codegen.go::optSlotDefaultBytes = 24`；`docs/docs/lang/memory.md`：「`%vec`（24 字節）與 option 預設的 24 位元組 inline payload 槽位**沒有**改變」）⇒ `?str` **仍是 inline、不需堆裝箱**，只用了前 16 字節放 `{ u32 len, u32 cap, i8* data }`。但 §5.3.4.bh／§11 B8 的「`%str-long` 恰 24B、與 `[3 x i64]` 1:1 相容 ⇒ 三步 `insertvalue`＋`ptrtoint` 還原 data」**理由已過期**：兩個 u32 擠進前 8 位元組、指標在 offset 8，Go 現行走「把 slot 位址 `bitcast` 成 `<payload>*`」（`optionPayloadInline` 段註釋）。⇒ 同步時**不只 prelude 四步**，`OP-OPTMKSTR`／`OP-OPTGETSTR` 亦須依 16B 重做（B28 第⑤步，**已於 ⑥ 落地**）。

**④ 門禁現況（誠實標注：非全綠）**

- `h2m-test.no` ⇒ **1031 passed / 6 failed / 1037 total**（§5.3.4.eo）；6 失全為 `s98 optmatch`，係併發 session 改 `cg.no` 的 option 回歸，首輪 baseline 即已失。
- `cg-runtime-test.no` ⇒ **66/66 全綠**（含 s99n 新增的 `@vec_free` 5 條斷言）。
- `cg-test.no` ⇒ ⚠️ **整檔當前不可編譯**：`15w45dqk` 檢查器把「plain `i64` 變數收 `?i64` 右值」收成硬錯誤，檔內 5 處 `j`／`w` 命中（§5.3.4.ea／.eo）；s99n 的 `test-vec-free` 已用最小閉包探針 `tmp/probe-s99n-cgfree.no` 單獨跑過 **4/4**。**（⚠️ 此為 doc-only 輪次當日觀測，已過期；④ 全節保留為歷史證據，現況見 ⑦：358/358 全綠）**
- 其餘 L0 抽測亦非全綠：`lx-test` 70/70、`ck-test` 20/20、`diag-test` 7/7；`ps-test` 39/42、`ck-sig-test` 41/50；`tok-test`／`ast-test`／`ps-err-test`／`util-test`／`verify-struct-elem` 仍有編譯期錯（多為 `15w45dqk` 或 `bug #85` `NoVal`）。**這些是工具鏈／語料跟進問題，不是 M4-e 降級本身的回歸**；本輪只記錄、未修。

**⑤ 本輪更正清單**：檔頭定位、§4.1.1 標題＋警示＋表頭＋as-built 校正、§6 M4 列、§6.5 M4-e 條、§11.2 B4、文末 2026-11-06 快照標記為歷史並補 2026-11-12 快照；**第二輪**再補 §5.3.4.bh 歷史警示、§6.5 三條 M4-c 摘要的過期標記、§11.2 B8 理由校正，並**新增 B28 記帳**（`%str-long` 24B→16B 當日未同步，**已於 ⑥ 清償**）。**凡 2026-10-09（`HEAD = 4feaaf70`）的行號／計數一律保留為歷史證據**；§11.2 既有基線表 B1–B27 原文亦保留（其 `:2148` 一類行號同屬歷史座標），只在 B8 尾與表末 B28 追加校正；B28 於 ⑥ 由「未同步」改記為「已清償」。**以上①–⑤兩輪均為 doc-only，未動 `compiler/`；⑥ 與 ⑦ 才是後續兩輪實作輪次。**

> ⑥–⑯（2026-11-12 ~ 2026-11-15）的 11 節歷史追記已原樣遷至 [`nolang-selfhost-history.md` §二](nolang-selfhost-history.md)，本文自 ⑰ 起保留連續追記，訖於文末 **§171（`return <value>` 禁止語意：RETURN 臂補 `isReturnTerminator` 檢查（跳 COMMENT 後非 {NEWLINE, EOF, RBRACE, SEMICOLON} 即報 `tfwxqucs`）；FIXED 11／REGRESSED 0——rv1–rv11 全數 DIFF→SAME，標準矩陣持平，self-parse 逐位元相同、L2／L1 PASS、smoke 逐字相同；殘留 p7／p8 泛用 `?=` 降糖與 ReturnStatement 註解 Doc 落差）**；**§170（前綴運算元起首陳述家族：`?`=NilLiteral／`!` standalone=BooleanLiteral{false}／`!!`=true 三臂新增；SUB／NOT／TILDE 前綴 Right 缺席改 0 佔位，消除裸 `-`／`~`／`!` 的 SIGSEGV rc=139；FIXED 0／REGRESSED 0，新增家族探針 SAME 10/10、放大對拍 21/24 SAME，self-parse 逐位元相同、L2／L1 PASS、smoke 逐字相同；殘留 p7／p8 降糖與 `return`-with-value 語意）**；**§169（`parseExpressionStatement` 的 nil 包裹語意：`parseExpression` 回 nil 仍回傳 `ExpressionStatement{Expression:nil}`，唯起首 RBRACE 例外（鏡像 Go stmt.go:2158-2163／514-515）；FIXED 2／REGRESSED 0——q1／d10 收官，self-parse 逐位元相同、L2／L1 PASS、smoke 逐字相同；殘留 p7／p8 降糖）**；**§168（`ps-bm-scan` 的字面量起首判定：tok1∈{INT, FLOAT, STRING, CHAR, REGEX, TRUE, FALSE} ⇒ blockMatch（鏡像 Go `classifyBlockAtCurrent`，parser.go:834-835）；FIXED 1／REGRESSED 0——z1 的 `{` 裸 match 誤判收官，self-parse 逐位元相同、L2／L1 PASS、smoke 逐字相同；殘留 q1 body nil、p7／p8／d10 降糖）**；**§167（`nil` 主詞後的解析延續語意：後綴 `[...]` 缺少閉合不消費、中綴缺右運算元補 `venvcq6s`、三元缺冒號補 `oswu0as1` 回 nil、函式尾補 `tlwmf1le`；FIXED 4／REGRESSED 0——g4／g5／s5／v5 全數 DIFF→SAME，self-parse 逐位元相同、L2／L1 PASS、smoke 逐字相同；殘留 z1 裸 match、q1 body nil、p7／p8／d10 降糖）**；**§166（`expr-prec` default 臂消費語意：二元運算子起首報 `m0db1nfx` 後消費一格並裸 return，終止符亦同（EOF 不前進）；grouped rparen／let nil／call-arg 三處診斷改用 `5qjs01mp`／`3ei0a0o0`／`j1onng8y`＋`ps-tok-str-go`；探針 FIXED 47／REGRESSED 0——r1–r3／s8／t·v·w·z·q 族與 fl4／fl10／e1／e4／g1／g2 全數 DIFF→SAME，self-parse census 0、L2 SAME 364／DIFF 0、L1 PASS、smoke 逐字相同；殘留 z1 的 `{` 裸 match 誤判、g4／g5／s5／v5 follow-on 與 q1 body nil）。**；**§165（`?=` option-result 語意檢：Identifier-LHS 與 Target 形兩處解析點補 `l86f91me`（條件 `p.cur-res == '' && p.bm-body == 0`），`ps-parse-brace-stmt` 推測性裸 match 失敗時截回期間診斷（鏡像 Go `parseBlockMatchTail` 的 `diagMark`）；p1–p6／p9／p12 FIXED 7／REGRESSED 0，抑制探針 b4／b5／c1／c2／d4／f1–f4 全數 SAME，self-parse census 0、L2 SAME 364／DIFF 0、L1 PASS、smoke 逐字相同；殘留 p7／p8 的 d9 落差與 q1／r1 族／fl10／e1／e4 既有殘差）。**；**§164（grouped-`{` 與 let-alias 收斂：`ps-fn-alias-inner-ok` 由黑名單改寫為 lookahead 狀態機（`ps-ft-scan-brackets`／`ps-ft-ptype`／`ps-ft-entry`／`ps-ft-list`，不消費 token；entry 間只容 COMMA／RPAREN）＋`ps-parse-ftype-param` DOT 分支（限定型別名）＋`ps-struct-base-ok`（後綴 `{` 基底須為 Identifier／DotExpression）＋`ps-is-binary-op`（expr-prec default 臂補 `m0db1nfx`）；探針 FIXED 19／REGRESSED 0（fl4／fl6／fl10／e1／e4、q2–q5／q7、r1–r3／r5、s5–s8、u1 全數 DIFF→SAME），self-parse census 0、L2 SAME 364／DIFF 0 持平、L1 PASS、smoke 逐字相同；殘留 q1 既存 body nil 語句、r1 族 follow-on 級聯、fl10／e1／e4 的 `E_GENERAL`／token 名）。**；**§163（賦值 RHS co 補檢收官：`ps-reject-co-value` 僅針對 LetStatement 直接 value，CO 節點 s0 記 co token 定位；n2–n4／p1／p6–p9／p14 FIXED 9／REGRESSED 0，stderr 逐字相同，self-parse census 0、L2 SAME 364／DIFF 0 持平）。**；**§162（表達式位函式字面量收官：`ps-is-func-lit` lookahead＋`ps-parse-fl-param` 型別窄式＋`ps-parse-fn-literal`（參數圈、body 期 awaitGroupDepth 歸零、`K-FUNCTION-LITERAL` 的 [參數…, Body] kid 序列），接入 `ps-parse-expr-prec` LPAREN 臂；新增 `ps-tok-str-go` 以 Go `TokenType.String()` 裝飾名渲染新診斷。`fl1` FIXED（ctl dump 逐位元相同），fl2–fl13／g1–g5 新探針 SAME、stderr 首條逐字相同；既存 grouped-`{`／let-alias 缺口（fl4／fl6／fl10／e1／e4）與 d6 不變。self-parse census 0、L2 SAME 364／DIFF 0 持平）。**；**§161（`co` 語法檢查收官：`awy-depth` 深度狀態機＋三條檢查＋`ast` 診斷閘門——`psst` 增 `awy-depth`（awy 組 inc/dec、函式／方法／co 閉包體歸零），CO 臂依 Go `expr.go:330-400` 落 c0grp1aa／c0nostmt／c0notcal（`ps-at-stmt-start` 鏡像 `expr.go:87-107`、`ps-error-at` 支援解析後回定位）；`drv.cmd-ast` 改為有 ps 錯誤即印 `Parse error:` 至 stderr、不印 AST、rc=1（對齊 `main.go:4608-4613`）；c1–c7／m8／b1–b6 全 SAME、stderr 逐字相同，self-parse census 0、L2 SAME 364／DIFF 0 持平）。**；**§160（statement 分派缺口收官：`match tk { … }` 棄用語法＋`expr { arms }` 裸 match 後綴——`ps-parse-stmt` 巨型 IDENT/MATCH 臂新增 MATCH+IDENT 跳過分支（Go `stmt.go:82-84`）、`ps-parse-expr-prec` 後綴循環 struct 臂後新增裸 `{` match 臂（守衛 `!for-cond`＋K-IDENTIFIER 主体＋`ps-bm-block-shape==1`，成功記 b9cf2s8p、失敗還原）；cm1／cm1m／v1–v5 DIFF→SAME，arm Doc 與 warnings 計數一併對齊，self-parse census 0、L2 SAME 364／DIFF 0 持平）。**；**§159（L2 殘留第二十三刀：`ps-preserve-wrap-stmt` 包裝閘門改用 `classifyBlockAtCurrent` 鏡像——`IDENT LPAREN` 起首臂不再誤包人工 `BlockStatement`、census 350→0，self-parse 收官）。**；**§158（L2 殘留第二十二刀：`co { ... }` 閉包解析——CO 臂不再把 `{` 交给 expr-prec 而建出 StructLiteral，改以 `BlockStatement → FunctionLiteral → CoExpression` 構造（Go `expr.go:361-379`）；coro-basic SIGSEGV rc 139→0、census 645→0，DIFF 1→0）。**；**§157（L2 殘留第二十一刀：`setDoc` 白名單不含 `ChanSendStatement`——行前 Doc 不得掛到 `ch <- v`（`parser.go:1628-1699`）；`ast.set-doc` 按 kind 遮蔽，join-parked 1→0，census 646→645，DIFF 2→1）。**；**§156（L2 殘留第二十刀：op-overload 回傳型 `?` 剝離退場——`src/std/bigint.no` 五處不剝 `?`（Go `type.go:302-443`／`decl.go:1889-1898`）；arm body 直接雙層包裝的註釋死碼——`ps-direct-double` 忽略 COMMENT（Go `buffer.go:49-63` look 跳註釋，`match.go:454-472` seenComment 為死碼）；裸 chan 合成子樹 kid0 靜態基址交錯——先建 Value 子樹再建 LetStatement 並連續 `kid-add`；FIXED bigint／net-url／chan，census 3,980→646）。**；**§155（L2 殘留第十九刀：`_, qm = qS.div-mod(two)` 之底線多重指派 （MultiAssignStatement targets:2）＋ `ps-arm-blk-match` 對 `.ident(` 一概排除使內層裸 match 退化成 standalone-if；FIXED str/txt/noml，census 10,715→3,980）。**；**§154（L2 殘留第十八刀：巢狀切片推斷——`ps-mk-infer-slice-node` 遞迴 `[]X`＋臂綁定接收者守衛 `ps-ab-has`（隱式 `it` 亦登 `p.ab-n`）；SAME 354→356／DIFF 10→8（yaml／index-compare 轉 SAME、0 regressed）／diff-line 13,133→10,715／L1 PASS 364/364／FIXED 2）**；**§153（L2 殘留第十七刀：推斷型標註兩方向——臂綁定不外溢＋嵌套欄位接收者 `ps-resolve-recv-ty`；SAME 352→354／DIFF 12→10（dom／json 轉 SAME、0 regressed）／diff-line 22,088→13,133／L1 PASS 364/364／FIXED 2）**；**§152（L2 殘留第十六刀：`ps-d9-zero` 群結構——純量臂末端補 `return`，避免跨 if-group 被默認臂覆寫；SAME 349→352／DIFF 15→12（http3／quic／multipart 轉 SAME、0 regressed）／diff-line 22,118→22,088／L1 PASS 364/364／FIXED 3）**；**§151（L2 殘留第十五刀：Index 目標 `?=` 的 option-match 降糖——D9 `__idx_*`／`__match_subj_*` 合成變數與變種 A/B，`psst` 增 `cur-res`／`bm-body`／`d9-tok`、新增 `ps-d9-*` helper 群並修 `ps-bm-tail-p` 漏算 `HASH-LBRACE`；SAME 346→349／DIFF 18→15（heap／pool／toml 轉 SAME、0 regressed）／diff-line 29,766→22,118／L1 PASS 364/364／FIXED 3）**；**§150（L2 殘留第十四刀：BlockStatement 外包裝——`awy {}` 陳述臂＋`preserveInnerBlock` 直接雙層 `{ {` 包裝，`psst` 增 `preserve-inner`／`ps-direct-double`／`ps-preserve-wrap-stmt` 並接入 AWY 頂層臂與兩處 arm-body；SAME 322→346／DIFF 42→18（24 檔轉 SAME、0 regressed；主體形 `p: {…}` 不套用 preserve）／diff-line 42,797→29,766／L1 PASS 364/364／FIXED 2）**；**§149（L2 殘留第十三刀：`chan[T]` 通道型別與通道語句——`ps-parse-type` CHAN 臂＋`ps-var-is-chan`／`ps-parse-chan-send`／`ps-chan-loop-body`／`ps-parse-chan-recv-sugar`，並補 bare range-for 臂的 `handled == 0` 守衛；SAME 322→322／DIFF 42→42（名單不變）／diff-line 44,477→42,797／FIXED 0）**；**§148（L2 殘留第十二刀：接收者查表鍵 `[K]V`→`hashmap-K-V` 換算——新增 `ps-receiver-lookup-type`／`ps-san-llvm-type-name`，修 SUT 對切片／陣列接收者方法呼叫的多推（`byte.no` `buf.to-str()` 誤推 `?str`）；SAME 321→322／DIFF 43→42／diff-line 44,592→44,477／FIXED 1）**；**§147（L2 殘留第十一刀：純量十六進位推斷的 0xFF 上限——修「所有 hex⇒byte」誤植為 `ps-hex-fits-byte`；SAME 318→321／DIFF 46→43／diff-line 44,608→44,592／FIXED 3）**；**§146（L2 殘留第十刀：`@` 匯出陳述——補上缺失的 `tok.AT` 語句臂，`ps-parse-export`＋`ps-path-ident`；SAME 317→318／DIFF 47→46／diff-line 44,618→44,608／FIXED 1）**；**§145（L2 殘留第九刀：`MatchArm.multiOption`——`nil || err` 複合 option 型樣，helper＋两處接入、aux 12→13；SAME 303→317／DIFF 61→47／diff-line 64,287→44,618／FIXED 14；新增 Residual ㉓㉔）**；**§144（L2 殘留第八刀：`UnwrapAssignStatement` dot／index 目標 `?=`——`ps-parse-expr-prec` 賦值尾支擴充 QUESTION-ASSIGN、`ps-parse-expr-stmt` 頂層 UAS 裸回傳；L2 SAME 258→303／DIFF 106→61、diff-line 188,071→64,287、UAS 3,259 vs 2,392→3,291、L1 PASS 364/364；新增 Residual ㉒）**；**§143（L2 殘留第七刀：`valueCtx` 值語境傳播——`ps-parse-expr-prec` 的 AssignExpression 分支對右值補 `val-ctx=1`（對齊 Go `parseAssignValueExpr`）；L2 SAME 250→258／DIFF 114→106、`valueCtx` 計數 3,025→3,547／檔級差 58→1；V 結案）**；**§142（L2 殘留第六刀：`ix.at-i` 解包語意 × `ps-ht-put` 重哈希——`ps.no` 兩處移除多餘 option match（`cv = ix.at-i(old-v, hi)`）；L2 SAME 242→250／DIFF 122→114（+8／−8、0 新增失敗）、8 檔翻正、L1 PASS 364/364；LetStatement 型別標記結案）**；**§141（L2 殘留第五刀：`BlockMatchStatement` 外包裝——`ps-parse-brace-stmt` 的 `}: { arms }` tail hook（`bm-seq` 計數、失敗還原）；全語料 `__bm_N` 序列 1,976 個零差異、L2 SAME 212→242／DIFF 152→122（+30／−30）、L1 PASS 364/364；BlockMatch 結案）**；**§140（L2 殘留第四刀：`IntegerLiteral.raw` 的 buildType 路徑落差——`psst.str-type` 旗標把參數／回傳值／函式型別參數／四處克隆回傳值推論的 `[N]T` 尺寸 raw 清空；raw-only 近似對 268→0（36 檔）、L2 SAME 210→212／DIFF 154→152、L1 PASS 364/364；raw 結案）**；**§139（L2 殘留第三刀：ModuleDoc 無點錨點抽取＋新 op `OP-MODULEDOC`；L2 SAME 184→210／DIFF 180→154、119 檔 ModuleDoc 缺口歸零；M 結案）**；**§138（L2 殘留第二刀：註解附著目標對齊 Go `annotation.go:256-262`；AnnotationStatement 總數 288→73、46 檔多產歸零；A 結案）**；**§137（L2 漂移根因全量盤點；dump 層 `bindingVariant` 'nil'→'' 使 L2 SAME 138→184／DIFF 226→180，L1 仍 PASS；殘留 M/A/V/raw 等登錄，新增 Residual ㉑）**；**§136（非自檢全 level 真差分；L1 PASS、L0/L2/L3/L4 FAIL）**；**§135（重建 L1 oracle；全 level --self-test 首見 RESULT: PASS）**；**§134（全 level `--self-test` 首見單輪收尾：L0 PASS 18/18、L2 PASS 364/364（71/71 節點型別、0 unknown）、L3 PASS 364/364（[G5] 穩定）、L4 PASS SAME=242／UNSTABLE=2／DIFF=0；L1 UNAVAILABLE 因 `/tmp/notok/notok` dumper 已隨環境消失；無 FAIL、未被 [G6] 作廢，`SELF-TEST OK`／`RESULT: INCOMPLETE`。※ 校正 §133「residual ③ 未通關」措辭）**；**此前為 §133（Residual ⑪ 修補：`scripts/mir_golden.sh` 的 UNSTABLE 預設名單補入 `number*.no`、每檔附理由／tracker 並收緊留用四條件；子集負控制證明 DIVERGE 確由 2 歸 0。另以單列外科編輯把 v0.4.39 新增語料 `enum-index-nested-arm.no` 補進 golden；終態 244 列、SAME=239／DIVERGE=0／UNSTABLE=2／NEW=0，L4 `--self-test` 仍 PASS——**⑪ 結案**）**；**此前為 §132（Residual ⑲ 審計與結案：以乾淨 v0.4.38（`50b900c6`）二進位複現三列舊值——`enum-annotation` rc=1／`786792cb855d…`、`json-nested-match` `455bb8db2729…`（`some(value)`）、`json-parse-option` `fe99005eaaec…`（`some(Alice)`），確認為 v0.4.39 的修复而非回归；套用 stage 重擷後全語料 L4 PASS（SAME=241／UNSTABLE=2／DIFF=0、rc=0）——**⑲ 結案**）**；**此前為 §131（Residual ⑮ 修補：`scripts/selfhost_diff.sh` 的 L4 新增 `L4_UNSTABLE`（預設 `tests/number.no tests/number-3.no`），命中且不符者記 UNSTABLE 而非 DIFF，PASS 改判 `DIFF==0`；重擷 `vec-insert-capacity.no` 的 stale golden 列（舊值恰為刪去第 5 子測試行的輸出 sha256）。三檔小驗證（vec PASS／number PASS+UNSTABLE=2／負控制 FAIL rc=3）後跑全語料：**SAME=238／UNSTABLE=2／DIFF=3、rc=3**，三个穩定漂移經**乾淨 HEAD 二進位**複現 ⇒ 屬外部 v0.4.39，登記 **⑲**——**⑮ 結案**）**；**此前為 §130（Residual ⑭ 工具端修補：`scripts/selfhost_diff.sh` 給 L0 獨立預設逾時 `L0_TMO=900`，四組法律關係實測（預設 900/60；`--timeout 30`→30/30；`L0_TMO=7`→7/60；`L0_TMO=5 --timeout 30`→5/30）；`L0_TMO=1 --limit 20` 得 rc=3 且 `[G1]` 作廢本輪（接管生效證明）、預設 `--limit 1` PASS 10.8s、`--levels L2 --limit 5` PASS、`bash -n` OK——**⑭ 結案**）**；**此前為 §129（Residual ⑤ 工具端封口複驗＋`hir2mir.go` 錨點再稽核：六種 `--levels` 輸入——`L5`／`L9`／空字串／`L0,L5`／`L0,,L1`／小寫 `l0`——全部 rc=2 且零差分即退出；`--self-test --levels L0 --timeout 900` **PASS**（`files=18 ctl_ok=18 sut_ok=18 SAME=18 DIFF=0`、`h2m-test` 1437/1437，耗時 33 分 20 秒，未觸發 [G6]）；⚠️ 同批語料在預設 `--timeout 60` 下 `ctl_ok` 僅 13，⑭ 仍開。另以 ※ 校正 §113／§127 的現行座標（`:3817-3825`→`:3826-3835`、`:8436`→`:8454`、`:8686`→`:8757`、`:9967`→`:10038`、`:16662`→`:16734`、`:16740`→`:16818`、`:16720-16731`→`:16767`），漂移量同檔內不一致（`+9`／`+18`／`+71~+78`））**；**此前為 §128（Residual **⑱ 巢狀形式**＋**⑰** 一併收口：`dotRootName`／`dropConstAggRootOf` 走穿 dot／index 鏈 ⇒ `o.p.y = v` 由 3→10；`scanReassignedNames` 補上 `KDot` ⇒ `opt-k`／`opt-n` 由 3,3,3,3,3 回 3,4,5,6,7、`opt-e` 由 4 再正為 8（§127 的「4」為中間值）；⚠️ L4 golden 漂移面再擴大且未重生）**；**此前為 §127（Residual ⑱ **直接形式**修補：`src/mir/hir2mir.go` 的 `KDot` 賦值補上 `dropConstAgg` ⇒ `opt-v` 由 3→10、`opt-e` 3→4、端到端 `tmp/pending-e2e.no` 3→8；⚠️ **巢狀形式 `o.p.y = v` 仍未覆蓋**（`pending-e2e3.no` 得 3，應 10）；Go 測試與 `compiler/tests` 18/18 全過；**L4 golden 必然漂移且未重生**）**；**此前為 §126（把 ④ 與 ⑤ 一次做掉：`h2m-slot-decl` 守衛回歸是 `h2m-test` 42 FAIL 的真根因——修後 **1437/1437 全綠**；`s162 TY-VECSTRUCT .len()` 同批修；`selfhost_diff.sh` 對未實作 level 啟動即報錯；⚠️ §110 的 option 化算術歸因作廢並加 ※ 校正）**；**此前為 §125（外部把工作樹一次提交 v0.4.39／v0.4.40：HEAD 推進至 `fcef36ef`、工作樹轉 clean，第二十九輪稍早量得的回歸已隨修法消失）**；**此前為 §124（Residual ⑨ 已於未提交工作樹修補：平行會話採納 §109 的 `absent` 分支，全組探針由紅轉綠——另記**其時**未追蹤的回歸檔 `tests/enum-index-nested-arm.no` 與錨點再位移；⚠️ 該檔今已隨 `22c47a66` 入檔、「未提交」前提亦已被 §125 翻轉）**；**此前為 §123（錨點稽核（續）：§103／§113／§117 的引用各自位移，§117 的數字不對應 HEAD）**；**此前為 §122（行號錨點漂移稽核：未提交的 Go 改動使 §109／§114 引用整批位移，另記數處相對 HEAD 即已陳舊的引用）**；**此前為 §121（Residual ⑤ 更正：`L5` 未被 harness 實作——`--levels L5` 靜默假通過）**；**此前為 §120（Residual ⑮ 拆開量：位址列印 vs 穩定不符）**；**此前為 §119（Residual ⑭ 定量收尾：L0 重型 unit-test 在預設 `--timeout 60` 下的 ctl_ok 落差）**；**此前為 §118（Residual ⑫ 結案＋L4 凍結重跑）**；**此前為 §117（Residual ⑨ 因果鏈收尾：checker localScope vs MIR 函式全域）**；**此前為 §116（二進位第六度重建後的一致性重驗）**；**此前為 §115（Residual ⑰ 與 ⑱ 同根：臂內寫回不生效的真相是 comptime 折疊）**；**此前為 §114（Residual ⑯ 改判：arm／迴圈體內新宣告的名字是函式範圍，非缺陷）**；**此前為 §113（Residual ⑱ 改判：comptime 把字面量 struct 的欄位摺成初始值）**；**此前為 §112（一致性校訂：Residuals 範圍宣告誤植與 residuals 序號的命名空間）**；**此前為 §111（Residual ⑰ 收斂：match 臂內對 struct 欄位賦值時跨迭代寫回不生效）**；**此前為 §110（Residual ④ 重判：`h2m-test` 42 FAIL 為內嵌測例字串未隨 option 化算術漂移更新）**；**此前為 §109（Residual ⑨ 缺陷位置結案：`armScoped` 缺 absent 分支，`hir2mir.go:4162-4164`）**；**此前為 §108（Residual ⑨ 根因結案：match arm 繫結的作用域洩漏——更名實驗＋13 行最小重現，並更正 §106／§107 假說）**；**此前為 §107（Residual ⑨ 的 IR 級定位：MIR dump 顯示 `print(h.x)` 側的 `move dst=0 args=[30 23]`）**；**此前為 §106（`enum-annotation` 回歸歸因收窄：確定性極小重現＋邊界反例＋型別碼／鋪槽碰撞假說）**；**此前為 §105（現行 HEAD 五級門重整跑 L0／L2／L3／L4＋harness timeout 假陰性＋自檢對非確定語料的假陰性）**；**此前為 §104（v0.4.38／`50b900c6` 現況複驗：兩處修法已隨外部提交落地＋L0 重掃 17 綠／1 紅＋普查基線與引號殼漂移）**；**此前為 §103（s175＋工具鏈漂移適配 v0.4.34→v0.4.37＋`sb.init` ERROR 歸因結案／乾淨重建＋乾淨人口普查重跑／`ck-test` 修法驗證＋兩處修法落盤、L0 轉 17 綠／1 紅＋五級差分門 L0–L4 重跑／harness glob 與 stdin 口徑修正＋以權威 `pkg-ll-cov` 通道把 `h2m-test` 42 FAIL 定位至「結構體值 × 控制流（mem=1）」型別碼／鋪槽失配族＋L4 golden 重生成並套用）**；**2026-11-27 §125 後驗證輪校正（未更動倉庫狀態；僅本文檔）：核驗並局部校正——v0.4.39 測試檔口徑改為「15 支新增、9 支修改」（合計 24 支）、⑤ 於 `fcef36ef` 再複驗（`tmp/s126-l5`）、§124 回歸語料 mtime 校正、HISTORY 條目與套件數 26／語料 364 複驗**；**2026-11-27 第二十九輪校正：補至 §125**；**2026-11-27 第二十八輪校正：補至 §124**；**2026-11-27 第二十七輪校正：補至 §123**；**2026-11-27 第二十六輪校正：補至 §122**；**2026-11-27 第二十五輪校正：補至 §121**；**2026-11-27 第二十四輪校正：補至 §120**；**2026-11-27 第二十三輪校正：補至 §119**；**2026-11-27 第二十二輪校正：補至 §118**；**2026-11-27 第二十一輪校正：補至 §117**；**2026-11-27 第二十輪校正：補至 §116**；**2026-11-27 第十九輪校正：補至 §115**；**2026-11-27 第十八輪校正：補至 §114**；**2026-11-27 第十七輪校正：補至 §113**；**2026-11-27 第十六輪校正：補至 §112**；**2026-11-27 第十五輪校正：補至 §111**；**2026-11-27 第十四輪校正：補至 §110**；**2026-11-27 第十三輪校正：補至 §109**；**2026-11-27 第十二輪校正：補至 §108**；**2026-11-27 第十一輪校正：補至 §107**；**2026-11-27 第十輪校正：補至 §106**；**2026-11-27 第九輪校正：補至 §105**；**2026-11-27 第八輪校正：補至 §104**；**2026-11-26 第七輪校正：補至 §103**；**2026-11-26 第六輪校正：補至 §102**；**2026-11-26 第五輪校正：補至 §101**；**2026-11-26 第四輪校正：補至 §100**；**2026-11-26 第三輪校正：補至 §99**；**2026-11-26 第二輪校正：原只列至 §71／s153，補至 §98**；**2026-11-23 校正紀錄保留**：原文作「最新 ㉛ 在文末」，實際上 ㉜–㊿（s114–s133）與 §51–§70（s134–s152）皆已追加於本文，㉛ 之後還有 39 節）。

## 附錄 A：實測證據與可重跑命令

> 以下每一條都在 2026-10-09`HEAD = 4feaaf70``bin/no`（`make no` 產物）上實測**重跑前先 `export PATH`**——Bash 預設**沒有 `go`**，且 `no` 需要 LLVM/clang 在 PATH 上

```bash
export PATH="/opt/homebrew/bin:/opt/homebrew/opt/llvm/bin:/Library/Developer/CommandLineTools/usr/bin:/usr/bin:$PATH"
```


### A.1 規模計數


```bash
# Go 各包 LOC（非測試）
for d in src/*/; do
  l=$(find "$d" -name '*.go' -not -name '*_test.go' -exec cat {} + 2>/dev/null | wc -l)
  printf "%-16s %s\n" "$(basename $d)" "$l"
done
# → lexer 1350 / parser 22313 / checker 22739 / hir 1950 / mir 43177 /
#   build 17964 / builtin 2423 / package 2223 / cmd 4607 / cache 106 / fmt 3109 / lsp 6424 / tools 2690

find src/std -name '*.no' | wc -l                 # 118
find src/std -name '*.no' -exec cat {} + | wc -l  # 75154
find tests -name '*.no' | wc -l                   # 527
wc -l < tests/golden/mir-baseline.tsv             # 488

# 92 個 TokenType
python3 -c "import re;s=open('src/lexer/token.go').read();m=re.search(r'const \((.*?)\n\)',s,re.S);print(len(re.findall(r'^\t([A-Z][A-Z0-9_]*)\b',m.group(1),re.M)))"
# parser 套件所有struct = 96（⚠️ 含 Parser / lowerer / SemanticContext / Diagnostic 等
# 內部機械，**不是** AST 節點數早期版本誤把 96 當成節點數，使 M2 的範圍被高估約 35%）
grep -rhoE '^type [A-Za-z]+ struct' src/parser/*.go | sort -u | wc -l

# 真正的 AST 節點定義全在 ast.go：78 個 struct
grep -cE '^type [A-Za-z]+ struct' src/parser/ast.go
# 其中 71 個實作 Node（Pos+EndPos）：18 Statement + 31 Expression + 9 Type + 13 無 marker
python3 scripts/ast_inventory.py   # 完整清單見 docs/design/nolang-ast-grammar.md
# 67 個 MIR op
awk '/OpInvalid|OpNop/,0' src/mir/mir.go | grep -oE 'Op[A-Z][A-Za-z]+' | sort -u | wc -l
# 37 個 Validate*
grep -rhoE '^func Validate[A-Za-z]+' src/checker/*.go | sort -u | wc -l
# 158 處 #{buildin}
grep -rhoE '#\{buildin\}' src/std/ | wc -l
```

### A.2 編譯耗時（含 clang 鏈接）

```bash
time ./bin/no build -o /tmp/t1 tests/str-test.no   # 706 行 → 4.12s user / 3.97s wall
time ./bin/no build -o /tmp/t2 tests/yaml.no       # 517 行 → 5.67s user / 5.52s wall
```


### A.3 語言能力探針（全部是**可重跑**的最小重現）

```bash
run(){ cat > /tmp/p.no; ./bin/no run /tmp/p.no 2>&1 | head -3; }
```

| #     | 探針                                              | 結果                                                                      |
| ----- | ----------------------------------------------- | ----------------------------------------------------------------------- |
| A3-1  | arena + 遞迴型別 + map + sb                         | ✅ 全部正確                                                                  |
| A3-2  | `f cb = inc` + `f(41)`                          | ❌ `signal: trace/BPT trap`                                              |
| A3-3  | `pick() (r cb) { r = inc }`                     | ❌ `opt-verify: use of undefined value '@r'`                             |
| A3-4  | `twice(f,v){ apply(f, apply(f,v)) }`            | ❌ `opt-verify: use of undefined value '@f'`                             |
| A3-5  | fn 值存入結構體欄位後調用                                  | ❌ `EmitLLVM: unknown callee node.fn`                                    |
| A3-6  | fn 值存入 map 後調用                                  | ❌ MIR 降級失敗                                                              |
| A3-7  | 匿名函式字面量作為引數                                     | ❌ parse error                                                           |
| A3-8  | 區域函式定義 / 閉包捕獲                                   | ❌ `'f' is not defined; call it as 'des.f'`                              |
| A3-9  | `apply(inc, 41)`（最平凡形狀）                         | ✅ `42`                                                                  |
| A3-10 | 區塊級 `#{overflow=wrap}`                          | ❌ 只作用於緊跟的一條敘述                                                           |
| A3-11 | 同目錄另一檔案的函式，無 `#` 導入                             | ❌ `'greet' is not defined`                                              |
| A3-12 | `# /src/util.greet greet`（workspace 根相對）        | ✅ `hi world`                                                            |
| A3-13 | 結構體名 `h`（單字元）                                   | ❌ `EmitLLVM: unsupported value type %h`（24 個單字元名全數失敗；`hh` / `holder` ✅） |
| A3-14 | `[str]i64` 的 `get` 缺失鍵                          | 回 `nil`（`?V`），**不是** 0                                                  |
| A3-15 | option match 只寫 `ok` / `nil`                    | ❌ `option match must handle all branches: err, nil, ok (missing: err)`  |
| A3-16 | `sb`（`[]byte` 構建器）+ `intern`（`[str]i64` 駐留）完整樣板 | ✅ `hello world` / `11` / `1`                                            |


### A.4 已知的觀測陷阱（**寫進 harness 的註釋**）

| 陷阱                              | 表現                                                                     |
| ------------------------------- | ---------------------------------------------------------------------- |
| `no build FILE -o OUT`（flag 在後） | **靜默不產出，rc 仍 0**                                                       |
| `no vet` 輸出                     | 逐次不同（HINT 歸屬漂移），排序無法修正                                                 |
| `make no` vs 裸 `go build`       | `main.version` 不同 ⇒ **每檔一行** `compiler version mismatch` ⇒ 100% 假 DIFF |
| `no ast`                        | **不打印註解**                                                              |
| MIR dump                        | `drop` 順序非確定（Go map 迭代）⇒ **永不 hash dump**                              |
| `/usr/bin/time -l`              | macOS 的 RSS 數字在**前面**（`awk '{print $1}'`；`$NF` 會得到字串 `"size"`）         |
| `no run` 的 RSS                  | 量到的是**編譯器**（~170 MB），不是程式；必須 `no build -o` 後量二進制                       |
| `grep`                          | 本環境是 ripgrep：BRE `\|` **靜默回空**，必須 `grep -E 'a\|b'`                     |
| zsh                             | **不 word-split 未加引號的變數**；`rm -f a b c *.nomatch` 整條命令**不執行**           |
| `;`                             | 是**行註解**，不是敘述分隔符（`x=1; print(x)` 只執行 `x=1`）                            |

---

## 附錄 C：與其他設計文檔的關係

| 文檔                                                  | 關係                                                                                                           |
| --------------------------------------------------- | ------------------------------------------------------------------------------------------------------------ |
| `docs/design/nolang-native-backend.md`（nocg / nold） | **互補**它解決去掉 LLVM 工具鏈依賴；本方案解決去掉 Go 實作依賴兩者可以疊加：`noc` + `nocg/nold` = 完全不依賴外部工具鏈但**不要同時做**——先自舉，再 native |
| `docs/design/tagged-enum-payload-ownership.md`      | `noc` 的 M4/M7 必須完整理解它；RC 策略（§5.6）是它的**簡化替代**，M7 收斂時要對齊                                                       |
| `NOLANG-OWNERSHIP-MODEL.md`（repo 根）                 | 所有權模型的權威描述；§5.6 的 RC 規則直接引用其中的 P4/P5                                                                         |
| `docs/docs/lang/*.md`                               | SHS 的語言規則來源                                                                                                  |

---

|  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |  |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
**進度快照（2026-11-06，歷史；最新見下方 2026-11-12 as-built 快照，2026-11-23 收口快照見附錄 C／§71）**：M0M1M2 已完成（L2 全語料 655/655 SAME0 回歸；M1 L1 675/675 SAME）；M3 已連續落地 M3-a 骨架（`drv.cmd-vet`＋`diag.no`）→ M3-b stdsig 表遷移（`ck-sig.no`）→ M3-c 首族（語法錯誤收集器）→ 缺口② NEWLINE 坐標族 → 正語義首件 `ck.no`（`'X' is not defined`，全語料 668 檔 ck 誤報 13→0parser 族仍 0），見 §5.3.4.am–.as 與 §6.4**M4 已啟動**：M4-a 骨架落地（`cg-runtime.no`/`cg-rc.no` prelude 逐位元組照抄＋`check-rc-balance`，16/16`opt` verify rc=0）＋M4-b 骨架落地（`mir.no`＋`cg.no` 的 `cg-emit-func` 發 CONST/ADD/SUB/MUL/CALL/ALLOC/STORE/LOAD/RET，13/13端到端 `let-add` IR 經 clang 執行 exit 6）＋M4-c 控制流/循環（多基本塊＋`BR/CONDBR/CMPLT`＋回邊，`lt10(5)+lt10(15)` 執行 exit 3`sum4()` 執行 exit 6）＋M4-c 字符串（首个非 i64 型別 `%str-long`：`@.s<k>` 全局字面量前置 pass＋三步 `insertvalue`＋`extractvalue` 取 len，`slen()` 執行 exit 3）＋M4-c 字符串拼接（首个 RC 消費者：`@str_concat` 13 行逐字照抄＋`prelude-full` 唯裝配點，`cat()` 輸出 `abcd`exit 4；`cg-test` **41/41**`cg-runtime-test` **21/21**）＋M4-c 多參調用（`OP-CALL` 的 `bs` 從佔位改為**參數個數**，破壞性語義變更，`add2(3,4)` 執行 exit 7）＋M4-c `%str-long` 跨基本塊（`SALLOC/SSTORE/SLOAD`，第三個槽命名空間 `%ss<id>`；`pick(0)`→exit 2`pick(1)`→exit 6）＋M4-c `vec`（`%vec = { i64, i64, i64 }` + 4 個 helper，第四個值命名空間 `%vc<id>`；十次 push 強制擴容 0→4→8→16 求和 ⇒ exit 45ASan 無報告）＋M4-c **帶型別簽名**（`cg-emit-cfg-t` + `TY-I64/STR/VEC`；`mix(n i64, s str)` ⇒ `%v1`+`%sv2` 交錯；`mix`+`sident`+`mk` ⇒ exit 14）＋M4-c **帶型別 CALL**（值型別表 `vty` 按值 id 索引 + `cty` 按指令索引；`caller2` 函式內發 `call i64 @mix(i64 %v1, %str-long %sv2)`）＋M4-c **`option`**（`%option = { i64, [3 x i64] }`，第五個值命名空間 `%op<id>`；`OPTNONE/OPTSOME/OPTTAG/OPTISOK/OPTGET`，`pick(n)=n<10?some(n):none` + `g(n)=isok+payload` ⇒ exit 8；`cg-test` **78/78**`cg-runtime-test` **33/33**），見 §5.3.4.at–.be 與 §6.5**M4-c 已續推至 s54**（§5.3.4.bf–.ci）：retain/release 原語＋`STRCAT` 實參為變數的 RC 週期→option 的 `str` 載荷內聯讀寫（24B slot，免裝箱）→**struct 全家族**（構造＋讀欄位／`STRUCT-SET` 寫欄位／跨塊槽三件套／多結構體型別碼編 id＋`sfc` 描述符／`sft` 欄位型別拼接表／`STRUCT-RETAIN`·`STRUCT-RELEASE` 欄位掩碼 RC 原語／形參·返回值·嵌套欄位作一等值＋字面量全局唯一化 `@.s.<函式名>.<k>`）→**ALU 家族**（s35，12 個 `i64` 有符號標量 op：`AND/OR/XOR/SHL/SHR(ashr)/DIV(sdiv)/MOD(srem)` + `CMPEQ/NE/LE/GT/GE`(icmp+zext)，`cg-test` **146→160/160**`cg-runtime-test` **37/37**端到端 `probe-s35.no` djb2 鏈 exit 161）→**無符號 ALU 家族 + `TY-U64` 型別碼**（s36，7 個無符號 op：`SHRU(lshr)/DIVU(udiv)/MODU(urem)` + `CMPLTU/LEU/GTU/GEU`(icmp ult/ule/ugt/uge + zext)；`TY-U64=4` 與 `TY-I64` 同 LLVM 型別/命名空間（`i64`/`%v`），符號性只活在 op 助記符⇒型別碼與發射臂同代次成對落地，避開 §11 B7存在但無人發射空洞；補齊 s35 §5.3.4.bo 明文預留的兩洞，`cg-test` **160→176/176**（`test-alu-unsigned` +16）`cg-runtime-test` **37/37**零回歸端到端 `probe-s36.no` 無符號取值鏈 196 行 IR `opt` rc=0 + `clang -O2` **exit 18**（反向探針：CMPLTU 誤發 slt ⇒ exit 19，證明 e2e 對 ult-vs-slt 有鑑別力））→**`f64` 算術家族 + `TY-F64` 型別碼**（s37，按型別分派不新增 op：`OP-ADD/SUB/MUL/DIV/MOD` 依 `vty[d]==TY-F64` 發 `fadd/fsub/fmul/fdiv/frem double`，比較依 `vty[x]==TY-F64` 發 `fcmp oeq/une/olt/ole/ogt/oge`（`!=` 用 `une`）；`TY-F64=5` 是真独立 LLVM 型別 `double` + 独立值命名空間 `%fd`（不同 s36 的 u64 復用 %v）；安全讀 `cg-vty-at` 修掉 s37 引入的越界段錯誤；補齊 §5.3.4.bo 預留的浮點洞，`cg-test` **176→197/197**（`test-alu-f64` +21）`cg-runtime-test` **37/37**零回歸端到端 `probe-s37.no` 198 行 IR `opt` rc=0 + `clang -O2` **exit 5**（反向探針：型別誤映射 opt rc=1，oge 誤發 ogt exit 4））→**整數除零 select 護欄的 `noc`↔Go 保真對齊**（s38，codegen 層把 s35/s36 直發的裸 `sdiv/srem/udiv/urem` 裹上與 Go `emitArith` 同形的 select 護欄：新增 `cg-div-guard` helper，判零 `%dz.<k>` + 有符號 `(MIN,-1)` 合成 + 安全除數 `%ds.<k>` + 結果定義化 `%v<d>=select zeroDiv,0,raw`；無符號只判零不偵 MIN；`fdiv/frem` 不動；`cg-test` **197→211/211**（護欄斷言 +14）`cg-runtime-test` **37/37** 零回歸，端到端 `probe-s38.no` 除零取值鏈 `opt` rc=0 + `clang -O2` **exit 2**（反向探針裸 `sdiv 10,0` arm64 poison 得 exit 1），僅收 §11 B14 的 codegen 半項，option 語義降級與 `divZeroReport` stderr 留作後續）→**整數除零 `divZeroReport` stderr 報告**（s39，收 §11 B14 的 codegen 層最後一塊：`cg-div-guard` 結果定義化後追發 `call void @__nolang_div_zero_report(i1 %dz.<k>)`（用 zeroDiv 非 badDiv），prelude 補 `@write` declare + `@nolang_msg_div_zero`（85B，單引號 + 雙反斜杠保 `\XX` 逐字）+ `__nolang_div_zero_report` helper；`cg-test` **211→215/215**（report 斷言 +4）`cg-runtime-test` **37→41/41**（prelude 三新符號 +4），端到端復用 `probe-s38.no` `opt` rc=0 + `clang -O2` **exit 2** + stderr 恰見診斷 3 次（僅 3 個除零站，非零除數站跳過））→**option 的 `vec` 載荷內聯讀寫（`?[]i64`，§11 B8 免裝箱半項）**（s40，`%vec = {i64,i64,i64}` 三字段全 i64，與 `[3 x i64]` 槽 1:1，新增 `OP-OPTMKVEC`/`OP-OPTGETVEC` 逐字段 extract/insertvalue，連 ptrtoint 都不需（比 s28 str 载荷更簡單）；`cg-test` **215→222/222**（vec 载荷斷言 +7）`cg-runtime-test` **41/41** 零回歸端到端 `probe-s40.no` `?[]i64` put/get 往返 `opt` rc=0 + `clang -O2` **exit 90**（88 dat 存活＋2 len 存活，反向鑑別：len 丟→88，dat 壞→SIGSEGV））→**option 跨基本塊槽（`alloca %option`，非 PHI，§11 B8）**（s41，`OP-OPTALLOC/OPTSTORE/OPTLOAD` 三件套鏡像 `SALLOC/SSTORE/SLOAD`，第八命名空間 `%os`；`cg-test` **222→228/228**（跨塊槽斷言 +6）`cg-runtime-test` **41/41** 零回歸端到端 `probe-s41.no` `g41(c)` 三塊 `bb0` 默認寫→`CONDBR`→`bb1` 覆蓋→`bb2` load 讀回 `opt` verify rc=0 + `clang -O2` **exit 99**（反向對照 `g41(0)`→走 `bb2` 讀默認→**exit 1**））→**`str` 結構相等（`@str_eq` ＋ `OP-STEREQ`/`OP-STNEQ`，非 `icmp %str-long`，§5.3.4.bw）**（s42，`cg-test` **228→234/234**（`test-str-eq` +6）`cg-runtime-test` **41→50/50**（`test-str-eq-helper` +9 與 prelude `@str_eq`/`@memcmp` 兩斷言）零回歸端到端 `probe-s42.no` 8 條字面量＋4 條 compare＋加權和 `opt` rc=0 ＋ `clang -O2` **exit 41**（反向對照把 `abd`/`ab` 全改成 `abc` → **exit 51**，證明 memcmp 按字節判別同長度異字節，xor 生效））→**`vec` 元素相等（`@__nolang_vec_eq_i64` ＋ `OP-VECEQ`，非 `icmp %vec`，§5.3.4.bx）**（s43，`cg-test` **234→237/237**（`test-vec-eq` +3）`cg-runtime-test` **50→60/60**（`test-vec-eq-helper` +9 與 prelude `@__nolang_vec_eq_i64` 斷言）零回歸端到端 `probe-s43.no` 建 A/B=[7,9] C=[7,8] E=[7,9,5] 三條 VECEQ＋加權和 `opt` rc=0 ＋ `clang -O2` **exit 41**（反向對照把 b 與 c 比較目標都改成 B 全等 → **exit 47**，證明 len 不等走 noteq，memcmp 按元素內容判別）；鏡像 Go `vecDeepEq` 的 i64 分支，`%vec` field 2 data 先 `inttoptr i64→i8*` 再 `@memcmp(len*8)`，`@memcmp` 復用 s42 宣告）→**`option` 值相等（`OP-OPTEQ`／`OP-OPTNEQ`，tag AND payload，單塊無需 helper，§5.3.4.by）**（s44，`cg-test` **237→247/247**（`test-opt-eq` +10）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s44.no` 五條 OPTEQ/OPTNEQ（some(7)×2／some(9)／nil×2）＋加權和 `opt` rc=0 + `clang -O2` **exit 49**（反向對照把 b／e 目標都改成 some(7) → **exit 67**）；鏡像 Go `emitOptionValueEq` 的 i64 載荷分支，`%option` 聚合體不可 icmp，發 tag `icmp eq` AND 載荷 `icmp eq` 再 `and i1`，純單塊不 call helper）→**`option` 的 str 載荷相等（`OP-OPTEQSTR`／`OP-OPTNEQSTR`，tag AND 重建 %str-long call @str_eq，§5.3.4.bz）**（s45，`cg-test` **247→260/260**（`test-opt-eq-str` +13）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s45.no` 五條 OPTEQSTR（some(abc)×2／some(abd)／some(ab)／nil×2）＋加權和 `opt` rc=0 + `clang -O2` **exit 49**（反向對照把 sv3 'abd' 改成 'abc' → **exit 51**，證明 memcmp 按字節判別）；鏡像 Go `emitOptionValueEq` 的 %str-long 分支，從 `[3 x i64]` 槽三步 insertvalue 重建 %str-long 再 call `@str_eq`，復用 s42 helper 無需新增）→**`option` 的 `f64`（double）載荷內聯讀寫（`OP-OPTMKF64`／`OP-OPTGETF64`，bitcast double↔i64 落／取 slot[0]，無需 helper，§5.3.4.ca）**（s46，`cg-test` **260→265/265**（`test-opt-f64` +5）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s46.no` 兩 double 形參 `f46(3.5,2.25)` 構造兩個 some，讀回後三條 CMPEQ 加權和 `opt` rc=0 + `clang -O2` **exit 43**（反向對照把 b 也傳 3.5 → **exit 47**，構造器壞读出 0.0 → **exit 44**，三值互異）；鏡像 Go `emitOptionValueEq` 的 double 分支存取，`double` 與 `[3 x i64]` 槽元素等宽⇒一步 `insertvalue`＋等宽 `bitcast`（不同 s28 `str` 的 `i8*` 指針需 `ptrtoint`））→**`option` 的 `f64`（double）載荷相等（`OP-OPTEQF64`／`OP-OPTNEQF64`，tag `icmp eq` AND 載荷 `bitcast i64→double` 後 `fcmp oeq`，`OPTNEQF64` 加 `xor i1 true`，單塊無需 helper，§5.3.4.cb）**（s47，`cg-test` **265→271/271**（`test-opt-eq-f64` +6）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s47.no` 三 double 形參 `f47(3.5,2.25,0.0)` 構造 some(a)／some(b)／some(a)／some(0.0)／nil／nil，五條 OPTEQF64／OPTNEQF64（tag 門 some(0.0) vs nil 與載荷門 some(3.5) vs some(2.25)）加權和 `opt` rc=0 + `clang -O2` **exit 61**（反向對照把 b 也傳 3.5 → **exit 47**）；鏡像 Go `emitOptionValueEq` 的 double 分支，`%option` 聚合體不可 icmp，發 tag `icmp eq` AND 載荷 `bitcast` 後 `fcmp oeq`，純單塊不 call helper）→**一元 ALU 家族 NEG／NOT（`OP-NEG`／`OP-NOT`，NEG 依 `vty==TY-F64` 發 `fneg double`／否則 `sub i64 0,x`，NOT 發 `xor i64 1,x`，鏡像 Go emitNeg／emitNot，單塊無 helper，§5.3.4.cc）**（s48，`cg-test` **271→277/277**（`test-unary` +6）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s48.no` 混合形參 `f48(5, 3.5)` 三臂（int NEG／NOT／f64 NEG）加權和 `opt` rc=0 + `clang -O2` **exit 47**（反向對照傳 `f48(7, 3.5)` → int NEG 值翻轉 e1 → **exit 46**）；NEG 復用 s37 值型別分派機制，NOT 以 `xor 1` 翻轉 i64 布林最低位，非 option 路徑不插溢出護欄（同 s35 紀律））→**vec→str 重interpret（`OP-STRFROMVEC`，%vec 三欄位 len／cap／dat 逐欄拷进 %str-long，dat 以 inttoptr i64→i8* 還原指針，鏡像 Go emitStrFromVec，單塊無 helper，§5.3.4.cd）**（s49，`cg-test` **277→286/286**（`test-str-from-vec` +9）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s49.no` 建 [10,m,30] vec 轉 str 後 STRLEN／VECLEN／VECGET 三路鑒别＋加權和 `opt` rc=0 + `clang -O2` **exit 47**（反向對照傳 `f49(99)` → e3 翻 0 → **exit 43**，證 vec 內容隨實參變）；僅存欄位不拷貝緩沖，結果 str 與源 vec 共享同一堆緩沖（不 memcpy 不 retain，所有權移交屬 B11 RC 自動放置後續）；dat 欄 inttoptr 合法性由 opt verify 擔保）→**str 容量欄讀取（`OP-STRCAP`，extractvalue %str-long field 1，與 OP-STRLEN 的 field 0 成對，鏡像 Go emitLenCap 的 OpCap/KindStr 分支，單塊無 helper，§5.3.4.ce）**（s50，`cg-test` **286→292/292**（`test-str-cap` +6）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s50.no` 建 [10,m,30] vec（len3／cap4）轉 str 後 STRLEN／STRCAP 雙欄＋CMPNE 互換哨兵＋常量 'abcd' cap==len 四路鑒别＋加權和 `opt` rc=0 + `clang -O2` **exit 55**（反向對照 'abcd' 改 'xyz' ⇒ 常量 cap=3 ⇒ e4 翻 0 → **exit 47**，證 cap 跟隨真實緩冲尺寸）；刻意不造 OP-VECCAP——Go `emitLenCap` 無 KindVec 分支，忠實性紀律優先於表面對稱）→**option 排序族（`OP-OPTLT`／`OP-OPTLE`／`OP-OPTGT`／`OP-OPTGE`，只比兩側載荷 slot[0] 發 icmp slt/sle/sgt/sge，無 tag 項亦無 and，鏡像 Go emitOptionValueOrder 的有符號 int 載荷分支，單塊無 helper，§5.3.4.cf）**（s51，`cg-test` **292→305/305**（`test-opt-order` +13）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s51.no` 以 some(7)／some(9)／some(-3)／nil 構四值七條排序 op，含假錨／有符號鑒別／取等邊界三類哨兵＋加權和 `opt` rc=0 + `clang -O2` **exit 157**（反向對照 CONST -3 改 3 ⇒ e5 翻 0 → **exit 141**，證有符號比較生效）；nil 載荷槽為 zeroinitializer 視作 0（some(7)＞nil 判 1）與 Go 同形；刻意不造無符號翼 ult/ule/ugt/uge——option 載荷符號性在 noc 型別宇宙不可見（TY-OPT 不挾載荷型別）；f64 載荷序比較留後續（循 s47 OPTEQF64 專用 op 前例））→**option 的 `f64`（double）載荷排序族（`OP-OPTLTF64`／`OP-OPTLEF64`／`OP-OPTGTF64`／`OP-OPTGEF64`，slot[0] 循 s47 bitcast i64→double 後發 fcmp olt/ole/ogt/oge，無 tag 項亦無 and，鏡像 Go emitOptionValueOrder 的 double 分支，單塊無 helper，§5.3.4.cg）**（s52，`cg-test` **305→318/318**（`test-opt-order-f64` +13）`cg-runtime-test` **60/60** 零回歸端到端 `probe-s52.no` 三 double 形參 `f52(3.5, 2.25, -1.5)` 構 some×3／nil 四值九條排序 op，含假錨／取等邊界／負值與 nil 零載荷哨兵＋加權和 `opt` rc=0 + `clang -O2` **exit 167**（反向對照 c 改 1.5 ⇒ e5 翻 0 → **exit 163**，單變量翻轉證確發 olt）；nil 載荷位模式即 +0.0；ordered 謂詞遇 NaN 恒判 false 為 Go 原語義忠實鏡像；f64 專用碼循 s47 OPTEQF64 前例（載荷型別在 op 層不可見）／s53 本輪：option 與純量排序 OP-OPTLTSC／OP-OPTLESC／OP-OPTGTSC／OP-OPTGESC=86–89，鏡像 Go emitCmp aOpt／bOpt 分支（codegen.go:6490-6520）：方向由 vty 判側，只提 option 側 slot[0] 與純量 icmp slt／sle／sgt／sge，無 tag 項／無 and／謂詞不翻轉（次序隨源表達式），nil 零載荷與純量 0 同路；兩側形同發時 %oq 重複定義 verify 誠實報錯；cg-test 318→330/330，探針 exit 180（反向 b 改 9 ⇒ e2／e3／e7／e8 同翻 exit 129，單變量可預測）；str 序經實地勘察確認 Go emitCmp 直接 hard-fail（codegen.go:6557-6563，語言層只實作 ==／!=），.cf／.cg 兩處記為 emitStrCompare builtin 之誤帳已改實；f64 純量翼留循前例另立專用碼——已償／s54 本輪：option 與 f64 純量排序 OP-OPTLTSCF／OP-OPTLESCF／OP-OPTGTSCF／OP-OPTGESCF=90–93（s53 留賬精確償還）：vty 雙護欄判向（TY-OPT＋TY-F64），提 option 側 slot[0] bitcast→double 後與 %fd 純量 fcmp olt／ole／ogt／oge，無 tag 項／無 and／謂詞不翻轉；nil 載荷位模式 +0.0 同 s52；護欄比 s53 更嚴——閘不過兩臂都不發射（Go 回退 discriminant，noc 未實作，呼叫方保證）；cg-test 330→342/342，探針 exit 68（反向 c 改 9.0 ⇒ e6 GTSCF 獨翻 exit 84，單變量可預測）；單測首發曾抓到右臂 fcmp 誤引 %opy 而非 %fdy 的型錯，文本斷言是第一道閘；至此 Go emitCmp aOpt／bOpt 混合路徑可達組合收攏）**M4-e 已啟動（s55，§5.3.4.cj）**：新建 `compiler/src/h2m.no` 把 arena AST 降為 `mir` 扁平指令流（i64 直線式子集，值 id 無槽直綁，`unsup` 誠實門禁），`h2m-test` **35/35**，探針前向 exit **73**／反向 **79** 且與 Go oracle 同程序對拍（自舉線首次"源碼進，可執行檔出"的雙側對齊）；實地撞出入口檔缺 `asp`／`lx`／`tok` 傳遞依賴即 NoVal 泛濫或運行期掛起（記 §11 B15）；**M4-e 第二件續推（s56，§5.3.4.ck）**：簽名側（形參由 `h2m-alloc` 依序佔值 id `1..nargs`，`retty` 取輸出參數聲明型別）與調用側（`OP-CALL` 的 arity／型別／連續 id 三重校驗）落地，模組級簽名表由前置 pass 先掃全模組 ⇒ 調用者寫在被調用者之前也能解析；誠實門禁從"只計數"升級為"未降級函式整函式不產碼"，`h2m-test` **74/74**，探針前向 exit **47**／反向 **50** 與 Go oracle 同程序對拍，鑑別態 exit **101**；連續 id 契約與多輸出呼叫形式分別記 §11 B16/B17⚠️ **s35/s36/s37/s38/s39/s40/s41/s42/s43/s44/s45/s46/s47/s48/s49/s50/s51/s52/s53/s54/s55/s56/s57/s58/s59/s60m/s61/s62/s63/s64/s65 驗證環境**：本輪 HEAD（`v0.4.14-3`）Go 侧 MIR codegen 有一個**跨模組結構體欄位回歸**（`EmitLLVM: setfield: field "buf" not found on "sb.sb"`），凡 import `util/sb` 的測試檔在 HEAD 工具鏈上全部無法構建——代碼生成側（`cg.no`/`mir.no`/`cg-test.no`）在 `v0.4.13↔HEAD` 逐位元組相同，故按同一穩定工具鏈代次紀律改用**釘死的 `v0.4.13`** 採證（該回歸屬 Go 侧 S0 的並行在途改動，依 §2 黃金法則只記錄不篡改 `.no` 源碼繞過）M4-c 餘項（vec 元素非 i64 的逐元素 RC**結構體逐欄位 RC 的自動放置（原語已備，B11）**跨函式所有權轉移（B13）整數除零的 option 降級（B14）struct 陣列/切片>24B 堆上裝箱（`?vec`≤24B 內聯已 s40）`byte`/`f32` 窄型別算術（`u64` 已 s36，`f64` 已 s37 落地））M4-d ⬜下一步＝**M4-c 餘**（整數除零的 option 語義降級（B14，`select` 護欄 s38 + stderr 報告 s39 已落地）；PHI 本方案決定走 alloca 不引故非必需；option 的 `vec` 載荷內聯讀寫已 s40（B8 免裝箱半項）；option 跨基本塊槽已 s41（B8 alloca 通路）；`str` 相等已 s42（`@str_eq`/`OP-STEREQ`/`OP-STNEQ`）；`vec` 元素相等（i64）已 s43（`@__nolang_vec_eq_i64`/`OP-VECEQ`）；`option` 值相等（i64 載荷）已 s44（`OP-OPTEQ`/`OP-OPTNEQ`）；`option` str 載荷相等已 s45（`OP-OPTEQSTR`/`OP-OPTNEQSTR`）；`option` f64 載荷讀寫已 s46（`OP-OPTMKF64`／`OP-OPTGETF64`）；`option` f64 載荷相等已 s47（`OP-OPTEQF64`／`OP-OPTNEQF64`）；一元 ALU 已 s48（`OP-NEG`／`OP-NOT`）；vec→str 重interpret 已 s49（`OP-STRFROMVEC`）；str 容量欄已 s50（`OP-STRCAP`）；option 排序已 s51（`OP-OPTLT`～`OP-OPTGE`）；option 的 f64 載荷排序已 s52（`OP-OPTLTF64`～`OP-OPTGEF64`）；option 與純量排序已 s53（`OP-OPTLTSC`～`OP-OPTGESC`）；option 與 f64 純量排序已 s54（`OP-OPTLTSCF`～`OP-OPTGESCF`）；**AST→MIR 降級首件已 s55**（`compiler/src/h2m.no`：直線式 i64 子集，`h2m-test` **35/35**，e2e 73/79 與 Go oracle 對拍，§5.3.4.cj）；**簽名側與調用已 s56**（`h2m-test` **74/74**，e2e 47/50 與 Go oracle 對拍，鑑別態 101，§5.3.4.ck）；**控制流與跨基本塊槽化已 s57**（`h2m-test` **135/135**，e2e 92／反向 93 與 86 並與 Go oracle 對拍，鑑別態 101，§5.3.4.cl）；**花括號短路鏈已 s58**（`h2m-test` **176/176**，e2e **188** 與 Go oracle 同程式對拍（源碼級三對變異同值 189／195／190；IR 反向四刀 189／195／190／189），鑑別態 101，§5.3.4.cm；v0.4.13 短路鏈的兩處 Go 側語義偏差另記 §11 B19/B20）；**塊終結形已 s59**（`h2m-test` **203/203**，e2e **72** 與 Go oracle 同程式對拍（逐值 14 6 0 37 10 5；源碼級三對變異兩側同值 76／70／74；IR 反向四刀 41／66／73／72，末一把同值不鑑別已留檔說明），鑑別態四例 exit 101，§5.3.4.cn）；**計數循環已 s60m**（`h2m-test` **255/255**，e2e **134** 與 Go oracle 同程式對拍（逐值 3 10 104 11 6 0；源碼級四對變異兩側同值 135／141／136／136；IR 反向五刀 132／131／135／132／131），鑑別態三例 exit 101，§5.3.4.co）；**區間遍歷已 s61**（`h2m-test` **324/324**，e2e **164** 與 Go oracle 同程式對拍（逐值 10 6 6 6 4 14 103 9 6；源碼級八對變異兩側同值 168／168／168／171／162／161／161／156；IR 反向八刀 169／161／163／158／163／160／194／155），鑑別態三例 exit 101，§5.3.4.cp）；**容器遍歷已 s62**（`h2m-test` **372/372**，e2e **134** 與 Go oracle 同程式對拍（逐值 6 3 101 5 6 6 7；源碼級六對變異兩側同值 136／133／140／134／148／140；IR 反向八刀 135／132／129／139／130／133／131／128），鑑別態六例 exit 101，§5.3.4.cq；本件零改 `cg.no`——復用 s23 的 `OP-VECLEN`／`OP-VECGET`，s61 所記"尚不存在的碼位"屬假帳已就地改實）；**值匹配已 s63**（`h2m-test` **429/429**，e2e **221** 與 Go oracle 同程式對拍（逐值 10 20 30 1 7 3 4 10 1 111 8 9 7；源碼級七對變異兩側同值 216／227／222／226／65（真值 321 按位元截斷）／222／231，另兩對實參 241／220；IR 反向十刀 211／241／231／222／171／215／223／218／212／219），鑑別態七例 exit **101**，§5.3.4.cr：逐臂在本臂判定塊內重讀主體發 `OP-CMPEQ`，⚠️ 收閘前該形是靜默錯碼不是 unsup）；**實參側池已 s64**（`h2m-test` **443/443**＋`cg-test` **347/347**，e2e **91** 與 Go oracle 同程式對拍（逐值 25 21 17 13 15；源碼級四對變異兩側同值 92／104／90／95；IR 反向五刀 93／87／82／93／88），鑑別態三例 exit **101**，§5.3.4.cs：B16 銷帳——`OP-CALL` 實參改走側池 `args`（`xa`=池基址），`h2m` 校驗全過才整段入池；⚠️ `cg` 三入口第 13 形參必填使 28 檔 M4-b/c 手寫 op 探針一次性作廢）；**`it` 隱式綁定已 s65**（`h2m-test` **443→453→471/471**，e2e **46** 與 Go oracle 同程式對拍（逐值 1 7 13 7 3 9；源碼級二對變異兩側同值 45／47；IR 反向五刀 39／44／36／45／41），鑑別態 exit **101**（`r = it / 2` 除不支持：noc 毒 main 101 vs oracle 38），§5.3.4.ct：`itv` 值 id 棧——cond 臂複用判定塊 LOAD、wild 臂懶發主體 LOAD；⚠️ 預掃描 `h2m-ty-of('it')` 原返 -1 導致 `h2m-slot-decl` + `h2m-var-write` **雙 mark**，本件補 TY-I64 特例銷掉；同族作用域棧 `stk`／`rnms`／`epl` 退出位點補真 `.pop()`；另预记 §11 B27——Go 嵌套 match 的 `it` 海森堡（no-print 得 2、print 下得 3））；**M4-e 續推 s66–s85**（§5.3.4.cu–.dn，2026-11-04→11-06）：s66 前綴 `-x`/`!x`（`K-PREFIX-EXPRESSION`⇒`OP-NEG`/`OP-NOT`，僅 i64，`h2m-ty-of` 補 prefix 臂規避雙 mark）→s67 二進位位運算 `& | ^ << >>`（INFIX 分派鏈補五臂，零改 cg/mir/ty-of）→s68 邏輯 `&& ||`（復用 `OP-AND/OR`，非短路與 Go `emitLogic` 同形）→s69 前綴位非 `~x`（`OP-CONST(-1)`＋`OP-XOR`，鏡像 Go `hir2mir:8861`；🔴 `ps.no` `~` 鬆綁定優先級分歧記待查）→s70 前綴 f64 `-x`（NEG 守衛放寬收 TY-F64，f64 首次端到端流經 h2m）→s71 f64 二元算術 `+ - * /`（fty 雙側發 `fadd/fsub/fmul/fdiv double`，i64 `/` 仍門禁）→s72 f64 二元比較（`is-arith`/`is-cmp` 旗標分派，比較 dest 恆 TY-I64 發 `fcmp+zext`，收緊 s71 過寬臂）→s73 f64 字面量（`K-FLOAT-LITERAL` 讀 raw、`raw.contains('.')` 門控，**同步改 `cg.no` OP-CONST 依 TY-F64 發 `fadd double 0.0`——s55 起首件需動 cg 的降級件**）→s74 f64 局部變量/控制流槽化（槽機構認 TY-F64、`alloca double`，cg ALLOC/STORE/LOAD 分岔 double 翼）→s75 i64 除/模除零護欄降級（`%`⇒OP-MOD、取消 i64 側 OP-DIV 排除，落 cg s38/s39 `cg-div-guard` plain 路）→s76 u64 除/模無符號護欄（`uty` 分派⇒`OP-DIVU/MODU`，補 `h2m-ty-of` U64 infix 臂；🔴 Go 編譯期摺疊對 u64 除走有符號口徑 quirk，oracle 經 env 不透明化）→s77 u64 比較族無符號（`OP-CMPLTU/LEU/GTU/GEU`，dest 恆 TY-I64，ty-of 開比較例外）→s78 u64 算術族 `+ - *` 放行（不重映射，零改 cg/ps/mir/ty-of）→s79 u64 位運算/移位族 `& | ^ << >>`（唯一重映射 `>>`⇒`OP-SHRU`）→s80 i64 `>>` 口徑裁定（全族無條件重映射 `OP-SHRU` 恒發 `lshr`，鏡像 Go `emitBitwise` OpShr；s35 i64=ashr 設計推翻、cg ashr 臂轉死代碼；**自舉軌首個非加性件**，s67 基線重鑲）→s81 u64 前綴 `-x`／`~x` 放行（`K-PREFIX-EXPRESSION` 兩 `TY-U64` 發射臂 `'-'`⇒`OP-NEG`（sub i64 0）、`'~'`⇒`OP-CONST(-1)`＋`OP-XOR`（xor i64），`'!'` 於 u64 保持門禁；🔴 IR 與 i64 前綴逐字節同，型別正確性靠 unsup 門＋dest 型別碼＋值語義刀鎖；零改 cg/ps/mir/ty-of；**純加性件**，s80 前向值不變）→s82 科學計數法字面量 ILLEGAL 鏡像（`lx.no` readNumber 後測 `[eE]`＋指數位⇒整個 token 覆寫 `ILLEGAL`＋ErrMsg 156 字節原文、探測不消耗；`ps.no` operand 位報告臂＋級聯抑制，去重口徑證與 Go `reportedIllegal` 等價；詞法/語法診斷件，零改 h2m/cg/mir，§5.3.4.dk）→s83 u64 邏輯族 `&& ||` 放行（`h2m.no` u64 位運算臂撤 `is-logic==0` 並退場旗標——Go 權威對 u64 `&& ||` 即裸位形 `and/or i64` 非短路（探針實釘 12&&10⇒8、0||5⇒5、0&&1⇒0），s79 門禁「同碼不等價、與真短路後置」假設被探針推翻；函數形被 Go checker 拒（表面 bool）⇒ oracle 走頂層形；零改 cg/ps/mir/ck；§5.3.4.dl）→s84 前綴 `~` 綁定口徑複核＋哨兵重鑲（§5.3.4.cx 🔴 待查項三面實測緊綁定==Go 關閉——AST 四形逐字節 SAME、執行值 -8/-22 同值；實作零改（僅 ps.no TILDE 臂註解）；ps-test 38→42 哨兵；§5.3.4.dm）→s85 (MIN,-1) 護欄翼執行面實釘（§5.3.4.dd「執行面留待專門件」尾款償清——Go plain 路安全除數 1 定義值 /⇒MIN、%⇒0 且不觸 stderr；實作零改；h2m-test 721→735 翼哨兵；§5.3.4.dn）→s86 f64 `~` 門禁裁定（§5.3.4.dn 頭號候選銷賬——Go 運行路 `xor double` 非法 clang build fail、常量路 cvInt 摺死⇒無可鏡像權威，h2m ok-p==0 門禁為正確形態維持；實作零改；h2m-test 735→737 負向門禁哨兵；§5.3.4.do）→s87 f64 `%` 放行（s71 算術族尾款——`h2m.no` 歸類區補 `OP-MOD -> is-arith` 唯一實作行發 frem double，鏡像 Go `codegen.go:6083`；oracle 實釘 AArch64 lowering 後 fmod 語義（7.0%2.5=2.0、`llc` 出 `b _fmod`）兩側同值 exit 6；**零改 cg**（s37 frem 臂已備）；h2m-test 737→739 放行哨兵＋舊 s75 門禁哨兵翻正；§5.3.4.dp）→s88 `!x` 值語義對齊 i1 低位列（第 34 件——`h2m.no` K-PREFIX `'!'` 臂改 `OP-CONST(1)`＋`OP-AND`＋`OP-NOT` 三發射序列，鏡像 Go `codegen.go:6408` `emitNot` 的 `trunc` 歸位＋`xor i1 1`⇒值恆 (x&1)^1；i64 修正＋u64 放行（s81 門禁尾款清償）、dest 恆 TY-I64，f64 `'!'` 維持門禁（Go double→i1 恆 true 退化）；**零改 cg**；值面對拍 i64 117==oracle 117、u64 54==54；刀 4/4；前向 exit 19/19 全同、IR 15/16 SAME——s66 因 `!x` 歸位形制重錨基線（值面不變，非加性件 s80 先例）；h2m-test 739→743（`test-not-i64-lowbit` 新增、`test-pfx-u64-lnot-gate` 翻正）；本件期間並發進程曾將 h2m.no/cg.no 回退 HEAD，s82–s87 交付已按 §5.3.4.dk–dp 重放恢復並紀事；§5.3.4.dq）→s89 非整型主體 `'!'` 門禁裁定紀實＋哨兵重鑲（第 35 件——三面實釘無權威（f64 poison 恆真／str 運行路 `xor i1 1, %str-long` build fail [d8en6a9j]／字面量 hir inline 恆真），門禁維持；實作零改鏡像 s84/s86；`1e5` 候選重新定性銷賬（Go 詞法 ILLEGAL s82 已全鏈鏡像、h2m 閘不可達）；h2m-test 743→747 兩負向哨兵；刀 2/2、前向 exit 19/19、IR 16/16 SAME；§5.3.4.dr）→s90 bool 字面量降级＋bool 型别码放行（第 36 件——`h2m.no` 补 K-BOOLEAN-LITERAL 降级臂（读 slot0 文本 true/false 选 0/1，发 OP-CONST(TY-I64,v)）＋ h2m-ty-code/h2m-ty-of 补 bool⇒TY-I64，镜像 Go hir2mir.go:8848 KBoolLit⇒EmitInt(OpConst,0/1)；零改 cg/ps/mir；d1 赋值面普查撞出的新缺口、非 s89 清单预列；h2m-test 747→755；刀 2/2、oracle exit 2、前向 exit 19/19、IR 16/16 SAME；§5.3.4.ds）→s91 char 字面量降级＋char 型别码放行（第 37 件——`h2m.no` 补 K-CHAR-LITERAL 降级臂（读 slot0 去引号内文→to-bytes→1/2/3/4 字节 UTF-8 首码点解码→发 OP-CONST(TY-I64,cp)）＋ h2m-ty-code/h2m-ty-of 补 char⇒TY-I64，镜像 Go hir2mir.go lowerCharLit⇒EmitInt(OpConst,首码点)；零改 cg/ps/mir；d1 普查撞出的新缺口、非 s90 清单预列；h2m-test 755→763；刀 3/3、oracle exit 3、前向 exit 19/19、IR 16/16 SAME；§5.3.4.dt）→s92 默認參數調用點回填（第 38 件——`h2m.no` 簽名表補 fdef 預設式節點平行表＋ h2m-sig-def 新函數＋調用臂逐位統一迴圈（j<na 拿 AST kid、j>=na 降默認式入 argv），鏡像 Go hir2mir.go:13175 尾部回填、每調用點拷開；被缺且無默認值 ak=0 入門禁兜住 Go checker 前置拒；輸出參默認值仍拒；零改 cg/ps/mir；d1 普查撞出的新缺口、非 s91 清單預列；h2m-test 763→771（舊 gate default param 兩斷言翻正）；刀 3/3、oracle exit 15、前向 exit 19/19、IR 16/16 SAME；§5.3.4.du）→s93 語句位調用降級（結果丟棄）（第 39 件——`h2m.no` 的 K-EXPRESSION-STATEMENT 臂尾補「只收 K-CALL-EXPRESSION」的 lower-expr 回填路，鏡像 Go hir2mir.go:3790 KExprStmt else 分支 lowerExpr(child) 值丟棄；無輸出參被調沿用既有 void⇒define i64 約定發 call i64 丟值、TY-VOID 另件；限定只收調用由 checker 層 checkBareExprStatement 分級支撐（裸字面量 yf6kxdmz／裸函數 k9179drd 仍拒），放開會推翻四條既有負例哨兵；零改 cg/ps/mir；d1 普查撞出的新缺口、非 s92 清單預列；h2m-test 771→780；刀 3/3、oracle exit 7、前向 exit 19/19、IR 16/16 SAME；§5.3.4.dv）→s94 ?u64 option 三件套降級（第 40 件——`h2m.no` 新增 `h2m-tynode-code` 共用判据簽名／標注同口徑（Go capture 合成 NullableType 標注須此路方入形）、K-NIL-LITERAL⇒OP-OPTNONE 鏡像 Go lowerNilLit、回值位隱式 OP-OPTSOME 包裹鏡像 wrapOptionIfNeeded、延遲零值 option→nil 發 OPTNONE 非 some(0)；覆盖面限直線式 mem==0——TY-OPT 鋪槽／option match 臂／流形 option 輸出参入門禁；零改 cg/ps/mir；歷件清單頭號項此件償清；h2m-test 780→788 過/795 總（紅 7＝既有 s64-str／default 族、工作樹並發改動非本件、裁決 proceed＋ignore）；刀 5/5、oracle exit 61、自舉實釘 exit 7、前向 exit 19/19、IR 16/16 SAME；§5.3.4.dw）→s95 ?i64 內層整型放寬（第 41 件——`h2m.no` `h2m-tynode-code` K-NULLABLE 內層名收受擴為 'u64'||'i64'、?i64 與 ?u64 同 [3 x i64] 槽逐字節同形、some-wrap TY-I64 支首次正向觸及、內層 str/f64/vec 仍不入；零改 cg/ps/mir、無新發射臂；h2m-test 788→806/813（紅 7 既有非本件）、刀 2/2、oracle exit 61、自舉 exit 7、前向 19/19、IR 16/16 SAME；§5.3.4.dx）→s96 ?f64 內層載荷放寬（第 42 件——`h2m.no` `h2m-tynode-code` K-NULLABLE 內層名收受擴為 'u64'||'i64'||'f64'、回值位 some-wrap 增 `pty == TY-F64` 支改發 OP-OPTMKF64（bitcast double→i64）、補 §11 B7「cg 既存而 h2m 無人發射」空洞、內層 str/vec 仍不入；零改 cg/ps/mir、無新 op；h2m-test 806→824/831（紅 7 既有非本件）、刀 3/3、oracle exit 61、自舉 exit 7、前向 IR 16/16 SAME；§5.3.4.dy）→s97 TY-OPT 控制流鋪槽（第 43 件——`h2m.no` option 槽由直線式（mem==0）扩到控制流（mem==1）：slot-decl 認 TY-OPT 發 OP-OPTALLOC（alloca %option）＋OPTNONE（tag=1）nil-init、var-read 發 OPTLOAD、var-write 分 option←option OPTSTORE／option←載荷 寫點 h2m-opt-wrap 包裹再存、lower-func 於 scan 後按聲明型 TY-OPT 覆寫輸出参名（h2m-lst-add 就地改型）並撤 s94 flow-gate；回值位與寫點 some-wrap 收斂單點 h2m-opt-wrap、補 §11 B7「cg 既存而 h2m 無人發射 OPTALLOC/STORE/LOAD」空洞；零改 cg/ps/mir、無新 op；h2m-test 824→845/852（紅 7 既有非本件、3 flow-gate 負例翻正＋2 新哨兵）、刀 4/4、oracle exit 165、自舉 exit 165、前向 IR 16/16 SAME；§5.3.4.dz）；各件 `h2m-test` 逐代次遞增（s65 471→s81 715、s83 721、s84 ps-test 42/42 哨兵重鑲、s85 **735/735** 翼哨兵、s86 **737/737** 負向門禁哨兵、s87 **739/739** 放行哨兵、s88 **743/743** 值語義修正＋u64 放行翻正、s89 **747/747** 負向門禁哨兵重鑲、s90 **755/755** bool 字面量放行哨兵、s91 **763/763** char 字面量放行哨兵、s92 **771/771** 默認參數回填放行哨兵、s93 **780/780** 語句位調用放行哨兵、s94 **788/795** option 三件套放行哨兵（紅 7＝既有 s64-str／default 族、ps 41/1＝既有 enum 死碼臂哨兵，皆工作樹並發改動非本件引入）、s95 **806/813** ?i64 內層放行哨兵（紅 7 同前非本件）、s96 **824/831** ?f64 內層載荷放行哨兵（紅 7 同前非本件）、s97 **845/852** TY-OPT 控制流鋪槽放行哨兵（紅 7 同前非本件、3 flow-gate 翻正＋2 新哨兵））、cg suites 347/60、s82 lx-test 41→70／ps-err-test 26→46＋Go oracle L1 全語料 804/804 逐字節 SAME（實撞出手寫 ErrMsg 多一零的抄寫缺陷——兩側同錯時單測無鑑別力、唯 oracle 差分抓得）& 探針級 L1 差分 19/20 SAME（1 檔既有色差）、vet 探針 3/4 SAME（1 檔屬 s10 既記穩定碼格式缺口）、`opt` verify rc=0、`clang -O2` 探針前向與 Go oracle 同程式逐值對拍、IR 反向刀全改 exit、s66–s79 探針 IR 逐位元組相同（s80/s81/s83 前向零回歸：s76=63、s77–s81=255、s83 新探針 exit 15==oracle 15 刀 5/5、s84 新探針 exit 3==oracle 3 刀 4/4、s85 新探針 exit 7==oracle 7 刀 4/4 且 s66–s84 IR 逐字節 18/18 SAME 、s86 新門禁探針 exit 20＋刀 3/3 且 s66–s85 探針 IR 逐字節 16/16 SAME（s86 紀實件零改 h2m/cg 之結構性保證）、s87 新探針 exit 6==oracle 6 刀 3/3 且前向 s66–s85 exit 19/19 全同、IR 16/16 SAME、s88 新探針 i64 exit 117==oracle 117／u64 54==54 刀 4/4 且前向 exit 19/19 全同、IR 15/16 SAME（s66 因 `!x` 歸位形制重錨至 tmp/s88-fwd-s66.ll、值面 149 不變））、s89 零改件前向 exit 19/19 全同＋IR 16/16 SAME（結構性保證）、刀 2/2 哨兵斷言制、s90 真实改件前向 exit 19/19 全同＋IR 16/16 SAME（新臂仅 bool 触发的结构性保证）、刀 2/2、oracle exit 2（add i64 0,1 / 0,0）、s91 真实改件前向 exit 19/19 全同＋IR 16/16 SAME（新臂仅 char 触发的结构性保证）、刀 3/3（含 K3 破解码器 *4096→*64 仅 cjk 红、证 UTF-8 解码在位）、oracle exit 3（add i64 0,97 / 0,20013）、s92 真实改件前向 exit 19/19 全同＋IR 16/16 SAME（调用臂 na==want-n 时逐位语义不变的结构性保证）、刀 3/3（含 K3 破 sig-def 段内索引 fb+j→fb 仅 trailing 红、证按位取参在位）、oracle exit 15（四路 5/9/21/3 全对、回填 IR 实钉 add i64 0,5 / 0,20 拷开降入调用者块）、s93 真实改件前向 exit 19/19 全同＋IR 16/16 SAME（新臂仅语句位调用触发的结构性保证）、刀 3/3（含 K2 去掉「只收 K-CALL」限定连带推翻 count-loop/vm-gate-expr-subj/bit-gate/stmt-bare 四条负例门禁、证限定承重；K3 放行不产码仅三条 call emitted 红、证放行且产码）、oracle exit 7（uone=4/keep=4/disc=1；@disc 体内 call i64 @acc / @side 皆发射手值未用）、s94 真實改件前向 exit 19/19 全同＋IR 16/16 SAME（新臂僅 K-NULLABLE／K-NIL／option 回值位觸發之結構性保證）、刀 5/5（K3 刪延遲零值臂僅 +1『none emit』紅——unsup 斷言仍 0 的靜默退化恰由此刀抓住；K4 刪流門禁 +2 紅、證條件寫退化產碼 some(0) 不得放生；K2 刪 nil 臂後 call 斷言由簽名表獨立仍綠、證記賬分離）、oracle exit 61（ok(7)/nil/nil 編碼 1+20+40、some(0) 誤做則 25≠61 自具鑑別力）＝自舉三路實釘 exit 7（tag＋載荷三路皆對唯一 7）、s95 真實改件前向 exit 19/19 全同＋IR 16/16 SAME（?i64 未入既有探針之結構性保證）、刀 2/2（K1 退 'i64' 收受 +13 紅——簽名與 capture 兩側同破證 §11 B7 同口徑；K2 削 some-wrap `pty==TY-I64` 支 +5 紅——證該支為 i64 載荷專屬承重）、oracle exit 61（p1=7 ?i64 同值面）、自舉 exit 7、s96 真實改件前向 exit 19/19 全同＋IR 16/16 SAME（?f64 未入既有探針之結構性保證）、刀 3/3（K1 退 'f64' 收受 +13 紅——簽名與 let 標注兩側同破證 §11 B7 同口徑；K2 削 some-wrap `pty==TY-F64` 支 +5 紅、K3 錯 op 換 OPTSOME +3 紅——證 OPTMKF64 發射在位）、oracle exit 61（p1=3 ?f64 同值面）、自舉 exit 7、s97 真實改件前向 IR 16/16 SAME（新支僅 st/frt==TY-OPT && c.mem==1 觸發之結構性保證）、刀 4/4（K1 移 slot-decl TY-OPT 收受 +23 紅、K2 破寫點包裹 +18 紅、K3 破 OPTLOAD +4 紅、K4 破聲明型覆寫 +8 紅——四刀共證鋪槽／寫點／讀端／覆寫四處承重、K1/K2 跨簽名回值寫點證 §11 B7 同口徑單一 helper）、oracle exit 165（f(5)=some(5)/f(0)=nil/h(7)=some(7)/h(0-3)=nil 未寫路徑 tag=1）、自舉端到端 exit 165==oracle 165（main 側裸 IR extractvalue 讀 tag/payload、避 match s63 門禁；降級失敗毒 main 101）、⚠️ 本件撞出 Go quirk f10x20nf（裸算術式作 option-回傳函式實参被 checker 拒、須先綁具名變量、與鋪槽正交不改 src））。⚠️ 自 s35 起本族因 HEAD Go 侧跨模組結構欄位回歸（`setfield: buf not found on sb.sb`）一律在**釘死 `v0.4.13`** 上採證；兩項既有紅點 `ast-test`（Go #85）/`ck-sig-test`（世代漂移）與自舉正交；`no vet src/std` 基線計數 1 ERROR。餘為 **s98 候選**（`&^` 已銷賬（s82 裁決：Go 無實現、無權威可鏡像）／`1e5` 已償 s82（重新定性為 ILLEGAL 鏡像而非定點化）／cg OP-SHR ashr 死代碼清理／(MIN,-1) 已償 s85（執行面三面實釘、翼哨兵入 h2m-test）／`&& ||` 已償 s83（Go 無短路、裸位形鏡像完）／`?u64` option 三件套已償 s94（`h2m.no` 共用判据 h2m-tynode-code 簽名／標注同口徑、nil⇒OPTNONE 鏡像 Go lowerNilLit、回值位隱式 OPTSOME 包裹鏡像 wrapOptionIfNeeded、延遲零值 option→nil；覆盖面限直線式，TY-OPT 鋪槽／option match 臂／err tag=2 裝箱入門禁；放行哨兵 opt-wrap/nil/zero/capture/param＋負例 flow-gate/payload-gate 入 h2m-test；oracle exit 61 钉 ok(7)/nil/nil、自舉探針 exit 7）／?i64 內層整型放寬已償 s95（`h2m.no` `h2m-tynode-code` 內層名收受擴為 'u64'||'i64'、?i64 與 ?u64 同 [3 x i64] 槽逐字節同形、some-wrap TY-I64 支首次正向觸及；放行哨兵 opt-i64 wrap/nil/zero/capture/param/samecaliber＋負例 flow/payload 入 h2m-test；oracle exit 61 钉 p1=7、自舉 exit 7）／?f64 內層載荷放寬已償 s96（`h2m.no` `h2m-tynode-code` 內層名收受擴為 'u64'||'i64'||'f64'、回值位 some-wrap 增 `pty==TY-F64` 支改發 OP-OPTMKF64（bitcast double→i64）、補 §11 B7「cg 既存而 h2m 無人發射」空洞；放行哨兵 opt-f64 wrap/not-i64-some/nil/zero/capture/param＋負例 flow/payload 入 h2m-test；oracle exit 61 钉 p1=3、自舉 exit 7）／TY-OPT 鋪槽已償 s97（`h2m.no` option 槽由直線式扩到控制流 mem==1：slot-decl OPTALLOC＋OPTNONE nil-init／var-read OPTLOAD／var-write OPTSTORE＋寫點 h2m-opt-wrap 包裹／scan 後聲明型覆寫輸出参名並撤 s94 flow-gate、回值位與寫點 some-wrap 收敋單點 helper（§11 B7 同口徑）；零改 cg/ps/mir（OP-OPTALLOC/STORE/LOAD cg s41 既存）；放行哨兵 opt-flow-slot/-i64/-f64/deferred-nil／str-payload-gate 入 h2m-test；oracle exit 165 钉 some/nil 四路、自舉 exit 165）／`~` 優先級分歧已償 s84（現行三面實測緊綁定、哨兵入 ps-test）／`~` f64 已銷賬 s86（s86 裁定：Go 運行路 `xor double` 非法 build fail、常量路 cvInt 摺死，無權威可鏡像；負向門禁哨兵入 h2m-test）／`%` f64 已償 s87（is-arith 補 OP-MOD 單行放行 frem double，AArch64 lowering fmod 語義兩側同值 exit 6；放行哨兵＋s75 舊門禁哨兵翻正入 h2m-test）／`!x` 已償 s88（值語義對齊 i1 低位列——i64 修正＋u64 放行、f64 維持門禁裁定；三發射序列 `OP-CONST(1)`＋`OP-AND`＋`OP-NOT`，值面對拍 117/54 兩側同值）／f64 `'!'` 已銷賬 s89（非整型主體三面實釘無權威、門禁維持裁定；負向哨兵 lnot-f64/lnot-str 入 h2m-test；`1e5` 同步重新定性銷賬）／bool 字面量已償 s90（`h2m.no` K-BOOLEAN-LITERAL 降级臂＋bool 型别码，镜像 Go KBoolLit⇒OpConst 0/1、自举 TY-I64 0/1 零改 cg；放行哨兵 bool-lit-true/false＋bool-param-tycode 入 h2m-test；oracle exit 2 钉 true=1/false=0）／char 字面量已償 s91（`h2m.no` K-CHAR-LITERAL 降级臂＋char 型别码，镜像 Go lowerCharLit⇒OpConst 首码点、自举 TY-I64 码点零改 cg；UTF-8 首码点解码 1/2/3/4 字节；放行哨兵 char-lit-ascii/cjk＋char-param-tycode 入 h2m-test；oracle exit 3 钉 a=97/中=20013）／默認參數調用點回填已償 s92（`h2m.no` fdef 簽名平行表＋調用臂尾部回填迴圈，鏡像 Go hir2mir.go:13175 缺省實參逐調用點 lowerExpr(deID) 拷開；被缺且無默認值入門禁；輸出參默認值仍拒；放行哨兵 default-param-fill/trailing/missing-gate 入 h2m-test；oracle exit 15 钉 5/9/21/3 四路）／語句位調用已償 s93（`h2m.no` K-EXPRESSION-STATEMENT 臂尾只收 K-CALL-EXPRESSION 的 lower-expr 回填路，鏡像 Go hir2mir.go:3790 KExprStmt else 分支 lowerExpr(child) 值丟棄；void 被調沿用 define i64 約定、TY-VOID 另件；放行哨兵 stmt-call-void/discard/gate＋負例 stmt-expr-bare-gate 入 h2m-test；oracle exit 7 钉 4/4/1 三路）／§5.3.4.ct match 軌殘留——解構臂、`ok`/`err`/`nil` 關鍵字臂、型別臂、非 i64 主體、表達位鏈、帶標籤終結形與帶值 return、開邊界區間、`OP-STRUCT-SET` 連續約定 §11 B26、`drv.cmd-build` 接線 M4-d）與 >24B 堆裝箱與 vec 非 i64 元素／txt 元素相等，已知待補項集中見 **§11 記帳**〔本段為 2026-11-06 歷史快照，已由下方 2026-11-12 as-built 快照接手〕本文件為持續維護的活文檔——每完成一個里程碑即更新 §6 與最新快照，故不再以文檔結束收尾

|  |  |  |
| --- | --- | --- |
**〔歷史快照・2026-11-06〕M4-e `h2m` AST→MIR 降級已續推至 s97（2026-11-06，共 43 件，§5.3.4.cj–.dz）**：新建 `compiler/src/h2m.no` 把 `ast.no` arena 降成 `mir.no` 扁平指令流，沿語料觸發頻度逐族落地——① 直線式 i64 子集（s55）→ 簽名側與調用（s56）→ 控制流與跨基本塊槽化（s57）→ 花括號短路鏈（s58）→ 塊終結形 return/break/continue（s59）→ 計數循環（s60m）→ 區間遍歷（s61）→ 容器遍歷（s62）→ 值匹配（s63）→ 實參側池 args 摘掉連續 id 契約（s64）；② 邏輯 `&&`/`||`（s68）；③ u64 全族——除/模無符號護欄（s76）、比較無符號（s77）、算術（s78）、位運算/移位（s79）、邏輯族（s83）；④ i64 `>>` 裁定 lshr（s80，推翻 s35 `ashr` 設計）；⑤ f64 局部變量/控制流槽化（s74）、i64 除/模除零護欄（s75）、f64 `%` 放行（s87）；⑥ 前綴 `~` 與中綴綁定口徑複核（s84）、(MIN,-1) 護欄翼（s85）、f64 主體 `~` 門禁（s86）、非整型主體 `!` 門禁（s89）、bool 字面量（s90）、char 字面量（s91）；⑦ TY-OPT 控制流鋪槽（s97，option 局部量/輸出參落 `alloca %option`、延遲零值 tag=1、寫點 some-wrap 收斂為單點 `h2m-opt-wrap`）。驗證：`h2m-test` **845 過/852 總**（紅 7 為既有 s64-str 等負例，非本件）、`cg` 347／`cg-runtime` 60／`ck` 20 全綠；IR 反向刀 4/4 全 EFFECTIVE；oracle 對拍 `tmp/s97-oracle-vals.no` 與自舉探針同值 exit 165；前向 16/16 byte-SAME。剩餘（s99 起）：`?str/?vec` 載荷、`option` match 臂解構、err 構造/tag=2 裝箱、ok 字面量、程序頂層陳述執行（M4-d 邊界）、內建函數調用、struct/vec 字面量、multi-out、defer/嵌套函數、TY-VOID（cg `OP-SHR` ashr 死代碼清理已於 s98 完成，§5.3.4.ea：h2m `>>` 自 s80 恆射 `OP-SHRU`=lshr、cg 刪 ashr 發射臂、cg-test 移位斷言 ashr→lshr 校正）。〔本段止於 s97；s98–s99n 與 2026-11-10／11-11 變更見下方 2026-11-12 快照。〕

---

**進度快照（2026-11-12，as-built 現況；含 B28 清償、`cg-test` 解鎖、M4-d 接線、`print` 降級、`...` 佔位陳述與字面量插值降級、值位塊匹配降級、`str` 相等/不等降級、解析器欄位尾註釋保真度修復後）**：M0／M1／M2 已完成（L2 全語料 655/655 SAME、L1 675/675 SAME 為 2026-10 歷史觀測）；M3 完成 M3-a 骨架（`drv.cmd-vet`＋`diag.no`）→ M3-b stdsig 表（`ck-sig.no`）→ M3-c 首族與 s82 詞法 ILLEGAL 報告族（§6 M3 列）。**M4 已進入中後端**：M4-a/b 骨架、M4-c 發射層（控制流／循環／字符串／拼接／多參調用／str 跨塊／vec／帶型別簽名／ALU·u64·f64 全族／option 載荷／struct 全族／RC 原語）已落地；`compiler/src` 現有 `h2m.no` 4,447／`mir.no` 481／`cg.no` 2,569／`cg-runtime.no` 531／`cg-rc.no` 180／`link.no` 53／`drv.no` 602／`ps.no` 10,071／`lx.no` 1,645／`tok.no` 413／`asp.no` 915。**M4-e `h2m` AST→MIR 降級已續推至 s99n（件號 54，§5.3.4.ea–.eo）**：s98（2026-11-08）清 cg `OP-SHR` ashr 死臂（h2m 自 s80 恆射 `OP-SHRU`=lshr、cg 刪 ashr 發射臂、cg-test 移位斷言校正）；s99–s99n（2026-11-09，14 節）補 struct 定義／欄位訪問／形參返回值／跨塊槽／跨函數／欄位型別（str·f64·嵌套·`[]i64`）／欄位 RC 取得與 scope-exit 釋放／vec 欄位就地索引；s99m 所有權 provenance（`ownn`·`ownv`·`rdval`·`rdown`·`retset`）＋撤除 `mem==1` 含 CALL 的整函數閘門；s99n 補 vec 半邊（`K-SLICE-LITERAL`⇒`OP-VECNEW`／`OP-VECPUSH`、`@vec_free`、`OP-VEC-FREE = 94`、三條所有權外流門禁、離線 ASan 4/4 無報告）。`a4b7c66f`／`0fbbe684`（11-10）分別扁平化 `asp.no` 規格表、重構 `h2m` struct lowering 與 ownership；`0e055e11`（11-11）重生 `asp.no`（`KIND-COUNT=74`／`STR-COUNT=191`／`INSTR-COUNT=315`，新增 `EmptyStatement`）並補 §5.3.4.ax 的 16B `%str-long` 警示。**門禁（`h2m-test` 6 紅為既有 s98 optmatch，其餘全綠）**：`h2m-test` **1080/1086**、`cg-runtime-test` **86/86**、`cg-str16-test` **41/41**（完整 `.ll` `opt -passes=verify` rc=0＋`clang` e2e 4/4）、`cg-test` **359/359**（⑦ 解鎖並校正 16B 斷言）、`drv-build-test` **63/63**（M4-d＋⑨ print＋⑩ 插值／`...`＋⑪ 值位塊匹配＋⑫ str 相等/不等斷言；`dump` 模式 367 行 `.ll` 過 `opt -passes=verify` rc=0、`clang` 執行 exit=42；`dump-print` 374 行（輸出 `42\nhi`）、`dump-interp` 389 行（輸出 `a=7 b=hi c=7`），皆過 `opt`＋`clang`，輸出逐位元組等於 oracle）⇒ **M4 四個文字門禁全綠**；其餘 L0 抽測見 §11 後 2026-11-12 追記。✅ **§11.2 B28 已於本日清償**：selfhost `%str-long` 已由 24B 同步為 16B `{ i32, i32, i8* }`，prelude／`@str_eq`／`@str_concat` 與 Go `emitPrelude` 逐字相同，`cg.no` 各 op 補齊 `zext`／`trunc`；`%option` 的 24B slot 未變、`?str` 仍 inline 但只佔前 16B（詳 §11 後 ⑥）；**⑦ 再解鎖 `cg-test.no` 並校正 16B 斷言**（詳 §11 後 ⑦）。✅ **⑧ M4-d 接線已於本日落地**：`h2m-lower-module` 合成 `@main`、新增 `link.no`（DR-2 調 clang）、`drv.cmd-build`／`cmd-run` 支援 `-o OUT FILE` 與 `FILE -o OUT` 雙序、`drv-build-test` 16/16、e2e `build`／`run` 與 Go oracle 同值（**exit=42**）（詳 §11 後 ⑧）。✅ **⑨ `print`／`eprint` 已於本日降級**：新增 `OP-PRINT = 95`（kind 8 種）、prelude 補 `@digits`／`@print_i64`／`@print_str`／`@eprint_*`／`@.nl`／`@.sp`（3,214 字元，prelude 總長 7,226→10,440）、`h2m-lower-print` 含值型別／插值擋板／語句位三條誠實門禁、`run` 預設落 `<TMPDIR>/noc-run-<pid>.out`（不再污染語料目錄）；**L4 全語料首度量測（169 檔，串行）**：真 SAME **2**（`ifelse.no`／`colon-loop.no`，本輪由 0 起增益）、空 SAME 4（`tagged-enum-*`，oracle 亦建不過）、DIFF 163 且**無靜默錯碼**（詳 §11 後 ⑨）。✅ **⑩ `...` 佔位陳述＋字面量插值已於本日降級**：`tok.no` 新增 `ELLIPSIS3 = 92`（與範圍運算子 `ELLIPSIS = 65` 分離，擋掉 `[0...n)` 的靜默合法化）、`lx.no` 三點貪婪、`ps.no` 建 `K-EMPTY-STATEMENT`、`h2m` no-op 臂消費（語料 **74 檔**含 `...`）；插值走「三檔分類 + 逐段 `OP-PRINT`」，無 spec 的 `{ident}` 與權威**逐位元組同結果**（`fmt-int(n,'')` 正文即 `n.to_str()`），`{name:spec}`／表達式字段／多實參模板形／`{{` `}}` 一律誠實門禁。量測：`rc==0` 檔 **2 → 4**（新綠 `for.no`、`guard.no`，皆以改前二進制復跑確認為 DIFF ⇒ 淨增益確為 +2）；全語料 unsup 總數 **11,857 → 11,436（−421，−3.6%）**，**86/169 檔**下降（詳 §11 後 ⑩）。✅ **⑪ 值位塊匹配（`r = { c -> v  -> d }`）已於本日降級**：`h2m-scan` 按 LetStatement 節點 id 合成結果槽 `@smv<id>` 並在 entry 統一 `OP-ALLOC`（**不在降級途中補 alloca**——否則迴圈體每迭代新攤一份棧）、`h2m-lower-surface` 加值位分支（逐臂 `OP-STORE`、匯聚 `OP-LOAD`），臂值非 `i64`／臂體非單表達式／`valueCtx` 未置位一律誠實門禁；`h2m-test` 1031/1037 → **1060/1066**、`drv-build-test` 42/42 → **53/53**；L4 真 SAME **4 → 5**（新綠 `build-mo.no`，唯該檔不印輸出 ⇒ 語義那一半由端到端對拍承擔）、全語料 unsup **11,436 → 11,354（−82，−0.7%）**、18/169 檔下降；⚠️ 同時記下 **4 檔 unsup 上升**（值位匹配強制 mem 模式 ⇒ `[]i64` 局部量首次需要槽）與 **B19 的鏈語義分歧**（權威側無兜底臂不短路，本輪不動）（詳 §11 後 ⑪）。✅ **⑫ `str` 相等/不等已於本日降級**：`h2m-lower-expr` 的 infix 分派補 `ok-e` 臂（`==`/`!=` 兩側皆 `TY-STR` ⇒ `OP-STEREQ`/`OP-STNEQ`，`dst` 記 `TY-I64`），**零改 `cg`／零改 `mir`**——兩 op 與 `@str_eq` 早已就位，缺的只是降級臂；同時補 `h2m-ty-of` 的 `str`×`str` 分支（`==`/`!=` ⇒ `TY-I64`、`+`/`-` ⇒ `TY-STR`）——**缺它則 str 比較/拼接只在 `mem==1` 掛**（同一份碼直線式能編、塞進 `cond -> …` 就 5 條 unsup，因槽寬推不出而 `h2m-slot-decl` 計 unsup）；`h2m-test` 1060/1066 → **1080/1086**、`drv-build-test` 53/53 → **63/63**、全語料 unsup **11,354 → 11,163（−191，−1.7%）**、**25/169 檔下降且 0 檔上升**（⑪ 曾有 4 檔上升）、自舉模組 unsup 合計 **2,456 → 2,368（−88）**（`ps.no` 1,268→1,182、`h2m.no` 154→148、`link.no` 24→22）；端到端 `e1.no`（四組 str 比較繞過 `print(bool)`）與權威**逐位元組相同**（詳 §11 後 ⑫）。**s105 修掉一個更底層的保真度缺口**：`ps-is-struct-def` 的「型別後終結符」只認 NEWLINE/COMMA/RBRACE/EOF，`COMMENT` 落進 fallback ⇒ **欄位帶 `;` 尾註釋的結構體整塊退回 `blockUnknown`、從未登記**（Go 的 `parser.nextToken()` 自行跳過 COMMENT，故其 `look()` 根本看不見 COMMENT；`ps-peek-at` 忠實回傳 ⇒ 兩側對「型別後面那個 token」判斷分歧）。修法是新增 `et == tok.COMMENT` 臂並**即時計數**（主迴圈 NEWLINE 臂不計數，只跳過會讓「每個欄位都帶尾註釋」的結構體得 `nfield==0` 仍判非結構體）。影響面：`ast.no` 的 `ast` 12 個欄位裡 3 個帶註釋 ⇒ 該結構體未入表 ⇒ `h2m-struct-find('ast')` 回 -1 ⇒ 155 個函式簽名被判 bad；修後 15 個自舉模組的簽名被拒 **250 → 166**、自舉模組**實際產碼函式數**（`define` 行）`ast.no` 3→8／`lx.no` 2→3；⚠️ 自舉模組 unsup 反而 **2,362 → 3,198**（簽名通了，函式本體才被嘗試，body 內每條不支援各記一條——判據必須同時看 `define` 行數），而**全語料 173 檔逐檔 `diff` 完全相同**（11,315 → 11,315、`unsup==0` 5 → 5，零回歸零增益）；`ps-test` **39/42 → 41/44**（詳 §11 後 ⑬）。**新的最高優先未了項**＝**`#` 模組導入**——⑫ 以臨時插樁量出 unsup 落在哪個 AST 節點型別的直方圖（`K-CALL-EXPRESSION` 611 條／`K-INFIX` 479／`K-IDENTIFIER` 338／`K-EXPRESSION-STATEMENT` 233／`K-LET` 139／`K-USE-STATEMENT` 37…），其中 611 條調用標記**全卡在「點號被調者」＝跨模組**（`cg-runtime.no` 350 條裡 296 條是 `b.push('…')`，而方法本體住在 `util/sb.no`），與 37 條 `K-USE-STATEMENT` 是同一塊；佐證：`noc build compiler` 目前 rc=0 卻只產出 34,632 位元組的空殼（執行 `version` 什麼都不印）⇒ 導入整條被忽略，這已是「模組能互相調用」前面唯一還空著的結構性缺口。其餘殘差：下標讀、`ok(...)` 條件臂、值位匹配的 str/vec 臂值、空 match 臂 `->` 與裸塊陳述 `{ … }`（⑬ 已釘到最小重現）、`[]T` 元素型別只有 `i64`（簽名側 20 條 `62:false`）、B19 的鏈語義裁決。M5–M8 ⬜ 未開始；`?str/?vec` 載荷、`option` match 臂解構、err 構造/tag=2 裝箱、ok 字面量、`print(bool)` 的 bool 型別碼、multi-out、defer／嵌套函數、TY-VOID、>24B 堆裝箱仍待續（§11 記帳 B4/B8/B11/B13/B14/B19/B26；B28 已清償、`cg-test.no` 已解鎖、M4-d 已接線、`print` 已降級、`...` 與插值已降級、值位塊匹配已降級、`str` 相等/不等已降級、解析器欄位尾 `;` 註釋保真度已修）。本文件為持續維護的活文檔——每完成一個里程碑即更新 §6 與本快照，故不再以文檔結束收尾


---

**進度快照（2026-11-15，**當時**最新；HEAD `571c658a` v0.4.24；2026-11-23 最新見附錄 C／§71）**：6② 端到端閘的 **S0→noc 層已達成**——修 `compiler/src/ck.no` 两处无注解算术实参（`hb+3`/`hb+10` 提取為 `#{overflow=wrap}` 局部變數，+4 行）後 `no build compiler` rc=0、產物 `version` 印 `noc v0.0.1-m0`；此前 rc=1 的根因是 v0.4.21 的 vec.push option 硬檢查點亮了 `?i64` 算術實參污染 aux-at 回值的潜在 bug（非 h2m 本體降級，推翻 ⑮ 判定）。門禁：`ck-test` 20/20、`h2m-test` **1085/1085**、前端/驅動/codegen 全綠（詳 ⑯）。⚠️ **DR-1 自舉定點仍未收**：S1 自編 S2 34,632 B 但 `version` 不印、S2→S3 無產物，仍擋在 h2m 函式本體降級（約 5,749 unsupported）——這是 M5/M6 的 h2m 能力擴張範疇，非本輪可跨層解決。pkg-* 四檔 abort 為預存 host codegen 缺陷。

**進度快照（2026-11-15 續，**當時**最新；HEAD `571c658a` v0.4.24；⑰ 偵察輪；2026-11-23 最新見附錄 C／§71）**：DR-1 第一道牆重新定位——實測證明 `drv.cmd-build` 只讀單檔，`fs.read-bytes(compiler 目錄)` 解析不出函式定義 ⇒ `h2m-synth-main` 合成空 main ⇒ 靜默產 34,632 B 假殼（rc=0、`version` 不印、`nm` 僅 29 個 runtime 符號）；S1 單檔降級能力正常（`exit(42)`→42、函式呼叫→7、`print("hi")`→印 hi），`#` 導入是清空 IR 的元凶（`main.no` 僅 2 條 `K-USE-STATEMENT` unsup 即被 `agg.unsup>0 -> r=""` 全清）。⇒ ⑯/⑮ 的「5,749 本體降級」為第二道牆且係 11-14 舊 cov 數字（現行 cov-measure abort 無法覆驗），非第一道牆。S0→noc 已達成不變（⑯）；noc→noc 定點留 A（cmd-build 接 pkg-ll 消假殼）／B（攻 M5/M6 本體）／C（僅記錄）三路徑決策，本輪選 C、未改原始碼（詳 ⑰）。

**進度快照（2026-11-23，**當時**最新；HEAD `d236a956` v0.4.29+；§71 收口輪；2026-11-26 最新見 §95–§100）**：`compiler/src` **16 檔＋`util/` 2 檔＝18 檔、46,960 行**；`compiler/tests` **18 套 `*-test.no`**＋5 個非門禁檔、`fixtures/` **70 檔**。**M4-e 已推至 s152**（§12 ㉜–§70），但 ⚠️ **現行工具鏈代次下自舉阻塞**：`no build compiler` **12 ERROR**、L0 **13 紅／5 綠**；同一份碼在 **v0.4.28 代次**（`tmp/s148/wt`，`d21fbb35`）下 **rc=0、17/18 綠**（§70 ④ 的綠燈證據即出自該代次）。**L5 與 S0→noc 在 HEAD 暫時不可重現**，须先移居 12 個 option 化站點（B30）。唯一的工具鏈獨立紅燈是 `ast-test` **43/48**（5 條 kind 期望過期，見 §71 ③）。詳 §71。
**2026-11-23 續（§72 補記，原文保留）：下一步 A／B 已完成**——12 站 option 化移居後
`no build compiler` **rc=0**、L0 **18/18 全綠**、S0→S1 制品 `tmp/s154/noc-s1`（`noc v0.0.1-m0`）；
`ast-test` 期望已校正為 74／56／67／38／42。**S1→S2 仍阻塞**，且分成兩層：層 1 `build` 未收
目錄（`drv.dispatch` 未接 `drv.build-package`／`drv.pkg-ll`），層 2 `drv.pkg-ll` 整包 **1877 unsup
（1737 直接 + 140 閉包剔除）**。詳 §72。

---


> 舊附錄 B（2026-10-09 的 `compiler/` 骨架代碼樣板）已原樣遷至 [`nolang-selfhost-history.md` §三](nolang-selfhost-history.md#hist-appb)；⑩–⑯ 亦在歸檔 §二，本文只保留 ⑰–㊿（s133）與 §51–§96（s134–s175＋工具鏈漂移適配）連續追記（**2026-11-23 校正：原文作「⑰–㉗」，落後 23 節**；**2026-11-26 校正：原列至 §71，現補至 §96**）。


---

## 12. 逐輪追記

> 本章早期里程碑——⑰–㊻、§①–§156（訖於 2026-11-28 的 §156）——已於 **2026-11-29** 逐字歸檔至 [`nolang-selfhost-history.md`](nolang-selfhost-history.md) 的「§12 逐輪追記」章，其中的 §编号 與交叉引用一併保留在原處。此處只保留最近 15 輪（§157–§171），新輪次自此向後追加。**註**：§157–§171 內的「行數自述」為本次遷移前的數字，已於 2026-11-29 逐行加註「遷移前」並校正「導覽／鏈條行」的行號描述（詳見各節行數自述）。

---
### 157. L2 殘留第二十一刀：`setDoc` 白名單——`ChanSendStatement` 不掛行前 Doc（join-parked 1→0）（2026-11-29 第五十八輪）

- **動因**：§156 收尾把 **`join-parked`**（單行 Doc 挂載對象，僅 1 行）列為優先小題。`tests/_known-deadlock/join-parked.no` 第 38 行的 `; Must NOT be reached…` 位於 `signal <- 1` 上一行，ctl 完全不印該 Doc，SUT 卻印在 `ChanSendStatement` 上——是全語料僅存的 1 行差異。
- **根因**：Go 的 `setDoc`（`src/parser/parser.go:1628-1699`）是**明確白名單**：`LetStatement`／`ReturnStatement`／`ExpressionStatement`／`BlockStatement`／`FunctionDefinition`／`ForStatement`／`Break`／`Continue`／`Use`／`Export`／`Enum`／`TaggedEnum`／`Interface`／`Struct`／`MultiAssign`／`UnwrapAssign`／`BlockMatch`／`TypeAlias`／`EmptyStatement`（同行另有特別規則）／`AnnotationStatement`／`ExternStatement`——**沒有 `ChanSendStatement`**。`ChanSendStatement` 雖內嵌 `CommentedNode`（dump spec 有 OP-COMMENTS，故有值即可印），但 parser 從未對它設 Doc。SUT 的 `ast.set-doc` 則為通用寫入，任何節點都能掛 ⇒ 多出 `Doc:` 一行。
- **本輪異動**（`compiler/src/ast.no`，重建 `tmp/notok/noc-s157`）：`set-doc` 增補 s157 註記——讀出 `d.kind`，若為 `asp.K-CHAN-SEND-STATEMENT` 則把值改寫為 0（清除既有值、語意同「無 Doc」）再寫回；其餘節點行為不變。此處置於 `ast` 模組而非 `ps.no`，因為 Go 的不變量屬「parser 不得對該型別設 Doc」，所有 `set-doc` 呼叫點（含臂體首陳述、區塊首陳述等）一并生效。
- **證據**：探針 `join-parked.no`（直接以 ctl／sut 指令對拍）修後 **逐位元相同**。無其他新探針需要：L2 全語料中此前的 2 檔殘留只剩它與 SIGSEGV 檔，故全量回歸即最直接的覆蓋。self-parse `noc-s157 ast compiler/src/ps.no` rc=0、**47,306** 行，與修前（`noc-s156i`）**逐位元相同**——本次只影響 Doc 附加，未改动 ps.no 原始碼，符合預期。smoke ctl／sut 皆 rc=0 輸出 42。
- **⚠️量測環境記註**：ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。本輪 SUT 為 `tmp/notok/noc-s157`（sha256 前綴 **`171f3a530d3c9915…`**、4,433,976 B、本地 mtime **Nov 29 04:30**）；工作樹新增 modified 檔為 `compiler/src/ast.no`。census 口徑為 positional diff-line。
- **收斂量測**：L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=363 sut_empty=0`（失敗集合 ctl=0／sut=1＝coro-basic SIGSEGV 基線既有）→ **SAME 362→363／DIFF 2→1**；**FIXED 1**（`tests/_known-deadlock/join-parked.no`，以 l2d↔s157-l2 `L2.tsv` 雜湊逐檔比對）、**REGRESSED 0**。per-file census：coro-basic **645**，join-parked 1→**0**，sum **646→645**；oracle 覆蓋 404,119 行、0 unknown（71/71）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（files=364、SAME=364／DIFF=0）。
- **Residuals**：**coro-basic 645**——`tests/coro-basic.no` sut rc=139 SIGSEGV（失敗集合 ctl=0／sut=1），自此為 L2 的**唯一** DIFF 檔。L2 侧再無其他 residual。
- **⚠️下一輪建議**：只剩 **`coro-basic` SIGSEGV**（645 行 residual，另案）。先把整檔最小化：抽出引發 rc=139 的部件（該檔語料含 `co`／`awy`／`join` 等協程組合），做二分刪減得到最小重現，再判是 self-hosted parser 的記憶體別名／釋放問題（參見 `ps.no` 檔頭 shallow-alias 守則與 RC=134 前例）還是 codegen／執行期問題。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9655** 行（§156 輪末為 9,643，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §156 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 158. L2 殘留第二十二刀：`co { ... }` 閉包解析——CO 臂改建 `BlockStatement → FunctionLiteral → CoExpression`（coro-basic SIGSEGV 139→0，DIFF 1→0）（2026-11-29 第五十九輪）

- **動因**：§157 收尾時 L2 僅剩 **`tests/coro-basic.no`** 一個 DIFF 檔（645 行、sut rc=139 SIGSEGV）。本輪依建議先最小化：抽出該檔的 `co`／`awy` 部件做二分刪減，取得最小重現後再判屬 parser 抑或 codegen／執行期問題。
- **根因**：最小重現為 `f = () { co { <至少一個 statement> } }`。同檔 `tokens`／`vet` 皆 rc=0，`build` 亦只報 `unsupported constructs`（M4-d SHS subset），**僅 `ast` dump 才 rc=139** ⇒ 問題在被 dump 的 AST，而非 parse 或 codegen。癥結：SUT `ps-parse-expr-prec` 的 CO 臂只做 `ps-bump` 後把後綴交給 `ps-parse-expr-prec(LOWEST)`，primary 位 `{` 落到 LBRACE 臂 ⇒ 建出 **StructLiteral**；Oracle（Go `src/parser/expr.go:361-379`）則走 `parseBlockStatement`，再包成**零參數 FunctionLiteral** 充當 `CoExpression.Call`。故 SUT 印出 `CoExpression > StructLiteral{type: , fields: 1}`；空體尚可輸出，非空體令 StructLiteral 的 KIDS 區讀到塊內陳述的錯位索引 ⇒ SIGSEGV。
- **本輪異動**（`compiler/src/ps.no`，重建 `tmp/notok/noc-s158`）：CO 臂新增 `is-blk = ps-peek(p) == tok.LBRACE` 分支——消耗 `{` 後 `body = ps-parse-block(t, p)`，接著 `ast.add(asp.K-FUNCTION-LITERAL)` 並以 `ast.set-sig(t, fl, 0, 0, 0)`／`ast.set-sig-extras(t, fl, 0, 0)` 宣告零泛型參數／零參數／零回傳值，再 `kid-add(fl, body)`；其後才 `ast.add(asp.K-CO-EXPRESSION)` 並 `kid-add(idx, fl)`，最後消費 `}`（同 Go）。構造順序恪守 §156 的 `ast.add` kid0 靜態基址守則：先建子樹、再建 parent、連續 `kid-add`。`asp.no` spec 亦核實：CoExpression 為 HDR＋CHILD(Call)，FunctionLiteral 為 HDR＋COMMENTS＋SIG＋CHILD(Body)。
- **證據**：探針 `m1`–`m7` 與 `min-clo`（含 `awy { co { ch <- seed; ch.close() } }`）在最終產物下 ctl↔sut **全部 SAME**；原 residual `noc-s158 ast tests/coro-basic.no` 由 **rc=139** 轉為 **rc=0**、**645 行**且與 ctl **逐位元相同**。另一組探針（`m8`、`b1`–`b6`）把 `co { ... }` 放在 `awy` 之外，ctl 因 Go 的 `E_CO_NOT_STATEMENT` 而 rc=1、SUT 缺乏該語法檢查故仍印 AST——記錄為既有 latent 缺口，非本輪範圍。
- **⚠️量測環境記註**：ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。本輪 SUT 為 `tmp/notok/noc-s158`（sha256 前綴 **`a3bdf4ab804cb4be…`**、4,433,976 B、本地 mtime **Nov 29 04:51**）。工作樹中與本輪相關的 modified 檔為 `compiler/src/ps.no`（另有平行會話的 modified 檔，均未更動）。census 口徑為 positional diff-line。
- **收斂量測**：L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **SAME 363→364／DIFF 1→0**；**FIXED 1**（`tests/coro-basic.no`，以 `tmp/s157-l2`↔`tmp/s158` 的 `L2.tsv` 雜湊逐檔比對）、**REGRESSED 0**。per-file census：coro-basic **645→0**、sum **645→0**；oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（files=364、SAME=364／DIFF=0）。self-parse：`noc-s158` 與 `noc-s157` 對**同一份（已修改的）`compiler/src/ps.no`** 輸出**逐位元相同**（census 0）；對 ctl 為 47,399 行 vs 47,476 行、census 350（長期既有 residual 家族，非本輪引入）。smoke ctl／sut 皆 rc=0、輸出 42。
- **Residuals**：**L2 全語料 DIFF=0**（364 檔全 SAME），corpus 側收官。尚存：① self-parse 對 ctl 的 350 行 difference（長期項，與本輪改動無關，待後續定位）；② 表達式位函式字面量 `(x i64) { ... }` 仍被 LPAREN 臂拆成 GroupedExpression＋BlockStatement（探針 `fl1`），語料未覆蓋，記為 latent；③ `co` 缺 `E_CO_NOT_STATEMENT`／`E_CO_NOT_CALL` 語法檢查。
- **⚠️下一輪建議**：L2 已清零，可擇一深入：定位 self-parse 的 350 行 difference（建議以 hunk 為單位二分），或補齊表達式位函式字面量（LPAREN 臂加 `isFunctionLiteral` 偵測，對照 Go `src/parser/expr.go:320-323` 與 `expr.go:2323` 的 `parseFunctionLiteral`），順便補 `co` 的語法檢查。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9667** 行（§157 輪末為 9,655，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §157 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 159. L2 殘留第二十三刀：self-parse 收官——`ps-preserve-wrap-stmt` 包裝閘門改用 `classifyBlockAtCurrent` 鏡像（census 350→0）（2026-11-29 第六十輪）

- **動因**：§158 收尾時 corpus 側 DIFF=0，唯一殘留為 self-parse 對 ctl 的 350 行 difference。本輪依建議以 hunk 為單位二分定位，並在定位途中一併處理同源缺陷。
- **根因**：兩處疊加。(a) `ps-is-cond-loop-prefix` 的 inner 掃描不追蹤括號深度，巢狀呼叫 `g(p, j)` 的逗號被誤當參數列分隔符，令 `(cond) {` 誤判成立（cl2／cl4／cl5），連帶大量 SUT AST 偏差。(b) `ps-preserve-wrap-stmt` 用 `ps-bm-scan`（depth-0 箭頭啟發式）充任 Go `classifyBlockAtCurrent()==blockMatch` 的包裝閘門；`f(x) == … ->` 型首臂在 Go 屬 blockIface（parser.go:828-832），不得包人工 BlockStatement，SUT 卻包了，arm body 內層裸塊因此多一層（cm10 重現），亦為該 residual 的唯一來源。改用型別鏡像後暴露 `ps-bm-block-shape` 的兩個缺口——IDENT/NIL 後接 IDENT/NIL（parser.go:1098-1130）與 default 分支的 depth-0 `->` 前視（parser.go:1131-1168）——一度使 `src/std/toml.no` 的臂體 `{ i + 2 < n && … -> … }` 回歸 DIFF，一併補齊後回正。
- **本輪異動**（`compiler/src/ps.no`；重建 `tmp/notok/noc-s159e`，中途候選 `noc-s159c`／`noc-s159d` 僅作回歸證據留存）：① `ps-is-cond-loop-prefix` 的 inner 掃描增括號深度計數（LPAREN++／RPAREN--），僅於 depth==1 收集 COMMA／IDENT／inner-cnt；② 新增 `ps-arm-doc` 並把 `ps-premerge-trailing` 的 `head` 由單條 str-id 改為註解群向量 `[]i64`，臂首多行 Doc 整群併入區塊尾註群最前（Go match.go:443 merged），修正多行 TrailingComments 只印首行；③ `ps-preserve-wrap-stmt` 包裝閘門 `ps-bm-scan` → `ps-bm-block-shape`；④ `ps-bm-block-shape` 補齊 IDENT/NIL×IDENT 綁定臂分支（tok3==RARROW⇒1；NEWLINE／RBRACE／HASH-LBRACE／ASSIGN／COMMA⇒0；其餘 15-token 掃描，含 `j < p.toks.len()` 邊界守衛）與 default 前視（算術／位元運算子、LBRACKET 走 `ps-arrow-scan-line(p, i + 1)`）。
- **證據**：探針相對 s158 基準由 DIFF 轉 SAME 者為 cl2／cl4／cl5（cond-loop）、cm6（多行 Doc）、cm10（包裝閘門）；最終 `noc-s159e` 下 cl1–cl5、cm2–cm10、d1–d5、e1–e2、m1–m7、min-clo、smoke-s159 全 SAME。self-parse `noc-s159e ast compiler/src/ps.no` 輸出 47,920 行（wc -l），與 ctl 逐位元相同（census hunks 0／lines 0）。
- **⚠️量測環境記註**：ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。本輪 SUT 為 `tmp/notok/noc-s159e`（sha256 前綴 **`10b15c75b68dcb4f…`**、4,434,024 B、本地 mtime **Nov 29 05:59**）。工作樹中與本輪相關的 modified 檔為 `compiler/src/ps.no`（另有平行會話修改的其他檔案，均未更動）。census 口徑為 positional diff-line。
- **收斂量測**：self-parse（對 ctl）§158 殘留 350 行 → 本輪 **0**；分階段為 111（17 hunks）→29（2）→0→3（新增 standalone 註解所致）→0。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **SAME 364／DIFF 0**，與 s158 基準逐檔雜湊比對 **FIXED 0／REGRESSED 0**（oracle 覆蓋 404,119 行、0 行 `<unknown>`，71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（files=364、SAME=364／DIFF=0）。smoke ctl／sut 皆 rc=0、輸出 42 且逐位元相同。過程資料：`noc-s159c` 首次改動的 L2 曾令 `src/std/toml.no` 轉 DIFF；`noc-s159d` 的 self-parse 一度殘 3 行（arm-body 內註釋群附著落差）；最終 `noc-s159e` 全部消融。
- **Residuals**：① `cm1`（`match tk { … }` 前接 LetStatement、臂有 3 行 Standalone Doc）——SUT 把 `match`／`tk` 拆成兩個 ExpressionStatement、註解落 TrailingComments 而非 arm Doc、warnings 少 1；s157／s158 已 DIFF，非本輪引入（另以最小變體 `tmp/s159/cm1m.no` 複核）。② `d6`——`cond -> {…}` 後接獨立 `-> y = 3`（缺 else 組），ctl rc=1（Go else-arm 必須成組檢查）、SUT 缺乏該語法檢查仍 rc=0。③ 表達式位函式字面量 `(x i64) { ... }`（fl1）仍被拆成 GroupedExpression＋BlockStatement。④ `co` 缺 `E_CO_NOT_STATEMENT`／`E_CO_NOT_CALL` 檢查（m8、b1–b6，ctl rc=1 而 SUT rc=0）。
- **⚠️下一輪建議**：優先追查 `cm1` 揭露的 statement 分派缺口——`match` 關鍵字在 LetStatement 之後未被識別，疑似 `ps-looks-eq-alias`／語句起始前視的交互，因為它同時牽動 arm Doc 附著與 warnings 計數；其次可補表達式位函式字面量（expr.go:320-323／2323）或 `co` 語法檢查。L3／L4 疆域本輪未跑。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9679** 行（§158 輪末為 9,667，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §158 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 160. statement 分派缺口收官：`match tk { … }` 棄用語法＋`expr { arms }` 裸 match 後綴（cm1 家族 DIFF→SAME）（2026-11-29 第六十一輪）

- **動因**：§159 列的首個 residual 為 `cm1`——`match tk { … }` 這種 Go 已棄用但仍接受的 `match` 前綴形制，SUT 無法識別，且該缺口同時牽動 arm Doc 附著與 warnings 計數。調查中發現同一根源的第二個暴露面：表達式位 `tk { arms }`（無冒號裸 match，探針 `v4`／`v5`）亦被漏接。
- **根因**：兩處疊加，皆因 SUT 未Mirror Go 的「前綴臂立即處理主體後的 `{`」這一步。(a) Go `stmt.go:82-84` 在 `case IDENT, TRUE, FALSE, NIL, MATCH, UNDERSCORE:` 內檢查 `currentToken==MATCH && peekToken==IDENT`，成立即 `nextToken()` 跳過 `match` 並交 `parseExpressionStatement`；SUT `ps-parse-stmt` 的巨型 `IDENT || MATCH` 臂只有各 `nxt-typ` 分支、無 MATCH 專屬分支，於是 `match` 被當成 name 建成 ExpressionStatement{Identifier{match}}，`tk {…}` 落為下一條語句且 `{` 無處附著（另生無主體 SurfaceMatch）。(b) Go `expr.go:113-190` 對 IDENT/IN/MATCH primary 在 `currentToken==LBRACE` 且無冒號時直接 `parseMatchExprFrom(leftExp)`，先記 `b9cf2s8p`（W_DEPRECATED_BRACE），失敗則 restoreState；SUT 後綴循環仅有 struct 臂（`ps-is-struct-lit`），裸 `{` 路徑完全缺失，仅存明示 `: {` 段（要求 COLON＋LBRACE）。
- **本輪異動**（`compiler/src/ps.no`；重建 `tmp/notok/noc-s160`）：① 後綴循環 struct 臂後新增裸 match 臂——守衛 `nt==LBRACE && ps-is-struct-lit(p)==0 && p.in-for-cond==0 && ast.kind-at(t,idx)==asp.K-IDENTIFIER && ps-bm-block-shape(p)==1`（`!CTX_FOR_COND` 對齊 Go；primary 的 IDENT/IN/MATCH 皆建 K-IDENTIFIER，故限定之，後綴成形的 Index/Dot/Call 主体依 Go 不附裸 `{`；`ps-bm-block-shape==1` 即 classifyBlockAtCurrent 的 blockMatch）；流程為存 `sv-pos` → `ps-bump` 消費 `{` → `ps-parse-match(t,p,subj-name,idx)` → 成功才 `ps-expect(RBRACE)`、`idx=mm`、`p.warn` +1（b9cf2s8p）、`handled=1`；失敗 `p.pos=sv-pos` 完整還原（同 Go restoreState），把 `{` 留給外層區塊語句／for 體。② `ps-parse-stmt` 巨型臂 `handled==0` 後新增 `tk.typ==tok.MATCH && nxt-typ==tok.IDENT` 分支：`ps-bump` 跳過 match 關鍵字、`idx=ps-parse-expr-stmt(t,p)`、`handled=1`。
- **證據**：探針 `cm1`、`cm1m`、`v1`–`v5`（`tmp/s160/v*.no`）在 ctl↔sut **全部 SAME**；`cm1` dump 逐位元相同（22 行），ctl 的 `Program{warnings: 1}`（b9cf2s8p）與臂尾 `Doc: // comment line one` 附著由 SUT 一致重現。既有探針組 cl1–cl5、cm2–cm10、d1–d5、e1–e2、m1–m7、min-clo 全 SAME；已知 latent（`d6`、`fl1`、`m8`、`b1`–`b6`）DIFF 狀態不變，無新增回歸。
- **⚠️量測環境記註**：ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。本輪 SUT 為 `tmp/notok/noc-s160`（sha256 前綴 **`08c7580eb42b7d30…`**、4,434,024 B、本地 mtime **Nov 29 06:37**）。工作樹中與本輪相關的 modified 檔為 `compiler/src/ps.no`（平行會話修改的其他檔案均未更動）。census 口徑為 positional diff-line。
- **收斂量測**：self-parse（`noc-s160 ast compiler/src/ps.no`）輸出 48,044 行，與 ctl **逐位元相同**（census 0；本輪新增程式使行數由 §159 的 47,920 增至 48,044，屬原始碼內容差異而非 AST 語義差）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0，程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① `d6`——`cond -> {…}` 後接獨立 `-> y = 3`（缺 else 組），ctl rc=1（Go else-arm 必須成組檢查）、SUT 缺乏該語法檢查仍 rc=0。② 表達式位函式字面量 `(x i64) { ... }`（`fl1`）仍被拆成 GroupedExpression＋BlockStatement。③ `co` 缺 `E_CO_NOT_STATEMENT`／`E_CO_NOT_CALL` 檢查（`m8`、`b1`–`b6`，ctl rc=1 而 SUT rc=0）。④ 新裸 match 臂只認 K-IDENTIFIER 主体，`f() {}`／`a.b {}` 等裸形依 Go 亦不附著，暫按舊行為；若未來語料出現此形制需再核。
- **⚠️下一輪建議**：① 補 `co` 的語法檢查（`E_CO_NOT_STATEMENT`／`E_CO_NOT_CALL`，先釐清 Go `src/parser/parser.go` 的觸發條件與錯誤碼格式，再於 `ps-parse-expr-prec` CO 臂或 vet 階段落地，消除 m8/b1–b6 的 ctl rc=1／SUT rc=0 落差）；② 或補表達式位函式字面量（Go `expr.go:320-323` 的 `isFunctionLiteral` 偵測與 `expr.go:2323` 的 `parseFunctionLiteral`，修 `fl1`）；③ L3／L4 疆域仍未跑，可擇輪執行。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9691** 行（§159 輪末為 9,679，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §159 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 161. `co` 語法檢查收官＋`ast` 失敗語意閘門（c0grp1aa／c0nostmt／c0notcal；m8、b1–b6 DIFF→SAME）（2026-11-29 第六十二輪）

- **動因**：§160 residual ③——`co` 僅能在 `awy { ... }` 內作為獨立語句進行呼叫，Go 有三條語法檢查（`E_CO_OUTSIDE_GROUP`／`E_CO_NOT_STATEMENT`／`E_CO_NOT_CALL`），SUT 全缺，探針 `m8`、`b1`–`b6`（`co { ... }` 於 awy 之外）與新撰 `c1`–`c7` 皆為 ctl rc=1、SUT rc=0。調查後進一步發現此落差被第二個缺口遮蔽：`drv.cmd-ast` 根本不讀 `ps-error` 收集器，不論收集幾條語法錯都照印 AST、rc 恆 0（相對地 `cmd-vet` 已有完整渲染）。
- **根因**：Go `expr.go:330-400` 的 CO 臂——`peek==DOT` 當模組名 Identifier；否則 ① `awaitGroupDepth==0` ⇒ `c0grp1aa`；② `!atStatementStart()` ⇒ `c0nostmt`；消費 co 後 `{` 走 `parseBlockStatement` 包 FunctionLiteral，非 `{` 則 `parseExpression(LOWEST)`，非 CallExpression ⇒ `c0notcal`。深度狀態由 `stmt.go:2489-2522`（awy 組 ++/--）、`decl.go:518-535` 與 `expr.go:2410-2435`（函式／函式字面量體歸零）、`expr.go:364-367`（co 閉包體歸零）共同維持；`atStatementStart`（`expr.go:87-107`）看前一 token 是否 NEWLINE／SEMICOLON／LBRACE／RBRACE／EOF／RARROW／COLON（COMMENT 由 `advanceCollect` 跳過，不計入）。SUT 先前只有 s158 的閉包構造、無任何檢查，且 `ast` 命令棄診斷於不顧，兩條缺口疊加。
- **本輪異動**（`compiler/src/ps.no`＋`compiler/src/drv.no`；重建 `tmp/notok/noc-s161`）：① `psst` 增 `awy-depth i64`（`new` 初始化 0）；② `ps-error` 拆出指定位置版 `ps-error-at(p,pos,msg,code)`（去重鍵 (ln,cl,msg) 不變，位置改取自指定的 co token，供解析後回定位）；③ 新增 `ps-at-stmt-start`（往回跳 COMMENT 後按 Go 清單判邊界，`p.pos==0` 視為檔案開頭）；④ CO 臂 `dot-after==0` 分支依序落三檢查——`awy-depth==0` ⇒ c0grp1aa、`ps-at-stmt-start(p)==0` ⇒ c0nostmt、`{` 形閉包與非 Call ⇒ c0notcal；閉包體進入前儲存／歸零／還原 `awy-depth`；⑤ AWY 陳述臂與表達式臂的 `{` 分支雙雙 inc/dec（失敗還原路徑不重複 dec）；⑥ `ps-parse-func`／`ps-parse-method-func` body 期歸零；⑦ `drv.cmd-ast` 在 `ps.parse` 後檢查 `ps-err-count`，>0 則逐條印 `Parse error: <basename>:line L, column C: msg [code]` 至 stderr、不印 AST、rc=1（對齊 `main.go:4608` 的 `filepath.Base` 與 4613 的格式），並新增 `drv.ast-basename`。
- **證據**：`c1`–`c7`（`tmp/s161/`）與 `m8`、`b1`–`b6` 在 ctl↔sut **全部 SAME**（rc 1→1，`c4` 0→0），且 stderr 逐字相同；訊息文字與錯誤碼由 ctl 實測逐字複製（`c2`／`c3` 雙層 c0grp1aa＋c0nostmt，`c6` 加 c0notcal）。既有探針 cl1–cl5、cm1–cm10、d1–d6、e1–e2、f1、fl1、m1–m8、min-clo、v1–v5、cm1m 中，除 **既存** residual `d6`／`fl1` 外全 SAME；全語料掃描 364 檔無任何 SUT 因新閘門而拒絕。
- **⚠️量測環境記註**：ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。本輪 SUT 為 `tmp/notok/noc-s161`（sha256 前綴 **`87d2d010b276cc8d…`**、4,450,712 B、本地 mtime **Nov 29 07:20**）。工作樹中與本輪相關的 modified 檔為 `compiler/src/ps.no`、`compiler/src/drv.no`（平行會話的修改均原樣保留、只追加不覆蓋）。census 口徑為 positional diff-line。
- **收斂量測**：self-parse（`noc-s161 ast compiler/src/ps.no`）輸出 48,335 行，與 ctl **逐位元相同**（census 0；行數由 §160 的 48,044 增至 48,335，屬本輪新增程式的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0，程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① `d6`——`cond -> {…}` 後接獨立 `-> y = 3`（缺 else 組），ctl rc=1、SUT 仍 rc=0（§160 已登錄，未動）。② 表達式位函式字面量 `(x i64) { ... }`（`fl1`）——新閘門把 SUT 的潛藏 E_GENERAL 表面化為 rc=1，ctl 則 rc=0，DIFF 仍存在（差異性質更誠實，數量不變）。③ `stmt.go:1401-1406` 的「賦值 RHS 為 CoExpression」補檢未做——`x = co f()`（同行）已被 at-stmt-start 攔下，但 `x =\n    co f()` 換行寫法 at-stmt-start 判為合法語句起點而漏檢；語料尚無此形制。④ 新裸 match 臂只認 K-IDENTIFIER 主體（§160 residual ④）不變。
- **⚠️下一輪建議**：① 補表達式位函式字面量（Go `expr.go:2278-2320` 的 `isFunctionLiteral` 偵測＋`expr.go:2323` 起的 `parseFunctionLiteral`，修 `fl1`）；② 或補 `stmt.go:1401-1406` 的換行賦值 co 邊角；③ L3／L4 疆域仍未跑，可擇輪執行。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9703** 行（§160 輪末為 9,691，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §160 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 162. 表達式位函式字面量收官（`isFunctionLiteral`／`parseFunctionLiteral`；fl1 FIXED、fl2–fl13／g1–g5 SAME）（2026-11-29 第六十三輪）

- **動因**：§161 residual ②——`(x i64) { ... }` 這類**表達式位函式字面量**尚未實作，`fl1` 在 §161 的 `ast` 診斷閘門下由「潛藏 E_GENERAL」表面化為 ctl rc=0／SUT rc=1 的 DIFF。
- **根因**：Go `expr.go:2278-2320` 的 `isFunctionLiteral` 以 saveState 純 lookahead 判斷 LPAREN 是否開頭為字面量（`()`＋`{`、首段 IDENT＋次段 IDENT、掃至 RPAREN 途中不得有 `infixOperators`／RARROW／ASSIGN、RPAREN 之後需 LBRACE），再由 `expr.go:2323-2435` 的 `parseFunctionLiteral` 建 `FunctionLiteral{Params, Body}`；SUT 的 `ps-parse-expr-prec` LPAREN 臂只有 GroupedExpression 路徑，於是 `(x i64)` 被拆成 `Identifier{i64}`，隨後的 `{}` 再被讀成 StructLiteral。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s162`）：① 新增 `ps-is-func-lit`（不消費的 lookahead，條件同上；以 `ps-op-prec>0` 即 Go `infixOperators` 集合）；② 新增 `ps-parse-fl-param`——型別分支採 Go 的**手動窄式**（僅 CHAN／IDENT／`**` 開頭；IDENT 不吞 `.` 後綴），命中才交 `ps-parse-type`（`str-type=1`），故 `[]T`／`?T` 等「一般參數接受但字面量不接受」的形狀與 Go 同步落到 `i0q22lpt`；子樹先建、Parameter 後 `ast.add`；③ 新增 `ps-parse-fn-literal`——消費 LPAREN、參數圈（COMMA 續接、RPAREN 停）、body 期 `awy-depth` 歸零（`expr.go:2413-2416`）、可選 RBRACE 消費；建 `K-FUNCTION-LITERAL`後 `set-sig(0,np,0)`／`set-sig-extras(0,0)`，再連續 `kid-add(params…, body)`；④ LPAREN 臂以 `is-fl = ps-is-func-lit(p)` 分流，失敗才走原 Grouped 路徑；⑤ 新增 `ps-tok-str-go`——以 Go `TokenType.String()` 的裝飾名（`NAME(<lit>)`，如 `RPAREN())`／`LBRACKET([)`）渲染新診斷，與 `tok.name` 的純名（tokens dumper 口徑，`lx-fmt` 依賴它而不可改）分流。
- **證據**：`fl1`（`tmp/s158/`）DIFF→**SAME**（與 ctl 的 AST dump 逐位元相同）；新撰 `fl2`–`fl13`、`g1`–`g5`（`tmp/s162/`）與 ctl **全部 SAME**（rc＋stdout；覆蓋 `()` 空參、`(a,b)` 無型別、`chan[i64]`、`**i8`、`i64*` 後綴正規化、`(a)` 零型別參數、`(a i64,)` 尾逗號 `obx5vjjv`、`[]T`／`?T` 拒答、RBRACE／RBRACKET／INT 等錯誤位）；新診斷的**第一條** stderr 與 ctl 逐字相同（`roqeis8q`／`i0q22lpt` 的 `got X instead` 經 `ps-tok-str-go` 呈現）。
- **⚠️量測環境記註**：ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。本輪 SUT 為 `tmp/notok/noc-s162`（sha256 前綴 **`4b998e730f1cc9ab…`**、4,450,920 B、本地 mtime **Nov 29 08:06**）。工作樹中與本輪相關的 modified 檔為 `compiler/src/ps.no`（平行會話的修改均原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s162 ast compiler/src/ps.no`）輸出 49,001 行，與 ctl **逐位元相同**（census 0；§161 為 48,335，+666 屬本輪新增程式的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0，程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。FIXED 1（`fl1`）／REGRESSED 0。
- **Residuals**：① **grouped-`{` 附著缺口**（既存、非本輪引入）：`fl4`（`(*i8) {`）、`fl10`（`(p *i8) {`）、`e1`／`e4` 於 ctl 由 call 解析器報 `j1onng8y`，SUT 把 `grouped {` 讀成 StructLiteral（`noc-s161` 同樣 DIFF）；② **let-alias 缺口**（既存）：`fl6` 的 `x = (a < b)` 在 ctl 為 `LetStatement{GroupedExpression}`，SUT 走 `name = (` 的函式型別 alias 成 `TypeAlias`；③ 新錯誤之後的 **follow-on 級聯**仍用 `E_GENERAL`（`g1` 多出一條、`g4`／`g5` 第二條錯誤碼不同），且**既有**診斷（非本輪新增者）對標點仍用 `tok.name` 純名（如 grouped 錯訊息 `got RBRACKET` 而非 Go 的 `RBRACKET(])`）；④ §161 residual ③（`stmt.go:1401-1406` 換行賦值 `co` 補檢）與 `d6` else-arm、裸 match 主體限 K-IDENTIFIER 照舊。
- **⚠️下一輪建議**：① 補 `stmt.go:1401-1406` 的換行賦值 `co` 邊角（`x =\n    co f()` 目前 at-stmt-start 誤判為合法語句起點）；② 或收斂 grouped-`{` 與 let-alias 兩缺口（fl4／fl6／fl10／e1／e4）；③ L3／L4 疆域仍未跑，可擇輪執行。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9715** 行（§161 輪末為 9,703，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §161 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 163. 賦值 RHS co 補檢收官（`ps-reject-co-value`；n2–n4／p1／p6–p9／p14 FIXED、stderr 逐字、L2 持平）（2026-11-29 第六十四輪）

- **動因**：§162 residual ④之一——Go `stmt.go:1401-1406` 的「賦值 RHS 為 CoExpression」補檢未做，`x =\n    co f()` 換行寫法在 SUT 仍 rc=0。
- **根因**：`ps-at-stmt-start` 對「co 在下一行」回 1（上一個非 COMMENT token 是 NEWLINE），expr 層三檢查全放過；Go 則在 `parseLetStatement` 解析完 value 後補「`stmt.Value` 是直接 `*CoExpression`」。⚠️ 僅限**直接 value**：`x = 1 +\n co`、`x = f(\n co)`、索引標靶、多重指派的 stmt.Value 都不是 CoExpression，Go 不補檢（p2／p4／p11／p12 ctl rc=0），故不可用 `val-ctx` 全域攔。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s163`）：① CO 臂兩路徑（`co { … }` 閉包與 `co f(…)` 呼叫）建 `K-CO-EXPRESSION` 後把 co token 下標寫進 s0——`dump.go:492-496` 只印 HDR＋CHILD(Call)，不讀純量槽，故 `no ast` 輸出不變；② 新增 `ps-reject-co-value`——`val.kind==K-CO-EXPRESSION` 時以 s0 定位發 `c0nostmt`；③ 接入六處 LetStatement 直接 value：`ps-parse-let`（未標註賦值）與明示型別五臂（NamedType／`[N]T`／`[K]V`／`[]T`／`?T`），皆在 `ps-parse-expr` 後、pipeline 包覆前。刻意**不**接 `ps-parse-multi-assign`、`?=` 解箱、`[N]=` 推斷陣列表、索引／點目標 AssignExpression。
- **證據**：新撰探針 n1–n4／p1–p18（`tmp/s163/`、`tmp/s163/p/`）——新 SUT 17 SAME／1 DIFF；相對 `noc-s162` 的 12 SAME／10 DIFF，**FIXED 9**（n2–n4／p1／p6–p9／p14）、**REGRESSED 0**。所有錯誤探針 stderr 與 ctl 逐字相同（含 p13 內層 col18＋外層 col13 兩條順序，及同線 n1 的 (ln,cl,msg) 去重為一條）。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s163`（sha256 前綴 **`e412c350a4611051…`**、4,450,984 B、本地 mtime **Nov 29 08:29**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s163 ast compiler/src/ps.no`）輸出 49,097 行，與 ctl **逐位元相同**（census 0；§162 為 49,001，+96 屬本輪新增 helper 與呼叫點的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① **p5**——`x ?=` 的「函式需有 option 型結果參數」語意檢在 SUT 缺失（ctl rc=1、SUT rc=0），`noc-s162` 已如此，非本輪引入；② grouped-`{`（fl4／fl10／e1／e4）與 let-alias（fl6）照舊；③ g1／g4／g5 的 follow-on 級聯（§162 residual ③）照舊；④ `d6` else-arm 照舊。
- **⚠️下一輪建議**：① 收斂 grouped-`{` 與 let-alias 兩缺口；② 或清 p5 的 `?=` option-result 語意檢；③ L3／L4 疆域仍未跑，可擇輪執行。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9727** 行（§162 輪末為 9,715，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §162 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 164. grouped-`{` 與 let-alias 收斂（`ps-fn-alias-*` lookahead 狀態機、`ps-parse-ftype-param` DOT 分支、`ps-struct-base-ok`、`ps-is-binary-op`；19 FIXED／0 REGRESSED）（2026-11-29 第六十五輪）

- **動因**：§163 residual ②——grouped-`{`（fl4／fl10／e1／e4）與 let-alias（fl6）兩缺口仍未收；本輪量測再收窄出同族的 r1–r3／r5／s5–s8／u1。
- **根因**：① Go `parseStructLiteral`（`expr.go:2170-2190`）只接受 `*Identifier`／`*DotExpression` 作 StructLiteral 基底，SUT 後綴 `{` 附著無條件成立 ⇒ `(p *i8) {` 被讀成 StructLiteral（ctl 報 `j1onng8y`）；② Go `isFunctionTypeAlias` Step 2（`type.go:440-455`）以 `parseFunctionType` **試解析**內容，SUT 只有 `ps-fn-alias-shape` 的純括號結構＋黑名單式檢查——黑名單不能拒 `*`（指標型別合法），亦不認點號型別名（`(a.b.c)` 被拆成三參數）；③ Go `parseExpression` 的 default 臂（`expr.go:430-438`）對二元運算子起首報 `m0db1nfx`，SUT 靜默略過 ⇒ `x = (*i8)` 成 `InfixExpression{op:*}`＋nil 運算元且 rc=0。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s164`）：① `ps-fn-alias-inner-ok` 由黑名單改寫為**不消費 token** 的 lookahead 狀態機——`ps-ft-scan-brackets`（`[ … ]` 內文白名單）、`ps-ft-ptype`（`?`／`&`／`*`／`**` 前綴、`chan[T]`、`[N]T`／`[]T`、`IDENT(.IDENT)*`、匿名 fn 型別一律失敗）、`ps-ft-entry`（首段須 IDENT／IN，次段型別僅在 IDENT／`[`／`chan`／`?` 時展開）、`ps-ft-list`（entry 間只容 COMMA／RPAREN），主入口 `{name} = (params)` 後接可選結果群；② `ps-parse-ftype-param` 新增 DOT 分支收限定型別名，裸 IDENT 臂條件排除 DOT；③ 新增 `ps-struct-base-ok`（基底須為 `K-IDENTIFIER`／`K-DOT-EXPRESSION`）接入後綴 LBRACE 附著；④ 新增 `ps-is-binary-op`（鏡像 `parser.go:326-335`）接入 expr-prec default 臂。
- **證據**：探針矩陣（`tmp/s164/p`／`tmp/s164/q`／`tmp/s162`）相對 `noc-s163` **FIXED 19／REGRESSED 0**：q2–q5／q7、r1–r3／r5、s5–s8、u1、fl4／fl6／fl10／e1／e4 全數 DIFF→SAME；q6／r4／s1–s4／s9–s13／t1／g1／g4／g5 維持 SAME。新舊診斷第一條 stderr 位置相同（r1／r3／s5–s8／u1 逐字相同；fl10／e1／e4 同位同文但代碼仍 `E_GENERAL`、token 名未裝飾）。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s164`（sha256 前綴 **`99da60442a5c8c18…`**、4,451,304 B、本地 mtime **Nov 29 09:12**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s164 ast compiler/src/ps.no`）輸出 50,032 行，與 ctl **逐位元相同**（census 0；§163 為 49,097，+935 屬本輪新增 helper 與呼叫點的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① **q1** 既存缺口（非本輪引入）——函式字面量 body 的 `ExpressionStatement{nil}` 未被 SUT 產出（ctl dump 多一行）；② `r1`／`r3`／`s8` 的 follow-on 級聯：ctl 有 3 條（`m0db1nfx`＋`5qjs01mp`＋`3ei0a0o0`），SUT 僅第一條，rc 與 stdout 已對齊；③ fl10／e1／e4 的錯誤碼仍 `E_GENERAL`、token 名未用 Go 裝飾形（`LBRACE` vs `LBRACE({)`，見 §162 residual ③）；④ p5 的 `?=` option-result 語意檢缺失照舊；⑤ g1／g4／g5 的 stderr 殘差照舊。
- **⚠️下一輪建議**：① 清 p5 的 `?=` option-result 語意檢；② 或補 `r1` 族缺 operand 的 follow-on 級聯（`expected right parenthesis`／`expected expression, got nil instead`）；③ L3／L4 疆域仍未跑，可擇輪執行。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9739** 行（§163 輪末為 9,727，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §163 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 165. `?=` option-result 語意檢（`l86f91me`；p1–p6／p9／p12 FIXED、抑制探針全數 SAME、REGRESSED 0）（2026-11-29 第六十六輪）

- **動因**：§164 residual ④——Go `lowering.go:7076-7085` 的「`?=` 必須身處帶 option 型結果參數的函式」檢查在 SUT 缺失（探針 p5：ctl rc=1、SUT rc=0）。
- **根因**：UAS（UnwrapAssignStatement）降到 nil/err 傳播臂時，若 `resultName == ""`（且 `uas.DeprecatedOp == ""`）即 `saveErrorf("l86f91me", …)`；`resultName` 優先取最近塊 match 的 `blockMatchSubject`（`bmExpander.expandUnwrap` 設定，僅涵蓋塊 match 主體的子樹），否則取 `curFuncDef.Results` 第一個 `ty.IsOptionRaw` 選項型結果參數名。SUT 既有 `p.cur-res`（`ps-d9-find-result` 設定、離開 body 還原）即第二來源，缺的是「兩來源皆空即報錯」。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s165`）：① Identifier-LHS 分支（`nxt-typ == tok.QUESTION-ASSIGN`）消費 IDENT 後以 `?=` token 位置（`qa-pos`）發 `l86f91me`；② Target 形分支（`ps-parse-expr-prec` 的 ASSIGN／QUESTION-ASSIGN 臂，Dot／Index 左值）同一訊息，位置取當前置 `p.pos`；兩處條件皆為 `p.cur-res == '' && p.bm-body == 0`（`p.bm-body` 為 s151 既有旗標＝塊 match 主體／臂內，該處理論上不降糖）。③ **診斷丟棄**：`ps-parse-brace-stmt` 的推測性裸 match 嘗試（`ps-bm-scan` → `ps-parse-bare-match`）失敗還原時，把期間新增的 `e-ln／e-cl／e-msg／e-code` 截回 `em0`——鏡像 Go `parseBlockMatchTail` 的 `diagMark`／`discardDiagnosticsRecordsSince`（`stmt.go:2477-2493`）；否則「區塊實為 BlockMatchStatement」的主體一定會被猜測期流出的偽 `l86f91me` 污染。
- **證據**：探針 p1–p12（`tmp/s165/p/`）對 ctl 全數 SAME（rc＋完整 stderr）；相對 `noc-s164` **FIXED 7／REGRESSED 0**（p1／p2／p4／p5／p6／p9／p12），p3／p10／p11 本就 SAME（帶 option 結果的合法 `?=` 不誤報），p7／p8 維持既存 d9 降糖 AST 落差（rc 0/0、stderr 相同）。抑制行為探針（`tmp/s165/q/`、`tmp/s165/q2/`）相對 `noc-s164` 再 FIXED 6（b2／b3／d3／d5／d8／d9）；新撰 b4／b5／c1／c2／d4（ctl rc=0 的 BlockMatchStatement 主體）與 f1–f4（臂區、巢狀塊 match、函式字面量、退化形）全數 SAME。所有新錯誤的第一條 stderr 與 ctl 逐字相同（含 p6 內層行列）。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s165`（sha256 前綴 **`020dea3619578b9f…`**、4,451,304 B、本地 mtime **Nov 29 09:53**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s165 ast compiler/src/ps.no`）輸出 50,093 行，與 ctl **逐位元相同**（census 0；§164 為 50,032，+61 屬本輪新增程式的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋；`tree-map.no`／`tree-set.no` 由 DIFF 轉 SAME）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。回歸組（`tmp/s164` 的 p／q、`tmp/s162` 的 e／fl／g、`tmp/s163` 的 p）相對 `noc-s164` REGRESSED 0，並多 FIXED 1（`s163/p/p5` 的 `x ?=\n co g()`）。
- **Residuals**：① 抑制以 `p.bm-body`（塊 match 主體＋臂區）近似 Go 的 `blockMatchSubject`，未建模 `expandBlockMatch` 的邊界規則（主體內遇巢狀 `FunctionDefinition`／`BlockMatchStatement` 不遞迴）——靜態構造的 f1–f4 皆 SAME，但邊界組合未窮舉；② p7／p8 的 d9 降糖 AST 落差（rc 0/0；ctl 45／46 行、SUT 13／14 行，§151 遺留）照舊；③ q1 既存 body `ExpressionStatement{nil}`、r1 族 follow-on 級聯、fl10／e1／e4 的 `E_GENERAL`／token 名、g1／g4／g5 stderr 殘差（§164 residual ①②③⑤）照舊；④ 僅涵蓋 `DeprecatedOp == ""` 的 UAS——複合賦算降糖而來的 UAS 在 Go 不發此訊，SUT 亦未觸發（尚無探針）。
- **⚠️下一輪建議**：① 補 `DeprecatedOp != ""` 形的「不發 l86f91me」分支（若語料出現複合賦算 `?=` 傳播）；② 或收斂 r1 族缺 operand 的 follow-on 級聯（`expected right parenthesis`／`expected expression, got nil instead`）；③ L3／L4 疆域仍未跑，可擇輪執行。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9751** 行（§164 輪末為 9,739，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §164 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 166. `expr-prec` default 臂消費語意（r1 族 follow-on 級聯收官；FIXED 47／REGRESSED 0）（2026-11-29 第六十七輪）

- **動因**：§164 residual ②——`x = (*i8)`（r1／s8）與 `apply((*i8))`（r3）在 ctl 有 3 條 diagnostics（`m0db1nfx`＋`5qjs01mp`＋`3ei0a0o0`／`j1onng8y`），SUT 僅第一條；§165 residual ③續列，建議②指名收斂。
- **根因**：SUT 的 default 臂只 `ps-error(m0db1nfx)`，**不消費 token、不中止**——該運算子隨後的中綴迴圈照樣綁成 `InfixExpression{nil, right}`（`kid-add(node, idx)` 的 `idx` 為 0），使 grouped 的 rparen 檢查與 let 的 nil 級聯都被繞過；終止符不消費則令 `x = )` 的 nil 級聯落在 `)` 位（1:5）而非 Go 的換行位（2:0）。Go `expr.go:429-441` 的 default 臂是「報錯後**無條件** `nextToken()` 再 `return nil`」，且 `nextToken` 在 EOF 上是 no-op。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s166`）：① default 臂改為鏡像 Go——二元運算子起首報 `m0db1nfx` 後 `ps-bump`（僅在 `peek != EOF` 時前進）並裸 `return`（回傳型 i64 ⇒ 回 0），跳過後綴／中綴／三元／賦值尾段；② grouped 的 `expected right parenthesis…` 由 `E_GENERAL`＋`tok.name` 改為 `5qjs01mp`＋`ps-tok-str-go`；③ `ps-parse-let` 的 `expected expression, got nil instead` 由 `E_GENERAL` 改為 `3ei0a0o0`；④ call-arg 的 `expected comma or right parenthesis…` 由 `E_GENERAL`＋`tok.name` 改為 `j1onng8y`＋`ps-tok-str-go`。
- **證據**：探針矩陣（`tmp/s162`／`tmp/s163`／`tmp/s164`／`tmp/s165`／`tmp/s166` 共 180 支）相對 `noc-s165` **FIXED 47／REGRESSED 0**：r1–r3／s8／t2–t4／t6／v1–v4／v6–v9／w1–w4／z3–z6／q1–q8（`s166`）與 `fl4`／`fl10`／`e1`／`e4`／`g1`／`g2` 全數 DIFF→SAME（rc＋stdout＋完整 stderr 逐字相同）；其中 `fl10`／`e1`／`e4` 連帶收斂 §164 residual ③ 的錯誤碼與 token 名（`j1onng8y`、`LBRACE({)`），`z3`（`x = (@)`）隨 consume 語意同化為 `GroupedExpression{nil}` 零診斷而與 ctl 一致。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s166`（sha256 前綴 **`4ed6419876ac74ba…`**、4,451,304 B、本地 mtime **Nov 29 10:57**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s166 ast compiler/src/ps.no`）輸出 50,118 行，與 ctl **逐位元相同**（census 0；§165 為 50,093，+25 屬本輪新增程式的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① `x = ({ 1)`（z1）——Go 把 `{ 1)` 歸為 blockMatch（`classifyBlockAtCurrent` 的 tok1=INT，`parser.go:827-835`）走 `parseBareMatchExpr`，SUT `ps-bm-scan` 不認此形而只吃 `{`，事後 rparen 誤報（ctl rc=0 且為 `GroupedExpression{nil}`）；② g4／g5／s5／v5 的 follow-on 級聯（`tlwmf1le`／`oswu0as1`／`venvcq6s` 等，§162 residual ③）照舊；③ q1（`s164/p`）既存 body `ExpressionStatement{nil}` 未被 SUT 產出（ctl dump 多一行）；④ p7／p8／d10 的 d9 降糖 AST 落差照舊；⑤ `ps-skip-trivia` 入口連 COMMENT 一併吞的差異（§5.3.4.ap）照舊。
- **⚠️下一輪建議**：① 收斂 z1 的 `{` 裸 match 誤判（擴大 `ps-bm-scan` 對 INT／FLOAT／STRING 等起首的 blockMatch 判定，鏡像 `classifyBlockAtCurrent:827-835`）；② 或清 g4／g5／s5／v5 的 follow-on 級聯；③ L3／L4 疆域仍未跑，可擇輪執行。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9763** 行（§165 輪末為 9,751，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §165 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 167. `nil` 主詞後的解析延續語意（g4／g5／s5 follow-on 級聯收官；FIXED 4／REGRESSED 0）（2026-11-29 第六十八輪）

- **動因**：§166 residual ②——`apply((a []i64) {`（g4）、`(a ?i64)`（g5）與 `a = (v Vec<i64>)`（s5）在 ctl 各有 1 條 SUT 缺席的 follow-on 診斷（依次為 `tlwmf1le`／`oswu0as1`／`venvcq6s`）；§166 的「下一輪建議」②指名收斂此級聯。
- **根因**：三者共同根因＝**nil 主詞（primary 失敗）後的解析延續語意缺失**——Go 在 primary 回 nil 後仍走完後綴迴圈、中綴迴圈與主尾檢查，併發 follow-on 診斷；SUT 則過早停止或消費過多：① 後綴 `[...]` 臂在缺少閉合時仍消費 `]`（g4）；② 三元缺 `:` 時靜默略過而非報 `oswu0as1` 並回 nil（g5）；③ 中綴右運算元回 nil 時靜默 `go=false`，不報 `venvcq6s`（s5）。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s167`）：① 新增 `ps-is-cast-type`（鏡像 `isPostfixCastType` 的 18 個內建型別名，`expr.go:841-850`）；② 後綴 LBRACKET 臂改成只在確為 `]`／`)` 時消費閉合（鏡像 `parseSliceExpression`，`expr.go:1947-1949`）；③ 中綴迴圈 `right <= 0` 分支補 `venvcq6s`（於運算子 token 下標，`expr.go:1002-1015`）；④ 三元缺冒號補 `oswu0as1` 並 `idx=0;return`（`expr.go:1036-1040`）；⑤ 函式尾新增 `tlwmf1le` 尾綴 cast 禁制（`expr.go:776-788`）並吞掉型別 token。三處診斷座標一律交 **token 下標** 給 `ps-error-at`（非 ln/cl 打包值；首次重建曾因誤傳打包座標而報成 0:0，已修正）。
- **證據**：探針矩陣（`tmp/s162`／`tmp/s163`／`tmp/s164`／`tmp/s165`／`tmp/s166` 共 180 支）相對 `noc-s166` **FIXED 4／REGRESSED 0**：g4／g5／s5／v5 全數 DIFF→SAME（rc＋stdout＋完整 stderr 逐字相同）；其中 g4 得 `i0q22lpt`(1:10)＋`tlwmf1le`(1:12)，g5 得 `i0q22lpt`(1:10)＋`oswu0as1`(1:14)，s5 得 `i0q22lpt`(1:11)＋`venvcq6s`(1:15)，v5 由 §166 的殘留轉 SAME。殘餘 5 支為既有族（q1／p7／p8／d10／z1）。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s167`（sha256 前綴 **`4149233ae3a7bf45…`**、4,451,368 B、本地 mtime **Nov 29 11:34**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s167 ast compiler/src/ps.no`）輸出 50,394 行，與 ctl **逐位元相同**（census 0；§166 為 50,118，+276 屬本輪新增程式與診斷分支的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① `x = ({ 1)`（z1）——Go 把 `{ 1)` 歸為 blockMatch（`classifyBlockAtCurrent` 的 tok1=INT，`parser.go:827-835`）走 `parseBareMatchExpr`，SUT `ps-bm-scan` 不認此形而只吃 `{`，事後 rparen 誤報（ctl rc=0 且為 `GroupedExpression{nil}`）；② q1（`s164/p`）既存 body `ExpressionStatement{nil}` 未被 SUT 產出（ctl dump 多一行）；③ p7／p8／d10 的 d9 降糖 AST 落差照舊；④ `ps-skip-trivia` 入口連 COMMENT 一併吞的差異（§5.3.4.ap）照舊。g4／g5／s5／v5 的 follow-on 級聯已於本輪收官。
- **⚠️下一輪建議**：① 收斂 z1 的 `{` 裸 match 誤判（擴大 `ps-bm-scan` 對 INT／FLOAT／STRING 等起首的 blockMatch 判定，鏡像 `classifyBlockAtCurrent:827-835`）；② 或清 q1 的 body nil 落差；③ L3／L4 疆域仍未跑，可擇輪執行。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9775** 行（§166 輪末為 9,763，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §166 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 168. `ps-bm-scan` 的字面量起首判定（z1 `{` 裸 match 誤判收官；FIXED 1／REGRESSED 0）（2026-11-29 第六十九輪）

- **動因**：§166 residual ①／§167「下一輪建議」①——`x = ({ 1)`（z1）在 ctl 為 rc=0、零診斷的 `GroupedExpression{nil}`，SUT 卻在 INT 位誤報 `5qjs01mp`＋`3ei0a0o0`。
- **根因**：Go `classifyBlockAtCurrent`（parser.go:834-835）對 tok1∈{INT, FLOAT, STRING, CHAR, REGEX, TRUE, FALSE} **直接回 blockMatch**（與是否出現箭頭無關）；SUT 的 `ps-bm-scan` 只有「同行 depth-0 箭頭掃描」與 `IDENT : {` 兩條管道，literal 起首的殘缺形（`{ 1)`）摸不到箭頭 ⇒ 判非 match ⇒ primary LBRACE 臂只吃 `{` 回 nil，grouped 臂遂於 INT 位誤報。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s168`）：`ps-bm-scan` 取得 i／j／k 後新增 literal 前視——`i < toks.len() && tok(i)∈{INT, FLOAT, STRING, CHAR, REGEX, TRUE, FALSE}` ⇒ `yes=1`，鏡像 Go 的型別分類；新支排在既有 lbl／excl／箭頭掃描之前，後續分支不覆寫 `yes`，故零外溢。
- **證據**：探針矩陣（`tmp/s162`／`tmp/s163`／`tmp/s164`／`tmp/s165`／`tmp/s166` 共 180 支）相對 `noc-s167` **FIXED 1／REGRESSED 0**：z1 DIFF→SAME（rc=0、stdout 逐字相同、stderr 皆空；ctl AST 為 `Program{LetStatement{name:x, value:GroupedExpression}}` 且內層 `<nil>`）。殘餘 4 支為既有族 q1／p7／p8／d10。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s168`（sha256 前綴 **`97b38ec6fba2c4c6…`**、4,451,368 B、本地 mtime **Nov 29 11:55**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s168 ast compiler/src/ps.no`）輸出 50,448 行，與 ctl **逐位元相同**（census 0；§167 為 50,394，+54 屬本輪新增註解與前視分支的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① q1（`s164/p`）既存 body `ExpressionStatement{nil}` 未被 SUT 產出（ctl dump 多一行）照舊；② p7／p8／d10 的 d9 降糖 AST 落差照舊；③ `ps-skip-trivia` 入口連 COMMENT 一併吞的差異（§5.3.4.ap）照舊。z1 的 `{` 裸 match 誤判已於本輪收官。
- **⚠️下一輪建議**：① 清 q1 的 body nil 落差；② 或跑 L3／L4 疆域（仍未跑）；③ 留意 `ps-bm-block-shape` 是否有同型的字面量起首缺口。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9787** 行（§167 輪末為 9,775，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §167 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 169. `parseExpressionStatement` 的 nil 包裹語意（q1／d10 body nil 落差收官；FIXED 2／REGRESSED 0）（2026-11-29 第七十輪）

- **動因**：§167 residual ②／§168「下一輪建議」①——`apply((p) { x: 1 })`（q1）的 body 區塊 ctl dump 比 SUT 多一行 `ExpressionStatement{nil}`；同族的 d10（`{ … }` 之後以 `:` 展開的 `err -> _` 臂）亦以相同形態殘留（ctl 第 17 行）。
- **根因**：Go `parseExpressionStatement`（stmt.go:2158-2163）對 `parseExpression(LOWEST)` 的回傳值**無條件**包成 `ExpressionStatement{Expression: firstExpr}`，即使它是 nil——孤立 `:` 等非運算式起首 token 由 primary default 臂 consume 後正好回 nil；SUT `ps-parse-expr-stmt` 卻在 `e == 0` 時直接回 0，該幽靈 nil 陳述因此消失。唯一例外是 Go `parseStatement` 的 RBRACE 獨立臂（stmt.go:514-515）先回 nil，不得包裹（且 RBRACE 已被 primary default 臂消費，判定必須用進入時的起首 token）。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s169`）：`ps-parse-expr-stmt` 記下起首 token `e-tk`，在 `e > 0` 既有路徑之後新增 `e == 0 && e-tk != tok.RBRACE` 臂——產生 kid0=0 的 `K-EXPRESSION-STATEMENT`（dump `ExpressionStatement{nil}`），對齊 Go 的無條件包裹。
- **證據**：探針矩陣（`tmp/s162`／`tmp/s163`／`tmp/s164`／`tmp/s165`／`tmp/s166` 共 180 支）相對 `noc-s168` **FIXED 2／REGRESSED 0**：q1／d10 皆 DIFF→SAME（rc＋stdout＋完整 stderr 逐字相同）；殘餘 2 支為 p7／p8 的 d9 降糖 AST 落差（照舊）。另以孤立 token 探針（`tmp/s169/tok.no`，每形單行）複核：`:`／`,`／`=`／`..`／`:=`／`?=`／`+=` 由 DIFF→SAME 共 7 形；`?`／`-`／`~`／`!` 仍 DIFF（前綴運算式家族，見 Residuals ③）。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s169`（sha256 前綴 **`a8437e9531b72f59…`**、4,451,368 B、本地 mtime **Nov 29 12:14**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s169 ast compiler/src/ps.no`）輸出 50,480 行，與 ctl **逐位元相同**（census 0；§168 為 50,448，+32 屬本輪新增註解與 nil 包裹臂的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① p7／p8 的 d9 降糖 AST 落差照舊；② `ps-skip-trivia` 入口連 COMMENT 一併吞的差異（§5.3.4.ap）照舊；③ 新發現：孤立 `?`／`-`／`~`／`!` 起首陳述，ctl 分別產出 `ExpressionStatement{nil}`（下掛 `NilLiteral`）／`PrefixExpression{op: -}`（operand `<nil>`）／`PrefixExpression{op: ~}`／`BooleanLiteral{false}`，SUT 仍無輸出（前綴運算元家族）；④ L3／L4 疆域仍未跑。
- **⚠️下一輪建議**：① 清 p7／p8 的 d9 降糖 AST 落差；② 或補前綴運算元起首陳述（`?`／`-`／`~`／`!` 的 PrefixExpression／Boolean 家族）；③ 或跑 L3／L4 疆域。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9799** 行（§168 輪末為 9,787，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §168 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 170. 前綴運算元起首陳述家族收官（`?`／`-`／`~`／`!`／`!!`；FIXED 0／REGRESSED 0）（2026-11-29 第七十一輪）

- **動因**：§169 residual ③——孤立 `?`／`-`／`~`／`!` 起首陳述 ctl 各有確定形態（`ExpressionStatement{nil}` 下掛 `NilLiteral`／`PrefixExpression{op: -}` operand `<nil>`／`PrefixExpression{op: ~}`／`BooleanLiteral{false}`），SUT 不是無輸出就是 SIGSEGV（rc=139）。
- **根因**：三條獨立缺口——① `ps-parse-expr-prec` primary switch 無 QUESTION 臂，`?` 落 default 只 consume 不回節點（`f(?)` 丟 args 子節點、`x = ?` 令 let RHS 落空成 `3ei0a0o0`）；② NOT 臂無 Go `expr.go:302-310` 的 standalone 終止符集合判定，一律走前綴 NOT；③ 無 BANG_BANG 臂。另 SUB／NOT／TILDE 三前綴臂在 `right <= 0` 時跳過 `kid-add`，而 `ast.node` 的 OP-CHILD **無條件**讀 `kids[kid0]`（鄰槽）⇒ 拿到鄰節點索引，裸 `-`／`~`／`!` 在陳述位 OOB → malloc 內 crash（lldb EXC_BAD_ACCESS，rc=139）。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s170`）：primary switch 新增 QUESTION 臂（建 `K-NIL-LITERAL` 並消費）與 BANG-BANG 臂（建 `K-BOOLEAN-LITERAL`＝`'true'` 並消費，`!! x` 的 x 不 bind）；SUB／TILDE 臂與 NOT 前綴分支在 `right <= 0` 時 `ast.kid-add(t, idx, 0)` 佔位（dump `<nil>`，對齊 Go `PrefixExpression{Right:nil}`）；NOT 臂改以 `ps-peek-at(p,1) ∈ {NEWLINE, SEMICOLON, EOF, RPAREN, RBRACE, RBRACKET, RARROW}` 判 standalone ⇒ `BooleanLiteral{'false'}` 只消費 `!`（RARROW 入集使 `f == ! -> body` 與 Go 同為 `f == false -> body`）。
- **證據**：探針矩陣（`tmp/s162`／`tmp/s163`／`tmp/s164`／`tmp/s165`／`tmp/s166` 共 180 支）相對 `noc-s169` **FIXED 0／REGRESSED 0**（same=178／diff=2，殘餘 p7／p8 的 d9 降糖 AST 落差照舊；本輪異動集中在矩陣外的新語法家族）。新增前置家族探針 10 支（`pq`／`psub`／`ptil`／`pnot`／`pnot2`／`pq2`／`pq3`／`bang1`／`bang2`／`bang3`）**SAME 10/10**（含 `x = !` 自動得到 `NamedType{bool, inferred:true}`）；另 24 支放大對拍（`fam1..fam24`）**21 SAME／3 DIFF**——DIFF 為 `return -`／`return !`（ctl 走 bare-return 語意 rc=1，SUT rc=0，屬 `tfwxqucs` 落差）與 `- ;`（ctl 多一行 `Doc: //` 註解捆綁，§5.3.4.ap 同族）；operand 完整形（`- x`／`~ x`／`! x`／`! !x`／`!! x`）、容器／呼叫／grouped（`[?]`／`(!)`／`f(?)`）、terminating 子（`- ,`／`- =`／`- :`／`! ,`／`! ->`）皆 SAME。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s170`（sha256 前綴 **`2db075048de90391…`**、4,467,880 B、本地 mtime **Nov 29 12:44:03**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s170 ast compiler/src/ps.no`）輸出 50,656 行，與 ctl **逐位元相同**（census 0；§169 為 50,480，+176 屬本輪新增四臂的內容差異）。L2 `files=364 ctl_ok=364 ctl_empty=0 sut_ok=364 sut_empty=0` → **PASS**，SAME 364／DIFF 0，oracle 覆蓋 404,119 行、0 行 `<unknown>`（71/71 節點型別全覆蓋）。L1（`--levels L1 --l1-ctl tmp/notok/notok`）**PASS**（SAME 364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① p7／p8 的 d9 降糖 AST 落差照舊；② `ps-skip-trivia` 入口連 COMMENT 一併吞的差異（§5.3.4.ap）照舊，本輪 `- ;` 的 `Doc: //` 落差亦歸此族；③ `return` 後接值語意未實作——`return -`／`return !` ctl 報 `tfwxqucs`（rc=1），SUT 仍拆成 `ReturnStatement{}`＋`ExpressionStatement`（rc=0）；④ L3／L4 疆域仍未跑。
- **⚠️下一輪建議**：① 清 p7／p8 的 d9 降糖 AST 落差；② 或收 `return`-with-value 的 bare-return 語意（`tfwxqucs`，stmt.go 回傳值檢查）；③ 或跑 L3／L4 疆域。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9811** 行（§169 輪末為 9,799，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §169 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 171. `return <value>` 禁止語意（`tfwxqucs`；FIXED 11／REGRESSED 0）（2026-11-29 第七十二輪）

- **動因**：§170 residual ③——`return -`／`return !` ctl 報 `tfwxqucs`（rc=1、stdout 空），SUT 卻拆成 `ReturnStatement{}`＋`ExpressionStatement`（rc=0）；同一缺口對 `return 1`／`return x`／`return f()` 等所有帶值形態皆然。
- **根因**：`ps-parse-stmt` 的 RETURN 臂只消費 `return` 並建空 `ReturnStatement`，從未檢查其後 token。Go `parseReturnStatement`（stmt.go:1812-1832）在 `nextToken()` 後以 `isReturnTerminator`（stmt.go:2344-2348）判定——緊接的【非 COMMENT】token ∈ {NEWLINE, EOF, RBRACE, SEMICOLON}，否則報錯且 `ReturnValue` 維持 nil。註解由 parser 的 `nextToken` 跳過（lexer.go:562），故行尾 `//` 註解不觸發；但 `/* */` 並非註解（落 DIV/MUL 或 REGEX 起首），如 `return /* c */` 仍在 col 8 報錯（r17）。
- **本輪異動**（僅 `compiler/src/ps.no`）：RETURN 臂在消費 `return` 後新增「跳過 COMMENT 再取首個非 COMMENT token」的迴圈，非終止符集合即 `ps-error-at(p, 該 token, msg, 'tfwxqucs')`（訊息與 Go stmt.go:1829 逐字相同，位置前綴由 `drv.cmd-ast` 渲染）。重建 `tmp/notok/noc-s171`。
- **證據**：新增 15 支 return 探針（`tmp/s171/rp/rv1..rv15`）相對 `noc-s170` **FIXED 11／REGRESSED 0**——rv1–rv11（`return 1`／`x`／`-`／`!`／`f()`／`(x)`／三空格／`true`／`nil`／`1 + 2`／函式內 `return 1`）全數 DIFF→SAME（rc=1、stdout 空、stderr 逐字相同）；rv14／rv15（裸 `return`／緊接 RBRACE）維持 SAME；rv12／rv13（`return // c\n1`／`return ;;blk;;`）仍 DIFF，落差為 `Doc: //` vs `Comment: //`（ReturnStatement 的行尾註解繫結，非本輪範圍）。標準 180 支矩陣 **FIXED 0／REGRESSED 0**（same=178／diff=2，殘餘 p7／p8 照舊）。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s171`（sha256 前綴 **`a7535d6d05f9daf4…`**、4,467,880 B、本地 mtime **Nov 29 14:14**）；ctl 同前（外部重建 `bin/no`，sha 前綴 `f821deb…`、Nov 28 20:07:08）。工作樹中與本輪相關的異動為 `compiler/src/ps.no`（平行會話的修改原樣保留、只追加不覆蓋）。
- **收斂量測**：self-parse（`noc-s171 ast compiler/src/ps.no`）輸出 50,742 行，與 ctl **逐位元相同**（§170 為 50,656，+86 屬本輪 RETURN 臂新增邏輯）。L2/L1 門禁 **PASS**（各 SAME=364／DIFF=0；oracle 覆蓋 404,119 行、0 行 `<unknown>`、71/71 節點型別全覆蓋）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **Residuals**：① p7／p8 的 `?=` 泛用降糖落差（Dot／Index 目標的 `__unwrap_<line>` 塊）照舊；② `ps-skip-trivia` 的 COMMENT 吞噬與 ReturnStatement 行尾註解的 `Doc:` vs `Comment:` 落差（rv12／rv13）；③ L3／L4 疆域仍未跑。
- **⚠️下一輪建議**：① 清 p7／p8 的泛用 `?=` 降糖（可復用 `ps-d9-chain`／`ps-d9-prop-arm`，臨時名 `__unwrap_<line>`）；② 或修 ReturnStatement 行尾註解繫結（rv12／rv13）；③ 或跑 L3／L4 疆域。
- **行數自述**（遷移前數字）：本節末尾 `wc -l` 為 **9823** 行（§170 輪末為 9,811，**+12**＝本節新添的行數，含開頭分頁線；直接接在 §170 末行之後）。**遷移校正**：原文「導覽（第 3 行）與鏈條行（第 2019 行）」為瘦身前行號；該兩處仍為行內置換，現分別位於本文第 3 行與 `nolang-selfhost-history.md` 歸檔，皆不增行。
---
### 172. `?=` 泛用降糖（Dot／未定型 index 目標；FIXED 4／REGRESSED 0）（2026-11-29 第七十三輪）

- **動因**：§171 residual ①——p7／p8 的 d9 泛用 `?=` 降糖落差是標準 180 支矩陣唯一未綠項。
- **根因**：`ps-d9-lower` 只接管 `K-INDEX-EXPRESSION` 且元素型別可解、非 map 基底；Dot 目標（Name 缺）與元素型別不可解的 index 都直接回落既有 D9 降糖，而非 Go `lowerUnwrapAssign` 在索引分支失敗後的泛用路徑（lowering.go:6797-7255）。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s172b`）：
  1. 改寫點 Hook（`ps-parse-stmt` 的 D9 段）：D9 失敗後追加泛用路徑條件——`kind == K-UNWRAP-ASSIGN-STATEMENT && Name == '' && p.bm-body == 0 && p.d9-tok != 0 && p.cur-res != ''`。
  2. 新函式 `ps-d9-generic`：`__unwrap_<line>` 暫存 let＋ok 臂（`it -> target`）＋ nil/err 臂，包成 BlockStatement。
  3. 型別推斷（復刻 lowering.go:6856-6955）：以 `ps-d9-rhs-inner` 取 Infix→`i64`、Index→元素型別剝 option、Identifier→option 內層；得 `rhs-in` 時標注 `__unwrap_N : ?T` 並 `setVarType`，ok 臂 `it : T`（armBinding）；`rhs-in` 為空（如 CallExpression RHS）時不標注。
- **證據**：p7／p8 DIFF→SAME（45／46 行逐字相同）；延伸探針 g1／g4 SAME，g5（`o.p ?= g() + 1`）、g6（option 變數 RHS）、g7（index RHS）、h2（未定型 Infix）DIFF→SAME（相對 `noc-s172`），**FIXED 4／REGRESSED 0**；標準 180 支矩陣 **same=180 diff=0（首次全綠）**。仍 DIFF：g2／h1／g8（缺 `5l952ztl`）、g3（既有 `[]i64{}` StructLiteral 缺口，與 `?=` 無關）。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s172b`（sha256 前綴 **`5feb10fa6ed1041e…`**、4,467,928 B、本地 mtime **Nov 29 15:59**）；ctl 快照 `tmp/notok/ctl-stable`（sha256 前綴 **`ff92e6009b1bb28c…`**、31,645,202 B、mtime **Nov 29 16:30**）。因平行會話在量測期間重建 `bin/no`（第一次 L3/L4 即觸發 G6 作廢），ctl 與 golden（`tests/golden/mir-baseline.tsv` 複製為 `tmp/s172b-gold.tsv`）皆凍結後重跑。SUT 重建使用 `tmp/notok/ctl-relax`——以 `go build -overlay` 暫時關閉 8patkcyi 匯入強制（未更動任何 tracked 檔，Overlay 副本位於 `tmp/ov/`，終檢時清理）。工作樹中平行會話的修改原樣保留、只追加不覆蓋。
- **收斂量測**：self-parse（`noc-s172b ast compiler/src/ps.no`）輸出 50,968 行，與 ctl **逐位元相同**（§171 為 50,742，+226）。L2 **PASS**（files=364、SAME=364／DIFF=0；oracle 覆蓋 404,119 行、0 行 `<unknown>`、71/71 節點型別全覆蓋）；L1（`--l1-ctl tmp/notok/notok`）**PASS**（SAME=364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。
- **L3／L4 疆域（首測）**：L3 **MASS-NOOP**——SUT `vet` 對 364 檔只產生 1 種 stdout 雜湊（有效程式一律 `No issues found.`），未實作 ctl 的 lint／HINT 報告層（ctl 對同一語料有逐檔相異的 hint 輸出）。L4 **FAIL**——244 筆中 SAME 17／UNSTABLE 2／DIFF 225、sut_ok=15；主因是 SUT `run` 對使用 std／SHS 語料的檔案回 `unsupported constructs: NNN (M4-d SHS subset)`（例：aes-vectors 為 107），需在後續輪次定位（本次 ctl／golden 已凍結，G6 不再作廢）。
- **Residuals**：① `5l952ztl`（字面 RHS／非 option 變數 RHS／全字面 Infix RHS ⇒ 報錯）未實作：g2（`o.p ?= 1 + 2`，ctl rc=1、訊息 `` `?=` RHS `o.p ?= 3` is not an option — use `=` instead ``，注意常數摺疊呈現）、h1、g8 仍 DIFF；② CallExpression RHS 的 `tmpType` 推斷需函式回傳型別表（SUT 無此表；p7／p8 的 `g()` 因 `g` 無回傳型別，ctl 亦不標注）；③ rv12／rv13 ReturnStatement 行尾註解 `Doc:` vs `Comment:` 落差照舊；④ g3 `[]i64{}` StructLiteral vs BlockStatement 既有缺口（與 `?=` 無關）；⑤ L3 MASS-NOOP（SUT 未實作 vet 的 hint／lint 層）；⑥ L4 225 DIFF（SUT `run` 的 M4-d SHS 子集缺口）。
- **⚠️下一輪建議**：① 補 `5l952ztl`——需在 SUT 新增 `exprToString` 與整數常數摺疊（至少覆蓋 literal／identifier／全字面 infix 的訊息呈現）；② 或補 Call RHS 的函式回傳型別表；③ 或清 L3 的 vet hint 層。
- **行數自述**：本節末尾 `wc -l` 為 **2360** 行（§171 輪末（遷移前數字）為 9,823；本文瘦身後自 2,345 行起接續，**+16**＝本節新增的行數）。導覽（第 3 行）為**行內**置換，不增行。
---
### 173. `5l952ztl` 與語句位裸 `{}`（FIXED 14／REGRESSED 0）（2026-11-29 第七十四輪）

- **動因**：§172 residual ①／④——`5l952ztl`（`?=` RHS 非 option）未實作，且 g3（`a = []i64{}` 尾段）在 ctl 為 `ExpressionStatement{StructLiteral}`、SUT 為 `BlockStatement{}`；複查時另發現 residual ③ 的 rv12／rv13 在本分支已自然收斂。
- **根因**：① Go `lowerUnwrapAssign`（lowering.go:6797-6802）在 `resultName != ""` 且 `rhsDefinitelyNonOption(uas.Value)`（:7498）時，以 `uas.String()`（ast.go:772＝Target 非 nil ? `exprToString(Target)+" ?= "+exprToString(Value)` : `Name+" ?= "+…`）報錯；其中 `exprToString`（ast.go:86）含 `evalConstIntExpr`（:204）常數摺疊，故 `x ?= 1 + 2` 呈現為 `x ?= 3`。SUT 完全沒有這套字串化／摺疊，也沒有 Name form 的 `?=` token 座標（`p.d9-tok`）。② g3：Go `classifyBlockAtCurrent`（parser.go:883-889）對 tok1==RBRACE（非 CTX_MATCH_COND）回 `blockStruct`，stmt 的 LBRACE 臂遂走 `parseExpressionStatement`，由 expr LBRACE 臂建 `StructLiteral{type: ''}`；SUT `ps-parse-brace-stmt` 不分類、一律 `parseBlock` ⇒ 出 `BlockStatement{}`。
- **本輪異動**（僅 `compiler/src/ps.no`；重建 `tmp/notok/noc-s173d`）：
  1. `ps-error-lncl`——直接吃行列的錯誤入口（去重鍵 `(ln,cl,msg)`），供 5l952ztl 使用（Go 該碼帶的是 `uas.Token` 而非下標）。
  2. Name form（`ps-parse-stmt` 的 `QUESTION-ASSIGN` 分支）補記 `qa-tk.ln*16777216+qa-tk.cl` 至 `p.d9-tok`，與 Target form（:4105）同口徑。
  3. D9 hook 拆出 `d9-new`／`d9-hit` 兩個新出口：`d9-new` 為 D9 直接產節點；`d9-hit` 在 `kind==UA && s0=='' && bm-body==0 && d9-tok!=0 && cur-res!=''` 時，先以 `skip9` 豁免 map 基底（IndexExpression 底 `ps-d9-map-base==1`），再呼叫 `ps-d9-rhs-non-option`；命中即以行列版訊息 `__unwrap_…` 之外的原式 `` `?=` RHS `<src> ?= <rhs>` is not an option — use `=` instead `` 入錯並跳過泛用降糖。
  4. helper 群：`ps-d9-arg-list`（逗號清單）、`ps-d9-const-fold`（鏡像 `evalConstIntExpr`，只 +/-/*//／右元非零）、`ps-d9-src`（約 20 kind 的 `exprToString` 鏡像，含 INFIX 先摺後無括號、GROUPED 帶括號、CALL fn+args 等）、`ps-d9-infix-all-lit`（鏡像 :7546）、`ps-d9-rhs-non-option`（字面四個 kind、Identifier 走 `ps-var-type-strict` 且型別不以 `?` 起頭、INFIX 兩子皆全字面）。
  5. **codegen 陷阱**：helper 內的 match 臂若直接寫 `asp.K-*` 跨模組常量（尤其 `K-INFIX-EXPRESSION`）且函式被呼叫，會觸發 `m1rcg000`（consumer reads NoVal）；將各 `asp.K-*` 於函式開頭提為區域別名（`k-int9`…）即消失。此為 SUT codegen 的已知地雷，非 Go 語意。
  6. g3：新增 `ps-empty-brace-block`（只認「`{` 到 `}` 間全為 NEWLINE/COMMENT」；**不可**用 `ps-is-struct-lit`——它對 `IDENT+COLON` 亦回 1，而裸 match 主體 `{ subj: { … } }` 正是此形，Go 在 tok3 非 IDENT/PTR/字面時歸 blockMatch），`ps-parse-brace-stmt` 入口命中即經 `ps-parse-struct-lit(t,p,'')` 包成 `ExpressionStatement{StructLiteral{type: ''}}`。
- **證據**：定向探針 13 支（g2／h1／g8／n1–n6／t5／t6／rv12／rv13）相對 ctl-stable **SAME 13/13**（rc＋stdout＋stderr 逐字相同）；其中 n3（`x ?= 1 + 2`）呈現 `` `?=` RHS `x ?= 3` is not an option — use `=` instead ``（行 2:7），g2（`o.p ?= 1 + 2`）為行 3:9，g2（`o.p ?= 1 + 2`）呈現 `` `o.p ?= 3` ``，未知變數 RHS（n6 `zz ?= qq`、t5 `o.p ?= q`）不報。m1（map 基底 `m["a"] ?= 3`）仍 DIFF——ctl 報 `pvma2wsn`，SUT 因 `skip9` 豁免而走泛用降糖無診斷。標準 180 支矩陣 **SAME=180／DIFF=0**。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s173d`（sha256 前綴 **`54f6e67e7cc23f97…`**、4,484,888 B、本地 mtime **Nov 29 23:33**）；ctl 快照 `tmp/notok/ctl-stable`（sha256 前綴 **`ff92e6009b1bb28c…`**、31,645,202 B、mtime **Nov 29 16:30**）。ctl／golden 凍結後執行；L3 無 G6 作廢。工作樹中平行會話的修改原樣保留、只追加不覆蓋。
- **收斂量測**：self-parse（`noc-s173d ast compiler/src/ps.no`）輸出 52,984 行，與 ctl **逐位元相同**（§172 為 50,968，+2,016 屬本輪新增 helper／分類分支的內容差異）。L2 **PASS**（files=364、SAME=364／DIFF=0；oracle 覆蓋 404,119 行、0 行 `<unknown>`、71/71 節點型別全覆蓋）；L1（`--l1-ctl tmp/notok/notok`）**PASS**（SAME=364／DIFF=0）。smoke ctl／sut 皆 rc=0、程式輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。**L3 MASS-NOOP**（ctl_ok=343／sut_ok=364：SUT `vet` 對有效程式一律 `No issues found.`，未實作 ctl 的 lint／HINT 層）。**L4 UNAVAILABLE**——凍結 golden（`tmp/s173d-gold.tsv`，244 筆）自檢即撞上 `tests/_jp7.no` 漂移（golden=(0,cdfe3ab242ee) vs ctl=(1,e3b0c44298fc)），判定 golden 過期，非 SUT 之錯。改以 `--l4-selfcheck 0` 關閉自檢量測（存檔 `tmp/s173d-L4x.out`）：244 檔 SAME=17／UNSTABLE=2／DIFF=225、sut_ok=15、ctl_ok=241／ctl_empty=5，與 §172 的 225 DIFF 同數（此數字仍受上述漂移汙染，僅作參考）。
- **Residuals**：① L3 `vet` 的 hint／lint 報告層未實作（MASS-NOOP）；② L4 行為層 M4-d SHS 子集（`run` 回 `unsupported constructs`，上次凍結下 225 DIFF）；③ `pvma2wsn`——map 基底 `m[k] ?=` 應報「not supported」（本輪以 `skip9` 豁免以免用 `5l952ztl` 覆蓋）；④ CallExpression RHS 的 `tmpType` 推斷需函式回傳型別表（SUT 無此表； ctl 對未宣告回傳型別的 `g()` 亦不標注，影響範圍有限）。
- **⚠️下一輪建議**：① 補 `pvma2wsn`（map 基底 Index 目標走獨立錯誤臂，與 `skip9` 搭配）；② 或清 L3 的 vet hint 層；③ L4 請先重凍 golden（ ctl 輸出漂移已使凍結失效）。
- **行數自述**：本節末尾 `wc -l` 為 **2378** 行（§172 輪末為 2,360，**+18**＝本節新添的行數，含開頭分頁線）。導覽（第 3 行）為**行內**置換，不增行。
---
### 174. `pvma2wsn` 收官與 6kryrbsq 兩大機械修正（FIXED 22／REGRESSED 0）（2026-11-30 第七十五輪）

- **動因**：§173 residual ③（`pvma2wsn`——map 基底 `m[k] ?=` 應報「不支援」，m1 探針 DIFF）與 residual ①（L3 的 vet hint 層落差，集中表現為 6kryrbsq 的誤報／漏報）。本輪把 ③ 與 ① 中兩個可機械修正的 6kryrbsq 分支做完，並對 residual ②（L4 M4-d SHS 子集）與 ④（CallExpression RHS 的 `tmpType`／option-unwrap 隱式賦值）完成可行性評估定稿（後兩者判定不在本輪實作，理由見 Residuals）。
- **根因**：① `pvma2wsn`：Go `lowering.go:6774-6781`——寫入側 `?=`（`Name==nil`）且目標為 `IndexExpression`、基底是 map 型別時硬錯誤（`` `?=` on a map subscript is not supported (base type `[str]i64`); write `m["a"] = v` directly — a map key has no out-of-range case, so the write is a put and cannot fail ``）並 return nil（不降糖）。SUT 的 D9 hook 以 `skip9` 豁免 map 基底（避免用 `5l952ztl` 覆蓋），故 m1 無診斷。② 6kryrbsq 格式串引用：Go `markReferencesInExpr` 的 StringLiteral 分支（checker.go:1973-1996）以 `ParseFormatString` 解析 `{name[:spec]}`／`{expr}`，把宣告集內的名字標為已用；任何解析錯誤 ⇒ 整條字面零標記。SUT 走訪完全沒有字串字面分支 ⇒ 凡在 `print`／`format` 格式串中用到的頂層 let 皆被誤報未用。③ 同名頂層 let 重複宣告：Go `topLevelVars` 是 map（後定義者覆蓋先定義者的座標），且 `flattenLints` 以 `file:line:col` 去重 ⇒ 同一名字恰報告一次、座標為最後定義處；SUT 每次宣告都留一筆。
- **本輪異動**（`compiler/src/ps.no`／`compiler/src/ck.no`；重建 `tmp/notok/noc-s174c`）：
  1. ps.no 新增獨立錯誤臂 `d9-map-hit`（:2703-2729）：`idx>0` 且 `K-UNWRAP-ASSIGN-STATEMENT` 且 `ast.str-at(dd.s0)==''`（Name form）且非 `bm-body` 且有 `p.d9-tok` 時，取目標 IndexExpression 的基底（`ps-d9-expr-ty`），`ps-d9-map-base==1` 即以 `p.d9-tok` 行列報 pvma2wsn 文案、令 `d9-map-hit=1` 並 `idx=0`；位置在 `isSafeIndexBase`／`skip9` 與 s151 `d9-new`／s173 `d9-hit` 之前。
  2. ck.no `ck-ref-collect` 增 StringLiteral 分支：取值（`ast.str-at(t,d.s0)`）後交 `ck-fmt-scan` 掃描，成功才把命中識別字 push 進 refs；新增 helper 群 `ck-fmt-close`／`ck-slice-str`／`ck-ident-start`／`ck-ident-tail`／`ck-is-ident`／`ck-is-align`／`ck-spec-ok`／`ck-is-type`／`ck-expr-scan`／`ck-fmt-field`／`ck-fmt-scan`／`ck-find-id`（:481–:689）。註：`_KIND` 常量必須在函式內取（直接引用 outer 區域會靜默成 nil），此為 SUT codegen 的已知地雷，非 Go 語意。
  3. ck.no `check` 第三趟收集頂層未使用 let 後以 `lv2/lc2` 做「同名末者去重」（後定義者座標覆寫先定義者），報告迴圈改用 `lv2/lc2`、由 `sd.s7`（`ln*16777216+cl`）拆行列，push `'|0|nolang-lint|6kryrbsq|' - m9` 合併為單串（與 Go `flattenLints` 同口徑）。
- **證據**：m1（`m["a"] ?= 3`）ctl／SUT `vet` 輸出逐字相同（rc=1；`3:12 [ERROR] nolang-compile:` 上報 pvma2wsn 文案、base type `[str]i64`）。格式串控件：fnv.no（`print('{A} {B} {C}')`）與 fnv2.no（完全未用）皆 SAME。L3 全套 364 檔與 §173 前版 SUT（`noc-s174`，同語料同 ctl）相比 **FIXED 22／REGRESSED 0**（如 tests/str.no、tests/set.no、tests_number.no、tests_bool-render.no、tests_fn-type-more.no、tests_global.no、tests_re.no、tests_misc-syntax-more.no、tests_tagged-enum-two-match.no、tests_tls-suite.no 與 tests_mem-safety_* 9 檔）；exact-same 250／diff 114。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s174c`（sha256 前綴 **`085f090d4ee36eda…`**、4,518,696 B、本地 mtime **Nov 30 04:39**；以當前源碼重建，與 `noc-s174b` 同源、行為等價）；ctl 快照 `tmp/notok/ctl-stable`（**`ff92e6009b1bb28c…`**、31,645,202 B、mtime **Nov 29 16:30**）；`bin/no`（**`ab94534b1773f177…`**、Nov 29 22:58）僅作 L4 golden 自檢控制組。L4 使用重凍候選 `tmp/s174-mir-candidate-binno.tsv`（244 筆，由 bin/no 重擷；tracked `tests/golden/` 未動）。**驗證陷阱記錄**：早期 `tmp/s174-l3cap` 的 ctl 側缺結語兩行（125 檔各少 37 B），曾使「前版 exact 205」失真；本節所有 L3 數字取自完整輸出的 `tmp/s174c-l3cap`。工作樹中平行會話的修改原樣保留、只追加不覆蓋。
- **收斂量測**：self-parse 16 模組（`compiler/src/*.no`）**逐位元相同**（strict `cmp` ＋ rc 比較）。標準 180 支矩陣 **SAME=180／DIFF=0**。L1 **PASS**（364/364 SAME）、L2 **PASS**（364/364 SAME；oracle 覆蓋 404,119 行、0 行 `<unknown>`、71/71 節點型別）。smoke（`tmp/s173d-smoke/main.no`）ctl／SUT 皆 rc=0、輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。L3（`vet`，364 檔逐字）：SAME 250／DIFF 114——其中 39 檔涉及 6kryrbsq（37 檔 SUT 多報＝名稱碰撞、2 檔 SUT 漏報＝FNV 模板體），75 檔僅涉其他未實作 lint 族。L4（候選 golden 自檢 0 對不上）：**SAME=17／UNSTABLE=2／DIFF=225、sut_ok=15**。
- **L4 收斂評估（M4-d SHS 子集）**：227 檔（225 DIFF＋2 UNSTABLE）共 **11,580** 個 block-level unsup 站點，僅 **6** 種構造——BlockStatement 6509／FunctionDefinition 1728／IfExpression 1277／SurfaceMatch 1262／Program 646／ForStatement 158；每檔出現率 222／212／202／109／61／54，僅 9 檔命中單一構造 ⇒ 最小構造族仍跨多檔，非單輪可清。葉級通道另有 11,173 條（Identifier 3568／CallExpression 3093／FunctionDefinition 1669／IntegerLiteral 1092／StringLiteral 582…）。結論：L4 需按構造族分批推進，不在本輪。
- **Residuals**：
  ① **merged 名稱碰撞（新登記）**：ctl 的 merged 程序含一組「隱含核心模組」閉包，走訪引用時其中裸識別字皆算已用 ⇒ SUT 單檔 AST 在 37 檔多報（共 61 個名字；例：tests_all.no +x/+y/+name、tests_fmt.no +b/+f/+m/+sign、src_std_math.no +E/+PI、tests_chan.no +failed/+passed/+total）。以模組獨特識別字實測：bigint（BASE／MASK）、byte（HEX-UPPER／HEX-LOWER）、number（a-bound／b-bound）、str（byte-pos／cp-pos）、txt（cur-len／encw）確在閉包內；blake2／dom／env／archive／crypto-*／math／fmt／io／vec／sort／char／err／os／fs 的獨特名皆不抑制（控件）。bin/no 與 ctl-stable 行為一致，非 golden 漂移。
  ② **FNV 模板體（新登記）**：map／static-hashmap 的模板方法體參考在 ctl 程序中消失（`monomorphizeGenericStructs` 移除模板陳述句，且 `finalizeMonomorphization` 早於 `RunAllLints(asm.merged)`）⇒ ctl 報 FNV-OFFSET／FNV-PRIME 未用而 SUT 漏報（改名 ZQXFO／ZQXFP、方法體內自引用 Dummy-unused、具體具現化三組探針一致）。
  ③ **L3 其他 lint 族未實作**：xmicjezl 44 檔、ovfhndld 24、tcpoxtfd 20、kzsepkro 13、i3k422u3 3、m2fh7rfg 1、0cccc2ei 1。
  ④ **residual ④ 定型不實作**：`15w45dqk`（option→plain 隱式賦值）在 364 檔語料 0 命中；p7／p8 探針 ctl 報於 4:11／6:11、SUT `No issues found.`。根因為 Go 的型別推斷子系統（`inferExprType` ＋ `optionImplicitUnwrapRejected`，含血流敏感設值與烘焙 std 方法回傳表），忠實實作等同新增一個子系統，非機械修正可及；強作窄口子恐引入全語料新 L3 DIFF。一併登記：SUT 清單尚無 `cannot assign` 族。
  ⑤ **L4 M4-d SHS 子集 225 DIFF**（構造分佈如上）。
  ⑥ §173 residual ① 的 MASS-NOOP 表象已解除：本輪量測 SUT 已能逐檔輸出 hint（250/364 與 ctl 逐字相同），殘餘落差見 ①②③⑤。
- **⚠️下一輪建議**：① 名稱碰撞——在 SUT 側模擬 ctl 的 merged 閉包（至少 str／txt／byte／number／bigint 五模組的裸識別字集合，可採 ck-sig 式的烘焙表）；② 或清 L3 其他 lint 族（xmicjezl 44 檔規模最大）；③ L4 按構造族分批（BlockStatement → Program → SurfaceMatch → FunctionDefinition → IfExpression → ForStatement）。
- **行數自述**：本節末尾 `wc -l` 為 **2400** 行（§173 輪末為 2,378，**+22**＝本節新添的行數，含開頭分頁線）。導覽（第 3 行）為**行內**置換，不增行。

---
### 175. 6kryrbsq 收官：格式串 spec、expr 點號、merged 抑制表、泛型模板體（FIXED 25／REGRESSED 0）（2026-11-30 第七十六輪）

- **動因**：§174 residual ①（merged 名稱碰撞，37 檔／61 名）與 ②（FNV 模板體漏報，2 檔）。調查 ① 時新發現兩個可機械修正的引用收集缺口：`ck-spec-ok` 對「精度＋型別」規格（`.17g`／`.2f`／`08x`）判非法、以及 `ck-expr-scan` 把點號鏈當單一識別字（`loop10.to-str()`）。四者合併為一輪。
- **根因**：①-a `ck-spec-ok` 的 type 分支驗證型別字元後**未推進索引 i**，凡尾綴型別字元的規格都在末尾 `i != n` 被判非法 ⇒ `ck-fmt-field` 作廢整條字面 ⇒ 其中所有引用零標記（對齊 `parser/format_spec.go:295-297` 的 `i++`）。①-b `ck-expr-scan` 的識別字 run 含 `.`，`{loop10.to-str()}` 被当成名字「loop10.to-str」，根識別字 `loop10` 漏標（對齊 `checker.go:1884-1887`：DotExpression 只走 Receiver）。①-c ctl 的 merged 污染：`ValidateUnusedVars`（checker.go:1716-1773）以主檔頂層 let 為 varSet，但 `markReferencesInStatement` 走查整棵 merged——內含 fmt/io/str/byte 與 mono 基集（arr/bigint/bool/byte/char/err/float/int/math/num/number/os/str/txt/vec，另 fs 由 os/io 路徑相依帶入），其中裸識別字會把同名主檔 let 標成已用；SUT 單檔骨架看不到此污染 ⇒ 多報。全部 src/std 識別字靜態聯集 8,549 名含 140 個 ctl 真回報（不可行）；實測「必然載入模組＋fs」中**被走查到**者仅 548 名（扣除 16 個內建型名），語料 364 檔零回歸。② ctl 的 `monomorphizeGenericStructs` 移除未特化泛型模板陳述句（`finalizeMonomorphization` 早於 `RunAllLints(asm.merged)`）⇒ 泛型 surface 方法體的引用不標記外層 const；SUT `ck-ref-collect` 無條件走訪 ⇒ map／static-hashmap 的 FNV-OFFSET／FNV-PRIME 漏報。
- **本輪異動**（`compiler/src/ck.no`、新增 `compiler/src/ck-sup.no`；重建 `tmp/notok/noc-s175e`）：
  1. `ck-spec-ok` type 臂改寫為巢狀單條件並補 `i = ix.inc(i)`（避免多臂 guard 順序地雷）。
  2. `ck-expr-scan` 識別字 run 排除 `.`（46）；點後 run 視為屬性名略過不 push。
  3. `ck-sup.no`（新模組，生成物，620 行）：base 14 模組＋fs 的 walked 識別字聯集 548 名（ASCII 升序、線性查表）；`ck.check` 第三遍未使用 let 回報前以 `ck-sup-has(supp, nm10) == 0` 略過。生成口徑與回歸數據見下「證據」。
  4. `ck-tv-scan`／`ck-surface-generic`／`ck-gsurf-has`：以「struct 欄位型別 tree 含單一小寫字母 NamedType」复刻 `ps-detect-generic`（ps.no:7029）判定泛型 surface；`check` 先建 gsurf 名冊，ref 收集時略過其名冊內 surface 的方法 FunctionDefinition 子樹（含參數與 return 型別引用，一律不標）。
- **證據**：格式 spec 探針 10 支（`.17g`／`.2f`／`08x`／`d`／`>10`／`+.3e`／`#b`／`,`／`^09`／`%`）ctl=0 hint、SUT 新=0 hint（舊版對其中 7 支誤報）。表達式字段探針 8 支（`to-str()`／索引／`+`／裸點 `p4.x`／`.y()`／`(p6)`／`& 255`／`len-bytes()`）與 ctl 逐字一致（裸點 `{p4.x}` 兩邊皆誤報 p4 unused，屬 ctl 既有語意，如實保留）。泛型模板探針 3 支（非泛型／泛型／泛型＋具體具現化） ctl=SUT；map／static-hashmap 的 FNV-OFFSET／FNV-PRIME 由漏報轉為逐字相同。L3 全套 364 檔相對 §174 SUT（`noc-s174c`）**FIXED 25／REGRESSED 0**（SAME=326／CHANGED=13，CHANGED 皆為「刪掉假_hint、留下另族落差」之改善，無一是 ctl=SUT 被改壞）；DIFF-vs-ctl 由 114 降至 **89**。6kryrbsq 名字 ctl=215／SUT=219，殘餘 4 名（tests_chan failed/passed、tests_option x-1、tests_runner-callback f2）**全數落在 ctl 自身模組載入失敗的環境組**（`test/runner` 不存在，repo 只有 `test/src/runner.no`）⇒ 非環境性多報清零；ctl 有而 SUT 無的 6kryrbsq 為 **0 檔**。抑制表量測：base 表 450 名（原 463 扣除 i8..u128／f32／f64／byte／bool／str／txt 共 13 名內建型名，i8／i64 是 number 檔真回報）；加 fs 表 98 名後對語料 0 回歸、覆蓋剩餘全部非環境性多報。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s175e`（sha256 前綴 **`365da9bbdbe01ac9…`**、4,601,608 B、本地 mtime **Nov 30 09:19:45**）；ctl 快照 `tmp/notok/ctl-stable`（**`ff92e6009b1bb28c…`**、31,645,202 B、mtime **Nov 29 16:30**）；`bin/no`（**`ab94534b1773f177…`**、Nov 29 22:58）僅作 L4 golden 控制組。L4 使用 `tmp/s174-mir-candidate-binno.tsv`。**平行會話活絡**：量測期間平行會話曾短暂留下 `src/parser/stmt.go:777` 語法錯誤（09:05→09:11），本節二進制與量測均取自修復後的 09:19 原始碼；其修改原樣保留、只追加不覆蓋。**驗證陷阱**：以 `while read` 批次跑 vet 時若未關 stdin，`tests/stdin*.no` 會吞掉語料清單（首次只捕 96 檔）；本節數字取自 `< /dev/null` 的完整 364 檔擷取。
- **收斂量測**：self-parse 16 模組（含新 `ck-sup.no` 620 行）**逐位元相同**。標準 180 支矩陣 **SAME=180／DIFF=0**。L1 **PASS**、L2 **PASS**（各 SAME=364／DIFF=0；oracle 覆蓋 404,119 行、0 行 `<unknown>`、71/71 節點型別）。smoke ctl／sut 皆 rc=0、輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。L3 見上（FIXED 25／REGRESSED 0、DIFF 89）。L4（`--l4-selfcheck 0`，凍結 golden 自檢本身受 `_jp7` 漂移阻塞，見 §173／§174）：**SAME=17／UNSTABLE=2／DIFF=225、sut_ok=15**，與 §174 同數——本輪只動 vet 層，未觸碰 M4-d SHS 行為層。
- **Residuals**：
  ① **merged 名稱碰撞（非環境性清零）**：残 4 名皆 ctl env-fail 偽影；fs 表限制已登記——fs 僅在部分程式載入，對未載入 fs 的程式本表可能過度抑制（語料 364 檔實測 0 回歸，但未窮舉）；未來若要更嚴謹，應改採「依程式 referenced 模組決定載入集」的逼近，或至少為 fs 表加觸發條件。
  ② **FNV 模板體（完成）**：泛型 surface 方法體略過使 map／static-hashmap 的 FNV-OFFSET／FNV-PRIME 對齊 ctl。
  ③ **L3 其他 lint 族未實作（照舊）**：xmicjezl 44 檔、ovfhndld 24、tcpoxtfd 20、kzsepkro 13、i3k422u3 3、m2fh7rfg 1、0cccc2ei 1——DIFF 89 中除環境組（約 14 檔）外主要由此構成。
  ④ **同 §174 residual ④**：`15w45dqk`（option→plain 隱式賦值）維持不實作。
  ⑤ **L4 M4-d SHS 子集 225 DIFF（照舊）**：構造分佈 BlockStatement 6509／FunctionDefinition 1728／IfExpression 1277／SurfaceMatch 1262／Program 646／ForStatement 158。
  ⑥ **MASS-NOOP 表象已解除**（§174 起）。
- **⚠️下一輪建議**：① 清 L3 其他 lint 族——xmicjezl（整數 overflow 標注，44 檔）規模最大，次之 ovfhndld（24）；② 或為 residual ① 的 fs 表加觸發條件／改可達性逼近；③ L4 按構造族分批（BlockStatement → Program → SurfaceMatch → FunctionDefinition → IfExpression → ForStatement），並先重凍 golden。
- **行數自述**：本節末尾 `wc -l` 為 **2423** 行（§174 輪末為 2,400，**+23**＝本節新添的行數，含開頭分頁線）。導覽（第 3 行）為**行內**置換，不增行。

### 176. `xmicjezl`（整數溢出標注提示）首輪實作：走查、抑制狀態表、內建回傳型別（FIXED 13／REGRESSED 0）（2026-11-30 第七十七輪）

- **動因**：§175 residual ③ 點名 L3 未實作 lint 族中 **xmicjezl 規模最大（44 檔）**——它不是「漏報」而已，而是自舉 SUT 的 vet 完全沒有這條 lint；要讓 ctl 的 151 個 xmicjezl 站點有對應，必須把 `ValidateIntOverflow` 的走查與標註感知語意完整移植到 `compiler/src/ps.no`。
- **根因／語意查明**：`checker.go` 的 `walkExprForIntOverflow`／`walkStmtForOverflow` 只對 `+ - *` 與「任一側有號」的 `/` 發 HINT（LEV=0、SRC=`nolang-overflow`、CODE=`xmicjezl`），位置取 Infix 的 op token；但 **LetStatement 的抑制口徑**才是主要門檻——`s.Type == nil && declared[s.Name.Value]` 長成 `?T`（option）時直接 `return` 不發（`declared` 由 `collectFuncDeclared`＋`registerInferredNonIntLet`＋`collectLetsInStmts`＋`sem.FuncVarTypes` gap-fill 構成），而被標註語句由 `overflowAnnotatedNode` 跳過；此外 ctl 在 merged vet 前已用 `monomorphizeGenericStructs` 移除未特化泛型模板陳述，泛型 surface 方法體根本不進走查。SUT 單檔看不到 merged 模組表，故「推斷綁定型別」必須以 `ps-ovf-seen-*` 狀態表就地重建（首次綁定決定 0／1）。
- **本輪異動**（`compiler/src/ps.no`；`drv.pack-merge` 維持 ln\*16777216+col 穩定合併；重建 `tmp/notok/noc-s176g`）：
  1. 新增 `ps-ovf-hints` 入口與 `ps-ovf-decl/-decl-blk/-root/-stmt/-expr/-branch/-blk/-if-group/-sm/-push/-get/-put/-cls/-dot-ty/-val-type/-infer-let/-infer-type/-tmpl-scan/-tmpl-skip/-annotated`，逐段鏡像 Go 走查（含 GroupedExpression 不遞迴、Index 遞迴左與下標、SurfaceMatch 走 `walkSurfaceMatchChildren`、If 運算式三分支）。
  2. `ps-ovf-seen-get/-set`（key `os:<fn> <name>`）：**s176d 修正**——舊版把 `ps-ht-get` 回傳的值誤當 slot 索引再 `at-i`，導致 set(1) 後 get 讀到別槽回 0、二次賦值不再抑制（aes 718/785/790 回歸即此）；改為直接採用 ht-get 的值（缺鍵回 -1）。另在 FD 分支略過 `-tmpl`／`<tmpl>.` 泛型模板。
  3. 內建回傳補斷：`format`／`char-to-str`／`i64-to-str`／`f64-to-str`／`bool-to-str`／`byte-to-str` → `str`；`str.byte` → `byte`（修 tests/aes-vectors 13:15／24:15 與 hpack 783:19 的 `val + ((b & 127) << m)`）。
  4. 帶容器型別（`[]T`／`[N]T`）的**陣列字面值不發提示**：ctl 端 lowering 把元素內的溢出算術捕獲成 `__cap_N` 暫存（元素無法持有 option），原陳述因宣告表被補成 `?T` 而靜默；如實镜像（修 tests/async-arg-retain:133、tests/arr）。
  5. **s176g 收尾**：新增 `ps-ovf-og-get/-set`（key `og:<fn> <name>`）記錄「名字由點呼叫（`recv.method(...)`）繫結」；`ps-ovf-infer-let` 在推斷值為 DOT-CALL-EXPRESSION 時標記 og=1。另在 K-INFIX 的「`-` 拼接保守不發」判定中，若兩側皆 Identifier、`ps-ovf-get` 為空且任一側 og=1，即判 ambiguous（`amb=1`、`go=0`）。此二者修掉 s176f 唯一的 REGRESSED `tests/hpack.no:272:23`（`enc-out = enc-out - enc2` 字串拼接被誤當有號整數）。
- **證據**：定向探針 30+ 支（一次性 scratch：y1–y4／z1–z16／w1–w10／x1–x2；另 p176k/l 教訓：任何「ctl 無 hint」的探針必先確認 ctl 無 compile ERROR，否則 lint 整批跳躍）。迭代 s176→s176b→s176c→s176e→s176f→**s176g**：7 個 REGRESSED（link/map/aes/tests-aes-vectors/tests-arr/tests-async-arg-retain/hpack）依序清零，終態 **FIXED 13／REGRESSED 0／STILLDIFF 76／SAME 275**、TRUEREG_vs_f=0（見 `tmp/s176g-classify.txt`）。L3 全站點 364 檔：DIFF-vs-ctl 由 §175 的 **89 降至 76**；xmicjezl 站點口径 A（排序集合）ctl=151／SUT=105、交集 90（ctl-only 61 站／22 檔、sut-only 15 站／7 檔），口径 B（逐行有序）序列差同為 28 檔，無純排序造成的假差異（見 `tmp/s176g-xmz-A.txt`）。**⚠️ 中途否證**：s176h 曾試「巢狀深度抑制」（`p.ovf-d`＋頂層算子判定），表面令 FIXED 14／DIFF 75，但探針複查顯示其前提錯誤——v5/v7/n1/n2/p1/p2 的 ctl hint 全為 `ovfhndld`（非 xmicjezl），q2–q4 更直接回 `15w45dqk` 使 lint 整批跳過；該規則製造 19 個新 sut-only 假陽性，故**回復 s176g 口徑**，本節數字以 s176g 為準。
- **⚠️量測環境記註**：SUT 為 `tmp/notok/noc-s176g`（sha256 前綴 **`cc5cb8497f5e17da…`**、4,686,120 B、mtime **Nov 30 16:35:02**）；本輪終了時 `compiler/src/ps.no` 為同一修訂（sha256 **`61807d0cdf141ade…`**、**14,863** 行），以其重建的 `tmp/notok/noc-s176final`（**`571914c1168fe3e0…`**）在 364 檔 corpus 上逐檔**逐位元相同**（`diff -rq` 0 差異），佐證來源與量測二進位等價。ctl 快照 `tmp/notok/ctl-stable`（**`ff92e6009b1bb28c…`**、31,645,202 B）；基線 `tmp/notok/noc-s175e`（**`365da9bbdbe01ac9…`**）；L4 golden `tmp/s174-mir-candidate-binno.tsv`。擷取以 `< /dev/null` 跑 `while read`（避免 `tests/stdin*.no` 吞清單）；本節儀錶皆取自完整 364 檔。
- **收斂量測**：self-parse 16 模組**逐位元相同**（含 ps.no AST 輸出）；標準 180 支矩陣 **SAME=180／DIFF=0**；L1 **PASS**、L2 **PASS**（各 SAME=364／DIFF=0；oracle 覆蓋 404,119 行、0 行 `<unknown>`、71/71 節點型別）；smoke ctl／sut rc=0、輸出逐字相同（`len: 3`／`abi: 3`／`ulen: 9`／`elen: 0`）。L3 見上。L4：**UNAVAILABLE**——凍結 golden 自檢本身受 `_jp7` 漂移阻塞（golden=(0,cdfe3ab242ee) vs ctl=(1,e3b0c44298fc)），非本輪造成（見 §173–§175）。
- **Residuals**：
  ① **REGRESSED 已清零**（s176f 的 hpack:272 由 og 點呼叫來源表修復）。
  ② **ctl-only 61 站（22 檔）**：bigint、des、rsa、tdes、x25519、x509、dom、fmt、http、net、server、tls、unix、number、process、str、time、comptime、index-compare、iter-place-write、number-3、number-more——主因是**跨模組函式簽章／方法回傳型別未建表**，以及 lowering 後上下文（SurfaceMatch 解包、safe-index）與 SUT 走查落差。
  ③ **sut-only 15 站（7 檔）**：tests/chan 7（45–90 的 SurfaceMatch arm／`<- c:` 內推斷 let 未走到 seen 抑制分支）、multipart 3、quic 1、arr 1、explicit-std-import-builtin 1、iter-place-write 1。
  ④ **其他 lint 族照舊**：ovfhndld／tcpoxtfd／kzsepkro／i3k422u3／m2fh7rfg／0cccc2ei 等未實作（§175 residual ③）。
  ⑤ **L4 UNAVAILABLE**（同 §175 residual ⑤）。
- **⚠️下一輪建議**：① 仿 `ck-sup.no` 生成 **std 簽章表**（函式名／方法名 → 回傳型別）供 `ps-ovf-val-type` 查詢，可回收 residual ② 的大部；② 統整 P1 走查抑制口徑——把 SurfaceMatch arm／`<arm>:` 內的推斷 let 一律納入 `ps-ovf-seen-*`，清掉 residual ③ 的 tests/chan 7 站；③ 之後再可依構造族攻 L4 M4-d SHS。
- **行數自述**：本節末尾 `wc -l` 為 **2,445** 行（§175 輪末為 2,423，**+22**＝本節新添的行數，含開頭分頁線）。導覽（第 3 行）為**行內**置換，不增行。`compiler/src/ps.no` 本輪後為 **14,863** 行。

### 177. `ps-test` 六紅清零：多重指派尾隨逗號的 `skipToStatementEnd` 鏡像（2026-12-08 第七十八輪）

- **動因**：`./bin/no run compiler/tests/ps-test.no` 長期停在 **46 passed / 6 failed**，被當成「自舉既有缺口」放著。這 6 條並非同一病因 —— 分診後是「4 條 want 過期 + 1 條 SUT 真缺陷 + 1 條 src 用了已廢棄語法」。
- **分診方法（可複用）**：want 是「L2 oracle 實測取得」的歷史快照，oracle 本身（`./bin/no ast`）會隨 Go parser 演進而變。所以第一刀不是看 SUT，而是**先跑 oracle 看 want 還站不站得住**：把 6 條 src 寫成臨時檔逐個 `no ast`，與 want 對比。
- **四條 want 過期**（SUT 其實早已與現行 oracle 一致，是期望值沒跟上）：
  1. `MatchArm{..., bindingVariant: nil}` → `bindingVariant: `（`NilLiteral` 臂不再填變體名），涉及 `match-newline-empty-arms`、`match-blockmatch-fallback-extract`、`match-unreachable-warn-option` 三檔共 3 處。
  2. `op-overload-return-strip`：Go 側的 `stripOperatorOverloadReturn` **已整支移除**，`c = a._mul(b)` 現在推 `?t`（含 `NullableType` 節點）而非剥成 `t`。want 與該節的「規則B」註解一併改寫 —— 這條規則的方向已經反了，留著會誤導下一個人。
- **一條 src 失效**：`lone-type-name-statement` 原本用 `x = (x & 255) u64` 演示「後綴 cast 尾部的 `u64` 独行成句」。該 cast 語法現已被 parser 拒絕（`tlwmf1le`：explicit type cast `expr u64` is not allowed），整個 src 直接 parse error。改成 `x = x & 255`，保留真正要釘的那半（裸型名独行 ⇒ `LetStatement{name: u64, type: u64, value: }`）。
- **一條 SUT 真缺陷**：`multi-assign-index-target-no-swallow` 的 SUT 比 oracle 多一顆 `ExpressionStatement{nil}`。
  - **根因**：Go `parseMultiAssignStatement`（`stmt.go:986-988`）尾端調 `skipToStatementEnd()`，`y, z = 1, 2` 的 RHS 只取首值 `1`，留下的 `, 2` 由它吞掉 —— 循環從 `,` 起走，遇 `INT`（`isStatementBoundary` 成員）即停，於是 `2` 仍是一條正常陳述，**中間不生任何節點**。SUT 的 `ps-parse-multi-assign` 沒有這一步 ⇒ `,` 落到語句層，`parseExpression` 回 0，撞上 s169 的「幽靈 nil 陳述」分支（`ps-parse-expr-stmt` 尾端）⇒ 多一顆節點。
  - **對照實驗**（確認是「前一句有沒有 skip」而不是 token 本身）：`y = 1\n, 2` 與 `y, z = 1, 2` 都**不**產 nil（前一句的 skip 把 `,` 吃了），而檔案開頭就是 `, 2` 時**會**產 nil（沒有前一句）。這正是 `skipToStatementEnd` 的指紋。
- **本輪異動**（`compiler/src/ps.no`，+37 行）：
  1. 新增 `ps-stmt-boundary(typ)` —— 逐條鏡像 Go `isStatementBoundary`（`stmt.go:2423-2487`）的 40 餘個成員（含 `MUL`/`STAR-STAR`/`LABEL`/`RARROW`/`QUESTION-ASSIGN`/`AWY`/`CO`/`ELLIPSIS3`/`ARROW`，以及 `IN`/`UNDERSCORE` 這兩個「關鍵字當名字」的邊界）。**NEWLINE 刻意不在集合內** —— skip 的本意就是跨行。
  2. 新增 `ps-skip-to-stmt-end(p)` —— `ps-peek != EOF && ps-stmt-boundary == 0` 就 `ps-bump`。與破壞性的 `ps-skip-trivia` 完全分開。
  3. `ps-parse-multi-assign` 尾端補 `p.in-match == 0 -> ps-skip-to-stmt-end(p)`（同 Go 的 `!ctx.contains(CTX_MATCH_ARM)` 守衛）。
- **證據**：`ps-test` **46/6 → 52/0**；另以一支臨時探針把 6 條 src 的 SUT dump 與 `./bin/no ast` 逐字比對，**5/5 SAME**（修前 c4 是唯一 DIFF）。自舉其餘四檔持平：`ast-test` 48／`lx-test` 81／`tok-test` 62／`util-test` 27，全 0 紅。
- **⚠️ `ps.no` 的 fmt 債**：`no fmt -d compiler/src/ps.no` 報 **252 個 hunk**（塊首空行、空臂體展開、導入排序等）。已核對 HEAD 版同樣是 252 ⇒ **本輪 +37 行未引入任何新差異**；整檔歸零屬獨立工作項，不在本輪範圍。
- **行數自述**：`compiler/src/ps.no` 14,863 → **14,900**（+37）；`compiler/tests/ps-test.no` 776 → **781**（+5）。本文末為 **2,464** 行（§176 輪末 2,445，+19＝本節行數）。**導覽（第 3 行）本輪未改** —— 它已落後 §172–§176 五節，單獨補 §177 只會更不一致，留待一次性重寫。

### 178. `co` 进自举链：就地降级 + 任务级 deadline + 写穿闸（2026-12-11 第七十九轮）

- **动因**：`co` 与 `pr` 在 Go 侧是同一套任务模型的两条腿（`#{timeout}` + `it.cancelled()`），
  `pr` 已在 §171/§178-s 落地，`co` 却整条 unsup —— 任何用到 `co` 的源文件在自举链上产不出码。
- **可降级的理由（实测，不是近似）**：Go 的 `co` 在 spawn 点 **run-until-park**
  （`awy { co { print('CO') } print('BODY') }` ⇒ `CO`/`BODY`/`TAIL`），而自举链没有
  `ipc`/`chan` ⇒ 块体内不可能出现 park 点 ⇒ 「就地跑完」与 Go 同序。
  ⚠️ 前提一旦破（自举链接入通道），这条降级立即失效，见 `nolang-ipc-task.md` §10.1。
- **本轪异动**：
  1. `mir.no` 新增 `OP-TASKBEGIN(135)` / `OP-TASKEND(136)`；`cg.no` 各一条发射臂
     （begin 有结果值 = 旧 deadline，end 无结果值）；`cg-runtime.no` 新增
     `@nolang_task_deadline_ms` + `@nolang_task_begin/end`，并把
     `@nolang_process_cancelled()` 改成 **task ∨ process 两臂取 or**（Go 在没有
     current_task 时走进程臂，`pr` 子进程常态如此 ⇒ 对 `pr` 不是近似）。
  2. `ps.no`：`#{timeout}` 落 `ExpressionStatement` 槽 0 —— **对每条表达式语句都写**
     （'0' 表示无）。Go 有两条路都写这个字段：附着路径（`annotation.go:360`
     `attachAnnotations`，对**任何** ExpressionStatement 套值，`pr`/普通调用走这条）
     与行注解路径（只对包 `CoExpression` 的套值，`co {` 的注解**无法附着**，因为
     CO 不在附着目标集合）。只认后者会漏「`#{timeout}` + 普通调用」。
  3. `h2m.no`：`h2m-lower-co`（参数不能叫 `co`，那是关键字）+ `h2m-lower-let` 的写穿闸。
- **写穿闸的判据演进（两次走错都留在这）**：
  | 判据 | 结果 |
  |---|---|
  | `c.names` 下标 < `cobase` | `mem==1` 前扫描先铺**整函数**局部量 ⇒ 块内 let 判成块外，误杀 4 条 |
  | AST「块体内有同名 let」 | 分不清「块内新宣告」与「再赋值块外」，`x = 1; co { x = 9 }` 漏判 |
  | ✅ `c.lex` 词法序表 | 只由 `h2m-lower-let` 在降级到那条 let 时追加 ⇒ 入口长度正好切两块侧 |
- **顺带修掉的 asp 表两处**（本轮引入、被 ps-test 抓出）：
  1. `gen_ast_spec.py` 的 `header_scalars`：整头体 `d.nodeString(n.X)` 必须**先**认成
     `node_of`（nil 走 absent），再退回纯量分类 —— 顺序反了会让 `ReturnStatement`
     这类「有值印摘要 / 无值印 `{}`」的节点恒印 `<nil>`。
  2. `fields(...)` 里的 `d.nodeString(n.X)` 同样是 `node_of`（`ExpressionStatement`
     要同时表达「子节点摘要」与 `timeout` 纯量）；配套把 `ast.header` 从「nof 与
     纯量互斥」改成「先摘要、再纯量」的单一序列。
- **`ast.wanted` 的 P-NON-ZERO 改判空槽 = 0**：`ast.add(K-EXPRESSION-STATEMENT)` 的合成点
  有 ~15 处不经过 `ps-parse-stmt` 尾部（wildcard `-> b`、inline-if 体、match 臂值…），
  它们不写槽 0 ⇒ 若把空槽判成非零，dump 会印 `ExpressionStatement{b, timeout: }`
  （实测 ps-test 四条当红）。逐点补 '0' 会漏，改在渲染端一次收口；代价是「漏写一条真有
  timeout 的语句」会静默不印，只有正向用例能抓（ps-test 的 co/pr 三例）。
- **证据**：`ps-test` **61/61**、`h2m-test` **1482/1482**、`cg-test` **395/395**、
  `ast-test` 48/48、`go test ./parser/ ./parser/dump/` ok；`co`+`#{timeout}` 的 dump 与
  Go `p.SkipLowering = true` oracle **11 例逐字 SAME**（co 块/调用、pr、普通调用、
  let、注解链、co 内含 if）。
- **顺带**：`cg-test` 的 `test-proc-deadline` 两条断言（`%nz`/`%r0 = and`）在
  cancelled() 改成两臂后已过期，本轮一并更新为 `%tz/%th`+`%pz/%ph`+`%r0 = or`。
- **未做**：`ipc.child-reset` / `parent-drop` 的端点交接 —— 自举链没有 `ipc.ep` 与
  `net` 级 builtin，规模远大于 `co`，前置条件写在 `nolang-ipc-task.md` §10.4。

### 179. `net` 级 builtin 进自举链 + `pr` 的义务 ①（端点交接）（2026-12-11 第八十轮）

- **动因**：`pr` 的四条组尾义务里，① （清场）一直空着 —— 理由写的是「自举链没有 ipc」。
  本轮把这条理由拆开验证，结论是**原计划的两个前提都不成立**：
  1. 自举链**没有模块级变量**（`compiler/src` 全篇零处）⇒ `ipc._OPEN` 那张注册表搬不进来；
  2. 自举链**不解析 `#` include**（实测 `# compiler/src/ix` + `ix.inc(1)` 在 SHS 落
     `CallExpression unsup`，同一份源在 Go 下正常）⇒ 模块化的 `ipc` 根本进不了自举链，
     `ipc.ep` 这个「类型」也就无从进入。
- **于是换地方落地**：登记表搬进 **runtime**（`cg-runtime-ios`，静态数组 64 项）。
  `socketpair` 建对时登记两颗、`net.close` 时注销、`pr` 子进程起来时整表关掉 ——
  与 std 的 `_OPEN` 同效（fork 的 CoW 副本正好给子进程「fork 那一刻」的视图），
  但不需要 Nolang 侧有全局变量。
- **本轪异动**：
  1. `mir.no` 四条新 op：`OP-IOSPAIRA(137)` / `OP-IOSPAIRB(138)` / `OP-IOCLOSE(139)` /
     `OP-FDCLOSEALL(140)`。为什么 pair 要拆两半：`socketpair(2)` 一次给两颗 fd，而自举
     MIR 每条 op 只有一顆 dst；「多结果」在自举链里靠「回传结构体 + 逐栏 STRUCT-GET」
     实现，libc 级 builtin 回不了结构体 ⇒ 只能背靠背两条 + runtime 暂存槽。
  2. `cg-runtime.no`：`@nolang_ios_reg/unreg/close/close_all/spair_a/spair_b` +
     `socketpair`/`close` 的 libc 声明 + 三枚内部全局。
  3. `h2m.no`：`net.close` 走三处接线（scan 槽宽 / `recv-is-host` 认领 / 发射臂）；
     `a, b = net.socketpair-dgram()` 在 `h2m-lower-multi-assign` **先于** `h2m-lower-expr`
     判断（那条路只会 gate 或错绑一颗）；`h2m-spair-call` 共用判据；前扫补一支按
     spair 口径铺两颗 TY-I64 槽（否则 `mem==1` 时 `h2m-var-write` 查不到名字直接 mark）。
  4. `pr` 两条分支（调用形态 / 块形态）在 fork 之后、执行体之前发 `OP-FDCLOSEALL`
     （`h2m-emit-fd-reset`）。
- **受限子集的契约（必须写在使用侧）**：`pr` 执行体**不得使用**父侧端点 —— 自举链没有
  型别表，**算不出 `keep`**，只能全关。Go 那边 `child-reset(keep)` 的 `keep` 恰好是
  「块体捕获到的 `ipc.ep`」。父侧 `parent-drop` 在 `keep` 恒空时是空操作 ⇒ 不发。
- **一条实测出来的 Go/SHS 分歧（不是近似，是差別）**：同一份
  `a, b = net.socketpair-dgram(); awy { pr { net.close(a) } }`，
  Go 里子进程 `close(a)` 回 **0**（Go 的 `_OPEN` 只由 `ipc._track` 登记，裸
  `net.socketpair-dgram` 不登记 ⇒ child-reset 没东西可关）；自举链回 **-1**
  （登记点下沉到 `socketpair` 本体，因为自举链没有 `ipc` 模块）。**自举侧更严**，
  对「父侧端点漏进子进程」这件事是真的堵住了；代价是与 Go 的行为不再逐字相同。
- **证据**：
  - `h2m-test` **1500/1500**（+18：spair 背靠背与绑反鉴别 / `net.close` / pr 两形态清场顺序 /
    单值位置 spair 必须 unsup / 局部同名 `net` 遮蔽）；
  - `cg-test` **419/419**（+24：6 个 helper 形状 / 两颗 fd 都登记 / 失败清暂存槽 /
    close_all 清表 / 两处 libc 声明 / 四条 op 发射形状 + 两条反向）；
  - `ps-test` 61/61、`ast-test` 48/48 不变；
  - `cg-runtime-ios` 的 IR 单独喂 `llvm-as` + `clang` 通过（补 `declare` 后零错误）；
  - SHS 端到端（`compiler/dist/compiler run`）：父侧 `fds 5 6` → 子进程 `close(a) = -1`
    → 父侧 `close a/b = 0/0`；**对照**：子进程清场后自建一对（fd 号被复用成 5/6）、
    关自己那颗回 **0** ⇒ `-1` 确实来自清场，不是 `close` 坏了。
  - `no build compiler` rc=0，6m46s。
- **未做**：`net.net-send` / `net.net-recv` / `net.poll` —— 交接不需要它们，而它们要动
  str 缓冲区的可变写（`net-recv(fd, buf, n)` 要写 `data` 并回写 `len`），风险面比
  `close` 大一个量级。当前自举链上「子进程参与通信」这条路仍不成立。
- **顺带发现的既存缺陷**（与本轮无关，别顺手改）：`compiler/tests/cg-runtime-test.no`
  自身编译不过 —— 全篇 `cg-runtime-prelude(...)` 未加限定名（`trdj5rp8`）。用 `git show
  HEAD:` 取出同一份文件跑，错误一字不差 ⇒ 先于本轮存在。

### 180. 单输出结构体的结果参数改走 in-out（SHS 追平 Go 的 ABI）（2026-12-11 第八十一轮）

- **动因**：`no vet compiler/src` 的 510 条 `inparmut` 里，最大的一股是 `c h2m-ctx` 被当作
  **输入参数就地改**（`c.xxx = …` / `c.vec.push()` / 把 `c` 传给会改它的函数）——
  实测（`no vet compiler/src/h2m.no`，其 import 闭包只到 `ast.no`）：328 条中 `h2m.no` 216 条
  （`c` **166** / `agg` 25 / `s` 13 / `l` 10 / `t` 2）、`ast.no` 112 条（`o` 88 / `t` 24）；
  全树的另外 182 条落在 `ps.no` / `drv.no` / `cg.no` 等。checker 的规则是
  「输入参数是只读借入」，正解只有一条：**把被改的容器移到输出参数组**。而自举链（SHS）的
  「输出参数」当时是「零值局部量 + 返回值」，与 Go 的「调用方槽的可写借用」语义不同 ——
  照 Go 的写法迁移过去，会得到一份 Go 编对、SHS 编错、且 `no build compiler` 依然报成功的产物。
  所以先追平 ABI，再谈迁移。
- **两条后端的现状（本轮开始时）**：

  | | 结果参数 |
  |---|---|
  | Go | `define void @f(..., %T* %p)`；`call @f(..., %T* @v)` —— 调用方槽的指针 |
  | SHS | `h2m-func-sig` 对 `real-outs == 1` 只做 `ret = rc`（结果参数型别成了**返回值型别**）；`OP-CALL` 的实参池里没有槽地址；`real-outs > 1` 走 `__mr__` 聚合结构体回传 |

  旁证：`h2m-new` 必须 `c = h2m-ctx{ 逐字段 }` 整体构造 —— 因为它读不到调用方的旧值。
- **本轮异动（基础设施 + 调用侧三档）**：
  1. `mir.no`：`TY-PTR-BASE = -1000`（结构体指针码 = 基址**减** sid ⇒ 码恒 ≤ 基址）、
     `TY-VOID = -1`、`OP-CALL-OUT = 141`。
     指针码取负区的理由：既存判据 `ty >= TY-STRUCT-BASE` / `ty >= TY-SVEC-BASE && ty < TY-STRUCT-BASE`
     对负数天然不命中，不必回头给几十处加下界；新判据统一写 `ty <= TY-PTR-BASE`。
     `TY-VOID` 不能取 0（0 是 TY-I64，`define i64` 会静默错 ABI）。
  2. `cg-runtime.no` / `cg.no`：`ty-name` 认 `void` 与 `%struct.sN*`；`val-prefix` 认指针 →
     `%sts`（结构体**槽**命名空间，与值 `%st` 分开）；`OP-CALL` 在 dst == 0 时发 `call void`；
     `OP-RET` 在 `retty == TY-VOID` 时发 `ret void`；新增 `OP-CALL-OUT` 发射臂
     （末参恒为 `%struct.sN* %sts<槽>`）。
  3. `h2m.no`：`h2m-sig-ret-code`（把 TY-VOID 还原成「末位指针形参背后的结构体码」）+ 三档调用侧
     + callee 侧绑定 + 实参计数口径。
- **调用侧三档**（`h2m-lower-call` 的 `rt == TY-VOID` 分支）：
  | 档 | 条件 | 动作 |
  |---|---|---|
  | ① | 赋值目标在 `mem==1` 下已有同型别槽 | 直接把该槽传进去（callee 写的就是调用方内存，无需交回值） |
  | ② | 目标只有值（`mem==0` 直线式） | 开临时槽（`OP-STALLOC`）、拷入现值、调用、`OP-STLOAD` 交回，由 `var-write` 重绑 |
  | ③ | 纯表达式位（`mk().x`） | 同 ②，但不拷入 |
  目标槽的来源存的是**名字**（`c.io-name`）而不是槽 id —— 槽是否存在取决于 mem 模式与前扫有没有
  给出正确型别，只有到调用点查表才知道。
- **callee 侧绑定**：`mem==1` 把结果参数名**直接落到入参指针槽**（`vids = 形参位次`、
  `tys = 结构体码`）—— 此后 body 的读是 `load %sts<p>`、写是 `store …, %sts<p>`，写的就是调用方内存，
  出口那次 `STSTORE` 变成自存自（只为给回传链一个值 id）；
  `mem==0`（直线式）绑在入口 `STLOAD` 出的值上，出口 `STSTORE` 拷回。
  **为什么不做「本地槽 + 拷入/拷出」**：拷贝入要读调用方那块可能未初始化的内存（poison），
  而直绑指针槽既零搬运又与 Go 逐义相同。
  配套要拦掉 `h2m-slot-decl` 给同名 let 重铺槽 —— 否则 `c.vids` 被改写成另一颗 alloca，
  入参指针与名字当场脱钩（值永远回不到调用方）。
- **三条必须同时成立的前置**（缺一条就是静默错码，`h2m-test` 抓不到、LLVM 才炸）：
  1. 赋值降级在降 RHS **之前**把目标名写进 `c.io-name`，降完清空；
     且只认【直接调用】形态（`x = f(g())` 里先降的是内层 `g`，认领会把槽让给 g）。
  2. `h2m-ty-of` 的调用臂必须经 `h2m-sig-ret-code` 还原结构体码 —— 否则前扫给 `x = f()` 铺不出槽
     （`ty = -1` ⇒ `h2m-slot-decl` 计 unsup，整函数不产码）。
  3. 调用的**实参计数口径要扣掉末位指针形参**（`want-n`）—— 否则零参调用被判「缺参」整条落闸门，
     实测 `q = f()` 会连坐 2 条 unsup（CallExpression + 后续读 `q`）。
  4. 出口的「输出参数从未赋值」门禁（`rid == 0 && frt != TY-I64 && frt != TY-OPT`）要排除 `TY-VOID`，
     因为 in-out 函数 `rid` 恒 0 是常态。
- **证据**：
  - `h2m-test` **1509/1509**（+9：`test-s181-inout-slot` 三条形状 + 把 18 条旧「按值返回」断言
    更新为 in-out 形状；涉及 s99b / s99c / s99d / s99f / s99k 五族）；
  - `cg-test` **425/425**（+6：`test-inout-abi` —— `define void` + 指针形参 + `ret void`、
    `call void @f(i64 %v1, %struct.s1* %sts7)`、槽不得渲染成 `%st7`、无普通实参时不留前导逗号）；
  - `no build compiler` rc=0（6m56s）；
  - **SHS 端到端**（`compiler/dist/compiler run`）：`mk()` 返回结构体 → `5 / 7 / 12`；
    `q = bump(9)`（callee 写 `p.x = k`）在 Go 与 SHS 两侧都出 `9 / 2` ⇒ 写入确实落在调用方槽；
    含 `str` 字段的结构体连发两次 `mk()` 两侧都出 `1 / 1`；多输出 `__mr__`（`x, y = pair()`）仍 `1 / 2`。
- **多输出的真实 ABI（2026-12-11 深夜实测，更正本节初稿的判断）**：
  本节初稿写「多输出仍走 `__mr__` 聚合 = 与 Go 同义」，实测**不成立**。Go 权威
  （`no build -v` 的 `.ll`，tmp/mr/e2e8）对 `mk2 = (k i64) (p Point, v i64)` 出的是
  `define void @mk2(i64 %p0, %Point* %p1, i64* %p2)`，调用点 `call void @mk2(..., %Point* @a, i64* @b)`
  —— **每个输出各一颗指针形参，含 i64**。SHS 的 `__mr__` 聚合是另一套语义：
  - e2e8（callee 只写 `p.x = k`、留 `p.y` 不动）在 Go 侧 `5 / 7 / 5`（旧值保留，是 in-out）；
    SHS 侧直接 **`unsupported constructs: 4`（BlockStatement×2 / Identifier×2）** 整函数不产码——
    聚合回传的 callee 手里没有调用方那块结构体，`p.y` 无从保留，连降级都落不下来。
  - 全部字段都整体重写时（e2e7）SHS 能出 `5 / 5 / 5`，于是「聚合也能跑」只是全量赋值下的假象。
- **因此「把 c 移进输出组」的现实前置**（按需要排序）：
  1. **结构体输出改成指针形参（多输出同样适用）**：`h2m-func-sig` 对 `real-outs > 1` 也要把
     **每个结构体输出**追加成 `TY-PTR-BASE - sid` 形参；非结构体输出剩下 0 个 ⇒ `ret void`、
     剩 1 个 ⇒ 它就是返回值（hybrid）；剩 ≥2 个 ⇒ 仍需「全部输出各一颗指针」（含 i64 指针型别，
     cg 要为非结构体 pointee 备槽命名/型别名，工作量大一档）。
     调用侧要一次传 N 颗槽（`OP-CALL-OUT` 由一个槽扩成槽表），callee 逐个绑、出口逐个写回。
     h2m.no 里 `c` 作为输入参的 47 个函数中：输出 `(c)` 的已覆盖（s181 单输出）、
     `(c, 一个标量)` 的 44 个走 hybrid 即可，`(c, r i64, pty i64)` 的 1 个
     （`h2m-lower-safe-index`）要全指针档。
  2. **临时槽的池化**：③ 档在 `mem==1` 的循环体内会逐轮 `alloca`（48B/轮，栈按轮数线性增长）。
     正解是把临时槽改成 entry 里的「按型别池」（每次 call-out 借一颗、`STLOAD` 完即还），
     这要求前扫先数出各类结构体的最大并发深度。
- **探针踩坑（值得记，避免再次误判 SHS 语义）**：
  - SHS 的 checker **不给算术表达式合成 `?T`**：`v = k + 1`（`v` 声明 i64）在 SHS 侧静默通过、
    在 Go 侧报 `15w45dqk`。用这种函数体做探针，`t: { ok -> it -> 0 }` 在 SHS 上取的是**兜底臂**
    （因为 `t` 根本不是 option），表现为「多输出第二个值恒 0」——第一版探针据此误判了 `__mr__`。
    改成 `t = s.to-i64()` 这种真 option 后两侧一致（`42 / 0`）。
  - `compiler/dist/compiler` **不能**用来跑「导入 `compiler/src/h2m` 再 dump IR」那类探针
    （`CallExpression x7` unsupported）；IR 只能由 `bin/no run <harness>`（Go 侧 h2m）或
    `bin/no build -v`（Go 原生后端）拿到。SHS 侧只能跑端到端可执行档做行为对比。
- **顺带记一笔**：本轮把 `cg.no` 一处既存 `idxbruse`（`cty[k]` 裸索引）改成块匹配 ——
  `no vet compiler/src/cg.no` 之前就带着这个 check 错误（不是本轮引入）。

### §183（2026-12-11 深夜）自举闸真·通过 + 编译器内存泄漏定位

**一、`unsupported constructs: 2` 是误诊，SHS 自编译其实已经通了**

此前用 `./compiler/dist/compiler build compiler/main.no` 判定「自举还差 2 条」——**路径错了**。
`cmd-build` 对**单档**走 `drv.build-to → drv.build-ll`，那条路**不做 `#` 导入合并**（见 §11 后 ⑧ 的
界線注），所以 `main.no` 里的 `drv.dispatch()` 必然解析不到 ⇒ 恒出
`CallExpression x1 / Identifier x1`。它跟自举能力无关，是「单档口径」的必然结果。

正确的闸是**目录口径**（`build-pkg-to → drv.pkg-ll`）：

```
./compiler/dist/compiler build compiler -o /tmp/noc-s2     # rc=0，80s，4.80MB
/tmp/noc-s2 build compiler -o /tmp/noc-s3                  # rc=0，40s，字节数相同
```

⇒ SHS 能完整自编译，且 S2 能再造出同尺寸的 S3（`s2/s3/s4` 只有 build-id 字段不同，
`cmp` 在 char 217 处首次不同，属链接期 stamp）。**这是本轮最硬的里程碑。**

**二、内存泄漏：两链同症，量级 GB～十 GB 级**

| 命令 | Go 链 `bin/no` | SHS 链 | 峰值 RSS（SHS 编译器） |
|---|---|---|---|
| 自编译（目录口径） | 8m47s | 80s | **25.2 GB**（`/usr/bin/time -l` peak footprint） |
| `ast compiler/src/h2m.no`（解析+dump 单档） | — | — | **11.5 GB**（改前）→ 10.2 GB（改后） |
| `ast tmp/leak/int800.no`（合成 800 条 let） | — | — | **1.60 GB** → 1.35 GB |
| `ast tmp/leak/int1600.no` | — | — | **6.50 GB** → 5.49 GB |
| `tokens compiler/src/h2m.no` | — | 28 MB | 词法侧干净 |

**关键判据（都是实测，不是推断）**：

1. **两条链漏得一模一样**：`./compiler/dist/compiler ast tmp/leak/int800.no` = 1599504384 字节，
   `/tmp/noc-s2 ast tmp/leak/int800.no` = 1599094784 字节（差 <0.03%，是同尺寸的两次独立进程）。
   ⇒ 泄漏不在某一条 codegen 里，而在 `.no` 源码与语言语义的共同缺口上。
2. **`leaks` 报「几乎每次 malloc 都泄漏」**：`Process: 5017738 nodes malloced` vs
   `5008250 leaks`（99.8%），头号根因是 `malloc in ix_at_s`（2.9M + 1.27M 份，每份 44B）。
3. **`heap` 报「67,000,014 个 32 字节活对象」**（n=1600，6 秒时，2.1GB），
   且**随 n 二次增长**（n=800→1.35GB、n=1600→5.49GB，4×）。32B ≈ 短串的 RC 块，
   ⇒ 有 O(n²) 份**仍可达**的短串副本被某处持有（`leaks` 只把不可达的算「泄漏」，故只报 4.2M）。
4. **成本绑在 `let` 语句上**：800 条 `print(1)` 只要 15.7 MB；800 条 `v0 = 0` 要 1.35 GB
   （≈1.7MB/条）；同名 `v = 0` 也贵（372KB/条），不同名再 ×4（⇒ 唯一字符串也是放大器）。
5. **CPU 侧同源**：`sample` 的 top 是 `ps_ps_ht_put / ps_ps_ht_get / ast_ast_str_intern /
   ps_ps_tok_typ`，全是「按表逐项扫」的形态——时间也是二次。
6. **诊断通道的硬限制**：本仓的 `.ll` 由手写 IR 发射，**没有 CFI**，Apple 的 unwinder 走到
   当前帧就停 ⇒ `leaks`/`malloc_history`/`sample` 一律只给 **1 帧**（`ix_at_s + 116` 这种），
   拿不到调用者。用 `NOLANG_OPT_LEVEL=-O0` 重建也一样（-O0 只保帧指针，不补 `.cfi_*`）。
   ⇒ **下一步要么给发射的 IR/汇编补 CFI，要么在 `ps.no` 侧加计数探针**，否则无法把
   O(n²) 精确定位到函数。

**三、本轮已落地（行为中性，有对拍保证）**

给两张热表的**探测路径**加「哈希旁路数组」，让探针只比 i64，不再每步做一次 `[]str` 下标读：

- `ps.no`：`psst` 新增 `ht-h []i64`（原始哈希）/ `ht-o []i64`（占用旗标），
  `ps-ht-put`（含重哈希）、`ps-ht-get` 全部改写；重哈希不再读字符串（旧表键唯一，
  沿探测链落第一个空槽即正确位置）。
- `ast.no`：`ast` 新增 `str-h []i64` / `str-o []i64`，`ast-str-intern` / `ast-str-intern-raw` /
  `ast-str-grow` 同口径改写。

验证：

- `no run compiler/tests/ast-test.no` **48/48 PASSED**；`ps-test.no` **61/61 PASSED**；
- `no build compiler` rc=0（8m47s）；
- **行为中性对拍**：改动前的 `-O0` 二进制（22:00 那份）与改动后逐字节比 `ast` 输出，
  `src/std/bufio.no`、`src/std/bigint.no`、`src/std/archive/gzip.no`、`compiler/src/ps.no`、
  `compiler/src/ast.no`、`tests/arr1.no`、`src/std/collection/deque.no` **7/7 SAME**；
- 内存收益：int800 1.60→**1.35 GB**、int1600 6.50→**5.49 GB**、h2m.no 11.5→**10.2 GB**（−16%）。
- ⚠️ `scripts/selfhost_diff.sh --levels L2` **实测 393/393 DIFF**（2026-12-12 00:5x，`--sut ./compiler/dist/compiler`，
  rc 全 0、`ctl_ok=393 / sut_empty=0` ⇒ 不是假通过）。**差异只有一种，是既存缺陷**：SHS dump 把方法接收者
  印成 `Parameter{name: self}`（Go dump 不印）。单档 `src/std/archive/gzip.no`：ctl 2259 行 / SUT 2263 行，
  4 条 `35a36 / 126a128 / 153a156 / 163a167` 全是 `> Parameter{name: self}`。
  用 12:02 的旧二进制（`/tmp/noc-s9`，改前）同命令复跑：**它的 dump 与当前 SUT 逐字节 SAME**，
  且与 ctl 的差异是同一批 `self` ⇒ 既存、非本轮回归。（旧记的「20/30」是更早、更小的语料口径，
  已作废；判 L2 时别只看 DIFF 总数，要按「除 self 外是否还有差异」看。）

**四、结论与下一步（按价值排序）**

1. 旁路数组只吃到 16% ⇒ 那 4.2M 份 `ix.at_s` 副本的主调用者**不在**哈希探针里。
   下一轮第一件事：**给 `ps.no` 加一个只计数的探针**（`psst` 里加 `cnt-*` 字段，
   `ast`/`vet` 结束时 `print` 出来），或给发射的 IR 补 CFI 后用 `leaks` 拿全栈——
   两者都能把 O(n²) 钉到具体函数。
2. 真正的结构性修法有两条，二者不互斥：
   - **源头侧**：`[]str` / `[]tk` 的 index read 在本仓恒产生「拥有所有权的副本」，
     而**表达式临时量没有解构点**（`ix.at-s(...)` 直接当实参、`'k:' - fn - ' ' - nm` 直接进
     `ps-ht-get`、`ps-tok-lit` 的 `it.lit.copy()`）⇒ 每次漏一份。语言侧修法是
     「语句末尾 drop 所有权临时量」（Go `hir2mir` 与 `h2m` 各一处），属语义级改动。
   - **源码侧**：把热路径的 `[]str` 线性扫描换成 id/SoA（`ps-*` 表存 i64 id、字符串只在
     命中时读），把「每次探测一份副本」降到「每次命中一份副本」。范围大但不动语义。
3. 与 §180 的 in-out ABI 的关系：**未证实**。两链同症只说明「不是某一条 codegen 的锅」，
   **不能**推出「s181/s182 之前就漏」——手头没有 s182 之前的二进制可比（`git` 回退被明令禁止）。
   要判定这一点，得在隔离 worktree 里用 s182 之前的源码另建一份对照二进制再量一次。

### §183 续（2026-12-12 凌晨）：两根因落地 —— `&&` 非短路 + 哈希恒 5381

上一节末尾列的「下一步第一件事」已完成：**只计数的旁路探针**把 O(n²) 钉到了具体函数，
并据此修掉两个真 bug。第三项（`leaks` 补 CFI）不需要了。

**一、探针方法论（可复用）**

`psst` 加 8 个 `cnt-*` 计数器（`cnt-stmt/peek/deep/scan/htg/htp/vt/mark`），
`drv.cmd-ast` 在 `NOC_COUNT` 非空时把 `ps.cnt-dump(p)` 打到 **stderr**（stdout 留给 dump 对拍）。
800 条 `v = 5`（`tmp/leak2/let_int_800.no`）的读数：

```
counts: stmt=802 peek=1340193 deep=1278409 verydeep=1234023 htp=3211 htg=2406 vt=1605 mark=1602
```

`deep`（`ps-peek-at` 次数）1.28M 中 **1 285 614 次来自同一个函数** `ps-is-cond-loop-prefix`
（占 96%）；而 `print(1)` 语料同格只有 3217 次。⇒ 病根不在「遍历」而在「哪里在遍历」。

**二、根因 A：`&&` 在本语言是【非短路】的（刻意设计）**

三处实现一致：Go 后端 `src/build/wasm/codegen.go:793`、wasm 后端、自举 `h2m.no:25`
（「邏輯 && || s68，复用 OP-AND/OR…非短路」）。实测 `0 == 1 && boom() == 1` 仍调用 `boom()`。

于是 `ps-parse-stmt` 里的守卫

```
tk.typ == tok.LPAREN && ps-is-cond-loop-prefix(p) == 1 -> idx = ps-parse-cond-loop(t, p)
```

**每条语句**都会跑一次 `ps-is-cond-loop-prefix`，而它扫到平衡 `)` 才停；语句里没有 `(`
时一路扫到 EOF ⇒ 单条 O(剩余 token 数) ⇒ 整体 O(n²)。
`print(1)` 语料便宜，只是因为前探撞到平衡 `)` 就停（53801 vs 1340193）。

**修法：不是嵌套闸，是函数内 O(1) 早退。** 嵌套写法

```
tk.typ == tok.LPAREN -> { ps-is-cond-loop-prefix(p) == 1 -> idx = … }
```

虽然也能短路（实测 `deep` 降到 6），但**会打乱 `ps-parse-stmt` 这条长臂链的后续臂分派**：
`(in[i]) != pad-len -> { … }` 被撕成 `ExpressionStatement{IndexExpression}` + 两条空陈述 +
条件残缺的 `IfExpression`（`ps-test`「no shredding」红，60/61）。故最终改为在
`ps-is-cond-loop-prefix` 开头加

```
ps-peek-at(p, 0) != tok.LPAREN -> return
```

**等价性证明**：`closed` 只可能在 `RPAREN` 分支减到 0 时被置位；起点非 `LPAREN` 时 `depth`
从 0 起只会变负（遇 `RPAREN` 先减），即便之后遇 `LPAREN` 回到 0 也不会进 `RPAREN` 分支，
故 `closed` 恒为 -1、恒回 0。⇒ 早退不改变任何输入的返回值，只把 O(剩余 token) 降成 O(1)。

> 同一形态的另两处（`ps-is-iface-inherits` ×1、`ps-is-iface-inherits` 规则C ×1）本轮已改回
> `&&`：该函数自身首行就有 `ps-peek-at(p, 1) != tok.IDENT -> return`，前探本是短的
> （实测占比 0.13%），嵌套改写只换来臂链风险。

**三、根因 B：`s.byte(i)` 的 `?byte` 不能直接进 i64 算术 ⇒ 两个哈希函数恒回 5381**

`s.byte(i)` 返回 `?byte`。`h * 31 + cb`（i64 × byte）**编译不报错**，但运行期该 option 算术
**恒走失败臂**（退回 `h` 原值）。实测铁证（`tmp/probe/lo3.no`）：

```
fe literal=5381  fe var=5381        ; 字面量串 / 变量串，都恒 5381
fe2=160401692                       ; 同一算式用 i64 参与即正常
```

⇒ `ps-hash` 与 `ast-str-hash` 对任何输入都回 `5381`：

- 哈希表全部键落同一桶 ⇒ 每次 `put/get` 走 O(n) 线性探测；
- 每步一次 `ix.at-s` 读字符串，**每次返回一份拥有所有权的 44B 副本**且无解构点 ⇒ O(n²) 份泄漏
  ——这正是上一节 `leaks` 报的「`malloc in ix_at_s` 2.9M + 1.27M 份」的来源。

修法：先提升再参与乘法。

```
cb = sx.byte(i): { ok -> it  -> 0 }
c = cb.to-i64()          ; ← 必须
#{overflow=wrap}
h = h * 31 + c: { ok -> it  -> h }
```

旁注（另立一条坑，尚未修）：`cb byte = 97` 参与乘法同样坏；而 `lo6` 实测
「byte → i64 的赋值会丢」（`cmp after i64 assign: 0`），所以不能先存到 `byte` 变量再算。

**四、数字（全部实测，`/usr/bin/time -l` + 计数探针）**

| 语料 | `ps-peek-at` 次数（deep） | 峰值 RSS |
|---|---|---|
| `let_int_400`（400 条 `v<n> = 5`） | 未测 → **6** | 未测 → **6.0 MB** |
| `let_int_800`（800 条） | 1 278 409 → **6** | 484 MB → **8.8 MB** |
| `distinct_800`（800 个唯一名） | — | 480 MB → **8.8 MB**（−98.2%） |
| `same_800`（同名 ×800） | — | 未测 → **6.9 MB** |
| `call_800`（800 次调用） | 未测 → **6** | 未测 → **6.9 MB** |
| `compiler/src/h2m.no`（AST dump） | — | 11.5 GB → 10.2 GB（旁路）→ **0.046 GB** |
| 整包 pkg-ll（目录口径） | — | 4.1 GB；**80s → 10s**（见下注） |

> 「80s → 10s」是同一个 `build compiler`（目录口径）的端到端耗时：12:02 那次 80s（rc=0），
> 现在 10s（rc=1，944 条 unsupported）。两次都要跑完「全模块 parse → 逐函数 emit → 闭包剪枝
> → 计数」，故耗时可比；但成功/失败不同口径，只能当**数量级**看，不作严格 A/B。

哈希正常化的旁证：`distinct_800` 的 `htp=3200 / htg=2400` 恰为 800×4 / 800×3
⇒ **每次 put/get 只探测 1 步**（旧版是每操作 O(n) 步）。
计数全线性：`let_int_400` peek=27780 / 800→**55380**（2.0×），`deep` 恒 6。

**五、口径更正：`Build successful: <path>` 只由 Go 侧打印，不是 SHS**

`src/cmd/no/main.go:3453` 是唯一出处；SHS 侧没有任何 `version mismatch` / `Build successful`
文案（SHS 的诊断前缀是 `noc: `）。⇒ `/tmp/noc-s2..s9` 那批 `.log`（144B，含 Go 的
`compiler version mismatch` 警告）是 **`./bin/no build compiler`** 的口径，即「Go 编译自举源码」，
**不等于**「SHS 自编译源码」。两者必须分开记。

本轮的 SHS 目录口径实测：

```
./compiler/dist/compiler build compiler -o OUT    # rc=1，10s，dropped 338，unsupported constructs 944
```

A/B 对照（隔离副本 `/tmp/s183T1`，把 `ps.no`/`ast.no` 换回 `HEAD`、其余保持现状；
注意 `drv.bp-resolve` 的 `#` 路径按 **cwd** 解析，故要在副本目录里当 cwd 跑）：

| 变体 | rc | dropped | unsupported |
|---|---|---|---|
| A：当前源码（含本轮 ps/ast 改动） | 1 | 338 | **944** |
| B：`ps.no`+`ast.no` 回 `HEAD` | 1 | 341 | **947** |

⇒ **944 与本轮改动无关**（A 反而少 3 条），缺口在 `h2m.no`/`cg.no`/`mir.no`/`asp.no`
等**另一个会话在途改动**的模块里。§183 一的「自举已通过」需要按上面的口径区分重述：
Go 侧 `no build compiler` rc=0（493s，4.888MB）成立；SHS 自编译**尚未**通过。

**六、本轮验证（全绿）**

`ast 48`、`ps 61`、`lx 81`、`tok 62`、`ck-sig 50`（单档 694s）、`cg 426`、`h2m 1520`、
`drv-build 65`、`build-package 8` —— 合计 **2321 断言 / 0 失败**；
`no fmt -d compiler/src/ps.no` 与 `ast.no` 均 **0 个 `@@`**；
`no build -o compiler/dist/compiler compiler` rc=0（493s）。

遗留（下一轮）：`ck-sig-test` 单档 694s 与 `ps-peek-token` 每语句 `.copy()` 六个 str 字段，
是两个仍在的热点；`ast.no` 的 dump 族（`dump/node/signature/header/scalar` 等 29 个函数）
在 SHS 里是**存量**不支持，与 `ID:` 通道的 `TY-VOID`/`TY-PTR-BASE` 跨模块常量未命中同属
自举缺口，不是本轮引入。

**七、s183-h：`?struct` 解包会连带深拷贝全部 str 字段 ⇒ token 改平行数组**

上一轮把「`ps-peek-token` 每语句一次 `.copy()` × 4 个 str 字段」列为热点，实测**列错了**：

1. **先把 `copy()` 摘掉再测**：ps.no 256ms → 281ms、h2m 171ms → 163ms、`let_int_800`
   15.3ms → 17.0ms ⇒ **`.copy()` 不是成本**，噪声级别。
2. **拆开量**（`tmp/s183/mb2.no`、`mb3.no`，各 200k 次读，M2）：

   | 读法 | 每次耗时 |
   |---|---|
   | `[]str` 读元素（5 字节） | **105 ns** |
   | `[]str` 读元素（4000 字节） | **897 ns** |
   | `[]str` 读元素 + 显式 `.copy()`（4000 字节） | 865 ns（≈ 只读，**copy 白付**） |
   | `[]tk` 经 option 解包读一个 i64 字段 | **104 ns** |
   | 纯 i64 结构体（3 个字段）经 option 解包读一个字段 | **1.2 ns** |
   | 含 4 个 str 的结构体经 option 解包读一个字段 | **110 ns** |
   | `[]i64` 直接读元素 | **1.5 ns** |

   三条结论：
   * **从容器读一个 `str` 本身就是深拷贝**（耗时随串长线性 ⇒ 是 malloc+memcpy）；
   * **`?struct` 解包会把结构体里全部 `str` 字段一起深拷贝**，哪怕只要一个 i64 字段
     （1.2ns → 110ns，**92×**）；
   * 故 `ps-tok-lit/raw/mk/emsg` 里的 `.copy()` 是**冗余**的（读已给副本，再拷一次只多 24ns）。
3. 于是真正的热点是 `p.toks[i]: { ok -> it.typ }` 这条读：解析器热路径 621k 次 peek
   全走它，每次连带 4 个 str 深拷贝。

**改法**：`psst.toks []tk` ⇒ 七个平行数组 + 计数：

```
tok-n i64
tok-typ / tok-ln / tok-cl        []i64   ; 热路径，直读 1.5ns
tok-lit / tok-raw / tok-mk / tok-emsg []str ; 冷路径，读即深拷贝
```

`ps.new` 不再调 `lx.scan-all`（那会先生成 `[]tk` 再展平，展平每读一个字段就要拷贝整元素
的 4 个 str，白付 4 倍），而是在本函数内用 `lx.lx-new` + `lx.lx-scan-token` 跑同一套循环、
逐列 push。`ps-tok-typ/ln/cl` 改成 `ix.at-i`，`ps-tok-lit/raw/mk/emsg` 改成 `ix.at-s`
（**不再 `.copy()`**）。`p.toks.len()` ⇒ `p.tok-n`（45 处），`t-end = p.toks[p.pos]`
（浅别名形态）⇒ `ps-tok-ln(p, p.pos)`。**179 个 `ps-peek-at` / 228 个 `ps-peek` 调用点一个没动。**

实测（同一探针 `tmp/s183/pt.no`，改前 / 改后，ns）：

| 语料 | 改前 | 改后 | 变化 |
|---|---|---|---|
| `compiler/src/ps.no`（95.9k token） | 256 ms | **100 ms** | −61% |
| `compiler/src/h2m.no`（60.0k） | 171 ms | **68 ms** | −60% |
| `compiler/src/cg.no`（23.4k） | 55 ms | **17.7 ms** | −68% |
| `compiler/src/drv.no`（9.2k） | 25.5 ms | **13.4 ms** | −47% |
| `src/std/fs.no`（4.5k） | 10.2 ms | **7.1 ms** | −30% |
| `tmp/leak2/let_int_800` | 15.3 ms | **9.5 ms** | −38% |
| `tmp/leak2/distinct_800` | 16.3 ms | **9.0 ms** | −45% |

端到端 `noc ast`（含 dump 与进程启动）：

| 文件 | 旧产物 | 新产物 |
|---|---|---|
| `ps.no` | 0.35 s / 101.6 MB | **0.26 s** / 110.1 MB |
| `h2m.no` | 0.23 s / 73.7 MB | **0.16 s** / 75.5 MB |
| `cg.no` | 0.08 s / 27.4 MB | **0.05 s** / 28.1 MB |

峰值内存 **+8 MB（+8%）**——七个数组各自 `with-cap(256)` 后独立倍增，比原来一个
`[]tk` 的倍增多占一点；换 −30% 时间是划算的。

**行为中性（硬证据）**：`compiler/src/*.no`(17) + `compiler/tests/*.no`(23) 共 **40 档**，
改前二进制（`tmp/s183/noc-pre`）与新二进制的 `ast` 输出**逐字节相同**（`same=40 diff=0`，
rc 亦全等）。`ps 61` / `ast 48` / `ps-err 46` 全绿。

**顺带纠正两处存量**：`compiler/tests/ps-err-test.no` 早已**不可编译**（整模组导入未带限定名
⇒ `trdj5rp8`），故一直没跟上错误码从 `E_GENERAL` 改 8 位 base36 的迁移。本轮顺手改成
`ps.ps-err-count(...)` 与 `j1onng8y`（`ps.no:4199` 实参错的现值），该档恢复 46/46。

**八、s183-i：把剩下的 ~120ms 拆开 —— 每个 token 仍在为 4 个 str 付费**

§七 之后 `ps.no` 自解析落到 **100 ms / 96k token（≈1.05 µs/token）**，仍偏高。本轮先用
「同进程微基准 + 计数」把成本逐项落地（`tmp/s183/mb4.no`、`mb5.no`、`mb6.no`）：

| 操作 | 单次成本 | 规模（ps.no 自解析） | 合计 |
|---|---|---|---|
| `ps-peek-at` / `ps-tok-typ`（`[]i64` 直读） | **4 ns** | 620 665 次 | 2.5 ms |
| `ps-peek-token`（旧契约：4 个 str 栏位全读） | **342 ns** | 78 361 次 | **26.8 ms** |
| `ps-peek-token`（新契约：只读 lit） | **177 ns** | 78 361 次 | **13.9 ms** |
| 单个 `[]str` 元素读（= `ps-tok-lit`） | 116 ns | — | — |
| `ast.add`（零值 + push 256B 节点） | **89 ns** | **82 355 个节点** | 7.3 ms |
| `ast.kid-add`（push 子 + 读改写 nkid） | **22 ns** | **88 755 次** | 2.0 ms |
| `ast.nd-at` / `nd-put`（256B 搬运） | 11 / 13 ns | — | — |
| `ast.put-str`（字串驻留） | 194 ns | 7 387 条驻留（调用数高于此） | 数 ms |
| `ps-ht-put` / `ps-ht-get` / `ps-var-type` | 218 / 35 / 283 ns | 28.3k / 29.0k / 15.6k | ~11 ms |
| `os.now-ns`（可用来做函数级计时） | 20 ns | — | — |

> ⚠️ 计数时别用「跑一遍基准再读 `t.nodes.len()`」：基准循环本身就在建节点。
> 首次测得 162 373 个节点是**循环污染**，真值是 **82 355**（`mb7.no` 先打印后循环）。

**改法**：把 `ps-peek-token` 的契约收窄成**只填 `typ/ln/cl/lit`**，`raw`/`mk`/`emsg` 恒留空。
依据是实测的消费者清单——全档只有 **2 处**真读这三个栏位：regex 字面量要 `raw`
（`ps.no` `tok.REGEX` 臂，flags 放在 raw）、`tok.ILLEGAL` 诊断要 `emsg`；`mk` 的两个
消费者本来就是直接调 `ps-tok-mk(p, i)` 而不是走本函数。两处改写成 `ps-tok-raw(p, p.pos)`
/ `ps-tok-emsg(p, p.pos)`，其余 **56 个调用点一个没动**。

同进程交错的 A/B（`mb6.no`，各 100k 次 × 6 轮取最小，同一 `p`）：

```
slim=177ns   full=342ns   ratio=51%
```

⇒ 单次 **−165 ns（−48%）**，折算 ps.no 自解析 **≈ −13 ms（−11%）**。

**顺带把诊断计数字段全部关进闸**：`ps-peek-at` 每调一次要付 3 次 `ix.inc`（跨模组调用
+ 数组写回），在 620k 次窥视下终究是纯白烧。新增 `psst.cnt-on`（`NOC_COUNT` 非空才为 1），
所有 `cnt-*` 自增改成 `p.cnt-on == 1 -> …`。A/B 实测**差异在噪声内**（计数确实很便宜），
但作为热路径上的死重量没有保留的理由。

> ⚠️ **测量纪律（本轮踩到的坑）**：机器 `load average ≈ 16.8` 时，**跨进程的绝对计时完全不可比**
> ——同一条命令的 `min of 5` 在两次运行间会差 15%（`peek-at` 甚至测出 4ns 与 14ns）。
> 唯一可靠的比法是**同一进程内两个变体交错、各取最小值**（`mb6.no` 的做法）；计数值
> （peek/pt/htp/节点数）是确定性的，跨运行恒等，可以直接当结构判据用。

**验证**：`ps 61` / `ast 48` / `ps-err 46` / `lx 81` / `tok 62` / `ck-sig 50` / `cg 426` /
`h2m 1520` / `drv-build 65` / `build-package 8` = **2367 断言 / 0 失败**；`fmt -d` 0 hunk；
`no build -o compiler/dist/compiler compiler` rc=0（819s，4 904 840 B）。
**行为中性**：`compiler/src/*.no` + `compiler/tests/*.no` 共 **40 档**，瘦身前产物
（`tmp/s183/noc-pre2`）与新产物的 `ast` 输出**逐字节相同**（`SAME=40 DIFF=0`，rc 全等）。

**九、解析已不是自举构建的瓶颈 —— 后面的优化空间天花板 ~5%**

`tmp/s183/pt2.no` 把 17 个模块逐个 `ps.new` + `ps.parse` 一遍：**解析总计 ≈ 270 ms**
（ps.no 一个 96k-token 的模块就占 ~120 ms）。同负载下背靠背对比 `build compiler`：
**5.56 s（瘦身前产物）vs 5.64 s（瘦身后）** —— 差在噪声内，端到端看不到这个 13 ms。

⇒ 结论：**整包自举 5.6 s 里，词法+语法只占 ~4.8%**。剩下 95% 在
签名收集（PASS1/PASS2）、MIR、IR 发射与 `opt → llc → clang` 的外部工具链上。
**继续压解析器最多只能拿回那 5%**；要做「`no build` 提速」必须转移战场（先给
`build` 加阶段计时，再挑），别再在 `ps.no` 的调用链上找字节。

**十、s183-j：给 `build <dir>` 加阶段计时 —— 成本在 `h2m-lower-func`，不在解析**

`drv.pkg-ll` 加了 `NOC_STAGE` 门控（默认关，走 stderr，不污染 stdout 的 IR / dump）：
阶段点 `pkg`（`build-package` + `pkg-split`）/ `pass1`（登记 struct）/ `sigs`（收集签名）/
`decls`（`h2m-struct-decls`）/ `emit`（逐函数降级）/ `prune`（发射闭包）/ `join`（拼装），
emit 内再分 `parse` 与 `lower`。`drv.build-pkg-to` 另计 `pkg-ll` 与 `link(clang)`。
探针：`tmp/s183/stg.no`（`NOC_STAGE=1 ./tmp/s183/stg <dir> <out>`）。

整包 `compiler`（19 模块 / 629 函数 / IR 1.84 MB）的实测分布（ms，取多次最小值附近）：

| 阶段 | ms | 占比 |
|---|---|---|
| `pkg`（`build-package`：**为找 `#` 而整档 parse 一遍** + split） | ~430 | 8% |
| `pass1`（**再 parse 一遍** + struct 登记） | ~410 | 8% |
| `sigs`（**第三遍 parse** + 签名收集） | ~410 | 8% |
| `decls` | ~0 | 0% |
| `emit`（**第四遍 parse** ~300 + `h2m-lower-func`） | **~4000** | **~75%** |
| `prune` | ~190 | 3% |
| `join` | ~0 | 0% |
| `link(clang -x ir -O2)` | 另计（单文件包 ~250） | — |

两条结构性事实：

1. **同一个模块在一次 `build <dir>` 里被完整解析 4 遍**（`bp-walk` 找导入、pass1、sigs、emit）。
   按单遍 ~300 ms 算，解析总开销 ≈ 1.2 s ≈ 20%；`emit` 里的 `parse` 只有 ~300 ms。
2. **`emit` 的 75% 里，`h2m-lower-func` 占 92–94%**（627 函数 ≈ 3.5–4.0 s，**每函数 5.6–6.4 ms**）。

**发现并修掉的一处 O(n) 查找**：`h2m-sig-find` 与 `h2m-sig-find-emit` 都是对 `[]str` 的
**线性扫描**，而 `[]str` 元素读在本语言里是**深拷贝**（实测 ~105 ns/次）⇒ 每次查找
平均 313 步 ≈ 33 µs，`find-emit` 更是不设早退、恒扫满 626 项 ≈ 66 µs。实测调用量：
`h2m-sig-find` **19 461 次**、`h2m-sig-find-emit` **6 622 次**（629 个函数）⇒ 线性口径下
≈ **1.0 s**，与 `ps-hash`／`ast-str-hash` 是同一个坑的第三次复现。

修法：给 `h2m-sigs` 加两张开放寻址索引（`hidx-*` 对 `fname`、`eidx-*` 对 `femit`，
4096 槽固定不扩容 ⇒ 无重哈希路径），键值存 `下標 + 1`、空槽 0。歧义语义用哨兵：
`eidx-v` 的 **-2 = 同名多定义**（与线性版「`cnt != 1` 回 -1」逐字同义），故不需要计数字段。
`fname` 的唯一写点是 `h2m-sig-add`，索引在那里同步登记 ⇒ 不会漂移。

同二进制 A/B（`NOC_SIGIDX=0` 关闭索引 ⇒ 走原线性路径，交替各跑、取最小值）。
**SHS 自身二进制**（`./compiler/dist/compiler build compiler`，load ~19 时）：

| 口径 | `lower` | `total` |
|---|---|---|
| 线性（`NOC_SIGIDX=0`） | 5465 ms | 8377 ms |
| 索引（默认） | **4384 ms** | **6986 ms** |

⇒ `lower` **−20%**、整包 **−17%**（Go 侧编出的探针二进制上量到的是 −16% / −19%，同向同量级）。
两径的 `ir` 长度**逐字相同**（1840753 B），`drv-build-test`（65 条精确 IR 文本断言）与
`h2m-test`（1520 条）在**两条径上都全绿** ⇒ 索引对产码是纯旁路。

> ⚠️ **本轮踩到的第二个测量陷阱**：拿「单模组口径（`drv.build-ll`）827 ms」对比
> 「整包口径 3956 ms」得出 4.8× 的结论是**错的**——单模组跑大多 `ir=0`（遇到 unsupported
> 提前收工），函数根本没降级完。**只有 `ir` 长度非 0 的样本才可比**。

**下一步（还没做）**：`h2m-lower-func` 内部还剩 3.5 s。要再切一刀得在它内部加
「`h2m-scan` 前扫 / 块降级 / `cg-emit-cfg-t` 出文本」三个计时点（需要动 `h2m.no`，
与另一会话的在途改动同文件，须先对齐）。

**十一、s183-k：`h2m-lower-func` 内部切七段 —— 抓到一处独占 50% 构建时间的 O(n²)**

按第十节留的「下一步」在 `h2m.no` 内部落了分段计时。`h2m-ctx` 新增 8 个 `st-lf-*`
计数位（毫秒、跨函数累加），配两个本地 helper：`h2m-ns-ms`（纳秒差 → 毫秒，与
`drv.ns-ms` 同口径；`h2m` 不能反向依赖 `drv`）与 `h2m-stg-acc`（把 `a→b` 的毫秒差累加进
某个计数位，`+` 回 option 故必须显式消费、失败臂写 `_` 保留原值）。`drv.pkg-ll` 在
`NOC_STAGE` 打开时多打一行 `lf-setup / lf-scan / lf-slot / lf-body / lf-emit / lf-total /
lf-fset / lf-init / lf-dbg / lf-new`。

> ⚠️ **测量陷阱 A（累计点位置）**：第一版把 `agg.st-lf-*` 的累加写在 `fb == 0` 主体块里
> ⇒ `lower`（drv 口径 3804 ms）与 `lf-total`（1981 ms）差 **1.8 s**，看起来像「漏了某一段」。
> 真相是 `fb != 0`（签名不合格 / 空体）那一类函数根本不进主体块，它们的 setup 开销无人记账。
> 修法：所有计时变量在函数顶部先声明为 0、块内只赋值，**累计统一放函数唯一出口**，
> 用 `fb != 0` 与 `t-ok == 1` 两路互斥分别累加 `lf-fset` / 五段。
>
> ⚠️ **测量陷阱 B（起点位置）**：`t-t0` 一开始取在 `c = h2m-new()` 之后，于是
> `h2m-dbg + h2m-new` 那一段落在 total 之外，`lower` 恒比 `lf-total` 多出 ~1.2 s。
> **计时起点必须取在函数第一行**。

修复前的分段（load ~10.5，19 模块 / 631 函数，取三次最小）：

| 段 | ms | 说明 |
|---|---|---|
| `init`（`h2m-dbg` + `h2m-new`） | **1217** | 其中 `dbg` **1001**、`new` 0 |
| `setup`（`h2m-func-sig` + 形参/输出分析） | <1/函数（显示 0） | 631 次合计约 100 |
| `scan`（`h2m-scan` 前扫） | 50 | |
| `slot`（铺槽 + 输出名绑定） | 2 | |
| `body`（`h2m-lower-block`） | **1430** | |
| `emit`（尾段 + `cg-emit-cfg-t` + 闭包登记） | 118 | |
| `lf-total` | 2897 | 五段之和 ≈ 内部全程 |
| `lower`（drv 口径） | 3244 | 与 `lf-total` 差 ~350 = 调用边界（prologue + str 返回） |

**根因：`h2m-dbg` 是「push 一条」却写成「整表重建」**。原实现每次
`nf []str = []` → 把 `c.dbg` 逐项拷进 `nf` → `nf.push(新条)` → `c.dbg = nf`，等价于一次
push，代价却是 O(表长)。而它是**最高频**的旁路（每个块 / 表达式降级都调一次）。于是同时
引爆两处平方：`h2m-lower-func` 入口传的是**模块级 `agg`**，`agg.dbg` 随 631 个函数单调增长
（`lf-dbg` 1.0 s）；函数内传的是 `c`，`c.dbg` 在该函数内增长（这部分计入 `lf-body`）。
这也正是「越到后面的函数越慢」的观感来源。

同款写法在 `h2m.no` 里共有四处（`h2m-rec-append` / `h2m-leaf-append` / `h2m-id-name` /
`h2m-dbg`），它们的外层注释记录过 `with-cap(n>0)` 构造的 vec 上 push 会丢元素（§11 B6）。
但 `dbg` 与另外三个不同：它由 `h2m-new` 的 `[]` 空字面量创建，与 `c.bks` / `c.vty` /
`c.callee` 等大批**已在正常 push** 的字段同族 ⇒ 改成单次 `push` 安全且逐条等价。
四处中只动了最高频的 `h2m-dbg`，另外三个留在失败路径上（量小、风险面更大），并在注释里
写明「为什么这里能 push、那里不能」，避免后人照抄。

同二进制（修前 / 修后，`NOC_STAGE=1 ./compiler/dist/compiler build compiler`，各取三次最小）：

| 口径 | 修前 | 修后 | 变化 |
|---|---|---|---|
| `lf-init`（`h2m-dbg`+`h2m-new`） | 1217 | **0** | — |
| `lf-body` | 1430 | **345** | **−76%** |
| `lf-total` | 2897 | **568** | **−80%** |
| `lower`（`h2m-lower-func` 全量） | 3244 | **782** | **−76%** |
| `emit` 段 | 3645 | **1199** | **−67%** |
| 整包 `total` | 5080 | **2550** | **−50%** |

`lf-body` 一起掉 76% 印证了「两处平方同时消失」：函数内 `c.dbg` 的重建也在 body 段里。
`ir` 长度从 1844410 变 1839791（−4619 B）**只是因为编译器自身的 `h2m-dbg` 函数体变小了**，
不是被测程序的 IR 变了——`drv-build-test` 的 65 条精确 IR 文本断言全绿即证明这一点。

验证（全绿）：`h2m-test` **1520/1520**、`drv-build-test` **65/65**（精确 IR 文本）、
`ps-test` 61、`ast-test` 48、`ps-err-test` 46、`cg-test` 426、`build-package-test` 8。
`no fmt -d` 对 `h2m.no` 33 hunk / `drv.no` 24 hunk，与改动前**同一批既有债**（新增段 hunk 0）。

**代价（诚实记账）**：分段计时给 SHS 存量债**新增 13 条 unsupported**——
`ID:h2m-lower-func:t-t0` 一族 5 条（计时变量在 `fb == 0` 块内赋值、却在函数出口的块外被引用，
Go 侧前扫不铺槽 ⇒ 落 `idn` 通道）＋ 新 helper `h2m-stg-acc` / `h2m-ns-ms` 内 8 条
（`blk-let` / `surf-subj-ok`）。同口径对比：**00:15 的 Go 侧 cov 基线 1174 → 现在 1022**
（净 **−152**，减债来自其他会话），所以 SHS 债整体仍在下降；但若将来要清债，这 13 条要一并处理
——最省的办法是把七段累加整体挪进 `fb == 0` 块内（实测 `lf-fset == 0`，本项目没有 `fb != 0`
的函数，块内累加完全够用，只是会丢掉收尾/闭包登记那一段的归属）。

> ⚠️ **负载口径提醒**：修前那次 load ≈ 10.5、修后 ≈ 8.3。单看倍数不可比，但 2.5 s → 5.1 s
> 的落差远超同代码在 load 8.7~10.5 之间的波动（实测 ±15%），且 `lf-dbg` 归零、`ir` 缩短
> 4619 B 两个**确定性**证据同向，结论不依赖负载。

**下一步（还没做）**：`lower` 已从 3.2 s 降到 0.78 s，剩下最大单块是 `lf-body` 345 ms
（631 函数 ≈ 0.55 ms/函数）与**调用边界那 ~350 ms**（每函数约 0.55 ms 的 prologue + str 返回，
`h2m-lower-func` 局部变量多、栈帧大，值得先确认是不是栈帧清零）。

---

### 十二、s183-l：三处同款整表重建收尾 + 一个测量陷阱（毫秒截断）

**① 补完上节留的三处**

`h2m-rec-append` / `h2m-leaf-append` / `h2m-id-name` 与 `h2m-dbg` 是同一个反模式
（`nf = []` → 逐项拷 → push → 赋值）。旧注释说「不能直接 `push`，因为 `with-cap(n>0)`
的切片 push 只覆盖首槽（§11 B6）」，但那三张表（`unsk/unsf`、`lfsk/lfsf`、`idn`）
**唯一的创建点是 `h2m-new` 的 `[]` 空字面量**，与该坑无关；而且同一文件里
`h2m-lower-func` 的收尾早就在用 `agg.unsf.push(...)` 把 `c` 的表并进模块级——同一条 push 语义。
三处一并改成单次 `push`，注释改写为「为什么这里能 push」。它们在失败路径上量小，
但平方隐患与 `h2m-dbg` 完全同型。

**② 一路追的 204 ms 不是 prologue，是计时的精度问题**

修完 `h2m-dbg` 后 `drv` 的 `lower`（782）系统性大于 `lf-total`（568），差 ~204 ms，
按 631 个函数摊是 0.29 ms/函数，看着很像「调用边界 / 栈帧清零」。用探针排掉了两个假设：

- `os.now-ns()` 单次实测 **23.7 ns**（20 万次 4.74 ms）⇒ 每函数 12 次计时点共 ≈ 0.2 ms，
  全包 631 × 0.2 ms 也远不足 204 ms；
- 65 字段 struct 构造 + 返回 + 调用方赋值 2000 次 **< 1 ms**（`tmp/s183/mctx.no`）
  ⇒ 「局部变量多、栈帧大」不成立。

真因：`drv.ns-ms` 把纳秒差**先整除到毫秒再累加**。`drv` 侧只累加一次纳秒差（`tl`），
打印时除一次，是精确的；而 `h2m` 侧**七段各自**调 `h2m-ns-ms` 截断，631 个小函数
（平均 1.18 ms）每段余数被丢掉 ⇒ 累计低估 **24.7%**，204 ms 与「631 × 0.29 ms」严丝合缝。
症状是 `lf-setup` 显示 **0** ——一段 174 行（含签名解析、六个结构体表浅拷、形参遍历）不可能真是 0。

修法：`h2m-ns-ms` → `h2m-ns-diff`（返回纳秒原值，不换算）；`h2m-stg-acc` 累加纳秒；
`drv` 加 `drv.ns-ms-of(v)` 在打印时统一除 1e6。

> **测量铁律**：**计时字段一律累加 ns，只在打印时除一次。** 任何「先转毫秒再累加」的
> 分段计时，在被测单元平均耗时接近或小于 1 ms 时会系统性低报（本项目实测 24%），
> 且低报方向固定——很容易被误读成「某段开销跑到了计时区外」，进而去查 prologue、栈帧、
> 调用约定这些根本不存在的问题。判定方法：把 `drv` 侧一次性精确累加的总量和
> `h2m` 侧逐段截断累加的和相减，若差值 ≈ `函数数 × 平均余数`，一定是截断。

**③ 修正后的真实分段**（ns 口径，632 个函数；`fns` 比上节多 1 是本轮新增的
`h2m-ns-diff` 与 `drv.ns-ms-of` 两个小函数）

跑三次（load 6.5~9.1，同二进制、同一目录）：

| 段 | ms（最低负载那次） | 三次区间 | 占比 |
|---|---|---|---|
| `setup`（签名解析 + 形参/输出分析） | 2 | 2–3 | 0.3–0.4% |
| `scan`（`h2m-scan` 前扫） | 89 | 89–106 | 11–12% |
| `slot`（铺槽 + 输出名绑定） | 9 | 9–10 | 1.0–1.2% |
| `body`（`h2m-lower-block`） | **444** | 444–566 | **55–63%** |
| `emit`（尾段回值 + `cg-emit-cfg-t` 出文本） | **183** | 183–329 | **23–33%** |
| `init`（`h2m-dbg` + `h2m-new`） | 0 | 0 | — |
| 尾段累加（九行 `h2m-stg-acc`） | 0 | 0 | — |
| `lf-total` / drv `lower` | **730 / 730** | 730–985，**逐次相等** | 100% |

**两次口径的差恒为 0**（730/730、985/985、893/893）——计时已闭合，之前那个 204 ms
的「调用边界」不存在。段内比例比绝对值稳（`body` 55~63%、`emit` 23~33%），
绝对值随 load 抖（同代码 `lower` 在 730~985 之间跳），这仍是上一节那条结论：
跨进程绝对计时不可比。

⚠️ 上节（s183-k）那张「修前/修后」表里的 `lf-body 345` / `lf-emit 117` / `lf-scan 50`
**全部是低估值**（截断所致），真实值见上表。但上节的**结论**不受影响：那是用外部
wall-clock 量的整包 A/B（5.08 s → 2.55 s），不经过这套累加。

**尾段那个字段已移除**：`st-lf-tail` 量出 631 函数累计 **0 ms**（十行累加的开销可忽略）后
即删除——它只是为定位 204 ms 而临时加的，留着会给 SHS 存量多背 1 条 unsupported 债。







### 184. 对齐 Go 实现 src（v0.4.88 后）：显式 self / ChanType inferred / 索引 ?T / 切片元素收窄 / Doc / `th` / `?`·`??`（2026-12-27 第八十二轮）

**目标**：把 `compiler/`（noc）对齐到当前 Go 实现 `src/`（v0.4.88 之后的语言行为），
以 L2（`no ast`）全语料逐位元组一致为判据。起点是 **`compiler/src` 已无法被当前
`bin/no` 构建**（`h2m.no` 4 处 `optmism1`），L2 结果 `SAME 252 / DIFF 50 / SUT 解析失败 4`。

**本轮落地**

1. **自举构建恢复**：`h2m.no` 的 `snm-opt`/`fldn-opt` 两段「值位 match 之后再 option match」
   改为单段值位 match —— 值位 match 结果是 **plain `T`**（Go 2026-12 起的语义），
   旧写法依赖「结果仍是 `?T`」的过期推断。改后 `./bin/no build -o OUT compiler` 恢复成功。
2. **显式方法接收者 `(self)`**（`ps-parse-method-func`）：Go `finalizeMethodSelf`
   找 `Results` 中 `Name=='self' && Type==nil` 的项、补接收者型别并移到首位，**不再**额外
   合成第二个 self；noc 之前固定合成 ⇒ dump 多一条 `Parameter{name: self}`（chain-copy 等）。
3. **`ChanType` 推断标记**（`ps-mark-inferred`）：补 `K-CHAN-TYPE` 分支（头 `inferred: true`
   + 下钻 Elem），对齐 Go `markInferred` 的 `*ChanType` 臂（async/coro 族 10+ 档）。
4. **索引读恒为 `?T`**（D11，`ps-parse-let` 的 IndexExpression 臂）：元素型别再包一层
   `NullableType` 并把 `?elem`（嵌套索引即 `??T`）写进型别表，对齐 Go `stmt.go:1810-1838`。
5. **未标注切片字面量元素收窄**：空字面量继承上下文切片型别（`base = []item`）；
   首元素为识别符/裸名调用且解析期仍是 `[]i64` 时用真实型别收窄（`[s1, s2]` → `[]str`）。
   镜像 Go `stmt.go:1779-1797` + `lowering.go::refineSliceLiteralElemType`。
6. **Doc 不再被 `skipToStatementEnd` 吞掉**：Go 的 `advanceCollect` 在 skip 期间仍把注释收进
   `p.comments`；noc 的 `ps-bump` 不收集。`ps-skip-to-stmt-end` 现在在「换行后的下一行是
   注释」时停在换行前，让下一轮 `ps-skip-trivia-doc` 正常挂 Doc（misc1/http3 等 5 档）。
7. **`th` 语句**（Go 2026-12-23/24）：上下文关键字，语句位 `th f(...)` / `th { ... }` 产
   `ExpressionStatement{CoExpression}`（与 `co` 同节点，`IsThread` 不参与 dump）；组外合法、
   不做 `c0nostmt` 检查。
8. **`?` / `??` 兜底运算符**（Go v0.4.88）：`tok.no` 增 `QUESTION-QUESTION`、`lx.no` 识别 `??`；
   `ps-is-ternary-question` 用有界前瞻区分三元与 nil 兜底；表达式循环在中缀前先收
   coalesce（优先级 2），产 `CoalesceExpression{op}`。`asp.no` 由
   `scripts/gen_ast_spec.py` 重新生成（新增 `CoalesceExpression`，kind 23 起顺延 +1）。
9. **字面量主语的裸 match**：`1: { 1 -> … }` 这类语句位 match 的 whitelist 原先只有
   识别符族，补 `IntegerLiteral`/`FloatLiteral`/`StringLiteral`/`BooleanLiteral`/`CharLiteral`
   （Go `expr.go` 对非 Identifier/Index/Call 主语走 `classifyBlockAtCurrent`）。
10. **`?=` 算术的 f64 型别**：`ps-d9-rhs-inner` 的 Infix 臂不再硬编码 `i64`，按两侧操作数
    （浮点字面量 / `f32|f64` 识别符 / 裸名调用回传）给出 `f64`/`f32`（镜像 `infixOptionElemType`）。
11. **组内 `it.id()` 折叠**（Go `foldGroupItIDs`）：`awy { ... }` 组解析完成时，对直接子语句里的
    `co`/`th`/`pr` 从 1 起编号，把任务块体内的 `it.id()` 递归替换成序数字面量（新增
    `ast.set-kid` 以改写子节点槽；`th` 与 `co` 同为 `CoExpression`）。
12. **全局赋值的 FuncVarType 遮蔽**（Go `resolver.go:864`）：名字一旦被当前函数的含值 let 声明，
    查型别时在全局 VarTypes **之前**返回 not-found。新增 `ps-var-type-strict-eff` /
    `ps-is-fn-declared`，修 `GI64 = a; GI64 = b` 第二句才推断、`b = GN` 不再误推。
13. **`coalesce` 降糖**（Go `expandCoalesce`）：`ps-co-expand` 在**最近的语句序列**（程序顶层 /
    块 / 臂体）把 `CoalesceExpression` 换成 `__co_N` / `__co_out_N` 合成语句；`?` 用三臂
    (`ok`/`nil`/`err`) match 就地写回，`??` 用 `ok -> it` + wildcard 两臂。为此 matchArm 的
    aux 宽度由 13 扩到 **14**（槽 13 = `skipIt`），`ast.no` 的 emitter 与两处 `ps-parse-match`
    同步补 0。
14. **`pr` 降糖**（Go `expandProcessGroup` / `expandOneProcess` / `process_ep.go`）：
    - `ps-expand-pr-group` 在 `awy { ... }` 组解析完成时展开：pid 表、fork、子/父分支 match、
      组尾 `task-group.wait-all` + 非零退出 `eprint`，合成 let/expr 分别打 `__prstep`
      （ItArmType 槽 5）与 `TimeoutMs=-1`（ExpressionStatement 槽 0）。
    - 块形态执行体提升为顶层 `__acN`（`skipNamingCheck`），捕获按源序做成形参
      （`ps-pr-captures`：块内 Let/MultiAssign 本地名遮蔽，型别只查解析期表，
      查不到即丢弃——与 Go 的 `sem.FuncVarType` 口径一致）。
    - 端点交接：`ipc.ep` / `[]ipc.ep` / 含 ep 字段 struct 进 keep；裸 `ipc.ep` 名字按
      last-handover 反向扫描决定 drop（`ps-pr-move-names` + `ps-pr-rebind-names`）。
    - 调用形态实参在 fork 前由父侧预求值成 `__acargG_K_i`。
    - 提升函数在 `ps.parse` 尾部追加到 Program 语句末尾（`p.ac-defs`）。

**门禁结果**

- L2（`scripts/selfhost_diff.sh --levels L2 --corpus tests`）：
  `files=302  ctl_ok=302  sut_ok=302  SAME=302  DIFF=0`（**PASS**；起点 252/50/4）。
- 自举构建：`./bin/no build -o tmp/noc-align/compiler12 compiler` 成功。
- L0：`tok-test 62/62`、`lx-test 81/81`、`util-test 27/27`、`ps-test 61/61`、`ast-test 48/48`。
  `ck-test` 首个 FAIL 后 SIGSEGV 为 **HEAD 预存**（用 `tmp/` 隔离 worktree 复现，与本轮无关）。
- Go 侧：`cd src && go test ./parser/...` 通过（含重新生成的 `spec_gen_test.go`）。
- L3（`no vet`）：仍是 `FAIL`（归一化后 295 档不同）——诊断体系属 checker（`ck.no`）的独立
  工程，本轮只对齐了 L2（AST）；不要把 L2 PASS 读成 L3 可用。

**L2 剩余 0 档（全语料逐字节一致）**

| 档 | 缺口 |
| --- | --- |
| — | 无（302/302 逐字节一致） |

> 其中 `coalesce` 降糖与 `pr` 降糖都不是「解析器补一个节点」：需要在语句序列层插入前置
> 合成语句（Go 在 `LowerSurface` 做），noc 目前单趟解析 + arena 结构尚无可用的插入点，
> 属于下一轮的前置改造。
### 185. L3 vet alignment round 1 (2026-12-27)

- Harness: L3 now runs both vet binaries under L3_LANG (default C); added --l3-lang.
- matchArm aux stride bug: coalesce lowering widened matchArm aux 13 -> 14, but ck.no and
  h2m.no still used 13. Fixed to 14. This cleared noc's false not-defined reports on
  enum-annotation / enum-owning-str / enum-tight-union and cut ERROR-set diffs 8 -> 3.
- 2dhoris2 naming (Let subset): LetStatement names must be [a-z0-9-]; kebab suggestion
  emitted; synthetic / __ / _ / ALL-CAPS exempt. Position from Let slot 7 (packed string).
- inparmut (input channel params): non-method functions with chan[T] input params report
  chan-send / chan-recv at ChanSend slot 0 / IterationExpr slot 4 packed positions.

Result on stable tree: normalized-different files 153; ERROR-set differences 0.
L2 still PASS 303/303; selfhost units tok/lx/util/ps/ast all green.

Remaining diffs are HINT/WARNING families: dscdcall 742, chbx2waz 154, rdnparen 101,
ovfhndld 50, fltovflw 38, tcpoxtfd 21, others <10. Next target: dscdcall (needs call
positions, ck-sig fr/mr result counts, receiver type resolution).

### 186. L3 round 2: dscdcall (2026-12-27)

- Implemented dscdcall in ck.no: statement-position bare CallExpression whose callee has
  result params -> HINT. Exempt bound / `_ =` / `?=` / no-result / unknown signature.
- Signature lookup: user FunctionDefinition result counts (method excludes self) + ck-sig
  fr/mr tables; added a small `runner.summary` case for the test helper module.
- Receiver typing: per-function map from param types, Let type/call/struct-literal types,
  and MultiAssign target types from callee result CSV (covers `a, b = ipc.pair()` -> ipc.ep).
- Position: callee-root Identifier slot 8; module-qualified std calls use the first argument
  position (Go lowers them to a synthetic zero-pos Identifier); zero-arg module calls use
  LPAREN column (root col + len(key)) to match Go's fallback.
- Duplicate walk fixed (FunctionDefinition skipped in the program-level pass).

L3 on stable tree: normalized diffs 153 -> 139; ERROR-set diffs stay 0. L2 still 303/303 PASS.
Remaining families: chbx2waz 154, rdnparen 101, ovfhndld 50, fltovflw 38, tcpoxtfd 21, etc.

### 187. L3 round 3: rdnparen + chbx2waz (2026-12-27)

- rdnparen: ported parser.ParensRedundant contexts (minPrec / rightOperand / dotReceiver)
  into ck.no, with expression-precedence dispatch; GroupedExpression now stores its `(`
  position in slot 0 (set by ps primary). Source label is `nolang-style`.
- chbx2waz: detect option matches whose last arm is an empty bare wildcard; subject is
  reported as WARNING unless proven always-ok (literal integer arithmetic) or declared
  via an overflow annotation on the initializer. SurfaceMatch now stores its `{` position
  in slot 1 for matched and chan-recv-sugar matches.
- Known approximation: bounds proofs are not modelled, and infix subjects governed by a
  statement-level overflow annotation are not always recognized (over-report remains in
  a few files, e.g. chain-copy / diff-debug).

L3 on stable tree: normalized diffs 153 -> 124; ERROR-set diffs stay 0.
L2 still PASS 303/303; ps-test and ast-test green.
Remaining families: ovfhndld 50, fltovflw 38, tcpoxtfd 21, others <10.

### 188. L3 round 4: nsttern1 + fw8rehzu (2026-12-27)

- nsttern1: report only the outermost conditional whose condition/consequence/
  alternative subtree contains another ternary. Position is the outer `?`
  (ConditionalExpression slot 0, packed string id set by ps ternary builder).
- fw8rehzu: when chbx2waz proves a subject always-ok, emit the "unreachable catch-all"
  HINT instead of staying silent (same match `{` position, code nolang-match-arm).

L3 on stable tree: normalized diffs stay 124 (the affected files still differ on other
families), ERROR-set diffs 0. L2 still 303/303 PASS; ps-test / ast-test green.
Remaining: ovfhndld 50, fltovflw 38, tcpoxtfd 21, optunuse 5, m2fh7rfg 5, i3k422u3 4, ...

### 189. L3 round 5: fltovflw attempt + drv byte-index fix (2026-12-27)

- fltovflw prototype: inferred float operand types (params, Let values, value-match
  fallbacks, infix chains) and reported float `+ - * / %` sites with the statement
  overflow mode, operator position from Infix slot 1.
- It reproduced the correct sites on tests/arr.no (32:9, 37:11, 37:17), but the message
  contains `±inf`; drv split diagnostic lines with `str.index('\n')` (code-point index)
  while slicing with bytes, trimming the last byte of non-final lines.
- Added `drv-byte-index` (scan `s.to-bytes()`) to make newline splitting byte-correct.
  The remaining one-byte trim on non-final lines is still under investigation, so the
  fltovflw call was disabled and its prototype code removed to keep L3 noise-free.
- L3 stays 124 normalized diffs / 0 ERROR-set diffs; L2 still PASS 303/303.
- Next: finish the multibyte line-split accounting, then re-enable fltovflw; remaining
  families ovfhndld 50, tcpoxtfd 21, optunuse 5, m2fh7rfg 5, i3k422u3 4.

### 190. L3 round 6: drv multibyte split investigation (2026-12-27)

- Tried to unblock fltovflw (messages contain `±inf`). Re-enabled the prototype and fixed
  type inference gaps (value-match fallback float literals, method body aux offsets).
- drv line splitting was rewritten twice:
  1. byte scan over `s.to-bytes()` for `\n`;
  2. code-point iteration with UTF-8 length accumulation (`char.to-i64` + 1/2/3/4).
- Both still under-count the newline byte offset by 1 for the flt message (reproduced:
  ck packed line0 newline at byte 411, drv computed 410), so non-final diagnostics lose
  the last byte after `±`. Root cause not yet isolated; fltovflw stays disabled and its
  prototype code removed again.
- Cleanup: removed a stray brace left by debug-block removal; build restored.
- Final gate: L3 124 normalized diffs / 0 ERROR-set diffs; L2 303/303 PASS;
  ps-test / ast-test green.

### 191. L3 round 7: multibyte split root cause fixed; fltovflw enabled (2026-12-27)

- Root cause of the 1-byte loss: `drv.pack-merge` split the merged diagnostic pack with
  `rest.index('\n')` (CODE-POINT index) while slicing with `slice-bytes` (BYTES). Any line
  containing `±` (fltovflw message) lost one trailing byte on every non-final line.
- Fix: `pack-merge`'s split now uses `drv-byte-index` (byte scan over `s.to-bytes()`),
  the same helper already used by cmd-vet's line loop. Verified with a temporary `±Z`
  message: all lines now keep the tail intact.
- Re-enabled fltovflw (float `+ - * / %` without declared behaviour): type inference from
  params / Let values / value-match float fallbacks / infix chains, operator position from
  Infix slot 1, `?f32/?f64` targets and `#{overflow=inf|error}` exempt.

Final gate: L3 normalized diffs 124 -> **119**, ERROR-set diffs **0**;
L2 still 303/303 PASS; ps-test / ast-test green.
Remaining: ovfhndld 50, tcpoxtfd 21, optunuse 5, m2fh7rfg 5, i3k422u3 4, others <10.

### 192. L3 round 8: stable overflow slot for ExpressionStatement (2026-12-27)

- ExpressionStatement slot 0 was already borrowed for timeout pre-render and for the
  xmicjezl overflow marker; `ps-preserve-wrap` overwrote it with "0", so chbx2waz could
  not see statement-level `#{overflow=...}` on field/assignment matches.
- ps-apply-overflow now also writes the mode to slot 1 (stable copy). ck's chbx mode
  reader (and the flt mode helper) prefer slot 1 and fall back to slot 0.
- This removed chbx false positives in chain-copy / diff-debug.

L3 on stable tree: normalized diffs 119 -> **117**, ERROR-set diffs 0.
L2 still 303/303 PASS; ps-test / ast-test green.
Remaining: iter-place-write chbx misses (for-loop subject matches), ovfhndld 50,
tcpoxtfd 21, optunuse 5, m2fh7rfg 5, i3k422u3 4.

### 193. L3 round 9: for-loop chbx investigation (2026-12-27)

- iter-place-write chbx2waz misses (ctl 12, noc 0): detection conditions all true
  (wildcard empty arm, dotVal option arm, match `{` position present), but subject `x`
  was classified as "declared ok" by chbx's GLOBAL initializer lookup: another Let `x`
  in the same file carried an overflow annotation, suppressing this loop-variable match.
- Tried per-root scoped initializer collection (ck-init-collect): Program/Block traversal
  returned no Lets in practice, which re-broke all.no (sum-opt declared case). Reverted to
  the global collector; the scoped path remains as dead code for now.
- Net state unchanged: L3 117 normalized diffs / 0 ERROR-set diffs; L2 303/303 PASS.
- Next: fix ck-init-collect's subtree traversal (so scope-aware init lookup works), then
  re-enable scoped lookup to remove the for-loop false negative.

### 194. L3 round 10: chbx scope-root plumbing (2026-12-27)

- chbx now carries a separate scope root (Program or function body) while walking, instead
  of passing the current match node to the initializer lookup. Scoped `ck-init-collect`
  then correctly finds annotated Lets inside blocks (all.no sum-opt stays silent).
- iter-place-write still misses all 12 chbx warnings: detection reaches the match with
  kind=0 and a valid `{` position (line 22 col 8), but the pushed diagnostic never reaches
  the final pack. Suspected []str output-slice propagation loss from the deep recursive
  walk; reverted to the global initializer lookup for now (baseline preserved).
- Net state: L3 117 normalized diffs / 0 ERROR-set diffs; L2 303/303 PASS.

### 195. L3 round 11: chbx diagnostic lost after ck.check (2026-12-27)

- With scoped initializer lookup enabled, iter-place-write detection reaches kind=0 with a
  valid `{` position and ck.check's `out` visibly holds 8 chbx2waz entries; the final
  packed string built by ck.check also contains them (length 2077).
- After returning to drv, however, the pack no longer contains chbx2waz and no diagnostic
  renders. The drv-side merge/render path (or the cross-module str hand-off after merge)
  silently drops these entries; debug probes inside the `ps-errs == 0` branch did not even
  print, which needs a separate investigation.
- Reverted to the global initializer lookup and removed the probes; baseline preserved.

State: L3 117 normalized diffs / 0 ERROR-set diffs; L2 303/303 PASS.

### 196. L3 round 12: cmd-vet output loss for iter-place-write (2026-12-27)

- Even an unconditional `print` immediately after `drv.pack-merge` produces no output for
  iter-place-write, while the same build prints normal diagnostics for other files. This
  points at the cmd-vet tail path for this file (diagnostic buffering / early exit), not
  at chbx detection or pack contents: ck.check demonstrably had 8 chbx entries in `out`
  and a 2077-byte packed string containing chbx2waz.
- Probes removed; baseline preserved. iter-place-write remains the known chbx false
  negative.
- State: L3 117 normalized diffs / 0 ERROR-set diffs; L2 303/303 PASS.

### 197. L3 round 13: iter-place-write crash is pre-existing (2026-12-27)

- iter-place-write's missing chbx diagnostics are not a chbx bug: noc vet on that file
  exits rc=139 (SIGSEGV) before rendering anything, and the crash reproduces on every
  older noc snapshot (compiler12/15/16/18), i.e. it predates this round's work.
- Bisect by disabling every new pass (rdnparen / chbx / flt / dscdcall / inparmut /
  nested-ternary) still segfaults, so the fault is in the pre-existing ck core
  (not-defined / 6kryrbsq family) lldb shows a stack overflow inside ast_nd_at callers.
- Passes restored (0 BISECT markers); no behaviour change. iter-place-write remains a
  known pre-existing crash, not an L3 regression.
- State: L3 117 normalized diffs / 0 ERROR-set diffs; L2 303/303 PASS.

### 198. L3 round 14: iter-place-write crash still unresolved (2026-12-27)

- Added a recursion-depth guard (512) to `ck-ref-collect`; iter-place-write still exits
  rc=139, so the stack overflow is not on that walker (or occurs before it).
- Remaining candidates in the pre-existing ck core: format-string scan, generic surface
  scan, or the first-pass arena loop. lldb shows the fault inside ast_nd_at with an
  already-overflowed stack, so further bisection needs per-pass instrumentation.
- Depth guard is harmless for normal inputs and kept. iter-place-write stays a known
  pre-existing crash; L3 state remains 117 normalized diffs / 0 ERROR-set diffs,
  L2 303/303 PASS.

### 199. L3 round 15: ovf stride crash + coalesce realignment (2026-12-29)

- Found the iter-place-write SIGSEGV: ps-ovf-sm / ps-ovf-decl-sm still walked matchArm
  aux with stride 13 after coalesce widened it to 14. Wrong Condition/Body indices made
  ps-ovf recursion run away (stack overflow in ast_nd_at). Both sites now use 14; noc vet
  iter-place-write returns rc=0 again.
- bin/no was rebuilt by a parallel session with newer coalesce lowering: the ok arms of
  both `?` and `??` are now wildcard+dotVal (no Identifier condition). ps-co-emit updated
  to match.
- The new Go lowering also records the expanded result type on following Lets
  (`x = __co_out_N` -> `?i64`). noc now registers __co_N/__co_out_N types from the left
  call/identifier type, falls back to the right operand type (literal / slice literal),
  and backfills a Let's inferred Type node after coalesce expansion.

Gates: L2 303/303 PASS; L3 117 normalized diffs / 0 ERROR-set diffs; ps-test / ast-test
green. iter-place-write no longer crashes (chbx still misses 4 due to the global
initializer lookup noted in §195).

### 200. L3 round 16: scoped initializer lookup is unusable (2026-12-29)

- With the iter-place-write crash fixed, re-enabled the scoped chbx initializer lookup:
  iter chbx improved 0 -> 8, but a full L3 run exploded to 296 files with ERROR-set
  differences: noc began emitting `jfo4w2df` ("source file path is not a valid name")
  for ordinary paths like tests/all.no, i.e. the scoped path pulled the checker into a
  different internal state than the global path.
- Reverted to the global initializer lookup; all.no is clean again and L2 is back to
  303/303 PASS. The sroot plumbing stays but is unused.
- Known residual: iter chbx 8 vs ctl 12 (sub/iter-*-opt subjects), thread-channel 9 vs 7,
  stmt-boundary 3 vs 4. State: L3 117 normalized diffs / 0 ERROR-set diffs.

### 201. L3 round 17: i3k422u3 prototype reverted (2026-12-29)

- Implemented a result-parameter-never-assigned check (i3k422u3): Parameter position in
  slot 1, results region from sig counts (self excluded, option results skipped), and a
  broad "assigned" collector (Let / MultiAssign / Unwrap / AssignExpression / all
  Identifiers / loop vars / SurfaceMatch arm bodies).
- Matched the probe form exactly, but a full L3 run went 117 -> 122 normalized diffs
  (still 2 under-reports in coro-method/coro-param), so the check is net negative.
- Reverted the call and the Parameter slot write; dead helper code remains for a later,
  more precise port. L2 back to 303/303 PASS; L3 baseline 117 / 0 ERROR-set diffs.

### 202. L3 round 18: tcpoxtfd prototype reverted (2026-12-29)

- Conservative redundant-annotation check: Let with explicit Type + RHS call whose first
  result type equals the annotation (std ck-sig or user FunctionDefinition), with
  `?fs.file`-style option stripping and scalar-option exclusions.
- chan.no matched exactly (7/7), but a full L3 run exploded to 171 normalized diffs:
  the inference accepted many annotations the Go checker keeps (nested option/struct
  types, container element rules), i.e. mass false positives.
- Call removed; dead helper code remains for a future precise port. L2 back to 303/303
  PASS; L3 baseline 117 / 0 ERROR-set diffs; ps-test / ast-test green.

### 203. L3 round 19: chbx closure/arm coverage (2026-12-30)

- chbx now skips FunctionLiteral bodies (Go does not collect closure-internal matches):
  thread-channel-regressions 9 -> 7, matching ctl exactly.
- chbx now recurses SurfaceMatch arm bodies (aux offset 11): stmt-boundary 3 -> 4 and
  async 10 / coro-basic 13 all match ctl exactly.
- One new over-report remains in number-more: the subject initializer is
  `-9223372036854775807 - 1` (prefix-minus literal), which needs prefix-literal folding
  in ck-arith-proven; the patch was reverted because the shared bin/no became unusable
  (see below), so it stays unimplemented.
- External blocker: a concurrent session modified src/std/net/{proxy,http,tls}.no and
  rebuilt bin/no (Dec 30 01:02). Building noc now fails on std/net/proxy.no:
  "vec.push ... option into []byte" (percent_decode), unrelated to compiler/src.
  compiler/src/ck.no still parses (no ast OK); last successfully built snapshot is
  compiler36.
- Validated gates: L2 303/303 PASS with compiler36. L3 with the new ctl reports
  123 normalized diffs but the harness G6 invalidated the run (ctl changed mid-run);
  the last valid L3 number is 117 / 0 ERROR-set diffs (compiler29).

### 204. L3 round 20: clean snapshot oracle + chbx refinements (2026-12-30)

- Shared bin/no stayed broken (std/net/proxy percent_decode), so validation moved to the
  versioned snapshot `bin/no-v0.4.89-1-gb9a71f9b-dirty`; noc builds and both gates run
  cleanly with it.
- chbx refinements (validated against the snapshot oracle):
  - skip FunctionLiteral bodies (closure-internal matches are not collected): thread
    channel regressions now 7/7;
  - recurse SurfaceMatch arm bodies: stmt-boundary 4/4, async 10/10, coro-basic 13/13.
- number-more's negative-literal subject now proves always-ok: ck-int-lit handles
  `-literal`, and + - * overflow checks use the language's default overflow=error
  option instead of a magnitude heuristic. number-more now only lacks ovfhndld and
  xmicjezl (families not implemented), no chbx mismatch.
- Valid gates with the snapshot oracle: L2 303/303 PASS; L3 123 normalized diffs /
  0 ERROR-set diffs; ps-test / ast-test green. (The wobbly `bin/no` remains the release
  ruler once the parallel std/net session is fixed.)

### 205. L3 round 21: ovfhndld subset reverted (2026-12-30)

- Implemented the named-binding subset of ovfhndld (Let with integer arithmetic RHS,
  no `#{overflow}` annotation, non-option/non-container target) and it matched chan.no
  exactly (7/7).
- Full L3 with the snapshot oracle went 123 -> 136 normalized diffs: the conservative
  operand typing (unknown treated as integer) over-reports string/char/struct cases the
  Go checker suppresses (format, arr, char, coalesce, ...). Net negative.
- Call removed; helper code kept for a future port that mirrors Go's full
  inferExprType/consumption analysis. Valid gates with snapshot oracle:
  L2 303/303 PASS; L3 123 normalized diffs / 0 ERROR-set diffs.
- Shared bin/no is still broken by the parallel std/net session; the versioned
  no-v0.4.89-1 snapshot remains the validation oracle.

### 206. L3 round 22: shared ruler recovered but keeps rebuilding (2026-12-30)

- The parallel std/net session repaired bin/no (02:07); noc builds against it again
  (compiler42) and L2 is 303/303 PASS.
- L3 with the release ruler reports 123-125 normalized diffs but every run ends in G6:
  bin/no is rebuilt repeatedly during the run (10:41, 11:10, ...), so the ERROR-set diffs
  seen (http-*, net.no) are transient artifacts of a broken mid-run ctl, not reproducible
  afterwards (direct vet shows no ERROR on those files).
- Last internally consistent numbers remain: L2 303/303 PASS; L3 123 normalized diffs /
  0 ERROR-set diffs with the no-v0.4.89-1 snapshot oracle. Rerun L3 on a quiet tree for a
  release-ruler figure.
### 207. L3 round 23: optunuse prototype + ruler drift (2026-12-30)

- optunuse prototype: per-scope read scan; option Lets (explicit ?T or index RHS) whose
  name is never referenced. Matched position and most text on option/safe-index/
  tagged-enum files (net/misc missed 1), but the rendered message differs: one extra
  comma in the fixed prefix and the tail ("an unwrapped ?T.") is lost after rendering,
  so those files still differ. Reverted the call; helpers kept.
- Shared bin/no drifted again (concurrent parser work adding identifiers such as
  _SIGNAL/_RES): L2 against it is 278/26, but this is oracle drift, not noc.
- Stable snapshot gates: L2 **304/304 PASS**, L3 123 normalized diffs / 0 ERROR-set
  diffs (no-v0.4.89-1 oracle, corpus now 304 files).

### 208. L2 live-src drift: chan IterationExpr Range + select feature (2026-12-30)

- Parallel parser work added a multi-channel select feature and changed the chan-recv
  sugar AST: IterationExpr now carries a Range child equal to the channel, in addition
  to RangeExpr (dump shows the identifier twice).
- noc mirrored the Range child in ps-parse-chan-recv-sugar. Against the live bin/no this
  took L2 from 278/26 to **303/1**: only tests/select.no still differs.
- select.no needs the full new feature port (parser: `select i <- c1 | c2`, bare
  `i <- c1 | c2`, sugar `<- c1 | c2`, ChanSources/IsSelect/SelectBareArms, plus the
  LowerSurface expansion of arm bodies into try-recv + value match). That is a separate
  multi-hundred-line port and the feature may still be in flight in the parallel session.
- Note: the no-v0.4.89 snapshot oracle is now stale for L2 (it predates the extra Range
  child); it is still useful for L3 baselines but not for current AST parity.

### 209. L2 live-src select port completed (2026-12-30)

- Ported the parallel session's multi-channel select feature:
  - new SELECT token/keyword (`select`), bare `i <- c1 | c2:` and sugar `<- c1 | c2:`;
  - `ps-select-ahead` lookahead avoids the generic expression parser eating `|` as
    bitwise-or; `ps-select-src(es)` parses channel name/dot chains;
  - IterationExpr gains `select: true` (slot 4) and `ChanSources` KIDS after Range/
    RangeExpr; inparmut's `<-` coordinate moved to slot 5;
  - bare-arm bodies are wrapped as SurfaceMatch on the loop variable;
  - asp.no and src/parser/dump/spec_gen_test.go regenerated from the current Go src.
- L2 against the live bin/no: **305/305 PASS**. L3 live: 130 normalized diffs /
  0 ERROR-set diffs. ps-test / ast-test / tok-test / lx-test / util-test green;
  `go test ./parser/...` (incl. regenerated spec test) passes.

### 210. L3 round 24: select port + flt call-arg suppression (2026-12-30)

- select feature port complete (SELECT token, select-ahead lookahead, ChanSources KIDS,
  select slot 4; inparmut coord moved to slot 5). L2 live: 305/305 PASS.
- fltovflw over-report fix: float arithmetic sites inside call arguments are not reported
  by Go; ck-flt no longer descends into CallExpression subtrees (both as statement root
  and as expression child). float-more now 10/10. debug.no still has 6 loop/global
  accumulator sites Go suppresses (rule not yet mirrored).
- Live gates: L2 305/305 PASS; L3 130 normalized diffs / 0 ERROR-set diffs;
  ps-test / ast-test green.

### 211. coalesce (`??` / `?`) AST parity: 306/306 L2 PASS (2026-12-30)

- Context: Go's coalesce refactor (parseLetStatement `case *CoalesceExpression`,
  coalesceExprType/coalesceSignedIntBase/coalesceSubjectType, expandCoalesce
  recursive pre-insertion) made the live oracle differ from noc in 33 L2 files.
- Ported to `compiler/src/ps.no`:
  - new helpers `ps-co-*` (has-opt/unopt/unptr/last-seg/all-digits/starts-byte/
    recv-key/is-container-ty/sig-ret-raw/call-ret/field-ty/arith-op-int/
    signed-base/index-recv-ty/index-base-raw/index-elem/option-arith-elem/
    subj-elem/expr-ty), mirroring Go type.go / lowering.go helpers used by
    coalesce type inference;
  - `ps-parse-let` gains the `K-COALESCE-EXPRESSION` arm (existing-type guard via
    `ps-var-type-strict-eff`, `??` ⇒ base T, `?` ⇒ ?T, mark inferred);
  - `ps-co-emit` registers `__co_N` / `__co_out_N` only when Left is an option
    (Go `coalesceSubjectType` + `registerType` semantics);
  - `ps-co-expand` now propagates the statement's `overflow` mode onto the
    synthetic lets it emits (`ps-stmt-ovf` mirrors Go `overflowModeFieldOf`,
    matching `propagateOverflowModeToCoalesceLets`);
  - `ps-co-expand-push` inserted at 7 statement-sequence sites (bare-match NEWLINE
    and inline, loop body, standalone body, `ps-parse-match` LBRACE / NEWLINE /
    inline), with `sl-fst` / `mn-fst` preserving arm-doc anchoring;
  - `ps-arm-blk-match` / `ps-bm-block-shape`: first-token direct blockMatch for
    UNDERSCORE/RARROW/COLON/LPAREN/NOT/literals (mirrors Go
    `classifyBlockAtCurrent`), fixing `{ _ = 2 }` arm-body shapes.
- Gate: L2 against live `bin/no` **files=306 ctl_ok=306 sut_ok=306 SAME=306 DIFF=0**.
  (Built in an isolated HEAD copy with only ps.no overlaid, because the shared tree
  was mid-edit by a parallel session; the patch was then re-applied to the live
  `compiler/src/ps.no`.)
- Go implementation observations collected in `docs/design/nolang-go-impl-issues.md`
  (A1–A14, B1–B2, C1–C2) for later review; not changed in Go.
