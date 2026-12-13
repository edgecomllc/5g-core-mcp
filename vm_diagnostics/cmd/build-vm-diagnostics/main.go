// build-vm-diagnostics builds the existing MCP server with the VM extension.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const originalRegistration = `server := mcp.NewServer(&mcp.Implementation{Name: "open5gs-mcp", Version: version}, opts)
	registerTools(server, socket)`

func main() {
	output := flag.String("o", "open5gs-mcp-vm", "output binary path")
	targetOS := flag.String("goos", runtime.GOOS, "target GOOS")
	targetArch := flag.String("goarch", runtime.GOARCH, "target GOARCH")
	test := flag.Bool("test", false, "run the Go MCP tests with the VM extension")
	flag.Parse()
	if err := build(*output, *targetOS, *targetArch, *test); err != nil {
		log.Fatal(err)
	}
}

func build(output, targetOS, targetArch string, test bool) error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	moduleDir := filepath.Join(root, "open5gs-mcp")
	extensionDir := filepath.Join(root, "vm_diagnostics")
	entrypoint := filepath.Join(moduleDir, "main.go")
	source, err := os.ReadFile(entrypoint)
	if err != nil {
		return fmt.Errorf("run from the repository root: %w", err)
	}
	text := strings.ReplaceAll(string(source), "\r\n", "\n")
	if strings.Count(text, originalRegistration) != 1 {
		return fmt.Errorf("MCP registration in %s changed. Review the VM extension build hook", entrypoint)
	}
	text = strings.Replace(text, originalRegistration, "server := newMCPServerWithVMDiagnostics(version, socket, opts)", 1)

	temporary, err := os.MkdirTemp("", "open5gs-mcp-vm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temporary)
	generated := filepath.Join(temporary, "main.go")
	if err := os.WriteFile(generated, []byte(text), 0600); err != nil {
		return err
	}
	replace := map[string]string{entrypoint: generated}
	for _, name := range []string{"vm_diagnostics.go", "vm_software.go", "vm_systemd.go", "vm_diagnostics_test.go"} {
		packagePath := filepath.Join(moduleDir, name)
		if _, err := os.Stat(packagePath); !os.IsNotExist(err) {
			return fmt.Errorf("cannot add VM extension source at %s: path exists or is inaccessible", packagePath)
		}
		replace[packagePath] = filepath.Join(extensionDir, name)
	}
	config, err := json.Marshal(struct{ Replace map[string]string }{Replace: replace})
	if err != nil {
		return err
	}
	overlay := filepath.Join(temporary, "overlay.json")
	if err := os.WriteFile(overlay, config, 0600); err != nil {
		return err
	}

	goBinary := filepath.Join(runtime.GOROOT(), "bin", "go")
	if runtime.GOOS == "windows" {
		goBinary += ".exe"
	}
	args := []string{"test", "-overlay", overlay, "./..."}
	if !test {
		outputPath, err := filepath.Abs(output)
		if err != nil {
			return err
		}
		args = []string{"build", "-overlay", overlay, "-trimpath", "-o", outputPath, "."}
	}
	cmd := exec.Command(goBinary, args...)
	cmd.Dir = moduleDir
	cmd.Env = append(os.Environ(), "GOOS="+targetOS, "GOARCH="+targetArch, "CGO_ENABLED=0")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}
