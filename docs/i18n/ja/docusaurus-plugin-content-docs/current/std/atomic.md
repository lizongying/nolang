---
sidebar_position: 4.6
---

## アトミック操作（Atomic）

`std/atomic` は `th` OS スレッド間で共有するメモリ向けに、順序一貫（`seq_cst`）の
アトミックワードプリミティブを提供します。すべてのプリミティブは LLVM のアトミック命令
（`load atomic` / `store atomic` / `atomicrmw` / `cmpxchg` / `fence`）へ直接展開され、
外部 C ランタイムライブラリに依存しません。

### atomic.word

```no
word {
    a []i64     ; バッキングバッファ（ライフタイムアンカー；スレッド間で書き換え・再代入しない）
    p i64       ; i64 ワードのアドレス（ptrtoint エンコード、プリミティブ内部用）
}
```

`word` は `th` プロシージャへ値渡しでき、`th { ... }` にもキャプチャできます：`a` は
ディープコピーされますが `p` は同じアトミックワードを指すため、すべてのスレッドが同じ
64 ビット記憶セルを共有します——`&x` のようなアドレス取得構文も、手動の `malloc/free` も
不要です。

### API

```no
w = atomic.new(0)                 ; 単一ワードのアトミックオブジェクトを作成（初期値 0）
v = atomic.load(w)                ; 順序一貫の読み取り
atomic.store(w, 1)                ; 順序一貫の書き込み
old = atomic.swap(w, 2)           ; アトミックスワップ、旧値を返す
ok = atomic.compare-exchange(w, expected, desired)  ; CAS：一致なら書き込み true を返す
old = atomic.add(w, 1)            ; アトミック加算、加算前の旧値を返す
old = atomic.sub(w, 1)            ; アトミック減算、減算前の旧値を返す
old = atomic.and(w, mask)         ; アトミックビット積、旧値を返す
old = atomic.or(w, mask)          ; アトミックビット和、旧値を返す
old = atomic.xor(w, mask)         ; アトミックビット排他、旧値を返す
atomic.fence()                    ; 順序一貫のメモリフェンス
```

### 例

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

> アトミックワードは単一ワード（`i64`）の操作しか提供しません。複数フィールドの不変条件や
> 複数のアトミックワードにまたがる複合操作には、[スレッド同期](sync) の
> `mutex` / `rwlock` / `semaphore` を併用してください。

### 関連情報

- 言語レベルの `th` スレッド制約：[言語構文 · 非同期プログラミング](../lang/syntax.md)
- 同期プリミティブ：[スレッド同期](sync)
- エンドツーエンドテスト：`tests/atomic.no`
