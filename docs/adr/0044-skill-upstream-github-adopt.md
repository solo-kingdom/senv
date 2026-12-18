# ADR-0044: Skill 上游支持 GitHub 仓库/子目录、批次缓存与安全接管（`--adopt`）

ADR-0039 / ADR-0041 / ADR-0043 已建立本地路径、HTTP(S) 与私有 SkillHub 上游追踪，但尚未支持直接追踪 GitHub 仓库或 monorepo 子目录；批量检查同仓多 skill 时也缺少共享缓存；同时 `senv skill apply` 对无 `.senv-owned` 标记的存量普通目录固定 `skip-conflict`，无法平滑接管既有非托管 skill 目录。本 ADR 将 `senv skill` 补齐为统一的 Agent Skill 分发源，且继续保持 `senv-server` 与同步协议零改动。

## 决策

1. **GitHub 上游源协议与校验（`UpstreamKindGitHub`）**
   - 规范 URI：`github://<owner>/<repo>[/<subpath>][@<ref>]`（省略 `@<ref>` 时查询默认分支 `HEAD`）；同时兼容识别浏览器 URL：`https://github.com/<owner>/<repo>/tree/<ref>[/<subpath>]`。
   - `storage.ValidateSkillUpstream` 与 `storage.ParseGitHubSkillUpstream` 对 `owner`/`repo` 强制校验 `[A-Za-z0-9._-]+`（非 `.`/`..`），`subpath` 允许合法点目录段（如 `.agents/skills/senv-cli`），严禁 `.`/`..`/空段/`\`/`:`/query/fragment/userinfo。
   - 复用 `SkillUpstream.LastSyncedFingerprint` 持久化 40 位 commit SHA，零改动索引 schema、`senv-server` 与三方合并。

2. **纯 Go HTTP 拉取、两级批次缓存与流式子树过滤（`internal/skill/github.go`）**
   - 零 `git` 子进程依赖，全部网络请求经 `FetchOptions.HTTPClient`（支持 `FetchOptions.GitHubAPIBase` 测试覆写）与 `newUpstreamHTTPClient` 执行：
     - **一级缓存（Commit SHA 零下载快判）**：`GET <apiBase>/repos/<owner>/<repo>/commits/<ref>`（`Accept: application/vnd.github.sha`、`User-Agent: senv`，兼容 JSON `{"sha":...}`）。在 `CheckUpstreamWithOptions` 中，当远端 SHA 等于 `LastSyncedFingerprint` 且当前 vault 挂载子树哈希等于 `LastSyncedSHA256` 时直接判 `up-to-date`、零 tarball 下载。
     - **二级缓存（整仓 tarball 共享 + 流式过滤 + 超大仓 Trees API 回退）**：`FetchOptions.Cache`（`*UpstreamFetchCache`，线程安全）在同一批次内按 `(apiBase, owner, repo, ref, authKey)` 缓存 SHA、按 `(apiBase, owner, repo, sha, authKey)` 缓存 tarball（上限 `MaxGitHubTarballBytes = 64 MiB`）。CLI `check-upstream`/`pull` 与 TUI 批量检查均注入共享缓存，同仓多个 skill 仅发 1 次 SHA 与最多 1 次 tarball 请求。遇到整仓超过 `64 MiB` 的超大仓（如 `Content-Length > 64 MiB` 或流式读超限并缓存 `tooLarge` 标记），自动回退至 GitHub Git Trees + Raw Blobs API 逐段定位目标 `subpath` 并仅下载该子目录文件（保留 `100755` 可执行位及同等 symlink/体积校验），避免下载 GB 级无关资产。
     - **流式子树安全裁剪**：解压 GitHub tarball 时跳过 `pax_global_header` 与唯一顶层目录 `<topdir>/`，先按 `<subpath>/` 前缀过滤，monorepo 无关目录的大文件或符号链接不误伤目标 skill；对目标 subpath 及其祖先与子树严格拒绝 symlink/特殊文件/路径穿越，并强制单 skill 上限（`8 MiB` 解压、`1024` 条目、`1 MiB` 压缩）与 `.senv-owned`/`.skillhub/`/`__MACOSX/` 忽略规则，再交 `PackFiles` 与 `finalizeFetchedUpstream` 校验。目标 subpath 不存在或为空时返回包装 `ErrUpstreamMissing` 的错误。
   - **认证与跨源隔离**：显式 `spec.Auth` 沿用 ADR-0043 fail-closed；未配 `spec.Auth` 时若 `GITHUB_TOKEN` 或 `GH_TOKEN` 非空，自动附加 `Authorization: Bearer <token>`（仅同源发往 API host，302 跳转 `codeload.github.com` 时由 `newUpstreamHTTPClient` 自动剥离）；403/429 速率限制给出设置 `GITHUB_TOKEN`/`GH_TOKEN` 或 `--auth` 的明确提示。

3. **`senv skill apply --adopt` 安全接管普通非托管目录**
   - `ApplyOptions` 新增 `Adopt bool`（默认 `false`），CLI `senv skill apply` 新增 `--adopt`。
   - `planRoot` 对父目录/目标为符号链接或非目录时，**无论是否开启 `--adopt` 一律保持 `skip-conflict`**；仅当目标为普通目录且无 `.senv-owned` 且 `Adopt=true` 时规划为 `backup+overwrite`（`unmanaged directory will be backed up and adopted by senv`），走既有 `install()` 先将旧目录移入 `~/.local/state/senv/skill-apply/backups/` 再原子换入新树并写 `.senv-owned`。

4. **TUI 过滤回归修复**
   - 修复 `internal/tui/skill_tab.go` 的 `entryMatchesFilter` 误读已废弃单值字段 `e.Upstream` 的缺陷，改为遍历 `e.EffectiveUpstreams()`，并同步更新表单 placeholder。

## Status

accepted（2026-12-18；扩展 ADR-0039、ADR-0041、ADR-0043）
