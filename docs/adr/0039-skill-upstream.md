# ADR-0039: Skill 上游源追踪与拉取对账（Skill Upstream）

`senv skill` 此前只能通过手工执行 `senv skill add <id> --source <dir> --force` 将本地目录打包入库，索引中不记录该 skill 的上游出处。当应用代码库（如仓内 `.agents/skills/<id>`、单文件 `skill.md` 或运行中服务的 `GET /skill.md`）发生迭代时，vault 中的归档与代码库持续产生版本差，缺少统一的对账与拉取手段。本 ADR 决定为 `senv skill` 引入上游源绑定（`upstream`）以及 `check-upstream` / `pull` 能力。

## 决策

1. **单一可选字段 `SkillEntry.Upstream`（向后兼容、服务端零改动）**
   - `storage.SkillEntry` 新增可选字段 `upstream`（`json:"upstream,omitempty"`，上限 1024 字节），支持三类上游形态：
     - 本地目录路径（`~/...` 或绝对路径，按既有 `Pack` 打包整棵目录）；
     - 本地单文件路径（`~/...` 或绝对路径，如 `server/app/skill.md`，打成根下仅含 `SKILL.md` 的确定性 `tar.gz`）；
     - HTTP(S) URL（如 `https://vanta.lan/skill.md`，拉取后打成根下仅含 `SKILL.md` 的确定性 `tar.gz`）。
   - 索引解析（`ValidateSkillUpstream`）只做静态语法与安全校验（拒绝控制字符、相对路径、`..` 穿越段、裸 `~`/`/`、非 `http(s)` scheme 与 URL `userinfo`），不依赖本机环境变量，确保跨机同步后索引始终可读。
   - **兼容边界**：`senv-server` 与同步协议零改动；存量无 `upstream` 的 skill 零迁移；`MergeSkillIndex3Way` 通过全字段比对自动覆盖该字段。

2. **安全访问与防误入库边界（fail-closed）**
   - HTTP(S) 上游访问（`ValidateUpstreamAccess`）沿用 `senv` 与 `provider.ValidateServerAddress` 统一的传输策略：`https://` 始终放行，`http://` 仅放行内网/本机地址（私网 IP、回环、CGNAT、`localhost`、`.lan`/`.local`/`.internal`/`.home.arpa`），公网明文 `http://` 默认拒绝，须设 `SENV_ALLOW_INSECURE_HTTP=1` 豁免并输出 stderr 警告。
   - HTTP 重定向每一跳同样经过 `ValidateUpstreamAccess`（禁止从 HTTPS 降级到公网明文 HTTP 或跳转到含 `userinfo` 的 URL）；拒绝非 2xx、`text/html` 响应、超过 8 MiB 解压 / 1 MiB 压缩上限的响应；所有上游产物必须通过 `Validate(archive, id)`（含 `SKILL.md` YAML frontmatter 且 `name == id`）。

3. **内容级比对与安全版本顺延**
   - `DiffArchives` 优先对确定性 `tar.gz` 按 SHA-256 快判；面对存量未压缩 `tar` 时解包逐文件比对内容与可执行位，避免因压缩格式升级产生假阳性漂移，并输出精确的 `+A ~M -D` 变更摘要。
   - `PullUpstream` 始终保留原 `group`、`description`、安装策略、`extra_info`、`upstream` 以及全部历史版本快照，**绝不静默覆盖既有历史版本**：
     - 上游声明了新版本（优先 `SKILL.md` frontmatter `version` / `metadata.version`，次选 HTTP `X-Skill-Version` 响应头）且历史中不存在时直接采用；
     - 上游改了内容但未 bump 版本号（版本号已在历史中存在）时，自动分配顺延修订号 `<ver>-2`、`<ver>-3`...；
     - 上游未声明版本号时走既有 `nextAutoVersion`（`v1` → `v2` → ...）。
   - 多机环境容忍本地路径缺失：当某台机器未克隆对应仓库时，`check-upstream` 将其标为 `missing` 而非致命失败，`pull` 将其 `skip-missing` 并警告跳过。

4. **CLI 与 TUI 一等公民入口**
   - CLI：
     - `senv skill add <id> --source <dir|file> | --upstream <path|url>`（可仅传 `--upstream` 一步拉取入库并绑定）；
     - `senv skill edit <id> --upstream <path|url|clear>`；
     - `senv skill check-upstream [id ...] [--group <g> | --all] [--json] [--exit-code] [--refresh]`（缺省选择器默认检查全部已绑定 `upstream` 的条目）；
     - `senv skill pull [id ...] | --group <g> | --all [--dry-run] [--yes] [--version <v>] [--note "..."] [--refresh]`（显式选择器 + 计划页 + 非交互 `--yes` 确认门禁 + `op_skill` 审计日志）。
   - TUI Skill Tab：`n` 新建表单支持可选 `upstream`（与 `source` 至少填其一）；`e` 编辑元数据与 `upstream`；`c`/`C` 检查单条/全部上游并展示内联徽章；`p` 预览差异计划并确认拉取；`enter` 详情页展示 `upstream` 与本会话检查结果。

## Status

accepted（2026-12-11；已由 [ADR-0041](0041-skill-multi-upstream.md) 扩展为统一 `(name, source, mount)` 多上游模型）
