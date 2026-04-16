package main

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/alecthomas/kong"
)

const (
	tokenTimeout = 60 * time.Second
	labelDir     = "jlab.dir"
	namePrefix   = "jlab-"
)

// ── CLI definition ────────────────────────────────────────────────────────────

var cli struct {
	Run  RunCmd  `cmd:"" default:"withargs" help:"Launch Jupyter Lab (default)."`
	List ListCmd `cmd:"" help:"List running Jupyter Lab instances."`
	Stop StopCmd `cmd:"" help:"Stop a running Jupyter Lab instance."`
	Open OpenCmd `cmd:"" help:"Open an already-running Jupyter Lab instance."`
}

type RunCmd struct {
	Dir        string `arg:"" optional:"" help:"Directory to mount at /home/jupyter/work. Defaults to current directory."`
	Name       string `help:"Container name (auto-generated if empty)." short:"n"`
	Image      string `help:"Container image to use." default:"jupyter:latest" short:"i"`
	NoOpen     bool   `help:"Skip opening the browser." name:"no-open"`
	Foreground bool   `help:"Stream logs to stdout and stop the container on Ctrl-C." short:"f"`
}

type ListCmd struct{}

type StopCmd struct {
	Name string `arg:"" optional:"" help:"Container name to stop. Defaults to the instance bound to the current directory."`
}

type OpenCmd struct {
	Name string `arg:"" help:"Name of jlab instance"`
}

// ── Entry point ───────────────────────────────────────────────────────────────

func main() {
	ctx := kong.Parse(&cli,
		kong.Name("jlab"),
		kong.Description("Launch and manage Jupyter Lab containers."),
	)
	ctx.FatalIfErrorf(ctx.Run())
}

// ── Subcommand implementations ────────────────────────────────────────────────

func (r *RunCmd) Run() error {
	targetDir := r.Dir
	if targetDir == "" {
		targetDir = "."
	}

	absDir, err := filepath.Abs(targetDir)
	if err != nil {
		return fmt.Errorf("resolving path: %w", err)
	}
	if _, err := os.Stat(absDir); os.IsNotExist(err) {
		return fmt.Errorf("directory does not exist: %s", absDir)
	}

	containerName := r.Name
	if containerName == "" {
		containerName = generateName(absDir)
	}

	fmt.Printf("Starting Jupyter Lab...\n")
	fmt.Printf("  Directory : %s\n", absDir)
	fmt.Printf("  Container : %s\n", containerName)
	fmt.Println()

	runArgs := []string{
		"run", "-d",
		"--name", containerName,
		"--label", labelDir + "=" + absDir,
		"-v", absDir + ":/home/jupyter/work",
		"-m", "8G",
		"-c", "4",
		r.Image,
	}
	if out, err := run("container", runArgs...); err != nil {
		return fmt.Errorf("starting container: %w\n%s", err, out)
	}

	installDeps(containerName, absDir)

	fmt.Print("Waiting for Jupyter to start")
	url, err := waitForURL(containerName)
	fmt.Println()
	if err != nil {
		stopContainer(containerName)
		return fmt.Errorf("waiting for Jupyter: %w", err)
	}

	fmt.Printf("Jupyter Lab is ready: %s\n\n", url)

	if !r.NoOpen {
		if out, err := run("open", url); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not open browser: %v\n%s\n", err, out)
		}
	}

	if r.Foreground {
		runForeground(containerName)
	} else {
		fmt.Printf("Container running in background.\n")
		fmt.Printf("To stop: jlab stop %s\n", containerName)
	}
	return nil
}

func (l *ListCmd) Run() error {
	instances, err := listInstances()
	if err != nil {
		return err
	}
	if len(instances) == 0 {
		fmt.Println("No running Jupyter Lab instances.")
		return nil
	}

	// Column widths.
	nameW, addrW, dirW := len("NAME"), len("ADDRESS"), len("DIRECTORY")
	for _, ins := range instances {
		if len(ins.name) > nameW {
			nameW = len(ins.name)
		}
		if len(ins.addr) > addrW {
			addrW = len(ins.addr)
		}
		if len(ins.dir) > dirW {
			dirW = len(ins.dir)
		}
	}

	row := fmt.Sprintf("%%-%ds  %%-%ds  %%s\n", nameW, addrW)
	fmt.Printf(row, "NAME", "ADDRESS", "DIRECTORY")
	fmt.Printf(row, strings.Repeat("-", nameW), strings.Repeat("-", addrW), strings.Repeat("-", dirW))
	for _, ins := range instances {
		fmt.Printf(row, ins.name, ins.addr, ins.dir)
	}
	return nil
}

func (o *OpenCmd) Run() error {
	out, err := run("container", "list")
	if err != nil {
		return fmt.Errorf("listing containers: %w", err)
	}
	for i, line := range strings.Split(out, "\n") {
		if i == 0 {
			continue // header
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if strings.HasPrefix(fields[0], namePrefix) {
			if o.Name == fields[0] {
				return OpenName(o.Name)
			}
		}
	}
	return fmt.Errorf("no Jupyter Lab instance found with name %s", o.Name)

}

func OpenName(name string) error {
	cdata, err := inspectContainer(name)
	if err != nil {
		return err
	}
	addr := cdata.addr
	url := fmt.Sprintf("http://%s:8888/lab", addr)
	if out, err := run("open", url); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not open browser: %v\n%s\n", err, out)
	}
	return nil
}

func (s *StopCmd) Run() error {
	name := s.Name
	if name == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return fmt.Errorf("getting current directory: %w", err)
		}
		instances, err := listInstances()
		if err != nil {
			return err
		}
		for _, ins := range instances {
			if ins.dir == cwd {
				name = ins.name
				break
			}
		}
		if name == "" {
			return fmt.Errorf("no Jupyter Lab instance bound to %s", cwd)
		}
	}

	out, err := run("container", "stop", name)
	if err != nil {
		return fmt.Errorf("stopping container: %w\n%s", err, out)
	}
	fmt.Printf("Stopped %s\n", name)
	return nil
}

// ── Instance listing ──────────────────────────────────────────────────────────

type instance struct {
	name string
	addr string
	dir  string
}

func listInstances() ([]instance, error) {
	out, err := run("container", "list")
	if err != nil {
		return nil, fmt.Errorf("listing containers: %w", err)
	}

	var names []string
	for i, line := range strings.Split(out, "\n") {
		if i == 0 {
			continue // header
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if strings.HasPrefix(fields[0], namePrefix) {
			names = append(names, fields[0])
		}
	}

	var instances []instance
	for _, name := range names {
		info, err := inspectContainer(name)
		if err != nil {
			continue
		}
		instances = append(instances, instance{
			name: name,
			addr: info.addr,
			dir:  info.dir,
		})
	}
	return instances, nil
}

type containerInfo struct {
	addr string
	dir  string
}

func inspectContainer(name string) (containerInfo, error) {
	out, err := run("container", "inspect", name)
	if err != nil {
		return containerInfo{}, err
	}

	var result []struct {
		Networks []struct {
			IPv4Address string `json:"ipv4Address"`
		} `json:"networks"`
		Configuration struct {
			Labels map[string]string `json:"labels"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil {
		return containerInfo{}, err
	}
	if len(result) == 0 {
		return containerInfo{}, nil
	}

	addr := ""
	if len(result[0].Networks) > 0 {
		addr = result[0].Networks[0].IPv4Address
		if i := strings.Index(addr, "/"); i != -1 {
			addr = addr[:i]
		}
	}

	dir := result[0].Configuration.Labels[labelDir]
	return containerInfo{addr: addr, dir: dir}, nil
}

// ── Helpers ───────────────────────────────────────────────────────────────────

func installDeps(containerName, dir string) {
	hasPyproject := fileExists(filepath.Join(dir, "pyproject.toml"))
	hasRequirements := fileExists(filepath.Join(dir, "requirements.txt"))

	if !hasPyproject && !hasRequirements {
		return
	}

	fmt.Println("Installing project dependencies...")

	if hasPyproject {
		fmt.Print("  pyproject.toml → uv pip install -e .")
		out, err := run("container", "exec", containerName,
			"uv", "pip", "install", "--python", "/home/jupyter/.venv/bin/python",
			"-e", "/home/jupyter/work")
		if err != nil {
			fmt.Fprintf(os.Stderr, "\nwarning: failed to install pyproject.toml deps: %v\n%s\n", err, out)
		} else {
			fmt.Println(" ✓")
		}
	}

	if hasRequirements {
		fmt.Print("  requirements.txt → uv pip install -r requirements.txt")
		out, err := run("container", "exec", containerName,
			"uv", "pip", "install", "--python", "/home/jupyter/.venv/bin/python",
			"-r", "/home/jupyter/work/requirements.txt")
		if err != nil {
			fmt.Fprintf(os.Stderr, "\nwarning: failed to install requirements.txt deps: %v\n%s\n", err, out)
		} else {
			fmt.Println(" ✓")
		}
	}

	fmt.Println()
}

func waitForURL(containerName string) (string, error) {
	deadline := time.Now().Add(tokenTimeout)

	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		fmt.Print(".")

		token := ""
		out, _ := run("container", "logs", containerName)
		for _, line := range strings.Split(out, "\n") {
			if !strings.Contains(line, "lab?token=") {
				continue
			}
			for _, field := range strings.Fields(line) {
				if idx := strings.Index(field, "lab?token="); idx != -1 {
					token = field[idx+len("lab?token="):]
					break
				}
			}
			if token != "" {
				break
			}
		}
		if token == "" {
			continue
		}

		info, err := inspectContainer(containerName)
		if err != nil || info.addr == "" {
			continue
		}

		return fmt.Sprintf("http://%s:8888/lab?token=%s", info.addr, token), nil
	}

	return "", fmt.Errorf("timed out after %s", tokenTimeout)
}

func runForeground(containerName string) {
	fmt.Println("Running in foreground (Ctrl-C to stop)...")

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	cmd := exec.Command("container", "logs", "-f", containerName)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not stream logs: %v\n", err)
	}

	<-sigs
	fmt.Println("\nStopping container...")
	if err := cmd.Process.Kill(); err != nil && !strings.Contains(err.Error(), "already finished") {
		fmt.Fprintf(os.Stderr, "warning: killing log stream: %v\n", err)
	}
	stopContainer(containerName)
}

func stopContainer(name string) {
	if out, err := run("container", "stop", name); err != nil {
		fmt.Fprintf(os.Stderr, "warning: stopping container: %v\n%s\n", err, out)
	}
}

func run(name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func generateName(dir string) string {
	base := filepath.Base(dir)
	var safe strings.Builder
	for _, r := range strings.ToLower(base) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			safe.WriteRune(r)
		} else {
			safe.WriteRune('-')
		}
	}
	suffix := rand.New(rand.NewSource(time.Now().UnixNano())).Intn(0x10000)
	return fmt.Sprintf("%s%s-%04x", namePrefix, strings.Trim(safe.String(), "-"), suffix)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
