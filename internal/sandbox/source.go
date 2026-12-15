package sandbox

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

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
}

func hasWhitespaceOrControl(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0
}

func validateServiceImage(image string) error {
	if image == "" || strings.ContainsRune(image, '$') || hasWhitespaceOrControl(image) {
		return fmt.Errorf("image must be a nonblank reference without whitespace or '$'")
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
		if source.Repo != "" || source.Ref != "" {
			return fmt.Errorf("image cannot be combined with repo or ref")
		}
		return validateServiceImage(source.Image)
	}
	if err := validateSourceText("repo", source.Repo); err != nil {
		return err
	}
	if err := validateSourceText("ref", source.Ref); err != nil {
		return err
	}
	return nil
}

// AlgodSource is retained as an alias for existing source configuration users.
type AlgodSource = ServiceSource

type sourceSpec struct {
	name, repo, ref, image, dockerfile string
	source                             **ServiceSource
}

func (s *ComposeSandbox) sourceSpecs() []sourceSpec {
	indexerDockerfile := strings.NewReplacer(
		"{{BINARY}}", "algorand-indexer", "{{DATA_ENV}}", "INDEXER_DATA",
		"{{GENERATE}}", "go generate ./idb/postgres/internal/schema", "{{VALIDATE}}", "",
	).Replace(serviceDockerfile)
	conduitDockerfile := strings.NewReplacer(
		"{{BINARY}}", "conduit", "{{DATA_ENV}}", "CONDUIT_DATA_DIR", "{{GENERATE}}", "true",
		"{{VALIDATE}}", "RUN /out/conduit list | grep -q localnet_algod || { echo 'Conduit source must include the localnet_algod importer' >&2; exit 1; }",
	).Replace(serviceDockerfile)
	return []sourceSpec{
		{"algod", DefaultAlgodRepo, DefaultAlgodRef, AlgorandImage, algodDockerfile, &s.Source},
		{"indexer", DefaultIndexerRepo, DefaultIndexerRef, IndexerImage, indexerDockerfile, &s.IndexerSource},
		{"conduit", DefaultConduitRepo, DefaultConduitRef, ConduitImage, conduitDockerfile, &s.ConduitSource},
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
		var source ServiceSource
		if err := json.Unmarshal(data, &source); err != nil {
			errs = append(errs, fmt.Errorf("invalid %s source configuration: %w", spec.name, err))
			continue
		}
		if err := source.validate(); err != nil {
			errs = append(errs, fmt.Errorf("invalid %s source configuration: %w", spec.name, err))
			continue
		}
		*spec.source = &source
	}
	return errors.Join(errs...)
}

func (source *ServiceSource) image(service string) string {
	hash := sha256.Sum256([]byte(source.Repo + "\x00" + source.Ref))
	return fmt.Sprintf("algorand-%s:%x", service, hash[:12])
}

func (spec sourceSpec) imageDefinitionFor(source *ServiceSource) string {
	if source == nil {
		return "    image: " + spec.image
	}
	if source.Image != "" {
		// JSON strings are valid YAML strings and prevent YAML interpretation
		// of tags, digests, and other punctuation in an image reference.
		image, _ := json.Marshal(source.Image)
		return "    image: " + string(image)
	}
	return "    image: " + source.image(spec.name) + "\n    pull_policy: never"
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
func replaceImageDefinition(compose, oldDefinition, newDefinition string) (string, bool) {
	oldBlock := oldDefinition + "\n"
	newBlock := newDefinition + "\n"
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

// ServiceChange is a validated and built service selection that has not yet been saved.
type ServiceChange struct {
	spec          sourceSpec
	source        ServiceSource
	oldDefinition string
	newDefinition string
	imageReplaced bool
}

// PrepareService resolves and validates a service selection and verifies that
// the existing Compose definition can be updated safely. It neither builds nor saves.
func (s *ComposeSandbox) PrepareService(service string, selection ServiceSource) (*ServiceChange, error) {
	for _, spec := range s.sourceSpecs() {
		if spec.name != service {
			continue
		}
		source := ServiceSource{Repo: spec.repo, Ref: spec.ref}
		if selection.Image != "" {
			// Image selection replaces saved source settings, not merges with them.
			source = selection
		} else {
			// Switching back from an image starts with source defaults. Partial
			// updates to an existing source build retain its other saved fields.
			if *spec.source != nil && (*spec.source).Image == "" {
				source = **spec.source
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
		oldDefinition := spec.imageDefinition()
		if err == nil {
			if _, found := replaceImageDefinition(string(compose), oldDefinition, oldDefinition); !found {
				return nil, s.imageDefinitionMismatch(spec.name)
			}
		}
		return &ServiceChange{
			spec:          spec,
			source:        source,
			oldDefinition: oldDefinition,
			newDefinition: spec.imageDefinitionFor(&source),
		}, nil
	}
	return nil, fmt.Errorf("unknown source service %q", service)
}

// Service returns the name of the service the change applies to.
func (change *ServiceChange) Service() string {
	return change.spec.name
}

// ChangesDefinition reports whether applying the change selects a different
// image for the service than the one currently configured.
func (change *ServiceChange) ChangesDefinition() bool {
	return change.oldDefinition != change.newDefinition
}

// ImageReplaced reports whether the last BuildServiceChange replaced an
// existing local image under the same tag, e.g. after a moving ref advanced.
func (change *ServiceChange) ImageReplaced() bool {
	return change.imageReplaced
}

// BuildServiceChange builds a source-based selection without saving it.
func (s *ComposeSandbox) BuildServiceChange(change *ServiceChange) error {
	if change.source.Image != "" {
		return nil
	}
	tag := change.source.image(change.spec.name)
	before := localImageID(tag)
	if err := buildServiceSource(change.spec, &change.source); err != nil {
		return err
	}
	change.imageReplaced = before != "" && localImageID(tag) != before
	return nil
}

// localImageID returns the ID of a local image, or "" if it does not exist.
func localImageID(tag string) string {
	result, err := proc.Run([]string{engine.Get(), "image", "inspect", tag, "--format", "{{.Id}}"}, proc.Options{})
	if err != nil || result.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(result.Output)
}

// ApplyServiceChanges commits one or more prepared selections, updating the
// Compose definition once and leaving user edits elsewhere in it untouched.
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
	for _, change := range changes {
		data, err := json.MarshalIndent(change.source, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(s.sourcePath(change.spec.name), append(data, '\n'), 0o600); err != nil {
			return err
		}
	}
	if composeExists {
		if err := os.WriteFile(s.ComposeFilePath(), []byte(updated), 0o644); err != nil {
			return err
		}
	}
	for _, change := range changes {
		*change.spec.source = &change.source
	}
	return nil
}

// RebuildSources refreshes all saved source refs. A nonce invalidates the clone
// layer so moving refs are fetched again, while base dependencies stay cached.
func (s *ComposeSandbox) RebuildSources() error {
	for _, spec := range s.sourceSpecs() {
		if spec.buildsImage() {
			if err := buildServiceSource(spec, *spec.source); err != nil {
				return err
			}
		}
	}
	return nil
}

// dockerfileLabel records which Dockerfile built a local source image, so images
// built by an older CLI version can be detected.
const dockerfileLabel = "org.algorand.localnet.dockerfile"

func (spec sourceSpec) dockerfileHash() string {
	hash := sha256.Sum256([]byte(spec.dockerfile))
	return fmt.Sprintf("%x", hash[:12])
}

// ensureSourceImages rebuilds saved source selections when their local image is
// missing, e.g. after switching container engines, and warns when an image was
// built from an older Dockerfile. Stale images are not rebuilt automatically
// because replacing algod's image clears all chain state.
func (s *ComposeSandbox) ensureSourceImages() error {
	for _, spec := range s.sourceSpecs() {
		if !spec.buildsImage() {
			continue
		}
		source := *spec.source
		result, err := proc.Run([]string{engine.Get(), "image", "inspect", source.image(spec.name),
			"--format", `{{index .Config.Labels "` + dockerfileLabel + `"}}`}, proc.Options{})
		if err == nil && result.ExitCode == 0 {
			if strings.TrimSpace(result.Output) != spec.dockerfileHash() {
				logger.Warning(fmt.Sprintf("The local %s image was built by a different version of this CLI; "+
					"run `algorand localnet reset --update` to rebuild it", spec.name))
			}
			continue
		}
		if err := buildServiceSource(spec, source); err != nil {
			return err
		}
	}
	return nil
}

func buildServiceSource(spec sourceSpec, source *ServiceSource) error {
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
	_, err = proc.Run([]string{engine.Get(), "build", "--tag", source.image(spec.name),
		"--label", dockerfileLabel + "=" + spec.dockerfileHash(),
		"--build-arg", prefix + "_REPO=" + source.Repo,
		"--build-arg", prefix + "_REF=" + source.Ref,
		"--build-arg", fmt.Sprintf("BUILD_NONCE=%d", time.Now().UnixNano()), dir}, proc.Options{
		StdoutLogLevel: log.Info, BadReturnCodeErrorMessage: "Failed to build " + spec.name + " from source",
	})
	return err
}
