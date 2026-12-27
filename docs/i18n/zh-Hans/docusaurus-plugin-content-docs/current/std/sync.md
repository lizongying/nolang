---
sidebar_position: 4.5
---

## 线程同步（Sync）

`std/sync` 提供跨 `th` OS 线程共享内存的同步原语：互斥锁（`mutex`）、条件变量（`cond`）、
读写锁（`rwlock`）、计数信号量（`semaphore`）与一次性初始化门闩（`once`）。

所有状态都保存在堆上的 `atomic.word`（见 [原子操作](atomic)），结构体本身只携带
`[]i64` 锚点与 `i64` 地址；跨 `th` 传参或 `th { ... }` 捕获时按值深拷贝结构体，
但地址不变，因此所有线程命中同一份同步状态。

> **不可跨 `pr` 子进程使用**：`fork` 之后子进程只剩当前线程，锁状态不一致。
>
> **不要在 `co` 协程里争抢这些锁**：`co` 是单线程协作调度，等待方空转会卡死调度器；
> 协程间协作请用 `chan[T]`。

### 快速示例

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

### mutex — 互斥锁

非重入互斥锁，同一时刻至多一个线程持有；不检查所有权，由持锁者本人解锁。

```no
m = sync.new-mutex()
ok = m.try-lock()    ; 尝试取得（不等待）；true=成功，false=已被占用
m.lock()             ; 阻塞直到取得
m.unlock()           ; 释放
```

`lock` 先只读探测状态再 CAS（test-and-test-and-set），失败时短暂忙等后指数休眠退避。

### cond — 条件变量

与 `mutex` 配合使用（Mesa 语义：谓词必须由调用方在循环中重新检查）。

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; 释放 m 并等待唤醒；返回前重新取得 m
}
; 消费 ready ...
m.unlock()

c.signal()           ; 唤醒一个最早等待者
c.broadcast()        ; 唤醒全部当前等待者
```

- `cond.wait(m)` 先领取等待票号，再释放 `m`、等待票号被放行，最后重新取得 `m` 返回。
- `cond.signal()` 只放行最早未放行的票号（只唤醒一个等待者）；`cond.broadcast()` 放行全部
  已领取的票号。
- `signal` / `broadcast` 应在持有同一把 `mutex` 时调用，以免与 `wait` 的领票竞争。

### rwlock — 读写锁

多个读者可同时持有读锁；写锁独占。写者优先：有写者等待时新读者排队，避免写者饿死。
状态字低 61 位为读者计数，位 61 = 有写者等待，位 62 = 写者持有。

```no
rw = sync.new-rwlock()
rw.read-lock()          ; 取得读锁（阻塞直到成功）
rw.try-read-lock()      ; 尝试取得读锁，不等待（回 bool）
rw.read-unlock()        ; 释放读锁
rw.write-lock()         ; 取得写锁（阻塞直到所有读者释放）
rw.try-write-lock()     ; 尝试取得写锁，不等待（回 bool）
rw.write-unlock()       ; 释放写锁
```

### semaphore — 计数信号量

维护可用许可数：`acquire` 取得一个许可（无许可时阻塞），`release` 归还一个许可。
用于限制同时访问某资源的线程数（并发上限）。

```no
sem = sync.new-semaphore(2)   ; 初始 2 个许可（负值按 0 处理）
sem.acquire()                 ; 取得许可（阻塞直到成功）
ok = sem.try-acquire()        ; 尝试取得，不等待；true=取得
sem.release()                 ; 归还许可并唤醒等待者
n = sem.count()               ; 当前可用许可数
```

### once — 一次性初始化门闩

多线程并发调用 `do` 时，初始化回调恰好执行一次；其余调用者阻塞到初始化完成后才返回。
回调类型为具名函数类型 `once-cb = ()`（无参、无返回值），传普通函数名。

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
ran = o.do(init)        ; 首次调用执行 init 并回 true；之后回 false 且不执行
done = o.is-done()      ; true=初始化已完成
```

- 状态字：`0` 未执行、`1` 执行中、`2` 已完成；CAS `0 → 1` 的线程执行回调，
  其余等待 `== 2`。
- 回调 `f` 内不得递归调用同一个 `once` 的 `do`（会自锁等待自己）。

### 延伸阅读

- 语言层语法与 `th` 线程约束：[语言语法 · 异步编程](../lang/syntax.md)
- 底层原子原语：[原子操作](atomic)
- 端到端测试：`tests/sync.no`、`test-std/src/sync.no`
