package commands_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/joe-p/algorand-cli-go/internal/sandbox"
)

func TestLocalnetAdditionalServiceSources(t *testing.T) {
	for _, service := range []struct {
		name, key, repo, ref, binary, dataEnv string
	}{
		{"indexer", "indexerSource", sandbox.DefaultIndexerRepo, sandbox.DefaultIndexerRef, "algorand-indexer", "INDEXER_DATA"},
		{"conduit", "conduitSource", sandbox.DefaultConduitRepo, sandbox.DefaultConduitRef, "conduit", "CONDUIT_DATA_DIR"},
	} {
		for _, fork := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/fork=%t", service.name, fork), func(t *testing.T) {
				env := setupLocalnet(t)
				env.MockNoRunningLocalnet()
				env.MockHealthSuccess()
				repo, ref := service.repo, "feature/test"
				source := map[string]string{"ref": ref}
				if fork {
					repo, ref = "https://example.com/fork.git", service.ref
					source = map[string]string{"repo": repo}
				}
				data, _ := json.Marshal(map[string]any{service.key: source})
				path := localnetConfigFile(env, string(data))
				var context string
				env.Proc.Set("docker build", nil, 0, func() {
					builds := sourceBuilds(env)
					build := builds[len(builds)-1]
					context = build.Command[len(build.Command)-1]
					dockerfile := env.ReadFile(filepath.Join(context, "Dockerfile"))
					assertContains(t, dockerfile, "./cmd/"+service.binary)
					assertContains(t, dockerfile, "ENV "+service.dataEnv+"=/data")
					assertContains(t, dockerfile, "ENTRYPOINT [\"docker-entrypoint.sh\"]")
					assertNotContains(t, dockerfile, "{{")
					if service.name == "conduit" {
						assertContains(t, dockerfile, "grep -q localnet_algod")
					}
				})
				assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "test", "--config", path), 0)
				builds := sourceBuilds(env)
				if len(builds) != 1 {
					t.Fatalf("unexpected builds: %v", builds)
				}
				for _, arg := range []string{"SOURCE_REPO=" + repo, "SOURCE_REF=" + ref} {
					if !slices.Contains(builds[0].Command, arg) {
						t.Errorf("missing build arg %q: %v", arg, builds[0].Command)
					}
				}
				if !strings.HasPrefix(builds[0].Command[3], "algorand-"+service.name+":") {
					t.Errorf("incorrect image tag: %v", builds[0].Command)
				}
				if _, err := os.Stat(context); !os.IsNotExist(err) {
					t.Error("temporary build context was not removed")
				}
				dir := env.SandboxDir("sandbox_test")
				var saved sandbox.ServiceSource
				if err := json.Unmarshal([]byte(env.ReadFile(filepath.Join(dir, service.name+"-source.json"))), &saved); err != nil {
					t.Fatal(err)
				}
				if saved.Repo != repo || saved.Ref != ref {
					t.Errorf("unexpected saved source: %+v", saved)
				}
				assertContains(t, env.ReadFile(filepath.Join(dir, "docker-compose.yml")), "image: algorand-"+service.name+":")
				assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "test"), 0)
				if len(sourceBuilds(env)) != 1 {
					t.Error("start without source config rebuilt an image")
				}
				// Updating only ref keeps the saved repository and other services.
				data, _ = json.Marshal(map[string]any{service.key: map[string]string{"ref": "next"}})
				path = localnetConfigFile(env, string(data))
				assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "test", "--config", path), 0)
				builds = sourceBuilds(env)
				if len(builds) != 2 || !slices.Contains(builds[1].Command, "SOURCE_REPO="+repo) || !slices.Contains(builds[1].Command, "SOURCE_REF=next") {
					t.Errorf("source update lost settings: %v", builds)
				}
			})
		}
	}
}

func TestLocalnetServiceSourceCombinations(t *testing.T) {
	services := []struct{ name, key string }{{"algod", "algodSource"}, {"indexer", "indexerSource"}, {"conduit", "conduitSource"}}
	for mask := 1; mask < 8; mask++ {
		for _, update := range []bool{false, true} {
			t.Run(fmt.Sprintf("mask=%d/update=%t", mask, update), func(t *testing.T) {
				env := setupLocalnet(t)
				env.MockNoRunningLocalnet()
				env.MockHealthSuccess()
				config := map[string]any{}
				selected := map[string]bool{}
				for i, service := range services {
					if mask&(1<<i) != 0 {
						config[service.key] = map[string]string{"ref": "feature/test"}
						selected[service.name] = true
					}
				}
				data, _ := json.Marshal(config)
				path := localnetConfigFile(env, string(data))
				assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "test", "--config", path), 0)
				if len(sourceBuilds(env)) != len(selected) {
					t.Fatalf("incorrect build count: %v", sourceBuilds(env))
				}
				sb, err := sandbox.New("test", env.AppConfigDir())
				if err != nil {
					t.Fatal(err)
				}
				if status, err := sb.ComposeFileStatus(); err != nil || status != sandbox.UpToDate {
					t.Errorf("source Compose definition not up to date: %v, %v", status, err)
				}
				env.MockRunningLocalnet("sandbox_test")
				args := []string{"localnet", "reset"}
				if update {
					args = append(args, "--update")
				}
				assertExitCode(t, env.Invoke("", args...), 0)
				wantBuilds := len(selected)
				if update {
					wantBuilds *= 2
				}
				if len(sourceBuilds(env)) != wantBuilds {
					t.Errorf("reset builds = %d, want %d", len(sourceBuilds(env)), wantBuilds)
				}
				compose := env.ReadFile(filepath.Join(env.SandboxDir("sandbox_test"), "docker-compose.yml"))
				for name := range selected {
					assertContains(t, compose, "image: algorand-"+name+":")
				}
				pull := "docker compose pull --ignore-pull-failures --quiet"
				for _, name := range []string{"algod", "conduit", "indexer-db", "indexer"} {
					if !selected[name] {
						pull += " " + name
					}
				}
				assertRan(t, env, pull, update)
				for _, request := range env.HTTP.Requests {
					for name := range selected {
						if strings.Contains(request.URL.String(), "repositories/algorand/"+name+"/") {
							t.Errorf("unexpected published-image check for custom %s: %s", name, request.URL)
						}
					}
				}
			})
		}
	}
}

func TestLocalnetAdditionalSourcesInvalidConfig(t *testing.T) {
	for _, key := range []string{"indexerSource", "conduitSource"} {
		for _, value := range []string{`{}`, `null`, `"main"`, `{"ref":""}`, `{"repo":" "}`, `{"ref":123}`, `{"reff":"main"}`} {
			t.Run(key+value, func(t *testing.T) {
				env := setupLocalnet(t)
				env.MockRunningLocalnet("sandbox")
				path := localnetConfigFile(env, fmt.Sprintf(`{"%s":%s}`, key, value))
				result := env.Invoke("", "localnet", "start", "--name", "test", "--config", path)
				assertExitCode(t, result, 1)
				assertContains(t, result.Output, "invalid LocalNet config")
				if len(sourceBuilds(env)) != 0 || len(env.ConfirmCalls) != 0 {
					t.Error("invalid config caused a build or restart prompt")
				}
			})
		}
	}
}

func TestLocalnetAdditionalSourceBuildFailure(t *testing.T) {
	for _, service := range []string{"indexer", "conduit"} {
		t.Run(service, func(t *testing.T) {
			env := setupLocalnet(t)
			env.MockNoRunningLocalnet()
			env.WriteLatestCompose("sandbox")
			env.Proc.BadExit("docker build")
			path := localnetConfigFile(env, fmt.Sprintf(`{"%sSource":{"ref":"missing"}}`, service))
			result := env.Invoke("", "localnet", "start", "--config", path)
			assertExitCode(t, result, 1)
			assertContains(t, result.Output, "Failed to build "+service+" from source")
			if got := env.ReadFile(filepath.Join(env.SandboxDir("sandbox"), "docker-compose.yml")); got != sandbox.DockerComposeYAML("algorand_sandbox") {
				t.Error("failed build changed Compose configuration")
			}
			if _, err := os.Stat(filepath.Join(env.SandboxDir("sandbox"), service+"-source.json")); !os.IsNotExist(err) {
				t.Error("failed build saved source selection")
			}
			assertRan(t, env, "docker compose up --detach --quiet-pull --wait", false)
		})
	}
}

func TestLocalnetSourceBuildFailureIsAtomic(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.WriteLatestCompose("sandbox")
	sb, err := sandbox.Open("sandbox", env.AppConfigDir())
	if err != nil {
		t.Fatal(err)
	}
	env.Proc.Set("docker build --tag "+sb.SourceImageTag("indexer", sandbox.DefaultIndexerRepo, "feature/test"), nil, 1)
	path := localnetConfigFile(env, `{"algodSource":{"ref":"feature/test"},"indexerSource":{"ref":"feature/test"}}`)
	result := env.Invoke("", "localnet", "start", "--config", path)
	assertExitCode(t, result, 1)
	if _, err := os.Stat(filepath.Join(env.SandboxDir("sandbox"), "algod-source.json")); !os.IsNotExist(err) {
		t.Error("failed multi-service build saved algod configuration")
	}
	if _, err := os.Stat(filepath.Join(env.SandboxDir("sandbox"), "indexer-source.json")); !os.IsNotExist(err) {
		t.Error("failed multi-service build saved indexer configuration")
	}
	if got := env.ReadFile(filepath.Join(env.SandboxDir("sandbox"), "docker-compose.yml")); got != sandbox.DockerComposeYAML("algorand_sandbox") {
		t.Error("failed multi-service build modified Compose configuration")
	}
	assertRan(t, env, "docker compose up --detach --quiet-pull --wait", false)
}

func TestLocalnetUpdatePullsUnlistedServices(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.Proc.Set("docker compose config --services", []string{"algod", "conduit", "indexer-db", "indexer", "extra"}, 0)
	path := localnetConfigFile(env, `{"algodSource":{"ref":"feature/test"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "test", "--config", path), 0)
	env.MockRunningLocalnet("sandbox_test")
	assertExitCode(t, env.Invoke("", "localnet", "reset", "--update"), 0)
	assertRan(t, env, "docker compose pull --ignore-pull-failures --quiet conduit indexer-db indexer extra", true)
}

func TestLocalnetCustomImageStillChecksDefaultImages(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	env.MockLocalnetOutOfDate()
	path := localnetConfigFile(env, `{"algodSource":{"image":"custom/algod:dev"}}`)
	result := env.Invoke("", "localnet", "start", "--config", path, "--check")
	assertExitCode(t, result, 0)
	assertContains(t, result.Output, "indexer has a new version available")
	assertNotContains(t, result.Output, "algod has a new version available")
}

func TestLocalnetWarnsOnStaleSourceImage(t *testing.T) {
	// Images from an older Dockerfile, and images built before labelling existed.
	for _, label := range []string{"stale", "<no value>"} {
		t.Run(label, func(t *testing.T) {
			env := setupLocalnet(t)
			env.MockNoRunningLocalnet()
			env.MockHealthSuccess()
			path := localnetConfigFile(env, `{"algodSource":{"ref":"feature/test"}}`)
			assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "test", "--config", path), 0)
			env.Proc.Set("docker image inspect", []string{label}, 0)
			result := env.Invoke("", "localnet", "start", "--name", "test")
			assertExitCode(t, result, 0)
			assertContains(t, result.Output, "local algod image was built by a different version of this CLI")
			if len(sourceBuilds(env)) != 1 {
				t.Error("stale image was rebuilt without `reset --update`")
			}
		})
	}
}

func TestLocalnetCurrentSourceImageDoesNotWarn(t *testing.T) {
	env := setupLocalnet(t)
	env.MockNoRunningLocalnet()
	env.MockHealthSuccess()
	path := localnetConfigFile(env, `{"algodSource":{"ref":"feature/test"}}`)
	assertExitCode(t, env.Invoke("", "localnet", "start", "--name", "test", "--config", path), 0)
	var label string
	for _, arg := range sourceBuilds(env)[0].Command {
		if strings.HasPrefix(arg, "org.algorand.localnet.dockerfile=") {
			label = strings.TrimPrefix(arg, "org.algorand.localnet.dockerfile=")
		}
	}
	if label == "" {
		t.Fatal("source build was not labelled with its Dockerfile")
	}
	env.Proc.Set("docker image inspect", []string{label}, 0)
	result := env.Invoke("", "localnet", "start", "--name", "test")
	assertExitCode(t, result, 0)
	assertNotContains(t, result.Output, "built by a different version")
}
