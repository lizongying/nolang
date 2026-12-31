# Release — 发版流程

> ⚠️ **与红线冲突时以 [`m00-redlines.md`](m00-redlines.md) 为准。**
> 关键差异：本仓库常有多个 session 同时改同一棵树，因此**禁止 `git add -A`** ——
> 发布提交只包含 `HISTORY.md`、文档站历史镜像，以及用户**逐项确认**的改动。

## 目的

把「发版」这件容易出错的事固化为固定流程：**检查最高本地 tag 是否已有已发布 release** → 推导版本号 → 写 HISTORY.md → **停下来问用户** → 打 tag 并推送。
若上次 tag 的 release action 失败（最高本地 tag 查不到对应 release），不 +1，而是复用当前 tag 并强制重推以重新触发 CI。

**不绑定任何具体仓库**：仓库根、remote、分支都由脚本在运行时用 `git rev-parse --show-toplevel` /
`git remote get-url origin` 探测，脚本从仓库内任意子目录执行都可以。只对「仓库根有 `HISTORY.md`
+ `history.sh`、push tag 触发 CI」这一类布局有效；换仓库只需改脚本里的 `HISTORY_FILE` 常量。

关键机制：GitHub Actions 在 tag push 时**不带参数**执行 `history.sh`，它会抓取 HISTORY.md 中
**第一个 `## ` 段落**作为 Release 正文。所以新条目必须插在最顶部，且标题要与 tag 完全一致。
详见 `references/release-pipeline.md`。

## 何时使用

- 用户说 `publish`、`发版`、`发布`、`release`、`打个 tag`、`发个版本`
- 用户直接给版本号（完整或残缺都可），如 `发版 v0.3.0`、`publish 0.3`、`发 1`
- 用户要求更新/补写 HISTORY.md 的发布条目

下文把本 skill 所在目录记作 `<skill-dir>`（即这份 SKILL.md 所在的目录）。
所有命令都在**目标 git 仓库内**执行，无需 `cd` 到根目录。

## 工作流

### 0. 前置检查：分清「本次发版的改动」与「并发 session 的在飞改动」

先跑固定探针（一条命令，只读、默认不联网）：

```bash
python3 <skill-dir>/scripts/release.py status
```

输出 `repo / branch / origin / head / sync / last tag / working tree / log` 各一行。
`sync` 是相对上游（无 upstream 时退回 `origin/<branch>`）的 ahead/behind，默认用本地远端引用；
加 `--fetch` 会先 `git fetch origin` 刷新（SSH 远端可能触发读私钥审批），`--commits N` 调最近提交条数
（默认 5，`0` 跳过）。仓库现状一律以它为准，**不要临场拼** `git status && git rev-parse ... &&
git fetch ...` 之类的命令串。

`plan` 会跑 `git status --porcelain`，脏工作树**不中断**流程。但这仓库经常有多个 session
同时改同一棵树，所以**禁止 `git add -A`**：它会把别人的在飞改动一起卷进发布提交。
发布提交只应包含 `HISTORY.md`、文档站历史镜像，以及用户**逐项确认过**的待发布改动。

`plan` / `apply` 会列出其它脏文件。逐个核对：属于本次发版的记下路径，第四步显式 `git add`；
不属于的（临时产物、别人正在改的文件）**留在工作树里不动**——别提、别删、别顺手提交。

### 1. 解析版本（先检查最高本地 tag 是否已发布）

```bash
python3 <skill-dir>/scripts/release.py plan [--version vX.Y.Z] [--no-release-check]
```

只读，输出：仓库根、当前分支、origin、工作树状态、上一个 tag、本次 tag、
`commits since <last tag>`、待执行命令（含发布页 URL，由 origin 推出）。
不带 `--version` 时按惯例**末位 +1**（`vX.Y.Z` → `vX.Y.(Z+1)`）。
仓库里**没有任何 `vX.Y.Z` tag**（全新仓库）时不报错，初始版本取 **`v0.1.0`**：
`last tag` 显示 `(none)`，`commits since repo start (no tag)` 列出全部提交；显式 `--version` 仍优先。

**`plan` 会先联网确认「最高本地 tag 是否已经发布」**——按 tag 精确查询公开 API
`https://api.github.com/repos/<owner>/<repo>/releases/tags/<最高本地 tag>`（不需要 token；
`gh` 只在 curl 不可用时介入，以及用于确认匿名 404 —— 装了但未授权的 `gh`（HTTP 401）**不会**覆盖
curl 的结论），按 HTTP 状态码判定：

- **200（该 tag 已有已发布 release）**：上次发版成功，走正常 +1 流程。
- **404（该 tag 查不到 release）**：说明 **tag 推上去后 release action 失败了**。此时 `plan` **不会 +1**，而是直接复用当前这个 tag，并打印一段
  `!!! RELEASE CHECK !!!` 与**强制重推命令**。
  因为重推会用 `git tag -f <tag>` 把 tag 对齐到当前 HEAD，**tag 之后的新提交会被折叠进同一个 release**，
  所以**必须同步更新 HISTORY.md**（用 `apply --version <tag> --update-existing` 重写现有 `## <tag>` 段落正文，
  把新提交归纳进去），**不要新增版本号段落**。随后按强制重推命令：提交 → `git tag -f` → `push origin <branch>` →
  删远端旧 tag → `push origin <tag>` 重新触发 CI。
- 查不到（非 GitHub 远端 / 离线 / 私有未授权）：退回普通 +1 流程。

本地已经知道要问哪个 tag，所以这个端点**可直接寻址、无歧义**；而 `/releases/latest` 按**发布时间**排名，
本仓库会为**工具链**单独发 release（例如 `llvm-22.1.8-windows`），这类与版本号无关的 release 只要比版本
release 更晚就会顶掉 `latest`（实测：最高本地 tag 是 `v0.4.4` 时 `latest` 回 `llvm-22.1.8-windows`），
所以不要用它做判断。

只需要 HTTP 状态码，正文用 `-o /dev/null` 丢弃、再加 `--compressed`（约 18.6 KB → 2.3 KB）。

离线或非 GitHub 远端想跳过联网检查，加 `--no-release-check`。

一个 `curl` 就能自行复核 `plan` 的结论：

```bash
git tag --list 'v*' | sort -V | tail -1        # 最高本地 tag
curl -sS --compressed -o /dev/null -w '%{http_code}\n' \
  https://api.github.com/repos/<owner>/<repo>/releases/tags/<最高本地 tag>
```

`200` = 已发布（+1 的前提）；`404` = 未发布 ⇒ 走上面的复用 tag 分支，即使 `plan` 没提示也要按这个分支
处理；只有离线或非 GitHub 远端才允许跳过。

用户给的版本号可以是**不完整的**，脚本会自动补全成 `vMAJOR.MINOR.PATCH`，并在输出里打一行 `note:` 说明补全结果：

| 用户输入 | 实际使用 |
| --- | --- |
| `0.2.33` / `v0.2.33` | `v0.2.33` |
| `0.3` / `v0.3` | `v0.3.0` |
| `1` / `v1` | `v1.0.0` |

**给用户看的版本号一律用补全后的完整形式**（`v0.3.0`，不是 `0.3`），包括确认信息、
HISTORY.md 标题、tag 名和 commit message。

### 2. 起草变更日志（英文、conventional commit 风格）

以 `plan` 输出的 `commits since <last tag>` 为依据归纳条目。**正文一律用英文**，格式严格为：

```
- feat(mir): implement tagged enums and fix option unpacking
- fix(checker): resolve self in flattened method call receivers
- docs(syntax): document enum and struct field annotations
```

规范：

- 每条 `- <type>(<scope>): <description>`；type 取自
  `feat|fix|refactor|perf|docs|test|build|ci|chore`；scope 沿用 `plan` 输出里已有提交的模块名，别凭空编
- description 用**小写祈使动词**开头（add / fix / implement / remove …），句尾不加句号
- 合并同类项，把几十条提交压成 5–10 条读得懂的变更；不要把 commit 列表原样搬上去
- 只用 bullet，不要子标题；不要写中文

拿不准时把草稿给用户看，别自己拍板。

### 3. 写入 HISTORY.md

```bash
python3 <skill-dir>/scripts/release.py apply --version vX.Y.Z --body-file /tmp/notes.md
```

（`--body-file` 省略则从 stdin 读；加 `--dry-run` 只打印结果不落盘。）

脚本会挡住三类问题：重复版本、空正文、以及**非英文 / 不符合 conventional 格式的条目**
（exit 3，逐行报 offending line）。看到 exit 3 就按提示重写，不要用 `--allow-non-english` 绕过。
写完后脚本还会再查一次工作树：除 HISTORY.md 与文档站历史镜像（CN `docs/docs/history.md` + EN `docs/i18n/en/docusaurus-plugin-content-docs/current/history.md`）之外的脏文件**不再报错**，`apply` 只列出它们，**不会**自动提交；这些改动是否进本次发版，由你在第 4 步显式 `git add` 决定。

`apply` 在写入根 `HISTORY.md` 的同时，会把同一 `## vX.Y.Z` 段落**镜像写入文档站历史页**（中文 `docs/docs/history.md` 与英文 `docs/i18n/en/docusaurus-plugin-content-docs/current/history.md`）。每个目标保留各自的 frontmatter / 标题 / 导言，版本段落 body 共用（英文 conventional-commit 行本身语言中立）；EN 档若不存在则由 `apply` 用其 locale 前綴自动建立。因此执行完 `apply` 后，工作树预期多出这两个 docs 历史档的改动——脚本已将其列入允许清单，不会误报 exit 2。

写完立刻验证 CI 视角：

```bash
python3 <skill-dir>/scripts/release.py verify
```

输出必须正好是刚写的那一段。若打印的是旧版本内容，说明插入位置错了，先修再继续。

### 4. 停下来，向用户确认（强制）

在动手 push 之前，把下面三样一次性列给用户并等明确答复：

1. 版本号（含上一个 tag，便于核对）
2. HISTORY.md 新增段落全文
3. 将依次执行的命令（**commit message 直接用本次 HISTORY.md 版本段落内容**）：
   ```bash
   python3 <skill-dir>/scripts/release.py body --version vX.Y.Z > /tmp/release-msg.txt
   git add HISTORY.md docs/docs/history.md docs/i18n/en/docusaurus-plugin-content-docs/current/history.md
   # 仅当用户逐项确认「这些改动属于本次发版」时，才把它们显式加入：
   # git add path/one.no path/two.go
   git commit -F /tmp/release-msg.txt
   python3 <skill-dir>/scripts/release.py tag --version vX.Y.Z
   git push origin main
   git push origin vX.Y.Z
   ```

此时工作树里会有 HISTORY.md、文档站历史镜像，以及发版前就存在的待发布改动（`apply` 已列出）。
这些改动**不会**自动进提交。只有用户逐项确认后，才把对应路径显式 `git add`；若清单里有**明显不该进这次发版的文件**（临时调试产物、别人正在改的文件），在确认时向用户点出，默认**不提交**。

**未获确认前，不得执行 add / commit / tag / push 中的任何一步。**

### 5. 确认后执行（每步前先重查真实状态）

仓库里可能有并行 session 在动 git。**不要假设几分钟前看到的状态还是当前状态**，
在提交前和推送前各查一次：

```bash
git status --porcelain            # HISTORY.md + 文档站镜像 + 发版前就存在的待发布改动
git log -1 --oneline              # HEAD 是否是预期的最后一个业务提交
git tag --list vX.Y.Z             # 本地 tag 是否已存在
git ls-remote --tags origin vX.Y.Z   # 远端 tag 是否已存在
```

据此分三种情况处理：

- **正常**：`python3 <skill-dir>/scripts/release.py body --version vX.Y.Z > /tmp/release-msg.txt`（commit message = 本次 HISTORY.md 版本段落）→ `git add <用户确认的路径>` → `git commit -F /tmp/release-msg.txt` → `python3 <skill-dir>/scripts/release.py tag --version vX.Y.Z`
  → `git push origin <branch>` → `git push origin vX.Y.Z`
- **commit 已存在**（`git commit` 回 `nothing to commit`）：说明别处已经提交了。
  不要重试、不要 `--amend`，直接核对 `git log -1 --stat` 确认内容对得上，然后只补 `python3 <skill-dir>/scripts/release.py tag --version vX.Y.Z` 和 push。
- **tag 已存在**（本地或远端）：先分辨是哪种情况：
  - **正常发版撞车**（release 已经成功、只是想又打一个同名 tag）：停下来告诉用户，改用更高的版本号重新走流程。**不要** `-f` 覆盖已有 tag。
  - **release action 失败**（`plan` 报 `!!! RELEASE CHECK !!!`，即最高本地 tag 没有对应 release）：
    这**不是**撞车，而是上次推 tag 后 CI 没建成 release。此时**复用当前这个 tag**（不 +1）。
    `plan` 会列出 tag 之后的新提交——先把它们归纳进现有段落：`apply --version <tag> --update-existing`（重写 `## <tag>` 正文，不新增版本号）。
    然后按 `plan` 给的强制重推命令走：`git add <用户确认的路径>` → `git commit` → `python3 <skill-dir>/scripts/release.py tag --version <tag> --force`（tag 对齐到含新提交的 HEAD）
    → `git push origin <branch>` → `git push origin :refs/tags/<tag>`（删远端旧 tag）→ `git push origin <tag>` 重新触发 CI。
    这是唯一允许对同名 tag 施 `-f` / 删远端重推的场景，目的是重跑失败的 action，不是篡改已发布的版本。

顺序固定：先提交、再 `push origin <branch>`、最后 `push origin <tag>`。
（分支名以 `plan` 输出的 `branch:` 为准，不要写死 `main`。）
只推 tag 不推分支会导致 CI checkout 拿不到 HISTORY.md 更新，Release 正文会出错。

推送后核对远端确实收到（`git ls-remote origin refs/tags/vX.Y.Z`），
再告知用户 CI 已触发，并把 `plan` 输出的发布页 URL 给出去便于跟进。

## 硬性规则

- **工作树不干净不中断，但绝不 `git add -A`**：脏文件里只有用户逐项确认的才进发布提交，其余（尤其并发 session 的在飞改动）**留在工作树**。清单出现不该进发版的文件时，在确认环节点出，默认不提交。
- 不确认不推送。版本号、日志内容、命令三者都要用户点头。
- 只改写 `HISTORY.md` 与文档站历史镜像两个文件（`docs/docs/history.md` 中文 + `docs/i18n/en/docusaurus-plugin-content-docs/current/history.md` 英文；英文档由 `apply` 自动建立/同步）；不要顺手改代码、不要改版本号常量（版本由 CI 用 ldflag 注入）。
- 文档站历史页（CN + EN i18n）应与根 `HISTORY.md` 保持一致：每次 `apply` 自动同步新版本进两个目标；若发现历史段落缺失（例如曾漏同步），执行 `python3 <skill-dir>/scripts/release.py sync-docs` 一次性补齐——它把根 `HISTORY.md` 的所有 `## vX.Y.Z` 段落幂等镜像进两个目标（已存在的原地重写、缺失的插入或新建，旧→新序处理保证最新版在顶），可放心重跑。
- HISTORY.md 正文**只写英文**，且必须是 `- type(scope): description`；中文条目直接重写，不要绕过 lint。
- 新条目永远是 HISTORY.md 中第一个 `## ` 段落。
- 已在远端存在的 tag **不要复用于正常发版**；正常流程下脚本会拒绝，此时改用更高的版本号并告知用户。永不 `-f` 覆盖已成功发布的 tag。
- **例外：release action 失败**。当 `plan` 检测到最高本地 tag 没有对应的已发布 release（`!!! RELEASE CHECK !!!`），
  说明上次 tag 推上去但 CI 失败了——此时**必须复用当前 tag而不是 +1**，并按强制重推命令删远端旧 tag 重新 push 以重新触发 action。
- **提交前与推送前各重查一次真实状态**（`git status` / `git log -1` / `git tag --list`）——
  仓库常有并行 session，`git commit` 报 `nothing to commit` 就是它已经替你提交了。
- 刷新 MIR 后端 golden 基线（REGRESS）前，必须先让 `no test test-std/src/` 与语料 build 冒烟全绿：
  基线冻结于 2026-09-22（63895e59），其后大量 commit 未刷新，REGRESS 数字不可全信、须逐档二分；
  只有 `no test` 跑通后的基线才可信，故把「`no test` 跑通」作为刷新基线的前置条件纳入发版流程。
- commit message **用本次 HISTORY.md 版本段落内容**（由 `release.py body --version vX.Y.Z` 输出，经 `git commit -F /tmp/release-msg.txt` 写入）；不再写死 `chore(release): vX.Y.Z`。
- 若用户只要「写日志、先别发」，执行到第 3 步为止，明确说明尚未提交、未打 tag。

## 退出码

| code | 含义 | 应对 |
| --- | --- | --- |
| 0 | ok | 继续 |
| 2 | 保留给特殊情况（脏树不再是障碍，不会回 2） | 一般不出现 |
| 3 | 日志正文非英文或格式不合规范 | 重写条目 |

## 发布后自动通知 nohub

release workflow 在创建 GitHub Release 之后会调用共享 composite action
`lizongying/nolang/.github/actions/notify-nohub@main`（token 取 `secrets.NOHUB_DISPATCH`），
向 `lizongying/nohub` 发送 `repository_dispatch`（`event_type: release-published`，
payload `{repo, tag, host}`）。

nohub 侧 `.github/workflows/release-dispatch.yml` 接收后，会把
`repos/github.com/<owner>.noml` 中对应仓库行的行尾版本注释改成 `; <tag>`
（例如 `'norust',; v0.1.2`），建分支并自动向 `repos` 分支提 PR，随后走
`validate → auto-merge → sync`，且只同步该行对应的仓库。因此发版后**不需要**再手工改 nohub 种子文件。

- 调用方仓库需要 Actions secret `NOHUB_DISPATCH`（对 `lizongying/nohub` 有 `Contents: write` 的 token）；
  nohub 仓库自身还需要该 token 带 `Pull requests: write`（用于建 PR）。
- 其他作者在自己的 nohub fork 上复用同一份 workflow，调用 action 时传 `target: <author>/nohub`；
  fork 只改作者自己的 `repos/github.com/<owner>.noml`，并用作者 token 跨仓向上游 `repos` 提 PR。
- 手动补跑：在 nohub 的 Actions 页面运行 `release dispatch (repos)`（`workflow_dispatch` 输入 repo/tag）。

## 后续步骤：公开到 nohub（可选）

版本 tag 推送、release CI 触发之后，若还要让仓库出现在 nohub 索引里，接着加载
[`m94-nohub.md`](m94-nohub.md)。收录与发版互不强制依赖——也可以单独做收录，但「发版 → 收录」是常见顺序。
两者都涉及不可逆 git 操作，同样遵守红线：禁 `git add -A`、每步等用户确认。

## 参考

- `references/release-pipeline.md` —— CI 细节、`history.sh` 行为、回滚 tag 的方法
- `scripts/release.py` —— `status` / `plan` / `apply` / `verify` / `body` / `tag` / `sync-docs` 子命令；`status`、`plan`、`verify`、`body` 只读（`status` 是仓库现状速览，`body` 输出某版本的 HISTORY.md 段落，用作 `git commit -F` 的提交信息）
