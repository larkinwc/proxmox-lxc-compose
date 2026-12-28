package oci

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ConvertResult describes the outcome of an OCI->LXC conversion.
type ConvertResult struct {
	// OutputPath is the gzip-compressed LXC template tarball.
	OutputPath string
	// Runtime records the effective configuration, including image env and cwd.
	Runtime RuntimeConfig
	// InitWrapperPath is the actual generated guest init path, empty when the
	// effective runtime needs no wrapper and boots distro init directly.
	InitWrapperPath string
	// PostProcess summarizes the rootfs compatibility fixes applied.
	PostProcess PostProcessResult
}

// imageInspect is the common subset of Docker and Podman image metadata.
type imageInspect struct {
	Config struct {
		Entrypoint []string `json:"Entrypoint"`
		Cmd        []string `json:"Cmd"`
		Env        []string `json:"Env"`
		WorkingDir string   `json:"WorkingDir"`
	} `json:"Config"`
}

// inspectImage returns the image's default process, environment and directory.
func inspectImage(engine, image string) (RuntimeConfig, error) {
	inspect := execCommand(engine, "image", "inspect", image)
	inspect.Stderr = os.Stderr
	out, err := inspect.Output()
	if err != nil {
		return RuntimeConfig{}, fmt.Errorf("%s failed to inspect image %q: %w", engine, image, err)
	}
	var inspects []imageInspect
	if err := json.Unmarshal(out, &inspects); err != nil {
		return RuntimeConfig{}, fmt.Errorf("failed to parse %s image inspect output: %w", engine, err)
	}
	if len(inspects) == 0 {
		return RuntimeConfig{}, fmt.Errorf("%s image inspect returned no entries for %q", engine, image)
	}
	config := inspects[0].Config
	runtime := RuntimeConfig{Entrypoint: config.Entrypoint, Command: config.Cmd, WorkingDir: config.WorkingDir, Environment: map[string]string{}}
	for _, variable := range config.Env {
		key, value, ok := strings.Cut(variable, "=")
		if !ok {
			return RuntimeConfig{}, fmt.Errorf("invalid image environment entry %q", variable)
		}
		runtime.Environment[key] = value
	}
	if err := validateRuntime(runtime, nil); err != nil {
		return RuntimeConfig{}, err
	}
	return runtime, nil
}

// ConvertOCIToLXC converts an image and its effective runtime into a gzip LXC
// template. Overrides are validated before pulling or writing to the host.
func ConvertOCIToLXC(imageName, outputPath string, overrides RuntimeOverrides) (*ConvertResult, error) {
	if err := overrides.Validate(); err != nil {
		return nil, err
	}
	engine, err := ResolveEngine()
	if err != nil {
		return nil, err
	}
	if engine == "podman" {
		imageName = podmanImage(imageName)
	}

	// Proxmox/pveam expect a compressed archive; enforce a .tar.gz name.
	if !strings.HasSuffix(outputPath, ".tar.gz") && !strings.HasSuffix(outputPath, ".tgz") {
		outputPath += ".tar.gz"
	}

	if err := os.MkdirAll(filepath.Dir(outputPath), 0755); err != nil {
		return nil, fmt.Errorf("failed to create output directory: %w", err)
	}

	// Pull the image.
	pull := execCommand(engine, "pull", imageName)
	pull.Stdout = os.Stdout
	pull.Stderr = os.Stderr
	if err := pull.Run(); err != nil {
		return nil, fmt.Errorf("%s failed to pull image %q: %w", engine, imageName, err)
	}

	// Capture and resolve image defaults before creating the rootfs.
	defaults, err := inspectImage(engine, imageName)
	if err != nil {
		return nil, err
	}
	runtime, err := ResolveRuntime(defaults, overrides)
	if err != nil {
		return nil, err
	}

	// Create a container so we can export a flattened filesystem.
	create := execCommand(engine, "create", imageName)
	create.Stderr = os.Stderr
	createOut, err := create.Output()
	if err != nil {
		return nil, fmt.Errorf("%s failed to create container: %w", engine, err)
	}
	containerID := strings.TrimSpace(string(createOut))
	if containerID == "" {
		return nil, fmt.Errorf("%s create returned empty container id", engine)
	}
	defer func() {
		if err := execCommand(engine, "rm", "-f", "-v", containerID).Run(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to remove temporary %s container %s: %v\n", engine, containerID, err)
		}
	}()

	// Work in a temp directory: export -> extract -> post-process -> repack.
	workDir, err := os.MkdirTemp("", "lxc-compose-convert-")
	if err != nil {
		return nil, fmt.Errorf("failed to create work directory: %w", err)
	}
	defer os.RemoveAll(workDir)

	rootfs := filepath.Join(workDir, "rootfs")
	if err := os.MkdirAll(rootfs, 0755); err != nil {
		return nil, fmt.Errorf("failed to create rootfs dir: %w", err)
	}

	// Stream the flattened filesystem directly into the confined extractor.
	if err := exportAndExtract(engine, containerID, rootfs); err != nil {
		return nil, err
	}

	// Apply OCI->LXC compatibility fixes.
	post, err := PostProcessRootfs(rootfs, runtime)
	if err != nil {
		return nil, fmt.Errorf("failed to post-process rootfs: %w", err)
	}

	// Repack as a real gzip tarball that Proxmox accepts.
	if err := packGzip(rootfs, outputPath); err != nil {
		return nil, err
	}

	return &ConvertResult{
		OutputPath:      outputPath,
		Runtime:         runtime,
		InitWrapperPath: post.InitWrapperPath,
		PostProcess:     post,
	}, nil
}

// exportAndExtract confines even adversarial exported archive paths to dest.
func exportAndExtract(engine, containerID, dest string) error {
	export := execCommand(engine, "export", containerID)
	pipe, err := export.StdoutPipe()
	if err != nil {
		return fmt.Errorf("pipe %s export: %w", engine, err)
	}
	export.Stderr = os.Stderr
	if err := export.Start(); err != nil {
		return fmt.Errorf("start %s export: %w", engine, err)
	}
	err = extractTar(pipe, dest)
	if err != nil {
		_ = export.Process.Kill()
	}
	waitErr := export.Wait()
	if err != nil {
		return fmt.Errorf("extract container filesystem: %w", err)
	}
	if waitErr != nil {
		return fmt.Errorf("%s export container: %w", engine, waitErr)
	}
	return nil
}

// packGzip creates a gzip-compressed tarball of the rootfs contents. The tar is
// created from inside rootfs so paths are stored relative (./bin, ./etc, ...),
// which is what Proxmox expects for a CT template.
func packGzip(rootfs, outputPath string) error {
	// Write to a temp file first and rename on success so a failed pack never
	// leaves a partial template that cache-existence checks would trust.
	// Generated archives contain runtime environment values and must remain
	// owner-readable only. CreateTemp also avoids following a stale .tmp link.
	out, err := os.CreateTemp(filepath.Dir(outputPath), ".lxc-compose-template-")
	if err != nil {
		return fmt.Errorf("failed to create output file: %w", err)
	}
	tmpPath := out.Name()
	defer func() {
		_ = out.Close()
		_ = os.Remove(tmpPath) // no-op once renamed away
	}()

	// Use the system tar with gzip for correct sparse/xattr handling.
	tarCmd := exec.Command("tar", "-cz", "-C", rootfs, ".")
	tarCmd.Stdout = out
	tarCmd.Stderr = os.Stderr
	if err := tarCmd.Run(); err != nil {
		return fmt.Errorf("failed to pack template: %w", err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("failed to finalize output file: %w", err)
	}
	if err := os.Rename(tmpPath, outputPath); err != nil {
		return fmt.Errorf("failed to move packed template into place: %w", err)
	}
	return nil
}
