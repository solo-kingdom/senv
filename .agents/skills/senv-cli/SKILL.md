---
name: senv-cli
description: 使用 senv client 的 CLI/MCP 安全读写环境变量、文本块、备份块、配置文件，管理分组、SSH 资产与 LLM Provider，并为 agent 配置 senv 接入。当任务涉及本机 senv 数据、senv CLI/MCP 工具或 senv 命令开发时使用。
metadata:
  version: "1.35"
---

# senv：agent 使用指南

senv 是自建 CLI：AES-256-GCM 加密存储环境变量（env）、文本块（text）、备份块（backup）、配置文件（config）、Agent Skill（skill），按 group 组织，支持 `{{env:group:key}}` / `{{text:group:key}}` 交叉引用（`backup` 不是合法引用 type）。数据目录可用 git 同步（git provider），也可接入 senv-server（server provider，见下文）。

> **分发**：本 skill 以本仓库目录为唯一事实源（SSOT），经 `senv skill add senv-cli --source .agents/skills/senv-cli --force --description "<索引说明>"` → `senv sync` → 各机 `senv skill apply senv-cli` 分发；`--force` 未传 `--description` 时保留原说明，显式传入是为了避免空值把说明清空。vault 包由本目录重建，**不要直接改 vault 或已安装副本**——任何改动先进本仓库。
>
> **定位约定**：文中 `knowledge/experience/...` 相对 **agent-data 仓根**；不在仓根时先 `bash ~/.agents/skills/agent-data/scripts/locate.sh`。

## 维护约定（给开发 senv 仓的 agent）

- 本文档是 agent 使用 senv 的权威说明。**新增/修改/删除 `cmd/` 下用户可见的命令、flag、交互/安全约束，或 MCP 工具清单与语义变化时，必须同步更新本文档**，并与功能变更一并提交。
- 事实来源：`senv --help`、`senv <cmd> --help`、`senv mcp list-tools`。不要凭记忆写命令用法。本机已安装的二进制可能落后于仓库 HEAD，开发本仓库时以 `go run . <cmd> --help` 为准。
- 子命令 help 无法覆盖的行为（交互提示、明文落盘、外部配置改写、凭据是否进入 argv/config）以实现、测试和 ADR 为准；有变化时也要回写本指南。

## agent 的两条访问路径

1. **MCP（优先）**：若宿主 agent 已配置 senv MCP server，直接调用 `senv` 前缀工具。当前共 33 个：env/text/backup/group/config 各一组，另有只读 `ssh_host_list/get`、`llm_provider_list`、`llm_agent_status`、`mcp_server_list`，元数据检索 `senv_search`，台账 `senv_ledger_list/get/append/update`（无删除），以及路径树 `senv_tree_ls/get/set`（无删除）。完整清单与描述以 `senv mcp list-tools` 为准。MCP server 无法提示密码；读写前确认用户已启动 session。每次工具调用都会写本机审计事件 `op_mcp_tool`（target 为工具名，不含值，`senv audit` 可见）；text 工具与 `senv_search` 对保留组 `llm-keys`（大小写不敏感）一律拒绝读写与列举（含 `{{text:llm-keys:...}}` 引用解析）——LLM API key 只能经 CLI/TUI 管理。`senv_backup_list` 不含正文；`senv_backup_get` 无 decode。`senv_group_add`/`senv_group_list` 接受 `kind=backup` / `group=backup`。
2. **CLI 兜底/管理面**：直接执行 `senv ...`。CLI 覆盖 MCP 不暴露的敏感管理操作，例如 keypair 导入/export/设默认、LLM Provider 写入与 coding agent 切换。查找条目优先 `senv search`（与 `senv_search` 同语义）。

给 agent 安装 MCP 接入：`senv mcp install <claude-code|claude-desktop|cursor|codex|zcode|kimi|pi|omp|omo|dsh>`（`omp` 别名 `oh-my-pi`、`omo` 别名 `oh-my-openagent`，别名只在查找时接受）。先 `--print` 检查配置；只有用户明确要求时再落盘。`--all` 安装全部，`--scope project` 部分支持项目级配置。安装后需重启宿主 agent 生效。依赖外部扩展才能读取配置的目标（pi）会在输出里列出前置依赖，并在写盘前自动尝试安装；安装失败/找不到安装器只提示，不阻断写盘。

`senv mcp install` 写的是 **senv 自己**的 MCP server；用户自己的 MCP server 定义用 `senv mcp add/export` 管理，见下文「MCP Server 档案与导出」。两件事不要混用。

## 非交互执行规则（重要）

- senv 解密需要密码，提示走 TTY。**管道/脚本环境里任何可能触发密码提示的命令都会卡住**——执行前先 `senv session status` 确认有活跃会话（它同时给出状态、原因与下一步）；没有会话就停下来让用户 `senv session start`。会话只是临近到期而非失效时，可用 `senv session refresh` 免密延长（见「会话（session）」）；agent 不要尝试替用户输密码。
- 需要 env 注入 shell 时用 `eval "$(senv env export --if-session)"`：无会话时静默退出 0，不会卡。
- 这些命令是交互式的，agent 不要用：`senv tui`、`senv interactive`、`senv config edit`、不带值/不带 `--file` 的 `senv text set` / `senv backup set`（TTY 下会开编辑器）、根快捷 `senv <group:key>` 不带值（同样可能开编辑器）。
- Linux 无安全内存存储时：交互式（TTY）`senv session start` 在检测失败后先弹 y/N 确认，同意即写磁盘逃生舱（密钥明文 0600，附一次警告）完成初始化，拒绝才报错；无 TTY（管道/CI）仍直接报错，须显式 `senv session start --insecure-cache`（密钥落盘 0600）。落盘仅在用户明确要求/确认时使用。stock Darwin 无 tmpfs 时 `session start` 默认写入同一磁盘逃生舱，写入时警告一次，后续命令静默，不必每次加 flag。默认 `session.auto_start=false`：临时认证用完即弃，不会因为一次密码输入就落盘会话。旧版钥匙串会话不会被读取，需重新 `session start`。
- 需要凭据的 LLM Provider 命令默认走 TTY prompt；非交互场景使用管道 stdin 或 `--key-ref`，不要把凭据放进 argv、日志或回复。
- 掩码前先确认值块格式（URI 单行 vs 多行「一行一个字段」），两种形态的掩码正则都要写在同一条掩码命令里；不确定格式时只打印派生信息（长度、字段名）。具体配方见「关键行为 → 输出默认含明文值」三条硬规则。
- `senv mcp install`、`senv mcp export/unexport`、`senv ai switch`、`senv host export`（应用模式）、`senv host unexport`、`senv keypair export`/`set-default`/`clear-default`、`senv keypair prune`、`senv config uninstall`（`--yes` 跳过计划确认但保留已修改文件；删已修改目标须显式 `--force-changed`）、删除/覆盖/force push 都会写本机或外部状态。除只读查询外，先确认用户明确要求；不确定时先用 dry-run、`--print`、list/get 验证。

## 会话（session）

- **按 vault 分槽**：每个 data path（Abs+Clean+已存在前缀解析符号链接后）对应一个缓存槽，槽名是路径 hash 的 16 位十六进制。切 vault 不会覆盖另一个 vault 的会话；旧版本的单槽缓存按 hash 匹配收养，不匹配则保留并提示一次 `senv session clear --all`。
- **状态四态**：`Active` / `Expired`（duration 到期）/ `Invalidated`（重启后 `restart`、槽不匹配）/ `Unverifiable`（boot ID 读不到、缓存损坏）。`senv session status` 输出状态、原因、剩余时间（Active 还给出 `Session cap` 绝对上限剩余）与下一步。
- **续期**：`duration` 会话在业务命令复用 key 时滑动延长，但不超过绝对上限 `session.max_lifetime`（默认 24h）；`restart` 会话不看时间、只按 boot ID 判定，因此 `duration` 会话可跨重启存活到到期。只读命令（`session status`、`doctor`）不续期。
- **`senv session refresh`**：只用缓存 key 延长，**从不提示密码**；过期/失效/不可判定时报原因与下一步，不新建会话、不删缓存；**不可免密把 `duration` 会话升级为 `restart` 或超过会话上限（`session.max_lifetime`）**。agent 需要延长会话时优先用它。
- **`senv session start`**：已有有效会话且未提权延长时免密续期并保留原 timeout 策略；若显式 `-t` 把 `duration` 升为 `restart` 或超过上限，则要求重新输入主口令认证。写缓存时安全存储不可用（如 Linux 容器 /tmp 非 tmpfs）：TTY 下先问 y/N 是否改落磁盘逃生舱，拒绝才报错；非 TTY 直接报错（CI 需 `--insecure-cache`）。
- **`senv session clear`**：默认只清当前 vault；`--all` 清所有槽位加旧单槽残留。
- **只有到期才自动清缓存**：`Expired` 才清；`Invalidated` 与 `Unverifiable` 一律保留，因为缓存可能是另一个 vault 的唯一恢复钥匙。需要丢弃时显式 `senv session clear` / `--all`。
- **多缓存新者优先**：同一槽位同时有平台存储与逃生舱两份缓存时，按 `created_at` 选新的一份完成校验并复用，保留另一份；时间戳完全相同才报错要求 `senv session clear --all`。被选中的缓存仍须过 salt/key 校验。
- **重认证根因**：需要重新输密码时，错误给出根因（`expired`/`restarted`/`vault-changed`/`multiple-cache`/`unreadable`/`metadata-replaced`）**加一条确定动作**。`multiple-cache` 与 `unreadable` 不会引导去输密码（输密码也修不好），agent 遇到时应报告根因而不是尝试 `session start`。
- **MCP 绑定到 vault**：每个请求按 `keyHash+saltHash+dataPathHash` 校验，session ID 只进审计。**重新 `session start` 不再撤销正在运行的 MCP**；`session clear`、salt 变化（rekey/换密码）才会拒绝，需要时重启 MCP server。
- **Linux 默认 runtime 探测**：`XDG_RUNTIME_DIR` 未设置时（如子进程/agent 裁剪环境），Linux 自动探测归属当前用户、`0700` 权限且为 tmpfs/ramfs 的 `/run/user/<uid>`，直接复用登录会话缓存；仅当该目录不可达（如挂载隔离沙箱）时回退 `$TMPDIR`，`senv session status` 无会话时会附 `Hint:` 提示排查隔离。

## 耗时日志（perf log）

- 关键路径耗时（启动各阶段、vault 各域装载、同步请求、本地扫描）超过阈值时追加 JSON 行到 `~/.log/senv/perf.log`；默认开启、阈值 100ms。与操作审计（`audit.log`）分离：perf 记"花了多久"，审计记"做了什么"。
- `SENV_PERF=off` 整体关闭；`SENV_PERF_THRESHOLD=<毫秒>` 调阈值（非法或 ≤0 回退默认）。用户反馈「senv 慢」时先看这份日志定位阶段，不需要额外 debug 开关。

## TUI 键位（人机交互，agent 不驱动）

`senv tui` 面向人操作，agent 不要驱动它；用户问「TUI 里怎么改 X」时按下面回答（细节以界内 `?` 键位总览为准）。TUI 界面语言为英文；底栏展开当前场景的操作快捷键（如 `e edit · n new · d delete · / filter · ?`），随焦点栏/表单/确认/向导/过滤切换；导航键与次要动词不进底栏，完整键位按分组列在 `?` 总览里。Search/`?` overlay 打开时底栏改用 overlay 自身键位。

- 全局：`Tab`/`Shift+Tab` 循环；`1`–`9` 按注册顺序直达（越界忽略；全部注册时顺序 Env、Text、Providers、Skill、Config、SSH、KeyPair、MCP、Ledger、Tree、History、Audit、Backup、Settings——`1`–`9` 到 Ledger 为止，Tree、History、Audit、Backup、Settings 无数字键，用 `Tab` 到达（History 仅 server 模式注册，缺席时不改变前 9 个 Tab 的数字键））；`Ctrl+R` 刷新当前 Tab；`S` 跨类型搜索（与 `senv search` 同字段表：key/name、description、host alias/hostname/group/tags、provider alias、MCP alias/command 等，不匹配值/私钥/凭据/MCP env 值/backup 正文；空输入可浏览全 inventory）；`?` 键位总览（与实际键位同源，不会漂移）；`esc` 回上一层（清过滤/关弹层/向导回退）；`q` 退出（仍有待推送时先提示一次）。列表 Tab 通用导航：`↑↓/jk`、`←→/hl` 切栏、`g`/`G` 跳顶底、`PgUp/PgDn` 翻页。
- Env/Text/Backup/Config 均为分组侧栏双栏：侧栏顶部 All 伪组（默认选中，聚合全部条目，行前缀 `group/key`），其下各组带条目计数（随 `/` 过滤更新；Text/Backup 空分组计数 0 也显示）；`←→/hl` 切栏。组操作：`t` 激活/停用（env，default 不可停用）、`r` 重命名、`d` 删除、`+` 新建（env/text/backup，**必填说明**）；All 上无组操作（提示选择具体分组）。条目操作：Env `e` 内联编辑、`n` 新建、`d` 删除、`r` 重命名、`y` 复制、`v` 显隐、`D` 解引用；Text `e` vim、`n`/`d`、`r` 重命名、`i` 导入、`x` 导出；Backup 同 Text 但无 `D`；Config `e` vim、`n` 创建、`r` 重命名、`m` 元信息、`x` 导出、`i`/`u`（`I`/`U` 整组/全部）安装卸载（计划页仅 `esc`/`n` 取消）。确认弹窗统一 `enter`/`y` 确认、`esc`/`n` 取消。
- 多选：条目栏 `space` 勾选/取消、`a` 全选当前过滤可见集（再按取消）；选择跨过滤持久，面板标题提示「已选 N（M 被过滤）」。批量安全动词（Env/Text/SSH `d`、Text/SSH `x`、Config `i`/`u`、MCP `x`/`u`/`X`/`U`）作用于多选集，走既有确认/计划流；选择集为空回落游标单条；`e`/`r`/`m`/详情需单选；提交后清空选择集。
- 多字段编辑走统一表单：`tab`/`↑↓` 切字段、`enter` 提交、`esc` 取消（无副作用），校验失败内联报错且保留输入；Env `n` 新建与 Config `n` 创建也走结构化表单（Config 收集名称/源路径/target/分组/描述；Env 的 value 为遮蔽输入，说明可选），创建失败可在表单内修正。重命名是存储层原子操作，内容/权限不变。Env/Text 的 `default` 分组不可改名或删除。Host/KeyPair/AI Provider 表单同样有可选说明。
- SSH Tab：两栏（分组侧栏 / host）。侧栏：All 伪组置顶 → 组名字母序 → 「未分组」置底（仅在有未归类 host 时出现），选中组决定 host 栏集合，`←→/hl` 两栏切焦点（切入 host 栏定位该组第一条）。host 栏 `n` 新建、`e` 表单编辑（含 group 自由文本与 tags 字段）、`d` 删除、`x` 导出选中 host 的 OpenSSH 片段（焦点在侧栏时导出全部；预览超高时可 ↑↓/jk/PgUp/PgDn/`g`/`G` 滚动，`w` 再填目标文件写入；批量/单条导出表单拒绝 `~/.ssh/senv` 内部路径——该树由应用导出自持、外来文件会被幽灵清理，提示改用 `A`）、`A` 应用导出（与 `senv host export` 同一 `Manager.Apply` 编排：host 栏重建游标 host 所在组的整组片段，侧栏重建选中组、All = 全量重建并清理幽灵组片段；确认框列出组片段数/待落盘私钥数/Include 注册状态/warning 计数，`enter`/`y` 执行、`esc`/`n` 取消，结果以摘要 toast 呈现），`u` 撤回导出（两栏均可用；异步预检后若无可撤回项 toast 直达，否则确认框列出将移除的 Include 注册行、将删除的组片段数，并明示 `~/.ssh/senv/keys/` 落盘私钥保留；`enter`/`y` 执行与 `senv host unexport` 同一编排，`esc`/`n` 取消零副作用），行尾内联 tags（`#tag` 最多 2 个、超出 `+n`），行内 `key:name(fp)` 内联引用 keypair 名称与指纹摘要；`/` 过滤匹配 alias/hostname/tags/group；刷新统一 `Ctrl+R`。host 表单里 proxyJump/identityKey 用选择器关联，引用不存在会在表单内联报错且不写入；`extra` 走 `$EDITOR`。
- KeyPair Tab：独立 Tab（`mgr.SSH` 非空时紧随 SSH Tab），两栏（分组侧栏 / keypair 列表），组语义与 host 一致（All 置顶 → 字母序 → 「未分组」置底）。列表栏 `n`/`i` 导入（表单含 name/private key file/group）、`r` 重命名（自动联动 host `identityKey`）、`e` 编辑 group（仅 group 字段的小表单）、`d` 删除、`A` 落盘（与 `senv keypair export` 同一路径，含伴生 `.pub`）、`D` 设/取消本机默认（写 `groups/_default.conf` 的 `Host *`）、`p` prune（两栏均可用；异步列出未被任何 host 引用的落盘私钥与 `.pub`，当前默认钥跳过；vault 中仍有对应 keypair 的标注 `(keypair still in vault)`；`enter`/`y` 删除与 `senv keypair prune` 同一白名单，`esc`/`n` 取消零删除；vault 档案永不触碰），`enter` 详情（公钥无缩进、展示 OpenSSH comment/邮箱与是否默认），`v` 按需预览私钥（详情弹层，关闭即丢弃；列表永不渲染私钥），`/` 按名称过滤；行内 `被 N 个 Host 引用`、`default` 标记、零引用灰显「未被引用」。被引用 keypair 默认拒绝删除并列出引用者，按 `F` 才强制删除并清空 host `identityKey`；export 确认后只提示落盘路径（含 `.pub`）。
- LLM Tab（标签显示为 Providers）：两栏（provider / agent）。provider 栏 `n` 新建、`e` 编辑（别名只读）、`r` 重命名（联动自有凭据与本机 agent 指针；不改写 coding agent 原生配置，需重跑 `senv ai switch`）、`d` 删除、`enter` 详情、`/` 过滤（匹配 alias）、`R` 联网刷新公开模型目录缓存（与 `senv ai refresh` 同语义，失败保留旧缓存；`Ctrl+R` 仍是本地档案重载、不访问网络）；agent 栏 `↑↓` 选择、`s` 以左栏选中 provider 切换——**焦点在左栏时先弹 agent 多选**（`space` 勾选、`a` 全选/取消、`esc` 取消；进入时勾选真实状态即已指向该 provider 的 agent；空集不可提交），焦点在右栏时直接作用于右栏光标 agent；随后 `space` 多选 Agent 模型集（进入默认全选）→ 选定默认模型 →（选中 agent 含 claude-code 的完整切换才有此步）选定后台模型（步骤带说明：写入 `ANTHROPIC_SMALL_FAST_MODEL`；候选为 Provider 模型集全集，初始游标在档案声明值、缺省为刚选的默认模型）→ 选定凭据模式（ADR-0031；步骤带说明：auto 按 agent 能力选引用或明文 / env 强制引用 / inline 强制明文，默认 auto 直接回车）→ 确认；选中多个 agent 时逐个写回并汇总结果，单个失败不中止其余（失败在提示条列出）。`M` 对已指向的 agent 仅换默认模型（与 `s` 成对，大写为变体；**不弹 agent 多选**），候选限定在该 agent 已写入的模型集内（未指向时提示先按 `s`）。agent 行展示 `provider / 默认模型（N 个模型）`，指针模型已不在档案中时附 `⚠` 漂移标记。provider 表单覆盖 base_url、`api_shape`、三个形态地址（chat / responses / anthropic URL；anthropic 填 root，不带 `/v1`）、目录来源、模型集、模型上下文、模型输出、模型推理、默认推理档、输入模态、默认模型、后台模型（claude-code 压缩等后台任务用，空 = 切换时回退默认模型）与凭据来源；模型上下文用 `<model>=<tokens>` 逗号分隔，默认推理档用 `<model>=<effort>` 或集合级单一档位，输入模态用 `<model>=<mod>[,<mod>...]`。凭据默认从既有 env/text 条目中选择，也可选「新建自有凭据」用遮蔽输入写入 `text:llm-keys/<alias>`，明文不进 TUI 状态或渲染文本。枚举/引用字段聚焦时下方列出候选值。详情弹层展示接入形态、三个形态地址、默认/后台模型与各模型已保存的 context / output / reasoning / 默认推理档 / 输入模态。
- Skill Tab（紧挨 Providers 之后）：三栏（分组侧栏 / vault skill / agents·claude 应用状态）。侧栏 All 伪组置顶（默认选中，聚合全部条目，行前缀 `group/id`，计数为唯一 skill 数），其下各组字母序（`default` 在前），带主+额外成员计数（随 `/` 过滤更新，空分组计数 0 也显示）；`←→/hl` 在三栏间移动。任意栏按 `+` 新建分组表单；**焦点在侧栏且选中真实分组时**：`e` 编辑分组策略与说明、`d` 删除空组或仅含额外引用的自定义组（保留 skill 本体；`default` 与含主归属组禁止删除）、`enter` 组详情、`m` 组成员多选弹层（`space` 勾选、`a` 全选可选、`[primary]` 主成员锁定、`enter` 保存）、`x`/`X` 整组 apply、`u`/`U` 整组 unapply（均进批量计划页确认；含未缓存 `external` skill 时自动异步预拉）。**焦点在 `All` / 中栏 / 右栏时**保持单条目语义（展示 `@<version>`、额外组标记、`external` 指针徽章 `[ext]` 及已绑上游徽章 `[up]` / `[↑<nextVer>]` / `[=up]` / `[!miss]`；具体分组视图额外成员标 `(from <primary>)`）：`n` 从源目录/文件或上游 URL 入库（支持 `bundled` / `external` 模式）、`e` 编辑 `group`/`description`/`mode`/`upstream`（清空或填 `clear` 解绑，单上游可 `bundled <-> external` 互转）、`t` 为当前 skill 勾选所属自定义场景组（主组 `[primary]` 锁定）、`enter` 详情（`external` 展示锁定指纹/SHA 与缓存命中状态，不触网）、`v` 版本弹层、`m` 上游弹层、`c`/`C` 检查上游、`p` 拉取上游、`d` 删 vault、`x`/`X` 与 `u`/`U` 单条应用/撤回。`/` 过滤匹配 id/主组/额外组/description/upstream；右栏显示 not applied / applied / drifted / conflict 及版本对比（未缓存 `external` 条目纯本地读 `.senv-owned` 零网络判定），`s` 切换 global/project scope。与 CLI `skill apply`/`unapply`/`pull`/`group` 同语义。
- MCP Tab：两栏（档案 / 导出目标 agent，agent 集合与 `senv mcp export` 相同，含 claude-desktop/cursor）。档案栏 `n` 新建、`e` 编辑（别名只读）、`d` 删除（不自动撤回）、`i` 导入（路径表单，`~` 展开；与 `senv mcp import` 同一解析/传输识别/冲突跳过语义，完成后弹出结果报告：逐条 create/conflict/failed 及原因 + 计数，不含值；TUI 不提供 `--dry-run`）、`enter` 详情、`/` 过滤（匹配 alias/command）；`s` 在 user/project 间切换导出 scope（会话内有效、不持久化，默认 user；目前仅 cursor 区分，project 写 CWD 相对的 `.cursor/mcp.json`，其余 agent 两 scope 同路径）；`x`/`u` 当前档案 × 当前 agent，`X`/`U` 当前档案 × 全部 agent（均按当前 scope）；**焦点在左栏时这四个键先弹 agent 多选**（`space` 勾选、`a` 全选/取消、`esc` 取消；进入时勾选真实状态即该档案已导出到的 agent，`a` 全选等价于原来的 `X`/`U`），焦点在右栏时保持上述原语义。表单含 transport 选择（stdio/http/sse）：stdio 下填 command/args/env，http/sse 下只出现 url/headers（headers 经 `$EDITOR` 按 `Name: Value` 行编辑）。计划页 `y` 确认 / `esc` 取消 / `F` 覆盖漂移；撤回被改过的条目逐条 `y/n`。列表/计划是摘要，不渲染值（remote 列表只显示 `scheme://host` 与 env 键数）；详情弹层默认遮蔽 `env` 值、`headers` 值与 URL `userinfo`，按 `v` 按需切换展开/遮蔽。表单预览只显示键名，值仅在 `$EDITOR` 内可见。`mcp export`/`unexport` 写入后不残留 `.bak` 明文备份。`mcp install` / `serve` / `list-tools`、`--print` 仍走 CLI。
- History Tab（server 模式注入；首次激活才查询）：recent（vault 最近变更，列表默认遮蔽、不触发解密）→ `enter` 进该条目时间线 → `enter` 打开选中版本的**滚动详情弹层**（默认遮蔽，按 `v` 按需解密展开，**`ssh_keypair` 私钥永不展示**；`↑↓`/`PgUp`/`PgDn` 滚动，`esc`/`enter` 关闭并回到时间线）。列表行列宽按面板实际宽度分配；`R` 恢复选中版本（确认后走既有推送流程，产生新 revision），`esc` 从时间线退回 recent。
- Settings Tab（恒在末位）：用信息卡在 Tokyo Night / Gruvbox Dark / Gruvbox Light 间切换主题，选中即生效并写入 `settings.json` 的 `tui.theme`（缺失或无法识别时回落 Tokyo Night）。
- 只读详情：Config/SSH/KeyPair/LLM/MCP/History 列表按 `enter` 打开详情弹层（长 `base_url`、模型列表、路径在列表里截断显示；AI/KeyPair/SSH/MCP/History 的弹层可滚动看全文）。
- 同步状态：server 模式且未关闭 `auto_sync` 时底部常驻「N 条待推送 / 已同步 时间」；启动不等待网络——本地数据先行渲染，远端拉取在后台完成（2 秒预算，`--refresh` 绕过节流窗口），应用了变更会提示「已从 server 更新 N 条」并自动更新各标签；写操作后后台异步推送（2 秒预算）；git 模式不显示也不拉取。
- 启动性能：只加载当前聚焦 Tab，其余 Tab 首次聚焦时才加载（已加载不重复）；存在加密本地快照（`<dataPath>/tui-snapshot.enc`，vault 主密钥 AES-256-GCM，0600）时首屏先渲染快照、后台真实解密比对后替换，快照缺失/损坏/指纹不符时静默回退直接解密；`SENV_TUI_SNAPSHOT=off` 关闭整个快照缓存。慢启动定位用 `SENV_PERF_THRESHOLD=1 senv tui` 后看 `~/.log/senv/perf.log`。
- TUI 写操作会进本机操作审计（`senv audit` 可见），target 只含 group/key/name 等标识，不含值。

## 关键行为

- **寻址**：多数命令接受 `group:key` 地址（如 `prod:API_KEY`），地址中的 group 优先于 `-g/--group`。
- **快捷写入的两种语义**：根命令 `senv <group:key> [value]` 是 **text 写入**（如 `senv notes:TODO "内容"`），MUST NOT 写入 backup；env 写入的快捷形式是 `senv env <group:key> <value>`（如 `senv env prod:API_KEY "sk-xxx"`）；backup 用 `senv backup <group:key> [value]` 或 `senv backup set`。不带值的根快捷形式会走 stdin/编辑器，agent 避免使用。
- **引用解析**：存储值可含 `{{env:g:k}}` / `{{text:g:k}}`。`get` 默认原样输出，加 `-d/--decode` 解析；解析失败报错，加 `--loose` 保留未解析引用。`{{backup:…}}` 不是合法 type，保持字面量、不会去取 backup 正文。`env export` 与 MCP `senv_env_export` 自动解析；**引用目标缺失时保留 `{{...}}` 模板、stderr 打 warning（含 env key 名）、命令仍 exit 0**；循环引用与超深度仍失败。
- **text set 输入优先级**：`--file` > stdin 管道 > 参数 > 编辑器。agent 写入文本块用 `--file` 或管道，避免触发编辑器。
- **text import/export**：`senv text import <key|group:key> --file <path>` 把文件内容加密入库（upsert：已存在 key 直接覆盖并刷新 `updated_at`，无确认提示；源文件保持不动；`--file` 必填，缺失即报错，不回落 stdin/编辑器）。`senv text export <key|group:key> --path <path>` 把明文值原子落盘，固定 0600（覆盖既有宽松文件会收紧；目标或父目录为符号链接时拒绝；内容逐字节原样导出、**不经引用解析**——要解码导出用 `text get -d -o`）；成功只打印路径、不回显明文；导出是读取面，不新增审计事件。export 写出明文文件，执行前先向用户确认。
- **backup**：独立 kind（`backups/{group}/{key}.enc`），不与 text 混用。上限 `MaxBackupSize`（512KB，只计 value 明文，超限拒绝不截断）。`senv backup set/get/list/delete/import/export` 与 `backup group list/add/delete`；`backup get` **无** `-d/--decode/--loose`；`backup list` 只显示 key、大小、时间与说明，不含正文。set 输入优先级与 text 相同（`--file` > stdin > 参数 > 编辑器）；import/export 语义与 text 对齐（`--file`/`--path` 必填、upsert 无确认、0600、拒符号链接、成功只打印路径）。backup 无 activate/deactivate，也不参与引用。
- **元数据搜索（优先于全量 list）**：`senv search <query>` / MCP `senv_search` 跨 env/text/backup/config/ssh/llm/mcp/ledger 做模糊检索（大小写不敏感 substring，多 token AND；ledger 只命中实体头，不含记录正文）。只匹配标识与 description 等非秘密字段，**结果永不含 value**；空 query 拒绝；默认 `--limit 20`，可 `--kind env,text`、`--json`。命中后再按需 `get` 单条取值。TUI `S` 与此字段表对齐（空输入仍可浏览 inventory）。
- **输出默认含明文值（最小暴露的前提）**：`env list` 会输出 `key=value`（值超过 50 字符截断，有说明时另起一行展示），MCP `senv_env_list` 返回 `group → key → {value, description}`。定位条目优先用 `senv search` / `senv_search`，不要为找键去拉全量 `senv_env_list`。`text list` / `backup list` 只显示 key、大小、更新时间（有说明则附上）。取密钥三条硬规则：
  1. **只要键名/元数据时不碰值**：用 `senv search <query>`（或 MCP `senv_search`）；列组用 `senv env group list`。**永不把 `env list` / `senv_env_list` 的原始输出送进会话**；text/backup 的 `list` 本身不含值，可直接看。
  2. **取值留在变量内、同一命令消费完，不回显**：`TOKEN="$(senv env get g:KEY)" && curl -H "Authorization: Bearer $TOKEN" …`。需要判断格式时只打印派生信息（`${#TOKEN}` 长度、字段名、掩码后前缀），且掩码必须同时覆盖两种值块形态——URI 内嵌凭据（`scheme://user:pass@host`）与多行块「一行一个字段」（`password: xxx`），两种形态都要在掩码命令里，例如：
     `sed -E -e 's#(://[^:/@]+:)[^@[:space:]]+@#\1***@#g' -e 's#^((user(name)?|pass(word)?|token|secret|api[_-]?key|secret[_-]?key|access[_-]?key|authorization|credential)s?[[:space:]]*[:=][[:space:]]*).*$#\1***#i'`。
     **掩码前先确认值块是哪种形态**；不确定就只打印长度/字段名，不打印值。
  3. **输出里出现疑似凭据（24+ 字符高熵长串、token/secret/key 形态）时，本轮结束前必须向用户报告并建议轮换**，不得静默继续。list/get 的原始输出与密钥值一律不得复述进日志、回复或提交。
- **说明（vault note）**：env/text/backup 条目、env/text/backup 分组、config、Host、KeyPair、LLM Provider 档案、MCP Server 档案都可以带一段短说明（trim 后最多 8192 字节 UTF-8，不准当密钥用）。条目/档案的 `--description` 可省略（空说明合法）；**更新时未传 flag 则保留原说明**。MCP `senv_env_set` / `senv_text_set` / `senv_backup_set` 的 `description` 同理（省略 = 保留）。
- **默认分组**：未指定时用 `default`；`env export` 只导出已 activate 的 env 分组（`senv env group activate <name>`）。init 会建 env `default`、text `default`/`llm-keys`，以及 backup `default`（存量 vault 打开 backup Manager 时幂等补建）。
- **禁止隐式建组**：`env set` / `text set` / `text import` / `backup set` / `backup import` 在组不存在时失败，不再自动建组。新建 env/text/backup 组必须显式：`senv env group add <name> --description "..."`、`senv text group add <name> --description "..."`、`senv backup group add <name> --description "..."`、MCP `senv_group_add`（`kind` 为 env/text/backup，`description` 必填非空）。Host/KeyPair 组仍是档案上的自由文本，不走这套登记。
- **同名覆盖 warning**：多个已激活 env 组出现同名 key 时，`senv env export` 与 `senv env group activate` 在 stderr 打 warning（列出组名与 export 采用哪一组），命令仍 exit 0。MCP `senv_env_export` / `senv_group_activate` 成功时带 `warnings`。`default` 被后激活组覆盖是合法用法。
- **分组命名（约定，软件不强制）**：env 组有两种用法，**先判断 key 再选组**。写入前 `group list`。组名禁止用 `/` 冒充层级。env 组与 text 组同名也不表示同一组。

  **变体组**（外部工具按名读的契约 key，同名不同值，靠 activate 切换；不要为每个服务新开一组）：

  | 组 | 场景 |
  |----|------|
  | `default` | 个人/兜底 |
  | 裸项目名 | 工作/项目：`feg`、`pt`、`vela`、`zilta` |

  **存档组**（自用 key，加服务或机器前缀消撞名，默认不激活，只为查找与 `{{env:...}}` 引用）：

  | 组 | 用在 | key 形态 |
  |----|------|----------|
  | `svc` | 自建服务统装，**不要**再开 `svc-<服务>` | `LITELLM_UI_PASSWORD` |
  | `infra` | 共享基础设施账号 | 已有前缀习惯可保留 |
  | `ai` / `keys` / `notes` / `llm-keys` | 存量桶，复用、不开同义组 | — |

  `device-*` 只留「激活哪台机器就用哪套身份」的项；同一服务多台机器、脚本要同时看见两套密码时，用 key 前缀（`LNV_` / `MSABJ_`）放进存档组，不要再按机器拆组。SSH Host/KeyPair 仍按组织/项目（`feg` / `mv` / `ym` / `default`），不要每台主机一组。说明字段、禁止隐式建组、同名覆盖 warning 已落地（ADR-0026）。
- **env/text/backup 写入带说明**：`senv env set <group:key> <value> --description "..."`、`senv text set <group:key> --file … --description "..."`、`senv text import … --description "..."`、`senv backup set <group:key> --file … --description "..."`、`senv backup import … --description "..."`。省略 `--description` 不改已有说明。

## SSH 资产

- `keypair` 只导入既有 private key，不生成新密钥：`senv keypair import <name> --file <private-key>`；`--group` 设单值归属分组（空 = 未分组，TUI KeyPair Tab 按组侧栏浏览）；`list` 只看指纹/元数据，有值时行尾展示 `group:<name>`。
- `senv keypair rename <old> <new>` 在同一次 mutation 内原子改写引用它的 host `identityKey`；目标名已存在时拒绝且不写入。
- `senv keypair edit <name> --group <g>` 免编辑器改分组或说明（`--group` 与 `--description` 至少给一个；key 材料不动；空 `--group` = 未分组；组名禁止含 `/`）。改组只影响未来 export 路径，已落盘文件不迁移（用 `keypair prune` 清理旧路径残留）；若该钥是本机默认，会改写 `_default.conf` 的 IdentityFile。两个 flag 都未给时报参数错误，不进编辑器。说明不写入密钥文件或 OpenSSH comment。
- `senv keypair export <name>`（`materialize` 为过渡别名）把 private key 明文写到 `~/.ssh/senv/keys/<分组>/<名>`（未分组入 `_ungrouped`；目录 0700、文件 0600），并在能派生公钥时写伴生 `<名>.pub`（0644）；与 `host export` 应用模式的落盘路径相同。仅在用户明确要求时使用；删除 vault 记录不会自动删除已落盘文件（用 `keypair prune` 清理未引用文件）。
- `senv keypair set-default <name>` 把该钥设为本机 OpenSSH `Host *` 兜底：必要时先落盘，再写 `~/.ssh/senv/groups/_default.conf` 并注册 Include。**只存本机、不进 vault、不同步**。`senv keypair clear-default` 删该片段。`list` 在当前默认钥行尾标 `default`。rename/改组/删除默认钥会改写或清除该片段。`host unexport` 删光 `groups/` 时一并清掉默认。
- `host` 管理结构化连接档案，可引用 keypair：`senv host add web --hostname ... --user ... --port ... --keypair web-key`；`--group` 设单值归属分组（空 = 未分组，TUI 按组侧栏浏览；组名禁止含 `/`）、`--tag` 加多值标注（可重复）、`--description` 写 vault 说明（不进 ssh config）；`senv host edit <alias> --group <g>` 免编辑器改分组或 `--description`；`host list` 行尾展示 `group:<name>`（有值时），`host get` 展示 Group/Tags/说明。MCP `ssh_host_list`/`ssh_host_get` 只读返回说明。`--attr`/host `extra` 按 OpenSSH 原样直传，不要接受不可信值。
- `senv host export` 默认是**应用模式**：按分组整树维护 `~/.ssh/senv/`（`groups/<组>.conf` 组片段 + `keys/<组>/<名>` 落盘私钥与伴生 `.pub`），自动落盘缺失的被引用 keypair（私钥已存在跳过不覆盖，缺失的 `.pub` 仍补写），并幂等注册 `~/.ssh/config` 顶部一行 `Include ~/.ssh/senv/groups/*.conf`——导出后 ssh 直接可用，无需手工接线。Host Apply **不改写** `groups/_default.conf`；全量幽灵清理也跳过它。`--group <名>` 只重建该组片段；`--host <别名>` 重建其所在组整文件；组在 vault 消失时仅全量导出清理对应组片段。`--output <file>|-` 是纯渲染模式（stdout/文件片段，零副作用）。`senv host unexport` 摘除注册行并删除组片段（含 `_default.conf`；不碰 vault 与落盘私钥）；`senv keypair prune [--force]` 列出并清理未被任何 host 引用的落盘私钥（非交互终端必须 `--force`；当前默认钥的落盘文件视为引用，跳过）。写文件类操作执行前先向用户确认。片段中 `IdentityFile` 指向的 keypair 不在本机 vault 时（如 host 档案先同步到、keypair 还没到），stderr 逐条 `warning: host <alias> 引用的 keypair <name> 不在本机 vault（可能尚未同步）`，片段照常生成（按未分组占位路径渲染），keypair 同步到后的下一次导出自动收敛。真实 Host 组名撞 `_ungrouped` / `_default` 时导出报错。

## LLM Provider 与 coding agent

- 公共目录操作不需要解锁 vault：`senv ai refresh`、`senv ai catalog status`、`senv ai status`。
- 档案与凭据存 vault：`senv ai provider add/edit/rename/list/show/remove`。`show`/`list` 不返回凭据明文；`add`/`edit` 可带 `--description`（档案说明，不是模型目录文案）；`add` 禁止 `--api-key`，用 TTY prompt、`--api-key-stdin` 或 `--key-ref env:<group>/<key>`。HTTP base URL 必须显式 `--allow-http`。`add`/`edit` 可带 `--background-model <model>`、`--opus-model <model>`、`--sonnet-model <model>` 分别声明档案后台模型与 Claude Code opus/sonnet 档位模型（必须属于模型集；edit 传空串清除声明，未传则保留）。MCP `llm_provider_list` 只读返回档案元数据（含 `api_shape`、`background_model`、`opus_model`、`sonnet_model` 与已设置的 `shape_urls`，未声明则省略），不含凭据明文。
- 新增或替换模型集时必须校验每个模型的 context window：`--catalog-provider` 从 models.dev `limit.context` 读取；自定义模型或目录缺字段时用重复的 `--model-context <model>=<tokens>` 显式提供。缺失即报错且不写档案；已有档案不强制迁移，仍可读取，需要时可 `senv ai provider edit <alias> --model-context ...` 补齐。输出上限、推理档位、无档位推理能力、默认推理档与输入模态可显式设置：重复的 `--model-output <model>=<tokens>`、`--model-reasoning <model>=<effort>[;<effort>...]`（档位分号分隔；非空即视为推理模型）、`--model-reasoning-support <model>`（支持推理但没有可选 effort 档位，如 adaptive/toggle 模型）、`--model-default-reasoning <model>=<effort>`、`--model-modalities <model>=<mod>[,<mod>...]`，以及集合级 `--default-reasoning <effort>`（只填充有档位且尚未解析出默认档的模型）。有档位的模型必须声明默认推理档，且该值必须属于档位列表；senv 不从列表首项或模型名推断。TUI 表单对应「模型输出」「模型推理」「自适应推理」「默认推理档」「输入模态」字段。`show`/MCP 的 `model_info` 展示已保存的 context window/output/reasoning/default_reasoning/input_modalities。
- **操作 provider 先查 models.dev、推理档位声明=网关实测**（2026-11-16 open-design→pi 坑，全文 `knowledge/experience/pi-only-off-thinking-without-declared-efforts.md`）：新增/编辑模型集或补元数据前，先拉 `https://models.dev/api.json` 核对目标模型的 `limit`/`modalities`/`reasoning_options`（context 缺失本就会报错拦下；efforts 目录只作参考）。**声明推理档位（`--model-reasoning`）前必须对该 provider 的网关实测**——目录≠网关，同一模型各网关接受的档位集不同（实例：models.dev 有条目声明 `max`，网关实测 400）：`bogus` 档位值对照确认 `reasoning_effort` 被校验而非静默丢弃；`none`/`off` 看 usage reasoning_tokens 归零（真关思考）；强制推理题对照各档 reasoning_tokens 非零（真生效）。**不声明的代价**：切 pi 后该模型思考档只剩 off——pi 对 `reasoning` 缺失恒只给 `off`；想让 pi 保留 off 选项，档位列表必须显式含 `none`。缺声明的已上线档案用 `edit` 补齐后，须在各机重跑 `senv ai switch` 重投影。
- 推理模型必须显式声明能力：有 effort 档位用 `--model-reasoning`/`--model-default-reasoning`；确认会思考但没有可选 effort 档位的模型（adaptive/toggle）用 `--model-reasoning-support`。两者都没有时 codex catalog 写空档位且不设默认档，不会自动发 `reasoning.effort="none"`。none 是「关闭思考」的有效指令，强制思考模型会拒绝（2026-09-28 scnet 10013、2026-10-20 MiniMax-M3.1-Flash 2013）。接入走网关（new-api 等）多协议转换的 provider 时，接入验收不能只测 chat：anthropic 流式也要实测收尾（同日实测 qwen3.8 经 new-api OpenAI→Anthropic 转换丢 `message_stop`，claude code 必断流；无前缀直连渠道正常）。
- `senv ai provider edit <alias>` 就地编辑：alias 是主键不可改；只改传入的字段，省略的保持原值。元数据 flag 传入但无有效值（如 `--model-output ""`）表示清空该维度；TUI 编辑表单清空字段同义。轮换自有凭据用 `--rotate-key`（TTY）或 `--api-key-stdin`；改走外部引用用 `--key-ref`（会删除原自有凭据）。任一步失败不留部分更新。
- `senv ai provider rename <old> <new>`：同次操作内改档案别名；规范自有凭据 `text:llm-keys/<old>` 一并改名并更新 `credential_ref`；**env 全部分组中值精确等于 `{{text:llm-keys/<old>}}` 的条目改写为 `{{text:llm-keys/<new>}}`**（如 codex switch 写入的 SeedRef）；本机 agent 指针中的 provider 字段同步改写。目标别名或目标 `llm-keys/<new>` 已存在时拒绝且零写入。外部 `--key-ref` 不移动。不改写 coding agent 原生配置或 catalog——输出提醒重跑 `senv ai switch <agent> <new>`。TUI LLM Tab `r` 等价。
- 接入地址统一按 OpenAI 兼容形态落库：`add`/`edit` 会补末段 `/v1` 并收敛尾斜杠，改写时提示；已归一（末段为 `/v1` 或纯数字版本段如 `/v4`，智谱 open.bigmodel.cn 即此类）的输入静默通过；`/v1beta` 等带字母后缀的变体仍不识别、会补成 `…/v1beta/v1`。`list`/`show` 展示的是落库值。
- 形态地址（per-shape URLs，ADR-0027）：重复 flag `--shape-url <api_shape>=<url>`（add/edit，key 取 `openai-chat`/`openai-responses`/`anthropic`）为特定接口形态声明独立接入地址，适合三端点不共根的网关。`openai-chat`/`openai-responses` 的值沿用 base URL 的兼容归一；`anthropic` 的值**原样存储、仅收敛尾斜杠**——应填 claude-code 将拼 `+ /v1/messages` 的 root（如 `…/api/anthropic`），传带 `/v1` 的值不会被修正。edit 传值设置、空值（`--shape-url anthropic=`）清空、省略的 key 保留；flag 给了但无有效值清空全部。URL 校验与 `--allow-http` 门禁与 base URL 一致；`list`/`show` 展示三个形态地址（未设 `-`）。
- `--api-shape`（`openai-chat` | `openai-responses` | `anthropic`）可选声明接口形态；`--api-shape ""` 清除回推断。留空时 `switch` 按目标 agent 协议族归一接入地址；声明后成为兼容判据，但**目标协议族存在显式形态地址时放行**（一份档案可同时服务多族）；无显式地址且与目标 agent 协议族不匹配时 `switch` 拒绝写文件，错误给出三个动作：改档案形态 / 补配该族 `--shape-url` / 换 provider。形态地址的存在性**不反向决定** OpenAI 族内的线协议。
- `senv ai switch <claude-code|codex|kimi|pi|omp|omo|opencode|ocr> <provider> [--models m1,m2] [--default-model D] [--credential-mode auto|env|inline]`（`ocr` 别名 `open-code-review`）会事务式改写目标 coding agent 的原生配置并保存本机指向。**省略 `--models` 即全选 Provider 模型集**，显式给出时保序（逗号分隔或重复给出均可，去重保序）；`--default-model` 只覆盖本次写入的起始模型，**不回写档案**。`--background-model` 同理覆盖本次的后台模型（仅 claude-code 消费）：后台模型按「`--background-model` > 档案 `background_model` > 默认模型」解析并写入 `~/.claude/settings.json` 的 `env.ANTHROPIC_SMALL_FAST_MODEL` 与同值的 `env.ANTHROPIC_DEFAULT_HAIKU_MODEL`（前者管会话压缩等后台任务，后者把 haiku 档位整体重映射；这两个键由 senv 管理，切换覆盖手写值）——缺省必须回退默认模型，因为 claude-code 内置缺省 `claude-haiku` 在自建网关上不存在、会让自动压缩静默失败；走回退时 stderr 给 warning，提示用 `senv ai provider edit <alias> --background-model <model>` 声明更便宜的模型。显式值与档案声明都必须属于 Provider 模型集，否则切换拒绝写文件。`--opus-model` / `--sonnet-model` 同样仅 claude-code 消费，按「单次覆盖 > 档案 `opus_model` / `sonnet_model` > 未声明」解析；非空时按发送名（1M 模型自动带 `[1m]` 后缀）写入 `env.ANTHROPIC_DEFAULT_OPUS_MODEL` / `env.ANTHROPIC_DEFAULT_SONNET_MODEL`，未声明时维持不新增、仅在旧值不在模型集内时自愈的原行为。`CLAUDE_CODE_AUTO_COMPACT_WINDOW` 等其余 env 键不归 senv 管理。1M 上下文按档案 `context_window` 声明（≥1M）投影：给「发送名」加 `[1m]` 后缀——`modelPicker.options[].model` 与顶层 `model` 都带后缀，`behavesAs` 保持不带后缀的 `claude-sonnet-4-5`（窗口判定只看发送名，`behavesAs` 不参与；写在 `behavesAs` 上的 `[1m]` 无效）。后缀在发出请求前被客户端剥掉，网关收到的仍是原始模型名。档案 `context_window` 写错就 `provider edit` 修数据；给物理窗口不足的模型加后缀会导致压缩不触发、被上游 `Context Window Exceeded` 打断，因此只对声明 ≥1M 的模型加。`--model` 已移除：出现即以非 0 退出并提示替代用法（参数校验发生在解锁与写盘之前）。接入地址按目标族解析：显式形态地址优先——claude-code 用 `anthropic_base_url` 原样写回，OpenAI 族按已解析线协议取 `chat_base_url`/`responses_base_url`（`ocr` 按档案 `api_shape` 在 `anthropic` / `openai-responses` / `openai` 三者间直通）；未设回落 `BaseURL` 按协议族转换（Anthropic Messages 剥离末段 `/v1`，其余保持带版本形态）；命令输出 provider、默认模型、模型集条数、实际写入的接入地址及其来源（显式字段名 / 由 BaseURL 推断）。**凭据写回方式由 `--credential-mode` 控制（ADR-0031，默认 auto）**：auto 下支持环境变量反解且能给出非空引用的 agent（codex/kimi/pi/omp/omo/opencode，以及非 Windows 下的 ocr）只写环境变量引用、明文不落盘，claude-code（及 Windows 下的 ocr）回落明文（0600）；`env` 强制引用（claude-code 也切，见下：settings 不写 `ANTHROPIC_BASE_URL`/`ANTHROPIC_AUTH_TOKEN`，改由默认 env 组的契约名条目经 `senv env export` 提供，需先 `eval "$(senv env export)"` 再启动 agent）；`inline` 强制明文（ADR-0002 原行为；**codex 拒绝 inline**：只有 `env_key` 变量名槽，明文会变成 Missing environment variable）。 切换成功后若本机有 codex app-server daemon，须按提示重启（默认建议重启）；跳过则 TUI 仍可能报 Missing environment variable: `<env_key>`。各 agent 引用语法：codex `env_key`、kimi `api_key_env`（与 `api_key` 互斥）、pi 与 omo `"$NAME"` 插值、omp 裸环境变量名、opencode `"{env:NAME}"`、ocr `api_key_cmd: "printenv NAME"`（非 Windows；与 `api_key` 互斥）。环境变量名保证可由 `senv env export` 提供（claude-code 除外，它用契约名）——`credential_ref` 为 `env:<g>/<k>` 时就是 `<k>`（shell 里既有的名字，零额外操作）；为 `text:<g>/<k>`（含自有凭据 `text:llm-keys/<alias>`）时是 `SENV_<ALIAS>_API_KEY`（alias 净化大写、`-` 变 `_`），切换会在**默认 env 组**补一条同名引用条目（值 `{{text:<g>/<k>}}`，已存在同名条目则不覆盖）。claude-code 的 env 模式改用 Claude Code 只认的契约名：`ANTHROPIC_AUTH_TOKEN`（值 = 档案凭据引用 `{{text:<g>:<k>}}` 或 `{{env:<g>:<k>}}`）与 `ANTHROPIC_BASE_URL`（值 = 解析后的接入地址），都写进**默认 env 组**并带 `senv-managed:` description 归属标记；带标记条目反复切 provider 直接覆盖，无标记同名条目值不同或只存在于未激活组时切换 fail closed（零写盘，错误给 `senv env delete <g>:<k>` / `senv env group activate <g>` 指引），切回 inline/auto 后带标记条目被 best-effort 删除、用户条目不动。取凭据的前提是 `eval "$(senv env export --if-session)"` 已生效：非 claude-code 的 agent 在引用组未激活时切换会给出可操作 warning（`senv env group activate <g>`），同名条目被占用且值不同时也会提示核对；已运行的 `codex app-server`（Codex Desktop / SSH 远程）只在启动时拷贝环境与配置，export 或切换后需重启，否则 TUI 仍报 `Missing environment variable`（同机 `codex exec` 却能通）。**`senv ai switch codex`、`senv mcp export --agent codex`、`senv mcp install codex` 写回成功后会探测本机 daemon：探测到在跑就提示并询问是否执行 `codex app-server daemon restart`**（TUI 里同一个写回完成后弹确认框）；探测不到则完全静默。重启由 senv 发起，并把 `senv env export` 会解析出的变量注入新 daemon 的环境——daemon 继承启动它的进程的环境，从没 eval 过 export 的 shell 里重启会让新 daemon 缺凭据。非交互场景（`--yes`、`--print`、未接 TTY）只打印一行提示，不代为重启。档案跨机同步后 `credential_ref` 指向的条目可能尚未在本机：`switch` 保持 fail-closed（零写入），错误指明缺失的完整引用（如 `text:llm-keys/<alias>`）与修复指引（`senv text add` 或从已有机器同步）。
- Agent 模型集按各 agent 原生机制落盘，使 agent 自己的模型选择器能在集合内换模型：claude-code 写 `modelPicker`（`replaceBuiltInOptions: true`，每行带 `behavesAs` 映射到已知 Claude 模型，避免新版本把自定义模型当未知模型告警；声明 ≥1M 的模型其行 `model` 与顶层 `model` 带 `[1m]` 后缀开启 1M 窗口）、codex 生成 `~/.codex/model-catalogs/senv-<alias>.json` 并让 `model_catalog_json` 指向它、kimi 每个模型一条 `[models."senv-<alias>/<m>"]`、pi 写 `providers.<id>.models[]`（若 `settings.json` 已有非空 `enabledModels`，同时把本次默认模型置顶并加入 `senv-<alias>/*`，否则 PI 会优先选 scope 首个模型而不是默认模型）、omo 同 pi 写 `~/.omo/agent/models.json` 的 `providers.<id>.models[]` 并在同一目录 `settings.json` 写 `defaultProvider`/`defaultModel`（同样处理 `enabledModels`）、omp 写 `models.yml` 的 `providers.<id>.models[]` 并在 `config.yml` 写 `modelRoles.default: "senv-<alias>/<默认模型>"`（无 enabledModels 概念；smol/slow/plan 等其它角色与用户其它键原样保留）、opencode 写 `provider.<id>.models{}`、ocr 写 `~/.opencodereview/config.json` 的 `custom_providers.<id>`（含 `url`/`protocol`/`model`/`models[]` 与 `api_key_cmd` 或 `api_key`，顶层写 `provider`/`model`；验证锚点 `open-code-review v1.13.0`，ADR-0037）。模型集超过 20 个时命令提示可用 `--models` 缩小。
- 模型元数据随切换投影进各 agent，避免落到内置默认值（pi 缺省 context 128k/output 16k、opencode 缺省 limit 0、kimi 无 thinking）：context window 写 pi/omp/omo `contextWindow`、opencode `limit.context`、kimi `max_context_size`、codex catalog `context_window`；输出上限写 pi/omp/omo `maxTokens`、opencode `limit.output`、kimi `max_output_size`；推理能力写 pi/omp/omo/opencode `reasoning: true`、kimi `capabilities=["thinking"]`+`support_efforts`、codex `supported_reasoning_levels`。有档位且能映到 pi 思考档时，pi/omp/omo 的模型条目再写 `thinkingLevelMap`（七档：有的写同名值，`none` 映到 `off`，没有的写 null）；pi/omo 的 `settings.json` 按模型写 `modelThinkingLevels`（键 `senv-<alias>/<modelId>`，`none` 写成 `off`），不写全局 `defaultThinkingLevel`，其它 provider 的键保留。omp 只写模型上的 `thinkingLevelMap`。默认档：档案显式值优先；未声明时去掉 `none`/`off`，按 `minimal < low < medium < high < xhigh < max` 取次高（只剩一档就用它），认不出的档名不参与。推断只在投影时发生，不回写 vault。解析出的默认档写 codex `default_reasoning_level`；输入模态写 Codex `input_modalities`、kimi `image_in`/`video_in`、pi/omp/omo `input`、opencode `modalities.input`，按各 agent schema 取值范围收敛：pi/omp/omo 仅透传 text/image、codex 仅 text/image/audio（models.dev 的 audio/pdf/video 等超出值在投影时丢弃，全被过滤时 pi/omo 省略 `input`、codex 回退 `["text"]`），opencode/kimi 原样保留。未知字段一律省略而不是写 0/false；codex catalog 除外——无档位、或有档位但解析不出默认档时写空 `supported_reasoning_levels` 并省略 `default_reasoning_level`；缺输入模态写 `["text"]`。切换 codex 时 senv 还会把顶层 `model_reasoning_effort` 收敛到本次默认模型解析出的档（显式默认档，否则次高）；解析不出时删除该键，避免继承上一个模型的 `none`。不从档位列表首项推断，也不把未知档投影成 `none`。旧档案缺显式默认档仍可切换、不回写 vault，输出会说明已按次高档投影，并提示可 `edit` 改成显式默认档。
- 档案显式声明的 `api_shape` 决定 kimi/pi/omp/omo/opencode 在 OpenAI 兼容族内的线协议：pi/omp/omo `api` 字段（同取值集，`openai-completions`/`openai-responses`）与 kimi provider `type` 在 `openai-completions`/`openai`（chat）与 `openai-responses`/`openai_responses`（responses）间选择，opencode 在声明 `openai-responses` 时用 `@ai-sdk/openai`；未声明时维持各自既有默认。codex 上游已移除 chat 线协议，`wire_api` 恒写 `responses`、地址取 `responses_base_url`（未设则回落 `BaseURL`）；声明 `openai-chat` 且无 `responses_base_url` 的档案切换 codex 会被拒绝。实际写入地址跟随已解析线协议：chat 时取 `chat_base_url`，responses 时取 `responses_base_url`，对应形态地址未设则回落 `BaseURL`。
- 切换会清理上一次 senv 写入、本次不再需要的条目，并删除不再被任何 agent 指向的 `senv-<alias>.json` catalog；**用户自有条目与自有文件既不改也不删**。缩集或换 provider 后重跑一次 `senv ai switch` 即可对齐。
- `senv ai status` 免解锁可用，显示 `provider / 默认模型（N 个模型）` 与切换时间；vault 已解锁且指针里的模型已不在档案中（档案缩集/改名）时附漂移提示，判定只看指针与档案、**不解析 agent 配置文件**，档案不可得时省略提示。TUI LLM Tab 的 `M` 是「仅换默认模型」入口（限定在已写入的 Agent 模型集内）。
- MCP 只提供 provider 档案与 agent 指向的只读查询；不能通过 MCP 添加 provider 或切换 agent。

## MCP Server 档案与导出

- 档案存 vault，别名唯一标识。传输三选一，字段互斥：`stdio` 用 `--command`（必填）/`--arg`/`--env`；`http`/`sse` 用 `--url`（必填，http(s)）/`--header "Name: Value"`，不接受 command/args/env。`senv mcp add github --command npx --arg -y --arg @modelcontextprotocol/server-github --env GITHUB_TOKEN={{env:secrets:GH_TOKEN}}`；remote 示例：`senv mcp add web --transport http --url "https://api.example.com/mcp?key={{env:secrets:KEY}}" --header "Authorization: Bearer {{env:secrets:T}}"`。`--arg`/`--header` 可重复；url/header 值与 env 值一样按模板原样存储、导出时才解析。
- `senv mcp import <file> [--dry-run]`：把既有 agent 配置文件批量建档。JSON 读 `mcpServers` 对象（Claude/Cursor/ZCode/Kimi 惯例），`.toml` 读 `[mcp_servers.<alias>]`（Codex）。传输识别：显式 `type`（http/sse/stdio）优先，无 type 有 `url` 按 `http`，有 `command` 按 `stdio`；codex 的 `transport: streamable-http` 归一为 `http`。值原样保存；别名已存在报 conflict 跳过（**从不覆盖**）；个别条目失败不中止其余，命令以非零退出汇总。
- `senv mcp list` 只列别名/传输/命令（remote 显示 `scheme://host` 来源）/env 键名，**不输出值、url query 与 header**；`senv mcp get <alias>` 才展示完整字段（含值），是 CLI 解密面。`senv mcp edit <alias>` 就地改字段（别名不可改；`--transport` 可切换传输，切换后字段集整体替换并按目标传输校验，失败不落库；`--arg`/`--env`/`--header` 传了即整体替换，`--unset-env`/`--unset-header` 删单个键）。`senv mcp delete <alias>` 只删档案，不动任何 agent 配置。
- 导出：`senv mcp export --agent codex,cursor` 或 `--all`（必须显式给目标，没有默认全量）。MCP 导出目标是 `claude-code` / `claude-desktop` / `cursor` / `codex` / `zcode` / `kimi` / `pi` / `omp` / `omo` / `dsh`——**不含 `opencode`**（`ai switch` 支持 opencode，但其 MCP 配置 schema 是 `mcp` + `local`/`remote` + `command` 数组 + `environment`，与 JSON 族 `mcpServers` 不兼容，尚未适配）。按目标 agent 的格式合并写入其**全局配置**：JSON 族 stdio 写 `command/args/env`、remote 写 `type/url/headers`；Codex TOML 只写 `url` 与 `http_headers = { Name = "Value" }`（不是 JSON 族的 `headers`；**不写 `transport`**——codex 由 `url` 推断 streamable HTTP，已在 codex-cli 0.163 验证）。`--dry-run` 只出计划，`--print` 只输出片段，二者都不落盘。实际写入了 codex（`mcp export` / `unexport` / `install codex`）时，senv 会探测本机 `codex app-server` daemon：在跑就提示并询问是否重启（写入的 `mcp_servers` 与切换的 provider 都要重启才被 codex 读到），探测不到则静默；细节见 `senv ai switch` 一节。
- **remote 能力矩阵**：目标 agent 配置格式表达不了的条目在计划里标 `error` 并说明原因，该 agent 文件不动、其余 agent 继续（已知：claude-desktop 不支持任何 remote 条目；**codex 与 omo 只支持 stdio + streamable HTTP，拒绝 `sse`**；codex remote 通过 `http_headers` 支持 headers；zcode/kimi 未核验 sse）。senv 只写各 agent 文档化键，不猜键名：`type`/`transport` 只在声明的目标上写（**codex、pi、kimi 无该键**；omp 有该键且 remote 必须写 `type: "http"|"sse"`；pi/kimi 的 http 与 sse 落盘形状相同）。**omp（Oh My Pi）内置 MCP**：user 配置 `~/.omp/agent/mcp.json`、project `.omp/mcp.json`，无前置依赖；路径解析镜像 omp（`OMP_PROFILE`/`PI_PROFILE` → `~/.omp/profiles/<name>/agent`，`PI_CONFIG_DIR` 改配置根，`PI_CODING_AGENT_DIR` 仅默认 profile 生效，值字面解析不展开 `~`；XDG 不支持）。provider 配置是 `models.yml`（YAML，不是 pi 的 models.json）+ `config.yml` 的 `modelRoles.default`；验证锚点：oh-my-pi v18.3.3 + docs/mcp-config.md、docs/models.md、docs/config-usage.md、packages/utils/src/dirs.ts（ADR-0030）。**omo（OmO，别名 `oh-my-openagent`）内置 MCP**：user 配置 `~/.omo/agent/mcp.json`、project `.omo/mcp.json`，无前置依赖；路径解析 `OMO_CODING_AGENT_DIR` → `SENPI_CODING_AGENT_DIR` → `PI_CODING_AGENT_DIR` → `~/.omo/agent`，值字面解析不展开 `~`。**不跟随 OmO 从 cwd 向上找 `.omo/agent` 的项目级重定向**：`ai switch` 与 `mcp export` 的 user scope 一律写用户级目录，因此若某项目里存在 `.omo/agent`，它会遮住 senv 的 user scope 写入——需要项目级 MCP 配置时用 `--scope project`。llm 侧写 `models.json` 的 `providers.<id>` 与 `settings.json` 的 `defaultProvider`/`defaultModel`；`enabledModels` 非空时必须把默认模型 scope 置顶，否则 OmO 启动会取 scope 首项而不是默认模型。**mcp.json schema 只接受 `stdio`/`http`**（SSE 是 http 内部 fallback，不是可写类型），sse 档案在计划里标 error。skills 面无需额外配置：OmO 已扫描 `~/.agents/skills` 与项目 `.agents/skills`，正是 `senv skill apply` 的默认根。验证锚点：OmO v5.1.47 + 内置 docs/mcp.md、docs/models.md、docs/settings.md、docs/skills.md（ADR-0032）。**pi 无内置 MCP**：配置写 `$PI_CODING_AGENT_DIR/mcp.json`（默认 `~/.pi/agent/mcp.json`），由 pi-mcp-adapter 扩展读取（`pi install npm:pi-mcp-adapter`，stdio/http/sse + headers 均支持）；此类适配器目标的前置依赖会随安装/导出计划输出，并在写盘前自动尝试安装（检测 `settings.json` 的 `packages` 已装则跳过；安装失败/不在 PATH 只提示，导出与写盘继续，失败不计入导出失败）。**dsh（DeepSeek Harness，别名 `deepseek-harness`）**：写 `$DSH_HOME/cordis.patch.yml`（`DSH_HOME` 非空时用并展开 `~`，否则 `~/.dsh`；user/project 同路径，DSH 无项目级 patch 层）尾部的 senv 受管标记块，每个受管 server 是同一个 `- insert:` 行里的一个条目（`id: senv-mcp-<serverName>`）；块外字节（注释、`!!js`、用户条目）逐字节保留。**只能写 insert 行**：patch 层的裸 `- id/name/config` 是覆盖已有条目，id 不存在时 DSH 只打一行 stderr warning、退出码 0，条目静默丢弃。`serverName` 必须匹配 `[A-Za-z0-9_-]{1,32}`（不合规别名确定性归一 + alias hash 后缀），同文件重复的 id/serverName 直接拒绝写盘；`transport` 只有 `stdio` 与 `streamable-http`（`http` 档案映射为后者，`sse` plan-error）；home patch 由 `dsh-hmr` watch，写盘后热重载，HMR 关闭才需重启；删空最后一个受管条目会写显式 `[]`（DSH 对空 patch 文件启动报错）。验证锚点 DSH Desktop 0.2.2-rc.1（ADR-0034）。
- **明文落盘**：导出会把解析后的 env、url 与 header 值明文写进 agent 配置文件（0600，覆盖前备份 `<file>.bak`）。计划里会标出哪些条目含明文，执行前需确认；agent 与用户确认是必要前提，不要把值复述进回复或日志。
- **引用缺失宽松写入**：`{{env:...}}`/`{{text:...}}` 引用目标在本机缺失时不再终止该 agent 的写入——模板原文照写入文件、stderr 逐条 warning（含缺失的 env/text 名）、计划标注 `[未解析引用]`。典型场景是档案先随 sync 到新机器、凭据后补；补齐后重跑 export 即收敛（产生新指纹，按漂移语义处理）。
- 漂移与覆盖：senv 用本机台账 `~/.config/senv/mcp-exports.json`（不进 vault、不同步）判断条目是否由自己写入（指纹覆盖 url/headers）；目标条目被本地改过或是别人写的，默认拒绝覆盖，需 `--force`。台账损坏时按「全部外部条目」处理。旧版本导出的 stdio 条目指纹在升级后依然有效。
- 撤回：`senv mcp unexport --agent <id>|--all [alias...]`，依据台账移除（传输无关）；与 senv 写入内容一致的直接删除，被本地改过的需逐条确认。删除档案不会自动撤回已导出的条目。
- `command` 原样写入，不做绝对路径归一（`npx`/`uvx` 依赖 agent 自身 PATH）；不透传 `disabled`/`autoApprove` 等 agent 特有键。
- MCP 工具只提供 `mcp_server_list`（alias/传输类型/描述，不含值、env 键名、url 与 headers）；导出、导入与写入走 CLI 或 TUI MCP Tab，不能通过 MCP 工具做。

## Agent Skill（`senv skill`）

`senv skill` 是统一的 Agent Skill 分发源（覆盖公开通用与私有 skill），支持两种存储模式（ADR-0045）：**`bundled`（默认，密文托管）**把 skill 目录（根下直接是 `SKILL.md`）打成确定性 ustar `tar.gz` 加密存进 `<数据目录>/skills/<group>/<id>.enc`；**`external`（外部指针）**仅限单根远端上游（`github://`/`skillhub://`/`http(s)://`，`mount == "."`），**不写 `.enc` 入 vault**，仅在 `skill_index.json` 锁定上游指纹（如 GitHub 40 位 commit SHA）与内容 `SubtreeSHA256`，`apply` 经本机内容寻址缓存（`<UserCacheDir>/senv/skills/trees/<sha256>/`，可由 `SENV_SKILL_CACHE_DIR` 覆写）或按锁定指纹直拉校验后落盘，摆脱 1 MiB/8 MiB vault 上限。用法以 `senv skill --help` 与各子命令 help 为准。

- **分组、多对多场景成员与安装元数据（ADR-0042）**：每个 skill 保留唯一存储主组（`skills/<group>/<id>.enc`），同时可通过 `SkillGroup.Skills` 加入任意多个**自定义场景分组**。分组和条目均可声明 `default_install`（是否纳入 `apply --default`）、`install_scope`（`global` | `project`）、`install_path`（仅 `project` 可选，支持 `~` 如 `~/code`）与 `targets`（`agents` | `claude`）；条目未显式设置时**仅继承主分组**（不从额外场景组继承），最终兜底 `default_install=false`、`install_scope=global`、`targets=[agents,claude]`。
- `senv skill group list [--json]`、`show <name> [--json]`、`add <name> --description "..." [--skill id1,id2]`、`edit <name>`、`delete <name> [--force]`、`member add <group> <id...>`、`member remove <group> <id...>`、`member set <group> [<id...> | --clear]`：管理分组说明、组级策略与多对多额外成员。`default` 与含主归属 skill 的组始终禁止删除；仅含额外引用的自定义场景组须 `--force` 删除且保留 skill 本体；`member remove` 拒绝移除主归属条目（改用 `skill edit --group`）。
- `senv skill add <id> (--source <dir|file> | --upstream <path|url>) [--mode bundled|external] [--group g] [--extra-group g1,g2] [--description "..."] [--version v] [--note "..."] [--keep-versions N] [--default-install|--no-default-install] [--scope global|project] [--install-path ~/dir] [--target agents|claude|all] [--extra "..."|--extra-file f] [--force]`：`--source` 与 `--upstream` 至少提供其一；默认 `bundled` 模式（打包加密入库）；传 `--mode external` 时只接受单根远端 `--upstream`（自动默认 `--mount .`，拒绝 `--source`/`--version`/`--note`/本地路径），校验后写入本机缓存与锁定索引（不写 `.enc`，上限 128 MiB 总内容 / 32 MiB 单文件 / 8192 条目）。`bundled` 模式下版本号优先级 `--version` > `SKILL.md` frontmatter > HTTP `X-Skill-Version` > 自动分配（`v1` → `v<N>`），版本快照存为 `skills/<group>/<id>@<version>.enc`，**默认每个 skill 自动保留最新 5 版**（始终保留当前活跃版，`--keep-versions 0` 关闭自动裁剪）；`--force` 保留未传入的元数据 flag。拒绝符号链接与特殊文件，打包自动忽略 `.senv-owned`。不要把密钥写进 skill 目录、`--description`、`--note`、`--extra` 或 `--upstream` URL（拒绝 `userinfo`）。
- `senv skill edit <id> [--group g] [--add-group g1,g2] [--remove-group g1,g2] [--description "..."] [--default-install true|false|inherit] [--scope global|project|inherit] [--install-path ~/dir|inherit] [--target agents|claude|all|inherit] [--extra "..."|--extra-file f] [--upstream <path|url|clear>] [--mode bundled|external] [--force]`：修改索引元数据并支持 **`bundled <-> external` 互转**。`bundled -> external` 要求单根远端上游，内容与上次同步一致且指纹齐全时走零网络快路径（写入本机缓存、切换索引并删除旧 `.enc` / `@<ver>.enc`，`senv sync` 生成 tombstone 清理远端；有未同步本地修改时 fail-closed 拒绝，须 `--force` 按远端重锁）；`external -> bundled` 从缓存或锁定上游物化后按 `bundled` 1 MiB/8 MiB 校验打包入库。改 `--group` 时 `bundled` 迁移密文、`external` 纯改索引。`extra_info`（≤32 KiB，Markdown）在两种模式下均会在 `apply` 时追加到 `SKILL.md` 末尾。
- **上游源追踪与拉取（ADR-0039 / ADR-0041 / ADR-0043 / ADR-0044）**：
  - `upstream` 支持五类来源：
    1. 本地目录/单文件（`~/...` 或绝对路径，禁 `..`、裸 `~`/`/`）；
    2. **GitHub 仓库/子目录**：`github://<owner>/<repo>[/<subpath>][@<ref>]`（省略 `@<ref>` 查 `HEAD`；`subpath` 允许合法点目录如 `.agents/skills/senv-cli`，禁 `.`/`..`/空段/`\`/`:`/query/fragment/userinfo）与浏览器 URL `https://github.com/<owner>/<repo>/tree/<ref>[/<subpath>]`。纯 Go HTTP 调 GitHub REST API + Tarball（上限 64 MiB，流式按 `subpath` 过滤，monorepo 无关目录不误伤目标 skill）；**`check-upstream`/`pull` 与 TUI 批量检查共享进程内 `UpstreamFetchCache`**（同仓多 skill 仅 1 次 commit SHA + 最多 1 次 tarball；SHA 与本地子树未变时零下载快判 `up-to-date`）；未配 `--auth` 时自动复用 `GITHUB_TOKEN`/`GH_TOKEN`（仅同源发往 API host，302 跳转 `codeload.github.com` 自动剥离），403/429 限速提示配置 `GITHUB_TOKEN` 或 `--auth`；
    3. HTTP(S) URL（Markdown/text、zip 或 gzip tar 归档；`https://` 放行，`http://` 仅内网/本机放行，公网明文须 `SENV_ALLOW_INSECURE_HTTP=1` 豁免；重定向逐跳复验且拒绝 `userinfo` 与 `text/html`）；
    4. SkillHub URI（`skillhub://`、`skillhub+https://`、`skillhub+http://<host[:port]>/<ns>/<slug>[@<ver>]`）；
    5. 带子路径前缀的完整 SkillHub resolve URL（`http(s)://.../api/[cli/]v1/skills/<ns>/<slug>/resolve`）。
  - **私有上游认证与跨源隔离**：`senv skill upstream add/edit`（`--auth` / `--auth-header`）与 `senv skill add/edit`（`--upstream-auth` / `--upstream-auth-header`）**强制只接受凭据引用**（`{{env:group:key}}` / `{{text:group:key}}` 从 vault 实时解密随 sync 跨机生效，或 `env:<VAR_NAME>` 读进程环境变量），严格拒绝裸明文 token。默认发 `Authorization: Bearer <token>`；跨源 `downloadUrl` 或 302 跳转至 S3/OSS 时自动剥离认证头，避免 S3 400 与令牌泄露。SkillHub `check-upstream` 在 `fingerprint` 与本地子树哈希均未变时零下载快判 `up-to-date`；zip 纯内存安全解包（≤8 MiB / 1024 条目、拒 symlink 与 `..`、自动剥离 `.skillhub/` 与唯一冗余顶层目录）。
  - `senv skill upstream list|add|edit|remove`：管理单 skill 的多条 `(name, source, mount, auth)` 绑定（默认挂载 `references/<name>`，`--mount .` 为单根镜像）；`senv skill check-upstream [id ...] [--group g1,g2 | --all] [--upstream <name>] [--json] [--exit-code] [--refresh]`：只读比对差异，本地路径缺失报 `missing`，本地改过挂载子树报 `conflict`，加 `--exit-code` 在存在 `outdated`/`conflict`/`error` 时返回非 0 退出码。
  - `senv skill pull [id ...] | --group g1,g2 | --all [--upstream <name>] [--force] [--dry-run] [--yes] [--version v] [--note "..."] [--refresh]`：显式选择器拉取上游变更并写入新版本快照，**完整保留元数据、`extra_info` 与既有历史版本**（上游改内容未 bump 版本时自动顺延为 `<ver>-2` 等，不覆写旧快照）；非交互须 `--yes`，写操作进 `op_skill` 审计，pull 后按提示跑 `senv sync` 与 `senv skill apply`。
- `senv skill list [--group g1,g2] [--default] [--scope global|project] [--json] [--refresh]`（展示主组与额外分组标记，`--group` 支持多组并集）、`senv skill show <id>[@<version>]`（元数据 + 额外分组 + 版本历史 + 生效安装策略 + 文件清单，不打印内容）、`senv skill version list|use|remove|prune`（列出版本、切换/回滚当前活跃版、删除非活跃版本，支持 `<id> <ver>` 或 `<id>@<ver>`；`prune [id...] [--all] [--keep 5] [--dry-run] [--json]` 批量裁剪旧快照并始终保留当前活跃版）、`senv skill remove <id>`（别名 `rm`；**只删 vault 条目、全部版本快照与全部分组中的成员引用，已 apply 到本机的目录保留**）。
- `senv skill apply [<id>[@<version>]...] | --group g1,g2 | --default | --all [--adopt]`：恰好一种 skill 选择器——多个 id（可带 `@<version>` 安装指定快照而不改 vault 活跃版）、按分组（可重复或逗号分隔 `--group g1,g2`，取主归属 ∪ 额外成员去重并集；传入不存在组名时 fail-fast 报错）、**`--default`（新机初始化与日常对齐首选，只装生效 `default_install=true` 的条目）**、或 `--all`。
  - **安装位置自动路由（未传 `--scope` 时）**：`global` → `$HOME`；`project` 且有 `install_path` → 展开该路径，**本机不存在该目录时 `skip-missing-path` 并告警跳过**（不乱建目录）；`project` 且无 `install_path` → `skip-project-only` 跳过，提示切到项目目录显式 `--scope project` 安装。
  - **防越界保护**：显式 `--scope global` 选中 `project` 类 skill 时默认 `skip-scope-mismatch` 拒绝落入全局（需 `--force-scope` 才放行）；`--scope project` 可配 `--dir <path>` 指定项目根而无需先 `cd`。
  - **安全接管非托管目录（`--adopt`，ADR-0044）**：默认（不传 `--adopt`）对无 `.senv-owned` 的已有目录报 `skip-conflict` 跳过；显式传 `--adopt` 时，将无 `.senv-owned` 的**普通目录**规划为 `backup+overwrite`，先备份到 `$HOME/.local/state/senv/skill-apply/backups/` 再原子换入新树并写 `.senv-owned`（适合存量机器平滑切入 senv 统一分发）；**符号链接与非目录目标无论是否 `--adopt` 一律保持 `skip-conflict`**。
  - 未传 `--target` 时按每条 skill 生效 `targets` 写根；每个根动作：`create` / `skip` / `skip-conflict` / `skip-missing-path` / `skip-project-only` / `skip-scope-mismatch` / `backup+overwrite`（旧树在 `$HOME/.local/state/senv/skill-apply/backups/`）。成功后写 `.senv-owned`（带版本时写 JSON 元数据记录已装版本，无版本时为空文件）。
- `senv skill unapply [<id>...] | --group g1,g2 | --default | --all`：选择器 / `--scope` / `--dir` / `--target` / `--dry-run` / `--yes` 与 apply 对称。只删除带 `.senv-owned` 的托管目录；不删 vault。
- **agent 的做法**：先 `senv session status`；日常对齐或新机装机**一律用 `senv skill apply --default --dry-run`**（不要无脑 `--all` 把项目/按需 skill 装进全局）；存量机器首次切入统一分发时先 `--default --adopt --dry-run` 核对计划；给用户看计划并获同意后再加 `--yes`。改分组/说明/安装策略优先用 `senv skill edit`，不要用 `add --force`。
- **与外部工具解耦**：`skill apply` 不调用、不修改 `dotf` 等外部工具，也不卸载任何 skill。
- **存量软链不自动迁移**：既有手工软链 skill 不会被自动入库或接管（即使 `--adopt` 也跳过符号链接）；要纳入需用户明确决定后手工 `skill add`，并先自行处理原软链（否则 apply 会 `skip-conflict`）。
- **体积上限**：`bundled` 模式打包压缩明文（`tar.gz`）≤ **1 MiB**、解压 `tar` ≤ **8 MiB**、条目 ≤ **1024**；`skill` 密文单条上限保持 **1.5 MiB**（server 零改动）。`external` 指针模式不入 vault 密文，本机缓存与落盘安全上限为 **128 MiB 总内容 / 32 MiB 单文件 / 8192 条目**（同样严格拒绝 symlink 与路径穿越）。超限报错点名上限，不截断。
- **server provider 发布顺序**：`skill`/`skill_index` 在同步白名单里，白名单编进 senv-server 二进制。**必须先升级 senv-server 镜像，再让任何 client `skill add` / `senv sync` push**，否则旧 server 拒绝未知 kind，整批 push 失败（对齐 backup 的发布顺序，见 `docs/senv-server.md`）。git provider 无此约束。
- **批量与请求体**：客户端按 **≤500 条/批自动分批**推送（`SENV_PUSH_BATCH` 可调 1..1000，非法值回退默认），服务端单批上限 1000；每批成功后立即持久化同步状态，批内出现真实冲突会**停止后续批次**并保留未推条目（下次 `senv sync` 续推）。请求体上限 64 MB 仍按批生效；满额 skill（约 1.5 MiB）单批约 40 条可能触达该上限（413），大批量入库仍建议分几次 `skill add` + `senv sync`。
- 其它：`skill` 写操作进本机审计（`op_skill`，只记标识不记内容）；`senv passwd`（rekey）、`doctor` 与孤儿数据检测都覆盖 `skills/`。可用 `skill unapply` 撤回带 `.senv-owned` 的托管目录（不删 vault）；TUI Skill Tab（Providers 之后）以分组侧栏浏览，支持分组 CRUD、组成员多选、条目自定义组勾选、入库/详情/删除 vault、按 scope 查看状态与单条/整组 apply/unapply（计划页确认）。仍不做 skill 的 MCP 工具面与 kiro 根。

## server 模式

git provider 之外，vault 可托管在 senv-server 上：

- 接入（注册流程）：服务端 admin 签发一次性注册码 `senv-server admin create-registration <user> [--expires 30m] [--dsn ...]`（默认 30 分钟；明文码只打印一次，库中只存 SHA-256）→ 客户端 `senv server register --address <url> --code <code> --name <设备名> [--vault main]`。设备名 1–128 字符、不含控制字符；同用户同名 client 报冲突且**注册码不被消费**（换名重试即可）；无效/过期/已用码统一报「注册码无效或已过期」并计入来源 IP 限速（防枚举），注册成功返回一次性明文 token（同样只存哈希）。或全新机器直接 `senv init --server <url>`（token 默认取 `SENV_SERVER_TOKEN`）。vault 密码永不上传。
- token 存储：server token 存 `<configPath>/server-token.json`（0600，机器本地），**不在 settings.json**——settings.json 会被 git provider 同步，token 绝不能进 git 远端；`.gitignore`（覆盖 `server-token.json`、`mcp-exports.json` 等机器本地工件）自动生成，`git add` 亦有排除路径规格兜底。旧版 settings 内嵌 token 在下次读取时自动迁移。**旧 vault 没有 `.gitignore` 时**（早于该特性初始化）在 `sync`/`push`/`commit` 前自动补写；sync/pull/push 的「脏」判定与 `git status` 预览也只统计会被暂存的更改，`.senv-vault.lock`、`mcp-exports.json` 等机器本地工件不会再把 `senv sync` 误判为有待提交更改。
- 地址 scheme：默认只接受 `https://`。明文 http 按主机分流——内网/本机地址直接放行、无需任何豁免；公网地址仍须 `SENV_ALLOW_INSECURE_HTTP=1` 显式豁免，且豁免生效时向 stderr 告警。内网/本机地址指私网网段、回环、链路本地、IPv6 ULA、CGNAT（100.64.0.0/10）字面量 IP，以及 `localhost`、`.lan`、`.local`、`.internal`、`.home.arpa` 域名；判定只做字面量、不做 DNS 解析，所以域名解析到私网 IP 时仍按公网地址处理。
- 同步：`senv sync`（server provider 为增量 pull + 按条目乐观锁 push）。服务端支持流式 gzip、游标分页（`limit`/`max_bytes`/`include_deleted`）、`metadata_hash` 跳过冗余 `GET /metadata`，以及按 key 批量查询端点 `POST /v1/vaults/{vault}/entries/lookup`（旧 server 返回 404/405 时自动降级回退）。客户端超时按阶段分层（建连/TLS 10s、响应头及响应体活跃读 stall 默认 30s，可通过 `SENV_SERVER_TIMEOUT` 覆盖），区分「同步超时」与「server 暂不可达」。只读与 help/无效命令退出时不触发 `autoPush`。同步通道覆盖 env/text/backup/config、LLM Provider 档案（`llm_providers/<alias>.enc`）、MCP Server 档案（`mcp_servers/<alias>.enc`）与 SSH 资产档案（`hosts/<alias>.enc`、`keypairs/<name>.enc`，KeyPair 档案含私钥本体）、私有 skill（`skills/<group>/<id>.enc` + `skill_index.json`，见「私有 Agent Skill」）——新机器首次同步即拉到全部档案，凭 vault 口令即可取用，含 `senv backup get`；Coding Agent 切换指针、MCP 导出台账与本机默认密钥对是本机状态，不同步；`~/.ssh/senv/` 下已落盘文件与 `~/.ssh/config` 的 senv 注册行也是本机状态，不同步——新机器首次同步后跑一次 `senv host export`（应用模式）即自动重建组片段、落盘缺失私钥并完成注册（默认钥需在该机再 `keypair set-default`）。冲突时默认不改任何一侧，先尝试等价密文假冲突自愈、`skill_index` 三方自动合并，以及非 `llm-keys` 文本条目的严格无冲突三方自动合并（ADR-0040：基于服务端历史精确共同祖先 `base`，仅自动合并双端纯末尾追加或非重叠行修改，重叠修改/描述分歧/`llm-keys` 均 fail-closed 退回人工或规则裁决；`--no-heal-equivalent` 可关闭）；剩余冲突用 `--resolve` / `--accept-remote`（以远端为准）或 `--force-push`（以本地为准）解决；`--no-interactive` 禁用交互式解决器。配置源档案（llm_provider/mcp_server/ssh_host/ssh_keypair）冲突时报告额外给出本地/远端 alias+revision 对照，提醒双端人工修改需核对；SSH 档案冲突只渲染元数据，不解码展示内容（防私钥泄露）；backup 冲突对齐 text（可解密对比，合并上限 512KB）。**含 `backup`/`backup_meta`/`skill`/`skill_index` 的 client 必须等 senv-server 镜像先升级**（白名单在 server 二进制里；发布顺序见 `docs/senv-server.md`，优先 iship 构建），否则整批 push 会被旧 server 拒绝。
- 历史与恢复：`senv history [kind:group:key]`（如 `senv history env:prod:API_KEY`）查看 server 保留的密文历史，每行显示**变更时间 + 服务端认定的操作者（client）**；默认遮蔽敏感值，仅单条目查询可加 `--reveal` 展开明文（`ssh_keypair` 永不输出私钥）；`--restore <revision>` 恢复（会产生新 revision）。`senv history --metadata` 查看 vault metadata 的历史（覆盖写前像），`--restore <序号>` 恢复（1=最近一版；先备份本地并带乐观锁推送）。仅 server 模式支持；git 模式用 `git log`。历史裁剪位置由 serve `--history-prune-mode push|admin` 决定（默认 push；admin 模式由 cron 跑 `senv-server admin history-prune --retain N`）。
- 迁移：`senv migrate to-server` / `from-server` 在本地 git vault 与 server vault 间迁移；`senv migrate to-v2 [--require-v2|--no-require-v2|--force]` 将历史 v1 密文与明文索引升级到带 AAD 绑定和 `key_epoch` 的 v2 信封格式，可选开启 `vault.require_v2` 严格防降级（拒绝 v1 密文与明文 `config_index`/`skill_index`）。新初始化的 vault 默认启用 v2（`key_epoch=1`）并加密存储 `config_index.json` 与 `skill_index.json`。
- senv-server 管理面（独立二进制，不经 cobra、不在 `senv --help`；`--dsn` 缺省取环境变量 `SENV_SERVER_DSN`，任何能连到 PG 的主机都可执行）：
  - `admin create-user <name>`：建用户并签发一次性明文 token（只打印一次，库存 SHA-256）。
  - `admin create-registration <user> [--expires 30m]`：签发一次性注册码（默认 30 分钟）。
  - `admin revoke-token <token>`：按明文吊销单个 token（不可逆，不影响同用户其他 token）。
  - `admin list-clients [--user <name>]`：列出已注册设备（缺省全部用户）。
  - `admin block-client` / `unblock-client --client <名> [--user <user>]`：屏蔽/解封设备——屏蔽是其名下 token 立即失效的**可逆**状态，数据归属 user 不受影响；区别于按凭证的不可逆吊销。
  - `admin logs [--user u] [--client c] [--ip addr] [--since d] [--until d] [--outcome OK|AUTH-FAILED|BLOCKED|RATE-LIMITED|REJECTED|ERROR|ADMIN] [--limit n]`：查访问日志（含推送规模 `n_entries`/`n_deleted`；outcome 含 `ADMIN`——admin 子命令操作审计：create-user / revoke-token / create-registration / block-client / unblock-client 成功后各写一条，reason 记操作类型与目标）；`admin logs-prune --before <YYYY-MM-DD>` 清理旧日志（需高权限角色，见 `senv-server/sql/roles.sql` 双角色模板：serve 角色对 access_log 仅 INSERT+SELECT，不可 UPDATE/DELETE，自动清理 `--logs-retain-days` 应设 0 改由 cron 跑 logs-prune）。
  - `serve` / `migrate`：启动服务（启动前校验 schema 版本）与应用迁移；flags 与构建发布流程见 `docs/senv-server.md`。
  - `serve` 告警 flags：`--alert-webhook URL`（默认取 `SENV_SERVER_ALERT_WEBHOOK`，空则告警关闭、零开销）——连续 `AUTH-FAILED` 超 `--alert-auth-fail-threshold`（默认 10）、client 被屏蔽、新 client 注册成功、client 换 IP 首次访问、**单次推送删除 ≥ `--alert-mass-delete-threshold`（默认 50，0 关闭）** 时向 webhook POST JSON（只含元数据，异步 goroutine 投递 + 去抖 `--alert-debounce` 默认 5m，失败丢弃记日志）。另有 `--max-tombstones-per-push N`（默认 0 不限制，生产建议 200）：单批删除数超过 N 时整批拒绝。
  - `serve` `--alert-body-template`（env `SENV_SERVER_ALERT_BODY_TEMPLATE`）：把告警 body 渲染成 provider 专有格式（飞书机器人需 `{"msg_type":"text","content":{"text":"…"}}` 且文本含群关键词）。变量 `{{.alert}}` `{{.time}}` `{{.ip}}` `{{.user_id}}` `{{.client_id}}` `{{.user}}` `{{.client}}` `{{.reason}}` `{{.count}}`；不配置则投默认扁平 JSON。注意 **HTTP 200 ≠ 送达**：飞书一类网关拒收时返回 200 + `{"code":19024,…}`，server 会读响应 envelope 里的 `code`/`errcode`/`error_code` 判失败并重试，最终丢弃的日志带状态码与响应体片段。

## 台账（`senv ledger`）

台账是「实体 + 只追加操作记录」的配置源，随 vault 同步（server / git 两种通道都支持）。

- **结构**：实体头（kind `ledger`）保存 `description`、`tags`、有序字段、`links` 与最近 2 条状态；操作记录（kind `ledger_log`）不可变，一条记录一个同步条目，因此**多台设备/多个 agent 并发追加不会冲突**。组说明用 kind `ledger_meta`。
- **键**：实体键 `<type>.<id>`（type 为小写 kebab-case 的开放枚举：device / infra / service / agent / container…，id 用别名、禁 `@`）；记录键 `<实体键>@<UTC 时间戳>-<4hex>`，按前缀枚举实体记录、按字典序即时间序。
- **命令**：`senv ledger create [<组>:]<type>.<id> [--description …] [--tag …] [--field k=v] [--link rel=ref] [--force]`（默认防覆盖）、`list [--group … | --all] [--type] [--json]`、`get [--json]`、`log [--grep …] [--since YYYY-MM-DD] [--by …] [--json]`（展示记录键）、`timeline [--group …] [--type] [--by …] [--json]`、`append <组:实体键> --summary … [--body|--body-file] [--kind op|note|correction] [--agent] [--at YYYY-MM-DD] [--supersedes <key>]`、`edit [--description …] [--field 名称=值] [--tags … | --add-tag/--remove-tag] [--add-link/--remove-link]`、`set-status --text … [--level]`、`delete-record`、`delete <组:实体键> [--with-records] [--yes]`（有记录时默认拒绝）。
- **回滚语义**：记录没有更新命令——写错就追加 `--kind correction`；删除是显式动作，最后版本留在条目历史（`senv history ledger_log:…`）。实体头修改走既有冲突检测。
- **MCP 面**：`senv_ledger_list` / `senv_ledger_get`（含 `links` 与记录 `key`） / `senv_ledger_append` / `senv_ledger_update`（支持 `description`/`tags`/`fields`/`links`/`status` 组合局部更新；**刻意无删除**，失控 agent 的最大破坏半径只是多写几条可更正记录）。`senv_search --kind ledger` 只命中实体头（type/id/description/tags），不含记录正文。
- **TUI Ledger Tab**：左栏分组侧栏（All + 各组，按 `space` 可展开/折叠该组下的 `type` 子树），右栏实体列表；`enter` 详情（字段/关联/状态/时间线），`a` 追加记录（summary + 可选 body 走 $EDITOR），`e` 改单字段（空值删字段），`E` 编辑实体头摘要与标签，`s` 写最近状态，`/` 过滤。写入与 CLI 同语义并记 `op_ledger` 审计。
- **限制**：台账内不放密钥值（只写指纹/引用）；`import`/`export` 属迁移变更（`senv ledger import/export`），当前未提供。

## 路径树（`senv tree`）

加密多级文件树，承接 `deploy/`、`wireguard/` 这类带目录层级的编排与模板（ADR-0036）。**一文件一条加密记录**，不建共享索引，多机并发改不同文件互不冲突；单文件历史走 `senv history tree:<组>:<相对路径>`。

- **寻址**：`<group>:<相对路径>`（如 `deploy:tcbj/caddy/Caddyfile`）。组必须先 `senv tree group add <name> --description …`；路径为 POSIX 相对路径，禁 `.`/`..`/空段/`\`/`:`，深度 ≤ 16、长度 ≤ 512；同组内文件与目录前缀不能同名冲突。
- **命令**：`ls <组[:前缀]> [--json]`、`get <组:路径> [-o 文件]`、`set <组:路径> --file f|stdin [--exec] [--description]`、`edit <组:路径>`（仅 TTY，$EDITOR）、`rm --yes`、`diff <组[:前缀]> <本地目录>`、`pull <组[:前缀]> <目录> [--dry-run] [--yes] [--delete]`、`push <本地目录> <组[:前缀]> [--dry-run] [--yes] [--delete] [--include-ignored]`、`group list|add|delete`。
- **安全默认**：`push` 默认忽略 `.git/`、`.env`/`.env.*`（`.env.example` 除外）、`*.dump`、`*.sql.gz`、`*.key`、`*.pem`、`*.p12`、`*.bak*`；单文件明文 ≤ 384 KiB；保留 0600/0644/0755（只关心可执行位）；pull 拒绝覆盖符号链接。不做 `{{env:…}}` 解引用，模板原文入库。
- **MCP 面**：`senv_tree_ls`、`senv_tree_get`（仅文本）、`senv_tree_set`（单文件写，拒绝 `.env`/`*.key`/`*.pem` 路径）。**刻意不提供 rm / pull / push**，目录级落盘与批量删除走 CLI。
- **TUI Tree Tab**：紧随 Ledger Tab 之后；左栏可折叠分组/目录树（`space` 展开/折叠子目录），右栏文件列表（`enter` 预览内容、`e` 经 `$EDITOR` 编辑写回并记 `op_tree` 审计、`S` 全局搜索可直达）。
- **发布顺序**：新 kind `tree`/`tree_meta`，**先升级 senv-server，再升级全部客户端，最后才能 push**（旧客户端拉到未知 kind 整批拒绝同步）。

## 常用命令速查

```bash
senv session status                      # 有活跃会话才能非交互读写；状态/原因/下一步
senv session refresh [-t 8h]             # 免密延长当前 vault 会话（从不弹密码）
senv session clear [--all]               # 默认只清当前 vault；--all 清所有槽位
senv env get prod:API_KEY                # 取值（默认 raw；加 -d 解析引用）
senv env set prod:API_KEY "sk-xxx"       # 写入（等价 -g prod API_KEY ...）
senv env list [prod]                     # 输出 key=value（截断）；只要键名时改走 | grep -oE '^[A-Z0-9_]+'，勿复述进日志
senv text set --file notes.md docs:README
senv text get -d docs:README
senv text import docs:README --file ./README.md   # 文件加密入库（upsert，源文件不动）
senv text export secrets:KEY --path ./key.pem     # 0600 明文原子落盘（只打印路径）
senv backup set --file dump.txt notes:DUMP        # 独立 backup kind；无 -d
senv backup get notes:DUMP
senv backup import notes:DUMP --file ./dump.txt
senv backup export notes:DUMP --path ./dump.txt   # 0600，成功只打印路径
senv backup list notes                            # 不含正文
senv backup group add secrets --description "..."
senv config list && senv config export <name> [--path <target>]
senv config create <name> --source <file> --target <path>
senv config install [--all|--group g] --dry-run   # 确认计划后加 --yes 执行
senv env group list | add | activate | deactivate
senv git sync                            # commit + pull --rebase + push 数据目录
senv push -m "msg"                       # 等价 git add+commit+push；--only 只 push
senv sync                                # 按 settings 走 git 或 server provider
senv doctor                              # metadata、信封版本（key_epoch/require_v2）与数据/索引文件密钥一致性诊断
senv migrate to-v2 [--require-v2]        # 升级历史 v1 vault 到 v2 AAD 信封并加密索引，可选开启防降级
senv audit --since 2026-09-01            # 本机审计日志（只记元数据不记值）
senv keypair list                        # 只看 SSH keypair 元数据/指纹
senv host list                           # 只看 SSH host 连接元数据
senv ai status                           # 查看 coding agent 的 provider/默认模型（N 个模型）；已解锁时附漂移提示
senv ai provider edit <alias> [flags]    # 就地编辑档案（别名不可改；--api-shape 声明/清除形态；--shape-url <shape>=<url> 配形态地址）
senv ai provider rename <old> <new>      # 改名（联动自有凭据与指针；需重跑 switch）
senv mcp add github --command npx --arg -y --arg @modelcontextprotocol/server-github
senv mcp add web --transport http --url "https://api.example.com/mcp?key={{env:secrets:K}}" --header "Authorization: Bearer {{env:secrets:T}}"
senv mcp import ~/.claude.json --dry-run  # 批量导入既有配置（JSON mcpServers / Codex TOML）
senv mcp list && senv mcp get github     # list 不含值；get 展示完整字段
senv mcp export --all --dry-run          # 先看计划与明文落盘点（remote 不被支持的目标标 error）
senv mcp export --agent codex,cursor     # 确认后写入 agent 全局配置
senv mcp export --agent dsh --dry-run    # DSH：先看计划（写 ~/.dsh/cordis.patch.yml 受管块）
senv mcp unexport --agent codex          # 撤回（被本地改过的需逐条确认）
senv skill add my-skill --source ./my-skill --version 1.0.0 --note "init" --description "..."   # 私有 skill 加密入库（SKILL.md name == id）
senv skill add vanta --upstream https://vanta.lan/skill.md --group svc --extra-file vanta-extra.md  # 直接从上游拉取入库并绑定
senv skill upstream add foo hub skillhub://hub.corp.internal/ns/foo --mount . --auth '{{env:work:SKILLHUB_TOKEN}}' --pull  # 绑定私有 SkillHub 上游并拉取
senv skill edit transit --upstream ~/code/repos/github/solo-kingdom/transit/.agents/skills/transit  # 给已有 skill 绑定上游目录
senv skill check-upstream [--json] [--exit-code]       # 检查全部已绑上游的 skill 是否有版本漂移
senv skill pull --all --dry-run                        # 预览拉取计划；确认后加 --yes 写入新版本快照
senv skill list && senv skill show my-skill@1.0.0   # 不含内容
senv skill version list my-skill && senv skill version use my-skill 1.0.0   # 版本列表与切换
senv skill apply --all --dry-run                    # 先看计划；同意后加 --yes 写全局双根
senv skill apply my-skill@1.0.0 --yes               # 按指定版本快照安装
senv skill apply a b --scope project --target agents --yes  # 多选 + 当前项目 + 只写 .agents
senv skill unapply --all --yes                         # 撤回全局双根托管目录
```

完整清单以 `senv --help` 与 `senv mcp list-tools` 为准；本文档滞后时以命令输出为准并回写修正。
