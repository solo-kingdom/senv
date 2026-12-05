package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/wii/senv/internal/ledger"
)

func captureLedgerStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	_ = w.Close()
	os.Stdout = orig
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	_ = r.Close()
	return buf.String(), runErr
}

func resetLedgerFlagsForTest(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		ledgerGroup = "default"
		ledgerLimit = 20
		ledgerType = ""
		ledgerSummary = ""
		ledgerBody = ""
		ledgerBodyF = ""
		ledgerKind = "op"
		ledgerAgent = ""
		ledgerAt = ""
		ledgerSupersedes = nil
		ledgerText = ""
		ledgerLevel = ""
		ledgerDesc = ""
		ledgerForce = false
		ledgerCreateTags = nil
		ledgerCreateFlds = nil
		ledgerCreateLinks = nil
		ledgerEditDesc = ""
		ledgerEditFields = nil
		ledgerEditTags = ""
		ledgerEditAddTags = nil
		ledgerEditRmTags = nil
		ledgerEditAddLnks = nil
		ledgerEditRmLnks = nil
		ledgerListAll = false
		ledgerLogGrep = ""
		ledgerLogSince = ""
		ledgerLogBy = ""
		ledgerTimelineBy = ""
		ledgerYes = false
		ledgerWithRecords = false
		ledgerJSON = false
		for _, c := range ledgerCmd.Commands() {
			for _, name := range []string{"description", "tags", "group"} {
				if f := c.Flags().Lookup(name); f != nil {
					f.Changed = false
				}
			}
		}
		if f := ledgerCmd.PersistentFlags().Lookup("group"); f != nil {
			f.Changed = false
		}
	})
}

func TestLedgerSpecParsers(t *testing.T) {
	fields, err := parseFieldSpecs([]string{"主机=lnv", "备注=a=b", "删掉="})
	if err != nil {
		t.Fatalf("parseFieldSpecs: %v", err)
	}
	if len(fields) != 3 || fields[0].Name != "主机" || fields[1].Value != "a=b" || fields[2].Value != "" {
		t.Fatalf("fields = %+v", fields)
	}
	if _, err := parseFieldSpecs([]string{"no-equals"}); err == nil {
		t.Fatal("missing = should fail")
	}
	if _, err := parseFieldSpecs([]string{"=val"}); err == nil {
		t.Fatal("empty field name should fail")
	}

	links, err := parseLinkSpecs([]string{"repo=~/code/repos/codeup/solo/sight-studio"})
	if err != nil {
		t.Fatalf("parseLinkSpecs: %v", err)
	}
	if len(links) != 1 || links[0].Rel != "repo" {
		t.Fatalf("links = %+v", links)
	}
	if _, err := parseLinkSpecs([]string{"repo="}); err == nil {
		t.Fatal("empty ref should fail")
	}

	tags := splitCSVTags(" prod, web , , ")
	if len(tags) != 2 || tags[0] != "prod" || tags[1] != "web" {
		t.Fatalf("tags = %+v", tags)
	}
	if empty := splitCSVTags("  "); len(empty) != 0 {
		t.Fatalf("empty csv should return nil/empty, got %+v", empty)
	}
}

func TestLedgerSubcommandsRegistered(t *testing.T) {
	want := map[string]bool{
		"create":        false,
		"list":          false,
		"get":           false,
		"log":           false,
		"timeline":      false,
		"append":        false,
		"edit":          false,
		"set-status":    false,
		"delete-record": false,
		"delete":        false,
	}
	for _, sub := range ledgerCmd.Commands() {
		if _, ok := want[sub.Name()]; ok {
			want[sub.Name()] = true
		}
	}
	for name, seen := range want {
		if !seen {
			t.Errorf("missing ledger subcommand %q", name)
		}
	}
}

func TestLedgerCLIEndToEnd(t *testing.T) {
	newAuditTestProject(t)
	resetLedgerFlagsForTest(t)

	// 1. create 带初始 description / tag / field / link
	ledgerDesc = "旧文案（含 mbp dev）"
	ledgerCreateTags = []string{"commerce"}
	ledgerCreateFlds = []string{"主机=lnv", "废弃=old"}
	ledgerCreateLinks = []string{"repo=~/code/repos/codeup/solo/sight-studio"}
	if _, err := captureLedgerStdout(t, func() error {
		return ledgerCreateCmd.RunE(ledgerCreateCmd, []string{"personal:service.sight-studio"})
	}); err != nil {
		t.Fatalf("create: %v", err)
	}

	// 2. 重复 create 不带 --force 应被拒绝
	ledgerForce = false
	ledgerDesc = "意外覆盖"
	if err := ledgerCreateCmd.RunE(ledgerCreateCmd, []string{"personal:service.sight-studio"}); err == nil {
		t.Fatal("duplicate create without --force should fail")
	}

	// 3. edit 局部更新 description / tags / multi-fields（含删字段）
	ledgerEditDesc = "Sight Studio（lnv 生产）"
	_ = ledgerEditCmd.Flags().Set("description", ledgerEditDesc)
	ledgerEditAddTags = []string{"prod"}
	ledgerEditFields = []string{"端口=8080", "废弃="}
	if _, err := captureLedgerStdout(t, func() error {
		return ledgerEditCmd.RunE(ledgerEditCmd, []string{"personal:service.sight-studio"})
	}); err != nil {
		t.Fatalf("edit: %v", err)
	}

	// 4. list --all --json 输出含 group
	ledgerListAll = true
	ledgerJSON = true
	out, err := captureLedgerStdout(t, func() error {
		return ledgerListCmd.RunE(ledgerListCmd, nil)
	})
	if err != nil {
		t.Fatalf("list --all --json: %v", err)
	}
	if !strings.Contains(out, `"group": "personal"`) || !strings.Contains(out, `Sight Studio（lnv 生产）`) {
		t.Fatalf("unexpected list json: %s", out)
	}

	// 5. get --json 包含更新后的头、保留字段与 links
	out, err = captureLedgerStdout(t, func() error {
		return ledgerGetCmd.RunE(ledgerGetCmd, []string{"personal:service.sight-studio"})
	})
	if err != nil {
		t.Fatalf("get --json: %v", err)
	}
	var gotGet ledgerGetJSON
	if err := json.Unmarshal([]byte(out), &gotGet); err != nil {
		t.Fatalf("unmarshal get json: %v\n%s", err, out)
	}
	if gotGet.Head.Description != "Sight Studio（lnv 生产）" || len(gotGet.Head.Fields) != 2 || len(gotGet.Head.Links) != 1 {
		t.Fatalf("unexpected get head: %+v", gotGet.Head)
	}

	// 6. append + log --grep --json 获取 key + append --supersedes
	ledgerSummary = "迁至 lnv"
	ledgerBody = "已下线 mbp dev"
	ledgerKind = "op"
	ledgerAgent = "testbot"
	if _, err := captureLedgerStdout(t, func() error {
		return ledgerAppendCmd.RunE(ledgerAppendCmd, []string{"personal:service.sight-studio"})
	}); err != nil {
		t.Fatalf("append: %v", err)
	}

	ledgerLogGrep = "mbp dev"
	ledgerJSON = true
	out, err = captureLedgerStdout(t, func() error {
		return ledgerLogCmd.RunE(ledgerLogCmd, []string{"personal:service.sight-studio"})
	})
	if err != nil {
		t.Fatalf("log --grep --json: %v", err)
	}
	var recs []ledger.RecordWithKey
	if err := json.Unmarshal([]byte(out), &recs); err != nil || len(recs) != 1 || !strings.HasPrefix(recs[0].Key, "service.sight-studio@") {
		t.Fatalf("unexpected log json: err=%v recs=%+v raw=%s", err, recs, out)
	}

	ledgerKind = "correction"
	ledgerSummary = "补充说明"
	ledgerBody = ""
	ledgerSupersedes = []string{recs[0].Key}
	if _, err := captureLedgerStdout(t, func() error {
		return ledgerAppendCmd.RunE(ledgerAppendCmd, []string{"personal:service.sight-studio"})
	}); err != nil {
		t.Fatalf("append correction: %v", err)
	}

	// 7. timeline --json 命中更正记录
	out, err = captureLedgerStdout(t, func() error {
		return ledgerTimelineCmd.RunE(ledgerTimelineCmd, nil)
	})
	if err != nil || !strings.Contains(out, "补充说明") {
		t.Fatalf("timeline --json: err=%v out=%s", err, out)
	}

	// 8. delete 有记录时默认拒绝，--with-records --yes 成功
	ledgerYes = true
	ledgerWithRecords = false
	if err := ledgerDeleteHeadCmd.RunE(ledgerDeleteHeadCmd, []string{"personal:service.sight-studio"}); err == nil {
		t.Fatal("delete head with records should fail without --with-records")
	}
	ledgerWithRecords = true
	if _, err := captureLedgerStdout(t, func() error {
		return ledgerDeleteHeadCmd.RunE(ledgerDeleteHeadCmd, []string{"personal:service.sight-studio"})
	}); err != nil {
		t.Fatalf("delete head --with-records: %v", err)
	}
}
