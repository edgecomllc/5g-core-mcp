package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type vmSoftware struct {
	Packages       []vmPackage `json:"key_packages"`
	PackagesError  string      `json:"packages_error,omitempty"`
	Updates        vmUpdates   `json:"updates"`
	RebootRequired *bool       `json:"reboot_required,omitempty"`
}

type vmPackage struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type vmUpdates struct {
	Status        string      `json:"status"`
	Count         *int        `json:"count,omitempty"`
	Sample        []vmPackage `json:"sample,omitempty"`
	OldestRelease *time.Time  `json:"oldest_cached_release_mtime,omitempty"`
	CacheAgeHours *int        `json:"oldest_cached_release_age_hours,omitempty"`
	Problem       string      `json:"problem,omitempty"`
}

func readVMSoftware(ctx context.Context, now time.Time) vmSoftware {
	var out vmSoftware
	data, _, err := vmCommand(ctx, "/usr/bin/dpkg-query", "-W", "-f=${Package}\t${Architecture}\t${Version}\t${db:Status-Status}\n")
	if err != nil {
		out.PackagesError = err.Error()
	} else {
		out.Packages = parseVMInstalledPackages(string(data))
	}
	if _, err := os.Stat("/usr/bin/apt"); os.IsNotExist(err) {
		out.Updates = vmUpdates{Status: "unsupported", Problem: "проверка обновлений доступна для APT"}
		return out
	}
	if _, err := os.Stat("/run/reboot-required"); err == nil || os.IsNotExist(err) {
		reboot := err == nil
		out.RebootRequired = &reboot
	}
	out.Updates = checkVMUpdates(ctx, now)
	return out
}

func parseVMInstalledPackages(data string) []vmPackage {
	packages := []vmPackage{}
	for _, line := range strings.Split(data, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 || fields[3] != "installed" {
			continue
		}
		switch fields[0] {
		case "fail2ban", "openssh-server", "docker.io", "docker-ce", "containerd", "containerd.io", "systemd", "unattended-upgrades":
			packages = append(packages, vmPackage{fields[0] + ":" + fields[1], fields[2]})
		}
	}
	return packages
}

func checkVMUpdates(ctx context.Context, now time.Time) vmUpdates {
	const listsDir = "/var/lib/apt/lists"
	result := vmUpdates{Status: "unavailable"}
	entries, err := os.ReadDir(listsDir)
	if err != nil {
		result.Problem = "локальные индексы APT недоступны"
		return result
	}
	hasPackages := false
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		name := entry.Name()
		base := strings.TrimSuffix(name, filepath.Ext(name))
		if strings.HasSuffix(name, "_Packages") || strings.HasSuffix(base, "_Packages") {
			hasPackages = true
		}
		if strings.HasSuffix(name, "_InRelease") || strings.HasSuffix(name, "_Release") {
			if info, err := entry.Info(); err == nil {
				stamp := info.ModTime().UTC()
				if result.OldestRelease == nil || stamp.Before(*result.OldestRelease) {
					result.OldestRelease = &stamp
				}
			}
		}
	}
	if result.OldestRelease != nil {
		hours := int(now.Sub(*result.OldestRelease).Hours())
		result.CacheAgeHours = &hours
	}
	if !hasPackages {
		result.Problem = "в локальном кэше APT отсутствуют индексы пакетов"
		return result
	}
	data, stderr, err := vmCommand(ctx, "/usr/bin/apt", "-o", "Dir::Cache::pkgcache=", "-o", "Dir::Cache::srcpkgcache=", "list", "--upgradable")
	if err != nil {
		result.Problem = err.Error()
		return result
	}
	if strings.Contains(stderr, "E:") || strings.Contains(stderr, "W:") {
		result.Problem = "APT сообщил о проблеме при чтении локальных индексов"
		return result
	}
	count, packages, err := parseVMUpdateList(string(data))
	if err != nil {
		result.Problem = err.Error()
		return result
	}
	result.Status, result.Count, result.Sample = "cached", &count, packages
	return result
}

func parseVMUpdateList(data string) (int, []vmPackage, error) {
	const sampleLimit = 25
	var count int
	var packages []vmPackage
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line == "Listing..." {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			return 0, nil, fmt.Errorf("неожиданный формат списка обновлений APT")
		}
		name, _, ok := strings.Cut(fields[0], "/")
		if !ok || name == "" {
			return 0, nil, fmt.Errorf("неожиданный формат кандидата на обновление APT")
		}
		count++
		if len(packages) < sampleLimit {
			packages = append(packages, vmPackage{name + ":" + fields[2], fields[1]})
		}
	}
	return count, packages, nil
}
