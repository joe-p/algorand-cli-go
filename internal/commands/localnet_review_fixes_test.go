package commands_test

import (
	"os"
	"path/filepath"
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

func TestLocalnetStartRejectsSameNameInAnotherDirectory(t *testing.T) {
	env := setupLocalnet(t)
	env.MockHealthSuccess()
	env.MockRunningLocalnet("sandbox")
	customDir := t.TempDir()
	result := env.Invoke("", "localnet", "start", "--config-dir", customDir, "--force")
	assertExitCode(t, result, 1)
	assertContains(t, result.Output, "is already running from")
	assertRan(t, env, "docker compose up --detach --quiet-pull --wait", false)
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
