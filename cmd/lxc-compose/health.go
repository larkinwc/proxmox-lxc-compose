package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/common"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

// waitReady uses the caller's deadline for startup and a separate timeout for
// each guest probe. A nil check only requires the container to be running.
func waitReady(ctx context.Context, backend proxmox.Backend, name string, id int, check *common.Healthcheck) error {
	var graceEnd time.Time
	failures := 0
	for ctx.Err() == nil {
		status, err := backend.Status(id)
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			return fmt.Errorf("%s (VMID %d): checking status: %w", name, id, err)
		}

		delay := 250 * time.Millisecond
		if status == proxmox.StatusRunning {
			if check == nil {
				return nil
			}
			started := time.Now()
			if graceEnd.IsZero() {
				graceEnd = started.Add(check.StartPeriod)
			}
			// Neither guest output nor exec errors are safe to print: both
			// may contain credentials from the healthcheck command.
			probe, cancel := context.WithTimeout(ctx, check.Timeout)
			err := backend.Exec(probe, id, check.Test, nil, io.Discard, io.Discard)
			healthy := err == nil && probe.Err() == nil
			cancel()
			if ctx.Err() != nil {
				break
			}
			if healthy {
				return nil
			}
			if !started.Before(graceEnd) {
				failures++
				if failures >= check.Retries {
					return fmt.Errorf("%s (VMID %d): unhealthy (healthcheck failures: %d)", name, id, failures)
				}
			}
			delay = check.Interval
		}

		select {
		case <-ctx.Done():
		case <-time.After(delay):
		}
	}
	return fmt.Errorf("waiting for %s (VMID %d): %w", name, id, ctx.Err())
}
