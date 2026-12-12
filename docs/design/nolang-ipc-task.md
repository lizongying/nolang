# 任务模型重构：`co` / `pr` 收窄 + `ipc` 上位（设计稿 v2）

> 状态：**定稿**。2026-12-09 晚，用户定调：
> 1. `pr` 就是独立进程、`#{actor}` 与方法即消息**一并退场**、`it.id()` 是 u64 任务 id
>    （`co` / `pr` 都有）、std 新增 `ipc`。
> 2. **捕获即冻结快照**：能拷贝的值按启动当刻冻结进子进程；不能拷贝的报编译错误；
>    块内**不允许修改**捕获名。
> 3. **跨机器这次就做**，不是「以后再说」。
> 4. **先加后删**：新原语先落地并验证，再逐块拆旧系统。
>
> v1 里「`pr` 块不能读父侧局部变量」与「跨机器不做」两条已被上面 2、3 推翻，
> 本文是推翻后的版本。

## 0. 一句话

把「实体声明 + 配置 + 类型化消息」换成「**四个语法形状 + 一条 ipc 通道**」：
`co` 起协程、`pr` 起进程，两者都拿 ipc 端点当通信载体，管理靠发消息自己处理。
`pr` 与外界的唯一共享状态是**启动那一刻的快照**和**端点**，没有第三种。

## 1. 变更摘要

| 类别 | 内容 |
|---|---|
| **新增** | `src/std/ipc.no`：本地端点对、跨机器监听/拨号、点对点 / race / broadcast、带超时的收 |
| **新增** | `net.socketpair-dgram` 内建（现有 `socketpair` 是 `SOCK_STREAM`，无消息边界，做不了 race） |
| **新增** | `pr fn(args...)` / `pr { ... }` 两种语法形状 |
| **新增** | `pr` 块的**冻结快照**捕获 + 三条捕获诊断 + 只读检查 |
| **新增** | `it.id()` —— 块内可读的 u64 任务 id（`co` / `pr` 都有） |
| **保留** | `co f(...)` / `co { ... }`、`awy { ... }`、组尾回收 |
| **退场** | `#{actor}`、方法即消息（`h.m(...)`）、`actor.*` 公共 API、`actor.opts`、`at` / `addr` / `restart`、句柄 `?actor[T]` |
| **退场** | 具名 `co NAME ...`（`c0nm1a1a`）；`pr` 的配置块、模板、旧形态；`coroutine(...)` 配置 struct 整体删除（旧写法 = 未定义标识符） |
| **新增** | `#{timeout = <ms>}` 行注解挂在 `co` / `pr` 上，per-spawn 写 deadline，`it.cancelled()` 协作式观察 |
| **退场** | 节点层 10 个模块 + `build/actor_codec.go` + `checker/actor*.go` |

**这不是收窄语法糖**：P5 的节点层（跨节点路由、hop、gen、远程 spawn）随之失去语法入口。
理由见 §8。

## 2. 语法：四个形状

```no
awy {
    pr worker(EP)              ; ① 新进程跑 worker(EP)
    pr { ... }                 ; ② 新进程跑这个块
    co task(EP)                ; ③ 同进程协程跑 task(EP)
    co { ... }                 ; ④ 同进程协程跑这个块
}
```

具名形态 `co j task(EP)` 已禁用（`c0nm1a1a`，2026-12-09）：任务间要交换结果
就走通道，不要靠名字把「这个任务」和「一份配置」绑在一起。

没有第五种。以下写法全部变成**解析错误**（不是静默降级）：`co j task(EP)`、
`co k { ... }`、`pr h = ctr{}`、`pr h { }`、`pr w pool { }`、`it.meta = ...` 出现在
`pr` 块首、`coroutine({...})`。

> 命名（2026-12-10 晚）：Go 侧内部标识随语义改名 —— `ActorSpawnStatement` →
> `ProcessSpawnStatement`、`expandActorSpawns` → `expandProcessSpawns`、
> `src/parser/actor_capture.go` → `process_capture.go`、测试
> `TestActorSpawnsLowerToFork` → `TestProcessSpawnsLowerToFork`；`lexer.AC` →
> `lexer.PR`（编号锚点不变）。**本文 §7 的历史落地记录里出现的旧名，一律读作新名。**
> 改动只在内核，源码表面一个字符都没变（关键字仍是 `pr`），但 gob 注册名跟着类型名
> 走，故 `ASTVersion` 升到 2026-12-10.6；`compiler/src/asp.no` 由
> `scripts/gen_ast_spec.py` 重生成，字母序使 1..55 号 kind 各 −1（Program / SurfaceMatch
> 恰好回到原值），`compiler/tests/ast-test.no` 的哨兵同步为 Identifier 38 /
> IntegerLiteral 42。

### 2.1 `pr` 与 `co` 的唯一区别是执行边界

| | 执行体 | 父侧局部变量 | 通信载体 | `it.id()` |
|---|---|---|---|---|
| `co` | 同进程协程 | 按值捕获（堆上深拷贝，现有语义） | `chan`（进程内） | 组分配的 u64 |
| `pr` | **独立进程**（`fork`，不 `exec`） | **冻结快照**（可拷贝才允许，只读） | **只能 ipc** | 父侧分配的 u64 |

`co` 现在就把块提升成 `__coN(cap1, cap2, ...)`，捕获按值传参（`tohir.go` `coClosure`）——
`pr` 走**同一条提升路径**，区别只在「提升出来的函数在哪个进程里跑」。

### 2.2 `it` 的语义（只剩一个）

| 位置 | `it` 是什么 | 能做什么 |
|---|---|---|
| `pr` / `co` 块内 | 本任务的标识 | `it.id()` → u64，只读 |
| 方法体 | 接收者（既有语义，与本次无关） | 不变 |

`it` 不再是「建造器」。id 由**发起方**分配（`co`：组内计数器；`pr`：父进程计数器，
作为提升函数的隐藏参数传下去）——子任务自己不可能知道一个没人分配过的号。

**`it.id()` 只活在块形态里（2026-12-10 补齐）**。id 是「组内第几个任务」，
折叠成整数字面量（§7.2），所以它必须**在块体里直接写**：把一个打日志的
helper 抽成普通函数、在函数体里写 `it.id()`，等于要求这个函数知道自己会被
哪个位置调用 —— 编译期答不出来。降糖结束后仍然活着的 `it.id()` 一律报
`acitid01`：

```
print-task = () { print(it.id()) }     ; [acitid01] 普通函数没有自己的位置
awy { v = it.id() }                    ; [acitid01] 组里，但不在任何块里
co { print(it.id()) }                  ; ✓ 折叠成组内序号
```

出路是把序号当参数传进去（调用点写 `co { print-task(1) }`）。注意这条不能
按名字一刀切：`it` 不是保留字（`it = 5` 可编译），match 臂里 `it` 是匹配到的
值、`it.id()` 在那一处是正常的方法调用 —— 实现里这两处都放手
（`checkOrphanItIDs`）。

### 2.3 降糖

```no
awy {
    pr worker(EP)
}
⇒  __ackeep0 []ipc.ep = with-cap(2)           ; 被捕获的端点
   __ackeep0.push(EP)
   __acpid0 = process.process-fork()
   __acpid0 == 0 -> {                           ; 子进程
       ipc.child-reset(__ackeep0)                ; 关掉其余端点（义务 ①）
       __ac0(EP); exit(0)                        ; 跑提升函数，就地退出（义务 ②）
   }
   ipc.parent-drop(__ackeep0)                    ; 父进程：交出去的端点不再持有
   __acpids0 []i64 = with-cap(4)                 ; 本组的 pid 表（**组局部**）
   __acpids0.push(__acpid0)
   awy __acworst0 = task-group.wait-all(__acpids0) ; 组尾：waitpid 全部 + 取最坏退出码（义务 ③）
   __acworst0 != 0 -> {                            ; 义务 ④：崩了要留痕，但不判红（§4）
       eprint('nolang: pr group: a child process exited with a non-zero code {__acworst0}')
   }

awy {
    pr { ipc.send(EP, 'hi') }
}
⇒  __ac1() 的提升形参就是块里引用的父侧局部（与 `co { }` 同一套 `closureCaptures`）
```

`pr` 不产生任何**用户可见的值** —— 没有句柄、没有句柄类型。`__acpid0` 只在 HIR 内部存在。

**要 pid / 退出码 / 单点控制，走 `process` 这条轨（2026-12-11 补）**：`pr` 的 pid 表
（`__acpidsG`）是**组的局部变量**，用户代码里没有它的名字 —— 所以「自己调
`task-group.wait-all` 去按 pid 断言」对 `pr` 用户是关着的（那句措辞此前散在 §4 / §7.3，
读起来像给出了路，实际给不出）。句柄级操作一律走 `std/process`：

| 想要 | 用 |
|---|---|
| 拿到 pid | `pid = process.spawn(cmd)`（走 `sh -c`；Windows 变体目前是恒 -1 的桩） |
| 退出码 | `code = process.wait(pid)` |
| 单点 kill | `process.process-kill(pid, sig)`（builtin，POSIX `kill(2)`） |
| 非阻塞探测 | `process.process-waitpid-nohang(pid)` |

两条轨的分工：`pr` 是「起一群 **Nolang 子进程**、组尾统一回收 + 汇总最坏值」，不给单点
寻址；`process.spawn` 是「起一个**外部命令**、句柄自己拿」，没有组尾、也没有自动回收 ——
叫了 `spawn` 就必须自己 `wait`，否则留僵尸。**被信号杀掉的子进程 `wait` 返回 128+signo**
（shell 的 `$?` 惯例：`SIG-KILL` ⇒ 137、`SIG-TERM` ⇒ 143）：`process-waitpid` 同时解
`WIFEXITED` 与 `WIFSIGNALED` 两档，`code == 0` 因此只表示「干净退出」，`code > 128` 表示
「死于信号」（唯一的模糊地带是子进程自己 `exit 137`，与 `$?` 同样的取舍）。实测
`spawn('sleep 30')` + `process-kill(pid, 15)` ⇒ `killed: true`，随后 `wait` ⇒ `143`。

`co` 的降糖完全不变（`run` + 组尾 `awy <handle>`）。

**位置规则（2026-12-10 补齐）**：`pr` 必须是 `awy` 组的**直接**语句，判据不是
「在不在组里」，而是「在不在组的语句列表里」。展开的单位是组 —— pid 表、组尾
`task-group.wait-all` 都挂在组上，深处的 `pr` 没有落点。嵌在条件块 / 循环体里
的写法报 `acnest01`；此前它是**静默丢弃**：进程根本没起，程序照常跑完，退出码
还是 0。要「按条件或循环起进程」，把 `awy { ... }` 放进那个条件 / 循环里 ——
内层组自带 pid 表与回收，与外层组互不干扰。

### 2.4 捕获：冻结快照

**语义**：块里引用的父侧局部，在**启动那一刻**取样。子进程看到的是那个时刻的值，
父进程之后怎么改都影响不到它；子进程也改不回去。

**规则**（三条诊断）：

| # | 规则 | 诊断 |
|---|---|---|
| 1 | 只有**值语义**类型能进快照：整数 / 浮点 / `byte` / `bool` / `str` / `[]T`（`T` 也是值语义）/ `[N]T` / `struct`（字段全值语义）/ `option`（载荷值语义） | `eacsnap01` |
| 2 | `chan`、以及任何「共享可变状态」的类型不能进快照 —— 冻结一个队列的副本会让「恰好一个读者拿到」失效 | `eacsnap01` |
| 3 | 捕获名在块内**只读**：赋值、或当可写借用传出，都是错误 | `eacfrzn01` |
| 4 | 块内不得引用**可写的模块级变量**（常量可以）：CoW 之后每个进程一份，改一边另一边不知道 | `eacglb01` |

`ipc.ep` 是唯一例外，而且它**不进快照**：它是 fd，`fork` 之后子进程自然持有同一个内核对象。
所以「捕获一个端点」= 「把这个 fd 交给子进程」，语义与显式传参完全一致（§3.3）。

**接收者 `self` 也是一个捕获（2026-12-10 补齐）**：方法体里的 `.field` / `.method()`
在 AST 上是 `self.<...>`（parser 的 DOT 分支折出来的），而 `self` 不是局部变量、
`FuncVarTypes` 里也没有它。捕获集若只按「局部名」收集就会漏掉它，提升出来的
`__acN` / `__coN` 里 `self` 无绑定 —— MIR 报 `[m1rcg000] NoVal`，父侧先写
`v i64 = .n` 反而能过（那只是把字段读成局部变量）。现在按值把接收者传一份进去：
与其它捕获同构（写落在副本上），`pr` 侧仍受规则 3 约束（`acfrzn01`）。

**为什么规则 3 必须是错误而不是「静默丢弃」**：`co { }` 的现有语义是「写落在副本上」，
对协程是说得通的（值就在手边）；对进程就是**写进了一个马上要消失的副本**，编译器不该
让这种代码编过。

**实现：`fork` 不 `exec`，CoW 就是快照。**

`fork` 之后父子共享页面，任一方的写触发内核复制 —— 这正是「按启动时刻冻结」，
而且是**页面级**的：父侧之后释放、复用、重写那块内存，子进程看到的仍是旧内容
（写的是父侧那份私有副本）。`str` / `[]byte` / 嵌套结构全都不需要序列化。

代价是三条**显式义务**，写在 `ipc` / `pr` 的运行时里，一条都不能漏：

| 义务 | 内容 | 漏了会怎样 |
|---|---|---|
| ① 子进程重置 ipc 注册表 | 关掉父侧所有端点 fd，只留被捕获的那几个 | 兄弟进程互相持有对方的管道 ⇒ 永远等不到 EOF；race 的读者数也不对 |
| ② 子进程就地 `exit(0)` | 提升函数返回后立即退出 | 会顺着父进程的代码往下跑父侧的组尾，替父进程 `waitpid` |
| ③ 组尾 `waitpid` | 按登记的 pid 回收并取退出码 | 僵尸进程 |

**为什么不 `fork+exec`**（P5 的做法）：exec 之后地址空间消失，捕获值只能靠
**序列化 + 派发表 + argv 协议**带过去 —— 那就是把刚删掉的 `actor_codec`（2290 行）
换个名字请回来。`fork` 让捕获这件最贵的事变成零成本。

**为什么 P5 那句「纯 fork 是 fork 安全陷阱」不再成立**：那句话的前提是
`actor-proc.no` 头部写的清单 —— 信箱、Actor 槽位、泵、节点路由表、链路注册表。
这些随 §5 全部退场之后，隐藏全局只剩两个：`ipc` 的 fd 注册表、`co` 的调度栈。
第一个由义务 ① 显式清；第二个子进程根本不会用到（提升函数返回即 `exit`）。
清单从「十几处不可枚举」缩到「两处、各自有主人」，这才是这次敢改判的理由。

**风险与退路**：如果真的踩到 fork 不安全的点（stdio 缓冲重复 flush、libc 状态），
退路是「捕获值序列化 + `__acN` 派发表 + argv 传 id」，语法与语义都不变，只换传输。
这是 A/B 阶段可测的，不需要重新设计。

**已知限制**：`fork` 是 POSIX。Windows 与 `wasip1`（playground）上 `pr` 不可用，
要么编译报错，要么在 `ipc` 上按地上爬。第一批**只在 POSIX 上开**，与今天的
`actor-proc` 同一条边界。

## 3. `ipc`

### 3.1 对象与动词

只有一种对象：**端点**（一条可读可写的字节队列的一端）。没有句柄、没有类型参数。

```no
a, b = ipc.pair()                        ; 本地一对；a 留给自己，b 交给子进程
l    = ipc.listen('tcp://0.0.0.0:7000')
c    = ipc.accept(l, -1)                 ; 跨机器：接一条链路
c    = ipc.dial('tcp://host:7000')
```

失败与「已关闭」用**同一个**表示：`ep.f < 0`。没有 `?ipc.ep` 要解包 —— 绑不上端口
时拿到的就是一个失效端点，对它做任何事都安全地失败。这比 `nil` 省掉每一个动词
前的一次 match。`close` 因此是**方法**（`e.close()`）而不是 `ipc.close(e)`：它要
把调用方手里那个副本的 `f` 写回 -1，否则第二次关闭会去关一个已经还给内核的号码。

| 动词 | 语义 |
|---|---|
| `ipc.send(EP, body)` | 往这一端写一条消息。对端有 1 个读者 = 点对点；对端被 N 个读者继承 = **恰好一个**拿到（race） |
| `body, st = ipc.recv(EP, timeout-ms)` | 收一条。`-1` 永久等，`0` 只轮询 |
| `ipc.all(EPS, body)` | 广播：对一组端点各写一条（返回成功条数） |
| `EP.close()` | 关掉这一端（`self` 出参把 `f` 写回 -1，重复调用是空操作） |

`st`：`ipc.OK` / `ipc.TIMEOUT` / `ipc.CLOSED` / `ipc.ERR`。
**超时与对端关闭必须分开**：轮询循环里两者都 `ok = false` 会让「对端走了」被当成
「还没来」，这是最典型的挂死写法。

**为什么没有 `to` / `any` 两个动词**（v1 有）：它们是同一个写。点对点还是 race
**不由发送方决定，由「这个端点的对端被交给了几个读者」决定** —— 一个 socketpair
写一次，1 个读者是命令、3 个读者是抢单，内核仲裁，发送方无须知道。
v1 那两个名字是给同一个系统调用起了两个名字，写错了编译器也拦不住（两个都存在）。

**为什么广播仍是动词**：它确实多做了事（N 次写），而且「一组端点」这个入参
值得有个名字。等价于用户自己 `for` 一遍，但把「要么全发要么自己决定失败怎么办」
这个语义收在一处。

### 3.2 载荷与帧

载荷 `[]byte`，`str` 隐转。用户自己编解码 —— 不做类型化消息（那正是 `actor-wire`
504 行在做的事，也是这次要退场的东西）。

两种端点、两种帧，各一条实现：

| 端点 | 底层 | 帧 |
|---|---|---|
| `ipc.pair()` / `unix://` 监听 | `SOCK_DGRAM` socketpair | 一次 `write` = 一条消息，内核保边界（Linux 上限 ≈ 208 KB） |
| `tcp://` | `SOCK_STREAM` | `[u32 长度][载荷]`，收侧按长度读满 |

`SOCK_DGRAM` 不是为了省事，是为了 race：多个进程 `recv` 同一个 fd 时，
**每条数据报只会被一个读者取走**，内核保证。换成 `SOCK_STREAM` 就会一条消息被两个
读者各读一半 —— 边界和仲裁全都丢。

### 3.3 端点怎么到子进程手里

`fork` 不 `exec`，所以 fd **天然继承**，不需要 `dup2` 到约定编号，也不需要 fd 3 协议
（`child-boot` 那套随 `actor-proc` 退场）：

- `ipc.pair()` 返回两端：父侧留一端，另一端被 `pr` 块捕获 ⇒ 子进程拿到它。
- 子进程的 `__child-reset(捕获集)` 关掉其余全部端点 fd（义务 ①）。
- 本地端点、TCP 端点在这一点上**没有区别** —— 都是 fd。

### 3.4 跨机器（第一批就做）

```no
; 机器 A
l = ipc.listen('tcp://0.0.0.0:7000')
c = ipc.accept(l, -1)
body, st = ipc.recv(c, -1)
ipc.send(c, 'pong')

; 机器 B
c = ipc.dial('tcp://a.example:7000')
ipc.send(c, 'ping')
```

- 地址：`tcp://host:port`、`unix:///abs/path`。`listen` 接受 `0.0.0.0` 与具体网卡地址。
- 与本地端点**同一套动词、同一套载荷**，只有帧不同（§3.2）。所以「本机能跑的代码，
  把 `pair` 换成 `dial` 就能跨机器」。
- **不做**：认证、加密、重连、心跳、连接池。明文 TCP，只在可信网络用。
  要加密就套 `net/tls`（已有），要重连就在 `dial` 外面自己循环 —— 这是
  「想管理就自己发消息」的同一条原则。
- **不做远程 `pr`**：`pr` 是本机 `fork`。要让别的机器干活，就在那台机器上跑一个
  `ipc.listen` 的程序，本机 `ipc.dial` 过去。`pr` 与「跨机器」是两件正交的事。

### 3.5 语义边界（诚实清单）

| 能力 | 本机 | 跨机器 |
|---|---|---|
| 点对点 | ✔ | ✔ |
| race（恰好一个读者拿到） | ✔ 内核仲裁（`SOCK_DGRAM`） | ✘ **不提供** —— 一条 TCP 链路只有一个对端，抢单要靠对端自己派发 |
| broadcast | ✔ `ipc.all` | ✔ `ipc.all`（N 条链路各写一条） |
| 单条消息上限 | `MAX-MSG`（64 KB，发送侧自我约束） | 同 `MAX-MSG` |
| 空载荷 | **不允许**（0 字节与「对端关闭」撞车） | 允许（长度前缀 0） |
| 对端关闭的表示 | 读**失败**（errno 32/54/104/57/107），不是 EOF | 读到 0 字节 = EOF |

`send` 是**阻塞**调用，没有队列、没有背压：一次写超过内核缓冲时会等到接收方腾出
空间。单线程程序里「自己发、自己随后收」的大载荷会自锁（发送方等缓冲，接收方在
同一根线程上等发送方）。这不是 ipc 的缺陷 —— 想让发送方永不阻塞就得中间放队列，
那就是再来一套泵与背压。测试里的 40 KB 用例因此用 `process-fork` 开一个真读者。

跨机器的 race 消失是**物理决定的**，不是偷懒：要抢单就得有一处「谁空闲」的知识，
那是派发器，是用户的程序。本机之所以能有，是因为内核替我们做了那件事。

### 3.6 端点交接：子侧清场 + 父侧交出

`fork` 不 `exec` 让 fd 天然继承（不需要 `dup2` 到约定编号，也不需要 `child-boot` 那套
fd 3 协议），但也让**每一个**孩子攥着父侧的**全部**描述符。漏了清场不崩、不报错：

- 兄弟进程互相持着对方链路的另一端 ⇒「对端已关闭」永远等不到，`recv` 一直等到超时，
  症状是把「对面已经死了」读成「对面没说话」；
- race 的读者数偏多 —— 每个孩子手里还多攥着别人的端点。

所以交接是**一对**动作，缺一不可：

| 侧 | 动作 | 漏了会怎样 |
|---|---|---|
| 子 | `ipc.child-reset(keep)`：关掉注册表里不在 `keep` 的端点，并重建注册表 | 兄弟互持，CLOSED 永不到 |
| 父 | `ipc.parent-drop(keep)`：关掉自己交出去的那几个 | 父侧那份等于「自己跟自己连着」，CLOSED 永不到 |

注册表 `ipc._OPEN` 是模块级 owned 数组：`fork` 之后随 CoW 复制一份，子进程读到的**正好**
是 fork 那一刻的集合。不序列化、不传 fd 号 —— 这是 `fork` 不 `exec` 的直接兑现。

去重靠 `_remove(f)` 的返回值（「这个 fd 还在表里吗」），而不是「close 成功了吗」：fd 号
会被内核复用，同一个 `ep` 的多个值语义副本会 close 两次，第二次关的是一个**无辜的文件**。

**交接之后父侧那个 `ep` 副本悬空**（`f` 还是旧值，内核已经收回）。所以 `pr` 把被捕获的
端点当**移动**语义用：交出去之后不该再碰。✅ 已落地（2026-12-12）：编译器现在会报
**父侧 use-after-move 诊断 `acmved01`** —— `pr` 交出的 `ipc.ep` 在交出后到重新赋值前被
父侧读取即报错（`src/parser/process_move.go`，10 locale 全覆盖）；`tests/pr-basic.no`
等档的手写 `parent-drop` 纪律仍在，但不再依赖人记住。判据：交出口径与降糖
`expandOneProcess` 逐字一致（只有 `ipc.ep` 算端点，str 等快照交出后父侧仍有效），块体
里的 `ipc.send(b, ...)` 是子进程用法跳过，每个名字每函数只报一次；抢单（同一 ep 交多个
pr）的交出点不误报。

### 3.7 等待必须分段（darwin 的不可唤醒事件）

`ipc.recv` 的等待是**分段轮询**（`POLL-SLICE = 50`），不是一次 `poll` 到底。原因是实测的：

| 场景（`tmp/b-probe4`，两个真进程） | `poll` 结果 |
|---|---|
| 先等子进程退出，**再** `poll` | 立即就绪（0） |
| `poll` 已经睡着，子进程 200ms 后才退出 | 睡满 2000ms 才超时（-1） |

差别不是「谁先谁后」，而是**等待是不是已经进去了**：darwin 上 `AF_UNIX` + `SOCK_DGRAM`
的「对端退出」不产生可唤醒事件，只有下一次进入 `poll` 才看得见。于是一个阻塞的
`recv(-1)` 会**永久**挂在一条早已没人写的端点上 —— 症状是「应用挂住」，不是报错。

代价：空闲的 `recv` 每 50ms 醒一次（一次 `poll` 系统调用，不做别的）。换来的是「对端
走了」最迟一个段就能看见。stream 端点理论上 EOF 会让 `poll` 立即就绪，但同一段等待代码
没有理由分两套 —— 跨机器链路的断开同样可能只在下次重查时可见。

回归：`tests/pr-basic.no` 的 `t-drop-closed`。变异（`POLL-SLICE` 放大到 100 秒）会红。

### 3.8 `task-group`：为什么组表是局部变量

任务 id 与 pid 表都不放在模块级：

- **id** 是进程级单调计数器（`task-group.NEXT-ID`），0 保留给「没有任务」。子进程的 id 是
  作为提升函数的隐藏参数传下去的 —— 一个没人登记过的号对子进程没有意义，所以它不分配。
- **pid 表是组的局部变量**。模块级的表会让嵌套 `awy { pr ... }` 串台：内层组尾会把外层
  还没结束的孩子也阻塞收掉。切片的长度在切片头里（值语义），所以也没法做成
  `task-group.push(table, pid)` —— 传进去的副本 push 完调用方看不到。于是表由降糖代码
  直接持有，`task-group` 只提供消费端 `wait-all(pids)`。

组尾顺序：先等 `co` 结束，再 `waitpid` `pr` 的孩子。反过来的话协程可能正在读一个已经被
回收掉的子进程写过的端点。

## 4. 生命周期

| 事件 | 行为 |
|---|---|
| `awy` 组尾 | 先等所有 `co` 结束，再 `waitpid` 所有 `pr` 子进程，最后读退出码 |
| `pr` 子进程自行退出 | 组尾照常回收；**不重启**（`restart` 已退场）。要重启就在父侧循环 |
| 父进程退出 | 子进程继续跑到自己的块结束（`fork` 的语义），然后 `exit` |
| 子进程崩 | 组尾 `waitpid` 拿到非 0 退出码并汇总成「最坏值」，**接住**它：非 0 时 `eprint` 一行（每**组**一行、报最坏码），**不让档变红**。pid 表是组的局部变量，用户拿不到；要按 pid 断言或单点控制就走 `process.spawn` / `process.wait` / `process-kill`（§2.2） |

没有「优雅停止协议」（`KIND-STOP` 随 `actor-send` 退场）。要停一个子进程，就在 ipc 上
发一条消息让它自己 `return` —— 这就是「想管理就自己发消息」的字面意思。

## 5. 退场清单（文件级）

| 路径 | 规模 | 处置 |
|---|---|---|
| `src/std/actor.no` | 421 | 删 |
| `src/std/actor-proc.no` | 834 | **整份删**（`fork` 直接用 `process.process-fork`，`child-boot` 的 fd 3 协议不再需要） |
| `src/std/actor-node.no` | 952 | 删 |
| `src/std/actor-route.no` | 1160 | 删 |
| `src/std/actor-wire.no` | 504 | 删 |
| `src/std/actor-send.no` | 472 | 删 |
| `src/std/actor-pump.no` | 406 | 删 |
| `src/std/actor-chain.no` | 364 | 删 |
| `src/std/actor-link.no` | 560 | 删 |
| `src/std/actor-stats.no` | 117 | 删 |
| `src/std/actor-trace.no` | 104 | 删 |
| `src/checker/actor.go` / `actor_opts.go` | 265 | 删 |
| `src/build/actor_codec.go` / `actor_guard.go` | 2395 | 删 |
| `src/parser` 的 `ActorSpawnStatement` 全族 | ~250 + ast | 改成极简版（§2） |
| `tests/actor-*.no` | 27 档 | 删（新档见 §6） |
| `bench/actor/` | 3 档 1369 行 | 删 |
| `compiler/src/*.no` 的 actor 支持 | 509 处 | 删 |
| `docs/design/nolang-actor.md` | 3308 | 归档（文首加横幅），不再维护 |

**净减约 8000 行**；新增约 `ipc.no` 600 行 + 内建 30 行 + 捕获检查 200 行。

## 6. 迁移矩阵

| 现有档 | 能力 | 新档 |
|---|---|---|
| `actor-basic` / `actor-call` / `actor-unit` | spawn + 调用 | `pr-basic`（起进程 + ipc 一问一答） |
| `actor-codec` / `actor-wire*` / `actor-handle-wire` | 线格式 | **删除**（不再有 wire 协议） |
| `actor-pr` | `pr` 配置块 | `pr-block`（`pr { }` + 快照 + `it.id()` + ipc） |
| `actor-opts` | opts 校验 | **删除** |
| `actor-tree` / `actor-depth` / `actor-orphan` / `actor-down` / `actor-restart` | 监督树 | **删除**；重启由用户在父侧循环重写 |
| `actor-node*` / `actor-remote-spawn` / `actor-link` / `actor-relay` | 节点层 / 中转 | **删除**；跨机器由 `ipc.listen/dial` 承接 |
| `actor-deadlock` / `actor-backpressure` / `actor-pump` | 泵 / 背压 / 环检 | **删除**（同步调用没了，概念随之消失） |
| — | 跨机器 | `ipc-net`（两个进程，`tcp://`） |
| `co-named` / `co-timeout` | 协程 | **删除**（依赖具名 `co`）；配置折叠 / deadline 由 `src/parser/coro_config_scope_test.go` + `src/hir/group_tail_await_test.go` 在内部钉住 |

**诚实说明**：这是能力上的**净减少**。监督、背压、跨机器抢单都没有替代品 ——
用户选择「自己发消息自己处理」，就意味着这些要么写成用户态代码，要么放弃。
跨机器这一次**补上了字节层**，但只有字节层：谁连谁、连几条、断了怎么办，都是用户的程序。

## 7. 未决（剩下的）

1. ~~`ipc.open` 名字唯一性~~ —— 已消解：`ipc.pair()` 无名，`listen` 用真实地址。
2. ~~`it.id()` 分配~~ —— 每组一个从 1 起的计数器，`co` / `pr` 共用同一个组的计数。
3. ~~子进程崩了，组尾怎么报~~ ✅ 已定（2026-12-11 定为 §4 口径，此前本节写成「降糖丢弃」，
   与 §4 打架）：组尾把 `task-group.wait-all` 的返回值接进 `__acworstG`，非 0 时 `eprint`
   一行（`nolang: pr group: a child process exited with a non-zero code {worst}`）——
   **每组建一行**，报最坏码，组尾本身不失败、档不变红。`wait-all` 自身仍不打印子进程
   非 0（只汇总；回收失败才打印）。**那句「要知道是哪个 pid、要断言退出码就自己调它」是
   不可兑现的**：`wait-all` 的实参是组的局部 pid 表，用户写不出那个名字。要单点寻址
   就用 `process.spawn` 自己起进程（§2.2 的对照表）。
4. ~~`co` 是否改用 ipc~~ —— 不改：进程内数据流用 `chan`，跨进程字节用 `ipc`。
5. ~~`recv` 超时可选性~~ —— 必须传。
6. ~~删的节奏~~ —— 先加后删（§9）。
7. ~~`ipc.all` 要不要~~ ✅ 已定并落地：`ipc.all(EPS, body)` 广播，返回成功条数（§3）。
   `tests/ipc-basic.no` 覆盖（52 断言，含广播）。「失败怎么算」统一为「返回成功条数」。
8. ~~`pr` 在 Windows / wasip1~~ ✅ 已定并落地（2026-12-11）：**编译期报错**。诊断 id 记为
   `eacpsx01`（本节原先记的 `eacposix01` 有 10 个字符，撞上仓库「message id 必须是 8 位
   base36」的硬规则，`i18n/catalog` 的 `TestEveryIDWellFormed` 直接拒；缩写后 8 位且不撞名）。
   实现位置 `build.validateProcessForkTarget`：判据是**降糖产物**里的 `process.process-fork()`
   （`process` 限定名，不认裸名 —— `std/process` 的 `spawn` 内部就用裸名，而 POSIX / Win32
   两份变体在合并后的树里并存，认裸名会把只用 Win32 后端的程序误杀），所以诊断位置正好
   落在用户写的那行 `pr` 上。两目标的处境不同，写进本节而不是诊断文案（一个 id 只能有
   一种文案）：**windows** 有 Win32 后端，出路是 `process.spawn`；**wasi** 完全没有进程
   创建能力，只能去掉这个 `pr` 组。POSIX 目标零成本（判据前置为 `goos ∈ {windows, wasi}`，
   其余目标整个函数直接 return）。
   自举侧同步（2026-12-11）：`compiler/src/ps.no` 现在能解析 `pr` 的两个形状并产出
   `ProcessSpawnStatement{form: call|body}` —— 此前它把 `pr worker(1)` 撕成
   `ExpressionStatement{pr}` + `ExpressionStatement{CallExpression}` 两条幽灵陈述
   （无诊断、整棵树错位）。**但自举前端只做到 Surface**：降糖（pid 表 / fork 序列 /
   组尾 wait-all）仍只在 Go 的 `LowerSurface` 里，所以 `h2m.no` 遇到这个 kind 会落进
   `hd == 0` 的 honest 门禁（`agg.unsup` 递增），自举链在 `pr` 上是**明确不支持**而不是
   静默产出错误代码。同一件事也解释了为什么 `ps-test.no` 里的 `pr` 用例不能拿
   `./bin/no ast` 当 oracle：那个命令跑降糖收尾，`ProcessSpawnStatement` 根本不会出现在
   输出里；真 oracle 是 `SkipLowering` 的 dump。
   顺带修掉一个表缺口：`scripts/gen_ast_spec.py` 只认 `kv("label", n.Field)`，而 dump 里
   原本写的是局部变量 `form`，于是 `compiler/src/asp.no` 的 kind 56 少一条 SCALAR，
   自举 dump 出 `ProcessSpawnStatement{}`。给节点加派生字段 `Form` 后表才完整
   （`ProcessSpawnStatement.Form` 的注释记了这条因果）。
   **自举降糖：v0 已落地（2026-12-11，s171）**，但地基比预期低一层，先把地基补了。
   上一版这里写的是「先补 `pr` 降糖会产出一棵同样 unsup 的树」——**这句只对带 `ipc`
   载荷的 `pr` 成立**。本轮用不含 `ipc` 的探针把结论修正了：`pr { }` / `pr { print('x') }` /
   `pr p()` 三者的缺口**恰好只有 `ProcessSpawnStatement x1`**（自举链对 `process.*` 一无所知），
   与 `ipc` 无关。真正的分层是：

   - 自举链**没有任何进程原语**，也没有 std 签名表（`str.len` / `math.abs` / `str.to-bytes`
     全部 unsup ⇒ 任何 std 调用都编不出来）。所以 `pr` 的产物不能靠 std，只能靠 libc 级
     builtin —— 与 `os.get-pid` 同路。
   - 于是 v0 落地成三层：
     ① **原语**：`cg-runtime.no` 加 `@nolang_process_fork` / `@nolang_process_waitpid` /
        `@nolang_process_exit` 三个助手（`declare` 在 `cg-runtime-decls`），MIR 加
        `OP-PROCFORK=130` / `OP-PROCWAITPID=131` / `OP-PROCEXIT=132`，`cg.no` 三条发射臂。
        waitpid 的解码与 Go 的 `decodeWaitStatus` 逐义相同（`sig = st & 127`；
        `WIFSIGNALED = sig != 0 && sig != 0x7f` ⇒ `128 + sig`；否则 `(st >> 8) & 255`；
        waitpid 本身失败回 -1）。退出用 `_exit(2)` 而**不是** `exit(3)`：后者跑 atexit、
        冲刷 stdio，子进程会顺着落到父侧收尾路径。
     ② **认领**：`h2m.no` 的 host builtin 路（与 `fs` / `os` 同形）只认
        `process.process-fork` / `-waitpid` / `-exit` 三个名字；`h2m-ty-of` 同步补一支 ——
        **缺这一支的实测症状**：含控制流（`mem==1`）的函数里 `pid = process.process-fork()`
        的槽宽在 `h2m-scan` 阶段推不出（留 -1）⇒ `h2m-slot-decl` 计 unsup，连带走 pid 的
        每次读都记 ID 失败；直線式（`mem==0`）不铺槽所以同一份码正常 —— 两模式分岔，
        只有带分支的 `pr` 才暴露（探针 `c1` 过、`c2` 挂 5 条即此）。
     ③ **降糖**：`h2m-lower-process-spawn` 展开调用形态（`fork()` → `pid == 0` 分支 →
        执行体 → `process-exit(0)`），`h2m-lower-block` 在块末逐个 `waitpid` 回收。
        ⚠️ 组尾必须**跳过 `<= 0` 的 pid**：fork 失败留 -1，对它调 waitpid 等于
        `waitpid(-1)`，会把**别的组**的子进程也收走（父侧再 wait 就 ECHILD）。

   **实测**：`pr p()` 输出 `child-run` + `parent-after` 两行（子进程就地退出，父侧继续）；
   组内两个 `pr` ⇒ `a` / `b` / `after`，无僵尸。cg-test 363 → **367**（三条指令文本 +
   一条「exit 无结果值」反向断言），h2m-test 1437 → **1440**。

   **自举降糖 v1（2026-12-11 续，s171）—— 三种形态都通了**：
   v0 只认调用形态，块形态 / 汇报文字 / WNOHANG 都记 unsup。v1 把这三项补上，
   并把「为什么不能照 Go 做」写成了代码里的注释：

   - **块形态 `pr { ... }`：就地降级，不提升成函数**。Go 提升成 `__acN(caps)` 是因为它要对
     捕获清单跑三条型别检查（`acsnap01` / `acfrzn01` / `acglb01`），而清单一律来自
     `sem.FuncVarTypes` —— 自举侧没有型别表。就地降级的语义是等价的：fork 之后子进程是
     CoW 副本，块体读父侧局部量拿到的就是 fork 那一刻的快照；块内新声明的名字落同一个
     扁平名字表（h2m 没有作用域出栈），但子进程写的是**自己**的地址空间，父侧后续读到的
     仍是 fork 时的值 —— 与「快照只读」同效。代价（写进 `h2m-lower-process-spawn` 的注释）：
     块内重新声明父侧同名局部（Go 以 `acfrzn01` 拒收）在自举侧照做且槽型别以块内为准，
     属于 Go 已禁的写法；快照型别检查不做（chan/map/ptr 在自举链本来就编不出来）；
     **块内 `return` 以及指向块体之外的 `break` / `continue` 一律记 unsup** —— 它们在 Go 里
     落在提升函数的局部作用域（`return` = 提前结束任务、跨函数的 break 根本编不过），
     就地降级却会从外层函数/循环生效、子进程顺着跑父侧代码，这是真语义分岔，
     判据是 `ctx.nterm` 前后计数（块体自开循环里的 break 目标块 id >= `ctx.pblk`，放行）。
   - **`it.id()`：降级期折成 `OP-CONST`**。Go 走 AST 改写在 `foldGroupItIDs` →
     `foldItIDCalls`（reflect `Set` 换成 `IntegerLiteral`）；自举侧不改 AST，在
     `h2m-lower-expr` 认领 `it.id()` 并**直接发常量**（组内序号由 `h2m-lower-block` 的
     计数器写进 `ctx.tid`，1 起）。两条守卫缺一不可：`it` 未被局部遮蔽、且不在值位 match
     臂内（`itv-n == 0` —— 那儿的 `it` 是载荷，`id` 可能是用户自定方法）。`h2m-ty-of`
     同步补一支，否则含控制流的函数里 `n = it.id()` 的槽宽推不出（与本轮 `process` 那支
     同一个坑，实测分别连坐 5 条 unsup）。
   - **组尾汇报：一行文字，与 Go 同字**（`nolang: pr group: a child process exited with a
     non-zero code N`）。Go 用 `fmt.Sprintf` 把整句塞进一个 `StringLiteral`（AST 可写），
     自举侧不能改写 AST，故拆成「字面段 + i64 + 换行」三条 `OP-PRINT`（`h2m-print-lit` 走
     stderr 流）。**最坏码是 SSA 链算的，不用 alloca 槽**：`max(a,b) = a + (b-a)*(b>a)`，
     只用 `ADD/SUB/MUL/CMPGT` —— 半路 `OP-ALLOC` 在「循环体内的组」上就是每次迭代新摊
     一份栈（同 `h2m-smv-name` 记录的理由）。
   - **WNOHANG：`process-waitpid` 的 options 改成执行期值**（`OP-PROCWAITPID` 的 `y` 槽）。
     helper 的判据是 `rc < 0 || (rc == 0 && options != 0) ⇒ -1`；阻塞模式 `rc` 恒 > 0，
     故与 Go 的 `ret <= 0` 逐字等价。实测：`waitpid(pid, 1)` 先回 `-1`（子进程还在跑），
     随后 `waitpid(pid, 0)` 回 `5`（子进程 `_exit(5)`）。

   **仍然不做（诚实记录，不是静默）**：① **端点交接**（`ipc.child-reset` /
   `ipc.parent-drop`，义务 ①）—— 自举链没有 `ipc`，`ipc.ep` 型别根本不存在，
   「兄弟进程互持管道」的问题也无从发生；等 ipc 进自举链再补这一半。
   ② **逐 pid 归因**：汇报只报最坏码（与 Go 同口径），
   想知道哪个 pid 崩了，Go 侧也没有 API（§7.3 已记）。
   （原先列在这里的 `#{timeout}` 已在 v2 落地，见下。）

   **自举降糖 v2（2026-12-11 收尾，s178）—— `#{timeout}` + `cancelled()` 补齐**：
   v1 结束时这里写的是「deadline 写了没人读，等于死值」。v2 把「谁读」也补上了，
   三层各一处，缺一层整条链就是死值：

   - **① parser（`ps.no`）**：`#{timeout = <ms>}` 的值落到 `ProcessSpawnStatement`
     的**第 2 个纯量槽**（槽 1；`form` 占 0）。两条容易踩空的细节：
     · 值解析走 `str.to-i64()`，**只认 INT 字面量**且必须 > 0 —— Go 的
       `parseAnnotationValue` 用 `strconv.ParseInt(lit, 10, 64)`，所以 `#{timeout = 0x32}`
       在两侧都是「无 timeout」（若照抄字面量文本，dump 会在 `timeout: 0x32` vs 不印 上分岔）；
     · **无注解时也必须写 `'0'`**，不能留空槽：interpret 的 `wanted` 对空串判成「非 '0'」
       ⇒ P-NON-ZERO 会印出 `timeout: `（实测：本文件两条既有 `pr` 用例当场变红）。
     跨陈述传递用 `p.ao-tmo`（与 `p.ao-ovf` 同形）：独立 AnnotationStatement 与目标
     `pr` 是**兄弟**节点，值必须跨一次 `ps-parse-stmt` 存活。
   - **② `no ast` / asp 表（`dump.go` + 生成物）**：`dump.go` 用 `kvn("timeout", n.TimeoutMs)`
     印（0 不印），`scripts/gen_ast_spec.py` 机械抽成 `{1, pNonZero, …}` 一条 SCALAR，
     `compiler/src/asp.no` / `spec_gen_test.go` 重生成（`problems == 0`）。这一层是
     **自举 parser 的 oracle**：没有它，上面那条槽在自举侧没有任何对拍依据。
   - **③ 运行时（`cg-runtime.no` + `h2m.no`）**：`@nolang_process_deadline_ms` 是本进程
     的**全局**（fork 给子进程私有副本，父侧写不到子侧），配 `@nolang_now_ms`
     （gettimeofday；`tv_usec` 只取低 32 位 —— Darwin 的 `suseconds_t` 是 32 位）、
     `@nolang_process_set_deadline(ms)`（now+ms，ms<=0 清零）与
     `@nolang_process_cancelled()`（deadline 非 0 且到期）。MIR 加
     `OP-PROCSETDL=133` / `OP-PROCCANCEL=134`。`h2m` 在 fork 的**子进程分支**里、
     **被调体之前**发 SETDL —— 顺序是语义：写在被调函数之后，被调函数若自旋等
     `cancelled()` 就永远等不到 deadline（本轮真踩：h2m-test 里「fork 之后 / exit 之前」
     的粗断言照样绿，跑真程序才暴露，子进程 5 秒未退出）。
     `it.cancelled()` / `async.cancelled()` 两形同源（同一个 builtin），都走 host 通道。
   - **与 Go 的刻意差异**：自举链没有 `%task` / 调度器，`cancelled()` 只有「进程 deadline」
     一臂 —— 对 `pr` 子进程（`current_task` 为 null）而言，Go 走的正是这一臂，不是近似。
     `co` 的 `%task.cancelled` 那一臂不存在，因为自举链根本没有 `co`。另：布尔在自举侧
     以 i64 承载，故 `print(it.cancelled())` 打 `0`/`1` 而 Go 打 `false`/`true`（与
     `fs.is-file` 同款口径）。

   **实测（v2）**：`#{timeout = 30}` + 子进程自旋 `(it.cancelled()) -> { seen = 1 }` ⇒
   子进程在 ~30 ms 后看到 `seen = 1`（约 1.8M 次迭代）、父侧照跑；`#{timeout = 5000}` +
   立即取值的子进程 ⇒ `early cancelled 0`（未到期）；调用形态 `pr w()`（被调函数里自旋）
   同样按 30 ms 收口 —— 这三条在 Go 编译器上逐条对照过（除 bool 打印形）。
   ps-test 55 → **58**（timeout 落槽 / 两注解群连写 / 打在 let 上丢弃），
   cg-test 367 → **383**（helper 形文本 + SETDL/CANCEL 两条发射臂 + 「SETDL 无结果值」反向），
   h2m-test 1447 → **1464**（块形态与调用形态的 deadline、无 timeout 不发、非 pr 丢弃、
   两形 cancelled，以及**与 callee 的相对顺序**）。

   **v0 的历史记录（保留，便于对照）**：v0 只认调用形态，块形态记 unsup（理由：提升要算
   捕获清单的型别）；汇报只把非 0 退出码打成裸 i64；`process-waitpid` 只收字面量 `0`。

   **同一件事的两个连带发现**：`build/forward_call.go` 的 `windowsUnavailable` 里本来就有
   `"process-fork": "no fork(2) on Windows"` —— 那条只管 **builtin 直调**
   （`process.process-fork()`），报的是 builtin 名；`eacpsx01` 在 AST 阶段、报的是用户
   `pr` 那行，两条互补不重复。另：上一轮那两件（`drv.no` 的 6 处裸名、unsup 报表指名构造）
   仍然有效，记在这里备查。

   块通道（`agg.unsf/unsk`）口径不动，`h2m-test` 全过。
9. ~~宣言语句不认 `[]模块.类型`~~ ✅（B 阶段顺手修了）：`[]` 分支手搓 `NamedType`，
   只吃单个 IDENT，于是 `eps []ipc.ep` 在 `ipc` 之后撞上 `.` 被推成「expected
   assignment operator」（yh8904fm）—— 症状看起来像少了 `=`，与真实原因无关。
   改为走 `parseTypeExpression`（它本来就支持点号，参数与结果位置一直走这条路）。
10. **`{ cond -> body }` 不带裸 `->` 兜底臂时不是 if/else 链**，而是若干独立 if ——
    条件互斥才安全。本轮在 `ipc.recv` 上踩过：`true -> …` 只是又一条条件臂，不是
    else，于是 dgram 分支跑完又进了 stream 分支，阻塞在空队列上。
11. 🔴 **`return` 曾完全不终止后续同级语句**（B 阶段查出并已修，`src/mir/hir2mir.go`
    `lowerBlock`）：MIR 把后续语句降进同一个块，而 codegen 先输出块内指令、最后输出
    终结指令，于是它们排在 `ret` **之前**执行。comptime 折叠掩盖了纯常量函数的情形，
    只有含循环（折叠不了）的函数暴露。守卫：`tests/return-early.no`（9 断言，折叠开/关
    都跑；反向验证：去掉修复后 7 红）。这是语言语义缺陷，不属于本设计，但 B 阶段的所有
    验收都建立在它之上。
    **连锁**：`src/build/transpiler_inject.go` 的 `leave` 注入曾在 2026-11-12 删掉「在
    `return` 前插 leave」，理由写着「块尾的 leave 在 return 跳出时照样会执行」—— 那句话
    的真因就是本缺陷。修好 return 之后必须**恢复**该注入（插整条作用域链、逆序），否则
    return 路径上的资源全不释放（`test-std/src/leave.no` 会红）。**未修**：`break` /
    `continue` 同样跳过所在块的块尾 leave，循环体内的资源提前跳出会泄漏。
12. 🔴 **darwin 上 dgram 的「对端退出」不是可唤醒事件**：`poll` 已经进入等待之后对端
    才退，`poll` 照样睡满超时；只有**下一次**进入 `poll` 才看得见。所以阻塞等待一律
    分段醒来重查（`ipc.POLL-SLICE = 50`）——一次 `poll` 到底的话，`recv(-1)` 会永久
    挂在一条早已没人写的端点上。

### 7.1 C 阶段（parser 收窄）落地记录

- `pr` 只剩 `pr f(args...)` / `pr { ... }`；名字、模板、配置块、状态字面量四种旧形态
  统一报 `acform01`（`E_AC_FORM`）。`pool = actor(...)` 报 `entgone1`。
  `coroutine(...)` 配置 struct 已整体删除（旧写法报未定义标识符）；timeout 改由
  `#{timeout = <ms>}` 行注解挂在 `co` / `pr` 上表达：
  `co` 写 `%task.deadline_ms`，`pr` 在 fork 的子进程分支写进程级 deadline
  （`__set-current-timeout`），两者都由 `it.cancelled()` 协作式观察。
- 展开从「`actor.spawn` + 组尾 `stop`」换成 §2.3 的 fork 序列，落在
  `parser/lowering.go` 的 `expandActorGroup` / `expandOneActor`。**顺序**：必须放在
  `lowerProgram` **之后** —— 捕获端点要判断「这个名字是不是 `ipc.ep`」，而那张
  `sem.FuncVarTypes` 表在 lowerProgram 期间才补齐 `a, b = ipc.pair()` 的目标名。
  放前面时块里每个捕获名都查不到型别。
- 🔴 **块内多值绑定必须算「块内自己声明」**：`closureCaptures` 的 local 集合原来只收
  `LetStatement`，于是 `body, st = ipc.recv(...)` 的目标被当成父侧变量传进提升函数
  —— 生成 `__acN(body, st, b)`，两个实参在调用点根本不存在，报「未定义标识符」且
  落点是合成语句。修在 `lowering.go` 与 `tohir.go` 两处（co 的闭包捕获有同一个洞）。
- 提升函数用 `*FunctionDefinition`（不是 `LetStatement` + FunctionLiteral）：前者在
  模块顶层，路径上不涉及命名规范检查（名字含 `_` 自动跳过）；后者会被当成模块级
  变量绑定。
- `ASTVersion` 2026-12-09.2 → 2026-12-10.1（`ActorSpawnStatement` 字段收窄、
  `EntityDeclStatement` / `ActorConfigItem` / `EntityConfigItem` 三个节点删除 ⇒ gob
  形状变了）。
- 验收：`tests/pr-block.no` 11 断言（调用形态、块形态、交接成对 → CLOSED、冻结快照）。
  Go 侧 `TestActorSpawnsLowerToFork` 钉降糖形状，`TestActorLegacyFormsRejected` /
  `TestActorFormsAccepted` 钉七条诊断与五条零诊断。

### 7.2 D 阶段（捕获检查 + `it.id()`）落地记录

三条诊断落在 `src/parser/actor_capture.go`，在 `expandOneActor` 提升块体**之前**跑完：

| 诊断 | 判据 |
|---|---|
| `acsnap01` | 捕获值的 `ty.Kind` 属于 {Chan, Map, Actor, Func, Ptr, View, Union}，或 Named 的字段表里有这些。`Under` 先解别名；字段表查不到就放行 |
| `acfrzn01` | 块内赋值目标的名字在**这个位置之前**已有父侧绑定。四种形态：`x = ...`、`a, b = f()`、`x.f =` / `x[i] =`、`x ?= ...` |
| `acglb001` | 块内引用「可写的模块级名字」。可写 = 顶层同名 let 多于一条，或任何非顶层位置出现 `X = ...`（`X` 整名不含小写） |

- 🔴 **`eacfrzn01` 的判据必须按位置，不能按名字集合**。`x = 1` 首次声明与重复赋值在
  AST 上**都是 `LetStatement`**（重复赋值与重复声明的区分在 build 层），`sem.FuncVarTypes`
  又是函数级全集、分不出先后。拿名字集合判会把 `pr { body, st = ipc.recv(...) }` 误报成
  写父侧的 `body`/`st`（父函数后半段确实有同名局部，但那时子进程早就退出了）——
  实测 `tests/pr-block.no` 当场 2 红。修法：`outerBindingsBefore(fn, at)` 只收
  `Pos() < pr 的位置`的声明 + 函数参数/结果参数。
- 🔴 **捕获检查只挂在 `pr` 上，不碰 `co`**。`co` 捕获 `chan` 是它的正常用法，块内写也只
  落在协程自己的副本上；把检查挂上去会让整个 async 用法当场坏死。三条诊断的文案也都
  写着 `'pr { ... }'`，别复用。
- **`it.id()` 是编译期常量**，不是运行期取号：组内第几个任务在展开时已经确定，折叠成
  整数字面量之后子进程里一个字都不用算，同组 id 也唯一且不受调度顺序影响（`co` 的
  启动时机本来就不确定）。计数器 `pr` / `co` 共用，从 1 起。
  实现在 `foldGroupItIDs` + `foldItIDCalls`（反射原地 `Set` 接口槽，不改 AST 形状）。
  **纯 `co` 组也要折叠** —— `expandActorGroup` 曾经在「组内没有 pr」时直接 return，
  于是最需要它的那侧没跑到；折叠已提到这个早退之前。
- `ASTVersion` 2026-12-10.1 → 2026-12-10.2（gob 形状没变，但旧 blob 存的是未折叠的糖树，
  解出来不会重跑展开 ⇒ `it` 会留成未定义标识符）。
- 验收：`tests/pr-capture.no` 15 断言 + `no vet` 干净（值语义快照 / 块内局部不污染父侧 / `pr` 序号 1、2 /
  `pr`+`co` 共用计数器）；`src/parser/actor_capture_test.go` 四条反例 + 四条正例 + 折叠单测。

## 8. 为什么连 P5 一起退

P5（节点、路由、hop、gen、远程 spawn）的全部价值是「让跨进程的方法调用看起来像本地
方法调用」。`#{actor}` 与 `h.m(...)` 一退场，那套机器就没有入口 —— 留着是无入口的死代码。

更要紧的是方向：跨机器应当建立在**字节管道**上（`ipc.dial`），而不是建立在
「方法即消息」的线协议上。后者要求跨进程 schema 与版本兼容（`actor-wire` + `gen` +
协议版本闸），前者只要长度 + 载荷。P5 做完的 `gen` 之所以只能当「只写不判的标签」
（§5.1.4），根子就在这里：它想校验的东西（「这是不是同一个 Actor」）是**类型化消息**
才有的概念，字节管道里根本不存在。

## 9. 分阶段

| 阶段 | 内容 | 判据 |
|---|---|---|
| A ✅ | `net.socketpair-dgram` 内建 + `ipc.pair/send/recv/all/close`（本机，无 `pr`） | `tests/ipc-basic.no` **52 断言全绿**：边界、状态码、广播、两进程抢单、unix stream 40 KB |
| A2 ✅ | `ipc.listen/accept/dial` + 两种帧 + 超时（跨机器） | `tests/ipc-net.no` **19 断言全绿**：`unix://` 与 `tcp://` 各一条真两进程链路；变异（帧长度写反成大端）被抓 6 红 |
| B ✅ | `pr` 启动原语：`fork` + fd 交接（子侧 `child-reset` / 父侧 `parent-drop`）+ 组尾 `waitpid` | `tests/pr-basic.no` **21 断言全绿**：一问一答、CLOSED 交接、清场计数、两进程抢单、退出码最坏值；变异（`parent-drop` 空操作）被抓 6 红 |
| C ✅ | parser：`pr f(...)` / `pr {}` 落地，四种旧形态报错 | `src/parser/*_test.go` 全绿 + `tests/pr-block.no` **11 断言全绿** |
| D ✅ | 捕获检查（`acsnap01` / `acfrzn01` / `acglb001`）+ `it.id()` 折叠 | `src/parser/actor_capture_test.go` 4 反例 + 4 正例 + 折叠单测；`tests/pr-capture.no` **15 断言全绿** |
| D2 ✅ | `pr` 的 `#{timeout}` + `it.cancelled()`（与 `co` 同语义） | parser / fmt / mir 回归全绿；`tests/pr-timeout.no` **4 断言全绿** |
| E ✅ | 退场：std 11 档、checker、build codegen、27 档、自举编译器 509 处 | 2026-12-12 实测 `no test test-std/src` rc=0 / 131 档 `ALL TESTS PASSED` / 0 红 / 0 timeout；`make gen no` 通过 |
| F ✅ | 文档：`nolang-actor.md` 归档，本文转正典 | `nolang-actor.md` 已加归档横幅；`ipc.all` 定稿（§7 第 7 条）；父侧 use-after-move `acmved01` 落地（§3.6）；标签跳转修复（§6.11 续）|

A / A2 不碰任何现有代码（纯新增 + 一个内建），今天就能开始。B 起开始碰 std 的进程
原语，C 起才开始动 parser 与 `ASTVersion`。

## 10. 自举链（SHS）落点：`co` 为什么只能是「就地跑完」

自举编译器（`compiler/src/*.no`）没有 std 签名表，也没有 `ipc` ⇒ `co` 的落法必须
在不依赖二者的前提下**语义等价**，否则宁可诚实拒收（`h2m-mark` 整函数不产码）。

### 10.1 等价性前提（都是实测，不是推理）

| 事实 | 实测 | 后果 |
|---|---|---|
| Go 的 `co` 在 spawn 点 **run-until-park** | `awy { co { print('CO') } print('BODY') } print('TAIL')` ⇒ `CO` / `BODY` / `TAIL` | 自举链没有 `ipc`/`chan` ⇒ 块体内**不可能**出现 park 点 ⇒ 「就地跑完」与 Go 同序 |
| `co { ... }` 的自由量按值**快照** | `x=1; awy { co { x=9; print('in',x) } } print('after',x)` ⇒ Go 打 `in 9` / `after 1` | 就地降级没有快照 ⇒ 写块外名字即语义漂移，必须 gate |
| `co f(args)` 的实参在 spawn 点求值、输出参数写穿 | 同一地址空间，无拷贝 | 直接发调用即可，无需 gate |

第一条是整个降级方案的地基：**如果哪天自举链接入 `ipc`/`chan`，这条前提立即失效**
（块体内出现 `recv` 就是 park 点，Go 会让出、就地降级不会）——届时 `h2m-lower-co`
必须改成真正的任务切换，或把含 park 点的块体记 unsup。

### 10.2 落法

- `co f(...)`：`CONST ms` → `OP-TASKBEGIN` → 直接 `call` → `OP-TASKEND`。
- `co { ... }`：同样包一层 task 作用域，块体走 `h2m-lower-block`（就地降级）。
- **任务级 deadline 与进程级是两套**：`co` 落 `@nolang_task_deadline_ms`（`OP-TASKBEGIN`
  存旧值、`OP-TASKEND` 还原 ⇒ 嵌套 `co` 各自隔离），`pr` 落 `@nolang_process_deadline_ms`
  （fork 后子进程私有副本）。`it.cancelled()` 两臂取 or —— Go 在没有 current_task 时
  走进程臂，`pr` 子进程常态就是没有 task ⇒ 对 `pr` 不是近似。
- **没有 `#{timeout}` 也要 `begin(0)`**：新任务的 deadline 从 0 起算，不继承外层。

### 10.3 写穿闸（快照差异的诚实门禁）

判据是**词法序**：`c.lex` 按降级顺序记名字（只增不弹、同值去重），进入块体时把
长度存进 `c.cobase`；块内某条 let 的名字若在 `[0, cobase)` 里出现 ⇒ 写的是块外已
宣告的量 ⇒ 计 unsup。

两条走不通的路都踩过，记在这里：

| 判据 | 为什么不行 |
|---|---|
| `c.names` 下标 < cobase | `mem == 1` 的前扫描先把**整函数**局部量（含块体内的）铺进 `c.names` ⇒ 块内 let 一律判成块外（实测误杀 4 条） |
| AST「块体内有同名 let」 | 分不清「块内新宣告 `y = 1`」与「再赋值块外的 `x = 9`」——两者都是同名 let ⇒ 写穿漏判（`h2m-test` s179 当场抓出） |

残留风险（已知）：块内对被捕获的 owned 值做**方法变更**（`v.push(x)`）不是 let 陈述，
这道闸看不到；要堵只能等自举链有能力做真正的快照（型别表）。

### 10.4 端点交接（义务 ①）在自举链：子侧已做，父侧空操作

**先把两个原计划的前提推翻（实测，2026-12-11）**：

| 原计划 | 实测结论 |
|---|---|
| ① `ipc.ep` 结构体进 `compiler/src`，模块级 `_OPEN` 注册表跟着走 | 自举链**没有模块级变量**（`compiler/src` 全篇零处），也**不解析 `#` include**（`# compiler/src/ix` + `ix.inc(1)` 在 SHS 落 `CallExpression unsup`，Go 正常）⇒ 模块化的 `ipc` 根本进不了自举链 |
| ② `socketpair-*`/`send`/`recv`/`close` 三处接线 | 只做了 `socketpair-dgram` 与 `close`（交接所需的全部）；`send`/`recv`/`poll` 未做 |

于是交接的实现换了地方 —— **表搬进 runtime**（`cg-runtime-ios`，静态数组 64 项）：
`socketpair` 建对时登记两颗、`close` 时注销、`pr` 子进程起来时整表关掉。
这与 std 的 `_OPEN` 同效（fork 的 CoW 副本正好给子进程「fork 那一刻」的视图），
只是不需要 Nolang 侧有全局变量。

| 侧 | 自举链的做法 | 与 Go 的差別 |
|---|---|---|
| 子（`child-reset`）| `h2m-emit-fd-reset` 在 fork 之后、执行体之前发 `OP-FDCLOSEALL`：关掉表里**全部** fd | Go 带 `keep`（= `pr` 块体捕获到的 `ipc.ep`）；自举**算不出 keep**（没有型别表）⇒ 全关 |
| 父（`parent-drop`）| 不发 | `keep` 恒空 ⇒ `parent-drop` 是空操作 |

**受限子集的契约（必须写进使用侧）**：`pr` 执行体**不得使用**父侧端点。
代价是没有任何编译期诊断（端点型别在自举侧不可知），所以这条限制只活在文档与
`h2m-emit-fd-reset` 的注释里。哪天自举链有了型别表，这一支才升级成带 `keep` 的版本。

**为什么不能省（「反正子进程很快 `_exit`」是错的）**：① 孙进程继承 —— 子进程再 fork
会把父侧端点带进孙子，父侧「对端已关闭」永远等不到；② 抢单读者数偏大 —— 每个孩子
手里多攥一份别人的端点，`race` 的读者数是假的。

**一条实测出来的 Go/SHS 分歧（不是近似，是差别）**：同一份
`a, b = net.socketpair-dgram(); awy { pr { net.close(a) } }` ——

| 侧 | 子进程 `close(a)` | 原因 |
|---|---|---|
| Go | **0**（子进程还握着 a 的副本）| `_OPEN` 只由 `ipc._track` 登记；裸 `net.socketpair-dgram` 不进表 ⇒ `child-reset` 没东西可关 |
| 自举链 | **-1**（EBADF）| 登记点下沉到 `socketpair` 本体（自举链没有 `ipc` 模块，`_track` 那条路不存在）|

自举侧更严：对「父侧端点漏进子进程」是真的堵住了；代价是与 Go 的行为不再逐字相同。
要写跨侧可移植的程序，两边都得走 `ipc.pair()`（自举链侧当前没有这个模块 ⇒ 事实上
只在 Go 侧可移植）。

**`send` / `recv` / `poll` 仍未接**：交接不需要它们，而它们要动 str 缓冲区的可变写
（`net-recv(fd, buf str, n)` 要写 `data` 并回写 `len`），风险面比 `close` 大一个量级。
当前要通信只能用「父侧单端」——即子进程不参与的两端点场景。等有人真要在自举链上
跑通一条链路时再补。

---

## §6.11 续：break / continue 标签跳转（2026-12-12）

**先纠正 §6.11 第 11 条的状态**：那条写「`break` / `continue` 未修」已**过时**。
`src/build/transpiler_inject.go:254-272` 早在 `6789ec8a`（12-10）就补全了
break/continue 的块尾 leave 注入（含 `loopDepth` 基线、嵌套只 leave 内层），
并由 `test-std/src/leave.no` 的 4 个用例护航（实测 11/11 全绿）。
本轮没有再动这块。

**真正剩下的是标签跳转**：HIR 的 `KBreak.S` / `KContinue.S` 从
`BreakStatement.Label`（`c.b.Intern`）一路带上了标签，但 MIR 降糖
（`src/mir/hir2mir.go` 的 `case hir.KBreak` / `KContinue`）**完全忽略 `n.S`**，
永远取 `loopStack` 栈顶 ⇒ `break #1` 在内层发出只跳内层，标签形同虚设，
连带让 §6.11 的 leave 注入按最近层而非标签层补。

**修法**（Go 侧 MIR）：
- `loopCtx` 加 `label int32`（HIR interned string，无标签为 `hir.NoID=0`）；
  8 个压栈点中 6 个用户循环各自传标签（`n.S`；`lowerChanRangeFor` /
  `lowerStrRangeFor` 由 `lowerRangeFor` 传入 `n.S`），2 个内部生成循环
  （`sliceToStr` / `mapFieldsToStr`）保持零值 `NoID`。
- 新增 `findLoopByLabel(label)`：`NoID` 取栈顶（保持无标签语义），
  否则从栈顶向下找最近同名标签；找不到报 `break/continue to undefined
  loop label`（此前是静默跳最近层，等於无视图签）。
- 回归：`tests/loop-label-break.no`（6 断言）—— break/continue 到外层、
  无标签 break 反保护。实测修复前 4 红 2 绿，修复后 6/6 绿。

**两个独立缺口（本轮发现，未修）**：
1. **文本标签不受支持**：`#outer` 在词法层被当成注释吞掉，AST 的
   `ForStatement.label` / `BreakStatement.label` 都是空、`kind: none`；
   只有数字标签 `#1` 真正进 AST。所以 `tests/loop-label-break.no` 只用数字标签。
   要做文本标签得动 lexer 的 `#` 歧义（标签 vs 注释），属独立议题。
2. **selfhost 链不支持带标签 break/continue**：`compiler/src/h2m.no:9281/9286/9304-9308`
   明确把 `kind != 'none'` 计 unsupported，只覆盖最内层无标签循环。
   Go 侧修好后不回灌自举链——这不是回归，是既有能力边界；要在自举链上跑
   带标签跳转需改 Nolang 写的 h2m 降糖器（见本文件前面 SHS 受限子集清单）。
