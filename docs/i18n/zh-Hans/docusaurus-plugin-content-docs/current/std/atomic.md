---
sidebar_position: 4.6
---

## 原子操作（Atomic）

`std/atomic` 提供顺序一致（`seq_cst`）的原子字原语，供 `th` OS 线程共享内存使用。
所有原语直接落到 LLVM 原子指令（`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`），
不依赖外部 C 运行库。

### atomic.word

```no
word {
    a []i64     ; 底层缓冲（生命周期锚点，勿在线程间改写或重新赋值）
    p i64       ; 底层 i64 字的地址（ptrtoint 编码，仅供原语内部使用）
}
```

`word` 可按值传给 `th` 过程或被 `th { ... }` 捕获：`a` 被深拷贝，而 `p` 仍指向同一原子字，
因此所有线程共享同一个 64 位存储单元——不需要 `&x` 取地址语法，也不需要手动 `malloc/free`。

### API

```no
w = atomic.new(0)                 ; 建立单字原子对象（初值 0）
v = atomic.load(w)                ; 顺序一致地读
atomic.store(w, 1)                ; 顺序一致地写
old = atomic.swap(w, 2)           ; 原子交换，返回旧值
ok = atomic.compare-exchange(w, expected, desired)  ; CAS：相等则写入并回 true
old = atomic.add(w, 1)            ; 原子加，返回加前旧值
old = atomic.sub(w, 1)            ; 原子减，返回减前旧值
old = atomic.and(w, mask)         ; 原子按位与，返回旧值
old = atomic.or(w, mask)          ; 原子按位或，返回旧值
old = atomic.xor(w, mask)         ; 原子按位异或，返回旧值
atomic.fence()                    ; 顺序一致内存栅栏
```

### 示例

```no
# std/atomic

counter = atomic.new(0)

work = (c atomic.word) {
    1000 * {
        _ = atomic.add(c, 1)
    }
}

awy {
    8 * {
        th work(counter)
    }
}
print(atomic.load(counter))   ; => 8000
```

> 原子字只提供单字（`i64`）操作。多字段不变式、跨多个原子字的复合操作需要搭配
> [线程同步](sync) 的 `mutex` / `rwlock` / `semaphore`。

### 延伸阅读

- 语言层 `th` 线程约束：[语言语法 · 异步编程](../lang/syntax.md)
- 同步原语：[线程同步](sync)
- 端到端测试：`tests/atomic.no`
