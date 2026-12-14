//go:build !linux

package disk

import "errors"

func (*Disk) initMountStatus() error {
	return errors.New("report_mount_status is only supported on Linux")
}
