package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/wii/senv/internal/perflog"
	"github.com/wii/senv/internal/session"
	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/storage"
)

// skillTab 浏览 vault 中的私有 skill，并对 agents/claude 根做 apply / unapply。
// 三栏：分组侧栏（All + 各组）/ 当前组的 skill / 目标根应用状态。计划页确认后再写盘。
type skillTab struct {
	mgr           Managers
	width, height int
	loaded        bool
	loadErr       string
	warning       string

	entries      []storage.SkillEntry
	groupMeta    []skill.GroupSummary
	extraGroups  map[string][]string
	groupMembers map[string]map[string]bool
	groups       []skillGroupRow
	status       []skillTargetStatus

	groupIndex  int
	skillIndex  int
	targetIndex int
	focus       skillPane
	filterBox   Filter
	detail      *detailOverlay

	// scope：global / project；会话内有效，与 CLI 默认 global 一致。
	scope string

	form       *form
	formSubmit func(values map[string]string) tea.Cmd

	mode            skillMode
	pendingID       string
	pendingGroup    string
	pendingExtraCnt int
	planKind        string // "apply" | "unapply"
	planGroup       string // 非空表示整组批量计划
	planItems       []skill.PlanItem
	planEntries     []skillPlanEntry
	planAll         bool   // true = 全部目标根；false = 仅当前右栏目标
	planVersion     string // 非空 = 按指定版本快照 apply
	pickerTitle     string
	pickerTarget    string
	pickerOptions   []string
	pickerLocked    map[string]bool
	pickerSelected  map[string]bool
	pickerCursor    int

	versionsID     string
	versionsActive string
	versionsList   []storage.SkillVersion
	versionsIndex  int

	upstreamsID    string
	upstreamsList  []storage.SkillUpstream
	upstreamsIndex int

	// upstreamStatus 缓存在本会话中通过 c / C / p 检查得到的上游状态。
	upstreamStatus map[string]*skill.UpstreamCheckResult
	pullPlan       *skill.UpstreamCheckResult
	pullFilter     []string
}

type skillPlanEntry struct {
	ID         string
	Version    string
	ExtraInfo  string
	IsExternal bool
	Upstream   string
	CacheDir   string
	SHA256     string
	Items      []skill.PlanItem
}

type skillPlanReadyMsg struct {
	kind        string
	all         bool
	group       string
	version     string
	pendingID   string
	planItems   []skill.PlanItem
	planEntries []skillPlanEntry
	err         string
}

type skillMode int

const (
	skillModeNormal skillMode = iota
	skillModeDelete
	skillModePlan
	skillModeVersions
	skillModeUpstreams
	skillModePullPlan
	skillModeGroupDelete
	skillModeGroupMembers
	skillModeSkillGroups
)

// skillPane 是三栏焦点。零值是分组侧栏，和 Env 打开时停在 All 一致。
type skillPane int

const (
	skillPaneGroup skillPane = iota
	skillPaneList
	skillPaneTarget
)

// skillAllLabel 是侧栏顶部的 All 伪组标签。
const skillAllLabel = "All"

// skillGroupRow 是分组侧栏一行。count 随当前过滤变化。
type skillGroupRow struct {
	name        string
	description string
	count       int
	isAll       bool
}

type skillTargetStatus struct {
	ID            string // agents / claude
	Root          string
	Path          string
	State         string // not applied / applied / drifted / conflict / error
	VersionSuffix string // 如 " (v1)" / " (v1 → v2)" / " (v2, local)"
	Reason        string
}

type skillLoadedMsg struct {
	entries     []storage.SkillEntry
	groups      []skill.GroupSummary
	extraGroups map[string][]string
	err         error
}

type skillReloadMsg struct {
	toast string
	id    string
	group string
	warn  bool
}

type skillUpstreamCheckedMsg struct {
	results []*skill.UpstreamCheckResult
	single  bool
	forPull bool
	filter  []string
	err     error
}

func newSkillTab(mgr Managers) *skillTab {
	return &skillTab{mgr: mgr, focus: skillPaneGroup, scope: "global"}
}

func (t *skillTab) Title() string { return "Skill" }

func (t *skillTab) isRealGroupFocus() bool {
	if t.focus != skillPaneGroup {
		return false
	}
	row, ok := t.currentGroupRow()
	return ok && !row.isAll
}

func (t *skillTab) Bindings() []KeyAction {
	if t.detail != nil {
		return detailBindings()
	}
	if t.form != nil {
		return formBindings()
	}
	if t.filterBox.Active() {
		return filterBindings(true)
	}
	switch t.mode {
	case skillModeDelete, skillModeGroupDelete:
		return confirmBindings()
	case skillModePlan:
		return []KeyAction{
			{[]string{"enter/y"}, "confirm", grpConfirm, false},
			{[]string{"esc/n"}, "cancel", grpConfirm, false},
		}
	case skillModePullPlan:
		acts := []KeyAction{
			{[]string{"enter/y"}, "confirm", grpConfirm, false},
			{[]string{"esc/n"}, "cancel", grpConfirm, false},
		}
		if t.pullPlan != nil && t.pullPlan.HasConflicts() {
			acts = append(acts, KeyAction{[]string{"F"}, "force overwrite conflicts", grpConfirm, false})
		}
		return acts
	case skillModeVersions:
		return []KeyAction{
			{[]string{"↑↓/jk"}, "select", grpNav, false},
			{[]string{"enter/u"}, "use active", grpItem, false},
			{[]string{"x"}, "apply version", grpItem, false},
			{[]string{"d"}, "delete version", grpItem, false},
			{[]string{"esc"}, "close", grpConfirm, false},
		}
	case skillModeUpstreams:
		return []KeyAction{
			{[]string{"↑↓/jk"}, "select", grpNav, false},
			{[]string{"n/a"}, "add upstream", grpItem, false},
			{[]string{"e"}, "edit upstream", grpItem, false},
			{[]string{"d"}, "unbind upstream", grpItem, false},
			{[]string{"c"}, "check selected", grpItem, false},
			{[]string{"p"}, "pull selected", grpItem, false},
			{[]string{"esc"}, "close", grpConfirm, false},
		}
	case skillModeGroupMembers, skillModeSkillGroups:
		return []KeyAction{
			actUp, actDown,
			{[]string{"space"}, "toggle", grpWizard, false},
			{[]string{"a"}, "toggle all", grpWizard, false},
			{[]string{"enter"}, "save", grpConfirm, false},
			{[]string{"esc"}, "cancel", grpConfirm, false},
		}
	}
	if t.isRealGroupFocus() {
		return append(navBindings(true),
			KeyAction{[]string{"+"}, "new group", grpGroup, false},
			KeyAction{[]string{"e"}, "edit group", grpGroup, false},
			KeyAction{[]string{"d"}, "delete group", grpGroup, false},
			KeyAction{[]string{"enter"}, "view group", grpGroup, false},
			KeyAction{[]string{"m"}, "members", grpGroup, false},
			KeyAction{[]string{"x"}, "apply group", grpGroup, false},
			KeyAction{[]string{"X"}, "apply group all", grpGroup, false},
			KeyAction{[]string{"u"}, "unapply group", grpGroup, false},
			KeyAction{[]string{"U"}, "unapply group all", grpGroup, false},
			KeyAction{[]string{"s"}, "scope", grpItem, false},
			KeyAction{[]string{"n"}, "new skill", grpItem, true},
			KeyAction{[]string{"v"}, "versions", grpItem, true},
			KeyAction{[]string{"c"}, "check upstream", grpItem, true},
			KeyAction{[]string{"C"}, "check all upstreams", grpItem, true},
			KeyAction{[]string{"p"}, "pull upstream", grpItem, true},
			actFilter,
			actRefresh,
		)
	}
	return append(navBindings(true),
		actNew,
		actEdit,
		actDelete,
		actDetail,
		KeyAction{[]string{"t"}, "groups", grpItem, false},
		KeyAction{[]string{"+"}, "new group", grpGroup, false},
		KeyAction{[]string{"v"}, "versions", grpItem, false},
		KeyAction{[]string{"m"}, "upstreams", grpItem, false},
		KeyAction{[]string{"c"}, "check upstream", grpItem, false},
		KeyAction{[]string{"C"}, "check all upstreams", grpItem, false},
		KeyAction{[]string{"p"}, "pull upstream", grpItem, false},
		KeyAction{[]string{"s"}, "scope", grpItem, false},
		KeyAction{[]string{"x"}, "apply", grpItem, false},
		KeyAction{[]string{"X"}, "apply all targets", grpItem, false},
		KeyAction{[]string{"u"}, "unapply", grpItem, false},
		KeyAction{[]string{"U"}, "unapply all targets", grpItem, false},
		actFilter,
		actRefresh,
	)
}

func (t *skillTab) InputMode() bool {
	return t.form != nil || t.filterBox.Active() || t.detail != nil ||
		t.mode == skillModeDelete || t.mode == skillModePlan || t.mode == skillModeVersions ||
		t.mode == skillModeUpstreams || t.mode == skillModePullPlan ||
		t.mode == skillModeGroupDelete || t.mode == skillModeGroupMembers || t.mode == skillModeSkillGroups
}

func (t *skillTab) SetSize(width, height int) {
	t.width, t.height = width, height
	if t.form != nil {
		t.form.SetSize(width, height)
	}
	if t.detail != nil {
		t.detail.SetSize(width, height)
	}
}

func (t *skillTab) Init() tea.Cmd {
	if t.loaded {
		return nil
	}
	return t.load()
}

func (t *skillTab) Reload() tea.Cmd { return t.load() }

func (t *skillTab) scopeOrDefault() string {
	if t.scope == "" {
		return "global"
	}
	return t.scope
}

func (t *skillTab) load() tea.Cmd {
	return func() tea.Msg {
		st := perflog.Start("tui.load-skill")
		if t.mgr.Skill == nil {
			st.End(true)
			return skillLoadedMsg{}
		}
		listed, _, err := t.mgr.Skill.ListWithPolicy(skill.ListFilter{})
		if err != nil {
			st.End(false)
			return skillLoadedMsg{err: err}
		}
		entries := make([]storage.SkillEntry, 0, len(listed))
		extraGroups := make(map[string][]string, len(listed))
		for _, it := range listed {
			entries = append(entries, it.Entry)
			if len(it.ExtraGroups) > 0 {
				extraGroups[it.Entry.ID] = it.ExtraGroups
			}
		}
		groups, err := t.mgr.Skill.ListGroups()
		if err != nil {
			st.End(false)
			return skillLoadedMsg{err: err}
		}
		st.With("skills", len(entries), "groups", len(groups)).End(true)
		return skillLoadedMsg{entries: entries, groups: groups, extraGroups: extraGroups}
	}
}

func (t *skillTab) statusFor(entries []storage.SkillEntry) ([]skillTargetStatus, string) {
	roots := append([]string(nil), skill.DefaultRoots...)
	out := make([]skillTargetStatus, 0, len(roots))
	for _, root := range roots {
		out = append(out, skillTargetStatus{
			ID:    skill.TargetShortName(root),
			Root:  root,
			State: "not applied",
		})
	}
	id := t.currentIDFrom(entries)
	if id == "" {
		return out, ""
	}
	applier, err := t.applier(roots)
	if err != nil {
		return out, err.Error()
	}
	entry, err := t.mgr.Skill.Get(id)
	if err != nil {
		return out, err.Error()
	}
	if entry.IsExternal() {
		up, _ := entry.ExternalUpstream()
		if cacheDir, ok := t.mgr.Skill.LookupExternalCacheDir(*entry, t.fetchOptions()); ok {
			plan, perr := applier.PlanDirWithOptions(id, cacheDir, up.LastSyncedSHA256, skill.ApplyOptions{
				ExtraInfo: entry.ExtraInfo,
				Version:   up.LastSyncedVersion,
			})
			if perr != nil {
				return out, perr.Error()
			}
			byRoot := map[string]skill.PlanItem{}
			for _, item := range plan {
				byRoot[item.Root] = item
			}
			for i := range out {
				item, ok := byRoot[out[i].Root]
				if !ok {
					continue
				}
				out[i].Path = item.Target
				out[i].Reason = item.Reason
				out[i].State = skillStateForAction(item.Action)
				out[i].VersionSuffix = skillVersionSuffix(item)
			}
			return out, ""
		}
		// 缓存未命中时纯本地读取目标目录与 .senv-owned，绝不在光标移动时触网。
		for i := range out {
			target := filepath.Join(applier.Base, filepath.FromSlash(out[i].Root), id)
			out[i].Path = target
			fi, lerr := os.Lstat(target)
			switch {
			case os.IsNotExist(lerr):
				out[i].State = "not applied (remote)"
			case lerr != nil:
				out[i].State = "conflict"
				out[i].Reason = lerr.Error()
			case fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir():
				out[i].State = "conflict"
			default:
				owned, hasOwned, _ := skill.ReadOwnedMeta(target)
				switch {
				case !hasOwned:
					out[i].State = "conflict"
					out[i].Reason = "unmanaged directory"
				case owned.SHA256 != "" && owned.SHA256 == up.LastSyncedSHA256:
					out[i].State = "applied (uncached)"
					if owned.Version != "" {
						out[i].VersionSuffix = " (" + owned.Version + ")"
					}
				default:
					out[i].State = "drifted (uncached)"
				}
			}
		}
		return out, ""
	}
	_, archive, targetVer, err := t.mgr.Skill.ArchiveVersion(id, "")
	if err != nil {
		return out, err.Error()
	}
	plan, err := applier.PlanWithOptions(id, archive, skill.ApplyOptions{
		ExtraInfo: entry.ExtraInfo,
		Version:   targetVer,
	})
	if err != nil {
		return out, err.Error()
	}
	byRoot := map[string]skill.PlanItem{}
	for _, item := range plan {
		byRoot[item.Root] = item
	}
	for i := range out {
		item, ok := byRoot[out[i].Root]
		if !ok {
			continue
		}
		out[i].Path = item.Target
		out[i].Reason = item.Reason
		out[i].State = skillStateForAction(item.Action)
		out[i].VersionSuffix = skillVersionSuffix(item)
	}
	return out, ""
}

func skillVersionSuffix(item skill.PlanItem) string {
	switch item.Action {
	case skill.ActionSkip:
		if item.TargetVersion != "" {
			return " (" + item.TargetVersion + ")"
		}
	case skill.ActionBackupOverwrite:
		switch {
		case item.InstalledVersion != "" && item.TargetVersion != "" && item.InstalledVersion != item.TargetVersion:
			return fmt.Sprintf(" (%s → %s)", item.InstalledVersion, item.TargetVersion)
		case item.TargetVersion != "":
			return fmt.Sprintf(" (%s, local)", item.TargetVersion)
		}
	}
	return ""
}

func skillStateForAction(a skill.Action) string {
	switch a {
	case skill.ActionSkip:
		return "applied"
	case skill.ActionBackupOverwrite:
		return "drifted"
	case skill.ActionSkipConflict:
		return "conflict"
	case skill.ActionCreate:
		return "not applied"
	default:
		return "error"
	}
}

func (t *skillTab) currentIDFrom(entries []storage.SkillEntry) string {
	visible := t.visibleEntriesFrom(entries)
	if len(visible) == 0 {
		return ""
	}
	idx := t.skillIndex
	if idx < 0 || idx >= len(visible) {
		idx = 0
	}
	return visible[idx].ID
}

func (t *skillTab) currentID() string {
	return t.currentIDFrom(t.entries)
}

func (t *skillTab) currentEntry() *storage.SkillEntry {
	visible := t.visibleEntries()
	if len(visible) == 0 {
		return nil
	}
	idx := t.skillIndex
	if idx < 0 || idx >= len(visible) {
		return nil
	}
	return &visible[idx]
}

func (t *skillTab) visibleEntries() []storage.SkillEntry {
	return t.visibleEntriesFrom(t.entries)
}

func (t *skillTab) entryMatchesFilter(e storage.SkillEntry) bool {
	term := strings.ToLower(strings.TrimSpace(t.filterBox.Term()))
	if term == "" {
		return true
	}
	var b strings.Builder
	b.WriteString(e.ID)
	b.WriteByte(' ')
	b.WriteString(e.NormalizedGroup())
	if extra := t.extraGroups[e.ID]; len(extra) > 0 {
		b.WriteByte(' ')
		b.WriteString(strings.Join(extra, " "))
	}
	if e.Description != "" {
		b.WriteByte(' ')
		b.WriteString(e.Description)
	}
	for _, u := range e.EffectiveUpstreams() {
		b.WriteByte(' ')
		b.WriteString(u.Name)
		b.WriteByte(' ')
		b.WriteString(u.Source)
	}
	return strings.Contains(strings.ToLower(b.String()), term)
}

func (t *skillTab) currentGroupRow() (skillGroupRow, bool) {
	if t.groupIndex < 0 || t.groupIndex >= len(t.groups) {
		return skillGroupRow{}, false
	}
	return t.groups[t.groupIndex], true
}

func (t *skillTab) selectedGroupName() string {
	if row, ok := t.currentGroupRow(); ok {
		return row.name
	}
	return skillAllLabel
}

// rebuildGroups 用已登记分组和条目上的分组名重建侧栏，计数只含当前过滤命中的条目。
// All 计唯一命中条目数；已选分组名在重建后保留；第一次打开落在 All。
func (t *skillTab) rebuildGroups() {
	selected := t.selectedGroupName()
	counts := map[string]int{}
	total := 0
	for _, e := range t.entries {
		if !t.entryMatchesFilter(e) {
			continue
		}
		total++
		seenGrp := map[string]bool{}
		primary := e.NormalizedGroup()
		counts[primary]++
		seenGrp[primary] = true
		for _, g := range t.extraGroups[e.ID] {
			if !seenGrp[g] {
				counts[g]++
				seenGrp[g] = true
			}
		}
	}
	rows := make([]skillGroupRow, 0, len(t.groupMeta)+1)
	seen := map[string]bool{}
	for _, g := range t.groupMeta {
		name := g.Group.Name
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		rows = append(rows, skillGroupRow{
			name:        name,
			description: g.Group.Description,
			count:       counts[name],
		})
	}
	var extra []string
	for name := range counts {
		if !seen[name] {
			extra = append(extra, name)
		}
	}
	sort.Strings(extra)
	for _, name := range extra {
		rows = append(rows, skillGroupRow{name: name, count: counts[name]})
	}
	t.groups = append([]skillGroupRow{{name: skillAllLabel, isAll: true, count: total}}, rows...)
	t.groupIndex = 0
	for i, g := range t.groups {
		if g.name == selected {
			t.groupIndex = i
			break
		}
	}
}

func (t *skillTab) noteFilterChanged() {
	t.rebuildGroups()
	t.clampLeft()
	t.syncStatus()
}

func (t *skillTab) visibleEntriesFrom(entries []storage.SkillEntry) []storage.SkillEntry {
	group := ""
	if row, ok := t.currentGroupRow(); ok && !row.isAll {
		group = row.name
	}
	out := make([]storage.SkillEntry, 0, len(entries))
	for _, e := range entries {
		if group != "" && e.NormalizedGroup() != group && !t.groupMembers[group][e.ID] {
			continue
		}
		if !t.entryMatchesFilter(e) {
			continue
		}
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if group == "" {
			gi, gj := out[i].NormalizedGroup(), out[j].NormalizedGroup()
			if gi != gj {
				return gi < gj
			}
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (t *skillTab) clampLeft() {
	n := len(t.visibleEntries())
	if t.skillIndex >= n {
		t.skillIndex = maxInt(n-1, 0)
	}
}

func (t *skillTab) clampRight() {
	n := len(t.status)
	if t.targetIndex >= n {
		t.targetIndex = maxInt(n-1, 0)
	}
}

func (t *skillTab) syncStatus() {
	status, warning := t.statusFor(t.entries)
	t.status = status
	t.warning = warning
	t.clampRight()
}

func (t *skillTab) homeDir() (string, error) {
	if t.mgr.SkillHome != "" {
		return t.mgr.SkillHome, nil
	}
	return os.UserHomeDir()
}

func (t *skillTab) projectDir() (string, error) {
	if t.mgr.SkillProject != "" {
		return t.mgr.SkillProject, nil
	}
	return os.Getwd()
}

func (t *skillTab) baseDir() (string, error) {
	if t.scopeOrDefault() == "project" {
		return t.projectDir()
	}
	return t.homeDir()
}

func (t *skillTab) applier(roots []string) (*skill.Applier, error) {
	base, err := t.baseDir()
	if err != nil {
		return nil, err
	}
	home, err := t.homeDir()
	if err != nil {
		return nil, err
	}
	a := skill.NewApplier(base)
	if len(roots) > 0 {
		a.Roots = append([]string(nil), roots...)
	}
	if t.scopeOrDefault() == "project" {
		a.StateDir = filepath.Join(home, ".local", "state", "senv", "skill-apply")
	}
	return a, nil
}

func (t *skillTab) selectedRoots(all bool) []string {
	if all || len(t.status) == 0 {
		return append([]string(nil), skill.DefaultRoots...)
	}
	idx := t.targetIndex
	if idx < 0 || idx >= len(t.status) {
		idx = 0
	}
	return []string{t.status[idx].Root}
}

type skillJumpMsg struct {
	id    string
	group string
}

func (t *skillTab) cancelMode() {
	t.mode = skillModeNormal
	t.planItems = nil
	t.planEntries = nil
	t.planGroup = ""
	t.pendingID = ""
	t.pendingGroup = ""
	t.pendingExtraCnt = 0
	t.planVersion = ""
	t.pickerTitle = ""
	t.pickerTarget = ""
	t.pickerOptions = nil
	t.pickerLocked = nil
	t.pickerSelected = nil
	t.pickerCursor = 0
	t.versionsID = ""
	t.versionsActive = ""
	t.versionsList = nil
	t.versionsIndex = 0
	t.upstreamsID = ""
	t.upstreamsList = nil
	t.upstreamsIndex = 0
	t.pullPlan = nil
	t.pullFilter = nil
}

func (t *skillTab) Update(msg tea.Msg) (Tab, tea.Cmd) {
	if key, ok := msg.(tea.KeyMsg); ok && t.filterBox.Active() && t.form == nil && t.mode == skillModeNormal {
		switch key.String() {
		case "esc":
			t.filterBox.Clear()
			t.noteFilterChanged()
			return t, nil
		case "enter":
			t.filterBox.Confirm()
			t.noteFilterChanged()
			return t, nil
		case "backspace":
			t.filterBox.Backspace()
			t.noteFilterChanged()
			return t, nil
		}
		if isPrintable(key) {
			t.filterBox.Append(key.String())
			t.noteFilterChanged()
			return t, nil
		}
	}
	switch msg := msg.(type) {
	case formSubmitMsg:
		submit := t.formSubmit
		t.form = nil
		t.formSubmit = nil
		if submit == nil {
			return t, nil
		}
		return t, submit(msg.values)
	case formCancelMsg:
		t.form = nil
		t.formSubmit = nil
		return t, warnToast("cancelled")
	}
	if t.form != nil {
		next, cmd := t.form.Update(msg)
		t.form = next
		return t, cmd
	}
	switch msg := msg.(type) {
	case skillLoadedMsg:
		t.loaded = true
		t.loadErr = ""
		if msg.err != nil {
			t.loadErr = msg.err.Error()
			t.entries = nil
			t.groupMeta = nil
			t.extraGroups = nil
			t.groupMembers = nil
			t.groups = nil
			t.status = nil
			return t, nil
		}
		t.entries = msg.entries
		t.groupMeta = msg.groups
		t.extraGroups = msg.extraGroups
		t.groupMembers = map[string]map[string]bool{}
		for _, e := range t.entries {
			p := e.NormalizedGroup()
			if t.groupMembers[p] == nil {
				t.groupMembers[p] = map[string]bool{}
			}
			t.groupMembers[p][e.ID] = true
			for _, eg := range t.extraGroups[e.ID] {
				if t.groupMembers[eg] == nil {
					t.groupMembers[eg] = map[string]bool{}
				}
				t.groupMembers[eg][e.ID] = true
			}
		}
		t.rebuildGroups()
		t.clampLeft()
		t.syncStatus()
		t.clampRight()
		return t, nil
	case skillReloadMsg:
		if msg.id != "" && !msg.warn && t.upstreamStatus != nil {
			delete(t.upstreamStatus, msg.id)
		}
		t.cancelMode()
		cmd := t.load()
		batch := []tea.Cmd{cmd}
		if msg.toast != "" {
			if msg.warn {
				batch = append([]tea.Cmd{warnToast(msg.toast)}, batch...)
			} else {
				batch = append([]tea.Cmd{okToast(msg.toast)}, batch...)
			}
		}
		if msg.id != "" || msg.group != "" {
			batch = append(batch, func() tea.Msg { return skillJumpMsg{id: msg.id, group: msg.group} })
		}
		return t, tea.Batch(batch...)
	case skillJumpMsg:
		t.filterBox.Clear()
		t.rebuildGroups()
		if msg.group != "" {
			for i, g := range t.groups {
				if !g.isAll && g.name == msg.group {
					t.groupIndex = i
					t.skillIndex = 0
					t.focus = skillPaneGroup
					break
				}
			}
			t.syncStatus()
			return t, nil
		}
		var target *storage.SkillEntry
		for i := range t.entries {
			if t.entries[i].ID == msg.id {
				target = &t.entries[i]
				break
			}
		}
		if target != nil {
			if row, ok := t.currentGroupRow(); ok && !row.isAll && row.name != target.NormalizedGroup() {
				for i, g := range t.groups {
					if g.name == target.NormalizedGroup() {
						t.groupIndex = i
						t.skillIndex = 0
						break
					}
				}
			}
		}
		for i, e := range t.visibleEntries() {
			if e.ID == msg.id {
				t.skillIndex = i
				t.focus = skillPaneList
				break
			}
		}
		t.syncStatus()
		return t, nil
	case detailCloseMsg:
		t.detail = nil
		return t, nil
	case skillUpstreamCheckedMsg:
		return t.handleUpstreamChecked(msg)
	case skillPlanReadyMsg:
		if msg.err != "" {
			return t, warnToast(msg.err)
		}
		t.planKind = msg.kind
		t.planAll = msg.all
		t.planGroup = msg.group
		t.planVersion = msg.version
		t.planItems = msg.planItems
		t.planEntries = msg.planEntries
		t.pendingID = msg.pendingID
		t.mode = skillModePlan
		return t, nil
	case tea.KeyMsg:
		if t.detail != nil {
			var cmd tea.Cmd
			t.detail, cmd = t.detail.Update(msg)
			return t, cmd
		}
		switch t.mode {
		case skillModeDelete:
			return t.handleDeleteKey(msg.String())
		case skillModeGroupDelete:
			return t.handleGroupDeleteKey(msg.String())
		case skillModePlan:
			return t.handlePlanKey(msg.String())
		case skillModePullPlan:
			return t.handlePullPlanKey(msg.String())
		case skillModeVersions:
			return t.handleVersionsKey(msg.String())
		case skillModeUpstreams:
			return t.handleUpstreamsKey(msg.String())
		case skillModeGroupMembers, skillModeSkillGroups:
			return t.handlePickerKey(msg.String())
		}
		return t.handleKey(msg)
	}
	return t, nil
}

func (t *skillTab) handleKey(msg tea.KeyMsg) (Tab, tea.Cmd) {
	switch msg.String() {
	case "left", "h":
		if t.focus > skillPaneGroup {
			t.focus--
		}
	case "right", "l":
		if t.focus < skillPaneTarget {
			t.focus++
		}
	case "up", "k":
		t.moveFocus(-1)
	case "down", "j":
		t.moveFocus(1)
	case "pgup":
		t.moveFocus(-pageStep(t.height))
	case "pgdown":
		t.moveFocus(pageStep(t.height))
	case "g":
		t.jumpFocus(true)
	case "G":
		t.jumpFocus(false)
	case "/":
		if t.focus != skillPaneTarget {
			t.filterBox.EnterFresh()
		}
	case "ctrl+r":
		return t, t.load()
	case "+":
		return t.enterAddGroupForm()
	case "n":
		return t.enterAddForm()
	case "e":
		if t.isRealGroupFocus() {
			return t.enterEditGroupForm(t.selectedGroupName())
		}
		return t.enterEditForm()
	case "d":
		if t.isRealGroupFocus() {
			return t.enterDeleteGroup(t.selectedGroupName())
		}
		return t.enterDelete()
	case "enter":
		if t.isRealGroupFocus() {
			return t.openGroupDetail(t.selectedGroupName())
		}
		return t.openDetail()
	case "t":
		if t.isRealGroupFocus() {
			return t, warnToast("press m to manage members of this group, or move to skill pane for t")
		}
		return t.enterSkillGroupsPicker()
	case "v":
		return t.enterVersions()
	case "m":
		if t.isRealGroupFocus() {
			return t.enterGroupMembersPicker(t.selectedGroupName())
		}
		return t.enterUpstreams()
	case "c":
		return t.triggerCheckUpstream(false, false, nil)
	case "C":
		return t.triggerCheckUpstream(true, false, nil)
	case "p":
		return t.triggerCheckUpstream(false, true, nil)
	case "s":
		if t.scopeOrDefault() == "project" {
			t.scope = "global"
		} else {
			t.scope = "project"
		}
		t.syncStatus()
	case "x":
		if t.isRealGroupFocus() {
			return t.enterGroupPlan("apply", false, t.selectedGroupName())
		}
		return t.enterPlan("apply", false)
	case "X":
		if t.isRealGroupFocus() {
			return t.enterGroupPlan("apply", true, t.selectedGroupName())
		}
		return t.enterPlan("apply", true)
	case "u":
		if t.isRealGroupFocus() {
			return t.enterGroupPlan("unapply", false, t.selectedGroupName())
		}
		return t.enterPlan("unapply", false)
	case "U":
		if t.isRealGroupFocus() {
			return t.enterGroupPlan("unapply", true, t.selectedGroupName())
		}
		return t.enterPlan("unapply", true)
	}
	return t, nil
}

func (t *skillTab) moveFocus(delta int) {
	switch t.focus {
	case skillPaneGroup:
		if len(t.groups) == 0 {
			return
		}
		next := clamp(t.groupIndex+delta, 0, len(t.groups)-1)
		if next == t.groupIndex {
			return
		}
		t.groupIndex = next
		t.skillIndex = 0
		t.syncStatus()
	case skillPaneList:
		n := len(t.visibleEntries())
		next := clamp(t.skillIndex+delta, 0, maxInt(n-1, 0))
		if next == t.skillIndex {
			return
		}
		t.skillIndex = next
		t.syncStatus()
	default:
		n := len(t.status)
		t.targetIndex = clamp(t.targetIndex+delta, 0, maxInt(n-1, 0))
	}
}

func (t *skillTab) jumpFocus(top bool) {
	switch t.focus {
	case skillPaneGroup:
		if len(t.groups) == 0 {
			return
		}
		if top {
			t.groupIndex = 0
		} else {
			t.groupIndex = maxInt(len(t.groups)-1, 0)
		}
		t.skillIndex = 0
		t.syncStatus()
	case skillPaneList:
		if top {
			t.skillIndex = 0
		} else {
			t.skillIndex = maxInt(len(t.visibleEntries())-1, 0)
		}
		t.syncStatus()
	default:
		if top {
			t.targetIndex = 0
		} else {
			t.targetIndex = maxInt(len(t.status)-1, 0)
		}
	}
}

func (t *skillTab) fetchOptions() skill.FetchOptions {
	opts := t.mgr.SkillFetch
	if opts.HomeDir == "" && t.mgr.SkillHome != "" {
		opts.HomeDir = t.mgr.SkillHome
	}
	return opts
}

func (t *skillTab) enterAddForm() (Tab, tea.Cmd) {
	t.form = newForm("add skill",
		formField{key: "id", label: "id", kind: formText, validate: storage.ValidateSkillID},
		formField{key: "mode", label: "storage mode", kind: formEnum, options: []string{"bundled", "external"}, value: "bundled"},
		formField{key: "source", label: "source dir/file", kind: formText, optional: true, placeholder: "/path/to/skill (bundled only; empty if upstream set)"},
		formField{key: "upstream", label: "upstream", kind: formText, optional: true, placeholder: "~/path, github://owner/repo/path, https://..., or skillhub://...",
			validate: func(v string) error {
				if strings.TrimSpace(v) == "" {
					return nil
				}
				_, err := skill.ValidateUpstreamAccess(v)
				return err
			}},
		formField{key: "mount", label: "upstream mount", kind: formText, optional: true, placeholder: "references/<id> (bundled) or '.' (external default)",
			validate: func(v string) error {
				if strings.TrimSpace(v) == "" {
					return nil
				}
				_, err := storage.ValidateSkillUpstreamMount(v)
				return err
			}},
		optionalDescriptionField(""),
		formField{key: "group", label: "group", kind: formText, optional: true, placeholder: "default"},
		formField{key: "version", label: "version", kind: formText, optional: true, placeholder: "auto (bundled only)"},
		formField{key: "note", label: "release note", kind: formText, optional: true, placeholder: "optional (bundled only)"},
		formField{key: "force", label: "force replace", kind: formEnum, options: []string{"no", "yes"}, value: "no"},
	)
	t.form.SetSize(t.width, t.height)
	t.formSubmit = t.submitAdd
	return t, nil
}

func (t *skillTab) submitAdd(values map[string]string) tea.Cmd {
	id := strings.TrimSpace(values["id"])
	source := strings.TrimSpace(values["source"])
	upstream := strings.TrimSpace(values["upstream"])
	mode := strings.TrimSpace(values["mode"])
	if source == "" && upstream == "" {
		return warnToast("source or upstream is required")
	}
	if strings.HasPrefix(source, "~/") {
		if home, err := t.homeDir(); err == nil {
			source = filepath.Join(home, source[2:])
		}
	}
	opts := skill.AddOptions{
		ID:            id,
		StorageMode:   mode,
		SourceDir:     source,
		Upstream:      upstream,
		UpstreamMount: strings.TrimSpace(values["mount"]),
		UpstreamSet:   upstream != "",
		Fetch:         t.fetchOptions(),
		Group:         strings.TrimSpace(values["group"]),
		Description:   values["description"],
		Version:       strings.TrimSpace(values["version"]),
		Note:          strings.TrimSpace(values["note"]),
		Force:         values["force"] == "yes",
	}
	mgrs := t.mgr
	return func() tea.Msg {
		if mgrs.Skill == nil {
			return skillReloadMsg{toast: "skill manager unavailable", warn: true}
		}
		var brokenLinks []skill.BrokenLink
		opts.OnBrokenLinks = func(links []skill.BrokenLink) {
			brokenLinks = append(brokenLinks, links...)
		}
		entry, err := mgrs.Skill.Add(opts)
		if err != nil {
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, false, "add failed")
			return skillReloadMsg{toast: err.Error(), warn: true}
		}
		recordAudit(mgrs, session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "add")
		if len(brokenLinks) > 0 {
			first := brokenLinks[0]
			return skillReloadMsg{
				toast: fmt.Sprintf("added %s (warn: %d broken link(s), e.g. %s:%d -> %s)", id, len(brokenLinks), first.Doc, first.Line, first.Target),
				warn:  true,
				id:    id,
			}
		}
		return skillReloadMsg{toast: "added " + id, id: id}
	}
}

func (t *skillTab) enterEditForm() (Tab, tea.Cmd) {
	entry := t.currentEntry()
	if entry == nil {
		return t, warnToast("no skill selected")
	}
	ups := entry.EffectiveUpstreams()
	fields := []formField{
		{key: "group", label: "group", kind: formText, value: entry.NormalizedGroup(),
			validate: func(v string) error {
				_, err := storage.ValidateSkillGroup(strings.TrimSpace(v))
				return err
			}},
		optionalDescriptionField(entry.Description),
	}
	multiUp := len(ups) > 1
	origMode := entry.NormalizedStorageMode()
	if !multiUp {
		curSrc, curMount := "", ""
		if len(ups) == 1 {
			curSrc = ups[0].Source
			curMount = ups[0].Mount
		}
		fields = append(fields,
			formField{key: "mode", label: "storage mode", kind: formEnum, options: []string{"bundled", "external"}, value: origMode},
			formField{key: "upstream", label: "upstream", kind: formText, optional: true, value: curSrc,
				placeholder: "~/path, github://owner/repo/path, https://..., or empty to clear",
				validate: func(v string) error {
					s := strings.TrimSpace(v)
					if s == "" || strings.EqualFold(s, "clear") || strings.EqualFold(s, "none") {
						return nil
					}
					_, err := skill.ValidateUpstreamAccess(s)
					return err
				}},
			formField{key: "mount", label: "upstream mount", kind: formText, optional: true, value: curMount,
				placeholder: "references/<id> (default) or '.' for root",
				validate: func(v string) error {
					if strings.TrimSpace(v) == "" {
						return nil
					}
					_, err := storage.ValidateSkillUpstreamMount(v)
					return err
				}},
		)
	}
	t.form = newForm("edit skill · "+entry.ID, fields...)
	t.form.SetSize(t.width, t.height)
	editID := entry.ID
	t.formSubmit = func(values map[string]string) tea.Cmd {
		return t.submitEdit(editID, origMode, values, multiUp)
	}
	return t, nil
}

func (t *skillTab) submitEdit(id, origMode string, values map[string]string, multiUp bool) tea.Cmd {
	grp := strings.TrimSpace(values["group"])
	desc := values["description"]
	opts := skill.EditOptions{
		ID:          id,
		Group:       &grp,
		Description: &desc,
		Fetch:       t.fetchOptions(),
	}
	if !multiUp {
		upRaw := strings.TrimSpace(values["upstream"])
		if strings.EqualFold(upRaw, "clear") || strings.EqualFold(upRaw, "none") {
			upRaw = ""
		}
		opts.UpstreamSet = true
		opts.Upstream = upRaw
		opts.UpstreamMount = strings.TrimSpace(values["mount"])
		if mode := strings.TrimSpace(values["mode"]); mode != "" && mode != origMode {
			opts.StorageModeSet = true
			opts.StorageMode = mode
		}
	}
	mgrs := t.mgr
	return func() tea.Msg {
		if mgrs.Skill == nil {
			return skillReloadMsg{toast: "skill manager unavailable", warn: true}
		}
		entry, err := mgrs.Skill.Edit(opts)
		if err != nil {
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, false, "edit failed")
			return skillReloadMsg{toast: err.Error(), warn: true, id: id}
		}
		recordAudit(mgrs, session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "edit")
		return skillReloadMsg{toast: "updated " + id, id: id}
	}
}

func (t *skillTab) enterUpstreams() (Tab, tea.Cmd) {
	entry := t.currentEntry()
	if entry == nil {
		return t, warnToast("no skill selected")
	}
	t.upstreamsID = entry.ID
	t.upstreamsList = entry.EffectiveUpstreams()
	t.upstreamsIndex = 0
	t.mode = skillModeUpstreams
	return t, nil
}

func (t *skillTab) handleUpstreamsKey(key string) (Tab, tea.Cmd) {
	switch key {
	case "esc", "q":
		t.cancelMode()
		return t, nil
	case "up", "k":
		if len(t.upstreamsList) > 0 {
			t.upstreamsIndex = clamp(t.upstreamsIndex-1, 0, len(t.upstreamsList)-1)
		}
		return t, nil
	case "down", "j":
		if len(t.upstreamsList) > 0 {
			t.upstreamsIndex = clamp(t.upstreamsIndex+1, 0, len(t.upstreamsList)-1)
		}
		return t, nil
	case "n", "a":
		id := t.upstreamsID
		t.cancelMode()
		return t.enterUpstreamAddForm(id)
	case "e":
		if t.upstreamsIndex < 0 || t.upstreamsIndex >= len(t.upstreamsList) {
			return t, warnToast("no upstream selected")
		}
		id := t.upstreamsID
		u := t.upstreamsList[t.upstreamsIndex]
		t.cancelMode()
		return t.enterUpstreamEditForm(id, u)
	case "d":
		if t.upstreamsIndex < 0 || t.upstreamsIndex >= len(t.upstreamsList) {
			return t, warnToast("no upstream selected")
		}
		id := t.upstreamsID
		u := t.upstreamsList[t.upstreamsIndex]
		t.cancelMode()
		mgrs := t.mgr
		return t, func() tea.Msg {
			entry, err := mgrs.Skill.RemoveUpstream(id, u.Name)
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, false, "upstream remove failed")
				return skillReloadMsg{toast: err.Error(), warn: true, id: id}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "upstream remove "+u.Name)
			return skillReloadMsg{toast: fmt.Sprintf("unbound %s from %s", u.Name, id), id: id}
		}
	case "c":
		if t.upstreamsIndex < 0 || t.upstreamsIndex >= len(t.upstreamsList) {
			return t, warnToast("no upstream selected")
		}
		u := t.upstreamsList[t.upstreamsIndex]
		t.cancelMode()
		return t.triggerCheckUpstream(false, false, []string{u.Name})
	case "p":
		if t.upstreamsIndex < 0 || t.upstreamsIndex >= len(t.upstreamsList) {
			return t, warnToast("no upstream selected")
		}
		u := t.upstreamsList[t.upstreamsIndex]
		t.cancelMode()
		return t.triggerCheckUpstream(false, true, []string{u.Name})
	}
	return t, nil
}

func (t *skillTab) enterUpstreamAddForm(id string) (Tab, tea.Cmd) {
	t.form = newForm("add upstream · "+id,
		formField{key: "name", label: "name", kind: formText, placeholder: "e.g. transit",
			validate: func(v string) error {
				_, err := storage.ValidateSkillUpstreamName(v)
				return err
			}},
		formField{key: "source", label: "source", kind: formText, placeholder: "~/path, github://owner/repo/path, https://..., or skillhub://host/ns/slug",
			validate: func(v string) error {
				s, err := skill.ValidateUpstreamAccess(v)
				if err != nil {
					return err
				}
				if s == "" {
					return fmt.Errorf("source is required")
				}
				return nil
			}},
		formField{key: "mount", label: "mount", kind: formText, optional: true, placeholder: "references/<name> (default) or '.' for root",
			validate: func(v string) error {
				if strings.TrimSpace(v) == "" {
					return nil
				}
				_, err := storage.ValidateSkillUpstreamMount(v)
				return err
			}},
		formField{key: "auth", label: "auth", kind: formText, optional: true, placeholder: "{{env:group:key}}, {{text:group:key}}, or env:VAR",
			validate: func(v string) error {
				_, err := storage.ValidateSkillUpstreamAuth(v)
				return err
			}},
		formField{key: "auth_header", label: "auth header", kind: formText, optional: true, placeholder: "default: Authorization (Bearer); e.g. X-API-Key",
			validate: func(v string) error {
				_, err := storage.ValidateSkillUpstreamAuthHeader(v)
				return err
			}},
	)
	t.form.SetSize(t.width, t.height)
	mgrs := t.mgr
	t.formSubmit = func(values map[string]string) tea.Cmd {
		spec := storage.SkillUpstream{
			Name:       strings.TrimSpace(values["name"]),
			Source:     strings.TrimSpace(values["source"]),
			Mount:      strings.TrimSpace(values["mount"]),
			Auth:       strings.TrimSpace(values["auth"]),
			AuthHeader: strings.TrimSpace(values["auth_header"]),
		}
		return func() tea.Msg {
			entry, err := mgrs.Skill.AddUpstream(id, spec)
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, false, "upstream add failed")
				return skillReloadMsg{toast: err.Error(), warn: true, id: id}
			}
			bound, _ := entry.FindUpstream(spec.Name)
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "upstream add "+bound.Name)
			return skillReloadMsg{toast: fmt.Sprintf("bound %s [%s] to %s", bound.Name, bound.Mount, id), id: id}
		}
	}
	return t, nil
}

func (t *skillTab) enterUpstreamEditForm(id string, u storage.SkillUpstream) (Tab, tea.Cmd) {
	t.form = newForm("edit upstream · "+id+"/"+u.Name,
		formField{key: "source", label: "source", kind: formText, value: u.Source,
			validate: func(v string) error {
				s, err := skill.ValidateUpstreamAccess(v)
				if err != nil {
					return err
				}
				if s == "" {
					return fmt.Errorf("source is required")
				}
				return nil
			}},
		formField{key: "mount", label: "mount", kind: formText, value: u.Mount,
			validate: func(v string) error {
				_, err := storage.ValidateSkillUpstreamMount(v)
				return err
			}},
		formField{key: "auth", label: "auth", kind: formText, optional: true, value: u.Auth, placeholder: "{{env:group:key}}, {{text:group:key}}, or env:VAR (blank to clear)",
			validate: func(v string) error {
				_, err := storage.ValidateSkillUpstreamAuth(v)
				return err
			}},
		formField{key: "auth_header", label: "auth header", kind: formText, optional: true, value: u.AuthHeader, placeholder: "default: Authorization (Bearer); e.g. X-API-Key",
			validate: func(v string) error {
				_, err := storage.ValidateSkillUpstreamAuthHeader(v)
				return err
			}},
	)
	t.form.SetSize(t.width, t.height)
	mgrs := t.mgr
	upName := u.Name
	t.formSubmit = func(values map[string]string) tea.Cmd {
		src := strings.TrimSpace(values["source"])
		mnt := strings.TrimSpace(values["mount"])
		auth := strings.TrimSpace(values["auth"])
		authHdr := strings.TrimSpace(values["auth_header"])
		if auth == "" {
			authHdr = ""
		}
		return func() tea.Msg {
			entry, err := mgrs.Skill.EditUpstreamWithOptions(id, upName, skill.EditUpstreamOptions{
				Source:     &src,
				Mount:      &mnt,
				Auth:       &auth,
				AuthHeader: &authHdr,
			})
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, false, "upstream edit failed")
				return skillReloadMsg{toast: err.Error(), warn: true, id: id}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "upstream edit "+upName)
			return skillReloadMsg{toast: fmt.Sprintf("updated upstream %s on %s", upName, id), id: id}
		}
	}
	return t, nil
}

func (t *skillTab) triggerCheckUpstream(all bool, forPull bool, filter []string) (Tab, tea.Cmd) {
	if t.mgr.Skill == nil {
		return t, warnToast("skill manager unavailable")
	}
	var ids []string
	if all {
		for _, e := range t.entries {
			if e.HasUpstreams() {
				ids = append(ids, e.ID)
			}
		}
		if len(ids) == 0 {
			return t, warnToast("no skills with upstream configured")
		}
	} else {
		entry := t.currentEntry()
		if entry == nil {
			return t, warnToast("no skill selected")
		}
		if !entry.HasUpstreams() {
			return t, warnToast(entry.ID + " has no upstream (press m to bind)")
		}
		ids = []string{entry.ID}
	}
	mgrs := t.mgr
	fetchOpts := t.fetchOptions()
	if fetchOpts.Cache == nil {
		fetchOpts.Cache = skill.NewUpstreamFetchCache()
	}
	return t, func() tea.Msg {
		results := make([]*skill.UpstreamCheckResult, 0, len(ids))
		for _, id := range ids {
			res, err := mgrs.Skill.CheckUpstreamWithOptions(context.Background(), id, skill.CheckOptions{
				Fetch:     fetchOpts,
				Upstreams: filter,
			})
			if err != nil {
				results = append(results, &skill.UpstreamCheckResult{
					ID:     id,
					Status: skill.UpstreamError,
					Error:  err.Error(),
				})
				continue
			}
			results = append(results, res)
		}
		return skillUpstreamCheckedMsg{
			results: results,
			single:  !all,
			forPull: forPull,
			filter:  filter,
		}
	}
}

func (t *skillTab) handleUpstreamChecked(msg skillUpstreamCheckedMsg) (Tab, tea.Cmd) {
	if msg.err != nil {
		return t, warnToast(msg.err.Error())
	}
	if t.upstreamStatus == nil {
		t.upstreamStatus = map[string]*skill.UpstreamCheckResult{}
	}
	if len(msg.filter) == 0 {
		for _, r := range msg.results {
			t.upstreamStatus[r.ID] = r
		}
	}
	if msg.forPull && len(msg.results) == 1 {
		r := msg.results[0]
		if r.HasActionableUpdates(true) {
			t.pullPlan = r
			t.pullFilter = msg.filter
			t.pendingID = r.ID
			t.mode = skillModePullPlan
			return t, nil
		}
		switch r.Status {
		case skill.UpstreamUpToDate:
			return t, okToast(r.ID + " is up-to-date with upstream")
		case skill.UpstreamMissing:
			return t, warnToast(r.ID + " upstream missing: " + r.Error)
		case skill.UpstreamNoUpstream:
			return t, warnToast(r.ID + " has no upstream configured")
		default:
			return t, warnToast(r.ID + " upstream error: " + r.Error)
		}
	}
	if msg.single && len(msg.results) == 1 {
		r := msg.results[0]
		switch r.Status {
		case skill.UpstreamUpToDate:
			return t, okToast(r.ID + ": up-to-date")
		case skill.UpstreamOutdated:
			cur := r.CurrentVersion
			if cur == "" {
				cur = "(unversioned)"
			}
			return t, warnToast(fmt.Sprintf("%s: outdated (%s -> %s, %s; press p to pull)", r.ID, cur, r.NextVersion, r.ChangeSummary()))
		case skill.UpstreamConflict:
			return t, warnToast(fmt.Sprintf("%s: conflict on locally modified mount (%s; press p then F to force)", r.ID, r.ChangeSummary()))
		case skill.UpstreamMissing:
			return t, warnToast(r.ID + ": upstream missing")
		default:
			return t, warnToast(r.ID + ": " + r.Error)
		}
	}
	var okN, outN, confN, missN, errN int
	for _, r := range msg.results {
		switch r.Status {
		case skill.UpstreamUpToDate:
			okN++
		case skill.UpstreamOutdated:
			outN++
		case skill.UpstreamConflict:
			confN++
		case skill.UpstreamMissing:
			missN++
		case skill.UpstreamError:
			errN++
		}
	}
	summary := fmt.Sprintf("upstream: %d up-to-date, %d outdated, %d conflict, %d missing, %d error", okN, outN, confN, missN, errN)
	if outN > 0 || confN > 0 || errN > 0 || missN > 0 {
		return t, warnToast(summary)
	}
	return t, okToast(summary)
}

func (t *skillTab) handlePullPlanKey(key string) (Tab, tea.Cmd) {
	switch key {
	case "esc", "n":
		t.cancelMode()
		return t, nil
	case "enter", "y", "F":
		force := key == "F"
		plan := t.pullPlan
		filter := t.pullFilter
		if plan == nil {
			t.cancelMode()
			return t, nil
		}
		if !force && !plan.HasActionableUpdates(false) {
			return t, warnToast("all updates have local conflicts; press F to force overwrite or esc to cancel")
		}
		t.cancelMode()
		mgrs := t.mgr
		fetchOpts := t.fetchOptions()
		return t, func() tea.Msg {
			res, err := mgrs.Skill.PullUpstream(context.Background(), plan.ID, skill.PullOptions{
				Fetch:     fetchOpts,
				Upstreams: filter,
				Force:     force,
				Prepared:  plan,
			})
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+plan.ID, false, "pull failed")
				return skillReloadMsg{toast: err.Error(), warn: true, id: plan.ID}
			}
			if !res.Updated {
				return skillReloadMsg{toast: plan.ID + " already up-to-date", id: plan.ID}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+res.Group+":"+res.ID+"@"+res.NewVersion, true, "pull")
			prev := res.PreviousVersion
			if prev == "" {
				prev = "(unversioned)"
			}
			return skillReloadMsg{
				toast: fmt.Sprintf("pulled %s: %s -> %s (%s)", res.ID, prev, res.NewVersion, res.ChangeSummary()),
				id:    res.ID,
			}
		}
	}
	return t, nil
}

func (t *skillTab) enterDelete() (Tab, tea.Cmd) {
	id := t.currentID()
	if id == "" {
		return t, warnToast("no skill selected")
	}
	t.pendingID = id
	t.mode = skillModeDelete
	return t, nil
}

func (t *skillTab) handleDeleteKey(key string) (Tab, tea.Cmd) {
	switch key {
	case "esc", "n":
		t.mode = skillModeNormal
		t.pendingID = ""
		return t, nil
	case "enter", "y":
		id := t.pendingID
		t.mode = skillModeNormal
		t.pendingID = ""
		mgrs := t.mgr
		return t, func() tea.Msg {
			if err := mgrs.Skill.Remove(id); err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, false, "delete failed")
				return skillReloadMsg{toast: err.Error(), warn: true}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, true, "delete")
			return skillReloadMsg{toast: "removed " + id + " from vault (local applies kept)"}
		}
	}
	return t, nil
}

func (t *skillTab) openDetail() (Tab, tea.Cmd) {
	id := t.currentID()
	if id == "" {
		return t, warnToast("no skill selected")
	}
	detail, err := t.mgr.Skill.ShowVersionWithFetchOptions(id, "", t.fetchOptions())
	if err != nil {
		return t, warnToast(err.Error())
	}
	lines := []string{
		"id: " + detail.Entry.ID,
		"group: " + detail.Entry.NormalizedGroup(),
		"storage mode: " + detail.Entry.NormalizedStorageMode(),
	}
	if len(detail.ExtraGroups) > 0 {
		lines = append(lines, "extra groups: "+strings.Join(detail.ExtraGroups, ", "))
	}
	if detail.DisplayVersion != "" {
		lines = append(lines, "version: "+detail.DisplayVersion+" (active)")
	}
	lines = append(lines, "description: "+detail.Entry.Description)
	if detail.Entry.IsExternal() {
		if up, ok := detail.Entry.ExternalUpstream(); ok {
			if up.LastSyncedFingerprint != "" {
				lines = append(lines, "pinned fingerprint: "+up.LastSyncedFingerprint)
			}
			lines = append(lines, "pinned sha256: "+up.LastSyncedSHA256)
		}
		lines = append(lines, fmt.Sprintf("content: %d files, %d bytes (external pointer; not in vault)", detail.Entry.ExternalFiles, detail.Entry.ExternalSize))
		cacheStatus := "miss"
		if detail.Cached {
			cacheStatus = "hit"
		}
		if detail.CacheDir != "" {
			lines = append(lines, fmt.Sprintf("local cache: %s (%s)", detail.CacheDir, cacheStatus))
		}
	} else {
		archiveLine := fmt.Sprintf("archive: %d bytes", detail.ArchiveSize)
		if detail.Compressed {
			archiveLine = fmt.Sprintf("archive: %d bytes (gzip, %d bytes uncompressed)", detail.ArchiveSize, detail.UncompressedSize)
		}
		lines = append(lines, archiveLine)
	}
	if ups := detail.Entry.EffectiveUpstreams(); len(ups) > 0 {
		lines = append(lines, fmt.Sprintf("upstreams (%d):", len(ups)))
		stMap := map[string]skill.UpstreamItemCheckResult{}
		if st, ok := t.upstreamStatus[detail.Entry.ID]; ok && st != nil {
			for _, it := range st.Upstreams {
				stMap[it.Name] = it
			}
		}
		for _, u := range ups {
			uLine := fmt.Sprintf("  - %s [%s] <- %s", u.Name, u.Mount, u.Source)
			if u.Auth != "" {
				if u.AuthHeader != "" {
					uLine += fmt.Sprintf(" [auth: %s=%s]", u.AuthHeader, u.Auth)
				} else {
					uLine += fmt.Sprintf(" [auth: %s]", u.Auth)
				}
			}
			if u.LastSyncedVersion != "" {
				uLine += " (synced: " + u.LastSyncedVersion + ")"
			}
			if it, ok := stMap[u.Name]; ok {
				uLine += " [" + string(it.Status) + "]"
			}
			lines = append(lines, uLine)
		}
	}
	if len(detail.Entry.Versions) > 0 {
		lines = append(lines, fmt.Sprintf("versions (%d):", len(detail.Entry.Versions)))
		for i := len(detail.Entry.Versions) - 1; i >= 0; i-- {
			v := detail.Entry.Versions[i]
			mark := " "
			if v.Version == detail.Entry.CurrentVersion {
				mark = "*"
			}
			line := fmt.Sprintf("  %s %s (%d B, %s)", mark, v.Version, v.Size, v.CreatedAt.Format("2006-01-02 15:04"))
			if v.Note != "" {
				line += " — " + v.Note
			}
			lines = append(lines, line)
		}
	}
	if detail.Entry.IsExternal() && !detail.Cached {
		lines = append(lines, "files: (not cached locally; press 'a' to apply and fetch)")
	} else {
		lines = append(lines, "files:")
		for _, e := range detail.Entries {
			kind := "file"
			if e.Dir {
				kind = "dir"
			}
			lines = append(lines, fmt.Sprintf("  %s %s (%d)", kind, e.Path, e.Size))
		}
	}
	t.detail = newDetailOverlay("Skill "+id, lines)
	t.detail.SetSize(t.width, t.height)
	return t, nil
}

func (t *skillTab) enterVersions() (Tab, tea.Cmd) {
	id := t.currentID()
	if id == "" {
		return t, warnToast("no skill selected")
	}
	if e := t.currentEntry(); e != nil && e.IsExternal() {
		return t, warnToast("external skill has no archive versions (pinned via upstream)")
	}
	versions, active, err := t.mgr.Skill.ListVersions(id)
	if err != nil {
		return t, warnToast(err.Error())
	}
	if len(versions) == 0 {
		return t, warnToast("skill has no version snapshots")
	}
	// 最新版本置顶，方便浏览与切换。
	reversed := make([]storage.SkillVersion, 0, len(versions))
	for i := len(versions) - 1; i >= 0; i-- {
		reversed = append(reversed, versions[i])
	}
	t.versionsID = id
	t.versionsActive = active
	t.versionsList = reversed
	t.versionsIndex = 0
	for i, v := range reversed {
		if v.Version == active {
			t.versionsIndex = i
			break
		}
	}
	t.mode = skillModeVersions
	return t, nil
}

func (t *skillTab) handleVersionsKey(key string) (Tab, tea.Cmd) {
	switch key {
	case "esc", "q":
		t.cancelMode()
		return t, nil
	case "up", "k":
		if len(t.versionsList) > 0 {
			t.versionsIndex = clamp(t.versionsIndex-1, 0, len(t.versionsList)-1)
		}
		return t, nil
	case "down", "j":
		if len(t.versionsList) > 0 {
			t.versionsIndex = clamp(t.versionsIndex+1, 0, len(t.versionsList)-1)
		}
		return t, nil
	case "enter", "u":
		if t.versionsIndex < 0 || t.versionsIndex >= len(t.versionsList) {
			return t, nil
		}
		id := t.versionsID
		ver := t.versionsList[t.versionsIndex].Version
		mgrs := t.mgr
		t.cancelMode()
		return t, func() tea.Msg {
			entry, err := mgrs.Skill.UseVersion(id, ver)
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+id+"@"+ver, false, "version use failed")
				return skillReloadMsg{toast: err.Error(), warn: true, id: id}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id+"@"+ver, true, "version use")
			return skillReloadMsg{toast: fmt.Sprintf("switched %s to %s", id, ver), id: id}
		}
	case "x":
		if t.versionsIndex < 0 || t.versionsIndex >= len(t.versionsList) {
			return t, nil
		}
		ver := t.versionsList[t.versionsIndex].Version
		t.cancelMode()
		return t.enterPlanForVersion("apply", false, ver)
	case "d":
		if t.versionsIndex < 0 || t.versionsIndex >= len(t.versionsList) {
			return t, nil
		}
		id := t.versionsID
		ver := t.versionsList[t.versionsIndex].Version
		mgrs := t.mgr
		return t, func() tea.Msg {
			entry, err := mgrs.Skill.RemoveVersion(id, ver)
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+id+"@"+ver, false, "version remove failed")
				return skillReloadMsg{toast: err.Error(), warn: true, id: id}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id+"@"+ver, true, "version remove")
			return skillReloadMsg{toast: fmt.Sprintf("removed %s@%s", id, ver), id: id}
		}
	case "p":
		id := t.versionsID
		if id == "" {
			return t, nil
		}
		mgrs := t.mgr
		keep := skill.DefaultKeepVersions
		return t, func() tea.Msg {
			res, err := mgrs.Skill.PruneVersions(skill.PruneVersionsOptions{
				IDs:  []string{id},
				Keep: keep,
			})
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, false, "version prune failed")
				return skillReloadMsg{toast: err.Error(), warn: true, id: id}
			}
			if res.TotalRemoved == 0 {
				return skillReloadMsg{toast: fmt.Sprintf("%s has <= %d versions; nothing to prune", id, keep), id: id}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+id, true, fmt.Sprintf("version prune keep=%d removed=%d", keep, res.TotalRemoved))
			return skillReloadMsg{toast: fmt.Sprintf("pruned %d old version(s) of %s (kept %d)", res.TotalRemoved, id, keep), id: id}
		}
	}
	return t, nil
}

func (t *skillTab) enterAddGroupForm() (Tab, tea.Cmd) {
	t.form = newForm("new skill group",
		formField{key: "name", label: "name", kind: formText, placeholder: "e.g. work",
			validate: func(v string) error {
				trimmed := strings.TrimSpace(v)
				if trimmed == "" {
					return fmt.Errorf("group name is required")
				}
				_, err := storage.ValidateSkillGroup(trimmed)
				return err
			}},
		formField{key: "description", label: "description", kind: formText, placeholder: "required",
			validate: func(v string) error {
				if strings.TrimSpace(v) == "" {
					return fmt.Errorf("description is required")
				}
				_, err := storage.ValidateDescription(v, true)
				return err
			}},
		formField{key: "default_install", label: "default install", kind: formEnum,
			options: []string{"inherit", "true", "false"}, value: "inherit"},
		formField{key: "scope", label: "install scope", kind: formEnum,
			options: []string{"inherit", storage.SkillScopeGlobal, storage.SkillScopeProject}, value: "inherit"},
		formField{key: "install_path", label: "install path", kind: formText, optional: true,
			placeholder: "~/dir (project only)",
			visible:     func(vals map[string]string) bool { return vals["scope"] == storage.SkillScopeProject },
			validate: func(v string) error {
				if strings.TrimSpace(v) == "" {
					return nil
				}
				_, err := storage.ValidateSkillInstallPath(v)
				return err
			}},
		formField{key: "targets", label: "targets", kind: formEnum,
			options: []string{"inherit", "all", storage.SkillTargetAgents, storage.SkillTargetClaude}, value: "inherit"},
	)
	t.form.SetSize(t.width, t.height)
	mgrs := t.mgr
	t.formSubmit = func(values map[string]string) tea.Cmd {
		name := strings.TrimSpace(values["name"])
		desc := values["description"]
		defPtr, _ := parseSkillTriState(values["default_install"])
		scope := skillFormScope(values["scope"])
		installPath := ""
		if scope == storage.SkillScopeProject {
			installPath = strings.TrimSpace(values["install_path"])
		}
		targets := skillFormTargets(values["targets"])
		return func() tea.Msg {
			if mgrs.Skill == nil {
				return skillReloadMsg{toast: "skill manager unavailable", warn: true}
			}
			grp, err := mgrs.Skill.AddGroup(skill.GroupOptions{
				Name:           name,
				Description:    desc,
				DefaultInstall: defPtr,
				InstallScope:   scope,
				InstallPath:    installPath,
				Targets:        targets,
			})
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill-group:"+name, false, "group add failed")
				return skillReloadMsg{toast: err.Error(), warn: true}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill-group:"+grp.Name, true, "group add")
			return skillReloadMsg{toast: "added group " + grp.Name, group: grp.Name}
		}
	}
	return t, nil
}

func (t *skillTab) enterEditGroupForm(name string) (Tab, tea.Cmd) {
	if t.mgr.Skill == nil {
		return t, warnToast("skill manager unavailable")
	}
	detail, err := t.mgr.Skill.GetGroup(name)
	if err != nil {
		return t, warnToast(err.Error())
	}
	defVal := "inherit"
	if detail.Group.DefaultInstall != nil {
		if *detail.Group.DefaultInstall {
			defVal = "true"
		} else {
			defVal = "false"
		}
	}
	scopeVal := "inherit"
	if detail.Group.InstallScope != "" {
		scopeVal = detail.Group.InstallScope
	}
	targetsVal := "inherit"
	switch len(detail.Group.Targets) {
	case 2:
		targetsVal = "all"
	case 1:
		targetsVal = detail.Group.Targets[0]
	}
	t.form = newForm("edit group · "+name,
		optionalDescriptionField(detail.Group.Description),
		formField{key: "default_install", label: "default install", kind: formEnum,
			options: []string{"inherit", "true", "false"}, value: defVal},
		formField{key: "scope", label: "install scope", kind: formEnum,
			options: []string{"inherit", storage.SkillScopeGlobal, storage.SkillScopeProject}, value: scopeVal},
		formField{key: "install_path", label: "install path", kind: formText, optional: true,
			value:       detail.Group.InstallPath,
			placeholder: "~/dir (project only)",
			visible:     func(vals map[string]string) bool { return vals["scope"] == storage.SkillScopeProject },
			validate: func(v string) error {
				if strings.TrimSpace(v) == "" {
					return nil
				}
				_, err := storage.ValidateSkillInstallPath(v)
				return err
			}},
		formField{key: "targets", label: "targets", kind: formEnum,
			options: []string{"inherit", "all", storage.SkillTargetAgents, storage.SkillTargetClaude}, value: targetsVal},
	)
	t.form.SetSize(t.width, t.height)
	mgrs := t.mgr
	t.formSubmit = func(values map[string]string) tea.Cmd {
		desc := values["description"]
		defPtr, _ := parseSkillTriState(values["default_install"])
		scope := skillFormScope(values["scope"])
		installPath := ""
		if scope == storage.SkillScopeProject {
			installPath = strings.TrimSpace(values["install_path"])
		}
		targets := skillFormTargets(values["targets"])
		return func() tea.Msg {
			grp, err := mgrs.Skill.EditGroup(skill.GroupEditOptions{
				Name:              name,
				Description:       &desc,
				DefaultInstallSet: true,
				DefaultInstall:    defPtr,
				InstallScopeSet:   true,
				InstallScope:      scope,
				InstallPathSet:    true,
				InstallPath:       installPath,
				TargetsSet:        true,
				Targets:           targets,
			})
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill-group:"+name, false, "group edit failed")
				return skillReloadMsg{toast: err.Error(), warn: true, group: name}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill-group:"+grp.Name, true, "group edit")
			return skillReloadMsg{toast: "updated group " + grp.Name, group: grp.Name}
		}
	}
	return t, nil
}

func parseSkillTriState(raw string) (*bool, bool) {
	switch raw {
	case "true":
		v := true
		return &v, true
	case "false":
		v := false
		return &v, true
	default:
		return nil, false
	}
}

func skillFormScope(raw string) string {
	if raw == storage.SkillScopeGlobal || raw == storage.SkillScopeProject {
		return raw
	}
	return ""
}

func skillFormTargets(raw string) []string {
	switch raw {
	case "all", storage.SkillTargetAgents, storage.SkillTargetClaude:
		return []string{raw}
	default:
		return nil
	}
}

func (t *skillTab) openGroupDetail(name string) (Tab, tea.Cmd) {
	if t.mgr.Skill == nil {
		return t, warnToast("skill manager unavailable")
	}
	detail, err := t.mgr.Skill.GetGroup(name)
	if err != nil {
		return t, warnToast(err.Error())
	}
	lines := []string{
		"group: " + detail.Group.Name,
		"description: " + orDash(detail.Group.Description),
	}
	if detail.Group.DefaultInstall != nil {
		lines = append(lines, fmt.Sprintf("default_install: %t", *detail.Group.DefaultInstall))
	} else {
		lines = append(lines, "default_install: inherit (false)")
	}
	if detail.Group.InstallScope != "" {
		loc := detail.Group.InstallScope
		if detail.Group.InstallScope == storage.SkillScopeProject && detail.Group.InstallPath != "" {
			loc += ":" + detail.Group.InstallPath
		}
		lines = append(lines, "install_scope: "+loc)
	} else {
		lines = append(lines, "install_scope: inherit (global)")
	}
	if len(detail.Group.Targets) > 0 {
		lines = append(lines, "targets: "+strings.Join(detail.Group.Targets, ", "))
	} else {
		lines = append(lines, "targets: inherit (agents, claude)")
	}
	lines = append(lines, fmt.Sprintf("members (%d: %d primary, %d extra):", len(detail.Members), detail.PrimaryCount, detail.ExtraCount))
	for _, m := range detail.Members {
		role := "primary"
		if !m.Primary {
			role = "extra; primary: " + m.Entry.NormalizedGroup()
		}
		label := m.Entry.ID
		if m.Entry.CurrentVersion != "" {
			label += "@" + m.Entry.CurrentVersion
		}
		lines = append(lines, fmt.Sprintf("  - %s [%s]", label, role))
	}
	t.detail = newDetailOverlay("Group "+name, lines)
	t.detail.SetSize(t.width, t.height)
	return t, nil
}

func (t *skillTab) enterDeleteGroup(name string) (Tab, tea.Cmd) {
	if name == storage.SkillDefaultGroup {
		return t, warnToast("cannot delete built-in group default")
	}
	if t.mgr.Skill == nil {
		return t, warnToast("skill manager unavailable")
	}
	detail, err := t.mgr.Skill.GetGroup(name)
	if err != nil {
		return t, warnToast(err.Error())
	}
	if detail.PrimaryCount > 0 {
		return t, warnToast(fmt.Sprintf("group %s has %d primary skill(s); move them before deleting", name, detail.PrimaryCount))
	}
	t.pendingGroup = name
	t.pendingExtraCnt = detail.ExtraCount
	t.mode = skillModeGroupDelete
	return t, nil
}

func (t *skillTab) handleGroupDeleteKey(key string) (Tab, tea.Cmd) {
	switch key {
	case "esc", "n":
		t.cancelMode()
		return t, nil
	case "enter", "y":
		name := t.pendingGroup
		t.cancelMode()
		mgrs := t.mgr
		return t, func() tea.Msg {
			if err := mgrs.Skill.DeleteGroupWithOptions(name, true); err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill-group:"+name, false, "group delete failed")
				return skillReloadMsg{toast: err.Error(), warn: true}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill-group:"+name, true, "group delete")
			return skillReloadMsg{toast: "deleted group " + name + " (skills kept)"}
		}
	}
	return t, nil
}

func (t *skillTab) enterGroupMembersPicker(groupName string) (Tab, tea.Cmd) {
	if t.mgr.Skill == nil {
		return t, warnToast("skill manager unavailable")
	}
	if len(t.entries) == 0 {
		return t, warnToast("no skills in vault")
	}
	detail, err := t.mgr.Skill.GetGroup(groupName)
	if err != nil {
		return t, warnToast(err.Error())
	}
	options := make([]string, 0, len(t.entries))
	for _, e := range t.entries {
		options = append(options, e.ID)
	}
	sort.Strings(options)
	locked := map[string]bool{}
	selected := map[string]bool{}
	for _, m := range detail.Members {
		if m.Primary {
			locked[m.Entry.ID] = true
		} else {
			selected[m.Entry.ID] = true
		}
	}
	t.pickerTitle = "members · " + groupName
	t.pickerTarget = groupName
	t.pickerOptions = options
	t.pickerLocked = locked
	t.pickerSelected = selected
	t.pickerCursor = 0
	t.mode = skillModeGroupMembers
	return t, nil
}

func (t *skillTab) enterSkillGroupsPicker() (Tab, tea.Cmd) {
	entry := t.currentEntry()
	if entry == nil {
		return t, warnToast("no skill selected")
	}
	var options []string
	for _, g := range t.groups {
		if g.isAll {
			continue
		}
		options = append(options, g.name)
	}
	if len(options) == 0 {
		return t, warnToast("no skill groups found")
	}
	locked := map[string]bool{entry.NormalizedGroup(): true}
	selected := map[string]bool{}
	for _, g := range t.extraGroups[entry.ID] {
		selected[g] = true
	}
	t.pickerTitle = "groups · " + entry.ID
	t.pickerTarget = entry.ID
	t.pickerOptions = options
	t.pickerLocked = locked
	t.pickerSelected = selected
	t.pickerCursor = 0
	t.mode = skillModeSkillGroups
	return t, nil
}

func (t *skillTab) handlePickerKey(key string) (Tab, tea.Cmd) {
	switch key {
	case "esc", "q":
		t.cancelMode()
		return t, nil
	case "up", "k":
		if len(t.pickerOptions) > 0 {
			t.pickerCursor = clamp(t.pickerCursor-1, 0, len(t.pickerOptions)-1)
		}
		return t, nil
	case "down", "j":
		if len(t.pickerOptions) > 0 {
			t.pickerCursor = clamp(t.pickerCursor+1, 0, len(t.pickerOptions)-1)
		}
		return t, nil
	case " ":
		if t.pickerCursor < 0 || t.pickerCursor >= len(t.pickerOptions) {
			return t, nil
		}
		opt := t.pickerOptions[t.pickerCursor]
		if t.pickerLocked[opt] {
			if t.mode == skillModeGroupMembers {
				return t, warnToast(opt + " is primary in this group (use skill edit to move primary group)")
			}
			return t, warnToast(opt + " is primary group for this skill")
		}
		t.pickerSelected[opt] = !t.pickerSelected[opt]
		return t, nil
	case "a":
		allChecked := true
		hasToggleable := false
		for _, opt := range t.pickerOptions {
			if t.pickerLocked[opt] {
				continue
			}
			hasToggleable = true
			if !t.pickerSelected[opt] {
				allChecked = false
				break
			}
		}
		if !hasToggleable {
			return t, nil
		}
		next := !allChecked
		for _, opt := range t.pickerOptions {
			if !t.pickerLocked[opt] {
				t.pickerSelected[opt] = next
			}
		}
		return t, nil
	case "enter":
		var chosen []string
		for _, opt := range t.pickerOptions {
			if !t.pickerLocked[opt] && t.pickerSelected[opt] {
				chosen = append(chosen, opt)
			}
		}
		mode := t.mode
		target := t.pickerTarget
		mgrs := t.mgr
		t.cancelMode()
		if mode == skillModeGroupMembers {
			return t, func() tea.Msg {
				grp, err := mgrs.Skill.SetGroupMembers(target, chosen)
				if err != nil {
					recordAudit(mgrs, session.AuditOpSkill, "skill-group:"+target, false, "group members failed")
					return skillReloadMsg{toast: err.Error(), warn: true, group: target}
				}
				recordAudit(mgrs, session.AuditOpSkill, "skill-group:"+grp.Name, true, fmt.Sprintf("group members %d", len(grp.Skills)))
				return skillReloadMsg{toast: fmt.Sprintf("updated %s extra members (%d)", grp.Name, len(grp.Skills)), group: grp.Name}
			}
		}
		return t, func() tea.Msg {
			extra, err := mgrs.Skill.SetSkillExtraGroups(target, chosen)
			if err != nil {
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+target, false, "set extra groups failed")
				return skillReloadMsg{toast: err.Error(), warn: true, id: target}
			}
			recordAudit(mgrs, session.AuditOpSkill, "skill:"+target, true, fmt.Sprintf("extra groups %d", len(extra)))
			return skillReloadMsg{toast: fmt.Sprintf("updated %s custom groups (%d)", target, len(extra)), id: target}
		}
	}
	return t, nil
}

func (t *skillTab) enterPlan(kind string, all bool) (Tab, tea.Cmd) {
	return t.enterPlanForVersion(kind, all, "")
}

func (t *skillTab) enterPlanForVersion(kind string, all bool, version string) (Tab, tea.Cmd) {
	id := t.currentID()
	if id == "" {
		return t, warnToast("no skill selected")
	}
	roots := t.selectedRoots(all)
	applier, err := t.applier(roots)
	if err != nil {
		return t, warnToast(err.Error())
	}
	switch kind {
	case "apply":
		entry, err := t.mgr.Skill.Get(id)
		if err != nil {
			return t, warnToast(err.Error())
		}
		if entry.IsExternal() {
			if version != "" {
				return t, warnToast("external skill does not support @version snapshots")
			}
			up, _ := entry.ExternalUpstream()
			if cacheDir, ok := t.mgr.Skill.LookupExternalCacheDir(*entry, t.fetchOptions()); ok {
				items, perr := applier.PlanDirWithOptions(id, cacheDir, up.LastSyncedSHA256, skill.ApplyOptions{
					ExtraInfo: entry.ExtraInfo,
					Version:   up.LastSyncedVersion,
				})
				if perr != nil {
					return t, warnToast(perr.Error())
				}
				t.planKind = kind
				t.planAll = all
				t.planGroup = ""
				t.planVersion = ""
				t.planItems = items
				t.planEntries = []skillPlanEntry{{
					ID:         id,
					Version:    up.LastSyncedVersion,
					ExtraInfo:  entry.ExtraInfo,
					IsExternal: true,
					Upstream:   up.Source,
					CacheDir:   cacheDir,
					SHA256:     up.LastSyncedSHA256,
					Items:      items,
				}}
				t.pendingID = id
				t.mode = skillModePlan
				return t, nil
			}
			// 未命中本地缓存：异步拉取外部内容再打开计划页，避免卡死 TUI 主循环。
			mgrs := t.mgr
			fetchOpts := t.fetchOptions()
			return t, tea.Batch(
				okToast("fetching external skill "+id+"..."),
				func() tea.Msg {
					ent, dir, cerr := mgrs.Skill.EnsureExternalCached(context.Background(), id, fetchOpts)
					if cerr != nil {
						return skillPlanReadyMsg{err: cerr.Error()}
					}
					u, _ := ent.ExternalUpstream()
					items, perr := applier.PlanDirWithOptions(id, dir, u.LastSyncedSHA256, skill.ApplyOptions{
						ExtraInfo: ent.ExtraInfo,
						Version:   u.LastSyncedVersion,
					})
					if perr != nil {
						return skillPlanReadyMsg{err: perr.Error()}
					}
					return skillPlanReadyMsg{
						kind:      kind,
						all:       all,
						pendingID: id,
						planItems: items,
						planEntries: []skillPlanEntry{{
							ID:         id,
							Version:    u.LastSyncedVersion,
							ExtraInfo:  ent.ExtraInfo,
							IsExternal: true,
							Upstream:   u.Source,
							CacheDir:   dir,
							SHA256:     u.LastSyncedSHA256,
							Items:      items,
						}},
					}
				},
			)
		}
		_, archive, resolvedVer, err := t.mgr.Skill.ArchiveVersion(id, version)
		if err != nil {
			return t, warnToast(err.Error())
		}
		items, err := applier.PlanWithOptions(id, archive, skill.ApplyOptions{
			ExtraInfo: entry.ExtraInfo,
			Version:   resolvedVer,
		})
		if err != nil {
			return t, warnToast(err.Error())
		}
		t.planKind = kind
		t.planAll = all
		t.planGroup = ""
		t.planVersion = version
		t.planItems = items
		t.planEntries = []skillPlanEntry{{ID: id, Version: resolvedVer, ExtraInfo: entry.ExtraInfo, Items: items}}
		t.pendingID = id
		t.mode = skillModePlan
		return t, nil
	case "unapply":
		items := applier.UnapplyPlan(id)
		t.planKind = kind
		t.planAll = all
		t.planGroup = ""
		t.planVersion = version
		t.planItems = items
		t.planEntries = []skillPlanEntry{{ID: id, Version: version, Items: items}}
		t.pendingID = id
		t.mode = skillModePlan
		return t, nil
	default:
		return t, warnToast("unknown plan kind")
	}
}

func (t *skillTab) enterGroupPlan(kind string, all bool, groupName string) (Tab, tea.Cmd) {
	if t.mgr.Skill == nil {
		return t, warnToast("skill manager unavailable")
	}
	detail, err := t.mgr.Skill.GetGroup(groupName)
	if err != nil {
		return t, warnToast(err.Error())
	}
	if len(detail.Members) == 0 {
		return t, warnToast("group " + groupName + " has no skills")
	}
	roots := t.selectedRoots(all)
	applier, err := t.applier(roots)
	if err != nil {
		return t, warnToast(err.Error())
	}
	// 检查整组 apply 是否有未缓存的 external skill；若有则异步准备整个组计划。
	if kind == "apply" {
		fetchOpts := t.fetchOptions()
		needAsync := false
		for _, m := range detail.Members {
			if m.Entry.IsExternal() {
				if _, ok := t.mgr.Skill.LookupExternalCacheDir(m.Entry, fetchOpts); !ok {
					needAsync = true
					break
				}
			}
		}
		if needAsync {
			mgrs := t.mgr
			members := append([]skill.GroupMember(nil), detail.Members...)
			return t, tea.Batch(
				okToast("fetching external skills in group "+groupName+"..."),
				func() tea.Msg {
					batchOpts := fetchOpts
					batchOpts.Cache = skill.NewUpstreamFetchCache()
					planEntries := make([]skillPlanEntry, 0, len(members))
					var flatItems []skill.PlanItem
					for _, m := range members {
						pe, items, perr := buildTUIApplyPlanEntry(context.Background(), mgrs.Skill, applier, m.Entry, batchOpts)
						if perr != nil {
							return skillPlanReadyMsg{err: perr.Error()}
						}
						planEntries = append(planEntries, pe)
						flatItems = append(flatItems, items...)
					}
					return skillPlanReadyMsg{
						kind:        kind,
						all:         all,
						group:       groupName,
						planItems:   flatItems,
						planEntries: planEntries,
					}
				},
			)
		}
	}
	planEntries := make([]skillPlanEntry, 0, len(detail.Members))
	var flatItems []skill.PlanItem
	batchOpts := t.fetchOptions()
	for _, m := range detail.Members {
		switch kind {
		case "apply":
			pe, items, perr := buildTUIApplyPlanEntry(context.Background(), t.mgr.Skill, applier, m.Entry, batchOpts)
			if perr != nil {
				return t, warnToast(perr.Error())
			}
			planEntries = append(planEntries, pe)
			flatItems = append(flatItems, items...)
		case "unapply":
			items := applier.UnapplyPlan(m.Entry.ID)
			planEntries = append(planEntries, skillPlanEntry{
				ID:        m.Entry.ID,
				ExtraInfo: m.Entry.ExtraInfo,
				Items:     items,
			})
			flatItems = append(flatItems, items...)
		default:
			return t, warnToast("unknown plan kind")
		}
	}
	t.planKind = kind
	t.planAll = all
	t.planGroup = groupName
	t.planVersion = ""
	t.planItems = flatItems
	t.planEntries = planEntries
	t.pendingID = ""
	t.mode = skillModePlan
	return t, nil
}

func buildTUIApplyPlanEntry(ctx context.Context, mgr *skill.Manager, applier *skill.Applier, entry storage.SkillEntry, fetchOpts skill.FetchOptions) (skillPlanEntry, []skill.PlanItem, error) {
	if entry.IsExternal() {
		ent, dir, err := mgr.EnsureExternalCached(ctx, entry.ID, fetchOpts)
		if err != nil {
			return skillPlanEntry{}, nil, err
		}
		up, _ := ent.ExternalUpstream()
		items, err := applier.PlanDirWithOptions(ent.ID, dir, up.LastSyncedSHA256, skill.ApplyOptions{
			ExtraInfo: ent.ExtraInfo,
			Version:   up.LastSyncedVersion,
		})
		if err != nil {
			return skillPlanEntry{}, nil, err
		}
		return skillPlanEntry{
			ID:         ent.ID,
			Version:    up.LastSyncedVersion,
			ExtraInfo:  ent.ExtraInfo,
			IsExternal: true,
			Upstream:   up.Source,
			CacheDir:   dir,
			SHA256:     up.LastSyncedSHA256,
			Items:      items,
		}, items, nil
	}
	ent, archive, resolvedVer, err := mgr.ArchiveVersion(entry.ID, "")
	if err != nil {
		return skillPlanEntry{}, nil, err
	}
	items, err := applier.PlanWithOptions(ent.ID, archive, skill.ApplyOptions{
		ExtraInfo: ent.ExtraInfo,
		Version:   resolvedVer,
	})
	if err != nil {
		return skillPlanEntry{}, nil, err
	}
	return skillPlanEntry{
		ID:        ent.ID,
		Version:   resolvedVer,
		ExtraInfo: ent.ExtraInfo,
		Items:     items,
	}, items, nil
}

func (t *skillTab) handlePlanKey(key string) (Tab, tea.Cmd) {
	switch key {
	case "esc", "n":
		t.cancelMode()
		return t, nil
	case "enter", "y":
		return t, t.executePlan()
	}
	return t, nil
}

func (t *skillTab) executePlan() tea.Cmd {
	id := t.pendingID
	group := t.planGroup
	kind := t.planKind
	all := t.planAll
	planVer := t.planVersion
	entries := append([]skillPlanEntry(nil), t.planEntries...)
	if len(entries) == 0 && id != "" {
		entries = []skillPlanEntry{{ID: id, Version: planVer}}
	}
	roots := t.selectedRoots(all)
	mgrs := t.mgr
	scope := t.scopeOrDefault()
	home := t.mgr.SkillHome
	project := t.mgr.SkillProject
	fetchOpts := t.fetchOptions()
	return func() tea.Msg {
		reloadTarget := func(toast string, warn bool) skillReloadMsg {
			if group != "" {
				return skillReloadMsg{toast: toast, warn: warn, group: group}
			}
			return skillReloadMsg{toast: toast, warn: warn, id: id}
		}
		base := home
		if scope == "project" {
			base = project
			if base == "" {
				cwd, err := os.Getwd()
				if err != nil {
					return reloadTarget(err.Error(), true)
				}
				base = cwd
			}
		} else if base == "" {
			h, err := os.UserHomeDir()
			if err != nil {
				return reloadTarget(err.Error(), true)
			}
			base = h
		}
		stateHome := home
		if stateHome == "" {
			h, err := os.UserHomeDir()
			if err != nil {
				return reloadTarget(err.Error(), true)
			}
			stateHome = h
		}
		applier := skill.NewApplier(base)
		applier.Roots = roots
		if scope == "project" {
			applier.StateDir = filepath.Join(stateHome, ".local", "state", "senv", "skill-apply")
		}
		totalChanges := 0
		failed := false
		for _, pe := range entries {
			itemChanges := 0
			itemFailed := false
			switch kind {
			case "apply":
				var (
					results []skill.Result
					err     error
				)
				if pe.IsExternal {
					dir := pe.CacheDir
					sha := pe.SHA256
					extra := pe.ExtraInfo
					ver := pe.Version
					upstream := pe.Upstream
					if dir == "" {
						var ent *storage.SkillEntry
						ent, dir, err = mgrs.Skill.EnsureExternalCached(context.Background(), pe.ID, fetchOpts)
						if err == nil {
							up, _ := ent.ExternalUpstream()
							sha = up.LastSyncedSHA256
							extra = ent.ExtraInfo
							ver = up.LastSyncedVersion
							upstream = up.Source
						}
					}
					if err == nil {
						results, err = applier.ApplyDirWithOptions(pe.ID, dir, sha, skill.ApplyOptions{
							ExtraInfo: extra,
							Version:   ver,
							Mode:      "external",
							Upstream:  upstream,
						})
					}
				} else {
					verArg := pe.Version
					if group == "" {
						verArg = planVer
					}
					var (
						entry     *storage.SkillEntry
						archive   []byte
						targetVer string
					)
					entry, archive, targetVer, err = mgrs.Skill.ArchiveVersion(pe.ID, verArg)
					if err == nil {
						results, err = applier.ApplyWithOptions(pe.ID, archive, skill.ApplyOptions{
							ExtraInfo: entry.ExtraInfo,
							Version:   targetVer,
							Mode:      "bundled",
						})
					}
				}
				if err != nil {
					recordAudit(mgrs, session.AuditOpSkill, "skill:"+pe.ID, false, "apply failed")
					if group == "" {
						return reloadTarget(err.Error(), true)
					}
					failed = true
					continue
				}
				for _, r := range results {
					if r.Err != nil {
						itemFailed = true
					} else if r.Action.Changes() {
						itemChanges++
					}
				}
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+pe.ID, !itemFailed, fmt.Sprintf("apply %d changes", itemChanges))
			case "unapply":
				results := applier.Unapply(pe.ID)
				for _, r := range results {
					if r.Err != nil {
						itemFailed = true
					} else if r.Action.Changes() {
						itemChanges++
					}
				}
				recordAudit(mgrs, session.AuditOpSkill, "skill:"+pe.ID, !itemFailed, fmt.Sprintf("unapply %d changes", itemChanges))
			default:
				return reloadTarget("unknown plan kind", true)
			}
			if itemFailed {
				failed = true
			}
			totalChanges += itemChanges
		}

		if group != "" {
			if failed {
				return reloadTarget(fmt.Sprintf("%s group %s completed with errors", kind, group), true)
			}
			if totalChanges == 0 {
				return reloadTarget("nothing to "+kind, false)
			}
			verb := "applied"
			if kind == "unapply" {
				verb = "unapplied"
			}
			return reloadTarget(fmt.Sprintf("%s group %s (%d changes, %d skills)", verb, group, totalChanges, len(entries)), false)
		}
		if failed {
			return reloadTarget(kind+" completed with errors", true)
		}
		if totalChanges == 0 {
			return reloadTarget("nothing to "+kind, false)
		}
		verb := "applied"
		if kind == "unapply" {
			verb = "unapplied"
		}
		return reloadTarget(fmt.Sprintf("%s %s (%d)", verb, id, totalChanges), false)
	}
}

func (t *skillTab) View() string {
	if t.loadErr != "" {
		return mutedStyle().Render("Skill: " + t.loadErr)
	}
	var overlay string
	switch {
	case t.form != nil:
		overlay = t.form.View()
	case t.detail != nil:
		overlay = t.detail.View()
	case t.mode == skillModeDelete:
		overlay = modalBox(t.width, t.height, "delete "+t.pendingID+" from vault?",
			"only removes the vault entry; applied skill directories stay on disk.\nuse u/U to unapply managed trees.",
			"enter/y confirm · esc/n cancel")
	case t.mode == skillModeGroupDelete:
		body := fmt.Sprintf("delete custom group %q?", t.pendingGroup)
		if t.pendingExtraCnt > 0 {
			body = fmt.Sprintf("delete custom group %q and clear %d extra skill reference(s)?\n(all skill entries stay in their primary groups.)", t.pendingGroup, t.pendingExtraCnt)
		}
		overlay = modalBox(t.width, t.height, "delete group · "+t.pendingGroup, body, "enter/y confirm · esc/n cancel")
	case t.mode == skillModePlan:
		overlay = t.renderPlan()
	case t.mode == skillModePullPlan:
		overlay = t.renderPullPlan()
	case t.mode == skillModeVersions:
		overlay = t.renderVersions()
	case t.mode == skillModeUpstreams:
		overlay = t.renderUpstreams()
	case t.mode == skillModeGroupMembers, t.mode == skillModeSkillGroups:
		overlay = t.renderPicker()
	}
	body := t.renderPanes()
	if overlay != "" {
		return overlayBox(body, overlay, t.width, t.height)
	}
	return body
}

func (t *skillTab) renderVersions() string {
	var b strings.Builder
	for i, v := range t.versionsList {
		mark := " "
		if v.Version == t.versionsActive {
			mark = "*"
		}
		line := fmt.Sprintf("%s %s  %d B  %s", mark, v.Version, v.Size, v.CreatedAt.Format("2006-01-02 15:04"))
		if v.Note != "" {
			line += " — " + v.Note
		}
		b.WriteString(cursorLine(truncateWidth(line, maxInt(t.width-12, 24)), i == t.versionsIndex))
		b.WriteByte('\n')
	}
	return modalBox(t.width, t.height, "versions · "+t.versionsID,
		strings.TrimRight(b.String(), "\n"),
		fmt.Sprintf("enter/u switch active · x apply · d delete · p prune (keep %d) · esc close", skill.DefaultKeepVersions))
}

func (t *skillTab) renderPlan() string {
	var b strings.Builder
	if t.planGroup != "" {
		fmt.Fprintf(&b, "group: %s (%d skills)\nscope: %s\n", t.planGroup, len(t.planEntries), t.scopeOrDefault())
	} else {
		skillLabel := t.pendingID
		if t.planVersion != "" {
			skillLabel += "@" + t.planVersion
		}
		fmt.Fprintf(&b, "skill: %s\nscope: %s\n", skillLabel, t.scopeOrDefault())
	}
	maxItems := maxInt(t.height-8, 6)
	shown := 0
	for _, it := range t.planItems {
		if shown >= maxItems {
			fmt.Fprintf(&b, "  ... (%d more item(s))\n", len(t.planItems)-shown)
			break
		}
		if t.planGroup != "" {
			fmt.Fprintf(&b, "  [%s] %s -> %s\n", it.Action, it.ID, it.Target)
		} else {
			fmt.Fprintf(&b, "  [%s] %s\n    %s\n", it.Action, it.Target, it.Reason)
		}
		shown++
	}
	title := t.planKind + " plan"
	if t.planGroup != "" {
		title = t.planKind + " group · " + t.planGroup
	}
	if t.planAll {
		title += " (all targets)"
	}
	return modalBox(t.width, t.height, title, strings.TrimRight(b.String(), "\n"),
		"enter/y confirm · esc/n cancel")
}

func (t *skillTab) renderPicker() string {
	var b strings.Builder
	if len(t.pickerOptions) == 0 {
		b.WriteString("(nothing to select)")
	} else {
		maxRows := maxInt(t.height-8, 6)
		start := 0
		if t.pickerCursor >= maxRows {
			start = t.pickerCursor - maxRows + 1
		}
		end := minInt(len(t.pickerOptions), start+maxRows)
		for i := start; i < end; i++ {
			opt := t.pickerOptions[i]
			mark := "[ ]"
			suffix := ""
			if t.pickerLocked[opt] {
				mark = "[*]"
				suffix = " [primary]"
			} else if t.pickerSelected[opt] {
				mark = "[x]"
			}
			line := fmt.Sprintf("%s %s%s", mark, opt, suffix)
			b.WriteString(cursorLine(truncateWidth(line, maxInt(t.width-12, 24)), i == t.pickerCursor))
			b.WriteByte('\n')
		}
	}
	return modalBox(t.width, t.height, t.pickerTitle, strings.TrimRight(b.String(), "\n"),
		"space toggle · a toggle all · enter save · esc cancel")
}

func (t *skillTab) renderUpstreams() string {
	var b strings.Builder
	if len(t.upstreamsList) == 0 {
		b.WriteString("(no upstreams bound; press n/a to add one)")
	} else {
		for i, u := range t.upstreamsList {
			line := fmt.Sprintf("%s [%s] <- %s", u.Name, u.Mount, u.Source)
			if u.Auth != "" {
				line += " [auth]"
			}
			if u.LastSyncedVersion != "" {
				line += " (" + u.LastSyncedVersion + ")"
			}
			b.WriteString(cursorLine(truncateWidth(line, maxInt(t.width-12, 24)), i == t.upstreamsIndex))
			b.WriteByte('\n')
		}
	}
	return modalBox(t.width, t.height, "upstreams · "+t.upstreamsID,
		strings.TrimRight(b.String(), "\n"),
		"n/a add · e edit · d unbind · c check · p pull · esc close")
}

func (t *skillTab) renderPullPlan() string {
	p := t.pullPlan
	if p == nil {
		return ""
	}
	var b strings.Builder
	cur := p.CurrentVersion
	if cur == "" {
		cur = "(unversioned)"
	}
	fmt.Fprintf(&b, "skill: %s [%s]\n", p.ID, p.Group)
	fmt.Fprintf(&b, "version: %s -> %s\n", cur, p.NextVersion)
	fmt.Fprintf(&b, "changes: %s\n", p.ChangeSummary())
	for _, u := range p.Upstreams {
		tag := string(u.Status)
		if u.LocalModified {
			tag = "conflict (local-modified)"
		}
		fmt.Fprintf(&b, "  - [%s] %s [%s] <- %s\n", tag, u.Name, u.Mount, u.Source)
	}
	if len(p.Diff.Added) > 0 {
		fmt.Fprintf(&b, "  + %s\n", strings.Join(p.Diff.Added, ", "))
	}
	if len(p.Diff.Modified) > 0 {
		fmt.Fprintf(&b, "  ~ %s\n", strings.Join(p.Diff.Modified, ", "))
	}
	if len(p.Diff.Removed) > 0 {
		fmt.Fprintf(&b, "  - %s\n", strings.Join(p.Diff.Removed, ", "))
	}
	if p.IsExternal() {
		fmt.Fprintln(&b, "external pointer will be updated (metadata and extra_info preserved).")
	} else {
		fmt.Fprintln(&b, "parent root files, metadata, extra_info, and prior snapshots are preserved.")
	}
	footer := "enter/y confirm · esc/n cancel"
	if p.HasConflicts() {
		footer = "enter/y pull non-conflicts · F force overwrite conflicts · esc/n cancel"
	}
	return modalBox(t.width, t.height, "pull upstream · "+p.ID, strings.TrimRight(b.String(), "\n"), footer)
}

func (t *skillTab) renderPanes() string {
	height := maxInt(t.height, 3)
	// applyPane 每个面板在内容宽之外再加 2 列边框，栏间各留 1 列。
	inner := t.width - 8
	if inner < 40 {
		inner = 40
	}
	groupW, targetW := 20, 28
	if groupW+targetW+16 > inner {
		groupW, targetW = 16, 18
	}
	skillW := inner - groupW - targetW
	group := applyPane(t.renderGroups(groupW, height), groupW, height, t.focus == skillPaneGroup)
	mid := applyPane(t.renderSkills(skillW, height), skillW, height, t.focus == skillPaneList)
	right := applyPane(t.renderTargets(targetW, height), targetW, height, t.focus == skillPaneTarget)
	gap := lipgloss.NewStyle().Width(1).Render(" ")
	return lipgloss.JoinHorizontal(lipgloss.Top, group, gap, mid, gap, right)
}

func (t *skillTab) renderGroups(width, height int) string {
	if !t.loaded {
		return emptyStateStyle.Render("loading groups…")
	}
	rows := make([]SidebarRow, 0, len(t.groups))
	focused := t.focus == skillPaneGroup
	for i, g := range t.groups {
		marker := " "
		name := g.name
		if g.isAll {
			marker = "◯"
			name = "All"
		}
		rows = append(rows, SidebarRow{
			Marker:   marker,
			Name:     name,
			Count:    g.count,
			Selected: focused && i == t.groupIndex,
		})
	}
	return renderSidebar(rows, t.groupIndex, height, width)
}

func (t *skillTab) renderSkills(width, height int) string {
	title := t.skillPaneTitle()
	if t.filterBox.Active() {
		title += "  " + t.filterBox.Prompt()
	}
	return windowedPane(title, t.skillLines(maxInt(width-4, 8)), t.skillIndex, height, width)
}

func (t *skillTab) skillPaneTitle() string {
	n := len(t.visibleEntries())
	row, ok := t.currentGroupRow()
	if !ok || row.isAll {
		return fmt.Sprintf("All (%d)", n)
	}
	title := fmt.Sprintf("%s (%d)", row.name, n)
	if row.description != "" {
		title += " — " + row.description
	}
	return title
}

func (t *skillTab) renderTargets(width, height int) string {
	return windowedPane(fmt.Sprintf("targets · apply status (scope: %s)", t.scopeOrDefault()),
		t.targetLines(maxInt(width-4, 8)), t.targetIndex, height, width)
}

func (t *skillTab) skillLines(width int) []string {
	entries := t.visibleEntries()
	all := true
	if row, ok := t.currentGroupRow(); ok {
		all = row.isAll
	}
	lines := make([]string, 0, len(entries))
	for i, e := range entries {
		desc := e.Description
		if desc == "" {
			desc = "-"
		}
		name := e.ID
		if all {
			name = e.NormalizedGroup() + "/" + e.ID
		}
		if e.CurrentVersion != "" {
			name += "@" + e.CurrentVersion
		}
		if all {
			if extras := t.extraGroups[e.ID]; len(extras) > 0 {
				if len(extras) <= 2 {
					name += " [+" + strings.Join(extras, ",") + "]"
				} else {
					name += fmt.Sprintf(" [+%s,%s,+%d]", extras[0], extras[1], len(extras)-2)
				}
			}
		} else if row, ok := t.currentGroupRow(); ok && !row.isAll && e.NormalizedGroup() != row.name {
			name += " (from " + e.NormalizedGroup() + ")"
		}
		if e.IsExternal() {
			badge := " [ext]"
			if st, ok := t.upstreamStatus[e.ID]; ok && st != nil {
				switch st.Status {
				case skill.UpstreamOutdated:
					badge = " [ext ↑" + st.NextVersion + "]"
				case skill.UpstreamUpToDate:
					badge = " [ext =up]"
				case skill.UpstreamMissing:
					badge = " [ext !miss]"
				case skill.UpstreamError:
					badge = " [ext !err]"
				}
			}
			name += badge
		} else if ups := e.EffectiveUpstreams(); len(ups) > 0 {
			badge := " [up]"
			if len(ups) > 1 {
				badge = fmt.Sprintf(" [up×%d]", len(ups))
			}
			if st, ok := t.upstreamStatus[e.ID]; ok && st != nil {
				switch st.Status {
				case skill.UpstreamOutdated:
					badge = " [↑" + st.NextVersion + "]"
				case skill.UpstreamConflict:
					badge = " [!conf]"
				case skill.UpstreamUpToDate:
					badge = " [=up]"
				case skill.UpstreamMissing:
					badge = " [!miss]"
				case skill.UpstreamError:
					badge = " [!err]"
				}
			}
			name += badge
		}
		line := fmt.Sprintf("%s · %s", name, desc)
		lines = append(lines, cursorLine(truncateWidth(line, width), i == t.skillIndex))
	}
	return lines
}

func (t *skillTab) targetLines(width int) []string {
	lines := make([]string, 0, len(t.status)+1)
	if t.warning != "" {
		lines = append(lines, mutedStyle().Render(truncateWidth("WARN "+t.warning, width)))
	}
	for i, row := range t.status {
		line := fmt.Sprintf("%s · %s%s", row.ID, row.State, row.VersionSuffix)
		lines = append(lines, cursorLine(truncateWidth(line, width), i == t.targetIndex))
	}
	return lines
}
