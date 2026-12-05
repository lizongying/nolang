# 方案：算术与索引统一返回 option

> ⛔ **D11（2026-11-06）已取代本文件的 D1**：`#{index-out=…}` 注解**废弃并一次性移除**，全仓语料
> （90 个被跟踪文件 / 1029 行）迁移为显式 match / `?=` / 块 match 兜底；残留注解是编译错误。
> 「显式 plain 型别 `v i64 = a[i]` 拉回 plain」这条逃生口同时废除；把 `?T` 当普通值用升级为
> **阻断 `no build` 的硬错误**。下文凡涉及「注解保留／注解给默认值／1007 个站点」的叙述均为
> **历史记录**（D11 实测 `src/std` 为 789 行，已全量迁移）。D4 / D7 / D9 / D10 与 §12.2.1
> map 规则**继续有效**。
>
> `?=` 简写在**两种情形之一**下即可使用：函式有 `?T` 结果参数，或陈述位于陈述层级块 match
> `{ ... }: { err -> _  /  -> _ }` 主体内（D10）。返回值不是 option 的函式用块 match 包住即可。

> ⛔ **D2 修订（2026-11-10）**：`idxhndld` 由 **HINT 升为 ERROR**（`no vet` 报 `[ERROR]`、退出码非 0）。
> 理由：D11 移除 `#{index-out=DEF}` 后，索引 option 已没有「加注解取默认值」这条出口，产生处未显式消费
> 不再是风格提示。`ovfhndld` / `ovf-int-default` 仍为 HINT，`optunuse` / `idxbruse` 仍为 ERROR。**⚠️ 2026-12-04 再修订：`optunuse` 降为 HINT（不阻断建置），`_ = <变量>` 语法移除（`blnkvref` ERROR）。**
> `no build` 的硬错误子集（`build/transpiler_validate.go`）维持只依 `BareIndexUseTraceID` 拦截，
> 避免 std 既有语料收口前让所有程序无法编译；**语料收口以 `no vet` 为准**。下文 §3.4 表格为 D2
> 原始定案（历史记录）。实作见 `src/checker/lint.go` 的 `runLintUnhandledIndex`。

> 状态：**已实施（见 §11）**——主体 M1–M5 与 M4(str/txt→?char) 已落地；D7 定案为「用户侧恒 option + 内部消除」（§8.1(a) 最终修订，2026-10-15）。**D9「下标写入必须显式解包」于 2026-10-15 定案，见 §12（编译器实现与全仓迁移进行中）**。本文件曾长期停留「待实施」草稿，§11 为 2026-10-13 实测复核结论。  
> ⛔ **佈局已改（2026-11-12）：`?T` 逐載荷定型**。本文件下文凡提到「共用單一 `%option`」「32 位元組
> 固定槽」「24 位元組內聯載荷」的敘述均為**歷史記錄**。現行佈局是每個載荷型別各自一個
> `%option_<key> = { i8 tag, [K x i64] }`：1 位元組標籤、載荷固定在**位元組偏移 8**、
> `K = roundUp8(sizeof(T))/8`；`roundUp8(sizeof(T))` 超過 `option-payload-inline-threshold`（預設 **256**、
> 最小 8，均只計載荷、不含 8 位元組標籤區）的載荷改存堆指標，**err 載荷恆裝箱**。唯一來源 `src/mir/layout.go`；敘述見
> `docs/docs/lang/syntax.md`〈可空類型(option)・內存佈局〉與 `memory.md`。下方 D1–D10 的
> **語義決策全部繼續有效**——佈局變動不改變任何 match / `?=` / 診斷行為。

> 涉及层：parser / checker / mir / lsp / fmt / build / 语料迁移  
> 相关既有文档：`docs/docs/lang/syntax.md`〈整数运算溢出〉〈可空类型(option)〉、`NOLANG-OWNERSHIP-MODEL.md`

---

## 1. 已确认的设计决策

| #  | 决策                                    | 结论                                                                                                                                        |
| -- | ------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------- |
| D1 | `#{overflow=…}` / `#{index-out=…}` 注解 | **保留，但只影响行为、不解包**。仍可写、仍生效（overflow 决定 wrap/clamp0/min/max/saturate；index-out 决定越界取值），但**结果类型恒为 `?T`**。注解**不是**消费路径 —— 仍须 `?=` 或 match 解包。 |
| D2 | 诊断分级                                  | 产生 option 处（`ovfhndld` / `idxhndld` / `ovf-int-default`）由 **ERROR → HINT**；"既没上抛、也没解包"另立 **ERROR**（新 trace `optunuse`）。**⚠️ 2026-11-10 已修订：`idxhndld` 升回 ERROR，见文首。** |
| D3 | `no fmt --fix=<新类>` 修复形态              | **能上抛就上抛，否则 match 解包**：所在函数已有 `?T` 结果参数 → `x ?= <expr>`；否则 → `__o = <expr>` + `x = __o: { ok -> it, -> <默认零值> }`。                         |
| D4 | 空 `->` 臂语义                            | **默认零值**（0 / 0.0 / false / '' / 空容器 / 零值结构体）。                                                                                             |
| D5 | `-> return`                           | **新增**：值-match 的臂体为 `return` 时直接从当前函数返回，该臂不参与"各臂值类型一致"检查。                                                                                 |
| D6 | 统一规则作用范围                              | 整数 `+ - * / %`、容器索引 `arr[i]`、`str`/`txt` 索引 `s[i]`。**不含**浮点算术、`char` 算术（保持现状）。                                                            |
| D7 | in-bounds 豁免 | **最终定案（2026-10-15）：两层分离。** ①**用户侧**：即使编译器能静态证明不会溢出/除零/越界，`arr[i]` / 算术**一律产生 `?T`**，后续使用必须解包（match / `?=` / `_ =`）——**无任何用户侧豁免**。②**语言内部**：编译器在能证明安全时**内部消除** option 包装与解包（codegen/MIR 优化，如省略 nil 检查、直接走 ok 分支），用户不可见。`bounds.go` 静态分析保留，服务内部消除与诊断，**不影响用户侧类型**。 |
| D8 | match 穷尽性                             | **不放宽**。注解使失败情形变成"有值"，`nil`/`err` 臂虽永不触发仍**必须写**——值终究要靠 match 解包出来，match 是唯一的解包语法。不引入"注解后只需 `ok` 臂"的特例。                                   |
| D9 | 下标写入（index store）                   | **必须显式解包**（2026-10-15 定案）：`a[i] = v` 为 ERROR（新 trace `idxwrite`），正确写法为 place-match（多行形式，match 臂以换行分隔）或错误上抛 `a[i] ?= v`；**map（`[K]V`）不需要解包**——`m['b'] = c` 直接写（put 语义，无越界写，§12.2.1）；D7 两层分离延伸到写入侧（可证明界内 → 内部消除、零开销；用户侧无豁免）。详见 §12。 |
| D10 | 陈述层级块 match `{ body }: { arms }`（2026-11-06） | match 主語的第三種形態（值 / 表達式 / 塊）。**只陳述、不是表達式、不能賦值、無區塊尾值**。主體內 `?=` 由**最近的**塊 match 捕捉（巢狀取最內層，優先於函式 `?T` 結果參數），捕捉遞迴到裸塊 / if / 迴圈 / 臂體；函式定義是邊界、函式字面量不是。主體走完匹配 `nil`，失敗匹配該次 `nil`/`err`；**一次失敗停住整個主體**（含後續 iteration），arms 只跑一次。穷尽性沿用標準三態 `?T` 規則（無兜底臂時連不可達的 `ok ->` 也要補），不引入 checker 特例。展開只用既有核心 AST（合成 `?T` 區域變數 + `if` 守衛鏈 + 一般 match），**零新增 HIR/MIR kind**；`no fmt` 原樣往返 `}: {`。詳見 `docs/docs/lang/syntax.md`〈Match 主語的三種形態〉。 |

### D1 的直接后果（必须写进预期）

注解不再是消费路径，意味着：

- `#{overflow=wrap}` ⏎ `x = a + b` ⇒ `x : ?i64`（**不再**是 plain `int`）。要拿到值必须 `x: { ok -> it, … }` 或 `x ?=`。
- `#{index-out=zero}` ⏎ `x = arr[i]` ⇒ `x : ?elem`（**不再**是 plain `elem`）。
- 因此 **`src/std` 的 3557 个 `#{overflow}` 与 1007 个 `#{index-out}` 站点本次全部需要迁移**（这正是原需求里"可能需要插入很多前面的解包操作"所指）。
- §2.2 里"std 已 100% 标注 ⇒ 本次无需改动"的推论**作废**，见修订后的 §2.2。

### 尚待定案（见 §8.1）

- **D1-b**：`s[i]` 变 `?char` 的影响面最大（`src/std` 大量文本解析），先按 §7.1 测量再决定是否分期。
  **状态（2026-10-13）：已与主体同期落地。** §7.1③ 测得 src/std 11 处 + tests 34 处需迁移（几乎全是同一 x25519 十六进制解析块在 16 文件的副本），< 50 阈值，故直接同期做；`parser/type.go` 的 `containerElemType` 对 str/txt 返回 `char`，`s[i]` → `?char` 已生效（详见 §11.3）。

---

## 2. 现状（实测，2026-10-12，`f0c71559`）

### 2.1 今天谁产生 option、谁报错

| 写法                                 | 现状                   | 说明                                     |
| ---------------------------------- | -------------------- | -------------------------------------- |
| `x = a + b`（未标注，非 `?T` 函数）         | **ERROR** `ovfhndld` | 纯算术不触发就地捕获                             |
| `x = a / b`（有符号，未标注）               | `x : ?T`（自动）         | `inferOptionDivMod` 合成 `?T` 注解         |
| `x = arr[i]`（非 `?T` 函数）            | **ERROR** `idxhndld` | 索引捕获被 `enclosingFuncHasOptResult()` 挡住 |
| `x = arr[i]`（`?T` 函数内）             | `x : ?elem`（自动）      | 就地捕获                                   |
| `x = s[i]`（str）                    | `x : char`（plain）    | `isSafeIndexBase` 明确排除 str/txt         |
| `#{overflow=wrap}` ⏎ `x = a + b`   | plain `int`          | 注解解包                                   |
| `#{index-out=zero}` ⏎ `x = arr[i]` | plain `elem`         | 注解给默认值                                 |
| `x ?= a + b`                       | 上抛                   | 要求函数有 `?T` 结果参数                        |

结论：**规则不统一**——同样是"算术/索引绑定到新变量"，`/ %` 自动成 option、`+ - *` 报错、索引视所在函数而定。

### 2.2 语料规模

| 位置         | 文件  | 行数     | `#{overflow}` | `#{index-out}` | `?=` | 索引表达式（≈） | `.byte(` |
| ---------- | --- | ------ | ------------- | -------------- | ---- | -------- | -------- |
| `src/std`  | 118 | 75 156 | 3 557         | 1 007          | 2    | ~651     | 544      |
| `tests`    | 528 | 29 241 | 212           | 93             | 27   | —        | —        |
| `compiler` | 62  | —      | —             | —              | —    | —        | —        |

`./bin/no vet src/std` 当前 **0 error / 0 warning / 145 hint**——即 std 已 100% 标注完毕。  
**但这不是"本次无需改动"**：因为 D1 规定注解只影响行为、不解包，std 的 **3557 + 1007 = 4564 个  
已标注站点本次全部会从 plain 变成 `?T`**，全部需要补消费（`?=` / match / `_ =`）。  
迁移面因此有四块：

| 来源                    | 站点数（std） | 说明                   |
| --------------------- | -------- | -------------------- |
| 已标注 `#{overflow}`     | 3 557    | D1：不再解包 ⇒ 变 `?T`     |
| 已标注 `#{index-out}`    | 1 007    | D1：不再解包 ⇒ 变 `?T`     |
| 未标注但当前不报错的索引读取        | 待测       | D7：in-bounds 豁免取消后新增 |
| `str`/`txt` 索引 `s[i]` | 待测       | D6：`char` → `?char`  |

后两块的数量必须先用 §7.1 的探针测出来，再决定 §8 的分期。前两块的数量是确定的，  
是本次迁移的主体工作量（std 一处平均约 4 行，合计约 1.8 万行）。

### 2.3 相关实现位置（关键锚点）

| 关注点          | 位置                                                                                                                                                                  |
| ------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| 算术/索引绑定推断    | `src/parser/lowering.go`：`inferOptionDivMod`(506)、`maybeCaptureOptionAssign`(712)、`collectCaptureNodes`(642)、`captureInfixInner`(578)、`synthesizeNullableType`(553) |
| 安全索引判定（三方共用） | `src/parser/type.go`：`isSafeIndexBase`(311)；`src/parser/bounds.go`：`AnalyzInBoundsForFunc`、`p.inBoundsIdx`                                                          |
| 零值合成（可复用）    | `src/parser/lowering.go`：`zeroValueLiteralFor`(1333)                                                                                                                |
| 值-match 臂校验  | `src/parser/desugar.go`：`validateMatchArmReturns`(135)，错误在 151 行                                                                                                    |
| match 展开     | `src/parser/lowering.go`：`lowerSurfaceMatch`(1657)                                                                                                                  |
| 未处理溢出检查      | `src/checker/checker.go`：`ValidateUnhandledOverflow`(4523)、`ValidateUnhandledIndex`(4855)、`isDirectOverflowValue`(4393)                                             |
| 诊断接线 / 严重度   | `src/checker/lint.go`：20c(507)、20d(538)、20e(558)                                                                                                                    |
| 批量修复         | `src/cmd/no/main.go`：`fmtOverflowFixes`(1556)、`fmtProcessFixFile`(1459)                                                                                             |

---

## 3. 目标语义规格

### 3.1 产生 option 的表达式

1. **有符号整数算术** `+ - * / %`：`i8..i128`。溢出 → `err`；`/ %` 除零 → `err`。
2. **无符号整数算术** `+ - *`：与现状一致，同样产生 option（`/ %` 不产生）。
3. **容器读取** `arr[i]`：定长数组 / 切片 / vec；越界 → `nil`。**含当前可证明在界内的读取**（D6）。
4. **`str` / `txt` 索引** `s[i]`：越界 → `nil`，成功 → `ok(char)`（D6）。
5. **`str.byte(i)` / `txt.byte(i)`**（2026-10-21 修订，原列在"不产生 option"）：越界 → `nil`，
   成功 → `ok(byte)`。裸字节读取此前**完全不做边界检查**，越界索引是未定义行为；`.byte`
   是公开方法，因此与 `arr[i]` 对齐：失败即 `nil`，不得再读越界缓冲。

不产生 option（2026-11-03 特例定案）：浮点算术、**`byte` 算术**、**`char` 算术**、位运算、比较、`&&`/`||`、  
`str` 的 `-`/`+` 拼接。字节级原始写入器 `._set-byte(i, b)`（2026-11-11 起 std 私有，
公开拼写 `set-byte` 已撤销）无结果，同样不涉及。

> **`byte` / `char` 是溢出语义的特例**：无 option 机制、不受 `#{overflow}` 注解管辖。
> `byte` 溢出静默 2's 补数回绕；`char` 码点算术结果超出合法码点范围（`< 0` 或 `> 0x10FFFF`）为 `-1`（无效码点哨兵）。
> 对比之下，`i8`–`i128` / `u8`–`u128` 一般用于真实业务数值，默认溢出 `err` 不回绕——两族的区别是刻意的：
> byte/char 的典型用途（字节流、码点遍历）天然容许回绕，option 反而徒增解包噪音。
> 用户侧文档见 `docs/docs/lang/syntax.md`〈特例：byte 與 char 算術〉。
> ⚠️ 实现层待对齐（记录在案）：byte 上溢目前未回绕（宽域存储，`250+10` → `260`）、char 的 `-1` 哨兵尚未实现。

> **注解不改变上述分类（D1）**：`#{overflow=…}` / `#{index-out=…}` **不改变结果类型**，  
> 只改变"失败时怎么取值"。`#{overflow=wrap}` ⏎ `x = a + b` 的 `x` **仍是 `?i64`**，  
> 只是溢出时 `ok` 的 payload 是回绕值而非 `err`。
>
> **2026-10-21 修订说明（第 5 条）**：`.byte(i)` 从"保持现状"移入本列表，理由是它不是
> 语言内部的索引语法，而是**用户可见的公开方法**，用户需求明确"可能出错"——越界必须
> 可观测。修订一并带出两条实现约束：
>
> - **`str.byte` / `txt.byte` 必须在 std 有 `#{buildin}` 声明**（`str.byte = (i i64) (c ?byte)`），
>   不允许"只有 Go 表、std 无声明"的内建——否则 LSP 找不到方法定义，签名表也会与 Go 表漂移。
> - **"显式 plain 标注 + option 呼叫"同样是静默拆包**：`b i64 = s.byte(0)` 必须报
>   `15w45dqk`（与 `k i64 = a + b` 同一条规则、同一个 trace）。实现见 checker.go 的
>   `optionResultOfCallTarget`：右值是**可静态判定返回 option** 的方法呼叫时，把推断型别
>   升格为 `?T` 交给 15w45dqk，解析来源依次是 std 签名表、Go builtin 表的 str/txt 裸名回落；
>   结果仍带型别变参（泛型 `?v`）或多模歧义的键一律不猜。

### 3.2 绑定与类型推断（统一规则）

```
x = <产生 option 的表达式>      ; x 为新变量、无显式类型注解
=> x : ?T                       ; T 为内部类型
```

- 与今天的差异：`x = a + b` 不再报错，而是 `x : ?i64`；`x = arr[i]` 在任何函数里都是 `x : ?elem`；  
  `x = s[i]` 是 `x : ?char`。
- **`#{overflow=…}` / `#{index-out=…}` 不影响本推断**：带注解的陈述同样得到 `?T`（D1）。  
  这是与今天最大的行为差异 —— 今天注解会把结果变成 plain，现在不会。
- 显式**类型**注解优先：`x i64 = a + b` 仍报 `cannot assign ?i64 value to i64 variable`。
- 已存在的 plain 变量仍是错误（`x i64 = 0` 之后的 `x = a + b`）。

### 3.3 消费 option 的合法路径

1. `x ?= expr` —— 上抛（要求所在函数有 `?T` 结果参数，**或**位于陈述层级块 match 主体内，见 D10）。
2. `x: { ok -> … , nil -> … , err -> … }` —— match 解包（穷尽性由既有 `match_exhaustive.go` 保证）。
3. `_ = <expr>` —— 显式丢弃表达式的值（副作用调用 `_ = fs.write-str(..)`、
   索引探针 `_ = a[i]`、算术 `_ = 1 + 2`）。
   **`_ = <变量>` 已于 2026-12-04 移除**：局部变量由内存分析在作用域退出时释放，
   显式丢弃既不释放也不消费任何东西（实测两版 MIR 的 `OpDrop` 数相同）；
   checker 报 `blnkvref` ERROR。
4. `{ … x ?= expr … }: { nil -> …, err -> …, ok -> … }` —— **块 match 主体**（D10，2026-11-06 实施）。
   `?=` 的失败不再上抛到函式結果參數，而是由**最近的**塊 match 收斂成一條標準三態 option match；
   函式可完全沒有 `?T` 結果參數。穷尽性、臂綁定（`it` 是 `err.err`）沿用既有規則，無 checker 特例。

> **注解不是消费路径（D1）**。`#{overflow=…}` / `#{index-out=…}` 只影响行为，  
> 不会让"未消费"变成合法。写了注解仍然要 match 或 `?=`。

### 3.4 诊断分级（D2）

| 场景                                          | 现状    | 目标                                    | trace              |
| ------------------------------------------- | ----- | ------------------------------------- | ------------------ |
| 未标注整数算术（"建议加注解"）                            | ERROR | **HINT**                              | `ovf-int-default`  |
| 未标注算术绑定到新变量                                 | ERROR | **HINT**（"该变量是 ?T，记得 match 或 ?="）     | `ovfhndld`         |
| 未标注索引读取绑定到新变量                               | ERROR | **HINT**                              | `idxhndld`         |
| **option 既没上抛也没解包**（含"写了注解但没 match"）        | —     | **ERROR**（2026-12-04 降为 HINT，见下） | `optunuse`（新）      |
| 区间索引惯用法建议（`for i <- [0..N) { x = arr[i] }`） | —     | **HINT**（建议 `for i <- arr { x = i }`） | `rngidx`（新）        |
| option 赋给 plain 变量 / 传给 plain 形参            | ERROR | ERROR（不变）                             | 既有 `ValidateTypes` |

`optunuse` 的判定（单趟、函数作用域内）：  
收集本函数内由 §3.1 规则产生、且被绑定到局部变量的 option 值；对每个这样的变量检查它是否  
出现在 `?=` 左侧、`x: {…}` 的匹配主体、或 `_ =` 右侧。三者皆无 → 在**产生处**报 ERROR。  
**注解不参与判定**（D1）。

> 之所以要新立 `optunuse` 而不是把 `ovfhndld` 留在 ERROR：D2 要求产生处是 HINT（因为后面  
> 通常确有处理），而"完全没处理"必须继续硬拦——这是两条不同的规则，不该共用一条 lint。

---

## 4. 语法扩展

### 4.1 `-> return`（早退臂，D5）

```no
ao = 1 + 2
a = ao: {
    ok -> it

    -> return
}
```

- 解析：`parseMatchExprFrom` 的 inline 分支当前走 `parseExpression(LOWEST)`，`RETURN` 关键字  
  在此不被识别（实测 `vet` 报 `match arm in expression context must end with an expression`）。  
  需在 inline 分支加 `case lexer.RETURN: stmt = p.parseReturnStatement()`。
- 语义：该臂直接 `return`（void 返回；若函数有结果参数，由既有 `ValidateUnassignedReturns` 管）。
- 校验：`validateMatchArmReturns`（`desugar.go:151`）需把"末条为 `ReturnStatement`（或含 `return`  
  的 `BlockStatement`）"的臂视为 **不产出值**，跳过它、不参与"各臂类型一致"比较；  
  其余臂仍需一致。

### 4.2 空 `->` 臂 = 默认零值（D4）

```no
ao = 1 + 2
a = ao: {
    ok -> it

    ->
}
```

- 空臂在 `lowerSurfaceMatch` 展开时，按**被匹配 option 的内部类型**合成零值表达式  
  （直接复用 `zeroValueLiteralFor(tok, elem)`，与 `#{index-out=zero}` 同一张表）。
- 内部类型由 `inferIndexElemType` / `inferExprType` 得到；推断不出时**报错**（不猜）。
- `fmt` 需原样打印空臂（不能补成 `-> 0`，否则重跑不幂等）。

### 4.3 fmt 打印

- `-> return`：单行臂。
- 空臂：打印 `->` 后换行。
- 两者都要进 `src/fmt` 的 roundtrip / idempotent 测试。


## 8. 风险与取舍

### 8.1 已定案的取舍

**(a) in-bounds 豁免：两层分离（D7 最终定案，2026-10-15）。** 原稿写「取消」（用户侧一律 option），实施中一度做成「保留用户侧豁免」（D7-R1：可证明在界内的读取不产生 `?T`）。用户复核后定案为**两层分离**，纠正了「内部消除 = 用户侧豁免」的误解：

- **用户侧（语言表面语义）**：**一律 option，必须解包**。即使编译器能静态证明 `arr[i]` 不会越界、`a+b` 不会溢出、`a/b` 不会除零，`x = arr[i]` / `x = a + b` 的 `x` 仍是 `?T`，后续使用必须 match / `?=` 解包（`_ = <变量>` 已移除）。**不存在**「可证明安全 → plain 类型」的用户侧捷径。诊断同理：`optunuse` / `idxhndld` 等对 in-bounds 读取照常生效。
- **语言内部（编译器优化）**：编译器在能证明安全时**内部消除** option 包装与解包——codegen/MIR 据 `bounds.go` 分析省略 nil 检查、直接走 ok 分支、不生成冗余 match 分支。这是**不可见的代码生成优化**，不改变用户可见的类型与消费义务。
- `bounds.go` 整套**保留**，服务两个消费方：①内部消除（codegen/MIR 优化依据）；②诊断口径（`rngidx` 等 HINT 在可证明安全处降噪，仅影响提示频率、不影响 ERROR/HINT 的正确性判定）。**三方共用同一份判定**（codegen 优化 / vet 提示 / fmt 删注解），但判定结果**只影响优化与提示**，不影响用户侧类型。
- 惯用替代写法仍是**直接迭代容器**：`for i <- arr { x = i }`（`i` 即元素，无下标即无 option），`rngidx` HINT 引导这个改写（§5.2）。

**(b) `s[i]`：先测量再分期（D1-b）。** 影响面最大（`src/std` 大量文本解析，且历史上刚把  
109 处 `s[i]` 改成 `s.byte(i)`）。按 §7.1 的 ③ 测出数量：

- < ~50 处 → 与主体同期做；
- 上百处 → 拆成独立里程碑：先落主体（算术 + 容器索引），再落 str/txt 索引。

> **状态（2026-10-13）：已与主体同期落地。** 实测 src/std 11 处 + tests 34 处（< 50 阈值），故未拆独立里程碑，直接同期做。`s[i]` → `?char` 已生效。

**(c) 注解失败臂的冗余：不放宽穷尽性（D8，已定案）。** 注解把失败情形变成"有值"  
（wrap ⇒ ok(回绕值)；index-out ⇒ ok(DEF)），`nil`/`err` 臂永不触发，但**仍必须写**——  
值终究要靠 match 解包出来，而 match 是唯一的解包语法。不引入"注解后只需 `ok` 臂"的特例，  
match 穷尽性规则保持单一。§7.2 需有回归钉钉住这一点（写了注解但缺 `nil`/`err` 臂 ⇒ 照报）。

### 8.2 其它风险

| 风险                           | 表现                                                         | 缓解                                 |
| ---------------------------- | ---------------------------------------------------------- | ---------------------------------- |
| **已标注站点迁移量巨大**               | std 4564 处 `#{overflow}`/`#{index-out}` 全变 `?T`，每处要补 match | `--fix=unwrap` 幂等批量；每批 vet 归零再进下一批 |
| `?T` / plain 混用错误激增          | 大量 `cannot assign ?i64 value to i64 variable`              | `--fix=unwrap` + 先测量               |
| `?=` 适用范围受限                  | `?=` 要求函数有 `?T` 结果参数，多数函数没有                                | fix 走情况 B（match），不改签名              |
| 注解失败臂冗余（D1-a）                | `#{overflow=wrap}` 后 `err` 臂永不触发却必须写                       | M1 定案；默认不放宽穷尽性                     |
| `?char` 改变 `shouldUseMemcpy` | 编译期/运行期行为漂移                                                | 改尺寸相关代码后必须跑全语料                     |
| 删 `bounds.go` 连带回归           | `no fmt` 少了一条删注解能力；既有 bounds 测试失效                          | 同期删/改测试；golden 覆盖                  |
| 诊断严重度下调漏掉真错                  | 真正的"沉默泄漏"被 HINT 掩盖                                         | 新 ERROR `optunuse` 兜底              |
| fmt 幂等被空臂破坏                  | 重跑 `no fmt` 反复改写                                           | roundtrip 测试 + 空臂原样打印              |
| 迁移把 std 改坏                   | 运行时行为变化                                                    | 每批 vet + 全语料 golden                |

### 8.3 回滚

改动跨 parser/checker/mir/fmt，且语料被批量改写，**不是单点回滚**。策略：

- 语义改动（§5.1–5.3）与语料迁移（§6）**分成不同 commit**，语义 commit 单独可 revert。
- 语义改动尽量集中在少数几个谓词（`inferOptionArith` / `isSafeIndexBase` / 诊断严重度），  
  便于用"谓词返回旧值"的方式做对照二进制（skill 的标准手法）。

---

## 9. 里程碑与实施顺序

| 阶段                | 内容                                                                            | 出口判据                                      |
| ----------------- | ----------------------------------------------------------------------------- | ----------------------------------------- |
| **M0** 测量         | §7.1 探针（`NOLANG_OPT_UNIFIED=1`）；确定 D1-b 分期                                    | 四张计数表 + 分期决定                              |
| **M1** parser 语义  | `inferOptionArith`、删注解短路、索引捕获去门、`isSafeIndexBase` 改、`maybeIndexOutAssign` 语义改 | `go test ./parser/...` 绿；新单测（含负对照）        |
| **M1b** 删 bounds  | `bounds.go` 整套 + `inBoundsIdx` + fmt 的 `AnalyzeInBoundsIndex` 下线              | 相关测试清理完毕；`go test ./...` 绿                |
| **M2** checker 诊断 | 合并生命周期检查、删 `effOverflow` 豁免、严重度下调、`optunuse` + `rngidx`                       | `go test ./checker/...` 绿；vet ERROR 集合可解释 |
| **M3** 语法         | `-> return`、空臂零值、fmt 打印                                                       | parser/fmt 测试绿；roundtrip 幂等               |
| **M4** MIR        | str/txt 索引 option 化（按 M0 决定是否同期）                                              | 全语料编译通过；尺寸相关测试绿                           |
| **M5** fix        | `--fix=unwrap`                                                                | 幂等；对语料 dry-run（`-d`）人工抽检                  |
| **M6** 迁移 std     | 按 §6.2 顺序（主体：4564 处已标注站点）                                                     | `no vet src/std` ERROR=0；golden 无 REGRESS |
| **M7** 迁移 tests   | 同上                                                                            | 全语料 golden 只出现**预期内**的 diff               |
| **M8** 收尾         | 文档（`docs/docs/lang/syntax.md` CN + `docs/i18n/en/...` EN）、golden 手工 merge     | 全部门禁绿                                     |

---

## 10. 文档同步

- `docs/docs/lang/syntax.md`〈整数运算溢出〉〈安全索引〉〈可空类型(option)〉需重写：
  - 删除"纯算术不触发捕获"的说明；
  - 统一规则 + **三条**消费路径（`?=` / match / `_ =`）+ 诊断分级表；
  - **明确写出注解只影响行为、不解包**（`#{overflow=wrap}` ⏎ `x = a + b` 的 `x` 仍是 `?i64`）；
  - `-> return` / 空臂零值；
  - in-bounds 豁免取消，并给出 `for i <- arr { x = i }` 这一惯用替代写法。
  - **下标写入必须显式解包（D9，§12）**：`a[i] = v` 不允许，必须 place-match（多行形式，match 臂以换行分隔）或 `a[i] ?= v`；写入侧同样「用户侧恒 option、内部消除」。**map 例外**：`m['b'] = c` 直接写（put 语义，无越界写，见 §12.2.1）。
- EN 镜像 `docs/i18n/en/.../lang/*.md` 同步（历史上 EN 常落后，需显式跟进）。
- `docs/docs/lang/memory.md`（若有 option/ownership 相关段落）复核。

---

## 11. 实施状态复核（2026-10-13）

> 本节为代码实测结论，覆盖 M0–M8 与 D1–D8。原 §1–§10 为设计稿，部分已偏离实际实现（本节纠正）。

### 11.1 里程碑落地

| 阶段 | 状态 | 证据 |
| --- | --- | --- |
| M0 测量 | ✅ | §7.1 探针 + §11.2 实测计数 |
| M1 parser 语义 | ✅ | `parser/lowering.go:493 inferOptionArith`；`maybeIndexOutAssign`/`maybeCaptureOptionAssign` 保留 `?T` |
| M1b in-bounds 口径 | ✅ 修订 | D7 最终定案两层分离（§8.1(a)）：用户侧恒 option、内部消除保留 bounds.go |
| M2 checker 诊断 | ✅ | `optunuse`(新 ERROR) + `rngidx`(HINT) + 严重度下调，均在 `checker.go`/`lint.go` |
| M3 语法 | ✅ | `-> return` 早退臂、空 `->` 臂零值、fmt 打印（提交 c721fe6c / 853ef9ca） |
| M4 str/txt→?char | ✅ | `parser/type.go:230-247` containerElemType 对 str/txt 返回 char；迁移 src/std 11 + tests 34 |
| M5 `--fix=unwrap` | ✅ | `cmd/no/unwrap_fix.go` |
| M6 std 迁移 | ✅ | §11.2：0 error / 59 warn / 328 hint |
| M7 tests 迁移 | ✅ | §11.2：0 error / 165 warn / 202 hint |
| M8 收尾 / §10 文档 | ⚠️ 部分 | 用户文档 `docs/docs/lang/syntax.md` 已同步统一规则；本设计文档长期停留「待实施」草稿，§11 为补录 |

### 11.2 全目录迁移验证（2026-10-13，`bin/no` v0.4.7-dirty 重建后实测）
- 设计预期：所有含 nolang 源码的目录 `no vet <dir>` ERROR=0（允许 HINT/WARN）。
- 历史计数（§2.2）：std 已标注 `#{overflow}` 3557 + `#{index-out}` 1007 = 4564 站点需补消费；D1-b 额外 11 处 str 索引。
- **实测结果（均 exit 0）：**

  | 目录 | error | warning | hint | 说明 |
  | --- | --- | --- | --- | --- |
  | `src/std` | 0 | 59 | 328 | 59 warning 全为 `arm-should`（D4 空 `->` 兜底臂「可能被执行」）；328 hint = `6kryrbsq`×143 + `rngidx`×103 + `idxhndld`×78 + `tcpoxtfd`×4 |
  | `tests` | 0 | 165 | 202 | warning 含 `STR_INDEX_COMPLEXITY`（M4 str/txt→?char 后新 lint：循环内 `s[i]` 为 O(n²)）与 `arm-should` |
  | `test` | 0 | 5 | 785 | 5 warning = 2 `nolang-overflow-ineffective` + 3 `arm-should`；785 hint 中 450 为 `tcpoxtfd`（类型注解可省略），余为 `idxhndld`/`rngidx` 等 |
  | `bench` | 0 | 0 | 1 | 仅 1 处 `sink` 未使用 hint |
  | `example` | 0 | 6 | 6 | 6 warning = 4 `STR_INDEX_COMPLEXITY`（M4 str→?char 后新 lint：循环内 `s[i]` O(n²)）+ 2 `nolang-overflow-ineffective`（注解对应陈述无整数运算，建议删）；6 hint 为 `idxhndld`/`nolang-deprecated-call` |

- 结论：**全部 5 个目录迁移完成，无阻塞错误（0 ERROR）**。剩余 warning/hint 均为新诊断（D4 空臂、`arm-should`、M4 str 索引复杂度、类型注解省略建议、溢出注解无效提示）的风格/健壮性建议，非正确性阻断；与 §2.2「0 error / 0 warning / 145 hint」基线的差异来自本次新增诊断类别，属预期。

### 11.3 与文档设计的背离（务必知悉）
1. **D7 最终定案为两层分离（2026-10-15 修订）**：原稿「取消」与中途实现「保留用户侧豁免」（D7-R1）均被纠正。用户侧**一律 option、必须解包**（in-bounds 读取照常产生 `?T`，`optunuse`/`idxhndld` 照常生效）；编译器**内部**在可证明安全时消除 option 包装/解包（codegen/MIR 优化，用户不可见）。`bounds.go` 保留但只服务内部消除与诊断降噪，不再影响用户侧类型。详见 §8.1(a)。
2. **D1-b 已落地但原稿标「待定」**：§8.1(b) 仍写「先测量再分期」，代码已与主体同期做（阈值 <50）。
3. **文档状态头长期错误**：文件头 `状态：待实施` 与实际「已基本实施」不符，本次补录 §11 纠正。

### 11.4 后续
- `no vet src/std` / `no vet tests` / `no vet test` / `no vet bench` / `no vet example` 已于 2026-10-13 实测回填 §11.2（5 个目录均 0 error）。
- 本设计文档状态头与 §8.1(a)(b) 已加「状态」注记，避免误导后续读者。

### 11.5 2026-10-14 复核：D1 收紧后的重新迁移（`fbd38fb4` / tag `v0.4.9`）

**背景**：提交 `3837fcdd`（2026-10-14 17:28）「fix(type-inference): enforce strict option arithmetic type rules」把
「**显式 plain 型别 + 算术**」由「压平」改成**硬错** `15w45dqk`（`cannot assign ?i64 value to i64 variable`）。用户同日定案：

> `k = i + 1 #{overflow=wrap}` 必须是 option；`k i64 = i + 1 #{overflow=wrap}` 是**错的**。

这使 §11.2 的「0 error」失效：**HEAD（`fbd38fb4`）的 `no vet src/std` 回退到 44 error**
（`uuid.no` / `number.no` / `yaml.no` / `net/tls.no` / … 里用显式 plain 型别压平算术的站点全部报错）。

**编译器侧修复（已在 HEAD）**：`parser/stmt.go parseLetStatement` 增 `*Identifier` 型别传播分支
（`x = y` 时把 y 的已知有号整型传给 x，仅当 x 尚无型别），使 `x-opt = pos + N` 这类链式推断不再退化成 plain；
`parser/astdiskcache.go ASTVersion` bump 到 `2026-10-14.1`（磁盘 AST 缓存键 = 内容 + ASTVersion + sigSalt，
**不含编译器二进制** ⇒ 改推断逻辑必须 bump 版本号，否则读到过期缓存）。

**语料侧重新迁移（本次）** —— 修法统一为**陈述式 match（两段式解包）**，保留 `#{overflow=wrap}`（回绕语义不变）：

```no
#{overflow=wrap}
z-opt = a + b
z = 0
z = z-opt: {
    ok -> it

    -> 0
}
```

三条**实测**边界（迁移时必须遵守）：
1. **窄型别 i8/i16/i32**：算术恒把结果拓宽成 `?i64`，`ok -> it` 拿到的是 i64，赋回窄型别报
   narrowing（`cannot assign i64 value to i8 variable`）⇒ 改用「先声明窄型别 plain + 注解式重绑」：
   `z i8 = 0` ⏎ `#{overflow=wrap}` ⏎ `z = a + b`。
2. **同行内联 `z = z-opt: { ok -> it` ⏎ `-> 0 }` 会坏**：整段被推成 `err | nil` 而非 `T`，下游当引数用时报
   `6fgg3htw` / `stdargtyp`（`expected 'i64', got 'err | nil'`）。**一律用多行陈述式 match。**
3. **全域**重绑加 `#{overflow=wrap}` **不会**折回 plain（局部会）⇒ `net/ws.no` 的 `RAND-COUNTER` 需
   `+ 0` 落回一般 `?i64` 算术再解包。

**实测（2026-10-14，`bin/no` @ `fbd38fb4`，`NOLANG_AST_CACHE_OFF=1`）**：

| 目录 | error | warning | hint |
| --- | --- | --- | --- |
| `src/std` | **0** | 59（全 `arm-should`） | 389 |

- **无 warning 回退**：59 与 §11.2 的 59 持平（此前一度出现的 1247 warning 是上述第 2 条内联写法造出的假象，已消除）。
- `std-ast.bin` 已随本次 std 改动重烤（`go run ./checker/genstdsig`）；`stdsig_gen.go` 未变（无签名改动）。
- `go test ./checker/ ./parser/ ./mir/ ./fmt/ ./lexer/` 全绿；`hir TestKindCoverageAcrossBothCorpora`
  为**既有**失败（`[type-arm type-match]`），与本次改动无关。
- `notools` 侧（`~/IdeaProjects/notools`）沿用同一修法，见其 `docs/design/option-unified.md`。

---

## 12. 下标写入必须显式解包（D9，2026-10-15 定案）

> 决策来源（用户定案原话，两轮综合）：「`a[1] = 2` 这样的应该报错，错误提示正确写法
> `a[1]: { ok -> it = 2; -> _ }`；另一种写法 `a[1] ?= 2`（也就是错误上抛，在返回值是 option
> 情况下）也要在报错信息中加上。对于明确推断没有越界的，内部消除，会直接赋值，没有开销，
> 但对用户来说必须使用解包语法，所有 `.no` 都要处理。」

### 12.1 决策

| # | 决策 | 结论 |
|---|---|---|
| D9 | 下标写入（index store） | **必须显式解包**。`a[i] = v`（赋值目标为 IndexExpression）为 **ERROR**（新 trace `idxwrite`），报错信息给出两种正确写法；用户层无豁免（D7 两层分离延伸到写入侧）。**map（`[K]V`）不需要解包**——`m['b'] = c` 直接写即可（put 语义，见 §12.2.1）；全仓 `.no` 迁移完成后才启用 ERROR。 |

### 12.2 rationale：为什么「option 赋值不合理」（现状实测，2026-10-15）

读侧与写侧今天**不对称**，而写侧是裸的：

| 侧 | 写法 | 今天的行为 | 实测锚点 |
|---|---|---|---|
| 读 | `x = a[i]` | 恒为 `?elem`（越界 → nil），必须 `?=` / match / `_ =` 解包（D6/D7） | `parser/type.go:233 containerElemType` |
| 写 | `a[i] = v` | `emitIndexStore` = GEP + store，**无边界检查**；常量越界仅编译期拦（`checkConstIndexBounds`），运行期越界 = raw OOB write | `mir/codegen.go:8930 emitIndexStore`；`build/transpiler_validate.go:1051` |

「索引读取返回 option（越界为 nil），直接写入等于把越界变成未检查的越界写」——这与语言「无 GC、
内存安全」的目标直接冲突，且逼迫用户读侧解包、写侧裸奔，规则不统一。D9 把写侧拉到与读侧同一
纪律：**要么显式处理越界臂，要么上抛**。

另两项实测事实（直接影响实现）：

1. `a[i] ?= v` 的 parser 支持已存在（`parser/expr.go:632-638` 构造
   `UnwrapAssignStatement{Target: IndexExpression}`，结构见 `parser/ast.go:673-679`），但
   `lowerUnwrapAssign`（`parser/lowering.go:3097`）把 `Value` 当 option 降糖
   （`__unwrap_N = Value`）——对读取目标 `v ?= arr[i]` 正确，对**写入目标** `a[i] ?= 2`
   是错的，需修（ok 臂 `target = it` 的既有结构 `lowering.go:3360` 可复用）。
2. place-match 的**读侧**形态已存在（安全索引 match 主体 `parts[i]: { ok -> ... }`，
   `checker/stdast_test.go:112-117`；臂文法 `ok -> body` / `-> body` 通配臂，
   `parser/match.go:96-145`）。D9 把 statement 语境的多行 place-match（`a[i]: { ok -> it = v / -> _ }`）
   定为**写入**形态。

### 12.2.1 为什么 map 不需要解包（`m['b'] = c` 直接写）

D9 的立论是「读侧越界返回 nil，写侧却裸奔」——这**只在「下标可能越界」时成立**。map 的
下标不是位置而是**键**：

- 读 `m[k]` 的 `nil` 表示**键不存在**（不是越界）；
- 写 `m[k] = v` 是 **put / insert**：缺键插入、有键覆盖，**任何键都恒有定义**，不触碰任何
  越界内存。

所以 map 上没有「越界写」这回事，也就没有可解包的东西——硬套解包只会把「插入新键」这个
**正常且唯一的目的**掰成错误分支（`m[k] ?= v` 在缺键时直接上抛，等于禁止插入）。结论：
**map 完全在 D9 之外，`a['b'] = c` 直接写即可，不需要 place-match、不需要 `?=`、也不需要
退化成 `.put('b', c)`。** 读侧同理保持 `.get(k)` / `m[k]` 的 `?V` 口径（缺键 → nil），那是
读的事，与写无关。

**`m[k] ?= v` 是硬错误**（2026-10-28 定案，`parser/lowering.go:lowerUnwrapAssign`）。不只是
「不必要」，而是**降糖出来就是错的**：`?=` 的 ok 臂是「读出 `a[i]`，再写回元素**位置**」，
而 map 读出的 `?V` 只是 `get` 的 out-param 副本，写回那个副本不回到 map；更糟的是
`containerElemType("[str]i64")` 把 map 当数组，于是这条路径会命中 `isSafeIndexBase` 分支，
降糖出的控制流让**同一张 map 在多条路径上各 drop 一次**（三重 free）。实测后果：
pristine HEAD 是编译期 `lencap struct: len/cap unsupported on struct hashmap-str-i64`；
MIR 补上 map 下标降糖后变成**编译成功、运行期 SIGBUS**。故必须拦在 `isSafeIndexBase`
之前并给出「直接写 `m[k] = v`」的指引。place-match（`m[k]: { ok -> it = v }`）不受影响——
它的 `it = v` 走的是写侧 dispatch，落成 put，实测正确。

⚠️ **验证纪律（2026-11-08 更新：已不必清缓存）**：AST 缓存是**内容寻址**的
（`~/.cache/nolang/ast`），键 = `sha256(ASTVersion ‖ 解析期 salt ‖ 源文件内容)`
（`parser/astdiskcache.go:403-419`），而 salt 里折入了 `checker.StdSigKey`
（`build/transpiler_entry.go:105-114`）—— 即 `src/hash.noml` 所列全部源文件
（标准库 + 编译器自身）的内容签名。**只要 `no` 是用 `make` 重建的，改编译器就会换一把新键，
旧 AST 条目自然 miss，跨编译器版本做 A/B 天然隔离**：不必清缓存，通常也不必
`NOLANG_AST_CACHE_OFF=1`（后者只留给手搓二进制的场景：`src/hash.noml` 已覆盖解析链上的全部包，
`package/`、`lsp/`、`fmt/`、`cmd/`、`tools/` 都不改变 `ParseProgram` 的输出，与这份缓存无关）。
若解析期输出形状真的变了，仍建议 bump `parser.ASTVersion`（键会跟着变，属双保险）。

### 12.3 语义规格：两种正确写法

**(1) place-match（自行处理越界臂）**

```no
a[1]: {
    ok -> it = 2; it = 元素位置（可读可写）：it = 2 是写入，it = it + 1 亦可

    -> _; 越界臂：行为由用户自定
}
```

- 求值 `a[i]` 为 option-place；ok 臂 `it` 绑定**元素位置**（不是值副本）——读 = load，
  `it = v` = store through place。实现复用 MIR 既有 lvalue/view 机制（`lvalueAddrOf`
  投影链地址计算，`mir/codegen.go:8982` 一带）。
- 通配臂（nil / 越界）行为由用户自定：`-> _` 显式丢弃 / 空臂 `->`（D4 默认零值语义）/
  `-> { log('oob'); return }` 等。
- 与 §11.5 迁移惯用法同构：**多行陈述式 match**。同行内联（`z = z-opt: { ok -> it` ⏎
  `-> 0 }`）实测会坏（§11.5 边界 2：整段被推成 `err | nil`），codemod 与文档范例一律多行。

**(2) 错误上抛 `?=`（要求所在函数有 option 结果参数）**

```no
f = (i i64) (res ?i64) {
    a = [1, 2, 3]
    a[i] ?= 2; ok → 写入；越界 → res = <option>; return
    res = nil
}
```

- 降糖（修正 `lowerUnwrapAssign`）：`__o_N = a[i]`（option 读）→ match；ok 臂 `a[i] = v`；
  nil/err 臂 `result = __o_N; return`。
- 所在函数**没有** option 结果参数 → 报错并引导 place-match（与
  `parser/compound_assign_test.go:121` 既定口径一致：那是 ERROR 而非 WARNING——`?=` 在
  那种函数里不合法，编译器也不能猜用户想要什么）。

### 12.4 范围界定

| 形态 | 处置 |
|---|---|
| `a[i] = v`（单赋值，基底 = 直接变数 arr/slice/vec/str/txt） | **ERROR `idxwrite`** |
| `x, a[i] = f()`（多赋值目标，`parser/stmt.go:776-835`） | **ERROR `idxwrite`** |
| `a[i] += v`（复合赋值） | 维持 parse error（`parser/stmt.go:858-869`，复合赋值只支持 IDENT LHS）；文案补两种正确写法 |
| map `[K]V`（`MapType`） | **不需要解包，直接写 `m['b'] = c`**（put/insert 语义，缺键即插入、有键即覆盖，恒有定义、无越界写；见 §12.2.1）。实现侧 `idxwrite` 必须放行 map 基底；型别判定**必须先判 `MapType`**——`containerElemType("[str]i64")` 会把 map 型别字串误判为数组（返回 `"i64"`），不先排除就会把合法的 map 下标写误报成 `idxwrite`（`checker/checker.go:6190` 已如此）。MIR 降糖为 `put`/`get` 已实现（见 §12.8 末条） |
| `self.keys[i] = v`（struct-field 基底，str-map.no 等大量存在） | **wave 1 豁免**：其读侧走 legacy 非 option 路径（`isSafeIndexBase` 明确排除 DotExpression 基底，`parser/type.go:313-321`；`lowerUnwrapAssign:3197` 对 `receiver.field[i]` 直接报错）。待 field-base 索引统一后二期 |

### 12.5 零开销：D7 两层分离延伸到写入（已实现并验证，2026-10-16）

- **用户侧**：无豁免。即使 `a[1]` 常量界内，也必须写解包语法（与 D7 读侧口径完全一致）。
- **语言内部（零开销消除机制，已落地）**：写侧被**读侧支配**——place-match `a[i]: { ok -> … }`
  的下标读 `a[i]` 在 HIR→MIR 经 `lowerSafeIndex`（`src/mir/hir2mir.go:3908`）降级为 `?elem`；
  只要该读可证界内，即跳过运行时界检查，**写侧自然同步零开销**（ok 臂仅在「读已证界内」
  时进入，故 `it = v` 决不会越界写）。

  判据运输链（in-bounds 信息从 AST 一路传到 MIR）：

  1. `src/parser/bounds.go` `mark` 对可证界内的**读**下标置 `IndexExpression.InBounds = true`
     （`src/parser/ast.go`，新增字段；写目标本身不标——`markWriteTargetExpr` 显式不标，写由
     读支配推导）。判据：定长数组 + 字面量下标；for-range 循环变量 + 字面量区间（`markFor`）；
     `with-len(K)` 固定长切片。⚠️ **place-match 的被匹配下标 `a[1]: { … }` 必须纳入标记**——
     `mark`/`markExpr` 现递归 `*SurfaceMatch.Matched` 与 `*IfExpression.MatchedExpr`，否则
     下标写入永远拿不到 `InBounds`、零开销消除形同虚设（这是 P3 落地时补的关键缺口）。
  2. `src/parser/tohir.go` `case *IndexExpression` 把 `e.InBounds` 复制到 `hir.Node.Flags`
     的 `hir.FlagInBounds` 位（`src/hir/hir.go`，位 `1<<22`，不扩结构体——`hir.Node` 是刻意
     指针自由的 48 字节结构体，由 `TestNodeIsPointerFree` 断言）。
  3. `src/mir/hir2mir.go` `KIndex` case 调 `lowerSafeIndex(..., l.pkg.Node(id).Has(hir.FlagInBounds))`：
     - `inBounds=true` 快路径：跳过 `OpLen`/`OpGe`/`OpLt`/`OpAnd`/`OpCondBr` 与 `idx.ok`/
       `idx.none`/`idx.merge` 三块，直接 `OpIndex` + `OptionWrap` 写入 `?elem` 槽。
       **用户侧 `?elem` 型别不变**（D7/D9 定案：内部消除不改用户可见类型）。
     - `inBounds=false`：原慢路径（界比较 + 三块 + nil 分支），成本 = 一次边界检查 + 分支。

- 验证（IR 级断言，已落地）：`src/mir/d9_write_bce_test.go` 四个用例——
  ① const 下标写（a[1]）MIR 无 `idx.ok`/`idx.none`/`idx.merge` 块、无 `OpLen`/`OpLt`/`OpGe`；
  ② for-range 归纳变量写（a[i]，i∈[0,3)）同上（回圈自身的 `i<3` 用 `OpLt`，不影响断言）；
  ③ 非可证下标写（a[i]，i 为函式参数）控制组——断言**仍含**上述块与 `OpLen`/`OpLt`，
  证明消除是「可证界内才触发」而非「永不发射」；④ parser 单测断言 `IndexExpression.InBounds`
  （const 下标 true / 非可证下标 false）。端到端 `bin/no run` 实测：const + for-range 写入
  产出的 LLVM IR 不含任何 `idx.ok`/`idx.none`/`idx.merge` 基本块，且执行结果正确。

### 12.6 错误文案定稿（`idxwrite`，ERROR 级，`no vet` 同步）

```
不能通过下标直接赋值 'a[1] = 2'：索引读取返回 option（越界为 nil），直接写入等于把越界变成未检查的越界写。正确写法（二选一）：
  1) place-match：ok 臂的 it 是元素位置，可读可写
     a[1]: {
         ok -> it = 2
         -> _
     }
  2) 错误上抛（要求所在函数有 option 结果参数）：a[1] ?= 2
```

实现要点：checker 新增 `ValidateIndexWrite`（仿 `ValidateUnhandledIndex` 架构：
walkStmt/walkExpr + report + seen 去重 + canonPath 归属，`checker/checker.go:4868-4924`）；
**必须跳过合成节点**（`IsSynthetic`）——`?=` / match 降糖内部就产生 `a[i] = it`，不能误伤
（`parser/verify_test.go:154` 有先例）。

### 12.7 迁移与启用顺序

1. 编译器侧落地：两种写法可编译可运行；`idxwrite` 可报；写侧 BCE。
2. codemod：`BASE[IDX] = VALUE` → 多行陈述式 place-match（python 精确替换、先断言命中计数、
   保留缩进与行尾注释、不碰 `#{...}` 注解行与注释行、struct-field 基底站点跳过、**map 基底
   站点跳过**——`m['b'] = c` 本来就合法，改它等于把 put 拆成 match，纯属倒退）。
   review 清单：① 依赖「常量越界 = 编译错误」的测试（tests/oob-slice-assign.no 等）改为显式
   越界臂行为；② 所在函数有 option 结果参数的热点站人工改 `?=`；③ str/txt 字节写
   （str.no 大量 `val[i] = .byte(i)`）确认 growth guard 行为不变；④ 多赋值目标形态专门设计。
3. 验证门：`make gen no` 重编 → `no vet src/std` 0 error → `no test test-std/src/` 47/47 →
   `tests/mem-safety/` 全绿 → 三后端冒烟 → `make test` 基线（build 4 + checker 2 + fmt 1
   为既有失败，新增即回归）。
4. 打开 `idxwrite` ERROR，全仓 vet/build 清零后收尾。

规模实测（2026-10-15）：约 **330 个 `.no` 文件**命中 `X[...] = v` 模式（含注释误报），主体
`src/std`（str.no 87、tls.no 294、x25519 282、hpack 163、argon2 96…）、`tests/`、
`test-std/src/`、`compiler/`、`example/`、`bench/`。

### 12.8 开放问题

- `-> _` 与空臂 `->` 的规范写法以探针定稿（全仓 `.no` 现有 0 处 `-> _` 用法，属新形式；
  bare `_` 作臂体若不过 checker，规范写法定空臂 `->` 并在文档注明）。
- 多赋值目标 codemod 形态（`x, a[i] = f()` 整体包 match 还是逐目标）。
- ~~map 下标读写 codegen 未实现~~ **已实现（2026-10-28）**：MIR 的 `hir2mir.go` 在
  `KIndex` 读/写分派处先判 map 基底（`mapIndexTypes`），分别降糖为
  `hashmap-<K>-<V>.get(m, k, &out)`（→ `?V`）与 `.put(m, k, v, &is-new)`（is-new 丢弃），
  单赋值与多赋值目标（`x, m[k] = f()`）两条写路径都覆盖。此前 `m['b'] = c` 落到
  `emitIndexStore` 的数组 GEP（str 键当 i64 下标 → 非法 IR），`m['a']` 读侧在 MIR 直接
  失败（`index dst slot (dst=N type=void)`）——而 `no vet` 全绿，属 vet-green / build-red。
  两个实现要点已写进代码注释，勿回退：
  ① 值上携带的型别可能是**源级** `[str]i64`（声明过的局部）或**特化结构体名**
  `hashmap-str-i64`（map 字面量，`lowerMapLit` 用 hmName 建 `OpStructLit`），两者都要认，
  只判 `KindMap` 会漏掉字面量；
  ② 读侧 `?V` 的 V 取自**被调函数自己的结果参数**（`resultTypesOfCallee`），因为模板里的
  `v` 只在特化签名上被替换过，从结构体名反推 `[]str`→`slice_str` 是不可逆的。
  门禁：`mir/d9_map_index_test.go`（缺席断言 + 数组正向对照）、`test-std/src/map-index.no`
  （端到端：插入/覆写/读回/缺席/多赋值目标）。
  遗留（与 D9 无关的既有缺口，已在基线复现）：map 作为**返回值**（`r = { ... }` 于
  `?[K]V` 结果）与嵌套 map `[str][str]i64` 仍不可用。
  **结构体字段里的 map 另有更上游的既有缺陷**（本次实测，与下标降糖无关）：
  ① 字段里的 map **根本没被填充**——`s store = { counts: { 'a': 7 } }` 之后
  `m [str]i64 = s.counts` 的 `m.len()` 为 `0`（字段位置的 map 字面量没走 init+put）；
  ② 字段 map 的方法调用早已失败——`s.counts.put('a', 1)` 报
  `EmitLLVM: unknown callee s.counts.put`，`s.counts.len()` 报 `builtin str-len:
  missing receiver`。因为①，`s.counts[k]` 的读/写都是**静默无效**（读到 nil、写不进
  去），但这不是下标降糖引入的：`mapIndexTypes` 对字段访问降下来的值返回 `false`
  （其类型不是 map），所以字段基底**根本不进 map 分支**，本次改动对它零影响
  （实测打点确认该分派函数在字段基底上从未被调用）。修它需要先让字段访问产出
  map 类型/lvalue 地址，属独立课题。
- LSP「插入解包」quickfix（仿现有 `#{index-out = 0}` quickfix，`lsp/server.go:903`）不在
  本决策范围，后续另开。

## 13. `==` / `!=` 的语义（2026-10-21 定案）

### 13.1 两种含义，必须分开

同一个 `a == b` 形状在 MIR 里承载两种完全不同的语义：

| 形态 | 语义 | 比较的部分 |
|---|---|---|
| `o == nil` / `o == err` / `o == ok`，以及**每一个 match 臂**（`o: { ok -> ... }` 降糖成 `o == ok`） | **变体测试**（discriminant test） | 只比 tag |
| 两个 `?T` 值互相比较（`a == b`，`a`、`b` 都是 option） | **值比较** | tag **且** payload |

第二种此前也走第一种路径，于是 `==` 退化成「两边 tag 相同吗」：`ok(1) == ok(2)` 为
**true**、`ok(1) != ok(2)` 为 false、`err('a') == err('b')` 为 true。payload 从未被读过。

### 13.2 判据：bare 变体关键字

两者在 MIR 里是同一条 `OpEq`，唯一可靠的区分点是**右操作数是不是 bare 变体关键字**：
bare `ok` / `err` / `nil` / `some` 是**模式**，payload 是零常量（`nil` 干脆没有 payload）；
`ok(1)` / `err('msg')` 是**构造真实值**，payload 是真载荷。

因此：`lowerer.bareVariant` 记录 bare 关键字产生的 ValueID，KInfix 在两边任一是它时给比较
指令打上 `Inst.TagOnly`；`emitCmp` 的 `aOpt && bOpt` 分支据此分流。

⚠️ 若不做这个区分而直接给所有 option 比较加 payload，**std 里每一个 `?T` match 都会静默
失效**：臂侧 payload 是 0，被比较的真实 payload 是 1，臂永不命中。反向同理：只比 tag 就是
本文档描述的原始缺陷。两个方向都由 `src/mir/option_eq_test.go` 钉住（含非空洞性验证）。

### 13.3 可结构比较的载荷

| payload LLVM 类型 | 相等性 |
|---|---|
| `i1` / `i8` / `i16` / `i32` / `i64` | `icmp eq` |
| `double` | `fcmp oeq` |
| `%str-long` | `@str_eq`（长度 + 字节） |
| `%txt` | `@txt_eq`（inline memcmp） |

其余（`%vec` 切片、struct、定长数组、装箱载荷）**回退为只比 tag**：它们没有元素级相等性，
按字节 memcmp 比的是堆指针，不是 `==` 在源码里的意思。回退是有意的、有注释的，不是遗漏。

`nil` 无需额外守卫：`optStoreTag` 会把 payload 清零，两个 nil 的 payload 天然相等。

### 13.4 实测影响（`tests/` 481 档，同一棵树 control vs 修复后）

唯一行为变化是 `tests/str-test.no`，且**每一处差异都是修复**——修复后的输出与测试文件自己
写的 `expect:` 注释逐条吻合，control 不吻合：

| 站点 | `expect:` | 修复前 | 修复后 |
|---|---|---|---|
| `str.index('world')` / `('xyz')` | 6 / -1 | 0 / 0 | 6 / -1 |
| `str.contains('xyz')` | 0 | 1 | 0 |
| `str.rindex('xyz')` | -1 | 0 | -1 |
| `str.rindex-from('l',3/2/4)` | 3 / 3 / -1 | 4 / 4 / 4 | 3 / 3 / -1 |
| `str.replace-n('-','_',1)` | `a_b-c` | `_----` | `a_b-c` |
| `str.replace-n('-','_',9)` | `a_b_c` | `_____` | `a_b_c` |
| `str.split-n('-',1)` | 2 → `a`, `b-c` | 垃圾 | 正确 |

即：tag-only 比较此前在静默破坏 std 的字符串查找/替换族。

### 13.5 已知遗留

- `?T` 的 payload 为标量而错误信息是 `str` 时（`e ?i64 = err('a')`），消息经
  `optStoreRawBytes` 类型双关进标量槽，读回来的是 `%str-long` 的**首字段（len）**，不是消息
  本身。于是 `err('a') == err('b')` 仍为 true（两者 len 都是 1）。这是 `?非str` 承载 err
  消息这一既有设计的性质，与本次比较语义无关（修复前后一致）。

---

## 14. D12 规格：`?=` 按左值型别容量分流（2026-11-07 定案）

> ⚠️ **状态：仅规格，代码未实施。** 本节只钉设计口径，不改任何当前行为。
> 默认 `?=`（`v ?= expr`，无型别标注）**维持现状：`nil` 与 `err` 都上抛**。
> 曾短暂落地的「`?=` 只上抛 `err`」改动已全数撤回（未使用 `git checkout` / `reset` / `restore`），
> 重编 `bin/no` 后实测行为已复原。本节沿用 D 编号，但不表示已实施。

### 14.1 触发问题（实测，2026-11-07）

以 `b [4]?i64 = [1, nil, 3, nil]` 为例，当前 `bin/no` 实测：

| 探针 | 结果 |
|---|---|
| `v ?= b[0]`（元素为 1） | 后续陈述执行，得到 `ok` |
| `v ?= b[1]`（空槽 `nil`） | **后续陈述不执行**，函式返回 `nil` |
| `v ?= b[9]`（越界） | 后续陈述不执行，函式返回 `err` |

源码依据：`src/parser/lowering.go` 的 `lowerUnwrapAssign`（三处 `nil` / `err` 臂）、
`lowerUnwrapAssignToIndex`、`makePropagateGuard`，以及 `src/parser/block_match.go` 的
`halt` 旗标（其注释明写「`?=` 的 `nil` 传播会把 subject 写成 `nil`」）。
`nil` 臂共 **5 个生成点**，只改其中一处会造成「函式层级与块 match 行为分叉」。

### 14.2 定案规则

`?=` 不是「错误上抛」开关，而是**依左值能盛哪些 option 变体来决定去留**：

1. **左值无型别标注时，`v` 预设就是 `ok` 的 payload 容器**（只能盛 `ok(v)`）。
   `nil` 与 `err` 都盛不下 ⇒ **都上抛**（写 `?T` 结果参数 + 提前 `return`；块 match 下
   由最近的块 match 捕捉、主体停住）。此为**现状，保持不变** —— `src/std` 与既有测试不受影响。
2. **左值显式标注为 plain `T`：`v T ?= expr`** —— 同 1，`nil` / `err` 都上抛。
3. **左值显式标注为 `?T`：`v ?T ?= expr`** —— 三态都盛得下 ⇒ `ok` / `nil` / `err`
   **都不上抛**，整个 option 值（含 tag）落进 `v`，流程继续。
4. **只想收 `ok | nil` 二态**：自定 `mayok = ok | nil`，写成 `v mayok ?= expr`；
   此时 `err` 盛不下 ⇒ 上抛，`nil` 落进 `v`。**不再用 `?T` 表达「可能是 ok 或 nil」**。

判定原则一句话：**左值能盛下的变体落进左值，盛不下的变体上抛**。
`?=` 是否仍受 D10 约束（函式有 `?T` 结果参数，或位于陈述层级块 match 主体内）——
即便所有变体都被左值收下、实际不会上抛，该约束是否保留属实施期待定项（见 14.5）。

### 14.3 语义矩阵

| 左值型别 | RHS `ok(v)` | RHS `nil` | RHS `err(e)` |
|---|---|---|---|
| 未标注（预设 = `ok` 容器） | `v = payload` | 上抛 | 上抛 |
| `v T ?= ...` | `v = payload` | 上抛 | 上抛 |
| `v ?T ?= ...` | `v = ok(v)` | `v = nil`，继续 | `v = err(e)`，继续 |
| `v mayok ?= ...`（`mayok = ok \| nil`） | `v = ok(v)` | `v = nil`，继续 | 上抛 |
| 写入侧 `a[i] ?= x` | 依目标位置的型别容量套用同上规则 | | |

> `[]?i64` 一类容器的空槽是「值确实为 `nil`」，不是「值不存在」：这正是 3 / 4 要保留
> `nil` 的动机。D11 之后「越界」已是 `err`，不要再把它算进 `nil` 的语义。

### 14.4 当前语法缺口（实测，均编不过）

| 写法 | `bin/no` 报错 |
|---|---|
| `mayok = ok \| nil` | `expected type after '\|'` [cvl8rf8s] —— `ok` / `nil` 目前不能当型别名成员 |
| `v i64 ?= a[0]` | `expected assignment operator, got IDENT` [yh8904fm] |
| `v ?i64 ?= a[1]` | `expected assignment operator, got IDENT` [yh8904fm] |

`UnwrapAssignStatement`（`src/parser/ast.go:632`）**没有型别栏位**；
`parseUnwrapAssignStatement`（`src/parser/stmt.go:1055`）与分派点 `stmt.go:142`
只认 `IDENT` 紧跟 `QUESTION_ASSIGN`。⇒ 14.2 的 2 / 3 / 4 全属**语言扩展**，
不是改某个语义开关就能达成。

### 14.5 影响面与分阶段实施（未开工）

| 阶段 | 内容 | 主要触点 |
|---|---|---|
| A | `?=` 左值型别标注语法 | `UnwrapAssignStatement` 新增 `DeclaredType Type`；`stmt.go:142 / 1055` 解析 `IDENT Type ?=`、`IDENT ?Type ?=`（注意 `?T` 与 `?=` 的词法歧义）；`gob_register.go` / `dump` / `fmt/stmt.go` / `lsp/walker.go` / `checker` 同步加 case；AST 结构变动须 bump `parser.ASTVersion`（AST 缓存键随 `ASTVersion` + `StdSigKey` 自动失效，无需手动清缓存） |
| B | 按左值容量分流 | `lowerUnwrapAssign` 三处 `nil` / `err` 臂、`lowerUnwrapAssignToIndex`、`makePropagateGuard` 共 5 个生成点；`?T` / `mayok` 左值改走 `IsPropagation` 整包浅拷（现有机制，见 `ast.go:712`），**预设路径一行不动**；`block_match.go` 的 `halt` 旗标相应只在「仍会上抛」时置位 |
| C | `ok` / `nil` 作为 union 成员 | `mayok = ok \| nil` 的型别解析与单态化；确认变体作为型别名成员后的 tag 表示与 `match` 穷尽性 |
| D | 缺值改 `err`（见 14.6） | builtin / codegen 的 map `get` 等站点 |
| E | 回归与文档 | 新增「`?T` 左值收下 `nil` / `err`」「`mayok` 上抛 `err`」「预设 `?=` 仍上抛 `nil`」三组断言；`make test` + `no test test-std/src`；同步 `AGENTS.md` / `nolang-syntax/SKILL.md` / `docs/docs/lang/syntax.md` / i18n en |

验收：`make gen no` 通过；`make test` 与 `no test test-std/src` 全绿；`tests/` 语料冒烟；
预设 `?=` 的三态行为与 14.1 表格**逐行一致**（不回归）。

### 14.6 配套规则：值本身可能是 `nil` 的「缺值」改 `err`

map 缺键、EOF / 无帧、数据不足、空容器等「异常 / 缺失」信号一律改用 `err`，
**不用 `nil`**：因为 `nil` 现在可能是合法值（如 `[K]?V` 里值就是 `nil`），
用 `nil` 无法区分「键不存在」与「键存在但值为 `nil`」。
`nil` 保留给「值确实为 `nil`」这一种正常情形。

按语义分类处理，不一刀切：

- 改 `err`：map 缺键、压缩数据不足、连接无帧、stat 失败、越界（D11 已改）。
- 保留 `nil` 并改写控制流：空槽、`[]?T` 元素为 `nil`、「未找到标头」这类查询结果。
- std 唯读盘点：约 16 档 116 处 `?=`；D11 后越界已是 `err`，故多数站点不受影响。
- `=` 就地捕获（`buildCaptureChain`）本来就允许 `nil` 继续，**不在改动范围**。

### 14.7 与既有决策的关系

- **D10（块 match）**：预设 `?=` 的 `nil` / `err` 上抛仍由最近的块 match 捕捉；
  主体走完匹配 `nil`、失败匹配该次变体的既有叙述**继续有效**。
- **D11（索引恒 `?T`、越界 `err`）**：不变；本规格不改变索引结果与写入侧的解包要求。
- **不改的部分**：预设 `?=` 的降糖形态、结果参数自动零值、`=` 就地捕获、
  `optunuse` / `idxhndld` 诊断分级、`src/std` 现状。

