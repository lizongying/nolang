---
name: NOLANG-OWNERSHIP-MODEL
overview: Nolang 混合所有权模型（S/C/R 三层）的规范性描述：两条拷贝规则、I1–I8 不变量、分析流水线、验证器与 predicate lockstep 纪律。
date: 2026-12-03
status: normative
supersedes: NOLANG-OWNERSHIP-MODEL.md（仓库根目录旧版，2026-10-08 由 2afea722 删除）
---

# Nolang 混合所有权模型 — 规范

> **本文是规范正典。** `src/mir/analysis.go` / `tier.go` / `hir2mir.go` 注释中的
> `NOLANG-OWNERSHIP-MODEL.md §x.y` 一律指向本文。条款编号（§1.1、§3.5、§4.2(b) …）
> 与不变量编号（I1–I8）保持稳定，不得重排：新增只能**追加**（I8 = 可写输出参数的写前读门禁，§1.6）。
>
> **历史**：旧版在仓库根目录，2040 行 / 194KB，2026-10-08 以 "obsolete" 删除
> （commit `2afea722`）。本文不是全文恢复，而是**按 live 代码重建的精简规范**，
> 保留全部被引用的条款编号；历史流水（v2.1–v2.14 的逐次修复）见
> `.agents/specs/nolang-memory-safety-audit.md` 与 git 历史，不再放进规范正文。
> **与代码冲突时以实测为准**，并回头修正本文。

## 0. 一页摘要

### 0.1 三层（tier）

| 层 | 名称 | 成立条件 | 表示 | 运行开销 |
|---|---|---|---|---|
| **S** | 静态唯一 | 该 buffer 生命周期内不与其它活跃引用别名 | 裸指针 | 0 |
| **C** | 静态 CoW | 别名只来自元素/字段读取，且别名与写入在同一线性上下文 | 裸指针 | 别名首次写入前一次 clone |
| **R** | 引用计数 | 别名跨出线性上下文（协程 spawn），存活顺序不可静态判定 | 16B header + rc | 每次复制/释放一次 inc/dec |

**S 与 C 的 ABI 完全相同**（裸指针），只有 R 带 header。这使「静态可判定的值不付运行时代价」
成立：没有运行时 tag，也没有共享位分支。晶格 `S ⊑ C ⊑ R`，join = 取较弱者（§1.4）。

### 0.2 两条拷贝规则

1. **值对值赋值一律深拷贝**（`a = b`）——不产生别名。§1.1
2. **元素/字段读取保留别名**（`a = b[i]`、`a = b.c`）——维持「简称」惯用法。§1.2

分界线是**有没有跨越值的边界**：`a = b` 是值与值之间 ⇒ 拥有或搬移；`a = b[i]` 是值与内部之间 ⇒ 视图。
「谁拥有 buffer」永远只有一个答案：容器/聚合拥有，视图不拥有。

### 0.3 当前状态（2026-12-03，以实测为准）

- 分析流水线 `Module.Analyze()` 是**硬门禁**：`rep.HasErrors()` → 拒绝 codegen
  （`src/build/transpiler_codegen.go:170`）。§3.3 的验证器假阳性 = 硬编译失败。
- `checkMoves` 的 CFG must-moved dataflow 已落地；`checkTierSoundness`（I1）自 v2.6 起是硬门禁。
- **R1 静态保证已落地（2026-12-03）**：`validate.go::ValidateDoubleFreeIR` 在发射完成的 LLVM IR 上做 must-freed 交集 fixpoint，接进 `emitLLVM()` 硬门禁（`r1-double-free` 诊断）。MIR 级 duplicate-drop 探针的 19 条候选经实证全是栈槽复用误报，**不能**做门禁；IR 层只跟踪 by-value SSA 操作数、跳过 by-ref alloca 槽，110 语料 IR 文件 0 finding、55 档编译 0 误拒。R2 的 must 交集硬门禁 + may 并集观测（env-gated）为静态保证边界；合法 partial move（diamond）不被误拒。
- **R6 静态保证已落地（2026-12-03 续）**：`validate.go::ValidateDescriptorIR` 扫 GEP 到 `%vec`/`%str-long` field 0/1 后的裸 i64 load/store，与 R1 经 `irHardGateDiagnostics()` 并列接入 `emitLLVM()`（`r6-descriptor-header` 诊断）。两门禁共用诊断核心与两个诊断逃生阀（`NOLANG_MIR_NO_DF_GATE` / `NOLANG_MIR_NO_DESC_GATE`，CI 均保持 unset）。接入过程中门禁抓到真 bug：`emitArithErrBox` 在无 std 时漏了 `%str-long` 早退分支，把 5 字段 err 布局写进 16B `%str-long`（覆盖 len+cap + field 3/4 越界）；修根因后 3 条受影响测试转绿，非误报。
- **刻意不做**：I2 今天真空（唯一 R 对象 `%task` 不是容器），刻意不写空检查；I5/I6 属 codegen 层，刻意不写。
- **运行期 ground truth 仍是 ASan 门禁**（`scripts/asan_gate.sh`）；IR 层 lint 是编译期静态保证，两者互补。
- 本轮内存安全审查与 A/B/C 阶段的逐项结论见 `.agents/specs/nolang-memory-safety-audit.md`。

## 1. 模型

### 1.1 规则一：值对值赋值一律深拷贝（`a = b`）

右端是**具名变量**（整个值）、左端是**全新绑定**时，左端必须取得自己的深拷贝，不与右端共用 buffer，
也不只是右端的另一个名字。编译器只允许两种 lowering：

| # | 情形 | lowering |
|---|---|---|
| 1 | 源在赋值之后**仍活** | 深拷贝（`OpClone`）：`%str-long` → `@str_clone`、`%vec` → `vecDeepClone`、struct 递归深拷贝 |
| 2 | 源在赋值之后**已死** | move（零拷贝，源豁免 drop） |

**被禁止的第三种 lowering 是零拷贝别名**：把 `a` 的所有使用改写成 `b`、只留一个 drop。
该形态（`forwardReadOnlyAliases`）已于 2026-10-02 移除。

**理由**：值对值的随意别名没有语义价值，却让「谁拥有/谁释放/写入是否可观测」的分析多出整类情形
（别名链、跨块别名、参数别名、option 剥离别名）。用一次深拷贝买回「一个值只有一个所有者」是划算的：
拷贝是一次性成本，分析复杂度是永久成本。move 不产生别名（源之后无可观测读取），故与深拷贝可观测等价、零成本。

**实现锚点**：`insertDrops` → `lowerDeadSourceCopiesToMoves`（`analysis.go:1974`）；
必须在 `markEnumPayloadOwners` 之后、liveness/drop 计算之前。

> ⚠️ map 是引用语义（`Type.Owned=false`、从不释放），「两个名字共用一个 map」是它的定义，不是所有权缺陷，
> 故 `isOwnedLocal` 对 map 为 false、不收进规则一。

### 1.2 规则二：元素/字段读取保留别名

从容器/聚合取出子值的读取（`a = b[i]`、`a = b.c`）拿到内部存储的**视图**（描述符位复制），与容器共用 backing buffer。
这是刻意的：改成深拷贝会让每一次字段/元素读取都分配堆内存。安全性由两支机制守住：

1. `checkBorrowEscapes` + `demoteUnsafeSliceViews`：视图逃逸或可能被覆写时降级为自有拷贝。
2. 借读的引用计数（`OpRetain` / `OpRelease`，§2.2）：`v.push` 这类 grow 会释放旧 buffer，
   所以共用 buffer 的每个借读值都必须各带一个计数。

**owned `str` 字段读取是半个例外**：`emitGetField` 读出 owned `str` 字段时会 `@str_clone`，
让暂存拥有自己的 buffer（否则暂存与字段共用 buffer、两边都 drop ⇒ double free）。

**投影失效的两层条件（必须都是结构性判准，不是 liveness）**：
- 来源已没有那个值：`sourceAlreadyDropped`（drop 落在 read 与 use 之间）或 `sourceWrittenBetween`（该路径上被写过）。
- 这个 value 已不是当初那个值：`defCount > 1`（重新绑定走 move-into 编码，`Dst = NoVal`，liveness 看不到）。

两层都以 `projectionWasCloned(v)` 为前提（读取产生了独立的 owned `%str-long`），否则退回自己的槽位不安全。
教训：「已 drop」≠「已死」。

### 1.3 指令语义表

| 场景 | 规则 |
|---|---|
| `a = b`，源仍活 | 深拷贝（§1.1） |
| `a = b`，源已死 | move（零拷贝、无别名） |
| `a = b[i]` / `a = b.c` | 视图别名 + `OpRetain`/`OpRelease`（§1.2） |
| `out = x`（返回值） | move |
| `v.push(x)` | 深拷贝元素（容器是所有者） |
| 函数结束 | `OpDrop`（R 层为 `OpRelease`） |
| `run f(x)` | 源已死 ⇒ move；源仍活且可证明无原位写入 ⇒ retain（§1.3.1 / §4.2(b)）；否则深拷贝 |
| `awy h` | `@nolang_rc_release`，归零才 free |
| `t = G`（`G` 是模块级 owned 绑定） | 借读 ⇒ 深拷贝（§1.3.2） |
| `G = v`（写模块级 owned 绑定） | 先对旧内容 `OpDrop` 一次，再按 `t = …` 的 clone/move 规则移入；无 scope-exit drop（§1.3.2） |

**move 是计数中性的**：不改变活跃别名数，所以 R 层的 move 既不需 inc 也不需 dec；
R 层可以完全重用既有 move 分析，只是把 `OpDrop` 换成 `OpRelease`。

### 1.3.1 spawn 参数的非 ABI move

spawn 边界对输入参数传独立副本（快照），不共享可变堆数据（§6.3 第 5 条）。源已死时直接 move，
**不改 ABI**；源仍活时的 retain 是 §4.2(b) 的静态闸门，二者不要混淆。快照语义由
`tests/async-arg-move.no` 钉住。

### 1.3.2 模块级（全局）owned 绑定

模块级绑定活到程序结束，因此它既不是「局部值」也不是「参数」，两条既有规则都不能直接套用：

- **写**（`G = v`）：目标是程序生命周期的槽，**没有** scope-exit drop（`insertDrops` 只对
  `inst.Dst` 记账，而模块绑定不是任何指令的 Dst —— 这一点由 `Module.isModuleGlobal` 显式豁免，
  否则 `G = f()` 的调用借全域槽当结果位时会被补一条 exit drop，函数一返回全域就被 free）。
  覆写因此必须**自己**释放旧内容一次，再移入新值；`str_free`／`vec_free` 的 `cap == 0`／`null`
  guard 让「常量初值」这一形态天然是 no-op，不需要额外的「是否堆」标志。
- **读**（`t = G`）：所有者（程序）活得比读者长，所以读是**借用** —— 与元素/字段读同一条规则，
  `transferForMove` 返回 `TransferAlias`，代码生成走深拷贝。少了这条，`t` 退出时 free 掉的正是
  全域的缓冲区（复现：读到回收内存 → `trace/BPT`）。
- **谁算写回**：只有无歧义的拼写 —— 全局风格名字（大写 / `_X`）或 `main`，且右值型别与全域相同。
  小写名 + 函数体内赋值仍按「新建局部」读（`tests/number.no` 的 `test-clamp` 依赖它）。
- **登记前提**：全局风格名字**被某个函数赋值**也算「被函数引用」，否则绑定不登记为模块存储，
  顶层声明变成合成 `main` 的局部（`nameAssignedInFuncBodies`）。
- **重复赋值不是重复声明**：同一个模块存储可以被写任意多次（`G = a` 后 `G = b`，含**顶层自身**、
  块内、循环内）。前端三处检查曾经都把它当「在当前位置声明了一个叫 G 的新变量」，于是同一处连写
  两句话就编不过：重复变量检查报 `sm7rjfcm`，循环作用域检查报 `sjuueqqo`（「循环内声明、循环外
  使用」）。三处现在都以「顶层是否已宣告该名字」为放行判据（`collectModuleValueBindings` /
  `moduleValueBindingNames`），顶层的 `GN = 0` 后跟 `GN = 100` 与函数内同一写法完全等价；仍会报
  的是**带显式型别标注**的重复（`G str = 'a'` 写两遍 —— 用户明确写了型别，属重复声明）。
  两条前端路径（`no vet` 的 `validateDuplicates` 与 LSP 的 `checker.ValidateDuplicateVars`）
  必须同结论，否则编辑器会持续标红一段能编译的代码。

- **连续覆盖按死存储消除**：两条**相邻**的顶层赋值写同一个名字时（中间没有任何其它顶层
  语句），前一条是死存储 —— 没有任何东西能在它们之间执行，前值永远不会被观察到。MIR 把前
  一条整条丢掉（`deadTopLevelLets`：不登记全局、不生成合成 main 语句），于是
  `G = [1, 2]` 紧接 `G = [3, 4]` 等价于只写 `G = [3, 4]`，连长度变化（`[1,2]` → `[3,4,5]`）
  也以最后一条为准。这同时消掉了「全局按第一条折叠成固定数组、后一条装不进去而静默落局部」
  的老问题。中间隔了任何一句就不消除：名字扫描判断不了间接引用（`x = f()` 可能读到它，而 `f`
  的定义在别处），只有「相邻」是零误判的判据；两条还都必须是编译期可折叠的常量，否则右值的
  副作用会一起消失；**链上每条声明的型别还必须相同** —— `q byte = 0` 紧跟 `q = 65` 是「窄化
  声明 + 重新赋值」，消掉声明会让 `@q` 按字面量重宣告成 `i64`，`q.to-i64()` 编不过。只在脚本
  模式（无显式 `fn main`）生效，模块的顶层 `let` 是导出状态，不做这种数据流判断。

- **模块存储的注册点永远是第一条 `let`**：第一条是声明，后面的是赋值。MIR 登记模块存储时
  只能落在名字的第一条顶层 `let` 上（`firstTopLet`）；若那条不满足登记条件（初值是**调用**、
  又没有别的函数引用这个名字），这个名字就整体留在合成 `main` 里当局部 —— **后面那条可折叠的
  赋值不得代替它成为注册点**。否则 `@G` 的 LLVM 常量初值来自第二条语句（`@S = i64 9`），而
  第一条语句照样运行、且以 `@G` 作为可写结果位（`borrowTargetByName` 看得见这个全局），调用
  返回的 0 覆盖了 9；随后那句「赋值」退化成 `load @S` / `store @S` 的自搬，程序读到 0。
  判据收在「第一条非死存储、平台匹配的顶层 `let`」上（`firstTopLet[name] == id`）。

回归：`tests/global-owned-assign.no`（14 断言，含「纯借读后全域内容不得被释放」「循环反复覆写后
最终值对外可见」「同一函数连写两句覆写」「块内 + 块外」）、`tests/global-assign-type.no`
（整数车道 9 断言）、`tests/global-toplevel-reassign.no`（顶层重复赋值 15 断言，含连续覆盖 /
长度变化 / 中间有引用不消除 / 调用初值 + 后续赋值）、`src/build/duplicates_test.go`
（两条前端路径的判据矩阵）。

### 1.4 层位晶格与推断

偏序 `S ⊑ C ⊑ R`，join = 取上界。一个值只要**任何一个**使用点需要较弱的保证，整个值取该层。
别名关系传递（`h → h2 → h3`），用单调 worklist 定点求解（§3.1）。
规则一让 C 层的来源大幅缩小：值对值不再产生别名后，C 层别名**只可能来自借读视图**（§1.2）。

### 1.5 不变量（I1–I8）

| # | 不变量 | 违反后果 | 当前强制 |
|---|---|---|---|
| I1 | 每个值**恰好一个**层位 | 对裸指针做 header 存取 → 读写错位 | `checkTierSoundness`（硬门禁，§3.3） |
| I2 | S/C 值不得在未经显式提升时存入 R 容器 | 容器释放时 free 错地址 | 真空（唯一 R 对象 `%task` 不是容器），刻意不写空检查 |
| I3 | 每个 `retain` 都有配对的 `release` | 泄漏或 UAF | `checkRefBalance` 只强制**安全方向**（§3.5） |
| I4 | 每个 owned 局部值在每条路径上恰好一次 `OpDrop` | 泄漏或 double free | `checkDropCount` + `checkMoves` |
| I5 | `release` 只在计数归零时 free，且 free 的是 `base` 而非 `data` | heap 损坏 | 不强制（codegen 层，MIR 看不到 helper 函数体） |
| I6 | 借用 sentinel 永不 free、永不原地 clone | free 非本编译器内存 | 不强制（同 I5） |
| I7 | 值对值赋值不产生别名（§1.1） | 回到「随意别名」的分析复杂度 | 规则一 + `lowerDeadSourceCopiesToMoves` |
| I8 | 被调方在**写入某输出参数任何部分之前**读取它 ⇒ 调用点必须借出真实槽位 | 借不到时读到清零临时对象，再用结果覆盖调用方原值（静默错值） | `outReadFlags` + `reportUnborrowableRead`，fatal lower diag `kind="outparam"`（§1.6） |

> ⚠️ I3 的**等号形式不可作为硬错误**：对「从不被 await 的引用」为假，而那是已接受的泄漏（§2.4）。
> 强制的是安全方向：每个非 root 别名成员必须是某个 `OpTaskRetain` 的运算元。

### 1.6 可写输出参数 = 可写借用（I8）

第二组参数（具名结果参数）在调用方是**可写借用**：`z = f()` 直接把 `z` 的槽交给 callee，
callee 侧 `valSlot[p] = paramPtr[p]`，零 alloca 零 copy-back。默认行为，无注解、无函数白名单。

**借不到槽的四类回退**（`%cres` + copy-back）：新绑定、实参别名（`z = f(z)`）、槽型别 ≠ 结果型别
（`o ?bigint` ← `bigint`）、callee 无源码可写组（内置 / `__` helper / extern）。
诊断开关 `NOLANG_NO_OUT_BORROW=1` 强制走回退。

**为什么门禁必须存在**：回退对绝大多数 callee 是等价的（它们先写再读，零值临时与真实槽位无差别），
但对「就地更新既有缓冲」的 callee 不等价——它会把调用方的当前值当输入：

```no
g = () (r []byte) { n = r.len(); r = with-len-cap(n, n) }
src []byte = [1,2,3,4]
src = g()             ; 借到槽：r 看到 src -> len 4
o ?[]byte = nil
o = g()               ; 回退：r 看到清零临时 -> len 0
```

故 I8 的强制点是**拒绝第二个调用点**，而不是改变第一个的语义。

**判据分级**（`outReader` 在 callee 的 HIR 上做 definite-assignment 走查，只统计「还没写过任何部分」时的读）：

| 情形 | 是否计入 `flags[i]` | 理由 |
|---|---|---|
| 读 `r` 本身 / `r.len()` / `r[i]`（切片、`%vec`、`str`） | 计入 | 读的是调用方的缓冲区 |
| 已整值赋值（`r = ...`）之后的任何读 | 不计入 | 值来自 callee 自己的写 |
| 已写过字段 / 元素 / 经字段的自变接收者之后 | 不计入 | 同上 |
| 固定数组 `[N]T` 的元素读 | 不计入 | 载荷就在槽内，零值临时读到的也是零字节 |
| 常量条件的「分支」 | 按**单路径**走 | parser 把兜底臂 `-> { }` 降糖成 `if 1 { }`（`IntegerLiteral{Value:1}` 恒真标记），当两路求交会把赋值擦掉 |

**调用方一侧**与它共用一个决定：`reportUnborrowableRead` 只在 `Inst.BorrowOutSlots` 为空时开火，
所以「诊断」与「回退」是同一个事实的两个读法（§4.5），不会出现「报了错却借到了」或反之。

新绑定（`x = f()`，`x` 本来不存在）与「实参即目标以外的别名」不在此列：前者没有可丢失的调用方值，
后者两侧型别一致且槽位确实借到了。


## 2. ABI 与运行时原语

### 2.1 header ABI

分配块带 TAG + 16B header + rc。`rc == 0` 是借用 sentinel（FFI 返回、字符串常量、`cap==0` 的 str→[]byte view），
retain/release 对其 no-op。`@str_free` / `@vec_free` 以 `cap == 0` 为「借用视图」skip 条件。

🔴 **配置型 runtime helper 不可返回 `cap == 0`**：该值会被 free 守卫当成视图跳过，永远没人释放
（空串 clone/free 不对称曾每轮泄漏 3 块）。`len == 0` 一律返回全零描述符。

### 2.2 借读的计数：`OpRetain` / `OpRelease`

`insertBorrowRetains` 给每个借读 +1，使 grow 路径能释放旧 buffer 而不释放 owner 仍指向的内存；
**必须**在 `insertDrops` 中为每个欠一次 release 的值配对（§3.4）。只 retain 不 release 会把 buffer 永久钉住
（实测：`x = a[0]` 在循环中每轮泄漏一块，计数卡在 1）。

### 2.3 async 边界 A：spawn 参数的 move

源在 spawn 之后已死 ⇒ move（§1.3.1），零拷贝、不改 ABI。

### 2.3b async 边界 A′：spawn 参数的静态闸门 retain

源仍活但**可证明** spawn 之后无原位写入、且类型可共享（owned `str` / 非拥有元素的 `[]T`）⇒ 共用 buffer +
第二个引用（`@str_retain` / `@vec_retain`）。判定在 `spawnArgWritesAfter` + `spawnArgRetainSafe`，
**读回已记录决定** `spawnArgRetains`；无法证明就退回深拷贝。对既有语料零触发（保语义的精化）。

### 2.4 async 边界 B：`%task` 的引用计数

```
run f(x)       -> rc = 1   (返回的 handle)
handle 的复制 -> retain   (OpTaskRetain；`h2 = h` 与 `h2 = run h`)
awy h          -> release (OpAwait)，归零才 free
```

handle 跨并发边界，是目前**唯一的 R 来源**。`run <handle>` 语义是补 retain（不是报错）。

## 3. 算法与验证器

### 3.1 Tier 推断（单调定点）

```
初始化：每个值 -> S（显式 seed，见下）
worklist <- 所有值
重复直到收敛：
    对每个 v：tier(v) ⊔= 各使用点的 constraint；若上升，把 v 的别名加入 worklist
```

`constraint(u, v)`（§3.1 表）：

| 使用点 | 要求 | 实现位置 |
|---|---|---|
| `OpRun` 的结果 | R | `tierConstraint` |
| `OpRun` 的参数（§4.2(b) 闸门共享） | R | `tierConstraint`（读 `spawnArgRetains`） |
| `OpRun` 的参数（深拷贝/move） | S | `tierConstraint` |
| `OpTaskRetain` / `OpAwait` 的运算元 | R | `tierConstraint` |
| 被 R 层值别名（传递） | R | `tierStep` |
| 存入 R 层容器（I2） | R | `tierStep`（今天真空） |
| 借读视图且之后有写入 | C | `inferTiers` 前置 pass `writtenThroughSet` |
| 仅借读且只读 | S | 晶格零值 |

**收敛**：晶格高度 3，只升不降；别名链需要不止一趟（`h → h2 → h3` 要三趟），
所以「只跑一趟」的 fixpoint 是错的——`checkTierPartition` 的闭包那一半在守这件事。

🔴 **`inferTiers` 必须显式 seed 每个值**：`TierS` 是晶格零值，只写上升的值会返回空 map。
🔴 **`OpClone` 不是别名边**：传递性只走 `OpMove` / `OpCast` / `OpPhi`。把 `OpClone` 算进去会过度提升，
让单向验证器（只查「S/C 不得是 R 对象」）再也抓不到真正的漏提升——**过度提升让检查变安静**，
与假阳性同样危险。

**可观测**：`NOLANG_MIR_TIER=1` 印 S/C/R 直方图到 stderr（编译输出 0 差异）。`inferTiers` 只读，
不插入/改写/重排指令，保证语料 A/B 干净。

### 3.2 Escape / spawn graph 线性化

建图：节点 = 函数，边 = `OpRun`。对每个 spawn 边判定
`linearizable = handle 不逃逸 && ∀路径恰好一次 OpAwait && callee 不再 spawn && 跨越值在 await 后未被使用`；
线性化则该边的值维持 S/C，否则提升到 R。**按 spawn 边判定而非按 handle 值**（同一函数可并存取两种 spawn）。
「handle 不逃逸」的保守形式：只被 `OpAwait` / `OpTaskRetain` / 别名运算使用；`OpSetField` / `OpIndexStore` /
`OpStore` / 调用参数 / `OpReturn` / out-param 一律算逃逸。`cancel(h)` 是已知假阳性，但刻意不做白名单。
当前 **report-only**（`NOLANG_MIR_SPAWN_GRAPH=1`），编译输出 0 差异。

### 3.3 验证器

| 验证器 | 不变量 | 状态 |
|---|---|---|
| `checkDropCount` | I4 | 已落地（只查 `dropCount == 0`；multi-drop 见 §4.3） |
| `checkMoves` | I4 的 must-moved 方向 | 已落地（CFG intersection fixpoint，零假阳性，under-report 跨 merge 的 partial move） |
| `checkRefBalance` | I3（安全方向） | 已落地 |
| `checkTierSoundness` | I1 | 已落地，硬门禁 |
| `checkReleaseTarget` | I5, I6 | 刻意不实现（§4.2(c)） |
| `findDuplicateDrops` | 同路径重复 drop | report-only，默认静默（§4.3） |
| `ValidateDescriptorIR` | header 读写宽度 | 已落地，硬门禁（IR 层，§4.3/§4.4） |
| `outReadFlags` + `reportUnborrowableRead` | I8 | 已落地，fatal lower diag `kind="outparam"`（§1.6） |

**`checkTierSoundness` 的两半从相反方向写，才不自证**：
- constraint 侧（`tierConstraint` / `tierStep`）是**设计表格**；
- 验证器侧读 **IR 的地面真相**：真实 spawn 的 handle 及其全部别名（`handleAliasSet`）、§4.2(b) 共享的
  spawn 参数、每个 `OpTaskRetain` / `OpAwait` 运算元。

两侧都**读回已记录的决定**，不各自重算（§4.5），所以推断与 IR 假设一旦漂移就是硬编译失败，而非静默错档位。
**非空性**：把恒等分区（全 S）喂给 `checkTierRSites` 必须开火；把空 map 喂给 `checkTierPartition` 必须开火。
控制组必须忠实重建原行为，不是「关掉新行为」。

🔴 **验证器要守的东西必须先真的会坏**：先找/造缺陷 → 再写守它的验证器 → 附「修复前必须失败」的测试。
反过来的顺序会写出恒真的空检查。新验证器必须与插入器**共用同一组判定谓词**，并跑全语料编译扫描。

### 3.4 借读 release 的放置（P4）

`insertBorrowRetains` 给出的 +1 必须在 `insertDrops` 里配对 `OpRelease`。欠一次就把 buffer 永久钉住。
这些值加入 `droppable` 但**刻意不加** `wouldDrop`：`wouldDrop` 是 clone-vs-move 分析的输入，
扩大它会改变 lowering 决策（实测：`tests/tagged-enum-two-match.no` 20/20 崩）。

### 3.5 task handle 的引用平衡（I3）

`checkRefBalance` 强制的是**安全方向**：每个非 root 别名成员必须是某个 `OpTaskRetain` 的运算元。
少了 retain 不是泄漏而是 **UAF**（实测：`h2 = h` 无 retain → 第一次 `awy` 归零并释放，第二次 release 触碰已释放内存，rc=139）。
别名集合来自 `handleAliasSet`——与 spawn graph、`checkTierSoundness` **同一个谓词**（§4.5）。
按 spawn 站点计：`OpRun` 且 `Sym != ""` 才是真 spawn；`Sym == ""` 的 `run <var>` 只是转发，没有新计数可平衡。

### 3.6 MIR 数据流探针（A1/B1/B2）

- `probeMayMoved`：与 `checkMoves` 并行算 union/may 格，差异点经 `NOLANG_MIR_MAY_MOVED=1` 输出到 stderr，
  **不进 `rep.Diagnostics`、默认不阻断**。基线：54 档 mem-safety + `branch-move` 候选数均为 0。
- `findDuplicateDrops`：must-dropped 交集 fixpoint + MIR 非 SSA 槽 kill；`NOLANG_MIR_DUP_DROP=1` report-only，
  `_GATE=1` 才硬诊断。🔴 **其候选数不可当 double-free 计数**：MIR ValueID 是可复用栈槽，不是 SSA 值；
  19 条候选经 ASan + IR 实证为误报。**它永远不能做硬门禁**——R1 的静态保证改由 IR 层
  `ValidateDoubleFreeIR`（§0.3）承接；运行期 ground truth 仍是 `scripts/asan_gate.sh`。
- `dominatorSets` / `loopHeaders`：`demoteUnsafeSliceViews` 的循环头判定用回边支配关系，
  取代旧的前驱 program-order 近似（对 irreducible CFG 会误判）。

## 4. 落地状态与边界

### 4.1 已落地

- header ABI 全类型；`vecDeepFree` 与 `vecDeepClone` 成对。
- 规则一（§1.1）：`str` / `[]T` / `?str` / `?[]T` / struct；map 按引用语义不收。
- 借读 retain/release（§2.2）；async 三条边界（§2.3 / §2.3b / §2.4）。
- 分析与验证器（§3）：tier 推断（硬门禁）、spawn graph（report-only）、
  `checkRefBalance`、`checkTierSoundness`、`checkMoves`。
- channel drop（C1）：`typeOwnsHeap` 加 `KindChan`（**不改** `ClassifyOwnership` / `Type.Owned`，
  chan 参数是借用），`chanDeepFree(elemType)` 遍历 ring 释放 queued owned 元素；LSan 660B → 0。
- 可写输出参数借用与 I8 写前读门禁（§1.6）：`z = f()` 借槽零拷贝；借不到的四类回退 + 诊断开关；
  `outReadFlags` 走查 + `reportUnborrowableRead` fatal diag；诊断文案走 i18n（`outprmal` / `outprmty`
  正文 + `outprmsl` 前缀，10 个 locale 齐备）。

### 4.2 落地边界

**(a)** 规则一只覆盖 owned `str` / `[]T` / owned option / struct；option 的 clone 与 drop 必须成对写
（`emitOptionPayloadContentClone` 是 `emitOptionPayloadContentFree` 的镜像）。

**(b)** 参数侧 retain 是静态闸门（§2.3b），范围刻意收窄到 `str` / 非拥有元素的 `[]T`；
无法证明无原位写入就退回深拷贝。task handle 的 retain 是 §2.4 的独立机制。

**(c)** tier 推断**只能当验证器（描述式），不能当规定式**：`tierConstraint` 的 R 列读回
`spawnArgRetains`，那是 `insertDrops` 写的；把 pass 移到 `insertBorrowRetains` / `emitAsyncRun`
之前会形成循环依赖。故调用点必须在 `insertDrops` **之后**。I5/I6 属 codegen 层，不写。

### 4.3 已知残留与未确认（必须附可重跑命令与观测值）

🔴 **纪律**：没有可复现测量的残留不写进本节。写进来必须有「命令 + 数字」；观测不到就写「未复现」。
已撤销的残留要留痕（保留旧数字并标注不可信），否则后人会再引用一次。

| 项 | 状态 | 依据 |
|---|---|---|
| multi-drop / R1 | **已落地静态保证**：IR 层 `ValidateDoubleFreeIR` 接 `emitLLVM()` 硬门禁；MIR 探针 19 条候选确为栈槽复用误报、不做门禁 | 110 语料 IR 文件 0 finding；55 档编译 0 误拒；7 条 lint 测试；运行期 ground truth 仍为 ASan |
| `checkMoves` 跨 merge partial move | must 交集硬门禁（零假阳性）+ may 并集观测；合法 diamond 不误拒 | A1 探针全 55 档候选 0；`may_moved_probe_test.go` 3 条 |
| I2 / I5 / I6 | 真空 / 刻意不实现 | §3.3 |
| channel waiters | **保留 fail-loud abort**（C2）：parked task 只持裸 i64 handle，resume 重读 cb；提前解链并释放 cb ⇒ UAF。真正解链需要 refcount ABI，超范围 | `TestChanDropFailsLoudWithWaiters` 钉住两条 free 路径 |
| descriptor header 宽度 | **已落地静态保证（C3 续）**：`ValidateDescriptorIR` 接 `emitLLVM()` 硬门禁（`r6-descriptor-header`）。原「无法接入、会误拒 `emitArithErrBox`」判断被推翻：误拒源于 `emitArithErrBox` 漏 `%str-long` 早退分支（真 bug，已修），非 lint 缺陷 | 110 语料 IR 零 finding（6 个触发 err box 走合法 `%err_err`）；55 档编译 0 误拒；5 条 lint/接线测试 + `div_zero_guard` 显式断言 |
| 反向左端排他切片 | **已修（R14）**：旧 `sliceForward()` 误标 zero-copy view，越界读；`sliceIsForward()` 用原始 `hi` 判方向、排他左端自行 +1 | ASan 从稳定 overflow 转全绿；14 条边界测试 |
| `[N]str` 结果参数零初始化 | 探针未复现，按「读未初始化内存」对待 | `tmp/audit-result-param-str.no` rc=0；症状随栈布局漂移 |
| **borrow-release / deep-free 元素析构责任缺口** | **已修（方案 A，本地未发布）**：`emitRelease` 仍用 shallow `@vec_free`，但会活过 owner drop 的 `OpGetField` 读点被 `demoteOutlivingBorrowReleases` 改成 owned deep copy；owner 的 drop 始终看到 `rc==1`，元素析构回到唯一 owner。早期 E2（让 release 直接 deep）触发 UAF，已回退 | nodb 5000 query：685,000 B / 25,000 allocs → **0 / 0**；隔离实验、边界与验证矩阵见 `docs/design/borrow-release-deepfree.md` §5/§7 |

### 4.4 引用计数的操作纪律

`checkRefBalance` 与插入器共用 `handleAliasSet`；新增验证器不得另起谓词（§4.5）。
`run <handle>` 补 retain；void 任务的 handle 由 `asyncHandles` 集合追踪（早期按 `asyncResTypes[v]` 存在性
判断漏掉所有 void 任务）。

### 4.5 单点事实来源（lockstep）

| 决定 | 写入方 | 读取方（必须读回，不得重算） |
|---|---|---|
| 跨 spawn 共享的参数 | `insertDrops` → `spawnArgRetains` | `tierConstraint`、`checkTierSoundness`、codegen retain |
| task handle 的别名集 | `spawn_graph.go` 的 `handleAliasSet` | `checkRefBalance`、`checkTierSoundness` |
| move 的 src/dst 编码 | `moveSrc` / `moveDst`（`analysis.go:3083-3118`） | `analysis.go`、`codegen.go`、`alias_forward.go`、`tier.go`、`opt.go`、`mir.go` |
| owned 元素的「谁拥有堆」 | `typeOwnsHeap`（drop 侧）/ `inlineStructPayloadOwnsHeap`（option 侧） | clone 侧与 drop 侧必须是**同一条遍历** |
| `MovesArg`（字段赋值是否消耗 RHS） | `SetFieldConsumesRHS` | `obj.field = v` 与 `lowerStructLit` 两处调用点 |
| 调用点能否借出输出槽 | `Inst.BorrowOutSlots`（hir2mir 写，四类回退之后为空） | `EmitCallMultiBorrowed` / `EmitCallMulti`（codegen）与 `reportUnborrowableRead`（I8 诊断）——**同读一值**，故「报了错却借到了」不可能 |
| option 载荷 inline / boxed | `optLayoutOfPayload`（`layout.go`，按 sizeof+align 与阈值一次定死） | 读侧 `optPayloadAddrAs` / `optionBoxTags`；写侧**所有**生产者必须走 `optStoreValuePayload`，不得直接 `optStoreInlinePayload`（`?i128` 是 16 字节/16 对齐 ⇒ boxed，内联存 16 字节会写穿 8 字节载荷区） |
| `%vec` 元素的**析构责任** | `vecDeepFree` 的 rc 分支：rc>1 只减计数，把元素析构交给「rc 归零的那次 free」；`Inst.DemotedBorrow` 由 `demoteOutlivingBorrowReleases` 写入 | `emitRelease` 仍是 shallow `@vec_free`，但标记点改走 `emitDrop`；`emitGetField` 同标记点 deep clone；`isBorrowRead` 读回标记。三处必须同步，详见 `borrow-release-deepfree.md` §7。当前仅覆盖同 block 的 `OpGetField` |

任两处不一致的失败模式是 **double free**（不是泄漏）。`optCopySource` 直接读 `inst.Dst` / `Args[0]`
但硬约束 `len(Args)==1`（fresh-value 形态），双参数形态自动跳过，非旁路口。

## 5. 验证矩阵与操作纪律

| 层次 | 手段 | 判据 |
|---|---|---|
| 单元 | `make test`（注入 StdSigKey；裸 `go test ./...` 会硬失败） | rc=0 |
| 端到端 | `./bin/no test -timeout 120 test-std/src` | 全过 |
| AI 门禁 | `bash scripts/ownership_gate.sh`（默认 `tests/mem-safety/*.no`，双布局 + RSS） | rc=0，`REGRESS=0` |
| 泄漏/UAF | `bash scripts/asan_gate.sh`（`no build -v` → `asan_instrument.py` → clang ASan）；已接入 CI `asan-gate` job | 全档 pass（本地 55/55） |
| std | `./bin/no vet src/std` | 0 error |
| MIR 金标 | `GOLDEN=... bash scripts/mir_golden.sh` | SAME 不减，`REGRESS=0` |

**硬性陷阱**（每条都踩过）：
- 一次只跑一个金标扫描；并行产生假 REGRESS。`fp.txt` 必须 `sort` 后才 diff。
- 🔴 **永远不要 hash MIR dump 做 A/B**：`insertDrops` 迭代 Go map → 同 binary 同输入连跑 5 次得 5 个 sha。
  要比较 clone 数（顺序无关）或程序 stdout。
- ⚠️ `/usr/bin/time -l no run x.no` 量到的是**编译器** RSS；量程序要 `no build -o x x.no` 再量 `x`。
- 🔴 `make no` 会把其他 session 未提交的工作烘进 binary；「HEAD」也不是控制组（并行 session 常态在场）。
  标准做法：同一次快照成两份，只回退**自己的** hunk，各自 build。控制组不必是 HEAD。
- 改 `src/std/**`（连注释）必须 `make gen no`；🔴 绝不对 `src/std` 跑 `no fmt -w`（丢注解）。
- `clang -x ir -fsanitize=address x.ll` **不插桩**（只留 libc 拦截器），必须先跑 `asan_instrument.py`
  补 `sanitize_address` 属性，否则 UAF load/store 全漏报。
- 网络档用硬编码端口，两套并发跑同一目录必撞端口；门禁按序跑。

## 6. 风险、非目标与取舍

### 6.1 非目标

| 非目标 | 理由 |
|---|---|
| 循环引用收集 | RC 固有限制（同 Rust `Rc`），用 `heap` 或显式断环 |
| 真线程原子 RC | 当前协作式单线程调度；未来加 threads 用编译期开关切原子版本 |
| 改动 `%txt` | 栈类型，无堆，不参与任何层位 |
| 改动借用视图语义 | `cap==0 && data!=NULL` 的视图、FFI 返回维持现行 sentinel |
| 闭包逃逸 | MIR 未实现 `KFuncLit`；若实现，RC 边界需新增一条 |
| channel waiter 真正解链 | 需给 cb 加 refcount / 改 ABI（C2 决策，§4.3） |

### 6.2 主要风险

| 风险 | 影响 | 缓解 |
|---|---|---|
| 层位判定不保守 | 少插 clone → UAF 且**静默** | 无法证明就往保守方向倒；验证器与插入器共用谓词 |
| header ABI 混用 | 对裸指针做 header 存取 → 内存损坏 | I1/I2 由 `checkTierSoundness` 强制；I5/I6 刻意不写 |
| `shouldUseMemcpy` 被间接改变 | 大聚合 `loadVal` 从「返回值」变「返回槽指针」→ 走未测路径 | 改 `computeTypeSize` / 4096 门槛 / 字段布局必须跑金标 |
| 验证器假阳性 | gate codegen → 整档编不过 | 与插入器共用谓词；每个新验证器附「修复前必须失败」测试 |
| 幻觉式残留 | 没有输出可看的「已知泄漏」永远不会被发现已不成立 | §4.3 的每一项必须附命令 + 数字（决策 #17） |

### 6.3 已知取舍

1. RC 层的循环引用会泄漏——确定性内存管理的标准代价。
2. R 层有 inc/dec 开销；不跨协程边界的值留在 S/C 层。
3. 跨协程深拷贝比 RC 贵，但语义最简单；**不能只改成 retain**（会让任务看到调用方原位写入）。
4. 规则一让 `a = b` 多一次深拷贝——用一次拷贝换掉一整类别名分析。
5. spawn 边界传输入参数快照（§1.3.1）；范围只到**输入参数**——返回值 `r` 是 out param，由任务自己写，
   不在 clone/free 协议内。

## 7. 决策记录（编号沿用旧版）

| # | 决策 |
|---|---|
| 2 | header sentinel 用 `rc = 0` 单一判准；`flags` 保留给未来 |
| 3 | 层位不对用户可见（`#{tier=R}` 不开放）——开放会让它变成契约 |
| 6 | I3 验证器强制**不等式**（安全方向），不强制等号：未 await 的引用是已接受的泄漏，假阳性 = 硬编译失败 |
| 7 | `run <handle>` 补 retain，不报错 |
| 9 | `a = b` 不保留零拷贝别名，一律深拷贝；`a = b[i]` / `a = b.c` 维持视图 |
| 12 | 参数侧收成「可证明无原位写入 ⇒ retain」的静态闸门（§2.3b），无法证明退回深拷贝 |
| 13 | 投影失效用结构性判准（`defCount` / `sourceAlreadyDropped` / `sourceWrittenBetween`），不用 liveness |
| 15 | tier 推断只做验证器（描述式），调用点必须在 `insertDrops` 之后（循环依赖） |
| 16 | 验证器读「另一侧」来源（IR 地面真相），才不自证 |
| 17 | 没有可复现测量的残留不写进 §4.3；已撤销的残留要留痕 |
| 18 | 崩溃先区分栈/堆（看峰值 RSS）；被崩溃截断的泄漏斜率不可信 |
| 19 | entry-block `alloca` 由 emitter 保证（`hoistEntryAllocas`），不靠 opt；放过动态 alloca |
| 20 | 配置型 helper 不可返回 `cap == 0`；插桩要插在 `X.bin_opt.ll` |
| 21 | struct pointee 的 drop 条件与 clone 侧同一谓词；drop/clone 必须是同一条遍历 |
| 23 | `MovesArg` 由 `SetFieldConsumesRHS` 单一决定；无法解析的目标保守回 true |
| 24 | option peel 不算「共享堆的 struct 拷贝」（`isOptionPeelMove` 守卫） |
| 25 | 一个述词三处使用时抽成单一方法（`inlineStructPayloadOwnsHeap`） |
| C2 | channel waiters 保留 fail-loud abort（§4.3） |
| C3 | `ValidateDescriptorIR` 接 `emitLLVM()` 硬门禁；无 std 的 `%str-long` err box 早退（§4.3） |

## 附录 A：条款 → 代码触点

| 条款 | 触点 |
|---|---|
| §1.1 | `analysis.go:1974` `lowerDeadSourceCopiesToMoves` |
| §1.2 | `checkBorrowEscapes` / `demoteUnsafeSliceViews` / `emitGetField` |
| §1.3.1 | `insertDrops` 的 spawn 参数 move 分支 |
| §1.4 / §3.1 | `tier.go` `inferTiers` / `tierConstraint` / `tierStep` |
| §1.5 (I1) | `tier.go:326` `checkTierSoundness` |
| §2.2 / §3.4 | `analysis.go:2319` 借读 release 放置 |
| §2.4 / §3.5 | `analysis.go:3883` `checkRefBalance` |
| §3.2 | `spawn_graph.go` `handleAliasSet` |
| §3.3 | `analysis.go:445-531` `Module.Analyze()` 流水线 |
| §4.2(b) | `spawnArgWritesAfter` / `spawnArgRetainSafe` / `spawnArgRetains` |
| §4.2(c) | `tier.go:31-33` 描述式 tier 的边界 |
| §4.3 | `.agents/specs/nolang-memory-safety-audit.md` §4 R1–R14 |
| §4.4 | `codegen.go` RC 释放路径 |
| §4.5 | `moveSrc` / `moveDst` / `inlineStructPayloadOwnsHeap` / `SetFieldConsumesRHS` |
| §5 | `scripts/ownership_gate.sh` / `scripts/asan_gate.sh` |
| §6.2 | `analysis.go:513` 硬诊断路径 |
