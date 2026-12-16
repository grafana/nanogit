package nanogit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sync/errgroup"

	"github.com/grafana/nanogit/log"
	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/client"
	"github.com/grafana/nanogit/protocol/hash"
)

// writeFilesStreamed fetches the files of tree over parallel requests and
// writes each blob to disk as it comes off the wire, so no request is ever
// held in memory. A batch size of 0 gives one request per unit of concurrency.
func (c *httpClient) writeFilesStreamed(ctx context.Context, basePath string, tree *FlatTree, batchSize, concurrency int) error {
	if err := os.MkdirAll(basePath, 0755); err != nil {
		return fmt.Errorf("create base directory %s: %w", basePath, err)
	}
	root, err := os.OpenRoot(basePath)
	if err != nil {
		return fmt.Errorf("open base directory %s: %w", basePath, err)
	}
	defer func() { _ = root.Close() }()

	var files []FlatTreeEntry
	for _, entry := range tree.Entries {
		if entry.Type == protocol.ObjectTypeBlob {
			files = append(files, entry)
		}
	}
	concurrency = max(concurrency, 1)
	if batchSize <= 0 {
		batchSize = max((len(files)+concurrency-1)/concurrency, 1)
	}

	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(concurrency)
	for start := 0; start < len(files); start += batchSize {
		batch := files[start:min(start+batchSize, len(files))]
		g.Go(func() error { return c.streamBlobBatch(ctx, root, batch) })
	}
	return g.Wait()
}

// streamBlobBatch fetches one batch of files and writes them as they arrive.
func (c *httpClient) streamBlobBatch(ctx context.Context, root *os.Root, batch []FlatTreeEntry) error {
	stream, want := newBlobStream(ctx, root, batch)
	defer stream.files.close()

	err := c.FetchStream(ctx, client.FetchOptions{
		NoProgress:       true,
		Want:             want,
		Done:             true,
		MaxResponseBytes: c.limits.MultiObjectFetchMaxBytes,
	}, stream)
	if err != nil {
		return fmt.Errorf("fetch %d blobs: %w", len(want), err)
	}

	for _, entry := range batch {
		if _, ok := stream.written[entry.Hash.String()]; ok {
			continue
		}
		if err := c.writeFile(ctx, root, entry, stream.logger); err != nil {
			return err
		}
	}
	return nil
}

// newBlobStream returns a stream that writes batch, and the distinct blobs to ask for.
func newBlobStream(ctx context.Context, root *os.Root, batch []FlatTreeEntry) (*blobStream, []hash.Hash) {
	stream := &blobStream{
		logger:  log.FromContext(ctx),
		root:    root,
		files:   &dirWriter{root: root},
		paths:   make(map[string][]FlatTreeEntry, len(batch)),
		written: make(map[string]string, len(batch)),
		other:   make(map[string]*protocol.PackfileObject),
	}
	var want []hash.Hash
	for _, entry := range batch {
		key := entry.Hash.String()
		if _, ok := stream.paths[key]; !ok {
			want = append(want, entry.Hash)
		}
		stream.paths[key] = append(stream.paths[key], entry)
	}
	return stream, want
}

// blobStream writes the blobs of one fetch to their paths.
type blobStream struct {
	logger log.Logger
	root   *os.Root
	files  *dirWriter

	paths map[string][]FlatTreeEntry
	// written maps a blob hash to one path it was written to, so it can be read back as a delta base.
	written map[string]string
	// other keeps objects that were not asked for, in case a delta is based on one.
	other map[string]*protocol.PackfileObject
}

func (s *blobStream) Object(obj *protocol.PackfileObject) error {
	key := obj.Hash.String()
	entries := s.paths[key]
	if obj.Type != protocol.ObjectTypeBlob || len(entries) == 0 {
		s.other[key] = obj
		return nil
	}
	for _, entry := range entries {
		if err := s.files.write(entry.Path, obj.Data); err != nil {
			return err
		}
	}
	s.written[key] = entries[0].Path
	return nil
}

func (s *blobStream) Base(key string) (*protocol.PackfileObject, bool) {
	if obj, ok := s.other[key]; ok {
		return obj, true
	}
	path, ok := s.written[key]
	if !ok {
		return nil, false
	}
	data, err := s.root.ReadFile(filepath.FromSlash(path))
	if err != nil {
		s.logger.Debug("Read blob back from disk failed", "path", path, "error", err)
		return nil, false
	}
	objHash, err := hash.FromHex(key)
	if err != nil {
		return nil, false
	}
	return &protocol.PackfileObject{Type: protocol.ObjectTypeBlob, Data: data, Hash: objHash}, true
}
