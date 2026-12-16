package commands

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joe-p/algorand-cli-go/internal/cli"
	"github.com/joe-p/algorand-cli-go/internal/clierr"
	"github.com/joe-p/algorand-cli-go/internal/conf"
	"github.com/joe-p/algorand-cli-go/internal/engine"
	"github.com/joe-p/algorand-cli-go/internal/log"
	"github.com/joe-p/algorand-cli-go/internal/proc"
	"github.com/joe-p/algorand-cli-go/internal/prompt"
	"github.com/joe-p/algorand-cli-go/internal/sandbox"
	"github.com/joe-p/algorand-cli-go/internal/versions"
)

var localnetLogger = log.New("algorand.cli.localnet")

// ServiceNames are the LocalNet compose services, in the order they're reported by `localnet status`.
var ServiceNames = []string{"algod", "conduit", "indexer-db", "indexer"}

// checkContainerEngine runs before every localnet subcommand.
func checkContainerEngine(_ *cli.Context, subcommand string) error {
	composeVersionResult, err := proc.Run(sandbox.ComposeVersionCommand(), proc.Options{})
	var notFound *clierr.CommandNotFound
	if errors.As(err, &notFound) {
		// this will only occur if the container engine isn't an executable in the user's path
		return clierr.New("Container engine not found; please install Docker or Podman and add to path.")
	} else if err != nil {
		return err
	}
	if composeVersionResult.ExitCode != 0 {
		return clierr.New("Container engine compose not found; please install Docker Compose or Podman Compose and add to path.")
	}

	minimumVersion := sandbox.MinComposeVersion()
	versionStr, err := versions.ExtractTriple(composeVersionResult.Output)
	versionOK := true
	if err == nil {
		versionOK, err = versions.IsMinimum(versionStr, minimumVersion)
	}
	if err != nil {
		localnetLogger.Warning(
			"Unable to extract compose version from output: \n"+
				strings.TrimSuffix(composeVersionResult.Output, "\n")+
				"\nPlease ensure a minimum of compose v"+minimumVersion+" is used",
			log.WithError(err),
		)
	} else if !versionOK {
		return clierr.New("Minimum compose version supported: v%s, installed = v%s\nPlease update your compose install",
			minimumVersion, versionStr)
	}

	if subcommand == "config" {
		return nil
	}
	_, err = proc.Run([]string{engine.Get(), "version"}, proc.Options{
		BadReturnCodeErrorMessage: "Container engine isn't running; please start it.",
	})
	return err
}

func configDirOption(help string) *cli.Option {
	return &cli.Option{
		Key:     "config_dir",
		Opts:    []string{"--config-dir", "-P"},
		Kind:    cli.Value,
		Metavar: "DIRECTORY",
		Help:    help,
		DefaultFunc: func() (any, bool) {
			value := conf.Getenv("ALGORAND_LOCALNET_CONFIG_DIR")
			return value, value != ""
		},
		Convert: func(value string) (string, error) {
			resolved, err := filepath.Abs(value)
			if err != nil {
				return "", err
			}
			info, err := os.Stat(resolved)
			if err != nil {
				return "", fmt.Errorf("Directory '%s' does not exist.", value) //nolint:staticcheck // matches click
			}
			if !info.IsDir() {
				return "", fmt.Errorf("Directory '%s' is a file.", value) //nolint:staticcheck // matches click
			}
			if real, err := filepath.EvalSymlinks(resolved); err == nil {
				resolved = real
			}
			return resolved, nil
		},
	}
}

func checkOption() *cli.Option {
	return &cli.Option{
		Key:  "check",
		Opts: []string{"--check"},
		Kind: cli.Flag,
		Help: "Force check the Docker registry for new LocalNet image versions, ignoring the version check cache.",
	}
}

func boolLabel(value bool) string {
	if value {
		return "True"
	}
	return "False"
}

// sandboxOrDefault returns the running sandbox if there is one, otherwise the default sandbox in configPath.
func sandboxOrDefault(configPath string) (*sandbox.ComposeSandbox, error) {
	sb, err := sandbox.FromEnvironment()
	if err != nil || sb != nil {
		return sb, err
	}
	return sandbox.New(sandbox.BaseName, configPath)
}

func runConfig(engineName string, force bool) error {
	if engineName == "" {
		current := engine.Get()
		choices := []string{"Docker", "Podman"}
		for i, choice := range choices {
			if strings.ToLower(choice) == current {
				choices[i] += " (Active)"
			}
		}
		selected := prompt.Select("Which container engine do you prefer?", choices)
		if selected < 0 {
			return clierr.New("No valid container engine selected. Aborting...")
		}
		engineName = engine.All[selected]
	}

	sb, err := sandbox.FromEnvironment()
	if err != nil {
		return err
	}
	hasActiveInstance := sb != nil && force
	if sb != nil && !force {
		hasActiveInstance, err = prompt.Confirm(
			fmt.Sprintf("Detected active localnet instance, would you like to restart it with '%s'?", engineName), true)
		if err != nil {
			return err
		}
	}
	if hasActiveInstance {
		if err := sb.ValidateConfiguration(); err != nil {
			return err
		}
		// Build any source images the new engine lacks before stopping LocalNet
		// or saving the engine, so a failed build leaves LocalNet unchanged.
		if err := sb.EnsureSourceImages(engineName); err != nil {
			return err
		}
		if err := sb.DownOrFail(); err != nil {
			return err
		}
		if err := engine.Save(engineName); err != nil {
			return err
		}
		// Named LocalNets are user-managed; don't overwrite their hand edits.
		if sb.Name == sandbox.BaseName {
			if err := sb.WriteComposeFile(); err != nil {
				return err
			}
		}
		if err := sb.Up(); err != nil {
			return err
		}
	} else if err := engine.Save(engineName); err != nil {
		return err
	}
	localnetLogger.Info("Container engine set to `" + engineName + "`")
	return nil
}

func runStart(name string, hasName bool, configPath string, devOverride *bool, force, check bool, localnetConfig *sandbox.LocalnetConfig) (err error) {
	if !hasName || name == sandbox.BaseName {
		name = sandbox.BaseName
		hasName = false
	}
	// Validate the target name, saved metadata, and selections before stopping
	// any running LocalNet or creating a directory.
	sb, err := sandbox.Open(name, configPath)
	if err != nil {
		return err
	}
	if err := sb.ValidateConfiguration(); err != nil {
		return err
	}
	var serviceChanges []*sandbox.ServiceChange
	if localnetConfig != nil {
		for _, service := range []struct {
			name   string
			source *sandbox.ServiceSource
		}{
			{"algod", localnetConfig.AlgodSource},
			{"indexer", localnetConfig.IndexerSource},
			{"conduit", localnetConfig.ConduitSource},
		} {
			if service.source != nil {
				change, err := sb.PrepareService(service.name, *service.source)
				if err != nil {
					return err
				}
				serviceChanges = append(serviceChanges, change)
			}
		}
	}

	status, err := sb.ComposeFileStatus()
	if err != nil {
		return err
	}
	settings := sb.Settings
	if localnetConfig != nil {
		if localnetConfig.DevMode != nil {
			settings.DevMode = localnetConfig.DevMode
		}
		if localnetConfig.VFuture != nil {
			settings.VFuture = localnetConfig.VFuture
		}
	}
	hasSettings := settings.DevMode != nil || settings.VFuture != nil
	// Older LocalNets may have a compose file but no network template. Network
	// settings are compared with and applied to the template, so ask for a
	// reset (which regenerates it) rather than failing on a missing or malformed file.
	templateFix := "run `algorand localnet reset` to regenerate its configuration"
	if hasName {
		templateFix = "restore the file, or delete the directory to recreate this LocalNet"
	}
	// A malformed template would otherwise surface as a bare JSON decode error.
	templateErr := func(err error) error {
		return clierr.New("Unable to use network template %s: %v; %s",
			sb.AlgodNetworkTemplateFilePath(), err, templateFix)
	}
	if status != sandbox.Missing {
		if err := sb.ValidateNetworkTemplate(); err != nil {
			if status == sandbox.OutOfDate && !hasName {
				localnetLogger.Warning("LocalNet definition is out of date; please run `algorand localnet reset`")
			}
			if errors.Is(err, os.ErrNotExist) {
				if hasSettings {
					return clierr.New("LocalNet in %s has no algod_network_template.json, which is needed to apply "+
						"devMode/vFuture; %s", sb.Directory, templateFix)
				}
				return clierr.New("LocalNet in %s has no algod_network_template.json; %s", sb.Directory, templateFix)
			}
			return templateErr(err)
		}
	}
	baseSettings := settings
	if hasSettings {
		// Explicit CLI dev flags override the JSON and saved settings. Without
		// an explicit flag, the saved value must not be replaced by a default.
		if devOverride != nil {
			settings.DevMode = devOverride
		}
	}

	// Changing genesis settings or the image of any service on an existing
	// network leaves the remaining services out of sync with the chain, so the
	// whole network has to be recreated. Ask before building or stopping anything.
	var resetReasons []string
	// devOnlyChange is set when the only settings change comes from an explicit
	// --dev/--no-dev flag. Like a DevMode change without saved settings, it may
	// be declined while still starting the existing network.
	devOnlyChange := false
	if status != sandbox.Missing {
		if hasSettings {
			settingsChanged, err := sb.NetworkSettingsChanged(settings)
			if err != nil {
				return templateErr(err)
			}
			baseChanged := settingsChanged
			if settingsChanged && devOverride != nil {
				if baseChanged, err = sb.NetworkSettingsChanged(baseSettings); err != nil {
					return templateErr(err)
				}
			}
			if baseChanged {
				resetReasons = append(resetReasons, "devMode/vFuture")
			} else if settingsChanged {
				devOnlyChange = true
			}
		}
		for _, change := range serviceChanges {
			if change.ChangesDefinition() {
				resetReasons = append(resetReasons, change.Service()+" source")
			}
		}
	}
	resetRequired := len(resetReasons) > 0
	if resetRequired && !force {
		confirmed, err := prompt.Confirm(fmt.Sprintf("Changing LocalNet %s requires recreating the network and clearing all chain state. Continue?",
			strings.Join(resetReasons, ", ")), true)
		if err != nil {
			return err
		}
		if !confirmed {
			return clierr.New("LocalNet configuration was not changed")
		}
	}
	if devOnlyChange {
		restart := resetRequired || force
		if !restart {
			restart, err = prompt.Confirm(fmt.Sprintf("Would you like to restart 'LocalNet' to apply 'DevMode' flag set to '%s'? "+
				"Otherwise, the next `algorand localnet reset` will restart with the new flag", boolLabel(*settings.DevMode)), true)
			if err != nil {
				return err
			}
		}
		// Declining still starts LocalNet, keeping the existing network.
		resetRequired = restart
	}

	// Check for running (including legacy) LocalNets before any slow source
	// build, so an error here doesn't come after minutes of building.
	active, err := sandbox.FromEnvironment()
	if err != nil {
		return err
	}
	// Ask now, but only stop the other LocalNet once this one's configuration
	// has been applied, so a failure before then leaves it running. A failure
	// after stopping it restarts it.
	// Another LocalNet (including one with the same name in another config
	// directory) uses the same ports, so it has to be stopped first.
	stopActive := active != nil && !sandbox.SameDirectory(active.Directory, sb.Directory)
	if stopActive {
		localnetLogger.Debug("LocalNet is already running.")
		stop := force
		if !force {
			stop, err = prompt.Confirm("This will stop any running Algorand LocalNet instance. Are you sure?", true)
			if err != nil {
				return err
			}
		}
		if !stop {
			return clierr.New("LocalNet is already running. Please stop it first")
		}
	}

	// A build can move an existing tag to a new image, and the steps below
	// rewrite the compose file, saved selections and network settings. Until
	// the network is deliberately recreated, any failure or early return must
	// put the previous images and configuration back; otherwise a later plain
	// start would run a mismatched configuration or silently recreate
	// containers from the new image and lose chain state.
	committed := false
	var restoreConfiguration func() error
	// stoppedActive is the other LocalNet this start stopped, restarted if the
	// start then fails before this LocalNet is brought up.
	var stoppedActive *sandbox.ComposeSandbox
	// targetStopped records that a partially started target was already stopped
	// while handling a failed compose up.
	targetStopped := false
	defer func() {
		if err == nil {
			return
		}
		defer func() {
			if stoppedActive == nil {
				return
			}
			// A failed compose up can leave some target containers running and
			// occupying the ports needed by the previously active LocalNet.
			if committed && !targetStopped {
				if stopErr := sb.Stop(); stopErr != nil {
					localnetLogger.Warning(fmt.Sprintf("Failed to stop the partially started LocalNet %s: %v", sb.Name, stopErr))
				}
			}
			if restartErr := stoppedActive.Up(); restartErr != nil {
				localnetLogger.Warning(fmt.Sprintf("Failed to restart the previously running LocalNet %s: %v", stoppedActive.Name, restartErr))
			}
		}()
		if committed {
			return
		}
		if restoreConfiguration != nil {
			if restoreErr := restoreConfiguration(); restoreErr != nil {
				localnetLogger.Warning(fmt.Sprintf("Failed to restore the previous LocalNet configuration: %v", restoreErr))
			}
		}
		for _, change := range serviceChanges {
			if change.ImageReplaced() {
				if restoreErr := sb.RestorePreviousImage(change); restoreErr != nil {
					localnetLogger.Warning(fmt.Sprintf("Failed to restore the previous %s image: %v", change.Service(), restoreErr))
				}
			}
		}
	}()

	// Build before stopping any running LocalNet so a failed build leaves it running.
	var rebuilt []*sandbox.ServiceChange
	for _, change := range serviceChanges {
		if err := sb.BuildServiceChange(change); err != nil {
			return err
		}
		if status != sandbox.Missing && !change.ChangesDefinition() && change.ImageReplaced() {
			rebuilt = append(rebuilt, change)
		}
	}
	// A rebuild of an unchanged selection picked up new commits (or a new
	// Dockerfile). Using it means recreating the network, so ask first and keep
	// the previous image if declined.
	if len(rebuilt) > 0 && !resetRequired {
		names := make([]string, len(rebuilt))
		for i, change := range rebuilt {
			names[i] = change.Service()
		}
		apply := force
		if !force {
			apply, err = prompt.Confirm(fmt.Sprintf("The rebuilt %s image contains source changes. Using it requires recreating "+
				"the network and clearing all chain state. Continue?", strings.Join(names, ", ")), true)
			if err != nil {
				return err
			}
		}
		if apply {
			resetRequired = true
		} else {
			for _, change := range rebuilt {
				if err := sb.RestorePreviousImage(change); err != nil {
					return err
				}
				localnetLogger.Info(fmt.Sprintf("Keeping the previous %s image", change.Service()))
			}
		}
	}

	if err := sb.EnsureDirectory(); err != nil {
		return err
	}
	if restoreConfiguration, err = sb.SnapshotConfiguration(); err != nil {
		return err
	}

	if status == sandbox.Missing {
		// Save the selections first so the new compose file is written with them.
		if err := sb.ApplyServiceChanges(serviceChanges); err != nil {
			return err
		}
		sb.CheckForNewImageVersions(check)
	}
	switch {
	case status == sandbox.Missing:
		localnetLogger.Debug("LocalNet compose file does not exist yet; writing it out for the first time")
		if err := sb.WriteComposeFile(); err != nil {
			return err
		}
		if hasName {
			localnetLogger.Info(fmt.Sprintf("The named LocalNet configuration has been created in %s. \n"+
				"You can edit the configuration by changing those files. "+
				"Running `algorand localnet reset` will ensure the configuration is applied", sb.Directory))
		}
	case status == sandbox.UpToDate:
		localnetLogger.Debug("LocalNet compose file does not require updating")
	case status == sandbox.OutOfDate && !hasName:
		localnetLogger.Warning("LocalNet definition is out of date; please run `algorand localnet reset`")
	}
	if hasName {
		localnetLogger.Info("A named LocalNet is running, update checks are disabled. If you wish to synchronize " +
			"with the latest version, run `algorand localnet reset --update`")
	}
	if status != sandbox.Missing {
		if err := sb.ApplyServiceChanges(serviceChanges); err != nil {
			return err
		}
		// Check after the selections are saved, so only services still using
		// the published default images are checked.
		sb.CheckForNewImageVersions(check)
	}

	if hasSettings {
		if err := sb.SetNetworkSettings(settings); err != nil {
			return templateErr(err)
		}
		if devOnlyChange && !resetRequired {
			localnetLogger.Info(fmt.Sprintf("Refreshed 'DevMode' flag to '%s'", boolLabel(*settings.DevMode)))
		}
	} else {
		devMode := true
		if devOverride != nil {
			devMode = *devOverride
		}
		currentDevMode, err := sb.IsAlgodDevMode()
		if err != nil {
			return err
		}
		if devOverride != nil {
			// An explicit flag is saved like devMode from a config file, so it
			// survives configuration regeneration whether or not other network
			// settings were saved before.
			if err := sb.SetNetworkSettings(sandbox.NetworkSettings{DevMode: devOverride}); err != nil {
				return err
			}
		}
		if currentDevMode != devMode {
			if devOverride == nil {
				if err := sb.SetAlgodDevMode(devMode); err != nil {
					return err
				}
			}
			// A new network starts with the flag already set; there is nothing to restart.
			if status != sandbox.Missing {
				localnetLogger.Info(fmt.Sprintf("Refreshed 'DevMode' flag to '%s'", boolLabel(devMode)))
			}
			if !resetRequired && status != sandbox.Missing {
				// --force skips the prompt, but only an explicit --dev/--no-dev
				// approves recreating the network; the implied default must
				// not wipe chain state unasked.
				restart := force && devOverride != nil
				if !force {
					restart, err = prompt.Confirm(fmt.Sprintf("Would you like to restart 'LocalNet' to apply 'DevMode' flag set to '%s'? "+
						"Otherwise, the next `algorand localnet reset` will restart with the new flag", boolLabel(devMode)), true)
					if err != nil {
						return err
					}
				}
				if !restart && force {
					localnetLogger.Info(fmt.Sprintf("Not restarting LocalNet; the next `algorand localnet reset` will apply 'DevMode' flag set to '%s'", boolLabel(devMode)))
				}
				// Declining still starts LocalNet, keeping the existing network.
				resetRequired = restart
			}
		}
	}

	if stopActive {
		if err := active.Stop(); err != nil {
			return err
		}
		stoppedActive = active
	}

	if resetRequired && status != sandbox.Missing {
		// A failed Down leaves the existing network in place, so the deferred
		// rollback still restores its images and configuration.
		if err := sb.DownOrFail(); err != nil {
			return err
		}
	}
	newLocalnet := status == sandbox.Missing
	if !newLocalnet {
		// From here the existing network is recreated with the new images, so
		// the images they replaced are no longer needed.
		committed = true
		for _, change := range serviceChanges {
			sb.DiscardPreviousImage(change)
		}
	}
	if err := sb.Up(); err != nil {
		if newLocalnet || resetRequired {
			// A failed compose up can leave some containers running. Stop them
			// before the deferred rollback removes a new compose file, or before
			// restarting another LocalNet that needs the same ports.
			if stopErr := sb.Stop(); stopErr != nil {
				localnetLogger.Warning(fmt.Sprintf("Failed to stop the partially started LocalNet %s: %v", sb.Name, stopErr))
			} else {
				targetStopped = true
			}
		}
		return err
	}
	if newLocalnet {
		committed = true
		for _, change := range serviceChanges {
			sb.DiscardPreviousImage(change)
		}
	}
	return nil
}

func runStop(legacy bool) error {
	if legacy {
		return sandbox.StopLegacy()
	}
	sb, err := sandbox.FromEnvironment()
	if err != nil {
		return err
	}
	if sb == nil {
		localnetLogger.Debug("LocalNet is not running; run `algorand localnet start` to start the Algorand LocalNet")
		return nil
	}
	status, err := sb.ComposeFileStatus()
	if err != nil {
		return err
	}
	if status != sandbox.Missing {
		return sb.Stop()
	}
	return nil
}

func runReset(update bool, configPath string, check bool) error {
	sb, err := sandboxOrDefault(configPath)
	if err != nil {
		return err
	}
	if err := sb.ValidateConfiguration(); err != nil {
		return err
	}
	status, err := sb.ComposeFileStatus()
	if err != nil {
		return err
	}
	switch {
	case status == sandbox.Missing:
		localnetLogger.Debug("Existing LocalNet not found; creating from scratch...")
		var rebuild *sandbox.SourceRebuild
		if update {
			if rebuild, err = sb.RebuildSources(); err != nil {
				return err
			}
		}
		if err := sb.WriteComposeFile(); err != nil {
			if rebuild != nil {
				restoreSourceImages(rebuild)
			}
			return err
		}
		if update {
			if err := sb.Pull(); err != nil {
				if rebuild != nil {
					restoreSourceImages(rebuild)
				}
				return err
			}
			rebuild.DiscardPrevious()
		}
	case sb.Name == sandbox.BaseName:
		var rebuild *sandbox.SourceRebuild
		if update {
			// Build before stopping LocalNet so a failed build leaves it running.
			if rebuild, err = sb.RebuildSources(); err != nil {
				return err
			}
		}
		// Also rewrite a compose file that still uses the project name from
		// before names were hashed by directory. When it will be rewritten,
		// failing to remove the old containers is fatal: a new project name
		// could otherwise leave the old project's containers behind.
		rewriteCompose := status != sandbox.UpToDate || !sb.HasCurrentProjectName()
		if err := downAfterRebuild(sb, rebuild, rewriteCompose); err != nil {
			return err
		}
		if rewriteCompose {
			localnetLogger.Info("Syncing LocalNet configuration")
			if err := sb.WriteComposeFile(); err != nil {
				return err
			}
		}
		if update {
			if err := sb.Pull(); err != nil {
				return err
			}
		} else {
			sb.CheckForNewImageVersions(check)
		}
	case update:
		confirmed, err := prompt.Confirm(fmt.Sprintf("A named LocalNet is running, are you sure you want to reset "+
			"the LocalNet configuration in %s?\nThis will stop the running LocalNet and overwrite any changes "+
			"you've made to the configuration", sb.Directory), true)
		if err != nil {
			return err
		}
		if !confirmed {
			return clierr.New("LocalNet configuration has not been reset")
		}
		rebuild, err := sb.RebuildSources()
		if err != nil {
			return err
		}
		if err := downAfterRebuild(sb, rebuild, true); err != nil {
			return err
		}
		if err := sb.WriteComposeFile(); err != nil {
			return err
		}
		if err := sb.Pull(); err != nil {
			return err
		}
	default:
		if err := sb.Down(); err != nil {
			return err
		}
	}
	return sb.Up()
}

func restoreSourceImages(rebuild *sandbox.SourceRebuild) {
	if restoreErr := rebuild.Restore(); restoreErr != nil {
		localnetLogger.Warning(fmt.Sprintf("Failed to restore the previous source images: %v", restoreErr))
	}
}

// downAfterRebuild removes LocalNet's containers after a source rebuild. If that
// fails after images were replaced, the rebuilt tags are pointed back at their previous images, so a later
// plain start doesn't recreate containers from the new images and lose chain
// state. When mustRemove is set, a failing down is also fatal because the compose
// file will be rewritten (e.g. to migrate the project name). Otherwise the
// previous images are no longer used and are removed.
func downAfterRebuild(sb *sandbox.ComposeSandbox, rebuild *sandbox.SourceRebuild, mustRemove bool) error {
	if !rebuild.ReplacedImages() && !mustRemove {
		// Nothing to roll back or rewrite, so like the Python CLI a failing down is ignored.
		return sb.Down()
	}
	if err := sb.DownOrFail(); err != nil {
		if rebuild.ReplacedImages() {
			restoreSourceImages(rebuild)
		}
		return err
	}
	rebuild.DiscardPrevious()
	return nil
}

func runStatus(check bool) error {
	sb, err := sandboxOrDefault("")
	if err != nil {
		return err
	}
	sb.CheckForNewImageVersions(check)

	localnetLogger.Info("# container engine")
	localnetLogger.Info("Name: " + log.Bold(engine.Get()) + " (change with `algorand localnet config`)")

	ps, err := sb.PS("")
	if err != nil {
		return err
	}
	psByName := map[string]sandbox.ServiceInfo{}
	for _, stats := range ps {
		psByName[stats.Service()] = stats
	}
	// if any of the required containers does not exist (ie it's not just stopped but hasn't even been created),
	// then they will be missing from the output
	if len(psByName) != len(ServiceNames) || slices.ContainsFunc(ServiceNames, func(name string) bool {
		_, ok := psByName[name]
		return !ok
	}) {
		return clierr.New("LocalNet has not been initialized yet, please run 'algorand localnet start'")
	}

	outputByName := map[string][]sandbox.StatusEntry{}
	for _, name := range ServiceNames {
		status := "Not running"
		if psByName[name].State() == "running" {
			status = "Running"
		}
		outputByName[name] = []sandbox.StatusEntry{{Key: "Status", Value: status}}
	}
	// fill out the remaining algod and indexer values
	for _, service := range []struct {
		name  string
		fetch func(sandbox.ServiceInfo) []sandbox.StatusEntry
	}{{"algod", sandbox.FetchAlgodStatus}, {"indexer", sandbox.FetchIndexerStatus}} {
		if outputByName[service.name][0].Value == "Running" {
			outputByName[service.name] = updateEntries(outputByName[service.name], service.fetch(psByName[service.name]))
		}
	}

	allRunning := true
	for _, name := range ServiceNames {
		localnetLogger.Info(log.Bold("# " + name + " status"))
		for _, entry := range outputByName[name] {
			localnetLogger.Info(log.Bold(entry.Key+":") + " " + entry.Value)
		}
		allRunning = allRunning && outputByName[name][0].Value == "Running"
	}

	// return non-zero if any container is not running
	if !allRunning {
		return clierr.New("At least one container isn't running; execute `algorand localnet start` to start the LocalNet")
	}
	return nil
}

// updateEntries merges updates into entries like Python's dict.update: existing keys keep their position.
func updateEntries(entries, updates []sandbox.StatusEntry) []sandbox.StatusEntry {
	for _, update := range updates {
		i := slices.IndexFunc(entries, func(entry sandbox.StatusEntry) bool { return entry.Key == update.Key })
		if i >= 0 {
			entries[i].Value = update.Value
		} else {
			entries = append(entries, update)
		}
	}
	return entries
}

func runLogs(follow bool, tail string) error {
	sb, err := sandbox.New(sandbox.BaseName, "")
	if err != nil {
		return err
	}
	color := log.ColorPreference()
	return sb.Logs(follow, color != nil && !*color, tail)
}

func localnetCommand() *cli.Command {
	return &cli.Command{
		Name:      "localnet",
		ShortHelp: "Manage the Algorand LocalNet.",
		Before:    checkContainerEngine,
		Commands: []*cli.Command{
			{
				Name:      "config",
				ShortHelp: "Configure the container engine for Algorand LocalNet.",
				Help:      "Set the default container engine for use by Algorand CLI to run LocalNet images.",
				Options: []*cli.Option{{
					Key:  "force",
					Opts: []string{"--force", "-f"},
					Kind: cli.Flag,
					Help: "Skip confirmation prompts. Defaults to 'yes' to all prompts.",
				}},
				Arguments: []*cli.Argument{{Key: "engine", Metavar: "[docker|podman]", Choices: engine.All}},
				Run: func(ctx *cli.Context) error {
					engineName, _ := ctx.String("engine")
					return runConfig(engineName, ctx.Bool("force"))
				},
			},
			{
				Name:      "start",
				ShortHelp: "Start the Algorand LocalNet.",
				Options: []*cli.Option{
					{
						Key:  "name",
						Opts: []string{"--name", "-n"},
						Kind: cli.Value,
						Help: "Specify a name for a custom LocalNet instance. " +
							"Algorand will not manage the configuration of named LocalNet instances, " +
							"allowing developers to configure it in any way they need. Defaults to 'sandbox'.",
					},
					{
						Key:     "localnet_config",
						Opts:    []string{"--config"},
						Kind:    cli.Value,
						Metavar: "FILE",
						Help: "Load LocalNet settings from a JSON file. " +
							"Accepts a name, devMode/vFuture toggles, and algodSource, indexerSource, or conduitSource objects with repo/ref or image. " +
							"Settings are saved per LocalNet; only repo/ref selections build an image.",
					},
					configDirOption("Specify the custom localnet configuration directory. Defaults to '~/.config' " +
						`on UNIX and 'C:\\Users\\USERNAME\\AppData\\Roaming' on Windows.`),
					{
						Key:           "dev",
						Opts:          []string{"--dev", "-d"},
						SecondaryOpts: []string{"--no-dev"},
						Kind:          cli.BoolPair,
						Help: "Control whether to launch 'algod' in developer mode or not. " +
							"Overrides JSON/saved devMode; defaults to 'yes' when not configured.",
					},
					{
						Key:  "force",
						Opts: []string{"--force"},
						Kind: cli.Flag,
						Help: "Skip confirmation prompts, including stopping another running LocalNet and " +
							"restarting/recreating LocalNet to apply changes. Recreating an existing network clears all chain state.",
					},
					checkOption(),
				},
				Run: func(ctx *cli.Context) error {
					name, hasName := ctx.String("name")
					configPath, _ := ctx.String("config_dir")
					var localnetConfig *sandbox.LocalnetConfig
					if path, supplied := ctx.String("localnet_config"); supplied {
						if strings.TrimSpace(path) == "" {
							return clierr.New("--config must not be blank")
						}
						var err error
						localnetConfig, err = sandbox.ReadLocalnetConfig(path)
						if err != nil {
							return clierr.New("%s", err)
						}
						if localnetConfig.Name != nil && !hasName {
							if err := sandbox.ValidateLocalnetConfigName(path, *localnetConfig.Name); err != nil {
								return clierr.New("%s", err)
							}
							name, hasName = *localnetConfig.Name, true
						}
					}
					var devOverride *bool
					if value, supplied := ctx.Value("dev"); supplied {
						dev := value.(bool)
						devOverride = &dev
					}
					return runStart(name, hasName, configPath, devOverride, ctx.Bool("force"), ctx.Bool("check"), localnetConfig)
				},
			},
			{
				Name:      "stop",
				ShortHelp: "Stop the Algorand LocalNet.",
				Options: []*cli.Option{{
					Key:  "legacy",
					Opts: []string{"--legacy"},
					Kind: cli.Flag,
					Help: "Stop a legacy algokit LocalNet instance.",
				}},
				Run: func(ctx *cli.Context) error { return runStop(ctx.Bool("legacy")) },
			},
			{
				Name:      "reset",
				ShortHelp: "Reset the Algorand LocalNet.",
				Options: []*cli.Option{
					{
						Key:           "update",
						Opts:          []string{"--update"},
						SecondaryOpts: []string{"--no-update"},
						Kind:          cli.BoolPair,
						Help:          "Enable or disable updating to the latest available LocalNet version, default: don't update",
					},
					configDirOption("Specify the custom localnet configuration directory."),
					checkOption(),
				},
				Run: func(ctx *cli.Context) error {
					configPath, _ := ctx.String("config_dir")
					return runReset(ctx.Bool("update"), configPath, ctx.Bool("check"))
				},
			},
			{
				Name:      "status",
				ShortHelp: "Check the status of the Algorand LocalNet.",
				Options:   []*cli.Option{checkOption()},
				Run:       func(ctx *cli.Context) error { return runStatus(ctx.Bool("check")) },
			},
			{
				Name: "console",
				ShortHelp: "Run the Algorand goal CLI against the Algorand LocalNet via a Bash console so you can " +
					"execute multiple goal commands and/or interact with a filesystem.",
				Run: func(*cli.Context) error { return runGoal(true, false, nil) },
			},
			{
				Name:      "logs",
				ShortHelp: "See the output of the Docker containers.",
				Options: []*cli.Option{
					{
						Key:  "follow",
						Opts: []string{"--follow", "-f"},
						Kind: cli.Flag,
						Help: "Follow log output.",
					},
					{
						Key:         "tail",
						Opts:        []string{"--tail"},
						Kind:        cli.Value,
						Default:     "all",
						ShowDefault: true,
						Help:        "Number of lines to show from the end of the logs for each container.",
					},
				},
				Run: func(ctx *cli.Context) error {
					tail, _ := ctx.String("tail")
					return runLogs(ctx.Bool("follow"), tail)
				},
			},
		},
	}
}
