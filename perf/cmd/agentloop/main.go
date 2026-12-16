// Command agentloop runs the nanogit side of the agent-loop benchmark as its
// own process, so its wall time and peak memory compare directly with git's.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/grafana/nanogit"
	"github.com/grafana/nanogit/options"
	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/hash"
)

const mainBranch = "refs/heads/main"

// result is printed to stdout as JSON.
type result struct {
	Commit   string           `json:"commit"`
	Files    int              `json:"files"`
	PhasesMS map[string]int64 `json:"phases_ms"`
}

func (r *result) phase(name string, start time.Time) {
	r.PhasesMS[name] = time.Since(start).Milliseconds()
}

type stringList []string

func (l *stringList) String() string     { return fmt.Sprint(*l) }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: agentloop clone|edit [flags]")
		os.Exit(2)
	}

	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	repoURL := flags.String("url", "", "repository URL, credentials in the userinfo")
	dir := flags.String("dir", "", "clone: destination directory")
	batchSize := flags.Int("batch-size", 0, "clone: blobs per request")
	concurrency := flags.Int("concurrency", 0, "clone: parallel blob requests")
	branch := flags.String("branch", "", "edit: new branch to push")
	manifest := flags.String("manifest", "", "clone: write the cloned tree here; edit: start from this tree and the files in -dir")
	var include, paths stringList
	flags.Var(&include, "include", "clone: include pattern, repeatable")
	flags.Var(&paths, "path", "edit: path to modify, repeatable")
	_ = flags.Parse(os.Args[2:])

	ctx := context.Background()
	client, err := newClient(*repoURL)
	if err != nil {
		fail(err)
	}

	res := &result{PhasesMS: map[string]int64{}}
	switch os.Args[1] {
	case "clone":
		err = clone(ctx, client, res, *manifest, nanogit.CloneOptions{
			Path:         *dir,
			IncludePaths: include,
			BatchSize:    *batchSize,
			Concurrency:  *concurrency,
		})
	case "edit":
		if *manifest != "" {
			err = editFromClone(ctx, client, res, *branch, *dir, *manifest, paths)
		} else {
			err = edit(ctx, client, res, *branch, paths)
		}
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fail(err)
	}

	if err := json.NewEncoder(os.Stdout).Encode(res); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}

func newClient(repoURL string) (nanogit.Client, error) {
	u, err := url.Parse(repoURL)
	if err != nil {
		return nil, fmt.Errorf("parse repository URL: %w", err)
	}

	var opts []options.Option
	if u.User != nil {
		password, _ := u.User.Password()
		opts = append(opts, options.WithBasicAuth(u.User.Username(), password))
		u.User = nil
	}
	return nanogit.NewHTTPClient(u.String(), opts...)
}

func clone(ctx context.Context, client nanogit.Client, res *result, manifestPath string, opts nanogit.CloneOptions) error {
	start := time.Now()
	ref, err := client.GetRef(ctx, mainBranch)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", mainBranch, err)
	}
	res.phase("resolve", start)

	start = time.Now()
	opts.Hash = ref.Hash
	cloned, err := client.Clone(ctx, opts)
	if err != nil {
		return fmt.Errorf("clone: %w", err)
	}
	res.phase("clone", start)

	res.Commit = cloned.Commit.Hash.String()
	res.Files = cloned.FilteredFiles
	if manifestPath != "" {
		return writeManifest(manifestPath, cloned.Commit.Hash, cloned.FlatTree)
	}
	return nil
}

// manifest is what an agent keeps next to a clone so it can push without
// listing the repository again.
type manifest struct {
	Commit  string          `json:"commit"`
	Tree    string          `json:"tree"`
	Entries []manifestEntry `json:"entries"`
}

type manifestEntry struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
	Hash string `json:"hash"`
}

func writeManifest(path string, commit hash.Hash, tree *nanogit.FlatTree) error {
	m := manifest{Commit: commit.String(), Tree: tree.Hash.String(), Entries: make([]manifestEntry, len(tree.Entries))}
	for i, entry := range tree.Entries {
		m.Entries[i] = manifestEntry{Path: entry.Path, Mode: entry.Mode, Hash: entry.Hash.String()}
	}
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	return os.WriteFile(path, data, 0o600)
}

func readManifest(path string) (hash.Hash, *nanogit.FlatTree, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return hash.Zero, nil, fmt.Errorf("read manifest: %w", err)
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return hash.Zero, nil, fmt.Errorf("decode manifest: %w", err)
	}
	commit, err := hash.FromHex(m.Commit)
	if err != nil {
		return hash.Zero, nil, fmt.Errorf("manifest commit: %w", err)
	}
	root, err := hash.FromHex(m.Tree)
	if err != nil {
		return hash.Zero, nil, fmt.Errorf("manifest tree: %w", err)
	}
	tree := &nanogit.FlatTree{Hash: root, Entries: make([]nanogit.FlatTreeEntry, len(m.Entries))}
	for i, entry := range m.Entries {
		entryHash, err := hash.FromHex(entry.Hash)
		if err != nil {
			return hash.Zero, nil, fmt.Errorf("manifest entry %s: %w", entry.Path, err)
		}
		entryType := protocol.ObjectTypeBlob
		if entry.Mode == 0o40000 {
			entryType = protocol.ObjectTypeTree
		}
		tree.Entries[i] = nanogit.FlatTreeEntry{
			Name: filepath.Base(entry.Path),
			Path: entry.Path,
			Mode: entry.Mode,
			Hash: entryHash,
			Type: entryType,
		}
	}
	return commit, tree, nil
}

// edit reads each path, appends a line and pushes the result as one commit on
// a new branch, without materialising anything on disk.
func edit(ctx context.Context, client nanogit.Client, res *result, branch string, paths []string) error {
	start := time.Now()
	base, err := client.GetRef(ctx, mainBranch)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", mainBranch, err)
	}
	res.phase("resolve", start)

	// One tree listing and one blob request is the cheapest way to read known paths.
	start = time.Now()
	tree, err := client.GetFlatTree(ctx, base.Hash)
	if err != nil {
		return fmt.Errorf("list tree: %w", err)
	}
	byPath := make(map[string]hash.Hash, len(tree.Entries))
	for _, entry := range tree.Entries {
		byPath[entry.Path] = entry.Hash
	}
	hashes := make([]hash.Hash, len(paths))
	for i, path := range paths {
		blobHash, ok := byPath[path]
		if !ok {
			return fmt.Errorf("read %s: not in the tree", path)
		}
		hashes[i] = blobHash
	}
	blobs, err := client.GetBlobs(ctx, hashes)
	if err != nil {
		return fmt.Errorf("read %d files: %w", len(paths), err)
	}
	contents := make(map[string][]byte, len(paths))
	for i, path := range paths {
		contents[path] = append(blobs[i].Content, "\nedited by the agent-loop benchmark\n"...)
	}
	res.phase("read", start)

	return commitAndPush(ctx, client, res, branch, base.Hash, tree, paths, contents)
}

// editFromClone pushes files already edited in a clone made earlier: the
// content comes from dir and the tree from the manifest, so nothing is read
// from the remote.
func editFromClone(ctx context.Context, client nanogit.Client, res *result, branch, dir, manifestPath string, paths []string) error {
	start := time.Now()
	base, tree, err := readManifest(manifestPath)
	if err != nil {
		return err
	}
	contents := make(map[string][]byte, len(paths))
	for _, path := range paths {
		content, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(path)))
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		contents[path] = content
	}
	res.phase("read", start)

	return commitAndPush(ctx, client, res, branch, base, tree, paths, contents)
}

func commitAndPush(ctx context.Context, client nanogit.Client, res *result, branch string, base hash.Hash, tree *nanogit.FlatTree, paths []string, contents map[string][]byte) error {
	start := time.Now()
	ref := nanogit.Ref{Name: "refs/heads/" + branch, Hash: base}
	writer, err := client.NewStagedWriter(ctx, ref, nanogit.WithBaseTree(tree), nanogit.WithNewRef())
	if err != nil {
		return fmt.Errorf("create writer: %w", err)
	}
	res.phase("writer", start)

	start = time.Now()
	for _, path := range paths {
		if _, err := writer.UpdateBlob(ctx, path, contents[path]); err != nil {
			return fmt.Errorf("update %s: %w", path, err)
		}
	}
	now := time.Now()
	author := nanogit.Author{Name: "Performance Test", Email: "test@example.com", Time: now}
	committer := nanogit.Committer{Name: "Performance Test", Email: "test@example.com", Time: now}
	commit, err := writer.Commit(ctx, "Agent loop edit", author, committer)
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	if err := writer.Push(ctx); err != nil {
		return fmt.Errorf("push: %w", err)
	}
	res.phase("push", start)

	res.Commit = commit.Hash.String()
	res.Files = len(paths)
	return nil
}
