package storage

import (
	"strings"
	"testing"
	"time"
)

func validExternalGitHubEntry(id string) SkillEntry {
	now := time.Now().UTC().Truncate(time.Second)
	return SkillEntry{
		ID:            id,
		Group:         "public",
		StorageMode:   SkillStorageExternal,
		ExternalFiles: 3,
		ExternalSize:  2048,
		Upstreams: []SkillUpstream{{
			Name:                  id,
			Source:                "github://tt-a1i/archify/archify",
			Mount:                 SkillUpstreamRootMount,
			LastSyncedSHA256:      strings.Repeat("a", 64),
			LastSyncedFingerprint: strings.Repeat("b", 40),
			LastSyncedVersion:     "1.0.0",
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func TestNormalizeSkillIndex_ExternalModeValidAndOmitEncryptedFile(t *testing.T) {
	idx := NewSkillIndex()
	idx.Skills["archify"] = validExternalGitHubEntry("archify")

	norm, err := normalizeSkillIndex(idx)
	if err != nil {
		t.Fatalf("normalizeSkillIndex external valid entry failed: %v", err)
	}
	got := norm.Skills["archify"]
	if !got.IsExternal() {
		t.Fatalf("expected IsExternal=true, got mode=%q", got.StorageMode)
	}
	if got.EncryptedFile != "" {
		t.Fatalf("expected empty EncryptedFile for external skill, got %q", got.EncryptedFile)
	}
	raw, err := ToJSON(norm)
	if err != nil {
		t.Fatalf("ToJSON failed: %v", err)
	}
	if strings.Contains(string(raw), `"encrypted_file"`) {
		t.Fatalf("external skill JSON should omit encrypted_file for old-client read compatibility, got:\n%s", string(raw))
	}
	if !strings.Contains(string(raw), `"storage_mode": "external"`) {
		t.Fatalf("expected storage_mode=external in JSON, got:\n%s", string(raw))
	}
}

func TestNormalizeSkillIndex_ExternalModeRejectsInvalidInvariants(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*SkillEntry)
		want   string
	}{
		{
			name:   "encrypted_file set",
			mutate: func(e *SkillEntry) { e.EncryptedFile = "skills/public/archify.enc" },
			want:   "must not set encrypted_file",
		},
		{
			name: "versions set",
			mutate: func(e *SkillEntry) {
				e.CurrentVersion = "v1"
				e.Versions = []SkillVersion{{Version: "v1", Size: 100, SHA256: strings.Repeat("a", 64)}}
			},
			want: "must not have archive versions",
		},
		{
			name:   "no upstreams",
			mutate: func(e *SkillEntry) { e.Upstreams = nil },
			want:   "requires exactly one root upstream",
		},
		{
			name:   "non-root mount",
			mutate: func(e *SkillEntry) { e.Upstreams[0].Mount = "references/archify" },
			want:   "requires exactly one root upstream",
		},
		{
			name:   "local path upstream",
			mutate: func(e *SkillEntry) { e.Upstreams[0].Source = "~/code/archify" },
			want:   "must be a remote source",
		},
		{
			name:   "missing last_synced_sha256",
			mutate: func(e *SkillEntry) { e.Upstreams[0].LastSyncedSHA256 = "" },
			want:   "last_synced_sha256",
		},
		{
			name:   "github missing 40-char commit sha",
			mutate: func(e *SkillEntry) { e.Upstreams[0].LastSyncedFingerprint = "not-a-sha" },
			want:   "40-char hex commit SHA",
		},
		{
			name:   "external_files zero",
			mutate: func(e *SkillEntry) { e.ExternalFiles = 0 },
			want:   "external_files >= 1",
		},
		{
			name:   "external_size negative",
			mutate: func(e *SkillEntry) { e.ExternalSize = -1 },
			want:   "external_size must be >= 0",
		},
		{
			name:   "invalid storage_mode",
			mutate: func(e *SkillEntry) { e.StorageMode = "remote" },
			want:   "invalid skill storage_mode",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			idx := NewSkillIndex()
			e := validExternalGitHubEntry("archify")
			tc.mutate(&e)
			idx.Skills["archify"] = e
			_, err := normalizeSkillIndex(idx)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got: %v", tc.want, err)
			}
		})
	}
}

func TestNormalizeSkillIndex_BundledRejectsExternalMetricsAndNormalizesMode(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	idx := NewSkillIndex()
	idx.Skills["demo"] = SkillEntry{
		ID:          "demo",
		Group:       "default",
		StorageMode: SkillStorageBundled,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	norm, err := normalizeSkillIndex(idx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if norm.Skills["demo"].StorageMode != "" {
		t.Fatalf("expected bundled mode normalized to empty string, got %q", norm.Skills["demo"].StorageMode)
	}
	if norm.Skills["demo"].EncryptedFile != "skills/default/demo.enc" {
		t.Fatalf("unexpected encrypted_file: %q", norm.Skills["demo"].EncryptedFile)
	}

	idx2 := NewSkillIndex()
	idx2.Skills["demo"] = SkillEntry{
		ID:            "demo",
		Group:         "default",
		ExternalFiles: 5,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if _, err := normalizeSkillIndex(idx2); err == nil || !strings.Contains(err.Error(), "bundled skill must not set") {
		t.Fatalf("expected bundled external_files rejection, got: %v", err)
	}
}
