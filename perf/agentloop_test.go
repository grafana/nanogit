package performance

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func regularFiles(paths ...string) []worktreeFile {
	files := make([]worktreeFile, len(paths))
	for i, p := range paths {
		files[i] = worktreeFile{Path: p, Mode: 0o644, Size: 10}
	}
	return files
}

func TestPickScope(t *testing.T) {
	files := regularFiles(
		"README.md",
		"a/1", "a/2", "a/3", "a/deep/4", "a/deep/5", "a/deep/6",
		"b/1", "b/2",
		"c/only/1",
		"d [x]/1", "d [x]/2", "d [x]/3",
	)

	tests := []struct {
		name      string
		target    int
		wantDirs  []string
		wantCount int
	}{
		{name: "whole directory fits", target: 6, wantDirs: []string{"a"}, wantCount: 6},
		{name: "child picked when the parent is too large", target: 3, wantDirs: []string{"a/deep"}, wantCount: 3},
		{name: "fills the remainder without overlapping", target: 9, wantDirs: []string{"a", "b", "c"}, wantCount: 9},
		{name: "target below the smallest directory still returns one", target: 0, wantDirs: []string{"c/only"}, wantCount: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dirs, count := pickScope(files, tt.target)
			assert.Equal(t, tt.wantDirs, dirs)
			assert.Equal(t, tt.wantCount, count)
		})
	}
}

func TestPickEditPaths(t *testing.T) {
	files := regularFiles("a", "b", "c", "d", "e", "f")
	files = append(files,
		worktreeFile{Path: "link", Mode: os.ModeSymlink | 0o777, Size: 1},
		worktreeFile{Path: "huge", Mode: 0o644, Size: 2 << 20},
		worktreeFile{Path: "has space", Mode: 0o644, Size: 1},
	)

	assert.Equal(t, []string{"a", "c", "e"}, pickEditPaths(files, 3))
	assert.Equal(t, []string{"a", "b", "c", "d", "e", "f"}, pickEditPaths(files, 10))
}

func TestCompareWorktrees(t *testing.T) {
	write := func(t *testing.T, dir, name, content string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(content), mode))
	}
	everything := func(string) bool { return true }

	want := t.TempDir()
	write(t, want, "src/main.go", "package main", 0o644)
	write(t, want, "bin/run.sh", "#!/bin/sh", 0o755)
	write(t, want, "docs/guide.md", "guide", 0o644)
	write(t, want, ".git/HEAD", "ref: refs/heads/main", 0o644)
	require.NoError(t, os.Symlink("src/main.go", filepath.Join(want, "link")))

	tests := []struct {
		name    string
		build   func(t *testing.T, got string)
		inScope func(string) bool
		want    Fidelity
	}{
		{
			name: "identical checkout passes",
			build: func(t *testing.T, got string) {
				write(t, got, "src/main.go", "package main", 0o644)
				write(t, got, "bin/run.sh", "#!/bin/sh", 0o755)
				write(t, got, "docs/guide.md", "guide", 0o644)
				require.NoError(t, os.Symlink("src/main.go", filepath.Join(got, "link")))
			},
			inScope: everything,
			want:    Fidelity{},
		},
		{
			name: "lost executable bit and symlink written as a file are mode differences only",
			build: func(t *testing.T, got string) {
				write(t, got, "src/main.go", "package main", 0o644)
				write(t, got, "bin/run.sh", "#!/bin/sh", 0o644)
				write(t, got, "docs/guide.md", "guide", 0o644)
				write(t, got, "link", "src/main.go", 0o644)
			},
			inScope: everything,
			want:    Fidelity{Mode: 2},
		},
		{
			name: "missing, extra and changed files are counted",
			build: func(t *testing.T, got string) {
				write(t, got, "src/main.go", "package other", 0o644)
				write(t, got, "bin/run.sh", "#!/bin/sh", 0o755)
				write(t, got, "stray.txt", "stray", 0o644)
				require.NoError(t, os.Symlink("src/main.go", filepath.Join(got, "link")))
			},
			inScope: everything,
			want:    Fidelity{Missing: 1, Extra: 1, Content: 1},
		},
		{
			name: "files outside the scope are not expected",
			build: func(t *testing.T, got string) {
				write(t, got, "docs/guide.md", "guide", 0o644)
			},
			inScope: func(p string) bool { return inDir(p, "docs") },
			want:    Fidelity{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := t.TempDir()
			tt.build(t, got)

			fidelity, err := compareWorktrees(want, got, tt.inScope)
			require.NoError(t, err)
			assert.Equal(t, tt.want, fidelity)
			assert.Equal(t, tt.want == Fidelity{}, fidelity.OK())
		})
	}
}

func TestRenderAgentLoopReport(t *testing.T) {
	run := func(client string, wall time.Duration, requests int64, ok bool) BenchmarkResult {
		result := BenchmarkResult{
			Client: client, Operation: "FullClone", RepoSize: "small", FileCount: 100,
			Duration: wall, MemoryUsed: 20 << 20, Success: ok,
			ExtraMetrics: map[string]interface{}{
				"wire":     WireStats{Requests: requests, Connections: 1, BytesUp: 2048, BytesDown: 3 << 20},
				"fidelity": Fidelity{Mode: 2},
			},
		}
		if !ok {
			result.Error = "clone: object too large"
		}
		return result
	}

	report := renderAgentLoopReport(agentLoopEnv{RTT: 50 * time.Millisecond, Runs: 3}, []BenchmarkResult{
		run("nanogit", 300*time.Millisecond, 4, true),
		run("nanogit", 100*time.Millisecond, 4, true),
		run("nanogit", 200*time.Millisecond, 6, true),
		run("git-shallow", time.Second, 2, false),
	})

	assert.Contains(t, report, "| FullClone | small | 100 | nanogit | 3/3 | 200.0ms | 300.0ms | 4 | 0 | 1 | 2.0 KB | 3.0 MB | 20.0 MB | fail: 2 mode |")
	assert.Contains(t, report, "| FullClone | small | 100 | git-shallow | 0/1 |")
	assert.Contains(t, report, "- FullClone / small / git-shallow: clone: object too large")
}
