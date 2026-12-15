package conf_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/conf"
)

func TestAppConfigDirMigratesLegacyConfig(t *testing.T) {
	configHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", configHome)
	t.Setenv("APPDATA", configHome)

	legacyDir := filepath.Join(configHome, "algokit")
	legacySandbox := filepath.Join(legacyDir, "sandbox")
	if err := os.MkdirAll(legacySandbox, 0o755); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(legacyDir, "active-container-engine"): "podman",
		filepath.Join(legacySandbox, "docker-compose.yml"):  "custom-compose",
	} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	newDir := conf.AppConfigDir()
	if filepath.Base(newDir) != "algorand" {
		t.Fatalf("AppConfigDir() = %q, want directory named algorand", newDir)
	}
	if got, err := os.ReadFile(filepath.Join(newDir, "active-container-engine")); err != nil || string(got) != "podman" {
		t.Errorf("migrated active-container-engine = %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(newDir, "sandbox", "docker-compose.yml")); err != nil || string(got) != "custom-compose" {
		t.Errorf("migrated docker-compose.yml = %q, %v", got, err)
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
