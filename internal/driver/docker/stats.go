package docker

import (
	"context"
	"encoding/json"
	"fmt"

	"cellbox/internal/sandbox"
	"github.com/moby/moby/client"
)

// Stats retrieves live CPU, memory, and PID telemetry for a Docker sandbox.
func (d *Driver) Stats(ctx context.Context, sb *sandbox.Sandbox) (*sandbox.SandboxStats, error) {
	res, err := d.cli.ContainerStats(ctx, sb.DriverID, client.ContainerStatsOptions{
		Stream: false,
	})
	if err != nil {
		return nil, fmt.Errorf("docker stats: %w", err)
	}
	defer res.Body.Close()

	var raw struct {
		PidsStats struct {
			Current uint64 `json:"current"`
		} `json:"pids_stats"`
		MemoryStats struct {
			Usage uint64 `json:"usage"`
		} `json:"memory_stats"`
		CPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
			OnlineCPUs     uint64 `json:"online_cpus"`
		} `json:"cpu_stats"`
		PreCPUStats struct {
			CPUUsage struct {
				TotalUsage uint64 `json:"total_usage"`
			} `json:"cpu_usage"`
			SystemCPUUsage uint64 `json:"system_cpu_usage"`
		} `json:"precpu_stats"`
	}
	if err := json.NewDecoder(res.Body).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decode docker stats: %w", err)
	}

	var cpuPct float64
	cpuDelta := float64(raw.CPUStats.CPUUsage.TotalUsage - raw.PreCPUStats.CPUUsage.TotalUsage)
	sysDelta := float64(raw.CPUStats.SystemCPUUsage - raw.PreCPUStats.SystemCPUUsage)
	if sysDelta > 0 && cpuDelta > 0 {
		cpus := float64(raw.CPUStats.OnlineCPUs)
		if cpus <= 0 {
			cpus = 1
		}
		cpuPct = (cpuDelta / sysDelta) * cpus * 100.0
	}

	return &sandbox.SandboxStats{
		SandboxID:   sb.ID,
		Driver:      d.Name(),
		Status:      sb.Status,
		MemoryBytes: raw.MemoryStats.Usage,
		CPUPercent:  cpuPct,
		PIDs:        raw.PidsStats.Current,
	}, nil
}

// Pause freezes all processes inside the container to save CPU/RAM.
func (d *Driver) Pause(ctx context.Context, sb *sandbox.Sandbox) error {
	if _, err := d.cli.ContainerPause(ctx, sb.DriverID, client.ContainerPauseOptions{}); err != nil {
		return fmt.Errorf("docker pause: %w", err)
	}
	sb.Status = "paused"
	return nil
}

// Unpause resumes a paused container.
func (d *Driver) Unpause(ctx context.Context, sb *sandbox.Sandbox) error {
	if _, err := d.cli.ContainerUnpause(ctx, sb.DriverID, client.ContainerUnpauseOptions{}); err != nil {
		return fmt.Errorf("docker unpause: %w", err)
	}
	sb.Status = sandbox.StatusRunning
	return nil
}
