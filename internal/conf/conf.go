// Package conf locates the Algorand config and state directories.
package conf

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	PackageName       = "algorand"
	legacyPackageName = "algokit"
)

// ExpandUser expands a leading `~` to the user's home directory (equivalent to Path.expanduser).
func ExpandUser(p string) string {
	if p != "~" && !strings.HasPrefix(p, "~/") && !(runtime.GOOS == "windows" && strings.HasPrefix(p, `~\`)) {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return p
	}
	return filepath.Join(home, p[1:])
}

func relativeAppPath(baseDir string, migrateLegacy bool) string {
	root := ExpandUser(baseDir)
	if migrateLegacy {
		migrateLegacyConfigDir(root)
	}
	result := filepath.Join(root, PackageName)
	_ = os.MkdirAll(result, 0o755)
	// resolve path in case of UWP sandbox redirection
	if resolved, err := filepath.EvalSymlinks(result); err == nil {
		result = resolved
	}
	if abs, err := filepath.Abs(result); err == nil {
		result = abs
	}
	return result
}

// migrateLegacyConfigDir copies an existing legacy algokit config directory to the new algorand location on first
// use. The legacy directory is left untouched so older tools can continue to use it.
func migrateLegacyConfigDir(root string) {
	newDir := filepath.Join(root, PackageName)
	if _, err := os.Stat(newDir); err == nil {
		return
	}
	legacyDir := filepath.Join(root, legacyPackageName)
	info, err := os.Stat(legacyDir)
	if err != nil || !info.IsDir() {
		return
	}
	tmpDir, err := os.MkdirTemp(root, "."+PackageName+"-config-")
	if err != nil {
		return
	}
	defer os.RemoveAll(tmpDir)
	if err := copyDirContents(legacyDir, tmpDir); err != nil {
		return
	}
	if err := os.Chmod(tmpDir, info.Mode().Perm()); err != nil {
		return
	}
	_ = os.Rename(tmpDir, newDir)
}

func copyDirContents(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.Type()&os.ModeSymlink != 0 {
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode().Perm())
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode().Perm())
	})
}

// lookupEnv returns the named environment variable, or fallback if it's unset or empty (per the XDG spec).
func lookupEnv(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

// AppConfigDir is the application config files location - things that should persist, and potentially follow a user.
func AppConfigDir() string {
	if runtime.GOOS == "windows" {
		return relativeAppPath(lookupEnv("APPDATA", "~/.config"), true)
	}
	return relativeAppPath(lookupEnv("XDG_CONFIG_HOME", "~/.config"), true)
}

// AppStateDir is the application state files location - things the user wouldn't normally interact with directly.
func AppStateDir() string {
	switch runtime.GOOS {
	case "windows":
		return relativeAppPath(lookupEnv("LOCALAPPDATA", "~/.local/state"), false)
	case "darwin":
		return relativeAppPath("~/Library/Application Support", false)
	default:
		return relativeAppPath(lookupEnv("XDG_STATE_HOME", "~/.local/state"), false)
	}
}
