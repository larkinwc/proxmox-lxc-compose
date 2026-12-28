package main

import (
	"fmt"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

type diskBackend struct {
	*fakeBackend
	mounted                string
	allocated              int
	failAttach, failDetach bool
}

func (b *diskBackend) AttachVolume(id int, _ string, index int, storage string, size int, target string, _ bool, existing string) (string, error) {
	if b.status[id] != proxmox.StatusStopped || b.mounted != "" || index != 0 || target != "/data" || size != 2 || storage != "fast" {
		return "", fmt.Errorf("invalid attachment")
	}
	if existing == "" {
		b.allocated++
		existing = fmt.Sprintf("fast:vm-%d-disk-%d", id, b.allocated)
	}
	b.mounted = existing
	if b.failAttach {
		return "", fmt.Errorf("lost reply")
	}
	return existing, nil
}
func (b *diskBackend) CheckVolumes(id int, _ string, mounts map[int]string, detach bool) error {
	if b.mounted == "" || mounts[0] != b.mounted {
		return fmt.Errorf("wrong disk")
	}
	if detach {
		if b.status[id] != proxmox.StatusStopped || b.failDetach {
			return fmt.Errorf("cannot detach")
		}
		b.mounted = ""
	}
	return nil
}
func (b *diskBackend) Destroy(id int) error {
	if b.mounted != "" {
		return fmt.Errorf("destruction would lose data")
	}
	return b.fakeBackend.Destroy(id)
}

func setupDisks(t *testing.T) *diskBackend {
	t.Helper()
	fake, cleanup := setupBackendTest(t)
	t.Cleanup(cleanup)
	b := &diskBackend{fakeBackend: fake}
	proxmoxBackendFactory = func() (proxmox.Backend, error) { return b, nil }
	configFile = writeComposeFile(t, `services:
  db:
    image: local:vztmpl/base.tar.xz
    volumes: [data:/data]
volumes:
  data:
    x-proxmox: {size: 2G, storage: fast}
`)
	removeContainers = true
	t.Cleanup(func() { removeContainers = false })
	return b
}

func TestNamedDiskRetainedThroughRecreateAndRemoval(t *testing.T) {
	b := setupDisks(t)
	if err := upCmdRunE(nil, nil); err != nil {
		t.Fatal(err)
	}
	initial := b.mounted
	if err := upCmdRunE(recreationCommand(t), nil); err != nil {
		t.Fatal(err)
	}
	if initial == "" || b.mounted != initial {
		t.Fatal("replacement lost disk")
	}
	if err := downCmdRunE(nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(b.created) != 0 || b.mounted != "" {
		t.Fatal("guest was not removed")
	}
	if err := upCmdRunE(nil, nil); err != nil {
		t.Fatal(err)
	}
	if b.mounted != initial || b.allocated != 1 {
		t.Fatal("up silently replaced retained disk")
	}
}

func TestNamedDiskFailuresRefuseDestruction(t *testing.T) {
	for _, failure := range []string{"attach", "detach", "swapped", "omitted"} {
		t.Run(failure, func(t *testing.T) {
			b := setupDisks(t)
			b.failAttach = failure == "attach"
			if err := upCmdRunE(nil, nil); (err != nil) != b.failAttach {
				t.Fatalf("initial attach: %v", err)
			}
			switch failure {
			case "detach":
				b.failDetach = true
			case "swapped":
				b.mounted = "unrelated"
			case "omitted":
				configFile = writeComposeFile(t, strings.Replace(nginxCompose, "web:", "db:", 1))
			}
			if err := upCmdRunE(recreationCommand(t), nil); err == nil || strings.Contains(err.Error(), "destruction would lose data") {
				t.Fatalf("unsafe replacement: %v", err)
			}
			if failure != "omitted" {
				if err := downCmdRunE(nil, nil); err == nil || strings.Contains(err.Error(), "destruction would lose data") {
					t.Fatalf("unsafe removal: %v", err)
				}
			}
			if len(b.created) != 1 || b.mounted == "" {
				t.Fatal("lost existing guest or disk")
			}
		})
	}
}
