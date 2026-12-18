package elasticsearch

import (
	"strconv"
	"strings"
	"time"

	"github.com/influxdata/telegraf"
)

type recoveryNode struct {
	Name string `json:"name"`
	Host string `json:"host"`
	IP   string `json:"ip"`
}

func (n recoveryNode) addTags(tags map[string]string, prefix string) {
	if n.Name != "" {
		tags[prefix+"_name"] = n.Name
	}
	if n.Host != "" {
		tags[prefix+"_host"] = n.Host
	}
	if n.IP != "" {
		tags[prefix+"_ip"] = n.IP
	}
}

type recoveryProgress struct {
	Recovered int64           `json:"recovered"`
	Total     int64           `json:"total"`
	Percent   recoveryPercent `json:"percent"`
}

type shardRecovery struct {
	ID                int          `json:"id"`
	Type              string       `json:"type"`
	Stage             string       `json:"stage"`
	Primary           bool         `json:"primary"`
	TotalTimeInMillis int64        `json:"total_time_in_millis"`
	Source            recoveryNode `json:"source"`
	Target            recoveryNode `json:"target"`
	Index             struct {
		Files recoveryProgress `json:"files"`
		Size  struct {
			Recovered int64           `json:"recovered_in_bytes"`
			Total     int64           `json:"total_in_bytes"`
			Percent   recoveryPercent `json:"percent"`
		} `json:"size"`
	} `json:"index"`
	Translog recoveryProgress `json:"translog"`
}

type recoveryPercent float64

// UnmarshalJSON accepts percentages as numbers or strings such as "37.5%".
func (p *recoveryPercent) UnmarshalJSON(data []byte) error {
	value, err := strconv.ParseFloat(strings.TrimSuffix(strings.Trim(string(data), `"`), "%"), 64)
	if err != nil {
		return err
	}
	*p = recoveryPercent(value)
	return nil
}

func (e *Elasticsearch) gatherRecoveryStats(url string, acc telegraf.Accumulator) error {
	var indices map[string]struct {
		Shards []shardRecovery `json:"shards"`
	}
	if err := e.gatherJSONData(url, &indices); err != nil {
		return err
	}

	now := time.Now()
	for name, index := range indices {
		for _, shard := range index.Shards {
			tags := map[string]string{
				"index_name":    name,
				"shard_name":    strconv.Itoa(shard.ID),
				"type":          "replica",
				"recovery_type": shard.Type,
				"stage":         shard.Stage,
			}
			if shard.Primary {
				tags["type"] = "primary"
			}
			shard.Source.addTags(tags, "source")
			shard.Target.addTags(tags, "target")

			fields := map[string]any{
				"total_time_in_millis": shard.TotalTimeInMillis,
				"files_recovered":      shard.Index.Files.Recovered,
				"files_total":          shard.Index.Files.Total,
				"files_percent":        float64(shard.Index.Files.Percent),
				"bytes_recovered":      shard.Index.Size.Recovered,
				"bytes_total":          shard.Index.Size.Total,
				"bytes_percent":        float64(shard.Index.Size.Percent),
				"translog_recovered":   shard.Translog.Recovered,
				"translog_total":       shard.Translog.Total,
				"translog_percent":     float64(shard.Translog.Percent),
			}
			acc.AddFields("elasticsearch_recovery", fields, tags, now)
		}
	}
	return nil
}
