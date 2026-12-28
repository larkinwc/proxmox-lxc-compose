package common

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

type volumeDefinition struct {
	Proxmox struct {
		Size    *string `yaml:"size"`
		Storage *string `yaml:"storage"`
	} `yaml:"x-proxmox"`
}

var (
	volumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	storageID  = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_.-]*$`)
)

func resolveVolumes(defs map[string]volumeDefinition) (map[string]NamedVolume, error) {
	result := make(map[string]NamedVolume, len(defs))
	for name, def := range defs {
		if !volumeName.MatchString(name) {
			return nil, fmt.Errorf("invalid volume name")
		}
		v := NamedVolume{Name: name, SizeGB: 8}
		if size := def.Proxmox.Size; size != nil {
			gb, err := sizeInUnits(*size, 3)
			if err != nil {
				return nil, fmt.Errorf("volume %q: invalid x-proxmox.size", name)
			}
			v.SizeGB = gb
		}
		if storage := def.Proxmox.Storage; storage != nil {
			if !storageID.MatchString(*storage) {
				return nil, fmt.Errorf("volume %q: invalid x-proxmox.storage", name)
			}
			v.Storage = *storage
		}
		result[name] = v
	}
	return result, nil
}

type volumeMount struct {
	Type     string `yaml:"type"`
	Source   string `yaml:"source"`
	Target   string `yaml:"target"`
	ReadOnly bool   `yaml:"read_only"`
	bind     string
}

func (m *volumeMount) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.MappingNode {
		type long volumeMount
		if err := decodeMapping(n, (*long)(m)); err != nil {
			return fmt.Errorf("volumes: %w", err)
		}
		if m.Type != "volume" {
			return fmt.Errorf("line %d: volumes only support type volume", n.Line)
		}
		return nil
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return fmt.Errorf("line %d: invalid volumes entry", n.Line)
	}
	source, rest, found := strings.Cut(n.Value, ":")
	if !found || strings.Contains(source, "/") || strings.HasPrefix(source, ".") || strings.HasPrefix(source, "~") {
		// Keep legacy unsupported short mounts for service-scoped CLI validation.
		m.bind = n.Value
		return nil
	}
	m.Source = source
	target, mode, hasMode := strings.Cut(rest, ":")
	if hasMode && mode != "rw" && mode != "ro" {
		return fmt.Errorf("line %d: volumes mode must be ro or rw", n.Line)
	}
	m.Target, m.ReadOnly = target, mode == "ro"
	return nil
}

func attachVolumes(c *Container, service string, mounts []volumeMount, volumes map[string]NamedVolume, owners map[string]string) error {
	if len(mounts) == 0 {
		return nil
	}
	targets := make(map[string]bool)
	if c.Storage != nil {
		for _, mount := range c.Storage.Mounts {
			targets[path.Clean(mount.Target)] = true
		}
	}
	for i, m := range mounts {
		if m.bind != "" {
			c.Volumes = append(c.Volumes, m.bind)
			continue
		}
		v, declared := volumes[m.Source]
		if !declared {
			return fmt.Errorf("mount %d requires a declared named volume; bind mounts are unsupported", i)
		}
		if owner, used := owners[m.Source]; used {
			return fmt.Errorf("mount %d: named volume already used by service %q", i, owner)
		}
		owners[m.Source] = service
		v.Target = path.Clean(m.Target)
		if !path.IsAbs(v.Target) || v.Target == "/" || strings.ContainsAny(m.Target, ",\r\n\x00") || strings.Contains(m.Target+"/", "/../") {
			return fmt.Errorf("mount %d: invalid target; expected absolute path below /", i)
		}
		if targets[v.Target] {
			return fmt.Errorf("mount %d: duplicate target", i)
		}
		targets[v.Target] = true
		v.ReadOnly = m.ReadOnly
		c.NamedVolumes = append(c.NamedVolumes, v)
	}
	return nil
}
