package clients

import (
	"context"
	"os"
	"os/exec"
	"strings"
)

// Baselines for the agent-loop benchmark. They ignore user and system git
// configuration so results do not depend on the machine's credential helpers,
// hooks or maintenance settings.

var agentGitEnv = []string{
	"GIT_CONFIG_GLOBAL=/dev/null",
	"GIT_CONFIG_SYSTEM=/dev/null",
	"GIT_TERMINAL_PROMPT=0",
	"GIT_AUTHOR_NAME=Performance Test",
	"GIT_AUTHOR_EMAIL=test@example.com",
	"GIT_COMMITTER_NAME=Performance Test",
	"GIT_COMMITTER_EMAIL=test@example.com",
}

func (c *GitCLIClient) runAgentGit(ctx context.Context, dir string, stats *ProcStats, args ...string) error {
	_, err := c.agentGitOutput(ctx, dir, stats, args...)
	return err
}

func (c *GitCLIClient) agentGitOutput(ctx context.Context, dir string, stats *ProcStats, args ...string) ([]byte, error) {
	// Apple's git reads a built-in config that the environment cannot disable;
	// its keychain helper would store the test credentials and cost a process per command.
	base := []string{"-c", "credential.helper=", "-c", "gc.auto=0", "-c", "maintenance.auto=false"}
	cmd := exec.CommandContext(ctx, "git", append(base, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), agentGitEnv...)
	output, run, err := RunMeasured(cmd)
	stats.Add(run)
	return output, err
}

// CloneShallow is the naive baseline: a depth-1 clone of the default branch into dir.
func (c *GitCLIClient) CloneShallow(ctx context.Context, repoURL, dir string) (ProcStats, error) {
	var stats ProcStats
	err := c.runAgentGit(ctx, "", &stats, "clone", "--depth", "1", "--single-branch", "--no-tags", repoURL, dir)
	return stats, err
}

// CloneSparse is the expert baseline: a blobless depth-1 clone that checks out
// only the files matching patterns. Patterns use non-cone syntax ("/dir/",
// "/path/to/file") because cone mode also checks out every top-level file.
func (c *GitCLIClient) CloneSparse(ctx context.Context, repoURL, dir string, patterns []string) (ProcStats, error) {
	var stats ProcStats
	steps := [][]string{
		{"clone", "--depth", "1", "--single-branch", "--no-tags", "--filter=blob:none", "--no-checkout", repoURL, dir},
		append([]string{"-C", dir, "sparse-checkout", "set", "--no-cone"}, patterns...),
		{"-C", dir, "checkout"},
	}
	for _, args := range steps {
		if err := c.runAgentGit(ctx, "", &stats, args...); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

// CommitAndPush stages every change in dir, commits it and pushes it to branch.
// Timed on its own over an existing clone, it is the persistent-clone baseline.
func (c *GitCLIClient) CommitAndPush(ctx context.Context, dir, branch, message string) (ProcStats, error) {
	var stats ProcStats
	steps := [][]string{
		{"add", "-A"},
		{"commit", "--quiet", "-m", message},
		{"push", "--quiet", "origin", "HEAD:refs/heads/" + branch},
	}
	for _, args := range steps {
		if err := c.runAgentGit(ctx, dir, &stats, args...); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

// CompareRefs lists the files that differ between two refs as "status<TAB>path"
// lines. With fresh set, dir is new and both refs are fetched without blobs,
// the expert baseline; otherwise dir is a clone with baseRef checked out, the
// persistent-clone baseline, and only headRef is fetched.
func (c *GitCLIClient) CompareRefs(ctx context.Context, repoURL, dir, baseRef, headRef string, fresh bool) ([]string, ProcStats, error) {
	var stats ProcStats
	steps := [][]string{
		{"fetch", "--quiet", "--depth", "1", "--no-tags", "origin", "+" + headRef + ":refs/compare/head"},
	}
	diffBase := "HEAD"
	if fresh {
		steps = [][]string{
			{"init", "--quiet"},
			{"remote", "add", "origin", repoURL},
			{"fetch", "--quiet", "--depth", "1", "--no-tags", "--filter=blob:none", "origin",
				"+" + baseRef + ":refs/compare/base", "+" + headRef + ":refs/compare/head"},
		}
		diffBase = "refs/compare/base"
	}
	for _, args := range steps {
		if err := c.runAgentGit(ctx, dir, &stats, args...); err != nil {
			return nil, stats, err
		}
	}
	output, err := c.agentGitOutput(ctx, dir, &stats, "diff", "--name-status", "--no-renames", diffBase, "refs/compare/head")
	if err != nil {
		return nil, stats, err
	}
	lines := strings.TrimSpace(string(output))
	if lines == "" {
		return nil, stats, nil
	}
	return strings.Split(lines, "\n"), stats, nil
}
