package performance

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

// worktreeFile is a regular file or symlink in a checkout.
type worktreeFile struct {
	Path string // slash-separated, relative to the checkout
	Mode fs.FileMode
	Size int64
}

// listWorktree returns the files and symlinks under dir, sorted by path, skipping .git.
func listWorktree(dir string) ([]worktreeFile, error) {
	var files []worktreeFile
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		files = append(files, worktreeFile{Path: filepath.ToSlash(rel), Mode: info.Mode(), Size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", dir, err)
	}
	return files, nil
}

// patternSafe reports whether p means the same thing as a literal path, a
// nanogit include pattern and a git sparse-checkout pattern.
func patternSafe(p string) bool {
	return !strings.ContainsAny(p, "*?[]\\! \t#")
}

// pickScope returns non-overlapping directories that together hold close to,
// and at most, target files. It always returns at least one directory.
func pickScope(files []worktreeFile, target int) (dirs []string, count int) {
	perDir := map[string]int{}
	for _, f := range files {
		for dir := path.Dir(f.Path); dir != "."; dir = path.Dir(dir) {
			perDir[dir]++
		}
	}

	candidates := make([]string, 0, len(perDir))
	for dir := range perDir {
		if patternSafe(dir) {
			candidates = append(candidates, dir)
		}
	}
	// Largest first, so a parent is always considered before its children.
	sort.Slice(candidates, func(i, j int) bool {
		if perDir[candidates[i]] != perDir[candidates[j]] {
			return perDir[candidates[i]] > perDir[candidates[j]]
		}
		return candidates[i] < candidates[j]
	})

	for _, dir := range candidates {
		if perDir[dir] > target-count || slices.ContainsFunc(dirs, func(picked string) bool { return inDir(dir, picked) }) {
			continue
		}
		dirs = append(dirs, dir)
		count += perDir[dir]
	}

	if len(dirs) == 0 && len(candidates) > 0 {
		smallest := candidates[len(candidates)-1]
		return []string{smallest}, perDir[smallest]
	}
	return dirs, count
}

func inDir(p, dir string) bool {
	return strings.HasPrefix(p, dir+"/")
}

// pickEditPaths returns up to k regular files spread evenly across the tree,
// the stand-ins for the files an agent already knows it wants to change.
func pickEditPaths(files []worktreeFile, k int) []string {
	var editable []string
	for _, f := range files {
		if f.Mode.IsRegular() && f.Size < 1<<20 && patternSafe(f.Path) {
			editable = append(editable, f.Path)
		}
	}
	if len(editable) <= k {
		return editable
	}
	paths := make([]string, k)
	for i := range paths {
		paths[i] = editable[i*len(editable)/k]
	}
	return paths
}

// Fidelity counts how a checkout differs from a reference checkout of the same commit.
type Fidelity struct {
	Missing int `json:"missing"`
	Extra   int `json:"extra"`
	Content int `json:"content"`
	Mode    int `json:"mode"` // executable bit, or symlink versus regular file
}

// OK reports whether the checkout matches the reference.
func (f Fidelity) OK() bool {
	return f == Fidelity{}
}

func (f Fidelity) String() string {
	if f.OK() {
		return "pass"
	}
	var parts []string
	for _, part := range []struct {
		count int
		label string
	}{{f.Missing, "missing"}, {f.Extra, "extra"}, {f.Content, "content"}, {f.Mode, "mode"}} {
		if part.count > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", part.count, part.label))
		}
	}
	return "fail: " + strings.Join(parts, ", ")
}

// compareWorktrees checks the files of got against those of want that are in scope.
func compareWorktrees(want, got string, inScope func(path string) bool) (Fidelity, error) {
	wantFiles, err := listWorktree(want)
	if err != nil {
		return Fidelity{}, err
	}
	gotFiles, err := listWorktree(got)
	if err != nil {
		return Fidelity{}, err
	}
	gotByPath := make(map[string]worktreeFile, len(gotFiles))
	for _, f := range gotFiles {
		gotByPath[f.Path] = f
	}

	var result Fidelity
	for _, w := range wantFiles {
		if !inScope(w.Path) {
			continue
		}
		g, ok := gotByPath[w.Path]
		if !ok {
			result.Missing++
			continue
		}
		delete(gotByPath, w.Path)

		if w.Mode.Type() != g.Mode.Type() || w.Mode&0o111 != g.Mode&0o111 {
			result.Mode++
		}
		wantContent, err := worktreeContent(want, w)
		if err != nil {
			return Fidelity{}, err
		}
		gotContent, err := worktreeContent(got, g)
		if err != nil {
			return Fidelity{}, err
		}
		if !bytes.Equal(wantContent, gotContent) {
			result.Content++
		}
	}
	result.Extra = len(gotByPath)
	return result, nil
}

// worktreeContent returns what git stores for the file: its bytes, or a symlink's target.
func worktreeContent(dir string, f worktreeFile) ([]byte, error) {
	p := filepath.Join(dir, filepath.FromSlash(f.Path))
	if f.Mode.Type() == fs.ModeSymlink {
		target, err := os.Readlink(p)
		return []byte(target), err
	}
	return os.ReadFile(p)
}

// agentLoopEnv describes the conditions a report was produced under.
type agentLoopEnv struct {
	Nanogit    string
	ClientGit  string
	ServerGit  string
	Server     string
	RTT        time.Duration
	RateMbit   int
	Runs       int
	OS         string
	ReportTime time.Time
}

// renderAgentLoopReport renders one row per scenario, repository and client,
// with medians over the successful runs.
func renderAgentLoopReport(env agentLoopEnv, results []BenchmarkResult) string {
	type key struct{ operation, repo, client string }
	var order []key
	groups := map[key][]BenchmarkResult{}
	for _, r := range results {
		k := key{r.Operation, r.RepoSize, r.Client}
		if _, seen := groups[k]; !seen {
			order = append(order, k)
		}
		groups[k] = append(groups[k], r)
	}

	rate := "unlimited"
	if env.RateMbit > 0 {
		rate = fmt.Sprintf("%d Mbit/s each way", env.RateMbit)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Agent loop benchmark\n\n")
	fmt.Fprintf(&b, "- Date: %s\n", env.ReportTime.Format(time.RFC3339))
	fmt.Fprintf(&b, "- nanogit: %s\n", env.Nanogit)
	fmt.Fprintf(&b, "- Client: %s on %s\n", env.ClientGit, env.OS)
	fmt.Fprintf(&b, "- Server: %s, %s\n", env.Server, env.ServerGit)
	fmt.Fprintf(&b, "- Network: %s added round trip, bandwidth %s\n", env.RTT, rate)
	fmt.Fprintf(&b, "- Runs per row: %d, each from a new process and an empty directory\n\n", env.Runs)
	b.WriteString("Values are medians over successful runs. Peak RSS is the largest single process, so it understates git, which forks helpers.\n\n")
	b.WriteString("| Scenario | Repo | Files | Client | OK | Wall p50 | Wall p90 | Requests | 401s | Conns | Sent | Received | Peak RSS | Fidelity |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|---|---|---|---|---|---|\n")

	var failures []string
	for _, k := range order {
		var (
			durations                              []time.Duration
			requests, unauth, conns, up, down, rss []int64
			fidelity                               = "–"
			succeeded                              int
		)
		for _, r := range groups[k] {
			if !r.Success {
				failures = append(failures, fmt.Sprintf("%s / %s / %s: %s", k.operation, k.repo, k.client, r.Error))
				continue
			}
			succeeded++
			durations = append(durations, r.Duration)
			rss = append(rss, r.MemoryUsed)
			wire, _ := r.ExtraMetrics["wire"].(WireStats)
			requests = append(requests, wire.Requests)
			unauth = append(unauth, wire.Unauthorized)
			conns = append(conns, wire.Connections)
			up = append(up, wire.BytesUp)
			down = append(down, wire.BytesDown)
			// A single failing run is reported over any passing ones.
			if f, ok := r.ExtraMetrics["fidelity"].(Fidelity); ok && (fidelity == "–" || !f.OK()) {
				fidelity = f.String()
			}
		}

		slices.Sort(durations)
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %d/%d | %s | %s | %d | %d | %d | %s | %s | %s | %s |\n",
			k.operation, k.repo, groups[k][0].FileCount, k.client, succeeded, len(groups[k]),
			formatDuration(calculateMedian(durations)), formatDuration(calculatePercentile(durations, 0.9)),
			median(requests), median(unauth), median(conns),
			formatBytes(median(up)), formatBytes(median(down)), formatBytes(median(rss)), fidelity)
	}

	if len(failures) > 0 {
		b.WriteString("\n## Failed runs\n\n")
		for _, failure := range slices.Compact(failures) {
			fmt.Fprintf(&b, "- %s\n", failure)
		}
	}
	return b.String()
}

func median(values []int64) int64 {
	slices.Sort(values)
	return calculateMedianMemory(values)
}
