# ADR-0041: Skill 多上游源与 Reference Skill 挂载模型（Multi-Upstream）

ADR-0039 引入的单值 `SkillEntry.Upstream string` 仅支持整包替换归档并强校验 `frontmatter.name == skillID`，无法满足两类高频场景：① 聚合路由型 skill（如 `publish` 在自有根 `SKILL.md` 与公共脚本下挂载 `solo-blog` / `learn-publish` / `transit` / `pretty-html` 多个子手册）；② 开源上游 + 私有根定制型 skill（如 `lwiki` / `vanta` 需在根 `SKILL.md` 与私有脚本中维护部署地址、凭证键名与本地规则，同时跟踪 1~N 个上游文档）。本 ADR 将上游追踪升级为统一 `(name, source, mount)` 模型。

## 决策

1. **统一 `(name, source, mount)` 结构与向后兼容**
   - `storage.SkillEntry` 新增 `upstreams []SkillUpstream`（每条含 `name`、`source`、`mount`、`last_synced_sha256`、`last_synced_version`，上限 32 条，按 `name` 字典序规范存储以保证 `MergeSkillIndex3Way` 确定性）。
   - **默认 reference skill 挂载**：`mount` 缺省为 `references/<name>`，允许自定义合法相对目录路径；`pull` 仅替换对应挂载子树，永不覆盖父 skill 根 `SKILL.md`、自有脚本/目录及其他子树。Reference 上游只要求通过 `Inspect` 白名单安全校验与包含 `SKILL.md`，不强求 `frontmatter.name == parentID`。
   - **可选单根模式（`mount: "."`）**：保留单上游整包替换能力以配合现有 `extra_info` 服务纯镜像或轻量部署地址追加场景；校验强制 `mount: "."` 与多上游/子目录挂载互斥，且任意两条挂载路径不得重复或互为父子目录。
   - **零迁移向后兼容**：`senv-server` 与同步协议零改动；旧单值 `SkillEntry.Upstream` 字段在 `normalizeSkillIndex` 读取时自动迁移为 `[{name: id, source, mount: "."}]` 并清空旧字段（两者同设时 fail-closed 拒绝）。

2. **子树本地修改冲突保护与单次原子父版本**
   - 每次成功同步记录挂载子树的跨压缩格式确定性内容哈希 `last_synced_sha256`。后续 `check-upstream` 若发现当前 vault 挂载子树与 `last_synced_sha256` 不一致且与上游不同，标为 `conflict`（`local_modified: true`）；`pull` 默认跳过 `conflict` 防误覆盖本地修改，仅显式 `--force`（TUI 按 `F`）放行覆盖。
   - 一次 `pull` 对同一 skill 下的多个可更新上游在内存中顺序 `ReplaceSubtree` 合并为**单份最终归档**，仅生成一个新父版本快照：单根模式沿用 ADR-0039 上游版本号策略；reference 模式统一走父 skill 自身 `nextAutoVersion`（并在默认 release note 中记录更新的上游清单），绝不借用子上游版本号污染父版本。
   - 本地路径缺失的上游（`missing`）仅单条跳过，不阻断同 skill 下其余可用上游的拉取。
   - 无 `--source` 仅凭 `--upstream` 新建 reference skill 时，自动生成极简合法薄壳根 `SKILL.md`（含本地补充占位区与 reference 索引）并挂载首条上游。

3. **CLI 与 TUI 多上游管理面**
   - 新增独立子命令 `senv skill upstream <list|add|edit|remove>`（`add <id> <name> <source> [--mount <dir|.>] [--pull] [--force]`），用位置参数与独立 `--mount` 彻底规避 URL 中 `=`/`@` 解析歧义；保留 `skill add --upstream [--upstream-name] [--mount]` 与单上游 `skill edit --upstream [--mount]` 快捷入口（多上游时拒绝旧单值覆盖）。
   - `check-upstream` 与 `pull` 支持 `--upstream <name>` 单 skill 子集过滤、`pull --force` 强制覆盖冲突，并以缩进列表与结构化 JSON 输出逐上游结果。
   - TUI Skill Tab 新增 `m` 键打开 `upstreams` 管理弹层（增/改/解绑/单查/单拉），升级 `[up×N]`/`[!conf]` 徽章、详情页与 pull 计划页（支持 `F` 强制覆盖冲突）。

## Status

accepted（2026-12-11；扩展 ADR-0039）
