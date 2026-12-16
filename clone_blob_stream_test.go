package nanogit

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/hash"
	"github.com/stretchr/testify/require"
)

func TestBlobStream(t *testing.T) {
	t.Parallel()

	var (
		shared = hash.MustFromHex("1111111111111111111111111111111111111111")
		single = hash.MustFromHex("2222222222222222222222222222222222222222")
		extra  = hash.MustFromHex("3333333333333333333333333333333333333333")
	)
	dest := t.TempDir()
	root, err := os.OpenRoot(dest)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	stream, want := newBlobStream(context.Background(), root, []FlatTreeEntry{
		{Path: "LICENSE", Hash: shared, Type: protocol.ObjectTypeBlob},
		{Path: "src/COPY", Hash: shared, Type: protocol.ObjectTypeBlob},
		{Path: "src/deep/main.go", Hash: single, Type: protocol.ObjectTypeBlob},
	})
	require.Equal(t, []hash.Hash{shared, single}, want)

	require.NoError(t, stream.Object(&protocol.PackfileObject{Hash: shared, Type: protocol.ObjectTypeBlob, Data: []byte("shared")}))
	require.NoError(t, stream.Object(&protocol.PackfileObject{Hash: single, Type: protocol.ObjectTypeBlob, Data: []byte("single")}))
	require.NoError(t, stream.Object(&protocol.PackfileObject{Hash: extra, Type: protocol.ObjectTypeBlob, Data: []byte("extra")}))
	stream.files.close()

	for path, content := range map[string]string{"LICENSE": "shared", "src/COPY": "shared", "src/deep/main.go": "single"} {
		got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(path)))
		require.NoError(t, err)
		require.Equal(t, content, string(got))
	}

	t.Run("a written blob is read back as a delta base", func(t *testing.T) {
		base, ok := stream.Base(single.String())
		require.True(t, ok)
		require.Equal(t, "single", string(base.Data))
	})
	t.Run("a blob nobody asked for is kept as a delta base", func(t *testing.T) {
		base, ok := stream.Base(extra.String())
		require.True(t, ok)
		require.Equal(t, "extra", string(base.Data))
	})
	t.Run("an unknown blob is not a base", func(t *testing.T) {
		_, ok := stream.Base("4444444444444444444444444444444444444444")
		require.False(t, ok)
	})
}
