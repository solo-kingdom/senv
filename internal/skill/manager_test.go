package skill

import (
	"archive/tar"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wii/senv/internal/crypto"
	"github.com/wii/senv/internal/storage"
)

func TestMain(m *testing.M) {
	crypto.LowerIterationsForTesting()
	os.Exit(m.Run())
}

func newTestManager(t *testing.T) (*Manager, *storage.Manager) {
	t.Helper()
	dir := t.TempDir()
	store := storage.NewManager(filepath.Join(dir, "config"), filepath.Join(dir, "data"))
	if err := store.Initialize("pw"); err != nil {
		t.Fatal(err)
	}
	return NewManager(store, "pw"), store
}

func skillSource(t *testing.T, name string, extra map[string]string) string {
	t.Helper()
	src := t.TempDir()
	files := map[string]string{"SKILL.md": "---\nname: " + name + "\ndescription: synthetic\n---\nbody-SECRET\n"}
	for k, v := range extra {
		files[k] = v
	}
	writeTree(t, src, files)
	return src
}

func TestManagerAddListShowRemove(t *testing.T) {
	mgr, store := newTestManager(t)
	src := skillSource(t, "alpha", map[string]string{"scripts/run.sh": "echo hi"})

	entry, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: src, Description: "  first skill  "})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if entry.Group != "default" || entry.Description != "first skill" || entry.EncryptedFile != "skills/default/alpha.enc" {
		t.Fatalf("entry = %+v", entry)
	}
	// 数据目录里只有密文，不含明文
	raw, err := os.ReadFile(filepath.Join(store.GetDataPath(), "skills", "default", "alpha.enc"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "SKILL.md") {
		t.Fatal("ciphertext leaks archive content")
	}

	list, err := mgr.List("")
	if err != nil || len(list) != 1 || list[0].ID != "alpha" {
		t.Fatalf("List = %+v err=%v", list, err)
	}
	if other, _ := mgr.List("nope"); len(other) != 0 {
		t.Fatalf("List(nope) = %+v", other)
	}

	detail, err := mgr.Show("alpha")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	paths := []string{}
	for _, e := range detail.Entries {
		paths = append(paths, e.Path)
	}
	if strings.Join(paths, ",") != "SKILL.md,scripts,scripts/run.sh" {
		t.Fatalf("show paths = %v", paths)
	}

	if err := mgr.Remove("alpha"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := mgr.Get("alpha"); err == nil {
		t.Fatal("removed skill must be gone from the index")
	}
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills", "default", "alpha.enc")); !os.IsNotExist(err) {
		t.Fatalf("ciphertext must be deleted, stat err = %v", err)
	}
	if err := mgr.Remove("alpha"); err == nil {
		t.Fatal("removing a missing skill must error")
	}
}

func TestManagerWithKey(t *testing.T) {
	_, store := newTestManager(t)
	key, err := store.DeriveKeyFromPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManagerWithKey(store, key)
	if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", nil)}); err != nil {
		t.Fatalf("Add with key: %v", err)
	}
	if _, err := mgr.Show("alpha"); err != nil {
		t.Fatalf("Show with key: %v", err)
	}
}

func TestManagerAddRequiresFrontmatterNameEqualsID(t *testing.T) {
	mgr, store := newTestManager(t)
	_, err := mgr.Add(AddOptions{ID: "beta", SourceDir: skillSource(t, "not-beta", nil)})
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("name mismatch error = %v", err)
	}
	noFM := t.TempDir()
	writeTree(t, noFM, map[string]string{"SKILL.md": "# no frontmatter\n"})
	if _, err := mgr.Add(AddOptions{ID: "beta", SourceDir: noFM}); err == nil {
		t.Fatal("missing frontmatter must be rejected")
	}
	// 拒绝后 vault 无任何残留
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills")); !os.IsNotExist(err) {
		t.Fatalf("rejected add must not create skills/, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), storage.SkillIndexFile)); !os.IsNotExist(err) {
		t.Fatalf("rejected add must not write the index, stat err = %v", err)
	}
}

func TestManagerRejectsBadIDsAndGroups(t *testing.T) {
	mgr, _ := newTestManager(t)
	src := skillSource(t, "alpha", nil)
	for _, id := range []string{"", "..", "a/b", "a:b", `a\b`} {
		if _, err := mgr.Add(AddOptions{ID: id, SourceDir: src}); err == nil {
			t.Errorf("id %q must be rejected", id)
		}
	}
	for _, group := range []string{"..", "a/b", "a:b"} {
		if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: src, Group: group}); err == nil {
			t.Errorf("group %q must be rejected", group)
		}
	}
	if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: src, Description: strings.Repeat("x", storage.MaxDescriptionBytes+1)}); err == nil {
		t.Error("over-long description must be rejected")
	}
}

func TestManagerIDsAreGloballyUniqueAcrossGroups(t *testing.T) {
	mgr, _ := newTestManager(t)
	src := skillSource(t, "alpha", nil)
	if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: src, Group: "work"}); err != nil {
		t.Fatal(err)
	}
	_, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: src, Group: "personal"})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("same id in another group error = %v", err)
	}
	_, err = mgr.Add(AddOptions{ID: "alpha", SourceDir: src, Group: "work"})
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("same id in same group error = %v", err)
	}
	list, _ := mgr.List("")
	if len(list) != 1 || list[0].Group != "work" {
		t.Fatalf("list = %+v", list)
	}
}

func TestManagerForceReplaceKeepsCreatedAtAndGroup(t *testing.T) {
	mgr, store := newTestManager(t)
	first, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", nil), Group: "work", Description: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", map[string]string{"new.txt": "n"}), Force: true})
	if err != nil {
		t.Fatalf("force add: %v", err)
	}
	if second.Group != "work" || !second.CreatedAt.Equal(first.CreatedAt) || second.Description != "v1" {
		t.Fatalf("second = %+v first = %+v", second, first)
	}
	detail, err := mgr.Show("alpha")
	if err != nil || detail.Entry.Group != "work" {
		t.Fatalf("detail = %+v err=%v", detail, err)
	}
	found := false
	for _, e := range detail.Entries {
		found = found || e.Path == "new.txt"
	}
	if !found {
		t.Fatal("force replace must store the new content")
	}

	// 显式清空 description
	cleared, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", nil), DescriptionSet: true, Description: "", Force: true})
	if err != nil {
		t.Fatalf("force clear description: %v", err)
	}
	if cleared.Description != "" {
		t.Fatalf("cleared description = %q, want empty", cleared.Description)
	}

	// 显式换组：旧分组密文被清理
	if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", nil), Group: "personal", Force: true}); err != nil {
		t.Fatalf("force move: %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills", "work", "alpha.enc")); !os.IsNotExist(err) {
		t.Fatalf("old group ciphertext must be removed, stat err = %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills", "personal", "alpha.enc")); err != nil {
		t.Fatalf("new group ciphertext missing: %v", err)
	}
}

func TestManagerListFiltersByGroupAndSorts(t *testing.T) {
	mgr, _ := newTestManager(t)
	for _, c := range []struct{ id, group string }{{"zeta", "a"}, {"alpha", "b"}, {"mid", "a"}} {
		if _, err := mgr.Add(AddOptions{ID: c.id, SourceDir: skillSource(t, c.id, nil), Group: c.group}); err != nil {
			t.Fatal(err)
		}
	}
	all, _ := mgr.List("")
	if len(all) != 3 || all[0].ID != "alpha" || all[1].ID != "mid" || all[2].ID != "zeta" {
		t.Fatalf("all = %+v", all)
	}
	grpA, _ := mgr.List("a")
	if len(grpA) != 2 || grpA[0].ID != "mid" || grpA[1].ID != "zeta" {
		t.Fatalf("group a = %+v", grpA)
	}
}

func TestManagerShowDetectsTamperedArchive(t *testing.T) {
	mgr, store := newTestManager(t)
	if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", nil)}); err != nil {
		t.Fatal(err)
	}
	key, _ := store.DeriveKeyFromPassword("pw")
	// 密文被同步端替换成「合法加密但内容越权」的归档：Show 必须拒绝。
	evil := buildTar(t,
		rawEntry{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "SKILL.md", Mode: 0o644}, body: "---\nname: alpha\n---\n"},
		rawEntry{hdr: tarSymlinkHeader("link", "/etc/passwd")})
	if err := store.SaveSkillWithKey("default", "alpha", evil, key); err != nil {
		t.Fatal(err)
	}
	_, err := mgr.Show("alpha")
	if err == nil || !strings.Contains(err.Error(), "unsupported type") {
		t.Fatalf("Show error = %v, want unsupported type rejection", err)
	}
}

func TestManagerGroupCRUDAndPolicyInheritance(t *testing.T) {
	mgr, _ := newTestManager(t)
	yes, no := true, false

	if _, err := mgr.AddGroup(GroupOptions{
		Name:           "base",
		Description:    "global base",
		DefaultInstall: &yes,
		InstallScope:   storage.SkillScopeGlobal,
		Targets:        []string{"agents"},
	}); err != nil {
		t.Fatalf("AddGroup base: %v", err)
	}
	if _, err := mgr.AddGroup(GroupOptions{Name: "base", Description: "dup"}); err == nil {
		t.Fatal("duplicate group add must fail")
	}
	if _, err := mgr.AddGroup(GroupOptions{Name: "proj", Description: "zilta", DefaultInstall: &yes, InstallScope: storage.SkillScopeProject, InstallPath: "~/zilta"}); err != nil {
		t.Fatalf("AddGroup proj: %v", err)
	}

	if _, err := mgr.Add(AddOptions{ID: "s-base", SourceDir: skillSource(t, "s-base", nil), Group: "base"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Add(AddOptions{ID: "s-proj", SourceDir: skillSource(t, "s-proj", nil), Group: "proj"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Add(AddOptions{ID: "s-manual", SourceDir: skillSource(t, "s-manual", nil), Group: "base", DefaultInstall: &no}); err != nil {
		t.Fatal(err)
	}

	// 非空组不可删
	if err := mgr.DeleteGroup("base"); err == nil {
		t.Fatal("deleting non-empty group must fail")
	}
	if err := mgr.DeleteGroup("default"); err == nil {
		t.Fatal("deleting default group must fail")
	}

	// ListWithPolicy 过滤
	defaults, _, err := mgr.ListWithPolicy(ListFilter{DefaultOnly: true})
	if err != nil || len(defaults) != 2 {
		t.Fatalf("defaults = %+v err=%v", defaults, err)
	}
	projOnly, _, err := mgr.ListWithPolicy(ListFilter{Scope: storage.SkillScopeProject})
	if err != nil || len(projOnly) != 1 || projOnly[0].Entry.ID != "s-proj" || projOnly[0].Policy.InstallPath != "~/zilta" {
		t.Fatalf("projOnly = %+v err=%v", projOnly, err)
	}

	// EditGroup 修改组策略立即反映在继承条目上
	if _, err := mgr.EditGroup(GroupEditOptions{Name: "proj", InstallPathSet: true, InstallPath: "~/code/zilta"}); err != nil {
		t.Fatalf("EditGroup: %v", err)
	}
	_, pol, err := mgr.GetWithPolicy("s-proj")
	if err != nil || pol.InstallPath != "~/code/zilta" {
		t.Fatalf("inherited updated path = %+v err=%v", pol, err)
	}

	// 清空组后可删
	if _, err := mgr.AddGroup(GroupOptions{Name: "empty", Description: "tmp"}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.DeleteGroup("empty"); err != nil {
		t.Fatalf("DeleteGroup empty: %v", err)
	}
}

func TestManagerEditMetadataAndMoveGroup(t *testing.T) {
	mgr, store := newTestManager(t)
	if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", map[string]string{"extra.txt": "keep-me"}), Group: "g1", Description: "old"}); err != nil {
		t.Fatal(err)
	}
	yes := true
	newGrp := "g2"
	newDesc := "new desc"
	edited, err := mgr.Edit(EditOptions{
		ID:                "alpha",
		Group:             &newGrp,
		Description:       &newDesc,
		DefaultInstallSet: true,
		DefaultInstall:    &yes,
		InstallScopeSet:   true,
		InstallScope:      storage.SkillScopeProject,
		InstallPathSet:    true,
		InstallPath:       "~/code",
		TargetsSet:        true,
		Targets:           []string{"agents"},
	})
	if err != nil {
		t.Fatalf("Edit: %v", err)
	}
	if edited.Group != "g2" || edited.Description != "new desc" || edited.InstallScope != storage.SkillScopeProject || edited.InstallPath != "~/code" {
		t.Fatalf("edited = %+v", edited)
	}
	// 密文迁移且归档内容完整保留
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills", "g1", "alpha.enc")); !os.IsNotExist(err) {
		t.Fatalf("old ciphertext must be deleted, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills", "g2", "alpha.enc")); err != nil {
		t.Fatalf("new ciphertext missing: %v", err)
	}
	detail, err := mgr.Show("alpha")
	if err != nil || !detail.Policy.DefaultInstall || detail.Policy.InstallPath != "~/code" {
		t.Fatalf("detail after edit = %+v err=%v", detail, err)
	}
	foundExtra := false
	for _, f := range detail.Entries {
		if f.Path == "extra.txt" {
			foundExtra = true
		}
	}
	if !foundExtra {
		t.Fatal("Edit must not lose archive contents")
	}

	// 清除回继承
	cleared, err := mgr.Edit(EditOptions{
		ID:                "alpha",
		DefaultInstallSet: true,
		DefaultInstall:    nil,
		InstallScopeSet:   true,
		InstallScope:      "",
		InstallPathSet:    true,
		InstallPath:       "",
		TargetsSet:        true,
		Targets:           nil,
	})
	if err != nil {
		t.Fatalf("Edit clear: %v", err)
	}
	if cleared.DefaultInstall != nil || cleared.InstallScope != "" || cleared.InstallPath != "" || len(cleared.Targets) != 0 {
		t.Fatalf("cleared = %+v", cleared)
	}
}

func TestNextAutoVersionSemverAndVSeq(t *testing.T) {
	cases := []struct {
		name     string
		existing []string
		current  string
		want     string
	}{
		{"empty", nil, "", "v1"},
		{"vseq", []string{"v1", "v2"}, "v2", "v3"},
		{"semver plain", []string{"1.0.0", "1.12.0"}, "1.12.0", "1.12.1"},
		{"semver v-prefix", []string{"v1.2.3"}, "v1.2.3", "v1.2.4"},
		{"semver skips existing patch", []string{"1.2.0", "1.2.1"}, "1.2.0", "1.2.2"},
		{"semver after legacy v1", []string{"v1", "1.1.0"}, "1.1.0", "1.1.1"},
		{"fallback to vseq when current is v1", []string{"v1", "1.1.0"}, "v1", "v2"},
		{"prerelease falls back to vseq", []string{"1.2.0-rc1"}, "1.2.0-rc1", "v1"},
	}
	for _, tc := range cases {
		vers := make([]storage.SkillVersion, len(tc.existing))
		for i, v := range tc.existing {
			vers[i] = storage.SkillVersion{Version: v}
		}
		if got := nextAutoVersion(vers, tc.current); got != tc.want {
			t.Errorf("%s: nextAutoVersion(%v, %q) = %q, want %q", tc.name, tc.existing, tc.current, got, tc.want)
		}
	}
}

func TestManagerVersioningLifecycle(t *testing.T) {
	mgr, store := newTestManager(t)

	// 1. 新入库无显式版本 -> 自动分配 v1
	e1, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", nil), Note: "initial"})
	if err != nil {
		t.Fatalf("add v1: %v", err)
	}
	if e1.CurrentVersion != "v1" || len(e1.Versions) != 1 || e1.Versions[0].Note != "initial" {
		t.Fatalf("e1 = %+v", e1)
	}

	// 2. 显式新版本无需 --force 即可发布并激活
	e2, err := mgr.Add(AddOptions{
		ID:        "alpha",
		SourceDir: skillSource(t, "alpha", map[string]string{"extra.txt": "v2"}),
		Version:   "1.1.0",
		Note:      "add extra",
	})
	if err != nil {
		t.Fatalf("add 1.1.0: %v", err)
	}
	if e2.CurrentVersion != "1.1.0" || len(e2.Versions) != 2 {
		t.Fatalf("e2 = %+v", e2)
	}

	// 同版本无 --force 报错
	if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", nil), Version: "1.1.0"}); err == nil {
		t.Fatal("duplicate explicit version without --force must fail")
	}

	// 3. --force 同内容无 --note 不递增版本号；新内容沿用 semver 当前版递增 patch -> 1.1.1
	sameForce, err := mgr.Add(AddOptions{
		ID:        "alpha",
		SourceDir: skillSource(t, "alpha", map[string]string{"extra.txt": "v2"}),
		Force:     true,
	})
	if err != nil || sameForce.CurrentVersion != "1.1.0" || len(sameForce.Versions) != 2 {
		t.Fatalf("same content force = %+v, err=%v", sameForce, err)
	}
	autoInc, err := mgr.Add(AddOptions{
		ID:        "alpha",
		SourceDir: skillSource(t, "alpha", map[string]string{"extra.txt": "v3"}),
		Force:     true,
	})
	if err != nil || autoInc.CurrentVersion != "1.1.1" || len(autoInc.Versions) != 3 {
		t.Fatalf("auto increment = %+v, err=%v", autoInc, err)
	}

	// 4. ShowVersion / ArchiveVersion / ListVersions
	vers, cur, err := mgr.ListVersions("alpha")
	if err != nil || cur != "1.1.1" || len(vers) != 3 {
		t.Fatalf("ListVersions = (%+v, %q, %v)", vers, cur, err)
	}
	detailV1, err := mgr.ShowVersion("alpha", "v1")
	if err != nil || detailV1.DisplayVersion != "v1" {
		t.Fatalf("ShowVersion(v1) = %+v, err=%v", detailV1, err)
	}
	_, archV1, resolvedV1, err := mgr.ArchiveVersion("alpha", "v1")
	if err != nil || resolvedV1 != "v1" || len(archV1) == 0 {
		t.Fatalf("ArchiveVersion(v1) = (%q, %v)", resolvedV1, err)
	}

	// 5. UseVersion 切换回 v1，并验证 RemoveVersion 保护当前活跃版
	used, err := mgr.UseVersion("alpha", "v1")
	if err != nil || used.CurrentVersion != "v1" {
		t.Fatalf("UseVersion(v1) = %+v, err=%v", used, err)
	}
	if _, err := mgr.RemoveVersion("alpha", "v1"); err == nil {
		t.Fatal("RemoveVersion on active version must fail")
	}
	if _, err := mgr.RemoveVersion("alpha", "1.1.0"); err != nil {
		t.Fatalf("RemoveVersion(1.1.0): %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills", "default", "alpha@1.1.0.enc")); !os.IsNotExist(err) {
		t.Fatalf("removed version ciphertext still exists: %v", err)
	}

	// 6. Edit 改组迁移所有剩余版本，且新组可继续 UseVersion
	opsGroup := "ops"
	if _, err := mgr.Edit(EditOptions{ID: "alpha", Group: &opsGroup}); err != nil {
		t.Fatalf("Edit group: %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills", "default", "alpha@1.1.1.enc")); !os.IsNotExist(err) {
		t.Fatalf("old group version ciphertext must be removed: %v", err)
	}
	if _, err := mgr.UseVersion("alpha", "1.1.1"); err != nil {
		t.Fatalf("UseVersion(1.1.1) after group move: %v", err)
	}

	// 7. Remove 清理全部版本密文
	if err := mgr.Remove("alpha"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	for _, f := range []string{"alpha.enc", "alpha@v1.enc", "alpha@1.1.1.enc"} {
		if _, err := os.Stat(filepath.Join(store.GetDataPath(), "skills", "ops", f)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after Remove: %v", f, err)
		}
	}
}

func TestManagerLegacyUnversionedUpgradePreservesSnapshot(t *testing.T) {
	mgr, store := newTestManager(t)
	key, err := store.DeriveKeyFromPassword("pw")
	if err != nil {
		t.Fatal(err)
	}
	oldArch, err := Pack(skillSource(t, "legacy", nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSkillWithKey("default", "legacy", oldArch, key); err != nil {
		t.Fatal(err)
	}
	idx := storage.NewSkillIndex()
	now := time.Now().Add(-time.Hour)
	idx.Skills["legacy"] = storage.SkillEntry{
		ID:            "legacy",
		Group:         "default",
		EncryptedFile: storage.SkillEncryptedFile("default", "legacy"),
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if err := store.SaveSkillIndexWithKey(idx, key); err != nil {
		t.Fatal(err)
	}

	// 用新内容 + --version v2 升级，应自动把旧内容留存为 v0
	upgraded, err := mgr.Add(AddOptions{
		ID:        "legacy",
		SourceDir: skillSource(t, "legacy", map[string]string{"new.txt": "new"}),
		Version:   "v2",
	})
	if err != nil {
		t.Fatalf("upgrade legacy: %v", err)
	}
	if upgraded.CurrentVersion != "v2" || len(upgraded.Versions) != 2 || upgraded.Versions[0].Version != "v0" {
		t.Fatalf("upgraded = %+v", upgraded)
	}
	if _, err := mgr.UseVersion("legacy", "v0"); err != nil {
		t.Fatalf("rollback to preserved legacy v0: %v", err)
	}
}

func TestManagerFrontmatterVersion(t *testing.T) {
	mgr, _ := newTestManager(t)
	src := t.TempDir()
	writeTree(t, src, map[string]string{
		"SKILL.md": "---\nname: fm-skill\ndescription: x\nmetadata:\n  version: \"1.30\"\n---\nbody\n",
	})
	entry, err := mgr.Add(AddOptions{ID: "fm-skill", SourceDir: src})
	if err != nil {
		t.Fatalf("add with metadata.version: %v", err)
	}
	if entry.CurrentVersion != "1.30" {
		t.Fatalf("CurrentVersion = %q, want 1.30", entry.CurrentVersion)
	}
}

func TestManagerAddCompressibleOver1MiBAndShowApply(t *testing.T) {
	mgr, _ := newTestManager(t)
	src := t.TempDir()
	bigDoc := strings.Repeat("# Repeated Heading\nLine of skill documentation.\n", 30000)
	writeTree(t, src, map[string]string{
		"SKILL.md": "---\nname: big-skill\ndescription: compressible skill\n---\n\n# Big\n",
		"ref.md":   bigDoc,
	})
	entry, err := mgr.Add(AddOptions{ID: "big-skill", SourceDir: src})
	if err != nil {
		t.Fatalf("Add compressible >1MiB: %v", err)
	}
	if entry.CurrentVersion != "v1" {
		t.Fatalf("CurrentVersion = %q, want v1", entry.CurrentVersion)
	}

	detail, err := mgr.Show("big-skill")
	if err != nil {
		t.Fatalf("Show: %v", err)
	}
	if !detail.Compressed {
		t.Fatal("Show must report Compressed=true")
	}
	if detail.ArchiveSize >= detail.UncompressedSize || detail.UncompressedSize <= MaxArchiveBytes {
		t.Fatalf("unexpected sizes: compressed=%d uncompressed=%d", detail.ArchiveSize, detail.UncompressedSize)
	}

	_, archive, err := mgr.Archive("big-skill")
	if err != nil {
		t.Fatalf("Archive: %v", err)
	}
	applier := NewApplier(t.TempDir())
	res, err := applier.Apply("big-skill", archive)
	if err != nil || res[0].Err != nil {
		t.Fatalf("Apply: %v %+v", err, res)
	}
	got, err := os.ReadFile(filepath.Join(res[0].Target, "ref.md"))
	if err != nil || string(got) != bigDoc {
		t.Fatalf("restored ref.md mismatch: len=%d err=%v", len(got), err)
	}
}

func TestManagerCustomGroupsAndMembership(t *testing.T) {
	mgr, _ := newTestManager(t)
	yes := true

	// 1. 先建技能，再建带初始成员的自定义场景组
	if _, err := mgr.Add(AddOptions{ID: "alpha", SourceDir: skillSource(t, "alpha", nil), Group: "core", Description: "alpha"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Add(AddOptions{ID: "beta", SourceDir: skillSource(t, "beta", nil), Group: "core", Description: "beta"}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.AddGroup(GroupOptions{
		Name:           "work",
		Description:    "work scene",
		DefaultInstall: &yes,
		Skills:         []string{"alpha"},
	}); err != nil {
		t.Fatalf("AddGroup work with initial skills: %v", err)
	}
	if _, err := mgr.AddGroup(GroupOptions{Name: "ops", Description: "ops scene"}); err != nil {
		t.Fatalf("AddGroup ops: %v", err)
	}

	// 2. Add 带 --extra-group（含自动忽略不存在组的校验）
	if _, err := mgr.Add(AddOptions{
		ID:          "gamma",
		SourceDir:   skillSource(t, "gamma", nil),
		Group:       "work",
		ExtraGroups: []string{"nonexistent"},
	}); err == nil {
		t.Fatal("Add with unknown extra group must fail")
	}
	if _, err := mgr.Add(AddOptions{
		ID:          "gamma",
		SourceDir:   skillSource(t, "gamma", nil),
		Group:       "work",
		ExtraGroups: []string{"ops", "default"},
	}); err != nil {
		t.Fatalf("Add gamma with ExtraGroups: %v", err)
	}

	// 3. GetGroup 与 ListGroups 统计
	detail, err := mgr.GetGroup("work")
	if err != nil {
		t.Fatalf("GetGroup work: %v", err)
	}
	if detail.PrimaryCount != 1 || detail.ExtraCount != 1 || len(detail.Members) != 2 {
		t.Fatalf("GetGroup work = %+v", detail)
	}
	groups, err := mgr.ListGroups()
	if err != nil {
		t.Fatal(err)
	}
	var workSum GroupSummary
	for _, g := range groups {
		if g.Group.Name == "work" {
			workSum = g
		}
	}
	if workSum.Count != 2 || workSum.PrimaryCount != 1 || workSum.ExtraCount != 1 {
		t.Fatalf("work summary = %+v", workSum)
	}

	// 4. AddGroupMembers / RemoveGroupMembers / SetGroupMembers
	if _, err := mgr.AddGroupMembers("work", []string{"beta", "gamma"}); err != nil {
		t.Fatalf("AddGroupMembers: %v", err)
	}
	if _, err := mgr.RemoveGroupMembers("work", []string{"gamma"}); err == nil {
		t.Fatal("removing primary member via RemoveGroupMembers must fail")
	}
	if _, err := mgr.RemoveGroupMembers("work", []string{"beta"}); err != nil {
		t.Fatalf("RemoveGroupMembers extra: %v", err)
	}
	if _, err := mgr.SetGroupMembers("ops", []string{"alpha", "beta"}); err != nil {
		t.Fatalf("SetGroupMembers: %v", err)
	}

	// 5. ListWithPolicy 多组并集去重 + EffectivePolicy 保持主组继承
	listed, _, err := mgr.ListWithPolicy(ListFilter{Groups: []string{"work", "ops"}})
	if err != nil {
		t.Fatalf("ListWithPolicy multi-group: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("union of work+ops want 3 skills (alpha,beta,gamma), got %d: %+v", len(listed), listed)
	}
	for _, it := range listed {
		if it.Entry.ID == "alpha" {
			if it.Policy.DefaultInstall {
				t.Fatalf("alpha EffectivePolicy should inherit primary core (false), not extra work: %+v", it.Policy)
			}
			if len(it.ExtraGroups) != 2 {
				t.Fatalf("alpha ExtraGroups = %v, want [ops work]", it.ExtraGroups)
			}
		}
	}

	// 6. Edit 迁主组与 AddGroups/RemoveGroups
	newWork := "work"
	edited, err := mgr.Edit(EditOptions{
		ID:           "alpha",
		Group:        &newWork,
		RemoveGroups: []string{"ops"},
		AddGroups:    []string{"default"},
	})
	if err != nil {
		t.Fatalf("Edit alpha: %v", err)
	}
	if edited.Group != "work" {
		t.Fatalf("edited Group = %q, want work", edited.Group)
	}
	showAlpha, err := mgr.Show("alpha")
	if err != nil {
		t.Fatal(err)
	}
	if len(showAlpha.ExtraGroups) != 1 || showAlpha.ExtraGroups[0] != "default" {
		t.Fatalf("alpha ExtraGroups after edit = %v, want [default]", showAlpha.ExtraGroups)
	}

	// 7. SetSkillExtraGroups（含归入隐式主组 core 作为额外组）
	extraAfterSet, err := mgr.SetSkillExtraGroups("gamma", []string{"core", "ops"})
	if err != nil {
		t.Fatalf("SetSkillExtraGroups: %v", err)
	}
	if len(extraAfterSet) != 2 || extraAfterSet[0] != "core" || extraAfterSet[1] != "ops" {
		t.Fatalf("gamma ExtraGroups = %v, want [core ops]", extraAfterSet)
	}

	// 8. DeleteGroupWithOptions 保护与 --force
	if err := mgr.DeleteGroupWithOptions("work", true); err == nil {
		t.Fatal("deleting group with primary skills must fail even with force=true")
	}
	if err := mgr.DeleteGroup("ops"); err == nil {
		t.Fatal("deleting group with extra skills without force must fail")
	}
	if err := mgr.DeleteGroupWithOptions("ops", true); err != nil {
		t.Fatalf("DeleteGroupWithOptions(ops, true): %v", err)
	}
	if _, err := mgr.Get("gamma"); err != nil {
		t.Fatalf("deleting extra-only group must keep skill gamma: %v", err)
	}

	// 9. Remove(id) 自动清理所有分组中的额外成员引用
	if _, err := mgr.AddGroup(GroupOptions{Name: "scene", Description: "s", Skills: []string{"gamma"}}); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Remove("gamma"); err != nil {
		t.Fatalf("Remove gamma: %v", err)
	}
	sceneDetail, err := mgr.GetGroup("scene")
	if err != nil {
		t.Fatal(err)
	}
	if len(sceneDetail.Members) != 0 {
		t.Fatalf("scene members after Remove(gamma) = %+v, want empty", sceneDetail.Members)
	}
}

func TestSkillAutoKeepVersionsOnAdd(t *testing.T) {
	mgr, st := newTestManager(t)

	// 1. 默认自动保留最新 DefaultKeepVersions (5) 版
	for i := 1; i <= 7; i++ {
		src := skillSource(t, "auto-keep", map[string]string{"ver.txt": strings.Repeat("x", i)})
		if _, err := mgr.Add(AddOptions{
			ID:        "auto-keep",
			SourceDir: src,
			Force:     i > 1,
		}); err != nil {
			t.Fatalf("Add v%d: %v", i, err)
		}
	}
	vers, cur, err := mgr.ListVersions("auto-keep")
	if err != nil {
		t.Fatalf("ListVersions: %v", err)
	}
	if cur != "v7" || len(vers) != DefaultKeepVersions {
		t.Fatalf("got cur=%q len=%d (%+v), want cur=v7 len=%d", cur, len(vers), vers, DefaultKeepVersions)
	}
	wantVers := []string{"v3", "v4", "v5", "v6", "v7"}
	for i, want := range wantVers {
		if vers[i].Version != want {
			t.Fatalf("vers[%d] = %q, want %q", i, vers[i].Version, want)
		}
	}
	// 被自动裁剪掉的 v1、v2 密文文件须从磁盘删除
	for _, gone := range []string{"v1", "v2"} {
		p := filepath.Join(st.GetDataPath(), storage.SkillVersionEncryptedFile("default", "auto-keep", gone))
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("pruned snapshot %s still exists (err=%v)", gone, err)
		}
	}

	// 2. KeepVersionsSet=true 且 KeepVersions=0 时不裁剪
	for i := 1; i <= 7; i++ {
		src := skillSource(t, "keep-all", map[string]string{"ver.txt": strings.Repeat("y", i)})
		if _, err := mgr.Add(AddOptions{
			ID:              "keep-all",
			SourceDir:       src,
			KeepVersions:    0,
			KeepVersionsSet: true,
			Force:           i > 1,
		}); err != nil {
			t.Fatalf("Add keep-all v%d: %v", i, err)
		}
	}
	versAll, _, err := mgr.ListVersions("keep-all")
	if err != nil || len(versAll) != 7 {
		t.Fatalf("keep-all versions len = %d (err=%v), want 7", len(versAll), err)
	}

	// 3. 自定义 KeepVersions=2
	src := skillSource(t, "keep-all", map[string]string{"ver.txt": "eighth"})
	if _, err := mgr.Add(AddOptions{
		ID:              "keep-all",
		SourceDir:       src,
		KeepVersions:    2,
		KeepVersionsSet: true,
		Force:           true,
	}); err != nil {
		t.Fatalf("Add keep-all v8 keep=2: %v", err)
	}
	vers2, cur2, err := mgr.ListVersions("keep-all")
	if err != nil || cur2 != "v8" || len(vers2) != 2 || vers2[0].Version != "v7" || vers2[1].Version != "v8" {
		t.Fatalf("after keep=2: cur=%q vers=%+v err=%v", cur2, vers2, err)
	}
}

func TestSkillPruneVersions(t *testing.T) {
	mgr, st := newTestManager(t)

	// 写入 6 版（关闭自动裁剪），再切回旧版 v2 为活跃版
	for i := 1; i <= 6; i++ {
		src := skillSource(t, "alpha", map[string]string{"ver.txt": strings.Repeat("a", i*10)})
		if _, err := mgr.Add(AddOptions{
			ID:              "alpha",
			SourceDir:       src,
			KeepVersions:    0,
			KeepVersionsSet: true,
			Force:           i > 1,
		}); err != nil {
			t.Fatalf("Add alpha v%d: %v", i, err)
		}
	}
	if _, err := mgr.UseVersion("alpha", "v2"); err != nil {
		t.Fatalf("UseVersion(v2): %v", err)
	}

	// beta 只有 2 版，不应被 keep=3 裁剪
	for i := 1; i <= 2; i++ {
		src := skillSource(t, "beta", map[string]string{"ver.txt": strings.Repeat("b", i)})
		if _, err := mgr.Add(AddOptions{
			ID:        "beta",
			SourceDir: src,
			Force:     i > 1,
		}); err != nil {
			t.Fatalf("Add beta v%d: %v", i, err)
		}
	}

	// 1. DryRun 预览不改盘
	dryRes, err := mgr.PruneVersions(PruneVersionsOptions{All: true, Keep: 3, DryRun: true})
	if err != nil {
		t.Fatalf("PruneVersions dry-run: %v", err)
	}
	if dryRes.TotalRemoved != 3 || len(dryRes.Skills) != 1 || dryRes.Skills[0].ID != "alpha" {
		t.Fatalf("dryRes = %+v", dryRes)
	}
	// 活跃版 v2 必须被保留，另留最新两版 v5、v6 -> 移除 v1, v3, v4
	if got := strings.Join(dryRes.Skills[0].Removed, ","); got != "v1,v3,v4" {
		t.Fatalf("dry-run removed = %q, want v1,v3,v4", got)
	}
	if vers, _, _ := mgr.ListVersions("alpha"); len(vers) != 6 {
		t.Fatalf("dry-run must not mutate index, got %d versions", len(vers))
	}

	// 2. 实际裁剪
	res, err := mgr.PruneVersions(PruneVersionsOptions{All: true, Keep: 3})
	if err != nil {
		t.Fatalf("PruneVersions: %v", err)
	}
	if res.TotalRemoved != 3 || res.TotalFreedBytes <= 0 {
		t.Fatalf("res = %+v", res)
	}
	vers, cur, err := mgr.ListVersions("alpha")
	if err != nil || cur != "v2" || len(vers) != 3 {
		t.Fatalf("after prune: cur=%q vers=%+v err=%v", cur, vers, err)
	}
	if got := vers[0].Version + "," + vers[1].Version + "," + vers[2].Version; got != "v2,v5,v6" {
		t.Fatalf("kept versions = %q, want v2,v5,v6", got)
	}
	for _, gone := range []string{"v1", "v3", "v4"} {
		p := filepath.Join(st.GetDataPath(), storage.SkillVersionEncryptedFile("default", "alpha", gone))
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("removed snapshot %s still exists (err=%v)", gone, err)
		}
	}
	// 再次裁剪应无操作
	noop, err := mgr.PruneVersions(PruneVersionsOptions{IDs: []string{"alpha"}, Keep: 3})
	if err != nil || noop.TotalRemoved != 0 {
		t.Fatalf("second prune = %+v err=%v", noop, err)
	}

	// 3. 参数校验
	if _, err := mgr.PruneVersions(PruneVersionsOptions{All: true, Keep: 0}); err == nil {
		t.Fatal("keep=0 should fail")
	}
	if _, err := mgr.PruneVersions(PruneVersionsOptions{All: true, IDs: []string{"alpha"}, Keep: 3}); err == nil {
		t.Fatal("--all with IDs should fail")
	}
	if _, err := mgr.PruneVersions(PruneVersionsOptions{Keep: 3}); err == nil {
		t.Fatal("missing --all and IDs should fail")
	}
}
