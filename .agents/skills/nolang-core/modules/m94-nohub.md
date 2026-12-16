# 公开到 nohub（nohub 收录）

> **定位**：本模块是 [release](m92-release.md) 之后的**可选后续步骤**——版本发布完成后，若要把仓库公开到
> nohub 索引，再加载本模块。它也可以在未发版时单独使用（收录与发版互不强制依赖）。
> 与红线冲突时以 [`m00-redlines.md`](m00-redlines.md) 为准（尤其 `git add -A` 与 checkout/reset/stash 禁令）。

## 概述

nohub 是「只索引、不存码」的社区包注册中心。把一个 Nolang 仓库公开到 nohub **不是**往你的仓库里推代码，而是在
`lizongying/nohub` 的 **`repos` 孤儿分支**上的 `repos/<host>/<owner>.noml`（作者收录记录）里加一条你的仓库短名，
然后由作者本人以 `repos` 为 base 开 PR。合并后，你的仓库就会被 nohub 收录索引，别人可以用 `no search/info/docs` 找到它。

本模块只讲**使用者要做什么、要满足什么要求**。它不替用户执行不可逆的 git 操作（add / commit / push / 开 PR）——
这些必须由用户逐步确认后自行完成。

## 关键事实（动手前必读）

- 🔴 **作者记录已迁至 `repos` 孤儿分支**：`main` 上不再有 `repos/` 目录；编辑与开 PR 都在 `repos` 分支上进行，PR 的 base 必须是 `repos`（不是 `main`）。合并进 `repos` 后由该分支的 `sync-repos.yml` 转发触发 `main` 的 `sync.yml` 做同步。
- 作者记录路径即身份：`repos/github.com/<owner>.noml` 只能由 GitHub login 为 `<owner>` 的人创建/修改/删除。别人代提的 PR 不会被接受。
- 元素是仓库**短名**（如 `nolang`），对应 `https://github.com/<owner>/<short-name>`；也可写成对象覆盖 `branch` / `workspace` / `status` / `sync`。
- 先看 `repos` 分支上目标文件的当前内容，已有条目不要重复添加：`nolang`、`notools`、`nohub`、`noui`、`noedit`、`nossh` 已在 `lizongying` 名下。
- nohub 自身不提供检索命令；检索在 `no` 里完成。收录是否生效，以合并后的索引为准。

## 工作流

### 第 1 步：确认仓库满足四项要求

提交前逐项自查（详见 [`../references/nohub-admission-checks.md`](../references/nohub-admission-checks.md)）：

1. **仓库存在且公开**：`https://github.com/<owner>/<repo>` 可访问；你的账号对其有 push 权限。
2. **作者匹配**：目标文件路径里的 `<owner>` 等于你的 GitHub login。
3. **仓库根有 workspace.noml**：位于仓库根，是纯字符串映射（包名 → 相对路径），至少一个键。
4. **至少一个 package**：`workspace.noml` 每个键对应的包目录里有 `package.noml`，且 `name` 与键一致。

单包仓库可省略 `workspace.noml`、改在根目录放 `package.noml`——但本流程按「根有 workspace.noml 且至少一个 package」为准。

### 第 2 步：编辑作者记录

在 nohub 仓库（默认 `/Users/lizongying/IdeaProjects/nohub`）的 **`repos` 分支**上，对 `repos/<host>/<owner>.noml` 追加一条：

```noml
[
  'nolang',
  'notools',
  'my-new-repo',        ; 字符串元素 = 全部缺省配置
]
```

需要覆盖配置时用对象元素：

```noml
[
  {
    name: 'my-new-repo'
    branch: 'main'
    workspace: '/workspace.noml'
    status: 'active'
    sync: {
      schedule: 'daily'
      timezone: 'Asia/Shanghai'
    }
  },
]
```

命名与缩进遵循 `no fmt`：数组元素带尾随逗号，成员无逗号，2 空格缩进。改完跑 `no fmt -d <file>` 确认无差异。

### 第 3 步：开 PR（由用户执行）

- 基于最新 `repos` 分支新建分支，只提交作者记录文件的改动；**PR 的 base 选 `repos`，不要选 `main`**。
- PR 标题建议 `feat(repos): add <owner>/<repo>`，正文说明仓库用途与包清单。
- 必须用户本人确认后再 `git add <具体路径>` / `commit` / `push` / 开 PR。禁止 `git add -A` 与任何 checkout/reset/stash/restore/clean。
- 若 `gh` token 失效，改用 git credential（keychain）push，再由用户在网页端开 PR。

### 第 4 步：PR 检查与收录生效

PR 提交后会有一个自动检查，核对你的仓库是否满足上面四项要求；检查不通过会标红，按
[`../references/nohub-admission-checks.md`](../references/nohub-admission-checks.md) 的失败对照表修正后再推送。
检查通过并合并后，仓库即被收录；稍后用 `no search <包名>` 验证能否检索到。

## 版本自动更新（release → nohub PR）

仓库收录后，版本号不需要手工改 nohub 种子。每个 Nolang 仓库的 release workflow 在发布 Release 后调用
共享 composite action `lizongying/nolang/.github/actions/notify-nohub@main`，用 Actions secret
`NOHUB_DISPATCH` 向 nohub 发 `repository_dispatch`（`event_type: release-published`，
payload `{repo, tag, host}`）。nohub 的 `.github/workflows/release-dispatch.yml` 接收后：

- 校验 repo/tag 格式，并确认对应 release 真实存在；
- 只改 `repos/<host>/<owner>.noml` 中该仓库条目行的行尾注释：`'norust',` → `'norust',; v0.1.2`；
  找不到条目直接报错，不会自动新增收录；
- 建分支 `chore/release-<repo>-<tag>` 并向 `repos` 分支提 PR，之后走 `validate → auto-merge → sync`；
- 行尾注释计入条目文本，`changed-repos` 只同步这一行对应的仓库，不会退回全量；
- 同分支已有 open PR 时只更新分支；版本注释已是该 tag 时跳过。

凭证与 fork：

- 作者仓库需要 Actions secret `NOHUB_DISPATCH`：对 `lizongying/nohub` 有 `Contents: write` 的 token
  （fine-grained PAT 选 `lizongying/nohub` 勾 `Contents: Read and write`，或 classic PAT 勾 `repo` / `public_repo`）；
- nohub 仓库自身还需要该 token 带 `Pull requests: Read and write`（`release-dispatch.yml` 用它建 PR，
  PR 作者即 token 所属用户，`validate` 按作者校验 owner）；
- 其他作者在自己的 nohub fork 上复用同一份 workflow，调用 action 时传 `target: <author>/nohub`；
  fork 的 `release-dispatch.yml` 只改 `repos/github.com/<owner>.noml`，并用作者本人的 token
  跨仓向 `lizongying/nohub` 的 `repos` 分支提 PR（PR 作者=作者本人，天然通过 validate）；
- 手动补跑：在 nohub 的 Actions 页面运行 `release dispatch (repos)`（`workflow_dispatch` 输入 repo/tag）。

## 资源

- [`../references/nohub-admission-checks.md`](../references/nohub-admission-checks.md) —— 四项要求的判定规则、失败对照、noml 字段约束与开 PR 前自查方法。
- [`../scripts/precheck-nohub.sh`](../scripts/precheck-nohub.sh) —— 开 PR 前的本地自查脚本（只读检查作者记录格式与重复元素；网络项给出手工验证命令）。
