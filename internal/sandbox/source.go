package sandbox

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/joe-p/algorand-cli-go/internal/clierr"
	"github.com/joe-p/algorand-cli-go/internal/engine"
	"github.com/joe-p/algorand-cli-go/internal/log"
	"github.com/joe-p/algorand-cli-go/internal/proc"
)

const (
	DefaultAlgodRepo   = "https://github.com/algorand/go-algorand.git"
	DefaultAlgodRef    = "master"
	DefaultIndexerRepo = "https://github.com/algorand/indexer.git"
	DefaultIndexerRef  = "main"
	// LocalNet needs the localnet_algod importer, absent from plain Conduit.
	DefaultConduitRepo = "https://github.com/algorandfoundation/algokit-conduit-localnet-importer.git"
	DefaultConduitRef  = "main"
)

//go:embed templates/Dockerfile.algod
var algodDockerfile string

//go:embed templates/Dockerfile.service
var serviceDockerfile string

// ServiceSource selects either a remote source build or an existing container
// image. A nil selection retains the normal published-image workflow.
type ServiceSource struct {
	Repo  string `json:"repo,omitempty"`
	Ref   string `json:"ref,omitempty"`
	Image string `json:"image,omitempty"`
	// Build identifies a source build: what the ref resolved to and the
	// Dockerfile used. It is part of the image tag, so building new commits
	// creates a new image instead of replacing the one a network runs.
	Build string `json:"build,omitempty"`
}

var buildKeyPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

func hasWhitespaceOrControl(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0
}

func validateServiceImage(image string) error {
	if image == "" || strings.ContainsRune(image, '$') || hasWhitespaceOrControl(image) {
		return fmt.Errorf("image must be a nonblank reference without whitespace or '$'")
	}
	// The image is passed to the container engine as an argument.
	if strings.HasPrefix(image, "-") {
		return fmt.Errorf("image must not start with '-'")
	}
	return nil
}

func validateSourceText(field, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("%s must not be blank", field)
	}
	if hasWhitespaceOrControl(value) {
		return fmt.Errorf("%s must not contain whitespace or control characters", field)
	}
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s must not start with '-'", field)
	}
	return nil
}

func (source ServiceSource) validate() error {
	if source.Image != "" {
		if source.Repo != "" || source.Ref != "" || source.Build != "" {
			return fmt.Errorf("image cannot be combined with repo, ref, or build")
		}
		return validateServiceImage(source.Image)
	}
	if err := validateSourceText("repo", source.Repo); err != nil {
		return err
	}
	if err := validateSourceText("ref", source.Ref); err != nil {
		return err
	}
	if source.Build != "" && !buildKeyPattern.MatchString(source.Build) {
		return fmt.Errorf("build must be 32 lowercase hex characters")
	}
	return nil
}

// AlgodSource is retained as an alias for existing source configuration users.
type AlgodSource = ServiceSource

type sourceSpec struct {
	name, repo, ref, image, dockerfile string
	// instance identifies the LocalNet the spec belongs to (see
	// instanceKey). It keys local image tags so removing one LocalNet's old
	// image never removes one another LocalNet runs.
	instance string
	source   **ServiceSource
}

// instanceKey identifies this LocalNet for image tags. The full name alone is
// not unique: LocalNets with the same name can live in different config
// directories, so the resolved directory is included.
func (s *ComposeSandbox) instanceKey() string {
	return s.Name + "\x00" + resolveDirectory(s.Directory)
}

// resolveDirectory returns an absolute path with symlinks resolved. Symlinks
// are resolved on the nearest existing ancestor, so the result is the same
// before and after the directory is created.
func resolveDirectory(dir string) string {
	dir = filepath.Clean(dir)
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	var missing []string
	for current := dir; ; {
		if real, err := filepath.EvalSymlinks(current); err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				real = filepath.Join(real, missing[i])
			}
			return real
		}
		parent := filepath.Dir(current)
		if parent == current {
			return dir
		}
		missing = append(missing, filepath.Base(current))
		current = parent
	}
}

// SameDirectory reports whether two LocalNet directories are the same once
// made absolute and resolved through symlinks.
func SameDirectory(a, b string) bool {
	return resolveDirectory(a) == resolveDirectory(b)
}

func (s *ComposeSandbox) sourceSpecs() []sourceSpec {
	instance := s.instanceKey()
	indexerDockerfile := strings.NewReplacer(
		"{{BINARY}}", "algorand-indexer", "{{DATA_ENV}}", "INDEXER_DATA",
		"{{GENERATE}}", "go generate ./idb/postgres/internal/schema", "{{VALIDATE}}", "",
	).Replace(serviceDockerfile)
	conduitDockerfile := strings.NewReplacer(
		"{{BINARY}}", "conduit", "{{DATA_ENV}}", "CONDUIT_DATA_DIR", "{{GENERATE}}", "true",
		"{{VALIDATE}}", "RUN /out/conduit list | grep -q localnet_algod || { echo 'Conduit source must include the localnet_algod importer' >&2; exit 1; }",
	).Replace(serviceDockerfile)
	return []sourceSpec{
		{"algod", DefaultAlgodRepo, DefaultAlgodRef, AlgorandImage, algodDockerfile, instance, &s.Source},
		{"indexer", DefaultIndexerRepo, DefaultIndexerRef, IndexerImage, indexerDockerfile, instance, &s.IndexerSource},
		{"conduit", DefaultConduitRepo, DefaultConduitRef, ConduitImage, conduitDockerfile, instance, &s.ConduitSource},
	}
}

func (s *ComposeSandbox) sourcePath(service string) string {
	return filepath.Join(s.Directory, service+"-source.json")
}

func (s *ComposeSandbox) loadSources() error {
	var errs []error
	for _, spec := range s.sourceSpecs() {
		data, err := os.ReadFile(s.sourcePath(spec.name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		invalid := func(err error) error {
			return fmt.Errorf("invalid %s source configuration in %s: %w; fix or delete the file "+
				"(deleting it reverts %s to the published image; run `algorand localnet reset` afterwards)",
				spec.name, s.sourcePath(spec.name), err, spec.name)
		}
		var source ServiceSource
		if err := json.Unmarshal(data, &source); err != nil {
			errs = append(errs, invalid(err))
			continue
		}
		if err := source.validate(); err != nil {
			errs = append(errs, invalid(err))
			continue
		}
		*spec.source = &source
	}
	return errors.Join(errs...)
}

// SourceImageTag returns the local tag of a source-built service image. The tag
// is specific to the LocalNet (instance identifies it) and to the build, so a
// new build never replaces an image that a network still runs.
func SourceImageTag(instance, service, repo, ref, build string) string {
	hash := sha256.Sum256([]byte(instance + "\x00" + repo + "\x00" + ref + "\x00" + build))
	return fmt.Sprintf("algorand-%s:%x", service, hash[:12])
}

// SourceImageTag returns the local tag this LocalNet uses for a service built
// from repo at ref.
func (s *ComposeSandbox) SourceImageTag(service string, source ServiceSource) string {
	return SourceImageTag(s.instanceKey(), service, source.Repo, source.Ref, source.Build)
}

func (spec sourceSpec) tag(source *ServiceSource) string {
	return SourceImageTag(spec.instance, spec.name, source.Repo, source.Ref, source.Build)
}

func (spec sourceSpec) imageDefinitionFor(source *ServiceSource) string {
	if source == nil || source.Image == spec.image {
		return "    image: " + spec.image
	}
	if source.Image != "" {
		// JSON strings are valid YAML strings and prevent YAML interpretation
		// of tags, digests, and other punctuation in an image reference.
		image, _ := json.Marshal(source.Image)
		return "    image: " + string(image)
	}
	return "    image: " + spec.tag(source) + "\n    pull_policy: never"
}

func (spec sourceSpec) imageDefinition() string {
	return spec.imageDefinitionFor(*spec.source)
}

func (spec sourceSpec) buildsImage() bool {
	return *spec.source != nil && (*spec.source).Image == ""
}

func (s *ComposeSandbox) hasSources() bool {
	return s.Source != nil || s.IndexerSource != nil || s.ConduitSource != nil
}

// HasSourceBuilds reports whether any saved service selection must be built from source.
func (s *ComposeSandbox) HasSourceBuilds() bool {
	for _, spec := range s.sourceSpecs() {
		if spec.buildsImage() {
			return true
		}
	}
	return false
}

// replaceImageDefinition replaces an image definition only when it starts at a
// complete line boundary, so commented-out or manually altered definitions are left alone.
// Files saved with CRLF line endings are matched and updated with CRLF.
func replaceImageDefinition(compose, oldDefinition, newDefinition string) (string, bool) {
	if updated, found := replaceImageBlock(compose, oldDefinition+"\n", newDefinition+"\n"); found {
		return updated, true
	}
	toCRLF := strings.NewReplacer("\n", "\r\n")
	return replaceImageBlock(compose, toCRLF.Replace(oldDefinition+"\n"), toCRLF.Replace(newDefinition+"\n"))
}

func replaceImageBlock(compose, oldBlock, newBlock string) (string, bool) {
	offset := 0
	for {
		i := strings.Index(compose[offset:], oldBlock)
		if i < 0 {
			return compose, false
		}
		pos := offset + i
		if pos == 0 || compose[pos-1] == '\n' {
			return compose[:pos] + newBlock + compose[pos+len(oldBlock):], true
		}
		offset = pos + 1
	}
}

// imageDefinitionMismatch explains that the compose file's image line for a
// service is not the one this CLI expects, because it was edited by hand or
// written by an older CLI version.
func (s *ComposeSandbox) imageDefinitionMismatch(service string) error {
	reset := "algorand localnet reset --update"
	if s.Name == BaseName {
		reset = "algorand localnet reset"
	}
	return fmt.Errorf("cannot configure %s source: the %s image definition in %s is out of date or was edited; "+
		"run `%s` to regenerate the LocalNet configuration (this discards manual edits), then try again",
		service, service, s.ComposeFilePath(), reset)
}

// ServiceChange is a resolved service selection that has not yet been saved.
type ServiceChange struct {
	spec          sourceSpec
	source        ServiceSource
	oldDefinition string
	newDefinition string
	// oldTag is the source image the previous selection used, if any.
	oldTag string
	// useDefault clears the saved selection instead of saving one.
	useDefault bool
}

// PrepareService resolves and validates a service selection and verifies that
// the existing Compose definition can be updated safely. A source selection's
// ref is resolved, so a ref that moved to new commits selects a new image. It
// neither builds nor saves.
func (s *ComposeSandbox) PrepareService(service string, selection ServiceSource) (*ServiceChange, error) {
	for _, spec := range s.sourceSpecs() {
		if spec.name != service {
			continue
		}
		source := ServiceSource{Repo: spec.repo, Ref: spec.ref}
		if selection.Image != "" {
			// Image selection replaces saved source settings, not merges with them.
			source = ServiceSource{Image: selection.Image}
		} else {
			// Switching back from an image starts with source defaults. Partial
			// updates to an existing source build retain its other saved fields.
			if spec.buildsImage() {
				source = ServiceSource{Repo: (*spec.source).Repo, Ref: (*spec.source).Ref}
			}
			if selection.Repo != "" {
				source.Repo = selection.Repo
			}
			if selection.Ref != "" {
				source.Ref = selection.Ref
			}
		}
		if err := source.validate(); err != nil {
			return nil, fmt.Errorf("invalid %s selection: %w", spec.name, err)
		}
		compose, err := os.ReadFile(s.ComposeFilePath())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if err == nil {
			oldDefinition := spec.imageDefinition()
			if _, found := replaceImageDefinition(string(compose), oldDefinition, oldDefinition); !found {
				return nil, s.imageDefinitionMismatch(spec.name)
			}
		}
		return newServiceChange(spec, source, false), nil
	}
	return nil, fmt.Errorf("unknown source service %q", service)
}

// RefreshSources resolves every saved source build's ref again for
// `localnet reset --update`. A ref that moved, or can't be resolved, gets a
// new build; the returned changes still have to be built and saved.
func (s *ComposeSandbox) RefreshSources() []*ServiceChange {
	var changes []*ServiceChange
	for _, spec := range s.sourceSpecs() {
		if spec.buildsImage() {
			source := ServiceSource{Repo: (*spec.source).Repo, Ref: (*spec.source).Ref}
			changes = append(changes, newServiceChange(spec, source, true))
		}
	}
	return changes
}

// newServiceChange resolves a source selection's build key. When the ref can't
// be resolved (offline, no git, a private repo, ...) the key is unique, which
// forces a fresh build; unless refresh is set, an unchanged selection then
// keeps its existing build instead.
func newServiceChange(spec sourceSpec, source ServiceSource, refresh bool) *ServiceChange {
	saved := *spec.source
	if source.Image == "" {
		nonce, resolved := buildNonce(&source)
		source.Build = buildKey(nonce, spec.dockerfile)
		unchanged := saved != nil && saved.Image == "" && saved.Repo == source.Repo && saved.Ref == source.Ref
		if !resolved && !refresh && unchanged {
			logger.Warning(fmt.Sprintf("Unable to resolve %s at %s; using the existing %s build. "+
				"Run `algorand localnet reset --update` to rebuild it", source.Repo, source.Ref, spec.name))
			source.Build = saved.Build
		}
	}
	change := &ServiceChange{
		spec:          spec,
		source:        source,
		oldDefinition: spec.imageDefinition(),
		newDefinition: spec.imageDefinitionFor(&source),
		// Selecting the published default image is the same as having no selection.
		useDefault: source.Image == spec.image,
	}
	if saved != nil && saved.Image == "" {
		change.oldTag = spec.tag(saved)
	}
	return change
}

// buildKey derives a ServiceSource.Build value.
func buildKey(nonce, dockerfile string) string {
	hash := sha256.Sum256([]byte(nonce + "\x00" + dockerfile))
	return fmt.Sprintf("%x", hash[:16])
}

// Service returns the name of the service the change applies to.
func (change *ServiceChange) Service() string {
	return change.spec.name
}

// ChangesDefinition reports whether applying the change selects a different
// image for the service than the one currently configured, including a new
// build of the same ref.
func (change *ServiceChange) ChangesDefinition() bool {
	return change.oldDefinition != change.newDefinition
}

// BuildServiceChange makes the change's image available locally: it pulls a
// selected image, or builds a source selection unless that build already exists.
// The image a running network uses is never replaced.
func (s *ComposeSandbox) BuildServiceChange(change *ServiceChange) error {
	engineName := engine.Get()
	if change.source.Image != "" {
		return ensureImageAvailable(engineName, change.spec.name, change.source.Image)
	}
	if localImageID(engineName, change.spec.tag(&change.source)) != "" {
		logger.Debug(fmt.Sprintf("The %s image for %s at %s is already built", change.spec.name, change.source.Repo, change.source.Ref))
		return nil
	}
	return buildServiceSource(engineName, change.spec, &change.source)
}

// RemoveReplacedImages removes the source images that applied changes no
// longer use. It is best effort: an image still used by a container is kept.
func (s *ComposeSandbox) RemoveReplacedImages(changes []*ServiceChange) {
	for _, change := range changes {
		if change.oldTag != "" && change.ChangesDefinition() {
			removeImage(engine.Get(), change.oldTag)
		}
	}
}

// removeImage removes a local image, ignoring failures (e.g. it is still in use).
func removeImage(engineName, image string) {
	_, _ = proc.Run([]string{engineName, "image", "rm", image}, proc.Options{})
}

// ensureImageAvailable pulls image unless it already exists locally.
func ensureImageAvailable(engineName, service, image string) error {
	if localImageID(engineName, image) != "" {
		return nil
	}
	logger.Info(fmt.Sprintf("Pulling %s image %s...", service, image))
	_, err := proc.Run([]string{engineName, "pull", image}, proc.Options{
		StdoutLogLevel:            log.Debug,
		BadReturnCodeErrorMessage: fmt.Sprintf("Failed to pull the %s image %s; LocalNet was not changed", service, image),
	})
	return err
}

// localImageID returns the ID of a local image, or "" if it does not exist.
func localImageID(engineName, tag string) string {
	result, err := proc.Run([]string{engineName, "image", "inspect", tag, "--format", "{{.Id}}"}, proc.Options{StdoutOnly: true})
	if err != nil || result.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(result.Output)
}

var commitPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// ApplyServiceChanges saves prepared selections and updates their image
// definitions in the Compose file, leaving user edits elsewhere in it untouched.
func (s *ComposeSandbox) ApplyServiceChanges(changes []*ServiceChange) error {
	if len(changes) == 0 {
		return nil
	}
	compose, err := os.ReadFile(s.ComposeFilePath())
	composeExists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	updated := string(compose)
	if composeExists {
		for _, change := range changes {
			var found bool
			updated, found = replaceImageDefinition(updated, change.oldDefinition, change.newDefinition)
			if !found {
				return s.imageDefinitionMismatch(change.spec.name)
			}
		}
	}
	if err := s.SaveServiceChanges(changes); err != nil {
		return err
	}
	if composeExists {
		return writeFileAtomic(s.ComposeFilePath(), []byte(updated), 0o644)
	}
	return nil
}

// SaveServiceChanges saves selections without touching the Compose file, for
// callers that regenerate it (see WriteComposeFile).
func (s *ComposeSandbox) SaveServiceChanges(changes []*ServiceChange) error {
	for _, change := range changes {
		path := s.sourcePath(change.spec.name)
		if change.useDefault {
			if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			*change.spec.source = nil
			continue
		}
		data, err := json.MarshalIndent(change.source, "", "  ")
		if err != nil {
			return err
		}
		if err := writeFileAtomic(path, append(data, '\n'), 0o600); err != nil {
			return err
		}
		source := change.source
		*change.spec.source = &source
	}
	return nil
}

// writeFileAtomic replaces path with data via a temporary file and rename, so
// a failed write never leaves a truncated file behind.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), perm); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// EnsureSourceImages builds saved source selections whose local image is
// missing for the given container engine, e.g. before switching engines.
func (s *ComposeSandbox) EnsureSourceImages(engineName string) error {
	for _, spec := range s.sourceSpecs() {
		if !spec.buildsImage() {
			continue
		}
		source := *spec.source
		result, err := proc.Run([]string{engineName, "image", "inspect", spec.tag(source),
			"--format", "{{.Id}}"}, proc.Options{StdoutOnly: true})
		if err != nil {
			return err
		}
		if result.ExitCode == 0 {
			continue
		}
		// Inspect also fails when the engine itself is unavailable; only build
		// when the engine confirms the image doesn't exist.
		if err := ensureImageMissing(engineName, spec.tag(source), result.Output+result.Stderr); err != nil {
			return err
		}
		if err := buildServiceSource(engineName, spec, source); err != nil {
			return err
		}
	}
	return nil
}

// ensureImageMissing returns nil if the engine reports no local image with this
// tag, or an error explaining why the image couldn't be inspected.
func ensureImageMissing(engineName, image, inspectOutput string) error {
	result, err := proc.Run([]string{engineName, "image", "ls", "--quiet", image}, proc.Options{StdoutOnly: true})
	if err != nil {
		return err
	}
	if result.ExitCode == 0 && strings.TrimSpace(result.Output) == "" {
		return nil
	}
	output := strings.TrimSpace(inspectOutput)
	if result.ExitCode != 0 {
		output = strings.TrimSpace(result.Output + result.Stderr)
	}
	return clierr.New("Unable to inspect the local %s image; is %s running?\n%s", image, engineName, output)
}

// buildNonce identifies what a ref currently resolves to, so building an
// unchanged ref reuses the existing image while a moved ref gets a new one. If
// the ref can't be resolved locally (no git, private repo, ...), a unique nonce
// forces a fresh build instead, and resolved is false.
func buildNonce(source *ServiceSource) (nonce string, resolved bool) {
	if commitPattern.MatchString(source.Ref) {
		return source.Ref, true
	}
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	result, err := proc.Run([]string{"git", "ls-remote", "--", source.Repo, source.Ref}, proc.Options{
		Env: env, StdoutOnly: true,
	})
	if err == nil && result.ExitCode == 0 {
		var resolved []string
		for _, line := range splitLines(result.Output) {
			if fields := strings.Fields(line); len(fields) == 2 && commitPattern.MatchString(fields[0]) {
				resolved = append(resolved, fields[0]+" "+fields[1])
			}
		}
		if len(resolved) > 0 {
			hash := sha256.Sum256([]byte(strings.Join(resolved, "\n")))
			return fmt.Sprintf("%x", hash[:16]), true
		}
	}
	return fmt.Sprintf("%d", time.Now().UnixNano()), false
}

func buildServiceSource(engineName string, spec sourceSpec, source *ServiceSource) error {
	dir, err := os.MkdirTemp("", "algorand-"+spec.name+"-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(spec.dockerfile), 0o600); err != nil {
		return err
	}
	logger.Info(fmt.Sprintf("Building %s from %s at %s (this may take several minutes)...", spec.name, source.Repo, source.Ref))
	prefix := "SOURCE"
	if spec.name == "algod" {
		prefix = "ALGOD"
	}
	// The build key invalidates the clone layer (and every later one) when the
	// ref has moved, while base dependencies stay cached.
	nonce := source.Build
	if nonce == "" {
		nonce = fmt.Sprintf("%d", time.Now().UnixNano())
	}
	_, err = proc.Run([]string{engineName, "build", "--tag", spec.tag(source),
		"--build-arg", prefix + "_REPO=" + source.Repo,
		"--build-arg", prefix + "_REF=" + source.Ref,
		"--build-arg", "BUILD_NONCE=" + nonce, dir}, proc.Options{
		StdoutLogLevel: log.Info, BadReturnCodeErrorMessage: "Failed to build " + spec.name + " from source",
	})
	return err
}
