---
name: NOLANG-ACTOR
overview: Actor 模型设计——actor.spawn 自动 fork+exec 子进程、自动建立匿名 UDS 链路、方法调用自动降糖为消息；进程树即监督树即路由树；可选节点地址 + 注册中心把同一套句柄与路由延伸到多机，业务代码看不到进程、socket、网络地址。
date: 2026-12-06
status: draft
relates: nolang-coro.md（协程 = 进程内的并发单位）、NOLANG-OWNERSHIP-MODEL.md（跨进程不共享内存）
---

> 🔴 **已整体退场（2026-12-10）**：Actor 模型（`actor.spawn`、方法即消息、节点路由、
> 实体模板）全部删除，入口改为协程/进程 + `ipc`，正典见 `docs/design/nolang-ipc-task.md`。
> 本文保留为历史设计记录；其中的 `ac` 关键字现已改名 `pr`，读作 `pr` 即可。

# Nolang Actor 模型 — 设计

> **一句话目标**：用户写 Actor 业务，只写 `actor.spawn(状态)` 和 `h.方法(参数)`；
> 运行时自动 fork+exec 子进程、自动建 IPC 链路、自动序列化、自动路由、自动监督。
> 业务代码里没有 `fork`、没有 `socket`、没有 `waitpid`、没有 `encode`。
>
> **一句话模型**：**进程是并行单位，协程是并发单位，消息是唯一交互方式**。
> 每个 Actor 是一个 OS 进程（内部仍是单线程 + 现有 `awy`/`co` 协程）；
> 多核来自多进程，进程内保持零锁、顺序可断言。
>
> 本文是**前向设计**（draft），不是实施记录。落地后按 `nolang-coro.md` 的体例改写为不变量清单。

---

## 0. 一页摘要

| 维度 | 决策 | 理由 |
|---|---|---|
| 隔离单位 | **OS 进程**（不是线程） | 崩溃不传染、无数据竞争、无需锁；Nolang 无 GC，进程退出即归还全部内存 |
| 并发单位 | 进程内**协程**（现有 `awy`/`co`） | 复用已验证的无栈协程；Actor 内仍单线程，顺序可断言 |
| 启动方式 | **fork + exec 自身** | 地址空间干净、无 fd 泄漏、重启即全新进程；比纯 fork 可预测 |
| IPC 传输 | **匿名 AF_UNIX `socketpair`**（父子直连） | 无路径命名/清理/权限/长度限制；UDS 家族但不需要文件系统 |
| 拓扑 | **进程树 = 监督树 = 路由树**；跨机时在树顶叠加一层节点网关 | 层级 id 前缀路由，无中心 broker、无路由表、无单点 |
| 调用形态 | 有返回值 = 同步 call；无返回值 = 异步 cast | 与 `co` 的 `c0retval` 规则同构；FIFO 保证可组合 |
| 状态传递 | **序列化拷贝**（不共享内存） | 与「无 GC + 作用域销毁」一致；共享内存留作大消息优化 |
| 分布式 | **可选节点地址 + 注册中心**，句柄与调用形态不变 | 不写网络配置 = 纯单机零开销；写了就多机，业务代码一行不改 |
| 句柄 | `actor[T] = { id u64, pid u32, gen u32, node u32, tmo u32 }` | 24 字节、可放进消息；`node == 0` 即本地，跨机不需要第二种句柄；`gen` 兼作能力令牌；`pid` 只在本进程 fork 出来的句柄上非 0，用于 `actor.stop` / `actor.wait` 回收；`tmo` 是 call 逾时（0 = 不限），由 `actor.opts{call-timeout-ms}` 决定 |

**四条不变量**（实现与评审都以此为准）：

- **A1 单写者**：一个 Actor 的状态只被它自己的进程写。跨进程只有消息，没有共享可变内存。
- **A2 树内可达**：任意 Actor 能到达任意 Actor（上行到公共祖先再下行），不需要路由表；
  注册中心只用于**发现**，永远不在路由路径上。
- **A3 顺序局部性**：同一对发送者/接收者之间 FIFO；跨发送者无顺序保证。
- **A4 节点可失效**：跨节点调用随时可能因分区失败，一律以 `option` 返回；一个节点失联不影响其它节点。

---

## 1. 目标与非目标

### 1.1 目标

1. **业务无感**：`actor.spawn` 之后，`h.m(args)` 读起来就是一次普通方法调用。
2. **默认安全**：Actor 崩溃只死一个进程；调用失败以 `option` 返回，不静默、不 UB。
3. **默认并行**：spawn N 个 Actor 就吃 N 核，不需要用户写线程池、不需要调 `num-cpu`。
4. **与现有语义同构**：`co` 的「只启动过程、不产生值」、option 的错误面、作用域销毁，全部沿用。
5. **可诊断**：每个 Actor 有稳定 id 与可读名字；崩溃、超时、死锁都有明确报错，不靠猜。
6. **可平滑分布式**：同一份代码，加一行 `actor.node(...)` 就从单机变多机；句柄、方法调用、监督语义完全不变。
   分布式是**配置**而不是**重写**。

### 1.2 非目标（v1 明确不做）

| 不做 | 原因 / 替代 |
|---|---|
| 自动分片 / 一致性哈希 / 分布式事务 | 注册中心只做「名字 → 地址」，不做数据分片；分片是业务决策，不该由运行时替用户猜 |
| 跨机共享内存 | 共享内存只限同机（§9 P4）；跨机一律拷贝，否则要跨机引用计数 = 自建分布式 GC |
| 跨机消息重放 | 分区期间丢失的 cast 不补发（at-most-once）；要可靠投递就在业务层做 ack |
| 热升级 / 滚动重启 | 同一棵树的 Actor 必须同一二进制；握手校验 build 指纹，不匹配拒绝连接 |
| Actor 内抢占式调度 | 沿用协作式；长阻塞调用会冻结该 Actor（见 §8 泄漏点） |
| Windows v1 支持 | 传输层抽象成 `actor.transport`，Phase 7 用命名管道 + `WSAPoll` 补 |

---

## 2. 语言表面

### 2.1 声明：普通 struct + 一个注解

```no
; 状态就是普通结构体；注解把它标记为「可被 spawn 的 Actor」
#{actor}
counter {
    n i64
    step i64
}
```

- `#{actor}` 是**唯一**新增的注解，不加关键字、不改语句形态。
- 该类型的**所有实例方法**（`类型名.方法名 = (参数) (结果)` 形式，接收者 `self` 隐式，
  与 `bigint.cmp` 等既有方法同形）自动成为**消息**。
- 该类型仍可当普通结构体用：`c = counter{n: 0}` 然后 `c.inc(1)` 是本地调用。
  → **Actor 可以像普通对象一样单元测试**，不需要起进程。

三个**保留方法名**（不是消息，由运行时调用）：

| 名字 | 时机 | 签名 |
|---|---|---|
| `init` | 子进程解码状态之后、进入消息循环之前 | `() (self)` |
| `on-stop` | 收到优雅停止、即将退出时 | `() (self)` |
| `on-down` | 某个子 Actor 退出时（在父进程里调用） | `(id u64, kind actor.exit-kind, code i64) (self)` |

### 2.2 方法即消息

```no
; 无返回值 ⇒ cast：投递即返回，不等回执
; 写 self 字段的方法必须在**结果位**声明 `(self)`（Nolang 的接收者可写标记）
counter.inc = (by i64) (self) {
    k = .n + by: {
        ok -> it

        -> 0
    }
    .n = k
}

; 有返回值 ⇒ call：同步请求/应答，阻塞到拿到结果
counter.get = () (v i64) {
    v = .n
}
```

判据与 `co` 完全一致：**看有没有宣告结果参数**——但 `(self)` 是「可写接收者」标记，
**不是结果**，所以它不把方法变成 call。

| 写法 | 语义 | 返回值 |
|---|---|---|
| `co f(args)` | 同进程协程，组尾 join | 无（`c0retval` 拒绝有结果的被调者） |
| `h.m(args)`，`m` 只有 `(self)` 或无结果 | 跨进程 cast | 无 |
| `h.m(args)`，`m` 有非 `self` 的结果 | 跨进程 call | 每个结果包一层 `?T` |

**为什么 call 的结果是 `?T`**：远程调用会失败（对端崩溃、超时、链路断）。语言既有约定是
「会失败的操作返回 option」（`x + 1`、`a[i]`、`fs.open`），远程调用没有理由例外。
失败时**所有结果同时为 `nil`/`err`**，不会出现「一半成功」。

### 2.3 spawn / 调用 / 生命周期

```no
; 以下片段位于一个带 ?T 结果参数的函数内（`?=` 的可用条件之一）
; spawn：参数是「初始状态」，返回句柄
h ?actor[counter] = actor.spawn(counter{n: 0, step: 1})

; 同一个发送者到同一个接收者 FIFO ⇒ cast 之后再 call，读到的一定是更新后的值
h.inc(3)
h.inc(4)
v ?= h.get()                 ; v == 7

; 生命周期与元信息一律走模块函数，不占用 Actor 的方法命名空间
id  = actor.id(h)            ; u64
node = actor.node-of(h)      ; u32，0 = 本节点
yes = actor.alive(h)         ; bool
me  = actor.self()           ; 在 Actor 方法内：自身句柄，型别就是 actor[本类型]
actor.stop(h)                ; 优雅停止：排空信箱 → on-stop → exit(0)
actor.kill(h)                ; SIGKILL
code = actor.wait(h)         ; 阻塞到子进程退出，返回退出码
actor.sync(h)                ; 屏障：等此前所有 cast 都被处理完
actor.wait-forever()         ; 服务型 main：阻塞到 SIGTERM/SIGINT，再级联优雅停止
```

> **设计要点**：`h.stop()` 这种写法很诱人，但会与用户自己的 `stop` 消息冲突。
> 把生命周期全部收进 `actor.*` 命名空间，Actor 的方法名 100% 归用户所有。

spawn 选项（零值 = 用默认值，沿用 `process.cmdopts` 的风格）：

```no
; 同上，函数需有 ?T 结果参数
o = actor.opts{
    call-timeout-ms: 0,      ; 0 = 默认 30000；-1 = 不限
    restart: actor.restart.never,    ; never / on-failure
    restart-max: 5,

    name: 'db',              ; P5：诊断用名字
    addr: '',                ; P5：非空 ⇒ 这个 Actor 成为独立节点，监听此地址（§2.7）
    at: '',                  ; P5：非空 ⇒ 在远端节点上 spawn（与 addr 互斥）
    register: '',            ; P6：非空 ⇒ 以该名字注册到 actor.node 配的注册中心
}
h ?= actor.spawn(counter{n: 0}, o)
```

后四个字段默认空串 = 不启用任何网络行为，**零开销**（不 bind、不 connect、不注册）。

**字段分三档**（2026-12-08 定，判据是 checker 的 `ValidateActorOpts`，
见 `src/checker/actor_opts.go`）：

| 档 | 字段 | 行为 |
|---|---|---|
| 已生效 | `call-timeout-ms` / `restart` / `restart-max` / `at` / `addr` | 生成代码真的读（`buildActorSpawnSource`）；`at` 走远程 spawn 分支（§7.20），`addr` 走子节点分支（§7.21） |
| 预留 | `name` / `register` | 写了不报错、也不生效。保留是因为 `ac` 的配置块要能一次写全，且这两项「没生效」会立刻暴露（日志里没有那个名字、注册中心里查不到） |
| 欠账 | `mailbox-bytes` / `env` / `dir` | **写了直接报 `aopt1a1a`** |
| 冲突 | `at` + `addr` 同时出现 | **报 `aopt2b2b`**：两条链路要求互斥，同时写必有一半意图被静默丢掉 |
| 冲突 | `at`/`addr` + `restart: on-failure` | **报 `aopt3c3c`**：重拉的动作长在创建者的事件循环里，而它不持有远端节点的链路 |

`aopt3c3c` 是 2026-12-09 补的，此前 `at` + `restart` 属于「写了不生效但沉默」。判据与原
来那三档一致（「写了会不会让人误判行为已生效」）：跨节点监督是 P6 的课题，在那之前
`restart` 在 `at`/`addr` 上永远不触发，沉默等于给用户一个「配了重启」的假象。显式写
`restart: never` 放行 —— 那是真话。

欠账三项为什么单独拎出来报错：它们都是「已承诺语义、运行时从不读」—— 信箱上限恒取
`actor-pump` 的模块常量 64 MiB，子进程继承父进程的环境与工作目录。这三项不生效是**看不
出来**的：用户以为信箱被限住了（实际仍可能涨到 64 MiB），以为子进程在指定目录里跑（实际
在父进程的 cwd）。所以宁可编译期拒绝，也不给一个「配了但没接上」的假象。

为什么当初（P1）一次声明全部字段：**用户写了 opts 却被静默忽略**比**字段不存在编译失败**
难查得多。这条原则在 P4 收尾时才真正兑现 —— 之前只有注释提醒，现在是诊断。

`restart` / `restart-max` 的语义：`on-failure` 在子进程意外死后重放 spawn 那一刻的
state-blob，退避 100ms→5s，用满 `restart-max`（0 = 默认 5，负数 = 不重拉）后放弃并回调
`on-down`。`exit-kind` 的四个变体目前只会产生 `stopped` / `crash`，理由见
`src/std/actor.no` 的枚举注释。

### 2.4 句柄是可传递的能力

`actor[T]` 的运行时表示就是 `{ id u64, pid u32, gen u32, node u32, tmo u32 }`（24 字节，
物理序即 `id | pid | gen | node | tmo`，无填充），所以它能出现在消息里：

```no
#{actor}
worker {
    db actor[db]        ; 句柄作为字段，spawn 时随状态传过去
}

; 函数需有 ?T 结果参数
w ?= actor.spawn(worker{db: dbh})
```

子 Actor 拿到句柄后能直接给 `db` 发消息——因为**层级 id 在整棵树内唯一且可路由**（§3.2）；
`node` 非 0 时同一套规则延伸到节点树（§3.7）。不需要注册表、不需要名字查找、不需要 broker。

`node` 是节点号：`0` 表示「本节点」，单机程序里它恒为 0，判分支一次比较即可；跨机时
它由注册中心分配（§3.6）。**句柄只有一种形状**——不存在「本地句柄 / 远程句柄」两套类型，
这是分布式能对用户无感的前提。

`tmo` 是 call 逾时毫秒：`0` = 不限，非 0 = 毫秒。为什么在句柄里而不是每条 call 传参：
逾时是 spawn 时由 `actor.opts{call-timeout-ms}` 决定的 **Actor 属性**，而 `h.m(args)` 的
调用点看不到 opts（opts 只活在 spawn 那一行）；放句柄里是唯一能让属性跟着句柄走的位置——
句柄转手给别的 Actor 时逾时也跟着走。为什么 `0` 表示「不限」而不是 `-1`：字段是 u32，
装不下负数，把 `-1` 的语义压成 `0` 之后 spawn 侧做两次映射（`0 → 30000`、`-1 → 0`），
发送侧只需要一次 `tmo == 0 → 不限`。

`pid` 从 i64 收窄到 u32 是为了给 `tmo` 腾 4 字节：`{i64,i32,i32,i32,i32}` 与
`{i64,i64,i32,i32}` 一样是 24 字节，句柄**没有变大**。`pid_t` 本来就是 i32，声明成 i64
只是把符号位铺满高 32 位。

`pid` 是**本地子进程**的 pid，只在「本进程 fork 出来的句柄」上非 0：远端节点上的 Actor、
或从消息里收到的句柄恒为 0。它不进线格式，只服务 `actor.stop` / `actor.kill` /
`actor.wait` —— 谁 fork 谁回收，pid 不留在本地就只能靠 init 兜底，那等于长期漏僵尸。
分布式场景里 pid 恒 0，这三个入口退化为「发控制帧」的协议语义，回收由对端负责。

`gen` 是 spawn 时由**父进程**分配的随机 32 位（`actor-proc.new-gen`），随 HELLO 交给子进程
（子进程记进 `MY-GEN`）、并写进句柄与每一帧的帧头。它**只写不判**，理由见 §5.1.4。

> **已撤回（2026-12-09）**：~~`gen` 同时充当能力令牌，`id + gen` 不可猜；gen 不匹配的帧
> 一律丢弃并回 `err.stale`；重启后 gen 递增，旧句柄立即失效（与 Erlang「重启得到新 pid」
> 同语义）。~~ 这两条都需要一个会拒绝的校验点，而唯一可用的校验点（跨节点严格比对）与
> §6.4 的「重启对用户透明」直接冲突；「重启后 gen 递增使旧句柄失效」更是重启本身要
> 避免的事。

### 2.5 错误面

| 场景 | 用户看到 |
|---|---|
| spawn 失败（exec 失败、id 耗尽） | `actor.spawn` 返回 `nil` / `err` |
| call 时对端已死 / 节点已重启 | `nil` 臂：路由表查不到这个 `(node, id)`（重启后节点号是新的） |
| call 超时 | `err` 臂，`code.timeout` |
| call 形成环（A→B→A） | `err` 臂，`code.deadlock`，并打印等待链 |
| 目标节点失联（分区） | `err` 臂，`code.partition`；该节点所有句柄同时变 dead |
| `actor.lookup` 名字不存在 | `nil` 臂（注册中心明确回答 not-found） |
| 注册中心不可达 | `err` 臂，`code.registry-down`；本地未过期缓存仍可用 |
| lookup 到的类型与期望不符 | `err` 臂，`code.bad-type`（不会误调方法） |
| cast 时对端已死 | **无返回**（cast 语义），由 `on-down` / `actor.alive` 感知 |

cast 失败不回报是刻意的：Actor 模型的契约是「投递即遗忘」，失败通过**监督**而非返回值传播。

### 2.6 与 `co` 的完整对照

| | `co`（协程） | `actor.spawn`（进程） |
|---|---|---|
| 语法位置 | 语句（不是值） | 表达式（返回句柄） |
| 生命周期 | 组尾 `join`，与 `awy` 同生共死 | 独立，直到 `stop` 或父进程退出 |
| 交互 | `chan[T]` 通道 | 方法调用（cast / call） |
| 状态 | 闭包按值捕获 | 结构体字段按值序列化 |
| 隔离 | 共享地址空间 | 独立地址空间 |
| 并行 | 无（单线程交错） | 有（多核） |
| 失败 | `cancelled()` 协作式 | 进程崩溃，父进程 `on-down` |

**为什么 `co` 是语句而 spawn 是表达式**：`co` 的结果没有去处（组尾统一 join），所以不能是值；
Actor 的结果是一个**长期存在、需要被引用的句柄**，所以必须是值。这条差异不是风格，是语义。

### 2.7 分布式：节点地址与注册中心

单机是默认。**不写任何网络配置 = 零开销单机**：不 bind、不 connect、不注册，`node` 恒 0。
要跨机，只加节点配置：

```no
; ① 让本进程树成为可被跨机访问的节点（可选，只调一次）
actor.node(actor.node-opts{
    addr: 'tcp://0.0.0.0:7001',      ; 监听地址；空 = 不监听（纯单机）
    registry: 'tcp://10.0.0.1:7000', ; 注册中心；空 = 不注册
    name: 'svc-a',                   ; 本节点在注册中心的名字
    secret: 'shared-key',            ; 节点间握手密钥；空 = 只允许 unix:// 同机链路
    heartbeat-ms: 0,                 ; 0 = 默认 5000
})

; ② 本地 spawn 不变，register 让它被别的机器找到
h ?actor[counter] = actor.spawn(counter{n: 0}, actor.opts{name: 'db', register: 'db'})

; ③ 别的机器：按名字取句柄，之后调用与本地同形
r ?actor[counter] = actor.lookup('db')
r.inc(1)

; ④ 不用注册中心，直连已知地址（返回 node id，幂等）
n ?u32 = actor.connect('tcp://10.0.0.2:7001')

; ⑤ 远程 spawn：在远端节点上拉起，句柄看起来与本地一样
h2 ?actor[counter] = actor.spawn(counter{n: 0}, actor.opts{at: 'tcp://10.0.0.2:7001'})

; ⑥ 让某个子 Actor 独立成节点（父子链路从 socketpair 换成 TCP）
h3 ?actor[counter] = actor.spawn(counter{n: 0}, actor.opts{addr: 'tcp://0.0.0.0:7002'})
```

四条规则概括全部用法：

| 写法 | 链路 | 节点归属 |
|---|---|---|
| `actor.spawn(v)` | `socketpair`（匿名 UDS） | 与父同节点（`node` 继承） |
| `actor.spawn(v, opts{addr})` | TCP / 命名 UDS | **新节点**，node id 自动分配 |
| `actor.spawn(v, opts{at})` | 连目标节点，由它本地 spawn | 目标节点 |
| `actor.lookup(name)` | 查注册中心 → 连目标节点 | 目标节点 |

- `addr` 与 `at` 互斥；同时给在**编译期**报 `aopt2b2b`（checker 的 `ValidateActorOpts`），
  不留给运行期 —— 两条链路要求没有一条能同时满足，能静态判出来的冲突不该等运行时。
- `actor.lookup` 按**期望类型**实例化（与 `with-cap` 同款：`r ?actor[counter] = actor.lookup('db')`
  里 `T` 由左侧 `?actor[counter]` 决定），运行期用 type-id 校验对端类型，不匹配回 `err.bad-type`。
  所以不可能把 `db` 误当 `counter` 调用。
- **名字不是类型**：`register` 只表示「这个名字当前指向哪个 `(node, id, gen)`」，一个名字一个
  Actor，重复注册按 `gen` 新者胜。
- 名字可以带前缀做逻辑分组：`register: 'svc-a/db'`，`actor.lookup('svc-a/db')` 精确匹配。
  前缀枚举（`actor.lookup-prefix('svc-a/')` → `[]actor[any]`，只可用于 `stop`/`alive`/`stats`
  这类生命周期操作）列为 P6 可选；要对一组 Actor 发同类消息，仍逐个 `lookup` 拿具体类型。

---

### 2.8 `awy { ac ... }`：句柄不逃逸的 Actor

`actor.spawn` 是**表达式**，结果是一个 24 字节的句柄值 —— 能进变量、进字段、
进消息，也就等于能活得比创建它的那段代码更久，回收责任落到用户身上。`ac` 是
**语句**：没有结果位，句柄只能被绑到一个组内局部名，组尾统一回收。

语法是**配置块**形式（2026-12-07 定，取代旧的 `ac h = ctr{...}`）：

```no
pool = actor(                    ; 顶层模板：这一类 actor 的默认值
    meta = ctr{n: 0},
    register = 'pool',
)

awy {
    ac h {                       ; 就地声明：块内给状态与选项
        it.meta = ctr{n: 0}
        it.register('pool2')
    }
    ac w pool { }                ; 用模板，块内只写覆盖项
    ac { it.meta = ctr{n: 7} }   ; 无名形式
    co { ch <- 7 }               ; 与匿名 co 共存，结果走通道
    h.add(3)
}
```

块内**只允许** `it.<key> = <值>` 与 `it.<key>(<参数>)`：块不是一个作用域，
是 `actor.spawn(状态, opts)` 两个实参的键值写法。出现其它语句即
`E_AC_CONFIG_ONLY`。

#### 降糖

```no
ac h { it.meta = ctr{n: 0}; it.register('pool') }
  ⇒ h = actor.spawn(ctr{n: 0}, actor.opts{register: 'pool'})
    …组内其它语句…
    acstoparg0 = h
    acstop0, acstopok0 = actor.stop(acstoparg0)      ; 组尾
```

句柄先落到一个独立临时名再传进 `stop`：直接写 `actor.stop(h)` 时 MIR 在组尾
复用槽，实测 stop 拿到的是 id=0 的零句柄（`actor-send.stop` 回 false），而组内
`h.m()` 仍然正常 —— 典型的槽覆盖形状。

> 🔴 本节是**历史实现**（2026-12-10 退场）。`ac` 的配置块 / 模板、`actor(...)`、
> `co <name>` 与 `coroutine({...})` 都已由 parser 报错关闭。当前正典是
> `docs/design/nolang-ipc-task.md`：`ac f(...)` / `ac { ... }` / `co f(...)` / `co { ... }`
> 四个形状 + 一条 `ipc` 通道，任务间结果走通道。

#### 落地状态（2026-12-07）

| 项 | 状态 |
|---|---|
| 配置块（`it.meta` / `it.<opts>`）、无名、actor 模板继承 | ✅ `tests/actor-ac.no` 10/10 |
| 组尾 `stop` + `waitpid` | ✅ 子进程退出码 0，不留僵尸 |
| `no fmt` 幂等 | ✅ 走 `SkipLowering` 拿糖 AST，`ac` 与注释原样输出 |
| `co` 具名 | ⏸ 暂时禁用（`c0nm1a1a`，内部实现保留）；只开放 `co f(...)` / `co { ... }`，结果走通道 |
| `coroutine(...)` 配置折叠 + timeout | ⏸ 配置 struct 已删；timeout 改 `#{timeout = <ms>}` 行注解挂在 `co` 上（spawn 点写 deadline）。组尾只 await 由 `src/hir/group_tail_await_test.go` 钉住 |
| **编译期「组外引用 h」报错** | ⬜ 未做（alpha 重命名方案见新文档 §6） |
| `it` 在 `co` 块内可见 | ⬜ 未做（需 HIR 注入） |

## 3. 运行时架构

### 3.1 进程树 = 监督树 = 路由树

```
                    main (id 0)
                   /     |      \
          (id 1) db   (id 2) api   (id 3) log
                        /     \
               (id 513) auth   (id 514) cache      ; 513 = 2*256 + 1
```

- 每条实线是一对 **`socketpair`**（全双工、匿名、无文件系统痕迹）。
- **父进程持有子进程的 fd**，所以子进程崩溃 = 父进程读到 EOF + `waitpid` 拿到退出码。
- **子进程只持有父进程的 fd**，父进程死 = 子进程读到 EOF = 自行退出（孤儿保护，跨平台，
  不依赖 Linux 的 `PR_SET_PDEATHSIG`）。
- 没有中心 broker：任意两点通信沿树上下走，最大跳数 = 2 × 树深。

> 本节描述**一个节点内部**。节点是进程树的网络边界，跨节点的规则见 §3.6–§3.9；
> 节点内的这两条性质（树路由、无 broker）跨机后仍然成立。

### 3.2 层级 id：路由不需要表

id 是 `u64`，**每层 8 位**，从高位往低位填：

```
id 0                     根（main，空路径）
id 1 .. 255              根的第 1..255 个子 Actor
id (1<<8)|2              第 1 个子 Actor 的第 2 个子 Actor
```

路由规则只有两条：

```
dst 是我的后代  →  取出对应那一位，转发给那个子链路
否则            →  转发给上行链路
```

- 判后代：`dst >> (8 * depth(me)) == me`。
- 取子：`(dst >> (8 * (depth(me) - 1))) & 0xFF`。
- **根是特例**：`me == 0` 时一切非零 id 都是后代，取子为 `dst & 0xFF`。
- 上限：**深度 ≤ 7、每层 ≤ 255 个子**。超限时 spawn 返回 `err.actor-depth` / `err.actor-fanout`，
  而不是静默失败。

这条设计的价值：**不需要路由表、不需要注册表、不需要 broker**，任何 Actor 只要知道
`{node, id, gen}` 就能发消息，所以句柄可以随便塞进消息里传。

> ✅ **P2 已落地**（`src/std/actor-route.no`）。实现要点：`fd-for(dst)` 先算
> `depth(dst) - depth(me)` 决定「往下还是往上」，往下就取 `(dst >> (8*(d-1))) & 0xFF`
> 查子槽位；`reserve-child` / `add-child` 拆成两步，spawn 失败时路由表不留指向 `-1`
> 的表项。转发只发生在事件循环里（§3.3），`call` 阻塞期间的转发泵是 P3。

### 3.3 每个 Actor 进程的结构

```
┌─────────────────────────────────────────────┐
│ 上游链路（父）  fd 3                        │
│ 子链路 × N     socketpair 另一端            │
│                                             │
│ 每条链路：inbound ring（字节） + outbound q │
│                                             │
│ 事件循环：poll(所有链路) → 拆帧 →            │
│    dst == me   → 分派（cast/call/stop）      │
│    dst != me   → 路由转发                    │
│                                             │
│ 分派器：switch mid → 解码 → 调方法 → 编码回执│
│ 协程队列：handlers 里的 awy/co 在此驱动      │
└─────────────────────────────────────────────┘
```

**关键点：路由与用户代码分离**。转发只发生在事件循环里，永远不在用户 handler 中间——
这样「一次 handler 是原子的」这条语义不会被路由打断。

### 3.4 阻塞调用期间的「转发泵」

`h.get()` 会阻塞当前进程。如果阻塞期间不读链路，**整棵子树的流量都会卡住**（父进程可能正
等着一条要经过我转发的回执）。所以 call 的实现是一个泵：

```
发送 CALL{src=me, dst, seq, chain=[...me]}
loop:
    frame = poll-until(deadline)        ; 所有链路
    frame 是我的回执 → 返回
    frame 不是给我的  → 路由转发         ; 只转发，不执行用户代码
    frame 是给我的其它消息 → 压入 inbox  ; 不执行，回到外层循环后再处理
```

- **不重入**：阻塞期间到达的 cast/call 只入队不执行，handler 的原子性得以保持（Erlang 模型）。
- **不死锁在路由上**：转发照常进行，环只可能出现在「调用环」，由 §6.2 检测。
- **代价**：inbox 可能在等待期间增长，受 `mailbox-bytes` 约束。

> ✅ **P3-a 已落地**（`src/std/actor-pump.no`）。信箱是环形定长数组（256 帧 / 64 MiB
> 字节预算），`call` 走 `next-link`（只读链路）、事件循环走 `recv`（先信箱后链路）——
> 两条路径必须分开，否则「读到的帧入队、入队后又被自己弹出来」会自旋。背压是
> **帧级**的：`call` 在信箱写满时退回「只等自己那一条」，其余链路的帧留在内核缓冲里。
> 逐条落地笔记（四个 bug）→ §7.11。`mailbox-bytes` 目前是模块常量而非 `opts` 的值
> （opts 在 spawn 侧，worker 看不到自己的 opts），要按 Actor 配置得先把它编进 HELLO。

### 3.5 协程在 Actor 里的位置

```no
#{actor}
indexer {
    docs []str
    shards i64
}

indexer.rebuild = () (n i64) {
    ch chan[i64] = with-cap(8)
    awy {
        i <- [0..(.shards)]: {
            co scan-into(ch, .docs, i)     ; 每个分片一条协程
        }
    }
    n = 0
    <- ch: {
        ok -> n = n + it #{overflow=wrap}

        -> { }
    }
}
```

- `awy { co ... }` 在 handler 内部照常工作：**一条消息内部可以并行**，消息之间仍然串行。
- 这就是「进程负责隔离与并行，协程负责并发」的两层模型。
- **v1 限制**：handler 里的 `h2.m()` 是阻塞 IPC，协程不会因此 park，所以 `co` 里做远程调用
  等于串行。要真正并发就用 `cast` + 回执，或者拆成多个 Actor。Phase 4 把远程调用接进
  协程调度器（park 而非阻塞）后解除此限制。

### 3.6 节点：进程树的网络边界

```
节点 = 一棵进程树 + 一个对外地址 + 一个 node id（u32，非 0）
```

- 无 `actor.node` 且无 `opts{addr}` ⇒ 不监听、不注册，**node 恒 0**，纯单机（默认路径）。
- 有 ⇒ 根进程（或 `addr` 子进程）持有 listener，接受其它节点的连接。
- 节点内**所有**句柄的 `node` 字段 = 本节点 id；节点内通信仍然走 `socketpair`，一行不改。
- node id：注册中心分配（注册冲突则重新生成）；无注册中心时随机取非 0 u32，握手时交换并
  检测冲突，冲突则拒绝连接并报 `err.node-conflict`。用随机而不是 `hash(host:port)`，
  是因为同一地址可能重启、也可能被容器复用，哈希反而会制造假身份。
- **一个节点一个出口**：节点内所有跨机流量经根进程的网关，不让每个 Actor 各自建连——
  否则 fd 数量、NAT 穿透、连接复用全部失控。

`opts{addr}` 的启动时序（避免「注册了但连不上」的窗口）：

```
父：bind(addr) 成功 → socketpair → fork → exec，把 listener fd 与 socketpair 一端一并交给子
子：继承 listener，改为自己 accept；通过 socketpair 发 NODE-READY{node-id}
父：收到 NODE-READY → 注册到注册中心 → 关闭 socketpair，此后父子也走 TCP
```

地址在 spawn 返回前就已就绪，所以注册中心里不会出现指向空气的记录。

### 3.7 跨节点路由

帧头带 `src-node` / `dst-node`（§5.1）。节点内规则不变，只多一条前置判断：

```
dst-node == 0 || dst-node == my-node  →  走 §3.2 的树路由
否则                                  →  我是根：查 node-link 表转发
                                        不是根：上行到根
```

```
┌─ 节点 A (node=1) ───────┐              ┌─ 节点 B (node=2) ───────┐
│  main(0) ══ 网关 ═══════╪═══ TCP ═════╪══ 网关 ══ main(0)       │
│    ├─ db(1)             │              │    ├─ api(2)            │
│    └─ api(2)            │              │    └─ log(3)            │
└─────────────────────────┘              └─────────────────────────┘
        id 1 的 db  ↔  id 2 的 api：两个节点内各自走树，跨机只过一次网关
```

- `node-link` 表：`node → { fd, 状态, 最近心跳 }`，由 `actor.connect` / `actor.lookup` /
  收到首个跨机帧时按需建立。
- 回程同理：远端收到 `dst-node == 我方节点` 的帧，交给它的根，根再按 `id` 下行。
- 完整路径 = 发送方 → 本节点根 → 跨机 → 对方根 → 接收方，跳数 ≤ 2 × 树深 + 2。
- **仍不是中心 broker**：每个节点一个出口，出口之间是对等链路；没有全局路由表，
  节点只知道自己的直连邻居。
- 直连旁路（P5 预留，不改用户代码）：非根 Actor 若已知道对方地址，可自建一条旁路链路，
  树路由退化为「发现 + 兜底」。对用户完全不可见。

### 3.8 注册中心

它只有四个动词（完整语法见 §5.6）：

```
REGISTER <name> <node> <addr> <ttl-ms>   ; 登记 / 续期
LOOKUP   <name>                          ; 名字 → (node, addr, id, gen, type)
UNREGISTER <name>                        ; 主动撤销
HEARTBEAT <node>                         ; 节点存活
```

- **控制面行文本**（可 `telnet` 调试、实现 20 行、流量极小），**数据面仍是二进制**（§5）。
  两者分离，注册中心永远不在消息路径上。
- **不参与数据面**：`LOOKUP` 只回答「名字 → `(node, addr, id, gen, type)`」，客户端拿到后
  直连节点。注册中心挂了，**已有连接完全不受影响**，只有新的 `lookup` 会失败。
- **不做共识**：可以起多个互相独立的副本，客户端配地址列表，任一可用即可；靠 TTL + 心跳自愈。
  不引入 Raft —— 名字解析不需要线性一致，引入共识会把「可选依赖」变成「关键路径」。
- 客户端缓存 `name → 地址` 默认 5s；`LOOKUP` 失败时用未过期缓存兜底，并记一次
  `err.registry-stale`。

两种跑法，同一份代码：

```bash
no run actor-registry --listen tcp://0.0.0.0:7000    # 独立进程（生产）
```

```no
actor.registry-start('tcp://0.0.0.0:7000')           ; 当前进程兼当（开发 / 小规模）
```

### 3.9 跨机安全

- **默认不监听**。没有 `addr` 的程序没有任何网络入口——这是「默认安全」的具体含义。
- 节点间认证：`secret` 预共享 → 握手做挑战-应答（HMAC-SHA256）；`tls://` 前缀 ⇒ TLS
  （证书校验，P7）。两者都没有时只接受 `unix://` 链路，即只能同机。
- 注册中心认证：地址里带凭据（`tcp://user:token@host:7000`），未授权连接直接关闭。
- **句柄即能力**：拿到 `(node, id, gen)` 就能调用。跨机传句柄 = 显式授予能力，与单机同语义；
  撤销靠重启（gen 变）或 `actor.stop`。不引入 ACL —— 能力模型更简单，粒度也更细。
- 线协议是不可信输入：帧长上限（§5.1）、node 未握手一律拒绝、`gen` 不匹配静默丢弃。

---

## 4. 启动与关闭

### 4.1 spawn 时序（这就是「自动拉起子进程」的全部）

```
父：
 1. a, b = net.socketpair()            ; AF_UNIX, SOCK_STREAM, 双方 CLOEXEC
 2. pid = process.fork()
 3.   子：close(a); dup2(b, 3); close(b)
 4.        process.execv(os.exe-path(), [exe, '--nolang-actor=<type-id>'], env)
           ; 其余 fd 全是 CLOEXEC ⇒ exec 时自动关闭，子进程不会误持父进程的链路
 5. 父：close(b); 记录 {pid, a, id, gen, node, state-blob}
 6.     发 HELLO{proto, build-fp, type-id, type-name, my-id, gen, node, node-cfg, state-blob}
 7.     收 HELLO-ACK{status, ...}；status != ok ⇒ kill + waitpid + 返回 err
 8. 返回句柄 {id, gen, node}

子（worker 引导）：
 1. main 开头：actor.boot() → 命中 --nolang-actor ⇒ 直接进 worker，**不执行任何顶层语句**
 2. 从 fd 3 读 HELLO，校验 proto / build-fp / type-name
 3. 按 type-id 查派发表 → 解码 state-blob 成 T
 4. 调 T.init()（若声明）
 5. 回 HELLO-ACK
 6. 进事件循环
 7. 收到 STOP 或上游 EOF → 停子 Actor → T.on-stop() → exit(0)
```

**为什么 fork+exec 而不是纯 fork**：纯 fork 会连父进程的信箱、其他 Actor 的 fd、协程队列一起
复制过去，每个隐藏全局都是 fork 安全陷阱；exec 给的是干净地址空间，重启就是真的重启。
代价是每次 spawn 约 1–3 ms（动态链接 + 运行时初始化），对「长寿命服务型 Actor」完全可接受。

**`opts{addr}` / `opts{at}` 只改链路，不改上面这套时序**：

- `addr`：把第 1 步的 `socketpair` 换成「`bind` + 继承 listener」，其余完全相同（§3.6）；
  HELLO 多带 `node-id` 与 `addr`，父进程据此登记 node-link。
- `at`：第 1–3 步在**远端节点**执行，本进程只发一条 `SPAWN{type-id, state-blob, opts}`
  给远端网关，拿到 `{node, id, gen}` 后返回句柄。远端做的是同一套本地 spawn。

**为什么 socketpair 而不是命名 UDS**：命名 UDS 要处理路径长度（103 字节）、目录清理、
权限、崩溃残留。`socketpair` 是同一家族（AF_UNIX）但不需要文件系统，父子链路零命名。
**命名 UDS 留给 Phase 3 的直连优化**（§10），共享内存留给大消息（§10）。

### 4.2 main 注入

`main` 由顶层语句自动合成（`mir.synthesizeMainForTopLevel`），所以在合并后的顶层语句**最前面
插一条守卫**（`src/build/actor_guard.go`）：

```no
; 合成 main 的第一条语句（仅当编译单元定义了 #{actor} 类型时注入）
actor-worker-main() -> return
```

- 守卫调的是**编译器生成**的 `actor-worker-main`，不是 std 的 `actor.boot`：worker 主循环必须
  按 type-id 分派到具体的 decode 函数，那份分派表只能由编译器生成（见 §7.4）。
  `actor.boot` 保留给「用户手动引导」场景（不派发，只握手 + 空转）。
- 未命中时只多一次 argv 扫描，对普通程序零影响；不含 Actor 的程序**连这条守卫都不生成**。
- worker 模式下顶层语句全部跳过，这是「Actor 必须自足」的由来（§8 泄漏点 1）。
- 派发表就是 `actor-worker-main` 里的 `tid == N -> {...}` 分支链，不需要 `__nolang_actor_table()`
  这种「返回函数指针数组」的形态——Nolang 没有函数指针，生成一条 if 链反而更直接、可读、可调。
- **节点配置随 HELLO 继承**：`actor.node(...)` 只在根进程执行一次（它在顶层语句里，worker 不跑），
  根进程把 `{node-id, registry, secret, heartbeat}` 写进每条 HELLO，子进程直接采用。
  所以子 Actor 里不需要、也不允许再调 `actor.node`（`err.actor-node-twice`）。
  这也是 `actor.node` 必须在第一个 `spawn` 之前调用的原因。

### 4.3 停止 / 崩溃 / 重启 / 孤儿

| 事件 | 行为 |
|---|---|
| `actor.stop(h)` | 发 STOP；子进程排空 inbox、跑 `on-stop`、exit(0)；父进程 `waitpid` 回收。**不回调 `on-down`**（见下） |
| `actor.kill(h)` | SIGKILL；父进程照样 `waitpid`，`on-down` 收到 `killed`（P2 未落地：`actor.kill` 还没有生成函数） |
| 子进程崩溃 | 父进程读 EOF + `waitpid` → `on-down(kind=crash, code=...)`；有 `restart: on-failure` 额度就先重拉 |
| 父进程退出 | 子进程读上游 EOF → 级联停止（先停自己的子，再 `on-stop`，再 exit） |
| `restart: on-failure` | 运行时保留 state-blob，按 100ms→5s 退避重拉，最多 `restart-max` 次；**id 不变、gen 换成新分配的**（见 §6.4） |
| main 返回 | 运行时按 spawn 逆序 stop 所有直接子 Actor，2s 截止后 SIGKILL；退出码只取 main 的 |

**`on-down` 的触发边界（P2 落地时定下的，容易被误解成遗漏）**：

- **直连的 `actor.stop` 不回调**。它是同步的：`actor-stop-<T>` 先发 STOP，随后
  `detach` + `close` + `waitpid` 一步做完，这条链路在事件循环看到 EOF 之前就已经
  从表里摘掉了。语义上也该如此 —— 你让它停的那次，你自己知道。
- **经本节点转发的 STOP 会回调，kind = stopped**。中间节点没有摘表的资格（不是它的
  fd），所以它照样会看到 EOF；于是它必须记住「我转告过 STOP」（`KIDS-STOP`），
  否则这种情况与「它自己崩了」在父侧完全不可区分（EOF 相同、`exit(0)` 相同）。
- kind 判据是「我有没有让它停」+「它是不是干净退出」：说过 STOP 且 code == 0 →
  `stopped`；说过 STOP 却非 0 退出 → `crash`（那是 on-stop 自己崩了）。

**孤儿保护不依赖平台特性**：父子链路的 EOF 就是死亡信号，macOS / Linux 行为一致
（验收 → `tests/actor-orphan.no`，用 `kill(pid, 0)` 探活，因为祖父子进程不归自己回收）。

---

## 5. 线协议

### 5.1 帧（56 字节头 + 载荷，全小端）

```
偏移  长度  字段
0     4    len        载荷字节数
4     2    kind       1=HELLO 2=HELLO-ACK 3=CAST 4=CALL 5=REPLY 6=STOP 7=PING 8=NODE-READY 9=SPAWN
6     2    flags      bit0=载荷带等待链  bit1=跨节点（src-node/dst-node 有效）
8     4    mid        方法号（CAST/CALL/REPLY）
12    4    type-id    目标 Actor 类型号（0 = 不校验；跨机必填）
16    8    src        发送者 id
24    8    dst        接收者 id
32    8    seq        请求序号（回执按 seq 匹配）
40    4    gen        接收者代次（0 = 不校验）
44    4    hop        跨节点已跳数（本地帧恒 0）
48    4    src-node   发送者节点（flags.bit1=0 时为 0）
52    4    dst-node   接收者节点（flags.bit1=0 时为 0）
```

帧头是 **56 字节**（v2，2026-12-09）。v1 的 48 字节排满在 `seq` 之后紧接着就是
`src-node`/`dst-node`，加 `gen`/`hop` 必须重排 —— 两个新字段插在第 40..47 字节，
节点号对整体后移，载荷一个字节没动。排到位的理由与 v1 相同：**加的是分布式需要的
字段，不是分布式带来的填充**，四字节对齐没有被浪费。

单机路径 `flags.bit1 == 0`，`src-node`/`dst-node` 恒 0、`hop` 恒 0；`gen` 在第二批
才会拿到非零值（§5.1.4）。

### 5.1.1 mid 分配（P1-e 已落地）

**`mid == 0` 保留给「状态探针」**：收到就把当前状态编码回去，不改状态。它不是方法，
也不占用方法号 —— 这样「cast 之后读一眼状态」不需要给每个 Actor 硬塞一个 `get` 方法，
codec 的端到端测试也能独立于业务方法存在。

**方法号 `1..N` 按方法名排序编号**，与 type-id 同一套确定性规则：

- 不能用源码顺序：方法挪个位置就会悄悄改号，父子两端对同一条消息的理解随之错位，
  而且没有任何编译期或运行期报错，只表现为「状态莫名变成别的值」。
- 按名字排序后，同一份源码在任何一次编译里得到同一组号；新增方法只会在排序位置插入，
  不会整体平移（除非新名字排在前面，这一点在 P2 用名字 hash 彻底解决）。
- 代价：测试里要硬编码 mid（`tests/actor-basic.no` 的 `inc`=1、`reset`=2）。

**`#{local}` 标注「不是消息」**：方法参数或结果型别不在线格式支持范围内时（`?actor[T]`、
`[]T`、嵌套 struct …），编译期报错而不是静默跳过 —— 静默跳过会让 `cast` 出去的消息
永远没人处理，用户只看到「状态没变」。这类方法如果只在本进程调用（单元测试、内部辅助），
在方法定义上方写 `#{local}` 即可把它排除出派发表。

- **`type-id` 是跨机安全的关键**：节点内句柄都来自 `spawn`，类型编译期已知；跨机句柄可能来自
  `lookup`，所以对端用它校验「你调的方法号属于你认为的那个类型」，不匹配回 `err.bad-type`。
- **定长头 + 变长体**：拆帧只看头 4 字节，不解析载荷。
- **上限**：默认单帧 64 MiB（可配）。超限直接断链并报 `err.frame-too-large`，绝不按声明的
  长度分配——线协议是不可信输入。

### 5.1.2 cast 与 call：回执由**帧类型**决定（P1-f 已落地）

派发路径只有一条：`mid → 解参数 → s.<m>(...)`。CAST 与 CALL 走同一条路径，唯一差别是
**回不回回执**：

| 收到 | 行为 |
|---|---|
| `KIND-CAST` | 派发，**不回**（结果丢弃，语义就是 fire-and-forget） |
| `KIND-CALL` | 派发，回 `KIND-REPLY`，`seq` 原样带回 |

由此推出两条不那么直觉、但都是刻意的结论：

- **有结果的方法被 cast 是合法的**（结果被丢弃），**无结果的方法被 call 也是合法的**
  （回空载荷）。不需要「哪些方法只能 cast」的元数据，也就不需要维护它。
- **无结果的方法必须回执**。不回的话对端只能等超时——把一个立刻可知的事实拖成 30 秒的
  等待，是延迟最贵的形态。

`seq` 从 1 起（0 保留给「不是回执」）。P1 是父子直连、链路 FIFO、一次只有一个在飞的请求，
本来第一个回执就是答案；但 `seq` 是跨跳路由（P5）唯一还能用的匹配依据，现在不带，以后加
路由时就没有锚点了。

等待侧（`actor-link.link.await-reply`）的三条判据：

| 情况 | 结果 |
|---|---|
| 拿到 `seq` 匹配的 REPLY | `ok = true`，载荷有效 |
| 逾时 | `ok = false`，**链路仍可用**（这次没等到 ≠ 链路坏了） |
| 链路关闭 / 协议违规 | `ok = false`，链路已置 `closed` |

**不匹配的帧直接丢弃**，不缓存。P1 链路上只可能有两种帧：回执，或子进程主动推的 CAST
（探针回显）。缓存它们意味着调用方要处理乱序回执，而 P1 一次只有一个在飞的请求——为不
存在的并发付代价。等 P5 真正需要路由时，排队该由路由层统一做，不是链路层。

### 5.1.3 句柄侧发送：cast 还是 call 由**结果个数**决定（P1-g 已落地）

用户写 `h.m(args)`，编译器按 T 的方法声明选形，用户看不到帧：

| `T.m` 的声明 | 降糖成 | 语义 |
|---|---|---|
| `(params) (self)` 或 `()` | cast 形 | 投递即返回，**不等**回执 |
| 有任何非 `self` 结果 | call 形 | 阻塞到回执，每个结果包 `?T` |

判据是**声明**，不是调用点：同一个方法不会因为「这次我不想读结果」就变成 cast。
想丢弃结果仍然可以（`_ = h.m()` 会走 call 再扔掉），只是不会省掉那次等待。
反过来「有结果的方法被 cast」需要显式写 `actor-send.cast` —— 句柄路径不提供，
因为「悄悄把结果丢掉」正是最该被写出来的那件事。

链路上的三种帧与发送侧的对应：

| 帧 | 谁发 | 回执 |
|---|---|---|
| `KIND-CAST` | cast 形 | 不回 |
| `KIND-CALL` | call 形 | `KIND-REPLY`，`seq` 原样带回 |
| `KIND-STOP` | `actor.stop` | 不回，worker 排空后退出 |

**`actor.sync(h)` 不需要新帧类型**：它发一条 `mid 0` 的 **CALL**（探针，只读状态），
拿到回执即「此前投递的 cast 都已执行完」——同一条链路 FIFO 保证这一点。所以
§5.1.1 的 mid 0 保留号有两个用途：cast 之后读状态、call 之后当屏障。worker 侧
的回执帧类型跟着**请求**的帧类型走（CALL → REPLY 带 seq，CAST → CAST），与 §5.1.2
同一条规则，不另立判据。

**`actor.stop(h)` 是两步，顺序不能换**：先发 STOP，再 `waitpid`。反过来的话子进程
还在读链路，父进程已经把它当退出处理，STOP 帧写进一个半关闭的 fd —— 丢掉的是
「排空信箱」，而那正是优雅停止与 `kill` 的区别。发完 STOP 立刻 `close`，子进程的
`read-frame` 读到 EOF 是双保险。

由此推出句柄必须有 **pid**（见 §2.4 的 24 字节布局）：`waitpid` 要 pid，而「谁 fork
谁回收」不能打折。pid 只在本进程 fork 出来的句柄上非 0，不进线格式。

**P1 已知缺口**（都在后续阶段收口，不在这一层打补丁）：

- ~~**gen 从不校验**~~ —— P1 的判断（「P2 的 gen 校验会把它变成明确的 `err.stale`」）
  在 P2-c 的 `restart` 落地后被推翻：gen 严格校验会让重拉后的旧句柄全部失效，等于
  废掉 `on-failure` 的透明性。2026-12-09 的结论更进一步：**gen 只写不判**，它是一枚
  世代标签而不是校验点。详见 **§5.1.4**。
- ~~**`actor.stop` 拿不到写权限**~~：句柄参数是只读借用，stop 无法把调用方的句柄清零。
  这一条不修 —— 清零点本身与「句柄是能力、能力可以随便拷」冲突；失效判据改由
  路由表（本地：`fd-for` 查不到就发不出去）与随机节点号（跨节点：节点重启后
  `node` 不在对等表里）承担。

**P1 已收口**：

- ~~逾时是生成期常量~~ → `actor.opts{call-timeout-ms}` 已生效（P1-h）：0 = 默认 30000、
  -1 = 不限、正数 = 毫秒。值落在句柄的 `tmo` 字段（0 = 不限，非 0 = 毫秒），因为
  `h.m(args)` 的调用点看不到 opts。详见 §2.4。
- ~~逾时后链路上留下无人认领的回执~~ → 请求带**全局唯一 seq**，回执必须 seq 匹配才算数
  （`actor-send.next-seq`）。这是「逾时链路仍可用」真正成立的前提：没有它，下一次 call
  会把上一个请求的答案当成自己的，得到一个不报错、不逾时、只是错了的值。

### 5.1.4 帧头 v2：`gen` 与 `hop`（**均已落地 2026-12-09**）

48 字节已经排满，加 `gen` 必须重排。下面是**一次排到位**的方案：56 字节、四字节对齐、
载荷一个字节不动（`src/std/actor-wire.no`，`FRAME-HEADER = 56`）。

```
偏移  长度  字段
0     4    len
4     2    kind
6     2    flags      bit0=载荷带等待链  bit1=跨节点
8     4    mid
12    4    type-id
16    8    src
24    8    dst
32    8    seq
40    4    gen        接收者代次（0 = 不知道；**只写不判**）
44    4    hop        跨节点已跳数（本地恒 0）
48    4    src-node
52    4    dst-node
```

#### `gen`：从「校验点」改成「标签」（2026-12-09 修订）

§5.1 最初的打算是「gen 不匹配就丢弃并回 `err.stale`」。这一条在实施第二批时被**否掉**，
理由是它抓不到任何新东西，却会打断一条已有的契约：

| 事实 | 位置 |
|---|---|
| 节点号是**每个进程随机生成**的（纳秒时钟低 32 位）；句柄的 `node` 就是路由键 | `actor-node.gen-id` / `adopt` / `fd-for` |
| 层级 id 的槽位**单调递增、永不复用**；`respawn` 是**故意**复用同一槽位 | `actor-route.NEXT-SLOT` / `respawn` |
| `restart: on-failure` 的契约是「崩溃→重拉对用户透明」（§6.4） | `actor-route.maybe-restart` |

于是：

- **节点重启** ⇒ 节点号变了 ⇒ 旧句柄的 `node` 在路由表里查不到 ⇒ `fd-for` 失败 ⇒
  call 拿到 `nil`。**已经**被检出，不需要 gen。
- **Actor 重启** ⇒ id 不变、槽位刻意复用，这是**要求透明**的路径。严格比对 gen 会让
  远端持有的旧句柄全部失效，而「本地 restart 之后转发用新 gen」只能修本地发送方 ——
  远端发送方手里的 `h.gen` 是**值拷贝**，没有任何机制能更新它。等于把 restart 变成
  「必须重新 spawn」，那是把监督机制拆掉。
- 「能力令牌」也站不住：`id + gen` 不可猜的前提是有一个会拒绝的校验点，而这个校验点
  就是上面那条被否掉的严格比对。握手本身没有认证（`secret` 是 P7），所以令牌性现在
  就只是个说法，不该拿它当设计依据。

因此 gen 的定位是**可观测的世代标签**：

| 场景 | 行为 |
|---|---|
| spawn | 父进程 `actor-proc.new-gen()` 分配随机非 0 值，记进 `LAST-GEN` |
| HELLO（v4） | 定长段末位带 gen ⇒ 子进程 `set-my-gen` 记成 `MY-GEN` |
| 句柄 | 生成代码把 `last-gen()` 写进 `h.gen`（本地 spawn）或从 `SPAWN-REPLY` 取（远程） |
| 每一帧 | `actor-send.{cast,call,stop,sync}-at` 把 `h.gen` 写进帧头 |
| 接收侧 | **不比对**。跨节点帧带一个错的 gen 也照常执行（`tests/actor-node.no` 钉住） |
| restart | 重新分配一个新 gen；旧句柄不受影响（本地不比对 ⇒ 照样能用） |

如果将来确实需要「拒绝过期世代」，正确的落点是 §6 的跨节点监督（P6）—— 那时会有一个
**知道新代次并把新代次告诉持有者**的机制（重新 lookup / 订阅），而不是靠一个没有更新
通道的字段。在那之前，不要顺手加校验：它会静默地把「透明重启」变成「句柄失效」，
而且只在跨节点 + 对方重启过的路径上出现，本地测试全绿。

**应用可见的部分**：`h.gen` 是 spawn 那一刻的世代号。想判「我的 Actor 重启过」，让
Actor 自己暴露一个方法返回 `actor-proc.my-gen()`，与 `h.gen` 比较 —— 这是用户空间的
约定，运行时不做。帧头里的 gen 则让抓包/日志看到真值而不是恒 0（恒 0 的语义是
「不知道」，看起来永远正常）。

> **`hop`**：跨节点转发 `+1`，超过 `MAX-HOP`（默认 8，与树深上限对齐）断链报
> `err.hop-limit`。它比「靠逾时兜底」便宜得多：§6.5 明说不做跨节点全局环检测，而环的
> 第一症状就是帧绕圈 —— 有 hop 之后绕圈变成 8 跳内的确定性错误，而不是一次 30 秒的
> 逾时。

**落地形态（2026-12-09）**：唯一的自增点是 `actor-node.send-to-node` —— 它是「替别人出
网关」的唯一出口（`actor-route.forward` 的跨节点分支与 `deliver` 的中转分支都收敛到这里），
发起方的帧从 0 开始。超限时的动作是**三件事**：`actor-stats.bump-dropped()` 记一笔、
`eprint` 打一行 `nolang: actor hop-limit: <src> -> <dst> node=<n> hop=<h>`、`drop-fd` 掐掉
**出**方向那条链路。

为什么掐链而不是只丢这一帧：丢掉之后没有任何人会知道。发起方的 call 还在等回执，等到
逾时才失败，而逾时的报告是「逾时」不是「成环」—— 排查方向会整个跑偏。掐链让对端立刻
EOF，等待方的 `await` 拿到 `!gok` 直接失败，环在任何一端都表现为「链路断了」这个立刻
可见的事实。代价是那条链路上的其它 Actor 一起掉，但超过 8 跳意味着拓扑本身已经不合法，
此时沉默地继续跑比掉线更糟。

`with-hop` 是唯一的帧头复制点（`frame` 没有结构体展开语法，而 `write-frame` 的入参是
只读借用）—— 🔴 新增帧头字段必须同步那里，漏一个的症状是「中转之后该字段归零」，只在
跨节点路径上出现，本地测试全绿。`tests/actor-wire.no` 的 `t-with-hop` 逐字段比一遍就是
拦这个的。

**落地清单**（2026-12-09 全部完成）：

1. ✅ `src/std/actor-wire.no`：`FRAME-HEADER` 48 → 56，`parse-frame` / `frame-header` 各补
   两字段；`tests/actor-wire*.no` 里硬编码 48 的地方全改（`t-layout` 保留写死数字，其余
   一律从 `FRAME-HEADER` 推导）。
2. ✅ `src/std/actor-send.no`：`cast-at` / `call-at` / `stop-at` / `sync-at` 各加一个
   `gen` 形参并写进帧头；句柄的 encode/decode 不动（gen 本来就在 24 字节句柄里）。
   四个同名单节点包装（`cast`/`call`/`stop`/`sync`）传 0。
3. ✅ `src/std/actor-proc.no`：`new-gen` / `MY-GEN` / `LAST-GEN`；`spawn` 在入口分配一次
   （池命中与现拉两条路共用 `LAST-GEN`）；`hello-body` 带 gen，`parse-hello` 解 gen，
   `read-hello` 就地 `set-my-gen`；`serve-spawn` 用 `last-gen()` 填 SPAWN-REPLY（失败写 0）。
4. ⛔ `KIDS-GEN` 并行数组 —— **不做**。它唯一可能的读者是「本地按新代次重写帧头」，
   而本地帧不比对 gen，那张表就成了只写不读的死字段。restart 直接重新分配一个新 gen。
5. ✅ HELLO 增加 gen 并 bump `PROTO-VERSION` 3 → 4：`HELLO-FIXED` 28 → 32，`type-name`
   的偏移跟着后移。⚠️ v3 的 worker 会把 gen 当成名字长度读 —— 版本闸在解析长度之前，
   所以错位根本不会发生（`tests/actor-proc.no` 断言版本号与 gen 往返）。
   `header-ver` **不做**：跨版本已经被 `PROTO-VERSION` 挡住，再加一层是重复。
6. ⚠️ `err.stale` / `err.hop-limit` 的 i18n —— **不做**，理由：std 的运行时诊断一律是
   裸 `eprint`（`nolang: actor deadlock:` / `nolang: actor hop-limit:`），i18n 目录只覆盖
   **编译器**诊断（Go 侧 `errorf`）。给运行时诊断开一套翻译需要先把运行时消息目录立起来，
   那是独立的一项，不该混进协议改动。`err.stale` 本身也随严格比对一起撤掉了。
7. ✅ restart 路径不需要额外动作：`respawn` → `spawn` → `new-gen`，新实例自然拿到新 gen。

**为什么当初说「现在不做」**：本地零收益（上面已证），而重排要一次改完 20 余处硬编码与
全部 actor 档。2026-12-09 重排已完成（第 1 条 + hop），第二批（gen）同日完成，并且把
「严格校验」这条从设计里**撤掉**了 —— 理由见上面的修订小节。

### 5.2 CALL 载荷

```
[u8 chain-len][(u64 id, u64 seq) × chain-len][args...]
```

- `chain` 是「当前这条调用链上所有正在等待的 Actor」，用于环检测（§6.2）。
  常态长度为 0–2，开销可忽略。
- **每条边存 `(id, seq)` 而不是只有 id**（P3-b 落地时改的）。id 不足以区分「我在等」与
  「我等过」：A 调 B 逾时返回之后，B 迟到的 CALL 里仍然带着 A 的旧条目，只比 id 就会把一次
  「慢」误报成「死锁」。带上 A 当时的请求序号、再和 A **当前**在飞的序号比，命中才说明 A
  此刻还卡在那条回执上。见 §7.12。
- 只有 `KIND-CALL` 带链（帧头 `FLAG-CHAIN` 置位）。cast 不等回执，不产生等待边。
- ⬜ `deadline-ms`（原设计在链后跟一个相对剩余毫秒）**尚未落地**：它是跨节点逐跳扣减用的，
  单节点下与「发送侧算一次 deadline」等价。等 P6 网关落地时按此顺序插入（链之后、参数之前），
  两端同时改。

### 5.3 编解码规则（wire 类型集）

| 类型 | 编码 | 状态 |
|---|---|---|
| `i8` / `u8` / `byte` | 1 字节 | ✅ |
| `i16` / `u16` | 2 字节小端 | ✅ |
| `i32` / `u32` / `char` | 4 字节小端（`char` 是码点） | ✅ |
| `i64` / `u64` | 8 字节小端 | ✅ |
| `f64` | 8 字节 IEEE754 位模式（`to-bits` / `from-bits` 的 bitcast，**不是**数值转换） | ✅ |
| `bool` | 1 字节（0/1） | ✅ |
| `str` | `u32 len` + 字节（不含 NUL） | ✅ |
| `[]T` | `u32 len` + 元素 | ✅ |
| `[N]T` | N 个元素（无 len） | ✅ |
| `struct` | 字段按声明顺序；`#{local}` 字段跳过 | ✅ |
| `tagged enum` | `u32` 变体号 + **该变体**的载荷 | ✅ |
| `option[T]` | `u8 tag`（0=ok 1=nil 2=err）+ 载荷 | ✅ |
| 普通 `enum` | 全是裸变体的 `color { red, green, blue }` | ⛔ |
| `i128` / `u128` | 16 字节小端 | ⬜ |
| `f32` | IEEE754 单精度 | ⬜ |
| `actor[T]` | `u64 id` + `u32 gen` + `u32 node`（16 字节；**pid/tmo 不进线格式**，pid 只描述本地子进程，tmo 是本地策略） | ✅ P2 |

**编解码代码由编译器生成**（`actor-codec-encode-<T>` / `actor-codec-decode-<T>`），不做运行时反射：
AST 已经知道每个类型的字段布局，生成源码级函数即可（与 `specializeGenericStruct` 同一手法）。

**递归展开而非扁平列表**：`buildActorWireNode` 把类型翻译成一棵 `actorWireNode` 树
（`kind` ∈ `u8/u16/u32/u64/f64/bool/str/struct/enum/slice/array/option/actor`，复合节点带
`elem` / `fields` / `variants` / `n`），encode / decode 各自递归下降。嵌套 struct、
`[]struct`、`?[]i64`、`[3]point`、`[]enum`、`?enum`、`?actor[T]` 都是一条路径，没有特例。

实现过程中确定的几条硬约束（踩过才写的）：

- **递归类型必须编译期拒绝**。`node { next ?node }` 是无限线格式，`stack`（正在展开的类型名栈，
  键带 `struct:` / `enum:` 前缀，否则同名 struct 与 enum 会被误判成互相递归）命中即报错，
  并指向 `?actor[T]` 这个正解。
- **`[N]T` 的 N 必须是整数字面量**。线格式里没有地方放"这个数组多长"，两端只能靠同一个编译期
  常量对齐；N 是常量名时要常量折叠，那是别处的职责，不在 codec。
- **`[]T` 解码不预分配**。`target = with-cap(len)` 会让一个已声明（`with-cap(0)`）的切片变量发生
  **二次赋值**，MIR 为此生成的"释放旧值"实测会拿到垃圾指针并崩在 `__nolang_vec_free_*`。改用
  `push` 增长，全程只有一次赋值。附带的好处是伪造的超大 len 不会当场分配几个 GB——
  `len > n - off` 的有界检查先拦下。
- **`?T` / enum 编码前必须先落到局部变量**。`v.note: { ok -> … }` 里 `标识符.标识符 :` 会被 parser
  当成**方法定义**的开头，报 `expected left parenthesis`。先 `ov = v.note` 再 `ov: { … }`。
- **`?T` 的 err 态只带 `msg`**。`file` / `line` / `col` 描述的是**本进程**的源码位置，
  跨进程后指向另一端一行无关的代码，带上只会误导。
- 🔴 **writer 变量名必须是生成名（`wc1`），不能写死 `w`**。enum 的匹配臂会绑定载荷字段名
  （`rect(w, h) -> …`），而实测确认臂内绑定**遮蔽**外层同名变量（臂内 `w` 是载荷，臂外仍是原值）。
  写死 `w` 时臂内的 `w.u32(0)` 就变成"在 f64 载荷上调 u32"，编译失败 —— 而 `w` 恰好是
  `rect(w f64, h f64)` 这种最常见写法的字段名，所以这不是理论风险。
  解码方向没有这个问题：解码不需要 match 现成的枚举值（值正是要从字节造出来的），
  载荷解到临时变量后整体构造，所以 `raw`/`n`/`off` 三个游标不会被名为 `n` 的载荷字段遮蔽。
- **enum 的变体号取声明顺序的下标**，不是 `TaggedEnumVariant.Index`。MIR 的 `VariantInfo.Tag`
  是遍历时按顺序赋的（`hir2mir.go`），两者当前一致；但线格式必须钉住"以谁为准"，
  否则将来 `Index` 支持显式 `= 5` 时两端会静默错位。
- **未知变体号一律解码失败**。跳过它继续读会把后面所有字段解错位，得到一个"成功解出但全是垃圾"
  的状态 —— 那比直接失败难查得多。
- ⚠️ **`?T` 字段的零值是 `ok(零值)`，不是 nil**。option 的 tag 0 就是 ok，所以 `T{}` 里一个
  `?i64` 字段读出来是 `ok(0)`、`?color` 是 `ok(第一个变体)`。要 nil 必须显式赋值。
  写测试时最容易在这里想错（本轮的 `tests/actor-wire-enum.no` 第一版就是把期望写成了 `-`）。

`actor[T]` 在 P2 已经落地（✅），普通 enum 仍是**编译期报错**（⛔），不是"暂未实现所以悄悄放过"。

- `actor[T]` 的卡点原本是 `fd` 这个封闭 newtype（`h.id` 既读不成 u64 也写不进 u64）。P2 把句柄的
  `id` 字段从 `fd` 改成 **`u64` 层级 id**（§3.2：id 描述"最终目标"，写哪条 fd 由 `actor-route.fd-for`
  按树形算出），死结随之解开：读 `h.id`/`h.gen`/`h.node` 都是普通标量字段读，写侧同理。
  剩下一个形状问题：`actor[T]` **没有任何字面量语法**（`actor[T]{}` 实测报
  `setfield receiver has no slot`），解码侧造不出句柄值 —— 解法是生成一个出参构造器
  `actor-wire-handle-<T>(id u64, gen i64, node i64) (h actor[T])`，逐字段赋值（§7.9）。
- 普通 enum（`color { red, green, blue }`，全是裸变体）：它在 MIR 里是 **i64 判别值**，
  不是 struct 值，且与整数互不转换（`n i64 = c` 与 `c color = <运行期整数>` 都不成立，实测）。
  出路是给枚举加至少一个载荷变体（变成 tagged enum，即真正的值），或字段留 i64 在方法里映射。

报错文本里直接写出路，用户不需要回来问。

> 🔴 名字不能带 `__` 前缀：`__` 开头在 **lexer** 层就是 ILLEGAL（`lexer/underscore_test.go` 的
> `double-underscore-rejected`），那是留给编译器在 HIR/MIR 层注入的内部符号。生成物是**源码**，
> 必须是合法标识符。

**可序列化性由 checker 把关**：`#{actor}` 类型的字段必须是上表类型，否则报编译错。
进程本地资源（`fd`、文件句柄、socket）用 `#{local}` 标注：

```no
#{actor}
dba {
    path str
    conn fd #{local}      ; 不参与传输；子进程里零初始化，必须由 init 建立
}

dba.init = () (self) {
    .conn = fs.open(.path)  ; 真实资源在子进程里创建，不在父进程里复制 fd
}
```

### 5.4 握手与版本

HELLO 携带 `proto u16` + `build-fp u64` + `type-name str` + `node-id u32` + `node-name str` +
`proof`（`secret` 的挑战-应答，未配则为空）。任一不匹配 → ACK 回 `err` 并退出。
同一棵进程树内所有 Actor 必然同二进制；跨机时 `build-fp` 不一致直接拒绝，不做兼容层——
codec 是编译期生成的，没有「半兼容」这种状态。

### 5.5 背压

- 每条链路一个**有界 outbound 队列**（默认 64 MiB / 1024 帧）。
- 写不出去时**不阻塞在 `write` 上**（会拖死整个事件循环），而是把帧留在队列里，poll 等可写。
- 队列满 ⇒ 停止从上游读 ⇒ 压力沿树反向传播，最终落到源头（发送方）阻塞。
  这是**端到端背压**，不是丢消息。
- 接收侧 `mailbox-bytes` 超限 ⇒ 同上，停止读该链路。
- 跨节点链路同理，且**节点间只有一条链路**，所以一个慢节点会阻塞本节点所有发往它的流量——
  这是刻意的：宁可背压，不要丢消息或无限缓冲。

### 5.6 注册中心协议（控制面，行文本）

```
→ REGISTER <name> <node> <addr> <ttl-ms>\n
← OK <node>            | ERR conflict <当前 node>
→ LOOKUP <name>\n
← OK <node> <addr> <id> <gen> <type>   | ERR not-found
→ UNREGISTER <name>\n
← OK
→ HEARTBEAT <node> <names-csv>\n
← OK
```

- 一条一行、空格分隔、UTF-8，无二进制、无握手——**控制面**的可靠性与可调试性优先于性能。
  数据面不受影响（§5.1 二进制）。
- `ttl-ms` 由客户端给（默认 3 × `heartbeat-ms`）；到期未续 ⇒ 记录失效，`LOOKUP` 返回 not-found。
- `node` 由注册中心分配：客户端首次 `REGISTER` 时填 0，注册中心回真实 id；
  后续同连接重复注册用同一个 id。
- 注册中心**从不主动连客户端**，只回答与记录——所以它宕机不会引发任何主动故障。

---

## 6. 失败模型

### 6.1 调用失败

```
REPLY 载荷：[u8 status][payload]
status: 0=ok 1=err 2=dead 3=timeout 4=deadlock 5=stale
```

| status | 调用方看到 |
|---|---|
| ok | 解码结果 |
| err | `err` 臂，`it.msg()` 是对方的错误信息 |
| dead | `nil` 臂（对端已死） |
| timeout | `err`，`code.timeout` |
| deadlock | `err`，`code.deadlock` + 等待链 |
| stale | `nil` 臂（gen 不匹配，对方重启过） |

判据只有一条：**「对象不存在」是 `nil`，「对象存在但这单失败」是 `err`**。
这样 `?=` 上抛、`nil` 臂回退默认值这些既有写法都能直接用。

### 6.2 死锁检测：等待链

每个进程维护「我当前阻塞在哪条调用上」的栈。发送 CALL 时把**自己**追加进 `chain`。

```
A 调 B：chain = [A]
B 调 A：chain = [A, B]
A 收到 CALL 时发现 chain 里已有 A  ⇒ 环 ⇒ 立即回 deadlock，并把整条链打进诊断
```

- 精确、零轮询、零额外线程。
- 检测不到「非环形的慢」——那是 timeout 的职责。
- 诊断长这样：`nolang: actor deadlock: 0 -> 1 -> 257 -> 1`（`tests/actor-deadlock.no` 的真实输出）。
- **`chain` 是节点内概念**：id 只在节点内唯一，所以跨节点帧到达网关时把 chain 截断为
  「本节点内已走过的部分」。跨节点环（A@node1 → B@node2 → A@node1）不做全局检测（§6.5），
  由 timeout 兜底——全局等待图需要所有节点同步状态，代价与收益不成比例。

**落地口径（P3-b，与实现逐条对齐）**：

| 事项 | 实现 |
|---|---|
| 链的元素 | **`(id, seq)` 成对**，不是裸 id。理由见 §5.2 / §7.12：只比 id 会把「逾时之后的迟到回调」误报成死锁 |
| 「我在等」记在哪 | 模块级 `WAIT-SEQ`（`actor-chain`），`0` = 没在等。由 `actor-send.call` 在**写帧之前**登记、`await` 返回后清除 |
| 环判据 | `WAIT-SEQ != 0 && 链里存在 (me, WAIT-SEQ)`。`WAIT-SEQ == 0` 时恒不成立——一个没在等回执的进程不可能卡在环里 |
| 谁检测 | 两个入口，同一套判据：事件循环派发前的 `actor-chain.enter`，`call` 阻塞期间的 `actor-chain.reject` |
| 命中后怎么办 | 回一条 `KIND-DEADLOCK`（新帧类型）并打诊断；**不执行** handler。调用方 `await` 见到 seq 匹配的 DEADLOCK 立刻 `ok=false` 返回，不等逾时 |
| 为什么新帧类型而不是复用 REPLY | 回执载荷是**方法结果**的线格式，塞错误码要在每个 decode 里先判一次；帧类型一层就判得完。也不能复用 STOP（那是「排空信箱后退出」） |
| 链上限 | `CHAIN-MAX = 64`。满了不再追加（漏报，退化为逾时兜底）——挤掉别人那条边可能让真环失去唯一能认出它的证据 |
| 跨节点 | 不做全局等待图，靠逾时兜底（§6.5 的边界不变） |

### 6.3 超时

- 默认 30s，按 Actor 配置，`-1` 表示不限。
- 超时后：调用方回 `timeout`，但**不 kill 对端**（对端可能只是慢）。要杀就显式 `actor.kill`。
- 超时同时触发一次「链路健康检查」：若对端 fd 已 EOF，直接判 `dead` 而不是 `timeout`。

### 6.4 监督策略

- **默认 `never`**：子 Actor 死了就死了，父进程收到 `on-down`，句柄变 dead。
  理由：静默重启会掩盖 bug，且状态丢失不总是可接受。
- **`on-failure`**：运行时重放 spawn 的 state-blob，退避重拉，最多 N 次；`on-down` 不触发
  （重启对用户不可见），只有放弃时才触发。
- 跨层监督（`actor.link`）v1 不做：树形父子已覆盖 95% 场景，link 会引入退出信号传播语义，
  等有真实需求再加。

**落地口径（P2，与实现逐条对齐）**：

| 事项 | 实现 |
|---|---|
| 重拉用什么状态 | **spawn 那一刻**编码下来的 blob（`actor-route.SUP-STATE`），不是崩溃前的状态 —— 父进程根本没有「崩溃前状态」 |
| 退避 | 100ms × 2ⁿ，封顶 5s；**阻塞**在事件循环里（此时子树本来就不完整，是合理降级；P3 定时器落地后改非阻塞） |
| 额度 | `restart-max`（0 = 默认 5，负数 = 0）。第 N+1 次死亡不再重拉，回调 `on-down(kind=crash)` |
| id / gen | **id 不变**（句柄靠 id 路由，所以用户手里的旧句柄照样能用）；`gen` 仍恒 1 —— 它要等「迟到的帧」按 gen 校验（§5.1）落地才有意义，现在递增它等于给一个没人读的字段加一 |
| 谁来判「值不值得重拉」 | `actor-route.maybe-restart`：不是我让它停的 + 策略是 on-failure + 额度未满，三条同时成立 |
| 重拉失败 | 回调 `on-down(kind=crash)`，把额度烧掉这件事报出来 |

跨层监督（`actor.link`）v1 不做：树形父子已覆盖 95% 场景，link 会引入退出信号传播语义，
等有真实需求再加。

### 6.5 网络分区

| 事件 | 行为 |
|---|---|
| 节点链路 EOF / 心跳超时 | 该 node 下**所有**句柄立即变 dead；父侧 `on-down(kind=partition, code=node-id)` |
| 分区期间 cast | 丢弃（cast 本就无返回，不排队、不重放） |
| 分区期间 call | 立即 `err`，`code.partition`，**不等** 30s 超时 |
| 重连成功、node-id 与 gen 不变 | 旧句柄**恢复可用**（节点重连 ≠ Actor 重启） |
| 重连成功、node-id 变了 | 旧句柄全部 `stale`，按「对方重启」处理 |
| 明确不做 | split-brain 自动合并、跨节点事务、消息重放、跨节点死锁检测 |

最后一行是边界：**树形结构天然无主**（每个节点只认自己的父与子），所以不存在「谁是真主」的
问题，也就不需要共识；跨节点调用环检测需要全局等待图，代价远超收益，v1 只做节点内检测（§6.2），
跨节点靠 timeout。

---

## 7. 编译器改造

### 7.1 解析（最小改动）

| 位置 | 改动 |
|---|---|
| `parser.parseTypeExpression` | 识别 `actor` + `[` → 新的 `ActorType{T}` 节点（与 `chan[T]` 同级，**不引入通用泛型语法**） |
| 注解 | `#{actor}` 走现有自由注解通道，附加到紧随的 `StructDefinition`（与 `#{generic}` 同路径） |
| 歧义 | 类型位置 `actor[...]` = 内建类型；`actor.name` = 模块限定类型；表达式位置 `actor.f()` = 模块函数。看下一个 token 即可判定 |

### 7.2 类型检查（`src/checker/actor.go`）

1. 标记 `#{actor}` 类型；校验**字段、消息参数、消息结果**都可序列化（或 `#{local}`）。
2. 校验 `init` / `on-stop` / `on-down` 的签名，且它们**不**进消息表。
   **落地位置是 `src/build/actor_codec.go` 的 `collectActorLifecycle` + `actorLifecycleMethods`**，
   不在 checker：报错信息需要「哪个类型的哪个方法、期望几个参数」，而那一层正好同时
   握着类型名与方法定义。参数个数错是最常见的错法（漏 `code`、把 `kind` 写到末尾）；
   型别拼写交给 checker。为什么必须在消息表里排除：`on-down` 的 `actor.exit-kind` 是
   无载荷 tagged enum，codec 对它的报错是「加 `#{local}` 或改成 i64」—— 那条提示对生命
   周期方法完全是误导（照做会让 on-down 永远不被调用，且没有任何报错）。
3. `actor[T]` 的方法解析：`h.m(a)` → 查 `T.m`，按签名检查实参；结果按 §2.2 包 `?T`。
4. 拒绝「静态方法当消息」（`T.make` 没有 `self`，`h.make()` 报错）。
5. 拒绝 Actor 方法体引用**非编译期常量**的模块级绑定（§8 泄漏点 1）。
6. `actor[any]` 为擦除句柄：任意 `actor[T]` 可赋给它，但它上面不能调消息。
7. `actor.lookup` 按**期望类型**实例化（与 `with-cap` 同一机制）：期望类型是 `?actor[T]` 时
   传入 `type-id(T)`，运行期由对端校验；期望类型缺失（`x = actor.lookup('db')`）报编译错，
   要求显式标注，避免「静默变成 `actor[any]` 然后调不动」。
8. 校验 `actor.opts{addr, at}` 互斥、`addr` 是合法 URL、`actor.node` 只能调一次且必须在任何
   `spawn` 之前。

### 7.3 HIR 降糖（`src/hir/actor.go`）

```
actor.spawn(v, o)      →  KCall __actor-spawn(type-id, encode(v), o)
h.m(a1, a2)  (cast)    →  KCall __actor-cast(h, mid, encode(a1, a2))
h.m(a1)      (call)    →  KCall __actor-call(h, mid, encode(a1), deadline) → decode → ?T

actor.lookup(name)     →  KCall __actor-lookup(name, type-id) → ?actor[T]   ; T 来自期望类型
actor.connect(addr)    →  KCall __actor-connect(addr) → ?u32
actor.node(o)          →  KCall __actor-node(o)                             ; 根进程初始化
```

编码调用是**源码级生成**的函数（`actor-codec-encode-counter`），不是 MIR 内联——这样 codec 可以
被生成的 worker 主循环直接调用，也让 `no fmt`/调试能看到它。

### 7.4 MIR / 代码生成（`src/mir/actor_gen.go`）

1. 收集编译单元内所有 `#{actor}` 类型，按**名字排序**编号（1 起）。按名字而不是源码顺序：
   同一个类型在文件里挪个位置就换号，会让父进程 spawn 出去的 type-id 与子进程的派发表对不上。
2. 每个类型生成三个函数：`actor-codec-encode-<T>` / `actor-codec-decode-<T>` /
   `actor-loop-<T>`（worker 事件循环）。
3. 生成 `actor-worker-main()`：argv 判定 → 握手 → `tid == N -> { decode; loop; exit(0) }` 链。
4. 在合并后顶层语句最前面注入 `actor-worker-main() -> return`（**门控**：无 `#{actor}` 不生成）。
5. 若 `actor[T]` 成为推断类型写进 AST 侧表，按规矩 bump `parser.ASTVersion`。

### 7.5 运行时放在 std，原语放在 Go

`src/std/actor.no` + `src/std/actor/{wire,frame,link,route,worker,sup,node,gateway,registry}.no`
用 Nolang 写，只依赖少量新原语：

| 新原语 | 用途 |
|---|---|
| `net.poll(fds []fd, timeout-ms i64) (ready []i64, err)` | 多链路复用（kqueue/epoll/WSAPoll） |
| `net.socketpair() (a fd, b fd)` | 父子全双工链路 |
| `net.listen(addr str) (fd i64, err)` | 节点 listener（`tcp://` / `unix://`） |
| `net.connect(addr str) (fd i64, err)` | 跨节点链路 |
| `net.accept(lfd i64) (c fd, err)` | 接受入站节点连接 |
| `process.execv(path str, argv []str, env []str) (errno i64)` | 带参 exec（现有 `process-exec` 只支持单参） |
| `os.exe-path() (p str)` | 自我重执行（`_NSGetExecutablePath` / `/proc/self/exe`） |
| `fd.set-nonblock(fd, on bool)` / `fd.set-cloexec(fd, on bool)` | 非阻塞 + fd 不外泄 |
| `os.sigchld-pipe() (fd i64)` | SIGCHLD → self-pipe，进 poll，避免信号处理里做重活 |

Go 侧只保留：派发表生成、main 注入、codec 生成。其余全是 Nolang——**运行时自己也要能编译**。

### 7.6 实现笔记（P1 落地时实测，写代码前先读）

落地 `actor-wire` / `actor-proc` 时踩到的四条，都是**语言规则**而非设计问题：

1. 🔴 **线协议的偏移一律是字节，所以必须用 `slice-bytes`，不能用 `slice`**。
   `str.slice(a, b)` 是**码点**偏移（`str.no` 的 doc 明确写了「要按字节偏移切片请用
   `s.slice-bytes()`」）。用它切二进制帧，在第一个 `>= 0x80` 的字节处就错位；
   ASCII 载荷永远测不出来，真数据一定错。`str.slice-bytes` 返回 `?[]byte`，
   所以封了一个 `actor-wire.slice-bytes-str(s, a, b) (out str)` 统一消费。
   `tests/actor-wire.no` 的 `t-link-binary` 用 `0x80 / 0xff / 0x00 / E8 AE A1` 钉住这条。

2. **字节写入器要用 `(self)`，不要用「出参 + push」**。`put-u32(out []byte, v i64)` 里
   `out` 属只读借用组，往里 `push` 会被 `inparmut` 判成「修改只读入参」（警告），
   把它传给另一个同样会写的函数则是**硬错误**。改成 `writer { buf []byte }` +
   `writer.u32 = (v i64) (self)`，写入就是对可写接收者的修改，检查口径与语义一致。

3. **`fd` 是别名，具名常量不能当 fd 用**。`fd = i64`，字面量可以（`.fd = -1`），
   但 `WORKER-FD = 3` 这种具名常量传进 `fd` 形参是
   `cannot assign i64 value to fd variable`。所以 `actor-proc` 用
   `worker-link() (f fd) { f = 3 }` 把字面量转成 fd。

4. **`u64` 没有 `.to-i64()`**（只有 `f64` 有）。要收窄就声明一个 `i64` 局部变量隐式赋值，
   该转换是位保留的：`lo i64 = v & 0xffffffff`。

**已验证的事实**（`tests/actor-proc.no`，28 断言）：`socketpair → fork → dup2(b,3) →
exec(自己, --nolang-actor=<id>) → HELLO/HELLO-ACK → 跨进程双向帧 → STOP → waitpid=0`
整条链路可跑，多字节 state 按字节长度完整往返。**这意味着「spawn 自动拉起子进程」
不需要等编译器改造就能验证**——父进程和子进程用同一个二进制，argv 决定身份。

### 7.7 递归线格式落地笔记（P1-h，`actor_codec.go`）

从"扁平标量列表"改成递归树时，四条实测约束（细节见 §5.3，这里只记**为什么这么选**）：

1. **`actorCodecField` 从 `{name, kind, decl}` 变成 `{name, wire *actorWireNode}`**，另加
   `kind()` / `decl()` 两个方法，让 6 处生成器仍能按 `p.kind` 的写法读。改字段名会波及
   每个模板字符串；加方法只需改定义处。
2. **临时变量名统一由 `actorWireTmp` 发号**（`slen1` / `si2` / `ev3` / `otag6` / `em7` …）。
   早先想用 `src + "-len"` 拼名字，对 `v.tags` 拼出 `v.tags-len`——非法标识符，
   报的是 `setfield: field "tags-len" not found`。递归展开必然多层，靠拼接命名不可行。
3. **`typeDisplayName` 用 `t.String()`，不用 `%T`**。`%T` 给的是 `*parser.NamedType`，
   但报错文本和生成声明都需要源码拼写（`[]point` / `?i64`）。
4. **`actor` 的 encode/decode 分支整段删掉**，只留 `buildActorWireNode` 里一条返回错误的
   分支。留死代码会让后来人以为"再补两行就能用"，而真实卡点在 `fd` newtype（§5.3）。

**同期撞到的两个 HEAD 预存缺陷**（与 codec 无关，已分别处置，别误归因）：

- **`transpiler_stdload.go` 的 `programUsesPrint` 会 nil deref**。merged 里的 std 函数是
  PASS1 收签名、PASS2 才载函数体的，这个遍历跑在中间态上，`st.Body == nil` 时直接崩在
  `st.Body.Statements`。已加一行 nil 检查（对齐 HEAD 意图的最小修复）。
  触发条件是"某个编译单元里存在尚未载入函数体的 std 函数"，与 actor 无关，任何人改 std
  加载顺序都可能撞到。
- **`[]str` 作为方法结果会崩在 `__nolang_vec_free_*`**。同一方法体把结果改成 `[]i64` 就正常，
  所以是 MIR 侧"元素带堆指针的容器 drop"缺陷，不是 codec。`tests/actor-wire-types.no`
  因此改用 `[]i64` 结果 + `[]str` 参数，并在注释里写明这条边界——等 MIR 修好后应把它换回来，
  那样才能覆盖 `[]str` 结果的往返。

### 7.8 枚举 / f64 落地笔记（P1-j）

枚举的生成形状（`actor-wire-enum.no` 16 断言钉住）：

```no
; encode：变体号 + 该变体的载荷，写入一律走生成名 wc1
ev2 = v.geom
ev2: {
    circle(r) -> { wc1.u32(0); wc1.u64(r) }
    rect(w, h) -> { wc1.u32(1); wc1.u64(w); wc1.u64(h) }
    dot -> wc1.u32(2)
}

; decode：tag 分支里解到临时变量，再整体构造（不绑定用户字段名）
etag3 = raw.load-le-u32(off)
{
    etag3 == 0 -> { ef4 i64 = 0; …; v.geom = circle(ef4) }
    etag3 == 1 -> { …; v.geom = rect(ef5, ef6) }
    etag3 == 2 -> v.geom = dot
    -> { return }
}
```

`f64` 走 `to-bits` / `from-bits`（`src/std/number.no` 里的 bitcast，由
`src/builtin/bits.go` 的原生 LLVM 实现支撑）：

```no
wc1.u64(v.ratio.to-bits())          ; encode
fb7 u64 = raw.load-le-u64(off)      ; decode
v.ratio = fb7.from-bits()
```

**为什么不用数值转换**：`-0.0`、NaN、次正规数在十进制往返里会变样，而线格式要的是
"同一份状态"而不是"同一个近似值"。bitcast 是唯一无损的做法。

**普通 enum 不支持是刻意的**（不是遗漏）：`color { red, green, blue }` 全是裸变体时被
parser 判成 `blockEnum` → `EnumDefinition`，在 MIR 里是 **i64 判别值**（见 hir2mir 的
`collectLocalEnumVariants` 注释），不是 struct 值；它与整数之间没有转换，两侧都无路可走。
报错文本直接给出两条出路（加一个载荷变体 / 字段留 i64）。

**顺带发现的预存缺陷**（未修，只在 `src/mir/codegen.go:437` 留了注释）：`supportedLLVM`
用 `len(lt) > 2` 认 `%` 前缀类型，于是**单字符类型名**（`struct s` → `%s`，长度 2）被拒，
报错文本 `unsupported value type %s in func %s` 的第一个 `%s` 又被类型名 `%s` 自己替换掉，
看起来像"格式串没填参数"。改成 `len > 1` 能让这一步通过，但**修不完整**：单字符类型名出现在
函数**签名**里时该函数不会被降级进 `FuncByName`，调用点改报 `unknown callee <f>` ——
换个更难查的错法而已。真正的原因在签名解析那一侧，未查清前不要单独改那一行。

### 7.9 多跳路由与句柄传递落地笔记（P2）

P2 分两步落地：**多跳路由**（层级 id + 转发，`tests/actor-tree.no`）与**句柄传递**
（`actor[T]` 进线格式，`tests/actor-handle-wire.no`）。两条都已跑真进程验证。

**层级 id 让「发给谁」与「写哪条 fd」分开**。P1 的句柄 `id` 就是 `fd`（单跳没有路由，
两者是同一件事）；P2 必须拆开，否则子进程手里一个 `dst` 无法映射到某条具体链路。
现在句柄 `id` 是 `u64` 层级 id，链路由 `actor-route.fd-for(dst)` 按树形算出 ——
**顺带解掉一个死结**：`fd = i64` 是封闭 newtype，与 i64/u64 之间没有隐式赋值，
`id` 是 `fd` 时 `actor[T]` 根本无法进线格式（读不出也写不进）。改成 `u64` 之后
句柄传递才可能。

**路由只发生在事件循环里，永不在 handler 中间**。worker 的循环是
`wait(所有链路) → read-frame → dst != me ? forward : dispatch`。这条约束换来的是
「一次 handler 是原子的」：用户方法体执行期间不会替别人转发，也就不会因为转发
把半截状态暴露出去。

**转发泵（P3-a 已落地）**：`call` 阻塞期间**会**读全部链路，但只做两件事 —— 转发、
或把「给我的帧」压进信箱等外层循环执行。判据仍是上面那条：**执行**永远不在 handler
中间，转发可以。`tests/actor-handle-wire.no` 测的是不依赖泵的路径（父给孙发，根只
负责把帧送进 relay 的链路）；`tests/actor-pump.no` 测泵本身（relay 阻塞时，孙进程的
帧照样被搬过去；到达 relay 的帧入队后仍然执行）。细节 → §7.11。

**`actor[T]` 的解码形状**：`actor[T]` 没有任何字面量语法（`actor[T]{}` 实测报
`setfield receiver has no slot`），所以解码侧造不出句柄值。解法是生成一个出参构造器

```no
actor-wire-handle-<T> = (id u64, gen i64, node i64) (h actor[T]) {
    h.id = id
    h.gen = gen
    h.node = node
    h.pid = 0        ; 不是本进程 fork 的
    h.tmo = 0        ; 不限
}
```

它与 spawn 用的 `actor-handle-<T>(id, pid, tmo)` **刻意分开**：两者入参个数相同、
含义完全不同，合用一个必然出现「把 gen 当 pid 传」这种编译器不会报错的错位。

**`?actor[T]` 的零值靠这个构造器表达**：`zeroLiteralOfNode` 对 `actor` 节点返回
`actor-wire-handle-<T>(0, 0, 0)`（一个函数调用表达式，可作声明初值）。
`?actor[T]` 本身的零值仍是 `nil`（option 节点在上一层）。

**踩到的坑，按代价排序**：

1. 🔴 **`?actor[T]` 曾是堆装箱，且装箱尺寸未知 ⇒ 直接踩坏堆**。
   `llvmSizeAlign` 不认识 `%actor-handle`（它是固定名，不在 `StructFields` 里，
   `structKeyByLLVM` 反查不到），于是 `optLayoutOfPayload` 保守地判定「尺寸未知 ⇒ 装箱」，
   而装箱路径按未知尺寸申请堆块、再按 24 字节结构体写入 —— macOS 在下一个 `free` 报
   `BUG IN LIBMALLOC: malloc assertion "main_address" failed`，`no run` 只显示
   `signal: trace/BPT trap`，栈里全是 libmalloc 的冷路径，看不出任何 actor 相关帧。
   修法是给 `llvmSizeAlign` 补 `case "%actor-handle": {24, 8}`。补上之后
   `?actor[T]` 默认走**内联** `{ i8, [3 x i64] }`（32 字节），句柄传递全程不经过堆。
   注意这条不只影响默认布局：`--option-payload-inline-threshold=8` 时 `?actor[T]` 仍然装箱，
   而**装箱本身现在是对的**（尺寸已知），所以两种布局都能跑（§7.9 末尾的已知限制除外）。
2. **`?actor[T]` 作结构体字段时整块 `{ ... }` 被误判成 match 臂**。
   `classifyBlock` 的「前缀运算符 + 类型名 + 字段终止符」判据要求类型名后紧跟
   `NEWLINE/RBRACE/COMMA`，而 `?actor[T]` 的 `actor` 后面是 `[`。后果不是报类型错，
   而是结构体从未注册，用户看到 `'rr' is not defined` 指着结构体声明那一行。
   修法是在该分支里识别 `actor` + `[`，跳过配对的 `[...]` 再看终止符；
   `parser.ASTVersion` 因此 bump 到 `2026-12-07.1`（旧 blob 会继续提供坏 AST）。
3. **结构体字面量的字段值若是一个调用表达式，值会丢**（预存缺陷，与 actor 无关）。
   `s1{n: f()}` 读出来是 `0`，`s1{n: v}`（裸变量）正常。所以设计 §2.4 的
   `worker{db: dbh}` 只有在 `dbh` 是**变量**时才可靠；写成 `worker{db: mk()}` 会拿到零值。
   绕法：先落变量再进字面量。这条没有修（在 MIR 的复合字面量降级里），已记入待修清单。
4. **`_ = <call>` 会把被丢弃的结果写进另一个变量的槽**（预存缺陷）。实测把 `spid`
   覆盖成 `true`(=1)，于是 `waitpid` 等一个不存在的 pid、`relay 以 0 退出` 失败而报
   `code=157`。绕法是让被调函数**没有结果**（`actor-route.add-child` / `forward` 去掉
   `ok`），或把结果收进专用名（`cok` / `wcode`）。
5. **相邻多目标赋值会把槽合并**：`cid, slot, rok = reserve-child()` 紧跟
   `pid, lk, ok = spawn(...)` 时，前一个的末位 bool 与后一个的首位 i64 并到同一槽。
   绕法：`reserve-child` 去掉 bool，用 `id == 0` 表示「没空间」。
6. **内联 `expr: { ok -> it }` 会污染同函数后续 place-match 的 `it`**（预存缺陷）。
   `actor-route.wait` 里 `fds.push(it)` 因此报「传了 ?i64」。绕法是把带 `it` 的内联块
   抽成独立函数（`dec1` / `cap-for`）。
7. **生成代码里跨分支同名局部会串型**：`actor-worker-main` 每个 type-id 分支的 `st`
   必须带 id 后缀（`st1` / `st2`），否则报
   `parameter 'relay' expects '%relay' but the argument is '%leaf'`。

**已知限制**：`--option-payload-inline-threshold=8`（全装箱）下 actor 栈**跑不通** ——
`tests/actor-proc.no` 19 条里 3 条红（`lifecycle: 握手成功` / `子进程 pid > 0` /
`multibyte: 握手成功`），即 `actor-proc.spawn` 本身失败。这是**装箱 option 的预存缺陷**，
与 `?actor[T]` 无关（改动前后一样），也不影响 CI：ownership gate 只覆盖
`tests/mem-safety/*.no`，不含 actor 档。等装箱路径修好后应把 actor 档加进那个 gate。

### 7.10 监督落地笔记（P2-c：on-down / 崩溃检测 / restart）

监视这一层写起来只有三个概念（「谁死了」「我让它停了吗」「还剩几次额度」），但落地时
踩到两个**都不报错**的坑，各值得一条：

**坑 1：`actor-route.detach` 的深度判据写成 `dd > md`。**
`child-slot(dst, md, dd)` 对任意更深的 `dst` 都能算出「第一跳」的槽位，于是
`detach(孙进程 id)` 会把**自己那个子**从表里摘掉、并关掉它的链路。实测症状是
「给孙进程发一次 stop，之后父进程再也发不出任何消息」——表项没了、fd 关了，而报错
出现在下一次完全无关的调用上（`actor.stop(keeper)` 返回 false）。判据必须是
`dd != md + 1`：只有**直接子**才在本进程的表里。`mark-stop` 同判据（更深的转发只是
「替中间节点带话」，标在中间节点头上就是误报）。

**坑 2：`o.restart: { never -> … / on-failure -> … }`（surface match 的主语是字段访问）
不 load 那个字段。**
IR 里生成的是 `store i64 1, %v46; icmp ne %v46, 0` 和 `store i64 0, %v47; icmp ne %v47, 0`
—— 两次**常量**比较，主语 `o.restart` 从头到尾没有出现。结果第一个臂恒真、第二个臂
恒假，落到哪个臂取决于臂的排列而不是值。它不撞在编译期，只让「`never`」被当成
「`on-failure`」，表现成**默认一直在重启**（于是一个崩溃的子被无声重拉，`on-down`
永远收不到）。绕法是把字段先读进局部再 match（`pl = o.restart` 然后 `pl: { … }`）。
这与 §7.9 坑 6/7 是同一类：**生成代码不要依赖「看起来更自然的那个写法」**。

另外一条**设计约束**（不是坑，是刻意）：重启的整段判定放在
`actor-route.maybe-restart`，不写在生成代码里。生成代码是平铺在一个巨大 match 体内的
语句，共享一套槽分配；三层嵌套 + 一次带返回值的调用实测会把随后 `on-down` 的实参
挤成别的值（`cid`/`wcode` 读错）。手写函数有独立的参数槽，不存在这个形状。
纪律：**能一行调用解决的事，不生成两层嵌套。**

### 7.11 转发泵落地笔记（P3-a）

`call` 的等待循环从「只 poll 自己那条链路」改成「poll 全部链路」，中间多了两个模块级
数组（`actor-pump` 的信箱）。落地的形状很小，但打出了**四个**互不相干的 bug，其中两个
是既有的、被这次改动第一次踩到的。

**形状**：`actor-pump` 持有一个环形信箱（`Q-LINK` / `Q-HEADB` / `Q-BODY`，256 帧、
64 MiB 字节预算）。两个取帧入口，方向不同：

| 入口 | 谁用 | 先看信箱？ | 行为 |
|---|---|---|---|
| `recv(timeout)` | 事件循环 | 是 | 有暂存帧就先派发（它们先到），空了才 poll |
| `next-link(own, timeout)` | `call` | **否** | 只读链路；信箱满时退回「只等 own 这一条」（背压） |

`call` 的循环体只有三条臂：回执且 seq 匹配 → 返回；`dst != me` → `forward`；
`dst == me` 但不是回执 → `put` 入队，**不执行**。

**坑 1（既有，第一次被踩到）：`actor-route.wait` 在根进程里 poll 了 stdin。**
根进程没有上行，`UP` 是模块级默认值 **0**，而 0 是 stdin。测试环境里 stdin 通常是
`/dev/null`（永远可读、读到 EOF），于是 `poll` 立刻返回下标 0，`link-at(0)` 给出
`UP = 0`，`read-frame(0)` 读不到一个完整帧头（v2 起是 56 字节）⇒ `call` 判「链路已坏」直接失败。
症状极具误导性：**同一个方法在子进程里调没事、在 `main` 里调就 `nil`**，而 fd 号、
链路、协议全都对。P1 不显形是因为那时 `call` 只 poll 自己那一条，从不经过 `wait`。
修法：`wait` 在没有上行时塞 **-1**（`poll(2)` 对负 fd 的行为是「忽略、revents 置 0」）。

**坑 2（既有，第一次被踩到）：`actor-route.fd-for` 用「比我深」当「是我的后代」。**
深度 1 的 `0x02` 发给深度 2 的 `0x0102`，后者比前者深，但它挂在 `0x01` 下面，跟
`0x02` 是**堂兄弟**。判据必须是前缀 `dst >> (8*depth(me)) == me`（根是特例：一切
非零 id 都是后代）。写成 `dd > md` 的后果是这类帧被当成下行、`child-slot` 算出一个
本地没有的槽位、`index-of` 返回 -1 ⇒ **静默丢弃**：不报错、不转发、不计数。
症状是「同一句 cast 从 `main` 发得出去、从兄弟节点发不出去」。

**坑 3：`actor-pump.pop` / `.push` 与容器内建同名。**
`push`/`pop` 是 `[]t` 的内建方法名。即使写成限定形式 `actor-pump.pop(...)`，checker
也先命中内建 —— 报 `function returns 1 value(s) but 4 target(s) provided`，而内建
`pop` 返回 `?t`，于是取帧永远拿到 nil（信箱里明明有帧）。改名 `put` / `take` 即解。
**std 里给函数起名要避开容器内建方法名**（`len`/`push`/`pop`/`clear`/`contains`/`eq`）。

**坑 4：在条件块里给模块级变量赋值不生效。**
`put` 原本把 `Q-N = inc1(Q-N)` 写在 `hb: { ok -> { … } }` 这个嵌套块里：函数返回
`true`，但 `depth()` 仍是 0，下一帧就被当成「队列空」。条件块里**只许读全局、只许
写局部**；要改全局就在函数顶层改。这与 §7.10 的「生成代码别用看起来更自然的写法」
是同一条纪律的另一个面：**槽分配对「写在哪个块里」敏感**。

**一条被证伪的猜想**（记下来免得再试）：`sender.arm` 不带 `(self)`、也没有结果时，
这条 cast 到了对端**一次都不执行**（方法体里的 print 一条都不出）；加上 `(self)`
就正常。原因未查清，但 `(self)` 是显式声明「这条消息会改接收者状态」的唯一手段，
cast 形的消息方法一律带上它。

**验收**：`tests/actor-pump.no`（5 断言）。拓扑是 `main` + `sender` + `relay`，`relay`
下挂 `busy`（`slow` 阻塞时等的那一个）与 `idle`（转发目标，必须空闲才能立刻收帧）。
两条判据分别对应泵的两种动作：`idle` 记下的 `touch` 时刻必须**早于** `slow` 的返回
时刻（证明 main 与 relay 都在阻塞中搬了帧），`relay.get-note()` 必须是 7（证明阻塞
期间到达的帧入队、没丢、也没被就地执行）。

### 7.12 等待链与环检测落地笔记（P3-b）

实现落在新模块 `src/std/actor-chain.no`（等待链、环判据、诊断、CALL 载荷前缀）+
`actor-wire.KIND-DEADLOCK` + `actor-send.call`/`await` 拆分 + 生成端事件循环的
`actor-chain.enter` 调用。

**四个坑，每个都改过一次设计**：

| 坑 | 症状 | 结论 |
|---|---|---|
| **链里只存 id** | 父调子逾时返回后，子迟到的回调被误报成死锁 | 每条边存 `(id, seq)`，判据比的是「我**当前**在飞的序号」。`(id,seq)` 同时让「我等过」与「我在等」可分 |
| **`enter` 与 `reject` 合成一个函数** | `call` 阻塞期间判环会把 `C-*` 覆盖掉，等它返回后 handler 再发请求就带错链 | 分两个：`enter`（事件循环，写 `C-*` + 剥前缀）与 `reject`（阻塞期间，只判不写）。**不写**是因为 `C-*` 是「把我带到这里的那条链」，handler 后面还要用 |
| **`C-N` 只在带链的帧上清** | 一次 CAST 触发的 handler 拿着上一条 CALL 的陈旧链发请求 ⇒ 凭空多出一条等待边 | `enter` 无条件调用，`C-N` 在那里清零（不论帧有没有 `FLAG-CHAIN`） |
| **`WAIT-SEQ` 登记/清除散在 `call` 里** | 等待循环有五个 return，散着写必漏一处；漏清除的后果是「我不等了，别人看我还像在等」 | 拆 `call`（取号、拼链、登记、清）与 `await`（等待循环），登记与清除只有一对出入口 |

**顺带修掉的一个既有 bug**：迟到的回执到了**事件循环**会被按 `mid` 派发，于是
「回执载荷被当成参数」再执行一遍那个方法。实测症状是「父调子逾时之后，父进程莫名
多出一个子 Actor」（回执的 mid 恰好等于父进程某个少参方法的号）。修法是在派发前把
`REPLY` / `DEADLOCK` 的 `cmid` 打成 `-1`（丢弃）。回执是端到端的，中间节点与超时后
的调用方都不该消费它。

**一个编译器坑（影响所有模块级变量）**：模块级变量赋**字面量 0** 实测不生效
（`WAIT-SEQ = 0` 写进去、`wait-seq()` 读出来还是旧值）。经参数传进来就正常
（`set-wait(0)`）。所以 `clear-wait` 写成 `set-wait(0)`、`C-N` 的清零写成
`clear-count(0)`。这不是 actor 的问题，任何 `X = 0` 形式的模块级清零都会踩上。

**验收**：`tests/actor-deadlock.no`（7 断言）。三条主判据各自对应一个「看起来像 bug
但不是」的边界：

1. **真环**（父阻塞着等子、子回调父）：立刻回绝，`< 200ms` 拿到 nil，且被回绝的
   `back` 一次都没执行（返回值不是 42）。
2. **不是环的回调**（子回调父、父空闲）：照常执行，拿到 42。少了这条，检测就退化成
   「谁回调我就报死锁」。
3. **陈旧等待边**（父先逾时、子 300ms 后才回调）：不能报死锁，回调照样拿到 42。

判据为什么是**耗时**而不是返回值：真死锁、误报、逾时三种形态最终都给调用方一个
nil，返回值分不开它们；能分开的只有多快拿到。

---

### 7.13 背压验收与观测面落地笔记（P3-c）

P3 收尾的两件事：把 `next-link` 的**退化分支**真正测出来，以及给出「运行时到底做了
什么」的观测手段。

#### 背压验收（`tests/actor-backpressure.no`，5 断言）

退化分支从 P3-a 落地起就写在 `actor-pump.next-link` 里（`full()` 为真 ⇒ 只 wait
own），但**从没有断言过**。没有验收档的分支在重构里会静默腐坏，而它腐坏的症状恰好
是「消息丢了」。

三个实现细节，都是为了让这件测试可写：

| 细节 | 为什么 |
|---|---|
| `actor-pump.set-limit(n)` | 正常上限 64 MiB，填满需要几十万帧，验收档付不起。上限调到 **1 字节**后一帧入队即满 —— 退化**触发条件**与上限大小无关，测到的路径和生产是同一条 |
| `set-limit` 在 **relay 进程**里调 | 信箱是进程内单例，每个进程一份。在 main 里调只改 main 的 |
| `actor-stats` 的 `degraded` 计数 | 唯一能区分「退化分支走过」和「帧恰好都被正常路径收下」的观测点。耗时、顺序都分不开 |

拓扑是 `main → relay → {busy, spam}`；`relay` 阻塞在 `busy.work(400)` 里，`spam` 在
t=100 连发 6 条 `relay.note(i)`。判据四条：`degraded > 0`、6 条全部执行（`count`）、
顺序保持（`last == 6`）、`dropped == 0`。

#### 计数器（`src/std/actor-stats.no` + `actor.stats()`）

六个单调计数：`recv` / `sent` / `fwd` / `queued` / `degraded` / `dropped`；`actor.stats()`
返回的快照另带 `depth` / `bytes`（从 actor-pump 现取）。

🔴 **计数点必须放在 `actor-wire` 的 `read-frame` / `write-frame`，不能放在
`actor-send`**：回执是**生成代码**直接调 `write-frame` 写的，不走 `actor-send`。挂在
`actor-send` 上时，所有回执的 `sent` 都会漏掉 —— 实测 worker 被调 4 次后 `sent` 读到
0，而「已发出 4 条回执」显然该算 4。

🔴 **无结果的方法在调用点被编译成 cast，cast 不回执**：`work.hit(v) (self)` 这种「只
写字段」的方法调 4 次，`sent` 一条都不涨。要测 `sent` 就用**有结果**的方法。

⚠️ **`sent` 在 handler 内「滞后一格」**：回执是在 handler **返回之后**才写的，所以
handler 里取到的快照不含本次回执。断言必须是 `>=`，不是 `==` —— 写成 `==` 会红，
而红的理由不是计数器坏了，是把「已发出」理解成了「将要发出」。

#### trace（`src/std/actor-trace.no`）

`NOLANG_ACTOR_TRACE=1` 后每搬一帧向 stderr 打一行：

```
nolang-actor recv kind=call src=0 dst=1 mid=1 seq=1 lk=3 bytes=17
```

三个坑：

| 坑 | 症状 | 修法 |
|---|---|---|
| 用 `eprint` 打整行 | 多进程并发时日志被撕成 `nolang-actor recvnolang-actor sent ...` | `eprint` 是**先 write 正文、再单独 write 换行**（`@eprint_nl`），两步之间别人插一行就断。改成自己拼出带 `\n` 的整行、`fs.write` 一次写 —— 小于 `PIPE_BUF` 的单次 write 对 pipe/tty 是原子的 |
| `lk fd` 进模板 | 打成占位符 `<fs.fd>` | 具名模板不认 `fd` 类型。参数改成 `i64`（`fd → i64` 在实参位置允许） |
| `kind=4` 给人看 | 要对照协议表才能读 | 加 `kind-name` 映射（`hello`/`call`/`reply`/…），未知号返回 `other` 而不是报错 |

trace **只打帧头，不打载荷**：载荷是用户数据，写进日志既毁性能又毁隐私。要定位
「内容不对」请用业务侧计数器。

`enabled()` 惰性读一次环境变量（`ON = -1` 未初始化哨兵）—— `getenv` 是系统调用，
每帧一次会把转发路径的性能打下来；关闭时这条路径的全部代价是一次 `ON > 0` 比较。

**验收**：`tests/actor-stats.no`（9 断言：`recv`/`sent` 随收发增长、`fwd` 在转发路径
上增加、`dropped` 恒 0）。22 个 actor 档共 **355 断言**全绿。

#### 「本进程」的边界

`actor.stats()` 只能看**本进程**的计数 —— 别的 Actor 的那份在别的地址空间。要观测子
Actor，得在它的方法里读、把值回传（`?T` 消息已经能做）。跨进程直接取计数的
`h.stats()` 是 P5 的保留方法。

---

### 7.14 基准设施落地笔记（P4-a）

**结论在 `bench/actor/BENCHMARK-actor.md`**，这里只记「为什么这么测」和踩到的坑。

#### 形状

`bench/actor/actor-bench.no` 是一个**普通程序**，不是验收档：跑一遍打印一张表，
不做断言。理由是延迟数字与机器、负载、时钟精度强绑定 —— 把它写成断言，红的那
天你分不清是运行时退化了还是机器被占了。所以它只回答量级与比例，进 CI 的只有
「编得出来」（`no fmt -d` 零差异）。

`bench/actor/collect.py` 跑 N 轮取 p50 中位数。跨批次抖动（实测 spawn 3.2–4.9 ms）
比批次内（±5%）大得多，单轮数字不可直接引用。

四条指标各自的用途：

| 指标 | 回答什么 |
|---|---|
| `fork`+`exec /usr/bin/true`+`waitpid` | spawn 的**地板**：操作系统收的那笔 |
| `actor.spawn` | 地板 + 运行时（握手、路由表、子进程初始化） |
| 载荷扫描（2 B … 16 KiB） | 每字节多少钱 = 共享内存的收益上界 |
| `encode-frame` 纯内存 | 每字节里有多少是编解码，多少是内核 |
| 1 跳 / 2 跳 | 每多一跳的代价 = 直连升级的收益上界 |

**预校验**：每条指标在计时前先跑一次真调用并打印 `got / expect`。基准最坏的失败
模式不是数字难看，是「测了一个什么都不做的操作，数字还很好看」。

#### 口径

- `time.now-ns` 的底层是 `clock_gettime(0)` = **CLOCK_REALTIME**，本机步进
  **1 µs**。所以：分位数用逐次样本（量化误差 ≤1 µs），**均值一律用整批总耗时
  除次数**（把量化误差摊掉）。逐次计时对 cast 完全没意义（一次 cast 的耗时正好
  落在量化格里），cast 只报批吞吐。
- 非单调钟 ⇒ 只适合秒级短跑，NTP 阶跃能让长跑的差值为负。

#### 三个坑

1. 🔴 **顶层的 i64 算术辅助函数不能叫 `div` / `sub` / `add` / `mod`。**
   这些名字与 std 方法同名（`int.div`、`float.div`、`time.sub`、`set.add`、
   `int.mod`），而一个裸调用 `div(a, b)` 会被解析成**方法调用** `a.div(b)` ——
   返回 `?int`，于是 `x = div(10, 2)` 里的 `x` 悄悄变成 `?i64`（打印成
   `some(5)`，而且带着一次装箱/释放）。更坏的是**当你自己也定义了同名函数时，
   选中哪一个不确定**：实测同一份源码连跑 15 次，`some(...)` 出现在哪个变量上
   每次都不一样（15 次里只有 1 次全裸值）。目前没有任何诊断，所以只能用
   「一眼不像方法名」的名字（本档用 `wrap-div` / `wrap-sub` / `wrap-mul` / `inc1`）。
   这一条不只影响基准 —— 任何用户代码都会中。
2. **`?actor[T]` 参数接不了已经解包的句柄**（`%actor-handle` vs
   `%option__x25actor_x2dhandle`，报 `m1rcg000`）。所以「2 跳」那条没让 relay 把
   孙进程句柄交给 main，而是让 relay 在自己的 handler 里 `proxy` 转发 ——
   这本来也是跨层调用最常见的样子。
3. **`(self)` 与结果位不能同时用**（两个会真的变成两个返回值，codec 按「self 不是
   消息结果」只解一个）。需要「既改字段又回值」就拆成两个方法，靠同链路 FIFO 定序。

#### 结论（推导见 BENCHMARK-actor.md）

- spawn **3.3 ms**（地板 2.5 ms + 运行时 0.8 ms）⇒ 万级串行启动 ≈33 s。**池化是
  第一优先**，只优化运行时那 23% 收效有限。
- 载荷往返 **22.7 ns/B ≈ 44 MB/s**，其中编码占 40%；另外两处逐字节循环在
  `str.slice-bytes` 与 `[]byte.to-str`。⇒ **先做批量追加/免校验转 str 的原语**
  （memcpy 级），再谈共享内存 —— 共享内存省的是内核拷贝，省不掉编码。
- 2 跳 = **2.05 ×** 1 跳 ⇒ 每跳一次完整往返。⇒ 直连升级只在深树有意义，
  先量树深分布再决定。

#### 补记：P4-2 之后复测（2026-12-08）

见 `bench/actor/BENCHMARK-actor.md` 的「P4-2 复测」表。要点：

- 两条 memcpy 级内建落地后，载荷边际 **22.7 → 4.1 ns/B**（≈244 MB/s），
  恰好等于纯 `encode-frame` 的 4.1 ns/B ⇒ **解码不再是瓶颈**，
  剩下的边际全是编码（request + reply 各一遍）。
- 因此「共享内存」的收益上界被压到内核拷贝那一层 —— 而那一层已经淹没在
  编码里。下一步要提速只能动线格式/编码器，不是动传输。
- 小消息固定开销仍是 **10 µs**（2 B 往返），这是 P4-1 与批处理的地盘。

#### 补记：P4-1 之后复测（2026-12-08）

细节见 §7.16。要点：

- spawn **3.6 ms → 池命中 p50 36 µs / p95 73 µs**（mean 376 µs，含 stop），
  预热成本 478 µs/个 ⇒ 拉起 5 个 Actor 即回本。fork+exec 那道 2.0 ms 地板
  从此不在 spawn 的关键路径上。
- 小消息（2 B 往返 11 µs）与 1 KiB 往返（26 µs）**没变**：池省的是「拉起进程」，
  不是「每次调用」。这两条要再降只能动事件循环的轮询粒度或批处理，属于 P5。

### 7.15 P4-2 落地笔记：两条 memcpy 级字节原语

#### 改了哪两处、为什么是它们

基准把往返的边际成本拆开之后，剩下的逐字节循环只有两处：

| 函数 | 旧实现 | 复杂度 |
|---|---|---|
| `[]byte.to-str` | 逐字节 `cs.push(.[i] & 0xff)` 堆 `[]char`，再 `str.from-chars` 走**第二遍** | 2 × O(N) 循环 + 2 次分配 |
| `str.slice-bytes` | `buf[i] = .byte(start + i)`，每个字节一次方法调用 + 一次越界检查 | O(N) 循环 |

两者的语义都是**纯数据搬运**：`[]byte.to-str` 的 doc 明写「1:1 拷贝、按构造
不会失败」，`slice-bytes` 也已经把夹取做完。所以循环体里除了一次 memcpy 该做
的事，只剩每次迭代的调用与检查 —— 这种代码属于编译器，不属于 std。

#### 两个内建

```
str.from-bytes(bs []byte) (s str)              ForwardFunc "str-from-bytes-copy"
    PUBLIC 安全构造器：alloc(len) + memcpy，len = cap = n，结果拥有独立缓冲。
    与 _from-bytes 的区别是所有权（后者接管调用方缓冲，故模块私有）；
    与 from-chars 的区别是路径（后者走 []char，逐元素 trunc i32→i8）。

s._slice-bytes-raw(start, end) (buf []byte)    ForwardFunc "str-slice-bytes"
    PRIVATE 原始切片器：alloc(n) + memcpy。调用前必须已夹好边界且 start < end。
```

**职责划分**：夹取（`start<0 → 0`、`end>len → len`、`start>=end → nil`）留在
`str.slice-bytes` 的 std 代码里 —— 那是可见、可审计的策略；内建只做搬运。
把夹取搬进内建会让「边界策略」藏进 Go，而边界策略是语言语义的一部分。

#### 三个坑

1. **`no test <file>` 的档必须有 `runner.summary()` + 退出逻辑。** 只调
   `runner.eq` 不调 `summary()`，进程会**零输出、RC=0** —— 看起来像「档被跳过」，
   实际断言全跑了（失败时只吐 `FAIL: eq - …` 那一行）。新档
   `tests/bytes-batch.no` 就是先踩了这个坑。
2. **`t-*` 函数末尾必须显式调用**（`t-copy-roundtrip()` …）。runner 不会自动发现。
3. **改字节原语会让时序敏感的档更易抢跑。** `tests/actor-backpressure.no` 原来
   `slow` 一返回就读 stats，实测 10 次里 2 次读到 5 条（帧还在内核缓冲里，要等
   下一轮 poll）。**帧级背压本来就不承诺「回执一到就全处理完」**，把它写成断言
   等于断言 poll 顺序。修法是轮询等 `c == 6`（上限 2 s，真丢帧仍会红）。

#### 验收

- `tests/bytes-batch.no` 新增 **18 断言**（1:1 字节拷贝含非法 UTF-8、空切片、
  范围夹取三种边界、64 KiB 抽 4 点）。
- 22 个 actor 档 **355 断言**全绿（backpressure 修稳定化后 12/12 连绿）。
- `no test test-std` **131 档 / 7689 断言 / 0 红**。

---

### 7.16 P4-1 落地笔记：预热 worker 池

#### 为什么池化的是「exec」而不是「fork」

基准把 spawn 拆成三段（§7.14 表）：**裸 fork+exec+waitpid 地板 2.0 ms**、
**完整 spawn 3.6 ms**、运行时自己占 1.6 ms（44%）。所以「优化 spawn 代码」
的天花板是 44%；要跨过 fork+exec 那道地板，只有两条路：

| 方案 | 省下 | 代价 |
|---|---|---|
| **纯 fork 不 exec** | 整个 2.0 ms | ❌ 正确性：父进程的信箱、其它 Actor 的 fd、协程队列全被复制进子进程，每个隐藏全局都是 fork 安全陷阱 |
| **预热池**：提前 fork + exec 空闲 worker | 命中路径上的 2.0 ms | 空闲期占一份进程；预热要一次性付费 |

池化的关键点是**保持 exec**：池员与现拉的 worker 走完全相同的引导链，唯一
差别是 argv 里的 type-id 写**哨兵 0**、且引导完不握手（阻塞在 `accept-hello`
的读上）。真实 type-id 在握手时从 HELLO 读 —— `actor-worker-main` 本来就用
HELLO 里的 `tid` 派发（`build/actor_codec.go`），所以池**不引入第二种进程
形态**，worker 侧零分支。

#### API

```
用户面（src/std/actor.no，薄包装）：
actor.prewarm(n)   → 本次新拉起几个；按水位补齐，重复调幂等
actor.pool-size()  → 当前空闲数
actor.pool-clear() → close + kill + waitpid 全部池员，返回回收个数

底层（src/std/actor-proc.no）：
actor-proc.prewarm / pool-size / pool-clear / pool-hits / pool-misses
```

公开面只放 `prewarm` / `pool-size` / `pool-clear` 三个：用户只该知道「要不要
预热、池里还有几个、怎么关」。`pool-hits` / `pool-misses` 是排障口径（判断
「池真的被用上了」），留在 actor-proc 里 —— 它们不是业务语义。

`spawn` 内的顺序改成：`pool-take()` → 命中则 `handshake()`；失败才
`close + reap + POOL-MISSES++` 并**回退现拉**。池是优化，不能成为新的失败源。

**不做自动回补**：取走一个之后就地再 fork，会把 1.4 ms 的 fork 地板重新塞回
spawn 的关键路径（3.6 ms → 2.2 ms，白做）；而后台回补需要「池员就绪」这条
额外事件源，属于 P5 的量。所以预热是**显式的一次性动作**。

#### 四个坑

1. 🔴 **条件块的括号/箭头不是风格，是语法。** 三种形态各有其义（`docs/docs/lang/syntax.md`
   §流程控制、`.agents/rules/nolang-app-red-lines.md` §4）：
   - `(cond) { … }` = **while 循环**（fmt 默认前置式；后缀式是 `{ … } (cond)`）；
   - `(cond) -> stmt` = **一次性 guard** —— 与循环只差一个 `->`，guard 漏写就是死循环；
   - `cond -> stmt` / `{ cond -> … }` = **if 的推荐形态**（`if/elif/else` 已 deprecated）。

   裸写 `cond { … }`（无括号无箭头）会被解析成「一条表达式语句 + 一个**无条件执行的块**」——
   条件为假时块照样跑，编译期一声不响。这里表现为「空池也去 `pop()`」→ 段错误 RC=139，
   `lldb` 才看出是 `ldr x9, [NULL, x8, lsl #3]`。所以本文与 std 一律：
   **循环 `(整个条件) {`，守卫 `(cond) -> ` 或裸 `cond -> `**。
2. 🔴 **`prewarm` 只 fork，exec 是异步的。** 预热完立刻 spawn，量到的是「池员
   的 exec 还没跑完」（不会失败，只是几百 µs 到几 ms）。基准里必须先把 exec
   的尾巴排掉再计时，否则 p50 被少数未就绪池员拉歪，看着像「命中也要 500 µs」。
3. ⚠️ **`POOL-PIDS` / `POOL-FDS` 必须成对 push/pop**（并行数组）。错位的症状
   是「池命中后握手超时」——fd 配到了别人的 pid。
4. ⚠️ **模块级计数器不能写 `X = X + 1`**（算术返回 `?i64`，且模块级赋
   字面量 0 不生效），统一走 `bump(v)` 这个显式 helper。

#### 数字（同一台机器，`bench/actor/actor-bench.no`）

| 指标 | P4-a | P4-1 |
|---|---|---|
| 裸 fork+exec+waitpid 地板 | 2055 µs | 2055 µs（不变） |
| spawn（fork+exec+握手） | 3606 µs | 3606 µs（不变，未预热路径） |
| **spawn（池命中）** | — | **mean 376 µs / p50 36 µs / min 30 µs** |
| prewarm(30) 成本 | — | 14.3 ms 批，≈478 µs / 个 |
| 命中率 | — | 30/30（`pool-hits` 差额核对） |

**盈亏平衡点**：预热 478 µs/个 vs 每次命中省 ~3.2 ms ⇒ **拉起 ~5 个 Actor 就回本**。

#### 验收

- `tests/actor-proc.no` 29 → **65 断言**：池命中两次的完整生命周期、state 不串号、
  池空回退现拉且**不算 miss**、`prewarm` 幂等、`pool-clear` 回收且幂等、
  坏 fd 上 `handshake` 返回 false 而不是崩、`actor.*` 三个薄包装委托成立。
- 22 个 actor 档 **391 断言**全绿。

---

## 7.17 树深扫描落地笔记（2026-12-08）：两个真缺陷 + 一个决策翻转

**动机**：§10 的风险表写着「直连升级只在深树有意义 —— 先量树深分布再决定」。
但手上只有 1 跳 / 2 跳两个点，「每跳一次往返」是外推出来的。补扫描时发现：
**深度 ≥3 的树从来没跑通过**，所以这条外推既没有实测、也不可能有人发现它错。

### 缺陷 1：层级 id 的移位算错了（已修，`src/std/actor-route.no`）

`reserve-child` 与 `id-of-slot` 都写成 `cid = ME << (depth(ME) * 8) | slot`。
id 是**累进编码**（`0x0101` = 第 1 层第 1 个的第 1 个），ME 已经把祖先那几层
带在身上，所以正确公式是 `ME << 8 | slot`。

- 2 层时 `depth(ME) = 1`，`1*8 = 8` **恰好等于正确值** ⇒ 一直没暴露。
- 3 层时 `2*8 = 16`，子 id 变成 `0x01010001` 而不是 `0x010101`。

`fd-for` 的后代判据是同一个错误的另一面：`dst >> (8*depth(me)) == me` 只在
「ME 的深度恰好等于相对深度」时成立（也就是 2 层）。3 层起所有帧都被判成
「非后代」⇒ 统统走上行 ⇒ 绕回根。**症状是 `nolang: actor deadlock: 0 -> 1 ->
257 -> 0`**：看起来像环检测在正常工作，其实就是路由把帧往根推。

修法：三处统一成「左移一格 / 按相对深度移」，并把判据改成分步
（`sub = depth(dst) - depth(me)`；`sub <= 0` ⇒ 上行；`dst >> 8*sub == me`）。
`child-slot` 本来就是按相对深度算的，没有这个错 —— 它旁边的注释甚至解释过
「不能用 me 的深度直接移」，但同一条规则没推广到另外三处。

### 缺陷 2：`?actor[T]` 字段的隐式零值曾是 `some(零句柄)`（已修）

链尾靠「kid 没初始化 ⇒ 是 nil」判终点。实测（修前）`?actor[T]` 字段全零时
`h: { ok -> … nil -> … }` 走的是 **ok**，`it` 的 id = 0 —— 也就是 **main**。
链尾于是把 ping 折回根进程，环检测报 `0 -> 1 -> … -> 0`（与缺陷 1 的症状
一模一样，两个缺陷叠在一起时才最难分）。

- 根因不是「句柄特殊」，而是**零值语义**：`?T` 的表示是「tag 0 = some、
  1 = nil」，`zeroinitializer` 因此等于 `some(零载荷)`。对 `?i64` 只是看着
  无害的 `some(0)`；对 `?actor[T]` 载荷 0 恰好是根进程的句柄 —— 一个合法但
  危险的值。
- **语言正典本来就说 option 的零值是 `nil`**（`docs/docs/lang/code-style.md`
  写的是「返回时未赋值的 out 参数补零值：option → `nil`」）。只有「返回补零」那
  一条路径守规矩，其余三条初始化路径（struct 字面量、模块级常量、无初始化
  声明）全走 `zeroinitializer`，与正典不一致。
- **修法（已落地）**：在这三条路径上把缺省的 option 字段写成 nil，而不是改
  tag 编码（那会动 option 的全部读写与 codec）：
  | 路径 | 入口 | 机制 |
  |---|---|---|
  | 函数内 struct 字面量 | `lowerStructLit` | `seedMissingOptionFields` 对未提及的 option 字段补一条 option 型 `OpConst`；与手写 `kid: nil` 的指令序列完全一致 |
  | 模块级 struct 常量 | `foldStructLitConst` | `nilOptionConstText` 拼 `%option_<key> { i8 1, [K x i64] zeroinitializer }` |
  | 无初始化声明 / 常量零值 | `emitConst` 的 struct 分支 | `structZeroConstText` 递归穿透嵌套 struct，把 option 字段换成 nil 的整型常量文本 |
- 回归网：`tests/option-field-zero.no`（四条路径各一条断言）、`tests/actor-depth.no`
  与 `bench/actor/depth-bench.no` 都改成 `link{}` 空字面量，**不写** `kid: nil`。
- 残留：`?T` 的 tag 编码没动 —— `zeroinitializer` 在「整个 option 值」的零值
  路径上仍是 `some(0)`，只是所有**字段/常量**初始化点都已经改写成 nil 了。
  若将来出现新的零初始化入口（例如新的容器元素零值），要复查它是否也补 nil。

### 缺陷 3：空的 `#{actor}` 类型不生成 codec（未修，未深查）

`l1 { }`（零字段的 Actor）会让 `collectActorCodecSpecs` 漏掉它，于是别的类型的
codec 引用 `actor-wire-handle-l1` 时报
`unknown callee actor-wire-handle-l1`。加一个字段就正常。推测是空 struct 在
parser 侧被折叠了，未验证。真实影响面小（没人写零字段 Actor），但错误信息
指向 codegen 而不是 `l1` 的定义，属于「难查」那一类。

### 数据（M1 Pro，5 轮 p50 中位数）

| 跳数 | 2 B | 增量 | 1 KiB | 增量 |
|---|---|---|---|---|
| 1 | 13 µs | — | 31 µs | — |
| 2 | 28 µs | +15 | 64 µs | +33 |
| 3 | 50 µs | +22 | 107 µs | +43 |
| 4 | 63 µs | +13 | 144 µs | +37 |
| 5 | 85 µs | +22 | 174 µs | +30 |
| 6 | 98 µs | +13 | 223 µs | +49 |
| 7 | 130 µs | +32 | 267 µs | +44 |

拟合：**2 B ≈ 19.5 µs/跳**、**1 KiB ≈ 39.3 µs/跳**。大载荷的每跳惩罚翻倍，
因为每跳都要重新编解码一遍（`encode-frame` 4.1 ns/B）。

### 决策：不做直连升级（§10 的结论翻转）

原推论是「2 跳严格 2 倍 ⇒ 深树值得直连」。数据把它推翻：

1. **收益绝对量很小**：7 层最深，2 B 省 117 µs、1 KiB 省 236 µs。
2. **回本门槛极低**：建立直连 = `connect` + HELLO ≈ 一次往返 ⇒ 调用 2 次就回本。
   延迟侧完全不构成理由，也就不需要「量树深分布」这个前置条件了。
3. **真正的代价在边表**：每对 (src, dst) 一条 UDS，fd 随边数线性涨；深树通常
   伴随大扇出，正好是最容易爆 fd 的形状。
4. **跨机时被网络淹没**：117 µs 对一次 100 µs–10 ms 的 RTT 是噪声，而 P5 的
   全部价值都在跨机。

⇒ 深树的正确对策是**扁平化**与「别把大消息塞进深树」，不是加一层传输优化。
§10 与 §9 的 P4 行按这条修订。复现：`make bench-actor-depth`。

## 7.18 P5 最小闭环落地笔记（2026-12-08）：节点 + 跨节点单跳

**范围**：`actor.node` / `actor.connect` / 跨节点 cast·call·stop·sync 的**单跳**
（A ↔ B 直连，经双方根进程的网关）。远程 spawn、`opts{addr}` 子节点、多点中转、
帧头 v2 的 `gen`/`hop` 明确**不在**这一批 —— 先把「两棵树通过一个出口说话」跑通，
因为它同时验证握手、投递判定、回程路由三件事，而这四件事各自都能独立错。

### 落地面

| 层 | 文件 | 内容 |
|---|---|---|
| 新建 | `src/std/actor-node.no` | 节点表（node→fd，上限 8）、`NODE-HELLO`/`NODE-ACK` 握手、`deliver` 三分支判定、poll 槽位（listener + 8 条对等链路，恒定 9 格） |
| 改 | `src/std/actor-wire.no` | `KIND-NODE-HELLO = 11` / `KIND-NODE-ACK = 12`。**不复用** `KIND-HELLO`：那个是父子进程握手（载荷带 type-id 与 state-blob），语义完全不同，合用会让「谁来解这个包」变成靠帧的来路猜 |
| 改 | `src/std/actor-route.no` | `forward` 开头加跨节点分支（**必须在树路由之前**）；`wait` 的 poll 表加节点区段；`link-at` 的三段式反解 |
| 改 | `src/std/actor-pump.no` | `next-link` 内部消费节点事件（listener → accept；对等链路 → deliver），只把「给我的帧」返回 |
| 改 | `src/std/actor-send.no` | `route-to` + `cast-at`/`call-at`/`stop-at`/`sync-at`；无 `-at` 的版本变成薄包装 |
| 改 | `src/std/actor.no` | `node-opts`、`node()`、`connect()`、`my-node()`、`node-serve()`、`reap()` |
| 改 | `src/build/actor_codec.go` | 句柄的 `node` 参与发送（`cast-at`/`call-at`/`stop-at`/`sync-at`）；两条回执路径补 `src-node`/`dst-node`；worker 从 HELLO 继承节点号 |

### 两个刻意的设计取舍

**① `MY-NODE` 是随机数，不是 `hash(host:port)`。** 同一地址会重启、也会被容器
复用，哈希等于宣称「还是上次那个节点」—— 那正是要避免的假身份。随机 + 握手
比对才诚实（冲突就拒绝连接）。代价是 id 不能当「同一性」用，那由 `gen` 负责
（§5.1.4）。

**② 本地帧的 `dst-node` 恒为 0（哨兵），不是 `MY-NODE`。** 判据因此只需要一次
比较（`dn == 0 || dn == MY-NODE`）；而写 `MY-NODE` 会让「本地发的帧」与「远端
发来的帧」长得一样，中转时就分不清该进树还是该再出去。

### 🔴 真缺陷：模块级变量的赋值会**静默**落到一个遮蔽的局部变量上

这一批里最贵的坑，与 Actor 无关，是编译器的：

```no
LISTEN-FD i64 = 0                       ; 模块级
set-listen = (f fd) { LISTEN-FD = f }   ; f 是 fd（newtype，不是 i64 的别名）
listen-fd  = () (f fd, has bool) { f = LISTEN-FD; has = LISTEN-FD > 0 }
```

`set-listen` 里读得到新值，**别的函数永远读到 0**。症状：`actor-route.wait` 把
listener 当成「没在监听」，poll 表全填 `-1`，网关死等，客户端卡在握手 —— 看起来
就是「网络不通」，而链路、协议、fd 号全对。

**机制**（`src/mir/hir2mir.go`，`global_writeback_plain_test.go` 记着它的历史）：
模块级回写要求「值型别 == 全局型别」，不匹配就**跳过 store 并退化成「新绑定」**
—— 于是赋值写进了一个本函数内的局部槽。同函数读得到（读的就是那个局部），
跨函数读不到。P4 修 nojq 的 memory runaway 时只把这条闸**加宽**了 option→plain
一种，其余不匹配仍然静默。已实测的失配清单：

| 全局型别 ← 值型别 | 结果 |
|---|---|
| `i64 ← i64`、`fd ← fd`、`i64 ← i32`、`i64 ← byte` | 写入生效 |
| `i64 ← u64`、`i64 ← fd`、`str ← <str 形参>` | **静默落到局部** |

而 checker 不报错：`varTypes` 只覆盖函数体内的局部变量与形参，模块级名字不在
里面，`AssignExpression` 那条 15w45dqk 的 `existingType, exists := varTypes[...]`
直接走不到。**同一个失配写成局部变量时 checker 是报错的**（`cannot assign fd
value to i64 variable`），所以这不是「语言允许的宽松」，是模块级路径漏了一道闸。

**本批的处置**：把全局声明成型别与写入值一致（`LISTEN-FD fd = 0`）。这是绕法，
不是修法 —— 编译器侧的正确行为是「名字若是已知的模块级绑定、值型别又不匹配，
就报错，而不是造一个遮蔽的局部」。已作为独立缺陷记录（`MEMORY-ACTOR.md` /
§13 待修清单），修它要动 `hir2mir` 的写回判定 + checker 的模块级型别可见性，
与本阶段的验收解耦。

### 验收（2026-12-08）

双进程真跑（`tmp/p5-node/t8.no` A / `t8b.no` B）：

```
A: NODE 134884448 / SPAWNED
B: connected 134884448
B: probe ok= true  n= 0        ; 跨节点 mid 0 探针：A 的子 Actor 状态回到 B
B: cast ok= true               ; 跨节点 cast（mid 1 = inc）
B: probe2 ok= true  n= 5       ; 状态真的被远端改了
```

这条路径一次走完：B 根 → 对等链路 → A 根网关 → A 的树下行 → 子 Actor 处理 →
回上行 → A 根网关 → 对等链路 → B 根 → B 的 `await`。

回归：`no test test-std/src` **131 档 / RC=0**；`tests/actor-*.no` 逐个跑全绿；
`no fmt -d` 对全部 `src/std/actor*.no` hunk = 0。

### 还没做（下一批）

1. ~~**远程 spawn**（`opts{at}`）~~ ✅ 已落地（§7.20）。
   ~~**`opts{addr}` 子节点**~~ ✅ 已落地（§7.21）：它是靠 HELLO 追加 `addr`
   （协议 v2 → v3）、子进程「先 bind 再回 ACK」解决的，没有动 fd 传递协议 ——
   exec 之后子进程仍只有 fd 3，对等链路是父进程 `connect-addr` 之后**另开**的
   一条，与上行各带一种语义（§7.21「为什么对等链路另开一条」）。
2. ~~**帧头 v2 的 `gen` / `hop`**（§5.1.4）~~ ✅ 已落地：56 字节头，`hop` 每跳 +1、
   `hop > 8` 断链；`gen` 由 spawn 分配并随 HELLO / 句柄 / 帧头三处走真值，但**不做
   校验**（严格比对会打断透明重启，见 §5.1.4 的修订）。
3. ~~**`tests/actor-node.no`**~~ ✅（§7.19）、~~**`tests/actor-remote-spawn.no`**~~ ✅（§7.20）、
   ~~**`tests/actor-node-addr.no`**~~ ✅（§7.21，22 断言）。
4. ~~**多点中转**（A→B→C）~~ ✅ 已落地并验收（§7.22）：`deliver` 第三条分支有了
   回归档，且「中转不需要路由表」「不猜路」「除 hop 外帧头不动」三条各有判据。
   判据本身的敏感性做过变异验证（把目标节点改成本节点 ⇒ 5 条红）。
5. **跨节点监督**（含 `opts{at}` + `restart`）：远程 spawn 的子归**远端节点**的树，
   创建者只有句柄、不持有进程也不持有链路，做不了「重拉」。远端子崩掉时创建者
   看到的是回执逾时。这是 P6 的课题，届时 `at` + `restart` 才会真的生效。

## 7.19 `tests/actor-node.no` 落地笔记（2026-12-08 晚）：单进程怎么测跨节点

P5 的验收原本只有 `tmp/` 下的双进程探针。探针能证明功能，但不进 CI、不防回归 ——
改一行 `forward` 的判定顺序，探针不会响。

### 关键手法：一条 AF_UNIX 连接的两头都在同一个进程里

`no test` 只有一个进程，而跨节点最少要两个。突破口是连接本身：测试档调
`actor.node(...)` 成为节点 A（真监听），然后**用裸 fd 拨号进自己的 listener**，
扮演节点 B，手工写 `NODE-HELLO`、手工构造 `KIND-CALL`。于是除「对端在另一台
机器上」这个物理事实之外，其余全是产品代码：

| 被覆盖的产品代码 | 在哪个环节 |
|---|---|
| `accept-one` / `parse-hello` / `adopt` / `fd-for` / `fd-at` / `drop-fd` | 握手与节点表 |
| `cast-at` / `route-to` / `send-to-node` | 出站（帧头逐字段比对） |
| `deliver` / `forward` / 树路由 | 入站（真的执行 handler） |
| 生成的 codec | 解参数、跑方法、编回执、填 `src-node`/`dst-node` |

被替换掉的只有「B 侧发起帧」那一次编码 —— 而那部分是 `actor-send.call-at`
（已在 `tests/actor-send.no` 单机测过）的复制，不是新逻辑。

### 为此把 `node-serve` 拆成 `node-step` + 循环

`node-serve` 是阻塞循环，测试要用它只有两条路：复制一份循环体（测的是副本，
不是产品代码），或者退回双进程探针。所以把「处理一个事件」抽成 `actor.node-step`
（返回 `busy`），`node-serve` 变成 `(1) { node-step(-1) }`。测试逐步驱动：

```no
(k < 300) {
    ! got -> {
        bz = actor.node-step(20)
        got = actor-send.wait-readable(c, 0)
        k = k + 1: { ok -> it -> 300 }
    }
    got -> k = 300
}
```

每轮只推进一步，所以测试可以在两次事件之间构造帧、查节点表 —— 而这是
「同一段代码」而不是副本。

### 覆盖与空白（诚实标记）

覆盖：默认不成为节点（空 `node-opts` ⇒ nil 且 `MY-NODE` 仍 0）、成为节点、
HELLO/ACK 双向握手、节点表查询、`fd-at` 槽位、出站帧头六个字段、入站 CALL 真的
执行 handler、回执经网关出站回到对等链路（`seq`/`src-node`/`dst-node` 与结果值
逐项比对）、`drop-fd` 的交换语义。**41 断言**。

空白：`actor.connect` 的 dial 侧。它要求对端真的在监听并回 ACK，而同进程里没有
并发，没人能在那条连接上应答 —— 那半条继续留给双进程探针。握手的两半各自被测：
应答侧走 `accept-one`，发起侧用裸 fd 写 HELLO、读 ACK（帧格式仍由产品代码编解）。

### 两个坑

1. **顶层绑定被函数引用时必须大写**：`cok = actor-send.cast-at(...)` 这种顶层
   小写名字，只要 checker 认为它被某个函数用到就报 `trdj5rp8`。测试档里的顶层
   变量一律按模块级规则命名（`COK`）。
2. **`#{overflow=wrap}` 不会消掉 `?i64`**：`k = k + 1` 在 wrap 下仍是 option，
   重赋值位照样报 `15w45dqk`。写法与 `actor-route` 同形：`k = k + 1: { ok -> it -> 300 }`。

### 验收口径

`make test-actor`（新增）：逐个跑 `tests/actor-*.no`（`no test` 传多个文件只跑
第一个），全绿才通过。正式档在 CI 的 `for f in tests/*.no` 里至少被**编译**一次。

## 7.20 `opts{at}` 远程 spawn 落地笔记（2026-12-08 深夜）

`actor.spawn(counter{n: 0}, actor.opts{at: 'unix://host/sock'})` 现在真的会在
**远端节点**上拉起一个 Actor，句柄与本地的一模一样（`node` 字段非 0，其余语义不变）。

### 协议：两条帧，一个动作

| 帧 | 方向 | 载荷 |
|---|---|---|
| `KIND-SPAWN`(9) | 发起方 → 目标节点根 | `[u32 名字长度][名字][已编码状态]`；帧头带 `type-id` 与 `seq` |
| `KIND-SPAWN-REPLY`(13) | 节点根 → 发起方 | `[u32 码][u64 id][u64 gen]`，码 0 = 成功；失败也定长（写 0/1） |

三个刻意的选择：

1. **`dst = 0`**：请求是给「节点根」的，不指向任何具体 Actor。于是远端网关的判据
   只剩 `dst == me`，不需要在树里查一个还不存在的 id。反过来，「非根 Actor 收不到
   spawn 请求」也成立 —— 不是约定，是路由算出来的。
2. **类型名走线上**，不要 type-id → name 的映射表：那张表只有编译器知道（按
   `#{actor}` 声明生成），std 里没有。带上名字比在 std 里造副本便宜，顺带让版本
   错配在 HELLO 阶段就暴露。
3. **回复不复用 `KIND-REPLY`**：那个的载荷是方法结果的线格式，替它装 id/gen 会让
   每个 decode 都先判一次帧类型。理由与 `KIND-DEADLOCK` 不复用 `REPLY` 相同。

### 服务端：`serve-spawn`（`actor-node.no`）

```
parse-spawn → reserve-child → actor-proc.spawn → slot-of → add-child → 回 REPLY
```

与生成的 `actor-spawn-<T>` 是同一套步骤，只差「不知道 T」：状态字节原样转下去，
子进程自己解。**不登记监督信息**（不调 `record-super`）—— 重启的判断与动作长在
创建者的事件循环里，而创建者在另一个节点，不持有进程也不持有链路，没有「重拉」
这个动作可做。这是 §7.18「还没做」第 5 条，属 P6。

阻塞点：`spawn-local` 内部的 fork+exec 会阻塞网关几十毫秒。单线程运行时里这是
**全节点暂停**，与「一个节点一个出口」一致；改异步会让「请求进来时我正忙」变成
一个必须处理的新状态，收益不抵复杂度。

### 发起侧：`spawn-request`（`actor-send.no`）

`spawn-request` 复用 `actor-pump.next-link` 而不是自己 poll：等待期间别人的帧照常
要转发（§3.4 的转发泵），而那层「节点事件就地处理、非我的帧交给 forward」的逻辑
已经写在 next-link 里。自己 poll 一份等于把网关行为实现第二遍，第二遍必然只在被
测试过的那条路径上正确。

与 `call` 只差两点：等的是 `SPAWN-REPLY` 而不是 `REPLY`；载荷不带等待链（spawn 不
发生在 handler 里，构不成「调回来」的环）。

### 地址表：`NODE-ADDR`

`opts{at}` 手里是**地址**，发送要 **node id**。所以在 `NODE-ID`/`NODE-FD` 旁边加了
平行的 `NODE-ADDR [8]str`，`connect-addr` 先按地址查、没命中才 dial。

没有它会怎样：`adopt` 的「首条链路胜」会拒掉对同一地址的第二次连接，于是「往同一
个远端节点再拉一个 Actor」——最常见的用法 —— 第二次就静默失败。

入站连接（`accept-one`）拿不到对端地址，记 `''`；空地址匹配不到任何非空查询。

### `at` 与 `addr` 互斥（checker `aopt2b2b`）

两条链路要求不可同时满足：一个 Actor 要么在远端节点上拉起（`at`），要么自己独立成
节点（`addr`）。同时写时不管运行时怎么选，另一半意图都会被静默丢掉。判据是
**字段出现**而不是值非空 —— 为了 `at: ''` 这种罕见写法去解字段表达式（字面量/变量/
拼接）会把一条一眼能看懂的规则变成只能半覆盖的静态分析。

### 验收

单进程（`tests/actor-remote-spawn.no`，49 断言）：载荷编解码往返（含空状态、截断、
空类型名）、回执定长与解析、地址表未命中、真 fork 一个子进程（`code=0` 且 id 是
「本进程的直接子」，深度 +1）、产出的 Actor 真的能干活（`call-at` 拿到 `inc(5)=5`、
cast 后屏障探针读到 8）、坏载荷回绝且不 fork（`code=1`，id=0）、STOP 后子链路从树里
摘掉。

服务端被完整覆盖；发起侧的**等待与句柄构造**需要两个真实节点号（`adopt` 拒绝「连
自己」），由双进程探针 `tmp/p5-node/t10*.no` 验证：

```
A node= 1047468800
B connected node= 1047468800
B spawn ok id= 1  node= 1047468800
B inc ->  7
B inc2 ->  10
B stop code=  -1  ok=  true
```

### 三个坑

1. **握手应答必须读掉**。`accept-one` 会回 `NODE-ACK`，它就排在 socket 里；不读的
   话下一次 `read-frame` 先读到它，把「SPAWN 的回执」认成「握手应答」—— 症状是
   spawn 静默返回失败，而服务端一行日志都没有（服务端根本没被调用）。
2. **`[]byte` 隐转到 `str` 会生成 `store %str-long %lv` 而 `%lv` 是 `%vec`**
   （MIR 槽并错）。`spawn-body` 返回 `[]byte`、`parse-spawn` 收 `str`，直接传参就
   踩上。修法是先落局部再转（`bytes-str` helper），不要在调用结果上取 `.to-str()`。
3. **顶层 `(cond) { i = i + 1 }` 里的重赋值是重复声明**（`sm7rjfcm`）。顶层名字是
   模块级的，不能像函数内那样重赋值。把驱动循环包成函数。

## 7.21 `opts{addr}` 子节点落地笔记（2026-12-09）

`actor.spawn(counter{n: 0}, actor.opts{addr: 'unix://host/sock'})` 现在真的让**这一个**
Actor 独占那个地址、自己成为一个节点：它 bind、它 accept、别的节点可以直连它，而它的
句柄与本地句柄同形。至此 P5 的三条路各有归属：`actor.node` 让整个进程成节点、`opts{at}`
在别人的节点上拉起、`opts{addr}` 让自己 fork 的孩子成节点。

### 与 `at` 的分工（为什么不是一回事）

| | `opts{at}` | `opts{addr}` |
|---|---|---|
| 谁 fork | 对端节点（进程在那台机器上） | 本进程（进程仍在本机） |
| 地址在哪 | 对方的已有监听 | 这个子自己 bind 的地址 |
| 创建者持有 | 一条对等链路 | 一条上行（生命周期）+ 一条对等链路（数据） |
| 重拉 | 不可能（进程不在此） | 需要重新 dial，暂不支持 |

### 协议：HELLO 追加 `addr`（v2 → v3）

`[u32 proto][u64 build-fp][u32 type-id][u32 node][u64 id][str type-name][str state][str addr]`

追加在**末尾**：定长段（当时的 `HELLO-FIXED = 28`）里挤着六个字段，插在中间要重算后面
全部偏移。

> v4（同日）把 `gen` 插进了定长段末尾（`HELLO-FIXED` 28 → 32）。这是**唯一**一次
> 往定长段里加字段，理由是 gen 必须在 type-name 之前 —— 否则每次读它都得先走完两个
> 变长段。版本闸在解析长度之前，所以 v3 的 worker 不会拿 gen 当名字长度读。

为什么走 HELLO 而不是 argv：`process-exec` 的形态是 `execlp(prog, prog, arg, NULL)` ——
**只支持一个参数**。argv 里已经有 `--nolang-actor=<tid>`，塞不下第二个 `--k=v`。
顺带的好处是池员也能服务 `addr` spawn：池员在 fork 时什么都不知道，一切都在握手时
告诉它，`addr` 与 `type-id` 走的是同一条路。

### 子进程引导：先 bind，再回 ACK

```
read-hello ──► 继承 node 号 ──► bind(addr) ──┬─ 失败 ──► exit(4)
                                            └─ 成功 ──► ack-ok ──► decode ──► 事件循环
```

这就是把 `accept-hello` 拆成 `read-hello` + `ack-ok` 的**唯一**理由。原来的
`accept-hello` 读完就回 ACK，而 ACK 是父进程认定「这个子起来了」的唯一依据 ——
绑不上却先回了 ACK，父进程就会去连一个不存在的地址：调用方看到一次说不清原因的
逾时，那个子成了没人回收的孤儿。

失败走**进程退出码**（`exit(4)`，父侧记成 `LAST-FAIL = 1004`）而不是 ACK 的 status：
「进程退了」与「握手被拒」是两种事件，塞进同一个编号空间只会让读日志的人先问
「这个数字是哪一套的」。

`bind` 与 `open` 拆开的同理：子进程的节点号是父进程在 HELLO 里给的（句柄已按那个号
路由），不能自己 `gen-id`。

### 父侧三步：查占用 → 定节点号 → fork → dial

```no
has = actor-node.link-for-addr(ad)
has > 0 -> return                 ; 一个地址只许一个节点
nid = actor-node.gen-id()
cid = actor-route.reserve-child()
spid, lk, sok = actor-proc.spawn(tid, name, st, nid, cid, ad)
slot = actor-route.slot-of(cid)
actor-route.add-child(slot, lk, spid)
nd, cok = actor-node.connect-addr(ad)
! cok -> { actor.reap(lk); return }
hw = actor-wire-handle-<T>(cid, 1, nd, tmo)
hw.pid = spid
h = hw
```

三个定序理由：

- **先查地址**：`net.unix-listen` 内部先 `unlink` 再 `bind`（服务端库的常规做法，
  为的是重启即恢复）。于是「同地址第二个监听」**不会**报 `EADDRINUSE`，它会把
  路径从上一个手里**抢走** —— 上一个仍然活着但再也连不上，症状是「句柄突然全部
  逾时」而日志里一个字都没有。这条守门是为了不让自己踩自己。
- **先定节点号**：句柄与被路由的每一帧都按这个号走，子进程是被告知自己是几号。
- **spawn 之后再 dial**：子进程在回 ACK 之前已经 bind 完成，所以这时候 dial 一定
  有人接。反过来只能靠重试，而重试次数是第二个要调的参数。

### 为什么对等链路另开一条，而不是复用 socketpair

`child-boot` 已经把 socketpair 挪到 fd 3 当上行。如果那条 fd 同时登记进对等节点表，
同一个 fd 就会在 poll 数组里出现两次（上行槽 + 节点槽），`link-at(idx)` 的反解变成
**歧义**；更麻烦的是两种 EOF 的语义会被合成一个：「父进程没了（我被孤儿化，该退）」
与「对等链路断了（我还有子树，不该退）」。多开一条 UDS 连接只花一次 dial + 一次
握手，换的是「一条 fd 只有一种语义」。

代价是创建者对这个子有**两个** fd（上行 + 对等）。它们的分工是死的：上行只走生命周期
（EOF / 回收 / waitpid），对等链路只走数据（帧头里有 `src-node`/`dst-node`）。

### 句柄必须带 pid

`actor-wire-handle-<T>` 造的句柄 `pid` 恒 0（线上不带 pid，§5.3）。但 `opts{addr}` 的子
**是本进程 fork 出来的**，`actor.stop` 要用 `h.pid` 去 `waitpid` —— 不带就是 `code = -1`
且子进程变僵尸。所以生成代码在构造之后补一句 `hw.pid = spid`（`?actor[T]` 里改不了
字段，得先拿非 option 的值）。

### `at`/`addr` + `restart` 是编译期错误（`aopt3c3c`）

重拉的判断与动作长在创建者的事件循环里（`actor-route.maybe-restart` → `respawn`），
而 `respawn` 在**节点层之下**：它只调 `actor-proc.spawn`，既不能重新 dial 对等链路
（那要 `actor-node`，会成环），也不知道该给新子进程哪个节点号。写了 `restart:
on-failure` 却拿到一个永远不重拉的子，是这一档要防的误判，所以直接在 checker 报错。

判据只看字面量：`restart: never` 放行，`restart: on-failure` 报错，变量一律按
「可能不是 never」处理（静态分析到变量就停，比假装能解开更诚实）。

### 两个坑

1. **少一个实参不报错，而是让隐式出参指针整体错一位**。`spawn` 从 5 参变 6 参之后，
   生成代码里本地那条调用仍然只传 5 个 —— 编译通过、运行到 `actor-proc.spawn` 一进门
   就写空指针（arm64 上是 `str x8, [x6]`，`x6 = 0`）。改签名时**每个调用点**都要跟
   （`grep 'actor-proc.spawn('` 全仓 8 处）。
2. **顶层小写绑定被函数引用就报 `trdj5rp8`**：`sok = actor-send.stop-at(...)` 之后
   `runner.is-true(sok, …)` 里 `runner.is-true` 是函数 ⇒ 必须写成 `SOK`。

### 验收

`tests/actor-node-addr.no`（22 断言）——**不需要**扮演对端，`opts{addr}` 会真 fork：

| 段 | 断言的东西 |
|---|---|
| ① | `addr: ''` ⇒ 仍是普通本地子 Actor，`my-node` 保持 0（安全默认不被破坏） |
| ② | `addr` 非空 ⇒ 一条对等链路、地址表能查回节点号、父进程也成了节点、父子号不同 |
| ③ | `inc(2)=2`、`inc(5)=7`（状态真的在子进程里） |
| ④ | 用**陌生节点号**拨进去拿 ACK，ACK 里的节点号 = 父进程在 HELLO 里指定的号 —— 这是「它真的在监听」的唯一硬证据（光看 inc 返回值证明不了，本地子 Actor 也能加） |
| ⑤ | 同地址第二次 spawn ⇒ nil，链路数不增（不许悄悄抢走路径） |
| ⑥ | `stop` ⇒ 子进程 `exit(0)`、对等链路摘表、地址表清空 |

## 7.22 `tests/actor-relay.no` 落地笔记（2026-12-09 晚）：多点中转 A→B→C

`actor-node.deliver` 的三条分支里，前两条（交调用方 / 进树路由）有 §7.19 的档
盯着；第三条 —— `dst-node` 不是本节点 ⇒ 我是中转，出网关 —— 从写下来那天起就
只有代码、没有回归。这一档补上，**49 断言**。

为什么这条最难查：本地全绿、单跳全绿。只有拓扑里真的存在一个「既不是发起方
也不是目标」的中间节点时才走到，而它坏掉的症状是「跨机调用回了别人的结果」
或「没人回、也不报错」（§7.18 记过）。

### 三个节点，一个进程

与 §7.19 同一手法，只是拨**两条**裸 fd：

```
本进程 = 节点 B（actor.node 起监听，真 accept）
  ├── 裸 fd 拨进来，HELLO 自报 node=A  → join-peer(ANODE)
  └── 裸 fd 拨进来，HELLO 自报 node=C  → join-peer(CNODE)
```

于是 B 的节点表里只有两行，而**没有任何远端对象** —— 这正是中转现场：中转
手里只有 fd，没有 Actor、没有路由表。跑到的产品代码是
`deliver` 第三条分支 → `send-to-node` → `with-hop` / `next-hop` / `write-frame`。

### 三条判据，以及它们为什么不是废话

| # | 判据 | 为什么必须这样切 |
|---|---|---|
| ① | 帧头 12 个字段逐个比，`hop` 是**唯一**允许改的那个（0 → 1） | 中转是唯一会重新编码帧头的地方（`with-hop` 整份复制）。漏一个字段的症状是「过了中转它归零」，只在多跳时出现。`hop` 单独立一条，是因为「+1」和「不变」在单跳拓扑里长得一样 |
| ② | C 侧收到帧 **且** 本地那个与 `dst` 同号的 Actor 一步没动（`n` 仍是 0） | 只写前半句的话，把网关挪到树路由之后的错误实现也能让 C 侧「收到帧」——不，它收不到；但真投给本地时本地会按 `src-node` 把回执送回 A，C 侧同样什么也没有，**两个方向的症状一模一样**。只有本地状态能分辨 |
| ③ | `dst-node` 是第三个陌生号时静默不写，A / C 两侧都收不到，且**不掐线、不改道** | 中转不持有拓扑（§3.7 的结论）。若退化成「往第一条链路写」或「往 `src-node` 回」，帧就进了环 / 回到发起方，两边都不报错 |

回程（C→B→A）单独走一遍，用**新的 hop 0**：hop 记的是「这条帧走了几跳」，
不是「这个请求走了几跳」。REPLY 是 C 新造的一帧、方向也反了。

### 变异验证（判据真的敏感吗）

全绿本身不证明断言在测东西。把 `FWD` 的目标节点从 `CNODE` 改成 `BN`（本节点）
—— 于是这帧走第二条分支、进树路由，而不是出网关 —— 复跑得：

```
FAIL: 中转: 帧从 C 侧出来（A → B → C 走通）
FAIL: 中转: 记一次 forwarded
FAIL: 树路由: 本地同号 Actor 没执行过（n 仍是 0）
FAIL: 回程: src-node 原样
FAIL: 不猜路: A 侧也没收到（没有回写给自己）
```

5 红，其中第一、第三条正是判据 ①②。改回后 49 绿。

### 一个坑：match 臂内的赋值是**臂局部**

第一版写成 `EH: { ok -> HID = it.id }` 再 `print(HID)`，读到 0。查下去不是
缺陷 —— `hir2mir` 的写回闸门带 `matchDepth == 0`，`src/mir/arm_shadow_global_test.go`
锁的就是「arm 内手写 `cnt = 99` 必须建臂内阴影、不得写回全域」。理由是这个：
arm 里写一个与全域同名的名字，若真写回，语义就取决于「有没有走过那个 arm」。

正确写法是经普通函数的结果参数（结果参数不是全局，不受这条约束）：

```no
handle-id = (h ?actor[echoer]) (v u64) {
    v = 0
    h: {
        ok -> {
            hh = it
            v = hh.id
        }
        nil || err -> { }
    }
}
```

顺带一个坑：`net.unix-dial` 收的是**路径**，`actor.node-opts{addr}` 收的才是 URL
（`unix:///tmp/...`）。传 URL 给 dial 会直接失败，而失败在 `join-peer` 里只表现
为「握手没完成」—— 看起来像网关不接客。

### 覆盖与空白（诚实标记）

覆盖：两条邻居链路并存、A→C 与 C→A 两个方向的中转、帧头逐字段保真、`hop`
逐跳 +1、`fwd` 计数、陌生 `dst-node` 的静默丢弃、本地同号 Actor 不被误投。

空白：A / C 是裸 fd，不是真的进程 —— 「中转的对端是另一台机器」这个物理事实
不在覆盖内，那半条仍只有双进程探针。另外 `deliver` 第三条分支的**失败**路径
（目标链路写不进去，`send-to-node` 返回 false）没有独立断言：它和「陌生节点号」
走的是同一个 `fd-for` 失败口，判据已覆盖，但「写失败」那一刻没有。





诚实列出「业务代码仍然会感知到」的地方，这些都是**刻意的约束**，不是缺陷：

| # | 泄漏点 | 表现 | 缓解 |
|---|---|---|---|
| 1 | **Actor 必须自足** | worker 跳过顶层语句 ⇒ 方法体不能读模块级可变状态 | checker 报错并指出「把值放进字段，用 spawn 参数传」 |
| 2 | **状态必须可序列化** | `fd`/闭包/函数指针字段不能用 | `#{local}` + `init` 在子进程内建立资源 |
| 3 | **调用有延迟** | 实测本机 2 B 往返 11 µs、1 KiB 26 µs，每跳 +1 次往返 | 热路径用 cast；批量用一次 call 拿多个结果 |
| 4 | **调用是阻塞的** | 一次 call 期间本 Actor 不处理别的消息（转发泵照常搬帧） | 拆 Actor；或 cast + 回执；Phase 4 接协程调度 |
| 5 | **崩溃是进程级的** | 内存错误直接带走整个 Actor | 这正是隔离的目的；用 `on-down` + 重启策略 |
| 6 | **内存不共享** | 大对象跨 Actor 要拷贝：实测往返 4.1 ns/B（≈244 MB/s） | 逐字节循环已换成 memcpy 级原语（§7.15）；剩下的编码 4.1 ns/B 共享内存也省不掉，收益上界已不可见 |
| 7 | **深度/扇出有上限** | 7 层 / 每层 255 | 超限报明确错误；提示扁平化 |
| 8 | **网络会断** | 跨机 call 可能 `partition`；分区期间的 cast 永久丢失 | `on-down` 感知、关键状态用 call 确认；要可靠投递就在业务层 ack |
| 9 | **跨机延迟是 ms 级** | 本机 µs，跨机 0.1–10 ms | 粗粒度消息、批量合并；别把 chatty 的本地接口原样搬到网上 |

**为什么值得**：换来的是「崩溃不传染、无数据竞争、无需锁、并行免费、顺序可断言」。
这五条正好是 Nolang 的核心卖点。

---

## 9. 分阶段路线与验收

> 每阶段都必须过：`make gen no` + `go test ./parser/ ./checker/ ./hir/ ./mir/ ./build/` +
> `./bin/no test tests/actor-*.no` + `no vet src/std`。改 std 签名表后必须 `make gen no`，
> 绝不对 `src/std` 跑 `no fmt -w`。

| 阶段 | 范围 | 验收 |
|---|---|---|
| **P0 表面** | `#{actor}`、`actor[T]`、`actor.spawn` 的类型推导与诊断；无运行时（调用报「未实现」） | checker 单测：字段可序列化、保留方法签名、`h.m()` 结果包 `?T`、静态方法拒绝 |
| **P1 单跳** | socketpair + fork/exec + HELLO + cast/call/stop；codec；worker 引导；父子直连（无路由）；`actor.opts{call-timeout-ms}`；全局 seq 匹配 | `tests/actor-basic.no`（cast/call/顺序/停止）、`tests/actor-wire.no`（标量往返）、`tests/actor-wire-types.no`（**嵌套 struct / `[]T` / `[N]T` / `?T` 复合往返**）、`tests/actor-wire-enum.no`（**tagged enum / f64 往返**）、`tests/actor-send.no`（句柄路径端到端）、`tests/actor-opts.no`（逾时可配 + 逾时后链路仍可用） |
| **P2 多跳** | 层级 id、路由转发、句柄传递、`on-down`、崩溃检测、`restart: on-failure` | `tests/actor-tree.no`（跨层调用）✅、`tests/actor-handle-wire.no`（**句柄跨进程传递：参数 / 结果 / 孙进程句柄 / nil 臂**）✅、`tests/actor-down.no`（**崩溃检测 + on-down：crash / stopped 两种 kind**）✅、`tests/actor-restart.no`（**on-failure 重拉：状态回初始态、额度用尽才回调**）✅、`tests/actor-orphan.no`（父死子退）✅ |
| **P3 健壮** | 转发泵 ✅、等待链死锁检测 ✅、超时 ✅、背压队列 ✅（帧级）、trace ✅（`NOLANG_ACTOR_TRACE=1`）、`actor.stats` ✅（本进程） | `tests/actor-pump.no`（阻塞期间转发 + 入队不丢）✅、`tests/actor-deadlock.no`（环检测 7 断言）✅、`tests/actor-backpressure.no`（队列满不丢帧 5 断言）✅、`tests/actor-stats.no`（计数与转发计数 9 断言）✅ |
| **P4 性能** | 基准设施 ✅、批量字节原语 ✅（`str.from-bytes` / `_slice-bytes-raw`）、worker 池 ✅（`actor-proc.prewarm`）、fork 快路径 ❌（被池取代）、直连升级 ❌（2026-12-08 树深扫描判定不做，§7.17）、共享内存大消息 ❌（收益上界不可见） | 基准 ✅ `bench/actor/actor-bench.no` + `depth-bench.no` + `BENCHMARK-actor.md`（spawn 地板/池命中、载荷到 16 KiB、纯编码、**1..7 跳深度扫描**）✅ |
| **P5 节点** | `actor.node` ✅、`node` 字段 ✅、跨节点帧（`src-node`/`dst-node`/`type-id`）✅、网关路由 ✅、`actor.connect` ✅、远程 spawn（`opts{at}`）✅、`opts{addr}` 子节点 ✅、帧头 v2 的 `gen`/`hop` ❌、跨节点监督（`at`/`addr` + `restart`）❌（`aopt3c3c` 拦掉） | `tests/actor-node.no` ✅（41 断言：握手/节点表/出站帧头/入站执行/回执回程，单进程扮演两端，§7.19）、`tests/actor-remote-spawn.no` ✅（49 断言：SPAWN 编解码 / 真 fork 子进程 / 产出可调用 / 坏载荷回绝 / STOP 回收，§7.20）、`tests/actor-node-addr.no` ✅（22 断言：`addr: ''` 退化 / 真子节点 / 状态留在子进程 / 陌生号拨号验证监听 / 重复地址拒绝 / stop 回收，§7.21）、双进程探针 `tmp/p5-node/t8*`（跨节点 cast·call）与 `t10*`（`opts{at}` 端到端）✅ |
| **P6 注册中心** | `actor-registry` 程序、REGISTER/LOOKUP、心跳 TTL、lookup 缓存、按期望类型实例化 | `tests/actor-registry.no`（注册/查找/过期）、三进程 e2e（两节点 + 一个注册中心） |
| **P7 安全与平台** | `secret` HMAC / TLS、注册中心 token、Windows 命名管道 + `WSAPoll`、`actor.transport` 抽象 | 握手拒绝用例（错 secret / 错 build-fp / 未授权 registry）；Windows CI 跑 `tests/actor-basic.no` |

> P5 与 P6 的测试必须**真起多个进程**，不能用单进程模拟：跨机路径的 bug 几乎全在
> 「fd 边界 + 时序」上，单进程测试测不到。CI 里用 127.0.0.1 + 端口区间（与 `test/std`
> 的网络档一样按档分配端口，避免并发撞端口）。

**P4 的直连升级**（设计预留，不改用户代码）：句柄仍是 `{id, gen, node}`；首次跨层发送时，
若本机可直连，运行时把后续帧改走一条新建的命名 UDS（`<mkdtemp>/<id>.sock`，token = gen），
树路由退化为发现与兜底。对用户完全不可见。跨机侧的同类优化见 §3.7 的直连旁路。

**测试策略**（决定这套东西能不能长期维护）：

- **单元**：Actor 类型就是普通结构体，方法直接调，不起进程——`tests/actor-unit.no` 覆盖
  业务逻辑，占测试量的大头。
- **集成**：只测「进程边界」，每个断言用 call 同步（cast 之后必须 call 或 `actor.sync` 再断言，
  否则跨进程异步会让测试变成 flaky）。
- **故障注入**：`tests/actor-*.no` 用 `actor.kill` + 对端等待制造崩溃，用超小
  `call-timeout-ms` 制造超时；不 sleep 等竞态。

**每次提交都要过的门**（与既有纪律一致）：

1. 新增诊断必须登记 trace id 与 i18n 条目，`genen -check` 零漂移；
2. 新 std 模块进 `src/std` 后 `make gen no`（签名表 + blob），否则 `no build` 硬失败；
3. `docs/docs/lang/syntax.md` 增「Actor」章节；`glossary/data/` 增对应词条
   （`glossary check` 保持 0 error / 0 warning）；
4. 若 `actor[T]` 进了推断类型侧表 → bump `parser.ASTVersion`。

---

## 10. 风险与备选

| 风险 | 影响 | 处置 |
|---|---|---|
| **fork+exec 2.0 ms 地板 / spawn 3.6 ms**（实测，M1 Pro） | 万级 Actor 串行启动 ≈36 s | ✅ **worker 池已落地**（§7.16）：预热后 spawn p50 **36 µs**（91×），预热 478 µs/个，拉起 5 个即回本 |
| 树路由跳数：**每跳 = 1 次完整往返**（1..7 跳实测：2 B 13→130 µs、1 KiB 31→267 µs） | 深度 7 的叶子 130 µs（2 B）/ 267 µs（1 KiB） | 树深上限 7；**直连升级不做** —— 收益封顶 117/236 µs、跨机时被 RTT 淹没、代价是 fd 随边数涨（§7.17）。对策是扁平化 |
| 阻塞调用冻结 Actor | 吞吐 | 实测 1 KiB CALL 37k/s、2 B CALL 86k/s；文档化 + `actor.sync`/cast 模式；P4 接协程调度 |
| 大消息：**4.1 ns/B 往返 ≈244 MB/s**，其中编码占 100%（`encode-frame` 4.1 ns/B，解码已不占） | 内存与延迟 | 上限 64 MiB；memcpy 级原语已落地（§7.15），共享内存的收益上界被压到「看不见的内核拷贝」，暂不做 |
| 派发表在 main 注入 | 老程序零影响需门控 | 只有含 `#{actor}`/`actor.spawn` 才注入；快照测试钉住「无 Actor 程序 IR 不变」 |
| 与自举冲突 | `compiler/` 用 `#` 导入，多模块下派发表收集可能不全 | v1 要求 Actor 只在**入口包**或其直接导入的包里定义；自举侧不引入 Actor |
| 跨机延迟 | call 从 µs 变 ms | 粗粒度消息、批量合并；文档化「别把 chatty 的本地接口原样搬上网」 |
| 网络分区 | 该节点句柄批量失效 | `on-down(partition)` + 重连恢复；不重放、不合并（§6.5） |
| 注册中心单点 | 新的 `lookup` 失败 | 已有连接不受影响；可配多地址；本地缓存 + TTL 自愈（§3.8） |
| 跨机可达 = 远程调用面 | 安全风险 | 默认不监听；必须显式 `actor.node`；`secret`/TLS；`gen` 作能力令牌（§3.9） |
| node id 冲突 | 两节点互相覆盖 | 注册中心统一分配；无注册中心时随机 + 握手检测，冲突即拒绝（§3.6） |

**备选方案与为什么不选**：

| 备选 | 否决理由 |
|---|---|
| OS 线程 + 共享内存 | 需要锁或原子类型，破坏「单线程可断言」；崩溃传染；与无 GC 模型冲突 |
| 纯 fork（不 exec） | 继承父进程全部运行时状态，fork 安全陷阱多；重启语义不干净 |
| 中心 broker | 单点、多一跳、main 忙时全网卡；树路由已够且无中心 |
| 注册中心兼做数据代理（服务网格式） | 单点 + 多一跳，注册中心会成为全网吞吐上限；只做解析才能保证「它挂了不影响已有连接」 |
| 用 etcd / consul 做注册中心 | 引入外部依赖与共识协议，违背「一行起服务」；需要的话可以接，但内置的必须够用 |
| 共享堆 + 引用计数 | 跨进程引用计数需要原子操作与共享 header，等于自建分布式 GC |
| 只做协程不做进程 | 吃不到多核；`co` 已有，正是本设计的下层 |

---

## 11. 完整示例

```no
; ---- 声明（src/std/actor.no 提供 actor.exit-kind / actor.opts / actor.restart）----
#{actor}
counter {
    n i64
    name str
}

counter.init = () (self) {
    print('counter ' - .name - ' up')
}

counter.inc = (by i64) (self) {
    .n = .n + by #{overflow=wrap}
}

counter.get = () (v i64) {
    v = .n
}

counter.on-stop = () (self) {
    print('counter ' - .name - ' down, n=' - .n.to-str())
}

; ---- 使用 ----
o = actor.opts{name: 'c1', call-timeout-ms: 5000}
h ?actor[counter] = actor.spawn(counter{n: 0, name: 'c1'}, o)

h: {
    nil -> print('spawn failed')

    err -> print('spawn error: ' - it.msg())

    ok -> {
        c actor[counter] = it
        c.inc(3)
        c.inc(4)
        r ?i64 = c.get()
        r: {
            ok -> print('n = ' - it.to-str())   ; => n = 7

            -> print('get failed')
        }
        actor.stop(c)
        actor.wait(c)
    }
}
```

监督者（`actor.exit-kind { normal, stopped, crash, killed }` 由 std 定义）：

```no
#{actor}
guard {
    target actor[counter]
    restarts i64
}

guard.on-down = (id u64, kind actor.exit-kind, code i64) (self) {
    kind: {
        crash -> {
            .restarts = .restarts + 1 #{overflow=wrap}
            print('child ' - id.to-str() - ' crashed: ' - code.to-str())
            _ = actor.respawn(.target)  ; 重放 state-blob；id 不变、gen 递增
        }

        -> { }
    }
}
```

> `actor.respawn(h)` 之所以成立：运行时从 spawn 起就保留 state-blob（本来就要发给子进程），
> 重启只是再 exec 一次。这也是为什么「状态必须可序列化」不只是限制，还买到了免费重启。

分布式：**同一份业务代码，只多两行配置**。

```no
; ---- 服务端 svc-a（main.no）----
actor.node(actor.node-opts{
    addr: 'tcp://0.0.0.0:7001',
    registry: 'tcp://10.0.0.1:7000',
    name: 'svc-a',
    secret: 'shared-key',
})

db ?actor[counter] = actor.spawn(counter{n: 0, name: 'db'}, actor.opts{register: 'db'})
db: {
    nil -> { print('spawn failed') }
    err -> { print('spawn error: ' - it.msg()) }
    ok  -> {
        ; 业务照常，本地调用
        it.inc(1)
        actor.wait-forever()      ; 服务型进程：等 stop 信号
    }
}
```

```no
; ---- 客户端 svc-b（另一台机器，同一个二进制）----
actor.node(actor.node-opts{
    addr: 'tcp://0.0.0.0:7002',
    registry: 'tcp://10.0.0.1:7000',
    name: 'svc-b',
    secret: 'shared-key',
})

c ?actor[counter] = actor.lookup('db')      ; 跨机拿句柄
c: {
    nil -> { print('db not found') }
    err -> { print('lookup error: ' - it.msg()) }
    ok  -> {
        it.inc(5)                           ; cast，跨机
        v ?i64 = it.get()                   ; call，跨机，结果包 ?T
        v: {
            ok -> print('n = ' - it.to-str())
            -> print('remote call failed')
        }
    }
}
```

- 业务代码里没有 `connect`、没有 `addr`、没有重试：**只有 `spawn` 和 `lookup`**。
- 客户端拿到的 `actor[counter]` 与本地句柄是**同一个类型**，`it.inc(5)` 的写法一字不差。
- 想把客户端整体搬回单机做集成测试？删掉 `actor.node`，`lookup` 换成 `spawn` 即可——
  这正是「分布式是配置不是重写」的意思。

---

## 12. 术语

| 词 | 含义 |
|---|---|
| Actor | 一个进程 + 一份状态 + 一个消息循环 |
| 句柄（handle） | `actor[T] = {id, gen, node}`，可复制、可传递、可失效；只有这一种形状 |
| cast | 无结果方法的调用，投递即返回 |
| call | 有结果方法的调用，阻塞到回执 |
| 上行 / 下行 | 朝父进程 / 朝子进程方向的链路 |
| 转发泵 | 阻塞在 call 期间仍继续路由其它帧的循环 |
| state-blob | spawn 时序列化的初始状态，用于首启与重启 |
| 派发表 | type-id → dispatch 函数的静态表，编译期生成 |
| 节点（node） | 一棵进程树 + 一个监听地址 + 一个非 0 `node id`；不配就是纯单机 |
| 网关 | 节点根进程里的出口，负责跨节点帧的收发与 node-link 表 |
| 注册中心（registry） | 只做「名字 → `(node, addr, id, gen, type)`」的目录服务，不在数据路径上 |
| 分区（partition） | 节点链路断开；该节点全部句柄失效，可重连恢复，不重放消息 |

## 13. 已知缺陷：`actor-handle-wire` 的第二次 spawn 在部分布局下 EBADF

> 状态（2026-12-07）：**未修**。是编译器侧潜伏缺陷，不是 Actor 设计或运行时逻辑的问题。
> 本节记录完整复现矩阵与已排除项，供后续接手者直接续查，不要重头再猜。

### 13.1 现象

`tests/actor-handle-wire.no` 在**某些可执行文件绝对路径长度**下稳定失败：

```
FAIL: is-true - handle: relay spawn 失败
passed: 2  failed: 1
```

`actor-proc.last-fail()` 给出 `1109`，即 `1000 + 109`，而 `109 = 100 + 9`：
子进程死在 `child-boot` 的 **`dup2(b, 3)` → EBADF**（见 `child-boot` 的退出码约定）。

### 13.2 路径长度是触发变量（同一份二进制，只换文件名）

| 可执行文件路径总长 | 结果 |
|---|---|
| 44 – 52 | 10/10 通过 |
| 53 – 84 | 2/10（第二次 spawn 挂） |
| ≥ 85 | 10/10 通过 |

复现方式：`cp <binary> tmp/<n 个字符>`，跑。同一长度重复 12 次结果完全一致（确定性，不是 flaky）。
注意 `tests/dist/` 下路径长度 62 落在失败带内 —— 这就是 `no run` 出来的二进制会挂、
而 `no build -o tmp/hw` 却通过的原因。

### 13.2.1 当前基线（构建到 `tests/dist/`，即 `no run` 的落点）

14 档里 12 档全绿；两档挂：`actor-codec` 9/10、`actor-handle-wire` 2/10。
换成 `-o /tmp/x-xxx`（短路径）后 `actor-boot`、`actor-opts` 也会挂 —— 同一根因。

### 13.2.2 复测（2026-12-07 晚，语法改造后）：确定性变成了 flaky

同一份源码、同一个二进制、同一条路径连续跑 10 次：`actor-opts` **4 次通过 / 6 次失败**；
换一个文件名（同样长度、同样二进制内容不变）曾出现 11/11 全过。失败点仍是
`timeout: spawn（返回 nil）`，即 §13.1 那条 spawn 失败。

这条把结论钉死了：**根因是未定义行为，不是「路径长度」这个变量本身**。
路径长度只是改变二进制/栈布局的一种手段；布局一变，UB 落在好位置就全过、
落在坏位置就必挂、落在临界位置就 flaky。之前「同一长度重复 12 次完全一致」
是个稳定布局下的巧合，不能当确定性证据用。

对后续排查的影响：`llvm-reduce` 的谓词必须**多次运行**（建议 5 次全挂才算「失败」），
否则约简会把一个 flaky 输入当成「通过」而剪掉真正的触发点。

### 13.2.3 新受害者 `actor-ac` 的 `t-ac-co`，以及「同一份字节、只换 argv[0]」

2026-12-07 晚补测，把触发变量的范围又收了一步：

| 实验 | 结果 |
|---|---|
| `./tmp/t1`（`tests/actor-ac.no`，短路径）连跑 10 次 | 10/10 全过 |
| `./tmp/ent-run/actor-ac`（同源码、长路径）连跑 10 次 | 3/10 过 |
| **把失败的那个二进制 `cp` 到 `tmp/t5` 再跑** | **10/10 全过** |
| 反过来 `cp` 到 `tmp/x<40 个 a>/b` | 又挂 |

第 3 行是关键：**磁盘上的字节完全相同**，只是 argv[0] 变了，行为就在「全过 / 七成挂」之间切换。
这条把「codegen 有分叉」整类假设彻底排除 —— 同一份机器码不可能有两种语义，所以缺陷一定在
运行期侧对**布局**（这里是 `os.exe-path()` 用 `realpath(argv[0])` 返回的字符串长度 → 堆分配尺寸
→ 后续 UB 落在哪）依赖。

失败形态也具体了：`t-ac-co`（同一组里既有 `co` 也有 `ac`）里 `v` 的取值只有两种 —— `1`（正常回执）
与 `-1`（`h.add(1)` 返回非 ok，走 match 的兜底臂）。同一进程内连续调用 8 次，**前 4~5 次挂、
后面的全部通过**，且同一次运行里这个「前 N 次」是确定的（连跑 3 次都是同一个 N 或差 1）。
⇒ 不是每个调用各自掷骰子，而是**进程早期某段状态**（堆/分配器/句柄表）被弄坏了，跑若干次之后
自己「校准」回来。

把重复次数、失败落在哪一次都记进测试档已不可行（加任何代码都会把现象抹掉，见 §13.5），
所以门禁口径定为：**门禁一律在短路径跑**（`no build -o tmp/tN`，沿用既有基线），
长路径只在设计文档里做复现记录。

### 13.2.4 2026-12-08：失败点第一次可观测，且「零分配扰动」也能翻转

之前所有复现都只能看到「spawn 返回 nil」。这一轮用 `LAST-FAIL` 分级码把它拆开了，
结论有三条：

**① 失败发生在「子进程已 exec、父进程 write 之前」这一段。**
把 errno 编码进 `LAST-FAIL` 后读到 `errno = 32`（EPIPE），说明父进程 `write-frame` 时
对端已关。同时 `child-boot` 里 `dup2(b, 3)` 那条路会给出 `exit(100 + 9) = 109`
⇒ `spawn` 的 `LAST-FAIL = 1000 + code` 记成 `1109`，errno 9 = EBADF（b 无效）。

**② `process-waitpid` 的失败返回是伪装的「子进程正常退出」。**
`emitBuiltinWaitpid`（`src/mir/builtin_call.go`）把 `waitpid` 的返回值 `%ret` 算出来
**从未使用**，直接从 out-parameter 读状态；而 libc 在失败（ECHILD / EINTR / 非法 pid）
时**根本不写那个 out-parameter**，读到的是未初始化 alloca。实测
`process-waitpid(999999, 0)` 与 `process-waitpid(-1, 0)` 都返回 `0`（errno=10 ECHILD）
⇒ 「等待失败」被报成「退出码 0」。**已修**（见 §13.2.5）。这条一度让我误判成
「子进程走父进程路径 exit(0)」，绕了不少弯。

**③ 连「不分配内存」的扰动都能翻转结果 —— 触发面是栈帧布局，不是堆分配尺寸。**
在 `spawn` 的失败分支里只加两条整数取模：

```no
pa = p % 1000
aa = a % 100
```

没有任何 print、没有任何分配，`probe` 就从「6 次里 2~4 次失败」变成 **6/6 全过**；
把这两行删掉又回到失败。这否掉了「`os.exe-path()` 字符串长度 → 堆尺寸 → UB 落点」
那条链的上半截：**扰动的单位是 alloca 顺序/大小，不是 malloc 尺寸**。

配套否掉的还有「fork 的寄存器传递」：裸 `fork` 探针（同一长路径、循环 4 次）给出
**4/4 正确**的 `p` 与 `child-exit=7`，说明 `p = fork()` 的返回值、callee-saved 传递、
`waitpid` 配对都没问题 —— 触发点在 `spawn` 这个**多 alloca + 别名表 + 三个借用出参 +
一个 noreturn-ish 调用** 的特定 IR 形状上。

`fd` 作参数也已不是因素：`(a fd, b fd, i64)` 与 `(a i64, b i64, i64)` 两版**都挂**，
失败点相同。

### 13.2.5 顺手修掉的一个真缺陷（与本节的 UB 无关）

`process-waitpid` 现在遵守「失败返 -1」：

| 位置 | 改动 |
|---|---|
| `src/mir/builtin_call.go` `emitBuiltinWaitpid` | out-parameter 先 `store 0`，再按 `%ret < 0` 用 `select` 返回 `-1` |
| 同上 `emitBuiltinWaitpidNohang` | 同样补 `store 0`（它的 `select` 只屏蔽结果，未初始化 load 仍是 UB） |
| `src/builtin/process.go` / `src/std/process.no` | 文档写明 `-1 = waitpid 失败`，与 `process.shell` 既有的 `-1=fork 失败` 约定一致 |

所有既有调用点（`process.no` 的 `status`/`wait`/`shell`、`actor-proc` 的 `spawn`/`reap`）
都更适合 -1 而非 0，无需改。验证：`waitpid(999999)` 从 `0` 变 `-1`；
`tests/process-run.no` ALL PASS。

**注意**：这个修复**不改善 §13 的 flaky**（修复前后 `actor-ac` 长路径都是 4/5 挂 1），
符合「根因在别处」。

### 13.2.6 从 §13 里拆出来的第一个独立缺陷：`?actor[T]` 的窄字段越界读（已修）

这一轮最重要的收获不是「又找到一条线索」，而是**把两个混在一起的缺陷分开了**。

**怎么分开的**：把 `opt -O2` 那一步跳过，直接 `llc -O2 raw.ll`（即完全不做中端优化）。
这个配置下 `actor-ac` 从 flaky 变成**稳定每次都挂 3 条**，而且挂的不是 spawn，是：

```
FAIL: eq - ac: it.call-timeout-ms 透传到句柄
FAIL: eq - ac: actor 模板的 opts 生效
FAIL: eq - ac: 空配置块仍拿到模板的 opts
```

全部是 `h.tmo` / `w.tmo`。把实际值打出来：

| 断言 | 期望 | 实测 | 分解 |
|---|---|---|---|
| TMO1 | 5000 | 17179874184 | `(4 << 32) + 5000` |
| TMO2 | 7000 | 8589941592 | `(2 << 32) + 7000` |
| TMO3 | 7000 | 30064771079000 | `(7000 << 32) + 7000` |

**低 32 位永远是正确值，高 32 位是相邻内存** —— 这是「4 字节字段被当 8 字节读」的标准指纹。

**根因**：`%actor-handle = type { i64, i32, i32, i32, i32 }`（24 字节），`tmo` 在第 5 个
字段、offset 20。`emitGetField` 里 `fieldLT` 是从**目标槽类型**推出来的（MIR 值域一律机器字
⇒ i64），于是 `load i64` 从 offset 20 读 8 字节，**越过结构末尾 4 字节**。

两条路径都踩了：

1. `recvLT == "%actor-handle"` 的专门分支本来有「idx==0 → i64，其余 i32+zext」的正确逻辑；
2. 但 `?actor[T]`（句柄在 Nolang 里几乎总是 option）的 `recvLT` 是
   `%option__x25actor_x2dhandle`，走的是 `isOptionType` 分支 —— 它把类型换成 payload
   `%actor-handle` 之后**直接落到通用尾部，再也不会回到那条专门分支**。而通用尾部按 i64 读。

`opt -O2` 之所以让它「有时通过」：相邻那 4 字节恰好为 0 时，`(0 << 32) | 5000` 就等于 5000。
这就是整个 §13「flaky、路径敏感、加代码就消失」的一部分来源 —— **不是 UB，是确定性的越界读**，
只是结果对错取决于邻居。

**修法**（`src/mir/codegen.go`）：新增 `actorHandleFieldLoadType(structLT, fieldName, fieldLT)`，
在两处 load 前把窄字段的 `fieldLT` 改成 `i32`，load 之后 `zext` 回 i64 再写目标槽。
与既有专门分支的 `zext` 保持一致（不是 `sext`：`pid` 收窄回 i32 之后符号位不该铺满）。

**验证**：

| 配置 | 修复前 | 修复后 |
|---|---|---|
| `llc -O2` 直接吃未优化 IR，长路径 | **3 3 3 3 3**（稳定挂 3 条） | **0 0 0** |
| `actor-ac` 短路径 × 8 | — | 8/8 全过 |
| `actor-ac` 长路径 × 8 | 4~5/8 挂 | 3/8 挂，**挂的都是 `同组的 call 也到达`（§13-B，见下）** |
| `go test ./mir/` | — | ok |

⇒ **留给 §13 的是 13-B：spawn 的 EPIPE / EBADF。13-A（句柄窄字段）已关闭。**

### 13.2.7 §13 现在还剩什么（13-B）

修复后长路径仍会偶发 `ac: 同组的 call 也到达`（`v` 期望 1、得到 -1），以及
`actor-opts` 的 `timeout: spawn（返回 nil）` —— 都是**同一件事**：`actor-proc.spawn` 失败。
本轮把它又收窄了一步：

| 观测 | 值 |
|---|---|
| 失败点 | 父进程 `write-frame(a)` 返回 false，errno = **32 (EPIPE)** |
| 子进程 | 已 exec、已握手、`drain` 到 EOF → `exit(0)`（所以 `waitpid` 拿到的 code 无意义） |
| `LAST-FAIL` | `1000 + code`（code 不可信，见 §13.2.5） |
| 触发面 | **栈帧布局**：只在 `spawn` 里加两条 `%`（`pa = p % 1000`）就能让 6/6 全过，删掉又挂 |
| 已排除 | `fork` 本身（裸 fork 探针 4/4 正确）、`fd` vs `i64` 参数、打包单参数（都仍会挂） |

#### 2026-12-08 追加：`waitpid` 修好之后，code 变成**真话**，而触发面是 `exe-path` 的长度

§13.2.5 修掉「`waitpid` 失败返回 0 / 读未初始化出参」之后，`LAST-FAIL` 里的
`1000 + code` 终于可信。本日实测（`tests/actor-handle-wire.no`，`no test` 路径）：

```
RELAY-SPAWN-FAIL last-fail = 1109      → code = 109 = 100 + 9 = child-boot 的 dup2 分支，errno EBADF
```

即**子进程在 `child-boot` 里就死了**（`d1 != WORKER-FD` → `exit(100 + errno)`），父进程随后
`write-frame` 拿到 EPIPE —— 与 §13.2.7 旧表格完全自洽，只是现在知道「子进程死在哪一步」。

**关键新判据：同一份字节的二进制，换路径就翻转。** 这是本轮最强的线索：

| 运行方式 | 路径长度 | 结果 |
|---|---|---|
| `./dist/ahw-orig`（项目目录内） | 46 | **10/10 通过**（3/3 次） |
| `/Users/…/no/dist/ahw-orig`（同一颗，绝对路径） | 46 | 10/10 通过 |
| `/var/folders/…/T/nolang-testXXXX/out`（`no test` 用的临时目录） | 84 | **3/3 次挂**，且 `total: 3`（提前中止） |

中间档位扫描（同一颗二进制复制到不同长度的绝对路径）：

| 路径长度 | 53 | 57 | 61 | 63 | 65 | 67 | 71 | 77 | 85 |
|---|---|---|---|---|---|---|---|---|---|
| 是否挂 | 挂 | 挂 | 挂 | 挂 | 过 | 过 | 过 | 过 | 挂 |

**非单调** ⇒ 不是「超过某个缓冲区长度就溢出」这种简单形状，而是**按分配桶/对齐落位**的
形状（同 §13.2.6 的「零分配扰动也能翻转」，但这次的扰动来自**字符串长度**而不是代码长度）。
`os.exe-path()` 的返回值本身就是那条字符串，它的长度就是变量。

顺带把 §13.2.7 的「加代码改症状」再钉一次：只在 `child-boot` 的失败分支上把 exit 表达式
从 `100 + errno` 改成 `100 + (c1+1)*1000 + a*100 + b*10 + errno`（**不改任何控制流**），
重新 `make gen && make no` 之后，两处的 `LAST-FAIL` 都从 `1109` 变成 **`1007`**
（7 = 「ACK 载荷坏」）—— 子进程不再死在 dup2，而是死在握手回执的解析上。
同一份源码，一个**不执行的表达式**改动就把死点挪了一段。

⇒ 13-B 的下一步（按性价比排序）：

1. **把 `no test` 的临时目录固定成已知会挂的长度**，让每次实验都在同一面上做（本轮
   `/var/folders/…/nolang-testXXXX/out` 已经稳定挂，可以直接用）；
2. 对「`child-boot` 收到的 `a`/`b`」做一次**不改变帧形状**的取值：把
   `exit(100+errno)` 换成 `exit(100 + a*10 + b)` 只能验证参数，仍会动布局 —— 更好的做法是
   在**子进程**里把 `a`/`b` 写进一个已存在的全局（`LAST-FAIL` 不行，子进程会 exec；用
   `os.get-errno` 那条路也无效），因此实际可行的仍是**先给 std 打一版指认探针、接受一次
   布局偏移，再用同一版做全部对照**；
3. 真正该查的是 `child-boot` 里 `b` 的来源：它与 `a` 在**同一帧上相邻**，而 `a`/`b` 又来自
   `net.socketpair()` 的两个出参槽（`a, b = net.socketpair()`）。§13.4 的
   `NOLANG_NO_OUT_BORROW=1` 能让这个档从 2/10 变 10/10，说明嫌疑集中在
   **多出参 builtin 写入调用方槽位**这条路上 —— 先做「`socketpair` 的两个出参槽是否总在
   父/子两侧读到同一对值」的独立验证，再谈降级为 MIR bug 还是 std bug。

**目前 `no test test-std`（131 档 / 7689 断言）与 actor 套件的关系**：
`test-std` 全绿；actor 侧 `actor-ac` 13/1、`actor-codec` 9/1、`actor-handle-wire` 2/1
（三者都是 13-B），其余 12 档全绿。

### 13.2.8 从 §13 里拆出来的第二个独立缺陷：入口注入的 `@signal` 与 `os.signal` 内建撞声明（已修）

为 actor 而加的「入口忽略 SIGPIPE」（cast 到已死对端要拿到 EPIPE，而不是发送方被信号杀死）
写成了模块级手写声明：

```llvm
declare void (i32)* @signal(i32, void (i32)*)
```

而 `os.signal` 是 CLibCall 内建，**调用点**也会经 `c.decl` 发射它自己的声明：

```llvm
declare i64 @signal(i32, i64)
```

`c.decl` 的去重键是**整行文本**，签名不同就折不掉。LLVM 解析器对同名函数的两份声明
一律拒绝，**连两份完全相同的 `declare` 也不允许**（`llvm-as` 同样报错，已实测）：

```
os.ll:14581:13: error: invalid redefinition of function 'signal'
 14581 | declare i64 @signal(i32, i64)
```

**为什么藏了这么久**：绝大多数模块不用 `os.signal`，入口那份声明是唯一的，无害。
`test-std/src/os.no` 恰好同时「调用 `os.signal`」+「过入口注入」——2026-12-08 全量套件
（128 档 / 7574 断言 0 红）里**唯一一片红**就是它：`FAIL: test-std/src/os.no  build error:
linking failed: exit status 1`。

**修法**（`src/mir/codegen.go`）：把入口那条声明提成常量 `signalIgnoreDecl`，文本与内建
**逐字一致**（`i64 @signal(i32, i64)`），两处都走 `c.decl` ⇒ 折成一条；调用点随之改成
`call i64 @signal(i32 13, i64 1)`（C 的 ABI 里整型与指针同寄存器，这与内建一直用的形状一致）。
不选「检测本模块是否用了 `os.signal` 再跳过」：那是按使用情况改变语义，且 inner 模块/共享库
里漏掉忽略会让 actor 静默死于 SIGPIPE。

**回归门禁**：`src/mir/entry_signal_decl_test.go`
（`TestSignalIgnoreDeclCollapsesWithOSSignalBuiltin`）从 builtin registry 反推内建的声明行
与 `signalIgnoreDecl` 比对，并断言两条进 `c.decl` 后 `extDeclOrder` 只剩一条。它锁的是
「逐字一致」这个不变量，而不是某次 IR 的具体写法。

**验证**：`test-std/src/os.no` 单档 64/64 全过（修前 FAILBUILD）；`tests/actor-send.no`
18/18（SIGPIPE 忽略确实生效 —— cast 到死对端不再杀发送方）；`tests/actor-ac.no` 13/1，
残留仍是 §13.2.7 的 13-B，无回归。

### 13.2.9 pass 级二分做完了：`slp-vectorizer`，而它是**干净的**

§13.6 第 1 项（pass 级二分）2026-12-08 执行完毕。做法完全离线，不用重建编译器：

1. `opt -O2 -print-pipeline-passes -S tmp/raw.ll -o /dev/null` 拿到管线串（注意它打在
   **stdout**，不是 stderr），按**顶层逗号**切出 32 个 pass。
2. 对每个前缀 k：`opt -passes=<前 k 个>` → `llc` → `clang` → 在**长度 ≥ 48 的绝对路径**下跑，
   谓词是打印 `failed: 1`。整个 32 次扫描约 40 秒（`opt` 处理 1.96 MB IR 不到 1 秒）。
3. 首个翻转点是 **k=24**，即第 24 个顶层项
   `function<eager-inv>(drop-unnecessary-assumes,float2int,…)`（cgscc 组之后那一段）：
   它之前的 23 个前缀全部通过，从它开始到 k=31 全部失败。
4. 在该组内**逐个剔除**：27 个内层 pass 里只有去掉 **`slp-vectorizer`** 会回到通过，
   去掉其余 26 个都仍然失败。
5. 再往下做**函数级**：SLP 一共重写了 145 个函数。用「同一个模块、逐函数取 SLP 前/后版本」
   拼混合体（`before.ll`/`slp.ll` 同序同签名，纯文本替换，`revert none`=全 SLP、
   `revert all`=全不 SLP 两个端点行为都对得上），贪心收敛到 **1 个函数**：

   | SLP 只作用于 | 短路径（51） | 长路径（80） |
   |---|---|---|
   | 全部 145 个 | 过 | 挂 |
   | 只有 `actor_codec_encode_relay` | **挂** | **挂** |
   | 全不 SLP | 过 | 过 |

**关键结论：这个 SLP 变换是语义等价的。** `actor_codec_encode_relay` 里 SLP 只做了两类改动，
都是把**相邻**的标量访问合并成一次向量访问，地址与取值一一对应：

```llvm
; 前                                    ; 后
load i32, ptr %v0.s          ─┐
load i32, ptr %v0.s + 4      ─┴→       load <2 x i32>, ptr %v0.s
store i32 %a, ptr %p1        ─┐
store i32 %b, ptr %p1 + 4    ─┴→       store <2 x i32> %0, ptr %p1
store i64 1, ptr %base       ─┐
store i64 MAGIC, ptr %base+8 ─┴→       store <2 x i64> <1, MAGIC>, ptr %base
```

（`%vec` = `{i32 len, i32 cap, i64 data}` 16 字节；`%v0.s` 是 16 字节的
`alloca %actor_wire_writer` + `memset(16)`；`%base` 是 refcount 头 `{rc, magic}` 16 字节。
三个地址都真的连续，宽度也真的够。）

⇒ **不是优化器算错，是我们在别处有 UB，SLP 只是把布局挪了一下。** 这一条把
§13.2.4「零分配扰动也能翻转」从现象升级为判据：**任何**等价改写都可能翻转它，
所以**不能**再用「某个 pass 关掉就好」当修法。

#### 顺带测出来的两个硬数据（用退出码编码，不用 print）

`print` 会改布局（§13.2.4③），所以诊断信息走**子进程退出码**：把表达式塞进
`child-boot` 失败分支的 `exit(...)`，父侧 `LAST-FAIL = 1000 + code` 就能读回来。
两次探测（每次都要 `make gen && make no`，约 5 分钟一轮）：

| 编进退出码的表达式 | `LAST-FAIL` | 解码 |
|---|---|---|
| `(d1 + 8) * 16 + 9` | `1121` | `121 = 7*16+9` ⇒ **`d1 = -1`**（两次 `dup2` 都返回 -1） |
| `(a + 1) * 16 + (b + 1) % 16` | `1122` | `122 = 7*16+10` ⇒ **`a = 6`、`b = 9`** |

也就是说：**子进程手里的 `a`/`b` 是「看起来完全正常」的一对 fd（6, 9），
而 `dup2(9, 3)` 返回 `-1`/EBADF。** 父进程刚用 `socketpair` 造出这两个 fd，
`fork` 又原样继承，9 不该无效。这条把怀疑从「`a, b` 的值传丢了」推到
「`b == 9` 这个数字本身在子进程里指的不是那条 socket」。

同一轮还实测了两条**否定**结论：

- `initializes((0, 4))`（`function-attrs`，管线第 16 个顶层项开始出现）确实给
  `actor_codec_encode_relay` 的 `%p1` 标了「只初始化前 4 字节」，而函数体写 16 字节。
  但**事后**把 119 处 `initializes(...)` 全剥掉再 `llc` 编译，**仍然失败** ⇒ 就算它是
  错误推断，伤害也已经发生在同一次 `opt` 之内，这条不能当已验证的根因，只列为线索。
- 编译期 `NOLANG_NO_OUT_BORROW=1` 重编同一档：`relay spawn` **改成成功**，但失败面变成
  `relay 的子进程 id 是 0x0201` + `孙进程句柄解码失败`（2 红）。⇒ 关借用不是修法，
  只是又挪了一次（与 §13.4 一致）。

### 13.2.10 非扰动观测法（IR 改名 + C shim），以及它推翻的三条旧结论

#### 方法：只换 callee 符号，不动一条指令形状

前面所有观测手段都自带扰动：源码里加 `print`、改 `exit(...)` 的参数、插 `printf`、
甚至只改一个**不执行**的分支，都会让症状搬移。唯一能做到「程序自己的帧逐字节不变」
的办法是**只改调用目标的名字**：

```bash
python3 tmp/p5/rename.py tests/dist/actor-handle-wire.ll tmp/p5/ren.ll
opt -O2 tmp/p5/ren.ll -o tmp/p5/ren_opt.ll
llc -O2 tmp/p5/ren_opt.ll -o tmp/p5/ren.s
clang tmp/p5/ren.s tmp/p5/shim.c -o tmp/p5/ren      # shim 实现 dbg_* 并写 fd 2
```

`@close(` `@dup2(` `@socketpair(` `@fork(` `@waitpid(` `@execlp(` 一律改名成 `@dbg_*`。
调用指令的**数量、类型、操作数全不变**，因此每个 alloca 地址、每个 spill 位置都跟
失败构建一致；真正的实现在 `tmp/p5/shim.c`，日志一律 `write(2, ...)`。

三条踩过的坑，写下来省下次：

- **别用 `DYLD_INSERT_LIBRARIES` + `__DATA,__interpose`**：`dlsym(RTLD_NEXT, …)` 和
  `dlopen("/usr/lib/libSystem.B.dylib")` 的句柄**都会返回包装函数自己**（interpose 段
  改写了符号表），于是无限递归。实测 173 544 行相同的 `fork()` 日志后 SIGSEGV。
- **别把日志写进文件**：`open` 会占一个 fd，把 `socketpair` 的结果整体挪位。只写 fd 2。
- **lldb 不可用**：调试器自己占 fd，`leaf spawn` 在断点命中前就失败
  （`FAIL: is-true - handle: leaf spawn 失败`，断点从未命中）。

#### 实测：13-B 至少有**两种**形态，而且会互相搬移

| 形态 | 观测（同一颗 shim 二进制） |
|---|---|
| **A** | 子进程 fork 瞬间的 fd 位图缺刚建的两个（`fcntl(F_GETFD)` 与 `access("/dev/fd/N")` **双双**证实，不是某一边的假象）；`close(a)` → EBADF、`dup2(b,3)` → EBADF；子进程 `exit(109)`；父侧 EPIPE。父进程同一时刻（fork 前一刻）的位图**确有**这两个 fd。 |
| **B** | 同一路径、同一颗二进制，子进程 fd **完全正常**（`close(6) rc=0`、`dup2(9,3) rc=3`）、`exec` 成功，测试仍挂，固定 `passed: 2 / failed: 1`。 |

⇒ 13-B **不是**「fd 传递」单点问题。A 与 B 之间的切换不由代码决定，所以任何
「改了某处就好了」的结论都必须先排除扰动。

对照组里有一项**与 C 的对照**很关键：用 C 复刻同样的时序（sp#1 → fork → 父 `close(b)`
→ sp#2 得到同样的 `(6, 9)` → fork），子进程两头都在，`dup2(9,3)` 返回 3。**内核侧正常**，
所以问题在这颗二进制自身。

#### 被推翻 / 需重做的三条旧结论

1. **`DBG_NOCLOSE`（让 `close` 空转）「修好」是假象。** 不 close 就没有 EOF，
   `actor.serve` 的 `drain` 永远读不到结束，程序语义已变（现在实测会**挂死**，不是通过）。
2. **`NOLANG_NO_OUT_BORROW=1` 的「3/3 全过」是路径长度的假象。** 开关开/关两版
   **IR 逐字节相同**（225 个函数全部相等，`diff` 为空），二进制只差 Mach-O 的 UUID；
   当时我把产物复制成了 `nob`（比 `rb` 长 1 个字符）⇒ 翻转来自 `argv[0]` 长度。
3. **环境变量长度不能当解释。** 在路径长 80 时 `X=1` / 40 字符的 `X=…` / 不带，各 3 次
   全是 `failed: 1` ⇒ env 不是常驻扰动源（但换 env **会**动初始栈，别拿它当对照）。

而 `argv[0]` 长度确实能翻转：同一颗二进制，路径 47 通过、49 挂；**但同一配置再跑一次
又会通过**（49 第二次 10/10）⇒ 它是**概率**随布局移动，不是确定性二分。

#### 当前状态（本次收尾实测）

| 配置 | 结果 |
|---|---|
| 同一颗二进制放项目目录（`argv[0]` 46 字符）× 8 | 8/8 `failed: 0` |
| `./bin/no test tests/actor-handle-wire.no`（临时目录，84 字符）× 5 | 5/5 `passed: 2 / failed: 1` |

⇒ 长路径谓词**依然稳定、可用于二分**，但判据必须写成「同一路径 + 同一环境 + 多次采样」。

#### 下一步（按性价比排序）

1. 用改名 shim 在 A、B 两种形态上各抓一份完整时序，先判定两者是否同一根因。
2. 若同一根因且落在 A：在 `spawn` 里加**影子快照**（另开 alloca 拷 `%v11.s`/`%v12.s`
   与 `%alias` 表，不改原帧）观察真实内容，判定是「值错」还是「表错」。
3. 辨别「读到未初始化栈」：用 clang 的 `-ftrivial-auto-var-init=pattern` 重编（对 `.ll`
   输入不生效时改用 llc 的对应隐藏开关），看失败是否变成可识别的固定图案。

### 13.2.11 13-B 根因定案：CLOEXEC 的 `fcntl` 调用点漏了变参类型

> 2026-12-08。13-B 不是 Actor 的错，也不是优化器的错，是 **codegen 把 fd 的 flags 写成了
> 栈垃圾**。修完之后 `actor-handle-wire` 在任意路径长度下 10/10 通过，`actor-ac` 也从
> 13/1 变成 14/0。

#### 证据链（每一步都只用非扰动观测）

1. **范围收窄到「fork 后子进程缺哪两个 fd」。** 改名 shim（§13.2.10）在 fork 前把 a/b
   用 `F_DUPFD` 复制到 ≥100（副本不带 CLOEXEC，也不进 `socketpair` 的 3–12 分配窗口）。
   第二次 spawn 的子进程报：
   ```
   CHILD: a=6 b=9 copies=102,103  fcntl(a)=-1 fcntl(b)=-1 fcntl(c0)=0 fcntl(c1)=0
   child-at-fork: 3 4 5 7 8
   ```
   **副本在、原件不在** ⇒ fd 表确实被 fork 复制了，消失的只有这一对。
2. **CLOEXEC 是触发器，不是「fork 不复制」。** 在 fork 前把两端的 `F_SETFD` 清成 0
   （`DBG_NOCLX=1`）：子进程 `fcntl(a)=0`，测试通过。⇒ 触发器是 fd 的 CLOEXEC 标志。
3. **父进程侧的 flags 本身就是坏的。** shim 直接打 `F_GETFD`：
   ```
   第一次 spawn: a=5(CLOEXEC=0) b=6(CLOEXEC=0)   ← 没设上，所以能过
   第二次 spawn: a=6(CLOEXEC=3) b=9(CLOEXEC=3)   ← 3 = bit0 + 非法 bit1
   ```
   `F_GETFD` 只该返回 0 或 1。**3 说明写进 flags 的是栈上残留值。**
4. **纯 C 闭环。** `fcntl(fd, F_SETFD, 3)` + `fork()` ⇒ 子进程 `a=-1 b=-1`（fd 号不变但全
   失效）。**macOS 内核对 flags 含非法位的 fd，在 fork 时不复制给子进程。** 相反，精确
   复刻两次 spawn 时序、flags 正常时，纯 C 全部正常（`fcntl=1`、子进程 fd 都在）。
5. **机理。** `net.socketpair` 的 CLOEXEC 那处生成的是
   `call i32 @fcntl(i32 %fd, i32 2, i32 1)`。`c.decl()` 里的 `variadicDecl()` 会把**声明**
   重写成 `declare i32 @fcntl(i32, i32, ...)`，但**调用点没拼变参类型** ⇒ LLVM 按定长调用
   生成代码，第三参走 `x2`；libc 的 `fcntl` 是变参函数，Apple ARM64 的 `va_arg` 从**栈**
   读 ⇒ `FD_CLOEXEC` 变成栈垃圾。

#### 修复

`src/mir/builtin_call.go` 的 socketpair 调用点改用 `variadicCallType("fcntl", ...)` 拼类型
（抽成 `fcntlSetfdCallLine`，顺带给测试一个稳定入口），新增
`src/mir/socketpair_cloexec_test.go::TestFcntlSetfdCallIsVariadic` 钉住这个拼写。

同款修复 `net-accept-nb` 的 `O_NONBLOCK` 早就有过（`builtin_call.go` 里那段注释），
**这是一次漏修**。`variadicFixedArgs` 名单里的 `open`/`openat`/`ioctl`/`syscall`/`execl*`
都用同一机制，已全仓核对：除这一处外没有别的定长调用点。

#### 它一次性解释了此前所有观测

| 旧观测 | 现在的解释 |
|---|---|
| 只在 `-O2` 挂，`-O1/-O3` 过 | 各档布局不同 ⇒ 栈垃圾不同 ⇒ flags 有时 0 有时带非法位 |
| `slp-vectorizer` 一关就过（§13.2.9） | 加宽改了帧布局 ⇒ 垃圾值变了 |
| `argv[0]` 长度 47 过 / 49 挂 | 初始栈布局随 argv 变化 |
| 同一二进制重跑有时又过 | 垃圾值本身是概率性的 |
| A / B 两种形态（§13.2.10） | flags 恰好 0（B：fd 正常但别处失败）/ 含非法位（A：146 子进程缺 fd） |

⇒ «行为随布局漂移» 的签名照旧成立（它是读未初始化内存的**后果**），但这里读的未初始化
内存有确定的来源：一次参数 ABI 错位。



| 假设 | 反证 |
|---|---|
| `no build` 的 clang 参数与手工不一致 | 手工 `clang -O2 -ffp-contract=off -x ir --target=aarch64-apple-darwin <ll>` 编译同一份 IR **同样失败** |
| LLVM 版本特有 | Homebrew clang 22 与 Apple clang 21 **都**在 `-O2` 失败、`-O1`/`-O3` 通过 |
| 后端问题 | `opt -O2` 的输出用 `clang -O0` 编译**通过**；用 `-O1`/`-O2` 编译**失败** |
| 堆越界 | ASAN（`-fsanitize=address -O1`）与 GuardMalloc（`libgmalloc.dylib`）都不报错，且都让现象消失（它们改变了布局） |
| 栈越界 | ASAN 会给每个 alloca 加红区，同样未报 |
| `alias` 表越界 | 全 IR 扫描：`alloca [N x i8*]` 与所有 `getelementptr ... [N x i8*]` 的 N/索引完全自洽，0 处越界 |
| `child-boot` / `spawn` 本身生成了坏代码 | 两者在「借用出参」开/关两版 IR 里**逐行相同**（仅临时名编号不同） |
| 别名型别（`fd`）作参数 | 不是因素：`child-boot(a fd, b fd, ...)` 与 `(a i64, b i64, ...)` 两版**都挂**、失败点相同（§13.2.4） |
| 直接把 `a`/`b` 打包成一个 i64 传参 | 也不是：打包版同样会挂（失败落在 write EPIPE 上），只是概率变了 |
| 出参借用（`NOLANG_NO_OUT_BORROW`） | 开关开/关两版 **IR 逐字节相同**；当时「关掉就过」是因为产物名多了 1 个字符 ⇒ 见 §13.2.10 的更正 |

> ⚠️ 上表每一条都只做过**单次或少量**采样，而 13-B 的概率随布局移动（§13.2.10）。除
> 「IR 逐字节相同」这种结构性反证外，其余结论的可信度都应下调：要复述它们，先按
> 「同一路径 + 同一环境 + ≥ 5 次」重测。

### 13.4 唯一确定的分叉点

`NOLANG_NO_OUT_BORROW=1`（关掉「命名输出参数借用调用方槽位」这条优化）会让
`actor-handle-wire` 从 2/10 变 10/10；但它会打坏另外四个档，所以**不是可用的规避手段**：

| 档 | 默认（借用开） | `NOLANG_NO_OUT_BORROW=1` |
|---|---|---|
| actor-boot | 5/5 | 2/5 |
| actor-codec | 9/10 | 8/10 |
| actor-handle-wire | 2/10 | **10/10** |
| actor-proc | 29/29 | 28/29 |
| actor-send | 18/18 | 17/18 |
| 其余 9 档 | 全绿 | 全绿 |

结论：两条路径各自都有潜伏缺陷，只是受害者不同 —— 说明**根因不在借用机制本身**，
而在更底层的、对栈/堆布局敏感的东西（未初始化读或错误槽位写），借用开关只是换了布局。

### 13.5 两个受害档，同一个根因

`tests/actor-codec.no` 的 `eof: 握手成功` 失败点也在**第二次** `actor-proc.spawn`
（`t-roundtrip` 之后 `t-eof` 那一次）。给它加一句 `print(actor-proc.last-fail())`
就变成 11/11 全过 —— 与 `actor-handle-wire` 完全同一个现象：**加任何代码都能把
现象抹掉**，所以这是布局敏感，不是两个独立 bug。

源码级最小化**不成立**（已试，都在所有路径长度下通过）：

- `tmp/twice.no` —— 同一 `#{actor}` 类型连 spawn 两次；
- `tmp/reap2.no` —— spawn → close(link) → waitpid → 再 spawn。

⇒ 触发条件依赖更大的代码形状，**只能在 IR 上约简**，不要在源码上继续剥。

### 13.6 下一步该查什么

> 2026-12-08 更新（五）：**已定案，见 §13.2.11。** 根因是 `net.socketpair` 的 CLOEXEC
> `fcntl` 调用点漏了变参类型，一次参数 ABI 错位把**栈垃圾**写进了 fd flags；macOS 内核对
> flags 含非法位的 fd 在 fork 时**不复制给子进程**，于是子进程出生就缺那两端。修复后
> `actor-handle-wire` 在任意路径长度下 10/10，`actor-ac` 也从 13/1 变成 14/0。
> 下面第 1、2 项都已完成（第 1 项此路不通但拿到了边界，第 2 项顺藤摸到了真正的根因），
> 第 3、4 项不必再做。

> 2026-12-08 更新（四）：**观测手段换了，旧结论要打折。** 现在有了零布局扰动的观测法
> （IR 只改 callee 符号 + C shim，见 §13.2.10），代价是发现 13-B 至少有 **A/B 两种
> 形态**：A = 子进程出生就缺那两个 fd（EBADF，`exit(109)`），B = fd 一切正常但测试仍挂。
> 同时 §13.3 里「出参借用」那条已被证伪（两版 IR 逐字节相同，翻转来自 `argv[0]` 长 1
> 字节）。所以下面第 2、4 项的前提都要先按 §13.2.10 的判据重测，再决定要不要继续走。

> 2026-12-08 更新（三）：**第 1 项做完了，结果是「此路不通但很有价值」**。pass 级二分
> 落到 `slp-vectorizer`，函数级落到 `actor_codec_encode_relay`，而那个变换是**语义等价**
> 的纯加宽（§13.2.9）⇒ 优化器没错，是别处的 UB 被布局挪动暴露出来。所以「找出某个
> pass 关掉就好」这条路到此为止，不要再投时间。
>
> 同时拿到两个硬数据：失败时子进程看到 **`a=6, b=9`**，而 `dup2(9, 3)` 两次都返回
> `-1`/EBADF。这两个 fd 是父进程刚造的、`fork` 原样继承的，9 不该无效。
> ⇒ 下一步不是「找哪个 pass」，而是**「为什么 `b` 这个数在子进程里不指向那条
> socket」**：查 `net.socketpair` 的内联体（`tmp/raw.ll` 里 `%sp.16230 = alloca [2 x i32]`
> → `%v11.s` / `%v12.s`）到 `fork` 之间那段，以及 `%alias.16198 = [30 x i8*]` 那套
> alias/drop 槽位有没有越界写到 `%v11.s` / `%v12.s`。

> 2026-12-08 更新（二）：**谓词问题解决了。** `no test` 用临时目录跑二进制，路径长度落在
> 「挂」的档位上，于是 `tests/actor-handle-wire.no` 从 flaky 变成 **每次都挂**；同一颗字节
> 复制到项目目录（长度 46）就 10/10 通过。所以现在可以拿「`no test tests/actor-handle-wire.no`
> 挂」当**确定性谓词**做二分，不必再靠多次采样。细节与长度扫描表见 §13.2.7 的追加段。
> 另外 `waitpid` 修好后 `LAST-FAIL` 是可信的：`1109` = 子进程 `exit(109)` = `100 + EBADF`，
> 死点在 `child-boot` 的 `dup2`。
>
> 阈值后来收紧成一个**单调、可复现**的判据（6 个不同长度的目录各扫 8 个文件名长度）：
> **绝对路径长度 ≤ 47 通过，≥ 48 必挂**，与目录名长度无关。

> 2026-12-08 更新（一）：§13.3 那条「`-O2` 失败、`-O1`/`-O3` 通过」是现在信息量最大的一条 ——
> 它把范围从「某个 pass」收窄到「**只出现在 -O2 pipeline 里的 pass**」。加上 §13.2.4 的
> 「零分配扰动即可翻转 ⇒ 触发面是栈帧布局」，第 1 步应该直接做 pass 级二分，
> 而不是先做 llvm-reduce。

1. ~~**pass 级二分（优先）**~~ —— **已完成**，见 §13.2.9。结论：`slp-vectorizer`，但变换
   语义等价，沿 pass 继续追没有出路。
2. ~~**数据流方向（现在的首选）**~~ —— **已完成，根因就在这里**：`net.socketpair` 内联体里
   `fcntl(fd, F_SETFD, FD_CLOEXEC)` 的调用点漏了变参类型，第三参在寄存器、libc 从栈读
   ⇒ 栈垃圾被写进 fd flags（实测第二次是 3）⇒ macOS 在 fork 时不复制该 fd（→ §13.2.11）。
   `%alias.16198` 那套槽位的下标范围也一并核过：全部 < 30，没有问题。
3. 若 IR 层看不出，再上 `llvm-reduce`：现在有**单函数混合体**这个更强的谓词
   （只 SLP 一个函数就挂，**短路径也挂**），约简会比之前容易；谓词一次就够，不必采样 5 次。
4. 副线：`tests/actor-codec.no` 的 `eof: 握手成功` 在两种模式下都失败，可能是独立的
   逻辑/期望问题，先单独确认它是真 bug 还是断言写错。

**反面清单（这几条已经试过，别再走）**：源码级最小化（§13.5）、ASAN / GuardMalloc
（§13.3，都会让现象消失）、关掉出参借用（§13.4 与 §13.2.9，修好一档打坏别处）、
靠「加 print」定位（§13.2.4③，零分配的 `%` 一样能翻转）、
**关掉某个 pass 当修法**（§13.2.9，等价改写也能翻转）、
事后剥 `initializes(...)`（§13.2.9，伤害已在同一次 `opt` 内发生）。

### 13.7 为什么不在运行时侧绕开

可以（例如 spawn 前先 `dup` 一份、或改用 UDS 路径代替 socketpair 继承），但那是拿运行时
复杂度去掩盖编译器缺陷，且下一个受害者会出现在别处。正确定位比绕过重要。
