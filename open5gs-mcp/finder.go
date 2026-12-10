package main

// Приводит IMSI, MSISDN или IP абонента к IMSI и возвращает хронологию по логам NF (код nf_logs).
//   MSISDN → IMSI: MongoDB (subscribers.msisdn);
//   IP     → IMSI: лог SMF «UE SUPI[imsi-…] DNN[…] IPv4[…]».
// Как и nf_logs: без PROBE_SOCKET работает сам, с PROBE_SOCKET — через агента хоста (POST /v1/find).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

var (
	msisdnPattern = regexp.MustCompile(`^[0-9]{5,15}$`)
	// [smf] INFO: UE SUPI[imsi-999700000000001] DNN[internet] IPv4[10.45.0.2] IPv6[]
	smfSession = regexp.MustCompile(`UE SUPI\[imsi-([0-9]{15})\] DNN\[[^\]]*\] IPv4\[([0-9.]*)\]`)
)

// Только чтение. Значение передаётся в переменной окружения (base64), текст скрипта постоянный.
const msisdnJS = `
const msisdn = Buffer.from(process.env.MSISDN, "base64").toString("utf8");
const imsis = db.subscribers.find({ msisdn: msisdn }, { _id: 0, imsi: 1 }).limit(5).toArray().map((d) => d.imsi);
print(JSON.stringify({ imsis: imsis }));
`

type FindIn struct {
	Kind  string `json:"kind" jsonschema:"what id is: imsi, msisdn (phone number) or ip (UE IPv4 address)"`
	ID    string `json:"id" jsonschema:"the identifier, e.g. 999700000000101, 99970000101 or 10.45.0.2"`
	From  string `json:"from,omitempty" jsonschema:"start of the period, RFC 3339, e.g. 2026-11-28T14:50:00Z; default one hour before to; at most 7 days ago"`
	To    string `json:"to,omitempty" jsonschema:"end of the period, RFC 3339; default now"`
	Limit int    `json:"limit,omitempty" jsonschema:"max log lines in the timeline, 1..100, default 50"`
}

type FoundSubscriber struct {
	IMSI string `json:"imsi"`
	Via  string `json:"via"`
}

type FindOut struct {
	Summary     string            `json:"summary"`
	Subscribers []FoundSubscriber `json:"subscribers"`
	Timeline    *LogsOut          `json:"timeline,omitempty"`
	Errors      []string          `json:"errors,omitempty"`
}

// logsIn — запрос к коду nf_logs за тот же период.
func (in FindIn) logsIn(imsi string) LogsIn {
	return LogsIn{IMSI: imsi, From: in.From, To: in.To, Limit: in.Limit}
}

// validateFind проверяет запрос. Как validateLogs, вызывается и в сервере, и в агенте хоста.
func validateFind(in *FindIn) error {
	in.Kind = strings.ToLower(strings.TrimSpace(in.Kind))
	in.ID = strings.TrimSpace(in.ID)
	switch in.Kind {
	case "imsi":
		if !logIMSIPattern.MatchString(in.ID) {
			return errors.New("IMSI должен состоять из 15 цифр")
		}
	case "msisdn":
		in.ID = strings.TrimPrefix(in.ID, "+")
		if !msisdnPattern.MatchString(in.ID) {
			return errors.New("MSISDN: от 5 до 15 цифр, можно с + в начале")
		}
	case "ip":
		ip, err := netip.ParseAddr(in.ID)
		if err != nil || !ip.Is4() {
			return errors.New("ip: нужен IPv4-адрес UE, например 10.45.0.2")
		}
		in.ID = ip.String()
	default:
		return errors.New("kind: допустимо imsi, msisdn или ip")
	}
	if in.To == "" {
		in.To = time.Now().UTC().Format(time.RFC3339)
	}
	logs := in.logsIn("")
	return validateLogs(&logs)
}

// finder — откуда брать данные: сам сервер на хосте или агент хоста.
type finder struct {
	logs   logFetcher
	msisdn func(ctx context.Context, msisdn string) ([]string, error)
}

func findSubscriber(ctx context.Context, in FindIn, f finder) FindOut {
	out := FindOut{Subscribers: []FoundSubscriber{}}
	period := in.logsIn("")
	validateLogs(&period)
	var err error
	switch in.Kind {
	case "imsi":
		out.Subscribers = append(out.Subscribers, FoundSubscriber{in.ID, "IMSI задан напрямую"})
	case "msisdn":
		sctx, end := step(ctx, "mongosh msisdn")
		var imsis []string
		imsis, err = f.msisdn(sctx, in.ID)
		end(err)
		for _, imsi := range imsis {
			out.Subscribers = append(out.Subscribers, FoundSubscriber{imsi, "MongoDB: у абонента MSISDN " + in.ID})
		}
	case "ip":
		out.Subscribers, err = findByIP(ctx, in.ID, period.from, period.to, f.logs)
	}
	if err != nil {
		out.Errors = append(out.Errors, err.Error())
	}
	what := in.Kind + " " + in.ID
	switch len(out.Subscribers) {
	case 0:
		out.Summary = what + ": абонент не найден"
		if in.Kind == "ip" {
			out.Summary += " (SMF не выдавал этот адрес ни в периоде, ни за 7 суток до его конца)"
		}
	case 1:
		s := out.Subscribers[0]
		logs := in.logsIn(s.IMSI)
		validateLogs(&logs)
		timeline := collectLogs(ctx, logs, f.logs)
		out.Timeline = &timeline
		out.Summary = fmt.Sprintf("%s → IMSI %s (%s). %s", what, s.IMSI, s.Via, timeline.Summary)
	default:
		out.Summary = fmt.Sprintf("%s: подходят %d абонентов; хронологию одного покажет вызов с kind=imsi",
			what, len(out.Subscribers))
	}
	return out
}

// findByIP ищет, кому SMF выдал адрес. Адреса из пула выдаются повторно, поэтому владельцы в периоде —
// последний получивший адрес до начала периода и все получившие его внутри периода.
// Читается неделя логов SMF: адрес мог быть выдан задолго до начала периода.
func findByIP(ctx context.Context, ip string, from, to time.Time, fetch logFetcher) ([]FoundSubscriber, error) {
	sctx, end := step(ctx, "docker logs smf")
	raw, err := fetch(sctx, "smf", logsMaxMinutes)
	end(err)
	if err != nil {
		return []FoundSubscriber{}, fmt.Errorf("smf: %v", err)
	}
	var before *FoundSubscriber
	var during []FoundSubscriber
	for _, text := range strings.Split(string(raw), "\n") {
		line, ok := parseLine("smf", text)
		if !ok || line.at.After(to) {
			continue
		}
		m := smfSession.FindStringSubmatch(line.Message)
		if m == nil || m[2] != ip {
			continue
		}
		at := line.at.UTC().Format("2006-01-02 15:04:05 UTC")
		if line.at.Before(from) {
			before = &FoundSubscriber{m[1], "SMF выдал " + ip + " в " + at + ", до начала периода; сессия могла закончиться раньше"}
		} else {
			during = append(during, FoundSubscriber{m[1], "SMF выдал " + ip + " в " + at})
		}
	}
	found := []FoundSubscriber{}
	seen := map[string]bool{}
	if before != nil {
		found, seen[before.IMSI] = append(found, *before), true
	}
	for _, s := range during {
		if !seen[s.IMSI] {
			found, seen[s.IMSI] = append(found, s), true
		}
	}
	return found, nil
}

// runMSISDN — поиск IMSI по MSISDN в MongoDB через mongosh в контейнере mongodb.
func runMSISDN(ctx context.Context, docker, container, msisdn string) ([]string, error) {
	out, err := exec.CommandContext(ctx, docker, "exec", "-e", envB64("MSISDN", msisdn), container,
		"mongosh", "open5gs", "--quiet", "--norc", "--eval", msisdnJS).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
			lines := strings.Split(strings.TrimSpace(string(exitErr.Stderr)), "\n")
			return nil, fmt.Errorf("mongosh: %s", lines[len(lines)-1])
		}
		return nil, fmt.Errorf("mongosh: %v", err)
	}
	var res struct {
		IMSIs []string `json:"imsis"`
	}
	if json.Unmarshal(lastJSON(out), &res) != nil {
		return nil, errors.New("mongosh: некорректный ответ")
	}
	var imsis []string
	for _, imsi := range res.IMSIs {
		if logIMSIPattern.MatchString(imsi) {
			imsis = append(imsis, imsi)
		}
	}
	return imsis, nil
}

// localMSISDN — сервер на хосте: контейнер называется mongodb (как в backup.go).
func localMSISDN(ctx context.Context, msisdn string) ([]string, error) {
	return runMSISDN(ctx, "docker", "mongodb", msisdn)
}

// lookupMSISDN — агент хоста: контейнер mongodb ищется по меткам Compose (mongodbID из subscribers.go).
func (c probeConfig) lookupMSISDN(ctx context.Context, msisdn string) ([]string, error) {
	id, err := c.mongodbID(ctx)
	if err != nil {
		return nil, err
	}
	if !containerIDPattern.MatchString(id) {
		return nil, errors.New("unexpected MongoDB container id")
	}
	return runMSISDN(ctx, "/usr/bin/docker", id, msisdn)
}

// findHTTP — обработчик POST /v1/find в агенте хоста.
func (c probeConfig) findHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		http.Error(w, "request parameters are not accepted", http.StatusBadRequest)
		return
	}
	var in FindIn
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		http.Error(w, "invalid find request", http.StatusBadRequest)
		return
	}
	if err := validateFind(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	out := findSubscriber(extractTrace(r.Context(), r.Header), in, finder{c.fetchLogs, c.lookupMSISDN})
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}

// findTool — обработчик инструмента: сам или через агента хоста.
func findTool(ctx context.Context, socket string, in FindIn) (FindOut, error) {
	if err := validateFind(&in); err != nil {
		return FindOut{}, err
	}
	var out FindOut
	if socket == "" {
		out = findSubscriber(ctx, in, finder{localFetch, localMSISDN})
	} else {
		body, err := json.Marshal(in)
		if err != nil {
			return FindOut{}, err
		}
		pctx, end := step(ctx, "host probe")
		status, payload, err := callProbe(pctx, socket, http.MethodPost, "/v1/find", body, 22*time.Second)
		if err == nil && status != http.StatusOK {
			err = fmt.Errorf("агент хоста вернул HTTP %d: %s", status, strings.TrimSpace(string(payload)))
		}
		if err == nil && json.Unmarshal(payload, &out) != nil {
			err = errors.New("агент хоста вернул некорректный ответ")
		}
		end(err)
		if err != nil {
			return FindOut{}, err
		}
	}
	// в трассу — только тип ID и числа, без самих идентификаторов
	trace.SpanFromContext(ctx).SetAttributes(
		attribute.String("find.kind", in.Kind),
		attribute.Int("find.subscribers", len(out.Subscribers)),
	)
	return out, nil
}

func registerFindTools(server *mcp.Server, socket string) {
	mcp.AddTool(server, &mcp.Tool{
		Name: "find_subscriber",
		Description: "Finds out what happened to a subscriber in a period when you know only one of its identifiers: " +
			"IMSI, MSISDN (phone number, looked up in the subscriber database) or the UE's IPv4 address " +
			"(looked up in the SMF log: an address can belong to different subscribers over time). " +
			"Returns the matching subscribers with how each was found and, if exactly one matches, " +
			"its timeline from the NF logs, as nf_logs with imsi. Read only.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in FindIn) (*mcp.CallToolResult, FindOut, error) {
		out, err := findTool(ctx, socket, in)
		return nil, out, err
	})
}
