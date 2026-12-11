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

	"github.com/wii/senv/internal/storage"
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

func TestUpstreamRootDirectoryAddCheckAndPullPreservesExtraInfo(t *testing.T) {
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
		ID:            "transit",
		Group:         "tools",
		Description:   "Transit skill",
		ExtraInfo:     "## Local Instance\nBase: https://transit.lan",
		Upstream:      upstreamRef,
		UpstreamMount: storage.SkillUpstreamRootMount,
		Fetch:         FetchOptions{HomeDir: home},
	})
	if err != nil {
		t.Fatalf("Add from root upstream: %v", err)
	}
	if len(entry.Upstreams) != 1 || entry.Upstreams[0].Source != upstreamRef || !entry.Upstreams[0].IsRoot() || entry.CurrentVersion != "1.0.0" {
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

	// Pull 复用 Prepared，保留 extra_info/group/description/upstreams，且旧快照 1.0.0 完好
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
		len(pulled.Entry.Upstreams) != 1 || pulled.Entry.Upstreams[0].Source != upstreamRef {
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

func TestUpstreamReferenceStubAndMultiUpstreamLifecycle(t *testing.T) {
	mgr, _ := newTestManager(t)
	home := t.TempDir()

	// 1. 无 --source 默认 reference 模式新建 lwiki（自动生成薄壳根 SKILL.md + 挂 references/llmwiki/）
	llmwikiFile := filepath.Join(home, "llmwiki", "skill.md")
	if err := os.MkdirAll(filepath.Dir(llmwikiFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(llmwikiFile, []byte("# LLMWiki Upstream Reference\nNo frontmatter name required.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lwikiEntry, err := mgr.Add(AddOptions{
		ID:           "lwiki",
		Description:  "Personal wiki.lan wrapper",
		Upstream:     "~/llmwiki/skill.md",
		UpstreamName: "llmwiki",
		Fetch:        FetchOptions{HomeDir: home},
	})
	if err != nil {
		t.Fatalf("Add reference stub: %v", err)
	}
	if len(lwikiEntry.Upstreams) != 1 || lwikiEntry.Upstreams[0].Mount != "references/llmwiki" || lwikiEntry.Upstreams[0].LastSyncedSHA256 == "" {
		t.Fatalf("lwiki upstreams = %+v", lwikiEntry.Upstreams)
	}
	_, lwikiArc, _, err := mgr.ArchiveVersion("lwiki", "")
	if err != nil {
		t.Fatal(err)
	}
	_, lwikiFiles, _, err := ReadArchiveFilesWithModes(lwikiArc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lwikiFiles["SKILL.md"]), "references/llmwiki/SKILL.md") {
		t.Fatalf("stub root SKILL.md missing reference link: %s", string(lwikiFiles["SKILL.md"]))
	}
	if !strings.Contains(string(lwikiFiles["references/llmwiki/SKILL.md"]), "LLMWiki Upstream Reference") {
		t.Fatalf("mounted reference content missing: %s", string(lwikiFiles["references/llmwiki/SKILL.md"]))
	}

	// 2. 多上游聚合 skill（publish 形态）：自有根 SKILL.md + 公共脚本 + 本地目录上游 + HTTP 上游 + 缺失本地上游
	pubDir := filepath.Join(home, "publish-src")
	if err := os.MkdirAll(filepath.Join(pubDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	rootMD := "---\nname: publish\ndescription: Unified publishing router\n---\n\n# Publish Router\n"
	if err := os.WriteFile(filepath.Join(pubDir, "SKILL.md"), []byte(rootMD), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pubDir, "scripts", "preflight.py"), []byte("#!/usr/bin/env python3\nprint('ok')\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	blogUpDir := filepath.Join(home, "repos", "solo-blog")
	if err := os.MkdirAll(filepath.Join(blogUpDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blogUpDir, "SKILL.md"), []byte("---\nname: solo-blog\nversion: 1.0.0\n---\n# Blog v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blogUpDir, "scripts", "mcp.sh"), []byte("#!/bin/sh\necho blog1\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	transitBody := "---\nname: transit\nversion: 2.0.0\n---\n# Transit v2\n"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown")
		_, _ = w.Write([]byte(transitBody))
	}))
	defer srv.Close()

	if _, err := mgr.Add(AddOptions{
		ID:        "publish",
		SourceDir: pubDir,
	}); err != nil {
		t.Fatalf("Add publish base: %v", err)
	}
	if _, err := mgr.AddUpstream("publish", storage.SkillUpstream{
		Name:   "solo-blog",
		Source: "~/repos/solo-blog",
	}); err != nil {
		t.Fatalf("AddUpstream solo-blog: %v", err)
	}
	if _, err := mgr.AddUpstream("publish", storage.SkillUpstream{
		Name:   "transit",
		Source: srv.URL + "/skill.md",
	}); err != nil {
		t.Fatalf("AddUpstream transit: %v", err)
	}
	if _, err := mgr.AddUpstream("publish", storage.SkillUpstream{
		Name:   "missing-sub",
		Source: "~/repos/does-not-exist",
	}); err != nil {
		t.Fatalf("AddUpstream missing-sub: %v", err)
	}

	fetchOpts := FetchOptions{HomeDir: home, HTTPClient: srv.Client()}
	chk, err := mgr.CheckUpstream(context.Background(), "publish", fetchOpts)
	if err != nil {
		t.Fatalf("CheckUpstream publish: %v", err)
	}
	if chk.Status != UpstreamOutdated || chk.NextVersion != "v2" || len(chk.Upstreams) != 3 {
		t.Fatalf("unexpected check result: %+v", chk)
	}

	// 单次 Pull 合并 solo-blog + transit 到 1 个新父版本 v2，并容忍 missing-sub 跳过
	pulled, err := mgr.PullUpstream(context.Background(), "publish", PullOptions{
		Fetch:    fetchOpts,
		Prepared: chk,
	})
	if err != nil {
		t.Fatalf("PullUpstream publish: %v", err)
	}
	if !pulled.Updated || pulled.PreviousVersion != "v1" || pulled.NewVersion != "v2" {
		t.Fatalf("pulled = %+v", pulled)
	}
	if len(pulled.UpdatedUpstreams) != 2 || len(pulled.SkippedMissing) != 1 || pulled.SkippedMissing[0] != "missing-sub" {
		t.Fatalf("updated=%v skippedMissing=%v", pulled.UpdatedUpstreams, pulled.SkippedMissing)
	}
	// 验证父根 SKILL.md、自有脚本、两个挂载子树完好共存
	_, pubArc, _, err := mgr.ArchiveVersion("publish", "")
	if err != nil {
		t.Fatal(err)
	}
	_, pubFiles, pubExec, err := ReadArchiveFilesWithModes(pubArc)
	if err != nil {
		t.Fatal(err)
	}
	if string(pubFiles["SKILL.md"]) != rootMD {
		t.Fatalf("root SKILL.md was modified: %q", string(pubFiles["SKILL.md"]))
	}
	if !pubExec["scripts/preflight.py"] || !pubExec["references/solo-blog/scripts/mcp.sh"] {
		t.Fatalf("exec modes not preserved: %+v", pubExec)
	}
	if !strings.Contains(string(pubFiles["references/transit/SKILL.md"]), "# Transit v2") {
		t.Fatalf("transit mount missing: %+v", pubFiles)
	}

	// 3. 本地修改挂载子树 → 下次上游变更触发 UpstreamConflict；默认拒绝覆盖，--force 放行
	if err := os.MkdirAll(filepath.Join(pubDir, "references", "transit"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pubDir, "references", "transit", "SKILL.md"), []byte("# Local hand-edited transit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Add(AddOptions{ID: "publish", SourceDir: pubDir, Force: true}); err != nil {
		t.Fatalf("Add --force local edit: %v", err)
	}
	// 上游 transit 也更新
	transitBody = "---\nname: transit\nversion: 2.1.0\n---\n# Transit v2.1\n"
	chkConf, err := mgr.CheckUpstreamWithOptions(context.Background(), "publish", CheckOptions{
		Fetch:     fetchOpts,
		Upstreams: []string{"transit"},
	})
	if err != nil {
		t.Fatalf("CheckUpstream conflict: %v", err)
	}
	if chkConf.Status != UpstreamConflict || !chkConf.Upstreams[0].LocalModified {
		t.Fatalf("expected conflict on locally modified mount, got %+v", chkConf)
	}
	// 默认不带 Force 时拒绝覆盖
	if _, err := mgr.PullUpstream(context.Background(), "publish", PullOptions{
		Fetch:     fetchOpts,
		Upstreams: []string{"transit"},
	}); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("expected conflict error mentioning --force, got %v", err)
	}
	// 带 Force=true 时允许覆盖并推进父版本
	forcedPull, err := mgr.PullUpstream(context.Background(), "publish", PullOptions{
		Fetch:     fetchOpts,
		Upstreams: []string{"transit"},
		Force:     true,
	})
	if err != nil || !forcedPull.Updated {
		t.Fatalf("Force pull failed: res=%+v err=%v", forcedPull, err)
	}
	_, afterForceArc, _, err := mgr.ArchiveVersion("publish", "")
	if err != nil {
		t.Fatal(err)
	}
	_, afterForceFiles, _, err := ReadArchiveFilesWithModes(afterForceArc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(afterForceFiles["references/transit/SKILL.md"]), "# Transit v2.1") {
		t.Fatalf("transit mount not updated after force pull: %q", string(afterForceFiles["references/transit/SKILL.md"]))
	}

	// 4. EditUpstream / RemoveUpstream
	newMount := "references/blog-custom"
	edited, err := mgr.EditUpstream("publish", "solo-blog", nil, &newMount)
	if err != nil {
		t.Fatalf("EditUpstream: %v", err)
	}
	uBlog, ok := edited.FindUpstream("solo-blog")
	if !ok || uBlog.Mount != "references/blog-custom" || uBlog.LastSyncedSHA256 != "" {
		t.Fatalf("EditUpstream should update mount and clear last_synced_sha256: %+v", uBlog)
	}
	removed, err := mgr.RemoveUpstream("publish", "missing-sub")
	if err != nil || len(removed.Upstreams) != 2 {
		t.Fatalf("RemoveUpstream: entry=%+v err=%v", removed, err)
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
		ID:            "vanta",
		Upstream:      "~/vanta/skill.md",
		UpstreamMount: storage.SkillUpstreamRootMount,
		Fetch:         FetchOptions{HomeDir: home},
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

	// 首次通过单根 HTTP 上游入库，识别 X-Skill-Version 头
	entry, err := mgr.Add(AddOptions{
		ID:            "vanta",
		Upstream:      srv.URL + "/skill.md",
		UpstreamMount: storage.SkillUpstreamRootMount,
		Fetch:         FetchOptions{HTTPClient: srv.Client()},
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

	// 单根模式拒绝 name 不匹配的远端响应；reference 模式放行异名
	currentBody = "---\nname: other-skill\n---\n# Wrong\n"
	if _, err := FetchUpstream(context.Background(), srv.URL+"/skill.md", "vanta", FetchOptions{HTTPClient: srv.Client()}); err == nil {
		t.Fatal("mismatched frontmatter name must be rejected in root mode")
	}
	if _, err := FetchUpstreamSpec(context.Background(), "vanta", storage.SkillUpstream{
		Name:   "other-ref",
		Source: srv.URL + "/skill.md",
		Mount:  "references/other-ref",
	}, FetchOptions{HTTPClient: srv.Client()}); err != nil {
		t.Fatalf("reference mode should allow different frontmatter name, got %v", err)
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

	// Edit 绑定单条 upstream（默认挂载 references/demo）
	edited, err := mgr.Edit(EditOptions{ID: "demo", UpstreamSet: true, Upstream: src})
	if err != nil || len(edited.Upstreams) != 1 ||
		edited.Upstreams[0].Source != filepath.ToSlash(filepath.Clean(src)) ||
		edited.Upstreams[0].Mount != "references/demo" {
		t.Fatalf("Edit bind upstream = %+v, err=%v", edited, err)
	}

	// Add --force 未传 Upstreams 时保留已绑定的 upstreams
	src2 := writeUpstreamTestSkillDir(t, "demo", "body 2")
	forced, err := mgr.Add(AddOptions{ID: "demo", SourceDir: src2, Force: true})
	if err != nil {
		t.Fatalf("Add --force: %v", err)
	}
	if len(forced.Upstreams) != 1 || forced.Upstreams[0].Source != edited.Upstreams[0].Source {
		t.Fatalf("Add --force must preserve upstreams: got %+v, want %+v", forced.Upstreams, edited.Upstreams)
	}

	// 绑定第 2 条后，旧单值 Edit --upstream 应报错防误覆盖，清空（空串）仍允许
	if _, err := mgr.AddUpstream("demo", storage.SkillUpstream{Name: "extra", Source: src2}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Edit(EditOptions{ID: "demo", UpstreamSet: true, Upstream: src}); err == nil {
		t.Fatal("Edit single upstream on multi-upstream skill should fail")
	}

	// Edit 清空全部 upstreams
	cleared, err := mgr.Edit(EditOptions{ID: "demo", UpstreamSet: true, Upstream: ""})
	if err != nil || len(cleared.Upstreams) != 0 {
		t.Fatalf("Edit clear upstreams = %+v, err=%v", cleared, err)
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
