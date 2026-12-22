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

func TestSkillTabVersionsPruneKey(t *testing.T) {
	tab, _ := newSkillTestTab(t)
	dir := writeSkillDir(t, "prune-skill")
	for i := 1; i <= 7; i++ {
		if err := os.WriteFile(filepath.Join(dir, "step.txt"), []byte(strings.Repeat("x", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := tab.mgr.Skill.Add(skill.AddOptions{
			ID:              "prune-skill",
			SourceDir:       dir,
			KeepVersions:    0,
			KeepVersionsSet: true,
			Force:           i > 1,
		}); err != nil {
			t.Fatalf("Add v%d: %v", i, err)
		}
	}
	tab = loadSkillTab(t, tab)
	tab = skillKey(t, tab, "l")
	tab = skillKey(t, tab, "v")
	if tab.mode != skillModeVersions || len(tab.versionsList) != 7 {
		t.Fatalf("versions mode=%v len=%d, want 7", tab.mode, len(tab.versionsList))
	}
	if !strings.Contains(tab.View(), "p prune (keep 5)") {
		t.Fatalf("versions footer missing prune hint: %q", tab.View())
	}

	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	vers, cur, err := tab.mgr.Skill.ListVersions("prune-skill")
	if err != nil || cur != "v7" || len(vers) != skill.DefaultKeepVersions {
		t.Fatalf("versions after TUI prune = (%+v, %q, %v), want %d versions with active v7", vers, cur, err, skill.DefaultKeepVersions)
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

func TestSkillTabUpstreamModalSkillHubAuthFields(t *testing.T) {
	tab, _ := newSkillTestTab(t)
	pubDir := writeSkillDir(t, "corp-hub")
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{ID: "corp-hub", SourceDir: pubDir}); err != nil {
		t.Fatal(err)
	}
	tab = loadSkillTab(t, tab)

	// 打开 m 弹层 -> a 新增私有 SkillHub 上游并填写 auth 与 auth_header
	tab = skillKey(t, tab, "m")
	tab = skillKey(t, tab, "a")
	if tab.form == nil {
		t.Fatal("expected add upstream form")
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(formSubmitMsg{values: map[string]string{
			"name":        "hub",
			"source":      "skillhub://hub.corp.internal/team/corp-hub",
			"mount":       "references/hub",
			"auth":        "{{env:work:SKILLHUB_TOKEN}}",
			"auth_header": "X-API-Key",
		}})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	entry, err := tab.mgr.Skill.Get("corp-hub")
	if err != nil || len(entry.Upstreams) != 1 {
		t.Fatalf("expected 1 upstream, got %+v err=%v", entry, err)
	}
	u := entry.Upstreams[0]
	if u.Auth != "{{env:work:SKILLHUB_TOKEN}}" || u.AuthHeader != "X-API-Key" {
		t.Fatalf("unexpected upstream auth: %+v", u)
	}

	// m 弹层中应显示 [auth] 标记，按 e 编辑可清空 auth
	tab = skillKey(t, tab, "m")
	if !strings.Contains(tab.View(), "[auth]") {
		t.Fatalf("expected [auth] badge in upstreams modal:\n%s", tab.View())
	}
	tab = skillKey(t, tab, "e")
	if tab.form == nil {
		t.Fatal("expected edit upstream form")
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(formSubmitMsg{values: map[string]string{
			"source":      "skillhub://hub.corp.internal/team/corp-hub@1.2.0",
			"mount":       "references/hub",
			"auth":        "",
			"auth_header": "X-API-Key",
		}})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	entry2, err := tab.mgr.Skill.Get("corp-hub")
	if err != nil || len(entry2.Upstreams) != 1 {
		t.Fatalf("expected 1 upstream after edit, got %+v err=%v", entry2, err)
	}
	if entry2.Upstreams[0].Auth != "" || entry2.Upstreams[0].AuthHeader != "" || !strings.HasSuffix(entry2.Upstreams[0].Source, "@1.2.0") {
		t.Fatalf("unexpected upstream after edit: %+v", entry2.Upstreams[0])
	}
}

func TestSkillTabCustomGroupsMembersAndBatchApply(t *testing.T) {
	tab, home := newSkillTestTab(t)
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{ID: "alpha", SourceDir: writeSkillDir(t, "alpha"), Group: "core", Description: "alpha skill"}); err != nil {
		t.Fatal(err)
	}
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{ID: "beta", SourceDir: writeSkillDir(t, "beta"), Group: "core", Description: "beta skill"}); err != nil {
		t.Fatal(err)
	}
	tab = loadSkillTab(t, tab)

	// 1. 按 + 新建自定义场景组 work
	tab = skillKey(t, tab, "+")
	if tab.form == nil {
		t.Fatal("expected new group form on '+'")
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(formSubmitMsg{values: map[string]string{
			"name":            "work",
			"description":     "work scene",
			"default_install": "inherit",
			"scope":           "global",
			"install_path":    "",
			"targets":         "agents",
		}})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	if tab.selectedGroupName() != "work" {
		t.Fatalf("expected cursor on new group work, got %q", tab.selectedGroupName())
	}

	// 2. 侧栏选中 work 按 e 编辑描述
	tab = skillKey(t, tab, "e")
	if tab.form == nil {
		t.Fatal("expected edit group form on 'e'")
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(formSubmitMsg{values: map[string]string{
			"description":     "work scene updated",
			"default_install": "inherit",
			"scope":           "global",
			"install_path":    "",
			"targets":         "all",
		}})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	// 3. 侧栏选中 work 按 m 打开组成员多选，勾选 alpha（游标 0）并保存
	tab = skillKey(t, tab, "m")
	if tab.mode != skillModeGroupMembers || len(tab.pickerOptions) != 2 {
		t.Fatalf("expected skillModeGroupMembers with 2 options, got mode=%v opts=%v", tab.mode, tab.pickerOptions)
	}
	tab = skillKey(t, tab, " ")
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyEnter})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)

	// All 计唯一数 (2)，work 计 1，core 计 2
	if got := groupCount(tab, "All"); got != 2 {
		t.Fatalf("All count = %d, want 2 (must not double count)", got)
	}
	if got := groupCount(tab, "work"); got != 1 {
		t.Fatalf("work count = %d, want 1", got)
	}
	// work 分组视图下 alpha 标注 (from core)
	if view := tab.View(); !strings.Contains(view, "alpha@v1 (from core)") {
		t.Fatalf("work group view missing (from core):\n%s", view)
	}

	// 4. 切到 core 组 -> 列表栏选 beta 按 t 打开所属组多选并勾选 work（选项: core[primary], default, work）
	for i, g := range tab.groups {
		if g.name == "core" {
			tab.groupIndex = i
			break
		}
	}
	tab.skillIndex = 1 // beta
	tab.focus = skillPaneList
	tab = skillKey(t, tab, "t")
	if tab.mode != skillModeSkillGroups {
		t.Fatalf("expected skillModeSkillGroups on 't', got %v", tab.mode)
	}
	// 游标在 core (primary)，按 space 不应取消；移动到 work 并勾选
	tab = skillKey(t, tab, " ")
	for i, opt := range tab.pickerOptions {
		if opt == "work" {
			tab.pickerCursor = i
			break
		}
	}
	tab = skillKey(t, tab, " ")
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyEnter})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	if got := groupCount(tab, "work"); got != 2 || groupCount(tab, "All") != 2 {
		t.Fatalf("after t toggle: All=%d work=%d", groupCount(tab, "All"), groupCount(tab, "work"))
	}

	// 5. `/` 过滤按额外组名 "work" 命中 core 下的 alpha/beta
	tab = skillKey(t, tab, "/")
	for _, ch := range []string{"w", "o", "r", "k"} {
		tab = skillKey(t, tab, ch)
	}
	if len(tab.visibleEntries()) != 2 {
		t.Fatalf("filter by extra group work should show 2 entries, got %d", len(tab.visibleEntries()))
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyEsc})
		return c
	}()).(*skillTab)

	// 6. 侧栏选中 work 按 X 整组 apply（alpha + beta 均写入双根），再按 U 整组 unapply
	tab.focus = skillPaneGroup
	for i, g := range tab.groups {
		if g.name == "work" {
			tab.groupIndex = i
			break
		}
	}
	tab = skillKey(t, tab, "enter")
	if tab.detail == nil || !strings.Contains(tab.detail.View(), "extra; primary: core") {
		t.Fatalf("group detail missing extra member")
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyEsc})
		return c
	}()).(*skillTab)

	tab = skillKey(t, tab, "X")
	if tab.mode != skillModePlan || tab.planGroup != "work" || len(tab.planItems) != 4 {
		t.Fatalf("expected group apply plan for work (4 items), got mode=%v group=%q items=%d", tab.mode, tab.planGroup, len(tab.planItems))
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	for _, id := range []string{"alpha", "beta"} {
		for _, root := range skill.DefaultRoots {
			if _, err := os.Stat(filepath.Join(home, root, id, skill.OwnedMarker)); err != nil {
				t.Fatalf("missing applied %s in %s: %v", id, root, err)
			}
		}
	}

	tab = skillKey(t, tab, "U")
	if tab.mode != skillModePlan || tab.planKind != "unapply" || tab.planGroup != "work" {
		t.Fatalf("expected group unapply plan, got mode=%v kind=%s group=%q", tab.mode, tab.planKind, tab.planGroup)
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	for _, id := range []string{"alpha", "beta"} {
		for _, root := range skill.DefaultRoots {
			if _, err := os.Lstat(filepath.Join(home, root, id)); !os.IsNotExist(err) {
				t.Fatalf("expected %s removed from %s", id, root)
			}
		}
	}

	// 7. 侧栏删除分组：core 含主归属不可删；work 仅含额外成员可确认删除且保留 skill 本体
	for i, g := range tab.groups {
		if g.name == "core" {
			tab.groupIndex = i
			break
		}
	}
	tab = skillKey(t, tab, "d")
	if tab.mode == skillModeGroupDelete {
		t.Fatal("deleting group with primary skills must be blocked")
	}
	for i, g := range tab.groups {
		if g.name == "work" {
			tab.groupIndex = i
			break
		}
	}
	tab = skillKey(t, tab, "d")
	if tab.mode != skillModeGroupDelete || tab.pendingExtraCnt != 2 {
		t.Fatalf("expected group delete confirm with 2 extra refs, got mode=%v cnt=%d", tab.mode, tab.pendingExtraCnt)
	}
	tab = flushTab(tab, func() tea.Cmd {
		_, c := tab.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("y")})
		return c
	}()).(*skillTab)
	tab = loadSkillTab(t, tab)
	if groupCount(tab, "work") != -1 || len(tab.entries) != 2 {
		t.Fatalf("work should be deleted while skills kept: groups=%+v entries=%d", tab.groups, len(tab.entries))
	}
}

func TestSkillTabFilterMatchesEffectiveUpstreams(t *testing.T) {
	tab, _ := newSkillTestTab(t)
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{
		ID:          "gh-demo",
		SourceDir:   writeSkillDir(t, "gh-demo"),
		Group:       "public",
		Description: "demo desc",
	}); err != nil {
		t.Fatalf("Add gh-demo: %v", err)
	}
	if _, err := tab.mgr.Skill.AddUpstream("gh-demo", storage.SkillUpstream{
		Name:   "solo",
		Source: "github://sunzhenkai/solo-skills/skills/gh-demo",
		Mount:  storage.SkillUpstreamRootMount,
	}); err != nil {
		t.Fatalf("AddUpstream: %v", err)
	}
	if _, err := tab.mgr.Skill.Add(skill.AddOptions{
		ID:          "other",
		SourceDir:   writeSkillDir(t, "other"),
		Group:       "public",
		Description: "unrelated",
	}); err != nil {
		t.Fatalf("Add other: %v", err)
	}

	tab = loadSkillTab(t, tab)
	// 确认旧字段 e.Upstream 为空，过滤必须依赖 EffectiveUpstreams()
	for _, e := range tab.entries {
		if e.ID == "gh-demo" && e.Upstream != "" {
			t.Fatalf("expected normalized entry.Upstream to be empty, got %q", e.Upstream)
		}
	}

	tab = skillKey(t, tab, "/")
	for _, ch := range "solo-skills" {
		tab = skillKey(t, tab, string(ch))
	}
	vis := tab.visibleEntries()
	if len(vis) != 1 || vis[0].ID != "gh-demo" {
		t.Fatalf("filter by github upstream source got %+v, want [gh-demo]", vis)
	}
}
