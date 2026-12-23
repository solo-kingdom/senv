package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckArchiveRelativeLinksDetectsBrokenIntraSkillLinks(t *testing.T) {
	dir := t.TempDir()
	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite("SKILL.md", "---\nname: demo\ndescription: demo\n---\n\n- [ok](references/observe/SKILL.md#sec)\n- [dir](references/observe/)\n- [sibling](../other-skill/references/a.md)\n- [url](https://example.com/a)\n- `[inline](missing-inline.md)`\n- [tpl](references/<name>.md)\n\n```\n[fenced](missing-fenced.md)\n```\n")
	mustWrite("references/observe/SKILL.md", "# observe\n\n- [good](./run.md)\n- [bad1](references/run.md)\n- [bad2](references/snapshot.md)\n")
	mustWrite("references/observe/run.md", "# run\n")
	mustWrite("references/observe/snapshot.md", "# snapshot\n")
	mustWrite("references/model-op/SKILL.md", "# model-op\n")
	mustWrite("references/model-op/wheel.md", "# wheel\n\n- [bad3](../SKILL.md)\n")
	// 开发/测试目录中的示例断链不计入运行时文档
	mustWrite("references/tests/fake.md", "[ignored](does-not-exist.md)\n")

	archive, err := Pack(dir)
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	broken, err := CheckArchiveRelativeLinks(archive)
	if err != nil {
		t.Fatalf("CheckArchiveRelativeLinks: %v", err)
	}
	if len(broken) != 3 {
		t.Fatalf("got %d broken links, want 3: %+v", len(broken), broken)
	}
	want := []BrokenLink{
		{Doc: "references/model-op/wheel.md", Line: 3, Target: "../SKILL.md"},
		{Doc: "references/observe/SKILL.md", Line: 4, Target: "references/run.md"},
		{Doc: "references/observe/SKILL.md", Line: 5, Target: "references/snapshot.md"},
	}
	for i := range want {
		if broken[i] != want[i] {
			t.Errorf("broken[%d] = %+v, want %+v", i, broken[i], want[i])
		}
	}
}

func TestManagerAddStrictLinksAndCallback(t *testing.T) {
	mgr, _ := newTestManager(t)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: broken-demo\ndescription: demo\n---\n\n[missing](references/nope.md)\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// StrictLinks=true 阻断入库且不落盘
	if _, err := mgr.Add(AddOptions{
		ID:          "broken-demo",
		SourceDir:   dir,
		StrictLinks: true,
	}); err == nil || !strings.Contains(err.Error(), "references/nope.md") {
		t.Fatalf("StrictLinks expected broken link error, got: %v", err)
	}
	if _, err := mgr.Show("broken-demo"); err == nil {
		t.Fatal("failed StrictLinks add must not persist skill in vault")
	}

	// 默认模式允许入库并通过回调报告断链
	var got []BrokenLink
	if _, err := mgr.Add(AddOptions{
		ID:        "broken-demo",
		SourceDir: dir,
		OnBrokenLinks: func(links []BrokenLink) {
			got = append(got, links...)
		},
	}); err != nil {
		t.Fatalf("non-strict Add failed: %v", err)
	}
	if len(got) != 1 || got[0].Target != "references/nope.md" {
		t.Fatalf("OnBrokenLinks got %+v, want references/nope.md", got)
	}
}
