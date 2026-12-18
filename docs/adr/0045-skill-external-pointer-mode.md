# ADR-0045: Skill 外部指针存储模式（`storage_mode: external`）

`senv skill` 此前仅提供单一的 `bundled` 密文托管模式：无论来源是私有目录还是公开 GitHub 仓库，入库均打包为确定性 ustar `tar.gz` 加密写入 `skills/<group>/<id>.enc`，并受 `1 MiB` 压缩 / `8 MiB` 解压 / `1024` 条目 / `1.5 MiB` 密文硬上限约束。当 `senv` 成为统一 skill 分发源后，公开远端单根 skill 既造成 vault 与 `senv-server` 大量冗余密文同步，又会直接拒绝带大型 vendor 资源（如 25 MB / 671 文件）的合法外部 skill。本 ADR 引入与 `bundled` 并列的 `external` 指针存储模式，且保持 `senv-server` 与同步协议零改动。

## 决策

1. **显式双存储模式（`bundled` | `external`）与索引不变量**
   - `storage.SkillEntry` 新增可选字段 `storage_mode`（`""`/`"bundled"` 等价密文托管，`"external"` 为外部指针）、`external_files`、`external_size`，并将 `encrypted_file` 改为 `omitempty`。
   - `normalizeSkillIndex` 对 `external` 条目实施 fail-closed 不变量校验：
     - `encrypted_file` 必须为空、`current_version` 与 `versions` 必须为空（保持旧客户端只读解析兼容且 `senv-server` 零改动）；
     - 必须恰好有 1 条单根远端上游（`mount == "."`，仅允许 `github://`、`skillhub://`、`http(s)://`，拒绝本地路径）；
     - 必填 `last_synced_sha256`（64 位小写 hex `SubtreeHash`），GitHub 上游同时必填 40 位 hex commit SHA（`last_synced_fingerprint`）；
     - `external_files >= 1`、`external_size >= 0`。
   - 默认模式保持 `bundled` 向后兼容（不破坏私有 skill、本地路径上游、内网受限上游与多上游定制根）；`bundled` 遇到单根远端上游超 1 MiB/8 MiB 时报错附带 `--mode external` 引导提示。

2. **原始文件树拉取接缝、大仓并发下载与本机内容寻址缓存**
   - 拉取层区分 `BundledFetchLimits`（8 MiB / 1024 条目 + 1 MiB gzip）与 `ExternalFetchLimits`（128 MiB 总内容 / 32 MiB 单文件 / 8192 条目，不走 ustar 打包），安全防线（拒绝 symlink/硬链接/特殊文件/路径穿越、强制根 `SKILL.md` 与 `name == id`）完全一致。
   - GitHub Trees API 回退升级为 8 并发 worker pool，公开默认仓库（无显式 `--auth`）优先从 `raw.githubusercontent.com/<o>/<r>/<sha>/<path>` 拉取原始文件以规避 REST API 配额消耗，403/404 自动回退 Git Blobs API。
   - 本机内容寻址缓存落盘于 `<UserCacheDir>/senv/skills/trees/<subtree-sha256>/`（可通过 `SENV_SKILL_CACHE_DIR` 覆写），原子 rename 提交。`EnsureExternalCached` 命中缓存时流式复验 `SubtreeHash`，缺失或损坏时按锁定指纹直拉恢复（GitHub 直接按锁定 40 位 SHA 跳过 `/commits/<ref>` 查询；SkillHub 按锁定版本重 resolve 并强校验 fingerprint；HTTP 强校验 `SubtreeHash`，上游原地变更 fail-closed）。
   - `Applier` 新增 `PlanDirWithOptions` / `ApplyDirWithOptions` 流式目录比对与复制接缝，避免把大包常驻内存；`external` 落盘始终写入带 `SHA256` 的 `.senv-owned`（`OwnedMeta`）。

3. **模式互转（`bundled <-> external`）、冲突层与 CLI/TUI 一等对齐**
   - `senv skill add --mode external` 自动默认 `--mount .`；`senv skill edit <id> --mode external|bundled` 支持互转：
     - `bundled -> external` 优先走零网络快路径（当 `.enc` 当前内容哈希等于 `last_synced_sha256` 且指纹齐全时，直接写本机缓存、改索引并删除本地 `<id>.enc` 与历史 `<id>@<ver>.enc`，下一次 `senv sync` 生成 tombstone 清理远端；存在未同步本地修改时 fail-closed 拒绝，须 `--force` 按远端重锁）；
     - `external -> bundled` 从缓存或锁定上游物化后经 1 MiB/8 MiB/ustar 校验打包入 vault。
   - 冲突层 `validateSkillIndexConsistency` 对 `external` 条目跳过 `.enc` 断链拦截；`RenderSkillIndexDiff` 补充渲染 `storage_mode` 与上游锁定变更。
   - TUI Skill Tab 同步支持 `[ext]` 徽章、表单/详情模式展示与互转、未缓存 external skill 异步预拉 apply 计划；右栏光标移动 `statusFor()` 绝不触网（优先本机缓存，未缓存时仅读 `.senv-owned`）。
   - **多机升级提示**：旧客户端（`<= v0.1.94`）读取含 `external` 条目的索引不报错，但写操作、`passwd`/rekey 或冲突自动合并会忽略未知 JSON 字段并剥离 `storage_mode`；启用 `external` 后应优先升级常用机客户端。

## Status

accepted（2026-12-18；扩展 ADR-0039、ADR-0041、ADR-0043、ADR-0044）
