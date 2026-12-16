package performance

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/grafana/nanogit/perf/clients"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentLoopSmoke runs every scenario once against git's own HTTP backend,
// so the harness is exercised without Docker.
func TestAgentLoopSmoke(t *testing.T) {
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Skipf("git not available: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skipf("git http-backend not available: %v", err)
	}

	root := t.TempDir()
	seedSmokeRepository(t, root, "smoke.git")
	gitBackend := &cgi.Handler{
		Path: backend,
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// CGI needs a Content-Length, and nanogit streams its push chunked.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.TransferEncoding = nil
		gitBackend.ServeHTTP(w, r)
	}))
	defer server.Close()

	upstream, err := url.Parse(server.URL)
	require.NoError(t, err)
	proxy, err := NewCountingProxy(upstream, 0)
	require.NoError(t, err)
	defer func() { _ = proxy.Close() }()

	git, err := clients.NewGitCLIClient()
	require.NoError(t, err)
	defer func() { _ = git.Cleanup() }()

	loop := &agentLoop{
		bin:       filepath.Join(t.TempDir(), "agentloop"),
		git:       git,
		proxy:     proxy,
		collector: NewMetricsCollector(),
		runs:      1,
	}
	output, err := exec.Command("go", "build", "-o", loop.bin, "./cmd/agentloop").CombinedOutput()
	require.NoError(t, err, string(output))

	loop.runRepository(context.Background(), t, "smoke", "http://"+proxy.Addr()+"/smoke.git")

	results := loop.collector.GetResults()
	require.Len(t, results, 3+2+2+3+3+5, "full clone, two scoped clones, two edits and a compare")
	for _, r := range results {
		name := r.Operation + "/" + r.Client
		assert.True(t, r.Success, "%s: %s", name, r.Error)
		assert.Positive(t, r.Duration, name)
		assert.Positive(t, r.MemoryUsed, name)
		assert.Positive(t, r.ExtraMetrics["wire"].(WireStats).Requests, name)

		if fidelity, ok := r.ExtraMetrics["fidelity"].(Fidelity); ok {
			// File modes are a known nanogit gap; everything else must match.
			fidelity.Mode = 0
			assert.Equal(t, Fidelity{}, fidelity, name)
		}
	}
	t.Log("\n" + renderAgentLoopReport(agentLoopEnv{Runs: loop.runs}, results))

	// Every nanogit compare path must agree on every kind of change.
	bare := filepath.Join(root, "smoke.git")
	work := filepath.Join(t.TempDir(), "shapes")
	runGit := func(dir string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=Performance Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Performance Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %s: %s", strings.Join(args, " "), output)
		return strings.TrimSpace(string(output))
	}
	runGit("", "clone", "--quiet", bare, work)
	require.NoError(t, appendLine(filepath.Join(work, "api", "file0.txt")))
	require.NoError(t, os.Remove(filepath.Join(work, "docs", "file1.txt")))
	require.NoError(t, os.RemoveAll(filepath.Join(work, "web", "static")))
	require.NoError(t, os.Rename(filepath.Join(work, "docs", "file3.txt"), filepath.Join(work, "docs", "renamed.txt")))
	require.NoError(t, os.MkdirAll(filepath.Join(work, "new", "deep", "dir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(work, "new", "deep", "dir", "file.txt"), []byte("new\n"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(work, "api", "v1", "file2.txt")))
	require.NoError(t, os.MkdirAll(filepath.Join(work, "api", "v1", "file2.txt"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(work, "api", "v1", "file2.txt", "inner.txt"), []byte("was a file\n"), 0o644))
	runGit(work, "add", "-A")
	runGit(work, "commit", "--quiet", "-m", "Shapes")
	runGit(work, "push", "--quiet", "origin", "HEAD:refs/heads/shapes")
	base, head := runGit(work, "rev-parse", "HEAD^"), runGit(work, "rev-parse", "HEAD")

	remote := "http://" + proxy.Addr() + "/smoke.git"
	listing, err := loop.nanogit(context.Background(), "compare", "-url", remote, "-base", base, "-head", head)
	require.NoError(t, err)
	walked, err := loop.nanogit(context.Background(), "compare", "-url", remote, "-base", base, "-head", head, "-changed-trees-only")
	require.NoError(t, err)
	manifestPath := filepath.Join(t.TempDir(), "manifest.json")
	_, err = loop.nanogit(context.Background(), "tree", "-url", remote, "-base", base, "-manifest", manifestPath)
	require.NoError(t, err)
	onKnownBase, err := loop.nanogit(context.Background(), "compare", "-url", remote, "-base", base, "-head", head, "-manifest", manifestPath)
	require.NoError(t, err)
	require.NotEmpty(t, listing.Changes)
	require.Equal(t, listing.Changes, walked.Changes)
	require.Equal(t, listing.Changes, onKnownBase.Changes)

	var files []string
	for _, change := range walked.Changes {
		if !strings.HasSuffix(change, "/") {
			files = append(files, change)
		}
	}
	// CompareCommits does not report a file replaced by a directory as deleted; git does.
	want := slices.DeleteFunc(strings.Split(runGit(work, "diff", "--name-status", "--no-renames", base, head), "\n"),
		func(line string) bool { return line == "D\tapi/v1/file2.txt" })
	require.ElementsMatch(t, want, files)
}

// seedSmokeRepository creates a bare repository with nested directories, an
// executable and a symlink, served for anonymous fetch, partial clone and push.
func seedSmokeRepository(t *testing.T, root, name string) {
	t.Helper()

	git := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
			"GIT_AUTHOR_NAME=Performance Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Performance Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %s: %s", strings.Join(args, " "), output)
	}

	work := t.TempDir()
	git(work, "init", "--quiet", "--initial-branch=main")
	for _, dir := range []string{"api", "api/v1", "docs", "web/src", "web/static"} {
		require.NoError(t, os.MkdirAll(filepath.Join(work, dir), 0o755))
		for i := range 8 {
			content := fmt.Sprintf("%s file %d\n%s", dir, i, strings.Repeat("content line\n", 50))
			require.NoError(t, os.WriteFile(filepath.Join(work, dir, fmt.Sprintf("file%d.txt", i)), []byte(content), 0o644))
		}
	}
	require.NoError(t, os.WriteFile(filepath.Join(work, "docs", "build.sh"), []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.Symlink("file0.txt", filepath.Join(work, "docs", "latest.txt")))
	git(work, "add", "-A")
	git(work, "commit", "--quiet", "-m", "Seed")

	bare := filepath.Join(root, name)
	git(root, "clone", "--quiet", "--bare", work, bare)
	git(bare, "config", "http.receivepack", "true")
	git(bare, "config", "uploadpack.allowFilter", "true")
	git(bare, "config", "uploadpack.allowAnySHA1InWant", "true")
}
