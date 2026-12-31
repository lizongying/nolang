# Go 实现（`src/`）不合理处记录

> 用途：自举编译器（`compiler/`）对齐 Go 实现（`bin/no`）期间，凡发现 Go 侧的**错误、脆弱设计、
> 口径不一致或实现得不合理的细节**，一律记在此处，**不在对齐改动里顺手改 Go，也不让自举代码迁就
> 错误行为**。每条给：位置、现状、为何不合理、建议优化。供后续专门处理。
>
> 性质：观察记录，不是设计定稿。行号会随 `src/` 改动漂移，以函数名为准。
> 状态标记：`[待处理]` / `[已随并发修]` / `[需用户裁决]`。

---

## A. coalesce（`??` / `?`）展开与型别登记

### A1 `expandCoalesce` 漏搬 `#{overflow=...}` 行注解 `[已随并发修]`

- **位置**：`src/parser/coalesce.go` `collect()` / `expandCoalesce`
- **现状（对齐时快照）**：`#{overflow=wrap}` 挂在外层语句上，管辖右式里所有整数运算；coalesce 把
  `<left>` / `<right>` 拆进合成的 `__co_N = <left>` / `__co_out_N = …` 后，注解没跟到合成 let，
  `r = c + 1 ?? 0` 的左件退成 checked（溢出走兜底 0），与两段式 `v = c + 1; r = v ?? 0`（回绕）不等价。
- **为何不合理**：同一语义写法因「是否被糖展开」而行为不同，且只影响溢出边界，难以察觉。
- **建议**：把 `OverflowMode` 复制到本轮生成的所有 `IsSynthetic` let（已由并发 session 在
  `collect()` 中以 `propagateOverflowModeToCoalesceLets` 修掉，并在 `compiler/src/ps.no` 侧同步）。
- **对齐影响**：自举 `ps-co-emit` 生成合成 let 时须同样复制该模式。

### A2 `parseExpression` 兜底收尾无条件吞 `??` / `?` `[已随并发修]`

- **位置**：`src/parser/expr.go` `parseExpression` 末尾
- **现状**：收尾分支只判当前 token 是 `??` / 非三元 `?` 就解析 coalesce，不看 `precedence`；
  `c + 32 ?? c` 在解析右操作数时被拆成 `c + (32 ?? c)`（左件裸 32 → `c0nlc003`）。
- **为何不合理**：与紧随其后的三元收尾 `precedence <= CONDITIONAL` 闸门不一致。
- **建议**：同样加 `precedence <= CONDITIONAL` 闸门（并发 session 已修）。
- **对齐影响**：自举 parser 的优先级收尾需保持同口径。

### A3 `emit` / `parseLetStatement` 的两套型别登记口径互相打架 `[待处理]`

- **位置**：`src/parser/coalesce.go` `emit()`、`coalesceExprType()`、`coalesceSubjectType()`；
  `src/parser/stmt.go` `parseLetStatement` 的 `case *CoalesceExpression`
- **现状**：
  1. `emit()` 只在 `coalesceSubjectType(Left)` 非空（即 Left 推成 `?T`）时才 `registerType(subj, subjType)`；
     `??` 登记 `StripOptionRaw(subjType)`，`?` 登记 `subjType`。左侧推不出型别时**完全不登记**。
  2. `parseLetStatement` 里另有一套独立推断（`lt` 是 option → base / `?`+…），且**先看
     `funcVarType` 是否已有型别**，有就跳过。
  3. 结果是「解析期（AST dump 可见的 let type）」与「展开后合成语句的变量型别」由两处代码各自决定，
     只有改完 AST 才能发现谁生效；两者条件分支几乎相同却又不完全一致。
- **为何不合理**：同一语义规则维护两份；且 `registerType` 空串直接 return，使 `emit` 中
  `registerType(out, StripOptionRaw(subjType))` 的写法在 subjType 为空时是靠「空串被吞」兜住，
  读者很难判断这是有意还是漏判。
- **建议**：把 coalesce 结果型别抽成一个纯函数，`emit` 与 `parseLetStatement` 共用；`registerType`
  收空串时应显式处理（或调用点先判空）。
- **对齐影响**：自举 `ps-co-emit` 与 `ps-parse-let` 的 Coalesce 分支已按此双口径镜像，后续 Go 若合并
  两套，自举需同步删一份。

### A4 `coalesceExprType` 缺 `DotExpression` 分支，而 `coalesceSignedIntBase` 有 `[待处理]`

- **位置**：`src/parser/coalesce.go` `coalesceExprType` vs `coalesceSignedIntBase`
- **现状**：`x.fld ?? 0`（字段访问直接作 coalesce 左件）在 `coalesceExprType` 走不到 Dot 分支（落空），
  但 `coalesceSignedIntBase` 有 Dot → `astFieldAccessType`。
- **为何不合理**：同族推断函数能力不一致，左件是否加括号决定能否推出型别；自举需逐条镜像不出对称性。
- **建议**：二者共用一个表达式型别推断入口，或补齐 `coalesceExprType` 的 Dot。
- **对齐影响**：自举 `ps-co-expr-ty` 为保持一致，刻意未做 Dot；`ps-co-signed-base` 做了 Dot。

### A5 `coalesceSubjectType` 只认「推得出 `?T`」的左件；索引一律视作 option `[待处理]`

- **位置**：`src/parser/coalesce.go` `coalesceSubjectType`；`src/parser/type.go` `inferIndexElemType`
- **现状**：`Index` 无论容器是否 `[N]X` 固定数组、字面量切片都推成 `?X`，所以 `a[0] ?? 0` 的左件型别
  恒为 option；而对 `[N]X` 定长数组，`isSafeIndexBase` 下静态可证界内时其实不会产生 option。
- **为何不合理**：型别推断「按语法形态一刀切」，与真正的静态语义（能否越界）脱钩；导致 `??` 右侧兜底
  在固定数组上也必须同型，且用户可无意义地写 `arr[0] ?? 0`。
- **建议**：明确索引读取的型别规则（是否恒 option）并以一处实现为准；若保留恒 option，文档化。
- **对齐影响**：自举让 `ps-co-index-base-raw` 一律返回 option，与 Go 同口径。

### A6 map 型别 `[K]V` 与数组型别 `[N]X` 多处混判 `[待处理]`

- **位置**：`src/parser/type.go` `containerElemType`、`indexBaseContainerRaw`、`indexBaseReceiverType`；
  `src/parser/type.go` `returnTypeFromCallExprWithReceiver`（`receiverType` 以 `[` 开头分支）
- **现状**：
  1. `containerElemType` 对 `[...]` 一律返回去掉最外层后的内容：`[K]V` 与 `[N]X` 同一条路径，
     `[i64]str`、`[3]i64` 都能过；而 `isSafeIndexBase` 对 map 也返回 true。
  2. 仅在 `returnTypeFromCallExprWithReceiver` 里用 `strconv.Atoi` 判「K 是否为纯数字」来区分数组/map，
     非数字且非空才改写为 `hashmap-K-Sanitize(V)`。
  3. `strconv.Atoi` 对 `[i64]str` 失败→按 map 处理；对 `[0]i64` 成功→按数组；遇到 `N` 是常量名或
     表达式（`[N]i64` 若 N 为标识符）即误判为 map。
- **为何不合理**：数组长度语法允许常量表达式/标识符时，用「能否 Atoi」区分 map 与数组是纯巧合，
  且同一个 `[K]V` 在 `hashmap-` 改写前后含义完全不同，调用点稍漏一处就出错。
- **建议**：AST 层把 `MapType`（或 `[K]V` 语法标记）与 `ArrayType` 明确分开存放；至少在型别字符串
  编码上给 map 固定前缀而非靠 Atoi 猜。
- **对齐影响**：自举 `ps-co-recv-key` 的 `ps-co-all-digits` 已镜像这个猜测；Go 若改格式，自举须同步。

### A7 `returnTypeFromCallExprWithReceiver` 的每张表都硬性要求 `len(rets)==1` `[待处理]`

- **位置**：`src/parser/type.go` `returnTypeFromCallExprWithReceiver`
- **现状**：`methodSignatures` / `funcSignatures` 查到签名后都要求返回列表长度恰为 1，否则当空。
- **为何不合理**：coalesce 型别推断本来只需「第一个/唯一返回值」，多返回值函数在此退化成推不出，
  报错或漏登记呈现为「静默不确定」而非明确诊断。
- **建议**：多返回值场景下要么明确取下标 0 并注释约定，要么推不出时返回明确的不可推断哨兵。
- **对齐影响**：自举 `ps-sig-ret-raw` 直接用 `ast.type-string` 的单返回结果，实际行为等价，边界需一致。

### A8 三处型别来源混查（`idxLocalTypes` → `FuncVarType` → 全局 `VarTypes`）`[待处理]`

- **位置**：`src/parser/type.go` `indexBaseVarType`；`src/parser/resolver.go` `FuncVarType`；
  `src/parser/lowering.go` `astLocalVarType` / `computeAstLocalVarType`
- **现状**：变量型别分散在 `idxLocalTypes`、`FuncVarType`（含前缀剥离与遮蔽逻辑）、全局 `VarTypes`
  三处，查询顺序各不相同；`astLocalVarType` 每次调用回溯整函数作用域语句，靠 `methodStructStack`
  叠加 key 缓存。
- **为何不合理**：同一标识符的「型别」在不同调用点取到不同答案（如 `indexBaseVarType` 先看
  `idxLocalTypes`，`funcVarType` 先看 `armVarTypes`，`astLocalVarType` 又自己扫语句），
  且正确性依赖缓存 key 的前缀剥离/遮蔽细节；自举若想对齐，必须逐一镜像这些顺序。
- **建议**：引入单一变量型别 Resolver，带作用域栈，所有查询走同一入口；作用域解析结果只算一次。
- **对齐影响**：自举 `ps-var-type` / `ps-var-type-strict` / `ps-var-type-strict-eff` 是这三处的镜像。

### A9 `optionSubjectElemType` 经 `callArithOperandInt` 把非整型调用一律保守拒绝 `[待处理]`

- **位置**：`src/parser/lowering.go` `optionSubjectElemType` / `inferCallArithSubjectElem` / `callArithOperandInt`
- **现状**：`?f() + 1` 这类需判断 `f()` 返回整型方可推 `?i64`；实现中非整型返回（如 `str`、`f64`）
  直接返回空，且代码注释自认「保守」。
- **为何不合理**：推断的「不知道」与「肯定不是整型」混用同一返回值（空串），上层无法区分。
- **建议**：推断函数返回 `(type, ok)` 或显式「非整型」哨兵。
- **对齐影响**：自举 `ps-co-arith-op-int` / `ps-co-subj-elem` 同样以空串表示失败。

### A10 `ps-co-*` 面对的 `receiverOverride` / `Prefix` 等边界在 Go 侧无显式覆盖 `[待处理]`

- **位置**：`src/parser/type.go` `returnTypeFromCallExprWithReceiver`（`receiverOverride` 参数）；
  `src/parser/lowering.go` `inferOptionArithSubjectElem`（`Prefix` 未列分支）
- **现状**：`receiverOverride` 目前的调用方只在特定 receiver 覆盖场景传入，`coalesceExprType`
  调用链并不传；`Prefix`（`!x`、`-x`）不在 `inferOptionArithSubjectElem` 分支内。
- **为何不合理**：同类结构（Prefix vs Infix、有/无 receiverOverride）处理不对称且靠「调用点恰好不触发」
  维持正确，改动调用链即炸。
- **建议**：显式列出不支持情况并给诊断，或补齐对称分支。
- **对齐影响**：自举 `ps-co-call-ret` 未做 receiverOverride，`ps-co-subj-elem` 未做 Prefix，与现状一致。

### A11 `isSafeIndexBase` 对 map 与数组混淆（见 A6）导致索引 option 语义模糊 `[待处理]`

- 合并入 A6 记录，此处仅交叉引用（避免重复条目编号）。
- 备注：`mapIndexBaseType` 单独存在，但 `isSafeIndexBase` 不调用它。

### A12 `astFieldAccessType` 的 `self` 依赖 `methodStructStack`，`astLocalVarType` 缓存 key 也依赖 `[待处理]`

- **位置**：`src/parser/lowering.go` `astFieldAccessType` / `astLocalVarType` / `computeAstLocalVarType`
- **现状**：`astFieldAccessType` 对 `self`/`.` 取 `methodStructStack` 顶；`astLocalVarType` 的缓存 key
  必须把该栈纳入，否则方法间串味；`self` 在非方法上下文为空串。
- **为何不合理**：隐式栈式上下文 + 缓存键手工拼装，正确性靠人记得加 key。
- **建议**：把「当前方法所属 struct」作为显式参数传递，缓存键派生自参数。
- **对齐影响**：自举 `ps-co-field-ty` 对 `self` 用 `ps-var-type(p,'self')`（SHS 方法解析预登记）。

### A13 `astLocalVarType` 对 `let x = y` 链一律回 `""`（不追多层）`[待处理]`

- **位置**：`src/parser/lowering.go` `computeAstLocalVarType`
- **现状**：`let x = call(...)` 能推；`let x = y` 链（y 为其它 let）不回追。
- **为何不合理**：差一跳就推不出型别，coalesce 左件型别因此空掉，只能靠 `??` 右侧兜底猜。
- **建议**：要么沿 let 链解析（带环检测），要么统一从已解析的变量型量表取。
- **对齐影响**：自举 `ps-co-*` 系列以同样口径实现。

### A14 `parseLetStatement` Coalesce 分支的 `existing != ""` 守卫掩盖型别缺失 `[待处理]`

- **位置**：`src/parser/stmt.go` `parseLetStatement` `case *CoalesceExpression`
- **现状**：先查 `funcVarType(p.curFuncName, name)`，已有型别就跳过（保留旧型别不动）；
  否则才按 Left/Right 推。注释说明是为「参数/结果参已声明型别」服务。
- **为何不合理**：无法区分「显式声明过型别」「前一次隐式推断留下的」与「全局表恰好有同名」；
  自举侧需再叠 `IsDeclared` 遮蔽判断（`ps-var-type-strict-eff`）才能近似。
- **建议**：型别表记录来源（explicit / inferred / param / global），守卫只对 explicit/param 生效。
- **对齐影响**：直接对应 33 档 L2 差异中的「重绑不再带 type」现象。

---

## B. 臂体 / 块体形态（`classifyBlockAtCurrent` 与 `parseArmBody`）

### B1 `classifyBlockAtCurrent` 按首 token 直接判 blockMatch，与真解析两套逻辑 `[待处理]`

- **位置**：`src/parser/parser.go` `classifyBlockAtCurrent`；`src/parser/expr.go` 臂体解析
  （`IsBlockBody` / `IsInline` 设置处）
- **现状**：`classifyBlockAtCurrent` 对 `UNDERSCORE`、`RARROW`、`COLON`、`LPAREN`、字面量与 `NOT`
  直接判 blockMatch 后，臂体走「`parseStatement` 成功后提取 `*BlockStatement.Statements`」路径；
  只有 `parseStatement` 失败才恢复并置 `IsBlockBody=true`。于是 `{ _ = 2 }` 得到 `inline` 且
  无 `blockBody`，`{ _ = 2; x = 3 }`（多语句）依 `parseStatement` 能否吞下而定形态。
- **为何不合理**：`IsBlockBody` / `IsInline` 取决于「试探解析成败」这种副作用信号，而非语法结构；
  同一段臂体因内部语句是否被 `parseStatement` 一次吃掉而形态不同，下游（fmt/降糖/自举 fmt）必须
  反向模拟这套试探才能一致。
- **建议**：臂体统一按块解析并显式标记形态（单语句 / 多语句 / 表达式体），去掉「提取语句」的特例；
  `classifyBlockAtCurrent` 只做纯语法分类，不与 `parseStatement` 成功与否耦合。
- **对齐影响**：33 档 L2 差异 C 族（`async-chan-api`、`chan-features`、`thread-channel-regressions`）
  即源于自举未镜像首 token 直判；已在 `ps-arm-blk-match` / `ps-bm-block-shape` 补齐首 token 判定。

### B2 `classifyBlockAtCurrent` 的 `DOT` 分支做了平衡括号扫描，无注释说明局部分类目的 `[待处理]`

- **位置**：`src/parser/parser.go` `classifyBlockAtCurrent`（`DOT` 分支）
- **现状**：`DOT` 后 tokens 为 `IDENT` 时：`tok3 == ASSIGN` 判 blockUnknown；`tok3 == LPAREN` 做深度扫描找
  depth-0 的 `->`；否则落 blockMatch。
- **为何不合理**：为 `x.f` 开头语句与 `x.f(...)` 调用误判而写的补丁式扫描，判断条件与「调用后是否
  紧跟 `->`」强耦合，类型化（方法调用含泛型/链式点）时易失效。
- **建议**：先扫描到语句级分隔（换行/`}`）再用轻量语法判「是否含顶层 `->`」，别按 token 位置硬判。
- **对齐影响**：自举 `ps-bm-scan` 的既有扫描与本次新增首 token 直判需与该分支保持一致。

---

## C. checker / 糖形态（`SkipLowering`）路径

### C1 糖形态（`fmt` / `LSP` / checker census）与生产路径的表达式支持集不一致 `[已随并发修]`

- **位置**：`src/checker/checker.go` `inferExprType` / `markReferencesInExpr` /
  `StatementsWithIntOverflowWithExtern`
- **现状（对齐时快照）**：`CoalesceExpression` 在 `inferExprType`、引用标记、溢出注解相关性三处缺分支，
  只有 `SkipLowering` 形态落到 default（当 i64），把 `res = arr[i] ?? '-'` 误报 `15w45dqk`。
- **为何不合理**：生产路径已展开成合成语句，糖形态保留 `CoalesceExpression`，checker 必须为同一语义
  维护第二份（且极易漏分支）；新增语法糖都要在 N 个函数里同步补 case。
- **建议**：给 `Expression` 提供统一的子节点遍历器（如 `ast.Walk` / 接口 `Children()`），
  引用标记、溢出检测自动覆盖；`inferExprType` 按「未展开节点的语义求值」集中处理。
- **对齐影响**：自举可用同一遍历器避免逐函数漏分支。

### C2 `no build` 在合并后仍会报出仅糖形态才触发的诊断命名（`0cccc2ei`）`[待处理]`

- **位置**：`src/checker/` `OverflowAnnotationRelevance` 诊断
- **现状**：只有 `SkipLowering` 会因 `CoalesceExpression` 未被识别为「含整数运算」而报「注解无关联」。
- **为何不合理**：同一源码在 `fmt`/`LSP`/checker 普查里报错、在 `no build` 不报（因已展开），
  行为随调用入口变化。
- **建议**：诊断只在单一（lowering 前）阶段产生，统一入口。
- **对齐影响**：自举 vet 若复刻该诊断需注意入口差异。

---

## D. 其他（非 coalesce 类，继续补充）

### D1 （占位）待后续对齐中发现新条目时追加。

---

## 记录模板

```md
### X{n} <一句话标题> `[待处理|已随并发修|需用户裁决]`

- **位置**：`file:line` / 函数名
- **现状**：具体代码行为（可给最小复现）
- **为何不合理**：...
- **建议**：...
- **对齐影响**：自举侧怎么镜像 / 是否刻意保留差异
```
