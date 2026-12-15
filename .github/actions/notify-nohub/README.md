# notify-nohub

发布 release 后通知 nohub 更新版本注释并自动提 PR 的 composite action。

## 用法

在发布 release 的 workflow 最后一步调用（`release` / `publish` job 内，release 创建之后）：

```yaml
      - name: Notify nohub
        uses: lizongying/nolang/.github/actions/notify-nohub@main
        with:
          token: ${{ secrets.NOHUB_DISPATCH }}
          # tag 默认取 github.ref_name；手动触发带 inputs.tag 时显式传入：
          # tag: ${{ inputs.tag || github.ref_name }}
```

## 机制

1. action 向 `target`（默认 `lizongying/nohub`）发送
   `repository_dispatch`：`event_type: release-published`，
   `client_payload: { repo, tag, host }`。
2. nohub 的 `.github/workflows/release-dispatch.yml` 接收后：
   - 校验 repo/tag 格式与 release 真实存在；
   - 修改 `repos/<host>/<owner>.noml` 中对应条目行的行尾版本注释，例如
     `'norust',` → `'norust',; v0.1.2`；
   - 建分支 `chore/release-<repo>-<tag>`，向 `repos` 分支提 PR；
   - 后续走 `validate` → `auto-merge` → `sync`，且只同步该行对应的仓库。
3. 同分支已有 open PR 时只更新分支，不重复建 PR；版本注释已是该 tag 时直接跳过。

## 凭证

- 调用方仓库需配置 Actions secret **`NOHUB_DISPATCH`**：对目标 nohub 仓库有
  `Contents: write` 权限的 token（fine-grained PAT 选 `lizongying/nohub` 勾
  `Contents: Read and write`，或 classic PAT 勾 `repo` / `public_repo`）。
- nohub 仓库自身还需同一个 token 具备 `Pull requests: Read and write`，
  因为 `release-dispatch.yml` 要用它建 PR（作者为 token 所属用户，`validate` 据此校验 owner）。

## 其他作者（fork nohub）

同一份 action 可直接复用，把 `target` 指向自己的 nohub fork：

```yaml
      - name: Notify nohub
        uses: lizongying/nolang/.github/actions/notify-nohub@main
        with:
          token: ${{ secrets.NOHUB_DISPATCH }}
          target: <your-account>/nohub
```

fork 里的 `release-dispatch.yml` 只改 fork 所有者自己的 `repos/github.com/<owner>.noml`，
并用作者本人的 token 跨仓向 `lizongying/nohub` 的 `repos` 分支提 PR。
