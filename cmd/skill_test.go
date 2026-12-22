package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
	"github.com/wii/senv/internal/provider"
	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/storage"
)

// 全部用合成 fixture，数据/配置目录显式注入到临时目录（HOME 也在 isolateSessionCache 里改到临时目录）。
func writeSkillFixture(t *testing.T, name string) string {
	t.Helper()
	src := t.TempDir()
	body := "---\nname: " + name + "\ndescription: synthetic\n---\nBODY-MARKER-SHOULD-NOT-PRINT\n"
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "scripts", "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return src
}

func resetSkillFlags(t *testing.T) {
	t.Helper()
	reset := func() {
		skillSource, skillGroup, skillAddExtraGroups, skillDescription, skillForce = "", "", nil, "", false
		skillAddDefault, skillAddNoDefault = false, false
		skillAddScope, skillAddInstallPath, skillAddTargets = "", "", nil
		skillAddExtra, skillAddExtraFile = "", ""
		skillAddUpstream, skillAddUpstreamName, skillAddUpstreamMount, skillAddUpstreamAuth, skillAddUpstreamAuthHeader = "", "", "", "", ""
		skillAddVersion, skillAddNote, skillAddMode = "", "", ""
		skillAddKeepVersions = skill.DefaultKeepVersions
		skillEditGroup, skillEditAddGroups, skillEditRemoveGroups = "", nil, nil
		skillEditDescription, skillEditDefault = "", ""
		skillEditScope, skillEditInstallPath, skillEditTargets = "", "", nil
		skillEditExtra, skillEditExtraFile = "", ""
		skillEditUpstream, skillEditUpstreamMount, skillEditUpstreamAuth, skillEditUpstreamAuthHeader = "", "", "", ""
		skillEditMode, skillEditForce = "", false
		skillListGroups, skillListDefaultOnly, skillListScope, skillListJSON, skillListTerminalWidth = nil, false, "", false, 0
		skillVersionListJSON = false
		skillVersionPruneAll, skillVersionPruneKeep, skillVersionPruneDryRun, skillVersionPruneJSON = false, skill.DefaultKeepVersions, false, false
		skillGrpListJSON, skillGrpShowJSON = false, false
		skillGrpDescription, skillGrpDefault, skillGrpEditDefault = "", false, ""
		skillGrpScope, skillGrpInstallPath, skillGrpTargets = "", "", nil
		skillGrpSkills, skillGrpDeleteForce, skillGrpMemberClear = nil, false, false
		skillUpstreamFetchOpts = skill.FetchOptions{}
		skillUpListJSON, skillUpAddMount, skillUpAddAuth, skillUpAddAuthHeader, skillUpAddPull, skillUpAddForce = false, "", "", "", false, false
		skillUpEditSource, skillUpEditMount, skillUpEditAuth, skillUpEditAuthHeader = "", "", "", ""
		skillCheckUpGroup, skillCheckUpAll, skillCheckUpNames, skillCheckUpJSON, skillCheckUpExitCode = nil, false, nil, false, false
		skillPullGroup, skillPullAll, skillPullNames, skillPullForce, skillPullDryRun, skillPullYes = nil, false, nil, false, false, false
		skillPullVersion, skillPullNote = "", ""
	}
	reset()
	t.Cleanup(reset)
}

func TestSkillCommandSurface(t *testing.T) {
	names := map[string]bool{}
	for _, c := range skillCmd.Commands() {
		names[c.Name()] = true
	}
	for _, want := range []string{"add", "edit", "list", "show", "remove", "group", "version", "apply", "unapply", "upstream", "check-upstream", "pull"} {
		if !names[want] {
			t.Errorf("skill %s is missing", want)
		}
	}
}

func TestSkillAddListShowRemoveFlow(t *testing.T) {
	cfg, data := newAuditTestProject(t)
	resetSkillFlags(t)
	home, _ := os.UserHomeDir()

	skillSource = writeSkillFixture(t, "demo-skill")
	skillDescription = "demo description"
	out := captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"demo-skill"}); err != nil {
			t.Fatalf("skill add: %v", err)
		}
	})
	if !strings.Contains(out, "Added skill demo-skill") {
		t.Fatalf("add output = %q", out)
	}
	// 密文与索引落在注入的数据目录，不在配置目录
	if _, err := os.Stat(filepath.Join(data, storage.SkillDirName, "default", "demo-skill.enc")); err != nil {
		t.Fatalf("ciphertext not in injected data dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, storage.SkillIndexFile)); err != nil {
		t.Fatalf("index not in injected data dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg, storage.SkillIndexFile)); !os.IsNotExist(err) {
		t.Fatalf("index must not be in the config dir: %v", err)
	}
	// add 不会碰家目录下的 skills 根（apply 属于下一片）
	for _, root := range []string{".agents", ".claude"} {
		if _, err := os.Stat(filepath.Join(home, root, "skills", "demo-skill")); !os.IsNotExist(err) {
			t.Fatalf("add must not write %s skills root: %v", root, err)
		}
	}

	listOut := captureStdout(t, func() {
		if err := skillListCmd.RunE(&cobra.Command{}, nil); err != nil {
			t.Fatalf("skill list: %v", err)
		}
	})
	if !strings.Contains(listOut, "demo-skill") || !strings.Contains(listOut, "demo description") || !strings.Contains(listOut, "[default]") {
		t.Fatalf("list output = %q", listOut)
	}

	showOut := captureStdout(t, func() {
		if err := skillShowCmd.RunE(&cobra.Command{}, []string{"demo-skill"}); err != nil {
			t.Fatalf("skill show: %v", err)
		}
	})
	for _, want := range []string{"ID: demo-skill", "SKILL.md", "scripts/run.sh", "(executable)"} {
		if !strings.Contains(showOut, want) {
			t.Errorf("show output missing %q:\n%s", want, showOut)
		}
	}
	if strings.Contains(showOut, "BODY-MARKER") || strings.Contains(listOut, "BODY-MARKER") {
		t.Fatal("list/show must not print file contents")
	}

	// 审计只含 kind/group/id
	audit := readAuditLogForTest(t)
	if !strings.Contains(audit, "op_skill") || !strings.Contains(audit, "skill:default:demo-skill") {
		t.Fatalf("audit log missing skill add: %q", audit)
	}
	if strings.Contains(audit, "BODY-MARKER") {
		t.Fatal("audit log leaked content")
	}

	removeOut := captureStdout(t, func() {
		if err := skillRemoveCmd.RunE(&cobra.Command{}, []string{"demo-skill"}); err != nil {
			t.Fatalf("skill remove: %v", err)
		}
	})
	if !strings.Contains(removeOut, "Removed skill demo-skill") {
		t.Fatalf("remove output = %q", removeOut)
	}
	emptyOut := captureStdout(t, func() {
		if err := skillListCmd.RunE(&cobra.Command{}, nil); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(emptyOut, "No skills found") {
		t.Fatalf("list after remove = %q", emptyOut)
	}
}

func TestSkillAddErrors(t *testing.T) {
	newAuditTestProject(t)
	resetSkillFlags(t)

	skillSource = writeSkillFixture(t, "other-name")
	if err := skillAddCmd.RunE(&cobra.Command{}, []string{"wanted-id"}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("name != id error = %v", err)
	}

	skillSource = writeSkillFixture(t, "dup")
	if err := skillAddCmd.RunE(&cobra.Command{}, []string{"dup"}); err != nil {
		t.Fatal(err)
	}
	if err := skillAddCmd.RunE(&cobra.Command{}, []string{"dup"}); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate id error = %v", err)
	}
	skillForce = true
	if err := skillAddCmd.RunE(&cobra.Command{}, []string{"dup"}); err != nil {
		t.Fatalf("--force replace: %v", err)
	}
	if err := skillRemoveCmd.RunE(&cobra.Command{}, []string{"missing"}); err == nil {
		t.Fatal("remove of a missing skill must fail")
	}
	if err := skillShowCmd.RunE(&cobra.Command{}, []string{"missing"}); err == nil {
		t.Fatal("show of a missing skill must fail")
	}
}

func TestSkillAddRequiresSource(t *testing.T) {
	if skillAddCmd.Flags().Lookup("source") == nil {
		t.Fatal("--source flag missing")
	}
	if skillAddCmd.Flags().Lookup("upstream") == nil {
		t.Fatal("--upstream flag missing")
	}
	resetSkillFlags(t)
	if err := skillAddCmd.RunE(&cobra.Command{}, []string{"demo"}); err == nil || !strings.Contains(err.Error(), "--source") {
		t.Fatalf("add without --source or --upstream must fail, got %v", err)
	}
}

func TestDoctorReportsSkills(t *testing.T) {
	isolateSessionCache(t)
	cfg, data := newInitializedProject(t, t.TempDir(), "correct-secret")
	store := storage.NewManager(cfg, data)
	key := doctorProbeKey(t, store, "correct-secret")
	if err := store.SaveSkillWithKey("default", "demo", []byte("x"), key); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runDoctorAt(cfg, data, stubPrompter("correct-secret"), &out); err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if !strings.Contains(out.String(), "skills:") || !strings.Contains(out.String(), "(1/1)") {
		t.Fatalf("doctor output missing skills probe:\n%s", out.String())
	}
}

func TestHistoryHandlesSkillKinds(t *testing.T) {
	if got := renderDecryptedHistory("skill", []byte("TAR-BODY")); strings.Contains(got, "TAR-BODY") || !strings.Contains(got, "8") {
		t.Fatalf("skill history must show size only, got %q", got)
	}
	plain, err := decryptHistoryValue(provider.HistoryVersion{Kind: "skill_index", Ciphertext: []byte(`{"skills":{}}`)}, nil)
	if err != nil || string(plain) != `{"skills":{}}` {
		t.Fatalf("skill_index history is plaintext: %q err=%v", plain, err)
	}
}

func TestSkillVersionCLIFlow(t *testing.T) {
	newAuditTestProject(t)
	resetSkillFlags(t)

	skillSource = writeSkillFixture(t, "ver-demo")
	skillAddVersion = "v1"
	skillAddNote = "init"
	captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"ver-demo"}); err != nil {
			t.Fatalf("add v1: %v", err)
		}
	})

	skillSource = writeSkillFixture(t, "ver-demo")
	skillAddVersion = "1.1.0"
	skillAddNote = "second"
	captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"ver-demo"}); err != nil {
			t.Fatalf("add 1.1.0: %v", err)
		}
	})

	var listBuf bytes.Buffer
	c := &cobra.Command{}
	c.SetOut(&listBuf)
	if err := skillVersionListCmd.RunE(c, []string{"ver-demo"}); err != nil {
		t.Fatalf("version list: %v", err)
	}
	if !strings.Contains(listBuf.String(), "* 1.1.0") || !strings.Contains(listBuf.String(), "v1") {
		t.Fatalf("version list = %s", listBuf.String())
	}

	showV1 := captureStdout(t, func() {
		if err := skillShowCmd.RunE(&cobra.Command{}, []string{"ver-demo@v1"}); err != nil {
			t.Fatalf("show @v1: %v", err)
		}
	})
	if !strings.Contains(showV1, "Version: v1 (snapshot; active: 1.1.0)") {
		t.Fatalf("show @v1 = %s", showV1)
	}

	var useBuf bytes.Buffer
	uc := &cobra.Command{}
	uc.SetOut(&useBuf)
	if err := skillVersionUseCmd.RunE(uc, []string{"ver-demo", "v1"}); err != nil {
		t.Fatalf("version use: %v", err)
	}
	if !strings.Contains(useBuf.String(), "active version to v1") {
		t.Fatalf("version use = %s", useBuf.String())
	}

	var rmBuf bytes.Buffer
	rc := &cobra.Command{}
	rc.SetOut(&rmBuf)
	if err := skillVersionRemoveCmd.RunE(rc, []string{"ver-demo@1.1.0"}); err != nil {
		t.Fatalf("version remove: %v", err)
	}
	if !strings.Contains(rmBuf.String(), "Removed version 1.1.0") {
		t.Fatalf("version remove = %s", rmBuf.String())
	}
}

func TestSkillCustomGroupCommandsAndMultiGroupFiltering(t *testing.T) {
	newAuditTestProject(t)
	resetSkillFlags(t)

	// 1. 添加基础技能
	skillGroup = "core"
	skillSource = writeSkillFixture(t, "alpha")
	captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"alpha"}); err != nil {
			t.Fatalf("add alpha: %v", err)
		}
	})
	skillSource = writeSkillFixture(t, "beta")
	captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"beta"}); err != nil {
			t.Fatalf("add beta: %v", err)
		}
	})
	skillGroup = ""

	// 2. group add 带初始成员 --skill
	skillGrpDescription = "work scene"
	skillGrpSkills = []string{"alpha"}
	captureStdout(t, func() {
		if err := skillGroupAddCmd.RunE(skillGroupAddCmd, []string{"work"}); err != nil {
			t.Fatalf("group add work: %v", err)
		}
	})
	skillGrpSkills = nil
	skillGrpDescription = "ops scene"
	captureStdout(t, func() {
		if err := skillGroupAddCmd.RunE(skillGroupAddCmd, []string{"ops"}); err != nil {
			t.Fatalf("group add ops: %v", err)
		}
	})

	// 3. skill add --extra-group
	skillGroup = "work"
	skillAddExtraGroups = []string{"ops"}
	skillSource = writeSkillFixture(t, "gamma")
	captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"gamma"}); err != nil {
			t.Fatalf("add gamma with extra-group: %v", err)
		}
	})
	skillGroup, skillAddExtraGroups = "", nil

	// 4. group member add / remove / set + group show
	var buf bytes.Buffer
	mc := &cobra.Command{}
	mc.SetOut(&buf)
	if err := skillGroupMemberAddCmd.RunE(mc, []string{"work", "beta"}); err != nil {
		t.Fatalf("group member add: %v", err)
	}
	if err := skillGroupMemberRemoveCmd.RunE(mc, []string{"work", "gamma"}); err == nil {
		t.Fatal("removing primary member gamma from work must fail")
	}
	if err := skillGroupMemberRemoveCmd.RunE(mc, []string{"work", "beta"}); err != nil {
		t.Fatalf("group member remove beta: %v", err)
	}
	if err := skillGroupMemberSetCmd.RunE(mc, []string{"ops", "alpha", "beta"}); err != nil {
		t.Fatalf("group member set ops: %v", err)
	}

	var showBuf bytes.Buffer
	sc := &cobra.Command{}
	sc.SetOut(&showBuf)
	if err := skillGroupShowCmd.RunE(sc, []string{"work"}); err != nil {
		t.Fatalf("group show work: %v", err)
	}
	if !strings.Contains(showBuf.String(), "Members (2: 1 primary, 1 extra):") ||
		!strings.Contains(showBuf.String(), "alpha@v1 [extra; primary: core]") ||
		!strings.Contains(showBuf.String(), "gamma@v1 [primary]") {
		t.Fatalf("unexpected group show output:\n%s", showBuf.String())
	}

	// 5. skill edit --add-group / --remove-group + skill show / list
	skillEditAddGroups = []string{"default"}
	skillEditRemoveGroups = []string{"ops"}
	captureStdout(t, func() {
		if err := skillEditCmd.RunE(&cobra.Command{}, []string{"gamma"}); err != nil {
			t.Fatalf("skill edit --add-group/--remove-group: %v", err)
		}
	})
	skillEditAddGroups, skillEditRemoveGroups = nil, nil

	showGamma := captureStdout(t, func() {
		if err := skillShowCmd.RunE(&cobra.Command{}, []string{"gamma"}); err != nil {
			t.Fatalf("skill show gamma: %v", err)
		}
	})
	if !strings.Contains(showGamma, "Group: work") || !strings.Contains(showGamma, "Extra Groups: default") || strings.Contains(showGamma, "Extra Groups: default, ops") {
		t.Fatalf("skill show gamma unexpected extra groups:\n%s", showGamma)
	}

	// 加回 ops 供后续多组过滤与删组验证
	skillEditAddGroups = []string{"ops"}
	captureStdout(t, func() {
		if err := skillEditCmd.RunE(&cobra.Command{}, []string{"gamma"}); err != nil {
			t.Fatalf("skill edit --add-group ops: %v", err)
		}
	})
	skillEditAddGroups = nil

	// 5b. check-upstream --group 命中额外成员
	upDir := writeSkillFixture(t, "alpha")
	upEditCmd := &cobra.Command{}
	upEditCmd.Flags().StringVar(&skillEditUpstream, "upstream", "", "")
	if err := upEditCmd.Flags().Set("upstream", upDir); err != nil {
		t.Fatal(err)
	}
	captureStdout(t, func() {
		if err := skillEditCmd.RunE(upEditCmd, []string{"alpha"}); err != nil {
			t.Fatalf("skill edit --upstream: %v", err)
		}
	})
	skillEditUpstream = ""
	skillCheckUpGroup = []string{"work"}
	var upBuf bytes.Buffer
	uc := &cobra.Command{}
	uc.SetOut(&upBuf)
	if err := skillCheckUpstreamCmd.RunE(uc, nil); err != nil {
		t.Fatalf("check-upstream --group work: %v", err)
	}
	if !strings.Contains(upBuf.String(), "alpha") {
		t.Fatalf("check-upstream --group work should include extra member alpha:\n%s", upBuf.String())
	}
	skillCheckUpGroup = nil

	// 6. skill list --group 多组过滤（表格输出，SKILL 与 VER 分列）
	skillListGroups = []string{"work,ops"}
	listOut := captureStdout(t, func() {
		if err := skillListCmd.RunE(&cobra.Command{}, nil); err != nil {
			t.Fatalf("skill list multi-group: %v", err)
		}
	})
	for _, want := range []string{"SKILL", "VER", "GROUP", "DESCRIPTION", "alpha", "beta", "gamma"} {
		if !strings.Contains(listOut, want) {
			t.Fatalf("multi-group skill list missing %q:\n%s", want, listOut)
		}
	}
	skillListGroups = nil

	// 7. group delete --force 保留 skill 本体
	if err := skillGroupDeleteCmd.RunE(&cobra.Command{}, []string{"ops"}); err == nil {
		t.Fatal("group delete without --force on non-empty extra group must fail")
	}
	skillGrpDeleteForce = true
	captureStdout(t, func() {
		if err := skillGroupDeleteCmd.RunE(&cobra.Command{}, []string{"ops"}); err != nil {
			t.Fatalf("group delete --force: %v", err)
		}
	})
	skillGrpDeleteForce = false
	if err := skillGroupMemberSetCmd.RunE(mc, []string{"work"}); err == nil {
		t.Fatal("group member set without ids and without --clear must fail")
	}
	skillGrpMemberClear = true
	if err := skillGroupMemberSetCmd.RunE(mc, []string{"work"}); err != nil {
		t.Fatalf("group member set --clear: %v", err)
	}
}

func TestRenderSkillListTableOneLinePerSkillAndTruncatesCJK(t *testing.T) {
	ts := time.Date(2026, 12, 16, 18, 4, 49, 0, time.UTC)
	longCJK := "个人助手入口。用于回答/处理与 wii 个人环境相关的事：身份与偏好、个人服务目录、设备/服务/基础设施/项目/人/agent 台账、决策与待办、部署与巡检路由。\n第二行说明不应换行显示"
	sections := []skillListSection{
		{
			header:       "[base] (2)  default=yes, install=global  — 个人工作底座与事实源路由",
			displayGroup: "base",
			items: []skill.ListedSkill{
				{
					Entry: storage.SkillEntry{
						ID:             "butler",
						Group:          "base",
						CurrentVersion: "v89",
						Description:    longCJK,
						UpdatedAt:      ts,
					},
					Policy: storage.SkillEffectivePolicy{
						DefaultInstall: true,
						InstallScope:   storage.SkillScopeGlobal,
					},
				},
				{
					Entry: storage.SkillEntry{
						ID:             "feg-ml-ops",
						Group:          "base",
						CurrentVersion: "v3",
						Description:    "Azkaban 调度控制面",
						Upstreams: []storage.SkillUpstream{
							{Name: "azkaban-manager", Mount: "references/azkaban-manager", Source: "https://example.com/a"},
						},
						UpdatedAt: ts,
					},
					Policy: storage.SkillEffectivePolicy{
						DefaultInstall: false,
						InstallScope:   storage.SkillScopeGlobal,
					},
				},
			},
		},
		{
			header:       "[feg] (1)  default=no, install=global",
			displayGroup: "feg",
			items: []skill.ListedSkill{
				{
					Entry: storage.SkillEntry{
						ID:             "feg-sites",
						Group:          "feg",
						CurrentVersion: "v3",
						Description:    "",
						Upstreams: []storage.SkillUpstream{
							{Name: "docs-site", Mount: "references/docs-site", Source: "https://example.com/1"},
							{Name: "x-publisher", Mount: "references/x-publisher", Source: "https://example.com/2"},
						},
						UpdatedAt: ts,
					},
					Policy: storage.SkillEffectivePolicy{
						DefaultInstall: false,
						InstallScope:   storage.SkillScopeProject,
						InstallPath:    "~/code",
					},
				},
			},
		},
	}

	const termWidth = 100
	var buf bytes.Buffer
	renderSkillListTable(&buf, sections, false, "GROUPS", termWidth)
	out := buf.String()

	if !utf8.ValidString(out) {
		t.Fatalf("table output is not valid UTF-8:\n%s", out)
	}

	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	// section1: header + colHeader + sep + 2 rows = 5
	// blank line = 1
	// section2: header + colHeader + sep + 1 row = 4
	if len(lines) != 10 {
		t.Fatalf("expected 10 lines (one line per skill), got %d:\n%s", len(lines), out)
	}

	// 两组的表头与分割线列宽完全对齐
	if lines[1] != lines[7] {
		t.Fatalf("section headers not aligned:\n  %q\n  %q", lines[1], lines[7])
	}
	if lines[2] != lines[8] {
		t.Fatalf("section separators not aligned:\n  %q\n  %q", lines[2], lines[8])
	}

	// 每条 skill 数据行宽度不超过终端宽度
	for _, idx := range []int{3, 4, 9} {
		if w := ansi.StringWidth(lines[idx]); w > termWidth {
			t.Errorf("row %d width %d exceeds %d:\n%s", idx, w, termWidth, lines[idx])
		}
	}

	// 长中文描述被截断并以 … 结尾，且不含第二行内容
	if !strings.HasSuffix(lines[3], "…") {
		t.Errorf("long description row should end with ellipsis:\n%s", lines[3])
	}
	if strings.Contains(lines[3], "第二行说明") {
		t.Errorf("long description should be truncated before second line:\n%s", lines[3])
	}
	// 上游展示与空描述兜底
	if !strings.Contains(lines[4], "azkaban-manager") {
		t.Errorf("single upstream name missing:\n%s", lines[4])
	}
	if !strings.Contains(lines[9], "2: docs-site,") || !strings.HasSuffix(lines[9], "  -") {
		t.Errorf("multi upstream or empty description placeholder missing:\n%s", lines[9])
	}
}

func TestRenderSkillListTableShowsExtraGroups(t *testing.T) {
	ts := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	sec := skillListSection{
		header:       "[work] (2)",
		displayGroup: "work",
		items: []skill.ListedSkill{
			{
				Entry:       storage.SkillEntry{ID: "alpha", Group: "core", CurrentVersion: "v1", Description: "from core", UpdatedAt: ts},
				Policy:      storage.SkillEffectivePolicy{InstallScope: storage.SkillScopeGlobal},
				ExtraGroups: []string{"work", "ops"},
			},
			{
				Entry:       storage.SkillEntry{ID: "gamma", Group: "work", CurrentVersion: "v2", Description: "in work", UpdatedAt: ts},
				Policy:      storage.SkillEffectivePolicy{DefaultInstall: true, InstallScope: storage.SkillScopeGlobal},
				ExtraGroups: []string{"default"},
			},
		},
	}
	var buf bytes.Buffer
	renderSkillListTable(&buf, []skillListSection{sec}, true, "GROUPS", 120)
	out := buf.String()
	for _, want := range []string{"GROUPS", "primary:core (+ops)", "+default"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output:\n%s", want, out)
		}
	}
}

func TestSkillVersionPruneCLI(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	// 写入 6 版（通过 --keep-versions 0 跳过自动裁剪）
	dir := writeSkillFixture(t, "prune-cli")
	for i := 1; i <= 6; i++ {
		if err := os.WriteFile(filepath.Join(dir, "step.txt"), []byte(strings.Repeat("z", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		skillSource = dir
		skillForce = i > 1
		skillAddKeepVersions = 0
		c := &cobra.Command{}
		c.Flags().Int("keep-versions", skill.DefaultKeepVersions, "")
		if err := c.Flags().Set("keep-versions", "0"); err != nil {
			t.Fatal(err)
		}
		captureStdout(t, func() {
			if err := skillAddCmd.RunE(c, []string{"prune-cli"}); err != nil {
				t.Fatalf("skill add v%d: %v", i, err)
			}
		})
	}

	// 1. --dry-run 预览不删
	skillVersionPruneAll = true
	skillVersionPruneKeep = 3
	skillVersionPruneDryRun = true
	var dryBuf bytes.Buffer
	dryCmd := &cobra.Command{}
	dryCmd.SetOut(&dryBuf)
	if err := skillVersionPruneCmd.RunE(dryCmd, nil); err != nil {
		t.Fatalf("prune dry-run: %v", err)
	}
	if !strings.Contains(dryBuf.String(), "Would prune 3 version snapshot(s)") {
		t.Fatalf("dry-run output = %q", dryBuf.String())
	}

	// 2. 实际裁剪
	skillVersionPruneDryRun = false
	var runBuf bytes.Buffer
	runCmd := &cobra.Command{}
	runCmd.SetOut(&runBuf)
	if err := skillVersionPruneCmd.RunE(runCmd, nil); err != nil {
		t.Fatalf("prune exec: %v", err)
	}
	if !strings.Contains(runBuf.String(), "✓ Pruned 3 version snapshot(s)") {
		t.Fatalf("prune output = %q", runBuf.String())
	}

	// 3. 再次执行无剩余可裁剪项
	var noopBuf bytes.Buffer
	noopCmd := &cobra.Command{}
	noopCmd.SetOut(&noopBuf)
	if err := skillVersionPruneCmd.RunE(noopCmd, nil); err != nil {
		t.Fatalf("second prune: %v", err)
	}
	if !strings.Contains(noopBuf.String(), "Nothing to prune") {
		t.Fatalf("noop output = %q", noopBuf.String())
	}
}
