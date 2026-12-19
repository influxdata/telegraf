//go:generate ../../../tools/readme_config_includer/generator
package pf

import (
	"bufio"
	_ "embed"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/plugins/common/sudo"
	"github.com/influxdata/telegraf/plugins/inputs"
)

//go:embed sample.conf
var sampleConfig string

var (
	errParseHeader     = fmt.Errorf("cannot find header in %s output", pfctlCommand)
	anyTableHeaderRE   = regexp.MustCompile("^[A-Z]")
	stateTableRE       = regexp.MustCompile(`^  (.*?)\s+(\d+)`)
	counterTableRE     = regexp.MustCompile(`^  (.*?)\s+(\d+)`)
	execLookPath       = exec.LookPath
	execCommand        = exec.Command
	pfctlOutputStanzas = []*pfctlOutputStanza{
		{
			headerRE:  regexp.MustCompile("^State Table"),
			parseFunc: parseStateTable,
		},
		{
			headerRE:  regexp.MustCompile("^Counters"),
			parseFunc: parseCounterTable,
		},
	}
	stateTable = []*entry{
		{"entries", "current entries"},
		{"searches", "searches"},
		{"inserts", "inserts"},
		{"removals", "removals"},
	}
	counterTable = []*entry{
		{"match", "match"},
		{"bad-offset", "bad-offset"},
		{"fragment", "fragment"},
		{"short", "short"},
		{"normalize", "normalize"},
		{"memory", "memory"},
		{"bad-timestamp", "bad-timestamp"},
		{"congestion", "congestion"},
		{"ip-option", "ip-option"},
		{"proto-cksum", "proto-cksum"},
		{"state-mismatch", "state-mismatch"},
		{"state-insert", "state-insert"},
		{"state-limit", "state-limit"},
		{"src-limit", "src-limit"},
		{"synproxy", "synproxy"},
	}
)

const (
	measurement  = "pf"
	pfctlCommand = "pfctl"
)

type PF struct {
	UseSudo bool `toml:"use_sudo"`

	pfctlCommand string
	pfctlArgs    []string
	infoFunc     func() (string, error)
}

type pfctlOutputStanza struct {
	headerRE  *regexp.Regexp
	parseFunc func([]string, map[string]any) error
}

type entry struct {
	field      string
	pfctlTitle string
}

func (*PF) SampleConfig() string {
	return sampleConfig
}

func (pf *PF) Gather(acc telegraf.Accumulator) error {
	if pf.pfctlCommand == "" {
		var err error
		if pf.pfctlCommand, pf.pfctlArgs, err = pf.buildPfctlCmd(); err != nil {
			acc.AddError(fmt.Errorf("can't construct pfctl commandline: %w", err))
			return nil
		}
	}

	o, err := pf.infoFunc()
	if err != nil {
		acc.AddError(err)
		return nil
	}

	if perr := parsePfctlOutput(o, acc); perr != nil {
		acc.AddError(perr)
	}
	return nil
}

func errMissingData(tag string) error {
	return fmt.Errorf("struct data for tag %q not found in %s output", tag, pfctlCommand)
}

func parsePfctlOutput(pfoutput string, acc telegraf.Accumulator) error {
	fields := make(map[string]any)
	// Tracked per call, because the stanza definitions are shared by every
	// plugin instance and every gather.
	found := make([]bool, len(pfctlOutputStanzas))
	scanner := bufio.NewScanner(strings.NewReader(pfoutput))
	for scanner.Scan() {
		line := scanner.Text()
		for i, s := range pfctlOutputStanzas {
			if s.headerRE.MatchString(line) {
				var stanzaLines []string
				scanner.Scan()
				line = scanner.Text()
				for !anyTableHeaderRE.MatchString(line) {
					stanzaLines = append(stanzaLines, line)
					more := scanner.Scan()
					if !more {
						break
					}
					line = scanner.Text()
				}
				if perr := s.parseFunc(stanzaLines, fields); perr != nil {
					return perr
				}
				found[i] = true
			}
		}
	}
	for _, f := range found {
		if !f {
			return errParseHeader
		}
	}

	acc.AddFields(measurement, fields, make(map[string]string))
	return nil
}

func parseStateTable(lines []string, fields map[string]any) error {
	return storeFieldValues(lines, stateTableRE, fields, stateTable)
}

func parseCounterTable(lines []string, fields map[string]any) error {
	return storeFieldValues(lines, counterTableRE, fields, counterTable)
}

func storeFieldValues(lines []string, regex *regexp.Regexp, fields map[string]any, entryTable []*entry) error {
	// Collect the values of this output only, so a line missing from it is
	// reported instead of being filled in from an earlier gather.
	values := make(map[string]int64, len(entryTable))
	for _, v := range lines {
		entries := regex.FindStringSubmatch(v)
		if entries != nil {
			for _, f := range entryTable {
				if f.pfctlTitle == entries[1] {
					value, err := strconv.ParseInt(entries[2], 10, 64)
					if err != nil {
						return err
					}
					values[f.field] = value
				}
			}
		}
	}

	for _, v := range entryTable {
		value, ok := values[v.field]
		if !ok {
			return errMissingData(v.pfctlTitle)
		}
		fields[v.field] = value
	}

	return nil
}

func (pf *PF) callPfctl() (string, error) {
	cmd := execCommand(pf.pfctlCommand, pf.pfctlArgs...)
	out, oerr := cmd.Output()
	if oerr != nil {
		var ee *exec.ExitError
		if !errors.As(oerr, &ee) {
			return string(out), fmt.Errorf("error running %q: %w: (unable to get stderr)", pfctlCommand, oerr)
		}
		return string(out), fmt.Errorf("error running %q: %w - %s", pfctlCommand, oerr, ee.Stderr)
	}
	return string(out), oerr
}

func (pf *PF) buildPfctlCmd() (string, []string, error) {
	cmd, err := execLookPath(pfctlCommand)
	if err != nil {
		return "", nil, fmt.Errorf("can't locate %q: %w", pfctlCommand, err)
	}
	args := []string{"-s", "info"}
	if pf.UseSudo {
		args = append([]string{cmd}, args...)
		bin := sudo.Binary()
		cmd, err = execLookPath(bin)
		if err != nil {
			return "", nil, fmt.Errorf("can't locate %s: %w", bin, err)
		}
	}
	return cmd, args, nil
}

func init() {
	inputs.Add("pf", func() telegraf.Input {
		pf := &PF{}
		pf.infoFunc = pf.callPfctl
		return pf
	})
}
