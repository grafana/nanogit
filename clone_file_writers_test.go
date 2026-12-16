package nanogit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFileWriters(t *testing.T) {
	t.Parallel()

	openRoot := func(t *testing.T) (*os.Root, string) {
		t.Helper()
		dest := t.TempDir()
		root, err := os.OpenRoot(dest)
		require.NoError(t, err)
		t.Cleanup(func() { _ = root.Close() })
		return root, dest
	}

	t.Run("writes every file and reads blobs back", func(t *testing.T) {
		t.Parallel()
		root, dest := openRoot(t)
		writers := newFileWriters(context.Background(), root, 4)

		for i := range 200 {
			key := fmt.Sprintf("blob-%d", i)
			require.NoError(t, writers.write(key, fmt.Sprintf("dir%d/sub/file%d", i%7, i), []byte(key)))
			data, ok := writers.read(key)
			require.True(t, ok)
			require.Equal(t, key, string(data))
		}
		require.NoError(t, writers.write("top", "top-level", []byte("top")))
		require.NoError(t, writers.wait())

		got, err := os.ReadFile(filepath.Join(dest, "dir3", "sub", "file3"))
		require.NoError(t, err)
		require.Equal(t, "blob-3", string(got))
		data, ok := writers.read("blob-199")
		require.True(t, ok)
		require.Equal(t, "blob-199", string(data))
		_, ok = writers.read("never-written")
		require.False(t, ok)
	})

	t.Run("reports a failed write", func(t *testing.T) {
		t.Parallel()
		root, _ := openRoot(t)
		writers := newFileWriters(context.Background(), root, 1)

		require.NoError(t, writers.write("a", "blocker", []byte("file")))
		_ = writers.write("b", "blocker/child", []byte("cannot be created under a file"))
		require.Error(t, writers.wait())
	})
}
