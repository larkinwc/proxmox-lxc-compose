package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/larkinwc/proxmox-lxc-compose/pkg/common"
	"github.com/larkinwc/proxmox-lxc-compose/pkg/oci"
)

func serviceNetwork(network *common.NetworkConfig) []oci.RuntimeNetwork {
	if network == nil {
		return nil
	}
	interfaces := network.Interfaces
	if len(interfaces) == 0 && (network.Type != "" || network.Bridge != "" || network.IP != "" || network.DHCP) {
		// Match the legacy translation path, which uses the default eth0 name.
		interfaces = []common.NetworkInterface{{IP: network.IP, Gateway: network.Gateway, DHCP: network.DHCP}}
	}
	if len(interfaces) == 0 {
		return nil
	}
	result := make([]oci.RuntimeNetwork, len(interfaces))
	for i, iface := range interfaces {
		name := iface.Interface
		if name == "" {
			name = fmt.Sprintf("eth%d", i)
		}
		result[i] = oci.RuntimeNetwork{Name: name, IP: iface.IP, Gateway: iface.Gateway, DHCP: iface.DHCP}
	}
	return result
}

// templatePathFn resolves a volume using the node's configured storage backend.
var templatePathFn = func(volid string) (string, error) {
	out, err := exec.Command("pvesm", "path", volid).Output()
	if err != nil {
		return "", fmt.Errorf("resolve template %q: %w", volid, err)
	}
	path := strings.TrimSpace(string(out))
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("pvesm returned non-absolute template path %q", path)
	}
	return path, nil
}

func cachePath(identity interface{}) string {
	data, _ := json.Marshal(identity) // all identities are JSON-safe structs
	digest := sha256.Sum256(data)
	return filepath.Join(templateCacheDir, fmt.Sprintf("oci-%x.tar.gz", digest))
}

const runtimeCacheVersion = 3

func ociTemplatePath(image string) string {
	return cachePath(struct {
		Version int
		Image   string
	}{runtimeCacheVersion, image})
}

type runtimeCache struct {
	Version int
	Result  oci.ConvertResult
}

func cachedRuntime(path string) (*oci.ConvertResult, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	data, err := os.ReadFile(path + ".json")
	if err != nil {
		return nil, false
	}
	var metadata runtimeCache
	if json.Unmarshal(data, &metadata) != nil || metadata.Version != runtimeCacheVersion || metadata.Result.OutputPath != path {
		return nil, false
	}
	return &metadata.Result, true
}

func saveRuntime(result *oci.ConvertResult) error {
	data, err := json.Marshal(runtimeCache{Version: runtimeCacheVersion, Result: *result})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(result.OutputPath), ".runtime-metadata-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), result.OutputPath+".json")
}

// Stage beside the cache so a failed pull leaves the last usable pair intact.
func prepareCachedRuntime(path string, force bool, convert func(string) (*oci.ConvertResult, error)) (*oci.ConvertResult, error) {
	if !force {
		if result, ok := cachedRuntime(path); ok {
			return result, nil
		}
	}
	if err := os.MkdirAll(templateCacheDir, 0755); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(templateCacheDir, ".refresh-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	archive := filepath.Join(stage, filepath.Base(path))
	result, err := convert(archive)
	if err != nil {
		return nil, err
	}
	// Never pair newly published bytes with the previous runtime, even if
	// interrupted between the archive and metadata renames.
	if err := os.Remove(path + ".json"); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("invalidate cached runtime: %w", err)
	}
	if err := os.Rename(archive, path); err != nil {
		return nil, fmt.Errorf("publish template: %w", err)
	}
	result.OutputPath = path
	if err := saveRuntime(result); err != nil {
		return nil, fmt.Errorf("save cached runtime: %w", err)
	}
	return result, nil
}

// Only image defaults belong in the base shared by pull and up.
func prepareOCIBase(out io.Writer, name, image string, force bool) (*oci.ConvertResult, error) {
	path := ociTemplatePath(image)
	return prepareCachedRuntime(path, force, func(output string) (*oci.ConvertResult, error) {
		fmt.Fprintf(out, "Pulling and converting OCI image %q for service %q...\n", image, name)
		result, err := ociConvertFn(image, output, oci.RuntimeOverrides{})
		if err != nil {
			return nil, fmt.Errorf("convert image %q: %w", image, err)
		}
		return result, nil
	})
}

func prepared(result *oci.ConvertResult) preparedTemplate {
	return preparedTemplate{OSTemplate: "local:vztmpl/" + filepath.Base(result.OutputPath), InitCmd: result.InitWrapperPath}
}

// serviceRuntime validates the user-supplied runtime without preparing an image.
func serviceRuntime(name string, svc common.Container) (oci.RuntimeOverrides, []oci.RuntimeNetwork, error) {
	overrides := oci.RuntimeOverrides{Command: svc.Command, Entrypoint: svc.Entrypoint, Env: svc.Env, Environment: svc.Environment}
	network := serviceNetwork(svc.Network)
	if _, err := oci.ResolveRuntime(oci.RuntimeConfig{Network: network}, overrides); err != nil {
		return overrides, nil, fmt.Errorf("service %q: %w", name, err)
	}
	if svc.Image == "" {
		return overrides, nil, fmt.Errorf("service %q requires an image", name)
	}
	return overrides, network, nil
}

// prepareServiceTemplate isolates each effective runtime configuration in its own
// archive. Empty env maps add no values; neither nil nor empty clears image Env.
func prepareServiceTemplate(name string, svc common.Container, force bool) (preparedTemplate, error) {
	overrides, network, err := serviceRuntime(name, svc)
	if err != nil {
		return preparedTemplate{}, err
	}
	hasOverrides := svc.Command != nil || svc.Entrypoint != nil || len(svc.Env) != 0 || len(svc.Environment) != 0 || (!isProxmoxVolid(svc.Image) && network != nil)
	if isProxmoxVolid(svc.Image) && !hasOverrides {
		return preparedTemplate{OSTemplate: svc.Image}, nil
	}

	var defaults oci.RuntimeConfig
	var source string
	if isProxmoxVolid(svc.Image) {
		var err error
		source, err = templatePathFn(svc.Image)
		if err != nil {
			return preparedTemplate{}, err
		}
	} else {
		base, err := prepareOCIBase(os.Stdout, name, svc.Image, force)
		if err != nil {
			return preparedTemplate{}, err
		}
		if !hasOverrides {
			return prepared(base), nil
		}
		defaults, source = base.Runtime, base.OutputPath
	}
	defaults.Network = network
	runtime, err := oci.ResolveRuntime(defaults, overrides)
	if err != nil {
		return preparedTemplate{}, err
	}
	// Include the source bytes, not just its volid: a force-refreshed image cannot
	// reuse an override archive derived from a previous image revision.
	sourceFile, err := os.Open(source)
	if err != nil {
		return preparedTemplate{}, err
	}
	digest := sha256.New()
	_, err = io.Copy(digest, sourceFile)
	closeErr := sourceFile.Close()
	if err != nil {
		return preparedTemplate{}, err
	}
	if closeErr != nil {
		return preparedTemplate{}, closeErr
	}
	outPath := cachePath(struct {
		Version int
		Image   string
		Source  string
		Runtime oci.RuntimeConfig
	}{runtimeCacheVersion, svc.Image, fmt.Sprintf("%x", digest.Sum(nil)), runtime})
	result, err := prepareCachedRuntime(outPath, force, func(output string) (*oci.ConvertResult, error) {
		return oci.ConvertTemplateRuntime(source, output, runtime)
	})
	if err != nil {
		return preparedTemplate{}, fmt.Errorf("service %q runtime: %w", name, err)
	}
	return prepared(result), nil
}
