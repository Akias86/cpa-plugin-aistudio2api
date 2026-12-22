# AIStudio2API Native 发布流程

仅在用户要求发布时执行。普通提交和文档推送无需发版。下文以 `X.Y.Z` 表示待发布版本，执行前替换为实际版本号。

**先推送 `main`，再从 `main` 手动触发 `release.yml`。版本标签只传给 `-f tag=vX.Y.Z`。** 参考 [v2.1.3](https://github.com/Akias86/cpa-plugin-aistudio2api/actions/runs/50585639766) 和 [v2.1.4](https://github.com/Akias86/cpa-plugin-aistudio2api/actions/runs/50998078819) 的成功记录。

## 1. 准备发布提交

- 核对 `git status --short --branch`、远端 `main`、已有标签及 GitHub Releases。确认发布范围，保留无关改动。不要提交凭证、账号缓存、诊断文件或本地安装包。
- 将 `registry.json` 中 `aistudio2api` 的 `version`、`internal/cpa/config.go` 的 `PluginVersion`、`README.md` 和 `README_EN.md` 的插件版本统一为 `X.Y.Z`。`.github/workflows/release.yml` 的手动输入默认值使用 `vX.Y.Z`。
- 在配置好 CGO、SpiderMonkey 和 libwebp 的环境中运行 `go vet ./...`、`go test ./...`。涉及并发或会话状态时加跑 `go test -race ./...`。检查 `git diff --cached --check` 和暂存内容，再提交。

## 2. 从 main 发布

1. 在本地 `main` 执行 `git push origin main`。用 `git rev-parse HEAD` 和 `git ls-remote origin refs/heads/main` 确认提交一致，记下发布 SHA。
2. 让工作流创建标签、Release、四个安装包和 `checksums.txt`。不要提前创建草稿、打标签或推送标签。用 `gh run list --workflow release.yml --commit SHA` 检查发布提交，避免重复触发。确认无冲突后执行一次下方命令。

   ```sh
   gh workflow run release.yml --repo Akias86/cpa-plugin-aistudio2api --ref main -f tag=vX.Y.Z
   ```

3. 记录运行链接和链接末尾的 `RUN_ID`。用 `gh run view RUN_ID --json event,headBranch,headSha,conclusion,jobs` 确认事件为 `workflow_dispatch`、分支为 `main`、提交为发布 SHA。跟进到四个构建和 `Publish GitHub Release` 均成功。记下发布任务的 `databaseId`，下文称为 `PUBLISH_JOB_ID`。
4. 参照上一版将中文更新说明、升级步骤和校验链接写入本地文件。将 `NOTES_FILE` 替换为该文件路径，用 `gh release edit vX.Y.Z --title "AIStudio2API Native vX.Y.Z" --notes-file NOTES_FILE` 更新标题与说明，保留 Actions 上传的文件。

## 3. 默认免下载验证

- 核对 `git ls-remote origin refs/tags/vX.Y.Z` 指向发布提交，[商店索引](https://raw.githubusercontent.com/Akias86/cpa-plugin-aistudio2api/main/registry.json) 的版本为 `X.Y.Z`。后续文档提交可能让 `main` 前移，复查历史版本时以该次运行的 `headSha` 为准。
- 用 `gh api repos/Akias86/cpa-plugin-aistudio2api/releases/latest` 查看正式版。核对 `tag_name`、`draft=false`、`prerelease=false` 和五个附件。应有 `checksums.txt` 及 Windows、Linux 各自的 amd64、arm64 安装包，命名为 `aistudio2api_X.Y.Z_<os>_<arch>.zip`，状态均为 `uploaded`。
- 用 `gh run view RUN_ID --job PUBLISH_JOB_ID --log` 读取本次发布任务输出的 SHA-256，逐个文件名比对四个 ZIP 的 GitHub `digest`，忽略 `sha256:` 前缀。使用成功发布的那次运行，避免混用不同构建的哈希。
- 对每个安装包的 `browser_download_url` 发 HEAD 请求并跟随重定向。Windows 示例为 `curl.exe -fsSIL --output NUL --write-out "%{http_code} %header{content-length} %{size_download}" "URL"`。最终状态应为 200，长度与附件的 `size` 一致，正文下载量为 0。
- 默认不运行 `gh release download`。上述检查无法独立重算文件哈希或验证本地加载。仅在用户要求或具体故障需要时下载相应文件。完成后报告发布页、成功运行链接和验证结果。

## 4. 失败处理

先看 `gh run view RUN_ID --log-failed`。用标签作为 `--ref` 曾在创建 Release 时返回 HTTP 403，见 [v2.1.2 失败记录](https://github.com/Akias86/cpa-plugin-aistudio2api/actions/runs/50217343901/attempts/1)。不要直接重跑错误的标签任务。

若远端 `main` 仍指向发布 SHA，标签缺失或指向同一提交，且没有现成的 Release，按第 2 节从 `main` 发起。若版本或提交冲突，先查清原因，避免移动标签或覆盖附件。现有工作流对已有 Release 会执行 `--clobber`。
