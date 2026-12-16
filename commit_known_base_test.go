package nanogit

import (
	"context"
	"testing"

	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/hash"
	"github.com/stretchr/testify/require"
)

func TestListOnTopOfKnownTree(t *testing.T) {
	var (
		readme   = hash.MustFromHex("1111111111111111111111111111111111111111")
		oldFile  = hash.MustFromHex("2222222222222222222222222222222222222222")
		newFile  = hash.MustFromHex("3333333333333333333333333333333333333333")
		libFile  = hash.MustFromHex("4444444444444444444444444444444444444444")
		libTree  = hash.MustFromHex("5555555555555555555555555555555555555555")
		oldSrc   = hash.MustFromHex("6666666666666666666666666666666666666666")
		newSrc   = hash.MustFromHex("7777777777777777777777777777777777777777")
		oldRoot  = hash.MustFromHex("8888888888888888888888888888888888888888")
		newRoot  = hash.MustFromHex("9999999999999999999999999999999999999999")
		blobMode = uint32(0o100644)
		treeMode = uint32(0o40000)
	)
	base := &FlatTree{Hash: oldRoot, Entries: []FlatTreeEntry{
		{Name: "README.md", Path: "README.md", Mode: blobMode, Hash: readme, Type: protocol.ObjectTypeBlob},
		{Name: "src", Path: "src", Mode: treeMode, Hash: oldSrc, Type: protocol.ObjectTypeTree},
		{Name: "a.go", Path: "src/a.go", Mode: blobMode, Hash: oldFile, Type: protocol.ObjectTypeBlob},
		{Name: "lib", Path: "src/lib", Mode: treeMode, Hash: libTree, Type: protocol.ObjectTypeTree},
		{Name: "x.go", Path: "src/lib/x.go", Mode: blobMode, Hash: libFile, Type: protocol.ObjectTypeBlob},
	}}
	// The server sends only the trees the head commit changed: the root and
	// src. The lib tree is unchanged, and is also added again under "moved".
	fetched := map[string]*protocol.PackfileObject{
		newRoot.String(): {Hash: newRoot, Type: protocol.ObjectTypeTree, Tree: []protocol.PackfileTreeEntry{
			{FileName: "README.md", FileMode: 0o100644, Hash: readme.String()},
			{FileName: "moved", FileMode: 0o40000, Hash: libTree.String()},
			{FileName: "src", FileMode: 0o40000, Hash: newSrc.String()},
		}},
		newSrc.String(): {Hash: newSrc, Type: protocol.ObjectTypeTree, Tree: []protocol.PackfileTreeEntry{
			{FileName: "a.go", FileMode: 0o100644, Hash: newFile.String()},
			{FileName: "lib", FileMode: 0o40000, Hash: libTree.String()},
		}},
	}

	c := &httpClient{}
	head := &FlatTree{Hash: newRoot}
	require.NoError(t, c.listOnTopOf(context.Background(), fetched, indexKnownTree(base), newRoot, "", true, head))

	changes := c.compareTrees(base, head, defaultCompareCommitsOptions())
	got := make([]string, len(changes))
	for i, change := range changes {
		got[i] = string(change.Status) + " " + change.Path
	}
	require.Equal(t, []string{"A moved", "A moved/x.go", "M src/a.go"}, got)

	t.Run("identical root", func(t *testing.T) {
		same := &FlatTree{Hash: oldRoot}
		require.NoError(t, c.listOnTopOf(context.Background(), nil, indexKnownTree(base), oldRoot, "", true, same))
		require.Empty(t, c.compareTrees(base, same, defaultCompareCommitsOptions()))
	})
}
