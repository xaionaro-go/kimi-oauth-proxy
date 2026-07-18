package oauth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/facebookincubator/go-belt/tool/logger"
)

// FileTokenStorage persists tokens as <dir>/<name>.json with mode 0600
// (parent dir 0700), mirroring the TS FileTokenStorage. Writes go to a
// temporary file, are fsynced, and then renamed, so a concurrent reader
// never observes a partial file.
type FileTokenStorage struct {
	dir string
}

func NewFileTokenStorage(dir string) *FileTokenStorage {
	return &FileTokenStorage{dir: dir}
}

func (s *FileTokenStorage) pathFor(name string) (string, error) {
	// Guard against path traversal: the provider name must not escape
	// the credentials directory.
	if filepath.Base(name) != name || name == "" || name[0] == '.' {
		return "", fmt.Errorf("invalid token name: %q", name)
	}
	return filepath.Join(s.dir, name+".json"), nil
}

// Load returns (nil, nil) when the file is missing or undecodable: both
// are treated as "no token stored", mirroring the TS storage, which
// never throws from load.
func (s *FileTokenStorage) Load(
	ctx context.Context,
	name string,
) (*TokenInfo, error) {
	path, err := s.pathFor(name)
	if err != nil {
		return nil, err
	}

	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	default:
		// Unreadable for a reason other than absence (permissions, I/O):
		// still report "missing" like the TS client, but keep it visible.
		logger.Warnf(ctx, "cannot read token file %q, treating as missing: %v", path, err)
		return nil, nil
	}

	var token TokenInfo
	if err := json.Unmarshal(raw, &token); err != nil {
		logger.Warnf(ctx, "cannot parse token file %q, treating as missing: %v", path, err)
		return nil, nil
	}
	return &token, nil
}

// Save writes the token atomically: tmp file -> fsync -> rename.
func (s *FileTokenStorage) Save(
	ctx context.Context,
	name string,
	token TokenInfo,
) error {
	logger.Tracef(ctx, "Save")
	defer func() { logger.Tracef(ctx, "/Save") }()

	path, err := s.pathFor(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("cannot create credentials dir %q: %w", s.dir, err)
	}
	// MkdirAll's mode only applies to newly created dirs; tighten an
	// existing dir too. Best-effort like the TS client: a filesystem
	// that refuses chmod must not break saving.
	if err := os.Chmod(s.dir, 0o700); err != nil {
		logger.Warnf(ctx, "cannot tighten permissions of %q to 0700: %v", s.dir, err)
	}

	data, err := json.MarshalIndent(token, "", "  ")
	if err != nil {
		return fmt.Errorf("cannot encode token: %w", err)
	}
	data = append(data, '\n')

	var randSuffix [4]byte
	if _, err := rand.Read(randSuffix[:]); err != nil {
		return fmt.Errorf("cannot draw randomness for the tmp file name: %w", err)
	}
	tmpPath := fmt.Sprintf("%s.tmp.%d.%s", path, os.Getpid(), hex.EncodeToString(randSuffix[:]))

	tmp, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("cannot create tmp token file %q: %w", tmpPath, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cannot write tmp token file %q: %w", tmpPath, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cannot fsync tmp token file %q: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cannot close tmp token file %q: %w", tmpPath, err)
	}
	// Chmod again in case umask stripped bits during open.
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cannot tighten permissions of %q to 0600: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("cannot rename %q to %q: %w", tmpPath, path, err)
	}
	return nil
}
