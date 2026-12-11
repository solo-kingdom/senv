package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/wii/senv/internal/config"
	"github.com/wii/senv/internal/env"
	"github.com/wii/senv/internal/llm"
	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/storage"
	"github.com/wii/senv/internal/text"
)

func writeSkillDir(t *testing.T, name string) string {
	t.Helper()
	dir := t.TempDir()
	body := "---\nname: " + name + "\ndescription: test skill\n---\n\n# " + name + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func newSkillTestTab(t *testing.T) (*skillTab, string) {
	t.Helper()
	dir := t.TempDir()
	sm := storage.NewManager(filepath.Join(dir, "cfg"), filepath.Join(dir, "data"))
	if err := sm.Initialize("pw"); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	home := t.TempDir()
	tab := newSkillTab(Managers{
		Env:       env.NewManager(sm, "pw"),
		Text:      text.NewManager(sm, "pw"),
		Skill:     skill.NewManager(sm, "pw"),
		SkillHome: home,
	})
	tab.SetSize(120, 24)
	return tab, home
}

func loadSkillTab(t *testing.T, tab *skillTab) *skillTab {
	t.Helper()
	out := flushTab(tab, tab.load()).(*skillTab)
	if out.loadErr != "" {
		t.Fatalf("load error: %s", out.loadErr)
	}
	return out
}

func TestSkillTabOrderAfterProviders(t *testing.T) {
	dir := t.TempDir()
	sm := storage.NewManager(filepath.Join(dir, "cfg"), filepath.Join(dir, "data"))
	if err := sm.Initialize("pw"); err != nil {
		t.Fatal(err)
	}
	m := New(Managers{
		Env:    env.NewManager(sm, "pw"),
		Text:   text.NewManager(sm, "pw"),
		Config: config.NewManager(sm, "pw"),
		LLM:    llm.NewProviderManager(sm, "pw"),
		Skill:  skill.NewManager(sm, "pw"),
	})
	titles := make([]string, 0, len(m.tabs))
	for _, tab := range m.tabs {
		titles = append(titles, tab.Title())
	}
	prov, skillAt := -1, -1
	for i, title := range titles {
		if title == "Providers" {
			prov = i
		}
		if title == "Skill" {
			skillAt = i
		}
	}
	if prov < 0 || skillAt != prov+1 {
		t.Fatalf("Skill must follow Providers, got %v", titles)
	}
}

func TestSkillTabApplyUnapplyPlanAndStatus(t *testing.T) {
	tab, home := newSkillTestTab(t)
	src := writeSkillDir(t, "demo-skill")
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{ID: "demo-skill", SourceDir: src, Description: "demo"}); err != nil {
		t.Fatal(err)
	}
	tab = loadSkillTab(t, tab)
	if len(tab.entries) != 1 || tab.entries[0].ID != "demo-skill" {
		t.Fatalf("entries = %+v", tab.entries)
	}
	if len(tab.status) != 2 || tab.status[0].State != "not applied" {
		t.Fatalf("status before apply = %+v", tab.status)
	}

	out, cmd := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("X")})
	tab = out.(*skillTab)
	if tab.mode != skillModePlan || tab.planKind != "apply" || len(tab.planItems) != 2 {
		t.Fatalf("apply plan mode=%v kind=%s items=%+v", tab.mode, tab.planKind, tab.planItems)
	}
	for _, it := range tab.planItems {
		if it.Action != skill.ActionCreate {
			t.Fatalf("expected create, got %+v", it)
		}
	}
	view := tab.View()
	if !strings.Contains(view, "apply plan") || !strings.Contains(view, "demo-skill") {
		t.Fatalf("plan view = %q", view)
	}

	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		return c
	}()).(*skillTab)
	_ = cmd
	tab = loadSkillTab(t, tab)
	for _, st := range tab.status {
		if st.State != "applied" {
			t.Fatalf("status after apply = %+v", tab.status)
		}
	}
	for _, root := range skill.DefaultRoots {
		marker := filepath.Join(home, root, "demo-skill", skill.OwnedMarker)
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("missing owned marker %s: %v", marker, err)
		}
	}

	out, _ = tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("U")})
	tab = out.(*skillTab)
	if tab.mode != skillModePlan || tab.planKind != "unapply" {
		t.Fatalf("unapply plan mode=%v kind=%s", tab.mode, tab.planKind)
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	for _, st := range tab.status {
		if st.State != "not applied" {
			t.Fatalf("status after unapply = %+v", tab.status)
		}
	}
	for _, root := range skill.DefaultRoots {
		path := filepath.Join(home, root, "demo-skill")
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatalf("skill dir still present: %s (%v)", path, err)
		}
	}
}

func TestSkillTabGroupSidebar(t *testing.T) {
	tab, _ := newSkillTestTab(t)
	if _, err := tab.mgr.Skill.AddGroup(skill.GroupOptions{Name: "empty", Description: "unused"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{ID: "alpha-skill", SourceDir: writeSkillDir(t, "alpha-skill"), Group: "ops"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{ID: "beta-skill", SourceDir: writeSkillDir(t, "beta-skill"), Group: "tools"}); err != nil {
		t.Fatal(err)
	}
	tab = loadSkillTab(t, tab)
	if tab.focus != skillPaneGroup || tab.selectedGroupName() != "All" {
		t.Fatalf("focus=%v group=%s", tab.focus, tab.selectedGroupName())
	}
	view := tab.View()
	for _, want := range []string{"All", "empty", "ops", "tools", "ops/alpha-skill", "tools/beta-skill"} {
		if !strings.Contains(view, want) {
			t.Fatalf("view missing %q", want)
		}
	}
	names := make([]string, len(tab.groups))
	for i, g := range tab.groups {
		names[i] = g.name
	}
	if strings.Join(names, ",") != "All,empty,ops,tools" {
		t.Fatalf("group order = %v", names)
	}
	if tab.groups[1].count != 0 || tab.groups[0].count != 2 {
		t.Fatalf("counts = %+v", tab.groups)
	}

	tab = skillKey(t, tab, "down")
	tab = skillKey(t, tab, "down")
	if tab.selectedGroupName() != "ops" {
		t.Fatalf("group = %s", tab.selectedGroupName())
	}
	ids := skillIDs(tab)
	if len(ids) != 1 || ids[0] != "alpha-skill" {
		t.Fatalf("ops skills = %v", ids)
	}
	if strings.Contains(tab.View(), "beta-skill") {
		t.Fatal("ops pane still shows beta-skill")
	}

	tab = skillKey(t, tab, "/")
	tab = skillKey(t, tab, "b")
	tab = skillKey(t, tab, "e")
	if got := groupCount(tab, "All"); got != 1 {
		t.Fatalf("filtered All count = %d", got)
	}
	if got := groupCount(tab, "ops"); got != 0 {
		t.Fatalf("filtered ops count = %d", got)
	}
	if got := groupCount(tab, "tools"); got != 1 {
		t.Fatalf("filtered tools count = %d", got)
	}
	if len(skillIDs(tab)) != 0 {
		t.Fatalf("ops filter should hide alpha, got %v", skillIDs(tab))
	}

	tab = skillKey(t, tab, "right")
	if tab.focus != skillPaneList {
		t.Fatalf("focus after right = %v", tab.focus)
	}
	tab = skillKey(t, tab, "right")
	if tab.focus != skillPaneTarget {
		t.Fatalf("focus after second right = %v", tab.focus)
	}
}

func skillKey(t *testing.T, tab *skillTab, key string) *skillTab {
	t.Helper()
	out, _ := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(key)})
	return out.(*skillTab)
}

func skillIDs(tab *skillTab) []string {
	entries := tab.visibleEntries()
	ids := make([]string, len(entries))
	for i, e := range entries {
		ids[i] = e.ID
	}
	return ids
}

func groupCount(tab *skillTab, name string) int {
	for _, g := range tab.groups {
		if g.name == name {
			return g.count
		}
	}
	return -1
}

func TestSkillTabScopeToggle(t *testing.T) {
	tab, _ := newSkillTestTab(t)
	tab = loadSkillTab(t, tab)
	if tab.scopeOrDefault() != "global" {
		t.Fatalf("default scope = %q", tab.scope)
	}
	out, _ := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("s")})
	tab = out.(*skillTab)
	if tab.scopeOrDefault() != "project" {
		t.Fatalf("after s scope = %q", tab.scope)
	}
}

func TestSkillTabVersioningOverlayAndPinnedApply(t *testing.T) {
	tab, home := newSkillTestTab(t)
	srcV1 := writeSkillDir(t, "ver-skill")
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{
		ID:        "ver-skill",
		SourceDir: srcV1,
		Version:   "v1",
		Note:      "first",
	}); err != nil {
		t.Fatal(err)
	}
	srcV2 := writeSkillDir(t, "ver-skill")
	if err := os.WriteFile(filepath.Join(srcV2, "v2.txt"), []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{
		ID:        "ver-skill",
		SourceDir: srcV2,
		Version:   "v2",
		Note:      "second",
	}); err != nil {
		t.Fatal(err)
	}

	tab = loadSkillTab(t, tab)
	if !strings.Contains(tab.View(), "ver-skill@v2") {
		t.Fatalf("skill list missing @v2:\n%s", tab.View())
	}

	// enter 详情含版本列表
	out, _ := tab.Update(tea.KeyMsg{Type: tea.KeyEnter})
	tab = out.(*skillTab)
	if tab.detail == nil || !strings.Contains(tab.detail.View(), "version: v2 (active)") || !strings.Contains(tab.detail.View(), "v1") {
		t.Fatalf("detail missing version info")
	}
	tab = flushTab(tab, func() tea.Cmd {
		var c tea.Cmd
		out, c = tab.Update(tea.KeyMsg{Type: tea.KeyEsc})
		tab = out.(*skillTab)
		return c
	}()).(*skillTab)

	// v 打开版本弹层，移动游标到 v1（列表最新置顶：0=v2, 1=v1），按 x 仅安装 v1 快照
	tab = skillKey(t, tab, "v")
	if tab.mode != skillModeVersions || len(tab.versionsList) != 2 {
		t.Fatalf("versions mode=%v len=%d", tab.mode, len(tab.versionsList))
	}
	if !strings.Contains(tab.View(), "versions · ver-skill") {
		t.Fatalf("versions view = %q", tab.View())
	}
	tab = skillKey(t, tab, "j")
	tab = skillKey(t, tab, "x")
	if tab.mode != skillModePlan || tab.planVersion != "v1" {
		t.Fatalf("expected plan for v1, got mode=%v planVersion=%q", tab.mode, tab.planVersion)
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	// 已装 v1，活跃版是 v2 -> target 状态为 drifted 且后缀显示 v1 → v2
	if tab.status[0].State != "drifted" || !strings.Contains(tab.status[0].VersionSuffix, "v1 → v2") {
		t.Fatalf("status after pinned v1 apply = %+v", tab.status[0])
	}
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "ver-skill", "v2.txt")); !os.IsNotExist(err) {
		t.Fatalf("pinned v1 apply must not write v2.txt: %v", err)
	}

	// 版本弹层按 u 把活跃版切回 v1，状态应收敛为 applied (v1)
	tab = skillKey(t, tab, "v")
	tab = skillKey(t, tab, "j")
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("u")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	if tab.status[0].State != "applied" || !strings.Contains(tab.status[0].VersionSuffix, "v1") {
		t.Fatalf("status after UseVersion(v1) = %+v", tab.status[0])
	}

	// 弹层内按 d 删除非活跃版 v2（列表 0=v2, 1=v1），成功移除
	tab = skillKey(t, tab, "v")
	tab = skillKey(t, tab, "k") // 游标到 0 (v2)
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	vers, cur, err := tab.mgr.Skill.ListVersions("ver-skill")
	if err != nil || cur != "v1" || len(vers) != 1 {
		t.Fatalf("versions after delete = (%+v, %q, %v)", vers, cur, err)
	}
}

func TestSkillTabUpstreamEditCheckAndPull(t *testing.T) {
	tab, _ := newSkillTestTab(t)
	upDir := writeSkillDir(t, "up-skill")
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{
		ID:          "up-skill",
		SourceDir:   upDir,
		Description: "initial",
		ExtraInfo:   "private extra",
	}); err != nil {
		t.Fatal(err)
	}
	tab = loadSkillTab(t, tab)

	// 1. 按 e 打开编辑表单并提交绑定单根 upstream (mount=".")
	tab = skillKey(t, tab, "e")
	if tab.form == nil {
		t.Fatal("expected edit form on 'e'")
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(formSubmitMsg{values: map[string]string{
			"group":       "default",
			"description": "updated desc",
			"upstream":    upDir,
			"mount":       ".",
		}})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	if len(tab.entries) != 1 || len(tab.entries[0].Upstreams) != 1 || tab.entries[0].Upstreams[0].Source != filepath.ToSlash(filepath.Clean(upDir)) {
		t.Fatalf("expected bound upstream, got %+v", tab.entries)
	}

	// 详情页展示 upstreams
	tab = skillKey(t, tab, "enter")
	if tab.detail == nil || !strings.Contains(tab.View(), "upstreams (1):") {
		t.Fatalf("detail view missing upstreams:\n%s", tab.View())
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyEsc})
		return c
	}()).(*skillTab)
	if tab.detail != nil {
		t.Fatal("detail overlay should close on esc")
	}

	// 2. 按 c 检查上游（当前 up-to-date）
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
		return c
	}()).(*skillTab)
	if st := tab.upstreamStatus["up-skill"]; st == nil || st.Status != skill.UpstreamUpToDate {
		t.Fatalf("expected up-to-date status, got %+v", st)
	}

	// 3. 修改上游内容，按 C 全量检查 -> outdated，列表展示 ↑v2 徽章
	if err := os.WriteFile(filepath.Join(upDir, "SKILL.md"), []byte("---\nname: up-skill\ndescription: test skill\n---\n\n# changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("C")})
		return c
	}()).(*skillTab)
	if st := tab.upstreamStatus["up-skill"]; st == nil || st.Status != skill.UpstreamOutdated {
		t.Fatalf("expected outdated status, got %+v", st)
	}
	if !strings.Contains(tab.View(), "[↑v2]") {
		t.Fatalf("expected outdated badge in view:\n%s", tab.View())
	}

	// 4. 按 p 打开 pull 确认计划并按 y 执行
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
		return c
	}()).(*skillTab)
	if tab.mode != skillModePullPlan || tab.pullPlan == nil {
		t.Fatalf("expected pull plan modal, mode=%v plan=%+v", tab.mode, tab.pullPlan)
	}
	if !strings.Contains(tab.View(), "pull upstream · up-skill") || !strings.Contains(tab.View(), "v1 -> v2") {
		t.Fatalf("unexpected pull plan view:\n%s", tab.View())
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	entry, err := tab.mgr.Skill.Get("up-skill")
	if err != nil {
		t.Fatal(err)
	}
	if entry.CurrentVersion != "v2" || entry.ExtraInfo != "private extra" || len(entry.Upstreams) != 1 {
		t.Fatalf("unexpected entry after TUI pull: %+v", entry)
	}
}

func TestSkillTabMultiUpstreamsModalAndForceConflict(t *testing.T) {
	tab, _ := newSkillTestTab(t)
	pubDir := writeSkillDir(t, "publish")
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{ID: "publish", SourceDir: pubDir}); err != nil {
		t.Fatal(err)
	}
	blogDir := writeSkillDir(t, "solo-blog")
	transitDir := writeSkillDir(t, "transit")
	tab = loadSkillTab(t, tab)

	// 1. 按 m 打开 upstreams 管理弹层并按 a 添加两条 reference 上游
	tab = skillKey(t, tab, "m")
	if tab.mode != skillModeUpstreams {
		t.Fatalf("expected skillModeUpstreams on 'm', got %v", tab.mode)
	}
	tab = skillKey(t, tab, "a")
	if tab.form == nil {
		t.Fatal("expected add upstream form")
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(formSubmitMsg{values: map[string]string{
			"name":   "solo-blog",
			"source": blogDir,
			"mount":  "",
		}})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	tab = skillKey(t, tab, "m")
	tab = skillKey(t, tab, "a")
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(formSubmitMsg{values: map[string]string{
			"name":   "transit",
			"source": transitDir,
			"mount":  "references/transit",
		}})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	if !strings.Contains(tab.View(), "[up×2]") {
		t.Fatalf("expected [up×2] badge in view:\n%s", tab.View())
	}

	// 2. 按 p 合并拉取两个上游到 v2
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
		return c
	}()).(*skillTab)
	if tab.mode != skillModePullPlan {
		t.Fatalf("expected pull plan, got mode=%v", tab.mode)
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	// 3. 本地修改 references/transit/SKILL.md + 上游更新 → pull 计划显示 conflict，按 F 强制覆盖
	if err := os.MkdirAll(filepath.Join(pubDir, "references", "transit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pubDir, "references", "transit", "SKILL.md"), []byte("# local mod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{ID: "publish", SourceDir: pubDir, Force: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(transitDir, "SKILL.md"), []byte("---\nname: transit\n---\n# upstream v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tab = loadSkillTab(t, tab)
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
		return c
	}()).(*skillTab)
	if tab.mode != skillModePullPlan || !strings.Contains(tab.View(), "conflict (local-modified)") {
		t.Fatalf("expected conflict in pull plan:\n%s", tab.View())
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("F")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	// 4. 在 m 弹层按 d 解绑第一条上游
	tab = skillKey(t, tab, "m")
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("d")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	entry, err := tab.mgr.Skill.Get("publish")
	if err != nil || len(entry.Upstreams) != 1 {
		t.Fatalf("expected 1 upstream left after unbind, got %+v err=%v", entry, err)
	}
}
