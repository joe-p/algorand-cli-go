package sandbox

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// LocalnetConfig contains user-supplied LocalNet settings. Settings are saved
// with the instance, so the input file is not needed on later starts.
type LocalnetConfig struct {
	Name          *string        `json:"name,omitempty"`
	AlgodSource   *AlgodSource   `json:"algodSource,omitempty"`
	IndexerSource *ServiceSource `json:"indexerSource,omitempty"`
	ConduitSource *ServiceSource `json:"conduitSource,omitempty"`
	DevMode       *bool          `json:"devMode,omitempty"`
	VFuture       *bool          `json:"vFuture,omitempty"`
}

// ReadLocalnetConfig validates the file before any LocalNet is changed. The
// name's value is validated separately, by ValidateLocalnetConfigName.
// Relative paths are resolved against the CLI's working directory.
func ReadLocalnetConfig(path string) (*LocalnetConfig, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("cannot read LocalNet config %q: %w", path, err)
	}
	defer file.Close()

	// Raw values distinguish omitted fields and objects from explicit nulls,
	// blanks, and wrong JSON types.
	type sourceConfig struct {
		Repo  json.RawMessage `json:"repo"`
		Ref   json.RawMessage `json:"ref"`
		Image json.RawMessage `json:"image"`
	}
	var input struct {
		Name    json.RawMessage `json:"name"`
		Algod   json.RawMessage `json:"algodSource"`
		Indexer json.RawMessage `json:"indexerSource"`
		Conduit json.RawMessage `json:"conduitSource"`
		DevMode json.RawMessage `json:"devMode"`
		VFuture json.RawMessage `json:"vFuture"`
	}
	invalid := func(err error) (*LocalnetConfig, error) {
		return nil, fmt.Errorf("invalid LocalNet config %q: %w", path, err)
	}
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil {
		return invalid(err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return invalid(fmt.Errorf("expected a single JSON object"))
	}
	parseString := func(raw json.RawMessage, field string) (string, bool, error) {
		if len(raw) == 0 {
			return "", false, nil
		}
		if string(raw) == "null" {
			return "", false, fmt.Errorf("%s must be a string", field)
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return "", false, fmt.Errorf("%s must be a string", field)
		}
		return value, true, nil
	}
	config := &LocalnetConfig{}
	if len(input.Name) != 0 {
		value, _, err := parseString(input.Name, "name")
		if err != nil {
			return invalid(err)
		}
		// The name's value is checked only when it is used (see
		// ValidateLocalnetConfigName), since an explicit --name overrides it.
		config.Name = &value
	}
	for _, field := range []struct {
		name   string
		value  json.RawMessage
		target **bool
	}{
		{"devMode", input.DevMode, &config.DevMode},
		{"vFuture", input.VFuture, &config.VFuture},
	} {
		if len(field.value) != 0 {
			var value bool
			if string(field.value) == "null" || json.Unmarshal(field.value, &value) != nil {
				return invalid(fmt.Errorf("%s must be a boolean", field.name))
			}
			*field.target = &value
		}
	}
	for _, service := range []struct {
		name   string
		value  json.RawMessage
		target **ServiceSource
	}{
		{"algodSource", input.Algod, &config.AlgodSource},
		{"indexerSource", input.Indexer, &config.IndexerSource},
		{"conduitSource", input.Conduit, &config.ConduitSource},
	} {
		if len(service.value) == 0 {
			continue
		}
		if string(service.value) == "null" {
			return invalid(fmt.Errorf("%s must be an object with repo, ref, or image", service.name))
		}
		var sourceInput sourceConfig
		serviceDecoder := json.NewDecoder(strings.NewReader(string(service.value)))
		serviceDecoder.DisallowUnknownFields()
		if err := serviceDecoder.Decode(&sourceInput); err != nil {
			return invalid(fmt.Errorf("%s must be an object with repo, ref, or image: %w", service.name, err))
		}
		repo, hasRepo, err := parseString(sourceInput.Repo, service.name+".repo")
		if err != nil {
			return invalid(err)
		}
		ref, hasRef, err := parseString(sourceInput.Ref, service.name+".ref")
		if err != nil {
			return invalid(err)
		}
		if len(sourceInput.Image) != 0 {
			if hasRepo || hasRef {
				return invalid(fmt.Errorf("%s.image cannot be combined with repo or ref", service.name))
			}
			image, _, err := parseString(sourceInput.Image, service.name+".image")
			if err != nil {
				return invalid(err)
			}
			if err := validateServiceImage(image); err != nil {
				return invalid(fmt.Errorf("%s: %w", service.name, err))
			}
			*service.target = &ServiceSource{Image: image}
			continue
		}
		if !hasRepo && !hasRef {
			return invalid(fmt.Errorf("%s must contain repo or ref, or image", service.name))
		}
		source := &ServiceSource{}
		if hasRepo {
			if err := validateSourceText(service.name+".repo", repo); err != nil {
				return invalid(err)
			}
			source.Repo = repo
		}
		if hasRef {
			if err := validateSourceText(service.name+".ref", ref); err != nil {
				return invalid(err)
			}
			source.Ref = ref
		}
		*service.target = source
	}
	if config.Name == nil && config.AlgodSource == nil && config.IndexerSource == nil && config.ConduitSource == nil && config.DevMode == nil && config.VFuture == nil {
		return invalid(fmt.Errorf("config must contain name, algodSource, indexerSource, conduitSource, devMode, or vFuture"))
	}
	return config, nil
}

// ValidateLocalnetConfigName checks the name from the LocalNet config at path
// before it is used to select a LocalNet.
func ValidateLocalnetConfigName(path, name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("invalid LocalNet config %q: name must not be blank", path)
	}
	if err := ValidateLocalnetName(name); err != nil {
		return fmt.Errorf("invalid LocalNet config %q: %w", path, err)
	}
	return nil
}
