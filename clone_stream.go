package nanogit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/grafana/nanogit/log"
	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/client"
	"github.com/grafana/nanogit/protocol/hash"
	"github.com/grafana/nanogit/storage"
)

// cloneWhole clones every file of a commit with one fetch, writing each blob
// to disk as it comes off the wire.
func (c *httpClient) cloneWhole(ctx context.Context, opts CloneOptions) (*CloneResult, error) {
	if opts.Path == "" {
		return nil, errors.New("clone path is required")
	}
	if err := os.MkdirAll(opts.Path, 0755); err != nil {
		return nil, fmt.Errorf("create base directory %s: %w", opts.Path, err)
	}
	root, err := os.OpenRoot(opts.Path)
	if err != nil {
		return nil, fmt.Errorf("open base directory %s: %w", opts.Path, err)
	}
	defer func() { _ = root.Close() }()

	stream := newCloneStream(ctx, c, root, opts.Hash)
	err = c.FetchStream(ctx, client.FetchOptions{
		NoProgress:       true,
		Want:             []hash.Hash{opts.Hash},
		Shallow:          true,
		Deepen:           1,
		Done:             true,
		MaxResponseBytes: c.limits.MultiObjectFetchMaxBytes,
	}, stream)
	if err != nil {
		return nil, fmt.Errorf("fetch commit %s: %w", opts.Hash.String(), err)
	}
	if err := stream.finish(); err != nil {
		return nil, err
	}

	commit, err := packfileObjectToCommit(stream.commit)
	if err != nil {
		return nil, fmt.Errorf("parse commit %s: %w", opts.Hash.String(), err)
	}
	return &CloneResult{
		Path:          opts.Path,
		Commit:        commit,
		FlatTree:      stream.tree,
		TotalFiles:    stream.totalFiles,
		FilteredFiles: len(stream.tree.Entries),
		Skipped:       stream.skipped,
	}, nil
}

// cloneStream writes blobs to disk as a fetch delivers them. A pack lists a
// directory before most of its files, so nearly every blob has a path when it
// arrives; only the commit, the trees and the blobs that do not are kept in memory.
type cloneStream struct {
	client *httpClient
	ctx    context.Context //nolint:containedctx // lives for one FetchStream call
	logger log.Logger
	root   *os.Root

	commitHash hash.Hash
	commit     *protocol.PackfileObject
	trees      storage.PackfileStorage

	// mounts maps a tree hash to the directories it is known to sit at.
	mounts map[string][]treeMount
	// paths maps a blob hash to the safe paths known to use it.
	paths map[string][]string
	// written maps a blob hash to one path it was written to, so it can be
	// read back as a delta base or copied to another path.
	written map[string]string
	// done is the set of paths written so far.
	done map[string]bool
	// held keeps blobs that arrived before any path for them was known.
	held map[string]*protocol.PackfileObject

	tree       *FlatTree
	totalFiles int
	skipped    []SkippedPath
}

type treeMount struct {
	path   string
	isRoot bool
}

func newCloneStream(ctx context.Context, c *httpClient, root *os.Root, commitHash hash.Hash) *cloneStream {
	return &cloneStream{
		client:     c,
		ctx:        ctx,
		logger:     log.FromContext(ctx),
		root:       root,
		commitHash: commitHash,
		trees:      storage.NewInMemoryStorage(ctx),
		mounts:     make(map[string][]treeMount),
		paths:      make(map[string][]string),
		written:    make(map[string]string),
		done:       make(map[string]bool),
		held:       make(map[string]*protocol.PackfileObject),
	}
}

func (s *cloneStream) Object(obj *protocol.PackfileObject) error {
	switch obj.Type {
	case protocol.ObjectTypeCommit:
		if obj.Hash.Is(s.commitHash) && obj.Commit != nil {
			s.commit = obj
			return s.mount(obj.Commit.Tree, treeMount{isRoot: true})
		}
	case protocol.ObjectTypeTree:
		s.trees.Add(obj)
		for _, at := range s.mounts[obj.Hash.String()] {
			if err := s.expand(obj, at); err != nil {
				return err
			}
		}
	case protocol.ObjectTypeBlob:
		key := obj.Hash.String()
		paths := s.paths[key]
		if len(paths) == 0 {
			s.held[key] = obj
			return nil
		}
		for _, path := range paths {
			if err := s.write(obj.Hash, path, obj.Data); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *cloneStream) Base(key string) (*protocol.PackfileObject, bool) {
	if obj, ok := s.held[key]; ok {
		return obj, true
	}
	objHash, err := hash.FromHex(key)
	if err != nil {
		return nil, false
	}
	if obj, ok := s.trees.Get(objHash); ok {
		return obj, true
	}
	data, ok := s.readBack(key)
	if !ok {
		return nil, false
	}
	return &protocol.PackfileObject{Type: protocol.ObjectTypeBlob, Data: data, Hash: objHash}, true
}

// mount records that the tree with this hash sits at the given directory,
// and lists its entries if the tree has already arrived.
func (s *cloneStream) mount(treeHash hash.Hash, at treeMount) error {
	key := treeHash.String()
	s.mounts[key] = append(s.mounts[key], at)
	if tree, ok := s.trees.GetByType(treeHash, protocol.ObjectTypeTree); ok {
		return s.expand(tree, at)
	}
	return nil
}

// expand gives a path to every entry of a tree mounted at the given directory.
func (s *cloneStream) expand(tree *protocol.PackfileObject, at treeMount) error {
	for _, entry := range tree.Tree {
		path := entry.FileName
		if !at.isRoot {
			path = at.path + "/" + entry.FileName
		}
		// Same rule as dropUnsafePaths; an unsafe directory makes everything under it unsafe.
		if unsafeClonePathReason(path) != "" || entry.FileMode == 0o160000 {
			continue
		}
		entryHash, err := hash.FromHex(entry.Hash)
		if err != nil {
			return fmt.Errorf("parse tree entry %s: %w", path, err)
		}
		if entry.FileMode == 0o40000 {
			if err := s.mount(entryHash, treeMount{path: path}); err != nil {
				return err
			}
			continue
		}
		if err := s.addPath(entryHash, path); err != nil {
			return err
		}
	}
	return nil
}

// addPath records a path for a blob, and writes it there if the blob has already arrived.
func (s *cloneStream) addPath(blobHash hash.Hash, path string) error {
	key := blobHash.String()
	s.paths[key] = append(s.paths[key], path)
	if blob, ok := s.held[key]; ok {
		delete(s.held, key)
		return s.write(blobHash, path, blob.Data)
	}
	if data, ok := s.readBack(key); ok {
		return s.write(blobHash, path, data)
	}
	return nil
}

func (s *cloneStream) write(blobHash hash.Hash, path string, data []byte) error {
	entry := FlatTreeEntry{Path: path, Hash: blobHash, Type: protocol.ObjectTypeBlob}
	if err := s.client.writeBlobToFile(s.ctx, s.root, entry, data, s.logger); err != nil {
		return err
	}
	s.written[blobHash.String()] = path
	s.done[path] = true
	return nil
}

// readBack returns the content of a blob already written to disk.
func (s *cloneStream) readBack(key string) ([]byte, bool) {
	path, ok := s.written[key]
	if !ok {
		return nil, false
	}
	data, err := s.root.ReadFile(filepath.FromSlash(path))
	if err != nil {
		s.logger.Debug("Read blob back from disk failed", "path", path, "error", err)
		return nil, false
	}
	return data, true
}

// finish lists the tree the way Clone always has, and fetches any file the stream did not deliver.
func (s *cloneStream) finish() error {
	if s.commit == nil {
		return NewObjectNotFoundError(s.commitHash)
	}
	rootTree, ok := s.trees.GetByType(s.commit.Commit.Tree, protocol.ObjectTypeTree)
	if !ok {
		return NewObjectNotFoundError(s.commit.Commit.Tree)
	}
	tree, _, err := s.client.flatten(s.ctx, rootTree, s.trees)
	if err != nil {
		return fmt.Errorf("flatten tree %s: %w", rootTree.Hash.String(), err)
	}
	s.totalFiles = len(tree.Entries)
	s.tree, s.skipped = dropUnsafePaths(tree, s.logger)

	for _, entry := range s.tree.Entries {
		if entry.Type != protocol.ObjectTypeBlob || s.done[entry.Path] {
			continue
		}
		if err := s.client.writeFile(s.ctx, s.root, entry, s.logger); err != nil {
			return err
		}
		s.done[entry.Path] = true
	}
	return nil
}
