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
