//go:build !custom || processors || processors.time_field

package all

import _ "github.com/influxdata/telegraf/plugins/processors/time_field" // register plugin
