package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
	"github.com/spf13/cobra"
)

var configFile, projectName string

// Keep -f local to Compose commands: logs -f already means --follow.
func addComposeCommand(cmd *cobra.Command) {
	cmd.Flags().StringVarP(&configFile, "file", "f", "", "Compose file (default lxc-compose.yml)")
	cmd.Flags().StringVarP(&projectName, "project-name", "p", "", "Project name (default derived from file path; legacy for pre-project state)")
	rootCmd.AddCommand(cmd)
}

func resolveConfigFile() string {
	if configFile != "" {
		return configFile
	}
	return "lxc-compose.yml"
}

type project struct {
	Name string
	path string
}

var validProjectName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,62}$`)
var unsafeProjectChars = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)

func namedProject(name string) project {
	if name == "legacy" {
		return project{Name: name, path: vmidStorePath}
	}
	return project{Name: name, path: filepath.Join(filepath.Dir(vmidStorePath), "projects", name, "vmids.json")}
}

func currentProject() (project, error) {
	name := projectName
	if name == "" {
		name = os.Getenv("LXC_COMPOSE_PROJECT_NAME")
	}
	if name == "" {
		path, err := filepath.Abs(resolveConfigFile())
		if err != nil {
			return project{}, fmt.Errorf("resolve compose file path: %w", err)
		}
		// A basename alone conflates different stacks named e.g. 'prod'. The
		// absolute path is stable across edits and needs no file or node access.
		base := unsafeProjectChars.ReplaceAllString(filepath.Base(filepath.Dir(path)), "-")
		base = strings.Trim(base, ".-_")
		if base == "" {
			base = "project"
		}
		digest := sha256.Sum256([]byte(path))
		name = fmt.Sprintf("%.50s-%x", base, digest[:6])
	}
	if !validProjectName.MatchString(name) {
		return project{}, fmt.Errorf("invalid project name %q: use 1-63 letters, digits, dots, underscores or hyphens, starting with a letter or digit", name)
	}
	return namedProject(name), nil
}

func allProjects() ([]project, error) {
	var projects []project
	if _, err := os.Stat(vmidStorePath); err == nil {
		projects = append(projects, namedProject("legacy"))
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(filepath.Dir(vmidStorePath), "projects"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	for _, entry := range entries {
		if entry.IsDir() && validProjectName.MatchString(entry.Name()) && entry.Name() != "legacy" {
			projects = append(projects, namedProject(entry.Name()))
		}
	}
	return projects, nil
}

func (p project) load() (*proxmox.VMIDStore, *deploymentState, error) {
	store, err := p.store()
	if err != nil {
		return nil, nil, err
	}
	state, err := p.deployment()
	return store, state, err
}

type projectInventory struct {
	project
	store    *proxmox.VMIDStore
	state    *deploymentState
	mappings map[string]int
	reserved []int
}

func loadInventory(services []string) (*projectInventory, error) {
	p, err := currentProject()
	if err != nil {
		return nil, err
	}
	store, state, err := p.load()
	if err != nil {
		return nil, fmt.Errorf("load project %q: %w", p.Name, err)
	}
	mappings := store.All()
	reserved, err := p.reservations(mappings, services)
	if err != nil {
		return nil, err
	}
	return &projectInventory{project: p, store: store, state: state, mappings: mappings, reserved: reserved}, nil
}

// Resolve and verify every service before executing commands or freezing any
// guest. Never fall back to a VMID or a matching hostname in another project.
func resolveTargets(backend proxmox.Backend, names []string) ([]proxmox.ContainerInfo, error) {
	inventory, err := loadInventory(names)
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		if _, ok := inventory.mappings[name]; !ok {
			return nil, fmt.Errorf("no VMID mapping for service %q in project %q; check -p or -f", name, inventory.Name)
		}
	}
	local, err := backend.List()
	if err != nil {
		return nil, fmt.Errorf("failed to list containers: %w", err)
	}
	byID := make(map[int]proxmox.ContainerInfo, len(local))
	for _, info := range local {
		byID[info.VMID] = info
	}
	targets := make([]proxmox.ContainerInfo, 0, len(names))
	for _, name := range names {
		id := inventory.mappings[name]
		info, exists := byID[id]
		if !exists {
			return nil, fmt.Errorf("service %q (VMID %d) is missing on this node", name, id)
		}
		record, recorded := inventory.state.services[name]
		if err := validateMappedContainer(name, id, info, record, recorded, inventory.mappings); err != nil {
			return nil, err
		}
		targets = append(targets, info)
	}
	return targets, nil
}

// Reserve other projects' IDs even when a guest is temporarily missing. A
// matching hostname is not sufficient proof of ownership across projects.
func (p project) reservations(mappings map[string]int, services []string) ([]int, error) {
	projects, err := allProjects()
	if err != nil {
		return nil, err
	}
	var reserved []int
	for _, other := range projects {
		if other == p {
			continue
		}
		store, err := other.store()
		if err != nil {
			return nil, fmt.Errorf("read project %q: %w", other.Name, err)
		}
		for _, name := range services {
			if id, mapped := mappings[name]; mapped {
				if _, taken := store.Lookup(id); taken {
					return nil, fmt.Errorf("VMID %d for %s is also mapped by project %q; refusing to use it", id, name, other.Name)
				}
			} else if other.Name == "legacy" && projectName == "" && os.Getenv("LXC_COMPOSE_PROJECT_NAME") == "" {
				if _, exists := store.Get(name); exists {
					return nil, fmt.Errorf("service %q has a pre-project mapping; use -p legacy to manage it or -p NAME for a separate project", name)
				}
			}
		}
		for _, id := range store.All() {
			reserved = append(reserved, id)
		}
	}
	return reserved, nil
}

// Serialize local writers across projects, including the interval between
// reading the cluster inventory and creating a new guest. Close releases the
// advisory lock even after a failed operation; the OS releases it on exit.
func lockDeployments() (*os.File, error) {
	dir := filepath.Dir(vmidStorePath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, ".deployment.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := lockFile(file); err != nil {
		file.Close()
		return nil, fmt.Errorf("cannot lock project state (another deployment may be in progress): %w", err)
	}
	return file, nil
}
