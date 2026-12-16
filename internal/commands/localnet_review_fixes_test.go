package commands_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalnetResetIgnoresDownFailureWithoutRebuild(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	assertExitCode(t, env.Invoke("", "localnet", "start"), 0)
	env.MockRunningLocalnet("sandbox")
	env.Proc.BadExit("docker compose down")
	assertExitCode(t, env.Invoke("", "localnet", "reset"), 0)
	assertRan(t, env, "docker compose up --detach --quiet-pull --wait", true)
}

func TestLocalnetSameNameInAnotherDirectoryUsesSeparateProject(t *testing.T) {
	env := setupLocalnet(t)
	env.MockHealthSuccess()
	env.MockRunningLocalnet("sandbox")
	customDir := t.TempDir()
	assertExitCode(t, env.Invoke("", "localnet", "start", "--config-dir", customDir, "--force"), 0)
	// The default LocalNet uses the same ports, so it is stopped first.
	assertRan(t, env, "docker compose stop", true)
	compose := env.ReadFile(filepath.Join(customDir, "sandbox", "docker-compose.yml"))
	if strings.Contains(compose, `name: "algorand_sandbox"`+"\n") {
		t.Errorf("LocalNet in another directory reuses the default project name:\n%s", compose)
	}
	assertContains(t, compose, `name: "algorand_sandbox_`)
}

func TestLocalnetSourceTagStableAcrossSymlinkedConfigDir(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config-dir", link, "--config", path), 0)
	builds := sourceBuilds(env)
	if len(builds) != 1 {
		t.Fatalf("expected one source build, got %d", len(builds))
	}
	tag := buildArg(t, builds[0], "--tag")
	compose := env.ReadFile(filepath.Join(real, "sandbox_foo", "docker-compose.yml"))
	assertContains(t, compose, "image: "+tag+"\n")
}
