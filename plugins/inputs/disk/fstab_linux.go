//go:build linux

package disk

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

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
	etc := os.Getenv("HOST_ETC")
	if etc == "" {
		etc = "/etc"
	}
	ds.fstabPath = filepath.Join(etc, "fstab")
	ds.mountPrefix = filepath.Join("/", os.Getenv("HOST_MOUNT_PREFIX"))
	ds.statusMountPoints = slices.Clone(ds.MountPoints)
	for i, p := range ds.statusMountPoints {
		ds.statusMountPoints[i] = filepath.Clean(p)
	}
	return nil
}

func (ds *Disk) gatherMountStatus(acc telegraf.Accumulator) error {
	mounts, err := ds.ps.Partitions(true)
	if err != nil {
		return fmt.Errorf("error reading mount table: %w", err)
	}

	f, err := os.Open(ds.fstabPath)
	if err != nil {
		return fmt.Errorf("error reading fstab: %w", err)
	}
	defer f.Close()

	mounted := make(map[string]bool, len(mounts))
	for _, mount := range mounts {
		rel, err := filepath.Rel(ds.mountPrefix, mount.Mountpoint)
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			continue
		}
		mounted[filepath.Join(string(filepath.Separator), rel)] = true
	}

	seen := make(map[string]bool)
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		columns := strings.Fields(scanner.Text())
		if len(columns) < 3 || strings.HasPrefix(columns[0], "#") {
			continue
		}
		fs := columns[2]
		switch fs {
		case "swap", "ignore":
			continue
		}
		path := filepath.Clean(fstabUnescaper.Replace(columns[1]))
		if !filepath.IsAbs(path) || seen[path] || slices.Contains(ds.IgnoreFS, fs) {
			continue
		}
		if len(ds.statusMountPoints) > 0 && !slices.Contains(ds.statusMountPoints, path) {
			continue
		}
		if len(columns) > 3 && slices.ContainsFunc(strings.Split(columns[3], ","), func(opt string) bool {
			return opt == "noauto" || slices.Contains(ds.IgnoreMountOpts, opt)
		}) {
			continue
		}
		seen[path] = true
		tags := map[string]string{"path": path, "device": fstabUnescaper.Replace(columns[0]), "fstype": fs}
		fields := map[string]any{"mounted": mounted[path]}
		acc.AddGauge("disk_mount_status", fields, tags)
	}
	return scanner.Err()
}
