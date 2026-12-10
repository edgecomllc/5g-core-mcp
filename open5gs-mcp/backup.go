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
	home, _ = os.UserHomeDir()
	nameRe  = regexp.MustCompile(`^core-backup-\d{8}-\d{6}\.tar\.gz$`)
)

// labDir — каталог ядра с docker-compose.yml.
// CORE_DIR задаёт его явно. Иначе берётся ~/5g или ~/niit-2571/lab, где этот файл есть.
func labDir() string {
	if dir := strings.TrimSpace(os.Getenv("CORE_DIR")); dir != "" {
		return dir
	}
	return resolveLabDir(home)
}

func resolveLabDir(home string) string {
	for _, rel := range []string{"5g", filepath.Join("niit-2571", "lab")} {
		dir := filepath.Join(home, rel)
		info, err := os.Stat(filepath.Join(dir, compose))
		if err == nil && !info.IsDir() {
			return dir
		}
	}
	return filepath.Join(home, "niit-2571", "lab")
}

// backupRoot — каталог архивов. BACKUP_DIR задаёт его явно, иначе ~/core-backups.
func backupRoot() string {
	if dir := strings.TrimSpace(os.Getenv("BACKUP_DIR")); dir != "" {
		return dir
	}
	return filepath.Join(home, "core-backups")
}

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
	path := filepath.Join(labDir(), ".core-id")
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
	if _, err := run(ctx, "", "tar", "-C", labDir(), "-czf", filepath.Join(tmp, "config.tar.gz"), "."); err != nil {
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
	os.MkdirAll(backupRoot(), 0755)
	res.File = "core-backup-" + time.Now().Format("20060102-150405") + ".tar.gz"
	if _, err := run(ctx, "", "tar", "-C", tmp, "-czf", filepath.Join(backupRoot(), res.File), "."); err != nil {
		return nil, res, err
	}
	res.Backup = m
	res.Summary = fmt.Sprintf("Бэкап создан: %s, абонентов %d", res.File, m.Subscribers)
	if err := writeLastBackup(LastBackup{
		FinishedAt:  time.Now().UTC().Format(time.RFC3339),
		File:        res.File,
		Created:     m.Created,
		CoreID:      m.CoreID,
		Subscribers: m.Subscribers,
	}); err != nil {
		res.Summary += "; не записан last-backup.json: " + err.Error()
	}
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
		files, _ := filepath.Glob(filepath.Join(backupRoot(), "core-backup-*.tar.gz"))
		if len(files) == 0 {
			return nil, res, fmt.Errorf("в %s нет бэкапов", backupRoot())
		}
		res.File = filepath.Base(files[len(files)-1])
	}
	if !nameRe.MatchString(res.File) {
		return nil, res, fmt.Errorf("недопустимое имя %q: нужно имя файла core-backup-*.tar.gz", res.File)
	}

	tmp, _ := os.MkdirTemp("", "core-restore")
	defer os.RemoveAll(tmp)

	// 1. целостность: gzip хранит контрольную сумму — повреждённый или обрезанный файл не распакуется
	if _, err := run(ctx, "", "tar", "-xzf", filepath.Join(backupRoot(), res.File), "-C", tmp); err != nil {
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
	if _, err := os.Stat(labDir()); err == nil {
		run(ctx, labDir(), "docker", "compose", "-f", compose, "down")
		if err := os.Rename(labDir(), labDir()+".old-"+time.Now().Format("20060102-150405")); err != nil {
			return nil, res, err
		}
	}
	// 4. конфиги, сценарии запуска и сети
	os.MkdirAll(labDir(), 0755)
	if _, err := run(ctx, "", "tar", "-xzf", filepath.Join(tmp, "config.tar.gz"), "-C", labDir()); err != nil {
		return nil, res, err
	}

	// 5. база абонентов: сначала только mongodb, ждём готовности, заливаем дамп
	if _, err := run(ctx, labDir(), "docker", "compose", "-f", compose, "up", "-d", "mongodb"); err != nil {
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
	if _, err := run(ctx, labDir(), "docker", "compose", "-f", compose, "up", "-d"); err != nil {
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
	if err := writeLastRestore(LastRestore{
		LoadedAt:    time.Now().UTC().Format(time.RFC3339),
		File:        res.File,
		Created:     m.Created,
		CoreID:      m.CoreID,
		Subscribers: res.Subscribers,
		OK:          res.OK,
	}); err != nil {
		res.Summary += "; не записан last-restore.json: " + err.Error()
	}
	return nil, res, nil
}

const lastRestoreFile = "last-restore.json"

// LastRestore — запись о последнем core_restore, который дошёл до проверки.
type LastRestore struct {
	LoadedAt    string `json:"loaded_at"`
	File        string `json:"file"`
	Created     string `json:"created"`
	CoreID      string `json:"core_id"`
	Subscribers int    `json:"subscribers"`
	OK          bool   `json:"ok"`
}

type LastRestoreOut struct {
	Summary  string       `json:"summary"`
	Recorded bool         `json:"recorded"`
	Restore  *LastRestore `json:"restore,omitempty"`
}

func writeLastRestore(rec LastRestore) error {
	dir := backupRoot()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	tmp, err := os.CreateTemp(dir, ".last-restore-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, filepath.Join(dir, lastRestoreFile))
}

func readLastRestore() (LastRestore, error) {
	body, err := os.ReadFile(filepath.Join(backupRoot(), lastRestoreFile))
	if err != nil {
		return LastRestore{}, err
	}
	var rec LastRestore
	if err := json.Unmarshal(body, &rec); err != nil {
		return LastRestore{}, fmt.Errorf("last-restore.json повреждён: %w", err)
	}
	return rec, nil
}

func CoreLastRestore(_ context.Context, _ *mcp.CallToolRequest, _ NoArgs) (*mcp.CallToolResult, LastRestoreOut, error) {
	rec, err := readLastRestore()
	if os.IsNotExist(err) {
		return nil, LastRestoreOut{Summary: "Восстановление ещё не записывалось", Recorded: false}, nil
	}
	if err != nil {
		return nil, LastRestoreOut{}, err
	}
	state := "проверка не пройдена"
	if rec.OK {
		state = "проверка пройдена"
	}
	return nil, LastRestoreOut{
		Summary: fmt.Sprintf("Последняя загрузка %s из %s (%s), бэкап создан %s, абонентов %d",
			rec.LoadedAt, rec.File, state, rec.Created, rec.Subscribers),
		Recorded: true,
		Restore:  &rec,
	}, nil
}

const lastBackupFile = "last-backup.json"

// LastBackup — запись о последнем core_backup, который записал архив.
type LastBackup struct {
	FinishedAt  string `json:"finished_at"`
	File        string `json:"file"`
	Created     string `json:"created"`
	CoreID      string `json:"core_id"`
	Subscribers int    `json:"subscribers"`
}

type LastBackupOut struct {
	Summary  string      `json:"summary"`
	Recorded bool        `json:"recorded"`
	Backup   *LastBackup `json:"backup,omitempty"`
}

func writeLastBackup(rec LastBackup) error {
	dir := backupRoot()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	body, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	body = append(body, '\n')
	tmp, err := os.CreateTemp(dir, ".last-backup-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, filepath.Join(dir, lastBackupFile))
}

func readLastBackup() (LastBackup, error) {
	body, err := os.ReadFile(filepath.Join(backupRoot(), lastBackupFile))
	if err != nil {
		return LastBackup{}, err
	}
	var rec LastBackup
	if err := json.Unmarshal(body, &rec); err != nil {
		return LastBackup{}, fmt.Errorf("last-backup.json повреждён: %w", err)
	}
	return rec, nil
}

func CoreLastBackup(_ context.Context, _ *mcp.CallToolRequest, _ NoArgs) (*mcp.CallToolResult, LastBackupOut, error) {
	rec, err := readLastBackup()
	if os.IsNotExist(err) {
		return nil, LastBackupOut{Summary: "Бэкап ещё не записывался", Recorded: false}, nil
	}
	if err != nil {
		return nil, LastBackupOut{}, err
	}
	return nil, LastBackupOut{
		Summary: fmt.Sprintf("Последний бэкап записан %s: %s, создан %s, абонентов %d",
			rec.FinishedAt, rec.File, rec.Created, rec.Subscribers),
		Recorded: true,
		Backup:   &rec,
	}, nil
}

func registerBackupTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name: "core_backup",
		Description: "Делает бэкап ядра Open5GS: конфиги и сценарии запуска (docker-compose.yml с сетями, конфиги NF) " +
			"и базу абонентов. Каталог ядра — CORE_DIR, иначе ~/5g или ~/niit-2571/lab, где лежит docker-compose.yml. " +
			"Архив пишется в BACKUP_DIR или ~/core-backups. Ядро не останавливает. Возвращает имя файла.",
	}, CoreBackup)
	mcp.AddTool(s, &mcp.Tool{
		Name: "core_restore",
		Description: "Восстанавливает ядро Open5GS из бэкапа на этом сервере: проверяет файл, заменяет конфиги, " +
			"заливает базу абонентов, запускает ядро и проверяет его. Каталог ядра и архивов те же, что у core_backup. " +
			"Останавливает и заменяет текущее ядро — перед вызовом обязательно спроси подтверждение пользователя.",
	}, CoreRestore)
	mcp.AddTool(s, &mcp.Tool{
		Name: "core_last_restore",
		Description: "Показывает, когда core_restore в последний раз дошёл до конца: время загрузки, имя архива, " +
			"когда этот бэкап был создан, и прошла ли проверка контейнеров и числа абонентов. Только чтение. " +
			"Если восстановления ещё не записывалось, recorded=false.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, CoreLastRestore)
	mcp.AddTool(s, &mcp.Tool{
		Name: "core_last_backup",
		Description: "Показывает, когда core_backup в последний раз записал архив: время записи, имя файла, " +
			"когда бэкап был создан и сколько в нём абонентов. Только чтение. " +
			"Если бэкап ещё не записывался, recorded=false.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, CoreLastBackup)
}
