package loopy

import (
	"os"
	"path/filepath"
)

// ConfigDir is the loopy config directory: $LOOPY_CONFIG_DIR, else $XDG_CONFIG_HOME/loopy,
// else ~/.config/loopy.
func ConfigDir() string {
	if dir := os.Getenv("LOOPY_CONFIG_DIR"); dir != "" {
		return dir
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		h, _ := os.UserHomeDir()
		base = filepath.Join(h, ".config")
	}
	return filepath.Join(base, "loopy")
}

// SessionsDir is where sessions live: <config>/sessions.
func SessionsDir() string { return filepath.Join(ConfigDir(), "sessions") }

// RuntimeConfigPath is <config>/runtime.json.
func RuntimeConfigPath() string { return filepath.Join(ConfigDir(), "runtime.json") }
