# 无染色、无栈、零感知：Nolang 协程与异步 HTTP 实测

> 一份关于 Nolang 协程模型、HTTP/HTTPS 异步化改造与跨语言性能对比的评测。
> 测试时间：2026-12；环境：Apple Silicon macOS；Nolang v0.4.85+；
> Go 1.27.3；Rust 1.98.1 + tokio 1.x。

## 摘要

Nolang 采用**无染色（colorless）、无栈（stackless）**的协程模型：

- 用户不需要写 `async`/`await` 后缀，也不需要区分“同步函数”和“异步函数”；
- 编译器从**显式挂起点**（`async-yield`、等待子任务、通道阻塞）推断协程链，
  自动把上层调用者提升为协程；
- 对调用方而言，一次调用就是一次普通调用——同步写法、同步语义，
  底下是否真的挂起由调度器决定。

我们用标准库的 HTTP/1.1 客户端作为第一个“完全无感”的试验田：
`http.get` 只有一份实现，内部是非阻塞 `send-nb`/`recv-nb` + `async-yield`；
HTTPS 也补齐了非阻塞记录接收。最终结果：

- 普通 HTTP 串行调用相对旧同步实现仅约 **5% 开销**；
- I/O 密集并发（4 worker × 5ms 延迟）相对旧同步实现 **约 4× 加速**；
- HTTPS 响应等待同样协作化，并发加速 **3.46×**（剩余差距来自仍然阻塞的 TLS 握手）；
- 与 Go / Rust(tokio) 的单线程协程对比：Nolang 的让出成本约为 Go 的 1/10、
  tokio 的 1/50；HTTP 并发吞吐三者接近，Nolang 略高。

---

## 1. 背景：Nolang 的并发模型

Nolang 的并发原语只有一组：

```no
awy {
    co worker(ch, 1)
    co worker(ch, 2)
}
```

`co` 只能出现在 `awy { }` 协程组内，只启动过程（无返回值），结果通过通道传回。
编译器把 `co f(...)` 变成“把 `f` 的协程克隆作为任务入队”，组尾统一等待。

关键点是：**用户写的是未染色的函数名 `f`**。是否生成协程版本、调用点是否
spawn+await，全部由编译器根据挂起点决定。这套机制此前已经能完成
“协程组内并发、组尾汇合”，但标准库的 I/O 仍是阻塞实现，协程在真正等待时
无法让出——这也是本次改造的起点。

---

## 2. 设计：只在挂起点上做文章

### 2.1 从“名字后缀”到“挂起点推断”

早期实现里，异步版本靠命名约定区分（例如 `get-async`），编译器也只对带
`-async` 后缀的函数做协程变换。这带来两个问题：

1. 用户必须理解并维护两套 API；
2. 名字是“染色”的另一种形式，违背了无色模型。

现在改为：

- **基色**：函数体里直接调用 `async-yield()` 的函数，视为“会挂起”；
- **传递**：沿调用图传递——`get` 调 `_http-recv-all`（直接挂起），`get` 本身
  也就视为会挂起；
- **协程克隆**：只有从 `co` 可达的挂起子树才会真正克隆成 `-async` 状态机，
  未使用的异步函数不产生额外成本。

### 2.2 双向染色 + 全局调用点改写

协程链需要两个方向同时成立：

- **向下**：会挂起的被调函数必须有自己的协程克隆，调用者才能 `await` 它；
- **向上**：任何调用“会挂起函数”的函数也要变成协程，否则它无法在等待时让出。

最终，编译器会对**所有函数体与顶层语句**做一次调用点改写：
凡是调用“会挂起函数”的位置，都指向其 `-async` 克隆。裸 `-async` 调用在
MIR 里降级为 `OpRun + Await`：

- 在协程中 → 真正的 park 点，兄弟任务继续运行；
- 在普通同步语境 → 立即 await，驱动任务到完成。

这就是“同步写法、异步内核”的实现方式。

```no
; 用户只写这一套
resp = http.get('https://example.com/')
resp: {
    ok -> print(it.status-code)
    -> print('failed')
}
```

顶层写法不需要 `co`、不需要通道、不需要知道 `get` 内部是否挂起。

### 2.3 一个必须修掉的编译器缺陷

改造过程中发现：协程帧在 state 0 的零初始化会**覆盖 spawn 端刚写入的入参**，
导致 `str`/`vec` 参数在协程入口变成空值。最小复现：

```no
f-async = (s str) (n i64) {
    n = s.len-bytes()
}
```

修复前对任意非空字符串都返回 0。修复方式：输入参数由 spawn 端播种，协程帧
不再对输入参数做零初始化。这是“用户无感”路线上的关键一步——没有它，
任何带字符串参数的异步函数都不可用。

---

## 3. HTTP/HTTPS 的异步内核

### 3.1 单套 API，非阻塞收发

`src/std/net/http.no` 现在只保留一套函数：

`get` / `post` / `put` / `delete` / `patch` / `do` / `do-req` /
`get-auth` / `post-auth` / `download` / `upload-put` / `download-to-file` / `ping`

内部使用：

- 写：`net.send-nb`，短写自动推进偏移，would-block 时退回一次阻塞写；
- 读：`net.recv-nb`，没有数据时调用 `async-yield()` 让出事件循环；
- TLS：`tls.conn.recv-nb`，见下。

### 3.2 TLS 记录分片

TLS 单条记录的明文上限是 2^14（16384 字节）。旧实现把整段数据塞进一条记录，
超过上限就会产生非法记录，对端直接断线——这是大文件 HTTPS 下载/上传失败的
根因。现在 `conn.send` 与 `server-conn.send` 都按 16384 分片、逐条加密并推进
序列号。

### 3.3 TLS 非阻塞接收

HTTPS 的等待发生在 TLS 记录层。新增 `tls.conn.recv-nb`：

- 用 `net-recv-nb` 读取，无数据立即返回 0；
- 未凑齐的记录字节保存在连接对象里（`conn.rx`），跨 park/resume 不丢；
- 凑齐一帧后解密、推进 `ap-read-seq`，TLS 1.3 的 CCS / NewSessionTicket
  自动跳过；
- HTTP 的 TLS 分支改为 `recv-nb` + `async-yield()`。

结果：HTTPS 的响应等待阶段不再卡住事件循环。握手仍然阻塞（每连接一次），
这是后续要处理的最后一个大块。

---

## 4. 基准测试

### 4.1 方法与环境

- Apple Silicon macOS，单机本地回环；
- 单线程调度：Go `GOMAXPROCS=1`，tokio `current_thread`，Nolang 单线程事件循环；
- 每项跑 5 轮取中位数；HTTP 服务器每请求 `sleep 5ms`，消除“服务端太快”造成的失真；
- 旧实现（baseline）取自异步化改造前的同步版本，同一份 bench 源码、同一个服务器。

### 4.2 普通 HTTP：改造前 vs 改造后

| 场景 | 旧同步实现 | 新协程实现 | 对比 |
|---|---:|---:|---:|
| 串行 2000 请求 | 125 ms（≈16.0k req/s） | 132 ms（≈15.2k req/s） | 约慢 5% |
| 并发 4×150，无延迟 | 52 ms | 38 ms | 快 27% |
| 并发 4×150，5ms 延迟 | 4361 ms | 1096 ms | **快 3.98×** |

串行的 5% 是任务调度与 park 检查的成本；并发时这部分成本被等待重叠完全吃掉，
并接近线性加速。

### 4.3 HTTPS：改造前 vs 改造后

| 场景 | 旧同步实现 | 新协程实现（无池） | 新协程 + keep-alive 池 |
|---|---:|---:|---:|
| 串行 200 请求（5ms 延迟） | 1768 ms | 1765 ms | — |
| 并发 4×150（5ms 延迟） | 5356 ms | 1546 ms（3.46×） | **≈990 ms（5.4×）** |

HTTPS 串行没有额外开销。只做非阻塞收发的版本（无池）已经到 3.46×，剩余差距
来自**每请求一次仍然阻塞的 TLS 握手**。加上 keep-alive 连接池后，握手只发生在
每个 worker 的第一条请求上，稳态请求复用同一条 TLS 连接，并发吞吐立刻回到
理论区间（600 请求的理论下限约 750ms，实测 ≈990ms）。

连接池还会在复用前用零超时 `poll` 探测空闲连接：对端已关闭或残留数据时丢弃
旧连接并重建，避免 keep-alive 逾时后的首个请求失败。

另一种彻底做法是把握手本身改成协程状态机（记录级挂起点 + 协程方法 ABI）；
当前先用连接池把握手从稳态路径上移除，收益更大、风险更低。

### 4.4 跨语言：Go / Rust(tokio) / Nolang

测试项：

1. **让出成本**：50 任务 × 2000 次让出 = 100,000 次。
   分别使用 `runtime.Gosched()`、`tokio::task::yield_now()`、`async-yield()`。
2. **HTTP 并发**：4 worker × 150 GET，服务器 5ms 延迟。

| 语言 | 10 万次让出 | 每次让出 |
|---|---:|---:|
| **Nolang** | **542 µs** | **≈5.4 ns** |
| Go | 5570 µs | ≈55.7 ns |
| Rust (tokio) | 26932 µs | ≈269 ns |

| 语言 | 600 次 HTTP 并发 | 吞吐 |
|---|---:|---:|
| **Nolang** | **966 ms** | ≈621 req/s |
| Rust (tokio) | 1024 ms | ≈586 req/s |
| Go | 1043 ms | ≈575 req/s |

理论下限是 `150 × 5ms = 750ms`（4 个 worker 完全重叠），三者都已接近；
剩余差异主要是 HTTP 客户端本身的实现开销。

2026-12-25 复测（load ≈3.7，含 M3/多结果/取消/推断根）：让出 Nolang 557µs、
Go 5817µs、tokio 28364µs；600 次明文 HTTP Nolang 1056ms、Go 1150ms、
tokio 1187ms。

### 4.7 HTTPS fresh-connection 三语言（2026-12-25）

每请求完整 TCP+TLS 握手（服务器 `CLOSE=1`），4×150，5ms 延迟，单线程：

| 语言 | 中位数 |
|---|---:|
| Go crypto/tls | **1193 ms** |
| Rust tokio-rustls | 1232 ms |
| Nolang 原生 TLS | **1327 ms** |

Nolang 从 3606ms 优化到 **1327ms**：移除握手轮询的 50µs 睡眠（主因）；
GHASH 改为每记录建一次 4-bit 表、块内查表；X25519 域乘的中间 scratch
改为栈数组。与 Go/Rust 差距缩到 ~10%。更强的一步（域元素全部用定长数组、
彻底去掉每步分配）需要重写 x25519 API，暂未做。keep-alive ≈0.97s。
复现：`bench/coroutine/run_https_compare.sh`。

### 4.5 fresh-connection（每次新建 TLS 连接）

服务器对每个响应加 `Connection: close`，客户端每次请求都重新 TCP+TLS 握手
（`bench/coroutine/run_https_fresh.sh`）。

| 场景 | 实测 | 对照 |
|---|---:|---:|
| 4 worker × 150 GET @5ms，每次 fresh | **3.68 s** | 串行估算 5.04 s（0.42s/50） |
| 4 worker × 5 GET @200ms 握手延迟 | **1.09 s** | 理论 1.025 s（5×200ms+25ms） |

200ms 握手延迟下仍只有 5 个串行槽位，说明 1.3 握手确实在 `hs-read-nb`
的 would-block 处挂起并被 4 个 worker 重叠；@5ms 场景的余量主要来自单线程
握手 CPU（X25519/SHA-256），不是 I/O 串行。

### 4.6 分析

- **让出成本**：Nolang 是状态机 + 直接入队，没有栈切换，也没有 tokio 的
  Waker/动态分配路径，因此最低；Go 居中；tokio 最贵。
- **I/O 并发**：三者都能把 4 份 5ms 等待重叠，吞吐接近；这说明协程模型的差异
  主要体现在调度开销，而不是 I/O 等待本身。
- **语义提醒**：Go 是有栈 goroutine，`Gosched` 只是调度器让出；tokio 是
  Future/Waker；Nolang 是显式挂起点驱动的无栈状态机。三者最接近但不完全同构，
  数据应理解为“同等单线程协作调度下的量级对比”。

---

## 5. 正确性与回归

改造后执行的验证：

- `test-std/src/tls.no`：230 项全过；
- 本机 TLS 服务器 40KB（跨多笔记录）同步/异步请求通过；
- 本机 1MiB HTTPS 响应完整取回；
- `https://example.com/` 同步写法与协程写法均返回 200；
- 协程相关测试：`async`、`async-more`、`coro-basic/loop/yield/nested`、
  `go-async`、`module-async`、`coro-param` 全过；
- **编译器的完整 Go 测试套件**全过；
- `no vet src/std`：0 error / 0 warning。

---

## 6. 限制与后续工作

1. **TLS 握手已协程化（M3, 2026-12-25）**：1.3 交握读走 `conn.hs-read-nb`
   （`.rx` 分帧 + `async-yield`，1.2 保留阻塞回退）；fresh 连接可被 4 个
   worker 重叠（200ms 握手延迟下 1.09s）。剩余瓶颈是单线程握手 CPU，
   若要进一步提速需并行/缓存，而不是调度改造。
2. **join-set 单组上限 1024 个 handle**（2026-12-25 由 256 扩容），超出直接
   abort；超大扇出仍需分批。
3. **大规模崩溃未再复现**：200 任务 × 1000 次让出、连续多轮通过；若复现仍需
   帧/任务生命周期审计。
4. **无 `co` 也能自动异步**：染色根从顶层语句的直接被调出发（整程序推断）；
   进程边界（`process-fork`/`child-reset`/`exit`/`pr`）是不可克隆屏障，
   含这些原语的函数永不被改成任务（避免把调度器 fork 进子进程）。
5. **取消/超时是协作式的**：std HTTP/TLS 收包循环检查 `async.cancelled()`；
   spawn 出的子任务继承父任务 deadline（`__set-timeout` 取较早者）。
   `cancelled()` 在无 deadline 时不读时钟，收包热路径无额外 syscall。
6. Go/tokio 的对比口径已尽量对齐单线程主动让出，但仍非完全同构（有栈 vs 无栈、
   Waker vs 直接入队）。本机同时有其它编译/基准进程时，HTTPS 数字会有
   10–50% 抖动，比较请在同一空闲时段重跑。

---

## 7. 复现

```bash
# 跨语言：Go / Rust(tokio) / Nolang，默认 5 轮
python3 bench/coroutine/run.py 5

# HTTPS keep-alive 池（4×150，5ms 延迟）
bench/coroutine/run_https_keepalive.sh

# HTTPS fresh-connection（每次新握手）+ 200ms 握手延迟重叠检查
bench/coroutine/run_https_fresh.sh
```

第 4.2 / 4.3 节的“旧同步实现”数据用同一份 bench 源码对异步化前的
commit（`61723c83`）重新构建后测得，两组二进制共用同一个本机服务器。

相关源码与结果文件：

- `bench/coroutine/`：Go / Rust / Nolang 三份实现、服务器、运行脚本；
- `bench/coroutine/BENCHMARK-coroutine.md`：原始数据表；
- `src/std/net/http.no`、`src/std/net/tls.no`：异步 HTTP/HTTPS 实现；
- `src/hir/async_group.go`：挂起点推断与调用点改写。

---

## 8. 结论

这次改造验证了一件关键的事：**无染色、无栈协程可以做到“用户随便用，几乎无损失”**。

- 同步写法保留，用户无需理解协程；
- 编译器按挂起点推断并提升调用链，协程版本自动生成；
- 串行开销约 5%，I/O 并发接近线性加速；
- 让出成本显著低于 Go 与 tokio，HTTP/HTTPS 的实际并发表现与主流运行时同档。

剩下的工作集中在 TLS 握手协作化、协程大规模稳定性与 join-set 扩容。
这三项完成后，“只保留异步函数、上层自动异步、用户无感”的目标就完整了。
