package nanogit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/grafana/nanogit/log"
	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/client"
	"github.com/grafana/nanogit/protocol/hash"
	"github.com/grafana/nanogit/storage"
)

// treeOnlyFilter asks the server for the wanted objects and nothing below them.
const treeOnlyFilter = "tree:0"

// scopeDirs returns the directories a clone is limited to when every include
// pattern is a plain "dir/**" and nothing is excluded, and nil otherwise.
// Directories inside another listed directory are dropped.
func scopeDirs(include, exclude []string) []string {
	if len(include) == 0 || len(exclude) > 0 {
		return nil
	}

	dirs := make([]string, 0, len(include))
	for _, pattern := range include {
		dir, ok := strings.CutSuffix(pattern, "/**")
		if !ok || dir == "" || strings.ContainsAny(dir, `*?[]\`) || unsafeClonePathReason(dir) != "" {
			return nil
		}
		dirs = append(dirs, dir)
	}

	slices.Sort(dirs)
	dirs = slices.Compact(dirs)
	return slices.DeleteFunc(dirs, func(dir string) bool {
		return slices.ContainsFunc(dirs, func(other string) bool {
			return strings.HasPrefix(dir, other+"/")
		})
	})
}

// cloneDirs clones only the given directories. It reads the trees on the way
// to each directory, then fetches each directory whole, so the cost follows
// the size of the scope and not the size of the repository.
func (c *httpClient) cloneDirs(ctx context.Context, opts CloneOptions, dirs []string) (*CloneResult, error) {
	logger := log.FromContext(ctx)
	if opts.Path == "" {
		return nil, errors.New("clone path is required")
	}
	ctx, objects := storage.FromContextOrInMemory(ctx)

	commit, err := c.getCommitOnly(ctx, opts.Hash)
	if err != nil {
		return nil, err
	}

	dirHashes, err := c.resolveDirs(ctx, commit.Tree, dirs)
	if err != nil {
		return nil, err
	}

	var found []string
	var roots []hash.Hash
	for _, dir := range dirs {
		if dirHash, ok := dirHashes[dir]; ok {
			found = append(found, dir)
			roots = append(roots, dirHash)
		}
	}
	if len(roots) > 0 {
		// No filter: each directory comes back with every tree and blob under it.
		_, err := c.Fetch(ctx, client.FetchOptions{
			NoProgress:       true,
			NoCache:          true,
			Want:             roots,
			Done:             true,
			MaxResponseBytes: c.limits.MultiObjectFetchMaxBytes,
		})
		if err != nil {
			return nil, fmt.Errorf("fetch %d directories: %w", len(roots), err)
		}
	}

	tree, err := c.flattenDirs(ctx, objects, commit.Tree, found, roots)
	if err != nil {
		return nil, err
	}
	tree, skipped := dropUnsafePaths(tree, logger)

	if err := c.writeFetchedFiles(ctx, opts.Path, tree, objects); err != nil {
		return nil, err
	}

	return &CloneResult{
		Path:          opts.Path,
		Commit:        commit,
		FlatTree:      tree,
		FilteredFiles: len(tree.Entries),
		Skipped:       skipped,
	}, nil
}

// getCommitOnly reads a commit without the trees under it.
func (c *httpClient) getCommitOnly(ctx context.Context, commitHash hash.Hash) (*Commit, error) {
	fetched, err := c.Fetch(ctx, client.FetchOptions{
		NoProgress:       true,
		Filter:           treeOnlyFilter,
		Want:             []hash.Hash{commitHash},
		Deepen:           1,
		Shallow:          true,
		Done:             true,
		MaxResponseBytes: c.limits.SingleObjectFetchMaxBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("get commit %s: %w", commitHash.String(), err)
	}
	commitObj, ok := fetched[commitHash.String()]
	if !ok {
		return nil, NewObjectNotFoundError(commitHash)
	}
	commit, err := packfileObjectToCommit(commitObj)
	if err != nil {
		return nil, fmt.Errorf("parse commit %s: %w", commitHash.String(), err)
	}
	return commit, nil
}

// flattenDirs lists everything under each directory, with paths from the repository root.
func (c *httpClient) flattenDirs(ctx context.Context, objects storage.PackfileStorage, rootTree hash.Hash, dirs []string, dirHashes []hash.Hash) (*FlatTree, error) {
	tree := &FlatTree{Hash: rootTree}
	for i, dir := range dirs {
		root, ok := objects.GetByType(dirHashes[i], protocol.ObjectTypeTree)
		if !ok {
			return nil, NewObjectNotFoundError(dirHashes[i])
		}
		subtree, _, err := c.flatten(ctx, root, objects)
		if err != nil {
			return nil, fmt.Errorf("flatten %s: %w", dir, err)
		}
		for _, entry := range subtree.Entries {
			entry.Path = dir + "/" + entry.Path
			tree.Entries = append(tree.Entries, entry)
		}
	}
	return tree, nil
}

// writeFetchedFiles writes the blobs of tree that are already in objects, and fetches any that are not.
func (c *httpClient) writeFetchedFiles(ctx context.Context, basePath string, tree *FlatTree, objects storage.PackfileStorage) error {
	logger := log.FromContext(ctx)
	if err := os.MkdirAll(basePath, 0755); err != nil {
		return fmt.Errorf("create base directory %s: %w", basePath, err)
	}
	root, err := os.OpenRoot(basePath)
	if err != nil {
		return fmt.Errorf("open base directory %s: %w", basePath, err)
	}
	defer func() { _ = root.Close() }()

	for _, entry := range tree.Entries {
		if entry.Type != protocol.ObjectTypeBlob {
			continue
		}
		blob, ok := objects.GetByType(entry.Hash, protocol.ObjectTypeBlob)
		if !ok {
			// The server left it out of the pack; fetch it on its own.
			if err := c.writeFile(ctx, root, entry, logger); err != nil {
				return err
			}
			continue
		}
		if err := c.writeBlobToFile(ctx, root, entry, blob.Data, logger); err != nil {
			return err
		}
	}
	return nil
}

// resolveDirs returns the tree hash of each directory in dirs that exists
// under rootTree, reading one level of the tree per request.
func (c *httpClient) resolveDirs(ctx context.Context, rootTree hash.Hash, dirs []string) (map[string]hash.Hash, error) {
	resolved := map[string]hash.Hash{"": rootTree}
	for depth := 0; ; depth++ {
		var parents []string
		var want []hash.Hash
		for _, dir := range dirs {
			parts := strings.Split(dir, "/")
			if len(parts) <= depth {
				continue
			}
			parent := strings.Join(parts[:depth], "/")
			parentHash, ok := resolved[parent]
			if !ok || slices.Contains(parents, parent) {
				continue
			}
			parents = append(parents, parent)
			want = append(want, parentHash)
		}
		if len(want) == 0 {
			return resolved, nil
		}

		trees, err := c.Fetch(ctx, client.FetchOptions{
			NoProgress:       true,
			Filter:           treeOnlyFilter,
			Want:             want,
			Done:             true,
			MaxResponseBytes: c.limits.MultiObjectFetchMaxBytes,
		})
		if err != nil {
			return nil, fmt.Errorf("read %d trees at depth %d: %w", len(want), depth, err)
		}
		for i, parent := range parents {
			tree, ok := trees[want[i].String()]
			if !ok {
				return nil, NewObjectNotFoundError(want[i])
			}
			if tree.Type != protocol.ObjectTypeTree {
				return nil, NewUnexpectedObjectTypeError(want[i], protocol.ObjectTypeTree, tree.Type)
			}
			for _, entry := range tree.Tree {
				if entry.FileMode != 0o40000 {
					continue
				}
				childHash, err := hash.FromHex(entry.Hash)
				if err != nil {
					return nil, fmt.Errorf("parse tree entry %s: %w", entry.FileName, err)
				}
				child := entry.FileName
				if parent != "" {
					child = parent + "/" + entry.FileName
				}
				resolved[child] = childHash
			}
		}
	}
}
