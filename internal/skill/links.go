package skill

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
)

// BrokenLink 表示 skill 包内一条失效的相对 Markdown 链接。
type BrokenLink struct {
	Doc    string
	Line   int
	Target string
}

var (
	mdLinkRe        = regexp.MustCompile(`\]\(([^)\s#?]+)(?:[?#][^)]*)?\)`)
	mdFenceRe       = regexp.MustCompile("^\\s*(```|~~~)")
	mdInlineCodeRe  = regexp.MustCompile("`[^`\\n]*`")
	mdExternalURLRe = regexp.MustCompile(`(?i)^(?:[a-z][a-z0-9+.-]*:|/|~)`)
	mdPlaceholderRe = regexp.MustCompile(`[<>{}*$]|\.\.\.`)
)

var mdSkipDirParts = map[string]bool{
	"patches":      true,
	"evolutions":   true,
	"evals":        true,
	"tests":        true,
	"experience":   true,
	"examples":     true,
	"node_modules": true,
}

// CheckArchiveRelativeLinks 扫描已打包的 skill 归档（tar.gz 或裸 tar）中的运行时 Markdown 文档
// （SKILL.md 与 references/**/*.md，跳过测试/审计/示例目录），返回所有指向包内缺失目标的相对链接。
// 指向包外兄弟 skill（解析后以 ../ 开头）的跨 skill 链接不做误报，由安装态检查负责。
func CheckArchiveRelativeLinks(archive []byte) ([]BrokenLink, error) {
	tarBytes, _, err := decodeArchive(archive)
	if err != nil {
		return nil, err
	}
	files := make(map[string][]byte)
	dirs := map[string]bool{".": true}

	tr := tar.NewReader(bytes.NewReader(tarBytes))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read skill archive for link check: %w", err)
		}
		clean := strings.TrimSuffix(path.Clean(strings.TrimPrefix(hdr.Name, "./")), "/")
		if clean == "" || clean == "." {
			continue
		}
		if hdr.Typeflag == tar.TypeDir {
			recordParentDirs(dirs, clean)
			dirs[clean] = true
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		recordParentDirs(dirs, path.Dir(clean))
		if isRuntimeMarkdownDoc(clean) {
			data, rerr := io.ReadAll(io.LimitReader(tr, MaxUncompressedArchiveBytes+1))
			if rerr != nil {
				return nil, fmt.Errorf("read %q from archive: %w", clean, rerr)
			}
			files[clean] = data
		} else {
			files[clean] = nil
		}
	}
	return checkRelativeLinks(files, dirs), nil
}

// CheckFilesRelativeLinks 扫描内存文件映射（external 模式或预检用）中的运行时 Markdown 相对链接。
func CheckFilesRelativeLinks(files map[string][]byte) []BrokenLink {
	norm := make(map[string][]byte, len(files))
	dirs := map[string]bool{".": true}
	for k, v := range files {
		clean := strings.TrimSuffix(path.Clean(strings.TrimPrefix(k, "./")), "/")
		if clean == "" || clean == "." {
			continue
		}
		norm[clean] = v
		recordParentDirs(dirs, path.Dir(clean))
	}
	return checkRelativeLinks(norm, dirs)
}

func recordParentDirs(dirs map[string]bool, dir string) {
	for cur := dir; cur != "" && cur != "." && cur != "/"; cur = path.Dir(cur) {
		dirs[cur] = true
	}
}

func isRuntimeMarkdownDoc(rel string) bool {
	if rel == SkillFileName {
		return true
	}
	if !strings.HasPrefix(rel, "references/") || !strings.HasSuffix(rel, ".md") {
		return false
	}
	for _, part := range strings.Split(rel, "/") {
		if mdSkipDirParts[part] {
			return false
		}
	}
	return true
}

func checkRelativeLinks(files map[string][]byte, dirs map[string]bool) []BrokenLink {
	docs := make([]string, 0)
	for rel, data := range files {
		if data != nil && isRuntimeMarkdownDoc(rel) {
			docs = append(docs, rel)
		}
	}
	sort.Strings(docs)

	var broken []BrokenLink
	for _, doc := range docs {
		docDir := path.Dir(doc)
		fenced := false
		lines := strings.Split(string(files[doc]), "\n")
		for idx, line := range lines {
			if mdFenceRe.MatchString(line) {
				fenced = !fenced
				continue
			}
			if fenced {
				continue
			}
			stripped := mdInlineCodeRe.ReplaceAllString(line, "")
			matches := mdLinkRe.FindAllStringSubmatch(stripped, -1)
			for _, m := range matches {
				target := m[1]
				if mdExternalURLRe.MatchString(target) || mdPlaceholderRe.MatchString(target) {
					continue
				}
				decoded := target
				if u, err := url.PathUnescape(target); err == nil {
					decoded = u
				}
				resolved := path.Clean(path.Join(docDir, decoded))
				// 跳出 skill 根的跨 skill 引用（如 ../other-skill/...）依赖安装目录，单包打包期不误报。
				if resolved == ".." || strings.HasPrefix(resolved, "../") {
					continue
				}
				if _, ok := files[resolved]; ok {
					continue
				}
				if dirs[resolved] {
					continue
				}
				broken = append(broken, BrokenLink{
					Doc:    doc,
					Line:   idx + 1,
					Target: target,
				})
			}
		}
	}
	return broken
}

// FormatBrokenLinks 生成适合报错或告警的多行摘要。
func FormatBrokenLinks(id string, broken []BrokenLink) string {
	var b strings.Builder
	fmt.Fprintf(&b, "skill %q has %d broken relative link(s):", id, len(broken))
	for _, item := range broken {
		fmt.Fprintf(&b, "\n  - %s:%d -> %s", item.Doc, item.Line, item.Target)
	}
	return b.String()
}
