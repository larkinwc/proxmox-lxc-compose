package main

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

func testProject(t *testing.T) project {
	t.Helper()
	p, err := currentProject()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaultProjectsAreStableAndPathScoped(t *testing.T) {
	_, cleanup := setupBackendTest(t)
	defer cleanup()
	projectName = ""
	configFile = "stacks/prod/lxc-compose.yml"
	first := testProject(t)
	abs, err := filepath.Abs(configFile)
	if err != nil {
		t.Fatal(err)
	}
	configFile = abs
	if testProject(t) != first {
		t.Fatal("absolute and relative paths created distinct projects")
	}
	for _, path := range []string{"other/prod/lxc-compose.yml", "stacks/prod/other.yml"} {
		configFile = path
		if testProject(t).path == first.path {
			t.Fatalf("different file %q shares project %q", path, first.Name)
		}
	}
	t.Setenv("LXC_COMPOSE_PROJECT_NAME", "from-env")
	if testProject(t).Name != "from-env" {
		t.Fatal("environment did not override file identity")
	}
	projectName = "chosen"
	if testProject(t).Name != "chosen" {
		t.Fatal("explicit project did not override environment")
	}
	for _, projectName = range []string{"../escape", "..", "/root", "bad name", strings.Repeat("a", 64)} {
		if _, err := currentProject(); err == nil {
			t.Errorf("accepted unsafe project %q", projectName)
		}
	}
}

func TestSameServiceInDifferentProjects(t *testing.T) {
	fake, first := provisionWeb(t)
	projectName = "other"
	configFile = writeComposeFile(t, nginxCompose+"    memory: {limit: 512M}\n")
	if err := upCmdRunE(nil, nil); err != nil {
		t.Fatal(err)
	}
	second, err := testProject(t).deployment()
	if err != nil {
		t.Fatal(err)
	}
	id := second.services["web"].VMID
	if id == first.VMID || fake.created[id].MemoryMB != 512 {
		t.Fatalf("projects did not receive independent guests: %+v", fake.created)
	}
	var executed int
	fake.execFn = func(vmid int, _ []string, _ io.Reader, _, _ io.Writer) error {
		executed = vmid
		return nil
	}
	if err := runExec(execCommand(), []string{"web", "id"}); err != nil || executed != id {
		t.Fatalf("executed in %d, want %d: %v", executed, id, err)
	}
	if err := pauseCmdRunE(nil, []string{"web"}); err != nil || fake.status[id] != proxmox.StatusPaused || fake.status[first.VMID] != proxmox.StatusRunning {
		t.Fatalf("wrong project paused: %v, %v", fake.status, err)
	}
	if err := unpauseCmdRunE(nil, []string{"web"}); err != nil {
		t.Fatal(err)
	}
	removeContainers = true
	defer func() { removeContainers = false }()
	if err := downCmdRunE(nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(fake.created) != 1 || fake.status[first.VMID] != proxmox.StatusRunning {
		t.Fatalf("teardown crossed projects: %v", fake.status)
	}
	projectName = "test"
	assertDeploymentRecord(t, first)
}

func TestMissingLegacyGuestKeepsItsReservation(t *testing.T) {
	fake, cleanup := setupBackendTest(t)
	defer cleanup()
	configFile = writeComposeFile(t, nginxCompose)
	projectName = "legacy"
	if err := upCmdRunE(nil, nil); err != nil {
		t.Fatal(err)
	}
	store, err := testProject(t).store()
	if err != nil {
		t.Fatal(err)
	}
	id, _ := store.Get("web")
	if err := fake.Destroy(id); err != nil {
		t.Fatal(err)
	}
	projectName = ""
	if err := upCmdRunE(nil, nil); err == nil || !strings.Contains(err.Error(), "-p legacy") {
		t.Fatalf("ambiguous legacy service: %v", err)
	}
	projectName = "other"
	if err := upCmdRunE(nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, taken := fake.created[id]; taken {
		t.Fatalf("reused legacy VMID %d", id)
	}
	projectName = "legacy"
	if err := upCmdRunE(nil, nil); err != nil || len(fake.created) != 2 || fake.status[id] != proxmox.StatusRunning {
		t.Fatalf("legacy recovery failed: %v, %v", fake.status, err)
	}
}

func TestConcurrentWriterCannotAllocateSameVMID(t *testing.T) {
	fake, cleanup := setupBackendTest(t)
	defer cleanup()
	configFile = writeComposeFile(t, nginxCompose)
	lock, err := lockDeployments()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := upCmdRunE(nil, nil); err == nil || !strings.Contains(err.Error(), "lock") || len(fake.created) != 0 {
		t.Fatalf("concurrent up not blocked: %v, %v", err, fake.created)
	}
}
