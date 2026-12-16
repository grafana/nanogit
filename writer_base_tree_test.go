package nanogit

import (
	"crypto"
	"testing"

	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/hash"
	"github.com/stretchr/testify/require"
)

func TestVerifyBaseTree(t *testing.T) {
	blob := func(content string) hash.Hash {
		h, err := protocol.Object(crypto.SHA1, protocol.ObjectTypeBlob, []byte(content))
		require.NoError(t, err)
		return h
	}
	treeHash := func(entries ...protocol.PackfileTreeEntry) hash.Hash {
		obj, err := protocol.BuildTreeObject(crypto.SHA1, entries)
		require.NoError(t, err)
		return obj.Hash
	}

	readme, main, gitlink := blob("readme"), blob("main"), blob("stands in for a commit")
	src := treeHash(protocol.PackfileTreeEntry{FileMode: 0o100644, FileName: "main.go", Hash: main.String()})
	root := treeHash(
		protocol.PackfileTreeEntry{FileMode: 0o100644, FileName: "README.md", Hash: readme.String()},
		protocol.PackfileTreeEntry{FileMode: 0o40000, FileName: "src", Hash: src.String()},
	)
	rootWithSubmodule := treeHash(
		protocol.PackfileTreeEntry{FileMode: 0o100644, FileName: "README.md", Hash: readme.String()},
		protocol.PackfileTreeEntry{FileMode: 0o40000, FileName: "src", Hash: src.String()},
		protocol.PackfileTreeEntry{FileMode: 0o160000, FileName: "vendored", Hash: gitlink.String()},
	)

	readmeEntry := FlatTreeEntry{Name: "README.md", Path: "README.md", Mode: 0o100644, Hash: readme, Type: protocol.ObjectTypeBlob}
	srcEntry := FlatTreeEntry{Name: "src", Path: "src", Mode: 0o40000, Hash: src, Type: protocol.ObjectTypeTree}
	mainEntry := FlatTreeEntry{Name: "main.go", Path: "src/main.go", Mode: 0o100644, Hash: main, Type: protocol.ObjectTypeBlob}
	submodule := FlatTreeEntry{Name: "vendored", Path: "vendored", Mode: 0o160000, Hash: gitlink, Type: protocol.ObjectTypeCommit}

	tests := []struct {
		name    string
		tree    *FlatTree
		root    hash.Hash
		wantErr bool
	}{
		{name: "complete tree", tree: &FlatTree{Entries: []FlatTreeEntry{readmeEntry, srcEntry, mainEntry}}, root: root},
		{name: "tree of another commit", tree: &FlatTree{Entries: []FlatTreeEntry{readmeEntry, srcEntry, mainEntry}}, root: rootWithSubmodule, wantErr: true},
		{name: "filtered to a subdirectory", tree: &FlatTree{Entries: []FlatTreeEntry{srcEntry, mainEntry}}, root: root, wantErr: true},
		{name: "directory listed without its files", tree: &FlatTree{Entries: []FlatTreeEntry{readmeEntry, srcEntry}}, root: root, wantErr: true},
		{name: "submodule carried", tree: &FlatTree{Entries: []FlatTreeEntry{readmeEntry, srcEntry, mainEntry}, submodules: []FlatTreeEntry{submodule}}, root: rootWithSubmodule},
		{name: "submodule lost", tree: &FlatTree{Entries: []FlatTreeEntry{readmeEntry, srcEntry, mainEntry}}, root: rootWithSubmodule, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := verifyBaseTree(tt.tree, tt.root)
			if tt.wantErr {
				require.ErrorIs(t, err, ErrBaseTreeMismatch)
				return
			}
			require.NoError(t, err)
		})
	}
}
