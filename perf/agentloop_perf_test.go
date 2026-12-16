package performance

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/grafana/nanogit/perf/clients"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// Without batching nanogit sends one request per file, so larger
	// repositories would take hours at realistic latency for a known answer.
	maxFilesForCloneDefaults = 3000

	agentLoopRunTimeout = 20 * time.Minute
)

// agentVariant is one client's way of doing a scenario.
type agentVariant struct {
	client  string
	prepare func(ctx context.Context, dir string) error             // untimed
	run     func(ctx context.Context, dir string) (agentRun, error) // timed
	verify  func(dir string) (Fidelity, error)                      // untimed
}

type agentRun struct {
	clients.ProcStats
	PhasesMS map[string]int64
}

type agentLoop struct {
	bin       string
	git       *clients.GitCLIClient
	proxy     *CountingProxy
	collector *MetricsCollector
	runs      int
	// only limits the run to scenarios with one of these name prefixes.
	only []string
}

func (a *agentLoop) wants(operation string) bool {
	return len(a.only) == 0 || slices.ContainsFunc(a.only, func(prefix string) bool { return strings.HasPrefix(operation, prefix) })
}

// TestAgentLoopPerformance compares nanogit with the git CLI on the steps of a
// coding agent's loop. Set PERF_TEST_LATENCY_MS and PERF_TEST_RATE_MBIT to
// shape the network, and PERF_AGENTLOOP_RUNS to change the sample size.
func TestAgentLoopPerformance(t *testing.T) {
	if os.Getenv("RUN_PERFORMANCE_TESTS") != "true" {
		t.Skip("Performance tests disabled. Set RUN_PERFORMANCE_TESTS=true to run.")
	}

	ctx := context.Background()
	suite := getGlobalSuite()
	require.NotNil(t, suite, "Global suite not initialized - TestMain should have set this up")

	rateMbit := envInt("PERF_TEST_RATE_MBIT", 0)
	upstream := &url.URL{Scheme: "http", Host: suite.gitServer.Host + ":" + suite.gitServer.Port}
	proxy, err := NewCountingProxy(upstream, int64(rateMbit)*1_000_000/8)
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
		runs:      envInt("PERF_AGENTLOOP_RUNS", 5),
	}
	if only := os.Getenv("PERF_AGENTLOOP_SCENARIOS"); only != "" {
		loop.only = strings.Split(only, ",")
	}
	build := exec.Command("go", "build", "-o", loop.bin, "./cmd/agentloop")
	output, err := build.CombinedOutput()
	require.NoError(t, err, string(output))

	for _, repo := range suite.repositories {
		t.Run(repo.Name, func(t *testing.T) {
			remote, err := url.Parse(repo.AuthURL())
			require.NoError(t, err)
			remote.Host = proxy.Addr()
			loop.runRepository(ctx, t, strings.TrimSuffix(repo.Name, "-repo"), remote.String())
		})
	}

	serverGit, err := suite.gitServer.GitVersion(ctx)
	require.NoError(t, err)
	report := renderAgentLoopReport(agentLoopEnv{
		Nanogit:    commandOutput("git", "describe", "--tags", "--match", "v*", "--always", "--dirty"),
		ClientGit:  commandOutput("git", "--version"),
		ServerGit:  serverGit,
		Server:     giteaImage,
		RTT:        time.Duration(envInt("PERF_TEST_LATENCY_MS", 0)) * time.Millisecond,
		RateMbit:   rateMbit,
		Runs:       loop.runs,
		OS:         runtime.GOOS + "/" + runtime.GOARCH,
		ReportTime: time.Now(),
	}, loop.collector.GetResults())
	t.Log("\n" + report)

	require.NoError(t, loop.collector.SaveReport("./reports"))
	reportPath := fmt.Sprintf("./reports/agentloop_%s.md", time.Now().Format("20060102_150405"))
	require.NoError(t, os.WriteFile(reportPath, []byte(report), 0o644))
	t.Logf("Agent loop report saved to %s", reportPath)
}

// runRepository runs every scenario against remote, which must go through a.proxy.
func (a *agentLoop) runRepository(ctx context.Context, t *testing.T, size, remote string) {
	// The reference checkout provides the file list and the fidelity baseline.
	reference := t.TempDir()
	_, err := a.git.CloneShallow(ctx, remote, reference)
	require.NoError(t, err)
	files, err := listWorktree(reference)
	require.NoError(t, err)

	nanogitClone := func(include []string, extra ...string) func(context.Context, string) (agentRun, error) {
		return func(ctx context.Context, dir string) (agentRun, error) {
			args := append([]string{"clone", "-url", remote, "-dir", dir}, extra...)
			for _, pattern := range include {
				args = append(args, "-include", pattern)
			}
			return a.nanogit(ctx, args...)
		}
	}
	gitRun := func(stats clients.ProcStats, err error) (agentRun, error) {
		return agentRun{ProcStats: stats}, err
	}
	matchesReference := func(inScope func(string) bool) func(string) (Fidelity, error) {
		return func(dir string) (Fidelity, error) { return compareWorktrees(reference, dir, inScope) }
	}
	everything := func(string) bool { return true }

	full := []agentVariant{
		{client: "nanogit-50x10", run: nanogitClone(nil, "-batch-size", "50", "-concurrency", "10"), verify: matchesReference(everything)},
		{client: "nanogit-stream-x8", run: nanogitClone(nil, "-stream-blobs", "-concurrency", "8"), verify: matchesReference(everything)},
		{client: "nanogit-single-fetch", run: nanogitClone(nil, "-single-fetch", "-concurrency", "8"), verify: matchesReference(everything)},
		{client: "git-shallow", run: func(ctx context.Context, dir string) (agentRun, error) {
			return gitRun(a.git.CloneShallow(ctx, remote, dir))
		}},
		{client: "git-shallow-parallel", run: func(ctx context.Context, dir string) (agentRun, error) {
			return gitRun(a.git.CloneShallowParallel(ctx, remote, dir))
		}},
	}
	// The floors download the same pack and write nothing: what the server and the network cost alone.
	if os.Getenv("PERF_AGENTLOOP_FLOOR") == "true" {
		for client, command := range map[string]string{"floor-download": "drain", "floor-download-and-parse": "parse"} {
			full = append(full, agentVariant{client: client, run: func(ctx context.Context, _ string) (agentRun, error) {
				return a.nanogit(ctx, command, "-url", remote)
			}})
		}
	}
	if len(files) <= maxFilesForCloneDefaults {
		full = append([]agentVariant{{client: "nanogit-defaults", run: nanogitClone(nil), verify: matchesReference(everything)}}, full...)
	}
	a.measure(ctx, t, "FullClone", size, len(files), full)

	for _, percent := range []int{1, 10} {
		dirs, count := pickScope(files, len(files)*percent/100)
		var include, sparse []string
		for _, dir := range dirs {
			include = append(include, dir+"/**")
			sparse = append(sparse, "/"+dir+"/")
		}
		inScope := func(p string) bool {
			return slices.ContainsFunc(dirs, func(dir string) bool { return inDir(p, dir) })
		}

		operation := fmt.Sprintf("ScopedClone%dpct", percent)
		a.measure(ctx, t, operation, size, count, []agentVariant{
			{client: "nanogit-50x10", run: nanogitClone(include, "-batch-size", "50", "-concurrency", "10"), verify: matchesReference(inScope)},
			{client: "git-sparse", verify: matchesReference(inScope), run: func(ctx context.Context, dir string) (agentRun, error) {
				return gitRun(a.git.CloneSparse(ctx, remote, dir, sparse))
			}},
		})

		// git silently ignores --filter when the server does not support it.
		if a.wants(operation) && a.wants("FullClone") {
			assert.Less(t, a.medianReceived(operation, size, "git-sparse"), a.medianReceived("FullClone", size, "git-shallow"),
				"the sparse clone received as much as the full one: the server may not honour --filter")
		}
	}

	for _, k := range []int{1, 10} {
		paths := pickEditPaths(files, k)
		sparse := make([]string, len(paths))
		for i, p := range paths {
			sparse[i] = "/" + p
		}
		branch := func(client string) string {
			return fmt.Sprintf("agentloop/%s-%d", client, time.Now().UnixNano())
		}
		editAndPush := func(ctx context.Context, dir, client string, stats clients.ProcStats) (agentRun, error) {
			for _, p := range paths {
				if err := appendLine(filepath.Join(dir, filepath.FromSlash(p))); err != nil {
					return agentRun{ProcStats: stats}, err
				}
			}
			push, err := a.git.CommitAndPush(ctx, dir, branch(client), "Agent loop edit")
			stats.Add(push)
			return agentRun{ProcStats: stats}, err
		}

		a.measure(ctx, t, fmt.Sprintf("EditNoCheckout%d", k), size, len(paths), []agentVariant{
			{client: "nanogit", run: func(ctx context.Context, _ string) (agentRun, error) {
				args := []string{"edit", "-url", remote, "-branch", branch("nanogit")}
				for _, p := range paths {
					args = append(args, "-path", p)
				}
				return a.nanogit(ctx, args...)
			}},
			{client: "git-sparse", run: func(ctx context.Context, dir string) (agentRun, error) {
				stats, err := a.git.CloneSparse(ctx, remote, dir, sparse)
				if err != nil {
					return agentRun{ProcStats: stats}, err
				}
				return editAndPush(ctx, dir, "git-sparse", stats)
			}},
			{
				client: "git-persistent",
				prepare: func(ctx context.Context, dir string) error {
					_, err := a.git.CloneShallow(ctx, remote, dir)
					return err
				},
				run: func(ctx context.Context, dir string) (agentRun, error) {
					return editAndPush(ctx, dir, "git-persistent", clients.ProcStats{})
				},
			},
		})
	}
}

// measure runs every variant a.runs times, each in an empty directory, and records each run.
func (a *agentLoop) measure(ctx context.Context, t *testing.T, operation, repoSize string, fileCount int, variants []agentVariant) {
	if !a.wants(operation) {
		return
	}
	for _, variant := range variants {
		for range a.runs {
			result := BenchmarkResult{
				Client:    variant.client,
				Operation: operation,
				Scenario:  repoSize + "_repo",
				RepoSize:  repoSize,
				FileCount: fileCount,
			}
			extra, err := a.runOnce(ctx, variant, &result)
			result.ExtraMetrics = extra
			result.Success = err == nil
			if err != nil {
				result.Error = err.Error()
				t.Logf("%s %s %s failed: %v", operation, repoSize, variant.client, err)
			}
			a.collector.RecordBenchmark(result)
		}
	}
}

func (a *agentLoop) runOnce(ctx context.Context, variant agentVariant, result *BenchmarkResult) (map[string]interface{}, error) {
	dir, err := os.MkdirTemp("", "agentloop-*")
	if err != nil {
		return nil, fmt.Errorf("create run directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	ctx, cancel := context.WithTimeout(ctx, agentLoopRunTimeout)
	defer cancel()

	if variant.prepare != nil {
		if err := variant.prepare(ctx, dir); err != nil {
			return nil, fmt.Errorf("prepare: %w", err)
		}
	}

	before := a.proxy.Snapshot()
	run, err := variant.run(ctx, dir)
	extra := map[string]interface{}{"wire": a.proxy.Snapshot().Sub(before)}
	result.Duration = run.Wall
	result.MemoryUsed = run.PeakRSS
	if run.PhasesMS != nil {
		extra["phases_ms"] = run.PhasesMS
	}
	if err != nil {
		return extra, err
	}

	if variant.verify != nil {
		fidelity, err := variant.verify(dir)
		if err != nil {
			return extra, fmt.Errorf("verify: %w", err)
		}
		extra["fidelity"] = fidelity
	}
	return extra, nil
}

// nanogit runs the agentloop command and reads the phase timings it prints.
func (a *agentLoop) nanogit(ctx context.Context, args ...string) (agentRun, error) {
	stdout, stats, err := clients.RunMeasured(exec.CommandContext(ctx, a.bin, args...))
	run := agentRun{ProcStats: stats}
	if err != nil {
		return run, err
	}
	var printed struct {
		PhasesMS map[string]int64 `json:"phases_ms"`
	}
	if err := json.Unmarshal(stdout, &printed); err != nil {
		return run, fmt.Errorf("parse agentloop output: %w", err)
	}
	run.PhasesMS = printed.PhasesMS
	return run, nil
}

func (a *agentLoop) medianReceived(operation, repoSize, client string) int64 {
	var received []int64
	for _, r := range a.collector.GetResults() {
		if r.Success && r.Operation == operation && r.RepoSize == repoSize && r.Client == client {
			received = append(received, r.ExtraMetrics["wire"].(WireStats).BytesDown)
		}
	}
	return median(received)
}

func appendLine(path string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	if _, err := f.WriteString("\nedited by the agent-loop benchmark\n"); err != nil {
		_ = f.Close()
		return fmt.Errorf("append to %s: %w", path, err)
	}
	return f.Close()
}

func envInt(name string, fallback int) int {
	if value, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return value
	}
	return fallback
}

func commandOutput(name string, args ...string) string {
	output, err := exec.Command(name, args...).Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(output))
}
