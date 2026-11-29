# noui — 用 Nolang 重写 GPUI 精神内核

本目录（仓库根 `noui/`）是「用 Nolang 重写 GPUI」的**可运行纵切面**交付物。
2026-11-20 从 `tmp/noui/` 迁入仓库根目录，纳入版本管理。

Nolang 词条库 glossary 也可在 nohub 线上查看：[glossary on nohub](https://lizongying.github.io/nohub/?package=glossary:latest@github.com/lizongying/nolang)

noui 包在 nohub 上的页面：[noui on nohub](https://lizongying.github.io/nohub/?package=noui:latest@github.com/lizongying/nolang)

> 进度与下一步看 [NEXT.md](NEXT.md)；验收明细见文末「验收记录」；架构决策见
> [ARCHITECTURE.md](ARCHITECTURE.md) §5.1–§5.2 与
> [ARCHITECTURE-NOTES.md](ARCHITECTURE-NOTES.md)（原 §5.3–§5.78，编号保留：
> §5.73 阶段79/80、§5.74 阶段81、§5.75 阶段82、§5.76 阶段83、§5.77 阶段84、
> §5.78 阶段85、§5.79 阶段86、§5.80 阶段87、§5.81 平台边界、§5.82 阶段88）。

## 目录索引（阶段 × 组件双向跳转）

逐阶段实现叙事分两处：阶段 9–32 在 [HISTORY.md](HISTORY.md)（原 README
「已交付」正文），阶段 28–88 在文末「验收记录」，且验收记录并非按阶段顺序
追加；本节只做跳转。组件 API 的权威清单在
[src/components-catalog.md](src/components-catalog.md)（86 个 gpui-kit 模块 →
kind / 构造器 / 属性池），渲染分支在 `src/cmp-scene.no`。

### 阶段索引

| 阶段 | 主题 | README | ARCHITECTURE | 代表测试 |
|---|---|---|---|---|
| 1–8 | 内核 / 组件库地基 | 「已交付」「验收记录」 | §5.1–§5.2 | `tests/components-core.no`、`cmp-scene.no` |
| 9–10 | 装配层 + 声明式视图 | HISTORY.md「应用装配层」「声明式视图层」 | §5.3–§5.4 | `app-assemble.no`、`dv.no` |
| 11 | `dva-run` 接管主循环 | HISTORY.md「声明式应用装配层」 | §5.5 | `dva.no` |
| 12 | 主题色板 + 变体 | HISTORY.md「声明式样式的落点」 | §5.6 | `dv-style.no` |
| 13 | 受控输入 + 快捷键 | HISTORY.md「声明式受控输入与快捷键」 | §5.7 | `dva-bind.no` |
| 14 | 列表项 | HISTORY.md「声明式列表项」 | §5.8 | `dva-repeat.no` |
| 15 | 模态弹层 | HISTORY.md「声明式模态弹层」 | §5.9 | `dva-overlay.no` |
| 16 | 锚定浮层 | HISTORY.md「声明式锚定浮层」 | §5.10 | `dva-anchor.no` |
| 17 | hover / 非模态叠加 | HISTORY.md「声明式 hover + 非模态叠加层」 | §5.11 | `dva-hover.no` |
| 18 | 禁用态 | HISTORY.md「声明式禁用态」 | §5.12 | `dva-disabled.no` |
| 19 | 标签页 | HISTORY.md「声明式标签页」 | §5.13 | `dva-tabs.no` |
| 20 | 多选列表 | HISTORY.md「声明式多选列表」 | §5.14 | `dva-sel.no` |
| 21 | 下拉 | HISTORY.md「声明式下拉」 | §5.15 | `dva-select.no` |
| 22 | 通知 | HISTORY.md「声明式通知」 | §5.16 | `dva-toast.no` |
| 23 | 滚动 | HISTORY.md「声明式滚动」 | §5.17 | `dva-scroll.no` |
| 24 | 虚拟列表 | HISTORY.md「声明式虚拟列表」 | §5.18 | `dva-virtual.no` |
| 25 | 过滤列表 | HISTORY.md「声明式过滤列表」 | §5.19 | `dva-filter.no` |
| 26 | 排序 / 分组 | HISTORY.md「声明式排序与分组」 | §5.20 | `dva-order.no` |
| 27 | 表单校验 | HISTORY.md「声明式表单校验」 | §5.21 | `dva-valid.no` |
| 28 | 虚拟表格 | HISTORY.md「声明式虚拟表格」+ 验收记录（阶段28） | §5.22 | `cmp-table.no` |
| 29 | 可拆面板 | HISTORY.md「声明式可拆面板」+ 验收记录（阶段29） | §5.23 | `cmp-dock.no` |
| 30 | 代码编辑器 | HISTORY.md「声明式代码编辑器」+ 验收记录（阶段30） | §5.24 | `cmp-editor.no` |
| 31 | 树 | HISTORY.md「声明式树」+ 验收记录（阶段31） | §5.25 | `cmp-tree.no` |
| 32 | 命令面板 | HISTORY.md「声明式命令面板」+ 验收记录（阶段32） | §5.26 | `cmp-command.no` |
| 33 | 命令式树 | 验收记录（阶段33） | §5.27 | `cmp-tree.no` |
| 34 | 命令式代码编辑器 | 验收记录（阶段34） | §5.28 | `cmp-editor.no` |
| 35 | 命令式虚拟表格 | 验收记录（阶段35） | §5.29 | `cmp-table.no` |
| 36 | 命令式可拆面板 | 验收记录（阶段36） | §5.30 | `cmp-dock.no` |
| 37 | 命令式命令面板 | 验收记录（阶段37） | §5.31 | `cmp-command.no` |
| 38 | 输入框富文本 / 语法高亮 | 验收记录（阶段38） | §5.33 | `cmp-input.no` |
| 39 | 多行文本域 | 验收记录（阶段39） | §5.34 | `cmp-textarea.no` |
| 40 | 输入族补全 | 验收记录（阶段40） | §5.35 | `cmp-number.no` |
| 41 | OTP 验证码 | 验收记录（阶段41） | §5.36 | `cmp-otp.no` |
| 42 | 可输入下拉 | 验收记录（阶段42） | §5.37 | `cmp-combobox.no` |
| 43 | 值域展示 + slider 下限 | 验收记录（阶段43） | §5.38 | `cmp-rating.no` |
| 44 | 提示族 message/alert/notification | 验收记录（阶段44） | §5.39 | `cmp-alert.no` |
| 45 | 会话族 bubble/speech | 验收记录（阶段45） | §5.40 | `cmp-bubble.no` |
| 46 | 元数据族 attachment/clipboard/index-path | 验收记录（阶段46） | §5.41 | `cmp-meta.no` |
| 47 | color-picker / date-picker | 验收记录（阶段47） | §5.42 | `cmp-picker.no` |
| 48 | highlighter / theme | 验收记录（阶段48） | §5.43 | `cmp-code.no` |
| 49 | diff | 「文件清单」（未单列记录） | §5.44 | `cmp-diff.no` |
| 50 | chart / plot | 验收记录（阶段50） | §5.45 | `cmp-chart.no` |
| 51 | native menu | 验收记录（阶段51） | §5.46 | `cmp-menu.no` |
| 52 | window ext | 验收记录（阶段52） | §5.47 | `cmp-window-ext.no` |
| 53 | breadcrumb | 验收记录（阶段53） | §5.48 | `cmp-breadcrumb.no` |
| 54 | skeleton | 验收记录（阶段54） | §5.49 | `cmp-skeleton.no` |
| 55 | description list | 阶段57 记录内 | §5.50 | `cmp-description-list.no` |
| 56 | accordion | 阶段57 记录内 | §5.51 | `cmp-accordion.no` |
| 57 | carousel | 验收记录（阶段57） | §5.52 | `cmp-carousel.no` |
| 58 | collapsible | 验收记录（阶段58） | §5.53 | `cmp-collapsible.no` |
| 59 | group box | 验收记录（阶段59） | §5.54 | `cmp-group-box.no` |
| 60 | history | 验收记录（阶段60） | §5.55 | `cmp-history.no` |
| 61 | inspector | 验收记录（阶段61） | §5.56 | `cmp-inspector.no` |
| 62 | message scroller | 验收记录（阶段62） | §5.57 | `cmp-message-scroller.no` |
| 63 | status bar | 验收记录（阶段63） | §5.58 | `cmp-status-bar.no` |
| 64 | popover | 验收记录（阶段64） | §5.59 | `cmp-popover.no` |
| 65 | questionnaire | 验收记录（阶段65） | §5.60 | `cmp-questionnaire.no` |
| 66 | searchable list | 验收记录（阶段66） | §5.61 | `cmp-searchable-list.no` |
| 67 | title bar | 验收记录（阶段67） | §5.62 | `cmp-title-bar.no` |
| 68 | toolbar | 验收记录（阶段68） | §5.63 | `cmp-toolbar.no` |
| 69 | sidebar | 验收记录（阶段69） | §5.64 | `cmp-sidebar.no` |
| 70 | sheet | 验收记录（阶段70） | §5.65 | `cmp-sheet.no` |
| 71 | text node | 验收记录（阶段71） | §5.66 | `cmp-text-node.no` |
| 72 | sizing | 验收记录（阶段72） | §5.67 | `cmp-sizing.no` |
| 73 | styled | 验收记录（阶段73） | §5.68 | `cmp-styled.no` |
| 74 | shimmer | 验收记录（阶段74） | §5.69 | `cmp-shimmer.no` |
| 75 | window border（目录收官） | 验收记录（阶段75） | §5.70 | `cmp-window-border.no` |
| 76 | resize / 文本输入 / 剪贴板 | 验收记录（阶段76） | §5.71 | `app-resize.no` |
| 77 | 键盘焦点遍历 | 验收记录（阶段77–80） | §5.72 | `dva-focus-tab.no` |
| 78 | 图片 / 精灵 | 同上 | §5.72 | `cmp-sprite.no` |
| 79 | GPU 后端接入 | 同上 | §5.73 | `app-gpu.no` |
| 80 | 多窗口 / CI | 同上 | §5.73 | `app-windows.no` |
| 81 | 事件面 + 绘制原语 | 验收记录（阶段81） | §5.74 | `app-event-decode.no` |
| 82 | GPU 纹理管线 | 验收记录（阶段82） | §5.75 | `app-draw-prims.no` |
| 83 | 触摸 / 压感笔 | 验收记录（阶段83） | §5.76 | `dva-touch.no` |
| 84 | 拖放落点反馈 | 验收记录（阶段84） | §5.77 | `dva-drop.no` |
| 85 | 字体回退产品化 | 验收记录（阶段85） | §5.78 | `app-font-list.no` |
| 86 | 代码审查修复 | 验收记录（阶段86） | §5.79 | `app-event-decode.no` / `dva-touch.no` / `dva-drop.no` |
| 87 | 接入 CI | 验收记录（阶段87） | §5.80 | `.github/workflows/test.yml` |
| 88 | 剩余审查项收尾 | 验收记录（阶段88） | §5.82 | `app-font-list.no` / `dv-app.no` |

### 组件族索引

权威映射（gpui-kit 模块 → kind / 构造器 / 属性池）见
[src/components-catalog.md](src/components-catalog.md)；下面只给族级入口。

| 族 | 代表 kind | 纯逻辑测试 | 窗口 demo |
|---|---|---|---|
| A 基础 / 通用 | LABEL、BADGE、TAG、ICON、KBD、LINK、SEPARATOR、AVATAR、EMPTY、SPINNER、MARKER | `components-core.no` | `main-app.no`、`main-dv.no` |
| B 表单 / 输入 | CHECKBOX、RADIO、SWITCH、INPUT、TEXTAREA、NUMBER-INPUT、OTP-INPUT、SEARCH、SELECT、COMBOBOX、SLIDER、STEPPER、COLOR-PICKER、DATE-PICKER、FORM、QUESTIONNAIRE | `cmp-{input,textarea,number,otp,combobox,picker,questionnaire}.no` + `dva-{input,select,valid}.no` | `main-form.no`、各 `cmp-*` 同名 `main-*.no` |
| C 导航 | TAB、BREADCRUMB、SIDEBAR、MENU、PAGINATION、TOOLBAR、TITLE-BAR、STATUS-BAR、COMMAND、HISTORY | `cmp-{breadcrumb,sidebar,toolbar,title-bar,status-bar,command,history}.no` + `dva-tabs.no` | 对应 `main-*.no` |
| D 覆盖层 / 反馈 | DIALOG、POPOVER、TOOLTIP、HOVER-CARD、NOTIFICATION、ALERT、MESSAGE、MESSAGE-SCROLLER、SHEET、PROGRESS、SKELETON、SHIMMER、BUBBLE、SPEECH、INSPECTOR、WINDOW-BORDER、NATIVE-MENU、ATTACHMENT | `cmp-{popover,sheet,skeleton,shimmer,bubble,meta,alert,message-scroller,window-border,menu,inspector}.no` + `dva-{overlay,anchor,hover,toast}.no` | 对应 `main-*.no` |
| E 数据展示 | TABLE、LIST、VIRTUAL-LIST、TREE、ACCORDION、CAROUSEL、CHART、PLOT、RATING、DESCRIPTION-LIST、GROUP-BOX、COLLAPSIBLE、DIFF、HIGHLIGHTER、CLIPBOARD、SCROLL | `cmp-{table,tree,carousel,chart,rating,diff,code,description-list,group-box,collapsible,accordion}.no` | 对应 `main-*.no` |
| F 布局 / 容器 | RESIZABLE、DOCK、GRID、TEXT、THEME、SIZING、STYLED、ROOT、WINDOW-EXT | `cmp-{dock,styled,sizing,text-node,window-ext}.no` + `dva-dock.no` | 对应 `main-*.no` |
| G 搜索 / 其他 | SEARCHABLE-LIST、INDEX-PATH | `cmp-searchable-list.no`、`cmp-meta.no` | `main-searchable-list.no` |

> 阶段 49（diff）与阶段 55/56（description-list / accordion）没有独立的 README
> 「验收记录」标题，明细分别在「文件清单」与阶段57 记录内；上表已标注。
>
> ARCHITECTURE 列的 §5.xx：§5.1–§5.2 在 `ARCHITECTURE.md`，**§5.3 起位于
> `ARCHITECTURE-NOTES.md`**（编号保留）。

## 已交付

- **两个可运行版本**：
  - `main.no`：原始纵切面（顶层主循环 + 标量全局）
  - `tests/main-layered.no`：**分层内核版**（Entity / Element / Scene 大写全局池 + 函数封装 + Scene 遍历绘制），窗口跑通
- **组件 + 场景 + 窗口端到端**：
  - `tests/main-app.no`：组件树（`src/components.no`）→ `cs-layout` / `cs-paint`（`src/cmp-scene.no`）→ Scene 指令池 → SDL 绘制，窗口跑通
  - 交互：mousemove 命中测试置 hover、点击 `-`/`+` 改计数并联动 progress、勾选 checkbox / switch、ESC 退出
- **应用装配层（阶段9）**：
  - `src/app.no`：窗口 + 组件树 + 场景 + 事件泵的装配底座（`app-init` / `app-frame` / `app-draw-scene` / `app-poll` / `app-hover`）
  - `tests/app-assemble.no`：装配层纯逻辑 29 项断言（尺寸 / 坐标 / 颜色 / 底色 / hover / 布局 / Scene）
  - `tests/main-form.no`：**窗口端到端表单**——输入框键盘输入、下拉展开选中、滑杆拖拽、勾选 / 开关、提交弹窗，全部经 `src/app.no` 装配
- **声明式视图层（阶段10）**：
  - `src/dv.no`：**声明式写法**——`UI = f(state)`。每帧用 `dv-*` 构造器把状态描述成一棵纯数据视图树，
    再 `dv-render` 按 `(key, kind)` 调和进命令式组件池：同 key 同 kind 的组件对象跨帧复用
    （输入框文本 / 焦点不丢），只对变化部分做 props 更新，新增 / 删除 / 重排走最小操作
  - `tests/dv.no`：声明式层纯逻辑 65 项断言（新建 / 复用 / 改稿 / 删除 / 重排 / 嵌套 / 条件 / flags / 动作 / 重复 / 事件回路 / 83 kind 全可构造 / 命名构造器 / 状态归约器）
  - `tests/dv-layout.no`：**声明式布局纯逻辑 41 项断言**（提示同步 / 横向 / gap-pad 覆盖 / 主轴 grow / 交叉轴对齐 / C-GRID 回归 / 真实两栏骨架 / 固定尺寸 / 文本对齐）
  - `tests/main-dv.no`：**窗口端到端声明式 demo**——事件经 `dv-dispatch` 取视图自带动作只改状态，
    视图每帧重建（含 `dv-repeat-items` 列表、两栏布局与组件目录速写），900 帧仅 40 次结构操作
  - 与命令式层的边界：dv **不替代** `components.no` / `cmp-scene.no`，只加一层「视图描述 → 组件池」的映射
- **声明式应用装配层（阶段11）**：
  - `src/dv-app.no`：`dva-run(S, title, max-frames)` 一行接管整个主循环——轮询 / hover /
    命中 / 焦点交接 / 键盘喂输入框 / 按名调三个回调 / 重建视图 / `dv-render` 调和 /
    `cs-layout` / `cs-paint` / 上屏 / 帧数上限收尾。应用只按名提供
    `dv-app-view()` / `dv-app-reduce(S, k)` / `dv-app-click(S, k, act, pay, nw)`
    （语言没有可用的 fn 值，只能按名约定）
  - `tests/dva.no`：装配层纯逻辑 18 项断言（输入类 kind 判定 / 焦点交接 / 键盘喂字 / 计数器）
  - `tests/main-dv.no` 的主循环从 ~70 行命令式降到「状态初值 + `dva-run(...)` + 打印」三行，
    输出逐字节不变（`bye frames=900 ops=40 clicks=0 rows=2`）
- **声明式样式的落点（阶段12）**：
  - `src/cmp-scene.no`：`CS-TH` 九槽主题色板 + `cs-theme` / `cs-theme-set` / `cs-theme-reset`，
    绘制路径所有分支改读主题色（默认值 = 旧常量，**不写主题时渲染逐位不变**）
  - `src/components.no` + `src/dv.no`：`CMP-VAR` 变体池 / `dv-variant` / `dv-var-primary|secondary|ghost|danger`，
    把「主色 / 次要 / 幽灵 / 危险」写成视图数据，绘制时映射到主题语义色
  - `tests/dv-style.no`：主题 / 变体 / 绘制层实际发色的纯逻辑 29 项断言
  - `tests/main-dv.no` 应用了一套偏紫深色主题 + 6 处变体，结构不变（仍是 `ops=40`）
- **声明式受控输入与快捷键（阶段13）**：
  - `src/dv.no`：`DV-BIND` / `DV-BIND-MAX` / `DV-BIND-T` 池 + `dv-bind` / `dv-bind-of` /
    `dv-bind-max-of` / `dv-bound` / `dv-bound-set` / `dv-bind-t-ensure` / `dv-node-count`；
    快捷键 `DV-HOT-*` 池 + `dv-hotkey` / `dv-hot-dispatch`
  - `src/dv-app.no`：`dva-sync-binds(root)` 每帧双向同步（shadow `DVA-BIND-LAST` 分辨
    「谁改了谁」），`dva-run` 键盘分支改成「有焦点喂字 / 无焦点先试快捷键」；签名不变
  - `tests/dva-bind.no`：绑定 / 快捷键 / 双向同步纯逻辑 18 项断言
  - `tests/main-dv.no`：输入框绑到 `DV-BIND-T[0]` 并在页头回显，`r` 键重置（含清文本），
    结构不变（仍是 `ops=40`）
- **声明式列表项（阶段14）**：
  - `src/dv.no`：`dv-repeat-items(parent, key0, n, kind, texts, values, acts, pays)`
    把「文案 / value / 动作 / 载荷」四个平行数组映射成 n 个同 kind 节点
    （短数组补默认，n 超长按长度、负数按 0）；`dv-rows-del(texts, n, i)` 删第 i 项返回新长度；
    动作码加 `DV-A-ITEM`（列表项被点，载荷 = 行号）
  - `tests/dva-repeat.no`：构造 / 钳制 / 事件回路 / 删除差量 / 数组删除纯逻辑 23 项断言
  - `tests/main-dv.no`：三行列表每行挂 `(DV-A-ITEM, 行号)`，点任意一行删掉它，
    结构不变（仍是 `ops=40`）
- **声明式模态弹层（阶段15）**：
  - `src/components.no`：新 flag 位 `F-OVERLAY`（512）；`src/dv.no` 新视图位 `DV-F-OVL`（64）
    与 `dv-overlay(node)` / `dv-on-overlay()`（DV-F-OVL 经 `dv-apply-flags` 落到活节点）
  - `src/cmp-scene.no`：`cs-is-overlay` / `cs-child-flow`（流布局视图，跳过叠加层）；
    `cs-measure` / `cs-layout` 不把叠加层算进流，布局末尾改为在父矩形内居中；
    `cs-paint` 叠加层最后画；`cs-hit` 叠加层先命中且**点不穿**（返回 `-2` 向上传播）
  - `tests/dva-overlay.no`：标记 / 测量 / 居中 / 命中阻隔 / 绘制顺序纯逻辑 17 项断言
  - `tests/main-dv.no`：`dialog` 按钮把 `D-DIALOG` 写 1，视图里随之出现一个居中的模态
    对话框（ok / cancel 写回 0），页头回显 `dlg=`；新增一个按钮后 `ops` 38 → 39
- **声明式锚定浮层（阶段16）**：
  - `src/components.no`：新活池 `CMP-ANCHOR`（锚点 key，-1 = 无）+ `cmp-anchor` /
    `cmp-set-anchor`；`src/dv.no` 新视图池 `DV-ANCHOR` + `dv-anchor-of` /
    `dv-overlay-anchor(node, anchor-key)`（= `dv-overlay` + 记下锚点 key，调和时经
    `dv-apply-props` 落到活节点）
  - `src/cmp-scene.no`：`cs-find-key(k)` 按声明式 key 线性反查活组件句柄；
    `cs-layout` 的叠加层分支改成**锚定优先**：把浮层放在锚点矩形下方（`x` 对齐锚点、
    `y = 锚点底 + CS-GAP`），下方放不下就翻到锚点上方，最后两个轴各夹紧在父矩形内；
    锚点 key 找不到（或没挂锚点）则保持原来的父矩形内居中
  - `tests/dva-anchor.no`：标记 / 调和 / 下方优先 / 贴边翻转 + 夹紧 / 命中阻隔 /
    绘制顺序纯逻辑 18 项断言
  - `tests/main-dv.no`：`popover` 按钮写 `D-POP=1`，视图里出现锚在触发按钮下的菜单
    （`close` 写回 0），页头回显 `pop=`；新增一个按钮后 `ops` 39 → 40
- **声明式 hover + 非模态叠加层（阶段17）**：`dv-hover(node, slot)` 让 hover 也进状态 ——
  装配层每帧按最近一次布局的命中 key 归约（`dva-sync-hover`），视图据此决定是否建 tooltip。
  叠加层因此分两档：**模态**（`dv-on-overlay()`，对话框 / 菜单，点不穿）与
  **非模态**（`dv-on-tip()` = `VIS|EN|PASS|OVL`，tooltip / hover-card / 通知）：
  非模态仍不参与流布局、仍最后画、自身仍可被命中，但没接住点击就继续找下面的兄弟
  （`cs-hit` 不再竖 `-2` 屏障），所以点得穿。落点：
  - `src/components.no`：新位 `F-PASS`（1024）；`src/dv.no`：新视图位 `DV-F-PASS`（128）、
    新池 `DV-HOVER`（视图节点 → 状态槽 + 1）、`dv-hover` / `dv-hover-of` / `dv-pass` /
    `dv-on-tip`，`dv-apply-flags` 覆盖式同步 `F-PASS`
  - `src/dv-app.no`：`dva-sync-hover(S)`（每帧把 hover 写进状态，值没变不写）+
    `DVA-HIT` / `DVA-MOUSE` 缓存；`src/cmp-scene.no`：`cs-hit` 分档处理叠加层
  - `tests/dva-hover.no`：标记 / 调和（含「第二帧降级要清掉 F-PASS」）/ 状态同步 /
    命中穿透 / 绘制顺序 / hover→tooltip 端到端 23 项断言
  - `tests/main-dv.no`：鼠标停在 `dialog` 按钮上时它下面浮出说明文字（`tip=` 回显）；
    没 hover 时那个节点根本不存在，所以结构操作数不变（仍 `ops=40`）
- **声明式禁用态（阶段18）**：禁用就是 flags 少一个 `DV-F-EN` —— `dv-disabled()` = `VIS`
  （保留可见），`dv-enabled()` = `VIS|EN`，`dv-disabled-of(node)` 读回。
  视图每帧读状态重建，所以「行数到上限 → `add row` 禁用」这类派生不需要额外的状态槽；
  与 `dv-cond` 的分工是「不存在」对「在原地但点不动」。绘制层早就消费 `F-DISABLED`
  （按钮 / 开关 / 输入框分支画成灰色），阶段 18 补的是**行为语义**：
  `dv-dispatch` 对禁用节点不出动作、`dv-hot-dispatch` 目标禁用不触发、
  `dva-focus` 不把焦点交给禁用节点；但**命中仍有效** —— hover / tooltip 照常，
  禁用原因往往就要靠 tooltip 解释。落点：`dv-disabled` / `dv-enabled` /
  `dv-disabled-of` + 三处派发闸门 + `tests/dva-disabled.no`（23 项断言，
  含「按状态派生 flags」的视图写法本身）
- **声明式标签页（阶段19）**：`dv-tabs(parent, active, slot, labels, base)` 一次建出
  「`C-TAB` 标题条 + n 个标题 + 内容容器」并返回内容容器。当前页就是状态槽
  （视图每帧读出来当 `active`），点第 i 个标题 = `SET slot = i` —— 复用现有归约，
  主循环里没有一行 key 的 if-else。选中态用 flags（`dv-on-sel`）表达；调和**末尾**
  再把 `active` 同步到 `C-TAB` 自己的 `CMP-VALUE`，因为 `cs-paint-tab` 画高亮读的是
  `tab-active(h)`。页面内容按 `active` 条件挂进返回的容器 —— 切页 = 换子树，
  容器同 key 复用。落点：`DV-TAB-ACT` 池 + `dv-tabs` / `dv-tab-active-of` +
  `dv-sync` 末尾的 `tab-select` 同步 + `tests/dva-tabs.no`（27 项断言，含真实
  `cs-hit` → `cmp-key` → `dv-dispatch` 命中路径）；demo 右栏底部一条三页标签，
  首帧 `ops` 40 → 47（标题条 + 3 标题 + 容器 + 2 个页面内容节点）
- **声明式多选列表（阶段20）**：`dv-repeat-items` 原来把每项的 flags 硬编码成
  `dv-on()`，所以「哪些行选中 / 哪些行禁用」没法由状态推导 —— 声明式多选缺地基。
  补 `dv-repeat-items-f(parent, key0, n, kind, texts, values, acts, pays, flags)`
  （多一个 flags 平行数组，短数组 / 空数组补 `dv-on()`）与
  `dv-sel-flags(S, slot0, n)`（状态槽非 0 → `dv-on-sel()`，否则 `dv-on()`）。
  于是多选列表 = `dv-repeat-items-f(..., dv-sel-flags(DEMO, D-SEL0, 3))`，每项挂
  `(DV-A-TOGGLE, 自己的槽)` —— 点一项翻自己的槽，下一帧视图读状态重建 flags，
  活树选中态跟着走（`C-RADIO` 画 `F-SELECTED` 时用 `CS-TH-OK`，选中真的看得见）。
  全选 / 清空是「一次写 N 个槽」，归约器表达不了 → 走 `DV-A-CLICK` + 显式命令 id
  （和 reset 同一套路），主循环里仍然没有一行 if-else。落点：`DV-EMPTY-F` +
  `dv-repeat-items-f` / `dv-sel-flags` + `tests/dva-sel.no`（28 项断言）；
  demo 右栏顶部一条三行多选 + `all` / `none` 两个幽灵按钮，页头回显 `sel=N`，
  首帧 `ops` 47 → 52（3 个列表项 + 2 个按钮）
- **声明式下拉（阶段21）**：命令式用法要 `cmp-select` + 逐个 `select-add-option` +
  `select-open` / `select-close` + `select-choose` 四步，而声明式层只要
  `dv-select-from(S, parent, key, selslot, openslot, labels, ph, base)` 一行 ——
  一次建出「`C-SELECT` 字段 + n 个常驻选项」：字段挂 `DV-A-TOGGLE(openslot)`
  （点字段 = 展开 / 收起），每个选项挂新动作码 `DV-A-CHOOSE(selslot)`。
  `dv-apply` 的 CHOOSE 分支一次写两个槽（选中下标 + 清展开槽），因为单槽的
  `SET` 表达不了「选中并收起」；选项的 `value` = 下标、`value2` = 展开槽正好
  是操作数。字段文案 = `labels[S[selslot]]`（未选 / 越界 = 空 → 显示占位符），
  所以「显示什么」也是状态的函数。选项常驻（不条件挂载），收起时靠 `cs-hit` 的
  `C-SELECT` 分支不可命中 —— 展开 / 收起零结构操作。落点：`DV-A-CHOOSE`(10) +
  `dv-apply` CHOOSE 分支 + `dv-select-from` + `tests/dva-select.no`（32 项断言，
  含真实 `cs-hit` → `cmp-key` → `dv-dispatch` → `dv-apply` → 重建的全链路、
  以及「收起后同一坐标不再命中选项」）；demo 左栏下拉换成这一行（原来是手写
  `C-SELECT` + 3 个选项 + `DV-A-OPEN` / `DV-A-SET`），右栏单选组的文案也改成从
  `DEMO-OPTS` 数组里读（`dv-demo-opt(i)`），和左栏共用同一份选项数据；
  首帧 `ops` 仍是 52（同样 4 个节点）
- **声明式通知（阶段22）**：前面的状态都是「应用写了什么就是什么」，通知不一样 ——
  它自己会过期。新增 `dv-toast-alive(S, slot, ttl)`（槽里存的是**触发时的帧号**，
  视图每帧拿 `dv-frame()` 和「触发帧 + ttl」比，过期即死；0 = 没有通知，帧计数从
  1 起不会假活）和 `dv-toast(S, parent, key, slot, text, ttl, base)`（活着才建整棵
  子树，`dv-cond` 的思路）：`C-POPOVER` + `dv-on-tip()`（非模态叠加层，仍最后画、
  自身可命中，但点得穿）+ 一个文案 + 一个关闭按钮（`DV-A-SET` 把触发帧写回 0 =
  立即过期）。触发按钮本身也只是视图数据 —— `value = dv-frame()` +
  `DV-A-SET(触发槽)`，所以「何时触发」同样是 `UI = f(state)`，主循环一行没改；
  过期不需要定时器也不需要事件，下一帧视图重建时 `dv-toast-alive` 自己说「没了」，
  `dv-sync` 把那棵子树摘掉（只算被摘掉的直接子节点 = 1 次操作）。落点：
  `dv-toast-alive` / `dv-toast` + `tests/dva-toast.no`（31 项断言，含触发按钮接线、
  真实 `cs-hit` → 点关闭 → 重建消失、ttl 边界逐帧推进、绘制层文案随存活出现 /
  消失）；demo 左栏加 `notify` 按钮，点一下「saved」在窗口中间停一会儿再自己消失，
  首帧 `ops` 52 → 53（多一个触发按钮）
- **声明式滚动（阶段23）**：滚动条不见了 —— 滚到哪了也是状态。新增
  `dv-scroll(S, key, offslot, step, parent)`：每帧把 `S[offslot]` 读出来当组件
  `value`，布局据此把内容整体上移（子节点保持自身高度、不拉伸），`step` 放
  `value2` 当滚轮每格步长。偏移的**真源是状态槽**：布局只负责「夹紧到
  内容高 − 视口高」后排版，不写回状态；写回发生在事件侧 —— 新增滚轮事件
  （`type = 5`，光标位置走 x/y 槽、有符号增量走 bit56..63，因为 24 位掩码装不下
  负数），装配层的 `dva-wheel` 拿命中顺着父链找到滚动容器，用布局算出的
  `cmp-scroll-max` 夹紧后 `dva-set` 回同一个槽（与滑杆同一模式）。绘制层给
  滚动容器的每条指令带上裁剪矩形（`cs-emit-clip` / `noui_clip`），视口外的
  内容根本不画；命中层把视口外的点直接判不命中、视口内的点按全局坐标直接走
  `cs-hit-inner`（子节点矩形本身已带 `-off` 偏移，不用再换算一次；阶段24
  修掉了这里多换一次 `py + off` 导致大偏移点不中的 bug），嵌套滚动靠递归各自
  判视口矩形。于是页头那行 `scrl=N`
  也是 `UI = f(state)`。落点：`dv-scroll` + `dva-wheel` + `CMP-SCROLL-MAX` /
  `cmp-parent-of` + `cs-emit-clip` + `noui_clip` + `tests/dva-scroll.no`
  （33 项断言，含状态驱动重建、布局偏移 + 夹紧 + 不写回、裁剪指令、视口
  命中换算、滚轮归约两端夹紧）；demo 右栏顶部加一条 10 行 / 视口 160px 的
  滚动列表（内容约 336px），首帧 `ops` 53 → 64（滚动容器 + 10 行）
- **声明式虚拟列表（阶段24）**：一万行也只挂可见的那几行。滚动容器新增两个
  声明数据：`dv-scroll-content(h, ch)` 说「内容高是 ch」（不写 = 0 = 照老规矩
  实测子节点），`dv-scroll-start(h, i0)` 说「挂上来的第一个儿子是第 i0 行」。
  布局在声明模式下不再累加子节点高度，直接用 `ch` 算可滚范围，并把第 j 个
  儿子排到 `(i0 + j) * 行距` 上（所以窗口滑到底时行不会全堆在顶部）；命中层
  顺手修了一个阶段23 留下的 bug —— `cs-hit` 之前把 `off` 又加了一遍到 `py`
  上，而子节点的矩形本来就带 `-off` 的全局偏移，导致大偏移时视口内怎么点都
  不命中，现在改成「视口内的点按全局坐标直接命中」。一行式原语
  `dv-list-view(S, key, offslot, step, viewh, rowh, n, texts, ...)` 内部走
  `dv-scroll` + `dv-size` + `dv-scroll-content` + `dv-scroll-start` +
  `dv-repeat-at`（切片版重复原语，行 key 用**绝对行号**，所以窗口滑动时
  `dv-sync` 复用同一批组件，零结构操作）。内容高公式
  `n * rowh + (n - 1) * CS-GAP + 2 * CS-PAD`，可见窗口
  `i0 = (off - pad - rowh) / 行距 + 1` 夹到 `[0, n-1]`，
  `i1 = ceil((off - pad + viewh) / 行距)` 夹到 `n`。落点：`dv-list-view` /
  `dv-repeat-at` / `dv-scroll-content` / `dv-scroll-start` + `DV-SCROLL-CONTENT`
  / `DV-SCROLL-START` + `CMP-SCROLL-CONTENT` / `CMP-SCROLL-START` +
  `tests/dva-virtual.no`（36 项断言，含窗口滑动前后的挂载数 / 行距 / 绝对
  key 复用 / 两端夹紧 / 命中 / 滚轮归约）；demo 右栏那条列表换成 20 行 /
  视口 160px 的虚拟列表，任意时刻只挂 5 行，首帧 `ops` 64 → 59
- **声明式过滤列表（阶段25）**：搜索框是最典型的「显示哪些由输入决定」——
  之前要手写 if 把命中的行挑出来再挂。现在列表内容是**查询串的纯函数**：
  查询来自动态字符串状态 `DV-BIND-T[qslot]`（`dv-bound` 读），
  `dv-filter-map` 每帧算出命中行号表（`str.to-lower` + `str.index`，大小写
  不敏感，空查询命中全部），`dv-filter-list` 只挂可见窗口那几行。行 key 用
  **源行号**而不是窗口位置，所以查询变化 / 窗口滑动都按源行号复用组件。
  顺手把窗口计算抽成 `dv-win-range`（`dv-list-view` 也改用它，单一真源），
  并补 `dv-repeat-mapped`（`dv-repeat-at` 的「按下标表取行」版，越界下标
  夹到表尾、避免建出一堆同 key 的行）。落点：`dv-filter-list` /
  `dv-filter-map` / `dv-filter-count` / `dv-repeat-mapped` / `dv-win-range` +
  `tests/dva-filter.no`（46 项断言，含大小写不敏感 / 子串命中 / 无命中 /
  值按源下标取 / 命中数驱动内容高与 maxoff）；demo 页头加搜索框，右栏列表
  改成 `dv-filter-list`，页头回显 `match=N`，首帧 `ops` 59 → 60
- **声明式排序与分组（阶段26）**：列表的「**按什么顺序显示**」也应该是状态 ——
  之前换顺序要手写 if 把行挑出来重排。现在一个 mode 槽（0 源序 / 1 键升 /
  2 键降 / 3 分组 / 4 分组降）驱动整条纯函数链：`keys`/`grps` → `dv-sort-map`
  （**稳定**插入排序，出下标表；`n` 夹到 `keys.len()`、负数当 0）→
  `dv-group-plan`（下标表 → **混合行表**：token < 0 = 组标题，名字取
  `names[-token-1]`；分组顺序跟着排好的表走，不是源序）→ `dv-win-range`
  （混合行表里取可见窗口）→ `dv-repeat-plan`（按混合行表挂行 / 挂标题，
  行 key = `key0 + 源行号`、标题 key = `hkey0 + 组号`，所以换模式仍按源行号
  复用组件）。内容高按**混合行数**算（分组时 = 行数 + 组数），所以「能滚多远」
  跟着模式变。落点：`dv-sort-run` / `dv-sort-map` / `dv-group-plan` /
  `dv-repeat-plan` / `dv-order-list` + `tests/dva-order.no`（43 项断言，含
  稳定排序 / 越界与非法 mode / 分组 token 与组序 / 内容高与 maxoff 随模式变 /
  标题行禁用且用主题色 / 行位 / 超界偏移夹紧不写回 / 命中与滚轮）；demo 右栏
  那条列表换成 `dv-order-list`，上方加「order」下拉（`dv-select-from` 第二次
  出场），页头回显 `sort=`，首帧 `ops` 60 → 65
- **声明式表单校验（阶段27）**：「这个字段合不合法」也不该是手写 if-else 链 ——
  校验规则同样应该是**数据**：一张扁平规则表（`kinds` / `pars` 平行数组，按
  `base + n` 切片）描述每个字段「怎样算不合法」，值来自受控输入的字符串槽
  （`DV-BIND-T`）。`dv-rule-check` 返回**第一条**违反的规则号（1 基，而且是
  全局规则下标 +1 而不是切片内序号 —— 文案表因此能按规则号直接查），
  `dv-rule-msg` 把规则号换成文案（文案挂在**规则**上，不是字段上，同一种规则
  在不同字段可以写不同措辞），`dv-form-bad` 把多字段汇总成「坏了几项」。
  `dv-field` 一行建出「标签 + 输入（绑字符串槽）+ 错误行」，错误行只在
  （有违反 && 揭示槽为 1）时才出现在视图里 —— **「什么时候显示错误」是另一根
  轴**，首次进页面不该一片红。规则种类：必填 / 最小长度 / 最大长度 / 最小值 /
  最大值（不可解析算违反）/ 与另一槽相等 / 包含子串。落点：`DV-R-*` +
  `dv-rule-check` / `dv-rule-msg` / `dv-form-bad` / `dv-field` +
  `tests/dva-valid.no`（46 项断言，含逐条规则 / trim / 多规则取第一条 /
  切片与越界吞掉 / 汇总 / 揭示前后视图差量 / 组件复用与零操作 / 绘制与命中）；
  demo 左栏改成 `dv-scroll` 滚动容器 + 四字段校验表单（新增提交命令：不合格
  写揭示槽、合格计数 + 通知），页头回显 `vsub=` / `lsc=`，首帧 `ops` 65 → 76
- **声明式虚拟表格（阶段28）**：列表的「一行一个标签」升级成「一行 N 列」——
  表头、可见窗口的行、能滚多远，全都是声明出来的。`dv-table-rows` 把窗口内的
  混合行表挂成 `C-GRID` 行（每行 `ncols` 个 `C-LABEL` 单元格），`dv-table-list`
  在它之上补一条**不滚的表头**与滚动容器；它是 `dv-order-list` 的严格超集
  （`ncols = 1` 且不分组时行为等价），吃同一套 `plan`（token ≥ 0 = 源行号 /
  token < 0 = 组标题）—— 所以组标题在表格里是**通栏行**（占满表宽、禁用的
  标签），数据行才是 N 列。宽度是**声明**的（`colws` 逐列给，表宽 =
  `2*pad + 列宽和 + (ncols-1)*gap`），不靠实测 —— 否则「可见窗口的行」只有
  几行，实测宽会随窗口内容浮动。落点：`dv-table-rows` / `dv-table-list` +
  `tests/dva-table.no`（32 项断言，含行结构 / 列宽 / plan 映射 / 通栏组标题 /
  `count` 与 `start` 两端夹紧 / 表头 + 声明内容高 → `maxoff` / 状态驱动偏移 /
  组件复用与零操作重渲染 / 绘制 / 命中与派发）；demo 右栏那条列表换成两列表格
  （`name` / `key`），表头不滚、行滚动，分组模式多出来的组标题变成通栏行，
  左栏让宽（300px → 220px）、右栏视口 160px → 112px 给表头与「order」下拉让位，
  首帧 `ops` 76 → 83
- **声明式可拆面板（阶段29）**：分栏位置也是状态 —— 两栏之间那条 8px 的间隙**就是
  拖杆**。`dv-dock-split(key, slot, minw, maxw, gw, parent)` 建一台 `C-DOCK` 横向
  容器：`gap = gw` 是拖杆命中区，动作 `DV-A-CHANGE` + 载荷 = `slot`（左屏宽的真源），
  `value` / `value2` = 夹紧界。两块面板之间的 gap 不属于任何子节点，命中测试落到
  容器自己身上（`cs-hit` 的自身矩形兜底），所以**不需要新增节点种类、也不需要给布局
  引擎加分支** —— `C-DOCK` 只是一台通了电的横向容器。配合 `dv-size(paneA, S[slot], 0)`
  + `dv-lay(paneB, dv-lay-grow(), 0, 0)`，拖栏和滚动是同一个模式（空间写进状态），
  区别只是滚动沿内容轴、拖栏沿分栏轴。shim 补了左键抬起（type 6），拖拽才是完整的
  「按下抓住 / 移动 / 松开放手」三段；事件侧 `dva-drag-down` / `-move` / `-up` 做
  间隙判定 + 光标换算 + 夹紧 + 写回，主循环 `t == 2` 先试拖杆，抓住了就不走点击路径。
  落点：
  `dv-dock-split` + `dva-drag-*` + `tests/dva-dock.no`（31 项断言，含标记 / 布局 /
  命中 / 拖拽换算与夹紧 / 竖拆 / 拖完重建零操作）；demo 左右两栏就是这条缝拖开的
- **声明式代码编辑器（阶段30）**：多行编辑 + 行号 + 语法高亮 + 光标，仍然
  **不新增任何组件种类**。`dv-code-editor(S, key, tslot, offslot, step, viewh, rowh,
  gutter, key0, parent)` 一次建出「滚动容器 + 可见窗口的行」：文本按 `\n` 切行
  （`dv-edit-split` 保留结尾空行），每行一个 `C-FORM`，行内 token 是着色的
  `C-LABEL`（关键字 = 主色 / 字符串 = `CS-TH-OK` / 注释 = `CS-TH-MUTED` /
  数字 = 琥珀），行号是右对齐的 `C-LABEL`，光标是定宽 2px 的 `C-SEPARATOR`。
  内容高 = `n*行高 + (n-1)*间隙 + 2*内边距`，经 `dv-scroll-content` 声明给布局，
  所以「能滚多远」不依赖所有行都在场；行 key = `key0 + 绝对行号`，滚动时同一行
  复用同一批组件 —— 与虚拟列表 / 虚拟表格同一套路。**文本 / 光标 / 滚动是三份
  状态**：文本是字符串状态 `DV-BIND-T[tslot]`（真源），光标是 dv 侧的
  `DV-EDIT-L/C[tslot]`（按**文本槽**存，不按视图节点 —— 否则每帧都被 `dv-clear`
  清回行首），滚动偏移是应用状态槽 `S[offslot]`；`dv-edit-follow` 只在光标**动了**
  时重排窗口，所以滚轮把窗口推走时不会被弹回去。**键盘喂字在 dv 侧**：装配层
  只负责「命中 → 焦点 = 编辑器 key」（`dva-edit-find` 顺活父链上溯到 `dv-edit`
  声明处），之后每个按键走 `dv-edit-key` 改文本状态，下一帧视图重建出行 / token /
  光标 —— 所以 'q' 在编辑器里打得出来（编辑器也算「正在敲字」）。落点：
  `dv-code-editor` + `dv-edit-*` + `dv-lex-*` + `dva-edit-*` +
  `tests/dva-editor.no`（61 项断言，含着色 / 行模型 / 编辑原语 / 窗口 / 跟随 /
  装配与焦点交接 / 重建）；demo 左栏底部就是这个编辑器，点进去直接敲
- **声明式树（阶段31）**：内核有 `C-TREE` 这个容器 kind，但**没有绘制分支**，
  声明式层也只有一个空壳 `dv-tree(key, parent)` —— 层级 / 缩进 / 拍平 / 虚拟窗口
  全得应用自己手写递归渲染。阶段 31 把「展开态」变成一根状态轴：
  `dv-tree-flat(S, openslot, n, kids0, kids, parents, out, deps)` 用**迭代式先序**
  （显式栈 —— 语言没有可用递归，深度也不该由数据决定）把展开态作用到树上，
  产出**可见行表**（先序）+ 每行层级；数据形状是「先序序列 + 兄弟块相邻」
  （每个节点的孩子落在连续下标块 `kids0 .. kids0+kids-1`），和 DOM 的扁平序列化同构。
  `dv-tree-row` 一行 = `C-FORM` + 「缩进 + 箭头」右对齐 `C-LABEL` + 文本 `C-LABEL`，
  选中态三处一起变（flags / 行底色 / 文本色），箭头只在有孩子时挂
  `DV-A-TOGGLE(openslot + 节点)`、行挂 `DV-A-SET(selslot)`。
  `dv-tree-view` 一行式：`dv-scroll` + `dv-scroll-content` + `dv-win-range` + 逐行
  `dv-tree-row`，偏移真源是状态槽 `offslot`，行 key = `key0 + 节点号*10000000`。
  新动作码 `DV-A-FILL = 11` 一次把 `S[payload .. payload+value2)` 全写成 `value` ——
  「全部展开 / 全部收起」只是同一动作的两个操作数，应用层不写循环。
  落点：`dv-tree-flat` / `dv-tree-row` / `dv-tree-view` + `DV-A-FILL` +
  `tests/dva-tree.no`（42 项断言，含可见行表 / 行结构 / 缩进 / 箭头 / 选中态 /
  调和 / 派发归约 / 命中到重建端到端）；demo 左栏顶部就是这棵树
- **声明式命令面板（阶段32）**：内核的 `C-COMMAND` 只是个空壳（一个节点、无绘制
  分支），声明式层也只有一个占位 `dv-command(key, parent)` —— 「搜索 → 过滤 →
  键盘导航 → 执行」整套全缺。阶段 32 补 `dv-command-palette(S, key, openslot,
  qslot, offslot, cmdslot, n, texts, acts, key0, parent)` 一行式面板 = 模态叠加层
  （`dv-on-overlay()`）+ 受控查询输入 + `dv-scroll` 虚拟列表 + 逐行（`C-FORM` 行 +
  文本 `C-LABEL`）。查询串来自动态字符串状态 `DV-BIND-T[qslot]`，命中表由既有的
  `dv-filter-map` 给（大小写不敏感，空查询命中全部），行 key = `key0 + 源行号*100`
  —— **按源行号**，所以查询一变，同一行复用同一批组件。新动作码 `DV-A-RUN = 12`：
  `S[payload] = value`（命令码）+ `S[value2] = 0`（关面板），点行 = 执行 + 收起，
  两个槽一次写完。**面板自己收键盘**：装配层每帧用 `dv-pal-open-key(S)` 问出哪个
  面板开着并写进 `DVA-PAL-FOCUS`，键盘优先级 面板 > 输入 > 编辑器 > 全局 ——
  所以「按 p 打开、直接敲字过滤、↑↓ 选行、回车执行、ESC 关掉」不需要先点输入框；
  `dva-focus` 也不再让焦点落进面板内的输入框（面板内点击照样命中行）。
  面板的游标 / 命中数 / 命中表抄本按**面板 key** 存在 `DV-PAL-*` 池里（跨帧存活，
  因为 `dv-clear()` 只清视图描述），`dv-pal-cur-key` 现算游标行的 key ——
  游标移动不重建视图，回车必须立刻知道当前指的是哪一行。落点：
  `dv-command-palette` + `dv-pal-*` + `DV-A-RUN` + `dva-pal-*` +
  `tests/dva-palette.no`（34 项断言，含标记 / 调和 / 派发归约 / 命中到执行端到端）；
  demo 左栏树下面那个 `palette` 按钮（快捷键 `p`）就是它
- **命令式树（阶段33）**：命令式侧的 `C-TREE` 一直只是个空壳（`cmp-tree()` 返回一个
  空容器），所以阶段 31 的树完全长在声明式层。阶段 33 把同一套能力补回命令式层，
  **不新增组件 kind、不改渲染层**：树就是普通纵向容器，可见行是应用调出来的真组件树。
  模型是一组按句柄索引的平行池 `TR-PAR` / `TR-FIRST` / `TR-NEXT` / `TR-OPEN`
  （first-child / next-sibling 链 + 展开标记），节点表按树分段存在 `TR-ALL`，
  段界记在 `TR-TSTART` / `TR-TCOUNT`（`cmp-tree-add` 追加，两棵树互不干扰）。
  `cmp-tree-flat(h, out, deps)` 用**迭代式先序**（显式栈）把「展开态」这根轴作用到
  模型上，产出可见行表 + 每行层级 —— 收起 = 子树整块不出现，兄弟是单向链表，
  所以先正序收进临时数组再**倒着压栈**，弹出顺序才是正序。
  `cmp-tree-sync` 把可见行重建成 `C-FORM` 横向行 + 右对齐「缩进 + 箭头」`C-LABEL` +
  文本 `C-LABEL`，选中态三处一起变（flags / 行底色 / 文本色），箭头只在有孩子时给
  真箭头（叶子留空定宽占位，文本起点因此对齐）。选中存 `CMP-VALUE[树]`（-1 = 没选中）。
  因为 `CHILD-IDX` 是**全局扁平数组**、`cmp-child` 按 `HEAD + i` 取，一个父的孩子必须
  连续挂载，所以 `cmp-tree-sync` 是**两段式**：先把所有行壳一口气挂到树上，再逐行填内容。
  落点：`src/components.no` 的 `cmp-tree-*` / `ct-*` + `tests/cmp-tree.no`
  （36 项断言，含模型 / 拍平 / 两段式重建 / 选中 / 二次 sync / 命中上溯 / 两树隔离）+
  `tests/main-tree.no` 窗口 demo（点行选中 / 点箭头展开 / ↑↓ 移动 / ←→ 收起展开 /
  Enter 切换 / 滚轮 / `e` `c` 全展开全收起 / `r` 重置）
- **命令式代码编辑器（阶段34）**：命令式侧的编辑器同样只是 API + 最小状态。
  阶段 34 补 `cmp-editor()`（根就是 `C-SCROLL`）+ 文本模型池 `ED-LINES` / `ED-KEEP`
  与光标 / 跟随 / 行标记池 + 一整套编辑原语（insert / backspace / enter / move /
  key / del-line / ins-line / clamp）+ `ed-lex-quote` / `ed-lex-line` 六类着色
  （关键字 / 字符串 / 注释 / 数字 / 标识符 / 空白，相邻同色合并）+
  `cmp-win-range`（与声明式 `dv-win-range` 同一套窗口公式）+ `cmp-editor-follow`
  （光标没动就不重排窗口，`ED-SEEN` 记上次跟随时的光标行）+ `cmp-editor-sync`
  两段式重建可见行 + 声明内容高。落点：`src/components.no` 的 `cmp-editor-*` /
  `ed-lex-*` + `tests/cmp-editor.no`（65 项断言）+ `tests/main-editor.no`
  窗口 demo（打字 / 退格 / 回车 / Tab / 方向键 / 点行 / 滚轮 / `r` 重置）。
  坑：形参别叫 `ok`（见 `ARCHITECTURE.md §5.28`）。另有一条「`cmp-editor-sync` 必须
  平铺在顶层作用域」的旧限制（包进函数会拿到 `undef` 句柄），2026-11-22 随编译器
  模块存储判定的修复作废。
- **命令式虚拟表格（阶段35）**：命令式侧的 `C-TABLE` 也只是 API + 最小状态。
  阶段 35 补 `cmp-table()`（根是普通 `C-TABLE` 容器，`value` = 列数 /
  `value2` = 行数）+ 全局数据模型 `TB-HEAD` / `TB-COLW` / `TB-CELL` / `TB-KEY`
  / `TB-ORDER`（显示顺序 = 源行号表）+ 随 `cmp-alloc` 逐槽长的句柄状态池
  `TB-OFF` / `TB-SEL` / `TB-HEAD-H` / `TB-SCR-H` / `TB-ROW-SRC` / `TB-CELL-SRC`
  / `TB-CELL-COL` + `tb-arr-set`（`[]i64` 下标写）+ 一整套
  `cmp-table-set-head` / `-set-col-w` / `-set-cell` / `-set-key` / `-sort`
  （按 `TB-KEY` 对 `TB-ORDER` 做**稳定**插入排序，选中态跟着源行号走）/
  `-reset-order` / `-select` / `-scroll` / `-off` / `-set-off` /
  `-row-of` / `-cell-of` / `-cell-rc`（沿 `cmp-parent-of` 上溯）+
  `cmp-table-sync`（表头 `C-GRID` + 滚动体 `C-SCROLL` + 可见行，声明内容高
  `m*rowh + (m-1)*800 + 2*1200`，于是 `cmp-scroll-max` 不依赖「所有行都挂出来」，
  和声明式 `dv-table-list` 一致）。落点：`src/components.no` 的 `cmp-table-*` /
  `tb-arr-set` + `tests/cmp-table.no`（57 项断言，含排序稳定性 / 降序 / 空表 /
  两表隔离 / 重定义表头）+ `tests/main-table.no` 窗口 demo（3 列 20 行，
  点行选中 / 点单元格报源行:列 / `1` `2` `0` 升序降序源序 / 滚轮 / `r` 重置）。
  坑两条（`ARCHITECTURE.md §5.29`）：`CHILD-IDX` 要求**一个父的所有直接子
  先连续挂完，再去填任何一棵子树**；`;` 是**行注释**不是语句分隔符，
  分支体里写 `{ a; b; c }` 会把 `}` 一起注释掉，整段错版死循环
- **命令式可拆面板（阶段36）**：命令式侧的 `C-DOCK` 只是一台通了电的横向容器
  （`cs-is-container` 认它，但没有分栏语义）。阶段 36 补 `cmp-dock-split` /
  `cmp-dock-split-v`（把间隙声明成拖杆命中区，`minw` / `maxw` 写进 `value` /
  `value2` 当夹紧界，位置写进新池 `DK-SPLIT-V` 并初始化成 `minw`）+
  `cmp-dock-splittable` / `-split-val` / `-set-split` / `-grab` / `-up`
  + `ct-clamp`（`hi <= 0` = 不夹上限，与 `dv-clamp` 一致）+ `cs-dock-down`
  （命中 -> 间隙判定 -> 抓住，返回 1 让主循环跳过点击路径）+ `cs-dock-move`
  （光标换算成左屏宽 / 上屏高，夹紧后写回 `DK-SPLIT-V`）。**不新增节点种类**：
  复用 `cs-hit-inner` 的「自身矩形兜底」，间隙自己就是拖杆。落点：
  `src/components.no` 的 `cmp-dock-*` / `DK-SPLIT` / `DK-SPLIT-V` / `DK-GRAB`
  + `src/cmp-scene.no` 的 `cs-dock-down` / `cs-dock-move` +
  `tests/cmp-dock.no`（58 项断言，含夹紧 / 命中 / 拖拽 / 竖拆 / 双 dock 隔离 /
  普通 dock 不抓）+ `tests/main-dock.no` 窗口 demo。
  坑三条（`ARCHITECTURE.md §5.30`）：`value` 是**夹紧下界**不能拿来存当前位置
  （写掉就再也夹不到 `minw`）；`print` 的 `{field}` 必须是调用前已绑定的标识符；
  嵌套分支体里的 `->` else 臂要自己包 `{ ... }`
- **命令式命令面板（阶段37）**：内核的 `C-COMMAND` 同样只是个空壳（一个节点、
  无绘制分支）。阶段 37 补 `cmp-command()`（根就是 `C-COMMAND` 普通竖排容器）+
  命令表 `CP-TEXT` / `CP-ACT`（应用写）+ 随 `cmp-alloc` 逐槽长的 `CP-Q`（每面板
  查询串）/ `CP-CUR`（游标 = **命中表下标**，不是源行号）/ `CP-OFF`（滚动偏移
  真源）/ `CP-SB` + 只增的 `CP-SRC`（命中源行号扁平抄本，和 `DV-PAL-SRC` 同构）/
  `CP-INP-H` / `CP-SCR-H` / `CP-ROW-SRC` + `cmp-command-count` / `-add` /
  `-query` / `-set-query` / `-type` / `-backspace` / `-off` / `-set-off` /
  `-scroll` / `-input` / `-sync`（输入框 + 滚动体第一次建好就复用，命中表抄副本，
  **全摘**旧行 -> 两段式重挂 -> 填内容；声明内容高 `m*rowh + (m-1)*800 + 2*1200`）+
  `-cur` / `-set-cur` / `-move`（夹紧在命中区间内）/ `-cur-src` / `-run`
  （取 `CP-ACT[源行号]`）/ `-row-of` / `-row-src`。**不新增节点种类**：面板完全由
  应用调出来的真组件拼（行是 `C-FORM` + `C-LABEL`），渲染层只走通用容器路径；
  模态标记由应用自己 `cmp-flag-set(panel, F-OVERLAY)`。落点：
  `src/components.no` 的 `cmp-command-*` / `CP-*` +
  `tests/cmp-command.no`（90+ 项断言，含两段式重建结构 / 命中上溯 / 导航夹紧 /
  过滤 / 空命中 / 滚动 / 重复 sync 不累积 / 双面板隔离）+
  `tests/main-command.no` 窗口 demo。五个功能对等长期项到此全部补齐。
  坑五条（`ARCHITECTURE.md §5.31`）：`CHILD-IDX` 是全局扁平数组，父的直接子必须
  占一段连续槽位（摘一半再挂会静默错位，重建的行必须**全摘**）；同一标识符在
  一个函数里带两种类型会**误编译**（甚至静默 exit 0）；`**` 在循环外是干净退出；
  `ct-get(arr, -1)` 不返回 -1；`cs-hit` 对模态 overlay 点在外面返回 `-2`
- **命令式输入框富文本 / 语法高亮（阶段38）**：`C-INPUT` 此前只有纯文本
  `CMP-TEXT` + placeholder + focus，命令式侧最后一条「只有 API + 最小状态」的
  组件。阶段 38 补 `input-caret` / `-set-caret` / `-move`（**字节**下标，和
  `slice-bytes` 一致）/ `input-insert`（在光标处插入）/ `-backspace` /
  `-delete` / `input-syntax` / `-syntax-mode` / `input-lex-build` /
  `-lex-count` / `-lex-seg` / `-lex-color` + 随 `cmp-alloc` 逐槽长的
  `INP-CAR` / `INP-SY` / `INP-SGO` / `INP-SGN` + **只增**的段池
  `INP-SG` / `INP-SGC`（每句柄一段，基址 + 段数索引，和 `CP-SRC` 同构），
  词法沿用阶段 34 的 `ed-lex-line`（关键字 / 字符串 / 注释 / 默认色）；
  渲染层新增 `cs-paint-input` / `cs-paint-input-lex`（高亮模式下按段画，
  光标落进段内就把该段拆成前后两截、光标画在中间）。**不新增节点种类**：
  `C-INPUT` 仍是叶子，布局 / 测量 / 命中路径不动；`input-append` 保留旧语义
  （追加到末尾并把光标推过去），`input-set` / `input-clear` 同步重置光标，
  于是 `main-form` / `dv-app` 行为逐位不变。落点：`src/components.no` 的
  `INP-*` / `input-*` + `src/cmp-scene.no` 的 `cs-paint-input*` +
  `tests/cmp-input.no`（26 项断言，含定点编辑 / 夹紧 / disabled 写无效 /
  词法段数与配色 / 渲染段数与光标位置）+ `tests/main-input.no` 窗口 demo
  （两个字段，一个开高亮一个纯文本；打字 / 退格 / 前删 / ←→ / `p` 切高亮 /
  `r` 重置 / `q` 退出）。坑两条（`ARCHITECTURE.md §5.33`）：嵌套分支体里的
  `->` 兜底臂必须再包一层裸 `{ ... }`，否则**整个模块静默不导出**，症状是
  用户文件满屏 `<name> is not defined`，只有 `no fmt -d` 能看到真错；
  光标统一用字节下标，`ct-get` 越界返回 0（不是 -1）
- **命令式 OTP 验证码输入（阶段41）**：组件目录写着 `C-OTP-INPUT`「digits, slots」，
  但命令式侧它只有 `cmp-otp-input(len)` 一个空壳构造（`CMP-VALUE` 存槽数）——没有逐槽
  数字、没有活动槽、没有退格 / 前删 / 灌入，渲染还落在单行 `cs-paint-field`。阶段 41
  补 `OT-CODE` 定长码池（**空格 = 空槽**）+ `OT-CUR` 活动槽池（都随 `cmp-alloc` 逐槽
  长）+ `otp-slots` / `otp-cur` / `otp-cur-set` / `otp-code`（短了补空格、长了截断）/
  `otp-digit` / `otp-set-digit`（`d` 不在 `0..9` = 清空）/ `otp-clear-slot` /
  `otp-clear` / `otp-filled` / `otp-digits` / `otp-value` / `otp-complete` /
  `otp-put`（写活动槽后跳到**下一个空槽**，满了停末槽）/ `otp-backspace`（活动槽有数字
  就清它，否则回退清上一格）/ `otp-delete` / `otp-left` / `otp-right` /
  `otp-set`（只取数字字符灌入，超长截断）+ 槽格几何 `otp-slot-w`（格宽 = 控件高，格距
  800，宽不够就缩、下限 1200）/ `otp-slot-x` / `otp-hit`。渲染层新增 `cs-paint-otp`：
  整块字段底 + 每槽一个暗色格 + 数字居中 + 聚焦时活动槽四条强调描边 + 空槽竖光标；
  `cs-measure` 给 OTP 算 `槽数 * 格宽 + (槽数-1) * 格距` 的宽（否则 6 位验证码只有
  一个 24 宽的输入框样子）。**不新增节点种类**：仍是叶子，布局 / 命中路径不动。
  落点：`src/components.no` 的 `OT-CODE` / `OT-CUR` / `otp-*` + `src/cmp-scene.no`
  的 `cs-paint-otp` + `tests/cmp-otp.no`（48 项断言，含构造 / 写槽 / put 跳空槽 /
  聚合 / 退格回退 / 前删 / 左右夹紧 / 灌入截断 / disabled / 槽格几何 / 命中空隙 /
  渲染槽格与居中的落点 / 聚焦描边颜色）+ `tests/main-otp.no` 窗口 demo（6 槽 + 4 槽
  两个，点槽移活动槽、打字、退格 / 前删 / ←→、`c` 清空、`r` 重置、`q` 退出，900 帧
  `otp=123456 cur=0 otp2=2468 cur2=0` + `otp render OK`）。坑两条
  （`ARCHITECTURE.md §5.36`）：**插值 `{x}` 只在该字符串作为实参（如 `print` /
  `cmp-set-text`）时展开，写在赋值号右边就是字面量**——拼字符串必须用
  `s.push-str(t)` 逐段追加（`input-insert` 就是这么做）；`i = i + 1` 在 nolang 里是
  `?i64`（溢出检查），必须走 `ct-inc` / `ct-add`，否则编译期报
  `cannot assign ?i64 value to i64 variable`
- **命令式 combobox 可输入下拉（阶段42）**：组件目录写着 `C-COMBOBOX`「query,
  options, selected」，但命令式侧它只有 `cmp-combobox()` 一个空壳构造——没有选项
  API、没有查询过滤、没有选中，渲染还落在单行 `cs-paint-field`。阶段 42 补：查询串
  沿用 `CMP-TEXT`（复用 `INP-CAR` 光标池，编辑走 `input-insert` / `-backspace` /
  `-delete`），选项与 select 同构存 `CHILD-IDX`（`cmp-child` 可读，**不新增节点
  种类**），另存一份**匹配表** `CB-MBASE` / `CB-MN` / `CB-MLIST`（扁平只增，同
  `INP-SG` 段池思路）+ `CB-MCUR` 高亮，都随 `cmp-alloc` 长。API：`combobox-refresh`
  （查询空 = 全选；否则选项 `to-lower` 后 `contains` 查询 `to-lower`，大小写不敏感；
  顺手把高亮夹紧到 `[0, mn)`）/ `-query` / `-set-query` / `-add-option` /
  `-option-count` / `-option` / `-selected` / `-choose` / `-match-count` /
  `-match` / `-match-label` / `-match-index` / `-match-index-of` / `-highlight` /
  `-highlight-set` / `-highlight-move` / `-choose-match` / `-apply` / `-insert` /
  `-backspace` / `-delete` / `-clear`（写操作全查 `F-DISABLED`）。渲染层新增
  `cs-paint-combobox`：字段底 + 查询文本（空则 placeholder，`CS-TH-MUTED`）+ 聚焦
  竖光标 + 右端 `'v'` 箭头；展开时**只画匹配项**，高亮行用 `CS-TH-ACCENT` 底。
  `cs-measure` 在展开时按**匹配项**里最宽的算宽（收起床宽 6400，展开 9600），
  `cs-layout` 只排匹配项，`cs-hit` 经新的 `cs-hit-child` 把「第 i 个（虚拟）子节点」
  在 combobox 展开时翻译到匹配表——**画的 / 点的 / 量的三者同源**。落点：
  `src/components.no` 的 `CB-M*` / `combobox-*` + `src/cmp-scene.no` 的
  `cs-paint-combobox` / `cs-hit-child` + `tests/cmp-combobox.no`（41 项断言，含
  构造 / 加选项 / 大小写不敏感过滤 / 匹配反查 / 高亮夹紧与移动 / 选中与
  choose-match / apply / 编辑查询 / disabled / 测算与布局 / 渲染与命中）+
  `tests/main-combobox.no` 窗口 demo（水果 + 颜色两个，点字段开关、打字过滤、
  ↑↓ 移高亮、Enter 选中、Esc 收起、`c` 清空、`r` 重置、`q` 退出，900 帧
  `cb1=Banana sel1=1 match1=1 open1=true cb2=Blue sel2=2 open2=false` +
  `combobox render OK`）。坑三条（`ARCHITECTURE.md §5.37`）：**`-> { a; b }` 里的
  分号是注释不是分隔符**——`{ ct-set(...); return }` 会把 `return` 和收尾的 `}` 一起
  注释掉，于是这个 `{` 再不闭合，**整个模块从该行起静默截断**（症状：后半截所有
  顶层名字 `is not defined`，`no fmt` 却不报错），必须拆成两行；nolang **没有前向
  引用**，函数定义必须在使用之前，所以 `combobox-refresh` 要放在整块的最前面；
  插值里不能调函数，`print('n={f(x)}')` 报 `unresolved format field`
- **值域型展示控件补全（阶段43）**：组件目录第 10 / 33 / 67 行分别写着 `C-EMPTY`
  「title, description」、`C-PAGINATION`「page, total」、`C-RATING`「value, max」，
  但命令式侧三者都只有一个构造函数——rating / pagination 连值都没有 API，empty 的
  描述（`CMP-TEXT2`）更是没人画，渲染还落在通用 `rect + text` 兜底里。阶段 43 补：
  `rating-max` / `-value` / `-set`（夹紧 `0..max`，`F-DISABLED` 不动）/ `-cell`
  （星格宽 = 行高 2400）/ `-hit`（命中第几颗星，0 起）；`pagination-total` /
  `-page` / `-clamp` / `-set` / `-prev` / `-next` / `-btn-w` / `-label`（「页/总数」）/
  `-hit`（`-1` 没命中 / `0` 上一页 / `1` 标签 / `2` 下一页）；empty 的描述走
  `CMP-TEXT2`（`cmp-empty` 只收标题，描述由应用 `cmp-set-text2` 给）。槽位沿用既有
  约定：`VALUE` = 当前值，`VALUE2` = 上限 / 满分 / 总页数。渲染层新增
  `cs-paint-rating`（填满的星用组件色、没填的用 `CS-TH-MUTED`，星形用 ASCII `*`——
  同 select 的 `v` / search 的 `x` 一路，不依赖非 ASCII 字形的字体覆盖）、
  `cs-paint-pagination`（左 `<` / 中间「页/总数」/ 右 `>`，到顶 / 到底时对应钮画
  `CS-TH-MUTED`）、`cs-paint-empty`（标题一行 + 描述一行，各在半个矩形里居中），
  `cs-measure` 给三者各自的 intrinsic 尺寸。**`C-PAGINATION` 同时从
  `cs-is-container` 白名单里拿掉**——它的页码按钮是**数据**不是视觉子节点
  （同 `C-SELECT` / `C-COMBOBOX` / `C-TAB` 一路），混进白名单会让「给分页挂真子
  节点」和「虚拟页码」两套语义打架。落点：`src/components.no` 的新段 +
  `src/cmp-scene.no` 的三个 `cs-paint-*` + `tests/cmp-rating.no`（54 项断言：slider
  下限回归 / rating 读写夹紧 / rating 命中 / rating 测算与渲染 / pagination 读写
  夹紧与 label / pagination 命中 / pagination 测算与渲染 / empty 测算与渲染）+
  `tests/main-rating.no` 窗口 demo（点星条设星数、点页码钮翻页、点滑条设值，
  `a` `d` 星数、`z` `x` 翻页、`s` `w` 滑条、`e` 空态描述开关、`r` 重置、`q` 退出，
  900 帧 `slider=40 rating=3/5 page=1/12 label=1/12` + `rating render OK`）。
  顺带修掉一条**真 bug**：`cmp-slider(min,max)` 只把 `min` 写进 `CMP-VALUE`（初值），
  没写 `CMP-VALUE3`（下限真源），而 `slider-value-at` / `slider-set` /
  `cs-paint-leaf` 都读 `VALUE3` 当下限——`min != 0` 时左端点返回 0 而不是 `min`；
  既有测试全拿 `min == 0` 构造，所以一直没暴露。已补 `CMP-VALUE3[h] = min`，
  并把渲染层改走对称读取器 `slider-min` / `slider-max`（`tests/cmp-rating.no`
  的 `t1`–`t8` 就是这条回归）。坑两条：`cs-emit-text-center` 存进 Scene 的是
  **居中后的落点**（`x + (w - tw)/2`）而不是矩形左上角，按矩形坐标去断言颜色会
  全落空；`rating-hit` 的右边界是 `x + max * cell`（星格总宽），不是控件矩形宽 `w`
- **元数据族补全（阶段46）**：组件目录第 58 / 73 / 86 行分别写着 `C-ATTACHMENT`
  「name, size」、`C-CLIPBOARD`「content」、`C-INDEX-PATH`「path segments」，但
  命令式侧三者都只有一个构造函数——name / size / content / 段池都没有 API，渲染
  还落在通用 `rect + text` 兜底里。阶段 46 补：attachment 的 `CMP-TEXT` = 文件名、
  `CMP-VALUE` = 字节数（`att-name` / `att-set-name` / `att-size` / `att-set-size`
  夹紧非负 / `att-size-text` 按 1024 进位出「12 B」/「2 KB」/「1 MB」）；clipboard
  的 `CMP-TEXT` = 内容（`clip-content` / `clip-set-content` / `clip-len`）；
  index-path 的段池 `IP-SEG`（扁平只增）+ 每句柄基址 / 段数（`ip-count` / `ip-seg` /
  `ip-add-seg` / `ip-clear` / `ip-sep`）。渲染层新增 `cs-paint-attachment`（左图标
  方块 + 文件名 + 右端尺寸文案 muted）、`cs-paint-clipboard`（字段底 + 内容 + 右端
  复制方块）、`cs-paint-index-path`（各段 + 「 / 」分隔符 muted），`cs-leaf-size`
  给 clipboard 加 intrinsic（宽 = 文本宽 + 左右内边距 + 间隙 + 复制方块），
  attachment / index-path 因要读 `att-size-text` / 段池而在 `cs-measure` 的兜底
  分支里算（同阶段44 的 `C-ALERT` 理由：`cs-leaf-size` 只收 `(kind, tlen)`，
  没有句柄）。落点：`src/components.no` 的新段 + `src/cmp-scene.no` 的三个
  `cs-paint-*` + `tests/cmp-meta.no`（46 项断言）+ `tests/main-meta.no` 窗口 demo
  （点附件循环尺寸、点剪贴板开关内容、点路径条加段 / 清空，`a` `c` `i` `x` 同效、
  `q` 退出，900 帧 `att-size=2048 clip-len=20 ip-segs=3` + `meta render OK`）
- **输入族补全（阶段47）**：组件目录第 25 / 26 行分别写着 `C-COLOR-PICKER`
  「hue, hex」、`C-DATE-PICKER`「year, month, day」，但命令式侧两者都只有一个
  构造函数——hue / 十六进制 / 年月日都没有 API，渲染还落在通用 `rect + text`
  兜底里。阶段 47 补：color-picker 的 `CMP-COLOR` = 打包色（0xRRGGBBAA）、
  `CMP-VALUE` = hue（`cp-color` / `cp-red` / `cp-green` / `cp-blue` / `cp-alpha`
  + 四个 `cp-set-*`（写任一通道都重算 hue）+ `cp-hue` / `cp-set-hue`（固定
  S=191/255、V=235/255 正算 RGB）+ `cp-hue-of`（RGB 反算 hue）+ `cp-hex`
  出「#RRGGBB」）；date-picker 的 `CMP-VALUE` / `VALUE2` / `VALUE3` = 年 / 月 /
  日（`dp-year` / `dp-month` / `dp-day` + 四个 `dp-set-*` + `dp-set-date`
  按当月天数重夹日、`dp-leap` / `dp-days` / `dp-next-month`、`dp-label`
  出「YYYY-MM-DD」）。渲染层新增 `cs-paint-color-picker`（左色板方块 +
  「#RRGGBB」+ hue 数字 muted）与 `cs-paint-date-picker`（字段底 +
  「YYYY-MM-DD」），两者的 intrinsic 都在 `cs-measure` 的兜底分支里算（同阶段44
  的 `C-ALERT` 理由：`cs-leaf-size` 只收 `(kind, tlen)`，没有句柄）。落点：
  `src/components.no` 的新段 + `src/cmp-scene.no` 的两个 `cs-paint-*` +
  `tests/cmp-picker.no`（50 项断言）+ `tests/main-picker.no` 窗口 demo
  （点取色器循环 hue、点日期翻月，`o` / `d` / `y` 同效、`q` 退出，
  900 帧 `hex=#3BD9EB hue=213 date=2026-11-21` + `picker render OK`）
- **代码 / 主题补全（阶段48）**：组件目录第 72 行给 `C-HIGHLIGHTER` 承诺
  「code, language」、第 80 行给 `C-THEME` 承诺「palette, size, mode」，但命令式侧
  两者都只有一个构造函数——代码 / 语言 / 缩进、主题名 / 模式 / 密度 / 强调色都没有
  API，渲染还落在通用 `rect + text` 兜底里。阶段 48 补：highlighter 的
  `CMP-TEXT` = 代码、`TEXT2` = 语言、`VALUE` = 缩进（`hl-code` / `hl-set-code` /
  `hl-lang` / `hl-set-lang` / `hl-tab` / `hl-set-tab` + `hl-lines` /
  `hl-line-start` / `hl-line-len-b` / `hl-line` / `hl-expand-len` /
  `hl-max-len`）；theme 的 `CMP-TEXT` = 名字、`VALUE` = 模式、`VALUE2` = 密度、
  `CMP-COLOR` = 强调色（`th-name` / `th-set-name` / `th-mode` / `th-set-mode` /
  `th-density` / `th-set-density` / `th-accent` / `th-set-accent` / `th-swatch` /
  `th-mode-name` / `th-bg` / `th-fg` / `th-muted` / `th-swatch-color` /
  `th-swatch-label`）。渲染层新增 `cs-paint-highlighter`（字段底 + 右对齐行号 +
  逐 token 着色 + 右端语言列）与 `cs-paint-theme`（字段底 + 名字 / 模式 + 四块
  色板 + 标签），两者的 intrinsic 都在 `cs-measure` 的兜底分支里算。**行几何与
  着色都是复用**：行切分照抄阶段39 的 `ta-line-*`，着色直接调阶段38 的
  `ed-lex-line`（关键字 accent / 字符串 OK / 注释 muted / 数字 `ED-C-NUM`）。
  落点：`src/components.no` 的新段 + `src/cmp-scene.no` 的两个 `cs-paint-*` +
  `tests/cmp-code.no`（72 项断言）+ `tests/main-code.no` 窗口 demo（点代码块
  循环缩进、点主题卡切亮暗，`c` / `m` / `d` 同效、`q` 退出，900 帧
  `lines=4 max=23 tab=4 theme="midnight" mode=light den=1` + `code render OK`）
- **差异对照补全（阶段49）**：组件目录第 71 行写着 `C-DIFF`「old, new, hunks」，
  但命令式侧只有一个 `cmp-diff()` 构造函数——old / new 都没有 API，hunks 无从
  读出，渲染还落在通用 `rect + text` 兜底里。阶段 49 补：槽位沿用
  `CMP-TEXT` = old、`CMP-TEXT2` = new（`df-old` / `df-set-old` / `df-new` /
  `df-set-new`，写入口尊重 `F-DISABLED`），行级 `df-rows` / `df-row-op`
  （0 上下文 / 1 新增 / 2 删除）/ `df-row-text` / `df-row-old-no` /
  `df-row-new-no`，统计 `df-hunks` / `df-hunk-start` / `df-count-add` /
  `df-count-del` / `df-max-len` / `df-summary`（`'+a -d'`）。算法是**真的
  diff**：`df-split` 按 `'\n'` 切行、`df-lcs` 动态规划求最长公共子序列、
  `df-backtrack` 回溯成行，结果缓存在 `DF-CACHE-*`（句柄 + old + new 三者
  一致才复用）。渲染层新增 `cs-paint-diff`（字段底 + 双列行号槽（旧号右对齐到
  `x+pad+gutter-char-w`、新号右对齐到 `x+pad+gutter`）+ 行级 glyph（上下文空格 /
  `'+'` / `'-'`）+ 文本，颜色按行级别：上下文 FG / 新增 OK / 删除 DANGER），
  intrinsic 在 `cs-measure` 的兜底分支里算（同 `C-HIGHLIGHTER` 理由：那里才有
  句柄）。落点：`src/components.no` 的新 `df-*` 段 + `src/cmp-scene.no` 的
  `cs-paint-diff` + `tests/cmp-diff.no`（67 项断言）+ `tests/main-diff.no`
  窗口 demo（点 diff 块循环三组样例，`0` / `1` / `2` 选样例、`r` 新旧互换、
  `q` 退出，900 帧 `rows=4 hunks=1 +1 -1` + `diff render OK`）
- **图表 / 绘图补全（阶段50）**：组件目录第 65 / 66 行写着 `C-CHART`「series,
  axes」、`C-PLOT`「points, scale」，但命令式侧两者都只有一个构造函数——序列 /
  点数 / 序列名 / 值轴上限 / 数值 / 点数 / 量程 / 点坐标全都没有 API，渲染还落在
  通用 `rect + text` 兜底里。阶段 50 补：chart 走**每句柄定步长的数据池**
  （`CH-VAL` 步长 `CH-STRIDE = 3 序列 × CH-PTS-MAX = 8 点`、`CH-NAME` 步长 3、
  `CH-SN` / `CH-PN` 各一格，`ch-ensure` 按需补格），公开 `ch-series` /
  `ch-set-series`（夹 0..3）/ `ch-points` / `ch-set-points`（夹 0..8）/
  `ch-name` / `ch-set-name` / `ch-max` / `ch-set-max`（`CMP-VALUE2`，构造给的是 0，
  所以 `ch-max` 把 `<= 0` 映射成默认 100）/ `ch-value` / `ch-set-value`（夹 0..max）/
  `ch-total` / `ch-peak`；plot 走 `PL-X` / `PL-Y`（每句柄 `PL-PTS-MAX = 16` 格）+
  `PL-CN` / `PL-SC`，公开 `pl-count` / `pl-set-count`（夹 0..16）/ `pl-scale` /
  `pl-set-scale`（≥1）/ `pl-x` / `pl-y` / `pl-set-x` / `pl-set-y`（夹 ±scale）/
  `pl-min-x` / `pl-max-x` / `pl-min-y` / `pl-max-y`。写操作一律先查 `F-DISABLED`
  并 `ch-ensure` / `pl-ensure` 补格（**这条是实测坑**：新建句柄上第一次写会因
  池未长到该句柄而静默 no-op，读回来还是 0）。渲染层新增 `cs-paint-chart`
  （字段底 + 左轴 / 下轴 + 值轴上限文案 + 分组柱，序列序映射 ACCENT / OK /
  DANGER + x 轴刻度 + 右对齐图例）与 `cs-paint-plot`（字段底 + 过原点两轴 +
  上 `+scale` / 下 `-scale` 文案 + 方块数据点 + 相邻点 L 形连线），intrinsic 在
  `cs-measure` 的兜底分支里算（同 `C-HIGHLIGHTER` / `C-DIFF` 理由：那里才有句柄）。
  **没有线 / 圆图元**，所以点用方块、连线用细矩形拼。落点：`src/components.no` 的
  新 `ch-*` / `pl-*` 段 + `src/cmp-scene.no` 的两个 `cs-paint-*` +
  `tests/cmp-chart.no`（89 项断言）+ `tests/main-chart.no` 窗口 demo（点图表
  循环值轴上限、点绘图循环点数，`c` / `r` / `-` / `+` 同效、`q` 退出，900 帧
  `series=3 points=6 max=100 peak=99 plot-n=5 scale=100` + `chart render OK`）
- **下拉菜单补全（阶段51）**：组件目录第 57 行写着 `C-NATIVE-MENU`「items」，
  命令式侧只有一个构造函数，项数 / 项文案 / 选中项都没有 API，渲染还落在通用
  `rect + text` 兜底里。阶段 51 补：**自绘**下拉菜单（框架没有平台菜单图元，
  按钮 / 弹层都用 rect + text 画，同 chart / plot 的做法）。槽位：`CMP-TEXT` =
  按钮文案、`CMP-VALUE` = 项数、`CMP-VALUE2` = 选中项 + 1（`0` = 未选）、
  `CMP-COLOR` = 强调色，展开态走 `F-OPEN`。数据池 `NM-LABEL` / `NM-SEL` 按
  句柄 × `NM-MAX = 8` 定步长、`NM-CN` 每句柄一格，`nm-ensure` 按需补格。公开
  `nm-count` / `nm-set-count`（夹 0..8，同步 `VALUE`，缩小时清掉越界选中项）/
  `nm-label` / `nm-set-label` / `nm-index` / `nm-set-index`（夹 −1..count−1）/
  `nm-item-off` / `nm-set-item-off` / `nm-open` / `nm-close` / `nm-toggle`。
  写操作一律先查 `F-DISABLED` 并 `nm-ensure` 补格。渲染层 `cs-measure` 新增分支
  （宽 = `2*CS-PAD + max(按钮文案, 各项文案) + 2400`，下限 `CS-MIN-LEAF-W`；
  高 = `CS-BTN-H`，展开再加 `CS-GAP + count*CS-LINE-H`），`cs-paint-menu`
  画字段底按钮 + 文案 + `'v'` / `'^'` 箭头 + 展开时下方弹层（选中项铺 `ACCENT`、
  禁用项 `TRACK` 底 + `MUTED` 文案），`cs-menu-hit(h,px,py)` 返回弹层命中项
  （未展开 / 越界 / 禁用项返回 −1）。落点：`src/components.no` 的新 `nm-*` 段 +
  `src/cmp-scene.no` 的 `cs-measure` 分支 / `cs-paint-menu` / `cs-menu-hit` +
  `tests/cmp-menu.no`（69 项断言）+ `tests/main-menu.no` 窗口 demo（点按钮开 /
  关、点项选中并收起、点别处收起，`m` / `o` / `n` / `p` / `d` / `x` 同效、
  `q` 退出，900 帧 `m1=n4 sel-1 m2=n3` + `menu render OK`）
- **窗口选项补全（阶段52）**：组件目录第 84 行写着 `C-WINDOW-EXT`「window
  options」，是命令式侧最后一个只有构造函数的叶子，也是唯一**真的改窗口本身**的
  组件。阶段 52 补：槽位 `CMP-TEXT` = 标题、`CMP-VALUE` = flags（`1` 可缩放 /
  `2` 全屏 / `4` 置顶 / `8` 边框）、`CMP-VALUE2` = 总开关（`1` = 接管真窗口，
  `0` = 只存状态不动窗口）、`CMP-COLOR` = 强调色。数据池 `WE-TITLE` /
  `WE-FLAGS` / `WE-OP` 每句柄一格、`WE-MIN` / `WE-MAX` / `WE-SIZE` 每句柄两格，
  `we-ensure` 按需补格。公开 `we-title` / `we-set-title`（同步 `TEXT`）/
  `we-flags` / `we-set-flags`（同步 `VALUE`）/ `we-resizable` / `we-set-resizable` /
  `we-fullscreen` / `we-set-fullscreen` / `we-always-on-top` /
  `we-set-always-on-top` / `we-bordered` / `we-set-bordered` / `we-opacity` /
  `we-set-opacity`（夹 0..100）/ `we-min-x` / `we-min-y` / `we-set-min-size` /
  `we-max-x` / `we-max-y` / `we-set-max-size` / `we-w` / `we-h` /
  `we-set-size`（夹 ≥0，`0` = 不覆盖）/ `we-on` / `we-set-on`，写操作一律先查
  `F-DISABLED`。**层依赖是这个阶段的真难点**：`components.no` 不能 `import app.no`
  （`app.no -> cmp-scene -> components` 会成环），所以组件层只留纯状态，12 个 `#{c}`
  FFI 与 `app-window-apply(h)` / `app-window-apply-all()` / `app-window-title()` /
  `app-window-size()` / `app-window-flags()` 全放在 `app.no`，由每帧 `app-frame()`
  统一扫已挂载的面板（谁 `on` 谁生效）。shim 侧新增 `noui_window_set_title` /
  `set_resizable` / `set_min_size` / `set_max_size` / `set_fullscreen` /
  `set_always_on_top` / `set_bordered` / `set_opacity` / `set_size` /
  `get_size` / `get_flags` / `get_title`（SDL3 删了 `SDL_TRUE` / `SDL_FALSE`，
  一律写 `true` / `false`）。渲染层 `cs-measure` 新增分支（宽 = `2*ch-pad() +
  16000` = 18400；高 = `2*ch-pad() + ch-title-h() + 8*CS-LINE-H` = 24000），
  `cs-paint-window-ext` 画字段底 + 标题 + 分隔线 + 8 行状态（标签列 `MUTED`
  左对齐、数值列 `FG` 右对齐，`size` 行在 `0x0` 时显示 `auto`），聚焦时四边
  `ACCENT` 描边。落点：`src/shim/shim.h` / `shim.c` + `src/app.no` +
  `src/components.no` 的新 `we-*` 段 + `src/cmp-scene.no` 的 `cs-measure` 分支 /
  `cs-paint-window-ext` + `tests/cmp-window-ext.no`（90 项断言）+
  `tests/main-window-ext.no` 窗口 demo（`t` / `r` / `f` / `a` / `b` / `o` /
  `=` / `-` / `m` 逐项改真窗口，面板与读回双显示，900 帧后断言真窗口标题 /
  尺寸 / 可缩放位与面板一致 + `win-ext render OK` + `win-ext live OK`）
- **面包屑补全（阶段53）**：组件目录第 30 行写着 `C-BREADCRUMB`「items,
  separator」，命令式侧只有一个构造函数。阶段 53 补：数据池 `BC-ITEM`（扁平只增，
  同 `INP-SG` / `IP-SEG` 的段池思路）+ `BC-SBASE` / `BC-N` / `BC-SEP` 每句柄一格
  （`BC-SEP` 随 `cmp-alloc` 填默认「 / 」，省掉「空串 = 未设置」的二义）。公开
  `bc-count` / `bc-item` / `bc-add-item` / `bc-clear` / `bc-sep` / `bc-set-sep` /
  `bc-last` / `bc-join`，写操作一律先查 `F-DISABLED`。渲染层 `cs-measure` 新增分支
  （宽 = `2*CS-PAD + Σ条目宽 + (n-1)*分隔符宽`，下限 `CS-MIN-LEAF-W`；高 =
  `CS-BTN-H`），`cs-paint-breadcrumb` 按「祖先 / 当前页」两档配色：除最后一项外的
  条目画 `MUTED`，最后一项画 `FG`，分隔符画 `TRACK`。落点：`src/components.no` 的
  新 `bc-*` 段 + `src/cmp-scene.no` 的 `cs-measure` 分支 / `cs-paint-breadcrumb` +
  `tests/cmp-breadcrumb.no`（60 项断言）+ `tests/main-breadcrumb.no` 窗口 demo
  （`a` 追加 / `c` 清空 / `b` 重建 / `s` 换分隔符 / `d` 切换 disabled，收尾重建
  已知三段并逐段核对坐标与配色 + `breadcrumb render OK`）
- **折叠面板补全（阶段58）**：组件目录第 70 行写着 `C-COLLAPSIBLE`「open,
  title」，但命令式侧只有一个 `cmp-collapsible(title)` 构造函数——标题 /
  展开态 / 正文行全都没有 API，而且它原本在 `cs-is-container` 白名单里，没有
  子节点时走通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 54 的 skeleton /
  阶段 55 的 description-list / 阶段 56 的 accordion / 阶段 57 的
  carousel）。目录把 `group_box` 标成「title, children」而 collapsible 只标
  「open, title」，所以正文走数据池而不是视觉子节点。阶段 58 补：数据池
  `CL-LINE`（`[]str`，扁平只增）+ 每句柄基址 `CL-SBASE` / 行数 `CL-N`
  （随 `cmp-alloc` 长），标题走 `CMP-TEXT`，展开态复用既有 `F-OPEN` 位
  （声明式 `dv-on-open` 已经这么编码）。公开 `cl-title` / `cl-set-title` /
  `cl-open` / `cl-set-open` / `cl-expand` / `cl-collapse` / `cl-toggle` /
  `cl-count` / `cl-body-line` / `cl-add-body` / `cl-set-body-line` /
  `cl-clear`，写操作先查 `F-DISABLED`。渲染层把它从 `cs-is-container`
  白名单里拿掉，`cs-measure` 新增分支（收起高 = `2*CS-PAD + CS-BTN-H`；
  展开再加 `N*CS-LINE-H`；宽 = `2*CS-PAD + max(展开符 800 + 间隙 800 +
  标题, 最长正文行)`，下限 6400），`cs-paint-collapsible` 画 FIELD 底 +
  头部「展开符（`v` / `>`，ACCENT）+ 标题（FG）」+ 展开时 TRACK 分隔线 +
  N 行正文（MUTED）。落点：`src/components.no` 的新 `cl-*` 段 +
  `src/cmp-scene.no` 的白名单移除 / `cs-measure` 分支 /
  `cs-paint-collapsible` + `cs-paint-leaf` 一行路由 +
  `tests/cmp-collapsible.no`（65 项断言）+ `tests/main-collapsible.no`
  窗口 demo（`e` 展开 / `c` 收起 / `t` 切换 / `a` 加正文行 / `r` 重建 /
  `d` 切换 disabled，收尾重建已知两行并按 `cs-rect(cl)` 反推头部 / 分隔线 /
  正文坐标逐项核对 + `collapsible render OK`）
- **标题容器补全（阶段59）**：组件目录第 69 行写着 `C-GROUP-BOX`「title,
  children」，命令式侧只有 `cmp-group-box(title)` 构造函数——标题读写没有
  API，而且它虽有 `children` 却走通用容器分支，标题被当成整块矩形里的居中
  文字（同阶段 58 之前的 collapsible）。目录把 `collapsible` 标成「open,
  title」而 `group_box` 标「title, children」，所以 group-box 是**真容器**：
  标题走 `CMP-TEXT`，子节点是视觉节点，`cs-is-container` 白名单**保留**。
  阶段 59 补：`gb-title` / `gb-set-title`（写先查 `F-DISABLED`）+
  `gb-title-h()`（标题行高 4000，与 `CS-BTN-H` 同高）。渲染层抽三个辅助
  函数复用通用容器逻辑——`cs-measure-flow`（内容区尺寸：横向宽求和 / 高取
  最大，纵向宽取最大 / 高求和）、`cs-layout-flow`（把子节点排进给定矩形，
  含 `cs-grow` 分剩余空间与 `cs-aend` / `cs-acenter` 交叉轴对齐）、
  `cs-layout-overlay`（锚定浮层），通用容器分支改为调用它们，避免 120 行
  重复。`cs-measure` 新增 group-box 分支（宽 = `2*CS-PAD + max(标题宽,
  内容区宽)`，下限 `CS-MIN-LEAF-W`；高 = `2*CS-PAD + 标题行 4000`，有子
  节点再加 `间隙 800 + 内容区高`，下限 `CS-BTN-H`），`cs-layout` 把
  「内容区」当矩形重排一次（后跑的赢，同 scroll 的套路），`cs-paint` 的
  容器守卫放开到「没子节点也画面板」并叠标题（FG）+ TRACK 分隔线——修掉了
  「无子节点的 group-box 掉进 `cs-paint-leaf` 兜底，画成一个整块矩形 +
  居中文本」的真实缺陷。落点：`src/components.no` 的新 `gb-*` 段 +
  `src/cmp-scene.no` 的三个辅助函数 / 白名单保留 / `cs-measure` 分支 /
  `cs-layout` 分支 / `cs-paint` 分支 + `tests/cmp-group-box.no`
  （38 项断言）+ `tests/main-group-box.no` 窗口 demo（`t` 换标题 /
  `a` 加子节点 / `r` 重建 / `h` 横纵向切换 / `d` 切换 disabled，收尾先
  钉横向核对子节点同行与 gap，再重建默认按 `cs-rect(gb)` 反推标题 /
  分隔线 / 子节点坐标逐项核对 + `group-box render OK`）
- **历史条目补全（阶段60）**：组件目录第 38 行写着 `C-HISTORY`「entries,
  index」，但命令式侧只有一个 `cmp-history()` 构造函数——条目 / 当前下标全都没
  有 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时走通用兜底画成
  一个 0×0 的 FIELD 矩形（同阶段 57 的 carousel）。条目是**数据**不是视觉子节
  点，阶段 60 补：数据池 `HST-ENTRY`（`[]str`，扁平只增）+ 每句柄基址
  `HST-SBASE` / 条数 `HST-N`（随 `cmp-alloc` 长），当前下标走 `CMP-VALUE`
  （越界回落 0）。公开 `hst-count` / `hst-entry` / `hst-add` / `hst-set-entry` /
  `hst-index` / `hst-set-index` / `hst-jump` / `hst-back` / `hst-forward` /
  `hst-clear`，写操作先查 `F-DISABLED`；`hst-back` / `hst-forward` 夹紧在
  `[0, n-1]`（历史不是循环的，与 carousel 的环绕语义不同）。渲染层把它从
  `cs-is-container` 白名单里拿掉，`cs-measure` 新增分支（宽 = `2*CS-PAD +
  标记条 800 + 间隙 800 + 最长条目文案`，下限 6400；高 = `2*CS-PAD +
  N*CS-LINE-H + (N-1)*CS-SEP-H`，下限 `CS-BTN-H`），`cs-paint-history` 画
  FIELD 底 + 当前行 ACCENT 标记条 + FG 文本、其余行 TRACK 标记条 + MUTED 文本、
  行间 TRACK 分隔线。落点：`src/components.no` 的新 `hst-*` 段 +
  `src/cmp-scene.no` 的白名单移除 / `cs-measure` 分支 / `cs-paint-history` +
  `cs-paint-leaf` 一行路由 + `tests/cmp-history.no`（72 项断言）+
  `tests/main-history.no` 窗口 demo（`a` 追加 / `b` 后退 / `f` 前进 /
  `j` 跳第 0 条 / `r` 重建 / `d` 切换 disabled，收尾重建默认三条并按
  `cs-rect(hs)` 反推标记条 / 文本 / 分隔线坐标逐项核对 + `history render OK`）
- **对象检查器补全（阶段61）**：组件目录第 55 行写着 `C-INSPECTOR`「target,
  fields」，但命令式侧只有一个 `cmp-inspector()` 构造函数——目标名 / 字段全都没
  有 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时走通用兜底画成
  一个 0×0 的 FIELD 矩形（同阶段 55 的 description-list / 阶段 60 的 history）。
  字段是**数据**不是视觉子节点，阶段 61 补：目标名走 `CMP-TEXT`（同 group-box
  的标题），字段池 `IN-LAB` / `IN-VAL`（`[]str`，扁平只增）+ 每句柄基址
  `IN-SBASE` / 字段数 `IN-N`（随 `cmp-alloc` 长）。公开 `in-target` /
  `in-set-target` / `in-count` / `in-label` / `in-value` / `in-add` /
  `in-set-label` / `in-set-value` / `in-clear`，写操作先查 `F-DISABLED`。
  渲染层把它从 `cs-is-container` 白名单里拿掉，`cs-measure` 新增分支（宽 =
  `2*CS-PAD + 标记条 800 + 间隙 800 + max(目标名宽, 最长标签 + 间隙 + 最长值)`，
  下限 6400；高 = `2*CS-PAD + 目标行 CS-LINE-H + N*CS-LINE-H +
  (N-1)*CS-SEP-H`，下限 `CS-BTN-H`），`cs-paint-inspector` 画 FIELD 底 +
  目标行「ACCENT 标记条 + FG 目标名」+ 字段行「MUTED 标签 + FG 值」+ 行间
  TRACK 分隔线。落点：`src/components.no` 的新 `in-*` 段 + `src/cmp-scene.no`
  的白名单移除 / `cs-measure` 分支 / `cs-paint-inspector` / `cs-paint-leaf`
  一行路由 + `tests/cmp-inspector.no`（67 项断言）+ `tests/main-inspector.no`
  窗口 demo（`a` 追加字段 / `t` 换目标名 / `e` 清空字段 / `r` 重建 /
  `d` 切换 disabled，收尾重建默认并按 `cs-rect(ins)` 反推标记条 / 目标 /
  字段 / 分隔线坐标逐项核对 + `inspector render OK`）
- **消息流补全（阶段62）**：组件目录第 48 行写着 `C-MESSAGE-SCROLLER`
  「messages, scroll」，但命令式侧只有一个 `cmp-message-scroller()` 构造函数
  ——消息 / 「输入中」全都没有 API，而且它原本在 `cs-is-container` 白名单里，
  没有子节点时走通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 60 的 history /
  阶段 61 的 inspector）。消息是**数据**不是视觉子节点，阶段 62 补：消息池
  `MS-MSG` / `MS-AUTH`（`[]str`，扁平只增）+ 每句柄基址 `MS-SBASE` /
  条数 `MS-N`（随 `cmp-alloc` 长），「输入中」走 `CMP-VALUE`（0 / 1，负数
  归 0）。公开 `ms-count` / `ms-text` / `ms-author` / `ms-add` /
  `ms-set-text` / `ms-set-author` / `ms-clear`（连输入中一起清）/
  `ms-typing` / `ms-set-typing`，写操作先查 `F-DISABLED`。渲染层把它从
  `cs-is-container` 白名单里拿掉，`cs-measure` 新增分支（宽 = `2*CS-PAD +
  max(最长作者, 最长正文)`，下限 6400；高 = `2*CS-PAD + N*2*CS-LINE-H +
  (N-1)*CS-SEP-H +（输入中 ? CS-SEP-H + CS-LINE-H : 0）`，下限 `CS-BTN-H`），
  `cs-paint-message-scroller` 画 FIELD 底 + 作者 MUTED + 正文 FG + 条间
  TRACK 分隔线，输入中时末尾再补一条分隔线 + 「typing...」ACCENT。落点：
  `src/components.no` 的新 `ms-*` 段 + `src/cmp-scene.no` 的白名单移除 /
  `cs-measure` 分支 / `cs-paint-message-scroller` / `cs-paint-leaf` 一行
  路由 + `tests/cmp-message-scroller.no`（63 项断言）+
  `tests/main-message-scroller.no` 窗口 demo（`a` 追加消息 / `t` 切换输入中 /
  `c` 清空 / `r` 重建 / `d` 切换 disabled，收尾重建默认并按
  `cs-rect(ms)` 反推作者行 / 正文行 / 分隔线坐标逐项核对 +
  `message-scroller render OK`）
- **状态条补全（阶段63）**：组件目录第 36 行写着 `C-STATUS-BAR`
  「segments」，但命令式侧只有一个 `cmp-status-bar()` 构造函数——分段全都没
  有 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时走通用兜底
  画成一个 0×0 的 FIELD 矩形（同阶段 60 的 history / 阶段 61 的 inspector /
  阶段 62 的 message-scroller）。分段是**数据**不是视觉子节点，阶段 63 补：
  分段池 `SB-SEG`（`[]str`，扁平只增）+ 每句柄基址 `SB-SBASE` / 段数
  `SB-N`（随 `cmp-alloc` 长）。公开 `sb-count` / `sb-seg` / `sb-add` /
  `sb-set-seg` / `sb-clear`，写操作先查 `F-DISABLED`。渲染层把它从
  `cs-is-container` 白名单里拿掉，`cs-measure` 新增分支（宽 = `2*CS-PAD +
  Σ 段文案宽 + (N-1)*CS-SEP-H`，下限 6400；高固定 `CS-BTN-H`），
  `cs-paint-status-bar` 画 FIELD 底 + 段 FG 文案 + 段间 TRACK 竖分隔条
  （细条只有 `CS-BTN-H` 高，文字垂直居中）。落点：`src/components.no` 的
  新 `sb-*` 段 + `src/cmp-scene.no` 的白名单移除 / `cs-measure` 分支 /
  `cs-paint-status-bar` / `cs-paint-leaf` 一行路由 +
  `tests/cmp-status-bar.no`（48 项断言）+ `tests/main-status-bar.no`
  窗口 demo（`a` 追加段 / `t` 改某段 / `c` 清空 / `r` 重建 /
  `d` 切换 disabled，收尾重建默认并按 `cs-rect(sb)` 反推段 / 竖条坐标
  逐项核对 + `status-bar render OK`）
- **弹层补全（阶段64）**：组件目录第 42 行写着 `C-POPOVER`
  「open, anchor, content」，但命令式侧只有一个 `cmp-popover()` 构造函数——
  开合 / 锚定边 / 标题 / 正文全都没有 API，而且它原本在 `cs-is-container`
  白名单里，没有子节点时走通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 61 的
  inspector / 阶段 62 的 message-scroller / 阶段 63 的 status-bar）。正文行是
  **数据**不是视觉子节点，阶段 64 补：正文行池 `PV-LINE`（`[]str`，扁平只增）
  + 每句柄基址 `PV-SBASE` / 行数 `PV-N`（随 `cmp-alloc` 长）；开合走
  `CMP-VALUE`（负数归 0），锚定边 0..3 走 `CMP-VALUE2`。公开 `pv-open` /
  `pv-set-open` / `pv-side` / `pv-set-side` / `pv-title` / `pv-set-title` /
  `pv-count` / `pv-line` / `pv-add` / `pv-set-line` / `pv-clear`，写操作先查
  `F-DISABLED`。渲染层把它从 `cs-is-container` 白名单里拿掉，`cs-measure`
  新增分支（关闭 → `CS-MIN-LEAF-W` × `CS-BTN-H`；展开 → 宽 = `2*CS-PAD +
  箭头 800 + 间隙 800 + max(标题宽, 最长正文行)`，下限 6400，高 = `2*CS-PAD +
  标题行 +（有标题且有正文 ? CS-SEP-H : 0）+ N*CS-LINE-H`，下限 `CS-BTN-H`），
  `cs-paint-popover` 画 FIELD 底 + 按 `side` 贴边的 800×800 ACCENT 箭头方块 +
  标题 FG + 条件 TRACK 分隔线 + N 行正文 MUTED（关闭时一笔画不出）。落点：
  `src/components.no` 的新 `pv-*` 段 + `src/cmp-scene.no` 的白名单移除 /
  `cs-measure` 分支 / `cs-paint-popover` / `cs-paint-leaf` 一行路由 +
  `tests/cmp-popover.no`（62 项断言）+ `tests/main-popover.no`
  窗口 demo（`o` 开合 / `s` 轮换锚定边 / `a` 追加正文行 / `t` 改标题 /
  `l` 改首行 / `c` 清空 / `r` 重建 / `d` 切换 disabled，收尾重建默认并按
  `cs-rect(pv)` 反推面板 / 箭头 / 标题 / 分隔线 / 正文坐标逐项核对 +
  `popover render OK`）
- **问卷补全（阶段65）**：组件目录第 62 行写着 `C-QUESTIONNAIRE`
  「questions container」，但命令式侧只有一个 `cmp-questionnaire()`
  构造函数——题池 / 必答 / 进度全都没有 API，而且它原本在 `cs-is-container`
  白名单里，没有子节点时走通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 61 的
  inspector / 阶段 62 的 message-scroller / 阶段 63 的 status-bar /
  阶段 64 的 popover）。题目是**数据**不是视觉子节点，阶段 65 补：三个严格
  同步增长的池 `QA-PROMPT []str` / `QA-ANS []str` / `QA-REQ []i64`（扁平只增，
  所以基址只记一个）+ 每句柄基址 `QA-SBASE` / 题数 `QA-N`（随 `cmp-alloc`
  长）。公开 `qa-count` / `qa-prompt` / `qa-answer` / `qa-required` /
  `qa-answered`（答案非空的题数）/ `qa-progress`（百分比，无题 0）/
  `qa-complete`（必答题是否都作答）+ `qa-add` / `qa-set-prompt` /
  `qa-set-answer` / `qa-set-required` / `qa-clear`，写操作先查
  `F-DISABLED`。渲染层把它从 `cs-is-container` 白名单里拿掉，`cs-measure`
  新增分支（宽 = `2*CS-PAD + max(题干宽, 答案宽)`，下限 6400；高 =
  `2*CS-PAD + N*2*CS-LINE-H + (N-1)*qa-gap`，下限 `CS-BTN-H`），
  `cs-paint-questionnaire` 画 FIELD 底 + 每题「必答 TRACK 小方块标记 +
  题干 FG」一行、「答案 ACCENT」一行，题间留 `qa-gap`。落点：
  `src/components.no` 的新 `qa-*` 段 + `src/cmp-scene.no` 的白名单移除 /
  `cs-measure` 分支 / `cs-paint-questionnaire` / `cs-paint-leaf` 一行路由 +
  `tests/cmp-questionnaire.no`（63 项断言）+ `tests/main-questionnaire.no`
  窗口 demo（`a` 追加题 / `t` 改第 0 题题干 / `w` 写清第 0 题答案 /
  `m` 切换必答 / `c` 清空 / `r` 重建 / `d` 切换 disabled，收尾重建默认并按
  `cs-rect(qa)` 反推面板 / 必答标记 / 题干 / 答案坐标逐项核对 +
  `questionnaire render OK`）
- **可搜索列表补全（阶段66）**：组件目录第 85 行写着 `C-SEARCHABLE-LIST`
  「query, items, filtered」，但命令式侧只有一个 `cmp-searchable-list()`
  构造函数——条目 / 查询 / 过滤 / 高亮全都没有 API，而且它原本在
  `cs-is-container` 白名单里，没有子节点时走通用兜底画成 0×0 的 FIELD 矩形。
  阶段 66 补：条目标签走扁平池 `SL-ITEM []str` + 每句柄基址 `SL-SBASE` /
  条数 `SL-N`；过滤结果另开一张扁平池 `SL-MATCH []i64`（存条目下标）+
  每句柄 `SL-MBASE` / `SL-MN`；高亮 `SL-CUR`（-1 = 没有）——六个 per-handle
  池都随 `cmp-alloc` 长，`SL-CUR` 推 -1。查询串直接复用 `CMP-TEXT[h]`
  （同 combobox）。公开 `sl-pad=1200` / `sl-gap=800` / `sl-min-w=6400` +
  `sl-count` / `sl-item` / `sl-add` / `sl-set-item` / `sl-clear` /
  `sl-query` / `sl-set-query` / `sl-refresh` / `sl-match-count` /
  `sl-match` / `sl-highlight` / `sl-selected` / `sl-select` /
  `sl-select-next` / `sl-select-prev`，写操作先查 `F-DISABLED`。
  匹配规则：查询空 = 全选；否则标签 `to-lower().contains(查询 to-lower)`。
  渲染层把它从 `cs-is-container` 白名单里拿掉，`cs-measure` 新增分支
  （宽 = `2*CS-PAD + max(查询串宽, 最长匹配标签)`，下限 6400；高 =
  `2*CS-PAD + CS-LINE-H + (有匹配 ? CS-SEP-H + N*CS-LINE-H : 0)`），
  `cs-paint-searchable-list` 画 FIELD 底 + 查询行 FG + TRACK 分隔线 +
  N 行标签 FG，高亮行先铺一条 TRACK 整行底。落点：`src/components.no`
  的新 `sl-*` 段 + `src/cmp-scene.no` 的白名单移除 / `cs-measure` 分支 /
  `cs-paint-searchable-list` / `cs-paint-leaf` 一行路由 +
  `tests/cmp-searchable-list.no`（84 项断言）+ `tests/main-searchable-list.no`
  窗口 demo（`a` 追加条目 / `f` 轮换查询串 / `n`、`p` 上下移动高亮 /
  `c` 清空 / `r` 重建 / `d` 切换 disabled，收尾按 `cs-rect(sl)` 反推
  面板 / 查询行 / 分隔线 / 四行条目坐标逐项核对 + `searchable-list render OK`）
- **标题栏补全（阶段67）**：组件目录第 73 行写着 `C-TITLE-BAR`
  「title, buttons」，但命令式侧只有一个 `cmp-title-bar(title)` 构造函数——
  按钮全都没有 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时走
  通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 63 的 status-bar /
  阶段 66 的 searchable-list）。标题本身复用 `CMP-TEXT[h]`，按钮是**数据**
  不是视觉子节点，阶段 67 补：扁平只增的 `TTB-BTN []str` + 每句柄基址
  `TTB-SBASE` / 按钮数 `TTB-N`（随 `cmp-alloc` 长）。公开 `tb-pad=1200` /
  `tb-gap=800` / `tb-btn-pad=800` / `tb-head-h=4000` 四个几何常量 +
  `tb-count` / `tb-title` / `tb-set-title` / `tb-button` / `tb-add`（返回插入
  下标）/ `tb-set-button` / `tb-clear`，写操作先查 `F-DISABLED`。渲染层把它从
  `cs-is-container` 白名单里拿掉，`cs-measure` 新增分支（宽 =
  `2*tb-pad + 标题宽 + (有按钮 ? tb-gap + Σ(按钮文案宽+2*tb-btn-pad) +
  (N-1)*tb-gap : 0)`，下限 6400；高 = `2*tb-pad + tb-head-h`，下限
  `CS-BTN-H`），`cs-paint-title-bar` 画 FIELD 底 + 左标题 FG（垂直居中）+
  右端一排 TRACK 按钮盒 + FG 文案。落点：`src/components.no` 的新 `tb-*` 段 +
  `src/cmp-scene.no` 的白名单移除 / `cs-measure` 分支 /
  `cs-paint-title-bar` / `cs-paint-leaf` 一行路由 +
  `tests/cmp-title-bar.no`（69 项断言）+ `tests/main-title-bar.no`
  窗口 demo（`a` 追加按钮 / `b` 改第 0 个按钮 / `t` 改标题 / `c` 清空按钮 /
  `r` 重建 / `d` 切换 disabled，收尾按 `cs-rect(tb)` 反推面板 / 槽顶 /
  文本顶 / 整排按钮坐标逐项核对 + `title-bar render OK`）
- **工具栏补全（阶段68）**：组件目录第 72 行写着 `C-TOOLBAR`
  「items」，但命令式侧只有一个 `cmp-toolbar()` 构造函数——条目和当前项
  全都没有 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时走
  通用兜底画成一个 0×0 的 FIELD 矩形。条目是**数据**不是视觉子节点，
  阶段 68 补：扁平只增的 `TLB-ITEM []str` + 每句柄基址 `TLB-SBASE` /
  条目数 `TLB-N` / 当前选中 `TLB-CUR`（随 `cmp-alloc` 长，`TLB-CUR`
  推 −1）。公开 `tlb-pad=1200` / `tlb-gap=800` / `tlb-chip-pad=800` /
  `tlb-bar-h=4000` 四个几何常量 + `tlb-count` / `tlb-item` / `tlb-add`
  （返回插入下标，且**首次有条目时自动高亮第 0 项**）/ `tlb-set-item` /
  `tlb-clear`（同时把选中复位 −1）/ `tlb-selected` / `tlb-select`
  （越界夹紧到最近一端）/ `tlb-select-next` / `tlb-select-prev`
  （两端回绕），写操作先查 `F-DISABLED`。渲染层把它从 `cs-is-container`
  白名单里拿掉，`cs-measure` 新增分支（宽 = `2*tlb-pad + Σ(文案宽 +
  2*tlb-chip-pad) + (N-1)*tlb-gap`，下限 6400；高 = `2*tlb-pad +
  tlb-bar-h`，下限 `CS-BTN-H`），`cs-paint-toolbar` 画 FIELD 底 +
  一条横排 chip（未选中 TRACK 盒、当前项 ACCENT 盒，文案一律 FG
  垂直居中）。落点：`src/components.no` 的新 `tlb-*` 段 +
  `src/cmp-scene.no` 的白名单移除 / `cs-measure` 分支 /
  `cs-paint-toolbar` / `cs-paint-leaf` 一行路由 +
  `tests/cmp-toolbar.no`（74 项断言）+ `tests/main-toolbar.no`
  窗口 demo（`a` 追加条目 / `n` `p` 上下项 / `x` 改第 0 项 / `c` 清空 /
  `r` 重建 / `d` 切换 disabled，收尾按 `cs-rect(tl)` 反推面板 / 槽顶 /
  文本顶 / 每个 chip 盒左缘逐项核对 + `toolbar render OK`）
- **侧栏补全（阶段69）**：组件目录第 69 行写着 `C-SIDEBAR`
  「groups, collapsed」，但命令式侧只有一个 `cmp-sidebar()` 构造函数——
  分组 / 条目 / 折叠位全都没有 API，而且它原本在 `cs-is-container` 白名单里，
  没有子节点时走通用兜底画成一个 0×0 的 FIELD 矩形。分组和条目是**数据**
  不是视觉子节点，阶段 69 补：组池 `SDB-GROUP []str`（扁平只增）+ 每句柄
  基址 `SDB-GSBASE` / 组数 `SDB-GNC`；条目池 `SDB-ITEM []str`（扁平只增）
  配一条平行的「所属组」`SDB-ITOG []i64` + 每句柄基址 `SDB-ISBASE` /
  条目数 `SDB-IN`（往任意组追加条目都不用搬移数组）；折叠位每句柄
  `SDB-COLL`（**五个 per-handle 池都随 `cmp-alloc` 长并 `.push(0)`**）。公开
  `sdb-pad=1200` / `sdb-gap=800` / `sdb-indent=1600` / `sdb-line-h=2400`
  四个几何常量 + `sdb-group-count` / `sdb-group` / `sdb-add-group`（返回插入
  下标）/ `sdb-set-group` / `sdb-clear-groups` / `sdb-item-count` /
  `sdb-item` / `sdb-item-group`（越界 −1）/ `sdb-add-item`（组号越界返回
  −1 且不追加）/ `sdb-set-item` / `sdb-clear-items` / `sdb-clear` /
  `sdb-collapsed` / `sdb-set-collapsed` / `sdb-group-size`，写操作先查
  `F-DISABLED`。渲染层把它从 `cs-is-container` 白名单里拿掉，`cs-measure`
  新增分支（宽 = `2*sdb-pad + max(组头宽, 未折叠时条目宽+sdb-indent)`，
  下限 6400；高 = `2*sdb-pad + Σ_g(sdb-line-h + 展开时该组条目数*sdb-line-h)
  + (N-1)*sdb-gap`，下限 `CS-BTN-H`），`cs-paint-sidebar` 画 FIELD 底 +
  组头 MUTED + 展开时属于该组的条目 FG（缩进 `sdb-indent`），组间留
  `sdb-gap`。落点：`src/components.no` 的新 `sdb-*` 段 + `src/cmp-scene.no`
  的白名单移除 / `cs-measure` 分支 / `cs-paint-sidebar` /
  `cs-paint-leaf` 一行路由 + `tests/cmp-sidebar.no`（94 项断言）+
  `tests/main-sidebar.no` 窗口 demo（`a` 往最后一组追加条目 / `g` 新增一组 /
  `i` 往第 0 组追加 / `t` 改第 0 组标题 / `f` 切换折叠 / `c` 清空 /
  `r` 重建 / `d` 切换 disabled，收尾按 `cs-rect(sd)` 反推面板 / 组头 /
  条目坐标逐项核对 + `sidebar render OK`）
- **抽屉面板补全（阶段70）**：组件目录第 90 行写着 `C-SHEET`
  「open, side, title」，但命令式侧只有一个 `cmp-sheet(title)` 构造函数——
  展开位 / 停靠边 / 标题全都没有 API，而且它原本在 `cs-is-container`
  白名单里，没有子节点时走通用兜底画成一个 0×0 的 FIELD 矩形。阶段 70 补：
  每句柄展开位 `SHT-OPEN []i64` + 停靠边 `SHT-SIDE []i64`（side: 0=左
  1=右 2=上 3=下），**两个池都随 `cmp-alloc` 长并 `.push(0)`**；标题仍走
  `CMP-TEXT[h]`，另加看 `F-DISABLED` 的 `sht-title` / `sht-set-title`。
  公开 `sht-pad=1200` / `sht-gap=800` / `sht-bar-w=1200` /
  `sht-min-w=2400` / `sht-body-h=8000` + `sht-open` / `sht-set-open` /
  `sht-show` / `sht-hide` / `sht-toggle` / `sht-side` / `sht-set-side`
  （越界夹到 [0,3]）。渲染层把它从 `cs-is-container` 白名单里拿掉，
  `cs-measure` 新增分支（宽 = `2*sht-pad + max(标题宽, sht-min-w)`，下限
  6400；高 = `2*sht-pad + CS-LINE-H`，展开再加 `sht-body-h`，下限
  `CS-BTN-H`），`cs-paint-sheet` 画 FIELD 底 + 停靠边一条 ACCENT 抓杆 +
  标题（展开 FG、收起 MUTED，停靠左侧时给抓杆让位）。落点：
  `src/components.no` 的新 `sht-*` 段 + `src/cmp-scene.no` 的白名单移除 /
  `cs-measure` 分支 / `cs-paint-sheet` / `cs-paint-leaf` 一行路由 +
  `tests/cmp-sheet.no`（66 项断言）+ `tests/main-sheet.no` 窗口 demo
  （`o` 切换展开 / `s` 轮换停靠边 / `t` 改标题 / `d` 切换 disabled /
  `r` 重置默认，收尾按 `cs-rect(sh)` 反推面板 / 抓杆 / 标题坐标逐项核对
  + `sheet render OK`）
- **样式文本节点补全（阶段71）**：组件目录第 79 行写着 `C-TEXT`
  「styled text runs」，但命令式侧只有一个 `cmp-text-node(text)` 构造函数——
  片段池 / 段色 / 段数全都没有 API。片段是**数据**不是视觉子节点，阶段 71 补：
  片段文案池 `TXN-RUN []str` + 平行片段色池 `TXN-COL []i64`（扁平只增，`-1`
  = 继承组件自身 `CMP-COLOR[h]`；另有关键字强调色常量
  `INP-C-KW = 0x4A90E2FF`）+ 每句柄基址 `TXN-SBASE` / 段数 `TXN-N`
  （**四个 per-handle 池都随 `cmp-alloc` 长并 `.push(0)`**）。公开
  `txn-count` / `txn-run-text`（越界空串）/ `txn-run-color`（越界 −1）/
  `txn-add`（返回插入下标）/ `txn-set-run`（越界写不影响）/ `txn-clear`，
  写操作先查 `F-DISABLED`。渲染层 `cs-measure` 新增分支（宽 =
  `Σ cs-text-w(片段) + 2*CS-PAD`，无片段退回标题宽，下限 6400；高 =
  `CS-LINE-H`），新增 `cs-paint-text-node`：没有片段时一条 `cmp-text(h)`
  走 `cs-emit-text-align`，与补全前行为完全一致；有片段时按
  `A-LEFT/A-CENTER/A-RIGHT` 求起点后逐段发文本指令，片段色 `-1` 回落到
  组件色，文字垂直居中。落点：`src/components.no` 的新 `txn-*` 段 +
  `src/cmp-scene.no` 的 `cs-measure` 分支 / `cs-paint-text-node` /
  `cs-paint-leaf` 一行路由 + `tests/cmp-text-node.no`（60 项断言）+
  `tests/main-text-node.no` 窗口 demo（`a` 追加片段 / `l` 轮换对齐 /
  `x` 改第 1 段 / `c` 清空片段 / `r` 重建 / `d` 切换 disabled，收尾按
  `cs-rect(tx)` 反推每段起点与配色逐项核对 + `text-node render OK`）
- **尺寸约束盒补全（阶段72）**：组件目录第 81 行写着 `C-SIZING`
  「width, height, min/max」，但命令式侧只有一个 `cmp-sizing()` 构造函数——
  目标 / 下限 / 上限全都没有 API。它是**容器**（留在 `cs-is-container` 白名单里），
  内容只是没指定目标时的默认值。六个 per-handle 池 `SZG-W` / `SZG-H`（目标，
  0 = 跟随内容）/ `SZG-MINW` / `SZG-MINH`（下限，0 = 无）/ `SZG-MAXW` /
  `SZG-MAXH`（上限，0 = 不限），**都随 `cmp-alloc` 长并 `.push(0)`**；公开
  `szg-w/-h/-minw/-minh/-maxw/-maxh` 六个 getter +
  `szg-set-size` / `szg-set-min` / `szg-set-max` / `szg-reset`（写操作先查
  `F-DISABLED`）+ 纯夹紧函数 `szg-clamp`（**先上限后下限，冲突时下限优先**）。
  渲染层 `cs-measure` 新增分支（排在通用容器分支**之前**：先算内容盒，再套
  目标 / 下限 / 上限，最后叶子下限兜底），`cs-layout` 同步做同语义夹紧并把
  `cmp-sw/sh` 挪到最后覆盖（与 measure 末尾一致），`cs-paint` 把 `C-SIZING`
  折进通用容器臂（空盒也画面板）并补四边 `CS-SEP-H` 厚 TRACK 细框。落点：
  `src/components.no` 的新 `szg-*` 段 + `src/cmp-scene.no` 的 `cs-measure` /
  `cs-layout` / `cs-paint` 三处 + `tests/cmp-sizing.no`（64 项断言）+
  `tests/main-sizing.no` 窗口 demo（`1`/`2` 两套目标 / `a`/`z` 加宽缩窄 /
  `m`/`x` 轮换下限上限 / `d` 切换 disabled / `r` 重建，收尾按 `cs-rect(box)`
  反推面板 / 四边框 / 子标签坐标逐项核对 + `sizing render OK`）
- **基础样式容器补全（阶段73）**：组件目录第 82 行写着 `C-STYLED`
  「base style container」，但命令式侧只有一个 `cmp-styled()` 构造函数——
  底色 / 边框都没有 API。它是**容器**（留在 `cs-is-container` 白名单里），
  给子树提供一层可覆写的「底子」。三个 per-handle 池 `STY-BG`（底色，
  -1 = 继承组件自身 `CMP-COLOR[h]`）/ `STY-BC`（边框色，-1 = 不画）/
  `STY-BW`（边框厚度，0 = 不画；负数夹到 0），**都随 `cmp-alloc` 长并
  `.push(-1/-1/0)`**；公开 `sty-bg` / `sty-border` / `sty-border-w` 三个
  getter + `sty-set-bg` / `sty-set-border` / `sty-set-border-w` /
  `sty-reset`（写操作先查 `F-DISABLED`）。渲染层不加新分支：通用容器臂把
  面板色换成 `STY-BG`（-1 不动，空盒也画面板），装饰位补四条 `STY-BW`
  厚 `STY-BC` 边框（色或厚任一为「不画」就整组跳过）。落点：
  `src/components.no` 的新 `sty-*` 段 + `src/cmp-scene.no` 的 `cs-paint`
  两处 + `tests/cmp-styled.no`（51 项断言）+ `tests/main-styled.no`
  窗口 demo（`b`/`c`/`w` 轮换底色 / 边框色 / 厚度、`d` 切换 disabled、
  `r` 重置，收尾按 `cs-rect(box)` 反推面板 / 四边框 / 子标签坐标逐项核对
  + `styled render OK`）
- **扫光占位补全（阶段74）**：组件目录第 92 行写着 `C-SHIMMER`
  「duration」，但命令式侧只有一个 `cmp-shimmer()` 构造函数——周期 / 带宽 /
  高光色 / 相位全都没有 API。相位沿用既有槽位 `CMP-VALUE[h]`（0..100，0 = 不
  扫），另加三个 per-handle 池 `SHM-DUR`（周期 ms，0 = 默认 1200）/
  `SHM-BAND`（高光带宽百分比 0..100，0 = 默认 30）/ `SHM-COL`（−1 = 回落主题
  `CS-TH-MUTED`），**都随 `cmp-alloc` 长并 `.push(0/0/-1)`**；公开
  `shm-duration` / `shm-set-duration`（负数归 0）/ `shm-band` /
  `shm-set-band`（夹 0..100）/ `shm-color` / `shm-set-color` / `shm-phase` /
  `shm-set-phase` / `shm-advance(h, dt)`（步进 `dt*100/duration`，duration≤0
  取 1200，累加到 ≥100 绕回；写操作先查 `F-DISABLED`）/ `shm-reset`。渲染层把
  `cs-paint-leaf` 的 `C-SHIMMER` 分支换成 TRACK 底 + 相位 > 0 时一条高亮带
  （`band = w*bpct/100`、`span = w - band`、`off = ph*span/100`，相位 100
  恰好贴右缘；相位 0 只有底）。落点：`src/components.no` 的新 `shm-*` 段 +
  `src/cmp-scene.no` 的 `cs-paint-leaf` 一处 + `tests/cmp-shimmer.no`（51 项
  断言）+ `tests/main-shimmer.no` 窗口 demo（`a` 推进一帧 / `s` 自动走 /
  `d`/`b`/`c` 轮换时长 / 带宽 / 颜色、`r` 重置，收尾按 `cs-rect(shm)` 反推
  底 / 高光带坐标逐项核对 + `shimmer render OK`）
- **窗口描边容器补全（阶段75，组件目录收官）**：组件目录第 96 行写着
  `C-WINDOW-BORDER`「radii, width」，但命令式侧只有一个 `cmp-window-border()`
  构造函数——圆角 / 厚度全都没有 API。阶段 75 补：两个 per-handle 池
  `WB-RAD`（四角统一圆角半径 px*100，0 = 直角）/ `WB-W`（边框厚度 px*100，
  0 = 不画框），**都随 `cmp-alloc` 长并 `.push(0)`**；公开 `wb-radius` /
  `wb-set-radius`（负数归 0）/ `wb-width` / `wb-set-width`（负数归 0）/
  `wb-reset`（写操作先查 `F-DISABLED`）。渲染层 **不新增节点种类**：面板底
  固定主题 `CS-TH-FIELD`，空盒条件加 `|| kind == C-WINDOW-BORDER`（空窗口
  也有面有框）；`cs-measure` 加分支让空盒量出 `CS-MIN-LEAF-W × CS-BTN-H`；
  `cs-paint` 在四边各发一条 `WB-W` 厚、组件色（`CMP-COLOR[h]`）的矩形条，
  角部各让出 `WB-RAD`（半径夹在 w/h 的一半以内）。落点：`src/components.no`
  的新 `wb-*` 段 + `src/cmp-scene.no` 的测算分支 / 空盒条件 / 四边描边 +
  `tests/cmp-window-border.no`（49 项断言）+ `tests/main-window-border.no`
  窗口 demo（`r`/`w`/`c` 轮换圆角 / 厚度 / 边框色、`i` 增删内部标签看空盒、
  `d` 切换 disabled，收尾按 `cs-rect(box)` 反推四条边坐标逐项核对 +
  `window-border render OK`）。**至此目录里「只有构造函数」的 kind 清零**
- **走马灯补全（阶段57）**：组件目录第 64 行写着 `C-CAROUSEL`「slides,
  current」，但命令式侧只有一个 `cmp-carousel()` 构造函数——幻灯片 / 当前张
  全都没有 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时走通用
  兜底画成一个 0×0 的 FIELD 矩形（同阶段 54 的 skeleton / 阶段 55 的
  description-list / 阶段 56 的 accordion）。幻灯片是**数据**不是视觉子节点，
  阶段 57 补：数据池 `CR-SLIDE`（`[]str`，扁平只增）+ 每句柄基址 `CR-SBASE` /
  张数 `CR-N`（随 `cmp-alloc` 长），当前张走 `CMP-VALUE`（越界回落 0）。公开
  `cr-count` / `cr-slide` / `cr-add` / `cr-set-slide` / `cr-current` /
  `cr-set-current` / `cr-select` / `cr-next` / `cr-prev` / `cr-clear`，写操作
  先查 `F-DISABLED`。渲染层把它从 `cs-is-container` 白名单里拿掉，`cs-measure`
  新增分支（宽 = `2*CS-PAD + 2*箭头 800 + 2*间隙 800 + 最长幻灯片文案`，下限
  6400；高 = `2*CS-PAD + CS-BTN-H + CS-SEP-H + CS-LINE-H` = 8900），
  `cs-paint-carousel` 画 FIELD 底 + 上带「`<` 当前幻灯片 `>`」（箭头到头转
  MUTED）+ TRACK 分隔线 + 下带一行圆点（当前点 ACCENT、其余 TRACK）。落点：
  `src/components.no` 的新 `cr-*` 段 + `src/cmp-scene.no` 的白名单移除 /
  `cs-measure` 分支 / `cs-paint-carousel` + `cs-paint-leaf` 一行路由 +
  `tests/cmp-carousel.no`（70 项断言）+ `tests/main-carousel.no` 窗口 demo
  （`a` 追加幻灯片 / `n` 下一张 / `p` 上一张 / `s` 回首张 / `r` 重建 /
  `d` 切换 disabled，收尾重建已知三张并按 `cs-rect(cr)` 反推箭头 / 文案 /
  分隔线 / 圆点坐标逐项核对 + `carousel render OK`）
- **手风琴补全（阶段56）**：组件目录第 63 行写着 `C-ACCORDION`「sections,
  expanded」，但命令式侧只有一个 `cmp-accordion()` 构造函数——组数 / 组标题 /
  展开态 / 正文行全都没有 API，而且它原本在 `cs-is-container` 白名单里，没有子
  节点时走通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 54 的 skeleton / 阶段 55 的
  description-list）。组是**数据**不是视觉子节点（同 `C-PAGINATION` / `C-SELECT` /
  `C-TAB` / `C-DESCRIPTION-LIST` 一路），阶段 56 补：数据池 `AC-TITLE` /
  `AC-BODY`（`[]str`，扁平只增）+ `AC-EXP` / `AC-BBASE` / `AC-BN`（`[]i64`，与
  `AC-TITLE` 同下标 / 同组号）+ 每句柄基址 `AC-SBASE` / 组数 `AC-N`（随
  `cmp-alloc` 长）。公开 `ac-count` / `ac-title` / `ac-body-count` / `ac-body-line`
  / `ac-expanded` / `ac-open-count` / `ac-add` / `ac-add-open` / `ac-add-body` /
  `ac-set-title` / `ac-set-expanded` / `ac-expand` / `ac-collapse` / `ac-toggle` /
  `ac-clear`，写操作先查 `F-DISABLED`。渲染层把它从 `cs-is-container` 白名单里
  拿掉，`cs-measure` 新增分支（宽 = `2*CS-PAD + 展开符 800 + 间隙 800 + 标题列`，
  标题列取最长「标题 / 展开组正文行」、下限 6400；高 = `2*CS-PAD + Σ组头 4000 +
  展开组正文行*CS-LINE-H + 组间分隔线 CS-SEP-H`，下限 `CS-BTN-H`），
  `cs-paint-accordion` 画 FIELD 底 + 每组「展开符（`'-'` / `'>'`，ACCENT）+ 标题
  （FG）」+ 展开组的正文行（MUTED）+ 组间 TRACK 分隔线。落点：`src/components.no`
  的新 `ac-*` 段 + `src/cmp-scene.no` 的白名单移除 / `cs-measure` 分支 /
  `cs-paint-accordion` + `cs-paint-leaf` 一行路由 +
  `tests/cmp-accordion.no`（74 项断言）+ `tests/main-accordion.no` 窗口 demo
  （`a` 追加收起组 / `o` 追加展开组 / `b` 末组加正文 / `t` 切换第 0 组 / `n`
  轮转切换 / `r` 重建 / `d` 切换 disabled，收尾重建已知三组并逐组核对坐标与
  配色 + `accordion render OK`）
- **骨架屏补全（阶段54）**：组件目录第 51 行写着 `C-SKELETON`「lines, animated」，
  但命令式侧只有一个 `cmp-skeleton()` 构造函数，而且连 `cs-measure` 分支都没有
  ——`w` / `ht` 是函数局部、初值 0，落进 `cs-paint-leaf` 后画出一个 0×0 的
  TRACK 矩形，等于完全不显示。阶段 54 补：槽位 `CMP-VALUE` = 扫光相位
  0..100、`CMP-VALUE2` = 行数（夹 0..8）、`CMP-VALUE3` = 行距（下限 800），
  公开 `sk-lines` / `sk-set-lines` / `sk-gap` / `sk-set-gap` / `sk-phase` /
  `sk-set-phase`，写操作先查 `F-DISABLED`。渲染层 `cs-measure` 新增分支
  （宽 = `2*CS-PAD + 12000`；高 = `2*CS-PAD + N*CS-LINE-H + (N-1)*gap`，
  下限 `CS-BTN-H`），`cs-paint-skeleton` 按真实矩形画 TRACK 底 + N 条 MUTED
  占位条 + 相位扫光 FG 带（带宽 = 轨道宽 / 3，位置由相位 0..100 决定，
  相位 0 不扫）。落点：`src/components.no` 的新 `sk-*` 段 +
  `src/cmp-scene.no` 的 `cs-measure` 分支 / `cs-paint-skeleton` +
  `cs-paint-leaf` 一行路由 + `tests/cmp-skeleton.no`（43 项断言）+
  `tests/main-skeleton.no` 窗口 demo（`l` / `L` 行数、`g` 行距、`p` 相位、
  `a` 自动推进、`d` 切换 disabled，收尾固定 4 行 / 行距 800 / 相位 50 逐条核对
  矩形与配色 + `skeleton render OK`）
- **描述列表补全（阶段55）**：组件目录第 68 行写着 `C-DESCRIPTION-LIST`「pairs」，
  但命令式侧只有一个构造函数，而且它原本在 `cs-is-container` 白名单里——没有子
  节点时走通用兜底，画成一个 0×0 的 FIELD 矩形（同阶段 54 的 skeleton）。行是
  **数据**不是视觉子节点（同 `C-PAGINATION` / `C-SELECT` / `C-TAB` 一路），阶段
  55 补：数据池 `DL-LAB` / `DL-VAL`（`[]str`，扁平只增、同下标）+ 每句柄基址
  `DL-SBASE` / 行数 `DL-N`（随 `cmp-alloc` 长）。公开 `dl-count` / `dl-label` /
  `dl-value` / `dl-add` / `dl-set-label` / `dl-set-value` / `dl-clear`，写操作
  先查 `F-DISABLED`。渲染层把它从 `cs-is-container` 白名单里拿掉，`cs-measure`
  新增分支（宽 = `2*CS-PAD + 标签列 12000 + 列间隙 800 + 值列`，值列取最长值、
  下限 6400；高 = `2*CS-PAD + N*CS-LINE-H + (N-1)*CS-SEP-H`，下限 `CS-BTN-H`），
  `cs-paint-description-list` 画 FIELD 底 + N 行「左标签 MUTED / 右值 FG 右对齐」
  + 行间 TRACK 分隔线。落点：`src/components.no` 的新 `dl-*` 段 +
  `src/cmp-scene.no` 的白名单移除 / `cs-measure` 分支 / `cs-paint-description-list`
  + `cs-paint-leaf` 一行路由 + `tests/cmp-description-list.no`（64 项断言）+
  `tests/main-description-list.no` 窗口 demo（`a` 追加 / `c` 清空 / `r` 重建 /
  `v` 改写首行 / `d` 切换 disabled，收尾重建已知三行并逐行核对坐标与配色 +
  `description-list render OK`）
- **会话族补全（阶段45）**：组件目录第 53 / 54 行分别写着 `C-BUBBLE`「text,
  position」、`C-SPEECH`「text, lang」，但命令式侧两者都只有一个构造函数——
  `position` / `lang` 都没有 API，渲染还落在通用 `rect + text` 兜底里。阶段 45
  补：bubble 的 `CMP-VALUE` = position（`0` 左 / `1` 右）、`CMP-TEXT` = 文本、
  `CMP-COLOR` = 气泡底色，`bubble-pos` / `bubble-set-pos`（夹紧 `0/1`，disabled
  写无效）；speech 的 `CMP-TEXT` = 文本、`CMP-TEXT2` = 语言标签（空 = 不画标签行），
  `speech-lang` / `speech-set-lang`。渲染层新增 `cs-paint-bubble`（底色方块 +
  内边距里的文本，按 position 左对齐 / 右对齐 + 底边上的小尾巴方块，尾巴朝
  position 那一边）与 `cs-paint-speech`（文本行 + 有标签时多一条 `CS-TH-BG` 细分隔线
  + 标签行），`cs-measure` 给 bubble 加 intrinsic（宽 = 文本宽 + 左右内边距、
  高 = 行高 + 上下内边距），speech 因要读 `speech-lang` 而在 `cs-measure` 的兜底
  分支里算（同阶段44 的 `C-ALERT` 理由：`cs-leaf-size` 只收 `(kind, tlen)`，
  没有句柄）。文本用 `CS-TH-BG`——气泡底色是组件色（默认深蓝 / 灰），配背景色
  比配 `FG` 对比度高。落点：`src/components.no` 的新段 + `src/cmp-scene.no` 的两个
  `cs-paint-*` + `tests/cmp-bubble.no`（28 项断言）+ `tests/main-bubble.no` 窗口
  demo（点气泡翻面、点语音泡开关语言标签行，`l` `r` 翻面、`g` `h` 开关标签、
  `q` 退出，900 帧 `b1-pos=0 b2-pos=1 sp-lang=zh-CN sp2-lang=` + `bubble render OK`）
- **提示族补全（阶段44）**：组件目录第 45 / 46 / 47 行分别写着 `C-NOTIFICATION`
  「level, timeout」、`C-ALERT`「level, closable」、`C-MESSAGE`「level」，但命令式
  侧三者都只有一个构造函数——连 `level` 都没有 API，渲染还落在通用 `rect + text`
  兜底里。阶段 44 补一套共用的 level 语义：`LV-INFO` / `LV-OK` / `LV-WARN` /
  `LV-ERR` + `lv-slot`（level -> 主题槽下标，表驱动，`-1` = 没有对应槽）+
  `msg-level` / `msg-set-level`（`F-DISABLED` 不动）；alert 的 `alert-closable` /
  `-set-closable` / `alert-close-w` / `alert-close-x` / `alert-hit`（`-1` 没命中 /
  `0` 主体 / `1` 关闭钮）；notification 的 `ntf-timeout` / `ntf-remain` /
  `ntf-set-timeout` / `ntf-set-remain` / `ntf-ratio`（`0..10000` 定点百分数，
  `remain` 夹进 `[0,total]`，`total <= 0` -> `0`）。槽位沿用既有约定：`VALUE` =
  level，`VALUE2` = 总时长，`VALUE3` = 剩余 / closable。渲染层新增
  `cs-level-color`（`0`->`ACCENT`、`1`->`OK`、`2`->琥珀常量、`3`->`DANGER`，
  未知值按 `info` 画；warning 没有主题槽，用常量是同 `dv.no` 的 `DV-C-NUM` 先例）、
  `cs-level-glyph`（`i` / `v` / `!` / `x`，ASCII 字形同 select 的 `v` 一路）、
  `cs-paint-message`（左色条 + 字形格 + 文本一行）、`cs-paint-alert`（message +
  右端 `'x'` 关闭钮，`closable` 时才画）、`cs-paint-notification`（文本一行 +
  剩余时间条一行，条长 = `ntf-ratio`），`cs-measure` 给三者各自的 intrinsic 尺寸。
  落点：`src/components.no` 的新段 + `src/cmp-scene.no` 的三个 `cs-paint-*` +
  `tests/cmp-alert.no`（62 项断言：level 读写与 `lv-slot` 映射 / alert closable
  与命中 / notification 时长与比值 / 三者测算 / 三者渲染）+ `tests/main-alert.no`
  窗口 demo（点 alert 右端 `x` 关掉 closable，`l` `t` `n` 循环三者 level、`c`
  开关 closable、`,` 扣剩余时间、`.` 重置、`r` 全部重置、`q` 退出，900 帧
  `msg-level=0 alert-level=3 closable=1 ntf-level=2 ntf-ratio=10000` +
  `alert render OK`）。实现中踩到两条坑：`cs-leaf-size` 只收 `(kind, tlen)`，
  **没有句柄**——在里面写 `cmp-text(h)` 不会报错但取不到文本（`h` 不是参数），
  提示族的文本宽必须用 `tlen`；alert 的关闭钮宽度必须加在最小宽度夹紧**之前**，
  否则短文本会先被夹到 `CS-MIN-LEAF-W` 再长回去，把关闭钮挤出固有宽——因此
  `C-ALERT` 整个不走 `cs-leaf-size`，改在 `cs-measure` 的兜底分支里算（那里才有
  句柄可读 `alert-closable`）
- **命令式输入族补全（阶段40）**：组件目录写着 `C-NUMBER-INPUT`「value, min, max,
  step」、`C-STEPPER`「value, min, max」、`C-SEARCH`「query, clear」，但命令式侧三者
  都只走单行 `cs-paint-field`——没有值域 / 步长 / 吸附，没有 `[−]` / `[+]` 按钮，
  也没有清除钮。阶段 40 补值域与步长 `num-range` / `num-step-set` / `num-step` /
  `num-min` / `num-max` / `num-clamp`（`hi<=0` = 不夹上限，与 `ct-clamp` 同语义）/
  `num-snap`（先夹紧，再四舍五入到 `lo + k*step`，最后再夹一次）/ `num-value` /
  `num-set`（吸附 + 写 `VALUE` + 同步 `CMP-TEXT`）/ `num-bump`（`dir * step`，
  disabled 不动）/ `num-commit`（把 `CMP-TEXT` 解析回值，失败不动值；`to-i64` 不裁
  空白，带空格的文本按非法处理）+ 搜索 `search-query` / `search-clear` /
  `search-hit`（右端 `ht` 宽的正方形清除区）+ 步进器 `stepper-hit`（`-1` 左 /
  `0` 中 / `1` 右，控件太窄时按钮对半分）。槽位沿用 slider 的约定：`VALUE` =
  当前值、`VALUE3` = 下限、`VALUE2` = 上限，新增 `CMP-VALUE4` = 步长（`<=0` 按 1）
  随 `cmp-alloc` 逐槽长。渲染层新增 `cs-paint-number-input`（右对齐 + 光标贴右端，
  按「右内边距 − 光标后缀宽」定位）/ `cs-paint-stepper`（`[−]` 值 `[+]`，杠是纯
  轴对齐矩形）/ `cs-paint-search`（文本 + 光标 + 右端清除钮；清除钮用 ASCII `x`
  字形——和 `cs-paint-select` 拿 `v` 当箭头同一路子，不依赖非 ASCII 字形的字体
  覆盖，且只在有文本时画）。**不新增节点种类**：三者仍是叶子，`cs-measure` 早就给
  它们 `CS-BTN-H` 的高，布局 / 命中路径不动。落点：`src/components.no` 的
  `CMP-VALUE4` / `num-*` / `search-*` / `stepper-hit` + `src/cmp-scene.no` 的
  `cs-paint-number-input` / `cs-paint-stepper` / `cs-paint-search` +
  `tests/cmp-number.no`（42 项断言，含值域 / 吸附 / 夹紧 / bump / commit 失败不动值 /
  命中 / 渲染右对齐与居中落点 / 减号与加号杠的几何）+ `tests/main-number.no`
  窗口 demo（点步进器左右钮增减、点搜索右端清除、数字输入打字 + 回车提交、`r` 重置、
  `q` 退出）。坑两条（`ARCHITECTURE.md §5.35`）：`to-i64` 的 `ok` 臂标签本身是个
  **bool** 变量，返回值不能也叫 `ok`（会撞名），且 bool 只能赋 `true` / `false`
  不能赋 `1` / `0`；`cs-paint-*` 的落点断言要按「右内边距 / 居中」反算，
  只断言「有没有这段文本」是测不出对齐的
- **命令式多行文本域（阶段39）**：组件目录写着 `C-TEXTAREA`「multiline value」，
  但命令式侧它只有 `cmp-textarea` 一个空壳构造——`input-set` 塞多行也只按**一行**
  画（走单行 `cs-paint-field`），没有行概念、没有上下移光标、没有视口。阶段 39 补
  行几何 `ta-line-count` / `-line-start` / `-line-len` / `-line-text` /
  `ta-caret-line` / `ta-caret-col` / `ta-move-up` / `ta-move-down`（保持列、夹到目标
  行长度，首 / 末行不动）+ 视口 `TA-OFF` 池（每句柄首行行号）+ `ta-off` /
  `ta-set-off` / `ta-follow`（夹紧到「最后 cap 行」，`cap<=0` 按 1）。文本与光标仍走
  `CMP-TEXT` + `INP-CAR`（阶段 38 的字节下标），所以**换行 / 退格 / 前删直接复用**
  `input-insert` / `input-backspace` / `input-delete`——行首退格合并上一行、行尾前删
  合并下一行、行中插 `\n` 多一行，都是这三条原语的推论，不另写编辑函数。渲染层新增
  `cs-paint-textarea`：字段底 + 焦点描边 + **只画视口内的行**（`l` 从 `off` 到
  `min(lines, off+cap)`，多行文本不再靠 `CS-CLIP` 事后裁剪，滚出视口的行根本不进
  Scene）+ 行内光标；`C-TEXTAREA` 从 `cs-paint-field` 改走它。**不新增节点种类**：
  `cs-measure` 早就给它 `2 * CS-BTN-H` 的高，布局 / 命中路径不动。落点：
  `src/components.no` 的 `TA-OFF` / `ta-*` + `src/cmp-scene.no` 的
  `cs-paint-textarea` + `tests/cmp-textarea.no`（34 项断言，含行几何 / 光标行列 /
  上下移夹紧 / 换行与合并 / disabled / 视口夹紧 / 渲染视口内外）+
  `tests/main-textarea.no` 窗口 demo（打字 / 换行 / 退格 / 前删 / ↑↓←→ / `r` 重置 /
  `q` 退出，900 帧 `caret=26 line=2 col=6 off=0 lines=3`）。坑一条
  （`ARCHITECTURE.md §5.34`）：`cs-paint-textarea` 的视口循环上界必须同时受
  `lines` 与 `off + cap` 约束，只判 `lines` 会把滚出视口的行也发进 Scene
  （`CS-CLIP` 只影响绘制，不影响 Scene 内容，断言一眼看不出）
- 一个真正能开的原生窗口（SDL3，底层 Metal/Vulkan），显示计数器 UI：
  - 标题 + 动态计数值 + 两个按钮（`-` / `+`）
  - 鼠标 hover 按钮高亮、点击改数值、ESC 退出
- 平台层 C shim（`src/shim/shim.c`）：把 SDL3 的 C API 摊平成标量函数供 Nolang `#{c}` 调用
- 交互逻辑单元测试（`tests/interaction.no`）：10 项断言全绿
- **全目录组件库**（`src/components.no`）：gpui-kit（原 gpui-component）86 模块的 Nolang API 层，
  83 个组件 kind 全可构造，核心 10 个有完整交互状态机（见下）
- 架构文档（`ARCHITECTURE.md`）：GPUI 概念映射 + 实测约束 + 分步计划

## 组件库（gpui-kit 全目录）

`src/components.no` 按 gpui-kit 的 86 个源码模块建全 Nolang API：83 个唯一组件 kind，
统一 SoA 大写全局池 + 构造函数 + 通用 setter/getter；核心 10 个
（button / input / checkbox / switch / select / tab / dialog / tooltip / progress / slider）
有完整状态机（hover/click/focus/勾选/值域/键盘式切换）。清单与映射见 `src/components-catalog.md`。

```sh
# 全目录 smoke：83 个组件逐一构造 + setter 断言
../bin/no run -cc ./ccwrap.sh tests/components-smoke.no   # ALL COMPONENT SMOKE TESTS PASSED
# 核心 10 组件深度交互
../bin/no run -cc ./ccwrap.sh tests/components-core.no     # ALL CORE COMPONENT TESTS PASSED
```

> 本轮是「全目录 API + 核心扎实」档：**核心交互组件的功能对等长期项已全部补齐**——
> 注意这句只覆盖「有明确交互语义、此前只有 API + 最小状态」的那批；全目录 86 项里
> 仍有约 35 个 kind 只有一个构造函数，其中 5 个叶子 kind 还落在通用 `rect + text`
> 兜底绘制里（清单见 `src/components-catalog.md` 覆盖统计末尾）。
> DataTable 虚拟滚动 / 代码编辑器 / 树 / Dock 四样的
> 命令式侧已由阶段 35 / 34 / 33 / 36 补上（声明式超集分别是 阶段 28 `dv-table-list`、
> 阶段 30 `dv-code-editor`、阶段 31 `dv-tree-view`、阶段 29 `dv-dock-split`）；
> 命令面板 / `C-VIRTUAL-LIST` 由阶段 37 补上；`C-INPUT` 的富文本 / 语法高亮由
> 阶段 38 补上（`INP-*` 光标池 + `input-insert` / `-delete` / `-syntax` / `-lex-*`
> + `src/cmp-scene.no` 的 `cs-paint-input`，着色复用阶段 34 的 `ed-lex-line`；
> 仍是叶子节点，不新增 kind）；`C-TEXTAREA` 的多行值 / 行几何 / 视口由阶段 39
> 补上（`TA-OFF` + `ta-*` + `cs-paint-textarea`，编辑复用阶段 38 的三条原语；
> 仍是叶子节点，不新增 kind）；`C-NUMBER-INPUT` / `C-STEPPER` / `C-SEARCH` 的
> 值域 / 步长 / 吸附 / 按钮 / 清除由阶段 40 补上（`CMP-VALUE4` + `num-*` +
> `search-*` / `stepper-hit` + `cs-paint-number-input` / `-stepper` / `-search`，
> 槽位沿用 slider 的 `VALUE` / `VALUE3` / `VALUE2`；仍是叶子节点，不新增 kind）；
> `C-OTP-INPUT` 的逐槽数字 / 活动槽 / 退格 / 灌入与每槽一格的渲染由阶段 41 补上
> （`OT-CODE` / `OT-CUR` + `otp-*` + `cs-paint-otp`，槽数沿用 `CMP-VALUE`；仍是叶子
> 节点，不新增 kind）；`C-COMBOBOX` 的查询过滤 / 匹配表 / 高亮 / 选中与展开面板的
> 渲染由阶段 42 补上（`CB-MBASE` / `CB-MN` / `CB-MLIST` / `CB-MCUR` + `combobox-*`
> + `cs-paint-combobox` / `cs-hit-child`，查询串沿用 `CMP-TEXT` + `INP-CAR`，选项
> 沿用 `CHILD-IDX`；仍是叶子节点，不新增 kind）；`C-RATING` / `C-PAGINATION` /
> `C-EMPTY` 的读数 / 写值（夹紧）/ 命中与各自的渲染由阶段 43 补上（`rating-*` /
> `pagination-*` + `slider-min` / `slider-max` + `cs-paint-rating` /
> `-pagination` / `-empty`，槽位沿用 `VALUE` / `VALUE2`；仍是叶子节点，不新增
> kind；`C-PAGINATION` 从 `cs-is-container` 白名单拿掉，页码按钮是数据不是视觉
> 子节点）。阶段 43 另修掉 `cmp-slider` 没写下限真源 `CMP-VALUE3` 的真 bug。
> `C-MESSAGE` / `C-ALERT` / `C-NOTIFICATION` 的 level 读写、alert 的关闭钮、
> notification 的剩余时间条与各自的渲染由阶段 44 补上（`LV-*` + `lv-slot` +
> `msg-level` / `msg-set-level` + `alert-closable` / `-set-closable` /
> `alert-close-w` / `alert-close-x` / `alert-hit` + `ntf-timeout` / `ntf-remain` /
> `ntf-set-timeout` / `ntf-set-remain` / `ntf-ratio` + `cs-level-color` /
> `cs-level-glyph` + `cs-paint-message` / `-alert` / `-notification`，槽位沿用
> `VALUE` / `VALUE2` / `VALUE3`；仍是叶子节点，不新增 kind）。
> `C-BUBBLE` / `C-SPEECH` 的 position / lang 读写与各自的渲染由阶段 45 补上
> （`bubble-pos` / `bubble-set-pos` + `speech-lang` / `speech-set-lang` +
> `cs-paint-bubble` / `-speech` + `cs-bubble-tail-x`，槽位沿用 `VALUE` / `TEXT` /
> `TEXT2`；仍是叶子节点，不新增 kind）。
> `C-ATTACHMENT` / `C-CLIPBOARD` / `C-INDEX-PATH` 的 name / size / content /
> 段池读写与各自渲染由阶段 46 补上（`att-*` / `clip-*` / `ip-*` +
> `cs-paint-attachment` / `-clipboard` / `-index-path`，槽位沿用 `TEXT` / `VALUE`
> + 扁平段池 `IP-SEG`；仍是叶子节点，不新增 kind）。
> `C-COLOR-PICKER` / `C-DATE-PICKER` 的 hue / hex / 年月日读写与各自渲染由阶段 47
> 补上（`cp-*` / `dp-*` + `cs-paint-color-picker` / `-date-picker`，槽位沿用
> `COLOR` / `VALUE` / `VALUE2` / `VALUE3`；仍是叶子节点，不新增 kind）。
> `C-HIGHLIGHTER` / `C-THEME` 的代码 / 语言 / 缩进与主题名 / 模式 / 密度 / 强调色
> 读写与各自渲染由阶段 48 补上（`hl-*` / `th-*` + `cs-paint-highlighter` /
> `-theme`，槽位沿用 `TEXT` / `TEXT2` / `VALUE` / `VALUE2` / `COLOR`；仍是叶子
> 节点，不新增 kind）。
> `C-DIFF` 的 old / new 读写、行级 diff 结果与各自渲染由阶段 49 补上（`df-*` +
> `cs-paint-diff`，槽位沿用 `TEXT`（old）/ `TEXT2`（new）；仍是叶子节点，不新增
> kind）。
> 实现中踩到的两个编译器坑记在 `ARCHITECTURE.md §5.2`；命令式复合组件的
> 实测坑记在 `§5.27`–`§5.37`。

## 组件渲染层（阶段8：`src/cmp-scene.no`）

把组件树摊平成后端无关的 Scene 指令池，补齐「组件 → 布局 → 绘制 → 命中」闭环：

- `cs-layout`：自顶向下递归布局。容器纵向堆叠、`C-GRID` 横向排列；子元素拉伸到内容宽（`w - 2*CS-PAD`），叶高由 `cs-measure` 决定
- `cs-measure`：自底向上测算。纵向取最大宽 / 求和高，横向求和宽 / 取最大高，带 `CS-PAD` 内边距与 `CS-GAP` 间距
- `cs-paint` / `cs-paint-leaf`：容器发 rect 后递归；叶按 kind 发射 rect / fill / text，hover 按钮变 `CS-HOVER`
- `cs-hit`：后序遍历返回最深层命中句柄（无命中 -1）
- 坐标用定点 i64（1px = 100），算术统一走 `cs-add` / `cs-sub` / `cs-mul` / `cs-div` 解包 `?i64`

纯逻辑测试（40 项断言，无窗口）：
```sh
../bin/no run -cc ./ccwrap.sh tests/cmp-scene.no     # ALL CMP-SCENE TESTS PASSED
```

阶段8 起补齐了复合组件的渲染闭环：`cs-is-container` 区分「真容器」与「子项存在 CHILD-IDX 的
复合组件」（select / tab），`cs-measure` / `cs-layout` / `cs-paint` / `cs-hit` 对 select 下拉、
tab 条、dialog 面板、input 焦点描边、tooltip、skeleton / shimmer / spinner 各有专门分支；
收起的 select 不参与布局与命中，避免残留边界被误点。

窗口端到端（组件树 → 布局 → Scene → SDL）：
```sh
export DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib
../bin/no build -cc ./ccwrap.sh -o dist/main-app tests/main-app.no && ./dist/main-app
```
启动打印 `window handle: ...`，窗口持续存活；点击 `-`/`+` 改计数并联动 progress，ESC 退出打印 `bye`。

> **阶段 9–32 的逐阶段实现叙事**（应用装配层 → 声明式命令面板，含每阶段的
> 设计取舍与帧数实测）已整体移入 [HISTORY.md](HISTORY.md)，README 只保留
> 现状、目录索引与验收记录。架构侧的阶段实测明细（原 `ARCHITECTURE.md`
> §5.3–§5.82）同步外移到 [ARCHITECTURE-NOTES.md](ARCHITECTURE-NOTES.md)，
> 编号不变。下方是编译器迁移与运行说明。

## 编译器迁移（safe-index downgrade）

`bin/no` 更新后，**数组索引读取返回带类型 option**（`ARR[i]` → `?i64` / `?str`），
且 `+` / `-` / `*` / `/` 返回溢出检查后的 `?i64`；直接赋给 i64/str 变量是硬编译错误。
库与测试已统一改为两步 match 解包：

```nolang
x = ARR[i]: {
    ok -> it

    -> 0
}
v = x
```

match 的 else 分支写作 `-> `（不是 `err -> `），且各分支必须换行分隔。
`src/components.no`、`tests/app-layer.no`、`tests/main-layered.no`、`tests/core-v4.no`、
`tests/logic/l1-l3.no` 已按此迁移，`no vet` 零错误、`no run` 全绿。

## 编译器修复（2026-11-20）

用户指出「全局变量必须大写」后定位到一个真实编译器缺陷并修复：
`BUF []i64 = with-len(0)` 这类**带 call 初始化的大写全局**未注册为 module global，
导致函数内 push/index 读到空存储（`vec.push: needs receiver and element`）。

修复在 `src/mir/hir2mir.go`（3 处）+ 回归测试（`src/mir/global_call_init_test.go`,
`compiler/tests/probe-glob-call-init.no`），`make test` 全绿。
这让分层内核（函数封装全局池）成为可能 —— `tests/main-layered.no` 即基于修复后的编译器。

一键运行分层版：
```sh
export DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib
../bin/no build -cc ./ccwrap.sh -o dist/app-layered tests/main-layered.no
./dist/app-layered
```
启动打印 `scene=8 elements=3 entities=3`，窗口持续存活。

阶段6 —— SDL_GPU 后端（Metal，真 GPU 渲染）+ SDL_ttf 字体 shaping：
```sh
./build-shims.sh                                   # 编译 libnoui-shim.a + libnoui-gpu-shim.a
cd ../example/noui-gpu-demo
../../bin/no build -cc ../../noui/ccwrap.sh -o gpu-demo . && ./gpu-demo
```
GPU demo 源码已移入 `example/noui-gpu-demo/`（仓库 example 区）；noui 提供 shim 库与 `-cc` wrapper。
实测打印 `Metal API Validation Enabled` + 窗口句柄有效（macOS 走 Metal）。

阶段3/4 纯逻辑测试（无窗口）：
```sh
../bin/no run -cc ./ccwrap.sh tests/app-layer.no     # ALL APP-LAYER TESTS PASSED
../bin/no run -cc ./ccwrap.sh tests/widget.no        # ALL WIDGET TESTS PASSED
```

`no test` 覆盖 L1–L3 纯逻辑（实体注册 / flex 布局 / scene dump，11 项断言）：
```sh
cd tests/logic && ../../../bin/no test .       # ALL TESTS PASSED
```
该目录有独立 `package.noml`（无 link-libs），不依赖 SDL/shim，可在无图形环境跑。

## 一键运行

```sh
chmod +x run.sh && ./run.sh
```

前置：`brew install sdl3 sdl3_ttf`（阶段6字体依赖，已装 sdl3 3.4.18 / sdl3_ttf 3.2.2）；Nolang 编译器 `bin/no`。

## 技术路线（已按你的选择：原生 Vulkan/Metal/DX12）

GPUI 的核心是 Application/Entity/Context/View/Element 状态模型 + 三阶段渲染 +
flex 布局 + SDF 绘制 + 平台后端。本纵切面用 SDL3 作为统一的 C ABI 后端
（底层在 macOS 走 Metal、Linux 走 Vulkan、Windows 走 DX12），
Nolang 通过 `#{c}` FFI 驱动窗口、绘制与事件。

## 实测约束（诚实说明，详见 ARCHITECTURE.md §5.1）

早期把「函数内无法访问全局 vec」归为 MIR 限制，实际是**命名违规**：语言规范要求 module 级
全局用大写名开头，旧探针用小写所以函数读到另一份存储。修正命名 + 修复编译器的
with-len 全局注册缺陷后，**分层内核已可落地**（`tests/main-layered.no`）。

当前仍成立的约束：
- **頂層數據綁定四檔命名**（`build/global_case.go` 管同模組、`build/module_check.go` 管跨模組）：`BUF` 大寫=全局（跨函式/跨模組合法）；`buf` 小寫=局部（被函式引用→硬錯誤）；`_BUF`=私有全局（**同模組跨函式讀寫合法**，「_」是模組私有標記；只有跨模組 `mod._BUF` 訪問→硬錯誤）；`_buf`=私有局部（不開放，無條件硬錯誤）。單獨 `_` 通配放行。但**函數名、方法名、接口名、結構體名可小寫 / `_` 開頭**（`foo`、`_helper`），純 main 局部也合法。
- `with-len` 类 call-init 只有大写名才注册为 module global：小写名即使在纯 main 内 `push` 也会失败（`vec.push: needs receiver and element`）。共享数据一律大写。
  2026-11-22 补：这条判定以前只看「初值是不是 call」和「容器类型」，**标量**（`ED = cmp-editor()`）
  和**块内重赋**（`ED = 0` + init 块里 `ED = ...`）都会被降级成合成 main 的局部，
  函数读到 `undef`（`cmp-editor-sync` 拿到 undef 句柄 → `kids=0`）。已在
  `src/mir/hir2mir.go` 统一成「有嵌套写**或**名字大写即模块存储」，
  回归见 `src/mir/global_scalar_ref_test.go`。
- 不支持 vec-of-struct → 用 SoA 平行数组。
- 字符串用单引号；插值里的复杂表达式先算成局部变量。
- `i = i + 1` 的溢出注解在循环内不稳 → 用 match 解包 option 或区间迭代。
- ✅ **i64 字面量写进 f64 字段已修**（2026-11-22）：`r rect; r.x = 10` 以前生成非法 IR
  （`store double %i64局部, double* %全局`），clang 报
  `defined with type 'i64' but expected 'double'`，链接期才炸，所以库侧一直被迫
  **写字面量就带小数点**（`r.x = 10.0`；函数实参 `rect-hit(r, 50.0, 30.0)` 同理）。
  根因是 `emitSetField` 按字段声明推存储类型、值却保留 RHS 类型，整数分支只在两边都是
  整数时才触发。现已补 int→float 的 `sitofp`，回归见 `src/mir/f64_field_store_test.go`；
  **新代码不必再带 `.0`**（老写法继续合法）。
- 🔴 **跨模块同名全局会真遮蔽，且随 `#` 导入顺序变**：`src/dv.no` 的 `TR-OPEN = 'v'`
  与 `src/components.no` 的池 `TR-OPEN []i64` 曾同名 —— 同时导入两者时，`TR-OPEN`
  指向谁取决于写 `#` 的顺序（实测 `[]` vs `[118]`）。新增 `TR-*` / `CP-*` 这类
  前缀名之前先 `grep -rn "前缀-" src/`。现已把 dv 侧改成 `TR-ARROW-OPEN`。
- 🔴 `(cond) { }` 是条件循环（while），`(cond) -> { }` 才是一次性 guard。旧内核的
  「死循环」根因是 3 处 guard 误写成循环（`el-add` + `scene-dump` 两处），
  已全部改为 `-> {}`，大写版 `tests/kernel2.no` 复活并输出 `elements: 2`。
  收尾修遗留草稿时又栽两次：`src/entity.no` 的 `entity-emit` 与
  `tests/test-kernel.no` 的 `el-add`（共 3 处），都是条件恒真 → 函数永不返回，
  `timeout` 才拿得住。
- 🔴 **两套句柄 / 标志位空间别混**：声明式视图池（`DV-*`，`dv-kind` / `dv-flags` …）
  与活组件池（`CMP-*`，`cmp-kind` / `cmp-flags` …）是**两套下标**。`dv-live-deep`
  返回的是 **CMP** 句柄，所以活节点的 flags 必须读 `cmp-flags(h)` + `F-VISIBLE`(1) /
  `F-ENABLED`(2) / `F-DISABLED`(64)；拿 `dv-flags(cmp句柄)` 会**静默读到无关的
  视图节点**（返回 0，看着像「节点不可见」）。视图 flags 用 `DV-F-VIS`(1) /
  `DV-F-EN`(2) / `DV-F-CHK`(4) / `DV-F-SEL`(8) / `DV-F-ACT`(16) / `DV-F-OPEN`(32) /
  `DV-F-OVL`(64) / `DV-F-PASS`(128)，经 `dv-apply-flags` 映射到活节点。
- `print` / `format` 的格式字段只接受**简单标识符**：`{dv-arr-get(a,0)}`、
  `{cmp-text(h)}`、`{cs-rect(h).1}` 都是编译错误（`unresolved format field`）。
  先把结果赋给局部变量再插值。
- `->` 链有三种语义，别凭直觉写：`{}` 里全是 `cond -> body` 才是**短路 if-elif-else**；
  函数 / 循环体里**裸写**的 `cond -> body` 是**独立 if**（每个都会检查）；`{}` 之外
  另起一行的 `->` else 臂会折到最近的裸 if 上（编译错误）。
- 已声明的局部可以**重新赋值函数返回值**（`a = dv-sort-map(...)` 合法）；但
  `/`、`%` 是 fallible（返回 option），裸写要解包 —— 库里的排序 / 分组绕开了除法。

## 文件清单

入口与配置（包根）：
| 文件 | 作用 |
|---|---|
| `main.no` | 唯一入口（`no build .` 约定）：FFI 声明 + 顶层主循环 + 命中测试 + 绘制 |
| `package.noml` | 包配置（link-libs）。工作区用仓库根 `workspace.noml`（`noui: '/noui'`），本目录不再单独放 `workspace.noml` |
| `run.sh` / `build-shims.sh` / `ccwrap.sh` | 一键运行 / 编译 shim 静态库 / `-cc` 链接包装器（注入 sdl3/sdl3_ttf 与 shim 路径） |
| `ARCHITECTURE.md` | 架构设计与实测约束全文 |
| `HISTORY.md` | 阶段 9–32 的逐阶段实现叙事存档（原「已交付」正文，工程化收尾移出） |
| `ARCHITECTURE-NOTES.md` | 阶段 9–88 实测坑与决策全文 + §5.81 平台边界（原 `ARCHITECTURE.md` §5.3–§5.82，编号不变） |

`src/` 源码：
| 文件 | 作用 |
|---|---|
| `src/shim/shim.c` `.h` | SDL_Render + SDL_ttf(HarfBuzz) 字体后端；阶段23 加 `noui_clip` / `noui_clip_clear`（SDL_RenderSetClipRect，`w<=0` / `h<=0` 视为清除）+ 滚轮事件 `type = 5`（x/y 槽 = 光标位置，`integer_y` 夹到 int8 放 bit56..63）；阶段29 加鼠标抬起事件 `type = 6`（`SDL_EVENT_MOUSE_BUTTON_UP` 的左键，坐标槽与按下一致 —— 拖分栏需要「按下抓住 / 移动 / 松开放手」三段，缺了抬起只能靠再次按下结束拖拽） |
| `src/shim/gpu_shim.c` `.h` | SDL_GPU 后端（MSL shader / Metal） |
| `src/entity.no` `src/geom.no` … | 早期库模块（被 `#` 导入）；两者均可用 —— `entity` 的遗留小写全局已改大写（收尾轮，见 §验收记录「收尾：5 个早期遗留草稿全部转绿」） |
| `src/components.no` | **全目录组件库**：83 个组件 kind + 核心 10 状态机（gpui-kit 86 模块映射）；阶段15 加 flag 位 `F-OVERLAY`（512）；阶段16 加活池 `CMP-ANCHOR`（锚点 key，-1 = 无）+ `cmp-anchor` / `cmp-set-anchor`；阶段17 加 flag 位 `F-PASS`（1024，非模态叠加层）；阶段23 加活池 `CMP-SCROLL-MAX`（布局算好的「内容高 − 视口高」，`cmp-scroll-max` / `cmp-set-scroll-max`）+ `cmp-parent-of`（父句柄，滚轮命中顺父链向外找滚动容器用；−1 = 没有父）；阶段24 加活池 `CMP-SCROLL-CONTENT`（声明的内容高，0 = 没声明 -> 实测子节点）+ `CMP-SCROLL-START`（虚拟列表首个挂载子的**绝对行号**，0 = 顺序排）+ `cmp-scroll-content` / `cmp-set-scroll-content` / `cmp-scroll-start` / `cmp-set-scroll-start`（`cmp-alloc` 各 push 一个 0）；阶段33 加 `cmp-tree-*` 与 `ct-*` 工具（`ct-get` / `ct-set` / `ct-add` / `ct-sub` / `ct-inc` / `ct-mul`）+ 模型池 `TR-PAR` / `TR-FIRST` / `TR-NEXT` / `TR-OPEN` / `TR-ROW-NODE` / `TR-ARROW` / `TR-TSTART` / `TR-TCOUNT`（随 `cmp-alloc` 逐槽 push）+ `cmp-tree-add` / `-flat`（显式栈迭代先序）/ `-row-head` / `-row-body` / `-row` / `-sync`（两段式重建）/ `-selected` / `-select` / `-row-of` / `-node-of` / `-arrow-of` / `-open-all` / `-depth` / `-kids` / `-has-kids` / `-toggle`（树是普通 `C-TREE` 容器，行是应用调出来的真组件）；阶段34 加 `ed-lex-quote` / `ed-lex-line`（六类着色，相邻同色合并）+ `cmp-editor()`（根就是 `C-SCROLL`，`value2` = 滚轮步长，`pad` / `gap` 写字面量 1200 / 800，因为 `components.no` 看不到 `CS-PAD` / `CS-GAP`）+ 文本模型池 `ED-LINES` / `ED-KEEP` / `ED-L` / `ED-C` / `ED-SEEN` / `ED-ROW` + `cmp-editor-clamp` / `-set-text` / `-text` / `-lines` / `-line` / `-set-line` / `-line-of` / `-col-of` / `-set-cur` / `-del-line` / `-ins-line` / `-insert` / `-backspace` / `-enter` / `-move` / `-key` + `cmp-win-range` + `cmp-editor-follow`（光标没动不重排窗口）/ `-off` / `-set-off` / `-row-head` / `-row-body` / `-row` / `-row-of` / `-sync`；阶段35 加 `cmp-table()`（根是普通 `C-TABLE` 容器，`value` = 列数 / `value2` = 行数）+ 全局数据模型 `TB-HEAD` / `TB-COLW` / `TB-CELL` / `TB-KEY` / `TB-ORDER` + 随 `cmp-alloc` 逐槽长的句柄状态池 `TB-OFF` / `TB-SEL` / `TB-HEAD-H` / `TB-SCR-H` / `TB-ROW-SRC` / `TB-CELL-SRC` / `TB-CELL-COL` + `tb-arr-set`（`[]i64` 下标写，长不到补 0）+ `cmp-table-set-head` / `-head` / `-set-col-w` / `-col-w` / `-set-cell` / `-cell` / `-set-key` / `-key` / `-cols` / `-rows` / `-reset-order` / `-sort`（按 `TB-KEY` 对 `TB-ORDER` 稳定插入排序）/ `-select` / `-selected` / `-scroll` / `-off` / `-set-off` / `-row-head` / `-row-body` / `-row-of` / `-cell-of` / `-cell-rc` / `-sync`（表头 + 滚动体 + 可见行，声明内容高 `m*rowh + (m-1)*800 + 2*1200`；一个父的所有直接子要先连续挂完再填子树）+ `tb-clear-marks`；阶段36 加 `DK-SPLIT`（可拆标记）/ `DK-SPLIT-V`（分栏位置真源）/ `DK-GRAB`（抓握句柄）三个池（前两个随 `cmp-alloc` 逐槽长）+ `ct-clamp`（`hi <= 0` = 不夹上限）+ `cmp-dock-split` / `cmp-dock-split-v`（间隙 = 拖杆命中区，`minw` / `maxw` 写进 `value` / `value2`，位置初始化成 `minw`）+ `cmp-dock-splittable` / `-split-val` / `-set-split` / `-grab` / `-up`（**不新增节点种类**，几何在 `cmp-scene` 的 `cs-dock-down` / `cs-dock-move`） ；阶段37 加 `CP-TEXT` / `CP-ACT`（命令表，应用写）+ 随 `cmp-alloc` 逐槽长的 `CP-Q`（每面板查询串）/ `CP-CUR`（游标 = 命中表下标，-1 = 无）/ `CP-OFF`（滚动偏移真源）/ `CP-SB`（命中表在 `CP-SRC` 里的基址）+ 只增的 `CP-SRC`（命中源行号扁平抄本）/ `CP-INP-H` / `CP-SCR-H`（输入框 / 滚动体句柄，-1 = 没有）/ `CP-ROW-SRC`（行句柄 -> 源行号，-1 = 不是面板行）八个池 + `cmp-command-count` / `-add` / `-query` / `-set-query` / `-type` / `-backspace` / `-off` / `-set-off` / `-scroll` / `-input` / `cmp-command-sync`（根就是 `C-COMMAND` 普通竖排容器：输入框 + 滚动体第一次建好就复用，命中表抄副本，**全摘**旧行 -> 两段式重挂 -> 逐行填内容，声明内容高 `m*rowh + (m-1)*800 + 2*1200`）+ `cmp-command-cur` / `-set-cur` / `-move`（夹紧在命中区间内）/ `-cur-src` / `-run`（取 `CP-ACT[源行号]`）/ `-row-of` / `-row-src`（**不新增节点种类**，面板由应用调出来的真组件拼，行是 `C-FORM` + `C-LABEL`） |
| `src/cmp-scene.no` | **组件渲染层（阶段8）+ 主题层（阶段12）**：`cs-layout` / `cs-measure` / `cs-paint` / `cs-hit` / `cs-is-container` + Scene 指令池（rect/fill/text）；容器布局消费 `L-H` / `L-GROW` / `L-AE` / `L-AC` 提示与 `gap` / `pad` 覆盖；`cs-measure` / `cs-layout` 消费 `CMP-SW` / `CMP-SH` 固定尺寸，`cs-paint-leaf` 经 `cs-align-of` / `cs-text-origin-x` 消费 `CMP-ALIGN`；阶段12 加 `CS-TH` 色板 + `cs-theme` / `cs-theme-set` / `cs-theme-reset` / `cs-var-color`（绘制路径所有分支改读主题色，默认值 = 旧常量）；阶段15 加 `cs-is-overlay` / `cs-child-flow`（叠加层不参与流布局，布局末尾在父矩形内居中，绘制最后画，命中先于其它子节点且点不穿 -> `-2`）；阶段16 加 `cs-find-key`（按声明式 key 反查活句柄）+ 叠加层分支改为锚定优先（锚点下方 -> 贴边翻上方 -> 两轴夹紧到父矩形，无锚点 / 锚点找不到则居中）；阶段17 把 `cs-hit` 的叠加层分支分档：模态竖 `-2` 屏障，非模态（`F-PASS`）照常命中、没接住就继续走流子节点；阶段23 加 `C-SCROLL` 三件套 —— 布局两遍（先累加内容高、夹紧 `off` 写 `CMP-SCROLL-MAX`，再按夹紧后的 `off` 排版，子节点不拉伸；**不写回状态**），绘制推 `CS-CLIP` 裁剪矩形后画子树（含叠加层）再恢复，命中包装成「视口外不命中、视口内按全局坐标直接命中」（阶段 24 修正：子节点矩形本身已带 `-off` 偏移，原来多换算了一次 `py + off`）（`cs-hit-inner` / `cs-hit`）；同时给三条指令发射器（`cs-emit-rect` / `cs-emit-fill` / `cs-emit-text`）统一挂上裁剪记录（`cs-emit-clip` + `CS-CF/CX/CY/CW/CH` 池 + `cs-scene-cf/cx/cy/cw/ch` 读取器），`cs-clear` 一并清；注意通用布局分支必须显式排除 `C-SCROLL`（`->` 链不互斥，后跑的赢）；阶段24 把 `C-SCROLL` 布局拆成实测 / 声明两遍：`decl > 0` 时内容高直接用 `CMP-SCROLL-CONTENT`（不再累加子节点），第 j 个儿子排在 `y + pad - off + (CMP-SCROLL-START + j) * (行高 + gap)`（绝对行号，窗口滑到底不会堆在视口顶），`decl <= 0` 保持原顺序排版；`cs-hit` 的包装改成「视口外的点不命中、视口内的点按全局坐标直接 `cs-hit-inner`」（子节点矩形本身已带 `-off` 偏移，原来多换算了一次 `py + off`，大偏移时视口内点不中）；阶段25 让 `C-SCROLL` 布局分支不再要求 `n > 0` —— 过滤列表命中 0 行时内容高就是上下 padding（`maxoff` 夹到 0），否则整个分支被跳过、`cmp-scroll-max` 留着上一次的旧值（滚轮会按旧上限夹紧，清空查询后列表还停在旧偏移），第二遍排版仍在 `decl > 0 && n > 0` 时才做（`n == 0` 时没有子节点要排） |
| `src/app.no` | **应用装配层（阶段9）**：`app-init` / `app-frame` / `app-draw-scene` / `app-poll` / `app-hover` + 窗口尺寸 / 底色 / 坐标换算；阶段23 加 `_noui-clip` / `_noui-clip-clear` 声明 + `APP-WHEEL` 池 + `app-wheel()`（最近一次滚轮有符号增量）+ `app-draw-scene` 按指令逐个设裁剪（`pxi` 定点→像素）+ `app-poll` 解 bit56..63 的 int8 补码增量 |
| `src/dv.no` | **声明式视图层（阶段10）**：`dv-*` 构造器（覆盖全部 83 kind，视图节点 SoA 池）+ `dv-render` / `dv-sync` 调和器（按 `(key, kind)` 复用组件、最小增删改排）+ `dv-act` / `dv-dispatch` 动作数据 + `dv-apply` 状态归约器（SET / TOGGLE / DELTA + clamp）+ `dv-repeat` 重复原语 + `dv-cond` 条件节点 + `dv-lay` 布局提示（`dv-row` / `dv-fill` / `dv-lay-*` 组合子）+ `dv-size` / `dv-align` 尺寸与对齐提示（`DV-SW` / `DV-SH` / `DV-ALIGN`）+ `dv-live-by-key` / `dv-live-deep` / `dv-parent-of-key` + `dv-on*` flags 组合子；阶段12 加 `DV-VAR` 变体池 + `dv-variant` / `dv-var-primary|secondary|ghost|danger` + `dv-theme-set` / `dv-theme-reset`（主题是全局的，不随 `dv-clear()` 清空）；阶段13 加 `DV-BIND` / `DV-BIND-MAX` / `DV-BIND-T`（字符串状态池）+ `dv-bind` / `dv-bind-of` / `dv-bind-max-of` / `dv-bound` / `dv-bound-set` / `dv-bind-t-ensure` / `dv-node-count` + `DV-HOT-*` + `dv-hotkey` / `dv-hot-dispatch` / `dv-hot-count`；阶段14 加 `dv-repeat-items`（文案 / value / 动作 / 载荷四个平行数组 → n 个列表项）/ `dv-rows-del`（删第 i 项返回新长度）+ `DV-A-ITEM`（列表项被点，载荷 = 行号）；阶段15 加 `DV-F-OVL`（64）+ `dv-overlay` / `dv-on-overlay`（叠加层标记，经 `dv-apply-flags` 落到活节点 `F-OVERLAY`）；阶段16 加 `DV-ANCHOR` + `dv-anchor-of` / `dv-overlay-anchor`（叠加层 + 锚点 key，经 `dv-apply-props` 落到活节点 `CMP-ANCHOR`）；阶段17 加 `DV-F-PASS`（128）+ `DV-HOVER` 池 + `dv-hover` / `dv-hover-of` / `dv-pass` / `dv-on-tip`（`dv-apply-flags` 覆盖式同步 `F-PASS`）；阶段18 加 `dv-disabled` / `dv-enabled` / `dv-disabled-of`，`dv-dispatch` / `dv-hot-dispatch` 对禁用节点不出动作（`DV-HOT-VKEY` 存的是声明式 key，先 `dv-node-by-key` 反查）；阶段19 加 `DV-TAB-ACT` 池 + `dv-tabs` / `dv-tab-active-of`（标题条 + n 标题 + 内容容器，标题挂 `DV-A-SET`），`dv-sync` **末尾**按 `DV-TAB-ACT` 调 `tab-select` 覆盖回 `CMP-VALUE`（`cs-paint-tab` 读它画高亮；放末尾是因为 `dv-apply-props` 跑在递归之前，那时容器可能还没孩子）；阶段20 加 `DV-EMPTY-F` + `dv-repeat-items-f`（阶段14 原语多一个 flags 平行数组，短数组 / 空数组补 `dv-on()`）+ `dv-sel-flags(S, slot0, n)`（状态槽非 0 → `dv-on-sel()`，否则 `dv-on()`），`dv-repeat-items` 签名不变、内部转调 f 版；阶段21 加 `DV-A-CHOOSE`(10)（选中并收起：`dv-apply` 一次写两个槽 —— `S[payload] = value`，若 `value2 >= 0` 再 `S[value2] = 0`）+ `dv-select-from(S, parent, key, selslot, openslot, labels, ph, base)`（一行建出 `C-SELECT` 字段 + n 个常驻 `C-LABEL` 选项：字段文案 = `labels[S[selslot]]`（未选 / 越界为空 → 占位符 `ph`），字段挂 `DV-A-TOGGLE(openslot)`、选项挂 `DV-A-CHOOSE(selslot)` 且 `value` = 下标 / `value2` = 展开槽）；阶段22 加 `dv-toast-alive(S, slot, ttl)`（槽存**触发帧**，`t > 0 && dv-frame() < t + ttl` 才活，0 = 没有通知）+ `dv-toast(S, parent, key, slot, text, ttl, base)`（活着才建 `C-POPOVER` + `dv-on-tip()` + 文案 + 关闭按钮，关闭 = `DV-A-SET` 写回 0），并把 `DV-FRAME[0]` 初值设为 1，让 0 成为干净的「从未触发」哨兵；阶段23 加 `dv-scroll(S, key, offslot, step, parent)`（`C-SCROLL`：`value` = `S[offslot]`、`value2` = 步长、`DV-A-CHANGE(offslot)`）+ `dv-apply-props` 的 `VALUE2` 同步补 `C-SCROLL` 分支；阶段24 加 `DV-SCROLL-CONTENT` / `DV-SCROLL-START` 视图池（`dv-clear` 清、`dv-node` 补 0）+ `dv-scroll-content` / `dv-scroll-content-of` / `dv-scroll-start` / `dv-scroll-start-of` 构造器与读取器，`dv-apply-props` 末尾无条件同步到活节点的 `CMP-SCROLL-CONTENT` / `CMP-SCROLL-START`（0 = 没声明，普通滚动不受影响）+ `dv-repeat-at(parent, key0, start, count, kind, texts, values, acts, pays, flags, rowh)`（`dv-repeat-items` 的切片版：只建 `start .. start+count-1`，行 key = `key0 + 绝对行号`（窗口滑动复用同一批组件），`rowh > 0` 时给每行 `dv-size` 定高）+ `dv-list-view(S, key, offslot, step, viewh, rowh, n, texts, vals, acts, pays, key0, parent)`（一行式虚拟列表：可见窗口 `i0 = (off - pad - rowh)/行距 + 1` 夹到 `[0, n-1]`、`i1 = ceil((off - pad + viewh)/行距)` 夹到 `n`，声明内容高 `n*rowh + (n-1)*CS-GAP + 2*CS-PAD`，再走 `dv-scroll` + `dv-size` + `dv-scroll-content` + `dv-scroll-start` + `dv-repeat-at`）；阶段25 加 `dv-win-range(off, viewh, rowh, n, out)`（可见窗口 `[i0, i1)`，结果写进 `out[0]` / `out[1]` —— 形参不能回写所以走数组；`dv-list-view` 也改用它，两套窗口公式只有一个真源）+ `dv-repeat-mapped(parent, key0, start, count, kind, idxs, texts, values, acts, pays, flags, rowh)`（`dv-repeat-at` 的「按下标表取行」版：挂 `idxs[start .. start+count)` 这些**源行**，行 key = `key0 + 源行号`（查询变化 / 窗口滑动都按源行号复用组件），越界 / 负数下标夹到 `[0, m-1]`，`count` 超出表长时只挂到表尾（否则会建出一堆 key 相同的行，`dv-sync` 按 `(key, kind)` 复用会互相覆盖））+ `dv-filter-map(qslot, n, texts, idxs)`（查询来自动态字符串状态 `DV-BIND-T[qslot]`，两边 `to-lower` 后 `str.index` 判命中 —— 大小写不敏感，空查询命中全部；命中行号写进 `idxs`，返回命中数）+ `dv-filter-count`（只要数量不要表的便捷版）+ `dv-filter-list(S, key, offslot, step, viewh, rowh, n, texts, vals, acts, pays, qslot, key0, parent)`（`dv-list-view` 的过滤版：多一个 `qslot`，内容高 = `命中数*rowh + (命中数-1)*CS-GAP + 2*CS-PAD`）；阶段26 加 `dv-sort-run(idxs, n, keys, desc)`（稳定原地插入排序）/ `dv-sort-map(mode, n, keys)`（建 `0..lim-1` 再排序，返回下标表；`lim` 夹到 `keys.len()` 且 ≥ 0；mode 1 升 / 2 降 / 其它源序）/ `dv-group-plan(on, n, grps, plan, out)`（`{}` 短路的 `->` 链：`on == 0` 复制 plan，否则组号变化时写 token `-(g)-1`（负 = 标题），返回混合行数 `m`；`lim` 夹到 `plan.len()`）/ `dv-repeat-plan(parent, key0, hkey0, start, count, kind, plan, texts, vals, acts, pays, flags, names, icolor, hcolor, rowh)`（混合行渲染器：token < 0 挂标题行（key = `hkey0 + 组号`、文案 `names[组号]`、`dv-disabled()` + `hcolor`），token ≥ 0 挂数据行（key = `key0 + 源行号`），行数按**混合行表长度**夹 —— 分组时窗口行数会超过数据行数，用 `texts` 长度夹会把标题切掉）/ `dv-order-list(S, key, offslot, step, viewh, rowh, n, keys, grps, names, texts, vals, acts, pays, modeslot, key0, hkey0, parent)`（`dv-list-view` 的顺序版：mode 0 源序 / 1 键升 / 2 键降 / 3 分组 / 4 分组降；内容高按**混合行数** `m` 算，所以分组后 `maxoff` 也跟着变大）；阶段27 加 `DV-R-REQ/MINL/MAXL/MINV/MAXV/EQ/HAS`（= 1..7，表单校验规则种类）+ `dv-rule-check(v str, spars []str, kinds []i64, pars []i64, base i64, n i64)`（单字段单规则表 → 第一条违反的规则号（**全局规则下标 + 1**，不是切片内序号 —— `msgs` 是逐条规则的扁平表，按字段切片后仍要能直接查到措辞），全过 0；长度类先 `trim`，数值类先 `to-i64`（解析失败算违反），`EQ` 的 `par` = 另一字符串槽号、`HAS` 的 `par` = `spars` 下标；`base`/`n` 越界按「没这条规则」吞掉）/ `dv-rule-msg(code, msgs)`（规则号 → 文案，0 / 越界空串）/ `dv-form-bad(slots, bases, ns, spars, kinds, pars, nf)`（多字段汇总「坏了几项」，`nf` 超表长按表长）/ `dv-field(key, errkey, slot, label, ph, show, spars, kinds, pars, base, n, msgs, parent)`（一行 = `dv-label(key)` + `dv-input(key+1)` + `dv-bind(输入, slot, 0)`，且仅当「有违反 && `show != 0`」时 `dv-label(errkey, 文案)` + `dv-var-danger()`；返回输入句柄 —— **「什么时候显示错误」是另一根轴**，`show` 是揭示槽）；阶段28 加 `dv-table-rows(parent, key0, hkey0, ckey0, start, count, ncols, colws, tw, plan, names, cells, acts, pays, hcolor, rowh)`（混合行表 → 窗口内的表格行：`token < 0` 挂**通栏**组标题（`key = hkey0 + 组号`、文案 `names[组号]`、`dv-disabled()` + `hcolor`、宽 = `tw`），`token >= 0` 挂 `C-GRID` 行（`key = key0 + 源行号`、宽 = `tw`、高 = `rowh`）+ `ncols` 个 `C-LABEL` 单元格（`key = ckey0 + 源行号*ncols + 列号`、文案 `cells[...]`、`colws[c] > 0` 时定宽），行动作 = `acts[源行号]` / `pays[源行号]`；`start` 先夹进 `[0, plan.len()]`、`count` 再按剩余可挂行数夹 —— 两端越界时一行不挂，不兜底成第 0 行）/ `dv-table-list(S, key, hkey, offslot, step, viewh, rowh, plan, ncols, colws, headers, names, cells, acts, pays, key0, ckey0, hkey0, hcolor, parent)`（表头 + 滚动容器 + 可见窗口的行：表头是 `parent` 的**前一个孩子** `C-GRID`（不滚），行高声明为 `CS-PAD + CS-LINE-H`（交叉轴顶对齐，标签正好落在 `y+pad .. y+pad+行高`，比自动量的 `2*pad+行高` 省一行边距）；表宽 `tw = 2*CS-PAD + 列宽和 + (ncols-1)*CS-GAP` 由它自己算；内容高按混合行数 `m` 算，`dv-win-range` 切窗口，`dv-table-rows` 只挂可见行 —— `ncols = 1` 且不分组时与 `dv-order-list` 行为等价）；阶段29 加 `dv-dock-split(key, slot, minw, maxw, gw, parent)`（声明式可拆面板：`C-DOCK` 横向容器 + `gap = gw`（拖杆命中区）+ `DV-A-CHANGE(slot)`（左屏宽的真源）+ `value` / `value2` = 夹紧界；两块面板之间的 gap 不属于任何子节点，`cs-hit` 的自身矩形兜底会把它算到容器头上 —— 所以拖杆就是那条缝，不需要新增节点种类或布局分支；名字带 `-split` 是因为 2 参数的 `dv-dock(key, parent)` 已作为「83 kind 构造器」之一被 `tests/dv.no` 覆盖）+ `dv-apply-props` 的 `VALUE2` 同步补 `C-DOCK` 分支（否则夹紧上限永远读到 0）；阶段31 加 `dv-tree-flat(S, openslot, n, kids0, kids, parents, out, deps)`（**显式栈的迭代式先序**把展开态作用到树上 → 可见行表 + 每行层级；数据形状 = 「先序序列 + 兄弟块相邻」，节点 `i` 的孩子是下标 `kids0[i] .. kids0[i]+kids[i]-1`；用 `with-len(n)` + `sp` 下标模拟栈，避开 `vec.pop()` 的 `%option_i64`）+ `dv-tree-row(parent, key0, v, d, texts, kids, S, openslot, selslot, rowh)`（一行 = `C-FORM` 行（`value` = 节点号、`DV-A-SET(selslot)`）+ 右对齐「缩进 + 箭头」`C-LABEL`（宽 = `层级*缩进 + 箭头宽`，有孩子才给 `v` / `>`，叶子留空但占位，挂 `DV-A-TOGGLE(openslot + 节点号)`）+ 文本 `C-LABEL`；选中态三处一起变 —— `dv-on-sel()` / 行底色 `CS-TH-TRACK` / 文本色 `CS-TH-ACCENT`）+ `dv-tree-view(S, key, offslot, step, viewh, rowh, n, texts, kids0, kids, parents, openslot, selslot, key0, parent)`（一行式树视图 = `dv-scroll` + `dv-scroll-content` + `dv-win-range` + 逐行 `dv-tree-row`，偏移真源是状态槽 `offslot`，行 key = `key0 + 节点号*10000000`（按源节点号，滚动复用同一批组件），内容高 = `m*行高 + (m-1)*间隙 + 2*内边距`）+ `DV-A-FILL = 11`（一次把 `S[payload .. payload+value2)` 全写成 `value`，`value2 <= 0` 不写、回执 0 —— 「全部展开 / 全部收起」只是同一动作的两个操作数）；阶段32 加 `DV-A-RUN = 12`（`S[payload] = value` 写命令码，`S[value2] = 0` 关面板 —— 一个动作写两个槽）+ `dv-command-palette(S, key, openslot, qslot, offslot, cmdslot, n, texts, acts, key0, parent)`（一行式命令面板：`dv-on-overlay()` 的 `C-FORM` 面板根 + `dv-bind` 到查询槽的 `C-INPUT`（只显示不收键盘）+ `dv-lay-grow()` 的 `C-SCROLL` 列表（内容高按命中数算）+ 逐行 `C-FORM` 行 + 文本 `C-LABEL`，行与文本都挂 `DV-A-RUN(cmdslot)`（`value` = 命令码、`value2` = 开关槽），行 key = `key0 + 源行号*100`，游标行 `dv-on-sel()`；登记 / 开关沿 flip / 游标夹紧都放在「关着也跑」的那半段）+ `dv-pal-keys-ensure` / `dv-pal-of`（视图节点 → 面板 key）/ `dv-pal-open-key(S)`（哪个面板开着）/ `dv-pal-move` / `dv-pal-cur-key`（走 `DV-PAL-SRC` 扁平抄本 + 每面板基址 `DV-PAL-SB` 现算，游标移动不重建视图也能立刻回车）/ `dv-pal-reset` / `dv-pal-close` / `dv-pal-type` / `dv-pal-backspace` + `DV-PAL-KEYS` / `-ROOT` / `-OPEN` / `-Q` / `-CMD` / `-CUR` / `-M` / `-WAS` / `-KEY0` / `-SB` / `-SRC` 池（按**面板 key** 存，跨帧存活，`dv-clear()` 不清） |
| `src/dv-app.no` | **声明式应用装配层（阶段11）**：`dva-run(S, title, max-frames)` 主循环（`app-poll` / hover / 命中 / `dva-focus` 焦点交接 / `dva-keyboard` / 按名调 `dv-app-view`·`dv-app-reduce`·`dv-app-click` / 重建视图 / `dv-render` 调和 / `cs-layout` / `cs-paint` / 上屏）+ `dva-frames` / `dva-ops` / `dva-clicks` / `dva-set` / `dva-root` / `dva-px` / `dva-py`；阶段13 加 `dva-sync-binds(root)`（受控输入双向同步）/ `dva-str-get` / `dva-str-set` / `dva-last-get` / `dva-last-ensure`（shadow）；阶段17 加 `dva-sync-hover(S)`（每帧把 hover 写进状态槽）+ `DVA-HIT` / `DVA-MOUSE` 命中缓存（`cs-layout` 之后重算）；阶段18 的 `dva-focus(hit)` 尊重禁用（带 `F-DISABLED` 的节点视同空白，禁用输入框不接焦点）；阶段23 加 `dva-wheel(S, root)`（`app-wheel` 拿增量 → `cs-hit` → 顺 `cmp-parent-of` 父链找最近的 `C-SCROLL` → 读它的 `DV-A-CHANGE` 载荷当偏移槽 → `clamp(cur + dy*step, 0, cmp-scroll-max)` → 变了才 `dva-set`）+ 主循环 `t == 5` 分支（把光标写进 `DVA-PX/PY` 后调 `dva-wheel`）；阶段29 加 `DVA-DRAG` 抓握池（1 槽，存容器句柄，-1 = 没在拖）+ `dva-drag-down(S, root, px, py)`（命中 `C-DOCK` / `C-RESIZABLE` 后先派发认动作、再按「第一块面板的右/下边界 .. +gap」判是不是落在间隙里，是则抓住；返回 1 = 抓住了）/ `dva-drag-move(S, px, py)`（横向 `px - 第一块面板左边`、竖向 `py - 上边`，`dv-clamp` 到视图的 `[CMP-VALUE, CMP-VALUE2]`，变了才 `dva-set`）/ `dva-drag-up()` / `dva-drag-of()`，主循环 `t == 2` 先试拖杆（抓住了就跳过点击路径）、`t == 3` 追加一次 `dva-drag-move`、`t == 6` 调 `dva-drag-up`，退出收尾也松手；阶段30 把 `dva-focus` 拆出 `dva-focus-raw`（点在编辑器里就交出输入焦点，反之点进输入框就交出编辑器焦点，两者互斥）；阶段32 加 `DVA-PAL-FOCUS`（1 槽，存当前接管键盘的面板 key，-1 = 没有）+ `dva-pal-find(hit)`（顺活父链上溯，用 `cmp-key` → `dv-node-by-key` → `dv-pal-of` 找最近声明过面板根的祖先，返回面板 key）+ `dva-pal-keyboard(S, kk)`（`↑` / `↓` 走 `dv-pal-move`，回车取 `dv-pal-cur-key` 后 `dv-dispatch` → `dv-app-reduce` → `dv-app-click`，ESC 走 `dv-pal-close`，退格走 `dv-pal-backspace`，32..126 的可打印字符经 `ED-PRINT` 切片走 `dv-pal-type`），`dva-focus` 开头先问 `dva-pal-find` —— 命中在面板里就把输入 / 编辑器焦点都放掉且**不**把焦点交给面板内的输入框；主循环 `t == 4` 的键盘优先级改成 **面板 > 输入 > 编辑器 > 全局**（`pk >= 0` 时整段归面板）；每帧建视图**之后**调 `dv-pal-open-key(S)` 写 `DVA-PAL-FOCUS`（必须在建视图之后 —— 面板 key 是构建时才登记的）并清输入 / 编辑器焦点；退出收尾也清 `DVA-PAL-FOCUS` |
| `src/components-catalog.md` | 组件清单：86 模块 → Nolang API 映射 + 设计约束 |

`tests/` 演示与测试（独立可运行档）：
| 文件 | 作用 |
|---|---|
| `tests/main-layered.no` | **分层内核版**：Entity/Element/Scene 大写全局池 + 函数封装 + Scene 遍历绘制 |
| `tests/main-app.no` | **组件 + 场景 + 窗口端到端**：组件树 → `cs-layout`/`cs-paint` → Scene → SDL；hover / 点击 / ESC |
| `tests/cmp-scene.no` | 阶段8 纯逻辑：布局 / 测算 / Scene 发射 / 命中 / 复合组件（40 项断言） |
| `tests/app-assemble.no` | 阶段9 装配层纯逻辑：尺寸 / `fx` / 颜色 / 底色 / hover / 布局 / Scene（29 项断言） |
| `tests/main-form.no` | 阶段9 **窗口端到端表单**：输入 / 下拉 / 滑杆 / 勾选 / 开关 / 提交弹窗（`src/app.no` 装配） |
| `tests/dv.no` | 阶段10 声明式层纯逻辑：新建 / 复用 / 改稿 / 删除 / 重排 / 嵌套 / 条件 / flags / 动作 / 重复 / 事件回路 / 83 kind 全可构造 / 命名构造器 / 状态归约器（65 项断言） |
| `tests/dv-layout.no` | 阶段10 声明式布局纯逻辑：提示同步 / 横向 / gap-pad 覆盖 / 主轴 grow / 交叉轴对齐 / C-GRID 回归 / 真实两栏骨架 / 固定尺寸 / 文本对齐（41 项断言） |
| `tests/dva.no` | 阶段11 装配层纯逻辑：输入类 kind 判定 / 焦点交接 / 键盘喂字 / 计数器（18 项断言） |
| `tests/dv-style.no` | 阶段12 主题 / 变体纯逻辑：默认值 = 旧常量 / 设色 / 越界忽略 / 复位 / 变体→主题语义色 / 真实绘制树发色（29 项断言） |
| `tests/dva-bind.no` | 阶段13 受控输入 / 快捷键纯逻辑：绑定元数据 / 快捷键分派 / 双向同步 9 步（18 项断言） |
| `tests/dva-repeat.no` | 阶段14 列表项纯逻辑：构造 / 钳制 / 事件回路 / 删除差量 / 数组删除（23 项断言） |
| `tests/dva-overlay.no` | 阶段15 模态弹层纯逻辑：标记 / 测量 / 居中 / 命中阻隔 / 绘制顺序（17 项断言） |
| `tests/dva-anchor.no` | 阶段16 锚定浮层纯逻辑：标记 / 调和 / 下方优先 / 贴边翻转 + 夹紧 / 命中阻隔 / 绘制顺序（18 项断言） |
| `tests/dva-disabled.no` | 阶段18 禁用态纯逻辑：标记 / 调和（含改回启用清 `F-DISABLED`）/ 派发闸门 / 快捷键闸门 / 焦点闸门 / 命中仍有效 / 按状态派生 flags 的视图写法（23 项断言） |
| `tests/dva-hover.no` | 阶段17 hover 状态 + 非模态叠加层纯逻辑：标记 / 调和（含降级清 `F-PASS`）/ 状态同步 / 命中穿透（对照模态树与无浮层树）/ 绘制顺序 / hover→tooltip 端到端（23 项断言） |
| `tests/dva-sel.no` | 阶段20 多选列表纯逻辑：标记（结构 / key 递增 / 文案 / 每项 flags / 每项动作载荷 / 短数组补默认 / 旧签名回归 / n 收敛）/ `dv-sel-flags` 推导（长度 / 取值 / 负数长度 / 越界槽）/ 调和（活节点 `F-SELECTED`、`F-DISABLED`、换 flags ops=0、禁用项派发不出动作）/ 派发归约（点第 i 项 = `TOGGLE` + 自己的槽）/ `cs-hit`→`cmp-key`→`dispatch`→`apply`→用 `dv-sel-flags` 重建端到端（28 项断言） |
| `tests/dva-toast.no` | 阶段22 通知纯逻辑：标记（alive 边界：0 槽 / 界内 / 界外 / `ttl=0` / 越界槽；死时不建节点；活时 kind = `C-POPOVER`、key、flags 带 `DV-F-PASS` + `DV-F-OVL`、子节点数 = 2、parent、文案、关闭按钮 `DV-A-SET` 载荷 = 触发槽且 value = 0）/ 调和（活 ops = 3；活节点 `F-OVERLAY` / `F-PASS`；`cmp-children` = 2；关闭 ops = 1 且活树里没了）/ 派发归约（点关闭 = `DV-A-SET` + 触发槽，值 0，写 1 个槽；toast 本体无动作）/ `cs-hit`→`cmp-key`→`dispatch`→`apply`→重建端到端（命中 toast / 文案 / 按钮；点关闭后重建 ops = 1 且消失；ttl 边界逐帧 400/401/402 活 ops = 0、403 起 ops = 1 且消失；绘制层文案随存活出现 / 消失；触发按钮 `value = dv-frame()` + `DV-A-SET` 接线与 main-dv 一致）（31 项断言） |
| `tests/dva-scroll.no` | 阶段23 滚动纯逻辑：标记（`C-SCROLL` 的 kind / `value` = `S[offslot]` / `value2` = 步长 / `DV-A-CHANGE` 载荷 = 偏移槽 / flags；改状态重建 ops = 0 且 value 跟随）/ 布局（`off=0` 基线；`off` 生效后行按 −off 上移且行距不变；`cmp-scroll-max` = 内容高 − 视口高；状态写超界 → 夹紧到 max 但**不写回状态**；负数夹紧回 0 且不写回）/ 绘制（滚动子孙的 Scene 指令带裁剪标记，裁剪矩形 = 滚动视口；滚动外的兄弟指令不带）/ 命中（视口内命中正确的行（按全局坐标直接命中 —— 阶段24 修掉了多换算一次 `py + off` 的 bug，断言点从 `py=2200` 改成 `py=7000`）；视口下 / 左外不命中；从整页根命中顺父链到同一行；偏移改变后命中目标跟着变）/ 滚轮（滚一格 → 槽 = step；上界夹紧到 max；已到底不动；下界夹紧到 0；已在顶不动；落在滚动外的兄弟上不动；命中落在滚动容器自身空白处也认；改偏移是纯状态变更，重建 ops = 0 且布局位置真的变了）（33 项断言） |
| `tests/dva-virtual.no` | 阶段24 声明式虚拟列表纯逻辑：标记（`dv-list-view` 建出 `C-SCROLL` 的 kind / `value` = `S[offslot]` / `value2` = 步长 / `DV-A-CHANGE` 载荷 / flags；声明内容高与首个挂载子行号同时出现在视图节点和活节点上；改状态重建 ops = 0）/ 布局（`cmp-scroll-max` = 声明内容高 − 视口高 = 97600；任意时刻只挂可见的 4~5 行；行文案正确；行距 = 行高 + `CS-GAP`；滚到底窗口是第 16..19 行、首行 y = −2400；状态写超界 → 夹紧，首行 y = 15000 且**不写回状态**）/ 绘制（滚动子孙的指令仍带裁剪矩形 = 滚动视口）/ 命中（`off=0` 与 `off=max` 时视口内的点都命中正确的行）/ 滚轮（滚 20 格 → 槽 = 8000，窗口滑到第 1..4 行、首行 y = 200；窗口滑动复用同一批 key；两端夹紧；改偏移重建 ops = 0）/ 复用（根下直接子 = 5 个 = 容器 + 4 行；文案 `v18` / `v19` / `''`；行 key = 718..722 绝对行号）（36 项断言） |
| `tests/dva-filter.no` | 阶段25 声明式过滤列表纯逻辑：标记（`dv-filter-list` 建出 `C-SCROLL` 的 kind / `value` = `S[offslot]` / `value2` = 步长 / `DV-A-CHANGE` 载荷 / flags；声明内容高同时出现在视图节点和活节点上）/ 过滤（空查询 = 全量 20 行；`alpha` 命中 5 行、`ALPHA` 同样 5 行（大小写不敏感）；`eta` 命中 `beta 5..9`；`1` 命中 11 行（`alpha 1` + `gamma 10..14` + `delta 15..19`）；`zzz` 命中 0 行 → 挂 0 行、内容高 0、`maxoff` 0；`gamma 1` 时窗口第 0 行是源第 10 行、`value` = 10（值按**源下标**取，不是窗口位置））/ 布局（内容高随命中数变 = 30600、`maxoff` = 10600；行位 = 窗口序号 × 行距，首行 y = 2400、次行 2400 + 5800；滚到底窗口滑到源 11..14、首行 y = −2400、末行 y = 15000；状态写超界 → 夹紧，首行 y = 15000 且**不写回状态**）/ 绘制（可见行带裁剪矩形 = 滚动视口）/ 命中（`off = 0` 时点源第 6 行、`off = max` 时点源第 8 行，都命中正确的行；视口外不命中）/ 滚轮（滚 20 格 → 槽 = 8000，窗口滑到源 6..9、首行 y = 200；同一批行 → 组件对象复用 `ops = 0`；两端夹紧）/ 映射（`dv-repeat-mapped` 按下标表 `[3,1,0]` 取行 → key 703/701/700、文案 `alpha 3` / `alpha 1` / `alpha 0`；表长 2 而 `count` 5 → 只挂 2 行、key 819/818）（46 项断言） |
| `tests/dva-order.no` | 阶段26 声明式排序 / 分组纯逻辑：标记（`dv-order-list` 建出 `C-SCROLL`：mode 0/1/2 无标题行、mode 3/4 多两行标题；声明内容高按混合行数）/ 排序（`dv-sort-map` 源序 / 键升 `[0,7,4,1,8,5,2,9,6,3]` / 键降；**稳定** —— 同键保持源序；`n` 夹到 `keys.len()`；负数 `n` → 空表；非法 mode 7 → 源序）/ 分组（`dv-group-plan`：`on = 0` 复制；分组 token `[-1,5,6,7,8,9,-2,0,1,2,3,4]`；**组序跟着 plan 走**（源序 plan → 组 2 在前）；空 plan；`n = 0`；plan 短于 `n`）/ 布局（源序内容高 37600 / `maxoff` 21600，分组 44800 / 28800；mode 1/2/3/4/9 的窗口与文案；标题文案 / key / 禁用 + `CS-TH-MUTED`、数据行 `CS-TH-FG`；行位 y = 2400 / 6000；**换模式按源行号复用组件**（`ops` 不涨）；分组滚到近底 → 6 行 `[组1标题, 行0..4]`、行 9 不挂；状态写超界 → 夹紧到 `maxoff` 且不写回，窗口只剩混合表最后一行）/ 绘制（可见行带裁剪矩形）/ 命中（点数据行 → `DV-A-CLICK` 载荷 = 源行号；点标题 → `(0,0)`；视口外不命中 —— 命中根用滚动容器，表单本身是个大矩形）/ 滚轮（滚 20 格 → 偏移 8000、窗口 `[6,7,8,9,-2]`；两端夹到分组 `maxoff`；切回键升后上限缩到 21600）（43 项断言） |
| `tests/dva-valid.no` | 阶段27 声明式表单校验纯逻辑：规则表（4 字段 = 扁平 `kinds`/`pars` 的 `base + n` 切片：必填 + 最短 2 / 必填 + 18..99 / 必填 + 含 `X` / 必须等于槽 0）/ 规则（逐条：必填 / 最短 / 最长 / 最小值 / 最大值含**不可解析算违反** / 与另一槽相等 / 含子串；`trim` 生效；多规则取第一条；`base + n` 切片；`n = 0`；越界 `base` 吞掉；未知种类忽略）/ 汇总（全过 / 坏 1 / 坏 2 / 全坏；`nf = 0`；`nf` 超表长按表长；空规则字段不算坏）/ 视图（揭示槽 0 → 错误行**不存在**；揭示后出现且文案正确 + 危险变体；合法时不建；输入确实绑到字符串槽；提交按钮 flags = f(坏项数)；改值重建同一输入 key 复用同一组件对象；同状态重复 render 零操作）/ 绘制（揭示后错误文案真的画出来；未揭示时场景里没有它）/ 命中（禁用提交被命中也不出动作；合法时提交 = `DELTA(D-SUB)`）（46 项断言） |
| `tests/dva-table.no` | 阶段28 声明式虚拟表格纯逻辑：行（`dv-table-rows` 挂 3 行 2 列：行 kind = `C-GRID` / 每行 `ncols` 个单元格 / 文案 = `cells[源行号*列数 + 列号]` / 行宽 = 声明表宽 / 行高 = `rowh` / 列宽 = `colws`；乱序 `plan` 的行号映射；通栏组标题 = 单个禁用标签、占满表宽、文案 = `names[组号]`；`count` 夹到混合行表长度；`start` 越界 -> 一行不挂）/ 列表（`dv-table-list` 表头两个单元格 + 滚动容器；声明内容高 20 行 = 73600、`maxoff` = 63600；分组 22 行 = 80800 / 70800；窗口切片；状态驱动偏移；换偏移复用同一批行、`ops` = 0；同状态重复 render 零操作；空 plan -> 内容高 0 / `maxoff` 0 / 0 行）/ 绘制（行指令带裁剪矩形 = 滚动视口）/ 命中（点单元格命中该行；派发 = `DV-A-SET` + 载荷 = 7）（32 项断言） |
| `tests/dva-dock.no` | 阶段29 声明式可拆面板纯逻辑：标记（`dv-dock-split` 的 kind = `C-DOCK` / `CMP-LAY` 带 `L-H` / `CMP-GAP` = 声明的拖杆宽 / `CMP-VALUE` = 下限 / `CMP-VALUE2` = 上限 / 派发 = `DV-A-CHANGE` + 载荷 = 状态槽 / flags 可见可用；改状态重建零操作且夹紧界不变）/ 布局（左屏宽 = 状态槽 / 右屏从「左屏右边界 + 间隙」起、吃到 dock 内容右边界 / 两块同高同顶）/ 命中（间隙中点命中容器 / 面板内部命中面板 / 容器内边距命中容器 / 容器外不命中）/ 拖拽（间隙正中间抓住且 `dva-drag-of()` = 容器 / `px = 20000` → 左屏宽 `20000 - 2400 = 17600` / 拖进左屏夹到下限 8000 / 拖出右界夹到上限 28000 / `dva-drag-up()` 后再移动不动 / 面板内部不抓 / 容器内边距不抓）/ 竖拆（`dv-lay(dock, 0, gap, pad)` 抹掉 `L-H` → 上屏高 = 状态槽 / 按 `py` 换算 / `px` 甩出去值不变）/ 重建（拖完改状态 → 重建零结构操作 → 左屏宽跟着变，声明式闭环）（31 项断言） |
| `tests/dva-editor.no` | 阶段30 声明式代码编辑器纯逻辑：着色（`dv-lex-line` 对 `''` / `;abc` / `"hi"` / `42` / `let` / `x` / 空白 / `let x` / `42 43` / `a;b` / `"a" "b"` 的 token 数 / 文案 / 颜色，含**相邻同色合并**、关键字表、`dv-lex-quote` 配对与未闭合、`dv-byte-at` 越界）/ 行模型（`dv-edit-split` + `dv-edit-join` 往返，含 `'a\nb\n'` 的结尾空行保留、`''` 与单行）/ 编辑原语（右移 / 插字符 / 退格 / 回车 / 上下 / **Tab 插入 4 空格且光标前进 4** / 跨行退格并入上行且光标落到拼接处 / 行首退格到顶不再吞字符 / 空文本）/ 窗口（`dv-win-range` 的 `i0` / `i1` / 空表）/ 跟随（光标不动不重排窗口且偏移槽不变 / 光标动了才重排 / 重复调用稳定 / 强制偏移槽不被覆盖）/ 装配（挂载出 `C-SCROLL` + 声明内容高 + 可见行 + 行号文案 / `dv-edit-of(dv-node-by-key(key))` = 文本槽 / 命中编辑器内部任意节点 → `dva-edit-find` 上溯到编辑器 key，根与 -1 不是 / `dva-focus(hit)` → `DVA-EDIT-FOCUS` = 编辑器 key / `dva-edit-keyboard` 喂一个字先进文本状态 / 点空白释放焦点 / 空文本仍有光标 / 重建零结构操作）（61 项断言） |
| `tests/dva-tree.no` | 阶段31 声明式树纯逻辑：拍平（`dv-tree-flat` 的显式栈先序 —— 展开态作用到树上得可见行表 + 每行层级；13 节点 / 根 + src 展开 → 8 行 `[0,1,5,6,7,2,3,4]`、层级 `[0,1,2,2,2,1,1,1]`）/ 行结构（行 `C-FORM` 的 `value` = 节点号 + 挂 `DV-A-SET(selslot)` / 箭头 `C-LABEL` 右对齐、宽度 = `层级*缩进 + 箭头宽`、有孩子才给 `v` / `>` / 叶子箭头空且无动作但仍占位 / 文本 `C-LABEL`）/ 内容高（`m*行高 + (m-1)*间隙 + 2*内边距` = 27200）/ 选中态（行 flags 换 `dv-on-sel()` + 行底色 `CS-TH-TRACK` + 文本色 `CS-TH-ACCENT` 三处一致，换回未选中复原）/ 调和（首帧 1 + 8*3；只换选中 = **零结构操作**且活树颜色跟随；收起子树才增删节点；再展开节点回来）/ 派发归约（点箭头 = `DV-A-TOGGLE(openslot + 节点号)`；点行 = `DV-A-SET(selslot)` 写节点号；叶子箭头 `dispatch` = 0；`DV-A-FILL` 全展开一次写 13 槽、全收起只剩根、`value2 <= 0` 不写且回执 0）/ 端到端（`cs-layout` → `cs-hit` 命中行 / 箭头 → `dv-dispatch` → `dv-apply` → 重建 → 活树跟随；偏移 100px 只挂可见 5 行且首行 = 节点 6、末行 = 节点 4；全部展开 13 行全在且 `cmp-scroll-max > 0`；选中行文本色）（42 项断言） |
| `tests/dva-palette.no` | 阶段32 声明式命令面板纯逻辑：标记（关着不建子树且 `dv-pal-open-key` = -1 / 开着是 `dv-on-overlay()` 的 `C-FORM` / 输入是 `C-INPUT` 且 `dv-bind-of` = 查询槽 / 列表是 `C-SCROLL` 且 8 行 / 行 `value` = 命令码 + `DV-A-RUN(cmdslot)` / `value2` = 开关槽 / 文本 / 行 key 按**源行号** / 游标行 `dv-on-sel()` / 内容高 30400 / 命中数 + 游标 + `dv-pal-cur-key` / `dv-pal-open-key` / 关面板整棵消失）/ 调和（首帧 3 + 8×2 / 活树文本 / 过滤成 4 行（`s` 还命中 `close`）且增删 / 游标移动**零结构操作** / 退格回空查询 8 行全回来 / 关面板活树根消失）/ 派发归约（行 `dispatch` = `RUN(cmdslot)`；`dv-apply` 回执 2 且写命令码 + 清开关槽；过滤 `sa` 2 行 / 过滤 `z` 0 行且游标 -1 且 `cur-key` -1 / 空命中移动不动 / `dv-pal-type` 追加 / `dv-pal-backspace` 退格）/ 端到端（`cs-layout` → `cs-hit` 命中行（最深节点是文本，故断言行或其父）→ `dv-dispatch` → `dv-apply` → 活树；面板焦点下 `↓` → 游标 1 → 回车执行游标行 → 命令码 + 关面板 + 计数；可打印字符进查询串；ESC 关面板；命中面板内输入框 `dva-pal-find` 仍 = 面板 key）（34 项断言） |
| `tests/dva-select.no` | 阶段21 下拉纯逻辑：标记（字段 `C-SELECT` 的 kind / key / 文案 / 占位符 / value / flags，选项 key 递增 / 文案 / `value` = 下标 / `value2` = 展开槽 / `act = DV-A-CHOOSE` 载荷 = 选中槽，字段 `act = DV-A-TOGGLE` 载荷 = 展开槽，子节点数，未选 / 越界时字段文案空）/ 调和（ops = 4；活节点 kind / value / 文案 / 占位符；`select-option-count` / `select-selected` / 选项文案；展开后 ops = 0 + `F-OPEN`；换选中 + 收起后 ops = 0 且文案 / value / selected 跟随）/ 派发归约（字段 `TOGGLE` + 展开槽、选项 `CHOOSE` + 选中槽；`dv-apply` 写 2 个槽；`value2 < 0` 只写 1 个槽）/ `cs-hit`→`cmp-key`→`dispatch`→`apply`→重建端到端（展开后可命中选项、选中并收起、`CS-TH-ACCENT` 计数更高、收起后同一坐标不再命中选项）（32 项断言） |
| `tests/dva-tabs.no` | 阶段19 标签页纯逻辑：标记 / 调和（换页 ops=0、越界收敛）/ 派发归约 / 布局（标题同行 x 递增、容器在条下方）/ 绘制（选中标题独占 `CS-TH-ACCENT`）/ `cs-hit`→`cmp-key`→`dispatch`→`apply`→重建端到端（27 项断言） |
| `tests/main-dv.no` | 阶段10+11+12+13+14+15+16+17+18+19+20+21+22+23+24+25+26+27 **窗口端到端声明式 demo**：`dva-run` 接管主循环，按名提供 `dv-app-view` / `dv-app-reduce` / `dv-app-click`；视图含居中页头 + `dv-row`/`dv-size`/`dv-fill` 定宽两栏 + 重复行 + 组件目录速写；阶段12 在 `dva-run` 前设 9 槽主题、视图里挂 6 处变体；阶段13 把输入框绑到 `DV-BIND-T[0]` 并回显、`r` 键重置；阶段14 三行各挂 `(DV-A-ITEM, 行号)`，点任意一行删掉它；阶段15 `dialog` 按钮写 `D-DIALOG=1`，视图里出现居中的模态对话框（ok / cancel 写回 0）；阶段16 `popover` 按钮写 `D-POP=1`，视图里出现锚在触发按钮下的菜单（`close` 写回 0）；阶段17 `dv-hover(b19, D-TIP)` 让鼠标停在 `dialog` 按钮上时锚在它下面浮出 tooltip（非模态，点得穿），页头回显 `tip=`；阶段18 按状态派生禁用（`nl >= DEMO-MAX-ROWS` 时 `add row` 用 `dv-disabled()`、`nl <= 0` 时 `del row` 禁用），并给禁用的 `add row` 挂 `dv-hover(b16, D-TIP2)` —— 禁用节点照样能被 hover，浮出「at the row cap」解释原因；阶段19 右栏底部加一条三页标签（`dv-tabs(rc, tab, D-TAB, DEMO-TABS, 40)`，页头回显 `tab=`，reset 回到第 0 页），点标题切页时容器与标题条同 key 复用、只换内容子树；阶段20 右栏顶部加一条三行多选（`dv-repeat-items-f(rc, 53, 3, C-RADIO, DEMO-SEL, DEMO-SEL-VALS, DEMO-SEL-ACTS, DEMO-SEL-PAYS, dv-sel-flags(DEMO, D-SEL0, 3))`，每项 `(DV-A-TOGGLE, D-SEL0+i)`，页头回显 `sel=N`）+ `all` / `none` 两个幽灵按钮（`DV-A-CLICK` + `DEMO-CMD-ALL` / `DEMO-CMD-NONE`，命令分支一次写 3 个槽），reset 一并清空选中位；阶段21 左栏下拉换成 `dv-select-from(DEMO, lc, 4, D-CHOICE, D-SOPEN, DEMO-OPTS, 'pick', 4)`（原来是手写 `C-SELECT` + 3 个选项 + `DV-A-OPEN` / `DV-A-SET`，事件侧那两段 select 分支一并删掉），右栏单选组文案改从 `DEMO-OPTS` 读（`dv-demo-opt(i)`），reset 多写一个 `D-SOPEN`，页头回显 `pick=`；阶段22 左栏加 `notify` 按钮（`value = dv-frame()` + `DV-A-SET(D-TOAST)`），视图里 `dv-toast(DEMO, page, 78, D-TOAST, 'saved', DEMO-TOAST-TTL, 79)` 非模态叠加出「saved」，页头回显 `tst=`，reset 多写一个 `D-TOAST`（`src/app.no` + `src/dv.no` + `src/dv-app.no` + `src/cmp-scene.no`）；阶段23 右栏顶部加一条 10 行 / 视口 160px 的滚动列表（`dsc = dv-scroll(DEMO, 55, D-SCROLL, DEMO-SCROLL-STEP, rc)` + `dv-size(dsc, 0, DEMO-SCROLL-VIEW)` + `dv-repeat-items(dsc, 93, ...)`，内容约 336px），新增 `D-SCROLL` 槽（`with-len(18)`）与 `DEMO-SCROLL*` 数据数组，页头回显 `scrl=`，reset 多写一个 `D-SCROLL`，并把 `dv-app-click` 的 CHANGE 分支收紧为只认 `C-SLIDER`（滚动容器的 `DV-A-CHANGE` 走装配层 `dva-wheel`，否则点一下滚动空白会把滑杆值写坏）；阶段24 把右栏顶部那条列表换成 20 行 / 视口 160px 的**虚拟列表**：`dsc = dv-list-view(DEMO, 55, D-SCROLL, DEMO-SCROLL-STEP, DEMO-SCROLL-VIEW, DEMO-SCROLL-ROWH, DEMO-SCROLL-N, DEMO-SCROLL, DEMO-SCROLL-VALS, DEMO-SCROLL-VALS, DEMO-SCROLL-VALS, 93, rc)`（原来是 `dv-scroll` + `dv-size` + `dv-repeat-items(dsc, 93, 20, ...)` 全挂 20 行），内容高 736px，任意时刻只挂可见的 5 行 —— 首帧 `ops` 64 → 59；阶段25 页头加搜索框（`sinp = dv-input(13, 'search list', page)` + `dv-bind(sinp, D-QUERY, 0)`，新增字符串槽 `D-QUERY = 1`，`dv-bind-t-ensure(2)`），右栏那条列表换成 `dv-filter-list(..., D-QUERY, 93, rc)`，页头回显 `match=N`（`nm = dv-filter-count(D-QUERY, DEMO-SCROLL-N, DEMO-SCROLL)`），reset 多写一个 `dv-bound-set(D-QUERY, '')`，首帧 `ops` 59 → 60；阶段26 把「顺序」也变成状态：右栏那条列表换成 `dv-order-list(DEMO, 55, D-SCROLL, DEMO-SCROLL-STEP, DEMO-SCROLL-VIEW, DEMO-SCROLL-ROWH, DEMO-SCROLL-N, DEMO-SCROLL-KEY, DEMO-SCROLL-GRP, DEMO-SCROLL-GNAME, DEMO-SCROLL, DEMO-SCROLL-VALS, DEMO-SCROLL-VALS, DEMO-SCROLL-VALS, D-SORT, 93, 9000, rc)`（键故意乱序 `(i*7)%20`、组号 `i/10`，所以排序 / 分组都真的改变行序），上方加「order」下拉 `dv-select-from(DEMO, rc, 56, D-SORT, D-SOPEN2, SORT-OPTS, 'order', 57)`（`dv-select-from` 第二次出场：同一个原语既做左栏 pick 也做排序），新增 `D-SORT = 18` / `D-SOPEN2 = 19`（`with-len(20)`）与 `SORT-OPTS`（`source` / `key asc` / `key desc` / `group` / `group desc`），页头回显 `sort=`，reset 多写 `D-SORT = 0` / `D-SOPEN2 = 0`；搜索框与 `match=` 回显撤掉（过滤与排序是两根轴，demo 一次只演一根），`D-QUERY` 槽保留，首帧 `ops` 60 → 65；阶段27 把「这个字段合不合法」也变成数据：左栏原本是普通 `C-FORM`，装不下新增的四个字段，改成 `dv-scroll` 滚动容器（`lc = dv-scroll(DEMO, 91, D-LSCROLL, 400, cols)` + `dv-size(lc, 30000, 0)`），上面挂四字段校验表单（`vf = dv-form(310, lc)` + 4 × `dv-field(200/210/220/230, 400/410/420/430, D-VN/D-VA/D-VC/D-VF, ...)`，规则表 `V-KINDS`/`V-PARS`/`V-SPARS`/`V-MSGS`，`V-PARS[7] = D-VN` —— `EQ` 比的是**另一个字符串槽**，0 号槽是页头那个 `type here` 输入框）+ 状态标签（`bad={} submits={}`）+ 主色提交按钮（`DV-A-CLICK` + `DEMO-CMD-SUBMIT`）；提交是显式命令（和 `reset` 同套路，归约器表达不了）：`bad > 0` → 写 `D-VSHOW = 1`（揭示错误行），`bad == 0` → `D-VSUB + 1` + `D-TOAST = dv-frame()`；新增 `D-VSHOW = 20` / `D-VSUB = 21` / `D-LSCROLL = 22`（`with-len(24)`）与字符串槽 `D-VN/D-VA/D-VC/D-VF = 2..5`（`dv-bind-t-ensure(6)`），页头回显 `vsub=` / `lsc=`（后者顺带提示左栏能滚了），reset 多写三个槽 + 清空四个字符串；首帧 `ops` 65 → 76（1 表单容器 + 4 标签 + 4 输入 + 1 状态标签 + 1 提交按钮 + 1 滚动容器 − 原左栏表单容器），`bye … vsub=0 lsc=0`；阶段28 右栏那条 20 行列表升级成两列表格（`dv-table-list(DEMO, 55, 920, D-SCROLL, DEMO-SCROLL-STEP, DEMO-SCROLL-VIEW, DEMO-SCROLL-ROWH, tplan, 2, DEMO-TABLE-COLW, DEMO-TABLE-HEADERS, DEMO-SCROLL-GNAME, DEMO-TABLE-CELLS, DEMO-TABLE-ACTS, DEMO-TABLE-PAYS, 93, 900, 9000, CS-TH-MUTED, rc)`，`tplan = dv-demo-order-plan(DEMO)` 是阶段26 那条纯函数链的 demo 侧抽取），左栏让宽 30000 → 22000、右栏视口 16000 → 11200，首帧 `ops` 76 → 83；阶段29 把左右两栏这一行从 `dv-row` 换成 `dv-dock-split(95, D-DOCK, 12000, 42000, 800, page)` + `dv-lay(cols, dv-lay-h-grow(), 800, 0)`（中间那条 8px 的缝就是拖杆，`dv-size(lc, dk, 0)` 的 `dk = DEMO[D-DOCK]` 是左屏宽的真源），新增 `D-DOCK = 23`（`with-len(24)` 刚好用满）与 `DEMO-DOCK-KEY/GAP/MIN/MAX/DEF`，页头回显 `dock=`、`bye` 也带 `dock=`，节点数不变所以首帧 `ops` 仍是 83；阶段30 左栏底部加声明式代码编辑器（`dv-code-editor(DEMO, DEMO-ED-KEY, D-ED-TEXT, D-ED-OFF, DEMO-ED-STEP, DEMO-ED-VIEW, DEMO-ED-ROW, DEMO-ED-GUTTER, DEMO-ED-KEY0, lc)` + `dv-size(ed, dk, DEMO-ED-VIEW)`，上面挂一个 `editor` 标题标签，初始文本 = 一段 noui 代码 `DEMO-ED-CODE`，行高 24px / 视口 144px / 行号槽 48px / 滚轮步长 32px），新增 `D-ED-OFF = 24`（`with-len(25)`）与字符串槽 `D-ED-TEXT = 6`（`dv-bind-t-ensure(7)`），页头回显 `edoff=`、`bye` 也带 `edoff=`，reset 多写 `D-ED-OFF = 0` + 把 `D-ED-TEXT` 设回初始文本；首帧 `ops` 83 → 105（1 个标题标签 + 编辑器 21 个节点：滚动容器 + 内容容器 + 4 行，光标所在行把一个 token 拆成「前缀 / 光标 / 后缀」所以多 2 个）；阶段31 左栏顶部加声明式树（`dv-label(89, 'tree', lc)` + `dv-tree-view(DEMO, 980, D-TOFF, 3200, 16800, 2400, 13, DEMO-TREE-TEXTS, DEMO-TREE-K0, DEMO-TREE-KN, DEMO-TREE-PAR, D-TOPEN, D-TSEL, 9800, lc)` + `dv-size(tr, dk, 16800)`，下方两个幽灵按钮 `expand all` / `collapse all`（同一个 `DV-A-FILL`，`value` 一个 1 一个 0，载荷 = `D-TOPEN`）），新增 `D-TOPEN = 25` / `D-TSEL = 38` / `D-TOFF = 39`（`with-len(40)`）与 `DEMO-TREE-*`（`DEMO-TREE-N = 13`、`DEMO-TREE-KEY = 980`、`DEMO-TREE-KEY0 = 9800`、`DEMO-TREE-ROW = 2400`、`DEMO-TREE-VIEW = 16800`、`DEMO-TREE-STEP = 3200` + `DEMO-TREE-TEXTS` / `-K0` / `-KN` / `-PAR` 三组数据 —— 文案数组用 `with-len` + 逐项写，因为模块级 `[]str` **字面量**在函数体里读出来是空的，见 `ARCHITECTURE.md §5.25`），页头回显 `tsel=` / `toff=`、`bye` 也带，reset 多写展开槽（根 + src 展开、其余收起）+ `D-TSEL = -1` + `D-TOFF = 0`，启动处显式写 `DEMO[D-TOPEN] = 1` / `DEMO[D-TOPEN+1] = 1` / `DEMO[D-TSEL] = -1`；首帧 `ops` 105 → 124（1 个标题标签 + 树 8 行 × 3 + 滚动容器 + 2 个按钮 = 1 + 24 + 1 + 2），之后 899 帧零结构操作，exit 0（连跑两次一致）；阶段32 树下面加主色 `palette` 按钮（`DV-A-SET(D-PAL-OPEN)` + 快捷键 `p`）与 `dv-command-palette(DEMO, 99, D-PAL-OPEN, D-PAL-Q, D-PAL-OFF, D-PAL-CMD, 8, DEMO-PAL-TEXTS, DEMO-PAL-ACTS, 2000, page)`（面板根 99 / 输入 100 / 列表 101，行 key `2000 + 源行号*100` —— 避开编辑器 960 / 9700+ 与树 980 / 9800+ 的 key 段），新增 `D-PAL-OPEN = 40` / `D-PAL-OFF = 41` / `D-PAL-CMD = 42`（`with-len(44)`）与字符串槽 `D-PAL-Q = 7`（`dv-bind-t-ensure(8)`），页头回显 `pal=`、`bye` 也带 `pal=`，reset 多写 `D-PAL-OPEN = 0` / `D-PAL-CMD = 0` + `dv-bound-set(D-PAL-Q, '')` + `dv-pal-reset(99)`；执行走显式命令 `pay == D-PAL-CMD`（归约表达不了「顺带弹个通知」→ `D-TOAST = dv_frame()`）；首帧 `ops` 124 → 125（多的 1 个是触发按钮，面板关着时只登记 key 不建子树），把面板打开跑一遍是 144（再多 19 个节点 = 面板根 + 输入 + 列表 + 8 行 × 2），`bye … pal=0`，exit 0（连跑两次输出逐字节一致，只有 window handle 这个指针不同） |
| `tests/cmp-tree.no` | 阶段33 命令式树纯逻辑：构造（kind = `C-TREE` / `value` = -1）/ 模型（`cmp-tree-add` 的 first-child + next-sibling 链与 `cmp-tree-kids`）/ 拍平（显式栈先序，全收起 2 行 → 展开 `r0` 4 行 → 再展开 `a0` 5 行）/ 两段式重建（行数 = 可见节点数、行 → 节点映射、箭头标签、叶子箭头留空占位）/ 选中 / 二次 sync（旧行摘掉不翻倍）/ 命中上溯 / 两树隔离（36 项断言） |
| `tests/main-tree.no` | 阶段33 **窗口端到端命令式树 demo**：左 `C-SCROLL` 包 `cmp-tree()`（19 节点全展开 45600 > 视口 39600 所以滚轮真能用）+ 右详情面板；点行选中 / 点箭头切换 / ↑↓ 移动 / ←→ 收起展开 / Enter / 滚轮（命中顺父链找到 `C-SCROLL` 才滚，夹紧到 `cmp-scroll-max`）/ `e` `c` 全展开全收起 / `r` 重置 / ESC `q` 退出（900 帧 `bye frames=900 clicks=0`） |
| `tests/cmp-editor.no` | 阶段34 命令式代码编辑器纯逻辑：构造 / 文本模型（`set-text` 保留末尾空行、`del-line` 真少一行、`ins-line` 插一行）/ 夹紧（行阵列 / 光标行列 / 空文本）/ 编辑原语（插字符 / 退格含跨行并入 / 回车 / Tab 4 空格）/ 移动（左右 / 上下 / 跨行 / 行首行尾夹紧）/ 按键分派（`ED-K-*` / `ED-PRINT` / 8 / 13 / 9）/ 窗口（`cmp-win-range` 的 `i0` / `i1` / 空表）/ 跟随（光标没动不重排、`ED-SEEN`）/ 两段式重建（行数 = 可见行数、行号文案、光标拆段、内容高 / 起始行号）/ 着色（关键字 / 字符串 / 注释 / 数字 / 标识符 / 空白）/ 多编辑器隔离（65 项断言） |
| `tests/main-editor.no` | 阶段34 **窗口端到端命令式编辑器 demo**：左 `cmp-editor()`（`L-GROW`，`sh` 跟窗口高）+ 右状态面板（lines / cursor / offset / rows / keys+clicks）；打字 / 退格 / 回车 / Tab / 方向键 / 点行跳光标 / 滚轮 / `r` 重置 / ESC `q` 退出。重建段平铺在主循环**顶层**（阶段34 时 `cmp-editor-sync` 包进函数会拿到 `undef` 句柄，2026-11-22 已修，见 ARCHITECTURE §5.28），900 帧 `bye frames=900 keys=0 clicks=0 rows=7` + `editor render OK` |
| `tests/cmp-table.no` | 阶段35 命令式虚拟表格纯逻辑：构造（kind = `C-TABLE` / `value` = 列数 / `value2` = 行数）/ 模型（表头定义列数、单元格行主序、列宽 0 = 自适应）/ 键 / 两段式重建（表头 + 滚动体 + 可见行数、内容高 33600、空表头 0 行）/ 选中 / 命中上溯（行 / 列 / 行列出参）/ 偏移 / 两表隔离（句柄状态池各自独立）/ 排序 / 稳定性 / 降序 / 空表 / 重定义表头（57 项断言） |
| `tests/cmp-dock.no` | 阶段36 命令式可拆面板纯逻辑：标记（kind / 可拆标记 / `L-H` / gap / pad / `value` / `value2` / 位置初值 / 改位置不动夹紧界）/ `ct-clamp`（上下界 + `hi <= 0` 不夹上限）/ 布局（dock 与两屏的 rect、间隙宽度、改位置后重排）/ 命中（间隙 -> 容器、面板内部 -> 面板、容器内边距 -> 容器、容器外 -> 不是）/ 拖拽（抓住 / px 换算 / 上下界夹紧 / 松手后不动 / 面板与内边距不抓 / 容器外不抓 / 夹紧界没被写掉）/ 竖拆（按 `py` 换算、`px` 不参与）/ 双 dock 隔离 / 普通 `C-DOCK` 不抓（58 项断言） |
| `tests/main-table.no` | 阶段35 **窗口端到端命令式表格 demo**：左 `cmp-table(3, 20)`（`L-GROW`，`sh` 跟窗口高）+ 右状态面板（sel / cell / off / max / rows / mode / keys+clicks）；点行选中 / 点单元格报源行:列 / `1` `2` `0` 升序降序源序 / 滚轮（命中链上有表格根才滚，夹紧到 `cmp-scroll-max`）/ `r` 重置 / ESC `q` 退出，900 帧 `bye frames=900 keys=0 clicks=0 rows=11 sel=-1` + `table render OK`。分支体多句一律**换行**写（`;` 是行注释，见 ARCHITECTURE §5.29） |
| `tests/main-dock.no` | 阶段36 **窗口端到端命令式可拆面板 demo**：`cmp-dock()` + `cmp-dock-split(d, 12000, 60000, 1200)`（`L-GROW`，`sh` 跟窗口高），左 `explorer` 12 行标签、右 `detail` 5 个状态标签；左键按下先试 `cs-dock-down`（抓住就置 `dk-drag`，不走点击路径），移动时 `cs-dock-move` 换算光标，抬起 `cmp-dock-up` 松手；每帧把 `DK-SPLIT-V` 同步到左屏 `cmp-set-sw`；点行选中 / `r` 重置 / ESC `q` 退出，900 帧 `bye frames=900 split=12000 sel=-1 clicks=0 moved=0` + `dock render OK`，两次运行逐字节一致 |
| `tests/cmp-command.no` | 阶段37 命令式命令面板纯逻辑：构造（kind = `C-COMMAND` / 无子）/ 命令表（`add` 后 `count`）/ 查询编辑（`type` / `backspace` / 越界退格不动）/ 两段式重建结构（直接子 == 2、`C-INPUT` + `C-SCROLL`、`sh` = 行高、滚动体 `L-GROW` / pad 1200 / gap 800、内容高 37600、起始 0、8 行、行是 `C-FORM` + 1 个子、选中行 `F-SELECTED` + 底色 + 文本色 = accent、行源行号 0/1/7）/ 命中上溯 / 游标与执行 / 导航夹紧（`move` 上下界）/ 过滤（`file` 4 命中、`FILE` 大小写不敏感、`save` 2 命中且内容高 16000）/ 空命中（`cur` = -1 / `cur-src` = -1 / `run` = -1 / 0 行 / 内容高 2400）/ 偏移（`off` 0 / 4000 / 999999 三档的起始行号与行数）/ 重复 sync（句柄复用、子链不累积）/ 双面板隔离（共享命令表、查询 / 游标 / 偏移各自独立）（90+ 项断言） |
| `tests/main-command.no` | 阶段37 **窗口端到端命令式命令面板 demo**：12 条命令的模态面板（`cmp-command()` + `F-OVERLAY` + `sw` 480000 / `sh` 34000）+ 主界面 5 个状态标签；打字过滤（32..126 经 `ED-PRINT` 切片）/ ↑↓ 导航 / 回车执行游标行 / 退格 / 点行执行 / 点面板外（`cs-hit` = -2）关闭 / `p` 开 / ESC `q` 退出；面板打开时每帧在主循环**顶层** `cmp-command-sync`（经函数中转会拿到错位的子链），900 帧 `bye frames=900 rows=8 keys=0 clicks=0 runs=0` + `command render OK` |
| `tests/cmp-input.no` | 阶段38 命令式输入框富文本 / 语法高亮纯逻辑：构造 / placeholder / 初始光标 / `append` 旧语义 / `set-caret` 夹紧 / 中段 `insert` / 退格（`caret`=0 无操作）/ 前删 / `move` 夹紧 / `set` & `clear` 重置光标 / disabled 写操作全无效 / 词法（段数 == 4、`'a = '`/`'1'`/`' '`/`'; hi'` 配色、拼接 == 原文、开关）/ 渲染（纯文本 3 条 vs 高亮 6 条、注释色与数字色都在 Scene 里、光标落 token 内与末尾）（26 项断言） |
| `tests/main-input.no` | 阶段38 **窗口端到端输入框 demo**：两个字段（一个开高亮、一个纯文本，同一段样例文本），点击聚焦 / 失焦、打字在光标处插入 / 退格 / 前删 / ←→ 移光标、`p` 切高亮、`r` 重置、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 value=let x = 42 ; hi caret=15 lex=1 tokens=5` + `input render OK` |
| `tests/cmp-textarea.no` | 阶段39 命令式多行文本域纯逻辑：构造 / placeholder / 空文本算 1 行 / 行几何（`line-count` 2、`line-start` 0 与 3、`line-len` 2+2、`line-text`、行号越界夹到最后一行）/ 光标行列（0、2、3、4 四个位置）/ 上下移保持列 + 列夹紧（`abcdef`↑`xy` 夹到 2）+ 首尾行不动 / 行中插 `\n` 多一行且光标落新行行首 / 行首退格合并上一行 / 行尾前删合并下一行 / disabled 写无效 / 视口（`set-off` 夹 0、`follow` 上滚 / 不动 / 下滚、`cap<=0` 按 1）/ 渲染（视口内 3 行、视口外两行不进 Scene、光标滚出后视口跟随到 `off=2`、placeholder）（34 项断言） |
| `tests/main-textarea.no` | 阶段39 **窗口端到端多行文本域 demo**：一个大字段（48000 × 16000，视口 6 行）+ 状态标签；点击聚焦 / 失焦、打字 / 回车换行 / 退格 / 前删 / ↑↓←→（上下走 `ta-move-up` / `-down`）、`r` 重置、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 value=let x = 1¶let y = 2¶; done caret=26 line=2 col=6 off=0 lines=3` + `textarea render OK` |
| `tests/cmp-number.no` | 阶段40 命令式数字输入 / 步进器 / 搜索框纯逻辑：构造（三个 kind、初始值 0、步长默认 1）/ 值域与步长读写（`step-set` 非正数按 1）/ 吸附（23→20、25→30、27→30、-5→0、200→100）/ `hi<=0` 不夹上限 / `num-set` 同步 `CMP-TEXT` / `num-bump`（`dir*step`、disabled 不动）/ `num-commit`（合法写回、`' 77 '` 因 `to-i64` 不裁空白而失败、`'abc'` 与空串失败且不动值、`'500'` 夹到 100）/ `search-query` / `search-clear` / `search-hit`（命中 1、中间 0、越上边界 0）/ `stepper-hit`（-1 / 1 / 0 / 越界 0、窄控件按钮对半分）/ 渲染（数字与步进器值都进 Scene、搜索有文本时画清除钮、清空后不画）/ 几何（数值右对齐落点 = 右边界 − 文本宽、步进器值居中、减号横杠与加号竖杠落在左右钮上）（42 项断言） |
| `tests/main-number.no` | 阶段40 **窗口端到端输入族 demo**：数字输入（20000 宽，值域 0–100 / 步长 5）+ 步进器（24000 宽，值域 0–100 / 步长 10）+ 搜索框（32000 宽）+ 状态标签；点击聚焦 / 失焦、点步进器左 / 右钮 `stepper-hit` 命中后 `num-bump`、点搜索右端 `search-hit` 命中后 `search-clear`；键盘按焦点分流（数字输入：数字键入 + 回车 `num-commit` + ↑↓ `num-bump`；步进器：↑↓←→ `num-bump` + 回车 `num-commit`；搜索：文本 + 退格 + 前删 + ←→）、`r` 重置、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 num=40 stepper=50 search=` + `number render OK` |
| `tests/cmp-otp.no` | 阶段41 命令式 OTP 验证码输入纯逻辑：构造（`cmp-otp-input(len)` 槽数入 `CMP-VALUE`、`len <= 0` 按 1 槽、空码）/ 写数字（`otp-set-digit` 定长补空格、非 0..9 清空、写活动槽）/ `otp-put` 跳**下一个空槽**（连写、满槽停末槽、从空槽起跳）/ 聚合（`otp-filled` / `otp-complete` / `otp-digits` 去空格 / `otp-value`）/ `otp-clear` / `otp-backspace`（活动槽有数字清它、否则回退清上一格、第 0 槽无数字不动）/ `otp-delete` 只清不移动 / 左右夹紧 / `otp-set` 灌入（只取数字、忽略多余、活动槽回 0）/ disabled 全写无效 / 槽格几何（`otp-slot-w` 按可用宽均分且不低于 1200、`otp-slot-x` 累加格宽 + 格距 800）/ `otp-hit`（命中第几槽、格距不算、上下越界 -1）/ 渲染（`cs-measure` 宽度 = 槽数 × 格宽 + (槽数-1) × 800、`cs-paint-otp` 每槽一格 + 数字居中 + 聚焦活动槽四条强调描边、空槽竖光标、未聚焦控件不描边）（48 项断言） |
| `tests/main-otp.no` | 阶段41 **窗口端到端 OTP demo**：6 槽（预置 `'123456'`）+ 4 槽（预置 `'2468'`）+ 状态标签；点击按 `otp-hit` 选中槽、键盘按焦点分流（数字 `otp-put` / 退格 / 前删 / ←→↑↓ / `c` 清空 / `r` 重置 / `q` / ESC 退出）、状态栏回显 `6-slot: {v} (cur {c}, filled {f}/{n}) | 4-slot: …`，900 帧 `bye frames=900 keys=0 clicks=0 otp=123456 cur=0 otp2=2468 cur2=0` + `otp render OK` |
| `tests/cmp-combobox.no` | 阶段42 命令式 combobox 可输入下拉纯逻辑：构造（`cmp-combobox()` 空查询 / 0 选项 / 高亮 -1 / 选中 0）/ 加选项（空查询 = 全选，返回下标）/ 查询过滤（`'ap'`→Apple、`'AN'`→Banana、`'z'`→0 且高亮 -1、清空→3 且高亮回 0、越界匹配下标 -1，大小写不敏感）/ 匹配反查（`match-index-of` 命中 1、自身 -1）/ 高亮夹紧与移动（`set(-5)`→-1、`set(99)`→2、`move` 到顶 / 底都夹紧）/ 选中（`choose` 写查询并收起、匹配表跟着变；`choose-match` / `apply`）/ 编辑查询（`insert` 追加 + 光标推进 + 重算匹配；`backspace` / `delete` 复用输入框光标语义；`clear` 清空 + 光标归零）/ disabled 全写无效 / 测算与布局（收起 6400、展开按最宽匹配项 9600，面板行高 2400、行距 800）/ 渲染（`'v'` 箭头、三个选项文本、高亮行 `CS-TH-ACCENT` 底、收起后选项文本消失）/ 命中（展开点选项 0 / 1 得选项句柄、点字段得 combobox 自身、收起后 -1）（41 项断言） |
| `tests/main-combobox.no` | 阶段42 **窗口端到端 combobox demo**：水果（Apple / Banana / Cherry / Durian，预置选中 Banana）+ 颜色（Red / Green / Blue，预置选中 Blue）两个 + 状态标签，默认展开水果那个；点击展开面板按 `combobox-match-index-of` 反查后 `combobox-choose`、点字段开关 `F-OPEN`；键盘按焦点分流（字母 `combobox-insert` 过滤并自动展开、退格 / 前删、↑↓ `combobox-highlight-move`、回车 `combobox-apply`、`c` 清空、`r` 重置）、Esc 先收起再退出、`q` 退出，900 帧 `bye frames=900 keys=0 clicks=0 cb1=Banana sel1=1 match1=1 open1=true cb2=Blue sel2=2 open2=false` + `combobox render OK` |
| `tests/cmp-rating.no` | 阶段43 值域型展示控件纯逻辑：**slider 下限回归**（`cmp-slider(20,100)` 的 `slider-min`/`-max` 与 `slider-value-at` 在 0 / 5000 / 10000 三点的采样 = 20 / 60 / 100、`slider-set` 夹紧到 `[20,100]`、`min == 0` 的旧行为不变）/ rating（构造、`rating-max`/`-value`/`-set` 夹紧 `0..max`、disabled 写无效）/ rating 命中（第 0 / 1 / 4 颗星、右边界 `x + max*cell` 外、下方、上方）/ rating 测算与渲染（`cs-measure` = `5*2400` × 行高、5 个 `*` 前 4 个组件色、最后 1 个 `CS-TH-MUTED`）/ pagination（构造、`pagination-page`/`-total`/`-clamp`/`-set`/`-prev`/`-next`、只有 1 页时夹在 1、disabled 写无效、`pagination-label` = `5/12`）/ pagination 命中（0 上一页 / 1 标签 / 2 下一页 / 上下越界 -1 / 控件太窄一律 -1）/ pagination 测算与渲染（intrinsic `2*4000 + 标签宽` × `CS-BTN-H`、`<` `>` 与标签、到顶时 `<` 转 MUTED、翻到最后一页 `>` 转 MUTED 且 `<` 恢复）/ empty（标题 + `cmp-set-text2` 描述、有描述两行高、无描述单行高、`cs-measure` 取标题 / 描述里更宽的、两行都进 Scene）（54 项断言） |
| `tests/main-rating.no` | 阶段43 **窗口端到端值域型展示控件 demo**：`cmp-slider(20,100)`（初值 40）+ `cmp-rating(5)`（3 星）+ `cmp-pagination(12)`（第 1 页）+ `cmp-empty`（标题 + 描述）+ 三条状态标签；点击按 `rating-hit` / `pagination-hit` / `slider-value-at` 分别设星数 / 翻页 / 设值，键盘 `a` `d` 星数、`z` `x` 翻页、`s` `w` 滑条、`e` 空态描述开关、`r` 重置、`q` / ESC 退出；状态栏实时回显 `slider at-left/at-mid/at-right` 三个采样点（20 / 60 / 100），900 帧 `bye frames=900 keys=0 clicks=0 slider=40 rating=3/5 page=1/12 label=1/12` + `rating render OK` |
| `tests/cmp-alert.no` | 阶段44 提示族纯逻辑：level 语义（`LV-*` 四档、`lv-slot` 映射 `0->2` / `1->7` / `2->-1` / `3->8`、`msg-level` / `msg-set-level`、未知 level 按 info 画、disabled 写无效）/ `cs-level-color` 四档 + 未知值 / `cs-level-glyph` 四个 ASCII 字形 / alert（`alert-closable` / `-set-closable` / `alert-close-w` / `alert-close-x` / `alert-hit` 的 `-1` 没命中 / `0` 主体 / `1` 关闭钮、关闭钮右缘是主体、不可关闭时整块都是主体、disabled 写无效）/ notification（`ntf-timeout` / `ntf-remain` / `ntf-set-timeout` / `ntf-set-remain` / `ntf-ratio` 的夹紧与 `total <= 0` -> 0、disabled 写无效）/ 三者测算（message `文本宽 + 1200 + 2400 + 400` × 行高、短文本夹到 `CS-MIN-LEAF-W`；alert 关闭钮加在夹紧前所以 `'hi'` 可关闭 = 8800；notification 多一行 `lv-progress-h`）/ 三者渲染（左色条 = `cs-level-color`、字形落在居中格、文本 `CS-TH-FG`、alert 的 `'x'` 只在 closable 时出现、notification 的轨道是 `CS-RECT` + 进度条长度 = `ratio`）（62 项断言） |
| `tests/main-alert.no` | 阶段44 **窗口端到端提示族 demo**：`cmp-message`（info）+ `cmp-alert`（danger，可关闭）+ `cmp-notification`（warning，5s）+ 三条状态标签；点击 alert 右端 `'x'` 把 `closable` 关掉（文案同步改成 closed），键盘 `l` `t` `n` 循环三者 level、`c` 开关 closable、`,` 扣剩余时间、`.` 重置剩余时间、`r` 全部重置、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 msg-level=0 alert-level=3 closable=1 ntf-level=2 ntf-ratio=10000` + `alert render OK` |
| `tests/main-bubble.no` | 阶段45 **窗口端到端会话族 demo**：`cmp-bubble('left bubble')`（pos 0）+ `cmp-bubble('right bubble')`（pos 1）+ `cmp-speech('speech with lang')`（`zh-CN`）+ `cmp-speech('speech no lang')`；点击左气泡翻面、点击带标签的语音泡开关标签行，键盘 `l` 翻 b1、`r` 翻 b2、`g` 开关 sp 标签、`h` 开关 sp2 标签、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 b1-pos=0 b2-pos=1 sp-lang=zh-CN sp2-lang=` + `bubble render OK` |
| `tests/cmp-bubble.no` | 阶段45 会话族纯逻辑：bubble API（`C-BUBBLE`、默认 pos 0、`CMP-TEXT`、`bubble-pos` / `bubble-set-pos` 的夹紧 `-5->0` / `9->1`、disabled 写无效、`bb-pad` / `bb-tail` = 1200）/ 测算（`'hello'` 与 `'hi'` 都因 `CS-MIN-LEAF-W` 夹到 6400 × 4800，`'hello world'` = 11200 × 4800）/ 渲染（底色方块、pos 0 文本在 `+1200`、pos 1 文本在 `右缘-1200-文本宽`、尾巴方块 1200 × 1200 落在底边 `bh-600`、pos 1 尾巴在 `右缘-1200-1200`）/ speech API（`C-SPEECH`、`speech-lang` 默认 `''`、`speech-set-lang`、disabled 写无效）/ 测算（有标签多 `CS-SEP-H` + `CS-GAP` + 一行，`'hi'` + `'zh-Hans-CN'` 取更宽的标签 = 10400 × 8100）/ 渲染（文本在 `+1200`、分隔线 100 高、标签在 `分隔线 + 800`、无标签时没有分隔线也没有标签文本）（28 项断言） |
| `tests/main-meta.no` | 阶段46 **窗口端到端元数据族 demo**：`cmp-attachment('report.pdf')`（size 2048）+ `cmp-clipboard()`（内容 `'hello from clipboard'`）+ `cmp-index-path()`（段 `home` / `user` / `docs`）；点击附件循环尺寸文案（12 B / 2 KB / 1 MB）、点击剪贴板开关内容、点击路径条加段 / 清空（满 5 段后清空），键盘 `a` / `c` / `i` / `x` 同效、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 att-size=2048 clip-len=20 ip-segs=3` + `meta render OK` |
| `tests/cmp-meta.no` | 阶段46 元数据族纯逻辑：attachment API（`C-ATTACHMENT`、默认名 / 尺寸 0、`att-set-size` 负数夹到 0、`att-set-name`、disabled 写无效、`att-icon` / `att-pad` / `att-gap`）/ 尺寸文案（`12 B` / `1023 B` / `1 KB` / `1 MB` / `2 KB`）/ 测算（`'a.txt'` + `2 KB` = 14400 × 4000，`'x'` + `2 KB` = 11200 × 4000）/ 渲染（图标方块 3200 在 `+1200` / `+400`、文件名在 `+5200`、尺寸文案右对齐 muted）/ clipboard API（`C-CLIPBOARD`、默认空、`clip-set-content`、`clip-len`、disabled 写无效）/ 测算（`'hello'` = 9600 × 4000）/ 渲染（字段底 `CS-TH-FIELD`、复制方块 2400 在右端、内容文本）/ index-path 段池（`C-INDEX-PATH`、默认 0 段、`ip-add-seg` / `ip-seg` / 越界读空串、`ip-sep` = `' / '`、disabled 写无效、`ip-clear` 后可再加）/ 测算（`'a'` / `'bb'` / `'ccc'` = 12000 × 4000）/ 渲染（各段位置 `+1200` / `+4400` / `+8400`，分隔符 muted）（46 项断言） |
| `tests/main-picker.no` | 阶段47 **窗口端到端输入族 demo**：`cmp-color-picker()`（hue 213）+ `cmp-date-picker()`（2026-11-21）+ 标题 / 提示 / 两行状态；点击取色器循环 hue（213→0→120→240→213）、点击日期翻下一个月（12 月回绕到 1 月），键盘 `o` / `d` 同效、`y` 在 2026↔2024 间切年、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 hex=#3BD9EB hue=213 date=2026-11-21` + `picker render OK` |
| `tests/cmp-picker.no` | 阶段47 输入族纯逻辑：color-picker API（`C-COLOR-PICKER`、默认 `0x4A90E2FF`、四通道 74 / 144 / 226 / 255、`cp-hue` = 213、`cp-hex` = `'#4A90E2'`）/ hue→RGB 正算（0→`0xEB3B3BFF`、120→`0x3BEB3BFF`、240→`0x3B3BEBFF`、360 回绕、越界夹 0/360）/ RGB→hue 反算（红 0 / 绿 120 / 蓝 240 / 灰 0 / 黄 60 / 青 180 / 品红 300）/ 单通道写（`cp-set-red` / `-green` / `-blue` / `-alpha` 及夹紧、disabled 写无效）/ 测算（15200 × 4000）/ 渲染（色板方块 3200 在 `+1200` / `+400`、`'#4A90E2'` 在 `+5200`、`'213'` 在 `+11600` muted）/ date-picker API（`C-DATE-PICKER`、默认 2026-01-01、`dp-year` / `dp-month` / `dp-day`、闰年判定、当月天数、`dp-set-month` / `-year` / `-day` / `dp-set-date` 重夹日、`dp-next-month` 回绕、disabled 写无效）/ 测算（10400 × 4000）/ 渲染（字段底 `CS-TH-FIELD`、`'2026-11-21'` 在 `+1200`）（50 项断言） |
| `tests/main-code.no` | 阶段48 **窗口端到端代码 / 主题 demo**：`cmp-highlighter`（4 行 nolang 片段 + 语言 `nolang`）+ `cmp-theme()`（名字 `midnight`）+ 标题 / 提示 / 两行状态；点击代码块循环缩进（4→2→8→4）、点击主题卡切亮 / 暗模式，键盘 `c` / `m` / `d`（密度循环）同效、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 lines=4 max=23 tab=4 theme="midnight" mode=light den=1` + `code render OK` |
| `tests/cmp-code.no` | 阶段48 代码 / 主题纯逻辑：highlighter API（`C-HIGHLIGHTER`、默认代码 / 语言空 / 缩进 4、`hl-lines` / `hl-line`（越界夹最后一行）/ 多行切分 / 空文本算 1 行 / 尾换行多一行）/ 缩进折算（`hl-expand-len` / `hl-max-len`，tab → `hl-tab` 空格，夹 0..8）/ 语言写 + disabled 写无效 / 测算（无语言 13600 × 4800，有语言加 `hl-gap` + 语言宽 = 19200）/ 渲染（字段底 `CS-TH-FIELD`、行号右对齐进行号槽、`'let'` accent、`' x = '` FG、`'1'` 数字色 `0xF2C14EFF`、语言列位置）/ theme API（`C-THEME`、默认名 `noui` / 模式 0 / 密度 1 / 强调 `0x4A90E2FF`、`th-swatch` = 4800、`th-mode-name` / `th-bg` / `th-fg` / `th-muted` / `th-swatch-color` / `th-swatch-label`）/ 写 + 夹紧（模式 0..1、密度 0..2、`th-swatch` 3600 / 4800 / 6000）/ disabled 写无效 / 测算（24000 × 12800，密度 2 → 28800 × 14000，密度 0 → 19200 × 11600）/ 渲染（字段底、名字 FG、模式右对齐 muted、四块色板颜色与位置、标签 muted）（72 项断言） |
| `tests/main-diff.no` | 阶段49 **窗口端到端 diff demo**：`cmp-diff()` + 三组样例（`alpha/beta/gamma` → `alpha/BETA/gamma`；`one..four` → `one/2/three/4`；空 → `hello/world`）+ 标题 / 提示 / 两行状态；点击 diff 块循环样例，键盘 `0` / `1` / `2` 选样例、`r` 新旧互换、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 rows=4 hunks=1 +1 -1` + `diff render OK` |
| `tests/cmp-diff.no` | 阶段49 diff 纯逻辑：构造默认（`C-DIFF`、old / new 空、单行上下文、op 0、行号 1/1、无 hunk、`'+0 -0'`、max-len 0）/ 典型替换（`'a\nb\nc'` → `'a\nx\nc'`：4 行、ops `[0,2,1,0]`、旧号 `[1,2,0,3]`、新号 `[1,0,2,3]`、1 hunk 起于行 1、`'+1 -1'`）/ 纯新增 / 纯删除 / 全等 / 双 hunk（起于 1 与 4、`'+2 -2'`）/ 空 old 全新增 / disabled 写无效 / 测算（intrinsic 8000 × 12000；挂进根后 dx/dy = 根内边距 1200）/ 渲染（字段底、旧号右对齐到 `x+pad+gutter-char-w`、新号右对齐到 `x+pad+gutter`、glyph `'-'` DANGER / `'+'` OK / 文本按行级别着色）（67 项断言） |
| `tests/main-chart.no` | 阶段50 **窗口端到端图表 / 绘图 demo**：`cmp-chart()`（标题 `weekly sales`、3 序列 × 6 点、序列名 `online` / `store` / `partner`）+ `cmp-plot()`（标题 `error trend`、5 点、量程 100）+ 标题 / 提示 / 两行状态；点击图表循环值轴上限（50→100→200），点击绘图循环点数（3→5→8），键盘 `c` 循环序列数 1..3、`r` 重填数据、`-` / `+` 调量程、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 series=3 points=6 max=100 peak=99 plot-n=5 scale=100` + `chart render OK` |
| `tests/main-menu.no` | 阶段51 **窗口端到端下拉菜单 demo**：`cmp-native-menu()` × 2（`file`：4 项 `new` / `open` / `save` / `exit`，第 4 项禁用；`view`：3 项 `zoom in` / `zoom out` / `reset`）+ 标题 / 提示 / 两行状态；点击按钮开 / 关、点击弹层项选中并收起、点击别处收起，键盘 `m` / `o` 开关两个菜单、`n` / `p` 选中下 / 上一项、`d` 切换当前项禁用、`x` 项数 2..6 循环（同时重写项文案）、`q` / ESC 退出，900 帧 `bye frames=900 keys=0 clicks=0 m1=n4 sel-1 label= m2=n3` + `menu render OK` |
| `tests/cmp-menu.no` | 阶段51 下拉菜单纯逻辑：默认（`C-NATIVE-MENU`、0 项 / `VALUE` 0 / 选中 −1 / 空文案 / 未禁用 / 未展开）/ 写入 + 夹紧（项数 3、99→8、−5→0、`VALUE` 同步；项文案 4 个 + 越界拒绝）/ 缩小项数清掉越界选中项 / disabled 全空操作 / 选中语义（99→2、−99→−1、空菜单选不中）/ 开关与 `nm-toggle` 往返 / 单项禁用（含越界索引）/ 测算（3 项 + `'menu'` / `'cccc'` → 8000 × 4000，展开 8000 × 12000，空菜单 6400 × 4000）/ 渲染收起（按钮字段底、`'menu'` 文案、`'v'` 箭头）/ 渲染展开（弹层面板、项 0 字段底、选中项 1 `ACCENT`、禁用项 2 `TRACK`、各项文案与 `MUTED` 禁用文案）/ 命中（项 0 / 1 / 禁用项 −1 / 越界 −1 / 按钮 −1 / 收起后 −1 / 空菜单 −1）（69 项断言） |
| `tests/main-window-ext.no` | 阶段52 **窗口端到端窗口选项 demo**：`cmp-window-ext()`（标题 `noui window options`、尺寸 720×520、最小 320×240、最大 1600×1200）+ 标题 / 提示 / 三行状态；键盘 `t` 换标题、`r` 可缩放、`f` 全屏、`a` 置顶、`b` 边框、`o` 不透明度 100→75→50→25、`=` / `-` 窗口尺寸、`m` 总开关、`q` / ESC 退出；每帧 `app-frame()` 内部 `app-window-apply-all()` 把面板推给真窗口，随后读回 `app-window-title()` / `app-window-size()` / `app-window-flags()` 与面板状态双显示，900 帧 `bye frames=900 keys=0 applied=900 live=final check 800x600 res=true` + `win-ext render OK` + `win-ext live OK`（收尾断言真窗口标题 / 尺寸 / 可缩放位与面板一致） |
| `tests/cmp-window-ext.no` | 阶段52 窗口选项纯逻辑：默认（`C-WINDOW-EXT`、flags 9 = 可缩放 + 边框、不透明度 100、总开关 1、尺寸 / 最小 / 最大全 0）/ 写入 + 夹紧（标题同步 `TEXT`、四个 flag 位各自开关并核对 `VALUE`、不透明度 250→100 / −5→0 / 40、最小 · 最大 · 尺寸夹 ≥0、`we-set-flags` 同步 `VALUE`、`we-on` 0/1）/ disabled 全空操作 / 测算（intrinsic 18400 × 24000，标题长短不影响、空面板同尺寸、`cmp-set-sw/sh` 覆盖 30000 × 10000）/ 渲染（字段底 18400 × 24000、标题 `(2400,2400)` FG、分隔线 `(1200,4800,18400,100)` TRACK、8 行标签列 `MUTED` 左对齐、数值列 `FG` 右对齐：`'on'` / `'off'` 在 16800 / 16000、`'win'` 16000、`'1'` / `'0'` 17600、`'100'` 16000、`'640x480'` 12800、`'auto'` 15200）/ 聚焦四边 `ACCENT` 描边（上 1200 / 下 25100 / 左 1200 / 右 19500）（90 项断言） |
| `tests/cmp-chart.no` | 阶段50 图表 / 绘图纯逻辑：chart 默认（`C-CHART`、0 序列 / 0 点 / max 默认 100 / total 0 / peak 0）/ 写入 + 夹紧（序列 9→3、点 9→8、max 0→1、值 999→max / 负数→0）/ 越界拒绝（序列 3、点 3）/ 序列名 / disabled 全空操作 / plot 默认（`C-PLOT`、0 点 / 量程 100）/ 写入 + 夹紧（点 99→16、量程 0→1、坐标 ±scale、min-max）/ 越界点拒绝 / disabled 全空操作 / 测算（chart 4 点带标题 31200 × 39200、plot 4 点带标题 21600 × 36800、chart 无标题 31200 × 36800）/ 渲染 chart（字段底 39200 高、左右轴、值轴上限 `'100'`、三根柱 25/60/100 的几何与 ACCENT/OK 配色、x 刻度 `'0'` `'1'` `'2'`、图例 `'aa'` `'bb'` 右对齐）/ 渲染 plot（字段底 36800 高、过原点两轴、上 `'50'` 下 `'-50'`、三个方块点、两段 L 形连线的水平 / 垂直细矩形）（89 项断言） |
| `tests/main-breadcrumb.no` | 阶段53 **窗口端到端面包屑 demo**：`cmp-breadcrumb()` 默认 `home / docs / noui` 三段 + 标题 / 提示 / 两行状态；键盘 `a` 从六个候选轮取追加一段、`c` 清空、`b` 重建默认三段、`s` 换分隔符（`' / '` → `' :: '` → `' > '`）、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建已知三段，按 `cs-rect(bc)` 反推基址逐段核对文本坐标与配色（祖先 `MUTED`、当前页 `FG`、分隔符 `TRACK`），`bye frames=900 keys=0 clicks=0 path=home / docs / noui w=53600` + `breadcrumb render OK` + `scene OK` |
| `tests/cmp-breadcrumb.no` | 阶段53 面包屑纯逻辑：默认（`C-BREADCRUMB`、0 条 / 默认分隔符 `' / '` / 末项 −1 / 拼接空串）/ 条目池（追加 / 读取 / 越界返回空 / 拼接 / 清空后基址复用）/ 多句柄隔离（扁平池 + 每句柄基址）/ 分隔符可改 / disabled 全空操作 / 测算（3 条 4 字 + 默认分隔符 16800 × 4000、两条 + `'::'` 8800 × 4000、单条 5 字 6400 × 4000、换 4 字分隔符 10400、`cmp-set-sw/sh` 覆盖 30000 × 5000）/ 渲染（`'one'`@2400 `MUTED`、`':: '`@4800 `TRACK`、`'two'`@6400 `FG`；三段 `home / docs / noui` 的 `home`@2400 / `docs`@8000 `MUTED`、`noui`@13600 `FG`、两个分隔符 @5600 / @11200 `TRACK`；空条目不产生文本指令）（60 项断言） |
| `tests/main-skeleton.no` | 阶段54 **窗口端到端骨架屏 demo**：`cmp-skeleton()` 默认 3 行 / 行距 800 / 相位 0 + 标题 / 提示 / 两行状态；键盘 `l` / `L` 行数 ∓/±（夹 0..8）、`g` 行距 800→1600→2400 循环（下限 800）、`p` 相位 +10、`a` 自动推进开关（每帧 +2，到 100 回绕）、`d` 切换 `F-DISABLED`、`q` / ESC 退出；收尾固定 4 行 / 行距 800 / 相位 50 并关掉自动推进，按 `cs-rect(sk)` 反推轨道宽与扫光带落点（相位 0 无扫光、50 居中、100 贴右缘），`bye frames=900 keys=0 clicks=0 lines=4 gap=800 phase=50 w=53600 h=14400` + `skeleton render OK` + `scene OK` |
| `tests/cmp-skeleton.no` | 阶段54 骨架屏纯逻辑：默认（`C-SKELETON`、0 行 / 行距 800 / 相位 0）/ 写入 + 夹紧（行数 99→8、−5→0；行距 100→800；相位 150→100、−7→0）/ disabled 全空操作 / 测算（0 行 14400 × 4000、1 行 14400 × 4800、3 行行距 800 14400 × 11200、行距 1600 12800、行距夹回 800 11200、`cmp-set-sw/sh` 覆盖 30000 × 5000）/ 渲染（TRACK 底、N 条 MUTED 占位条的几何、相位 0 无 FG、相位 50 / 100 的 FG 扫光带落点、扫光带是叠在占位条上不是替换、行数 0 只剩底色）（43 项断言） |
| `tests/cmp-group-box.no` | 阶段59 标题容器纯逻辑：默认（`C-GROUP-BOX` / 标题 'group' / 未被 disabled）/ 标题读写（`gb-title` / `gb-set-title`）/ 子节点是视觉节点（`cmp-add-child` 后 `cs-child-count` / `cmp-child` / `cs-is-container` 白名单保留）/ disabled 空操作 / 测算（纵向 2 标签 8800 × 12800、无子节点 6400 × 6400、横向 16000 × 9600、长标题 'very long title' 14400 × 6400、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（root 17600 × 20000：面板 `1200,1200,15200,12800` 色 `0x2A2A3A`、标题 'group' @`2400,3200` FG、TRACK 分隔线 @`1200,6400,15200,100`、标签 'alpha' @`2400,7200` / 'bravo' @`2400,10400` 色 `0xE8E8F0`、文本指令共 3 条；无子节点场景面板 `1200,1200,15200,6400`、标题 'solo' @`2400,3200`、分隔线仍在、文本 1 条）（38 项断言） |
| `tests/main-group-box.no` | 阶段59 **窗口端到端标题容器 demo**：`cmp-group-box('settings')` + 三个标签子节点（`alpha` / `bravo` / `charlie`）+ 标题 / 提示 / 两行状态；键盘 `t` 从七组候选轮取换标题、`a` 加一行子节点、`r` 重建默认三行、`h` 横向 / 纵向切换、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；`a` / `r` 走 `gb-clear-kids`（逐个 `cmp-detach`）再重挂——`CHILD-IDX` 是全局扁平数组，父的子链必须连续，往已挂载的父后面直接追加会让 `cmp-child` 读到别的父的槽（实测：`cs-measure` 无限递归 → `EXC_BAD_ACCESS`）。收尾先钉横向核对两个子节点同一行且间距 = `CS-GAP`，再重建默认按 `cs-rect(gb)` 反推标题（`x+1200`, `y+2000`，FG）、TRACK 分隔线（`x`, `y+5200`, `w`, 100）、内容区起点（`y+6000`）与三个子节点矩形 / 文本逐项核对，`bye frames=900 keys=0 clicks=0 kids=3 w=53600 h=16000` + `group-box render OK` + `scene OK` |
| `tests/cmp-history.no` | 阶段60 历史条目纯逻辑：默认（`C-HISTORY`、0 条 / 越界读空串 / 当前下标 0 / 未被 disabled / `cs-is-container` 白名单已移除）/ 条目池（`hst-add` 返回下标 / `hst-count` / `hst-entry` / 越界空串）/ 改写与下标（`hst-set-entry` / `hst-set-index` / `hst-jump` / `hst-back` / `hst-forward` 夹紧在 `[0, n-1]` 不环绕 / 越界写不影响）/ 多句柄隔离（扁平池 + 每句柄基址 + `hst-clear` 后基址复用）/ disabled 全空操作 / 测算（3 条 8000 × 9800、空 6400 × 4000、单条 'x' 6400 × 4800、长文案 12000 × 4800、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（root 12000 × 20000：面板 `1200,1200,9600,9800` FIELD（intrinsic 宽 8000 被拉伸到父内容宽）、行 0 标记条 `2400,2400,800,2400` ACCENT + 'ONE' @`4000,2400` FG、分隔线 `1200,4800,9600,100`、行 1 标记条 TRACK + 'two' @`4000,4900` MUTED、分隔线 `1200,7300,9600,100`、行 2 标记条 TRACK + 'three' @`4000,7400` MUTED、文本指令共 3 条；翻到末条后行 2 ACCENT + FG、行 0 TRACK + MUTED；空池只剩底色、无文本）（72 项断言） |
| `tests/main-history.no` | 阶段60 **窗口端到端历史条目 demo**：`cmp-history()` + 默认三条（`alpha` / `bravo` / `charlie`，当前第 0 条）+ 标题 / 提示 / 两行状态；键盘 `a` 从七组候选轮取追加条目、`b` 后退、`f` 前进、`j` 跳第 0 条、`r` 重建默认三条、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认三条，按 `cs-rect(hs)` 反推标记条（`x+1200`, 行顶 `y+1200+i*2500`, 800 × 2400）、文本（`x+2800`, 行顶）、分隔线（`x`, `y+3600+i*2500`, `w`, 100）逐项核对，再翻到末条核对 ACCENT / FG 换位，`bye frames=900 keys=0 clicks=0 entries=3 index=2 w=53600 h=9800` + `history render OK` + `scene OK` |
| `tests/cmp-inspector.no` | 阶段61 对象检查器纯逻辑：默认（`C-INSPECTOR`、空目标 / 0 字段 / 越界读空串 / 未被 disabled / `cs-is-container` 白名单已移除）/ 目标名读写（`in-target` / `in-set-target`）/ 字段池（`in-add` / `in-count` / `in-label` / `in-value` / 越界空串）/ 改写（`in-set-label` / `in-set-value` / 越界写不影响）/ 多句柄隔离（扁平池 + 每句柄基址 + `in-clear` 后基址复用）/ disabled 全空操作 / 测算（目标 'widget' + 3 字段 12800 × 12200、空 6400 × 4800、单条 'x'='y' 6400 × 7200、长目标 12000 × 4800、长值 13600 × 7200、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（root 12000 × 20000：面板 `1200,1200,9600,12200` FIELD（intrinsic 宽 12800 被夹到父内容宽 9600）、目标行标记条 `2400,2400,800,2400` ACCENT + 'widget' @`4000,2400` FG、字段行 0 `name` @`4000,4800` MUTED + `alpha` @`8000,4800` FG、分隔线 `1200,7200,9600,100`、字段行 1 `kind` / `button` @`4000,7300` / `8000,7300`、分隔线 `1200,9700,9600,100`、字段行 2 `size` / `120x40` @`4000,9800` / `8000,9800`、文本指令共 7 条；换目标名后目标行文本跟着换；清空字段后只剩目标行一条文本、标记条仍在）（67 项断言） |
| `tests/main-inspector.no` | 阶段61 **窗口端到端对象检查器 demo**：`cmp-inspector()` + 默认目标 'widget' + 三个字段（`name=alpha` / `kind=button` / `size=120x40`）+ 标题 / 提示 / 两行状态；键盘 `a` 从七组候选轮取追加字段、`t` 换目标名、`e` 清空字段、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认，按 `cs-rect(ins)` 反推标记条（`x+1200`, `y+1200`, 800 × 2400）、目标（`x+2800`, `y+1200`）、字段标签（`x+2800`, `y+3600+i*2500`）、字段值（`x+6800`, 同行）、分隔线（`x`, `y+6000+i*2500`, `w`, 100）逐项核对（场景文本总数算上四条标签 = 11），再换目标名 / 清空字段各核对一次，`bye frames=900 keys=0 clicks=0 target=abcdefghij fields=0 w=53600 h=12200` + `inspector render OK` + `scene OK` |
| `tests/cmp-message-scroller.no` | 阶段62 消息流纯逻辑：默认（`C-MESSAGE-SCROLLER`、0 条 / 越界读空串 / 未输入中 / 未被 disabled / `cs-is-container` 白名单已移除）/ 消息池（`ms-add` / `ms-count` / `ms-author` / `ms-text` / 越界空串）/ 改写（`ms-set-author` / `ms-set-text` / 越界写不影响）/ 输入中（`ms-set-typing` 夹 0 / 1、负数归 0、`ms-typing` 读）/ 多句柄隔离（扁平池 + 每句柄基址 + `ms-clear` 后基址复用且连输入中一起清）/ disabled 全空操作 / 测算（2 条 8800 × 12100、空 6400 × 4000、单条 + 输入中 6400 × 9700、单条长正文 10400 × 7200、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（root 12000 × 20000：面板 `1200,1200,9600,12100` FIELD（intrinsic 宽 8800 被拉伸到父内容宽）、消息 0 作者 'ME' @`2400,2400` MUTED + 'HELLO' @`2400,4800` FG、分隔线 `1200,7200,9600,100`、消息 1 作者 'noui' @`2400,7300` MUTED + 'hi there' @`2400,9700` FG、文本指令共 4 条；输入中时末尾补分隔线 `1200,12100,9600,100` + 'typing...' @`2400,12200` ACCENT、文本 5 条；清空后只剩底色、无文本）（63 项断言） |
| `tests/main-message-scroller.no` | 阶段62 **窗口端到端消息流 demo**：`cmp-message-scroller()` + 默认两条（`me: hello` / `noui: hi there`）+ 标题 / 提示 / 两行状态；键盘 `a` 从七组候选轮取追加消息、`t` 切换「输入中」、`c` 清空、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认两条，按 `cs-rect(ms)` 反推作者行（`x+1200`, `y+1200+i*4900`）、正文行（同行 + 2400）、分隔线（`x`, 正文行 + 2400, `w`, 100）逐项核对（场景文本总数算上四条标签 = 8），再打开输入中核对末尾分隔线 + 'typing...'（= 9），清空后只剩四条标签（= 4），`bye frames=900 keys=0 clicks=0 messages=0 typing=0 w=53600 h=12100` + `message-scroller render OK` + `scene OK` |
| `tests/cmp-status-bar.no` | 阶段63 状态分段条纯逻辑：默认（`C-STATUS-BAR`、0 段 / 越界读空串 / 未被 disabled / `cs-is-container` 白名单已移除）/ 分段池（`sb-add` / `sb-count` / `sb-seg` / 越界空串）/ 改写（`sb-set-seg` / 越界写不影响）/ 多句柄隔离（扁平池 + 每句柄基址 + `sb-clear` 后基址复用）/ disabled 全空操作 / 测算（3 段各 4000 → 14600 × 4000、空 6400 × 4000、单段 'ok' 6400 × 4000、单段 'abcdefghij' 10400 × 4000、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（root 18000 × 20000：面板 `1200,1200,15600,4000` FIELD（intrinsic 宽 14600 被拉伸到父内容宽）、段 0 'ready' @`2400,2000` FG、竖条 `6400,1200,100,4000` TRACK、段 1 'utf-8' @`6500,2000`、竖条 `10500,1200,100,4000`、段 2 'ln 12' @`10600,2000`、文本指令共 3 条；改段 0 为 'longer' 后竖条右移到 `7200,1200`；清空后只剩底色、无文本）（48 项断言） |
| `tests/main-status-bar.no` | 阶段63 **窗口端到端状态分段条 demo**：`cmp-status-bar()` + 默认三段（`ready` / `utf-8` / `ln 12`）+ 标题 / 提示 / 两行状态；键盘 `a` 从八组候选轮取追加段、`t` 改第 0 段、`c` 清空、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认三段，按 `cs-rect(sb)` 反推段起点（`x+1200` / `x+5300` / `x+9400`）、竖条（`x+5200` / `x+9300`, `by`, 100 × 4000）、文字 y（`by+800`，细条内垂直居中）逐项核对（场景文本总数算上四条标签 = 7），再改段 0 为 'longer' 核对整体右移 800、追加 'ok' 核对接在段 2 之后、disabled 写空操作、清空后只剩四条标签（= 4），`bye frames=900 keys=0 clicks=0 segments=0 w=53600 h=4000` + `status-bar render OK` + `scene OK` |
| `tests/cmp-popover.no` | 阶段64 锚定弹层纯逻辑：默认（`C-POPOVER`、关闭 / `side=0` / 空标题 / 0 行 / 越界读空串 / 未被 disabled / `cs-is-container` 白名单已移除）/ 开合与锚定边（`pv-set-open(-3)` 归 0、`pv-set-open(7)` 归 1；`pv-set-side` 夹到 0..3）/ 标题与正文行池（`pv-add` / `pv-count` / `pv-line` / 越界空串 / `pv-set-line` / 越界写不影响）/ 多句柄隔离（扁平池 + 每句柄基址 + `pv-clear` 后基址复用）/ disabled 全空操作 / 测算（关闭 6400 × 4000、展开空 6400 × 4000、仅标题 'x' 6400 × 4800、标题 'popover' + 两行 10400 × 9700、长正文 'abcdefghij' 12000 × 4800、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（root 18000 × 20000：面板 `1200,1200,15600,9700` FIELD（intrinsic 宽 10400 被拉伸到父内容宽）、箭头 side 0 `2800,1200,800,800` ACCENT、标题 @`2400,2400` FG、分隔线 `1200,4800,15600,100` TRACK、两行 @`2400,4900` / `2400,7300` MUTED、文本共 3 条；四个锚定边逐一核对箭头贴边位置；改第 0 行文案；清空后无分隔线；关闭后弹层自身一笔画不出，只剩 root 背景矩形）（62 项断言） |
| `tests/cmp-searchable-list.no` | 阶段66 可搜索列表纯逻辑：默认（`C-SEARCHABLE-LIST` / 0 条 / 越界空串 / 空查询 / 匹配 0 / `sl-match(0)` -1 / 高亮 -1 / 选中 -1 / 未 disabled / `cs-is-container` 白名单已移除）/ 条目池读写（`sl-add` 返回下标、`sl-item` 往返、`sl-set-item`、越界写不影响）/ 查询与过滤（'' → 4、'a' → 4、'AL' → 1、'gamma' → 1、'xyz' → 0 且高亮 -1）/ 高亮与选择（自动高亮第 0 行、`sl-select` 指定与清除、next/prev 两端夹紧）/ 多句柄隔离（两张扁平池 + 每句柄基址 + `sl-clear` 后基址复用）/ disabled 全空操作 / 测算（空 6400 × 4800、单条 'abc' 6400 × 7300、长标签 'abcdefghij' 10400 × 7300、两条 6400 × 9700、只有宽查询 10400 × 4800、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（FIELD 底、查询 'a' @ `(bx+1200,by+1200)` FG、分隔线 `(bx,qy+2400,bw,100)` TRACK、高亮整行底、四条标签逐行核对、文本 5 条；切高亮后底跟着走；过滤成空时间隔线消失且只剩查询文本）（84 项断言） |
| `tests/main-searchable-list.no` | 阶段66 **窗口端到端可搜索列表 demo**：`cmp-searchable-list()` + 默认四条（alpha / BETA / gamma longer / delta，查询 'a'）+ 标题 / 提示 / 两行状态；键盘 `a` 轮取候选追加、`f` 轮取查询串（'' / 'a' / 'AL' / 'gamma' / 'xyz'）重建过滤表、`n`/`p` 移动高亮、`c` 清空、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认，按 `cs-rect(sl)` 反推面板 / 查询行 / 分隔线 / 四行条目坐标逐项核对（场景文本含四条标签 = 9），再核对高亮底随 `sl-select` 移动、查询 'xyz' 时间隔线消失且文本 5、清空查询后匹配回 4、追加第 5 条后面板变高且文本 10、disabled 写空操作、`sl-clear` 后条目文本消失，实测 `bye frames=900 keys=0 clicks=0 items=0 match=0 w=53600 h=16900` + `searchable-list render OK` + `scene OK` |
| `tests/cmp-toolbar.no` | 阶段68 工具栏纯逻辑：默认（`C-TOOLBAR` / 0 项 / 越界空串 / 无选中 −1 / 未 disabled / `cs-is-container` 白名单已移除）/ 条目池读写（`tlb-add` 返回下标、**首次有条目自动高亮第 0 项**、`tlb-item` 往返、`tlb-set-item`、越界写不影响、`tlb-clear` 后选中复位 −1 且基址复用）/ 选中语义（指定、`tlb-select(99)`→夹紧到 n−1、`tlb-select(-99)`→夹紧到 0、next/prev 两端回绕、空集合选不中）/ 多句柄隔离 / disabled 全空操作 / 测算（空 6400×6400、一项 'aa' 6400×6400、三项 13600×6400、长条目 'abcdefghij' 12000×6400、`cmp-set-sw/sh` 覆盖 20000×9000）/ 渲染（root 18000 → 内容宽 15600；FIELD 底、chip0 ACCENT、chip1/chip2 TRACK、三条文案 @`(chip 左缘+800, sy+800)` FG、文本 3 条；切到第 2 项后 ACCENT 跟着走；清空后一条文本都不发；重加一项自动高亮第 0 项）（74 项断言） |
| `tests/main-toolbar.no` | 阶段68 **窗口端到端工具栏 demo**：`cmp-toolbar()` + 默认三个条目（'file' / 'edit' / 'view'，选中第 0 项）+ 标题 / 提示 / 两行状态；键盘 `a` 从五组候选轮取追加条目、`n`/`p` 上下项、`x` 改第 0 项（↔'renamed'）、`c` 清空、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认，按 `cs-rect(tl)` 反推面板 / 槽顶 / 文本垂直居中偏移 / 每个 chip 盒左缘与配色逐项核对（场景文本含四条标签 = 7），再核对切到第 2 项后 ACCENT 跟着走、清空后一条文本都不发、重加一项后自动高亮第 0 项、disabled 写空操作、重建后几何回到最初，实测 `bye frames=900 keys=0 clicks=0 count=3 w=53600 h=6400` + `toolbar render OK` + `scene OK` |
| `tests/cmp-text-node.no` | 阶段71 样式文本节点纯逻辑：默认（`C-TEXT` / 0 片段 / 越界空串 · 颜色 −1 / 标题取构造参数 / 未 disabled）/ 片段池读写（`txn-add` 返回下标、`txn-run-text` / `txn-run-color` 往返、越界写不影响、`txn-clear` 后归零）/ 多句柄隔离（`txn-clear` 只清自己）/ disabled 全空操作 / 测算（空 6400×2400、'ab' 4000→夹 6400×2400、'abcdefghij' 10400×2400、两段 'aa'+'bbb' 正好 6400、清空退回标题宽 6400、`cmp-set-sw/sh` 覆盖 20000×9000）/ 渲染（无片段退化路径一条文本用组件色；换组件色文本跟着换；居中 / 右对齐落点；三段 'a' 红 / 'bb' 继承组件色 / 'ccc' 绿分别落在 `bx` / `bx+800` / `bx+2400`；改片段文案与颜色；清空片段退回标题 + 组件色；disabled 时渲染不变）（60 项断言） |
| `tests/cmp-styled.no` | 阶段73 基础样式容器纯逻辑：默认（`C-STYLED` / `STY-BG`/`STY-BC` = -1、`STY-BW` = 0 / 未 disabled / `cs-is-container(cmp-kind(st))` = 1）/ 底色读写（`sty-bg`、`sty-set-bg`）/ 边框色读写 / 厚度读写（含负数夹 0）/ 多句柄隔离 / disabled 全空操作 / `sty-reset` 归位 / 渲染（root 内容宽 15600，面板 = 组件色 `0x2A2A3AFF`、无边框，子标签 'inner' @ `(bx+1200,by+1200)`；覆写底色 `0x102030FF` + 边框 `0xFFD100FF`×100 → 面板换色、四边 100 厚边框出现；只给色不给厚 / 只给厚不给色都不画框；reset 回组件色；空盒有底、无文本）（51 项断言） |
| `tests/main-styled.no` | 阶段73 **窗口端到端基础样式容器 demo**：`cmp-styled()` + 内部 'inner panel' 标签 + 标题 / 提示 / 两行状态，另有一个独立 root2 挂空盒做对照；键盘 `b`/`c`/`w` 轮换底色（-1/`0x102030FF`/`0x3A2A4AFF`）、边框色（-1/`0xFFD100FF`/`0x00AAFFFF`）、厚度（0/100/300），`d` 切换 `F-DISABLED`（写操作变空操作）、`r` 重建默认、`q` / ESC 退出；收尾重置后按 `cs-rect(box)` 反推面板 / 四边框 / 子标签坐标与配色逐项核对，再核对覆写、只给一项不画框、负厚度夹 0、disabled 写空操作、reset 回到组件色、空盒有底且可覆写，实测 `bye frames=900 keys=0 clicks=0 bw=53600 bh=4800` + `styled render OK` + `scene OK` |
| `tests/cmp-sizing.no` | 阶段72 尺寸约束盒纯逻辑：默认（`C-SIZING` / 六槽全 0 / 未 disabled）/ 目标读写（`szg-w/-h`、`szg-set-size`）/ 下限读写（`szg-minw/-minh`、`szg-set-min`）/ 上限读写（`szg-maxw/-maxh`、`szg-set-max`）/ 多句柄隔离 / disabled 全空操作 / 纯夹紧 `szg-clamp`（先上限后下限、0 = 不限、冲突时下限优先，如 min 5000/max 100 → 5000）/ `szg-reset` 归零 / 测算（空盒 6400×4000；一个 'abcdef' 标签 9600×4800；目标 10000×6000；max 9000×5000；min 8000×7000；max 1000×1000 夹后叶子下限 6400×4000；`cmp-set-sw/sh` 20000×9000 覆盖）/ 渲染（root 18000×20000，sizing 目标 12000×8000 → FIELD 底 + 四边 100 厚 TRACK + 子标签 'hello' @ `(bx+1200,by+1200)`；空盒 15600×4000 且无文本）（64 项断言） |
| `tests/main-sizing.no` | 阶段72 **窗口端到端尺寸约束盒 demo**：`cmp-sizing()` + 内部一个 'content area' 标签 + 标题 / 提示 / 两行状态；键盘 `1`/`2` 切两套目标（12000×8000 / 9000×5000）、`a`/`z` 加宽缩窄 2000、`m`/`x` 轮换下限 / 上限预设、`d` 切换 `F-DISABLED`（写操作变空操作）、`r` 重建默认、`q` / ESC 退出；收尾重建默认，按 `cs-rect(box)` 反推面板 / 四边框 / 子标签坐标与配色逐项核对，再核对换目标尺寸、上限把目标夹小（7000×4000）、下限把它抬回去（8000×6000，下限优先）、清空上下限回到目标、disabled 写空操作、重置后几何回到最初，实测 `bye frames=900 keys=0 clicks=0 w=12000 h=8000` + `sizing render OK` + `scene OK` |
| `tests/cmp-shimmer.no` | 阶段74 扫光占位纯逻辑：默认（`C-SHIMMER` / `SHM-DUR`=0、`SHM-BAND`=0、`SHM-COL`=-1、相位=0 / 未 disabled / `cs-is-container(cmp-kind(sh))` = 0）/ 周期读写（`shm-duration`、`shm-set-duration`，负数归 0）/ 带宽读写（夹 0..100）/ 颜色读写 / 相位读写 / `shm-advance` 算术（1000ms 周期下 50+250→75、75+250 绕回 0；90+600→50；周期 0 走默认 1200：10+300→35；dt=0 不动）/ 多句柄隔离 / disabled 全空操作（含 advance）/ `shm-reset` 归位 / 渲染（root 内容宽 15600，底 TRACK、无子文本；相位 50 + 默认带宽 30% → MUTED 带位于 `off = ph*(w-band)/100`；自定义带宽 20% + 色 `0x66CCFFFF` + 相位 100 → 贴右缘）（51 项断言） |
| `tests/main-shimmer.no` | 阶段74 **窗口端到端扫光 demo**：`cmp-shimmer()` + 标题 / 提示 / 两行状态；键盘 `a` 推进 100ms、`s` 开关自动走（每帧 ~16ms）、`d`/`b`/`c` 轮换时长（0/600/2400）/ 带宽（0/30/60）/ 高光色（-1/`0x66CCFFFF`/`0xFFD100FF`）、`r` 重建默认、`q` / ESC 退出；收尾重建默认后按 `cs-rect(shm)` 反推底矩形（TRACK）与相位 0 无带、相位 50 的 MUTED 带、自定义带宽 20% / 相位 100 贴右缘、`advance` 绕回算术、disabled 写空操作、reset 回到不扫光逐项核对，实测 `bye frames=900 keys=0 clicks=0 bx=1200 by=1200 bw=53600 bh=2400` + `shimmer render OK` + `scene OK` |
| `tests/cmp-window-border.no` | 阶段75 窗口描边容器纯逻辑：默认（`C-WINDOW-BORDER` / `WB-RAD`=0、`WB-W`=0 / 未 disabled / 是容器）/ 圆角与厚度读写（负数归 0）/ 多句柄隔离 / disabled 全空操作 / `wb-reset` 归位 / 测算（空盒 `CS-MIN-LEAF-W × CS-BTN-H`，有子节点走内容盒）/ 渲染（root 内容宽 15600、面板高 4800，面板 FIELD；厚度 400 + 直角 → 四条 400 厚组件色边；半径 800 → 四边各让出 800；半径超过半宽夹紧仍四条边；厚度 0 → 无框；空盒 root2 也有面 + 框）（49 项断言） |
| `tests/main-window-border.no` | 阶段75 **窗口端到端窗口描边 demo**：`cmp-window-border()` 内挂 'inner panel' + 标题 / 提示 / 两行状态；键盘 `r`/`w`/`c` 轮换圆角（0/400/800）/ 厚度（0/200/400）/ 边框色（默认 / `0x4A90E2FF` / `0xE05252FF`）、`i` 增删内部标签（空盒仍有面）、`d` 切换 disabled、`q` / ESC 退出；收尾按 `cs-rect(box)` 反推面板（FIELD）与四条 400 厚边、半径 800 的切角边、换色、厚度 0 只剩面板、摘掉内部标签后的高度变化逐项核对，实测 `bye frames=900 keys=0 clicks=0 bx=1200 by=1200 bw=53600 bh=4800` + `window-border render OK` + `scene OK` |
| `tests/main-text-node.no` | 阶段71 **窗口端到端样式文本节点 demo**：`cmp-text-node('plain')` + 默认（`'alpha '` 红 + `'beta'` 绿两段、组件色 `0x112233FF`、居中对齐）+ 标题 / 提示 / 两行状态；键盘 `a` 追加片段 `'z'`（`INP-C-KW`）、`l` 轮换对齐 0→1→2→3、`x` 改第 1 段（↔`'BETA!'`）、`c` 清空片段、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认，按 `cs-rect(tx)` 反推每段起点（`bx+(bw-8000)/2`、第二段 `+4800`）与配色逐项核对，再核对改段后整体重新居中、片段色 `-1` 回落到组件色、左对齐回到 `bx`、清空片段后退回单条标题文本（5 条）、disabled 写空操作、重置后几何回到最初，实测 `bye frames=900 keys=0 clicks=0 runs=2 w=53600 h=2400` + `text-node render OK` + `scene OK` |
| `tests/cmp-sheet.no` | 阶段70 抽屉面板纯逻辑：默认（`C-SHEET` / 未展开 / 停靠左 / 标题取构造参数 / 未 disabled / `cs-is-container` 白名单已移除）/ 标题读写（`sht-title` / `sht-set-title`，底层 `CMP-TEXT`）/ 展开位（`sht-show` / `sht-hide` / `sht-toggle` / `sht-set-open`）/ 停靠边（`sht-set-side` 正常写 + 负数夹 0、>3 夹 3）/ 多句柄隔离 / disabled 全空操作 / 测算（空标题 6400×4800、'sheet' 6400×4800、'abcdefghij' 10400×4800、展开 10400×12800、停靠边不影响测算、`cmp-set-sw/sh` 覆盖 20000×9000）/ 渲染（root 18000 → 内容宽 15600；FIELD 底、左侧抓杆 `(bx,by,1200,4800)` ACCENT、标题 @`(bx+2400,by+1200)` MUTED、文本 1 条；展开后面板 12800 且抓杆拉长、标题转 FG；停靠右抓杆贴右端且标题不再让位；停靠上 / 下抓杆横在顶 / 底；改文案生效；清空标题后空串仍发一条文本指令；disabled 时渲染不变）（66 项断言） |
| `tests/main-sheet.no` | 阶段70 **窗口端到端抽屉面板 demo**：`cmp-sheet('detail panel')` + 默认（停靠上、展开）+ 标题 / 提示 / 两行状态；键盘 `o` 切换展开、`s` 轮换停靠边 0→1→2→3、`t` 改标题（↔'sheet'）、`d` 切换 `F-DISABLED`（写操作变空操作）、`r` 重置默认、`q` / ESC 退出；收尾重置默认，按 `cs-rect(sh)` 反推面板 / 抓杆 / 标题坐标与配色逐项核对（顶部抓杆 `(bx,by,53600,1200)` ACCENT、标题 @`(bx+1200,by+1200)` FG、场景文本含四条标签 + 面板标题 = 5），再核对停靠右 / 下 / 左三种抓杆位置、收起后面板变矮到 4800 且标题转 MUTED、改文案生效、清空标题后剩 5 条文本（空串也发指令）、disabled 写空操作、重置后几何回到最初，实测 `bye frames=900 keys=0 clicks=0 open=1 w=53600 h=12800` + `sheet render OK` + `scene OK` |
| `tests/cmp-sidebar.no` | 阶段69 侧栏纯逻辑：默认（`C-SIDEBAR` / 0 组 / 0 条 / 越界空串 / 条目所属组 −1 / 未折叠 / 未 disabled / `cs-is-container` 白名单已移除）/ 组池读写（`sdb-add-group` 返回下标、`sdb-group` 往返、`sdb-set-group`、越界写不影响、`sdb-clear-groups` 后组数归零但条目池不动）/ 条目池（扁平 + 平行「所属组」、`sdb-item` / `sdb-item-group` 往返、`sdb-set-item`、组号越界 `sdb-add-item` 返回 −1 且不追加、`sdb-group-size`）/ 折叠位读写 / 清空（先清条目再清组，两个都复位）/ 多句柄隔离 / disabled 全空操作 / 测算（空 6400×4000、一组一条 'one' 6400×7200、折叠后 6400×4800、长条目 'abcdefghij' 12000×7200、两组三条 8000×15200、`cmp-set-sw/sh` 覆盖 20000×9000）/ 渲染（root 18000 → 内容宽 15600；FIELD 底、组头 @`(bx+1200,…)` MUTED、条目 @`(bx+1200+1600,…)` FG、文本 5 条、面板 15600×15200；折叠后 15600×8000、只剩两条组头；展开复原；改文案生效；清空后 FIELD 底还在、一条文本都不发）（94 项断言） |
| `tests/main-sidebar.no` | 阶段69 **窗口端到端侧栏 demo**：`cmp-sidebar()` + 默认两组四条（'nav': home/inbox/starred；'system': settings）+ 标题 / 提示 / 两行状态；键盘 `a` 从四组候选轮取往最后一组追加条目、`g` 新增一组、`i` 往第 0 组追加、`t` 改第 0 组标题（↔'renamed'）、`f` 切换折叠、`c` 清空、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认，按 `cs-rect(sd)` 反推面板 / 组头 / 条目坐标与配色逐项核对（场景文本含四条标签 + 侧栏 6 条 = 10），再核对折叠后面板变矮且条目全不画、展开后几何复原、改文案生效、清空后只剩 FIELD 底、disabled 写空操作、重建后几何回到最初，实测 `bye frames=900 keys=0 clicks=0 groups=2 w=53600 h=17600` + `sidebar render OK` + `scene OK` |
| `tests/cmp-title-bar.no` | 阶段67 标题栏纯逻辑：默认（`C-TITLE-BAR` / 0 个按钮 / 越界空串 / 标题取构造参数 / 未 disabled / `cs-is-container` 白名单已移除）/ 标题读写（走 `CMP-TEXT`）/ 按钮池读写（`tb-add` 返回下标、`tb-button` 往返、`tb-set-button`、越界写不影响、`tb-clear` 后基址复用）/ 多句柄隔离 / disabled 全空操作 / 测算（空 6400 × 6400、标题 'abc' 6400 × 6400、长标题 'abcdefghij' 10400 × 6400、一个按钮 'ok' 6400 × 6400、两个按钮 10400 × 6400、标题 'ab'+按钮 'ok' 8000 × 6400、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（root 18000 → 内容宽 15600；FIELD 底、标题 @`(bx+1200,by+1200+800)` FG、两个按钮盒右对齐在 `(bx+7200,by+1200)` / `(bx+11200,by+1200)` TRACK、文案各内缩 800、文本 3 条；追加第三个按钮后整排变宽且首钮左缘左移到 `bx+800`、文本 4 条；清空按钮 + 清空标题后 FIELD 底还在、只发一条空串文本指令）（69 项断言） |
| `tests/main-title-bar.no` | 阶段67 **窗口端到端标题栏 demo**：`cmp-title-bar('title bar')` + 默认两个按钮（'ok' / 'no'）+ 标题 / 提示 / 两行状态；键盘 `a` 从四组候选轮取追加按钮、`b` 改第 0 个按钮（↔'renamed'）、`t` 改标题（↔'renamed'）、`c` 清空按钮、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认，按 `cs-rect(tb)` 反推面板 / 槽顶 / 文本垂直居中偏移 / 整排按钮总宽与首钮左缘逐项核对（场景文本含四条标签 = 7），再核对改文案后盒宽变化、追加第三个按钮后整排变宽且首钮左移、清空按钮后盒消失、清空标题后仍发一条空串文本、disabled 写空操作、重建后几何回到最初，实测 `bye frames=900 keys=0 clicks=0 count=2 w=53600 h=6400` + `title-bar render OK` + `scene OK` |
| `tests/cmp-questionnaire.no` | 阶段65 问卷纯逻辑：默认（`C-QUESTIONNAIRE` / 题数 0 / 越界读空串 / 必答 0 / 未被 disabled / `cs-is-container` 白名单已移除 / 已作答 0 / 进度 0 / 完成 1）/ 题池读写（`qa-add` + `qa-prompt` / `qa-answer` / `qa-required` 往返、越界写不影响）/ 必答与进度（标必答 → 已作答 2 / 进度 100 / 完成 1；清空第 1 题答案 → 1 / 50 / 1；第 1 题也必答 → 完成 0；`qa-clear` → 题数 0 / 进度 0 / 完成 1）/ 多句柄隔离（扁平池 + 每句柄基址 + `qa-clear` 后基址复用）/ disabled 全空操作 / 测算（空 6400 × 4000、单题 'q','a' 6400 × 7200、长答案 'abcdefghij' 10400 × 7200、两题 'name?'/'ada'+'quest?'/'lin' 7200 × 12800、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（FIELD 底 `bx,by,bw,bh`、必答标记方块 `(tx,qy0+800,800,800)` TRACK、题干 0 @`tx+1600,qy0` FG、答案 0 @`tx,ay0` ACCENT、题干 1 @`tx,qy1` FG、答案 1 @`tx,ay1` ACCENT、文本共 4 条；取消必答标记消失；清空后文本 0）（63 项断言） |
| `tests/main-questionnaire.no` | 阶段65 **窗口端到端问卷 demo**：`cmp-questionnaire()` + 默认两题（'name?'/'ada'、'quest?'/'lin'，第 0 题必答）+ 标题 / 提示 / 两行状态；键盘 `a` 从四组候选轮取追加题、`t` 改第 0 题题干（'name?'↔'who?'）、`w` 写 / 清第 0 题答案（↔'grace'）、`m` 切换第 0 题必答、`c` 清空、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认，按 `cs-rect(qa)` 反推面板 / 必答标记 / 题干 0 / 答案 0 / 题干 1 / 答案 1 坐标逐项核对（场景文本总数算上四条标签 = 8），再取消必答核对标记消失、追加第三题核对题数 / 进度 / 面板变高 / 文本 = 10、清空第 0 题答案核对已作答降为 2 且必答未完成、清空全部核对文本只剩四条标签（= 4）、disabled 写空操作，`bye frames=900 keys=0 clicks=0 count=0 w=53600 h=18400` + `questionnaire render OK` + `scene OK` |
| `tests/main-popover.no` | 阶段64 **窗口端到端锚定弹层 demo**：`cmp-popover()` + 默认（open + 标题 'popover' + 两行）+ 标题 / 提示 / 两行状态；键盘 `o` 切换开合、`s` 轮换锚定边 0..3、`a` 从四组候选轮取追加正文行、`t` 改标题、`l` 改第 0 行、`c` 清空正文（保留标题）、`r` 重建默认、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建默认，按 `cs-rect(pv)` 反推面板 / 箭头 / 标题 y（`by+1200`）/ 分隔线 y（标题 y+2400）/ 正文 y（分隔线 y+100+i*2400）逐项核对（场景文本总数算上四条标签 = 7），再核对四个锚定边的箭头位置、改首行文案、清空后只剩标题 + 面板（无分隔线、文本 = 5）、disabled 写空操作、关闭后文本只剩四条标签（= 4）且面板不画，`bye frames=900 keys=0 clicks=0 open=0 side=3 w=53600 h=9700` + `popover render OK` + `scene OK` |
| `tests/main-collapsible.no` | 阶段58 **窗口端到端折叠面板 demo**：`cmp-collapsible('settings')` 默认收起 + 两行正文（`line one` / `line two`）+ 标题 / 提示 / 两行状态；键盘 `e` 展开、`c` 收起、`t` 切换、`a` 从四组候选轮取追加正文行、`r` 重建默认两行、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建已知两行，按 `cs-rect(cl)` 反推展开符（`v` / `>`，ACCENT）、标题（FG）、TRACK 分隔线与两行正文（MUTED）坐标逐项核对，`bye frames=900 keys=0 clicks=0 lines=2 open=0 w=53600 h=6400` + `collapsible render OK` + `scene OK` |
| `tests/cmp-collapsible.no` | 阶段58 折叠面板纯逻辑：默认（`C-COLLAPSIBLE`、收起 / 0 行 / 越界读空串 / 未被 disabled）/ 标题读写（`cl-title` / `cl-set-title` / 越界写不影响）/ 展开态读写（`cl-open` / `cl-set-open` 夹 0..1 / `cl-expand` / `cl-collapse` / `cl-toggle` / `cmp-flag-set` 置位）/ 正文池（`cl-add-body` 返回下标 / `cl-body-line` / 越界空串 / `cl-set-body-line`）/ 多句柄隔离（扁平池 + 每句柄基址 + `cl-clear` 后基址复用）/ disabled 全空操作 / 测算（收起 3 行 10400 × 6400、展开 3 行 15200 × 13600、空展开 10400 × 6400、展开 1 行 `x` 10400 × 8800、长标题收起 16000 × 6400、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（展开时 FIELD 底 1200,1200,15200,13600、`v` @2400,3200 ACCENT、`settings` @4000,3200 FG、TRACK 分隔线 @1200,6400、正文 `line one` @4000,6500 / `line two` @4000,8900 / `longer line here` @4000,11300 MUTED、文本指令共 5 条；收起后面板高 6400、`>` @2400,3200、无分隔线、文本 2 条）（65 项断言） |
| `tests/main-carousel.no` | 阶段57 **窗口端到端走马灯 demo**：`cmp-carousel()` 默认三张（`alpha` / `beta` / `gamma`，当前第 0 张）+ 标题 / 提示 / 两行状态；键盘 `a` 从六组候选轮取追加幻灯片、`n` 下一张、`p` 上一张（到头/到尾回绕）、`s` 回到第 0 张、`r` 重建默认三张、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建已知三张，按 `cs-rect(cr)` 反推左/右箭头（到头 MUTED）、当前文案（FG 居中）、TRACK 分隔线与三个圆点（当前 ACCENT）坐标逐项核对，再翻到末张复核右箭头转 MUTED / `gamma` 文案 / `dot2` ACCENT，`bye frames=900 keys=0 clicks=0 slides=3 current=2 w=53600 h=8900` + `carousel render OK` + `scene OK` |
| `tests/cmp-carousel.no` | 阶段57 走马灯纯逻辑：默认（`C-CAROUSEL`、0 张 / 越界读空串 / 当前张 0 / 未被 disabled）/ 幻灯片池（`cr-add` 返回下标 / `cr-slide` / 越界空串）/ 改写 + 当前张读写（`cr-set-slide` / `cr-set-current` / `cr-select` / `cr-next` 回绕 / `cr-prev` 回绕 / 越界写不影响）/ 多句柄隔离（扁平池 + 每句柄基址 + `cr-clear` 后基址复用）/ disabled 全空操作（`cr-add` 返回 -1）/ 测算（3 张 2400/2400/4000 → 9600 × 8900、空 6400 × 8900、单张 6400 × 8900、长文案 13600 × 8900、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（FIELD 底 1200,1200,9600,8900、`<` @2400,3200 MUTED 与 `>` @8800,3200 ACCENT、`ONE` @4800,3200 FG、TRACK 分隔线 @1200,6400、圆点 ACCENT/TRACK/TRACK @4000/5600/7200,7300、文本指令共 3 条；翻到末张后 `<` ACCENT / `>` MUTED / `three` @4000,3200 / `dot2` ACCENT；空池只剩底色且文本 0 条）（70 项断言） |
| `tests/main-accordion.no` | 阶段56 **窗口端到端手风琴 demo**：`cmp-accordion()` 默认三组（`alpha` 收起 / `beta` 展开带一行正文 / `gamma` 收起带隐藏正文）+ 标题 / 提示 / 两行状态；键盘 `a` 从六组候选轮取追加收起组、`o` 追加展开组、`b` 给末组加一行正文、`t` 切换第 0 组、`n` 在组数内轮转切换、`r` 重建默认三组、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建已知三组，按 `cs-rect(ac)` 反推组头 / 正文 / 分隔线坐标逐组核对展开符（`'>'` / `'-'`，ACCENT）、标题（FG）、正文（MUTED）与 TRACK 分隔线，`bye frames=900 keys=0 clicks=0 sections=3 open=1 w=53600 h=17000` + `accordion render OK` + `scene OK` |
| `tests/cmp-accordion.no` | 阶段56 手风琴纯逻辑：默认（`C-ACCORDION`、0 组 / 越界读空串 / 未被 disabled）/ 组池（`ac-add` / `ac-add-open` / `ac-add-body` / 读取 / 越界返回空 / `ac-set-title` / `ac-set-expanded` 夹 0..1 / `ac-toggle` / `ac-clear` 后基址复用）/ 多句柄隔离（扁平池 + 每句柄基址）/ disabled 全空操作 / 测算（3 组含一行正文 14400 × 17000、收起第 1 组 8000 × 14600、空 6400 × 4000、单展开组两行 7200 × 11200、`cmp-set-sw/sh` 覆盖 20000 × 9000）/ 渲染（FIELD 底 1200,1200,14400,17000、`'>'` @2400,3200 与 `alpha` @4000,3200、TRACK 分隔线 @1200,6400、`'-'` @2400,7300 / `beta` @4000,7300 / 正文 `beta line one` @4000,10500、TRACK 分隔线 @1200,12900、`'>'` @2400,13800 / `gamma` @4000,13800、收起组正文计数 0、文本指令共 7 条、空列表只剩底色）（74 项断言） |
| `tests/main-description-list.no` | 阶段55 **窗口端到端描述列表 demo**：`cmp-description-list()` 默认三行 `name→noui` / `version→v0.4` / `released→2026-11-22` + 标题 / 提示 / 两行状态；键盘 `a` 从六组候选轮取追加一行、`c` 清空、`r` 重建默认三行、`v` 改写首行（标签改 `title`、值改 `a fairly long value`）、`d` 切换 `F-DISABLED`（写操作变空操作）、`q` / ESC 退出；收尾重建已知三行，按 `cs-rect(dl)` 反推标签列 / 值列宽逐行核对文本坐标与配色（标签 `MUTED`、值 `FG` 右对齐）+ 行间 TRACK 分隔线，`bye frames=900 keys=0 clicks=0 rows=3 w=53600 h=9800` + `description-list render OK` + `scene OK` |
| `tests/cmp-description-list.no` | 阶段55 描述列表纯逻辑：默认（`C-DESCRIPTION-LIST`、0 行 / 越界读空串 / 未被 disabled）/ 行池（追加 / 读取 / 越界返回空 / 改写既有行 / 越界写不影响 / 清空后基址复用）/ 多句柄隔离（扁平池 + 每句柄基址）/ disabled 全空操作 / 测算（3 行最长值 10 字 23200 × 9800、空 21600 × 4000、单行短值 21600 × 4800、值改 16 字 28000、`cmp-set-sw/sh` 覆盖 30000 × 5000）/ 渲染（FIELD 底 1200,1200,23200,9800、三行标签 @2400 `MUTED`、三行值右对齐 @20000 / @20000 / @15200 `FG`、两条 TRACK 分隔线、空行只剩底色不产生文本指令）（64 项断言） |
| `tests/core-v4.no` | 分层内核 v4（Entity → Element → Scene） |
| `tests/app-layer.no` | 阶段3：Ctx / Action / 焦点系统 |
| `tests/widget.no` | 阶段4：widget 构造器 + 主题 |
| `tests/interaction.no` | 交互逻辑单元测试 |
| `tests/logic/` | `no test` L1–L3 纯逻辑（独立 package，无 shim 依赖） |
| `tests/kernel.no` `tests/kernel2.no` `tests/test-kernel.no` | 旧 470 行完整分层原型 / 大写修复版 / 早期拼接脚本产出；三份已统一为大写全局 + `->` guard（收尾轮，`test-kernel` 输出 `elements: 2`）。拼接脚本 `gen-test.sh` 已于阶段81 删除（仅 3 行 cat，产出静态保留） |
| `tests/probe.no` `tests/test-l1.no` `tests/sv.no` `tests/t2.no` `tests/t3.no` | 早期探针；`test-l1`（L1 几何 + 实体注册表集成）/ `t2` / `t3` 已在收尾轮转绿 |

仓库 `example/` 区：
| 文件 | 作用 |
|---|---|
| `example/noui-gpu-demo/` | 阶段6：SDL_GPU 演示（独立 package） |
| `example/noui-pkgtest/` | 早期包结构探针（独立 package） |

## 验收记录

```
$ ./run.sh
noui on SDL 3.4.18
font shaping: 1
window handle: 506987857408
bye                          # ESC / 超时后正常退出

$ ../bin/no run -cc ./ccwrap.sh tests/interaction.no
all-ok=true
ALL INTERACTION TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/app-layer.no
ALL APP-LAYER TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/widget.no
ALL WIDGET TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/cmp-scene.no
scene-count=17 all-ok=true
ALL CMP-SCENE TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/app-assemble.no
win=truetruetrue fx=true col=truetrue bg=truetrue quit=true
layout=truetruetruetruetrue
select=truetruetruetrue hit-open=true hit-closed=true
hover=truetruetrue slider=truetruetrue
scene root=12 dlg-closed=0 dlg-open=5 -> truetruetrue
all-ok=true
ALL APP-ASSEMBLE TESTS PASSED

$ ../bin/no build -cc ./ccwrap.sh -o dist/main-app tests/main-app.no && ./dist/main-app
noui (app) on SDL 3.4.18
window handle: 531422744064        # 组件树 → 布局 → Scene → SDL，窗口持续存活
bye                          # ESC / 超时后正常退出

$ ../bin/no build -cc ./ccwrap.sh -o dist/main-form tests/main-form.no && ./dist/main-form
noui on SDL 3.4.18
window handle: 528022111232        # 表单装配：输入 / 下拉 / 滑杆 / 弹窗全链路
bye                          # 900 帧后自动收尾，exit 0（约 17s）

$ ../bin/no run -cc ./ccwrap.sh tests/dv.no
=== dv tests ===
A build=truetruetrue reuse=truetruetrue del=true add+order=truetrue reorder=true
B nest=truetruetruetruetrue edit=truetrue nest-del=true
C cond=truetrue on=truetrue off=true
D select=truetrue edit=true
E flags=truetrue
F act=truetruetrue dispatch=truetrue edit=true
G repeat=truetruetrue reuse=true grow=truetrue shrink=true empty=true clamp=truetrue
H loop=true state=true diff=true
ops A=2,0,1,1,0 B=3,0,1 C=1,3,2 D=3,0 E=1,0,0
ops F=2,0 G=3,0,2,4,0,2,5 H=2,0,0
I catalog=true flags-on=true flags-off=true fallback=true
J builders=true props=true flag-fns=true
K reduce=truetruetrue skip=true back=true view=true clamp=true
all-ok=true
ALL DV TESTS PASSED

$ ../bin/no build -cc ./ccwrap.sh -o dist/main-dv tests/main-dv.no && ./dist/main-dv
noui on SDL 3.4.18
window handle: 501383218176        # 声明式：dva-run 接管主循环，按名调三个回调 -> 视图重建 -> 调和进活树
bye frames=900 ops=125 clicks=0 rows=2 sel=0 pick=0 tst=0 scrl=0 sort=0 vsub=0 lsc=0 dock=22000 edoff=0 tsel=-1 toff=0 pal=0   # 首帧 125 个节点（阶段19 三页标签 +7、阶段20 多选 +5、阶段21 下拉仍是 4 个节点、阶段22 触发按钮 +1、阶段23 滚动列表 +11（容器 + 10 行）；阶段24 把它换成 20 行虚拟列表 -> 容器 + 可见的 5 行 = +6，所以 64 -> 59；阶段25 加搜索框 +1（输入框本身），所以 59 -> 60；阶段26 换 dv-order-list + order 下拉，60 -> 65；阶段27 左栏换 dv-scroll 滚动容器 + 四字段校验表单（1 表单容器 + 4 标签 + 4 输入 + 1 状态标签 + 1 提交按钮 + 1 滚动容器 − 原左栏表单容器 = +11），65 -> 76；阶段28 右栏换 dv-table-list 两列表格（表头 1 + 表头单元格 2 + 滚动容器 1 + 可见 3 行 × 3 节点 = 13，原阶段26 的 1 容器 + 可见 5 行 = 6 → +7），76 -> 83；阶段29 两栏行从 dv-row 换成 dv-dock-split —— 都是 1 个节点，节点数不变；阶段30 左栏底部加声明式代码编辑器 -> 1 个标题标签 + 21 个节点（滚动容器 + 内容容器 + 4 行 ×（行 + 行号 + token），光标所在行把一个 token 拆成「前缀 / 光标 / 后缀」所以多 2 个），83 -> 105；阶段31 左栏顶部加声明式树 -> 1 个标题标签 + 树 8 行 × 3（行 + 箭头 + 文本）+ 滚动容器 + 2 个按钮 = +19，105 -> 124；阶段32 树下面加 palette 触发按钮 +1（面板关着时只登记 key、不建子树），124 -> 125，把面板打开跑一遍是 144（再多 19 个节点 = 面板根 + 输入 + 列表 + 8 行 × 2）；通知默认不活，toast 子树不计），之后 899 帧零结构操作，exit 0（连跑两次一致）

$ ../bin/no run -cc ./ccwrap.sh tests/dva.no
=== dva tests ===
U input-kind=truetruetruetruetruetrue
V focus=truetruetruetruetruetrue
W keyboard=truetruetruetrue
X counters=truetrue
all-ok=true
ALL DVA TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dv-style.no
=== dv-style tests ===
Y theme-def=truetruetruetruetruetruetruetruetruetrue
Z theme-set=truetruetrue
AA var=truetruetruetruetruetruetrue
AB paint=truetruetruetruetruetruetruetruetrue
all-ok=true
ALL DV-STYLE TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-bind.no
=== dva-bind tests ===
Y bind=truetruetruetrue
Z hot=truetruetruetruetrue
AA sync=truetruetruetruetruetruetruetruetruetrue
all-ok=true
ALL DVA-BIND TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-repeat.no
=== dva-repeat tests ===
P build=truetruetruetruetruetruetruetruetrue
Q clamp=truetruetruetruetruetruetrue
R loop=truetruetruetruetruetruetruetrue
S diff=truetrue
T del=truetrue
all-ok=true
ALL DVA-REPEAT TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-overlay.no
=== dva-overlay tests ===
U mark=truetruetruetruetruetrue
V measure=truetrue
W layout=truetruetrue
X hit=truetruetruetrue
Y paint=truetrue
all-ok=true
ALL DVA-OVERLAY TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-anchor.no
=== dva-anchor tests ===
L1 box=1200,1200,80000,60000 anchor=2400,5600,10000,2000 pop=2400,8400,8800,4800
L2 box=1200,1200,80000,6000 anchor=2400,5600,10000,2000 pop=2400,1200,11200,6000
Z mark=truetruetruetrue
Y live=truetruetruetrue
L layout=truetruetruetruetruetrue
H hit=truetruetrue
P paint=true
all-ok=true
ALL DVA-ANCHOR TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-hover.no
=== dva-hover tests ===
H box=1200,1200,77600,8000 tip=38000,30000,24000,4800
Z mark=truetruetruetruetrue
Y live=truetruetruetrue
S sync=truetruetruetruetrue
H hit=truetrue
P paint=true
T e2e=truetrue
all-ok=true
ALL DVA-HOVER TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-disabled.no
=== dva-disabled tests ===
Z mark=truetruetruetruetrue
Y live=truetruetruetrue
D dispatch=truetruetrue
K hotkey=truetrue
F focus=truetruetrue
H hit=true
V view=truetrue
all-ok=true
ALL DVA-DISABLED TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-tabs.no
=== dva-tabs tests ===
Z mark=truetruetruetruetruetruetruetruetrue
Y live=truetruetruetruetrue
D disp=truetruetrue
L lay=truetruetrue
P paint=truetrue
E e2e=truetruetruetruetruetrue
all-ok=true
ALL DVA-TABS TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-sel.no
=== dva-sel tests ===
Z mark=truetruetruetruetruetrue
F fill=truetruetrue
Y live=truetruetruetruetrue
D disp=truetruetrue
E e2e=truetruetruetruetruetrue
all-ok=true
ALL DVA-SEL TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-select.no
=== dva-select tests ===
Z mark=truetruetruetruetruetruetruetruetruetruetruetrue
Y live=truetruetruetruetruetrue
D disp=truetruetruetruetrue
E e2e=truetruetruetruetruetruetruetruetrue
all-ok=true
ALL DVA-SELECT TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-toast.no
=== dva-toast tests ===
Z mark=truetruetruetruetruetruetruetruetruetruetrue
Y live=truetruetruetrue
D disp=truetruetrue
E e2e=truetruetruetruetruetruetruetruetruetruetruetruetrue
all-ok=true
ALL DVA-TOAST TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-scroll.no
=== dva-scroll tests ===
M mark=truetruetruetruetruetruetrue
L layout=truetruetruetruetruetruetruetruetruetruetruetrue
P paint=truetruetruetruetrue
H hit=truetruetruetruetrue
W wheel=truetruetruetruetruetruetruetruetrue
all-ok=true
ALL DVA-SCROLL TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-virtual.no
=== dva-virtual tests ===
M mark=truetruetruetruetruetrue
L layout=truetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetrue
P paint=true
H hit=truetruetrue
W wheel=truetruetruetruetruetruetruetruetruetrue
R slice=truetruetrue
all-ok=true
ALL DVA-VIRTUAL TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-filter.no
=== dva-filter tests ===
M mark=truetruetruetruetruetrue
F filter=truetruetruetruetruetruetruetruetruetruetruetruetrue
L layout=truetruetruetruetruetruetruetruetruetruetruetruetrue
P paint=true
H hit=truetruetrue
W wheel=truetruetruetruetruetruetruetruetruetrue
R mapped=truetruetruetrue
all-ok=true
ALL DVA-FILTER TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-order.no
=== dva-order tests ===
S sort=truetruetruetruetruetruetrue
G group=truetruetruetruetruetrue
L layout=truetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetrue
P paint=true
H hit=truetruetruetrue
W wheel=truetruetruetrue
all-ok=true
ALL DVA-ORDER TESTS PASSED

$ ../bin/no run -cc ./ccwrap.sh tests/dva-valid.no
=== dva-valid tests ===
V rule=truetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetrue
F form=truetruetruetruetruetruetrue
L view=truetruetruetruetruetruetruetruetruetrue
P paint=truetrue
H hit=truetruetruetrue
all-ok=true
ALL DVA-VALID TESTS PASSED

$ ./build-shims.sh && ../bin/no build -cc ./ccwrap.sh -o dist/main-dv tests/main-dv.no
[shim] 完成：libnoui-shim.a / libnoui-gpu-shim.a
Build successful: dist/main-dv

$ ./dist/main-dv
window handle: 512097566720
bye frames=900 ops=76 clicks=0 rows=2 sel=0 pick=0 tst=0 scrl=0 sort=0 vsub=0 lsc=0

$ cd tests/logic && ../../../bin/no test .
all-ok=true
ALL TESTS PASSED

$ cd ../example/noui-gpu-demo && ./gpu-demo
Metal API Validation Enabled      # SDL_GPU 在 macOS 走 Metal
window handle: 528093741056
```

## 验收记录（阶段28：声明式虚拟表格）

纯逻辑测试（32 项断言，无窗口）：
```sh
$ ../bin/no run -cc ./ccwrap.sh tests/dva-table.no
=== dva-table tests ===
R rows=truetruetrue…(11 true)
L list=truetrue…(16 true)
P paint=truetrue
H hit=truetrue…(4 true)
all-ok=true
ALL DVA-TABLE TESTS PASSED
```
R 行结构 / 列宽 / plan 映射 / 通栏组标题 / `count` 与 `start` 两端夹紧；
L 表头 + 声明内容高 → `maxoff`（20 行 73600 / 63600，分组 22 行 80800 / 70800）、
窗口切片、状态驱动偏移、组件复用、零操作重渲染、空 plan；
P 行指令带裁剪矩形；H 命中单元格 → `DV-A-SET` + 载荷。

窗口端到端：
```sh
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-dv tests/main-dv.no && ./dist/main-dv
noui on SDL 3.4.18
window handle: 512227049984
bye frames=900 ops=83 clicks=0 rows=2 sel=0 pick=0 tst=0 scrl=0 sort=0 vsub=0 lsc=0
```
右栏那条 20 行列表换成两列表格（表头 `name` / `key` 不滚，容器里只挂可见的
3 行，每行 2 个单元格），上方「order」下拉原样驱动五档模式，分组模式下多出来的
组标题变成通栏行。左栏让宽 300px → 220px、右栏视口 160px → 112px，
给表头（36px）与「order」下拉（40px）让位 —— 否则 420px 高的窗口装不下，
下拉会被顶出屏外（这是实测出来的：表头自动量高 48px 时会把下拉推到 y=40400，
已经超出内容底 39600）。首帧 `ops` 76 → 83，之后 899 帧零结构操作，exit 0。

全量回归（无窗口测试全跑，`tests/main-*.no` 是交互 demo 不计）：
```sh
$ for f in tests/*.no; do case "$f" in *main-*|*tmp-*) continue;; esac; ../bin/no run -cc ./ccwrap.sh "$f"; done
# app-assemble / app-layer / cmp-scene / components-core / components-smoke / core-v4 /
# dv-layout / dv-style / dv / dva-anchor / dva-bind / dva-disabled / dva-dock /
# dva-filter / dva-hover / dva-order / dva-overlay / dva-repeat / dva-scroll /
# dva-sel / dva-select / dva-table / dva-tabs / dva-toast / dva-valid /
# dva-virtual / dva / interaction / kernel2 / probe / sv / widget  —— 全部 PASSED
# kernel / t2 / t3 / test-kernel / test-l1 是早期遗留草稿（小写全局绑定，被现行
# 编译器的命名规则拒绝），与本阶段无关，阶段27 之前就是红的

$ cd tests/logic && ../../../bin/no test .
all-ok=true
ALL TESTS PASSED
```

## 验收记录（阶段29：声明式可拆面板）

`tests/dva-dock.no`（31 项断言，全过）：

```sh
$ ../bin/no run -cc ./ccwrap.sh tests/dva-dock.no
=== dva-dock tests ===
M mark=truetruetruetruetruetruetruetrue
L layout=truetruetruetruetruetrue
H hit=truetruetruetrue
D drag=truetruetruetruetruetruetrue
V vertical=truetruetruetruetrue
R rebuild=truetrue
all-ok=true
ALL DVA-DOCK TESTS PASSED
```

`M` 八项（r1..r8）：`dv-dock-split` 造出的是 `C-DOCK`；`L-H` 横向提示在位；
`gap` 就是声明的拖杆命中区；`value` = 左屏最小宽、`value2` = 最大宽；
动作是 `DV-A-CHANGE` 且载荷是状态槽；视图节点可见且可用；改状态重建零结构操作；
重建后上下限声明原样保留（夹紧界是**声明**的，不随拖拽漂移）。
`L` 六项：左屏 x = 容器内边距后的位置；左屏宽 = 状态槽；左屏高 = 声明值；
右屏 x = 左屏 x + 左屏宽 + `gap`；右屏右缘 = 容器右缘 − 内边距（grow 语义）；
右屏与左屏顶对齐、同高。`H` 四项：点左屏 -> 命中左屏；**点两屏之间那条间隙
-> 命中 `C-DOCK` 容器**（`cs-hit` 的自身矩形兜底）；点容器内边距 -> 也命中
容器；点容器外 -> 不命中。拖杆的全部依据就是这两条：间隙命中容器，而事件侧
还能凭光标是否落在「左屏右缘 .. 左屏右缘 + gap」区间把它和普通容器点区分开。
`D` 七项：按下抓住（`dva-drag-of` = dock）；移动按 `nv = px − 左屏.x` 换算并
写回状态槽（20000 − 2400 = 17600）；拖进左屏以内按下限 8000 夹紧；拖出右界按
上限 28000 夹紧；松手后再移动不动；点在面板内部不抓（命中的是面板）；点在容器
内边距不抓（命中的是 dock 但不在间隙）。`V` 四项：竖拆时上屏 y = 容器内边距后
位置、上屏高 = 状态槽；按间隙抓住；按 `py` 换算（20000 − 2400 = 17600）；
只甩 `px` 而 `py` 不动 -> 值不变（竖向换算只认 `py`）。`R` 两项：拖完重建视图
零结构操作；新布局里左屏宽 = 新状态（17600）。

demo：`tests/main-dv.no` 的两栏行从 `dv-row` 换成 `dv-dock-split` —— 都是
1 个节点，首帧 `ops` 仍是 83，之后 899 帧零结构操作：

```sh
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-dv tests/main-dv.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib ./dist/main-dv
bye frames=900 ops=83 clicks=0 rows=2 sel=0 pick=0 tst=0 scrl=0 sort=0 vsub=0 lsc=0 dock=22000
```

左屏初始 220px、最小 120px、最大 420px（夹紧上限），拖杆命中区 8px
（= `CS-GAP`，与容器默认间隙一致）。全量回归 32 个无窗口测试全部 PASSED
（列表见上，新增 `dva-dock`），`tests/logic` 仍 `all-ok=true`。

## 验收记录（阶段30：声明式代码编辑器）

`tests/dva-editor.no`（61 项断言，全过）：

```sh
$ ../bin/no run -cc ./ccwrap.sh tests/dva-editor.no
=== dva-editor tests ===
T lex=truetruetruetruetruetruetruetruetruetruetruetruetruetruetruetruetrue
E lines=truetruetrue…(6 true)
K edit=truetruetruetruetruetruetruetruetruetruetruetruetrue
W window=truetrue…(3 true)
F follow=truetrue…(4 true)
A assemble=truetruetruetruetruetruetruetruetrue
all-ok=true
ALL DVA-EDITOR TESTS PASSED
```

`T` 十八项（r1..r18）：`dv-lex-line` 的 token 数 / 文案 / 颜色 —— `''` → 0；
`';abc'` → 1 段注释（`CS-TH-MUTED`）；`'"hi"'` → 1 段字符串（`CS-TH-OK`）；
`'42'` → 数字（`DV-C-NUM`）；`'let'` → 关键字（`CS-TH-ACCENT`）；`'x'` → 普通
标识符（`CS-TH-FG`）；`'  '` → 一段空白；`'let x'` → 2 段（`let` / ` x`，**相邻
同色被 `dv-run-push` 并成一段**）；`'42 43'` → 3 段（`42` / ` ` / `43`）；
`'a;b'` → 2 段（`a` / `;b`，注释吃到行尾）；`'"a" "b"'` → 3 段；关键字表命中 /
不命中；`dv-lex-quote('"ab"cd', 0, '"') == 4`（配对引号）与 `dv-lex-quote('"ab',
0, '"') == 3`（未闭合吃到行尾）；`dv-byte-at` 越界给 0。
`E` 六项（r19..r24）：`dv-edit-split` / `dv-edit-join` 往返 —— `'a\nb'` → 2 行；
`'a\nb\n'` → **3 行**（结尾空行保留，否则「在最后一行末尾按回车」进不去）；
`''` → 1 行空串；`'x'` → 1 行。
`K` 十三项（r25..r37）：右移列 +1；插 `'Z'` → `'lZet x = 1'` 且列 +1；退格 →
`'let x = 1'`；回车 → `'l\net x = 1'`（光标 L1 C0）；上移回 L0 C0；下移回 L1 C0；
**Tab 插入 4 个空格且光标前进 4**（`'l\n    et x = 1'`，C4）；4 次左移到 L1 C0；
再左移**跨到上一行末尾** L0 C1；退格把两行并成 `'\n    et x = 1'` 且光标落到拼接处
C0；`'q'` 打得出来；跨行退格 `'ab\ncd'` + 下移 + 退格 → `'abcd'` L0 C2；行首退格到顶
不再吞字符（先右移两次再退格三次 → `''` C0）。
`W` 三项：`dv-win-range(0, 14400, 2400, 10)` → `[0, 5)`；`n = 0` → `[0, 0)`；
`off = 100000` → `[9, 10)`。
`F` 四项：光标在 L0 → 偏移 0 且状态槽不变；光标跳到 L8 → 窗口重排到 15600 且写回
状态槽；再调一次稳定在 15600（**光标没动就不重排**）；强制把偏移槽写回 0 而光标
不动 → 返回 0（**滚轮推走的窗口不会被弹回去**）。
`A` 十七项（r45..r61）：`dv-render` + `cs-layout` 后 `dv-live-deep(root, 900)` 是
`C-SCROLL`；`dv-edit-of(dv-node-by-key(900))` = 文本槽；声明内容高 = 8000（2 行）；
`dv-scroll-start` = 0；行节点 1001 在、光标节点 10001001 在；行号文案 = `'0'`；
命中编辑器内部 → `dva-edit-find` = 900，命中编辑器根本身也是 900，命中窗口根 /
`-1` 是 -1；`dva-focus(hit)` → `DVA-EDIT-FOCUS[0]` = 900；`dva-edit-keyboard(122)`
→ 文本变成 `'zlet x = 1\nlet y = 2'`；重建一次结构不变、**再重建一次 `ops` = 0**；
点空白 → 焦点释放；空文本仍有光标（编辑器根还在）。

窗口端到端：
```sh
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-dv tests/main-dv.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib ./dist/main-dv
noui on SDL 3.4.18
window handle: 512227049984
bye frames=900 ops=105 clicks=0 rows=2 sel=0 pick=0 tst=0 scrl=0 sort=0 vsub=0 lsc=0 dock=22000 edoff=0
```

左栏底部多了一个编辑器：`dv-code-editor(DEMO, 960, D-ED-TEXT, D-ED-OFF, 3200,
14400, 2400, 4800, 9700, lc)` + `dv-size(ed, dk, 14400)`，初始文本是
`'let name = "noui"\n; a comment\nlet n = 42\nlet ok = 1'`（关键字 / 字符串 / 注释 /
数字四样着色都齐了）。首帧 `ops` 83 → 105：1 个 `editor` 标题标签 + 编辑器 21 个
节点（滚动容器 + 内容容器 + 4 行；第 0 行 `let` 上带着光标，被拆成「空前缀 +
2px 光标 + `let`」所以比别的行多 2 个）。行号右对齐 0..3，行高 24px，视口 144px，
行号槽 48px，滚轮步长 32px。新增 `D-ED-OFF = 24`（`with-len(25)`）与字符串槽
`D-ED-TEXT = 6`（`dv-bind-t-ensure(7)`），页头多回显一个 `edoff=`，reset 多写
`D-ED-OFF = 0` + 把文本设回初始值。之后 899 帧零结构操作，exit 0。

## 验收记录（阶段31：声明式树）

`tests/dva-tree.no`（42 项断言，全过）：

```sh
$ ../bin/no run -cc ./ccwrap.sh tests/dva-tree.no
=== dva-tree tests ===
Z mark=truetruetruetruetruetruetruetruetruetruetruetruetruetruetrue
Y live=truetruetruetruetrue
D disp=truetruetruetruetruetruetruetruetruetrue
E e2e=truetruetruetruetruetruetruetruetruetrue
all-ok=true
ALL DVA-TREE TESTS PASSED
```

`Z` 十六项（r1..r16）：拍平 —— 13 节点 / 根 + src 展开 → `m = 8`，可见行表
`[0,1,5,6,7,2,3,4]`、层级 `[0,1,2,2,2,1,1,1]`；挂载出 `C-SCROLL`（key 50）带 8 个
孩子；行 0 是 `C-FORM`、`value = 0`、2 个孩子、动作 `DV-A-SET(D-SEL)`；箭头 0 =
`TR-ARROW-OPEN`（`v`）且宽 `TR-ARROW-W`；文本 = `'noui'`；src 行层级 1 → 箭头宽 =
`TR-INDENT + TR-ARROW-W`、仍 `v`；tests 行收起 → `>` 且箭头挂
`DV-A-TOGGLE(D-OPEN + 2)`；叶子（Makefile）箭头空、无动作、**宽度仍按层级给**；
内容高 = 27200（`8*2400 + 7*800 + 2*1200`）；起始行 0；选中态 —— 行 flags =
`dv-on-sel()`、行底色 = `cs-theme(CS-TH-TRACK)`、文本色 = `cs-theme(CS-TH-ACCENT)`
三处一致，换回未选中复原成 `dv-on()` / 底色 0。
`Y` 五项（r17..r21）：首帧 `ops = 1 + 8*3`；活树里行是 `C-FORM`、文本 `'noui'` 在；
只换选中 = **零结构操作**且活树行底色变成 `CS-TH-TRACK`；收起 src = 有结构操作且
节点 5 的活节点消失；再展开 = 有结构操作且节点 5 回来。
`D` 十项（r22..r31）：`dv-dispatch` 命中 src 箭头 = `DV-A-TOGGLE` + 载荷
`D-OPEN + 1`；命中行 = `DV-A-SET` + 载荷 `D-SEL`；归约后 src 收起；归约后选中 = 0；
叶子箭头 `dispatch` = 0；`DV-A-FILL`（`value = 1`，`value2 = 13`）一次写 13 个槽、
回执 13、拍平后 `m = 13`；`value = 0` 全收起 → 只剩根（`m = 1`，行 0 = 节点 0）；
`value2 = 0` 不写、回执 0、状态不变。
`E` 十一项（r32..r42）：首帧 `ops = 1 + 8*3`；`cs-layout` 后 `cs-hit` 命中 src 行
正中 = 该行的活句柄；派发 + 归约 → `D-SEL = 1`；重建 = **零结构操作**且活树行底色
变 `CS-TH-TRACK`；命中箭头正中 = 箭头活句柄；派发 = `DV-A-TOGGLE`、归约后
`D-OPEN + 1 = 0`；重建后节点 5 消失；偏移 100px → 滚动容器只剩 5 个孩子，首行 =
节点 6、末行 = 节点 4；全部展开 → 8 个孩子且 `cmp-scroll-max > 0`；选中节点 8 的
文本色 = `cs-theme(CS-TH-ACCENT)`。

窗口端到端：
```sh
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-dv tests/main-dv.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib ./dist/main-dv
noui on SDL 3.4.18
window handle: 509566524416
bye frames=900 ops=124 clicks=0 rows=2 sel=0 pick=0 tst=0 scrl=0 sort=0 vsub=0 lsc=0 dock=22000 edoff=0 tsel=-1 toff=0
```

左栏顶部多了一棵树：`dv-label(89, 'tree', lc)` + `dv-tree-view(DEMO, 980, D-TOFF,
3200, 16800, 2400, 13, DEMO-TREE-TEXTS, DEMO-TREE-K0, DEMO-TREE-KN, DEMO-TREE-PAR,
D-TOPEN, D-TSEL, 9800, lc)` + `dv-size(tr, dk, 16800)`，下方两个幽灵按钮
`expand all` / `collapse all`（同一个 `DV-A-FILL`，`value` 一个 1 一个 0，载荷 =
`D-TOPEN`）。13 个节点就是 noui 自己的目录（`noui` / `src` / `tests` / `docs` +
各级文件），初始根与 `src` 展开 → 可见 8 行。新增 `D-TOPEN = 25` / `D-TSEL = 38` /
`D-TOFF = 39`（`with-len(40)`）与 `DEMO-TREE-*`；文案数组 `DEMO-TREE-TEXTS` 用
`with-len(13)` + 逐项写（模块级 `[]str` **字面量**在函数体里读出来是空的，见
`ARCHITECTURE.md §5.25`），另两组 `[]i64` 字面量不受影响。页头多回显 `tsel=` /
`toff=`，reset 多写展开槽（根 + src 展开、其余收起）+ `D-TSEL = -1` + `D-TOFF = 0`；
启动处显式写 `DEMO[D-TOPEN] = 1` / `DEMO[D-TOPEN+1] = 1` / `DEMO[D-TSEL] = -1`
（demo 不走 reset 命令，所以初始态要自己写全）。首帧 `ops` 105 → 124（1 个标题标签 +
树 8 行 × 3 + 滚动容器 + 2 个按钮 = 19），之后 899 帧零结构操作，exit 0（连跑两次
输出逐字节一致）。

全量回归（无窗口测试全跑，`tests/main-*.no` 是交互 demo 不计）：**PASS=34 FAIL=5**
—— 阶段30 的 33 个 PASSED 加 `dva-tree`；红的仍是 `kernel` / `t2` / `t3` /
`test-kernel` / `test-l1` 这 5 个早期遗留草稿（小写全局绑定，被现行编译器的命名规则
拒绝），与本阶段无关。`src/*.no` 全量 `no vet`：`dv.no` 零错误 155 hints（与阶段30
基线一致），`dv-app.no`（经 demo 构建）/ `cmp-scene.no` / `app.no` / `geom.no` 零错误，
`dv-app.no` 单文件 vet 的 7 处「未定义」（`dv-app-reduce` / `-click` / `-view` 三个
装配层名字，2026-11-22 实测）是装配层固有（要由 import 它的程序提供），
`entity.no` / `pm-*.no` / `pushmod*.no` 是内核
草稿，`d-struct.no` 是空文件。

## 验收记录（阶段32：声明式命令面板）

`tests/dva-palette.no`（34 项断言，全过）：

```sh
$ ../bin/no run -cc ./ccwrap.sh tests/dva-palette.no
=== dva-palette tests ===
Z mark=truetruetruetruetruetruetruetruetruetruetruetruetruetrue
Y live=truetruetruetruetruetrue
D disp=truetruetruetruetruetruetrue
E e2e=truetruetruetruetruetruetrue
all-ok=true
ALL DVA-PALETTE TESTS PASSED
```

`Z` 十四项（r1..r14）：关着 → `dv-node-by-key(P-KEY) < 0` 且 `dv-pal-open-key(ST)`
= -1；开着 → 面板根是 `C-FORM` 且 flags = `dv-on-overlay()`；输入是 `C-INPUT`
且 `dv-bind-of` = 查询槽；列表是 `C-SCROLL` 且 8 个孩子；行 0 = `C-FORM`、
`value` = `P-ACTS[0]`、动作 `DV-A-RUN`、载荷 = 命令码槽；`value2` = 开关槽；
文本 = `'new file'`；游标在 0 → 行 0 flags = `dv-on-sel()`、行 1 = `dv-on()`；
行 key 按**源行号**（源行 5 = `'find in files'`、`value` = `P-ACTS[5]`）；
内容高 = 30400（`8*2800 + 7*800 + 2*1200`）；命中数 = 8 / 游标 = 0 /
`dv-pal-cur-key` = `P-KEY0`；`dv-pal-open-key` = `P-KEY`；`dv-pal-of(面板根)` =
`P-KEY`；关面板 → 整棵子树消失且 `open-key` 回 -1。
`Y` 六项（r15..r20）：首帧 `ops = 3 + 8*2`；活树里行是 `C-FORM`、文本 `'new file'`
在；查询改成 `'s'` → 有结构操作且命中数 = 4（`save` / `save as` / `close` /
`find in files` 都含 s）；`dv-pal-move` 下移 → **零结构操作**且游标 = 1；
退格回空查询 → 8 行全回来且 `dv-bound(D-Q)` = `''`；关面板 → 有结构操作且活树
里的面板根消失。
`D` 七项（r21..r27）：`dv-dispatch(P-KEY0)` = `DV-A-RUN` + 载荷 = 命令码槽；
`dv-apply` 回执 2 且 `ST[D-CMD]` = `P-ACTS[0]` / `ST[D-OPEN]` = 0；过滤 `'sa'`
→ 命中 2 行、游标 0；过滤 `'z'` → 命中 0、游标 -1、`dv-pal-cur-key` = -1；
空命中时移动游标不动；`dv-pal-type(pk,'f')` → `'zf'`；`dv-pal-backspace` → `'z'`。
`E` 七项（r28..r34）：`cs-layout` 后 `cs-hit` 命中行正中 = 行自己**或其父**
（`cs-hit` 返回最深节点，行内那个文本标签也会被命中）；派发 + 归约 = `DV-A-RUN` +
回执 2 + 写命令码 + 清开关槽；面板焦点下 `↓` → 游标 1 且 `dv-pal-cur-key` =
`P-KEY0 + 100`；回车 → `ST[D-CMD]` = `P-ACTS[1]` / `ST[D-OPEN]` = 0 / 归约命中
计数 1；可打印字符（`'q'` = 113）直接进查询串 → `dv-bound` = `'q'` 且命中 1 行
（面板自己收键盘，不需要先点输入框）；ESC → `ST[D-OPEN]` = 0；命中面板里的输入
框时 `dva-pal-find` 仍 = 面板 key（装配层据此不把焦点交给它）。

窗口端到端：
```sh
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-dv tests/main-dv.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib ./dist/main-dv
noui on SDL 3.4.18
window handle: 4351350688
bye frames=900 ops=125 clicks=0 rows=2 sel=0 pick=0 tst=0 scrl=0 sort=0 vsub=0 lsc=0 dock=22000 edoff=0 tsel=-1 toff=0 pal=0
```

左栏树下面多了一个主色 `palette` 按钮（`DV-A-SET(D-PAL-OPEN)` + 快捷键 `p` = 112）
和一行 `dv-command-palette(DEMO, 99, D-PAL-OPEN, D-PAL-Q, D-PAL-OFF, D-PAL-CMD, 8,
DEMO-PAL-TEXTS, DEMO-PAL-ACTS, 2000, page)`。8 条命令（`new file` / `open file` /
`save` / `save as` / `close tab` / `find in files` / `toggle terminal` / `quit`）
的文案数组同样用 `with-len(8)` + 逐项写。新增 `D-PAL-OPEN = 40` /
`D-PAL-OFF = 41` / `D-PAL-CMD = 42`（`with-len(44)`）与字符串槽 `D-PAL-Q = 7`
（`dv-bind-t-ensure(8)`）；页头多回显 `pal=`，reset 多写 `D-PAL-OPEN = 0` /
`D-PAL-CMD = 0` + `dv-bound-set(D-PAL-Q, '')` + `dv-pal-reset(99)`。执行走显式
命令（`pay == D-PAL-CMD`）：归约表达不了「顺带弹个通知」，所以补一条
`D-TOAST = dv_frame()`。行 key 段选 `2000 + 源行号*100`，避开编辑器的
`960` / `9700+` 与树的 `980` / `9800+`（撞了 `dv-sync` 会按 `(key, kind)`
复用错组件）。首帧 `ops` 124 → 125（多的 1 个是触发按钮；面板关着时只登记 key、
不建子树），把面板打开跑一遍是 144（再多 19 个节点 = 面板根 + 输入 + 列表 +
8 行 × 2），`bye … pal=0`，exit 0（连跑两次输出逐字节一致，只有 window handle
这个指针不同）。

全量回归（无窗口测试全跑，`tests/main-*.no` 是交互 demo 不计）：**PASS=35 FAIL=5**
—— 阶段31 的 34 个 PASSED 加 `dva-palette`；红的仍是 `kernel` / `t2` / `t3` /
`test-kernel` / `test-l1` 这 5 个早期遗留草稿（小写全局绑定，被现行编译器的命名规则
拒绝），与本阶段无关。`src/*.no` 全量 `no vet`：`dv.no` 零错误 155 hints（与阶段30/31
基线一致），`dv-app.no`（经 demo 构建）/ `cmp-scene.no` / `app.no` / `geom.no` 零错误，
`dv-app.no` 单文件 vet 的 7 个「未定义」是装配层固有（要由 import 它的程序提供
`dv-app-reduce` / `-click` / `-view`），`entity.no` / `pm-*.no` / `pushmod*.no` 是内核
草稿，`d-struct.no` 是空文件。

## 验收记录（阶段33：命令式树）

`tests/cmp-tree.no`（36 项断言，全过）：

```sh
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/cmp-tree
ctor=truetruetrue model=truetruetruetrue
flat=truetruetruetruetruetruetruetrue
sync=truetruetruetruetruetruetruetrue
select=truetruetrue resync=truetruetrue
hit=truetruetrue isolate=truetruetruetrue
all-ok=true
ALL TREE TESTS PASSED
```

八组：`ctor` 三项（`cmp-kind` = `C-TREE` / `cmp-value` = -1 / 节点数 0）；`model`
四项（5 个节点的文本、`cmp-tree-kids` = 2/1/0、`cmp-tree-has-kids`）；`flat` 八项
（全收起 → 2 行 `[r0,b0]` 层级 `[0,0]`；展开 `r0` → 4 行 `[r0,a0,a2,b0]` 层级
`[0,1,1,0]`；再展开 `a0` → 5 行且 `f3[2]` = `a1` / 层级 2；`cmp-tree-toggle` 翻回
2 行）；`sync` 八项（行数 = 5 = `cmp-children(t1)`；`cmp-tree-node-of` 把行映回
`r0`/`a1`/`b0`；行是 `L-H` 的 `C-FORM` 且 2 个孩子；箭头标签是 `C-LABEL` /
`A-RIGHT` / 文本 `CT-OPEN` / `cmp-sw` = `CT-ARROW-W`；文本标签文本 `'r0'`；叶子箭头
文本 `''` 且 `cmp-sw` = `2*CT-INDENT + CT-ARROW-W`；未选中行底色 0 / 文本色 FG）；
`select` 三项（`cmp-tree-select` + 重 sync → 行底色 = SELB、带 `F-SELECTED`、文本色
= ACC）；`resync` 三项（旧行 `cmp-parent-of` = -1、`TR-ROW-NODE` / `TR-ARROW` 已清、
仍是 5 行不翻倍）；`hit` 三项（从文本标签 / 箭头 / 行自身上溯都得到行，从树本身上溯
得 -1，`cmp-tree-arrow-of` = 箭头）；`isolate` 四项（第二棵树 2 节点、`t1` 仍 5 节点、
`t1` 拍平仍 5 行、`cmp-tree-sync(t2)` 后 `cmp-children(t1)` 仍 5）。

窗口端到端（真实布局坐标下的命中链探针，跑完即删）：4 行树 `cs-layout` 后逐行取
`cs-rect` 中心点 `cs-hit`，`cmp-tree-row-of` 全部解析回该行自己（`node=2/3/4/5`），
箭头槽中心点也命中行 0，`checks=5 bad=0`，证明 demo 的点击路径（`cs-hit` →
`cmp-tree-row-of` → `cmp-tree-node-of` / `cmp-tree-arrow-of`）真的通。

```sh
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-tree tests/main-tree.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/main-tree
noui on SDL 3.4.18
window handle: 4390043696
bye frames=900 clicks=0
```

`tests/main-tree.no` 走的是和 `tests/main-form.no` 同一条纯命令式路子（顶层标量存状态、
主循环直接读写，没有声明式视图层）：左栏 `C-SCROLL`（定宽 22000 / 高 39600）包着
`cmp-tree()`，19 个节点（src 6 / tests 4 / docs 3 / tmp 2 + 4 个根）全展开 → 19 行 ×
2400 = 45600 > 视口 39600，滚轮因此真的能用；右栏详情面板回显选中节点的
`node` / `depth` / `kids` / `open` 与 `rows / nodes`。交互：点行选中、点箭头切换展开
（叶子没箭头，点了只选中）、↑↓ 在可见行里移动选中、←→ 收起/展开选中节点、Enter 切换、
滚轮滚动（命中顺着父链找到 `C-SCROLL` 才滚，夹紧到 `cmp-scroll-max`）、`e` / `c` 全展开
/ 全收起、`r` 重置、ESC / `q` 退出。900 帧后 `bye frames=900 clicks=0`，exit 0。

全量回归（无窗口测试全跑，`tests/main-*.no` 是交互 demo 不计）：**PASS=36 FAIL=5**
—— 阶段32 的 35 个 PASSED 加 `cmp-tree`；红的仍是 `kernel` / `t2` / `t3` /
`test-kernel` / `test-l1` 这 5 个早期遗留草稿（小写全局绑定，被现行编译器的命名规则
拒绝），与本阶段无关。`src/*.no` 全量 `no vet`：`components.no` 零错误 4 warnings
134 hints（警告数与阶段30–32 基线一致），`dv.no` 零错误 159 hints，`cmp-scene.no` /
`app.no` / `geom.no` 零错误，`dv-app.no` 单文件 vet 的 7 个「未定义」是装配层固有，
`entity.no` / `pm-*.no` / `pushmod*.no` 是内核草稿，`d-struct.no` 是空文件。
`dist/main-dv` 已按新 `components.no` 重跑，输出与阶段32 逐字节一致（`ops=125`）。

## 验收记录（阶段34：命令式代码编辑器）

`tests/cmp-editor.no`（65 项断言，11 组全过）：

```sh
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/cmp-editor
ctor=truetruetruetruetrue text=truetruetruetruetruetrue
clamp=truetruetruetrue edit=truetruetruetruetruetruetruetrue
move=truetruetruetruetruetrue key=truetruetruetruetruetrue
win=truetruetruetrue follow=truetruetruetruetrue
sync=truetruetruetruetruetrue
color=truetruetruetruetrue isolate=truetrue
all-ok=true
ALL EDITOR TESTS PASSED
```

`ctor` 五项（`cmp-kind` = `C-SCROLL` / `value` = 0 / `value2` = 3200 / `pad` = 1200 /
`gap` = 800）；`text` 六项（`set-text` 后 7 行、`text()` 往返一致、`del-line(0)` **真的
少一行**、`ins-line` 插一行、末行空行保留所以「最后一行末尾按回车」进得去）；
`clamp` 四项（空文本仍 1 行、光标行列夹紧、`set-cur` 越界收敛、删行后光标跟着夹）；
`edit` 九项（插字符 / 退格 / **跨行退格并入上行且光标落到拼接处** / 回车拆分 /
Tab 插 4 空格且列 +4 / `''` 空文本）；`move` 七项（左右 / 上下 / 跨行 / 行首行尾 /
空行）；`key` 六项（四个 `ED-K-*` / 退格 8 / 回车 13 / Tab 9 / `ED-PRINT` 可打印 /
其它键忽略）；`win` 四项（`cmp-win-range` 的 `i0` / `i1` / 负偏移 / `n = 0`）；
`follow` 六项（光标没动不重排窗口、动了才重排、重复调用稳定、**偏移槽不被弹回**、
`ED-SEEN` 生效）；`sync` 八项（行数 = 可见行数、行号文案 0..6、光标行被拆成
「前缀 + 2px 光标 + 后缀」、`ED-ROW` 标记、声明内容高 / 起始行号、旧行摘掉不翻倍）；
`color` 七项（关键字 `CS-TH-ACCENT` / 字符串 `CS-TH-OK` / 注释 `CS-TH-MUTED` /
数字 `ED-C-NUM` / 标识符与普通文本 `CS-TH-FG` / 空白 / **相邻同色合并**）；
`isolate` 三项（两个编辑器互不影响、光标各自独立、各挂各的行）。

窗口端到端：

```sh
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-editor tests/main-editor.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/main-editor
noui on SDL 3.4.18
window handle: 4323387664
bye frames=900 keys=0 clicks=0 rows=7
editor render OK
```

`tests/main-editor.no` 走的是和 `tests/main-tree.no` 同一条纯命令式路子（顶层标量存状态、
主循环直接读写，没有声明式视图层）：左栏就是 `cmp-editor()`（`L-GROW`，`sh` 跟
窗口高），右栏状态面板回显 `lines` / `cursor:l:c` / `offset` / `rows` / `keys+clicks`。
交互：打字 / 退格 / 回车 / Tab / 方向键（`cmp-editor-key`）、点行把光标跳到该行行首
（`cs-hit` → `cmp-editor-row-of` → 行在滚动容器子链里的下标 + `cmp-scroll-start`
算绝对行号）、滚轮（命中顺父链找到 `C-SCROLL` 才滚，夹紧到 `cmp-scroll-max`）、
`r` 重置、ESC / `q` 退出。重建段平铺在主循环顶层（没抽 `ed-refresh()`）：阶段34 时
`cmp-editor-sync` 包进函数再调会拿到 `undef` 句柄（`kids=0` 甚至段错误），根因是
编译器没把 `ED` 登记成模块存储，2026-11-22 已修，详见 `ARCHITECTURE.md §5.28`。
900 帧 `bye frames=900 keys=0 clicks=0 rows=7`，
exit 0；命中 / 点击上溯那两个小函数走函数路径实测正确（`hit=1 click=1 line=0`）。

全量回归（无窗口测试全跑，`tests/main-*.no` 是交互 demo 不计）：**PASS=37 FAIL=5**
—— 阶段33 的 36 个 PASSED 加 `cmp-editor`；红的仍是 `kernel` / `t2` / `t3` /
`test-kernel` / `test-l1` 这 5 个早期遗留草稿（小写全局绑定，被现行编译器的命名规则
拒绝），与本阶段无关。`src/*.no` 全量 `no vet`：`components.no` 零错误 4 warnings
137 hints（警告数与阶段30–33 基线一致，hints 比阶段33 多 3 条 = 新增编辑器代码的
溢出注解提示），`cmp-scene.no` / `app.no` / `dv.no` 零错误，`tests/cmp-editor.no` /
`tests/main-editor.no` 零错误；`dv-app.no` 单文件 vet 的 7 个「未定义」是装配层固有。
`dist/main-dv` 已按新 `components.no` 重跑，输出与阶段33 逐字节一致（`ops=125`）。

## 验收记录（阶段35：命令式虚拟表格）

`tests/cmp-table.no`（57 项断言，13 组全过）：

```sh
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/cmp-table
ctor=truetruetrue model=truetruetruetruetrue key=truetrue
sync=truetruetruetruetruetruetruetruetruetruetruetrue
sel=truetruetruetrue hit=truetruetruetruetruetrue
off=truetruetrue two=truetruetruetrue
order=truetruetrue stable=truetruetruetruetrue desc=truetruetrue
empty=truetruetruetruetrue redef=truetruetruetruetrue
all-ok=true
ALL TABLE TESTS PASSED
```

窗口 demo（`tests/main-table.no`）：

```sh
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/main-table
noui on SDL 3.4.18
window handle: 4321866160
bye frames=900 keys=0 clicks=0 rows=11 sel=-1
table render OK
```

`tests/main-table.no` 走的是和 `tests/main-editor.no` / `tests/main-tree.no` 同一条
纯命令式路子：3 列 20 行，左栏 `cmp-table(3, 20)`（`L-GROW`，`sh` 跟窗口高），
右栏状态面板回显 `sel` / `cell:行:列` / `off` / `max` / `rows` / `mode` /
`keys+clicks`。交互：点行选中（选中存源行号，排序后仍指同一行）、点单元格把
`cmp-table-cell-rc` 的结果（`ct-get` 读 `[]i64` 出参）回显到右栏、
`1` / `2` / `0` = 升序 / 降序 / 源顺序（`cmp-table-sort` 是对 `TB-ORDER` 的
**稳定**插入排序）、滚轮（`tb-hit-in` 顺 `cmp-parent-of` 上溯到表格根才滚，
夹紧到 `cmp-scroll-max`）、`r` 重置、ESC / `q` 退出。

两条坑（详见 `ARCHITECTURE.md §5.29`）：

1. `CHILD-IDX` 是全局扁平数组，**一个父的所有直接子必须先连续挂完，才能去填
   任何一棵子树**。`cmp-table-sync` 最初建完表头就填标签，3 个标签插进了表头和
   滚动体之间，`cmp-child(h,1)` 拿到 `C-LABEL` 而不是滚动体（探针实测
   `k0=92 k1=1 kidsB=0`）。改成「先挂 `hg` 和 `scr`，再回头填表头」后
   `k1=85 kidsB=8 content=33600`。
2. `;` 在 nolang 里是**行注释**，不是语句分隔符。键盘分支体写成
   `{ cmp-table-sort(0); tb-mode = 1; ... }` 会把收尾 `}` 一起注释掉，块一路
   吃到后面的 `}`，主循环被重新嵌套 —— 窗口活着但 `tb-frames` 永远不自增，
   headless 下 `loop f=0 / poll t=0` 无限刷屏。诊断靠两层二分：先按四个事件
   分支逐个单独留全 body（只有键盘分支挂），再在分支内部逐语句二分（单句全过、
   三句合体挂），最后定位到句间分隔符。绕法：分支体里多句一律换行写。

全量回归（无窗口测试全跑，`tests/main-*.no` 是交互 demo 不计）：**PASS=38 FAIL=5**
—— 阶段34 的 37 个 PASSED 加 `cmp-table`；红的仍是 `kernel` / `t2` / `t3` /
`test-kernel` / `test-l1` 这 5 个早期遗留草稿（小写全局绑定，被现行编译器的命名规则
拒绝），与本阶段无关。`tests/logic/l1-l3.no` 11 项断言全绿。
`src/*.no` 全量 `no vet`：`components.no` 零错误 4 warnings 137 hints
（三项计数与阶段34 基线完全一致），`tests/cmp-table.no` / `tests/main-table.no`
零错误。`dist/main-dv` 按新 `components.no` 重跑，900 帧
`bye frames=900 ops=125 ... pal=0`，连跑两次除窗口句柄外逐字节一致 —— 声明式层
读的是同一份 `cmp-alloc`，没有任何结构变化。

## 验收记录（阶段36：命令式可拆面板）

`tests/cmp-dock.no`（58 项断言，8 组全过）：

```
$ ../bin/no build -cc ./ccwrap.sh -o dist/cmp-dock tests/cmp-dock.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/cmp-dock
=== cmp-dock tests ===
mark=truetruetruetruetruetruetruetruetruetruetruetruetruetruetrue
clamp=truetruetruetruetruetruetrue
layout=truetruetruetruetruetruetruetruetruetruetrue
hit=truetruetruetrue
drag=truetruetruetruetruetruetruetruetruetrue
vert=truetruetruetruetruetruetruetrue
iso=truetrue plain=truetrue
all-ok=true
ALL DOCK TESTS PASSED
```

窗口 demo（`tests/main-dock.no`）：

```
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-dock tests/main-dock.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/main-dock
noui on SDL 3.4.18
window handle: 4380790064
init-done split=12000
bye frames=900 split=12000 sel=-1 clicks=0 moved=0
dock render OK
```

`tests/main-dock.no` 走的是和 `tests/main-table.no` / `main-editor.no` / `main-tree.no`
同一条纯命令式路子：`cmp-dock()` 造容器，`cmp-dock-split(d, 12000, 60000, 1200)`
把它声明成可拆（间隙 = 拖杆命中区），左 `explorer` 12 行标签、右 `detail`
5 个状态标签。主循环 `t == 2` 先试 `cs-dock-down`，抓住就置 `dk-drag` 并跳过
点击路径；`t == 3` 拖着时 `cs-dock-move` 换算光标；`t == 6`（左键抬起）
`cmp-dock-up` 松手。每帧把 `DK-SPLIT-V` 同步到左屏的 `cmp-set-sw` ——
和 `cmp-table-sync` 同一模式：状态在应用手里，组件树只负责摆。

坑三条（详见 `ARCHITECTURE.md §5.30`）：

1. `cmp-dock-split` 把 `minw` / `maxw` 写进 `value` / `value2` 当夹紧界，
   所以 `value` **不能**拿来存当前位置。`cs-dock-move` 最初写的是
   `cmp-set-value(d, nv)`，第一次拖完下界就变成光标换算值，之后
   `clamp(nv, 17600, 28000)` 永远 ≥17600，下界夹紧永久失效。绕法：位置真源
   另开一个随 `cmp-alloc` 逐槽长的池 `DK-SPLIT-V`，和 `TB-OFF` / `ED-OFF`
   同一个路子。`tests/cmp-dock.no` 的 `dg3` / `dg5` 直接钉住这条。
2. `print` 的 `{field}` 只接受**调用之前已绑定**的简单标识符。排查时把
   `print('A l1={l1} ...')` 写在赋值之前，直接编译错
   `unresolved format field l1`（不是运行期空值）。
3. 嵌套在另一个分支体里的 `->` else 臂必须自己包 `{ ... }`，否则报
   `an else arm ('->' on its own line) must live inside an if-group`。
   顺带两条 lint：标识符只能小写字母 + 连字符（`paneA` → `pane-a`），
   `[]str` 这类类型标注会被 hint 成可省略；`NAMES[i]` 读出来是 `?str`，
   要两步解包。断言变量别用 `l3` / `l4` 这种两字符短名 —— 加三行无关探针
   就能让结果翻转，改成 `lay3` / `lay4` 后两次构建两次运行完全一致。

全量回归（无窗口测试全跑，`tests/main-*.no` 是交互 demo 不计）：**PASS=39 FAIL=5**
—— 阶段35 的 38 个 PASSED 加 `cmp-dock`；红的仍是 `kernel` / `t2` / `t3` /
`test-kernel` / `test-l1` 这 5 个早期遗留草稿（小写全局绑定，被现行编译器的命名规则
拒绝），与本阶段无关。`tests/logic/l1-l3.no` 11 项断言全绿。
`src/*.no` 全量 `no vet`：`components.no` 零错误 4 warnings 137 hints
（三项计数与阶段34/35 基线完全一致），`cmp-scene.no` 零错误 0 warnings 160 hints，
`tests/cmp-dock.no` / `tests/main-dock.no` 零错误。
`dist/main-dv` 按新 `components.no` 重跑，900 帧
`bye frames=900 ops=125 ... dock=22000 ...`，连跑两次除窗口句柄外逐字节一致 ——
声明式层读的是同一份 `cmp-alloc`，没有任何结构变化。

## 验收记录（阶段37：命令式命令面板）

`tests/cmp-command.no`（90+ 项断言，12 组全过）：

```
$ ../bin/no build -cc ./ccwrap.sh -o dist/cmp-command tests/cmp-command.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/cmp-command
ctor=truetruetruetrue table=true query=truetruetruetrue
sync=truetruetruetruetruetruetruetruetruetruetruetruetruetruetruetrue
hit=truetruetruetrue cur=true move=truetruetruetruetrue
filter=truetruetruetruetruetruetruetruetruetruetruetruetruetruetrue
empty=truetruetruetruetruetruetrue clamp=truetrue
off=truetruetruetruetruetruetrue resync=truetruetruetruetrue
two=truetruetruetruetruetruetruetrue
ALL=true
```

窗口 demo（`tests/main-command.no`）：

```
$ ../bin/no build -cc ./ccwrap.sh -o dist/main-command tests/main-command.no
$ DYLD_LIBRARY_PATH=/opt/homebrew/opt/sdl3/lib:/opt/homebrew/opt/sdl3_ttf/lib \
  SDL_VIDEODRIVER=dummy SDL_AUDIODRIVER=dummy ./dist/main-command
noui on SDL 3.4.18
window handle: 4322458896
init-done cmds=12
bye frames=900 rows=8 keys=0 clicks=0 runs=0
command render OK
```

面板是**应用调出来的**，不是新节点种类：`cmp-command()` 的根就是 `C-COMMAND`
（内核早就认它是容器，但没有任何专用绘制分支），`cmp-command-sync` 在上面挂
两个直接子 —— `C-INPUT` 查询框 + `L-GROW` 的 `C-SCROLL` 列表 —— 再往滚动体里
两段式重建可见行（先挂全部 `C-FORM` 行壳，再逐行填 `C-LABEL` 文本）。声明式
`dv-command-palette` 的四件事在命令式侧的落点：查询过滤 = `cp-filter`（大小写
不敏感子串，空查询命中全部）；虚拟列表 = `cmp-win-range` +
`CMP-SCROLL-CONTENT` / `CMP-SCROLL-START`；键盘导航 = `cmp-command-move` /
`-run`（游标存 `CP-CUR`）；执行 = 行挂源行号（`CP-ROW-SRC`），点行 / 回车都取
`CP-ACT[源行号]`。模态标记由应用自己 `cmp-flag-set(panel, F-OVERLAY)`，
`components.no` 不写死模态行为。

游标是**命中表下标**而不是源行号 —— 查询一变命中表就变，拿源行号当游标会指错
行。命中表抄一份只增的扁平副本（`CP-SRC` + 每面板基址 `CP-SB`），于是
`cmp-command-move` 不重建视图也能立刻把「游标 -> 源行号」算出来（和
`dv-pal-cur-key` 同一个理由）。代价：`CP-SRC` 只增不减，随每次 sync 变长 ——
和 `DV-PAL-SRC` 一样有界。

坑五条（详见 `ARCHITECTURE.md §5.31`）：

1. **`CHILD-IDX` 是全局扁平数组，一个父的所有直接子必须占一段连续槽位**：
   `cmp-add-child` 只在末尾追加，且只在 `CMP-COUNT[parent] == 0` 时重设
   `CMP-HEAD[parent]`。最初版每轮 sync 都「摘掉滚动体 -> 挂新滚动体」，结果
   新滚动体落在面板既有子链之外，`cmp-children` 从 2 一路涨到 3、4…
   （探针实测 `k1=2 ok=true k2=1 k3=2 ok2=false k4=2`）。绕法：输入框 +
   滚动体**第一次建好就复用**（顺带解决每次重建输入框丢焦点），只重建滚动体
   里的行；而重建行时必须**全摘** —— 全摘后 `COUNT` 归零，下一轮
   `cmp-add-child` 会重设 `HEAD`，新挂的行才是连续的一段。和 `cmp-tree-sync` /
   `cmp-table-sync` 同一个约束。
2. **同一个标识符在一个函数里带两种类型会误编译**（本轮最贵一坑）：
   `cmp-command-sync` 里 `r` 既是 `i64` 循环变量、后面又
   `r []i64 = with-len(2)`，MIR→LLVM 报
   `argument 2 of '@ct_set': parameter 'i64' expects a scalar (LLVM i64) but the
   argument has aggregate type '[]i64' (LLVM %vec)`（`@cmp_detach` 同样报错）；
   但有的构建不报错，而是运行期**静默退出**（exit 0，只打印前几个探针）。
   改成 `rw` 后一切正常。排查「程序跑一半没了」先查这个。
3. **`**` 写在顶层 / 循环外是干净退出**（exit 0，之后无输出），所以第 2 条那种
   误编译的表象是「静默停住」而不是崩溃 —— 两个要一起记。
4. **`ct-get(arr, -1)` 不返回 -1**（越界读是未定义值），别拿负下标当哨兵探针；
   探「是不是面板行」用 `cmp-command-row-src(x) >= 0`。
5. **`cs-hit` 对模态 overlay 点在外面返回 `-2`**（屏障：什么都没命中），命中
   内部 ≥ 0，`-2` 会一路向上传播、不落穿到下面的节点 —— 「点面板外就关面板」
   靠这个，不用自己再算一遍几何。

全量回归（无窗口测试全跑，`tests/main-*.no` 是交互 demo 不计）：**PASS=40 FAIL=5**
—— 阶段36 的 39 个 PASSED 加 `cmp-command`；红的仍是 `kernel` / `t2` / `t3` /
`test-kernel` / `test-l1` 这 5 个早期遗留草稿（小写全局绑定，被现行编译器的命名规则
拒绝），与本阶段无关。`tests/logic/l1-l3.no` 11 项断言全绿（`ALL TESTS PASSED`）。

**一处环境扰动（已排查，与阶段37 无关）**：`tests/dva-editor.no` 在这轮里出现
`Error: signal: trace/BPT trap`（exit 133），陷阱在 `cmp_alloc` 末尾（`bl _str_push`
之后一条 `brk #0x1`）。三条证据把它钉在环境上而不是本阶段代码上：① 把 `components.no`
里整个阶段37 段落（`cmp-alloc` 的 6 行 `CP-*.push` + `12c` 全节，3218 -> 2968 行）
删掉再编译，**照样 3/3 陷阱**；② 同一份源码、同一个编译器，`dva-palette` / `dva-tree` /
`dva-dock` / `dva-table` / `dva-scroll` / `dva-tabs` / `dv` 七个声明式测试全过，只有
`dva-editor` 中；③ 同一次回归里 `dva-editor` 又能 PASS（14:04 那轮就是），而
`md5` 相同的两次构建结果一致 —— 说明它随外部文件漂移，不随本阶段改动。同期有并发
session 正在改写仓库根 `src/std/dom.no`（13:59）、`src/std/bigint.no`（14:00）和
`bin/no`（14:00）。**结论：`dva-editor` 的红是工具链/环境漂移，不是阶段37 引入的回归**；
阶段37 的两个测试（`cmp-command` / `main-command`）在冻结工具链下稳定全绿。
`src/*.no` 全量 `no vet`：`components.no` 零错误 4 warnings 137 hints（三项计数
与阶段34/35/36 基线完全一致，4 条 warning 是阶段34 之前就有的
`nolang-overflow-ineffective`），`tests/cmp-command.no` / `tests/main-command.no`
零错误。至此**命令式侧五个功能对等长期项（DataTable / Dock / 代码编辑器 / 树 /
命令面板）全部补齐**，`components.no` 里不再有「只有 API + 最小状态」的组件。

## 验收记录（阶段38：命令式输入框富文本 / 语法高亮）

立项理由：组件目录里 `C-INPUT` 是**最后一条**「只有 API + 最小状态」的功能对等
长期项 —— 有 `CMP-TEXT` 纯文本 + placeholder + focus，但没有光标、没有定点编辑、
没有语法高亮（阶段 34 的 `ed-lex-*` 只给代码编辑器着色，输入框本身仍是纯文本）。

改动（`src/components.no`）：新池 `INP-CAR`（光标，**字节**下标）/ `INP-SY`
（高亮开关）/ `INP-SGO` / `INP-SGN`（每句柄段基址与段数）随 `cmp-alloc` 逐槽长；
高亮段摊平进**只增**池 `INP-SG` / `INP-SGC`（和 `CP-SRC` 同构，规避「跨 `#`
模块函数内 `vec.push` 会失败」的老坑 —— 词法化只在组件模块内做，渲染层只读）。
新 API：`input-caret` / `-set-caret` / `-move` / `input-insert` / `-backspace` /
`-delete` / `input-syntax` / `-syntax-mode` / `input-lex-build` / `-lex-count` /
`-lex-seg` / `-lex-color`；配色常量 `INP-C-KW` / `INP-C-STR` / `INP-C-COM`。
渲染层（`src/cmp-scene.no`）：`cs-paint-input` 取代 `cs-paint-field`，
`input-syntax-mode(h) != 0` 时走新的 `cs-paint-input-lex`（按段画，光标落进段内
就拆成前后两截，把光标画在中间），否则走原纯文本路径 + 光标。

**不新增节点种类**：`C-INPUT` 仍是叶子，`cs-layout` / `cs-measure` / `cs-hit`
路径一律不动，布局与命中零风险。**向后兼容**：`input-append` 保留旧语义（追加到
末尾并把光标推过去），`input-set` / `input-clear` 同步重置光标，`main-form` /
`dv-app` 行为逐位不变（已实测 exit 0）。

`tests/cmp-input.no`（26 项断言，12 组全过）：构造 / placeholder / 初始光标 /
append 语义 / `set-caret` 上下界夹紧 / 中段 insert / 退格（caret=0 无操作）/
前删 / move 夹紧 / `set` & `clear` 重置光标 / disabled 时写操作全无效 / 词法
（`'a = 1 ; hi'` 段数 == 4、`'a = '`(默认色) / `'1'`(`ED-C-NUM`) / `' '`(默认色) /
`'; hi'`(`INP-C-COM`)、拼接 == 原文、开关切换）/ 渲染（纯文本 3 条 vs 高亮 6 条、
注释色与数字色都真的进了 Scene、光标落在 token 内与末尾两种位置）。

窗口 demo（`tests/main-input.no`）：两个字段同一段样例 `'let x = 42 ; hi'`
（一个开高亮、一个纯文本），点击聚焦 / 失焦，打字 / 退格 / 前删 / ←→ 移光标
（都走 `input-insert` / `input-backspace` / `input-delete` / `input-move`），
`p` 切换高亮、`r` 重置、`q` / ESC 退出；900 帧
`bye frames=900 keys=0 clicks=0 value=let x = 42 ; hi caret=15 lex=1 tokens=5`
+ `input render OK`，`exit 0`。

全量回归（`tests/*.no`，排除 `main-*` / `tmp-*`）：**PASS=46 FAIL=0** —— 阶段37 的
45 项全绿加 `cmp-input`，5 个早期遗留草稿（`kernel` / `t2` / `t3` / `test-kernel` /
`test-l1`）在收尾轮转绿后本阶段不再有红项。`tests/logic` `ALL TESTS PASSED`；
`GOFLAGS=-buildvcs=false make test` 全绿（含 `cmd/no` / `fmt` / `lsp` / `parser` 等）。

坑两条（详见 `ARCHITECTURE.md §5.33`）：① **嵌套分支体里的 `->` 兜底臂必须再包
一层裸 `{ ... }`** —— 否则 `no build` 可能不报错却让**整个模块静默不导出**，症状是
用户文件满屏 `<name> is not defined`（`components` / `cmp-scene` 各报上百条），
只有 `no fmt -d src/<file>.no` 能看到真正的 parse error；② 光标统一用**字节**下标
（和 `slice-bytes` / `cs-text-w` 一致），别混字符下标；`ct-get` 越界返回 0 不是 -1，
`input-set-caret` 自己夹紧。

## 验收记录（阶段50：命令式图表 chart / 绘图 plot）

立项理由：`src/components-catalog.md` 第 65 / 66 行给 `C-CHART` 承诺「series,
axes」、给 `C-PLOT` 承诺「points, scale」，但命令式侧两者都只有一个构造函数——
序列数 / 点数 / 序列名 / 值轴上限 / 数值 / 量程 / 点坐标全都没有 API，渲染还落在
`cs-paint-leaf` 的通用 `rect + text` 兜底里。阶段50 补。

组件层（`src/components.no`）：新增 `ch-*` / `pl-*` 段。chart 用**每句柄定步长的
数据池**——`CH-VAL`（步长 `CH-STRIDE = CH-SERIES-MAX × CH-PTS-MAX = 3 × 8`）、
`CH-NAME`（步长 `CH-SERIES-MAX`）、`CH-SN` / `CH-PN`（各一格），`ch-ensure(h)`
按需补格；plot 用 `PL-X` / `PL-Y`（每句柄 `PL-PTS-MAX = 16` 格）+ `PL-CN` /
`PL-SC`，`pl-ensure(h)` 补格。公开 API：`ch-series` / `ch-set-series`（夹 0..3）/
`ch-points` / `ch-set-points`（夹 0..8）/ `ch-name` / `ch-set-name` /
`ch-max` / `ch-set-max`（`CMP-VALUE2`；构造给的是 0，所以 `ch-max` 把 `<= 0`
映射成默认 100，否则所有值都会被夹到 1）/ `ch-value` / `ch-set-value`（夹 0..max）/
`ch-total` / `ch-peak`；`pl-count` / `pl-set-count`（夹 0..16）/ `pl-scale` /
`pl-set-scale`（≥1）/ `pl-x` / `pl-y` / `pl-set-x` / `pl-set-y`（夹 ±scale）/
`pl-min-x` / `pl-max-x` / `pl-min-y` / `pl-max-y`。所有写操作先查 `F-DISABLED`
（disabled 一律空操作），再 `ch-ensure` / `pl-ensure`。

渲染层（`src/cmp-scene.no`）：`cs-paint-chart`（字段底 `CS-TH-FIELD` + 左轴 /
下轴 `CS-TH-MUTED` + 值轴上限文案 + 分组柱（序列序映射 `CS-TH-ACCENT` /
`CS-TH-OK` / `CS-TH-DANGER`）+ x 轴刻度 + 右对齐图例）与 `cs-paint-plot`
（字段底 + 过原点两轴 + 上 `'+scale'` / 下 `'-scale'` 文案 + 方块数据点 +
相邻点 L 形连线）；`cs-measure` 的兜底分支给两者加 intrinsic（宽 = 左右内边距 +
点数 × 点槽宽，夹到 `CS-MIN-LEAF-W`；chart 高 = 上下内边距 + 标题行（有标题时）+
绘图区 + x 轴标签行，plot 高 = 上下内边距 + 标题行 + 绘图区——同 `C-HIGHLIGHTER` /
`C-DIFF` 的理由：那里才有句柄 `h`）；`cs-paint-leaf` 加两行路由。**不新增节点
种类**：两者都仍是叶子。**没有线 / 圆图元**，所以数据点画成方块、连线用细矩形拼
（先水平后垂直的 L 形），`cs-neg-str` 是组件模块不能 import 渲染层，抄的一份最小
负数文案实现。

`tests/cmp-chart.no`（89 项断言全绿）：chart 默认 6 项 / 写入 + 夹紧 18 项 /
越界拒绝 3 项 / disabled 5 项 / plot 默认 6 项 / 写入 + 夹紧 14 项 / 越界 + disabled
5 项 / 测算 6 项 / 渲染 chart 13 项 / 渲染 plot 13 项。

窗口 demo（`tests/main-chart.no`）：`cmp-chart()`（标题 `weekly sales`、3 序列 ×
6 点、序列名 `online` / `store` / `partner`）+ `cmp-plot()`（标题 `error trend`、
5 点、量程 100）；点击图表循环值轴上限（50→100→200），点击绘图循环点数
（3→5→8），键盘 `c` 循环序列数、`r` 重填数据、`-` / `+` 调量程、`q` / ESC 退出；
900 帧 `bye frames=900 keys=0 clicks=0 series=3 points=6 max=100 peak=99 plot-n=5
scale=100` + `chart render OK`、exit 0。

坑四条：① **新建句柄上第一次写会静默 no-op**——`ch-set-*` / `pl-set-*` 只
`ct-set` 到池里，而池是 `ch-ensure` / `pl-ensure` 按需长的，新句柄的池还是空的，
写进去读回来仍是 0（探针里 `pl-set-count(P, 5)` 后 `pl-count` 还是 0，第二次写才
生效）。已在每个 setter 里先 `ch-ensure(h)` / `pl-ensure(h)`；② **`ch-max` 默认 1
的陷阱**——`CMP-VALUE2` 构造给的是 0，而 `ch-set-value` 要按 `ch-max` 夹紧，
若不把 0 映射成默认 100，所有值都被夹到 1；③ **`cs-layout` 不拉伸叶子高度**——
挂进根以后叶子拿的是 intrinsic 高（chart 39200、plot 36800），不是根内容高
47600，断言里别按内容高算；④ **顶层块里的变量名是全程序共享的**——
`tests/main-table.no` 在顶层 `!!` 里写 `nm = NAMES[i]`（`NAMES` 是 `[]str`，所以
那个 `nm` 是 `?str`），`src/cmp-scene.no` 里同名的局部 `nm` 就被 vet 判成 `?str`，
`nm.len()` 报 `nolang-option`（换名 `leg` 即消）。顶层 `!!` / guard 里赋的值都是
模块级变量，取名字要避开这种全局占用。

## 验收记录（阶段51：命令式下拉菜单 native menu）

立项理由：`src/components-catalog.md` 第 57 行写着 `C-NATIVE-MENU` 的能力是
「items」，但命令式侧只有一个 `cmp-native-menu()` 构造函数——项数 / 项文案 /
选中项 / 禁用项全都没有 API，渲染还落在 `cs-paint-leaf` 的通用 `rect + text`
兜底里。阶段51 补。

组件层（`src/components.no`）：新增 `nm-*` 段。**「原生」在这里是自绘的**——
框架里没有平台菜单图元，菜单按钮 / 弹层都用 rect + text 画（同 `C-CHART` /
`C-PLOT` 的做法）。槽位沿用 `CMP-TEXT` = 按钮文案、`CMP-VALUE` = 项数、
`CMP-VALUE2` = 选中项 + 1（`0` = 未选）、`CMP-COLOR` = 强调色；展开态走
`F-OPEN`。数据池 `NM-LABEL`（项文案）/ `NM-SEL`（项禁用标记）按句柄 ×
`NM-MAX = 8` 定步长，`NM-CN`（项数）每句柄一格，`nm-ensure(h)` 按需补格。
公开 API：`nm-count` / `nm-set-count`（夹 0..8，同步写 `CMP-VALUE`，缩小时把
越界的选中项清成未选）/ `nm-label` / `nm-set-label` / `nm-index` /
`nm-set-index`（夹 −1..count−1；空菜单选不中）/ `nm-item-off` /
`nm-set-item-off` / `nm-open` / `nm-close` / `nm-toggle`。所有写操作先查
`F-DISABLED`（disabled 一律空操作），再 `nm-ensure`。

渲染层（`src/cmp-scene.no`）：`cs-measure` 兜底分支加 `C-NATIVE-MENU`——宽 =
`2*CS-PAD + max(按钮文案宽, 各项文案宽) + 2400`（箭头槽），夹到
`CS-MIN-LEAF-W`；高 = `CS-BTN-H`，展开时再加 `CS-GAP + count*CS-LINE-H`。
`cs-paint-menu` 画字段底按钮（`CS-TH-FIELD`）+ 聚焦时四边 `CS-TH-ACCENT` 描边 +
左对齐文案 + 右端 `'v'` / `'^'` 箭头（`CS-TH-MUTED`），展开时下方画弹层面板
（项高 `CS-LINE-H`，选中项铺 `CS-TH-ACCENT`、禁用项铺 `CS-TH-TRACK` 且文案
`CS-TH-MUTED`）；`cs-paint-leaf` 加一行路由。命中测试 `cs-menu-hit(h,px,py)`
返回弹层命中项，未展开 / 越界 / 落在禁用项都返回 −1（组件模块拿不到 `cs-rect`，
所以命中测试放渲染层，同 `cs-dock-*` 的分工）。**不新增节点种类**：它仍是叶子，
不走 `cs-layout` 的子节点特殊分支。

`tests/cmp-menu.no`（69 项断言全绿）：默认 8 项 / 写入 + 夹紧 14 项 / disabled
5 项 / 选中语义 + 开关 9 项 / 单项禁用 4 项 / 测算 6 项 / 渲染收起 3 项 /
渲染展开 9 项 / 命中 10 项。

窗口 demo（`tests/main-menu.no`）：`cmp-native-menu()` × 2（`file`：4 项
`new` / `open` / `save` / `exit`，第 4 项禁用；`view`：3 项 `zoom in` /
`zoom out` / `reset`）；点击按钮开 / 关、点击弹层项选中并收起、点击别处收起，
键盘 `m` / `o` 开关两个菜单、`n` / `p` 选中下 / 上一项、`d` 切换当前项禁用、
`x` 项数 2..6 循环（同时重写项文案）、`q` / ESC 退出；900 帧
`bye frames=900 keys=0 clicks=0 m1=n4 sel-1 label= m2=n3` + `menu render OK`、
exit 0。

坑三条：① **`ct-get` 返回的是 `i64` 不是 `?i64`**——我最初给 `nm-count` /
`nm-raw-sel` / `nm-item-off` 套了 `x = ct-get(...): { ok -> it ; -> 0 }`，结果
match 永远走 `-> 0` 兜底臂，`nm-count` 恒返回 0（`ct-get` 自己已经把越界映射成 0
了，见 `ct-get` 定义）。改成直接 `v = ct-get(...)` 即消；② **`->` 链不互斥**——
`nm-toggle` 一开始写成 `(cmp-has(h, F-OPEN)) -> { nm-close(h) }` 紧跟
`(!cmp-has(h, F-OPEN)) -> { nm-open(h) }`，第一条把 `F-OPEN` 清掉后第二条的
条件跟着变真，两次 toggle 之后还是开着的。先把状态取到局部 `was` 再分支；
③ **`cs-emit-text-left` 的 y 是顶但会按行高垂直居中**——`ty = y + (ht -
CS-LINE-H)/2`，所以按钮文案（`ht = CS-BTN-H = 4000`）落在 `y + 800`，不是
`y`；断言按 `y` 找会一个都找不到（项行 `ht = CS-LINE-H`，居中后正好等于 `y`，
所以项文案的断言是对的）。

## 验收记录（阶段52：命令式窗口选项 window ext）

立项理由：`src/components-catalog.md` 第 84 行写着 `C-WINDOW-EXT` 的能力是
「window options」，是命令式侧最后一个只有构造函数的叶子。阶段 43–51 把通用兜底
里的叶子 kind 一个一个补完，这是最后一个；也是唯一**真的改窗口本身**的一个
（前面那些「原生」都是自绘的）。阶段52 补。

组件层（`src/components.no`）：新增 `we-*` 段。槽位 `CMP-TEXT` = 标题、
`CMP-VALUE` = flags（`WE-F-RES = 1` 可缩放 / `WE-F-FS = 2` 全屏 /
`WE-F-TOP = 4` 置顶 / `WE-F-BRD = 8` 边框）、`CMP-VALUE2` = 总开关（`1` = 接管
真窗口，`0` = 只存状态不动窗口）、`CMP-COLOR` = 强调色。数据池 `WE-TITLE` /
`WE-FLAGS` / `WE-OP` 每句柄一格、`WE-MIN` / `WE-MAX` / `WE-SIZE` 每句柄两格，
`we-ensure(h)` 按需补格（新格默认 flags = `WE-F-RES | WE-F-BRD`、不透明度 100、
其余 0）。公开 API：`we-title` / `we-set-title`（同步 `TEXT`）/ `we-flags` /
`we-set-flags`（同步 `VALUE`）/ `we-resizable` / `we-set-resizable` /
`we-fullscreen` / `we-set-fullscreen` / `we-always-on-top` /
`we-set-always-on-top` / `we-bordered` / `we-set-bordered` / `we-opacity` /
`we-set-opacity`（夹 0..100）/ `we-min-x` / `we-min-y` / `we-set-min-size` /
`we-max-x` / `we-max-y` / `we-set-max-size` / `we-w` / `we-h` /
`we-set-size`（夹 ≥0，`0` = 不覆盖窗口尺寸）/ `we-on` / `we-set-on`。所有写操作
先查 `F-DISABLED`。另加三个位运算 helper `ct-or` / `ct-and` / `ct-not`
（`ct-not` 用 `ct-sub(-1, a)` 实现按位取反）。

**层依赖是这个阶段的真难点**：`components.no` 不能 `import app.no`——
`app.no` import `cmp-scene`，`cmp-scene` 又 import `components`，再让
`components` import `app.no` 就成环了。所以组件层只留纯状态，把推窗口那一步
整个放到 `app.no`：12 个 `#{c}` FFI（`noui_window_set_title` / `set_resizable` /
`set_min_size` / `set_max_size` / `set_fullscreen` / `set_always_on_top` /
`set_bordered` / `set_opacity` / `set_size` / `get_size` / `get_flags` /
`get_title`）+ `app-window-apply(h)`（`h < 0` / 非 `C-WINDOW-EXT` /
`we-on(h) == 0` 三种情况静默跳过）+ `app-window-apply-all()`（遍历
`cmp-count()` 个句柄，挑 `C-WINDOW-EXT` 逐个 apply）+ 读回
`app-window-title()` / `app-window-size()`（`get_size` 返回 `(w << 32) | h`
打包值，拆开）/ `app-window-flags()`，另给 `APP-WF-FULLSCREEN` /
`APP-WF-BORDERLESS` / `APP-WF-RESIZABLE` / `APP-WF-ALWAYS-ON-TOP` 四个 SDL
标志位常量。每帧 `app-frame()` 开头调一次 `app-window-apply-all()`。shim 侧
（`src/shim/shim.h` / `shim.c`）新增这 12 个函数，全部 `if (g_window ...)`
保护；SDL3 删了 `SDL_TRUE` / `SDL_FALSE`，一律写 `true` / `false`。

渲染层（`src/cmp-scene.no`）：`cs-measure` 加 `C-WINDOW-EXT` 分支——宽 =
`2*ch-pad() + 16000` = 18400，高 = `2*ch-pad() + ch-title-h() +
WE-ROWS*CS-LINE-H` = 2400 + 2400 + 19200 = 24000。`cs-paint-window-ext` 画
字段底 + 标题（`ch-pad()` 处，`FG`）+ 标题下 `TRACK` 分隔线 + 8 行状态
（`WE-ROWS = 8`：on / title / resizable / fullscreen / always on top /
bordered / opacity / size），标签列宽 12000 用 `MUTED` 左对齐、数值列宽 2400
用 `FG` 右对齐（`cs-emit-text-align(..., A-RIGHT)`），`size` 行在宽或高为 0
时显示 `auto`；聚焦时四边 `CS-TH-ACCENT` 描边。`cs-paint-leaf` 加一行路由。
**不新增节点种类**。

`tests/cmp-window-ext.no`（90 项断言全绿）：默认 17 项 / 写入 + 夹紧 32 项 /
disabled 7 项 / 测算 8 项 / 渲染 26 项。

窗口 demo（`tests/main-window-ext.no`）：`cmp-window-ext()`（标题
`noui window options`、尺寸 720×520、最小 320×240、最大 1600×1200）；键盘
`t` 换标题、`r` 可缩放、`f` 全屏、`a` 置顶、`b` 边框、`o` 不透明度
100→75→50→25、`=` / `-` 窗口尺寸（夹在最小 / 最大内）、`m` 总开关、
`q` / ESC 退出；三行状态分别显示**真窗口读回**（标题 / 尺寸 / 四个 flag 位）
与**面板状态**；900 帧 `bye frames=900 keys=0 applied=900 live=final check
800x600 res=true` + `win-ext render OK` + `win-ext live OK`、exit 0。收尾在
`app-shutdown()` 之前把面板设成 `final check` / 800×600 / 不可缩放 / 不透明度
75，apply 后读回真窗口，断言标题、宽、高、可缩放位全部一致。

坑三条：① **`we-title` 是 `[]str`，不能用 `ct-get`**——`ct-get` 是 `[]i64`
专用的，`v = ct-get(WE-TITLE, h)` 直接报 `cannot assign i64 value to str
variable 'v'`；`[]str` 要用 `ed-arr-get-s` / `ed-arr-set-s`；② **位运算 helper
原本不存在**——`ct-or` / `ct-and` / `ct-not` 都得新加，「清掉某一位」要写
`ct-and(f, ct-not(bit))`（不能写 `f & ~bit` 之外的东西，`~` 也不可用）；
③ **`ch-title-h()` 是 2400 不是 3200**（`ch-plot-h()` 才是 32000）——我按
3200 算了 intrinsic 高（24800），渲染断言整段漂移 800，面板实际是 24000 高。
另外 `cs-text-w` 是 `len * CS-CHAR-W`，`'640x480'` 是 **7** 个字（不是 6），
右对齐落点 12800 而不是 13600。

## 验收记录（阶段53：命令式面包屑 breadcrumb）

立项理由：`src/components-catalog.md` 第 30 行写着 `C-BREADCRUMB` 的能力是
「items, separator」，但命令式侧只有一个 `cmp-breadcrumb()` 构造函数——条目和
分隔符都没有 API，渲染还落在 `cs-paint-leaf` 的通用 `rect + text` 兜底里。
阶段53 补。选型上它是阶段 46 `C-INDEX-PATH` 的孪生（同样的「条目池 + 每句柄基址」
扁平只增结构），照抄结构、换配色语义即可。

组件层（`src/components.no`）：新增 `bc-*` 段。数据池 `BC-ITEM`（`[]str`，扁平
只增）+ `BC-SBASE` / `BC-N` / `BC-SEP` 每句柄一格，全部随 `cmp-alloc` 一起长
（`BC-SEP` 新格直接填默认 `' / '`，省掉「空串 = 未设置」的二义）。公开 API：
`bc-count` / `bc-item`（越界返回空串）/ `bc-add-item`（空池时记一次基址）/
`bc-clear`（基址与计数归零，扁平池本身只增不复用）/ `bc-sep` / `bc-set-sep` /
`bc-last`（末项下标，空 = −1）/ `bc-join`（整条路径文案）。所有写操作先查
`F-DISABLED`。**不新增节点种类**。

渲染层（`src/cmp-scene.no`）：`cs-measure` 加 `C-BREADCRUMB` 分支——宽 =
`2*CS-PAD + Σ条目宽 + (n-1)*分隔符宽`，下限 `CS-MIN-LEAF-W`；高 = `CS-BTN-H`。
`cs-paint-breadcrumb` 从 `x + CS-PAD` 起逐段画，垂直居中（`y + (ht - CS-LINE-H)/2`），
**配色分两档**：除最后一项外的条目画 `CS-TH-MUTED`（可回退的祖先），最后一项画
`CS-TH-FG`（当前页），段间分隔符画 `CS-TH-TRACK`。`cs-paint-leaf` 加一行路由。

`tests/cmp-breadcrumb.no`（60 项断言全绿）：默认 7 项 / 条目池 16 项 / 多句柄隔离
9 项 / 分隔符 4 项 / disabled 3 项 / 测算 10 项 / 渲染 11 项。

窗口 demo（`tests/main-breadcrumb.no`）：`cmp-breadcrumb()` 默认 `home / docs /
noui` 三段；键盘 `a` 从六个候选轮取追加、`c` 清空、`b` 重建默认三段、`s` 换
分隔符（`' / '` → `' :: '` → `' > '`）、`d` 切换 `F-DISABLED`、`q` / ESC 退出；
收尾重建已知三段，按 `cs-rect(bc)` 反推基址逐段核对文本坐标与配色，
`bye frames=900 keys=0 clicks=0 path=home / docs / noui w=53600` +
`breadcrumb render OK` + `scene OK`、exit 0。

坑两条：① **`->` 链不是互斥的** —— `bc-last` 一开始写成「先 `i = count - 1`，
再 `(i <= 0) -> { i = -1 }`」，第一条分支把 `i` 改成 0 之后第二条立刻又命中，
末项下标恒为 −1（`count == 3` 时也返回 −1）；必须先把 `n = bc-count(h)` 存进
局部，再从 −1 起只让一条分支写。② **`[]str` 不能走 `ct-get` / `ct-set`** ——
`BC-ITEM` / `BC-SEP` 的读写都得用 `ed-arr-get-s` / `ed-arr-set-s`，否则报
`cannot assign i64 value to str variable`。

## 验收记录（阶段54：命令式骨架屏 skeleton）

立项理由：`src/components-catalog.md` 第 51 行写着 `C-SKELETON` 的能力是「lines,
animated」，但命令式侧只有一个 `cmp-skeleton()` 构造函数——行数 / 行距 / 扫光相位
全都没有 API，而且渲染层连 `cs-measure` 分支都没有。`skeleton` 是叶子（不在
`cs-is-container` 白名单里），`cs-measure` 里没有它的分支时 `w` / `ht` 是函数局部、
初值 0，落进 `cs-paint-leaf` 后画出一个 0×0 的 TRACK 矩形，等于**完全不显示**。
阶段 43–53 把通用兜底里的叶子 kind 一个一个补完，阶段 54 是最后一批里的第二个。

组件层（`src/components.no`）：新增 `sk-*` 段。槽位 `CMP-VALUE` = 扫光相位
0..100（0 = 不扫）、`CMP-VALUE2` = 占位条行数（夹 0..8）、`CMP-VALUE3` = 行距
（下限 800，与场景的 `CS-GAP` 同源，这里直接抄字面量 800）。公开 API：
`sk-lines` / `sk-set-lines` / `sk-gap` / `sk-set-gap` / `sk-phase` /
`sk-set-phase`，所有写操作先查 `F-DISABLED`。读取用 `CMP-VALUE2[h]: { ok -> it
-> 0 }` 的 option 写法（下标越界时回落默认值），不用 `ct-get`。

渲染层（`src/cmp-scene.no`）：`cs-measure` 新增 `C-SKELETON` 分支——宽 =
`2*CS-PAD + 12000` = 14400（下限 `CS-MIN-LEAF-W`），高 = `2*CS-PAD +
N*CS-LINE-H + (N-1)*gap`，下限 `CS-BTN-H`（所以 0 行时是 4000 而不是 2400）。
`cs-paint-skeleton` 按真实矩形画：整块 `TRACK` 底 → 内边距 `CS-PAD` 处起 N 条
`MUTED` 占位条（宽 = 矩形宽 − 2×`CS-PAD`，行高 `CS-LINE-H`，行距 `gap`）→
相位 > 0 时每条上叠一条 `FG` 高光带，带宽 = 轨道宽 / 3，位置 =
`轨道左缘 + 相位 * (轨道宽 − 带宽) / 100`（相位 100 时正好贴右缘）。`cs-paint-leaf`
加一行路由。**不新增节点种类**。

`tests/cmp-skeleton.no`（43 项断言全绿）：默认 5 项 / 写入 + 夹紧 8 项 /
disabled 3 项 / 测算 12 项 / 渲染 15 项。

窗口 demo（`tests/main-skeleton.no`）：`cmp-skeleton()` 默认 3 行 / 行距 800 /
相位 0；键盘 `l` / `L` 行数 ∓/±（夹 0..8）、`g` 行距 800→1600→2400 循环、
`p` 相位 +10（到 100 回绕）、`a` 自动推进开关（每帧 +2）、`d` 切换
`F-DISABLED`、`q` / ESC 退出；900 帧 `bye frames=900 keys=0 clicks=0 lines=4
gap=800 phase=50 w=53600 h=14400` + `skeleton render OK` + `scene OK`、exit 0。
收尾固定 4 行 / 行距 800 / 相位 50 并关掉自动推进，按 `cs-rect(sk)` 反推轨道宽
与扫光带落点逐条核对。

坑三条：① **改完属性必须重新 `cs-layout`** —— `cs-paint` 读的是布局阶段算好的
`cs-rect`，`sk-set-lines(sk, 0)` 之后直接 `cs-paint` 还是旧几何，测试里「行数 0
只剩底色」那条断言一开始就是因此挂的；② **叶子横向会被拉到父内容宽，只有高度
是 intrinsic** —— 测算值 14400，实际画出来 18400（父内容宽），渲染断言整段按
14400 写，全部漂移， dump `cs-rect` 才看出来；③ **`cs-mul` / `cs-div` 别换成裸
算术** —— 相位落点用 `50 * ((bw - band) / 100)` 这类整数除法会截断，一律走
`cs-mul` / `cs-div`，断言里也写成同样的表达式而不是硬编码截断后的数。

## 验收记录（阶段58：命令式折叠面板 collapsible）

立项理由：`src/components-catalog.md` 第 70 行写着 `C-COLLAPSIBLE` 的能力是
「open, title」，但命令式侧只有一个 `cmp-collapsible(title)` 构造函数——展开态 /
标题 / 正文行全都没有 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时
走通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 54 的 skeleton / 阶段 55 的
description-list / 阶段 56 的 accordion / 阶段 57 的 carousel）。目录把
`group_box` 标成「title, children」而 collapsible 只标「open, title」，正文是
**数据**不是视觉子节点，阶段58 补。

组件层（`src/components.no`）：新增 `cl-*` 段。扁平池 `CL-LINE []str`（正文行）
+ 每句柄 `CL-SBASE []i64` / `CL-N []i64`（随 `cmp-alloc` 长）；标题走既有
`CMP-TEXT`；展开态复用既有 `F-OPEN` 位（声明式 `dv-on-open` 已经这么编码）。
公开 `cl-pad` / `cl-head-h` / `cl-glyph-w` / `cl-gap` / `cl-title` /
`cl-set-title` / `cl-open` / `cl-set-open` / `cl-expand` / `cl-collapse` /
`cl-toggle` / `cl-count` / `cl-body-line` / `cl-add-body` / `cl-set-body-line` /
`cl-clear`。写操作先查 `F-DISABLED`；越界下标一律空操作。几何常量与
`cmp-scene.no` 同源（抄字面量）：`cl-pad()=1200`、`cl-head-h()=4000`、
`cl-glyph-w()=800`、`cl-gap()=800`。

渲染层（`src/cmp-scene.no`）：① **把 `C-COLLAPSIBLE` 从 `cs-is-container`
白名单里拿掉**；② `cs-measure` 新增分支：宽 = `2*CS-PAD + max(展开符 800 +
间隙 800 + 标题, 最长正文行)`（下限 `CS-MIN-LEAF-W`），高 = `2*CS-PAD + 头高
4000`（收起即 6400），展开再加 `N*CS-LINE-H`；③ `cs-paint-collapsible` 画
FIELD 底 + 头部「展开符（展开 `v` / 收起 `>`，均 ACCENT）+ 标题（FG）」+
展开时在头下画 `CS-SEP-H` 的 TRACK 分隔线 + N 行正文（MUTED）；④
`cs-paint-leaf` 一行路由。`cmp-set-sw/sh` 覆盖不受影响。

验收：`tests/cmp-collapsible.no` 65 项断言全绿（默认 / 标题读写 / 展开态读写 /
正文池 / 多句柄隔离 / disabled / 测算 / 渲染）；`tests/main-collapsible.no`
窗口 demo 900 帧 `bye frames=900 keys=0 clicks=0 lines=2 open=0 w=53600 h=6400`
+ `collapsible render OK` + `scene OK`（`e` 展开 / `c` 收起 / `t` 切换 /
`a` 加正文行 / `r` 重建 / `d` 切换 disabled，收尾重建已知两行并按 `cs-rect`
反推坐标逐项核对）。

坑三条：① **`cmp-has` 返回 bool 不能赋给 i64** —— `cl-open` 一开始写
`v = cmp-has(h, F-OPEN)`，直接报 `cannot assign bool value to i64 variable 'v'`；
改成 `v = 0` 后 `(cmp-has(h, F-OPEN)) -> { v = 1 }`。② **`->` 链不是互斥的**
—— `cl-toggle` 一开始写 `(cl-open(h) != 0) -> { cl-collapse(h) }
(cl-open(h) == 0) -> { cl-expand(h) }`，收起后第二支会重新求值并再展开一次，
`t12` 挂；改成先 `v = cl-open(h)` 快照再判 `v` 才对。③ **`cs-paint` 不清场景**
（同阶段 57）—— 翻状态重画前必须先 `cs_clear()`，否则第二次断言命中第一次的
旧指令。

回归（2026-11-23 实测）：非 main 66 个文件 → 65 通过 / 1 失败
（`tests/dva-editor.no` rc=133，既有）；main 30/30；`tests/logic` ALL TESTS
PASSED；`no vet` 17 错全在未触碰文件；`make test` 仅既有
`TestS1RawCondFixturesAreExercised`；`dist/` 仅四个 shim 产物。


## 验收记录（阶段59：命令式标题容器 group-box）

立项理由：`src/components-catalog.md` 第 69 行写着 `C-GROUP-BOX` 的能力是
「title, children」，但命令式侧只有一个 `cmp-group-box(title)` 构造函数——
标题读写没有 API；而且它虽有 `children` 却走通用容器分支，标题被当成整块
矩形里的居中文字。阶段 58 把 `collapsible` 从 `cs-is-container` 白名单里
拿掉时明确了判据：目录标「open, title」的是数据池（不是视觉子节点），标
「title, children」的才是真容器。`group_box` 属于后者，所以**白名单保留**，
只补标题行与内容区的排版。

组件层（`src/components.no`）：新增 `gb-*` 段。标题走既有 `CMP-TEXT`，
公开 `gb-title` / `gb-set-title`（写先查 `F-DISABLED`）+ `gb-title-h()`
（标题行高 4000，与 `CS-BTN-H` 同高）。**不新增数据池**——标题是文本不是
行池，子节点是视觉节点。几何常量与 `cmp-scene.no` 同源（组件模块不能
import 渲染层，抄字面量）：`CS-PAD=1200`、`CS-GAP=800`、`CS-CHAR-W=800`、
`CS-SEP-H=100`、`CS-BTN-H=4000`。

渲染层（`src/cmp-scene.no`）：先抽三个辅助函数复用通用容器逻辑——
`cs-measure-flow`（内容区尺寸，横向宽求和 / 高取最大、纵向宽取最大 /
高求和）、`cs-layout-flow`（把子节点排进给定矩形，含 `cs-grow` 分剩余
空间与 `cs-aend` / `cs-acenter` 交叉轴对齐）、`cs-layout-overlay`（锚定
浮层）——通用容器分支改为调用它们，避免 120 行重复。然后：①
`cs-measure` 新增 group-box 分支（宽 = `2*CS-PAD + max(标题宽, 内容区宽)`，
下限 `CS-MIN-LEAF-W`；高 = `2*CS-PAD + 标题行 4000`，有子节点再加
`间隙 800 + 内容区高`，下限 `CS-BTN-H`）；② `cs-layout` 把「内容区」当
矩形重排一次（后跑的赢，同 scroll 的套路）；③ `cs-paint` 的容器守卫放开到
「没子节点也画面板」，并叠标题（FG）+ TRACK 分隔线——修掉了「无子节点的
group-box 掉进 `cs-paint-leaf` 兜底，画成整块矩形 + 居中文本」的真实缺陷。

验收：`tests/cmp-group-box.no` 38 项断言全绿（默认 / 标题读写 / 子节点是
视觉节点 / disabled / 测算 / 渲染）；`tests/main-group-box.no` 窗口 demo
900 帧 `bye frames=900 keys=0 clicks=0 kids=3 w=53600 h=16000` +
`group-box render OK` + `scene OK`（`t` 换标题 / `a` 加子节点 / `r` 重建 /
`h` 横纵向切换 / `d` 切换 disabled，收尾先钉横向核对子节点同行与 gap，
再重建默认按 `cs-rect(gb)` 反推标题 / 分隔线 / 子节点坐标逐项核对）。

坑三条：① **`{}` 块里有 wildcard 兜底臂就是 elif 链（先命中先赢）** ——
`cs-measure` 的大块末臂是 `-> { cs-leaf-size(...) }`，所以
`((cont == 1) && (n > 0))` 通用容器分支会先命中 group-box，新加的
group-box 分支排在它后面**永远不执行**（实测：把 `gb-title-h()` 改成
`12345` 测算值不变，分支里加 `print` 也无输出）。修法是把 group-box 分支
移到通用容器分支**之前**。② **`print` 插值里不能调函数** ——
`unresolved format field cs-child-count(GB)`，要先赋给临时变量再插值。
③ **`CHILD-IDX` 是全局扁平数组，父的子链必须连续** —— 往「已经挂到
root 的 GB」后面直接 `cmp-add-child` 追加子节点，会让 `cmp-child(GB, i)`
读到 root 的那个槽（GB 自己），`cs-measure` 无限递归 → `EXC_BAD_ACCESS`
（lldb 回溯：`cs_measure` ↔ `cs_measure_flow` 交替 20+ 层）。demo 的
`a` / `r` 必须先 `cmp-detach` 清空再重挂；`cmp-detach` 会左移压实并修正
落在被删槽之后的 head。

回归（2026-11-23 实测）：非 main 67 个文件 → 67 通过 / 0 失败
（`tests/dva-editor.no` 本轮也过了）；main 31 → 29 通过 / 2 失败
（`tests/main-app.no` / `tests/main-layered.no`：打印 `bye` 后进程不退出，
`_noui-quit()` 既有行为——只有这两个 demo 用它；已 `git stash` 回退
`src/components.no` / `src/cmp-scene.no` 复现，确认与阶段 59 无关）；
`tests/logic` ALL TESTS PASSED；`no vet src/` 11 错全在未触碰文件
（`pm-lo` / `pm-up` / `pushmod-up` / `pushmod`），`src/components.no` +
`src/cmp-scene.no` 0 错（6 条既有 overflow-ineffective warning），
两个新测试 0 错；`make test` 仅既有
`TestS1RawCondFixturesAreExercised`；`dist/` 仅四个 shim 产物。


## 验收记录（阶段66：命令式可搜索列表 searchable-list）

命令式部分（`src/components.no`）：条目标签走扁平池 `SL-ITEM []str`
（只增，每次 `sl-add` push 一条）+ 每句柄基址 `SL-SBASE []i64` / 条数
`SL-N []i64`；过滤结果另开一张扁平池 `SL-MATCH []i64`（**存的是条目下标，
不是标签本身**）+ 每句柄 `SL-MBASE` / `SL-MN`；高亮 `SL-CUR []i64`
（-1 = 没有）。这六个 per-handle 池都必须在 `cmp-alloc` 里 `.push(0)`
（`SL-CUR` 推 -1），否则「第 2 个及以后的组件槽写不进、读回 0」
（见 §5.55）。查询串直接复用 `CMP-TEXT[h]`（同 combobox / history），
匹配规则 `lab.to-lower().contains(q.to-lower())`。公开 `sl-pad=1200` /
`sl-gap=800` / `sl-min-w=6400` + `sl-count` / `sl-item` / `sl-add`
（返回条目下标）/ `sl-set-item` / `sl-clear` / `sl-query` /
`sl-set-query` / `sl-refresh` / `sl-match-count` / `sl-match` /
`sl-highlight` / `sl-selected` / `sl-select` / `sl-select-next` /
`sl-select-prev`，写操作先查 `F-DISABLED`。

渲染部分（`src/cmp-scene.no`）：把它从 `cs-is-container` 白名单里拿掉，
`cs-measure` 新增分支——宽 = `2*CS-PAD + max(查询串宽, 最长匹配标签)`，
下限 `CS-MIN-LEAF-W`(6400)；高 = `2*CS-PAD + CS-LINE-H + (有匹配 ?
CS-SEP-H + N*CS-LINE_H : 0)`（**空查询也要画查询行**，所以空列表的高度是
`2*CS-PAD + CS-LINE-H` = 4800，不是 `CS-BTN_H` 4000）；
`cs-paint-searchable-list` 画 FIELD 底 + 查询行 FG + TRACK 分隔线 +
N 行标签 FG，**高亮行先铺一条 `(x, ry, w, CS-LINE-H)` 的 TRACK 整行底**
再画标签；`cs-paint-leaf` 加一行路由。默认四条（alpha / BETA /
gamma longer / delta，查询 'a'）实测：面板 `(1200,1200,15600,14500)`，
查询 @`(2400,2400)` FG，分隔线 `(1200,4800,15600,100)` TRACK，
高亮整行底 `(1200,4900,15600,2400)` TRACK，四行标签 y = 4900 /
7300 / 9700 / 12100。

测试：

| 文件 | 内容 | 实测 |
| --- | --- | --- |
| `tests/cmp-searchable-list.no` | 默认 / 条目池读写 / 查询与过滤 / 高亮与选择 / 多句柄隔离 / disabled / 测算 / 渲染几何（84 项断言） | ALL SEARCHABLE-LIST TESTS PASSED |
| `tests/main-searchable-list.no` | 窗口 demo：`a` 追加 / `f` 轮换查询串 / `n`、`p` 移动高亮 / `c` 清空 / `r` 重建 / `d` disabled | `bye frames=900 keys=0 clicks=0 items=0 match=0 w=53600 h=16900` + `searchable-list render OK` + `scene OK` |

**回归（全量，本轮实测）**：`tests/*.no` 共 112 个——非 main 74 → **73 通过 /
1 失败**（`dva-editor` rc=133，既有），main **38/38 通过**；`tests/logic`
ALL TESTS PASSED；`no vet src/` 仍是那 11 个 error（全在 `pm-lo.no` /
`pm-up.no` / `pushmod*.no`，未触碰），两个新测试 0 error；`make test` 失败包仍是那 6 个既有项（`build` /
`build/js` / `checker` / `lsp` / `mir` / `parser/dump`，全是 Go 侧用例里
`for` 容器迭代写法的解析报错，与 noui 无关），其中 `mir` 的
`TestBorrowedEnumPayloadAliasIsCloned` / `TestNoReleaseWithoutARetain` /
`TestLowerHIRControlFlow` 与 `parser/dump` 的
`TestS1RawCondFixturesAreExercised` 是之前记录在案的；`dist/` 已清回仅四个
shim 产物。

**本轮踩的坑**：① `cs-measure` 的高别漏掉查询行——没匹配时高度是
`2*CS-PAD + CS-LINE_H`（4800）而不是 `CS-BTN_H`（4000）；② **空字符串也会
发文本指令**，收尾想断言「清空后只剩四条标签」时 `cs-text-count()` 仍是
5（多一条空查询文本），改成断言某条目标签查不到更稳；③ `print` 插值不能
调函数（老坑重现），调试版写 `'hl={sl-highlight(sl)}'` 直接报
`unresolved format field`。
## 验收记录（阶段75：窗口描边容器 window-border，组件目录收官）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-window-border.no`
- 新增 `noui/tests/main-window-border.no`
- `noui/src/components.no`：新 `wb-*` 段（两个 per-handle 池 + 读写 + reset），
  `cmp-alloc` 多推两个槽（初值 `0` / `0`）
- `noui/src/cmp-scene.no`：`cs-measure` 空盒分支；通用容器臂空盒条件加
  `|| kind == C-WINDOW-BORDER`、面板底改 FIELD；四边圆角描边块
- `noui/README.md` / `ARCHITECTURE.md`（§5.70 + §7 新条目）/
  `src/components-catalog.md`（第 96 行展开 + 「仍未补的」清零 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-window-border.no`，49 项断言全绿）

覆盖：默认（`C-WINDOW-BORDER` / `WB-RAD`=0、`WB-W`=0 / 未 disabled /
是容器）、圆角与厚度读写（负数归 0）、多句柄隔离、disabled 全空操作、
`wb-reset` 归位、测算（空盒 `CS-MIN-LEAF-W × CS-BTN-H`，有子节点走内容盒）、
渲染（root 内容宽 15600、面板高 4800，面板 FIELD；厚度 400 + 直角 →
四条 400 厚组件色边；半径 800 → 四边各让出 800；半径超过半宽夹紧仍四条边；
厚度 0 → 无框；空盒 root2 也有面 + 框）。

### 窗口端到端（`tests/main-window-border.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 bx=1200 by=1200 bw=53600 bh=4800
window-border render OK
scene OK
```

键盘：`r`/`w`/`c` 轮换圆角（0/400/800）/ 厚度（0/200/400）/ 边框色
（默认 / `0x4A90E2FF` / `0xE05252FF`）、`i` 增删内部标签（空盒仍有面）、
`d` 切换 disabled、`q` / ESC 退出。收尾按 `cs-rect(box)` 反推面板与四条边、
半径 800 切角边、换色、厚度 0 只剩面板、摘掉内部标签后的高度变化逐项核对，
打印 `window-border render OK`。

### 回归 / vet

- `tests/*.no` 现共 **130 个**（非 main 83 + main 47）
- 非 main 直接跑门槛（构建 rc=0 且直接运行 rc=0）：83 个 → **82 通过 /
  1 失败**（`tests/dva-editor.no` `rc=133`，一直是既有失败）
- main 窗口 demo（45 s 看门狗）**47 / 47 通过**
- `cd noui && ../bin/no test tests/logic` → `ALL TESTS PASSED`
- `cd <仓库根> && ./bin/no vet noui/src/` 仍是 **11 个 error**，全部落在
  未触碰的文件；本轮两个新测试文件 **0 error**
- `make test`（`cd src && go test ./...`）仍是 Go 侧**既有**的失败
  （rc=2），与 noui 的 `.no` 改动无关
- `noui/dist/` 已清回仅四个 C shim

**本轮踩的坑**：① 纯逻辑里别照抄 `components-smoke.no` 的
`cmp-count() == 56`——那是全目录组件数的断言，单测里应改成对自己句柄的
语义断言（`cs-is-container(C-WINDOW-BORDER) == 1`）；② demo 收尾又踩一次
「顺序改状态」：`text-count()` 期望 4，但恢复内部标签后是 5（标题 / 提示 /
两行状态 + inner panel）；③ demo 里的辅助函数名别写成下划线版
（`cs_rect` / `app_win_wf`），编译器只认点号 / 连字符版。

## 验收记录（阶段74：扫光占位 shimmer）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-shimmer.no`
- 新增 `noui/tests/main-shimmer.no`
- `noui/src/components.no`：新 `shm-*` 段（三个 per-handle 池 + 相位读改 +
  `shm-advance` + `shm-reset`），`cmp-alloc` 多推三个槽（初值 `0` / `0` / `-1`）
- `noui/src/cmp-scene.no`：`cs-paint-leaf` 的 `C-SHIMMER` 分支改为 TRACK 底 +
  相位 > 0 时按带宽百分比发一条高亮带
- `noui/README.md` / `ARCHITECTURE.md`（§5.69 + §7 新条目）/
  `src/components-catalog.md`（第 92 行展开 + 「仍未补的」降到 1 个 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-shimmer.no`，51 项断言全绿）

覆盖：默认（`C-SHIMMER` / `SHM-DUR`=0、`SHM-BAND`=0、`SHM-COL`=-1、
`CMP-VALUE`=0 / 未 disabled / 非容器）、周期读写（负数归 0）、带宽读写
（夹 0..100）、颜色读写、相位读写、`shm-advance` 算术（1000ms 周期：
50+250→75、75+250 绕回 0；90+600→50；周期 0 走默认 1200：10+300→35；
dt=0 不动）、多句柄隔离、disabled 全空操作（含 advance）、`shm-reset`
归位、渲染（底 TRACK；相位 50 + 默认带宽 30% → MUTED 带在
`off = ph*(w-band)/100`；自定义 20% + `0x66CCFFFF` + 相位 100 → 贴右缘）。

### 窗口端到端（`tests/main-shimmer.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 bx=1200 by=1200 bw=53600 bh=2400
shimmer render OK
scene OK
```

键盘：`a` 推进 100ms、`s` 开关自动走（每帧 ~16ms）、`d`/`b`/`c` 轮换时长
（0/600/2400）/ 带宽（0/30/60）/ 高光色（-1/`0x66CCFFFF`/`0xFFD100FF`）、
`r` 重建默认、`q` / ESC 退出。收尾重建默认后按 `cs-rect(shm)` 反推底矩形与
相位 0 无带、相位 50 的 MUTED 带、自定义带宽 20% / 相位 100 贴右缘、
`advance` 绕回算术、disabled 写空操作、reset 回到不扫光逐项核对，打印
`shimmer render OK`。

### 回归 / vet

- `tests/*.no` 现共 **128 个**（非 main 82 + main 46）
- 非 main 直接跑门槛（构建 rc=0 且直接运行 rc=0）：82 个 → **81 通过 /
  1 失败**（`tests/dva-editor.no` `rc=133`，一直是既有失败）
- main 窗口 demo（45 s 看门狗）**46 / 46 通过**
- `cd noui && ../bin/no test tests/logic` → `ALL TESTS PASSED`
- `cd <仓库根> && ./bin/no vet noui/src/` 仍是 **11 个 error**，全部落在
  未触碰的文件；本轮两个新测试文件 **0 error**
- `make test`（`cd src && go test ./...`）仍是 Go 侧**既有**的失败
  （rc=2），与 noui 的 `.no` 改动无关
- `noui/dist/` 已清回仅四个 C shim

**本轮踩的坑**：① 窗口 demo 里几何不要硬编码内容宽（dummy 驱动下实测
`bw=53600`，不是 root 18000×20000 时的 15600），一律按 `cs-rect(shm)`
量出来的宽反推高光带坐标；② 匹配链里 `{ cond -> {...} -> {...} }` 的两臂
必须成组包起来，裸写第二臂会报 "an else arm must live inside an if-group"；
③ 收尾断言的顺序会影响状态——先跑了 `advance` 把相位改成 10，后面又按
「相位 100 贴右缘」去查带子会假失败，要么重新设相位，要么改期望值。

## 验收记录（阶段73：基础样式容器 styled）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-styled.no`
- 新增 `noui/tests/main-styled.no`
- `noui/src/components.no`：新 `sty-*` 段（三个 per-handle 池 + 三个 getter +
  四个 setter），`cmp-alloc` 多推三个槽（初值 `-1` / `-1` / `0`）
- `noui/src/cmp-scene.no`：`cs-paint` 通用容器臂按 `STY-BG` 换面板色 +
  空盒条件加 `C-STYLED` + 装饰位补四条 `STY-BW` 厚边框
- `noui/README.md` / `ARCHITECTURE.md`（§5.68 + §7 新条目）/
  `src/components-catalog.md`（第 82 行展开 + 「仍未补的」降到 2 个 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-styled.no`，51 项断言全绿）

覆盖：默认（`C-STYLED` / `STY-BG`=`STY-BC`=-1、`STY-BW`=0 / 未 disabled /
`cs-is-container(cmp-kind(st))`=1）、底色读写、边框色读写、厚度读写（含负数夹 0）、
多句柄隔离、disabled 全空操作、`sty-reset` 归位、渲染（root 内容宽 15600，
面板 = 组件色 `0x2A2A3AFF`、无边框，子标签 'inner' @ `(bx+1200,by+1200)`；
覆写底色 `0x102030FF` + 边框 `0xFFD100FF`×100 → 面板换色、四边 100 厚边框
出现；只给色不给厚 / 只给厚不给色都不画框；reset 回组件色；空盒有底、无文本）。

### 窗口端到端（`tests/main-styled.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 bw=53600 bh=4800
styled render OK
scene OK
```

键盘：`b`/`c`/`w` 轮换底色（-1/`0x102030FF`/`0x3A2A4AFF`）/ 边框色
（-1/`0xFFD100FF`/`0x00AAFFFF`）/ 厚度（0/100/300），`d` 切换
`F-DISABLED`、`r` 重建默认、`q` / ESC 退出。另有一个独立 `root2` 挂空盒做
对照。收尾重置后按 `cs-rect(box)` 反推面板 / 四边框 / 子标签坐标与配色逐项
核对，再核对覆写、只给一项不画框、负厚度夹 0、disabled 写空操作、reset
回到组件色、空盒有底且可覆写，29 项断言打印 `styled render OK`。

### 回归 / vet

- `tests/*.no` 现共 **126 个**（非 main 81 + main 45）
- 非 main 直接跑门槛（构建 rc=0 且直接运行 rc=0）：81 个 → **80 通过 /
  1 失败**（`tests/dva-editor.no` `rc=133`，一直是既有失败）
- main 窗口 demo（45 s 看门狗）**45 / 45 通过**
- `cd noui && ../bin/no test tests/logic` → `ALL TESTS PASSED`
- `cd <仓库根> && ./bin/no vet noui/src/` 仍是 **11 个 error**，全部落在
  未触碰的 `dv-app.no`（7）/ `pm-lo.no` / `pm-up.no` / `pushmod*.no`（4）；
  本轮两个新测试文件 **0 error**
- `make test`（`cd src && go test ./...`）仍是 Go 侧**既有**的失败：
  `build` / `build/js` / `lsp` / `mir` / `parser/dump`（rc=2），原因都是
  `'for' 容器迭代写法解析报错 / 单字元比较报错 / raw-cond fixture 分类`，
  与 noui 的 `.no` 改动无关
- `noui/dist/` 已清回仅四个 C shim

**本轮踩的坑**：① **父节点的直接子节点必须在扁平 `CHILD-IDX` 数组里连续**——
先建完某容器的子树再挂父节点、最后挂其余兄弟叶子；一开始把 `r` 挂到 root
之后才建 `st` 的子树，导致 root 的第 2 个子节点指向了 `inner`（框架既有
约束，不是本阶段引入）；② `cs-is-container` 的参数是 **kind** 不是 handle，
测试里写 `cs-is-container(st)` 会恒为 0；③ `print` 插值又不能调函数
（`'bg={sty-bg(st)}'` 报 `unresolved format field`），得先存局部变量。

## 验收记录（阶段72：命令式尺寸约束盒 sizing）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-sizing.no`
- 新增 `noui/tests/main-sizing.no`
- `noui/src/components.no`：新 `szg-*` 段（六个 per-handle 池 + 六个 getter +
  四个 setter + 纯夹紧 `szg-clamp`），`cmp-alloc` 多推六个槽
- `noui/src/cmp-scene.no`：`cs-measure` 新分支（排在通用容器之前）、
  `cs-layout` 同语义夹紧 + `cmp-sw/sh` 顺序修正、`cs-paint` 把 `C-SIZING`
  折进通用容器臂并补四边 TRACK 细框
- `noui/README.md` / `ARCHITECTURE.md`（§5.67 + §7 新条目）/
  `src/components-catalog.md`（第 81 行展开 + 「仍未补的」降到 3 个 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-sizing.no`，64 项断言全绿）

覆盖：默认（`C-SIZING` / 六槽全 0 / 未 disabled / `cs-is-container` 保留）、
目标读写（`szg-w/-h`、`szg-set-size`）、下限读写（`szg-minw/-minh`、
`szg-set-min`）、上限读写（`szg-maxw/-maxh`、`szg-set-max`）、多句柄隔离、
disabled 全空操作、`szg-clamp`（先上限后下限、0 = 不限、冲突时下限优先，
如 min 5000/max 100 → 5000）、`szg-reset` 归零、测算（空盒 6400×4000；
一个 'abcdef' 标签 9600×4800；目标 10000×6000；max 9000×5000；
min 8000×7000；max 1000×1000 夹后叶子下限 6400×4000；`cmp-set-sw/sh`
20000×9000 覆盖）、渲染（root 18000×20000，sizing 目标 12000×8000 →
FIELD 底 + 四边 100 厚 TRACK + 子标签 'hello' @ `(bx+1200,by+1200)`；
空盒 15600×4000 且无文本）。

### 窗口端到端（`tests/main-sizing.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 w=12000 h=8000
sizing render OK
scene OK
```

键盘：`1`/`2` 切两套目标尺寸、`a`/`z` 加宽缩窄 2000、`m`/`x` 轮换下限 /
上限预设、`d` 切换 `F-DISABLED`、`r` 重建默认、`q` / ESC 退出。收尾重建
默认，按 `cs-rect(box)` 反推面板 / 四边框 / 子标签坐标与配色逐项核对，再核对
换目标尺寸（9000×5000）、上限把目标夹小（7000×4000）、下限把它抬回去
（8000×6000，下限优先）、清空上下限回到目标、disabled 写空操作、重置后
几何回到最初，25 项断言打印 `sizing render OK`。

### 回归 / vet

- `tests/*.no` 现共 **124 个**（非 main 80 + main 44）
- 非 main 直接跑门槛（构建 rc=0 且直接运行 rc=0）：80 个 → **79 通过 /
  1 失败**（`tests/dva-editor.no` `rc=133`，一直是既有失败）
- main 窗口 demo（45 s 看门狗）**44 / 44 通过**
- `cd noui && ../bin/no test tests/logic` → `ALL TESTS PASSED`
- `cd <仓库根> && ./bin/no vet noui/src/` 仍是 **11 个 error**，全部落在
  未触碰的 `dv-app.no`（7）/ `pm-lo.no` / `pm-up.no` / `pushmod*.no`（4）；
  本轮两个新测试文件 **0 error**
- `make test`（`cd src && go test ./...`）仍是 Go 侧**既有**的失败：
  `build` / `build/js` / `lsp` / `mir` / `parser/dump`（rc=2），原因都是
  `'for' 容器迭代写法解析报错 / 单字元比较报错 / raw-cond fixture 分类`，
  与 noui 的 `.no` 改动无关
- `noui/dist/` 已清回仅四个 C shim

**本轮踩的坑**：① **`cs-measure` 的新分支被通用容器分支抢先命中**——
匹配链 `{ cond -> {...} -> {...} }` 先命中先赢，特殊 kind 必须排在通用
分支之前，否则目标 / min / max 全部不生效；② **`cs-layout` 原本只覆盖
目标、不夹紧**，且 `cmp-sw/sh` 写在目标之前（目标反压 sw，与 measure
末尾相反），demo 收尾按 `cs-rect(box)` 核对时上限 / 下限分支全错才暴露；
③ **顶层单开 `(kind == C-SIZING)` 绘制分支会造成二次绘制**（面板矩形两遍
+ 一条空白 FG 文本），正解是末臂保持无条件、把 `C-SIZING` 折进通用容器臂
的条件里，装饰画独立后置块。

## 验收记录（阶段71：命令式样式文本节点 text-node）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-text-node.no`
- 新增 `noui/tests/main-text-node.no`
- `noui/src/components.no`：新 `txn-*` 段（`TXN-RUN []str` / `TXN-COL []i64`
  两个扁平池 + `TXN-SBASE` / `TXN-N` 两个 per-handle 池 + `INP-C-KW` 常量 +
  六个 API），`cmp-alloc` 多推两个 per-handle 槽
- `noui/src/cmp-scene.no`：`cs-measure` 新 C-TEXT 分支、新
  `cs-paint-text-node`、`cs-paint-leaf` 一行路由
- `noui/README.md` / `ARCHITECTURE.md`（§5.66 + §7 新条目）/
  `src/components-catalog.md`（第 79 行展开 + 「仍未补的」降到 4 个 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-text-node.no`，60 项断言全绿）

覆盖：默认（`C-TEXT` / 0 片段 / 越界空串与颜色 -1 / 标题取构造参数 /
未 disabled）、片段池读写（`txn-add` 返回下标、`txn-run-text` /
`txn-run-color` 往返、越界写不影响、`txn-clear` 归零）、多句柄隔离、
disabled 全空操作、测算 intrinsic（'' → 6400×2400、'ab' 4000 →
夹 6400、'abcdefghij' 10400、两段 'aa'+'bbb' 正好 6400、清空退回标题宽
6400、`cmp-set-sw/sh` 覆盖 20000×9000）、渲染（无片段退化路径一条文本用
组件色；换组件色文本跟着换；居中 / 右对齐落点；三段 'a' 红 / 'bb' 继承
组件色 / 'ccc' 绿分别落在 `bx` / `bx+800` / `bx+2400`；改片段文案与颜色；
清空片段退回标题 + 组件色；disabled 时渲染不变）。

### 窗口端到端（`tests/main-text-node.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 runs=2 w=53600 h=2400
text-node render OK
scene OK
```

键盘：`a` 追加片段 `'z'`（`INP-C-KW`）、`l` 轮换对齐 0→1→2→3、`x` 改第 1 段
（↔`'BETA!'`）、`c` 清空片段、`r` 重建默认、`d` 切换 `F-DISABLED`、
`q` / ESC 退出。收尾重建默认（`'alpha '` 红 + `'beta'` 绿、组件色
`0x112233FF`、居中），按 `cs-rect(tx)` 反推每段起点
（`bx+(bw-8000)/2`、第二段再 `+4800`）与配色逐项核对，再核对改段后整体
重新居中、片段色 `-1` 回落到组件色、左对齐回到 `bx`、清空片段后退回单条
标题文本（场景共 5 条）、disabled 写空操作、重置后几何回到最初，23 项断言
打印 `text-node render OK`。

### 回归 / vet

- `tests/*.no`：122 个（比阶段70 多 2 个：`cmp-text-node.no` /
  `main-text-node.no`）；非 main 78 通过、1 失败
  （`tests/dva-editor.no` rc=133，**阶段66 起就挂的既有失败**）；main
  窗口 demo **43/43**（新增 `main-text-node.no`）。构建 + 直跑全部 rc=0。
- `tests/logic`（`no test tests/logic`）：`all-ok=true`、
  `ALL TESTS PASSED`。
- `no vet noui/src/`：**11 error**，与阶段70 逐字相同，全在
  `src/pm-lo.no:8:8` / `src/pm-up.no:6:10` / `src/pushmod*.no:6:8`
  （阶段18~20 就报，`?i64` 隐式解包 + 声明变量后未赋值），本轮一个都没碰。
- `make test`：rc=2，失败包 **5 个**——`build`（`TestDirectWasmValidateParity`）/
  `build/js`（`TestJSGeneratorIteratorFor`）/ `lsp`
  （`TestVetFile_StrOrderingSingleCharAllowed`）/ `mir`
  （`TestBorrowedEnumPayloadAliasIsCloned`）/ `parser/dump`，与阶段70 逐字
  相同（既有失败 + 并行资源竞争抖动，与 noui 无关）。

**本轮踩的坑**：① **`cmp-set-align` 的对齐常量是 1/2/3，不是 0/1/2**——
`0` 表示「未指定」，由 `cs-align-of` 按 kind 兜底（C-TEXT 落到
`A-LEFT`）；demo 里写 `cmp-set-align(h, 1)` 以为居中，实际是左对齐，整排
坐标全错；② `cs-measure` 返回的是 **clamp 后**的宽，「公式算出来 4000」
观测不到，只能验最终值 ≥ `CS-MIN-LEAF-W`；③ `print` 插值不能调函数
（老坑重现），调试版写 `'x={cs-scene-x(i)}'` 直接报
`unresolved format field`，得先存局部变量。

## 验收记录（阶段70：命令式抽屉面板 sheet）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-sheet.no`
- 新增 `noui/tests/main-sheet.no`
- `noui/src/components.no`：新 `sht-*` 段（`SHT-OPEN` / `SHT-SIDE` 两个池 +
  五个几何常量 + 十二个 API），`cmp-alloc` 多推两个 per-handle 槽
- `noui/src/cmp-scene.no`：白名单移除 `C-SHEET`、`cs-measure` 新分支、
  新 `cs-paint-sheet`、`cs-paint-leaf` 一行路由
- `noui/README.md` / `ARCHITECTURE.md`（§5.65 + §7 新条目）/
  `src/components-catalog.md`（第 90 行展开 + 「仍未补的」降到 5 个 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-sheet.no`，66 项断言全绿）

覆盖：默认（`C-SHEET` / 未展开 / 停靠左 / 标题取构造参数 / 未 disabled /
**`cs-is-container` 白名单已移除**）、标题读写（`sht-title` / `sht-set-title`，
底层仍是 `CMP-TEXT[h]`）、展开位（`sht-show` / `sht-hide` / `sht-toggle` /
`sht-set-open`）、停靠边（`sht-set-side` 正常写，负数夹 0、>3 夹 3）、
多句柄隔离、disabled 全空操作、测算 intrinsic（空标题 6400×4800、
'sheet' 6400×4800、'abcdefghij' 10400×4800、展开 10400×12800、停靠边不
影响测算、`cmp-set-sw/sh` 覆盖 20000×9000）、渲染（root 18000 → 内容宽
15600；FIELD 底、左侧抓杆 `(bx,by,1200,4800)` ACCENT、标题
@`(bx+2400,by+1200)` MUTED、文本 1 条；展开后面板 12800、抓杆拉长、
标题转 FG；停靠右抓杆贴右端且标题不再让位；停靠上 / 下抓杆横在顶 / 底；
改文案生效；清空标题后空串仍发一条文本指令；disabled 时渲染不变）。

### 窗口端到端（`tests/main-sheet.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 open=1 w=53600 h=12800
sheet render OK
scene OK
```

键盘：`o` 切换展开、`s` 轮换停靠边 0→1→2→3、`t` 改标题（↔'sheet'）、
`d` 切换 `F-DISABLED`、`r` 重置默认、`q` / ESC 退出。收尾重置默认
（'detail panel'、停靠上、展开），按 `cs-rect(sh)` 反推面板 / 抓杆 / 标题
坐标与配色逐项核对（场景文本含四条标签 + 面板标题 = 5），再核对停靠右 /
下 / 左三种抓杆位置、收起后面板变矮到 4800 且标题转 MUTED、改文案生效、
清空标题后剩 5 条文本、disabled 写空操作、重置后几何回到最初，27 项断言
打印 `sheet render OK`。

### 回归 / vet

- `tests/*.no` 现共 **120 个**（新增 2 个）
- 非 main 直接跑门槛（构建 rc=0 且直接运行 rc=0）：78 个 → **77 通过 /
  1 失败**（`tests/dva-editor.no` `rc=133`，一直是既有失败）
- main 窗口 demo（45 s 看门狗）**42 / 42 通过**
- `cd noui && ../bin/no test tests/logic` → `ALL TESTS PASSED`
- `cd <仓库根> && ./bin/no vet noui/src/` 仍是 **11 个 error**，全部落在
  未触碰的 `pm-lo.no` / `pm-up.no` / `pushmod*.no`；两个新测试文件
  **0 error**
- `make test`（`cd src && go test ./...`）仍是 Go 侧**既有**的失败：
  `build` / `build/js` / `lsp` / `mir` / `parser/dump`（另有几轮并行跑时
  `checker` / `fmt` / `i18n/catalog` 也会被资源竞争或既有的 i18n 消息 ID
  撞号带挂），原因都是 `'for' 容器迭代写法解析报错 / 单字元比较报错 /
  raw-cond fixture 分类`，与 noui 的 `.no` 改动无关
- `noui/dist/` 已清回仅四个 C shim

**本轮踩的坑**：① **全局 `cmp-set-text` 不看 `F-DISABLED`**——只有组件自己
包一层的 setter（如 `tb-set-title` / `sht-set-title`）才会先查 flag，所以
sheet 也得补 `sht-title` / `sht-set-title`，否则「disabled 时改标题」这条
会静默写进去；② **空串也发文本指令**这个老坑又出现一次：清空标题后
`cs-text-count()` 不是 0 而是 1（demo 里是 4 条标签 + 1 条空串 = 5）；
③ `app-hover` 的纵坐标也要走 `fx(...)`，写成 `fy(my)` 直接编译报
`'fy' is not defined`。

## 验收记录（阶段69：命令式侧栏 sidebar）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-sidebar.no`
- 新增 `noui/tests/main-sidebar.no`
- `noui/src/components.no`：新 `sdb-*` 段（`SDB-GROUP` / `SDB-GSBASE` /
  `SDB-GNC` / `SDB-ITEM` / `SDB-ITOG` / `SDB-ISBASE` / `SDB-IN` /
  `SDB-COLL` 八个池 + 四个几何常量 + 十五个 API），`cmp-alloc`
  多推五个 per-handle 槽
- `noui/src/cmp-scene.no`：白名单移除 `C-SIDEBAR`、`cs-measure` 新分支、
  新 `cs-paint-sidebar`、`cs-paint-leaf` 一行路由
- `noui/README.md` / `ARCHITECTURE.md`（§5.64 + §7 新条目）/
  `src/components-catalog.md`（第 69 行展开 + 「仍未补的」降到 6 个 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-sidebar.no`，94 项断言全绿）

覆盖：默认（`C-SIDEBAR` / 0 组 / 0 条 / 越界空串 / 条目所属组 −1 / 未折叠 /
未 disabled / **`cs-is-container` 白名单已移除**）、组池读写（`sdb-add-group`
返回插入下标、`sdb-group` 往返、`sdb-set-group`、越界写不影响、
`sdb-clear-groups` 后组数归零但条目池不动）、条目池（扁平 + 平行的
「所属组」、`sdb-item` / `sdb-item-group` 往返、`sdb-set-item`、组号越界
时 `sdb-add-item` 返回 −1 且不追加、`sdb-group-size` 按组计数）、折叠位
读写、清空（先清条目再清组，两个都复位）、多句柄隔离、disabled 全空操作、
测算 intrinsic（空 6400×4000、一组一条 'one' 6400×7200、折叠后
6400×4800、长条目 'abcdefghij' 12000×7200、两组三条 8000×15200、
`cmp-set-sw/sh` 覆盖 20000×9000）、渲染（root 18000 → 内容宽 15600；
FIELD 底、组头 @`(bx+1200,…)` MUTED、条目 @`(bx+1200+1600,…)` FG、
文本 5 条、面板 15600×15200；折叠后 15600×8000、只剩两条组头；展开复原；
改文案生效；清空后 FIELD 底还在、一条文本都不发）。

### 窗口端到端（`tests/main-sidebar.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 groups=2 w=53600 h=17600
sidebar render OK
scene OK
```

键盘：`a` 往最后一组追加条目、`g` 新增一组、`i` 往第 0 组追加、`t` 改第 0
组标题（↔'renamed'）、`f` 切换折叠、`c` 清空、`r` 重建默认、`d` 切换
`F-DISABLED`、`q` / ESC 退出。收尾重建默认（'nav': home/inbox/starred；
'system': settings），按 `cs-rect(sd)` 反推面板 / 组头 / 条目坐标与配色逐项
核对（场景文本含四条标签 + 侧栏 6 条 = 10），再核对折叠后面板变矮到
8000 且条目全不画、展开后几何复原、改文案生效、清空后只剩 FIELD 底、
disabled 写空操作、重建后几何回到最初，29 项断言打印 `sidebar render OK`。

### 回归 / vet

- `tests/*.no` 现共 **118 个**（新增 2 个）
- 非 main 直接跑门槛（构建 rc=0 且直接运行 rc=0）：77 个 → **76 通过 /
  1 失败**（`tests/dva-editor.no` `rc=133`，一直是既有失败）
- main 窗口 demo（45 s 看门狗）**41 / 41 通过**
- `cd noui && ../bin/no test tests/logic` → `ALL TESTS PASSED`
- `cd <仓库根> && ./bin/no vet noui/src/` 仍是 **11 个 error**，全部落在
  未触碰的 `pm-lo.no` / `pm-up.no` / `pushmod*.no`；两个新测试文件
  **0 error**
- `make test`（`cd src && go test ./...`）仍是 Go 侧**既有**的失败：本次实测
  挂掉的是 `build` / `build/js` / `i18n/catalog` / `lsp` / `mir` /
  `parser/dump`（另有几轮并行跑时 `checker` 与 `fmt` 也会被资源竞争带挂），
  原因都是 `'for' 容器迭代写法解析报错 / 单字元比较报错 / i18n 消息 ID
  撞号 / raw-cond fixture 分类`，与 noui 的 `.no` 改动无关
- `noui/dist/` 已清回仅四个 C shim

**本轮踩的坑**：① **折叠高度别心算漏一个组头**——两组折叠后是
`2*pad + 2*line-h + gap = 2400+4800+800 = 8000`，一开始按 `7600` 断言挂了；
② **收尾断言里的纵向坐标链要逐行推**——默认两组四条时依次是 `ay`、
`ay+lh`、`ay+2*lh`、`ay+3*lh`、`ay+3*lh+lh+gap`、`ay+3*lh+lh+gap+lh`，
漏掉中间一行会让后续所有断言一起挂；③ `components.no` 里误用了渲染层的
`cs-inc`（`components.no` 不能反向依赖 `cmp-scene`），只有 `no vet`
能抓到——测试文件同时 import 两边所以运行时看不出来，已改回 `ct-inc`。

## 验收记录（阶段68：命令式工具栏 toolbar）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-toolbar.no`
- 新增 `noui/tests/main-toolbar.no`
- `noui/src/components.no`：新 `tlb-*` 段（`TLB-ITEM` / `TLB-SBASE` /
  `TLB-N` / `TLB-CUR` 四个池 + 四个几何常量 + 九个 API），`cmp-alloc`
  多推三个 per-handle 槽（`TLB-CUR` 推 −1）
- `noui/src/cmp-scene.no`：白名单移除 `C-TOOLBAR`、`cs-measure` 新分支、
  新 `cs-paint-toolbar`、`cs-paint-leaf` 一行路由
- `noui/README.md` / `ARCHITECTURE.md`（§5.63 + §7 新条目）/
  `src/components-catalog.md`（第 72 行展开 + 「仍未补的」降到 7 个 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-toolbar.no`，74 项断言全绿）

覆盖：默认（`C-TOOLBAR` / 0 项 / 越界空串 / 无选中 −1 / 未 disabled /
**`cs-is-container` 白名单已移除**）、条目池读写（`tlb-add` 返回插入下标、
**首次有条目时自动高亮第 0 项**、`tlb-item` 往返、`tlb-set-item`、越界写
不影响、`tlb-clear` 后选中复位 −1 且基址复用同一段扁平池）、选中语义
（指定、`tlb-select(99)` 夹紧到 n−1、`tlb-select(-99)` 夹紧到 0、
next / prev 两端回绕、空集合怎么选都是 −1）、多句柄隔离、disabled 全空
操作、测算 intrinsic（空 6400×6400、一项 'aa' 6400×6400、三项
13600×6400、长条目 'abcdefghij' 12000×6400、`cmp-set-sw/sh` 覆盖
20000×9000）、渲染（root 18000 → 内容宽 15600；FIELD 底、chip0 ACCENT、
chip1/chip2 TRACK、三条文案 @`(chip 左缘+800, sy+800)` FG、文本 3 条；
切到第 2 项后 ACCENT 跟着走；清空后一条文本指令都不发；重加一项后自动
高亮第 0 项）。

### 窗口端到端（`tests/main-toolbar.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 count=3 w=53600 h=6400
toolbar render OK
scene OK
```

键盘：`a` 从五组候选（'file' / 'edit' / 'view' / 'help' / 'tools'）轮取追加
条目、`n` / `p` 上下项、`x` 改第 0 项（↔'renamed'）、`c` 清空、`r` 重建
默认、`d` 切换 `F-DISABLED`、`q` / ESC 退出。收尾按 `cs-rect(tl)` 反推
面板 / 槽顶 / 文本垂直居中偏移 / 每个 chip 盒左缘与配色逐项核对（场景文本
含四条标签 = 7 条），再核对切到第 2 项后 ACCENT 跟着走、清空后一条文本都
不发、重加一项后自动高亮第 0 项、disabled 写空操作、重建后几何回到最初，
28 项断言打印 `toolbar render OK`。

### 回归 / vet

- `tests/*.no` 现共 **116 个**（新增 2 个）
- 非 main 直接跑门槛（构建 rc=0 且直接运行 rc=0）：76 个 → **75 通过 /
  1 失败**（`tests/dva-editor.no` `rc=133`，一直是既有失败）
- main 窗口 demo（45 s 看门狗）**40 / 40 通过**
- `cd noui && ../bin/no test tests/logic` → `ALL TESTS PASSED`
- `cd <仓库根> && ./bin/no vet noui/src/` 仍是 **11 个 error**，全部落在
  未触碰的 `pm-lo.no` / `pm-up.no` / `pushmod*.no`；两个新测试文件 **0 error**
- `make test` 仍是 Go 侧**既有**的 6 个失败包（`build` / `build/js` /
  `checker` / `lsp` / `mir` / `parser/dump`），与 noui 改动无关
- `noui/dist/` 已清回仅四个 C shim

## 验收记录（阶段67：命令式标题栏 title-bar）

### 新增 / 改动文件

- 新增 `noui/tests/cmp-title-bar.no`
- 新增 `noui/tests/main-title-bar.no`
- `noui/src/components.no`：新 `tb-*` 段（`TTB-BTN` / `TTB-SBASE` /
  `TTB-N` 三个池 + 四个几何常量 + 八个 API），`cmp-alloc` 多推两个
  per-handle 槽
- `noui/src/cmp-scene.no`：白名单移除 `C-TITLE-BAR`、`cs-measure` 新分支、
  新 `cs-paint-title-bar`、`cs-paint-leaf` 一行路由
- `noui/README.md` / `ARCHITECTURE.md`（§5.62 + §7 新条目）/
  `src/components-catalog.md`（第 73 行展开 + 「仍未补的」降到 8 个 +
  末尾统计加一句）

### 纯逻辑（`tests/cmp-title-bar.no`，69 项断言全绿）

覆盖：默认（`C-TITLE-BAR` / 0 个按钮 / 越界空串 / 标题取构造参数 /
未 disabled / **`cs-is-container` 白名单已移除**）、标题读写（走
`CMP-TEXT`，`tb-title` / `cmp-text` 一致）、按钮池读写（`tb-add` 返回插入
下标、`tb-button` 往返、`tb-set-button`、越界写不影响、`tb-clear` 后基址
复用同一段扁平池）、多句柄隔离（第二个句柄清空再添加，基址回到 0）、
disabled 全空操作、测算 intrinsic（空 6400×6400、标题 'abc' 6400×6400、
长标题 'abcdefghij' 10400×6400、一个按钮 'ok' 6400×6400、两个按钮
10400×6400、标题 'ab'+按钮 'ok' 8000×6400、`cmp-set-sw/sh` 覆盖
20000×9000）、渲染（root 18000 → 内容宽 15600；FIELD 底、标题
@`(bx+1200, by+1200+800)` FG、两个按钮盒右对齐在 `(bx+7200,by+1200)` /
`(bx+11200,by+1200)` TRACK、文案各内缩 800、文本 3 条；追加第三个按钮
后整排变宽且首钮左缘左移到 `bx+800`、文本 4 条；清空按钮 + 清空标题后
FIELD 底还在、只发一条空串文本指令）。

### 窗口端到端（`tests/main-title-bar.no`）

带 dummy driver 的 SDL3 窗口程序，实测跑完 900 帧自行退出：

```text
bye frames=900 keys=0 clicks=0 count=2 w=53600 h=6400
title-bar render OK
scene OK
```

键盘：`a` 从四组候选（'ok' / 'no' / 'maybe longer' / 'x'）轮取追加按钮、
`b` 改第 0 个按钮（↔'renamed'）、`t` 改标题（↔'renamed'）、`c` 清空按钮、
`r` 重建默认、`d` 切换 `F-DISABLED`、`q` / ESC 退出。收尾按 `cs-rect(tb)`
反推面板 / 槽顶 / 文本垂直居中偏移 / 整排按钮总宽与首钮左缘逐项核对
（场景文本含四条标签 = 7 条），再核对改文案后盒宽变化、追加第三个按钮后
整排变宽且首钮左移、清空按钮后按钮盒消失、清空标题后仍发一条空串文本、
disabled 写空操作、重建后几何回到最初，30 项断言打印
`title-bar render OK`。

### 回归 / vet（与本轮改动对照）

- `tests/*.no` 现共 **114 个**（新增 2 个）
- 非 main 直接跑门槛（构建 rc=0 且直接运行 rc=0）：75 个 → **74 通过 /
  1 失败**（`tests/dva-editor.no` `rc=133`，一直是既有失败）
- main 窗口 demo（45 s 看门狗）**39 / 39 通过**
- `cd noui && ../bin/no test tests/logic` → `ALL TESTS PASSED`
- `cd <仓库根> && ./bin/no vet noui/src/` 仍是 **11 个 error**，全部落在
  未触碰的 `pm-lo.no` / `pm-up.no` / `pushmod*.no`；两个新测试文件 **0 error**
- `make test` 仍是 Go 侧**既有**的 6 个失败包（`build` /
  `build/js` / `checker` / `lsp` / `mir` / `parser/dump`，全是 `'for'
  keyword is invalid for container iteration` 之类的解析器用例），
  与 noui 改动无关
- `noui/dist/` 已清回仅四个 C shim

### 本轮抓到的一个真回归（值得记下来）

第一版把按钮池命名为 `TB-BTN` / `TB-SBASE` / `TB-N`（跟着 kind 名
title-bar 走）。编译能过，但 `tests/main-table.no` 第 64 行有一个**自己的
模块级标量 `TB-N = 20`**（表格 demo 的行数），被库里的同名 `[]i64` 池顶掉
——main-table 打印完 font init 就 `rc=133` 崩掉。改名 `TTB-*` 后立刻恢复
`bye frames=900 keys=0 clicks=0 rows=11 sel=-1` + `table render OK`。
教训已写进 `ARCHITECTURE.md` §5.62 坑三条：**库里加全局池 / 全局函数前，
先 `grep -rn --include='*.no' '<名字>'` 确认全仓库唯一**——demo 文件里的
顶层标量是自由命名的。

## 验收记录（阶段65：命令式问卷 questionnaire）

命令式部分（`src/components.no`）：新增三个严格同步增长的池 `QA-PROMPT []str`
/ `QA-ANS []str` / `QA-REQ []i64`（扁平只增，每次 `qa-add` 三池各 push 一条，
所以基址只记一个 `QA-SBASE []i64`）+ 每句柄题数 `QA-N []i64`；两者**必须在
`cmp-alloc` 里 `.push(0)`**，否则「第 2 个及以后的组件槽写不进、读回 0」
（见 §5.55）。公开 `qa-pad=1200` / `qa-gap=800` / `qa-min-w=6400` +
`qa-count` / `qa-prompt` / `qa-answer` / `qa-required` / `qa-answered`
（答案非空的题数）/ `qa-progress`（百分比，无题 0）/ `qa-complete`（必答题
是否都作答）+ `qa-add` / `qa-set-prompt` / `qa-set-answer` /
`qa-set-required` / `qa-clear`，写操作先查 `F-DISABLED`。

渲染部分（`src/cmp-scene.no`）：把它从 `cs-is-container` 白名单里拿掉
（题目是数据不是视觉子节点），`cs-measure` 新增分支——宽 =
`2*CS-PAD + max(各题题干宽, 各题答案宽)`，下限 `CS-MIN-LEAF-W`(6400)；高 =
`2*CS-PAD + N*2*CS-LINE_H + (N-1)*qa-gap()`，下限 `CS-BTN_H`(4000)
（**每题两行**，只算 N 行会矮一半）；`cs-paint-questionnaire` 画 FIELD 底 +
每题「必答 TRACK 小方块标记（800×800）+ 题干 FG」一行、「答案 ACCENT」
一行，题间留 `qa-gap()`；`cs-paint-leaf` 加一行路由。默认两题
（'name?'/'ada'、'quest?'/'lin'，第 0 题必答）实测渲染节点：FIELD 底
`1200,1200,15600,12800`；标记 `2400,3200,800,800` TRACK；题干 0
@`4000,2400` FG；答案 0 @`2400,4800` ACCENT；题干 1 @`2400,8000` FG；
答案 1 @`2400,10400` ACCENT。

测试：

| 文件 | 内容 | 实测 |
| --- | --- | --- |
| `tests/cmp-questionnaire.no` | 默认 / 题池读写 / 必答与进度 / 多句柄隔离 / disabled / 测算 / 渲染几何（63 项断言） | ALL QUESTIONNAIRE TESTS PASSED |
| `tests/main-questionnaire.no` | 窗口 demo：`a` 追加 / `t` 改题干 / `w` 写清答案 / `m` 切换必答 / `c` 清空 / `r` 重建 / `d` disabled | `bye frames=900 keys=0 clicks=0 count=0 w=53600 h=18400` + `questionnaire render OK` + `scene OK` |

**回归（全量，本轮实测）**：`tests/*.no` 共 110 个——非 main 73 → **72 通过 /
1 失败**（`dva-editor` rc=133，既有），main **37/37 通过**；`tests/logic`
ALL TESTS PASSED；`no vet src/` 仍是那 11 个 error（全在 `pm-lo.no` /
`pm-up.no` / `pushmod*.no`，未触碰），`components.no` / `cmp-scene.no` 与两个
新测试 0 error；`make test` 失败包是那 6 个既有项（`build` / `build/js` /
`checker` / `lsp` / `mir` / `parser/dump`，全是 Go 侧用例里 `for` 容器迭代
写法的解析报错，与 noui 无关）；`dist/` 已清回仅四个 shim 产物。

**本轮踩的坑**：① `components.no` 不能调 `cs-*`（反向依赖渲染层），改用普通
算术；② nolang 的 `+` `*` `/` 返回 `?i64`，直接赋给 `i64` 变量会报
`cannot assign ?i64 value to i64 variable`，按仓库既有写法改成单表达式内联
匹配解包（`ni = i + 1: { ok -> it` 空行 `-> i }`，乘除两级解包）；
③ **同名变量跨类型复用会粘住类型**——demo 里先 `p0 = qa-prompt(qa, 0)`
（`str`）后 `p0 = 1200`（`i64`），语法能过但 codegen 报
`argument 2 of '@cs_add': … aggregate type 'str'`（两处各一次），改名即可。

## 验收记录（阶段64：命令式锚定弹层 popover）

- 补齐内容：`src/components.no` 新增 `pv-*` 段——正文行池 `PV-LINE []str`
  （扁平只增）+ 每句柄 `PV-SBASE []i64` / `PV-N []i64`（随 `cmp-alloc`
  长）；开合走 `CMP-VALUE`（负数归 0），锚定边 0..3 走 `CMP-VALUE2`；
  `pv-pad` / `pv-arrow-w` / `pv-gap` 三个几何常量 + `pv-open` /
  `pv-set-open` / `pv-side` / `pv-set-side` / `pv-title` / `pv-set-title` /
  `pv-count` / `pv-line` / `pv-add` / `pv-set-line` / `pv-clear`，写操作先查
  `F-DISABLED`。`src/cmp-scene.no` 把它从 `cs-is-container` 白名单里拿掉
  （正文行是数据不是视觉子节点），`cs-measure` 新增分支（关闭 →
  `CS-MIN-LEAF-W` × `CS-BTN-H`；展开 → 宽 = `2*CS-PAD + 箭头 800 + 间隙 800 +
  max(标题宽, 最长正文行)`，下限 6400；高 = `2*CS-PAD + 标题行 +（有标题且有
  正文 ? CS-SEP-H : 0）+ N*CS-LINE-H`，下限 `CS-BTN-H`），
  `cs-paint-popover` 画 FIELD 底 + 按 `side` 贴边的 800×800 ACCENT 箭头方块 +
  标题 FG + 条件 TRACK 分隔线 + N 行正文 MUTED（关闭时一笔画不出），
  `cs-paint-leaf` 加一行路由
- 测试：`tests/cmp-popover.no` 纯逻辑 62 项断言全绿（默认 / 开合与锚定边 /
  标题与行池 / 多句柄隔离 / disabled / 测算 / 渲染）；
  `tests/main-popover.no` 窗口 demo（`o` 开合 / `s` 轮换锚定边 / `a` 追加行 /
  `t` 改标题 / `l` 改首行 / `c` 清空 / `r` 重建 / `d` 切换 disabled），收尾
  重建默认，按 `cs-rect(pv)` 反推面板 / 箭头 / 标题 / 分隔线 / 正文坐标逐项
  核对，实测 `bye frames=900 keys=0 clicks=0 open=0 side=3 w=53600 h=9700`
  + `popover render OK` + `scene OK`
- 回归（2026-11-23 实测）：非 main 72 个文件 → 71 通过 / 1 失败
  （`tests/dva-editor.no` rc=133，既有）；main 36/36（含新增
  `tests/main-popover.no`）；`tests/logic` ALL TESTS PASSED；
  `no vet src/` 11 错全在未触碰文件（`src/pm-lo.no` / `src/pm-up.no` /
  `src/pushmod*.no`），`src/components.no` + `src/cmp-scene.no` 0 错
  （6 条既有 overflow warning），两个新测试 0 错；`make test` 的失败全部来自
  工作区里既有的、与本阶段无关的改动——`src/mir` 3 个
  （`TestBorrowedEnumPayloadAliasIsCloned` / `TestNoReleaseWithoutARetain` /
  `TestLowerHIRControlFlow`，自包含的内联源码用例）+ `parser/dump` 的
  `TestS1RawCondFixturesAreExercised`（本阶段没有改任何 `.go` / `src/`）。
  `dist/` 已清回仅四个 shim 产物。
- 本轮记一个**读取可选值的坑**：`pv-open` 一开始写成「先 `k = CMP-VALUE[h]`
  再 `v = k: { ok -> it … }`」两步解包，结果**写进去的值读不回来**（set 后
  `ct-get(CMP-VALUE,h)` 已是 1，而 `pv-open` 恒返回 0）。仓库里既有的
  `cmp-value` / `cmp-value2` 用的是**单表达式内联匹配**
  `x = CMP-VALUE[h]: { ok -> it`（空行）`-> 0 }`，改成同款后立刻恢复。
  详见 `ARCHITECTURE.md` §5.59。

## 验收记录（阶段63：命令式状态条 status-bar）

- 补齐内容：`src/components.no` 新增 `sb-*` 段——分段池 `SB-SEG []str`
  （扁平只增）+ 每句柄 `SB-SBASE []i64` / `SB-N []i64`（随 `cmp-alloc`
  长）；`sb-pad` / `sb-div-w` 两个几何常量 + `sb-count` / `sb-seg` /
  `sb-add` / `sb-set-seg` / `sb-clear`，写操作先查 `F-DISABLED`。
  `src/cmp-scene.no` 把它从 `cs-is-container` 白名单里拿掉（分段是数据
  不是视觉子节点），`cs-measure` 新增分支（宽 = `2*CS-PAD + Σ 段文案宽 +
  (N-1)*CS-SEP-H`，下限 `CS-MIN-LEAF-W`；高固定 `CS-BTN-H`），
  `cs-paint-status-bar` 画 FIELD 底 + 段 FG 文案 + 段间 TRACK 竖分隔条
  （细条只有 `CS-BTN-H` 高，文字在条内垂直居中），`cs-paint-leaf` 加一行
  路由
- 测试：`tests/cmp-status-bar.no` 纯逻辑 48 项断言全绿（默认 / 分段池 /
  改写 / 多句柄隔离 / disabled / 测算 / 渲染）；
  `tests/main-status-bar.no` 窗口 demo（`a` 追加段 / `t` 改第 0 段 /
  `c` 清空 / `r` 重建 / `d` 切换 disabled），收尾重建默认三段，按
  `cs-rect(sb)` 反推段起点 / 竖条 / 文字 y（`by+800`）逐项核对，实测
  `bye frames=900 keys=0 clicks=0 segments=0 w=53600 h=4000`
  + `status-bar render OK` + `scene OK`
- 回归（2026-11-23 实测）：非 main 71 个文件 → 70 通过 / 1 失败
  （`tests/dva-editor.no` rc=133，既有）；main 35/35（含新增
  `tests/main-status-bar.no`）；`tests/logic` ALL TESTS PASSED；
  `no vet src/` 11 错全在未触碰文件（`src/pm-lo.no` / `src/pm-up.no` /
  `src/pushmod*.no`），`src/components.no` + `src/cmp-scene.no` 0 错
  （6 条既有 overflow warning），两个新测试 0 错；`make test` 的失败全部
  来自工作区里既有的、与本阶段无关的改动——`src/mir` 3 个
  （`TestBorrowedEnumPayloadAliasIsCloned` / `TestNoReleaseWithoutARetain`
  / `TestLowerHIRControlFlow`，自包含的内联源码用例）+ `parser/dump` 的
  `TestS1RawCondFixturesAreExercised`（本阶段没有改任何 `.go` / `src/`）。
  `dist/` 已清回仅四个 shim 产物。
- 本轮记一个**几何常量坑**：状态条是细条（高固定 `CS-BTN-H = 4000`，
  不是 `2*CS-PAD + ...`），文字走 `cs-emit-text-left` 的垂直居中，
  所以文字 y = `y + (4000-2400)/2 = y + 800`，不是行顶。详见
  `ARCHITECTURE.md` §5.58。

## 验收记录（阶段62：命令式消息流 message-scroller）

- 补齐内容：`src/components.no` 新增 `ms-*` 段——消息池 `MS-MSG []str` /
  `MS-AUTH []str`（扁平只增）+ 每句柄 `MS-SBASE []i64` / `MS-N []i64`
  （随 `cmp-alloc` 长），「输入中」走 `CMP-VALUE`（0 / 1，负数归 0）；
  `ms-pad` / `ms-gap` 两个几何常量 + `ms-count` / `ms-text` / `ms-author` /
  `ms-add` / `ms-set-text` / `ms-set-author` / `ms-clear`（连输入中一起清）/
  `ms-typing` / `ms-set-typing`，写操作先查 `F-DISABLED`。
  `src/cmp-scene.no` 把它从 `cs-is-container` 白名单里拿掉（消息是数据
  不是视觉子节点），`cs-measure` 新增分支（宽 = `2*CS-PAD +
  max(最长作者, 最长正文)`，下限 `CS-MIN-LEAF-W`；高 = `2*CS-PAD +
  N*2*CS-LINE-H + (N-1)*CS-SEP-H +（输入中 ? CS-SEP-H + CS-LINE-H : 0）`，
  下限 `CS-BTN-H`），`cs-paint-message-scroller` 画 FIELD 底 + 作者 MUTED +
  正文 FG + 条间 TRACK 分隔线，输入中时末尾再补一条分隔线 + 「typing...」
  ACCENT，`cs-paint-leaf` 加一行路由
- 测试：`tests/cmp-message-scroller.no` 纯逻辑 63 项断言全绿（默认 /
  消息池 / 改写 / 输入中 / 多句柄隔离 / disabled / 测算 / 渲染）；
  `tests/main-message-scroller.no` 窗口 demo（`a` 追加消息 / `t` 切换输入中 /
  `c` 清空 / `r` 重建 / `d` 切换 disabled），收尾重建默认两条，按
  `cs-rect(ms)` 反推作者行 / 正文行 / 分隔线坐标逐项核对，实测
  `bye frames=900 keys=0 clicks=0 messages=0 typing=0 w=53600 h=12100`
  + `message-scroller render OK` + `scene OK`
- 回归（2026-11-23 实测）：非 main 70 个文件 → 69 通过 / 1 失败
  （`tests/dva-editor.no` rc=133，既有）；main 34/34（含新增
  `tests/main-message-scroller.no`）；`tests/logic` ALL TESTS PASSED；
  `no vet src/` 11 错全在未触碰文件（`src/pm-lo.no` / `src/pm-up.no` /
  `src/pushmod*.no`），`src/components.no` + `src/cmp-scene.no` 0 错
  （6 条既有 overflow warning），两个新测试 0 错；`make test` 仅既有
  `TestS1RawCondFixturesAreExercised`。`dist/` 已清回仅四个 shim 产物。
- 本轮补掉两个**状态一致性**坑：`ms-clear` 必须连「输入中」一起清
  （否则清空后仍画一行 typing，高度也不回落）；`ms-set-typing` 的夹紧
  要 `(v > 0) -> 1` / `(v <= 0) -> 0`，写成 `(v != 0) -> 1` 会把负数
  当成打开。详见 `ARCHITECTURE.md` §5.57。

## 验收记录（阶段61：命令式对象检查器 inspector）

- 补齐内容：`src/components.no` 新增 `in-*` 段——目标名走 `CMP-TEXT`（同
  group-box 的标题），字段池 `IN-LAB []str` / `IN-VAL []str`（扁平只增）+
  每句柄 `IN-SBASE []i64` / `IN-N []i64`（随 `cmp-alloc` 长）；`in-pad` /
  `in-marker-w` / `in-gap` 三个几何常量 + `in-target` / `in-set-target` /
  `in-count` / `in-label` / `in-value` / `in-add` / `in-set-label` /
  `in-set-value` / `in-clear`，写操作先查 `F-DISABLED`。
  `src/cmp-scene.no` 把它从 `cs-is-container` 白名单里拿掉（字段是数据
  不是视觉子节点），`cs-measure` 新增分支（宽 = `2*CS-PAD + 标记条 800 +
  间隙 800 + max(目标名宽, 最长标签 + 间隙 + 最长值)`，下限
  `CS-MIN-LEAF-W`；高 = `2*CS-PAD + 目标行 CS-LINE-H + N*CS-LINE-H +
  (N-1)*CS-SEP-H`，下限 `CS-BTN-H`），`cs-paint-inspector` 画 FIELD 底 +
  目标行「ACCENT 标记条 + FG 目标名」+ 字段行「MUTED 标签 + FG 值」+
  行间 TRACK 分隔线，`cs-paint-leaf` 加一行路由
- 测试：`tests/cmp-inspector.no` 纯逻辑 67 项断言全绿（默认 / 目标名 /
  字段池 / 改写 / 多句柄隔离 / disabled / 测算 / 渲染）；
  `tests/main-inspector.no` 窗口 demo（`a` 追加字段 / `t` 换目标名 /
  `e` 清空字段 / `r` 重建 / `d` 切换 disabled），收尾重建默认，按
  `cs-rect(ins)` 反推标记条 / 目标 / 字段 / 分隔线坐标逐项核对，实测
  `bye frames=900 keys=0 clicks=0 target=abcdefghij fields=0 w=53600
  h=12200` + `inspector render OK` + `scene OK`
- 回归（2026-11-23 实测）：非 main 69 个文件 → 68 通过 / 1 失败
  （`tests/dva-editor.no` rc=133，既有）；main 33/33（含新增
  `tests/main-inspector.no`）；`tests/logic` ALL TESTS PASSED；
  `no vet src/` 11 错全在未触碰文件（`src/pm-lo.no` / `src/pm-up.no` /
  `src/pushmod*.no`），`src/components.no` + `src/cmp-scene.no` 0 错
  （6 条既有 overflow warning），两个新测试 0 错；`make test` 仅既有
  `TestS1RawCondFixturesAreExercised`。`dist/` 已清回仅四个 shim 产物。
- 本轮补掉一个**测量口径**坑：`cs-text-count()` 数整棵场景树，窗口 demo
  里除了检查器自己的文本还有 title / hint / stat / stat2 四条标签，
  断言总数必须算上（11 / 5），不是 7 / 1。详见 `ARCHITECTURE.md` §5.56。

## 验收记录（阶段60：命令式历史条目 history）

- 补齐内容：`src/components.no` 新增 `hst-*` 段——扁平只增条目池
  `HST-ENTRY []str` + 每句柄 `HST-SBASE []i64` / `HST-N []i64`（随
  `cmp-alloc` 长），当前下标走 `CMP-VALUE`（`hst-index` 越界回落 0）；
  `hst-pad` / `hst-marker-w` / `hst-gap` 三个几何常量 + `hst-count` /
  `hst-entry` / `hst-add`（返回新下标，disabled 时 -1）/ `hst-set-entry` /
  `hst-index` / `hst-set-index` / `hst-jump` / `hst-back` / `hst-forward` /
  `hst-clear`，写操作先查 `F-DISABLED`；`hst-back` / `hst-forward`
  夹紧在 `[0, n-1]` 不环绕（历史不是循环的，与 carousel 语义不同）。
  `src/cmp-scene.no` 把它从 `cs-is-container` 白名单里拿掉（条目是数据
  不是视觉子节点），`cs-measure` 新增分支（宽 = `2*CS-PAD + 标记条 800 +
  间隙 800 + 最长条目文案`，下限 `CS-MIN-LEAF-W`；高 = `2*CS-PAD +
  N*CS-LINE-H + (N-1)*CS-SEP-H`，下限 `CS-BTN-H`），`cs-paint-history`
  画 FIELD 底 + 当前行 ACCENT 标记条 + FG 文本、其余行 TRACK 标记条 +
  MUTED 文本、行间 TRACK 分隔线，`cs-paint-leaf` 加一行路由
- 测试：`tests/cmp-history.no` 纯逻辑 72 项断言全绿（默认 / 条目池 /
  改写与下标 / 多句柄隔离 / disabled / 测算 / 渲染）；
  `tests/main-history.no` 窗口 demo（`a` 追加 / `b` 后退 / `f` 前进 /
  `j` 跳第 0 条 / `r` 重建 / `d` 切换 disabled），收尾重建默认三条，
  按 `cs-rect(hs)` 反推标记条 / 文本 / 分隔线坐标逐项核对，实测
  `bye frames=900 keys=0 clicks=0 entries=3 index=2 w=53600 h=9800`
  + `history render OK` + `scene OK`
- 回归（2026-11-23 实测）：非 main 68 个文件 → 67 通过 / 1 失败
  （`tests/dva-editor.no` rc=133，既有）；main 32/32（含新增
  `tests/main-history.no`）；`tests/logic` ALL TESTS PASSED；
  `no vet src/` 11 错全在未触碰文件（`src/pm-lo.no` / `src/pm-up.no` /
  `src/pushmod*.no`），`src/components.no` + `src/cmp-scene.no` 0 错
  （6 条既有 overflow warning），两个新测试 0 错；`make test` 仅既有
  `TestS1RawCondFixturesAreExercised`。`dist/` 已清回仅四个 shim 产物。
- 本轮补掉一个**静默失效**坑：`ct-set` 只写 `i < a.len()` 的槽，
  `HST-SBASE` / `HST-N` 用 `with-len(0)` 声明后必须在 `cmp-alloc` 里
  `.push(0)`，否则条数永远 0、`hst-add` 返回值也错（首轮 72 项里 40 项
  因此挂掉）。详见 `ARCHITECTURE.md` §5.55。

## 验收记录（阶段57：命令式走马灯 carousel）

立项理由：`src/components-catalog.md` 第 64 行写着 `C-CAROUSEL` 的能力是
「slides, current」，但命令式侧只有一个 `cmp-carousel()` 构造函数——幻灯片 /
当前张全都没有 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时走
通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 54 的 skeleton / 阶段 55 的
description-list / 阶段 56 的 accordion）。幻灯片是**数据**不是视觉子节点
（同 `C-PAGINATION` / `C-SELECT` / `C-TAB` / `C-DESCRIPTION-LIST` /
`C-ACCORDION` 一路），阶段57 补。

组件层（`src/components.no`）：新增 `cr-*` 段。扁平池
`CR-SLIDE []str`（幻灯片文案）+ 每句柄 `CR-SBASE []i64` / `CR-N []i64`
（随 `cmp-alloc` 长）；当前张走 `CMP-VALUE`（`cr-current` 越界回落 0）。
公开 `cr-pad` / `cr-arrow-w` / `cr-gap` / `cr-dot-w` / `cr-dot-gap` /
`cr-count` / `cr-slide` / `cr-add`（返回新下标，disabled 时 -1）/
`cr-set-slide` / `cr-current` / `cr-set-current` / `cr-select` / `cr-next` /
`cr-prev` / `cr-clear`。写操作先查 `F-DISABLED`；越界下标一律空操作。
几何常量与 `cmp-scene.no` 同源（抄字面量）：`cr-pad()=1200`、
`cr-arrow-w()=800`、`cr-gap()=800`、`cr-dot-w()=800`、`cr-dot-gap()=800`。

渲染层（`src/cmp-scene.no`）：① **把 `C-CAROUSEL` 从 `cs-is-container`
白名单里拿掉**；② `cs-measure` 新增分支：宽 = `2*CS-PAD + 2*箭头 + 2*间隙 +
最长幻灯片文案`（下限 `CS-MIN-LEAF-W`），高 = `2*CS-PAD + CS-BTN-H +
CS-SEP-H + CS-LINE-H` = 8900；③ `cs-paint-carousel` 画 FIELD 底 + 上带
「`<` 当前幻灯片 `>`」（无幻灯片时不画箭头；到头 / 到尾对应箭头转
`CS-TH-MUTED`）+ `CS-SEP-H` 的 TRACK 分隔线 + 下带一行圆点（当前点
ACCENT、其余 TRACK）；④ `cs-paint-leaf` 一行路由。`cmp-set-sw/sh` 覆盖不受
影响。

验收：`tests/cmp-carousel.no` 70 项断言全绿（默认 / 幻灯片池 / 改写 + 当前张
读写 / 多句柄隔离 / disabled / 测算 / 渲染）；`tests/main-carousel.no` 窗口
demo 900 帧 `bye frames=900 keys=0 clicks=0 slides=3 current=2 w=53600
h=8900` + `carousel render OK` + `scene OK`（`a` 追加幻灯片 / `n` 下一张 /
`p` 上一张 / `s` 回首张 / `r` 重建 / `d` 切换 disabled，收尾重建已知三张并
按 `cs-rect` 反推坐标逐项核对，再翻到末张复核右箭头转 MUTED / `gamma` /
`dot2`）。

坑三条：① **`->` 链不是互斥的** —— `cr-prev` 一开始写成
`(i <= 0) -> { i = n-1 }` 后接 `(i > 0) -> { i = i-1 }`，前一支改了 `i` 后
后一支会重新求值并再改一次，`t22` / `t23` 直接挂；改成
`i = cr-current(h) - 1` 再单独一支 `(i < 0) -> { i = n-1 }` 才对。②
**`cs-paint` 不清场景** —— 同一棵树上连续 `cs-layout` + `cs-paint` 两次，
场景是**累加**的，第二次断言会命中第一次的旧指令；测试里翻状态后必须先
`cs-clear()`。③ **空池别画箭头** —— 初稿无条件画 `<` / `>`，空走马灯也有
两条文本，`t69`（空池文本 0 条）挂；加 `(n > 0)` _guard 后空池只剩底色。

回归（2026-11-23 实测）：非 main 65 个文件 → 64 通过 / 1 失败
（`tests/dva-editor.no` rc=133，既有）；main 29/29；`tests/logic` ALL TESTS
PASSED；`no vet` 17 错全在未触碰文件；`make test` 仅既有
`TestS1RawCondFixturesAreExercised`；`dist/` 仅四个 shim 产物。



立项理由：`src/components-catalog.md` 第 63 行写着 `C-ACCORDION` 的能力是
「sections, expanded」，但命令式侧只有一个 `cmp-accordion()` 构造函数——组数 /
组标题 / 展开态 / 正文行全都没有 API，而且它原本在 `cs-is-container` 白名单里，
没有子节点时走通用兜底画成一个 0×0 的 FIELD 矩形（同阶段 54 的 skeleton /
阶段 55 的 description-list）。组是**数据**不是视觉子节点（同 `C-PAGINATION` /
`C-SELECT` / `C-TAB` / `C-DESCRIPTION-LIST` 一路），阶段56 补。

组件层（`src/components.no`）：新增 `ac-*` 段。扁平池
`AC-TITLE []str`（组标题）+ `AC-BODY []str`（组内正文行，跨组连续）+
`AC-EXP []i64`（展开标志，与 `AC-TITLE` 同下标，1 展开 / 0 收起）+
`AC-BBASE []i64` / `AC-BN []i64`（每组正文基址 / 行数）+ 每句柄
`AC-SBASE []i64` / `AC-N []i64`（组基址 / 组数，随 `cmp-alloc` 长）。公开
`ac-pad` / `ac-head-h` / `ac-glyph-w` / `ac-gap` / `ac-count` / `ac-title` /
`ac-body-count` / `ac-body-line` / `ac-expanded` / `ac-open-count` / `ac-add` /
`ac-add-open` / `ac-add-body` / `ac-set-title` / `ac-set-expanded` / `ac-expand` /
`ac-collapse` / `ac-toggle` / `ac-clear`。写操作先查 `F-DISABLED`；越界下标一律
空操作（读返回空串 / 0）。几何常量与 `cmp-scene.no` 同源（组件模块不能 import
渲染层，抄字面量）：`ac-pad()=1200`、`ac-head-h()=4000`、`ac-glyph-w()=800`、
`ac-gap()=800`。`ac-add` 沿用阶段55 的「先读后补种」：空句柄先把
`AC-SBASE` 补种到 `AC-TITLE.len()`，再 push 组。

渲染层（`src/cmp-scene.no`）：① **把 `C-ACCORDION` 从 `cs-is-container`
白名单里拿掉**（同阶段55 理由）；② `cs-measure` 新增分支：宽 =
`2*CS-PAD + 800 + 800 + 标题列`（标题列取最长「组标题 / 展开组正文行」，下限
6400），高 = `2*CS-PAD + Σ组头 4000 + 展开组正文行*CS-LINE-H + 组间分隔线
CS-SEP-H`，下限 `CS-BTN-H`；③ `cs-paint-accordion` 画 FIELD 底 + 每组「展开符
（收起 `'>'` / 展开 `'-'`，ACCENT）+ 标题（FG）」+ 展开组的正文行（MUTED）+
组间 TRACK 分隔线；④ `cs-paint-leaf` 一行路由。`cmp-set-sw/sh` 覆盖不受影响。

验收：`tests/cmp-accordion.no` 74 项断言全绿（默认 / 组池 / 改写 + 切换 /
多句柄隔离 / disabled / 测算 / 渲染）；`tests/main-accordion.no` 窗口 demo
900 帧 `bye frames=900 keys=0 clicks=0 sections=3 open=1 w=53600 h=17000` +
`accordion render OK` + `scene OK`（`a` 追加收起组 / `o` 追加展开组 / `b` 末组
加正文 / `t` 切换第 0 组 / `n` 轮转切换 / `r` 重建 / `d` 切换 disabled，收尾
重建已知三组并按 `cs-rect` 反推坐标逐组核对展开符 / 标题 / 正文 / 分隔线）。

坑三条：① **演示里的辅助函数必须放模块级** —— `ac-build-default` 一开始写在
`(ok == 0) -> { ... }` 块里，编译期直接报 `'ac-build-default' is not defined`
（nolang 不允许块内定义函数）；把它提到模块级并把句柄改成入参
`(h i64)` 后通过。② **构建失败时旧二进制会骗人** —— 那次构建 5 错，但
`dist/_probe` 还是上一轮 `tests/cmp-accordion.no` 的产物，于是运行照样
`rc=0` + `ALL ACCORDION TESTS PASSED`；判断 demo 是否真的通过必须先看
`Build successful`，不能只看运行输出。③ **正文池扁平跨组连续** ——
`AC-BODY` 是所有组共享的一条池，`AC-BBASE[i]` 记录第 i 组的起始下标，
`AC-BN[i]` 记录行数；`ac-add-body` 只 push 文本并给当前组计数 +1，
`ac-body-line` 用 `AC-BBASE[si] + j` 取行，跟 `dl-*` 的「同下标」模型不同，
写测试断言时别按 `AC-TITLE` 的下标去索引正文。

回归（2026-11-23 实测）：非 main 64 个文件 → 63 通过 / 1 失败
（`tests/dva-editor.no` rc=133，既有）；main 28/28；`tests/logic` ALL TESTS
PASSED；`no vet` 17 错全在未触碰文件；`make test` 仅既有
`TestS1RawCondFixturesAreExercised`；`dist/` 仅四个 shim 产物。



立项理由：`src/components-catalog.md` 第 68 行写着 `C-DESCRIPTION-LIST` 的
能力是「pairs」，但命令式侧只有一个 `cmp-description-list()` 构造函数——没有
任何行 API，而且它原本在 `cs-is-container` 白名单里，没有子节点时走通用兜底，
画成一个 0×0 的 FIELD 矩形（同阶段 54 的 skeleton）。阶段55 补。

组件层（`src/components.no`）：新增 `dl-*` 段。槽位是
`DL-LAB []str`（标签，扁平只增）+ `DL-VAL []str`（值，与 `DL-LAB` 同下标）+
`DL-SBASE []i64` / `DL-N []i64`（每句柄行基址 / 行数，随 `cmp-alloc` 长）。公开
`dl-pad` / `dl-lab-w` / `dl-gap` / `dl-val-min` / `dl-count` / `dl-label` /
`dl-value` / `dl-add` / `dl-set-label` / `dl-set-value` / `dl-clear`。写操作先
查 `F-DISABLED`；越界下标一律空操作（读返回空串）。几何常量与 `cmp-scene.no`
同源（组件模块不能 import 渲染层，抄字面量）：`dl-pad()=1200`、
`dl-lab-w()=12000`、`dl-gap()=800`、`dl-val-min()=6400`。

渲染层（`src/cmp-scene.no`）：① **把 `C-DESCRIPTION-LIST` 从
`cs-is-container` 白名单里拿掉** —— 行是数据不是视觉子节点（同阶段 43 的
`C-PAGINATION` / `C-SELECT` / `C-TAB` 一路），留在白名单里会让「给描述列表挂
真子节点」和「虚拟行数据」两套语义打架，且没挂子节点时画成 0×0 矩形；②
`cs-measure` 新增分支：宽 = `2*CS-PAD + 12000 + 800 + 值列`（值列取最长值、
下限 6400），高 = `2*CS-PAD + N*CS-LINE-H + (N-1)*CS-SEP-H`，下限
`CS-BTN-H`；③ `cs-paint-description-list` 画 FIELD 底 + N 行「左标签
MUTED / 右值 FG 右对齐」+ 行间 TRACK 分隔线（标签列固定
`dl-lab-w()`，值列右对齐到面板右缘内边距）；④ `cs-paint-leaf` 一行路由。
`cmp-set-sw/sh` 覆盖不受影响（override 在链尾、链后检查）。

验收：`tests/cmp-description-list.no` 64 项断言全绿（默认 / 行池 / 多句柄
隔离 / disabled / 测算 / 渲染）；`tests/main-description-list.no` 窗口 demo
900 帧 `bye frames=900 keys=0 clicks=0 rows=3 w=53600 h=9800` +
`description-list render OK` + `scene OK`（`a` 追加 / `c` 清空 / `r` 重建 /
`v` 改写首行 / `d` 切换 disabled，收尾重建已知三行并按 `cs-rect` 反推坐标
逐行核对文本与配色）。

回归（2026-11-23 实测）：非 main 63 个文件 → 62 通过 / 1 失败
（`tests/dva-editor.no` rc=133，既有）；main 27/27；`tests/logic` ALL TESTS
PASSED；`no vet` 17 错全在未触碰文件；`make test` 仅既有
`TestS1RawCondFixturesAreExercised`；`dist/` 仅四个 shim 产物。

坑两条：① **行基址必须「先读后补种」** —— `dl-add` 先读 `DL-SBASE`，再用
`(n == 0) -> { b = DL-LAB.len() }` 把空句柄的基址补种到池尾；漏掉补种，
新行会写进别的句柄的行区间（`dl-count` 看着对、`dl-label` 读出别的句柄的
文本）。`dl-clear` 只把 `DL-SBASE` 归零、不清池，所以清空后再加必须重新
补种。② **`[]str` 行池不能走 `ct-get` / `ct-set`** —— `DL-LAB` / `DL-VAL`
必须用 `ed-arr-get-s` / `ed-arr-set-s`；`DL-SBASE` / `DL-N` 是 `[]i64`，才走
`ct-get` / `ct-set`。混用会直接报 `cannot assign i64 value to str variable`。



立项理由：`src/components-catalog.md` 第 71 行写着 `C-DIFF` 的能力是「old, new,
hunks」，但命令式侧只有一个 `cmp-diff()` 构造函数——old / new 都没有 API，hunks
无从读出，渲染还落在 `cs-paint-leaf` 的通用 `rect + text` 兜底里。阶段49 补。

组件层（`src/components.no`）：新增 `df-*` 段。槽位沿用 `CMP-TEXT` = old、
`CMP-TEXT2` = new；`df-old` / `df-set-old` / `df-new` / `df-set-new`（写操作先查
`F-DISABLED`）。行级读取 `df-rows` / `df-row-op`（0 上下文 / 1 新增 / 2 删除）/
`df-row-text` / `df-row-old-no` / `df-row-new-no`；统计 `df-hunks` /
`df-hunk-start` / `df-count-add` / `df-count-del` / `df-max-len` / `df-summary`
（形如 `'+1 -1'`）。算法是真的 diff：`df-split` 按 `'\n'` 切行、`df-lcs` 动态规划
求最长公共子序列、`df-backtrack` 回溯成行；结果缓存在模块级 `DF-CACHE-*`
（句柄 + old + new 三者一致才复用，否则重算）。

渲染层（`src/cmp-scene.no`）：`cs-paint-diff`（字段底 `CS-TH-FIELD` + 双列行号槽
（旧号右对齐到 `x+pad+gutter-char-w`、新号右对齐到 `x+pad+gutter`）+ 行级 glyph
（上下文空格 / `'+'` / `'-'`）+ 文本，颜色按行级别：上下文 `CS-TH-FG` / 新增
`CS-TH-OK` / 删除 `CS-TH-DANGER`）；`cs-measure` 的兜底分支给 intrinsic
（宽 = 左右内边距 + 行号槽 + 最长行 × 字宽，夹到 `CS-MIN-LEAF-W`；高 = 上下内边距
+ 行数 × 行高——同 `C-HIGHLIGHTER` 的理由：那里才有句柄 `h`，才读得到
`df-rows` / `df-max-len`）；`cs-paint-leaf` 加一行路由。**不新增节点种类**：
`C-DIFF` 仍是叶子。

`tests/cmp-diff.no`（67 项断言全绿）：构造默认 12 项 / 典型替换 18 项 / 纯新增 /
纯删除 / 全等 / 双 hunk / 空 old 19 项 / disabled 4 项 / 测算 3 项 / 渲染 11 项。

窗口 demo（`tests/main-diff.no`）：`cmp-diff()` + 三组样例（`alpha/beta/gamma`
→ `alpha/BETA/gamma`；`one..four` → `one/2/three/4`；空 → `hello/world`）；点击
diff 块循环样例，键盘 `0` / `1` / `2` 选样例、`r` 新旧互换、`q` / ESC 退出；
900 帧 `bye frames=900 keys=0 clicks=0 rows=4 hunks=1 +1 -1` + `diff render OK`、
exit 0。

坑三条：① **`CMP-TEXT[h]` / `CMP-TEXT2[h]` 返回 `?str`**，不能直接赋给 `str`
变量（`cannot assign ?str value to str variable`），要用 `cmp-text(h)` /
`cmp-text2(h)`；② **逗号不是语句分隔符**——`df-build(h), n = DF-CACHE-ROWS`
能编译但 `df-build` 根本没跑（`df-rows` 恒为 0），必须拆成两行；
③ **局部 `str` 变量在 `!!` 里被 guard 反复改写后 `push` 进 `[]str` 会 SIGTRAP**
（`out.push(cur)` 直接 rc=133）——改成不累积字符串、直接 `slice-bytes(start, end)`
取切片push 就正常；同类的还有 `dp[idx] = v` 直写局部数组，要用 `ct-set`。

## 验收记录（阶段48：命令式代码 / 主题 highlighter / theme）

立项理由：`src/components-catalog.md` 第 72 行给 `C-HIGHLIGHTER` 承诺
「code, language」、第 80 行给 `C-THEME` 承诺「palette, size, mode」，但命令式侧
两者都只有一个构造函数——代码 / 语言 / 缩进、主题名 / 模式 / 密度 / 强调色都没有
API，渲染还落在 `cs-paint-leaf` 的通用 `rect + text` 兜底里。阶段45 的
`C-BUBBLE` / 阶段46 的 `C-ATTACHMENT` / 阶段47 的 `C-COLOR-PICKER` 用的是同一个
理由（`cs-leaf-size` 只收 `(kind, tlen)`，没有句柄）。

改动（`src/components.no`）：新增一段代码 / 主题。highlighter 用 `CMP-TEXT` =
代码、`TEXT2` = 语言、`VALUE` = 缩进（每级空格数，构造默认 4），配
`hl-code` / `hl-set-code` / `hl-lang` / `hl-set-lang` / `hl-tab` / `hl-set-tab`
（夹 0..8）+ 行几何 `hl-lines` / `hl-line-start` / `hl-line-len-b` / `hl-line`
（越界行号夹到最后一行）/ `hl-expand-len`（tab 折算成 `hl-tab` 个空格）/
`hl-max-len`；theme 用 `CMP-TEXT` = 名字、`VALUE` = 模式（0 亮 / 1 暗）、
`VALUE2` = 密度（0 紧凑 / 1 标准 / 2 宽松）、`CMP-COLOR` = 强调色，配
`th-name` / `th-set-name` / `th-mode` / `th-set-mode`（夹 0..1）/
`th-density` / `th-set-density`（夹 0..2）/ `th-accent` / `th-set-accent` /
`th-swatch`（按密度 3600 / 4800 / 6000）/ `th-mode-name` / `th-bg` / `th-fg` /
`th-muted` / `th-swatch-color` / `th-swatch-label`。写操作一律先查 `F-DISABLED`。

渲染层（`src/cmp-scene.no`）：`cs-paint-highlighter`（字段底 `CS-TH-FIELD` +
右对齐行号槽 + 逐 token 着色 + 右端语言列）、`cs-paint-theme`（字段底 + 名字 /
右对齐模式 + 四块色板 + 标签）；`cs-measure` 的兜底分支给两者加 intrinsic
（前者 = 左右内边距 + 行号槽 + 最长行（tab 折算）+ 可选语言列，高 = 上下内边距 +
行数 × 行高；后者 = 左右内边距 + 4 块色板 + 3 个间隙，高 = 上下内边距 + 标题行 +
间隙 + 色板 + 间隙 + 标签行，都夹到 `CS-MIN-LEAF-W`）；`cs-paint-leaf` 加两行
路由。**不新增节点种类**：两者都仍是叶子。**行几何与着色都是复用**：行切分照抄
阶段39 的 `ta-line-*` 算法（`slice-bytes` + `'\n'` 计数），着色直接调阶段38 的
`ed-lex-line`（关键字 accent / 字符串 OK / 注释 muted / 数字 `ED-C-NUM`），
没有新造 tokenizer。

`tests/cmp-code.no`（72 项断言全绿）：highlighter 构造默认 7 项 / 多行切分 6 项 /
缩进折算 6 项 / 语言 + disabled 4 项 / 测算 3 项 / 渲染 6 项；theme 默认 + API
14 项 / 写 + 夹紧 + disabled 14 项 / 测算 3 项 / 渲染 9 项。

窗口 demo（`tests/main-code.no`）：`cmp-highlighter('let x = 1\nfn add(a i64)
(r i64) {\n\tr = a + x ; add\n}')` + `hl-set-lang(hc, 'nolang')` +
`cmp-theme()`（名字 `midnight`）；点击代码块循环缩进（4→2→8→4）、点击主题卡切
亮 / 暗模式，键盘 `c` / `m` / `d`（密度循环）同效、`q` / ESC 退出；900 帧
`bye frames=900 keys=0 clicks=0 lines=4 max=23 tab=4 theme="midnight"
mode=light den=1` + `code render OK`、exit 0。

坑两条：① **`slice-bytes(start, end)` 的第二个参数是结束下标、不是长度**——
`hl-line` 一开始写成 `slice-bytes(b, hl-line-len-b(h, l))`，会把行多切掉一截；
按 `ta-line-text` 的用法改成 `slice-bytes(b, ct-add(b, hl-line-len-b(h, l)))`
才对；② **插值里不能放函数调用**——探针里 `print('kind={cmp-kind(HC)}')` 直接
报 `unsupported construct in MIR backend: interp: unresolved format field
<call>`，必须先赋值给临时变量再插值。

## 验收记录（阶段47：命令式输入族 color-picker / date-picker）

立项理由：`src/components-catalog.md` 第 25 / 26 行分别写着 `C-COLOR-PICKER`
的能力是「hue, hex」、`C-DATE-PICKER` 是「year, month, day」，但命令式侧两者都
只有一个构造函数——hue / 十六进制 / 年月日都没有 API，渲染还落在 `cs-paint-leaf`
的通用 `rect + text` 兜底里。阶段44 的 `C-ALERT` / 阶段45 的 `C-SPEECH` /
阶段46 的 `C-ATTACHMENT` 用的是同一个理由（`cs-leaf-size` 只收 `(kind, tlen)`，
没有句柄）。

改动（`src/components.no`）：新增一段输入族。color-picker 用 `CMP-COLOR` =
打包色（0xRRGGBBAA）、`CMP-VALUE` = hue，配 `cp-color` / `cp-red` / `cp-green` /
`cp-blue` / `cp-alpha` + 四个 `cp-set-*`（写任一通道都按新 RGB 重算 hue）+
`cp-hue` / `cp-set-hue`（固定 S=191/255、V=235/255 正算 RGB，hue 夹 0..360）+
`cp-hue-of`（RGB 反算 hue，按 max 通道分三路，负差用 `base - 60*|q|/d` 避免
`ct-sub` 的截断方向坑）+ `cp-hex`（出「#RRGGBB」）；date-picker 用
`CMP-VALUE` / `VALUE2` / `VALUE3` = 年 / 月 / 日，配 `dp-year` / `dp-month` /
`dp-day` + 四个 `dp-set-*` + `dp-set-date`（写月 / 年按当月天数重夹日）+
`dp-leap` / `dp-days` / `dp-next-month`（12 月回绕到 1 月，走 `dp-set-month`
所以同样受 `F-DISABLED` 约束）、`dp-label`（出「YYYY-MM-DD」）。写操作一律先查
`F-DISABLED`。

渲染层（`src/cmp-scene.no`）：`cs-paint-color-picker`（左色板方块 32px + 内边距
12px + 间隙 8px + 「#RRGGBB」+ 间隙 + hue 数字 muted）、`cs-paint-date-picker`
（字段底 `CS-TH-FIELD` + 「YYYY-MM-DD」）；`cs-measure` 的兜底分支给两者加
intrinsic（前者 = 内边距*2 + 色板 + 间隙 + hex 宽 + 间隙 + hue 数字宽，后者 =
文本宽 + 内边距*2，都夹到 `CS-MIN-LEAF-W`）；`cs-paint-leaf` 加两行路由。
**不新增节点种类**：两者都仍是叶子。

`tests/cmp-picker.no`（50 项断言全绿）：color-picker API 5 项 / hue→RGB 6 项 /
RGB→hue 7 项 / 单通道写 6 项 / 几何常量 1 项 / 测算 1 项 / 渲染 3 项；
date-picker API 3 项 / 闰年 1 项 / 当月天数 4 项 / 写夹紧 7 项 / disabled 1 项 /
测算 1 项 / 渲染 2 项。

窗口 demo（`tests/main-picker.no`）：`cmp-color-picker()`（hue 213）+
`cmp-date-picker()`（2026-11-21）；点击取色器循环 hue（213→0→120→240→213）、
点击日期翻下一个月，键盘 `o` / `d` 同效、`y` 切年 2026↔2024、`q` / ESC 退出；
900 帧 `bye frames=900 keys=0 clicks=0 hex=#3BD9EB hue=213 date=2026-11-21`
+ `picker render OK`、exit 0。

坑两条：① **`;` 是行注释不是语句分隔符**——`cp-hsv` 的六分支 if-group 一开始写成
`-> { r = ct-add(c, m); g = ct-add(x, m) }`，闭合 `}` 被注释掉，后面所有定义都被
解析成它的嵌套块，一次报 130 条 `<name> is not defined`；② **`str[i]` 读出来是
`char`**，`s.push-str(CP-HEX-DIGITS[i])` 在 codegen 报
`builtin str-push-bytes: bad source type i32`，要改 `s.push(...)`。

## 验收记录（阶段46：命令式元数据族 attachment / clipboard / index-path）

立项理由：`src/components-catalog.md` 第 58 / 73 / 86 行分别写着 `C-ATTACHMENT`
的能力是「name, size」、`C-CLIPBOARD` 是「content」、`C-INDEX-PATH` 是
「path segments」，但命令式侧三者都只有一个构造函数——name / size / content /
段池都没有 API，渲染还落在 `cs-paint-leaf` 的通用 `rect + text` 兜底里。

改动（`src/components.no`）：新增一段元数据族。attachment 用 `CMP-TEXT` = 文件名、
`CMP-VALUE` = 字节数，配 `att-name` / `att-set-name` / `att-size` / `att-set-size`
（负数夹到 0）/ `att-size-text`（1024 进位出「12 B」/「2 KB」/「1 MB」）；
clipboard 用 `CMP-TEXT` = 内容，配 `clip-content` / `clip-set-content` /
`clip-len`；index-path 新增扁平段池 `IP-SEG` + 每句柄基址 `IP-SBASE` / 段数
`IP-SN`（同 `INP-SG` / `CB-MLIST` 段池思路，随 `cmp-alloc` 一起长），配
`ip-count` / `ip-seg` / `ip-add-seg` / `ip-clear` / `ip-sep`。写操作一律先查
`F-DISABLED`。

渲染层（`src/cmp-scene.no`）：`cs-paint-attachment`（左图标方块 32px + 文件名 +
右端尺寸文案 muted）、`cs-paint-clipboard`（字段底 `CS-TH-FIELD` + 内容 +
右端 24px 复制方块）、`cs-paint-index-path`（各段 + 「 / 」分隔符 muted）；
`cs-leaf-size` 给 `C-CLIPBOARD` 加 intrinsic（宽 = 文本宽 + 左右内边距 + 间隙 +
复制方块），`cs-measure` 的兜底分支给 `C-ATTACHMENT` / `C-INDEX-PATH` 加
（前者要读 `att-size-text`，后者要读段池——同 `C-ALERT` / `C-SPEECH` 的理由：
`cs-leaf-size` 只收 `(kind, tlen)`，没有句柄）；`cs-paint-leaf` 加三行路由。
**不新增节点种类**：三者都仍是叶子。

`tests/cmp-meta.no`（46 项断言全绿）：attachment API 8 项 / 尺寸文案 5 项 /
测算 3 项 / 渲染 3 项；clipboard API 7 项 / 测算 1 项 / 渲染 3 项；
index-path 段池 10 项 / 测算 1 项 / 渲染 5 项。

窗口 demo（`tests/main-meta.no`）：`cmp-attachment('report.pdf')` + `cmp-clipboard()`
+ `cmp-index-path()`（三段）；点击附件循环尺寸文案、点击剪贴板开关内容、点击路径条
加段 / 清空，键盘 `a` / `c` / `i` / `x` 同效、`q` / ESC 退出；900 帧
`bye frames=900 keys=0 clicks=0 att-size=2048 clip-len=20 ip-segs=3`
+ `meta render OK`、exit 0。

坑一条：**模块级变量的类型按首次赋值定死**——`clen = clip-content(cl)` 之后再
`clen = clen.len()` 不会变成整数，`print('...{clen}...')` 会打出 19 个 NUL 字节
（长度值被当成字符串内容）。要么换个新名字，要么直接 `clip-len(cl)`。

## 验收记录（阶段45：命令式会话族 bubble / speech）

立项理由：`src/components-catalog.md` 第 53 / 54 行分别写着 `C-BUBBLE` 的能力是
「text, position」、`C-SPEECH` 是「text, lang」，但命令式侧两者都只有一个构造函数
——`position` / `lang` 都没有 API，渲染还落在 `cs-paint-leaf` 的通用
`rect + text` 兜底里。和阶段38–44 的输入族 / 提示族是同一类欠账。

改动（`src/components.no`）：新增一段会话族。`bb-pad`（1200，气泡内边距）/
`bb-tail`（1200，尾巴方块边长）两个常量 + bubble 的 `bubble-pos` / `bubble-set-pos`
（`CMP-VALUE` 存 position，夹紧 `0..1`，`F-DISABLED` 时直接 `return`）+
speech 的 `speech-lang` / `speech-set-lang`（`CMP-TEXT2` 存语言标签，空 = 不画
标签行）。槽位沿用既有约定：bubble 用 `VALUE` = position、`TEXT` = 文本、
`COLOR` = 底色；speech 用 `TEXT` = 文本、`TEXT2` = 语言标签。

渲染层（`src/cmp-scene.no`）：`cs-bubble-tail-x`（尾巴左缘，朝 position 那一边）、
`cs-paint-bubble`（底色方块 + 内边距里的文本，pos 0 左对齐 / pos 1 右对齐，
底边上的 1200 × 1200 尾巴方块）、`cs-paint-speech`（文本行 + 有标签时多一条
`CS-TH-BG` 细分隔线 + 标签行）；`cs-leaf-size` 给 `C-BUBBLE` 加 intrinsic（宽 =
文本宽 + 左右内边距，高 = 行高 + 上下内边距，两者都夹到 `CS-MIN-LEAF-W`），
`cs-measure` 的兜底分支给 `C-SPEECH` 加（宽取「文本宽 / 标签宽」更宽者 +
左右内边距，高在标签非空时多 `CS-SEP-H` + `CS-GAP` + 一行）；`cs-paint-leaf`
加两行路由。文本统一用 `CS-TH-BG`——气泡底色是组件色（默认深蓝 / 灰），
配背景色比配 `FG` 对比度高。**不新增节点种类**：两者都仍是叶子。

`tests/cmp-bubble.no`（28 项断言全绿）：bubble API 8 项（`cmp-kind` 是
`C-BUBBLE`、默认 pos 0、`cmp-text`、`bubble-set-pos` 读写、越界 `-5 -> 0` /
`9 -> 1`、disabled 写无效、`bb-pad` / `bb-tail` = 1200）/ 测算 3 项（`'hello'`
与 `'hi'` 都夹到 6400 × 4800、`'hello world'` = 11200 × 4800）/ 渲染 pos 0 三项
（底色方块、文本在 `+1200`、尾巴在底边 `bh-600`）/ 渲染 pos 1 两项（文本在
`右缘-1200-文本宽`、尾巴在 `右缘-1200-1200`）/ speech API 4 项 / 测算 3 项
（`'hello'` + `'en'` = 6400 × 8100、`'hi'` + `'zh-Hans-CN'` 取更宽的标签 =
10400 × 8100、无标签 = 6400 × 4800）/ 渲染 4 项（底色方块、文本、100 高
`CS-TH-BG` 分隔线、标签在分隔线 + 800；无标签时既无分隔线也无标签文本）。

窗口 demo（`tests/main-bubble.no`）：`cmp-bubble('left bubble')`（pos 0）+
`cmp-bubble('right bubble')`（pos 1）+ `cmp-speech('speech with lang')`（`zh-CN`）+
`cmp-speech('speech no lang')`；点击左气泡翻面、点击带标签的语音泡开关标签行，
键盘 `l` 翻 b1、`r` 翻 b2、`g` 开关 sp 标签、`h` 开关 sp2 标签、`q` / ESC 退出；
900 帧 `bye frames=900 keys=0 clicks=0 b1-pos=0 b2-pos=1 sp-lang=zh-CN sp2-lang=`
+ `bubble render OK`、exit 0。

## 验收记录（阶段44：命令式提示族 message / alert / notification）

立项理由：`src/components-catalog.md` 第 45 / 46 / 47 行分别写着 `C-NOTIFICATION`
的能力是「level, timeout」、`C-ALERT` 是「level, closable」、`C-MESSAGE` 是
「level」，但命令式侧三者都只有一个构造函数——连 `level` 都没有 API，渲染还落在
`cs-paint-leaf` 的通用 `rect + text` 兜底里。和阶段38–43 的 `C-INPUT` /
`C-TEXTAREA` / 输入族 / `C-OTP-INPUT` / `C-COMBOBOX` / 值域型展示控件是同一类欠账。

改动（`src/components.no`）：新增一段提示族。共用的 level 语义：`LV-INFO` /
`LV-OK` / `LV-WARN` / `LV-ERR` 四档 + `lv-slot`（level -> 主题槽下标，表驱动：
`0 -> CS-TH-ACCENT`、`1 -> CS-TH-OK`、`2 -> -1`（没有对应槽，渲染层用琥珀常量）、
`3 -> CS-TH-DANGER`）+ `msg-level` / `msg-set-level`（`F-DISABLED` 时直接
`return`）。alert：`alert-closable` / `alert-set-closable` / `alert-close-w`
（2400）/ `alert-close-x`（矩形右缘往内 1200 起、宽 2400）/ `alert-hit`
（`-1` 没命中 / `0` 主体 / `1` 关闭钮）。notification：`ntf-timeout` /
`ntf-remain` / `ntf-set-timeout`（同时把 remain 重置成 total）/ `ntf-set-remain` /
`ntf-ratio`（`0..10000` 定点百分数，remain 夹进 `[0,total]`，`total <= 0` -> 0）。
槽位沿用既有约定：`VALUE` = level，`VALUE2` = 总时长，`VALUE3` = 剩余 / closable。

渲染层（`src/cmp-scene.no`）：`cs-level-warn`（琥珀常量，同 `dv.no` 的 `DV-C-NUM`
先例——主题里没有琥珀语义槽，这是有意的折中）、`cs-level-color`（消费 `lv-slot`，
未知值按 info 画，不夹紧写入）、`cs-level-glyph`（`i` / `v` / `!` / `x`，ASCII
字形同 select 的 `v` / search 的 `x` 一路，不依赖非 ASCII 字形的字体覆盖）、
`cs-paint-message`（左色条 4px + 字形格 + 文本一行）、`cs-paint-alert`
（message + 右端 `'x'` 关闭钮，`closable` 时才画）、`cs-paint-notification`
（文本一行 + 剩余时间条一行：`CS-TH-TRACK` 轨道 + 按 `ntf-ratio` 缩短的填充）；
`cs-measure` 给 message / notification 加 intrinsic 分支，`cs-paint-leaf` 加三行
路由。**不新增节点种类**：三者都仍是叶子。**向后兼容**：`main-dv` 里若出现这三个
kind 会真的画出来（此前是通用兜底的空色块），但 `main-dv` 输出与阶段38–43 基线
逐字节相同（`ops=125`，已实测）。

`tests/cmp-alert.no`（62 项断言全绿）：level 语义 12 项（构造、默认 info、
`msg-set-level` 读写、未知 level 原样存、`lv-slot` 四档映射、`cs-level-color`
四档 + 未知值退回 ACCENT、`cs-level-glyph` 四个字形、disabled 写无效）/ alert
读写与几何 5 项（构造、`closable` 默认 0 与开关、`alert-close-w`、`alert-close-x`）/
alert 命中 8 项（主体、关闭钮左缘、关闭钮右缘、关闭钮右缘之外仍是主体、矩形右缘
之外 -1、下方、上方、不可关闭时整块都是主体、disabled 写无效）/ notification
时长与比值 13 项（默认 0、`set-timeout` 同时重置 remain、ratio 满格、`set-remain`
后 2500、归零、超上限夹到满格、负值归零、`total <= 0` -> 0、disabled 写无效）/
三者测算 7 项（`'hello'` = `5*800 + 1200 + 2400 + 400` = 8000 × 行高、`'hi'`
夹到 `CS-MIN-LEAF-W` = 6400、alert 可关闭 = 11200 / 8800、notification 多一行
`lv-progress-h` = 3200）/ 三者渲染 17 项（左色条 = `cs-level-color`、字形落在
居中格、文本 `CS-TH-FG`、alert 的 `'x'` 只在 closable 时出现、notification 的
轨道是 `CS-RECT` + 进度条长度 = `ratio`）。

窗口 demo（`tests/main-alert.no`）：`cmp-message`（info）+ `cmp-alert`（danger，
可关闭）+ `cmp-notification`（warning，5s）+ 三条状态标签；点击 alert 右端 `'x'`
把 `closable` 关掉（文案同步改成 closed），键盘 `l` `t` `n` 循环三者 level、`c`
开关 closable、`,` 扣剩余时间、`.` 重置剩余时间、`r` 全部重置、`q` / ESC 退出；
900 帧 `bye frames=900 keys=0 clicks=0 msg-level=0 alert-level=3 closable=1
ntf-level=2 ntf-ratio=10000` + `alert render OK`、exit 0。

全量回归（`tests/*.no`，排除 `main-*`，共 52 个）：**PASS=51 FAIL=1** —— 唯一红项
仍是 `tests/dva-editor.no` 的 `trace/BPT trap`（exit 133），**已排查为工具链 / 环境
漂移**（阶段39 已验证：把改动整个剥掉再编译照样 133）。其余 51 项全绿（含新增
`cmp-alert`）。16 个 `tests/main-*.no` 窗口 demo **全部 `rc=0`**（dummy 驱动），
`main-dv` 输出与阶段38–43 基线逐字节相同（`ops=125`）。

`no vet`：`src/components.no` 0 error / 6 warning / 139 hint（与阶段42/43 基线
逐项相同，新增代码零新增 warning / hint）；`src/cmp-scene.no` 0 error / 0 warning /
162 hint（同基线）。`tests/logic` `ALL TESTS PASSED`。

`GOFLAGS=-buildvcs=false make test`（仓库根）的红项与本阶段无关（既有夹具不一致，
阶段40 已记录），除此之外全绿。

坑三条（详见 `ARCHITECTURE.md §5.39`）：① **`cs-leaf-size` 只收 `(kind, tlen)`，
没有句柄**——在它的分支里写 `cmp-text(h).len()` 不会报错（`h` 不是参数，解析到别处
去了）但取不到文本，宽会算成 6400；提示族的文本宽必须用 `tlen`。② **alert 的
关闭钮宽度必须加在最小宽度夹紧之前**，否则 `'hi'` 这种短文本会先被夹到
`CS-MIN-LEAF-W` 再长回 9600，把关闭钮挤出固有宽；因此 `C-ALERT` 整个不走
`cs-leaf-size`，改在 `cs-measure` 的兜底分支里算（那里才有句柄可读
`alert-closable`）。③ **`cs-emit-rect` 存的是 `CS-RECT` 不是 `CS-FILL`**——
notification 的剩余时间轨道是 `CS-RECT`，拿只匹配 `CS-FILL` 的探针去断言它的颜色
会恒落空，得单独写一个 `CS-RECT` 探针。

## 验收记录（阶段43：命令式值域型展示控件 + slider 下限修复）

立项理由：`src/components-catalog.md` 第 67 / 33 / 10 行分别写着 `C-RATING` 的
能力是「value, max」、`C-PAGINATION` 是「page, total」、`C-EMPTY` 是「title,
description」，但命令式侧三者都只有一个构造函数——rating / pagination 连值都
没有 API，empty 的描述（`CMP-TEXT2`）没人画，三者渲染还落在 `cs-paint-leaf` 的
通用 `rect + text` 兜底里。和阶段38 / 39 / 40 / 41 / 42 的 `C-INPUT` /
`C-TEXTAREA` / 输入族 / `C-OTP-INPUT` / `C-COMBOBOX` 是同一类欠账。审计这批时
还顺带挖出一条**真 bug**：`cmp-slider(min,max)` 只把 `min` 写进 `CMP-VALUE`
（初值），没写 `CMP-VALUE3`（下限真源），而 `slider-value-at` / `slider-set` /
`cs-paint-leaf` 都读 `VALUE3` 当下限——`min != 0` 时左端点返回 0 而不是 `min`。
既有测试全拿 `min == 0` 构造，所以一直没暴露。

改动（`src/components.no`）：新增一段「值域型展示控件」。`slider-min` /
`slider-max` 是对称读取器（渲染层改走它们，不再直读 `CMP-VALUE3` / `CMP-VALUE2`）；
`cmp-slider` 补写 `CMP-VALUE3[h] = min`。`rating-max` / `rating-value` /
`rating-set`（夹紧 `0..max`，`F-DISABLED` 时直接 `return`）/ `rating-cell`
（星格宽 = 行高 2400）/ `rating-hit`（命中第几颗星，0 起，没命中 -1）。
`pagination-total` / `pagination-page` / `pagination-clamp`（页码夹到 `[1,total]`，
`total <= 0` 按 1 页）/ `pagination-set` / `pagination-prev` / `pagination-next` /
`pagination-btn-w`（4000 = `CS-BTN-H`）/ `pagination-label`（「页/总数」）/
`pagination-hit`（`-1` 没命中 / `0` 上一页 / `1` 标签 / `2` 下一页）。empty 的
描述走 `CMP-TEXT2`——`cmp-empty` 只收标题，描述由应用 `cmp-set-text2` 给。
槽位沿用既有约定：`VALUE` = 当前值，`VALUE2` = 上限 / 满分 / 总页数，
`VALUE3` = 下限。

渲染层（`src/cmp-scene.no`）：新增 `cs-paint-rating`（填满的星用组件色、没填的
用 `CS-TH-MUTED`；星形用 ASCII `*`——同 select 的 `v` / search 的 `x` 一路，
不依赖非 ASCII 字形的字体覆盖）、`cs-paint-pagination`（左 `<` / 中间「页/总数」/
右 `>`；到顶 / 到底时对应钮画 `CS-TH-MUTED`——语义提示不是禁用，禁用仍走
`F-DISABLED`）、`cs-paint-empty`（标题一行 + 描述一行，各在半个矩形里居中；
没描述就只画标题）；`cs-measure` 加三条 intrinsic 分支（rating 宽 = `max * 2400`、
高 = 行高；pagination 宽 = `2*4000 + 标签宽`、高 = `CS-BTN-H`；empty 宽取标题 /
描述里更宽的，有描述两行高、无描述单行高）；`cs-paint-leaf` 的 `C-SLIDER` 分支
改读 `slider-min` / `slider-max`，并新增三行路由。**`C-PAGINATION` 同时从
`cs-is-container` 白名单里拿掉**——它的页码按钮是**数据**不是视觉子节点
（同 `C-SELECT` / `C-COMBOBOX` / `C-TAB` 一路），混进白名单会让「给分页挂真子
节点」和「虚拟页码」两套语义打架。

**不新增节点种类**：三者都仍是叶子。**向后兼容**：`main-dv` 里那两个裸节点
`dv-pagination(29, 12, rc)` / `dv-rating(30, 5, rc)` 现在会真的画出来（此前是
通用兜底的空色块），但 `main-dv` 的输出与阶段38–42 基线逐字节相同（`ops=125`，
`ops` 是 `dva-ops()` 的调和操作数，与 Scene 指令数无关，已实测）。

`tests/cmp-rating.no`（54 项断言全绿）：slider 下限回归 8 项（`cmp-slider(20,100)`
的 `slider-min` / `-max`、`slider-value-at` 在 0 / 5000 / 10000 三点的采样 =
20 / 60 / 100、`slider-set(500)` → 100、`slider-set(-5)` → 20，外加 `min == 0`
的旧行为不变）/ rating 读写夹紧 6 项（构造、`rating-max` / `-value`、`set(3)`、
`set(99)` → 5、`set(-1)` → 0、disabled 写无效）/ rating 命中 6 项（第 0 / 1 / 4
颗星、右边界 `x + max*cell` = 13200 之外、下方、上方）/ rating 测算与渲染 7 项
（`cs-measure` = `5*2400` × 行高、5 个 `*` 里前 4 个组件色 `0x50C878FF`、最后
1 个 `CS-TH-MUTED`）/ pagination 读写夹紧 10 项（构造、`pagination-page` / `-total`、
`set(5)` → `5/12`、`set(99)` → 12、`set(0)` → 1、`next` / `prev`、只有 1 页时夹在 1、
disabled 写无效）/ pagination 命中 6 项（0 上一页 / 1 标签 / 2 下一页、上下越界 -1、
控件太窄时一律 -1）/ pagination 测算与渲染 6 项（intrinsic `2*4000 + 标签宽` ×
`CS-BTN-H`、`<` `>` 与标签文本、到顶时 `<` 转 MUTED、翻到最后一页 `>` 转 MUTED
且 `<` 恢复组件色）/ empty 5 项（标题 + `cmp-set-text2` 描述、有描述两行高 4800、
无描述单行高 2400、`cs-measure` 取标题 / 描述里更宽的、两行都进 Scene）。

窗口 demo（`tests/main-rating.no`）：滑条（20..100，初值 40）+ 星条（5 星，3 星）+
分页（12 页，第 1 页）+ 空态（标题 + 描述）+ 三条状态标签；点击按 `rating-hit` /
`pagination-hit` / `slider-value-at` 分别设星数 / 翻页 / 设值，键盘 `a` `d` 星数、
`z` `x` 翻页、`s` `w` 滑条、`e` 空态描述开关、`r` 重置、`q` / ESC 退出；状态栏
实时回显滑条左 / 中 / 右三个采样点（20 / 60 / 100，即那条回归的现场）；900 帧
`bye frames=900 keys=0 clicks=0 slider=40 rating=3/5 page=1/12 label=1/12`
+ `rating render OK`、exit 0。

全量回归（`tests/*.no`，排除 `main-*`，共 51 个）：**PASS=50 FAIL=1** —— 唯一红项
仍是 `tests/dva-editor.no` 的 `trace/BPT trap`（exit 133），**已排查为工具链 / 环境
漂移**（阶段39 已验证：把改动整个剥掉再编译照样 133）。其余 50 项全绿（含新增
`cmp-rating`）。15 个 `tests/main-*.no` 窗口 demo **全部 `rc=0`**（dummy 驱动），
`main-dv` 输出与阶段38–42 基线逐字节相同（`ops=125`）。

`no vet`：`src/components.no` 0 error / 6 warning / 139 hint（与阶段42 基线逐项
相同，新增代码零新增 warning / hint）；`src/cmp-scene.no` 0 error / 0 warning /
162 hint（与阶段42 基线相同）。`tests/logic` `ALL TESTS PASSED`。

`GOFLAGS=-buildvcs=false make test`（仓库根）的红项与本阶段无关（既有夹具不一致，
阶段40 已记录），除此之外全绿。

坑两条（详见 `ARCHITECTURE.md §5.38`）：① **`cmp-slider` 的下限真源是 `CMP-VALUE3`
而不是 `CMP-VALUE`**——构造函数以前只写后者，于是 `min != 0` 时所有按 `VALUE3`
取下限的读取器（`slider-value-at` / `slider-set` / `cs-paint-leaf`）都退回 0；
修法是把 `min` 同时写进 `VALUE3`，并补一对对称读取器 `slider-min` / `slider-max`
让渲染层不再直读槽位。② **`cs-emit-text-center` 存进 Scene 的是居中后的落点**
（`x + (w - tw)/2`、`y + (ht - 行高)/2`）而不是矩形左上角，拿矩形坐标去断言文字
颜色会全落空；`rating-hit` 的右边界也是 `x + max * cell`（星格总宽）而不是控件
矩形宽 `w`，按矩形宽取点会把第 4 颗星误判成「没命中」。

## 验收记录（阶段42：命令式 combobox 可输入下拉）

立项理由：`src/components-catalog.md` 第 22 行写着 `C-COMBOBOX` 的能力是「query,
options, selected」，但命令式侧它只有 `cmp-combobox()` 一个空壳构造——没有加选项、
没有查询过滤、没有选中，渲染还落在单行 `cs-paint-field`。**目录承诺的能力没有
实现**，和阶段38 / 39 / 40 / 41 的 `C-INPUT` / `C-TEXTAREA` / 输入族 / `C-OTP-INPUT`
是同一种缺口，也是输入族里最后一个仍落到单行字段画法的 kind。

改动（`src/components.no`）：查询串沿用 `CMP-TEXT`（光标沿用 `INP-CAR`，编辑直接调
`input-insert` / `input-backspace` / `input-delete`），选项与 `select` 同构存
`CHILD-IDX`（`cmp-child` 可读）。新增四个池，都随 `cmp-alloc` 长：`CB-MBASE`
（匹配表在 `CB-MLIST` 里的基址）/ `CB-MN`（匹配数）/ `CB-MCUR`（高亮匹配下标，
-1 = 无）/ `CB-MLIST`（扁平只增的匹配下标池，同 `INP-SG` 段池思路）。新 API
`combobox-refresh`（空查询 = 全选；否则选项 `to-lower` 后 `contains` 查询
`to-lower`，**大小写不敏感**；顺手把高亮夹紧到 `[0, mn)`，没匹配置 -1）/ `-query` /
`-set-query` / `-add-option`（内部就是 `select-add-option` + `refresh`）/
`-option-count` / `-option` / `-selected`（都转发 `select-*`）/ `-choose`（写查询 +
收起 + 重算匹配表）/ `-match-count` / `-match` / `-match-label` / `-match-index` /
`-match-index-of` / `-highlight` / `-highlight-set` / `-highlight-move` /
`-choose-match` / `-apply` / `-insert` / `-backspace` / `-delete` / `-clear`。所有
写操作先查 `F-DISABLED`。

渲染层（`src/cmp-scene.no`）：新增 `cs-paint-combobox`（字段底 + 查询文本，空则
placeholder 走 `CS-TH-MUTED` + 聚焦竖光标 + 右端 `'v'` 箭头；展开时**只画匹配项**，
高亮行 `CS-TH-ACCENT` 底）；`cs-measure` 加展开分支（宽取**匹配项**里最宽的 +
左右内边距，收起床宽 `CS-MIN-LEAF-W` = 6400，展开 9600）；`cs-layout` 加展开分支
只排匹配项（行高 2400、行距 800，与 `components.no` 的几何字面量同值）；命中新增
`cs-hit-child`，把「第 i 个（虚拟）子节点」在 `C-COMBOBOX` 展开时翻译到匹配表，
`cs-hit-inner` 的两个循环统一改调它（收起时 `walk = 0`，匹配表根本不参与）。
**画的 / 点的 / 量的三者同源**（都读 `CB-MLIST`）。

**不新增节点种类**：仍是叶子，布局 / 命中路径只在「combobox 展开」这一态多走一层
翻译。**向后兼容**：`main-form` / `dv-app` 不使用这个 kind，`main-dv` 输出与阶段38 /
39 / 40 / 41 基线逐字节相同（`ops=125`，已实测）。

`tests/cmp-combobox.no`（41 项断言，11 组全过）：构造（空查询 / 0 选项 / 高亮 -1 /
选中 0）/ 加选项（空查询 = 全选，返回下标）/ 查询过滤（`'ap'`→Apple、`'AN'`→Banana、
`'z'`→0 且高亮 -1、清空→3 且高亮回 0、越界匹配下标 -1，大小写不敏感）/ 匹配反查
（`match-index-of` 命中 1、自身 -1）/ 高亮夹紧与移动（`set(-5)`→-1、`set(99)`→2、
`move` 到顶 / 底都夹紧）/ 选中（`choose` 写查询并收起、匹配表跟着变；
`choose-match` / `apply`）/ 编辑查询（`insert` 追加 + 光标推进 + 重算匹配；
`backspace` / `delete` 复用输入框光标语义；`clear` 清空 + 光标归零）/ disabled 全写
无效 / 测算与布局（收起 6400、展开按最宽匹配项 9600，面板行高 2400、行距 800）/
渲染（`'v'` 箭头、三个选项文本、高亮行 `CS-TH-ACCENT` 底、收起后选项文本消失）/
命中（展开点选项 0 / 1 得选项句柄、点字段得 combobox 自身、收起后 -1）。

窗口 demo（`tests/main-combobox.no`）：水果（Apple / Banana / Cherry / Durian，预置
选中 Banana）+ 颜色（Red / Green / Blue，预置选中 Blue）两个 + 状态标签，默认展开
水果那个；点击展开面板按 `combobox-match-index-of` 反查后 `combobox-choose`、点字段
开关 `F-OPEN`；键盘按焦点分流（字母 `combobox-insert` 过滤并自动展开、退格 / 前删、
↑↓ `combobox-highlight-move`、回车 `combobox-apply`、`c` 清空、`r` 重置）、Esc 先
收起再退出、`q` 退出；900 帧
`bye frames=900 keys=0 clicks=0 cb1=Banana sel1=1 match1=1 open1=true cb2=Blue sel2=2 open2=false`
+ `combobox render OK`、exit 0。

全量回归（`tests/*.no`，排除 `main-*`，共 50 个）：**PASS=49 FAIL=1** —— 唯一红项
仍是 `tests/dva-editor.no` 的 `trace/BPT trap`（exit 133），**已排查为工具链 / 环境
漂移**（阶段39 已验证：把改动整个剥掉再编译照样 133）。其余 49 项全绿（含新增
`cmp-combobox`）。14 个 `tests/main-*.no` 窗口 demo **全部 `rc=0`**（dummy 驱动），
`main-dv` 输出与阶段38 / 39 / 40 / 41 基线逐字节相同（`ops=125`）。

`no vet`：`src/components.no` 0 error / 6 warning / 139 hint（与阶段41 基线逐项
相同，新增代码零新增 warning / hint）；`src/cmp-scene.no` 0 error / 0 warning，hint
行号全部落在 68–192，本阶段新增的 `cs-paint-combobox` / `cs-hit-child` 段零 hint。

`GOFLAGS=-buildvcs=false make test`（仓库根）有 1 个红项，与本阶段无关：
`src/parser/dump` 的 `TestS1RawCondFixturesAreExercised`（既有夹具不一致，阶段40
已记录）。除此之外全绿。

坑三条（详见 `ARCHITECTURE.md §5.37`）：① **`-> { a; b }` 里的分号是注释不是
分隔符**——`{ ct-set(...); return }` 会把 `return` **和收尾的 `}` 一起**注释掉，
于是这个 `{` 再不闭合，**整个模块从该行起静默截断**：后半截所有顶层名字报
`is not defined`（连 `cp-filter` 这种早已存在、且被别的模块正常调用的函数也中招），
而 `no fmt -d` 只报空行差异、不报真错；定位办法是按行扫大括号深度（depth 卡在 1
就是它），修法是把同行多语句拆成两行。② **nolang 没有前向引用**：函数定义必须在
使用之前，所以 `combobox-refresh` 要放在整个 combobox 块最前面，而 `select-*` 系列
在文件更后面——整块 combobox API 必须挪到 `select-*` 之后（阶段42 把原 1736–1881
行整块搬到了 `tab-title` 之后）。③ **插值里不能调函数**：`print('n={f(x)}')` 报
`unresolved format field`，要先取局部再插值。

## 验收记录（阶段41：命令式 OTP 验证码输入）

立项理由：`src/components-catalog.md` 第 19 行写着 `C-OTP-INPUT` 的能力是「digits,
slots, 活动槽 / 退格 / 灌入」，但命令式侧它只走单行 `cs-paint-field`——输入族里
最后一个仍落到「底色 + 单行字」画法的 kind，**目录承诺的能力没有实现**。

改动（`src/components.no`）：新池两个，随 `cmp-alloc` 逐槽长——`OT-CODE []str`
（**定长**数字串，空格 = 空槽）+ `OT-CUR []i64`（活动槽号）；槽数沿用 `CMP-VALUE`
（构造参数 `cmp-otp-input(len)`，`len <= 0` 按 1 槽）。新 API：`otp-slots` /
`otp-cur` / `otp-cur-set`（夹到 `[0, n)`）/ `otp-code`（短了补空格、长了截断）/
`otp-digit` / `otp-set-digit`（非 0..9 视为清空）/ `otp-clear-slot` / `otp-clear` /
`otp-filled` / `otp-digits`（去空格的已输入码）/ `otp-value` / `otp-complete` /
`otp-put`（写一位后跳**下一个空槽**，没有空槽就停在末槽）/ `otp-backspace`
（活动槽有数字清它，否则回退一格清上一格）/ `otp-delete`（只清不移动）/
`otp-left` / `otp-right` / `otp-set`（从字符串灌入，只取数字、多余的忽略、活动槽
回 0）+ 槽格几何与命中 `otp-slot-w`（格宽 = 控件高；控件太窄时按可用宽均分且不低于
1200）/ `otp-slot-x`（累加格宽 + 格距 800）/ `otp-hit`（命中第几槽，格距不算，
上下越界 -1）。所有写操作先查 `F-DISABLED`。

渲染层（`src/cmp-scene.no`）：新增 `cs-paint-otp`（整块字段底 + 每槽一格；数字居中；
聚焦时活动槽四条 `CS-TH-ACCENT` 描边，空槽再画一条竖光标；未聚焦控件不描边），
`cs-measure` 的兜底分支加 OTP 宽度 = `n * ht + (n-1) * 800`（否则 6 位验证码只有
一个 24 宽的「输入框」样子）。**槽格几何渲染与命中同源**：`cs-paint-otp` 与
`otp-hit` 都调 `otp-slot-w` / `otp-slot-x`；`components.no` 看不到 `CS-GAP`，只能
写字面量 `800` 并注明同值。

**不新增节点种类**：仍是叶子，`cs-measure` 只加宽度公式，布局 / 命中路径不动。
**向后兼容**：`main-form` / `dv-app` 不使用这个 kind，`main-dv` 输出与阶段38 /
39 / 40 基线逐字节相同（`ops=125`，已实测）。

`tests/cmp-otp.no`（48 项断言，13 组全过）：构造（槽数入 `CMP-VALUE`、`len <= 0`
按 1 槽、空码）/ 写数字（定长补空格、非 0..9 清空）/ `otp-put` 跳下一个空槽
（连写、满槽停末槽）/ 聚合（`filled` / `complete` / `digits` / `value`）/
`otp-clear` / `otp-backspace`（活动槽有数字清它、否则回退、第 0 槽无数字不动）/
`otp-delete` / 左右夹紧 / `otp-set` 灌入 / disabled 全写无效 / 槽格几何（均分与
下限 1200）/ `otp-hit` / 渲染（宽度公式、每槽一格、数字居中落点、聚焦描边四条、
未聚焦不描边）。

窗口 demo（`tests/main-otp.no`）：6 槽（预置 `'123456'`）+ 4 槽（预置 `'2468'`）+
状态标签；点击按 `otp-hit` 选中槽、键盘按焦点分流（数字 `otp-put` / 退格 / 前删 /
←→↑↓ / `c` 清空 / `r` 重置 / `q` / ESC 退出）、状态栏回显
`6-slot: {v} (cur {c}, filled {f}/{n}) | 4-slot: …`；900 帧
`bye frames=900 keys=0 clicks=0 otp=123456 cur=0 otp2=2468 cur2=0` + `otp render OK`、
exit 0。

全量回归（`tests/*.no`，排除 `main-*`，共 49 个）：**PASS=48 FAIL=1** —— 唯一红项
仍是 `tests/dva-editor.no` 的 `trace/BPT trap`（exit 133），**已排查为工具链 / 环境
漂移**（阶段39 已验证：把改动整个剥掉再编译照样 133）。其余 48 项全绿（含新增
`cmp-otp`）。13 个 `tests/main-*.no` 窗口 demo **全部 `rc=0`**（dummy 驱动），
`main-dv` 输出与阶段38 / 39 / 40 基线逐字节相同（`ops=125`）。

`no vet`：`src/components.no` 0 error / 6 warning / 139 hint（新增代码零新增
warning / hint）；`src/cmp-scene.no` 0 error / 0 warning，hint 行号全部落在 68–192，
本阶段新增的 `cs-paint-otp` 段零 hint。

`GOFLAGS=-buildvcs=false make test`（仓库根）有 1 个红项，与本阶段无关：
`src/parser/dump` 的 `TestS1RawCondFixturesAreExercised`（既有夹具不一致，阶段40
已记录）。除此之外全绿。

坑两条（详见 `ARCHITECTURE.md §5.36`）：① **插值 `{x}` 只在字符串字面量处于
**实参位**时展开**——`s = '{s} '`（赋值 RHS）存的是**字面量** `{s} `，所以拼接
一律 `s.push-str(t)`（`input-insert` 的写法）；`components.no` 开头「追加用插值
`s = '{s}{x}'`」的注释会误导。② **`+` / `-` 产生 `?i64`**（溢出检查），自增
一律 `ct-inc` / `ct-add` / `ct-sub`，`i = i + 1` 会报 `cannot assign ?i64 value
to i64 variable 'i'`。

## 验收记录（阶段40：命令式输入族补全）

立项理由：`src/components-catalog.md` 写着 `C-NUMBER-INPUT` 的能力是「value, min,
max, step」、`C-STEPPER` 是「value, min, max」、`C-SEARCH` 是「query, clear」，但命令式
侧三者都只走单行 `cs-paint-field`——没有值域 / 步长 / 吸附，没有 `[−]` / `[+]` 按钮，
也没有清除钮。**目录承诺的能力没有实现**，和阶段39 的 `C-TEXTAREA` 是同一种缺口。

改动（`src/components.no`）：新池 `CMP-VALUE4`（步长，`<= 0` 一律按 1）随 `cmp-alloc`
逐槽长；槽位沿用 slider 的约定 —— `VALUE` = 当前值、`VALUE3` = 下限、`VALUE2` = 上限。
新 API `num-range` / `num-step-set` / `num-step` / `num-min` / `num-max` /
`num-clamp`（`hi <= 0` = 不夹上限，与 `ct-clamp` 同语义）/ `num-snap`（先夹紧，再
`q = (v - lo + step/2) / step` 四舍五入到 `lo + k*step`，最后再夹一次——`lo` 非 0 时
吸附可能越过上限）/ `num-value` / `num-set`（吸附 + 写 `VALUE` + 同步 `CMP-TEXT`）/
`num-bump`（`dir * step`，disabled 直接 return）/ `num-commit`（把 `CMP-TEXT` 解析
回值，失败不动值；`to-i64` **不裁空白**，`' 77 '` 这类带空格的文本按非法处理）；
`search-query` / `search-clear` / `search-hit`（右端 `ht` 宽的正方形清除区）；
`stepper-hit`（`-1` 左 / `0` 中 / `1` 右，按钮宽 `bw = ht`，`w < 2*bw` 时对半分）。

渲染层（`src/cmp-scene.no`）：新增 `cs-paint-number-input`（右对齐 + 光标贴右端，
x = 右边界 − 右内边距 − **光标后缀**宽，比 `cs-paint-field` 的「整串宽」更准）/
`cs-paint-stepper`（`[−]` 值 `[+]`，杠是纯轴对齐矩形：横杠 1200 × 200、加号竖杠
200 × 1200）/ `cs-paint-search`（文本 + 光标 + 右端清除钮），三者从 `cs-paint-field`
改走各自分支。清除钮用 **ASCII `'x'`** 字形（`cs-emit-text-center`）——和
`cs-paint-select` 拿 `'v'` 当箭头是同一路子：`shim.c` 写死
`/System/Library/Fonts/Supplemental/Arial.ttf`，非 ASCII 字形（`×` / `▼`）能不能画
取决于字体覆盖，而 `src/*.no` 里此前没有任何非 ASCII 字形依赖；纯轴对齐矩形又拼不
出对角线。且**只在有文本时画**清除钮（空搜索框不画）。

**不新增节点种类**：三者仍是叶子，`cs-measure` 早就给它们 `CS-BTN-H` 的高，布局 /
命中路径不动。**向后兼容**：`main-form` / `dv-app` 不使用这三个 kind 的数值语义，
`main-dv` 输出与阶段38 / 39 基线逐字节相同（`ops=125`，已实测）。

`tests/cmp-number.no`（42 项断言，10 组全过）：构造（三个 kind / 初始值 0 / 步长默认 1）/
值域与步长读写（`step-set` 非正数按 1）/ 吸附（23→20、25→30、27→30、-5→0、200→100）/
`hi <= 0` 不夹上限 / `num-set` 同步 `CMP-TEXT` / `num-bump`（`dir*step`、disabled 不动）/
`num-commit`（合法写回、`' 77 '` 因不裁空白而失败、`'abc'` 与空串失败且不动值、
`'500'` 夹到 100）/ `search-hit`（命中 1、中间 0、越上边界 0）/ `stepper-hit`
（-1 / 1 / 0 / 越界 0、窄控件按钮对半分）/ 渲染（数值与步进器值都进 Scene、搜索有
文本时画清除钮、清空后不画）/ 几何（数值右对齐落点 = 右边界 − 文本宽、步进器值居中、
减号横杠与加号竖杠落在左右钮上）。

窗口 demo（`tests/main-number.no`）：数字输入（20000 宽，0–100 / 步长 5）+ 步进器
（24000 宽，0–100 / 步长 10）+ 搜索框（32000 宽）+ 状态标签；点击聚焦 / 失焦、点
步进器左 / 右钮 `stepper-hit` 命中后 `num-bump`、点搜索右端 `search-hit` 命中后
`search-clear`；键盘按焦点分流（数字输入：数字键入 + 回车 `num-commit` + ↑↓
`num-bump`；步进器：↑↓←→ `num-bump` + 回车 `num-commit`；搜索：文本 + 退格 + 前删 +
←→）、`r` 重置、`q` / ESC 退出；900 帧
`bye frames=900 keys=0 clicks=0 num=40 stepper=50 search=` + `number render OK`、exit 0。

全量回归（`tests/*.no`，排除 `main-*`，共 48 个）：**PASS=47 FAIL=1** —— 唯一红项仍是
`tests/dva-editor.no` 的 `trace/BPT trap`（exit 133），**已排查为工具链 / 环境漂移**
（阶段39 已验证：把改动整个剥掉再编译照样 133）。其余 47 项全绿（含新增
`cmp-number`）。`tests/logic` `ALL TESTS PASSED`（`cd noui && ../bin/no test
tests/logic`）。12 个 `tests/main-*.no` 窗口 demo **全部 `rc=0`**（dummy 驱动），
`main-dv` 输出与阶段38 / 39 基线逐字节相同（`ops=125`）。

`no vet`：`src/components.no` **0 error / 6 warning / 139 hint**，与阶段39 基线逐项
相同（新增代码 0 warning、0 hint）；`src/cmp-scene.no` 0 error / 0 warning，hint 行号
全部落在 68–192，本阶段新增的 1030–1121 行**零 hint**。

`GOFLAGS=-buildvcs=false make test`（仓库根）**有 1 个红项，与本阶段无关**：
`src/parser/dump` 的 `TestS1RawCondFixturesAreExercised` 报
`match-2.no is no longer classified as a raw-cond match (P4) ... forms=[P1 P2 P6]`。
原因是那份未提交的工作把 `tests/match-2.no` 的 `ok(cond)` 臂改写成了 `ok -> { ... }`
块（不再算 raw-cond 臂），而钉住 P4 覆盖的测试没跟着更新——**属于 nolang 核心 /
测试夹具的既有不一致，不在 noui 阶段40 的范围内**，本阶段不动它（也不回退别人的未提交
改动）。除此之外 `make test` 全绿（`cmd/no` / `fmt` / `lsp` / `parser` / `checker` …）。

坑两条（详见 `ARCHITECTURE.md §5.35`）：① **`to-i64` 的 `ok` 臂标签本身是个 bool
变量**，函数返回值不能也叫 `ok`（报 `cannot assign i64 value to bool variable 'ok'`），
且 bool 只能赋 `true` / `false`，写 `done = 1` 同样报错；② `cs-paint-*` 的落点断言
要按「右内边距 / 居中」反算——只断言「Scene 里有没有这段文本」测不出对齐，`t39` /
`t40` 是用 `cs-text-at` 直接钉 `x` 才钉住的。

## 验收记录（阶段39：命令式多行文本域）

立项理由：`src/components-catalog.md` 写着 `C-TEXTAREA` 的能力是「multiline value」，
但命令式侧它只有 `cmp-textarea(placeholder)` 一个空壳构造——`input-set` 塞多行文本
进去，渲染仍走单行的 `cs-paint-field`（整串画在一行、光标按整串宽度定位），既没有
行概念也没有视口。**目录承诺的能力没有实现**，这是最强的一种缺口（不是「没做」，
是「文档说了但代码没有」）。

改动（`src/components.no`）：新池 `TA-OFF`（每句柄视口首行行号）随 `cmp-alloc` 逐槽长；
新 API `ta-line-count` / `ta-line-start` / `ta-line-len` / `ta-line-text` /
`ta-caret-line` / `ta-caret-col` / `ta-move-up` / `ta-move-down` / `ta-off` /
`ta-set-off` / `ta-follow`。行 = `'\n'` 分隔、换行符归上一行行尾（空文本算 1 行，
行号越界夹到最后一行）；`ta-move-up` / `-down` 保持列并夹到目标行长度，首 / 末行不动；
`ta-follow(h, cap)` 让光标行落进 `[off, off+cap)`，且 `off` 不越过「最后 cap 行」
（`cap <= 0` 按 1）。**编辑不另写**：文本与光标仍在 `CMP-TEXT` + `INP-CAR`（阶段 38
的字节下标），换行 / 退格 / 前删直接复用 `input-insert` / `input-backspace` /
`input-delete`——行首退格合并上一行、行尾前删合并下一行、行中插 `\n` 多一行，都是
这三条原语的推论。

渲染层（`src/cmp-scene.no`）：新增 `cs-paint-textarea`，`C-TEXTAREA` 从
`cs-paint-field` 改走它。字段底 + 焦点描边后，`cap = ht / CS-LINE-H`（至少 1），
`ta-follow` 夹好视口，然后 `l` 从 `off` 画到 `min(lines, off + cap)`：每行一条
`cs-emit-text-left`（行文本由 `ta-line-text` 给，不含换行符），光标行再画一条行内
`fill`（x = 行首 + `cs-text-w(行内前缀)`，夹到右内边距）。

**不新增节点种类**：`C-TEXTAREA` 仍是叶子，`cs-measure` 早就给它 `2 * CS-BTN-H`
的高（视口 3 行），`cs-layout` / `cs-hit` / 命中路径一律不动。**向后兼容**：
`main-form` / `dv-app` 不用 `C-TEXTAREA`，行为逐位不变（已实测 exit 0）。

`tests/cmp-textarea.no`（34 项断言，5 组全过）：构造 / placeholder / 空文本算 1 行 /
行几何（2 行、起始 0 与 3、长度 2+2、`line-text`、行号越界夹到最后一行）/ 光标行列
（0、2、3、4 四个位置）/ 上下移保持列 + 列夹紧（`abcdef` ↑ `xy` 夹到 2）+ 首尾行不动 /
行中插 `\n` 多一行且光标落新行行首 / 行首退格合并上一行 / 行尾前删合并下一行 /
disabled 写无效 / 视口（`set-off` 夹 0、`follow` 上滚 / 不动 / 下滚、`cap<=0` 按 1）/
渲染（视口内 3 行、视口外两行**不进 Scene**、光标滚出后视口跟随到 `off=2`、
placeholder 走 MUTED）。

窗口 demo（`tests/main-textarea.no`）：一个大字段（48000 × 16000，视口 6 行）+ 状态
标签，点击聚焦 / 失焦，打字 / 回车换行 / 退格 / 前删 / ↑↓←→（上下走 `ta-move-up` /
`-down`），`r` 重置、`q` / ESC 退出；900 帧
`bye frames=900 keys=0 clicks=0 value=let x = 1¶let y = 2¶; done caret=26 line=2 col=6 off=0 lines=3`
+ `textarea render OK`，`exit 0`。

全量回归（`tests/*.no`，排除 `main-*`）：**PASS=46 FAIL=1** —— 唯一红项是
`tests/dva-editor.no` 的 `trace/BPT trap`（exit 133），**已排查为工具链 / 环境漂移**：
把阶段39 的全部改动从 `src/components.no` / `src/cmp-scene.no` 里剥掉再编译，
`dva-editor` 照样 133（README 阶段37 验收记录已记同源现象，陷阱在 `cmp_alloc` 末尾，
与本阶段无关）。其余 46 项全绿（含新增 `cmp-textarea`）。`tests/logic`
`ALL TESTS PASSED`。

`GOFLAGS=-buildvcs=false make test`（仓库根）**有 1 个红项，与本阶段无关**：
`src/parser/dump` 的 `TestS1RawCondFixturesAreExercised` 报
`match-2.no is no longer classified as a raw-cond match (P4) ... forms=[P1 P2 P6]`。
证据三条：`src/parser/` 相对 HEAD **零改动**（`git status` 空）；`tests/match-2.no`
的 mtime（17:22）早于本阶段在 `src/components.no` / `src/cmp-scene.no` 的改动
（17:41 / 17:47）；本阶段 diff 只碰 `noui/` 下的文件。原因是那份未提交的工作把
`tests/match-2.no` 的 `ok(cond)` 臂改写成了 `ok -> { ... }` 块（不再算 raw-cond 臂），
而钉住 P4 覆盖的测试没跟着更新——**属于 nolang 核心 / 测试夹具的既有不一致，不在
noui 阶段39 的范围内**，本阶段不动它（也不回退别人的未提交改动）。

窗口 demo 全量：11 个 `tests/main-*.no` 逐个构建 + 运行（dummy 视频 / 音频驱动）
**全部 `rc=0`**——`main-app` / `main-layered` / `main-form` / `main-tree` 退出 `bye`，
`main-editor` / `main-table` / `main-dock` / `main-command` / `main-input` /
`main-textarea` 各自 `... render OK`，`main-dv` 仍是
`bye frames=900 ops=125 clicks=0 rows=2 sel=0 pick=0 tst=0 scrl=0 sort=0 vsub=0 lsc=0
dock=22000 edoff=0 tsel=-1 toff=0 pal=0`（与阶段38 基线逐字节相同）。

坑一条（详见 `ARCHITECTURE.md §5.34`）：`cs-paint-textarea` 的视口循环上界必须同时受
`lines` 与 `off + cap` 约束。只判 `lines` 时，滚出视口的行照样被发进 Scene——
`CS-CLIP` 只影响**绘制**、不影响 Scene 内容，肉眼在截图上看不出差别，只有去断言
Scene 里有没有那一行才会发现（本阶段的 `t31` 就是这么抓到的）。

## 验收记录（收尾：5 个早期遗留草稿全部转绿）

把上一轮记为「与本阶段无关」的 5 个红测试（`kernel` / `t2` / `t3` / `test-kernel` /
`test-l1`）逐个修掉，全量回归 **PASS=45 FAIL=0**（`tests/main-*.no` 仍是交互 demo，
不计入这 45），`tests/logic/l1-l3.no` 11 项断言全绿（`ALL TESTS PASSED`）。

修的过程中踩到几个**新坑**，都已写进上面的「实测约束」：

1. **`src/entity.no` 的 9 个小写全局**（`g-kind` / `g-i0` / `g-i1` / `g-s0` /
   `g-dirty` / `g-sub-*`）被四档命名诊断拒绝 —— 改名即可，函数名仍可小写。
2. **option 隐式解包**：`entity-i0` / `entity-i1` / `entity-s0` 里 `v = G-i0[h]` 直接
   把 `?i64` 赋给 `i64`，编译期报 `cannot assign ?i64 value to i64 variable 'v'`。
   改成库里的标准两段式（`v = G-i0[h]: { ok -> it \n -> 0 }`）。
3. **`(cond) { }` 是 while、`(cond) -> { }` 才是 guard**，这次又栽两次：
   - `entity-emit` 里 `(G-sub-active[i] == 1 && ...) {` 是**死循环** —— 条件一直成立，
     函数永不返回（`tests/test-l1.no` 跑到 `entity-emit` 就挂，`timeout` 才拿得住）。
   - `tests/test-kernel.no` 的 `el-add` 里 `(E-children-count[parent] == 0) {` 同样是
     while（`scene-dump` 里两处也是，只是那段是死代码没触发）。三处都改成 `->`，与
     `tests/kernel.no` 的正确版本对齐；`test-kernel.no` 随即输出 `elements: 2`。

另外 `tests/test-l1.no` 还暴露一个**编译器代码生成缺陷**（冻结工具链上同样复现，
非本轮引入，**2026-11-22 已修**）：`r rect; r.x = 10` 这种「i64 字面量写进 f64
结构体字段」会生成非法 IR —— `store double %lv.N, double* %gp.M`（`%lv.N` 是 i64
局部），clang 直接报 `defined with type 'i64' but expected 'double'`。原先绕法是
**写字面量就带小数点**（`r.x = 10.0`，函数实参同理 `rect-hit(r, 50.0, 30.0)`）；
现在 `emitSetField` 补上了 int→float 的 `sitofp`，新代码不必带 `.0`，回归见
`src/mir/f64_field_store_test.go`。

`tests/main-app.no` / `tests/main-layered.no` 在无头（dummy 视频驱动）下**不会自己
退出**，这不是缺陷：它们是**没有帧数上限的交互 demo**，而 dummy 驱动不会投递
`SDL_EVENT_QUIT`，所以主循环一直空转（`main-command` / `main-dock` / `main-tree`
都写了 `*-MAX-FRAMES` 上限，故能正常 `bye`）。用 `timeout` 观察时，到点发的
`SIGTERM` 会被 SDL 的信号处理器转成 quit 事件 —— 于是先打印 `bye` 再停在退出路径上，
看起来像「打印 bye 之后卡死」，实际是信号已被消费。

**顺带修掉一个跨模块同名全局的真遮蔽**：`src/dv.no` 的树箭头常量
`TR-OPEN = 'v'` 和 `src/components.no` 阶段33 的模型池 `TR-OPEN []i64` 同名。同时
`#` 导入两者的程序里，`TR-OPEN` 指向谁**随导入顺序变**（探针实测：`# dv` 后
`# components` → `TR-OPEN=[]`；反过来 → `TR-OPEN=[118]`，即 `'v'`）。
`tests/dva-tree.no` 的 `dv-text(ar0) == TR-OPEN` 只是碰巧靠传递导入顺序拿到了 dv
那份。已把 dv 侧改成 `TR-ARROW-OPEN` / `TR-ARROW-SHUT`（与 `TR-ARROW-W` 同族），
`components.no` 的池名不动。`src/*.no` 单文件 `no vet` 现在除 `dv-app.no` 的
7 个「装配层固有未定义」和 `pm-*.no` / `pushmod*.no` 这些内核草稿外全绿。

## 验收记录（阶段76：平台能力——resize 回写 / 文本输入 / 剪贴板）

审查里三类「非组件」缺口一次补齐，组件目录零改动：

1. **窗口 resize 回写**：拖边框 / 全屏切换后，SDL 的真窗口尺寸变了而
   `APP-WIN-W/H(WF/HF)` 还是旧值，布局按旧尺寸排到底（画面被裁切或留白）。
   `src/app.no` 新增 `app-sync-window-size()`，`app-frame()` 每帧开头调用，
   位置在 `app-window-apply-all()` 之前——显式声明尺寸的 `C-WINDOW-EXT`
   每帧仍覆盖回去（显式优先）。测试 `tests/app-resize.no` 8 项断言全绿。
2. **文本输入**：`SDL_EVENT_TEXT_INPUT` 带的是整段 UTF-8（IME 组字、死键、
   非 ASCII），按键码拿不到。shim 用事件类型 7 + 内部缓冲
   （`noui_text_take()` 读完即空）把它交给 `dv-app.no` 的 `dva-type(s)`，
   按**码点**切片喂给三级焦点：命令面板 > 输入框 > 代码编辑器。
3. **系统剪贴板**：`noui_clipboard_copy/-paste` + `app-clipboard-*`
   FFI；`dv-clipboard-hit(h,px,py)` 按 `cs-paint-clipboard` 同款几何
   （右内边距 1200、方块 2400、垂直居中）检测复制方块，命中即把
   `clip-content` 写进系统剪贴板并跳过普通点击派发。

测试 `tests/dva-input.no` 9 项断言全绿（无焦点 no-op；`'a0 中😀'` 逐码点
进入输入框；复制方块中心命中外不命中；非剪贴板组件不命中；句柄 -1 不崩）。

**测试运行器**：`./scripts/run-noui-tests.sh` 无头全量跑 `tests/*.no`
（dummy 视频/音频驱动 + `NOUI_MAX_FRAMES` 帧闸 + 退出码判定 + 并行 +
单测超时），2026-11-25 实测 **131/131 通过**。用法：

```sh
./scripts/run-noui-tests.sh                       # 全部
JOBS=8 ./scripts/run-noui-tests.sh                # 调并行度
./scripts/run-noui-tests.sh tests/app-resize.no   # 只跑指定文件
```

坑三条：`i = i + 1` 会得到 `?i64` 不能赋回 `i64`（用 `cs-inc`）；剪贴板
组件几何要等 `cs-layout` 才有值；`str.slice` 是码点索引，正好用来切
UTF-8 字符。

## 验收记录（阶段77–80：焦点遍历 / 图片精灵 / GPU 接线 / 多窗口 / CI）

审查里剩下的非组件缺口一次补齐：

1. **键盘焦点遍历（阶段77）**：Tab / Shift-Tab 环形切换输入类焦点。shim 键码
   拆槽解决 24 位截断（方向键曾失效），`dv-app.no` 的 `dva-focus-step(root,dir)`
   按视图创建序取候选（跳过禁用），编辑器 / 命令面板聚焦时让位。
   `tests/dva-focus-tab.no` 9 项全绿。
2. **图片 / 精灵（阶段78）**：最小 PNG 解码器 `src/shim/img_png.c`（zlib，
   RGBA8），`noui_img_load/size/draw_image` + Nolang 侧 `C-SPRITE` /
   `CS-IMG` 全链路。`tests/cmp-sprite.no` 8 项全绿（夹具
   `tests/fixtures/dot.png`）。
3. **GPU 后端接入主循环（阶段79）**：`app-use-gpu(1)` 后 app-init / frame /
   delay / shutdown 全部走 SDL_GPU；GPU 路径只画矩形（无纹理管线，文本 /
   图片 / 裁剪跳过）。shim 顺带修掉归一化写死 200×150 与 float/double ABI
   错位两个 bug。`tests/app-gpu.no` 在任何环境验证开关链路，有 GPU 的机器
   自动连跑两帧；dummy 驱动下只要求优雅失败。
4. **多窗口支持（阶段80）**：shim 窗口注册表 + attach 语义，既有绘制与窗口
   API 逐窗复用；事件流新增 `app-event-window()` 区分来源窗口；`app-frame()`
   把同一份 Scene 镜像到所有已开窗口（每窗尺寸自适应）。图片纹理由各窗口
   惰性创建（texture 属于 renderer，不能跨窗）。`tests/app-windows.no` 14 项
   全绿。限制：Scene 在帧首生成，副窗尺寸变化不重排坐标（详见
   ARCHITECTURE §5.73）。
5. **CI（阶段80）**：`.github/workflows/test.yml` 新增 `noui-test` job——
   macos runner、brew 装 llvm/sdl3/sdl3_ttf/coreutils、`make no`、
   `./build-shims.sh`、`./scripts/run-noui-tests.sh`（dummy 无头全量）。
   运行器实测 **136/136 通过**（阶段 81 新增能力后为 **139/139**）。

编译器侧同批修掉两个隐患：跨模块同名顶层可变绑定从「静默别名」改为硬错误
（`dup-global-xmod`，报出两处声明位置）；match arm 体内手写 let 不再穿透
全局槽位（臂局部阴影，arm 末还原）。两条的永久回归测试在 Go 套件里：
`src/build/cross_module_dup_global_test.go`（含常量/std 边界放行）与
`src/mir/arm_shadow_global_test.go`（MIR 层断言 arm 内对全域槽位 0 次写入，
并以非 arm 的一般赋值做非空洞对照；预修复行为实测为 1 次，测试会红）。

## 验收记录（阶段81：事件面与绘制原语补齐）

审查 P2「平台能力缺口」里尚未落地的项一次补齐，并把 P3 的工程化收尾
（NEXT.md、过时脚本）一并做掉：

1. **事件面扩展（阶段81）**：`shim.c` 类型码 1..24——鼠标右 / 中键按下抬起
   （8/9/10/11）、key-up（12）、触摸（13/14/15）、压感笔（16/17/18/23）、
   文件 / 文本拖放（19/20/21/22/24）。修饰键从「Shift 挤在 y bit23」升级为
   aux 字节的完整位图（Shift/Ctrl/Alt/Meta），触摸 / 笔的 aux 是压力量化
   （0..255）；触摸归一化坐标按窗口像素换算，拖放内容走独立缓冲 +
   `noui_drop_take()` 取件（读完即空，与文本输入同构）。`app.no` 新增纯函数
   `app-event-decode(e)`，事件面可被合成 i64 单测覆盖。
   `tests/app-event-decode.no` 8 项全绿。
2. **绘制原语（阶段81）**：Scene 指令新增 `CS-ROUND`(5) / `CS-SHADOW`(6) /
   `CS-IMGR`(7) 与附加参数池（半径 / 阴影偏移 / 旋转角 / 翻转位）。颜色
   透明度打通：绘制出口不再硬编码 alpha=255，统一读 `col-a(c)`（矩形 / 填充 /
   文本 / GPU 矩形），半透明主题色第一次真正生效；清屏底色仍固定不透明。
   C 侧
   `noui_draw_round_rect`（中央矩形 + 上下逐行 sqrt 收窄的圆角近似）、
   `noui_draw_shadow`（多层外扩半透明叠加）、`noui_draw_image_rot`
   （SDL_RenderTextureRotated + FlipMode）。GPU 无纹理 / 逐行管线，圆角降级
   直角、阴影 / 旋转图片跳过（README 限制同阶段79 口径）。
   `tests/cmp-scene-prims.no` 7 项全绿。
3. **字体 fallback 与 DPI（阶段81）**：`app-init` 字号先乘窗口 DPI 缩放
   （`noui_window_display_scale1000`），字体候选按 Arial → Helvetica →
   PingFang → Library/Arial → Menlo 顺序逐个尝试，全部失败才回退 DebugText
   （此前单一硬编码路径，换机器静默丢字体）。
4. **默认按钮 / Enter 提交（阶段81）**：`dva-default-submit(S,root)`——有焦点
   且带视图动作（dv-act）时，Enter 等价于点击它，走完全相同的
   派发 → 归约 → 回调路径；输入框等无 dv-act 组件不受影响。主循环把
   「无面板焦点」分支的 Enter 接到这里。`tests/dva-default-submit.no`
   5 项全绿。
5. **P3 收尾（阶段81）**：新增 `NEXT.md`（现状 + 下一步 + 约定）；删除早期
   内核拼接脚本 `gen-test.sh`（产出 kernel.no / test-kernel.no 保留为历史
   回归，README 已注明）。同批修掉 `tests/dv.no` 里唯一的「行首 `&&` 续行」
   （nolang 解析器不支持，此前被编译缓存掩盖，cmp-scene 改动触发重编后暴露），
   改为单行 `&&`。全量套件 **139/139**。

## 验收记录（阶段82：GPU 后端的纹理管线）

阶段79 起 GPU 路径只画矩形，文本 / 图片 / 圆角 / 阴影 / 旋转图静默降级或跳过。
本阶段补齐完整纹理管线并接入 `app-draw-scene`：

1. **两条 MSL 管线**：纯色 `{vec2 pos, vec4 color}`；纹理顶点额外带
   `uv` + 角点/半径字段，片段着色器 `texture.sample(smp, uv)` 乘顶点色。
   旋转在 CPU 端算四角（绕中心转 angle），flip 位翻 UV——不翻几何。
2. **纹理注册表**：PNG（SDL_image 解码）与文字（TTF 白底 alpha 蒙版，按字符串
   缓存复用）统一 id（从 1 起）。**坑**：SDL `RGBA8888` 内存序是 A,B,G,R
   （小端），Metal `R8G8B8A8_UNORM` 期望 R,G,B,A，文字纹理必须转
   `ABGR8888`，否则整幅变青。另：`num_samplers` 未声明会让 Metal 校验层报
   `missing Sampler binding at index 0`。
3. **合并绘制**：连续纯色 quad 合并成单次 draw；纹理逐条 draw；帧末 submit
   后释放 buffer、清零队列。dummy 驱动下 GPU init 失败仍优雅返回 -1。
4. **app.no 分流**：CS-TEXT/IMG/IMGR/ROUND/SHADOW 各有 GPU 出口；字体经
   `_noui-gpu-font-init`。**坑**：flip 是枚举起量，不能过 `pxi`（除 100 归零）。
5. **测试**：`tests/app-gpu.no` 扩到 13 项（开关 / 颜色通道 / 真机与 dummy
   两分支）；新增 `tests/app-draw-prims.no` 软件后端混排断言。dummy 与真机
   Metal 两路均 `ALL APP-GPU TESTS PASSED` + `ALL APP-DRAW-PRIMS TESTS PASSED`。
   像素级截帧回归（临时脚本已删）确认背景 0x2A2A38、文字纯白、plain /
   45° 旋转 / flip 几何全部正确。详见 `ARCHITECTURE.md` §5.75。

## 验收记录（阶段83：触摸 / 压感笔的事件侧语义）

阶段81 把事件码铺到 `app-poll`，本阶段补齐组件侧语义与可测性：

1. **aux 分流**：修饰键只对鼠标 / 键盘有效（`app-is-mods`），压力只对触摸 /
   笔有效（`app-is-contact`）。此前混用会让滚轮 delta 被当成 Shift。
2. **主指针统一**：新增 `dva-press(S, root, px, py)` 作为「按下」唯一入口，
   鼠标左键 / 手指（t=13）/ 压感笔（t=16）共用；抬起清拖拽与 `DVA-TOUCH`，
   移动同 hover + 拖分栏，笔轴（t=23）只更新悬停不派发点击。接触方式经
   `dva-touch()` / `app-pressure()` 暴露给视图。
3. **事件注入**：shim 加 16 深度 FIFO `noui_event_push`，dummy 驱动下也能
   端到端跑主循环；注意刻意不在 `noui_init` 清零（`dva-run` 会重新 init）。
4. **修正**：手指归一化坐标改按事件所属窗口换算（多窗口）；
   `app-draw-round-rect/-shadow/-image-rot` 不再把颜色 / flip 过 `pxi`。
5. **测试**：`tests/dva-touch.no` 11 项——分类纯断言 + 注入手指 / 笔序列
   命中按钮（状态池置位、点击计数、touch 置位与清零）全绿。
   详见 `ARCHITECTURE.md` §5.76。

## 验收记录（阶段84：拖放落点反馈）

事件码阶段81 已通，本阶段补组件语义与派发：

1. **放置区是 flag**：`F-DROP = 2048` + `cmp-drop-zone(h, on)` /
   `cmp-is-drop(h)`；任何组件都能当放置区，不需要新组件类型。
2. **会话与落点**：`DROP_BEGIN` 开会话清落点；`DROP_POSITION` 命中带
   `F-DROP` 的组件就记 `dva-drop-target()`（累加 `dva-drop-hits()`），否则
   清 -1；`DROP_COMPLETE` 以 `DV-A-DROP = 13` **复用 `dv-app-click` 出口**
   （视图据 act 区分点击与拖放，载荷用 `app-drop()` 同轮取），并归约状态池。
   没有新增主循环回调——26 个 demo / 测试无需改签名。
3. **反馈路径**：视图渲染时查 `dva-drop-active()` / `dva-drop-target()` 画
   高亮；计数器给调试用。
4. **测试**：`tests/dva-drop.no` 13 项——标记读写、注入
   `BEGIN→POS×2→FILE→COMPLETE` 端到端（收到 `DV-A-DROP`、落点 key、TOGGLE
   生效、会话清空）、裸 COMPLETE 不派发，全绿。详见 `ARCHITECTURE.md`
   §5.77。

## 验收记录（阶段85：字体回退列表产品化）

`app-init` 里硬编码的 5 条字体路径升级成可声明的候选清单 + 运行期 DPI 重开：

1. **候选清单（C 侧持有，逐条 malloc）**：两个 shim 各提供
   `*_font_cands_add/clear/count/at`——条目数组按需翻倍扩容（初始 8 条），
   每条路径单独 `strdup`，**条数与单条长度都没有上限**；`add` 返回 0 只发生
   在空串或 malloc 失败。配套内置平台默认
   `*_font_defaults_count/at`（5 条，原 app-init 硬编码迁移而来）。Nolang 侧
   `app-font-add / clear-cands / cand-count / cand(i) / defaults-count /
   default-at(i)` 只做后端分发；`app-font-try-all(fs)` 先候选后默认按序尝试，
   成功即停并由 C 记录路径与字号。空清单自动走内置默认。
2. **运行期重开**：`app-font-reopen()` 用最近一次成功路径、`16pt × DPI 缩放`
   重开（夹紧 ≥1）；无已知路径返回 0、保持现状。GPU 后端重开会顺带释放文字
   纹理缓存（字号变了旧蒙版不能复用），图片纹理不动。
3. **语言约束（重要）**：Nolang 存不住多字符串状态——模块级 str 数组不能
   `.push`/下标写、普通 str 全局在函数内赋值不持久、str 元素 `.len()` 会打崩
   codegen。所以「清单类状态」只能下沉 C，这与 `noui_event_push` 事件注入
   FIFO 是同一个理由。详见 `ARCHITECTURE.md` §5.78 的坑备忘。
4. **测试**：`tests/app-font-list.no` 全绿（本机未装那些字体，走不可用双分支
   断言）；两组专测清单存储：连加 32 条全部收下、可回读、空串被拒；1200+
   字符的单条路径照收（旧的定长表会静默截断）。全量套件 **143/143**。

## 验收记录（阶段86：代码审查修复）

本阶段不新增组件，按一次全量审查（3 个 Explore 子代理 + 主线程复核 + 独立重跑
`grep FAILED`）修掉一批「测试全绿也看不见」的问题：判定机制、坐标 ABI、多窗口
稀疏槽位、裁剪重复绘制、字体失败路径与事件打包溢出。全量套件 **143/143** 真绿
（runner 同时扫 `FAILED` 标记；分支内 `exit(1)` 实测被吞，不能只信退出码）。

1. **runner 判定修实**：`run-noui-tests.sh` 的单测工作器除超时 / 退出码外，还
   扫日志里的 `FAILED` 标记——Nolang 的 match 分支内 `exit(1)` 实测不会结束进程
   （探针：分支内 `exit(1)` 后仍打印 after、rc=0），旧判定会把这类失败当通过。
   这一改立刻让一直存在的 `app-event-decode.no` 失败现形（不是回归）。
2. **事件语义对齐**：`app-event-decode` 对键盘事件（type 4/12）把 y 显式归零——
   键码占用 bit56..79（x = lo|hi<<24），y 位段只是键码高位，旧代码保留它会让
   「y==0」断言失败；y 对键盘不携带信息。
3. **坐标 ABI 收窄**：`noui_draw_rect/-draw-text/-draw-round-rect/-draw-shadow`
   四处形参从 `float` 改 `double`（声明同步）。Nolang 的 f64 到 LLVM double 不会
   自动收窄，C 侧 float 形参会读到 NaN box 的低 32 位（坐标被归零）。
4. **关窗 UAF**：`noui_window_close` 把纹理 purge 移到 `SDL_DestroyRenderer` 之前
   （先销毁 renderer 会留下悬垂纹理引用）。
5. **字体失败路径**：两个 shim 的字体打开改为「先 Open 新的，成功后置换旧的」，
   候选失败时保留现有字体；GPU 重开额外清空 `g_texts[]` 文字缓存条目（free key、
   id=0），`text_load` 命中前校验 `g_tex[id-1]` 非空，避免返回悬垂 id；两个后端
   quit 时连候选清单逐条 free（含指针数组）；`noui_init` 顺手清拖放载荷缓冲；
   两个头文件补齐阶段85 的字体 API 原型（此前只有 .c 定义）。
6. **滚动容器重复绘制**：`cs-paint` 通用容器臂与叶子兜底都排除 `C-SCROLL`
   （layout 侧早已排除）——否则滚动面板被无裁剪画两遍，半透明像素叠出杂影。
7. **多窗口稀疏槽位**：新增 `_noui-window-alive/first-alive/max-id`；镜像绘制
   按最大存活 id 扫描并跳过空洞（count 会撒谎：存活 2 和 3 时 count=2）；close
   后用 first-alive 恢复当前窗；逐窗循环回主窗时补一次尺寸对齐，避免布局 /
   命中沿用最后画的窗口尺寸。
8. **事件面加固**：APP-WHEEL 只在 type==5 写入（不再被所有事件的 aux 覆盖）；
   注入事件弹出时补 `g_event_win` / `g_quit`；`ev_pack` 改用 unsigned 累加
   （aux 最高位移进符号位时有符号左移是 UB）；GPU 取不到 swapchain 时也提交
   command buffer；拖放 POS 仅在会话中更新落点、COMPLETE 无条件取走载荷、
   `dva-run` 收尾清 ACTIVE/TARGET/PX/PY 与残留载荷。
9. **测试修正**：`tests/app-event-decode.no` 里 `200*B56` 在 Nolang 带符号 i64
   求值期溢出成乱码（该测试此前一直被 FAILED 掩盖）；改为按位型减 2^64 折叠，
   压感笔用例取 127。键盘 y==0 断言随第 2 条真正生效。

## 验收记录（阶段87：接入 CI）

把 `no/.github/workflows/test.yml` 的 `noui-test` job 从 `if: false` 转为正式执行，
这是「代码完成后唯一剩下的流程项」。

1. **job 启用**：移除 `if: false`；`runs-on: macos-latest`（arm64，与
   `build-shims.sh` / `ccwrap.sh` 默认的 `/opt/homebrew/opt/llvm`、
   `/opt/homebrew/opt/sdl3*` 前缀一致）。用 Ruby 解析校验 YAML：job 键为
   `runs-on` / `timeout-minutes` / `steps`，无残留 `if`。
2. **超时按实测放宽**：本机 `JOBS=4 ./scripts/run-noui-tests.sh`（模拟 4 核 runner）
   全程 9 分 59 秒，**143/143 通过、0 超时**——远超 GitHub 默认 360s，所以显式
   设 `timeout-minutes: 20`。编译是主要开销（143 个测试各自调 clang），不是测试卡死。
3. **加一步工具链自检**：brew 装完打印 clang 版本并 `ls` SDL3 / SDL3_ttf 头文件，
   避免「brew 包名或安装布局变化」表现为下游编译错误。zlib 头文件由 macOS SDK 提供，
   链接期 `-lz`，无需额外 brew 包。
4. **判定说明同步**：runner 头部注释原来只写「退出码 0 即通过」，已改为说明
   退出码 + `FAILED` 双通道的必要性（分支内 `exit(1)` 会被吞，见阶段86）。
5. **仍未验证的部分**：GitHub runner 上的 brew 包版本与真实墙钟只能等首次运行结果；
   本地等价复验（JOBS=4）已通过。若 CI 因 runner 环境差异失败，按日志目录逐条排查，
   不要直接回退 job。

## 验收记录（阶段88：剩余审查项收尾）

阶段86 报告里「中低优先级」之外还留了两条具体修法没落地，本阶段补齐；另外清掉
一处死代码。全量套件 **143/143**（`app-font-list.no` 新增断言后重跑）。

1. **字体重开保持相对字号**：两个后端的 `*_font_reopen` 原来硬编码
   `16.0 × scale`，与应用实际声明的字号无关——若以 20pt init、scale 翻倍会得到
   32pt 而不是 40pt。改为以 `g_font_pts`（最近一次成功打开的字号）为基准，
   失败回落 16pt，scale 下限 1。回归断言加在 `tests/app-font-list.no`：
   20pt init + `_noui-font-reopen(2000)` 必须得到 40pt（无该字体路径的环境双分支
   跳过，不绑死 macOS）。
2. **输入焦点跟随事件源窗口**：`dva-run` 每帧 poll 后用 `app-event-window()` 对齐
   「当前窗」并同步该窗尺寸，再做命中测试 / hover。此前 `app-event-window()`
   定义了无人调用，多窗口镜像下次窗输入会拿主窗几何去命中（阶段87 末尾已把
   APP-WIN-* 对齐回主窗，正好放大了这个错位）。
3. **删除死代码 `noui_gpu_should_quit`**：它从未被调用，却会 `SDL_PollEvent`
   抽干事件队列——一旦误接就会和软件 poll 抢事件。从 .c/.h 一并移除。
4. **遗留边界（非缺陷）**：指针 / 悬停状态仍是全局单份（DVA-PX/PY/MOUSE），
   多窗口是「同一份 Scene 镜像」模型下的已知取舍；已在 §5.82 记录。
