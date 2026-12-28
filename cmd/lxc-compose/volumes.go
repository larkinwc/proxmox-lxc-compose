package main

import (
	"fmt"
	"path"
	"strings"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/common"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/proxmox"
)

type volumeBackend interface {
	AttachVolume(vmid int, hostname string, index int, storage string, sizeGB int, target string, readOnly bool, existing string) (string, error)
	CheckVolumes(vmid int, hostname string, mounts map[int]string, detach bool) error
}

type diskRecord struct {
	ID      string `json:"id"`
	Index   int    `json:"index"`
	SizeGB  int    `json:"size_gb"`
	Storage string `json:"storage"`
}

func validateNamedVolumes(svc *common.Container, opts *proxmox.CreateOptions) error {
	if len(svc.NamedVolumes) == 0 {
		return nil
	}
	seen := map[string]bool{}
	if svc.Storage != nil {
		for _, m := range svc.Storage.Mounts {
			seen[path.Clean(m.Target)] = true
		}
	}
	for _, v := range svc.NamedVolumes {
		if !path.IsAbs(v.Target) || path.Clean(v.Target) != v.Target || v.Target == "/" || strings.ContainsAny(v.Target, ",\x00\r\n") || seen[v.Target] {
			return fmt.Errorf("volume %q: expected a unique clean absolute guest path below /", v.Name)
		}
		seen[v.Target] = true
		if v.SizeGB <= 0 || (v.Storage != "" && !storageID.MatchString(v.Storage)) {
			return fmt.Errorf("volume %q: invalid size or storage", v.Name)
		}
	}
	if len(opts.Mounts)+len(svc.NamedVolumes) > 256 {
		return fmt.Errorf("too many mount points")
	}
	return nil
}

func checkDisks(backend proxmox.Backend, r deploymentRecord, detach bool) error {
	if len(r.Disks) == 0 {
		return nil
	}
	b, ok := backend.(volumeBackend)
	if !ok {
		return fmt.Errorf("backend does not support named volumes")
	}
	ids := make(map[int]string, len(r.Disks))
	for name, d := range r.Disks {
		if d.ID == "" || ids[d.Index] != "" {
			return fmt.Errorf("invalid saved disk for volume %q", name)
		}
		ids[d.Index] = d.ID
	}
	return b.CheckVolumes(r.VMID, r.Hostname, ids, detach)
}

func (s *deploymentState) planVolumes(backend proxmox.Backend, name string, vmid int, exists bool, volumes []common.NamedVolume, opts proxmox.CreateOptions) error {
	r := s.services[name]
	if len(volumes) == 0 && len(r.Disks) == 0 && !r.Incomplete {
		return nil
	}
	if _, ok := backend.(volumeBackend); !ok {
		return fmt.Errorf("backend does not support named volumes")
	}
	if r.Incomplete {
		return fmt.Errorf("interrupted volume operation for %q; inspect the stopped guest and saved disk IDs before recovery", name)
	}
	if len(r.Disks) > 0 && (r.VMID != vmid || r.Hostname != opts.Hostname || r.Unprivileged != opts.Unprivileged) {
		return fmt.Errorf("refusing to change owner or privilege mode of retained volumes for %q", name)
	}
	if len(r.Disks) > 0 && !exists && !r.Retained {
		return fmt.Errorf("guest %q disappeared outside lxc-compose; verify its named volumes before recovery", name)
	}
	matched := 0
	for _, v := range volumes {
		for other, rec := range s.services {
			if _, ok := rec.Disks[v.Name]; ok && other != name {
				return fmt.Errorf("volume %q already belongs to %q", v.Name, other)
			}
		}
		if d, ok := r.Disks[v.Name]; ok {
			matched++
			if d.SizeGB != v.SizeGB || d.Storage != volumeStorage(v, opts) {
				return fmt.Errorf("cannot resize or relocate retained volume %q during up", v.Name)
			}
		}
	}
	if matched != len(r.Disks) {
		return fmt.Errorf("service %q omits retained volumes; restore their declarations before deployment", name)
	}
	if exists {
		return checkDisks(backend, r, false)
	}
	return nil
}

func volumeStorage(v common.NamedVolume, opts proxmox.CreateOptions) string {
	if v.Storage != "" {
		return v.Storage
	}
	return opts.Storage
}

// Persist intent before pct set: even if the process dies after allocation,
// a subsequent down must never destroy a disk with unknown ownership.
func (s *deploymentState) attachDisks(backend proxmox.Backend, name string, vmid int, volumes []common.NamedVolume, opts proxmox.CreateOptions) error {
	b := backend.(volumeBackend)
	r := s.services[name]
	r.VMID, r.Hostname, r.Unprivileged = vmid, opts.Hostname, opts.Unprivileged
	r.Incomplete, r.Retained = true, false
	if r.Disks == nil {
		r.Disks = make(map[string]diskRecord)
	}
	s.services[name] = r
	if err := s.save(); err != nil {
		return err
	}
	for i, v := range volumes {
		d := diskRecord{Index: len(opts.Mounts) + i, Storage: volumeStorage(v, opts), SizeGB: v.SizeGB}
		id, err := b.AttachVolume(vmid, opts.Hostname, d.Index, d.Storage, v.SizeGB, v.Target, v.ReadOnly, r.Disks[v.Name].ID)
		if err != nil {
			return fmt.Errorf("attach volume %q: %w", v.Name, err)
		}
		d.ID = id
		r.Disks[v.Name] = d
		if err := s.save(); err != nil {
			return err
		}
	}
	r.Incomplete = false
	s.services[name] = r
	return s.save()
}

func (s *deploymentState) retainDisks(backend proxmox.Backend, name string) error {
	r := s.services[name]
	if len(r.Disks) == 0 {
		return nil
	}
	r.Incomplete = true
	s.services[name] = r
	if err := s.save(); err != nil {
		return err
	}
	if err := checkDisks(backend, r, true); err != nil {
		return fmt.Errorf("retain named volumes for %q: %w", name, err)
	}
	r.Incomplete, r.Retained = false, true
	r.Digest, r.Fields = "", nil
	s.services[name] = r
	return s.save()
}
