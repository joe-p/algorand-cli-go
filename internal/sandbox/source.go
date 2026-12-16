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
}

// AlgodSource is retained as an alias for existing source configuration users.
type AlgodSource = ServiceSource

func hasWhitespaceOrControl(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) >= 0
}

func validateServiceImage(image string) error {
	if image == "" || strings.ContainsRune(image, '$') || hasWhitespaceOrControl(image) {
		return fmt.Errorf("image must be a nonblank reference without whitespace or '$'")
	}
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
		if source.Repo != "" || source.Ref != "" {
			return fmt.Errorf("image cannot be combined with repo or ref")
		}
		return validateServiceImage(source.Image)
	}
	if err := validateSourceText("repo", source.Repo); err != nil {
		return err
	}
	return validateSourceText("ref", source.Ref)
}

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

// SourceImageTag returns the local tag of a source-built service image.
func SourceImageTag(service, repo, ref string) string {
	hash := sha256.Sum256([]byte(repo + "\x00" + ref))
	return fmt.Sprintf("algorand-%s:%x", service, hash[:12])
}

func (spec sourceSpec) tag(source *ServiceSource) string {
	return SourceImageTag(spec.name, source.Repo, source.Ref)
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

// HasSourceBuilds reports whether any saved service selection must be built from source.
func (s *ComposeSandbox) HasSourceBuilds() bool {
	for _, spec := range s.sourceSpecs() {
		if spec.buildsImage() {
			return true
		}
	}
	return false
}

// ServiceChange is a resolved service selection that has not yet been saved.
type ServiceChange struct {
	spec       sourceSpec
	source     ServiceSource
	changed    bool
	useDefault bool
}

// Service returns the name of the service the change applies to.
func (change *ServiceChange) Service() string { return change.spec.name }

// Changed reports whether applying the change selects a different image than
// the one currently configured.
func (change *ServiceChange) Changed() bool { return change.changed }

// PrepareService resolves and validates a service selection without building or saving.
func (s *ComposeSandbox) PrepareService(service string, selection ServiceSource) (*ServiceChange, error) {
	for _, spec := range s.sourceSpecs() {
		if spec.name != service {
			continue
		}
		source := ServiceSource{Repo: spec.repo, Ref: spec.ref}
		if selection.Image != "" {
			source = ServiceSource{Image: selection.Image}
		} else {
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
			return nil, clierr.New("invalid %s selection: %s", spec.name, err)
		}
		return &ServiceChange{
			spec:       spec,
			source:     source,
			changed:    spec.imageDefinition() != spec.imageDefinitionFor(&source),
			useDefault: source.Image == spec.image,
		}, nil
	}
	return nil, fmt.Errorf("unknown source service %q", service)
}

// BuildServiceChange builds a source selection unless its local image already exists.
func (s *ComposeSandbox) BuildServiceChange(change *ServiceChange) error {
	if change.source.Image != "" {
		return nil
	}
	engineName := engine.Get()
	if localImageExists(engineName, change.spec.tag(&change.source)) {
		logger.Debug(fmt.Sprintf("The %s image for %s at %s is already built", change.spec.name, change.source.Repo, change.source.Ref))
		return nil
	}
	return buildServiceSource(engineName, change.spec, &change.source)
}

// SaveServiceChanges persists prepared selections and updates the sandbox state.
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
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			return err
		}
		source := change.source
		*change.spec.source = &source
	}
	return nil
}

// RebuildSources rebuilds every saved source-based service image.
func (s *ComposeSandbox) RebuildSources() error {
	engineName := engine.Get()
	for _, spec := range s.sourceSpecs() {
		if spec.buildsImage() {
			if err := buildServiceSource(engineName, spec, *spec.source); err != nil {
				return err
			}
		}
	}
	return nil
}

// EnsureSourceImages builds any saved source selections whose local image is
// missing for engineName (e.g., before switching container engines).
func (s *ComposeSandbox) EnsureSourceImages(engineName string) error {
	for _, spec := range s.sourceSpecs() {
		if spec.buildsImage() && !localImageExists(engineName, spec.tag(*spec.source)) {
			if err := buildServiceSource(engineName, spec, *spec.source); err != nil {
				return err
			}
		}
	}
	return nil
}

func localImageExists(engineName, tag string) bool {
	result, err := proc.Run([]string{engineName, "image", "inspect", tag, "--format", "{{.Id}}"}, proc.Options{})
	return err == nil && result.ExitCode == 0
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
	nonce := fmt.Sprintf("%d", time.Now().UnixNano())
	_, err = proc.Run([]string{engineName, "build", "--tag", spec.tag(source),
		"--build-arg", prefix + "_REPO=" + source.Repo,
		"--build-arg", prefix + "_REF=" + source.Ref,
		"--build-arg", "BUILD_NONCE=" + nonce, dir}, proc.Options{
		StdoutLogLevel: log.Info, BadReturnCodeErrorMessage: "Failed to build " + spec.name + " from source",
	})
	return err
}
