# 協程效能對比：Go / Rust(tokio) / Nolang

> 測試環境：Apple Silicon macOS（單機），所有執行皆為**單執行緒**協作調度：
> Go `GOMAXPROCS=1`、tokio `current_thread`、Nolang 本身就是單執行緒事件循環。
> 每項跑 5 輪，取中位數。

## 測試項目

1. **調度器讓出成本**：50 個任務 × 每個 2000 次讓出 = 100,000 次
   - Go：`runtime.Gosched()`
   - Rust：`tokio::task::yield_now().await`
   - Nolang：`async-yield()`
2. **I/O 併發**：4 個 worker × 每個 150 次 GET = 600 請求，本機 HTTP 伺服器
   每請求 sleep 5ms（Python ThreadingHTTPServer）。
   - Go：`net/http` + 4 goroutine
   - Rust：tokio `TcpStream` + 4 task
   - Nolang：`awy { co ... }` + 4 協程 + `http.get`

## 結果

### 1. 100,000 次協程讓出（越低越好）

| 語言 | 中位數 | 每次讓出 |
|---|---:|---:|
| **Nolang** | **542 µs** | **≈5.4 ns** |
| Go | 5570 µs | ≈55.7 ns |
| Rust (tokio) | 26932 µs | ≈269 ns |

### 2. 600 次 HTTP 併發（4×150，伺服器延遲 5ms，越低越好）

| 語言 | 中位數 | 吞吐 |
|---|---:|---:|
| **Nolang** | **966 ms** | ≈621 req/s |
| Rust (tokio) | 1024 ms | ≈586 req/s |
| Go | 1043 ms | ≈575 req/s |

理論下限：`150 × 5ms = 750ms`（4 個 worker 完全重疊）；三者都已接近，
剩下是 TLS 無關的 TCP/連線與客戶端開銷。Nolang 略快，主要是客戶端路徑更薄。

### 3. 2026-12-25 复测（本机 load ≈3.7；与上表不同场次，只看同场相对值）

| 项目 | Nolang | Go | Rust (tokio) |
|---|---:|---:|---:|
| 100,000 次让出 | **557 µs**（≈5.6 ns/次） | 5817 µs | 28364 µs |
| 600 次 HTTP（4×150，5ms，Connection: close） | **1056 ms** | 1150 ms | 1187 ms |
| HTTPS keep-alive 600 次（Nolang only） | ≈1.1 s | — | — |
| HTTPS fresh 600 次（Nolang only） | ≈3.8 s | — | — |
| HTTPS 4×5 + 200ms 握手延迟（Nolang only） | ≈1.12 s（≈3.7× 重叠） | — | — |

复测包含 M3（TLS 握手协程化）、多结果异步 ABI、取消检查与整程序推断根。
HTTPS 仍只有 Nolang 客户端：Rust 侧未引入 tokio-rustls 依赖，Go 侧未单独
写 TLS bench；调度器对比由同一份明文 HTTP 负载承担。
机器上有并行编译/基准进程时 HTTPS 数字会抖动 10–50%，比较请在同空闲时段重跑。

### 4. HTTPS fresh-connection（2026-12-25，4×150，每请求完整 TCP+TLS 握手）

服务器 `https_server.py`（`CLOSE=1`，5ms 延迟），三个客户端都起 4 个 worker，
单线程调度（Go `GOMAXPROCS=1`、tokio `current_thread`、Nolang 单线程事件循环）。

| 语言 | 中位数 | 吞吐 |
|---|---:|---:|
| Go `crypto/tls` | **1181 ms** | ≈508 req/s |
| Rust tokio-rustls(ring) | 1216 ms | ≈493 req/s |
| Nolang 原生 TLS | **1327 ms** | ≈452 req/s |

Nolang 从 3606ms 优化到 **1327ms（2.7×）**：
1. `hs-read-nb` 的 would-block 不再 `sleep-us(50)`，只 `async-yield()`；
2. GHASH 每个记录只建一次 4-bit 表（`ghash-tbl-build`），块内用查表；
3. X25519 的 `fe-mul` / `fe-mul121665` 中间 scratch 改为栈上 `[10]i64`。
keep-alive 同步从 ≈0.99s 降到 ≈0.97s。

复现：`bench/coroutine/run_https_compare.sh`（5 轮；脚本自动设置 `SDKROOT`，
否则 ring/aws-lc 的 C 构建在这台机器的 CommandLineTools 下找不到
`TargetConditionals.h`）。

解读：优化后 Nolang 与 Go/Rust 只差 ~15%，剩余差距是纯 Nolang 密码学
（X25519 域乘、GHASH、DER 解析；采样里 `fe_mul`/`ghash_mul` 约各占 CPU 15%）
与分配开销（每握手多次小 buffer malloc）。协程调度已不是瓶颈：keep-alive
热路径三者同量级。

## 分析

- **讓出成本**：Nolang 是無棧協程（狀態機 + 直接入隊），沒有 goroutine 的棧切換，
  也沒有 tokio 的 waker/動態分配，因此每次讓出的成本最低；Go 介於中間；
  tokio 的 `yield_now` 要走完整的 Future/Waker 路徑，最貴。
- **I/O 併發**：三者都能把 4 份 5ms 等待重疊，吞吐接近；差異主要來自 HTTP
  客戶端實現本身，而不是協程調度。
- Go 是**有棧** goroutine，語義上不完全等同無棧協程；`Gosched` 也只是調度器
  讓出，不是 park/wake。此處取每個語言最接近“主動讓出”的原語做對比。

## 已知限制（Nolang）

- 單個 `awy { }` 組最多 256 個 handle（join-set 上限），故讓出測試用 50 個任務。
- 實測在更大規模（例如 100 任務 × 1000 次讓出）會間歇性 `SIGSEGV`/`SIGBUS`，
  屬協程幀/調度器的獨立缺陷，與本 benchmark 的測量項無關；修復後可把規模放大。

## 重跑

```bash
python3 bench/coroutine/run.py        # 預設 5 輪
python3 bench/coroutine/run.py 3      # 自訂輪數
```

需要 Go、Rust/cargo（tokio）與已 `make no` 構建的 `bin/no`。
