# borrow-release 与 refcount deep-free 的契约断裂

> 状态：**已修（方案 A + 空串构造分支）** — 已复现、已定位、已用不触碰运行时 ABI 的方式清零
> 关联规范：`NOLANG-OWNERSHIP-MODEL.md` §2.2（借读计数）、§3.4（release 放置）、§4.3（已知残留）、§4.5（lockstep）
> 证据基线：旧编译器 `d932bdf5`（tag `v0.4.63`）+ nodb `14ae93a`（tag `v0.1.10`）；修复为本地未发布改动（编译器 HEAD `298b922b` + 工作区）
> 记录日期：2026-12-13；修复验证：2026-12-13

## 0. 一页摘要

原先剩余的 **685,000 bytes / 25,000 allocations** 泄漏（5000 次 `DB.query('SELECT 1')`）不是四个独立 bug，
而是**同一个契约缺口在四种 owned-leaf 上的投影**：

- `__nolang_vec_free_<T>_<d>` 的 refcount-aware 分支承诺「`rc > 1` 时只减计数，**把元素析构交给把 rc 减到 0 的那次 free**」（`codegen.go:2967-2979`）。
- 但那次 free 实际由 `emitRelease` 发射，走的是 **shallow `@vec_free`**（`codegen.go:9089-9090`），它只 `nolang_free(ptr)` 减计数并释放外层 buffer，**从不逐元素析构**。
- 结果：只要某个 `%vec` 被 borrow 读过一次（retain），元素里的 owned leaf（`str` / 嵌套 `%vec` / struct 字段）就永远没有析构者。

直觉修复「让 release 也走 deep helper」经实验**确实消除泄漏，但在完整 query 上触发 LeakSanitizer BUS（UAF）**，
已回退。因此这是所有权模型的架构级改动，不能用「插一个 drop / 补一个 tier 条目」的方式安全解决。

**最终修复（方案 A）**不改 release 的 deep/shallow 语义，而是让「owner drop 早于 borrow release」的读点
在编译期 demote 成 owned deep copy：owner 的 drop 始终看到 `rc==1`，元素析构回到唯一 owner 手里。
另外 `[]struct` 元素的 deep-free 判定补齐，最后 80 KB 则来自空串 `''.to-upper()` 的 16 字节
`str-from-bytes-copy` 分配：`cap==0` 让 `@str_free` 按 borrowed view 跳过，改为空输入直接返回 `data=NULL`。

| 阶段 | 5000 次 query | 说明 |
|---|---|---|
| 旧基线 | 685,000 B / 25,000 allocs | 四个分配点 |
| 仅 demote（含 `[]struct` deep-free） | 80,000 B / 5,000 allocs | 205K + 两个 200K 清零；剩空串 `str_to_upper` |
| 完整修复 | **0 B / 0 allocs**，RC=0 ×3 | tokenise、完整 query、空串 harness 全部归零 |

## 1. 观测事实（全部可重跑）

### 1.1 LeakSanitizer 原始报告

`NOLANG_LEAK_DETECT=1`，5000 次 query（`nodb/tmp/leak-query-v062.no`）：

| 分配点（LSan 符号化后） | 字节 / 对象 | 每次 query | 所属阶段 |
|---|---|---|---|
| `token_tokenizer_slice_text`（LSan 误标为 `token_tokenizer_add+0x188`） | 205,000 / 10,000 | 41 B | parse |
| `__nolang_struct_clone_select_exec_sort_row+0xcc` | 200,000 / 5,000 | 40 B | execute |
| `db_memory_db_execute_select+0x2a10` | 200,000 / 5,000 | 40 B | execute |
| `str_to_upper+0x33c` | 80,000 / 5,000 | 16 B | parse |
| **SUMMARY** | **685,000 / 25,000** | **137 B** | — |

> **LSan 误标注意**：地址 `+0x188` 落在相邻函数边界，符号化后实为 `tokenizer.slice_text`（`token.no:64`），
> 泄漏对象是 `token.text` 的 str buffer，不是 vec 扩容 buffer。用 `atos -arch arm64 -o <bin>.dSYM/... <addr>` 复核。

### 1.2 隔离实验（缩小范围）

| Harness（5000 次） | 结果 | 结论 |
|---|---|---|
| `s.to-upper()` 单独调用 | **零泄漏**（RC=0） | 排除 stdlib `str.to-upper` |
| `s.to-upper()` 比较 / 双边 / 短路 `\|\|` | **零泄漏** | 排除比较表达式的临时值 |
| `token.tokenize(source)` 单独 | **零泄漏** | 排除 tokenizer 自身创建/销毁 |
| `t = lexed.tokens`（**读 borrow 字段**） | **205,000 B 泄漏** | ← 泄漏在此触发 |
| `parser.new-sql-parser(lexed.tokens)` | 205,000 B 泄漏 | 同上（内部读 `.tokens`） |
| parse-only（`parse-sql`，不 execute） | 285,000 B（205K + 80K） | execute 阶段另有 400K |
| 完整 `DB.query('SELECT 1')` | 685,000 B | 四者叠加 |

**关键推论**：泄漏不来自任何函数自身，而来自**对 owned `%vec` 字段的 borrow 读取**这一动作。

## 2. 根因：契约断裂

### 2.1 代码路径（当前 HEAD 行号）

| 环节 | 位置 | 行为 |
|---|---|---|
| borrow 读取判定 | `analysis.go:1786` `isBorrowRead` | opt-in tier 的 `%vec` 字段读取返回 borrow（不是 clone） |
| 插入 retain | `analysis.go:2712` `insertBorrowRetains` | 每个 borrow read 后 `OpRetain`（rc 1→2） |
| 配对 release | `analysis.go:2950` `borrowReleaseValues` | 读回 retain 集合，值死时 `OpRelease` |
| retain lowering | `codegen.go:9045` `emitRetain` | `@vec_retain` → `nolang_rc_retain`（rc==0 视为 borrowed，no-op） |
| release lowering | `codegen.go:9080` `emitRelease` | **`@vec_free`（shallow）** → `nolang_free` |
| drop lowering | `codegen.go:9004` `emitDrop` | `vecElemNeedsDeepFree` → `vecDeepFree`（deep helper） |
| deep helper | `codegen.go:2911` `vecDeepFree` | `rc>1 ⇒ rel 只减计数；rc==1 ⇒ deep 逐元素析构` |
| tier 名单 | `mir.go:292-299` `ownedVecBorrowReadTiers` | `token_tokenizer` / `ast_sql_node` / `parser_sql_parser` 等 17 项 |

### 2.2 失效时序（`t = lexed.tokens` 的 rc 链）

IR 证据：`nodb/tmp/leak-tok-retain.ll:1890-1911`（`vec_retain` → `drop_token_tokenizer` → `vec_free`）。

| # | 操作 | rc | 元素析构？ | 依据 |
|---|---|---|---|---|
| 1 | `tokenize` 内 `nolang_rc_alloc` 建 buffer | 1 | — | IR `nolang_rc_alloc:8769-8780` 写 rc=1、magic=`7957698232306827265` |
| 2 | borrow read + `OpRetain` | 2 | — | `nolang_rc_retain:8795-8799`（rc!=0 ⇒ inc） |
| 3 | `drop lexed` → `__nolang_vec_free_15_0` 见 rc=2 | 1 | **❌ 跳过** | `vecDeepFree` 的 `rel` 分支 `codegen.go:3001-3003` 只调 `nolang_free` |
| 4 | `OpRelease` → generic `@vec_free` → `nolang_free` | 0 | **❌ 跳过** | `codegen.go:9090` + `nolang_free:8840-8847`（减到 0 只 `free(base)`） |

buffer 本身在第 4 步正确释放；**token 元素内的 `text` str buffer 从第 3 步起就无人负责** ⇒ 205 KB 泄漏。
`ast_sql_node.kids` / `select_exec_sort_row` / `db_execution.program` 走同一形状，构成另外三个分配点。

### 2.3 为什么会这样：两处代码各自「正确」，合起来错

- `emitRelease` 的注释（`codegen.go:9063-9079`）明确要求 release 必须 shallow：borrow 的 buffer 属于容器，
  提前 deep free 元素会 double free。这条规则**单独看是对的**。
- `vecDeepFree` 的注释（`codegen.go:2967-2979`）明确把元素析构推迟给「rc 归零的那次 free」。这条规则**单独看也是对的**。
- 但两者之间缺一条 lockstep 契约：**「rc 归零的那次 free」是否知道元素的类型？** 答案是否——
  `emitRelease` 按 `lt == "%vec"` 分派，不读元素 TypeID，因此永远发射 shallow helper。

现有规范文档 `NOLANG-OWNERSHIP-MODEL.md` §2.2 只保证「每个 retain 有配对 release」，
§4.5 的 lockstep 表也没有「元素析构责任」这一行——**缺口正落在规范空白区**。

## 3. 已尝试的修复与失败模式

两次实验均为**可逆改动**（备份 `/tmp/codegen.go.release.bak`，用新 blob key
`142548f2...` 重编实验编译器），已完整回退，两仓库工作区干净。

| 实验 | 改动 | 结果 | 判定 |
|---|---|---|---|
| E1 | `emitRelease` 的 `%vec` 走 deep helper，但以 `vecElemNeedsDeepFree` 作 gate | 泄漏 685K **完全不变** | 无效：`ownedLeafFreeFuncAtDepth` 对 `KindStruct` 返回 `""`（`codegen.go:2458-2471`），gate 把 `[]token` / `[]ast-node` 全排除 |
| E2 | `emitRelease` 的 `%vec` **无条件**走 `vecDeepFree(et, 0)` | 隔离 harness `tok-retain` **RC=0 零泄漏**；完整 query 触发 **LeakSanitizer BUS（`_platform_memmove` UAF）**，3 次稳定复现 | 方向正确但触发 UAF，已回退 |

**E2 的教训**：让最后释放者 deep free 确实补上了缺失的析构，但「最后释放者」在完整 query 中并非总是
`emitRelease` —— borrow_release_test.go:260-265 记录了另一条路径：option 载荷的析构也承担归还引用，
同一 buffer 上可能有多条 rc-aware 释放路径。E2 把 `emitRelease` 单方面改成 deep 破坏了对称，
元素在仍有 alias 时被提前析构。

#### 3.1 UAF 精确定位（2026-12-13 续，前置调查已完成）

用带符号二进制 + lldb 条件断点（`memmove` 且 `$x1 == 坏地址`）抓到真实调用栈与崩溃现场：

- **崩溃帧**：`db_memory_db_execute + 1784`（`db/exec.no:26`），在 vec grow 的 malloc+memcpy 循环里。
- **坏指针来源**：`x1 = 0x6000726f7272`（memcpy 源）。dump 该地址前后内存：

  ```
  0x602000000a68: 01 00 67 6e 61 6c 6f 6e   ← header rc=1, magic="gnalon"(nolang 魔数)
  0x602000000a70: 6e 6f 74 20 61 6e 20 65   ← "not an e"
  0x602000000a78: 72 72 6f 72 00 60 00 00   ← "rror" → 完整文本 "not an error"
  ```

- **结论**：这是一个 `%str-long`（error-message，值 `"not an error"`）的 buffer，其 **data 指针被
  当作 `%vec` 元素数组的遍历指针**——典型的**栈槽类型混淆 UAF**：某个 alloca 槽（如 `v20.s` /
  `v21.s`，本存 borrow 来的 `%vec`）在 E2 的 deep release 后，同一槽位在控制流另一分支被 `%str-long`
  复用；旧 vec 的 release 又读这个槽，把 str 的 data 当元素数组走 grow 循环 ⇒ 读非法地址 BUS。
- **为什么 deep release 触发**：`emitRelease` 的 deep helper 是 rc-aware 的（`rc==1` 走 `deep` 分支），
  但 `db_memory_db_execute` 中 `setfield` 旧值的 deep free（`codegen.go:2966+` 生成的 helper）与
  borrow release **作用在同一 buffer 的不同引用上**，rc 归零的时点被提前。E2 把 6 处 shallow
  `@vec_free` 换成 deep helper（IR 对比：13_0 +2、3_0 +1、8_0 +1；`vec_free` 11→5），
  其中至少一处让某个 alias 槽在仍被读取时被析构。
- **IR 证据**：`/tmp/e2-trace-q.ll`（186731 行，E2 版）；干净基线 `nodb/tmp/leak-ir-final.ll`。
  对照 `db_memory_db_execute` 尾部 `v20.s`/`v21.s` 的 retain→clone→store→deep-release 序列。
- **判定**：UAF 不是「某个元素被多析构一次」这么简单，而是 **deep release 改变了槽位的生命周期，
  使栈槽复用（alloca 别名）暴露为类型混淆**。这解释了为什么 E2 在简单 harness（`tok-retain`）
  完全安全、只在完整 query 的多分支函数里崩溃。

> 该定位把 §4 方案 A/B 的前置条件从「待调查」改为「已确认：任何让 release 承担元素析构的方案
> 都必须处理栈槽复用后的 alias，不能只改 `emitRelease` 一处」。

## 4. 候选方案

按侵入性从低到高排列。A 已实施并通过完整验证；B/C 仍为备选，D 是随时可退回的基线。

| # | 方案 | 改法要点 | 优点 | 主要风险 | 状态 |
|---|---|---|---|---|---|
| A | **静态约束 borrow 生命周期**，让 rc>1 只出现在临时共享窗口 | `demoteOutlivingBorrowReleases` 在 drop 放置后扫描同一 block：`getfield → retain → drop(owner) → release(borrow)` 的读点 demote 成 owned deep copy；`emitRetain` 跳过、`emitRelease` 改走 deep drop。目标：owner 的 drop 永远看到 rc==1 → 走 deep 分支 | 不动运行时 ABI；按读点而非全局 tier 翻转；语义上最贴合「容器是唯一 owner」 | 目前只覆盖同 block、且只有 `OpGetField` 有 per-instruction clone lowering；跨 block 与 `OpIndex` 仍留在原路径 | **已实施并通过验证（§7）** |
| B | **header 增加 pending 位**，把元素析构责任显式传递给最后释放者 | owner drop 在 rc>1 时置 pending 标志而不 deep；最后释放者看到 pending 才逐元素析构。需新增 runtime helper 并让 `nolang_free` 感知元素类型 | 不依赖静态证明；语义完整 | 改 header ABI / runtime；需要函数指针或类型外带；E2 的 UAF 风险仍需先解决 | 未验证，高成本 |
| C | **元素级 rc**：borrow read 时对元素内 owned leaf 也 retain | 让元素 leaf 有自己的 refcount，这样任何释放者 deep free 元素都不会误伤 alias；再放开 E2 | 保持 borrow 语义，不改 header 布局 | 每次 borrow 多一次/多次 inc-dec；`vecDeepClone` / struct clone 都要配套；可能重新引入 round-2 的 13 MB 回归（`mir.go:286-291`） | 未验证，高风险 |
| D | **维持现状，显式记录为已知限制** | README/HISTORY 已标注 4 点为 under investigation | 零风险，已发布状态 | 每次 query 泄漏 137 B，长驻进程会持续增长 | 回退基线（`NOLANG_FIX_BORROW_LIFETIME=0`） |

**结果**：E2 的 UAF 根因定位（§3.1）确认 deep-on-release 会因栈槽复用触发类型混淆，这是所有
「最后释放者 deep」类方案（B/C）的共同前置风险。方案 A 不碰 release 的 deep/shallow 语义，
已通过完整验证并成为当前实现；B/C 只有在把 demote 扩到跨 block / `OpIndex` 且能证明安全后才需要。
D 仍是随时可退回的基线。

## 5. 验证矩阵（已全部通过）

| 层次 | 命令 / 判据 | 实测结果 |
|---|---|---|
| 隔离回归 | `NOLANG_LEAK_DETECT=1 <compiler> build -o /tmp/t nodb/tmp/leak-tok-retain.no` | RC=0，205,000 B / 10,000 allocs → 0 / 0 |
| 空串回归 | 5000 次 `''.to-upper()` | 80,000 B / 5,000 allocs → 0 / 0 |
| 完整泄漏 | 同上编 `nodb/tmp/leak-query-v062.no` | 685,000 / 25,000 → **0 / 0**，连续 3 次 RC=0 |
| UAF 门禁 | 完整 query 无 `AddressSanitizer: BUS` / `heap-use-after-free` / `double-free` | 3 次运行均无 ASan/LSan 报告 |
| 单元测试 | `make test`（全仓）；新增 `borrow_lifetime_demote_test.go` | 全绿，含 `borrow_release` / `mixed_clone_move_src` / `nodb_leaf_vec_tier` |
| 竞态 | `go test -race -count=3 ./mir/...` | 零竞态 |
| A/B 语料 | 273 个 `.no` 文件，v0.4.63 编译产物 vs 新编译器，比较 rc + stdout hash | 仅 `tests/number.no`、`tests/number-3.no` 两处已知不稳定输出；`index-compare.no` 曾因误 demote `OpIndex` 回归，收窄范围后消失 |
| 端到端 gate | `make -C nodb test-nosql NO=<compiler> SQLITE=/usr/bin/sqlite3` | RC=0；vet 0 errors / 5 warnings / 175 hints；canonical fixtures passed |
| 发布 | 需用户逐条确认后才可以 commit / tag / push；禁止 `git add -A` | **未发布**：仅有本地工作区改动，无 commit / tag / push |

## 6. 未决问题

1. **E2 的 UAF 精确 alias 链 —— 已定位（§3.1）**：崩溃在 `db_memory_db_execute`，
   deep release 改变槽位生命周期后，alloca 栈槽（vec）被 str（`"not an error"`）复用，
   旧 vec 的 release 把 str 的 data 当元素数组遍历 ⇒ 类型混淆 BUS。option 载荷析构不是唯一例外。
2. **规范交叉引用（已回填）**：`NOLANG-OWNERSHIP-MODEL.md` §4.3 与 §4.5 已改为「已修（方案 A）」，
   并交叉引用本文件的 §7 与新的观测值。
3. **是否值得修 —— 已决定并实施**：方案 A 只改编译期判定、不动运行时 ABI/header，代价是每个受影响读点
   一次 deep clone；实测 nodb 完整 query 归零，端到端 gate 与 273 文件 A/B 均无回归，因此已修。

## 7. 方案 A 实施记录

| 文件 | 改动 |
|---|---|
| `src/mir/mir.go` | `Inst.DemotedBorrow`：per-instruction 事实，标记读点已被 demote |
| `src/mir/analysis.go` | `demoteOutlivingBorrowReleases`：drop 放置后扫描同 block 的 `getfield → retain → drop(owner) → release`；给三处指令打标。`isBorrowRead` 同步把标记视为 owned clone。诊断开关 `NOLANG_MIR_DEMOTE_DEBUG=1`，kill switch `NOLANG_FIX_BORROW_LIFETIME=0` |
| `src/mir/codegen.go` | `emitGetField` 对标记点强制 deep clone；`emitRetain` 跳过；`emitRelease` 改走 `emitDrop`。`vecElemNeedsDeepFree` 补上 `[]struct`（`vecElemStructKey`）分支，与 `vecDeepClone` / `vecDeepFree` 对齐 |
| `src/mir/builtin_bytes_batch.go` | `str-from-bytes-copy`：按运行期 `n==0` 分支，`n==0` 直接给出 `i8* null`，不再调用 `@nolang_rc_alloc(0)` 产生无人可释放的 16 字节 header |
| `src/mir/borrow_lifetime_demote_test.go` | 新回归：确认 demote 标记、retain 抑制、deep free 路径 |

**边界与未来工作**：当前 demote 只覆盖同一 block 且只有 `OpGetField` 有 clone lowering。
`OpIndex` / `OpEnumField` 的同类长期借用仍走原路径——早期版本曾误 demote `OpIndex`，
在 `tests/index-compare.no` 上触发 SIGTRAP，收窄后消失。若要扩大覆盖，必须先给这些 emitter
加上同样的 per-instruction clone，并给出跨 block liveness / 支配证明，再重跑 §5 全部门禁。
