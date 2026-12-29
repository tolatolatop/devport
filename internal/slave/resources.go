package slave

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
)

// Resources describes the VM, not the control-plane host. Memory uses Linux's
// MemAvailable, which includes reclaimable cache. Disk refers to the root FS.
type Resources struct {
	Hostname     string  `json:"hostname"`
	Architecture string  `json:"arch"`
	CPU          int     `json:"cpu"`
	Load         float64 `json:"load_1m"`
	MemoryMB     int     `json:"memory_mb"`
	AvailableMB  int     `json:"available_mb"`
	DiskMB       int     `json:"disk_mb"`
	DiskFreeMB   int     `json:"disk_free_mb"`
	Uptime       int64   `json:"uptime_seconds"`
	Docker       bool    `json:"docker"`
}

func resources() Resources {
	r := Resources{CPU: runtime.NumCPU(), Architecture: runtime.GOARCH}
	r.Hostname, _ = os.Hostname()
	if mem, err := os.ReadFile("/proc/meminfo"); err == nil {
		for line := range strings.SplitSeq(string(mem), "\n") {
			var kb int
			switch {
			case strings.HasPrefix(line, "MemTotal:"):
				fmt.Sscanf(line, "MemTotal: %d", &kb)
				r.MemoryMB = kb / 1024
			case strings.HasPrefix(line, "MemAvailable:"):
				fmt.Sscanf(line, "MemAvailable: %d", &kb)
				r.AvailableMB = kb / 1024
			}
		}
	}
	if load, err := os.ReadFile("/proc/loadavg"); err == nil {
		fmt.Sscan(string(load), &r.Load)
	}
	if uptime, err := os.ReadFile("/proc/uptime"); err == nil {
		var seconds float64
		fmt.Sscan(string(uptime), &seconds)
		r.Uptime = int64(seconds)
	}
	var fs syscall.Statfs_t
	if syscall.Statfs("/", &fs) == nil {
		r.DiskMB = int(fs.Blocks * uint64(fs.Bsize) >> 20)
		r.DiskFreeMB = int(fs.Bavail * uint64(fs.Bsize) >> 20)
	}
	return r
}
