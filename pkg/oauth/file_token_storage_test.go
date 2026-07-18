package oauth

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testToken() TokenInfo {
	return TokenInfo{
		AccessToken:  "fake-access-token",
		RefreshToken: "fake-refresh-token",
		ExpiresAt:    1_700_000_000,
		Scope:        "kimi-code",
		TokenType:    "Bearer",
		ExpiresIn:    900,
	}
}

func TestFileTokenStorageRoundtrip(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "credentials")
	storage := NewFileTokenStorage(dir)

	require.NoError(t, storage.Save(ctx, "kimi-code", testToken()))

	loaded, err := storage.Load(ctx, "kimi-code")
	require.NoError(t, err)
	require.NotNil(t, loaded)
	assert.Equal(t, testToken(), *loaded)

	// Wire format: snake_case keys, matching the TS client.
	raw, err := os.ReadFile(filepath.Join(dir, "kimi-code.json"))
	require.NoError(t, err)
	var wire map[string]any
	require.NoError(t, json.Unmarshal(raw, &wire))
	for _, key := range []string{"access_token", "refresh_token", "expires_at", "scope", "token_type", "expires_in"} {
		assert.Contains(t, wire, key)
	}

	// File mode 0600, dir mode 0700.
	fileInfo, err := os.Stat(filepath.Join(dir, "kimi-code.json"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())
	dirInfo, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
}

func TestFileTokenStorageLoadMissing(t *testing.T) {
	ctx := context.Background()
	storage := NewFileTokenStorage(t.TempDir())

	loaded, err := storage.Load(ctx, "kimi-code")
	require.NoError(t, err)
	assert.Nil(t, loaded)
}

func TestFileTokenStorageLoadCorrupt(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storage := NewFileTokenStorage(dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "kimi-code.json"), []byte("{not json"), 0o600))

	loaded, err := storage.Load(ctx, "kimi-code")
	require.NoError(t, err)
	assert.Nil(t, loaded)
}

func TestFileTokenStorageLoadWrongShape(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	storage := NewFileTokenStorage(dir)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "kimi-code.json"), []byte(`["not","an","object"]`), 0o600))

	loaded, err := storage.Load(ctx, "kimi-code")
	require.NoError(t, err)
	assert.Nil(t, loaded)
}

func TestFileTokenStorageRejectsPathTraversal(t *testing.T) {
	ctx := context.Background()
	storage := NewFileTokenStorage(t.TempDir())

	_, err := storage.Load(ctx, "../escape")
	require.Error(t, err)
	require.Error(t, storage.Save(ctx, "../escape", testToken()))
}
