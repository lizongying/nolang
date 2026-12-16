---
sidebar_position: 2
---

# 安裝與使用

## 安裝

### 安裝 CLI

一鍵安裝（macOS / Linux / Windows Git Bash），會自動下載最新的 `no` 到 `$HOME/.local/bin`：

```bash
curl -fsSL https://lizongying.github.io/nolang/install.sh | sh
```

默認安裝內置 LLVM 的版本（不必另裝 LLVM / opt / llc）。想要體積較小的純 Go 版時，搭配 `no build -cc zig` 並用 `NO_FLAVOR=plain`：

```bash
curl -fsSL https://lizongying.github.io/nolang/install.sh | NO_FLAVOR=plain sh
```

需要固定版本或自訂目錄時（環境變數要傳給 `sh`，所以先存檔再執行）：

```bash
curl -fsSL https://lizongying.github.io/nolang/install.sh -o install.sh
NO_VERSION=0.4.28 NO_INSTALL_DIR="$HOME/bin" sh install.sh
```

也可從 [GitHub Releases](https://github.com/lizongying/nolang/releases/latest) 手動下載對應平台的可執行文件。

### 安裝 VS Code 插件

從 [VS Code Marketplace](https://marketplace.visualstudio.com/items?itemName=lizongying.vscode-nolang) 安裝 Nolang 擴展，提供語法高亮、LSP 診斷、跳轉定義、自動補全等支持。

## CLI 命令

| 命令                                                         | 說明                    |
| ------------------------------------------------------------ | ----------------------- |
| `no version`                                                 | 打印版本信息            |
| `no init`                                                    | 定義工作區（生成 workspace.noml，不含 package.noml） |
| `no new <name>`                                              | 在工作區內新建包（子目錄 + package.noml，並註冊到 workspace.noml） |
| `no fmt [-w] [-d] <file\|dir>`                               | 格式化源代碼（含導入去重/排序，自動移除無別名 std 模組導入）；`.noml` 配置檔走保留佈局的排版規範（縮進/空白/空行，註釋與鍵序不動） |
| `no build [-o <file>] [-cc <s>] [-target <s>] [-opt[=N]] [<file\|dir>]` | 構建（輸出 executable） |
| `no run [-cc <s>] [-target <s>] [<package\|dir\|file>]`        | 構建並執行（包名/目錄/文件） |
| `no test [-cc <s>] [-target <s>] [<file>]`                   | 執行測試                |
| `no add <tool>[:<version>]@<host>/<owner>/<repo>`            | 添加依賴（預編 AST 模組）|
| `no remove <pkg>`                                            | 移除依賴                |
| `no update <pkg>`                                            | 更新依賴                |
| `no update-all`                                              | 更新所有依賴            |
| `no list`                                                    | 列出依賴                |
| `no sync`                                                    | 同步依賴                |
| `no install [-u] [<tool>[:<version>]@<host>/<owner>/<repo>]`  | 安裝 binary             |
| `no uninstall <name>`                                        | 移除 binary             |
| `no pack [-o <file>] [<dir\|file.no>]`                       | 打包 AST（`<tool>-ast.zip`）|
| `no pub [-o <file>]`                                         | 同 `no pack`（registry 上傳未實現）|
| `no cache <stat\|clear>`                                     | 檢視 / 清空 AST 快取（正常情況下不需要清）|

## 快速開始

Nolang 采用**單倉（項目）多包**架構：倉庫根目錄是工作區（只有 `workspace.noml`），每個包是一個子目錄（有自己的 `package.noml`）。`no init` 與 `no new` 是兩件獨立的事：

- `no init` —— 在當前目錄定義工作區（只生成 `workspace.noml`）。
- `no new <name>` —— 在當前工作區下新建一個包（生成子目錄 `./<name>/` 及其 `package.noml`），並把該包註冊進 `workspace.noml`。

### 初始化工作區並新建包

```bash
# 1) 在倉庫根目錄定義工作區
no init

# 2) 在工作區內新建包（會自動註冊到 workspace.noml）
no new foo

# 3) 進入包目錄
cd foo

# 直接運行（自動構建並執行 main.no）
no run
```

可在工作區內反覆使用 `no new` 添加更多包：

```bash
no new bar
no new baz
```

此時 `workspace.noml` 形如：

```noml
{
  foo: '/foo'
  bar: '/bar'
  baz: '/baz'
}
```

> **路徑格式**：`workspace.noml` 中的映射值使用 `/` 前綴表示工作區相對路徑（如 `/foo` → `workspaceRoot/foo`）。也支援 `./`、`../` 相對跳轉和作業系統絕對路徑（如 `/home/user/code/fork`），允許指向工作區外部目錄。

`no build` 在根目錄無參數運行時，會並行構建工作區內所有包。

### 只初始化工作區（不創建包）

```bash
# 在當前目錄定義工作區
no init
```

`no init` 只生成 `workspace.noml`（初始為空 `{}`），**不會生成 `package.noml` 或 `main.no`**。若 `workspace.noml` 已存在則不會被覆蓋。包需要通過 `no new <name>` 創建。

### 構建與運行

```bash
# 構建（默認尋找 main.no）
no build                    # 構建當前目錄
no build main.no            # 構建指定文件
no build -o output          # 指定輸出路徑
no build -cc zig            # 使用 Zig 編譯器
no build -target x86_64-linux-gnu  # 交叉編譯（指定目標平台）

# 運行（構建 + 執行）
no run                      # 構建並執行當前目錄的 main.no
no run foo                  # 運行工作區中名為 foo 的包（解析 workspace.noml）
no run ./foo                # 運行 ./foo 目錄的 main.no
no run main.no              # 運行指定 .no 文件
no run -cc zig
no run -target aarch64-macos-gnu
```

> `no build -v` 會在輸出路徑旁另外寫出原始 LLVM IR（`<輸出路徑>.ll`）。`no build --shared -o libdemo.dylib main.no` 則會把標記 `#{cabi='symbol'}` 的頂層函數導出為穩定的 C ABI 符號，以 `-shared -fPIC` 鏈成動態庫，並自動生成同名 `.h` 標頭檔；可用 `--header` 覆寫標頭路徑。目前沒有 `-c`（只編譯不鏈接）選項。讓 C / C++ / Rust / Go / Java / Python / C# 呼叫 Nolang 的完整做法見 [從宿主語言調用 Nolang](./lang/host-interop)。

`no run` 的位置參數按以下順序解析：

1. 已存在的 `.no` 文件 → 直接運行該文件
2. 已存在的目錄 → 運行其中的 `main.no`
3. 工作區（最近的 `workspace.noml`）中註冊的包名 → 運行該包的 `main.no`

無參數時，默認運行當前目錄的 `main.no`。若當前目錄是工作區根（含 `workspace.noml` 但沒有 `main.no`），會提示用 `no run <package>` 指定包。

### 交叉編譯目標

`-target` 參數格式為 `<arch>-<os>-<abi>`，支持以下目標：

| 目標三元組           | 說明           |
| -------------------- | -------------- |
| `x86_64-linux-gnu`   | Linux x86_64   |
| `aarch64-linux-gnu`  | Linux ARM64    |
| `x86_64-macos-gnu`   | macOS x86_64   |
| `aarch64-macos-gnu`  | macOS ARM64    |
| `x86_64-windows-gnu` | Windows x86_64 |

**自動檢測當前平台**：`no build`、`no run`、`no test` 在未指定 `-target` 時，會自動檢測當前宿主平台並編譯為本機代碼。日常開發無需手動指定 target：

```bash
no run hello.no          # 本機直接跑
no test                  # 本機跑測試
no build -target aarch64-linux-gnu   # 需要交叉編譯時才顯式指定
```

### 編譯器選擇

`-cc` 參數指定 C 編譯器後端：

- `clang`（預設）— 需要安裝 LLVM
- `zig` — 需要安裝 Zig，適合交叉編譯

### 內建型別佈局（`?T` 內聯閾值）

`?T` 的記憶體佈局**按載荷定型**：每個載荷型別 `T` 各自一個
`%option_<key> = { i8 tag, [K x i64] }`（1 位元組標籤、載荷固定在位元組偏移 8、
`K = roundUp8(sizeof(T))/8`）。載荷放不進閾值就改成堆裝箱、載荷區首字存指標。

`--option-payload-inline-threshold=N` 指定這個閾值，只按**載荷**的位元組計（不含
8 位元組的標籤區，即 `roundUp8(sizeof(T))`）：

```bash
no build --option-payload-inline-threshold=1032 main.no   # 讓更大的載荷內聯
no build --option-payload-inline-threshold=8 main.no      # 最小可配置值
```

| 值 | 效果 |
| --- | --- |
| 預設 **256** | `?i64` 8 B、`?str` 16 B、`?txt`（256 B）內聯；更大的載荷裝箱（整個 option 為 8 + 載荷） |
| 最小 **8** | 一個載荷字；`?str`（16 B）起全部裝箱 |
| < 8 | 夹到 8 |

`package.noml` 的 `compiler.option-payload-inline-threshold` 是可選欄位：不寫就用預設 256。

優先序：命令行 > 環境變量 `NOLANG_OPTION_PAYLOAD_INLINE_THRESHOLD` > `package.noml` 的
`compiler.option-payload-inline-threshold` > 預設值。佈局的唯一來源是 `src/mir/layout.go`，
語義層面（哪些值算 `ok`／`nil`／`err`）**不受影響**，只有記憶體佔用與是否裝箱會變。

### 編譯器內置優化器（MIR opt）

編譯器自帶一個作用在 **MIR 層**（HIR 降級之後、LLVM 代碼生成之前）的優化器。它與後端已有的 LLVM `opt` 是兩件事：前者改寫 MIR，後者改寫已生成的 LLVM IR。

用 `-opt[=N]` 開啟，**預設關閉**：

```bash
no build main.no          # 預設：不啟用（與歷史行為一致）
no build -opt main.no     # 等同 -opt=1
no build -opt=2 main.no   # 常數折疊 + 死碼消除 + 控制流清理
no build -opt=0 main.no   # 顯式關閉
```

| 級別 | 含義 |
| ---- | ---- |
| `0` / `off` / `false` / `no` / `none` | 關閉（預設） |
| `1` / `on` / `true` / `yes` / `-opt` | 常數折疊 + 整數恆等式改寫 + 複製傳播 + 死純量消除 |
| `2` | 級別 1 + 控制流清理（常數分支折疊、不可達塊刪除、空塊跳轉串接、單前驅塊合併）+ 前導裁剪 |

`-opt` 是**全局**開關（與 `-v` 一樣在 `main` 中處理），因此 `build`、`run`、`test` 都支持。

同一開關也可用環境變量 `NOLANG_MIR_OPT` 指定；命令行 flag 只是把它寫進該變量，因此兩者不會出現不一致。查看本次優化做了什麼：

```bash
NOLANG_MIR_OPT=2 NOLANG_MIR_OPT_STATS=1 no build -o out main.no
# [miropt] level=2 funcs=3 folded=5 (arith=2 cmp=3) ident=1 copies=4 dead=6 cfg{condbr=3 unreachable=4(5 insts) threaded=1 merged=5}
# [miropt] prelude: dropped 27 unreferenced helpers
```

| 欄位 | 含義 |
| ---- | ---- |
| `folded`（`arith`/`cmp`） | 折疊成常數的算術／比較指令數 |
| `ident` | 化簡為某個運算元的整數恆等式（`x+0`、`x*1`、`x&x`、`x^0`…） |
| `copies` | 被複製傳播刪除的純量複製 |
| `dead` | 被刪除的死純量指令 |
| `cfg{condbr, unreachable, threaded, merged}` | 常數分支折疊、不可達塊刪除（連帶指令數）、空塊跳轉串接、單前驅塊合併 |
| `prelude: dropped N` | codegen 前導中被證明無人引用的 runtime helper 數量（見下） |

### 前導裁剪（級別 2）

`emitPrelude` 把整個 runtime（`str_*`、`print_*`、`eprint_*`、`vec_*`、`nolang_*`）寫進**每一個**模組，不管程式有沒有用到——一個 `print('hi')` 程式會產生 60 個函式定義，其中只有 8 個從入口可達，**52 個從未被呼叫**。

**這件事 `opt -O2` 做不到**：LLVM 的 GlobalDCE 只刪 `internal` 定義，而前導是以 external linkage 發出的（`no` 模組可以跟 C 連結，連結器可能需要的 helper 不能是 internal）。在該程式上實測，60 個定義中恰好 7 個是 `define internal`，`opt -O2` 恰好只刪掉這 7 個，而且 `.ll` 反而從 61,812 長到 69,874 bytes（+8,062）。

因此級別 2 會在 IR 生成完成後，對**已完成的文本**做一次可達性裁剪，只保留真正被引用到的 helper（連帶遞迴保留它們自己呼叫的）。同一份 `print('hi')`：定義數 60 → **16**，`.ll` 61,812 → **14,548** bytes（**−76.5%**），執行檔 36,616 → 34,648（−5.4%）。裁剪只認真正的引用——**註解裡出現的名字不算**，這是它能刪掉 44 個而不是 33 個的關鍵；而丟掉一個函式時，**它自己那段說明註解也一起丟**（`optTrailingComment`），否則會留下 12,609 bytes 在描述 44 個已經不存在的函式。

刪註解**不會縮小執行檔**——註解在 `opt`/`llc` 解析時就被丟棄，兩者的執行檔都是 34,648 bytes。那 12,609 bytes 是 IR 文本與編譯期解析量的收益。

裁剪的近似一律偏向保留——無法解析出唯一名字的區塊保留、區塊沒有閉合大括號就從該處起停止裁剪、`declare`／global／型別定義永不刪。漏掉一個優化只是多幾個位元組，刪錯一個就是連結錯誤。

**前導能不能整個移除？不能。** 前導區間裡不只有函式，還有**程式自己的字串字面值**（`@.mir.str.N`，就是 `"hi"` 本身）、`%str-long`／`%option`／`%task` 等型別、`@malloc`／`@write`／`@llvm.memcpy` 等外部宣告——這些資料面佔模組約 30%，砍掉連 `llc` 都過不了（`error: use of undefined value '@.mir.str.1'`）。能刪的只有**函式**那一半：把 48 個 `define` 換成同名 `declare` 後，連結器報出的未定義符號恰好是 `print_nl`、`print_str`、`str_free`、`str_from_const` 四個。所以正確的問法是「能不能按需發射」，而不是「能不能移除」。

這筆浪費是一筆**與程式大小無關的固定稅**：前導的程式碼與註解逐模組相同（48 個定義、程式碼 36,043 ＋ 註解 17,516 bytes），語料抽樣 40 檔的保留量是 **0–19 個、中位數 9**。`tests/dup.no`／`tests/q.no`／`tests/u128-types.no` 保留 **0 個**——整段前導對它們全是死的。因此節省比例完全由模組大小決定：一行程式 −76.5%，3.0 MB 的 `test-std/src/pbkdf2.no` 只有 −4.1%。

前導能不能整個移除？不能——區間裡還有程式自己的字串字面值（`@.mir.str.N`）、型別與外部宣告（1,151 bytes），砍掉連 `llc` 都過不了。而且 `codegen.go:75-83` 的 `extraFuncs`／`extraFuncsBody` 本來就是一個按需發射器（option／struct／enum／ptr 的 helper 都走它），前導是唯一沒被轉換的部分；但把它改成按需，能多拿的幾乎全是註解，程式碼面已經沒有東西可拿。

該優化器只折疊 **純量**（`i64`/`u64`/`i16`/`i32`/`char`/`bool`/`f32`/`f64`）。`byte`/`u8`/`i8`、`i128`/`u128`、`option`、切片、結構體等一律跳過：前者在 `emitConst` 中沒有對應分支（會退化成 0），後者的算術走 `option` 溢出包裝路徑，折疊會改變語義。浮點同樣被排除在所有恆等式之外——`x * 0.0` 對 `inf`/`NaN` 不是 0，`x + 0.0` 對 `-0.0` 不是 `x`。

那份對比的核心結論值得在這裡先講：**局部清理（常數折疊、死碼消除、控制流清理）在 `opt -O2` 跑過之後邊際價值幾乎為零**（−0.06%），因為 LLVM 把同一類工作做得更徹底。真正有回報的是 LLVM **因為 linkage 而不能做**的事——也就是上面的前導裁剪。加上前導裁剪（含註解感知裁剪）後，`mir+llvm_O2` → `mir_opt+llvm_O2` 的整體邊際值是 **−19.05% 指令 / −15.83% 文本**；`mir` → `mir+mir_opt` 的文本降幅則由 −14.29% 變成 **−17.75%**（631 檔全語料）。

## JS 後端

JS 後端（`no build --js` / `no run --js`）將 `.no` 原始碼編譯為 JavaScript（型別擦除），
支援 Node.js 與瀏覽器兩種目標、`#{js}` / `#{js-browser}` 平台標註，以及第三方 ESM 導入
（`# npm/<pkg>`）。

JS 相關的完整文檔（命令列參數、內建函數映射、`js/*` 標準庫、瀏覽器 import map 等）
集中在獨立的 [JS 後端](./lang/js-backend) 文檔，本頁不再重複。

## 入口規則

- **main.no** — 程序入口
- **lib.no** — 庫入口，導出函數（詳見[導出文檔](lang/export)）
- **tests/ 目錄下所有 .no 文件** — 包含測試斷言

## 測試

```bash
# 測試tests目錄下所有 .no 文件
no test

# 執行單個測試文件
no test my-test.no

# 使用指定編譯器或目標
no test -cc zig
no test -target x86_64-windows-gnu
```

測試說明：

- 测试文件统一放在 tests/ 目录下
- 每個測試文件獨立構建
- 若任一測試失敗，返回非零退出碼

## AST 快取

`no build` / `no run` / `no test` 會把每個用戶源文件解析出的 AST 落到磁碟
（預設 `~/.cache/nolang/ast`，可用 `$NOLANG_AST_CACHE_DIR` 改路徑），下次內容沒變就直接複用，
省掉 lex + parse。標準庫走的是編譯器內嵌的 blob，不佔這份快取。

**不需要手動清理。** 快取鍵是

```
sha256( ASTVersion ‖ 解析期 salt ‖ 源文件內容 )
```

其中 salt 的一項就是 `checker.StdSigKey` —— 即 `src/hash.noml` 所列全部源文件
（標準庫 + 編譯器自身）的內容簽名。所以編譯器或標準庫的任何改動，都會讓用 `make` 重建出的
`no` 換一把新鍵，舊條目自然 miss、不會被覆用。

| 命令 | 說明 |
| --- | --- |
| `no cache stat` | 顯示快取目錄、條目數、總大小與目前 `ASTVersion` |
| `no cache clear` | 清空全部條目（僅應急：懷疑條目陳舊時） |

環境變量：

| 變量 | 作用 |
| --- | --- |
| `NOLANG_AST_CACHE_OFF=1` | 關閉快取（做編譯器 A/B 對比、排查「修好的錯誤又出現」時可用） |
| `NOLANG_AST_CACHE_DIR` | 自訂快取目錄。**同時**作用於預編 AST 依賴的 `-ast.zip` 快取（該快取預設在 `~/no/cache/ast`，見下文「預編 AST 依賴」） |
| `NOLANG_AST_CACHE_MAX` | 快取條目數上限（預設 4096） |

> 舊條目只是不再被命中，會隨新條目寫入按上限淘汰，因此**不必**刪 `~/.cache/nolang/ast`。
> 注意 `no` 必須用 `make gen` / `make no` 重建：用 `cd src && go build` 自行編譯出來的二進位
> 沒有注入 `StdSigKey`，它會直接報錯退出而不是靜默複用快取。

## 安裝與卸載 Binary

### 安裝

```bash
# 安裝當前目錄的包（本地構建）
no install
no install -u                                   # 強制重構（更新）

# 從 GitHub Release 安裝預編 binary（推薦）：<tool>[:<version>]@<host>/<owner>/<repo>
no install nogit@github.com/lizongying/notools            # 最新版
no install nogit:v0.1.33@github.com/lizongying/notools    # 指定版本
no install nogit@lizongying/notools                       # 省略 host，默認 github.com
no install -u nogit@github.com/lizongying/notools         # 強制重新下載
```

遠端安裝抓的是**預編二進位**，不是源碼：資產名為 `<tool>-<os>-<arch>-<version>`（Windows 帶
`.exe`），其中 `<os>-<arch>` 取自 `no` 自身運行的平台（如 `darwin-arm64`、
`linux-amd64`），`<version>` 是完整 release tag（含前導 `v`，如 `v0.4.35`）；例如
`no-darwin-amd64-v0.4.35`。因此不需要本地 LLVM 工具鏈，被安裝的工具也不必是 Nolang 寫的。
版本省略時查 `releases/latest`；設 `$GITHUB_TOKEN`（或 `$GH_TOKEN`）可避免 GitHub
API 限流。

安裝流程：

1. 遠端：解析 spec → 定位 release 資產 → 下載；本地：使用當前目錄構建
2. 將 binary 寫入 `~/no/bin/`
3. 在 `/usr/local/bin/` 建立軟鏈接

### 卸載

```bash
no uninstall pkg-name
```

卸載會移除 `/usr/local/bin/` 中的軟鏈接和 `~/no/bin/` 中的 binary。

## 項目配置

### noml 配置格式

Nolang 的所有配置檔（`package.noml`、`workspace.noml`、`.workspace.noml`、`nolang.lock.noml`、`sum.noml`）採用自研的 **noml**（Nolang Markup Language）格式，取代過去的 JSONC。語法規則與 Nolang 語言本身對齊：

| 規則 | 說明 |
| --- | --- |
| 頂層物件 | 是一個物件：`{` 與 `}` 各独占一行，成員一行一個，**無逗號分隔**（換行即分隔） |
| 鍵 | 默認裸識別符，規則同 Nolang 變數名：小寫字母/數字/中劃線（中間）/下劃線開頭，不能以數字開頭（如 `link-libs`、`anonymous-fn-type`、`dev-dependencies`）；不滿足規則的鍵（路徑、URL、`@scope/pkg`）寫成單引號字串鍵 |
| 字串值 | 單引號，`\` 轉義：`\' \\ \n \t` |
| 布林 | `true` / `false`（全小寫，同 Nolang bool 字面量） |
| 數字 | 裸字面量（保留給鎖檔等） |
| 陣列 | `[`、元素、`,`、`]` 均可跨行；元素用**逗號**分隔，**支援尾隨逗號**；空陣列寫 `[]` |
| 註解 | `;` 到行尾（字串內除外） |
| 縮排 | 無意義（僅影響可讀性，不做格式化保證） |

`dependencies` / `dev-dependencies` 是**字串陣列**，元素形如 `'鍵:版本'`（版本可省略，默認 `*`），例如：

```noml
{
  dependencies: [
    '/example/test2',                          ; 本地包，默認任意版本
    'github.com/lizongying/nolang/test1:v0.1.0', ; 線上包，指定版本,
  ]
}
```

項目根目錄下的 `package.noml` 文件描述項目信息：

```noml
{
  name: 'my-project'
  description: 'A new Nolang project'
  category: ''
  keywords: []
  author: ''
  email: ''
  organization: ''
  repository: ''
  homepage: ''
  license: 'MIT'
  dependencies: []
  compiler: {
    version: 'v0.1.0'
  }
}
```

`package.noml` 頂層必須包含**全部必寫欄位**（上例即必寫清單；已廢棄的 `workspace` 與可選欄位除外）。缺少必寫欄位或出現未知欄位時，`no` 載入配置會打印 warning；`no fmt -w package.noml` 會自動補上缺少的必寫欄位並移除未知欄位，其餘鍵序、註解與 `#{...}` 標註保持原樣。補全時的預設值：字串 `''`、布林 `false`、陣列 `[]`、物件 `{}`、數字 `0`。

`dev-dependencies`、`publish`、`mirrors`、`output` 與 `ignore` 都是可識別但不強制的頂層欄位：省略時走內建預設，`no fmt` 不會補空值或預設值行。`publish: false` 讓 nohub 收錄時跳過該包（預設 `true`）。`compiler` 區塊只有 `version` 必寫；其餘子欄位同理可選。

`output` 一律以 workspace 根目錄為基準：省略時等於目前套件目錄下的 `dist`（例如 `tests/package.noml` → `'/tests/dist'`，根套件 → `'/dist'`）；顯式寫 `output: '/tests/dist'` 也從 workspace 根解析，不必再寫 `'./dist'`。

`ignore` 也是可識別但不強制的欄位，可在上例中任意位置加入：

```noml
ignore: ['*_skip.no', 'gen_skip', 'dist/']
```

模式一律相對套件根目錄，支援精確檔名、`*` glob、相對路徑與目錄前綴／目錄 glob；命中的檔案或整棵目錄會在工作區構建（`no build`）與 `no test` 的目錄掃描中被跳過。明確指定的單一 `.no` 檔不受 `ignore` 限制。

`main`、`alias`、`version` 已從編譯器移除：入口檔固定為 `main.no`，路徑一律相對套件根目錄，套件版本不再由 `package.noml` 提供。這三個鍵現在屬於未知欄位，`no fmt` 會移除它們。

`compiler.lang` 把本專案的消息語言固定下來（`'zh-tw'`、`'ja'` 等，寫法同 `--lang`）：它優先於系統 locale，
但低於 `--lang` 與 `NOLANG_LANG`；不寫則跟隨系統。

### 依賴管理

```bash
# 添加依賴：<tool>[:<version>]@<host>/<owner>/<repo>
# 版本號可省略（取最新 release）；寫入 package.noml 的鍵是 <tool>@<host>/<owner>/<repo>
no add nogit@github.com/lizongying/notools
no add nogit:v0.1.33@github.com/lizongying/notools

# 移除依賴
no remove pkg-name

# 更新依賴
no update pkg-name

# 更新所有依賴
no update-all

# 列出依賴
no list

# 同步依賴（下載並生成鎖文件）
no sync
```

### 預編 AST 依賴

`no add <tool>@<host>/<owner>/<repo>` 這類依賴**只有 AST、沒有源碼**：編譯時從 release 抓
`<tool>-ast.zip`（zip 內每個模組一個 `<modulePath>.gob`，值是 gob 編碼的 AST），
解碼後直接注入編譯管線。用法：

```nolang
# nogit                         包別名；模組以 nogit.<module> 取用
# nogit/remote                  直接引入模組 remote（也可用 nogit.remote）
# nogit/remote.fn               同上，只取 fn
# nogit.fn                      nogit 只是包名，在包內按 fn 定位定義它的模組
# <host>/<owner>/<repo>/nogit/remote   以完整倉庫路徑指向模組
```

一個 zip = 一個**包**，包內可含多**模組**；**沒有入口模組**。`# nogit` 只建立包別名，
不導入 `main`、也不是一次導入全部裸名；包內模組以 `nogit.<module>` 取用
（如 `nogit.remote.greet(...)`）。`no fmt` 會清掉正文未使用的 `# nogit` / `# nogit/remote`。
`no pack <包目錄>` 會遞迴打包目錄下所有 `.no`（模組路徑 = 相對包根、去掉 `.no`），
`# nogit/deep/util` 這類深層路徑同樣可用；呼叫一律用路徑最後一段的模組短名
（`# nogit` + `nogit.util.greet(...)`，或 `# nogit/deep/util` + `util.greet(...)`），
因為 HIR 的點號解析只識別 `<module>.<symbol>` 兩段。版本必須是具體值
（`no sync` / 編譯時遇到 `""` 或 `"*"` 會報錯）。

zip 條目與本機快取都**按模組路徑排好目錄**：`main.gob`、`remote.gob`、
`deep/util.gob` 在解壓後仍是同名相對路徑。zip 下載後不保存 zip 本身，而是解壓成：

```text
~/no/cache/ast/<host>/<owner>/<repo>/<tool>/<version>/
├── main.gob
├── src/
│   └── remote.gob
├── package.noml        # 可選
└── .mmast-cache-meta   # ASTVersion / ZipVer / 原始 zip SHA256
```

可用 `$NOLANG_AST_CACHE_DIR` 覆寫根目錄。`main.gob` 保留，但它只是「模組路徑為
`main` 的普通模組」，不是入口模組；包別名 `# nogit` 不會自動導入它。

#### 工作區本機覆寫

AST 依賴也可被 `workspace.noml` / `.workspace.noml` 指向本機原始碼，方便聯調：

```noml
; workspace.noml
{
  nogit: '../notools/nogit'
}
```

```noml
; package.noml
dependencies: ['nogit:v0.1.40@github.com/lizongying/notools']
```

查找順序：先按 `@` 前的工具名 `nogit`，再按完整依賴鍵
`nogit@github.com/lizongying/notools`；兩者都不命中時退化到 `ast.zip`。
刻意**不按 repo 短名 `notools` 查找**，避免與普通原始碼包的映射串味。
映射目錄存在時，編譯器把目錄內 `.no` 按相同模組路徑規則解析並註冊，
`no sync` 也不會再預取該依賴的 `ast.zip`；映射目錄不存在／不是目錄時靜默退化。
映射鏈循環、或目錄存在但原始碼解析失敗／零模組則是硬錯誤，不退化，避免混合來源構建。
即使被本機覆寫，版本仍需保留具體值：本機目錄消失後要退化到 `<tool>-ast.zip` 下載。

產出資產用 `no pack`（只需 lexer + parser，不需要 LLVM 工具鏈，適合 CI）：

```bash
no pack -o nogit-ast.zip nogit.no      # 單個源文件（模組名 = 檔名）
no pack -o nogit-ast.zip ./nogit       # 一個包目錄（含全部模組）
```

### 依賴類型與版本號規則

`package.noml` 中的依賴分為**本地包**和**線上包**兩類。編譯器會根據以下規則自動判定依賴類型，並在本地包未使用 `"*"` 版本時發出警告。

#### 判定規則

```
依賴鍵 → 查找 workspace.noml（短名稱或完整鍵匹配）
  ├─ 找到 → 本地包（應使用 "*"）
  └─ 未找到 → 檢查路徑前綴（/ 開頭）
      ├─ 是 → 本地包（應使用 "*"）
      └─ 否 → 線上包（使用版本號，不警告）
```

1. **查找 `workspace.noml`**：先以依賴鍵作為短名稱或完整鍵在 `workspace.noml` 中查找。找到即為本地包。
2. **檢查路徑前綴**：未在 `workspace.noml` 中找到時，若依賴鍵以 `/`（工作區相對路徑）開頭，亦為本地包。
3. **其餘為線上包**：不滿足上述條件的依賴鍵視為線上包，應指定版本號。

> **工作區邊界約束**：`package.noml` 中的本地路徑只能以 `/` 開頭（工作區相對），禁止 `./`、`../` 和作業系統絕對路徑。唯一允許突破工作區邊界的入口是 `workspace.noml` / `.workspace.noml` 映射。詳見 [工作區邊界約束](#工作區邊界約束)。

#### 本地包的多種引用形式

本地包支持以下三種引用方式，版本號均應使用 `"*"`：

```noml
dependencies: [
  ; 1. 短名稱：workspace.noml 中註冊的鍵
  'test2',
  ; 2. 工作區相對路徑：以 / 開頭，相對工作區根目錄
  '/example/test2',
  ; 3. 完整 URL：若 workspace.noml 中有對應映射則為本地包
  'github.com/lizongying/nolang/test2',,
]
```

> **注意**：
> - 第 3 種形式是否為本地包取決於 `workspace.noml` 中是否存在對應映射。若 `workspace.noml` 中將 `github.com/lizongying/nolang/test2` 映射到本地路徑，則該依賴為本地包（應使用 `"*"`）；否則為線上包（應使用版本號）。
> - `./` 和 `../` 前綴已不再允許在 `package.noml` 中使用。所有本地路徑必須以 `/` 開頭（工作區相對）。

#### 高級用法：線上包轉本地包

`workspace.noml` 不僅可以註冊短名稱，還可以將一個線上包名映射到本地路徑，實現「線上包轉本地包」的開發模式：

```noml
; workspace.noml
{
  test2: '/example/test2'
  'github.com/lizongying/nolang/test2': '/example/test2'
}
```

此時 `package.noml` 中以 `github.com/lizongying/nolang/test2` 引用的依賴會被解析為本地包 `/example/test2`，版本號應使用 `"*"`。這在本地開發線上包時非常方便——只需在 `workspace.noml` 中添加映射，即可將遠端依賴切換為本地源碼進行聯調。

#### 版本號警告

編譯時若檢測到本地包使用了非 `"*"` 的版本號（如 `"v0.1.0"`），會輸出警告提示使用 `"*"`。線上包則不受此限制；預編 AST 依賴（`tool@host/owner/repo`）即使被 `workspace.noml` 映射到本機，也必須保留具體版本，因此不納入這條警告。

#### 遞迴工作區映射（跨包映射鏈）

Nolang 支援**遞迴工作區映射**：被依賴的包可以自帶 `workspace.noml`，內部繼續存在映射規則，形成自然的跨包解析鏈。這是 Nolang 的核心差異化能力——主流 Go/Cargo 的 `replace`/`patch` 僅生效於當前項目，不會傳遞到依賴包內部。

**適用場景：**
- 基礎庫統一內部別名
- 標準化導入路徑
- 多層庫兼容遷移

**工作原理：**

當解析依賴鍵時，編譯器會：
1. 在當前 `workspace.noml` 中查找鍵
2. 若找到映射，檢查目標目錄是否自帶 `workspace.noml`
3. 若有，繼續在同一鍵的基礎上查找，逐層解析
4. 直到沒有更深的映射為止

**範例：**

```
workspace/                  ← 頂層工作區
├── workspace.noml         ← {"testkey": "/pkgA"}
├── pkgA/
│   ├── workspace.noml     ← {"testkey": "/pkgB"}
│   └── pkgB/
│       ├── workspace.noml ← {"testkey": "/pkgC"}
│       └── pkgC/           ← 最終目標（無 workspace.noml）
```

解析 `testkey` 時：
1. 頂層 `workspace.noml` 映射 → `/pkgA`（工作區相對）
2. `pkgA/workspace.noml` 映射 → `/pkgB`（pkgA 工作區相對）
3. `pkgB/workspace.noml` 映射 → `/pkgC`（pkgB 工作區相對）
4. `pkgC` 無 `workspace.noml` → 最終解析到 `pkgC`

**循環檢測：**

編譯器維護一條解析訪問棧，跟蹤已訪問的工作區根目錄。一旦檢測到循環映射（如 A→B, B→A），立刻報錯並輸出完整鏈路：

```
Error: circular workspace mapping detected: /path/to/A → /path/to/B → /path/to/A
```

> **注意**：此能力僅支援跨包的天然遞迴映射（被依賴包自帶 `workspace.noml`），不支援單文件手動鏈式簡寫。

### 鏡像配置

在 `package.noml` 的 `mirrors` 數組中配置鏡像地址，用於加速遠端包下載：

```noml
mirrors: [
  'https://mirror.example.com/',,
]
```

### 工作區配置 workspace.noml

`workspace.noml` 位於倉庫根目錄，描述一個**單倉多包**工作區，是一個「包名 → 相對路徑」的映射。`no build` 在無參數且存在 `workspace.noml` 時，會並行編譯其中列出的所有包；`no run` 則透過包名（如 `no run foo`）執行工作區中的單個包。

```noml
{
  foo: '/foo'
  bar: '/bar'
}
```

`no init` 負責定義工作區：若 `workspace.noml` 不存在則生成一個空對象 `{}`，**不生成任何 `package.noml`**；已存在時則保持不變，不會被覆蓋。隨後用 `no new <name>` 創建包時，會自動把 `"<name>": "./<name>"` 註冊進 `workspace.noml`。

#### 本機私有配置 .workspace.noml

除公共的 `workspace.noml` 外，Nolang 還支援本機私有配置檔案 `.workspace.noml`（注意前導 `.`）。該檔案建議加入 `.gitignore`，用於開發者個人的臨時依賴替換。

**加載邏輯：**

1. 先加載公共配置 `workspace.noml`
2. 再加載私有配置 `.workspace.noml`
3. **相同 key**：私有配置覆蓋公共配置
4. **新 key**：相互疊加

```
workspace/
├── workspace.noml       ← 工程共享配置（納入版本管理）
├── .workspace.noml      ← 本機私有配置（建議加入 .gitignore）
├── foo/
└── bar/
```

**使用場景：**

- 團隊統一別名、依賴轉發規則寫在 `workspace.noml` 中，納入版本管理
- 開發者本地調試時需要臨時將某個依賴指向本地 fork，在 `.workspace.noml` 中覆蓋即可
- 避免臨時 fork 映射污染項目公共配置，兼顧大型團隊協作與開發者本地開發靈活性

**範例：**

```noml
; workspace.noml（公共，版本管理）
{
  foo: '/foo'
  bar: '/bar'
}

; .workspace.noml（私有，本地調試）
{
  ; 覆蓋公共配置：foo 指向本地 fork（工作區內）
  foo: '/my-fork-foo'
  ; 新增私有映射：指向工作區外部的 fork（OS 絕對路徑，唯一逃逸出口）
  'github.com/lizongying/nolang/core': '/home/lzy/code/fork/core'
  ; 新增私有映射（工作區內）
  experimental: '/experimental'
}
```

最終生效的映射：`foo` → `/my-fork-foo`（私有覆蓋），`bar` → `/bar`（公共保留），`github.com/lizongying/nolang/core` → `/home/lzy/code/fork/core`（私有新增，逃逸工作區），`experimental` → `/experimental`（私有新增）。

### 工作區邊界約束

Nolang 對路徑引用實施嚴格的工作區邊界控制，確保項目的可移植性和安全性。

#### 規則總覽

| 配置層級 | `/` 工作區相對 | OS 絕對路徑 | `./` `../` 相對跳轉 |
| --- | --- | --- | --- |
| `package.noml` 依賴鍵 | ✅ 允許 | ❌ 禁止 | ❌ 禁止 |
| `workspace.noml` 映射值 | ✅ 允許 | ✅ 允許（逃逸出口） | ✅ 允許（逃逸出口） |
| `.workspace.noml` 映射值 | ✅ 允許 | ✅ 允許（逃逸出口） | ✅ 允許（逃逸出口） |
| 源碼 `#` 導入路徑 | ✅ 允許 | ❌ 禁止 | ❌ 禁止 |

#### 1. package.noml（嚴格受限，禁止逃逸工作區）

`package.noml` 是項目對外發布、CI、多人協作的標準基線配置，提交到代碼倉庫。

```noml
#{fmt-skip}
dependencies: [
  ; ✅ 合法：以 / 開頭，相對於 workspace 根
  '/vendor/test',
  ; ❌ 禁止：作業系統絕對路徑 /home/xxx/...
  ; ❌ 禁止：./ ../ 相對跳轉
]
```
```

**約束：**
- 本地路徑只能寫 `/xxx`，基準 = workspace 根目錄
- 不接受作業系統絕對路徑
- 不支援 `./`、`../`
- 無法直接引用工作倉庫外部任何目錄

**目的：** 如果允許外部路徑，極易出現「本機能編譯，別人編譯失敗」，也存在意外加載外部陌生代碼的安全隱患。

#### 2. workspace.noml + .workspace.noml（唯一逃逸出口）

映射目標支援三種本地路徑：
- `/xxx` → workspace 根內部目錄（和 package.noml 語義一致）
- `./xxx`、`../xxx` → 相對於 workspace 根目錄解析，允許逃逸工作區邊界
- 作業系統絕對路徑 → 允許指向工作區外部（fork、外部組件）

```noml
; .workspace.noml 私有配置，用於本地開發
{
  ; 工作區內部
  foo: '/vendor/foo'
  ; 相對跳轉：指向工作區外部的 fork
  'github.com/lizongying/nolang/core': '../fork/core'
  ; OS 絕對路徑：指向任意外部目錄
  'github.com/lizongying/nolang/utils': '/home/lzy/code/utils'
}
```

**關鍵邏輯：** `package.noml` 沒有能力直接引用外部代碼；用戶想要掛載倉庫外源碼，必須顯式在 workspace 配置映射。相當於給「跨目錄加載」增加一道明確、可見的開關，所有外部依賴集中一處管控。

#### 3. 源碼導入層面配套約束

源碼內不允許直接書寫作業系統絕對路徑導入；所有外部代碼引用，只能通過 workspace 別名或遠端包標識間接引入。`./` 和 `../` 相對跳轉同樣被禁止。

```no
; ✅ 合法：包名路徑（package.noml name 或 workspace.noml 別名）
# mypkg/vendor/utils.helper
; ✅ 合法：目前包內模組（# 後有空格，緊接 /）
# /vendor/utils.helper
; ✅ 合法：遠端包標識
# github.com/lizongying/nolang/core.process
; ✅ 合法：標準庫
# std/fs
```

```no
#{fmt-skip}
; ❌ 禁止：相對跳轉
; # ./utils.helper
; # ../lib/helper.process

; ❌ 禁止：作業系統絕對路徑
; # /home/user/code/core.process
```

#### 數據流鏈路演示

場景：業務項目 workspace 根在 `/code/project`，想要使用外部 `/code/fork/core`

❌ 不能這麼幹（package.noml 禁止）：

```noml
; package.noml
dependencies: [
  '/code/fork/core', ; 非法：無法逃逸工作區,
]
```

✅ 標準做法（通過 workspace 映射突破邊界）：

```noml
; .workspace.noml
{
  'github.com/lizongying/nolang/core': '/code/fork/core'
}
```

```no
; 源碼正常導入
# github.com/lizongying/nolang/core
```

#### 工作區流程

編譯和執行的入口目錄始終是**工作區目錄**（`workspace.noml` 所在目錄）。整體流程如下：

1. 用戶在工作區目錄中執行 `no build` 或 `no run <包名>`
2. 編譯器讀取 `workspace.noml`，按包名查找對應的子目錄路徑
3. 載入該子目錄中的 `package.noml`（即包根目錄），以包根目錄為基準進行構建/運行
4. 所有導入路徑（`use /path/to/module`）**相對於工作區根目錄解析**（見[路徑解析約定](path-resolution.md)），即以 `workspace.noml` 所在目錄為唯一基準，不再依賴導入方所在的包。

```
workspace/               ← 工作區目錄（workspace.noml 所在此處）
├── workspace.noml      ← 包名 → 路徑映射
├── foo/                 ← 包 foo
│   ├── package.noml        ← foo 的包根目錄
│   ├── main.no
│   └── lib.no
└── bar/                 ← 包 bar
    ├── package.noml        ← bar 的包根目錄
    └── main.no
```

> **注意**：導入路徑以**工作區根目錄**（`workspace.noml` 所在目錄）為準，而非包的 `package.noml` 目錄。包子目錄中若存在嵌套的 `package.noml`，`LoadPackage` 會向上搜索找到最近的 `package.noml` 並將其作為包根目錄，但導入解析統一以工作區根為基準。

---

## nohub 收錄與版本自動更新

nohub 是 Nolang 的社群套件索引。倉庫收錄後，`lizongying/nohub` 的 `repos` 分支
`repos/github.com/<owner>.noml` 裡會有一條短名記錄，行尾註釋即目前版本，例如：

```noml
[
  'nolang',
  'norust',; v0.1.2
]
```

### release 後自動提 PR

每個 Nolang 倉庫的 release workflow 在發佈 GitHub Release 之後會調用共享 action
`lizongying/nolang/.github/actions/notify-nohub@main`：

```yaml
      - name: Notify nohub
        uses: lizongying/nolang/.github/actions/notify-nohub@main
        with:
          token: ${{ secrets.NOHUB_DISPATCH }}
```

action 向 nohub 發送 `repository_dispatch`（`event_type: release-published`，payload `{repo, tag, host}`）。
nohub 的 `.github/workflows/release-dispatch.yml` 接收後會驗證 release 真實存在，只改對應行的行尾版本註釋，
建立分支並自動向 `repos` 分支提 PR，之後經 `validate → auto-merge → sync` 合併，且只同步該行對應的倉庫。

- 憑證：倉庫需配置 Actions secret `NOHUB_DISPATCH`（對 `lizongying/nohub` 有 `Contents: write` 的 token）；
  nohub 倉庫本身還需要該 token 帶 `Pull requests: write` 才能建 PR。
- 其他作者：在自己的 nohub fork 上復用同一份 workflow，調用 action 時傳 `target: <author>/nohub`；
  PR 由作者本人跨倉提交到上游 `repos` 分支。
- 手動補跑：在 nohub 的 Actions 頁面運行 `release dispatch (repos)`，輸入 `repo` 與 `tag`。

---

## 應用案例

- [notools](https://github.com/lizongying/notools) — 使用 Nolang 語言實現的 Unix 常用命令行工具集，涵蓋 cat、ls、grep、wc、head、tail 等經典工具，展示了 Nolang 在系統編程領域的實際應用能力。
