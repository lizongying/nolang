# noui 下一步

> 状态：**代码与流程均已完成**（截至阶段 88：审查报告全部条目收尾；全量套件
> 143/143，含新增的字体比例回归断言）。「尚未做」为空，已知边界见
> `ARCHITECTURE-NOTES.md` §5.81 / §5.82。
>
> 最近更新：阶段88 收尾审查剩余项——字体重开改按当前字号缩放（不再是硬编码
> 16pt）、输入焦点跟随事件源窗口、删除会抽干事件队列的死代码
> `noui_gpu_should_quit`；架构笔记同步到 §5.82。
> 进度明细见 `README.md` 的「验收记录」、`ARCHITECTURE-NOTES.md`；验证入口是
> `scripts/run-noui-tests.sh`（无头全量，dummy 驱动 + 帧闸，CI 同路）。

## 现在能做什么

noui 是一个可运行的声明式 UI 装配层：组件树（`src/components*.no`）→ Scene
指令池（`src/cmp-scene.no`）→ SDL3 绘制（软件渲染器或 SDL_GPU），窗口 / 输入 /
文本 / 图片 / 多窗口齐备。阶段 81 补齐了审查 P2 的平台能力缺口；阶段 82 打通
GPU 纹理管线；阶段 83 统一鼠标 / 手指 / 压感笔的主指针语义；阶段 84 补上拖放
会话与放置区（`F-DROP` + `dva-drop-*`）；阶段 85 把字体候选清单产品化（C 侧持有
清单 + 内置默认 + DPI 重开）；工程化收尾补上「阶段 × 组件双向索引」
（`README.md` 开头「目录索引」、`ARCHITECTURE.md` §0）；阶段 86 完成一次全量
审查修复（runner 扫 `FAILED`、坐标 ABI、关窗纹理顺序、字体失败路径、滚动容器
双重绘制、多窗口稀疏槽位、事件面加固等）；阶段 87 接入 CI。
架构决策详见 `ARCHITECTURE.md` §5.1–§5.2 与 `ARCHITECTURE-NOTES.md`
（原 §5.3–§5.80，编号保留）。

## 已做完（近期）

- [x] **阶段87：启用 CI 的 `noui-test` job**：移除 `if: false`，`runs-on:
  macos-latest`（arm64 与 shim 默认 `/opt/homebrew` 前缀一致）；新增
  「Verify toolchain paths」步骤先确认 clang / SDL3 / SDL3_ttf 头文件存在；
  YAML 用 Ruby 解析校验无残留 `if`。本地等价复验：`JOBS=4` 下 143/143、
  0 超时（9:59），因此 job 显式设 `timeout-minutes: 20`。
- [x] **阶段88：剩余审查项收尾**：`*_font_reopen` 以 `g_font_pts` 为基准缩放
  （旧版硬编码 16pt），`dva-run` 按 `app-event-window()` 对齐输入焦点与窗口尺寸，
  删除从未接线却会抽干事件队列的 `noui_gpu_should_quit`；`app-font-list.no`
  增加 20pt × scale2 = 40pt 回归断言。全量 143/143。
- [x] **阶段86：代码审查修复**：3 个 Explore 子代理 + 主线程复核后的批量修复，
  含测试判定（分支内 `exit(1)` 被吞 → runner 加扫 `FAILED`）、四形参 f64→double
  ABI、关窗 UAF、字体先开后关 + GPU 文字缓存失效、C-SCROLL 双重绘制、多窗口
  稀疏槽位（`_noui-window-alive/first-alive/max-id`）、注入事件路由、`ev_pack`
  无符号打包、拖放门控与载荷排空。全量 143/143 真绿。

## 尚未做

无。原第 2 条平台边界（Linux / Windows 未验证、GPU 仅 Metal 实测、内置字体
仅 macOS 路径）已显式记入 `ARCHITECTURE-NOTES.md` §5.81——属已知边界而非待办。

## 约定

- 新增平台能力：先加 shim C 函数 + `src/app.no` 的 FFI 包装 + 解码函数，
  再补 `tests/*.no`（纯逻辑优先，避免依赖真窗口），最后过全量套件。
- 全量基线：`cd noui && ./scripts/run-noui-tests.sh`，必须 100% 通过；
  CI job 同名同路（`.github/workflows/test.yml` 的 `noui-test`）。
