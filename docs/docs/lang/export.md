---
sidebar_position: 5
---

# 導出

Nolang 使用 `@` 關鍵字在包的根目錄 `lib.no` 文件中聲明導出項，外部包通過 `#` 導入時只能訪問這些已導出的符號。

> **注意**：`@` 只負責 Nolang 包之間的符號導出，不會產生 C ABI 符號。要讓 C / C++ / Rust / Go / Java / Python / C# 呼叫 Nolang，請改用 `#{cabi='symbol'}` 註解搭配 `no build --shared`，見 [從宿主語言調用 Nolang](./host-interop)。

## 語法

```no
@ path[.func]
[alias]
```

- `path` — 模塊路徑（**必須以包名開頭**，如 `test/src/assert`；不帶 `.no` 副檔名）
- `func` — 可選。要導出的函數/常量/枚舉名；省略時表示導出整個模塊
- `alias` — 可選別名，外部導入時使用的名稱；可含多段（如 `test/assert`）

## 規則

- **路徑必須以包名開頭**；無空格緊貼的 `@/local/path` 這類地址已禁止（`#` 導入同規則）。
- **空格緊貼形式表示當前包**：`@ /mod`（`@` 後**有空格**且緊接 `/`）導出當前 package 內的
  `mod.no`，路徑以含 `lib.no` 的 `package.noml` 目錄為基準；它既不是 `@ mod/mod`，
  也不是無空格的 `@/mod`（被 CLI 拒絕）。同理 `# /mod` 是導入當前包的模組。`no fmt` 會保留有空格形式。
- 導出語句**只能**寫在包根目錄的 `lib.no` 文件中（唯一例外見下節「全域可呼叫別名」）
- 一行一個導出項
- **符號導出** `@ path.func [alias]`：導出模塊中的函數、常量、枚舉等最終符號
- **模組導出** `@ path [alias]`：導出整個模組。別名可省略，默認取 `path` 最後一段；
  所以 `@ test/src/assert` 等價於 `@ test/src/assert assert`。
  別名也可以是多段模組名（`@ test/src/assert test/assert`），外部以 `# test/assert` 導入
- 模組導出只註冊模組名，不註冊 callable alias；不能用它「把一個型別綁到某個模組」——
  型別沒有全域名這一層
- 被導出函數引用的結構體、枚舉等類型會**自動導出**，無需手動聲明
- 如果導出的符號在模塊中不存在，LSP 會提示錯誤

## 範例

```no
; lib.no - 包根目錄導出文件
@ package-name/src/utils.greet a
@ package-name/src/utils.hello b
@ package-name/src/math.pi
@ /src/utils.hello h; 目前包內模組（等價於上一行的 @ package-name/src/utils.hello）
```

```no
; src/utils.no
; 定義被導出的函數
greet = (name str) {
    print('Hello, ' - name)
}

hello = () {
    print('Hi')
}
```

## 全域可呼叫別名

同一行語法寫在 **`std/global.no`**（而不是某個包的 `lib.no`）裡時，含義不同：
它不篩選導出項，而是宣告一個**全域可呼叫的第二名稱**——裸名 `<alias>` 直接就是
`path` 模塊的 `func`，效果與寫全 `<path>.<func>(...)` 完全相同。

```no
; std/global.no —— 兩種寫法，語義相同
@ std/err.new err; 導出式
err = err.new; 賦值式
```

```no
e = err('disk full', code.io); 等同 e = err.new('disk full', code.io)
m = e.msg(); 'disk full'
```

規則：

- 只有 `std/global.no` 具有這個含義；`lib.no` 裡的 `@` 仍然是導出過濾
- 兩種寫法**等價**，編譯器把它們正規化成同一個宣告；同時寫兩個也不會衝突
- 賦值式**只在 `global.no` 有效**。普通程式裡的 `x = mod.fn` 是一個持有函數值的
  變數（可用作間接呼叫），不會被當成全域別名
- 賦值式的右邊必須是裸的 `<模組>.<函數>` 引用：不是呼叫、不是字面量、不是
  欄位讀取、也不是帶型別的綁定。目標不是函數時宣告自動失效（`PI = math.PI`
  這類常量宣告不受影響）
- 別名只在**裸名呼叫**位置生效。限定呼叫不受影響：`io.err(...)` 仍是 `io`
  模塊的 stderr 寫入器，不會被 `err` 別名劫持
- 模塊內呼叫自己同名的函數也不受影響（自模塊豁免）
- 別名的**參數表**取自目標函數；**回傳型別**在呼叫點由目標函數決定
- 別名與內建 option 的 `err` 變體不衝突：在期望型別是 `?T` 的位置
  （`x ?i64` 之後的 `x = err('m')`、`err ->` 匹配臂、回傳 `?T` 的函數），
  `err(...)` 仍然是選項的 err 變體構造器（tag 2）

## 導入已導出的符號

外部包通過 `#` 導入時，只能訪問 `lib.no` 中聲明的導出項：

```no
; 导入別名 a（對應 package-name.utils.greet）
# package-name.utils.greet a
; 或者直接使用函數名
# package-name.utils.greet
```

若 `test/lib.no` 宣告了 `@ test/src/assert`，且 `workspace.noml` 把 `test` 映射到 `/test`，
則同一個模組有兩種等價寫法：

```no
# test/src/assert        ; 工作區套件映射
# test/assert            ; 包內 lib.no 模組別名
ok = assert.is-nil(0, 'msg')
```

### 兩段式導入：`# <包名>.<符號>`

當 `#` 後第一段**恰好是依賴鍵**（`package.noml` 宣告的依賴包名，而非模組路徑），
第二段會被當成該包 `lib.no` 導出表中的**符號名**：編譯器查 `@ path.fn [alias]`
定位真實模組檔，再把符號以裸名合入，內部模組路徑因此不必暴露。

```no
; core/lib.no 宣告 @ /src/pure.pure
# core.pure
print(pure(41))          ; 42

; 若 lib.no 宣告的是 @ /src/pure.pure p（帶別名）
# core.p
print(p(41))             ; 42
```

等價於寫完整模組路徑 `# core/src/pure.pure`，差別只在於不寫出內部路徑。`core` 必須是
已宣告的依賴鍵；別名與真實函數名都可作為第二段符號名。符號在 `lib.no` 中找不到時
報 `1qz0p808`。模組級導出（`@ path [alias]`）仍用完整模組路徑形式
（`# core/src/pure.pure`），兩段式只用於符號導出。

### 刻意未使用的導入：`_` 別名

有些模組必須由入口檔**直接導入**才會生成其頂層綁定（常量 / 全域 / struct 定義）；
只被間接依賴時，跨模組讀取會靜默得到 0，甚至硬編譯失敗（bug #85）。
這類導入在本檔案裡沒有符號被用到，`no vet` 會給出 `unimpuse` hint。
加上 `_` 別名即可明確標記「刻意保留、只為副作用」：導入照常生效，hint 消失，
且模組的前綴仍是原本的 ShortName（`_` **不是**模組別名）。

```no
# glossary/src/nav _    ; 保留導入以生成頂層綁定，不報 unimpuse hint
# glossary/src/drv      ; 本檔確有使用，保持裸導入
code = drv.dispatch()
```

`_` 別名只對**模組導入**（`# path _`）有這個語意。函數導入的 `# path.fn _`
是既有寫法，代表丟棄該函數綁定，兩者不要混淆。

## LSP 支持

- **跳轉定義**：在 `lib.no` 中點擊導出的函數名或別名，跳轉到對應模塊文件中的定義位置
- **自動補全**：輸入 `@` 和路徑時自動提示可選的文件路徑和函數名
- **錯誤提示**：導出的函數在模塊中不存在時顯示錯誤診斷