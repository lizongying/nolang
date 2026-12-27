---
sidebar_position: 4.6
---

## 原子操作（Atomic）

`std/atomic` 提供順序一致（`seq_cst`）的原子字原語，供 `th` OS 執行緒共享記憶體使用。
所有原語直接落到 LLVM 原子指令（`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`），
不依賴外部 C 執行期庫。

### atomic.word

```no
word {
    a []i64     ; 底層緩衝（生命週期錨點，勿在執行緒間改寫或重新賦值）
    p i64       ; 底層 i64 字的位址（ptrtoint 編碼，僅供原語內部使用）
}
```

`word` 可按值傳給 `th` 過程或被 `th { ... }` 捕獲：`a` 被深拷貝，而 `p` 仍指向同一原子字，
因此所有執行緒共享同一個 64 位儲存單元——不需要 `&x` 取位址語法，也不需要手動 `malloc/free`。

### API

```no
w = atomic.new(0)                 ; 建立單字原子物件（初值 0）
v = atomic.load(w)                ; 順序一致地讀
atomic.store(w, 1)                ; 順序一致地寫
old = atomic.swap(w, 2)           ; 原子交換，回傳舊值
ok = atomic.compare-exchange(w, expected, desired)  ; CAS：相等則寫入並回 true
old = atomic.add(w, 1)            ; 原子加，回傳加前舊值
old = atomic.sub(w, 1)            ; 原子減，回傳減前舊值
old = atomic.and(w, mask)         ; 原子按位與，回傳舊值
old = atomic.or(w, mask)          ; 原子按位或，回傳舊值
old = atomic.xor(w, mask)         ; 原子按位異或，回傳舊值
atomic.fence()                    ; 順序一致記憶體柵欄
```

### 範例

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

> 原子字只提供單字（`i64`）操作。多欄位不變式、跨多個原子字的複合操作需要搭配
> [執行緒同步](sync) 的 `mutex` / `rwlock` / `semaphore`。

### 延伸閱讀

- 語言層 `th` 執行緒約束：[語言語法 · 異步編程](../lang/syntax.md)
- 同步原語：[執行緒同步](sync)
- 端對端測試：`tests/atomic.no`
