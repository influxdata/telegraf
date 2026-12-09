package commands

import "github.com/urfave/cli/v2"

// DocumentationApp describes the CLI for the documentation generator.
func DocumentationApp(goos string) *cli.App {
	description := "Use `telegraf help` (alias `telegraf h`) to list commands.\n" +
		"Pass `--help` or `-h` after any command to see its usage."
	if goos == "all" {
		description += "\nThe service command and service-related flags are Windows only."
	}
	return &cli.App{
		Name:        "telegraf",
		Usage:       "The plugin-driven server agent for collecting & reporting metrics.",
		Description: description,
		Flags:       RootFlags(goos),
		Commands:    getSubcommands(goos, commandActions{}),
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
func Subcommands(goos string, stores SecretStores, configCreate cli.ActionFunc, configFilesFor func(*cli.Context) ([]string, error)) []*cli.Command {
	secrets := secretActions{stores: stores}
	return getSubcommands(goos, commandActions{
		version:      versionAction,
		configCreate: configCreate,
		configCheck: func(ctx *cli.Context) error {
			return configCheckAction(ctx, configFilesFor)
		},
		configMigrate: func(ctx *cli.Context) error {
			return configMigrateAction(ctx, configFilesFor)
		},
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
