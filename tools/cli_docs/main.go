package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/urfave/cli/v2"

	"github.com/influxdata/telegraf/cmd/telegraf/commands"
)

// The upstream document template uses man-page headings and unrestricted formatting.
const markdownLint = "<!-- markdownlint-disable MD012 MD013 MD025 MD034 MD040 -->\n\n"

func main() {
	goos := flag.String("os", "all", "target GOOS or all")
	format := flag.String("format", "markdown", "output format: markdown or man")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "Usage: %s [options] <output-path>\n", os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(1)
	}

	app := commands.DocumentationApp(*goos)
	addCommandDetails(app.Name, app.Commands)

	var output string
	var err error
	switch *format {
	case "markdown":
		output, err = app.ToMarkdown()
		output = markdownLint + output
	case "man":
		output, err = app.ToMan()
	default:
		fmt.Fprintf(os.Stderr, "unsupported documentation format %q\n", *format)
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate CLI documentation: %v\n", err)
		os.Exit(1)
	}

	if err := os.WriteFile(flag.Arg(0), []byte(strings.TrimRight(output, "\n")+"\n"), 0o640); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// The urfave CLI document renderer reads Usage and UsageText but omits
// Description and ArgsUsage. Include those help fields in the docs-only app.
func addCommandDetails(parent string, cliCommands []*cli.Command) {
	for _, command := range cliCommands {
		path := parent + " " + command.Name
		if command.ArgsUsage != "" {
			command.Usage += "\n\n`" + path + " " + command.ArgsUsage + "`"
		}
		if command.Description != "" {
			lines := strings.Split(strings.TrimSpace(command.Description), "\n")
			for i, line := range lines {
				lines[i] = strings.TrimSpace(line)
			}
			command.Usage += "\n\n" + strings.Join(lines, "\n")
		}
		addCommandDetails(path, command.Subcommands)
	}
}
