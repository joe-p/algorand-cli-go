package commands_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/sandbox"
	"github.com/joe-p/algorand-cli-go/internal/testsupport"
)

const (
	commitA = "1111111111111111111111111111111111111111"
	commitB = "2222222222222222222222222222222222222222"
)

func buildArg(t *testing.T, call testsupport.Call, flag string) string {
	t.Helper()
	i := slices.Index(call.Command, flag)
	if i < 0 || i+1 >= len(call.Command) {
		t.Fatalf("%s missing from %v", flag, call.Command)
	}
	return call.Command[i+1]
}

// startSource creates a LocalNet named foo with an algod source build of master
// (resolving to commitA) and returns the config path and the image tag built.
func startSource(t *testing.T) (*testsupport.Env, string, string) {
	t.Helper()
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	tag := buildArg(t, sourceBuilds(env)[0], "--tag")
	env.Proc.Calls = nil
	env.ConfirmCalls = nil
	return env, path, tag
}

// moveRemoteRef makes every source ref resolve to commitB.
func moveRemoteRef(env *testsupport.Env) {
	env.Proc.Set("git ls-remote", []string{commitB + "\trefs/heads/master"}, 0)
}

func fooCompose(env *testsupport.Env) string {
	return env.ReadFile(filepath.Join(env.SandboxDir("sandbox_foo"), "docker-compose.yml"))
}

func TestLocalnetSourceRerunSameCommitKeepsNetwork(t *testing.T) {
	env, path, _ := startSource(t)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	if builds := sourceBuilds(env); len(builds) != 0 {
		t.Errorf("unchanged source rebuilt: %v", builds)
	}
	if len(env.ConfirmCalls) != 0 {
		t.Errorf("unchanged source prompted: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", false)
}

func TestLocalnetSourceRerunNewCommitRecreatesNetwork(t *testing.T) {
	env, path, oldTag := startSource(t)
	moveRemoteRef(env)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	if len(env.ConfirmCalls) != 1 || !strings.Contains(env.ConfirmCalls[0].Message, "algod source") {
		t.Fatalf("expected a reset prompt for the new commit: %v", env.ConfirmCalls)
	}
	builds := sourceBuilds(env)
	if len(builds) != 1 {
		t.Fatalf("builds = %v", builds)
	}
	newTag := buildArg(t, builds[0], "--tag")
	if newTag == oldTag {
		t.Fatal("new commit was built under the existing tag")
	}
	assertContains(t, fooCompose(env), "image: "+newTag)
	assertRan(t, env, "docker compose down", true)
	assertRan(t, env, "docker image rm "+oldTag, true)
	commands := env.Proc.Commands()
	if build, down := slices.Index(commands, builds[0].String()), slices.Index(commands, "docker compose down"); build > down {
		t.Errorf("source must be built before stopping LocalNet: %v", commands)
	}
}

func TestLocalnetSourceRerunNewCommitForceSkipsPrompt(t *testing.T) {
	env, path, _ := startSource(t)
	moveRemoteRef(env)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path, "--force"), 0)
	if len(env.ConfirmCalls) != 0 {
		t.Errorf("--force prompted: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", true)
}

func TestLocalnetSourceRerunNewCommitDeclinedChangesNothing(t *testing.T) {
	env, path, oldTag := startSource(t)
	moveRemoteRef(env)
	env.ConfirmAnswer = false
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 1)
	if builds := sourceBuilds(env); len(builds) != 0 {
		t.Errorf("declined change built: %v", builds)
	}
	assertContains(t, fooCompose(env), "image: "+oldTag)
	assertRan(t, env, "docker compose down", false)
}

func TestLocalnetUnresolvedRefKeepsExistingBuild(t *testing.T) {
	env, path, oldTag := startSource(t)
	env.Proc.BadExit("git ls-remote")
	result := env.Invoke("", "localnet", "start", "--name", "foo", "--config", path)
	assertExitCode(t, result, 0)
	assertContains(t, result.Output, "using the existing algod build")
	if builds := sourceBuilds(env); len(builds) != 0 {
		t.Errorf("unresolved ref rebuilt the existing image: %v", builds)
	}
	assertContains(t, fooCompose(env), "image: "+oldTag)
	assertRan(t, env, "docker compose down", false)
}

func TestLocalnetResetUpdateSameCommitDoesNotRebuild(t *testing.T) {
	env, _, oldTag := startSource(t)
	env.MockRunningLocalnet("sandbox_foo")
	assertExitCode(t, env.Invoke("", "localnet", "reset", "--update"), 0)
	if builds := sourceBuilds(env); len(builds) != 0 {
		t.Errorf("unchanged ref rebuilt: %v", builds)
	}
	assertContains(t, fooCompose(env), "image: "+oldTag)
	assertRan(t, env, "docker image rm "+oldTag, false)
}

func TestLocalnetResetUpdateNewCommitReplacesImage(t *testing.T) {
	env, _, oldTag := startSource(t)
	env.MockRunningLocalnet("sandbox_foo")
	moveRemoteRef(env)
	assertExitCode(t, env.Invoke("", "localnet", "reset", "--update"), 0)
	builds := sourceBuilds(env)
	if len(builds) != 1 {
		t.Fatalf("builds = %v", builds)
	}
	newTag := buildArg(t, builds[0], "--tag")
	assertContains(t, fooCompose(env), "image: "+newTag)
	assertRan(t, env, "docker image rm "+oldTag, true)
}

func TestLocalnetPartialImageCheckIsCachedPerImage(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.MockLocalnetUpToDate()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	inspected := func(image string) bool {
		return slices.ContainsFunc(env.Proc.Commands(), func(c string) bool {
			return strings.HasPrefix(c, "docker image inspect "+image+" --format {{range")
		})
	}
	if !inspected(sandbox.IndexerImage) || inspected(sandbox.AlgorandImage) {
		t.Fatalf("partial check inspected the wrong images: %v", env.Proc.Commands())
	}
	// A later start of the same LocalNet reuses the indexer result.
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo"), 0)
	if inspected(sandbox.IndexerImage) {
		t.Error("partial check was repeated despite a fresh cache")
	}
	// A LocalNet using the default algod image still checks it, since the
	// cached algod result predates the partial check.
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "bar"), 0)
	if !inspected(sandbox.AlgorandImage) || inspected(sandbox.IndexerImage) {
		t.Errorf("expected only algod to be checked: %v", env.Proc.Commands())
	}
	// The indexer keeps its earlier check time.
	got := env.ReadFile(filepath.Join(env.AppStateDir(), "last-localnet-version-check"))
	assertContains(t, got, `"indexer_checked_at": `)
	assertNotContains(t, got, "algod_checked_at")
}

func TestLocalnetResetUpdateBuildFailureLeavesLocalnetRunning(t *testing.T) {
	for _, name := range []string{"", "foo"} {
		t.Run("name="+name, func(t *testing.T) {
			env := setupLocalnet(t)
			env.MockNoRunningLocalnet()
			env.MockHealthSuccess()
			path := localnetConfigFile(env, `{"algodSource":{"ref":"master"}}`)
			args := []string{"localnet", "start", "--config", path}
			fullName := "sandbox"
			if name != "" {
				args = append(args, "--name", name)
				fullName = "sandbox_" + name
			}
			assertExitCode(t, env.Invoke("", args...), 0)
			env.MockRunningLocalnet(fullName)
			moveRemoteRef(env)
			env.Proc.BadExit("docker build")
			env.Proc.Calls = nil
			assertExitCode(t, env.Invoke("", "localnet", "reset", "--update"), 1)
			assertRan(t, env, "docker compose down", false)
		})
	}
}

func TestLocalnetFormattingOnlyTemplateDifferenceDoesNotPromptReset(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"devMode":true}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	templatePath := filepath.Join(env.SandboxDir("sandbox_foo"), "algod_network_template.json")
	env.WriteFile(templatePath, strings.Replace(env.ReadFile(templatePath), `"DevMode": true`, `"DevMode":true`, 1))
	env.Proc.Calls = nil
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "foo", "--config", path), 0)
	if len(env.ConfirmCalls) != 0 {
		t.Errorf("formatting-only difference prompted a reset: %v", env.ConfirmCalls)
	}
	assertRan(t, env, "docker compose down", false)
}
