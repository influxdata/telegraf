//go:generate ../../../tools/readme_config_includer/generator
package disk

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shirou/gopsutil/v4/disk"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/plugins/common/psutil"
	"github.com/influxdata/telegraf/plugins/inputs"
)

//go:embed sample.conf
var sampleConfig string

type Disk struct {
	MountPoints       []string        `toml:"mount_points"`
	IgnoreFS          []string        `toml:"ignore_fs"`
	IgnoreMountOpts   []string        `toml:"ignore_mount_opts"`
	ReportMountStatus bool            `toml:"report_mount_status"`
	FstabPath         string          `toml:"fstab_path"`
	Log               telegraf.Logger `toml:"-"`

	ps interface {
		DiskUsage(mountPointFilter, mountOptsExclude, fstypeExclude []string) ([]*disk.UsageStat, []*disk.PartitionStat, error)
		Partitions(all bool) ([]disk.PartitionStat, error)
		OSGetenv(key string) string
	}
}

func (*Disk) SampleConfig() string {
	return sampleConfig
}

func (ds *Disk) Init() error {
	ps := psutil.NewSystemPS()
	ps.Log = ds.Log
	ds.ps = ps

	return nil
}

func (ds *Disk) Gather(acc telegraf.Accumulator) error {
	disks, partitions, err := ds.ps.DiskUsage(ds.MountPoints, ds.IgnoreMountOpts, ds.IgnoreFS)
	if err != nil {
		return fmt.Errorf("error getting disk usage info: %w", err)
	}

	for i, du := range disks {
		if du.Total == 0 {
			// Skip dummy filesystem (procfs, cgroupfs, ...)
			continue
		}

		device := partitions[i].Device
		if device == "none" || device == "" {
			device = partitions[i].Fstype
		}
		mountOpts := mountOptions(partitions[i].Opts)
		tags := map[string]string{
			"path":   du.Path,
			"device": strings.ReplaceAll(device, "/dev/", ""),
			"fstype": du.Fstype,
			"mode":   mountOpts.mode(),
		}

		label, err := disk.Label(strings.TrimPrefix(device, "/dev/"))
		if err == nil && label != "" {
			tags["label"] = label
		}

		var usedPercent float64
		if du.Used+du.Free > 0 {
			usedPercent = float64(du.Used) /
				(float64(du.Used) + float64(du.Free)) * 100
		}

		var inodesUsedPercent float64
		if du.InodesUsed+du.InodesFree > 0 {
			inodesUsedPercent = float64(du.InodesUsed) /
				(float64(du.InodesUsed) + float64(du.InodesFree)) * 100
		}

		fields := map[string]any{
			"total":               du.Total,
			"free":                du.Free,
			"used":                du.Used,
			"used_percent":        usedPercent,
			"inodes_total":        du.InodesTotal,
			"inodes_free":         du.InodesFree,
			"inodes_used":         du.InodesUsed,
			"inodes_used_percent": inodesUsedPercent,
		}
		acc.AddGauge("disk", fields, tags)
	}

	if ds.ReportMountStatus {
		if err := ds.gatherMountStatus(acc); err != nil {
			acc.AddError(err)
		}
	}

	return nil
}

func (ds *Disk) gatherMountStatus(acc telegraf.Accumulator) error {
	hostMountPrefix := ds.ps.OSGetenv("HOST_MOUNT_PREFIX")
	fstabPath := ds.FstabPath
	if fstabPath == "" {
		fstabPath = filepath.Join(hostMountPrefix, defaultFstabPath)
	}
	expected, err := readFstabFile(fstabPath)
	if err != nil {
		return fmt.Errorf("error reading fstab: %w", err)
	}

	mounts, err := ds.ps.Partitions(true)
	if err != nil {
		return fmt.Errorf("error reading mount table: %w", err)
	}

	mountedPaths := make(map[string]struct{}, len(mounts))
	automountPaths := make(map[string]struct{})
	for _, mount := range mounts {
		path := filepath.Join(string(os.PathSeparator), strings.TrimPrefix(mount.Mountpoint, hostMountPrefix))
		path = normalizeMountPath(path)
		if mount.Fstype == "autofs" {
			automountPaths[path] = struct{}{}
		} else {
			mountedPaths[path] = struct{}{}
		}
	}

	mountPointFilter := make(map[string]struct{}, len(ds.MountPoints))
	for _, mp := range ds.MountPoints {
		mountPointFilter[normalizeMountPath(mp)] = struct{}{}
	}

	ignoreFS := make(map[string]struct{}, len(ds.IgnoreFS)+1)
	ignoreFS["autofs"] = struct{}{}
	for _, fs := range ds.IgnoreFS {
		ignoreFS[fs] = struct{}{}
	}

	ignoreOpts := make(map[string]struct{}, len(ds.IgnoreMountOpts))
	for _, opt := range ds.IgnoreMountOpts {
		ignoreOpts[opt] = struct{}{}
	}

	seen := make(map[string]struct{}, len(expected))
	for _, entry := range expected {
		if _, ok := seen[entry.mountpoint]; ok {
			continue
		}
		seen[entry.mountpoint] = struct{}{}

		if len(mountPointFilter) > 0 {
			if _, ok := mountPointFilter[entry.mountpoint]; !ok {
				continue
			}
		}
		if _, ok := ignoreFS[entry.fstype]; ok {
			continue
		}
		if hasAnyOpt(entry.opts, ignoreOpts) {
			continue
		}

		device := entry.device
		if device == "none" || device == "" {
			device = entry.fstype
		}
		tags := map[string]string{
			"path":   filepath.FromSlash(entry.mountpoint),
			"device": strings.ReplaceAll(device, "/dev/", ""),
			"fstype": entry.fstype,
		}
		_, mounted := mountedPaths[entry.mountpoint]
		if !mounted && slices.Contains(entry.opts, systemdAutomountOpt) {
			// An idle automount is ready to mount on access.
			_, mounted = automountPaths[entry.mountpoint]
		}
		acc.AddGauge("disk_mount_status", map[string]any{"mounted": mounted}, tags)
	}
	return nil
}

func hasAnyOpt(opts []string, ignoreOpts map[string]struct{}) bool {
	if len(ignoreOpts) == 0 {
		return false
	}
	for _, opt := range opts {
		if _, ok := ignoreOpts[opt]; ok {
			return true
		}
	}
	return false
}

type mountOptions []string

func (opts mountOptions) mode() string {
	if slices.Contains(opts, "rw") {
		return "rw"
	} else if slices.Contains(opts, "ro") {
		return "ro"
	}
	return "unknown"
}

func init() {
	inputs.Add("disk", func() telegraf.Input {
		return &Disk{}
	})
}
