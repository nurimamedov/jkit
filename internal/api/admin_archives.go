package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/ysmaoui/jkit/internal/jenkins"
)

const (
	adminArchiveListLimit        = 1000
	adminArchiveBatchLimit       = 100
	adminArchiveBatchBytes int64 = 512 << 20
)

func (c *Client) adminArchives(ctx context.Context, action string, p AdminRequest) (*AdminPlan, error) {
	allowed := []string{"job", "build", "glob"}
	limit := adminArchiveListLimit
	switch action {
	case "list":
	case "download":
		allowed = append(allowed, "out")
		limit = adminArchiveBatchLimit
	default:
		return nil, controlError("unknown archives administration action")
	}
	if err := p.Only(allowed...); err != nil {
		return nil, err
	}
	job := p["job"]
	product, _, _ := strings.Cut(job, "/")
	if ValidateConfigJob(job) != nil || (product != "ALPHA" && product != "BETA" && product != "GAMMA") || !strings.Contains(job, "/") {
		return nil, controlError("expected a canonical ALPHA, BETA or GAMMA job")
	}
	build, err := strconv.Atoi(p["build"])
	if err != nil || build <= 0 || strconv.Itoa(build) != p["build"] {
		return nil, controlError("an explicit positive build number is required")
	}
	glob := p["glob"]
	if glob != "" {
		if _, err := path.Match(glob, ""); err != nil || len(glob) > 1024 || strings.ContainsAny(glob, "\\%") || strings.ContainsFunc(glob, unicode.IsControl) {
			return nil, controlError("invalid artifact glob")
		}
	}
	var inventory struct {
		Number    int                 `json:"number"`
		URL       string              `json:"url"`
		Artifacts *[]jenkins.Artifact `json:"artifacts"`
	}
	buildPath := fmt.Sprintf("%s/%d", NormalizeJobPath(job), build)
	err = c.adminGet(ctx, buildPath+"/api/json", url.Values{"tree": {"number,url,artifacts[relativePath]"}}, &inventory)
	if err != nil {
		return nil, err
	}
	if inventory.Number != build || inventory.URL != c.host+buildPath+"/" || inventory.Artifacts == nil {
		return nil, controlError("artifact inventory or exact build identity unavailable")
	}
	counts := map[string]int{}
	omittedUnsafe := 0
	unmatched := 0
	for _, artifact := range *inventory.Artifacts {
		name := artifact.RelativePath
		if !validArchiveName(name) {
			omittedUnsafe++
			continue
		}
		if glob != "" {
			matched, _ := path.Match(glob, name)
			if !matched {
				unmatched++
				continue
			}
		}
		counts[name]++
	}
	names := make([]string, 0, len(counts))
	duplicates := 0
	for name, count := range counts {
		if count != 1 {
			duplicates += count
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	omittedLimit := max(0, len(names)-limit)
	if omittedLimit > 0 {
		names = names[:limit]
	}
	result := AdminResult{"job": job, "build": build, "inventory_count": len(*inventory.Artifacts), "selected_count": len(names), "unmatched_count": unmatched, "unsafe_omitted": omittedUnsafe, "duplicate_omitted": duplicates, "limit_omitted": omittedLimit}
	if action == "list" {
		result["paths"] = names
		return &AdminPlan{Data: result}, nil
	}
	if p["out"] == "" {
		return nil, controlError("download requires a private new output directory")
	}
	if len(names) == 0 {
		result["files"] = []AdminResult{}
		result["downloaded_count"] = 0
		result["complete"] = omittedUnsafe+duplicates+omittedLimit == 0
		return &AdminPlan{Data: result}, nil
	}
	root, out, err := newArchiveDirectory(p["out"])
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	rows := make([]AdminResult, 0, len(names))
	remaining := adminArchiveBatchBytes
	downloaded := 0
	for _, name := range names {
		row := AdminResult{"path": name}
		if remaining <= 0 {
			row["status"] = "aggregate_limit"
		} else {
			n, status, hash := c.writeArchiveFile(ctx, root, job, build, name, remaining)
			remaining -= n
			row["status"] = status
			if status == "downloaded" {
				row["bytes"] = n
				row["sha256"] = hash
				downloaded++
			}
		}
		rows = append(rows, row)
	}
	result["out"] = out
	result["files"] = rows
	result["downloaded_count"] = downloaded
	result["complete"] = downloaded == len(names) && omittedUnsafe+duplicates+omittedLimit == 0
	return &AdminPlan{Data: result}, nil
}

func validArchiveName(name string) bool {
	return len(name) <= 1024 && fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, "\\:") && !strings.ContainsFunc(name, unicode.IsControl)
}

// Open a directory only when its non-symlink entry matches the opened handle.
func openArchiveChild(parent *os.Root, name string) (*os.Root, error) {
	info, err := parent.Lstat(name)
	if err != nil || !info.IsDir() {
		return nil, controlError("archive directory is unavailable or unsafe")
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, controlError("archive directory could not be opened")
	}
	actual, err := child.Stat(".")
	if err != nil || !os.SameFile(info, actual) {
		_ = child.Close()
		return nil, controlError("archive directory identity changed")
	}
	return child, nil
}

func newArchiveDirectory(out string) (*os.Root, string, error) {
	if len(out) > 4096 || strings.ContainsFunc(out, unicode.IsControl) {
		return nil, "", controlError("invalid output directory")
	}
	absolute, err := filepath.Abs(out)
	if err != nil {
		return nil, "", controlError("invalid output directory")
	}
	parent, name := filepath.Dir(absolute), filepath.Base(absolute)
	if parent == absolute || name == "." {
		return nil, "", controlError("output must name a new directory")
	}
	volume := filepath.VolumeName(parent) + string(filepath.Separator)
	root, err := os.OpenRoot(volume)
	if err != nil {
		return nil, "", controlError("output parent is unavailable")
	}
	rel := strings.TrimPrefix(parent, volume)
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		next, err := openArchiveChild(root, part)
		_ = root.Close()
		if err != nil {
			return nil, "", err
		}
		root = next
	}
	defer func() { _ = root.Close() }()
	if err := root.Mkdir(name, 0700); err != nil {
		return nil, "", controlError("output directory must be new and writable")
	}
	child, err := openArchiveChild(root, name)
	if err != nil {
		return nil, "", err
	}
	return child, absolute, nil
}

func archiveFileParent(root *os.Root, name string) (*os.Root, string, error) {
	parts := strings.Split(name, "/")
	parent, err := root.OpenRoot(".")
	if err != nil {
		return nil, "", err
	}
	for _, part := range parts[:len(parts)-1] {
		err = parent.Mkdir(part, 0700)
		if err != nil && !os.IsExist(err) {
			_ = parent.Close()
			return nil, "", err
		}
		next, err := openArchiveChild(parent, part)
		_ = parent.Close()
		if err != nil {
			return nil, "", err
		}
		parent = next
	}
	return parent, parts[len(parts)-1], nil
}

func (c *Client) writeArchiveFile(ctx context.Context, root *os.Root, job string, build int, name string, budget int64) (int64, string, string) {
	parent, base, err := archiveFileParent(root, name)
	if err != nil {
		return 0, "unsafe_or_unavailable_local_path", ""
	}
	defer func() { _ = parent.Close() }()
	file, err := parent.OpenFile(base, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, "local_file_exists_or_unavailable", ""
	}
	cleanup := func(status string) string {
		_ = file.Close()
		if err := parent.Remove(base); err != nil {
			return "incomplete_file_cleanup_failed"
		}
		return status
	}
	body, err := c.OpenArtifactFile(ctx, job, build, name)
	if err != nil {
		return 0, cleanup("download_unavailable"), ""
	}
	hash := sha256.New()
	n, readErr := io.Copy(io.MultiWriter(file, hash), io.LimitReader(body, budget+1))
	closeBodyErr := body.Close()
	closeFileErr := file.Close()
	if n > budget {
		return n, cleanup("aggregate_limit"), ""
	}
	if readErr != nil || closeBodyErr != nil || closeFileErr != nil {
		return n, cleanup("download_incomplete"), ""
	}
	return n, "downloaded", fmt.Sprintf("%x", hash.Sum(nil))
}
