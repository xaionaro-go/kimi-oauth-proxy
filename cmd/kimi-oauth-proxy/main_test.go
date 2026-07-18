package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveKimiCodeHomeFromEnv(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("KIMI_CODE_HOME", tmp)

	home, err := resolveKimiCodeHome()
	require.NoError(t, err)
	assert.Equal(t, tmp, home)
}

func TestResolveKimiCodeHomeDefault(t *testing.T) {
	t.Setenv("KIMI_CODE_HOME", "")

	home, err := resolveKimiCodeHome()
	require.NoError(t, err)
	userHome, err := os.UserHomeDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(userHome, ".kimi-code"), home)
}

func TestResolveOAuthHostPrecedence(t *testing.T) {
	t.Setenv("KIMI_CODE_OAUTH_HOST", "https://oauth-host-override.example")
	t.Setenv("KIMI_OAUTH_HOST", "https://oauth-host-fallback.example")
	assert.Equal(t, "https://oauth-host-override.example", resolveOAuthHost())

	t.Setenv("KIMI_CODE_OAUTH_HOST", "")
	assert.Equal(t, "https://oauth-host-fallback.example", resolveOAuthHost())

	t.Setenv("KIMI_OAUTH_HOST", "")
	assert.Equal(t, defaultOAuthHost, resolveOAuthHost())
}
