package main

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Component — состояние одной сетевой функции (NF) ядра.
type Component struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Detail string `json:"detail"`
}

// Хардкод: 11 NF ядра (10 из Open5GS + eUPF).
var nfs = []string{"nrf", "scp", "amf", "smf", "eupf", "ausf", "udm", "udr", "pcf", "nssf", "bsf"}

// Хардкод: имена контейнеров ядра в lab/docker-compose.yml
var containers = []string{"mongodb", "nrf", "scp", "amf", "smf", "eupf", "ausf", "udm", "udr", "pcf", "nssf", "bsf"}

func checkDocker(ctx context.Context) ([]Component, error) {
	_, end := step(ctx, "docker ps")
	out, err := exec.CommandContext(ctx, "docker", "ps", "-a", "--format", "{{.Names}}\t{{.State}}\t{{.Status}}").Output()
	end(err)
	if err != nil {
		return nil, fmt.Errorf("docker ps не выполнился (docker запущен? пользователь в группе docker?): %w", err)
	}
	comps := dockerComponents(out, containers)
	for _, c := range comps {
		component(ctx, c) // спан с результатом по каждому компоненту (tracing.go)
	}
	return comps, nil
}

// dockerComponents разбирает вывод docker ps и возвращает состояние контейнеров из списка names.
func dockerComponents(out []byte, names []string) []Component {
	seen := map[string][2]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\t")
		if len(f) == 3 {
			seen[f[0]] = [2]string{f[1], f[2]}
		}
	}
	var res []Component
	for _, name := range names {
		c := Component{Name: name, State: "down", Detail: "not found"}
		if s, ok := seen[name]; ok {
			c.Detail = s[1]
			if s[0] == "running" {
				c.State = "up"
			}
		}
		res = append(res, c)
	}
	return res
}

func checkProcesses(ctx context.Context) ([]Component, error) {
	var res []Component
	for _, nf := range nfs {
		proc := "open5gs-" + nf + "d"
		if nf == "eupf" { // eUPF не из Open5GS, процесс называется просто eupf
			proc = "eupf"
		}
		c := Component{Name: nf, State: "down", Detail: "процесс не найден"}
		if out, err := exec.Command("pgrep", "-x", proc).Output(); err == nil {
			c.State = "up"
			c.Detail = "pid " + strings.Fields(string(out))[0]
		}
		component(ctx, c)
		res = append(res, c)
	}
	return res, nil
}
