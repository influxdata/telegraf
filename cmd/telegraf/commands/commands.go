package commands

import "github.com/urfave/cli/v2"

// AvailableCommands describes the CLI across all supported platforms for the documentation generator.
func AvailableCommands() *cli.Command {
	return &cli.Command{
		Name:        "telegraf",
		Flags:       RootFlags("all"),
		Subcommands: getSubcommands("all", commandActions{}),
	}
}

// RootFlags returns the platform-specific root flags used by the app in the main package.
func RootFlags(goos string) []cli.Flag {
	flags := append(getRunFlags(), getGlobalFlags()...)
	switch goos {
	case "all", "windows":
		flags = append(flags, windowsServiceFlags()...)
	}
	return flags
}

// Subcommands returns the platform-specific subcommands used by the app in the main package.
func Subcommands(goos string, stores SecretStores, configCreate cli.ActionFunc) []*cli.Command {
	secrets := secretActions{stores: stores}
	return getSubcommands(goos, commandActions{
		version:             versionAction,
		configCreate:        configCreate,
		configCheck:         configCheckAction,
		configMigrate:       configMigrateAction,
		secretsList:         secrets.secretsListAction,
		secretsGet:          secrets.secretsGetAction,
		secretsSet:          secrets.secretsSetAction,
		secretsRemove:       secrets.secretsRemoveAction,
		plugins:             pluginsAction,
		pluginsInputs:       pluginsInputsAction,
		pluginsOutputs:      pluginsOutputsAction,
		pluginsProcessors:   pluginsProcessorsAction,
		pluginsAggregators:  pluginsAggregatorsAction,
		pluginsSecretstores: pluginsSecretstoresAction,
		pluginsParsers:      pluginsParsersAction,
		pluginsSerializers:  pluginsSerializersAction,
		service:             getServiceActions(),
	})
}
