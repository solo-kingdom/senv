package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/wii/senv/internal/backup"
	"github.com/wii/senv/internal/config"
	"github.com/wii/senv/internal/env"
	"github.com/wii/senv/internal/ledger"
	"github.com/wii/senv/internal/llm"
	"github.com/wii/senv/internal/mcp"
	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/ssh"
	"github.com/wii/senv/internal/text"
	"github.com/wii/senv/internal/tree"
)

// Managers bundles the domain managers shared by all tabs. History 为 nil
// 时不注册 History Tab（git 模式 / 未配置 server）；Audit 为 nil 时不注册
// 审计 Tab；LLM 为 nil 时不注册 AI Tab；Skill 为 nil 时不注册 Skill Tab；
// MCP 为 nil 时不注册 MCP Tab。
type Managers struct {
	// Theme 是启动时要应用的 TUI 主题 id；空值按 tokyo-night 处理。
	Theme string
	// SaveTheme 在用户于设置页切换主题时持久化；nil 时只影响本次会话。
	SaveTheme func(name string) error
	// Icons 是启动时要应用的 TUI 图标集 id；空值按 nerd 处理。
	Icons string
	// SaveIcons 在用户于设置页切换图标集时持久化；nil 时只影响本次会话。
	SaveIcons func(name string) error
	Env       *env.Manager
	Text      *text.Manager
	Backup    *backup.Manager
	Config    *config.Manager
	SSH       *ssh.Manager
	LLM       *llm.ProviderManager
	// Skill 为 nil 时不注册 Skill Tab。
	Skill *skill.Manager
	// SkillHome 是 global scope 的 base（通常为用户 HOME）；空时回退
	// os.UserHomeDir。测试注入临时目录以免写进真实 skills 根。
	SkillHome string
	// SkillProject 是 project scope 的 base；空时回退 os.Getwd()。
	SkillProject string
	// SkillFetch 控制 skill upstream 拉取的运行时覆盖（测试可注入 HTTPClient / HomeDir）。
	SkillFetch skill.FetchOptions
	MCP        *mcp.Manager
	// Ledger 为 nil 时不注册 Ledger Tab。
	Ledger *ledger.Manager
	// Tree 为 nil 时不注册 Tree Tab。
	Tree *tree.Manager
	// MCPLedger 是本机导出台账路径；空时按用户默认位置解析。
	MCPLedger string
	// MCPHome 是 Coding Agent 配置根目录（通常为用户 HOME）；空时导出器
	// 回退到 os.UserHomeDir。测试注入临时目录以免写进真实 agent 配置。
	MCPHome string
	// LLMPointer/LLMHome 是 agent 指针文件路径与 agent 配置根目录；
	// 为空时按用户默认位置解析（测试可注入临时目录）。
	LLMPointer string
	LLMHome    string
	// LLMCatalog 是 models.dev 模型目录缓存路径；为空时按目录 provider 装配
	// 模型集会报「缓存缺失」。
	LLMCatalog string
	History    HistorySource
	Audit      AuditSource
	// AuditWriter 记录 TUI 内写操作的业务审计事件；nil 时不记录（只读嵌入或测试）。
	AuditWriter AuditWriter
	// Sync 提供自动同步状态与写后推送；nil（git 模式 / 未开 auto_sync）时
	// 底部不显示同步状态，写操作也不触发 push。
	Sync SyncSource
	// Refresh 透传 `senv tui --refresh`：启动后台拉取绕过节流窗口。TUI 从不
	// 因网络阻塞——本地数据先行渲染，拉取完成后自动更新界面。
	Refresh bool
	// snap 是 env/text vault 的进程内共享快照。由 New 注入；写操作与 pull
	// 应用变更后失效。nil 时消费方直接走 Manager.Snapshot。
	snap *snapshotRegistry
	// SnapshotCache 是首屏加密快照缓存（D4）：启动时预热 snap、退出与写
	// 操作后重写。<dataPath>/tui-snapshot.enc，vault 主密钥 AES-256-GCM。
	// nil（git 模式 / SENV_TUI_SNAPSHOT=off / 无密钥）时完全走直接解密路径。
	SnapshotCache *SnapshotCache
}

// Model is the top-level bubbletea model. It owns the chrome (tab strip,
// footer), the currently active tab, the content area size, and the
// transient error banner state.
//
// Each tab is held by pointer, so its navigation state (selected group, item
// cursor, filter, ...) is preserved across tab switches — switching away and
// back restores the previous selection.
type Model struct {
	mgr       Managers
	welcome   *welcomeTab
	onWelcome bool
	tabs      []Tab
	active    int
	// activated 记录哪些 tab 已被聚焦过（true lazy-loading：首次聚焦才触发
	// 一次性加载）。pull 应用后的 reloadAllTabs 据此跳过未激活 tab，保持懒
	// 加载语义。由 New 初始化并把初始聚焦 tab 置位。
	activated []bool
	width     int
	height    int
	err       string
	warn      string
	toast     string
	level     toastLevel
	search    *searchTab   // non-nil while the global search overlay is open
	help      *helpTab     // non-nil while the keybinding overview overlay is open
	switcher  *tabSwitcher // non-nil while the tab switcher overlay is open
	// codexPrompt 非 nil 时是「是否重启 codex app-server daemon」的覆盖层；
	// codexPromptStage 区分探测中与确认态。写入类 Capability 由任一 Tab
	// 触发，但确认与重启统一由顶层持有，避免每个 Tab 各复制一套状态。
	codexPrompt      *codexDaemonPrompt
	codexPromptStage codexPromptStage
	// sync 是自动同步数据源（可为 nil）；syncState 是该源的最近一次快照。
	sync      SyncSource
	syncState SyncState
	// quitArmed 记录「仍有待推送」提示已经显示过一次，第二次 q 才退出。
	quitArmed bool
	// toastSeq identifies the newest toast so an older expiry timer cannot
	// clear a message that arrived after it.
	toastSeq int
	// cacheSeeded 报告启动时快照缓存是否命中并预热了 snap：命中则 Init
	// 追加后台校验命令（真实解密完成后逐域比对，不一致即替换展示）。
	cacheSeeded bool
	// llmChrome 是顶栏 agent 胶囊 / provider 徽标的只读快照；LLM 未配置时为空。
	llmChrome []llm.StatusRow
}

// toastLevel distinguishes a transient success hint from a transient warning.
type toastLevel int

const (
	toastSuccess toastLevel = iota
	toastWarn
)

// toastTTL is how long a transient success/warning hint stays on screen.
const toastTTL = 3 * time.Second

// toastMsg shows a transient message in the bottom bar.
type toastMsg struct {
	text  string
	level toastLevel
}

// clearToastMsg expires one specific toast (matched by sequence).
type clearToastMsg struct{ seq int }

// okToast returns a command showing a transient success hint.
func okToast(text string) tea.Cmd {
	return func() tea.Msg { return toastMsg{text: text, level: toastSuccess} }
}

// warnToast returns a command showing a transient warning hint.
func warnToast(text string) tea.Cmd {
	return func() tea.Msg { return toastMsg{text: text, level: toastWarn} }
}

// New creates the TUI model backed by the given managers. SSH is registered
// only when supplied; this keeps existing tests and limited integrations stable.
func New(mgr Managers) Model {
	if mgr.snap == nil {
		mgr.snap = newSnapshotRegistry(mgr.Env, mgr.Text, mgr.Backup)
	}
	m := Model{mgr: mgr, sync: mgr.Sync}
	// 先于任何 Tab 构造应用持久化主题与图标集：Settings 在 newSettingsTab 时
	// 读取 currentThemeID / currentIconSetID。
	applyTheme(mgr.Theme)
	applyIconSet(mgr.Icons)
	// 首屏即时（D4）：首个 tab load 之前尝试快照缓存解密并预热 memo；未
	// 命中（缺失/损坏/指纹不符/开关关闭）静默回退直接解密路径。
	if c := mgr.SnapshotCache; c != nil {
		if payload := c.TryLoad(); payload != nil {
			mgr.snap.SeedFromCache(payload.Env, payload.Text, payload.Backup)
			m.cacheSeeded = true
		}
	}
	m.tabs = []Tab{
		newEnvTab(mgr),
		newTextTab(mgr),
	}
	// 高频主菜单按 1–9 顺序注册，低频项（Config/History/Audit/Backup/Settings）
	// 统一排在后面并收进顶栏 `⋯` 切换器。
	// LLM 紧随 Env/Text，占据第三位（数字键 3）；未配置时第三位按后续注册顺延。
	if mgr.LLM != nil {
		m.tabs = append(m.tabs, newAITab(mgr))
	}
	// Skill 紧接 Providers（LLM）之后。
	if mgr.Skill != nil {
		m.tabs = append(m.tabs, newSkillTab(mgr))
	}
	if mgr.SSH != nil {
		m.tabs = append(m.tabs, newSSHTab(mgr), newKeyPairTab(mgr))
	}
	if mgr.MCP != nil {
		m.tabs = append(m.tabs, newMCPTab(mgr))
	}
	if mgr.Ledger != nil {
		m.tabs = append(m.tabs, newLedgerTab(mgr))
	}
	if mgr.Tree != nil {
		m.tabs = append(m.tabs, newTreeTab(mgr))
	}
	m.tabs = append(m.tabs, newConfigTab(mgr))
	if mgr.History != nil {
		m.tabs = append(m.tabs, newHistoryTab(mgr.History))
	}
	if mgr.Audit != nil {
		m.tabs = append(m.tabs, newAuditTab(mgr.Audit, mgr.Sync))
	}
	// Backup 排在 Settings 之前：整块存取是低频面，不打断前面的高频工作面。
	m.tabs = append(m.tabs, newBackupTab(mgr))
	m.tabs = append(m.tabs, newSettingsTab(mgr))
	m.welcome = newWelcomeTab(m.tabs)
	m.onWelcome = true
	m.activated = make([]bool, len(m.tabs))
	return m
}

// currentTab 返回当前正在显示的页面：处于欢迎页时返回 welcomeTab，否则返回 m.tabs[m.active]。
func (m Model) currentTab() Tab {
	if m.onWelcome && m.welcome != nil {
		return m.welcome
	}
	return m.tabs[m.active]
}

// layout 根据终端尺寸与顶栏自适应行数计算整帧布局。
func (m Model) layout() frameLayout {
	return computeLayoutFor(m.width, m.height, m.tabStripHeight(m.width, m.height))
}

// Init performs initial setup. Only the focused tab loads eagerly; every
// other tab loads once on first focus (activateTab), and reloadAllTabs after
// an applied pull skips tabs that were never focused. The server pull (when
// automatic sync is available) runs in the background: local cached data
// renders immediately and the focused tab reloads once the pull applies
// remote changes.
func (m Model) Init() tea.Cmd {
	var cmds []tea.Cmd
	if c := m.currentTab().Init(); c != nil {
		cmds = append(cmds, c)
	}
	if c := m.refreshSync(); c != nil {
		cmds = append(cmds, c)
	}
	if c := pullSync(m.sync, m.mgr.Refresh); c != nil {
		cmds = append(cmds, c)
	}
	if m.cacheSeeded {
		// 快照缓存预热了首屏：后台做真实解密并与缓存逐域比对，不一致时
		// 以真实数据替换展示（spec：快照过期窗口与后台 pull 更新窗口同级）。
		cmds = append(cmds, snapshotVerifyCmd(m.mgr))
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// snapshotVerifiedMsg 报告后台快照校验结果：changed=true 表示缓存与真实
// vault 不一致（memo 已替换为真实数据），需要重载已激活 tab。
type snapshotVerifiedMsg struct{ changed bool }

// snapshotVerifyCmd 绕开缓存基线做一次真实解密并比对（见
// snapshotRegistry.VerifyCache）。在后台运行，不阻塞首屏渲染。
func snapshotVerifyCmd(mgr Managers) tea.Cmd {
	return func() tea.Msg {
		return snapshotVerifiedMsg{changed: mgr.snap.VerifyCache()}
	}
}

// snapshotRewriteMsg 是一次快照缓存重写的完成信号（无可见效果，仅让
// 重写命令走消息循环而不阻塞 Update）。
type snapshotRewriteMsg struct{}

// snapshotRewriteCmd 异步重写快照缓存（写操作/pull 应用后）：采集当前展示
// 视图加密落盘，best-effort、失败静默。nil 缓存（开关关闭/无密钥）返回 nil。
func (m Model) snapshotRewriteCmd() tea.Cmd {
	c := m.mgr.SnapshotCache
	if c == nil {
		return nil
	}
	mgr := m.mgr
	return func() tea.Msg {
		c.Write(mgr)
		return snapshotRewriteMsg{}
	}
}

// errMsg carries an error from a tab/manager to be rendered in the error bar.
type errMsg struct{ err error }

func (e errMsg) Error() string { return e.err.Error() }

// clearErrMsg clears the error bar.
type clearErrMsg struct{}

// warnMsg carries a non-fatal warning to be rendered in the warning bar.
type warnMsg struct{ text string }

// clearWarnMsg clears the warning bar.
type clearWarnMsg struct{}

// renameDoneMsg reports a successful rename and asks the owning tab to reload
// with the cursor parked on the new name.
type renameDoneMsg struct {
	group string
	key   string
	text  string
}

// clearError returns a command that clears the error bar.
func clearError() tea.Cmd { return func() tea.Msg { return clearErrMsg{} } }

// Update routes messages. Sizing, tab switching, search overlay and error
// handling live here; tab-specific keys are forwarded to the active tab.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// Search overlay navigation messages are handled at the top level.
	switch msg := msg.(type) {
	case searchJumpMsg:
		return m.applyJump(msg)
	case searchCloseMsg:
		m.search = nil
		return m, nil
	case helpCloseMsg:
		m.help = nil
		return m, nil
	case welcomeJumpMsg:
		m.err = ""
		m.warn = ""
		if msg.index >= 0 && msg.index < len(m.tabs) {
			m.onWelcome = false
			m.active = msg.index
			return m.activateTab(msg.index)
		}
		return m, nil
	case tabSwitchMsg:
		m.switcher = nil
		m.err = ""
		m.warn = ""
		if msg.index == -1 && m.welcome != nil {
			m.onWelcome = true
			return m, nil
		}
		if msg.index >= 0 && msg.index < len(m.tabs) {
			m.onWelcome = false
			m.active = msg.index
			return m.activateTab(msg.index)
		}
		return m, nil
	case tabSwitchCloseMsg:
		m.switcher = nil
		return m, nil
	}

	// The codex daemon confirmation owns every key while it is open, and its
	// probe result must land even if the user switched tabs meanwhile.
	switch msg := msg.(type) {
	case codexDaemonCheckMsg:
		return m, m.checkCodexDaemon(msg.source, msg.envKey)
	case codexDaemonStateMsg:
		return m.finishCodexProbe(msg)
	case codexDaemonRestartMsg:
		if msg.err != nil {
			return m, func() tea.Msg { return errMsg{err: msg.err} }
		}
		return m, okToast("restarted codex app-server daemon")
	}
	if m.codexPrompt != nil {
		if key, ok := msg.(tea.KeyMsg); ok {
			return m.updateCodexPrompt(key)
		}
		return m, nil
	}

	// While the search overlay is open, route all other messages to it.
	if m.search != nil {
		next, cmd := m.search.Update(msg)
		m.search = next.(*searchTab)
		return m, cmd
	}
	// Same for the help overlay: it owns every key while it is open.
	if m.help != nil {
		next, cmd := m.help.Update(msg)
		m.help = next.(*helpTab)
		return m, cmd
	}
	// Same for the tab switcher overlay.
	if m.switcher != nil {
		next, cmd := m.switcher.Update(msg)
		m.switcher = next.(*tabSwitcher)
		return m, cmd
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		// 区域尺寸只在 frameLayout 一处计算（见 layout.go）；Tab 拿到的是
		// 内容区格子，View 再把 Tab 输出硬装箱进同一个格子。
		l := m.layout()
		w, h := l.tabSize()
		if m.welcome != nil {
			m.welcome.SetSize(w, h)
		}
		for _, t := range m.tabs {
			t.SetSize(w, h)
		}
		overhead := 2 + l.topH + l.footH
		if m.search != nil {
			m.search.SetSize(m.width, m.height)
		}
		if m.help != nil {
			m.help.frameOverhead = overhead
			m.help.SetSize(m.width, m.height)
		}
		if m.switcher != nil {
			m.switcher.frameOverhead = overhead
			m.switcher.SetSize(m.width, m.height)
		}
		m.refreshLLMChrome()
		return m, nil

	case errMsg:
		m.err = msg.err.Error()
		return m, nil

	case clearErrMsg:
		m.err = ""
		return m, nil

	case warnMsg:
		m.warn = msg.text
		return m, nil

	case toastMsg:
		m.toast = msg.text
		m.level = msg.level
		m.toastSeq++
		seq := m.toastSeq
		return m, tea.Tick(toastTTL, func(time.Time) tea.Msg { return clearToastMsg{seq} })

	case clearToastMsg:
		if msg.seq == m.toastSeq {
			m.toast = ""
		}
		return m, nil

	case clearWarnMsg:
		m.warn = ""
		return m, nil

	case syncStatusMsg:
		m.syncState = msg.state
		return m, nil

	case syncPullMsg:
		// 后台拉取结束：错误进错误栏（含被屏蔽提示，不退出进程）；应用了
		// 变更则提示并让所有已激活 Tab 重载本地（已更新的）工作副本；无变更或
		// 零网络跳过时只更新同步徽标。
		if msg.out.Err != nil {
			m.err = msg.out.Err.Error()
			return m, m.refreshSync()
		}
		if msg.out.Applied > 0 || msg.out.MetadataUpdated {
			m.mgr.snap.Invalidate()
			var cmd tea.Cmd = tea.Batch(
				okToast(fmt.Sprintf("updated %d entries from server", msg.out.Applied)),
				reloadAllTabs(m),
				m.refreshSync(),
			)
			if c := m.snapshotRewriteCmd(); c != nil {
				cmd = tea.Batch(cmd, c)
			}
			return m, cmd
		}
		return m, m.refreshSync()

	case snapshotVerifiedMsg:
		// 后台真实解密与缓存不一致：memo 已替换为真实数据，重载已激活 tab
		// （未激活 tab 保持懒加载，首次聚焦时读到真实数据）。一致则无事发生。
		if !msg.changed {
			return m, nil
		}
		return m, tea.Batch(reloadAllTabs(m), m.refreshSync())

	case snapshotRewriteMsg:
		return m, nil

	case tea.KeyMsg:
		// If the active tab is capturing text input, forward ALL keys so global
		// shortcuts do not hijack typing.
		if !m.onWelcome && m.tabs[m.active].InputMode() {
			var cmd tea.Cmd
			m.tabs[m.active], cmd = m.tabs[m.active].Update(msg)
			return m, cmd
		}

		// Any keypress clears a stale error/warning banner (task 11.1), except quit.
		hadErr := m.err != ""
		hadWarn := m.warn != ""
		hadToast := m.toast != ""

		// Number keys jump straight to the Nth registered tab (1–9). Out-of-range
		// digits are ignored so limited integrations (e.g. git mode with 3 tabs)
		// stay usable.
		if idx, ok := tabIndexFor(msg.String(), len(m.tabs)); ok {
			m.err = ""
			m.warn = ""
			m.onWelcome = false
			m.active = idx
			return m.activateTab(idx)
		}

		switch msg.String() {
		case "ctrl+c":
			return m, tea.Quit
		case "q":
			// Warn once when local changes are still unpushed, so quitting a
			// long-running TUI does not silently drop the sync attempt.
			if m.sync != nil && m.syncState.Dirty > 0 && !m.quitArmed {
				m.quitArmed = true
				m.warn = fmt.Sprintf("%d entries still pending push, press q again to quit (or wait for auto sync)", m.syncState.Dirty)
				return m, nil
			}
			return m, tea.Quit
		case "ctrl+l":
			// 强制整屏重画：渲染器只重画变化的行，万一终端与我们对字符宽度
			// 的判断仍有分歧（极少见的字体/终端组合），这是用户侧的兜底。
			return m, tea.ClearScreen
		case "ctrl+r":
			// 刷新当前 Tab（grill D7：refresh 统一 Ctrl+R，腾出 r=rename）。
			// 先作废进程内快照 memo：用户显式刷新须重新读 vault，而不是
			// 命中写后/pull 前的缓存。
			m.err = ""
			m.mgr.snap.Invalidate()
			m.refreshLLMChrome()
			if m.onWelcome {
				return m, m.refreshSync()
			}
			return m, m.tabs[m.active].Reload()
		case "S":
			// Open the global cross-type search overlay (task 10.1).
			m.search = newSearchTab(m.mgr)
			m.search.SetSize(m.width, m.height)
			return m, m.search.Init()
		case "?":
			// Open the keybinding overview for the active tab (or Home).
			cur := m.currentTab()
			l := m.layout()
			m.help = newHelpTab(cur.Title(), cur)
			m.help.frameOverhead = 2 + l.topH + l.footH
			m.help.SetSize(m.width, m.height)
			return m, nil
		case "0":
			if m.welcome != nil {
				m.err = ""
				m.warn = ""
				m.onWelcome = true
				return m, nil
			}
		case "ctrl+p", "ctrl+k":
			m.err = ""
			m.warn = ""
			l := m.layout()
			m.switcher = newTabSwitcher(m.tabs, m.active, m.welcome != nil, m.onWelcome)
			m.switcher.frameOverhead = 2 + l.topH + l.footH
			m.switcher.SetSize(m.width, m.height)
			return m, nil
		case ",":
			for i, t := range m.tabs {
				if t.Title() == "Settings" {
					m.err = ""
					m.warn = ""
					m.onWelcome = false
					m.active = i
					return m.activateTab(i)
				}
			}
			return m, nil
		case "tab":
			m.err = ""
			m.warn = ""
			if m.welcome != nil {
				if m.onWelcome {
					m.onWelcome = false
					m.active = 0
					return m.activateTab(0)
				}
				if m.active == len(m.tabs)-1 {
					m.onWelcome = true
					return m, nil
				}
				m.active++
				return m.activateTab(m.active)
			}
			m.active = (m.active + 1) % len(m.tabs)
			return m.activateTab(m.active)
		case "shift+tab":
			m.err = ""
			m.warn = ""
			if m.welcome != nil {
				if m.onWelcome {
					m.onWelcome = false
					m.active = len(m.tabs) - 1
					return m.activateTab(m.active)
				}
				if m.active == 0 {
					m.onWelcome = true
					return m, nil
				}
				m.active--
				return m.activateTab(m.active)
			}
			m.active = (m.active - 1 + len(m.tabs)) % len(m.tabs)
			return m.activateTab(m.active)
		}

		// Swallow the key that dismissed the banner so the user sees it clear
		// before the next action takes effect.
		if hadErr {
			m.err = ""
			return m, nil
		}
		if hadWarn {
			m.warn = ""
			return m, nil
		}
		// A toast is informational: clear it but still perform the action.
		if hadToast {
			m.toast = ""
		}
	}

	// Default: forward to the active tab. A completed load is broadcast to
	// every tab so a background tab's data lands even when the user has
	// switched away (otherwise the load is dropped and re-issued on return).
	// A completed write additionally refreshes the sync badge and kicks off a
	// best-effort background push.
	if isLoadBroadcastMsg(msg) {
		var cmds []tea.Cmd
		for i, tab := range m.tabs {
			var c tea.Cmd
			m.tabs[i], c = tab.Update(msg)
			cmds = append(cmds, c)
		}
		return m, tea.Batch(cmds...)
	}
	var cmd tea.Cmd
	if m.onWelcome && m.welcome != nil {
		var next Tab
		next, cmd = m.welcome.Update(msg)
		m.welcome = next.(*welcomeTab)
	} else {
		m.tabs[m.active], cmd = m.tabs[m.active].Update(msg)
	}
	if writeDoneMsg(msg) {
		m.mgr.snap.Invalidate()
		m.refreshLLMChrome()
		if c := m.refreshSync(); c != nil {
			cmd = tea.Batch(cmd, c)
		}
		if c := m.pushSync(); c != nil {
			cmd = tea.Batch(cmd, c)
		}
		// 写操作后立即失效并（异步）重写快照缓存：下次冷启动首屏仍即时。
		if c := m.snapshotRewriteCmd(); c != nil {
			cmd = tea.Batch(cmd, c)
		}
	}
	return m, cmd
}

// isLoadBroadcastMsg 报告一条消息是否为 Tab 数据装载完成事件；这类事件属于
// 发出请求的那个 Tab，但后台 Tab 装载完成时用户可能已切走，需要广播投递。
func isLoadBroadcastMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case envLoadedMsg, textLoadedMsg, backupLoadedMsg, configLoadedMsg, sshLoadedMsg, kpLoadedMsg,
		aiLoadedMsg, skillLoadedMsg, mcpLoadedMsg, ledgerLoadedMsg, treeLoadedMsg, auditLoadedMsg, historyLoadedMsg:
		return true
	}
	return false
}

// tabIndexFor maps a single digit key ("1"–"9") to a zero-based tab index.
// It reports false for non-digit keys and for digits past the last tab.
func tabIndexFor(key string, tabs int) (int, bool) {
	if len(key) != 1 || key[0] < '1' || key[0] > '9' {
		return 0, false
	}
	idx := int(key[0] - '1')
	if idx >= tabs {
		return 0, false
	}
	return idx, true
}

// activateTab 标记 Tab 为已激活（true lazy-loading：首次聚焦触发一次性
// 加载；History Tab 依赖它做首次激活延迟加载）并执行该 Tab 的 Init。
// 已加载 Tab 的 Init 自带 loaded 护栏，重聚焦不会重新全量加载。
func (m Model) activateTab(idx int) (tea.Model, tea.Cmd) {
	if m.activated == nil {
		m.activated = make([]bool, len(m.tabs))
	}
	m.activated[idx] = true
	if h, ok := m.tabs[idx].(*historyTab); ok {
		h.visited = true
	}
	return m, m.tabs[idx].Init()
}

// applyJump closes the overlay and moves the cursor to the chosen entry across
// tab + group + item (task 10.3).
func (m Model) applyJump(j searchJumpMsg) (tea.Model, tea.Cmd) {
	m.search = nil
	m.err = ""
	// Resolve the target tab by title so optional tabs (SSH / AI) work without
	// hard-coded indices.
	want := tabTitleForResult(j.resultType)
	for i, t := range m.tabs {
		if t.Title() != want {
			continue
		}
		m.onWelcome = false
		m.active = i
		if f, ok := t.(jumpFocuser); ok {
			f.focusJump(j.group, j.key)
		}
		return m.activateTab(i)
	}
	return m, nil
}

// jumpFocuser is implemented by tabs that can position their cursor on an entry
// (used by the global search overlay).
type jumpFocuser interface{ focusJump(group, key string) }

// tabTitleForResult maps a search result type to its tab title.
func tabTitleForResult(resultType string) string {
	switch resultType {
	case typeConfig:
		return "Config"
	case typeLLM:
		return "Providers"
	default:
		return resultType
	}
}

// View renders the tab strip + active tab content + status/error bar.
//
// 渲染不变量（由 frameLayout.renderFrame 保证，与各 Tab 实现无关）：输出
// 恰好 m.height 行，每行在 grapheme 与 wcwidth 两种宽度模型下都恰好
// m.width 列，且除 SGR 样式外不含任何转义/控制字符。bubbletea 的行差分
// 渲染器依赖「一逻辑行 = 一物理行」，破坏它会让终端滚屏、旧帧残留。
func (m Model) View() string {
	if m.height == 0 {
		return "starting…"
	}
	l := m.layout()
	if l.tooSmall() {
		return l.renderTooSmall()
	}

	top := m.renderTabStrip(l.innerW, m.height)

	if m.welcome != nil {
		syncKind := cardOK
		switch {
		case m.syncState.Err != nil:
			syncKind = cardDanger
		case m.syncState.Dirty > 0:
			syncKind = cardWarn
		}
		m.welcome.setStatus(m.providerBadge(), m.syncBadge(), syncKind)
	}

	cur := m.currentTab()
	// Active tab content. The search overlay takes over the content pane
	// while open; the help/switcher overlays float on top of the tab content.
	var content string
	switch {
	case m.search != nil:
		content = m.search.View()
	case m.help != nil:
		content = overlayBox(cur.View(), m.help.View(), l.innerW, l.bodyH)
	case m.switcher != nil:
		content = overlayBox(cur.View(), m.switcher.View(), l.innerW, l.bodyH)
	case m.codexPrompt != nil:
		content = overlayBox(cur.View(), m.renderCodexPrompt(), l.innerW, l.bodyH)
	default:
		content = cur.View()
	}

	// Bottom bar: error takes precedence over warning, then status hint.
	// 同步徽标已移到外框右上边，底栏只承载状态或 NAV/ACT 芯片。
	var bottom string
	switch {
	case m.err != "":
		bottom = m.bottomBar("ERR "+plainText(m.err), errorBarStyle)
	case m.warn != "":
		bottom = m.bottomBar("WARN "+plainText(m.warn), warnBarStyle)
	case m.toast != "":
		style := toastOkBarStyle
		prefix := "OK "
		if m.level == toastWarn {
			style = warnBarStyle
			prefix = "WARN "
		}
		bottom = m.bottomBar(prefix+plainText(m.toast), style)
	default:
		var bs []KeyAction
		switch {
		case m.search != nil:
			bs = m.search.Bindings()
		case m.help != nil:
			bs = m.help.Bindings()
		case m.switcher != nil:
			bs = m.switcher.Bindings()
		case m.codexPrompt != nil:
			bs = codexPromptBindings()
		default:
			bs = cur.Bindings()
		}
		bottom = m.bottomBar(hintBar(bs), statusBarStyle)
	}

	return l.renderFrameChrome("Senv", m.renderHeaderRight(), top, content, bottom)
}

// overlayBox 把浮窗 box 叠放在 base（底层 Tab 视图）中央，输出严格 w×h：
// base 每行截断/右补齐到 w 列、总行数收拢到 h 行；box 覆盖的矩形区域整行
// 替换（浮窗不透明，无需保留被盖住的底色片段），上下垂直居中。
func overlayBox(base, box string, w, h int) string {
	baseLines := strings.Split(base, "\n")
	boxLines := strings.Split(box, "\n")
	bw := 0
	for _, l := range boxLines {
		if x := lipgloss.Width(l); x > bw {
			bw = x
		}
	}
	if bw > w {
		bw = w
	}
	if len(boxLines) > h {
		boxLines = boxLines[:h]
	}
	left := maxInt((w-bw)/2, 0)
	top := maxInt((h-len(boxLines))/2, 0)

	out := make([]string, 0, h)
	for i := 0; i < h; i++ {
		var l string
		if i < len(baseLines) {
			l = baseLines[i]
		}
		if lipgloss.Width(l) > w {
			l = truncateWidth(l, w)
		} else {
			l = padRight(l, w)
		}
		out = append(out, l)
	}
	for j, bl := range boxLines {
		r := top + j
		if r >= h {
			break
		}
		out[r] = strings.Repeat(" ", left) + padRight(bl, bw) + strings.Repeat(" ", w-left-bw)
	}
	return strings.Join(out, "\n")
}

// truncateRunes truncates s to at most max runes, appending "…" if shortened.
func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return "…"
	}
	return string(r[:max-1]) + "…"
}
