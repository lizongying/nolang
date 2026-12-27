---
sidebar_position: 4.5
---

## 執行緒同步（Sync）

`std/sync` 提供跨 `th` OS 執行緒共享記憶體的同步原語：互斥鎖（`mutex`）、條件變數（`cond`）、
讀寫鎖（`rwlock`）、計數信號量（`semaphore`）與一次性初始化門閂（`once`）。

所有狀態都保存在堆上的 `atomic.word`（見 [原子操作](atomic)），結構體本身只攜帶
`[]i64` 錨點與 `i64` 位址；跨 `th` 傳參或 `th { ... }` 捕獲時按值深拷貝結構體，
但位址不變，因此所有執行緒命中同一份同步狀態。

> **不可跨 `pr` 子行程使用**：`fork` 之後子行程只剩當前執行緒，鎖狀態不一致。
>
> **不要在 `co` 協程裡爭搶這些鎖**：`co` 是單執行緒協作調度，等待方空轉會卡死調度器；
> 協程間協作請用 `chan[T]`。

### 快速範例

```no
# std/sync
# std/atomic

m = sync.new-mutex()
counter = atomic.new(0)

bump = (m sync.mutex, c atomic.word, n i64) {
    i <- [0..n): {
        m.lock()
        v = atomic.load(c)
        nv = v + 1: {
            ok -> it

            -> v
        }
        atomic.store(c, nv)
        m.unlock()
    }
}

awy {
    8 * {
        th bump(m, counter, 1000)
    }
}
print(atomic.load(counter))   ; => 8000
```

### mutex — 互斥鎖

非重入互斥鎖，同一時刻至多一個執行緒持有；不檢查所有權，由持鎖者本人解鎖。

```no
m = sync.new-mutex()
ok = m.try-lock()    ; 嘗試取得（不等待）；true=成功，false=已被佔用
m.lock()             ; 阻塞直到取得
m.unlock()           ; 釋放
```

`lock` 先只讀探測狀態再 CAS（test-and-test-and-set），失敗時短暫忙等後指數休眠退避。

### cond — 條件變數

與 `mutex` 配合使用（Mesa 語義：謂詞必須由呼叫方在迴圈中重新檢查）。

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; 釋放 m 並等待喚醒；返回前重新取得 m
}
; 消費 ready ...
m.unlock()

c.signal()           ; 喚醒一個最早等待者
c.broadcast()        ; 喚醒全部當前等待者
```

- `cond.wait(m)` 先領取等待票號，再釋放 `m`、等待票號被放行，最後重新取得 `m` 返回。
- `cond.signal()` 只放行最早未放行的票號（只喚醒一個等待者）；`cond.broadcast()` 放行全部
  已領取的票號。
- `signal` / `broadcast` 應在持有同一把 `mutex` 時呼叫，以免與 `wait` 的領票競爭。

### rwlock — 讀寫鎖

多個讀者可同時持有讀鎖；寫鎖獨占。寫者優先：有寫者等待時新讀者排隊，避免寫者餓死。
狀態字低 61 位為讀者計數，位 61 = 有寫者等待，位 62 = 寫者持有。

```no
rw = sync.new-rwlock()
rw.read-lock()          ; 取得讀鎖（阻塞直到成功）
rw.try-read-lock()      ; 嘗試取得讀鎖，不等待（回 bool）
rw.read-unlock()        ; 釋放讀鎖
rw.write-lock()         ; 取得寫鎖（阻塞直到所有讀者釋放）
rw.try-write-lock()     ; 嘗試取得寫鎖，不等待（回 bool）
rw.write-unlock()       ; 釋放寫鎖
```

### semaphore — 計數信號量

維護可用許可數：`acquire` 取得一個許可（無許可時阻塞），`release` 歸還一個許可。
用於限制同時訪問某資源的執行緒數（並發上限）。

```no
sem = sync.new-semaphore(2)   ; 初始 2 個許可（負值按 0 處理）
sem.acquire()                 ; 取得許可（阻塞直到成功）
ok = sem.try-acquire()        ; 嘗試取得，不等待；true=取得
sem.release()                 ; 歸還許可並喚醒等待者
n = sem.count()               ; 目前可用許可數
```

### once — 一次性初始化門閂

多執行緒並發呼叫 `do` 時，初始化回呼恰好執行一次；其餘呼叫者阻塞到初始化完成後才返回。
回呼型別為具名函式型別 `once-cb = ()`（無參、無返回值），傳普通函式名。

```no
# std/sync
# std/atomic

READY = atomic.new(0)
INIT-RUNS = atomic.new(0)

init = () {
    _ = atomic.add(INIT-RUNS, 1)
    ; 初始化工作 ...
    atomic.store(READY, 1)
}

o = sync.new-once()
ran = o.do(init)        ; 首次呼叫執行 init 並回 true；之後回 false 且不執行
done = o.is-done()      ; true=初始化已完成
```

- 狀態字：`0` 未執行、`1` 執行中、`2` 已完成；CAS `0 → 1` 的執行緒執行回呼，
  其餘等待 `== 2`。
- 回呼 `f` 內不得遞迴呼叫同一個 `once` 的 `do`（會自鎖等待自己）。

### 延伸閱讀

- 語言層語法與 `th` 執行緒約束：[語言語法 · 異步編程](../lang/syntax.md)
- 底層原子原語：[原子操作](atomic)
- 端對端測試：`tests/sync.no`、`test-std/src/sync.no`
