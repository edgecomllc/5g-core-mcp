package main

// Бэкап = папка lab (docker-compose.yml с сетями, конфиги NF) + база абонентов open5gs + паспорт (ID ядра, число абонентов).

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const compose = "docker-compose.yml"

var (
	home, _   = os.UserHomeDir()
	coreDir   = filepath.Join(home, "niit-2571", "lab")
	backupDir = filepath.Join(home, "core-backups")
	nameRe    = regexp.MustCompile(`^core-backup-\d{8}-\d{6}\.tar\.gz$`)
)

const dumpJS = `EJSON.stringify(Object.fromEntries(db.getCollectionNames().map(c => [c, db[c].find().toArray()])))`
const loadJS = `const d = EJSON.parse(%s); for (const c in d) { db[c].drop(); if (d[c].length) db[c].insertMany(d[c]); }`

// Manifest — паспорт бэкапа
type Manifest struct {
	CoreID      string `json:"core_id"`
	Created     string `json:"created"`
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
	return run(ctx, "", "docker", "exec", "mongodb", "mongosh", "open5gs", "--quiet", "--eval", js)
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

// coreID читает ID ядра из lab/.core-id, create=true — создать, если его нет.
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
	m := Manifest{CoreID: id, Created: time.Now().Format(time.RFC3339)}
	if m.Subscribers, err = countSubscribers(ctx); err != nil {
		return nil, res, fmt.Errorf("MongoDB не отвечает: %v", err)
	}

	tmp, _ := os.MkdirTemp("", "core-backup")
	defer os.RemoveAll(tmp)

	// 1. конфиги, сценарии запуска, сетевые настройки
	if _, err := run(ctx, "", "tar", "-C", coreDir, "-czf", filepath.Join(tmp, "config.tar.gz"), "."); err != nil {
		return nil, res, err
	}
	// 2. база абонентов
	f, _ := os.Create(filepath.Join(tmp, "db.json"))
	dump := exec.CommandContext(ctx, "docker", "exec", "mongodb", "mongosh", "open5gs", "--quiet", "--eval", dumpJS)
	dump.Stdout = f
	err = dump.Run()
	f.Close()
	if err != nil {
		return nil, res, fmt.Errorf("выгрузка базы: %v", err)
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
	res.Summary = fmt.Sprintf("Бэкап создан: %s, абонентов %d", res.File, m.Subscribers)
	return nil, res, nil
}

type RestoreIn struct {
	File string `json:"file" jsonschema:"имя файла бэкапа из ответа core_backup или latest"`
}

type RestoreOut struct {
	Summary     string      `json:"summary"`
	OK          bool        `json:"ok"`
	File        string      `json:"file"`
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
	// 2. это бэкап ядра и от этого ли ядра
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
	// 4. конфиги, сценарии запуска и сети
	os.MkdirAll(coreDir, 0755)
	if _, err := run(ctx, "", "tar", "-xzf", filepath.Join(tmp, "config.tar.gz"), "-C", coreDir); err != nil {
		return nil, res, err
	}

	// 5. база абонентов: сначала только mongodb, ждём готовности, заливаем дамп
	if _, err := run(ctx, coreDir, "docker", "compose", "-f", compose, "up", "-d", "mongodb"); err != nil {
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
	data, err := os.ReadFile(filepath.Join(tmp, "db.json"))
	if err != nil {
		return nil, res, err
	}
	q, _ := json.Marshal(strings.TrimSpace(string(data)))
	load := exec.CommandContext(ctx, "docker", "exec", "-i", "mongodb", "mongosh", "open5gs", "--quiet")
	load.Stdin = strings.NewReader(fmt.Sprintf(loadJS, q))
	if out, err := load.CombinedOutput(); err != nil {
		return nil, res, fmt.Errorf("загрузка базы: %s", out)
	}

	// 6. всё ядро
	if _, err := run(ctx, coreDir, "docker", "compose", "-f", compose, "up", "-d"); err != nil {
		return nil, res, err
	}

	// 7. проверка: все контейнеры подняты и абонентов столько же, сколько в бэкапе
	up := 0
	for i := 0; i < 12; i++ {
		time.Sleep(5 * time.Second)
		if res.Components, err = checkDocker(ctx); err != nil {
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
	res.Summary = fmt.Sprintf("Restore из %s: контейнеры %d/%d up, абонентов %d (в бэкапе %d)",
		res.File, up, len(res.Components), res.Subscribers, m.Subscribers)
	return nil, res, nil
}

func registerBackupTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "core_backup",
		Description: "Делает бэкап ядра Open5GS: конфиги и сценарии запуска (docker-compose.yml с сетями, конфиги NF) " +
			"и базу абонентов. Ядро не останавливает. Возвращает имя файла.",
	}, CoreBackup)
	mcp.AddTool(s, &mcp.Tool{
		Name: "core_restore",
		Description: "Восстанавливает ядро Open5GS из бэкапа на этом сервере: проверяет файл, заменяет конфиги, " +
			"заливает базу абонентов, запускает ядро и проверяет его. " +
			"Останавливает и заменяет текущее ядро — перед вызовом обязательно спроси подтверждение пользователя.",
	}, CoreRestore)
}
