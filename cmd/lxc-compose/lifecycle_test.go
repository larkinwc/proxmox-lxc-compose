package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/spf13/cobra"
)

// Seed existing mappings without provisioning images or requiring a prior up.
func lifecyclePair(t *testing.T) (*fakeBackend, int, int) {
	t.Helper()
	fake, cleanup := setupBackendTest(t)
	t.Cleanup(cleanup)
	configFile = writeComposeFile(t, multiServiceCompose)
	store, err := testProject(t).store()
	if err != nil {
		t.Fatal(err)
	}
	seed := func(name string) int {
		id, err := store.Assign(name, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := fake.Create(id, proxmox.CreateOptions{Hostname: name}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	return fake, seed("db"), seed("web")
}

func TestLifecycleUsesOnlyExistingConfiguredServices(t *testing.T) {
	fake, db, web := lifecyclePair(t)
	guard := &guardedLifecycleBackend{fakeBackend: fake, blockCreate: true, blockDestroy: true}
	proxmoxBackendFactory = func() (proxmox.Backend, error) { return guard, nil }
	templateReadinessFn = func(string) error { return fmt.Errorf("template unavailable") }
	if err := startCmdRunE(nil, nil); err != nil || fake.status[web] != proxmox.StatusRunning || fake.status[db] != proxmox.StatusRunning {
		t.Fatalf("start all: %v, %v", err, fake.status)
	}
	guard.blockStart = true
	if err := startCmdRunE(nil, nil); err != nil {
		t.Fatalf("starting running guests: %v", err)
	}
	configFile = writeComposeFile(t, nginxCompose)
	if err := stopCmdRunE(nil, nil); err != nil || fake.status[web] != proxmox.StatusStopped || fake.status[db] != proxmox.StatusRunning {
		t.Fatalf("stop should leave unlisted guests running: %v, %v", err, fake.status)
	}
	guard.blockStop = true
	if err := stopCmdRunE(nil, nil); err != nil {
		t.Fatalf("stopping stopped guest: %v", err)
	}
	if err := downCmdRunE(nil, nil); err != nil {
		t.Fatalf("down on stopped guest: %v", err)
	}
	guard.blockStart = false
	if err := restartCmdRunE(nil, nil); err != nil || fake.status[web] != proxmox.StatusRunning {
		t.Fatalf("restart stopped guest: %v, %v", err, fake.status)
	}
}

type shutdownProbe struct {
	*fakeBackend
	shutdown func(int, int) error
}

func (b *shutdownProbe) Shutdown(id, timeout int) error { return b.shutdown(id, timeout) }

func TestLifecycleShutdownSelectionAndTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		run     func(*cobra.Command, []string) error
		flags   []string
		timeout int
		want    proxmox.Status
	}{
		{"stop", stopCmdRunE, nil, 10, proxmox.StatusStopped},
		{"restart", restartCmdRunE, []string{"-t", "23"}, 23, proxmox.StatusRunning},
		{"down", downCmdRunE, []string{"--timeout=0"}, 0, proxmox.StatusStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake, db, web := lifecyclePair(t)
			fake.status[db], fake.status[web] = proxmox.StatusRunning, proxmox.StatusRunning
			calls := 0
			probe := &shutdownProbe{fake, func(id, timeout int) error {
				calls++
				if id != web || timeout != tc.timeout {
					t.Fatalf("shutdown VMID %d timeout %d, want %d timeout %d", id, timeout, web, tc.timeout)
				}
				return fake.Stop(id)
			}}
			proxmoxBackendFactory = func() (proxmox.Backend, error) { return probe, nil }
			cmd := &cobra.Command{}
			addShutdownTimeout(cmd)
			if err := cmd.ParseFlags(tc.flags); err != nil {
				t.Fatal(err)
			}
			if err := tc.run(cmd, []string{"web", "web"}); err != nil {
				t.Fatal(err)
			}
			if calls != 1 || fake.status[web] != tc.want || fake.status[db] != proxmox.StatusRunning {
				t.Fatalf("shutdowns = %d, guest states = %v", calls, fake.status)
			}
		})
	}
}

func TestLifecycleRejectsEntireSelectionBeforeMutation(t *testing.T) {
	for _, problem := range []string{"missing", "unmapped", "unrelated", "paused", "unknown"} {
		t.Run(problem, func(t *testing.T) {
			fake, db, web := lifecyclePair(t)
			switch problem {
			case "missing":
				if err := fake.Destroy(web); err != nil {
					t.Fatal(err)
				}
			case "unmapped":
				store, err := testProject(t).store()
				if err != nil {
					t.Fatal(err)
				}
				if err := store.Remove("web"); err != nil {
					t.Fatal(err)
				}
			case "unrelated":
				fake.names[web] = "foreign"
			case "paused":
				fake.status[web] = proxmox.StatusPaused
			case "unknown":
				fake.status[web] = proxmox.StatusUnknown
			}
			if err := startCmdRunE(nil, nil); err == nil || fake.status[db] != proxmox.StatusStopped {
				t.Fatalf("unsafe start: %v, %v", err, fake.status)
			}
			if err := restartCmdRunE(nil, nil); err == nil || fake.status[db] != proxmox.StatusStopped {
				t.Fatalf("unsafe restart: %v, %v", err, fake.status)
			}
			fake.status[db] = proxmox.StatusRunning
			if err := stopCmdRunE(nil, nil); err == nil || fake.status[db] != proxmox.StatusRunning {
				t.Fatalf("unsafe stop: %v, %v", err, fake.status)
			}
			if problem != "missing" {
				removeContainers = true
				t.Cleanup(func() { removeContainers = false })
				if err := downCmdRunE(nil, nil); err == nil || fake.status[db] != proxmox.StatusRunning {
					t.Fatalf("unsafe removal: %v, %v", err, fake.status)
				}
			}
		})
	}
}

func TestStopRejectsNegativeTimeoutAndConcurrentWriter(t *testing.T) {
	fake, record := provisionWeb(t)
	cmd := &cobra.Command{}
	addShutdownTimeout(cmd)
	if err := cmd.ParseFlags([]string{"--timeout=-1"}); err != nil {
		t.Fatal(err)
	}
	if err := stopCmdRunE(cmd, nil); err == nil || !strings.Contains(err.Error(), "timeout") || fake.status[record.VMID] != proxmox.StatusRunning {
		t.Fatalf("negative timeout: %v, %v", err, fake.status)
	}
	lock, err := lockDeployments()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := stopCmdRunE(nil, nil); err == nil || !strings.Contains(err.Error(), "lock") || fake.status[record.VMID] != proxmox.StatusRunning {
		t.Fatalf("concurrent stop: %v, %v", err, fake.status)
	}
}

func TestDownRemovesAlreadyStoppedGuest(t *testing.T) {
	fake, record := provisionWeb(t)
	fake.status[record.VMID] = proxmox.StatusStopped
	guard := &guardedLifecycleBackend{fakeBackend: fake, blockStop: true}
	proxmoxBackendFactory = func() (proxmox.Backend, error) { return guard, nil }
	removeContainers = true
	t.Cleanup(func() { removeContainers = false })
	if err := downCmdRunE(nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, exists := fake.created[record.VMID]; exists {
		t.Fatal("stopped guest was not removed")
	}
}

func TestDownRefusesReassignedVMIDAfterShutdown(t *testing.T) {
	fake, record := provisionWeb(t)
	probe := &shutdownProbe{fake, func(id, timeout int) error {
		fake.names[id] = "replacement"
		return fake.Stop(id)
	}}
	proxmoxBackendFactory = func() (proxmox.Backend, error) { return probe, nil }
	removeContainers = true
	t.Cleanup(func() { removeContainers = false })
	if err := downCmdRunE(nil, nil); err == nil || !strings.Contains(err.Error(), "replacement") {
		t.Fatalf("expected identity mismatch, got %v", err)
	}
	if fake.names[record.VMID] != "replacement" {
		t.Fatal("replacement guest was removed")
	}
	assertDeploymentRecord(t, record)
}
