package main

// Бэкап = папка ядра (compose-файлы, конфиги NF, .env с IP, подсетями и PLMN) + база абонентов open5gs + паспорт (ID ядра, IP, число абонентов).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const compose = "sa-deploy.yaml"

var (
	home, _   = os.UserHomeDir()
	coreDir   = filepath.Join(home, "docker_open5gs")
	backupDir = filepath.Join(home, "core-backups")
	nameRe    = regexp.MustCompile(`^core-backup-\d{8}-\d{6}\.tar\.gz$`)
	hostIPRe  = regexp.MustCompile(`(?m)^DOCKER_HOST_IP=(.*)$`)
)

// Manifest — паспорт бэкапа
type Manifest struct {
	CoreID      string `json:"core_id"`
	Created     string `json:"created"`
	HostIP      string `json:"host_ip"`
	Subscribers int    `json:"subscribers"`
}

// run выполняет команду в папке dir с переданными аргументами.
func run(ctx context.Context, dir, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s %s: %s", name, args[0], strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func mongosh(ctx context.Context, js string) (string, error) {
	return run(ctx, "", "docker", "exec", "mongo", "mongosh", "open5gs", "--quiet", "--eval", js)
}

// Количество абонентов в бд
func countSubscribers(ctx context.Context) (int, error) {
	out, err := mongosh(ctx, "db.subscribers.countDocuments()")
	if err != nil {
		return 0, err
	}
	var n int
	_, err = fmt.Sscan(out, &n)
	return n, err
}

// coreID читает ID ядра из ~/docker_open5gs/.core-id, create=true — создать, если его нет.
func coreID(create bool) (string, error) {
	path := filepath.Join(coreDir, ".core-id")
	if b, err := os.ReadFile(path); err == nil || !create {
		return strings.TrimSpace(string(b)), nil
	}
	b := make([]byte, 16)
	rand.Read(b)
	id := hex.EncodeToString(b)
	return id, os.WriteFile(path, []byte(id+"\n"), 0644)
}

// hostIP — основной IP этого сервера.
func hostIP() (string, error) {
	c, err := net.Dial("udp", "1.1.1.1:80")
	if err != nil {
		return "", err
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP.String(), nil
}


type NoArgs struct{}

type BackupOut struct {
	Summary string   `json:"summary"`
	File    string   `json:"file"`
	Backup  Manifest `json:"backup"`
}

func CoreBackup(ctx context.Context, _ *mcp.CallToolRequest, _ NoArgs) (*mcp.CallToolResult, BackupOut, error) {
	var res BackupOut
	id, err := coreID(true)
	if err != nil {
		return nil, res, err
	}
	env, _ := os.ReadFile(filepath.Join(coreDir, ".env"))
	m := Manifest{CoreID: id, Created: time.Now().Format(time.RFC3339)}
	if s := hostIPRe.FindSubmatch(env); s != nil {
		m.HostIP = string(s[1])
	}
	if m.Subscribers, err = countSubscribers(ctx); err != nil {
		return nil, res, fmt.Errorf("MongoDB не отвечает: %v", err)
	}

	tmp, _ := os.MkdirTemp("", "core-backup")
	defer os.RemoveAll(tmp)

	// 1. конфиги, сценарии запуска, сетевые настройки
	if _, err := run(ctx, "", "tar", "-C", coreDir, "--exclude=./.git", "--exclude=./log",
		"-czf", filepath.Join(tmp, "config.tar.gz"), "."); err != nil {
		return nil, res, err
	}
	// 2. база абонентов
	f, _ := os.Create(filepath.Join(tmp, "db.archive.gz"))
	dump := exec.CommandContext(ctx, "docker", "exec", "mongo", "mongodump", "--db", "open5gs", "--archive", "--gzip")
	dump.Stdout = f
	err = dump.Run()
	f.Close()
	if err != nil {
		return nil, res, fmt.Errorf("mongodump: %v", err)
	}
	// 3. паспорт
	b, _ := json.MarshalIndent(m, "", "  ")
	os.WriteFile(filepath.Join(tmp, "manifest.json"), b, 0644)

	// 4. всё в один файл
	os.MkdirAll(backupDir, 0755)
	res.File = "core-backup-" + time.Now().Format("20060102-150405") + ".tar.gz"
	if _, err := run(ctx, "", "tar", "-C", tmp, "-czf", filepath.Join(backupDir, res.File), "."); err != nil {
		return nil, res, err
	}
	res.Backup = m
	res.Summary = fmt.Sprintf("Бэкап создан: %s, IP %s, абонентов %d", res.File, m.HostIP, m.Subscribers)
	return nil, res, nil
}

type RestoreIn struct {
	File string `json:"file" jsonschema:"имя файла бэкапа из ответа core_backup или latest"`
}

type RestoreOut struct {
	Summary     string      `json:"summary"`
	OK          bool        `json:"ok"`
	File        string      `json:"file"`
	HostIP      string      `json:"host_ip"`
	Subscribers int         `json:"subscribers"`
	Components  []Component `json:"components"`
}

func CoreRestore(ctx context.Context, _ *mcp.CallToolRequest, in RestoreIn) (*mcp.CallToolResult, RestoreOut, error) {
	res := RestoreOut{File: in.File}
	if res.File == "" || res.File == "latest" {
		files, _ := filepath.Glob(filepath.Join(backupDir, "core-backup-*.tar.gz"))
		if len(files) == 0 {
			return nil, res, fmt.Errorf("в %s нет бэкапов", backupDir)
		}
		res.File = filepath.Base(files[len(files)-1])
	}
	if !nameRe.MatchString(res.File) {
		return nil, res, fmt.Errorf("недопустимое имя %q: нужно имя файла core-backup-*.tar.gz", res.File)
	}

	tmp, _ := os.MkdirTemp("", "core-restore")
	defer os.RemoveAll(tmp)

	// 1. целостность: gzip хранит контрольную сумму — повреждённый или обрезанный файл не распакуется
	if _, err := run(ctx, "", "tar", "-xzf", filepath.Join(backupDir, res.File), "-C", tmp); err != nil {
		return nil, res, fmt.Errorf("отказ: файл повреждён (%v)", err)
	}
	// 2. это бэкап ядра и от этого ли ядра (гр.сл.)
	var m Manifest
	b, err := os.ReadFile(filepath.Join(tmp, "manifest.json"))
	if err != nil || json.Unmarshal(b, &m) != nil || m.CoreID == "" {
		return nil, res, fmt.Errorf("отказ: %s не бэкап ядра", res.File)
	}
	if cur, _ := coreID(false); cur != "" && cur != m.CoreID {
		return nil, res, fmt.Errorf("отказ: бэкап от другого ядра (здесь %s, в бэкапе %s)", cur, m.CoreID)
	}

	// 3. остановить текущее ядро, его папку отложить
	if _, err := os.Stat(coreDir); err == nil {
		run(ctx, coreDir, "docker", "compose", "-f", compose, "down")
		if err := os.Rename(coreDir, coreDir+".old-"+time.Now().Format("20060102-150405")); err != nil {
			return nil, res, err
		}
	}
	// 4. конфиги и сценарии запуска; в .env — IP этого сервера
	os.MkdirAll(coreDir, 0755)
	if _, err := run(ctx, "", "tar", "-xzf", filepath.Join(tmp, "config.tar.gz"), "-C", coreDir); err != nil {
		return nil, res, err
	}
	if res.HostIP, err = hostIP(); err != nil {
		return nil, res, err
	}
	envPath := filepath.Join(coreDir, ".env")
	env, _ := os.ReadFile(envPath)
	os.WriteFile(envPath, hostIPRe.ReplaceAll(env, []byte("DOCKER_HOST_IP="+res.HostIP)), 0644)

	// 5. база абонентов: сначала только mongo, ждём готовности, заливаем дамп
	if _, err := run(ctx, coreDir, "docker", "compose", "-f", compose, "up", "-d", "mongo"); err != nil {
		return nil, res, err
	}
	for i := 0; ; i++ {
		if out, _ := mongosh(ctx, "db.runCommand({ping:1}).ok"); out == "1" {
			break
		}
		if i == 30 {
			return nil, res, fmt.Errorf("MongoDB не поднялась за 60 секунд")
		}
		time.Sleep(2 * time.Second)
	}
	f, _ := os.Open(filepath.Join(tmp, "db.archive.gz"))
	restore := exec.CommandContext(ctx, "docker", "exec", "-i", "mongo", "mongorestore", "--drop", "--archive", "--gzip")
	restore.Stdin = f
	out, err := restore.CombinedOutput()
	f.Close()
	if err != nil {
		return nil, res, fmt.Errorf("mongorestore: %s", out)
	}

	// 6. всё ядро
	if _, err := run(ctx, coreDir, "docker", "compose", "-f", compose, "up", "-d"); err != nil {
		return nil, res, err
	}

	// 7. проверка: все контейнеры подняты и абонентов столько же, сколько в бэкапе
	up := 0
	for i := 0; i < 12; i++ {
		time.Sleep(5 * time.Second)
		if res.Components, err = checkDocker(); err != nil {
			return nil, res, err
		}
		up = 0
		for _, c := range res.Components {
			if c.State == "up" {
				up++
			}
		}
		if up == len(res.Components) {
			break
		}
	}
	res.Subscribers, _ = countSubscribers(ctx)
	res.OK = up == len(res.Components) && res.Subscribers == m.Subscribers
	res.Summary = fmt.Sprintf("Restore из %s: контейнеры %d/%d up, абонентов %d (в бэкапе %d), IP %s",
		res.File, up, len(res.Components), res.Subscribers, m.Subscribers, res.HostIP)
	return nil, res, nil
}

func registerBackupTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "core_backup",
		Description: "Делает бэкап ядра Open5GS: конфиги и сценарии запуска (yaml), сетевые настройки (.env: IP, подсети, PLMN) " +
			"и базу абонентов. Ядро не останавливает. Возвращает имя файла.",
	}, CoreBackup)
	mcp.AddTool(s, &mcp.Tool{
		Name: "core_restore",
		Description: "Восстанавливает ядро Open5GS из бэкапа на этом сервере: проверяет файл, заменяет конфиги, " +
			"прописывает IP сервера, заливает базу абонентов, запускает ядро и проверяет его. " +
			"Останавливает и заменяет текущее ядро — перед вызовом обязательно спроси подтверждение пользователя.",
	}, CoreRestore)
}
