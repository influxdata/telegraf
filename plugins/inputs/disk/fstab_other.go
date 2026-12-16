//go:build !linux

package disk

import (
	"errors"

	"github.com/influxdata/telegraf"
)

var errMountStatusUnsupported = errors.New("report_mount_status is only supported on Linux")

func (*Disk) initMountStatus() error {
	return errMountStatusUnsupported
}

func (*Disk) gatherMountStatus(telegraf.Accumulator) error {
	return errMountStatusUnsupported
}
