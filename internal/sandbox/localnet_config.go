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

	invalid := func(err error) (*LocalnetConfig, error) {
		return nil, fmt.Errorf("invalid LocalNet config %q: %w", path, err)
	}
	var config LocalnetConfig
	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return invalid(err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return invalid(fmt.Errorf("expected a single JSON object"))
	}
	for _, service := range []struct {
		name   string
		source *ServiceSource
	}{
		{"algodSource", config.AlgodSource},
		{"indexerSource", config.IndexerSource},
		{"conduitSource", config.ConduitSource},
	} {
		if service.source == nil {
			continue
		}
		if service.source.Image != "" {
			if service.source.Repo != "" || service.source.Ref != "" {
				return invalid(fmt.Errorf("%s.image cannot be combined with repo or ref", service.name))
			}
			if err := validateServiceImage(service.source.Image); err != nil {
				return invalid(fmt.Errorf("%s: %w", service.name, err))
			}
			continue
		}
		if service.source.Repo == "" && service.source.Ref == "" {
			return invalid(fmt.Errorf("%s must contain repo or ref, or image", service.name))
		}
		if service.source.Repo != "" {
			if err := validateSourceText(service.name+".repo", service.source.Repo); err != nil {
				return invalid(err)
			}
		}
		if service.source.Ref != "" {
			if err := validateSourceText(service.name+".ref", service.source.Ref); err != nil {
				return invalid(err)
			}
		}
	}
	if config.Name == nil && config.AlgodSource == nil && config.IndexerSource == nil && config.ConduitSource == nil && config.DevMode == nil && config.VFuture == nil {
		return invalid(fmt.Errorf("config must contain name, algodSource, indexerSource, conduitSource, devMode, or vFuture"))
	}
	return &config, nil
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
