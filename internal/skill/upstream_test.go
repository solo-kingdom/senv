package skill

import (
	"archive/tar"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeUpstreamTestSkillDir(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	content := "---\nname: " + name + "\n---\n\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestUpstreamDirectoryAddCheckAndPullPreservesExtraInfo(t *testing.T) {
	mgr, _ := newTestManager(t)
	home := t.TempDir()
	upDir := filepath.Join(home, "repos", "transit")
	if err := os.MkdirAll(filepath.Join(upDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	v1MD := "---\nname: transit\nmetadata:\n  version: \"1.0.0\"\n---\n\n# Transit v1\n"
	if err := os.WriteFile(filepath.Join(upDir, "SKILL.md"), []byte(v1MD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upDir, "scripts", "run.sh"), []byte("#!/bin/sh\necho v1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	upstreamRef := "~/repos/transit"
	entry, err := mgr.Add(AddOptions{
		ID:          "transit",
		Group:       "tools",
		Description: "Transit skill",
		ExtraInfo:   "## Local Instance\nBase: https://transit.lan",
		Upstream:    upstreamRef,
		Fetch:       FetchOptions{HomeDir: home},
	})
	if err != nil {
		t.Fatalf("Add from upstream: %v", err)
	}
	if entry.Upstream != upstreamRef || entry.CurrentVersion != "1.0.0" {
		t.Fatalf("entry = %+v", entry)
	}

	// 未改上游：up-to-date
	chk, err := mgr.CheckUpstream(context.Background(), "transit", FetchOptions{HomeDir: home})
	if err != nil {
		t.Fatalf("CheckUpstream(1): %v", err)
	}
	if chk.Status != UpstreamUpToDate || !chk.Diff.Empty() {
		t.Fatalf("want up-to-date, got %+v", chk)
	}

	// 修改上游目录：改 SKILL.md（未 bump version，仍是 1.0.0）+ 新增文件 + 删除旧脚本
	v1bMD := "---\nname: transit\nmetadata:\n  version: \"1.0.0\"\n---\n\n# Transit v1 updated\n"
	if err := os.WriteFile(filepath.Join(upDir, "SKILL.md"), []byte(v1bMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upDir, "notes.md"), []byte("extra notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(upDir, "scripts", "run.sh")); err != nil {
		t.Fatal(err)
	}

	chk2, err := mgr.CheckUpstream(context.Background(), "transit", FetchOptions{HomeDir: home})
	if err != nil {
		t.Fatalf("CheckUpstream(2): %v", err)
	}
	if chk2.Status != UpstreamOutdated {
		t.Fatalf("want outdated, got %+v", chk2)
	}
	if chk2.NextVersion != "1.0.0-2" {
		t.Fatalf("expected revision bump 1.0.0-2 when upstream didn't bump version, got %q", chk2.NextVersion)
	}
	if chk2.Diff.Summary() != "+1 ~1 -1" {
		t.Fatalf("diff = %+v (summary %q)", chk2.Diff, chk2.Diff.Summary())
	}

	// Pull 复用 Prepared，保留 extra_info/group/description/upstream，且旧快照 1.0.0 完好
	pulled, err := mgr.PullUpstream(context.Background(), "transit", PullOptions{
		Fetch:    FetchOptions{HomeDir: home},
		Prepared: chk2,
	})
	if err != nil {
		t.Fatalf("PullUpstream: %v", err)
	}
	if !pulled.Updated || pulled.PreviousVersion != "1.0.0" || pulled.NewVersion != "1.0.0-2" {
		t.Fatalf("pulled = %+v", pulled)
	}
	if pulled.Entry.ExtraInfo != "## Local Instance\nBase: https://transit.lan" ||
		pulled.Entry.Group != "tools" ||
		pulled.Entry.Description != "Transit skill" ||
		pulled.Entry.Upstream != upstreamRef {
		t.Fatalf("metadata lost after pull: %+v", pulled.Entry)
	}
	if len(pulled.Entry.Versions) != 2 {
		t.Fatalf("expected 2 preserved versions, got %+v", pulled.Entry.Versions)
	}
	// 验证旧版本 1.0.0 快照仍可读取且是旧内容
	_, oldArc, _, err := mgr.ArchiveVersion("transit", "1.0.0")
	if err != nil {
		t.Fatalf("ArchiveVersion(1.0.0): %v", err)
	}
	oldInfo, err := Validate(oldArc, "transit")
	if err != nil || !strings.Contains(string(oldInfo.SkillMD), "# Transit v1\n") {
		t.Fatalf("old snapshot corrupted: %v", err)
	}

	// 再次 Check 应回到 up-to-date
	chk3, err := mgr.CheckUpstream(context.Background(), "transit", FetchOptions{HomeDir: home})
	if err != nil || chk3.Status != UpstreamUpToDate {
		t.Fatalf("after pull want up-to-date, got %+v, err=%v", chk3, err)
	}
}

func TestUpstreamSingleFileAndMissingPath(t *testing.T) {
	mgr, _ := newTestManager(t)
	home := t.TempDir()
	singleFile := filepath.Join(home, "vanta", "skill.md")
	if err := os.MkdirAll(filepath.Dir(singleFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(singleFile, []byte("---\nname: vanta\n---\n# v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	entry, err := mgr.Add(AddOptions{
		ID:       "vanta",
		Upstream: "~/vanta/skill.md",
		Fetch:    FetchOptions{HomeDir: home},
	})
	if err != nil {
		t.Fatalf("Add single file upstream: %v", err)
	}
	if entry.CurrentVersion != "v1" {
		t.Fatalf("want v1, got %q", entry.CurrentVersion)
	}

	// 删掉本地文件模拟未克隆该仓的机器
	if err := os.Remove(singleFile); err != nil {
		t.Fatal(err)
	}
	chk, err := mgr.CheckUpstream(context.Background(), "vanta", FetchOptions{HomeDir: home})
	if err != nil {
		t.Fatalf("CheckUpstream missing: %v", err)
	}
	if chk.Status != UpstreamMissing {
		t.Fatalf("want missing, got %+v", chk)
	}
}

func TestUpstreamHTTPFetchSecurityAndHeaderVersion(t *testing.T) {
	mgr, _ := newTestManager(t)

	currentBody := "---\nname: vanta\n---\n# Vanta HTTP v1\n"
	currentHeaderVer := "abc123def456"
	contentType := "text/markdown; charset=utf-8"
	statusCode := http.StatusOK

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect-public-http" {
			http.Redirect(w, r, "http://example.com/skill.md", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", contentType)
		if currentHeaderVer != "" {
			w.Header().Set("X-Skill-Version", currentHeaderVer)
		}
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(currentBody))
	}))
	defer srv.Close()

	// 公网明文 http 默认拒绝
	t.Setenv(allowInsecureUpstreamHTTPEnv, "")
	if _, err := ValidateUpstreamAccess("http://example.com/skill.md"); err == nil {
		t.Fatal("public plaintext http must be rejected by default")
	}
	if _, err := ValidateUpstreamAccess("http://vanta.lan/skill.md"); err != nil {
		t.Fatalf("internal .lan http should be allowed: %v", err)
	}

	// 首次通过 HTTP 上游入库，识别 X-Skill-Version 头
	entry, err := mgr.Add(AddOptions{
		ID:       "vanta",
		Upstream: srv.URL + "/skill.md",
		Fetch:    FetchOptions{HTTPClient: srv.Client()},
	})
	if err != nil {
		t.Fatalf("Add from HTTP upstream: %v", err)
	}
	if entry.CurrentVersion != "abc123def456" {
		t.Fatalf("want version from X-Skill-Version, got %q", entry.CurrentVersion)
	}

	// 服务端升级内容与版本头
	currentBody = "---\nname: vanta\n---\n# Vanta HTTP v2\n"
	currentHeaderVer = "fed654cba321"
	pulled, err := mgr.PullUpstream(context.Background(), "vanta", PullOptions{
		Fetch: FetchOptions{HTTPClient: srv.Client()},
	})
	if err != nil {
		t.Fatalf("PullUpstream HTTP: %v", err)
	}
	if !pulled.Updated || pulled.NewVersion != "fed654cba321" {
		t.Fatalf("pulled = %+v", pulled)
	}

	// 拒绝重定向到公网明文 HTTP
	if _, err := FetchUpstream(context.Background(), srv.URL+"/redirect-public-http", "vanta", FetchOptions{HTTPClient: srv.Client()}); err == nil {
		t.Fatal("redirect to public plaintext http must be rejected")
	}

	// 拒绝 text/html 响应
	contentType = "text/html; charset=utf-8"
	if _, err := FetchUpstream(context.Background(), srv.URL+"/skill.md", "vanta", FetchOptions{HTTPClient: srv.Client()}); err == nil {
		t.Fatal("HTML response must be rejected")
	}
	contentType = "text/markdown"

	// 拒绝 name 不匹配的远端响应
	currentBody = "---\nname: other-skill\n---\n# Wrong\n"
	if _, err := FetchUpstream(context.Background(), srv.URL+"/skill.md", "vanta", FetchOptions{HTTPClient: srv.Client()}); err == nil {
		t.Fatal("mismatched frontmatter name must be rejected")
	}
}

func TestUpstreamEditAndForcePreservation(t *testing.T) {
	mgr, _ := newTestManager(t)
	src := writeUpstreamTestSkillDir(t, "demo", "body 1")
	if _, err := mgr.Add(AddOptions{ID: "demo", SourceDir: src}); err != nil {
		t.Fatal(err)
	}

	// 未绑定 upstream 时 check 返回 no-upstream
	chk, err := mgr.CheckUpstream(context.Background(), "demo", FetchOptions{})
	if err != nil || chk.Status != UpstreamNoUpstream {
		t.Fatalf("want no-upstream, got %+v, err=%v", chk, err)
	}

	// Edit 绑定 upstream
	edited, err := mgr.Edit(EditOptions{ID: "demo", UpstreamSet: true, Upstream: src})
	if err != nil || edited.Upstream != filepath.ToSlash(filepath.Clean(src)) {
		t.Fatalf("Edit bind upstream = %+v, err=%v", edited, err)
	}

	// Add --force 未传 Upstream 时保留已绑定的 upstream
	src2 := writeUpstreamTestSkillDir(t, "demo", "body 2")
	forced, err := mgr.Add(AddOptions{ID: "demo", SourceDir: src2, Force: true})
	if err != nil {
		t.Fatalf("Add --force: %v", err)
	}
	if forced.Upstream != edited.Upstream {
		t.Fatalf("Add --force must preserve upstream: got %q, want %q", forced.Upstream, edited.Upstream)
	}

	// Edit 清空 upstream
	cleared, err := mgr.Edit(EditOptions{ID: "demo", UpstreamSet: true, Upstream: ""})
	if err != nil || cleared.Upstream != "" {
		t.Fatalf("Edit clear upstream = %+v, err=%v", cleared, err)
	}
}

func TestDiffArchivesLegacyUncompressedTarHasNoFalsePositive(t *testing.T) {
	skillMD := []byte("---\nname: legacy\n---\n# same content\n")
	// 构造存量未压缩 ustar tar
	var rawTar bytes.Buffer
	tw := tar.NewWriter(&rawTar)
	if err := tw.WriteHeader(&tar.Header{
		Typeflag: tar.TypeReg,
		Name:     SkillFileName,
		Mode:     0o644,
		Size:     int64(len(skillMD)),
		ModTime:  time.Unix(0, 0),
		Format:   tar.FormatUSTAR,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(skillMD); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	gzArc, err := PackSingleSkillMD(skillMD)
	if err != nil {
		t.Fatal(err)
	}
	changed, diff, err := DiffArchives(rawTar.Bytes(), gzArc)
	if err != nil {
		t.Fatalf("DiffArchives: %v", err)
	}
	if changed || !diff.Empty() {
		t.Fatalf("legacy tar vs gzip tar with same bytes should not report drift: changed=%v diff=%+v", changed, diff)
	}
}
