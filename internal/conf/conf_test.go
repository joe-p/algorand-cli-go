package conf_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/conf"
)

func TestAppConfigDirDoesNotCopyLegacyConfig(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("APPDATA", configHome)

	legacyDir := filepath.Join(configHome, "algokit")
	if err := os.MkdirAll(filepath.Join(legacyDir, "sandbox"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "active-container-engine"), []byte("podman"), 0o644); err != nil {
		t.Fatal(err)
	}

	newDir := conf.AppConfigDir()
	if filepath.Base(newDir) != "algorand" {
		t.Fatalf("AppConfigDir() = %q, want directory named algorand", newDir)
	}
	if _, err := os.Stat(filepath.Join(newDir, "active-container-engine")); !os.IsNotExist(err) {
		t.Errorf("legacy config should not be copied to %s: %v", newDir, err)
	}
	if _, err := os.Stat(filepath.Join(legacyDir, "active-container-engine")); err != nil {
		t.Errorf("legacy config directory should be left untouched: %v", err)
	}
}

func TestAppConfigDirDoesNotOverwriteExistingConfig(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("APPDATA", configHome)

	legacyDir := filepath.Join(configHome, "algokit")
	newDir := filepath.Join(configHome, "algorand")
	for _, dir := range []string{legacyDir, newDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(legacyDir, "active-container-engine"), []byte("podman"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(newDir, "active-container-engine"), []byte("docker"), 0o644); err != nil {
		t.Fatal(err)
	}

	gotDir := conf.AppConfigDir()
	if got, err := os.ReadFile(filepath.Join(gotDir, "active-container-engine")); err != nil || string(got) != "docker" {
		t.Errorf("existing active-container-engine = %q, %v", got, err)
	}
}
