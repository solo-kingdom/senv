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
