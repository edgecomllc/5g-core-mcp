package main

// logs.go — инструмент nf_logs: логи сигнальных NF Open5GS (docker logs) за период
// с фильтром по абоненту (IMSI или его SUCI) и уровню.
// Без PROBE_SOCKET сервер читает docker logs сам; с PROBE_SOCKET (сервер в контейнере)
// просит агента хоста: POST /v1/logs
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Сигнальные NF, логи которых можно читать. Имя = имя сервиса в lab/docker-compose.yml.
var logNFs = map[string]bool{
	"amf": true, "smf": true, "ausf": true, "udm": true, "udr": true,
	"pcf": true, "nssf": true, "bsf": true, "nrf": true, "scp": true,
}

var defaultLogNFs = []string{"amf", "smf", "ausf"}

const (
	logsDefaultMinutes = 60
	logsMaxMinutes     = 7 * 24 * 60 // неделя
	logsDefaultLimit   = 50
	logsMaxLimit       = 100     // ответ агента хоста ограничен 64 КБ (callProbe)
	logsMaxMessage     = 300     // символов в одном сообщении
	logsMaxTail        = 20000   // строк docker logs на одну NF (самые свежие)
	logsMaxRead        = 8 << 20 // байт docker logs на одну NF
)

var (
	logIMSIPattern = regexp.MustCompile(`^[0-9]{15}$`)
	// 11/28 03:56:36.255: [amf] INFO: сообщение
	open5gsLine = regexp.MustCompile(`^\d{2}/\d{2} \d{2}:\d{2}:\d{2}\.\d{3}: \[([^\]]+)\] ([A-Z]+): (.*)$`)
	sourceRef   = regexp.MustCompile(`\s+\((?:\.\./)?[\w./-]+\.c:\d+\)$`)
	longHex     = regexp.MustCompile(`\b[0-9A-Fa-f]{32,}\b`)
	ansiEscape  = regexp.MustCompile(`\x1b\[[0-9;]*m`)
)

var levelRank = map[string]int{"TRACE": 0, "DEBUG": 0, "INFO": 1, "WARNING": 2, "ERROR": 3, "FATAL": 4}
var levelParam = map[string]int{"info": 1, "warning": 2, "error": 3}

type LogsIn struct {
	NFs     []string `json:"nfs,omitempty" jsonschema:"signalling NFs: amf, smf, ausf, udm, udr, pcf, nssf, bsf, nrf, scp; default amf, smf, ausf"`
	IMSI    string   `json:"imsi,omitempty" jsonschema:"15-digit IMSI: keep only lines about this subscriber (imsi-... or its null-scheme SUCI)"`
	Minutes int      `json:"minutes,omitempty" jsonschema:"how many minutes back to read, 1..10080, default 60; ignored when from or to is set"`
	From    string   `json:"from,omitempty" jsonschema:"start of the period, RFC 3339, e.g. 2026-11-28T14:50:00Z; default one hour before to; at most 7 days ago"`
	To      string   `json:"to,omitempty" jsonschema:"end of the period, RFC 3339; default now"`
	Level   string   `json:"level,omitempty" jsonschema:"minimum level: info (default), warning or error"`
	Limit   int      `json:"limit,omitempty" jsonschema:"max lines to return, 1..100, default 50; the most recent are kept"`

	from, to time.Time // разобранные From и To; нулевые, если период задан через minutes
}

type LogLine struct {
	Time      string `json:"time"`
	NF        string `json:"nf"`
	Component string `json:"component,omitempty"`
	Level     string `json:"level,omitempty"`
	Message   string `json:"message"`
}

type LogsOut struct {
	Summary   string    `json:"summary"`
	Lines     []LogLine `json:"lines"`
	Matched   int       `json:"matched"`
	Truncated bool      `json:"truncated"`
	Errors    []string  `json:"errors,omitempty"`
}

// parsePeriod разбирает границы периода. docker logs хранит не больше недели,
// поэтому начало не может быть раньше, чем logsMaxMinutes назад.
func parsePeriod(fromS, toS string) (from, to time.Time, err error) {
	now := time.Now()
	to = now
	if toS != "" {
		if to, err = time.Parse(time.RFC3339, toS); err != nil {
			return from, to, errors.New("to: нужно время в формате RFC 3339, например 2026-11-28T15:30:00Z")
		}
	}
	from = to.Add(-logsDefaultMinutes * time.Minute)
	if fromS != "" {
		if from, err = time.Parse(time.RFC3339, fromS); err != nil {
			return from, to, errors.New("from: нужно время в формате RFC 3339, например 2026-11-28T14:50:00Z")
		}
	}
	if !from.Before(to) {
		return from, to, errors.New("from должно быть раньше to")
	}
	if oldest := now.Add(-logsMaxMinutes * time.Minute); from.Before(oldest){
		from = oldest
	}
	if !from.Before(to) {
		return from, to, errors.New("Период целиком старше 7 суток: логов за него нет")
	}
	return from, to, nil
}

// minutesSince — сколько минут назад начинается период: столько читает docker logs --since.
func minutesSince(t time.Time) int {
	return int(time.Since(t)/time.Minute) + 1
}

// validateLogs проверяет запрос и подставляет значения по умолчанию.
// Вызывается и в MCP-сервере, и в агенте хоста: агент не доверяет тому, что прислал контейнер.
func validateLogs(in *LogsIn) error {
	if len(in.NFs) == 0 {
		in.NFs = append([]string(nil), defaultLogNFs...)
	}
	seen := map[string]bool{}
	var nfs []string
	for _, nf := range in.NFs {
		if !logNFs[nf] {
			return fmt.Errorf("недопустимая NF %q: допустимо amf, smf, ausf, udm, udr, pcf, nssf, bsf, nrf, scp", nf)
		}
		if !seen[nf] {
			seen[nf] = true
			nfs = append(nfs, nf)
		}
	}
	in.NFs = nfs
	if in.IMSI != "" && !logIMSIPattern.MatchString(in.IMSI) {
		return errors.New("IMSI должен состоять из 15 цифр")
	}
	if in.From != "" || in.To != "" {
		from, to, err := parsePeriod(in.From, in.To)
		if err != nil {
			return err
		}
		in.from, in.to, in.Minutes = from, to, minutesSince(from)
	} else if in.Minutes == 0 {
		in.Minutes = logsDefaultMinutes
	} else if in.Minutes < 1 || in.Minutes > logsMaxMinutes {
		return fmt.Errorf("minutes должно быть от 1 до %d", logsMaxMinutes)
	}
	if in.Level == "" {
		in.Level = "info"
	}
	in.Level = strings.ToLower(in.Level)
	if levelParam[in.Level] == 0 {
		return errors.New("level: допустимо info, warning или error")
	}
	if in.Limit == 0 {
		in.Limit = logsDefaultLimit
	} else if in.Limit < 1 || in.Limit > logsMaxLimit {
		return fmt.Errorf("limit должно быть от 1 до %d", logsMaxLimit)
	}
	return nil
}

// subscriberMatcher находит строки про абонента: imsi-<IMSI> и SUCI с нулевой схемой защиты
// (suci-0-<MCC>-<MNC>-…-<MSIN>), под которым AMF пишет попытки до аутентификации.
// MNC бывает из 2 и 3 цифр, поэтому проверяются оба варианта.
func subscriberMatcher(imsi string) *regexp.Regexp {
	mcc, mnc2, mnc3 := imsi[:3], imsi[3:5], imsi[3:6]
	return regexp.MustCompile(`imsi-` + imsi + `(?:\D|$)|suci-0-` + mcc + `-(?:` +
		mnc2 + `-(?:[0-9A-Fa-f]+-)*` + imsi[5:] + `|` +
		mnc3 + `-(?:[0-9A-Fa-f]+-)*` + imsi[6:] + `)(?:\D|$)`)
}

type parsedLine struct {
	at time.Time
	LogLine
}

// parseLine разбирает строку docker logs --timestamps. Строки не в формате Open5GS
// («Open5GS daemon v2.8.0», сообщения драйвера MongoDB) отдаются как есть, без уровня.
func parseLine(nf, raw string) (parsedLine, bool) {
	ts, rest, ok := strings.Cut(strings.TrimRight(raw, "\r"), " ")
	if !ok {
		return parsedLine{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return parsedLine{}, false
	}
	rest = strings.TrimSpace(ansiEscape.ReplaceAllString(rest, ""))
	if rest == "" {
		return parsedLine{}, false
	}
	line := parsedLine{at: at, LogLine: LogLine{Time: at.UTC().Format("2006-01-02T15:04:05.000Z"), NF: nf, Message: rest}}
	if m := open5gsLine.FindStringSubmatch(rest); m != nil {
		line.Component, line.Level, line.Message = m[1], m[2], m[3]
	}
	line.Message = longHex.ReplaceAllString(sourceRef.ReplaceAllString(line.Message, ""), "***")
	if utf8.RuneCountInString(line.Message) > logsMaxMessage {
		line.Message = string([]rune(line.Message)[:logsMaxMessage]) + "…"
	}
	return line, true
}

type logFetcher func(ctx context.Context, nf string, minutes int) ([]byte, error)

// collectLogs читает логи каждой NF, фильтрует, сливает по времени и оставляет последние limit строк.
func collectLogs(ctx context.Context, in LogsIn, fetch logFetcher) LogsOut {
	var match *regexp.Regexp
	if in.IMSI != "" {
		match = subscriberMatcher(in.IMSI)
	}
	minLevel := levelParam[in.Level]
	var out LogsOut
	var all []parsedLine
	warnings, errs := 0, 0
	for _, nf := range in.NFs {
		sctx, end := step(ctx, "docker logs "+nf)
		raw, err := fetch(sctx, nf, in.Minutes)
		end(err)
		if err != nil {
			out.Errors = append(out.Errors, nf+": "+err.Error())
			continue
		}
		for _, text := range strings.Split(string(raw), "\n") {
			line, ok := parseLine(nf, text)
			if !ok || (match != nil && !match.MatchString(line.Message)) {
				continue
			}
			if !in.from.IsZero() && (line.at.Before(in.from) || line.at.After(in.to)) {
				continue
			}
			rank, known := levelRank[line.Level]
			if minLevel > 1 && (!known || rank < minLevel) {
				continue
			}
			if rank == 2 {
				warnings++
			} else if rank >= 3 {
				errs++
			}
			all = append(all, line)
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].at.Before(all[j].at) })
	out.Matched = len(all)
	if len(all) > in.Limit {
		all = all[len(all)-in.Limit:]
		out.Truncated = true
	}
	out.Lines = make([]LogLine, 0, len(all))
	for _, line := range all {
		out.Lines = append(out.Lines, line.LogLine)
	}
	who := ""
	if in.IMSI != "" {
		who = " · imsi " + in.IMSI
	}
	period := fmt.Sprintf("%d мин", in.Minutes)
	if !in.from.IsZero() {
		period = in.from.UTC().Format("2006-01-02 15:04") + "–" + in.to.UTC().Format("2006-01-02 15:04") + " UTC"
	}
	out.Summary = fmt.Sprintf("%s · %s%s: %d строк (WARNING: %d, ERROR: %d)",
		strings.Join(in.NFs, ", "), period, who, out.Matched, warnings, errs)
	if out.Truncated {
		out.Summary += fmt.Sprintf(", показаны последние %d", len(out.Lines))
	}
	if len(out.Errors) > 0 {
		out.Summary += fmt.Sprintf("; не прочитано: %d NF", len(out.Errors))
	}
	return out
}

// cappedWriter накапливает не больше max байт, остальное молча отбрасывает.
type cappedWriter struct {
	buf bytes.Buffer
	max int
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		w.buf.Write(p)
	}
	return len(p), nil
}

// runDockerLogs — docker logs за последние minutes минут, не больше logsMaxTail самых свежих строк.
func runDockerLogs(ctx context.Context, docker, target string, minutes int) ([]byte, error) {
	w := &cappedWriter{max: logsMaxRead}
	cmd := exec.CommandContext(ctx, docker, "logs", "--timestamps",
		"--since", strconv.Itoa(minutes)+"m", "--tail", strconv.Itoa(logsMaxTail), target)
	cmd.Stdout, cmd.Stderr = w, w // NF пишут и в stdout, и в stderr
	if err := cmd.Run(); err != nil {
		lines := strings.Split(strings.TrimSpace(w.buf.String()), "\n")
		return nil, fmt.Errorf("docker logs: %s", lines[len(lines)-1])
	}
	return w.buf.Bytes(), nil
}

// localFetch — сервер на хосте: контейнер называется так же, как NF (как в status.go).
func localFetch(ctx context.Context, nf string, minutes int) ([]byte, error) {
	return runDockerLogs(ctx, "docker", nf, minutes)
}

// fetchLogs — агент хоста: контейнер ищется по меткам Compose-проекта, как mongodbID в subscribers.go.
func (c probeConfig) fetchLogs(ctx context.Context, nf string, minutes int) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "/usr/bin/docker", "ps", "-a",
		"--filter", "label=com.docker.compose.project="+c.project,
		"--filter", "label=com.docker.compose.service="+nf,
		"--format", "{{.ID}}").Output()
	if err != nil {
		return nil, fmt.Errorf("поиск контейнера: %w", err)
	}
	ids := strings.Fields(string(out))
	if len(ids) != 1 {
		return nil, errors.New("ожидался один контейнер")
	}
	return runDockerLogs(ctx, "/usr/bin/docker", ids[0], minutes)
}

// logsHTTP — обработчик POST /v1/logs в агенте хоста.
func (c probeConfig) logsHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.Error(w, "request parameters are not accepted", http.StatusBadRequest)
		return
	}
	var in LogsIn
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		http.Error(w, "invalid logs request", http.StatusBadRequest)
		return
	}
	if err := validateLogs(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out := collectLogs(extractTrace(r.Context(), r.Header), in, c.fetchLogs)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// nfLogs — обработчик инструмента: сам или через агента хоста.
func nfLogs(ctx context.Context, socket string, in LogsIn) (LogsOut, error) {
	if err := validateLogs(&in); err != nil {
		return LogsOut{}, err
	}
	var out LogsOut
	if socket == "" {
		out = collectLogs(ctx, in, localFetch)
	} else {
		body, err := json.Marshal(in)
		if err != nil {
			return LogsOut{}, err
		}
		pctx, end := step(ctx, "host probe")
		status, payload, err := callProbe(pctx, socket, http.MethodPost, "/v1/logs", body, 14*time.Second)
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("агент хоста вернул HTTP %d: %s", status, strings.TrimSpace(string(payload)))
		}
		if err == nil && json.Unmarshal(payload, &out) != nil {
			err = errors.New("агент хоста вернул некорректный ответ")
		}
		end(err)
		if err != nil {
			return LogsOut{}, err
		}
	}
	// в трассу — только числа, без IMSI
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.Int("logs.nfs", len(in.NFs)),
		attribute.Int("logs.minutes", in.Minutes),
		attribute.Int("logs.matched", out.Matched),
		attribute.Int("logs.returned", len(out.Lines)),
		attribute.Bool("logs.subscriber_filter", in.IMSI != ""),
	)
	return out, nil
}

func registerLogTools(server *mcp.Server, socket string) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "nf_logs",
		Description: "Reads logs of Open5GS signalling NFs (AMF, SMF, AUSF, UDM, UDR, PCF, NSSF, BSF, NRF, SCP) " +
			"for the last N minutes or for a period from..to, merged in time order. Use imsi to see one subscriber: registration and its result " +
			"(AMF), authentication (AUSF), PDU session and the assigned IP (SMF). Use level=warning or error to find problems. " +
			"Returns at most limit lines, the most recent ones; matched is the total that fitted the filters. Read only.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in LogsIn) (*mcp.CallToolResult, LogsOut, error) {
		out, err := nfLogs(ctx, socket, in)
		return nil, out, err
	})
}
