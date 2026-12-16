package nanogit

import (
	"context"
	"fmt"

	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/client"
	"github.com/grafana/nanogit/protocol/hash"
)

// treeOnlyFilter asks the server for the wanted objects and nothing below them.
const treeOnlyFilter = "tree:0"

// treePair is one directory to compare. A zero hash means the directory does
// not exist on that side.
type treePair struct {
	path       string
	isRoot     bool
	base, head hash.Hash
}

// changedTrees returns, for each commit, the entries of every directory that
// differs between them. Entries that are identical on both sides still appear
// in both listings; directories that are identical are never read.
func (c *httpClient) changedTrees(ctx context.Context, baseCommit, headCommit hash.Hash) (*FlatTree, *FlatTree, error) {
	baseRoot, headRoot, err := c.rootTrees(ctx, baseCommit, headCommit)
	if err != nil {
		return nil, nil, err
	}
	base, head := &FlatTree{Hash: baseRoot}, &FlatTree{Hash: headRoot}

	level := []treePair{{isRoot: true, base: baseRoot, head: headRoot}}
	if baseRoot.Is(headRoot) {
		level = nil
	}
	for depth := 0; len(level) > 0; depth++ {
		trees, err := c.fetchTreeLevel(ctx, level)
		if err != nil {
			return nil, nil, fmt.Errorf("read trees at depth %d: %w", depth, err)
		}

		var next []treePair
		for _, pair := range level {
			baseDirs, err := listTreeEntries(trees[pair.base.String()], pair, base)
			if err != nil {
				return nil, nil, err
			}
			headDirs, err := listTreeEntries(trees[pair.head.String()], pair, head)
			if err != nil {
				return nil, nil, err
			}
			for path, baseHash := range baseDirs {
				headHash := headDirs[path]
				if !baseHash.Is(headHash) {
					next = append(next, treePair{path: path, base: baseHash, head: headHash})
				}
			}
			for path, headHash := range headDirs {
				if _, inBase := baseDirs[path]; !inBase {
					next = append(next, treePair{path: path, head: headHash})
				}
			}
		}
		level = next
	}
	return base, head, nil
}

// rootTrees reads both commits, without the trees under them, in one request.
func (c *httpClient) rootTrees(ctx context.Context, baseCommit, headCommit hash.Hash) (hash.Hash, hash.Hash, error) {
	commits, err := c.Fetch(ctx, client.FetchOptions{
		NoProgress:       true,
		Filter:           treeOnlyFilter,
		Want:             []hash.Hash{baseCommit, headCommit},
		Deepen:           1,
		Shallow:          true,
		Done:             true,
		MaxResponseBytes: c.limits.MultiObjectFetchMaxBytes,
	})
	if err != nil {
		return hash.Zero, hash.Zero, fmt.Errorf("get commits %s and %s: %w", baseCommit.String(), headCommit.String(), err)
	}

	roots := make([]hash.Hash, 2)
	for i, commitHash := range []hash.Hash{baseCommit, headCommit} {
		obj, ok := commits[commitHash.String()]
		if !ok {
			return hash.Zero, hash.Zero, NewObjectNotFoundError(commitHash)
		}
		if obj.Type != protocol.ObjectTypeCommit || obj.Commit == nil {
			return hash.Zero, hash.Zero, NewUnexpectedObjectTypeError(commitHash, protocol.ObjectTypeCommit, obj.Type)
		}
		roots[i] = obj.Commit.Tree
	}
	return roots[0], roots[1], nil
}

// fetchTreeLevel reads the trees of both sides of every pair in one request.
func (c *httpClient) fetchTreeLevel(ctx context.Context, level []treePair) (map[string]*protocol.PackfileObject, error) {
	seen := make(map[string]bool, 2*len(level))
	var want []hash.Hash
	for _, pair := range level {
		for _, treeHash := range []hash.Hash{pair.base, pair.head} {
			if treeHash.Is(hash.Zero) || seen[treeHash.String()] {
				continue
			}
			seen[treeHash.String()] = true
			want = append(want, treeHash)
		}
	}

	trees, err := c.Fetch(ctx, client.FetchOptions{
		NoProgress:       true,
		Filter:           treeOnlyFilter,
		Want:             want,
		Done:             true,
		MaxResponseBytes: c.limits.MultiObjectFetchMaxBytes,
	})
	if err != nil {
		return nil, err
	}
	for _, treeHash := range want {
		obj, ok := trees[treeHash.String()]
		if !ok {
			return nil, NewObjectNotFoundError(treeHash)
		}
		if obj.Type != protocol.ObjectTypeTree {
			return nil, NewUnexpectedObjectTypeError(treeHash, protocol.ObjectTypeTree, obj.Type)
		}
	}
	return trees, nil
}

// listTreeEntries appends the entries of one side of a pair to into, the way
// GetFlatTree lists them, and returns the subdirectories by path. A nil tree
// is a side where the directory does not exist.
func listTreeEntries(tree *protocol.PackfileObject, pair treePair, into *FlatTree) (map[string]hash.Hash, error) {
	dirs := make(map[string]hash.Hash)
	if tree == nil {
		return dirs, nil
	}
	for _, entry := range tree.Tree {
		// Submodules are left out, as in GetFlatTree.
		if entry.FileMode == 0o160000 {
			continue
		}
		path := entry.FileName
		if !pair.isRoot {
			path = pair.path + "/" + entry.FileName
		}
		entryHash, err := hash.FromHex(entry.Hash)
		if err != nil {
			return nil, fmt.Errorf("parse tree entry %s: %w", path, err)
		}
		entryType := protocol.ObjectTypeBlob
		if entry.FileMode == 0o40000 {
			entryType = protocol.ObjectTypeTree
			dirs[path] = entryHash
		}
		into.Entries = append(into.Entries, FlatTreeEntry{
			Name: entry.FileName,
			Path: path,
			Mode: uint32(entry.FileMode),
			Hash: entryHash,
			Type: entryType,
		})
	}
	return dirs, nil
}
