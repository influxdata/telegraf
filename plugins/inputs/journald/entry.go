//go:build linux

package journald

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
)

var severityNames = []string{
	"emerg", "alert", "crit", "err", "warning", "notice", "info", "debug",
}

var facilityNames = []string{
	"kern", "user", "mail", "daemon", "auth", "syslog", "lpr", "news",
	"uucp", "cron", "authpriv", "ftp", "ntp", "audit", "alert", "clock",
	"local0", "local1", "local2", "local3", "local4", "local5", "local6", "local7",
}

func parseEntry(line []byte) (telegraf.Metric, string, error) {
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, "", fmt.Errorf("decoding journal entry failed: %w", err)
	}

	cursor := fieldString(raw["__CURSOR"])
	if cursor == "" {
		return nil, "", errors.New("journal entry is missing __CURSOR")
	}

	tags := make(map[string]string, 5)
	if v := fieldString(raw["_HOSTNAME"]); v != "" {
		tags["hostname"] = v
	}
	if v := fieldString(raw["_SYSTEMD_UNIT"]); v != "" {
		tags["unit"] = v
	} else if v := fieldString(raw["_SYSTEMD_USER_UNIT"]); v != "" {
		tags["unit"] = v
	}
	if v := fieldString(raw["SYSLOG_IDENTIFIER"]); v != "" {
		tags["appname"] = v
	}

	fields := make(map[string]any, 6)
	if msg, ok := raw["MESSAGE"]; ok {
		fields["message"] = fieldString(msg)
	}

	if code, ok := fieldInt(raw["PRIORITY"]); ok {
		fields["severity_code"] = code
		if code >= 0 && int(code) < len(severityNames) {
			tags["severity"] = severityNames[code]
		}
	}
	if code, ok := fieldInt(raw["SYSLOG_FACILITY"]); ok {
		fields["facility_code"] = code
		if code >= 0 && int(code) < len(facilityNames) {
			tags["facility"] = facilityNames[code]
		}
	}

	var ts time.Time
	if usec, ok := fieldInt(raw["__REALTIME_TIMESTAMP"]); ok {
		ts = time.Unix(0, usec*int64(time.Microsecond)).UTC()
		fields["timestamp"] = ts.UnixNano()
	}
	if pid, ok := fieldInt(raw["_PID"]); ok {
		fields["pid"] = pid
	}
	if uid, ok := fieldInt(raw["_UID"]); ok {
		fields["uid"] = uid
	}
	if gid, ok := fieldInt(raw["_GID"]); ok {
		fields["gid"] = gid
	}

	if len(fields) == 0 {
		return nil, "", errors.New("journal entry has no usable fields")
	}
	if ts.IsZero() {
		ts = time.Now()
	}

	return metric.New("journald", tags, fields, ts), cursor, nil
}

func fieldString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case []any:
		buf := make([]byte, 0, len(x))
		for _, item := range x {
			n, ok := fieldInt(item)
			if !ok || n < 0 || n > 255 {
				return ""
			}
			buf = append(buf, byte(n))
		}
		return string(buf)
	default:
		return fmt.Sprint(x)
	}
}

func fieldInt(v any) (int64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, false
	case string:
		n, err := strconv.ParseInt(x, 10, 64)
		return n, err == nil
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case float64:
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	default:
		return 0, false
	}
}
