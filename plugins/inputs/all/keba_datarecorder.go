//go:build !custom || inputs || inputs.keba_datarecorder

package all

import _ "github.com/influxdata/telegraf/plugins/inputs/keba_datarecorder" // register plugin
