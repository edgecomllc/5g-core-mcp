package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	vmJournalLimit         = 200
	vmJournalMessageLimit  = 6
	vmJournalMessageLength = 240
)

var vmUnits = []string{
	"fail2ban.service", "ssh.service", "sshd.service", "docker.service", "containerd.service",
	"systemd-journald.service",
}

type vmSystemd struct {
	WindowStart    time.Time `json:"journal_window_start"`
	Units          []vmUnit  `json:"units"`
	FailedServices []string  `json:"failed_services"`
	Kernel         vmJournal `json:"kernel_journal_current_boot"`
	Fail2banFile   vmJournal `json:"fail2ban_file"`
	Issues         []string  `json:"collection_issues"`
}

type vmUnit struct {
	Name                string     `json:"name"`
	LoadState           string     `json:"load_state"`
	ActiveState         string     `json:"active_state"`
	SubState            string     `json:"sub_state"`
	UnitFileState       string     `json:"unit_file_state,omitempty"`
	Result              string     `json:"result,omitempty"`
	Restarts            *int       `json:"restarts,omitempty"`
	Journal             *vmJournal `json:"journal,omitempty"`
	WarningErrorJournal *vmJournal `json:"warning_error_journal,omitempty"`
}

type vmJournal struct {
	Entries        int                    `json:"entries_examined"`
	Warnings       int                    `json:"warning_entries"`
	Errors         int                    `json:"error_or_higher_entries"`
	Signals        map[string]int         `json:"signals,omitempty"`
	SignalTimes    map[string]vmEventTime `json:"signal_times,omitempty"`
	SampleLimited  bool                   `json:"sample_limit_reached"`
	UnreadMessages int                    `json:"message_unavailable_entries,omitempty"`
	Problem        string                 `json:"problem,omitempty"`
	MessageGroups  []vmLogMessage         `json:"message_groups,omitempty"`
	OmittedGroups  int                    `json:"message_groups_omitted,omitempty"`
}

type vmEventTime struct {
	FirstSeen time.Time `json:"first_seen,omitzero"`
	LastSeen  time.Time `json:"last_seen,omitzero"`
}

type vmLogMessage struct {
	Priority int    `json:"priority"`
	Message  string `json:"message"`
	Count    int    `json:"count"`
	vmEventTime
}

type vmLogKey struct {
	priority int
	message  string
}

type vmLogGroups map[vmLogKey]vmLogMessage

func (t *vmEventTime) include(stamp time.Time) {
	if stamp.IsZero() {
		return
	}
	if t.FirstSeen.IsZero() || stamp.Before(t.FirstSeen) {
		t.FirstSeen = stamp
	}
	if stamp.After(t.LastSeen) {
		t.LastSeen = stamp
	}
}

func readVMSystemd(ctx context.Context, now time.Time) vmSystemd {
	out := vmSystemd{WindowStart: now.Add(-24 * time.Hour), Issues: []string{}}
	var wait sync.WaitGroup
	var failedErr error
	wait.Go(func() { out.FailedServices, failedErr = readVMFailedServices(ctx) })
	wait.Go(func() { out.Kernel = readVMJournal(ctx, out.WindowStart, "--dmesg", "--priority=warning") })
	wait.Go(func() { out.Fail2banFile = readVMFail2banFile("/var/log/fail2ban.log", out.WindowStart) })
	var err error
	out.Units, err = readVMUnits(ctx)
	if err != nil {
		out.Issues = append(out.Issues, err.Error())
	}
	for i, unit := range out.Units {
		if unit.LoadState != "not-found" {
			wait.Go(func() {
				journal := readVMJournal(ctx, out.WindowStart, "--unit="+unit.Name)
				out.Units[i].Journal = &journal
			})
			wait.Go(func() {
				journal := readVMJournal(ctx, out.WindowStart, "--unit="+unit.Name, "--priority=warning")
				out.Units[i].WarningErrorJournal = &journal
			})
		}
	}
	wait.Wait()
	if failedErr != nil {
		out.Issues = append(out.Issues, failedErr.Error())
	}
	return out
}

func readVMUnits(ctx context.Context) ([]vmUnit, error) {
	args := []string{"show", "--all", "--no-pager", "--property=Id,LoadState,ActiveState,SubState,UnitFileState,Result,NRestarts", "--"}
	data, _, err := vmCommand(ctx, "/usr/bin/systemctl", append(args, vmUnits...)...)
	units := parseVMUnits(string(data))
	if len(units) == 0 && err == nil {
		err = fmt.Errorf("systemctl не вернул сведений о службах")
	}
	return units, err
}

func parseVMUnits(data string) []vmUnit {
	units := []vmUnit{}
	seen := map[string]bool{}
	for _, block := range strings.Split(strings.TrimSpace(data), "\n\n") {
		props := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if key, value, ok := strings.Cut(line, "="); ok {
				props[key] = value
			}
		}
		name := props["Id"]
		allowed := false
		for _, unit := range vmUnits {
			if name == unit {
				allowed = true
				break
			}
		}
		if !allowed || props["LoadState"] == "" || seen[name] {
			continue
		}
		seen[name] = true
		unit := vmUnit{Name: name, LoadState: props["LoadState"], ActiveState: props["ActiveState"],
			SubState: props["SubState"], UnitFileState: props["UnitFileState"], Result: props["Result"]}
		if count, err := strconv.Atoi(props["NRestarts"]); err == nil {
			unit.Restarts = &count
		}
		units = append(units, unit)
	}
	return units
}

func readVMFailedServices(ctx context.Context) ([]string, error) {
	data, _, err := vmCommand(ctx, "/usr/bin/systemctl", "--failed", "--type=service", "--no-legend", "--no-pager", "--plain")
	if err != nil {
		return nil, err
	}
	units := []string{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && strings.HasSuffix(fields[0], ".service") && fields[2] == "failed" {
			if len(units) == 50 {
				return units, fmt.Errorf("достигнут предел вывода в 50 служб со сбоем")
			}
			units = append(units, fields[0])
		}
	}
	return units, nil
}

func readVMJournal(ctx context.Context, since time.Time, filters ...string) vmJournal {
	args := []string{"--system", "--no-pager", "--since=" + since.Format("2006-01-02 15:04:05 UTC"),
		"--lines=" + strconv.Itoa(vmJournalLimit), "--output=json", "--output-fields=PRIORITY,MESSAGE,_PID"}
	data, stderr, err := vmCommand(ctx, "/usr/bin/journalctl", append(args, filters...)...)
	if strings.Contains(stderr, "No journal files were found") || strings.Contains(stderr, "Permission denied") ||
		strings.Contains(stderr, "insufficient permissions") {
		return vmJournal{Problem: "системный журнал отсутствует или недоступен для чтения"}
	}
	if err != nil {
		return vmJournal{Problem: err.Error()}
	}
	out := summarizeVMJournal(string(data), slices.Contains(filters, "--priority=warning"))
	if strings.TrimSpace(stderr) != "" && out.Problem == "" {
		out.Problem = "journalctl сообщил о проблеме при чтении журнала"
	}
	return out
}

func summarizeVMJournal(data string, includeMessages bool) vmJournal {
	var out vmJournal
	var groups vmLogGroups
	if includeMessages {
		groups = make(vmLogGroups)
	}
	for _, line := range strings.Split(strings.TrimSpace(data), "\n") {
		if line == "" || line == "-- No entries --" {
			continue
		}
		var entry struct {
			Priority  string          `json:"PRIORITY"`
			Message   json.RawMessage `json:"MESSAGE"`
			PID       string          `json:"_PID"`
			Timestamp string          `json:"__REALTIME_TIMESTAMP"`
		}
		if json.Unmarshal([]byte(line), &entry) != nil {
			out.Problem = "часть строк journalctl не удалось прочитать"
			continue
		}
		priority, err := strconv.Atoi(entry.Priority)
		if err != nil {
			priority = -1
		}
		var message string
		if json.Unmarshal(entry.Message, &message) != nil || len(message) == 0 {
			out.UnreadMessages++
		}
		var timestamp time.Time
		if microseconds, err := strconv.ParseInt(entry.Timestamp, 10, 64); err == nil && microseconds > 0 {
			timestamp = time.UnixMicro(microseconds).UTC()
		}
		out.observe(priority, message, timestamp, entry.PID == "1")
		groups.add(priority, message, timestamp)
	}
	out.SampleLimited = out.Entries >= vmJournalLimit
	out.MessageGroups, out.OmittedGroups = groups.summary()
	return out
}

func readVMFail2banFile(path string, since time.Time) vmJournal {
	const maxBytes = 128 << 10
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return vmJournal{Problem: "файловый журнал fail2ban отсутствует"}
	}
	if err != nil || !info.Mode().IsRegular() {
		return vmJournal{Problem: "файловый журнал fail2ban недоступен"}
	}
	file, err := os.Open(path)
	if os.IsPermission(err) {
		return vmJournal{Problem: "у процесса MCP нет прав на чтение файлового журнала fail2ban"}
	}
	if err != nil {
		return vmJournal{Problem: "не удалось открыть файловый журнал fail2ban"}
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return vmJournal{Problem: "не удалось определить размер журнала fail2ban"}
	}
	offset := max(0, info.Size()-maxBytes)
	data, err := io.ReadAll(io.NewSectionReader(file, offset, maxBytes))
	if err != nil {
		return vmJournal{Problem: "не удалось прочитать файловый журнал fail2ban"}
	}
	var out vmJournal
	groups := make(vmLogGroups)
	lines := string(data)
	if offset > 0 {
		out.SampleLimited = true
		_, lines, _ = strings.Cut(lines, "\n") // The first line can start in the middle of a record.
	}
	for _, line := range strings.Split(lines, "\n") {
		const layout = "2006-01-02 15:04:05,000"
		if len(line) < len(layout) {
			continue
		}
		stamp, err := time.ParseInLocation(layout, line[:len(layout)], time.Local)
		if err != nil {
			out.Problem = "часть строк файлового журнала fail2ban имеет неизвестный формат"
			continue
		}
		if stamp.Before(since) {
			continue
		}
		_, content, ok := strings.Cut(line[len(layout):], "]:")
		if !ok {
			out.Problem = "часть строк файлового журнала fail2ban имеет неизвестный формат"
			continue
		}
		level, message, _ := strings.Cut(strings.TrimSpace(content), " ")
		priority := -1
		switch level {
		case "CRITICAL":
			priority = 2
		case "ERROR":
			priority = 3
		case "WARNING":
			priority = 4
		}
		stamp = stamp.UTC()
		out.observe(priority, message, stamp, false)
		groups.add(priority, message, stamp)
	}
	out.MessageGroups, out.OmittedGroups = groups.summary()
	return out
}

func (j *vmJournal) observe(priority int, message string, timestamp time.Time, fromSystemd bool) {
	j.Entries++
	switch {
	case priority >= 0 && priority <= 3:
		j.Errors++
	case priority == 4:
		j.Warnings++
	}
	// Log messages are untrusted and may contain addresses, usernames or secrets.
	// Classify full messages locally. MCP receives bounded, sanitized excerpts separately.
	message = strings.ToLower(message)
	var signal string
	switch {
	case strings.Contains(message, "out of memory"), strings.Contains(message, "oom-kill"), strings.Contains(message, "oom_reaper"):
		signal = "out_of_memory"
	case strings.Contains(message, "no space left on device"), strings.Contains(message, "disk quota exceeded"):
		signal = "storage_full"
	case strings.Contains(message, "i/o error"), strings.Contains(message, "filesystem error"):
		signal = "storage_io_error"
	case strings.Contains(message, "authentication failure"), strings.Contains(message, "failed password"),
		strings.Contains(message, "failed publickey"), strings.Contains(message, "invalid user"):
		signal = "ssh_auth_failure"
	case strings.Contains(message, "failed with result"), strings.Contains(message, "failed to start"),
		strings.Contains(message, "main process exited") && !strings.Contains(message, "status=0/success"):
		signal = "service_failure"
	case fromSystemd && strings.Contains(message, "scheduled restart job"):
		signal = "service_restart_scheduled"
	case fromSystemd && strings.HasPrefix(message, "started "):
		signal = "service_started"
	case fromSystemd && strings.HasPrefix(message, "stopped "):
		signal = "service_stopped"
	case strings.Contains(message, "] ban "), strings.Contains(message, "] restore ban "):
		signal = "fail2ban_ban"
	case strings.Contains(message, "] unban "):
		signal = "fail2ban_unban"
	case priority >= 0 && priority <= 3:
		signal = "unclassified_error"
	case priority == 4:
		signal = "unclassified_warning"
	}
	if signal == "" {
		return
	}
	if j.Signals == nil {
		j.Signals = map[string]int{}
	}
	j.Signals[signal]++
	if timestamp.IsZero() {
		return
	}
	if j.SignalTimes == nil {
		j.SignalTimes = map[string]vmEventTime{}
	}
	eventTime := j.SignalTimes[signal]
	eventTime.include(timestamp)
	j.SignalTimes[signal] = eventTime
}

func (groups vmLogGroups) add(priority int, message string, stamp time.Time) {
	if groups == nil || priority < 0 || priority > 4 {
		return
	}
	message = sanitizeVMLogMessage(message)
	if message == "" {
		return
	}
	key := vmLogKey{priority: priority, message: message}
	group := groups[key]
	group.Priority = priority
	group.Message = message
	group.Count++
	group.include(stamp)
	groups[key] = group
}

func (groups vmLogGroups) summary() ([]vmLogMessage, int) {
	if len(groups) == 0 {
		return nil, 0
	}
	result := make([]vmLogMessage, 0, len(groups))
	for _, group := range groups {
		result = append(result, group)
	}
	sort.Slice(result, func(i, j int) bool {
		left, right := result[i], result[j]
		if left.Priority != right.Priority {
			return left.Priority < right.Priority
		}
		if left.Count != right.Count {
			return left.Count > right.Count
		}
		if !left.LastSeen.Equal(right.LastSeen) {
			return left.LastSeen.After(right.LastSeen)
		}
		return left.Message < right.Message
	})
	kept := min(len(result), vmJournalMessageLimit)
	result = result[:kept]
	for i := range result {
		characters := []rune(result[i].Message)
		if len(characters) > vmJournalMessageLength {
			result[i].Message = string(characters[:vmJournalMessageLength]) + "…"
		}
	}
	return result, len(groups) - kept
}

var (
	vmLogHeader    = regexp.MustCompile(`(?i)\b(authorization|proxy-authorization|cookie|set-cookie|command)\s*[:=].*`)
	vmLogSecret    = regexp.MustCompile(`(?i)\b([\w.-]*(?:password|passwd|passphrase|token|secret|api[-_]?key|session[-_]?id)[\w.-]*|user(?:name)?)\s*[:=]\s*(?:"[^"]*"|'[^']*'|[^\s,;]+)`)
	vmLogToken     = regexp.MustCompile(`(?i)\b(?:bearer\s+|gh[pousr]_|github_pat_|sk-|mcp_)[a-z0-9_./+\-=]{8,}`)
	vmLogURL       = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://[^\s<>]+`)
	vmLogEmail     = regexp.MustCompile(`(?i)[a-z0-9_.+%-]+@[a-z0-9.-]+\.[a-z]{2,}`)
	vmLogLoginName = regexp.MustCompile(`(?i)(\b(?:for(?: invalid user)?|invalid user)\s+)\S+(\s+from\s+)`)
	vmLogIPv4      = regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)
	vmLogIPv6      = regexp.MustCompile(`[a-fA-F0-9:.]+(?:%[\w.-]+)?`)
)

func sanitizeVMLogMessage(message string) string {
	if strings.Contains(message, "PRIVATE KEY-----") {
		return "[private key redacted]"
	}
	message = strings.Join(strings.FieldsFunc(message, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	message = vmLogHeader.ReplaceAllString(message, "${1}=[redacted]")
	message = vmLogSecret.ReplaceAllString(message, "${1}=[redacted]")
	message = vmLogToken.ReplaceAllString(message, "[redacted]")
	message = vmLogURL.ReplaceAllString(message, "[url]")
	message = vmLogEmail.ReplaceAllString(message, "[email]")
	message = vmLogLoginName.ReplaceAllString(message, "${1}[user]${2}")
	message = vmLogIPv6.ReplaceAllStringFunc(message, func(candidate string) string {
		address := strings.TrimRight(candidate, ".")
		if ip, err := netip.ParseAddr(address); err == nil && ip.Is6() {
			return "[address]" + candidate[len(address):]
		}
		return candidate
	})
	return vmLogIPv4.ReplaceAllString(message, "[address]")
}
