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
	"path"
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
	Changes  []string         `json:"changes,omitempty"`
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
		fmt.Fprintln(os.Stderr, "usage: agentloop clone|edit|compare|tree [flags]")
		os.Exit(2)
	}

	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	repoURL := flags.String("url", "", "repository URL, credentials in the userinfo")
	dir := flags.String("dir", "", "clone: destination directory")
	batchSize := flags.Int("batch-size", 0, "clone: blobs per request")
	concurrency := flags.Int("concurrency", 0, "clone: parallel blob requests")
	branch := flags.String("branch", "", "edit: new branch to push")
	base := flags.String("base", "", "compare: base commit hash")
	head := flags.String("head", "", "compare: head commit hash")
	changedTreesOnly := flags.Bool("changed-trees-only", false, "compare: read only the directories that differ")
	manifest := flags.String("manifest", "", "tree: write the tree of -base here; compare: use it as the known base tree")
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
		err = clone(ctx, client, res, nanogit.CloneOptions{
			Path:         *dir,
			IncludePaths: include,
			BatchSize:    *batchSize,
			Concurrency:  *concurrency,
		})
	case "edit":
		err = edit(ctx, client, res, *branch, paths)
	case "compare":
		err = compare(ctx, client, res, *base, *head, *changedTreesOnly, *manifest)
	case "tree":
		err = saveTree(ctx, client, *base, *manifest)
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

func clone(ctx context.Context, client nanogit.Client, res *result, opts nanogit.CloneOptions) error {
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
	return nil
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

	// One tree listing plus one request per file is the cheapest way to read
	// known paths; GetBlobByPath costs a request per directory level instead.
	start = time.Now()
	tree, err := client.GetFlatTree(ctx, base.Hash)
	if err != nil {
		return fmt.Errorf("list tree: %w", err)
	}
	hashes := make(map[string]hash.Hash, len(tree.Entries))
	for _, entry := range tree.Entries {
		hashes[entry.Path] = entry.Hash
	}
	contents := make(map[string][]byte, len(paths))
	for _, path := range paths {
		blobHash, ok := hashes[path]
		if !ok {
			return fmt.Errorf("read %s: not in the tree", path)
		}
		blob, err := client.GetBlob(ctx, blobHash)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		contents[path] = blob.Content
	}
	res.phase("read", start)

	start = time.Now()
	ref := nanogit.Ref{Name: "refs/heads/" + branch, Hash: base.Hash}
	if err := client.CreateRef(ctx, ref); err != nil {
		return fmt.Errorf("create %s: %w", ref.Name, err)
	}
	writer, err := client.NewStagedWriter(ctx, ref)
	if err != nil {
		return fmt.Errorf("create writer: %w", err)
	}
	res.phase("writer", start)

	start = time.Now()
	for _, path := range paths {
		edited := append(contents[path], "\nedited by the agent-loop benchmark\n"...)
		if _, err := writer.UpdateBlob(ctx, path, edited); err != nil {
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

// compare lists what changed between two commits, one "status<TAB>path" line
// per entry, with a trailing slash on directories.
func compare(ctx context.Context, client nanogit.Client, res *result, base, head string, changedTreesOnly bool, manifestPath string) error {
	baseHash, err := hash.FromHex(base)
	if err != nil {
		return fmt.Errorf("base commit: %w", err)
	}
	headHash, err := hash.FromHex(head)
	if err != nil {
		return fmt.Errorf("head commit: %w", err)
	}
	var opts []nanogit.CompareCommitsOption
	if changedTreesOnly {
		opts = append(opts, nanogit.WithChangedTreesOnly())
	}
	if manifestPath != "" {
		known, err := readManifest(manifestPath)
		if err != nil {
			return err
		}
		opts = append(opts, nanogit.WithKnownBase(known))
	}

	start := time.Now()
	changes, err := client.CompareCommits(ctx, baseHash, headHash, opts...)
	if err != nil {
		return fmt.Errorf("compare: %w", err)
	}
	res.phase("compare", start)

	res.Commit = head
	res.Changes = make([]string, 0, len(changes))
	for _, change := range changes {
		path := change.Path
		if change.Type == protocol.ObjectTypeTree {
			path += "/"
		} else {
			res.Files++
		}
		res.Changes = append(res.Changes, string(change.Status)+"\t"+path)
	}
	return nil
}

// manifest is the tree an agent keeps from an earlier clone or listing.
type manifest struct {
	Tree    string          `json:"tree"`
	Entries []manifestEntry `json:"entries"`
}

type manifestEntry struct {
	Path string `json:"path"`
	Mode uint32 `json:"mode"`
	Hash string `json:"hash"`
}

// saveTree writes the tree of a commit to a manifest file.
func saveTree(ctx context.Context, client nanogit.Client, commit, manifestPath string) error {
	commitHash, err := hash.FromHex(commit)
	if err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	tree, err := client.GetFlatTree(ctx, commitHash)
	if err != nil {
		return fmt.Errorf("list tree: %w", err)
	}
	m := manifest{Tree: tree.Hash.String(), Entries: make([]manifestEntry, len(tree.Entries))}
	for i, entry := range tree.Entries {
		m.Entries[i] = manifestEntry{Path: entry.Path, Mode: entry.Mode, Hash: entry.Hash.String()}
	}
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	return os.WriteFile(manifestPath, data, 0o600)
}

func readManifest(manifestPath string) (*nanogit.FlatTree, error) {
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("decode manifest: %w", err)
	}
	root, err := hash.FromHex(m.Tree)
	if err != nil {
		return nil, fmt.Errorf("manifest tree: %w", err)
	}
	tree := &nanogit.FlatTree{Hash: root, Entries: make([]nanogit.FlatTreeEntry, len(m.Entries))}
	for i, entry := range m.Entries {
		entryHash, err := hash.FromHex(entry.Hash)
		if err != nil {
			return nil, fmt.Errorf("manifest entry %s: %w", entry.Path, err)
		}
		entryType := protocol.ObjectTypeBlob
		if entry.Mode == 0o40000 {
			entryType = protocol.ObjectTypeTree
		}
		tree.Entries[i] = nanogit.FlatTreeEntry{Name: path.Base(entry.Path), Path: entry.Path, Mode: entry.Mode, Hash: entryHash, Type: entryType}
	}
	return tree, nil
}
