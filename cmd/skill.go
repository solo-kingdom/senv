package cmd

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"
	"github.com/wii/senv/internal/session"
	"github.com/wii/senv/internal/skill"
	"github.com/wii/senv/internal/storage"
	"golang.org/x/term"
)

var skillCmd = &cobra.Command{
	Use:   "skill",
	Short: "Manage Agent Skills stored in the vault",
	Long: `Manage Agent Skills (a directory containing SKILL.md) as encrypted vault entries.
Each skill is stored as an encrypted tar.gz archive (reading also accepts legacy
uncompressed tar archives) and synchronized by 'senv sync'. Skill ids are unique
across groups. Plaintext archives are limited to 1 MiB compressed (8 MiB uncompressed).

Skills support versioned snapshots ('add --version/--note/--keep-versions',
'version list|use|remove|prune', and 'show/apply <id>@<version>'). Skills and groups
can also declare install metadata (default_install, install_scope, install_path,
targets). Use 'senv skill apply --default' for routine machine setup.`,
}

var (
	skillSource                string
	skillGroup                 string
	skillAddExtraGroups        []string
	skillDescription           string
	skillForce                 bool
	skillAddDefault            bool
	skillAddNoDefault          bool
	skillAddScope              string
	skillAddInstallPath        string
	skillAddTargets            []string
	skillAddExtra              string
	skillAddExtraFile          string
	skillAddUpstream           string
	skillAddUpstreamName       string
	skillAddUpstreamMount      string
	skillAddUpstreamAuth       string
	skillAddUpstreamAuthHeader string
	skillAddVersion            string
	skillAddNote               string
	skillAddMode               string
	skillAddKeepVersions       int
	skillAddStrictLinks        bool

	skillEditGroup              string
	skillEditAddGroups          []string
	skillEditRemoveGroups       []string
	skillEditDescription        string
	skillEditDefault            string
	skillEditScope              string
	skillEditInstallPath        string
	skillEditTargets            []string
	skillEditExtra              string
	skillEditExtraFile          string
	skillEditUpstream           string
	skillEditUpstreamMount      string
	skillEditUpstreamAuth       string
	skillEditUpstreamAuthHeader string
	skillEditMode               string
	skillEditForce              bool

	skillListGroups        []string
	skillListDefaultOnly   bool
	skillListScope         string
	skillListJSON          bool
	skillListTerminalWidth int
	skillVersionListJSON     bool
	skillVersionPruneAll     bool
	skillVersionPruneKeep    int
	skillVersionPruneDryRun  bool
	skillVersionPruneJSON    bool

	skillGrpListJSON    bool
	skillGrpShowJSON    bool
	skillGrpDescription string
	skillGrpDefault     bool
	skillGrpEditDefault string
	skillGrpScope       string
	skillGrpInstallPath string
	skillGrpTargets     []string
	skillGrpSkills      []string
	skillGrpDeleteForce bool
	skillGrpMemberClear bool

	skillApplyGroups     []string
	skillApplyDefault    bool
	skillApplyAll        bool
	skillApplyDryRun     bool
	skillApplyYes        bool
	skillApplyScope      string
	skillApplyDir        string
	skillApplyForceScope bool
	skillApplyAdopt      bool
	skillApplyTargets    []string
)

func splitCommaFlags(vals []string) []string {
	var out []string
	for _, raw := range vals {
		for _, part := range strings.Split(raw, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

func getSkillManager() (*skill.Manager, error) {
	auth, err := resolveAuth(getConfigPath(), getDataPath(), authPrompt)
	if err != nil {
		return nil, err
	}
	if auth.hasKey() {
		return skill.NewManagerWithKey(auth.storage, auth.key), nil
	}
	return skill.NewManager(auth.storage, auth.password), nil
}

func parseTriStateBool(raw string) (*bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "inherit", "clear", "none":
		return nil, nil
	case "true", "yes", "1", "on":
		v := true
		return &v, nil
	case "false", "no", "0", "off":
		v := false
		return &v, nil
	default:
		return nil, fmt.Errorf("invalid boolean value %q (want true, false, or inherit)", raw)
	}
}

func isInheritToken(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "inherit", "clear", "none":
		return true
	default:
		return false
	}
}

func readSkillExtraInput(inline, filePath string, inlineSet, fileSet bool) (string, bool, error) {
	if inlineSet && fileSet {
		return "", false, fmt.Errorf("--extra and --extra-file cannot be used together")
	}
	if fileSet {
		var data []byte
		var err error
		if filePath == "-" {
			data, err = io.ReadAll(io.LimitReader(os.Stdin, storage.MaxSkillExtraBytes+1))
		} else {
			p := filePath
			if strings.HasPrefix(p, "~/") {
				if home, herr := os.UserHomeDir(); herr == nil {
					p = filepath.Join(home, p[2:])
				}
			}
			data, err = os.ReadFile(p)
		}
		if err != nil {
			return "", false, fmt.Errorf("read --extra-file: %w", err)
		}
		return string(data), true, nil
	}
	if inlineSet {
		return inline, true, nil
	}
	return "", false, nil
}

var skillAddCmd = &cobra.Command{
	Use:   "add <id> --source <dir|file> | --upstream <path|url>",
	Short: "Add a skill directory, file, or upstream URL to the vault",
	Long: `Pack a skill directory (or single SKILL.md file / HTTP(S) upstream URL) into an
encrypted vault entry. For a directory, its content becomes the skill root so
SKILL.md must sit directly inside --source and its frontmatter 'name' must equal
<id>. Symbolic links and special files are rejected; a regular .senv-owned marker
file at the root is skipped.

Provide --upstream alone to fetch and bind an upstream source (local ~/... or
absolute directory/file path, github://owner/repo[/path][@ref], http(s)://, or
skillhub://) in one step, or pass both --source and --upstream to pack locally
while recording the upstream binding.
By default an upstream is mounted as a reference skill under references/<name>;
pass --mount . for a single root-replacing upstream (mutually exclusive with
multiple upstreams). Use --mode external with a remote upstream to store only a
pinned upstream pointer in the index (no .enc in vault; default mount is '.').
Use 'senv skill upstream add' to bind multiple upstreams.

Use --force to replace an existing skill's archive; omitted metadata flags
(group, description, install policy, extra_info, upstreams) are preserved.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]
		if strings.TrimSpace(skillSource) == "" && strings.TrimSpace(skillAddUpstream) == "" {
			return fmt.Errorf("specify --source <dir|file> or --upstream <path|url>")
		}
		if skillAddDefault && skillAddNoDefault {
			return fmt.Errorf("--default-install and --no-default-install cannot be used together")
		}
		var defaultPtr *bool
		if skillAddDefault {
			v := true
			defaultPtr = &v
		} else if skillAddNoDefault {
			v := false
			defaultPtr = &v
		}
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		descSet := cmd != nil && cmd.Flags().Changed("description")
		extraInlineSet := (cmd != nil && cmd.Flags().Changed("extra")) || skillAddExtra != ""
		extraFileSet := (cmd != nil && cmd.Flags().Changed("extra-file")) || skillAddExtraFile != ""
		extraVal, extraSet, err := readSkillExtraInput(skillAddExtra, skillAddExtraFile, extraInlineSet, extraFileSet)
		if err != nil {
			return err
		}
		src := strings.TrimSpace(skillSource)
		if strings.HasPrefix(src, "~/") {
			if home, herr := os.UserHomeDir(); herr == nil {
				src = filepath.Join(home, src[2:])
			}
		}
		upstreamSet := (cmd != nil && cmd.Flags().Changed("upstream")) || strings.TrimSpace(skillAddUpstream) != ""
		mountExplicit := (cmd != nil && cmd.Flags().Changed("mount")) || strings.TrimSpace(skillAddUpstreamMount) != ""
		entry, err := mgr.Add(skill.AddOptions{
			ID:                 id,
			SourceDir:          src,
			Group:              skillGroup,
			ExtraGroups:        splitCommaFlags(skillAddExtraGroups),
			Description:        skillDescription,
			DescriptionSet:     descSet,
			DefaultInstall:     defaultPtr,
			InstallScope:       skillAddScope,
			InstallPath:        skillAddInstallPath,
			Targets:            skillAddTargets,
			ExtraInfo:          extraVal,
			ExtraInfoSet:       extraSet,
			Upstream:           skillAddUpstream,
			UpstreamName:       skillAddUpstreamName,
			UpstreamMount:      skillAddUpstreamMount,
			UpstreamAuth:       skillAddUpstreamAuth,
			UpstreamAuthHeader: skillAddUpstreamAuthHeader,
			UpstreamSet:        upstreamSet,
			Fetch:              skillUpstreamFetchOpts,
			Version:            skillAddVersion,
			Note:               skillAddNote,
			StorageMode:        skillAddMode,
			KeepVersions:       skillAddKeepVersions,
			KeepVersionsSet:    cmd != nil && cmd.Flags().Changed("keep-versions"),
			Force:              skillForce,
			StrictLinks:        skillAddStrictLinks,
			OnBrokenLinks: func(broken []skill.BrokenLink) {
				var errOut io.Writer = os.Stderr
				if cmd != nil {
					errOut = cmd.ErrOrStderr()
				}
				fmt.Fprintf(errOut, "warning: %s\n", skill.FormatBrokenLinks(id, broken))
			},
		})
		if err != nil {
			auditOp(session.AuditOpSkill, "skill:"+id, false, "add 失败")
			return err
		}
		target := "skill:" + entry.NormalizedGroup() + ":" + id
		verSuffix := ""
		if entry.CurrentVersion != "" {
			target += "@" + entry.CurrentVersion
			verSuffix = "@" + entry.CurrentVersion
		}
		auditOp(session.AuditOpSkill, target, true, "add")
		ups := entry.EffectiveUpstreams()
		mountSuffix := ""
		if len(ups) > 0 {
			mounts := make([]string, len(ups))
			for i, u := range ups {
				mounts[i] = u.Mount
			}
			mountSuffix = fmt.Sprintf(" [mount=%s]", strings.Join(mounts, ","))
		}
		if entry.IsExternal() {
			fmt.Printf("✓ Added external skill %s [%s]%s (%d files, %d bytes; not stored in vault)\n",
				entry.ID, entry.NormalizedGroup(), mountSuffix, entry.ExternalFiles, entry.ExternalSize)
		} else {
			fmt.Printf("✓ Added skill %s%s [%s]%s\n", entry.ID, verSuffix, entry.NormalizedGroup(), mountSuffix)
			if src == "" && upstreamSet && !mountExplicit && len(ups) == 1 && !ups[0].IsRoot() {
				fmt.Printf("  hint: upstream mounted under %s with a stub root SKILL.md; pass --mount . for a root-mirror skill\n", ups[0].Mount)
			}
		}
		return nil
	},
}

var skillEditCmd = &cobra.Command{
	Use:   "edit <id>",
	Short: "Edit skill metadata without touching its archive",
	Long: `Update a skill's group, description, or install policy (default-install,
scope, install-path, target) without re-packing its tar archive.
Changing --group moves the encrypted archive atomically.
Pass 'inherit' (or empty string) to reset a policy field back to group inheritance.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]
		opts := skill.EditOptions{ID: id}
		changed := 0
		if cmd.Flags().Changed("group") {
			g := skillEditGroup
			opts.Group = &g
			changed++
		}
		if cmd.Flags().Changed("add-group") || len(skillEditAddGroups) > 0 {
			opts.AddGroups = splitCommaFlags(skillEditAddGroups)
			changed++
		}
		if cmd.Flags().Changed("remove-group") || len(skillEditRemoveGroups) > 0 {
			opts.RemoveGroups = splitCommaFlags(skillEditRemoveGroups)
			changed++
		}
		if cmd.Flags().Changed("description") {
			d := skillEditDescription
			opts.Description = &d
			changed++
		}
		if cmd.Flags().Changed("default-install") {
			v, err := parseTriStateBool(skillEditDefault)
			if err != nil {
				return err
			}
			opts.DefaultInstallSet = true
			opts.DefaultInstall = v
			changed++
		}
		if cmd.Flags().Changed("scope") {
			opts.InstallScopeSet = true
			if !isInheritToken(skillEditScope) {
				opts.InstallScope = skillEditScope
			}
			changed++
		}
		if cmd.Flags().Changed("install-path") {
			opts.InstallPathSet = true
			if !isInheritToken(skillEditInstallPath) {
				opts.InstallPath = skillEditInstallPath
			}
			changed++
		}
		if cmd.Flags().Changed("target") {
			opts.TargetsSet = true
			if !(len(skillEditTargets) == 1 && isInheritToken(skillEditTargets[0])) {
				opts.Targets = skillEditTargets
			}
			changed++
		}
		if cmd.Flags().Changed("extra") || cmd.Flags().Changed("extra-file") {
			extraVal, _, err := readSkillExtraInput(skillEditExtra, skillEditExtraFile, cmd.Flags().Changed("extra"), cmd.Flags().Changed("extra-file"))
			if err != nil {
				return err
			}
			opts.ExtraInfoSet = true
			if !cmd.Flags().Changed("extra-file") && isInheritToken(extraVal) {
				opts.ExtraInfo = ""
			} else {
				opts.ExtraInfo = extraVal
			}
			changed++
		}
		if cmd.Flags().Changed("upstream") {
			opts.UpstreamSet = true
			if !isInheritToken(skillEditUpstream) {
				opts.Upstream = skillEditUpstream
			}
			if cmd.Flags().Changed("mount") {
				opts.UpstreamMount = skillEditUpstreamMount
			}
			changed++
		} else if cmd.Flags().Changed("mount") {
			return fmt.Errorf("--mount on 'skill edit' requires --upstream (or use 'senv skill upstream edit <id> <name> --mount <path>')")
		}
		if cmd.Flags().Changed("upstream-auth") {
			opts.UpstreamAuthSet = true
			if !isInheritToken(skillEditUpstreamAuth) {
				opts.UpstreamAuth = skillEditUpstreamAuth
			}
			changed++
		}
		if cmd.Flags().Changed("upstream-auth-header") {
			opts.UpstreamAuthHeaderSet = true
			if !isInheritToken(skillEditUpstreamAuthHeader) {
				opts.UpstreamAuthHeader = skillEditUpstreamAuthHeader
			}
			changed++
		}
		if cmd.Flags().Changed("mode") {
			opts.StorageModeSet = true
			opts.StorageMode = skillEditMode
			changed++
		}
		opts.Force = skillEditForce
		opts.Fetch = newBatchSkillFetchOptions()
		if changed == 0 {
			return fmt.Errorf("specify at least one field to edit (--group, --add-group, --remove-group, --description, --default-install, --scope, --install-path, --target, --extra, --extra-file, --upstream, --upstream-auth, --upstream-auth-header, --mode)")
		}
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		entry, err := mgr.Edit(opts)
		if err != nil {
			auditOp(session.AuditOpSkill, "skill:"+id, false, "edit 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id, true, "edit")
		if opts.StorageModeSet {
			fmt.Printf("✓ Updated skill %s [%s] (mode: %s)\n", entry.ID, entry.NormalizedGroup(), entry.NormalizedStorageMode())
		} else {
			fmt.Printf("✓ Updated skill %s [%s]\n", entry.ID, entry.NormalizedGroup())
		}
		return nil
	},
}

func formatInstallLocation(policy storage.SkillEffectivePolicy) string {
	loc := policy.InstallScope
	if policy.InstallScope == storage.SkillScopeProject {
		if policy.InstallPath != "" {
			loc = "project:" + policy.InstallPath
		} else {
			loc = "project (cwd)"
		}
	}
	if len(policy.Targets) > 0 && len(policy.Targets) < 2 {
		loc += " [" + strings.Join(policy.Targets, ",") + "]"
	}
	return loc
}

func formatGroupPolicySummary(grp storage.SkillGroup) string {
	var parts []string
	if grp.DefaultInstall != nil {
		if *grp.DefaultInstall {
			parts = append(parts, "default=yes")
		} else {
			parts = append(parts, "default=no")
		}
	}
	if grp.InstallScope != "" {
		s := grp.InstallScope
		if grp.InstallScope == storage.SkillScopeProject && grp.InstallPath != "" {
			s += ":" + grp.InstallPath
		}
		parts = append(parts, "install="+s)
	}
	if len(grp.Targets) > 0 {
		parts = append(parts, "targets="+strings.Join(grp.Targets, ","))
	}
	return strings.Join(parts, ", ")
}

const (
	defaultSkillListWidth = 120
	minSkillDescWidth     = 24
	maxSkillInstallWidth  = 24
	maxSkillUpstreamWidth = 18
	maxSkillGroupColWidth = 24
	skillTableColGap      = "  "
)

type skillListSection struct {
	header       string
	displayGroup string // 空表示多组平铺视图
	items        []skill.ListedSkill
}

func resolveSkillListWidth(out io.Writer) int {
	if skillListTerminalWidth > 0 {
		return skillListTerminalWidth
	}
	if f, ok := out.(*os.File); ok {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			return w
		}
	}
	return defaultSkillListWidth
}

func normalizeTableCell(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateDisplayWidth(s string, maxWidth int) string {
	s = normalizeTableCell(s)
	if maxWidth <= 0 || ansi.StringWidth(s) <= maxWidth {
		return s
	}
	if maxWidth == 1 {
		return "…"
	}
	return ansi.Truncate(s, maxWidth, "…")
}

func padDisplayRight(s string, width int) string {
	w := ansi.StringWidth(s)
	if w >= width {
		return s
	}
	return s + strings.Repeat(" ", width-w)
}

func formatSkillGroupHeader(groupName string, count int, grp storage.SkillGroup) string {
	header := fmt.Sprintf("[%s] (%d)", groupName, count)
	if summary := formatGroupPolicySummary(grp); summary != "" {
		header += "  " + summary
	}
	if grp.Description != "" {
		header += "  — " + normalizeTableCell(grp.Description)
	}
	return header
}

func formatSkillInstallCell(policy storage.SkillEffectivePolicy) string {
	defTag := "manual"
	if policy.DefaultInstall {
		defTag = "default"
	}
	return truncateDisplayWidth(defTag+", "+formatInstallLocation(policy), maxSkillInstallWidth)
}

func formatSkillUpstreamCell(entry storage.SkillEntry) string {
	ups := entry.EffectiveUpstreams()
	if len(ups) == 0 {
		return "-"
	}
	if len(ups) == 1 {
		return truncateDisplayWidth(ups[0].Name, maxSkillUpstreamWidth)
	}
	names := make([]string, 0, len(ups))
	for _, u := range ups {
		names = append(names, u.Name)
	}
	return truncateDisplayWidth(fmt.Sprintf("%d: %s", len(ups), strings.Join(names, ", ")), maxSkillUpstreamWidth)
}

func formatExternalVerCell(entry storage.SkillEntry) string {
	if up, ok := entry.ExternalUpstream(); ok {
		if up.LastSyncedVersion != "" {
			return "ext:" + up.LastSyncedVersion
		}
		if len(up.LastSyncedFingerprint) >= 7 {
			return "ext:" + up.LastSyncedFingerprint[:7]
		}
		if len(up.LastSyncedSHA256) >= 7 {
			return "ext:" + up.LastSyncedSHA256[:7]
		}
	}
	return "ext"
}

func formatSkillUpdatedCell(entry storage.SkillEntry) string {
	if entry.UpdatedAt.IsZero() {
		return "-"
	}
	return entry.UpdatedAt.Local().Format("2006-01-02")
}

func formatSkillGroupCell(it skill.ListedSkill, displayGroup string) string {
	primary := it.Entry.NormalizedGroup()
	if displayGroup == "" {
		if len(it.ExtraGroups) > 0 {
			return truncateDisplayWidth(fmt.Sprintf("%s (+%s)", primary, strings.Join(it.ExtraGroups, ",")), maxSkillGroupColWidth)
		}
		return truncateDisplayWidth(primary, maxSkillGroupColWidth)
	}
	if primary != displayGroup {
		others := make([]string, 0, len(it.ExtraGroups))
		for _, eg := range it.ExtraGroups {
			if eg != displayGroup {
				others = append(others, eg)
			}
		}
		label := "primary:" + primary
		if len(others) > 0 {
			label += " (+" + strings.Join(others, ",") + ")"
		}
		return truncateDisplayWidth(label, maxSkillGroupColWidth)
	}
	if len(it.ExtraGroups) > 0 {
		return truncateDisplayWidth("+"+strings.Join(it.ExtraGroups, ","), maxSkillGroupColWidth)
	}
	return "-"
}

func renderSkillListTable(out io.Writer, sections []skillListSection, showGroupCol bool, groupColTitle string, termWidth int) {
	headers := []string{"SKILL", "VER"}
	if showGroupCol {
		headers = append(headers, groupColTitle)
	}
	headers = append(headers, "INSTALL", "UPSTREAM", "UPDATED")

	type renderedRow struct {
		cells []string
		desc  string
	}
	sectionRows := make([][]renderedRow, len(sections))
	colWidths := make([]int, len(headers))
	for i, h := range headers {
		colWidths[i] = ansi.StringWidth(h)
	}
	maxDescW := ansi.StringWidth("DESCRIPTION")

	for si, sec := range sections {
		rows := make([]renderedRow, 0, len(sec.items))
		for _, it := range sec.items {
			ver := it.Entry.CurrentVersion
			if it.Entry.IsExternal() {
				ver = formatExternalVerCell(it.Entry)
			} else if ver == "" {
				ver = "-"
			}
			cells := make([]string, 0, len(headers))
			cells = append(cells, normalizeTableCell(it.Entry.ID), normalizeTableCell(ver))
			if showGroupCol {
				cells = append(cells, formatSkillGroupCell(it, sec.displayGroup))
			}
			cells = append(cells,
				formatSkillInstallCell(it.Policy),
				formatSkillUpstreamCell(it.Entry),
				formatSkillUpdatedCell(it.Entry),
			)
			for i, c := range cells {
				if w := ansi.StringWidth(c); w > colWidths[i] {
					colWidths[i] = w
				}
			}
			desc := normalizeTableCell(it.Entry.Description)
			if desc == "" {
				desc = "-"
			}
			if w := ansi.StringWidth(desc); w > maxDescW {
				maxDescW = w
			}
			rows = append(rows, renderedRow{cells: cells, desc: desc})
		}
		sectionRows[si] = rows
	}

	gapW := ansi.StringWidth(skillTableColGap)
	fixedTotal := len(colWidths) * gapW
	for _, w := range colWidths {
		fixedTotal += w
	}
	descBudget := termWidth - fixedTotal
	if descBudget < minSkillDescWidth {
		descBudget = minSkillDescWidth
	}
	descColW := maxDescW
	if descColW > descBudget {
		descColW = descBudget
	}
	if minHeaderW := ansi.StringWidth("DESCRIPTION"); descColW < minHeaderW {
		descColW = minHeaderW
	}

	var headerParts, sepParts []string
	for i, h := range headers {
		headerParts = append(headerParts, padDisplayRight(h, colWidths[i]))
		sepParts = append(sepParts, strings.Repeat("─", colWidths[i]))
	}
	headerParts = append(headerParts, "DESCRIPTION")
	sepParts = append(sepParts, strings.Repeat("─", descColW))
	headerLine := strings.Join(headerParts, skillTableColGap)
	sepLine := strings.Join(sepParts, skillTableColGap)

	for si, sec := range sections {
		if si > 0 {
			fmt.Fprintln(out)
		}
		if sec.header != "" {
			fmt.Fprintln(out, sec.header)
		}
		fmt.Fprintln(out, headerLine)
		fmt.Fprintln(out, sepLine)
		for _, r := range sectionRows[si] {
			parts := make([]string, 0, len(r.cells)+1)
			for i, c := range r.cells {
				parts = append(parts, padDisplayRight(c, colWidths[i]))
			}
			parts = append(parts, truncateDisplayWidth(r.desc, descColW))
			fmt.Fprintln(out, strings.Join(parts, skillTableColGap))
		}
	}
}

var skillListCmd = &cobra.Command{
	Use:   "list",
	Short: "List skills grouped by group with install policy",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		autoPull(cmd, refreshRequested(cmd))
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		filterGroups := splitCommaFlags(skillListGroups)
		items, groups, err := mgr.ListWithPolicy(skill.ListFilter{
			Groups:      filterGroups,
			DefaultOnly: skillListDefaultOnly,
			Scope:       skillListScope,
		})
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if skillListJSON {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(items)
		}
		if len(items) == 0 {
			fmt.Fprintln(out, "No skills found")
			return nil
		}

		termWidth := resolveSkillListWidth(out)

		if len(filterGroups) == 1 {
			g, _ := storage.ValidateSkillGroup(filterGroups[0])
			showGroups := false
			for _, it := range items {
				if it.Entry.NormalizedGroup() != g || len(it.ExtraGroups) > 0 {
					showGroups = true
					break
				}
			}
			sec := skillListSection{
				header:       formatSkillGroupHeader(g, len(items), groups[g]),
				displayGroup: g,
				items:        items,
			}
			renderSkillListTable(out, []skillListSection{sec}, showGroups, "GROUPS", termWidth)
			return nil
		}

		if len(filterGroups) > 1 {
			sec := skillListSection{
				header: fmt.Sprintf("Skills (groups: %s; %d total)", strings.Join(filterGroups, ", "), len(items)),
				items:  items,
			}
			renderSkillListTable(out, []skillListSection{sec}, true, "GROUP", termWidth)
			return nil
		}

		byGroup := map[string][]skill.ListedSkill{}
		var groupNames []string
		showGroups := false
		for _, it := range items {
			g := it.Entry.NormalizedGroup()
			if _, ok := byGroup[g]; !ok {
				groupNames = append(groupNames, g)
			}
			byGroup[g] = append(byGroup[g], it)
			if len(it.ExtraGroups) > 0 {
				showGroups = true
			}
		}
		sort.Slice(groupNames, func(i, j int) bool {
			if groupNames[i] == storage.SkillDefaultGroup {
				return true
			}
			if groupNames[j] == storage.SkillDefaultGroup {
				return false
			}
			return groupNames[i] < groupNames[j]
		})

		sections := make([]skillListSection, 0, len(groupNames))
		for _, g := range groupNames {
			sections = append(sections, skillListSection{
				header:       formatSkillGroupHeader(g, len(byGroup[g]), groups[g]),
				displayGroup: g,
				items:        byGroup[g],
			})
		}
		renderSkillListTable(out, sections, showGroups, "GROUPS", termWidth)
		return nil
	},
}

func inheritSuffix(inherited bool) string {
	if inherited {
		return " (inherited)"
	}
	return ""
}

var skillShowCmd = &cobra.Command{
	Use:   "show <id>[@<version>]",
	Short: "Show skill metadata, effective install policy, and file list",
	Long:  `Show a skill's metadata, effective install policy, version history, and the files in its archive. File contents are not printed.`,
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, reqVer, err := skill.ParseSkillRef(args[0])
		if err != nil {
			return err
		}
		autoPull(cmd, refreshRequested(cmd))
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		detail, err := mgr.ShowVersionWithFetchOptions(id, reqVer, skillUpstreamFetchOpts)
		if err != nil {
			return err
		}
		e := detail.Entry
		p := detail.Policy
		fmt.Printf("ID: %s\n", e.ID)
		fmt.Printf("Group: %s\n", e.NormalizedGroup())
		fmt.Printf("Storage Mode: %s\n", e.NormalizedStorageMode())
		if len(detail.ExtraGroups) > 0 {
			fmt.Printf("Extra Groups: %s\n", strings.Join(detail.ExtraGroups, ", "))
		}
		if detail.DisplayVersion != "" {
			if detail.DisplayVersion == e.CurrentVersion {
				fmt.Printf("Version: %s (active)\n", detail.DisplayVersion)
			} else {
				fmt.Printf("Version: %s (snapshot; active: %s)\n", detail.DisplayVersion, e.CurrentVersion)
			}
		}
		fmt.Printf("Description: %s\n", e.Description)
		if ups := e.EffectiveUpstreams(); len(ups) > 0 {
			fmt.Printf("Upstreams (%d):\n", len(ups))
			for _, u := range ups {
				line := fmt.Sprintf("  - %s [%s] <- %s", u.Name, u.Mount, u.Source)
				if tag := formatUpstreamAuthTag(u); tag != "" {
					line += " " + tag
				}
				if u.LastSyncedVersion != "" {
					line += " (synced: " + u.LastSyncedVersion + ")"
				}
				fmt.Println(line)
			}
		}
		fmt.Printf("Default Install: %t%s\n", p.DefaultInstall, inheritSuffix(p.DefaultInstallInherited))
		fmt.Printf("Install Scope: %s%s\n", p.InstallScope, inheritSuffix(p.InstallScopeInherited))
		if p.InstallScope == storage.SkillScopeProject {
			pathDisp := p.InstallPath
			if pathDisp == "" {
				pathDisp = "(cwd / --dir required)"
			}
			fmt.Printf("Install Path: %s%s\n", pathDisp, inheritSuffix(p.InstallPathInherited))
		}
		fmt.Printf("Targets: %s%s\n", strings.Join(p.Targets, ", "), inheritSuffix(p.TargetsInherited))
		if e.ExtraInfo != "" {
			fmt.Println("Extra Info:")
			for _, line := range strings.Split(e.ExtraInfo, "\n") {
				fmt.Printf("  %s\n", line)
			}
		}
		fmt.Printf("Created: %s\n", e.CreatedAt)
		fmt.Printf("Updated: %s\n", e.UpdatedAt)
		if len(e.Versions) > 0 {
			fmt.Printf("Versions (%d):\n", len(e.Versions))
			for _, v := range e.Versions {
				mark := " "
				if v.Version == e.CurrentVersion {
					mark = "*"
				}
				line := fmt.Sprintf("  %s %s  %d bytes  %s", mark, v.Version, v.Size, v.CreatedAt.Format("2006-01-02 15:04:05"))
				if v.Note != "" {
					line += "  — " + v.Note
				}
				fmt.Println(line)
			}
		}
		if e.IsExternal() {
			if up, ok := e.ExternalUpstream(); ok {
				if up.LastSyncedFingerprint != "" {
					fmt.Printf("Pinned Fingerprint: %s\n", up.LastSyncedFingerprint)
				}
				fmt.Printf("Pinned SHA-256: %s\n", up.LastSyncedSHA256)
			}
			fmt.Printf("Content: %d files, %d bytes (external pointer; not stored in vault)\n", e.ExternalFiles, e.ExternalSize)
			cacheState := "miss"
			if detail.Cached {
				cacheState = "hit"
			}
			if detail.CacheDir != "" {
				fmt.Printf("Local Cache: %s (%s)\n", detail.CacheDir, cacheState)
			}
			if !detail.Cached {
				fmt.Println("Files: (not cached locally; run 'senv skill apply' to fetch)")
				return nil
			}
		} else {
			if detail.Compressed {
				fmt.Printf("Archive: %d bytes (gzip, %d bytes uncompressed)\n", detail.ArchiveSize, detail.UncompressedSize)
			} else {
				fmt.Printf("Archive: %d bytes\n", detail.ArchiveSize)
			}
		}
		fmt.Println("Files:")
		for _, f := range detail.Entries {
			if f.Dir {
				fmt.Printf("  %s/\n", f.Path)
				continue
			}
			exec := ""
			if f.Mode&0o111 != 0 {
				exec = " (executable)"
			}
			fmt.Printf("  %s  %d bytes%s\n", f.Path, f.Size, exec)
		}
		return nil
	},
}

var skillVersionCmd = &cobra.Command{
	Use:   "version",
	Short: "Manage skill version snapshots (list, use, remove, prune)",
}

func parseSkillVersionArgs(args []string) (id, version string, err error) {
	if len(args) == 1 {
		id, ver, err := skill.ParseSkillRef(args[0])
		if err != nil {
			return "", "", err
		}
		if ver == "" {
			return "", "", fmt.Errorf("version is required (use <id>@<version> or <id> <version>)")
		}
		return id, ver, nil
	}
	if err := storage.ValidateSkillID(args[0]); err != nil {
		return "", "", err
	}
	ver, err := storage.ValidateSkillVersion(args[1])
	if err != nil {
		return "", "", err
	}
	return args[0], ver, nil
}

var skillVersionListCmd = &cobra.Command{
	Use:     "list <id>",
	Aliases: []string{"ls"},
	Short:   "List all saved versions of a skill",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]
		autoPull(cmd, refreshRequested(cmd))
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		versions, current, err := mgr.ListVersions(id)
		if err != nil {
			return err
		}
		if skillVersionListJSON {
			payload := struct {
				ID             string                 `json:"id"`
				CurrentVersion string                 `json:"current_version,omitempty"`
				Versions       []storage.SkillVersion `json:"versions"`
			}{
				ID:             id,
				CurrentVersion: current,
				Versions:       versions,
			}
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(payload)
		}
		if len(versions) == 0 {
			if e, gerr := mgr.Get(id); gerr == nil && e.IsExternal() {
				fmt.Fprintf(cmd.OutOrStdout(), "Skill %s uses external pointer mode (no archive snapshots; pinned via upstream)\n", id)
				return nil
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Skill %s has no version snapshots (legacy unversioned entry)\n", id)
			return nil
		}
		fmt.Fprintf(cmd.OutOrStdout(), "Versions for %s (active: %s):\n", id, current)
		for _, v := range versions {
			mark := " "
			if v.Version == current {
				mark = "*"
			}
			hashShort := v.SHA256
			if len(hashShort) > 12 {
				hashShort = hashShort[:12]
			}
			line := fmt.Sprintf("  %s %-12s  %7d B  %-12s  %s", mark, v.Version, v.Size, hashShort, v.CreatedAt.Format("2006-01-02 15:04:05"))
			if v.Note != "" {
				line += "  — " + v.Note
			}
			fmt.Fprintln(cmd.OutOrStdout(), line)
		}
		return nil
	},
}

var skillVersionUseCmd = &cobra.Command{
	Use:   "use <id> <version> | <id>@<version>",
	Short: "Switch the active version of a skill",
	Args:  cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, ver, err := parseSkillVersionArgs(args)
		if err != nil {
			return err
		}
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		entry, err := mgr.UseVersion(id, ver)
		if err != nil {
			auditOp(session.AuditOpSkill, "skill:"+id+"@"+ver, false, "version use 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id+"@"+ver, true, "version use")
		fmt.Fprintf(cmd.OutOrStdout(), "✓ Switched skill %s active version to %s [%s]\n", entry.ID, entry.CurrentVersion, entry.NormalizedGroup())
		return nil
	},
}

var skillVersionRemoveCmd = &cobra.Command{
	Use:     "remove <id> <version> | <id>@<version>",
	Aliases: []string{"rm"},
	Short:   "Remove a non-active version snapshot of a skill",
	Args:    cobra.RangeArgs(1, 2),
	RunE: func(cmd *cobra.Command, args []string) error {
		id, ver, err := parseSkillVersionArgs(args)
		if err != nil {
			return err
		}
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		entry, err := mgr.RemoveVersion(id, ver)
		if err != nil {
			auditOp(session.AuditOpSkill, "skill:"+id+"@"+ver, false, "version remove 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill:"+entry.NormalizedGroup()+":"+id+"@"+ver, true, "version remove")
		fmt.Fprintf(cmd.OutOrStdout(), "✓ Removed version %s of skill %s (active: %s)\n", ver, entry.ID, entry.CurrentVersion)
		return nil
	},
}

var skillVersionPruneCmd = &cobra.Command{
	Use:   "prune [id...]",
	Short: "Prune old version snapshots, keeping the latest N versions",
	Long: `Remove old bundled skill version snapshots while always keeping the active
version and the most recent --keep versions (default 5). Pass one or more
skill IDs, or --all to prune every bundled skill in the vault.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if skillVersionPruneAll && len(args) > 0 {
			return fmt.Errorf("cannot specify both --all and skill IDs")
		}
		if !skillVersionPruneAll && len(args) == 0 {
			return fmt.Errorf("specify one or more skill IDs or pass --all")
		}
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		res, err := mgr.PruneVersions(skill.PruneVersionsOptions{
			IDs:    args,
			All:    skillVersionPruneAll,
			Keep:   skillVersionPruneKeep,
			DryRun: skillVersionPruneDryRun,
		})
		if err != nil {
			if !skillVersionPruneDryRun {
				auditOp(session.AuditOpSkill, "skill:version-prune", false, "version prune 失败")
			}
			return err
		}
		if !skillVersionPruneDryRun && res.TotalRemoved > 0 {
			target := "skill:all"
			if len(args) == 1 {
				target = "skill:" + args[0]
			}
			auditOp(session.AuditOpSkill, target, true, fmt.Sprintf("version prune keep=%d removed=%d", res.Keep, res.TotalRemoved))
		}
		if skillVersionPruneJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(res)
		}
		out := cmd.OutOrStdout()
		if res.TotalRemoved == 0 {
			fmt.Fprintf(out, "Nothing to prune (all target skills have <= %d version snapshots)\n", res.Keep)
			return nil
		}
		verb := "Pruned"
		if res.DryRun {
			verb = "Would prune"
		}
		for _, sr := range res.Skills {
			summary := strings.Join(sr.Removed, ", ")
			if len(sr.Removed) > 5 {
				summary = fmt.Sprintf("%s ... %s", strings.Join(sr.Removed[:3], ", "), sr.Removed[len(sr.Removed)-1])
			}
			fmt.Fprintf(out, "  %s [%s]: %d version(s) (%s), keep %d (active %s), ~%d B\n",
				sr.ID, sr.Group, len(sr.Removed), summary, sr.KeptCount, sr.ActiveVersion, sr.FreedBytes)
		}
		fmt.Fprintf(out, "✓ %s %d version snapshot(s) across %d skill(s) (~%d B)\n",
			verb, res.TotalRemoved, len(res.Skills), res.TotalFreedBytes)
		return nil
	},
}

var skillRemoveCmd = &cobra.Command{
	Use:     "remove <id>",
	Aliases: []string{"rm"},
	Short:   "Remove a skill from the vault",
	Long:    `Remove a skill from the vault. Directories already applied to this machine are left untouched.`,
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		id := args[0]
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		if err := mgr.Remove(id); err != nil {
			auditOp(session.AuditOpSkill, "skill:"+id, false, "remove 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill:"+id, true, "remove")
		fmt.Printf("✓ Removed skill %s\n", id)
		return nil
	},
}

var skillGroupCmd = &cobra.Command{
	Use:   "group",
	Short: "Manage skill groups and group-level default install policies",
}

var skillGroupListCmd = &cobra.Command{
	Use:   "list",
	Short: "List skill groups",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		autoPull(cmd, refreshRequested(cmd))
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		groups, err := mgr.ListGroups()
		if err != nil {
			return err
		}
		if skillGrpListJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(groups)
		}
		if len(groups) == 0 {
			fmt.Println("No skill groups found")
			return nil
		}
		fmt.Println("Skill Groups:")
		for _, g := range groups {
			countText := fmt.Sprintf("%d skill(s)", g.Count)
			if g.ExtraCount > 0 {
				countText = fmt.Sprintf("%d skill(s): %d primary, %d extra", g.Count, g.PrimaryCount, g.ExtraCount)
			}
			line := fmt.Sprintf("  %s (%s)", g.Group.Name, countText)
			if summary := formatGroupPolicySummary(g.Group); summary != "" {
				line += "  [" + summary + "]"
			}
			fmt.Println(line)
			if g.Group.Description != "" {
				fmt.Printf("    Description: %s\n", g.Group.Description)
			}
		}
		return nil
	},
}

var skillGroupShowCmd = &cobra.Command{
	Use:   "show <name>",
	Short: "Show a skill group's policy and members",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		autoPull(cmd, refreshRequested(cmd))
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		detail, err := mgr.GetGroup(args[0])
		if err != nil {
			return err
		}
		if skillGrpShowJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(detail)
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "Group: %s\n", detail.Group.Name)
		if detail.Group.Description != "" {
			fmt.Fprintf(out, "Description: %s\n", detail.Group.Description)
		}
		if summary := formatGroupPolicySummary(detail.Group); summary != "" {
			fmt.Fprintf(out, "Policy: %s\n", summary)
		}
		fmt.Fprintf(out, "Members (%d: %d primary, %d extra):\n", len(detail.Members), detail.PrimaryCount, detail.ExtraCount)
		for _, m := range detail.Members {
			label := m.Entry.ID
			if m.Entry.CurrentVersion != "" {
				label += "@" + m.Entry.CurrentVersion
			}
			role := "primary"
			if !m.Primary {
				role = "extra; primary: " + m.Entry.NormalizedGroup()
			}
			line := fmt.Sprintf("  %s [%s]", label, role)
			if m.Entry.Description != "" {
				line += " — " + m.Entry.Description
			}
			fmt.Fprintln(out, line)
		}
		return nil
	},
}

var skillGroupAddCmd = &cobra.Command{
	Use:   "add <name>",
	Short: "Register a skill group with description and default install policy",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		if strings.TrimSpace(skillGrpDescription) == "" {
			return fmt.Errorf("--description is required and must be non-empty")
		}
		var defaultPtr *bool
		if cmd.Flags().Changed("default-install") {
			v := skillGrpDefault
			defaultPtr = &v
		}
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		grp, err := mgr.AddGroup(skill.GroupOptions{
			Name:           name,
			Description:    skillGrpDescription,
			DefaultInstall: defaultPtr,
			InstallScope:   skillGrpScope,
			InstallPath:    skillGrpInstallPath,
			Targets:        skillGrpTargets,
			Skills:         splitCommaFlags(skillGrpSkills),
		})
		if err != nil {
			auditOp(session.AuditOpSkill, "skill-group:"+name, false, "group add 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill-group:"+grp.Name, true, "group add")
		fmt.Printf("✓ Added skill group %s\n", grp.Name)
		return nil
	},
}

var skillGroupEditCmd = &cobra.Command{
	Use:   "edit <name>",
	Short: "Edit a skill group's description or default install policy",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		opts := skill.GroupEditOptions{Name: name}
		changed := 0
		if cmd.Flags().Changed("description") {
			d := skillGrpDescription
			opts.Description = &d
			changed++
		}
		if cmd.Flags().Changed("default-install") {
			v, err := parseTriStateBool(skillGrpEditDefault)
			if err != nil {
				return err
			}
			opts.DefaultInstallSet = true
			opts.DefaultInstall = v
			changed++
		}
		if cmd.Flags().Changed("scope") {
			opts.InstallScopeSet = true
			if !isInheritToken(skillGrpScope) {
				opts.InstallScope = skillGrpScope
			}
			changed++
		}
		if cmd.Flags().Changed("install-path") {
			opts.InstallPathSet = true
			if !isInheritToken(skillGrpInstallPath) {
				opts.InstallPath = skillGrpInstallPath
			}
			changed++
		}
		if cmd.Flags().Changed("target") {
			opts.TargetsSet = true
			if !(len(skillGrpTargets) == 1 && isInheritToken(skillGrpTargets[0])) {
				opts.Targets = skillGrpTargets
			}
			changed++
		}
		if changed == 0 {
			return fmt.Errorf("specify at least one field to edit (--description, --default-install, --scope, --install-path, --target)")
		}
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		grp, err := mgr.EditGroup(opts)
		if err != nil {
			auditOp(session.AuditOpSkill, "skill-group:"+name, false, "group edit 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill-group:"+grp.Name, true, "group edit")
		fmt.Printf("✓ Updated skill group %s\n", grp.Name)
		return nil
	},
}

var skillGroupDeleteCmd = &cobra.Command{
	Use:     "delete <name>",
	Aliases: []string{"rm"},
	Short:   "Delete a skill group (use --force when extra-member references exist)",
	Args:    cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		name := args[0]
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		if err := mgr.DeleteGroupWithOptions(name, skillGrpDeleteForce); err != nil {
			auditOp(session.AuditOpSkill, "skill-group:"+name, false, "group delete 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill-group:"+name, true, "group delete")
		fmt.Printf("✓ Deleted skill group %s\n", name)
		return nil
	},
}

var skillGroupMemberCmd = &cobra.Command{
	Use:   "member",
	Short: "Manage extra skill members in a group (add, remove, set)",
	Long: `Manage many-to-many scene memberships for a skill group.
Skills keep their primary storage group while appearing as extra members in any
number of custom scene groups for 'skill apply --group <g1,g2>'.`,
}

var skillGroupMemberAddCmd = &cobra.Command{
	Use:     "add <group> <id> [id...]",
	Aliases: []string{"a"},
	Short:   "Add skill(s) as extra members of a group",
	Args:    cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		groupName := args[0]
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		grp, err := mgr.AddGroupMembers(groupName, args[1:])
		if err != nil {
			auditOp(session.AuditOpSkill, "skill-group:"+groupName, false, "group member add 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill-group:"+grp.Name, true, "group member add")
		fmt.Fprintf(cmd.OutOrStdout(), "✓ Updated group %s (%d extra member(s))\n", grp.Name, len(grp.Skills))
		return nil
	},
}

var skillGroupMemberRemoveCmd = &cobra.Command{
	Use:     "remove <group> <id> [id...]",
	Aliases: []string{"rm"},
	Short:   "Remove extra skill member(s) from a group",
	Args:    cobra.MinimumNArgs(2),
	RunE: func(cmd *cobra.Command, args []string) error {
		groupName := args[0]
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		grp, err := mgr.RemoveGroupMembers(groupName, args[1:])
		if err != nil {
			auditOp(session.AuditOpSkill, "skill-group:"+groupName, false, "group member remove 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill-group:"+grp.Name, true, "group member remove")
		fmt.Fprintf(cmd.OutOrStdout(), "✓ Updated group %s (%d extra member(s))\n", grp.Name, len(grp.Skills))
		return nil
	},
}

var skillGroupMemberSetCmd = &cobra.Command{
	Use:   "set <group> [<id...> | --clear]",
	Short: "Replace extra skill members of a group (primary members stay unchanged)",
	Args:  cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		groupName := args[0]
		if skillGrpMemberClear && len(args) > 1 {
			return fmt.Errorf("--clear cannot be combined with skill ids")
		}
		if !skillGrpMemberClear && len(args) == 1 {
			return fmt.Errorf("specify skill id(s) or pass --clear to remove all extra members from group %q", groupName)
		}
		var ids []string
		if !skillGrpMemberClear {
			ids = args[1:]
		}
		mgr, err := getSkillManager()
		if err != nil {
			return err
		}
		grp, err := mgr.SetGroupMembers(groupName, ids)
		if err != nil {
			auditOp(session.AuditOpSkill, "skill-group:"+groupName, false, "group member set 失败")
			return err
		}
		auditOp(session.AuditOpSkill, "skill-group:"+grp.Name, true, "group member set")
		fmt.Fprintf(cmd.OutOrStdout(), "✓ Set group %s extra members (%d)\n", grp.Name, len(grp.Skills))
		return nil
	},
}

var skillApplyCmd = &cobra.Command{
	Use:   "apply [id[@version] ...] | --group <g1,g2> | --default | --all",
	Short: "Write skills from the vault into local agent skills directories",
	Long: `Expand skills from the vault into agent skills directories.

Skill selection (exactly one):
  apply <id>[@<version>] ...   one or more skill ids (optionally pinned to a version snapshot)
  --group <group>[,<group>...] every skill in those group(s) (primary + extra members, repeatable)
  --default                    every skill whose effective default_install is true
  --all                        every skill in the vault (select-all)

Install location:
  (omitted)                 auto-route each skill by its effective install_scope /
                            install_path (global -> $HOME; project with path ->
                            that directory if it exists, otherwise skip-missing-path;
                            project without path -> skip-project-only)
  --scope global            force $HOME; project-scoped skills are skipped with
                            skip-scope-mismatch unless --force-scope is passed
  --scope project           install into current working directory (or --dir <path>)

Target roots (optional; default is each skill's effective targets):
  --target agents|claude|all   repeatable or comma-separated
                               agents → .agents/skills
                               claude → .claude/skills
                               all    → both (select-all targets)

Per target directory the plan is one of:
  create               target does not exist
  skip                 a senv-managed directory already has identical content
  skip-conflict        target is a symbolic link, non-directory, or an existing
                       directory without a .senv-owned marker (unless --adopt is passed
                       for a plain directory); left untouched, with a warning
  skip-missing-path    project install_path does not exist on this machine
  skip-project-only    project skill has no install_path; run with --scope project
  skip-scope-mismatch  project skill skipped under --scope global (use --force-scope)
  backup+overwrite     a senv-managed directory (has .senv-owned) whose content differs,
                       or an unmanaged plain directory when --adopt is passed;
                       the old tree moves to $HOME/.local/state/senv/skill-apply/backups/
                       (outside the skills directories) before the new one is swapped in

Use --dry-run to print the plan only. Without --yes a confirmation is required.
This command never uninstalls skills; use 'skill unapply' to remove managed trees.
dotf is not involved.`,
	Args: cobra.ArbitraryArgs,
	RunE: runSkillApply,
}

var skillUnapplyCmd = &cobra.Command{
	Use:   "unapply [id ...] | --group <g1,g2> | --default | --all",
	Short: "Remove senv-managed skill directories from local agent skills roots",
	Long: `Remove skill directories that were written by 'skill apply' (directories that
contain a .senv-owned marker). Selection, --scope, --dir, and --target match 'skill apply'.

Per target directory the plan is one of:
  remove               senv-managed directory will be deleted
  skip                 target is not present
  skip-conflict        symbolic link, or directory without .senv-owned; left untouched
  skip-missing-path    project install_path does not exist on this machine
  skip-project-only    project skill has no install_path; run with --scope project
  skip-scope-mismatch  project skill skipped under --scope global (use --force-scope)

Vault entries are not deleted. Use --dry-run to print the plan only.`,
	Args: cobra.ArbitraryArgs,
	RunE: runSkillUnapply,
}

func init() {
	rootCmd.AddCommand(skillCmd)
	skillCmd.AddCommand(skillAddCmd, skillEditCmd, skillListCmd, skillShowCmd, skillRemoveCmd, skillGroupCmd, skillVersionCmd, skillApplyCmd, skillUnapplyCmd)
	skillGroupCmd.AddCommand(skillGroupListCmd, skillGroupShowCmd, skillGroupAddCmd, skillGroupEditCmd, skillGroupDeleteCmd, skillGroupMemberCmd)
	skillGroupMemberCmd.AddCommand(skillGroupMemberAddCmd, skillGroupMemberRemoveCmd, skillGroupMemberSetCmd)
	skillVersionCmd.AddCommand(skillVersionListCmd, skillVersionUseCmd, skillVersionRemoveCmd, skillVersionPruneCmd)

	for _, c := range []*cobra.Command{skillApplyCmd, skillUnapplyCmd} {
		c.Flags().StringArrayVar(&skillApplyGroups, "group", nil, "every skill in these group(s) (repeatable / comma-separated)")
		c.Flags().BoolVar(&skillApplyDefault, "default", false, "every skill with effective default_install=true")
		c.Flags().BoolVar(&skillApplyAll, "all", false, "every skill in the vault")
		c.Flags().StringVar(&skillApplyScope, "scope", "", "override install scope: global ($HOME) or project (CWD/--dir); omitted = route by skill policy")
		c.Flags().StringVar(&skillApplyDir, "dir", "", "project directory for --scope project (supports ~/...)")
		c.Flags().BoolVar(&skillApplyForceScope, "force-scope", false, "allow --scope global to apply project-scoped skills")
		c.Flags().StringArrayVar(&skillApplyTargets, "target", nil, "skills root: agents, claude, or all (repeatable / comma-separated; omitted = skill policy)")
		c.Flags().BoolVar(&skillApplyDryRun, "dry-run", false, "print the plan without writing anything")
		c.Flags().BoolVarP(&skillApplyYes, "yes", "y", false, "do not ask for confirmation")
		addRefreshFlag(c)
	}
	skillApplyCmd.Flags().BoolVar(&skillApplyAdopt, "adopt", false, "back up and adopt existing unmanaged skill directories (without .senv-owned; symlinks are still skipped)")

	skillAddCmd.Flags().StringVar(&skillSource, "source", "", "skill source directory or single SKILL.md file")
	skillAddCmd.Flags().StringVar(&skillGroup, "group", "", "primary group name (default: default; with --force keeps the existing group)")
	skillAddCmd.Flags().StringArrayVar(&skillAddExtraGroups, "extra-group", nil, "also add skill to existing custom scene group(s) (repeatable / comma-separated)")
	skillAddCmd.Flags().StringVar(&skillDescription, "description", "", "human-readable description")
	skillAddCmd.Flags().BoolVar(&skillAddDefault, "default-install", false, "mark this skill for 'skill apply --default'")
	skillAddCmd.Flags().BoolVar(&skillAddNoDefault, "no-default-install", false, "explicitly exclude this skill from 'skill apply --default'")
	skillAddCmd.Flags().StringVar(&skillAddScope, "scope", "", "install scope: global or project (omitted = inherit group)")
	skillAddCmd.Flags().StringVar(&skillAddInstallPath, "install-path", "", "recommended project directory for --scope project (e.g. ~/code)")
	skillAddCmd.Flags().StringArrayVar(&skillAddTargets, "target", nil, "target roots: agents, claude, or all (omitted = inherit group)")
	skillAddCmd.Flags().StringVar(&skillAddExtra, "extra", "", "extra Markdown context appended to SKILL.md on apply (do not put secrets)")
	skillAddCmd.Flags().StringVar(&skillAddExtraFile, "extra-file", "", "read extra Markdown context from file (or '-' for stdin)")
	skillAddCmd.Flags().StringVar(&skillAddUpstream, "upstream", "", "upstream source to track (local ~/... or /..., github://owner/repo[/path][@ref], http(s):// URL, or skillhub[+http|+https]:// URI)")
	skillAddCmd.Flags().StringVar(&skillAddUpstreamName, "upstream-name", "", "name for the upstream binding (default: skill id)")
	skillAddCmd.Flags().StringVar(&skillAddUpstreamMount, "mount", "", "mount path for --upstream (default: references/<name>; use '.' for root mirror)")
	skillAddCmd.Flags().StringVar(&skillAddUpstreamAuth, "upstream-auth", "", "secret reference for --upstream ({{env:group:key}}, {{text:group:key}}, or env:VAR_NAME)")
	skillAddCmd.Flags().StringVar(&skillAddUpstreamAuthHeader, "upstream-auth-header", "", "custom HTTP auth header name for --upstream-auth (default: Authorization Bearer)")
	skillAddCmd.Flags().StringVar(&skillAddVersion, "version", "", "explicit version label (overrides SKILL.md frontmatter)")
	skillAddCmd.Flags().StringVar(&skillAddNote, "note", "", "short release note for this version")
	skillAddCmd.Flags().StringVar(&skillAddMode, "mode", "", "storage mode: bundled (default, encrypted in vault) or external (remote upstream pointer, not stored in vault)")
	skillAddCmd.Flags().IntVar(&skillAddKeepVersions, "keep-versions", skill.DefaultKeepVersions, "max version snapshots to keep per skill (0 keeps all)")
	skillAddCmd.Flags().BoolVar(&skillAddStrictLinks, "strict-links", false, "fail if relative Markdown links inside the skill are broken")
	skillAddCmd.Flags().BoolVar(&skillForce, "force", false, "replace an existing skill or version snapshot")
	skillAddCmd.MarkFlagsOneRequired("source", "upstream")

	skillEditCmd.Flags().StringVar(&skillEditGroup, "group", "", "move skill to another primary group")
	skillEditCmd.Flags().StringArrayVar(&skillEditAddGroups, "add-group", nil, "add skill as extra member of existing group(s) (repeatable / comma-separated)")
	skillEditCmd.Flags().StringArrayVar(&skillEditRemoveGroups, "remove-group", nil, "remove skill from extra group(s) (repeatable / comma-separated)")
	skillEditCmd.Flags().StringVar(&skillEditDescription, "description", "", "update description")
	skillEditCmd.Flags().StringVar(&skillEditDefault, "default-install", "", "true, false, or inherit")
	skillEditCmd.Flags().StringVar(&skillEditScope, "scope", "", "global, project, or inherit")
	skillEditCmd.Flags().StringVar(&skillEditInstallPath, "install-path", "", "project directory (e.g. ~/code) or empty/inherit to clear")
	skillEditCmd.Flags().StringArrayVar(&skillEditTargets, "target", nil, "agents, claude, all, or inherit")
	skillEditCmd.Flags().StringVar(&skillEditExtra, "extra", "", "extra Markdown context appended to SKILL.md on apply (empty/clear to remove)")
	skillEditCmd.Flags().StringVar(&skillEditExtraFile, "extra-file", "", "read extra Markdown context from file (or '-' for stdin)")
	skillEditCmd.Flags().StringVar(&skillEditUpstream, "upstream", "", "single upstream source (~/... or /... path, github://owner/repo[/path][@ref], http(s)/skillhub URL, or empty/clear to remove all; use 'skill upstream' for multiple)")
	skillEditCmd.Flags().StringVar(&skillEditUpstreamMount, "mount", "", "mount path when binding a single upstream via --upstream (default: references/<id>; '.' for root)")
	skillEditCmd.Flags().StringVar(&skillEditUpstreamAuth, "upstream-auth", "", "secret reference for single upstream ({{env:group:key}}, {{text:group:key}}, env:VAR_NAME, or clear)")
	skillEditCmd.Flags().StringVar(&skillEditUpstreamAuthHeader, "upstream-auth-header", "", "custom HTTP auth header name for single upstream (or clear for Authorization Bearer)")
	skillEditCmd.Flags().StringVar(&skillEditMode, "mode", "", "convert storage mode: bundled or external (remote root upstream only)")
	skillEditCmd.Flags().BoolVar(&skillEditForce, "force", false, "with --mode external, discard unpushed local archive edits and re-pin from upstream")

	skillListCmd.Flags().StringArrayVar(&skillListGroups, "group", nil, "filter by group(s) (primary + extra members; repeatable / comma-separated)")
	skillListCmd.Flags().BoolVar(&skillListDefaultOnly, "default", false, "only list skills with effective default_install=true")
	skillListCmd.Flags().StringVar(&skillListScope, "scope", "", "filter by effective install scope (global or project)")
	skillListCmd.Flags().BoolVar(&skillListJSON, "json", false, "output as JSON")
	addRefreshFlag(skillListCmd)
	addRefreshFlag(skillShowCmd)

	skillGroupListCmd.Flags().BoolVar(&skillGrpListJSON, "json", false, "output as JSON")
	addRefreshFlag(skillGroupListCmd)

	skillGroupShowCmd.Flags().BoolVar(&skillGrpShowJSON, "json", false, "output as JSON")
	addRefreshFlag(skillGroupShowCmd)

	skillVersionListCmd.Flags().BoolVar(&skillVersionListJSON, "json", false, "output as JSON")
	addRefreshFlag(skillVersionListCmd)

	skillVersionPruneCmd.Flags().BoolVar(&skillVersionPruneAll, "all", false, "prune all bundled skills in the vault")
	skillVersionPruneCmd.Flags().IntVar(&skillVersionPruneKeep, "keep", skill.DefaultKeepVersions, "number of latest version snapshots to keep per skill (always includes active)")
	skillVersionPruneCmd.Flags().BoolVar(&skillVersionPruneDryRun, "dry-run", false, "preview versions to remove without deleting anything")
	skillVersionPruneCmd.Flags().BoolVar(&skillVersionPruneJSON, "json", false, "output as JSON")

	skillGroupAddCmd.Flags().StringVar(&skillGrpDescription, "description", "", "group description (required)")
	skillGroupAddCmd.Flags().BoolVar(&skillGrpDefault, "default-install", false, "group default for 'skill apply --default'")
	skillGroupAddCmd.Flags().StringVar(&skillGrpScope, "scope", "", "group default install scope: global or project")
	skillGroupAddCmd.Flags().StringVar(&skillGrpInstallPath, "install-path", "", "group default project directory (requires --scope project)")
	skillGroupAddCmd.Flags().StringArrayVar(&skillGrpTargets, "target", nil, "group default target roots: agents, claude, or all")
	skillGroupAddCmd.Flags().StringArrayVar(&skillGrpSkills, "skill", nil, "initial extra skill member(s) (repeatable / comma-separated)")

	skillGroupEditCmd.Flags().StringVar(&skillGrpDescription, "description", "", "update group description")
	skillGroupEditCmd.Flags().StringVar(&skillGrpEditDefault, "default-install", "", "true, false, or inherit")
	skillGroupEditCmd.Flags().StringVar(&skillGrpScope, "scope", "", "global, project, or inherit")
	skillGroupEditCmd.Flags().StringVar(&skillGrpInstallPath, "install-path", "", "project directory or empty/inherit to clear")
	skillGroupEditCmd.Flags().StringArrayVar(&skillGrpTargets, "target", nil, "agents, claude, all, or inherit")

	skillGroupDeleteCmd.Flags().BoolVar(&skillGrpDeleteForce, "force", false, "delete custom group even if extra skill references exist (skills are kept)")
	skillGroupMemberSetCmd.Flags().BoolVar(&skillGrpMemberClear, "clear", false, "remove all extra skill members from the group")
}

type resolvedSkillTarget struct {
	entry   storage.SkillEntry
	policy  storage.SkillEffectivePolicy
	version string         // 非空表示显式指定了版本快照
	applier *skill.Applier // nil 时表示该条目被前置路由跳过
	skip    *skill.PlanItem
}

type skillApplyContext struct {
	mgr   *skill.Manager
	items []resolvedSkillTarget
}

func resolveSkillApplyContext(cmd *cobra.Command, args []string) (*skillApplyContext, error) {
	applyGroups := splitCommaFlags(skillApplyGroups)
	selectors := 0
	if len(args) > 0 {
		selectors++
	}
	if len(applyGroups) > 0 {
		selectors++
	}
	if skillApplyDefault {
		selectors++
	}
	if skillApplyAll {
		selectors++
	}
	if selectors != 1 {
		return nil, fmt.Errorf("specify exactly one of: skill id(s), --group <group>, --default, --all")
	}

	scope := strings.ToLower(strings.TrimSpace(skillApplyScope))
	if scope != "" && scope != storage.SkillScopeGlobal && scope != storage.SkillScopeProject {
		return nil, fmt.Errorf("--scope must be global or project (got %q)", skillApplyScope)
	}
	if skillApplyDir != "" {
		if scope == storage.SkillScopeGlobal {
			return nil, fmt.Errorf("--dir cannot be used with --scope global")
		}
		scope = storage.SkillScopeProject
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home directory: %w", err)
	}

	var explicitProjectBase string
	if scope == storage.SkillScopeProject {
		if skillApplyDir != "" {
			expanded, err := skill.ExpandInstallPath(home, skillApplyDir)
			if err != nil {
				// 允许相对路径（相对于 CWD）
				if !filepath.IsAbs(skillApplyDir) && !strings.HasPrefix(skillApplyDir, "~") {
					abs, absErr := filepath.Abs(skillApplyDir)
					if absErr != nil {
						return nil, fmt.Errorf("resolve --dir %q: %w", skillApplyDir, absErr)
					}
					expanded = abs
				} else {
					return nil, err
				}
			}
			fi, statErr := os.Stat(expanded)
			if statErr != nil || !fi.IsDir() {
				return nil, fmt.Errorf("--dir %q does not exist or is not a directory", expanded)
			}
			explicitProjectBase = expanded
		} else {
			cwd, err := os.Getwd()
			if err != nil {
				return nil, fmt.Errorf("resolve project directory: %w", err)
			}
			explicitProjectBase = cwd
		}
	}

	var explicitRoots []string
	if len(skillApplyTargets) > 0 {
		roots, err := skill.ResolveRoots(skillApplyTargets)
		if err != nil {
			return nil, err
		}
		explicitRoots = roots
	}

	autoPull(cmd, refreshRequested(cmd))
	mgr, err := getSkillManager()
	if err != nil {
		return nil, err
	}

	type selectedSkill struct {
		item    skill.ListedSkill
		version string
	}
	var selected []selectedSkill
	switch {
	case len(args) > 0:
		seenVer := map[string]string{}
		seen := map[string]bool{}
		for _, raw := range args {
			id, reqVer, err := skill.ParseSkillRef(raw)
			if err != nil {
				return nil, err
			}
			if seen[id] {
				if seenVer[id] != reqVer {
					return nil, fmt.Errorf("conflicting versions requested for skill %q in one apply command", id)
				}
				continue
			}
			entry, policy, err := mgr.GetWithPolicy(id)
			if err != nil {
				return nil, err
			}
			if reqVer != "" {
				if _, ok := entry.FindVersion(reqVer); !ok {
					return nil, fmt.Errorf("version %q not found for skill %q", reqVer, id)
				}
			}
			seen[id] = true
			seenVer[id] = reqVer
			selected = append(selected, selectedSkill{
				item:    skill.ListedSkill{Entry: *entry, Policy: policy},
				version: reqVer,
			})
		}
	case skillApplyDefault:
		listed, _, err := mgr.ListWithPolicy(skill.ListFilter{DefaultOnly: true})
		if err != nil {
			return nil, err
		}
		for _, it := range listed {
			selected = append(selected, selectedSkill{item: it})
		}
	case len(applyGroups) > 0:
		if err := mgr.RequireGroupsExist(applyGroups); err != nil {
			return nil, err
		}
		listed, _, err := mgr.ListWithPolicy(skill.ListFilter{Groups: applyGroups})
		if err != nil {
			return nil, err
		}
		for _, it := range listed {
			selected = append(selected, selectedSkill{item: it})
		}
	default:
		listed, _, err := mgr.ListWithPolicy(skill.ListFilter{})
		if err != nil {
			return nil, err
		}
		for _, it := range listed {
			selected = append(selected, selectedSkill{item: it})
		}
	}

	stateDir := filepath.Join(home, ".local", "state", "senv", "skill-apply")
	resolved := make([]resolvedSkillTarget, 0, len(selected))
	for _, sel := range selected {
		it := sel.item
		target := resolvedSkillTarget{entry: it.Entry, policy: it.Policy, version: sel.version}
		var base string
		switch scope {
		case storage.SkillScopeGlobal:
			if it.Policy.InstallScope == storage.SkillScopeProject && !skillApplyForceScope {
				target.skip = &skill.PlanItem{
					ID:     it.Entry.ID,
					Target: home,
					Action: skill.ActionSkipScopeMismatch,
					Reason: "skill is project-scoped; pass --force-scope to apply globally",
				}
				resolved = append(resolved, target)
				continue
			}
			base = home
		case storage.SkillScopeProject:
			base = explicitProjectBase
		default: // auto-route by effective policy
			if it.Policy.InstallScope == storage.SkillScopeProject {
				if it.Policy.InstallPath == "" {
					target.skip = &skill.PlanItem{
						ID:     it.Entry.ID,
						Target: "(project)",
						Action: skill.ActionSkipProjectOnly,
						Reason: "project-scoped skill has no install_path; run with --scope project [--dir <path>]",
					}
					resolved = append(resolved, target)
					continue
				}
				expanded, err := skill.ExpandInstallPath(home, it.Policy.InstallPath)
				if err != nil {
					target.skip = &skill.PlanItem{
						ID:     it.Entry.ID,
						Target: it.Policy.InstallPath,
						Action: skill.ActionSkipMissingPath,
						Reason: err.Error(),
					}
					resolved = append(resolved, target)
					continue
				}
				fi, statErr := os.Stat(expanded)
				if statErr != nil || !fi.IsDir() {
					target.skip = &skill.PlanItem{
						ID:     it.Entry.ID,
						Target: expanded,
						Action: skill.ActionSkipMissingPath,
						Reason: "install_path does not exist on this machine",
					}
					resolved = append(resolved, target)
					continue
				}
				base = expanded
			} else {
				base = home
			}
		}

		roots := explicitRoots
		if len(roots) == 0 {
			r, err := skill.ResolveRoots(it.Policy.Targets)
			if err != nil {
				return nil, fmt.Errorf("skill %s targets: %w", it.Entry.ID, err)
			}
			roots = r
		}
		applier := skill.NewApplier(base)
		applier.Roots = roots
		if base != home {
			// Keep backups out of the project tree so agents do not load them as skills.
			applier.StateDir = stateDir
		}
		target.applier = applier
		resolved = append(resolved, target)
	}

	return &skillApplyContext{mgr: mgr, items: resolved}, nil
}

func isWarningSkip(a skill.Action) bool {
	return a == skill.ActionSkipConflict ||
		a == skill.ActionSkipMissingPath ||
		a == skill.ActionSkipProjectOnly ||
		a == skill.ActionSkipScopeMismatch
}

func formatApplyVersionSuffix(it skill.PlanItem) string {
	switch {
	case it.TargetVersion != "" && it.InstalledVersion != "" && it.InstalledVersion != it.TargetVersion:
		return fmt.Sprintf(" (%s -> %s)", it.InstalledVersion, it.TargetVersion)
	case it.TargetVersion != "":
		return fmt.Sprintf(" (%s)", it.TargetVersion)
	default:
		return ""
	}
}

func runSkillApply(cmd *cobra.Command, args []string) error {
	ctx, err := resolveSkillApplyContext(cmd, args)
	if err != nil {
		return err
	}
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	if len(ctx.items) == 0 {
		fmt.Fprintln(out, "No skills to apply")
		return nil
	}

	type applyPayload struct {
		data       []byte
		srcDir     string
		sha256     string
		version    string
		upstream   string
		isExternal bool
	}
	payloads := map[string]applyPayload{}
	batchFetch := newBatchSkillFetchOptions()
	failures := 0
	changes := 0
	fmt.Fprintln(out, "Plan:")
	for _, tgt := range ctx.items {
		id := tgt.entry.ID
		if tgt.skip != nil {
			fmt.Fprintf(out, "  [%s] %s -> %s\n", tgt.skip.Action, tgt.skip.ID, tgt.skip.Target)
			fmt.Fprintf(errOut, "warning: skipped %s (%s): %s\n", tgt.skip.ID, tgt.skip.Target, tgt.skip.Reason)
			continue
		}
		var (
			items   []skill.PlanItem
			payload applyPayload
			planErr error
		)
		if tgt.entry.IsExternal() {
			if tgt.version != "" {
				planErr = fmt.Errorf("external skill %q does not support @%s version snapshots", id, tgt.version)
			} else {
				entry, cacheDir, cerr := ctx.mgr.EnsureExternalCached(commandContext(cmd), id, batchFetch)
				if cerr != nil {
					planErr = cerr
				} else {
					up, _ := entry.ExternalUpstream()
					items, planErr = tgt.applier.PlanDirWithOptions(id, cacheDir, up.LastSyncedSHA256, skill.ApplyOptions{
						ExtraInfo: tgt.entry.ExtraInfo,
						Version:   up.LastSyncedVersion,
						Mode:      "external",
						Upstream:  up.Source,
						Adopt:     skillApplyAdopt,
					})
					if planErr == nil {
						payload = applyPayload{
							srcDir:     cacheDir,
							sha256:     up.LastSyncedSHA256,
							version:    up.LastSyncedVersion,
							upstream:   up.Source,
							isExternal: true,
						}
					}
				}
			}
		} else {
			_, archive, targetVer, aerr := ctx.mgr.ArchiveVersion(id, tgt.version)
			if aerr != nil {
				planErr = aerr
			} else {
				items, planErr = tgt.applier.PlanWithOptions(id, archive, skill.ApplyOptions{
					ExtraInfo: tgt.entry.ExtraInfo,
					Version:   targetVer,
					Mode:      "bundled",
					Adopt:     skillApplyAdopt,
				})
				if planErr == nil {
					payload = applyPayload{data: archive, version: targetVer}
				}
			}
		}
		if planErr == nil {
			payloads[id] = payload
			for _, it := range items {
				fmt.Fprintf(out, "  [%s] %s -> %s%s\n", it.Action, it.ID, it.Target, formatApplyVersionSuffix(it))
				switch {
				case isWarningSkip(it.Action):
					fmt.Fprintf(errOut, "warning: skipped %s: %s\n", it.Target, it.Reason)
				case it.Action.Changes():
					changes++
				}
			}
			continue
		}
		failures++
		fmt.Fprintf(errOut, "error: skill %s: %v\n", id, planErr)
	}

	finish := func() error {
		if failures > 0 {
			return fmt.Errorf("%d skill(s) failed", failures)
		}
		return nil
	}
	if skillApplyDryRun {
		fmt.Fprintln(out, "Dry run: nothing was written")
		return finish()
	}
	if changes == 0 {
		fmt.Fprintln(out, "Nothing to apply")
		return finish()
	}
	if !skillApplyYes {
		if !stdinIsTerminal() {
			return fmt.Errorf("refusing to apply %d change(s) without confirmation on a non-interactive stdin; pass --yes", changes)
		}
		if !confirmPrompt(fmt.Sprintf("Apply %d change(s)? [y/N] ", changes)) {
			fmt.Fprintln(out, "Aborted")
			return nil
		}
	}

	for _, tgt := range ctx.items {
		id := tgt.entry.ID
		if tgt.skip != nil || tgt.applier == nil {
			continue
		}
		pl, ok := payloads[id]
		if !ok {
			continue
		}
		var (
			results []skill.Result
			err     error
		)
		if pl.isExternal {
			results, err = tgt.applier.ApplyDirWithOptions(id, pl.srcDir, pl.sha256, skill.ApplyOptions{
				ExtraInfo: tgt.entry.ExtraInfo,
				Version:   pl.version,
				Mode:      "external",
				Upstream:  pl.upstream,
				Adopt:     skillApplyAdopt,
			})
		} else {
			results, err = tgt.applier.ApplyWithOptions(id, pl.data, skill.ApplyOptions{
				ExtraInfo: tgt.entry.ExtraInfo,
				Version:   pl.version,
				Mode:      "bundled",
				Adopt:     skillApplyAdopt,
			})
		}
		if err != nil {
			failures++
			auditOp(session.AuditOpSkill, "skill:"+id, false, "apply 失败")
			fmt.Fprintf(errOut, "error: skill %s: %v\n", id, err)
			continue
		}
		failed := false
		for _, r := range results {
			switch {
			case r.Err != nil:
				failed = true
				fmt.Fprintf(errOut, "error: %s: %v\n", r.Target, r.Err)
			case r.Action.Changes():
				fmt.Fprintf(out, "✓ %s %s -> %s%s\n", r.Action, r.ID, r.Target, formatApplyVersionSuffix(r.PlanItem))
				if r.Backup != "" {
					fmt.Fprintf(out, "  old tree backed up at %s\n", r.Backup)
				}
			}
		}
		if failed {
			failures++
			auditOp(session.AuditOpSkill, "skill:"+id, false, "apply 失败")
		} else {
			auditTarget := "skill:" + id
			if pl.version != "" {
				auditTarget += "@" + pl.version
			}
			auditOp(session.AuditOpSkill, auditTarget, true, "apply")
		}
	}
	return finish()
}

func runSkillUnapply(cmd *cobra.Command, args []string) error {
	ctx, err := resolveSkillApplyContext(cmd, args)
	if err != nil {
		return err
	}
	out, errOut := cmd.OutOrStdout(), cmd.ErrOrStderr()
	if len(ctx.items) == 0 {
		fmt.Fprintln(out, "No skills to unapply")
		return nil
	}

	failures := 0
	changes := 0
	fmt.Fprintln(out, "Plan:")
	for _, tgt := range ctx.items {
		if tgt.skip != nil {
			fmt.Fprintf(out, "  [%s] %s -> %s\n", tgt.skip.Action, tgt.skip.ID, tgt.skip.Target)
			fmt.Fprintf(errOut, "warning: skipped %s (%s): %s\n", tgt.skip.ID, tgt.skip.Target, tgt.skip.Reason)
			continue
		}
		items := tgt.applier.UnapplyPlan(tgt.entry.ID)
		for _, it := range items {
			fmt.Fprintf(out, "  [%s] %s -> %s\n", it.Action, it.ID, it.Target)
			switch {
			case isWarningSkip(it.Action):
				fmt.Fprintf(errOut, "warning: skipped %s: %s\n", it.Target, it.Reason)
			case it.Action.Changes():
				changes++
			}
		}
	}

	finish := func() error {
		if failures > 0 {
			return fmt.Errorf("%d skill(s) failed", failures)
		}
		return nil
	}
	if skillApplyDryRun {
		fmt.Fprintln(out, "Dry run: nothing was written")
		return finish()
	}
	if changes == 0 {
		fmt.Fprintln(out, "Nothing to unapply")
		return finish()
	}
	if !skillApplyYes {
		if !stdinIsTerminal() {
			return fmt.Errorf("refusing to unapply %d change(s) without confirmation on a non-interactive stdin; pass --yes", changes)
		}
		if !confirmPrompt(fmt.Sprintf("Unapply %d change(s)? [y/N] ", changes)) {
			fmt.Fprintln(out, "Aborted")
			return nil
		}
	}

	for _, tgt := range ctx.items {
		id := tgt.entry.ID
		if tgt.skip != nil || tgt.applier == nil {
			continue
		}
		results := tgt.applier.Unapply(id)
		failed := false
		for _, r := range results {
			switch {
			case r.Err != nil:
				failed = true
				fmt.Fprintf(errOut, "error: %s: %v\n", r.Target, r.Err)
			case r.Action.Changes():
				fmt.Fprintf(out, "✓ %s %s -> %s\n", r.Action, r.ID, r.Target)
			}
		}
		if failed {
			failures++
			auditOp(session.AuditOpSkill, "skill:"+id, false, "unapply 失败")
		} else {
			auditOp(session.AuditOpSkill, "skill:"+id, true, "unapply")
		}
	}
	return finish()
}
