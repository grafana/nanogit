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
	require.Len(t, results, 3+2+2+4+4, "full clone, two scoped clones and two edits")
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

	// Every client edits the same paths the same way, so branches that change
	// the same number of files must end up with the same tree.
	bare := filepath.Join(root, "smoke.git")
	gitOutput := func(args ...string) string {
		output, err := exec.Command("git", append([]string{"-C", bare}, args...)...).CombinedOutput()
		require.NoError(t, err, "git %s: %s", strings.Join(args, " "), output)
		return strings.TrimSpace(string(output))
	}
	gitOutput("fsck", "--strict")
	treesByEditCount := map[int]map[string][]string{}
	for _, branch := range strings.Fields(gitOutput("for-each-ref", "--format=%(refname)", "refs/heads/agentloop/")) {
		changed := len(strings.Fields(gitOutput("diff", "--name-only", "refs/heads/main", branch)))
		if treesByEditCount[changed] == nil {
			treesByEditCount[changed] = map[string][]string{}
		}
		// Paths and content only: UpdateBlob resetting the mode is a known nanogit gap.
		tree := gitOutput("ls-tree", "-r", "--format=%(objectname) %(path)", branch)
		treesByEditCount[changed][tree] = append(treesByEditCount[changed][tree], branch)
	}
	require.Len(t, treesByEditCount, 2, "one group of branches per edit scenario")
	for changed, trees := range treesByEditCount {
		assert.Len(t, trees, 1, "branches that edit %d files disagree", changed)
	}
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
