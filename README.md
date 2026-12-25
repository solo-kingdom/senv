# Senv

[English](README_EN.md) | 简体中文

🔐 **Senv** 是一个安全的私密配置和环境变量加密存储管理工具。

## 功能特性

- ✅ **环境变量管理** - 按分组管理环境变量，支持 get/set/list/export
- ✅ **文本块管理** - 加密存储长文本（密钥、证书、模板等），支持编辑器编辑
- ✅ **交叉引用** - env ↔ text 支持 `{{env:group:key}}` / `{{text:group:key}}` 引用
- ✅ **配置文件管理** - 加密存储配置文件，支持 create/edit/export
- ✅ **加密存储** - 使用 AES-256-GCM + PBKDF2 加密
- ✅ **分组管理** - 通过激活分组控制哪些环境变量生效
- ✅ **Shell 集成** - 推荐 `session start` + `eval "$(senv env export --if-session)"`
- ✅ **编辑器集成** - 使用系统默认编辑器编辑配置文件和文本块
- ✅ **TUI 模式** - 全屏终端界面（`senv tui`），统一浏览/搜索/编辑 env/text/config/SSH/LLM/Skill/MCP Server 档案，敏感值默认遮蔽防肩窥；内置主题可切换（Tokyo Night / Gruvbox 明暗）
- ✅ **SSH 资产管理** - 加密管理既有 host 档案与 private key，支持 OpenSSH config 导出、keypair 落盘、本机默认密钥对、TUI 内 host/keypair 增删改与关联（keypair rename 自动联动 host），以及 MCP 只读查询
- ✅ **LLM 模型目录** - `senv ai refresh` 拉取 models.dev provider/model 目录并本地缓存，离线可查（`senv ai catalog status`）
- ✅ **LLM Provider 管理** - `senv ai provider add/edit/rename/list/show/remove` 加密保存 AI 服务档案，支持 `--api-shape`（openai-chat / openai-responses / anthropic）声明接口形态，凭据存 vault、模型集自动从 models.dev 目录装配，并在增改模型时校验 context window
- ✅ **Agent Skill 统一分发** - `senv skill add/list/show/remove/version/upstream/check-upstream/pull/apply/unapply` 把公开与私有 skill 统一加密入库、多版本管理并追踪上游（本地 / GitHub 仓库与子目录 / HTTP(S) / 私有 SkillHub，批量共享缓存）；`apply`/`unapply` 支持全局/`--scope project`、`--default`/`--group`/`--all`、`--target agents|claude` 与 `--adopt` 安全备份接管；TUI Skill Tab（在 Providers 后）统一管理分组、上游与落盘

## 安装

### 一键安装（推荐）

使用安装脚本自动下载并安装对应平台的预编译二进制（支持 macOS / Linux，amd64 / arm64）：

```bash
curl -fsSL https://raw.githubusercontent.com/solo-kingdom/senv/main/scripts/install.sh | bash
```

脚本默认安装到 `~/.local/bin`，可通过环境变量自定义：

```bash
# 指定安装目录
curl -fsSL https://raw.githubusercontent.com/solo-kingdom/senv/main/scripts/install.sh | INSTALL_DIR=/usr/local/bin bash

# 安装指定版本
curl -fsSL https://raw.githubusercontent.com/solo-kingdom/senv/main/scripts/install.sh | VERSION=v0.1.0 bash
```

> 安装脚本会自动校验 SHA256 校验和，确保下载内容完整可信。

### 从源码编译

```bash
git clone https://github.com/solo-kingdom/senv.git
cd senv
make build
sudo mv senv /usr/local/bin/
```

安装完成后，可通过以下命令查看版本：

```bash
senv version
```

## 快速开始

### 1. 初始化项目

```bash
# 使用默认路径
# 配置文件: ~/.config/senv
# 数据文件: ~/.config/senv/data
senv init

# 或指定自定义数据路径
senv init --path /path/to/data
```

程序会提示你输入加密密码，该密码用于加密所有数据。新建 vault 使用 PBKDF2-SHA256 600,000 次迭代；旧 metadata 缺失或记录 `kdf_iterations: 0` 时继续按 100,000 次兼容读取。

### 2. 管理环境变量

```bash
# 设置环境变量到默认分组
senv env set DATABASE_URL "postgresql://localhost/mydb"
senv env set API_KEY "sk-1234567890"

# 创建并设置变量到指定分组
senv env set --group prod DATABASE_URL "postgresql://prod-server/db"
senv env set --group staging DATABASE_URL "postgresql://staging-server/db"

# 获取环境变量
senv env get DATABASE_URL              # 从 default 分组获取
senv env get --group prod DATABASE_URL # 从 prod 分组获取
senv env get prod:DATABASE_URL         # group:key 地址，等价于上一行

# 快捷写入（group:key 地址）
senv prod:API_KEY "sk-xxx"             # 等价于 senv env set -g prod API_KEY "sk-xxx"
senv env prod:API_KEY "sk-xxx"         # env 子命令快捷方式

# 列出所有环境变量
senv env list              # 列出所有分组
senv env list --group prod # 只列出 prod 分组

# 删除环境变量
senv env delete API_KEY
```

### 3. 管理分组

```bash
# 列出所有分组
senv env group list

# 创建新分组
senv env group add production

# 激活分组（使其变量在 export 时生效）
senv env group activate production

# 停用分组
senv env group deactivate production
```

### 4. 导出环境变量到 Shell

先显式启动 session，再在 shell 中注入：

```bash
# 登录后启动一次（直到系统重启，或按需指定超时）
senv session start -t restart

# 导出所有激活分组的环境变量
eval "$(senv env export --if-session)"

# 添加到 shell 配置文件（例如 ~/.bashrc 或 ~/.zshrc）
# 无 session 时 --if-session 静默跳过，不会弹密码
echo 'eval "$(senv env export --if-session)"' >> ~/.zshrc
```

无 session 时，`eval $(senv env export)`（stdout 被捕获）**不会**再提示密码，而是提示先执行 `senv session start`。交互式终端上直接运行 `senv env export` 仍可临时输入一次密码（不落盘，除非显式开启 `session.auto_start`）。

会话按 vault 分槽：每个 data path 一份缓存，切换项目不再覆盖上一个 vault 的会话。`duration` 会话在业务命令复用 key 时滑动续期，但不超过 `session.max_lifetime`（默认 24h）；已有有效会话时可直接 `senv session start`（保留原 timeout）或 `senv session refresh` 免密延长，二者都不会弹密码。`senv session status` 会区分 `Active` / `Expired` / `Invalidated` / `Unverifiable`，并给出原因与下一步；不可判定的缓存默认保留、不静默删除。清除默认只影响当前 vault，`senv session clear --all` 才清所有槽位与旧单槽残留。

Session cache 按 Unix 文件系统选型：能证明 tmpfs/ramfs 则写入安全存储；否则 Linux `session start` fail closed，stock Darwin 默认写入磁盘逃生舱并在写入时警告一次，后续命令读取/续期静默（远程 SSH 无需点击）。Linux/CI 无 tmpfs 时显式 `senv session start --insecure-cache`（密钥以 0600 明文落盘）。旧版写入登录钥匙串的条目不再读取或删除，需重新 `session start`。memory-backed 存储本身不跨重启，而磁盘逃生舱上的 `duration` 会话到期只由 `expires_at` 决定。

**注意**：`default` 分组默认激活，无需手动激活。

### 5. 管理文本块

```bash
# 设置文本（直接传值）
senv text -g secrets set SSH_KEY "ssh-rsa AAAA..."

# 设置文本（从文件导入）
senv text -g keys set TLS_CERT --file /path/to/cert.pem

# 设置文本（从 stdin 管道读取）
cat ~/.ssh/id_rsa | senv text -g keys set SSH_PRIVATE_KEY

# 设置文本（打开编辑器，适合长文本编辑）
senv text -g templates set CLAUDE_MD
# 打开 $VISUAL/$EDITOR/nano/vim，已有内容会预填

# 获取文本
senv text -g secrets get SSH_KEY
senv text get secrets:SSH_KEY          # group:key 地址，等价于上一行

# 快捷写入（group:key 地址）
senv secrets:SSH_KEY "ssh-rsa AAAA..." # 等价于 senv text set -g secrets SSH_KEY "..."
senv text secrets:SSH_KEY "ssh-rsa..." # text 子命令快捷方式

# 获取文本并写入文件（新文件默认 0600）
senv text -g keys get TLS_CERT -o /tmp/cert.pem

# 仅对确需共享的非秘密内容显式放宽；不会成为后续默认值
senv text get public:CERT -o /tmp/cert.pem --mode 0644

# 获取文本并复制到剪贴板
senv text -g secrets get SSH_KEY --copy

# 列出文本块（显示 key 名、大小、更新时间）
senv text -g secrets list

# 删除文本块
senv text -g secrets delete SSH_KEY

# 管理文本分组
senv text group list
senv text group add templates
senv text group delete templates  # 需确认
```

### 6. 交叉引用

env 和 text 之间支持通过 `{{type:group:key}}` 语法互相引用：

```bash
# 在 env 中引用 text
senv env -g prod set DB_URL "postgres://user:{{text:secrets:DB_PASS}}@host/db"

# 在 text 中引用 env
senv text -g configs set APP_YAML "database:\n  url: {{env:prod:DATABASE_URL}}"

# 引用语法
# {{env:key}}           → 当前分组优先，default 兜底
# {{env:group:key}}     → 指定 env 分组
# {{text:key}}          → 当前分组优先，default 兜底
# {{text:group:key}}    → 指定 text 分组
# \{{env:key}}          → 转义，输出字面 {{env:key}}

# 获取时解引用
senv env get DB_URL                # 原样输出（含 {{...}}）
senv env get DB_URL -d             # 解引用后输出
senv env get DB_URL -d --loose     # 宽松模式（未解析的保留原样）

# env export 自动解引用（需先 session start；shell rc 用 --if-session）
eval "$(senv env export --if-session)"

# text get 也支持解引用
senv text -g configs get APP_YAML -d
```

### 7. 管理配置文件

```bash
# 创建配置文件（从现有文件导入）
senv config create database --path ~/.config/myapp/database.json

# 编辑配置文件（会自动解密、编辑、重新加密）
senv config edit database

# 导出配置文件到目标路径
senv config export database

# 或导出到自定义路径
senv config export database --path /tmp/database.json

# 新文件默认 0600；仅在确需共享时显式放宽
senv config export public-config --path /tmp/config.json --mode 0644

# 列出所有配置文件
senv config list

# 查看配置文件信息
senv config get database

# 删除配置文件
senv config delete database
```

### 8. 管理 SSH host 与 keypair

SSH 私钥和连接档案可进入 vault 加密存储。`keypair` 只导入既有私钥，不生成新密钥；`host` 通过结构化字段管理连接，并可生成 OpenSSH config 片段。

```bash
# 导入既有私钥；passphrase 加密私钥也能导入，但 senv 不派生公钥
senv keypair import web-key --file ~/.ssh/id_ed25519
senv keypair list

# 引用已有 keypair；一步导入可用 --key-file ~/.ssh/id_ed25519 --keypair-name web-key
senv host add web --hostname 10.0.0.1 --user deploy --port 2222 \
  --keypair web-key

# extra OpenSSH 选项按 key=value 原样直传
senv host add db --hostname 10.0.0.2 --user deploy \
  --proxy-jump web --attr ForwardAgent=yes --attr ServerAliveInterval=30

# 查看、编辑、删除
senv host list
senv host get web
senv host edit web        # 使用 $VISUAL/$EDITOR 编辑结构化字段与 extra
senv keypair delete web-key
senv host delete web

# 重命名 keypair：同一次 mutation 内原子改写所有引用它的 host identityKey
senv keypair rename web-key prod-key

# 一键导出（应用模式）：按组维护 ~/.ssh/senv/ 整树并注册 Include，
# 私钥自动落盘缺失项——导出后 ssh 直接可用，无需手工接线
senv host export
senv host export --group prod     # 只重建 prod 组片段
senv host export --output -       # 纯渲染片段到 stdout（无副作用）
senv host unexport                # 撤回：摘注册行 + 删组片段（含 _default.conf；不碰 vault 与私钥）
senv keypair prune                # 清理未被引用的落盘私钥（先列后删；跳过当前默认钥）

# 单独落盘某把私钥：与 host export 同一路径 ~/.ssh/senv/keys/<分组>/<名>（含 .pub）
senv keypair export web-key
# 本机默认：Host * 兜底（只写 groups/_default.conf，不同步）
senv keypair set-default web-key
senv keypair clear-default
```

导出后 `~/.ssh/` 的分组布局（`groups/` 为组片段，`keys/` 为落盘私钥与伴生 `.pub`，未分组入 `_ungrouped`）：

```text
~/.ssh/config                    ← 顶部一行 Include ~/.ssh/senv/groups/*.conf（senv 幂等注册）
~/.ssh/senv/
├── groups/
│   ├── _default.conf            ← 本机默认密钥对（Host *），host apply 不改写
│   ├── _ungrouped.conf
│   └── prod.conf
└── keys/
    ├── _ungrouped/
    │   ├── old-key
    │   └── old-key.pub
    └── prod/
        ├── web-key
        └── web-key.pub
```

安全提示：

- `keypair export`（`materialize` 别名）后私钥会**常驻磁盘**：目录是 `0700`，私钥 `0600`、公钥 `.pub` 为 `0644`；删除 vault 内 keypair 不会自动删除已落盘文件，用 `senv keypair prune` 清理未引用文件（当前本机默认钥除外）。
- `senv keypair set-default` 只改本机 `groups/_default.conf`，**不同步**；`host unexport` 会一并删掉该片段。
- `--attr` / host `extra` 是有意的 OpenSSH 直传能力，会原样写入导出片段。不要把不可信文本放进值；注意 `LocalCommand` 等关键字的副作用。
- `senv host export` 会写 `~/.ssh/config`（只增删 senv 自己的 Include 行，写入前留 `~/.ssh/config.senv-bak`）并落盘缺失私钥；`--output` 纯渲染模式无副作用。
- host 与 keypair 的 `--group` 参与导出组织（组片段归属与私钥目录）；组名禁止含 `/`。
- 被引用 keypair 默认拒绝删除；`--force` 会清空 host 的 `identityKey` 后删除 vault 记录。
- `senv keypair rename <old> <new>` 会在同一个 vault mutation 内改写引用它的 host `identityKey`；目标名已存在时拒绝且不做任何写入。

### 9. TUI 模式（全屏界面）

通过 `senv tui` 启动全屏终端界面：在同一个界面内浏览、搜索与编辑 env/text/config，完整增删改 SSH host 与 keypair（host 增删改与导出 OpenSSH 片段；keypair 导入、重命名、分组、删除、export 落盘、设本机默认），浏览 LLM provider 档案并切换各 coding agent 的指向，管理私有 Agent Skill（vault 增删与 apply/unapply），以及管理 MCP Server 档案并对各 agent 全局配置导出/撤回。

```bash
senv tui   # 启动 TUI（优先复用 session；无 session 时临时要密码）
```

启动时需要项目已初始化。有有效 session 则免密进入；否则提示密码（仅本次有效，不写入 session）。TUI 是纯交互层，所有持久化仍走现有加密存储。

启动不等待网络：界面先用本地工作副本（本地缓存的数据）立即渲染，server 拉取在后台完成；若应用了远端变更，底部提示「已从 server 更新 N 条」并自动更新各标签数据。`--refresh` 让这次后台拉取绕过节流窗口强制执行；断网时本地数据照常可浏览编辑，同步失败在底部错误栏提示。

#### 快捷键

底栏展示当前场景的操作快捷键（随焦点栏 / 表单 / 确认 / 向导 / 过滤切换；Search 与 `?` overlay 打开时改用 overlay 键位）。导航与次要动词不进底栏，完整列表见 `?`。

| 按键 | 作用 |
| --- | --- |
| `Tab` / `Shift+Tab` | 循环切换标签 |
| `0` | 回到 `Home` 欢迎页（展示环境摘要、工作区入口与常用快捷键；启动默认停在此页） |
| `1`–`9` | 按注册顺序直达对应工作区（越界数字忽略）；全部 14 个功能标签均常驻顶栏（宽屏单行、常规宽度均衡双行展示），不再隐藏低频标签 |
| `ctrl+p` / `ctrl+k` | 打开 Tab 切换器浮层（列出 Home 与全部标签，支持按名称/描述实时过滤并按 `enter` 跳转） |
| `,` | 直达 Settings 标签 |
| `↑` `↓` / `j` `k` | 列表导航 |
| `←` `→` / `h` `l` | 切换左右栏焦点（Env / Text / Providers / Skill / Config / SSH / KeyPair / MCP / Ledger Tab） |
| `enter` | 打开详情弹层（Config / SSH / Providers / Skill / MCP / Ledger / History，长内容可滚动）／解开当前 env 明文 |
| `v` | Env：单条切换当前值明文/遮蔽（光标移开自动重新遮蔽）；KeyPair：按需预览私钥 |
| `e` | 编辑（env=内联输入框，text/config=vim，SSH=host 结构化表单，KeyPair=keypair 分组，LLM=provider 表单，MCP=档案表单） |
| `n` | 新建条目（SSH 主机栏=新建 host，KeyPair 栏=导入 keypair；LLM=新建 provider；Skill=从源目录入库；MCP=新建档案） |
| `d` | 删除（需确认）；焦点在分组栏时删除整个分组（Env / Text）；KeyPair Tab 中被引用 keypair 默认拒绝并列出引用者，按 `F` 才强制删除并清引用 |
| `r` | 重命名：分组栏改名分组，条目栏改名 key/name（Env / Text / Config / KeyPair，default 分组不可改名；keypair 重命名同一次 mutation 内联动 host `identityKey`） |
| `m` | 编辑元信息（Config Tab：分组与描述，走 `config.Manager.SetMeta`） |
| `x` | SSH Tab：导出 OpenSSH 片段（主机栏=选中 host，焦点在分组栏=全部），先预览（超高可 ↑↓/PgUp/PgDn 滚动），`w` 后再填目标文件写入；导出表单拒绝 `~/.ssh/senv` 内部路径（该树由应用导出自持，提示改用 `A`）；MCP Tab：导出当前档案——焦点在右栏时作用于当前 agent、`X`=全部 agent，焦点在左栏时先弹 agent 多选（进入时勾选该档案已导出到的 agent，`a` 全选等价于原 `X`）；先出计划页 |
| `A` | SSH Tab：应用导出（等价 `senv host export`）——主机栏重建游标 host 所在组，分组栏重建选中组（All=全量重建并清理幽灵片段）；确认框列组片段/待落盘私钥/Include 注册/warning 计数，`y` 执行、`esc`/`n` 取消，结果 toast 摘要。KeyPair Tab：落盘当前密钥（等价 `senv keypair export`，确认后写到 `~/.ssh/senv/keys/<分组>/<名>` 0600 与 `<名>.pub` 0644） |
| `u` / `U` | MCP Tab：撤回当前档案从当前/全部 agent（计划页确认；被改过的条目逐条 `y/n`） |
| `t` | 激活/停用 env 分组（仅 Env Tab，default 不可停用） |
| `+` | 新建分组（Env / Text Tab） |
| `i` | 从文件导入（Text=文本块，写 `group`/`key`/源文件路径；KeyPair Tab=导入 keypair 名称 + 私钥路径 + 分组） |
| `i` / `u` | 安装/卸载 config（`I`/`U` 为批量，需在计划页确认） |
| `D` | Env Tab：切换解引用视图；KeyPair Tab：把当前密钥设为/取消本机默认（`Host *`） |
| `y` | 复制值到剪贴板 |
| `x` | 导出 text 到文件 |
| `/` | 当前 Tab 内过滤（匹配 key/name，忽略大小写；Audit Tab 匹配事件类型/目标/详情） |
| `f` | Audit Tab：循环预设过滤（全部 / 操作 / 会话） |
| `s` | LLM Tab：以左栏选中的 provider 执行切换——焦点在左栏时先弹 agent 多选（`space` 勾选、`a` 全选，进入时勾选已指向该 provider 的 agent；空集不可提交），焦点在右栏时直接作用于右栏光标 agent；随后多选 Agent 模型集（进入时默认全选）→ 选定默认模型 → 确认；选中多个 agent 时逐个写回（单个失败不中止其余）；codex 凭据走环境变量，不写入配置。写回命中 codex 且本机 `codex app-server` daemon 在跑时，完成后弹确认框询问是否重启它（`y`/`enter` 重启、`esc`/`n` 跳过），探测不到 daemon 则不打扰 |
| `M` | LLM Tab：对右栏已指向某 provider 的 agent 仅更换默认模型（不弹 agent 多选），候选限定在该 agent 已写入的 Agent 模型集内（provider 与模型集不变）；未指向时提示先按 `s` |
| `ctrl+r` | 刷新当前 Tab（条目栏 `r` = 重命名） |
| `S` | 全局跨类型搜索 overlay：覆盖 Env/Text/Config/SSH/LLM/Skill/MCP/Ledger，只匹配标识（key/name、host alias/hostname、provider alias、MCP alias/command、台账实体头 id/description/tags），绝不匹配值 |
| `?` | 键位总览 overlay（全局键 + 当前 Tab 键位） |
| `esc` | 关闭 overlay / 取消操作 |
| `q` | 退出 TUI（仍有待推送时会先提示一次，再按一次才退出） |

SSH Tab 管 host（分组侧栏 → host 列表两栏）：`n/e/d` 编辑 host（alias、hostname、user、port、proxyJump／identityKey 用选择器关联、group、tags，`extra` 走 `$EDITOR`），`x` 导出 OpenSSH 片段，`A` 应用导出（与 CLI `senv host export` 同一编排，位置自动推断不再手填 target；host 栏=重建游标 host 所在组整组片段，分组栏=重建选中组、All=全量重建并清理幽灵组片段）。`A` 弹出确认框，列出将重建的组片段数、待落盘私钥数、Include 注册状态与 warning 计数，`enter`/`y` 执行、`esc`/`n` 取消（无副作用），执行后 toast 给出摘要（重建/落盘/跳过/注册/warning 计数）；批量导出目录与单条导出目标文件指向 `~/.ssh/senv/` 内部时被表单内联拒绝（该树由应用导出全权维护，外来文件会被幽灵清理），提示改用 `A` 或另选用户自有路径。host 列表内联显示所用 keypair 名称与指纹摘要（`key:name(fp)`）；编辑 host 时引用的 keypair/proxyJump 不存在会在表单内联报错且不写入。

KeyPair Tab（独立 Tab，紧随 SSH Tab）管密钥对（分组侧栏 → keypair 列表两栏，组语义与 host 一致：All 置顶 → 字母序 → 「未分组」置底）：`i` 导入（名称 + 私钥路径 + 分组）、`r` 重命名（同一次 mutation 内联动 host `identityKey`）、`e` 编辑分组、`d` 删除（被引用默认拒绝并列出引用者，`F` 强制删除并清引用）、`A` 落盘（确认后写到 `~/.ssh/senv/keys/<分组>/<名>` 0600 与 `<名>.pub` 0644）、`D` 设/取消本机默认（`Host *`，写 `groups/_default.conf`）、`enter` 详情（公钥无缩进，展示 OpenSSH comment/邮箱）、`v` 按需预览私钥（详情弹层，关闭即丢弃）；行内展示指纹摘要、被引用计数（`被 N 个 Host 引用`）与 `default` 标记，零引用灰显「未被引用」。列表永不渲染私钥；导出片段沿用既有规则：悬空 `proxyJump` 报错。

LLM Tab（标签显示为 Providers）同样是可编辑两栏：左栏 provider（`n` 新建、`e` 编辑、`r` 重命名、`d` 删除、`enter` 详情），右栏 agent（`↑↓` 选择、`s` 以选中 provider 切换、`m` 仅换默认模型）。`s` 的模型集步骤用 `space` 逐个勾选/取消、进入时默认全选 Provider 模型集，空集不能提交；随后选定默认模型（默认取档案默认模型）再确认。agent 行与 `senv ai status` 同口径展示 `provider / 默认模型（N 个模型）`，指针里的模型已不在档案中时附 `⚠` 漂移标记（判定只比对指针与档案，不解析 agent 配置文件）。provider 表单覆盖 base_url、`api_shape`、目录来源、模型集、默认模型与凭据来源；凭据默认从既有 env/text 条目中选择，也可选「新建自有凭据」用遮蔽输入写入 `text:llm-keys/<alias>`，明文不进 TUI 状态与渲染文本。枚举/引用字段聚焦时会在下方列出候选值，左右键循环选择。

Skill Tab 是三栏（紧挨 LLM/provider 之后）：左栏分组侧栏（All 置顶，其下各组字母序且 `default` 在前，带条目计数，空分组也显示，计数随 `/` 过滤更新），中栏当前组的 vault skill（带 `@<version>` 标识，All 下列表前缀 `group/id`；`n` 从源目录入库并支持可选 `version`/`note`、`enter` 详情含版本列表、`v` 打开版本弹层切换活跃版/按版本安装/删除旧版、`d` 删 vault 且不自动撤回、`/` 过滤），右栏 agents/claude 应用状态（未应用 / 已应用 / 漂移 / 冲突，附已装与目标版本对比）。`←→/hl` 在三栏间移动。分组登记和安装策略走 CLI `senv skill group`，侧栏只浏览。`s` 切换 global/project scope；`x`/`X` 应用当前/全部目标、`u`/`U` 撤回当前/全部目标，均先出计划页再确认。冲突与软链跳过，与 CLI `skill apply`/`unapply` 同语义。

MCP Tab 是独立两栏：左栏 MCP Server 档案（`n` 新建、`e` 编辑且别名只读、`d` 删除且不自动撤回、`enter` 详情），右栏全部导出目标 agent（与 `senv mcp export` 相同，含 claude-desktop / cursor）及当前档案的未导出 / 已导出 / 漂移状态。`x`/`u` 针对当前档案 × 当前 agent，`X`/`U` 针对当前档案 × 全部 agent；先出计划页（标「明文 env」与路径，不渲染解析值），`y`/`enter` 确认后才写盘，`esc`/`n` 取消。漂移默认 skip，计划页 `F` 才强制覆盖；撤回被改过的条目逐条 `y/n`。列表是摘要，只显示 env 键数（remote 只显示 `scheme://host`）；详情弹层完整显示字段值：url 含 query、header 为 `Name: Value`、env 为 `KEY=value`（模板引用原样）。表单里值只在 `$EDITOR` 编辑时出现。写回命中 codex 且本机 daemon 在跑时，完成导出/撤回后同样弹重启确认框。`senv mcp install` / `serve` / `list-tools`、`--print`、`--scope project` 仍走 CLI。

Ledger Tab 是独立两栏（紧随 MCP 之后）：左栏分组侧栏（All 置顶 + 各组），右栏实体头列表（类型 / 实体键 / 说明）；`enter` 详情弹层展示字段、最近状态与记录时间线，`a` 追加不可变记录（summary + 可选 body 走 `$EDITOR`、kind=op/note/correction、可选日期与 agent），`e` 改单字段（空值删字段），`s` 写最近状态（保留 2 条），`/` 过滤实体。写入与 CLI 同语义并记 `op_ledger` 审计；**TUI 不提供删除记录**（删除是显式 CLI 动作）。server 模式写后照常后台推送。

Settings Tab 恒在末位：用信息卡在 Tokyo Night / Gruvbox Dark / Gruvbox Light 三套内置主题间切换，选中即生效并写入 `settings.json` 的 `tui.theme`；缺失或无法识别时回落到 Tokyo Night。进入设置页时当前生效主题即为选中项。

重命名与分组管理走存储层的原子重命名（一次 `renameat`，不是「新建 + 删除」）：值/内容、权限与时间戳原样保留，重命名冲突在表单内联报错且不写入。多字段编辑（重命名、元信息、分组名）统一走可复用表单：`tab`/`↑↓` 切换字段、`enter` 提交、`esc` 取消（无副作用），校验失败保持表单打开且不丢已填内容；`$EDITOR` 闭环仍用于多行/自由属性字段。

面板内容一律在宽度内截断（超长以 `…` 结尾，长 `base_url`/模型列表/路径不会折行），完整内容按 `enter` 在详情弹层查看。所有 Tab 的操作结果统一走底部提示条：错误 > 警告 > 成功，成功提示超时自动消失。

TUI 内的写操作（env/text/config/SSH/LLM/Skill/MCP/Ledger）会写入本机操作审计（`senv audit` 可见），不含任何值。server 模式且未关闭 `auto_sync` 时，底部常驻显示待推送条数与最近同步时间，启动时在后台拉取远端变更（2 秒预算，`--refresh` 绕过节流窗口），写操作完成后在后台异步推送（2 秒预算）；git 模式不显示该状态，也不发起后台拉取。

#### 安全设计

- **肩窥防护**：env 值在列表中始终遮蔽（`prefix***`），需主动按 `v` 才单条显示明文，光标移开即重新遮蔽。SSH/KeyPair 列表只显示指纹和元数据；KeyPair 按 `v` 才按需预览私钥（详情弹层，关闭即丢弃）。
- **搜索不泄漏**：全局搜索（`S`，含 SSH host alias/hostname、provider alias 与 MCP 档案 alias/command）与 Tab 内过滤（`/`）**只匹配标识字段，绝不匹配值、私钥内容、凭据或 MCP env 值**，避免结果列表批量暴露秘密。
- **vim 闭环复用**：text/config 的编辑复用现有「解密 → 临时文件(600) → 编辑 → 重新加密 → 删除临时文件」流程，无新攻击面。

> 注：TUI 内不提供 `env export`（其服务于 shell 启动注入 `eval $(...)`，TUI 作为子进程无法反向 eval 父 shell）。export 请继续使用命令行。

### 10. MCP 集成（让 AI agent 调用 senv）

senv 内置一个 **stdio MCP server**，把 env/text/backup/config 能力暴露为工具，供本地 AI agent（Claude Code/Desktop、Cursor、Codex、ZCode、Kimi、PI 等）直接调用。

**工作模型**：MCP server 作为 agent 的子进程启动，其 stdin/stdout 承载 JSON-RPC，**无法弹出密码框**。因此 server 启动时复用 senv 的 session 鉴权——先在终端开一个 session；之后每个工具请求都会按 `keyHash + saltHash + dataPathHash` 重新验证凭证仍绑定在同一个 vault 上（session ID 只进审计）。**同一 vault 重新 `senv session start` 不会吊销正在运行的 MCP**；只有 `senv session clear`、到期或 salt 变化（`passwd` / rekey）才会拒绝请求，此时需重新开 session 并重启 MCP server。

```bash
# 1) 终端里鉴权一次（默认 30 分钟超时；可用 -t restart 直到重启）
senv session start

# 2) 把 senv 写入目标 agent 的配置（保留其它 server，自动备份 .bak）
senv mcp install claude-code     # 或 cursor / codex / claude-desktop / zcode / kimi / pi / omp / omo / dsh
senv mcp install --all           # 一次性写入全部受支持 agent

# 3) 重启 agent，senv_* 工具即可用
```

常用选项：

```bash
senv mcp install cursor --scope project   # Cursor 项目级：写到 .cursor/mcp.json
senv mcp install codex --print            # 只打印可粘贴的配置片段，不写文件
senv mcp list-tools                       # 查看 MCP 暴露的工具清单
```

暴露的工具（共 25 个）：`senv_env_get/set/delete/list/export`、`senv_text_get/set/delete/list`、`senv_backup_get/set/delete/list`、`senv_config_list/get/export`、`senv_group_list/add/activate/deactivate`，只读 `ssh_host_list/get`、`llm_provider_list`、`llm_agent_status`、`mcp_server_list`。键支持 `group:key` 简写地址；env/text 的 `get` 支持 `decode=true` 解引用 `{{env:...}}`/`{{text:...}}`（backup 无 decode，`backup list` 不含正文）。

> SSH MCP 工具只返回 host 连接元数据与指纹的白名单字段，**不提供任何返回 private key 明文的工具**。

> 安全提示：写入 agent 配置会把 senv 的读/写能力交给该 agent 上下文中的模型。按需使用；敏感写入建议结合审计日志（`~/.log/senv/audit.log`）核查。

### 11. 统一管理 Agent Skill（senv skill）

把公开或私有 skill 目录（根下直接是 `SKILL.md`）加密入库，可绑定本地、GitHub 仓库/子目录、HTTP(S) 或私有 SkillHub 上游追踪更新，经 `senv sync` 跨机，再安全写进本机 agent 的 skills 目录。`senv skill` 独立运行，不调用也不修改外部工具（如 dotf）。

```bash
senv skill group add public --description "公开通用 skill" --default-install --scope global
senv skill group add proj-a --description "项目 A 专用" --default-install --scope project --install-path ~/proj-a
senv skill add my-skill --source ./my-skill --group base --version 1.0.0 --note "初版" --description "说明"   # 私有 skill 密文入库（bundled）
senv skill add archify --mode external --upstream github://tt-a1i/archify/archify --group public            # 公开远端 skill 外部指针模式（不写 .enc，索引锁 commit SHA + SHA-256）
senv skill edit taskrail --mode external            # 将已有单根远端 bundled skill 零网络切为 external 指针并清理 vault .enc
senv skill check-upstream --group public             # 批量检查上游漂移（同仓共享缓存，SHA 未变零下载快判）
senv skill pull --group public --dry-run             # 预览上游更新计划（确认后改 --yes 写入新版本）
senv skill edit my-skill --default-install false --scope project --install-path ~/code  # 只改元数据不动归档
senv skill edit llm-wiki --extra-file ./wiki-extra.md  # 为无状态 skill 附加实例扩展信息（apply 时拼到 SKILL.md 末尾）
senv skill list                          # 按分组列出（含当前版本、default/manual 与安装位置；支持 --group / --default / --scope / --json）
senv skill show my-skill                 # 元数据、版本历史、生效安装策略与文件清单（支持 my-skill@1.0.0）
senv skill version list my-skill         # 列出所有版本快照与当前活跃版（支持 --json）
senv skill version use my-skill 1.0.0    # 切换/回滚当前活跃版（也支持 my-skill@1.0.0）
senv skill version remove my-skill 1.0.0 # 删除非活跃版本快照
senv sync                                # 与其它数据一起同步到别的机器
senv skill apply --default --dry-run     # 新机初始化/日常对齐首选：只装 default_install=true，按策略自动路由
senv skill apply --default --adopt --yes # 存量机器首次切入：先备份无 .senv-owned 的普通旧目录再接管（符号链接仍跳过）
senv skill apply my-skill@1.0.0 --yes    # 按指定版本快照安装（不改变 vault 活跃版）
senv skill apply a b --scope project --dir ~/my-repo --target agents --yes  # 指定项目目录与目标根
senv skill unapply --default --dry-run   # 撤回计划（只删带 .senv-owned 的托管目录）
senv skill unapply my-skill --yes        # 撤回本机 apply，vault 条目保留
senv skill remove my-skill               # 只删 vault 条目，已 apply 的目录保留
```

要点：

- **分组与安装策略继承**：分组（`senv skill group add/edit/list/delete/member`）和单条 skill（`add`/`edit`）均可声明 `default_install`、`install_scope`（`global` / `project`）、`install_path`（仅 `project` 可选，支持 `~`）与 `targets`。条目未设置时继承主分组，最终兜底 `default_install=false`、`install_scope=global`、`targets=all`。
- **上游追踪与批次缓存**：支持本地路径、`github://<owner>/<repo>[/<subpath>][@<ref>]`（及 `https://github.com/<o>/<r>/tree/<ref>[/<subpath>]`）、HTTP(S) URL 与私有 SkillHub；GitHub 上游批量 `check-upstream`/`pull` 自动共享进程内缓存（同仓多 skill 仅 1 次 commit SHA + 最多 1 次 tarball，SHA 与本地未变时零下载快判），未配 `--auth` 时自动复用 `GITHUB_TOKEN`/`GH_TOKEN` 且跨源重定向剥离认证头。
- **扩展信息（`extra_info`）**：通过 `add`/`edit` 的 `--extra` / `--extra-file`（≤32 KiB）可为无状态服务 skill 附加具体服务地址、访问方式等实例上下文；`apply` 时自动以受管区块追加到目标 `SKILL.md` 末尾并参与漂移检测，上游 `add --force` / `pull` 升级归档时自动保留（不做 `{{env:...}}` 解引用，勿写明文密钥）。
- **id 在整个 vault 内唯一**（跨分组不可重名）；`add --force` 替换归档时保留未传入的元数据。符号链接与特殊文件会被拒绝。
- **apply 选择器与自动路由**：多个 id、`--group`、`--default`、`--all` 四选一。未传 `--scope` 时按每条 skill 生效策略自动路由：全局进 `$HOME`，带 `install_path` 的项目 skill 装入对应目录（目录不存在则 `skip-missing-path` 跳过），无 `install_path` 的项目 skill 报 `skip-project-only`；显式 `--scope global` 选中项目 skill 时默认 `skip-scope-mismatch`（加 `--force-scope` 才强装）。
- **apply 的冲突策略与 `--adopt`**：默认目标是符号链接、非目录或没有 `.senv-owned` 标记的已有目录时只警告并跳过；显式传 `--adopt` 可把无 `.senv-owned` 的**普通目录**先备份到 `~/.local/state/senv/skill-apply/backups/` 再原子替换接管（符号链接与非目录目标仍一律跳过）。带标记且内容有变化时，同样先备份旧目录再换入新版本。全局家目录取自操作系统，项目根取自当前工作目录，均不受 `--path` 影响。
- **存量软链不会自动迁移**：已有的手工软链 skill 不会被接管，要纳入请自行 `skill add` 并先处理原软链。
- **双存储模式与体积上限（ADR-0045）**：默认 `bundled` 模式加密入 vault（压缩 ≤ 1 MiB、解压 ≤ 8 MiB、条目 ≤ 1024、服务端密文 ≤ 1.5 MiB），适合私有/本地/多上游 skill；`--mode external` 指针模式仅限单根远端上游（`github://`/`skillhub://`/`http(s)://`），不写 `.enc` 入 vault，索引锁指纹与 SHA-256，`apply` 走本机内容寻址缓存或按锁定指纹直拉落盘（安全上限 128 MiB 总内容 / 32 MiB 单文件 / 8192 条目，支持带大型 vendor 的外部 skill）。支持 `senv skill edit <id> --mode external|bundled` 双向互转。
- **用 server provider 时，先升级 senv-server，再 `skill add` / `senv sync`**：旧 server 不认识 `skill` / `skill_index`，会拒绝整批 push（git provider 无此限制，发布顺序见 [docs/senv-server.md](docs/senv-server.md)）。
- **批量提示**：一次 `senv sync` push 是一个请求，server 请求体默认上限 64 MB；满额 skill 一次攒到约 40 条以上可能触达上限，请分几次入库、同步。
- `description` 写在明文索引里，不要放密钥；skill 目录内容本身是加密的。
- **unapply**：只删除带 `.senv-owned` 的托管目录；软链 / 无标记目录跳过。不删 vault。
- TUI Skill Tab（在 LLM 之后）可入库、看状态、apply/unapply。暂不支持 kiro / Cursor skills 根，也不提供 skill 的 MCP 工具面。

### 12. Agent Skill（让 coding agent 学会用 senv）

仓库内 `.agents/skills/senv-cli/` 是一份 [Agent Skills](https://skills.sh) 标准的 skill：教 coding agent 非交互、安全地驱动 senv CLI/MCP（会话规则、`group:key` 寻址、引用解析、禁止隐式建组、不进 argv 的凭据处理等）。用 [skills CLI](https://github.com/vercel-labs/skills) 一条命令装进支持的 agent（Claude Code、Codex、Cursor 等）：

```bash
npx skills add solo-kingdom/senv --skill senv-cli            # 装到当前项目
npx skills add solo-kingdom/senv --skill senv-cli --global   # 装到用户级，跨项目可用
```

skill 与 `cmd/` 下的命令行为同步维护；已安装的副本可能落后于最新 release，重跑上面的命令即可更新。

## 工作原理

### 加密方案

- **算法**: AES-256-GCM（认证加密）
- **密钥派生**: PBKDF2-SHA256（新建 vault 与成功 `senv passwd` 后为 600,000 次；旧 metadata 缺失/0 为 legacy 100,000 次）
- **盐值**: 每个项目使用 32 字节随机盐
- **Nonce**: 每次加密使用 12 字节随机 nonce

### 分组激活机制

1. `default` 分组始终激活
2. 其他分组需要通过 `senv env group activate` 激活
3. `senv env export` 只导出激活分组的环境变量
4. 激活状态保存在 `settings.json` 文件中

### 数据存储

```
~/.config/senv/                 # 配置目录
├── metadata.json              # 项目元数据（盐值、加密的密码哈希）
├── settings.json              # 用户设置（激活的分组）
└── config_index.json          # 配置文件索引

~/.config/senv/data/            # 数据目录（默认，可自定义）
├── env_default.json.enc       # default 分组的环境变量（加密）
├── env_prod.json.enc          # prod 分组的环境变量（加密）
├── texts/                     # 文本块（加密，每个 key 独立文件）
│   ├── secrets/               # secrets 分组
│   │   ├── DB_PASS.enc
│   │   └── API_KEY.enc
│   └── keys/                  # keys 分组
│       ├── SSH.enc
│       └── TLS.enc
├── database.enc               # 配置文件（加密）
├── hosts/                     # SSH host 档案（加密，每个 alias 独立文件）
│   └── web.enc
└── keypairs/                  # SSH private key（加密，每个 name 独立文件）
    └── web-key.enc

~/.log/senv/                    # 日志目录
└── audit.log                  # 审计日志
```

## 使用场景

### 场景 1: 开发环境管理

```bash
# 初始化
senv init

# 设置开发环境变量
senv env set DATABASE_URL "postgresql://localhost/dev"
senv env set REDIS_URL "redis://localhost:6379"

# 创建生产环境分组
senv env group add prod
senv env set --group prod DATABASE_URL "postgresql://prod-server/db"
senv env set --group prod REDIS_URL "redis://prod-server:6379"

# 添加到 shell 配置
echo 'eval "$(senv env export --if-session)"' >> ~/.zshrc
source ~/.zshrc
```

### 场景 2: 配置文件加密管理

```bash
# 加密敏感配置文件
senv config create aws_credentials \
  --path ~/.aws/credentials \
  --target ~/.aws/credentials

# 需要时导出
senv config export aws_credentials

# 或直接编辑加密文件
senv config edit aws_credentials
```

### 场景 3: 多项目环境管理

```bash
# 项目 A
cd project-a
senv init --path ./.senv-data
senv env set DATABASE_URL "postgres://localhost/project_a"

# 项目 B
cd ../project-b
senv init --path ./.senv-data
senv env set DATABASE_URL "postgres://localhost/project_b"

# 在各自项目中使用（需先 senv session start；每个 data path 各有独立会话槽）
eval "$(senv env export --if-session)"
```

## 安全建议

1. **使用强密码** - 选择复杂的密码，建议使用密码管理器生成
2. **定期备份** - 备份整个数据目录（`~/.config/senv/data/`）
3. **不要提交数据目录** - 将数据目录添加到 `.gitignore`
4. **限制文件权限** - 数据目录权限自动设置为 700，文件权限为 600
5. **安全传输** - 在不同机器间传输时使用加密通道

## 常见问题

### Q: 忘记密码怎么办？

A: 密码无法恢复。如果你忘记了密码，所有数据将无法解密。建议：
- 使用密码管理器存储密码
- 定期备份数据目录
- 记录密码提示

### Q: 如何在多台机器间同步？

A: 你可以：
1. 使用加密的云存储（如 Cryptomator、Syncthing）
2. 手动复制整个数据目录
3. 确保使用相同的密码

同步后若提示 `metadata and encrypted data are out of sync`（metadata 与数据不同步），通常是 git/同步覆盖了 `metadata.json` 但未同步数据文件（或反之）。运行 `senv doctor` 定位脱节文件，并从版本控制恢复与之匹配的 `metadata.json`。

### Q: 数据存储在哪里？

A: 
- **配置文件**：存储在 `~/.config/senv/`（包括 metadata.json, settings.json, config_index.json）
- **数据文件**：默认存储在 `~/.config/senv/data/`，可以通过 `--path` 参数指定其他位置
- **日志文件**：存储在 `~/.log/senv/audit.log`

这种分离设计使得：
1. 配置文件和数据文件分开管理，更易于备份和迁移
2. 数据路径可以自定义，支持在不同的项目或机器间共享数据
3. 日志文件独立存储，便于审计和问题排查

### Q: 如何更改密码？

A: 运行 `senv passwd`。该命令会换盐并以当前 600,000 次 KDF 参数重新加密全部 env/text/config；即使口令不变，也可用于升级 legacy 100,000 次 vault。升级后，硬编码 100,000 次的旧版 senv 无法解锁，请先升级所有机器上的客户端。

`passwd` 使用可恢复事务。普通访问会先自动回滚或完成可判定的未完成事务；若 journal 损坏或 I/O 状态无法安全判断，则保留 recovery sidecar、阻断普通访问并返回 `unfinished rekey requires recovery`。此时不要删除 `.senv-rekey-*` 文件，按错误提示使用新版 `senv doctor` 排查并从备份恢复。

> 注意：若 data 目录已有加密文件但删除了 `metadata.json`，`senv init` 会拒绝执行，以免生成新密钥导致旧密文无法解密。请先从备份/git 恢复 `metadata.json`。

### Q: 提示"密码错误"但密码没错怎么办？

A: 多半是 `metadata.json` 与加密数据文件不是同一套密钥（多机 git 同步、误跑 `senv init`、merge 冲突解决不当等都可能触发）。此时系统会报告 `metadata and encrypted data are out of sync`，而非笼统的密码错误。排查步骤：
1. 运行 `senv doctor` 体检，查看哪些文件脱节。
2. 从版本控制恢复与数据文件匹配的 `metadata.json`。
3. 切勿在未恢复前运行 `senv session clear`——会话缓存里的 key 可能是唯一能解密数据的恢复钥匙。

## 命令参考

### 全局选项

```
--path string   数据存储路径（默认 ~/.config/senv/data）
               配置文件始终存储在 ~/.config/senv
               日志文件始终存储在 ~/.log/senv
```

### 命令列表

#### LLM Provider

```bash
# 交互式输入 API key（不回显；默认要求 HTTPS）
senv ai provider add acme \
  --base-url https://api.acme.com/v1 \
  --catalog-provider acme \
  --default-model m1

# 脚本中从 stdin 提供 API key，凭据不进入 argv 或 shell history
printf '%s' "$ACME_KEY" | senv ai provider add acme \
  --base-url https://api.acme.com/v1 \
  --api-key-stdin \
  --catalog-provider acme \
  --default-model m1

# 本地模型服务确需 HTTP 时必须显式豁免
senv ai provider add local \
  --base-url http://127.0.0.1:11434/v1 \
  --allow-http \
  --key-ref env:llm/LOCAL_KEY \
  --model qwen3 \
  --model-context qwen3=32768
```

> `senv ai provider add` 不支持 `--api-key`；请使用 TTY prompt、`--api-key-stdin` 或 `--key-ref`。

> 新增或替换模型集时，每个模型都必须能解析 context window：`--catalog-provider` 从 models.dev 的 `limit.context` 读取；自定义模型或目录缺字段时用 `--model-context <model>=<tokens>` 显式提供，否则命令报错且不写档案。已有档案不会被强制补全，仍可读取；需要补元数据时用 `senv ai provider edit <alias> --model-context ...`。

```bash
# 就地编辑（别名不可改；只改传入的字段，省略的保持原值）
senv ai provider edit acme --base-url https://new.acme.com/v1 --default-model m2

# 重命名（联动自有凭据与本机 agent 指针；不改写 agent 原生配置，需重跑 switch）
senv ai provider rename acme acme-prod

# 声明接口形态：留空表示不声明，切换时按目标 agent 协议族推断
senv ai provider edit acme --api-shape anthropic
senv ai provider edit acme --api-shape ""     # 清除该字段，回到推断

# 给既有自定义模型补充或修正上下文窗口
senv ai provider edit acme --model-context m1=1000000 --model-context m2=200000

# 轮换自有凭据（TTY 提示；脚本里用 --api-key-stdin），或改走外部引用
senv ai provider edit acme --rotate-key
senv ai provider edit acme --key-ref env:llm/ACME_KEY
```

> `--api-shape` 声明后成为 `senv ai switch` 的兼容判据：形态与目标 agent 协议族不匹配时拒绝写入，并提示「改档案形态或换 provider」。合法取值：`openai-chat`、`openai-responses`、`anthropic`。

```bash
# 切换 coding agent 指向：默认写入 provider 的全部模型 + 档案默认模型
senv ai switch claude-code acme

# 只写入子集并指定本次起始模型（--models 逗号分隔或重复给出，保序）
senv ai switch codex acme --models m1,m2 --default-model m2

# 查看各 agent 当前指向（provider / 默认模型（N 个模型）；vault 已解锁时附漂移提示）
senv ai status
```

> 写回命中 codex 时，senv 会探测本机 `codex app-server` daemon：在跑就提示并询问是否重启（配置与环境都在 daemon 启动时拷贝一次，不重启读不到新值；检测不到则完全静默）。重启由 senv 发起，并把 `senv env export` 解析出的变量注入新 daemon，因此不必先 `eval "$(senv env export)"`。非交互调用（`--yes`、管道）只打印一行提示，不代为重启。

> 切换把 **Agent 模型集**按各 agent 原生机制写入，之后可在 agent 自己的模型选择器里换模型：claude-code 写 `modelPicker`（替换内置 lineup，并用 `behavesAs` 映射自定义模型）、codex 生成 `~/.codex/model-catalogs/senv-<alias>.json` 并让 `model_catalog_json` 指向它、kimi 每个模型一条 `[models.*]`、pi 写 `models.json` 的 provider 模型表、omo 写 `models.json` 的 provider 模型表并在 `settings.json` 设 `defaultProvider`/`defaultModel`、omp 写 `models.yml` 的 provider 模型表并在 `config.yml` 设 `modelRoles.default`、opencode 写 `provider.<id>.models{}`、ocr（`open-code-review`）写 `~/.opencodereview/config.json` 的 `custom_providers.<id>` 与顶层 `provider`/`model`（按 `api_shape` 映射 `openai`/`openai-responses`/`anthropic`，非 Windows 默认写 `api_key_cmd: "printenv <VAR>"`）；pi / omo 的既有 `enabledModels` 非空时还会把本次默认模型置顶，避免启动时选中 scope 首项。`--default-model` 只覆盖本次写入的起始模型，不改档案。切换会清理上一次 senv 写入、本次不再需要的条目与失效 catalog，用户自有条目与文件保持原样。`--model` 已移除：模型集用 `--models`，起始模型用 `--default-model`。

```
senv init                          初始化项目
senv tui                           启动全屏 TUI（浏览/搜索/编辑 env·text·config·ssh）
senv env get <key|group:key> [-d]    获取环境变量（-d 解引用）
senv env set <key|group:key> <value> 设置环境变量
senv env delete <key|group:key>      删除环境变量
senv env list [group] [-d]         列出环境变量（-d 解引用）
senv env export [--if-session]     导出环境变量到 shell（自动解引用；--if-session 无 session 时静默跳过）
senv env group list                列出所有分组
senv env group add <name>          创建分组
senv env group activate <name>     激活分组
senv env group deactivate <name>   停用分组
senv text set <key|group:key> [value]  设置文本块（无值打开编辑器）
senv text get <key|group:key> [-d] [-o path] [--mode 0600]  获取/导出文本块
senv text delete <key|group:key>         删除文本块
senv text list [group]             列出文本块
senv text group list               列出所有文本分组
senv text group add <name>         创建文本分组
senv text group delete <name>      删除文本分组
senv config create <name>          创建配置文件
senv config edit <name>            编辑配置文件
senv config export <name> [--path path] [--mode 0600]  导出配置文件
senv config install [name] [--mode 0600]              安装配置文件
senv config list                   列出所有配置文件
senv config get <name>             查看配置文件信息
senv config delete <name>          删除配置文件
senv keypair import <name> --file <path> [--force]  导入既有 SSH private key
senv keypair list                  列出 SSH keypair 指纹/元数据
senv keypair rename <old> <new>    重命名 keypair 并联动 host identityKey
senv keypair export <name> [--force]       落盘到 ~/.ssh/senv/keys/<分组>/<名>（materialize 为别名）
senv keypair set-default <name>            本机 Host * 默认密钥（写 groups/_default.conf）
senv keypair clear-default                 取消本机默认密钥
senv keypair delete <name> [--force]       删除 keypair（被引用默认拒绝）
senv host add <alias> [flags]      新建 SSH host 档案并可选关联 keypair
senv host get <alias>              查看 SSH host 档案
senv host edit <alias>             用编辑器修改 SSH host 档案
senv host list                     列出 SSH host 档案
senv host delete <alias>           删除 SSH host 档案
senv host export [--group g]       应用导出（组片段+落盘+注册；--output 为纯渲染）
senv host unexport                 撤回注册与组片段
senv keypair prune [--force]       清理未引用落盘私钥
senv ai provider add <alias> [flags]      保存 LLM Provider 档案（凭据走 TTY/--api-key-stdin/--key-ref）
senv ai provider edit <alias> [flags]     就地编辑档案（别名不可改；--api-shape 声明/清除接口形态）
senv ai provider rename <old> <new>       重命名档案（联动自有凭据与指针；需重跑 switch）
senv sync                          同步 git/server provider（server 冲突时进入 TTY 解决器）
senv sync --no-interactive         输出冲突脱敏摘要，不进入交互 UI
senv sync --accept-remote          server 冲突时采用远端
senv sync --force-push             server 冲突时采用本地
senv doctor                        体检 metadata 与数据文件的一致性
senv mcp serve                     以 stdio MCP server 运行（供本地 agent 调用）
senv mcp install <agent>           把 senv MCP server 写入 agent 配置（claude-code/claude-desktop/cursor/codex/zcode/kimi/pi/omp/omo/dsh）
senv mcp list-tools                列出 MCP 暴露的工具
```

## 开发

### 构建

```bash
go build -o senv
```

### 测试

```bash
go test ./...
```

### 依赖

- [github.com/spf13/cobra](https://github.com/spf13/cobra) - CLI 框架
- [github.com/charmbracelet/bubbletea](https://github.com/charmbracelet/bubbletea) - TUI 框架（Elm 架构）
- [github.com/charmbracelet/bubbles](https://github.com/charmbracelet/bubbles) - TUI 组件（textinput 等）
- [github.com/charmbracelet/lipgloss](https://github.com/charmbracelet/lipgloss) - TUI 样式
- [golang.org/x/crypto](https://golang.org/x/crypto) - 加密算法（PBKDF2）
- [golang.org/x/term](https://golang.org/x/term) - 终端密码输入

## 许可证

[MITNC-1.1](LICENSE)

## 贡献

欢迎提交 Issue 和 Pull Request！

## 更新日志

### Unreleased

- 🔄 `senv sync` 的 server 冲突体验增强：显示 revision/size/hash/时间摘要，TTY 内可对比明文、逐条选择本地/远端，并通过 `VISUAL`/`EDITOR` 手动合并兼容条目；`--no-interactive` 保持脚本路径。
- 🔐 安全与兼容迁移详见 [Release Notes](docs/RELEASE_NOTES.md)：600k/legacy KDF、memory-backed session 限制、可恢复 rekey，以及明文导出默认 `0600`/显式 `--mode`。

### v1.0.0 (2026-03-06)

- ✨ 初始版本发布
- ✅ 环境变量管理功能
- ✅ 配置文件管理功能
- ✅ AES-256-GCM 加密
- ✅ 分组激活机制
- ✅ Shell 集成
