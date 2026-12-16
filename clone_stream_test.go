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

func newTestCloneStream(t *testing.T, dest string, commitHash hash.Hash) *cloneStream {
	t.Helper()
	require.NoError(t, os.MkdirAll(dest, 0o755))
	root, err := os.OpenRoot(dest)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	return newCloneStream(context.Background(), &httpClient{}, root, commitHash, 2)
}

func TestCloneStream(t *testing.T) {
	t.Parallel()

	var (
		commitHash = hash.MustFromHex("1111111111111111111111111111111111111111")
		rootHash   = hash.MustFromHex("2222222222222222222222222222222222222222")
		srcHash    = hash.MustFromHex("3333333333333333333333333333333333333333")
		dotGitHash = hash.MustFromHex("4444444444444444444444444444444444444444")
		readme     = hash.MustFromHex("5555555555555555555555555555555555555555")
		shared     = hash.MustFromHex("6666666666666666666666666666666666666666")
		orphan     = hash.MustFromHex("7777777777777777777777777777777777777777")
	)
	id := &protocol.Identity{Name: "t", Email: "t@example.com", Timezone: "+0000"}
	commit := &protocol.PackfileObject{Hash: commitHash, Type: protocol.ObjectTypeCommit,
		Commit: &protocol.PackfileCommit{Tree: rootHash, Author: id, Committer: id}}
	rootTree := &protocol.PackfileObject{Hash: rootHash, Type: protocol.ObjectTypeTree, Tree: []protocol.PackfileTreeEntry{
		{FileName: "README.md", FileMode: 0o100644, Hash: readme.String()},
		{FileName: "LICENSE", FileMode: 0o100644, Hash: shared.String()},
		{FileName: "../escape", FileMode: 0o100644, Hash: shared.String()},
		{FileName: ".git", FileMode: 0o40000, Hash: dotGitHash.String()},
		{FileName: "src", FileMode: 0o40000, Hash: srcHash.String()},
	}}
	srcTree := &protocol.PackfileObject{Hash: srcHash, Type: protocol.ObjectTypeTree, Tree: []protocol.PackfileTreeEntry{
		{FileName: "COPY", FileMode: 0o100644, Hash: shared.String()},
	}}
	dotGitTree := &protocol.PackfileObject{Hash: dotGitHash, Type: protocol.ObjectTypeTree, Tree: []protocol.PackfileTreeEntry{
		{FileName: "config", FileMode: 0o100644, Hash: shared.String()},
	}}
	blob := func(h hash.Hash, content string) *protocol.PackfileObject {
		return &protocol.PackfileObject{Hash: h, Type: protocol.ObjectTypeBlob, Data: []byte(content)}
	}

	tests := []struct {
		name    string
		objects []*protocol.PackfileObject
	}{
		{
			name:    "trees before blobs",
			objects: []*protocol.PackfileObject{commit, rootTree, srcTree, dotGitTree, blob(readme, "readme"), blob(shared, "shared"), blob(orphan, "orphan")},
		},
		{
			name:    "blobs before the last tree",
			objects: []*protocol.PackfileObject{commit, rootTree, blob(readme, "readme"), blob(shared, "shared"), srcTree, blob(orphan, "orphan"), dotGitTree},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			parent := t.TempDir()
			dest := filepath.Join(parent, "dest")
			stream := newTestCloneStream(t, dest, commitHash)

			for _, obj := range tt.objects {
				require.NoError(t, stream.Object(obj))
			}
			require.NoError(t, stream.finish())

			for path, want := range map[string]string{"README.md": "readme", "LICENSE": "shared", "src/COPY": "shared"} {
				got, err := os.ReadFile(filepath.Join(dest, filepath.FromSlash(path)))
				require.NoError(t, err, path)
				require.Equal(t, want, string(got), path)
			}
			require.NoFileExists(t, filepath.Join(parent, "escape"))
			require.NoDirExists(t, filepath.Join(dest, ".git"))
			require.Equal(t, []string{"../escape", ".git", ".git/config"}, skippedPaths(t, stream.skipped))

			// A blob already on disk is read back to serve as a delta base.
			base, ok := stream.Base(shared.String())
			require.True(t, ok)
			require.Equal(t, "shared", string(base.Data))
			_, ok = stream.Base(orphan.String())
			require.True(t, ok, "a blob no path uses is still kept as a possible delta base")
		})
	}
}
