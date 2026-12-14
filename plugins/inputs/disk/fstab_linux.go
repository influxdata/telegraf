package disk

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/shirou/gopsutil/v4/disk"

	"github.com/influxdata/telegraf"
)

// fstab(5) octal escape sequences for whitespace and backslashes in fields.
var fstabUnescaper = strings.NewReplacer(
	`\040`, " ",
	`\011`, "\t",
	`\012`, "\n",
	`\134`, `\`,
)

func (ds *Disk) initMountStatus() error {
	prefix := filepath.Join(string(filepath.Separator), os.Getenv("HOST_MOUNT_PREFIX"))
	if ds.FstabPath == "" {
		ds.FstabPath = filepath.Join(prefix, "etc", "fstab")
	}
	points := slices.Clone(ds.MountPoints)
	for i, p := range points {
		points[i] = filepath.Clean(p)
	}
	ds.gatherMountStatus = func(acc telegraf.Accumulator) error {
		mounts, err := disk.Partitions(true)
		if err != nil {
			return fmt.Errorf("error reading mount table: %w", err)
		}
		return ds.reportMounts(acc, prefix, points, mounts)
	}
	return nil
}

func (ds *Disk) reportMounts(acc telegraf.Accumulator, prefix string, points []string, mounts []disk.PartitionStat) error {
	f, err := os.Open(ds.FstabPath)
	if err != nil {
		return fmt.Errorf("error reading fstab: %w", err)
	}
	defer f.Close()

	mounted := make(map[string]bool, len(mounts))
	for _, mount := range mounts {
		rel, err := filepath.Rel(prefix, mount.Mountpoint)
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			continue
		}
		mounted[filepath.Join(string(filepath.Separator), rel)] = true
	}

	seen := make(map[string]bool)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 3 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		fs := fields[2]
		switch fs {
		case "swap", "ignore":
			continue
		}
		path := filepath.Clean(fstabUnescaper.Replace(fields[1]))
		if !filepath.IsAbs(path) || seen[path] || slices.Contains(ds.IgnoreFS, fs) {
			continue
		}
		if len(points) > 0 && !slices.Contains(points, path) {
			continue
		}
		if len(fields) > 3 && slices.ContainsFunc(strings.Split(fields[3], ","), func(opt string) bool {
			return opt == "noauto" || slices.Contains(ds.IgnoreMountOpts, opt)
		}) {
			continue
		}
		seen[path] = true
		tags := map[string]string{"path": path, "device": fstabUnescaper.Replace(fields[0]), "fstype": fs}
		acc.AddGauge("disk_mount_status", map[string]any{"mounted": mounted[path]}, tags)
	}
	return scanner.Err()
}
