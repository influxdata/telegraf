//go:generate ../../../tools/readme_config_includer/generator
package fireboard

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/plugins/inputs"
)

//go:embed sample.conf
var sampleConfig string

// deviceLogTimeLayout is the timestamp format used by device_log.date,
// e.g. "2026-11-27 00:36:31 UTC".
const deviceLogTimeLayout = "2006-01-02 15:04:05 MST"

type Fireboard struct {
	AuthToken          string          `toml:"auth_token"`
	URL                string          `toml:"url"`
	HTTPTimeout        config.Duration `toml:"http_timeout"`
	IncludeChannelName bool            `toml:"include_channel_name"`

	client *http.Client

	// Timestamps of the most recently emitted drive and device logs, keyed by
	// device UUID. The API keeps returning the last log long after a device
	// goes offline, so only logs newer than these are emitted.
	lastDrive  map[string]time.Time
	lastDevice map[string]time.Time
}

type rtt struct {
	Temp       float64 `json:"temp"`
	Channel    int64   `json:"channel"`
	DegreeType int     `json:"degreetype"`
	Created    string  `json:"created"`
}

type channel struct {
	Channel      int64   `json:"channel"`
	ChannelLabel string  `json:"channel_label"`
	DegreeType   int     `json:"degreetype"`
	Alerts       []alert `json:"alerts"`
}

type alert struct {
	ID      int64    `json:"id"`
	Channel int64    `json:"channel"`
	TempMax *float64 `json:"temp_max"`
	TempMin *float64 `json:"temp_min"`
	Enabled bool     `json:"enabled"`
}

type lastDriveLog struct {
	DrivePer    float64 `json:"driveper"`
	Setpoint    float64 `json:"setpoint"`
	CurrentTemp float64 `json:"currenttemp"`
	VBatt       float64 `json:"vbatt"`
	PowerMode   int     `json:"powermode"`
	ModeType    int     `json:"modetype"`
	DriveType   int     `json:"drivetype"`
	TiedChannel int64   `json:"tiedchannel"`
	JSONRaw     string  `json:"jsonraw"`
	Created     string  `json:"created"`
}

type driveJSON struct {
	PelState       string  `json:"pelState"`
	FanSpeedTarget float64 `json:"fanSpeedTarget"`
	LidPaused      bool    `json:"lidPaused"`
	PelProfile     string  `json:"pelProfile"`
	POut           float64 `json:"pOut"`
	PErrSum        float64 `json:"pErrSum"`
	PKdOut         float64 `json:"pKdOut"`
	PKpOut         float64 `json:"pKpOut"`
	PKiOut         float64 `json:"pKiOut"`
	PLastErr       float64 `json:"pLastErr"`
	PKp            float64 `json:"pKp"`
	PKi            float64 `json:"pKi"`
	PKd            float64 `json:"pKd"`
}

type deviceLog struct {
	OnboardTemp float64 `json:"onboardTemp"`
	SignalLevel int     `json:"signallevel"`
	VBatt       float64 `json:"vBatt"`
	VBattPer    float64 `json:"vBattPer"`
	Date        string  `json:"date"`
}

type fireboardStats struct {
	Title        string        `json:"title"`
	UUID         string        `json:"uuid"`
	Model        string        `json:"model"`
	LatestTemps  []rtt         `json:"latest_temps"`
	Channels     []channel     `json:"channels"`
	LastDriveLog *lastDriveLog `json:"last_drivelog"`
	DeviceLog    *deviceLog    `json:"device_log"`
}

func (*Fireboard) SampleConfig() string {
	return sampleConfig
}

func (r *Fireboard) Init() error {
	if len(r.AuthToken) == 0 {
		return errors.New("you must specify an authToken")
	}
	if len(r.URL) == 0 {
		r.URL = "https://fireboard.io/api/v1/devices.json"
	}
	// Have a default timeout of 4s
	if r.HTTPTimeout == 0 {
		r.HTTPTimeout = config.Duration(time.Second * 4)
	}

	r.client.Timeout = time.Duration(r.HTTPTimeout)

	return nil
}

func (r *Fireboard) Gather(acc telegraf.Accumulator) error {
	// Perform the GET request to the fireboard servers
	req, err := http.NewRequest("GET", r.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Token "+r.AuthToken)
	req.Header.Set("User-Agent", "Telegraf")
	resp, err := r.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	// Successful responses will always return status code 200
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusForbidden {
			return fmt.Errorf("fireboard server responded with %d [Forbidden], verify your authToken", resp.StatusCode)
		}
		return fmt.Errorf("fireboard responded with unexpected status code %d", resp.StatusCode)
	}
	// Decode the response JSON into a new stats struct
	var stats []fireboardStats
	if err := json.NewDecoder(resp.Body).Decode(&stats); err != nil {
		return fmt.Errorf("unable to decode fireboard response: %w", err)
	}
	// Range over all devices, gathering stats. Returns early in case of any error.
	for _, s := range stats {
		r.gatherTemps(s, acc)
		r.gatherDrive(s, acc)
		gatherAlerts(s, acc)
		r.gatherDevice(s, acc)
	}
	return nil
}

// Return text description of degree type (scale)
func scale(n int) string {
	switch n {
	case 1:
		return "Celcius"
	case 2:
		return "Fahrenheit"
	default:
		return ""
	}
}

// gatherDrive emits a fireboard_drive measurement for pellet/fan controller devices,
// timestamped with the log's creation time. It is a no-op when LastDriveLog is nil
// or not newer than the last drive log emitted for the device.
func (r *Fireboard) gatherDrive(s fireboardStats, acc telegraf.Accumulator) {
	if s.LastDriveLog == nil {
		return
	}
	d := s.LastDriveLog

	ts, err := time.Parse(time.RFC3339, d.Created)
	if err != nil {
		acc.AddError(fmt.Errorf("fireboard: invalid last_drivelog created time for device %q: %w", s.Title, err))
		return
	}
	if !isNewer(r.lastDrive, s.UUID, ts) {
		return
	}

	tags := map[string]string{
		"title": s.Title,
		"uuid":  s.UUID,
		"model": s.Model,
	}
	fields := map[string]any{
		"drive_percent": percent(d.DrivePer),
		"setpoint":      d.Setpoint,
		"current_temp":  d.CurrentTemp,
		"vbatt":         d.VBatt,
		"power_mode":    d.PowerMode,
		"mode_type":     d.ModeType,
		"drive_type":    d.DriveType,
		"tied_channel":  d.TiedChannel,
	}

	// Parse the embedded jsonraw string for pellet/PID fields.
	if d.JSONRaw != "" {
		var dj driveJSON
		if err := json.Unmarshal([]byte(d.JSONRaw), &dj); err == nil {
			tags["pel_state"] = dj.PelState
			tags["pel_profile"] = dj.PelProfile
			fields["fan_speed_target"] = percent(dj.FanSpeedTarget)
			fields["lid_paused"] = dj.LidPaused
			fields["pid_output"] = dj.POut
			fields["pid_error_sum"] = dj.PErrSum
			fields["pid_kd_output"] = dj.PKdOut
			fields["pid_kp_output"] = dj.PKpOut
			fields["pid_ki_output"] = dj.PKiOut
			fields["pid_last_error"] = dj.PLastErr
			fields["pid_kp"] = dj.PKp
			fields["pid_ki"] = dj.PKi
			fields["pid_kd"] = dj.PKd
		} else {
			acc.AddError(fmt.Errorf("fireboard: failed to parse jsonraw for device %q: %w", s.Title, err))
		}
	}

	acc.AddFields("fireboard_drive", fields, tags, ts)
}

// percent converts a 0-1 fraction from the API to 0-100. The result is
// rounded to four decimal places to drop float noise from the multiplication
// (0.153 * 100 = 15.299999999999999); the API reports these fractions with at
// most six decimal places, so no real precision is lost.
func percent(v float64) float64 {
	return math.Round(v*1e6) / 1e4
}

// isNewer reports whether ts is after the last timestamp recorded for uuid in
// seen, and records ts if so.
func isNewer(seen map[string]time.Time, uuid string, ts time.Time) bool {
	if last, ok := seen[uuid]; ok && !ts.After(last) {
		return false
	}
	seen[uuid] = ts
	return true
}

// gatherAlerts emits a fireboard_alert measurement for each alert entry across all channels.
// Only channels with active temperature data in latest_temps are emitted; this prevents
// alert metrics from being produced when the device is off or probes are disconnected.
func gatherAlerts(s fireboardStats, acc telegraf.Accumulator) {
	activeChannels := make(map[int64]bool, len(s.LatestTemps))
	for _, t := range s.LatestTemps {
		activeChannels[t.Channel] = true
	}

	for _, ch := range s.Channels {
		if !activeChannels[ch.Channel] {
			continue
		}
		for _, a := range ch.Alerts {
			tags := map[string]string{
				"title":        s.Title,
				"uuid":         s.UUID,
				"channel":      strconv.FormatInt(ch.Channel, 10),
				"channel_name": ch.ChannelLabel,
				"scale":        scale(ch.DegreeType),
				"alert_id":     strconv.FormatInt(a.ID, 10),
			}
			fields := map[string]any{
				"enabled": a.Enabled,
			}
			if a.TempMax != nil {
				fields["temp_max"] = *a.TempMax
			}
			if a.TempMin != nil {
				fields["temp_min"] = *a.TempMin
			}
			acc.AddFields("fireboard_alert", fields, tags)
		}
	}
}

// gatherDevice emits a fireboard_device measurement with device health data,
// timestamped with the log's date. It is a no-op when DeviceLog is nil or not
// newer than the last device log emitted for the device.
func (r *Fireboard) gatherDevice(s fireboardStats, acc telegraf.Accumulator) {
	if s.DeviceLog == nil {
		return
	}
	dl := s.DeviceLog

	ts, err := time.Parse(deviceLogTimeLayout, dl.Date)
	if err != nil {
		acc.AddError(fmt.Errorf("fireboard: invalid device_log date for device %q: %w", s.Title, err))
		return
	}
	if !isNewer(r.lastDevice, s.UUID, ts) {
		return
	}
	tags := map[string]string{
		"title": s.Title,
		"uuid":  s.UUID,
		"model": s.Model,
	}
	fields := map[string]any{
		"onboard_temp":  dl.OnboardTemp,
		"signal_level":  dl.SignalLevel,
		"vbatt":         dl.VBatt,
		"vbatt_percent": percent(dl.VBattPer),
	}
	acc.AddFields("fireboard_device", fields, tags, ts)
}

// Gathers stats from a single device, adding them to the accumulator
func (r *Fireboard) gatherTemps(s fireboardStats, acc telegraf.Accumulator) {
	// Build channel number → label lookup
	channelNames := make(map[int64]string, len(s.Channels))
	for _, ch := range s.Channels {
		channelNames[ch.Channel] = ch.ChannelLabel
	}

	for _, t := range s.LatestTemps {
		tags := map[string]string{
			"title":   s.Title,
			"uuid":    s.UUID,
			"channel": strconv.FormatInt(t.Channel, 10),
			"scale":   scale(t.DegreeType),
		}
		if r.IncludeChannelName {
			tags["channel_name"] = channelNames[t.Channel]
		}
		fields := map[string]any{
			"temperature": t.Temp,
		}
		acc.AddFields("fireboard", fields, tags)
	}
}

func newFireboard() *Fireboard {
	tr := &http.Transport{ResponseHeaderTimeout: 3 * time.Second}
	client := &http.Client{
		Transport: tr,
		Timeout:   4 * time.Second,
	}
	return &Fireboard{
		client:     client,
		lastDrive:  make(map[string]time.Time),
		lastDevice: make(map[string]time.Time),
	}
}

func init() {
	inputs.Add("fireboard", func() telegraf.Input {
		return newFireboard()
	})
}
