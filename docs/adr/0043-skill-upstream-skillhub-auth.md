# ADR-0043: Skill 上游支持私有 SkillHub、凭据引用认证与非文本 Zip 归档

ADR-0039 / ADR-0041 建立的 `senv skill upstream` 仅支持本地路径和单文件 Markdown/text 的 HTTP(S) 上游，无法直接对接需要认证且以 JSON `resolve` + 302 对象存储 `zip` 分发的私有 SkillHub 实例。本 ADR 将上游拉取能力扩展至私有 SkillHub 协议、零明文凭据引用认证与纯内存安全 zip 解包，同时保持 `senv-server` 与存量索引零迁移兼容。

## 决策

1. **SkillHub 上游源协议与识别**
   - `UpstreamKind` 新增 `skillhub`，支持两类源地址（静态校验继续禁止 `userinfo`）：
     - 标准 URI：`skillhub://<host[:port]>/<ns>/<slug>[@<ver>]`（默认 HTTPS）、`skillhub+https://...`、`skillhub+http://...`（沿用 `ValidateUpstreamAccess` 的内网放行 / 公网明文须 `SENV_ALLOW_INSECURE_HTTP=1` 策略），映射至 `/api/cli/v1/skills/<ns>/<slug>/resolve[?version=<ver>]`；
     - 反向代理子路径 / 完整 Resolve URL：`http(s)://<host>[/<prefix>]/api/[cli/]v1/skills/<ns>/<slug>/resolve[?query]` 自动识别为 SkillHub 上游。
   - `resolve` JSON 解析同时兼容顶层对象与 `{"code":..., "data":{...}}` 封装，提取 `version`、`fingerprint`、`downloadUrl`（兼容 `download_url`，缺省同源回退 `/download`）。

2. **零明文凭据引用与严格同源认证隔离**
   - `storage.SkillUpstream` 新增 3 个可选 `omitempty` 字段：`auth`、`auth_header`、`last_synced_fingerprint`（`senv-server`、同步协议与 `MergeSkillIndex3Way` 零改动）。
   - `ValidateSkillUpstreamAuth` **静态校验严格拒绝裸明文 token**，仅接受两类引用：
     - senv vault 引用：`{{env:group:key}}` / `{{text:group:key}}`（通过 `internal/ref` 实时解密，随 `senv sync` 跨机生效）；
     - 进程环境变量引用：`env:<VAR_NAME>`（变量缺失或为空时 fail-closed，不降级匿名请求）。
   - `auth_header` 缺省发送 `Authorization: Bearer <token>`；非空时（如 `X-API-Key`）发送 `<auth_header>: <token>`。
   - **同源隔离**：仅当请求与 registry 严格同源（scheme + host + 归一端口一致）时附带认证头；跨源 `downloadUrl` 或 HTTP 重定向跳转至跨源对象存储（S3/OSS/MinIO）时显式剥离 `Authorization` 与自定义认证头，防止 S3 400 错误与令牌泄露。

3. **Fingerprint 零下载快判与纯内存安全 Zip 解包**
   - `check-upstream` 先调 `resolve`：当 `remote.fingerprint == last_synced_fingerprint` 且当前 vault 挂载子树哈希未变时直接判 `up-to-date`，跳过 zip 下载。
   - 新增 `internal/skill/zip.go` 使用 `archive/zip` 在内存中解包：限制总解压体积 ≤ 8 MiB、条目数 ≤ 1024，拒绝符号链接、特殊文件与路径穿越，自动忽略 `.skillhub/`、`__MACOSX/` 与 `.senv-owned`，并在根无 `SKILL.md` 时自动剥离唯一冗余顶层目录，保留可执行位后统一交由 `PackFiles` / `Inspect` / `ReplaceSubtree` 处理。
   - 普通 `http(s)://` 上游复用同一套同源认证与 zip/gzip 解包能力（仍拒绝 `text/html`）。

4. **CLI 与 TUI 管理面**
   - `senv skill upstream add/edit` 与 `senv skill add/edit` 新增 `--auth` / `--auth-header`（`skill add/edit` 为 `--upstream-auth` / `--upstream-auth-header`，编辑支持 `clear`）；TUI Skill Tab 的 `m` 弹层增/改表单同步补齐并只展示引用表达式，绝不输出凭据明文。

## Status

accepted（2026-12-16；扩展 ADR-0039、ADR-0041）
