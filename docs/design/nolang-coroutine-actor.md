# 协程与 Actor：声明式实体（`coroutine` / `actor`）

> 🔴 **本文已整体退场（2026-12-10）。** `#{actor}`、方法即消息、`actor.*`、实体模板
> （`pool = actor(...)`）、`coroutine({ ... })` 配置折叠、`ac h { it.meta = ... }` 四个
> 旧形状全部由 parser 报错关闭；`ac` 只剩 `ac worker(ep)` / `ac { ... }`。
> **2026-12-10 追加：关键字 `ac` 已改名 `pr`（它起的是子进程，不是 Actor）；
> 本文及下文所有 `ac ...` 请读作 `pr ...`，文中举例保留当年写法。** 当前正典是
> **`docs/design/nolang-ipc-task.md`**（任务 = 协程 / 进程 + 一条 `ipc` 字节通道）。
> 本文只作为**历史实现**保留：读 §3–§7 之前先记住，那些语法现在一个都写不出来。
>
> 🔴 **2026-12-10 C 阶段：协程侧只开放匿名形态 `co work(ch)` / `co { ... }`。**
> 具名 `co <name>` 由 parser 报 `c0nm1a1a`；`coroutine(...)` 配置**整个退场**，报
> 配置 struct / 构造器 / 别名一并删除（旧写法现在是未定义标识符）；timeout 改由
> **`#{timeout = <毫秒>}` 行注解**挂在 `co` 语句上表达，per-spawn 写 deadline，
> 由 `cancelled()` 协作式观察。本文下文描述的是已退场设计与原始提案，读的时候
> 记住「这里写的 coroutine(...) 语法现在一个都用不了」。
>
> 状态：**历史实现记录**（§1–§7 的语法现在一个都写不出来）。当前正典是
> `docs/design/nolang-ipc-task.md`：四个语法形状 + 一条 `ipc` 通道。
>
> 🔴 **2026-12-09 协程配置形态（历史，C 阶段已整体删除）**：`coroutine` 不再是 parser
> 的实体模板特例，一度改成 `src/std/async.no` 里的真 struct + 构造器，配置按字面量
> 折叠。具名 `co` 退场后配置失去附着点，折叠代码也已删除：
>
> ```no
> ; 以下写法现在报 c0nm1a1a，仅作历史形状存档
> FEED = coroutine({ timeout: 5000 })   ; 花括号裸 Shape，编译期按形参补类型
> awy {
>     co FEED work(ch)                  ; FEED 既是任务名也是策略来源
> }
> ```
>
> - 构造器的**唯一形参是一个 struct**。`{ timeout: 5000 }` 是裸 Shape，编译器按
>   形参补出 `async.coroutine-opts` 类型（显式写 `async.coroutine-opts{...}` 也接受）。
> - 去掉 `name`（名字就是绑定名）；新增 `timeout`（毫秒，0 = 不限，协作式）。
> - **`cancel-on-leave` 已移除**：实测它会在组尾 await **之前** `cancel`，把还没轮到
>   的任务直接丢掉（编译/vet 零诊断、通道静默为空）。现在组尾只 await。
> - 配置可写在**顶层或任意块内**（含 `awy { ... }`、函数体）。写在组内时
>   `feed` 是组内局部绑定，按四档规则**可以小写**。折叠按**就近作用域**取：
>   同层有同名配置取同层的，没有再回退顶层；两个组各写一个 `feed` 不串台
>   （回归 `src/parser/coro_config_scope_test.go`）。相关运行期测试档随语法
>   禁用一并移除，内部实现仍由 parser 层测试钉住。
> - `co <name>` 的 name 曾必须解析到某个作用域里的 `coroutine(...)` 绑定，否则
>   `c0name1x`；这条路径已随配置折叠删除，`c0name1x` 仍在 i18n 目录里但无调用点。
> - `actor(...)` 模板同样已退场（`entgone1`）；阶段 2 不再迁移。细节见
>   `.agents/plans/coroutine-struct-config.md`（已标注为历史）。

## 0. 一句话

把 `co` / `ac` 从「就地写一段代码」升级为「**先声明一个可配置的实体，再在 `awy` 组里实例化**」，
同时保住两条原有硬约束：**不是值（不逃逸）**、**组尾统一回收**。

## 1. 现状的三个缺口

| 现状 | 缺口 |
|---|---|
| `co f(x)` / `co { ... }` | 没有名字、没有配置。想让任务带超时只能手写 deadline，而组内任何非 `co` 语句都是 barrier，手写时机不对就白写 |
| `ac h = T{...}` | 初始状态挤在 spawn 实参里，`register` / `name` / `call-timeout-ms` 这些 `opts` 字段无处安放 |
| 两者 | 形状不对称：`co` 无名字，`ac` 有名字却没有配置块 |

## 2. 目标形态

```no
; ── 声明（顶层，编译期消费） ──────────────────────────────
; §2 是原始提案；协程侧最终形态见文首 2026-12-09 横幅
pool = actor(
    meta = ctr{ n: 0 },
    register = 'pool',
    call-timeout-ms = 5000,
)

; ── 实例化（只在 awy 组内） ──────────────────────────────
awy {
    co feed { ... }          ; 用模板 feed 起一个协程（名字 = 模板名）
    co j work(ch)            ; 名字 j + 调用 work
    co k { ... }             ; 名字 k + 匿名块

    ac w pool { }            ; 用模板 pool 起一个 Actor（块内只写覆盖）
    ac h {                   ; 就地声明：块内给 meta 与 opts
        it.meta = ctr{ n: 0 }
        it.register('pool2')
    }
}
```

**为什么声明要放在顶层**：配置项（`timeout`、`register` 等）全部是
**编译期常量**——它们决定生成什么代码（spawn 点写不写 deadline）、填什么 `opts`
字面量，不是运行期开关。做成顶层声明让它一次性求值、可被多个组复用、可被
`no vet` 单独检查。

**为什么 `actor` 不是新关键字**：`actor` 已是 std 模块名（`actor.spawn`）。声明形式靠
**上下文判定**：只在「语句开头、`IDENT = actor (`」时成立（`ac` 用同一条先例）。
`coroutine` 目前没有被占用，但走同一条规则，避免以后再撞名。

## 2.1 兼容：默认配置简写必须继续可用

语法升级不能把既有写法变成错误。四条简写全部保留：

| 写法 | 含义 | 状态 |
|---|---|---|
| `co { }` / `co j { }` | 空块任务（立刻返回，组尾照常 await） | ✅ 合法 |
| `co w(1)` / `co j w(1)` | 匿名 / 具名地调一个现成函数 | ✅ 合法 |
| `ac h = ctr{ n: 0 }` / `ac ctr{ n: 0 }` | 旧形态：只给状态，其余全默认 | ✅ 合法（等价 `ac h { it.meta = ... }`，且**不生成** opts 实参） |
| `ac w pool { }` | 用模板、零覆盖 | ✅ 合法 |

**唯一的空块歧义**：`ac IDENT { }`。它既可能读成「名字 + 空配置块」，也可能读成旧无名形态
「状态字面量 `IDENT{}`」——两者 token 序列完全同形，没有第三种信息可分。定调：
**空块一律当配置块**。理由：

- 配置块是本轮主语法，旧无名形态是兼容垫片；
- 按旧形态解释会**静默** spawn 一个空状态 actor（`ctr{}` 本身是合法字面量），写错零提示；
- 按配置块解释会报 `E_AC_NO_META`（`accfg01b`），错得响亮、改法明确。

想 spawn 一个空状态的无名 actor，写法是 `ac { it.meta = ctr{} }`（显式给 meta），不受影响。

**旧形态的「来源写法」不留痕**：`ac h = ctr{...}` 与 `ac h { it.meta = ... }` 降糖到同一个 AST 节点，
所以 `no fmt` 会把前者印成后者。需要钉「旧写法仍然解析得动」的断言只能放在 parser 单测里
（`src/parser/actor_legacy_test.go`），`.no` 语料只能钉降糖后的行为。

验证落点：

- `src/parser/actor_legacy_test.go` —— 旧形态解析 + 只生成一个实参；
- `src/parser/actor_config_errors_test.go` —— 每条配置诊断各一条，外加「简写零诊断」对照组；
- `tests/actor-ac.no` `t-ac-co` —— `co { }` + 同组 `ac`，通道值到达；
- `tests/actor-ac.no` `t-ac-template-empty` / `t-ac-legacy` / `t-ac-legacy-anon`。

## 3. `it` 的语义

| 位置 | `it` 是什么 | 生命周期 | 能做什么 |
|---|---|---|---|
| `ac` 配置块 | **建造器**（尚未 spawn 的实体配置面） | 块执行期间 | `it.meta = T{...}`、`it.<opts 字段> = v` / `it.<opts 字段>(v)` |
| `co` 块内 | 本任务句柄（组内） | 组内 | `it.cancel()` / 传给别人 |
| 方法体 | 接收者（等价 `.`） | 调用期间 | 既有语义，不变 |

**`ac` 块为什么在 spawn 之前执行**：状态必须在 fork 前序列化给子进程。若块在 spawn
之后执行，`it.meta = ...` 就变成「父进程改子进程状态」，要新增一条状态设置协议和子进程
侧的应用逻辑，代价远大于收益。配置块的定位是**把 `actor.spawn(v, opts)` 的两个实参
拆成可读的键值写法**，不是运行期控制器。

**块内只允许配置语句**。出现其它语句（`if`、`x = 1`、`it.add(1)`）一律编译错误
（`E_AC_CONFIG_ONLY`）：块不是一个作用域，是一个字面量的另一种拼法。
`it.add(1)` 这种「spawn 前后发消息」的需求，用块外 `h.add(1)` 表达。

## 4. 配置白名单

未知名直接报错（`E_ENTITY_UNKNOWN_CONFIG`）。理由与 `opts` 一致：**写了却被静默忽略**
比**字段不存在编译失败**难查得多。

### `coroutine(...)`

最终形态（覆盖下表的设计原案）：唯一形参是 struct，调用点写裸 Shape：

```no
FEED = coroutine({ timeout: 5000 })
```

| 键 | 类型 | 默认 | 语义 |
|---|---|---|---|
| `timeout` | i64 | `0` | 毫秒；0 = 不限。到期后 `cancelled()` 返回 true，任务自行检查退出 |
| `name` | str | 绑定名 | **已移除**：名字就是顶层绑定名 |
| `cancel-on-leave` | bool | `false` | **已移除**（2026-12-09）：组尾只 await，不再 cancel |
| `stack-bytes` | i64 | 0 | 保留（协程栈上限，0 = 默认），当前未实现 |

### `actor(...)`

键与 `src/std/actor.no` 的 `opts` **一一对应**，只多一个 `meta`：

| 键 | 类型 | 语义 |
|---|---|---|
| `meta` | `T{...}` | **必需**（无模板时）。既是初始状态，也是 Actor 类型来源 |
| `name` | str | 诊断名（P5 才进日志，现在写不生效、也不报错） |
| `call-timeout-ms` | i64 | call 逾时（已生效） |
| `addr` / `at` | str | 独立节点 / 远端 spawn（P5，现在写不生效、也不报错） |
| `register` | str | 注册中心名（P6，同上） |

> ⚠️ `mailbox-bytes` / `env` / `dir` 在 `actor.opts` 里**已声明但运行时从不读**，
> 写进 `ac` 块（`it.mailbox-bytes(1<<20)`）会被 checker 报 `aopt1a1a` 并拒绝编译。
> 三档划分见 `docs/design/nolang-actor.md` §2.3。

`meta` 与其它键的差别：它决定 **Actor 类型**，因此必须是结构体字面量，且不允许被
`it.<键>(v)` 方法形式写（只能是 `it.meta = T{...}`）。

## 5. 降糖

### 5.1 `co` 具名

```no
co j work(ch)
⇒  j = run work-async(ch)
   …组内其它语句…
   awy j                      ; 组尾
```

`j` 在 HIR 里就是 `KLet{ j, KRun{ call } }`——与现有匿名降糖（`__agN = run ...`）
**同一个节点形状**，只差名字来源。这也意味着 `j` 的类型不进入任何结果位：`co` 仍然
不产生值，`j` 只是句柄的名字，**用户代码里不可引用**（引用即未定义）。需要取消就写
配置，不写 `cancel(j)`。

> 为什么不让用户引用：让 `j` 可见就要把它塞进 checker 的变量表、赋予 `*i8` 类型、
> 并处理「barrier 先 await 再 cancel」这个必然失效的组合。收益（手写 cancel）与代价
> （类型系统 + 语义陷阱）不成比例。2026-12-09 起连配置取消也移除了 —— 见下。

### 5.2 组尾：只等，不取消

```no
FEED = coroutine({ timeout: 5000 })

awy {
    co FEED { ... }
}
⇒  __ag0 = run __co0-async()
   __set-timeout(__ag0, 5000)    ; spawn 点写 deadline（仅 timeout > 0）
   awy __ag0                     ; 组尾，等到任务真正结束
```

曾经有 `cancel-on-leave`：组尾 await **之前**插一条 `cancel(h)`。实测这是个陷阱 ——
任务还没轮到执行就被取消，通道静默为空，编译与 vet 全程零诊断（标准库测试里必须
加一条 barrier 语句先 await 才能避免）。2026-12-09 移除；`awy` 的语义收敛为
「等全部子任务真正结束」，超时改为 `deadline` + 任务内协作式 `cancelled()` 检查。
HIR 形状回归见 `src/hir/group_tail_await_test.go`。

### 5.3 `ac` 配置块

```no
ac h {
    it.meta = ctr{ n: 0 }
    it.register('pool')
    it.call-timeout-ms = 5000
}
⇒  h = actor.spawn(ctr{ n: 0 }, opts{ register: 'pool', call-timeout-ms: 5000 })
    …块外剩余语句…
    __ac0a = h
    __ac0c, __ac0k = actor.stop(__ac0a)      ; 组尾
```

块在降糖期**消失**：它的每一条语句都被翻译成 `actor.spawn` 的一个实参。这不是运行时
容器，不存在「块先执行」的中间状态。

### 5.4 `ac` 用模板

```no
ac w pool { }                            ; 全部沿用模板
ac v pool { it.register('pool2') }       ; 逐项覆盖
```

无块 ⇒ 空覆盖；有块 ⇒ 块内键覆盖模板同名键，**未提及的键沿用模板**。`meta` 在模板里
已给，块内可省略；块内再写 `it.meta` 即覆盖。

## 6. 逃逸与作用域

`awy` 组内 `ac` / `co` 绑定的名字，在降糖时 alpha 重命名为 `__ag<N>_<原名>`，
并把组内**所有**该名字的引用同步改写。效果：

- 组内仍可写 `h.add(1)`（名字一致）；
- 组外写 `k = h` 变成「未定义标识符」，报错落在用户真正写错的那一行：
  `'h' is not defined`（`4bek3xc6`）；
- 不需要 checker 支持块作用域（它现在并不支持，`IsAwaitGroup` 在 checker 里根本没被读到）。

**2026-12-08 落地**（P6），实现在 `Parser.renameGroupBindings`，由
`expandActorSpawns` 在**展开之前**调用 —— 顺序不能反：展开按 `as.Name` 生成
`h = actor.spawn(...)`，先改名才能让绑定与改写后的引用指向同一个标识符。

三条不变量（都有单测钉）：

| 不变量 | 为什么 |
|---|---|
| 嵌套组各拿一个前缀 | 外层先改一遍、内层再包一层会得到 `__ag2___ag1_h`。判定「嵌套组自己声明的名字」= 遮蔽，对外层不是引用 ⇒ 不进映射（`declaredNames` 覆盖 `ActorSpawnStatement` / `CoExpression`） |
| 块内另声明同名局部 ⇒ 停下 | `{ h i64 = 7; z = h }` 里的 `h` 是新变量，改了就是张冠李戴。只看直接子语句的 `LetStatement` / 多赋值目标 / `FunctionDefinition`，估宽（宁可少改） |
| 组外同名局部照常可见 | 重命名改的是「组里那个绑定」，不是按名字全局改。`awy { ac h {} } h i64 = 5` 里后面那个 `h` 完全正常 |

**已知残余（与本设计无关的第三方缺口）**：点号调用形态 `k = h.add(1)` 报的是
`unknown callee h.add`（MIR 的 `m1rcg000`），不是 `'h' is not defined`。原因是
checker 的 `checkUndefinedVarsInExpr` 对 `*DotExpression` 整支跳过（接收者可能是
模块名／结构体名／类型名，见 checker.go:10509 的注释）。同一个缺口在改动前就存在
（`k = zz.add(1)` 报一样的文案），要修它得先让 checker 有一张「已知命名空间」表
（模块名 + 结构体名 + 枚举/联合名 + 泛型参数），属于独立改造，不挂在 P6 上。

模板名（`feed` / `pool`）是普通顶层绑定，可见范围正常，不参与重命名。

## 7. 与 `actor.spawn` / `run` 的关系

| 语法 | 降糖目标 | 用户是否该直接用 |
|---|---|---|
| `ac` | `actor.spawn` + `actor.stop` | ✅ 唯一推荐入口 |
| `co` | `run` + `awy` | ✅ 唯一推荐入口 |
| `actor.spawn` | 运行时 | ❌ 内部/逃生口，句柄会逃逸 |
| `run` / `awy` | MIR 原语 | ❌ 内部 |

保留 `actor.spawn` 的理由：编译器生成的 `actor_spawn_T` 包装直接调用它，且测试要能在
协议层单独验证 spawn/stop；不是给用户日常用的。

## 8. 阶段

| 阶段 | 内容 | 验收 |
|---|---|---|
| P0 | AST + parser：`co <name>` 两形态、`ac <name> [<template>] { ... }`、`IDENT = coroutine(...)` / `IDENT = actor(...)`、默认配置简写（历史形态） | ⏸ 语法已禁；AST 节点与 parser 测试仍在，见 `src/parser/coro_config_scope_test.go` |
| P1 | `co` 具名降糖（HIR `spawnable` 认 `KLet`，`spawn` 复用名字） | ⏸ 语法禁用（`c0nm1a1a`）；AST 形状保留便于内部测试 |
| P2 | timeout deadline；组尾只 await | ✅ `#{timeout = <ms>}` 行注解挂 `co` 上 → spawn 点 `__set-timeout`；组尾只 await 由 `src/hir/group_tail_await_test.go` 钉住（含注解变体） |
| P3 | `ac` 配置块降糖（`it.*` → `opts` 字面量） | ⏸ 配置块已退场（`acform01`）；现行 `ac` 两形态见 `tests/ac-basic.no` / `ac-block.no` / `ac-capture.no` |
| P4 | `actor` 模板表 + 逐项覆盖 + 空块（零覆盖） | ⏸ 模板已退场（`entgone1`） |
| P5 | `it` 绑定（`co` 块内句柄） | ⬜ 需 HIR 注入 |
| P6 | alpha 重命名（组外不可见） | ✅ `src/parser/group_binding_scope_test.go` + `src/checker/group_binding_escape_test.go` |
| P7 | `stack-bytes`、P5/P6 的运行时项 | ⬜ 跟随 actor 文档阶段 |

## 9. 错误码

| 码 | i18n id | 触发 |
|---|---|---|
| `E_AC_OUTSIDE_GROUP` | `acgrp01a` | `ac` 不在 `awy` 组内 |
| `E_AC_CONFIG_ONLY` | `accfg01a` | `ac` 块内出现非配置语句 |
| `E_AC_NO_META` | `accfg01b` | 无模板且块内没有 `it.meta` |
| `E_AC_META_NOT_LITERAL` | `accfg01c` | `it.meta` 用了 call 形式（`it.meta(T{...})`） |
| `E_AC_META_NOT_LITERAL` | `accfg01d` | `it.meta = <非字面量>`（含 `it.meta = ctr()`） |
| `E_AC_NO_CONFIG` | `accfg01k` | 模板名之后缺配置块（`ac w pool` 后面没有 `{`） |
| `E_AC_NO_CONFIG` | `accfg01l` | 名字之后既无配置块也无状态字面量（`ac h 5`） |
| `E_AC_CONFIG_ONLY` | `accfg01e`–`accfg01j` | 配置项本身的形状错（缺 `.`、缺键、既非 `=` 也非 `(`、call 形式实参个数 ≠ 1、`it.meta` 重复） |
| `E_ENTITY_UNKNOWN_CONFIG` | `entcfg1b`–`entcfg1d` | actor 模板里出现白名单外的键 / 缺 `=`（协程配置不在此列） |
| `E_COROUTINE_CONFIG` | `c0cfg1a1`–`c0cfg1a6` | `coroutine(...)` 参数个数 / Shape 形态 / 未知字段 / timeout 非整数字面量 / 负数 |
| `E_ENTITY_UNKNOWN_TEMPLATE` | `entmiss1` | 模板名不存在，或把 `coroutine` 模板给了 `ac`（`entkind1`） |
| `E_ENTITY_DUP` | `entdup01` | 同一声明位置重复声明同名模板 |
| `E_CO_NAME_CONFLICT` | `c0name1a` | `co <name>` 与组内已有绑定同名（内部路径） |
| `E_CO_NAMED_DISABLED` | `c0nm1a1a` | 🔴 具名 `co <name> ...` 已禁用；用 `co f(...)` / `co { ... }`，结果走通道 |

`E_AC_NO_CONFIG` 原先与 `E_AC_META_NOT_LITERAL` 共用 `accfg01d`，两套文案撞在一个 i18n 键上，
2026-12-07 拆开；2026-12-08 又拆一次：`ac w pool`（模板后缺块）与 `ac h 5`（缺块或无字面量）
文案不同却共用 `accfg01k`，`msgscan` 报 `maps to two different texts`，现分作 `accfg01k` / `accfg01l`。

⚠️ **message id 必须是 8 位 base36**（`TestEveryIDWellFormed`）。这批 `ac*` / `ent*` 诊断原先
写的是 7 位（`accfg1a`、`aclit1a`、`acname1`、`entdup1`…），`make test` 的 i18n 门禁会拒；
已于 2026-12-08 统一补 `0` 成 8 位（`accfg01a`、`aclit01a`、`acname01`、`entdup01`）。

## 10. 未决

1. `co` 块内 `it`（P5）：需要 HIR 层注入绑定（parser 不知道当前是哪个任务）。
2. `ac` 块内是否允许引用模板以外的表达式（如 `it.register(prefix - '-x')`）：
   当前设计**允许**——配置值是普通表达式，在父进程侧求值一次。这条要写进测试。
3. `coroutine` 的 `stack-bytes` 在栈less 协程模型下语义未定，先只做「接受并校验」。
