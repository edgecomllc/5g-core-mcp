package main

// tokens.go — токены доступа к MCP: выпуск, список и отзыв через CLI, проверка в HTTP-режиме.
// В файле хранятся только SHA-256 хеши токенов: по файлу нельзя восстановить сам токен.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var tokensFile = filepath.Join(home, ".open5gs-mcp", "tokens.json")

// Token — запись о выпущенном токене. Самого токена здесь нет, только его хеш.
type Token struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Hash    string `json:"hash"`
	Created string `json:"created"`
	Expires string `json:"expires,omitempty"` // пусто — бессрочный
	Revoked string `json:"revoked,omitempty"` // пусто — не отозван
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func loadTokens() ([]Token, error) {
	b, err := os.ReadFile(tokensFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // токенов ещё не выпускали
	}
	if err != nil {
		return nil, err
	}
	var ts []Token
	return ts, json.Unmarshal(b, &ts)
}

func saveTokens(ts []Token) error {
	if err := os.MkdirAll(filepath.Dir(tokensFile), 0700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(ts, "", "  ")
	tmp := tokensFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, tokensFile)
}

// status — состояние токена на момент now: active, expired или revoked.
func (t Token) status(now time.Time) string {
	if t.Revoked != "" {
		return "revoked"
	}
	if exp, err := time.Parse(time.RFC3339, t.Expires); err == nil && now.After(exp) {
		return "expired"
	}
	return "active"
}

// checkToken проверяет токен из заголовка Authorization. Возвращает имя владельца или причину отказа
func checkToken(presented, fallback string) (string, error) {
	if fallback != "" && subtle.ConstantTimeCompare([]byte(presented), []byte(fallback)) == 1 {
		return "MCP_TOKEN", nil // запасной токен (из MCP_TOKEN при запуске)
	}
	ts, err := loadTokens() // файл читается на каждый запрос — отзыв действует сразу, без перезапуска
	if err != nil {
		return "", fmt.Errorf("файл токенов: %v", err)
	}
	h := hashToken(presented)
	for _, t := range ts {
		if subtle.ConstantTimeCompare([]byte(h), []byte(t.Hash)) == 1 {
			if s := t.status(time.Now()); s != "active" {
				return "", fmt.Errorf("токен %s (%s): %s", t.ID, t.Name, s)
			}
			return t.Name, nil
		}
	}
	return "", errors.New("неизвестный токен")
}

// parseTTL понимает 30d (дни) и форматы time.ParseDuration: 12h, 90m.
func parseTTL(s string) (time.Duration, error) {
	if d, ok := strings.CutSuffix(s, "d"); ok {
		n, err := strconv.Atoi(d)
		return time.Duration(n) * 24 * time.Hour, err
	}
	return time.ParseDuration(s)
}

// tokenCmd — подкоманды: token create <имя> [срок], token list, token revoke <имя|id>.
func tokenCmd(args []string) error {
	ts, err := loadTokens()
	if err != nil {
		return err
	}
	now := time.Now()
	switch {
	case len(args) >= 2 && len(args) <= 3 && args[0] == "create":
		name := args[1]
		for _, t := range ts {
			if t.Name == name && t.status(now) == "active" {
				return fmt.Errorf("у %q уже есть действующий токен %s — сначала отзовите его", name, t.ID)
			}
		}
		b := make([]byte, 32)
		rand.Read(b)
		secret := "mcp_" + hex.EncodeToString(b)
		t := Token{Name: name, Hash: hashToken(secret), Created: now.Format(time.RFC3339)}
		t.ID = t.Hash[:8]
		if len(args) == 3 {
			ttl, err := parseTTL(args[2])
			if err != nil || ttl <= 0 {
				return fmt.Errorf("неверный срок %q: нужно, например, 30d или 12h", args[2])
			}
			t.Expires = now.Add(ttl).Format(time.RFC3339)
		}
		if err := saveTokens(append(ts, t)); err != nil {
			return err
		}
		fmt.Printf("Токен для %s (id %s). Показывается один раз — сохраните его:\n%s\n", name, t.ID, secret)

	case len(args) == 1 && args[0] == "list":
		fmt.Printf("%-8s  %-16s  %-25s  %-25s  %s\n", "ID", "NAME", "CREATED", "EXPIRES", "STATUS")
		for _, t := range ts {
			exp := t.Expires
			if exp == "" {
				exp = "-"
			}
			fmt.Printf("%-8s  %-16s  %-25s  %-25s  %s\n", t.ID, t.Name, t.Created, exp, t.status(now))
		}

	case len(args) == 2 && args[0] == "revoke":
		n := 0
		for i := range ts {
			if (ts[i].ID == args[1] || ts[i].Name == args[1]) && ts[i].Revoked == "" {
				ts[i].Revoked = now.Format(time.RFC3339)
				n++
			}
		}
		if n == 0 {
			return fmt.Errorf("неотозванный токен %q не найден", args[1])
		}
		if err := saveTokens(ts); err != nil {
			return err
		}
		fmt.Printf("Отозвано токенов: %d\n", n)

	default:
		return errors.New("использование: open5gs-mcp token create <имя> [срок, например 30d или 12h] | token list | token revoke <имя|id>")
	}
	return nil
}
