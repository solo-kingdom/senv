package conflict

import (
	"testing"
	"time"

	"github.com/wii/senv/internal/storage"
)

func TestMergeText3WayConcurrentAppends(t *testing.T) {
	// 复现真实 msabj vs iship 场景：base 末尾无换行符，两台设备各自追加多条偏好。
	base := "# 偏好\n- 2026-12-09：规则 A"
	remote := base + "\n- 2026-12-10：远端规则 1\n- 2026-12-11：远端规则 2"
	local := base + "\n- 2026-12-10：本地规则 1\n- 2026-12-10：本地规则 2"

	merged, ok := MergeText3Way(base, local, remote)
	if !ok {
		t.Fatal("concurrent appends should auto-merge")
	}
	want := base + "\n- 2026-12-10：远端规则 1\n- 2026-12-11：远端规则 2\n- 2026-12-10：本地规则 1\n- 2026-12-10：本地规则 2"
	if merged != want {
		t.Fatalf("merged mismatch:\ngot:\n%s\nwant:\n%s", merged, want)
	}
}

func TestMergeText3WayIdenticalAppendDeduplicated(t *testing.T) {
	base := "line1\n"
	local := "line1\nline2\n"
	remote := "line1\nline2\n"
	merged, ok := MergeText3Way(base, local, remote)
	if !ok || merged != "line1\nline2\n" {
		t.Fatalf("got (%q, %v)", merged, ok)
	}
}

func TestMergeText3WayNonOverlappingEdits(t *testing.T) {
	base := "a\nb\nc\nd\ne\n"
	local := "a-local\nb\nc\nd\ne\n"
	remote := "a\nb\nc\nd\ne-remote\n"

	merged, ok := MergeText3Way(base, local, remote)
	if !ok {
		t.Fatal("non-overlapping line edits should auto-merge")
	}
	want := "a-local\nb\nc\nd\ne-remote\n"
	if merged != want {
		t.Fatalf("got %q, want %q", merged, want)
	}
}

func TestMergeText3WayRejectsOverlappingAndSamePointInserts(t *testing.T) {
	cases := []struct {
		name   string
		base   string
		local  string
		remote string
	}{
		{
			name:   "same line edited differently",
			base:   "a\nb\nc\n",
			local:  "a\nb-local\nc\n",
			remote: "a\nb-remote\nc\n",
		},
		{
			name:   "same middle point inserted differently",
			base:   "a\nb\nc\n",
			local:  "a\nins-local\nb\nc\n",
			remote: "a\nins-remote\nb\nc\n",
		},
		{
			name:   "delete overlaps edit",
			base:   "a\nb\nc\nd\n",
			local:  "a\nd\n",
			remote: "a\nb\nc-mod\nd\n",
		},
		{
			name:   "contains nul byte",
			base:   "a\n",
			local:  "a\n\x00",
			remote: "a\nb\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if merged, ok := MergeText3Way(tc.base, tc.local, tc.remote); ok {
				t.Fatalf("expected conflict (ok=false), got merged=%q", merged)
			}
		})
	}
}

func TestMergeTextEntry3WayDescriptionConflictFailsClosed(t *testing.T) {
	now := time.Now().Add(-time.Hour)
	base := storage.TextEntry{Value: "a\nb\nc\n", Description: "orig", CreatedAt: now}
	local := storage.TextEntry{Value: "a1\nb\nc\n", Description: "desc-local", CreatedAt: now}
	remote := storage.TextEntry{Value: "a\nb\nc1\n", Description: "desc-remote", CreatedAt: now}

	if _, ok := MergeTextEntry3Way(base, local, remote); ok {
		t.Fatal("different description edits on both sides must fail closed")
	}

	// 单侧修改描述 + 两侧无重叠正文修改 -> 允许自动合并
	remote.Description = "orig"
	merged, ok := MergeTextEntry3Way(base, local, remote)
	if !ok {
		t.Fatal("single-sided description edit + non-overlapping body should merge")
	}
	if merged.Description != "desc-local" || merged.Value != "a1\nb\nc1\n" || merged.Size != len(merged.Value) {
		t.Fatalf("unexpected merged entry: %+v", merged)
	}
}
