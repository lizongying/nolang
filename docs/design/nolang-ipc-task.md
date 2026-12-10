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
   awy task-group.wait-all(__acpids0)            ; 组尾：waitpid 全部 + 汇总（义务 ③）

awy {
    pr { ipc.send(EP, 'hi') }
}
⇒  __ac1() 的提升形参就是块里引用的父侧局部（与 `co { }` 同一套 `closureCaptures`）
```

`pr` 不产生任何**用户可见的值** —— 没有句柄、没有句柄类型。`__acpid0` 只在 HIR 内部存在。

`co` 的降糖完全不变（`run` + 组尾 `awy <handle>`）。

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
端点当**移动**语义用：交出去之后不该再碰。编译器在 D 阶段负责让父侧变量失效；手写代码
（包括 `tests/pr-basic.no`）要自己记住这一点。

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
| 子进程崩 | 组尾拿到非 0 退出码；`eprint` 一行，**不让档变红**（§7） |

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
3. ~~子进程崩了，组尾怎么报~~ ✅ 已定：`eprint` 一行 + 组尾不失败（`wait-all` 只返回
   最坏退出码，降糖丢弃它）。要断言退出码就自己调 `task-group.wait-all`。
4. ~~`co` 是否改用 ipc~~ —— 不改：进程内数据流用 `chan`，跨进程字节用 `ipc`。
5. ~~`recv` 超时可选性~~ —— 必须传。
6. ~~删的节奏~~ —— 先加后删（§9）。
7. **`ipc.all` 要不要**？它只是 N 次 `send`。留着的理由是「失败怎么算」有个统一说法。
8. **`pr` 在 Windows / wasip1**：编译报错（`eacposix01`）还是运行期报错？推荐前者。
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
| E | 退场：std 11 档、checker、build codegen、27 档、自举编译器 509 处 | `no test test-std/src` 回到 0 红；`make gen no` 通过 |
| F | 文档：`nolang-actor.md` 归档，本文转正典 | — |

A / A2 不碰任何现有代码（纯新增 + 一个内建），今天就能开始。B 起开始碰 std 的进程
原语，C 起才开始动 parser 与 `ASTVersion`。
