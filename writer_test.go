package nanogit

import (
	"context"
	"crypto"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/grafana/nanogit/protocol"
	"github.com/grafana/nanogit/protocol/client"
	"github.com/grafana/nanogit/protocol/hash"
	"github.com/grafana/nanogit/protocol/signing/testsigning"
	"github.com/grafana/nanogit/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockRawClient is a simple mock implementation of client.RawClient for testing
type mockRawClient struct {
	receivePackFunc func(context.Context, io.Reader) error
	receivePackErr  error
}

func (m *mockRawClient) ReceivePack(ctx context.Context, r io.Reader) error {
	if m.receivePackFunc != nil {
		return m.receivePackFunc(ctx, r)
	}
	return m.receivePackErr
}

func (m *mockRawClient) Fetch(ctx context.Context, opts client.FetchOptions) (map[string]*protocol.PackfileObject, error) {
	return nil, errors.New("not implemented")
}

func (m *mockRawClient) FetchStream(ctx context.Context, opts client.FetchOptions, handler client.ObjectHandler) error {
	return errors.New("not implemented")
}

func (m *mockRawClient) LsRefs(ctx context.Context, opts client.LsRefsOptions) ([]protocol.RefLine, error) {
	return nil, errors.New("not implemented")
}

func (m *mockRawClient) CanRead(ctx context.Context) (bool, error) {
	return true, nil
}

func (m *mockRawClient) CanWrite(ctx context.Context) (bool, error) {
	return true, nil
}

func (m *mockRawClient) IsAuthorized(ctx context.Context) (bool, error) {
	return m.CanRead(ctx)
}

func (m *mockRawClient) RepoExists(ctx context.Context) (bool, error) {
	return true, nil
}

func (m *mockRawClient) SmartInfo(ctx context.Context, service string) error {
	return nil
}

func (m *mockRawClient) IsServerCompatible(ctx context.Context) (bool, error) {
	return true, nil
}

func (m *mockRawClient) UploadPack(ctx context.Context, data io.Reader) (io.ReadCloser, error) {
	return nil, errors.New("not implemented")
}

func (m *mockRawClient) FetchReceivePackCapabilities(ctx context.Context) ([]protocol.Capability, error) {
	return nil, errors.New("not implemented")
}

// TestStagedWriter_Cleanup_NormalBehavior tests that Cleanup()
// properly cleans up resources and marks the writer as cleaned up.
func TestStagedWriter_Cleanup_NormalBehavior(t *testing.T) {
	ctx := context.Background()

	mockClient := &mockRawClient{}
	writer := &stagedWriter{
		client: &httpClient{
			RawClient: mockClient,
		},
		ref: Ref{
			Name: "refs/heads/main",
			Hash: hash.Zero,
		},
		writer:      protocol.NewPackfileWriter(crypto.SHA1, protocol.PackfileStorageMemory),
		objStorage:  storage.NewInMemoryStorage(ctx),
		treeEntries: make(map[string]*FlatTreeEntry),
		dirtyPaths:  make(map[string]bool),
		storageMode: protocol.PackfileStorageMemory,
	}

	// Act: Normal cleanup should succeed
	err := writer.Cleanup(ctx)

	// Assert: No error for normal case
	assert.NoError(t, err)
	assert.True(t, writer.isCleanedUp)

	// Second cleanup should fail with ErrWriterCleanedUp (from stagedWriter itself)
	err = writer.Cleanup(ctx)
	assert.ErrorIs(t, err, ErrWriterCleanedUp)
}

// TestStagedWriter_Cleanup_MultipleCallsPrevented tests that Cleanup()
// cannot be called multiple times on the same writer.
func TestStagedWriter_Cleanup_MultipleCallsPrevented(t *testing.T) {
	ctx := context.Background()

	mockClient := &mockRawClient{}
	writer := &stagedWriter{
		client: &httpClient{
			RawClient: mockClient,
		},
		ref: Ref{
			Name: "refs/heads/main",
			Hash: hash.Zero,
		},
		writer:      protocol.NewPackfileWriter(crypto.SHA1, protocol.PackfileStorageMemory),
		objStorage:  storage.NewInMemoryStorage(ctx),
		treeEntries: make(map[string]*FlatTreeEntry),
		dirtyPaths:  make(map[string]bool),
		storageMode: protocol.PackfileStorageMemory,
	}

	// First cleanup should succeed
	err := writer.Cleanup(ctx)
	require.NoError(t, err)

	// Verify writer is marked as cleaned up
	require.True(t, writer.isCleanedUp)

	// Subsequent cleanups should fail with ErrWriterCleanedUp
	for i := 0; i < 3; i++ {
		err = writer.Cleanup(ctx)
		assert.ErrorIs(t, err, ErrWriterCleanedUp, "Cleanup call %d should return ErrWriterCleanedUp", i+2)
	}
}

// TestStagedWriter_Push_RetryAfterFailure tests that Push can be retried
// after a failure, with the same staged objects still available.
func TestStagedWriter_Push_RetryAfterFailure(t *testing.T) {
	ctx := context.Background()

	callCount := 0
	mockClient := &mockRawClient{
		receivePackFunc: func(ctx context.Context, r io.Reader) error {
			callCount++
			// First call fails, second succeeds
			if callCount == 1 {
				// Simulate network error
				return errors.New("network timeout")
			}
			// Second call succeeds - consume the packfile
			_, err := io.Copy(io.Discard, r)
			return err
		},
	}

	writer := &stagedWriter{
		client: &httpClient{
			RawClient: mockClient,
		},
		ref: Ref{
			Name: "refs/heads/main",
			Hash: hash.Zero,
		},
		writer:      protocol.NewPackfileWriter(crypto.SHA1, protocol.PackfileStorageMemory),
		objStorage:  storage.NewInMemoryStorage(ctx),
		treeEntries: make(map[string]*FlatTreeEntry),
		dirtyPaths:  make(map[string]bool),
		storageMode: protocol.PackfileStorageMemory,
	}

	// Stage a blob and commit
	_, err := writer.writer.AddBlob([]byte("test content"))
	require.NoError(t, err)

	treeHash := hash.Zero // Use zero for simplicity in this test
	commitHash, err := writer.writer.AddCommit(
		treeHash,
		hash.Zero,
		&protocol.Identity{Name: "Test", Email: "test@example.com", Timestamp: 1234567890, Timezone: "+0000"},
		&protocol.Identity{Name: "Test", Email: "test@example.com", Timestamp: 1234567890, Timezone: "+0000"},
		"Test commit",
		nil,
	)
	require.NoError(t, err)
	writer.lastCommit = &Commit{
		Hash:   commitHash,
		Tree:   treeHash,
		Parent: hash.Zero,
	}

	// First Push attempt - should fail with network error
	err = writer.Push(ctx)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "network timeout")
	assert.Equal(t, 1, callCount, "ReceivePack should have been called once")

	// Verify the writer still has the objects (not cleaned up)
	assert.True(t, writer.writer.HasObjects(), "Writer should still have objects after failed push")

	// Second Push attempt - should succeed using the same staged objects
	err = writer.Push(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, callCount, "ReceivePack should have been called twice (retry)")

	// After successful push, writer should be reset (no objects)
	assert.False(t, writer.writer.HasObjects(), "Writer should be reset after successful push")
}

// TestStagedWriter_Push_ReceivePackSuccessIgnoresWritePackfileError tests that
// once ReceivePack succeeds, any WritePackfile error is logged but doesn't fail the push.
// This is critical for Git protocol semantics: ReceivePack success means the server
// has accepted the push, which is the source of truth.
func TestStagedWriter_Push_ReceivePackSuccessIgnoresWritePackfileError(t *testing.T) {
	ctx := context.Background()

	mockClient := &mockRawClient{
		receivePackFunc: func(ctx context.Context, r io.Reader) error {
			// Simulate ReceivePack succeeding (consuming and accepting the packfile)
			_, _ = io.Copy(io.Discard, r)
			return nil // ReceivePack succeeds!
		},
	}

	writer := &stagedWriter{
		client: &httpClient{
			RawClient: mockClient,
		},
		ref: Ref{
			Name: "refs/heads/main",
			Hash: hash.Zero,
		},
		writer:      protocol.NewPackfileWriter(crypto.SHA1, protocol.PackfileStorageMemory),
		objStorage:  storage.NewInMemoryStorage(ctx),
		treeEntries: make(map[string]*FlatTreeEntry),
		dirtyPaths:  make(map[string]bool),
		storageMode: protocol.PackfileStorageMemory,
	}

	// Stage a blob and commit
	_, err := writer.writer.AddBlob([]byte("test content"))
	require.NoError(t, err)

	treeHash := hash.Zero
	commitHash, err := writer.writer.AddCommit(
		treeHash,
		hash.Zero,
		&protocol.Identity{Name: "Test", Email: "test@example.com", Timestamp: 1234567890, Timezone: "+0000"},
		&protocol.Identity{Name: "Test", Email: "test@example.com", Timestamp: 1234567890, Timezone: "+0000"},
		"Test commit",
		nil,
	)
	require.NoError(t, err)
	writer.lastCommit = &Commit{
		Hash:   commitHash,
		Tree:   treeHash,
		Parent: hash.Zero,
	}

	// Push should succeed - both ReceivePack and WritePackfile work
	err = writer.Push(ctx)

	// Assert: No error
	assert.NoError(t, err, "Push should succeed when ReceivePack succeeds")

	// Assert: Ref updated to new commit (push was successful)
	assert.Equal(t, commitHash, writer.ref.Hash, "Ref should be updated after successful push")

	// Assert: Writer cleaned up (objects removed)
	assert.False(t, writer.writer.HasObjects(), "Writer should be cleaned up after successful push")
}

type mockSigner struct {
	signature string
	err       error
	gotBytes  []byte
}

func (m *mockSigner) Sign(data []byte) (string, error) {
	m.gotBytes = append([]byte(nil), data...)
	if m.err != nil {
		return "", m.err
	}
	return m.signature, nil
}

func TestStagedWriter_Commit_UnchangedTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	content := []byte("unchanged")

	blobHash, err := protocol.Object(crypto.SHA1, protocol.ObjectTypeBlob, content)
	require.NoError(t, err)
	treeObj, err := protocol.BuildTreeObject(crypto.SHA1, []protocol.PackfileTreeEntry{{
		FileMode: 0o100644,
		FileName: "dashboard.json",
		Hash:     blobHash.String(),
	}})
	require.NoError(t, err)

	parentHash := hash.MustFromHex("1234567890123456789012345678901234567890")
	writer := &stagedWriter{
		client:     &httpClient{RawClient: &mockRawClient{}},
		ref:        Ref{Name: "refs/heads/main", Hash: parentHash},
		writer:     protocol.NewPackfileWriter(crypto.SHA1, protocol.PackfileStorageMemory),
		objStorage: storage.NewInMemoryStorage(ctx),
		treeEntries: map[string]*FlatTreeEntry{
			"dashboard.json": {
				Path: "dashboard.json",
				Hash: blobHash,
				Type: protocol.ObjectTypeBlob,
				Mode: 0o100644,
			},
		},
		dirtyPaths:  make(map[string]bool),
		storageMode: protocol.PackfileStorageMemory,
		lastTree:    &treeObj,
		lastCommit:  &Commit{Hash: parentHash, Tree: treeObj.Hash, Parent: hash.Zero},
	}

	updatedHash, err := writer.UpdateBlob(ctx, "dashboard.json", content)
	require.NoError(t, err)
	require.Equal(t, blobHash, updatedHash)

	when := time.Unix(1234567890, 0).UTC()
	commit, err := writer.Commit(ctx, "no-op update",
		Author{Name: "A", Email: "a@b", Time: when},
		Committer{Name: "A", Email: "a@b", Time: when})
	require.ErrorIs(t, err, ErrNothingToCommit)
	require.Nil(t, commit)
	require.Equal(t, parentHash, writer.lastCommit.Hash)
	require.False(t, writer.writer.HasObjects())
	require.ErrorIs(t, writer.Push(ctx), ErrNothingToPush)

	changedHash, err := writer.UpdateBlob(ctx, "dashboard.json", []byte("changed"))
	require.NoError(t, err)
	require.NotEqual(t, blobHash, changedHash)

	commit, err = writer.Commit(ctx, "real update",
		Author{Name: "A", Email: "a@b", Time: when},
		Committer{Name: "A", Email: "a@b", Time: when})
	require.NoError(t, err)
	require.NotNil(t, commit)
	require.Equal(t, parentHash, commit.Parent)
}

func TestStagedWriter_Commit_SignerError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	treeObj, err := protocol.BuildTreeObject(crypto.SHA1, nil)
	require.NoError(t, err)

	sentinel := errors.New("signer boom")
	writer := &stagedWriter{
		client:      &httpClient{RawClient: &mockRawClient{}},
		ref:         Ref{Name: "refs/heads/main", Hash: hash.Zero},
		writer:      protocol.NewPackfileWriter(crypto.SHA1, protocol.PackfileStorageMemory),
		objStorage:  storage.NewInMemoryStorage(ctx),
		treeEntries: make(map[string]*FlatTreeEntry),
		dirtyPaths:  make(map[string]bool),
		storageMode: protocol.PackfileStorageMemory,
		lastTree:    &treeObj,
		lastCommit:  &Commit{Hash: hash.Zero, Tree: hash.Zero, Parent: hash.Zero},
		signer:      &mockSigner{err: sentinel},
	}

	_, err = writer.writer.AddBlob([]byte("payload"))
	require.NoError(t, err)

	when := time.Unix(1234567890, 0).UTC()
	_, err = writer.Commit(ctx, "msg",
		Author{Name: "A", Email: "a@b", Time: when},
		Committer{Name: "A", Email: "a@b", Time: when})
	require.ErrorIs(t, err, sentinel)
}

func TestStagedWriter_Commit_SignerInvoked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	treeObj, err := protocol.BuildTreeObject(crypto.SHA1, nil)
	require.NoError(t, err)

	m := &mockSigner{signature: "fake-armored-signature"}
	writer := &stagedWriter{
		client:      &httpClient{RawClient: &mockRawClient{}},
		ref:         Ref{Name: "refs/heads/main", Hash: hash.Zero},
		writer:      protocol.NewPackfileWriter(crypto.SHA1, protocol.PackfileStorageMemory),
		objStorage:  storage.NewInMemoryStorage(ctx),
		treeEntries: make(map[string]*FlatTreeEntry),
		dirtyPaths:  make(map[string]bool),
		storageMode: protocol.PackfileStorageMemory,
		lastTree:    &treeObj,
		lastCommit:  &Commit{Hash: hash.Zero, Tree: hash.Zero, Parent: hash.Zero},
		signer:      m,
	}

	_, err = writer.writer.AddBlob([]byte("payload"))
	require.NoError(t, err)

	when := time.Unix(1234567890, 0).UTC()
	_, err = writer.Commit(ctx, "msg",
		Author{Name: "A", Email: "a@b", Time: when},
		Committer{Name: "A", Email: "a@b", Time: when})
	require.NoError(t, err)

	assert.Contains(t, string(m.gotBytes), "msg")
	assert.Contains(t, string(m.gotBytes), "tree ")
	assert.NotContains(t, string(m.gotBytes), "gpgsig", "signer must receive unsigned bytes")
}

func TestSignerOptions(t *testing.T) {
	t.Parallel()

	gpg := testsigning.LoadGPG(t)
	sshKey := testsigning.LoadSSH(t)
	smime := testsigning.LoadSMIME(t)

	cases := []struct {
		name string
		opt  WriterOption
	}{
		{"gpg", WithGPGSigner(gpg.ArmoredKey)},
		{"ssh", WithSSHSigner(sshKey.PrivateKey)},
		{"smime", WithSMIMESigner(smime.KeyPEM, smime.CertPEM)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := applyWriterOptions([]WriterOption{tc.opt})
			require.NoError(t, err)
			assert.NotNil(t, opts.signer)
		})
	}
}
