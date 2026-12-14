package disk

import (
	"testing"

	"github.com/shirou/gopsutil/v4/disk"
	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/testutil"
)

func TestMountStatusFilters(t *testing.T) {
	ds := Disk{FstabPath: "testdata/fstab", IgnoreFS: []string{"tmpfs", "nfs4"}, IgnoreMountOpts: []string{"bind"}}
	var acc testutil.Accumulator
	mounts := []disk.PartitionStat{
		{Mountpoint: "/host/data set", Fstype: "nfs4"},
		{Mountpoint: "/host/auto", Fstype: "autofs"},
		{Mountpoint: "/host2/proc", Fstype: "proc"},
	}
	require.NoError(t, ds.reportMounts(&acc, "/host", nil, mounts))
	require.Len(t, acc.Metrics, 3)
	acc.AssertContainsTaggedFields(t, "disk_mount_status", map[string]any{"mounted": true},
		map[string]string{"device": "/dev/a", "path": "/data set", "fstype": "ext4"})
	acc.AssertContainsTaggedFields(t, "disk_mount_status", map[string]any{"mounted": false},
		map[string]string{"device": "proc", "path": "/proc", "fstype": "proc"})
	acc.AssertContainsTaggedFields(t, "disk_mount_status", map[string]any{"mounted": true},
		map[string]string{"device": "nas:/auto", "path": "/auto", "fstype": "nfs"})
}

func TestMountStatusInit(t *testing.T) {
	t.Setenv("HOST_MOUNT_PREFIX", "/host")
	ds := Disk{ReportMountStatus: true}
	require.NoError(t, ds.Init())
	require.Equal(t, "/host/etc/fstab", ds.FstabPath)
	ds = Disk{ReportMountStatus: true, FstabPath: "testdata/fstab", MountPoints: []string{"/data set/"}}
	require.NoError(t, ds.Init())
	var acc testutil.Accumulator
	require.NoError(t, ds.gatherMountStatus(&acc))
	require.Len(t, acc.Metrics, 1)
	require.Equal(t, "/data set", acc.Metrics[0].Tags["path"])
}

func TestMountStatusRoot(t *testing.T) {
	t.Setenv("HOST_MOUNT_PREFIX", "")
	ds := Disk{ReportMountStatus: true}
	require.NoError(t, ds.Init())
	require.Equal(t, "/etc/fstab", ds.FstabPath)

	ds.FstabPath = "testdata/fstab"
	var acc testutil.Accumulator
	mounts := []disk.PartitionStat{{Mountpoint: "/data set"}}
	require.NoError(t, ds.reportMounts(&acc, "/", []string{"/data set"}, mounts))
	require.Len(t, acc.Metrics, 1)
	acc.AssertContainsTaggedFields(t, "disk_mount_status", map[string]any{"mounted": true},
		map[string]string{"device": "/dev/a", "path": "/data set", "fstype": "ext4"})
}
