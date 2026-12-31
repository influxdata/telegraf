package proxmox

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/testutil"
)

var nodeSearchDomainTestData = `{"data":{"search":"test.example.com","dns1":"1.0.0.1"}}`
var qemuTestData = `{"data":[{"name":"qemu1","status":"running","maxdisk":10737418240,"cpu":0.029336643550795,"vmid":"113","uptime":2159739,` +
	`"disk":0,"maxmem":2147483648,"mem":1722451796,"diskread":8604417024,"diskwrite":2481549824,"netin":1469711887,"netout":58448585}]}`
var qemuConfigTestData = `{"data":{"hostname":"qemu1","searchdomain":"test.example.com"}}`
var lxcTestData = `{"data":[{"vmid":"111","type":"lxc","uptime":2078164,"swap":9412608,"disk":"744189952","maxmem":536870912,"mem":98500608,` +
	`"maxswap":536870912,"cpu":0.00371567669193613,"status":"running","maxdisk":"5217320960","name":"container1"},{"vmid":112,"type":"lxc",` +
	`"uptime":2078164,"swap":9412608,"disk":"744189952","maxmem":536870912,"mem":98500608,"maxswap":536870912,"cpu":0.00371567669193613,` +
	`"status":"running","maxdisk":"5217320960","name":"container2"}]}`
var lxcConfigTestData = `{"data":{"hostname":"container1","searchdomain":"test.example.com"}}`
var lxcCurrentStatusTestData = `{"data":{"vmid":"111","type":"lxc","uptime":2078164,"swap":9412608,"disk":"744189952","maxmem":536870912,` +
	`"mem":98500608,"maxswap":536870912,"cpu":0.00371567669193613,"status":"running","maxdisk":"5217320960","name":"container1",` +
	`"diskread":123456789,"diskwrite":98765432,"netin":111222333,"netout":444555666}}`
var qemuCurrentStatusTestData = `{"data":{"name":"qemu1","status":"running","maxdisk":10737418240,"cpu":0.029336643550795,"vmid":"113",` +
	`"uptime":2159739,"disk":0,"maxmem":2147483648,"mem":1722451796,"diskread":8604417024,"diskwrite":2481549824,"netin":1469711887,"netout":58448585}}`
var storageTestData = `{"data":[` +
	`{"storage":"local","type":"dir","content":"iso,backup","enabled":1,"active":1,"shared":0,"total":27194789888,"used":4985315328,` +
	`"avail":20802076672,"used_fraction":0.183318766150858},` +
	`{"storage":"ceph","type":"rbd","content":"images","enabled":1,"active":1,"shared":1,"total":"2000","used":"500","avail":"1500","used_fraction":0.25},` +
	`{"storage":"offline","type":"nfs","content":"backup","enabled":1,"active":0,"shared":1,"total":0,"used":0,"avail":0},` +
	`{"storage":"iscsi","type":"iscsi","content":"images","enabled":1,"active":1,"shared":1,"total":0,"used":0,"avail":0},` +
	`{"storage":"disabled","type":"dir","content":"iso","enabled":0,"active":0,"shared":0,"total":0,"used":0,"avail":0}]}`

func performTestRequest(apiURL, _ string, _ url.Values) ([]byte, error) {
	var bytedata = []byte("")

	if strings.HasSuffix(apiURL, "dns") {
		bytedata = []byte(nodeSearchDomainTestData)
	} else if strings.HasSuffix(apiURL, "qemu") {
		bytedata = []byte(qemuTestData)
	} else if strings.HasSuffix(apiURL, "113/config") {
		bytedata = []byte(qemuConfigTestData)
	} else if strings.HasSuffix(apiURL, "lxc") {
		bytedata = []byte(lxcTestData)
	} else if strings.HasSuffix(apiURL, "111/config") {
		bytedata = []byte(lxcConfigTestData)
	} else if strings.HasSuffix(apiURL, "111/status/current") {
		bytedata = []byte(lxcCurrentStatusTestData)
	} else if strings.HasSuffix(apiURL, "113/status/current") {
		bytedata = []byte(qemuCurrentStatusTestData)
	} else if strings.HasSuffix(apiURL, "/nodes/testnode/storage") {
		bytedata = []byte(storageTestData)
	}

	return bytedata, nil
}

func TestGetNodeSearchDomain(t *testing.T) {
	px := &Proxmox{
		NodeName: "testnode",
		Log:      testutil.Logger{},
	}
	require.NoError(t, px.Init())
	px.requestFunction = performTestRequest

	require.NoError(t, px.getNodeSearchDomain())
	require.Equal(t, "test.example.com", px.nodeSearchDomain)
}

func TestGatherLxcData(t *testing.T) {
	px := &Proxmox{
		NodeName:         "testnode",
		Log:              testutil.Logger{},
		nodeSearchDomain: "test.example.com",
	}
	require.NoError(t, px.Init())
	px.requestFunction = performTestRequest

	var acc testutil.Accumulator
	px.gatherVMData(&acc, lxc)

	expected := []telegraf.Metric{
		metric.New(
			"proxmox",
			map[string]string{
				"node_fqdn": "testnode.test.example.com",
				"vm_name":   "container1",
				"vm_fqdn":   "container1.test.example.com",
				"vm_type":   "lxc",
			},
			map[string]any{
				"status":               "running",
				"uptime":               int64(2078164),
				"cpuload":              float64(0.00371567669193613),
				"mem_used":             int64(98500608),
				"mem_total":            int64(536870912),
				"mem_free":             int64(438370304),
				"mem_used_percentage":  float64(18.34716796875),
				"swap_used":            int64(9412608),
				"swap_total":           int64(536870912),
				"swap_free":            int64(527458304),
				"swap_used_percentage": float64(1.75323486328125),
				"disk_used":            int64(744189952),
				"disk_total":           int64(5217320960),
				"disk_free":            int64(4473131008),
				"disk_used_percentage": float64(14.26383306117322),
				"disk_read_bytes":      int64(123456789),
				"disk_write_bytes":     int64(98765432),
				"net_in_bytes":         int64(111222333),
				"net_out_bytes":        int64(444555666),
			},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestGatherQemuData(t *testing.T) {
	px := &Proxmox{
		NodeName:         "testnode",
		Log:              testutil.Logger{},
		nodeSearchDomain: "test.example.com",
	}
	require.NoError(t, px.Init())
	px.requestFunction = performTestRequest

	var acc testutil.Accumulator
	px.gatherVMData(&acc, qemu)

	expected := []telegraf.Metric{
		metric.New(
			"proxmox",
			map[string]string{
				"node_fqdn": "testnode.test.example.com",
				"vm_name":   "qemu1",
				"vm_fqdn":   "qemu1.test.example.com",
				"vm_type":   "qemu",
			},
			map[string]any{
				"status":               "running",
				"uptime":               int64(2159739),
				"cpuload":              float64(0.029336643550795),
				"mem_used":             int64(1722451796),
				"mem_total":            int64(2147483648),
				"mem_free":             int64(425031852),
				"mem_used_percentage":  float64(80.20791206508875),
				"swap_used":            int64(0),
				"swap_total":           int64(0),
				"swap_free":            int64(0),
				"swap_used_percentage": float64(0),
				"disk_used":            int64(0),
				"disk_total":           int64(10737418240),
				"disk_free":            int64(10737418240),
				"disk_used_percentage": float64(0),
				"disk_read_bytes":      int64(8604417024),
				"disk_write_bytes":     int64(2481549824),
				"net_in_bytes":         int64(1469711887),
				"net_out_bytes":        int64(58448585),
			},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestGatherLxcDataWithID(t *testing.T) {
	px := &Proxmox{
		NodeName:              "testnode",
		AdditionalVmstatsTags: []string{"vmid"},
		Log:                   testutil.Logger{},
		nodeSearchDomain:      "test.example.com",
	}
	require.NoError(t, px.Init())
	px.requestFunction = performTestRequest

	var acc testutil.Accumulator
	px.gatherVMData(&acc, lxc)

	expected := []telegraf.Metric{
		metric.New(
			"proxmox",
			map[string]string{
				"node_fqdn": "testnode.test.example.com",
				"vm_name":   "container1",
				"vm_fqdn":   "container1.test.example.com",
				"vm_type":   "lxc",
				"vm_id":     "111",
			},
			map[string]any{
				"status":               "running",
				"uptime":               int64(2078164),
				"cpuload":              float64(0.00371567669193613),
				"mem_used":             int64(98500608),
				"mem_total":            int64(536870912),
				"mem_free":             int64(438370304),
				"mem_used_percentage":  float64(18.34716796875),
				"swap_used":            int64(9412608),
				"swap_total":           int64(536870912),
				"swap_free":            int64(527458304),
				"swap_used_percentage": float64(1.75323486328125),
				"disk_used":            int64(744189952),
				"disk_total":           int64(5217320960),
				"disk_free":            int64(4473131008),
				"disk_used_percentage": float64(14.26383306117322),
				"disk_read_bytes":      int64(123456789),
				"disk_write_bytes":     int64(98765432),
				"net_in_bytes":         int64(111222333),
				"net_out_bytes":        int64(444555666),
			},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestGatherQemuDataWithID(t *testing.T) {
	px := &Proxmox{
		NodeName:              "testnode",
		AdditionalVmstatsTags: []string{"vmid"},
		Log:                   testutil.Logger{},
		nodeSearchDomain:      "test.example.com",
	}
	require.NoError(t, px.Init())
	px.requestFunction = performTestRequest

	var acc testutil.Accumulator
	px.gatherVMData(&acc, qemu)

	expected := []telegraf.Metric{
		metric.New(
			"proxmox",
			map[string]string{
				"node_fqdn": "testnode.test.example.com",
				"vm_name":   "qemu1",
				"vm_fqdn":   "qemu1.test.example.com",
				"vm_type":   "qemu",
				"vm_id":     "113",
			},
			map[string]any{
				"status":               "running",
				"uptime":               int64(2159739),
				"cpuload":              float64(0.029336643550795),
				"mem_used":             int64(1722451796),
				"mem_total":            int64(2147483648),
				"mem_free":             int64(425031852),
				"mem_used_percentage":  float64(80.20791206508875),
				"swap_used":            int64(0),
				"swap_total":           int64(0),
				"swap_free":            int64(0),
				"swap_used_percentage": float64(0),
				"disk_used":            int64(0),
				"disk_total":           int64(10737418240),
				"disk_free":            int64(10737418240),
				"disk_used_percentage": float64(0),
				"disk_read_bytes":      int64(8604417024),
				"disk_write_bytes":     int64(2481549824),
				"net_in_bytes":         int64(1469711887),
				"net_out_bytes":        int64(58448585),
			},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestGather(t *testing.T) {
	px := &Proxmox{
		NodeName: "testnode",
		Log:      testutil.Logger{},
	}
	require.NoError(t, px.Init())
	px.requestFunction = performTestRequest

	var acc testutil.Accumulator
	require.NoError(t, px.Gather(&acc))

	// Results from both tests above
	require.Equal(t, 38, acc.NFields())
}

func TestInitInvalidCollect(t *testing.T) {
	px := &Proxmox{
		Collect: []string{"vms", "foo"},
		Log:     testutil.Logger{},
	}
	require.ErrorContains(t, px.Init(), `invalid 'collect' option "foo"`)
}

func TestGatherStorage(t *testing.T) {
	px := &Proxmox{
		NodeName: "testnode",
		Collect:  []string{"storage"},
		Log:      testutil.Logger{},
	}
	require.NoError(t, px.Init())
	px.requestFunction = performTestRequest

	var acc testutil.Accumulator
	require.NoError(t, px.Gather(&acc))
	require.Empty(t, acc.Errors)

	// The disabled storage must not show up and VMs are not selected
	expected := []telegraf.Metric{
		metric.New(
			"proxmox_storage",
			map[string]string{
				"node_fqdn": "testnode.test.example.com",
				"storage":   "local",
				"type":      "dir",
				"shared":    "false",
			},
			map[string]any{
				"active":          true,
				"used":            int64(4985315328),
				"total":           int64(27194789888),
				"free":            int64(20802076672),
				"used_percentage": float64(4985315328) * 100 / float64(27194789888),
			},
			time.Unix(0, 0),
		),
		metric.New(
			"proxmox_storage",
			map[string]string{
				"node_fqdn": "testnode.test.example.com",
				"storage":   "ceph",
				"type":      "rbd",
				"shared":    "true",
			},
			map[string]any{
				"active":          true,
				"used":            int64(500),
				"total":           int64(2000),
				"free":            int64(1500),
				"used_percentage": float64(25),
			},
			time.Unix(0, 0),
		),
		metric.New(
			"proxmox_storage",
			map[string]string{
				"node_fqdn": "testnode.test.example.com",
				"storage":   "offline",
				"type":      "nfs",
				"shared":    "true",
			},
			map[string]any{"active": false},
			time.Unix(0, 0),
		),
		metric.New(
			"proxmox_storage",
			map[string]string{
				"node_fqdn": "testnode.test.example.com",
				"storage":   "iscsi",
				"type":      "iscsi",
				"shared":    "true",
			},
			map[string]any{"active": true},
			time.Unix(0, 0),
		),
	}
	testutil.RequireMetricsEqual(t, expected, acc.GetTelegrafMetrics(), testutil.IgnoreTime())
}

func TestGatherStorageError(t *testing.T) {
	tests := []struct {
		name     string
		response string
		expected string
	}{
		{
			name:     "API error",
			response: `{"data":null,"message":"hostname lookup 'testnode' failed\n"}`,
			expected: "no storage data received: hostname lookup 'testnode' failed",
		},
		{
			name:     "empty body",
			expected: "decoding message failed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			px := &Proxmox{
				NodeName: "testnode",
				Collect:  []string{"vms", "storage"},
				Log:      testutil.Logger{},
			}
			require.NoError(t, px.Init())
			px.requestFunction = func(apiURL, method string, data url.Values) ([]byte, error) {
				if strings.HasSuffix(apiURL, "/storage") {
					return []byte(tt.response), nil
				}
				return performTestRequest(apiURL, method, data)
			}

			var acc testutil.Accumulator
			require.NoError(t, px.Gather(&acc))
			require.Len(t, acc.Errors, 1)
			require.ErrorContains(t, acc.FirstError(), tt.expected)

			// Failing to get the storages must not affect the VM metrics
			require.True(t, acc.HasMeasurement("proxmox"))
			require.False(t, acc.HasMeasurement("proxmox_storage"))
		})
	}
}

func TestGatherStorageEmpty(t *testing.T) {
	px := &Proxmox{
		NodeName: "testnode",
		Collect:  []string{"storage"},
		Log:      testutil.Logger{},
	}
	require.NoError(t, px.Init())
	px.requestFunction = func(string, string, url.Values) ([]byte, error) {
		return []byte(`{"data":[]}`), nil
	}

	var acc testutil.Accumulator
	require.NoError(t, px.gatherStorage(&acc))
	require.Empty(t, acc.GetTelegrafMetrics())
}

func TestGatherStorageNoSearchDomain(t *testing.T) {
	px := &Proxmox{
		NodeName: "testnode",
		Collect:  []string{"storage"},
		Log:      testutil.Logger{},
	}
	require.NoError(t, px.Init())
	px.requestFunction = performTestRequest

	var acc testutil.Accumulator
	require.NoError(t, px.gatherStorage(&acc))
	require.Equal(t, "testnode", acc.TagValue("proxmox_storage", "node_fqdn"))
}
