package nanogit

import (
	"context"
	"hash/fnv"
	"os"
	"path"
	"path/filepath"
	"sync"

	"golang.org/x/sync/errgroup"
)

// fileWriters writes blobs to disk on a few goroutines, so whoever reads the
// pack never waits on the filesystem. A directory always goes to the same
// goroutine. Callers must call wait, which stops the goroutines.
type fileWriters struct {
	root   *os.Root
	group  *errgroup.Group
	ctx    context.Context //nolint:containedctx // lives until wait
	queues []chan fileWrite
	stop   sync.Once

	mu sync.Mutex
	// pending holds blobs that are queued but not on disk yet.
	pending map[string][]byte
	// written maps a blob to one path it is on disk at.
	written map[string]string
}

type fileWrite struct {
	key  string
	path string
	data []byte
}

func newFileWriters(ctx context.Context, root *os.Root, workers int) *fileWriters {
	group, ctx := errgroup.WithContext(ctx)
	w := &fileWriters{
		root:    root,
		group:   group,
		ctx:     ctx,
		pending: make(map[string][]byte),
		written: make(map[string]string),
	}
	for range max(workers, 1) {
		queue := make(chan fileWrite, 32)
		w.queues = append(w.queues, queue)
		group.Go(func() error { return w.drain(queue) })
	}
	return w
}

func (w *fileWriters) drain(queue <-chan fileWrite) error {
	files := &dirWriter{root: w.root}
	defer files.close()
	for job := range queue {
		if err := files.write(job.path, job.data); err != nil {
			return err
		}
		w.mu.Lock()
		w.written[job.key] = job.path
		delete(w.pending, job.key)
		w.mu.Unlock()
	}
	return nil
}

// write queues the blob with this key to be written at filePath.
func (w *fileWriters) write(key, filePath string, data []byte) error {
	w.mu.Lock()
	w.pending[key] = data
	w.mu.Unlock()

	dir := fnv.New32a()
	_, _ = dir.Write([]byte(path.Dir(filePath)))
	select {
	case w.queues[int(dir.Sum32())%len(w.queues)] <- fileWrite{key: key, path: filePath, data: data}:
		return nil
	case <-w.ctx.Done():
		if err := w.wait(); err != nil {
			return err
		}
		return w.ctx.Err()
	}
}

// read returns the content of a blob handed to write earlier.
func (w *fileWriters) read(key string) ([]byte, bool) {
	w.mu.Lock()
	data, queued := w.pending[key]
	filePath, onDisk := w.written[key]
	w.mu.Unlock()
	if queued {
		return data, true
	}
	if !onDisk {
		return nil, false
	}
	data, err := w.root.ReadFile(filepath.FromSlash(filePath))
	return data, err == nil
}

// wait finishes the queued writes and reports the first failure.
func (w *fileWriters) wait() error {
	w.stop.Do(func() {
		for _, queue := range w.queues {
			close(queue)
		}
	})
	return w.group.Wait()
}
