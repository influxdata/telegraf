package proxmox

import (
	"encoding/json"
)

var (
	qemu resourceType = "qemu"
	lxc  resourceType = "lxc"
)

type resourceType string

type vmStats struct {
	Data []vmStat `json:"data"`
}

type vmCurrentStats struct {
	Data vmStat `json:"data"`
}

type vmStat struct {
	ID        json.Number `json:"vmid"`
	Name      string      `json:"name"`
	Status    string      `json:"status"`
	UsedMem   json.Number `json:"mem"`
	TotalMem  json.Number `json:"maxmem"`
	UsedDisk  json.Number `json:"disk"`
	TotalDisk json.Number `json:"maxdisk"`
	UsedSwap  json.Number `json:"swap"`
	TotalSwap json.Number `json:"maxswap"`
	Uptime    json.Number `json:"uptime"`
	CPULoad   json.Number `json:"cpu"`
	DiskRead  json.Number `json:"diskread"`
	DiskWrite json.Number `json:"diskwrite"`
	NetIn     json.Number `json:"netin"`
	NetOut    json.Number `json:"netout"`
}

type vmConfig struct {
	Data struct {
		Searchdomain string `json:"searchdomain"`
		Hostname     string `json:"hostname"`
		Template     int    `json:"template"`
	} `json:"data"`
}

type storageStats struct {
	Data    []storageStat `json:"data"`
	Message string        `json:"message"`
}

type storageStat struct {
	Name      string      `json:"storage"`
	Type      string      `json:"type"`
	Enabled   json.Number `json:"enabled"`
	Active    json.Number `json:"active"`
	Shared    json.Number `json:"shared"`
	Used      json.Number `json:"used"`
	Total     json.Number `json:"total"`
	Available json.Number `json:"avail"`
}

type nodeDNS struct {
	Data struct {
		Searchdomain string `json:"search"`
	} `json:"data"`
}

type metrics struct {
	total          int64
	used           int64
	free           int64
	usedPercentage float64
}
