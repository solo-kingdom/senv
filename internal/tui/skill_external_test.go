package tui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/storage"
)

func buildTUITestTarGz(t *testing.T, files map[string]string) []byte {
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

func TestSkillTabExternalZeroNetworkStatusAndAsyncPlan(t *testing.T) {
	tab, home := newSkillTestTab(t)
	cacheDir := t.TempDir()

	const sha = "9999999999999999999999999999999999999999"
	tb := buildTUITestTarGz(t, map[string]string{
		"repo-main/":                 "",
		"repo-main/archify/":         "",
		"repo-main/archify/SKILL.md": "---\nname: archify\nversion: \"1.0.0\"\n---\n# Archify\n",
	})

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/repos/tt-a1i/archify/commits/HEAD":
			_, _ = w.Write([]byte(sha))
		case "/repos/tt-a1i/archify/tarball/" + sha:
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fetchOpts := skill.FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		CacheDir:      cacheDir,
	}
	tab.mgr.SkillFetch = fetchOpts

	entry, err := tab.mgr.Skill.Add(skill.AddOptions{
		ID:          "archify",
		Group:       "public",
		StorageMode: storage.SkillStorageExternal,
		Upstream:    "github://tt-a1i/archify/archify",
		Fetch:       fetchOpts,
	})
	if err != nil {
		t.Fatalf("add external skill: %v", err)
	}
	up, _ := entry.ExternalUpstream()

	// 清掉本地缓存，验证 loadSkillTab / statusFor 绝对零网络
	_ = os.RemoveAll(skill.ExternalCacheTreeDir(cacheDir, up.LastSyncedSHA256))
	hitsBefore := hits.Load()

	tab = loadSkillTab(t, tab)
	if hits.Load() != hitsBefore {
		t.Fatalf("expected 0 network calls on TUI load/statusFor for uncached external skill, got %d", hits.Load()-hitsBefore)
	}
	if len(tab.status) == 0 || tab.status[0].State != "not applied (remote)" {
		t.Fatalf("expected 'not applied (remote)' for uncached external skill, got %+v", tab.status)
	}

	// 列表显示 [ext] 徽章
	lines := tab.skillLines(100)
	if len(lines) == 0 || !strings.Contains(lines[0], "[ext]") {
		t.Fatalf("expected [ext] badge in skillLines, got %v", lines)
	}

	// openDetail 展示 mode=external 与 local cache miss 且不触网
	nextTab, _ := tab.openDetail()
	tab = nextTab.(*skillTab)
	if hits.Load() != hitsBefore {
		t.Fatalf("expected 0 network calls on openDetail for uncached external skill")
	}
	if tab.detail == nil || !strings.Contains(strings.Join(tab.detail.lines, "\n"), "storage mode: external") {
		t.Fatalf("expected external detail overlay, got %+v", tab.detail)
	}
	tab.detail = nil

	// enterPlanForVersion 在未缓存时返回异步 cmd，驱动后打开计划页并落盘 apply
	tab.focus = skillPaneList
	_, cmd := tab.enterPlanForVersion("apply", true, "")
	if cmd == nil {
		t.Fatalf("expected async fetch cmd when external skill cache misses")
	}
	tab = flushTab(tab, cmd).(*skillTab)
	if tab.mode != skillModePlan || len(tab.planItems) == 0 {
		t.Fatalf("expected skillModePlan after async fetch, got mode=%v items=%d", tab.mode, len(tab.planItems))
	}
	tab = flushTab(tab, tab.executePlan()).(*skillTab)
	if _, err := os.Stat(filepath.Join(home, ".agents", "skills", "archify", "SKILL.md")); err != nil {
		t.Fatalf("expected archify applied to .agents/skills: %v", err)
	}
}

func TestSkillTabExternalPullPlanAndToastSummary(t *testing.T) {
	tab, _ := newSkillTestTab(t)
	cacheDir := t.TempDir()

	sha := "7d0e1a6000000000000000000000000000000000"
	body := "---\nname: session-wrap\n---\n# v1\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/org/skills/commits/HEAD":
			_, _ = w.Write([]byte(sha))
		case "/repos/org/skills/tarball/" + sha:
			tb := buildTUITestTarGz(t, map[string]string{
				"skills-main/":                      "",
				"skills-main/session-wrap/":         "",
				"skills-main/session-wrap/SKILL.md": body,
			})
			w.Header().Set("Content-Type", "application/gzip")
			_, _ = w.Write(tb)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fetchOpts := skill.FetchOptions{
		HTTPClient:    srv.Client(),
		GitHubAPIBase: srv.URL,
		CacheDir:      cacheDir,
	}
	tab.mgr.SkillFetch = fetchOpts

	entry, err := tab.mgr.Skill.Add(skill.AddOptions{
		ID:          "session-wrap",
		Group:       "public",
		StorageMode: storage.SkillStorageExternal,
		Upstream:    "github://org/skills/session-wrap",
		Fetch:       fetchOpts,
	})
	if err != nil {
		t.Fatalf("add external skill: %v", err)
	}
	up, _ := entry.ExternalUpstream()
	_ = os.RemoveAll(skill.ExternalCacheTreeDir(cacheDir, up.LastSyncedSHA256))

	tab = loadSkillTab(t, tab)
	tab.focus = skillPaneList

	sha = "c278f33000000000000000000000000000000000"
	body = "---\nname: session-wrap\n---\n# v2\n"

	// 1. 触发 pull plan 检查，验证计划页展示指针与 tree sha256 变更，不含 +0 ~0 -0 和 (unversioned)
	nextTab, cmd := tab.triggerCheckUpstream(false, true, nil)
	tab = nextTab.(*skillTab)
	if cmd == nil {
		t.Fatalf("expected async check cmd for pull plan")
	}
	tab = flushTab(tab, cmd).(*skillTab)
	if tab.mode != skillModePullPlan || tab.pullPlan == nil {
		t.Fatalf("expected skillModePullPlan, got mode=%v plan=%v", tab.mode, tab.pullPlan)
	}
	planView := tab.renderPullPlan()
	for _, want := range []string{
		"version: 7d0e1a6 -> c278f33",
		"pointer: 7d0e1a6 -> c278f33",
		"tree sha256 changed",
		"external pointer will be updated",
	} {
		if !strings.Contains(planView, want) {
			t.Fatalf("renderPullPlan missing %q:\n%s", want, planView)
		}
	}
	if strings.Contains(planView, "+0 ~0 -0") || strings.Contains(planView, "(unversioned)") {
		t.Fatalf("renderPullPlan must not contain misleading summary:\n%s", planView)
	}

	// 2. 确认执行 pull，验证结果 toast 文案
	_, pullCmd := tab.handlePullPlanKey("y")
	if pullCmd == nil {
		t.Fatalf("expected pull execution cmd")
	}
	msg, ok := pullCmd().(skillReloadMsg)
	if !ok {
		t.Fatalf("expected skillReloadMsg from pullCmd")
	}
	for _, want := range []string{
		"pulled session-wrap: 7d0e1a6 -> c278f33",
		"pointer: 7d0e1a6 -> c278f33",
		"tree sha256 changed",
	} {
		if !strings.Contains(msg.toast, want) {
			t.Fatalf("pull toast missing %q: %q", want, msg.toast)
		}
	}
	if strings.Contains(msg.toast, "+0 ~0 -0") {
		t.Fatalf("pull toast must not contain +0 ~0 -0: %q", msg.toast)
	}
}
