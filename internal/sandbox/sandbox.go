// Package sandbox manages the Algorand LocalNet docker compose project, equivalent to the Python CLI's sandbox
// module.
package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/joe-p/algorand-cli-go/internal/clierr"
	"github.com/joe-p/algorand-cli-go/internal/conf"
	"github.com/joe-p/algorand-cli-go/internal/engine"
	"github.com/joe-p/algorand-cli-go/internal/httpx"
	"github.com/joe-p/algorand-cli-go/internal/log"
	"github.com/joe-p/algorand-cli-go/internal/proc"
)

var logger = log.New("algorand.core.sandbox")

const (
	DockerComposeMinimumVersion = "2.5.0"
	PodmanComposeMinimumVersion = "1.0.6"

	BaseName = "sandbox"

	DefaultAlgodServer   = "http://localhost"
	DefaultIndexerServer = "http://localhost"
	DefaultIndexerPort   = 8980

	ImageVersionCheckInterval = 7 * 24 * time.Hour
)

var (
	DefaultAlgodToken   = strings.Repeat("a", 64)
	DefaultIndexerToken = strings.Repeat("a", 64)
	AlgodHealthURL      = fmt.Sprintf("%s:%d/v2/status", DefaultAlgodServer, DefaultAlgodPort)
	IndexerHealthURL    = fmt.Sprintf("%s:%d/health", DefaultIndexerServer, DefaultIndexerPort)
)

// HealthCheckTimings controls how long to wait for LocalNet to become healthy; variable so tests can shorten them.
var HealthCheckTimings = struct {
	AlgodWait     time.Duration
	IndexerWait   time.Duration
	HealthTimeout time.Duration
}{
	AlgodWait:     60 * time.Second,
	IndexerWait:   60 * time.Second,
	HealthTimeout: 1 * time.Second,
}

type ComposeFileStatus int

const (
	Missing ComposeFileStatus = iota
	UpToDate
	OutOfDate
)

// MinComposeVersion returns the minimum supported compose version for the active container engine.
func MinComposeVersion() string {
	if engine.Get() == engine.Docker {
		return DockerComposeMinimumVersion
	}
	return PodmanComposeMinimumVersion
}

// ComposeVersionCommand returns the command used to check the compose version.
func ComposeVersionCommand() []string {
	return []string{engine.Get(), "compose", "version", "--format", "json"}
}

var ansiColorPattern = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

// Compose project names may only contain lowercase letters, digits, underscores, and hyphens.
var localnetNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// ValidateLocalnetName checks that a named LocalNet can safely be used as a directory name and Compose project suffix.
func ValidateLocalnetName(name string) error {
	if !localnetNamePattern.MatchString(name) {
		return fmt.Errorf("name %q must contain only lowercase letters, digits, underscores, and hyphens and start with a lowercase letter or digit", name)
	}
	return nil
}

// splitLines splits text into lines like Python's str.splitlines.
func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// extractJSONLines returns the lines of output which are valid JSON (after stripping ANSI colour codes).
func extractJSONLines(output string) []string {
	var valid []string
	for _, line := range splitLines(output) {
		parsed := ansiColorPattern.ReplaceAllString(line, "")
		if json.Valid([]byte(parsed)) {
			valid = append(valid, parsed)
		}
	}
	return valid
}

// ServiceInfo is an entry in the output of `docker compose ps --format json`.
type ServiceInfo map[string]any

func (s ServiceInfo) str(key string) string {
	value, _ := s[key].(string)
	return value
}

func (s ServiceInfo) Service() string { return s.str("Service") }
func (s ServiceInfo) State() string   { return s.str("State") }
func (s ServiceInfo) Name() string    { return s.str("Name") }

// ComposeSandbox is a LocalNet docker compose project in a directory.
type ComposeSandbox struct {
	Name          string
	Directory     string
	Source        *AlgodSource
	IndexerSource *ServiceSource
	ConduitSource *ServiceSource
	Settings      NetworkSettings
	configErr     error
}

// FullName returns the Compose project and directory name for a LocalNet name.
func FullName(name string) string {
	if name == BaseName {
		return BaseName
	}
	return BaseName + "_" + name
}

func newComposeSandbox(name, configPath string, create bool) (*ComposeSandbox, error) {
	if configPath == "" {
		configPath = conf.AppConfigDir()
	}
	s := &ComposeSandbox{Name: FullName(name), Directory: filepath.Join(configPath, FullName(name))}
	if create {
		if err := s.EnsureDirectory(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// EnsureDirectory creates the sandbox directory if it does not exist yet.
func (s *ComposeSandbox) EnsureDirectory() error {
	_, err := os.Stat(s.Directory)
	if errors.Is(err, fs.ErrNotExist) {
		logger.Debug(fmt.Sprintf("The %s directory does not exist yet; creating it", s.Name))
		return os.Mkdir(s.Directory, 0o755)
	}
	return err
}

func (s *ComposeSandbox) loadConfiguration() {
	s.configErr = errors.Join(s.loadSources(), s.loadNetworkSettings())
}

// Open returns the sandbox with the given name in configPath without creating
// its directory. Saved metadata is loaded best-effort; call ValidateConfiguration
// before relying on saved source or network settings.
func Open(name, configPath string) (*ComposeSandbox, error) {
	if err := ValidateLocalnetName(name); err != nil {
		return nil, err
	}
	s, err := newComposeSandbox(name, configPath, false)
	if err != nil {
		return nil, err
	}
	s.loadConfiguration()
	return s, nil
}

// New returns the sandbox with the given name (BaseName for the default) in configPath (default: the app config
// directory), creating its directory if needed. Saved metadata is loaded best-effort; call ValidateConfiguration
// before relying on saved source or network settings.
func New(name, configPath string) (*ComposeSandbox, error) {
	if err := ValidateLocalnetName(name); err != nil {
		return nil, err
	}
	s, err := newComposeSandbox(name, configPath, true)
	if err != nil {
		return nil, err
	}
	s.loadConfiguration()
	return s, nil
}

// ValidateConfiguration reports malformed saved source or network settings metadata.
func (s *ComposeSandbox) ValidateConfiguration() error { return s.configErr }

func (s *ComposeSandbox) ComposeFilePath() string {
	return filepath.Join(s.Directory, "docker-compose.yml")
}
func (s *ComposeSandbox) ConduitFilePath() string { return filepath.Join(s.Directory, "conduit.yml") }
func (s *ComposeSandbox) AlgodConfigFilePath() string {
	return filepath.Join(s.Directory, "algod_config.json")
}
func (s *ComposeSandbox) AlgodNetworkTemplateFilePath() string {
	return filepath.Join(s.Directory, "algod_network_template.json")
}

// ProjectName returns the Compose project name, which also prefixes container
// names. LocalNets in the default config directory keep the Python CLI's names.
// Others get a hash of their directory, so LocalNets with the same name in
// different directories don't share a project or containers.
//
// An existing compose file's declared name wins, so a LocalNet created before
// the directory hash was added (or still running under its old name) keeps
// working until its configuration is regenerated.
func (s *ComposeSandbox) ProjectName() string {
	if name := s.declaredProjectName(); name != "" {
		return name
	}
	return s.defaultProjectName()
}

// HasCurrentProjectName reports whether the compose file (if any) uses the
// project name this CLI would write, rather than one from before names were
// hashed by directory.
func (s *ComposeSandbox) HasCurrentProjectName() bool {
	return s.ProjectName() == s.defaultProjectName()
}

// legacyProjectName is the project name used before names were hashed by directory.
func (s *ComposeSandbox) legacyProjectName() string {
	return "algorand_" + s.Name
}

func (s *ComposeSandbox) defaultProjectName() string {
	name := s.legacyProjectName()
	if SameDirectory(filepath.Dir(s.Directory), conf.AppConfigDir()) {
		return name
	}
	sum := sha256.Sum256([]byte(resolveDirectory(s.Directory)))
	return name + "_" + hex.EncodeToString(sum[:4])
}

var composeNameLinePattern = regexp.MustCompile(`(?m)^name:[ \t]*([^\r\n]*)$`)

// parseComposeName extracts a top-level YAML `name:` value, accepting unquoted,
// double-quoted, and single-quoted scalars, with an optional trailing comment.
func parseComposeName(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || strings.HasPrefix(value, "#") {
		return ""
	}
	if value[0] == '"' || value[0] == '\'' {
		quote := value[0]
		for i := 1; i < len(value); i++ {
			if quote == '"' && value[i] == '\\' {
				i++
				continue
			}
			if value[i] == quote {
				rest := strings.TrimSpace(value[i+1:])
				if rest != "" && !strings.HasPrefix(rest, "#") {
					return ""
				}
				return value[1:i]
			}
		}
		return ""
	}
	if end := strings.IndexAny(value, " \t#"); end >= 0 {
		value = value[:end]
	}
	return value
}

// declaredProjectName returns the top-level name in the existing compose file, if any.
func (s *ComposeSandbox) declaredProjectName() string {
	content, err := os.ReadFile(s.ComposeFilePath())
	if err != nil {
		return ""
	}
	if match := composeNameLinePattern.FindSubmatch(content); match != nil {
		return parseComposeName(string(match[1]))
	}
	return ""
}

func (s *ComposeSandbox) latestYAML() string {
	return s.yamlWithProjectName(s.defaultProjectName())
}

func (s *ComposeSandbox) yamlWithProjectName(projectName string) string {
	compose := DockerComposeYAML(projectName)
	for _, spec := range s.sourceSpecs() {
		compose = strings.Replace(compose, "    image: "+spec.image, spec.imageDefinition(), 1)
	}
	return compose
}

func runningComposeProjects(filter string, excludeFromConsole bool) []map[string]any {
	result, err := proc.Run(
		[]string{engine.Get(), "compose", "ls", "--format", "json", "--filter", "name=" + filter},
		proc.Options{BadReturnCodeErrorMessage: "Failed to list running LocalNet", ExcludeFromConsole: excludeFromConsole},
	)
	if err != nil {
		opts := []log.Option{log.WithError(err)}
		if excludeFromConsole {
			opts = append(opts, log.ExcludeFromConsole)
		}
		logger.Debug("Error checking for existing sandbox: "+err.Error(), opts...)
		return nil
	}
	jsonLines := extractJSONLines(result.Output)
	if len(jsonLines) == 0 {
		return nil
	}
	var data []map[string]any
	if err := json.Unmarshal([]byte(jsonLines[0]), &data); err != nil {
		opts := []log.Option{log.WithError(err)}
		if excludeFromConsole {
			opts = append(opts, log.ExcludeFromConsole)
		}
		logger.Info("Error checking config file: "+err.Error(), opts...)
		return nil
	}
	return data
}

// FromEnvironment finds the currently running Algorand LocalNet (if any).
func FromEnvironment() (*ComposeSandbox, error) {
	data := runningComposeProjects("algorand_sandbox*", false)
	legacyData := runningComposeProjects("algokit_sandbox*", true)
	if len(legacyData) > 0 {
		if len(data) > 0 {
			return nil, clierr.New("Both legacy algokit_sandbox* and current algorand_sandbox* LocalNet containers are running; run 'algorand localnet stop --legacy' to stop the legacy containers before continuing")
		}
		return nil, clierr.New("Legacy algokit_sandbox* containers are running; run 'algorand localnet stop --legacy' to stop them before using Algorand LocalNet")
	}
	if len(data) == 0 {
		return nil, nil
	}
	configFiles, _ := data[0]["ConfigFiles"].(string)
	configFile, _, _ := strings.Cut(configFiles, ",")
	// Use the compose file's directory as is: rebuilding it from the name would
	// point at a different directory when it isn't named sandbox*.
	configDir := filepath.Dir(configFile)
	s := &ComposeSandbox{Name: filepath.Base(configDir), Directory: configDir}
	s.loadConfiguration()
	return s, nil
}

// legacySandboxes returns the running legacy algokit LocalNet compose projects.
func legacySandboxes() []*ComposeSandbox {
	data := runningComposeProjects("algokit_sandbox*", false)
	sandboxes := make([]*ComposeSandbox, 0, len(data))
	for _, project := range data {
		configFiles, _ := project["ConfigFiles"].(string)
		configFile, _, _ := strings.Cut(configFiles, ",")
		name, _ := project["Name"].(string)
		if name == "" {
			name = filepath.Base(filepath.Dir(configFile))
		}
		sandboxes = append(sandboxes, &ComposeSandbox{Name: name, Directory: filepath.Dir(configFile)})
	}
	return sandboxes
}

// StopLegacy stops every running legacy algokit LocalNet instance.
func StopLegacy() error {
	sandboxes := legacySandboxes()
	if len(sandboxes) == 0 {
		logger.Debug("Legacy Algokit LocalNet is not running")
		return nil
	}
	logger.Info("Stopping legacy Algokit LocalNet now...")
	for _, sb := range sandboxes {
		if _, err := sb.runComposeCommand("stop", log.Info, "Failed to stop legacy Algokit LocalNet"); err != nil {
			return err
		}
	}
	logger.Info("Legacy Algokit LocalNet stopped.")
	return nil
}

var devModePattern = regexp.MustCompile(`"DevMode":\s*(true|false)`)

// SetAlgodDevMode sets the DevMode flag in the algod network template.
func (s *ComposeSandbox) SetAlgodDevMode(devMode bool) error {
	content, err := os.ReadFile(s.AlgodNetworkTemplateFilePath())
	if err != nil {
		return err
	}
	updated := devModePattern.ReplaceAllLiteralString(string(content), fmt.Sprintf(`"DevMode": %t`, devMode))
	return os.WriteFile(s.AlgodNetworkTemplateFilePath(), []byte(updated), 0o644)
}

// IsAlgodDevMode reports whether DevMode is enabled in the algod network template.
func (s *ComposeSandbox) IsAlgodDevMode() (bool, error) {
	content, err := os.ReadFile(s.AlgodNetworkTemplateFilePath())
	if err != nil {
		return false, err
	}
	match := devModePattern.FindStringSubmatch(string(content))
	return match != nil && match[1] == "true", nil
}

func parseNetworkTemplate(content string) (map[string]any, error) {
	// Ensure the NUM_ROUNDS placeholder is the same in both files
	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.ReplaceAll(content, "NUM_ROUNDS", `"NUM_ROUNDS"`)), &parsed); err != nil {
		return nil, err
	}
	genesis, ok := parsed["Genesis"].(map[string]any)
	if !ok {
		return nil, errors.New("missing Genesis")
	}
	if _, ok := genesis["DevMode"]; !ok {
		return nil, errors.New("missing Genesis.DevMode")
	}
	// Remove DevMode from comparison as the value is configurable via the `--dev` option
	delete(genesis, "DevMode")
	return parsed, nil
}

// ValidateNetworkTemplate reports whether the algod network template is readable and valid JSON.
func (s *ComposeSandbox) ValidateNetworkTemplate() error {
	content, err := os.ReadFile(s.AlgodNetworkTemplateFilePath())
	if err != nil {
		return err
	}
	parsed, err := decodeNetworkTemplate(string(content))
	if err != nil {
		return err
	}
	if _, ok := parsed.(map[string]any); !ok {
		return errors.New("network template must be a JSON object")
	}
	return nil
}

// ComposeFileStatus reports whether the LocalNet definition on disk is missing, or matches the latest definition.
func (s *ComposeSandbox) ComposeFileStatus() (ComposeFileStatus, error) {
	var contents [3]string
	for i, path := range []string{s.ComposeFilePath(), s.AlgodConfigFilePath(), s.AlgodNetworkTemplateFilePath()} {
		content, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			// treat as out of date if compose file exists but algod config doesn't
			// so that existing setups aren't suddenly reset
			if _, err := os.Stat(s.ComposeFilePath()); err == nil {
				return OutOfDate, nil
			}
			return Missing, nil
		} else if err != nil {
			return Missing, err
		}
		contents[i] = string(content)
	}

	current, err := parseNetworkTemplate(contents[2])
	if err != nil {
		// If config files are corrupted or malformed, treat as out of date
		return OutOfDate, nil
	}
	expected, err := networkTemplateWithSettings(AlgodNetworkTemplate(), s.Settings, s.Settings)
	if err != nil {
		return OutOfDate, err
	}
	latest, err := parseNetworkTemplate(expected)
	if err != nil {
		return OutOfDate, err
	}
	// A compose file written before project names were hashed by directory is
	// still current; treating it as stale would force a reset (and lose chain
	// state) just to rename the project.
	composeCurrent := contents[0] == s.latestYAML() || contents[0] == s.yamlWithProjectName(s.legacyProjectName())
	if composeCurrent && contents[1] == ConfigJSON() && reflect.DeepEqual(current, latest) {
		return UpToDate, nil
	}
	return OutOfDate, nil
}

// WriteComposeFile writes out the latest LocalNet definition.
func (s *ComposeSandbox) WriteComposeFile() error {
	networkTemplate, err := networkTemplateWithSettings(AlgodNetworkTemplate(), s.Settings, s.Settings)
	if err != nil {
		return err
	}
	files := []struct{ path, content string }{
		{s.ConduitFilePath(), ConduitYAML()},
		{s.ComposeFilePath(), s.latestYAML()},
		{s.AlgodConfigFilePath(), ConfigJSON()},
		{s.AlgodNetworkTemplateFilePath(), networkTemplate},
	}
	for _, f := range files {
		if err := os.WriteFile(f.path, []byte(f.content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (s *ComposeSandbox) runComposeCommand(args string, level log.Level, badReturnCodeErrorMessage string) (proc.Result, error) {
	return proc.Run(append([]string{engine.Get(), "compose"}, strings.Fields(args)...), proc.Options{
		Dir:                       s.Directory,
		StdoutLogLevel:            level,
		BadReturnCodeErrorMessage: badReturnCodeErrorMessage,
	})
}

// Up starts LocalNet and waits for it to become healthy.
func (s *ComposeSandbox) Up() error {
	// Malformed saved selections would otherwise leave source images unbuilt
	// and fail later with an unhelpful image-not-found error.
	if err := s.ValidateConfiguration(); err != nil {
		return err
	}
	if err := s.EnsureSourceImages(engine.Get()); err != nil {
		return err
	}
	logger.Info("Starting Algorand LocalNet now...")
	// Create the goal_mount bind mount source ourselves, otherwise Docker (on Linux) creates it owned by root and
	// `algorand goal` can't copy files into it. (The Python CLI doesn't do this.)
	if err := os.MkdirAll(filepath.Join(s.Directory, "goal_mount"), 0o755); err != nil {
		logger.Debug("Failed to create goal_mount directory: "+err.Error(), log.WithError(err))
	}
	wait := ""
	if engine.Get() == engine.Docker {
		wait = " --wait"
	}
	if _, err := s.runComposeCommand("up --detach --quiet-pull"+wait, log.Info, "Failed to start LocalNet"); err != nil {
		return err
	}
	logger.Debug("Algorand LocalNet started, waiting for health check")
	if waitForAlgod() && waitForIndexer() {
		logger.Info("Started; execute `algorand goal` or `algorand localnet console` to interact with LocalNet.")
	} else {
		logger.Warning("Algorand LocalNet failed to return a successful health check")
	}
	return nil
}

// Stop stops LocalNet's containers.
func (s *ComposeSandbox) Stop() error {
	logger.Info("Stopping Algorand LocalNet now...")
	if _, err := s.runComposeCommand("stop", log.Info, "Failed to stop LocalNet"); err != nil {
		return err
	}
	logger.Info("LocalNet Stopped; execute `algorand localnet start` to start it again.")
	return nil
}

// Down removes LocalNet's containers. Like the Python CLI, a failing
// `compose down` is ignored; use DownOrFail where a failure must stop the caller.
func (s *ComposeSandbox) Down() error {
	logger.Info("Cleaning up the running Algorand LocalNet...")
	_, err := s.runComposeCommand("down", log.Debug, "")
	return err
}

// DownOrFail removes LocalNet's containers and returns an error if `compose
// down` fails, so callers can roll back instead of recreating the network
// from changed images or configuration.
func (s *ComposeSandbox) DownOrFail() error {
	logger.Info("Cleaning up the running Algorand LocalNet...")
	_, err := s.runComposeCommand("down", log.Debug, "Failed to remove the existing LocalNet containers")
	return err
}

// Pull fetches the latest LocalNet images.
func (s *ComposeSandbox) Pull() error {
	logger.Info("Fetching any container updates from DockerHub...")
	services := ""
	if s.HasSourceBuilds() {
		// Source images are rebuilt separately (RebuildSources), before
		// LocalNet is stopped. Locally built images can't be pulled; pull every other service,
		// including any added to the compose file by hand.
		// Parse stdout only: engines such as Podman print notices on stderr.
		result, err := proc.Run([]string{engine.Get(), "compose", "config", "--services"}, proc.Options{
			Dir: s.Directory, StdoutOnly: true, BadReturnCodeErrorMessage: "Failed to list LocalNet services",
		})
		if err != nil {
			return err
		}
		local := map[string]bool{}
		for _, spec := range s.sourceSpecs() {
			local[spec.name] = spec.buildsImage()
		}
		for _, name := range splitLines(result.Output) {
			if name = strings.TrimSpace(name); name != "" && !local[name] {
				services += " " + name
			}
		}
		if services == "" {
			return nil
		}
	}
	if _, err := s.runComposeCommand("pull --ignore-pull-failures --quiet"+services, log.Info, ""); err != nil {
		return err
	}
	// Only the default images that were pulled are now known to be current.
	if s.IndexerSource != nil && s.Source != nil {
		// Neither default image was pulled. Rewriting the cache would make the
		// older check time read back as the file's (new) modification time.
		return nil
	}
	state, _ := getImageVersionCache()
	now := time.Now()
	if s.IndexerSource == nil {
		state.IndexerOutdated, state.IndexerCheckedAt = false, now
	}
	if s.Source == nil {
		state.AlgodOutdated, state.AlgodCheckedAt = false, now
	}
	logger.Debug("Image version cache reset")
	updateImageVersionCache(state)
	return nil
}

// Logs shows the output of LocalNet's containers.
func (s *ComposeSandbox) Logs(follow, noColor bool, tail string) error {
	args := []string{engine.Get(), "compose", "logs"}
	if follow {
		args = append(args, "--follow")
	}
	if noColor {
		args = append(args, "--no-color")
	}
	if tail != "" {
		args = append(args, "--tail", tail)
	}
	_, err := proc.RunInteractive(args, proc.InteractiveOptions{
		Dir:                       s.Directory,
		BadReturnCodeErrorMessage: "Failed to get logs, are the containers running?",
	})
	return err
}

// PS returns the status of LocalNet's containers (optionally just the named service).
func (s *ComposeSandbox) PS(serviceName string) ([]ServiceInfo, error) {
	result, err := s.runComposeCommand("ps "+serviceName+" --format json", log.Debug, "")
	if err != nil {
		return nil, err
	}
	if result.ExitCode != 0 {
		return nil, nil
	}
	var data []ServiceInfo
	if strings.HasPrefix(result.Output, "[") {
		// `docker compose ps --format json` on version < 2.21.0 outputs a JSON array
		if err := json.Unmarshal([]byte(result.Output), &data); err != nil {
			return nil, err
		}
		return data, nil
	}
	// `docker compose ps --format json` on version >= 2.21.0 outputs separate JSON objects, each on a new line
	for _, line := range extractJSONLines(result.Output) {
		var item ServiceInfo
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			return nil, err
		}
		data = append(data, item)
	}
	return data, nil
}

// localImageVersions returns the local versions of an image. Note that a single image may be pulled from multiple
// repo digests.
func localImageVersions(imageName string) []string {
	arg := "{{range .RepoDigests}}{{println .}}{{end}}"
	result, err := proc.Run([]string{engine.Get(), "image", "inspect", imageName, "--format", arg}, proc.Options{})
	if err != nil {
		logger.Debug("Failed to get local image versions: "+err.Error(), log.WithError(err))
		return nil
	}
	var versions []string
	for _, line := range splitLines(result.Output) {
		if parts := strings.Split(line, "@"); len(parts) > 1 {
			line = parts[1]
		}
		versions = append(versions, line)
	}
	return versions
}

// latestImageVersion returns the latest version of an image from Docker Hub.
func latestImageVersion(imageName string) (string, bool) {
	parts := strings.Split(imageName, ":")
	name, tag := parts[0], "latest"
	if len(parts) > 1 {
		tag = parts[1]
	}
	url := fmt.Sprintf("https://registry.hub.docker.com/v2/repositories/%s/tags/%s", name, tag)
	response, err := httpx.Get(url, nil, 0)
	if err == nil {
		var data map[string]any
		if err = response.JSON(&data); err == nil {
			if digest, ok := data["digest"]; ok {
				return fmt.Sprint(digest), true
			}
			err = errors.New("'digest'")
		}
	}
	logger.Debug("Error checking image status: "+err.Error(), log.WithError(err))
	return "", false
}

// IsImageUpToDate reports whether the local image matches the latest version on Docker Hub (true if that can't be
// determined).
func IsImageUpToDate(imageName string) bool {
	local := localImageVersions(imageName)
	latest, ok := latestImageVersion(imageName)
	return !ok || slices.Contains(local, latest)
}

// CheckForNewImageVersions warns if newer LocalNet images are available, checking Docker Hub at most once a week
// unless force is set.
func (s *ComposeSandbox) CheckForNewImageVersions(force bool) {
	// Only default images are checked; custom source/image selections are not
	// published under the default names.
	checkAlgod, checkIndexer := s.Source == nil, s.IndexerSource == nil
	if !checkAlgod && !checkIndexer {
		return
	}
	state, cached := getImageVersionCache()
	now := time.Now()
	// Each image has its own check time, because the cache is shared by every
	// LocalNet and some of them skip one image.
	dueIndexer := checkIndexer && (force || imageCheckDue(state.IndexerCheckedAt, now))
	dueAlgod := checkAlgod && (force || imageCheckDue(state.AlgodCheckedAt, now))
	if !force && cached {
		if dueIndexer || dueAlgod {
			logger.Debug("Image version cache expired, will check for updates")
		} else {
			lastChecked := state.IndexerCheckedAt
			if !checkIndexer || (checkAlgod && state.AlgodCheckedAt.Before(lastChecked)) {
				lastChecked = state.AlgodCheckedAt
			}
			logger.Debug(fmt.Sprintf("Skipping image version check, last checked %.1fh ago", now.Sub(lastChecked).Hours()))
		}
	}
	if dueIndexer {
		state.IndexerOutdated = !IsImageUpToDate(IndexerImage)
		state.IndexerCheckedAt = now
	}
	if dueAlgod {
		state.AlgodOutdated = !IsImageUpToDate(AlgorandImage)
		state.AlgodCheckedAt = now
	}
	if dueIndexer || dueAlgod {
		updateImageVersionCache(state)
	} else if !cached {
		return
	}
	if checkIndexer && state.IndexerOutdated {
		logger.Warning("indexer has a new version available, run `algorand localnet reset --update` to get the latest version")
	}
	if checkAlgod && state.AlgodOutdated {
		logger.Warning("algod has a new version available, run `algorand localnet reset --update` to get the latest version")
	}
}

type imageVersionCache struct {
	IndexerOutdated bool
	AlgodOutdated   bool
	// When each image was last checked; zero means never.
	IndexerCheckedAt time.Time
	AlgodCheckedAt   time.Time
}

func imageVersionCachePath() string {
	return filepath.Join(conf.AppStateDir(), "last-localnet-version-check")
}

// getImageVersionCache reads the cache. The file's modification time is the
// last check of both images unless a per-image check time overrides it (written
// after a check that skipped an image).
func getImageVersionCache() (imageVersionCache, bool) {
	path := imageVersionCachePath()
	content, err := os.ReadFile(path)
	if err != nil {
		logger.Debug(path + " inaccessible, will check for image updates")
		return imageVersionCache{}, false
	}
	var data map[string]any
	if err := json.Unmarshal(content, &data); err != nil {
		return imageVersionCache{}, false
	}
	var modTime time.Time
	if info, err := os.Stat(path); err == nil {
		modTime = info.ModTime()
	}
	checkedAt := func(key string) time.Time {
		if seconds, ok := data[key].(float64); ok {
			if seconds <= 0 {
				return time.Time{}
			}
			return time.Unix(int64(seconds), 0)
		}
		return modTime
	}
	return imageVersionCache{
		IndexerOutdated:  truthy(data["indexer_outdated"]),
		AlgodOutdated:    truthy(data["algod_outdated"]),
		IndexerCheckedAt: checkedAt("indexer_checked_at"),
		AlgodCheckedAt:   checkedAt("algod_checked_at"),
	}, true
}

// truthy mirrors Python's truthiness for decoded JSON values.
func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

func imageCheckDue(checkedAt, now time.Time) bool {
	return checkedAt.IsZero() || now.Sub(checkedAt) > ImageVersionCheckInterval
}

// updateImageVersionCache writes the cache, setting its modification time to
// now. An image last checked at another time keeps that time in the file, so
// a check that skipped it doesn't make its old result look fresh.
func updateImageVersionCache(state imageVersionCache) {
	// formatted like Python's json.dumps
	content := fmt.Sprintf(`{"indexer_outdated": %t, "algod_outdated": %t`, state.IndexerOutdated, state.AlgodOutdated)
	newest := state.IndexerCheckedAt
	if state.AlgodCheckedAt.After(newest) {
		newest = state.AlgodCheckedAt
	}
	for _, image := range []struct {
		key       string
		checkedAt time.Time
	}{{"indexer_checked_at", state.IndexerCheckedAt}, {"algod_checked_at", state.AlgodCheckedAt}} {
		if !image.checkedAt.Equal(newest) {
			seconds := int64(0)
			if !image.checkedAt.IsZero() {
				seconds = image.checkedAt.Unix()
			}
			content += fmt.Sprintf(`, "%s": %d`, image.key, seconds)
		}
	}
	content += "}"
	if err := os.WriteFile(imageVersionCachePath(), []byte(content), 0o644); err != nil {
		logger.Debug("Failed to update image version cache: " + err.Error())
	}
}

// waitForService waits for a service to become ready via its health check endpoint.
func waitForService(url, token, headerName, serviceName string, timeout time.Duration) bool {
	end := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(end) {
		health, err := httpx.Get(url, map[string]string{headerName: token}, HealthCheckTimings.HealthTimeout)
		if err != nil {
			lastErr = err
		} else if health.OK() {
			logger.Debug(fmt.Sprintf("Algorand LocalNet health check successful, %s is ready", serviceName))
			return true
		} else {
			logger.Debug(fmt.Sprintf("Algorand LocalNet health check returned %d, waiting", health.StatusCode))
		}
		time.Sleep(HealthCheckTimings.HealthTimeout)
	}
	if lastErr != nil {
		logger.Debug("Algorand LocalNet health request failed for "+serviceName, log.WithError(lastErr))
	}
	return false
}

func waitForAlgod() bool {
	return waitForService(AlgodHealthURL, DefaultAlgodToken, "X-Algo-API-Token", "algod", HealthCheckTimings.AlgodWait)
}

func waitForIndexer() bool {
	return waitForService(IndexerHealthURL, DefaultIndexerToken, "X-Indexer-API-Token", "indexer", HealthCheckTimings.IndexerWait)
}
