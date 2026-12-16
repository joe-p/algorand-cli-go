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
	// instance identifies the LocalNet the spec belongs to (see
	// instanceKey). It keys local image tags so rebuilding one LocalNet never
	// replaces the image another LocalNet runs.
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
// is specific to the LocalNet (instance identifies it), so LocalNets that
// build the same repo and ref never share, and so never replace, each other's image.
func SourceImageTag(instance, service, repo, ref string) string {
	hash := sha256.Sum256([]byte(instance + "\x00" + repo + "\x00" + ref))
	return fmt.Sprintf("algorand-%s:%x", service, hash[:12])
}

// SourceImageTag returns the local tag this LocalNet uses for a service built
// from repo at ref.
func (s *ComposeSandbox) SourceImageTag(service, repo, ref string) string {
	return SourceImageTag(s.instanceKey(), service, repo, ref)
}

func (spec sourceSpec) tag(source *ServiceSource) string {
	return SourceImageTag(spec.instance, spec.name, source.Repo, source.Ref)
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

// ServiceChange is a validated and built service selection that has not yet been saved.
type ServiceChange struct {
	spec          sourceSpec
	source        ServiceSource
	oldDefinition string
	newDefinition string
	// previousImage is the ID of the image the last build replaced under the
	// same tag because it was built from a different commit or Dockerfile.
	previousImage string
	// useDefault clears the saved selection instead of saving one.
	useDefault bool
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
			// Selecting the published default image is the same as having no selection.
			useDefault: source.Image == spec.image,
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
// existing local image under the same tag with one built from a different
// commit or Dockerfile, e.g. after a moving ref advanced.
func (change *ServiceChange) ImageReplaced() bool {
	return change.previousImage != ""
}

// BuildServiceChange builds a source-based selection without saving it. When
// the rebuilt image comes from the same commit and Dockerfile as the existing
// one, the existing image is kept so running containers are not recreated.
func (s *ComposeSandbox) BuildServiceChange(change *ServiceChange) error {
	change.previousImage = ""
	engineName := engine.Get()
	if change.source.Image != "" {
		// The published default image is handled by the normal pull workflow.
		if change.useDefault {
			return nil
		}
		// Make sure the image exists now, while any running network is still
		// intact, rather than failing to pull it after the network is torn down.
		return ensureImageAvailable(engineName, change.spec.name, change.source.Image)
	}
	tag := change.spec.tag(&change.source)
	before := localImageID(engineName, tag)
	var beforeCommit, beforeDockerfile string
	if before != "" {
		beforeCommit = imageSourceCommit(engineName, before)
		beforeDockerfile = imageLabel(engineName, before, dockerfileLabel)
	}
	nonce, resolved := buildNonce(&change.source)
	// An unchanged selection that already has an image can keep running it
	// when the ref can't be checked or rebuilt (offline, no git, a private
	// repo, ...); `algorand localnet reset --update` rebuilds it explicitly.
	keepExisting := before != "" && !change.ChangesDefinition()
	if keepExisting && !resolved {
		logger.Warning(fmt.Sprintf("Unable to resolve %s at %s; using the existing local %s image. "+
			"Run `algorand localnet reset --update` to rebuild it", change.source.Repo, change.source.Ref, change.spec.name))
		return nil
	}
	if err := buildServiceSource(engineName, change.spec, &change.source, nonce); err != nil {
		if keepExisting && localImageID(engineName, tag) == before {
			logger.Warning(fmt.Sprintf("Failed to rebuild %s from source; using the existing local image. "+
				"Run `algorand localnet reset --update` to try again", change.spec.name))
			return nil
		}
		return err
	}
	after := localImageID(engineName, tag)
	if before == "" || after == before {
		return nil
	}
	if beforeCommit != "" && beforeCommit == imageSourceCommit(engineName, after) &&
		beforeDockerfile == change.spec.dockerfileHash() {
		logger.Debug(fmt.Sprintf("%s source is unchanged at %s; keeping the existing image", change.spec.name, beforeCommit))
		return restoreImage(engineName, before, after, tag)
	}
	change.previousImage = before
	return nil
}

// RestorePreviousImage points the change's image tag back at the image its last
// build replaced, so the existing network keeps running the same binaries.
func (s *ComposeSandbox) RestorePreviousImage(change *ServiceChange) error {
	if change.previousImage == "" {
		return nil
	}
	engineName := engine.Get()
	tag := change.spec.tag(&change.source)
	if err := restoreImage(engineName, change.previousImage, localImageID(engineName, tag), tag); err != nil {
		return err
	}
	change.previousImage = ""
	return nil
}

// DiscardPreviousImage removes the image the change's last build replaced, once
// the network no longer uses it. It is best effort: the image is only an
// untagged leftover.
func (s *ComposeSandbox) DiscardPreviousImage(change *ServiceChange) {
	if change.previousImage == "" {
		return
	}
	removeImage(engine.Get(), change.previousImage)
	change.previousImage = ""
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

// restoreImage retags previous as tag and removes the now-untagged rebuilt image.
func restoreImage(engineName, previous, rebuilt, tag string) error {
	if _, err := proc.Run([]string{engineName, "tag", previous, tag}, proc.Options{
		BadReturnCodeErrorMessage: "Failed to restore the previous " + tag + " image",
	}); err != nil {
		return err
	}
	if rebuilt != "" && rebuilt != previous {
		// Best effort: the rebuilt image is only a dangling duplicate now.
		removeImage(engineName, rebuilt)
	}
	return nil
}

// localImageID returns the ID of a local image, or "" if it does not exist.
func localImageID(engineName, tag string) string {
	result, err := proc.Run([]string{engineName, "image", "inspect", tag, "--format", "{{.Id}}"}, proc.Options{StdoutOnly: true})
	if err != nil || result.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(result.Output)
}

// imageLabel returns a label of a local image, or "" if it is unavailable.
func imageLabel(engineName, image, label string) string {
	result, err := proc.Run([]string{engineName, "image", "inspect", image,
		"--format", `{{index .Config.Labels "` + label + `"}}`}, proc.Options{StdoutOnly: true})
	if err != nil || result.ExitCode != 0 {
		return ""
	}
	return strings.TrimSpace(result.Output)
}

// sourceCommitPath is where source images record the commit they were built from.
const sourceCommitPath = "/usr/local/share/algorand/source-commit"

var commitPattern = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// imageSourceCommit returns the git commit a local source image was built from,
// or "" for images built before the commit was recorded.
func imageSourceCommit(engineName, image string) string {
	result, err := proc.Run([]string{engineName, "run", "--rm", "--entrypoint", "cat", image, sourceCommitPath}, proc.Options{StdoutOnly: true})
	if err != nil || result.ExitCode != 0 {
		return ""
	}
	commit := strings.TrimSpace(result.Output)
	if !commitPattern.MatchString(commit) {
		return ""
	}
	return commit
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
	sources := make([][]byte, len(changes))
	for i, change := range changes {
		if change.useDefault {
			continue
		}
		data, err := json.MarshalIndent(change.source, "", "  ")
		if err != nil {
			return err
		}
		sources[i] = append(data, '\n')
	}
	// Write the compose file first, then the saved selections, restoring
	// everything already written if a later write fails so the compose file and
	// saved selections never disagree.
	var rollbacks []func()
	rollback := func(err error) error {
		for i := len(rollbacks) - 1; i >= 0; i-- {
			rollbacks[i]()
		}
		return err
	}
	if composeExists {
		if err := writeFileAtomic(s.ComposeFilePath(), []byte(updated), 0o644); err != nil {
			return err
		}
		rollbacks = append(rollbacks, func() { _ = writeFileAtomic(s.ComposeFilePath(), compose, 0o644) })
	}
	for i, change := range changes {
		path := s.sourcePath(change.spec.name)
		previous, readErr := os.ReadFile(path)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return rollback(readErr)
		}
		if change.useDefault {
			if readErr == nil {
				if err := os.Remove(path); err != nil {
					return rollback(err)
				}
				rollbacks = append(rollbacks, func() { _ = writeFileAtomic(path, previous, 0o600) })
			}
			continue
		}
		if err := writeFileAtomic(path, sources[i], 0o600); err != nil {
			return rollback(err)
		}
		if readErr != nil {
			rollbacks = append(rollbacks, func() { _ = os.Remove(path) })
		} else {
			rollbacks = append(rollbacks, func() { _ = writeFileAtomic(path, previous, 0o600) })
		}
	}
	for _, change := range changes {
		if change.useDefault {
			*change.spec.source = nil
		} else {
			*change.spec.source = &change.source
		}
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

// SourceRebuild records the images a RebuildSources call replaced under their
// tags. A nil *SourceRebuild replaced nothing.
type SourceRebuild struct {
	engineName string
	replaced   []replacedImage
}

type replacedImage struct{ tag, previous string }

// RebuildSources refreshes all saved source refs. The build nonce (see
// buildNonce) invalidates the clone layer when a moving ref has advanced, while
// base dependencies stay cached. If a build fails, images already rebuilt are
// restored. Callers must Restore the result if they don't go on to recreate the
// network, or DiscardPrevious once it no longer uses the previous images.
func (s *ComposeSandbox) RebuildSources() (*SourceRebuild, error) {
	rebuild := &SourceRebuild{engineName: engine.Get()}
	for _, spec := range s.sourceSpecs() {
		if !spec.buildsImage() {
			continue
		}
		tag := spec.tag(*spec.source)
		before := localImageID(rebuild.engineName, tag)
		nonce, _ := buildNonce(*spec.source)
		if err := buildServiceSource(rebuild.engineName, spec, *spec.source, nonce); err != nil {
			if restoreErr := rebuild.Restore(); restoreErr != nil {
				logger.Warning(fmt.Sprintf("Failed to restore the previous source images: %v", restoreErr))
			}
			return nil, err
		}
		if before != "" && localImageID(rebuild.engineName, tag) != before {
			rebuild.replaced = append(rebuild.replaced, replacedImage{tag: tag, previous: before})
		}
	}
	return rebuild, nil
}

// Restore points every rebuilt tag back at the image it had before the rebuild.
func (r *SourceRebuild) Restore() error {
	if r == nil {
		return nil
	}
	var errs []error
	for _, image := range r.replaced {
		errs = append(errs, restoreImage(r.engineName, image.previous, localImageID(r.engineName, image.tag), image.tag))
	}
	r.replaced = nil
	return errors.Join(errs...)
}

// ReplacedImages reports whether the rebuild replaced any existing image, so
// failing to recreate the network would need a Restore.
func (r *SourceRebuild) ReplacedImages() bool {
	return r != nil && len(r.replaced) > 0
}

// DiscardPrevious removes the images the rebuild replaced (best effort).
func (r *SourceRebuild) DiscardPrevious() {
	if r == nil {
		return
	}
	for _, image := range r.replaced {
		removeImage(r.engineName, image.previous)
	}
	r.replaced = nil
}

// dockerfileLabel records which Dockerfile built a local source image, so images
// built by an older CLI version can be detected.
const dockerfileLabel = "org.algorand.localnet.dockerfile"

func (spec sourceSpec) dockerfileHash() string {
	hash := sha256.Sum256([]byte(spec.dockerfile))
	return fmt.Sprintf("%x", hash[:12])
}

// EnsureSourceImages builds saved source selections whose local image is
// missing for the given container engine, e.g. before switching engines, and
// warns when an image was built from an older Dockerfile. Stale images are not
// rebuilt automatically because replacing algod's image clears all chain state.
func (s *ComposeSandbox) EnsureSourceImages(engineName string) error {
	for _, spec := range s.sourceSpecs() {
		if !spec.buildsImage() {
			continue
		}
		source := *spec.source
		result, err := proc.Run([]string{engineName, "image", "inspect", spec.tag(source),
			"--format", `{{index .Config.Labels "` + dockerfileLabel + `"}}`}, proc.Options{StdoutOnly: true})
		if err != nil {
			return err
		}
		if result.ExitCode == 0 {
			if strings.TrimSpace(result.Output) != spec.dockerfileHash() {
				logger.Warning(fmt.Sprintf("The local %s image was built by a different version of this CLI; "+
					"run `algorand localnet reset --update` to rebuild it", spec.name))
			}
			continue
		}
		// Inspect also fails when the engine itself is unavailable; only build
		// when the engine confirms the image doesn't exist.
		if err := ensureImageMissing(engineName, spec.tag(source), result.Output+result.Stderr); err != nil {
			return err
		}
		nonce, _ := buildNonce(source)
		if err := buildServiceSource(engineName, spec, source, nonce); err != nil {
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

// buildNonce keys the clone layer (and so every later layer) of a source build.
// It is derived from the commit the ref currently resolves to, so rebuilding an
// unchanged ref reuses the build cache while a moved ref fetches and rebuilds.
// If the ref can't be resolved locally (no git, private repo, ...), a unique
// nonce forces a fresh fetch instead, and resolved is false.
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

func buildServiceSource(engineName string, spec sourceSpec, source *ServiceSource, nonce string) error {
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
	_, err = proc.Run([]string{engineName, "build", "--tag", spec.tag(source),
		"--label", dockerfileLabel + "=" + spec.dockerfileHash(),
		"--build-arg", prefix + "_REPO=" + source.Repo,
		"--build-arg", prefix + "_REF=" + source.Ref,
		"--build-arg", "BUILD_NONCE=" + nonce, dir}, proc.Options{
		StdoutLogLevel: log.Info, BadReturnCodeErrorMessage: "Failed to build " + spec.name + " from source",
	})
	return err
}

// SnapshotConfiguration records the LocalNet's generated and saved
// configuration files. The returned function puts every one of them back as it
// was (removing files that did not exist), so a start that fails partway
// leaves the compose file, saved selections and network settings in agreement.
func (s *ComposeSandbox) SnapshotConfiguration() (restore func() error, err error) {
	paths := []string{
		s.ComposeFilePath(), s.ConduitFilePath(), s.AlgodConfigFilePath(),
		s.AlgodNetworkTemplateFilePath(), s.networkSettingsPath(),
	}
	for _, spec := range s.sourceSpecs() {
		paths = append(paths, s.sourcePath(spec.name))
	}
	type saved struct {
		data   []byte
		mode   os.FileMode
		exists bool
	}
	files := make([]saved, len(paths))
	for i, path := range paths {
		info, statErr := os.Stat(path)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return nil, statErr
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, readErr
		}
		files[i] = saved{data: data, mode: info.Mode().Perm(), exists: true}
	}
	return func() error {
		var errs []error
		for i, path := range paths {
			if files[i].exists {
				errs = append(errs, writeFileAtomic(path, files[i].data, files[i].mode))
			} else if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, err)
			}
		}
		return errors.Join(errs...)
	}, nil
}
