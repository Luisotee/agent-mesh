package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Luisotee/agent-mesh/daemon/internal/proc"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	v1 "github.com/Luisotee/agent-mesh/daemon/gen/agentmesh/v1"
	"github.com/Luisotee/agent-mesh/daemon/internal/statedir"
)

// What fills a machine is not always agent-mesh's or on the disk that holds its state: under WSL the Linux disk is a file on the
// Windows drive that grows and never shrinks by itself, Docker keeps every build step, and `mesh offload` fills another machine.
// These are shown and warned about, never cleaned from here (offload cleans its own on the build host).

// windowsDrive is the Windows system drive as WSL mounts it, "" outside WSL.
func windowsDrive() string {
	if v, err := os.ReadFile("/proc/sys/kernel/osrelease"); err != nil || !strings.Contains(strings.ToLower(string(v)), "microsoft") {
		return ""
	}
	const mount = "/mnt/c"
	if !realDir(filepath.Join(mount, "Windows")) {
		return "" // not mounted: the folder is on the Linux disk then
	}
	return mount
}

// offloadReadingMaxAge is how long a build host's last reading says anything.
const offloadReadingMaxAge = 7 * 24 * time.Hour

func (d *Daemon) offloadDisk() (r statedir.OffloadDisk, ok bool) {
	b, err := os.ReadFile(d.paths.OffloadDisk())
	if err != nil || json.Unmarshal(b, &r) != nil || r.Host == "" || r.UsedPercent < 0 || r.UsedPercent > 100 {
		return r, false
	}
	return r, d.now().Sub(r.At) < offloadReadingMaxAge
}

// hostParts are the disks and caches beside agent-mesh's own, for `mesh disk`.
func (d *Daemon) hostParts(ctx context.Context) []*v1.DiskPart {
	if hkHome() == "" {
		return nil
	}
	var out []*v1.DiskPart
	if n, freeable, ok := dockerBuildCache(ctx); ok && n > 0 {
		out = append(out, &v1.DiskPart{Name: "Docker build cache", Path: "(Docker's own storage)", Bytes: n, Shared: true,
			Note: fmt.Sprintf("Docker's, shared with your other projects; %s of it is unused: `docker builder prune`", sizeText(freeable))})
	}
	if drive := windowsDrive(); drive != "" {
		if total, free, _, ok := diskSpace(drive); ok && total > 0 {
			out = append(out, &v1.DiskPart{Name: "Windows drive C:", Path: drive, Bytes: int64(total - free), Shared: true,
				Note: fmt.Sprintf("%.0f%% used. WSL's disk is a file on it that grows and does not shrink: space freed in Linux reaches Windows only after you compact it (https://github.com/Luisotee/agent-mesh/blob/main/docs/wsl-disk.md)", 100*(total-free)/total)})
		}
	}
	if r, ok := d.offloadDisk(); ok {
		out = append(out, &v1.DiskPart{Name: "build host " + r.Host, Path: "~" + r.User, Bytes: r.OwnBytes, Shared: true,
			Note: fmt.Sprintf("the offload user's files there; the host's disk was %.0f%% used at %s. `mesh offload` cleans what it leaves", r.UsedPercent, r.At.Local().Format("2006-01-02 15:04"))})
	}
	return out
}

// dockerBuildCache asks Docker how much its build cache holds, and how much of that nothing uses.
func dockerBuildCache(ctx context.Context) (size, freeable int64, ok bool) {
	bin, err := exec.LookPath("docker")
	if err != nil {
		return 0, 0, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := proc.CommandContext(ctx, bin, "system", "df", "--format", "{{json .}}") //nolint:gosec // G204: docker from the PATH, fixed arguments
	cmd.WaitDelay = time.Second
	raw, err := cmd.Output()
	if err != nil {
		return 0, 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		var row struct{ Type, Size, Reclaimable string }
		if json.Unmarshal([]byte(line), &row) == nil && row.Type == "Build Cache" {
			return dockerSize(row.Size), dockerSize(row.Reclaimable), true
		}
	}
	return 0, 0, false
}

var dockerSizeRE = regexp.MustCompile(`^([0-9.]+) ?([kKMGT]?)B`)

// dockerSize reads a size as Docker prints it (`10.6GB`, in powers of 1000).
func dockerSize(s string) int64 {
	m := dockerSizeRE.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	return int64(n * map[string]float64{"": 1, "k": 1e3, "K": 1e3, "M": 1e6, "G": 1e9, "T": 1e12}[m[2]])
}
