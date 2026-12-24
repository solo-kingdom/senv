package cmd

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	renderconflict "github.com/wii/senv/internal/conflict"
	"github.com/wii/senv/internal/provider"
	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/storage"
)

func buildCLIGitHubTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	for name, body := range files {
		if strings.HasSuffix(name, "/") {
			if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSkillExternalCLIEndToEnd(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	const sha1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	skillBody := "---\nname: archify\nversion: \"2.0.0\"\n---\n# Archify\n"
	tb := buildCLIGitHubTarGz(t, map[string]string{
		"repo-main/":                   "",
		"repo-main/archify/":           "",
		"repo-main/archify/SKILL.md":   skillBody,
		"repo-main/archify/vendor.txt": "payload",
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/tt-a1i/archify/commits/HEAD":
			_, _ = w.Write([]byte(sha1))
		case "/repos/tt-a1i/archify/tarball/" + sha1:
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	skillUpstreamFetchOpts = skill.FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		CacheDir:      cacheDir,
	}

	// 1. skill add --mode external
	skillAddMode = storage.SkillStorageExternal
	skillAddUpstream = "github://tt-a1i/archify/archify"
	skillGroup = "public"
	addOut := captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"archify"}); err != nil {
			t.Fatalf("skill add --mode external failed: %v", err)
		}
	})
	if !strings.Contains(addOut, "Added external skill archify [public]") {
		t.Fatalf("unexpected add output: %q", addOut)
	}

	// 2. skill list displays ext:2.0.0
	var listBuf bytes.Buffer
	listCmd := &cobra.Command{}
	listCmd.SetOut(&listBuf)
	if err := skillListCmd.RunE(listCmd, nil); err != nil {
		t.Fatalf("skill list failed: %v", err)
	}
	if !strings.Contains(listBuf.String(), "ext:2.0.0") {
		t.Fatalf("expected ext:2.0.0 in skill list output, got:\n%s", listBuf.String())
	}

	// 3. skill show prints external metadata and cache hit
	showOut := captureStdout(t, func() {
		if err := skillShowCmd.RunE(&cobra.Command{}, []string{"archify"}); err != nil {
			t.Fatalf("skill show failed: %v", err)
		}
	})
	if !strings.Contains(showOut, "Storage Mode: external") || !strings.Contains(showOut, "Pinned Fingerprint: "+sha1) || !strings.Contains(showOut, "(hit)") {
		t.Fatalf("unexpected show output:\n%s", showOut)
	}

	// 4. skill apply writes files & .senv-owned
	home := os.Getenv("HOME")
	skillApplyYes = true
	skillApplyTargets = []string{"agents"}
	var applyOut, applyErr bytes.Buffer
	applyCmd := &cobra.Command{}
	applyCmd.SetOut(&applyOut)
	applyCmd.SetErr(&applyErr)
	if err := runSkillApply(applyCmd, []string{"archify"}); err != nil {
		t.Fatalf("skill apply failed: %v (err=%s)", err, applyErr.String())
	}
	appliedDir := filepath.Join(home, ".agents", "skills", "archify")
	if _, err := os.Stat(filepath.Join(appliedDir, "vendor.txt")); err != nil {
		t.Fatalf("expected vendor.txt applied: %v", err)
	}
	if owned, ok, err := skill.ReadOwnedMeta(appliedDir); err != nil || !ok || owned.SHA256 == "" || owned.Mode != "external" || owned.Upstream == "" {
		t.Fatalf("expected .senv-owned metadata with SHA256/mode/upstream, got ok=%v meta=%+v err=%v", ok, owned, err)
	}

	// 5. skill edit --mode bundled then back to --mode external
	editCmd := &cobra.Command{}
	editCmd.Flags().String("mode", "", "")
	if err := editCmd.Flags().Set("mode", "bundled"); err != nil {
		t.Fatal(err)
	}
	skillEditMode = "bundled"
	editOut := captureStdout(t, func() {
		if err := skillEditCmd.RunE(editCmd, []string{"archify"}); err != nil {
			t.Fatalf("skill edit --mode bundled failed: %v", err)
		}
	})
	if !strings.Contains(editOut, "(mode: bundled)") {
		t.Fatalf("unexpected edit output: %q", editOut)
	}

	if err := editCmd.Flags().Set("mode", "external"); err != nil {
		t.Fatal(err)
	}
	skillEditMode = "external"
	editOut2 := captureStdout(t, func() {
		if err := skillEditCmd.RunE(editCmd, []string{"archify"}); err != nil {
			t.Fatalf("skill edit --mode external failed: %v", err)
		}
	})
	if !strings.Contains(editOut2, "(mode: external)") {
		t.Fatalf("unexpected edit output: %q", editOut2)
	}
}

func TestValidateSkillIndexConsistency_AllowsExternalWithoutEnc(t *testing.T) {
	now := time.Now().UTC()
	idx := storage.NewSkillIndex()
	idx.Skills["archify"] = storage.SkillEntry{
		ID:            "archify",
		Group:         "public",
		StorageMode:   storage.SkillStorageExternal,
		ExternalFiles: 3,
		ExternalSize:  1024,
		Upstreams: []storage.SkillUpstream{{
			Name:                  "archify",
			Source:                "github://tt-a1i/archify/archify",
			Mount:                 storage.SkillUpstreamRootMount,
			LastSyncedSHA256:      strings.Repeat("a", 64),
			LastSyncedFingerprint: strings.Repeat("1", 40),
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	raw, err := storage.ToJSON(idx)
	if err != nil {
		t.Fatal(err)
	}
	indexDetail := provider.ConflictDetail{
		Kind:  provider.KindSkillIndex,
		Local: provider.ConflictSide{Ciphertext: raw},
	}
	skillEncDetail := provider.ConflictDetail{
		Kind:  provider.KindSkill,
		Grp:   "public",
		Key:   "archify",
		Local: provider.ConflictSide{Deleted: true},
	}
	chosen := map[string]provider.ConflictResolution{
		provider.KindSkill + "\x00public\x00archify": {
			Kind:     provider.KindSkill,
			Grp:      "public",
			Key:      "archify",
			Decision: provider.ResolutionLocal,
		},
	}
	if err := validateSkillIndexConsistency(indexDetail, provider.ResolutionLocal, []provider.ConflictDetail{indexDetail, skillEncDetail}, chosen, renderconflict.Auth{}); err != nil {
		t.Fatalf("expected external skill to allow deleted old .enc without broken-link error, got: %v", err)
	}
}

func TestSkillExternalPullOutputAndNextHint(t *testing.T) {
	_, _ = newAuditTestProject(t)
	resetSkillFlags(t)

	sha := "7d0e1a6000000000000000000000000000000000"
	skillBody := "---\nname: session-wrap\n---\n# v1\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/skills/commits/HEAD":
			_, _ = w.Write([]byte(sha))
		case "/repos/org/skills/tarball/" + sha:
			tb := buildCLIGitHubTarGz(t, map[string]string{
				"skills-main/":                      "",
				"skills-main/session-wrap/":         "",
				"skills-main/session-wrap/SKILL.md": skillBody,
			})
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	skillUpstreamFetchOpts = skill.FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		CacheDir:      cacheDir,
	}

	// 1. 添加无 frontmatter version 的 external skill
	skillAddMode = storage.SkillStorageExternal
	skillAddUpstream = "github://org/skills/session-wrap"
	skillGroup = "public"
	_ = captureStdout(t, func() {
		if err := skillAddCmd.RunE(&cobra.Command{}, []string{"session-wrap"}); err != nil {
			t.Fatalf("skill add --mode external failed: %v", err)
		}
	})

	// 清空本地缓存模拟跨机后首次 pull
	mgr, err := getSkillManager()
	if err != nil {
		t.Fatalf("getSkillManager: %v", err)
	}
	entry, err := mgr.Get("session-wrap")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	up, _ := entry.ExternalUpstream()
	_ = os.RemoveAll(skill.ExternalCacheTreeDir(cacheDir, up.LastSyncedSHA256))

	// 2. 推进上游 commit 并修改内容
	sha = "c278f33000000000000000000000000000000000"
	skillBody = "---\nname: session-wrap\n---\n# v2\n"

	// 2a. check-upstream 应展示指针与 tree sha256 变更，不含 (unversioned) 和 +0 ~0 -0
	var checkOut, checkErr bytes.Buffer
	checkCmd := &cobra.Command{}
	checkCmd.SetOut(&checkOut)
	checkCmd.SetErr(&checkErr)
	if err := runSkillCheckUpstream(checkCmd, []string{"session-wrap"}); err != nil {
		t.Fatalf("check-upstream failed: %v (err=%s)", err, checkErr.String())
	}
	if !strings.Contains(checkOut.String(), "7d0e1a6 -> c278f33") ||
		!strings.Contains(checkOut.String(), "pointer: 7d0e1a6 -> c278f33") ||
		!strings.Contains(checkOut.String(), "tree sha256 changed") {
		t.Fatalf("unexpected check-upstream output:\n%s", checkOut.String())
	}
	if strings.Contains(checkOut.String(), "+0 ~0 -0") || strings.Contains(checkOut.String(), "(unversioned)") {
		t.Fatalf("check-upstream output must not contain misleading summary:\n%s", checkOut.String())
	}

	// 2b. pull --yes（默认 git/非 server 模式：提示 run 'senv sync' and 'senv skill apply'）
	skillPullYes = true
	var pullOut, pullErr bytes.Buffer
	pullCmd := &cobra.Command{}
	pullCmd.SetOut(&pullOut)
	pullCmd.SetErr(&pullErr)
	if err := runSkillPull(pullCmd, []string{"session-wrap"}); err != nil {
		t.Fatalf("skill pull --yes failed: %v (err=%s)", err, pullErr.String())
	}
	got := pullOut.String()
	for _, want := range []string{
		"[update] session-wrap [public] 7d0e1a6 -> c278f33",
		"✓ pulled session-wrap [public]: 7d0e1a6 -> c278f33",
		"pointer: 7d0e1a6 -> c278f33",
		"tree sha256 changed",
		"Next: run 'senv sync' and 'senv skill apply' to roll out updated skills.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("pull output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "+0 ~0 -0") || strings.Contains(got, "(unversioned)") {
		t.Fatalf("pull output must not contain misleading (+0 ~0 -0) or (unversioned):\n%s", got)
	}

	// 3. 切换 settings 为 server provider + auto_sync=true，再 pull 一次验证 Next 提示与带缓存 diff
	settings, err := getStorage().LoadSettings()
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	autoOn := true
	settings.Provider.Type = provider.TypeServer
	settings.Provider.AutoSync = &autoOn
	if err := getStorage().SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	sha = "9f8e7d6000000000000000000000000000000000"
	skillBody = "---\nname: session-wrap\n---\n# v3\n"
	pullOut.Reset()
	pullErr.Reset()
	if err := runSkillPull(pullCmd, []string{"session-wrap"}); err != nil {
		t.Fatalf("second skill pull --yes failed: %v (err=%s)", err, pullErr.String())
	}
	got2 := pullOut.String()
	for _, want := range []string{
		"pointer: c278f33 -> 9f8e7d6",
		"tree sha256 changed",
		"+0 ~1 -0",
		"Next: vault changes auto-sync to server on exit; run 'senv skill apply' to roll out updated skills.",
	} {
		if !strings.Contains(got2, want) {
			t.Fatalf("second pull output missing %q:\n%s", want, got2)
		}
	}
	if strings.Contains(got2, "run 'senv sync'") {
		t.Fatalf("server auto-sync pull should not tell user to run 'senv sync':\n%s", got2)
	}

	// auto_sync=false 时回退到提示运行 senv sync
	autoOff := false
	settings.Provider.AutoSync = &autoOff
	if err := getStorage().SaveSettings(settings); err != nil {
		t.Fatalf("SaveSettings autoOff: %v", err)
	}
	if hint := skillPullNextHint(); !strings.Contains(hint, "run 'senv sync'") {
		t.Fatalf("expected senv sync hint when auto_sync=false, got %q", hint)
	}
}
