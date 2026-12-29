//go:build !custom || outputs || outputs.iggy

package all

import _ "github.com/influxdata/telegraf/plugins/outputs/iggy" // register plugin
