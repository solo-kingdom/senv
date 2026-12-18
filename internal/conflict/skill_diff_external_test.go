package conflict

import (
	"strings"
	"testing"
	"time"

	"github.com/wii/senv/internal/storage"
)

func TestRenderSkillIndexDiff_ExternalModeAndUpstreamPin(t *testing.T) {
	now := time.Now().UTC()
	local := storage.NewSkillIndex()
	local.Skills["archify"] = storage.SkillEntry{
		ID:            "archify",
		Group:         "public",
		StorageMode:   storage.SkillStorageExternal,
		ExternalFiles: 671,
		ExternalSize:  25_000_000,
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
	remote := storage.NewSkillIndex()
	remote.Skills["archify"] = storage.SkillEntry{
		ID:            "archify",
		Group:         "public",
		StorageMode:   storage.SkillStorageExternal,
		ExternalFiles: 671,
		ExternalSize:  25_000_000,
		Upstreams: []storage.SkillUpstream{{
			Name:                  "archify",
			Source:                "github://tt-a1i/archify/archify",
			Mount:                 storage.SkillUpstreamRootMount,
			LastSyncedSHA256:      strings.Repeat("b", 64),
			LastSyncedFingerprint: strings.Repeat("2", 40),
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	lJSON, err := storage.ToJSON(local)
	if err != nil {
		t.Fatal(err)
	}
	rJSON, err := storage.ToJSON(remote)
	if err != nil {
		t.Fatal(err)
	}
	diff := RenderSkillIndexDiff(lJSON, rJSON)
	if strings.Contains(diff, "no semantic differences") {
		t.Fatalf("expected upstream pin diff, got:\n%s", diff)
	}
	if !strings.Contains(diff, "archify upstreams:") {
		t.Fatalf("expected upstreams diff line, got:\n%s", diff)
	}

	// Test bundled <-> external mode diff
	remote2 := storage.NewSkillIndex()
	remote2.Skills["archify"] = storage.SkillEntry{
		ID:            "archify",
		Group:         "public",
		EncryptedFile: "skills/public/archify.enc",
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	r2JSON, err := storage.ToJSON(remote2)
	if err != nil {
		t.Fatal(err)
	}
	diff2 := RenderSkillIndexDiff(lJSON, r2JSON)
	if !strings.Contains(diff2, "archify storage_mode: local=external remote=bundled") {
		t.Fatalf("expected storage_mode diff line, got:\n%s", diff2)
	}
}
