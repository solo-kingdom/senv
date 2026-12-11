package cmd

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
	"github.com/wii/senv/internal/session"
	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/storage"
)

var (
	// skillUpstreamFetchOpts 允许测试注入自定义 HTTPClient / HomeDir；生产环境保持零值。
	skillUpstreamFetchOpts skill.FetchOptions

	skillCheckUpGroup    string
	skillCheckUpAll      bool
	skillCheckUpJSON     bool
	skillCheckUpExitCode bool

	skillPullGroup   string
	skillPullAll     bool
	skillPullDryRun  bool
	skillPullYes     bool
	skillPullVersion string
	skillPullNote    string
)

var skillCheckUpstreamCmd = &cobra.Command{
	Use:   "check-upstream [id ...] [--group <group> | --all]",
	Short: "Check whether skills in the vault have drifted from their configured upstreams",
	Long: `Compare each selected skill's active vault archive against its configured upstream
source (local directory/file path or HTTP(S) skill.md URL).

When no selector is given, all skills with an upstream configured are checked.
Local paths missing on this machine are reported as 'missing' rather than fatal
errors so multi-machine audits stay clean. Use --exit-code to return a non-zero
exit code whenever any skill is outdated or fails to check.`,
	Args: cobra.ArbitraryArgs,
	RunE: runSkillCheckUpstream,
}

var skillPullCmd = &cobra.Command{
	Use:   "pull [id ...] | --group <group> | --all",
	Short: "Pull updates from configured skill upstreams into the vault",
	Long: `Fetch configured upstream sources (local directory/file or HTTP(S) skill.md) and
commit changed skills as new version snapshots in the vault.

Existing metadata (group, description, install policy, extra_info, upstream) and
prior version snapshots are preserved. When an upstream modifies content without
bumping its frontmatter version, senv automatically assigns a revision suffix
(e.g. 1.30-2) instead of overwriting the previous snapshot.

Requires an explicit selector (skill id(s), --group, or --all). Use --dry-run to
preview the plan without writing anything.`,
	Args: cobra.ArbitraryArgs,
	RunE: runSkillPull,
}

func init() {
	skillCmd.AddCommand(skillCheckUpstreamCmd, skillPullCmd)

	skillCheckUpstreamCmd.Flags().StringVar(&skillCheckUpGroup, "group", "", "check skills in this group")
	skillCheckUpstreamCmd.Flags().BoolVar(&skillCheckUpAll, "all", false, "check all skills with an upstream configured (default when no selector is given)")
	skillCheckUpstreamCmd.Flags().BoolVar(&skillCheckUpJSON, "json", false, "output results as JSON")
	skillCheckUpstreamCmd.Flags().BoolVar(&skillCheckUpExitCode, "exit-code", false, "exit with non-zero status if any skill is outdated or errors")
	addRefreshFlag(skillCheckUpstreamCmd)

	skillPullCmd.Flags().StringVar(&skillPullGroup, "group", "", "pull every skill with an upstream in this group")
	skillPullCmd.Flags().BoolVar(&skillPullAll, "all", false, "pull every skill with an upstream in the vault")
	skillPullCmd.Flags().BoolVar(&skillPullDryRun, "dry-run", false, "print the pull plan without modifying the vault")
	skillPullCmd.Flags().BoolVarP(&skillPullYes, "yes", "y", false, "do not ask for confirmation")
	skillPullCmd.Flags().StringVar(&skillPullVersion, "version", "", "explicit version label for a single pulled skill")
	skillPullCmd.Flags().StringVar(&skillPullNote, "note", "", "release note for pulled version snapshot(s)")
	addRefreshFlag(skillPullCmd)
}

func selectUpstreamSkills(mgr *skill.Manager, args []string, group string, all bool, requireSelector bool) ([]storage.SkillEntry, int, error) {
	selectors := 0
	if len(args) > 0 {
		selectors++
	}
	if group != "" {
		selectors++
	}
	if all {
		selectors++
	}
	if requireSelector && selectors != 1 {
		return nil, 0, fmt.Errorf("specify exactly one of: skill id(s), --group <group>, --all")
	}
	if !requireSelector && selectors > 1 {
		return nil, 0, fmt.Errorf("specify at most one of: skill id(s), --group <group>, --all")
	}

	if len(args) > 0 {
		seen := map[string]bool{}
		var out []storage.SkillEntry
		for _, id := range args {
			if err := storage.ValidateSkillID(id); err != nil {
				return nil, 0, err
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			entry, err := mgr.Get(id)
			if err != nil {
				return nil, 0, err
			}
			out = append(out, *entry)
		}
		return out, 0, nil
	}

	entries, err := mgr.List(group)
	if err != nil {
		return nil, 0, err
	}
	var out []storage.SkillEntry
	skippedNoUpstream := 0
	for _, e := range entries {
		if e.Upstream == "" {
			skippedNoUpstream++
			continue
		}
		out = append(out, e)
	}
	return out, skippedNoUpstream, nil
}

func formatUpstreamVersionTransition(res *skill.UpstreamCheckResult) string {
	cur := res.CurrentVersion
	if cur == "" {
		cur = "(unversioned)"
	}
	switch res.Status {
	case skill.UpstreamOutdated:
		return fmt.Sprintf("%s -> %s", cur, res.NextVersion)
	case skill.UpstreamUpToDate:
		return cur
	default:
		return cur
	}
}

func runSkillCheckUpstream(cmd *cobra.Command, args []string) error {
	autoPull(cmd, refreshRequested(cmd))
	mgr, err := getSkillManager()
	if err != nil {
		return err
	}
	targets, skippedNoUpstream, err := selectUpstreamSkills(mgr, args, skillCheckUpGroup, skillCheckUpAll, false)
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()
	ctx := commandContext(cmd)

	results := make([]*skill.UpstreamCheckResult, 0, len(targets))
	var upToDate, outdated, missing, noUpstream, failed int
	var outdatedIDs []string

	for _, entry := range targets {
		res, checkErr := mgr.CheckUpstream(ctx, entry.ID, skillUpstreamFetchOpts)
		if checkErr != nil {
			res = &skill.UpstreamCheckResult{
				ID:       entry.ID,
				Group:    entry.NormalizedGroup(),
				Upstream: entry.Upstream,
				Status:   skill.UpstreamError,
				Error:    checkErr.Error(),
			}
		}
		results = append(results, res)
		switch res.Status {
		case skill.UpstreamUpToDate:
			upToDate++
		case skill.UpstreamOutdated:
			outdated++
			outdatedIDs = append(outdatedIDs, res.ID)
		case skill.UpstreamMissing:
			missing++
		case skill.UpstreamNoUpstream:
			noUpstream++
		case skill.UpstreamError:
			failed++
		}
	}

	if skillCheckUpJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		if err := enc.Encode(results); err != nil {
			return err
		}
	} else {
		if len(results) == 0 {
			fmt.Fprintln(out, "No skills with upstream configured")
			return nil
		}
		for _, res := range results {
			line := fmt.Sprintf("  [%s] %s [%s] %s", res.Status, res.ID, res.Group, formatUpstreamVersionTransition(res))
			if res.Status == skill.UpstreamOutdated {
				line += " (" + res.Diff.Summary() + ")"
			}
			if res.Upstream != "" {
				line += "  <- " + res.Upstream
			}
			fmt.Fprintln(out, line)
			if res.Error != "" {
				fmt.Fprintf(errOut, "    %s: %s\n", res.Status, res.Error)
			}
		}
		summary := fmt.Sprintf("Summary: %d up-to-date, %d outdated, %d missing, %d error", upToDate, outdated, missing, failed)
		if noUpstream > 0 {
			summary += fmt.Sprintf(", %d no-upstream", noUpstream)
		}
		if skippedNoUpstream > 0 {
			summary += fmt.Sprintf(" (%d without upstream skipped)", skippedNoUpstream)
		}
		fmt.Fprintln(out, summary)
		if outdated > 0 {
			fmt.Fprintf(out, "Next: run 'senv skill pull %s' to update the vault.\n", strings.Join(outdatedIDs, " "))
		}
	}

	if failed > 0 {
		return fmt.Errorf("%d skill upstream check(s) failed", failed)
	}
	if skillCheckUpExitCode && outdated > 0 {
		return fmt.Errorf("%d skill(s) outdated against upstream", outdated)
	}
	return nil
}

func runSkillPull(cmd *cobra.Command, args []string) error {
	if skillPullVersion != "" && (skillPullAll || skillPullGroup != "" || len(args) != 1) {
		return fmt.Errorf("--version can only be used when pulling a single skill by id")
	}
	if skillPullNote != "" {
		if _, err := storage.ValidateSkillVersionNote(skillPullNote); err != nil {
			return err
		}
	}

	autoPull(cmd, refreshRequested(cmd))
	mgr, err := getSkillManager()
	if err != nil {
		return err
	}
	targets, skippedNoUpstream, err := selectUpstreamSkills(mgr, args, skillPullGroup, skillPullAll, true)
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	errOut := cmd.ErrOrStderr()
	ctx := commandContext(cmd)

	if len(targets) == 0 {
		if skippedNoUpstream > 0 {
			fmt.Fprintf(out, "No skills with upstream configured (%d without upstream skipped)\n", skippedNoUpstream)
		} else {
			fmt.Fprintln(out, "No skills to pull")
		}
		return nil
	}

	type pullPlanEntry struct {
		entry storage.SkillEntry
		check *skill.UpstreamCheckResult
	}
	var plans []pullPlanEntry
	var updates []pullPlanEntry
	failures := 0

	fmt.Fprintln(out, "Plan:")
	for _, entry := range targets {
		res, checkErr := mgr.CheckUpstream(ctx, entry.ID, skillUpstreamFetchOpts)
		if checkErr != nil {
			res = &skill.UpstreamCheckResult{
				ID:       entry.ID,
				Group:    entry.NormalizedGroup(),
				Upstream: entry.Upstream,
				Status:   skill.UpstreamError,
				Error:    checkErr.Error(),
			}
		}
		plans = append(plans, pullPlanEntry{entry: entry, check: res})
		switch res.Status {
		case skill.UpstreamOutdated:
			nextVer := res.NextVersion
			if skillPullVersion != "" {
				nextVer = skillPullVersion
			}
			extraTag := ""
			if entry.ExtraInfo != "" {
				extraTag = ", extra_info preserved"
			}
			cur := res.CurrentVersion
			if cur == "" {
				cur = "(unversioned)"
			}
			fmt.Fprintf(out, "  [update] %s [%s] %s -> %s (%s%s) <- %s\n",
				res.ID, res.Group, cur, nextVer, res.Diff.Summary(), extraTag, res.Upstream)
			updates = append(updates, pullPlanEntry{entry: entry, check: res})
		case skill.UpstreamUpToDate:
			fmt.Fprintf(out, "  [up-to-date] %s [%s] %s\n", res.ID, res.Group, formatUpstreamVersionTransition(res))
		case skill.UpstreamNoUpstream:
			fmt.Fprintf(out, "  [skip-no-upstream] %s [%s]\n", res.ID, res.Group)
			fmt.Fprintf(errOut, "warning: %s has no upstream configured (use 'senv skill edit %s --upstream <path|url>')\n", res.ID, res.ID)
		case skill.UpstreamMissing:
			fmt.Fprintf(out, "  [skip-missing] %s [%s] <- %s\n", res.ID, res.Group, res.Upstream)
			fmt.Fprintf(errOut, "warning: skipped %s: %s\n", res.ID, res.Error)
		case skill.UpstreamError:
			failures++
			fmt.Fprintf(out, "  [error] %s [%s] <- %s\n", res.ID, res.Group, res.Upstream)
			fmt.Fprintf(errOut, "error: %s: %s\n", res.ID, res.Error)
		}
	}
	_ = plans

	finish := func() error {
		if failures > 0 {
			return fmt.Errorf("%d skill(s) failed", failures)
		}
		return nil
	}
	if skillPullDryRun {
		fmt.Fprintln(out, "Dry run: nothing was written")
		return finish()
	}
	if len(updates) == 0 {
		fmt.Fprintln(out, "Nothing to pull")
		return finish()
	}
	if !skillPullYes {
		if !stdinIsTerminal() {
			return fmt.Errorf("refusing to pull %d skill update(s) without confirmation on a non-interactive stdin; pass --yes", len(updates))
		}
		if !confirmPrompt(fmt.Sprintf("Pull %d skill update(s) into vault? [y/N] ", len(updates))) {
			fmt.Fprintln(out, "Aborted")
			return nil
		}
	}

	pulledCount := 0
	for _, item := range updates {
		res, err := mgr.PullUpstream(ctx, item.entry.ID, skill.PullOptions{
			Fetch:    skillUpstreamFetchOpts,
			Version:  skillPullVersion,
			Note:     skillPullNote,
			Prepared: item.check,
		})
		if err != nil {
			failures++
			auditOp(session.AuditOpSkill, "skill:"+item.entry.ID, false, "pull 失败")
			fmt.Fprintf(errOut, "error: pull %s: %v\n", item.entry.ID, err)
			continue
		}
		if !res.Updated {
			fmt.Fprintf(out, "  [up-to-date] %s [%s]\n", res.ID, res.Group)
			continue
		}
		pulledCount++
		auditTarget := "skill:" + res.Group + ":" + res.ID
		if res.NewVersion != "" {
			auditTarget += "@" + res.NewVersion
		}
		auditOp(session.AuditOpSkill, auditTarget, true, "pull")
		prev := res.PreviousVersion
		if prev == "" {
			prev = "(unversioned)"
		}
		fmt.Fprintf(out, "✓ pulled %s [%s]: %s -> %s (%s)\n", res.ID, res.Group, prev, res.NewVersion, res.Diff.Summary())
	}
	if pulledCount > 0 {
		fmt.Fprintln(out, "Next: run 'senv sync' and 'senv skill apply' to roll out updated skills.")
	}
	return finish()
}
