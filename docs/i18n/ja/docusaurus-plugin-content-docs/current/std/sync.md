---
sidebar_position: 4.5
---

## スレッド同期（Sync）

`std/sync` は `th` OS スレッド間で共有するメモリ向けの同期プリミティブを提供します：
ミューテックス（`mutex`）、条件変数（`cond`）、読み書きロック（`rwlock`）、
カウンティングセマフォ（`semaphore`）、一度きりの初期化ラッチ（`once`）。

すべての状態はヒープ上の `atomic.word`（[アトミック操作](atomic) 参照）に置かれ、
構造体自体は `[]i64` のライフタイムアンカーと `i64` アドレスだけを持ちます。
`th` への引数渡しや `th { ... }` によるキャプチャでは構造体が値コピーされますが、
アドレスは変わらないため、すべてのスレッドが同じ同期状態にアクセスします。

> **`pr` 子プロセスをまたいで使わないこと**：`fork` 後は呼び出しスレッドしか残らないため、
> ロック状態が不整合になります。
>
> **`co` コルーチン内でこれらのロックを競合させないこと**：`co` は単一スレッドの協調的
> スケジューリングであり、待機側のスピンがスケジューラを詰まらせます。コルーチン間の協調には
> `chan[T]` を使ってください。

### クイック例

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

### mutex — ミューテックス

再入不可のミューテックス。同時に 1 つのスレッドだけが保持できます。所有者の検査は行わず、
保持したスレッド自身が解除します。

```no
m = sync.new-mutex()
ok = m.try-lock()    ; 待機せず取得を試みる；true=取得，false=保持中
m.lock()             ; 取得できるまでブロック
m.unlock()           ; 解放
```

`lock` は読み取り専用で状態を確認してから CAS（test-and-test-and-set）を行い、失敗時は
短いビジーウェイトののち指数的なスリープでバックオフします。

### cond — 条件変数

`mutex` と組み合わせて使います（Mesa 意味論：述語は呼び出し側がループで再確認する）。

```no
c = sync.new-cond()

m.lock()
(ready == false) {
    c.wait(m)        ; m を解放して待機；戻る前に m を再取得
}
; ready を消費 ...
m.unlock()

c.signal()           ; 最も早い待機者を 1 つ起こす
c.broadcast()        ; 現在の待機者をすべて起こす
```

- `cond.wait(m)` はまず待機チケットを取得し、`m` を解放してチケットが解放されるのを待ち、
  最後に `m` を再取得して戻ります。
- `cond.signal()` は最も早い未解放のチケットだけを解放（待機者 1 つだけ起こす）；
  `cond.broadcast()` は取得済みのチケットをすべて解放します。
- `signal` / `broadcast` は同じ `mutex` を保持した状態で呼び出し、`wait` のチケット取得との
  競合を避けてください。

### rwlock — 読み書きロック

複数の読み手が同時に読みロックを保持できます。書きロックは排他です。書き手優先：
書き手が待機すると新しい読み手は並ぶため、書き手が飢えません。状態ワードの下位 61 ビットが
読み手数、ビット 61 = 書き手待機中、ビット 62 = 書き手が保持中です。

```no
rw = sync.new-rwlock()
rw.read-lock()          ; 読みロックを取得（成功までブロック）
rw.try-read-lock()      ; 待機せず読みロックを試みる（bool を返す）
rw.read-unlock()        ; 読みロックを解放
rw.write-lock()         ; 書きロックを取得（全読み手が解放するまでブロック）
rw.try-write-lock()     ; 待機せず書きロックを試みる（bool を返す）
rw.write-unlock()       ; 書きロックを解放
```

### semaphore — カウンティングセマフォ

利用可能な許可数を保持します：`acquire` が許可を 1 つ取得（なければブロック）、
`release` が許可を 1 つ返します。あるリソースに同時アクセスするスレッド数の上限
（並行度制限）に使います。

```no
sem = sync.new-semaphore(2)   ; 初期許可数 2（負値は 0 として扱う）
sem.acquire()                 ; 許可を取得（成功までブロック）
ok = sem.try-acquire()        ; 待機せず取得を試みる；true=取得
sem.release()                 ; 許可を返し待機者を起こす
n = sem.count()               ; 現在の利用可能な許可数
```

### once — 一度きりの初期化ラッチ

複数スレッドが同時に `do` を呼んでも、初期化コールバックはちょうど 1 回だけ実行されます。
他の呼び出し側は初期化が完了するまでブロックしてから戻ります。コールバックの型は
名前付き関数型 `once-cb = ()`（引数なし・戻り値なし）で、通常の関数名を渡します。

```no
# std/sync
# std/atomic

READY = atomic.new(0)
INIT-RUNS = atomic.new(0)

init = () {
    _ = atomic.add(INIT-RUNS, 1)
    ; 初期化処理 ...
    atomic.store(READY, 1)
}

o = sync.new-once()
ran = o.do(init)        ; 初回は init を実行して true；以降は false を返し実行しない
done = o.is-done()      ; true=初期化完了
```

- 状態ワード：`0` 未実行、`1` 実行中、`2` 完了。CAS `0 → 1` に勝ったスレッドが
  コールバックを実行し、残りは `== 2` を待ちます。
- コールバック `f` 内で同じ `once` の `do` を再帰的に呼び出してはいけません
  （自分自身を待ってデッドロックします）。

### 関連情報

- 言語レベルの構文と `th` スレッドの制約：[言語構文 · 非同期プログラミング](../lang/syntax.md)
- 基盤となるアトミックプリミティブ：[アトミック操作](atomic)
- エンドツーエンドテスト：`tests/sync.no`、`test-std/src/sync.no`
