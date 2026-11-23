package main

import (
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

// Хардкод: 11 NF ядра Open5GS.
var nfs = []string{"nrf", "scp", "amf", "smf", "upf", "ausf", "udm", "udr", "pcf", "nssf", "bsf"}

// Хардкод: имена контейнеров в docker_open5gs
var containers = []string{"mongo", "nrf", "scp", "amf", "smf", "upf", "ausf", "udm", "udr", "pcf", "nssf", "bsf"}

func checkDocker() ([]Component, error) {
	out, err := exec.Command("docker", "ps", "-a", "--format", "{{.Names}}\t{{.State}}\t{{.Status}}").Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps не выполнился (docker запущен? пользователь в группе docker?): %w", err)
	}
	return dockerComponents(out, containers), nil
}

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

func checkProcesses() ([]Component, error) {
	var res []Component
	for _, nf := range nfs {
		proc := "open5gs-" + nf + "d"
		c := Component{Name: nf, State: "down", Detail: "процесс не найден"}
		if out, err := exec.Command("pgrep", "-x", proc).Output(); err == nil {
			c.State = "up"
			c.Detail = "pid " + strings.Fields(string(out))[0]
		}
		res = append(res, c)
	}
	return res, nil
}
