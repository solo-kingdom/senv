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

	skillUpListJSON       bool
	skillUpAddMount       string
	skillUpAddAuth        string
	skillUpAddAuthHeader  string
	skillUpAddPull        bool
	skillUpAddForce       bool
	skillUpEditSource     string
	skillUpEditMount      string
	skillUpEditAuth       string
	skillUpEditAuthHeader string

	skillCheckUpGroup    []string
	skillCheckUpAll      bool
	skillCheckUpNames    []string
	skillCheckUpJSON     bool
	skillCheckUpExitCode bool

	skillPullGroup   []string
	skillPullAll     bool
	skillPullNames   []string
	skillPullForce   bool
	skillPullDryRun  bool
	skillPullYes     bool
	skillPullVersion string
	skillPullNote    string
)

var skillUpstreamCmd = &cobra.Command{
	Use:   "upstream",
	Short: "Manage upstream sources bound to a skill (list, add, edit, remove)",
	Long: `Manage (name, source, mount) upstream bindings for a skill.

By default each upstream is mounted as a reference skill under references/<name>,
so 'senv skill pull' updates only that subtree while preserving the skill's own
root SKILL.md, scripts, and other files. A single upstream may alternatively use
--mount . for a root-replacing mirror (mutually exclusive with multiple upstreams).`,
}

var skillUpstreamListCmd = &cobra.Command{
	Use:     "list <id>",
	Aliases: []string{"ls"},
	Short:   "List upstream sources bound to a skill",
	Args:    cobra.ExactArgs(1),
	RunE:    runSkillUpstreamList,
}

var skillUpstreamAddCmd = &cobra.Command{
	Use:   "add <id> <name> <source>",
	Short: "Bind a new upstream source to a skill",
	Long: `Bind a new (name, source, mount) upstream to an existing skill.

Supported sources:
  - Local directory or single Markdown file (~/... or /...)
  - GitHub repository or subdirectory:
      github://<owner>/<repo>[/<subpath>][@<ref>]
      https://github.com/<owner>/<repo>/tree/<ref>[/<subpath>]
  - HTTP(S) URL (Markdown/text, zip archive, or SkillHub resolve endpoint)
  - SkillHub URI: skillhub[+http|+https]://<host>/<namespace>/<slug>[@version]

For private SkillHub, GitHub, or authenticated HTTP upstreams, pass --auth with a secret
reference ({{env:group:key}}, {{text:group:key}}, or env:VAR_NAME; plaintext tokens
are rejected). For GitHub upstreams without --auth, GITHUB_TOKEN / GH_TOKEN is used
automatically if present. Authorization headers are never forwarded across origins (e.g. S3 / codeload).

Mount defaults to references/<name> (reference skill mode). Pass --mount . for a
single root-replacing mirror (cannot be combined with other upstreams). Pass --pull
to immediately fetch and merge the newly bound upstream into a new version snapshot.`,
	Args: cobra.ExactArgs(3),
	RunE: runSkillUpstreamAdd,
}

var skillUpstreamEditCmd = &cobra.Command{
	Use:   "edit <id> <name>",
	Short: "Edit an existing upstream binding on a skill",
	Args:  cobra.ExactArgs(2),
	RunE:  runSkillUpstreamEdit,
}

var skillUpstreamRemoveCmd = &cobra.Command{
	Use:     "remove <id> <name>",
	Aliases: []string{"rm"},
	Short:   "Unbind an upstream source from a skill (keeps archived files)",
	Args:    cobra.ExactArgs(2),
	RunE:    runSkillUpstreamRemove,
}

var skillCheckUpstreamCmd = &cobra.Command{
	Use:   "check-upstream [id ...] [--group <group> | --all]",
	Short: "Check whether skills in the vault have drifted from their configured upstreams",
	Long: `Compare each selected skill's active vault archive against its configured upstream
sources (local directory/file paths, GitHub repositories/subdirectories, HTTP(S) URLs, or SkillHub).

When no selector is given, all skills with at least one upstream configured are
checked. Local paths missing on this machine are reported as 'missing' rather than
fatal errors, and mounted subtrees edited locally since the last sync are flagged
as 'conflict'. Use --exit-code to return a non-zero exit code whenever any skill
is outdated, conflicted, or fails to check.`,
	Args: cobra.ArbitraryArgs,
	RunE: runSkillCheckUpstream,
}

var skillPullCmd = &cobra.Command{
	Use:   "pull [id ...] | --group <group> | --all",
	Short: "Pull updates from configured skill upstreams into the vault",
	Long: `Fetch configured upstream sources (local directory/file, GitHub repository/subdirectory,
HTTP(S) URL, or SkillHub) and commit changed skills as new version snapshots in the vault.

Reference upstreams (mounted under references/<name> or a custom relative path)
replace only their own subtree, preserving the parent skill's root SKILL.md,
custom scripts, extra_info, and all prior version snapshots. Multiple outdated
upstreams on one skill are merged into a single atomic parent version snapshot.

Mounted subtrees with local modifications since the last sync are skipped by
default ('conflict'); pass --force to overwrite them. Requires an explicit selector
(skill id(s), --group, or --all). Use --dry-run to preview without writing.`,
	Args: cobra.ArbitraryArgs,
	RunE: runSkillPull,
}

func init() {
	skillUpstreamCmd.AddCommand(skillUpstreamListCmd, skillUpstreamAddCmd, skillUpstreamEditCmd, skillUpstreamRemoveCmd)
	skillCmd.AddCommand(skillUpstreamCmd, skillCheckUpstreamCmd, skillPullCmd)

	skillUpstreamListCmd.Flags().BoolVar(&skillUpListJSON, "json", false, "output as JSON")
	addRefreshFlag(skillUpstreamListCmd)

	skillUpstreamAddCmd.Flags().StringVar(&skillUpAddMount, "mount", "", "mount path inside skill archive (default: references/<name>; '.' for root mirror)")
	skillUpstreamAddCmd.Flags().StringVar(&skillUpAddAuth, "auth", "", "secret reference for private upstream ({{env:group:key}}, {{text:group:key}}, or env:VAR_NAME)")
	skillUpstreamAddCmd.Flags().StringVar(&skillUpAddAuthHeader, "auth-header", "", "custom HTTP auth header name (default: Authorization with Bearer prefix)")
	skillUpstreamAddCmd.Flags().BoolVar(&skillUpAddPull, "pull", false, "immediately pull and merge this upstream after binding")
	skillUpstreamAddCmd.Flags().BoolVar(&skillUpAddForce, "force", false, "with --pull, overwrite local modifications in the mount subtree")

	skillUpstreamEditCmd.Flags().StringVar(&skillUpEditSource, "source", "", "new upstream source (~/... or /... path, github://owner/repo[/path][@ref], http(s):// URL, or skillhub[+http|+https]:// URI)")
	skillUpstreamEditCmd.Flags().StringVar(&skillUpEditMount, "mount", "", "new mount path (relative directory or '.')")
	skillUpstreamEditCmd.Flags().StringVar(&skillUpEditAuth, "auth", "", "new secret reference ({{env:group:key}}, {{text:group:key}}, env:VAR_NAME, or clear)")
	skillUpstreamEditCmd.Flags().StringVar(&skillUpEditAuthHeader, "auth-header", "", "new HTTP auth header name (or clear to restore Authorization Bearer)")

	skillCheckUpstreamCmd.Flags().StringArrayVar(&skillCheckUpGroup, "group", nil, "check skills in these group(s) (repeatable / comma-separated)")
	skillCheckUpstreamCmd.Flags().BoolVar(&skillCheckUpAll, "all", false, "check all skills with an upstream configured (default when no selector is given)")
	skillCheckUpstreamCmd.Flags().StringArrayVar(&skillCheckUpNames, "upstream", nil, "check only the named upstream(s) (requires a single skill id)")
	skillCheckUpstreamCmd.Flags().BoolVar(&skillCheckUpJSON, "json", false, "output results as JSON")
	skillCheckUpstreamCmd.Flags().BoolVar(&skillCheckUpExitCode, "exit-code", false, "exit with non-zero status if any skill is outdated, conflicted, or errors")
	addRefreshFlag(skillCheckUpstreamCmd)

	skillPullCmd.Flags().StringArrayVar(&skillPullGroup, "group", nil, "pull every skill with an upstream in these group(s) (repeatable / comma-separated)")
	skillPullCmd.Flags().BoolVar(&skillPullAll, "all", false, "pull every skill with an upstream in the vault")
	skillPullCmd.Flags().StringArrayVar(&skillPullNames, "upstream", nil, "pull only the named upstream(s) (requires a single skill id)")
	skillPullCmd.Flags().BoolVar(&skillPullForce, "force", false, "overwrite mounted subtrees that have local modifications (conflict)")
	skillPullCmd.Flags().BoolVar(&skillPullDryRun, "dry-run", false, "print the pull plan without modifying the vault")
	skillPullCmd.Flags().BoolVarP(&skillPullYes, "yes", "y", false, "do not ask for confirmation")
	skillPullCmd.Flags().StringVar(&skillPullVersion, "version", "", "explicit version label for a single pulled skill")
	skillPullCmd.Flags().StringVar(&skillPullNote, "note", "", "release note for pulled version snapshot(s)")
	addRefreshFlag(skillPullCmd)
}

func flattenUpstreamNames(raw []string) []string {
	var out []string
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func runSkillUpstreamList(cmd *cobra.Command, args []string) error {
	id := args[0]
	autoPull(cmd, refreshRequested(cmd))
	mgr, err := getSkillManager()
	if err != nil {
		return err
	}
	ups, err := mgr.ListUpstreams(id)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if skillUpListJSON {
		if ups == nil {
			ups = []storage.SkillUpstream{}
		}
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(ups)
	}
	if len(ups) == 0 {
		fmt.Fprintf(out, "Skill %s has no upstreams configured\n", id)
		return nil
	}
	fmt.Fprintf(out, "Upstreams for %s (%d):\n", id, len(ups))
	for _, u := range ups {
		line := fmt.Sprintf("  - %s [%s] <- %s", u.Name, u.Mount, u.Source)
		if tag := formatUpstreamAuthTag(u); tag != "" {
			line += " " + tag
		}
		if u.LastSyncedVersion != "" {
			line += " (synced: " + u.LastSyncedVersion + ")"
		}
		fmt.Fprintln(out, line)
	}
	return nil
}

func formatUpstreamAuthTag(u storage.SkillUpstream) string {
	if u.Auth == "" {
		return ""
	}
	if u.AuthHeader != "" {
		return fmt.Sprintf("[auth: %s=%s]", u.AuthHeader, u.Auth)
	}
	return fmt.Sprintf("[auth: %s]", u.Auth)
}

func runSkillUpstreamAdd(cmd *cobra.Command, args []string) error {
	id, name, source := args[0], args[1], args[2]
	mgr, err := getSkillManager()
	if err != nil {
		return err
	}
	entry, err := mgr.AddUpstream(id, storage.SkillUpstream{
		Name:       name,
		Source:     source,
		Mount:      skillUpAddMount,
		Auth:       skillUpAddAuth,
		AuthHeader: skillUpAddAuthHeader,
	})
	if err != nil {
		auditOp(session.AuditOpSkill, "skill:"+id, false, "upstream add 失败")
		return err
	}
	bound, _ := entry.FindUpstream(name)
	auditOp(session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "upstream add "+bound.Name)
	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "✓ Bound upstream %s [%s] <- %s to %s\n", bound.Name, bound.Mount, bound.Source, entry.ID)

	if skillUpAddPull {
		ctx := commandContext(cmd)
		res, pullErr := mgr.PullUpstream(ctx, id, skill.PullOptions{
			Fetch:     skillUpstreamFetchOpts,
			Upstreams: []string{bound.Name},
			Force:     skillUpAddForce,
		})
		if pullErr != nil {
			auditOp(session.AuditOpSkill, "skill:"+id, false, "upstream add --pull 失败")
			return pullErr
		}
		if res.Updated {
			auditOp(session.AuditOpSkill, "skill:"+res.Group+":"+res.ID+"@"+res.NewVersion, true, "pull "+bound.Name)
			fmt.Fprintf(out, "✓ Pulled %s into %s: %s -> %s (%s)\n",
				bound.Name, res.ID, res.PreviousVersion, res.NewVersion, res.ChangeSummary())
		} else {
			fmt.Fprintf(out, "  [up-to-date] %s (%s)\n", bound.Name, bound.Mount)
		}
	}
	return nil
}

func runSkillUpstreamEdit(cmd *cobra.Command, args []string) error {
	id, name := args[0], args[1]
	var opts skill.EditUpstreamOptions
	if cmd != nil && cmd.Flags().Changed("source") {
		s := skillUpEditSource
		opts.Source = &s
	} else if skillUpEditSource != "" {
		s := skillUpEditSource
		opts.Source = &s
	}
	if cmd != nil && cmd.Flags().Changed("mount") {
		m := skillUpEditMount
		opts.Mount = &m
	} else if skillUpEditMount != "" {
		m := skillUpEditMount
		opts.Mount = &m
	}
	if cmd != nil && cmd.Flags().Changed("auth") {
		a := skillUpEditAuth
		if isInheritToken(a) {
			a = ""
		}
		opts.Auth = &a
	} else if skillUpEditAuth != "" {
		a := skillUpEditAuth
		if isInheritToken(a) {
			a = ""
		}
		opts.Auth = &a
	}
	if cmd != nil && cmd.Flags().Changed("auth-header") {
		h := skillUpEditAuthHeader
		if isInheritToken(h) {
			h = ""
		}
		opts.AuthHeader = &h
	} else if skillUpEditAuthHeader != "" {
		h := skillUpEditAuthHeader
		if isInheritToken(h) {
			h = ""
		}
		opts.AuthHeader = &h
	}
	if opts.Source == nil && opts.Mount == nil && opts.Auth == nil && opts.AuthHeader == nil {
		return fmt.Errorf("specify --source, --mount, --auth, and/or --auth-header to update upstream %q", name)
	}
	mgr, err := getSkillManager()
	if err != nil {
		return err
	}
	entry, err := mgr.EditUpstreamWithOptions(id, name, opts)
	if err != nil {
		auditOp(session.AuditOpSkill, "skill:"+id, false, "upstream edit 失败")
		return err
	}
	u, _ := entry.FindUpstream(name)
	auditOp(session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "upstream edit "+u.Name)
	authSuffix := ""
	if tag := formatUpstreamAuthTag(u); tag != "" {
		authSuffix = " " + tag
	}
	fmt.Fprintf(cmd.OutOrStdout(), "✓ Updated upstream %s [%s] <- %s%s on %s\n", u.Name, u.Mount, u.Source, authSuffix, entry.ID)
	return nil
}

func runSkillUpstreamRemove(cmd *cobra.Command, args []string) error {
	id, name := args[0], args[1]
	mgr, err := getSkillManager()
	if err != nil {
		return err
	}
	entry, err := mgr.RemoveUpstream(id, name)
	if err != nil {
		auditOp(session.AuditOpSkill, "skill:"+id, false, "upstream remove 失败")
		return err
	}
	auditOp(session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "upstream remove "+name)
	fmt.Fprintf(cmd.OutOrStdout(), "✓ Unbound upstream %s from %s (archived files kept)\n", name, entry.ID)
	return nil
}

func selectUpstreamSkills(mgr *skill.Manager, args []string, rawGroups []string, all bool, requireSelector bool) ([]storage.SkillEntry, int, error) {
	groups := splitCommaFlags(rawGroups)
	selectors := 0
	if len(args) > 0 {
		selectors++
	}
	if len(groups) > 0 {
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

	if len(groups) > 0 {
		if err := mgr.RequireGroupsExist(groups); err != nil {
			return nil, 0, err
		}
	}
	listed, _, err := mgr.ListWithPolicy(skill.ListFilter{Groups: groups})
	if err != nil {
		return nil, 0, err
	}
	var out []storage.SkillEntry
	skippedNoUpstream := 0
	for _, it := range listed {
		if !it.Entry.HasUpstreams() {
			skippedNoUpstream++
			continue
		}
		out = append(out, it.Entry)
	}
	return out, skippedNoUpstream, nil
}

func formatUpstreamVersionTransition(res *skill.UpstreamCheckResult) string {
	cur := res.CurrentVersion
	if cur == "" {
		cur = "(unversioned)"
	}
	if (res.Status == skill.UpstreamOutdated || res.Status == skill.UpstreamConflict) && res.NextVersion != "" {
		return fmt.Sprintf("%s -> %s", cur, res.NextVersion)
	}
	return cur
}

func newBatchSkillFetchOptions() skill.FetchOptions {
	opts := skillUpstreamFetchOpts
	if opts.Cache == nil {
		opts.Cache = skill.NewUpstreamFetchCache()
	}
	return opts
}

func runSkillCheckUpstream(cmd *cobra.Command, args []string) error {
	upFilter := flattenUpstreamNames(skillCheckUpNames)
	if len(upFilter) > 0 && (skillCheckUpAll || len(splitCommaFlags(skillCheckUpGroup)) > 0 || len(args) != 1) {
		return fmt.Errorf("--upstream can only be used when checking a single skill by id")
	}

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
	fetchOpts := newBatchSkillFetchOptions()

	results := make([]*skill.UpstreamCheckResult, 0, len(targets))
	var upToDate, outdated, conflicted, missing, noUpstream, failed int
	var outdatedIDs []string

	for _, entry := range targets {
		res, checkErr := mgr.CheckUpstreamWithOptions(ctx, entry.ID, skill.CheckOptions{
			Fetch:     fetchOpts,
			Upstreams: upFilter,
		})
		if checkErr != nil {
			res = &skill.UpstreamCheckResult{
				ID:     entry.ID,
				Group:  entry.NormalizedGroup(),
				Status: skill.UpstreamError,
				Error:  checkErr.Error(),
			}
		}
		results = append(results, res)
		switch res.Status {
		case skill.UpstreamUpToDate:
			upToDate++
		case skill.UpstreamOutdated:
			outdated++
			outdatedIDs = append(outdatedIDs, res.ID)
		case skill.UpstreamConflict:
			conflicted++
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
			if (res.Status == skill.UpstreamOutdated || res.Status == skill.UpstreamConflict) && (res.IsExternal() || !res.Diff.Empty()) {
				line += " (" + res.ChangeSummary() + ")"
			}
			if len(res.Upstreams) == 1 {
				u := res.Upstreams[0]
				line += fmt.Sprintf("  [%s] <- %s", u.Mount, u.Source)
			} else if len(res.Upstreams) > 1 {
				line += fmt.Sprintf("  (%d upstreams)", len(res.Upstreams))
			}
			fmt.Fprintln(out, line)
			if len(res.Upstreams) > 1 {
				for _, u := range res.Upstreams {
					uLine := fmt.Sprintf("    - [%s] %s [%s]", u.Status, u.Name, u.Mount)
					if res.IsExternal() || !u.Diff.Empty() {
						uLine += " (" + u.ChangeSummary(res.IsExternal()) + ")"
					}
					if u.LocalModified {
						uLine += " [local-modified]"
					}
					uLine += " <- " + u.Source
					fmt.Fprintln(out, uLine)
					if u.Error != "" {
						fmt.Fprintf(errOut, "      %s: %s\n", u.Status, u.Error)
					}
				}
			} else if len(res.Upstreams) == 1 && res.Upstreams[0].LocalModified {
				fmt.Fprintf(errOut, "    conflict: mount %q was modified locally since last sync (re-run pull with --force to overwrite)\n", res.Upstreams[0].Mount)
			} else if res.Error != "" {
				fmt.Fprintf(errOut, "    %s: %s\n", res.Status, res.Error)
			}
		}
		summary := fmt.Sprintf("Summary: %d up-to-date, %d outdated, %d conflict, %d missing, %d error", upToDate, outdated, conflicted, missing, failed)
		if noUpstream > 0 {
			summary += fmt.Sprintf(", %d no-upstream", noUpstream)
		}
		if skippedNoUpstream > 0 {
			summary += fmt.Sprintf(" (%d without upstream skipped)", skippedNoUpstream)
		}
		fmt.Fprintln(out, summary)
		if len(outdatedIDs) > 0 {
			if conflicted > 0 {
				fmt.Fprintf(out, "Next: run 'senv skill pull %s' (add --force to overwrite conflicted mounts).\n", strings.Join(outdatedIDs, " "))
			} else {
				fmt.Fprintf(out, "Next: run 'senv skill pull %s' to update the vault.\n", strings.Join(outdatedIDs, " "))
			}
		}
	}

	if failed > 0 {
		return fmt.Errorf("%d skill upstream check(s) failed", failed)
	}
	if skillCheckUpExitCode && (outdated > 0 || conflicted > 0) {
		return fmt.Errorf("%d skill(s) outdated or conflicted against upstream", outdated+conflicted)
	}
	return nil
}

func runSkillPull(cmd *cobra.Command, args []string) error {
	upFilter := flattenUpstreamNames(skillPullNames)
	if len(upFilter) > 0 && (skillPullAll || len(splitCommaFlags(skillPullGroup)) > 0 || len(args) != 1) {
		return fmt.Errorf("--upstream can only be used when pulling a single skill by id")
	}
	if skillPullVersion != "" && (skillPullAll || len(splitCommaFlags(skillPullGroup)) > 0 || len(args) != 1) {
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
	fetchOpts := newBatchSkillFetchOptions()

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
	var updates []pullPlanEntry
	failures := 0
	conflicts := 0

	fmt.Fprintln(out, "Plan:")
	for _, entry := range targets {
		res, checkErr := mgr.CheckUpstreamWithOptions(ctx, entry.ID, skill.CheckOptions{
			Fetch:     fetchOpts,
			Upstreams: upFilter,
		})
		if checkErr != nil {
			failures++
			fmt.Fprintf(out, "  [error] %s [%s]\n", entry.ID, entry.NormalizedGroup())
			fmt.Fprintf(errOut, "error: %s: %s\n", entry.ID, checkErr.Error())
			continue
		}
		if res.Status == skill.UpstreamNoUpstream {
			fmt.Fprintf(out, "  [skip-no-upstream] %s [%s]\n", res.ID, res.Group)
			fmt.Fprintf(errOut, "warning: %s has no upstreams configured (use 'senv skill upstream add %s <name> <source>')\n", res.ID, res.ID)
			continue
		}
		if res.Status == skill.UpstreamError {
			failures++
			fmt.Fprintf(out, "  [error] %s [%s]\n", res.ID, res.Group)
			fmt.Fprintf(errOut, "error: %s: %s\n", res.ID, res.Error)
			continue
		}

		actionable := res.HasActionableUpdates(skillPullForce)
		if actionable {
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
			fmt.Fprintf(out, "  [update] %s [%s] %s -> %s (%s%s)\n",
				res.ID, res.Group, cur, nextVer, res.ChangeSummary(), extraTag)
			for _, u := range res.Upstreams {
				switch u.Status {
				case skill.UpstreamOutdated:
					fmt.Fprintf(out, "    - [update] %s [%s] (%s) <- %s\n", u.Name, u.Mount, u.ChangeSummary(res.IsExternal()), u.Source)
				case skill.UpstreamConflict:
					if skillPullForce {
						fmt.Fprintf(out, "    - [force-overwrite] %s [%s] (%s) <- %s\n", u.Name, u.Mount, u.ChangeSummary(res.IsExternal()), u.Source)
					} else {
						conflicts++
						fmt.Fprintf(out, "    - [skip-conflict] %s [%s] (local modifications; pass --force)\n", u.Name, u.Mount)
						fmt.Fprintf(errOut, "warning: skipped %s/%s: local modifications in %q (pass --force to overwrite)\n", res.ID, u.Name, u.Mount)
					}
				case skill.UpstreamMissing:
					fmt.Fprintf(out, "    - [skip-missing] %s [%s] <- %s\n", u.Name, u.Mount, u.Source)
					fmt.Fprintf(errOut, "warning: skipped %s/%s: %s\n", res.ID, u.Name, u.Error)
				case skill.UpstreamUpToDate:
					if len(res.Upstreams) > 1 {
						fmt.Fprintf(out, "    - [up-to-date] %s [%s]\n", u.Name, u.Mount)
					}
				}
			}
			updates = append(updates, pullPlanEntry{entry: entry, check: res})
			continue
		}

		// 无可更新项：按状态分别展示
		switch res.Status {
		case skill.UpstreamUpToDate:
			fmt.Fprintf(out, "  [up-to-date] %s [%s] %s\n", res.ID, res.Group, formatUpstreamVersionTransition(res))
		case skill.UpstreamConflict:
			conflicts++
			fmt.Fprintf(out, "  [skip-conflict] %s [%s] (local modifications; pass --force to overwrite)\n", res.ID, res.Group)
			for _, u := range res.Upstreams {
				if u.Status == skill.UpstreamConflict {
					fmt.Fprintf(errOut, "warning: skipped %s/%s: local modifications in %q (pass --force to overwrite)\n", res.ID, u.Name, u.Mount)
				}
			}
		case skill.UpstreamMissing:
			fmt.Fprintf(out, "  [skip-missing] %s [%s]\n", res.ID, res.Group)
			for _, u := range res.Upstreams {
				if u.Status == skill.UpstreamMissing {
					fmt.Fprintf(errOut, "warning: skipped %s/%s: %s\n", res.ID, u.Name, u.Error)
				}
			}
		}
	}

	finish := func() error {
		if failures > 0 {
			return fmt.Errorf("%d skill(s) failed", failures)
		}
		if conflicts > 0 && len(updates) == 0 && !skillPullDryRun {
			return fmt.Errorf("%d upstream(s) skipped due to local modifications; re-run with --force to overwrite", conflicts)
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
			Fetch:     fetchOpts,
			Upstreams: upFilter,
			Force:     skillPullForce,
			Version:   skillPullVersion,
			Note:      skillPullNote,
			Prepared:  item.check,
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
		upSuffix := ""
		if len(res.UpdatedUpstreams) > 0 && !item.entry.IsRootUpstream() {
			upSuffix = " [" + strings.Join(res.UpdatedUpstreams, ", ") + "]"
		}
		fmt.Fprintf(out, "✓ pulled %s [%s]: %s -> %s (%s)%s\n", res.ID, res.Group, prev, res.NewVersion, res.ChangeSummary(), upSuffix)
	}
	if pulledCount > 0 {
		fmt.Fprintln(out, skillPullNextHint())
	}
	return finish()
}

func skillPullNextHint() string {
	if isServerAutoSyncEnabled() {
		return "Next: vault changes auto-sync to server on exit; run 'senv skill apply' to roll out updated skills."
	}
	return "Next: run 'senv sync' and 'senv skill apply' to roll out updated skills."
}
