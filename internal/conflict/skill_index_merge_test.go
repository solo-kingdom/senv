package conflict

import (
	"testing"

	"github.com/wii/senv/internal/storage"
)

func TestMergeSkillIndex3Way(t *testing.T) {
	base := &storage.SkillIndex{
		Groups: map[string]storage.SkillGroup{
			"base":      {Name: "base", Description: "base"},
			"on-demand": {Name: "on-demand", Description: "old"},
		},
		Skills: map[string]storage.SkillEntry{
			"butler": {ID: "butler", Group: "base", CurrentVersion: "v5"},
			"hela":   {ID: "hela", Group: "on-demand", CurrentVersion: "v1"},
			"old":    {ID: "old", Group: "on-demand", CurrentVersion: "v1"},
		},
	}

	// 1. 无冲突三方合并：local 删 old、改 butler；remote 改 hela、新增 publish
	local := &storage.SkillIndex{
		Groups: map[string]storage.SkillGroup{
			"base":      {Name: "base", Description: "base"},
			"on-demand": {Name: "on-demand", Description: "old"},
		},
		Skills: map[string]storage.SkillEntry{
			"butler": {ID: "butler", Group: "base", CurrentVersion: "v6"},
			"hela":   {ID: "hela", Group: "on-demand", CurrentVersion: "v1"},
		},
	}
	remote := &storage.SkillIndex{
		Groups: map[string]storage.SkillGroup{
			"base":      {Name: "base", Description: "base"},
			"on-demand": {Name: "on-demand", Description: "new"},
		},
		Skills: map[string]storage.SkillEntry{
			"butler":  {ID: "butler", Group: "base", CurrentVersion: "v5"},
			"hela":    {ID: "hela", Group: "on-demand", CurrentVersion: "v2"},
			"old":     {ID: "old", Group: "on-demand", CurrentVersion: "v1"},
			"publish": {ID: "publish", Group: "on-demand", CurrentVersion: "v1"},
		},
	}

	merged, conflicts, err := MergeSkillIndex3Way(base, local, remote)
	if err != nil {
		t.Fatalf("MergeSkillIndex3Way: %v", err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %v", conflicts)
	}
	if _, ok := merged.Skills["old"]; ok {
		t.Fatal("local deletion of old must be preserved")
	}
	if merged.Skills["butler"].CurrentVersion != "v6" {
		t.Fatalf("butler version = %q, want v6", merged.Skills["butler"].CurrentVersion)
	}
	if merged.Skills["hela"].CurrentVersion != "v2" {
		t.Fatalf("hela version = %q, want v2", merged.Skills["hela"].CurrentVersion)
	}
	if _, ok := merged.Skills["publish"]; !ok {
		t.Fatal("remote addition of publish must be preserved")
	}
	if merged.Groups["on-demand"].Description != "new" {
		t.Fatalf("on-demand group description = %q, want new", merged.Groups["on-demand"].Description)
	}

	// 2. 同 skill 在两侧均有不同修改 → fail-closed 返回冲突
	remoteAlsoButler := &storage.SkillIndex{
		Groups: remote.Groups,
		Skills: map[string]storage.SkillEntry{
			"butler": {ID: "butler", Group: "base", CurrentVersion: "v6-remote"},
			"hela":   {ID: "hela", Group: "on-demand", CurrentVersion: "v2"},
			"old":    {ID: "old", Group: "on-demand", CurrentVersion: "v1"},
		},
	}
	_, conflicts2, err := MergeSkillIndex3Way(base, local, remoteAlsoButler)
	if err != nil {
		t.Fatalf("MergeSkillIndex3Way conflict case: %v", err)
	}
	if len(conflicts2) != 1 || conflicts2[0] != "skill:butler" {
		t.Fatalf("conflicts = %v, want [skill:butler]", conflicts2)
	}
}

func TestMergeSkillIndex3WayMultiUpstreams(t *testing.T) {
	base := &storage.SkillIndex{
		Skills: map[string]storage.SkillEntry{
			"publish": {
				ID:             "publish",
				Group:          "on-demand",
				CurrentVersion: "v1",
				Upstreams: []storage.SkillUpstream{
					{Name: "solo-blog", Source: "~/blog", Mount: "references/solo-blog"},
				},
			},
			"lwiki": {
				ID:             "lwiki",
				Group:          "on-demand",
				CurrentVersion: "v1",
			},
		},
	}
	local := &storage.SkillIndex{
		Skills: map[string]storage.SkillEntry{
			"publish": {
				ID:             "publish",
				Group:          "on-demand",
				CurrentVersion: "v2",
				Upstreams: []storage.SkillUpstream{
					{Name: "solo-blog", Source: "~/blog", Mount: "references/solo-blog"},
					{Name: "transit", Source: "https://transit.lan/skill.md", Mount: "references/transit"},
				},
			},
			"lwiki": base.Skills["lwiki"],
		},
	}
	remote := &storage.SkillIndex{
		Skills: map[string]storage.SkillEntry{
			"publish": base.Skills["publish"],
			"lwiki": {
				ID:             "lwiki",
				Group:          "on-demand",
				CurrentVersion: "v2",
				Upstreams: []storage.SkillUpstream{
					{Name: "llmwiki", Source: "https://wiki.lan/skill.md", Mount: "references/llmwiki"},
				},
			},
		},
	}
	merged, conflicts, err := MergeSkillIndex3Way(base, local, remote)
	if err != nil {
		t.Fatalf("MergeSkillIndex3Way: %v", err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %v", conflicts)
	}
	if len(merged.Skills["publish"].Upstreams) != 2 {
		t.Fatalf("publish upstreams = %+v, want 2", merged.Skills["publish"].Upstreams)
	}
	if len(merged.Skills["lwiki"].Upstreams) != 1 || merged.Skills["lwiki"].Upstreams[0].Name != "llmwiki" {
		t.Fatalf("lwiki upstreams = %+v, want [llmwiki]", merged.Skills["lwiki"].Upstreams)
	}
}

func TestMergeSkillIndex3WayCustomGroupMembersAndIntegrity(t *testing.T) {
	base := &storage.SkillIndex{
		Groups: map[string]storage.SkillGroup{
			"work": {Name: "work", Description: "work", Skills: []string{"butler"}},
			"core": {Name: "core", Description: "core"},
		},
		Skills: map[string]storage.SkillEntry{
			"butler": {ID: "butler", Group: "core", CurrentVersion: "v1"},
			"hela":   {ID: "hela", Group: "core", CurrentVersion: "v1"},
		},
	}

	// 1. local 改 work 成员增加 hela；remote 升 butler 版本到 v2 → 无冲突合并
	local := &storage.SkillIndex{
		Groups: map[string]storage.SkillGroup{
			"work": {Name: "work", Description: "work", Skills: []string{"butler", "hela"}},
			"core": base.Groups["core"],
		},
		Skills: map[string]storage.SkillEntry{
			"butler": base.Skills["butler"],
			"hela":   base.Skills["hela"],
		},
	}
	remote := &storage.SkillIndex{
		Groups: base.Groups,
		Skills: map[string]storage.SkillEntry{
			"butler": {ID: "butler", Group: "core", CurrentVersion: "v2"},
			"hela":   base.Skills["hela"],
		},
	}
	merged, conflicts, err := MergeSkillIndex3Way(base, local, remote)
	if err != nil {
		t.Fatalf("MergeSkillIndex3Way: %v", err)
	}
	if len(conflicts) != 0 {
		t.Fatalf("unexpected conflicts: %v", conflicts)
	}
	if len(merged.Groups["work"].Skills) != 2 || merged.Skills["butler"].CurrentVersion != "v2" {
		t.Fatalf("unexpected merged result: group=%+v skill=%+v", merged.Groups["work"], merged.Skills["butler"])
	}

	// 2. local 删除 hela，remote 把 hela 加入 work.Skills → fail-closed 报 group:work 冲突
	localDel := &storage.SkillIndex{
		Groups: base.Groups,
		Skills: map[string]storage.SkillEntry{
			"butler": base.Skills["butler"],
		},
	}
	remoteAddMember := &storage.SkillIndex{
		Groups: map[string]storage.SkillGroup{
			"work": {Name: "work", Description: "work", Skills: []string{"butler", "hela"}},
			"core": base.Groups["core"],
		},
		Skills: base.Skills,
	}
	_, conflicts2, err := MergeSkillIndex3Way(base, localDel, remoteAddMember)
	if err != nil {
		t.Fatalf("MergeSkillIndex3Way dangling member: %v", err)
	}
	if len(conflicts2) != 1 || conflicts2[0] != "group:work" {
		t.Fatalf("conflicts = %v, want [group:work]", conflicts2)
	}

	// 3. local 把 hela 主组迁到 work，remote 把 hela 加入 work.Skills → 自动清理冗余自引用
	localMove := &storage.SkillIndex{
		Groups: base.Groups,
		Skills: map[string]storage.SkillEntry{
			"butler": base.Skills["butler"],
			"hela":   {ID: "hela", Group: "work", CurrentVersion: "v1"},
		},
	}
	merged3, conflicts3, err := MergeSkillIndex3Way(base, localMove, remoteAddMember)
	if err != nil {
		t.Fatalf("MergeSkillIndex3Way promote primary: %v", err)
	}
	if len(conflicts3) != 0 {
		t.Fatalf("unexpected conflicts: %v", conflicts3)
	}
	if got := merged3.Groups["work"].Skills; len(got) != 1 || got[0] != "butler" {
		t.Fatalf("work.Skills after primary promotion = %v, want [butler]", got)
	}
}
