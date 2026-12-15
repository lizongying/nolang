# f32 原生 LLVM float 改造方案

> 状态：层 1~4 + f32 最短十进制渲染已实施并通过验证（2026-12-15，路线 B：原生 LLVM float；混合提升 f64）。
> 路线 B 的精度与显示均已对齐 Rust f32 Display；详见 §7。
> 基线：v0.4.68 + 63c9f8c2（checker guard 下钻）
> 目标：让 Nolang `f32` 算术按 IEEE-754 binary32 舍入，对齐 Rust f32；f32 与 f64 混合运算提升为 f64。

## 1. 现状（为什么 f32 不是真单精度）

类型系统层（`ty/`）**已经完整建模**浮点宽度与提升：
- `ty.Parse("f32").Bits == 32`、`f64 == 64`（`src/ty/parse.go:38-39`）
- `ty.Pool.Promote(f32, f64) → f64`、`Promote(f32, f32) → f32`（`src/ty/promote.go:192-206`）
- `ty.Convert` 有 `ConvFPExt` / `ConvFPTrunc`（`src/ty/promote.go:126-134`）

缺口全在 MIR / codegen 落地：
- MIR `KindFloat` 是单一 kind，`llvmTypeOf` 对**所有**浮点返回 LLVM `double`（`codegen.go:1330`）
- `emitArith` 用 `isFloat := resLT == "double"`（`codegen.go:7557`），没有 float 通道
- option payload 表把所有浮点 spelled `double`（`f32_option_payload_test.go` 钉死）
- std 库据此采用「拓宽→f64 计算→收窄」的软件模拟（`std/number.no:2209-2215`）

实测证据（改造前）：`a f32 = 1.0/3.0` 打印 `0.3333333333333333`（f64 精度），Rust 是 `0.33333334`。

## 2. 目标语义（Rust 对齐）

- `f32 op f32` → 32 位运算，结果 f32（`1.0f32 / 3.0f32 = 0.33333334`）
- `f32 op f64` / `f64 op f32` → 提升为 f64 运算，结果 f64（用户裁定「混合才提升」）
- 赋值/转换边界按 `ty.Convert` 插 `fpext` / `fptrunc`
- `?f32` option payload 用 LLVM `float`
- f64 与整数语义完全不变

## 3. 改动分层（按依赖顺序，每层独立可验证）

### 层 1：LLVM 类型映射（核心开关）
| 位置 | 改动 |
| --- | --- |
| `codegen.go:1330 llvmTypeOf` | `KindFloat`：`Bits==32`/Raw f32 → `"float"`，否则 `"double"` |
| `codegen.go:1838,11458` | raw→llvm 字符串表：f32→float |
| `codegen.go:7185,8142,15891,16359,16668,20587` | 各 switch 的 f32 分支返回 float |
| `mir` size/layout（11220 区） | f32 已是 4，复核一致 |

### 层 2：算术结果类型与 coercion
| 位置 | 改动 |
| --- | --- |
| `hir2mir.go:12211-12247` | KInfix 结果类型：两浮点取宽的（接入 `ty.Promote`），混合 → f64 |
| `codegen.go:7557 emitArith` | `isFloat := resLT=="double" || resLT=="float"`；操作数 coerce 到结果宽度 |
| `codegen.go:1521,1537,8562` | coerceInt 家族：f32↔f64 插 fpext/fptrunc |
| `codegen.go:7902-7912` | 浮点 overflow 检查路径识别 float |

### 层 3：常量、比较、转换、调用边界
| 位置 | 改动 |
| --- | --- |
| `codegen.go:8536,8562` | 浮点比较统一到结果宽度 |
| `codegen.go:8202` | f32 to-str 走 float 打印（复核 std 的 f32.to-str 拓宽路径） |
| `builtin_call.go` | F64ToF32 / F32ToF64 的实际 LLVM 指令（现在已是 fptrunc+fpext，复核宽度） |
| cABI / forward_call | f32 参数/返回的 ABI 宽度 |

### 层 4：option payload 与聚合
| 位置 | 改动 |
| --- | --- |
| `optionPayloadLLVMType` | f32 → `"float"`，更新 `f32_option_payload_test.go` |
| struct 字段 14244 | f32 字段用 float 存储，复核 GEP |

### 层 5：std 与签名表
- std 双套方法（f64./f32.）理论可保留（f32 版拓宽→f64→收窄仍正确），但可渐进简化为原生 float
- `make gen` 重生成 stdsig_gen.go（src/std 若改）
- 全量 std vet/build 基线

### 层 6：norust 工具侧（可选，后续）
- 去掉 `emit.no:103`、`mono.no:114/1758`、`rules.no:108` 的 f32→f64 归一
- 让转译保留 f32 类型；工具 golden/diff 需同步

## 4. 验证门限（每步）

1. **单元**：`go test ./ty ./mir ./checker`（注入 StdSigKey，见下）
2. **语义探针**：f32 四则 + 混合，与 rustc -O 逐字节对比：
   - `1.0f32/3.0f32` → `0.33333334`
   - `16777217.0f32` → `16777216`
   - `0.1f32` → `0.1`（Rust 最短打印；Nolang 可能显示 0.10000000149011612，需对齐 to-str）
   - `f32 + f64` → f64 精度
3. **回归**：f64 / 整数 / str 输出零变化；std vet 0 error、hint 计数不漂移
4. **A/B**：改造前后同二进制对比，除 f32 语义外零差异

## 5. 构建与验证的正确姿势（避坑）

- 直接 `go test` 会因 StdSigKey 为空失败；用注入 key 的临时二进制：
  ```sh
  cd src && KEY=$(GOOS= GOARCH= CGO_ENABLED=0 go run ./checker/genstdsig -key-only 2>/dev/null)
  go build -ldflags="-X github.com/lizongying/nolang/checker.StdSigKey=$KEY" -o /tmp/no_f32 ./cmd/no
  ```
- 不要用 `make no`：会 stamp-traceid 改写并发会话的 checker.go
- ⚠️ key 来自 `hash/MANIFEST.txt`，它列出 `src/**/*.no` **和** `src/**/*.go`。因此改了编译器 `.go` 也要先跑完整
  `go run ./checker/genstdsig`（重算 MANIFEST + blob），再取 `-key-only` 注入；只取 key 会报 blob/key 不一致。

## 6. 风险与回滚

- 浮点改动面广，务必按层提交、每层跑门限；任何一层 std 回归即停
- 编译期可用 build tag / helper 集中开关，避免散落判断
- 回滚点：v0.4.68 tag

## 7. 实施结果与验证（2026-12-15）

### 已落地
- 类型映射：LLVM `float` 只用于 raw `f32`；`f64/float/double` 仍为 `double`。
- 算术：`f32 op f32` 发射 `fadd/fsub/fmul/fdiv/frem float`；`f32 op f64`（任一顺序）在 HIR→MIR 阶段把结果类型提升为 `f64`，由 `fpext` 统一操作数宽度。
- 常量：LLVM 的十六进制 FP 字面量**始终是 64 位 IEEE 模式**，即使类型是 `float`；`float 0x3DCCCCCD` 与 `float 0x1.99999ap-4` 都会被 llvm-as 拒绝，`float 0.1` 也被拒绝。正确写法是「先舍入到 binary32，再用 64 位精度输出其精确十进制展开」，例如 `float 0.10000000149011612`。
- option：`?f32` payload 为 `float`；全局初值把 binary32 位模式零扩展进 `[1 x i64]`；print helper 用 `fpext float→double` 复用现有 `@print_double`。
- 比较：浮点比较统一走 `fcmp double`，混合宽度先 `fpext`，不再出现 `icmp float`。

### 与 Rust（rustc -O）对照
| 探针 | Nolang | Rust |
| --- | --- | --- |
| `1.0f32 / 3.0f32` | `0.33333334` | `0.33333334` |
| `16777217.0f32` | `16777216` | `16777216` |
| `0.1f32` | `0.1` | `0.1` |
| `f32(0.1) + f64(1e-8)` | `0.10000001149011611` | `0.10000001149011611` |
| `-0.0f32` / `inf` / `-inf` / `NaN` | `-0` / `inf` / `-inf` / `NaN` | 同左 |

数值与显示均一致。`f32.to-str`（`src/std/number.no`）改为独立的 binary32 最短往返实现：沿用 f64.to-str 的 bigint 半 ulp 区间搜索，但使用 8 位指数 / 23 位尾数 / bias 127 / e2 下限 -149；有限值一律定点和 Rust Display 一致。由于目前没有 `f32.to-bits`，先从精确拓宽的 f64 位元还原出原 f32 位元。另补两处 HIR→MIR 边界修复：同宽浮点且目标有标注时以目标宽度决定 infix 结果；声明为 `f32` 的变量在初始化式折叠成 f64 时插入 `fptrunc`。零判断必须排在 `d+d==d` 之前，否则 `0+0==0` 会被当成 inf。

### 回归门限
- `go test ./mir ./ty ./checker`（注入最新 StdSigKey）全部通过；新增 5 个 f32 回归测试。
- 新增 `tests/f32-to-str.no`：13 项最短渲染断言全部通过。
- `no vet src/std`：0 error，541 hint；与干净 HEAD 二进制计数逐类别一致。
- `tests/float-more.no` 输出与干净 HEAD **逐字节一致**（该文件既有的 4 条 `nan/inf to-str` FAIL 在 HEAD 上同样存在，非本次引入）。
- 编译 A/B（416 个 `.no`，HEAD vs 改造后，同样注入 `v0.4.68`）：`rc` 与规范化 stderr 签名 **0 差异**；两边各 414 个编译成功、2 个既存失败。
- norust：`test-e2e-p28.no` 18/18、`test-e2e.no` 108/108 通过。
