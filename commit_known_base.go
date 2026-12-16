package nanogit

import (
	"context"
	"fmt"
	"strings"

	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/client"
	"github.com/grafana/nanogit/protocol/hash"
)

// treeOnTopOf lists the head commit's tree using base, the tree of the base
// commit, for every directory the two share. It asks the server only for what
// the head commit has and the base commit does not.
func (c *httpClient) treeOnTopOf(ctx context.Context, base *FlatTree, baseCommit, headCommit hash.Hash) (*FlatTree, error) {
	objects, err := c.Fetch(ctx, client.FetchOptions{
		NoProgress:       true,
		NoBlobFilter:     true,
		Want:             []hash.Hash{headCommit},
		Have:             []hash.Hash{baseCommit},
		Done:             true,
		MaxResponseBytes: c.limits.MultiObjectFetchMaxBytes,
	})
	if err != nil {
		return nil, fmt.Errorf("fetch commit %s on top of %s: %w", headCommit.String(), baseCommit.String(), err)
	}
	commit, ok := objects[headCommit.String()]
	if !ok || commit.Type != protocol.ObjectTypeCommit || commit.Commit == nil {
		return nil, NewObjectNotFoundError(headCommit)
	}

	known := indexKnownTree(base)
	head := &FlatTree{Hash: commit.Commit.Tree}
	if err := c.listOnTopOf(ctx, objects, known, commit.Commit.Tree, "", true, head); err != nil {
		return nil, err
	}
	return head, nil
}

// knownTree indexes a flat tree by directory, so a directory the server left
// out because the caller has it can be listed locally.
type knownTree struct {
	rootHash hash.Hash
	// dirByHash maps a tree hash to one directory path that has it.
	dirByHash map[string]string
	// children maps a directory path to its direct entries; "" is the root.
	children map[string][]FlatTreeEntry
}

func indexKnownTree(tree *FlatTree) *knownTree {
	known := &knownTree{
		rootHash:  tree.Hash,
		dirByHash: make(map[string]string),
		children:  make(map[string][]FlatTreeEntry),
	}
	for _, entry := range tree.Entries {
		dir := ""
		if i := strings.LastIndex(entry.Path, "/"); i >= 0 {
			dir = entry.Path[:i]
		}
		known.children[dir] = append(known.children[dir], entry)
		if entry.Type == protocol.ObjectTypeTree {
			known.dirByHash[entry.Hash.String()] = entry.Path
		}
	}
	return known
}

// listOnTopOf appends everything under the tree with the given hash, mounted
// at path, to into. The tree comes from the fetched objects, else from the
// known tree, else from the server.
func (c *httpClient) listOnTopOf(ctx context.Context, objects map[string]*protocol.PackfileObject, known *knownTree, treeHash hash.Hash, path string, isRoot bool, into *FlatTree) error {
	tree, fetched := objects[treeHash.String()]
	if !fetched {
		knownPath, ok := known.dirByHash[treeHash.String()]
		if ok || treeHash.Is(known.rootHash) {
			known.copyDir(knownPath, path, isRoot, into)
			return nil
		}
		// The server left out a directory the base tree does not have,
		// such as one restored from older history.
		missing, err := c.Fetch(ctx, client.FetchOptions{
			NoProgress:       true,
			NoBlobFilter:     true,
			Want:             []hash.Hash{treeHash},
			Done:             true,
			MaxResponseBytes: c.limits.MultiObjectFetchMaxBytes,
		})
		if err != nil {
			return fmt.Errorf("fetch tree %s: %w", treeHash.String(), err)
		}
		for key, obj := range missing {
			objects[key] = obj
		}
		if tree, fetched = objects[treeHash.String()]; !fetched {
			return NewObjectNotFoundError(treeHash)
		}
	}
	if tree.Type != protocol.ObjectTypeTree {
		return NewUnexpectedObjectTypeError(treeHash, protocol.ObjectTypeTree, tree.Type)
	}

	for _, entry := range tree.Tree {
		// Submodules are left out, as in GetFlatTree.
		if entry.FileMode == 0o160000 {
			continue
		}
		entryPath := entry.FileName
		if !isRoot {
			entryPath = path + "/" + entry.FileName
		}
		entryHash, err := hash.FromHex(entry.Hash)
		if err != nil {
			return fmt.Errorf("parse tree entry %s: %w", entryPath, err)
		}
		entryType := protocol.ObjectTypeBlob
		if entry.FileMode == 0o40000 {
			entryType = protocol.ObjectTypeTree
		}
		into.Entries = append(into.Entries, FlatTreeEntry{
			Name: entry.FileName,
			Path: entryPath,
			Mode: uint32(entry.FileMode),
			Hash: entryHash,
			Type: entryType,
		})
		if entryType == protocol.ObjectTypeTree {
			if err := c.listOnTopOf(ctx, objects, known, entryHash, entryPath, false, into); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyDir appends everything under the known directory from, re-rooted at to.
func (k *knownTree) copyDir(from, to string, toIsRoot bool, into *FlatTree) {
	for _, entry := range k.children[from] {
		copied := entry
		copied.Path = entry.Name
		if !toIsRoot {
			copied.Path = to + "/" + entry.Name
		}
		into.Entries = append(into.Entries, copied)
		if entry.Type == protocol.ObjectTypeTree {
			k.copyDir(entry.Path, copied.Path, false, into)
		}
	}
}
