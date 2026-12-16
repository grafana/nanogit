// Command agentloop runs the nanogit side of the agent-loop benchmark as its
// own process, so its wall time and peak memory compare directly with git's.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"runtime/pprof"
	"strings"
	"time"

	"github.com/grafana/nanogit"
	"github.com/grafana/nanogit/options"
	"github.com/grafana/nanogit/protocol"
	rawclient "github.com/grafana/nanogit/protocol/client"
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
	singleFetch := flags.Bool("single-fetch", false, "clone: fetch the whole commit in one request")
	streamBlobs := flags.Bool("stream-blobs", false, "clone: write blobs to disk as they arrive")
	cpuProfile := flags.String("cpuprofile", "", "write a CPU profile here")
	branch := flags.String("branch", "", "edit: new branch to push")
	var include, paths stringList
	flags.Var(&include, "include", "clone: include pattern, repeatable")
	flags.Var(&paths, "path", "edit: path to modify, repeatable")
	_ = flags.Parse(os.Args[2:])

	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		if err != nil {
			fail(err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			fail(err)
		}
		defer pprof.StopCPUProfile()
	}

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
			SingleFetch:  *singleFetch,
			StreamBlobs:  *streamBlobs,
		})
	case "edit":
		err = edit(ctx, client, res, *branch, paths)
	case "drain", "parse":
		err = drain(ctx, client, res, *repoURL, os.Args[1] == "parse")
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

func clientArgs(repoURL string) (string, []options.Option, error) {
	u, err := url.Parse(repoURL)
	if err != nil {
		return "", nil, fmt.Errorf("parse repository URL: %w", err)
	}

	var opts []options.Option
	if u.User != nil {
		password, _ := u.User.Password()
		opts = append(opts, options.WithBasicAuth(u.User.Username(), password))
		u.User = nil
	}
	return u.String(), opts, nil
}

func newClient(repoURL string) (nanogit.Client, error) {
	cleanURL, opts, err := clientArgs(repoURL)
	if err != nil {
		return nil, err
	}
	return nanogit.NewHTTPClient(cleanURL, opts...)
}

// drain downloads the pack a depth-1 clone needs and throws it away, to
// measure what the server and the network cost on their own. With parse set
// it also inflates and hashes every object, still without writing anything.
func drain(ctx context.Context, client nanogit.Client, res *result, repoURL string, parse bool) error {
	start := time.Now()
	ref, err := client.GetRef(ctx, mainBranch)
	if err != nil {
		return fmt.Errorf("resolve %s: %w", mainBranch, err)
	}
	res.phase("resolve", start)

	cleanURL, opts, err := clientArgs(repoURL)
	if err != nil {
		return err
	}
	raw, err := rawclient.NewRawClient(cleanURL, opts...)
	if err != nil {
		return err
	}

	start = time.Now()
	defer func() { res.phase("clone", start) }()
	res.Commit = ref.Hash.String()
	if parse {
		counter := &countingHandler{}
		err := raw.FetchStream(ctx, rawclient.FetchOptions{
			NoProgress: true,
			Want:       []hash.Hash{ref.Hash},
			Shallow:    true,
			Deepen:     1,
			Done:       true,
		}, counter)
		res.Files = counter.objects
		// Nothing is kept, so deltas cannot find their bases; that is expected here.
		if err != nil && !strings.Contains(err.Error(), "missing base objects") {
			return err
		}
		return nil
	}

	want := ref.Hash.String()
	pkt, err := protocol.FormatPacks(
		protocol.PackLine("command=fetch\n"),
		protocol.PackLine("object-format=sha1\n"),
		protocol.SpecialPack(protocol.DelimeterPacket),
		protocol.PackLine("no-progress\n"),
		protocol.PackLine("want "+want+"\n"),
		protocol.PackLine("shallow "+want+"\n"),
		protocol.PackLine("deepen 1\n"),
		protocol.PackLine("shallow "+want+"\n"),
		protocol.PackLine("done\n"),
		protocol.FlushPacket,
	)
	if err != nil {
		return err
	}
	body, err := raw.UploadPack(ctx, bytes.NewReader(pkt))
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	_, err = io.Copy(io.Discard, body)
	return err
}

type countingHandler struct{ objects int }

func (h *countingHandler) Object(*protocol.PackfileObject) error { h.objects++; return nil }

func (h *countingHandler) Base(string) (*protocol.PackfileObject, bool) { return nil, false }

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
